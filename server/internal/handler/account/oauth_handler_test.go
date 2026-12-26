package account

import (
	"GOSpeak/internal/handler/shared"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"GOSpeak/internal/model"
	"GOSpeak/internal/repository"
	"GOSpeak/internal/service/account"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func newTestOAuthHandler(t *testing.T) *OAuthHandler {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.OAuthProvider{}, &model.OAuthAccount{}, &model.User{}); err != nil {
		t.Fatalf("migrate oauth models: %v", err)
	}
	providerRepo := repository.NewOAuthProviderRepository(db)
	svc := account.NewOAuthService(
		providerRepo,
		repository.NewOAuthAccountRepository(db),
		repository.NewUserRepository(db),
		true,
	)
	if err := providerRepo.Create(&model.OAuthProvider{Name: "github", Enabled: true}); err != nil {
		t.Fatalf("seed oauth provider: %v", err)
	}
	return NewOAuthHandler(svc, shared.DefaultAuthCookieConfig())
}

func TestOAuthHandler_Callback_BadState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newTestOAuthHandler(t)

	router := gin.New()
	router.GET("/cb/:provider", h.Callback)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/cb/github?code=x&state=forged", nil)
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("expected redirect, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Location"), "oauth_error") {
		t.Fatalf("expected oauth_error redirect, got %q", rec.Header().Get("Location"))
	}
}

func TestOAuthHandler_CallbackPayloadCarriesExpiresIn(t *testing.T) {
	payload, err := oauthSuccessPayload("login")
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	html := oauthBridgeHTML(payload)
	if !strings.Contains(html, `"ok":true`) {
		t.Errorf("payload should carry ok=true, got: %s", html)
	}
	if !strings.Contains(html, `"expires_in":900`) {
		t.Errorf("payload should carry expires_in=900 (default 15m), got: %s", html)
	}
}

func TestOAuthHandler_Login_IgnoresClientState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newTestOAuthHandler(t)

	router := gin.New()
	router.GET("/login/:provider", h.Login)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/login/github?state=attacker-state", nil)
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
	var stateCookie string
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == oauthStateCookie {
			stateCookie = ck.Value
		}
	}
	if stateCookie == "" {
		t.Fatal("expected oauth state cookie")
	}
	if stateCookie == "attacker-state" {
		t.Fatal("handler must not trust client-provided state")
	}
}

// issueFlowCookie 构造一个已完成 state+PKCE 生成、等待回调的浏览器 cookie。
func issueFlowCookie(t *testing.T, h *OAuthHandler, state, verifier string) *http.Cookie {
	t.Helper()
	value, err := encodeOAuthFlow(oauthFlowState{State: state, Verifier: verifier})
	if err != nil {
		t.Fatalf("encode flow: %v", err)
	}
	return &http.Cookie{Name: oauthStateCookie, Value: value, Path: "/"}
}

func clearedStateCookie(cookies []*http.Cookie) bool {
	for _, ck := range cookies {
		if ck.Name == oauthStateCookie && (ck.MaxAge < 0 || ck.Value == "") {
			return true
		}
	}
	return false
}

// 回归：provider 回传 access_denied 时不带 code，必须先处理 error 分支，
// 不能误报 "code is required"，同时把一次性 state cookie 清掉。
func TestOAuthHandler_Callback_ProviderErrorBranch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newTestOAuthHandler(t)

	router := gin.New()
	router.GET("/cb/:provider", h.Callback)

	cases := []struct {
		name    string
		target  string
		wantMsg string
	}{
		{"access_denied", "/cb/github?error=access_denied&state=s1", "access_denied"},
		{"access_denied with description", "/cb/github?error=access_denied&error_description=user+said+no&state=s1", "access_denied"},
		{"error description cannot inject markup", "/cb/github?error=access_denied&error_description=%3Cscript%3Ealert(1)%3C%2Fscript%3E", "access_denied"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			req.AddCookie(issueFlowCookie(t, h, "s1", "verifier-1"))
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusFound {
				t.Fatalf("status = %d, want 302", rec.Code)
			}
			loc := rec.Header().Get("Location")
			if strings.Contains(loc, "code+is+required") || strings.Contains(loc, "code is required") {
				t.Fatalf("provider error must not be reported as missing code: %q", loc)
			}
			u, err := url.Parse(loc)
			if err != nil {
				t.Fatalf("parse Location: %v", err)
			}
			if got := u.Query().Get("oauth_error"); got != tc.wantMsg {
				t.Fatalf("oauth_error = %q, want %q", got, tc.wantMsg)
			}
			if strings.Contains(loc, "script") {
				t.Fatalf("Location must not echo attacker-controlled text: %q", loc)
			}
			if !clearedStateCookie(rec.Result().Cookies()) {
				t.Fatalf("state cookie must be cleared, got %v", rec.Result().Cookies())
			}
		})
	}
}

// 所有终止分支都必须清理一次性 state cookie。
func TestOAuthHandler_Callback_ClearsStateCookieOnTerminalPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newTestOAuthHandler(t)

	router := gin.New()
	router.GET("/cb/:provider", h.Callback)

	cases := []struct {
		name   string
		target string
		cookie *http.Cookie
	}{
		{"missing code", "/cb/github?state=s1", issueFlowCookie(t, h, "s1", "v1")},
		{"missing state", "/cb/github?code=abc", issueFlowCookie(t, h, "s1", "v1")},
		{"forged state", "/cb/github?code=abc&state=forged", issueFlowCookie(t, h, "s1", "v1")},
		{"no cookie at all", "/cb/github?code=abc&state=s1", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			if tc.cookie != nil {
				req.AddCookie(tc.cookie)
			}
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusFound {
				t.Fatalf("status = %d, want 302", rec.Code)
			}
			if !clearedStateCookie(rec.Result().Cookies()) {
				t.Fatalf("state cookie must be cleared, got %v", rec.Result().Cookies())
			}
		})
	}
}

func TestOAuthCallbackErrorMessage_SanitizesProviderText(t *testing.T) {
	cases := map[string]string{
		"access_denied":             "access_denied",
		" invalid_scope ":           "invalid_scope",
		"<script>alert(1)</script>": "scriptalert1script",
		"":                          "oauth authorization failed",
		"   ":                       "oauth authorization failed",
	}
	for raw, want := range cases {
		if got := oauthCallbackErrorMessage(raw); got != want {
			t.Fatalf("oauthCallbackErrorMessage(%q) = %q, want %q", raw, got, want)
		}
	}
}
