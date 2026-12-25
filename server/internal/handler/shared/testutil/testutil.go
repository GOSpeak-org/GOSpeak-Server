// Package testutil 提供 handler 子包测试共用的断言辅助，不参与生产构建。
package testutil

import (
	"encoding/json"
	"testing"

	"GOSpeak/internal/pkg"
)

// IntCode 把 JSON 解码后的 code 字段（float64）转成 int。
func IntCode(v interface{}) int {
	f, ok := v.(float64)
	if ok {
		return int(f)
	}
	return 0
}

// DecodeResponse 把响应体解成 pkg.Response。
func DecodeResponse(t *testing.T, body []byte) pkg.Response {
	t.Helper()
	var resp pkg.Response
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode response: %v (body=%s)", err, string(body))
	}
	return resp
}
