package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const authStateCacheTTL = 5 * time.Minute

type ServiceConfig struct {
	JWTSecret            string
	AccessTokenTTL       time.Duration
	RefreshTokenTTL      time.Duration
	LoginRateLimitMax    int
	LoginRateLimitWindow time.Duration
	TrustProxy           bool
}

type Service struct {
	store  store.Store
	cache  realtime.StateCache
	bus    realtime.RealtimeBus
	signer *TokenSigner
	cfg    ServiceConfig
	nowFn  func() time.Time
}

func NewService(st store.Store, cache realtime.StateCache, bus realtime.RealtimeBus, cfg ServiceConfig) *Service {
	if cfg.AccessTokenTTL <= 0 {
		cfg.AccessTokenTTL = 15 * time.Minute
	}
	if cfg.RefreshTokenTTL <= 0 {
		cfg.RefreshTokenTTL = 30 * 24 * time.Hour
	}
	return &Service{
		store:  st,
		cache:  cache,
		bus:    bus,
		signer: NewTokenSigner(cfg.JWTSecret),
		cfg:    cfg,
		nowFn:  time.Now,
	}
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) Signer() *TokenSigner {
	return s.signer
}

func (s *Service) TrustProxy() bool {
	return s.cfg.TrustProxy
}

// BootstrapOwner idempotently ensures the initial owner administrator and their default Fairy bot exist.
func (s *Service) BootstrapOwner(ctx context.Context, email, password, nickname string) error {
	email = strings.TrimSpace(strings.ToLower(email))
	if email == "" || password == "" {
		return nil
	}
	if _, err := mail.ParseAddress(email); err != nil {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid bootstrap admin email")
	}
	if nickname == "" {
		nickname = "Owner"
	}

	existing, err := s.store.GetUserByEmail(ctx, email)
	if err == nil {
		// Ensure default bot exists even if owner already exists.
		_, _, err = s.store.EnsureDefaultBot(ctx, existing.ID, nil)
		return err
	}
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}

	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	now := s.now()
	return s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		u, err := tx.CreateUser(ctx, store.User{
			Email:        email,
			PasswordHash: hash,
			Nickname:     nickname,
			Role:         protocol.RoleOwner,
			Status:       protocol.UserStatusActive,
			TokenVersion: 1,
			ReviewedAt:   &now,
		})
		if err != nil {
			if errors.Is(err, store.ErrDuplicateEmail) {
				if dup, getErr := tx.GetUserByEmail(ctx, email); getErr == nil {
					_, _, _ = tx.EnsureDefaultBot(ctx, dup.ID, nil)
				}
				return nil
			}
			return err
		}
		_, _, err = tx.EnsureDefaultBot(ctx, u.ID, nil)
		return err
	})
}

// Register creates a new user account in pending status using email + Argon2id password (zero external email).
func (s *Service) Register(ctx context.Context, req protocol.RegisterRequest, rateKey string) (protocol.RegisterResponse, error) {
	if s.cache != nil && s.cfg.LoginRateLimitMax > 0 && rateKey != "" {
		allowed, _, err := s.cache.AllowRateLimit(ctx, "register:"+rateKey, s.cfg.LoginRateLimitMax, s.cfg.LoginRateLimitWindow)
		if err == nil && !allowed {
			return protocol.RegisterResponse{}, httpx.NewError(http.StatusTooManyRequests, protocol.ErrRateLimited, "too many registration attempts, please try again later")
		}
	}

	email := strings.TrimSpace(strings.ToLower(req.Email))
	if _, err := mail.ParseAddress(email); err != nil {
		return protocol.RegisterResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "valid email address is required")
	}
	if len(req.Password) < 8 || len(req.Password) > 128 {
		return protocol.RegisterResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "password must be between 8 and 128 characters")
	}
	nickname := strings.TrimSpace(req.Nickname)
	if nickname == "" {
		nickname = strings.Split(email, "@")[0]
	}
	if len(nickname) > 64 {
		return protocol.RegisterResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "nickname must be 64 characters or fewer")
	}
	signupNote := strings.TrimSpace(req.SignupNote)
	if len(signupNote) > 500 {
		return protocol.RegisterResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "signup_note must be 500 characters or fewer")
	}

	hash, err := HashPassword(req.Password)
	if err != nil {
		return protocol.RegisterResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, err.Error())
	}

	var u store.User
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		createdUser, createErr := tx.CreateUser(ctx, store.User{
			Email:        email,
			PasswordHash: hash,
			Nickname:     nickname,
			SignupNote:   signupNote,
			Role:         protocol.RoleUser,
			Status:       protocol.UserStatusPending,
			TokenVersion: 1,
		})
		if createErr != nil {
			return createErr
		}
		if _, _, botErr := tx.EnsureDefaultBot(ctx, createdUser.ID, nil); botErr != nil {
			return botErr
		}
		u = createdUser
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrDuplicateEmail) {
			return protocol.RegisterResponse{}, httpx.NewError(http.StatusConflict, protocol.ErrEmailExists, "an account with this email already exists")
		}
		return protocol.RegisterResponse{}, err
	}

	_ = s.SyncAuthStateCache(ctx, u)
	return protocol.RegisterResponse{User: u.ToDTO()}, nil
}

