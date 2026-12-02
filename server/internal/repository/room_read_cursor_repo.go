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

// Upsert 幂等且**单调**地推进未读游标：单条 INSERT ... ON CONFLICT DO UPDATE。
//
// 明确不用「先删后插」：并发标记同一 (user, room) 已读时，两个事务可能都先删除
// （互相不可见）再同时插入，第二个事务会撞 idx_room_read_cursor_user_room 唯一索引
// 直接报错（同 mute_repo 的历史教训）。单语句 upsert 由数据库保证原子性。
//
// **单调性（R3-2 / P2-1）**：多端乱序上报时，较旧的游标不得把较新的覆盖回去。
// MySQL 默认 datetime(3) 毫秒精度，同一毫秒创建的两条消息在 last_read_at 上完全相等；
// 因此除时间戳外再用 last_read_message_id 做二级比较：
//
//	last_read_at > 已存值，或相等且 last_read_message_id > 已存值，才更新游标字段。
//
// updated_at 恒刷新（它表示「该行最近被写过」，与游标新旧无关）。
//
// 方言差异：PostgreSQL/SQLite 用 excluded 伪表引用待插入行；MySQL 的
// ON DUPLICATE KEY UPDATE 不支持 excluded（用它会直接语法报错），需改用 VALUES(col)。
// GORM 对 gorm.Expr 原样输出，故这里按方言选择引用前缀。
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
		LastReadMessageID:   messageUUID,
		LastReadAt:          at,
	}
	// newRef/newRefClose 是「待插入行」在该方言下的引用形式：
	// postgres/sqlite 为 excluded.<col>；mysql 为 VALUES(<col>)。
	newRef, newRefClose := "excluded.", ""
	if dbDialect(r.db) == "mysql" {
		newRef, newRefClose = "VALUES(", ")"
	}
	ref := func(col string) string { return newRef + col + newRefClose }
	newerTime := ref("last_read_at") + " > room_read_cursors.last_read_at"
	sameTime := ref("last_read_at") + " = room_read_cursors.last_read_at"
	newerID := ref("last_read_message_id") + " > room_read_cursors.last_read_message_id"
	cond := "(" + newerTime + " OR (" + sameTime + " AND " + newerID + "))"
	updates := clause.Assignments(map[string]interface{}{
		"last_read_message_uuid": gorm.Expr(
			"CASE WHEN " + cond + " THEN " + ref("last_read_message_uuid") +
				" ELSE room_read_cursors.last_read_message_uuid END"),
		"last_read_message_id": gorm.Expr(
			"CASE WHEN " + cond + " THEN " + ref("last_read_message_id") +
				" ELSE room_read_cursors.last_read_message_id END"),
		"last_read_at": gorm.Expr(
			"CASE WHEN " + cond + " THEN " + ref("last_read_at") +
				" ELSE room_read_cursors.last_read_at END"),
		// updated_at 恒刷新：记录「该行最近被写过」，不参与单调性判断。
		"updated_at": gorm.Expr("CURRENT_TIMESTAMP"),
	})
	return r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   roomReadCursorConflictColumns,
		DoUpdates: updates,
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
