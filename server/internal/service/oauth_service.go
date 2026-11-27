// Package service — OAuth 第三方登录业务逻辑。
// 处理 OAuth 登录流程的完整闭环：获取授权 URL → 回调 → 创建/绑定用户 + Token 发放。
package service

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"GOSpeak/internal/logger"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/pkg/oauth"
	"GOSpeak/internal/repository"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// CreateOAuthProviderRequest is the handler-facing DTO for creating an OAuth provider.
type CreateOAuthProviderRequest struct {
	Name          string `json:"name" binding:"required"`
	DisplayName   string `json:"display_name"`
	IconURL       string `json:"icon_url"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	AuthURL       string `json:"auth_url"`
	TokenURL      string `json:"token_url"`
	UserInfoURL   string `json:"user_info_url"`
	RedirectURL   string `json:"redirect_url"`
	Scopes        string `json:"scopes"`
	UIDField      string `json:"uid_field"`
	UsernameField string `json:"username_field"`
	AvatarField   string `json:"avatar_field"`
	EmailField    string `json:"email_field"`
	Enabled       *bool  `json:"enabled"`
}

// UpdateOAuthProviderRequest is the handler-facing DTO for updating an OAuth provider.
type UpdateOAuthProviderRequest struct {
	ID            uint   `json:"id" binding:"required"`
	Name          string `json:"name"`
	DisplayName   string `json:"display_name"`
	IconURL       string `json:"icon_url"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	AuthURL       string `json:"auth_url"`
	TokenURL      string `json:"token_url"`
	UserInfoURL   string `json:"user_info_url"`
	RedirectURL   string `json:"redirect_url"`
	Scopes        string `json:"scopes"`
	UIDField      string `json:"uid_field"`
	UsernameField string `json:"username_field"`
	AvatarField   string `json:"avatar_field"`
	EmailField    string `json:"email_field"`
	Enabled       *bool  `json:"enabled"`
}

// OAuthService 第三方登录服务，协调三个 repository 完成 OAuth 流程。
type OAuthService struct {
	providerRepo   *repository.OAuthProviderRepository
	accountRepo    *repository.OAuthAccountRepository
	userRepo       *repository.UserRepository
	autoCreateUser bool
}

func NewOAuthService(
	providerRepo *repository.OAuthProviderRepository,
	accountRepo *repository.OAuthAccountRepository,
	userRepo *repository.UserRepository,
	autoCreateUser bool,
) *OAuthService {
	return &OAuthService{
		providerRepo:   providerRepo,
		accountRepo:    accountRepo,
		userRepo:       userRepo,
		autoCreateUser: autoCreateUser,
	}
}

// providerConfigFromModel 将 DB 模型转为 oauth.ProviderConfig（含 FieldMapping）。
func providerConfigFromModel(p *model.OAuthProvider) *oauth.ProviderConfig {
	return &oauth.ProviderConfig{
		ClientID:     p.ClientID,
		ClientSecret: p.ClientSecret,
		AuthURL:      p.AuthURL,
		TokenURL:     p.TokenURL,
		UserInfoURL:  p.UserInfoURL,
		RedirectURL:  p.RedirectURL,
		Scopes:       p.Scopes,
		FieldMapping: oauth.FieldMapping{
			UIDField:      p.UIDField,
			UsernameField: p.UsernameField,
			AvatarField:   p.AvatarField,
			EmailField:    p.EmailField,
		},
	}
}

// GetAuthURL 构造 OAuth 授权页面 URL，附带 S256 PKCE challenge。会检查提供商是否启用。
func (s *OAuthService) GetAuthURL(providerName, state, codeChallenge string) (string, error) {
	provider, err := s.providerRepo.GetByName(providerName)
	if err != nil {
		return "", pkg.NewAppError(pkg.OAUTH_PROVIDER_NOT_FOUND)
	}
	if !provider.Enabled {
		return "", pkg.NewAppError(pkg.OAUTH_PROVIDER_DISABLED)
	}

	p := oauth.NewProvider(providerName, providerConfigFromModel(provider))
	if p == nil {
		return "", pkg.NewAppError(pkg.OAUTH_PROVIDER_NOT_FOUND)
	}

	return p.GetAuthURL(state, codeChallenge), nil
}

