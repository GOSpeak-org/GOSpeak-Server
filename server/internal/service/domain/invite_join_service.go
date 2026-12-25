package domain

import (
	"context"
	"errors"
	"log"
	"strings"
	"unicode/utf8"

	"GOSpeak/internal/bus"
	"GOSpeak/internal/logger"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/protocol"
	"GOSpeak/internal/repository"
	"GOSpeak/internal/service/account"

	"gorm.io/gorm"
)

// 加入结果状态：joined 直接成为成员，pending 已提交待审申请。
const (
	JoinStatusJoined  = "joined"
	JoinStatusPending = "pending"
)

// maxJoinNicknameLen 域内昵称最大长度（按字符计）。
const maxJoinNicknameLen = 32

// inviteRedemptionFailure 表示「邀请码已不可用」：主事务会因返回错误而回滚，
// 但失败兑换记录必须保留为审计，所以把信息带出事务后再独立写入。
type inviteRedemptionFailure struct {
	inviteID   uint
	domainUUID string
	userUUID   string
	code       string
	reason     string
}

func (f *inviteRedemptionFailure) Error() string {
	return "invite code is no longer usable"
}

// recordInviteRedemptionFailure 在主事务结束（回滚）之后用独立事务写失败兑换记录。
// 旧实现把这条记录写在必然回滚的主事务里并吞掉错误，导致失败审计永远不落库。
func (s *InviteJoinService) recordInviteRedemptionFailure(f *inviteRedemptionFailure) {
	if f == nil {
		return
	}
	redemption := &model.DomainInviteRedemption{
		InviteID:   f.inviteID,
		DomainUUID: f.domainUUID,
		UserUUID:   f.userUUID,
		Code:       f.code,
		Success:    false,
		FailReason: f.reason,
	}
	if s.txRunner == nil {
		if err := s.inviteRepo.CreateRedemption(redemption); err != nil {
			logger.WithComponent("InviteJoin").Warnf("record invite redemption failure: %v", err)
		}
		return
	}
	if err := s.txRunner.WithinTx(func(tx *gorm.DB) error {
		return repository.NewDomainInviteRepository(tx).CreateRedemption(redemption)
	}); err != nil {
		logger.WithComponent("InviteJoin").Warnf("record invite redemption failure: %v", err)
	}
}

// InviteRegisterRequest 内联注册请求：注册 + 入域/提交申请。
type InviteRegisterRequest struct {
	Code      string `json:"code" binding:"required"`
	Username  string `json:"username" binding:"required"`
	Password  string `json:"password" binding:"required"`
	Nickname  string `json:"nickname"`
	Email     string `json:"email"`
	EmailCode string `json:"email_code"`
}

// InviteJoinRequest 已登录用户加入域：code 与 domain_uuid 二选一。
type InviteJoinRequest struct {
	Code       string `json:"code"`
	DomainUUID string `json:"domain_uuid"`
}

// InviteJoinResponse 注册/加入的统一返回。
type InviteJoinResponse struct {
	Token        string        `json:"access_token,omitempty"`
	RefreshToken string        `json:"refresh_token,omitempty"`
	ExpiresIn    int64         `json:"expires_in,omitempty"`
	User         *model.User   `json:"user,omitempty"`
	Domain       *model.Domain `json:"domain"`
	Status       string        `json:"status"`
}

// JoinRequestView 是 /invite/my-request 的返回：申请本体 + 是否已是成员。
type JoinRequestView struct {
	Request  *model.DomainJoinRequest `json:"request"`
	Status   string                   `json:"status"`
	IsMember bool                     `json:"is_member"`
}

// InviteJoinService 负责内联注册、已登录加入、申请查询与撤销。
// 不改动第一部分 InviteService 的构造函数，仅复用其校验能力。
type InviteJoinService struct {
	txRunner      repository.TxRunner
	inviteSvc     *InviteService
	joinReqSvc    *JoinRequestService
	inviteRepo    *repository.DomainInviteRepository
	domainRepo    *repository.DomainRepository
	userRepo      *repository.UserRepository
	emailConfig   *account.EmailConfigService
	emailVerify   *account.EmailVerificationService
	bus           bus.CacheBus
	onMemberAdded func(domainUUID, userUUID string)
}

func (s *InviteJoinService) SetEventBus(b bus.CacheBus) {
	s.bus = b
}

func (s *InviteJoinService) SetMemberAddedHook(fn func(domainUUID, userUUID string)) {
	s.onMemberAdded = fn
}

