package pkg

import (
	"sync"
	"time"
)

// TTLCache 是并发安全、带容量上限的 TTL 缓存。
//
// 访问不扫全表：Get 命中时只判断本条是否过期；Set 仅在容量触顶时先清理过期条目，
// 仍满则淘汰任意一条为新条目腾位。不维护 LRU 顺序、不使用后台 goroutine，
// 适合命中率高、条目增长只是风险的热路径缓存。
type TTLCache[K comparable, V any] struct {
	mu       sync.Mutex
	entries  map[K]ttlCacheEntry[V]
	ttl      time.Duration
	capacity int
	now      func() time.Time
}

type ttlCacheEntry[V any] struct {
	value   V
	expires time.Time
}

// NewTTLCache 创建条目过期时间为 ttl、条目数上限为 capacity 的缓存。
func NewTTLCache[K comparable, V any](ttl time.Duration, capacity int) *TTLCache[K, V] {
	return &TTLCache[K, V]{
		entries:  make(map[K]ttlCacheEntry[V]),
		ttl:      ttl,
		capacity: capacity,
		now:      time.Now,
	}
}

func (c *TTLCache[K, V]) Get(key K) (V, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	var zero V
	entry, ok := c.entries[key]
	if !ok {
		return zero, false
	}
	if !now.Before(entry.expires) {
		delete(c.entries, key)
		return zero, false
	}
	return entry.value, true
}

func (c *TTLCache[K, V]) Set(key K, value V) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; !ok && len(c.entries) >= c.capacity {
		c.sweepLocked(now)
	}
	c.entries[key] = ttlCacheEntry[V]{value: value, expires: now.Add(c.ttl)}
}

// sweepLocked 只在容量触顶时执行：先删过期项，仍满则任意淘汰一条腾位。
// 调用方须持有 c.mu。
func (c *TTLCache[K, V]) sweepLocked(now time.Time) {
	for key, entry := range c.entries {
		if !now.Before(entry.expires) {
			delete(c.entries, key)
		}
	}
	if len(c.entries) < c.capacity {
		return
	}
	for key := range c.entries {
		delete(c.entries, key)
		break
	}
}

func (c *TTLCache[K, V]) Delete(key K) {
	c.mu.Lock()
	delete(c.entries, key)
	c.mu.Unlock()
}

// DeleteWhere 删除满足条件的条目，用于按前缀清理（如某域的成员关系缓存）。
func (c *TTLCache[K, V]) DeleteWhere(shouldDelete func(K) bool) {
	c.mu.Lock()
	for key := range c.entries {
		if shouldDelete(key) {
			delete(c.entries, key)
		}
	}
	c.mu.Unlock()
}

func (c *TTLCache[K, V]) Clear() {
	c.mu.Lock()
	c.entries = make(map[K]ttlCacheEntry[V])
	c.mu.Unlock()
}

// Len 返回当前条目数（包含尚未被访问淘汰的过期项），用于容量断言与观测。
func (c *TTLCache[K, V]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}
