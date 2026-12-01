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
// **单调性（R3-2）**：多端乱序上报时，较旧的游标不得把较新的覆盖回去——否则设备 A
// 已读到 m10、设备 B 迟到的 m5 上报会让 A 的未读重新变成未读。因此冲突时用 CASE 做
// 条件覆盖：仅当本次 last_read_at >= 已存 last_read_at 才更新游标字段；updated_at
// 恒刷新（它表示「该行最近被写过」，与游标新旧无关）。
//
// 同刻取舍（**已明确选择 (a)：保留 >=，接受同刻后写覆盖**）：
//
// 条件用 `>=` 而非 `>`，即 last_read_at **完全相等**时后写生效，与消息真实
// 先后无关。实测三种情形：
//   - 同刻，先写较晚消息再写较早消息 → 落成较早消息（**会回退**）
//   - 同刻，先写较早消息再写较晚消息 → 落成较晚消息（符合预期）
//   - 亚毫秒差（SQLite 保留 ns，晚 500µs）→ 落成较晚消息（不回退）
//
// **这不是纯理论边界**：方言精度不同——MySQL 经 gorm mysql driver 默认
// DefaultDatetimePrecision=3，即 datetime(3) 毫秒精度，所以「同一毫秒内创建的
// 两条消息」在 MySQL 上就是同刻，高并发房间可能出现；SQLite 以文本存 datetime
// 保留纳秒，同刻窗口极窄。
//
// 为什么不选方案 (b)（同刻用 id 做二级比较）：需要给 room_read_cursors 增加
// last_read_message_id 列（迁移 + Upsert 签名 + 全部测试），而触发条件是
// 「两条消息同一毫秒创建」且「两端的 mark-read 请求恰好逆序到达」，窗口极窄。
// 当前以最小改动保证「跨秒级乱序不回退」这一主场景正确，同刻的极端情形作为
// 已知上限接受，行为由 TestRoomReadCursorUpsertSameTimestampTieBreak 钉死。
// 若将来确需根治：加 last_read_message_id 列，把 CASE 改为
// `excluded.last_read_at > 已存值 OR (相等 AND excluded.last_read_message_id > 已存 id)`。
//
// 方言差异：PostgreSQL/SQLite 用 `excluded` 伪表引用待插入行；MySQL 的
// ON DUPLICATE KEY UPDATE **不支持 excluded**（用它会直接语法报错），需改用
// VALUES(col)。GORM 的 mysql dialector 只在 assignment.Value 是
// clause.Column{Table:"excluded"} 时才自动转成 VALUES(col)，而本方法需要 CASE
// 表达式（gorm.Expr 会被原样输出），故这里按方言选择引用前缀。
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
	// newRef/newRefClose 是「待插入行」在该方言下的引用形式：
	// postgres/sqlite 为 excluded.<col>；mysql 为 VALUES(<col>)。
	newRef, newRefClose := "excluded.", ""
	if dbDialect(r.db) == "mysql" {
		newRef, newRefClose = "VALUES(", ")"
	}
	ref := func(col string) string { return newRef + col + newRefClose }
	cond := ref("last_read_at") + " >= room_read_cursors.last_read_at"
	updates := clause.Assignments(map[string]interface{}{
		"last_read_message_uuid": gorm.Expr(
			"CASE WHEN " + cond + " THEN " + ref("last_read_message_uuid") +
				" ELSE room_read_cursors.last_read_message_uuid END"),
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
