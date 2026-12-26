package repository

import (
	"fmt"

	"GOSpeak/internal/model"
	"gorm.io/gorm"
)

type RoomRepository struct {
	db *gorm.DB
}

func NewRoomRepository(db *gorm.DB) *RoomRepository {
	return &RoomRepository{db: db}
}

func (r *RoomRepository) Create(room *model.Room) error {
	return r.db.Create(room).Error
}

func (r *RoomRepository) GetByID(id uint) (*model.Room, error) {
	var room model.Room
	err := r.db.First(&room, id).Error
	if err != nil {
		return nil, err
	}
	return &room, nil
}

func (r *RoomRepository) GetByUUID(uuid string) (*model.Room, error) {
	var room model.Room
	err := r.db.Where("uuid = ?", uuid).First(&room).Error
	if err != nil {
		return nil, err
	}
	return &room, nil
}

// GetByUUIDs 批量按 UUID 查询房间，消除逐条 GetByUUID 的 N+1。
func (r *RoomRepository) GetByUUIDs(uuids []string) (map[string]*model.Room, error) {
	out := make(map[string]*model.Room, len(uuids))
	if len(uuids) == 0 {
		return out, nil
	}
	ctx, cancel := repoTimeoutCtx()
	defer cancel()
	var rooms []model.Room
	if err := r.db.WithContext(ctx).Where("uuid IN ?", uuids).Find(&rooms).Error; err != nil {
		return nil, err
	}
	for i := range rooms {
		out[rooms[i].UUID] = &rooms[i]
	}
	return out, nil
}

func (r *RoomRepository) GetByName(name string) (*model.Room, error) {
	ctx, cancel := repoTimeoutCtx()
	defer cancel()
	var room model.Room
	err := r.db.WithContext(ctx).Where("name = ?", name).First(&room).Error
	if err != nil {
		return nil, err
	}
	return &room, nil
}

// GetByDomainAndName 按域和房间名精确查询，避免同名房间跨域串用。
func (r *RoomRepository) GetByDomainAndName(domainUUID, name string) (*model.Room, error) {
	ctx, cancel := repoTimeoutCtx()
	defer cancel()
	var room model.Room
	q := r.db.WithContext(ctx).Where("name = ?", name)
	if domainUUID == "" {
		q = q.Where("domain_uuid = ?", "")
	} else {
		q = q.Where("domain_uuid = ?", domainUUID)
	}
	err := q.First(&room).Error
	if err != nil {
		return nil, err
	}
	return &room, nil
}

func (r *RoomRepository) List(page, pageSize int, roomType, domainUUID string) ([]model.Room, int64, error) {
	return r.list(page, pageSize, roomType, domainUUID, false)
}

func (r *RoomRepository) ListPlatform(page, pageSize int, roomType string) ([]model.Room, int64, error) {
	return r.list(page, pageSize, roomType, "", true)
}

func (r *RoomRepository) list(page, pageSize int, roomType, domainUUID string, platformOnly bool) ([]model.Room, int64, error) {
	var rooms []model.Room
	var total int64
	q := r.db.Model(&model.Room{})
	if roomType == model.RoomTypeText || roomType == model.RoomTypeVoice {
		q = q.Where("type = ?", roomType)
	}
	if platformOnly {
		q = q.Where("domain_uuid = ?", "")
	} else if domainUUID != "" {
		q = q.Where("domain_uuid = ?", domainUUID)
	}
	// Count 失败必须上抛：房间列表页依赖 total 判断分页，静默为 0 会误导前端。
	if err := q.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count rooms: %w", err)
	}
	err := q.Order("created_at ASC").Offset((page - 1) * pageSize).Limit(pageSize).Find(&rooms).Error
	return rooms, total, err
}
func (r *RoomRepository) Update(room *model.Room) error {
	return r.db.Save(room).Error
}

func (r *RoomRepository) Delete(id uint) error {
	return r.db.Delete(&model.Room{}, id).Error
}
