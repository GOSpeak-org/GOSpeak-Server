package account

import (
	"GOSpeak/internal/config"
	hinfra "GOSpeak/internal/handler/infra"
	"GOSpeak/internal/handler/shared"
	sharedtest "GOSpeak/internal/handler/shared/testutil"
	sinfra "GOSpeak/internal/service/infra"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/repository"
	"GOSpeak/internal/service/account"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func newUserHandlerForBindTest(t *testing.T) *UserHandler {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatalf("migrate user: %v", err)
	}
	return NewUserHandler(account.NewUserService(repository.NewUserRepository(db)), nil, nil)
}

// TestUserHandler_List_RejectsMalformedJSON 复现 nit：
// 旧实现 _ = c.ShouldBindJSON(&req) 把畸形 JSON 静默当成空请求（分页参数被重置）。
func TestUserHandler_List_RejectsMalformedJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/user/list", newUserHandlerForBindTest(t).List)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/user/list", strings.NewReader("{not-json"))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	resp := sharedtest.DecodeResponse(t, w.Body.Bytes())
	if resp.Code != pkg.INVALID_PARAMS {
		t.Fatalf("expected INVALID_PARAMS, got code=%d msg=%q", resp.Code, resp.Msg)
	}
	if resp.Msg != shared.InvalidBodyMsg {
		t.Fatalf("msg = %q, want fixed %q", resp.Msg, shared.InvalidBodyMsg)
	}
	if strings.Contains(resp.Msg, "json") || strings.Contains(resp.Msg, "Page") {
		t.Fatalf("response leaks binding internals: %q", resp.Msg)
	}
}

// TestUserHandler_List_AllowsEmptyBody 空 body 仍必须走默认分页（不能因为修复退化成 400）。
func TestUserHandler_List_AllowsEmptyBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/user/list", newUserHandlerForBindTest(t).List)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/user/list", nil)
	r.ServeHTTP(w, req)

	resp := sharedtest.DecodeResponse(t, w.Body.Bytes())
	if resp.Code != pkg.SUCCESS {
		t.Fatalf("empty body must keep default paging, got code=%d msg=%q", resp.Code, resp.Msg)
	}
}

// TestStorageHandler_PresignUpload_HidesBindingErrorDetail 复现 nit：
// 绑定错误原文（含 Go 结构体/字段/tag 名）不得回传。
func TestStorageHandler_PresignUpload_HidesBindingErrorDetail(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h, _ := newStorageHere(t)
	r := newRouterHere("/storage/presign", h.PresignUpload, "user-1")

	w := httptest.NewRecorder()
	// category 期望 string，这里给 number，触发 "cannot unmarshal number into Go struct field ..."。
	req := httptest.NewRequest(http.MethodPost, "/storage/presign", strings.NewReader(`{"category":123,"file_name":"a.txt","file_size":10,"content_type":"text/plain"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	resp := sharedtest.DecodeResponse(t, w.Body.Bytes())
	if resp.Code != pkg.INVALID_PARAMS {
		t.Fatalf("expected INVALID_PARAMS, got code=%d msg=%q", resp.Code, resp.Msg)
	}
	if resp.Msg != shared.InvalidBodyMsg {
		t.Fatalf("msg = %q, want fixed %q", resp.Msg, shared.InvalidBodyMsg)
	}
	for _, leak := range []string{"presignUploadRequest", "Go struct field", "json:", "category"} {
		if strings.Contains(resp.Msg, leak) {
			t.Fatalf("binding error leaked %q: %q", leak, resp.Msg)
		}
	}
}

// TestStorageHandler_ConfirmUpload_HidesRequiredTagDetail 必填校验失败同样只回固定文案。
func TestStorageHandler_ConfirmUpload_HidesRequiredTagDetail(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h, _ := newStorageHere(t)
	r := newRouterHere("/storage/confirm", h.ConfirmUpload, "user-1")

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/storage/confirm", strings.NewReader(`{"object_key":""}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	resp := sharedtest.DecodeResponse(t, w.Body.Bytes())
	if resp.Code != pkg.INVALID_PARAMS {
		t.Fatalf("expected INVALID_PARAMS, got code=%d msg=%q", resp.Code, resp.Msg)
	}
	if resp.Msg != shared.InvalidBodyMsg {
		t.Fatalf("msg = %q, want fixed %q", resp.Msg, shared.InvalidBodyMsg)
	}
	for _, leak := range []string{"ObjectKey", "object_key", "required"} {
		if strings.Contains(resp.Msg, leak) {
			t.Fatalf("required-tag error leaked %q: %q", leak, resp.Msg)
		}
	}
}

func newStorageHere(t *testing.T) (*hinfra.StorageHandler, string) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.StorageConfig{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc := sinfra.NewStorageService(repository.NewStorageConfigRepository(db), &config.Config{StorageType: "local", StorageLocalDir: t.TempDir()})
	return hinfra.NewStorageHandler(svc), ""
}

func newRouterHere(route string, endpoint gin.HandlerFunc, userUUID string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST(route, endpoint)
	return r
}
