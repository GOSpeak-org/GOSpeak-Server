package jobs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// TestStartMuteExpiryScanner_SurvivesScanPanic 复现审查缺陷：
// scan() 直接跑在 ticker goroutine 里，一次 panic 就打死整个循环，
// 之后禁言到期清理永久停止（进程看起来还活着）。
func TestStartMuteExpiryScanner_SurvivesScanPanic(t *testing.T) {
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stop := StartMuteExpiryScanner(ctx, func() {
		if calls.Add(1) == 1 {
			panic("simulated scan panic")
		}
	}, 10*time.Millisecond)
	defer stop()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() >= 3 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("scanner died after panic: expected continued scans, got %d calls", calls.Load())
}

// TestRunScanSafely_RecoversNilScan nil 回调不应 panic。
func TestRunScanSafely_RecoversNilScan(t *testing.T) {
	runScanSafely(nil)
}
