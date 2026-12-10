package conversation

import (
	hChat "GOSpeak/internal/handler/chat"

	"github.com/gin-gonic/gin"
)

func RegisterProtected(r *gin.RouterGroup, h *hChat.ConversationHandler) {
	r.POST("/list", h.List)
	r.POST("/messages", h.Messages)
	r.POST("/mark-read", h.MarkRead)
	r.POST("/send", h.Send)
}
