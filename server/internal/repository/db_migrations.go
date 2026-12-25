package repository

import (
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	"fmt"
	"strings"
	"time"

	"github.com/nrednav/cuid2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// startupMigration 描述启动迁移序列（InitDB 期的建表/回填/数据清洗）中的一步。
//
// 序列一经发布即不可变：新增或修改启动迁移时，在 startupMigrations 末尾追加
// 新步骤并分配下一个版本号，不要改已有步骤的版本或内容——已经升级到该版本的库
// 不会重跑旧步骤。当前 schema 版本由注册表推导，不再手工维护常量。
type startupMigration struct {
	Version int
	Name    string
	Run     func(db *gorm.DB, dbType DatabaseEnum) error
}

// startupMigrations 是启动迁移的唯一序列，Version 必须从 1 开始严格递增。
var startupMigrations = []startupMigration{
	{Version: 1, Name: "baseline schema and backfills", Run: migrateBaselineSchema},
	{Version: 2, Name: "startup markers", Run: migrateStartupMarkersSchema},
}

// currentSchemaVersion 返回迁移注册表的最高版本；空注册表视为 0。
func currentSchemaVersion(steps []startupMigration) int {
	version := 0
	for _, step := range steps {
		if step.Version > version {
			version = step.Version
		}
	}
	return version
}

// validateStartupMigrations 保证注册表版本从 1 开始严格递增且步骤有名字/实现，
// 避免手工追加步骤时写错版本号导致静默跳过。
func validateStartupMigrations(steps []startupMigration) error {
	prev := 0
	for i, step := range steps {
		if step.Version != prev+1 {
			return fmt.Errorf("startup migration at index %d has version %d, want %d", i, step.Version, prev+1)
		}
		if step.Name == "" || step.Run == nil {
			return fmt.Errorf("startup migration v%d must have a name and run function", step.Version)
		}
		prev = step.Version
	}
	return nil
}

// runStartupMigrations 执行启动期 schema 迁移。
// SQLite 系只执行 user_version 之后的新步骤，全部成功后才写回注册表最高版本；
// 中途失败不会推进版本号，下次启动会从失败步骤重跑（各步本身幂等）。
// PostgreSQL/MySQL 不认 PRAGMA user_version，仍每次执行全部步骤（幂等）。
func runStartupMigrations(db *gorm.DB, dbType DatabaseEnum) error {
	return runStartupMigrationsWith(db, dbType, startupMigrations)
}

func runStartupMigrationsWith(db *gorm.DB, dbType DatabaseEnum, steps []startupMigration) error {
	if err := validateStartupMigrations(steps); err != nil {
		return err
	}
	if len(steps) == 0 {
		return nil
	}
	targetVersion := currentSchemaVersion(steps)

	version, gated, err := readSchemaUserVersion(db, dbType)
	if err != nil {
		return err
	}
	if gated && version >= targetVersion {
		return nil
	}

	for _, step := range steps {
		if gated && step.Version <= version {
			continue
		}
		if err := step.Run(db, dbType); err != nil {
			return fmt.Errorf("startup migration v%d (%s): %w", step.Version, step.Name, err)
		}
	}

	if !gated {
		return nil
	}
	return writeSchemaUserVersion(db, targetVersion)
}

// migrateBaselineSchema 是 v1 基线：建表/索引/历史上所有一次性回填与清洗。
// 后续增量迁移请追加为新版本步骤，不要再往这里塞东西。
func migrateBaselineSchema(db *gorm.DB, dbType DatabaseEnum) error {
	if err := migrateOldSFUConfig(db); err != nil {
		return err
	}
	if err := migrateStorageConfigSchema(db); err != nil {
		return err
	}
	if err := migrateBotTokensSchema(db); err != nil {
		return err
	}
	if err := migrateEmailVerificationCodesSchema(db); err != nil {
		return err
	}

	if err := autoMigrate(db); err != nil {
		return err
	}

	if err := migrateUserSearchIndexes(db, dbType); err != nil {
		return err
	}
	if err := migrateMessageAuthorUUID(db); err != nil {
		return err
	}

	if err := migrateDomainCUID2(db); err != nil {
		return err
	}

	if err := migrateRoomPasswords(db); err != nil {
		return err
	}

	if err := migrateVoiceRoomLimit(db); err != nil {
		return err
	}

	return nil
}

// migrateStartupMarkersSchema 是 v2 增量：创建启动期声明式种子的版本标记表。
// 种子内容变化时由 server 层写入新 fingerprint，避免每次启动重放全部权限/域角色回填。
func migrateStartupMarkersSchema(db *gorm.DB, _ DatabaseEnum) error {
	return db.AutoMigrate(&model.StartupMarker{})
}

// readSchemaUserVersion 读取 SQLite 的 PRAGMA user_version。
// 第二个返回值表示该类型数据库是否支持版本门控（仅 SQLite 系为 true）。
// 全新库与升级前的存量库 user_version 都是 0：前者需要建表，后者需要一次性跑完
// 全部幂等迁移，之后才会写上注册表当前版本。
func readSchemaUserVersion(db *gorm.DB, dbType DatabaseEnum) (int, bool, error) {
	if dbType != SQLite {
		return 0, false, nil
	}
	var version int
	if err := db.Raw("PRAGMA user_version").Scan(&version).Error; err != nil {
		return 0, false, fmt.Errorf("read schema user_version: %w", err)
	}
	return version, true, nil
}

func writeSchemaUserVersion(db *gorm.DB, version int) error {
	if err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", version)).Error; err != nil {
		return fmt.Errorf("write schema user_version: %w", err)
	}
	return nil
}

