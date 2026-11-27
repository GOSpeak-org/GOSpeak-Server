package ws

import (
	"GOSpeak/internal/logger"
	"encoding/json"
	"sync"
)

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
// 广播路径必须非阻塞：sendRaw 在队列满时会等待 500ms 发送超时，旧实现用
// 无缓冲 jobs + 同步 wg.Wait 串行化这些等待（8 个 worker 把单客户端 500ms
// 放大成 ceil(N/8)×500ms），大房间广播会因此长时间占用 bus 投递 worker，
// 压满 deliverCh 后开始丢弃跨实例事件。这里改为「满即丢弃并计数」：
// 慢客户端的积压由 writeCh 容量与 DroppedCount 指标暴露，不拖累其他成员。
func (f *Fanout) sendAll(targets []*Client, payload interface{}) {
	if len(targets) == 0 {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		logger.WithComponent("WS").Infof("[ws] broadcast marshal error: %v", err)
		return
	}
	for _, c := range targets {
		c.trySendRaw(data)
	}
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
func (f *Fanout) DroppedCount() uint64 {
	f.mu.RLock()
	defer f.mu.RUnlock()
	var total uint64
	for _, c := range f.clients {
		total += c.DroppedCount()
	}
	return total
}
