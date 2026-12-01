package ws

import (
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"GOSpeak/internal/protocol"
)

func TestFanout_Add_Remove(t *testing.T) {
	f := NewFanout()
	c := NewTestClient("client-1", nil)

	f.Add(c)
	// Check via internal map (same package)
	if _, ok := f.clients["client-1"]; !ok {
		t.Fatal("expected client to be registered")
	}

	f.Remove("client-1")
	if _, ok := f.clients["client-1"]; ok {
		t.Fatal("expected client to be removed")
	}
}

func TestFanout_Join_Leave(t *testing.T) {
	f := NewFanout()
	c := NewTestClient("client-1", nil)
	f.Add(c)

	f.Join("room-a", "client-1")
	if !f.RoomExists("room-a") {
		t.Fatal("expected room-a to exist after join")
	}

	f.Leave("room-a", "client-1")
	if f.RoomExists("room-a") {
		t.Fatal("expected room-a to be removed after leave")
	}
}

func TestFanout_BroadcastToRoom(t *testing.T) {
	f := NewFanout()
	c1 := NewTestClient("c1", nil)
	c2 := NewTestClient("c2", nil)
	f.Add(c1)
	f.Add(c2)
	f.Join("room-x", "c1")
	f.Join("room-x", "c2")

	f.BroadcastToRoom("room-x", protocol.EventRoomUpdated, "hello")

	// c1 and c2 should have received the message in their writeCh
	select {
	case <-c1.writeCh:
	default:
		t.Fatal("expected c1 to receive broadcast")
	}
	select {
	case <-c2.writeCh:
	default:
		t.Fatal("expected c2 to receive broadcast")
	}
}

func TestFanout_BroadcastToNamespace(t *testing.T) {
	f := NewFanout()
	c1 := NewTestClient("c1", nil)
	c2 := NewTestClient("c2", nil)
	f.Add(c1)
	f.Add(c2)

	f.BroadcastToNamespace(protocol.EventRoomCreated, "payload")

	select {
	case <-c1.writeCh:
	default:
		t.Fatal("expected c1 to receive namespace broadcast")
	}
	select {
	case <-c2.writeCh:
	default:
		t.Fatal("expected c2 to receive namespace broadcast")
	}
}

func TestFanout_BroadcastManyClients(t *testing.T) {
	f := NewFanout()
	const n = 20
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("c%d", i)
		c := NewTestClient(id, nil)
		f.Add(c)
		f.Join("room-x", id)
	}

	f.BroadcastToRoom("room-x", protocol.EventRoomUpdated, "hello")

	for i := 0; i < n; i++ {
		select {
		case <-f.clients[fmt.Sprintf("c%d", i)].writeCh:
		default:
			t.Fatalf("expected client c%d to receive broadcast", i)
		}
	}
}

func TestFanout_ForEach(t *testing.T) {
	f := NewFanout()
	for i := 0; i < 3; i++ {
		c := NewTestClient(fmt.Sprintf("c%d", i), nil)
		f.Add(c)
		f.Join("room-y", c.ID())
	}

	var count int
	f.ForEach("room-y", func(cm ClientMessenger) bool {
		count++
		return true
	})
	if count != 3 {
		t.Fatalf("expected 3 iterations, got %d", count)
	}
}

func TestFanout_ForEach_StopEarly(t *testing.T) {
	f := NewFanout()
	c1 := NewTestClient("c1", nil)
	c2 := NewTestClient("c2", nil)
	f.Add(c1)
	f.Add(c2)
	f.Join("room-z", "c1")
	f.Join("room-z", "c2")

	var count int
	f.ForEach("room-z", func(cm ClientMessenger) bool {
		count++
		return false // stop after first
	})
	if count != 1 {
		t.Fatalf("expected 1 iteration, got %d", count)
	}
}