// HandleCallback 处理 OAuth 授权回调：兑换 token → 获取用户信息 →
// 检查是否已有绑定账号（有则直接登录）→ 无则创建新用户并绑定 OAuth 账号 → 发放 Token 对。
func (s *OAuthService) HandleCallback(providerName, code, codeVerifier string) (*AuthResponse, error) {
	provider, err := s.providerRepo.GetByName(providerName)
	if err != nil {
		return nil, pkg.NewAppError(pkg.OAUTH_PROVIDER_NOT_FOUND)
	}
	if !provider.Enabled {
		return nil, pkg.NewAppError(pkg.OAUTH_PROVIDER_DISABLED)
	}

	p := oauth.NewProvider(providerName, providerConfigFromModel(provider))
	if p == nil {
		return nil, pkg.NewAppError(pkg.OAUTH_PROVIDER_NOT_FOUND)
	}

	accessToken, refreshToken, err := p.ExchangeToken(code, codeVerifier)
	if err != nil {
		// 上游错误（*url.Error / oauth2.RetrieveError）可能携带完整请求 URL 与凭据。
		// 绝不能写进 AppError.Message：该字段会流经 JSON 响应与 OAuth 302 重定向，
		// 其中 QQ 的 userinfo URL 把 access_token 放在 query 里。
		// 日志只记录阶段与 provider，不记录错误原文。
		logger.WithComponent("OAuth").Warnf("token exchange failed: provider=%s", providerName)
		return nil, pkg.NewAppError(pkg.OAUTH_TOKEN_EXCHANGE_FAILED)
	}

	userInfo, err := p.GetUserInfo(accessToken)
	if err != nil {
		logger.WithComponent("OAuth").Warnf("get user info failed: provider=%s", providerName)
		return nil, pkg.NewAppError(pkg.OAUTH_GET_USER_FAILED)
	}

	// ProviderUID 为空时拒绝绑定，避免字段映射错误导致所有用户落到同一 OAuth 记录。
	if strings.TrimSpace(userInfo.ProviderUID) == "" {
		return nil, pkg.NewAppError(pkg.OAUTH_GET_USER_FAILED, "oauth provider returned empty user id")
	}

	// 并行查询：OAuth 绑定账户 + 用户名可用性
	username := oauth.FormatUsername(userInfo.Username)
	var oauthAccount *model.OAuthAccount
	var existingUser *model.User
	var accountErr error

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		oauthAccount, accountErr = s.accountRepo.GetByProviderAndUID(providerName, userInfo.ProviderUID)
	}()
	go func() {
		defer wg.Done()
		existingUser, _ = s.userRepo.GetByName(username)
	}()
	wg.Wait()

	if accountErr == nil {
		user, err := s.userRepo.GetByID(oauthAccount.UserID)
		if err != nil {
			return nil, pkg.NewAppError(pkg.USER_NOT_FOUND)
		}
		oauthAccount.AccessToken = accessToken
		oauthAccount.RefreshToken = refreshToken
		if err := s.accountRepo.Update(oauthAccount); err != nil {
			// 不记录错误原文：GORM 的 SQL 错误会带绑定参数，可能包含 access/refresh token。
			logger.WithComponent("OAuth").Warnf("persist oauth token failed: provider=%s", providerName)
			return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, "failed to persist oauth token")
		}
		return s.buildAuthResponse(user)
	}

	if !errors.Is(accountErr, gorm.ErrRecordNotFound) {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, accountErr.Error())
	}

	if existingUser != nil {
		username = fmt.Sprintf("%s_%s", username, uuid.New().String()[:8])
	}
	if !s.autoCreateUser {
		return nil, pkg.NewAppError(pkg.FORBIDDEN, "oauth account is not linked to a user")
	}

	user := &model.User{
		Name:        username,
		DisplayName: userInfo.Username,
		Avatar:      userInfo.Avatar,
		Email:       userInfo.Email,
		Password:    "",
	}
	oauthAccount = &model.OAuthAccount{
		Provider:     providerName,
		ProviderUID:  userInfo.ProviderUID,
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
	}
	if err := s.accountRepo.CreateWithUser(user, oauthAccount); err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	return s.buildAuthResponse(user)
}

