// Package account 业务逻辑层，协调 repository 和外部服务完成核心业务。
package account

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"GOSpeak/internal/authstate"
	"GOSpeak/internal/logger"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/repository"

	"github.com/aarondl/authboss/v3"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// authbossHasher is the configured Authboss password hasher. It intentionally
// uses the same bcrypt format already present in the users table, so existing
// accounts remain valid without migration.
var authbossHasher = authboss.NewBCryptHasher(12)

// dummyPasswordHash is compared against on unknown-user login so the password
// check takes the same time regardless of whether the account exists, closing
// the user-enumeration timing side channel.
var dummyPasswordHash = func() string {
	h, _ := authbossHasher.GenerateHash("gospeak-dummy-password")
	return h
}()

// SetBcryptCost overrides the bcrypt work factor (default 12). Called once
// from the composition root with the loaded config.
func SetBcryptCost(cost int) {
	if cost < bcrypt.MinCost || cost > bcrypt.MaxCost {
		return
	}
	authbossHasher = authboss.NewBCryptHasher(cost)
}

// HashPassword hashes a plaintext password with the configured hasher.
// Exported for domain join flows that create users outside AuthService.
func HashPassword(password string) (string, error) {
	return authbossHasher.GenerateHash(password)
}

// DefaultAdminPassword 初始管理员默认密码（admin / admin123）。
// seedAdminUser 与 Login/FirstChangePassword 的 need_change_password 检测共用此常量。
const DefaultAdminPassword = "admin123"

// minPasswordLength 新密码最短长度。
const minPasswordLength = 8

// validateNewPassword 校验新密码强度；当前仅约束最小长度。
func ValidateNewPassword(password string) error {
	if utf8.RuneCountInString(password) < minPasswordLength {
		return pkg.NewAppError(pkg.INVALID_PARAMS, fmt.Sprintf("password must be at least %d characters", minPasswordLength))
	}
	return nil
}

// AuthService 认证服务，处理登录、注册和 Token 刷新。
type AuthService struct {
	userRepo                 *repository.UserRepository
	emailConfigService       *EmailConfigService
	emailVerificationService *EmailVerificationService
	onTokenVersionChanged    func(userUUID string)
}

func NewAuthService(userRepo *repository.UserRepository, emailConfigService *EmailConfigService, emailVerificationService *EmailVerificationService) *AuthService {
	return &AuthService{userRepo: userRepo, emailConfigService: emailConfigService, emailVerificationService: emailVerificationService}
}

// SetTokenVersionInvalidator 注入 token 版本缓存失效回调（组合根传入 middleware.InvalidateTokenVersion）。
// 所有递增 TokenVersion 的路径在写库成功后主动调用，消除缓存旧值窗口。
func (s *AuthService) SetTokenVersionInvalidator(fn func(userUUID string)) {
	s.onTokenVersionChanged = fn
}

func (s *AuthService) invalidateTokenVersion(userUUID string) {
	if s.onTokenVersionChanged != nil {
		s.onTokenVersionChanged(userUUID)
	}
}

// LoginRequest 用户名密码登录请求体。
type LoginRequest struct {
	Username string `json:"username" binding:"required"`
	Password string `json:"password" binding:"required"`
}

// RegisterRequest 新用户注册请求体。
type RegisterRequest struct {
	Username  string `json:"username" binding:"required"`
	Password  string `json:"password" binding:"required"`
	Email     string `json:"email"`
	EmailCode string `json:"email_code"`
}

// AuthResponse 认证成功后的统一返回结构，包含双 Token 和用户信息。
type AuthResponse struct {
	Token              string     `json:"access_token"`
	RefreshToken       string     `json:"refresh_token"`
	User               model.User `json:"user"`
	NeedChangePassword bool       `json:"need_change_password"`
	ExpiresIn          int64      `json:"expires_in"`
}

// RefreshResponse refresh 成功后返回的新双 Token。
type RefreshResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// Login 用户名密码登录：查用户 → bcrypt 比对密码 → 生成 Token 对。
func (s *AuthService) Login(req *LoginRequest) (*AuthResponse, error) {
	user, err := s.userRepo.GetByName(req.Username)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			_ = authbossHasher.CompareHashAndPassword(dummyPasswordHash, req.Password)
			return nil, pkg.NewAppError(pkg.USER_NOT_FOUND, "invalid credentials")
		}
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	if err := authbossHasher.CompareHashAndPassword(user.Password, req.Password); err != nil {
		return nil, pkg.NewAppError(pkg.INVALID_PASSWORD, "invalid credentials")
	}

	if user.IsBanned() || model.HasBanRole(user.Role) {
		return nil, pkg.NewAppError(pkg.USER_BANNED)
	}

	tokens, err := s.issueTokens(user)
	if err != nil {
		return nil, err
	}

	needChange := user.Role == model.RoleAdmin && authbossHasher.CompareHashAndPassword(user.Password, DefaultAdminPassword) == nil

	return &AuthResponse{
		Token:              tokens.Access,
		RefreshToken:       tokens.Refresh,
		User:               *user,
		NeedChangePassword: needChange,
		ExpiresIn:          pkg.AccessTokenExpiresIn(),
	}, nil
}

