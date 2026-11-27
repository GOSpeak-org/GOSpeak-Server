package middleware

import (
	"sort"
	"sync"
	"time"

	"GOSpeak/internal/pkg"

	"github.com/gin-gonic/gin"
)

// rateBucket 是固定窗口限流桶。
type rateBucket struct {
	count int
	reset time.Time
}

const (
	// rateLimiterDefaultCapacity 是桶表容量上限。之前只在超 10000 项时删最多 500 个
	// 过期项，持续伪造不同 IP 就能让 buckets 无界增长；现在达到上限会先全量清扫，
	// 仍然满载则按 reset 最早优先淘汰一批，保证内存有界。
	rateLimiterDefaultCapacity = 10000
	// rateLimiterSweepInterval 限制全量清扫频率，避免高频请求下 O(n) 扫描被放大。
	rateLimiterSweepInterval = time.Second
	// rateLimiterEvictRatio 是满载后一次淘汰的比例（1/n），用少量瞬时开销换长期有界。
	rateLimiterEvictRatio = 10
)

// rateLimiter 是进程内固定窗口限流器；多实例部署时应由前置网关补充全局策略。
type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*rateBucket
	max     int
	window  time.Duration

	capacity      int
	sweepInterval time.Duration
	lastSweep     time.Time
}

func newRateLimiter(max int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		buckets:       make(map[string]*rateBucket),
		max:           max,
		window:        window,
		capacity:      rateLimiterDefaultCapacity,
		sweepInterval: rateLimiterSweepInterval,
	}
}

func (l *rateLimiter) allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	// 全量清扫（按 sweepInterval 节流）：清理所有过期桶，而不是只删固定条数。
	if l.sweepInterval <= 0 || now.Sub(l.lastSweep) >= l.sweepInterval {
		l.sweepLocked(now)
		l.lastSweep = now
	}

	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= l.capacity {
			l.evictLocked()
		}
		if len(l.buckets) >= l.capacity {
			// 兜底：宁可拒绝新键，也不让桶表无界增长。
			return false
		}
		l.buckets[key] = &rateBucket{count: 1, reset: now.Add(l.window)}
		return true
	}
	if !now.Before(b.reset) {
		b.count = 1
		b.reset = now.Add(l.window)
		return true
	}
	b.count++
	return b.count <= l.max
}

// sweepLocked 全量清扫过期桶（O(n)，调用方需持有锁）。
func (l *rateLimiter) sweepLocked(now time.Time) {
	for k, b := range l.buckets {
		if !now.Before(b.reset) {
			delete(l.buckets, k)
		}
	}
}

// evictLocked 淘汰 reset 最早的一批桶，把表压到容量的 (1-1/ratio)。
// 最早过期的键最接近自然失效，优先淘汰它们对正常限流语义影响最小；
// 删除条数精确控制在 drop 个，避免大量等值 reset 一次清空整张表。
func (l *rateLimiter) evictLocked() {
	target := l.capacity - l.capacity/rateLimiterEvictRatio
	if target < 1 {
		target = 1
	}
	drop := len(l.buckets) - target
	if drop <= 0 {
		return
	}
	resets := make([]time.Time, 0, len(l.buckets))
	for _, b := range l.buckets {
		resets = append(resets, b.reset)
	}
	sort.Slice(resets, func(i, j int) bool { return resets[i].Before(resets[j]) })
	cutoff := resets[drop-1]
	for k, b := range l.buckets {
		if b.reset.Before(cutoff) {
			delete(l.buckets, k)
			drop--
		}
	}
	if drop <= 0 {
		return
	}
	for k, b := range l.buckets {
		if b.reset.Equal(cutoff) {
			delete(l.buckets, k)
			drop--
			if drop <= 0 {
				return
			}
		}
	}
}

// RateLimit 按客户端 IP 限制请求频率，供登录、注册和验证码等敏感端点使用。
func RateLimit(max int, window time.Duration) gin.HandlerFunc {
	limiter := newRateLimiter(max, window)
	return func(c *gin.Context) {
		if !limiter.allow(c.ClientIP()) {
			pkg.Fail(c, pkg.RATE_LIMITED)
			c.Abort()
			return
		}
		c.Next()
	}
}
