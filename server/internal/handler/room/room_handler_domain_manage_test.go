package room

import (
	sharedtest "GOSpeak/internal/handler/shared/testutil"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"GOSpeak/internal/middleware"
	"GOSpeak/internal/model"
	"GOSpeak/internal/permcode"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/repository"
	"GOSpeak/internal/service/account"
	domainsvc "GOSpeak/internal/service/domain"
	roomsvc "GOSpeak/internal/service/room"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func newRoomDomainManageEnv(t *testing.T, userUUID, roleName, createdBy string, createRole bool, rolePerms []string) (*gorm.DB, *model.Domain, *domainsvc.DomainService, uint) {
	t.Helper()
	gin.SetMode(gin.TestMode)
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
		&model.Permission{},
		&model.RolePermission{},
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
	if createRole {
		if err := repository.NewDomainRoleRepository(db).CreateRoleWithPermissions(
			&model.DomainRole{DomainUUID: domain.UUID, Name: roleName},
			rolePerms,
		); err != nil {
			t.Fatalf("create role %s: %v", roleName, err)
		}
	}
	if err := db.Create(&model.DomainMember{DomainUUID: domain.UUID, UserUUID: userUUID, RoleName: roleName}).Error; err != nil {
		t.Fatalf("seed member: %v", err)
	}
	room := model.Room{Name: "lobby", DomainUUID: domain.UUID, CreatedBy: createdBy}
	if err := db.Create(&room).Error; err != nil {
		t.Fatalf("seed room: %v", err)
	}
	domainSvc, err := domainsvc.NewDomainService(repository.NewDomainRepository(db), repository.NewDomainRoleRepository(db), nil, repository.NewDomainCasbinAdapter(db))
	if err != nil {
		t.Fatalf("new domain service: %v", err)
	}
	return db, domain, domainSvc, room.ID
}

func postRoomJSON(t *testing.T, r *gin.Engine, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func roomResponseCode(t *testing.T, w *httptest.ResponseRecorder) int {
	t.Helper()
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return sharedtest.IntCode(resp["code"])
}

func TestRoomHandler_Update_AllowsDomainRolePermission(t *testing.T) {
	middleware.SetDomainChecker(func(_, _ string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	db, _, domainSvc, roomID := newRoomDomainManageEnv(t, "mod-1", "moderator", "someone-else", true, []string{model.PermRoomUpdate})
	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), nil, domainSvc, nil, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "mod-1")
		c.Set("user_uuid", "mod-1")
		c.Set("role", "user")
		c.Next()
	})
	r.POST("/room/update", h.Update)

	w := postRoomJSON(t, r, "/room/update", `{"id":`+strconv.FormatUint(uint64(roomID), 10)+`,"name":"renamed"}`)
	if code := roomResponseCode(t, w); code != 0 {
		t.Fatalf("expected code 0 without global permission, got %d: %s", code, w.Body.String())
	}
	var persisted model.Room
	if err := db.First(&persisted, roomID).Error; err != nil {
		t.Fatalf("reload room: %v", err)
	}
	if persisted.Name != "renamed" {
		t.Fatalf("expected persisted room name %q, got %q", "renamed", persisted.Name)
	}
}

func TestRoomHandler_Delete_DomainPermissionDoesNotFallBackToGlobal(t *testing.T) {
	middleware.SetDomainChecker(func(_, _ string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	db, _, domainSvc, roomID := newRoomDomainManageEnv(t, "guest-1", model.DomainRoleMember, "someone-else", false, nil)

	permRepo := repository.NewPermissionRepository(db)
	for _, perm := range model.DefaultPermissions {
		if err := permRepo.CreateIfNotExists(&perm); err != nil {
			t.Fatalf("seed permission %s: %v", perm.Code, err)
		}
	}
	if err := permRepo.SeedRolePermissionsIfEmpty("user", []string{model.PermRoomDelete}); err != nil {
		t.Fatalf("seed global role permission: %v", err)
	}
	permSvc, err := account.NewPermissionService(permRepo, repository.NewCasbinAdapter(db))
	if err != nil {
		t.Fatalf("new permission service: %v", err)
	}
	if err := permSvc.LoadCache(); err != nil {
		t.Fatalf("load permission cache: %v", err)
	}
	if !permSvc.HasPermission("user", model.PermRoomDelete) {
		t.Fatal("test precondition: global user role must have room:delete")
	}

	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), permSvc, domainSvc, nil, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "guest-1")
		c.Set("user_uuid", "guest-1")
		c.Set("role", "user")
		c.Next()
	})
	r.POST("/room/delete", h.Delete)

	w := postRoomJSON(t, r, "/room/delete", `{"id":`+strconv.FormatUint(uint64(roomID), 10)+`}`)
	if code := roomResponseCode(t, w); code != 1013 {
		t.Fatalf("expected 1013 (no global fallback for domain room), got %d: %s", code, w.Body.String())
	}
}

