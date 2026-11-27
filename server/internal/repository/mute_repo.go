package repository

import (
	"fmt"
	"time"

	"GOSpeak/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type MuteRepository struct {
	db *gorm.DB
}

func NewMuteRepository(db *gorm.DB) *MuteRepository {
	return &MuteRepository{db: db}
}

// Create 创建禁言记录（新记录覆盖旧记录：unique index on user_uuid）
func (r *MuteRepository) Create(mute *model.Mute) error {
	return r.db.Create(mute).Error
}

// GetByUserUUID 查询用户当前禁言记录
func (r *MuteRepository) GetByUserUUID(userUUID string) (*model.Mute, error) {
	ctx, cancel := repoTimeoutCtx()
	defer cancel()
	var mute model.Mute
	err := r.db.WithContext(ctx).Where("user_uuid = ?", userUUID).First(&mute).Error
	return &mute, err
}

// IsMutedBatch 按用户 UUID 批量查询生效禁言（permanent 或未过期）。
func (r *MuteRepository) IsMutedBatch(userUUIDs []string) (map[string]bool, error) {
	if len(userUUIDs) == 0 {
		return map[string]bool{}, nil
	}
	ctx, cancel := repoTimeoutCtx()
	defer cancel()
	now := time.Now()
	var rows []struct {
		UserUUID string
	}
	err := r.db.WithContext(ctx).Table("mutes").
		Select("user_uuid").
		Where("user_uuid IN ? AND (permanent = ? OR expires_at > ?)", userUUIDs, true, now).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(rows))
	for _, row := range rows {
		out[row.UserUUID] = true
	}
	return out, nil
}

// DeleteByUserUUID 删除用户禁言记录
func (r *MuteRepository) DeleteByUserUUID(userUUID string) error {
	result := r.db.Where("user_uuid = ?", userUUID).Delete(&model.Mute{})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// ListExpired 返回所有已过期禁言记录（expires_at <= now 且非永久禁言）
func (r *MuteRepository) ListExpired() ([]model.Mute, error) {
	var mutes []model.Mute
	err := r.db.Where("permanent = ? AND expires_at IS NOT NULL AND expires_at <= ?", false, time.Now()).Find(&mutes).Error
	return mutes, err
}

// DeleteExpired 删除所有已过期禁言记录（expires_at <= now 且非永久禁言）
func (r *MuteRepository) DeleteExpired() error {
	return r.db.Where("permanent = ? AND expires_at IS NOT NULL AND expires_at <= ?", false, time.Now()).Delete(&model.Mute{}).Error
}

// ListActive 查询所有生效禁言记录（未过期 + 永久禁言）
func (r *MuteRepository) ListActive() ([]model.Mute, error) {
	var mutes []model.Mute
	err := r.db.Where(
		"permanent = ? OR (expires_at IS NOT NULL AND expires_at > ?)",
		true, time.Now(),
	).Find(&mutes).Error
	return mutes, err
}

// Upsert 覆盖插入：单条 INSERT ... ON CONFLICT (user_uuid) DO UPDATE。
// 旧实现是「同一事务先删后插」：并发禁言同一用户时，两个事务都可能先删除（互相不可见）
// 再同时插入，第二个事务撞 mutes.user_uuid 唯一索引直接报错。
// 单语句 upsert 由数据库保证原子性，不再产生唯一键冲突。
func (r *MuteRepository) Upsert(mute *model.Mute) error {
	if mute == nil {
		return fmt.Errorf("mute is nil")
	}
	if err := r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_uuid"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"muter_uuid", "duration", "permanent", "expires_at", "reason", "updated_at",
		}),
	}).Create(mute).Error; err != nil {
		return err
	}
	// 命中冲突时各驱动回填主键的行为不一致（SQLite 会回填 rowid、部分驱动不回填），
	// 统一读回持久化的 id/uuid/created_at，保证调用方（响应里带 id/uuid）看到的
	// 记录与实际行一致。upsert 幂等，读回失败返回错误对调用方是安全的。
	var row model.Mute
	if err := r.db.Select("id", "uuid", "created_at").
		Where("user_uuid = ?", mute.UserUUID).Take(&row).Error; err != nil {
		return fmt.Errorf("reload mute after upsert: %w", err)
	}
	mute.ID = row.ID
	mute.UUID = row.UUID
	mute.CreatedAt = row.CreatedAt
	return nil
}
