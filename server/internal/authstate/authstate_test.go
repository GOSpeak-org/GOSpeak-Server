package authstate

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"GOSpeak/internal/config"
	"GOSpeak/internal/logger"

	"github.com/sirupsen/logrus"
)

var errKeyExists = errors.New("signing key exists")

type fakeBackend struct {
	activeKey string
	createdAt int64
	history   []string
	setCalls  int

	// 故障注入：非 nil 时对应方法返回该错误（用于轮换失败路径）。
	getKeyErr     error
	addHistoryErr error
	historyErr    error
	updateErr     error
	updateCalls   int

	blacklist map[string]time.Time
	families  map[string]bool
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{
		blacklist: make(map[string]time.Time),
		families:  make(map[string]bool),
	}
}

func (f *fakeBackend) BlacklistToken(jti string, remaining time.Duration) error {
	if jti != "" && remaining > 0 {
		f.blacklist[jti] = time.Now().Add(remaining)
	}
	return nil
}

func (f *fakeBackend) IsBlacklisted(jti string) bool {
	ok, _ := f.IsBlacklistedErr(jti)
	return ok
}

func (f *fakeBackend) IsBlacklistedErr(jti string) (bool, error) {
	exp, ok := f.blacklist[jti]
	return ok && time.Now().Before(exp), nil
}

func (f *fakeBackend) GetSigningKey() (string, bool, error) {
	if f.getKeyErr != nil {
		return "", false, f.getKeyErr
	}
	if f.activeKey == "" {
		return "", false, nil
	}
	return f.activeKey, true, nil
}

func (f *fakeBackend) SetSigningKey(key string, createdAtUnix int64) error {
	f.setCalls++
	if f.activeKey != "" {
		return errKeyExists
	}
	f.activeKey = key
	f.createdAt = createdAtUnix
	return nil
}

func (f *fakeBackend) UpdateSigningKey(key string, createdAtUnix int64) error {
	f.updateCalls++
	if f.updateErr != nil {
		return f.updateErr
	}
	f.history = append(f.history, f.activeKey)
	f.activeKey = key
	f.createdAt = createdAtUnix
	return nil
}

func (f *fakeBackend) GetCreatedAt() (int64, bool, error) {
	return f.createdAt, f.createdAt != 0, nil
}

func (f *fakeBackend) AddHistoryKey(key string) error {
	if f.addHistoryErr != nil {
		return f.addHistoryErr
	}
	for _, k := range f.history {
		if k == key {
			return nil
		}
	}
	f.history = append(f.history, key)
	return nil
}

func (f *fakeBackend) HistoryKeys() ([]string, error) {
	if f.historyErr != nil {
		return nil, f.historyErr
	}
	return append([]string(nil), f.history...), nil
}

func (f *fakeBackend) MarkRefreshFamilyUsed(family string, _ time.Duration) (bool, error) {
	if f.families[family] {
		return false, nil
	}
	f.families[family] = true
	return true, nil
}

func (f *fakeBackend) IsRefreshFamilyUsed(family string) (bool, error) {
	return f.families[family], nil
}

func (f *fakeBackend) RevokeRefreshFamily(family string) error {
	f.families[family] = true
	return nil
}

func (f *fakeBackend) Backend() string { return "fake" }

func resetAuthState(t *testing.T) {
	t.Helper()
	oldCfg := jwtCfg
	oldProd := production
	oldBackend := currentBackend()
	t.Cleanup(func() {
		keyMu.Lock()
		jwtCfg = oldCfg
		keyMu.Unlock()
		production = oldProd
		SetBackend(oldBackend)
	})
	Configure(&config.Config{JWTKey: "static-key", JWTKeyTTL: "24h"})
	production = false
	SetBackend(nil)
	memoryBlacklist.Lock()
	memoryBlacklist.m = make(map[string]time.Time)
	memoryBlacklist.Unlock()
}

func TestGetSigningKey_DevUsesStaticKey(t *testing.T) {
	resetAuthState(t)
	if got := string(GetSigningKey()); got != "static-key" {
		t.Fatalf("dev signing key = %q, want static-key", got)
	}
}

