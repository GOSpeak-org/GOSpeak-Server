package account

import (
	"GOSpeak/internal/handler/shared"
	"strings"

	"GOSpeak/internal/middleware"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/service/account"

	"github.com/gin-gonic/gin"
)

type AuthHandler struct {
	authService *account.AuthService
	cookie      *shared.AuthCookieConfig
	permSvc     *account.PermissionService
}

func NewAuthHandler(authService *account.AuthService, cookie *shared.AuthCookieConfig, permSvc *account.PermissionService) *AuthHandler {
	if cookie == nil {
		cookie = shared.DefaultAuthCookieConfig()
	}
	return &AuthHandler{authService: authService, cookie: cookie, permSvc: permSvc}
}

// withPermissions 把服务端权限写进认证响应，前端据此判权，不再本地推导。
func (h *AuthHandler) withPermissions(resp *account.AuthResponse) {
	if resp == nil || h.permSvc == nil {
		return
	}
	if perms := h.permSvc.GetRolePermissions(resp.User.Role); len(perms) > 0 {
		resp.User.Permissions = perms
		return
	}
	resp.User.Permissions = model.DefaultRolePermissions[resp.User.Role]
}

// Login
// @Summary      用户登录
// @Description  验证用户并返回 JWT token
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      account.LoginRequest  true  "登录凭据"
// @Success      200      {object}  pkg.Response
// @Router       /auth/login [post]
func (h *AuthHandler) Login(c *gin.Context) {
	var req account.LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		pkg.Fail(c, pkg.INVALID_PARAMS, shared.InvalidBodyMsg)
		return
	}

	resp, err := h.authService.Login(&req)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}

	h.withPermissions(resp)
	h.cookie.Set(c, resp.Token, resp.RefreshToken)
	pkg.Success(c, resp)
}

// Register
// @Summary      用户注册
// @Description  注册新用户账号
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      account.RegisterRequest  true  "注册信息"
// @Success      200      {object}  pkg.Response
// @Router       /auth/register [post]
func (h *AuthHandler) Register(c *gin.Context) {
	var req account.RegisterRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		pkg.Fail(c, pkg.INVALID_PARAMS, shared.InvalidBodyMsg)
		return
	}

	if strings.HasPrefix(strings.ToLower(req.Username), "bot_") {
		pkg.Fail(c, pkg.USERNAME_EXISTS, "username prefix 'bot_' is reserved")
		return
	}

	resp, err := h.authService.Register(&req)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}

	h.withPermissions(resp)
	h.cookie.Set(c, resp.Token, resp.RefreshToken)
	pkg.Success(c, resp)
}

// GetRefreshToken
// @Summary      刷新 JWT token
// @Description  使用刷新 token 获取新的访问 token
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      object{refresh_token=string}  true  "刷新 token"
// @Success      200      {object}  pkg.Response
// @Router       /auth/refresh_token [post]
func (h *AuthHandler) GetRefreshToken(c *gin.Context) {
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if !shared.BindOptionalJSON(c, &req) {
		return
	}

	// 浏览器侧 refresh token 由 HttpOnly Cookie 承载；body 参数仅保留给非浏览器客户端。
	if req.RefreshToken == "" {
		if cookie, err := c.Request.Cookie(h.cookie.RefreshName); err == nil && cookie.Value != "" {
			req.RefreshToken = cookie.Value
		}
	}
	if req.RefreshToken == "" {
		pkg.Fail(c, pkg.TOKEN_NOT_EXIST)
		return
	}

	resp, err := h.authService.RefreshFromToken(req.RefreshToken)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}

	h.cookie.Set(c, resp.AccessToken, resp.RefreshToken)
	pkg.Success(c, resp)
}

// Logout
// @Summary      用户登出
// @Description  使当前会话失效（需要 Bearer token）
// @Tags         认证
// @Produce      json
// @Security     BearerAuth
// @Success      200  {object}  pkg.Response
// @Router       /auth/logout [post]
func (h *AuthHandler) Logout(c *gin.Context) {
	accessClaims := middleware.CurrentUser(c)

	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if !shared.BindOptionalJSON(c, &req) {
		return
	}
	if req.RefreshToken == "" {
		if cookie, err := c.Request.Cookie(h.cookie.RefreshName); err == nil && cookie.Value != "" {
			req.RefreshToken = cookie.Value
		}
	}

	// 无论服务端黑名单是否成功，浏览器侧 Cookie 都立即失效。
	h.cookie.Clear(c)

	if err := h.authService.Logout(accessClaims, req.RefreshToken); err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, nil)
}