// migrateStorageConfigSchema 修复 storage_configs 上不安全的 GORM default。
// 旧模型把 allowed_types / path_prefix 写成 gorm default，逗号与斜杠会被
// glebarez migrator 截断，生成非法 CREATE TABLE ...__temp SQL 并 panic。
// 这里在 AutoMigrate 前把表重建为无危险 default 的干净结构，并保留已有数据。
func migrateStorageConfigSchema(db *gorm.DB) error {
	if !db.Migrator().HasTable("storage_configs") {
		return nil
	}

	var ddl string
	if err := db.Raw(
		"SELECT sql FROM sqlite_master WHERE type = ? AND name = ?",
		"table", "storage_configs",
	).Scan(&ddl).Error; err != nil || ddl == "" {
		// 非 SQLite 或无法读取 sqlite_master：跳过，交给 AutoMigrate。
		return nil
	}

	// 旧 default 或非 gorm 风格 DDL（无反引号列名）都会让 glebarez migrator 解析失败。
	needsRebuild := strings.Contains(ddl, "image/jpeg,image/png") ||
		strings.Contains(ddl, `DEFAULT "uploads/"`) ||
		strings.Contains(ddl, "DEFAULT 'uploads/'") ||
		strings.Contains(ddl, "allowed_types text DEFAULT") ||
		strings.Contains(ddl, "`allowed_types` text DEFAULT") ||
		!strings.Contains(ddl, "`provider_type`")
	if !needsRebuild {
		return nil
	}

	tx := db.Begin()
	if tx.Error != nil {
		return tx.Error
	}
	// 使用 glebarez/gORM 常见的反引号单行 DDL，避免 migrator 解析多行/无引号列名失败。
	if err := tx.Exec("CREATE TABLE `storage_configs__rebuild` (`id` integer PRIMARY KEY AUTOINCREMENT,`provider_type` text,`endpoint` text,`bucket` text,`region` text,`access_key` text,`secret_key` text,`public_base_url` text,`path_prefix` text,`max_file_size` integer,`allowed_types` text,`created_at` datetime,`updated_at` datetime)").Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("migrate storage_configs schema: create rebuild table: %w", err)
	}
	if err := tx.Exec(`INSERT INTO storage_configs__rebuild (
	id, provider_type, endpoint, bucket, region, access_key, secret_key,
	public_base_url, path_prefix, max_file_size, allowed_types, created_at, updated_at
)
SELECT
	id, provider_type, endpoint, bucket, region, access_key, secret_key,
	public_base_url, path_prefix, max_file_size, allowed_types, created_at, updated_at
FROM storage_configs`).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("migrate storage_configs schema: copy data: %w", err)
	}
	if err := tx.Exec(`DROP TABLE storage_configs`).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("migrate storage_configs schema: drop old table: %w", err)
	}
	if err := tx.Exec(`ALTER TABLE storage_configs__rebuild RENAME TO storage_configs`).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("migrate storage_configs schema: rename rebuild table: %w", err)
	}
	if err := tx.Commit().Error; err != nil {
		return fmt.Errorf("migrate storage_configs schema: commit: %w", err)
	}
	return nil
}

// migrateUserSearchIndexes 为 PostgreSQL 用户搜索列创建 trigram GIN 索引，
// 避免 List keyword 的 %kw% 模糊查询全表扫描；SQLite/MySQL 不做变更。
func migrateUserSearchIndexes(db *gorm.DB, dbType DatabaseEnum) error {
	if dbType != PostgreSQL {
		return nil
	}
	if err := db.Exec("CREATE EXTENSION IF NOT EXISTS pg_trgm").Error; err != nil {
		return fmt.Errorf("create pg_trgm extension: %w", err)
	}
	for _, idx := range []struct{ name, column string }{
		{"idx_users_name_trgm", "name"},
		{"idx_users_display_name_trgm", "display_name"},
		{"idx_users_email_trgm", "email"},
	} {
		if db.Migrator().HasIndex("users", idx.name) {
			continue
		}
		if err := db.Exec(fmt.Sprintf("CREATE INDEX %s ON users USING gin (%s gin_trgm_ops)", idx.name, idx.column)).Error; err != nil {
			return fmt.Errorf("create %s: %w", idx.name, err)
		}
	}
	return nil
}

