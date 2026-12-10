// Package shared 提供 handler 子包共用的上下文与绑定辅助。
package shared

import (
	"GOSpeak/internal/middleware"

	"github.com/gin-gonic/gin"
)

func CurrentUserUUID(c *gin.Context) string {
	if uuid := middleware.CurrentUserUUID(c); uuid != "" {
		return uuid
	}
	return middleware.CurrentUsername(c)
}

func DomainUUIDFromContext(c *gin.Context) string {
	if v, ok := c.Get("domain_uuid"); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func RoleFromContext(c *gin.Context) string {
	return middleware.CurrentRole(c)
}
