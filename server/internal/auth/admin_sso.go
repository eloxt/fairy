package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	AdminRefreshCookieName = "fairy_admin_refresh"
	adminRefreshCookiePath = "/v1/auth"
	adminSSOCachePrefix    = "fairy:admin:sso:"
	adminSSOTTL            = 30 * time.Second
	adminHandoffRateLimit  = 10
	adminExchangeRateLimit = 20
	adminSSORateWindow     = time.Minute
	adminSSOCodeMaxLen     = 128
)

type adminSSOPayload struct {
	UserID       string `json:"user_id"`
	SessionID    string `json:"session_id"`
	TokenVersion int    `json:"token_version"`
	IssuedAt     int64  `json:"issued_at"`
}

func (s *Service) RefreshTokenTTL() time.Duration {
	if s.cfg.RefreshTokenTTL > 0 {
		return s.cfg.RefreshTokenTTL
	}
	return 30 * 24 * time.Hour
}

// AdminHandoff generates a 30-second single-use SSO code stored in StateCache for an authenticated admin.
// Always re-validates live account role/status/token_version and originating session directly against the
// store to eliminate the 5-minute AuthState cache staleness window.
func (s *Service) AdminHandoff(ctx context.Context, p Principal) (protocol.AdminHandoffResponse, error) {
	if s.cache == nil {
		return protocol.AdminHandoffResponse{}, httpx.NewError(http.StatusInternalServerError, protocol.ErrInternal, "state cache unavailable")
	}

	u, err := s.store.GetUserByID(ctx, p.UserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AdminHandoffResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "account not found")
		}
		return protocol.AdminHandoffResponse{}, err
	}
	if u.Status != protocol.UserStatusActive {
		if statusErr := checkLoginStatus(u.Status); statusErr != nil {
			return protocol.AdminHandoffResponse{}, statusErr
		}
		return protocol.AdminHandoffResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrAccountPending, "active administrator account required")
	}
	if !u.Role.IsAdmin() {
		return protocol.AdminHandoffResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "administrator access required")
	}
	if p.TokenVersion > 0 && u.TokenVersion != p.TokenVersion {
		return protocol.AdminHandoffResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "session has been revoked, please log in again")
	}
	if p.SessionID != "" {
		sess, sessErr := s.store.GetSessionByID(ctx, p.SessionID)
		if sessErr != nil || sess.UserID != u.ID || sess.RevokedAt != nil || !s.now().Before(sess.ExpiresAt) {
			return protocol.AdminHandoffResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "session has been revoked, please log in again")
		}
	}

	allowed, _, err := s.cache.AllowRateLimit(ctx, "admin_handoff:user:"+u.ID, adminHandoffRateLimit, adminSSORateWindow)
	if err == nil && !allowed {
		return protocol.AdminHandoffResponse{}, httpx.NewError(http.StatusTooManyRequests, protocol.ErrRateLimited, "too many admin sign-in handoff requests, please try again later")
	}

	code, err := GenerateOpaqueToken()
	if err != nil {
		return protocol.AdminHandoffResponse{}, err
	}
	payload := adminSSOPayload{
		UserID:       u.ID,
		SessionID:    p.SessionID,
		TokenVersion: u.TokenVersion,
		IssuedAt:     s.now().Unix(),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return protocol.AdminHandoffResponse{}, err
	}
	if err := s.cache.SetKV(ctx, adminSSOCachePrefix+code, raw, adminSSOTTL); err != nil {
		return protocol.AdminHandoffResponse{}, err
	}

	return protocol.AdminHandoffResponse{
		Code:      code,
		ExpiresIn: int(adminSSOTTL / time.Second),
	}, nil
}