func TestFanout_DroppedCount(t *testing.T) {
	f := NewFanout()
	c1 := NewTestClient("c1", nil)
	c2 := NewTestClient("c2", nil)
	f.Add(c1)
	f.Add(c2)

	fill := func(c *Client) {
		for i := 0; i < cap(c.writeCh); i++ {
			if ok := c.Send(map[string]int{"fill": i}); !ok {
				t.Fatalf("%s: fill send %d unexpectedly failed", c.ID(), i)
			}
		}
	}
	fill(c1)
	fill(c2)

	dropped := make([]bool, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		dropped[0] = !c1.Send(map[string]string{"overflow": "c1"})
	}()
	go func() {
		defer wg.Done()
		dropped[1] = !c2.Send(map[string]string{"overflow": "c2"})
	}()
	wg.Wait()

	if !dropped[0] || !dropped[1] {
		t.Fatalf("expected both overflowing sends to be dropped, c1=%v c2=%v", dropped[0], dropped[1])
	}
	if got := c1.DroppedCount(); got != 1 {
		t.Fatalf("c1 DroppedCount = %d, want 1", got)
	}
	if got := c2.DroppedCount(); got != 1 {
		t.Fatalf("c2 DroppedCount = %d, want 1", got)
	}
	if got := f.DroppedCount(); got != 2 {
		t.Fatalf("expected fanout dropped count 2, got %d", got)
	}
}

func TestFanout_RoomCount(t *testing.T) {
	f := NewFanout()
	c := NewTestClient("c1", nil)
	f.Add(c)
	f.Join("room-a", "c1")

	if !f.RoomExists("room-a") {
		t.Fatal("expected room-a to exist")
	}

	// Remove client should clean up the room
	f.Remove("c1")
	if f.RoomExists("room-a") {
		t.Fatal("expected room-a to be cleaned up after client removal")
	}
}

func TestFanout_EmptyRoom_AutoDelete(t *testing.T) {
	f := NewFanout()
	c := NewTestClient("c1", nil)
	f.Add(c)
	f.Join("room-empty", "c1")

	f.Leave("room-empty", "c1")
	if f.RoomExists("room-empty") {
		t.Fatal("expected room to be deleted after last member leaves")
	}
}

func TestFanout_Remove_CleansRooms(t *testing.T) {
	f := NewFanout()
	c := NewTestClient("c1", nil)
	f.Add(c)
	f.Join("room-1", "c1")
	f.Join("room-2", "c1")

	rooms := f.Remove("c1")
	if len(rooms) != 0 {
		t.Fatalf("empty rooms should not be returned, got %v", rooms)
	}
	if f.RoomExists("room-1") || f.RoomExists("room-2") {
		t.Fatal("expected both rooms to be cleaned up")
	}
}

func TestFanout_Remove_ReturnsOnlyNonEmptyRooms(t *testing.T) {
	f := NewFanout()
	c1 := NewTestClient("c1", nil)
	c2 := NewTestClient("c2", nil)
	f.Add(c1)
	f.Add(c2)
	f.Join("room-a", "c1")
	f.Join("room-a", "c2")
	f.Join("room-b", "c1")

	rooms := f.Remove("c1")
	if len(rooms) != 1 || rooms[0] != "room-a" {
		t.Fatalf("expected only non-empty room-a, got %v", rooms)
	}
	if f.RoomExists("room-b") {
		t.Fatal("room-b should be cleaned up")
	}
	if !f.RoomExists("room-a") {
		t.Fatal("room-a should still exist with c2")
	}
}

func TestFanout_ConcurrentAccess(t *testing.T) {
	f := NewFanout()

	ids := make([]string, 10)
	for i := 0; i < 10; i++ {
		ids[i] = string(rune('a' + i))
		f.Add(NewTestClient(ids[i], nil))
		f.Join("room-concurrent", ids[i])
	}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		f.BroadcastToRoom("room-concurrent", protocol.EventRoomUpdated, map[string]string{"data": "data"})
	}()
	go func() {
		defer wg.Done()
		f.BroadcastToNamespace(protocol.EventRoomCreated, map[string]string{"data": "data"})
	}()
	go func() {
		defer wg.Done()
		f.ForEach("room-concurrent", func(cm ClientMessenger) bool { return true })
	}()
	wg.Wait()

	for _, id := range ids {
		c, ok := f.clients[id]
		if !ok {
			t.Fatalf("client %s missing after concurrent access", id)
		}
		if got := len(c.writeCh); got != 2 {
			t.Fatalf("client %s queued %d messages, want 2", id, got)
		}
	}
}

