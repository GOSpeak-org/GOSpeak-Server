package infra

import (
	"github.com/gin-gonic/gin"

	"GOSpeak/internal/buildinfo"
	"GOSpeak/internal/middleware"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/service/infra"
)

// SystemUpdateHandler 服务端更新检查。
//
// 与桌面端更新体系独立：桌面端走 MyGo 签名的 desktop-v* 发布链，这里只提供
// 主体服务端（gospeak-server-v* 发布）的版本比对与发布说明查看，不涉及安装。
//
// 可见性：两个端点都对已登录用户开放——「当前连接的是哪个版本、有没有新版本」
// 是用户可见信息。检查端点依赖服务层缓存与上游限流负缓存，路由层另有按 IP
// 的限流；这里不再做 admin 校验，但保留登录态校验作为防御性兜底（路由已挂在
// protected 组，重复校验成本可忽略，可防止误注册到公开路由）。
type SystemUpdateHandler struct {
	svc *infra.SystemUpdateService
}

func NewSystemUpdateHandler(svc *infra.SystemUpdateService) *SystemUpdateHandler {
	return &SystemUpdateHandler{svc: svc}
}

// requireLogin 防御性二次校验：路由已挂 JWTAuth，此处兜底防止误注册到公开路由。
func (h *SystemUpdateHandler) requireLogin(c *gin.Context) bool {
	if middleware.CurrentUser(c) == nil {
		pkg.Fail(c, pkg.TOKEN_NOT_EXIST)
		return false
	}
	return true
}

// CurrentVersion 返回运行中服务端的版本信息（无网络请求）。
// @Summary      查询当前服务端版本
// @Description  返回运行中服务端的版本号与 commit（构建时注入，dev 为源码构建），不发网络请求
// @Tags         系统
// @Produce      json
// @Security     BearerAuth
// @Success      200  {object}  pkg.Response
// @Router       /system/update/current [get]
func (h *SystemUpdateHandler) CurrentVersion(c *gin.Context) {
	if !h.requireLogin(c) {
		return
	}
	pkg.Success(c, gin.H{
		"version": buildinfo.Version,
		"commit":  buildinfo.Commit,
	})
}

// CheckUpdate 检查主体服务端是否有新版本（读 GitHub Releases，带缓存）。
// @Summary      检查服务端新版本
// @Description  拉取 GitHub 主体服务端 gospeak-server-v* 发布并与当前版本比较，结果缓存 5 分钟
// @Tags         系统
// @Produce      json
// @Security     BearerAuth
// @Success      200  {object}  pkg.Response
// @Router       /system/update/check [get]
func (h *SystemUpdateHandler) CheckUpdate(c *gin.Context) {
	if !h.requireLogin(c) {
		return
	}
	info, err := h.svc.Check(c.Request.Context())
	if err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, info)
}
