package ws

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"GOSpeak/internal/logger"
)

// sendAllTimeout 是一次广播扇出的**总时限**。
//
// 广播路径必须整体有界：逐客户端入队本身是非阻塞的，但大房间（数千成员）
// 逐个遍历仍可能因 GC 停顿、锁竞争累积到不可接受的长度，进而占住 bus 投递
// worker。超过该时限后不再尝试剩余 targets，直接计入 dropped——宁可让部分
// 成员这一帧丢失（客户端会通过增量补拉 ListSince 自愈），也不拖垮投递 worker。
//
// 取值 500ms：与客户端单条发送超时 sendQueueTimeout 同量级，且远小于
// bus deliver worker 的可接受占用时长。
//
// 声明为 var 而非 const：测试需要把它压到 0 以确定性地触发「超时裁剪」分支，
// 生产路径不修改它。
var sendAllTimeout = 500 * time.Millisecond

// Fanout 实现 Broadcaster 接口。
// 房间名使用复合键（由 signal.roomKey 生成）以支持 Domain 命名空间隔离。
// 线程安全，读写分离（广播时只加 RLock）。
type Fanout struct {
	mu      sync.RWMutex
	rooms   map[string]map[string]*Client // roomKey -> clientID -> *Client
	clients map[string]*Client            // clientID -> *Client
	// clientRooms 是反向索引：clientID -> 其加入的房间集合，
	// Remove 只迭代该 client 实际加入的房间，避免 O(房间总数) 全表扫描。
	clientRooms map[string]map[string]struct{}

	// fanoutDropped 是**扇出级**丢弃计数：包含「客户端队列满」与
	// 「超出 sendAll 总时限被裁剪」两类丢弃。客户端级 c.dropped 只统计前者，
	// 这里补上后者，监控可据此判断大房间广播是否已在降级。
	fanoutDropped uint64
}

// compile-time interface check
var _ Broadcaster = (*Fanout)(nil)

// NewFanout 创建一个空的扇出。
func NewFanout() *Fanout {
	return &Fanout{
		rooms:       make(map[string]map[string]*Client),
		clients:     make(map[string]*Client),
		clientRooms: make(map[string]map[string]struct{}),
	}
}

// Add 实现 Broadcaster.Add。
func (f *Fanout) Add(c *Client) {
	f.mu.Lock()
	f.clients[c.ID()] = c
	f.mu.Unlock()
}

// Remove 实现 Broadcaster.Remove — 注销客户端并清理空房间。
// 返回值语义：client 离开后仍保留成员的房间；被清空的房间不会出现在返回列表中。
func (f *Fanout) Remove(clientID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	delete(f.clients, clientID)

	var rooms []string
	// 仅遍历该 client 实际加入的房间，避免 O(房间总数) 全表扫描。
	for room := range f.clientRooms[clientID] {
		if members, ok := f.rooms[room]; ok {
			delete(members, clientID)
			if len(members) == 0 {
				delete(f.rooms, room)
				continue
			}
			rooms = append(rooms, room)
		}
	}
	delete(f.clientRooms, clientID)
	return rooms
}

// Join 实现 Broadcaster.Join。
func (f *Fanout) Join(room, clientID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.clients[clientID]
	if !ok {
		return
	}
	if f.rooms[room] == nil {
		f.rooms[room] = make(map[string]*Client)
	}
	f.rooms[room][clientID] = c
	if f.clientRooms[clientID] == nil {
		f.clientRooms[clientID] = make(map[string]struct{})
	}
	f.clientRooms[clientID][room] = struct{}{}
}

// Leave 实现 Broadcaster.Leave。
func (f *Fanout) Leave(room, clientID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if members, ok := f.rooms[room]; ok {
		delete(members, clientID)
		if len(members) == 0 {
			delete(f.rooms, room)
		}
	}
	if joined, ok := f.clientRooms[clientID]; ok {
		delete(joined, room)
		if len(joined) == 0 {
			delete(f.clientRooms, clientID)
		}
	}
}

// BroadcastToRoom 实现 Broadcaster.BroadcastToRoom。
// 在 RLock 下拷贝成员指针切片后释放锁，避免持锁调用 Send。
func (f *Fanout) BroadcastToRoom(room, event string, data interface{}) {
	payload := map[string]interface{}{"event": event, "data": data}
	f.mu.RLock()
	members := f.rooms[room]
	// 拷贝指针，避免在 Send 阻塞时持锁
	targets := make([]*Client, 0, len(members))
	for _, c := range members {
		targets = append(targets, c)
	}
	f.mu.RUnlock()
	f.sendAll(targets, payload)
}

