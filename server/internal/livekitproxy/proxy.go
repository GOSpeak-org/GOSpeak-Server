package livekitproxy

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// PathPrefix 是应用内同源反代的挂载前缀。
// 浏览器拿到的 LiveKit 地址形如 wss://<域名>/livekit，livekit-client 会在其后
// 拼接 /rtc/v1，因此转发时需要剥掉该前缀。
const PathPrefix = "/livekit"

// Resolver 返回后端访问 LiveKit 的地址（LIVEKIT_HOST，如 ws://livekit:7880）。
// 返回空字符串表示未配置。
type Resolver func() string

type targetKey struct{}

// NewHandler 构造同源反代。目标地址按请求实时解析，便于运行期切换 SFU 配置。
func NewHandler(resolve Resolver) http.Handler {
	h := &handler{resolve: resolve}
	h.proxy = &httputil.ReverseProxy{
		Director: h.direct,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeBadGateway(w, err)
		},
		FlushInterval: -1,
	}
	return h
}

type handler struct {
	resolve Resolver
	proxy   *httputil.ReverseProxy
}

// allowedPrefixes 限制可转发的路径：只放行浏览器信令用到的 /rtc/*，
// 其余（admin twirp、/debug/pprof、/whip 等）一律 404，
// 避免把 LiveKit 的管理面顺带暴露到公网。
var allowedPrefixes = []string{PathPrefix + "/rtc/"}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cleanPath, ok := normalizeProxyPath(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	// 编码形式（RawPath）必须与解码形式同样通过校验，避免出现第二套路径解释。
	if r.URL.RawPath != "" {
		if _, ok := normalizeProxyPath(r.URL.RawPath); !ok {
			http.NotFound(w, r)
			return
		}
	}
	target, err := parseTarget(h.resolve())
	if err != nil {
		writeBadGateway(w, err)
		return
	}

	// 用规范化后的路径副本转发：direct 只见到这份已经过白名单与 .. 校验的路径，
	// 不会出现「校验用原始路径、转发用另一份路径」的分叉。
	out := r.Clone(r.Context())
	out.URL.Path = cleanPath
	out.URL.RawPath = ""
	out = out.WithContext(context.WithValue(out.Context(), targetKey{}, target))
	h.proxy.ServeHTTP(w, out)
}

// direct 把请求改写到解析出的 LiveKit 地址，并剥掉 /livekit 前缀。
// WebSocket 升级由 httputil.ReverseProxy 自行处理。
func (h *handler) direct(req *http.Request) {
	target, ok := req.Context().Value(targetKey{}).(*url.URL)
	if !ok || target == nil {
		return
	}
	req.URL.Scheme = target.Scheme
	req.URL.Host = target.Host
	req.Host = target.Host

	upstreamPath := strings.TrimPrefix(req.URL.Path, PathPrefix)
	if !strings.HasPrefix(upstreamPath, "/") {
		upstreamPath = "/" + upstreamPath
	}
	if base := strings.TrimSuffix(target.Path, "/"); base != "" {
		upstreamPath = base + upstreamPath
	}
	req.URL.Path = upstreamPath
}

func allowedPath(raw string) bool {
	_, ok := normalizeProxyPath(raw)
	return ok
}

// normalizeProxyPath 规范化请求路径并重新做白名单校验。
//
// 只对原始路径做前缀匹配是不够的：direct 会剥掉 /livekit 前缀再交给后端，
// 而 "/livekit/rtc/../../twirp/..." 在 path.Clean 后落在 LiveKit 管理面上。
// 因此这里先拒绝任何含 ".." 段的请求（net/http 已把 %2e%2e 解码进 URL.Path），
// 再 path.Clean，最后对规范化结果重新匹配白名单。
func normalizeProxyPath(raw string) (string, bool) {
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.ContainsRune(raw, 0) {
		return "", false
	}
	// 同时检查原始形态与百分号解码后的形态：%2e%2e / %2f 在「只解码一次」的
	// 链路上都能变回 .. 分隔符，任一形态出现越界段即拒绝。
	if hasDotDotSegment(raw) {
		return "", false
	}
	if decoded, err := url.PathUnescape(raw); err == nil && decoded != raw && hasDotDotSegment(decoded) {
		return "", false
	}
	clean := path.Clean(raw)
	if !strings.HasPrefix(clean, "/") {
		return "", false
	}
	for _, prefix := range allowedPrefixes {
		// "/livekit/rtc/v1" 这类落在白名单目录内。
		if strings.HasPrefix(clean, prefix) {
			return clean, true
		}
		// "/livekit/rtc/" 规范化后会丢掉尾斜杠，按原始形态保留放行。
		if strings.HasSuffix(raw, "/") && clean == strings.TrimSuffix(prefix, "/") {
			return clean, true
		}
	}
	return "", false
}

