package integration

import (
	haccount "GOSpeak/internal/handler/account"
	hchat "GOSpeak/internal/handler/chat"
	hinfra "GOSpeak/internal/handler/infra"
	"GOSpeak/internal/handler/shared"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"GOSpeak/internal/pkg"
	"GOSpeak/internal/service/infra"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func postJSONBody(t *testing.T, route string, endpoint gin.HandlerFunc, body string) pkg.Response {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST(route, endpoint)

	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, route, reader)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	return shared.DecodeResponse(t, w.Body.Bytes())
}

// ─── A 组：原来 _ = c.ShouldBindJSON 丢弃错误的入口 ───

func TestAnnouncementHandler_AdminList_RejectsMalformedJSON(t *testing.T) {
	// 旧实现会静默把畸形 JSON 当空请求，随后因缺身份返回 "not authenticated"。
	resp := postJSONBody(t, "/announcement/admin/list", (&hchat.AnnouncementHandler{}).AdminList, "{not-json")
	if resp.Code != pkg.INVALID_PARAMS {
		t.Fatalf("expected INVALID_PARAMS, got code=%d msg=%q", resp.Code, resp.Msg)
	}
	if resp.Msg != shared.InvalidBodyMsg {
		t.Fatalf("msg = %q, want %q", resp.Msg, shared.InvalidBodyMsg)
	}
}

func TestAnnouncementHandler_List_RejectsMalformedJSON(t *testing.T) {
	resp := postJSONBody(t, "/announcement/list", (&hchat.AnnouncementHandler{}).List, "{not-json")
	if resp.Code != pkg.INVALID_PARAMS {
		t.Fatalf("expected INVALID_PARAMS, got code=%d msg=%q", resp.Code, resp.Msg)
	}
}

func TestAuthHandler_GetRefreshToken_RejectsMalformedJSON(t *testing.T) {
	h := newTestAuthHere(t)
	resp := postJSONBody(t, "/auth/refresh_token", h.GetRefreshToken, "{not-json")
	if resp.Code != pkg.INVALID_PARAMS {
		t.Fatalf("expected INVALID_PARAMS, got code=%d msg=%q", resp.Code, resp.Msg)
	}
	if resp.Msg != shared.InvalidBodyMsg {
		t.Fatalf("msg = %q, want %q", resp.Msg, shared.InvalidBodyMsg)
	}
}

// TestAuthHandler_GetRefreshToken_AllowsEmptyBody 空 body 语义必须保留：
// 仍然走 Cookie 兜底，没有 refresh token 时返回 TOKEN_NOT_EXIST，而不是 INVALID_PARAMS。
func TestAuthHandler_GetRefreshToken_AllowsEmptyBody(t *testing.T) {
	h := newTestAuthHere(t)
	resp := postJSONBody(t, "/auth/refresh_token", h.GetRefreshToken, "")
	if resp.Code == pkg.INVALID_PARAMS {
		t.Fatalf("empty body must keep the cookie fallback path, got INVALID_PARAMS")
	}
	if resp.Code != pkg.TOKEN_NOT_EXIST {
		t.Fatalf("expected TOKEN_NOT_EXIST without refresh token, got code=%d msg=%q", resp.Code, resp.Msg)
	}
}

func TestPluginHandler_Install_RejectsMalformedJSON(t *testing.T) {
	// plugin 的 7 个入口同属 A 组；注入非 nil service 以越过 requireService 前置校验，
	// 让畸形 JSON 在进入业务前被绑定层拒绝。
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	h := hinfra.NewPluginHandler(infra.NewPluginService(db, nil))
	resp := postJSONBody(t, "/plugin/install", h.Install, "{not-json")
	if resp.Code != pkg.INVALID_PARAMS {
		t.Fatalf("expected INVALID_PARAMS, got code=%d msg=%q", resp.Code, resp.Msg)
	}
	if resp.Msg != shared.InvalidBodyMsg {
		t.Fatalf("msg = %q, want %q", resp.Msg, shared.InvalidBodyMsg)
	}
}

// ─── B 组：绑定错误不再回显原始 err.Error() ───

func TestRoleHandler_Create_HidesBindingErrorDetail(t *testing.T) {
	resp := postJSONBody(t, "/role/create", (&haccount.RoleHandler{}).Create, `{"name":123}`)
	if resp.Code != pkg.INVALID_PARAMS {
		t.Fatalf("expected INVALID_PARAMS, got code=%d msg=%q", resp.Code, resp.Msg)
	}
	if resp.Msg != shared.InvalidBodyMsg {
		t.Fatalf("msg = %q, want %q", resp.Msg, shared.InvalidBodyMsg)
	}
	for _, leak := range []string{"Go struct field", "RoleHandler", "name", "json:"} {
		if strings.Contains(resp.Msg, leak) {
			t.Fatalf("binding error leaked %q: %q", leak, resp.Msg)
		}
	}
}

func TestConversationHandler_List_RejectsMalformedJSON(t *testing.T) {
	// conversation_handler 的绑定错误同样只回固定文案。
	resp := postJSONBody(t, "/conversation/list", (&hchat.ConversationHandler{}).List, "{not-json")
	if resp.Code != pkg.INVALID_PARAMS {
		t.Fatalf("expected INVALID_PARAMS, got code=%d msg=%q", resp.Code, resp.Msg)
	}
	if resp.Msg != shared.InvalidBodyMsg {
		t.Fatalf("msg = %q, want %q", resp.Msg, shared.InvalidBodyMsg)
	}
}

func newTestAuthHere(t *testing.T) *haccount.AuthHandler {
	t.Helper()
	return haccount.NewAuthHandler(nil, shared.DefaultAuthCookieConfig(), nil)
}
