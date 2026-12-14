package bus

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

func TestAuthStore_BlacklistAndSigningKey(t *testing.T) {
	es, err := StartEmbeddedServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(es.Shutdown)

	store, err := OpenAuthStore(AuthStoreConfig{
		URL:    es.ClientURL(),
		Prefix: "gospeak_test_auth",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.BlacklistToken("jti-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if !store.IsBlacklisted("jti-1") {
		t.Fatal("expected blacklisted")
	}
	if store.IsBlacklisted("missing") {
		t.Fatal("missing should not blacklist")
	}

	if err := store.SetSigningKey("key-a", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	_ = store.AddHistoryKey("key-a")
	val, ok, err := store.GetSigningKey()
	if err != nil || !ok || val != "key-a" {
		t.Fatalf("signing key=%q ok=%v err=%v", val, ok, err)
	}
	hist, err := store.HistoryKeys()
	if err != nil || len(hist) == 0 || hist[0] != "key-a" {
		t.Fatalf("history=%v err=%v", hist, err)
	}
}

func TestAuthStore_SigningKeyRecordAndLegacyCompat(t *testing.T) {
	es, err := StartEmbeddedServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(es.Shutdown)

	store, err := OpenAuthStore(AuthStoreConfig{
		URL:    es.ClientURL(),
		Prefix: "gospeak_test_auth_legacy",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.SetSigningKey("key-new", 1234567890); err != nil {
		t.Fatal(err)
	}
	val, ok, err := store.GetSigningKey()
	if err != nil || !ok || val != "key-new" {
		t.Fatalf("signing key=%q ok=%v err=%v", val, ok, err)
	}
	created, ok, err := store.GetCreatedAt()
	if err != nil || !ok || created != 1234567890 {
		t.Fatalf("created=%d ok=%v err=%v", created, ok, err)
	}

	// 旧格式（纯字符串 jwt.active + 独立 jwt.created_at）已退役：
	// GetSigningKey 对无法解析的 jwt.active 返回 miss，由轮换流程重建。
	legacy := &AuthStore{kv: store.kv}
	_ = legacy.put("jwt.active", "key-legacy")
	val, ok, err = store.GetSigningKey()
	if err != nil {
		t.Fatalf("legacy signing key err=%v", err)
	}
	if ok && val == "key-legacy" {
		t.Fatalf("legacy plain-string jwt.active must not be accepted, got %q", val)
	}
	_, ok, err = store.GetCreatedAt()
	if err != nil || ok {
		t.Fatalf("legacy created_at must be missing, ok=%v err=%v", ok, err)
	}
}

func newTestAuthStore(t *testing.T) *AuthStore {
	t.Helper()
	es, err := StartEmbeddedServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(es.Shutdown)

	store, err := OpenAuthStore(AuthStoreConfig{
		URL:    es.ClientURL(),
		Prefix: "gospeak_test_auth_cas",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

var errBrokenKV = errors.New("broken kv")

// brokenKV 仅覆盖测试路径使用的 Get，其余方法通过嵌入接口占位。
type brokenKV struct {
	nats.KeyValue
}

func (brokenKV) Get(string) (nats.KeyValueEntry, error) {
	return nil, errBrokenKV
}

func TestAuthStore_SetSigningKeyCAS(t *testing.T) {
	store := newTestAuthStore(t)
	if err := store.SetSigningKey("k1", 1); err != nil {
		t.Fatalf("first set: %v", err)
	}
	if err := store.SetSigningKey("k2", 2); err != ErrSigningKeyExists {
		t.Fatalf("expected ErrSigningKeyExists, got %v", err)
	}
	val, ok, err := store.GetSigningKey()
	if err != nil || !ok || val != "k1" {
		t.Fatalf("signing key=%q ok=%v err=%v, want k1 not overwritten", val, ok, err)
	}
}

func TestAuthStore_UpdateSigningKeyOverwrites(t *testing.T) {
	store := newTestAuthStore(t)
	if err := store.SetSigningKey("k1", 1); err != nil {
		t.Fatalf("first set: %v", err)
	}
	if err := store.UpdateSigningKey("k2", 2); err != nil {
		t.Fatalf("update: %v", err)
	}
	val, ok, err := store.GetSigningKey()
	if err != nil || !ok || val != "k2" {
		t.Fatalf("signing key=%q ok=%v err=%v", val, ok, err)
	}
	created, ok, err := store.GetCreatedAt()
	if err != nil || !ok || created != 2 {
		t.Fatalf("created=%d ok=%v err=%v", created, ok, err)
	}
}

func TestAuthStore_IsBlacklistedErrPropagates(t *testing.T) {
	store := &AuthStore{kv: brokenKV{}}
	if store.IsBlacklisted("jti") {
		t.Fatal("broken store fail-open must return false")
	}
	if _, err := store.IsBlacklistedErr("jti"); err == nil {
		t.Fatal("expected error from broken store")
	}
}

// readFailWriteTrackKV 读取失败并记录是否有写入，用于证明读失败时不会覆盖历史键。
type readFailWriteTrackKV struct {
	nats.KeyValue
	getErr error
	puts   int
}

func (kv *readFailWriteTrackKV) Get(string) (nats.KeyValueEntry, error) {
	return nil, kv.getErr
}

func (kv *readFailWriteTrackKV) Put(string, []byte) (uint64, error) {
	kv.puts++
	return 0, nil
}

func TestAuthStore_AddHistoryKeyDoesNotOverwriteWhenReadFails(t *testing.T) {
	kv := &readFailWriteTrackKV{getErr: errBrokenKV}
	store := &AuthStore{kv: kv}

	if err := store.AddHistoryKey("key-new"); err == nil {
		t.Fatal("AddHistoryKey must return the read error")
	}
	if kv.puts != 0 {
		t.Fatalf("AddHistoryKey must not overwrite history when read fails, Put calls = %d", kv.puts)
	}
}

func TestAuthStore_HistoryKeysPropagatesReadError(t *testing.T) {
	store := &AuthStore{kv: brokenKV{}}
	keys, err := store.HistoryKeys()
	if err == nil {
		t.Fatal("HistoryKeys must return the read error")
	}
	if keys != nil {
		t.Fatalf("HistoryKeys keys = %v, want nil on error", keys)
	}
}
