package notify

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"GOSpeak/internal/protocol"
)

type recordedPublish struct {
	room  string
	event string
	data  interface{}
}

type fakeBus struct {
	namespace []recordedPublish
	room      []recordedPublish
	err       error
}

func (b *fakeBus) PublishNamespace(_ context.Context, event string, payload interface{}) error {
	if b.err != nil {
		return b.err
	}
	b.namespace = append(b.namespace, recordedPublish{event: event, data: payload})
	return nil
}

func (b *fakeBus) PublishRoom(_ context.Context, room, event string, payload interface{}) error {
	if b.err != nil {
		return b.err
	}
	b.room = append(b.room, recordedPublish{room: room, event: event, data: payload})
	return nil
}

type samplePayload struct {
	UUID  string `json:"uuid"`
	Title string `json:"title"`
}

func TestNotifyUser_TargetsPersonalRoom(t *testing.T) {
	bus := &fakeBus{}
	payload := samplePayload{UUID: "a-1", Title: "维护公告"}

	if err := NotifyUser(context.Background(), bus, "user-uuid-1", protocol.EventAnnouncementNew, payload); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(bus.room) != 1 {
		t.Fatalf("expected 1 room publish, got %d", len(bus.room))
	}
	if bus.room[0].room != UserRoom("user-uuid-1") {
		t.Errorf("room = %q, want %q", bus.room[0].room, UserRoom("user-uuid-1"))
	}
	if bus.room[0].room != "__user:user-uuid-1" {
		t.Errorf("room = %q, want %q", bus.room[0].room, "__user:user-uuid-1")
	}
	if bus.room[0].event != protocol.EventAnnouncementNew {
		t.Errorf("event = %q", bus.room[0].event)
	}
	if len(bus.namespace) != 0 {
		t.Errorf("NotifyUser must not broadcast to namespace")
	}
}

func TestNotifyUser_PayloadStaysObject(t *testing.T) {
	bus := &fakeBus{}
	if err := NotifyUser(context.Background(), bus, "u1", "evt", samplePayload{UUID: "x", Title: "t"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, isBytes := bus.room[0].data.([]byte); isBytes {
		t.Fatal("payload must not be []byte")
	}
	raw, err := json.Marshal(map[string]interface{}{"event": bus.room[0].event, "data": bus.room[0].data})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	var decoded struct {
		Data struct {
			UUID  string `json:"uuid"`
			Title string `json:"title"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if decoded.Data.Title != "t" {
		t.Fatalf("payload was not encoded as an object; got %s", raw)
	}
}

func TestNotifyUser_RejectsEmptyUser(t *testing.T) {
	bus := &fakeBus{}
	if err := NotifyUser(context.Background(), bus, "", "evt", samplePayload{}); err == nil {
		t.Fatal("expected error for empty user uuid")
	}
	if len(bus.room) != 0 {
		t.Fatal("must not publish for empty user uuid")
	}
}

func TestNotifyUser_RejectsBytePayload(t *testing.T) {
	bus := &fakeBus{}
	if err := NotifyUser(context.Background(), bus, "u1", "evt", []byte(`{"a":1}`)); err == nil {
		t.Fatal("expected error for []byte payload")
	}
	if len(bus.room) != 0 {
		t.Fatal("must not publish []byte payload")
	}
}

func TestNotifyAll_UsesNamespace(t *testing.T) {
	bus := &fakeBus{}
	if err := NotifyAll(context.Background(), bus, protocol.EventAnnouncementNew, samplePayload{UUID: "g"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(bus.namespace) != 1 {
		t.Fatalf("expected 1 namespace publish, got %d", len(bus.namespace))
	}
	if len(bus.room) != 0 {
		t.Fatal("NotifyAll must not publish to a room")
	}
}

func TestNotifyUser_WrapsBusError(t *testing.T) {
	boom := errors.New("bus down")
	bus := &fakeBus{err: boom}
	err := NotifyUser(context.Background(), bus, "u1", "evt", samplePayload{})
	if !errors.Is(err, boom) {
		t.Fatalf("expected wrapped bus error, got %v", err)
	}
	if !strings.Contains(err.Error(), "notify user u1") {
		t.Fatalf("expected user wrapping in %q", err)
	}
}

func TestNotifyAll_WrapsBusError(t *testing.T) {
	boom := errors.New("bus down")
	bus := &fakeBus{err: boom}
	err := NotifyAll(context.Background(), bus, "evt", samplePayload{})
	if !errors.Is(err, boom) {
		t.Fatalf("expected wrapped bus error, got %v", err)
	}
	if !strings.Contains(err.Error(), "notify all") {
		t.Fatalf("expected broadcast wrapping in %q", err)
	}
}

func TestNotify_NilBusIsSafe(t *testing.T) {
	if err := NotifyUser(context.Background(), nil, "u1", "evt", samplePayload{}); err == nil {
		t.Fatal("expected error for nil bus")
	}
	if err := NotifyAll(context.Background(), nil, "evt", samplePayload{}); err == nil {
		t.Fatal("expected error for nil bus")
	}
}

func TestNotifyUsers_ValidatesOnceAndSkipsEmptyTargets(t *testing.T) {
	bus := &fakeBus{}
	payload := samplePayload{UUID: "a-1", Title: "维护公告"}
	if err := NotifyUsers(context.Background(), bus, []string{"u1", "", "u2"}, "evt", payload); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(bus.room) != 2 {
		t.Fatalf("expected 2 room publishes, got %d", len(bus.room))
	}
	if bus.room[0].room != "__user:u1" || bus.room[1].room != "__user:u2" {
		t.Errorf("rooms = %q, %q", bus.room[0].room, bus.room[1].room)
	}
	if _, isBytes := bus.room[0].data.([]byte); isBytes {
		t.Fatal("payload must not be []byte")
	}
	if err := NotifyUsers(context.Background(), nil, []string{"u1"}, "evt", payload); err == nil {
		t.Fatal("expected error for nil bus")
	}
	if err := NotifyUsers(context.Background(), bus, []string{"u1"}, "evt", []byte("x")); err == nil {
		t.Fatal("expected error for []byte payload")
	}
}

func TestNotifyUsers_JoinsPerUserErrors(t *testing.T) {
	bus := &fakeBus{err: errors.New("bus down")}
	err := NotifyUsers(context.Background(), bus, []string{"u1", "u2"}, "evt", samplePayload{Title: "t"})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "u1") || !strings.Contains(err.Error(), "u2") {
		t.Errorf("expected both user ids in error, got %v", err)
	}
}
