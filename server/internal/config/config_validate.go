package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// 生产/强密钥的最小长度阈值。
const (
	// minProductionJWTKeyLen：HS256 签名密钥至少 32 字节（openssl rand -hex 32 生成 64 位）。
	minProductionJWTKeyLen = 32
	// minLiveKitKeyLen：LiveKit API key 的下限，防止 "k" 这类无意义短值。
	minLiveKitKeyLen = 8
	// minLiveKitSecretLen：LiveKit 自身要求 API secret 至少 32 位，否则拒绝启动。
	minLiveKitSecretLen = 32
)

// placeholderSecretRule 是占位密钥黑名单的一条规则：value 必须小写。
// substring 为 true 时按子串命中（覆盖 "change-me-123"、"my-example-secret" 这类变体），
// 否则只做整值精确匹配。
type placeholderSecretRule struct {
	value     string
	substring bool
}

// placeholderSecretRules 是占位密钥识别的单一事实源。
// 精确集合与子串标记都由这一份数据派生，新增占位词只改这里。
// 这些值能被公开检索到，等于公开签名密钥，绝不能在生产通过校验。
var placeholderSecretRules = []placeholderSecretRule{
	// 常见分隔符变体：按子串匹配。
	{value: "change-me", substring: true},
	{value: "change_me", substring: true},
	{value: "changeme", substring: true},
	{value: "please-change", substring: true},
	{value: "please_change", substring: true},
	{value: "replace-me", substring: true},
	{value: "replace_me", substring: true},
	{value: "your-secret", substring: true},
	{value: "your_secret", substring: true},
	{value: "default-secret", substring: true},
	{value: "default_secret", substring: true},
	{value: "placeholder", substring: true},
	{value: "example-secret", substring: true},
	{value: "example_secret", substring: true},
	// 整值占位词。
	{value: "changeit"},
	{value: "default"},
	{value: "replaceme"},
	{value: "yoursecret"},
	{value: "secret"},
	{value: "password"},
	{value: "passwd"},
	{value: "admin"},
	{value: "root"},
	{value: "test"},
	{value: "demo"},
	{value: "example"},
	{value: "sample"},
	{value: "todo"},
	{value: "fixme"},
	{value: "jwt-key"},
	{value: "jwtkey"},
	{value: "jwt_secret"},
	{value: "livekit-key"},
	{value: "livekit_key"},
	{value: "livekit-secret"},
	{value: "livekit_secret"},
	{value: "api-key"},
	{value: "api_key"},
	{value: "apikey"},
	{value: "api-secret"},
	{value: "api_secret"},
}

var placeholderSecrets, weakSecretMarkers = derivePlaceholderSecretMatchers()

// derivePlaceholderSecretMatchers 从 placeholderSecretRules 派生精确匹配集合与子串标记，
// 保证两条判定路径永远来自同一份数据。
func derivePlaceholderSecretMatchers() (map[string]struct{}, []string) {
	exact := make(map[string]struct{}, len(placeholderSecretRules))
	markers := make([]string, 0, len(placeholderSecretRules))
	for _, rule := range placeholderSecretRules {
		exact[rule.value] = struct{}{}
		if rule.substring {
			markers = append(markers, rule.value)
		}
	}
	return exact, markers
}

// isPlaceholderSecret 判断密钥是否为空、占位值或明显低熵值（如全同字符）。
func isPlaceholderSecret(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return true
	}
	if _, ok := placeholderSecrets[s]; ok {
		return true
	}
	for _, marker := range weakSecretMarkers {
		if strings.Contains(s, marker) {
			return true
		}
	}
	// 全同字符（"aaaaaaaa..."、"0000..."）长度够但可预测。
	if len(s) > 0 && strings.Count(s, s[:1]) == len(s) {
		return true
	}
	return false
}