// Register 新用户注册：查重名 → bcrypt 哈希密码 → 入库 → 生成 Token 对。
func (s *AuthService) Register(req *RegisterRequest) (*AuthResponse, error) {
	existing, _ := s.userRepo.GetByName(req.Username)
	if existing != nil {
		return nil, pkg.NewAppError(pkg.USERNAME_EXISTS)
	}

	if s.emailConfigService != nil && s.emailConfigService.IsVerificationAvailable() {
		if req.Email == "" || req.EmailCode == "" {
			return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "email and email_code are required")
		}
		existingByEmail, err := s.userRepo.GetByEmail(req.Email)
		if err == nil && existingByEmail != nil {
			return nil, pkg.NewAppError(pkg.EMAIL_ALREADY_EXISTS)
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
		}
		if s.emailVerificationService == nil {
			return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, "email verification service is not initialized")
		}
		if err := s.emailVerificationService.VerifyRegisterEmail(req.Email, req.EmailCode); err != nil {
			return nil, err
		}
	}
	if err := ValidateNewPassword(req.Password); err != nil {
		return nil, err
	}

	hashedPwd, err := authbossHasher.GenerateHash(req.Password)
	if err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	user := &model.User{
		Name:          req.Username,
		Password:      hashedPwd,
		Role:          "user",
		Email:         req.Email,
		EmailVerified: req.Email != "" && s.emailConfigService != nil && s.emailConfigService.IsVerificationAvailable(),
	}
	if err := s.userRepo.Create(user); err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			// 并发注册时唯一索引兜底；错误文本区分是用户名还是邮箱撞上。
			if strings.Contains(strings.ToLower(err.Error()), "email") {
				return nil, pkg.NewAppError(pkg.EMAIL_ALREADY_EXISTS)
			}
			return nil, pkg.NewAppError(pkg.USERNAME_EXISTS)
		}
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	tokens, err := s.issueTokens(user)
	if err != nil {
		return nil, err
	}

	return &AuthResponse{
		Token:        tokens.Access,
		RefreshToken: tokens.Refresh,
		User:         *user,
		ExpiresIn:    pkg.AccessTokenExpiresIn(),
	}, nil
}

// RefreshAccessForUserUUID 按用户 UUID 重载最新身份并签发 access_token（供已鉴权的 /auth/refresh 使用）。
func (s *AuthService) RefreshAccessForUserUUID(userUUID string) (string, error) {
	user, err := s.userRepo.GetByUUID(userUUID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", pkg.NewAppError(pkg.USER_NOT_FOUND)
		}
		return "", pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	if user.IsBanned() || model.HasBanRole(user.Role) {
		return "", pkg.NewAppError(pkg.USER_BANNED)
	}
	token, err := pkg.GenerateToken(user.Name, user.DisplayName, user.UUID, user.Role, user.TokenVersion)
	if err != nil {
		return "", pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	return token, nil
}

// RefreshFromToken 解析 refresh_token，校验黑名单/版本/封禁后，按库内最新用户信息签发 access_token。
// RefreshFromToken 校验并轮换 refresh_token：重放同 family 旧 token 时吊销整族并返回 TOKEN_REVOKED。
// 成功时返回新的 access_token + 轮换到新 family 的 refresh_token。
func (s *AuthService) RefreshFromToken(refreshToken string) (*RefreshResponse, error) {
	claims, err := pkg.ParseToken(refreshToken)
	if err != nil {
		return nil, pkg.NewAppError(pkg.TOKEN_WRONG, "invalid refresh token")
	}
	if pkg.IsTokenExpired(claims) {
		return nil, pkg.NewAppError(pkg.TOKEN_EXPIRED, "refresh token expired")
	}
	if !pkg.IsRefreshToken(claims) {
		return nil, pkg.NewAppError(pkg.TOKEN_WRONG, "invalid refresh token")
	}
	if revoked, err := authstate.IsBlacklistedErr(claims.ID); err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, "blacklist store unavailable")
	} else if revoked {
		return nil, pkg.NewAppError(pkg.TOKEN_REVOKED)
	}
	if claims.UserUUID == "" {
		return nil, pkg.NewAppError(pkg.TOKEN_WRONG, "invalid refresh token")
	}

	user, err := s.userRepo.GetByUUID(claims.UserUUID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, pkg.NewAppError(pkg.USER_NOT_FOUND)
		}
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	if user.IsBanned() || model.HasBanRole(user.Role) {
		return nil, pkg.NewAppError(pkg.USER_BANNED)
	}
	if user.TokenVersion != claims.TokenVersion {
		return nil, pkg.NewAppError(pkg.TOKEN_REVOKED)
	}

	family := claims.RefreshFamily
	if family == "" {
		// 无 family 的历史 refresh token 已退役（2026-11，超过 JWT_REFRESH_TTL
		// 后自然绝迹）：直接拒绝，客户端重新登录换取带 family 的新 token。
		return nil, pkg.NewAppError(pkg.TOKEN_REVOKED)
	}

	// family 已用说明旧 token 被重放，吊销整族后拒绝本次刷新
	used, err := authstate.IsRefreshFamilyUsed(family)
	if err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, "refresh family store unavailable")
	}
	if used {
		if err := authstate.RevokeRefreshFamily(family); err != nil {
			logger.WithComponent("Auth").WithError(err).Warn("revoke refresh family on replay")
		}
		return nil, pkg.NewAppError(pkg.TOKEN_REVOKED)
	}

	// 原子抢占 family；失败说明并发刷新或重放，同样吊销整族
	marked, err := authstate.MarkRefreshFamilyUsed(family)
	if err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, "refresh family store unavailable")
	}
	if !marked {
		if err := authstate.RevokeRefreshFamily(family); err != nil {
			logger.WithComponent("Auth").WithError(err).Warn("revoke refresh family on concurrent refresh")
		}
		return nil, pkg.NewAppError(pkg.TOKEN_REVOKED)
	}

	// 使用库内最新身份，避免 JWT 内旧 role/displayName 续签
	access, err := pkg.GenerateToken(user.Name, user.DisplayName, user.UUID, user.Role, user.TokenVersion)
	if err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	nextFamily, err := pkg.GenerateRefreshFamily()
	if err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	nextRefresh, err := pkg.GenerateRefreshTokenWithFamily(user.Name, user.DisplayName, user.UUID, user.Role, user.TokenVersion, nextFamily)
	if err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	return &RefreshResponse{AccessToken: access, RefreshToken: nextRefresh, ExpiresIn: pkg.AccessTokenExpiresIn()}, nil
}

