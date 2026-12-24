package chat

import (
	"GOSpeak/internal/handler/shared"
	"time"

	"GOSpeak/internal/middleware"
	"GOSpeak/internal/model"
	"GOSpeak/internal/permcode"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/service/account"
	"GOSpeak/internal/service/chat"
	"GOSpeak/internal/service/domain"
	"GOSpeak/internal/service/room"

	"github.com/gin-gonic/gin"
)

type MessageHandler struct {
	msgSvc    *chat.MessageService
	permSvc   *account.PermissionService
	roomSvc   *room.RoomService
	domainSvc *domain.DomainService
}

func NewMessageHandler(msgSvc *chat.MessageService, permSvc *account.PermissionService, roomSvc *room.RoomService, domainSvc *domain.DomainService) *MessageHandler {
	return &MessageHandler{msgSvc: msgSvc, permSvc: permSvc, roomSvc: roomSvc, domainSvc: domainSvc}
}

func messageActorFromContext(c *gin.Context) (chat.MessageActor, bool) {
	username := middleware.CurrentUsername(c)
	userUUID := shared.CurrentUserUUID(c)
	if userUUID == "" {
		return chat.MessageActor{}, false
	}
	return chat.MessageActor{Identity: username, UserUUID: userUUID}, true
}

func (h *MessageHandler) roomOf(c *gin.Context, roomUUID string) (*model.Room, bool) {
	if h.roomSvc == nil {
		pkg.Fail(c, pkg.INTERNAL_ERROR, "room service unavailable")
		return nil, false
	}
	room, err := h.roomSvc.GetByUUID(roomUUID)
	if err != nil {
		pkg.HandleError(c, err)
		return nil, false
	}
	if room == nil {
		pkg.Fail(c, pkg.NOT_FOUND, "room not found")
		return nil, false
	}
	return room, true
}

// List
// @Summary      消息历史
// @Description  分页获取房间消息历史，最新在前
// @Tags         消息
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Param        request  body      object{room_uuid=string,before=string,limit=int}  true  "查询参数"
// @Success      200      {object}  pkg.Response
// @Router       /room/messages/list [post]
func (h *MessageHandler) List(c *gin.Context) {
	var req struct {
		RoomUUID string `json:"room_uuid" binding:"required"`
		Before   string `json:"before"`
		Limit    int    `json:"limit"`
		Password string `json:"password"`
	}
	if !shared.BindJSON(c, &req) {
		return
	}
	actor, ok := messageActorFromContext(c)
	if !ok {
		pkg.Fail(c, pkg.INVALID_PARAMS, "not authenticated")
		return
	}
	room, ok := h.roomOf(c, req.RoomUUID)
	if !ok {
		return
	}
	if !shared.DomainPermissionGranted(c, room.DomainUUID, permcode.PermMessageRead, h.domainSvc, h.permSvc) {
		pkg.Fail(c, pkg.FORBIDDEN, "insufficient domain message permission")
		return
	}
	items, hasMore, nextBefore, err := h.msgSvc.ListHistory(req.RoomUUID, actor, req.Before, req.Limit, req.Password)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, gin.H{"items": items, "has_more": hasMore, "next_before": nextBefore})
}

// Send
// Search
// @Summary      全文搜索文本房间消息
// @Description  按内容关键词搜索文本房间消息
// @Tags         消息
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Param        request  body      object{room_uuid=string,query=string}  true  "搜索参数"
// @Success      200      {object}  pkg.Response
// @Router       /room/messages/search [post]
func (h *MessageHandler) Search(c *gin.Context) {
	var req struct {
		RoomUUID string `json:"room_uuid" binding:"required"`
		Query    string `json:"query" binding:"required"`
		Password string `json:"password"`
	}
	if !shared.BindJSON(c, &req) {
		return
	}
	actor, ok := messageActorFromContext(c)
	if !ok {
		pkg.Fail(c, pkg.INVALID_PARAMS, "not authenticated")
		return
	}
	room, ok := h.roomOf(c, req.RoomUUID)
	if !ok {
		return
	}
	if !shared.DomainPermissionGranted(c, room.DomainUUID, permcode.PermMessageRead, h.domainSvc, h.permSvc) {
		pkg.Fail(c, pkg.FORBIDDEN, "insufficient domain message permission")
		return
	}
	items, err := h.msgSvc.Search(req.RoomUUID, actor, req.Query, req.Password)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, gin.H{"items": items})
}

