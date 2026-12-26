// Package chat — 消息业务逻辑：文本消息的发送、编辑、删除、反应、历史查询。
// 采用 broadcast-first + job queue 模式：先广播给在线客户端，再异步持久化。
// Job queue 失败时同步回退到 DB。
package chat

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"GOSpeak/internal/bus"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	message "GOSpeak/internal/pkg/message"
	"GOSpeak/internal/protocol"
	"GOSpeak/internal/repository"

	"github.com/google/uuid"
)

const MaxMessageRunes = 2000

// MaxClientNonceRunes 与 messages.client_nonce 的 varchar(64) 保持一致；
// 入口先校验，避免 MySQL 严格模式下超长值直接变成 500。
const MaxClientNonceRunes = 64

// nonceReservationTTL 覆盖「广播成功 → job 消费者落库」的在途窗口。
// 占位只在进程内短期存在；job 落库成功后立即释放，由 messages 表 durable 记录接手。
const nonceReservationTTL = 10 * time.Minute

type messageNonceKey struct {
	roomUUID    string
	authorUUID  string
	clientNonce string
}

type messageNonceReservation struct {
	dto       *protocol.MessageDTO
	expiresAt time.Time
}

// nonceLockShards 将消息 nonce 的检查+占位锁按 key 分片；原先一把全局锁会把
// 所有带 nonce 的发送串行在 DB 查询延迟上。分片后只序列化同一 key 的并发重试。
const nonceLockShards = 64

type nonceShard struct {
	mu           sync.Mutex
	reservations map[messageNonceKey]messageNonceReservation
}

// MessageActor 下沉到 internal/pkg/message，signal 层不再反向依赖 service。
type MessageActor = message.Actor

// DomainMemberChecker verifies a user belongs to a room's owning domain.

// DomainMemberChecker verifies a user belongs to a room's owning domain.
type DomainMemberChecker interface {
	IsMember(domainUUID, userUUID string) bool
}

// MessageEventBus broadcasts events to online clients in a room.

// MessageEventBus broadcasts events to online clients in a room.
type MessageEventBus interface {
	PublishRoom(ctx context.Context, room, event string, payload interface{}) error
}

// MessageJobQueue enqueues durable async persist/mutate jobs.

// MessageJobQueue enqueues durable async persist/mutate jobs.
type MessageJobQueue interface {
	Publish(ctx context.Context, job bus.JobEnvelope) error
}

// roomByUUID looks up a room by its UUID.
// Satisfied by *repository.RoomRepository.

// roomByUUID looks up a room by its UUID.
// Satisfied by *repository.RoomRepository.
type roomByUUID interface {
	GetByUUID(uuid string) (*model.Room, error)
}

// MessageService provides text message operations with broadcast-first semantics.
// userByName looks up a user by name.
// Satisfied by *repository.UserRepository.

// MessageService provides text message operations with broadcast-first semantics.
// userByName looks up a user by name.
// Satisfied by *repository.UserRepository.
type userByName interface {
	GetByName(name string) (*model.User, error)
	GetByNames(names []string) (map[string]*model.User, error)
}

// MessageService provides text message operations with broadcast-first semantics.

// MessageService provides text message operations with broadcast-first semantics.
type MessageService struct {
	msgRepo          *repository.MessageRepository
	roomRepo         roomByUUID
	domainChecker    DomainMemberChecker
	userRepo         userByName
	bus              MessageEventBus
	queue            MessageJobQueue
	nonceShards      [nonceLockShards]nonceShard
	readCursorRepo   *repository.RoomReadCursorRepository
	syncWriteAllowed bool
}

// NewMessageService creates a MessageService.
// Room repo is required; userRepo 可选（昵称展示），bus/queue 经 setter 延迟绑定。
func NewMessageService(msgRepo *repository.MessageRepository, roomRepo roomByUUID, domainChecker DomainMemberChecker, userRepo userByName) *MessageService {
	return &MessageService{
		msgRepo:          msgRepo,
		roomRepo:         roomRepo,
		domainChecker:    domainChecker,
		userRepo:         userRepo,
		syncWriteAllowed: true,
	}
}

