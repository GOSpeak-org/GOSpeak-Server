package domain

import (
	"GOSpeak/internal/handler/shared"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/service/domain"

	"github.com/gin-gonic/gin"
)

// InviteJoinHandler 内联注册、加入、申请查询与撤销。
type InviteJoinHandler struct {
	joinSvc *domain.InviteJoinService
	cookie  *shared.AuthCookieConfig
}

func NewInviteJoinHandler(joinSvc *domain.InviteJoinService, cookie *shared.AuthCookieConfig) *InviteJoinHandler {
	if cookie == nil {
		cookie = shared.DefaultAuthCookieConfig()
	}
	return &InviteJoinHandler{joinSvc: joinSvc, cookie: cookie}
}

// Register 内联注册：验码 → 建用户 → 按域策略入域或提交申请 → 签发 Cookie。
// @Summary      邀请码内联注册
// @Tags         邀请
// @Accept       json
// @Produce      json
// @Param        request  body  domain.InviteRegisterRequest  true  "邀请码与注册信息"
// @Success      200  {object}  pkg.Response
// @Router       /invite/register [post]
func (h *InviteJoinHandler) Register(c *gin.Context) {
	var req domain.InviteRegisterRequest
	if !shared.BindJSON(c, &req) {
		return
	}
	resp, err := h.joinSvc.RegisterAndJoin(&req)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}
	h.cookie.Set(c, resp.Token, resp.RefreshToken)
	pkg.Success(c, resp)
}

type inviteJoinRequest struct {
	Code       string `json:"code"`
	DomainUUID string `json:"domain_uuid"`
}

// Join 已登录用户加入域（邀请码或公开域免码）。
// @Summary      加入域
// @Tags         邀请
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Param        request  body  inviteJoinRequest  true  "邀请码或域名 UUID"
// @Success      200  {object}  pkg.Response
// @Router       /invite/join [post]
func (h *InviteJoinHandler) Join(c *gin.Context) {
	var req inviteJoinRequest
	if !shared.BindJSON(c, &req) {
		return
	}
	resp, err := h.joinSvc.Join(shared.CurrentUserUUID(c), &domain.InviteJoinRequest{
		Code: req.Code, DomainUUID: req.DomainUUID,
	})
	if err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, resp)
}

type domainUUIDOnlyRequest struct {
	DomainUUID string `json:"domain_uuid" binding:"required"`
}

// MyRequest 查询自己在该域的申请状态。
// @Summary      查询加入申请状态
// @Tags         邀请
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Param        request  body  domainUUIDOnlyRequest  true  "域名 UUID"
// @Success      200  {object}  pkg.Response
// @Router       /invite/my-request [post]
func (h *InviteJoinHandler) MyRequest(c *gin.Context) {
	var req domainUUIDOnlyRequest
	if !shared.BindJSON(c, &req) {
		return
	}
	view, err := h.joinSvc.MyRequest(shared.CurrentUserUUID(c), req.DomainUUID)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, view)
}

type myJoinRequestsRequest struct {
	DomainUUIDs []string `json:"domain_uuids"`
}

// MyRequests 批量查询自己在多个域的申请状态。
// @Summary      批量查询加入申请状态
// @Tags         邀请
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Param        request  body  myJoinRequestsRequest  true  "域名 UUID 列表"
// @Success      200  {object}  pkg.Response
// @Router       /invite/my-requests [post]
func (h *InviteJoinHandler) MyRequests(c *gin.Context) {
	var req myJoinRequestsRequest
	if !shared.BindJSON(c, &req) {
		return
	}
	resp, err := h.joinSvc.MyRequests(shared.CurrentUserUUID(c), req.DomainUUIDs)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, resp)
}

// CancelRequest 撤销自己的待审申请。
// @Summary      撤销加入申请
// @Tags         邀请
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Param        request  body  domainUUIDOnlyRequest  true  "域名 UUID"
// @Success      200  {object}  pkg.Response
// @Router       /invite/cancel-request [post]
func (h *InviteJoinHandler) CancelRequest(c *gin.Context) {
	var req domainUUIDOnlyRequest
	if !shared.BindJSON(c, &req) {
		return
	}
	if err := h.joinSvc.CancelRequest(shared.CurrentUserUUID(c), req.DomainUUID); err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, gin.H{"ok": true})
}
