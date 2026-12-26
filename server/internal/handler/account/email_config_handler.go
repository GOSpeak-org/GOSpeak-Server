package account

import (
	"GOSpeak/internal/handler/shared"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/service/account"

	"github.com/gin-gonic/gin"
)

type EmailConfigHandler struct {
	svc *account.EmailConfigService
}

func NewEmailConfigHandler(svc *account.EmailConfigService) *EmailConfigHandler {
	return &EmailConfigHandler{svc: svc}
}

func (h *EmailConfigHandler) Get(c *gin.Context) {
	cfg, err := h.svc.Get()
	if err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, account.ToPublicEmailConfig(cfg, h.svc.IsVerificationAvailable()))
}

func (h *EmailConfigHandler) Update(c *gin.Context) {
	var req account.UpdateEmailConfigRequest
	if !shared.BindJSON(c, &req) {
		return
	}
	cfg, err := h.svc.UpdateFromDTO(&req)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, account.ToPublicEmailConfig(cfg, h.svc.IsVerificationAvailable()))
}
