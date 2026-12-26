package server

import (
	"GOSpeak/internal/logger"
	"GOSpeak/internal/repository"
	"GOSpeak/internal/service/room"

	"gorm.io/gorm"
)

// seedControlPlane 执行启动写面初始化：种子、迁移回填。
// 必须在构造依赖策略表的 service（permSvc / domainSvc）之前调用，
// 否则其 Casbin enforcer 会加载到空策略。
//
// 每次启动必须执行的部分：角色缓存加载（seedRoles）、管理员查询（seedAdminUser）、
// SFU env 同步（SyncFromEnv）。声明式种子（默认权限/角色映射、默认域与域角色回填）
// 按定义指纹门控，定义未变化时跳过，避免远程数据库每次启动重放数百次查询。
func seedControlPlane(
	db *gorm.DB,
	roleRepo *repository.RoleRepository,
	userRepo *repository.UserRepository,
	permRepo *repository.PermissionRepository,
	sfuConfigSvc *room.SFUConfigService,
) error {
	seedRoles(roleRepo)
	adminUUID := seedAdminUser(userRepo)

	if adminUUID != "" {
		runSeedTask(db, "默认域/域角色", domainSeedMarkerKey, domainSeedFingerprint(), func() error {
			var firstErr error
			if err := repository.EnsureDefaultDomain(db, adminUUID); err != nil {
				logger.WithComponent("Seed").Warnf("同步默认语音域失败: %v", err)
				firstErr = err
			}
			if err := repository.BackfillDomainRoleDefaults(db); err != nil {
				logger.WithComponent("Seed").Warnf("存量域系统角色回填失败: %v", err)
				if firstErr == nil {
					firstErr = err
				}
			}
			return firstErr
		})
	} else {
		logger.WithComponent("Seed").Warn("管理员用户不可用，跳过默认域/域角色种子同步")
	}

	runSeedTask(db, "默认权限/角色映射", permissionSeedMarkerKey, permissionSeedFingerprint(), func() error {
		return seedPermissions(permRepo)
	})

	if err := sfuConfigSvc.SyncFromEnv(); err != nil {
		return err
	}
	return nil
}
