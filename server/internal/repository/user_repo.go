package repository

import (
	"fmt"
	"strings"

	"GOSpeak/internal/model"

	"gorm.io/gorm"
)

type UserRepository struct {
	db *gorm.DB
}

func NewUserRepository(db *gorm.DB) *UserRepository {
	return &UserRepository{db: db}
}

// WithTx 返回绑定事务的副本，供 service 层在 TxRunner 回调内使用。
func (r *UserRepository) WithTx(tx *gorm.DB) *UserRepository {
	return &UserRepository{db: tx}
}

func (r *UserRepository) Create(user *model.User) error {
	return r.db.Create(user).Error
}

func (r *UserRepository) GetByID(id uint) (*model.User, error) {
	var user model.User
	err := r.db.First(&user, id).Error
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func (r *UserRepository) GetByUUID(uuid string) (*model.User, error) {
	var user model.User
	err := r.db.Where("uuid = ?", uuid).First(&user).Error
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func (r *UserRepository) GetByName(name string) (*model.User, error) {
	ctx, cancel := repoTimeoutCtx()
	defer cancel()
	var user model.User
	err := r.db.WithContext(ctx).Where("name = ?", name).First(&user).Error
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func (r *UserRepository) GetByNames(names []string) (map[string]*model.User, error) {
	if len(names) == 0 {
		return map[string]*model.User{}, nil
	}
	ctx, cancel := repoTimeoutCtx()
	defer cancel()
	var users []model.User
	if err := r.db.WithContext(ctx).Where("name IN ?", names).Find(&users).Error; err != nil {
		return nil, err
	}
	out := make(map[string]*model.User, len(users))
	for i := range users {
		out[users[i].Name] = &users[i]
	}
	return out, nil
}

func (r *UserRepository) GetByEmail(email string) (*model.User, error) {
	var user model.User
	err := r.db.Where("email = ?", email).First(&user).Error
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func (r *UserRepository) List(page, pageSize int, excludeBots bool, keyword string) ([]model.User, int64, error) {
	var users []model.User
	var total int64
	query := r.db.Model(&model.User{})
	if excludeBots {
		query = query.Where("is_bot = ?", false)
	}
	if keyword = strings.TrimSpace(keyword); keyword != "" {
		like := "%" + keyword + "%"
		query = query.Where(
			"(LOWER(name) LIKE LOWER(?) OR LOWER(display_name) LIKE LOWER(?) OR LOWER(email) LIKE LOWER(?))",
			like, like, like,
		)
	}
	// Count 失败必须上抛：静默返回 total=0 会让管理端把 DB 故障当成空列表。
	if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count users: %w", err)
	}
	err := query.Offset((page - 1) * pageSize).Limit(pageSize).Find(&users).Error
	return users, total, err
}

func (r *UserRepository) Update(user *model.User) error {
	return r.db.Save(user).Error
}

func (r *UserRepository) Delete(id uint) error {
	return r.db.Delete(&model.User{}, id).Error
}

// UpdatePasswordAndInvalidate 原子地保存新密码并递增 TokenVersion，
// 避免两步独立写间失败导致旧 token 仍有效（auth_service 改密/重置场景）。
func (r *UserRepository) UpdatePasswordAndInvalidate(user *model.User) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Save(user).Error; err != nil {
			return err
		}
		return tx.Model(&model.User{}).Where("id = ?", user.ID).
			UpdateColumn("token_version", gorm.Expr("token_version + 1")).Error
	})
}

// UpdateRoleStatusAndInvalidate 原子更新角色、状态并递增 TokenVersion。
func (r *UserRepository) UpdateRoleStatusAndInvalidate(userID uint, role, status string) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.User{}).Where("id = ?", userID).
			Updates(map[string]interface{}{"role": role, "status": status}).Error; err != nil {
			return err
		}
		return tx.Model(&model.User{}).Where("id = ?", userID).
			UpdateColumn("token_version", gorm.Expr("token_version + 1")).Error
	})
}
