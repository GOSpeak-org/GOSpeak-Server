package room

import (
	sharedtest "GOSpeak/internal/handler/shared/testutil"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"GOSpeak/internal/middleware"
	"GOSpeak/internal/model"
	"GOSpeak/internal/repository"
	"GOSpeak/internal/service/account"
	domainsvc "GOSpeak/internal/service/domain"
	roomsvc "GOSpeak/internal/service/room"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestRoomHandler_List_FiltersDomainUUID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.Room{}, &model.Domain{}, &model.DomainMember{}, &model.DomainRole{}, &model.DomainRolePermission{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	domain := &model.Domain{UUID: "domain-a", Name: "Chat", OwnerUUID: "owner-1"}
	if err := db.Create(domain).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	if err := repository.SeedDefaultDomainRoles(db, domain.UUID); err != nil {
		t.Fatalf("seed roles: %v", err)
	}
	if err := db.Create(&model.DomainMember{DomainUUID: domain.UUID, UserUUID: "user-1", RoleName: model.DomainRoleMember}).Error; err != nil {
		t.Fatalf("seed member: %v", err)
	}
	rooms := []model.Room{
		{Name: "lobby", DomainUUID: "domain-a"},
		{Name: "lobby", DomainUUID: "domain-b"},
	}
	if err := db.Create(&rooms).Error; err != nil {
		t.Fatalf("seed rooms: %v", err)
	}

	middleware.SetDomainChecker(func(domainUUID, userUUID string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "user-1")
		c.Set("user_uuid", "user-1")
		c.Set("domain_uuid", "domain-a")
		c.Next()
	})
	domainSvc, err := domainsvc.NewDomainService(repository.NewDomainRepository(db), repository.NewDomainRoleRepository(db), nil, repository.NewDomainCasbinAdapter(db))
	if err != nil {
		t.Fatalf("new domain service: %v", err)
	}
	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), nil, domainSvc, nil, nil)
	r.POST("/api/v1/room/list", h.List)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/room/list", strings.NewReader(`{"domain_uuid":"domain-a"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if code := sharedtest.IntCode(resp["code"]); code != 0 {
		t.Fatalf("expected code 0, got %d: %s", code, resp["msg"])
	}
	data, ok := resp["data"].(map[string]interface{})
	if !ok {
		t.Fatal("expected list data")
	}
	roomsData, ok := data["rooms"].([]interface{})
	if !ok || len(roomsData) != 1 {
		t.Fatalf("expected 1 filtered room, got %#v", data["rooms"])
	}
	roomData, ok := roomsData[0].(map[string]interface{})
	if !ok || roomData["domain_uuid"] != "domain-a" {
		t.Fatalf("unexpected room payload: %#v", roomsData[0])
	}
}

func TestRoomHandler_List_InvalidJSONRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.Room{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	middleware.SetDomainChecker(func(domainUUID, userUUID string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "user-1")
		c.Set("user_uuid", "user-1")
		c.Set("domain_uuid", "domain-a")
		c.Next()
	})
	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), nil, nil, nil, nil)
	r.POST("/api/v1/room/list", h.List)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/room/list", strings.NewReader(`{invalid`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if code := sharedtest.IntCode(resp["code"]); code != 2001 {
		t.Fatalf("expected code 2001, got %d: %s", code, resp["msg"])
	}
}