// Login authenticates email + password and issues an Access JWT (15m) and rotatable Refresh Token (30d).
// Pending accounts are permitted to log in so they can view the approval waiting page via /v1/auth/me.
func (s *Service) Login(ctx context.Context, req protocol.LoginRequest, rateKey string) (protocol.AuthTokenResponse, error) {
	if s.cache != nil && s.cfg.LoginRateLimitMax > 0 && rateKey != "" {
		allowed, _, err := s.cache.AllowRateLimit(ctx, "login:"+rateKey, s.cfg.LoginRateLimitMax, s.cfg.LoginRateLimitWindow)
		if err == nil && !allowed {
			return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusTooManyRequests, protocol.ErrRateLimited, "too many login attempts, please try again later")
		}
	}

	email := strings.TrimSpace(strings.ToLower(req.Email))
	if email == "" || req.Password == "" {
		return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "email and password are required")
	}

	u, err := s.store.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrInvalidCredentials, "invalid email or password")
		}
		return protocol.AuthTokenResponse{}, err
	}

	if !VerifyPassword(req.Password, u.PasswordHash) {
		return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrInvalidCredentials, "invalid email or password")
	}

	if err := checkLoginStatus(u.Status); err != nil {
		return protocol.AuthTokenResponse{}, err
	}

	// Ensure active users always have their protected default 'Fairy' assistant on login.
	if u.Status == protocol.UserStatusActive {
		if err := s.ensureDefaultBotForUser(ctx, u.ID); err != nil {
			return protocol.AuthTokenResponse{}, err
		}
	}

	return s.issueTokenPair(ctx, u, req.DeviceID, req.Platform)
}

// Refresh atomically rotates a valid refresh token inside a single serialized transaction
// and mints a fresh Access JWT + Refresh Token pair, eliminating concurrent replay / TOCTOU races.
func (s *Service) Refresh(ctx context.Context, req protocol.RefreshRequest) (protocol.AuthTokenResponse, error) {
	return s.refresh(ctx, req, false)
}

// RefreshAdminCookie rotates an HttpOnly admin web refresh cookie while re-validating that the
// account is still active and holds an admin/owner role. If the user has been demoted or is no
// longer active, the consumed refresh session is permanently revoked and 403 is returned.
func (s *Service) RefreshAdminCookie(ctx context.Context, req protocol.RefreshRequest) (protocol.AuthTokenResponse, error) {
	return s.refresh(ctx, req, true)
}

