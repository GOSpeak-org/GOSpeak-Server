package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalizeDBTypeAliases(t *testing.T) {
	cases := map[string]string{
		"":            "SQLite",
		"sqlite":      "SQLite",
		"PostgresSQL": "PostgreSQL",
		"postgresql":  "PostgreSQL",
		"postgres":    "PostgreSQL",
		"MYSQL":       "MySQL",
		"mysql":       "MySQL",
	}
	for in, want := range cases {
		if got := normalizeDBType(in); got != want {
			t.Fatalf("normalizeDBType(%q)=%q want %q", in, got, want)
		}
	}
}

func TestLoadDefaults(t *testing.T) {
	clearConfigEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ServerPort != "8998" {
		t.Fatalf("ServerPort=%q want 8998", cfg.ServerPort)
	}
	if cfg.DBType != "SQLite" {
		t.Fatalf("DBType=%q want SQLite", cfg.DBType)
	}
	if cfg.DBPath != "db/app.db" {
		t.Fatalf("DBPath=%q want db/app.db", cfg.DBPath)
	}
	if cfg.SFUProvider != "livekit" {
		t.Fatalf("SFUProvider=%q want livekit", cfg.SFUProvider)
	}
	if cfg.CORSOrigin != "*" {
		t.Fatalf("CORSOrigin=%q want *", cfg.CORSOrigin)
	}
}

func TestLoadTLSOptions(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("TLS_CERT", "/etc/gospeak/fullchain.pem")
	t.Setenv("TLS_KEY", "/etc/gospeak/privkey.pem")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TLSCertFile != "/etc/gospeak/fullchain.pem" {
		t.Fatalf("TLSCertFile=%q want /etc/gospeak/fullchain.pem", cfg.TLSCertFile)
	}
	if cfg.TLSKeyFile != "/etc/gospeak/privkey.pem" {
		t.Fatalf("TLSKeyFile=%q want /etc/gospeak/privkey.pem", cfg.TLSKeyFile)
	}
}

func TestLoadRejectsInvalidPort(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("SERVER_PORT", "70000")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid SERVER_PORT error")
	}
}

func TestLoadRejectsInvalidSFU(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("SFU_PROVIDER", "unknown")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid SFU_PROVIDER error")
	}
}

func TestLoadRejectsProductionWithoutStorageEncryptKey(t *testing.T) {
	clearConfigEnv(t)
	setValidProductionEnv(t)
	t.Setenv("STORAGE_ENCRYPT_KEY", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "STORAGE_ENCRYPT_KEY") {
		t.Fatalf("expected production STORAGE_ENCRYPT_KEY error, got %v", err)
	}
}

func TestLoadRejectsProductionWithoutMetricsToken(t *testing.T) {
	clearConfigEnv(t)
	setValidProductionEnv(t)
	t.Setenv("METRICS_TOKEN", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "METRICS_TOKEN") {
		t.Fatalf("expected production METRICS_TOKEN error, got %v", err)
	}
}

func TestLoadAcceptsProductionWithStrongSecrets(t *testing.T) {
	clearConfigEnv(t)
	setValidProductionEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.IsProduction() || cfg.StorageEncryptKey == "" || cfg.LiveKitSecret == "" {
		t.Fatalf("expected production config with strong secrets, got %+v", cfg)
	}
}

func TestLoadRejectsProductionWithoutJWTKey(t *testing.T) {
	clearConfigEnv(t)
	setValidProductionEnv(t)
	t.Setenv("JWT_KEY", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "JWT_KEY") {
		t.Fatalf("expected production JWT_KEY error, got %v", err)
	}
}

// .env.example 里的占位值曾能通过生产校验：照样例部署就等于公开签名密钥。
func TestLoadRejectsProductionPlaceholderJWTKey(t *testing.T) {
	placeholders := []string{
		"please-change-me",
		"change-me",
		"changeme",
		"change_me",
		"please_change_me",
		"default-secret",
		"admin",
		"password",
		"secret",
		"replace-me",
		"change-me-" + strings.Repeat("0", 40),
		strings.Repeat("a", 64),
	}
	for _, key := range placeholders {
		t.Run(key, func(t *testing.T) {
			clearConfigEnv(t)
			setValidProductionEnv(t)
			t.Setenv("JWT_KEY", key)
			_, err := Load()
			if err == nil {
				t.Fatalf("JWT_KEY=%q should be rejected in production", key)
			}
			if !strings.Contains(err.Error(), "JWT_KEY") {
				t.Fatalf("error should mention JWT_KEY, got %v", err)
			}
		})
	}
}