// React
// @Summary      消息反应
// @Description  给消息添加一个 emoji 反应
// @Tags         消息
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Param        request  body      object{room_uuid=string,message_uuid=string,emoji=string}  true  "反应参数"
// @Success      200      {object}  pkg.Response
// @Router       /room/messages/react [post]
func (h *MessageHandler) React(c *gin.Context) {
	var req struct {
		RoomUUID    string `json:"room_uuid" binding:"required"`
		MessageUUID string `json:"message_uuid" binding:"required"`
		Emoji       string `json:"emoji" binding:"required"`
	}
	if !shared.BindJSON(c, &req) {
		return
	}
	actor, ok := messageActorFromContext(c)
	if !ok {
		pkg.Fail(c, pkg.INVALID_PARAMS, "not authenticated")
		return
	}
	room, ok := h.roomOf(c, req.RoomUUID)
	if !ok {
		return
	}
	if !shared.DomainPermissionGranted(c, room.DomainUUID, permcode.PermMessageSend, h.domainSvc, h.permSvc) {
		pkg.Fail(c, pkg.FORBIDDEN, "insufficient domain message permission")
		return
	}
	if err := h.msgSvc.React(req.RoomUUID, req.MessageUUID, actor, req.Emoji); err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, nil)
}

// Since 按时间游标拉取房间消息增量（断线重连补齐缺口）。
// @Summary      按时间游标拉增量
// @Description  返回某房间 created_at 严格大于 since 的消息（ASC），用于断线重连后补齐缺口
// @Tags         消息
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Param        request  body      object{room_uuid=string,since=string,limit=int,password=string}  true  "增量参数"
// @Success      200      {object}  pkg.Response
// @Router       /room/messages/since [post]
func (h *MessageHandler) Since(c *gin.Context) {
	var req struct {
		RoomUUID string `json:"room_uuid" binding:"required"`
		Since    string `json:"since" binding:"required"`
		Limit    int    `json:"limit"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.RoomUUID == "" || req.Since == "" {
		pkg.Fail(c, pkg.INVALID_PARAMS, shared.InvalidBodyMsg)
		return
	}
	actor, ok := messageActorFromContext(c)
	if !ok {
		pkg.Fail(c, pkg.INVALID_PARAMS, "not authenticated")
		return
	}
	room, ok := h.roomOf(c, req.RoomUUID)
	if !ok {
		return
	}
	if !shared.DomainPermissionGranted(c, room.DomainUUID, permcode.PermMessageRead, h.domainSvc, h.permSvc) {
		pkg.Fail(c, pkg.FORBIDDEN, "insufficient domain message permission")
		return
	}
	items, hasMore, err := h.msgSvc.ListSinceHistory(req.RoomUUID, actor, req.Since, req.Limit, req.Password)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, gin.H{"items": items, "has_more": hasMore})
}

// unreadCursorItem 是 /messages/unread 的单项响应形状。
// 只暴露跨端未读计算所需的最小字段，不泄露 user_uuid / id 等内部标识。
type unreadCursorItem struct {
	RoomUUID            string    `json:"room_uuid"`
	LastReadMessageUUID string    `json:"last_read_message_uuid"`
	LastReadAt          time.Time `json:"last_read_at"`
	// UnreadCount 是该用户在该房间的真实未读数（服务端算好）。
	// 客户端用它覆盖本地计数，避免「有游标就清零」把断线期间的未读抹掉（R3-1）。
	//
	// 指针 + omitempty：计数查询失败时不下发该字段，客户端据此走「保留本地值」
	// 分支；若用 int64 会输出 0，而 0 是权威的「已读完」语义，会把本地未读
	// 静默抹掉（R2-3）。
	UnreadCount *int64 `json:"unread_count,omitempty"`
}

// MarkRead 推进「用户 × 房间」已读游标。
// @Summary      标记房间已读
// @Description  上报某房间已读到的最新消息，服务端幂等覆盖该用户在该房间的游标
// @Tags         消息
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Param        request  body      object{room_uuid=string,message_uuid=string}  true  "已读参数"
// @Success      200      {object}  pkg.Response
// @Router       /room/messages/mark-read [post]
func (h *MessageHandler) MarkRead(c *gin.Context) {
	var req struct {
		RoomUUID    string `json:"room_uuid" binding:"required"`
		MessageUUID string `json:"message_uuid" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.RoomUUID == "" {
		pkg.Fail(c, pkg.INVALID_PARAMS, shared.InvalidBodyMsg)
		return
	}
	userUUID := shared.CurrentUserUUID(c)
	if userUUID == "" {
		pkg.Fail(c, pkg.INVALID_PARAMS, "not authenticated")
		return
	}
	room, ok := h.roomOf(c, req.RoomUUID)
	if !ok {
		return
	}
	if !shared.DomainPermissionGranted(c, room.DomainUUID, permcode.PermMessageRead, h.domainSvc, h.permSvc) {
		pkg.Fail(c, pkg.FORBIDDEN, "insufficient domain message permission")
		return
	}
	if err := h.msgSvc.MarkRoomRead(userUUID, req.RoomUUID, req.MessageUUID); err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, nil)
}

