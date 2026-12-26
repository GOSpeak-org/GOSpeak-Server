package account

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
	"time"

	"GOSpeak/internal/config"
	"GOSpeak/internal/logger"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/repository"

	"gorm.io/gorm"
)

const (
	EmailSceneRegister      = "register"
	EmailSceneResetPassword = "reset_password"
	EmailSceneBindEmail     = "bind_email"
	EmailSceneChangeEmail   = "change_email"

	// maxEmailCodeAttempts 单个验证码允许的最大错误次数。
	maxEmailCodeAttempts = 5
)

type EmailVerificationService struct {
	repo          *repository.EmailVerificationCodeRepository
	userRepo      *repository.UserRepository
	emailSvc      *EmailService
	resolveConfig func() (*config.Config, error)
}

func NewEmailVerificationService(repo *repository.EmailVerificationCodeRepository, userRepo *repository.UserRepository, emailSvc *EmailService, resolveConfig func() (*config.Config, error)) *EmailVerificationService {
	return &EmailVerificationService{repo: repo, userRepo: userRepo, emailSvc: emailSvc, resolveConfig: resolveConfig}
}

func (s *EmailVerificationService) IsAvailable() bool {
	return s.emailSvc != nil && s.emailSvc.IsEnabled()
}

func (s *EmailVerificationService) SendCode(email, scene, ip string, userID *uint) (int, error) {
	if !s.IsAvailable() {
		return 0, pkg.NewAppError(pkg.EMAIL_NOT_CONFIGURED)
	}
	if !isSupportedEmailScene(scene) {
		return 0, pkg.NewAppError(pkg.INVALID_PARAMS, "invalid email verification scene")
	}
	email = strings.TrimSpace(strings.ToLower(email))
	if email == "" {
		return 0, pkg.NewAppError(pkg.INVALID_PARAMS, "email is required")
	}

	cfg, err := s.resolveConfig()
	if err != nil {
		return 0, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	ttl, err := time.ParseDuration(cfg.EmailCodeTTL)
	if err != nil || ttl <= 0 {
		ttl = 10 * time.Minute
	}
	cooldown, err := time.ParseDuration(cfg.EmailSendCooldown)
	if err != nil || cooldown <= 0 {
		cooldown = 60 * time.Second
	}

	latest, err := s.repo.GetLatestByEmailAndScene(email, scene)
	if err == nil && latest != nil && time.Since(latest.CreatedAt) < cooldown {
		return 0, pkg.NewAppError(pkg.EMAIL_SEND_TOO_FREQUENT)
	}
	if err != nil && err != gorm.ErrRecordNotFound {
		return 0, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	dailyCount, err := s.repo.CountRecentByEmail(email, time.Now().Add(-24*time.Hour))
	if err != nil {
		return 0, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	if dailyCount >= 10 {
		return 0, pkg.NewAppError(pkg.EMAIL_SEND_TOO_FREQUENT, "daily send limit reached")
	}

	if strings.TrimSpace(ip) != "" {
		ipCount, err := s.repo.CountRecentByIP(ip, time.Now().Add(-1*time.Hour))
		if err != nil {
			return 0, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
		}
		if ipCount >= 20 {
			return 0, pkg.NewAppError(pkg.EMAIL_SEND_TOO_FREQUENT, "ip send limit reached")
		}
	}

	if scene == EmailSceneRegister {
		existing, err := s.userRepo.GetByEmail(email)
		if err == nil && existing != nil {
			return 0, pkg.NewAppError(pkg.EMAIL_ALREADY_EXISTS)
		}
		if err != nil && err != gorm.ErrRecordNotFound {
			return 0, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
		}
	}

	if scene == EmailSceneResetPassword {
		_, err := s.userRepo.GetByEmail(email)
		if err != nil && err != gorm.ErrRecordNotFound {
			return 0, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
		}
		if err == gorm.ErrRecordNotFound {
			return int(ttl.Seconds()), nil
		}
	}

	code, err := generateNumericCode(6)
	if err != nil {
		logger.WithComponent("EmailVerification").WithError(err).Error("[email-verification] generate numeric code failed")
		return 0, pkg.NewAppErrorWithCause(pkg.INTERNAL_ERROR, err, "failed to generate verification code")
	}
	if err := s.repo.Create(&model.EmailVerificationCode{
		Email:        email,
		Scene:        scene,
		CodeHash:     s.hashCode(code, email, scene, cfg.EmailCodeSecret),
		UserID:       userID,
		IPAddress:    ip,
		ExpiresAt:    time.Now().Add(ttl),
		AttemptCount: 0,
	}); err != nil {
		return 0, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	if err := s.emailSvc.SendVerificationCode(email, scene, code); err != nil {
		return 0, err
	}
	return int(ttl.Seconds()), nil
}

func (s *EmailVerificationService) VerifyCode(email, scene, code string) error {
	if !s.IsAvailable() {
		return pkg.NewAppError(pkg.EMAIL_NOT_CONFIGURED)
	}
	email = strings.TrimSpace(strings.ToLower(email))
	if !isSupportedEmailScene(scene) {
		return pkg.NewAppError(pkg.INVALID_PARAMS, "invalid email verification scene")
	}
	record, err := s.repo.GetLatestByEmailAndScene(email, scene)
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return pkg.NewAppError(pkg.EMAIL_CODE_INVALID)
		}
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	if record.UsedAt != nil {
		return pkg.NewAppError(pkg.EMAIL_CODE_ALREADY_USED)
	}
	if time.Now().After(record.ExpiresAt) {
		return pkg.NewAppError(pkg.EMAIL_CODE_EXPIRED)
	}
	if record.AttemptCount >= maxEmailCodeAttempts {
		return pkg.NewAppError(pkg.EMAIL_CODE_MAX_ATTEMPTS)
	}

	cfg, err := s.resolveConfig()
	if err != nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	if record.CodeHash != s.hashCode(code, email, scene, cfg.EmailCodeSecret) {
		return s.recordFailedAttempt(record)
	}
	now := time.Now()
	record.UsedAt = &now
	if err := s.repo.Update(record); err != nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	return nil
}

// recordFailedAttempt 原子累加错误次数，并把结果翻译成对外错误码。
// 写库失败必须上抛 INTERNAL_ERROR：旧实现吞掉错误会让计数不增长，
// 攻击者可以无限次爆破验证码。
func (s *EmailVerificationService) recordFailedAttempt(record *model.EmailVerificationCode) error {
	if record == nil {
		return pkg.NewAppError(pkg.EMAIL_CODE_INVALID)
	}
	count, ok, err := s.repo.IncrementAttemptCount(record.ID, maxEmailCodeAttempts)
	if err != nil {
		logger.WithComponent("EmailVerification").Errorf("[email-verification] increment attempt_count failed: id=%d err=%v", record.ID, err)
		return pkg.NewAppError(pkg.INTERNAL_ERROR, "failed to record verification attempt")
	}
	if !ok || count >= maxEmailCodeAttempts {
		return pkg.NewAppError(pkg.EMAIL_CODE_MAX_ATTEMPTS)
	}
	return pkg.NewAppError(pkg.EMAIL_CODE_INVALID)
}

func (s *EmailVerificationService) VerifyRegisterEmail(email, code string) error {
	return s.VerifyCode(email, EmailSceneRegister, code)
}

func (s *EmailVerificationService) VerifyResetPasswordCode(email, code string) error {
	return s.VerifyCode(email, EmailSceneResetPassword, code)
}

func (s *EmailVerificationService) hashCode(code, email, scene, secret string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%s", code, email, scene, secret)))
	return hex.EncodeToString(sum[:])
}

func isSupportedEmailScene(scene string) bool {
	switch scene {
	case EmailSceneRegister, EmailSceneResetPassword, EmailSceneBindEmail, EmailSceneChangeEmail:
		return true
	default:
		return false
	}
}

// generateNumericCode 生成固定长度的数字验证码。
// 随机源失败必须上抛：返回 000000 之类的固定码会让验证码形同虚设。
func generateNumericCode(length int) (string, error) {
	if length <= 0 {
		return "", fmt.Errorf("invalid numeric code length %d", length)
	}
	max := 1
	for range length {
		max *= 10
	}
	min := max / 10
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max-min)))
	if err != nil {
		return "", fmt.Errorf("crypto/rand failed: %w", err)
	}
	value := int(n.Int64()) + min
	return fmt.Sprintf("%0*d", length, value), nil
}
