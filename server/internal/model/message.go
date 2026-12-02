package model

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	MessageStatusActive  = "active"
	MessageStatusDeleted = "deleted"

	ConversationTypeRoom    = "room"
	ConversationTypePrivate = "private"
)

type Message struct {
	ID               uint    `gorm:"primaryKey" json:"id"`
	UUID             string  `gorm:"type:uuid;uniqueIndex" json:"uuid"`
	RoomUUID         string  `gorm:"size:36;index:idx_msg_room_created,priority:1" json:"room_uuid"`
	AuthorID         string  `gorm:"size:64;index;not null" json:"author_id"`
	AuthorUUID       string  `gorm:"size:36;index" json:"author_uuid"`
	Content          string  `gorm:"type:text;not null" json:"content"`
	ReplyTo          string  `gorm:"size:36;index" json:"reply_to,omitempty"`
	ConversationType string  `gorm:"size:10;index:idx_msg_conversation,priority:1;default:'room'" json:"conversation_type"`
	ConversationID   *string `gorm:"size:32;index:idx_msg_conversation,priority:2" json:"conversation_id,omitempty"`
	TargetIdentity   *string `gorm:"size:64;index" json:"target_identity,omitempty"`
	// ClientNonce 是发送端为「乐观消息」生成的幂等标识。落库后随 message:created /
	// 增量补拉回传给客户端，使其能把本地乐观项与服务端消息对上（双键去重），
	// 避免断线补拉后出现「乐观项 + 服务端项」并存的重复气泡（R3-3）。
	// 带索引：补拉路径按 (room_uuid, author_uuid, client_nonce) 去重时会用到。
	// 唯一索引 idx_msg_room_author_nonce 由 db_migrations.go 显式迁移注册，
	// 空 nonce 不参与唯一性；作者维度保证跨用户同 nonce 不互相吞消息。
	ClientNonce string         `gorm:"size:64;index:idx_msg_client_nonce" json:"client_nonce,omitempty"`
	EditedAt    *time.Time     `json:"edited_at,omitempty"`
	Status      string         `gorm:"size:16;default:active;index" json:"status"`
	DeletedAt   gorm.DeletedAt `gorm:"index" json:"-"`
	CreatedAt   time.Time      `gorm:"index:idx_msg_room_created,priority:2" json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

func (m *Message) BeforeCreate(_ *gorm.DB) error {
	if m.UUID == "" {
		m.UUID = uuid.New().String()
	}
	if m.Status == "" {
		m.Status = MessageStatusActive
	}
	return nil
}

func (m *Message) TableName() string { return "messages" }
