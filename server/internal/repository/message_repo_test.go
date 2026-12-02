package repository

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"GOSpeak/internal/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupMsgDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:msg_test?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Message{}, &model.MessageReaction{}, &model.MessageMention{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestMessageRepo_ListBefore(t *testing.T) {
	db := setupMsgDB(t)
	repo := NewMessageRepository(db)
	room := "room-1"
	for i := 0; i < 5; i++ {
		m := &model.Message{
			RoomUUID:  room,
			AuthorID:  "u1",
			Content:   "m",
			CreatedAt: time.Now().Add(time.Duration(i) * time.Second),
		}
		if err := repo.Create(m); err != nil {
			t.Fatal(err)
		}
	}
	items, hasMore, err := repo.ListBefore(room, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("want 2 got %d", len(items))
	}
	if !hasMore {
		t.Fatal("want hasMore")
	}
	// items ASC: older first among the page of newest
	if items[0].CreatedAt.After(items[1].CreatedAt) {
		t.Fatal("want ASC order in returned page")
	}
	next, hasMore2, err := repo.ListBefore(room, items[0].UUID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(next) == 0 {
		t.Fatal("want older page")
	}
	if !hasMore2 {
		t.Fatal("want hasMore on older page with 3 remaining messages")
	}
}

func TestEnsureMentions_Idempotent(t *testing.T) {
	db := setupMsgDB(t)
	repo := NewMessageRepository(db)
	rows := []model.MessageMention{
		{MessageUUID: "m1", UserID: "u1"},
		{MessageUUID: "m1", UserID: "u2"},
	}
	if err := repo.EnsureMentions(rows); err != nil {
		t.Fatalf("first ensure: %v", err)
	}
	if err := repo.EnsureMentions(rows); err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	var count int64
	if err := db.Model(&model.MessageMention{}).Where("message_uuid = ?", "m1").Count(&count).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 2 {
		t.Fatalf("expected 2 mentions after idempotent insert, got %d", count)
	}
}

// ─── Task 13：时间游标增量拉取 ListSince ───
//
// 注意：setupMsgDB 用共享内存库（file:msg_test?mode=memory&cache=shared），
// 同一进程内所有用例看到同一份数据。因此每个用例必须用**独立房间名**
// 隔离，否则会读到别的用例种下的消息。

func TestMessageRepoListSinceExcludesBoundary(t *testing.T) {
	db := setupMsgDB(t)
	repo := NewMessageRepository(db)
	const room = "since-boundary-room"
	t0 := time.Now().UTC().Add(-time.Hour)

	seed := func(uuid string, at time.Time) {
		t.Helper()
		if err := db.Create(&model.Message{
			UUID: uuid, RoomUUID: room, AuthorID: "a", Content: "c", CreatedAt: at,
		}).Error; err != nil {
			t.Fatalf("seed %s: %v", uuid, err)
		}
	}
	seed("since-b-m0", t0)                  // 恰好落在边界上
	seed("since-b-m1", t0.Add(time.Minute)) // 边界之后

	rows, _, err := repo.ListSince(room, t0, 100)
	if err != nil {
		t.Fatalf("ListSince: %v", err)
	}
	if len(rows) != 1 || rows[0].UUID != "since-b-m1" {
		t.Fatalf("rows = %+v, want only since-b-m1 (boundary excluded)", rows)
	}
}

