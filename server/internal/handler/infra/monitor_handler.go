package infra

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/disk"

	"GOSpeak/internal/config"
	"GOSpeak/internal/middleware"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	gpsignal "GOSpeak/internal/signal"
)

// PluginStats 是插件管理侧的统计快照；由组合根注入，避免 handler 依赖 plugin 包。
type PluginStats struct {
	Registered  int
	Active      int
	Restarts    uint64
	APIRequests uint64
	APIErrors   uint64
}

type PluginStatsProvider interface {
	PluginStats() PluginStats
}

// InfraStats 抽象 DB/EventBus 统计来源，handler 不再直接依赖基础设施包。
type InfraStats interface {
	DBStats() sql.DBStats
	DBPing() error
	AuthStoreBackend() string
	BusMode() string
	BusConnected() bool
	BusInstanceID() string
	BusDroppedPublish() uint64
}

// MonitorHandler 服务监控 SSE 处理器
type MonitorHandler struct {
	startTime   time.Time
	signalHub   *gpsignal.Hub
	stats       InfraStats
	dbPath      string
	cpuSampler  *cpuSampler
	pluginStats PluginStatsProvider
}

func (h *MonitorHandler) SetPluginStats(provider PluginStatsProvider) {
	h.pluginStats = provider
}

func NewMonitorHandler(signalHub *gpsignal.Hub, cfg *config.Config, stats InfraStats) *MonitorHandler {
	h := &MonitorHandler{
		startTime: time.Now(),
		signalHub: signalHub,
		stats:     stats,
		dbPath:    cfg.DBPath,
	}
	h.cpuSampler = newCPUSampler()
	return h
}

// HealthStream SSE 流式推送服务健康指标
// 鉴权由 protected 路由组统一完成（Header/cookie 均可）；此处仅做防御性 admin 校验，
// 避免误注册到公开路由时泄露监控指标。
func (h *MonitorHandler) HealthStream(c *gin.Context) {
	claims := middleware.CurrentUser(c)
	if claims == nil {
		pkg.Fail(c, pkg.TOKEN_NOT_EXIST)
		return
	}
	if claims.Role != model.RoleAdmin {
		pkg.Fail(c, pkg.FORBIDDEN)
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)
	c.Writer.Flush()

	// 连接建立立即推送一次，避免前端空窗
	snap0 := h.Collect()
	if data0, err := json.Marshal(snap0); err != nil {
		log.Printf("[Monitor] marshal initial snapshot failed: %v", err)
	} else {
		_, _ = fmt.Fprintf(c.Writer, "data: %s\n\n", data0)
		c.Writer.Flush()
	}

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	clientGone := c.Request.Context().Done()

	for {
		select {
		case <-clientGone:
			return
		case <-ticker.C:
			snap := h.Collect()
			data, err := json.Marshal(snap)
			if err != nil {
				log.Printf("[Monitor] marshal snapshot failed: %v", err)
				continue
			}
			if _, err := fmt.Fprintf(c.Writer, "data: %s\n\n", data); err != nil {
				return
			}
			c.Writer.Flush()
		}
	}
}

// HealthSnapshot 是监控面板与 Prometheus 适配共用的只读快照。
type HealthSnapshot struct {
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

	PluginRegistered int    `json:"plugin_registered"`
	PluginActive     int    `json:"plugin_active"`
	PluginRestarts   uint64 `json:"plugin_restarts"`
	PluginAPICalls   uint64 `json:"plugin_api_calls"`
	PluginAPIErrors  uint64 `json:"plugin_api_errors"`
}

// Collect 返回当前健康快照，供 SSE 与 Prometheus 适配器读取。
func (h *MonitorHandler) Collect() HealthSnapshot {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	now := time.Now()
	snap := HealthSnapshot{
		Timestamp:     now.Format("15:04:05"),
		Uptime:        time.Since(h.startTime).Truncate(time.Second).String(),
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
		CPUPercent:    h.cpuSampler.percent(),
	}

	// 磁盘：取 DB 文件所在分区使用率
	if path := h.dbPath; path != "" {
		if stat, err := disk.Usage(filepath2Dir(path)); err == nil {
			snap.DiskUsedMB = roundMB(uint64(stat.Used))
			snap.DiskTotalMB = roundMB(uint64(stat.Total))
			snap.DiskPercent = round2(stat.UsedPercent)
		}
	}

	// 信令面业务统计
	if h.signalHub != nil {
		hs := h.signalHub.GetStats()
		snap.HubRoomCount = hs.RoomCount
		snap.HubParticipantCount = hs.ParticipantCount
		snap.HubOnlineUserCount = hs.OnlineUserCount
		snap.WSClientDropped = hs.WSClientDropped
	}

	// 基础设施统计由组合根注入，handler 不感知具体实现。
	if h.stats != nil {
		st := h.stats.DBStats()
		snap.DBInUse = st.InUse
		snap.DBIdle = st.Idle
		snap.DBMaxOpen = st.MaxOpenConnections
		snap.DBWaitCount = st.WaitCount
		snap.DBWaitDurationMs = st.WaitDuration.Milliseconds()
		if h.stats.DBPing() == nil {
			snap.DBConnected = true
		}

		snap.EventBusMode = h.stats.BusMode()
		snap.EventBusConnected = h.stats.BusConnected()
		snap.EventBusInstanceID = h.stats.BusInstanceID()
		snap.EventBusDroppedPublish = h.stats.BusDroppedPublish()

		snap.AuthStoreBackend = h.stats.AuthStoreBackend()
	}

	if h.pluginStats != nil {
		ps := h.pluginStats.PluginStats()
		snap.PluginRegistered = ps.Registered
		snap.PluginActive = ps.Active
		snap.PluginRestarts = ps.Restarts
		snap.PluginAPICalls = ps.APIRequests
		snap.PluginAPIErrors = ps.APIErrors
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