// Unread 返回当前用户在各房间的已读游标，供客户端跨端对齐未读。
// @Summary      未读游标列表
// @Description  返回当前用户在各房间的已读游标与真实未读数（room_uuid / last_read_message_uuid / last_read_at / unread_count）
// @Tags         消息
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Success      200      {object}  pkg.Response
// @Router       /room/messages/unread [post]
func (h *MessageHandler) Unread(c *gin.Context) {
	userUUID := shared.CurrentUserUUID(c)
	if userUUID == "" {
		pkg.Fail(c, pkg.INVALID_PARAMS, "not authenticated")
		return
	}
	rows, err := h.msgSvc.ListUnreadCursors(userUUID)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}
	// P1-4：游标按房间逐条过滤，而不是全局放行/拒绝。
	// 用户可能只对部分域有 PermMessageRead；房间查不到或无权限时静默跳过，
	// 避免通过 unread 泄露其它房间的 last_read_message_uuid / unread_count。
	// 一次性批量取房间并按域记忆权限，消除每次重连的 N 次 DB + casbin 查询。
	items := make([]unreadCursorItem, 0, len(rows))
	if len(rows) > 0 {
		if h.roomSvc == nil {
			pkg.Fail(c, pkg.INTERNAL_ERROR, "room service unavailable")
			return
		}
		roomUUIDs := make([]string, 0, len(rows))
		for _, row := range rows {
			roomUUIDs = append(roomUUIDs, row.RoomUUID)
		}
		rooms, err := h.roomSvc.GetByUUIDs(roomUUIDs)
		if err != nil {
			pkg.HandleError(c, err)
			return
		}
		permByDomain := make(map[string]bool)
		for _, row := range rows {
			room := rooms[row.RoomUUID]
			if room == nil {
				continue
			}
			allowed, ok := permByDomain[room.DomainUUID]
			if !ok {
				allowed = shared.DomainPermissionGranted(c, room.DomainUUID, permcode.PermMessageRead, h.domainSvc, h.permSvc)
				permByDomain[room.DomainUUID] = allowed
			}
			if !allowed {
				continue
			}
			items = append(items, unreadCursorItem{
				RoomUUID:            row.RoomUUID,
				LastReadMessageUUID: row.LastReadMessageUUID,
				LastReadAt:          row.LastReadAt,
				UnreadCount:         row.UnreadCount,
			})
		}
	}
	pkg.Success(c, gin.H{"items": items})
}
