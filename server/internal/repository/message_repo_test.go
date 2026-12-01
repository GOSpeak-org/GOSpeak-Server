package repository

import (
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
