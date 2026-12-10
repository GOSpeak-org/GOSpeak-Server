package user_group

import (
	hAccount "GOSpeak/internal/handler/account"

	"github.com/gin-gonic/gin"
)

func RegisterProtected(r *gin.RouterGroup, h *hAccount.UserGroupHandler) {
	r.POST("/list", h.List)
	r.POST("/create", h.Create)
	r.POST("/update", h.Update)
	r.POST("/delete", h.Delete)
}