func NewInviteJoinService(
	txRunner repository.TxRunner,
	inviteSvc *InviteService,
	joinReqSvc *JoinRequestService,
	inviteRepo *repository.DomainInviteRepository,
	domainRepo *repository.DomainRepository,
	userRepo *repository.UserRepository,
	emailConfig *account.EmailConfigService,
	emailVerify *account.EmailVerificationService,
) *InviteJoinService {
	return &InviteJoinService{
		txRunner: txRunner, inviteSvc: inviteSvc, joinReqSvc: joinReqSvc,
		inviteRepo: inviteRepo, domainRepo: domainRepo, userRepo: userRepo,
		emailConfig: emailConfig, emailVerify: emailVerify,
	}
}

// RegisterAndJoin 内联注册并按域策略入域或提交申请。
// 校验失败时（码无效/过期/耗尽、用户名重复、密码太短、邮箱验证失败）
// 不写任何 users 行：所有写操作都在最后一次事务里。
func (s *InviteJoinService) RegisterAndJoin(req *InviteRegisterRequest) (*InviteJoinResponse, error) {
	username := strings.TrimSpace(req.Username)
	if username == "" {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "username is required")
	}
	if strings.HasPrefix(strings.ToLower(username), "guest_") {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "username cannot start with guest_")
	}
	if strings.HasPrefix(strings.ToLower(username), "bot_") {
		return nil, pkg.NewAppError(pkg.USERNAME_EXISTS, "username prefix 'bot_' is reserved")
	}
	nickname := strings.TrimSpace(req.Nickname)
	if utf8.RuneCountInString(nickname) > maxJoinNicknameLen {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "nickname is too long")
	}

	validation, err := s.inviteSvc.Validate(req.Code)
	if err != nil {
		return nil, err
	}
	domain := validation.Domain

	existing, _ := s.userRepo.GetByName(username)
	if existing != nil {
		return nil, pkg.NewAppError(pkg.USERNAME_EXISTS)
	}
	if s.emailConfig != nil && s.emailConfig.IsVerificationAvailable() {
		if strings.TrimSpace(req.Email) == "" || strings.TrimSpace(req.EmailCode) == "" {
			return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "email and email_code are required")
		}
		byEmail, err := s.userRepo.GetByEmail(req.Email)
		if err == nil && byEmail != nil {
			return nil, pkg.NewAppError(pkg.EMAIL_ALREADY_EXISTS)
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
		}
		if s.emailVerify == nil {
			return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, "email verification service is not initialized")
		}
		if err := s.emailVerify.VerifyRegisterEmail(req.Email, req.EmailCode); err != nil {
			return nil, err
		}
	}
	if err := account.ValidateNewPassword(req.Password); err != nil {
		return nil, err
	}
	hashed, err := account.HashPassword(req.Password)
	if err != nil {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	emailVerified := req.Email != "" && s.emailConfig != nil && s.emailConfig.IsVerificationAvailable()
	user := &model.User{
		Name:          username,
		Password:      hashed,
		Role:          "user",
		Email:         strings.TrimSpace(req.Email),
		EmailVerified: emailVerified,
	}

	status := JoinStatusJoined
	txErr := s.txRunner.WithinTx(func(tx *gorm.DB) error {
		if err := s.userRepo.WithTx(tx).Create(user); err != nil {
			if errors.Is(err, gorm.ErrDuplicatedKey) {
				if strings.Contains(strings.ToLower(err.Error()), "email") {
					return pkg.NewAppError(pkg.EMAIL_ALREADY_EXISTS)
				}
				return pkg.NewAppError(pkg.USERNAME_EXISTS)
			}
			return err
		}
		inviteRepo := repository.NewDomainInviteRepository(tx)
		ok, err := inviteRepo.ConsumeUse(validation.Invite.ID)
		if err != nil {
			return err
		}
		if !ok {
			reason := model.InviteFailExhausted
			if validation.Invite.IsDisabled() {
				reason = model.InviteFailDisabled
			}
			// 不能直接返回 pkg.AppError：失败审计要留痕，见 recordInviteRedemptionFailure。
			return &inviteRedemptionFailure{
				inviteID: validation.Invite.ID, domainUUID: domain.UUID,
				userUUID: user.UUID, code: validation.Invite.Code, reason: reason,
			}
		}
		if err := inviteRepo.CreateRedemption(&model.DomainInviteRedemption{
			InviteID: validation.Invite.ID, DomainUUID: domain.UUID, UserUUID: user.UUID,
			Code: validation.Invite.Code, Success: true,
		}); err != nil {
			return err
		}
		if domain.RequireJoinApproval {
			status = JoinStatusPending
			_, err := repository.NewDomainJoinRequestRepository(tx).Submit(domain.UUID, user.UUID, validation.Invite.ID)
			return err
		}
		return repository.NewDomainRepository(tx).AddMember(&model.DomainMember{
			DomainUUID: domain.UUID, UserUUID: user.UUID,
			Nickname: nickname, RoleName: model.DomainRoleMember,
		})
	})
	if txErr != nil {
		var redemptionFailure *inviteRedemptionFailure
		if errors.As(txErr, &redemptionFailure) {
			// 主事务已回滚，失败审计改在独立事务写入（并检查错误）。
			s.recordInviteRedemptionFailure(redemptionFailure)
			return nil, pkg.NewAppError(pkg.INVALID_PARAMS, redemptionFailure.Error())
		}
		if appErr, ok := txErr.(*pkg.AppError); ok {
			return nil, appErr
		}
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, txErr.Error())
	}

	access, refresh, err := account.GenerateTokenPairWithClaims(user.Name, user.DisplayName, user.UUID, user.Role, user.TokenVersion)
	if err != nil {
		return nil, err
	}
	if status == JoinStatusJoined {
		if s.onMemberAdded != nil {
			s.onMemberAdded(domain.UUID, user.UUID)
		}
		if s.bus != nil {
			if err := s.bus.PublishInternal(context.Background(), protocol.EventDomainMemberAdded,
				protocol.DomainMemberAddedPayload{DomainUUID: domain.UUID, UserUUID: user.UUID}); err != nil {
				log.Printf("[InviteJoin] publish member added: %v", err)
			}
		}
	}
	return &InviteJoinResponse{
		Token: access, RefreshToken: refresh,
		ExpiresIn: pkg.AccessTokenExpiresIn(),
		User:      user, Domain: domain, Status: status,
	}, nil
}

