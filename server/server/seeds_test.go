package server

import (
	"path/filepath"
	"testing"

	"GOSpeak/internal/config"
	"GOSpeak/internal/model"
	"GOSpeak/internal/repository"
	"GOSpeak/internal/service/room"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func newSeedTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+filepath.Join(t.TempDir(), "seed.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&model.Role{},
		&model.User{},
		&model.Permission{},
		&model.RolePermission{},
		&model.Domain{},
		&model.Room{},
		&model.DomainMember{},
		&model.DomainRole{},
		&model.DomainRolePermission{},
		&model.SFUConfig{},
		&model.SFUActiveProvider{},
		&model.StartupMarker{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

// TestSeedControlPlane_FingerprintGate 验证声明式种子按定义指纹门控：
// 首次启动写入权限/域默认数据与指纹；定义未变时重启跳过（不会重新授予被收回的默认权限）；
// 清除指纹后（模拟定义变化或升级）重新同步并补回缺失数据。
func TestSeedControlPlane_FingerprintGate(t *testing.T) {
	db := newSeedTestDB(t)
	roleRepo := repository.NewRoleRepository(db)
	userRepo := repository.NewUserRepository(db)
	permRepo := repository.NewPermissionRepository(db)
	sfuSvc := room.NewSFUConfigService(repository.NewSFUConfigRepository(db), &config.Config{SFUProvider: "livekit"})

	run := func() {
		t.Helper()
		if err := seedControlPlane(db, roleRepo, userRepo, permRepo, sfuSvc); err != nil {
			t.Fatalf("seedControlPlane: %v", err)
		}
	}
	run()

	// 首次启动：管理员、默认角色、默认权限、默认域与两枚种子指纹都存在。
	admin, err := userRepo.GetByName("admin")
	if err != nil || admin == nil {
		t.Fatalf("admin not seeded: %v", err)
	}
	originalHash := admin.Password
	var permCount int64
	if err := db.Model(&model.Permission{}).Count(&permCount).Error; err != nil {
		t.Fatalf("count permissions: %v", err)
	}
	if permCount != int64(len(model.DefaultPermissions)) {
		t.Fatalf("permissions = %d, want %d", permCount, len(model.DefaultPermissions))
	}
	for _, key := range []string{permissionSeedMarkerKey, domainSeedMarkerKey} {
		got, err := repository.GetStartupMarker(db, key)
		if err != nil || got == "" {
			t.Fatalf("marker %s = %q (err %v), want non-empty", key, got, err)
		}
	}

	// 模拟管理员在运行时收回了某个默认权限：定义未变时重启不应重新授予。
	var removed model.RolePermission
	if err := db.Where("role_name = ?", "admin").First(&removed).Error; err != nil {
		t.Fatalf("find admin role permission: %v", err)
	}
	if err := db.Delete(&removed).Error; err != nil {
		t.Fatalf("delete role permission: %v", err)
	}

	run()
	var count int64
	whereRemoved := db.Model(&model.RolePermission{}).
		Where("role_name = ? AND permission_id = ?", removed.RoleName, removed.PermissionID)
	if err := whereRemoved.Count(&count).Error; err != nil {
		t.Fatalf("count removed role permission: %v", err)
	}
	if count != 0 {
		t.Fatal("restart must not re-grant role permission while seed fingerprint is unchanged")
	}
	again, err := userRepo.GetByName("admin")
	if err != nil || again == nil {
		t.Fatalf("reload admin: %v", err)
	}
	if again.Password != originalHash {
		t.Fatal("existing admin password hash must not be regenerated on restart")
	}

	// 清除权限种子指纹（模拟种子定义变化/升级）：重新同步并补回缺失权限。
	if err := db.Where("marker_key = ?", permissionSeedMarkerKey).Delete(&model.StartupMarker{}).Error; err != nil {
		t.Fatalf("delete permission marker: %v", err)
	}
	run()
	if err := db.Model(&model.RolePermission{}).
		Where("role_name = ? AND permission_id = ?", removed.RoleName, removed.PermissionID).
		Count(&count).Error; err != nil {
		t.Fatalf("count restored role permission: %v", err)
	}
	if count != 1 {
		t.Fatal("missing default role permission must be restored when seed fingerprint changes")
	}
}

func TestSeedFingerprints_Stable(t *testing.T) {
	if a, b := permissionSeedFingerprint(), permissionSeedFingerprint(); a != b || a == "" {
		t.Fatalf("permissionSeedFingerprint not stable: %q vs %q", a, b)
	}
	if a, b := domainSeedFingerprint(), domainSeedFingerprint(); a != b || a == "" {
		t.Fatalf("domainSeedFingerprint not stable: %q vs %q", a, b)
	}
}