func TestLoadRejectsProductionShortJWTKey(t *testing.T) {
	clearConfigEnv(t)
	setValidProductionEnv(t)
	t.Setenv("JWT_KEY", "0f3c7a91d5e2846b") // 16 位 < 32
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "at least") {
		t.Fatalf("expected JWT_KEY length error, got %v", err)
	}
}

// 生产允许不通过 env 提供 LiveKit 凭据：运行时由 sfu_config_service.ResolveConfig
// 回退到管理后台保存的 sfu_configs（env 非空才覆盖 DB）。这里锁住"不因此拒绝启动"。
func TestLoadAcceptsProductionWithoutLiveKitCredentials(t *testing.T) {
	clearConfigEnv(t)
	setValidProductionEnv(t)
	t.Setenv("LIVEKIT_KEY", "")
	t.Setenv("LIVEKIT_SECRET", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("production without LIVEKIT_KEY/SECRET must load (DB fallback), got %v", err)
	}
	if cfg.LiveKitKey != "" || cfg.LiveKitSecret != "" {
		t.Fatalf("expected empty env LiveKit credentials, got %q/%q", cfg.LiveKitKey, cfg.LiveKitSecret)
	}
	// 回退到 DB 时必须留下可见告警，否则现场只能看到签发 token 500。
	warns := cfg.Warnings()
	if len(warns) != 1 {
		t.Fatalf("expected exactly 1 warning about LiveKit DB fallback, got %v", warns)
	}
	for _, want := range []string{"LIVEKIT_KEY", "sfu_configs"} {
		if !strings.Contains(warns[0], want) {
			t.Fatalf("warning should mention %q, got %q", want, warns[0])
		}
	}
}

// Warnings 只提示、不拒绝启动：env 有值或非生产环境都不应产生告警。
func TestConfigWarningsLiveKitDBFallback(t *testing.T) {
	cases := []struct {
		name       string
		appEnv     string
		key        string
		secret     string
		wantWarned bool
	}{
		{name: "prod empty falls back to db", appEnv: "production", wantWarned: true},
		{name: "prod with env creds", appEnv: "production", key: testProductionLiveKitKey, secret: testProductionLiveKitSec, wantWarned: false},
		{name: "dev empty needs no warning", appEnv: "development", wantWarned: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{
				AppEnv:        tc.appEnv,
				LiveKitKey:    tc.key,
				LiveKitSecret: tc.secret,
			}
			warns := cfg.Warnings()
			if tc.wantWarned != (len(warns) > 0) {
				t.Fatalf("Warnings() = %v, wantWarned=%v", warns, tc.wantWarned)
			}
		})
	}
}

// 生产环境下"一旦设置就必须是强值"：占位值/过短/只配一半依旧拒绝启动。
func TestLoadRejectsProductionPlaceholderLiveKitCredentials(t *testing.T) {
	cases := []struct {
		name   string
		key    string
		secret string
		want   string
	}{
		{name: "change-me pair", key: "change-me", secret: "change-me", want: "LIVEKIT_KEY"},
		{name: "please-change-me pair", key: "please-change-me", secret: "please-change-me", want: "LIVEKIT_KEY"},
		{name: "changeme pair", key: "changeme", secret: "changeme", want: "LIVEKIT_KEY"},
		{name: "placeholder secret", key: testProductionLiveKitKey, secret: "admin", want: "LIVEKIT_SECRET"},
		{name: "change-me prefixed secret", key: testProductionLiveKitKey, secret: "change-me-" + strings.Repeat("0", 32), want: "LIVEKIT_SECRET"},
		{name: "secret too short", key: testProductionLiveKitKey, secret: "short-livekit-secret", want: "LIVEKIT_SECRET"},
		{name: "only key configured", key: testProductionLiveKitKey, secret: "", want: "configured together"},
		{name: "only secret configured", key: "", secret: testProductionLiveKitSec, want: "configured together"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			setValidProductionEnv(t)
			t.Setenv("LIVEKIT_KEY", tc.key)
			t.Setenv("LIVEKIT_SECRET", tc.secret)
			_, err := Load()
			if err == nil {
				t.Fatalf("LIVEKIT_KEY=%q LIVEKIT_SECRET=%q should be rejected in production", tc.key, tc.secret)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error should mention %q, got %v", tc.want, err)
			}
		})
	}
}

