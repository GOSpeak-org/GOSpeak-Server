package service

import (
	"errors"
	"testing"
	"time"

	"GOSpeak/internal/pkg"
)

// ─── ListSinceHistory（P3-4 时间游标增量拉取）───
//
// 以下断言原本在 P3-4 实施期用临时文件验证后即删除，现固化为永久回归测试：
// since 的 RFC3339 解析与「未来时间」判定必须在 service 层拦死，返回
// INVALID_PARAMS("invalid since")，绝不能落进仓储层（仓储只接受 time.Time，
// 无法自行判断字符串是否合法）。
//
// 复用 message_service_test.go 的 setupMessageServiceTest / testActorWithUUID，
// 与本包既有测试保持同一套建库与 service 构造方式。

// assertInvalidSince 断言 err 是 INVALID_PARAMS 且 message 恰为 "invalid since"。
func assertInvalidSince(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected INVALID_PARAMS(\"invalid since\"), got nil")
	}
	var appErr *pkg.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *pkg.AppError, got %T: %v", err, err)
	}
	if appErr.Code != pkg.INVALID_PARAMS {
		t.Fatalf("code = %d, want INVALID_PARAMS(%d): %s", appErr.Code, pkg.INVALID_PARAMS, appErr.Message)
	}
	if appErr.Message != "invalid since" {
		t.Fatalf("message = %q, want %q", appErr.Message, "invalid since")
	}
}

// TestMessageService_ListSinceHistory_InvalidRFC3339 断言非法时间串在 service 层被拒。
func TestMessageService_ListSinceHistory_InvalidRFC3339(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)
	actor := testActorWithUUID("alice", "uuid-alice")

	items, hasMore, err := svc.ListSinceHistory(textUUID, actor, "not-a-time", 100, "")
	assertInvalidSince(t, err)
	if items != nil {
		t.Fatalf("items = %v, want nil on invalid since", items)
	}
	if hasMore {
		t.Fatal("hasMore = true, want false on invalid since")
	}
}

// TestMessageService_ListSinceHistory_RejectsEmptySince 断言空串同样判参数错误。
func TestMessageService_ListSinceHistory_RejectsEmptySince(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)
	actor := testActorWithUUID("alice", "uuid-alice")

	_, _, err := svc.ListSinceHistory(textUUID, actor, "", 100, "")
	assertInvalidSince(t, err)
}

// TestMessageService_ListSinceHistory_FutureSince 断言未来游标被拒。
//
// 客户端时钟漂移或伪造未来游标会永久拉不到消息，静默返回空比报参数错误更危险。
func TestMessageService_ListSinceHistory_FutureSince(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)
	actor := testActorWithUUID("alice", "uuid-alice")

	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	items, hasMore, err := svc.ListSinceHistory(textUUID, actor, future, 100, "")
	assertInvalidSince(t, err)
	if items != nil {
		t.Fatalf("items = %v, want nil on future since", items)
	}
	if hasMore {
		t.Fatal("hasMore = true, want false on future since")
	}
}

// TestMessageService_ListSinceHistory_ValidPastSince 断言合法过去时间正常返回增量。
func TestMessageService_ListSinceHistory_ValidPastSince(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)
	actor := testActorWithUUID("alice", "uuid-alice")

	var sent []string
	for _, content := range []string{"first", "second", "third"} {
		dto, err := svc.Send(textUUID, actor, content, "", "", nil)
		assertNoError(t, err)
		sent = append(sent, dto.UUID)
	}

	since := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	items, hasMore, err := svc.ListSinceHistory(textUUID, actor, since, 100, "")
	assertNoError(t, err)
	if len(items) != len(sent) {
		t.Fatalf("items = %d, want %d", len(items), len(sent))
	}
	if hasMore {
		t.Fatal("hasMore = true, want false with 3 messages and limit 100")
	}
	for i, want := range sent {
		if items[i].UUID != want {
			t.Fatalf("items[%d].UUID = %q, want %q (ASC order)", i, items[i].UUID, want)
		}
	}
}

// TestMessageService_ListSinceHistory_EmptyRoomReturnsEmptySlice 断言无增量时返回空切片。
func TestMessageService_ListSinceHistory_EmptyRoomReturnsEmptySlice(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)
	actor := testActorWithUUID("alice", "uuid-alice")

	since := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	items, hasMore, err := svc.ListSinceHistory(textUUID, actor, since, 100, "")
	assertNoError(t, err)
	if len(items) != 0 {
		t.Fatalf("items = %d, want 0", len(items))
	}
	if hasMore {
		t.Fatal("hasMore = true, want false on empty room")
	}
}
