package repository

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"GOSpeak/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// sqlCaptureLogger 记录执行的 SQL，用于断言 Upsert 生成的语句形态。
type sqlCaptureLogger struct {
	mu   sync.Mutex
	sqls []string
}

func (l *sqlCaptureLogger) LogMode(logger.LogLevel) logger.Interface      { return l }
func (l *sqlCaptureLogger) Info(context.Context, string, ...interface{})  {}
func (l *sqlCaptureLogger) Warn(context.Context, string, ...interface{})  {}
func (l *sqlCaptureLogger) Error(context.Context, string, ...interface{}) {}

func (l *sqlCaptureLogger) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	l.mu.Lock()
	l.sqls = append(l.sqls, sql)
	l.mu.Unlock()
}

func (l *sqlCaptureLogger) reset() {
	l.mu.Lock()
	l.sqls = nil
	l.mu.Unlock()
}

func (l *sqlCaptureLogger) contains(substr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, sql := range l.sqls {
		if strings.Contains(sql, substr) {
			return true
		}
	}
	return false
}

func (l *sqlCaptureLogger) joined() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.sqls, " | ")
}

func TestMuteRepository_UpsertUsesSingleOnConflictStatement(t *testing.T) {
	capture := &sqlCaptureLogger{}
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: capture})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	if err := db.AutoMigrate(&model.Mute{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	repo := NewMuteRepository(db)

	expires := time.Now().Add(time.Minute)
	first := &model.Mute{UserUUID: "user-1", Duration: 60, ExpiresAt: &expires, Reason: "first"}
	if err := repo.Upsert(first); err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	if first.ID == 0 {
		t.Fatal("insert path must backfill id")
	}

	capture.reset()
	later := time.Now().Add(time.Hour)
	second := &model.Mute{UserUUID: "user-1", Duration: 3600, ExpiresAt: &later, Reason: "second"}
	if err := repo.Upsert(second); err != nil {
		t.Fatalf("conflicting upsert: %v", err)
	}

	// 旧实现是 DELETE + INSERT 两条语句；单语句 upsert 必须出现 ON CONFLICT ... DO UPDATE。
	if !capture.contains("ON CONFLICT") || !capture.contains("DO UPDATE") {
		t.Fatalf("upsert must be a single ON CONFLICT DO UPDATE statement, got: %s", capture.joined())
	}
	if capture.contains("DELETE") {
		t.Fatalf("upsert must not delete the previous row first, got: %s", capture.joined())
	}

	// 覆盖语义：仍只有一行，内容取最新值，uuid 保持不变。
	var rows []model.Mute
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("list mutes: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("want 1 mute row, got %d", len(rows))
	}
	if rows[0].Reason != "second" || rows[0].Duration != 3600 {
		t.Fatalf("upsert did not overwrite: %+v", rows[0])
	}
	if rows[0].UUID != first.UUID || second.ID != rows[0].ID || second.UUID != rows[0].UUID {
		t.Fatalf("conflict path must expose persisted identity: row=%+v second=%+v first=%+v", rows[0], second, first)
	}
}

// TestMuteRepository_UpsertConcurrentNoUniqueViolation 并发禁言同一用户：
// 旧实现「先删后插」在并发下会撞 mutes.user_uuid 唯一索引；单语句 upsert 不会。
func TestMuteRepository_UpsertConcurrentNoUniqueViolation(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "mute-concurrent.db") +
		"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(4)
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	if err := db.AutoMigrate(&model.Mute{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	repo := NewMuteRepository(db)

	const workers = 6
	const rounds = 3
	errs := make([]error, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			for r := 0; r < rounds; r++ {
				expires := time.Now().Add(time.Duration(i+1) * time.Minute)
				if err := repo.Upsert(&model.Mute{
					UserUUID: "same-user", Duration: int64(i + 1),
					ExpiresAt: &expires, Reason: fmt.Sprintf("worker-%d-%d", i, r),
				}); err != nil {
					errs[i] = err
					return
				}
			}
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: concurrent upsert failed (unique violation?): %v", i, err)
		}
	}
	var rows []model.Mute
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("list mutes: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("concurrent upserts must leave exactly 1 row, got %d", len(rows))
	}
}
