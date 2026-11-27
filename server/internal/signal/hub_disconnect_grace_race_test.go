package signal

import (
	"context"
	"sync"
	"testing"
	"time"

	"GOSpeak/internal/ws"
)

// blockingCleanupPub 在 dispatch 点阻塞，用于观察「清理执行」与「重连提交」的互斥关系。
type blockingCleanupPub struct {
	entered chan struct{}
	release chan struct{}
	mu      sync.Mutex
	exited  time.Time
	calls   int
}

func (p *blockingCleanupPub) PublishSFUCleanup(_ context.Context, _, _ string, _ bool) error {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	select {
	case p.entered <- struct{}{}:
	default:
	}
	<-p.release
	p.mu.Lock()
	p.exited = time.Now()
	p.mu.Unlock()
	return nil
}

func (p *blockingCleanupPub) exitTime() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exited
}

// recordingCleanupPub 记录 dispatch 调用。
type recordingCleanupPub struct {
	mu    sync.Mutex
	calls int
}

func (p *recordingCleanupPub) PublishSFUCleanup(_ context.Context, _, _ string, _ bool) error {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	return nil
}

func (p *recordingCleanupPub) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// takePendingCleanup 取出并停止待执行清理，返回其句柄用于手动触发。
func takePendingCleanup(t *testing.T, h *Hub, room, identity string) (*pendingCleanup, string) {
	t.Helper()
	key := pendingCleanupKey(room, identity)
	h.cleanupMu.Lock()
	pc := h.pendingCleanups[key]
	h.cleanupMu.Unlock()
	if pc == nil {
		t.Fatalf("expected pending cleanup for %s/%s", room, identity)
	}
	pc.timer.Stop()
	return pc, key
}

func newBlockingCleanupPub() *blockingCleanupPub {
	return &blockingCleanupPub{entered: make(chan struct{}, 1), release: make(chan struct{})}
}

// 宽限清理的 live 检查与 dispatch 必须与「重连提交成员关系」互斥：
// 旧实现先 delete key 再检查，重连后的 cancelPendingCleanup 拿不到 key，
// 清理仍会执行，把刚重连成员的媒体 participant 删掉。
// 这里在 dispatch 点阻塞，验证 room:join 无法在清理 dispatch 期间提交。
func TestDisconnectGrace_CleanupAndRejoinAreSerialized(t *testing.T) {
	p := &graceProvider{}
	h := newGraceHub(time.Hour, p) // 长宽限：手动触发，避免定时器自动到期
	pub := newBlockingCleanupPub()
	h.SetCleanupPublisher(pub)

	h.scheduleDisconnectCleanup(disconnectCleanup{room: "race-room", identity: "alice"})
	pc, key := takePendingCleanup(t, h, "race-room", "alice")

	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		h.runPendingCleanup(key, pc)
	}()

	select {
	case <-pub.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup never reached dispatch")
	}

	joinDone := make(chan time.Time, 1)
	go func() {
		conn := newAuthedMockClient("socket-race", "alice")
		if _, err := h.OnRoomJoin(conn, `{"room":"race-room","identity":"alice"}`); err != nil {
			t.Errorf("OnRoomJoin: %v", err)
		}
		joinDone <- time.Now()
	}()

	// dispatch 进行中：重连提交必须被 cleanupMu 挡住，不能在清理之前完成。
	select {
	case <-joinDone:
		t.Fatal("room:join committed while grace cleanup was dispatching; rejoin must be serialized with cleanup")
	case <-time.After(100 * time.Millisecond):
	}

	close(pub.release)
	<-cleanupDone
	joinTime := <-joinDone

	exited := pub.exitTime()
	if exited.IsZero() {
		t.Fatal("cleanup dispatch never finished")
	}
	if exited.After(joinTime) {
		t.Fatalf("media cleanup dispatched after rejoin committed: cleanup=%s join=%s", exited, joinTime)
	}
}

