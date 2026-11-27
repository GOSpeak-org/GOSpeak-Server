package repository

import (
	"errors"
	"strings"
	"testing"

	"GOSpeak/internal/config"
)

// TestInitDB_ConnectFailureReturnsErrorWithoutPassword 复现审查缺陷：
// InitDB 声明返回 error，却在连接/ping 失败时 panic。
// 修复后必须返回错误，且错误里带上 host 与库名、绝不包含口令。
func TestInitDB_ConnectFailureReturnsErrorWithoutPassword(t *testing.T) {
	cfg := &config.Config{
		DBType:     string(PostgreSQL),
		DBHost:     "127.0.0.1",
		DBPort:     "1", // 没有服务监听，连接会立即被拒绝
		DBUser:     "postgres",
		DBPassword: "s3cr3t-p@ss",
	}

	// 旧实现这里直接 panic；测试用普通调用即可证明不再 panic。
	db, err := InitDB(cfg)
	if db != nil {
		t.Fatalf("db must be nil when connect fails, got %v", db)
	}
	if err == nil {
		t.Fatal("InitDB must return an error instead of panicking")
	}

	msg := err.Error()
	if !strings.Contains(msg, "database connect failed") {
		t.Fatalf("error should describe the failing stage, got %q", msg)
	}
	if !strings.Contains(msg, "host=127.0.0.1") || !strings.Contains(msg, "db=myapp") {
		t.Fatalf("error should carry host/db context, got %q", msg)
	}
	if strings.Contains(msg, "s3cr3t-p@ss") {
		t.Fatalf("error must not leak DB password, got %q", msg)
	}

	var dbErr *dbInitError
	if !errors.As(err, &dbErr) {
		t.Fatalf("want *dbInitError for structured context, got %T", err)
	}
	if dbErr.Unwrap() == nil {
		t.Fatal("原始错误链必须保留（便于上层判断驱动错误）")
	}
}

func TestInitDB_NilAndUnsupportedConfig(t *testing.T) {
	if _, err := InitDB(nil); err == nil {
		t.Fatal("nil config must return error")
	}
	if _, err := InitDB(&config.Config{DBType: "Oracle"}); err == nil {
		t.Fatal("unsupported database type must return error")
	}
}

func TestDBTargetHasNoSecrets(t *testing.T) {
	pg := dbTarget(PostgreSQL, &config.Config{
		DBHost: "db.internal", DBPort: "6543", DBPassword: "topsecret",
	})
	if pg != "host=db.internal port=6543 db=myapp" {
		t.Fatalf("postgres target = %q", pg)
	}

	my := dbTarget(MySQL, &config.Config{DBHost: "db.internal", DBPassword: "topsecret"})
	if !strings.Contains(my, "port=3306") || strings.Contains(my, "topsecret") {
		t.Fatalf("mysql target = %q", my)
	}

	sqlite := dbTarget(SQLite, &config.Config{DBPath: "db/app.db"})
	if sqlite != "path=db/app.db" {
		t.Fatalf("sqlite target = %q", sqlite)
	}

	turso := dbTarget(SQLite, &config.Config{
		TursoDatabaseURL: "libsql://demo.turso.io",
		TursoAuthToken:   "turso-token-xyz",
	})
	if !strings.Contains(turso, "libsql://demo.turso.io") || strings.Contains(turso, "turso-token-xyz") {
		t.Fatalf("turso target = %q", turso)
	}
}

func TestRedactDBSecrets(t *testing.T) {
	cfg := &config.Config{DBPassword: "p@ss word", TursoAuthToken: "tok-abc/def"}

	cases := []struct {
		name        string
		in          string
		wantContain string
		wantAbsent  []string
	}{
		{
			name:        "known password echoed",
			in:          "connect failed: password=p@ss word",
			wantContain: "***",
			wantAbsent:  []string{"p@ss word"},
		},
		{
			name:        "dsn password parameter",
			in:          "postgres dsn password=hunter2&sslmode=disable",
			wantContain: "password=***",
			wantAbsent:  []string{"hunter2"},
		},
		{
			name:        "turso auth token",
			in:          "libsql://demo.turso.io?authToken=tok-abc/def",
			wantContain: "authToken=***",
			wantAbsent:  []string{"tok-abc/def"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := redactDBSecrets(c.in, cfg)
			if !strings.Contains(got, c.wantContain) {
				t.Fatalf("redacted %q missing %q", got, c.wantContain)
			}
			for _, secret := range c.wantAbsent {
				if strings.Contains(got, secret) {
					t.Fatalf("redacted %q still leaks %q", got, secret)
				}
			}
		})
	}
}