// Join 已登录用户加入域。code 优先；只有 domain_uuid 时走公开域免码申请。
func (s *InviteJoinService) Join(userUUID string, req *InviteJoinRequest) (*InviteJoinResponse, error) {
	if userUUID == "" {
		return nil, pkg.NewAppError(pkg.TOKEN_NOT_EXIST, "user not authenticated")
	}
	code := strings.TrimSpace(req.Code)
	domainUUID := strings.TrimSpace(req.DomainUUID)
	if code == "" && domainUUID == "" {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "code or domain_uuid is required")
	}

	var domain *model.Domain
	inviteID := uint(0)
	if code != "" {
		validation, err := s.inviteSvc.Validate(code)
		if err != nil {
			return nil, err
		}
		domain = validation.Domain
		inviteID = validation.Invite.ID
	} else {
		d, err := s.domainRepo.GetByUUID(domainUUID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, ErrDomainNotFound
			}
			return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
		}
		if !d.IsPublic {
			return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "this domain requires an invite code")
		}
		domain = d
	}

	// 已是成员：幂等返回 joined，且不消耗邀请码额度。
	if _, err := s.domainRepo.GetMember(domain.UUID, userUUID); err == nil {
		return &InviteJoinResponse{Domain: domain, Status: JoinStatusJoined}, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, err.Error())
	}

	if domain.RequireJoinApproval {
		if _, err := s.joinReqSvc.Submit(domain.UUID, userUUID, inviteID); err != nil {
			return nil, err
		}
		return &InviteJoinResponse{Domain: domain, Status: JoinStatusPending}, nil
	}

	txErr := s.txRunner.WithinTx(func(tx *gorm.DB) error {
		if inviteID != 0 {
			inviteRepo := repository.NewDomainInviteRepository(tx)
			ok, err := inviteRepo.ConsumeUse(inviteID)
			if err != nil {
				return err
			}
			if !ok {
				return &inviteRedemptionFailure{
					inviteID: inviteID, domainUUID: domain.UUID, userUUID: userUUID,
					code: code, reason: model.InviteFailExhausted,
				}
			}
			if err := inviteRepo.CreateRedemption(&model.DomainInviteRedemption{
				InviteID: inviteID, DomainUUID: domain.UUID, UserUUID: userUUID,
				Code: code, Success: true,
			}); err != nil {
				return err
			}
		}
		return repository.NewDomainRepository(tx).AddMember(&model.DomainMember{
			DomainUUID: domain.UUID, UserUUID: userUUID, RoleName: model.DomainRoleMember,
		})
	})
	if txErr != nil {
		var redemptionFailure *inviteRedemptionFailure
		if errors.As(txErr, &redemptionFailure) {
			s.recordInviteRedemptionFailure(redemptionFailure)
			return nil, pkg.NewAppError(pkg.INVALID_PARAMS, redemptionFailure.Error())
		}
		if appErr, ok := txErr.(*pkg.AppError); ok {
			return nil, appErr
		}
		return nil, pkg.NewAppError(pkg.INTERNAL_ERROR, txErr.Error())
	}
	if s.onMemberAdded != nil {
		s.onMemberAdded(domain.UUID, userUUID)
	}
	if s.bus != nil {
		if err := s.bus.PublishInternal(context.Background(), protocol.EventDomainMemberAdded,
			protocol.DomainMemberAddedPayload{DomainUUID: domain.UUID, UserUUID: userUUID}); err != nil {
			log.Printf("[InviteJoin] publish member added: %v", err)
		}
	}
	return &InviteJoinResponse{Domain: domain, Status: JoinStatusJoined}, nil
}