func TestRoomHandler_Create_PersistsDomainUUID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.Room{}, &model.Domain{}, &model.DomainMember{}, &model.DomainRole{}, &model.DomainRolePermission{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	domain := &model.Domain{UUID: "domain-a", Name: "Chat", OwnerUUID: "owner-1"}
	if err := db.Create(domain).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	if err := repository.SeedDefaultDomainRoles(db, domain.UUID); err != nil {
		t.Fatalf("seed roles: %v", err)
	}
	if err := db.Create(&model.DomainMember{DomainUUID: domain.UUID, UserUUID: "user-1", RoleName: model.DomainRoleMember}).Error; err != nil {
		t.Fatalf("seed member: %v", err)
	}

	middleware.SetDomainChecker(func(domainUUID, userUUID string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "user-1")
		c.Set("user_uuid", "user-1")
		c.Set("domain_uuid", "domain-a")
		c.Next()
	})
	domainSvc, err := domainsvc.NewDomainService(repository.NewDomainRepository(db), repository.NewDomainRoleRepository(db), nil, repository.NewDomainCasbinAdapter(db))
	if err != nil {
		t.Fatalf("new domain service: %v", err)
	}
	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), nil, domainSvc, nil, nil)
	r.POST("/api/v1/room/create", h.Create)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/room/create", strings.NewReader(`{"name":"lobby","domain_uuid":"domain-a"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if code := sharedtest.IntCode(resp["code"]); code != 0 {
		t.Fatalf("expected code 0, got %d: %s", code, resp["msg"])
	}
	data, ok := resp["data"].(map[string]interface{})
	if !ok {
		t.Fatal("expected room data")
	}
	if data["domain_uuid"] != "domain-a" {
		t.Fatalf("expected domain_uuid domain-a, got %v", data["domain_uuid"])
	}
	var persisted model.Room
	if err := db.Where("domain_uuid = ? AND name = ?", "domain-a", "lobby").First(&persisted).Error; err != nil {
		t.Fatalf("expected room persisted under domain-a: %v", err)
	}
	if persisted.DomainUUID != "domain-a" {
		t.Fatalf("expected persisted domain_uuid domain-a, got %q", persisted.DomainUUID)
	}
}

func TestRoomHandler_List_NoDomainUUID_OnlyPlatformRooms(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.Room{}, &model.Permission{}, &model.RolePermission{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rooms := []model.Room{
		{Name: "lobby", DomainUUID: "domain-a"},
		{Name: "general"},
	}
	if err := db.Create(&rooms).Error; err != nil {
		t.Fatalf("seed rooms: %v", err)
	}

	permRepo := repository.NewPermissionRepository(db)
	for _, perm := range model.DefaultPermissions {
		if err := permRepo.CreateIfNotExists(&perm); err != nil {
			t.Fatalf("seed permission %s: %v", perm.Code, err)
		}
	}
	if err := permRepo.SeedRolePermissionsIfEmpty("user", []string{model.PermRoomRead}); err != nil {
		t.Fatalf("seed global role permission: %v", err)
	}
	permSvc, err := account.NewPermissionService(permRepo, repository.NewCasbinAdapter(db))
	if err != nil {
		t.Fatalf("new permission service: %v", err)
	}
	if err := permSvc.LoadCache(); err != nil {
		t.Fatalf("load permission cache: %v", err)
	}
	if !permSvc.HasPermission("user", model.PermRoomRead) {
		t.Fatal("test precondition: global user role must have room:read")
	}

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "user-1")
		c.Set("user_uuid", "user-1")
		c.Set("role", "user")
		c.Next()
	})
	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), permSvc, nil, nil, nil)
	r.POST("/api/v1/room/list", h.List)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/room/list", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if code := sharedtest.IntCode(resp["code"]); code != 0 {
		t.Fatalf("expected code 0, got %d: %s", code, resp["msg"])
	}
	data, ok := resp["data"].(map[string]interface{})
	if !ok {
		t.Fatal("expected list data")
	}
	roomsData, ok := data["rooms"].([]interface{})
	if !ok || len(roomsData) != 1 {
		t.Fatalf("expected only platform room, got %#v", data["rooms"])
	}
	roomData, ok := roomsData[0].(map[string]interface{})
	if !ok || roomData["domain_uuid"] != "" {
		t.Fatalf("unexpected room payload: %#v", roomsData[0])
	}
}

