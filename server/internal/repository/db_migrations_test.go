package repository

import (
	"strings"
	"testing"
	"time"

	"GOSpeak/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func openCriticalMigrationTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	// :memory: 每个连接一个独立数据库；限制单连接，事务内外的读写才能看到同一份数据。
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	return db
}

func seedLegacySFUConfig(t *testing.T, db *gorm.DB, host, key, secret string) {
	t.Helper()
	if err := db.Exec(`CREATE TABLE sfu_configs (
		id integer PRIMARY KEY AUTOINCREMENT,
		livekit_host text,
		livekit_key text,
		livekit_secret text,
		created_at datetime,
		updated_at datetime
	)`).Error; err != nil {
		t.Fatalf("create legacy sfu_configs: %v", err)
	}
	if err := db.Exec(
		`INSERT INTO sfu_configs (livekit_host, livekit_key, livekit_secret, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?)`,
		host, key, secret, time.Now().Add(-24*time.Hour), time.Now().Add(-time.Hour),
	).Error; err != nil {
		t.Fatalf("seed legacy sfu_configs: %v", err)
	}
}

// TestMigrateOldSFUConfig_PreservesLiveKitCredentials 复现审查缺陷：
// 旧实现直接 DropTable 会静默丢掉管理后台保存的 LiveKit host/key/secret。
func TestMigrateOldSFUConfig_PreservesLiveKitCredentials(t *testing.T) {
	db := openCriticalMigrationTestDB(t)
	seedLegacySFUConfig(t, db, "livekit.example.com", "lk-key-123", "lk-secret-456")

	if err := migrateOldSFUConfig(db); err != nil {
		t.Fatalf("migrateOldSFUConfig: %v", err)
	}

	var cfg model.SFUConfig
	if err := db.Where("provider = ?", "livekit").First(&cfg).Error; err != nil {
		t.Fatalf("load migrated livekit config: %v", err)
	}
	if cfg.LiveKitHost != "livekit.example.com" || cfg.LiveKitKey != "lk-key-123" || cfg.LiveKitSecret != "lk-secret-456" {
		t.Fatalf("LiveKit credentials lost in migration: host=%q key=%q secret=%q",
			cfg.LiveKitHost, cfg.LiveKitKey, cfg.LiveKitSecret)
	}

	var pkColumn string
	if err := db.Raw("SELECT name FROM pragma_table_info(?) WHERE pk = 1", "sfu_configs").Scan(&pkColumn).Error; err != nil {
		t.Fatalf("inspect new primary key: %v", err)
	}
	if pkColumn != "provider" {
		t.Fatalf("sfu_configs primary key = %q, want provider", pkColumn)
	}
	if db.Migrator().HasColumn("sfu_configs", "id") {
		t.Fatal("legacy id column must be gone after migration")
	}

	// 幂等：第二次执行无副作用，且不会重复插入配置行。
	if err := migrateOldSFUConfig(db); err != nil {
		t.Fatalf("second migrateOldSFUConfig: %v", err)
	}
	var count int64
	if err := db.Model(&model.SFUConfig{}).Count(&count).Error; err != nil {
		t.Fatalf("count sfu configs: %v", err)
	}
	if count != 1 {
		t.Fatalf("sfu_configs rows after second run = %d, want 1", count)
	}
}

// TestMigrateOldSFUConfig_NewSchemaIsNoOp 新库已是 provider 主键，迁移必须完全不动数据。
func TestMigrateOldSFUConfig_NewSchemaIsNoOp(t *testing.T) {
	db := openCriticalMigrationTestDB(t)
	if err := db.AutoMigrate(&model.SFUConfig{}); err != nil {
		t.Fatalf("migrate new schema: %v", err)
	}
	cfg := &model.SFUConfig{Provider: "livekit", LiveKitHost: "new-host", LiveKitKey: "new-key", LiveKitSecret: "new-secret"}
	if err := db.Create(cfg).Error; err != nil {
		t.Fatalf("seed new config: %v", err)
	}

	if err := migrateOldSFUConfig(db); err != nil {
		t.Fatalf("migrateOldSFUConfig on new schema: %v", err)
	}
	var got model.SFUConfig
	if err := db.Where("provider = ?", "livekit").First(&got).Error; err != nil {
		t.Fatalf("load config: %v", err)
	}
	if got.LiveKitHost != "new-host" || got.LiveKitKey != "new-key" || got.LiveKitSecret != "new-secret" {
		t.Fatalf("new-schema config mutated: %+v", got)
	}
}

