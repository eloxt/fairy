package auth

import (
	"context"
	"net/http"
	"strings"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/shared/protocol"
)

type principalCtxKey struct{}

// Principal holds the verified user identity attached to request contexts.
type Principal struct {
	UserID       string
	Role         protocol.UserRole
	Status       protocol.UserStatus
	TokenVersion int
	SessionID    string
}

func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalCtxKey{}).(Principal)
	return p, ok
}

// Authenticate verifies the Bearer Access JWT against the hot StateCache (token_version + account status).
// When allowPending is false, pending users receive 403 ERR_ACCOUNT_PENDING and cannot access business endpoints.
func (s *Service) Authenticate(allowPending bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, err := s.authenticateRequest(r, allowPending)
		if err != nil {
			httpx.WriteError(w, err)
			return
		}
		ctx := context.WithValue(r.Context(), principalCtxKey{}, principal)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Service) authenticateRequest(r *http.Request, allowPending bool) (Principal, error) {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(strings.ToLower(authz), "bearer ") {
		return Principal{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing bearer token")
	}
	rawToken := strings.TrimSpace(authz[len("bearer "):])
	claims, err := s.signer.VerifyAccessToken(rawToken)
	if err != nil {
		return Principal{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "invalid or expired access token")
	}

	state, err := s.ResolveAuthState(r.Context(), claims.UserID)
	if err != nil {
		return Principal{}, err
	}

	// Account status checks & instant token_version revocation gate.
	switch state.Status {
	case protocol.UserStatusDisabled:
		return Principal{}, httpx.NewError(http.StatusForbidden, protocol.ErrAccountDisabled, "account has been disabled")
	case protocol.UserStatusRejected:
		return Principal{}, httpx.NewError(http.StatusForbidden, protocol.ErrAccountRejected, "account registration was rejected")
	}

	if claims.TokenVersion != state.TokenVersion {
		return Principal{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "session has been revoked, please log in again")
	}

	if claims.SessionID != "" {
		sess, sessErr := s.store.GetSessionByID(r.Context(), claims.SessionID)
		if sessErr != nil || sess.UserID != state.UserID || sess.RevokedAt != nil || !s.now().Before(sess.ExpiresAt) {
			return Principal{}, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "session has been revoked, please log in again")
		}
	}

	if state.Status == protocol.UserStatusPending && !allowPending {
		return Principal{}, httpx.NewError(http.StatusForbidden, protocol.ErrAccountPending, "account is pending administrator approval")
	}

	return Principal{
		UserID:       state.UserID,
		Role:         state.Role,
		Status:       state.Status,
		TokenVersion: state.TokenVersion,
		SessionID:    claims.SessionID,
	}, nil
}

// RequireAdmin enforces that the authenticated principal holds owner or admin role.
func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := PrincipalFromContext(r.Context())
		if !ok {
			httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "authentication required"))
			return
		}
		if !p.Role.IsAdmin() {
			httpx.WriteError(w, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "administrator access required"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