// MyRequest 返回用户在某域的申请状态；无申请时 Status 为空串。
func (s *InviteJoinService) MyRequest(userUUID, domainUUID string) (*JoinRequestView, error) {
	if userUUID == "" || domainUUID == "" {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "domain_uuid is required")
	}
	view := &JoinRequestView{}
	if _, err := s.domainRepo.GetMember(domainUUID, userUUID); err == nil {
		view.IsMember = true
	}
	req, err := s.joinReqSvc.Find(domainUUID, userUUID)
	if err != nil {
		return nil, err
	}
	if req != nil {
		view.Request = req
		view.Status = req.Status
	}
	return view, nil
}

// MyJoinRequestItem 是 /invite/my-requests 的单项：某域上自己的申请状态。
type MyJoinRequestItem struct {
	DomainUUID string `json:"domain_uuid"`
	Status     string `json:"status"`
}

// MyJoinRequestsResponse 是 /invite/my-requests 的返回，只包含存在申请记录的域。
type MyJoinRequestsResponse struct {
	Items []MyJoinRequestItem `json:"items"`
}

// maxMyJoinRequestsBatch 限制一次批量查询的域数量，避免拼出过长的 IN 列表。
const maxMyJoinRequestsBatch = 100

// MyRequests 批量查询自己在多个域的申请状态（发现页一次拉一页公开域，单请求取代逐域 N+1）。
// domain_uuids 会去重并忽略空串；未知域直接视为没有申请。
func (s *InviteJoinService) MyRequests(userUUID string, domainUUIDs []string) (*MyJoinRequestsResponse, error) {
	if userUUID == "" {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "user is required")
	}
	seen := make(map[string]struct{}, len(domainUUIDs))
	uuids := make([]string, 0, len(domainUUIDs))
	for _, raw := range domainUUIDs {
		uuid := strings.TrimSpace(raw)
		if uuid == "" {
			continue
		}
		if _, dup := seen[uuid]; dup {
			continue
		}
		seen[uuid] = struct{}{}
		uuids = append(uuids, uuid)
	}
	if len(uuids) > maxMyJoinRequestsBatch {
		return nil, pkg.NewAppError(pkg.INVALID_PARAMS, "too many domain_uuids (max 100)")
	}
	resp := &MyJoinRequestsResponse{Items: make([]MyJoinRequestItem, 0, len(uuids))}
	if len(uuids) == 0 {
		return resp, nil
	}
	reqs, err := s.joinReqSvc.FindMany(userUUID, uuids)
	if err != nil {
		return nil, err
	}
	for _, uuid := range uuids {
		if req, ok := reqs[uuid]; ok {
			resp.Items = append(resp.Items, MyJoinRequestItem{DomainUUID: uuid, Status: req.Status})
		}
	}
	return resp, nil
}

// CancelRequest 撤销自己的待审申请。
func (s *InviteJoinService) CancelRequest(userUUID, domainUUID string) error {
	if userUUID == "" || domainUUID == "" {
		return pkg.NewAppError(pkg.INVALID_PARAMS, "domain_uuid is required")
	}
	return s.joinReqSvc.Cancel(domainUUID, userUUID)
}
