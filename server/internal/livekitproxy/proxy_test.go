package livekitproxy

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseTargetNormalizesScheme(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"ws://livekit:7880", "http://livekit:7880", false},
		{"wss://lk.example.com", "https://lk.example.com", false},
		{"http://livekit:7880/", "http://livekit:7880", false},
		{"", "", true},
		{"livekit:7880", "", true},
		{"ftp://livekit:7880", "", true},
	}
	for _, tc := range cases {
		got, err := parseTarget(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("parseTarget(%q) expected error", tc.in)
			}
			continue
		}
		if err != nil {
			t.Fatalf("parseTarget(%q) error: %v", tc.in, err)
		}
		if got.String() != tc.want {
			t.Fatalf("parseTarget(%q) = %q, want %q", tc.in, got.String(), tc.want)
		}
	}
}

// 白名单只放行 /livekit/rtc/*；任何含 ..（含编码形式）或规范化后越界的路径都必须拒绝。
func TestAllowedPath(t *testing.T) {
	cases := map[string]bool{
		"/livekit/rtc/v1":                true,
		"/livekit/rtc/validate":          true,
		"/livekit/rtc/":                  true,
		"/livekit/rtc/v1/":               true,
		"/livekit/rtc//validate":         true,
		"/livekit/":                      false,
		"/livekit":                       false,
		"/livekit/rtc":                   false,
		"/livekit/debug/pprof":           false,
		"/api/v1/signal/token":           false,
		"/livekit/rtc/../twirp/x":        false,
		"/livekit/rtc/../../debug/pprof": false,
		"/livekit/rtc/%2e%2e/twirp/x":    false,
		"/livekit/rtc/..%2ftwirp/x":      false,
		"/livekit/rtc/./../whip/v1":      false,
		"/livekit/rtc/v1/..":             false,
		"/livekit/rtc/../rtc/validate":   false,
		"livekit/rtc/validate":           false,
		"":                               false,
	}
	for path, want := range cases {
		if got := allowedPath(path); got != want {
			t.Fatalf("allowedPath(%q) = %v, want %v", path, got, want)
		}
	}
}

// 表驱动回归：编码的 .. 不能借剥离 /livekit 前缀把请求送到 LiveKit 管理面。
func TestHandlerRejectsTraversalPaths(t *testing.T) {
	called := false
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	defer backend.Close()

	h := NewHandler(func() string { return backend.URL })
	for _, raw := range []string{
		"/livekit/rtc/../twirp/livekit.RoomService/ListRooms",
		"/livekit/rtc/%2e%2e/twirp/livekit.RoomService/ListRooms",
		"/livekit/rtc/%2E%2E/debug/pprof/",
		"/livekit/rtc/..%2ftwirp/livekit.RoomService/ListRooms",
		"/livekit/rtc/v1/../../twirp/x",
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://app.example.com"+raw, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404", raw, w.Code)
		}
	}
	if called {
		t.Fatal("backend must not be reached for traversal paths")
	}
}

func TestHandlerStripsPrefixAndRewritesHost(t *testing.T) {
	var seenPath, seenHost, seenQuery string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath, seenHost, seenQuery = r.URL.Path, r.Host, r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	h := NewHandler(func() string { return backend.URL })
	req := httptest.NewRequest(http.MethodGet, "/livekit/rtc/validate?access_token=abc", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	if seenPath != "/rtc/validate" {
		t.Fatalf("backend path = %q, want /rtc/validate", seenPath)
	}
	if seenQuery != "access_token=abc" {
		t.Fatalf("backend query = %q, want access_token=abc", seenQuery)
	}
	if !strings.HasPrefix(seenHost, "127.0.0.1:") {
		t.Fatalf("backend host = %q, want backend host", seenHost)
	}
}

// 规范化后的路径才是真正转发给后端的路径，避免「校验一份、转发另一份」。
func TestHandlerForwardsNormalizedPath(t *testing.T) {
	var seenPath string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
	}))
	defer backend.Close()

	h := NewHandler(func() string { return backend.URL })
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/livekit/rtc//validate", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if seenPath != "/rtc/validate" {
		t.Fatalf("backend path = %q, want /rtc/validate", seenPath)
	}
}

func TestHandlerUnconfiguredReturns502(t *testing.T) {
	h := NewHandler(func() string { return "" })
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/livekit/rtc/validate", nil))

	if w.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", w.Code)
	}
	if !strings.Contains(w.Body.String(), "livekit not configured") {
		t.Fatalf("body = %s", w.Body.String())
	}
}

// 同源反代只暴露浏览器信令需要的 /rtc/*，
// LiveKit 的管理面（twirp / debug / whip）不能被顺带透传到公网。
func TestHandlerRejectsNonRtcPaths(t *testing.T) {
	called := false
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	defer backend.Close()

	h := NewHandler(func() string { return backend.URL })
	for _, path := range []string{
		"/livekit/",
		"/livekit",
		"/livekit/debug/pprof/",
		"/livekit/twirp/livekit.RoomService/ListRooms",
		"/livekit/whip/v1",
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404", path, w.Code)
		}
	}
	if called {
		t.Fatal("backend must not be reached for non-/rtc paths")
	}
}

