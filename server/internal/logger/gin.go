package logger

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
)

// SetupGin 将 gin 默认 writer 接到 logger，并建议用 gin.New()+中间件替代 gin.Default()。
func SetupGin() {
	gin.DefaultWriter = LevelWriter{Level: logrus.InfoLevel}
	gin.DefaultErrorWriter = LevelWriter{Level: logrus.ErrorLevel}
	gin.DisableConsoleColor()
}

// GinLogger 请求访问日志中间件。
func GinLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		path := c.Request.URL.Path
		rawQuery := c.Request.URL.RawQuery

		c.Next()

		status := c.Writer.Status()
		// 探针/静态资源成功的访问不落盘，避免 30s 心跳、15s Prometheus 抓取
		// 与每个前端 chunk 的日志 I/O 污染热路径；4xx/5xx 仍保留。
		if shouldSkipAccessLog(path) && status < http.StatusBadRequest {
			return
		}
		latency := time.Since(start)
		clientIP := c.ClientIP()
		method := c.Request.Method
		size := c.Writer.Size()
		if size < 0 {
			size = 0
		}
		// 敏感 query（LiveKit 的 access_token 房间 JWT、OAuth code、password 等）
		// 绝不能明文落盘：记录前统一脱敏，只放行白名单参数（见 RedactRawQuery）。
		path = RedactRequestTarget(path, rawQuery)

		entry := WithFields(Fields{
			"component":  "HTTP",
			"status":     status,
			"method":     method,
			"path":       path,
			"ip":         clientIP,
			"latency":    latency.String(),
			"latency_ms": latency.Milliseconds(),
			"size":       size,
		})
		if reqID := c.GetString("request_id"); reqID != "" {
			entry = entry.WithField("request_id", reqID)
		}
		if uid := c.GetString("user_uuid"); uid != "" {
			entry = entry.WithField("user_uuid", uid)
		}

		msg := "request"
		switch {
		case status >= 500:
			entry.Error(msg)
		case status >= 400:
			entry.Warn(msg)
		default:
			entry.Info(msg)
		}
	}
}

// shouldSkipAccessLog 报告路径是否属于高频、低价值的成功请求。
func shouldSkipAccessLog(path string) bool {
	switch path {
	case "/ping", "/readyz", "/metrics":
		return true
	}
	for _, prefix := range []string{"/assets/", "/chunks/", "/entries/"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// GinRecovery panic 恢复中间件，打印堆栈并返回 500。
func GinRecovery() gin.HandlerFunc {
	return gin.CustomRecoveryWithWriter(LevelWriter{Level: logrus.ErrorLevel}, func(c *gin.Context, recovered interface{}) {
		WithFields(Fields{
			"component": "HTTP",
			"method":    c.Request.Method,
			"path":      c.Request.URL.Path,
			"panic":     recovered,
		}).Error("panic recovered")
		c.AbortWithStatus(500)
	})
}
