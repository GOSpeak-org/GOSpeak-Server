// Package health 提供与传输层无关的服务健康快照采集。
// SSE 监控面板（handler/infra）与 Prometheus 指标（internal/metrics）共用同一个 Collector，
// 共享 TTL 缓存，避免多个消费方各自重复执行磁盘/DB/信令采集。
package health

import (
	"database/sql"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/disk"
)

// InfraStats 抽象 DB/EventBus/认证存储的统计来源，采集器不直接依赖 repository/bus 全局。
type InfraStats interface {
	DBStats() sql.DBStats
	DBPing() error
	AuthStoreBackend() string
	BusStats() BusStats
}

// BusStats 是事件总线运行状态的一次性快照。
type BusStats struct {
	Mode           string
	Connected      bool
	InstanceID     string
	DroppedPublish uint64
}

// SignalStatsSource 抽象信令面统计，由组合根注入；采集器不依赖 signal.Hub 具体类型。
type SignalStatsSource interface {
	SignalStats() (roomCount, participantCount, onlineUserCount int, wsClientDropped uint64)
}

// Snapshot 是监控面板与 Prometheus 适配共用的只读健康快照。
type Snapshot struct {
	Timestamp string `json:"timestamp"`
	Uptime    string `json:"uptime"`

	// Go runtime
	NumGoroutine  int     `json:"num_goroutine"`
	NumCPU        int     `json:"num_cpu"`
	AllocMB       float64 `json:"alloc_mb"`
	TotalAllocMB  float64 `json:"total_alloc_mb"`
	SysMB         float64 `json:"sys_mb"`
	NumGC         uint32  `json:"num_gc"`
	HeapObjects   uint64  `json:"heap_objects"`
	GCPauseMs     float64 `json:"gc_pause_ms"`
	GCCPUFraction float64 `json:"gc_cpu_fraction"`

	// 进程/系统
	PID         int     `json:"pid"`
	CPUPercent  float64 `json:"cpu_percent"`
	DiskUsedMB  float64 `json:"disk_used_mb"`
	DiskTotalMB float64 `json:"disk_total_mb"`
	DiskPercent float64 `json:"disk_percent"`

	// 业务
	HubRoomCount        int    `json:"hub_room_count"`
	HubParticipantCount int    `json:"hub_participant_count"`
	HubOnlineUserCount  int    `json:"hub_online_user_count"`
	WSClientDropped     uint64 `json:"ws_client_dropped"`

	// DB 连接池
	DBConnected      bool  `json:"db_connected"`
	DBInUse          int   `json:"db_in_use"`
	DBIdle           int   `json:"db_idle"`
	DBMaxOpen        int   `json:"db_max_open"`
	DBWaitCount      int64 `json:"db_wait_count"`
	DBWaitDurationMs int64 `json:"db_wait_duration_ms"`

	// EventBus
	EventBusMode           string `json:"eventbus_mode"`
	EventBusConnected      bool   `json:"eventbus_connected"`
	EventBusInstanceID     string `json:"eventbus_instance_id"`
	EventBusDroppedPublish uint64 `json:"eventbus_dropped_publish"`

	// Shared multi-instance backends
	AuthStoreBackend string `json:"auth_store_backend"`
}

// snapshotTTL 让多个 SSE 连接与 Prometheus 抓取共享同一份采集结果，
// 避免每个 admin 标签页每 2s 各跑一次 disk.Usage/DBPing/全量成员统计。
const snapshotTTL = time.Second

// Collector 负责采集健康快照并做短 TTL 缓存；不感知 gin / SSE / metrics。
type Collector struct {
	startTime   time.Time
	signalStats SignalStatsSource
	stats       InfraStats
	dbPath      string
	cpuSampler  *cpuSampler
	ttl         time.Duration

	collectMu sync.Mutex
	lastSnap  Snapshot
	lastAt    time.Time
}

func NewCollector(signalStats SignalStatsSource, dbPath string, stats InfraStats) *Collector {
	c := &Collector{
		startTime:   time.Now(),
		signalStats: signalStats,
		stats:       stats,
		dbPath:      dbPath,
		ttl:         snapshotTTL,
	}
	c.cpuSampler = newCPUSampler()
	return c
}