// RefreshToken
// @Summary      刷新当前用户 token
// @Description  为已认证用户刷新 JWT token
// @Tags         认证
// @Produce      json
// @Security     BearerAuth
// @Success      200      {object}  pkg.Response
// @Router       /auth/refresh [post]
func (h *AuthHandler) RefreshToken(c *gin.Context) {
	uuidStr := middleware.CurrentUserUUID(c)
	if uuidStr == "" {
		pkg.Fail(c, pkg.TOKEN_NOT_EXIST)
		return
	}

	// 已鉴权路径也从 DB 重载 role/version，避免 JWT 快照续签旧权限
	token, err := h.authService.RefreshAccessForUserUUID(uuidStr)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}

	h.cookie.Set(c, token, "")
	pkg.Success(c, gin.H{"access_token": token})
}

// ChangePassword
// @Summary      修改密码
// @Description  已登录用户修改密码（需验证旧密码），改密后旧 token 失效
// @Tags         认证
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Param        request  body  object{old_password=string,new_password=string}  true  "密码信息"
// @Success      200  {object}  pkg.Response
// @Router       /auth/change_password [post]
func (h *AuthHandler) ChangePassword(c *gin.Context) {
	var req struct {
		OldPassword string `json:"old_password" binding:"required"`
		NewPassword string `json:"new_password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		pkg.Fail(c, pkg.INVALID_PARAMS, shared.InvalidBodyMsg)
		return
	}

	usernameStr := middleware.CurrentUsername(c)
	if usernameStr == "" {
		pkg.Fail(c, pkg.TOKEN_NOT_EXIST)
		return
	}

	if err := h.authService.ChangePassword(usernameStr, req.OldPassword, req.NewPassword); err != nil {
		pkg.HandleError(c, err)
		return
	}

	pkg.Success(c, nil)
}

// FirstChangePassword
// @Summary      首次登录修改密码
// @Description  管理员首次登录时修改默认密码（无需旧密码），可选同时修改用户名，改密后换发新 token
// @Tags         认证
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Param        request  body  object{new_password=string,name=string}  true  "新密码，name可选"
// @Success      200  {object}  pkg.Response
// @Router       /auth/first_change_password [post]
func (h *AuthHandler) FirstChangePassword(c *gin.Context) {
	var req struct {
		NewPassword string  `json:"new_password" binding:"required"`
		Name        *string `json:"name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		pkg.Fail(c, pkg.INVALID_PARAMS, shared.InvalidBodyMsg)
		return
	}

	usernameStr := middleware.CurrentUsername(c)
	if usernameStr == "" {
		pkg.Fail(c, pkg.TOKEN_NOT_EXIST)
		return
	}

	resp, err := h.authService.FirstChangePassword(usernameStr, req.NewPassword, req.Name)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}
	// 改密成功后立即失效门禁缓存，避免缓存窗口内仍被当作默认口令会话。
	middleware.ClearDefaultPasswordCache(resp.User.UUID)

	h.withPermissions(resp)
	h.cookie.Set(c, resp.Token, resp.RefreshToken)
	pkg.Success(c, resp)
}

// ResetPassword
// @Summary      重置密码
// @Description  通过邮箱验证码重置密码；未启用邮箱配置时该能力禁用
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body  object{email=string,code=string,new_password=string}  true  "邮箱验证码和新密码"
// @Success      200  {object}  pkg.Response
// @Router       /auth/reset_password [post]
func (h *AuthHandler) ResetPassword(c *gin.Context) {
	var req struct {
		Email       string `json:"email" binding:"required,email"`
		Code        string `json:"code" binding:"required"`
		NewPassword string `json:"new_password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		pkg.Fail(c, pkg.INVALID_PARAMS, shared.InvalidBodyMsg)
		return
	}

	if err := h.authService.ResetPassword(req.Email, req.Code, req.NewPassword); err != nil {
		pkg.HandleError(c, err)
		return
	}

	pkg.Success(c, nil)
}
