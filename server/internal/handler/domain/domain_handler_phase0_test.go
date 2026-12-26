package domain

import (
	sharedtest "GOSpeak/internal/handler/shared/testutil"
	"testing"

	"GOSpeak/internal/model"
	"GOSpeak/internal/repository"
)

func TestDomainHandler_Update_NonOwnerForbidden(t *testing.T) {
	db, domainSvc := setupDomainHandlerTestDB(t)
	router := setupDomainHandlerRouter(t, domainSvc)

	g := &model.Domain{Name: "Test", OwnerUUID: "owner-1"}
	if err := db.Create(g).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	db.Create(&model.DomainMember{DomainUUID: g.UUID, UserUUID: "member-1", RoleName: "member"})

	w := postDomainJSON(t, router, "/api/v1/domain/update", `{"domain_uuid":"`+g.UUID+`","name":"Hacked"}`, map[string]string{"X-User-UUID": "member-1"})
	resp := parseDomainResp(t, w.Body.String())
	if code := sharedtest.IntCode(resp["code"]); code != 1013 {
		t.Fatalf("expected code 1013, got %d", code)
	}
}

func TestDomainHandler_Update_OwnerSuccess(t *testing.T) {
	db, domainSvc := setupDomainHandlerTestDB(t)
	router := setupDomainHandlerRouter(t, domainSvc)

	g := &model.Domain{Name: "Test", OwnerUUID: "owner-1"}
	if err := db.Create(g).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}

	w := postDomainJSON(t, router, "/api/v1/domain/update", `{"domain_uuid":"`+g.UUID+`","name":"Updated"}`, map[string]string{"X-User-UUID": "owner-1"})
	resp := parseDomainResp(t, w.Body.String())
	if code := sharedtest.IntCode(resp["code"]); code != 0 {
		t.Fatalf("expected code 0, got %d: %s", code, resp["msg"])
	}
	var reloaded model.Domain
	if err := db.Where("uuid = ?", g.UUID).First(&reloaded).Error; err != nil {
		t.Fatalf("reload domain: %v", err)
	}
	if reloaded.Name != "Updated" {
		t.Fatalf("expected persisted name %q, got %q", "Updated", reloaded.Name)
	}
}

func TestDomainHandler_Delete_CallsHook(t *testing.T) {
	db, domainSvc := setupDomainHandlerTestDB(t)
	var deleted string
	h := NewDomainHandler(domainSvc, nil, nil, nil, nil, func(uuid string) { deleted = uuid })

	router := setupDomainHandlerRouter(t, domainSvc)
	router.POST("/api/v1/domain/delete-with-hook", h.Delete)

	g := &model.Domain{Name: "Test", OwnerUUID: "owner-1"}
	if err := db.Create(g).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}

	w := postDomainJSON(t, router, "/api/v1/domain/delete-with-hook", `{"domain_uuid":"`+g.UUID+`"}`, map[string]string{"X-User-UUID": "owner-1"})
	resp := parseDomainResp(t, w.Body.String())
	if code := sharedtest.IntCode(resp["code"]); code != 0 {
		t.Fatalf("expected code 0, got %d: %s", code, resp["msg"])
	}
	if deleted != g.UUID {
		t.Fatalf("expected hook called with %q, got %q", g.UUID, deleted)
	}
}

func TestDomainHandler_Kick_AdminSuccess(t *testing.T) {
	db, domainSvc := setupDomainHandlerTestDB(t)
	router := setupDomainHandlerRouter(t, domainSvc)

	g := &model.Domain{Name: "Test", OwnerUUID: "owner-1"}
	if err := db.Create(g).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	if err := repository.SeedDefaultDomainRoles(db, g.UUID); err != nil {
		t.Fatalf("seed roles: %v", err)
	}
	db.Create(&model.DomainMember{DomainUUID: g.UUID, UserUUID: "admin-1", RoleName: "admin"})
	db.Create(&model.DomainMember{DomainUUID: g.UUID, UserUUID: "member-2", RoleName: "member"})
	if err := domainSvc.ReloadPolicy(); err != nil {
		t.Fatalf("reload policy: %v", err)
	}

	w := postDomainJSON(t, router, "/api/v1/domain/kick", `{"domain_uuid":"`+g.UUID+`","user_uuid":"member-2"}`, map[string]string{"X-User-UUID": "admin-1"})
	resp := parseDomainResp(t, w.Body.String())
	if code := sharedtest.IntCode(resp["code"]); code != 0 {
		t.Fatalf("expected code 0, got %d: %s", code, resp["msg"])
	}
	var kicked int64
	if err := db.Model(&model.DomainMember{}).
		Where("domain_uuid = ? AND user_uuid = ?", g.UUID, "member-2").
		Count(&kicked).Error; err != nil {
		t.Fatalf("count kicked member: %v", err)
	}
	if kicked != 0 {
		t.Fatalf("expected member-2 removed from domain, still %d rows", kicked)
	}
	var admin int64
	if err := db.Model(&model.DomainMember{}).
		Where("domain_uuid = ? AND user_uuid = ?", g.UUID, "admin-1").
		Count(&admin).Error; err != nil {
		t.Fatalf("count admin member: %v", err)
	}
	if admin != 1 {
		t.Fatalf("expected admin-1 to remain a member, got %d rows", admin)
	}
}
