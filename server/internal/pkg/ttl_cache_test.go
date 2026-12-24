package pkg

import (
	"testing"
	"time"
)

func newTestTTLCache[V any](ttl time.Duration, capacity int, now *time.Time) *TTLCache[string, V] {
	c := NewTTLCache[string, V](ttl, capacity)
	c.now = func() time.Time { return *now }
	return c
}

func TestTTLCache_ExpiresOnGet(t *testing.T) {
	now := time.Unix(0, 0)
	c := newTestTTLCache[int](time.Second, 2, &now)
	c.Set("a", 1)
	if v, ok := c.Get("a"); !ok || v != 1 {
		t.Fatalf("get a = (%d, %v), want (1, true)", v, ok)
	}
	now = now.Add(time.Second)
	if _, ok := c.Get("a"); ok {
		t.Fatal("expired entry should miss")
	}
}

func TestTTLCache_BoundedAndSweepsExpired(t *testing.T) {
	now := time.Unix(1_000, 0)
	c := newTestTTLCache[int](time.Second, 2, &now)
	c.Set("a", 1)
	now = now.Add(600 * time.Millisecond)
	c.Set("b", 2)
	// a 已过期、b 仍有效时写入 c：只清理 a，再写入 c。
	now = now.Add(500 * time.Millisecond)
	c.Set("c", 3)

	if c.Len() != 2 {
		t.Fatalf("len = %d, want 2", c.Len())
	}
	if _, ok := c.Get("a"); ok {
		t.Fatal("expired a should have been swept")
	}
	if v, ok := c.Get("b"); !ok || v != 2 {
		t.Fatalf("b = (%d, %v), want (2, true)", v, ok)
	}
	if v, ok := c.Get("c"); !ok || v != 3 {
		t.Fatalf("c = (%d, %v), want (3, true)", v, ok)
	}

	// 容量已满且无过期项时，再写一条仍不超过上限。
	c.Set("d", 4)
	if c.Len() > 2 {
		t.Fatalf("len = %d, want <= 2", c.Len())
	}
}

func TestTTLCache_DeleteWhereAndClear(t *testing.T) {
	now := time.Unix(1_000, 0)
	c := newTestTTLCache[int](time.Minute, 8, &now)
	c.Set("domain-a|u1", 1)
	c.Set("domain-a|u2", 2)
	c.Set("domain-b|u1", 3)
	c.DeleteWhere(func(key string) bool { return key == "domain-a|u1" || key == "domain-a|u2" })
	if c.Len() != 1 {
		t.Fatalf("len after DeleteWhere = %d, want 1", c.Len())
	}
	if _, ok := c.Get("domain-b|u1"); !ok {
		t.Fatal("domain-b entry should remain")
	}
	c.Clear()
	if c.Len() != 0 {
		t.Fatalf("len after Clear = %d, want 0", c.Len())
	}
}
