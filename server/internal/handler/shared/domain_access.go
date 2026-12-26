package shared

import (
	"reflect"

	"GOSpeak/internal/middleware"

	"github.com/gin-gonic/gin"
)

// DomainPermissionChecker 校验用户在指定 Domain 的角色是否具备权限码。
type DomainPermissionChecker interface {
	HasDomainPermission(domainUUID, userUUID, permCode string) bool
}

// GlobalPermissionChecker 校验用户全局角色是否具备权限码。
type GlobalPermissionChecker interface {
	HasPermission(role, permCode string) bool
}

// isNilChecker 判断 checker 是否为 nil 接口或 typed nil 的可 nil 类型。
func isNilChecker(v interface{}) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Ptr, reflect.Slice:
		return rv.IsNil()
	}
	return false
}

// DomainPermissionGranted 判定资源权限，作为 room/message handler 共享的资源权限判定入口：
// Domain 房间只认域角色权限；平台资源（domainUUID 为空）token 显式权限优先，否则全局角色权限。
func DomainPermissionGranted(
	c *gin.Context,
	domainUUID, permCode string,
	domainSvc DomainPermissionChecker,
	permSvc GlobalPermissionChecker,
) bool {
	if domainUUID != "" {
		if isNilChecker(domainSvc) {
			return false
		}
		return domainSvc.HasDomainPermission(domainUUID, CurrentUserUUID(c), permCode)
	}
	if claims := middleware.CurrentUser(c); claims != nil && len(claims.Permissions) > 0 {
		for _, p := range claims.Permissions {
			if p == permCode {
				return true
			}
		}
		return false
	}
	if isNilChecker(permSvc) {
		return false
	}
	return permSvc.HasPermission(RoleFromContext(c), permCode)
}
