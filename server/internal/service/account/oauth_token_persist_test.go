package account

import (
	"GOSpeak/internal/service/testutil"
	"errors"
	"testing"

	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/repository"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func newOAuthPersistTestService(t *testing.T) (*OAuthService, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.OAuthProvider{}, &model.OAuthAccount{}, &model.User{}); err != nil {
		t.Fatalf("migrate oauth models: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	svc := NewOAuthService(
		repository.NewOAuthProviderRepository(db),
		repository.NewOAuthAccountRepository(db),
		repository.NewUserRepository(db),
		true,
	)
	if err := svc.providerRepo.Create(&model.OAuthProvider{Name: "github", Enabled: true}); err != nil {
		t.Fatalf("seed oauth provider: %v", err)
	}
	return svc, db
}

// TestOAuthService_HandleCallback_TokenPersistFailure 复现审查缺陷：
// accountRepo.Update 返回值未检查，token 写库失败仍然返回登录成功。
// 修复后必须返回 INTERNAL_ERROR（而不是把用户放进来）。
func TestOAuthService_HandleCallback_TokenPersistFailure(t *testing.T) {
	ts := oauthFullTestServer(t)
	defer ts.Close()
	svc, db := newOAuthPersistTestService(t)
	configureGithubProvider(t, svc, ts)

	// 第一次回调建号 + 绑定，第二次走「已有绑定，刷新 token」分支。
	if _, err := svc.HandleCallback("github", "code", "verifier"); err != nil {
		t.Fatalf("first HandleCallback: %v", err)
	}

	if err := db.Callback().Update().Before("gorm:update").Register("test:fail_oauth_account_update", func(tx *gorm.DB) {
		if tx.Statement.Schema != nil && tx.Statement.Schema.Table == "oauth_accounts" {
			tx.AddError(errors.New("simulated oauth account update failure"))
		}
	}); err != nil {
		t.Fatalf("register failing callback: %v", err)
	}

	resp, err := svc.HandleCallback("github", "code", "verifier")
	if resp != nil {
		t.Fatalf("must not return a login response when token persistence fails: %+v", resp)
	}
	testutil.CheckAppErrCode(t, err, pkg.INTERNAL_ERROR)
}
