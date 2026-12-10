package integration

import (
	haccount "GOSpeak/internal/handler/account"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"GOSpeak/internal/audit"
	"GOSpeak/internal/model"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestAuditPageBounds(t *testing.T) {
	cases := []struct {
		name       string
		page       int
		pageSize   int
		wantPage   int
		wantSize   int
		wantOffset int64
	}{
		{"zero values", 0, 0, 1, audit.AuditDefaultLimit, 0},
		{"second page", 2, 50, 2, 50, 50},
		{"negative page", -5, 500, 1, audit.AuditDefaultLimit, 0},
		{"page size over max", 3, audit.AuditMaxLimit + 1, 3, audit.AuditDefaultLimit, int64(2 * audit.AuditDefaultLimit)},
		{"huge page clamps", 1_000_000_000, 200, haccount.AuditMaxPage, 200, int64(haccount.AuditMaxPage-1) * 200},
		{"int32 overflow page", 2147483647, 200, haccount.AuditMaxPage, 200, int64(haccount.AuditMaxPage-1) * 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page, pageSize, offset := haccount.AuditPageBounds(tc.page, tc.pageSize)
			if page != tc.wantPage || pageSize != tc.wantSize || offset != tc.wantOffset {
				t.Fatalf("haccount.AuditPageBounds(%d, %d) = (%d, %d, %d), want (%d, %d, %d)",
					tc.page, tc.pageSize, page, pageSize, offset, tc.wantPage, tc.wantSize, tc.wantOffset)
			}
			if offset < 0 {
				t.Fatalf("offset must never be negative, got %d", offset)
			}
		})
	}
}

// newAuditHandlerRouter 构造审计查询路由。
// 数据库是共享缓存的内存库（mode=memory），测试全程不落盘：既不生成 db/*.db，
// 也不像本地存储测试那样把文件写进包目录。
func newAuditHandlerRouter(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dsn := fmt.Sprintf("file:audit_handler_%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.AuditLog{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc := audit.NewService(db)
	t.Cleanup(svc.Stop)
	h := haccount.NewAuditHandler(svc)
	router := gin.New()
	router.POST("/api/v1/audit/list", h.List)
	return router
}

// 回归：超大 page 曾被 (page-1)*page_size 溢出成负 OFFSET，
// 现在必须先收敛页码，再返回合法分页信息。
func TestAuditList_HugePageClamped(t *testing.T) {
	router := newAuditHandlerRouter(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/list",
		strings.NewReader(`{"page":2147483647,"page_size":200}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Code int `json:"code"`
		Data struct {
			Page     int              `json:"page"`
			PageSize int              `json:"page_size"`
			Total    int64            `json:"total"`
			List     []model.AuditLog `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Code != 0 {
		t.Fatalf("code = %d, want 0; body=%s", resp.Code, rec.Body.String())
	}
	if resp.Data.Page != haccount.AuditMaxPage {
		t.Fatalf("page = %d, want %d", resp.Data.Page, haccount.AuditMaxPage)
	}
	if resp.Data.PageSize != 200 {
		t.Fatalf("page_size = %d, want 200", resp.Data.PageSize)
	}
	if len(resp.Data.List) != 0 {
		t.Fatalf("list = %d rows, want 0", len(resp.Data.List))
	}
}
