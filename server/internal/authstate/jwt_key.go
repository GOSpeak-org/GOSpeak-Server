package authstate

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"time"

	"GOSpeak/internal/config"
	"GOSpeak/internal/logger"
)

// production marks production mode; it is set by SetProductionMode at startup.
// In production a static default JWT key must never be used.
var production bool

// ErrRotationAborted 表示本轮签名密钥轮换被安全中止：active key 保持不变。
// 调用方（轮换循环）可以据此重试；监控上应把它当成需要人工介入的故障，
// 而不是普通抖动——它通常意味着共享 KV 写入失败。
var ErrRotationAborted = errors.New("JWT signing key rotation aborted, active key kept")

// jwtCfg is captured by Configure so key logic never reads global config.
var jwtCfg *config.Config

// keyMu serializes signing-key reads and rotation so concurrent first starts
// cannot write different keys.
var keyMu sync.Mutex

// Configure captures config for signing-key decisions.
func Configure(c *config.Config) {
	keyMu.Lock()
	jwtCfg = c
	keyMu.Unlock()
}

// SetProductionMode marks the process as running in production.
func SetProductionMode() {
	production = true
}

// GetSigningKey returns the active JWT signing key.
// Development uses the static JWT_KEY so embedded-NATS restarts do not rotate
// the key and force every client to log in again. Production uses the shared
// backend when available and creates a random key on first start.
func GetSigningKey() []byte {
	keyMu.Lock()
	defer keyMu.Unlock()
	if !production {
		return staticKey()
	}
	b := currentBackend()
	if b == nil {
		return staticKey()
	}
	if val, ok, err := b.GetSigningKey(); err == nil && ok && val != "" {
		return []byte(val)
	}
	newKey := randomKey()
	now := time.Now().Unix()
	if err := b.SetSigningKey(newKey, now); err != nil {
		// A concurrent first start may have won; re-read before falling back.
		if val, ok, err2 := b.GetSigningKey(); err2 == nil && ok && val != "" {
			return []byte(val)
		}
		logger.WithComponent("AuthKV").WithError(err).Warn("failed to store JWT signing key")
		return staticKey()
	}
	// 首启路径：新 key 已经是 active，缺历史记录不影响验签（GetAllSigningKeys 会读 active），
	// 但后端写入异常需要可见——这条路径每次进程只走一次，不会刷日志。
	if err := b.AddHistoryKey(newKey); err != nil {
		logger.WithComponent("AuthKV").WithError(err).Warn("record first JWT signing key in history failed; active key is already in use")
	}
	return []byte(newKey)
}

// ShouldRotateKey reports whether the signing key needs rotation.
func ShouldRotateKey() bool {
	if !production {
		return false
	}
	b := currentBackend()
	if b == nil {
		return false
	}
	createdAt, ok, err := b.GetCreatedAt()
	if err != nil {
		// 后端故障时不要每分钟轮换：重复轮换会挤掉历史键、踢掉在线会话。
		logger.WithComponent("AuthKV").WithError(err).Warn("read JWT key age failed, skip rotation this round")
		return false
	}
	if !ok {
		// 尚无创建时间（首次启动），交给 GetSigningKey 写入后再判断。
		return true
	}
	return time.Now().Unix()-createdAt >= int64(keyTTL().Seconds())
}

// RotateSigningKey rotates the signing key: it first preserves the current key
// in the history list (so tokens signed with it keep verifying while they age
// out), then writes a fresh active key.
//
// 失败语义（重要）：历史键写入失败时整轮轮换中止，active key 保持原值。
// 若在这里继续替换 active key，旧 token 在过渡期内会因为历史键缺失而验签失败
// （pkg.ParseToken 只按 active + history 验签），等于把所有在线会话踢下线，
// 而且故障是静默的。err 非 nil 表示本轮没有轮换（包装 ErrRotationAborted），
// 此时返回的 key 是仍然有效的 active key；只有「读 active key 就失败」这一种
// 情况无法得知当前 key，返回 nil。
//
// 原子性说明：history 是只增结构，先写 history 再换 active 是安全的顺序——
// 中途失败只会留下「多一条历史键」，不会出现「旧 key 既不在 active 也不在 history」
// 的丢键窗口；因此本函数不需要回滚，只需要在换键之前完成校验。
func RotateSigningKey() ([]byte, error) {
	keyMu.Lock()
	defer keyMu.Unlock()
	if !production {
		return staticKey(), nil
	}
	b := currentBackend()
	if b == nil {
		return staticKey(), nil
	}

	// 读不到当前 active key 就无法确认旧 key 已被历史键覆盖；宁可不轮换。
	old, oldOK, err := b.GetSigningKey()
	if err != nil {
		logger.WithComponent("AuthKV").WithError(err).Error("read JWT signing key failed; rotation aborted, active key kept")
		return nil, fmt.Errorf("%w: read active key: %w", ErrRotationAborted, err)
	}

	if oldOK && old != "" {
		if err := b.AddHistoryKey(old); err != nil {
			// 关键路径：历史键写失败 → 中止本轮，保留 active key。
			logger.WithComponent("AuthKV").WithError(err).Error("backup JWT signing key to history failed; rotation aborted, active key kept, old tokens stay valid")
			return []byte(old), fmt.Errorf("%w: backup old key: %w", ErrRotationAborted, err)
		}
	}

	newKey := randomKey()
	if err := b.UpdateSigningKey(newKey, time.Now().Unix()); err != nil {
		logger.WithComponent("AuthKV").WithError(err).Warn("JWT signing key rotate failed; keep old key")
		if oldOK && old != "" {
			return []byte(old), fmt.Errorf("%w: activate new key: %w", ErrRotationAborted, err)
		}
		return staticKey(), fmt.Errorf("%w: activate new key: %w", ErrRotationAborted, err)
	}

	// 新 key 已成为 active，GetAllSigningKeys 会从 active 读取它，缺历史记录不影响验签；
	// 下次轮换会重新备份，所以这里只记 Warn，不中止、不回滚。
	if err := b.AddHistoryKey(newKey); err != nil {
		logger.WithComponent("AuthKV").WithError(err).Warn("record rotated JWT signing key in history failed; active key is already in use")
	}
	logger.WithComponent("AuthKV").Infof("JWT signing key rotated, next rotation in %v", keyTTL())
	return []byte(newKey), nil
}

