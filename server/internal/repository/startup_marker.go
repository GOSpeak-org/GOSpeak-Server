package repository

import (
	"errors"

	"GOSpeak/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GetStartupMarker 读取启动种子指纹；未记录时返回 ""（不是错误）。
func GetStartupMarker(db *gorm.DB, key string) (string, error) {
	var marker model.StartupMarker
	err := db.Where("marker_key = ?", key).First(&marker).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return marker.Value, nil
}

// SetStartupMarker 写入或更新启动种子指纹（跨 SQLite/PostgreSQL/MySQL 的 upsert）。
func SetStartupMarker(db *gorm.DB, key, value string) error {
	marker := model.StartupMarker{Key: key, Value: value}
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "marker_key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
	}).Create(&marker).Error
}
