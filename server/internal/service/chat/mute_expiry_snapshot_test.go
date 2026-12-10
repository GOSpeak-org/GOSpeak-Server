package chat

import (
	"GOSpeak/internal/service/events"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"GOSpeak/internal/model"
	"GOSpeak/internal/repository"

	"gorm.io/gorm"
)

type muteEventRecorder struct {
	mu     sync.Mutex
	events []string
	users  []string
}

func (r *muteEventRecorder) PublishInternal(_ context.Context, event string, payload interface{}) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
	if p, ok := payload.(events.MuteExpiredPayload); ok {
		r.users = append(r.users, p.UserUUID)
	}
	return nil
}

func (r *muteEventRecorder) countFor(userUUID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, u := range r.users {
		if u == userUUID {
			n++
		}
	}
	return n
}

func newMuteSnapshotTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := newMuteServiceTestDB(t)
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	return db
}

// TestMuteService_ListActiveMutes_UsesSameTimeSnapshot 复现审查缺陷：
// 旧实现先 ListExpired() 再独立 DeleteExpired()，两次各自 time.Now()；
// 两次调用之间到期的禁言会被 DeleteExpired 删掉却不在 expired 列表里，
// 于是 mute:expired 事件永久漏发（记录没了，用户却没被广播解禁）。
//
// 测试在 ListExpired 的查询回调里插入一条「快照之后才到期」的记录，
// 精确复现这个时间窗口。
func TestMuteService_ListActiveMutes_UsesSameTimeSnapshot(t *testing.T) {
	db := newMuteSnapshotTestDB(t)
	muteRepo := repository.NewMuteRepository(db)
	svc := NewMuteService(muteRepo, repository.NewUserRepository(db))

	expiredAt := time.Now().Add(-time.Minute)
	if err := muteRepo.Create(&model.Mute{
		UserUUID: "user-expired", Duration: 60, ExpiresAt: &expiredAt, Reason: "expired",
	}); err != nil {
		t.Fatalf("seed expired mute: %v", err)
	}

	injected := false
	var injectErr error
	if err := db.Callback().Query().After("gorm:query").Register("test:inject_late_expiry_mute", func(tx *gorm.DB) {
		if injected || !strings.Contains(tx.Statement.SQL.String(), "permanent") {
			return
		}
		injected = true
		justExpired := time.Now().Add(-time.Millisecond)
		injectErr = db.Session(&gorm.Session{NewDB: true}).Create(&model.Mute{
			UserUUID: "user-late-expiry", Duration: 60, ExpiresAt: &justExpired,
			Reason: "expired after snapshot",
		}).Error
	}); err != nil {
		t.Fatalf("register query callback: %v", err)
	}

	recorder := &muteEventRecorder{}
	svc.SetEventBus(recorder)

	active, err := svc.ListActiveMutes()
	if err != nil {
		t.Fatalf("ListActiveMutes: %v", err)
	}
	if injectErr != nil {
		t.Fatalf("inject late-expiry mute: %v", injectErr)
	}
	if !injected {
		t.Fatal("test setup broken: late-expiry mute was not injected during ListExpired")
	}
	if recorder.countFor("user-expired") != 1 {
		t.Fatalf("expired mute must publish exactly one %s event, got %d", events.EventMuteExpired, recorder.countFor("user-expired"))
	}

	if _, err := muteRepo.GetByUserUUID("user-expired"); err == nil {
		t.Fatal("expired mute record must be deleted")
	}
	// 关键断言：快照之后才到期的记录不得被静默删除（旧实现会在这里丢事件）。
	if _, err := muteRepo.GetByUserUUID("user-late-expiry"); err != nil {
		t.Fatalf("mute that expired after the snapshot must survive this scan (it is handled next scan), got %v", err)
	}
	if recorder.countFor("user-late-expiry") != 0 {
		t.Fatalf("must not publish expiry for a mute outside the snapshot, got %d", recorder.countFor("user-late-expiry"))
	}
	for _, m := range active {
		if m.UserUUID == "user-late-expiry" || m.UserUUID == "user-expired" {
			t.Fatalf("expired mute leaked into active list: %+v", m)
		}
	}

	// 下一轮扫描：签入快照，正常删除并补发事件（证明不会被静默丢弃）。
	if _, err := svc.ListActiveMutes(); err != nil {
		t.Fatalf("second ListActiveMutes: %v", err)
	}
	if _, err := muteRepo.GetByUserUUID("user-late-expiry"); err == nil {
		t.Fatal("late-expiry mute must be cleaned on the next scan")
	}
	if recorder.countFor("user-late-expiry") != 1 {
		t.Fatalf("late-expiry mute must publish exactly one %s event on the next scan, got %d", events.EventMuteExpired, recorder.countFor("user-late-expiry"))
	}
}

