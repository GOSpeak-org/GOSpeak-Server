package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"GOSpeak/internal/config"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func testHandlers() *Handlers {
	return &Handlers{}
}

// newTestRouter 返回带内存 SQLite 的路由实例，供无需真实 DB 的路由测试使用。
func newTestRouter(t *testing.T) http.Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil && sqlDB != nil {
			_ = sqlDB.Close()
		}
	})

	handlers := testHandlers()
	handlers.ReadyCheck = func() error {
		if _, err := db.DB(); err != nil {
			return err
		}
		return nil
	}

	return SetupRoutes(gin.New(), handlers)
}

// TestRouter_SwaggerOnlyRegisteredOutsideProduction 锁定「生产不暴露 Swagger」：
// 生产环境 /swagger/* 必须落到 SPA 回退的 404，非生产仍可访问文档页。
func TestRouter_SwaggerOnlyRegisteredOutsideProduction(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name       string
		appEnv     string
		wantStatus int
	}{
		{"production", "prod", http.StatusNotFound},
		{"production_alias", "production", http.StatusNotFound},
		{"production_mixed_case", " PROD ", http.StatusNotFound},
		{"development", "dev", http.StatusOK},
		{"empty_env", "", http.StatusOK},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handlers := testHandlers()
			handlers.Config = &config.Config{AppEnv: tc.appEnv}
			router := SetupRoutes(gin.New(), handlers)

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/swagger/index.html", nil)
			router.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("AppEnv=%q: got %d, want %d", tc.appEnv, rec.Code, tc.wantStatus)
			}
		})
	}
}

func TestRouter_Readyz(t *testing.T) {
	router := newTestRouter(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/readyz", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}