// Logout 将 access（及可选 refresh）加入黑名单；黑名单写失败必须上抛，
// 避免共享存储瞬时故障时登出静默“成功”而 token 仍有效。
func (s *AuthService) Logout(accessClaims *pkg.Claims, refreshToken string) error {
	if accessClaims == nil {
		return nil
	}
	if err := s.BlacklistToken(accessClaims); err != nil {
		return pkg.NewAppErrorWithCause(pkg.INTERNAL_ERROR, err, "blacklist access token failed")
	}
	if refreshToken != "" {
		if refreshClaims, err := pkg.ParseToken(refreshToken); err == nil {
			if err := s.BlacklistToken(refreshClaims); err != nil {
				return pkg.NewAppErrorWithCause(pkg.INTERNAL_ERROR, err, "blacklist refresh token failed")
			}
		}
	}
	return nil
}

// ChangePassword 修改密码（需验证旧密码）。改密后递增 TokenVersion 使旧 token 失效。
func (s *AuthService) ChangePassword(username, oldPassword, newPassword string) error {
	user, err := s.userRepo.GetByName(username)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return pkg.NewAppError(pkg.USER_NOT_FOUND)
		}
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	if err := authbossHasher.CompareHashAndPassword(user.Password, oldPassword); err != nil {
		return pkg.NewAppError(pkg.INVALID_PASSWORD)
	}
	if err := ValidateNewPassword(newPassword); err != nil {
		return err
	}

	hashedPwd, err := authbossHasher.GenerateHash(newPassword)
	if err != nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	user.Password = hashedPwd
	if err := s.userRepo.UpdatePasswordAndInvalidate(user); err != nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	s.invalidateTokenVersion(user.UUID)
	return nil
}

// FirstChangePassword 首次登录修改密码（仅验证用户仍为默认密码，无需旧密码）。
// name 可选，传入时同时修改用户名。改密后递增版本并换发新 token 对。
func (s *AuthService) FirstChangePassword(username, newPassword string, name *string) (*AuthResponse, error) {
	user, err := s.userRepo.GetByName(username)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, pkg.NewAppError(pkg.USER_NOT_FOUND)
		}
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	if user.Role != "admin" {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "仅管理员支持首次登录改密")
	}

	if err := authbossHasher.CompareHashAndPassword(user.Password, DefaultAdminPassword); err != nil {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "当前密码非默认密码，请使用普通改密接口")
	}
	if err := ValidateNewPassword(newPassword); err != nil {
		return nil, err
	}

	hashedPwd, err := authbossHasher.GenerateHash(newPassword)
	if err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	user.Password = hashedPwd

	if name != nil && *name != "" && *name != user.Name {
		existing, _ := s.userRepo.GetByName(*name)
		if existing != nil {
			return nil, pkg.NewAppError(pkg.USERNAME_EXISTS)
		}
		user.Name = *name
	}

	if err := s.userRepo.UpdatePasswordAndInvalidate(user); err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	s.invalidateTokenVersion(user.UUID)

	// 重新读取用户获取递增后的 TokenVersion，换发新 token 对
	updatedUser, err := s.userRepo.GetByID(user.ID)
	if err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	tokens, err := s.issueTokens(updatedUser)
	if err != nil {
		return nil, err
	}
	return &AuthResponse{
		Token:        tokens.Access,
		RefreshToken: tokens.Refresh,
		User:         *updatedUser,
		ExpiresIn:    pkg.AccessTokenExpiresIn(),
	}, nil
}