func isValidAdminSSOCode(code string) bool {
	if len(code) == 0 || len(code) > adminSSOCodeMaxLen {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// AdminExchange atomically consumes a one-time SSO code via CompareAndDeleteKV, re-validates the admin
// account and originating session, and mints a fresh platform="web" token pair.
func (s *Service) AdminExchange(ctx context.Context, req protocol.AdminExchangeRequest, rateKey string) (protocol.AuthTokenResponse, error) {
	if s.cache == nil {
		return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusInternalServerError, protocol.ErrInternal, "state cache unavailable")
	}
	if rateKey != "" {
		allowed, _, err := s.cache.AllowRateLimit(ctx, "admin_exchange:ip:"+rateKey, adminExchangeRateLimit, adminSSORateWindow)
		if err == nil && !allowed {
			return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusTooManyRequests, protocol.ErrRateLimited, "too many admin exchange attempts, please try again later")
		}
	}

	code := strings.TrimSpace(req.Code)
	if !isValidAdminSSOCode(code) {
		return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "invalid or expired sign-in code")
	}

	key := adminSSOCachePrefix + code
	raw, ok, err := s.cache.GetKV(ctx, key)
	if err != nil {
		return protocol.AuthTokenResponse{}, err
	}
	if !ok {
		return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "invalid or expired sign-in code")
	}

	// Atomic single-use consumption: only one concurrent caller can win CompareAndDeleteKV.
	deleted, err := s.cache.CompareAndDeleteKV(ctx, key, raw)
	if err != nil {
		return protocol.AuthTokenResponse{}, err
	}
	if !deleted {
		return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "invalid or expired sign-in code")
	}

	var payload adminSSOPayload
	if err := json.Unmarshal(raw, &payload); err != nil || payload.UserID == "" {
		return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "invalid or expired sign-in code")
	}

	u, err := s.store.GetUserByID(ctx, payload.UserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "account not found")
		}
		return protocol.AuthTokenResponse{}, err
	}

	if u.Status != protocol.UserStatusActive {
		if err := checkLoginStatus(u.Status); err != nil {
			return protocol.AuthTokenResponse{}, err
		}
		return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrAccountPending, "account is pending administrator approval")
	}
	if !u.Role.IsAdmin() {
		return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "administrator access required")
	}
	if payload.TokenVersion > 0 && u.TokenVersion != payload.TokenVersion {
		return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "session has been revoked, please log in again")
	}
	if payload.SessionID != "" {
		sess, sessErr := s.store.GetSessionByID(ctx, payload.SessionID)
		if sessErr != nil || sess.UserID != u.ID || sess.RevokedAt != nil || !s.now().Before(sess.ExpiresAt) {
			return protocol.AuthTokenResponse{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "session has been revoked, please log in again")
		}
	}

	return s.issueTokenPair(ctx, u, "admin-web", protocol.PlatformWeb)
}

// LogoutByRefreshCookie revokes the session associated with an HttpOnly fairy_admin_refresh cookie,
// allowing logout cleanup even when the caller's Access JWT has already expired.
// All revocation validity checks execute transactionally under AcquireUserAuthLock so already-revoked
// or expired sessions are handled idempotently without duplicate revoke events or TOCTOU races.
func (s *Service) LogoutByRefreshCookie(ctx context.Context, rawRefresh string, allDevices bool) error {
	rawRefresh = strings.TrimSpace(rawRefresh)
	if rawRefresh == "" {
		return nil
	}
	hash := HashToken(rawRefresh)
	peek, err := s.store.GetSessionByRefreshHash(ctx, hash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}

	now := s.now()
	var (
		revokedID     string
		revokedAll    bool
		updatedUser   store.User
		allChangeSeq  int64
		sessionUser   store.User
	)
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if err := tx.AcquireUserAuthLock(ctx, peek.UserID); err != nil {
			return err
		}
		sess, sErr := tx.GetSessionByRefreshHash(ctx, hash)
		if sErr != nil {
			if errors.Is(sErr, store.ErrNotFound) {
				return nil
			}
			return sErr
		}
		if sess.RevokedAt != nil || !now.Before(sess.ExpiresAt) {
			return nil
		}
		if allDevices {
			var bumpErr error
			updatedUser, bumpErr = tx.BumpUserTokenVersion(ctx, sess.UserID)
			if bumpErr != nil {
				return bumpErr
			}
			if err := tx.RevokeAllUserSessions(ctx, sess.UserID); err != nil {
				return err
			}
			if _, delErr := tx.DeletePushTokensByUserID(ctx, sess.UserID); delErr != nil {
				return delErr
			}
			payload, _ := json.Marshal(map[string]any{
				"reason":        "logout_all_devices",
				"token_version": updatedUser.TokenVersion,
			})
			var seqErr error
			allChangeSeq, seqErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     sess.UserID,
				EntityType: protocol.SyncEntityUserState,
				EntityID:   sess.UserID,
				Op:         protocol.SyncOpUpsert,
				Payload:    payload,
			})
			if seqErr != nil {
				return seqErr
			}
			revokedAll = true
			return nil
		}

		if u, uErr := tx.GetUserByID(ctx, sess.UserID); uErr == nil {
			sessionUser = u
		}
		if err := tx.RevokeSessionByID(ctx, sess.ID); err != nil {
			return err
		}
		if _, delErr := tx.DeletePushTokensBySessionID(ctx, sess.ID); delErr != nil {
			return delErr
		}
		revokedID = sess.ID
		return nil
	})
	if err != nil {
		return err
	}
	if revokedAll {
		_ = s.SyncAuthStateCache(ctx, updatedUser)
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventAccountRevoked,
			UserID:    updatedUser.ID,
			ChangeSeq: allChangeSeq,
			Data: protocol.AccountRevokedEventData{
				Reason:       "logout_all_devices",
				Status:       updatedUser.Status,
				TokenVersion: updatedUser.TokenVersion,
			},
		})
		return nil
	}
	if revokedID != "" && peek.UserID != "" {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:  protocol.UserEventAccountRevoked,
			UserID: peek.UserID,
			Data: protocol.AccountRevokedEventData{
				Reason:          "logout_session",
				Status:          sessionUser.Status,
				TokenVersion:    sessionUser.TokenVersion,
				TargetSessionID: revokedID,
			},
		})
	}
	return nil
}

