package account

import (
	"GOSpeak/internal/service/testutil"
	"errors"
	"testing"
	"time"

	"GOSpeak/internal/authstate"
	"GOSpeak/internal/authverify"
	"GOSpeak/internal/config"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/repository"

	"github.com/glebarez/sqlite"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

func newTestAuthService(t *testing.T) *AuthService {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatalf("migrate user: %v", err)
	}
	return NewAuthService(repository.NewUserRepository(db), nil, nil)
}

func setupAuthServiceTest(t *testing.T) *AuthService {
	t.Helper()
	svc := newTestAuthService(t)
	user := &model.User{
		UUID:         "uuid-alice",
		Name:         "alice",
		DisplayName:  "Alice",
		Role:         "user",
		TokenVersion: 1,
	}
	if err := svc.userRepo.Create(user); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	return svc
}

func createUser(t *testing.T, svc *AuthService, name, password string, version uint) *model.User {
	t.Helper()
	hashed, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	user := &model.User{
		UUID:         "uuid-" + name,
		Name:         name,
		DisplayName:  name,
		Password:     string(hashed),
		Role:         "user",
		TokenVersion: version,
	}
	if err := svc.userRepo.Create(user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	return user
}

func TestAuthService_Login_UnknownUserGenericMessage(t *testing.T) {
	svc := newTestAuthService(t)
	_, err := svc.Login(&LoginRequest{Username: "nobody", Password: "x"})
	var appErr *pkg.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("want AppError, got %v", err)
	}
	if appErr.Code != pkg.USER_NOT_FOUND || appErr.Message != "invalid credentials" {
		t.Fatalf("got code=%d msg=%q, want USER_NOT_FOUND + generic message", appErr.Code, appErr.Message)
	}
}

func TestAuthService_ChangePassword_RejectsShortPassword(t *testing.T) {
	svc := newTestAuthService(t)
	user := createUser(t, svc, "alice", "old-pass", 1)
	err := svc.ChangePassword(user.Name, "old-pass", "short")
	var appErr *pkg.AppError
	if !errors.As(err, &appErr) || appErr.Code != pkg.INVALID_PARAMS {
		t.Fatalf("want INVALID_PARAMS, got %v", err)
	}
}

func TestAuthService_Register_RejectsShortPassword(t *testing.T) {
	svc := newTestAuthService(t)
	_, err := svc.Register(&RegisterRequest{Username: "bob", Password: "short"})
	var appErr *pkg.AppError
	if !errors.As(err, &appErr) || appErr.Code != pkg.INVALID_PARAMS {
		t.Fatalf("want INVALID_PARAMS, got %v", err)
	}
}

func newTestAuthServiceWithEmail(t *testing.T) *AuthService {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.EmailConfig{}, &model.EmailVerificationCode{}); err != nil {
		t.Fatalf("migrate auth/email models: %v", err)
	}
	userRepo := repository.NewUserRepository(db)
	baseCfg := &config.Config{
		EmailEnabled:    true,
		SMTPHost:        "smtp.test",
		SMTPPort:        "587",
		SMTPUsername:    "test",
		SMTPPassword:    "test",
		SMTPFrom:        "noreply@test.local",
		EmailCodeSecret: "test-secret",
	}
	resolve := func() (*config.Config, error) { return baseCfg, nil }
	emailConfigService := NewEmailConfigService(repository.NewEmailConfigRepository(db), baseCfg)
	emailVerificationService := NewEmailVerificationService(
		repository.NewEmailVerificationCodeRepository(db),
		userRepo,
		NewEmailService(resolve),
		resolve,
	)
	return NewAuthService(userRepo, emailConfigService, emailVerificationService)
}

func TestAuthService_RefreshFromToken_RejectsNonRefreshTokens(t *testing.T) {
	svc := setupAuthServiceTest(t)

	access, err := pkg.GenerateToken("alice", "Alice", "uuid-alice", "user", 1)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if _, err := svc.RefreshFromToken(access); err == nil {
		t.Fatal("access token must not be usable as refresh token")
	} else {
		testutil.CheckAppErrCode(t, err, pkg.TOKEN_WRONG)
	}
}

