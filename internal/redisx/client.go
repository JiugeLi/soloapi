package redisx

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultTimeout = 500 * time.Millisecond
	maxIdleConns   = 16
)

// ErrNil indicates a key was not found (RESP2 bulk string $-1).
var ErrNil = errors.New("redis: nil")

type pooledConn struct {
	netConn net.Conn
	r       *bufio.Reader
}

// Client is a lightweight zero-dependency RESP2 Redis client with bounded timeouts and connection pooling.
type Client struct {
	addr     string
	useTLS   bool
	username string
	password string
	db       int
	timeout  time.Duration

	mu     sync.Mutex
	idle   []*pooledConn
	closed bool
}

// DialURL parses a redis:// or rediss:// URL, connects, and pings the server.
func DialURL(ctx context.Context, rawURL string) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("parse redis url: %w", err)
	}
	if u.Scheme != "redis" && u.Scheme != "rediss" {
		return nil, fmt.Errorf("unsupported redis scheme %q", u.Scheme)
	}
	host := u.Host
	if host == "" {
		return nil, errors.New("redis host is required")
	}
	if !strings.Contains(host, ":") {
		host += ":6379"
	}

	var username, password string
	if u.User != nil {
		username = u.User.Username()
		password, _ = u.User.Password()
	}

	dbNum := 0
	if path := strings.TrimPrefix(u.Path, "/"); path != "" {
		n, err := strconv.Atoi(path)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid redis db %q", path)
		}
		dbNum = n
	}

	c := &Client{
		addr:     host,
		useTLS:   u.Scheme == "rediss",
		username: username,
		password: password,
		db:       dbNum,
		timeout:  defaultTimeout,
	}
	if err := c.Ping(ctx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// NewClientLazy parses a REDIS_URL without requiring an initial Ping to succeed.
// Useful when starting with resilient fallback during temporary Redis unavailability.
func NewClientLazy(rawURL string) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("parse redis url: %w", err)
	}
	if u.Scheme != "redis" && u.Scheme != "rediss" {
		return nil, fmt.Errorf("unsupported redis scheme %q", u.Scheme)
	}
	host := u.Host
	if host == "" {
		return nil, errors.New("redis host is required")
	}
	if !strings.Contains(host, ":") {
		host += ":6379"
	}
	var username, password string
	if u.User != nil {
		username = u.User.Username()
		password, _ = u.User.Password()
	}
	dbNum := 0
	if path := strings.TrimPrefix(u.Path, "/"); path != "" {
		n, err := strconv.Atoi(path)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid redis db %q", path)
		}
		dbNum = n
	}
	return &Client{
		addr:     host,
		useTLS:   u.Scheme == "rediss",
		username: username,
		password: password,
		db:       dbNum,
		timeout:  defaultTimeout,
	}, nil
}

// Close closes all pooled idle connections.
func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	idle := c.idle
	c.idle = nil
	c.mu.Unlock()
	for _, pc := range idle {
		_ = pc.netConn.Close()
	}
	return nil
}

func (c *Client) deadlineFor(ctx context.Context) time.Time {
	d := time.Now().Add(c.timeout)
	if cd, ok := ctx.Deadline(); ok && cd.Before(d) {
		d = cd
	}
	return d
}

func (c *Client) borrow(ctx context.Context) (*pooledConn, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errors.New("redis client closed")
	}
	if n := len(c.idle); n > 0 {
		pc := c.idle[n-1]
		c.idle = c.idle[:n-1]
		c.mu.Unlock()
		return pc, nil
	}
	c.mu.Unlock()

	dialTimeout := c.timeout
	if cd, ok := ctx.Deadline(); ok {
		if rem := time.Until(cd); rem > 0 && rem < dialTimeout {
			dialTimeout = rem
		}
	}

	var (
		nc  net.Conn
		err error
	)
	dialer := &net.Dialer{Timeout: dialTimeout}
	if c.useTLS {
		nc, err = tls.DialWithDialer(dialer, "tcp", c.addr, nil)
	} else {
		nc, err = dialer.DialContext(ctx, "tcp", c.addr)
	}
	if err != nil {
		return nil, err
	}
	pc := &pooledConn{netConn: nc, r: bufio.NewReader(nc)}

	if c.password != "" {
		var args []string
		if c.username != "" {
			args = []string{"AUTH", c.username, c.password}
		} else {
			args = []string{"AUTH", c.password}
		}
		if _, err := c.roundTripConn(ctx, pc, args...); err != nil {
			_ = nc.Close()
			return nil, fmt.Errorf("redis auth: %w", err)
		}
	}
	if c.db > 0 {
		if _, err := c.roundTripConn(ctx, pc, "SELECT", strconv.Itoa(c.db)); err != nil {
			_ = nc.Close()
			return nil, fmt.Errorf("redis select: %w", err)
		}
	}
	return pc, nil
}

