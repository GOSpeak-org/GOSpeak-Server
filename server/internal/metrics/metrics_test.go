package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestMetricsHandlerExposesSnapshot(t *testing.T) {
	srv := New(func() Snapshot {
		return Snapshot{
			HubRoomCount:        3,
			HubParticipantCount: 7,
			DBConnected:         true,
			EventBusConnected:   true,
		}
	})

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, metric := range []string{
		"gospeak_up 1",
		"gospeak_ws_rooms 3",
		"gospeak_ws_participants 7",
		"gospeak_db_connected 1",
		"gospeak_eventbus_connected 1",
	} {
		if !strings.Contains(body, metric) {
			t.Fatalf("metrics missing %q", metric)
		}
	}
}

func TestMiddlewareRecordsHTTPRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	srv := New(nil)
	r.Use(srv.Middleware())
	r.GET("/ping", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ping", nil))

	labels := prometheus.Labels{"method": http.MethodGet, "path": "/ping", "status": "200"}
	if got := testutil.ToFloat64(srv.requestsTotal.With(labels)); got != 1 {
		t.Fatalf("expected 1 request, got %v", got)
	}
}

func TestRequireToken(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	h := RequireToken(inner, "secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 with token, got %d", rec.Code)
	}
}

// TestMetricsHandlerRefreshDoesNotBlockScrape：TTL 之外触发后台采集，
// 抓取本身不被慢 snapshot（DBPing/disk.Usage）阻塞，且沿用上一份已应用值。
func TestMetricsHandlerRefreshDoesNotBlockScrape(t *testing.T) {
	release := make(chan struct{})
	var calls int32
	srv := New(func() Snapshot {
		if atomic.AddInt32(&calls, 1) > 1 {
			<-release
		}
		return Snapshot{HubRoomCount: 3}
	})

	// 首次抓取同步采集，保证首响应有业务 gauge。
	first := httptest.NewRecorder()
	srv.Handler().ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(first.Body.String(), "gospeak_ws_rooms 3") {
		t.Fatalf("first scrape missing business gauge:\n%s", first.Body.String())
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("snapshot calls after first scrape = %d, want 1", got)
	}

	// TTL 内再抓取不触发新采集。
	second := httptest.NewRecorder()
	srv.Handler().ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("snapshot calls within TTL = %d, want 1", got)
	}

	// 假设 TTL 已过：抓取应立即返回旧值，后台被慢 snapshot 挂住也不影响响应。
	srv.refreshMu.Lock()
	srv.lastSnapshotAt = time.Now().Add(-time.Hour)
	srv.refreshMu.Unlock()

	done := make(chan string, 1)
	go func() {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		done <- rec.Body.String()
	}()
	select {
	case body := <-done:
		if !strings.Contains(body, "gospeak_ws_rooms 3") {
			t.Fatalf("stale scrape missing cached gauge:\n%s", body)
		}
	case <-time.After(time.Second):
		t.Fatal("metrics scrape blocked on slow snapshot")
	}
	close(release)
}