// migrateDomainCUID2TestModels 覆盖所有引用域 UUID 的表。
func migrateDomainCUID2TestModels() []any {
	return []any{
		&model.Domain{},
		&model.DomainMember{},
		&model.Room{},
		&model.DomainRole{},
		&model.DomainRolePermission{},
		&model.DomainRoomGroup{},
		&model.DomainRoomLayout{},
		&model.UserDomainLayoutItem{},
		&model.DomainJoinRequest{},
		&model.DomainInvite{},
		&model.DomainInviteRedemption{},
		&model.Announcement{},
	}
}

func seedDomainCUID2References(t *testing.T, db *gorm.DB, legacyUUID, cuidUUID string) {
	t.Helper()
	records := []any{
		&model.Domain{Name: "legacy", UUID: legacyUUID},
		&model.Domain{Name: "already-cuid2", UUID: cuidUUID},
		&model.DomainMember{DomainUUID: legacyUUID, UserUUID: "user-1", RoleName: "member"},
		&model.DomainMember{DomainUUID: cuidUUID, UserUUID: "user-2", RoleName: "member"},
		&model.Room{Name: "legacy-room", DomainUUID: legacyUUID},
		&model.DomainRole{DomainUUID: legacyUUID, Name: "custom"},
		&model.DomainRolePermission{DomainUUID: legacyUUID, RoleName: "custom", PermissionCode: "room:read"},
		&model.DomainRoomGroup{DomainUUID: legacyUUID, Name: "group-1"},
		&model.DomainRoomLayout{DomainUUID: legacyUUID, UngroupedPosition: 1},
		&model.UserDomainLayoutItem{UserUUID: "user-1", DomainUUID: legacyUUID},
		&model.DomainJoinRequest{DomainUUID: legacyUUID, UserUUID: "user-3"},
		&model.DomainInvite{DomainUUID: legacyUUID, Code: "invite-code-1"},
		&model.DomainInviteRedemption{DomainUUID: legacyUUID, Code: "invite-code-1"},
		&model.Announcement{ScopeType: model.AnnouncementScopeDomain, ScopeID: legacyUUID, Title: "domain announcement", Content: "body"},
		&model.Announcement{ScopeType: model.AnnouncementScopePlatform, ScopeID: legacyUUID, Title: "platform announcement", Content: "body"},
	}
	for _, rec := range records {
		if err := db.Create(rec).Error; err != nil {
			t.Fatalf("seed %T: %v", rec, err)
		}
	}
}

