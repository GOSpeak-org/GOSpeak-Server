package repository

import (
	"testing"
	"time"

	"GOSpeak/internal/model"
)

// TestRoomReadCursorAutoMigrate 覆盖 Task 10 的建表契约：
// room_read_cursors 表由 migrationModels() 注册后自动创建，
// 且 (user_uuid, room_uuid) 复合唯一索引 idx_room_read_cursor_user_room 存在。
func TestRoomReadCursorAutoMigrate(t *testing.T) {
	db := openIndexMigrationTestDB(t)

	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}

	if !db.Migrator().HasTable(&model.RoomReadCursor{}) {
		t.Fatal("room_read_cursors table not created")
	}
	if !db.Migrator().HasIndex(&model.RoomReadCursor{}, "idx_room_read_cursor_user_room") {
		t.Fatal("unique index idx_room_read_cursor_user_room missing")
	}

	exists, unique, err := indexState(db, "room_read_cursors", "idx_room_read_cursor_user_room")
	if err != nil {
		t.Fatalf("indexState: %v", err)
	}
	if !exists {
		t.Fatal("idx_room_read_cursor_user_room not found via indexState")
	}
	if !unique {
		t.Fatal("idx_room_read_cursor_user_room must be UNIQUE")
	}
}

// TestRoomReadCursorColumns 断言表结构含未读同步所需的全部字段，
// 并校验复合唯一索引的列顺序为 (user_uuid, room_uuid)。
func TestRoomReadCursorColumns(t *testing.T) {
	db := openIndexMigrationTestDB(t)

	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}

	cols, err := db.Migrator().ColumnTypes(&model.RoomReadCursor{})
	if err != nil {
		t.Fatalf("ColumnTypes: %v", err)
	}
	got := make(map[string]bool, len(cols))
	for _, c := range cols {
		got[c.Name()] = true
	}
	for _, want := range []string{
		"id", "user_uuid", "room_uuid", "last_read_message_uuid",
		"last_read_at", "created_at", "updated_at",
	} {
		if !got[want] {
			t.Fatalf("column %q missing from room_read_cursors (have %v)", want, got)
		}
	}

	// 唯一索引列顺序必须是 (user_uuid, room_uuid)：Upsert 的 ON CONFLICT
	// 目标列顺序依赖它。
	type indexCol struct {
		Seqno int
		Name  string
	}
	var idxCols []indexCol
	if err := db.Raw("SELECT seqno, name FROM pragma_index_info(?)", "idx_room_read_cursor_user_room").
		Scan(&idxCols).Error; err != nil {
		t.Fatalf("pragma_index_info: %v", err)
	}
	if len(idxCols) != 2 {
		t.Fatalf("idx_room_read_cursor_user_room has %d columns, want 2 (%+v)", len(idxCols), idxCols)
	}
	if idxCols[0].Name != "user_uuid" || idxCols[1].Name != "room_uuid" {
		t.Fatalf("index columns = [%s, %s], want [user_uuid, room_uuid]", idxCols[0].Name, idxCols[1].Name)
	}
}

// TestRoomReadCursorUniqueEnforced 断言唯一索引真的生效：
// 同一 (user_uuid, room_uuid) 第二行插入必须失败。
func TestRoomReadCursorUniqueEnforced(t *testing.T) {
	db := openIndexMigrationTestDB(t)

	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}

	first := model.RoomReadCursor{
		UserUUID:            "user-1",
		RoomUUID:            "room-1",
		LastReadMessageUUID: "msg-1",
		LastReadAt:          time.Now(),
	}
	if err := db.Create(&first).Error; err != nil {
		t.Fatalf("create first cursor: %v", err)
	}

	dup := model.RoomReadCursor{
		UserUUID:            "user-1",
		RoomUUID:            "room-1",
		LastReadMessageUUID: "msg-2",
		LastReadAt:          time.Now(),
	}
	if err := db.Create(&dup).Error; err == nil {
		t.Fatal("expected unique constraint violation on duplicate (user_uuid, room_uuid)")
	}

	// 不同用户 / 不同房间不受影响。
	for _, ok := range []model.RoomReadCursor{
		{UserUUID: "user-2", RoomUUID: "room-1", LastReadMessageUUID: "msg-1", LastReadAt: time.Now()},
		{UserUUID: "user-1", RoomUUID: "room-2", LastReadMessageUUID: "msg-1", LastReadAt: time.Now()},
	} {
		if err := db.Create(&ok).Error; err != nil {
			t.Fatalf("create distinct cursor %+v: %v", ok, err)
		}
	}

	var n int64
	if err := db.Model(&model.RoomReadCursor{}).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 3 {
		t.Fatalf("rows = %d, want 3", n)
	}
}
