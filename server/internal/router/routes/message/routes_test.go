package message

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	hChat "GOSpeak/internal/handler/chat"
	"GOSpeak/internal/middleware"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/repository"
	"GOSpeak/internal/service/chat"
	domainsvc "GOSpeak/internal/service/domain"
	roomsvc "GOSpeak/internal/service/room"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestRegisterProtectedMessageRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()

	RegisterProtected(r.Group("/message"), &hChat.MessageHandler{})

	routes := r.Routes()
	counts := map[string]int{}
	for _, route := range routes {
		if route.Method != "POST" {
			t.Fatalf("unexpected method for %s: %s", route.Path, route.Method)
		}
		counts[route.Path]++
	}

	for _, path := range []string{
		"/message/messages/list",
		"/message/messages/search",
		"/message/messages/react",
		"/message/messages/since",
		"/message/messages/mark-read",
		"/message/messages/unread",
	} {
		if counts[path] == 0 {
			t.Fatalf("missing route %s", path)
		}
		if counts[path] != 1 {
			t.Fatalf("expected exactly one route for %s, got %d", path, counts[path])
		}
	}
}

func TestMessageHandler_CRUD_AllowedThroughProtectedRoutesWithoutGlobalPermission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	middleware.SetDomainChecker(func(_, _ string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{},
		&model.Room{},
		&model.Domain{},
		&model.DomainMember{},
		&model.DomainRole{},
		&model.DomainRolePermission{},
		&model.Message{},
		&model.MessageMention{},
		&model.MessageReaction{},
		&model.RoomReadCursor{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	domain := &model.Domain{Name: "Test", OwnerUUID: "owner-1"}
	if err := db.Create(domain).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	if err := repository.SeedDefaultDomainRoles(db, domain.UUID); err != nil {
		t.Fatalf("seed roles: %v", err)
	}
	if err := repository.NewDomainRoleRepository(db).CreateRoleWithPermissions(
		&model.DomainRole{DomainUUID: domain.UUID, Name: "moderator"},
		[]string{model.PermMessageRead, model.PermMessageSend, model.PermMessageDeleteOthers},
	); err != nil {
		t.Fatalf("create role: %v", err)
	}
	if err := db.Create(&model.DomainMember{DomainUUID: domain.UUID, UserUUID: "mod-1", RoleName: "moderator"}).Error; err != nil {
		t.Fatalf("seed member: %v", err)
	}
	room := &model.Room{Name: "chat", DomainUUID: domain.UUID, Type: model.RoomTypeText}
	if err := db.Create(room).Error; err != nil {
		t.Fatalf("seed room: %v", err)
	}
	otherMsg := &model.Message{
		RoomUUID: room.UUID, AuthorID: "other", AuthorUUID: "other-uuid",
		Content: "other hello", ConversationType: model.ConversationTypeRoom,
	}
	if err := db.Create(otherMsg).Error; err != nil {
		t.Fatalf("seed other message: %v", err)
	}

	domainSvc, err := domainsvc.NewDomainService(repository.NewDomainRepository(db), repository.NewDomainRoleRepository(db), nil, repository.NewDomainCasbinAdapter(db))

	if err != nil {

		t.Fatalf("new domain service: %v", err)

	}
	roomSvc := roomsvc.NewRoomService(repository.NewRoomRepository(db))
	msgSvc := chat.NewMessageService(repository.NewMessageRepository(db), repository.NewRoomRepository(db), domainSvc, nil)
	msgSvc.SetRoomReadCursorRepo(repository.NewRoomReadCursorRepository(db))
	h := hChat.NewMessageHandler(msgSvc, nil, roomSvc, domainSvc)

	r := gin.New()
	protected := r.Group("/message")
	protected.Use(func(c *gin.Context) {
		c.Set("username", "mod-1")
		c.Set("user_uuid", "mod-1")
		c.Set("role", "user")
		c.Set("domain_uuid", domain.UUID)
		c.Next()
	})
	RegisterProtected(protected, h)

	// REST 只保留 list/search/react；消息写入走 WS 信令，这里直接落库种子消息。
	msg := &model.Message{
		RoomUUID: room.UUID, AuthorID: "mod-1", AuthorUUID: "mod-1",
		Content: "hello", ConversationType: model.ConversationTypeRoom,
	}
	if err := db.Create(msg).Error; err != nil {
		t.Fatalf("seed message: %v", err)
	}
	msgUUID := msg.UUID

	for _, tt := range []struct {
		name    string
		path    string
		payload map[string]string
	}{
		{name: "list", path: "/message/messages/list", payload: map[string]string{"room_uuid": room.UUID}},
		{name: "search", path: "/message/messages/search", payload: map[string]string{"room_uuid": room.UUID, "query": "hello"}},
		{name: "react", path: "/message/messages/react", payload: map[string]string{"room_uuid": room.UUID, "message_uuid": msgUUID, "emoji": "👍"}},
		{name: "mark-read", path: "/message/messages/mark-read", payload: map[string]string{"room_uuid": room.UUID, "message_uuid": msgUUID}},
		{name: "unread", path: "/message/messages/unread", payload: map[string]string{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resp := postMessageJSON(t, r, tt.path, tt.payload)
			if code := messageResponseCode(resp); code != 0 {
				t.Fatalf("expected code 0 for %s through protected routes, got %d: %s", tt.name, code, resp["msg"])
			}
		})
	}
}

func postMessageJSON(t *testing.T, r *gin.Engine, path string, payload map[string]string) map[string]interface{} {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp
}

func messageResponseCode(resp map[string]interface{}) int {
	code, _ := resp["code"].(float64)
	return int(code)
}

// ─── 未读游标 HTTP 接口（P3-3）───

// newUnreadTestEnv 构造一个带域/房间/成员与未读游标仓储的受保护路由环境。
// 返回 gin 引擎、数据库与种子标识，供 mark-read / unread 用例复用。
type unreadTestEnv struct {
	engine   *gin.Engine
	db       *gorm.DB
	domain   *model.Domain
	room     *model.Room
	msgUUID  string
	userUUID string
}

func newUnreadTestEnv(t *testing.T) *unreadTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	middleware.SetDomainChecker(func(_, _ string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.Room{}, &model.Domain{}, &model.DomainMember{},
		&model.DomainRole{}, &model.DomainRolePermission{},
		&model.Message{}, &model.MessageMention{}, &model.MessageReaction{},
		&model.RoomReadCursor{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	domain := &model.Domain{Name: "UnreadDomain", OwnerUUID: "owner-1"}
	if err := db.Create(domain).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	if err := repository.SeedDefaultDomainRoles(db, domain.UUID); err != nil {
		t.Fatalf("seed roles: %v", err)
	}
	// member 角色默认持有 PermMessageRead。
	if err := db.Create(&model.DomainMember{
		DomainUUID: domain.UUID, UserUUID: "member-1", RoleName: model.DomainRoleMember,
	}).Error; err != nil {
		t.Fatalf("seed member: %v", err)
	}
	// 一个无 PermMessageRead 的角色，用于权限拒绝分支。
	if err := repository.NewDomainRoleRepository(db).CreateRoleWithPermissions(
		&model.DomainRole{DomainUUID: domain.UUID, Name: "no-read"}, nil,
	); err != nil {
		t.Fatalf("create no-read role: %v", err)
	}
	if err := db.Create(&model.DomainMember{
		DomainUUID: domain.UUID, UserUUID: "noread-1", RoleName: "no-read",
	}).Error; err != nil {
		t.Fatalf("seed no-read member: %v", err)
	}

	room := &model.Room{Name: "chat", DomainUUID: domain.UUID, Type: model.RoomTypeText}
	if err := db.Create(room).Error; err != nil {
		t.Fatalf("seed room: %v", err)
	}
	msg := &model.Message{
		RoomUUID: room.UUID, AuthorID: "member-1", AuthorUUID: "member-1",
		Content: "hello", ConversationType: model.ConversationTypeRoom,
	}
	if err := db.Create(msg).Error; err != nil {
		t.Fatalf("seed message: %v", err)
	}

	domainSvc, err := domainsvc.NewDomainService(
		repository.NewDomainRepository(db), repository.NewDomainRoleRepository(db),
		nil, repository.NewDomainCasbinAdapter(db),
	)
	if err != nil {
		t.Fatalf("new domain service: %v", err)
	}
	roomSvc := roomsvc.NewRoomService(repository.NewRoomRepository(db))
	msgSvc := chat.NewMessageService(repository.NewMessageRepository(db), repository.NewRoomRepository(db), domainSvc, nil)
	msgSvc.SetRoomReadCursorRepo(repository.NewRoomReadCursorRepository(db))
	h := hChat.NewMessageHandler(msgSvc, nil, roomSvc, domainSvc)

	r := gin.New()
	protected := r.Group("/message")
	// 由 user_uuid 头决定身份，模拟 JWTAuth 注入 claims 的效果。
	protected.Use(func(c *gin.Context) {
		user := c.GetHeader("X-Test-User")
		if user == "" {
			pkg.Fail(c, pkg.TOKEN_NOT_EXIST, "not authenticated")
			c.Abort()
			return
		}
		c.Set("username", user)
		c.Set("user_uuid", user)
		c.Set("role", "user")
		c.Set("domain_uuid", domain.UUID)
		c.Next()
	})
	RegisterProtected(protected, h)

	return &unreadTestEnv{engine: r, db: db, domain: domain, room: room, msgUUID: msg.UUID, userUUID: "member-1"}
}

func (e *unreadTestEnv) post(t *testing.T, user, path string, payload map[string]string) map[string]interface{} {
	t.Helper()
	resp, _ := e.postWithStatus(t, user, path, payload)
	return resp
}

// postWithStatus 同时返回 HTTP 状态码，供断言「已注册且返回 200」。
func (e *unreadTestEnv) postWithStatus(t *testing.T, user, path string, payload map[string]string) (map[string]interface{}, int) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response (status %d, body %s): %v", w.Code, w.Body.String(), err)
	}
	return resp, w.Code
}

// TestUnreadRoutesRequireAuth 断言两条新路由都走鉴权：无身份时不得成功。
func TestUnreadRoutesRequireAuth(t *testing.T) {
	env := newUnreadTestEnv(t)
	for _, tt := range []struct {
		name    string
		path    string
		payload map[string]string
	}{
		{"mark-read", "/message/messages/mark-read", map[string]string{"room_uuid": env.room.UUID, "message_uuid": env.msgUUID}},
		{"unread", "/message/messages/unread", map[string]string{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resp := env.post(t, "", tt.path, tt.payload)
			if code := messageResponseCode(resp); code == 0 {
				t.Fatalf("%s must reject unauthenticated request, got code 0", tt.name)
			}
		})
	}
}

// TestMarkReadValidatesAndForwards 覆盖 mark-read 的三重校验与成功转发。
func TestMarkReadValidatesAndForwards(t *testing.T) {
	env := newUnreadTestEnv(t)
	const path = "/message/messages/mark-read"

	t.Run("empty room_uuid rejected", func(t *testing.T) {
		resp := env.post(t, env.userUUID, path, map[string]string{"room_uuid": "", "message_uuid": env.msgUUID})
		if code := messageResponseCode(resp); code != int(pkg.INVALID_PARAMS) {
			t.Fatalf("code = %d, want INVALID_PARAMS(%d): %s", code, pkg.INVALID_PARAMS, resp["msg"])
		}
	})

	t.Run("missing message_uuid rejected", func(t *testing.T) {
		resp := env.post(t, env.userUUID, path, map[string]string{"room_uuid": env.room.UUID})
		if code := messageResponseCode(resp); code != int(pkg.INVALID_PARAMS) {
			t.Fatalf("code = %d, want INVALID_PARAMS(%d): %s", code, pkg.INVALID_PARAMS, resp["msg"])
		}
	})

	t.Run("unknown room rejected", func(t *testing.T) {
		resp := env.post(t, env.userUUID, path, map[string]string{"room_uuid": "no-such-room", "message_uuid": env.msgUUID})
		if code := messageResponseCode(resp); code != int(pkg.NOT_FOUND) {
			t.Fatalf("code = %d, want NOT_FOUND(%d): %s", code, pkg.NOT_FOUND, resp["msg"])
		}
	})

	t.Run("missing PermMessageRead rejected", func(t *testing.T) {
		resp := env.post(t, "noread-1", path, map[string]string{"room_uuid": env.room.UUID, "message_uuid": env.msgUUID})
		if code := messageResponseCode(resp); code != int(pkg.FORBIDDEN) {
			t.Fatalf("code = %d, want FORBIDDEN(%d): %s", code, pkg.FORBIDDEN, resp["msg"])
		}
	})

	t.Run("success writes cursor", func(t *testing.T) {
		resp, status := env.postWithStatus(t, env.userUUID, path, map[string]string{"room_uuid": env.room.UUID, "message_uuid": env.msgUUID})
		if status != http.StatusOK {
			t.Fatalf("HTTP status = %d, want 200", status)
		}
		if code := messageResponseCode(resp); code != 0 {
			t.Fatalf("code = %d, want 0: %s", code, resp["msg"])
		}
		var rows []model.RoomReadCursor
		if err := env.db.Where("user_uuid = ? AND room_uuid = ?", env.userUUID, env.room.UUID).Find(&rows).Error; err != nil {
			t.Fatalf("query cursors: %v", err)
		}
		if len(rows) != 1 {
			t.Fatalf("cursor rows = %d, want 1", len(rows))
		}
		if rows[0].LastReadMessageUUID != env.msgUUID {
			t.Fatalf("last_read_message_uuid = %q, want %q", rows[0].LastReadMessageUUID, env.msgUUID)
		}
	})
}

// TestUnreadReturnsCursorItems 断言 unread 返回 {items:[{room_uuid,last_read_message_uuid,last_read_at}]}。
func TestUnreadReturnsCursorItems(t *testing.T) {
	env := newUnreadTestEnv(t)
	const path = "/message/messages/unread"

	// 未上报过已读时返回空数组（而非 null），且 HTTP 200。
	resp, status := env.postWithStatus(t, env.userUUID, path, map[string]string{})
	if status != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", status)
	}
	if code := messageResponseCode(resp); code != 0 {
		t.Fatalf("code = %d, want 0: %s", code, resp["msg"])
	}
	data, ok := resp["data"].(map[string]interface{})
	if !ok {
		t.Fatalf("data is not an object: %#v", resp["data"])
	}
	items, ok := data["items"].([]interface{})
	if !ok {
		t.Fatalf("data.items is not an array: %#v", data["items"])
	}
	if len(items) != 0 {
		t.Fatalf("items = %d, want 0 before any mark-read", len(items))
	}

	// 标记已读后再查：字段形状与取值正确。
	markResp := env.post(t, env.userUUID, "/message/messages/mark-read",
		map[string]string{"room_uuid": env.room.UUID, "message_uuid": env.msgUUID})
	if code := messageResponseCode(markResp); code != 0 {
		t.Fatalf("mark-read code = %d, want 0: %s", code, markResp["msg"])
	}

	resp = env.post(t, env.userUUID, path, map[string]string{})
	if code := messageResponseCode(resp); code != 0 {
		t.Fatalf("unread code = %d, want 0: %s", code, resp["msg"])
	}
	data, _ = resp["data"].(map[string]interface{})
	items, _ = data["items"].([]interface{})
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	item, ok := items[0].(map[string]interface{})
	if !ok {
		t.Fatalf("item is not an object: %#v", items[0])
	}
	for _, key := range []string{"room_uuid", "last_read_message_uuid", "last_read_at"} {
		if _, exists := item[key]; !exists {
			t.Fatalf("item missing key %q: %#v", key, item)
		}
	}
	if item["room_uuid"] != env.room.UUID {
		t.Fatalf("room_uuid = %v, want %v", item["room_uuid"], env.room.UUID)
	}
	if item["last_read_message_uuid"] != env.msgUUID {
		t.Fatalf("last_read_message_uuid = %v, want %v", item["last_read_message_uuid"], env.msgUUID)
	}
	if item["last_read_at"] == nil || item["last_read_at"] == "" {
		t.Fatalf("last_read_at is empty: %#v", item["last_read_at"])
	}
	// 响应只暴露最小字段，不泄露 user_uuid / id。
	if _, leaked := item["user_uuid"]; leaked {
		t.Fatalf("unread item must not expose user_uuid: %#v", item)
	}
	if _, leaked := item["id"]; leaked {
		t.Fatalf("unread item must not expose id: %#v", item)
	}
}

// ─── 时间游标增量拉取 /messages/since（P3-4 / P3-6）───
//
// 以下断言原本在 P3-4 实施期用一次性临时文件验证后即删除，现固化为永久
// 回归测试，钉死 since 的鉴权、权限与参数边界。

// TestSinceRouteRequiresAuth 断言 /messages/since 走鉴权：无身份不得返回 code 0。
func TestSinceRouteRequiresAuth(t *testing.T) {
	env := newUnreadTestEnv(t)

	resp, status := env.postWithStatus(t, "", "/message/messages/since", map[string]string{
		"room_uuid": env.room.UUID,
		"since":     time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
	})
	if code := messageResponseCode(resp); code == 0 {
		t.Fatalf("since must reject unauthenticated request, got code 0 (HTTP %d)", status)
	}
}

// TestSinceRouteRequiresMessageReadPermission 断言缺 PermMessageRead 时返回 FORBIDDEN。
func TestSinceRouteRequiresMessageReadPermission(t *testing.T) {
	env := newUnreadTestEnv(t)

	resp, status := env.postWithStatus(t, "noread-1", "/message/messages/since", map[string]string{
		"room_uuid": env.room.UUID,
		"since":     time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
	})
	if code := messageResponseCode(resp); code != int(pkg.FORBIDDEN) {
		t.Fatalf("code = %d, want FORBIDDEN(%d): %s (HTTP %d)", code, pkg.FORBIDDEN, resp["msg"], status)
	}
}

// TestSinceRouteSuccessShape 断言合法请求返回 HTTP 200 + code 0，且 data 含
// items 与 has_more 两个键（客户端增量补拉的契约形状）。
func TestSinceRouteSuccessShape(t *testing.T) {
	env := newUnreadTestEnv(t)

	resp, status := env.postWithStatus(t, env.userUUID, "/message/messages/since", map[string]string{
		"room_uuid": env.room.UUID,
		"since":     time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
	})
	if status != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200: %s", status, resp["msg"])
	}
	if code := messageResponseCode(resp); code != 0 {
		t.Fatalf("code = %d, want 0: %s", code, resp["msg"])
	}
	data, ok := resp["data"].(map[string]interface{})
	if !ok {
		t.Fatalf("data is not an object: %#v", resp["data"])
	}
	for _, key := range []string{"items", "has_more"} {
		if _, exists := data[key]; !exists {
			t.Fatalf("data missing key %q: %#v", key, data)
		}
	}
	items, ok := data["items"].([]interface{})
	if !ok {
		t.Fatalf("data.items is not an array: %#v", data["items"])
	}
	// 种子消息（env.msgUUID）落在 since 之后，必须被拉到。
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1 (seeded message after since)", len(items))
	}
	item, ok := items[0].(map[string]interface{})
	if !ok {
		t.Fatalf("item is not an object: %#v", items[0])
	}
	if item["uuid"] != env.msgUUID {
		t.Fatalf("item.uuid = %v, want %v", item["uuid"], env.msgUUID)
	}
	if hasMore, ok := data["has_more"].(bool); !ok || hasMore {
		t.Fatalf("data.has_more = %#v, want false", data["has_more"])
	}
}