func (s *Service) refresh(ctx context.Context, req protocol.RefreshRequest, requireActiveAdmin bool) (protocol.AuthTokenResponse, error) {
	rawToken := strings.TrimSpace(req.RefreshToken)
	if rawToken == "" {
		return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "refresh_token is required")
	}
	hash := HashToken(rawToken)
	now := s.now()

	var (
		resp    protocol.AuthTokenResponse
		user    store.User
		denyErr error
	)
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		peek, err := tx.GetSessionByRefreshHash(ctx, hash)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "invalid refresh token")
			}
			return err
		}
		if err := tx.AcquireUserAuthLock(ctx, peek.UserID); err != nil {
			return err
		}
		sess, err := tx.ConsumeSessionForRefresh(ctx, hash, now)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "refresh token expired or revoked")
			}
			return err
		}

		u, err := tx.GetUserByID(ctx, sess.UserID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "account not found")
			}
			return err
		}
		user = u
		if statusErr := checkLoginStatus(u.Status); statusErr != nil {
			if requireActiveAdmin {
				if _, delErr := tx.DeletePushTokensBySessionID(ctx, sess.ID); delErr != nil {
					return delErr
				}
				denyErr = statusErr
				return nil
			}
			return statusErr
		}
		if requireActiveAdmin {
			if u.Status != protocol.UserStatusActive {
				if _, delErr := tx.DeletePushTokensBySessionID(ctx, sess.ID); delErr != nil {
					return delErr
				}
				denyErr = httpx.NewError(http.StatusForbidden, protocol.ErrAccountPending, "active administrator account required")
				return nil
			}
			if !u.Role.IsAdmin() {
				if _, delErr := tx.DeletePushTokensBySessionID(ctx, sess.ID); delErr != nil {
					return delErr
				}
				denyErr = httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "administrator access required")
				return nil
			}
		}

		deviceID := req.DeviceID
		if deviceID == "" {
			deviceID = sess.DeviceID
		}
		platform := req.Platform
		if platform == "" {
			platform = sess.Platform
		}
		var (
			newSessID string
			issueErr  error
		)
		resp, newSessID, issueErr = s.issueTokenPairWithStore(ctx, tx, u, deviceID, platform)
		if issueErr != nil {
			return issueErr
		}
		if rebindErr := tx.RebindPushTokensSession(ctx, sess.ID, newSessID); rebindErr != nil {
			return rebindErr
		}
		return nil
	})
	if err != nil {
		return protocol.AuthTokenResponse{}, err
	}
	if denyErr != nil {
		_ = s.SyncAuthStateCache(ctx, user)
		return protocol.AuthTokenResponse{}, denyErr
	}
	_ = s.SyncAuthStateCache(ctx, user)
	return resp, nil
}

// Logout revokes the provided refresh token (or bumps token_version + revokes all sessions when all_devices=true).
func (s *Service) Logout(ctx context.Context, userID string, req protocol.LogoutRequest) error {
	return s.LogoutWithSession(ctx, userID, "", req)
}

// LogoutWithSession atomically revokes the current device session (by refresh token owned by userID
// and/or JWT session ID), or revokes all devices when req.AllDevices is true.
func (s *Service) LogoutWithSession(ctx context.Context, userID, sessionID string, req protocol.LogoutRequest) error {
	if req.AllDevices {
		return s.LogoutAll(ctx, userID)
	}
	rawRefresh := strings.TrimSpace(req.RefreshToken)
	sid := strings.TrimSpace(sessionID)
	if rawRefresh == "" && sid == "" {
		return nil
	}
	revokedSessionIDs := make(map[string]struct{})
	var user store.User
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if userID != "" {
			if err := tx.AcquireUserAuthLock(ctx, userID); err != nil {
				return err
			}
			if u, uErr := tx.GetUserByID(ctx, userID); uErr == nil {
				user = u
			}
		}
		if rawRefresh != "" {
			hash := HashToken(rawRefresh)
			sess, err := tx.GetSessionByRefreshHash(ctx, hash)
			if err == nil && (userID == "" || sess.UserID == userID) {
				if err := tx.RevokeSessionByID(ctx, sess.ID); err != nil {
					return err
				}
				if _, delErr := tx.DeletePushTokensBySessionID(ctx, sess.ID); delErr != nil {
					return delErr
				}
				revokedSessionIDs[sess.ID] = struct{}{}
			} else if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		if sid != "" {
			sess, err := tx.GetSessionByID(ctx, sid)
			if err == nil && (userID == "" || sess.UserID == userID) {
				if err := tx.RevokeSessionByID(ctx, sess.ID); err != nil {
					return err
				}
				if _, delErr := tx.DeletePushTokensBySessionID(ctx, sess.ID); delErr != nil {
					return delErr
				}
				revokedSessionIDs[sess.ID] = struct{}{}
			} else if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if userID != "" {
		for targetSID := range revokedSessionIDs {
			_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
				Event:  protocol.UserEventAccountRevoked,
				UserID: userID,
				Data: protocol.AccountRevokedEventData{
					Reason:          "logout_session",
					Status:          user.Status,
					TokenVersion:    user.TokenVersion,
					TargetSessionID: targetSID,
				},
			})
		}
	}
	return nil
}

