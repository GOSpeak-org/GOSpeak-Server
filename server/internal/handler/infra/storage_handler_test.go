package infra

import (
	sharedtest "GOSpeak/internal/handler/shared/testutil"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"GOSpeak/internal/config"
	"GOSpeak/internal/model"
	"GOSpeak/internal/repository"
	"GOSpeak/internal/service/infra"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// newStorageTestHandler 构造一套存储落在 t.TempDir() 的 storage handler，并返回该临时目录。
//
// 必须显式指定 StorageLocalDir：它的缺省值是相对路径 "uploads"，本地 provider 会把它
// 拼在测试进程的工作目录（即包目录）之下，上传文件因此落进仓库
// （曾残留 internal/handler/uploads/user-1/avatar/123.txt）。
func newStorageTestHandler(t *testing.T) (*StorageHandler, string) {
	t.Helper()
	dsn := fmt.Sprintf("file:storage_handler_%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.StorageConfig{}); err != nil {
		t.Fatalf("migrate storage config: %v", err)
	}
	localDir := t.TempDir()
	svc := infra.NewStorageService(repository.NewStorageConfigRepository(db), &config.Config{
		StorageType:       "local",
		StoragePathPrefix: "uploads/",
		StorageLocalDir:   localDir,
	})
	return NewStorageHandler(svc), localDir
}

// newStorageRouter 注册单个上传相关端点，并注入指定用户身份（替代 JWT 中间件）。
func newStorageRouter(route string, endpoint gin.HandlerFunc, userUUID string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", userUUID)
		c.Set("user_uuid", userUUID)
		c.Next()
	})
	r.POST(route, endpoint)
	return r
}

// multipartUploadBody 构造 multipart 上传请求体，返回 body 与 Content-Type。
func multipartUploadBody(t *testing.T, objectKey, fileName, content string) (string, string) {
	t.Helper()
	var buf strings.Builder
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("object_key", objectKey)
	fw, err := w.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := fw.Write([]byte(content)); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	_ = w.Close()
	return buf.String(), w.FormDataContentType()
}

func decodeStorageResponse(t *testing.T, body []byte) map[string]interface{} {
	t.Helper()
	var resp map[string]interface{}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp
}

func TestObjectKeyUserPrefix(t *testing.T) {
	if got := objectKeyUserPrefix("uploads/", "user-1"); got != "uploads/user-1/" {
		t.Fatalf("unexpected prefix: %s", got)
	}
	if got := objectKeyUserPrefix("files", "user-2"); got != "files/user-2/" {
		t.Fatalf("unexpected normalized prefix: %s", got)
	}
}

func TestGenerateObjectKeyIncludesUser(t *testing.T) {
	key := generateObjectKey("uploads/", "avatar", "a.png", "user-1")
	if !strings.HasPrefix(key, "uploads/user-1/avatar/") {
		t.Fatalf("object key must be owned by user, got %s", key)
	}
}

func TestUpload_RejectsForeignObjectKey(t *testing.T) {
	h, localDir := newStorageTestHandler(t)
	r := newStorageRouter("/upload", h.Upload, "user-1")

	body, contentType := multipartUploadBody(t, "uploads/avatar/other-user/123.png", "a.png", "hello")
	req := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	resp := decodeStorageResponse(t, rec.Body.Bytes())
	if code := sharedtest.IntCode(resp["code"]); code != 1013 {
		t.Fatalf("expected 1013 for foreign object key, got %d: %s", code, resp["msg"])
	}
	// 被拒绝的请求不能落盘。
	if entries, err := os.ReadDir(localDir); err == nil && len(entries) != 0 {
		t.Fatalf("rejected upload wrote into storage dir: %v", entries)
	}
}

func TestUpload_AcceptsOwnedObjectKey(t *testing.T) {
	h, localDir := newStorageTestHandler(t)
	r := newStorageRouter("/upload", h.Upload, "user-1")

	body, contentType := multipartUploadBody(t, "user-1/avatar/123.txt", "a.txt", "hello")
	req := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	resp := decodeStorageResponse(t, rec.Body.Bytes())
	if code := sharedtest.IntCode(resp["code"]); code != 0 {
		t.Fatalf("expected success for owned object key, got %d: %s", code, resp["msg"])
	}

	// 上传必须落在隔离的临时目录里，工作区不留文件。
	diskPath := filepath.Join(localDir, "user-1", "avatar", "123.txt")
	content, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("upload must land inside the test temp dir: %v", err)
	}
	if string(content) != "hello" {
		t.Fatalf("stored content = %q, want hello", content)
	}
}

func TestConfirmUpload_Ownership(t *testing.T) {
	h, _ := newStorageTestHandler(t)
	r := newStorageRouter("/confirm", h.ConfirmUpload, "user-b")

	req := httptest.NewRequest(http.MethodPost, "/confirm",
		strings.NewReader("{\"object_key\":\"uploads/user-a/avatar/x.png\"}"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	resp := decodeStorageResponse(t, rec.Body.Bytes())
	if code := sharedtest.IntCode(resp["code"]); code != 1013 {
		t.Fatalf("expected 1013 for foreign object key, got %d: %s", code, resp["msg"])
	}
}

func TestUpload_RejectsHugeBody(t *testing.T) {
	h, localDir := newStorageTestHandler(t)
	r := newStorageRouter("/upload", h.Upload, "user-1")

	objectKey := "user-1/avatar/__huge__.txt"
	var body strings.Builder
	body.Grow(6 * 1024 * 1024)
	w := multipart.NewWriter(&body)
	_ = w.WriteField("object_key", objectKey)
	fw, _ := w.CreateFormFile("file", "huge.txt")
	chunk := make([]byte, 64*1024)
	for i := range chunk {
		chunk[i] = 'x'
	}
	for written := 0; written < 6*1024*1024; written += len(chunk) {
		_, _ = fw.Write(chunk)
	}
	_ = w.Close()

	req := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(body.String()))
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	resp := decodeStorageResponse(t, rec.Body.Bytes())
	if code := sharedtest.IntCode(resp["code"]); code != 8103 {
		t.Fatalf("expected 8103 for oversized upload, got %d: %s", code, resp["msg"])
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for oversized upload, got %d", rec.Code)
	}

	// 超大文件必须在上传前被拒绝，不能落盘。
	diskPath := filepath.Join(localDir, "user-1", "avatar", "__huge__.txt")
	if _, err := os.Stat(diskPath); err == nil {
		t.Fatalf("oversized upload was written to disk: %s", diskPath)
	}
}

func TestPresignUpload_RejectsInvalidCategory(t *testing.T) {
	h, _ := newStorageTestHandler(t)
	r := newStorageRouter("/presign", h.PresignUpload, "user-1")

	body := "{\"file_name\":\"a.png\",\"content_type\":\"image/png\",\"file_size\":1024,\"category\":\"avatar/../evil\"}"
	req := httptest.NewRequest(http.MethodPost, "/presign", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	resp := decodeStorageResponse(t, rec.Body.Bytes())
	if code := sharedtest.IntCode(resp["code"]); code != 2001 {
		t.Fatalf("expected 2001 for invalid category, got %d: %s", code, resp["msg"])
	}
}
