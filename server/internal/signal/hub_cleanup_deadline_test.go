package signal

import (
	"context"
	"sync"
	"testing"
	"time"
)

type deadlineCleanupPub struct {
	mu          sync.Mutex
	calls       int
	hasDeadline bool
}

func (p *deadlineCleanupPub) PublishSFUCleanup(ctx context.Context, _, _ string, _ bool) error {
	_, ok := ctx.Deadline()
	p.mu.Lock()
	p.calls++
	p.hasDeadline = ok
	p.mu.Unlock()
	return nil
}

func TestDispatchSFUCleanup_UsesBoundedContext(t *testing.T) {
	h := NewHub(nil, nil, nil, allowAllPermChecker{})
	pub := &deadlineCleanupPub{}
	h.SetCleanupPublisher(pub)

	h.dispatchSFUCleanup(disconnectCleanup{room: "r", identity: "alice"})

	pub.mu.Lock()
	defer pub.mu.Unlock()
	if pub.calls != 1 {
		t.Fatalf("publish calls = %d, want 1", pub.calls)
	}
	if !pub.hasDeadline {
		t.Fatal("PublishSFUCleanup context has no deadline; a stalled NATS would block same-key rejoin indefinitely")
	}
}

// dispatch 在 cleanupMu 之外执行：同一个 key 的重连等待它完成，
// 但其它房间的加入/重连不得被这次 dispatch 的 NATS 入队拖住。
func TestPendingCleanupDispatchDoesNotBlockOtherKeys(t *testing.T) {
	h := NewHub(nil, nil, nil, allowAllPermChecker{})
	h.disconnectGrace = time.Hour
	pub := newBlockingCleanupPub()
	h.SetCleanupPublisher(pub)

	h.scheduleDisconnectCleanup(disconnectCleanup{room: "busy-room", identity: "alice"})
	pc, key := takePendingCleanup(t, h, "busy-room", "alice")

	dispatchDone := make(chan struct{})
	go func() {
		defer close(dispatchDone)
		h.runPendingCleanup(key, pc)
	}()
	select {
	case <-pub.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup never reached dispatch")
	}

	otherKey := make(chan struct{})
	go func() {
		defer close(otherKey)
		h.withPendingCleanupCancel("other-room", "bob", func() {})
	}()
	select {
	case <-otherKey:
	case <-time.After(time.Second):
		t.Fatal("unrelated room's rejoin was blocked by another room's cleanup dispatch")
	}

	close(pub.release)
	<-dispatchDone
}
