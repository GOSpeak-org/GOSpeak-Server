package signal

import (
	"context"
	"fmt"
	"testing"

	"GOSpeak/internal/notify"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/protocol"
)

// membershipBus 只在房间确有在线连接时才投递成功，用来证明
// notify.NotifyUser 的目标房间名与 Hub 连接时实际加入的房间名一致。
type membershipBus struct {
	fanout    *mockBroadcaster
	published []string
}

func (b *membershipBus) PublishRoom(_ context.Context, room, event string, payload interface{}) error {
	if !b.fanout.RoomExists(room) {
		return fmt.Errorf("no subscriber for room %q", room)
	}
	b.published = append(b.published, room)
	return nil
}

func (b *membershipBus) PublishNamespace(_ context.Context, event string, payload interface{}) error {
	return nil
}

func newClaimsClient(id, identity, userUUID string) *mockClient {
	return &mockClient{id: id, claims: &pkg.Claims{Username: identity, UserUUID: userUUID, Role: "user"}}
}

// TestHub_OnConnect_JoinsNotifyUserRoom 复现审查缺陷：
// 旧实现只按 JWT 用户名加入 __user:{identity}，而 NotifyUser 投递 __user:{uuid}，
// 域公告等定向推送全部落空。修复后两类房间都必须登记。
func TestHub_OnConnect_JoinsNotifyUserRoom(t *testing.T) {
	hub := newTestHub()
	conn := newClaimsClient("socket-1", "alice", "uuid-alice")
	hub.fanout.(*mockBroadcaster).clients[conn.ID()] = conn

	if err := hub.OnConnect(conn); err != nil {
		t.Fatalf("OnConnect: %v", err)
	}

	assertJoined(t, hub, conn.ID(), notify.UserRoom("alice"))
	assertJoined(t, hub, conn.ID(), notify.UserRoom("uuid-alice"))

	bus := &membershipBus{fanout: hub.fanout.(*mockBroadcaster)}
	if err := notify.NotifyUser(context.Background(), bus, "uuid-alice", protocol.EventAnnouncementNew, map[string]string{"uuid": "a-1"}); err != nil {
		t.Fatalf("NotifyUser must reach an actually joined room, got %v", err)
	}
	if len(bus.published) != 1 || bus.published[0] != notify.UserRoom("uuid-alice") {
		t.Fatalf("unexpected publish targets: %v", bus.published)
	}
}

// TestHub_OnDisconnect_LeavesNotifyUserRoom 确认断连时 UUID 房间同样被清理，
// 否则同一 UUID 后续连接会投递到已失效的成员集合。
func TestHub_OnDisconnect_LeavesNotifyUserRoom(t *testing.T) {
	hub := newTestHub()
	conn := newClaimsClient("socket-1", "alice", "uuid-alice")
	hub.fanout.(*mockBroadcaster).clients[conn.ID()] = conn

	if err := hub.OnConnect(conn); err != nil {
		t.Fatalf("OnConnect: %v", err)
	}
	hub.OnDisconnect(conn)

	assertLeft(t, hub, conn.ID(), notify.UserRoom("alice"))
	assertLeft(t, hub, conn.ID(), notify.UserRoom("uuid-alice"))

	mb := hub.fanout.(*mockBroadcaster)
	if mb.RoomExists(notify.UserRoom("uuid-alice")) {
		t.Fatal("personal UUID room must be empty after disconnect")
	}
}

// TestHub_OnConnect_SkipsEmptyUUIDRoom 未携带 UserUUID 的连接不应加入空名房间。
func TestHub_OnConnect_SkipsEmptyUUIDRoom(t *testing.T) {
	hub := newTestHub()
	conn := newClaimsClient("socket-1", "alice", "")
	hub.fanout.(*mockBroadcaster).clients[conn.ID()] = conn

	if err := hub.OnConnect(conn); err != nil {
		t.Fatalf("OnConnect: %v", err)
	}
	assertJoined(t, hub, conn.ID(), notify.UserRoom("alice"))
	if hub.fanout.(*mockBroadcaster).RoomExists(notify.UserRoom("")) {
		t.Fatal("must not join a personal room with empty key")
	}
}