// migrateOldSFUConfig handles migration from the old single-row sfu_configs
// table (id as PK) to the new per-provider schema (provider as PK).
// Detection uses PRAGMA table_info (SQLite) to check the primary key column.
func migrateOldSFUConfig(db *gorm.DB) error {
	if !db.Migrator().HasTable("sfu_configs") {
		return nil
	}
	var pkColumn string
	if err := db.Raw("SELECT name FROM pragma_table_info(?) WHERE pk = 1", "sfu_configs").Scan(&pkColumn).Error; err != nil {
		return nil
	}
	if pkColumn != "id" {
		return nil
	}

	type legacySFUConfig struct {
		LiveKitHost   string    `gorm:"column:livekit_host"`
		LiveKitKey    string    `gorm:"column:livekit_key"`
		LiveKitSecret string    `gorm:"column:livekit_secret"`
		CreatedAt     time.Time `gorm:"column:created_at"`
		UpdatedAt     time.Time `gorm:"column:updated_at"`
	}
	var legacy legacySFUConfig
	read := db.Raw("SELECT livekit_host, livekit_key, livekit_secret, created_at, updated_at FROM sfu_configs ORDER BY id LIMIT 1").Scan(&legacy)
	if read.Error != nil {
		return fmt.Errorf("migrate sfu_configs: read legacy row: %w", read.Error)
	}

	// 旧行必须先读进内存再重建表：直接 DropTable 会静默丢掉 LiveKit host/key/secret。
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Migrator().DropTable("sfu_configs"); err != nil {
			return fmt.Errorf("migrate sfu_configs: drop legacy table: %w", err)
		}
		if err := tx.AutoMigrate(&model.SFUConfig{}); err != nil {
			return fmt.Errorf("migrate sfu_configs: create provider table: %w", err)
		}
		if read.RowsAffected == 0 {
			return nil
		}
		cfg := model.SFUConfig{
			Provider:      "livekit",
			LiveKitHost:   legacy.LiveKitHost,
			LiveKitKey:    legacy.LiveKitKey,
			LiveKitSecret: legacy.LiveKitSecret,
			CreatedAt:     legacy.CreatedAt,
			UpdatedAt:     legacy.UpdatedAt,
		}
		if err := tx.Create(&cfg).Error; err != nil {
			return fmt.Errorf("migrate sfu_configs: backfill livekit row: %w", err)
		}
		return nil
	})
}

// migrateBotTokensSchema 修复 bot_tokens DDL 中的 glebarez/modernec 不兼容问题：
// 1) `permissions_json TEXT` 无反引号列名
// 2) `DEFAULT "user"` 双引号字面量（modernc 会误解析为标识符）
func migrateBotTokensSchema(db *gorm.DB) error {
	if !db.Migrator().HasTable("bot_tokens") {
		return nil
	}
	var ddl string
	if err := db.Raw(
		"SELECT sql FROM sqlite_master WHERE type = ? AND name = ?",
		"table", "bot_tokens",
	).Scan(&ddl).Error; err != nil || ddl == "" {
		return nil
	}
	// 无反引号列名 或 DEFAULT "xxx" 双引号字面量
	if !strings.Contains(ddl, "permissions_json TEXT") && !strings.Contains(ddl, `DEFAULT "user"`) {
		return nil
	}

	tx := db.Begin()
	if tx.Error != nil {
		return tx.Error
	}
	if err := tx.Exec(`CREATE TABLE "bot_tokens__rebuild" (` +
		"`id` integer PRIMARY KEY AUTOINCREMENT," +
		"`uuid` uuid," +
		"`name` text," +
		"`user_uuid` uuid," +
		"`role` text DEFAULT 'user'," +
		"`revoked` numeric DEFAULT false," +
		"`permissions` text," +
		"`expires_at` datetime," +
		"`created_at` datetime," +
		"`updated_at` datetime," +
		"`created_by` text," +
		"`last_used_at` datetime" +
		`)`).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("migrate bot_tokens: create rebuild table: %w", err)
	}
	if err := tx.Exec(`INSERT INTO "bot_tokens__rebuild" (
		id, uuid, name, user_uuid, role, revoked, permissions,
		expires_at, created_at, updated_at, created_by, last_used_at
	) SELECT
		id, uuid, name, user_uuid, role, revoked, permissions,
		expires_at, created_at, updated_at, created_by, last_used_at
	FROM bot_tokens`).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("migrate bot_tokens: copy data: %w", err)
	}
	if err := tx.Exec(`DROP TABLE bot_tokens`).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("migrate bot_tokens: drop old table: %w", err)
	}
	if err := tx.Exec(`ALTER TABLE "bot_tokens__rebuild" RENAME TO bot_tokens`).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("migrate bot_tokens: rename rebuild table: %w", err)
	}
	if err := tx.Commit().Error; err != nil {
		return fmt.Errorf("migrate bot_tokens: commit: %w", err)
	}
	return nil
}

// migrateEmailVerificationCodesSchema 清理 email_verification_codes 上历史残留的
// 无反引号索引 DDL（glebarez 解析多行/无反引号索引定义时会 panic）。
func migrateEmailVerificationCodesSchema(db *gorm.DB) error {
	if !db.Migrator().HasTable("email_verification_codes") {
		return nil
	}
	// 只查 SQLite 风格索引（glebarez 仅用于 SQLite）
	if db.Migrator().HasIndex("email_verification_codes", "idx_email_codes_email_scene_created") {
		if err := db.Migrator().DropIndex("email_verification_codes", "idx_email_codes_email_scene_created"); err != nil {
			// fallback: raw SQL
			if err2 := db.Exec(`DROP INDEX IF EXISTS idx_email_codes_email_scene_created`).Error; err2 != nil {
				return fmt.Errorf("migrate email_verification_codes: drop legacy index: %w", err2)
			}
		}
	}
	return nil
}