// 媒体面重连（room:join:sfu）写入成员关系后同样必须与宽限清理互斥：
// 旧实现里 SFU 提交晚于清理删除 key，cancel 失效，媒体 participant 被删。
func TestDisconnectGrace_CleanupAndSFURejoinAreSerialized(t *testing.T) {
	p := &graceProvider{}
	store := newMemStateStore()
	h := NewHub(nil, nil, nil, allowAllPermChecker{})
	h.fanout = newMockBroadcaster()
	h.SetDomainChecker(func(string, string) bool { return true })
	h.SetMembershipStore(store, "inst-a")
	h.SetSFU(p)
	h.disconnectGrace = time.Hour
	pub := newBlockingCleanupPub()
	h.SetCleanupPublisher(pub)

	h.scheduleDisconnectCleanup(disconnectCleanup{room: "sfu-race-room", identity: "alice"})
	pc, key := takePendingCleanup(t, h, "sfu-race-room", "alice")

	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		h.runPendingCleanup(key, pc)
	}()

	select {
	case <-pub.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup never reached dispatch")
	}

	joinDone := make(chan time.Time, 1)
	go func() {
		conn := newAuthedMockClient("socket-sfu-race", "alice")
		if _, err := h.OnRoomJoinSFU(conn, `{"room":"sfu-race-room","identity":"alice","password":"secret"}`); err != nil {
			t.Errorf("OnRoomJoinSFU: %v", err)
		}
		joinDone <- time.Now()
	}()

	select {
	case <-joinDone:
		t.Fatal("room:join:sfu committed while grace cleanup was dispatching; rejoin must be serialized with cleanup")
	case <-time.After(100 * time.Millisecond):
	}

	close(pub.release)
	<-cleanupDone
	joinTime := <-joinDone

	exited := pub.exitTime()
	if exited.IsZero() {
		t.Fatal("cleanup dispatch never finished")
	}
	if exited.After(joinTime) {
		t.Fatalf("media cleanup dispatched after sfu rejoin committed: cleanup=%s join=%s", exited, joinTime)
	}
}

// 已取消的清理即使 timer 回调迟到，也不得再 dispatch。
func TestDisconnectGrace_CancelledCleanupNeverDispatches(t *testing.T) {
	p := &graceProvider{}
	h := newGraceHub(time.Hour, p)
	pub := &recordingCleanupPub{}
	h.SetCleanupPublisher(pub)

	h.scheduleDisconnectCleanup(disconnectCleanup{room: "cancel-room", identity: "alice"})
	pc, key := takePendingCleanup(t, h, "cancel-room", "alice")
	h.cancelPendingCleanup("cancel-room", "alice")

	// 模拟宽限期到期的回调：必须被 cancelled 标记拦住。
	h.runPendingCleanup(key, pc)

	if got := pub.callCount(); got != 0 {
		t.Fatalf("cancelled cleanup still dispatched %d times", got)
	}
}

// -race 下的并发压力：登记 / 取消 / 重连 / 到期 dispatch 并发执行时
// 不得死锁，且待执行清理最终必须收敛为空。
func TestDisconnectGrace_ConcurrentScheduleCancelAndDispatch(t *testing.T) {
	const iterations = 50
	for i := 0; i < iterations; i++ {
		p := &graceProvider{}
		h := NewHub(nil, nil, nil, nil)
		h.fanout = ws.NewFanout() // 线程安全，避免测试替身自身的数据竞争
		h.SetSFU(p)
		h.disconnectGrace = time.Millisecond
		h.SetCleanupPublisher(&recordingCleanupPub{})

		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(3)
		go func() {
			defer wg.Done()
			<-start
			h.scheduleDisconnectCleanup(disconnectCleanup{room: "concurrent-room", identity: "alice"})
		}()
		go func() {
			defer wg.Done()
			<-start
			h.cancelPendingCleanup("concurrent-room", "alice")
		}()
		go func() {
			defer wg.Done()
			<-start
			conn := newAuthedMockClient("socket-concurrent", "alice")
			if _, err := h.OnRoomJoin(conn, `{"room":"concurrent-room","identity":"alice"}`); err != nil {
				t.Errorf("OnRoomJoin: %v", err)
			}
		}()
		close(start)
		wg.Wait()

		if !waitUntil(t, 5*time.Second, func() bool {
			h.cleanupMu.Lock()
			pending := len(h.pendingCleanups)
			h.cleanupMu.Unlock()
			return pending == 0
		}) {
			t.Fatalf("iteration %d: pending cleanup never settled", i)
		}
	}
}
