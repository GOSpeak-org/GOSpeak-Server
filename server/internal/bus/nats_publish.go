package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"
)

func (b *NATSBus) publish(ctx context.Context, subject string, env Envelope) error {
	if err := ctx.Err(); err != nil {
		b.droppedPublish.Add(1)
		log.Printf("[EventBus] publish canceled: %s %s: %v", env.Scope, env.Event, err)
		return err
	}
	if b.closed.Load() || b.nc == nil || !b.nc.IsConnected() {
		// 入口检查之后、入队之前存在竞态窗口，此处为 TOCTOU 兜底，非死代码。
		if err := ctx.Err(); err != nil {
			b.droppedPublish.Add(1)
			log.Printf("[EventBus] publish canceled: %s %s: %v", env.Scope, env.Event, err)
			return err
		}
		b.droppedPublish.Add(1)
		b.enqueuePending(subject, env)
		err := fmt.Errorf("nats publish %s: disconnected", subject)
		log.Printf("[EventBus] queue nats publish (disconnected): %s %s", env.Scope, env.Event)
		return err
	}
	data, err := json.Marshal(env)
	if err != nil {
		return err
	}
	if err := b.nc.Publish(subject, data); err != nil {
		return fmt.Errorf("nats publish %s: %w", subject, err)
	}
	return nil
}

func (b *NATSBus) deliverLocal(event string, payload interface{}) {
	d, ok := b.deliverer.Load().(Deliverer)
	if !ok || d == nil {
		return
	}
	d.BroadcastToNamespace(event, payload)
}

func (b *NATSBus) deliverLocalRoom(room, event string, payload interface{}) {
	d, ok := b.deliverer.Load().(Deliverer)
	if !ok || d == nil {
		return
	}
	d.BroadcastToRoom(room, event, payload)
}

// enqueuePending 缓存断线期间的跨实例事件；超出容量时丢弃并继续计数。
func (b *NATSBus) enqueuePending(subject string, env Envelope) {
	b.pendingMu.Lock()
	defer b.pendingMu.Unlock()
	if len(b.pending) >= maxPendingPublish {
		b.droppedPublish.Add(1)
		log.Printf("[EventBus] pending publish queue full, dropping: %s %s", env.Scope, env.Event)
		return
	}
	b.pending = append(b.pending, pendingEnvelope{subject: subject, env: env})
	if b.wal != nil {
		if err := b.wal.Append(subject, env); err != nil {
			log.Printf("[EventBus] wal append failed, keeping in memory only: %v", err)
		}
	}
}

// schedulePendingReplay 在独立 goroutine 中重放断线期间缓存的事件。
// ReconnectHandler 同步重放会阻塞 NATS 重连回调（最坏数分钟），
// 这里只做一次 CAS 后立刻返回；同一时刻只有一轮重放。
func (b *NATSBus) schedulePendingReplay() {
	if b.closed.Load() {
		return
	}
	if !b.replayInFlight.CompareAndSwap(false, true) {
		// 已有重放在进行：本次重连不再叠加，交给进行中的一轮。
		return
	}
	go func() {
		defer b.replayInFlight.Store(false)
		b.flushPending()
	}()
}

// replayBudgetOrDefault 返回单轮重放总时限；零值取默认常量。
func (b *NATSBus) replayBudgetOrDefault() time.Duration {
	if b.replayBudget > 0 {
		return b.replayBudget
	}
	return pendingReplayBudget
}

// replayPauseOrDefault 返回单轮重放的限流间隔；零值取默认常量。
func (b *NATSBus) replayPauseOrDefault() time.Duration {
	if b.replayPause > 0 {
		return b.replayPause
	}
	return pendingReplayPause
}

// publishPending 把一条缓存事件写回 NATS；未注入 publishFn 时走连接。
func (b *NATSBus) publishPending(subject string, data []byte) error {
	if b.publishFn != nil {
		return b.publishFn(subject, data)
	}
	if b.nc == nil {
		return fmt.Errorf("nats publish %s: no connection", subject)
	}
	return b.nc.Publish(subject, data)
}

// replayPending 单轮重放：每条只尝试一次（失败即丢弃并计数，不再入队，
// 避免连接反复抖动导致无限积压），并在总时限与限流间隔内裁剪。
// 返回成功条数与丢弃条数，便于测试断言。
func (b *NATSBus) replayPending(pending []pendingEnvelope, budget, pause time.Duration) (replayed, dropped int) {
	deadline := time.Now().Add(budget)
	for i, p := range pending {
		if time.Now().After(deadline) {
			// 超出总时限：剩余事件直接丢弃，保证重放不会无限拖长。
			remaining := len(pending) - i
			b.droppedPublish.Add(uint64(remaining))
			log.Printf("[EventBus] pending replay budget %s exhausted, dropped %d events", budget, remaining)
			return replayed, dropped + remaining
		}
		data, err := json.Marshal(p.env)
		if err != nil {
			continue
		}
		if err := b.publishPending(p.subject, data); err != nil {
			b.droppedPublish.Add(1)
			dropped++
			log.Printf("[EventBus] pending publish replay failed: %s %s: %v", p.env.Scope, p.env.Event, err)
		} else {
			replayed++
		}
		if pause > 0 && i < len(pending)-1 {
			time.Sleep(pause)
		}
	}
	return replayed, dropped
}

// flushPending 在重连后重放断线期间缓存的事件。重放失败不再入队，
// 避免连接反复抖动导致无限积压；最终一致性由共享 KV 兜底。
func (b *NATSBus) flushPending() {
	b.pendingMu.Lock()
	pending := b.pending
	b.pending = nil
	b.pendingMu.Unlock()
	if len(pending) > 0 {
		b.replayPending(pending, b.replayBudgetOrDefault(), b.replayPauseOrDefault())
	}
	if b.wal != nil {
		if err := b.wal.Truncate(); err != nil {
			log.Printf("[EventBus] wal truncate failed: %v", err)
		}
	}
}
