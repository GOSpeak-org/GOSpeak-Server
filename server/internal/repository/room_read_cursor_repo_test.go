package repository

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"GOSpeak/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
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

// ─── Task 11：仓储幂等 Upsert ───

// TestRoomReadCursorUpsertIdempotent 覆盖契约核心：连续两次 Upsert 同一
// (user_uuid, room_uuid) 后表内仅 1 行，且 last_read_message_uuid 为最新值。
func TestRoomReadCursorUpsertIdempotent(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := NewRoomReadCursorRepository(db)

	first := time.Now().UTC().Add(-time.Minute)
	if err := repo.Upsert("u1", "r1", "m1", first); err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	second := time.Now().UTC()
	if err := repo.Upsert("u1", "r1", "m2", second); err != nil {
		t.Fatalf("second upsert: %v", err)
	}

	var n int64
	if err := db.Model(&model.RoomReadCursor{}).
		Where("user_uuid = ? AND room_uuid = ?", "u1", "r1").Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("rows = %d, want 1 (upsert must not insert a second row)", n)
	}

	got, err := repo.Get("u1", "r1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.LastReadMessageUUID != "m2" {
		t.Fatalf("last_read_message_uuid = %q, want %q (must be overwritten)", got.LastReadMessageUUID, "m2")
	}
	if !got.LastReadAt.Equal(second) {
		t.Fatalf("last_read_at = %v, want %v (must be overwritten)", got.LastReadAt, second)
	}
}

// TestRoomReadCursorUpsertUsesSingleOnConflictStatement 断言 Upsert 是
// 单条 INSERT ... ON CONFLICT DO UPDATE，绝不出现 DELETE（禁止先删后插）。
func TestRoomReadCursorUpsertUsesSingleOnConflictStatement(t *testing.T) {
	capture := &sqlCaptureLogger{}
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: capture})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := NewRoomReadCursorRepository(db)

	if err := repo.Upsert("u1", "r1", "m1", time.Now()); err != nil {
		t.Fatalf("first upsert: %v", err)
	}

	capture.reset()
	if err := repo.Upsert("u1", "r1", "m2", time.Now()); err != nil {
		t.Fatalf("conflicting upsert: %v", err)
	}

	if !capture.contains("ON CONFLICT") || !capture.contains("DO UPDATE") {
		t.Fatalf("upsert must be a single ON CONFLICT DO UPDATE statement, got: %s", capture.joined())
	}
	if capture.contains("DELETE") {
		t.Fatalf("upsert must not delete the previous row first, got: %s", capture.joined())
	}
}

// TestRoomReadCursorUpsertConcurrentNoUniqueViolation 并发推进同一 (user, room)：
// 先删后插的旧写法会撞 idx_room_read_cursor_user_room，单语句 upsert 不会。
func TestRoomReadCursorUpsertConcurrentNoUniqueViolation(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "cursor-concurrent.db") +
		"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(4)
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := NewRoomReadCursorRepository(db)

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
				if err := repo.Upsert("same-user", "same-room", fmt.Sprintf("m-%d-%d", i, r), time.Now()); err != nil {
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
	var n int64
	if err := db.Model(&model.RoomReadCursor{}).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("concurrent upserts must leave exactly 1 row, got %d", n)
	}
}

// TestRoomReadCursorGetNotFound 断言未命中返回 gorm.ErrRecordNotFound（交给 service 转 AppError）。
func TestRoomReadCursorGetNotFound(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := NewRoomReadCursorRepository(db)

	_, err := repo.Get("nobody", "no-room")
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("Get on missing cursor: err = %v, want gorm.ErrRecordNotFound", err)
	}
}

