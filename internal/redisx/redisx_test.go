package redisx_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/JiugeLi/soloapi/internal/redisx"
)

func TestRedisClientRoundTripOutageAndOptionalLiveRedis(t *testing.T) {
	ctx := context.Background()
	ts := redisx.StartTestServer(t)

	client, err := redisx.DialURL(ctx, ts.URL())
	if err != nil {
		t.Fatalf("dial test server: %v", err)
	}
	defer client.Close()

	if err := client.SetEX(ctx, "soloapi:test:key", "hello", 30*time.Second); err != nil {
		t.Fatalf("setex: %v", err)
	}
	v, ok, err := client.Get(ctx, "soloapi:test:key")
	if err != nil || !ok || v != "hello" {
		t.Fatalf("get: ok=%v val=%q err=%v", ok, v, err)
	}

	n1, err := client.IncrWithTTL(ctx, "soloapi:test:rl", 60*time.Second)
	if err != nil || n1 != 1 {
		t.Fatalf("incrWithTTL 1: n=%d err=%v", n1, err)
	}
	n2, err := client.IncrWithTTL(ctx, "soloapi:test:rl", 60*time.Second)
	if err != nil || n2 != 2 {
		t.Fatalf("incrWithTTL 2: n=%d err=%v", n2, err)
	}

	if err := client.Del(ctx, "soloapi:test:key"); err != nil {
		t.Fatalf("del: %v", err)
	}
	_, ok, err = client.Get(ctx, "soloapi:test:key")
	if err != nil || ok {
		t.Fatalf("expected missing key after del, ok=%v err=%v", ok, err)
	}

	// Outage & restart on the exact same URL:
	ts.Stop()
	if err := client.Ping(ctx); err == nil {
		t.Fatalf("expected ping error while Redis is stopped")
	}
	if err := ts.Restart(); err != nil {
		t.Fatalf("restart test server: %v", err)
	}
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("expected ping recovery after Redis restart: %v", err)
	}

	// Optional external Redis check (enabled in CI with redis:7-alpine).
	if liveURL := os.Getenv("TEST_REDIS_URL"); liveURL != "" {
		live, err := redisx.DialURL(ctx, liveURL)
		if err != nil {
			t.Fatalf("dial TEST_REDIS_URL: %v", err)
		}
		defer live.Close()
		key := "soloapi:ci:probe"
		_ = live.Del(ctx, key)
		c, err := live.IncrWithTTL(ctx, key, 10*time.Second)
		if err != nil || c != 1 {
			t.Fatalf("live redis incrWithTTL: c=%d err=%v", c, err)
		}
		_ = live.Del(ctx, key)
	}
}
