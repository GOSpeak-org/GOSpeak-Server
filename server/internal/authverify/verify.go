// Package authverify 提供传输无关的 access token 校验，供 HTTP 中间件与 WS 升级共用。
package authverify

import (
	"sync"
	"time"

	"GOSpeak/internal/pkg"
)

// BlacklistChecker 校验 token 是否已吊销。查询出错时调用方必须 fail-closed。
type BlacklistChecker func(key string) (bool, error)

// TokenVersionChecker 查询用户当前 TokenVersion；改密/改角色后旧 token 失效。
type TokenVersionChecker interface {
	GetTokenVersionByUUID(userUUID string) (uint, error)
}

// Dependencies 聚合 token 校验所需的业务实现，由组合根注入。
type Dependencies struct {
	BlacklistChecker    BlacklistChecker
	TokenVersionChecker TokenVersionChecker
}

var (
	depsMu sync.RWMutex
	deps   Dependencies
)

// Configure 合并 token 校验依赖（零值字段不覆盖既有注入），生产启动时调用一次。
func Configure(d Dependencies) {
	depsMu.Lock()
	defer depsMu.Unlock()
	if d.BlacklistChecker != nil {
		deps.BlacklistChecker = d.BlacklistChecker
	}
	if d.TokenVersionChecker != nil {
		deps.TokenVersionChecker = d.TokenVersionChecker
	}
}

func currentDeps() Dependencies {
	depsMu.RLock()
	defer depsMu.RUnlock()
	return deps
}

// SetTokenVersionChecker 注入 token 版本查询实现（测试缝；生产路径走 Configure）。
func SetTokenVersionChecker(c TokenVersionChecker) {
	depsMu.Lock()
	deps.TokenVersionChecker = c
	depsMu.Unlock()
}

// tokenVersionCacheTTL 缩短 DB 抖动对每个请求的影响；改密/换角色后最多延迟一个 TTL 生效。
const tokenVersionCacheTTL = 500 * time.Millisecond

// maxTokenVersionCacheEntries 限制活跃用户缓存上限，防止热点用户无限累积。
const maxTokenVersionCacheEntries = 4096

var tokenVersionCache = pkg.NewTTLCache[string, uint](tokenVersionCacheTTL, maxTokenVersionCacheEntries)

// InvalidateTokenVersion 在改密/改角色后清除 token 版本缓存，
// 让下一次鉴权立即从 DB 读取最新版本，消除缓存旧值窗口。
func InvalidateTokenVersion(userUUID string) {
	tokenVersionCache.Delete(userUUID)
}

// VerifyAccessToken 校验 access token：签名 → token_type → user_uuid → 过期 → 黑名单 → TokenVersion。
func VerifyAccessToken(tokenStr string) (*pkg.Claims, pkg.ErrCode) {
	claims, err := pkg.ParseToken(tokenStr)
	if err != nil {
		return nil, pkg.TOKEN_WRONG
	}
	if claims == nil || claims.TokenType != pkg.AccessTokenType {
		return nil, pkg.TOKEN_WRONG
	}
	if claims.UserUUID == "" {
		return nil, pkg.TOKEN_WRONG
	}
	if pkg.IsTokenExpired(claims) {
		return nil, pkg.TOKEN_EXPIRED
	}
	d := currentDeps()
	if checker := d.BlacklistChecker; checker != nil {
		if revoked, err := checker(claims.ID); err != nil {
			return nil, pkg.INTERNAL_ERROR
		} else if revoked {
			return nil, pkg.TOKEN_REVOKED
		}
	}
	if d.TokenVersionChecker != nil {
		currentVersion, err := cachedTokenVersion(claims.UserUUID)
		if err != nil {
			return nil, pkg.INTERNAL_ERROR
		}
		if currentVersion != claims.TokenVersion {
			return nil, pkg.TOKEN_REVOKED
		}
	}
	return claims, pkg.SUCCESS
}

// cachedTokenVersion 查询 TokenVersion，并做短 TTL 内存缓存避免每次请求都打 DB。
func cachedTokenVersion(userUUID string) (uint, error) {
	if version, ok := tokenVersionCache.Get(userUUID); ok {
		return version, nil
	}
	version, err := currentDeps().TokenVersionChecker.GetTokenVersionByUUID(userUUID)
	if err != nil {
		return 0, err
	}
	tokenVersionCache.Set(userUUID, version)
	return version, nil
}