func migrateDomainCUID2(db *gorm.DB) error {
	type domainRow struct {
		ID   uint
		UUID string
	}
	// 所有引用域 UUID 的物理列；漏掉任何一张表都会留下孤儿引用。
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
	// 单事务：任何一张引用表更新失败都回滚 domains.uuid，避免半迁移状态。
	return db.Transaction(func(tx *gorm.DB) error {
		var rows []domainRow
		if err := tx.Table("domains").Select("id, uuid").Find(&rows).Error; err != nil {
			return fmt.Errorf("load domains for cuid migration: %w", err)
		}
		for _, row := range rows {
			if !strings.Contains(row.UUID, "-") {
				continue
			}
			next := cuid2.Generate()
			if err := tx.Table("domains").Where("id = ?", row.ID).Update("uuid", next).Error; err != nil {
				return fmt.Errorf("migrate domain id %d: %w", row.ID, err)
			}
			for _, ref := range refs {
				if err := tx.Table(ref.table).Where(ref.column+" = ?", row.UUID).Update(ref.column, next).Error; err != nil {
					return fmt.Errorf("migrate %s for %s: %w", ref.table, row.UUID, err)
				}
			}
			// announcements 以 scope_type=domain + scope_id 引用域，不可用 domain_uuid 列匹配。
			if err := tx.Table("announcements").
				Where("scope_type = ? AND scope_id = ?", model.AnnouncementScopeDomain, row.UUID).
				Update("scope_id", next).Error; err != nil {
				return fmt.Errorf("migrate announcements for %s: %w", row.UUID, err)
			}
		}
		return nil
	})
}

// migrateMuteUserUUID 把存量 mutes 表的数字用户外键回填为 UUID 字符串列，
// 然后删除已废弃的数字列与其唯一索引。幂等：列不存在时跳过。
func migrateMuteUserUUID(db *gorm.DB) error {
	if !db.Migrator().HasTable("mutes") {
		return nil
	}
	var drops []legacyColumnDrop
	if db.Migrator().HasColumn("mutes", "user_id") {
		if err := db.Exec(`UPDATE mutes SET user_uuid = (
			SELECT uuid FROM users WHERE users.id = mutes.user_id
		) WHERE user_uuid IS NULL OR user_uuid = ''`).Error; err != nil {
			return fmt.Errorf("migrate mutes user_uuid: %w", err)
		}
		drops = append(drops, legacyColumnDrop{table: "mutes", column: "user_id", indexes: []string{"idx_mutes_user_id"}})
	}
	if db.Migrator().HasColumn("mutes", "muter_id") {
		if err := db.Exec(`UPDATE mutes SET muter_uuid = (
			SELECT uuid FROM users WHERE users.id = mutes.muter_id
		) WHERE muter_uuid IS NULL OR muter_uuid = ''`).Error; err != nil {
			return fmt.Errorf("migrate mutes muter_uuid: %w", err)
		}
		drops = append(drops, legacyColumnDrop{table: "mutes", column: "muter_id"})
	}
	if len(drops) == 0 {
		return nil
	}
	return dropLegacyColumns(db, drops)
}

// migrateUserGroupUserUUID 把存量 user_groups 的数字用户外键回填为 UUID 字符串列，
// 然后删除已废弃的数字列与其唯一索引。幂等：列不存在时跳过。
func migrateUserGroupUserUUID(db *gorm.DB) error {
	if !db.Migrator().HasTable("user_groups") {
		return nil
	}
	if !db.Migrator().HasColumn("user_groups", "user_id") {
		return nil
	}
	if err := db.Exec(`UPDATE user_groups SET user_uuid = (
		SELECT uuid FROM users WHERE users.id = user_groups.user_id
	) WHERE user_uuid IS NULL OR user_uuid = ''`).Error; err != nil {
		return fmt.Errorf("migrate user_groups user_uuid: %w", err)
	}
	m := db.Migrator()
	if m.HasIndex(&model.UserGroup{}, "idx_user_group_name") {
		if err := m.DropIndex(&model.UserGroup{}, "idx_user_group_name"); err != nil {
			return fmt.Errorf("migrate user_groups: drop legacy index: %w", err)
		}
	}
	if err := dropLegacyColumns(db, []legacyColumnDrop{
		{table: "user_groups", column: "user_id"},
	}); err != nil {
		return err
	}
	if !m.HasIndex(&model.UserGroup{}, "idx_user_group_name") {
		if err := m.CreateIndex(&model.UserGroup{}, "idx_user_group_name"); err != nil {
			return fmt.Errorf("migrate user_groups: recreate index: %w", err)
		}
	}
	return nil
}

func migrationModels() []any {
	return []any{
		&model.Role{},
		&model.User{},
		&model.Room{},
		&model.DomainRoomGroup{},
		&model.DomainRoomLayout{},
		&model.UserGroup{},
		&model.OAuthProvider{},
		&model.OAuthAccount{},
		&model.EmailConfig{},
		&model.EmailVerificationCode{},
		&model.SFUConfig{},
		&model.SFUActiveProvider{},
		&model.Permission{},
		&model.RolePermission{},
		&model.Mute{},
		&model.StorageConfig{},
		&model.Message{},
		&model.MessageReaction{},
		&model.MessageMention{},
		&model.ConversationParticipant{},
		&model.Domain{},
		&model.DomainMember{},
		&model.UserDomainGroup{},
		&model.UserDomainLayoutItem{},
		&model.DomainRole{},
		&model.DomainRolePermission{},
		&model.DomainJoinRequest{},
		&model.AuditLog{},
		&model.DomainInvite{},
		&model.DomainInviteRedemption{},
		&model.Announcement{},
		&model.AnnouncementRead{},
		&model.PushToken{},
		&model.RoomReadCursor{},
		&model.StartupMarker{},
	}
}

