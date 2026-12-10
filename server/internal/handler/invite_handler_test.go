package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"GOSpeak/internal/model"
	"GOSpeak/internal/repository"
	"GOSpeak/internal/service/domain"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// stubInviteDomainPerm 是域权限判决桩。
type stubInviteDomainPerm struct{ granted bool }

func (s stubInviteDomainPerm) HasDomainPermission(_, _, _ string) bool { return s.granted }

// stubInviteGlobalPerm 是平台权限判决桩。
type stubInviteGlobalPerm struct{ granted bool }

func (s stubInviteGlobalPerm) HasPermission(_, _ string) bool { return s.granted }

type inviteHandlerEnv struct {
	router *gin.Engine
	db     *gorm.DB
	svc    *domain.InviteService
}

func newInviteHandlerEnv(t *testing.T) *inviteHandlerEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Domain{}, &model.DomainMember{}, &model.DomainInvite{}, &model.DomainInviteRedemption{}, &model.DomainRole{}, &model.DomainRolePermission{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc := domain.NewInviteService(
		repository.NewDomainInviteRepository(db),
		repository.NewDomainRepository(db),
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"jwt-key",
	)
	// 管理端点需要权限判决依赖；测试注入「全部放行」的桩。
	h := NewInviteHandler(svc, stubInviteDomainPerm{granted: true}, stubInviteGlobalPerm{granted: true})
	router := gin.New()
	router.POST("/api/v1/domain/invites/create", h.Create)
	router.POST("/api/v1/domain/invites/list", h.List)
	router.POST("/api/v1/domain/invites/disable", h.Disable)
	router.POST("/api/v1/domain/invites/redemptions", h.Redemptions)
	router.POST("/api/v1/invite/preview", h.Preview)
	return &inviteHandlerEnv{router: router, db: db, svc: svc}
}

func (e *inviteHandlerEnv) seedDomain(t *testing.T) *model.Domain {
	t.Helper()
	d := &model.Domain{Name: "InviteRealm", OwnerUUID: "00000000-0000-0000-0000-000000000001"}
	if err := e.db.Create(d).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	return d
}

func (e *inviteHandlerEnv) post(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	e.router.ServeHTTP(rec, req)
	return rec
}

func TestInviteHandler_Create_ReturnsCode(t *testing.T) {
	env := newInviteHandlerEnv(t)
	d := env.seedDomain(t)
	rec := env.post(t, "/api/v1/domain/invites/create", `{"domain_uuid":"`+d.UUID+`","label":"测试"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Code int                `json:"code"`
		Data model.DomainInvite `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Code != 0 || len(resp.Data.Code) != 36 {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestInviteHandler_Create_RejectsMissingDomain(t *testing.T) {
	env := newInviteHandlerEnv(t)
	rec := env.post(t, "/api/v1/domain/invites/create", `{}`)
	if rec.Code == http.StatusOK {
		t.Fatal("missing domain_uuid must fail")
	}
}

func TestInviteHandler_List_ReturnsInvites(t *testing.T) {
	env := newInviteHandlerEnv(t)
	d := env.seedDomain(t)
	if _, err := env.svc.Create(d.UUID, "a", nil, 0, "u1"); err != nil {
		t.Fatalf("create: %v", err)
	}
	rec := env.post(t, "/api/v1/domain/invites/list", `{"domain_uuid":"`+d.UUID+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			Invites []model.DomainInvite `json:"invites"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Data.Invites) != 1 {
		t.Fatalf("invites = %d, want 1", len(resp.Data.Invites))
	}
}

func TestInviteHandler_Preview_ReturnsDomainWithoutCode(t *testing.T) {
	env := newInviteHandlerEnv(t)
	d := env.seedDomain(t)
	invite, err := env.svc.Create(d.UUID, "", nil, 0, "u1")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	rec := env.post(t, "/api/v1/invite/preview", `{"code":"`+invite.Code+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), invite.Code) {
		t.Fatal("preview must not echo the invite code")
	}
}

// 回归（越权）：停用接口只按 body 的 domain_uuid 判权限，因此必须按 invite_id +
// domain_uuid 联合校验归属，否则 A 域管理员可用 B 域的 invite_id 停掉别人的码。
func TestInviteHandler_Disable_RejectsCrossDomain(t *testing.T) {
	env := newInviteHandlerEnv(t)
	domainA := env.seedDomain(t)
	domainB := env.seedDomain(t)
	inviteB, err := env.svc.Create(domainB.UUID, "b", nil, 0, "owner-b")
	if err != nil {
		t.Fatalf("create invite in B: %v", err)
	}

	body := `{"domain_uuid":"` + domainA.UUID + `","invite_id":` + strconv.FormatUint(uint64(inviteB.ID), 10) + `}`
	rec := env.post(t, "/api/v1/domain/invites/disable", body)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
	// 跨域停用不得产生副作用：B 域的码仍然可校验通过。
	if _, err := env.svc.Validate(inviteB.Code); err != nil {
		t.Fatalf("invite in B must stay usable: %v", err)
	}
}

// 回归（越权）：使用记录查询同样按 invite_id + domain_uuid 校验归属。
func TestInviteHandler_Redemptions_RejectsCrossDomain(t *testing.T) {
	env := newInviteHandlerEnv(t)
	domainA := env.seedDomain(t)
	domainB := env.seedDomain(t)
	inviteB, err := env.svc.Create(domainB.UUID, "b", nil, 0, "owner-b")
	if err != nil {
		t.Fatalf("create invite in B: %v", err)
	}
	if _, err := env.svc.Consume(inviteB.Code, "user-x", true); err != nil {
		t.Fatalf("consume invite in B: %v", err)
	}
	id := strconv.FormatUint(uint64(inviteB.ID), 10)

	crossBody := `{"domain_uuid":"` + domainA.UUID + `","invite_id":` + id + `}`
	rec := env.post(t, "/api/v1/domain/invites/redemptions", crossBody)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-domain status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "user-x") {
		t.Fatal("cross-domain response must not leak redemption rows")
	}

	ownerBody := `{"domain_uuid":"` + domainB.UUID + `","invite_id":` + id + `}`
	rec = env.post(t, "/api/v1/domain/invites/redemptions", ownerBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner-domain status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			Total int64 `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Data.Total != 1 {
		t.Fatalf("total = %d, want 1", resp.Data.Total)
	}
}

func TestInviteHandler_Preview_RejectsInvalidCode(t *testing.T) {
	env := newInviteHandlerEnv(t)
	rec := env.post(t, "/api/v1/invite/preview", `{"code":"`+strings.Repeat("A", 36)+`"}`)
	if rec.Code == http.StatusOK {
		t.Fatal("invalid code must fail")
	}
	if strings.Contains(rec.Body.String(), "InviteRealm") {
		t.Fatal("invalid code must not leak domain info")
	}
}
