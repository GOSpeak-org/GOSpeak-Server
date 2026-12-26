package signal

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"GOSpeak/internal/bus"
)

func newTestHubWithKV(t *testing.T) *Hub {
	t.Helper()
	h := NewHub(nil, nil, nil, nil)
	h.SetMembershipStore(newMemStateStore(), "test-instance")
	return h
}

func (h *Hub) createLocalRoom(domainUUID, roomName string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rooms[roomKey(domainUUID, roomName)] = &Room{
		Name:       roomName,
		Members:    map[string]*MemberInfo{},
		ByIdentity: map[string]*MemberInfo{},
		MicMuted:   map[string]bool{},
		Speaking:   map[string]bool{},
		CreatedAt:  time.Now(),
	}
}

func testHubKVCallCount(t *testing.T, h *Hub) struct{ GetRoomMembers int } {
	t.Helper()
	store, ok := h.membershipStore.(*memStateStore)
	if !ok {
		t.Fatalf("expected *memStateStore, got %T", h.membershipStore)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	return struct{ GetRoomMembers int }{GetRoomMembers: store.getRoomMembersCalls}
}

func TestRoomList_BatchLocalKV(t *testing.T) {
	h := newTestHubWithKV(t)
	h.createLocalRoom("dom1", "r1")
	h.createLocalRoom("dom1", "r2")
	got := h.getMergedRooms("")
	if len(got) < 2 {
		t.Fatalf("expected >=2 rooms, got %d", len(got))
	}
	if calls := testHubKVCallCount(t, h); calls.GetRoomMembers != 0 {
		t.Fatalf("expected batched KV gets (0 individual calls), got %d", calls.GetRoomMembers)
	}
}

func TestRoomList_EmptyRoomMembersNotNull(t *testing.T) {
	h := newTestHubWithKV(t)
	h.createLocalRoom("dom1", "vacated")

	got := h.getMergedRooms("dom1")
	if len(got) != 1 {
		t.Fatalf("expected 1 room, got %d", len(got))
	}
	b, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		Members []MemberInfo `json:"members"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		t.Fatal(err)
	}
	if probe.Members == nil {
		t.Fatalf("empty room serialized members as null, want []; wire: %s", b)
	}
}

func TestRoomList_RemoteRoomInfoLockedUnderRLock(t *testing.T) {
	h := newTestHubWithKV(t)
	store := h.membershipStore.(*memStateStore)
	store.mu.Lock()
	for i := 0; i < 20; i++ {
		key := roomKey("dom1", fmt.Sprintf("remote-%d", i))
		store.rooms[key] = bus.RoomMembersSnapshot{Room: key}
		store.metas[key] = bus.RoomMeta{Name: fmt.Sprintf("remote-%d", i), DomainUUID: "dom1"}
	}
	store.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			h.getMergedRoomsScoped("dom1", false)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			h.mu.Lock()
			h.rooms[roomKey("dom1", "local")] = &Room{
				Name:       "local",
				Members:    map[string]*MemberInfo{},
				ByIdentity: map[string]*MemberInfo{},
				MicMuted:   map[string]bool{},
				Speaking:   map[string]bool{},
			}
			h.mu.Unlock()
		}
	}()
	wg.Wait()
}