func TestGetSigningKey_ProductionCreatesSharedKey(t *testing.T) {
	resetAuthState(t)
	production = true
	b := newFakeBackend()
	SetBackend(b)

	first := GetSigningKey()
	second := GetSigningKey()
	if string(first) != string(second) {
		t.Fatal("signing key changed between calls")
	}
	if len(first) == 0 {
		t.Fatal("expected a generated signing key")
	}
	if b.setCalls != 1 {
		t.Fatalf("SetSigningKey calls = %d, want 1", b.setCalls)
	}
	if keys := GetAllSigningKeys(); len(keys) == 0 {
		t.Fatal("expected signing keys")
	}
}

func TestRotateSigningKey_KeepsHistory(t *testing.T) {
	resetAuthState(t)
	production = true
	b := newFakeBackend()
	SetBackend(b)

	old := GetSigningKey()
	next, err := RotateSigningKey()
	if err != nil {
		t.Fatalf("RotateSigningKey: %v", err)
	}
	if string(old) == string(next) {
		t.Fatal("rotated key must differ")
	}
	if b.activeKey != string(next) {
		t.Fatalf("active key = %q, want %q", b.activeKey, next)
	}
	found := false
	for _, k := range GetAllSigningKeys() {
		if string(k) == string(old) {
			found = true
		}
	}
	if !found {
		t.Fatal("old key missing from history")
	}
}

func TestBlacklistAndRefreshFamily_MemoryFallback(t *testing.T) {
	resetAuthState(t)
	if err := BlacklistToken("jti-1", time.Minute); err != nil {
		t.Fatalf("blacklist: %v", err)
	}
	if !IsBlacklisted("jti-1") {
		t.Fatal("memory fallback must blacklist the jti")
	}
	if revoked, err := IsBlacklistedErr("jti-1"); err != nil || !revoked {
		t.Fatalf("IsBlacklistedErr = %v, %v; want true, nil", revoked, err)
	}

	marked, err := MarkRefreshFamilyUsed("fam-1")
	if err != nil || !marked {
		t.Fatalf("first family mark = %v, %v; want true, nil", marked, err)
	}
	marked, err = MarkRefreshFamilyUsed("fam-1")
	if err != nil || marked {
		t.Fatalf("second family mark = %v, %v; want false, nil", marked, err)
	}
	if used, _ := IsRefreshFamilyUsed("fam-1"); !used {
		t.Fatal("family should be marked used")
	}
}

func TestBlacklistAndRefreshFamily_Backend(t *testing.T) {
	resetAuthState(t)
	b := newFakeBackend()
	SetBackend(b)

	if err := BlacklistToken("jti-2", time.Minute); err != nil {
		t.Fatalf("blacklist: %v", err)
	}
	if !IsBlacklisted("jti-2") {
		t.Fatal("expected blacklisted via backend")
	}

	marked, err := MarkRefreshFamilyUsed("fam-2")
	if err != nil || !marked {
		t.Fatalf("first family mark = %v, %v; want true, nil", marked, err)
	}
	marked, err = MarkRefreshFamilyUsed("fam-2")
	if err != nil || marked {
		t.Fatalf("second family mark = %v, %v; want false, nil", marked, err)
	}
}

// 审查项 rev-auth-be：历史键写入失败时，轮换必须中止并保留 active key。
// 若继续替换 active key，旧 token 在过渡期会因缺历史键而验签失败（ParseToken
// 只按 active + history 验签），等于把所有在线会话静默踢下线。
func TestRotateSigningKey_AbortsWhenHistoryWriteFails(t *testing.T) {
	resetAuthState(t)
	production = true
	b := newFakeBackend()
	SetBackend(b)

	old := string(GetSigningKey())
	if old == "" {
		t.Fatal("expected an initial signing key")
	}
	b.addHistoryErr = errors.New("kv write failed")
	b.updateCalls = 0

	got, err := RotateSigningKey()
	if err == nil {
		t.Fatal("expected rotation to be aborted")
	}
	if !errors.Is(err, ErrRotationAborted) {
		t.Fatalf("error should wrap ErrRotationAborted, got %v", err)
	}
	if string(got) != old {
		t.Fatalf("returned key = %q, want current active key %q", got, old)
	}
	if b.activeKey != old {
		t.Fatalf("active key = %q, want unchanged %q", b.activeKey, old)
	}
	if b.updateCalls != 0 {
		t.Fatalf("UpdateSigningKey must not be called when backup fails, calls = %d", b.updateCalls)
	}
	// 旧 key 仍必须可验签：在线会话不能被踢下线。
	found := false
	for _, k := range GetAllSigningKeys() {
		if string(k) == old {
			found = true
		}
	}
	if !found {
		t.Fatal("old key must remain verifiable after aborted rotation")
	}
}