func newTestClient(id string) *Client {
	return NewTestClient(id, nil)
}

type countingPayload struct {
	marshals int32
}

func (p *countingPayload) MarshalJSON() ([]byte, error) {
	atomic.AddInt32(&p.marshals, 1)
	return []byte(`{"k":"v"}`), nil
}

func receiveOne(t *testing.T, c *Client) []byte {
	t.Helper()
	select {
	case data := <-c.writeCh:
		return data
	default:
		t.Fatalf("client %s did not receive broadcast", c.ID())
		return nil
	}
}

func TestBroadcastToRoom_MarshalsOnce(t *testing.T) {
	f := NewFanout()
	c1 := newTestClient("c1")
	c2 := newTestClient("c2")
	f.Add(c1)
	f.Add(c2)
	f.Join("r1", "c1")
	f.Join("r1", "c2")

	payload := &countingPayload{}
	f.BroadcastToRoom("r1", protocol.EventRoomUpdated, payload)

	if got := atomic.LoadInt32(&payload.marshals); got != 1 {
		t.Fatalf("broadcast must marshal the payload exactly once, got %d", got)
	}

	first := receiveOne(t, c1)
	second := receiveOne(t, c2)
	if string(first) != string(second) {
		t.Fatalf("room members received different bytes: %q vs %q", first, second)
	}

	var envelope struct {
		Event string          `json:"event"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(first, &envelope); err != nil {
		t.Fatalf("unmarshal broadcast envelope: %v", err)
	}
	if envelope.Event != protocol.EventRoomUpdated || string(envelope.Data) != `{"k":"v"}` {
		t.Fatalf("unexpected envelope event=%q data=%s", envelope.Event, envelope.Data)
	}
}

func TestFanout_CloseAll(t *testing.T) {
	f := NewFanout()
	c1 := newTestClient("c1")
	c2 := newTestClient("c2")
	f.Add(c1)
	f.Add(c2)
	f.CloseAll()
	if atomic.LoadUint64(&c1.closedCount) != 1 || atomic.LoadUint64(&c2.closedCount) != 1 {
		t.Fatalf("expected both closed, c1=%d c2=%d", c1.closedCount, c2.closedCount)
	}
}

// ─── P4-2：sendAll 非阻塞 + 总时限裁剪 ───

// TestFanoutSendAllDoesNotBlockOnSlowClient 覆盖契约核心场景：
// 1 个永不消费（发送队列已满）的慢客户端 + N 个正常客户端，
// sendAll 必须在 1s 内返回，且 dropped > 0。
//
// 旧实现用无缓冲 jobs + 同步 wg.Wait 串行化 sendRaw 的 500ms 超时，
// 单客户端就能把整条广播拖到 500ms 量级；本用例是它的回归护栏。
func TestFanoutSendAllDoesNotBlockOnSlowClient(t *testing.T) {
	f := NewFanout()
	const normalCount = 50

	slow := NewTestClient("slow", nil)
	f.Add(slow)
	targets := make([]*Client, 0, normalCount+1)
	targets = append(targets, slow)
	for i := 0; i < normalCount; i++ {
		c := NewTestClient(fmt.Sprintf("normal-%d", i), nil)
		f.Add(c)
		targets = append(targets, c)
	}

	// 慢客户端：writeCh 填满且永不消费（没有 writeLoop）。
	fillWriteQueue(t, slow)

	start := time.Now()
	dropped := f.sendAll(targets, map[string]string{"event": protocol.EventRoomUpdated})
	elapsed := time.Since(start)

	if elapsed > time.Second {
		t.Fatalf("sendAll blocked %s on a slow client, want < 1s", elapsed)
	}
	if dropped == 0 {
		t.Fatal("sendAll dropped = 0, want > 0 (slow client's queue is full)")
	}
	if got := f.FanoutDroppedCount(); got == 0 {
		t.Fatal("FanoutDroppedCount = 0, want > 0 (drop must be observable)")
	}
	if got := slow.DroppedCount(); got == 0 {
		t.Fatal("slow client DroppedCount = 0, want > 0")
	}
	// 正常客户端必须全部收到，慢客户端不得连累他人。
	for _, c := range targets[1:] {
		select {
		case <-c.writeCh:
		default:
			t.Fatalf("normal client %s missed the broadcast", c.ID())
		}
	}
}

// TestFanoutSendAllNonBlockingEnqueueIsFast 断言逐客户端入队确实是 select/default
// 非阻塞：即使所有目标队列都已满，整体耗时也远低于单次发送超时（500ms）。
func TestFanoutSendAllNonBlockingEnqueueIsFast(t *testing.T) {
	f := NewFanout()
	const n = 200
	targets := make([]*Client, 0, n)
	for i := 0; i < n; i++ {
		c := NewTestClient(fmt.Sprintf("full-%d", i), nil)
		f.Add(c)
		fillWriteQueue(t, c)
		targets = append(targets, c)
	}

	start := time.Now()
	dropped := f.sendAll(targets, map[string]string{"event": protocol.EventRoomUpdated})
	elapsed := time.Since(start)

	// 若退化成阻塞写，n 个满队列至少会串行等待 n×500ms。
	if elapsed > 100*time.Millisecond {
		t.Fatalf("sendAll took %s for %d full queues, want non-blocking (<100ms)", elapsed, n)
	}
	if dropped != n {
		t.Fatalf("dropped = %d, want %d (every full queue must be dropped)", dropped, n)
	}
	if got := f.FanoutDroppedCount(); got != n {
		t.Fatalf("FanoutDroppedCount = %d, want %d", got, n)
	}
}

// TestFanoutSendAllDeadlineTrimsRemainingTargets 覆盖「总时限裁剪剩余 targets」：
// 把 sendAllTimeout 压到 0 让 context 立即过期，断言剩余 targets 被整体计入
// dropped、且没有任何客户端收到消息。
func TestFanoutSendAllDeadlineTrimsRemainingTargets(t *testing.T) {
	orig := sendAllTimeout
	sendAllTimeout = 0 // 立即过期，确定性触发裁剪分支
	t.Cleanup(func() { sendAllTimeout = orig })

	f := NewFanout()
	const n = 10
	targets := make([]*Client, 0, n)
	for i := 0; i < n; i++ {
		c := NewTestClient(fmt.Sprintf("trim-%d", i), nil)
		f.Add(c)
		targets = append(targets, c)
	}

	dropped := f.sendAll(targets, map[string]string{"event": protocol.EventRoomUpdated})

	if dropped != n {
		t.Fatalf("dropped = %d, want %d (all targets trimmed by deadline)", dropped, n)
	}
	if got := f.FanoutDroppedCount(); got != n {
		t.Fatalf("FanoutDroppedCount = %d, want %d", got, n)
	}
	// 裁剪发生在入队之前：所有客户端队列都应为空。
	for _, c := range targets {
		if got := len(c.writeCh); got != 0 {
			t.Fatalf("client %s queued %d messages after deadline trim, want 0", c.ID(), got)
		}
	}
}

// TestFanoutSendAllEmptyTargets 断言空目标直接返回 0 且不计丢弃。
func TestFanoutSendAllEmptyTargets(t *testing.T) {
	f := NewFanout()
	if got := f.sendAll(nil, map[string]string{"event": protocol.EventRoomUpdated}); got != 0 {
		t.Fatalf("sendAll(nil) = %d, want 0", got)
	}
	if got := f.FanoutDroppedCount(); got != 0 {
		t.Fatalf("FanoutDroppedCount = %d, want 0", got)
	}
}