func TestRoomHandler_Create_RejectsNonDomainMember(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.Room{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	middleware.SetDomainChecker(func(domainUUID, userUUID string) bool { return false })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "user-1")
		c.Set("user_uuid", "user-1")
		c.Set("domain_uuid", "domain-a")
		c.Next()
	})
	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), nil, nil, nil, nil)
	r.POST("/api/v1/room/create", h.Create)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/room/create", strings.NewReader(`{"name":"lobby","domain_uuid":"domain-a"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if code := sharedtest.IntCode(resp["code"]); code != 1013 {
		t.Fatalf("expected 1013 for non-member create, got %d: %s", code, resp["msg"])
	}
}

func TestRoomHandler_List_RejectsNonDomainMember(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.Room{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	middleware.SetDomainChecker(func(domainUUID, userUUID string) bool { return false })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "user-1")
		c.Set("user_uuid", "user-1")
		c.Set("domain_uuid", "domain-a")
		c.Next()
	})
	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), nil, nil, nil, nil)
	r.POST("/api/v1/room/list", h.List)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/room/list", strings.NewReader(`{"domain_uuid":"domain-a"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if code := sharedtest.IntCode(resp["code"]); code != 1013 {
		t.Fatalf("expected 1013 for non-member list, got %d: %s", code, resp["msg"])
	}
}

