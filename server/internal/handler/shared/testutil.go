// Package shared 的测试辅助：放在生产包中以便跨子包的测试复用。
// 仅包含无外部状态的纯函数，不引入任何业务依赖。
package shared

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
