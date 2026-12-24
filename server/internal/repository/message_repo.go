package repository

import (
	"GOSpeak/internal/model"
	"sort"
	"strconv"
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

// WithTx 返回绑定指定事务的仓储副本，供 TxRunner.WithinTx 回调内使用。
func (r *MessageRepository) WithTx(tx *gorm.DB) *MessageRepository {
	return &MessageRepository{db: tx}
}

// CreateWithMentions 在同一事务里写消息与 @提及关系。
// 旧实现先 Create 再 EnsureMentions，后者失败会留下「消息存在但 @关系丢失」的脏数据。
func (r *MessageRepository) CreateWithMentions(msg *model.Message, mentions []model.MessageMention) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		repo := r.WithTx(tx)
		if err := repo.Create(msg); err != nil {
			return err
		}
		return repo.EnsureMentions(mentions)
	})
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

// GetByRoomAndNonce 按 (room_uuid, author_uuid, client_nonce) 查一条已落库消息，
// 用于发送幂等：客户端 ACK 丢失后重试时复用同一个 client_nonce，服务端据此判定
// 「这条已经发过了」，直接返回原消息而不是再插一条（Review Focus 2）。
//
// 作者维度不可省：两个用户在同一房间用相同 nonce（自增序号 / 固定串 / 短随机碰撞）
// 时，若只按 (room_uuid, client_nonce) 查，后发者会被吞掉并拿到他人的 DTO（P0-2）。
// 唯一索引同样按 (room_uuid, author_uuid, client_nonce) 建立，空 nonce 不参与唯一性。
//
// 未命中返回 gorm.ErrRecordNotFound，由调用方判断是「首次发送」。
//
// 软删语义：这里**不加 Unscoped**，走 GORM 默认的 deleted_at IS NULL 过滤。
// 因此已软删的消息查不到 → 重试会重新插入一条，这是**正确**行为
// （用户重试一条已被删除的消息，本就该重新发一条）。请勿为「让查重命中」
// 而改成 Unscoped，那会把重试变成「返回一条已删除的消息」。
func (r *MessageRepository) GetByRoomAndNonce(roomUUID, authorUUID, clientNonce string) (*model.Message, error) {
	var m model.Message
	err := r.db.
		Where("room_uuid = ? AND author_uuid = ? AND client_nonce = ?", roomUUID, authorUUID, clientNonce).
		Order("created_at ASC").
		First(&m).Error
	if err != nil {
		return nil, err
	}
	return &m, nil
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
	ctx, cancel := repoTimeoutCtx()
	defer cancel()
	err := r.db.WithContext(ctx).Where("room_uuid = ? AND content LIKE ? ESCAPE '\\'", roomUUID, "%"+escaped+"%").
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

// CountUnreadByRoom 批量统计「用户在各房间的未读消息数」（R3-1）。
//
// 定义：对每个 (room_uuid, watermark) 组合，统计该房间中 created_at > watermark、
// 非本人发送、未删除的消息条数。
//
// **索引利用（R2-4）**：把每个房间的 (room_uuid = ? AND created_at > ?) 作为
// OR-of-AND 条件放进 **WHERE**，SUM(CASE WHEN room_uuid = ? THEN 1 ELSE 0 END)
// 只负责把命中行分桶。这样 idx_msg_room_created 的 (room_uuid, created_at)
// 复合前缀能真正生效，扫描量是「水位之后的新消息数」而不是「房间历史总消息数」。
//
// 对比旧写法（水位条件放在 SUM(CASE) 里）：EXPLAIN 实测只能用到 room_uuid
// 前缀，created_at 退化为过滤条件，扫描量 = 房间历史总量。而 /unread 是
// 每次重连都调的接口，大房间历史会让它线性变慢。
//
// **成本模型**：单条查询，扫描量 ≈ Σ(各房间水位之后的消息数)，通常是个位数到
// 几十；房间数在用户级（几十以内）。参数用占位符绑定，无注入风险。
//
// 参数：watermarks 为「房间 → 已读时间水位」，只含该用户有游标的房间；
// userUUID 用于排除本人发送的消息（自己的消息不计未读）。
// 返回：room_uuid → 未读数；无未读的房间不出现在结果里（调用方按 0 处理）。
func (r *MessageRepository) CountUnreadByRoom(
	userUUID string,
	watermarks map[string]time.Time,
) (map[string]int64, error) {
	if len(watermarks) == 0 {
		return map[string]int64{}, nil
	}
	ctx, cancel := repoTimeoutCtx()
	defer cancel()

	rooms := make([]string, 0, len(watermarks))
	for room := range watermarks {
		rooms = append(rooms, room)
	}
	// map 遍历顺序随机，排序保证 SQL 稳定（便于日志与测试比对）。
	sort.Strings(rooms)

	var sb strings.Builder
	sb.WriteString("SELECT ")
	args := make([]interface{}, 0, len(rooms)*4+1)
	// 分桶表达式：只按 room_uuid 分组，不再重复水位条件。
	for i, room := range rooms {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString("SUM(CASE WHEN room_uuid = ? THEN 1 ELSE 0 END) AS c")
		sb.WriteString(strconv.Itoa(i))
		args = append(args, room)
	}
	// WHERE：OR-of-AND，让 (room_uuid, created_at) 复合索引前缀生效。
	sb.WriteString(" FROM messages WHERE (")
	for i, room := range rooms {
		if i > 0 {
			sb.WriteString(" OR ")
		}
		sb.WriteString("(room_uuid = ? AND created_at > ?)")
		args = append(args, room, watermarks[room])
	}
	sb.WriteString(") AND author_uuid <> ? AND deleted_at IS NULL")
	args = append(args, userUUID)

	var row map[string]interface{}
	if err := r.db.WithContext(ctx).Raw(sb.String(), args...).Take(&row).Error; err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rooms))
	for i, room := range rooms {
		key := "c" + strconv.Itoa(i)
		switch v := row[key].(type) {
		case int64:
			if v > 0 {
				out[room] = v
			}
		case int:
			if v > 0 {
				out[room] = int64(v)
			}
		}
	}
	return out, nil
}

// GetByUUIDs 批量按 UUID 读取消息，返回 uuid → *Message。
//
// 用于消除「逐条 GetByUUID」的 N+1（R2-4）：ListUnreadCursors 需要把每个
// 游标的 LastReadMessageUUID 换算成 created_at 水位，房间数几十时逐条查
// 会产生几十次往返。这里一次 WHERE uuid IN (...) 取回。
//
// 未命中的 UUID 不出现在返回 map 里（调用方需处理缺失，例如退化为 LastReadAt）。
func (r *MessageRepository) GetByUUIDs(uuids []string) (map[string]*model.Message, error) {
	if len(uuids) == 0 {
		return map[string]*model.Message{}, nil
	}
	ctx, cancel := repoTimeoutCtx()
	defer cancel()
	var rows []model.Message
	if err := r.db.WithContext(ctx).Where("uuid IN ?", uuids).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]*model.Message, len(rows))
	for i := range rows {
		out[rows[i].UUID] = &rows[i]
	}
	return out, nil
}