// LiveKit 占位/过短凭据在开发环境同样拒绝：它们直接签发房间 token。
func TestLoadRejectsPlaceholderLiveKitCredentials(t *testing.T) {
	cases := []struct {
		name   string
		key    string
		secret string
		want   string
	}{
		{name: "sample placeholder", key: "change-me", secret: "change-me", want: "LIVEKIT_KEY"},
		{name: "api key word", key: "api-key", secret: testProductionLiveKitSec, want: "LIVEKIT_KEY"},
		{name: "placeholder prefix", key: testProductionLiveKitKey, secret: "please-change-me-" + strings.Repeat("0", 32), want: "LIVEKIT_SECRET"},
		{name: "secret too short", key: testProductionLiveKitKey, secret: "short-livekit-secret", want: "LIVEKIT_SECRET"},
		{name: "key too short", key: "lk", secret: testProductionLiveKitSec, want: "LIVEKIT_KEY"},
		{name: "only key configured", key: testProductionLiveKitKey, secret: "", want: "configured together"},
		{name: "only secret configured", key: "", secret: testProductionLiveKitSec, want: "configured together"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("LIVEKIT_KEY", tc.key)
			t.Setenv("LIVEKIT_SECRET", tc.secret)
			_, err := Load()
			if err == nil {
				t.Fatalf("LIVEKIT_KEY=%q LIVEKIT_SECRET=%q should be rejected", tc.key, tc.secret)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error should mention %q, got %v", tc.want, err)
			}
		})
	}
}

func TestIsPlaceholderSecret(t *testing.T) {
	placeholders := []string{
		"", "   ", "change-me", "CHANGE-ME", "changeme", "please-change-me",
		"default-secret", "admin", "password", "test", "example", "api_key",
		"change-me-123", strings.Repeat("f", 64),
	}
	for _, v := range placeholders {
		if !isPlaceholderSecret(v) {
			t.Fatalf("isPlaceholderSecret(%q) = false, want true", v)
		}
	}
	strong := []string{
		testProductionJWTKey,
		testProductionLiveKitKey,
		testProductionLiveKitSec,
		"9f2c7ab41e8d6503b1f47c9a2e5d8036",
	}
	for _, v := range strong {
		if isPlaceholderSecret(v) {
			t.Fatalf("isPlaceholderSecret(%q) = true, want false", v)
		}
	}
}

func TestLoadAcceptsLegacyPostgresSQL(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DB_TYPE", "PostgresSQL")
	t.Setenv("DB_HOST", "db.example")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DBType != "PostgreSQL" {
		t.Fatalf("DBType=%q want PostgreSQL", cfg.DBType)
	}
	if cfg.DBPort != "5432" {
		t.Fatalf("DBPort=%q want 5432", cfg.DBPort)
	}
}

func TestLoadEnvFilesDoesNotOverrideProcessEnv(t *testing.T) {
	dir := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(".env.dev", []byte("SERVER_PORT=1111\nJWT_KEY=from-file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SERVER_PORT", "2222")
	// JWT_KEY intentionally unset so file can fill it
	_ = os.Unsetenv("JWT_KEY")

	LoadEnvFiles("dev")
	if got := os.Getenv("SERVER_PORT"); got != "2222" {
		t.Fatalf("process env should win, got %q", got)
	}
	if got := os.Getenv("JWT_KEY"); got != "from-file" {
		t.Fatalf("file should fill missing JWT_KEY, got %q", got)
	}
}

func TestLoadRejectsInvalidLogLevel(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("LOG_LEVEL", "verbose")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid LOG_LEVEL error")
	}
}