// SetSyncWriteAllowed controls whether queue-unavailable fallbacks may write
// the database synchronously. Worker data-plane instances must disable this.
func (s *MessageService) SetSyncWriteAllowed(allowed bool) {
	s.syncWriteAllowed = allowed
}

// enrichAuthorInfo fills AuthorName and AuthorAvatar for a batch of MessageDTOs.

// enrichAuthorInfo fills AuthorName and AuthorAvatar for a batch of MessageDTOs.
func (s *MessageService) enrichAuthorInfo(items []protocol.MessageDTO) {
	if s.userRepo == nil {
		return
	}
	// Collect unique author IDs
	authorIDs := make(map[string]struct{})
	for _, item := range items {
		if item.AuthorID != "" {
			authorIDs[item.AuthorID] = struct{}{}
		}
	}
	if len(authorIDs) == 0 {
		return
	}
	// Fetch users
	names := make([]string, 0, len(authorIDs))
	for id := range authorIDs {
		names = append(names, id)
	}
	var users map[string]*model.User
	if got, err := s.userRepo.GetByNames(names); err == nil {
		users = got
	}
	// Enrich DTOs
	for i := range items {
		if user, ok := users[items[i].AuthorID]; ok {
			items[i].AuthorName = user.DisplayName
			if items[i].AuthorName == "" {
				items[i].AuthorName = user.Name
			}
			items[i].AuthorAvatar = user.Avatar
		}
	}
}
func (s *MessageService) SetEventBus(b MessageEventBus) {
	s.bus = b
}

// messageDTOFromModel 是 model.Message → protocol.MessageDTO 的唯一转换出口。
//
// 统一原因：房间历史、断线增量、搜索、私聊历史此前各自内联一份字段拷贝，
// 靠人肉同步字段集合，已经出现私聊历史漏填 ClientNonce 的偏差——前端按
// client_nonce 合并乐观项时匹配不到服务端消息。字段规则集中在此维护：
//   - Deleted 由软删时间派生；已删除消息的 Content 一律置空，不回传原文；
//   - ClientNonce 一律回填（前端按 uuid + client_nonce 双键去重，R3-3）；
//   - AuthorName / AuthorAvatar / Mentions 需要查库批量补全，由调用方 enrich，
//     不放进纯转换，避免历史路径退化为逐条查询的 N+1。
func messageDTOFromModel(m *model.Message) protocol.MessageDTO {
	deleted := m.DeletedAt.Valid
	content := m.Content
	if deleted {
		content = ""
	}
	return protocol.MessageDTO{
		UUID:        m.UUID,
		RoomUUID:    m.RoomUUID,
		AuthorID:    m.AuthorID,
		AuthorUUID:  m.AuthorUUID,
		Content:     content,
		ReplyTo:     m.ReplyTo,
		EditedAt:    m.EditedAt,
		Deleted:     deleted,
		CreatedAt:   m.CreatedAt,
		ClientNonce: m.ClientNonce,
	}
}

// dtoFromPersisted 在统一转换之上补齐「单条已落库消息」的 mentions 与作者展示字段，
// 供「幂等查重命中」分支返回。
//
// 刻意复用同一份组装逻辑（而不是在 Send 里手写第二份 DTO 构造），保证命中分支
// 与正常广播分支的字段完全一致：
//   - **必须调 enrichAuthorDTO**（等价于广播路径的调用）。否则重试返回的
//     DTO 里 author_name / author_avatar 为空，前端按 client_nonce 幂等替换本地
//     乐观项后会渲染成 "?" 头像和空昵称。
//   - **Mentions 取已落库那份**（ListMentions）而不是本次入参：重试请求的
//     mentions 可能与首次不同（前端多传/少传），DTO 必须反映**真实落库**的
//     提及关系，否则 UI 高亮与实际数据不一致。
func (s *MessageService) dtoFromPersisted(m *model.Message) *protocol.MessageDTO {
	if m == nil {
		return nil
	}
	dto := messageDTOFromModel(m)
	// 已落库的提及关系（非本次入参）。
	if rows, err := s.msgRepo.ListMentions([]string{m.UUID}); err == nil && len(rows) > 0 {
		userIDs := make([]string, 0, len(rows))
		for _, row := range rows {
			userIDs = append(userIDs, row.UserID)
		}
		dto.Mentions = userIDs
	}
	s.enrichAuthorDTO(&dto)
	return &dto
}