func TestMessageRepoListSinceOrderAsc(t *testing.T) {
	db := setupMsgDB(t)
	repo := NewMessageRepository(db)
	const room = "since-order-room"
	t0 := time.Now().UTC().Add(-time.Hour)

	for i, uuid := range []string{"since-o-m1", "since-o-m2", "since-o-m3"} {
		if err := db.Create(&model.Message{
			UUID: uuid, RoomUUID: room, AuthorID: "a", Content: "c",
			CreatedAt: t0.Add(time.Duration(i+1) * time.Minute),
		}).Error; err != nil {
			t.Fatalf("seed %s: %v", uuid, err)
		}
	}

	rows, hasMore, err := repo.ListSince(room, t0, 100)
	if err != nil {
		t.Fatalf("ListSince: %v", err)
	}
	if hasMore {
		t.Fatal("hasMore = true, want false")
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	for i, want := range []string{"since-o-m1", "since-o-m2", "since-o-m3"} {
		if rows[i].UUID != want {
			t.Fatalf("rows[%d].UUID = %q, want %q (ASC order)", i, rows[i].UUID, want)
		}
	}
}

func TestMessageRepoListSinceHasMore(t *testing.T) {
	db := setupMsgDB(t)
	repo := NewMessageRepository(db)
	const room = "since-hasmore-room"
	t0 := time.Now().UTC().Add(-time.Hour)

	for i := 0; i < 5; i++ {
		if err := db.Create(&model.Message{
			UUID: fmt.Sprintf("since-h-m%d", i), RoomUUID: room, AuthorID: "a", Content: "c",
			CreatedAt: t0.Add(time.Duration(i+1) * time.Second),
		}).Error; err != nil {
			t.Fatalf("seed m%d: %v", i, err)
		}
	}

	rows, hasMore, err := repo.ListSince(room, t0, 2)
	if err != nil {
		t.Fatalf("ListSince: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2 (limit)", len(rows))
	}
	if !hasMore {
		t.Fatal("hasMore = false, want true with 5 rows and limit 2")
	}
	if rows[0].UUID != "since-h-m0" || rows[1].UUID != "since-h-m1" {
		t.Fatalf("first page = [%s %s], want [since-h-m0 since-h-m1]", rows[0].UUID, rows[1].UUID)
	}
}

func TestMessageRepoListSinceLimitClamp(t *testing.T) {
	db := setupMsgDB(t)
	repo := NewMessageRepository(db)
	const room = "since-clamp-room"
	t0 := time.Now().UTC().Add(-time.Hour)

	const total = 205
	rows := make([]model.Message, 0, total)
	for i := 0; i < total; i++ {
		rows = append(rows, model.Message{
			UUID: fmt.Sprintf("since-c-m%03d", i), RoomUUID: room, AuthorID: "a", Content: "c",
			CreatedAt: t0.Add(time.Duration(i+1) * time.Second),
		})
	}
	if err := db.CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatalf("seed messages: %v", err)
	}

	// limit > 200 → 钳到 200。
	got, hasMore, err := repo.ListSince(room, t0, 999)
	if err != nil {
		t.Fatalf("ListSince(999): %v", err)
	}
	if len(got) != 200 {
		t.Fatalf("limit 999 returned %d rows, want 200 (clamped)", len(got))
	}
	if !hasMore {
		t.Fatal("hasMore = false, want true with 205 rows and clamped limit 200")
	}

	// limit <= 0 → 默认 100。
	got, hasMore, err = repo.ListSince(room, t0, 0)
	if err != nil {
		t.Fatalf("ListSince(0): %v", err)
	}
	if len(got) != 100 {
		t.Fatalf("limit 0 returned %d rows, want 100 (default)", len(got))
	}
	if !hasMore {
		t.Fatal("hasMore = false, want true with 205 rows and default limit 100")
	}

	// limit = 1 → 下界生效。
	got, _, err = repo.ListSince(room, t0, 1)
	if err != nil {
		t.Fatalf("ListSince(1): %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("limit 1 returned %d rows, want 1", len(got))
	}
}

func TestMessageRepoListSinceScopedToRoom(t *testing.T) {
	db := setupMsgDB(t)
	repo := NewMessageRepository(db)
	t0 := time.Now().UTC().Add(-time.Hour)

	for _, seed := range []struct{ uuid, room string }{
		{"since-scope-r1", "since-scope-room-1"},
		{"since-scope-r2", "since-scope-room-2"},
	} {
		if err := db.Create(&model.Message{
			UUID: seed.uuid, RoomUUID: seed.room, AuthorID: "a", Content: "c",
			CreatedAt: t0.Add(time.Minute),
		}).Error; err != nil {
			t.Fatalf("seed %s: %v", seed.uuid, err)
		}
	}

	rows, _, err := repo.ListSince("since-scope-room-1", t0, 100)
	if err != nil {
		t.Fatalf("ListSince: %v", err)
	}
	if len(rows) != 1 || rows[0].UUID != "since-scope-r1" {
		t.Fatalf("rows = %+v, want only since-scope-r1", rows)
	}
}

// TestMessageRepoListSinceEmptyResult 断言无增量时是**空结果而非错误**：
// len(rows)==0 且 hasMore=false。
//
// 客户端断线重连后会高频调用 since 且经常拿不到新消息，"没消息"必须是
// 正常返回值而不是 error，否则客户端会把正常静默当成故障重试。
// 这里只断言 len()==0（不比较 nil）：仓储层 nil 切片与空切片等价，
// 「响应里 items 是 [] 而不是 null」由 service 层 make() 保证，
// 对应断言在 service/message_history_test.go 与 routes 测试里。
func TestMessageRepoListSinceEmptyResult(t *testing.T) {
	db := setupMsgDB(t)
	repo := NewMessageRepository(db)
	const room = "since-empty-room"
	t0 := time.Now().UTC().Add(-time.Hour)

	// 房间里没有任何消息。
	rows, hasMore, err := repo.ListSince(room, t0, 100)
	if err != nil {
		t.Fatalf("ListSince on empty room: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("rows = %d, want 0 on empty room", len(rows))
	}
	if hasMore {
		t.Fatal("hasMore = true, want false on empty room")
	}

	// 房间有消息但全部落在 since 之前（严格大于边界），同样应为空结果。
	if err := db.Create(&model.Message{
		UUID: "since-e-m0", RoomUUID: room, AuthorID: "a", Content: "c",
		CreatedAt: t0.Add(-time.Minute),
	}).Error; err != nil {
		t.Fatalf("seed since-e-m0: %v", err)
	}
	rows, hasMore, err = repo.ListSince(room, t0, 100)
	if err != nil {
		t.Fatalf("ListSince after seeding older message: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("rows = %d, want 0 when all messages are older than since", len(rows))
	}
	if hasMore {
		t.Fatal("hasMore = true, want false when all messages are older than since")
	}
}

func TestMessageRepo_GetByUUIDs(t *testing.T) {
	db := setupMsgDB(t)
	repo := NewMessageRepository(db)

	// 空入参：必须返回**非 nil** 的空 map。调用方常直接 range 或赋值，
	// 返回 nil 会让「无结果」与「查询失败」在类型上不可区分，也容易在
	// 调用方触发 nil map 写入 panic（R4-3）。
	empty, err := repo.GetByUUIDs(nil)
	if err != nil {
		t.Fatalf("GetByUUIDs(nil): %v", err)
	}
	if empty == nil {
		t.Fatal("GetByUUIDs(nil) returned nil map, want non-nil empty map")
	}
	if len(empty) != 0 {
		t.Fatalf("len = %d, want 0", len(empty))
	}

	// 空切片应与 nil 一致处理。
	emptySlice, err := repo.GetByUUIDs([]string{})
	if err != nil {
		t.Fatalf("GetByUUIDs([]string{}): %v", err)
	}
	if emptySlice == nil {
		t.Fatal("GetByUUIDs([]string{}) returned nil map, want non-nil empty map")
	}

	// 正常批量命中。
	seed := func(uuid string) {
		if err := db.Create(&model.Message{
			UUID: uuid, RoomUUID: "room-1", AuthorID: "a", Content: "c-" + uuid,
			CreatedAt: time.Now(),
		}).Error; err != nil {
			t.Fatalf("seed %s: %v", uuid, err)
		}
	}
	seed("gbu-1")
	seed("gbu-2")

	got, err := repo.GetByUUIDs([]string{"gbu-1", "gbu-2"})
	if err != nil {
		t.Fatalf("GetByUUIDs: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if m := got["gbu-1"]; m == nil || m.Content != "c-gbu-1" {
		t.Fatalf("got[gbu-1] = %+v, want content c-gbu-1", m)
	}
	if m := got["gbu-2"]; m == nil || m.Content != "c-gbu-2" {
		t.Fatalf("got[gbu-2] = %+v, want content c-gbu-2", m)
	}

	// 未命中的 UUID 不得出现在返回 map 里——否则调用方会把「查无此消息」
	// 当成存在，用零值 Message 去算游标水位（R4-3）。
	mixed, err := repo.GetByUUIDs([]string{"gbu-1", "no-such-uuid"})
	if err != nil {
		t.Fatalf("GetByUUIDs mixed: %v", err)
	}
	if len(mixed) != 1 {
		t.Fatalf("len = %d, want 1 (missing uuid must be absent)", len(mixed))
	}
	if _, ok := mixed["no-such-uuid"]; ok {
		t.Fatal("missing uuid must not appear in result map")
	}
	if mixed["gbu-1"] == nil {
		t.Fatal("hit uuid must still be present")
	}

	// 全部未命中：返回非 nil 空 map，而不是 nil。
	none, err := repo.GetByUUIDs([]string{"nope-1", "nope-2"})
	if err != nil {
		t.Fatalf("GetByUUIDs all-miss: %v", err)
	}
	if none == nil {
		t.Fatal("all-miss returned nil map, want non-nil empty map")
	}
	if len(none) != 0 {
		t.Fatalf("len = %d, want 0 on all-miss", len(none))
	}
}

// P0-2：同一房间同一 nonce，不同作者必须各自命中自己的消息。
func TestGetByRoomAndNonce_IsolatedByAuthor(t *testing.T) {
	db := setupMsgDB(t)
	repo := NewMessageRepository(db)
	const room = "nonce-author-isolation-room"
	const nonce = "nonce-shared-by-authors"
	rows := []*model.Message{
		{UUID: "nonce-author-alice", RoomUUID: room, AuthorID: "alice", AuthorUUID: "uuid-alice", ClientNonce: nonce, Content: "a"},
		{UUID: "nonce-author-bob", RoomUUID: room, AuthorID: "bob", AuthorUUID: "uuid-bob", ClientNonce: nonce, Content: "b"},
	}
	for _, row := range rows {
		if err := repo.Create(row); err != nil {
			t.Fatalf("seed %s: %v", row.UUID, err)
		}
	}
	gotAlice, err := repo.GetByRoomAndNonce(room, "uuid-alice", nonce)
	if err != nil {
		t.Fatalf("GetByRoomAndNonce alice: %v", err)
	}
	if gotAlice.UUID != "nonce-author-alice" {
		t.Fatalf("alice nonce hit = %s, want nonce-author-alice", gotAlice.UUID)
	}
	gotBob, err := repo.GetByRoomAndNonce(room, "uuid-bob", nonce)
	if err != nil {
		t.Fatalf("GetByRoomAndNonce bob: %v", err)
	}
	if gotBob.UUID != "nonce-author-bob" {
		t.Fatalf("bob nonce hit = %s, want nonce-author-bob", gotBob.UUID)
	}
	if _, err := repo.GetByRoomAndNonce(room, "uuid-mallory", nonce); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("third author must not hit another user's nonce, got err=%v", err)
	}
}

// P2：消息与 mentions 必须同事务；mentions 写入失败时消息行必须回滚。
func TestCreateWithMentions_RollsBackOnMentionFailure(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	if err := db.AutoMigrate(&model.Message{}); err != nil {
		t.Fatalf("migrate message: %v", err)
	}
	// 故意不建 message_mentions 表，让 EnsureMentions 失败。
	repo := NewMessageRepository(db)
	err := repo.CreateWithMentions(
		&model.Message{UUID: "rollback-msg", RoomUUID: "rollback-room", AuthorID: "a", Content: "c"},
		[]model.MessageMention{{MessageUUID: "rollback-msg", UserID: "u"}},
	)
	if err == nil {
		t.Fatal("CreateWithMentions must fail when mentions table is missing")
	}
	var n int64
	if err := db.Model(&model.Message{}).Where("uuid = ?", "rollback-msg").Count(&n).Error; err != nil {
		t.Fatalf("count rolled-back message: %v", err)
	}
	if n != 0 {
		t.Fatalf("message row survived failed mentions write: count=%d", n)
	}
}

func TestCreateWithMentions_PersistsMessageAndMentions(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	if err := db.AutoMigrate(&model.Message{}, &model.MessageMention{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := NewMessageRepository(db)
	if err := repo.CreateWithMentions(
		&model.Message{UUID: "tx-msg", RoomUUID: "tx-room", AuthorID: "a", Content: "c"},
		[]model.MessageMention{{MessageUUID: "tx-msg", UserID: "u1"}, {MessageUUID: "tx-msg", UserID: "u2"}},
	); err != nil {
		t.Fatalf("CreateWithMentions: %v", err)
	}
	var mentions int64
	if err := db.Model(&model.MessageMention{}).Where("message_uuid = ?", "tx-msg").Count(&mentions).Error; err != nil {
		t.Fatalf("count mentions: %v", err)
	}
	if mentions != 2 {
		t.Fatalf("mentions = %d, want 2", mentions)
	}
}

// P1-5：唯一 nonce 索引必须容忍存量重复并把最早一行留下；空 nonce 不参与唯一性。
func TestMigrateMessageNonceUniqueIndex_DedupesAndIsIdempotent(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	stmts := []string{
		"CREATE TABLE messages (id integer PRIMARY KEY AUTOINCREMENT, uuid text, room_uuid text, author_id text, author_uuid text, content text, reply_to text, conversation_type text, conversation_id text, target_identity text, client_nonce text, edited_at datetime, status text, deleted_at datetime, created_at datetime, updated_at datetime)",
		"CREATE INDEX idx_msg_client_nonce ON messages (client_nonce)",
		"INSERT INTO messages (uuid, room_uuid, author_uuid, client_nonce) VALUES ('dup-1', 'room-1', 'uuid-alice', 'shared')",
		"INSERT INTO messages (uuid, room_uuid, author_uuid, client_nonce) VALUES ('dup-2', 'room-1', 'uuid-alice', 'shared')",
		"INSERT INTO messages (uuid, room_uuid, author_uuid, client_nonce) VALUES ('dup-3', 'room-1', 'uuid-bob', 'shared')",
		"INSERT INTO messages (uuid, room_uuid, author_uuid, client_nonce) VALUES ('empty-1', 'room-1', 'uuid-alice', '')",
		"INSERT INTO messages (uuid, room_uuid, author_uuid, client_nonce) VALUES ('empty-2', 'room-1', 'uuid-alice', '')",
	}
	for _, stmt := range stmts {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("setup exec %q: %v", stmt, err)
		}
	}

	for i := 0; i < 3; i++ {
		if err := migrateMessageNonceUniqueIndex(db); err != nil {
			t.Fatalf("migration run %d: %v", i, err)
		}
	}
	var kept []string
	if err := db.Raw("SELECT uuid FROM messages ORDER BY id ASC").Scan(&kept).Error; err != nil {
		t.Fatalf("list rows: %v", err)
	}
	want := []string{"dup-1", "dup-3", "empty-1", "empty-2"}
	if len(kept) != len(want) {
		t.Fatalf("rows = %v, want %v", kept, want)
	}
	for i := range want {
		if kept[i] != want[i] {
			t.Fatalf("rows = %v, want %v", kept, want)
		}
	}
	exists, unique, err := indexState(db, "messages", messageNonceUniqueIndexName)
	if err != nil {
		t.Fatalf("indexState: %v", err)
	}
	if !exists || !unique {
		t.Fatalf("index exists=%v unique=%v, want unique", exists, unique)
	}
	// 同作者重复 nonce 被拒绝；不同作者同 nonce 与空 nonce 仍允许。
	if err := db.Exec("INSERT INTO messages (uuid, room_uuid, author_uuid, client_nonce) VALUES ('dup-4', 'room-1', 'uuid-alice', 'shared')").Error; err == nil {
		t.Fatal("duplicate (room, author, nonce) insert must be rejected")
	}
	if err := db.Exec("INSERT INTO messages (uuid, room_uuid, author_uuid, client_nonce) VALUES ('dup-5', 'room-1', 'uuid-carol', 'shared')").Error; err != nil {
		t.Fatalf("different author with same nonce must be allowed: %v", err)
	}
	if err := db.Exec("INSERT INTO messages (uuid, room_uuid, author_uuid, client_nonce) VALUES ('empty-3', 'room-1', 'uuid-alice', '')").Error; err != nil {
		t.Fatalf("empty nonce must not be uniqueness-constrained: %v", err)
	}
	// 紧接 AutoMigrate 也不得因存量数据失败。
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate after nonce migration: %v", err)
	}
}
