package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"GOSpeak/internal/config"
	"GOSpeak/internal/logger"
	"GOSpeak/internal/model"
	"GOSpeak/internal/repository"
	"GOSpeak/internal/service/account"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

const (
	// permissionSeedMarkerKey 记录默认权限/角色映射已同步到的定义指纹。
	permissionSeedMarkerKey = "control_plane.permissions.seed"
	// domainSeedMarkerKey 记录默认域与域角色默认定义已同步到的指纹。
	domainSeedMarkerKey = "control_plane.domains.seed"
)

func seedPermissions(permRepo *repository.PermissionRepository) error {
	var firstErr error
	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	// 种子权限定义
	for i := range model.DefaultPermissions {
		if err := permRepo.CreateIfNotExists(&model.DefaultPermissions[i]); err != nil {
			logger.WithComponent("Seed").Warnf("创建权限 %s 失败: %v", model.DefaultPermissions[i].Code, err)
			recordErr(err)
		}
	}

	// 种子角色-权限映射
	for roleName, codes := range model.DefaultRolePermissions {
		if err := permRepo.EnsureRolePermissions(roleName, codes); err != nil {
			logger.WithComponent("Seed").Warnf("同步角色 %s 权限失败: %v", roleName, err)
			recordErr(err)
		}
	}

	// 收回默认角色里已下线的权限（只针对明确列出的角色+权限码，不影响其他自定义）。
	for roleName, codes := range model.RevokedRolePermissions {
		for _, code := range codes {
			if err := permRepo.RevokeRolePermission(roleName, code); err != nil {
				logger.WithComponent("Seed").Warnf("收回角色 %s 权限 %s 失败: %v", roleName, code, err)
				recordErr(err)
			}
		}
	}
	if firstErr == nil {
		logger.WithComponent("Seed").Info("权限系统初始化完成")
	}
	return firstErr
}

// permissionSeedFingerprint 计算默认权限与角色映射定义的稳定指纹。
// 只包含会被 seedPermissions 同步的字段（权限码、角色映射、下线回收），
// 定义未变即可跳过逐条查询；定义变化（发布新增/回收权限）时指纹变化并重放。
func permissionSeedFingerprint() string {
	h := sha256.New()
	codes := make([]string, 0, len(model.DefaultPermissions))
	for _, perm := range model.DefaultPermissions {
		codes = append(codes, perm.Code)
	}
	sort.Strings(codes)
	fmt.Fprintf(h, "permissions=%s\n", strings.Join(codes, ","))

	roles := make([]string, 0, len(model.DefaultRolePermissions))
	for role := range model.DefaultRolePermissions {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	for _, role := range roles {
		roleCodes := append([]string(nil), model.DefaultRolePermissions[role]...)
		sort.Strings(roleCodes)
		fmt.Fprintf(h, "role:%s=%s\n", role, strings.Join(roleCodes, ","))
	}

	revokedRoles := make([]string, 0, len(model.RevokedRolePermissions))
	for role := range model.RevokedRolePermissions {
		revokedRoles = append(revokedRoles, role)
	}
	sort.Strings(revokedRoles)
	for _, role := range revokedRoles {
		roleCodes := append([]string(nil), model.RevokedRolePermissions[role]...)
		sort.Strings(roleCodes)
		fmt.Fprintf(h, "revoked:%s=%s\n", role, strings.Join(roleCodes, ","))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// domainSeedFingerprint 计算域角色默认权限定义的稳定指纹。
func domainSeedFingerprint() string {
	h := sha256.New()
	roles := make([]string, 0, len(model.DefaultDomainRolePermissions))
	for role := range model.DefaultDomainRolePermissions {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	for _, role := range roles {
		codes := append([]string(nil), model.DefaultDomainRolePermissions[role]...)
		sort.Strings(codes)
		fmt.Fprintf(h, "domain-role:%s=%s\n", role, strings.Join(codes, ","))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// runSeedTask 按指纹门控执行声明式种子：数据库已记录同一指纹时跳过；
// 执行成功后才写入新指纹，失败留待下次启动重试（种子步骤本身幂等）。
// 标记表读写失败按未命中处理，不影响启动。
func runSeedTask(db *gorm.DB, name, key, fingerprint string, run func() error) {
	applied, err := repository.GetStartupMarker(db, key)
	if err != nil {
		logger.WithComponent("Seed").Warnf("读取 %s 种子标记失败，按未同步处理: %v", name, err)
	} else if applied == fingerprint {
		logger.WithComponent("Seed").Debugf("%s 种子定义未变化，跳过同步", name)
		return
	}
	if err := run(); err != nil {
		logger.WithComponent("Seed").Warnf("%s 种子同步未完成，下次启动重试: %v", name, err)
		return
	}
	if err := repository.SetStartupMarker(db, key, fingerprint); err != nil {
		logger.WithComponent("Seed").Warnf("写入 %s 种子标记失败: %v", name, err)
	}
}

func seedRoles(roleRepo *repository.RoleRepository) {
	for i := range model.DefaultRoles {
		if err := roleRepo.CreateIfNotExists(&model.DefaultRoles[i]); err != nil {
			logger.WithComponent("Seed").Warnf("创建角色 %s 失败: %v", model.DefaultRoles[i].Name, err)
		}
	}
	roles, err := roleRepo.List()
	if err != nil {
		logger.WithComponent("Seed").Errorf("加载角色列表失败: %v", err)
		return
	}
	model.LoadRoleCache(roles)
	logger.WithComponent("Seed").Infof("已加载 %d 个角色", len(roles))
}

func loadRoles(roleRepo *repository.RoleRepository) {
	roles, err := roleRepo.List()
	if err != nil {
		logger.WithComponent("Cluster").Warnf("load roles failed: %v", err)
		return
	}
	model.LoadRoleCache(roles)
	logger.WithComponent("Cluster").Debugf("loaded %d roles", len(roles))
}

func wsAllowedOrigins(cfg *config.Config) []string {
	if origins := cfg.WSAllowedOriginsList(); len(origins) > 0 {
		return origins
	}
	return []string{cfg.CORSOrigin}
}

func seedAdminUser(userRepo *repository.UserRepository) string {
	// 先查再算：已存在管理员时不要每次启动都做一次 bcrypt 哈希。
	if existing, _ := userRepo.GetByName("admin"); existing != nil {
		return existing.UUID
	}

	hashedPwd, err := bcrypt.GenerateFromPassword([]byte(account.DefaultAdminPassword), bcrypt.DefaultCost)
	if err != nil {
		logger.WithComponent("Seed").Errorf("生成密码哈希失败: %v", err)
		return ""
	}

	admin := &model.User{
		Name:        "admin",
		DisplayName: "管理员",
		Password:    string(hashedPwd),
		Role:        "admin",
	}
	if err := userRepo.Create(admin); err != nil {
		logger.WithComponent("Seed").Errorf("创建管理员用户失败: %v", err)
		return ""
	}
	logger.WithComponent("Seed").Infof("已创建管理员用户: admin / %s", account.DefaultAdminPassword)
	return admin.UUID
}

func init() {
	// 日志完整初始化在 StartGin 的 config 加载之后；此处仅做最小兜底
	gin.DisableConsoleColor()
}