// LogoutAll bumps token_version, revokes every session for the user, refreshes StateCache,
// and broadcasts UserEventAccountRevoked so all devices disconnect immediately.
func (s *Service) LogoutAll(ctx context.Context, userID string) error {
	var updated store.User
	var changeSeq int64
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if err := tx.AcquireUserAuthLock(ctx, userID); err != nil {
			return err
		}
		var bumpErr error
		updated, bumpErr = tx.BumpUserTokenVersion(ctx, userID)
		if bumpErr != nil {
			return bumpErr
		}
		if err := tx.RevokeAllUserSessions(ctx, userID); err != nil {
			return err
		}
		if _, delErr := tx.DeletePushTokensByUserID(ctx, userID); delErr != nil {
			return delErr
		}
		payload, _ := json.Marshal(map[string]any{
			"reason":        "logout_all_devices",
			"token_version": updated.TokenVersion,
		})
		var seqErr error
		changeSeq, seqErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityUserState,
			EntityID:   userID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return seqErr
	})
	if err != nil {
		return err
	}
	_ = s.SyncAuthStateCache(ctx, updated)
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventAccountRevoked,
		UserID:    updated.ID,
		ChangeSeq: changeSeq,
		Data: protocol.AccountRevokedEventData{
			Reason:       "logout_all_devices",
			Status:       updated.Status,
			TokenVersion: updated.TokenVersion,
		},
	})
	return nil
}

// ChangePassword allows an authenticated user to change their password after verifying current_password.
// Security policy: keeps the current request's session active while immediately revoking all other device sessions.
func (s *Service) ChangePassword(ctx context.Context, userID, currentSessionID string, req protocol.ChangePasswordRequest) (protocol.ChangePasswordResponse, error) {
	if req.CurrentPassword == "" {
		return protocol.ChangePasswordResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请输入当前密码")
	}
	if len(req.NewPassword) < 8 || len(req.NewPassword) > 128 {
		return protocol.ChangePasswordResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "新密码长度需在 8 到 128 个字符之间")
	}

	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ChangePasswordResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "account not found")
		}
		return protocol.ChangePasswordResponse{}, err
	}
	if !VerifyPassword(req.CurrentPassword, u.PasswordHash) {
		return protocol.ChangePasswordResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrInvalidCredentials, "当前密码不正确")
	}
	if req.NewPassword == req.CurrentPassword {
		return protocol.ChangePasswordResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "新密码不能与当前密码相同")
	}

	newHash, err := HashPassword(req.NewPassword)
	if err != nil {
		return protocol.ChangePasswordResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, err.Error())
	}

	var (
		revokedOther int
		updatedUser  store.User
		changeSeq    int64
	)
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if err := tx.AcquireUserAuthLock(ctx, userID); err != nil {
			return err
		}
		var upErr error
		updatedUser, upErr = tx.UpdateUserPassword(ctx, userID, newHash)
		if upErr != nil {
			return upErr
		}
		var revErr error
		revokedOther, revErr = tx.RevokeOtherUserSessions(ctx, userID, currentSessionID)
		if revErr != nil {
			return revErr
		}
		if _, delErr := tx.DeletePushTokensByUserExceptSession(ctx, userID, currentSessionID); delErr != nil {
			return delErr
		}
		payload, _ := json.Marshal(map[string]any{
			"reason":                 "password_changed",
			"revoked_other_sessions": revokedOther,
		})
		var syncErr error
		changeSeq, syncErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityUserState,
			EntityID:   userID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return syncErr
	})
	if err != nil {
		return protocol.ChangePasswordResponse{}, err
	}

	// Actively disconnect all other devices' SSE streams while keeping currentSessionID online.
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventAccountRevoked,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.AccountRevokedEventData{
			Reason:          "password_changed",
			Status:          updatedUser.Status,
			TokenVersion:    updatedUser.TokenVersion,
			ExceptSessionID: strings.TrimSpace(currentSessionID),
		},
	})

	return protocol.ChangePasswordResponse{
		OK:                   true,
		RevokedOtherSessions: revokedOther,
	}, nil
}