// enrichAuthorDTO fills a single DTO's author display fields in place, so
// live broadcasts (message:created / message:updated) match the enriched
// history payloads.
func (s *MessageService) enrichAuthorDTO(dto *protocol.MessageDTO) {
	if dto == nil {
		return
	}
	items := []protocol.MessageDTO{*dto}
	s.enrichAuthorInfo(items)
	*dto = items[0]
}

// SetJobQueue sets the job queue for async persistence.

// SetJobQueue sets the job queue for async persistence.
func (s *MessageService) SetJobQueue(q MessageJobQueue) {
	s.queue = q
}

// SetRoomReadCursorRepo 注入未读游标仓储（跨端未读同步用）。
// 走 setter 而非构造函数参数，避免改动既有装配与测试签名；
// 未注入时 MarkRoomRead / ListUnreadCursors 返回 INTERNAL_ERROR。
func (s *MessageService) SetRoomReadCursorRepo(repo *repository.RoomReadCursorRepository) {
	s.readCursorRepo = repo
}

func (s *MessageService) requireDomainMembership(room *model.Room, actor MessageActor) error {
	if room.DomainUUID == "" {
		return nil
	}
	if actor.UserUUID == "" {
		return pkg.NewAppError(pkg.TOKEN_WRONG, "user_uuid is required")
	}
	if s.domainChecker == nil || !s.domainChecker.IsMember(room.DomainUUID, actor.UserUUID) {
		return pkg.NewAppError(pkg.FORBIDDEN, "not a member of this domain")
	}
	return nil
}