func autoMigrate(db *gorm.DB) error {
	// domain_members 的 (domain_uuid, user_uuid) 要升级成唯一索引，必须先于 AutoMigrate：
	// GORM 在 AutoMigrate 里会直接 CREATE UNIQUE INDEX，存量重复数据会让启动直接失败，
	// 而 GORM 不会自己去重、也不会先 DROP 同名非唯一索引。
	if err := migrateDomainMemberUniqueIndex(db); err != nil {
		return err
	}
	// 存量重复 nonce 必须先去重，否则 AutoMigrate/建唯一索引会让启动失败。
	if err := migrateMessageNonceUniqueIndex(db); err != nil {
		return err
	}
	if err := db.AutoMigrate(migrationModels()...); err != nil {
		return err
	}
	// 新库在 AutoMigrate 建表后才能建出索引；旧库此时已是唯一索引，直接返回。
	if err := migrateMessageNonceUniqueIndex(db); err != nil {
		return err
	}
	// 新增 last_read_message_id 后回填存量游标，避免同刻二级比较把旧行当成空 id。
	if err := migrateRoomReadCursorLastReadMessageID(db); err != nil {
		return err
	}
	if err := dropLegacyGuestSchema(db); err != nil {
		return err
	}
	if err := dropLegacyConversationColumns(db); err != nil {
		return err
	}
	if err := migrateMuteUserUUID(db); err != nil {
		return err
	}
	if err := migrateUserGroupUserUUID(db); err != nil {
		return err
	}
	if err := migrateConversationQueryIndexes(db); err != nil {
		return err
	}
	// 会话活动表达式索引依赖 AutoMigrate 建好的表结构，放在调用链末尾。
	if err := migrateConversationActivityIndex(db); err != nil {
		return err
	}
	return nil
}

// migrateRoomReadCursorLastReadMessageID 回填存量游标行的 last_read_message_id。
// AutoMigrate 负责新增列，这里只补历史数据；多条空行重复执行结果一致。
func migrateRoomReadCursorLastReadMessageID(db *gorm.DB) error {
	if db == nil || !db.Migrator().HasTable("room_read_cursors") {
		return nil
	}
	if !db.Migrator().HasColumn(&model.RoomReadCursor{}, "last_read_message_id") {
		return nil
	}
	return db.Exec("UPDATE room_read_cursors SET last_read_message_id = last_read_message_uuid " +
		"WHERE last_read_message_id IS NULL OR last_read_message_id = ''").Error
}

// legacyColumnDrop 描述一次幂等删列：目标表、列名，以及引用该列的前置索引。
type legacyColumnDrop struct {
	table   string
	column  string
	indexes []string
}

// dropLegacyColumns 删除已从模型移除的列。
//
// 不使用 gorm.Migrator.DropColumn：SQLite 实现会 recreateTable 并按 Go 模型
// schema 反查该列对应的字段，而这些字段已从模型删除，反查返回 nil 会 panic。
// 这里直接用原生 ALTER TABLE ... DROP COLUMN。
//
// 必须先删引用该列的索引：SQLite 的 DROP COLUMN 在索引仍引用该列时报
// "error in index ... after drop column"。
//
// 幂等：表/列/索引不存在时静默跳过。
func dropLegacyColumns(db *gorm.DB, drops []legacyColumnDrop) error {
	for _, drop := range drops {
		if !db.Migrator().HasTable(drop.table) {
			continue
		}
		if !db.Migrator().HasColumn(drop.table, drop.column) {
			continue
		}
		for _, index := range drop.indexes {
			if err := db.Exec("DROP INDEX IF EXISTS " + quoteIdent(index)).Error; err != nil {
				return fmt.Errorf("drop index %s: %w", index, err)
			}
		}
		stmt := fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", quoteIdent(drop.table), quoteIdent(drop.column))
		if err := db.Exec(stmt).Error; err != nil {
			return fmt.Errorf("drop column %s.%s: %w", drop.table, drop.column, err)
		}
	}
	return nil
}

// dropLegacyGuestSchema 删除访客体系与旧邀请码列/表。
func dropLegacyGuestSchema(db *gorm.DB) error {
	if err := dropLegacyColumns(db, []legacyColumnDrop{
		{table: "domains", column: "allow_guest"},
		{table: "domains", column: "guest_can_listen"},
		{table: "domains", column: "guest_can_speak"},
		{table: "domains", column: "guest_can_message"},
		{table: "domains", column: "guest_limit"},
		{table: "domains", column: "invite_code", indexes: []string{"idx_domains_invite_code"}},
		{table: "users", column: "is_guest", indexes: []string{"idx_users_is_guest"}},
	}); err != nil {
		return err
	}

	if db.Migrator().HasTable("domain_guest_bans") {
		if err := db.Exec("DROP TABLE IF EXISTS " + quoteIdent("domain_guest_bans")).Error; err != nil {
			return fmt.Errorf("drop table domain_guest_bans: %w", err)
		}
	}
	return nil
}