// Collect 返回当前健康快照（短 TTL 复用，多个订阅者共享一份采集结果）。
func (c *Collector) Collect() Snapshot {
	c.collectMu.Lock()
	defer c.collectMu.Unlock()
	if c.ttl > 0 && !c.lastAt.IsZero() && time.Since(c.lastAt) < c.ttl {
		return c.lastSnap
	}
	c.lastSnap = c.collectUncached()
	c.lastAt = time.Now()
	return c.lastSnap
}

func (c *Collector) collectUncached() Snapshot {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	now := time.Now()
	snap := Snapshot{
		Timestamp:     now.Format("15:04:05"),
		Uptime:        time.Since(c.startTime).Truncate(time.Second).String(),
		NumGoroutine:  runtime.NumGoroutine(),
		NumCPU:        runtime.NumCPU(),
		AllocMB:       roundMB(m.Alloc),
		TotalAllocMB:  roundMB(m.TotalAlloc),
		SysMB:         roundMB(m.Sys),
		NumGC:         m.NumGC,
		HeapObjects:   m.HeapObjects,
		GCPauseMs:     float64(m.PauseTotalNs) / 1e6,
		GCCPUFraction: m.GCCPUFraction,
		PID:           os.Getpid(),
		CPUPercent:    c.cpuSampler.percent(),
	}

	// 磁盘：取 DB 文件所在分区使用率
	if path := c.dbPath; path != "" {
		if stat, err := disk.Usage(filepath2Dir(path)); err == nil {
			snap.DiskUsedMB = roundMB(uint64(stat.Used))
			snap.DiskTotalMB = roundMB(uint64(stat.Total))
			snap.DiskPercent = round2(stat.UsedPercent)
		}
	}

	// 信令面业务统计
	if c.signalStats != nil {
		snap.HubRoomCount, snap.HubParticipantCount, snap.HubOnlineUserCount, snap.WSClientDropped = c.signalStats.SignalStats()
	}

	// 基础设施统计由组合根注入，采集器不感知具体实现。
	if c.stats != nil {
		st := c.stats.DBStats()
		snap.DBInUse = st.InUse
		snap.DBIdle = st.Idle
		snap.DBMaxOpen = st.MaxOpenConnections
		snap.DBWaitCount = st.WaitCount
		snap.DBWaitDurationMs = st.WaitDuration.Milliseconds()
		if c.stats.DBPing() == nil {
			snap.DBConnected = true
		}

		busStats := c.stats.BusStats()
		snap.EventBusMode = busStats.Mode
		snap.EventBusConnected = busStats.Connected
		snap.EventBusInstanceID = busStats.InstanceID
		snap.EventBusDroppedPublish = busStats.DroppedPublish

		snap.AuthStoreBackend = c.stats.AuthStoreBackend()
	}

	return snap
}

func roundMB(bytes uint64) float64 {
	return float64(int(float64(bytes)/1024/1024*100)) / 100
}

func round2(v float64) float64 {
	return float64(int(v*100)) / 100
}

// filepath2Dir 取路径所在目录，路径不存在时回退到当前目录。
func filepath2Dir(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == os.PathSeparator {
			return path[:i]
		}
	}
	return "."
}

// cpuSampler 后台定期采样整机 CPU 使用率，collect 只读缓存值，避免阻塞 SSE。
type cpuSampler struct {
	mu   sync.RWMutex
	pct  float64
	stop chan struct{}
}

func newCPUSampler() *cpuSampler {
	s := &cpuSampler{stop: make(chan struct{})}
	go s.loop()
	return s
}

func (s *cpuSampler) loop() {
	// 首次采样填充初值
	if pcts, err := cpu.Percent(time.Second, false); err == nil && len(pcts) > 0 {
		s.mu.Lock()
		s.pct = round2(pcts[0])
		s.mu.Unlock()
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			if pcts, err := cpu.Percent(time.Second, false); err == nil && len(pcts) > 0 {
				s.mu.Lock()
				s.pct = round2(pcts[0])
				s.mu.Unlock()
			}
		}
	}
}

func (s *cpuSampler) percent() float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.pct
}
