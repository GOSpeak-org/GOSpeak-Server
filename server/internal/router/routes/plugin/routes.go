package plugin

import (
	hInfra "GOSpeak/internal/handler/infra"

	"github.com/gin-gonic/gin"
)

// RegisterProtected 注册插件管理接口；调用方负责挂载 JWT/管理员角色中间件。
func RegisterProtected(r *gin.RouterGroup, h *hInfra.PluginHandler) {
	r.GET("/list", h.List)

	r.POST("/install", h.Install)
	r.POST("/upgrade", h.Upgrade)
	r.POST("/reload", h.Reload)
	r.POST("/uninstall", h.Uninstall)
	r.POST("/enable", h.Enable)
	r.POST("/disable", h.Disable)
	r.POST("/config", h.Config)
}