// dropLegacyConversationColumns 删除会话参与者上已从模型移除的列。
func dropLegacyConversationColumns(db *gorm.DB) error {
	return dropLegacyColumns(db, []legacyColumnDrop{
		{table: "conversation_participants", column: "last_message_id"},
	})
}

// quoteIdent 用双引号包裹标识符，避免保留字与大小写问题。
func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// migrateConversationQueryIndexes 确保会话列表游标查询依赖的表与复合索引存在。
func migrateConversationQueryIndexes(db *gorm.DB) error {
	m := db.Migrator()
	if !m.HasTable("conversation_participants") {
		if err := m.CreateTable(&model.ConversationParticipant{}); err != nil {
			return err
		}
	}
	if !m.HasIndex("conversation_participants", "idx_conv_part_identity") {
		return db.Exec("CREATE INDEX idx_conv_part_identity ON conversation_participants (identity_a, identity_b)").Error
	}
	return nil
}

// migrateMessageAuthorUUID 为存量消息回填稳定的作者 UUID，改名后历史消息仍可被本人编辑/删除。
func migrateMessageAuthorUUID(db *gorm.DB) error {
	if !db.Migrator().HasColumn("messages", "author_uuid") {
		return nil
	}
	return db.Exec(`UPDATE messages SET author_uuid = (SELECT uuid FROM users WHERE users.name = messages.author_id) WHERE author_uuid = '' OR author_uuid IS NULL`).Error
}

// migrateRoomPasswords 将存量明文房间密码升级为 bcrypt 哈希。
func migrateRoomPasswords(db *gorm.DB) error {
	var rooms []model.Room
	if err := db.Find(&rooms).Error; err != nil {
		return err
	}
	for i := range rooms {
		if rooms[i].Password == "" || pkg.IsHashedPassword(rooms[i].Password) {
			continue
		}
		hash, err := pkg.HashPassword(rooms[i].Password)
		if err != nil {
			return err
		}
		if err := db.Model(&model.Room{}).Where("uuid = ?", rooms[i].UUID).Update("password", hash).Error; err != nil {
			return err
		}
	}
	return nil
}

// migrateVoiceRoomLimit 把存量语音房非法的 0/1 人数上限归一化为下限 2。
// 0 只对文字房表示“不限人数”，语音房展示为 0/0 会让人误以为房间不可用。
func migrateVoiceRoomLimit(db *gorm.DB) error {
	return db.Model(&model.Room{}).
		Where(clause.Neq{Column: "type", Value: model.RoomTypeText}).
		Where(clause.Lt{Column: "limit", Value: model.MinVoiceRoomLimit}).
		Update("limit", model.MinVoiceRoomLimit).Error
}

func EnsureDefaultDomain(db *gorm.DB, ownerUUID string) error {
	if ownerUUID == "" {
		return fmt.Errorf("default domain owner uuid is required")
	}
	return migrateDefaultDomain(db, ownerUUID)
}

// migrateDefaultDomain 创建默认 Domain、补齐 owner/成员；仅在首次创建默认 Domain 时，
// 将无归属的存量房间归入其中。
func migrateDefaultDomain(db *gorm.DB, ownerUUID string) error {
	var existing []model.Domain
	if err := db.Where("name = ?", "默认域").Find(&existing).Error; err != nil {
		return err
	}
	var defaultDomain *model.Domain
	if len(existing) > 0 {
		defaultDomain = &existing[0]
	}
	if defaultDomain == nil {
		var count int64
		if err := db.Model(&model.Domain{}).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return nil
		}
		defaultDomain = &model.Domain{
			Name: "默认域", Description: "系统默认语音域", IsPublic: true, OwnerUUID: ownerUUID,
		}
		if err := db.Create(defaultDomain).Error; err != nil {
			return err
		}
		// 仅在默认 Domain 首次创建时迁移平台房，避免重启后改变 domain_uuid="" 的语义。
		if err := db.Model(&model.Room{}).Where("domain_uuid = ?", "").
			Update("domain_uuid", defaultDomain.UUID).Error; err != nil {
			return err
		}
	} else if defaultDomain.OwnerUUID == "" {
		if err := db.Model(&model.Domain{}).Where("uuid = ?", defaultDomain.UUID).Update("owner_uuid", ownerUUID).Error; err != nil {
			return err
		}
		defaultDomain.OwnerUUID = ownerUUID
	}

	if !defaultDomain.IsPublic {
		if err := db.Model(&model.Domain{}).Where("uuid = ?", defaultDomain.UUID).Update("is_public", true).Error; err != nil {
			return err
		}
		defaultDomain.IsPublic = true
	}

	ownerUUIDForMember := defaultDomain.OwnerUUID
	if ownerUUIDForMember == "" {
		ownerUUIDForMember = ownerUUID
	}
	var member model.DomainMember
	err := db.Where("domain_uuid = ? AND user_uuid = ?", defaultDomain.UUID, ownerUUIDForMember).First(&member).Error
	if err == gorm.ErrRecordNotFound {
		member = model.DomainMember{DomainUUID: defaultDomain.UUID, UserUUID: ownerUUIDForMember, RoleName: "owner"}
		if err := db.Create(&member).Error; err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if member.RoleName != "owner" {
		if err := db.Model(&model.DomainMember{}).Where("domain_uuid = ? AND user_uuid = ?", defaultDomain.UUID, ownerUUIDForMember).Update("role_name", "owner").Error; err != nil {
			return err
		}
	}

	if err := SeedDefaultDomainRoles(db, defaultDomain.UUID); err != nil {
		return fmt.Errorf("seed default domain roles: %w", err)
	}
	return nil
}

