package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/JiugeLi/soloapi/internal/redisx"
)

type rpmBucket struct {
	window int64
	count  int
}

// RateLimiter implements a per-minute fixed-window limiter backed optionally by Redis
// with automatic fallback to local memory when Redis is absent or temporarily unavailable.
type RateLimiter struct {
	mu      sync.Mutex
	buckets map[string]rpmBucket
	redis   *redisx.Client
}

// NewRateLimiter creates an in-memory per-minute RateLimiter.
func NewRateLimiter() *RateLimiter {
	return &RateLimiter{
		buckets: make(map[string]rpmBucket),
	}
}

// NewRateLimiterWithRedis creates a shared Redis-backed RateLimiter with local fallback.
func NewRateLimiterWithRedis(rc *redisx.Client) *RateLimiter {
	return &RateLimiter{
		buckets: make(map[string]rpmBucket),
		redis:   rc,
	}
}

// SetRedis configures or replaces the optional Redis backend safely.
func (rl *RateLimiter) SetRedis(rc *redisx.Client) {
	rl.mu.Lock()
	rl.redis = rc
	rl.mu.Unlock()
}

// Allow checks and increments the bucket for key; limit <= 0 allows unlimited requests.
func (rl *RateLimiter) Allow(key string, limit int) bool {
	if limit <= 0 {
		return true
	}
	win := time.Now().Unix() / 60

	rl.mu.Lock()
	rc := rl.redis
	rl.mu.Unlock()

	if rc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		rkey := fmt.Sprintf("soloapi:rl:v1:%s:%d", key, win)
		count, err := rc.IncrWithTTL(ctx, rkey, 120*time.Second)
		cancel()
		if err == nil {
			return count <= int64(limit)
		}
		slog.Warn("redis rate limit failed, falling back to local memory", "key", key, "error", err)
	}

	return rl.allowLocal(key, win, limit)
}

func (rl *RateLimiter) allowLocal(key string, win int64, limit int) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	if len(rl.buckets) > 10000 {
		for k, b := range rl.buckets {
			if b.window < win-1 {
				delete(rl.buckets, k)
			}
		}
	}

	b := rl.buckets[key]
	if b.window != win {
		b = rpmBucket{window: win, count: 0}
	}
	if b.count >= limit {
		return false
	}
	b.count++
	rl.buckets[key] = b
	return true
}