// hasDotDotSegment 判断路径里是否含 "." 或 ".." 段。
func hasDotDotSegment(p string) bool {
	for _, segment := range strings.Split(p, "/") {
		if segment == ".." || segment == "." {
			return true
		}
	}
	return false
}

// parseTarget 把 LIVEKIT_HOST 归一为 ReverseProxy 可用的 http(s) 地址。
func parseTarget(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errNotConfigured
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, errInvalidTarget
	}
	switch u.Scheme {
	case "ws", "http":
		u.Scheme = "http"
	case "wss", "https":
		u.Scheme = "https"
	default:
		return nil, errInvalidTarget
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u, nil
}

// TrustConfig 描述「哪些直接对端可以当作反向代理」与「哪些 Host 允许出现在
// 下发给浏览器的同源地址里」。
type TrustConfig struct {
	// TrustedProxies 是可信任的对端 IP/CIDR 列表，语义与 TRUSTED_PROXIES 一致
	//（gin 侧用它配置 SetTrustedProxies，这里读同一份配置，避免两套信任判断分叉）。
	TrustedProxies []string
	// AllowedHosts 是 Host 白名单，支持精确主机名与 "*.example.com" 通配子域。
	// 非空时 X-Forwarded-Host 必须命中白名单；为空表示只要求来自可信代理。
	AllowedHosts []string
}

type hostPattern struct {
	suffix string // 通配形式 "*." 之后的后缀；精确形式为空
	exact  string
}

type trustPolicy struct {
	proxies []netip.Prefix
	hosts   []hostPattern
}

var trustPolicyValue atomic.Pointer[trustPolicy]

// ConfigureTrust 覆盖转发头信任策略（运维显式配置或测试注入）。
func ConfigureTrust(cfg TrustConfig) {
	trustPolicyValue.Store(parseTrustPolicy(cfg))
}

func currentTrustPolicy() *trustPolicy {
	if p := trustPolicyValue.Load(); p != nil {
		return p
	}
	p := parseTrustPolicy(trustConfigFromEnv())
	if trustPolicyValue.CompareAndSwap(nil, p) {
		return p
	}
	return trustPolicyValue.Load()
}

// trustConfigFromEnv 复用进程环境变量：TRUSTED_PROXIES 与 gin.go 同源，
// Host 白名单优先取 GOSPEAK_TRUSTED_HOSTS，否则复用部署已声明的自有来源
// （CORS_ORIGIN / WS_ALLOWED_ORIGINS）的主机名。
func trustConfigFromEnv() TrustConfig {
	proxies := splitCSV(os.Getenv("TRUSTED_PROXIES"))
	if len(proxies) == 0 {
		// 与 gin.go 的默认值保持一致：只信任本机回环。
		proxies = []string{"127.0.0.1", "::1"}
	}
	return TrustConfig{TrustedProxies: proxies, AllowedHosts: allowedHostsFromEnv()}
}

func allowedHostsFromEnv() []string {
	if hosts := splitCSV(os.Getenv("GOSPEAK_TRUSTED_HOSTS")); len(hosts) > 0 {
		return hosts
	}
	origins := append(splitCSV(os.Getenv("CORS_ORIGIN")), splitCSV(os.Getenv("WS_ALLOWED_ORIGINS"))...)
	hosts := make([]string, 0, len(origins))
	for _, origin := range origins {
		if origin == "*" {
			continue
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" {
			continue
		}
		hosts = append(hosts, u.Hostname())
	}
	return hosts
}

func splitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, item := range parts {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func parseTrustPolicy(cfg TrustConfig) *trustPolicy {
	p := &trustPolicy{}
	for _, item := range cfg.TrustedProxies {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(item); err == nil {
			p.proxies = append(p.proxies, prefix.Masked())
			continue
		}
		if addr, err := netip.ParseAddr(item); err == nil {
			addr = addr.Unmap()
			p.proxies = append(p.proxies, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	for _, item := range cfg.AllowedHosts {
		item = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(item, ".")))
		if item == "" {
			continue
		}
		if strings.HasPrefix(item, "*.") {
			p.hosts = append(p.hosts, hostPattern{suffix: item[1:]}) // ".example.com"
			continue
		}
		p.hosts = append(p.hosts, hostPattern{exact: item})
	}
	return p
}

// allowsHost 判断 Host（可带端口）是否命中白名单；白名单为空表示未配置额外限制。
func (p *trustPolicy) allowsHost(host string) bool {
	if p == nil || len(p.hosts) == 0 {
		// 未配置白名单 = 不额外限制（仍需来自可信代理）。
		return true
	}
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = strings.ToLower(strings.TrimSuffix(h, "."))
	}
	for _, pattern := range p.hosts {
		if pattern.exact != "" && pattern.exact == name {
			return true
		}
		if pattern.suffix != "" && strings.HasSuffix(name, pattern.suffix) {
			return true
		}
	}
	return false
}

// trustedPeer 判断这次请求的直接对端是否是可信任的反向代理。
func trustedPeer(r *http.Request) bool {
	addr := strings.TrimSpace(r.RemoteAddr)
	if addr == "" {
		// 没有网络对端（进程内调用 / unix socket），不构成公网直连注入。
		return true
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	for _, prefix := range currentTrustPolicy().proxies {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

// sanitizeForwardedHost 只接受 Host[:port] 形态，挡掉带 scheme/路径/userinfo 的注入值。
func sanitizeForwardedHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 260 {
		return ""
	}
	if strings.ContainsAny(raw, " \t\r\n/@\\\"'<>") {
		return ""
	}
	u, err := url.Parse("//" + raw)
	if err != nil || u.Host != raw || u.Path != "" || u.User != nil || u.Hostname() == "" {
		return ""
	}
	return raw
}

// ServerURLForRequest 推导下发给浏览器的同源 LiveKit 地址。
//
// 只有来自可信代理（TRUSTED_PROXIES，默认本机回环）的请求才采信
// X-Forwarded-Host / X-Forwarded-Proto：直连应用端口的外部客户端可以随意
// 伪造这两个头，若无条件采信就能把客户端要连的 wss 地址指向外部主机，
// 使浏览器把 LiveKit JWT 发到攻击者手里。X-Forwarded-Host 还要过 Host 白名单。
func ServerURLForRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	host := r.Host
	scheme := "ws"
	if r.TLS != nil {
		scheme = "wss"
	}
	if trustedPeer(r) {
		switch strings.ToLower(firstHeaderValue(r.Header.Get("X-Forwarded-Proto"))) {
		case "https":
			scheme = "wss"
		case "http":
			scheme = "ws"
		}
		if forwarded := sanitizeForwardedHost(firstHeaderValue(r.Header.Get("X-Forwarded-Host"))); forwarded != "" {
			if currentTrustPolicy().allowsHost(forwarded) {
				host = forwarded
			}
		}
	}
	if host == "" {
		return ""
	}
	return scheme + "://" + host + PathPrefix
}

// firstHeaderValue 取逗号分隔多值头的第一段（多级反代会追加而非覆盖）。
func firstHeaderValue(raw string) string {
	raw = strings.TrimSpace(raw)
	if i := strings.IndexByte(raw, ','); i >= 0 {
		raw = strings.TrimSpace(raw[:i])
	}
	return raw
}

func writeBadGateway(w http.ResponseWriter, err error) {
	msg := "livekit unreachable"
	if err == errNotConfigured {
		msg = "livekit not configured"
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusBadGateway)
	if encErr := json.NewEncoder(w).Encode(map[string]any{
		"code": 6001,
		"msg":  msg,
		"data": nil,
	}); encErr != nil {
		log.Printf("[LiveKitProxy] write bad gateway response failed: %v", encErr)
	}
}

type targetError string

func (e targetError) Error() string { return string(e) }

const (
	errNotConfigured targetError = "livekit target not configured"
	errInvalidTarget targetError = "livekit target invalid"
)

// Cached 给解析结果加一层 TTL 缓存：握手与信令都是高频路径，
// 每次解析都会打到 SFU 配置服务（可能触发 DB 查询）。
func Cached(resolve Resolver, ttl time.Duration) Resolver {
	var mu sync.RWMutex
	var cached string
	var storedAt time.Time
	var filled bool

	return func() string {
		mu.RLock()
		if filled && time.Since(storedAt) < ttl {
			value := cached
			mu.RUnlock()
			return value
		}
		mu.RUnlock()

		value := resolve()
		mu.Lock()
		cached, storedAt, filled = value, time.Now(), true
		mu.Unlock()
		return value
	}
}
