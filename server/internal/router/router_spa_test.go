package router

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"GOSpeak/internal/config"

	"github.com/gin-gonic/gin"
)

func TestServeSPA_ImmutableAssetCacheControl(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "app.abc123.js"), []byte("console.log(1)"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := testHandlers()
	h.Config = &config.Config{StaticDir: dir}
	router := SetupRoutes(gin.New(), h)

	cases := []struct {
		path      string
		wantCache string
	}{
		{"/assets/app.abc123.js", "public, max-age=31536000, immutable"},
		{"/", "no-store"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", tc.path, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != tc.wantCache {
			t.Fatalf("%s: Cache-Control = %q, want %q", tc.path, got, tc.wantCache)
		}
	}
}
