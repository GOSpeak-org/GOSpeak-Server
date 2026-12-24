package model

import (
	"GOSpeak/internal/permcode"
	"time"
)

type Permission struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	Code        string    `gorm:"uniqueIndex;size:64" json:"code"`
	Name        string    `gorm:"size:64" json:"name"`
	Description string    `gorm:"size:255" json:"description"`
	CreatedAt   time.Time `json:"created_at"`
}

func (Permission) TableName() string {
	return "permissions"
}

// 所有可用权限定义
const (
	PermRoomCreate = permcode.PermRoomCreate
	PermRoomRead   = permcode.PermRoomRead
	PermRoomUpdate = permcode.PermRoomUpdate
	PermRoomDelete = permcode.PermRoomDelete

	PermDomainCreate           = permcode.PermDomainCreate
	PermDomainRead             = permcode.PermDomainRead
	PermDomainManage           = permcode.PermDomainManage
	PermDomainDelete           = permcode.PermDomainDelete
	PermDomainInvite           = permcode.PermDomainInvite
	PermDomainInviteManage     = permcode.PermDomainInviteManage
	PermDomainMemberReview     = permcode.PermDomainMemberReview
	PermDomainKick             = permcode.PermDomainKick
	PermDomainRoleManage       = permcode.PermDomainRoleManage
	PermDomainRoomLayoutManage = permcode.PermDomainRoomLayoutManage

	PermUserRead   = permcode.PermUserRead
	PermUserUpdate = permcode.PermUserUpdate
	PermUserDelete = permcode.PermUserDelete

	PermRoleRead   = permcode.PermRoleRead
	PermRoleManage = permcode.PermRoleManage

	PermSignalKick = permcode.PermSignalKick
	PermMuteManage = permcode.PermMuteManage
	PermSFUManage  = permcode.PermSFUManage

	PermEmailConfigRead   = permcode.PermEmailConfigRead
	PermEmailConfigManage = permcode.PermEmailConfigManage

	PermStorageRead   = permcode.PermStorageRead
	PermStorageManage = permcode.PermStorageManage
	PermStorageDelete = permcode.PermStorageDelete

	PermOAuthRead   = permcode.PermOAuthRead
	PermOAuthManage = permcode.PermOAuthManage

	PermMessageSend         = permcode.PermMessageSend
	PermMessageRead         = permcode.PermMessageRead
	PermMessageDeleteOthers = permcode.PermMessageDeleteOthers

	PermAnnouncementRead   = permcode.PermAnnouncementRead
	PermAnnouncementManage = permcode.PermAnnouncementManage

	PermAuditRead = permcode.PermAuditRead
)