// Validate 做启动期校验，尽早暴露配置错误。
func (c *Config) Validate() error {
	var errs []string

	switch c.DBType {
	case "SQLite", "PostgreSQL", "MySQL":
	default:
		errs = append(errs, fmt.Sprintf("DB_TYPE %q unsupported (SQLite|PostgreSQL|MySQL)", c.DBType))
	}

	if c.DBType != "SQLite" && c.DBDSN == "" {
		if strings.TrimSpace(c.DBHost) == "" {
			errs = append(errs, "DB_HOST is required when DB_TYPE is not SQLite and DB_DSN is empty")
		}
	}

	switch c.SFUProvider {
	case DefaultSFUProvider:
	default:
		errs = append(errs, fmt.Sprintf("SFU_PROVIDER %q unsupported (only %s)", c.SFUProvider, DefaultSFUProvider))
	}

	switch c.StorageType {
	case "local", "s3":
	default:
		errs = append(errs, fmt.Sprintf("STORAGE_TYPE %q unsupported (local|s3)", c.StorageType))
	}

	if c.AccessCookieName == "" {
		errs = append(errs, "ACCESS_COOKIE_NAME is required")
	}
	if c.RefreshCookieName == "" {
		errs = append(errs, "REFRESH_COOKIE_NAME is required")
	}
	if c.AccessCookieName == c.RefreshCookieName {
		errs = append(errs, "ACCESS_COOKIE_NAME and REFRESH_COOKIE_NAME must differ")
	}
	if c.CookiePath == "" || !strings.HasPrefix(c.CookiePath, "/") {
		errs = append(errs, "COOKIE_PATH must start with /")
	}
	switch c.CookieSecure {
	case "auto", "true", "false":
	default:
		errs = append(errs, fmt.Sprintf("COOKIE_SECURE %q unsupported (auto|true|false)", c.CookieSecure))
	}
	switch c.CookieSameSite {
	case "lax", "strict", "none":
	default:
		errs = append(errs, fmt.Sprintf("COOKIE_SAMESITE %q unsupported (lax|strict|none)", c.CookieSameSite))
	}
	// SameSite=none 允许跨站携带 Cookie；此时 WS Origin 若回退到 CORS 的 "*"
	// 会形成 CSWSH（跨站 WS 冒充），必须显式给出不含 "*" 的白名单。
	if c.CookieSameSite == "none" {
		origins := c.WSAllowedOriginsList()
		if len(origins) == 0 {
			errs = append(errs, "WS_ALLOWED_ORIGINS is required when COOKIE_SAMESITE=none")
		} else {
			for _, o := range origins {
				if strings.TrimSpace(o) == "*" {
					errs = append(errs, "WS_ALLOWED_ORIGINS must not contain '*' when COOKIE_SAMESITE=none")
					break
				}
			}
		}
	}

	if port, err := strconv.Atoi(c.ServerPort); err != nil || port < 1 || port > 65535 {
		errs = append(errs, fmt.Sprintf("SERVER_PORT %q invalid", c.ServerPort))
	}

	if c.LogLevel != "" {
		switch c.LogLevel {
		case "trace", "debug", "info", "warn", "warning", "error", "fatal", "panic":
		default:
			errs = append(errs, fmt.Sprintf("LOG_LEVEL %q unsupported", c.LogLevel))
		}
	}
	if c.LogFormat != "" {
		switch c.LogFormat {
		case "text", "json":
		default:
			errs = append(errs, fmt.Sprintf("LOG_FORMAT %q unsupported (text|json)", c.LogFormat))
		}
	}
	if c.LogOutput != "" {
		switch c.LogOutput {
		case "stdout", "stderr", "file", "both":
		default:
			errs = append(errs, fmt.Sprintf("LOG_OUTPUT %q unsupported (stdout|stderr|file|both)", c.LogOutput))
		}
	}

	if _, err := time.ParseDuration(strings.TrimSpace(c.JWTKeyTTL)); err != nil {
		errs = append(errs, fmt.Sprintf("JWT_KEY_TTL %q invalid duration", c.JWTKeyTTL))
	}
	if _, err := time.ParseDuration(strings.TrimSpace(c.NATSConnectTimeout)); err != nil {
		errs = append(errs, fmt.Sprintf("NATS_CONNECT_TIMEOUT %q invalid duration", c.NATSConnectTimeout))
	}
	if _, err := time.ParseDuration(strings.TrimSpace(c.EmailCodeTTL)); err != nil {
		errs = append(errs, fmt.Sprintf("EMAIL_CODE_TTL %q invalid duration", c.EmailCodeTTL))
	}
	if _, err := time.ParseDuration(strings.TrimSpace(c.EmailSendCooldown)); err != nil {
		errs = append(errs, fmt.Sprintf("EMAIL_SEND_COOLDOWN %q invalid duration", c.EmailSendCooldown))
	}

	if c.NATSEmbeddedPort != "" {
		if p, err := strconv.Atoi(c.NATSEmbeddedPort); err != nil || p < 0 || p > 65535 {
			errs = append(errs, fmt.Sprintf("NATS_EMBEDDED_PORT %q invalid", c.NATSEmbeddedPort))
		}
	}

	if c.EmailEnabled && strings.TrimSpace(c.EmailCodeSecret) == "" {
		errs = append(errs, "EMAIL_CODE_SECRET is required when EMAIL_ENABLED=true")
	}

	// 生产环境强制要求加密密钥；OAuth 与对象存储等敏感字段写入前需要它。
	if c.IsProduction() && c.StorageEncryptKey == "" {
		errs = append(errs, "STORAGE_ENCRYPT_KEY is required in production")
	}

	// 生产必须有显式强 JWT_KEY：既要避免运行时回退到公开默认密钥，
	// 也要拦住 .env.example 里的占位值（please-change-me / change-me / changeme ...），
	// 否则照样例部署就等于公开签发 JWT 的能力。
	if c.IsProduction() {
		key := strings.TrimSpace(c.JWTKey)
		switch {
		case key == "":
			errs = append(errs, "JWT_KEY is required in production")
		case isPlaceholderSecret(key):
			errs = append(errs, "JWT_KEY must not be a placeholder/demo value in production (generate one with: openssl rand -hex 32)")
		case len(key) < minProductionJWTKeyLen:
			errs = append(errs, fmt.Sprintf("JWT_KEY must be at least %d characters in production (got %d)", minProductionJWTKeyLen, len(key)))
		}
		// /metrics 暴露房间/在线用户/连接池等信息，生产必须设 token。
		if strings.TrimSpace(c.MetricsToken) == "" {
			errs = append(errs, "METRICS_TOKEN is required in production")
		}
	}

	// LiveKit 凭据直接签发房间 token：一旦通过 env 设置就必须是强值
	// （占位值 / 过短 / 只配一半都拒绝），与 JWT_KEY 同等严格。
	// 但"两项都为空"是合法部署：服务层 ResolveConfig 会回退到管理后台保存的
	// sfu_configs 记录（env 非空时才覆盖 DB），所以生产不能强制要求 env 提供，
	// 否则仅用管理后台配置 LiveKit 的部署升级后会直接启动失败。
	lkKey := strings.TrimSpace(c.LiveKitKey)
	lkSecret := strings.TrimSpace(c.LiveKitSecret)
	if (lkKey == "") != (lkSecret == "") {
		errs = append(errs, "LIVEKIT_KEY and LIVEKIT_SECRET must be configured together")
	}
	if lkKey != "" {
		if isPlaceholderSecret(lkKey) {
			errs = append(errs, "LIVEKIT_KEY must not be a placeholder/demo value")
		} else if len(lkKey) < minLiveKitKeyLen {
			errs = append(errs, fmt.Sprintf("LIVEKIT_KEY must be at least %d characters (got %d)", minLiveKitKeyLen, len(lkKey)))
		}
	}
	if lkSecret != "" {
		if isPlaceholderSecret(lkSecret) {
			errs = append(errs, "LIVEKIT_SECRET must not be a placeholder/demo value (generate one with: openssl rand -hex 32)")
		} else if len(lkSecret) < minLiveKitSecretLen {
			errs = append(errs, fmt.Sprintf("LIVEKIT_SECRET must be at least %d characters (got %d)", minLiveKitSecretLen, len(lkSecret)))
		}
	}
	if c.StorageEncryptKey != "" && len(c.StorageEncryptKey) != 64 {
		errs = append(errs, "STORAGE_ENCRYPT_KEY must be a 64-char hex string")
	}

	if len(errs) > 0 {
		return fmt.Errorf("config validation failed:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return nil
}

// Warnings 返回"允许启动、但需要运维在日志里看到"的配置提示。
// 与 Validate 的分工：Validate 负责拒绝启动（非法/弱值），这里只覆盖
// 有合法兜底路径、一旦兜底也缺失就会在运行时失败的情况。
func (c *Config) Warnings() []string {
	var warns []string

	// 生产未从 env 提供 LiveKit 凭据是合法部署：服务层 ResolveConfig 会回退到
	// 管理后台保存的 sfu_configs。但若那边也没配，签发房间 token 会失败，
	// 现场只能看到 500，所以在启动日志里明确提示一次。
	if c.IsProduction() && strings.TrimSpace(c.LiveKitKey) == "" && strings.TrimSpace(c.LiveKitSecret) == "" {
		warns = append(warns, "LIVEKIT_KEY/LIVEKIT_SECRET are not set in env: using the LiveKit credentials saved in the admin console (sfu_configs); if neither is configured there, issuing room tokens will fail")
	}

	return warns
}
