package infra

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"GOSpeak/internal/health"
	"GOSpeak/internal/middleware"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
)

// MonitorHandler 服务监控 SSE 处理器：只负责 HTTP/SSE 传输与流生命周期，
// 采集逻辑与 TTL 缓存由 health.Collector 提供（与 Prometheus /metrics 共用）。
type MonitorHandler struct {
	collector *health.Collector

	// closeOnce/closeCh 用于优雅关闭时主动结束 SSE 长连接：http.Server.Shutdown
	// 会等所有活跃 handler 返回，否则每个打开的监控标签页都会把关闭拖到超时。
	closeOnce sync.Once
	closeCh   chan struct{}
}

func NewMonitorHandler(collector *health.Collector) *MonitorHandler {
	return &MonitorHandler{
		collector: collector,
		closeCh:   make(chan struct{}),
	}
}

// CloseStreams 让所有正在推送的 SSE 监控流立即返回，供 server Shutdown 钩子调用。
// 可重复调用（幂等）。
func (h *MonitorHandler) CloseStreams() {
	h.closeOnce.Do(func() {
		if h.closeCh != nil {
			close(h.closeCh)
		}
	})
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
	snap0 := h.collect()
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
		case <-h.closeCh:
			// 服务端正在关闭：立刻返回让 http.Server.Shutdown 尽快收敛。
			return
		case <-ticker.C:
			snap := h.collect()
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

func (h *MonitorHandler) collect() health.Snapshot {
	if h.collector == nil {
		return health.Snapshot{}
	}
	return h.collector.Collect()
}
