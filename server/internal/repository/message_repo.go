package repository

import (
	"GOSpeak/internal/model"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type MessageRepository struct {
	db *gorm.DB
}

func NewMessageRepository(db *gorm.DB) *MessageRepository {
	return &MessageRepository{db: db}
}

func (r *MessageRepository) Create(msg *model.Message) error {
	return r.db.Create(msg).Error
}

// EnsureMentions 幂等写入 @提及关系，job 重放/兜底并发时不产生重复行。
func (r *MessageRepository) EnsureMentions(mentions []model.MessageMention) error {
	if len(mentions) == 0 {
		return nil
	}
	for i := range mentions {
		mentions[i].ID = 0
	}
	return r.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&mentions).Error
}

func (r *MessageRepository) GetByUUID(uuid string) (*model.Message, error) {
	var m model.Message
	err := r.db.Where("uuid = ?", uuid).First(&m).Error
	return &m, err
}

func (r *MessageRepository) UpdateContent(uuid, content string, editedAt time.Time) error {
	return r.db.Model(&model.Message{}).Where("uuid = ?", uuid).
		Updates(map[string]interface{}{"content": content, "edited_at": editedAt}).Error
}

func (r *MessageRepository) SoftDelete(uuid string) error {
	// 显式状态枚举 + 软删除时间双写，避免状态仅由 DeletedAt 派生。
	return r.db.Unscoped().Model(&model.Message{}).Where("uuid = ?", uuid).
		Updates(map[string]interface{}{
			"deleted_at": time.Now(),
			"status":     model.MessageStatusDeleted,
		}).Error
}

// ListBefore returns up to limit room messages older than beforeUUID (exclusive), ASC.
// beforeUUID empty = newest page. hasMore true if more older rows exist.
func (r *MessageRepository) ListBefore(roomUUID, beforeUUID string, limit int) ([]model.Message, bool, error) {
	return r.listBefore(r.db.Model(&model.Message{}).Where("room_uuid = ?", roomUUID), beforeUUID, limit)
}

// ListBeforeConversation returns up to limit private messages older than beforeUUID (exclusive), ASC.
func (r *MessageRepository) ListBeforeConversation(conversationID, beforeUUID string, limit int) ([]model.Message, bool, error) {
	return r.listBefore(r.db.Model(&model.Message{}).
		Where("conversation_type = ? AND conversation_id = ?", "private", conversationID), beforeUUID, limit)
}

func (r *MessageRepository) listBefore(q *gorm.DB, beforeUUID string, limit int) ([]model.Message, bool, error) {
	if limit < 1 {
		limit = 100
	}
	if beforeUUID != "" {
		// pivot 必须用调用方传入的 q 查询：q 携带房间/会话过滤条件与事务连接，
		// 用 r.db 会绕过调用方作用域（跨房间取 pivot、脱离事务读到未提交/已回滚数据）。
		var pivot model.Message
		if err := q.Session(&gorm.Session{}).Where("uuid = ?", beforeUUID).First(&pivot).Error; err != nil {
			return nil, false, err
		}
		q = q.Where("(created_at < ?) OR (created_at = ? AND id < ?)", pivot.CreatedAt, pivot.CreatedAt, pivot.ID)
	}
	var rows []model.Message
	// fetch limit+1 DESC then reverse
	err := q.Order("created_at DESC").Order("id DESC").Limit(limit + 1).Find(&rows).Error
	if err != nil {
		return nil, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	// reverse to ASC
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows, hasMore, nil
}

// ListSince 按时间游标拉取房间消息增量（断线重连补齐缺口用）。
//
// 语义：只返回 created_at 严格大于 since 的消息 —— 边界本身排除，避免
// 客户端用「最后一条已收消息的时间」作为游标时重复收到同一条。
// 排序 created_at ASC, id ASC：与 ListBefore 的翻页方向相反，增量按时间
// 正序推进，客户端可直接追加到本地列表尾部。
// 查询走 idx_msg_room_created(room_uuid, created_at) 复合索引。
// limit 钳制到 [1,200]，<=0 取默认 100；取 limit+1 判 hasMore。
func (r *MessageRepository) ListSince(roomUUID string, since time.Time, limit int) ([]model.Message, bool, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	var rows []model.Message
	err := r.db.Model(&model.Message{}).
		Where("room_uuid = ? AND created_at > ?", roomUUID, since).
		Order("created_at ASC").Order("id ASC").
		Limit(limit + 1).
		Find(&rows).Error
	if err != nil {
		return nil, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	return rows, hasMore, nil
}

func (r *MessageRepository) AddReaction(re *model.MessageReaction) error {
	return r.db.Where(model.MessageReaction{
		MessageUUID: re.MessageUUID,
		UserID:      re.UserID,
		Emoji:       re.Emoji,
	}).FirstOrCreate(re).Error
}

func (r *MessageRepository) RemoveReaction(messageUUID, userID, emoji string) error {
	return r.db.Where("message_uuid = ? AND user_id = ? AND emoji = ?", messageUUID, userID, emoji).
		Delete(&model.MessageReaction{}).Error
}

func (r *MessageRepository) ListReactions(messageUUIDs []string) ([]model.MessageReaction, error) {
	if len(messageUUIDs) == 0 {
		return nil, nil
	}
	var rows []model.MessageReaction
	err := r.db.Where("message_uuid IN ?", messageUUIDs).Find(&rows).Error
	return rows, err
}

// Search 在文本房间内容中做包含匹配，返回最新消息。
func (r *MessageRepository) Search(roomUUID, query string, limit int) ([]model.Message, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	var rows []model.Message
	// Escape LIKE wildcards to prevent user-supplied % or _ from scanning the table.
	escaped := strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(query)
	err := r.db.Where("room_uuid = ? AND content LIKE ? ESCAPE '\\'", roomUUID, "%"+escaped+"%").
		Order("created_at DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// ListMentions 按消息 UUID 批量读取 @提及关系。
func (r *MessageRepository) ListMentions(messageUUIDs []string) ([]model.MessageMention, error) {
	if len(messageUUIDs) == 0 {
		return nil, nil
	}
	var rows []model.MessageMention
	err := r.db.Where("message_uuid IN ?", messageUUIDs).Find(&rows).Error
	return rows, err
}
