package middleware

import (
	"crypto/rand"
	"encoding/hex"

	"github.com/gin-gonic/gin"
)

// maxRequestIDLen 限制透传的 X-Request-ID 长度：避免客户端塞超长值污染日志与响应头。
const maxRequestIDLen = 64

// RequestID 为每个 HTTP 请求生成/透传 request_id，供日志与排障链路关联。
// 透传前会做字符集校验与长度截断：客户端可控的头不能原样回显到响应头和日志，
// 否则 CR/LF、控制字符或超长值会污染日志行、响应头乃至下游系统。
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := sanitizeRequestID(c.GetHeader("X-Request-ID"))
		if id == "" {
			id = newRequestID()
		}
		c.Set("request_id", id)
		c.Header("X-Request-ID", id)
		c.Next()
	}
}

// sanitizeRequestID 只保留 request-id 常用安全字符（字母数字与 - _ . : /），
// 丢弃其余字符（含控制字符、空格、引号、CR/LF），最后截断到 maxRequestIDLen。
// 全部非法时返回空串，由调用方生成新的 request_id。
func sanitizeRequestID(id string) string {
	if id == "" {
		return ""
	}
	cleaned := make([]byte, 0, len(id))
	for i := 0; i < len(id); i++ {
		ch := id[i]
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9':
			cleaned = append(cleaned, ch)
		case ch == '-', ch == '_', ch == '.', ch == ':', ch == '/':
			cleaned = append(cleaned, ch)
		default:
			// 丢弃非法字符（非 ASCII 字节、控制字符、空白等）。
		}
	}
	if len(cleaned) > maxRequestIDLen {
		cleaned = cleaned[:maxRequestIDLen]
	}
	return string(cleaned)
}

func newRequestID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败极低；退化为时间戳方案避免请求中断。
		return "req-unknown"
	}
	return hex.EncodeToString(b)
}
