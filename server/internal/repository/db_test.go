package repository

import (
	"os"
	"path/filepath"
	"testing"

	"GOSpeak/internal/config"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestSQLiteLocalDSN(t *testing.T) {
	cases := []struct {
		name, base, journal, want string
	}{
		{
			name:    "plain path",
			base:    "db/app.db",
			journal: "DELETE",
			want:    "file:db/app.db?_pragma=busy_timeout(10000)&_pragma=journal_mode(DELETE)&_pragma=foreign_keys(1)",
		},
		{
			name:    "file prefix",
			base:    "file:/tmp/libsql.db",
			journal: "WAL",
			want:    "file:/tmp/libsql.db?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)",
		},
		{
			name:    "file prefix with query",
			base:    "file:/tmp/libsql.db?cache=shared",
			journal: "DELETE",
			want:    "file:/tmp/libsql.db?cache=shared&_pragma=busy_timeout(10000)&_pragma=journal_mode(DELETE)&_pragma=foreign_keys(1)",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := sqliteLocalDSN(tt.base, tt.journal); got != tt.want {
				t.Fatalf("sqliteLocalDSN(%q, %q) = %q, want %q", tt.base, tt.journal, got, tt.want)
			}
		})
	}
}

func TestConnectSQLiteLocalFileWithDBDSN(t *testing.T) {
	path := filepath.Join(t.TempDir(), "libsql-local.db")
	cfg := &config.Config{
		DBType: "SQLite",
		DBDSN:  "file:" + path,
	}
	db, err := connectSQLite(cfg)
	if err != nil {
		t.Fatalf("connectSQLite local DB_DSN: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite conn: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := db.Exec("CREATE TABLE probe (id INTEGER PRIMARY KEY, name TEXT)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}
	if err := db.Exec("INSERT INTO probe (name) VALUES (?)", "libsql").Error; err != nil {
		t.Fatalf("insert: %v", err)
	}
	var name string
	if err := db.Raw("SELECT name FROM probe LIMIT 1").Scan(&name).Error; err != nil {
		t.Fatalf("query: %v", err)
	}
	if name != "libsql" {
		t.Fatalf("name = %q, want libsql", name)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected db file %s: %v", path, err)
	}
}

func TestConnectSQLiteTursoDialectorLocalFile(t *testing.T) {
	cfg := &config.Config{
		DBType: "SQLite",
		// IsTurso 走 libsql dialector；这里喂 file: URL 做本地冒烟，无需真实 Turso 端点。
		TursoDatabaseURL: "file:" + filepath.Join(t.TempDir(), "turso-local.db"),
	}
	db, err := connectSQLite(cfg)
	if err != nil {
		t.Fatalf("connectSQLite turso: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite conn: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := db.Exec("CREATE TABLE probe (id INTEGER PRIMARY KEY, name TEXT)").Error; err != nil {
		t.Fatalf("create table via libsql dialector: %v", err)
	}
	if err := db.Exec("INSERT INTO probe (name) VALUES (?)", "turso").Error; err != nil {
		t.Fatalf("insert via libsql dialector: %v", err)
	}
	var name string
	if err := db.Raw("SELECT name FROM probe LIMIT 1").Scan(&name).Error; err != nil {
		t.Fatalf("query via libsql dialector: %v", err)
	}
	if name != "turso" {
		t.Fatalf("name = %q, want turso", name)
	}
}

func TestInitDBTursoAutoMigrate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "turso-migrate.db")
	cfg := &config.Config{
		DBType:           "SQLite",
		TursoDatabaseURL: "file:" + path,
	}
	db, err := InitDB(cfg)
	if err != nil {
		t.Fatalf("InitDB turso: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite conn: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	var count int64
	if err := db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?", "table", "users").Scan(&count).Error; err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	if count == 0 {
		t.Fatal("expected AutoMigrate to create users table via libsql dialector")
	}
	if !db.Migrator().HasTable("users") {
		t.Fatal("expected users table to exist after AutoMigrate")
	}
}

// TestInitDB_SchemaVersionGate 验证 PRAGMA user_version 门控：
// 首次启动（user_version=0）跑完整迁移并写回版本号；已到版本号时后续启动整套跳过；
// 版本号归零（旧库）则重跑并补回缺失结构。
func TestInitDB_SchemaVersionGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "version-gate.db")
	cfg := &config.Config{DBType: "SQLite", DBDSN: "file:" + path}
	db, err := InitDB(cfg)
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	var version int
	if err := db.Raw("PRAGMA user_version").Scan(&version).Error; err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != currentSchemaVersion(startupMigrations) {
		t.Fatalf("user_version after first InitDB = %d, want %d", version, currentSchemaVersion(startupMigrations))
	}

	// 删掉一张 AutoMigrate 会建的表，模拟「迁移没跑」：版本号已到位时应被跳过。
	if err := db.Exec("DROP TABLE announcement_reads").Error; err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if err := runStartupMigrations(db, SQLite); err != nil {
		t.Fatalf("gated run: %v", err)
	}
	if db.Migrator().HasTable("announcement_reads") {
		t.Fatal("migrations must be skipped when user_version >= currentSchemaVersion(startupMigrations)")
	}

	// 版本号归零模拟升级前旧库：重跑迁移补回表，并重新写回版本号。
	if err := db.Exec("PRAGMA user_version = 0").Error; err != nil {
		t.Fatalf("reset user_version: %v", err)
	}
	if err := runStartupMigrations(db, SQLite); err != nil {
		t.Fatalf("legacy run: %v", err)
	}
	if !db.Migrator().HasTable("announcement_reads") {
		t.Fatal("legacy DB (user_version=0) must run migrations")
	}
	if err := db.Raw("PRAGMA user_version").Scan(&version).Error; err != nil {
		t.Fatalf("read user_version after legacy run: %v", err)
	}
	if version != currentSchemaVersion(startupMigrations) {
		t.Fatalf("user_version after legacy run = %d, want %d", version, currentSchemaVersion(startupMigrations))
	}
}