// validateSameOriginForCookieAuth provides defense-in-depth CSRF protection on cookie-authenticated
// mutation endpoints (/v1/auth/refresh, /v1/auth/logout) by enforcing Sec-Fetch-Site and Origin when present.
func validateSameOriginForCookieAuth(r *http.Request) error {
	if r == nil {
		return nil
	}
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" {
		if !strings.EqualFold(sfs, "same-origin") && !strings.EqualFold(sfs, "none") {
			return httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "cross-site cookie authentication request rejected")
		}
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if strings.EqualFold(origin, "null") {
			return httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "cross-origin cookie authentication request rejected")
		}
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Host == "" || !strings.EqualFold(parsed.Host, strings.TrimSpace(r.Host)) {
			return httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "cross-origin cookie authentication request rejected")
		}
	}
	return nil
}

func setAdminRefreshCookie(w http.ResponseWriter, r *http.Request, trustProxy bool, refreshToken string, ttl time.Duration) {
	maxAge := int(ttl.Seconds())
	if maxAge <= 0 {
		maxAge = 2592000
	}
	http.SetCookie(w, &http.Cookie{
		Name:     AdminRefreshCookieName,
		Value:    refreshToken,
		Path:     adminRefreshCookiePath,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   shouldSetSecureCookie(r, trustProxy),
		SameSite: http.SameSiteStrictMode,
	})
}

func clearAdminRefreshCookie(w http.ResponseWriter, r *http.Request, trustProxy bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     AdminRefreshCookieName,
		Value:    "",
		Path:     adminRefreshCookiePath,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   shouldSetSecureCookie(r, trustProxy),
		SameSite: http.SameSiteStrictMode,
	})
}

func shouldSetSecureCookie(r *http.Request, trustProxy bool) bool {
	if r == nil {
		return true
	}
	if r.TLS != nil {
		return true
	}
	if trustProxy {
		xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
		if idx := strings.IndexByte(xfp, ','); idx >= 0 {
			xfp = strings.TrimSpace(xfp[:idx])
		}
		if strings.EqualFold(xfp, "https") {
			return true
		}
	}
	if isLoopbackHost(r.Host) && isLoopbackRemoteAddr(r.RemoteAddr) {
		return false
	}
	return true
}

func isLoopbackHost(hostPort string) bool {
	host := strings.TrimSpace(hostPort)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func isLoopbackRemoteAddr(remoteAddr string) bool {
	host := strings.TrimSpace(remoteAddr)
	if host == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