// GetAllSigningKeys returns the active key plus history keys for verification
// after rotations.
func GetAllSigningKeys() [][]byte {
	if !production {
		return [][]byte{staticKey()}
	}
	b := currentBackend()
	if b == nil {
		return [][]byte{staticKey()}
	}
	var keys [][]byte
	active := ""
	if val, ok, err := b.GetSigningKey(); err == nil && ok {
		active = val
		if active != "" {
			keys = append(keys, []byte(active))
		}
	}
	history, err := b.HistoryKeys()
	if err != nil {
		// fail-closed：读不到历史键就无法确认旧 token 能否验签，此时宁可拒绝全部
		// token（ParseToken 在 keys 为空时返回签名错误），也不能只拿 active key
		// 放行——那会让轮换前的旧 token 被误判为签名无效，且掩盖存储故障。
		logger.WithComponent("AuthKV").WithError(err).Error("read JWT signing key history failed; reject all tokens (fail-closed)")
		return nil
	}
	for _, k := range history {
		if k != "" && k != active {
			keys = append(keys, []byte(k))
		}
	}
	if len(keys) > 0 {
		return keys
	}
	return [][]byte{staticKey()}
}

// staticKey reads the static signing key from config. Development falls back
// to a hard-coded default; production panics rather than using it.
func staticKey() []byte {
	key := ""
	if cfg := jwtCfg; cfg != nil {
		key = cfg.JWTKey
	}
	if key == "" || key == "default-secret" {
		if production {
			panic("JWT_KEY must be set in production")
		}
		if key == "" {
			key = "default-secret"
		}
	}
	return []byte(key)
}

// randomKey generates a 32-byte random key as base64.
func randomKey() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		if production {
			panic("crypto/rand unavailable while generating JWT signing key")
		}
		if cfg := jwtCfg; cfg != nil && cfg.JWTKey != "" {
			return cfg.JWTKey
		}
		return "default-secret"
	}
	return base64.StdEncoding.EncodeToString(b)
}

// keyTTL parses JWT_KEY_TTL and defaults to 24h on invalid/empty values.
func keyTTL() time.Duration {
	if cfg := jwtCfg; cfg != nil {
		return cfg.JWTKeyTTLDuration()
	}
	return 24 * time.Hour
}

// histTTL matches the refresh-token window (7 days).
const histTTL = 7 * 24 * time.Hour

var (
	rotationStopMu sync.Mutex
	rotationStopCh chan struct{}
)

// StartKeyRotationLoop checks the signing key every minute and rotates it when
// JWT_KEY_TTL elapses.
func StartKeyRotationLoop() {
	rotationStopMu.Lock()
	defer rotationStopMu.Unlock()
	if rotationStopCh != nil {
		return
	}
	ch := make(chan struct{})
	rotationStopCh = ch
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ch:
				return
			case <-ticker.C:
				if !ShouldRotateKey() {
					continue
				}
				if _, err := RotateSigningKey(); err != nil {
					// 具体原因已在 RotateSigningKey 内按 ERROR/WARN 记录（不含密钥内容）。
					// created_at 没有被更新，下一分钟 ShouldRotateKey 仍会命中 → 自动重试。
					continue
				}
			}
		}
	}()
}

// StopKeyRotationLoop stops the rotation goroutine for graceful shutdown.
func StopKeyRotationLoop() {
	rotationStopMu.Lock()
	defer rotationStopMu.Unlock()
	if rotationStopCh == nil {
		return
	}
	close(rotationStopCh)
	rotationStopCh = nil
}