// Send creates and broadcasts a new text message, then enqueues async persist.
// Returns the protocol.MessageDTO on success.
func (s *MessageService) Send(roomUUID string, actor MessageActor, content, replyTo, clientNonce string, mentions []string) (*protocol.MessageDTO, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "content is required")
	}
	if utf8.RuneCountInString(content) > MaxMessageRunes {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "content too long")
	}
	if utf8.RuneCountInString(clientNonce) > MaxClientNonceRunes {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "client_nonce too long")
	}
	if strings.TrimSpace(actor.Identity) == "" || strings.TrimSpace(actor.UserUUID) == "" {
		return nil, pkg.NewAppError(pkg.TOKEN_WRONG, "identity and user_uuid are required")
	}

	room, err := s.roomRepo.GetByUUID(roomUUID)
	if err != nil {
		return nil, pkg.NewAppError(pkg.NOT_FOUND, "room not found")
	}
	if model.NormalizeRoomType(room.Type) != model.RoomTypeText {
		return nil, pkg.NewAppError(pkg.FORBIDDEN, "not a text room")
	}
	if err := s.requireDomainMembership(room, actor); err != nil {
		return nil, err
	}
	if replyTo != "" {
		parent, err := s.msgRepo.GetByUUID(replyTo)
		if err != nil || parent.RoomUUID != roomUUID {
			return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "invalid reply_to")
		}
	}

	// 幂等查重（Review Focus 2 / P0 job-in-flight）：客户端 ACK 丢失后点重试
	// 会复用同一个 client_nonce。生产路径是「广播 → queue.Publish → 异步
	// PersistFromJob」，仅查已落库消息会漏掉 job 尚未消费的窗口：重试会生成
	// 新 uuid、再广播、再入队，最终落库两条。因此命中顺序是：
	//   1) 已落库消息（durable 事实）；
	//   2) 本进程短期 nonce 占位（覆盖 queue 在途窗口，TTL 兜底）。
	//
	// **位置是刻意的**：必须在 room / 域权限 / reply_to 全部校验**之后**、新
	// uuid 生成**之前**。插在前面会让非法 room / 无域权限 / 非法 reply_to
	// 的请求绕过鉴权拿到旧消息。
	//
	// **空 nonce 必须跳过**：messages.client_nonce 默认空串，存量数据大量为空；
	// 若不跳过，WHERE client_nonce = '' 会把所有无 nonce 的消息互相命中。
	now := time.Now().UTC()
	var msgUUID string
	var dto *protocol.MessageDTO
	buildDTO := func() {
		msgUUID = uuid.New().String()
		dto = &protocol.MessageDTO{
			UUID:        msgUUID,
			RoomUUID:    roomUUID,
			AuthorID:    actor.Identity,
			AuthorUUID:  actor.UserUUID,
			Content:     content,
			ReplyTo:     replyTo,
			Mentions:    mentions,
			Deleted:     false,
			CreatedAt:   now,
			ClientNonce: clientNonce,
		}
	}

	if clientNonce != "" {
		key := messageNonceKey{roomUUID: roomUUID, authorUUID: actor.UserUUID, clientNonce: clientNonce}
		// DB 查询与占位检查必须在同一把锁下：否则 job 恰好在两次检查之间
		// 落库并释放占位时，重试会穿过窗口再发一条。
		shard := s.nonceShardFor(key)
		shard.mu.Lock()
		existing, findErr := s.msgRepo.GetByRoomAndNonce(roomUUID, actor.UserUUID, clientNonce)
		if findErr == nil && existing != nil {
			shard.mu.Unlock()
			return s.dtoFromPersisted(existing), nil
		}
		if res, ok := shard.reservations[key]; ok {
			if now.Before(res.expiresAt) {
				shard.mu.Unlock()
				return cloneMessageDTO(res.dto), nil
			}
			delete(shard.reservations, key)
		}
		buildDTO()
		if shard.reservations == nil {
			shard.reservations = make(map[messageNonceKey]messageNonceReservation)
		}
		shard.reservations[key] = messageNonceReservation{
			dto:       cloneMessageDTO(dto),
			expiresAt: now.Add(nonceReservationTTL),
		}
		shard.mu.Unlock()
	} else {
		buildDTO()
	}

	// 1) broadcast first；广播失败时立即同步落库，避免消息仅存在于易失广播面。
	s.enrichAuthorDTO(dto)
	if s.bus != nil {
		if err := s.bus.PublishRoom(context.Background(), pkg.RoomKey(room.DomainUUID, room.Name), protocol.EventMessageCreated, dto); err != nil {
			if !s.syncWriteAllowed {
				s.releaseNonceReservation(roomUUID, actor.UserUUID, clientNonce, msgUUID)
				return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, "message persistence unavailable on data-plane instance")
			}
			if perr := s.persistMessageSync(msgUUID, roomUUID, actor.Identity, actor.UserUUID, content, replyTo, clientNonce, mentions, now); perr != nil {
				s.releaseNonceReservation(roomUUID, actor.UserUUID, clientNonce, msgUUID)
				return nil, perr
			}
			return dto, nil
		}
	}

	// 2) enqueue persist; fall back to sync DB write on failure
	payload, _ := json.Marshal(map[string]interface{}{
		"uuid":         msgUUID,
		"room_uuid":    roomUUID,
		"author_id":    actor.Identity,
		"author_uuid":  actor.UserUUID,
		"content":      content,
		"reply_to":     replyTo,
		"mentions":     mentions,
		"created_at":   now,
		"client_nonce": clientNonce,
	})
	enqueued := false
	if s.queue != nil {
		if err := s.queue.Publish(context.Background(), bus.JobEnvelope{
			ID:      msgUUID,
			Type:    "chat.persist",
			Payload: payload,
		}); err == nil {
			enqueued = true
		}
	}
	if !enqueued {
		if !s.syncWriteAllowed {
			s.releaseNonceReservation(roomUUID, actor.UserUUID, clientNonce, msgUUID)
			return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, "message persistence unavailable on data-plane instance")
		}
		if err := s.persistMessageSync(msgUUID, roomUUID, actor.Identity, actor.UserUUID, content, replyTo, clientNonce, mentions, now); err != nil {
			s.releaseNonceReservation(roomUUID, actor.UserUUID, clientNonce, msgUUID)
			return nil, err
		}
	}
	return dto, nil
}

