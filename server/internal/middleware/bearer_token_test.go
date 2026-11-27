package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"GOSpeak/internal/pkg"

	"github.com/gin-gonic/gin"
)

// TestBearerToken_AcceptsAnySchemeCase 复现 nit：
// 旧实现 strings.TrimPrefix(header, "Bearer ") 只认大小写与空格完全一致的写法，
// 客户端发 "bearer xxx" 会被当成裸 token 判 TOKEN_WRONG。
func TestBearerToken_AcceptsAnySchemeCase(t *testing.T) {
	token, err := pkg.GenerateToken("alice", "Alice", "uuid-alice", "user", 1)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}

	cases := []struct {
		name   string
		header string
		want   string
	}{
		{"canonical", "Bearer " + token, token},
		{"lowercase scheme", "bearer " + token, token},
		{"uppercase scheme", "BEARER " + token, token},
		{"mixed case scheme", "BeArEr " + token, token},
		{"extra whitespace", "bearer    " + token, token},
		{"tab separated", "bearer	" + token, token},
		{"bare token", token, token},
		{"scheme only", "Bearer", ""},
		{"empty header", "", ""},
		{"other scheme", "Basic abc", "Basic abc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := bearerToken(tc.header); got != tc.want {
				t.Fatalf("bearerToken(%q) = %q, want %q", tc.header, got, tc.want)
			}
		})
	}
}

// TestJWTAuth_AcceptsBearerWithAnyCase 端到端验证：大小写不同的 Bearer scheme 都能通过鉴权。
func TestJWTAuth_AcceptsBearerWithAnyCase(t *testing.T) {
	gin.SetMode(gin.TestMode)
	token, err := pkg.GenerateToken("alice", "Alice", "uuid-alice", "user", 1)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}

	for _, header := range []string{"Bearer " + token, "bearer " + token, "BEARER " + token, "BeArEr " + token} {
		router := gin.New()
		router.Use(JWTAuth())
		router.GET("/me", func(c *gin.Context) { pkg.Success(c, CurrentUserUUID(c)) })

		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/me", nil)
		req.Header.Set("Authorization", header)
		router.ServeHTTP(w, req)

		var resp pkg.Response
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("header %q: decode response: %v", header, err)
		}
		if resp.Code != pkg.SUCCESS {
			t.Fatalf("header %q: expected SUCCESS, got code=%d msg=%q", header, resp.Code, resp.Msg)
		}
	}
}

// TestJWTAuth_RejectsNonBearerScheme 保证放宽 scheme 解析后仍拒绝其他认证方案。
func TestJWTAuth_RejectsNonBearerScheme(t *testing.T) {
	gin.SetMode(gin.TestMode)
	token, err := pkg.GenerateToken("alice", "Alice", "uuid-alice", "user", 1)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}

	router := gin.New()
	router.Use(JWTAuth())
	router.GET("/me", func(c *gin.Context) { pkg.Success(c, CurrentUserUUID(c)) })

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Basic "+token)
	router.ServeHTTP(w, req)

	var resp pkg.Response
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Code != pkg.TOKEN_WRONG {
		t.Fatalf("expected TOKEN_WRONG, got code=%d", resp.Code)
	}
}