// setTrustForTest 注入信任策略并在用例结束后复位，避免测试间互相污染。
func setTrustForTest(t *testing.T, cfg TrustConfig) {
	t.Helper()
	ConfigureTrust(cfg)
	t.Cleanup(func() { ConfigureTrust(TrustConfig{}) })
}

func TestServerURLForRequest(t *testing.T) {
	setTrustForTest(t, TrustConfig{
		TrustedProxies: []string{"10.0.0.0/8", "127.0.0.1"},
		AllowedHosts:   []string{"voice.example.com", "*.example.org"},
	})

	cases := []struct {
		name    string
		host    string
		remote  string
		proto   string
		fwdHost string
		tls     bool
		want    string
	}{
		{"trusted proxy forwarded https", "gospeak:8998", "10.0.0.5:5000", "https", "", false, "wss://gospeak:8998/livekit"},
		{"trusted proxy forwarded http", "10.0.0.5:8998", "127.0.0.1:5000", "http", "", false, "ws://10.0.0.5:8998/livekit"},
		{"forwarded proto list", "voice.example.com", "10.0.0.5:5000", "https, http", "", false, "wss://voice.example.com/livekit"},
		{"allowlisted forwarded host wins", "gospeak:8998", "10.0.0.5:5000", "https", "voice.example.com", false, "wss://voice.example.com/livekit"},
		{"wildcard allowlist", "gospeak:8998", "10.0.0.5:5000", "https", "a.example.org:8443", false, "wss://a.example.org:8443/livekit"},
		{"host outside allowlist ignored", "gospeak:8998", "10.0.0.5:5000", "https", "evil.example.com", false, "wss://gospeak:8998/livekit"},
		{"malformed forwarded host ignored", "gospeak:8998", "10.0.0.5:5000", "https", "evil.example.com/admin", false, "wss://gospeak:8998/livekit"},
		{"untrusted peer cannot inject host", "voice.example.com", "203.0.113.9:5000", "https", "evil.example.com", false, "ws://voice.example.com/livekit"},
		{"untrusted peer cannot inject proto", "voice.example.com", "203.0.113.9:5000", "https", "", false, "ws://voice.example.com/livekit"},
		{"tls fallback", "voice.example.com", "203.0.113.9:5000", "", "", true, "wss://voice.example.com/livekit"},
		{"plain fallback", "localhost:8998", "127.0.0.1:5000", "", "", false, "ws://localhost:8998/livekit"},
		{"no host", "", "127.0.0.1:5000", "https", "", true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://"+tc.host+"/api/v1/signal/token", nil)
			req.Host = tc.host
			req.RemoteAddr = tc.remote
			if tc.proto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.proto)
			}
			if tc.fwdHost != "" {
				req.Header.Set("X-Forwarded-Host", tc.fwdHost)
			}
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			if got := ServerURLForRequest(req); got != tc.want {
				t.Fatalf("ServerURLForRequest() = %q, want %q", got, tc.want)
			}
		})
	}
}

// 未配置白名单时仍然只信任可信代理，但不再对 Host 做额外限制（保持反代场景可用）。
func TestServerURLForRequest_WithoutAllowlist(t *testing.T) {
	setTrustForTest(t, TrustConfig{TrustedProxies: []string{"127.0.0.1"}})

	req := httptest.NewRequest(http.MethodPost, "http://gospeak:8998/api/v1/signal/token", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set("X-Forwarded-Host", "voice.example.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	if got := ServerURLForRequest(req); got != "wss://voice.example.com/livekit" {
		t.Fatalf("got %q", got)
	}

	// 非可信对端即使配置了同样头也必须忽略。
	req.RemoteAddr = "198.51.100.7:5000"
	if got := ServerURLForRequest(req); got != "ws://gospeak:8998/livekit" {
		t.Fatalf("untrusted peer got %q", got)
	}
}

func TestTrustedPeer(t *testing.T) {
	ConfigureTrust(TrustConfig{TrustedProxies: []string{"10.0.0.0/8", "::1"}})
	t.Cleanup(func() { ConfigureTrust(TrustConfig{}) })

	cases := map[string]bool{
		"":               true, // 无网络对端：进程内 / unix socket
		"10.1.2.3:9000":  true,
		"::1":            true,
		"[::1]:9000":     true,
		"203.0.113.9:80": false,
		"not-an-ip":      false,
	}
	for addr, want := range cases {
		req := httptest.NewRequest(http.MethodGet, "/livekit", nil)
		req.RemoteAddr = addr
		if got := trustedPeer(req); got != want {
			t.Fatalf("trustedPeer(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestCachedResolverReusesValueWithinTTL(t *testing.T) {
	calls := 0
	resolve := Cached(func() string {
		calls++
		return "ws://livekit:7880"
	}, time.Minute)

	for i := 0; i < 5; i++ {
		if got := resolve(); got != "ws://livekit:7880" {
			t.Fatalf("resolve() = %q", got)
		}
	}
	if calls != 1 {
		t.Fatalf("resolve called %d times, want 1", calls)
	}
}