// persistMessageSync 同步落库一条消息及其 @提及关系，供广播/队列不可用时的兜底路径使用。
func (s *MessageService) persistMessageSync(msgUUID, roomUUID, authorID, authorUUID, content, replyTo, clientNonce string, mentions []string, now time.Time) error {
	m := &model.Message{
		UUID: msgUUID, RoomUUID: roomUUID, AuthorID: authorID,
		AuthorUUID: authorUUID, Content: content, ReplyTo: replyTo,
		// client_nonce 必须落库（R2-1）：断线补拉时随 DTO 回传，客户端据此把
		// 本地乐观项与服务端消息对上，避免「乐观项 + 服务端项」并存的重复气泡。
		ClientNonce:      clientNonce,
		ConversationType: model.ConversationTypeRoom, Status: model.MessageStatusActive,
		CreatedAt: now, UpdatedAt: now,
	}
	rows := make([]model.MessageMention, 0, len(mentions))
	for _, uid := range mentions {
		rows = append(rows, model.MessageMention{MessageUUID: msgUUID, UserID: uid})
	}
	// Create 与 EnsureMentions 同一事务：任一失败都不留下半写入状态。
	if err := s.msgRepo.CreateWithMentions(m, rows); err != nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	// durable 行已存在，后续重试由 GetByRoomAndNonce 命中；占位可以释放。
	s.releaseNonceReservation(roomUUID, authorUUID, clientNonce, msgUUID)
	return nil
}

// cloneMessageDTO 避免调用方修改共享占位 DTO（例如重试响应被 handler 二次加工）。
func cloneMessageDTO(dto *protocol.MessageDTO) *protocol.MessageDTO {
	if dto == nil {
		return nil
	}
	cp := *dto
	if dto.Mentions != nil {
		cp.Mentions = append([]string(nil), dto.Mentions...)
	}
	return &cp
}

// releaseNonceReservation 在消息已 durable 落库（或发送失败）后移除短期占位。
// 只允许释放同一个 uuid 的占位，避免并发下误删后来者的占位。
func (s *MessageService) releaseNonceReservation(roomUUID, authorUUID, clientNonce, msgUUID string) {
	if clientNonce == "" {
		return
	}
	key := messageNonceKey{roomUUID: roomUUID, authorUUID: authorUUID, clientNonce: clientNonce}
	shard := s.nonceShardFor(key)
	shard.mu.Lock()
	defer shard.mu.Unlock()
	if res, ok := shard.reservations[key]; ok && res.dto != nil && res.dto.UUID == msgUUID {
		delete(shard.reservations, key)
	}
}

// nonceShardFor 按 nonce key 的 FNV 哈希选一个分片。
func (s *MessageService) nonceShardFor(key messageNonceKey) *nonceShard {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key.roomUUID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(key.authorUUID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(key.clientNonce))
	return &s.nonceShards[h.Sum32()%nonceLockShards]
}