// active key 读取失败时同样中止：状态未知时替换签名键太危险。
func TestRotateSigningKey_AbortsWhenActiveKeyReadFails(t *testing.T) {
	resetAuthState(t)
	production = true
	b := newFakeBackend()
	SetBackend(b)

	old := string(GetSigningKey())
	b.getKeyErr = errors.New("kv read failed")
	b.updateCalls = 0

	got, err := RotateSigningKey()
	if err == nil || !errors.Is(err, ErrRotationAborted) {
		t.Fatalf("expected ErrRotationAborted, got key=%q err=%v", got, err)
	}
	if got != nil {
		t.Fatalf("key is unknown when the active-key read fails, got %q", got)
	}
	if b.activeKey != old {
		t.Fatalf("active key = %q, want unchanged %q", b.activeKey, old)
	}
	if b.updateCalls != 0 {
		t.Fatalf("UpdateSigningKey must not be called, calls = %d", b.updateCalls)
	}
}

// 中止轮换的 ERROR 日志必须可定位故障，但不能出现密钥明文。
func TestRotateSigningKey_AbortLogHasNoKeyMaterial(t *testing.T) {
	resetAuthState(t)
	production = true
	b := newFakeBackend()
	SetBackend(b)

	old := string(GetSigningKey())

	var buf bytes.Buffer
	prevOut := logger.L().Out
	prevLevel := logger.L().Level
	prevFormatter := logger.L().Formatter
	logger.L().SetOutput(&buf)
	logger.L().SetLevel(logrus.ErrorLevel)
	logger.L().SetFormatter(&logrus.JSONFormatter{})
	t.Cleanup(func() {
		logger.L().SetOutput(prevOut)
		logger.L().SetLevel(prevLevel)
		logger.L().SetFormatter(prevFormatter)
	})

	b.addHistoryErr = errors.New("kv write failed")
	if _, err := RotateSigningKey(); err == nil {
		t.Fatal("expected rotation to be aborted")
	}

	out := buf.String()
	if !strings.Contains(out, "rotation aborted") {
		t.Fatalf("expected an ERROR log about the aborted rotation, got %q", out)
	}
	if !strings.Contains(out, "level=error") && !strings.Contains(out, "\"level\":\"error\"") {
		t.Fatalf("aborted rotation must be logged at ERROR level, got %q", out)
	}
	if strings.Contains(out, old) {
		t.Fatalf("log leaked signing key material: %q", out)
	}
}

// 历史键读取失败必须 fail-closed：错误不能被当成「没有历史键」而只返回 active key，
// 否则轮换前签发的 token 会被误判为签名无效，且存储故障被静默掩盖。
func TestGetAllSigningKeys_FailsClosedWhenHistoryReadFails(t *testing.T) {
	resetAuthState(t)
	production = true
	b := newFakeBackend()
	SetBackend(b)

	active := string(GetSigningKey())
	if active == "" {
		t.Fatal("expected an initial signing key")
	}
	b.historyErr = errors.New("kv read failed")

	if keys := GetAllSigningKeys(); len(keys) != 0 {
		t.Fatalf("history read failure must reject all keys (fail-closed), got %d keys", len(keys))
	}

	// 故障恢复后必须重新返回 active key，证明上面的空集只由错误触发。
	b.historyErr = nil
	keys := GetAllSigningKeys()
	if len(keys) == 0 || string(keys[0]) != active {
		t.Fatalf("after recovery keys = %v, want active key first", keys)
	}
}