// TestMigrateDomainCUID2_MigratesAllReferencingTables 覆盖多表引用与二次执行幂等。
func TestMigrateDomainCUID2_MigratesAllReferencingTables(t *testing.T) {
	db := openCriticalMigrationTestDB(t)
	if err := db.AutoMigrate(migrateDomainCUID2TestModels()...); err != nil {
		t.Fatalf("migrate models: %v", err)
	}
	const legacyUUID = "11111111-2222-3333-4444-555555555555"
	const cuidUUID = "clx1234567890abcdef"
	seedDomainCUID2References(t, db, legacyUUID, cuidUUID)

	if err := migrateDomainCUID2(db); err != nil {
		t.Fatalf("migrateDomainCUID2: %v", err)
	}

	var migrated model.Domain
	if err := db.Where("name = ?", "legacy").First(&migrated).Error; err != nil {
		t.Fatalf("load migrated domain: %v", err)
	}
	if migrated.UUID == legacyUUID || strings.Contains(migrated.UUID, "-") {
		t.Fatalf("legacy domain uuid not migrated to cuid2: %q", migrated.UUID)
	}
	next := migrated.UUID

	refs := []struct{ table, column string }{
		{table: "domain_members", column: "domain_uuid"},
		{table: "room", column: "domain_uuid"},
		{table: "domain_roles", column: "domain_uuid"},
		{table: "domain_role_permissions", column: "domain_uuid"},
		{table: "domain_room_groups", column: "domain_uuid"},
		{table: "domain_room_layouts", column: "domain_uuid"},
		{table: "user_domain_layout_items", column: "domain_uuid"},
		{table: "domain_join_requests", column: "domain_uuid"},
		{table: "domain_invites", column: "domain_uuid"},
		{table: "domain_invite_redemptions", column: "domain_uuid"},
	}
	for _, ref := range refs {
		assertColumnCount(t, db, ref.table, ref.column, next, 1)
		assertColumnCount(t, db, ref.table, ref.column, legacyUUID, 0)
	}
	assertColumnCount(t, db, "announcements", "scope_id", next, 1)
	assertColumnCount(t, db, "announcements", "scope_id", legacyUUID, 1) // platform 公告的 scope_id 不应被改

	var platform model.Announcement
	if err := db.Where("title = ?", "platform announcement").First(&platform).Error; err != nil {
		t.Fatalf("load platform announcement: %v", err)
	}
	if platform.ScopeID != legacyUUID {
		t.Fatalf("platform announcement scope_id changed to %q, want %q", platform.ScopeID, legacyUUID)
	}
	var untouched model.Domain
	if err := db.Where("name = ?", "already-cuid2").First(&untouched).Error; err != nil {
		t.Fatalf("load cuid2 domain: %v", err)
	}
	if untouched.UUID != cuidUUID {
		t.Fatalf("existing cuid2 domain uuid changed: %q", untouched.UUID)
	}
	assertColumnCount(t, db, "domain_members", "domain_uuid", cuidUUID, 1)

	// 幂等：第二次执行不改写已迁移的 cuid2，引用计数保持不变。
	if err := migrateDomainCUID2(db); err != nil {
		t.Fatalf("second migrateDomainCUID2: %v", err)
	}
	var reloaded model.Domain
	if err := db.Where("name = ?", "legacy").First(&reloaded).Error; err != nil {
		t.Fatalf("reload domain: %v", err)
	}
	if reloaded.UUID != next {
		t.Fatalf("second migration changed uuid from %q to %q", next, reloaded.UUID)
	}
	for _, ref := range refs {
		assertColumnCount(t, db, ref.table, ref.column, next, 1)
	}
}

// TestMigrateDomainCUID2_RollsBackOnReferencingTableFailure 证明引用表更新失败时
// domains.uuid 与其他已更新表一起回滚，不会留下半迁移状态。
func TestMigrateDomainCUID2_RollsBackOnReferencingTableFailure(t *testing.T) {
	db := openCriticalMigrationTestDB(t)
	if err := db.AutoMigrate(migrateDomainCUID2TestModels()...); err != nil {
		t.Fatalf("migrate models: %v", err)
	}
	const legacyUUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	seedDomainCUID2References(t, db, legacyUUID, "clx1234567890abcdef")
	if err := db.Exec(`CREATE TRIGGER fail_announcement_update BEFORE UPDATE ON announcements
		BEGIN SELECT RAISE(ABORT, 'announcement update blocked'); END`).Error; err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}

	if err := migrateDomainCUID2(db); err == nil {
		t.Fatal("expected migration to fail when a referencing table update fails")
	}

	var domain model.Domain
	if err := db.Where("name = ?", "legacy").First(&domain).Error; err != nil {
		t.Fatalf("load domain: %v", err)
	}
	if domain.UUID != legacyUUID {
		t.Fatalf("domains.uuid must roll back to %q, got %q", legacyUUID, domain.UUID)
	}
	assertColumnCount(t, db, "domain_members", "domain_uuid", legacyUUID, 1)
}
