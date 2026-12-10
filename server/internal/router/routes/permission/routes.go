package permission

import (
	hAccount "GOSpeak/internal/handler/account"
	"GOSpeak/internal/middleware"
	"GOSpeak/internal/permcode"

	"github.com/gin-gonic/gin"
)

func RegisterProtected(r *gin.RouterGroup, h *hAccount.PermissionHandler) {
	r.POST("/list", middleware.RequirePermission(permcode.PermRoleRead), h.ListPermissions)
	r.POST("/role", middleware.RequirePermission(permcode.PermRoleRead), h.GetRolePermissions)
	r.POST("/sync", middleware.RequirePermission(permcode.PermRoleManage), h.SyncRolePermissions)
}
