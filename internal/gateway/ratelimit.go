package gateway

import (
	"sync"
	"time"
)

type rpmBucket struct {
	window int64
	count  int
}

// RateLimiter implements a lightweight per-minute fixed-window limiter in memory.
type RateLimiter struct {
	mu      sync.Mutex
	buckets map[string]rpmBucket
}

// NewRateLimiter creates an in-memory per-minute RateLimiter.
func NewRateLimiter() *RateLimiter {
	return &RateLimiter{
		buckets: make(map[string]rpmBucket),
	}
}

// Allow checks and increments the bucket for key; limit <= 0 allows unlimited requests.
func (rl *RateLimiter) Allow(key string, limit int) bool {
	if limit <= 0 {
		return true
	}
	win := time.Now().Unix() / 60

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
