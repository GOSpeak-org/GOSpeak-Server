package repository

import (
	"time"

	"GOSpeak/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RoomReadCursorRepository 是「用户 × 房间」未读游标的仓储。
type RoomReadCursorRepository struct {
	db *gorm.DB
}

func NewRoomReadCursorRepository(db *gorm.DB) *RoomReadCursorRepository {
	return &RoomReadCursorRepository{db: db}
}

// roomReadCursorConflictColumns 是 Upsert 的冲突目标列，顺序必须与
// model.RoomReadCursor 上 idx_room_read_cursor_user_room 的列顺序一致
// （user_uuid priority 1、room_uuid priority 2）。
var roomReadCursorConflictColumns = []clause.Column{
	{Name: "user_uuid"},
	{Name: "room_uuid"},
}

// roomReadCursorUpdateColumns 是冲突时要覆盖的列：游标推进到最新消息，
// 并刷新 updated_at。created_at 与 id 保持首次写入的值。
var roomReadCursorUpdateColumns = []string{
	"last_read_message_uuid",
	"last_read_at",
	"updated_at",
}

// Upsert 幂等推进未读游标：单条 INSERT ... ON CONFLICT (user_uuid, room_uuid) DO UPDATE。
//
// 明确不用「先删后插」：并发标记同一 (user, room) 已读时，两个事务可能都先删除
// （互相不可见）再同时插入，第二个事务会撞 idx_room_read_cursor_user_room 唯一索引
// 直接报错（同 mute_repo 的历史教训）。单语句 upsert 由数据库保证原子性。
func (r *RoomReadCursorRepository) Upsert(userUUID, roomUUID, messageUUID string, at time.Time) error {
	if at.IsZero() {
		at = time.Now()
	}
	// 与同仓其它方法一致：走 repoTimeoutCtx 防止慢 DB 卡住 WS 读循环
	// （本方法由 message:mark-read 的 HTTP 路径直接调用）。
	ctx, cancel := repoTimeoutCtx()
	defer cancel()
	row := model.RoomReadCursor{
		UserUUID:            userUUID,
		RoomUUID:            roomUUID,
		LastReadMessageUUID: messageUUID,
		LastReadAt:          at,
	}
	return r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   roomReadCursorConflictColumns,
		DoUpdates: clause.AssignmentColumns(roomReadCursorUpdateColumns),
	}).Create(&row).Error
}

// Get 查询某用户在某房间的已读游标；未命中返回 gorm.ErrRecordNotFound，
// 由 service 转成 *pkg.AppError。
func (r *RoomReadCursorRepository) Get(userUUID, roomUUID string) (*model.RoomReadCursor, error) {
	ctx, cancel := repoTimeoutCtx()
	defer cancel()
	var row model.RoomReadCursor
	err := r.db.WithContext(ctx).
		Where("user_uuid = ? AND room_uuid = ?", userUUID, roomUUID).
		First(&row).Error
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// ListByUser 返回某用户的全部未读游标（跨房间/跨端同步用），按 updated_at 倒序。
func (r *RoomReadCursorRepository) ListByUser(userUUID string) ([]model.RoomReadCursor, error) {
	ctx, cancel := repoTimeoutCtx()
	defer cancel()
	var rows []model.RoomReadCursor
	err := r.db.WithContext(ctx).
		Where("user_uuid = ?", userUUID).
		Order("updated_at DESC").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}
