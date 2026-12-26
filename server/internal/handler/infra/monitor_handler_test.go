package infra

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"GOSpeak/internal/health"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"

	"github.com/gin-gonic/gin"
)

// TestHealthStream_CloseStreamsEndsRequest 回归「SSE 长连接把 http.Server.Shutdown 拖满超时」：
// CloseStreams 被调用后（server.RegisterOnShutdown 钩子），SSE handler 必须立刻返回，
// Shutdown 才能在短时间内收敛。
func TestHealthStream_CloseStreamsEndsRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewMonitorHandler(health.NewCollector(nil, "", nil))

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("claims", &pkg.Claims{Role: model.RoleAdmin})
		c.Next()
	})
	r.GET("/monitor/health", h.HealthStream)

	srv := &http.Server{Handler: r}
	srv.RegisterOnShutdown(h.CloseStreams)

	ts := httptest.NewServer(srv.Handler)
	defer ts.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/monitor/health", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read initial event: %v", err)
	}
	if !strings.HasPrefix(line, "data: ") {
		t.Fatalf("first SSE line = %q, want data: prefix", line)
	}

	// 模拟优雅关闭：Shutdown 会触发 RegisterOnShutdown -> CloseStreams。
	shutdownDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		shutdownDone <- srv.Shutdown(ctx)
	}()

	// 流必须结束（读返回 EOF 或连接关闭），而不是一直挂着。
	bodyDone := make(chan error, 1)
	go func() {
		for {
			if _, err := reader.ReadString('\n'); err != nil {
				bodyDone <- err
				return
			}
		}
	}()
	select {
	case err := <-bodyDone:
		if err != io.EOF && err != io.ErrUnexpectedEOF && !strings.Contains(err.Error(), "closed") {
			t.Fatalf("stream ended with unexpected error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SSE stream did not end after CloseStreams")
	}
	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatalf("Shutdown did not complete promptly: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown blocked on SSE handler")
	}
}
