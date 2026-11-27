package logger

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
)

func TestRedactRawQueryMasksSensitiveKeys(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		deny []string
		want []string
	}{
		{
			name: "livekit validate access_token",
			raw:  "access_token=eyJhbGciOiJIUzI1NiJ9.payload.signature",
			deny: []string{"eyJhbGciOiJIUzI1NiJ9"},
			want: []string{"access_token=***"},
		},
		{
			name: "token and code and password",
			raw:  "token=abc123&code=oauth-code&password=hunter2&state=csrf-nonce",
			deny: []string{"abc123", "oauth-code", "hunter2", "csrf-nonce"},
			want: []string{"token=***", "code=***", "password=***", "state=***"},
		},
		{
			name: "case insensitive key match",
			raw:  "Access_Token=secret-jwt&REFRESH_TOKEN=refresh-jwt",
			deny: []string{"secret-jwt", "refresh-jwt"},
			want: []string{"Access_Token=***", "REFRESH_TOKEN=***"},
		},
		{
			name: "repeated sensitive params all masked",
			raw:  "access_token=first&access_token=second",
			deny: []string{"first", "second"},
			want: []string{"access_token=***&access_token=***"},
		},
		{
			name: "percent encoded key still masked",
			raw:  "access%5Ftoken=jwt-value",
			deny: []string{"jwt-value"},
			want: []string{"access_token=***"},
		},
		{
			name: "malformed query is fully dropped",
			raw:  "access_token=%zz-not-a-token",
			deny: []string{"%zz-not-a-token"},
			want: []string{redactedQueryWhole},
		},
		{
			name: "empty value masked",
			raw:  "token=",
			want: []string{"token=***"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactRawQuery(tc.raw)
			for _, secret := range tc.deny {
				if strings.Contains(got, secret) {
					t.Fatalf("RedactRawQuery(%q) = %q leaked %q", tc.raw, got, secret)
				}
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Fatalf("RedactRawQuery(%q) = %q, want substring %q", tc.raw, got, want)
				}
			}
		})
	}
}

func TestRedactRawQueryKeepsWhitelistedParams(t *testing.T) {
	got := RedactRawQuery("room=lobby&domain_uuid=3f2a&page=2&access_token=leak")
	want := "access_token=***&domain_uuid=3f2a&page=2&room=lobby"
	if got != want {
		t.Fatalf("RedactRawQuery = %q, want %q", got, want)
	}
}

func TestRedactRawQueryEmptyAndTruncation(t *testing.T) {
	if got := RedactRawQuery("   "); got != "" {
		t.Fatalf("empty query = %q, want \"\"", got)
	}
	long := "keyword=" + strings.Repeat("a", maxRedactedQueryLen+50)
	got := RedactRawQuery(long)
	if len(got) <= maxRedactedQueryLen {
		t.Fatalf("long query not truncated: len=%d", len(got))
	}
	if !strings.HasSuffix(got, "...(truncated)") {
		t.Fatalf("long query = %q, want truncation suffix", got)
	}
}

func TestRedactRequestTarget(t *testing.T) {
	got := RedactRequestTarget("/api/v1/rooms", "access_token=secret")
	if got != "/api/v1/rooms?access_token=***" {
		t.Fatalf("RedactRequestTarget = %q", got)
	}
	if got := RedactRequestTarget("/ping", ""); got != "/ping" {
		t.Fatalf("RedactRequestTarget(no query) = %q", got)
	}
}

// GinLogger 必须把 LiveKit 的 access_token（房间 JWT）挡在日志之外。
func TestGinLoggerRedactsLiveKitAccessToken(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var buf bytes.Buffer
	if err := Init(Options{Level: "info", Format: "json", Output: "stdout", Production: true}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Close() })
	L().SetOutput(&buf)
	L().SetFormatter(&logrus.JSONFormatter{})

	const jwt = "eyJhbGciOiJIUzI1NiJ9.livekit.jwt-signature"
	r := gin.New()
	r.Use(GinLogger())
	r.GET("/livekit/rtc/validate", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/livekit/rtc/validate?access_token="+jwt+"&room=lobby&code=oauth-code", nil)
	r.ServeHTTP(httptest.NewRecorder(), req)

	logged := buf.String()
	if logged == "" {
		t.Fatal("expected an access log line")
	}
	if strings.Contains(logged, jwt) {
		t.Fatalf("access log leaked livekit JWT: %s", logged)
	}
	if strings.Contains(logged, "oauth-code") {
		t.Fatalf("access log leaked oauth code: %s", logged)
	}
	if !strings.Contains(logged, "access_token=***") {
		t.Fatalf("access log missing redaction marker: %s", logged)
	}
	if !strings.Contains(logged, "room=lobby") {
		t.Fatalf("access log dropped whitelisted room param: %s", logged)
	}
}

// 文件输出场景下的端到端校验：脱敏后的访问日志落盘，且文件权限是 0600。
func TestGinLoggerWritesRedactedAccessLogToFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permissions are not enforced on windows")
	}
	gin.SetMode(gin.TestMode)

	path := filepath.Join(t.TempDir(), "logs", "app.log")
	if err := Init(Options{Level: "info", Format: "json", Output: "file", FilePath: path, Production: true}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Close() })

	const jwt = "eyJhbGciOiJIUzI1NiJ9.file.livekit"
	r := gin.New()
	r.Use(GinLogger())
	r.GET("/livekit/rtc/validate", func(c *gin.Context) { c.Status(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/livekit/rtc/validate?access_token="+jwt+"&room=lobby", nil)
	r.ServeHTTP(httptest.NewRecorder(), req)
	if err := Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat log file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("log file mode = %#o, want 0600", got)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if strings.Contains(string(body), jwt) {
		t.Fatalf("log file leaked livekit JWT: %s", body)
	}
	if !strings.Contains(string(body), "access_token=***") {
		t.Fatalf("log file missing redaction marker: %s", body)
	}
}