func (s *Service) ensureDefaultBotForUser(ctx context.Context, userID string) error {
	bot, created, err := s.store.EnsureDefaultBot(ctx, userID, nil)
	if err != nil {
		return err
	}
	if !created {
		return nil
	}
	dto := bot.ToDTO()
	payload, _ := json.Marshal(dto)
	changeSeq, err := s.store.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     userID,
		EntityType: protocol.SyncEntityBot,
		EntityID:   bot.ID,
		Op:         protocol.SyncOpUpsert,
		Payload:    payload,
	})
	if err != nil {
		return err
	}
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventBotUpdated,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.BotUpdatedEventData{
			BotID: dto.ID,
			Bot:   &dto,
		},
	})
	return nil
}

// Me returns the authenticated user's profile, approval status, and whether the active platform model supports vision.
func (s *Service) Me(ctx context.Context, userID string) (protocol.MeResponse, error) {
	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MeResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "account not found")
		}
		return protocol.MeResponse{}, err
	}
	supportsVision := false
	if def, err := s.store.GetDefaultModel(ctx); err == nil && def != nil && def.IsEnabled {
		supportsVision = def.SupportsVision
	}
	return protocol.MeResponse{
		User:                      u.ToDTO(),
		ActiveModelSupportsVision: supportsVision,
	}, nil
}

// ResetPassword consumes a one-time admin-issued reset code, sets the new password,
// increments token_version, revokes all sessions, refreshes cache, and broadcasts account_revoked.
func (s *Service) ResetPassword(ctx context.Context, req protocol.ResetPasswordRequest) error {
	return s.ResetPasswordWithRateKey(ctx, req, "")
}

// ResetPasswordWithRateKey enforces IP + email rate limits against reset-code brute force before resetting password.
func (s *Service) ResetPasswordWithRateKey(ctx context.Context, req protocol.ResetPasswordRequest, rateKey string) error {
	email := strings.TrimSpace(strings.ToLower(req.Email))
	if s.cache != nil && s.cfg.LoginRateLimitMax > 0 {
		window := s.cfg.LoginRateLimitWindow
		if window <= 0 {
			window = time.Minute
		}
		if rateKey != "" {
			allowed, _, err := s.cache.AllowRateLimit(ctx, "reset_pw:ip:"+rateKey, s.cfg.LoginRateLimitMax, window)
			if err == nil && !allowed {
				return httpx.NewError(http.StatusTooManyRequests, protocol.ErrRateLimited, "too many password reset attempts, please try again later")
			}
		}
		if email != "" {
			allowed, _, err := s.cache.AllowRateLimit(ctx, "reset_pw:email:"+email, s.cfg.LoginRateLimitMax, window)
			if err == nil && !allowed {
				return httpx.NewError(http.StatusTooManyRequests, protocol.ErrRateLimited, "too many password reset attempts for this account, please try again later")
			}
		}
	}
	normCode := NormalizeResetCode(req.Code)
	if email == "" || normCode == "" {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "email and reset code are required")
	}
	if len(req.NewPassword) < 8 || len(req.NewPassword) > 128 {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "new_password must be between 8 and 128 characters")
	}

	u, err := s.store.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrInvalidResetCode, "invalid or expired reset code")
		}
		return err
	}

	newHash, err := HashPassword(req.NewPassword)
	if err != nil {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, err.Error())
	}

	codeHash := HashToken(normCode)
	var updated store.User
	var changeSeq int64
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if err := tx.AcquireUserAuthLock(ctx, u.ID); err != nil {
			return err
		}
		if _, err := tx.ConsumePasswordResetCode(ctx, u.ID, codeHash, s.now()); err != nil {
			if errors.Is(err, store.ErrInvalidResetCode) {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrInvalidResetCode, "invalid or expired reset code")
			}
			return err
		}
		var upErr error
		updated, upErr = tx.UpdateUserPasswordAndBumpTokenVersion(ctx, u.ID, newHash)
		if upErr != nil {
			return upErr
		}
		if err := tx.RevokeAllUserSessions(ctx, u.ID); err != nil {
			return err
		}
		if _, delErr := tx.DeletePushTokensByUserID(ctx, u.ID); delErr != nil {
			return delErr
		}
		payload, _ := json.Marshal(map[string]any{
			"reason":        "password_reset",
			"token_version": updated.TokenVersion,
		})
		changeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     u.ID,
			EntityType: protocol.SyncEntityUserState,
			EntityID:   u.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return err
	})
	if err != nil {
		return err
	}

	_ = s.SyncAuthStateCache(ctx, updated)
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventAccountRevoked,
		UserID:    updated.ID,
		ChangeSeq: changeSeq,
		Data: protocol.AccountRevokedEventData{
			Reason:       "password_reset",
			Status:       updated.Status,
			TokenVersion: updated.TokenVersion,
		},
	})
	return nil
}