func TestAuthService_RefreshFromToken_AcceptsRefreshToken(t *testing.T) {
	svc := setupAuthServiceTest(t)

	refresh, err := pkg.GenerateRefreshToken("alice", "Alice", "uuid-alice", "user", 1)
	if err != nil {
		t.Fatalf("GenerateRefreshToken: %v", err)
	}
	resp, err := svc.RefreshFromToken(refresh)
	if err != nil {
		t.Fatalf("RefreshFromToken: %v", err)
	}
	if resp.AccessToken == "" {
		t.Fatal("expected new access token")
	}
}

func TestRefreshFromToken_RotatesAndDetectsReuse(t *testing.T) {
	svc := setupAuthServiceTest(t)
	refresh, err := pkg.GenerateRefreshToken("alice", "Alice", "uuid-alice", "user", 1)
	if err != nil {
		t.Fatalf("GenerateRefreshToken: %v", err)
	}
	resp, err := svc.RefreshFromToken(refresh)
	if err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	if resp.RefreshToken == "" || resp.RefreshToken == refresh {
		t.Fatal("expected rotated refresh token")
	}
	if _, err := svc.RefreshFromToken(refresh); err == nil {
		t.Fatal("expected reuse rejection")
	}
}

func TestAuthTokenStateMachine(t *testing.T) {
	t.Run("change password revokes old token", func(t *testing.T) {
		svc := newTestAuthService(t)
		user := createUser(t, svc, "alice", "old-pass", 1)
		authverify.SetTokenVersionChecker(svc)
		t.Cleanup(func() { authverify.SetTokenVersionChecker(nil) })

		if err := svc.ChangePassword("alice", "old-pass", "new-pass"); err != nil {
			t.Fatalf("ChangePassword: %v", err)
		}
		token, _ := pkg.GenerateToken(user.Name, user.DisplayName, user.UUID, user.Role, 1)
		if _, code := authverify.VerifyAccessToken(token); code != pkg.TOKEN_REVOKED {
			t.Fatalf("expected TOKEN_REVOKED, got %d", code)
		}
	})

	t.Run("reset password requires email verification", func(t *testing.T) {
		svc := newTestAuthServiceWithEmail(t)
		if err := svc.ResetPassword("alice@example.com", "bad-code", "new-pass"); err == nil {
			t.Fatal("expected verification failure")
		}
	})
}

func TestRefreshFromToken_NewTokenCanRefreshAgain(t *testing.T) {
	svc := setupAuthServiceTest(t)
	refresh, err := pkg.GenerateRefreshToken("alice", "Alice", "uuid-alice", "user", 1)
	if err != nil {
		t.Fatalf("GenerateRefreshToken: %v", err)
	}
	first, err := svc.RefreshFromToken(refresh)
	if err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	if first.RefreshToken == "" || first.RefreshToken == refresh {
		t.Fatal("expected a new rotated refresh token")
	}
	second, err := svc.RefreshFromToken(first.RefreshToken)
	if err != nil {
		t.Fatalf("second refresh with rotated token must succeed, got %v", err)
	}
	if second.RefreshToken == "" || second.RefreshToken == first.RefreshToken {
		t.Fatal("expected another rotated refresh token")
	}
}

func TestRefreshFromToken_LegacyTokenWithoutFamilyCannotReplay(t *testing.T) {
	svc := setupAuthServiceTest(t)
	claims := pkg.Claims{
		Username:     "alice",
		UserUUID:     "uuid-alice",
		Role:         "user",
		TokenVersion: 1,
		TokenType:    pkg.RefreshTokenType,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    pkg.TokenIssuer,
			Audience:  jwt.ClaimStrings{pkg.TokenAudience},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(7 * 24 * time.Hour)),
			ID:        "legacy-jti-1",
		},
	}
	refresh, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(authstate.GetSigningKey())
	if err != nil {
		t.Fatalf("sign legacy refresh token: %v", err)
	}
	// 无 family 的历史 refresh token 已退役：首次刷新即拒绝，客户端重新登录。
	if _, err := svc.RefreshFromToken(refresh); err == nil {
		t.Fatal("legacy refresh token without family must be rejected")
	}
}