func TestRoomHandler_Update_BotClaimsMissingPermissionDoesNotFallBackToGlobal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.Room{}, &model.Permission{}, &model.RolePermission{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	room := model.Room{Name: "lobby", DomainUUID: "", CreatedBy: "someone-else"}
	if err := db.Create(&room).Error; err != nil {
		t.Fatalf("seed room: %v", err)
	}

	permRepo := repository.NewPermissionRepository(db)
	for _, perm := range model.DefaultPermissions {
		if err := permRepo.CreateIfNotExists(&perm); err != nil {
			t.Fatalf("seed permission %s: %v", perm.Code, err)
		}
	}
	if err := permRepo.SeedRolePermissionsIfEmpty("user", []string{model.PermRoomUpdate}); err != nil {
		t.Fatalf("seed global role permission: %v", err)
	}
	permSvc, err := account.NewPermissionService(permRepo, repository.NewCasbinAdapter(db))
	if err != nil {
		t.Fatalf("new permission service: %v", err)
	}
	if err := permSvc.LoadCache(); err != nil {
		t.Fatalf("load permission cache: %v", err)
	}
	if !permSvc.HasPermission("user", model.PermRoomUpdate) {
		t.Fatal("test precondition: global user role must have room:update")
	}

	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), permSvc, nil, nil, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "bot-1")
		c.Set("user_uuid", "bot-1")
		c.Set("role", "user")
		c.Set("claims", &pkg.Claims{Role: "user", Permissions: []string{permcode.PermRoomRead}})
		c.Next()
	})
	r.POST("/room/update", h.Update)

	w := postRoomJSON(t, r, "/room/update", `{"id":`+strconv.FormatUint(uint64(room.ID), 10)+`,"name":"renamed"}`)
	if code := roomResponseCode(t, w); code != 1013 {
		t.Fatalf("expected 1013 when claims lack room:update despite global role: got %d: %s", code, w.Body.String())
	}
}

func TestRoomHandler_Get_DomainReadPermissionRequired(t *testing.T) {
	middleware.SetDomainChecker(func(_, _ string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	db, _, domainSvc, roomID := newRoomDomainManageEnv(t, "viewer-1", "viewer", "someone-else", true, nil)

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

	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), permSvc, domainSvc, nil, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "viewer-1")
		c.Set("user_uuid", "viewer-1")
		c.Set("role", "user")
		c.Next()
	})
	r.POST("/room/get", h.Get)

	w := postRoomJSON(t, r, "/room/get", `{"id":`+strconv.FormatUint(uint64(roomID), 10)+`}`)
	if code := roomResponseCode(t, w); code != 1013 {
		t.Fatalf("expected 1013 without domain room:read, got %d: %s", code, w.Body.String())
	}
}

func TestRoomHandler_List_DomainReadPermissionRequired(t *testing.T) {
	middleware.SetDomainChecker(func(_, _ string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	db, domain, domainSvc, _ := newRoomDomainManageEnv(t, "viewer-1", "viewer", "someone-else", true, nil)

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

	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), permSvc, domainSvc, nil, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "viewer-1")
		c.Set("user_uuid", "viewer-1")
		c.Set("role", "user")
		c.Set("domain_uuid", domain.UUID)
		c.Next()
	})
	r.POST("/room/list", h.List)

	w := postRoomJSON(t, r, "/room/list", `{}`)
	if code := roomResponseCode(t, w); code != 1013 {
		t.Fatalf("expected 1013 without domain room:read, got %d: %s", code, w.Body.String())
	}
}

func TestRoomHandler_Get_AllowsDomainRoleWithoutGlobalPermission(t *testing.T) {
	middleware.SetDomainChecker(func(_, _ string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	db, _, domainSvc, roomID := newRoomDomainManageEnv(t, "reader-1", "reader", "someone-else", true, []string{model.PermRoomRead})
	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), nil, domainSvc, nil, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "reader-1")
		c.Set("user_uuid", "reader-1")
		c.Set("role", "user")
		c.Next()
	})
	r.POST("/room/get", h.Get)

	w := postRoomJSON(t, r, "/room/get", `{"id":`+strconv.FormatUint(uint64(roomID), 10)+`}`)
	if code := roomResponseCode(t, w); code != 0 {
		t.Fatalf("expected code 0 via domain room:read, got %d: %s", code, w.Body.String())
	}
}

func TestRoomHandler_List_AllowsDomainRoleWithoutGlobalPermission(t *testing.T) {
	middleware.SetDomainChecker(func(_, _ string) bool { return true })
	t.Cleanup(func() { middleware.SetDomainChecker(nil) })

	db, domain, domainSvc, _ := newRoomDomainManageEnv(t, "reader-1", "reader", "someone-else", true, []string{model.PermRoomRead})
	h := NewRoomHandler(roomsvc.NewRoomService(repository.NewRoomRepository(db)), nil, domainSvc, nil, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "reader-1")
		c.Set("user_uuid", "reader-1")
		c.Set("role", "user")
		c.Set("domain_uuid", domain.UUID)
		c.Next()
	})
	r.POST("/room/list", h.List)

	w := postRoomJSON(t, r, "/room/list", `{}`)
	if code := roomResponseCode(t, w); code != 0 {
		t.Fatalf("expected code 0 via domain room:read, got %d: %s", code, w.Body.String())
	}
}
