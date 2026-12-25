package health

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

type fakeSignalStats struct {
	rooms        int
	participants int
	onlineUsers  int
	dropped      uint64
	calls        int
}

func (f *fakeSignalStats) SignalStats() (roomCount, participantCount, onlineUserCount int, wsClientDropped uint64) {
	f.calls++
	return f.rooms, f.participants, f.onlineUsers, f.dropped
}

type fakeInfraStats struct {
	bus BusStats
}

func (f fakeInfraStats) DBStats() sql.DBStats {
	return sql.DBStats{InUse: 2, Idle: 3, MaxOpenConnections: 10, WaitCount: 4, WaitDuration: 5 * time.Millisecond}
}
func (f fakeInfraStats) DBPing() error { return errors.New("db down") }
func (f fakeInfraStats) AuthStoreBackend() string {
	return "memory"
}
func (f fakeInfraStats) BusStats() BusStats { return f.bus }

func TestCollector_CollectsSignalAndInfraStats(t *testing.T) {
	signal := &fakeSignalStats{rooms: 3, participants: 7, onlineUsers: 5, dropped: 11}
	c := NewCollector(signal, "", fakeInfraStats{bus: BusStats{
		Mode: "embedded", Connected: true, InstanceID: "inst-1", DroppedPublish: 9,
	}})

	snap := c.Collect()
	if snap.HubRoomCount != 3 || snap.HubParticipantCount != 7 || snap.HubOnlineUserCount != 5 || snap.WSClientDropped != 11 {
		t.Fatalf("signal stats = (%d, %d, %d, %d), want (3, 7, 5, 11)",
			snap.HubRoomCount, snap.HubParticipantCount, snap.HubOnlineUserCount, snap.WSClientDropped)
	}
	if snap.DBInUse != 2 || snap.DBIdle != 3 || snap.DBMaxOpen != 10 || snap.DBWaitCount != 4 || snap.DBWaitDurationMs != 5 {
		t.Fatalf("unexpected db stats: %+v", snap)
	}
	if snap.DBConnected {
		t.Fatal("DBConnected = true when DBPing returns error")
	}
	if snap.EventBusMode != "embedded" || !snap.EventBusConnected || snap.EventBusInstanceID != "inst-1" || snap.EventBusDroppedPublish != 9 {
		t.Fatalf("unexpected bus stats: %+v", snap)
	}
	if snap.AuthStoreBackend != "memory" {
		t.Fatalf("AuthStoreBackend = %q, want memory", snap.AuthStoreBackend)
	}
}

func TestCollector_SharedTTLCache(t *testing.T) {
	signal := &fakeSignalStats{rooms: 1}
	c := NewCollector(signal, "", nil)

	_ = c.Collect()
	_ = c.Collect()
	if signal.calls != 1 {
		t.Fatalf("SignalStats calls within TTL = %d, want 1", signal.calls)
	}

	// 让缓存过期后再次采集。
	c.lastAt = time.Now().Add(-2 * snapshotTTL)
	_ = c.Collect()
	if signal.calls != 2 {
		t.Fatalf("SignalStats calls after TTL = %d, want 2", signal.calls)
	}
}