// ─── 索引收尾迁移（第三批） ───

// dbDialect 返回小写的数据库方言名（sqlite / postgres / mysql）。
func dbDialect(db *gorm.DB) string {
	if db == nil || db.Dialector == nil {
		return ""
	}
	return strings.ToLower(db.Dialector.Name())
}

// indexState 跨方言探测索引：是否存在、是否唯一。表名/索引名均为包内常量，不含用户输入。
func indexState(db *gorm.DB, table, index string) (bool, bool, error) {
	switch dbDialect(db) {
	case "sqlite":
		var rows []struct {
			Name   string
			Unique int
		}
		if err := db.Raw("SELECT name, [unique] FROM pragma_index_list(?)", table).Scan(&rows).Error; err != nil {
			return false, false, fmt.Errorf("inspect sqlite index %s on %s: %w", index, table, err)
		}
		for _, row := range rows {
			if row.Name == index {
				return true, row.Unique != 0, nil
			}
		}
		return false, false, nil
	case "postgres":
		var defs []string
		if err := db.Raw("SELECT indexdef FROM pg_indexes WHERE tablename = ? AND indexname = ?", table, index).Scan(&defs).Error; err != nil {
			return false, false, fmt.Errorf("inspect postgres index %s on %s: %w", index, table, err)
		}
		if len(defs) == 0 {
			return false, false, nil
		}
		return true, strings.Contains(strings.ToUpper(defs[0]), "UNIQUE INDEX"), nil
	case "mysql":
		var nonUnique []int
		if err := db.Raw("SELECT non_unique FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ? LIMIT 1", table, index).Scan(&nonUnique).Error; err != nil {
			return false, false, fmt.Errorf("inspect mysql index %s on %s: %w", index, table, err)
		}
		if len(nonUnique) == 0 {
			return false, false, nil
		}
		return true, nonUnique[0] == 0, nil
	}
	return false, false, fmt.Errorf("unsupported database dialect %q", dbDialect(db))
}

// dropIndexByName 删除索引（MySQL 需要 DROP INDEX <name> ON <table> 语法）。
func dropIndexByName(db *gorm.DB, table, index string) error {
	if dbDialect(db) == "mysql" {
		return db.Exec(fmt.Sprintf("DROP INDEX %s ON %s", index, table)).Error
	}
	return db.Exec(fmt.Sprintf("DROP INDEX %s", index)).Error
}

// dedupeDomainMembersSQL 删除每个 (domain_uuid, user_uuid) 除最早一行（最小 id）外的重复成员。
// 子查询外再套一层派生表，兼容 MySQL「DELETE 不能在同一张表的子查询里引用目标表」的限制。
const dedupeDomainMembersSQL = "DELETE FROM domain_members WHERE id NOT IN (" +
	"SELECT keep_id FROM (SELECT MIN(id) AS keep_id FROM domain_members GROUP BY domain_uuid, user_uuid) AS dedup)"

// domainMemberUniqueIndexName 与 model.DomainMember 上的 uniqueIndex 名称保持一致。
const domainMemberUniqueIndexName = "idx_domain_member"

// messageNonceUniqueIndexName 是 (room_uuid, author_uuid, client_nonce) 的唯一索引名。
// 作者维度是必须的：P0-2 允许不同用户在同一房间复用同一 nonce；
// 空 nonce 由条件/生成列排除，不参与唯一性，避免存量无 nonce 消息互相冲突。
const messageNonceUniqueIndexName = "idx_msg_room_author_nonce"

// dedupeMessageNoncesSQL 按 (room_uuid, author_uuid, client_nonce) 保留最早一行。
// 子查询外套派生表以兼容 MySQL。
const dedupeMessageNoncesSQL = "DELETE FROM messages WHERE client_nonce <> '' AND id NOT IN (" +
	"SELECT keep_id FROM (SELECT MIN(id) AS keep_id FROM messages WHERE client_nonce <> '' " +
	"GROUP BY room_uuid, author_uuid, client_nonce) AS dedup)"

