package logger

import (
	"net/url"
	"sort"
	"strings"
)

// RedactedQueryValue 是脱敏后替换敏感 query 值的占位符。
const RedactedQueryValue = "***"

// redactedQueryWhole 用于无法安全解析的 query：宁可整段丢弃，也不把原始串落盘
// （畸形 query 里可能藏着未转义的 token）。
const redactedQueryWhole = "<redacted>"

// maxRedactedQueryLen 限制记录下来的 query 长度，避免超长 query 撑爆日志行。
const maxRedactedQueryLen = 512

// safeQueryParams 是允许原样记录的白名单参数（按键名小写比较）。
// 其余参数一律只保留参数名、把值替换为 RedactedQueryValue：
// LiveKit 客户端以 /livekit/rtc/validate?access_token=<JWT> 连接，
// 直接记录 RawQuery 会让房间 token 明文落盘并被 Promtail/Loki 采集。
var safeQueryParams = map[string]struct{}{
	"domain_uuid": {},
	"kind":        {},
	"keyword":     {},
	"limit":       {},
	"offset":      {},
	"order":       {},
	"page":        {},
	"page_size":   {},
	"room":        {},
	"since":       {},
	"sort":        {},
	"until":       {},
}

// RedactRawQuery 返回可安全写入日志的 query 串：
//   - 白名单参数保留原值（重新做 URL 转义）；
//   - 其余参数（access_token / token / code / password / state ...）的值替换为 RedactedQueryValue；
//   - 无法解析时整段替换为 <redacted>。
//
// 参数顺序按名称排序，保证同一请求每次记录的形态稳定、便于比对。
func RedactRawQuery(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return redactedQueryWhole
	}

	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	for _, k := range keys {
		vs := values[k]
		if len(vs) == 0 {
			vs = []string{""}
		}
		_, safe := safeQueryParams[strings.ToLower(k)]
		for _, v := range vs {
			if b.Len() > 0 {
				b.WriteByte('&')
			}
			b.WriteString(url.QueryEscape(k))
			b.WriteByte('=')
			if safe {
				b.WriteString(url.QueryEscape(v))
			} else {
				b.WriteString(RedactedQueryValue)
			}
		}
	}

	return truncateQuery(b.String())
}

// RedactRequestTarget 返回可安全写入日志的 "path?query"。
func RedactRequestTarget(path, rawQuery string) string {
	redacted := RedactRawQuery(rawQuery)
	if redacted == "" {
		return path
	}
	return path + "?" + redacted
}

func truncateQuery(s string) string {
	if len(s) <= maxRedactedQueryLen {
		return s
	}
	return s[:maxRedactedQueryLen] + "...(truncated)"
}