func (c *Client) release(pc *pooledConn, broken bool) {
	if broken || pc == nil {
		if pc != nil {
			_ = pc.netConn.Close()
		}
		return
	}
	c.mu.Lock()
	if c.closed || len(c.idle) >= maxIdleConns {
		c.mu.Unlock()
		_ = pc.netConn.Close()
		return
	}
	c.idle = append(c.idle, pc)
	c.mu.Unlock()
}

func (c *Client) roundTripConn(ctx context.Context, pc *pooledConn, args ...string) (any, error) {
	_ = pc.netConn.SetDeadline(c.deadlineFor(ctx))
	var b strings.Builder
	b.WriteByte('*')
	b.WriteString(strconv.Itoa(len(args)))
	b.WriteString("\r\n")
	for _, a := range args {
		b.WriteByte('$')
		b.WriteString(strconv.Itoa(len(a)))
		b.WriteString("\r\n")
		b.WriteString(a)
		b.WriteString("\r\n")
	}
	if _, err := io.WriteString(pc.netConn, b.String()); err != nil {
		return nil, err
	}
	return readRESP(pc.r)
}

func (c *Client) do(ctx context.Context, args ...string) (any, error) {
	pc, err := c.borrow(ctx)
	if err != nil {
		return nil, err
	}
	val, err := c.roundTripConn(ctx, pc, args...)
	if err != nil {
		c.release(pc, true)
		return nil, err
	}
	c.release(pc, false)
	return val, nil
}

func readRESP(r *bufio.Reader) (any, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if len(line) < 3 {
		return nil, fmt.Errorf("malformed resp line %q", line)
	}
	prefix := line[0]
	payload := strings.TrimSuffix(line[1:], "\r\n")
	switch prefix {
	case '+':
		return payload, nil
	case '-':
		return nil, errors.New("redis: " + payload)
	case ':':
		n, err := strconv.ParseInt(payload, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid resp integer %q: %w", payload, err)
		}
		return n, nil
	case '$':
		n, err := strconv.Atoi(payload)
		if err != nil {
			return nil, fmt.Errorf("invalid resp bulk length %q: %w", payload, err)
		}
		if n < 0 {
			return nil, ErrNil
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		return string(buf[:n]), nil
	case '*':
		n, err := strconv.Atoi(payload)
		if err != nil {
			return nil, fmt.Errorf("invalid resp array length %q: %w", payload, err)
		}
		if n < 0 {
			return nil, ErrNil
		}
		arr := make([]any, n)
		for i := 0; i < n; i++ {
			v, err := readRESP(r)
			if err != nil && !errors.Is(err, ErrNil) {
				return nil, err
			}
			arr[i] = v
		}
		return arr, nil
	default:
		return nil, fmt.Errorf("unexpected resp prefix %q", prefix)
	}
}

// Ping verifies connectivity with Redis.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.do(ctx, "PING")
	return err
}

// Get reads a string value; returns ok=false with err=nil on cache miss.
func (c *Client) Get(ctx context.Context, key string) (string, bool, error) {
	v, err := c.do(ctx, "GET", key)
	if errors.Is(err, ErrNil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	s, ok := v.(string)
	if !ok {
		return "", false, fmt.Errorf("unexpected GET response type %T", v)
	}
	return s, true, nil
}

// SetEX stores a key with an expiration duration.
func (c *Client) SetEX(ctx context.Context, key, val string, ttl time.Duration) error {
	secs := int64(ttl.Seconds())
	if secs <= 0 {
		secs = 1
	}
	_, err := c.do(ctx, "SET", key, val, "EX", strconv.FormatInt(secs, 10))
	return err
}

// Del deletes one or more keys.
func (c *Client) Del(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	args := append([]string{"DEL"}, keys...)
	_, err := c.do(ctx, args...)
	return err
}

// Incr atomically increments an integer counter and returns its new value.
func (c *Client) Incr(ctx context.Context, key string) (int64, error) {
	v, err := c.do(ctx, "INCR", key)
	if err != nil {
		return 0, err
	}
	n, ok := v.(int64)
	if !ok {
		return 0, fmt.Errorf("unexpected INCR response type %T", v)
	}
	return n, nil
}

const incrWithTTLLua = `local c = redis.call('INCR', KEYS[1]); if c == 1 then redis.call('EXPIRE', KEYS[1], ARGV[1]); end; return c`

// IncrWithTTL atomically increments key and sets ttl seconds when created.
func (c *Client) IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	secs := int64(ttl.Seconds())
	if secs <= 0 {
		secs = 1
	}
	v, err := c.do(ctx, "EVAL", incrWithTTLLua, "1", key, strconv.FormatInt(secs, 10))
	if err != nil {
		return 0, err
	}
	n, ok := v.(int64)
	if !ok {
		return 0, fmt.Errorf("unexpected EVAL response type %T", v)
	}
	return n, nil
}
