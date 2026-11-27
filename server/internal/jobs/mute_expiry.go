// Package jobs 提供后台定时任务。
package jobs

import (
	"context"
	"sync"
	"time"

	"GOSpeak/internal/logger"
)

// StartMuteExpiryScanner 周期调用 scan（如 MuteService.ListActiveMutes），
// 触发过期禁言的清理与 onExpired 回调（广播 member:unmuted + SFU 恢复）。
// 返回 stop 函数；stop 可重复调用，ctx 取消后停止。
func StartMuteExpiryScanner(ctx context.Context, scan func(), interval time.Duration) (stop func()) {
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case <-ticker.C:
				runScanSafely(scan)
			}
		}
	}()
	return func() { stopOnce.Do(func() { close(stopCh) }) }
}

// runScanSafely 执行一次到期扫描并吞掉 panic。
// 旧实现让 scan() 直接跑在 ticker goroutine 里：一次 panic 就会打死整个 goroutine，
// 之后禁言到期清理与解禁广播永久停止（进程看起来还活着）。
func runScanSafely(scan func()) {
	if scan == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			logger.WithComponent("Jobs").Errorf("[jobs] mute expiry scan panic recovered: %v", r)
		}
	}()
	scan()
}
