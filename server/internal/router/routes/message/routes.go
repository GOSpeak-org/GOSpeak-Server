package message

import (
	hChat "GOSpeak/internal/handler/chat"

	"github.com/gin-gonic/gin"
)

func RegisterProtected(r *gin.RouterGroup, h *hChat.MessageHandler) {
	r.POST("/messages/list", h.List)
	r.POST("/messages/search", h.Search)
	r.POST("/messages/react", h.React)
	r.POST("/messages/since", h.Since)
	// 跨端未读游标：mark-read 推进游标，unread 拉取全部游标。
	r.POST("/messages/mark-read", h.MarkRead)
	r.POST("/messages/unread", h.Unread)
}