// TestRoomReadCursorListByUser 断言按用户列出全部游标，且按 updated_at 倒序。
func TestRoomReadCursorListByUser(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := NewRoomReadCursorRepository(db)

	base := time.Now().UTC()
	if err := repo.Upsert("u1", "room-old", "m1", base.Add(-time.Hour)); err != nil {
		t.Fatalf("upsert room-old: %v", err)
	}
	if err := repo.Upsert("u1", "room-new", "m2", base); err != nil {
		t.Fatalf("upsert room-new: %v", err)
	}
	if err := repo.Upsert("u2", "room-other", "m3", base); err != nil {
		t.Fatalf("upsert u2: %v", err)
	}

	rows, err := repo.ListByUser("u1")
	if err != nil {
		t.Fatalf("ListByUser: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2 (only u1's cursors)", len(rows))
	}
	if rows[0].RoomUUID != "room-new" {
		t.Fatalf("rows[0].room_uuid = %q, want room-new (updated_at DESC)", rows[0].RoomUUID)
	}
	if rows[1].RoomUUID != "room-old" {
		t.Fatalf("rows[1].room_uuid = %q, want room-old", rows[1].RoomUUID)
	}

	empty, err := repo.ListByUser("ghost")
	if err != nil {
		t.Fatalf("ListByUser(ghost): %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("ListByUser(ghost) = %d rows, want 0", len(empty))
	}
}

// TestRoomReadCursorUpsertIsMonotonic 覆盖 R3-2：多端乱序上报时，
// 较旧的游标不得把较新的覆盖回去（先写新、再写旧，仍应保留新值）。
//
// 同刻取舍：last_read_at 相等时后写生效（用 >= 而非 >），因此这里用
// 「严格更旧」的时间来验证单调性，避免与同刻语义混淆。
func TestRoomReadCursorUpsertIsMonotonic(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := NewRoomReadCursorRepository(db)

	newer := time.Now().UTC()
	older := newer.Add(-10 * time.Minute)

	// 先写较新游标（设备 A 已读到 m10）。
	if err := repo.Upsert("u1", "r1", "m10", newer); err != nil {
		t.Fatalf("upsert newer: %v", err)
	}
	// 再写较旧游标（设备 B 迟到的 m5 上报）。
	if err := repo.Upsert("u1", "r1", "m5", older); err != nil {
		t.Fatalf("upsert older: %v", err)
	}

	got, err := repo.Get("u1", "r1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.LastReadMessageUUID != "m10" {
		t.Fatalf("last_read_message_uuid = %q, want %q (older upsert must not roll back)",
			got.LastReadMessageUUID, "m10")
	}
	if !got.LastReadAt.Equal(newer) {
		t.Fatalf("last_read_at = %v, want %v (must keep the newer timestamp)", got.LastReadAt, newer)
	}

	var n int64
	if err := db.Model(&model.RoomReadCursor{}).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("rows = %d, want 1 (upsert must stay idempotent)", n)
	}
}

// TestRoomReadCursorUpsertAdvancesOnNewer 断言「更晚的游标能正常推进」——
// 与单调性测试配对，防止把条件写反（只接受更旧）也通过。
func TestRoomReadCursorUpsertAdvancesOnNewer(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := NewRoomReadCursorRepository(db)

	base := time.Now().UTC().Add(-time.Hour)
	if err := repo.Upsert("u1", "r1", "m1", base); err != nil {
		t.Fatalf("upsert first: %v", err)
	}
	later := base.Add(30 * time.Minute)
	if err := repo.Upsert("u1", "r1", "m2", later); err != nil {
		t.Fatalf("upsert later: %v", err)
	}

	got, err := repo.Get("u1", "r1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.LastReadMessageUUID != "m2" || !got.LastReadAt.Equal(later) {
		t.Fatalf("cursor = {%q, %v}, want {m2, %v} (newer must advance)",
			got.LastReadMessageUUID, got.LastReadAt, later)
	}
}

// TestRoomReadCursorUpsertSameTimestampOverwrites 固化同刻取舍：
// last_read_at 相等时后写生效（>= 语义），避免游标卡在第一条。
func TestRoomReadCursorUpsertSameTimestampOverwrites(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := NewRoomReadCursorRepository(db)

	same := time.Now().UTC()
	if err := repo.Upsert("u1", "r1", "m-first", same); err != nil {
		t.Fatalf("upsert first: %v", err)
	}
	if err := repo.Upsert("u1", "r1", "m-second", same); err != nil {
		t.Fatalf("upsert second: %v", err)
	}

	got, err := repo.Get("u1", "r1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.LastReadMessageUUID != "m-second" {
		t.Fatalf("last_read_message_uuid = %q, want m-second (same-timestamp later write wins)",
			got.LastReadMessageUUID)
	}
}

// TestRoomReadCursorListByUserIndex 覆盖 R3-4：ListByUser 的
// WHERE user_uuid = ? ORDER BY updated_at DESC 必须走 (user_uuid, updated_at)
// 复合索引，不得出现 TEMP B-TREE 排序。
func TestRoomReadCursorListByUserIndex(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	if !db.Migrator().HasIndex(&model.RoomReadCursor{}, "idx_room_read_cursor_user_updated") {
		t.Fatal("idx_room_read_cursor_user_updated missing")
	}

	var plan []struct {
		ID, Parent, Notused int
		Detail              string
	}
	if err := db.Raw(
		"EXPLAIN QUERY PLAN SELECT * FROM room_read_cursors WHERE user_uuid = ? ORDER BY updated_at DESC",
		"u1",
	).Scan(&plan).Error; err != nil {
		t.Fatalf("explain: %v", err)
	}
	usedIndex := false
	for _, p := range plan {
		t.Logf("PLAN: %s", p.Detail)
		if p.Detail == "USE TEMP B-TREE FOR ORDER BY" {
			t.Fatal("ListByUser still sorts via TEMP B-TREE; the (user_uuid, updated_at) index is not being used")
		}
		if strings.Contains(p.Detail, "idx_room_read_cursor_user_updated") {
			usedIndex = true
		}
	}
	if !usedIndex {
		t.Fatalf("query plan does not use idx_room_read_cursor_user_updated: %+v", plan)
	}
}

