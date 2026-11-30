package repository

import (
	"strings"
	"testing"
	"time"

	"GOSpeak/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func openIndexMigrationTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	return db
}

// legacyDomainMembersTable 造出旧库形态：domain_members 只有非唯一复合索引，且已有重复成员。
func legacyDomainMembersTable(t *testing.T, db *gorm.DB) {
	t.Helper()
	stmts := []string{
		"CREATE TABLE domain_members (id integer PRIMARY KEY AUTOINCREMENT, domain_uuid text NOT NULL, user_uuid text NOT NULL, nickname text, role_name text DEFAULT 'member', joined_at datetime)",
		"CREATE INDEX idx_domain_member ON domain_members (domain_uuid, user_uuid)",
		"INSERT INTO domain_members (domain_uuid, user_uuid, nickname) VALUES ('domain-1', 'user-1', 'first')",
		"INSERT INTO domain_members (domain_uuid, user_uuid, nickname) VALUES ('domain-1', 'user-1', 'duplicate')",
		"INSERT INTO domain_members (domain_uuid, user_uuid, nickname) VALUES ('domain-1', 'user-2', 'other-user')",
		"INSERT INTO domain_members (domain_uuid, user_uuid, nickname) VALUES ('domain-2', 'user-1', 'other-domain')",
	}
	for _, stmt := range stmts {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
}

// TestMigrateDomainMemberUniqueIndex_DedupesLegacyRows 覆盖「有重复成员时迁移成功且只剩一行」。
func TestMigrateDomainMemberUniqueIndex_DedupesLegacyRows(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	legacyDomainMembersTable(t, db)

	exists, unique, err := indexState(db, "domain_members", domainMemberUniqueIndexName)
	if err != nil {
		t.Fatalf("indexState before: %v", err)
	}
	if !exists || unique {
		t.Fatalf("setup: exists=%v unique=%v, want existing non-unique index", exists, unique)
	}

	if err := migrateDomainMemberUniqueIndex(db); err != nil {
		t.Fatalf("migrateDomainMemberUniqueIndex: %v", err)
	}

	var rows []model.DomainMember
	if err := db.Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("list members: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3 after dedupe (%+v)", len(rows), rows)
	}
	if rows[0].ID != 1 || rows[0].Nickname != "first" {
		t.Fatalf("dedupe must keep the earliest row, got %+v", rows[0])
	}
	pairs := map[string]bool{}
	for _, row := range rows {
		pairs[row.DomainUUID+"/"+row.UserUUID] = true
	}
	for _, want := range []string{"domain-1/user-1", "domain-1/user-2", "domain-2/user-1"} {
		if !pairs[want] {
			t.Fatalf("dedupe removed a legitimate member %q: %+v", want, rows)
		}
	}

	exists, unique, err = indexState(db, "domain_members", domainMemberUniqueIndexName)
	if err != nil {
		t.Fatalf("indexState after: %v", err)
	}
	if !exists || !unique {
		t.Fatalf("index after migration: exists=%v unique=%v, want unique", exists, unique)
	}

	// 唯一索引必须真正生效：再插重复成员被数据库拒绝。
	if err := db.Exec("INSERT INTO domain_members (domain_uuid, user_uuid) VALUES ('domain-1', 'user-1')").Error; err == nil {
		t.Fatal("duplicate (domain_uuid, user_uuid) insert must be rejected by the unique index")
	}
}

// TestUpgradeSequence_LegacyDuplicatesSurviveAutoMigrate 回归「升级顺序」这个坑：
// GORM 在 AutoMigrate 里看到模型上的 uniqueIndex，会直接 CREATE UNIQUE INDEX；
// 若存量库还有重复成员，AutoMigrate 会失败、启动直接中断。
// 因此 autoMigrate 必须先跑本迁移（去重 + DROP 旧非唯一索引 + 建唯一索引）再 AutoMigrate。
func TestUpgradeSequence_LegacyDuplicatesSurviveAutoMigrate(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	legacyDomainMembersTable(t, db)

	if err := migrateDomainMemberUniqueIndex(db); err != nil {
		t.Fatalf("pre-automigrate migration: %v", err)
	}
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		t.Fatalf("AutoMigrate after dedupe must succeed: %v", err)
	}

	var count int64
	if err := db.Table("domain_members").Count(&count).Error; err != nil {
		t.Fatalf("count members: %v", err)
	}
	if count != 3 {
		t.Fatalf("members = %d, want 3 after dedupe", count)
	}
	exists, unique, err := indexState(db, "domain_members", domainMemberUniqueIndexName)
	if err != nil {
		t.Fatalf("indexState: %v", err)
	}
	if !exists || !unique {
		t.Fatalf("index after upgrade: exists=%v unique=%v, want unique", exists, unique)
	}
}

