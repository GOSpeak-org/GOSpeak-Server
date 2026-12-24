package middleware

import (
	"sync"
	"testing"

	"GOSpeak/internal/pkg"
)

type countingTokenVersionChecker struct {
	mu      sync.Mutex
	calls   int
	version uint
}

func (c *countingTokenVersionChecker) GetTokenVersionByUUID(string) (uint, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return c.version, nil
}

func TestCachedTokenVersion_CachesAndInvalidates(t *testing.T) {
	original := tokenVersionCache
	tokenVersionCache = pkg.NewTTLCache[string, uint](tokenVersionCacheTTL, maxTokenVersionCacheEntries)
	t.Cleanup(func() { tokenVersionCache = original })

	checker := &countingTokenVersionChecker{version: 1}
	SetTokenVersionChecker(checker)
	t.Cleanup(func() { SetTokenVersionChecker(nil) })

	if v, err := cachedTokenVersion("alice"); err != nil || v != 1 {
		t.Fatalf("first = (%d, %v), want (1, nil)", v, err)
	}
	checker.mu.Lock()
	checker.version = 2
	checker.mu.Unlock()
	if v, _ := cachedTokenVersion("alice"); v != 1 {
		t.Fatalf("cached value = %d, want 1", v)
	}
	checker.mu.Lock()
	calls := checker.calls
	checker.mu.Unlock()
	if calls != 1 {
		t.Fatalf("checker calls = %d, want 1 while cached", calls)
	}

	InvalidateTokenVersion("alice")
	if v, err := cachedTokenVersion("alice"); err != nil || v != 2 {
		t.Fatalf("after invalidate = (%d, %v), want (2, nil)", v, err)
	}
}
