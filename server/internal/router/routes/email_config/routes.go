package email_config

import (
	hAccount "GOSpeak/internal/handler/account"
	"GOSpeak/internal/middleware"
	"GOSpeak/internal/permcode"

	"github.com/gin-gonic/gin"
)

func RegisterProtected(r *gin.RouterGroup, h *hAccount.EmailConfigHandler) {
	r.POST("/config", middleware.RequirePermission(permcode.PermEmailConfigRead), h.Get)
	r.POST("/update-config", middleware.RequirePermission(permcode.PermEmailConfigManage), h.Update)
}
