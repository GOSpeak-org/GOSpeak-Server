package user

import (
	hAccount "GOSpeak/internal/handler/account"
	"GOSpeak/internal/middleware"
	"GOSpeak/internal/permcode"

	"github.com/gin-gonic/gin"
)

func Register(r *gin.RouterGroup, h *hAccount.UserHandler) {
	r.POST("/profile", h.GetProfile)
	r.POST("/info", h.GetByName)
	r.GET("/preset-avatars", h.PresetAvatars)
	r.POST("/preset-avatars", h.PresetAvatars)
	r.POST("/update-profile", h.UpdateProfile)
	r.POST("/list", middleware.RequirePermission(permcode.PermUserRead), h.List)
	r.POST("/get", middleware.RequirePermission(permcode.PermUserRead), h.GetByUUID)
	r.POST("/delete", middleware.RequirePermission(permcode.PermUserDelete), h.Delete)
	r.POST("/update-role", middleware.RequirePermission(permcode.PermUserUpdate), h.UpdateRole)
}

// RegisterPushToken 挂载推送 token 上报（protected 组内）。
func RegisterPushToken(r *gin.RouterGroup, h *hAccount.PushTokenHandler) {
	r.POST("/push-token", h.Register)
}