// ResolveAuthState fetches the user's hot auth state from StateCache, falling back to the store on cache miss.
func (s *Service) ResolveAuthState(ctx context.Context, userID string) (realtime.AuthState, error) {
	if s.cache != nil {
		if state, ok, err := s.cache.GetAuthState(ctx, userID); err == nil && ok && state != nil {
			return *state, nil
		}
	}
	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return realtime.AuthState{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "account not found")
		}
		return realtime.AuthState{}, err
	}
	state := realtime.AuthState{
		UserID:       u.ID,
		Role:         u.Role,
		Status:       u.Status,
		TokenVersion: u.TokenVersion,
	}
	if s.cache != nil {
		_ = s.cache.SetAuthState(ctx, state, authStateCacheTTL)
	}
	return state, nil
}

func (s *Service) SyncAuthStateCache(ctx context.Context, u store.User) error {
	if s.cache == nil {
		return nil
	}
	return s.cache.SetAuthState(ctx, realtime.AuthState{
		UserID:       u.ID,
		Role:         u.Role,
		Status:       u.Status,
		TokenVersion: u.TokenVersion,
	}, authStateCacheTTL)
}

func (s *Service) issueTokenPair(ctx context.Context, u store.User, deviceID string, platform protocol.DevicePlatform) (protocol.AuthTokenResponse, error) {
	resp, _, err := s.issueTokenPairWithStore(ctx, s.store, u, deviceID, platform)
	if err != nil {
		return protocol.AuthTokenResponse{}, err
	}
	_ = s.SyncAuthStateCache(ctx, u)
	return resp, nil
}

func (s *Service) issueTokenPairWithStore(ctx context.Context, st store.Store, u store.User, deviceID string, platform protocol.DevicePlatform) (protocol.AuthTokenResponse, string, error) {
	rawRefresh, err := GenerateOpaqueToken()
	if err != nil {
		return protocol.AuthTokenResponse{}, "", err
	}
	refreshExp := s.now().Add(s.cfg.RefreshTokenTTL)
	sess, err := st.CreateSession(ctx, store.UserSession{
		UserID:           u.ID,
		RefreshTokenHash: HashToken(rawRefresh),
		DeviceID:         strings.TrimSpace(deviceID),
		Platform:         protocol.NormalizePlatform(platform),
		ExpiresAt:        refreshExp,
	})
	if err != nil {
		return protocol.AuthTokenResponse{}, "", err
	}
	accessToken, accessExp, err := s.signer.SignAccessTokenWithSession(u.ID, u.Role, u.TokenVersion, sess.ID, s.cfg.AccessTokenTTL)
	if err != nil {
		return protocol.AuthTokenResponse{}, "", err
	}
	return protocol.AuthTokenResponse{
		AccessToken:      accessToken,
		AccessExpiresAt:  accessExp,
		RefreshToken:     rawRefresh,
		RefreshExpiresAt: refreshExp,
		User:             u.ToDTO(),
	}, sess.ID, nil
}

func checkLoginStatus(status protocol.UserStatus) error {
	switch status {
	case protocol.UserStatusActive, protocol.UserStatusPending:
		return nil
	case protocol.UserStatusDisabled:
		return httpx.NewError(http.StatusForbidden, protocol.ErrAccountDisabled, "account has been disabled by an administrator")
	case protocol.UserStatusRejected:
		return httpx.NewError(http.StatusForbidden, protocol.ErrAccountRejected, "account registration was rejected")
	default:
		return httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "account status does not permit login")
	}
}