// TestSinceRouteValidatesParams 断言空 room_uuid 与非法 since 均返回 INVALID_PARAMS。
func TestSinceRouteValidatesParams(t *testing.T) {
	env := newUnreadTestEnv(t)
	const sincePath = "/message/messages/since"
	validSince := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)

	for _, tt := range []struct {
		name    string
		payload map[string]string
	}{
		{name: "empty room_uuid", payload: map[string]string{"room_uuid": "", "since": validSince}},
		{name: "missing since", payload: map[string]string{"room_uuid": env.room.UUID}},
		{name: "invalid since", payload: map[string]string{"room_uuid": env.room.UUID, "since": "not-a-time"}},
		{name: "future since", payload: map[string]string{
			"room_uuid": env.room.UUID,
			"since":     time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resp, status := env.postWithStatus(t, env.userUUID, sincePath, tt.payload)
			if code := messageResponseCode(resp); code != int(pkg.INVALID_PARAMS) {
				t.Fatalf("code = %d, want INVALID_PARAMS(%d): %s (HTTP %d)",
					code, pkg.INVALID_PARAMS, resp["msg"], status)
			}
		})
	}
}

// ─── t43（R2-5）：handler 层 unread_count 断言 ───

// TestUnreadCountInResponse 覆盖 R2-5：/messages/unread 的响应必须带正确的
// unread_count（JSON number 解出来是 float64，需按类型断言）。
func TestUnreadCountInResponse(t *testing.T) {
	env := newUnreadTestEnv(t)
	const unreadPath = "/message/messages/unread"
	const markPath = "/message/messages/mark-read"

	resp, status := env.postWithStatus(t, env.userUUID, markPath,
		map[string]string{"room_uuid": env.room.UUID, "message_uuid": env.msgUUID})
	if status != http.StatusOK || messageResponseCode(resp) != 0 {
		t.Fatalf("mark-read failed: status=%d resp=%v", status, resp)
	}

	// 无新消息时 unread_count 应为权威的 0。
	resp, status = env.postWithStatus(t, env.userUUID, unreadPath, map[string]string{})
	if status != http.StatusOK || messageResponseCode(resp) != 0 {
		t.Fatalf("unread failed: status=%d resp=%v", status, resp)
	}
	items := unreadItems(t, resp)
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	if got := unreadCountOf(t, items[0]); got != 0 {
		t.Fatalf("unread_count = %d, want 0 (authoritative zero)", got)
	}

	// 同房间再造 2 条他人消息（晚于游标消息），unread_count 应为 2。
	var cursorMsg model.Message
	if err := env.db.Where("uuid = ?", env.msgUUID).First(&cursorMsg).Error; err != nil {
		t.Fatalf("load cursor message: %v", err)
	}
	for i := 1; i <= 2; i++ {
		if err := env.db.Create(&model.Message{
			UUID: fmt.Sprintf("unread-seed-%d", i), RoomUUID: env.room.UUID,
			AuthorID: "other", AuthorUUID: "other", Content: "hi",
			ConversationType: model.ConversationTypeRoom,
			CreatedAt:        cursorMsg.CreatedAt.Add(time.Duration(i) * time.Minute),
		}).Error; err != nil {
			t.Fatalf("seed unread %d: %v", i, err)
		}
	}

	resp, _ = env.postWithStatus(t, env.userUUID, unreadPath, map[string]string{})
	items = unreadItems(t, resp)
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	if got := unreadCountOf(t, items[0]); got != 2 {
		t.Fatalf("unread_count = %d, want 2", got)
	}
}