// MarkRoomRead 推进「用户 × 房间」的已读游标（跨端未读同步）。
//
// 只做参数校验与转发，写入幂等：同一 (user_uuid, room_uuid) 连续上报只保留一行，
// last_read_message_uuid 覆盖为最新值。仓储未装配时返回 INTERNAL_ERROR。
//
// messageUUID 必填，且必须校验该消息真实存在且归属 roomUUID —— 否则客户端可传
// 任意 UUID 把脏值写进游标，导致跨端未读计算错误（评审核 F4）。不满足返回
// INVALID_PARAMS。
//
// 为什么不做「空 messageUUID = 只标记房间已读」的宽松语义：handler 的
// `MessageUUID binding:"required"` 决定了从 HTTP 路径根本传不进空值，那条分支
// 不可达；而它会把 last_read_message_uuid 写成空串，污染跨端未读计算。
// 保留不可达分支只会误导后续读者以为「存在只标已读的能力」。若将来确有该需求，
// 应同时放宽 handler binding、定义空游标在 unread 响应与客户端计算中的语义，
// 并补 HTTP 层测试——而不是在 service 里留一条走不到的捷径。
//
// 注意归属校验查的是 messages 表：若该消息已被软删除，GetByUUID 仍能取到
// （GORM 默认带 deleted_at IS NULL 过滤，故软删消息会判为「不存在」而拒绝），
// 这是可接受的保守行为——客户端不应把游标推进到一条已删除的消息上。
func (s *MessageService) MarkRoomRead(userUUID, roomUUID, messageUUID string) error {
	if strings.TrimSpace(userUUID) == "" {
		return pkg.NewAppError(pkg.TOKEN_WRONG, "user_uuid is required")
	}
	if strings.TrimSpace(roomUUID) == "" {
		return pkg.NewAppError(pkg.INVALID_PARAMS, "room_uuid is required")
	}
	if s.readCursorRepo == nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, "read cursor repository unavailable")
	}
	// messageUUID 必填：空值直接拒绝，不存在「只标房间已读、不指定消息」的写入路径。
	if strings.TrimSpace(messageUUID) == "" {
		return pkg.NewAppError(pkg.INVALID_PARAMS, "message_uuid is required")
	}
	msg, err := s.requireMessageInRoom(roomUUID, messageUUID)
	if err != nil {
		return err
	}
	// **游标时间基准取消息的 CreatedAt，而不是上报时刻 time.Now()（R2-2）**：
	// 仓储层 Upsert 的 CASE 比较的是 last_read_at，若这里传 time.Now()，
	// 后到的请求时间戳永远 >= 已存值，CASE 恒取新值 —— 单调性形同虚设，
	// 多端乱序上报（A 读到 m10、B 迟到的 m-old）会把游标回退，
	// 已读消息重新变成未读。
	//
	// 传 msg.CreatedAt 后，CASE 表达的是「消息更新才推进」，与
	// ListUnreadCursors 的水位口径（同样取 LastReadMessageUUID 对应消息的
	// created_at）一致，两处语义不再分叉。
	if err := s.readCursorRepo.Upsert(userUUID, roomUUID, messageUUID, msg.CreatedAt); err != nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	return nil
}

// requireMessageInRoom 校验 messageUUID 对应消息存在且归属 roomUUID。
// 消息不存在与「存在但属其它房间」统一返回 INVALID_PARAMS：不向调用方
// 泄露「该 UUID 在别的房间存在」这一信息，同时都属客户端参数错误。
// requireMessageInRoom 校验 messageUUID 对应消息存在且归属 roomUUID，
// 并返回该消息（调用方需要它的 CreatedAt 作为游标时间基准，见 MarkRoomRead）。
// 消息不存在与「存在但属其它房间」统一返回 INVALID_PARAMS：不向调用方
// 泄露「该 UUID 在别的房间存在」这一信息，同时都属客户端参数错误。
func (s *MessageService) requireMessageInRoom(roomUUID, messageUUID string) (*model.Message, error) {
	if s.msgRepo == nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, "message repository unavailable")
	}
	msg, err := s.msgRepo.GetByUUID(messageUUID)
	if err != nil || msg == nil {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "message not found in this room")
	}
	if msg.RoomUUID != roomUUID {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "message not found in this room")
	}
	return msg, nil
}

// UnreadCursor 是「游标 + 该房间真实未读数」的组合（R3-1）。
type UnreadCursor struct {
	model.RoomReadCursor
	// UnreadCount 是该用户在该房间、created_at > 游标水位、非本人发送、
	// 未删除的消息条数。
	//
	// **指针类型是为了区分「未知」与「权威 0」（R2-3）**：计数查询失败时
	// 置 nil，handler 侧用 omitempty 不下发该字段，客户端走「无 unread_count
	// → 保留本地值」的分支。若这里用 int64，失败时会落 0，而 0 在前端是
	// 合法且权威的「已读完」语义，会把本地未读静默抹掉——这正是 R2-3 的缺陷。
	UnreadCount *int64
}

