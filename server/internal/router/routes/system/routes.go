package system

import (
	"time"

	hInfra "GOSpeak/internal/handler/infra"
	"GOSpeak/internal/middleware"

	"github.com/gin-gonic/gin"
)

// RegisterProtected 注册系统类端点。
//
//   - /stream 是运维监控流，仍然只放行 admin。
//   - /update/* 放行给所有已登录用户：客户端需要展示「当前连接的服务端版本」
//     以及是否有新版本，这是用户可见的信息，不是运维数据。检查端点带服务端
//     缓存（5 分钟）与上游限流负缓存，这里再加一层按 IP 的请求限流，避免
//     放开后变成打爆 GitHub API 的放大器。
func RegisterProtected(r *gin.RouterGroup, h *hInfra.MonitorHandler, u *hInfra.SystemUpdateHandler) {
	r.GET("/stream", middleware.RequireRole("admin"), h.HealthStream)

	update := r.Group("/update")
	{
		update.GET("/current", u.CurrentVersion)
		update.GET("/check", middleware.RateLimit(30, time.Minute), u.CheckUpdate)
	}
}
