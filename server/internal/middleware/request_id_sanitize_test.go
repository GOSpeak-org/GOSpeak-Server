package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestSanitizeRequestID 复现 nit：客户端可控的 X-Request-ID 被原样回显，
// 超长或含控制字符会污染响应头与日志。
func TestSanitizeRequestID(t *testing.T) {
	long := strings.Repeat("a", maxRequestIDLen+10)
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"safe charset preserved", "abc-123_x.y:z/1", "abc-123_x.y:z/1"},
		{"control chars stripped", "abc\r\nX-Injected: evil", "abcX-Injected:evil"},
		{"nul and escape stripped", "id\x00\x1bend", "idend"},
		{"non-ascii stripped", "req-\u4e2d\u6587", "req-"},
		{"truncated to limit", long, long[:maxRequestIDLen]},
		{"empty stays empty", "", ""},
		{"all illegal", "\x00\r\n\t ", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeRequestID(tc.in); got != tc.want {
				t.Fatalf("sanitizeRequestID(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestRequestID_DoesNotEchoUnsafeClientHeader 端到端：响应头与上下文都必须是净化后的值。
func TestRequestID_DoesNotEchoUnsafeClientHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var ctxID string
	router := gin.New()
	router.Use(RequestID())
	router.GET("/x", func(c *gin.Context) {
		ctxID = c.GetString("request_id")
		c.String(http.StatusOK, "ok")
	})

	unsafe := "abc\r\nX-Injected: evil" + strings.Repeat("Z", 200)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("X-Request-ID", unsafe)
	router.ServeHTTP(w, req)

	got := w.Header().Get("X-Request-ID")
	if got == "" {
		t.Fatal("expected a request id on the response")
	}
	if strings.ContainsAny(got, "\r\n\x00\x1b") {
		t.Fatalf("response echoed control characters: %q", got)
	}
	if strings.Contains(got, " ") {
		t.Fatalf("response echoed spaces: %q", got)
	}
	if len(got) > maxRequestIDLen {
		t.Fatalf("request id length = %d, want <= %d", len(got), maxRequestIDLen)
	}
	if !strings.HasPrefix(got, "abcX-Injected:evil") {
		t.Fatalf("unexpected sanitized id: %q", got)
	}
	if ctxID != got {
		t.Fatalf("context request_id = %q, want %q", ctxID, got)
	}
	if w.Header().Get("X-Injected") != "" {
		t.Fatal("header injection succeeded")
	}
}

// TestRequestID_GeneratesWhenClientHeaderUnusable 客户端头全为非法字符时必须生成新的 id。
func TestRequestID_GeneratesWhenClientHeaderUnusable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(RequestID())
	router.GET("/x", func(c *gin.Context) { c.String(http.StatusOK, "ok") })

	for _, header := range []string{"", "\x00\r\n", "   "} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		if header != "" {
			req.Header.Set("X-Request-ID", header)
		}
		router.ServeHTTP(w, req)

		got := w.Header().Get("X-Request-ID")
		if got == "" {
			t.Fatalf("header %q: expected generated request id", header)
		}
		if len(got) > maxRequestIDLen {
			t.Fatalf("header %q: generated id too long: %q", header, got)
		}
	}
}