// TestRoomReadCursorUpsertSameTimestampTieBreak 钉住同刻场景的新行为：
// last_read_at 相等时用 last_read_message_id 做二级比较，较旧消息即使后写也不得回退。
func TestRoomReadCursorUpsertSameTimestampTieBreak(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := NewRoomReadCursorRepository(db)

	same := time.Now().UTC()

	// 情形 A：先写较晚消息，再写较早消息（同刻）→ 必须仍保留较晚消息。
	if err := repo.Upsert("u-tie-a", "r1", "m-later", same); err != nil {
		t.Fatalf("upsert m-later: %v", err)
	}
	if err := repo.Upsert("u-tie-a", "r1", "m-earlier", same); err != nil {
		t.Fatalf("upsert m-earlier: %v", err)
	}
	gotA, err := repo.Get("u-tie-a", "r1")
	if err != nil {
		t.Fatalf("Get A: %v", err)
	}
	if gotA.LastReadMessageUUID != "m-later" {
		t.Fatalf("same-timestamp older message must not roll back cursor: got %q, want m-later",
			gotA.LastReadMessageUUID)
	}

	// 情形 B：先写较早消息，再写较晚消息（同刻）→ 正常推进到较晚消息。
	if err := repo.Upsert("u-tie-b", "r1", "m-earlier", same); err != nil {
		t.Fatalf("upsert m-earlier: %v", err)
	}
	if err := repo.Upsert("u-tie-b", "r1", "m-later", same); err != nil {
		t.Fatalf("upsert m-later: %v", err)
	}
	gotB, err := repo.Get("u-tie-b", "r1")
	if err != nil {
		t.Fatalf("Get B: %v", err)
	}
	if gotB.LastReadMessageUUID != "m-later" {
		t.Fatalf("got %q, want m-later", gotB.LastReadMessageUUID)
	}
}

// TestRoomReadCursorUpsertSubMillisecondAdvances 断言亚毫秒差能正常推进：
// SQLite 以文本存 datetime 保留纳秒，故「晚 500µs」不算同刻。
// 这条与 TieBreak 配对，说明同刻回退只在「完全相等」时发生。
func TestRoomReadCursorUpsertSubMillisecondAdvances(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := NewRoomReadCursorRepository(db)

	earlier := time.Now().UTC()
	later := earlier.Add(500 * time.Microsecond)
	if err := repo.Upsert("u1", "r1", "m-earlier", earlier); err != nil {
		t.Fatalf("upsert earlier: %v", err)
	}
	if err := repo.Upsert("u1", "r1", "m-later", later); err != nil {
		t.Fatalf("upsert later: %v", err)
	}

	got, err := repo.Get("u1", "r1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.LastReadMessageUUID != "m-later" {
		t.Fatalf("sub-millisecond later message must advance: got %q, want m-later", got.LastReadMessageUUID)
	}
}

// P2-1：存量游标行在新增 last_read_message_id 列后必须回填，
// 否则同刻二级比较会把旧行当成空 id。迁移必须可重复执行。
func TestMigrateRoomReadCursorLastReadMessageID_BackfillsLegacyRows(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	stmts := []string{
		"CREATE TABLE room_read_cursors (id integer PRIMARY KEY AUTOINCREMENT, user_uuid text, room_uuid text, last_read_message_uuid text, last_read_at datetime, created_at datetime, updated_at datetime)",
		"INSERT INTO room_read_cursors (user_uuid, room_uuid, last_read_message_uuid, last_read_at) VALUES ('u1', 'r1', 'legacy-msg', '2026-01-01 00:00:00')",
	}
	for _, stmt := range stmts {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("setup %q: %v", stmt, err)
		}
	}
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	for i := 0; i < 3; i++ {
		if err := migrateRoomReadCursorLastReadMessageID(db); err != nil {
			t.Fatalf("migration run %d: %v", i, err)
		}
	}
	var row model.RoomReadCursor
	if err := db.Where("user_uuid = ? AND room_uuid = ?", "u1", "r1").First(&row).Error; err != nil {
		t.Fatalf("load migrated cursor: %v", err)
	}
	if row.LastReadMessageID != "legacy-msg" {
		t.Fatalf("LastReadMessageID = %q, want legacy-msg", row.LastReadMessageID)
	}
}
