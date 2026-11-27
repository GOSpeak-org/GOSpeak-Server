package repository

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"GOSpeak/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupPivotScopeDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "pivot.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	if err := db.AutoMigrate(&model.Message{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	return db
}

// TestMessageRepository_ListBeforePivotUsesCallerScope 复现审查缺陷：
// listBefore 用 r.db 查 pivot，绕过调用方的房间/会话条件与事务上下文。
// 正确实现下，不属于调用方作用域的 beforeUUID 必须查不到（ErrRecordNotFound）。
func TestMessageRepository_ListBeforePivotUsesCallerScope(t *testing.T) {
	db := setupPivotScopeDB(t)
	repo := NewMessageRepository(db)

	pivot := &model.Message{RoomUUID: "room-a", AuthorID: "u1", Content: "pivot", CreatedAt: time.Now()}
	if err := repo.Create(pivot); err != nil {
		t.Fatalf("create pivot: %v", err)
	}
	olderOtherRoom := &model.Message{RoomUUID: "room-b", AuthorID: "u1", Content: "older", CreatedAt: time.Now().Add(-time.Hour)}
	if err := repo.Create(olderOtherRoom); err != nil {
		t.Fatalf("create room-b message: %v", err)
	}

	// 旧实现会用 r.db 找到 room-a 的 pivot，从而把 room-b 的历史消息当成分页结果返回。
	_, _, err := repo.ListBefore("room-b", pivot.UUID, 10)
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("pivot outside caller scope must not resolve, got err=%v", err)
	}
}

// TestMessageRepository_ListBeforePivotWithinScopeKeepsPaging 确认修复后同房间分页逻辑不变。
func TestMessageRepository_ListBeforePivotWithinScopeKeepsPaging(t *testing.T) {
	db := setupPivotScopeDB(t)
	repo := NewMessageRepository(db)

	base := time.Now().Add(-time.Hour)
	msgs := make([]*model.Message, 0, 4)
	for i := 0; i < 4; i++ {
		m := &model.Message{
			RoomUUID: "room-c", AuthorID: "u1", Content: "m",
			CreatedAt: base.Add(time.Duration(i) * time.Second),
		}
		if err := repo.Create(m); err != nil {
			t.Fatalf("create message: %v", err)
		}
		msgs = append(msgs, m)
	}

	items, hasMore, err := repo.ListBefore("room-c", msgs[3].UUID, 2)
	if err != nil {
		t.Fatalf("ListBefore: %v", err)
	}
	if !hasMore {
		t.Fatal("want hasMore for 3 older messages with limit 2")
	}
	if len(items) != 2 {
		t.Fatalf("want 2 messages, got %d", len(items))
	}
	if items[0].UUID != msgs[1].UUID || items[1].UUID != msgs[2].UUID {
		t.Fatalf("unexpected page: %s,%s want %s,%s", items[0].UUID, items[1].UUID, msgs[1].UUID, msgs[2].UUID)
	}
}
