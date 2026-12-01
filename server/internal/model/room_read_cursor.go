package model

import "time"

// RoomReadCursor 是「用户 × 房间」的已读游标，作为跨端未读同步的持久化载体。
//
// 语义：LastReadMessageUUID 是该用户在该房间已读到的最新消息 UUID，
// LastReadAt 是对应的已读时间点。唯一索引 (user_uuid, room_uuid) 保证
// 同一用户在同一房间只有一行，写入走 Upsert 覆盖（不先删后插，避免并发
// 唯一键冲突）。
type RoomReadCursor struct {
	ID                  uint      `gorm:"primaryKey" json:"id"`
	UserUUID            string    `gorm:"size:36;not null;uniqueIndex:idx_room_read_cursor_user_room,priority:1" json:"user_uuid"`
	RoomUUID            string    `gorm:"size:36;not null;uniqueIndex:idx_room_read_cursor_user_room,priority:2" json:"room_uuid"`
	LastReadMessageUUID string    `gorm:"size:36" json:"last_read_message_uuid"`
	LastReadAt          time.Time `json:"last_read_at"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

func (RoomReadCursor) TableName() string { return "room_read_cursors" }