// TestMuteService_ListActiveMutes_KeepsRemutedUser 防止「按 UUID 精确删除」误删
// 扫描窗口内被重新禁言的新记录。
func TestMuteService_ListActiveMutes_KeepsRemutedUser(t *testing.T) {
	db := newMuteSnapshotTestDB(t)
	muteRepo := repository.NewMuteRepository(db)
	svc := NewMuteService(muteRepo, repository.NewUserRepository(db))

	expiredAt := time.Now().Add(-time.Minute)
	if err := muteRepo.Create(&model.Mute{
		UserUUID: "user-remuted", Duration: 60, ExpiresAt: &expiredAt, Reason: "expired",
	}); err != nil {
		t.Fatalf("seed expired mute: %v", err)
	}

	reMuted := false
	var reMuteErr error
	if err := db.Callback().Query().After("gorm:query").Register("test:remute_during_scan", func(tx *gorm.DB) {
		if reMuted || !strings.Contains(tx.Statement.SQL.String(), "permanent") {
			return
		}
		reMuted = true
		// 模拟管理员在扫描窗口内重新禁言：旧记录被替换成新的到期时间。
		future := time.Now().Add(time.Hour)
		reMuteErr = muteRepo.Upsert(&model.Mute{
			UserUUID: "user-remuted", Duration: 3600, ExpiresAt: &future, Reason: "muted again",
		})
	}); err != nil {
		t.Fatalf("register query callback: %v", err)
	}

	recorder := &muteEventRecorder{}
	svc.SetEventBus(recorder)

	if _, err := svc.ListActiveMutes(); err != nil {
		t.Fatalf("ListActiveMutes: %v", err)
	}
	if reMuteErr != nil {
		t.Fatalf("remute during scan: %v", reMuteErr)
	}
	if !reMuted {
		t.Fatal("test setup broken: remute was not injected")
	}
	mute, err := muteRepo.GetByUserUUID("user-remuted")
	if err != nil {
		t.Fatalf("re-muted record must survive the scan, got %v", err)
	}
	if mute.Permanent || mute.ExpiresAt == nil || !mute.ExpiresAt.After(time.Now()) {
		t.Fatalf("re-muted record was overwritten/deleted: %+v", mute)
	}
	if recorder.countFor("user-remuted") != 0 {
		t.Fatalf("must not publish expiry for a re-muted user, got %d", recorder.countFor("user-remuted"))
	}
}

// TestMuteService_IsMutedBatch_ResolvesIdentity 复现审查缺陷：
// 信令层按 identity（用户名）调用 IsMutedBatch，旧实现把 identity 当 user_uuid 查
// mutes 表，永远查不到 → 成员列表禁言状态恒为 false。
func TestMuteService_IsMutedBatch_ResolvesIdentity(t *testing.T) {
	db := newMuteSnapshotTestDB(t)
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatalf("migrate user: %v", err)
	}
	muteRepo := repository.NewMuteRepository(db)
	userRepo := repository.NewUserRepository(db)
	svc := NewMuteService(muteRepo, userRepo)

	alice := &model.User{Name: "alice"}
	bob := &model.User{Name: "bob"}
	for _, u := range []*model.User{alice, bob} {
		if err := db.Create(u).Error; err != nil {
			t.Fatalf("seed user: %v", err)
		}
	}
	if err := muteRepo.Create(&model.Mute{UserUUID: alice.UUID, Permanent: true, Reason: "spam"}); err != nil {
		t.Fatalf("seed mute: %v", err)
	}

	got, err := svc.IsMutedBatch([]string{"alice", "bob", "ghost"})
	if err != nil {
		t.Fatalf("IsMutedBatch: %v", err)
	}
	if !got["alice"] {
		t.Fatalf("alice is muted but batch returned false: %v", got)
	}
	if got["bob"] {
		t.Fatalf("bob is not muted but batch returned true: %v", got)
	}
	if got["ghost"] {
		t.Fatalf("unknown identity must be treated as not muted: %v", got)
	}

	// 缓存命中路径必须给出同样结果。
	if _, err := svc.IsMutedBatch([]string{"alice"}); err != nil {
		t.Fatalf("cached IsMutedBatch: %v", err)
	}
	again, err := svc.IsMutedBatch([]string{"alice", "bob"})
	if err != nil {
		t.Fatalf("second IsMutedBatch: %v", err)
	}
	if !again["alice"] || again["bob"] {
		t.Fatalf("cached batch result mismatch: %v", again)
	}

	// 单条 identity 查询与批量结果一致。
	muted, _, err := svc.IsMutedByIdentity("alice")
	if err != nil {
		t.Fatalf("IsMutedByIdentity: %v", err)
	}
	if !muted {
		t.Fatal("IsMutedByIdentity(alice) must be muted")
	}
}