// TestMigrateDomainMemberUniqueIndex_Idempotent 覆盖「索引已存在时重复执行不报错」
// 以及「新建库（GORM 已按 uniqueIndex 建索引）上执行迁移」两种情况。
func TestMigrateDomainMemberUniqueIndex_Idempotent(t *testing.T) {
	legacy := openIndexMigrationTestDB(t)
	legacyDomainMembersTable(t, legacy)
	for i := 0; i < 3; i++ {
		if err := migrateDomainMemberUniqueIndex(legacy); err != nil {
			t.Fatalf("legacy run %d: %v", i, err)
		}
	}

	fresh := openIndexMigrationTestDB(t)
	if err := fresh.AutoMigrate(&model.DomainMember{}); err != nil {
		t.Fatalf("automigrate fresh: %v", err)
	}
	for i := 0; i < 3; i++ {
		if err := migrateDomainMemberUniqueIndex(fresh); err != nil {
			t.Fatalf("fresh run %d: %v", i, err)
		}
	}

	// 模型标签已改为 uniqueIndex：GORM 建出来的索引直接拒绝重复插入。
	if err := fresh.Create(&model.DomainMember{DomainUUID: "d-1", UserUUID: "u-1"}).Error; err != nil {
		t.Fatalf("first create: %v", err)
	}
	if err := fresh.Create(&model.DomainMember{DomainUUID: "d-1", UserUUID: "u-1"}).Error; err == nil {
		t.Fatal("model uniqueIndex must reject duplicate member insert")
	}
	// 同一用户在不同域、不同用户在同一域都必须允许。
	if err := fresh.Create(&model.DomainMember{DomainUUID: "d-2", UserUUID: "u-1"}).Error; err != nil {
		t.Fatalf("different domain must be allowed: %v", err)
	}

	// 空库（表未建）时迁移直接返回，不报错。
	empty := openIndexMigrationTestDB(t)
	if err := migrateDomainMemberUniqueIndex(empty); err != nil {
		t.Fatalf("empty db: %v", err)
	}
}

// TestMigrateConversationActivityIndex_SQLite 覆盖表达式索引：可执行、幂等、顺序正确。
func TestMigrateConversationActivityIndex_SQLite(t *testing.T) {
	db := openIndexMigrationTestDB(t)
	if err := db.AutoMigrate(&model.ConversationParticipant{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}

	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	older := base.Add(20 * time.Minute)
	newer := base.Add(30 * time.Minute)
	rows := []model.ConversationParticipant{
		// 无 last_message_at：活动时间取 created_at（base+10min）。
		{ConversationID: "conv-oldest", IdentityA: "a", IdentityB: "alice", CreatedAt: base.Add(10 * time.Minute)},
		// 有 last_message_at：活动时间取 last_message_at。
		{ConversationID: "conv-middle", IdentityA: "a", IdentityB: "alice", CreatedAt: base, LastMessageAt: &older},
		{ConversationID: "conv-newest", IdentityA: "a", IdentityB: "alice", CreatedAt: base, LastMessageAt: &newer},
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatalf("seed conversation %s: %v", rows[i].ConversationID, err)
		}
	}

	if err := migrateConversationActivityIndex(db); err != nil {
		t.Fatalf("migrateConversationActivityIndex: %v", err)
	}
	// 重复执行不报错。
	for i := 0; i < 2; i++ {
		if err := migrateConversationActivityIndex(db); err != nil {
			t.Fatalf("idempotent run %d: %v", i, err)
		}
	}

	exists, _, err := indexState(db, "conversation_participants", conversationActivityIndexName)
	if err != nil {
		t.Fatalf("indexState: %v", err)
	}
	if !exists {
		t.Fatalf("index %s not created", conversationActivityIndexName)
	}
	var ddl string
	if err := db.Raw("SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?", conversationActivityIndexName).Scan(&ddl).Error; err != nil {
		t.Fatalf("read index ddl: %v", err)
	}
	if !strings.Contains(strings.ToUpper(ddl), "COALESCE") {
		t.Fatalf("index must be built on COALESCE(...), got %q", ddl)
	}

	repo := NewConversationRepository(db)
	list, err := repo.ListByIdentity("alice", 10)
	if err != nil {
		t.Fatalf("ListByIdentity: %v", err)
	}
	wantOrder := []string{"conv-newest", "conv-middle", "conv-oldest"}
	if len(list) != len(wantOrder) {
		t.Fatalf("ListByIdentity rows = %d, want %d", len(list), len(wantOrder))
	}
	for i, want := range wantOrder {
		if list[i].ConversationID != want {
			t.Fatalf("ListByIdentity[%d] = %q, want %q (order by COALESCE DESC)", i, list[i].ConversationID, want)
		}
	}

	page1, hasMore, err := repo.ListByIdentityCursor("alice", "", 2)
	if err != nil {
		t.Fatalf("ListByIdentityCursor page1: %v", err)
	}
	if !hasMore || len(page1) != 2 || page1[0].ConversationID != "conv-newest" || page1[1].ConversationID != "conv-middle" {
		t.Fatalf("unexpected page1: hasMore=%v rows=%v", hasMore, page1)
	}
	page2, hasMore2, err := repo.ListByIdentityCursor("alice", page1[1].ConversationID, 2)
	if err != nil {
		t.Fatalf("ListByIdentityCursor page2: %v", err)
	}
	if hasMore2 || len(page2) != 1 || page2[0].ConversationID != "conv-oldest" {
		t.Fatalf("unexpected page2: hasMore=%v rows=%v", hasMore2, page2)
	}

	// 空库/缺表时迁移不报错。
	empty := openIndexMigrationTestDB(t)
	if err := migrateConversationActivityIndex(empty); err != nil {
		t.Fatalf("empty db: %v", err)
	}
}