// DefaultPermissions 种子权限列表
var DefaultPermissions = []Permission{
	{Code: PermRoomCreate, Name: "创建房间", Description: "创建新的语音房间"},
	{Code: PermRoomRead, Name: "查看房间", Description: "查看房间列表和详情"},
	{Code: PermRoomUpdate, Name: "编辑房间", Description: "修改房间名称、人数上限等"},
	{Code: PermRoomDelete, Name: "删除房间", Description: "删除房间"},

	{Code: PermDomainCreate, Name: "创建域", Description: "创建新的语音域"},
	{Code: PermDomainRead, Name: "查看域", Description: "查看语音域详情、列表和成员"},
	{Code: PermDomainManage, Name: "管理域", Description: "修改语音域设置"},
	{Code: PermDomainDelete, Name: "删除域", Description: "删除语音域"},
	{Code: PermDomainInvite, Name: "管理邀请码", Description: "生成和管理语音域邀请码"},
	{Code: PermDomainInviteManage, Name: "管理邀请码", Description: "创建、禁用邀请码并查看使用记录"},
	{Code: PermDomainMemberReview, Name: "审核加入申请", Description: "审批或拒绝域加入申请"},
	{Code: PermDomainKick, Name: "踢出域成员", Description: "将成员移出语音域"},
	{Code: PermDomainRoleManage, Name: "管理域角色", Description: "管理语音域内角色和权限"},
	{Code: PermDomainRoomLayoutManage, Name: "管理房间分组与排序", Description: "配置域内房间的分组与排序"},

	{Code: PermUserRead, Name: "查看用户", Description: "查看用户列表和详情"},
	{Code: PermUserUpdate, Name: "编辑用户", Description: "修改用户信息"},
	{Code: PermUserDelete, Name: "删除用户", Description: "删除用户账号"},

	{Code: PermRoleRead, Name: "查看角色", Description: "查看角色列表"},
	{Code: PermRoleManage, Name: "管理角色", Description: "创建、删除角色和分配权限"},

	{Code: PermSignalKick, Name: "踢出房间", Description: "将用户从语音房间中踢出"},
	{Code: PermMuteManage, Name: "管理禁言", Description: "对用户进行全局禁言/取消禁言/查看禁言列表"},
	{Code: PermSFUManage, Name: "管理 SFU", Description: "查看和修改 SFU 提供商配置"},

	{Code: PermEmailConfigRead, Name: "查看邮件配置", Description: "查看 SMTP 邮件服务器配置"},
	{Code: PermEmailConfigManage, Name: "管理邮件配置", Description: "修改 SMTP 邮件服务器配置"},

	{Code: PermStorageRead, Name: "查看存储配置", Description: "查看对象存储配置"},
	{Code: PermStorageManage, Name: "管理存储配置", Description: "修改对象存储配置"},
	{Code: PermStorageDelete, Name: "删除存储对象", Description: "删除对象存储中的文件"},

	{Code: PermOAuthRead, Name: "查看 OAuth 配置", Description: "查看第三方/自建 OAuth 登录提供商配置"},
	{Code: PermOAuthManage, Name: "管理 OAuth 配置", Description: "创建、修改、删除 OAuth 登录提供商"},

	{Code: PermMessageSend, Name: "发送消息", Description: "在文字房间发送消息"},
	{Code: PermMessageRead, Name: "查看消息", Description: "查看文字房间历史消息"},
	{Code: PermMessageDeleteOthers, Name: "删除他人消息", Description: "删除其他用户的消息"},

	{Code: PermAnnouncementRead, Name: "查看公告", Description: "查看系统公告列表与未读数"},
	{Code: PermAnnouncementManage, Name: "管理公告", Description: "创建、编辑、删除系统公告"},

	// 需手工授予：只登记定义使 SyncRolePermissions 可校验通过，不放进 DefaultRolePermissions。
	{Code: PermAuditRead, Name: "查看审计日志", Description: "查询平台操作审计日志"},
}

// RolePermission 角色-权限关联表
type RolePermission struct {
	ID           uint   `gorm:"primaryKey" json:"id"`
	RoleName     string `gorm:"index;size:32" json:"role_name"`
	PermissionID uint   `gorm:"index" json:"permission_id"`
}

func (RolePermission) TableName() string {
	return "role_permissions"
}

// DefaultRolePermissions 默认角色权限映射
var DefaultRolePermissions = map[string][]string{
	"admin": {
		PermRoomCreate, PermRoomRead, PermRoomUpdate, PermRoomDelete,
		PermUserRead, PermUserUpdate, PermUserDelete,
		PermRoleRead, PermRoleManage,
		PermSignalKick,
		PermMuteManage, PermSFUManage,
		PermDomainCreate, PermDomainRead, PermDomainManage, PermDomainDelete,
		PermDomainInvite, PermDomainInviteManage, PermDomainMemberReview, PermDomainKick, PermDomainRoleManage,
		PermDomainRoomLayoutManage,
		PermEmailConfigRead, PermEmailConfigManage,
		PermStorageRead, PermStorageManage, PermStorageDelete,
		PermOAuthRead, PermOAuthManage,
		PermMessageSend, PermMessageRead, PermMessageDeleteOthers,
		PermAnnouncementRead, PermAnnouncementManage,
	},
	"user": {
		PermRoomCreate, PermRoomRead,
		// PermDomainCreate 默认不授予普通用户：新建域属于管理动作，仅默认
		// 授予 admin，需要时由管理员在角色管理里显式授予。
		// PermUserRead / PermRoleRead 属于平台后台只读权限：授予普通用户会让
		// 侧栏「管理」入口与用户/角色管理页对所有人可见。仅 admin 持有。
		PermMessageSend, PermMessageRead,
		PermAnnouncementRead,
	},
	"ban": {},
}

// RevokedRolePermissions 曾经在默认角色权限里、现已收回的权限。
// 启动种子时按此名单从对应角色移除，保证存量库升级后与 DefaultRolePermissions 一致。
var RevokedRolePermissions = map[string][]string{
	"user": {PermDomainCreate},
}
