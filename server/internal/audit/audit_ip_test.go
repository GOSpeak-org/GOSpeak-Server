package audit

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func auditIPThroughGin(t *testing.T, remoteAddr, forwardedFor string, trusted []string) string {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	if err := r.SetTrustedProxies(trusted); err != nil {
		t.Fatalf("SetTrustedProxies: %v", err)
	}
	var got string
	r.GET("/", func(c *gin.Context) {
		got = AuditIP(c)
		c.Status(200)
	})
	req := httptest.NewRequest("GET", "http://example.com/", nil)
	req.RemoteAddr = remoteAddr
	if forwardedFor != "" {
		req.Header.Set("X-Forwarded-For", forwardedFor)
	}
	r.ServeHTTP(httptest.NewRecorder(), req)
	return got
}

// 可信代理转发时必须记录真实客户端 IP，而不是代理地址。
func TestAuditIP_UsesForwardedForFromTrustedProxy(t *testing.T) {
	got := auditIPThroughGin(t, "127.0.0.1:1234", "203.0.113.7", []string{"127.0.0.1"})
	if got != "203.0.113.7" {
		t.Fatalf("AuditIP = %q, want 203.0.113.7", got)
	}
}

// 非可信来源伪造 X-Forwarded-For 时必须忽略，记录直连地址。
func TestAuditIP_IgnoresForwardedForFromUntrustedPeer(t *testing.T) {
	got := auditIPThroughGin(t, "198.51.100.9:1234", "203.0.113.7", []string{"127.0.0.1"})
	if got != "198.51.100.9" {
		t.Fatalf("AuditIP = %q, want direct peer 198.51.100.9", got)
	}
}

func TestAuditIP_NilContext(t *testing.T) {
	if got := AuditIP(nil); got != "" {
		t.Fatalf("AuditIP(nil) = %q, want empty", got)
	}
}
