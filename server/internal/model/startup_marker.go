package model

import "time"

// StartupMarker 记录声明式启动种子的已应用指纹（如默认权限/域角色定义）。
// 种子定义未变化时跳过逐项同步，避免每次启动在远程数据库上重放大量 RTT。
type StartupMarker struct {
	Key       string    `gorm:"primaryKey;column:marker_key;size:64"`
	Value     string    `gorm:"size:128"`
	UpdatedAt time.Time `gorm:"autoUpdateTime"`
}

func (StartupMarker) TableName() string {
	return "startup_markers"
}