func TestRoomHandler_CRUD_RejectsNonDomainMember(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.Room{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	room := model.Room{Name: "lobby", DomainUUID: "domain-a", CreatedBy: "other"}
	if err := db.Create(&room).Error; err != nil {
		t.Fatalf("seed room: %v", err)
	}
	middleware.SetDomainChecker(func(domainUUID, userUUID string) bool { return false })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "other")
		c.Set("user_uuid", "other-uuid")
		c.Set("role", "user")
		c.Next()
	})
	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), nil, nil, nil, nil)
	r.POST("/api/v1/room/get", h.Get)
	r.POST("/api/v1/room/update", h.Update)
	r.POST("/api/v1/room/delete", h.Delete)

	tests := []struct {
		name string
		path string
		body string
	}{
		{"get", "/api/v1/room/get", `{"id":1}`},
		{"update", "/api/v1/room/update", `{"id":1,"name":"new"}`},
		{"delete", "/api/v1/room/delete", `{"id":1}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			var resp map[string]interface{}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if code := sharedtest.IntCode(resp["code"]); code != 1013 {
				t.Fatalf("expected 1013 for non-member %s, got %d: %s", tt.name, code, resp["msg"])
			}
		})
	}
}

func TestRoomHandler_Delete_RequiresManagePermission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	middleware.SetDomainChecker(func(domainUUID, userUUID string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	newEnv := func(t *testing.T, roleName, requesterUUID, createdBy string) *gin.Engine {
		t.Helper()
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
		if err != nil {
			t.Fatalf("open sqlite: %v", err)
		}
		if err := db.AutoMigrate(
			&model.User{}, &model.Room{}, &model.Domain{}, &model.DomainMember{}, &model.DomainRole{}, &model.DomainRolePermission{}); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		g := &model.Domain{Name: "Test", OwnerUUID: "owner-1"}
		if err := db.Create(g).Error; err != nil {
			t.Fatalf("seed domain: %v", err)
		}
		if err := db.Create(&model.DomainMember{DomainUUID: g.UUID, UserUUID: requesterUUID, RoleName: roleName}).Error; err != nil {
			t.Fatalf("seed member: %v", err)
		}
		room := model.Room{Name: "lobby", DomainUUID: g.UUID, CreatedBy: createdBy}
		if err := db.Create(&room).Error; err != nil {
			t.Fatalf("seed room: %v", err)
		}
		domainRoleRepo := repository.NewDomainRoleRepository(db)
		domainSvc, err := domainsvc.NewDomainService(repository.NewDomainRepository(db), domainRoleRepo, nil, repository.NewDomainCasbinAdapter(db))
		if err != nil {
			t.Fatalf("new domain service: %v", err)
		}
		if err := repository.SeedDefaultDomainRoles(db, g.UUID); err != nil {
			t.Fatalf("seed roles: %v", err)
		}
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set("username", requesterUUID)
			c.Set("user_uuid", requesterUUID)
			c.Set("role", "user")
			c.Next()
		})
		h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), nil, domainSvc, nil, nil)
		r.POST("/api/v1/room/delete", h.Delete)
		return r
	}

	performDelete := func(r *gin.Engine) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/room/delete", strings.NewReader(`{"id":1}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	t.Run("普通域成员不能删除他人创建的房间", func(t *testing.T) {
		w := performDelete(newEnv(t, domainsvc.DomainRoleMember, "member-1", "creator-1"))
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if code := sharedtest.IntCode(resp["code"]); code != 1013 {
			t.Fatalf("expected 1013 for member delete, got %d: %s", code, resp["msg"])
		}
	})

	t.Run("域 owner 可以删除他人创建的房间", func(t *testing.T) {
		w := performDelete(newEnv(t, domainsvc.DomainRoleOwner, "owner-1", "creator-1"))
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if code := sharedtest.IntCode(resp["code"]); code != 0 {
			t.Fatalf("expected 0 for owner delete, got %d: %s", code, resp["msg"])
		}
	})

	t.Run("域 admin 可以删除他人创建的房间", func(t *testing.T) {
		w := performDelete(newEnv(t, domainsvc.DomainRoleAdmin, "admin-1", "creator-1"))
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if code := sharedtest.IntCode(resp["code"]); code != 0 {
			t.Fatalf("expected 0 for admin delete, got %d: %s", code, resp["msg"])
		}
	})

	t.Run("创建者本人可以删除自己创建的房间", func(t *testing.T) {
		w := performDelete(newEnv(t, domainsvc.DomainRoleMember, "creator-1", "creator-1"))
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if code := sharedtest.IntCode(resp["code"]); code != 0 {
			t.Fatalf("expected 0 for creator delete, got %d: %s", code, resp["msg"])
		}
	})
}

func TestRoomHandler_Delete_AllowsDomainRolePermission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	middleware.SetDomainChecker(func(domainUUID, userUUID string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.Room{}, &model.Domain{}, &model.DomainMember{}, &model.DomainRole{}, &model.DomainRolePermission{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	g := &model.Domain{Name: "Test", OwnerUUID: "owner-1"}
	if err := db.Create(g).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	if err := repository.SeedDefaultDomainRoles(db, g.UUID); err != nil {
		t.Fatalf("seed roles: %v", err)
	}
	if err := db.Create(&model.DomainMember{DomainUUID: g.UUID, UserUUID: "moderator-1", RoleName: "moderator"}).Error; err != nil {
		t.Fatalf("seed member: %v", err)
	}
	if err := repository.NewDomainRoleRepository(db).CreateRoleWithPermissions(
		&model.DomainRole{DomainUUID: g.UUID, Name: "moderator"},
		[]string{model.PermRoomDelete},
	); err != nil {
		t.Fatalf("create role: %v", err)
	}
	room := model.Room{Name: "lobby", DomainUUID: g.UUID, CreatedBy: "someone-else"}
	if err := db.Create(&room).Error; err != nil {
		t.Fatalf("seed room: %v", err)
	}

	domainSvc, err := domainsvc.NewDomainService(repository.NewDomainRepository(db), repository.NewDomainRoleRepository(db), nil, repository.NewDomainCasbinAdapter(db))

	if err != nil {

		t.Fatalf("new domain service: %v", err)

	}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "moderator-1")
		c.Set("user_uuid", "moderator-1")
		c.Set("role", "user")
		c.Next()
	})
	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), nil, domainSvc, nil, nil)
	r.POST("/api/v1/room/delete", h.Delete)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/room/delete", strings.NewReader(`{"id":1}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body %s", w.Code, w.Body.String())
	}
}
