package account

import (
	"GOSpeak/internal/service/testutil"
	"errors"
	"sync"
	"testing"
	"time"

	"GOSpeak/internal/config"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/repository"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

const testEmailCodeSecret = "test-secret"

func newEmailVerificationAttemptService(t *testing.T) (*EmailVerificationService, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.EmailVerificationCode{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	cfg := &config.Config{
		EmailEnabled:    true,
		SMTPHost:        "smtp.test",
		SMTPPort:        "587",
		SMTPUsername:    "test",
		SMTPPassword:    "test",
		SMTPFrom:        "noreply@test.local",
		EmailCodeSecret: testEmailCodeSecret,
		EmailCodeTTL:    "10m",
	}
	resolve := func() (*config.Config, error) { return cfg, nil }
	svc := NewEmailVerificationService(
		repository.NewEmailVerificationCodeRepository(db),
		repository.NewUserRepository(db),
		NewEmailService(resolve),
		resolve,
	)
	return svc, db
}

func seedEmailVerificationCode(t *testing.T, svc *EmailVerificationService, db *gorm.DB, email, scene, code string) *model.EmailVerificationCode {
	t.Helper()
	rec := &model.EmailVerificationCode{
		Email:     email,
		Scene:     scene,
		CodeHash:  svc.hashCode(code, email, scene, testEmailCodeSecret),
		ExpiresAt: time.Now().Add(10 * time.Minute),
	}
	if err := db.Create(rec).Error; err != nil {
		t.Fatalf("seed code: %v", err)
	}
	return rec
}

// TestEmailVerification_AttemptCountIsAtomic 复现审查缺陷：
// 旧实现是「读 → AttemptCount++ → Save」的读改写，并发错误校验会互相覆盖计数，
// 攻击者可用并发请求把 5 次上限变成无限次。
func TestEmailVerification_AttemptCountIsAtomic(t *testing.T) {
	svc, db := newEmailVerificationAttemptService(t)
	seedEmailVerificationCode(t, svc, db, "victim@example.com", EmailSceneRegister, "123456")

	const attempts = 20
	var wg sync.WaitGroup
	errs := make([]error, attempts)
	start := make(chan struct{})
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = svc.VerifyCode("victim@example.com", EmailSceneRegister, "000000")
		}(i)
	}
	close(start)
	wg.Wait()

	var rec model.EmailVerificationCode
	if err := db.First(&rec).Error; err != nil {
		t.Fatalf("reload code: %v", err)
	}
	if rec.AttemptCount != maxEmailCodeAttempts {
		t.Fatalf("attempt_count = %d, want exactly %d (并发累加不能丢计数，也不能超过上限)",
			rec.AttemptCount, maxEmailCodeAttempts)
	}
	for i, err := range errs {
		var appErr *pkg.AppError
		if !errors.As(err, &appErr) {
			t.Fatalf("attempt %d: expected AppError, got %v", i, err)
		}
		if appErr.Code != pkg.EMAIL_CODE_INVALID && appErr.Code != pkg.EMAIL_CODE_MAX_ATTEMPTS {
			t.Fatalf("attempt %d: unexpected code %d (%v)", i, appErr.Code, err)
		}
	}

	// 达到上限后，即使这次提交的是正确验证码也必须被拒绝（不能靠猜重新获得机会）。
	testutil.CheckAppErrCode(t, svc.VerifyCode("victim@example.com", EmailSceneRegister, "123456"), pkg.EMAIL_CODE_MAX_ATTEMPTS)
}

// TestEmailVerification_AttemptCountWriteFailureIsReported 复现审查缺陷：
// 旧实现在写库失败时 _ = s.repo.Update(record) 吞掉错误，计数不增长即可无限爆破。
// 修复后必须把写库失败翻译成 INTERNAL_ERROR。
func TestEmailVerification_AttemptCountWriteFailureIsReported(t *testing.T) {
	svc, db := newEmailVerificationAttemptService(t)
	seedEmailVerificationCode(t, svc, db, "victim@example.com", EmailSceneRegister, "123456")

	if err := db.Callback().Update().Before("gorm:update").Register("test:fail_email_code_update", func(tx *gorm.DB) {
		tx.AddError(errors.New("simulated write failure"))
	}); err != nil {
		t.Fatalf("register failing callback: %v", err)
	}

	err := svc.VerifyCode("victim@example.com", EmailSceneRegister, "000000")
	testutil.CheckAppErrCode(t, err, pkg.INTERNAL_ERROR)

	var rec model.EmailVerificationCode
	if err := db.First(&rec).Error; err != nil {
		t.Fatalf("reload code: %v", err)
	}
	if rec.AttemptCount != 0 {
		t.Fatalf("attempt_count = %d, want 0 (写入失败时不得假装已累加)", rec.AttemptCount)
	}
}