// BroadcastToNamespace 实现 Broadcaster.BroadcastToNamespace。
func (f *Fanout) BroadcastToNamespace(event string, data interface{}) {
	payload := map[string]interface{}{"event": event, "data": data}
	f.mu.RLock()
	all := make([]*Client, 0, len(f.clients))
	for _, c := range f.clients {
		all = append(all, c)
	}
	f.mu.RUnlock()
	f.sendAll(all, payload)
}

// sendAll 将 payload 序列化一次，再非阻塞投递到所有目标客户端的发送队列。
//
// 广播路径必须整体非阻塞，且必须**有界**：
//   - 逐客户端入队走 trySendRaw（select/default 非阻塞写 writeCh），队列满即丢弃；
//   - 不再对慢客户端做同步 wg.Wait —— 旧实现用无缓冲 jobs + 同步等待把
//     单客户端 500ms 发送超时放大成 ceil(N/8)×500ms，大房间广播会长时间占住
//     bus 投递 worker，压满 deliverCh 后开始丢弃跨实例事件；
//   - 整个扇出受 sendAllTimeout 约束：超时后剩余 targets 不再尝试，直接计入
//     dropped（客户端可经 ListSince 增量补拉自愈）。
//
// 丢弃统一计入 fanoutDropped（扇出级），客户端级 dropped 仍由 Client 自己维护。
// 返回本次丢弃条数，便于调用方或测试断言。
func (f *Fanout) sendAll(targets []*Client, payload interface{}) uint64 {
	if len(targets) == 0 {
		return 0
	}
	data, err := json.Marshal(payload)
	if err != nil {
		logger.WithComponent("WS").Infof("[ws] broadcast marshal error: %v", err)
		return 0
	}

	ctx, cancel := context.WithTimeout(context.Background(), sendAllTimeout)
	defer cancel()

	var dropped uint64
	for i, c := range targets {
		// 总时限裁剪：超时后剩余 targets 直接丢弃，不再逐条尝试。
		if ctx.Err() != nil {
			remaining := uint64(len(targets) - i)
			dropped += remaining
			atomic.AddUint64(&f.fanoutDropped, remaining)
			logger.WithComponent("WS").Infof(
				"[ws] broadcast deadline exceeded after %d/%d targets, dropped %d",
				i, len(targets), remaining)
			break
		}
		// 非阻塞入队：队列满 / 已关闭都会立刻返回 false。
		if !c.trySendRaw(data) {
			dropped++
			atomic.AddUint64(&f.fanoutDropped, 1)
		}
	}
	return dropped
}

// ForEach 实现 Broadcaster.ForEach。
func (f *Fanout) ForEach(room string, fn func(ClientMessenger) bool) {
	f.mu.RLock()
	members := f.rooms[room]
	// 拷贝指针，避免在 fn 阻塞时持锁
	targets := make([]*Client, 0, len(members))
	for _, c := range members {
		targets = append(targets, c)
	}
	f.mu.RUnlock()
	for _, c := range targets {
		if !fn(c) {
			return
		}
	}
}

// RoomExists 实现 Broadcaster.RoomExists。
func (f *Fanout) RoomExists(room string) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return len(f.rooms[room]) > 0
}

// GetClient 实现 Broadcaster.GetClient。
// 未注册的 clientID 返回接口 nil（而非 (*Client)(nil)），
// 调用方 `== nil` 判空才可靠。
func (f *Fanout) GetClient(clientID string) ClientMessenger {
	f.mu.RLock()
	c, ok := f.clients[clientID]
	f.mu.RUnlock()
	if !ok {
		return nil
	}
	return c
}

// CloseAll 实现 Broadcaster.CloseAll — 快照当前注册客户端后逐个关闭。
func (f *Fanout) CloseAll() {
	f.mu.RLock()
	targets := make([]*Client, 0, len(f.clients))
	for _, c := range f.clients {
		targets = append(targets, c)
	}
	f.mu.RUnlock()
	for _, c := range targets {
		c.Close()
	}
}

// DroppedCount 汇总所有已注册客户端的显式降级丢弃消息数，供监控面板使用。
//
// 口径：客户端级（队列满）丢弃之和，**不含**扇出级因总时限裁剪丢弃的部分——
// 后者用 FanoutDroppedCount 查询。两者相加才是本次进程的广播丢弃总量。
func (f *Fanout) DroppedCount() uint64 {
	f.mu.RLock()
	defer f.mu.RUnlock()
	var total uint64
	for _, c := range f.clients {
		total += c.DroppedCount()
	}
	return total
}

// FanoutDroppedCount 返回扇出级累计丢弃数（队列满 + 超时裁剪），
// 与 DroppedCount 互补：大房间被总时限裁剪时，客户端根本没有被写入过，
// 只有这个计数能反映降级发生。
func (f *Fanout) FanoutDroppedCount() uint64 {
	return atomic.LoadUint64(&f.fanoutDropped)
}
