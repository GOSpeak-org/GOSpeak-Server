package authverify

import (
	"errors"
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

// resetState 隔离包级注入状态与 token 版本缓存，避免测试相互污染。
func resetState(t *testing.T) {
	t.Helper()
	original := currentDeps()
	originalCache := tokenVersionCache
	depsMu.Lock()
	deps = Dependencies{}
	depsMu.Unlock()
	tokenVersionCache = pkg.NewTTLCache[string, uint](tokenVersionCacheTTL, maxTokenVersionCacheEntries)
	t.Cleanup(func() {
		depsMu.Lock()
		deps = original
		depsMu.Unlock()
		tokenVersionCache = originalCache
	})
}

func TestCachedTokenVersion_CachesAndInvalidates(t *testing.T) {
	resetState(t)
	checker := &countingTokenVersionChecker{version: 1}
	SetTokenVersionChecker(checker)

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

func TestVerifyAccessToken_AcceptsAccess(t *testing.T) {
	resetState(t)
	access, err := pkg.GenerateToken("alice", "Alice", "uuid-alice", "user", 1)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if _, code := VerifyAccessToken(access); code != pkg.SUCCESS {
		t.Fatalf("expected access token accepted, got code=%d", code)
	}
}

func TestVerifyAccessToken_RejectsMissingUserUUID(t *testing.T) {
	resetState(t)
	access, err := pkg.GenerateToken("alice", "Alice", "", "user", 1)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if _, code := VerifyAccessToken(access); code != pkg.TOKEN_WRONG {
		t.Fatalf("expected access token rejected without user_uuid, got code=%d", code)
	}
}

func TestVerifyAccessToken_RejectsRefreshToken(t *testing.T) {
	resetState(t)
	refresh, err := pkg.GenerateRefreshToken("alice", "Alice", "uuid-alice", "user", 1)
	if err != nil {
		t.Fatalf("GenerateRefreshToken: %v", err)
	}
	claims, code := VerifyAccessToken(refresh)
	if code != pkg.TOKEN_WRONG {
		t.Fatalf("expected TOKEN_WRONG, got code=%d", code)
	}
	if claims != nil {
		t.Fatalf("expected nil claims, got %#v", claims)
	}
}

func TestVerifyAccessToken_RejectsBlacklistedToken(t *testing.T) {
	resetState(t)
	access, err := pkg.GenerateToken("alice", "Alice", "uuid-alice", "user", 1)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	Configure(Dependencies{BlacklistChecker: func(key string) (bool, error) {
		return key != "", nil
	}})
	claims, code := VerifyAccessToken(access)
	if code != pkg.TOKEN_REVOKED || claims != nil {
		t.Fatalf("expected (nil, TOKEN_REVOKED), got (%#v, %d)", claims, code)
	}
}

func TestVerifyAccessToken_BlacklistErrorFailsClosed(t *testing.T) {
	resetState(t)
	access, err := pkg.GenerateToken("alice", "Alice", "uuid-alice", "user", 1)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	Configure(Dependencies{BlacklistChecker: func(string) (bool, error) {
		return false, errors.New("backend down")
	}})
	if _, code := VerifyAccessToken(access); code != pkg.INTERNAL_ERROR {
		t.Fatalf("blacklist backend error must fail closed with INTERNAL_ERROR, got %d", code)
	}
}

func TestVerifyAccessToken_RejectsStaleTokenVersion(t *testing.T) {
	resetState(t)
	access, err := pkg.GenerateToken("alice", "Alice", "uuid-alice", "user", 1)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	Configure(Dependencies{TokenVersionChecker: &countingTokenVersionChecker{version: 2}})
	if _, code := VerifyAccessToken(access); code != pkg.TOKEN_REVOKED {
		t.Fatalf("stale token_version must be revoked, got %d", code)
	}
}