func TestLoadAcceptsLogConfig(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("LOG_FORMAT", "json")
	t.Setenv("LOG_OUTPUT", "stdout")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LogLevel != "debug" || cfg.LogFormat != "json" || cfg.LogOutput != "stdout" {
		t.Fatalf("log cfg unexpected: %+v", cfg)
	}
}
func TestIsTurso(t *testing.T) {
	cases := []struct {
		name string
		cfg  *Config
		want bool
	}{
		{"turso url", &Config{TursoDatabaseURL: "libsql://db.turso.io"}, true},
		{"turso url and token", &Config{TursoDatabaseURL: "libsql://db.turso.io", TursoAuthToken: "tok"}, true},
		{"dbdsn libsql url", &Config{DBDSN: "libsql://db.turso.io?authToken=tok"}, true},
		{"dbdsn local file", &Config{DBDSN: "file:/tmp/app.db"}, false},
		{"dbpath only", &Config{DBPath: "db/app.db"}, false},
		{"empty", &Config{}, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.IsTurso(); got != tt.want {
				t.Fatalf("IsTurso() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEffectiveDSNPriority(t *testing.T) {
	cases := []struct {
		name string
		cfg  *Config
		want string
	}{
		{
			name: "turso url plus token",
			cfg:  &Config{TursoDatabaseURL: "libsql://db.turso.io", TursoAuthToken: "secret"},
			want: "libsql://db.turso.io?authToken=secret",
		},
		{
			name: "turso url with existing query",
			cfg:  &Config{TursoDatabaseURL: "libsql://db.turso.io?tls=1", TursoAuthToken: "secret"},
			want: "libsql://db.turso.io?tls=1&authToken=secret",
		},
		{
			name: "turso token url escaped",
			cfg:  &Config{TursoDatabaseURL: "libsql://db.turso.io", TursoAuthToken: "a/b+c="},
			want: "libsql://db.turso.io?authToken=a%2Fb%2Bc%3D",
		},
		{
			name: "turso url no token",
			cfg:  &Config{TursoDatabaseURL: "libsql://db.turso.io", DBDSN: "file:x", DBPath: "db/app.db"},
			want: "libsql://db.turso.io",
		},
		{
			name: "dbdsn over dbpath",
			cfg:  &Config{DBDSN: "file:/tmp/app.db", DBPath: "db/app.db"},
			want: "file:/tmp/app.db",
		},
		{
			name: "dbpath fallback",
			cfg:  &Config{DBPath: "db/app.db"},
			want: "db/app.db",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.EffectiveDSN(); got != tt.want {
				t.Fatalf("EffectiveDSN() = %q, want %q", got, tt.want)
			}
		})
	}
}

// 生产环境测试用的强密钥常量（仅测试值，不具备任何真实部署意义）。
const (
	testProductionJWTKey     = "d4f8a1c62b9e0537af81c4d29e6b0f37a1c58d2e94b7f06a3c5d8e1b2a4f6079"
	testProductionLiveKitKey = "API7f2a9c4d1e8b"
	testProductionLiveKitSec = "6b1f9c4a7d2e8053f6a1c9b4d7e2085a3c6f9b1d4e7082a5c8b3f6d9e0124a7c"
	testProductionMetricsTok = "b0f3c7a91d5e2846"
)

// setValidProductionEnv 填好生产必填项（强密钥），供各测试按需挖掉某一项。
func setValidProductionEnv(t *testing.T) {
	t.Helper()
	t.Setenv("APP_ENV", "production")
	t.Setenv("STORAGE_ENCRYPT_KEY", strings.Repeat("ab", 32))
	t.Setenv("JWT_KEY", testProductionJWTKey)
	t.Setenv("LIVEKIT_KEY", testProductionLiveKitKey)
	t.Setenv("LIVEKIT_SECRET", testProductionLiveKitSec)
	t.Setenv("METRICS_TOKEN", testProductionMetricsTok)
}

func clearConfigEnv(t *testing.T) {
	t.Helper()
	// 必须覆盖 Config 的全部 env 字段：漏一个（例如 METRICS_TOKEN）就会让
	// “生产必填校验”类测试被宿主机环境悄悄喂饱，静默失效。
	keys := []string{
		"APP_ENV", "GOSPEAK_ENV_FILE",
		"DB_TYPE", "DB_HOST", "DB_PORT", "DB_USER", "DB_PASSWORD", "DB_PATH", "DB_DSN", "DB_WAL", "TURSO_DATABASE_URL", "TURSO_AUTH_TOKEN",
		"JWT_KEY", "JWT_KEY_TTL", "JWT_ACCESS_TTL", "JWT_REFRESH_TTL", "BCRYPT_COST",
		"SFU_PROVIDER", "LIVEKIT_HOST", "LIVEKIT_PUBLIC_URL", "LIVEKIT_KEY", "LIVEKIT_SECRET",
		"OAUTH_AUTO_CREATE_USER",
		"SERVER_PORT", "STATIC_DIR", "CORS_ORIGIN", "GIN_MODE", "WS_ALLOWED_ORIGINS", "TRUSTED_PROXIES",
		"TLS_CERT", "TLS_KEY",
		"ACCESS_COOKIE_NAME", "REFRESH_COOKIE_NAME", "COOKIE_DOMAIN", "COOKIE_PATH", "COOKIE_SECURE", "COOKIE_SAMESITE",
		"LOG_LEVEL", "LOG_FORMAT", "LOG_OUTPUT", "LOG_FILE", "LOG_CALLER",
		"NATS_SUBJECT_PREFIX", "NATS_NAME", "NATS_CONNECT_TIMEOUT", "NATS_EMBEDDED_PORT", "NATS_WAL_PATH", "NATS_STORE_DIR",
		"METRICS_TOKEN",
		"EMAIL_ENABLED", "SMTP_HOST", "SMTP_PORT", "SMTP_USERNAME", "SMTP_PASSWORD", "SMTP_FROM", "SMTP_FROM_NAME",
		"EMAIL_CODE_TTL", "EMAIL_SEND_COOLDOWN", "EMAIL_CODE_SECRET",
		"STORAGE_TYPE", "STORAGE_ENDPOINT", "STORAGE_BUCKET", "STORAGE_REGION", "STORAGE_ACCESS_KEY",
		"STORAGE_SECRET_KEY", "STORAGE_PUBLIC_BASE_URL", "STORAGE_PATH_PREFIX", "STORAGE_LOCAL_DIR", "STORAGE_ENCRYPT_KEY",
	}
	for _, k := range keys {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
}

func TestNATStoreDirPath(t *testing.T) {
	cases := []struct {
		name string
		cfg  *Config
		want string
	}{
		{name: "default falls back to db sibling", cfg: &Config{DBPath: "db/app.db"}, want: filepath.Join("db", "nats")},
		{name: "absolute db path", cfg: &Config{DBPath: "/app/db/app.db"}, want: filepath.Join("/app/db", "nats")},
		{name: "empty db path", cfg: &Config{DBPath: ""}, want: filepath.Join("db", "nats")},
		{name: "explicit override wins", cfg: &Config{DBPath: "db/app.db", NATSStoreDir: "/data/nats-js"}, want: "/data/nats-js"},
		{name: "explicit override trims spaces", cfg: &Config{DBPath: "db/app.db", NATSStoreDir: "  /data/nats-js  "}, want: "/data/nats-js"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.NATStoreDirPath(); got != tt.want {
				t.Fatalf("NATStoreDirPath() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestJWTTokenTTLDurations(t *testing.T) {
	cfg := &Config{}
	if got := cfg.JWTAccessTTLDuration(); got != 15*time.Minute {
		t.Errorf("default access ttl = %v, want 15m", got)
	}
	if got := cfg.JWTRefreshTTLDuration(); got != 7*24*time.Hour {
		t.Errorf("default refresh ttl = %v, want 168h", got)
	}
	cfg.JWTAccessTTL = "5m"
	cfg.JWTRefreshTTL = "72h"
	if got := cfg.JWTAccessTTLDuration(); got != 5*time.Minute {
		t.Errorf("custom access ttl = %v, want 5m", got)
	}
	if got := cfg.JWTRefreshTTLDuration(); got != 72*time.Hour {
		t.Errorf("custom refresh ttl = %v, want 72h", got)
	}
	cfg.JWTAccessTTL = "bogus"
	cfg.JWTRefreshTTL = "-1m"
	if got := cfg.JWTAccessTTLDuration(); got != 15*time.Minute {
		t.Errorf("invalid access ttl should fall back to 15m, got %v", got)
	}
	if got := cfg.JWTRefreshTTLDuration(); got != 7*24*time.Hour {
		t.Errorf("invalid refresh ttl should fall back to 168h, got %v", got)
	}
}

// 统一配置：从 app/server 子目录启动时也能发现仓库根的 deploy/.env，
// 这样本地开发与容器部署共用同一份配置，无需再维护 app/server/.env。
func TestFindRepoDeployEnvFindsRepoRoot(t *testing.T) {
	dir := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })

	// 构造 <tmp>/deploy/.env 与 <tmp>/app/server 工作目录
	if err := os.MkdirAll(filepath.Join(dir, "deploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "deploy", ".env"), []byte("JWT_KEY=from-deploy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(dir, "app", "server")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(workDir); err != nil {
		t.Fatal(err)
	}

	found := findRepoDeployEnv()
	if len(found) != 1 {
		t.Fatalf("findRepoDeployEnv = %v, want 1 entry", found)
	}
	if !strings.HasSuffix(found[0], filepath.Join("deploy", ".env")) {
		t.Fatalf("found %q, want deploy/.env", found[0])
	}
}

// GOSPEAK_ENV_FILE 显式指定的文件优先级最高。
func TestLoadEnvFilesHonorsExplicitFile(t *testing.T) {
	dir := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	explicit := filepath.Join(dir, "custom.env")
	if err := os.WriteFile(explicit, []byte("JWT_KEY=from-explicit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOSPEAK_ENV_FILE", explicit)
	_ = os.Unsetenv("JWT_KEY")

	LoadEnvFiles("dev")
	if got := os.Getenv("JWT_KEY"); got != "from-explicit" {
		t.Fatalf("JWT_KEY = %q, want from-explicit", got)
	}
}