// buildAuthResponse 统一构造 OAuth 登录成功后的 AuthResponse（与密码登录复用同一结构）。
func (s *OAuthService) buildAuthResponse(user *model.User) (*AuthResponse, error) {
	if user.IsBanned() {
		return nil, pkg.NewAppError(pkg.USER_BANNED)
	}
	token, refreshToken, err := GenerateTokenPair(user)
	if err != nil {
		return nil, err
	}
	return &AuthResponse{
		Token:        token,
		RefreshToken: refreshToken,
		User:         *user,
		ExpiresIn:    pkg.AccessTokenExpiresIn(),
	}, nil
}

// EnabledProviderInfo 是不包含敏感信息的公开 OAuth 提供商信息，供登录页展示。
type EnabledProviderInfo struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	IconURL     string `json:"icon_url"`
}

// AdminOAuthProvider 管理后台 OAuth 配置视图：不回显 client_secret 明文。
type AdminOAuthProvider struct {
	ID              uint   `json:"id"`
	Name            string `json:"name"`
	DisplayName     string `json:"display_name"`
	IconURL         string `json:"icon_url"`
	ClientID        string `json:"client_id"`
	ClientSecret    string `json:"client_secret"`
	ClientSecretSet bool   `json:"client_secret_set"`
	AuthURL         string `json:"auth_url"`
	TokenURL        string `json:"token_url"`
	UserInfoURL     string `json:"userinfo_url"`
	RedirectURL     string `json:"redirect_url"`
	Scopes          string `json:"scopes"`
	UIDField        string `json:"uid_field"`
	UsernameField   string `json:"username_field"`
	AvatarField     string `json:"avatar_field"`
	EmailField      string `json:"email_field"`
	Enabled         bool   `json:"enabled"`
	CreatedAt       string `json:"created_at,omitempty"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

func toAdminOAuthProvider(p *model.OAuthProvider) *AdminOAuthProvider {
	if p == nil {
		return nil
	}
	out := &AdminOAuthProvider{
		ID:              p.ID,
		Name:            p.Name,
		DisplayName:     p.DisplayName,
		IconURL:         p.IconURL,
		ClientID:        p.ClientID,
		ClientSecret:    "",
		ClientSecretSet: p.ClientSecret != "",
		AuthURL:         p.AuthURL,
		TokenURL:        p.TokenURL,
		UserInfoURL:     p.UserInfoURL,
		RedirectURL:     p.RedirectURL,
		Scopes:          p.Scopes,
		UIDField:        p.UIDField,
		UsernameField:   p.UsernameField,
		AvatarField:     p.AvatarField,
		EmailField:      p.EmailField,
		Enabled:         p.Enabled,
	}
	if !p.CreatedAt.IsZero() {
		out.CreatedAt = p.CreatedAt.Format("2006-01-02T15:04:05Z07:00")
	}
	if !p.UpdatedAt.IsZero() {
		out.UpdatedAt = p.UpdatedAt.Format("2006-01-02T15:04:05Z07:00")
	}
	return out
}

func toAdminOAuthProviders(providers []model.OAuthProvider) []AdminOAuthProvider {
	out := make([]AdminOAuthProvider, 0, len(providers))
	for i := range providers {
		if item := toAdminOAuthProvider(&providers[i]); item != nil {
			out = append(out, *item)
		}
	}
	return out
}

// ListEnabledProviders 返回已启用的 OAuth 提供商公开信息（不含 secret）。
func (s *OAuthService) ListEnabledProviders() ([]EnabledProviderInfo, error) {
	providers, err := s.providerRepo.List()
	if err != nil {
		return nil, err
	}
	var result []EnabledProviderInfo
	for _, p := range providers {
		if p.Enabled {
			displayName := p.DisplayName
			if displayName == "" {
				displayName = p.Name
			}
			result = append(result, EnabledProviderInfo{
				Name:        p.Name,
				DisplayName: displayName,
				IconURL:     p.IconURL,
			})
		}
	}
	return result, nil
}

// ListProviders 获取所有 OAuth 提供商配置（用于管理后台展示，secret 已脱敏）。
func (s *OAuthService) ListProviders() ([]AdminOAuthProvider, error) {
	providers, err := s.providerRepo.List()
	if err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	return toAdminOAuthProviders(providers), nil
}

// CreateProviderFromDTO creates an OAuth provider from a handler-level DTO.
func (s *OAuthService) CreateProviderFromDTO(req *CreateOAuthProviderRequest) (*AdminOAuthProvider, error) {
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	provider := &model.OAuthProvider{
		Name:          req.Name,
		DisplayName:   req.DisplayName,
		IconURL:       req.IconURL,
		ClientID:      req.ClientID,
		ClientSecret:  req.ClientSecret,
		AuthURL:       req.AuthURL,
		TokenURL:      req.TokenURL,
		UserInfoURL:   req.UserInfoURL,
		RedirectURL:   req.RedirectURL,
		Scopes:        req.Scopes,
		UIDField:      req.UIDField,
		UsernameField: req.UsernameField,
		AvatarField:   req.AvatarField,
		EmailField:    req.EmailField,
		Enabled:       enabled,
	}

	defaultCfg := oauth.GetDefaultConfig(provider.Name)
	if defaultCfg != nil {
		if provider.AuthURL == "" {
			provider.AuthURL = defaultCfg.AuthURL
		}
		if provider.TokenURL == "" {
			provider.TokenURL = defaultCfg.TokenURL
		}
		if provider.UserInfoURL == "" {
			provider.UserInfoURL = defaultCfg.UserInfoURL
		}
		if provider.Scopes == "" {
			provider.Scopes = defaultCfg.Scopes
		}
	}

	if err := s.providerRepo.Create(provider); err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	return toAdminOAuthProvider(provider), nil
}

// UpdateProviderFromDTO updates an OAuth provider from a handler-level DTO.
// client_secret 为空时保留旧密钥，避免管理后台脱敏回写清空。
func (s *OAuthService) UpdateProviderFromDTO(req *UpdateOAuthProviderRequest) (*AdminOAuthProvider, error) {
	existing, err := s.providerRepo.GetByID(req.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, pkg.NewAppError(pkg.OAUTH_PROVIDER_NOT_FOUND)
		}
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	provider := &model.OAuthProvider{
		ID:            existing.ID,
		Name:          req.Name,
		DisplayName:   req.DisplayName,
		IconURL:       req.IconURL,
		ClientID:      req.ClientID,
		ClientSecret:  pkg.KeepSecret(req.ClientSecret, existing.ClientSecret),
		AuthURL:       req.AuthURL,
		TokenURL:      req.TokenURL,
		UserInfoURL:   req.UserInfoURL,
		RedirectURL:   req.RedirectURL,
		Scopes:        req.Scopes,
		UIDField:      req.UIDField,
		UsernameField: req.UsernameField,
		AvatarField:   req.AvatarField,
		EmailField:    req.EmailField,
		Enabled:       existing.Enabled,
		CreatedAt:     existing.CreatedAt,
	}
	if req.Name == "" {
		provider.Name = existing.Name
	}
	if req.Enabled != nil {
		provider.Enabled = *req.Enabled
	}

	if err := s.providerRepo.Update(provider); err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	return toAdminOAuthProvider(provider), nil
}

// DeleteProvider 删除 OAuth 提供商配置。
func (s *OAuthService) DeleteProvider(id uint) error {
	if err := s.providerRepo.Delete(id); err != nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	return nil
}

// LinkedAccount 已绑定的第三方账号（不含任何 token）。
type LinkedAccount struct {
	Provider    string `json:"provider"`
	DisplayName string `json:"display_name"`
	IconURL     string `json:"icon_url"`
}

// ListLinkedAccounts 列出当前用户已绑定的第三方账号。
func (s *OAuthService) ListLinkedAccounts(userUUID string) ([]LinkedAccount, error) {
	user, err := s.userRepo.GetByUUID(userUUID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, pkg.NewAppError(pkg.USER_NOT_FOUND)
		}
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	accounts, err := s.accountRepo.GetByUserID(user.ID)
	if err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	result := make([]LinkedAccount, 0, len(accounts))
	for _, account := range accounts {
		item := LinkedAccount{Provider: account.Provider, DisplayName: account.Provider}
		if provider, err := s.providerRepo.GetByName(account.Provider); err == nil {
			if provider.DisplayName != "" {
				item.DisplayName = provider.DisplayName
			}
			item.IconURL = provider.IconURL
		}
		result = append(result, item)
	}
	return result, nil
}

// LinkAccount 把第三方账号关联到已登录用户（不创建/切换会话）。
func (s *OAuthService) LinkAccount(userUUID, providerName, code, codeVerifier string) error {
	user, err := s.userRepo.GetByUUID(userUUID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return pkg.NewAppError(pkg.USER_NOT_FOUND)
		}
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	provider, err := s.providerRepo.GetByName(providerName)
	if err != nil {
		return pkg.NewAppError(pkg.OAUTH_PROVIDER_NOT_FOUND)
	}
	if !provider.Enabled {
		return pkg.NewAppError(pkg.OAUTH_PROVIDER_DISABLED)
	}
	p := oauth.NewProvider(providerName, providerConfigFromModel(provider))
	if p == nil {
		return pkg.NewAppError(pkg.OAUTH_PROVIDER_NOT_FOUND)
	}
	accessToken, refreshToken, err := p.ExchangeToken(code, codeVerifier)
	if err != nil {
		logger.WithComponent("OAuth").Warnf("link token exchange failed: provider=%s", providerName)
		return pkg.NewAppError(pkg.OAUTH_TOKEN_EXCHANGE_FAILED)
	}
	userInfo, err := p.GetUserInfo(accessToken)
	if err != nil {
		logger.WithComponent("OAuth").Warnf("link get user info failed: provider=%s", providerName)
		return pkg.NewAppError(pkg.OAUTH_GET_USER_FAILED)
	}
	if strings.TrimSpace(userInfo.ProviderUID) == "" {
		return pkg.NewAppError(pkg.OAUTH_GET_USER_FAILED, "oauth provider returned empty user id")
	}

	existing, err := s.accountRepo.GetByProviderAndUID(providerName, userInfo.ProviderUID)
	if err == nil {
		if existing.UserID == user.ID {
			existing.AccessToken = accessToken
			existing.RefreshToken = refreshToken
			return s.accountRepo.Update(existing)
		}
		return pkg.NewAppError(pkg.ALREADY_EXISTS, "该第三方账号已关联到其它用户")
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	return s.accountRepo.Create(&model.OAuthAccount{
		UserID:       user.ID,
		Provider:     providerName,
		ProviderUID:  userInfo.ProviderUID,
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
	})
}

// UnlinkAccount 解除当前用户在某 provider 上的绑定。
func (s *OAuthService) UnlinkAccount(userUUID, providerName string) error {
	user, err := s.userRepo.GetByUUID(userUUID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return pkg.NewAppError(pkg.USER_NOT_FOUND)
		}
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	accounts, err := s.accountRepo.GetByUserID(user.ID)
	if err != nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	found := false
	for _, account := range accounts {
		if account.Provider == providerName {
			found = true
			break
		}
	}
	if !found {
		return pkg.NewAppError(pkg.NOT_FOUND)
	}
	// 没有密码且只剩这一条绑定时禁止解绑，避免把用户锁在门外。
	if user.Password == "" && len(accounts) <= 1 {
		return pkg.NewAppError(pkg.FORBIDDEN, "请先设置密码，再解绑最后一个第三方账号")
	}
	if err := s.accountRepo.Delete(user.ID, providerName); err != nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}
	return nil
}
