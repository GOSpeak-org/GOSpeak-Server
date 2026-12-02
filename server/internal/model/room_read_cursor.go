package model

import "time"

// RoomReadCursor 是「用户 × 房间」的已读游标，作为跨端未读同步的持久化载体。
//
// 语义：LastReadMessageUUID 是该用户在该房间已读到的最新消息 UUID，
// LastReadAt 是对应的已读时间点。唯一索引 (user_uuid, room_uuid) 保证
// 同一用户在同一房间只有一行，写入走 Upsert 覆盖（不先删后插，避免并发
// 唯一键冲突）。
type RoomReadCursor struct {
	ID       uint   `gorm:"primaryKey" json:"id"`
	UserUUID string `gorm:"size:36;not null;uniqueIndex:idx_room_read_cursor_user_room,priority:1;index:idx_room_read_cursor_user_updated,priority:1" json:"user_uuid"`
	RoomUUID string `gorm:"size:36;not null;uniqueIndex:idx_room_read_cursor_user_room,priority:2" json:"room_uuid"`
	// LastReadMessageUUID 必填，指向该用户已读到的消息；由 MarkRoomRead 校验其
	// 存在且归属该房间（不存在「只标房间已读、不指定消息」的写入路径）。
	// 空串只可能出现在历史数据里，读取方需按「水位退化为 LastReadAt」处理。
	LastReadMessageUUID string `gorm:"size:36" json:"last_read_message_uuid"`
	// LastReadMessageID 与 LastReadMessageUUID 同步写入，专供同刻二级比较。
	// 这里存消息业务标识本身；Upsert 在 last_read_at 相等时按它做字典序比较，
	// 保证乱序到达的较旧消息不会把游标回退。不对外暴露，避免影响 wire 协议。
	LastReadMessageID string    `gorm:"size:36" json:"-"`
	LastReadAt        time.Time `json:"last_read_at"`
	CreatedAt         time.Time `json:"created_at"`
	// UpdatedAt 参与 idx_room_read_cursor_user_updated 复合索引的第二列：
	// ListByUser 的 WHERE user_uuid = ? ORDER BY updated_at DESC 可完全走索引，
	// 消除 EXPLAIN QUERY PLAN 里实测到的「USE TEMP B-TREE FOR ORDER BY」（R3-4）。
	UpdatedAt time.Time `gorm:"index:idx_room_read_cursor_user_updated,priority:2" json:"updated_at"`
}

func (RoomReadCursor) TableName() string { return "room_read_cursors" }