// ListUnreadCursors 返回某用户在各房间的已读游标**及其真实未读数**，供客户端
// 跨端对齐未读。
//
// 为什么必须带未读数（R3-1）：只回游标时，客户端只能「有游标就清零本地计数」，
// 于是每次重连都会把断线期间累积的真实未读抹成 0（从「只增不减」反向变成
// 「只减不增」）。带上服务端算好的 unread_count 后，客户端可用真实值覆盖。
//
// 性能：未读数走 CountUnreadByRoom 的单条 CASE 聚合查询，不是按房间逐个 COUNT
// （避免 N+1）。游标行数天然是「用户 × 房间」级别，通常几十行以内。
//
// 只做参数校验与转发；未命中返回空切片而非错误。
func (s *MessageService) ListUnreadCursors(userUUID string) ([]UnreadCursor, error) {
	if strings.TrimSpace(userUUID) == "" {
		return nil, pkg.NewAppError(pkg.TOKEN_WRONG, "user_uuid is required")
	}
	if s.readCursorRepo == nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, "read cursor repository unavailable")
	}
	rows, err := s.readCursorRepo.ListByUser(userUUID)
	if err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	out := make([]UnreadCursor, len(rows))
	if len(rows) == 0 {
		return out, nil
	}

	// 组装「房间 → 游标时间水位」，一次聚合查询算出全部房间的未读数。
	//
	// 水位取**游标指向那条消息的 created_at**，而不是 LastReadAt（上报时刻）：
	// LastReadAt 是「什么时候上报的」，与「读到哪条消息」不是一回事——用上报时刻
	// 会把「上报之后、但消息时间在游标之前」的消息误判为未读，也会因客户端时钟
	// 与服务端时钟差异产生抖动。消息不存在（已被硬删）时退化为 LastReadAt。
	//
	// **批量取（R2-4）**：先用一条 WHERE uuid IN (...) 把所有游标消息取回来，
	// 避免「每个游标一次 GetByUUID」的 N+1（房间数几十时就是几十次往返）。
	watermarks := make(map[string]time.Time, len(rows))
	msgUUIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.LastReadMessageUUID != "" {
			msgUUIDs = append(msgUUIDs, row.LastReadMessageUUID)
		}
	}
	var cursorMsgs map[string]*model.Message
	if s.msgRepo != nil && len(msgUUIDs) > 0 {
		if got, mErr := s.msgRepo.GetByUUIDs(msgUUIDs); mErr == nil {
			cursorMsgs = got
		}
	}
	for _, row := range rows {
		watermark := row.LastReadAt
		if msg, ok := cursorMsgs[row.LastReadMessageUUID]; ok && msg != nil {
			watermark = msg.CreatedAt
		}
		watermarks[row.RoomUUID] = watermark
	}
	// counts 为 nil 表示「本次计数不可用」：所有 UnreadCount 都置 nil，
	// handler 侧不下发该字段，客户端保留本地值（R2-3）。
	var counts map[string]int64
	if s.msgRepo != nil {
		got, cErr := s.msgRepo.CountUnreadByRoom(userUUID, watermarks)
		if cErr != nil {
			// 计数失败不阻断游标同步：仍返回游标，但**不冒充 0**。
			counts = nil
		} else {
			counts = got
		}
	}
	for i, row := range rows {
		cur := UnreadCursor{RoomReadCursor: row}
		if counts != nil {
			// 计数可用：该房间没有未读时是权威的 0（counts 里无 key）。
			n := counts[row.RoomUUID]
			cur.UnreadCount = &n
		}
		out[i] = cur
	}
	return out, nil
}

// Edit updates a message's content, broadcasts the change, then enqueues async mutate.
// Only the original author may edit.
