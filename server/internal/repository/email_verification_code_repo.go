package repository

import (
	"GOSpeak/internal/model"
	"time"

	"gorm.io/gorm"
)

type EmailVerificationCodeRepository struct {
	db *gorm.DB
}

func NewEmailVerificationCodeRepository(db *gorm.DB) *EmailVerificationCodeRepository {
	return &EmailVerificationCodeRepository{db: db}
}

func (r *EmailVerificationCodeRepository) Create(code *model.EmailVerificationCode) error {
	return r.db.Create(code).Error
}

func (r *EmailVerificationCodeRepository) GetLatestByEmailAndScene(email, scene string) (*model.EmailVerificationCode, error) {
	var code model.EmailVerificationCode
	err := r.db.Where("email = ? AND scene = ?", email, scene).Order("created_at DESC").First(&code).Error
	if err != nil {
		return nil, err
	}
	return &code, nil
}

func (r *EmailVerificationCodeRepository) Update(code *model.EmailVerificationCode) error {
	return r.db.Save(code).Error
}

// IncrementAttemptCount 原子累加错误尝试次数：条件判断与自增在同一条 UPDATE 里，
// 并发校验不会丢失计数，也无法靠并发请求绕过次数上限。
// 仅当记录未使用且 attempt_count 未达上限时才更新；返回更新后的计数，
// ok=false 表示本次未更新（已使用或已达上限）。
func (r *EmailVerificationCodeRepository) IncrementAttemptCount(id uint, maxAttempts int) (count int, ok bool, err error) {
	result := r.db.Model(&model.EmailVerificationCode{}).
		Where("id = ? AND used_at IS NULL AND attempt_count < ?", id, maxAttempts).
		UpdateColumn("attempt_count", gorm.Expr("attempt_count + 1"))
	if result.Error != nil {
		return 0, false, result.Error
	}
	if result.RowsAffected == 0 {
		return 0, false, nil
	}
	var rec model.EmailVerificationCode
	if err := r.db.Select("attempt_count").Where("id = ?", id).Take(&rec).Error; err != nil {
		// 自增已生效；计数只影响错误码精度（INVALID vs MAX_ATTEMPTS），不回滚。
		return 0, true, nil
	}
	return rec.AttemptCount, true, nil
}

func (r *EmailVerificationCodeRepository) CountRecentByEmail(email string, since time.Time) (int64, error) {
	var count int64
	err := r.db.Model(&model.EmailVerificationCode{}).Where("email = ? AND created_at >= ?", email, since).Count(&count).Error
	return count, err
}

func (r *EmailVerificationCodeRepository) CountRecentByIP(ip string, since time.Time) (int64, error) {
	var count int64
	err := r.db.Model(&model.EmailVerificationCode{}).Where("ip_address = ? AND created_at >= ?", ip, since).Count(&count).Error
	return count, err
}
