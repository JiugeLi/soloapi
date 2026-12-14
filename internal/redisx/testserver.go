package redisx

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type testItem struct {
	val       string
	expiresAt time.Time
}

// TestServer is an in-process RESP2 subset server for deterministic Redis multi-instance and outage tests.
type TestServer struct {
	addr string

	mu     sync.Mutex
	ln     net.Listener
	conns  map[net.Conn]struct{}
	data   map[string]testItem
	counts map[string]int64
}

// StartTestServer launches an in-memory RESP2 server on 127.0.0.1 and registers cleanup.
func StartTestServer(t *testing.T) *TestServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen test redis: %v", err)
	}
	ts := &TestServer{
		addr:   ln.Addr().String(),
		ln:     ln,
		conns:  make(map[net.Conn]struct{}),
		data:   make(map[string]testItem),
		counts: make(map[string]int64),
	}
	go ts.acceptLoop(ln)
	t.Cleanup(ts.Stop)
	return ts
}

// URL returns the redis:// connection URL for this TestServer.
func (ts *TestServer) URL() string {
	return "redis://" + ts.addr + "/0"
}

// Addr returns the host:port bind address.
func (ts *TestServer) Addr() string {
	return ts.addr
}

// Stop closes the listener and all active client sockets to simulate a Redis outage.
func (ts *TestServer) Stop() {
	ts.mu.Lock()
	ln := ts.ln
	ts.ln = nil
	conns := make([]net.Conn, 0, len(ts.conns))
	for c := range ts.conns {
		conns = append(conns, c)
	}
	ts.conns = make(map[net.Conn]struct{})
	ts.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
}

// Restart re-binds the exact same host:port to simulate Redis recovering after an outage.
func (ts *TestServer) Restart() error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.ln != nil {
		return nil
	}
	ln, err := net.Listen("tcp", ts.addr)
	if err != nil {
		return err
	}
	ts.ln = ln
	go ts.acceptLoop(ln)
	return nil
}

// CmdCount returns how many times a given upper-case Redis command has executed.
func (ts *TestServer) CmdCount(cmd string) int64 {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.counts[strings.ToUpper(cmd)]
}

func (ts *TestServer) acceptLoop(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		ts.mu.Lock()
		ts.conns[conn] = struct{}{}
		ts.mu.Unlock()
		go ts.serveConn(conn)
	}
}

func (ts *TestServer) serveConn(conn net.Conn) {
	defer func() {
		ts.mu.Lock()
		delete(ts.conns, conn)
		ts.mu.Unlock()
		_ = conn.Close()
	}()
	r := bufio.NewReader(conn)
	for {
		args, err := readRESPArgs(r)
		if err != nil {
			return
		}
		if len(args) == 0 {
			_, _ = io.WriteString(conn, "-ERR empty command\r\n")
			continue
		}
		resp := ts.exec(args)
		if _, err := io.WriteString(conn, resp); err != nil {
			return
		}
	}
}

func readRESPArgs(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(line, "*") {
		parts := strings.Fields(strings.TrimSpace(line))
		return parts, nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(line[1:], "\r\n"))
	if err != nil || n <= 0 {
		return nil, fmt.Errorf("invalid array length %q", line)
	}
	args := make([]string, n)
	for i := 0; i < n; i++ {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(hdr, "$") {
			return nil, fmt.Errorf("expected bulk header, got %q", hdr)
		}
		sz, err := strconv.Atoi(strings.TrimSuffix(hdr[1:], "\r\n"))
		if err != nil || sz < 0 {
			return nil, fmt.Errorf("invalid bulk size %q", hdr)
		}
		buf := make([]byte, sz+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args[i] = string(buf[:sz])
	}
	return args, nil
}

func (ts *TestServer) exec(args []string) string {
	cmd := strings.ToUpper(args[0])
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.counts[cmd]++

	now := time.Now()
	getLive := func(k string) (testItem, bool) {
		it, ok := ts.data[k]
		if !ok {
			return testItem{}, false
		}
		if !it.expiresAt.IsZero() && !now.Before(it.expiresAt) {
			delete(ts.data, k)
			return testItem{}, false
		}
		return it, true
	}

	switch cmd {
	case "PING":
		return "+PONG\r\n"
	case "AUTH", "SELECT":
		return "+OK\r\n"
	case "GET":
		if len(args) < 2 {
			return "-ERR wrong number of arguments\r\n"
		}
		it, ok := getLive(args[1])
		if !ok {
			return "$-1\r\n"
		}
		return fmt.Sprintf("$%d\r\n%s\r\n", len(it.val), it.val)
	case "SET":
		if len(args) < 3 {
			return "-ERR wrong number of arguments\r\n"
		}
		var exp time.Time
		for i := 3; i+1 < len(args); i += 2 {
			opt := strings.ToUpper(args[i])
			secs, err := strconv.Atoi(args[i+1])
			if err == nil && secs > 0 {
				if opt == "EX" {
					exp = now.Add(time.Duration(secs) * time.Second)
				} else if opt == "PX" {
					exp = now.Add(time.Duration(secs) * time.Millisecond)
				}
			}
		}
		ts.data[args[1]] = testItem{val: args[2], expiresAt: exp}
		return "+OK\r\n"
	case "DEL":
		var deleted int
		for _, k := range args[1:] {
			if _, ok := ts.data[k]; ok {
				delete(ts.data, k)
				deleted++
			}
		}
		return fmt.Sprintf(":%d\r\n", deleted)
	case "INCR":
		if len(args) < 2 {
			return "-ERR wrong number of arguments\r\n"
		}
		val := ts.incrLocked(args[1], now, 0)
		return fmt.Sprintf(":%d\r\n", val)
	case "EXPIRE":
		if len(args) < 3 {
			return "-ERR wrong number of arguments\r\n"
		}
		secs, _ := strconv.Atoi(args[2])
		it, ok := getLive(args[1])
		if !ok {
			return ":0\r\n"
		}
		it.expiresAt = now.Add(time.Duration(secs) * time.Second)
		ts.data[args[1]] = it
		return ":1\r\n"
	case "EVAL":
		// Supports atomic IncrWithTTL script: KEYS[1]=args[3], ARGV[1]=args[4]
		if len(args) < 5 {
			return "-ERR wrong number of arguments\r\n"
		}
		secs, _ := strconv.Atoi(args[4])
		val := ts.incrLocked(args[3], now, time.Duration(secs)*time.Second)
		return fmt.Sprintf(":%d\r\n", val)
	default:
		return fmt.Sprintf("-ERR unknown command '%s'\r\n", cmd)
	}
}

func (ts *TestServer) incrLocked(key string, now time.Time, ttlIfNew time.Duration) int64 {
	it, ok := ts.data[key]
	if ok && !it.expiresAt.IsZero() && !now.Before(it.expiresAt) {
		delete(ts.data, key)
		ok = false
	}
	var cur int64
	if ok {
		cur, _ = strconv.ParseInt(it.val, 10, 64)
	}
	cur++
	exp := it.expiresAt
	if !ok && ttlIfNew > 0 {
		exp = now.Add(ttlIfNew)
	}
	ts.data[key] = testItem{val: strconv.FormatInt(cur, 10), expiresAt: exp}
	return cur
}
