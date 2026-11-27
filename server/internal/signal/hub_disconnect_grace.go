package signal

import (
	"context"
	"time"

	"GOSpeak/internal/logger"
)

// DefaultDisconnectGracePeriod 是 WS 断连到 SFU 清理的默认宽限期。
// 覆盖常见的信令抖动（切网/锁屏/代理空闲超时/后端滚动重启）时长。
const DefaultDisconnectGracePeriod = 15 * time.Second

// pendingCleanup 是一项被延迟的 SFU 清理任务。
// 除 timer 回调外的字段均由 h.cleanupMu 保护。
type pendingCleanup struct {
	room     string
	identity string
	deleted  bool
	timer    *time.Timer
	// cancelled 表示该 (room, identity) 已在宽限期内重新加入，清理不得再 dispatch。
	cancelled bool
}

func pendingCleanupKey(room, identity string) string {
	return room + "\x00" + identity
}

// scheduleDisconnectCleanup 延迟执行一次断连 SFU 清理。
// grace 窗口内同一 identity 重新加入同一房间会取消清理（见 cancelPendingCleanup），
// 避免一次 WS 抖动就把媒体 participant 移除导致「被踢」。
func (h *Hub) scheduleDisconnectCleanup(c disconnectCleanup) {
	if c.identity == "" || h.disconnectGrace <= 0 {
		h.dispatchSFUCleanup(c)
		return
	}
	key := pendingCleanupKey(c.room, c.identity)
	pc := &pendingCleanup{room: c.room, identity: c.identity, deleted: c.deleted}
	h.cleanupMu.Lock()
	if old := h.pendingCleanups[key]; old != nil {
		old.timer.Stop()
		old.cancelled = true
	}
	pc.timer = time.AfterFunc(h.disconnectGrace, func() { h.runPendingCleanup(key, pc) })
	h.pendingCleanups[key] = pc
	h.cleanupMu.Unlock()
}

// runPendingCleanup 在宽限期结束后执行清理；若期间已重新加入则跳过。
//
// live 检查与 dispatch 决策必须在同一个 cleanupMu 临界区内完成：
// 重新加入路径（withPendingCleanupCancel）在同一个 cleanupMu 下提交成员关系
// 并取消清理。旧实现先 delete key 再检查，重连后的 cancel 拿不到 key，
// 于是「检查时尚未重连、dispatch 时已重连」的窗口会把刚重连成员的媒体清掉。
func (h *Hub) runPendingCleanup(key string, pc *pendingCleanup) {
	h.cleanupMu.Lock()
	defer h.cleanupMu.Unlock()

	cur := h.pendingCleanups[key]
	if cur != pc || pc.cancelled {
		// 已被新断连任务替换或已在宽限期内取消。
		return
	}
	if h.roomHasLiveIdentity(pc.room, pc.identity) {
		delete(h.pendingCleanups, key)
		logger.WithComponent("Signal").Infof(
			"[Signal] disconnect grace: %s rejoined %s, skip sfu cleanup", pc.identity, pc.room,
		)
		return
	}
	delete(h.pendingCleanups, key)
	// dispatch 仍在 cleanupMu 内：之后才提交的重连一定发生在清理之后，
	// 语义上等价于宽限期先到期，不会出现「重连提交后仍删媒体」。
	h.dispatchSFUCleanup(disconnectCleanup{room: pc.room, identity: pc.identity, deleted: pc.deleted})
}

// withPendingCleanupCancel 在 cleanupMu 临界区内执行成员关系提交 fn，
// 并取消该 (room, identity) 的待执行清理，使「重连提交」与「宽限清理」互斥。
// fn 内可以获取 h.mu，但不得再获取 cleanupMu（会自锁）。
// 返回被取消的清理任务，便于调用方在提交失败回滚时恢复。
func (h *Hub) withPendingCleanupCancel(room, identity string, fn func()) *pendingCleanup {
	h.cleanupMu.Lock()
	defer h.cleanupMu.Unlock()
	fn()
	return h.cancelledPendingCleanupLocked(room, identity)
}

// cancelledPendingCleanupLocked 取消待执行清理；调用方须持有 cleanupMu。
func (h *Hub) cancelledPendingCleanupLocked(room, identity string) *pendingCleanup {
	if identity == "" {
		return nil
	}
	key := pendingCleanupKey(room, identity)
	pc := h.pendingCleanups[key]
	if pc == nil {
		return nil
	}
	pc.timer.Stop()
	pc.cancelled = true
	delete(h.pendingCleanups, key)
	logger.WithComponent("Signal").Infof(
		"[Signal] disconnect grace: cancel pending sfu cleanup for %s in %s", identity, room,
	)
	return pc
}

// restorePendingCleanup 在重连提交后回滚时恢复被取消的清理，
// 避免一次失败的 join 让断连者的媒体 participant 永久残留。
func (h *Hub) restorePendingCleanup(pc *pendingCleanup) {
	if pc == nil || h.disconnectGrace <= 0 {
		return
	}
	key := pendingCleanupKey(pc.room, pc.identity)
	h.cleanupMu.Lock()
	defer h.cleanupMu.Unlock()
	if existing := h.pendingCleanups[key]; existing != nil {
		return
	}
	pc.cancelled = false
	pc.timer = time.AfterFunc(h.disconnectGrace, func() { h.runPendingCleanup(key, pc) })
	h.pendingCleanups[key] = pc
	logger.WithComponent("Signal").Infof(
		"[Signal] disconnect grace: restore pending sfu cleanup for %s in %s", pc.identity, pc.room,
	)
}

// cancelPendingCleanup 在成员重新加入房间时调用，取消该 (room, identity) 的延迟清理。
func (h *Hub) cancelPendingCleanup(room, identity string) {
	if identity == "" {
		return
	}
	h.cleanupMu.Lock()
	h.cancelledPendingCleanupLocked(room, identity)
	h.cleanupMu.Unlock()
}

// dispatchSFUCleanup 执行实际的 SFU 清理（入队优先，失败降级内联）。
func (h *Hub) dispatchSFUCleanup(c disconnectCleanup) {
	// 空房删除前二次确认本实例房间仍为空/已不存在：宽限窗口内可能有他人已进房，
	// 此时只移除断连者，不删除房间。
	if c.deleted && !h.roomIsEmptyOrAbsent(c.room) {
		c.deleted = false
	}
	if h.cleanupPub != nil {
		if err := h.cleanupPub.PublishSFUCleanup(context.Background(), c.room, c.identity, c.deleted); err != nil {
			logger.WithComponent("Signal").Warnf(
				"[Signal] enqueue sfu cleanup failed, run inline: room=%s err=%v", c.room, err,
			)
			h.runCleanupsInline([]disconnectCleanup{c})
		}
		return
	}
	h.runCleanupsInline([]disconnectCleanup{c})
}

// roomHasLiveIdentity 判断房间当前是否仍有该 identity 的在线成员（本地）。
func (h *Hub) roomHasLiveIdentity(roomKey, identity string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	room, ok := h.rooms[roomKey]
	if !ok {
		return false
	}
	return roomLookupIdentity(room, identity) != nil
}

// roomIsEmptyOrAbsent 判断本地房间是否已不存在或没有成员。
func (h *Hub) roomIsEmptyOrAbsent(roomKey string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	room, ok := h.rooms[roomKey]
	return !ok || len(room.Members) == 0
}
