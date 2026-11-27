package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"

	"github.com/gin-gonic/gin"
)

func runPasswordChangeGate(t *testing.T, role string) (pkg.ErrCode, string) {
	t.Helper()
	const userUUID = "uuid-admin"
	ClearDefaultPasswordCache(userUUID)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		setClaimsContext(c, &pkg.Claims{
			Username: "admin", UserUUID: userUUID, Role: role,
		})
		c.Next()
	})
	router.Use(RequirePasswordChanged())
	router.GET("/admin/panel", func(c *gin.Context) { pkg.Success(c, nil) })

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/panel", nil)
	router.ServeHTTP(w, req)

	var resp pkg.Response
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp.Code, w.Header().Get("X-Gospeak-Password-Change-Required")
}

// TestRequirePasswordChanged_GatesAdmin 确认角色判断走 model.RoleAdmin：
// 管理员（默认口令）被拦，普通用户放行。
func TestRequirePasswordChanged_GatesAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	Configure(Dependencies{DefaultPasswordChecker: func(string) (bool, error) { return true, nil }})
	t.Cleanup(func() {
		// 复位为「不需要改密」，避免污染同包其他测试。
		Configure(Dependencies{DefaultPasswordChecker: func(string) (bool, error) { return false, nil }})
	})

	code, gate := runPasswordChangeGate(t, model.RoleAdmin)
	if code != pkg.FORBIDDEN {
		t.Fatalf("admin with default password: code=%d, want FORBIDDEN", code)
	}
	if gate != "1" {
		t.Fatalf("expected X-Gospeak-Password-Change-Required=1, got %q", gate)
	}

	code, gate = runPasswordChangeGate(t, model.RoleUser)
	if code != pkg.SUCCESS {
		t.Fatalf("regular user must pass the gate, got code=%d", code)
	}
	if gate != "" {
		t.Fatalf("regular user must not get the gate header, got %q", gate)
	}
}