// TestUnreadCountOmittedWhenUnknown 覆盖 R2-3 的协议侧：计数不可用时
// unread_count 这个 key 必须不存在（omitempty + nil 指针），前端据此保留本地值。
func TestUnreadCountOmittedWhenUnknown(t *testing.T) {
	env := newUnreadTestEnv(t)

	env.post(t, env.userUUID, "/message/messages/mark-read",
		map[string]string{"room_uuid": env.room.UUID, "message_uuid": env.msgUUID})

	if err := env.db.Migrator().RenameTable("messages", "messages_hidden"); err != nil {
		t.Fatalf("rename table: %v", err)
	}

	resp, status := env.postWithStatus(t, env.userUUID, "/message/messages/unread", map[string]string{})
	if status != http.StatusOK || messageResponseCode(resp) != 0 {
		t.Fatalf("unread must still succeed when count fails: status=%d resp=%v", status, resp)
	}
	items := unreadItems(t, resp)
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1 (cursor still returned)", len(items))
	}
	if v, exists := items[0]["unread_count"]; exists {
		t.Fatalf("unread_count must be omitted when unknown, got %v", v)
	}
}

// unreadItems 取出 unread 响应的 data.items。
func unreadItems(t *testing.T, resp map[string]interface{}) []map[string]interface{} {
	t.Helper()
	data, ok := resp["data"].(map[string]interface{})
	if !ok {
		t.Fatalf("data is not an object: %#v", resp["data"])
	}
	raw, ok := data["items"].([]interface{})
	if !ok {
		t.Fatalf("data.items is not an array: %#v", data["items"])
	}
	out := make([]map[string]interface{}, 0, len(raw))
	for _, it := range raw {
		m, ok := it.(map[string]interface{})
		if !ok {
			t.Fatalf("item is not an object: %#v", it)
		}
		out = append(out, m)
	}
	return out
}