// ResetPassword 重置密码（通过邮箱验证码）。改密后递增 TokenVersion 使旧 token 失效。
func (s *AuthService) ResetPassword(email, code, newPassword string) error {
	if s.emailConfigService == nil || !s.emailConfigService.IsVerificationAvailable() {
		return pkg.NewAppError(pkg.PASSWORD_RESET_DISABLED)
	}
	if s.emailVerificationService == nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, "email verification service is not initialized")
	}
	if err := s.emailVerificationService.VerifyResetPasswordCode(email, code); err != nil {
		return err
	}
	if err := ValidateNewPassword(newPassword); err != nil {
		return err
	}

	user, err := s.userRepo.GetByEmail(email)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return pkg.NewAppError(pkg.USER_NOT_FOUND)
		}
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	hashedPwd, err := authbossHasher.GenerateHash(newPassword)
	if err != nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	user.Password = hashedPwd
	if err := s.userRepo.UpdatePasswordAndInvalidate(user); err != nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	s.invalidateTokenVersion(user.UUID)
	return nil
}

// BlacklistToken 将 JWT token 加入黑名单，使该 token 在有效期内不可再使用。
func (s *AuthService) BlacklistToken(claims *pkg.Claims) error {
	if claims == nil || claims.ID == "" || claims.ExpiresAt == nil {
		return nil
	}
	remaining := time.Until(claims.ExpiresAt.Time)
	if remaining <= 0 {
		return nil
	}
	return authstate.BlacklistToken(claims.ID, remaining)
}

// GetTokenVersionByUUID 查询用户的当前 TokenVersion，供中间件校验 token 版本。
func (s *AuthService) GetTokenVersionByUUID(userUUID string) (uint, error) {
	user, err := s.userRepo.GetByUUID(userUUID)
	if err != nil {
		return 0, pkg.NewAppError(pkg.USER_NOT_FOUND, "user not found")
	}
	return user.TokenVersion, nil
}

// NeedsPasswordChange 判断用户是否仍在使用默认管理员口令。
// 供 middleware 的默认口令门禁调用；只有 admin 角色且口令未改才返回 true。
func (s *AuthService) NeedsPasswordChange(userUUID string) (bool, error) {
	user, err := s.userRepo.GetByUUID(userUUID)
	if err != nil {
		return false, err
	}
	if user.Role != model.RoleAdmin {
		return false, nil
	}
	return authbossHasher.CompareHashAndPassword(user.Password, DefaultAdminPassword) == nil, nil
}

// generateTokenPair 顺序生成 access_token 和 refresh_token。
// 注意：不能并发调用 GetSigningKey()，否则两个 goroutine 可能拿到不同密钥。
func GenerateTokenPairWithClaims(username, displayName, userUUID, role string, tokenVersion uint) (string, string, error) {
	token, err := pkg.GenerateToken(username, displayName, userUUID, role, tokenVersion)
	if err != nil {
		return "", "", pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	refreshToken, err := pkg.GenerateRefreshToken(username, displayName, userUUID, role, tokenVersion)
	if err != nil {
		return "", "", pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	return token, refreshToken, nil
}

// GenerateTokenPair 从 model.User 生成 token 对，供 OAuth 等模块复用。
func GenerateTokenPair(user *model.User) (string, string, error) {
	return GenerateTokenPairWithClaims(user.Name, user.DisplayName, user.UUID, user.Role, user.TokenVersion)
}

// tokenPair 一对 access/refresh token。
type tokenPair struct {
	Access  string
	Refresh string
}

// issueTokens 从用户最新状态签发 access+refresh token 对（Login/Register/改密/访客共用）。
func (s *AuthService) issueTokens(user *model.User) (*tokenPair, error) {
	access, refresh, err := GenerateTokenPairWithClaims(user.Name, user.DisplayName, user.UUID, user.Role, user.TokenVersion)
	if err != nil {
		return nil, err
	}
	return &tokenPair{Access: access, Refresh: refresh}, nil
}
