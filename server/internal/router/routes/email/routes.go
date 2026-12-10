package email

import (
	"time"

	hAccount "GOSpeak/internal/handler/account"
	"GOSpeak/internal/middleware"

	"github.com/gin-gonic/gin"
)

func Register(r *gin.RouterGroup, h *hAccount.EmailVerificationHandler) {
	public := r.Group("")
	public.Use(middleware.RateLimit(5, time.Minute))
	public.POST("/send_code", h.SendCode)
	public.POST("/verify_code", h.VerifyCode)
}