// unreadCountOf 从响应项取 unread_count（JSON number → float64）。
func unreadCountOf(t *testing.T, item map[string]interface{}) int {
	t.Helper()
	v, ok := item["unread_count"]
	if !ok {
		t.Fatalf("unread_count missing from item: %#v", item)
	}
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("unread_count is not a JSON number: %#v (%T)", v, v)
	}
	return int(f)
}

// P1-4：/messages/unread 必须逐房间按域读权限过滤。
// 用户同时持有「可读域」和「不可读域」的游标时只返回前者；
// 完全无读权限的用户不能通过 unread 拿到任何游标。
func TestUnreadFiltersRoomsByMessageReadPermission(t *testing.T) {
	env := newUnreadTestEnv(t)
	const unreadPath = "/message/messages/unread"
	now := time.Now().UTC()
	seedCursor := func(user, roomUUID, messageUUID string) {
		t.Helper()
		if err := env.db.Create(&model.RoomReadCursor{
			UserUUID:            user,
			RoomUUID:            roomUUID,
			LastReadMessageUUID: messageUUID,
			LastReadAt:          now,
			UpdatedAt:           now,
		}).Error; err != nil {
			t.Fatalf("seed cursor for %s/%s: %v", user, roomUUID, err)
		}
	}

	// 主域：member-1 是 member 角色，默认持有 PermMessageRead。
	seedCursor("member-1", env.room.UUID, env.msgUUID)

	// 第二个域：member-1 只有 no-read 角色，不得看到该房间游标。
	blockedDomain := &model.Domain{Name: "BlockedDomain", OwnerUUID: "owner-2"}
	if err := env.db.Create(blockedDomain).Error; err != nil {
		t.Fatalf("seed blocked domain: %v", err)
	}
	if err := repository.SeedDefaultDomainRoles(env.db, blockedDomain.UUID); err != nil {
		t.Fatalf("seed blocked roles: %v", err)
	}
	if err := repository.NewDomainRoleRepository(env.db).CreateRoleWithPermissions(
		&model.DomainRole{DomainUUID: blockedDomain.UUID, Name: "no-read"}, nil,
	); err != nil {
		t.Fatalf("create blocked no-read role: %v", err)
	}
	if err := env.db.Create(&model.DomainMember{
		DomainUUID: blockedDomain.UUID, UserUUID: "member-1", RoleName: "no-read",
	}).Error; err != nil {
		t.Fatalf("seed blocked membership: %v", err)
	}
	blockedRoom := &model.Room{Name: "blocked", DomainUUID: blockedDomain.UUID, Type: model.RoomTypeText}
	if err := env.db.Create(blockedRoom).Error; err != nil {
		t.Fatalf("seed blocked room: %v", err)
	}
	seedCursor("member-1", blockedRoom.UUID, "blocked-msg")

	resp, status := env.postWithStatus(t, "member-1", unreadPath, map[string]string{})
	if status != http.StatusOK {
		t.Fatalf("unread status = %d, want 200: %v", status, resp)
	}
	items := unreadItems(t, resp)
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1 (only readable room): %#v", len(items), items)
	}
	if items[0]["room_uuid"] != env.room.UUID {
		t.Fatalf("returned room = %v, want %s", items[0]["room_uuid"], env.room.UUID)
	}

	// noread-1 在主域是 no-read 角色，即使有游标也必须被过滤掉。
	seedCursor("noread-1", env.room.UUID, env.msgUUID)
	resp, status = env.postWithStatus(t, "noread-1", unreadPath, map[string]string{})
	if status != http.StatusOK {
		t.Fatalf("unread status = %d, want 200: %v", status, resp)
	}
	items = unreadItems(t, resp)
	if len(items) != 0 {
		t.Fatalf("unauthorized user items = %d, want 0: %#v", len(items), items)
	}
}
