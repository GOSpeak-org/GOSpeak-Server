package middleware

import (
	"fmt"
	"testing"
	"time"
)

func TestRateLimiter_AllowsWithinLimit(t *testing.T) {
	l := newRateLimiter(2, time.Minute)
	if !l.allow("1.2.3.4") || !l.allow("1.2.3.4") {
		t.Fatal("first two requests must pass")
	}
	if l.allow("1.2.3.4") {
		t.Fatal("third request within window must be limited")
	}
	if !l.allow("5.6.7.8") {
		t.Fatal("other clients must not be affected")
	}
}

func TestRateLimiter_ResetsAfterWindow(t *testing.T) {
	l := newRateLimiter(1, 20*time.Millisecond)
	if !l.allow("k") {
		t.Fatal("first request must pass")
	}
	if l.allow("k") {
		t.Fatal("second request must be limited")
	}
	time.Sleep(30 * time.Millisecond)
	if !l.allow("k") {
		t.Fatal("request after window must pass")
	}
}

// 回归：持续伪造不同 IP 时桶表必须有界，不能一路涨到 OOM。
func TestRateLimiter_BoundedUnderKeyFlood(t *testing.T) {
	l := newRateLimiter(10, time.Minute)
	l.capacity = 64
	l.sweepInterval = 0 // 每个请求都全量清扫，验证清扫逻辑本身

	for i := 0; i < 5000; i++ {
		l.allow(fmt.Sprintf("198.51.100.%d", i))
		if n := len(l.buckets); n > l.capacity {
			t.Fatalf("buckets grew to %d, capacity = %d", n, l.capacity)
		}
	}
	if n := len(l.buckets); n == 0 {
		t.Fatal("limiter must keep tracking recently seen keys")
	}
	if !l.allow("203.0.113.9") {
		t.Fatal("new keys must still be accepted after eviction")
	}
}

// 回归：过期桶全量清扫，而不是每次只删固定条数。
func TestRateLimiter_SweepsAllExpiredBuckets(t *testing.T) {
	l := newRateLimiter(10, time.Minute)
	l.sweepInterval = time.Second
	expired := time.Now().Add(-time.Second)
	for i := 0; i < 3000; i++ {
		l.buckets[fmt.Sprintf("expired-%d", i)] = &rateBucket{count: 1, reset: expired}
	}

	l.allow("fresh")

	if n := len(l.buckets); n > 1 {
		t.Fatalf("expired buckets left = %d, want <= 1 (only the fresh key)", n)
	}
	if _, ok := l.buckets["fresh"]; !ok {
		t.Fatal("fresh key must be tracked")
	}
}

// 满载淘汰必须精确删除，不能因为大量等值 reset 把整张表清空（否则限流被重置）。
func TestRateLimiter_EvictionIsBoundedAndPrecise(t *testing.T) {
	l := newRateLimiter(5, time.Minute)
	l.capacity = 10
	l.sweepInterval = time.Hour // 本用例只验证容量淘汰
	same := time.Now().Add(time.Minute)
	for i := 0; i < 10; i++ {
		l.buckets[fmt.Sprintf("k-%d", i)] = &rateBucket{count: 1, reset: same}
	}

	if !l.allow("new") {
		t.Fatal("new key must be accepted after eviction")
	}
	if n := len(l.buckets); n != 10 {
		t.Fatalf("buckets = %d, want 10 (evict exactly one, then insert)", n)
	}
}
