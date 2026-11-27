package ws

import (
	"fmt"
	"testing"
	"time"

	"GOSpeak/internal/protocol"
)

// fillWriteQueue 把客户端的发送队列填满，模拟 writeLoop 被慢网卡住的慢客户端。
func fillWriteQueue(t *testing.T, c *Client) {
	t.Helper()
	for i := 0; i < cap(c.writeCh); i++ {
		if ok := c.Send(map[string]int{"fill": i}); !ok {
			t.Fatalf("%s: fill send %d unexpectedly failed", c.ID(), i)
		}
	}
}

// 慢客户端（发送队列满）不得阻塞房间广播：旧实现用 sendRaw 同步等待 500ms 发送超时，
// 单个慢客户端就会把整条广播拖慢到 500ms 量级。
func TestFanout_BroadcastToRoom_DoesNotBlockOnSlowClient(t *testing.T) {
	f := NewFanout()
	slow := NewTestClient("slow", nil)
	fast := NewTestClient("fast", nil)
	f.Add(slow)
	f.Add(fast)
	f.Join("room-slow", "slow")
	f.Join("room-slow", "fast")

	fillWriteQueue(t, slow)

	start := time.Now()
	f.BroadcastToRoom("room-slow", protocol.EventRoomUpdated, "hello")
	elapsed := time.Since(start)

	if elapsed > 100*time.Millisecond {
		t.Fatalf("broadcast blocked %s on a slow client, want non-blocking drop", elapsed)
	}
	if got := slow.DroppedCount(); got != 1 {
		t.Fatalf("slow client DroppedCount = %d, want 1", got)
	}
	if got := f.DroppedCount(); got != 1 {
		t.Fatalf("fanout DroppedCount = %d, want 1 (drop must be observable)", got)
	}
	select {
	case <-fast.writeCh:
	default:
		t.Fatal("fast client should still receive the broadcast")
	}
}

// 大房间（> 旧 worker 池上限）里混入一个慢客户端：其余成员仍全部收到，
// 且整条广播不被串行化的 500ms 等待放大。
func TestFanout_BroadcastManyClients_SlowClientDoesNotStallOthers(t *testing.T) {
	f := NewFanout()
	const n = 20
	clients := make([]*Client, 0, n)
	for i := 0; i < n; i++ {
		c := NewTestClient(fmt.Sprintf("c%d", i), nil)
		f.Add(c)
		f.Join("room-many", c.ID())
		clients = append(clients, c)
	}
	slow := clients[0]
	fillWriteQueue(t, slow)

	start := time.Now()
	f.BroadcastToRoom("room-many", protocol.EventRoomUpdated, "hello")
	elapsed := time.Since(start)

	if elapsed > 100*time.Millisecond {
		t.Fatalf("broadcast blocked %s on a slow client in a %d-member room", elapsed, n)
	}
	if got := slow.DroppedCount(); got != 1 {
		t.Fatalf("slow client DroppedCount = %d, want 1", got)
	}
	for _, c := range clients[1:] {
		select {
		case <-c.writeCh:
		default:
			t.Fatalf("client %s missed the broadcast", c.ID())
		}
	}
}

// 已关闭的客户端不得被广播写入（关闭后 writeCh 可能仍有空位）。
func TestFanout_BroadcastToRoom_SkipsClosedClient(t *testing.T) {
	f := NewFanout()
	c := NewTestClient("closed", nil)
	f.Add(c)
	f.Join("room-closed", "closed")
	c.Close()

	f.BroadcastToRoom("room-closed", protocol.EventRoomUpdated, "hello")

	if got := len(c.writeCh); got != 0 {
		t.Fatalf("closed client queued %d messages, want 0", got)
	}
}