// TestRunStartupMigrations_SchemaVersionGate 验证版本化注册表只执行待应用步骤，
// 并在全部成功后把 user_version 推进到注册表最高版本。
func TestRunStartupMigrations_SchemaVersionGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry-gate.db")
	db, err := gorm.Open(sqlite.Open("file:"+path), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	var applied []int
	steps := []startupMigration{
		{Version: 1, Name: "first", Run: func(*gorm.DB, DatabaseEnum) error {
			applied = append(applied, 1)
			return nil
		}},
		{Version: 2, Name: "second", Run: func(*gorm.DB, DatabaseEnum) error {
			applied = append(applied, 2)
			return nil
		}},
	}

	if err := runStartupMigrationsWith(db, SQLite, steps); err != nil {
		t.Fatalf("first run: %v", err)
	}
	assertVersion := func(want int) {
		t.Helper()
		var got int
		if err := db.Raw("PRAGMA user_version").Scan(&got).Error; err != nil {
			t.Fatalf("read user_version: %v", err)
		}
		if got != want {
			t.Fatalf("user_version = %d, want %d", got, want)
		}
	}
	assertVersion(2)
	if len(applied) != 2 || applied[0] != 1 || applied[1] != 2 {
		t.Fatalf("first run applied = %v, want [1 2]", applied)
	}

	// 已到版本 2：全部跳过。
	applied = nil
	if err := runStartupMigrationsWith(db, SQLite, steps); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if len(applied) != 0 {
		t.Fatalf("second run applied = %v, want none", applied)
	}

	// 只到版本 1（模拟旧库）：只跑 v2 增量步骤。
	if err := db.Exec("PRAGMA user_version = 1").Error; err != nil {
		t.Fatalf("set user_version: %v", err)
	}
	applied = nil
	if err := runStartupMigrationsWith(db, SQLite, steps); err != nil {
		t.Fatalf("incremental run: %v", err)
	}
	if len(applied) != 1 || applied[0] != 2 {
		t.Fatalf("incremental run applied = %v, want [2]", applied)
	}
	assertVersion(2)
}

// TestRunStartupMigrations_FailureDoesNotAdvanceVersion 验证步骤失败时不推进版本号，
// 下次启动仍会从失败版本重跑。
func TestRunStartupMigrations_FailureDoesNotAdvanceVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry-fail.db")
	db, err := gorm.Open(sqlite.Open("file:"+path), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	fail := true
	steps := []startupMigration{
		{Version: 1, Name: "first", Run: func(*gorm.DB, DatabaseEnum) error { return nil }},
		{Version: 2, Name: "second", Run: func(*gorm.DB, DatabaseEnum) error {
			if fail {
				return os.ErrInvalid
			}
			return nil
		}},
	}
	if err := runStartupMigrationsWith(db, SQLite, steps); err == nil {
		t.Fatal("expected failure on v2")
	}
	var version int
	if err := db.Raw("PRAGMA user_version").Scan(&version).Error; err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != 0 {
		t.Fatalf("user_version after failure = %d, want 0", version)
	}

	fail = false
	if err := runStartupMigrationsWith(db, SQLite, steps); err != nil {
		t.Fatalf("retry after failure: %v", err)
	}
	if err := db.Raw("PRAGMA user_version").Scan(&version).Error; err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != 2 {
		t.Fatalf("user_version after retry = %d, want 2", version)
	}
}

// TestValidateStartupMigrations 验证注册表版本必须从 1 开始严格递增。
func TestValidateStartupMigrations(t *testing.T) {
	noop := func(*gorm.DB, DatabaseEnum) error { return nil }
	cases := []struct {
		name    string
		steps   []startupMigration
		wantErr bool
	}{
		{name: "empty ok", steps: nil, wantErr: false},
		{name: "sequential ok", steps: []startupMigration{{Version: 1, Name: "a", Run: noop}, {Version: 2, Name: "b", Run: noop}}},
		{name: "must start at 1", steps: []startupMigration{{Version: 2, Name: "a", Run: noop}}, wantErr: true},
		{name: "no gap", steps: []startupMigration{{Version: 1, Name: "a", Run: noop}, {Version: 3, Name: "c", Run: noop}}, wantErr: true},
		{name: "no duplicate", steps: []startupMigration{{Version: 1, Name: "a", Run: noop}, {Version: 1, Name: "b", Run: noop}}, wantErr: true},
		{name: "name required", steps: []startupMigration{{Version: 1, Run: noop}}, wantErr: true},
		{name: "run required", steps: []startupMigration{{Version: 1, Name: "a"}}, wantErr: true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			err := validateStartupMigrations(tt.steps)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateStartupMigrations() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