// migrateMessageNonceUniqueIndex 为非空 client_nonce 建立作者级唯一索引。
// 升级前先去重，避免存量重复 nonce 让 AutoMigrate/启动失败；
// 新库在 AutoMigrate 之后再跑一次即可建出索引。
func migrateMessageNonceUniqueIndex(db *gorm.DB) error {
	if db == nil || !db.Migrator().HasTable("messages") {
		return nil
	}
	exists, unique, err := indexState(db, "messages", messageNonceUniqueIndexName)
	if err != nil {
		return fmt.Errorf("migrate messages nonce unique index: %w", err)
	}
	if exists && unique {
		return nil
	}
	if err := db.Exec(dedupeMessageNoncesSQL).Error; err != nil {
		return fmt.Errorf("migrate messages nonce unique index: dedupe rows: %w", err)
	}
	if exists {
		if err := dropIndexByName(db, "messages", messageNonceUniqueIndexName); err != nil {
			return fmt.Errorf("migrate messages nonce unique index: drop legacy index: %w", err)
		}
	}
	switch dbDialect(db) {
	case "sqlite", "postgres":
		stmt := "CREATE UNIQUE INDEX IF NOT EXISTS " + messageNonceUniqueIndexName +
			" ON messages (room_uuid, author_uuid, client_nonce) WHERE client_nonce <> ''"
		if err := db.Exec(stmt).Error; err != nil {
			return fmt.Errorf("migrate messages nonce unique index: create index: %w", err)
		}
	case "mysql":
		// MySQL 不支持部分索引；用生成列把空 nonce 归一成 NULL（唯一索引允许多个 NULL）。
		if !db.Migrator().HasColumn(&model.Message{}, "nonce_unique") {
			if err := db.Exec("ALTER TABLE messages ADD COLUMN nonce_unique varchar(64) " +
				"GENERATED ALWAYS AS (NULLIF(client_nonce, '')) STORED").Error; err != nil {
				return fmt.Errorf("migrate messages nonce unique index: add generated column: %w", err)
			}
		}
		stmt := "CREATE UNIQUE INDEX " + messageNonceUniqueIndexName +
			" ON messages (room_uuid, author_uuid, nonce_unique)"
		if err := db.Exec(stmt).Error; err != nil {
			return fmt.Errorf("migrate messages nonce unique index: create index: %w", err)
		}
	default:
		return fmt.Errorf("migrate messages nonce unique index: unsupported database dialect %q", dbDialect(db))
	}
	return nil
}

// migrateDomainMemberUniqueIndex 为存量库把 domain_members 的
// (domain_uuid, user_uuid) 普通索引升级为唯一索引。
//
// 幂等：先探测索引状态，已是唯一索引则直接返回（跑一次目录查询，不做 DML）；
// 否则按「保留最早一行」去重，再 DROP 同名非唯一索引（SQLite/PG/MySQL 都无法原地改唯一性），
// 最后创建唯一索引。任一步失败返回错误，由启动流程中止（不破坏既有数据：去重只删除重复行）。
func migrateDomainMemberUniqueIndex(db *gorm.DB) error {
	if db == nil || !db.Migrator().HasTable("domain_members") {
		return nil
	}
	exists, unique, err := indexState(db, "domain_members", domainMemberUniqueIndexName)
	if err != nil {
		return fmt.Errorf("migrate domain_members unique index: %w", err)
	}
	if exists && unique {
		return nil
	}
	if err := db.Exec(dedupeDomainMembersSQL).Error; err != nil {
		return fmt.Errorf("migrate domain_members unique index: dedupe rows: %w", err)
	}
	if exists {
		if err := dropIndexByName(db, "domain_members", domainMemberUniqueIndexName); err != nil {
			return fmt.Errorf("migrate domain_members unique index: drop legacy non-unique index: %w", err)
		}
	}
	if err := db.Exec("CREATE UNIQUE INDEX " + domainMemberUniqueIndexName + " ON domain_members (domain_uuid, user_uuid)").Error; err != nil {
		return fmt.Errorf("migrate domain_members unique index: create index: %w", err)
	}
	return nil
}

// conversationActivityIndexName 供会话列表按 COALESCE(last_message_at, created_at) 排序/翻页。
const conversationActivityIndexName = "idx_conv_part_activity"

// migrateConversationActivityIndex 为会话列表补表达式索引，避免「全表扫描 + 排序」。
//   - SQLite / PostgreSQL：表达式索引，按查询中的 COALESCE(...) DESC 排序；
//   - MySQL 8.0.13+：函数索引写法 ((COALESCE(...)))，函数键部分不支持 DESC（B-tree 反扫等效）。
//
// 幂等：索引已存在则跳过；方言不支持时返回错误而不是静默跳过。
func migrateConversationActivityIndex(db *gorm.DB) error {
	if db == nil || !db.Migrator().HasTable("conversation_participants") {
		return nil
	}
	exists, _, err := indexState(db, "conversation_participants", conversationActivityIndexName)
	if err != nil {
		return fmt.Errorf("migrate conversation activity index: %w", err)
	}
	if exists {
		return nil
	}
	var stmt string
	switch dbDialect(db) {
	case "sqlite", "postgres":
		stmt = "CREATE INDEX IF NOT EXISTS " + conversationActivityIndexName +
			" ON conversation_participants (COALESCE(last_message_at, created_at) DESC)"
	case "mysql":
		stmt = "CREATE INDEX " + conversationActivityIndexName +
			" ON conversation_participants ((COALESCE(last_message_at, created_at)))"
	default:
		return fmt.Errorf("migrate conversation activity index: unsupported database dialect %q", dbDialect(db))
	}
	if err := db.Exec(stmt).Error; err != nil {
		return fmt.Errorf("migrate conversation activity index: %w", err)
	}
	return nil
}
