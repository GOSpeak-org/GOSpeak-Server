package audit

import (
	"fmt"
	"sync"
	"testing"

	"GOSpeak/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func newRaceTestService(t *testing.T) *Service {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.AuditLog{}); err != nil {
		t.Fatalf("migrate audit log: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	s := NewService(db)
	if s == nil {
		t.Fatal("nil audit service")
	}
	return s
}

// TestLogConcurrentWithStop_NoPanic 复现「Log 在锁外读取 closed 后发送」的竞态：
// 多个 writer 持续 Log 的同时并发调用 Stop，旧实现会 send on closed channel panic。
// 该测试在 -race 下运行，同时覆盖 s.closed 的数据竞争。
func TestLogConcurrentWithStop_NoPanic(t *testing.T) {
	s := newRaceTestService(t)

	const writers = 8
	const perWriter = 300

	var writersWG sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < writers; i++ {
		writersWG.Add(1)
		go func(i int) {
			defer writersWG.Done()
			<-start
			for j := 0; j < perWriter; j++ {
				s.Log(Entry{
					ActorUUID:  fmt.Sprintf("actor-%d", i),
					Action:     ActionMuteUser,
					TargetType: TargetUser,
					TargetID:   fmt.Sprintf("target-%d-%d", i, j),
					Success:    true,
				})
			}
		}(i)
	}

	var stopWG sync.WaitGroup
	for i := 0; i < 4; i++ {
		stopWG.Add(1)
		go func() {
			defer stopWG.Done()
			<-start
			s.Stop()
		}()
	}

	close(start)
	stopWG.Wait()
	writersWG.Wait()

	// 停止后再调用 Log 必须安全返回（不得 panic）。
	s.Log(Entry{Action: ActionMuteUser, TargetType: TargetUser, TargetID: "after-stop"})
	s.Stop()
}

// TestLogAfterStop_IsDropped 确认 Stop 之后的 Log 完全不写库。
func TestLogAfterStop_IsDropped(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.AuditLog{}); err != nil {
		t.Fatalf("migrate audit log: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	s := NewService(db)
	s.Stop()
	s.Log(Entry{Action: ActionMuteUser, TargetType: TargetUser, TargetID: "after-stop"})

	var count int64
	if err := db.Model(&model.AuditLog{}).Count(&count).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("audit record written after Stop: %d", count)
	}
}
