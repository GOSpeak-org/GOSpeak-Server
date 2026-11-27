package bus

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"GOSpeak/internal/protocol"
)

func newReplayTestBus(budget, pause time.Duration, publish func(string, []byte) error) *NATSBus {
	return &NATSBus{replayBudget: budget, replayPause: pause, publishFn: publish}
}

func enqueueReplayEvents(b *NATSBus, n int) {
	for i := 0; i < n; i++ {
		b.enqueuePending("gospeak.signal.room.r1", Envelope{
			InstanceID: "inst-a",
			Scope:      "room",
			Room:       "r1",
			Event:      protocol.EventRoomUpdated,
			Payload:    []byte(fmt.Sprintf("%d", i)),
		})
	}
}

// ReconnectHandler 不得被同步重放阻塞：旧实现每条失败 sleep 200ms×3，
// pending 上限 1024 时最坏阻塞重连回调数分钟。这里用「一直失败」的发布器
// 验证回调立即返回、重放按总时限裁剪并计入丢弃。
func TestNATSBus_ReconnectReplayDoesNotBlockHandler(t *testing.T) {
	var attempts atomic.Int64
	publish := func(string, []byte) error {
		attempts.Add(1)
		time.Sleep(5 * time.Millisecond)
		return fmt.Errorf("nats still down")
	}
	b := newReplayTestBus(150*time.Millisecond, 10*time.Millisecond, publish)
	enqueueReplayEvents(b, 200)

	start := time.Now()
	b.schedulePendingReplay() // 等价于 ReconnectHandler 回调体
	elapsed := time.Since(start)
	if elapsed > 50*time.Millisecond {
		t.Fatalf("reconnect handler blocked for %s, want immediate return", elapsed)
	}

	waitUntil(t, 5*time.Second, func() bool { return !b.replayInFlight.Load() })

	b.pendingMu.Lock()
	remaining := len(b.pending)
	b.pendingMu.Unlock()
	if remaining != 0 {
		t.Fatalf("pending queue drained = %d, want 0", remaining)
	}

	gotAttempts := int(attempts.Load())
	if gotAttempts == 0 {
		t.Fatal("expected replay attempts")
	}
	if gotAttempts >= 200 {
		t.Fatalf("total replay budget should cut off remaining events, attempted %d of 200", gotAttempts)
	}
	wantDropped := uint64(200 - gotAttempts)
	if got := b.DroppedPublishCount(); got < wantDropped {
		t.Fatalf("dropped publish count = %d, want >= %d", got, wantDropped)
	}
}

// 单轮限流：两条事件之间必须有 replayPause 间隔，避免重连瞬间把积压打回刚恢复的连接。
func TestNATSBus_ReplayIsRateLimited(t *testing.T) {
	var publishCalls atomic.Int64
	publish := func(string, []byte) error {
		publishCalls.Add(1)
		return nil
	}
	b := newReplayTestBus(2*time.Second, 20*time.Millisecond, publish)
	enqueueReplayEvents(b, 3)

	start := time.Now()
	replayed, dropped := b.replayPending(append([]pendingEnvelope(nil), b.pending...), b.replayBudgetOrDefault(), b.replayPauseOrDefault())
	elapsed := time.Since(start)

	if replayed != 3 || dropped != 0 {
		t.Fatalf("replayed=%d dropped=%d, want 3/0", replayed, dropped)
	}
	if publishCalls.Load() != 3 {
		t.Fatalf("publish calls = %d, want 3", publishCalls.Load())
	}
	if minElapsed := 2 * 20 * time.Millisecond; elapsed < minElapsed {
		t.Fatalf("replay finished in %s, want >= %s (rate limited)", elapsed, minElapsed)
	}
}

// 并发重连不叠加重放轮次：进行中的一轮足以消化队列。
func TestNATSBus_ReplaySingleFlight(t *testing.T) {
	release := make(chan struct{})
	var publishCalls atomic.Int64
	publish := func(string, []byte) error {
		publishCalls.Add(1)
		<-release
		return nil
	}
	b := newReplayTestBus(time.Second, time.Millisecond, publish)
	enqueueReplayEvents(b, 1)

	b.schedulePendingReplay()
	waitUntil(t, 5*time.Second, func() bool { return publishCalls.Load() == 1 })
	b.schedulePendingReplay() // 重放进行中：不应叠加

	close(release)
	waitUntil(t, 5*time.Second, func() bool { return !b.replayInFlight.Load() })
	if got := publishCalls.Load(); got != 1 {
		t.Fatalf("replay ran %d times, want 1 (single flight)", got)
	}
}

// 关闭后的 bus 不再启动重放 goroutine。
func TestNATSBus_ReplaySkippedAfterClose(t *testing.T) {
	var publishCalls atomic.Int64
	publish := func(string, []byte) error {
		publishCalls.Add(1)
		return nil
	}
	b := newReplayTestBus(time.Second, time.Millisecond, publish)
	enqueueReplayEvents(b, 1)
	b.closed.Store(true)

	b.schedulePendingReplay()
	time.Sleep(20 * time.Millisecond)

	if got := publishCalls.Load(); got != 0 {
		t.Fatalf("closed bus replayed %d events, want 0", got)
	}
}
