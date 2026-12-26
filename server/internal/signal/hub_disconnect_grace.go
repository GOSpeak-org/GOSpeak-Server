package signal

import (
	"context"
	"time"

	"GOSpeak/internal/logger"
)

// DefaultDisconnectGracePeriod 是 WS 断连到 SFU 清理的默认宽限期。
// 覆盖常见的信令抖动（切网/锁屏/代理空闲超时/后端滚动重启）时长。
const DefaultDisconnectGracePeriod = 15 * time.Second

// cleanupPublishTimeout 限制一次 SFU 清理入队的等待上限，
// 防止 NATS 异常时同 key 的重连等待者被无限拉长。
const cleanupPublishTimeout = 3 * time.Second

// pendingCleanup 是一项被延迟的 SFU 清理任务。
// 除 timer 回调外的字段均由 h.cleanupMu 保护。
type pendingCleanup struct {
	room     string
	identity string
	deleted  bool
	timer    *time.Timer
	// cancelled 表示该 (room, identity) 已在宽限期内重新加入，清理不得再 dispatch。
	cancelled bool
	// done 非 nil 表示该清理已越过 live 检查、正在 dispatch（锁外执行）。
	// 同 key 的重连提交等待 done 关闭；其余 key 不受影响。由 h.cleanupMu 保护。
	done chan struct{}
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
// live 检查与「是否进入 dispatch」的判定在同一个 cleanupMu 临界区内完成：
// 重新加入路径（withPendingCleanupCancel）会取消仍待执行的清理，或等待同 key
// 已开始的 dispatch 完成后再提交成员关系。dispatch 本身在锁外执行，避免一次
// NATS 入队拖住其它房间的加入/重连。
func (h *Hub) runPendingCleanup(key string, pc *pendingCleanup) {
	h.cleanupMu.Lock()
	cur := h.pendingCleanups[key]
	if cur != pc || pc.cancelled {
		// 已被新断连任务替换或已在宽限期内取消。
		h.cleanupMu.Unlock()
		return
	}
	if h.roomHasLiveIdentity(pc.room, pc.identity) {
		delete(h.pendingCleanups, key)
		h.cleanupMu.Unlock()
		logger.WithComponent("Signal").Infof(
			"[Signal] disconnect grace: %s rejoined %s, skip sfu cleanup", pc.identity, pc.room,
		)
		return
	}
	pc.done = make(chan struct{})
	h.cleanupMu.Unlock()

	h.dispatchSFUCleanup(disconnectCleanup{room: pc.room, identity: pc.identity, deleted: pc.deleted})

	h.cleanupMu.Lock()
	close(pc.done)
	pc.done = nil
	// 期间可能已有新的断连任务替换了本条目，只清理仍属于自己的那份。
	if h.pendingCleanups[key] == pc {
		delete(h.pendingCleanups, key)
	}
	h.cleanupMu.Unlock()
}

// withPendingCleanupCancel 在 cleanupMu 临界区内执行成员关系提交 fn，
// 并取消该 (room, identity) 仍待执行的清理；若同 key 的清理已进入 dispatch，
// 先等它完成（只阻塞这个 key），再提交。其它 (room, identity) 不受影响。
// fn 内可以获取 h.mu，但不得再获取 cleanupMu（会自锁）。
// 返回被取消的清理任务，便于调用方在提交失败回滚时恢复。
func (h *Hub) withPendingCleanupCancel(room, identity string, fn func()) *pendingCleanup {
	h.cleanupMu.Lock()
	defer h.cleanupMu.Unlock()
	if identity != "" {
		key := pendingCleanupKey(room, identity)
		for {
			pc := h.pendingCleanups[key]
			if pc == nil || pc.done == nil {
				break
			}
			done := pc.done
			h.cleanupMu.Unlock()
			<-done
			h.cleanupMu.Lock()
		}
	}
	fn()
	return h.cancelledPendingCleanupLocked(room, identity)
}

// cancelledPendingCleanupLocked 取消待执行清理；调用方须持有 cleanupMu。
// 已进入 dispatch 的清理（pc.done != nil）不可取消，返回 nil。
func (h *Hub) cancelledPendingCleanupLocked(room, identity string) *pendingCleanup {
	if identity == "" {
		return nil
	}
	key := pendingCleanupKey(room, identity)
	pc := h.pendingCleanups[key]
	if pc == nil || pc.done != nil {
		// dispatch 已开始的清理无法取消；重连路径在 withPendingCleanupCancel 已等待其完成。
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
		ctx, cancel := context.WithTimeout(context.Background(), cleanupPublishTimeout)
		err := h.cleanupPub.PublishSFUCleanup(ctx, c.room, c.identity, c.deleted)
		cancel()
		if err != nil {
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
