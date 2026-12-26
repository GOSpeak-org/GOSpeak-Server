package server

import (
	"testing"

	"GOSpeak/internal/middleware"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/policy"
	"GOSpeak/internal/protocol"
	"GOSpeak/internal/ws"
)

type fakeWSClient struct {
	id     string
	claims *pkg.Claims
}

func (c *fakeWSClient) ID() string                                        { return c.id }
func (c *fakeWSClient) Claims() *pkg.Claims                               { return c.claims }
func (c *fakeWSClient) Send(v interface{}) bool                           { return true }
func (c *fakeWSClient) SendACK(id, event string, data interface{})        {}
func (c *fakeWSClient) SendErrorACK(id, event string, code int, m string) {}
func (c *fakeWSClient) Close()                                            {}

// 回归「策略契约 ↔ 传输通道」：/ws 绕过 Gin 的 BanCheck，
// 逐事件判决必须在每条上行消息上重新执行，不能只在建连时判一次。
func TestNewWSPolicyGuard_BanRoleRejectedOnEveryEvent(t *testing.T) {
	guard := newWSPolicyGuard(policy.NewEngine(), func(clientID string) string { return "dom-1" })
	client := &fakeWSClient{
		id: "conn-1",
		claims: &pkg.Claims{
			UserUUID:  "banned-1",
			Username:  "banned",
			Role:      "ban",
			TokenType: pkg.AccessTokenType,
		},
	}

	for _, event := range []string{protocol.EventMessageSend, protocol.EventPrivateSend, protocol.EventTyping} {
		d := guard(client, ws.Message{Event: event})
		if d.Code != pkg.USER_BANNED || !d.Terminate {
			t.Errorf("event %q for ban role must be USER_BANNED + terminate, got %+v", event, d)
		}
	}
}

func TestNewWSPolicyGuard_NormalUserUnaffected(t *testing.T) {
	guard := newWSPolicyGuard(policy.NewEngine(), func(string) string { return "" })
	client := &fakeWSClient{id: "conn-1", claims: &pkg.Claims{UserUUID: "user-1", Role: "user"}}

	for _, event := range []string{protocol.EventPrivateSend, protocol.EventMessageSend, protocol.EventTyping} {
		if d := guard(client, ws.Message{Event: event}); d.Code != pkg.SUCCESS {
			t.Errorf("event %q must pass for normal user, got %+v", event, d)
		}
	}
}

func TestNewWSPolicyGuard_MissingClaimsRejected(t *testing.T) {
	guard := newWSPolicyGuard(policy.NewEngine(), func(string) string { return "" })
	if d := guard(&fakeWSClient{id: "conn-1"}, ws.Message{Event: protocol.EventTyping}); d.Code != pkg.TOKEN_NOT_EXIST {
		t.Fatalf("connection without claims must be rejected, got %+v", d)
	}
}

func TestConnectPolicy_NoPasswordGate(t *testing.T) {
	engine := policy.NewEngine()
	admin := &pkg.Claims{UserUUID: "admin-1", Username: "admin", Role: "admin", TokenType: pkg.AccessTokenType}

	// 默认口令只由前端「可跳过」的改密弹窗提示，服务端不得拦截 WS 建连。
	middleware.Configure(middleware.Dependencies{
		DefaultPasswordChecker: func(string) (bool, error) { return true, nil },
	})
	cfg := &ws.UpgraderConfig{}
	installWSPolicy(engine, ws.NewHandlerRegistry(), cfg, nil)
	if code, _ := cfg.ConnectPolicy(admin); code != pkg.SUCCESS {
		t.Errorf("password gate must not block WS, got %d", code)
	}
}
