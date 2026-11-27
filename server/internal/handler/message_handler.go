package handler

import (
	"GOSpeak/internal/middleware"
	"GOSpeak/internal/model"
	"GOSpeak/internal/permcode"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/service"

	"github.com/gin-gonic/gin"
)

type MessageHandler struct {
	msgSvc    *service.MessageService
	permSvc   *service.PermissionService
	roomSvc   *service.RoomService
	domainSvc *service.DomainService
}

func NewMessageHandler(msgSvc *service.MessageService, permSvc *service.PermissionService, roomSvc *service.RoomService, domainSvc *service.DomainService) *MessageHandler {
	return &MessageHandler{msgSvc: msgSvc, permSvc: permSvc, roomSvc: roomSvc, domainSvc: domainSvc}
}

func messageActorFromContext(c *gin.Context) (service.MessageActor, bool) {
	username := middleware.CurrentUsername(c)
	userUUID := currentUserUUID(c)
	if userUUID == "" {
		return service.MessageActor{}, false
	}
	return service.MessageActor{Identity: username, UserUUID: userUUID}, true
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
	if err := c.ShouldBindJSON(&req); err != nil {
		pkg.Fail(c, pkg.INVALID_PARAMS, invalidBodyMsg)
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
	if !domainPermissionGranted(c, room.DomainUUID, permcode.PermMessageRead, h.domainSvc, h.permSvc) {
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
	if err := c.ShouldBindJSON(&req); err != nil {
		pkg.Fail(c, pkg.INVALID_PARAMS, invalidBodyMsg)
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
	if !domainPermissionGranted(c, room.DomainUUID, permcode.PermMessageRead, h.domainSvc, h.permSvc) {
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
	if err := c.ShouldBindJSON(&req); err != nil {
		pkg.Fail(c, pkg.INVALID_PARAMS, invalidBodyMsg)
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
	if !domainPermissionGranted(c, room.DomainUUID, permcode.PermMessageSend, h.domainSvc, h.permSvc) {
		pkg.Fail(c, pkg.FORBIDDEN, "insufficient domain message permission")
		return
	}
	if err := h.msgSvc.React(req.RoomUUID, req.MessageUUID, actor, req.Emoji); err != nil {
		pkg.HandleError(c, err)
		return
	}
	pkg.Success(c, nil)
}
