package service

import (
	"testing"

	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"

	"gorm.io/gorm"
)

// consumeInviteDuringValidation 模拟并发兑换：Validate 读到「还有额度」之后、
// ConsumeUse 条件更新之前，邀请码被别人用掉。这条路径才会走到
// 「主事务里写失败兑换记录」的分支。用一次性的查询回调精确复现该窗口。
func consumeInviteDuringValidation(t *testing.T, db *gorm.DB, invite *model.DomainInvite) {
	t.Helper()
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	consumed := false
	if err := db.Callback().Query().After("gorm:query").Register("test:consume_invite_during_validation", func(tx *gorm.DB) {
		if consumed || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "domain_invites" {
			return
		}
		consumed = true
		if err := db.Session(&gorm.Session{NewDB: true}).Model(&model.DomainInvite{}).
			Where("id = ?", invite.ID).
			UpdateColumn("used_count", invite.MaxUses).Error; err != nil {
			t.Fatalf("consume invite during validation: %v", err)
		}
	}); err != nil {
		t.Fatalf("register query callback: %v", err)
	}
}

// TestInviteJoinService_RegisterJoin_FailureRedemptionIsAudited 复现审查缺陷：
// 失败兑换记录写在必然回滚的主事务里并 _ = 吞错，审计永远不落库。
// 修复后失败记录必须在主事务回滚之后用独立事务写入。
func TestInviteJoinService_RegisterJoin_FailureRedemptionIsAudited(t *testing.T) {
	svc, _, db := setupInviteJoinService(t)
	_, invite := seedJoinInviteDomain(t, db, false)
	invite.MaxUses = 1
	if err := db.Save(invite).Error; err != nil {
		t.Fatalf("set max uses: %v", err)
	}
	consumeInviteDuringValidation(t, db, invite)

	_, err := svc.RegisterAndJoin(&InviteRegisterRequest{
		Code: invite.Code, Username: "tooLate", Password: "password123",
	})
	if !pkg.IsCode(err, pkg.INVALID_PARAMS) {
		t.Fatalf("err = %v, want INVALID_PARAMS", err)
	}

	var redemptions []model.DomainInviteRedemption
	if err := db.Where("invite_id = ? AND success = ?", invite.ID, false).Find(&redemptions).Error; err != nil {
		t.Fatalf("query redemptions: %v", err)
	}
	if len(redemptions) != 1 {
		t.Fatalf("want exactly 1 failure redemption persisted, got %d", len(redemptions))
	}
	if redemptions[0].FailReason != model.InviteFailExhausted {
		t.Fatalf("fail_reason = %q, want %q", redemptions[0].FailReason, model.InviteFailExhausted)
	}

	// 主事务仍然必须回滚：用户名没有被占用。
	var users int64
	if err := db.Model(&model.User{}).Where("name = ?", "tooLate").Count(&users).Error; err != nil {
		t.Fatalf("count users: %v", err)
	}
	if users != 0 {
		t.Fatalf("failed registration must not create a user, found %d", users)
	}
}

// TestInviteJoinService_Join_FailureRedemptionIsAudited 覆盖已登录加入的失败分支。
func TestInviteJoinService_Join_FailureRedemptionIsAudited(t *testing.T) {
	svc, _, db := setupInviteJoinService(t)
	d, invite := seedJoinInviteDomain(t, db, false)
	invite.MaxUses = 1
	if err := db.Save(invite).Error; err != nil {
		t.Fatalf("set max uses: %v", err)
	}
	user := &model.User{Name: "joiner"}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("seed user: %v", err)
	}
	consumeInviteDuringValidation(t, db, invite)

	_, err := svc.Join(user.UUID, &InviteJoinRequest{Code: invite.Code})
	if !pkg.IsCode(err, pkg.INVALID_PARAMS) {
		t.Fatalf("err = %v, want INVALID_PARAMS", err)
	}

	var redemptions []model.DomainInviteRedemption
	if err := db.Where("invite_id = ? AND user_uuid = ? AND success = ?", invite.ID, user.UUID, false).
		Find(&redemptions).Error; err != nil {
		t.Fatalf("query redemptions: %v", err)
	}
	if len(redemptions) != 1 {
		t.Fatalf("want exactly 1 failure redemption persisted, got %d", len(redemptions))
	}
	if redemptions[0].FailReason != model.InviteFailExhausted {
		t.Fatalf("fail_reason = %q, want %q", redemptions[0].FailReason, model.InviteFailExhausted)
	}

	// 入域写入仍随主事务回滚。
	if _, err := svc.domainRepo.GetMember(d.UUID, user.UUID); err == nil {
		t.Fatal("failed join must not create a domain member")
	}
}
