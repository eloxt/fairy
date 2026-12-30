package auth

import (
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/shared/protocol"
)

type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/auth/register", h.handleRegister)
	mux.HandleFunc("POST /v1/auth/login", h.handleLogin)
	mux.HandleFunc("POST /v1/auth/refresh", h.handleRefresh)
	mux.HandleFunc("POST /v1/auth/logout", h.handleLogout)
	mux.Handle("POST /v1/auth/logout-all", h.svc.Authenticate(true, http.HandlerFunc(h.handleLogoutAll)))
	mux.Handle("POST /v1/auth/change-password", h.svc.Authenticate(false, http.HandlerFunc(h.handleChangePassword)))
	mux.Handle("GET /v1/auth/me", h.svc.Authenticate(true, http.HandlerFunc(h.handleMe)))
	mux.HandleFunc("POST /v1/auth/reset-password", h.handleResetPassword)
	mux.Handle("POST /v1/auth/admin-handoff", h.svc.Authenticate(false, RequireAdmin(http.HandlerFunc(h.handleAdminHandoff))))
	mux.HandleFunc("POST /v1/auth/admin-exchange", h.handleAdminExchange)

	// Personal avatar endpoints (PRD v1.8 / V4.7; active accounts only)
	mux.Handle("PUT /v1/me/avatar", h.svc.Authenticate(false, http.HandlerFunc(h.handleUploadAvatar)))
	mux.Handle("POST /v1/me/avatar", h.svc.Authenticate(false, http.HandlerFunc(h.handleUploadAvatar)))
	mux.Handle("GET /v1/me/avatar", h.svc.Authenticate(false, http.HandlerFunc(h.handleGetMyAvatar)))
	mux.Handle("DELETE /v1/me/avatar", h.svc.Authenticate(false, http.HandlerFunc(h.handleDeleteAvatar)))
	mux.Handle("GET /v1/users/{id}/avatar", h.svc.Authenticate(false, http.HandlerFunc(h.handleGetUserAvatar)))
}

func writeAuthError(w http.ResponseWriter, err error) {
	var appErr *httpx.AppError
	if errors.As(err, &appErr) && appErr.HTTPStatus == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "60")
	}
	httpx.WriteError(w, err)
}

func shouldClearAdminCookieOnRefreshError(err error) bool {
	var appErr *httpx.AppError
	if errors.As(err, &appErr) {
		return appErr.HTTPStatus == http.StatusUnauthorized || appErr.HTTPStatus == http.StatusForbidden
	}
	return false
}

func (h *Handler) handleAdminHandoff(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	resp, err := h.svc.AdminHandoff(r.Context(), p)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleAdminExchange(w http.ResponseWriter, r *http.Request) {
	var req protocol.AdminExchangeRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.AdminExchange(r.Context(), req, clientIP(r, h.svc.TrustProxy()))
	if err != nil {
		writeAuthError(w, err)
		return
	}
	setAdminRefreshCookie(w, r, h.svc.TrustProxy(), resp.RefreshToken, h.svc.RefreshTokenTTL())
	httpx.WriteOK(w, http.StatusOK, protocol.AdminExchangeResponse{
		AccessToken:     resp.AccessToken,
		AccessExpiresAt: resp.AccessExpiresAt,
		User:            resp.User,
	})
}

func (h *Handler) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req protocol.RegisterRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.Register(r.Context(), req, clientIP(r, h.svc.TrustProxy()))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, resp)
}

func (h *Handler) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req protocol.LoginRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.Login(r.Context(), req, clientIP(r, h.svc.TrustProxy()))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if protocol.NormalizePlatform(req.Platform) == protocol.PlatformWeb && resp.User.Role.IsAdmin() {
		setAdminRefreshCookie(w, r, h.svc.TrustProxy(), resp.RefreshToken, h.svc.RefreshTokenTTL())
		httpx.WriteOK(w, http.StatusOK, protocol.AdminExchangeResponse{
			AccessToken:     resp.AccessToken,
			AccessExpiresAt: resp.AccessExpiresAt,
			User:            resp.User,
		})
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleRefresh(w http.ResponseWriter, r *http.Request) {
	var req protocol.RefreshRequest
	if err := httpx.DecodeOptionalJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	fromCookie := false
	if strings.TrimSpace(req.RefreshToken) == "" {
		if c, err := r.Cookie(AdminRefreshCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
			if csrfErr := validateSameOriginForCookieAuth(r); csrfErr != nil {
				httpx.WriteError(w, csrfErr)
				return
			}
			req.RefreshToken = strings.TrimSpace(c.Value)
			fromCookie = true
		} else {
			httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing refresh token"))
			return
		}
	}
	var (
		resp protocol.AuthTokenResponse
		err  error
	)
	if fromCookie {
		resp, err = h.svc.RefreshAdminCookie(r.Context(), req)
	} else {
		resp, err = h.svc.Refresh(r.Context(), req)
	}
	if err != nil {
		if fromCookie && shouldClearAdminCookieOnRefreshError(err) {
			clearAdminRefreshCookie(w, r, h.svc.TrustProxy())
		}
		httpx.WriteError(w, err)
		return
	}
	if fromCookie {
		setAdminRefreshCookie(w, r, h.svc.TrustProxy(), resp.RefreshToken, h.svc.RefreshTokenTTL())
		httpx.WriteOK(w, http.StatusOK, protocol.AdminExchangeResponse{
			AccessToken:     resp.AccessToken,
			AccessExpiresAt: resp.AccessExpiresAt,
			User:            resp.User,
		})
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleLogout(w http.ResponseWriter, r *http.Request) {
	var cookieToken string
	if c, err := r.Cookie(AdminRefreshCookieName); err == nil {
		cookieToken = strings.TrimSpace(c.Value)
	}
	if cookieToken != "" {
		if csrfErr := validateSameOriginForCookieAuth(r); csrfErr != nil {
			httpx.WriteError(w, csrfErr)
			return
		}
	}

	p, authErr := h.svc.authenticateRequest(r, true)
	if authErr != nil {
		if cookieToken == "" {
			httpx.WriteError(w, authErr)
			return
		}
		var req protocol.LogoutRequest
		if err := httpx.DecodeOptionalJSON(r, &req); err != nil {
			httpx.WriteError(w, err)
			return
		}
		if err := h.svc.LogoutByRefreshCookie(r.Context(), cookieToken, req.AllDevices); err != nil {
			httpx.WriteError(w, err)
			return
		}
		clearAdminRefreshCookie(w, r, h.svc.TrustProxy())
		httpx.WriteOK(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	var req protocol.LogoutRequest
	if err := httpx.DecodeOptionalJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	if err := h.svc.LogoutWithSession(r.Context(), p.UserID, p.SessionID, req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	if cookieToken != "" {
		if !req.AllDevices && cookieToken != strings.TrimSpace(req.RefreshToken) {
			if err := h.svc.LogoutWithSession(r.Context(), p.UserID, "", protocol.LogoutRequest{RefreshToken: cookieToken}); err != nil {
				httpx.WriteError(w, err)
				return
			}
		}
		clearAdminRefreshCookie(w, r, h.svc.TrustProxy())
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleLogoutAll(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	if err := h.svc.LogoutAll(r.Context(), p.UserID); err != nil {
		httpx.WriteError(w, err)
		return
	}
	if c, err := r.Cookie(AdminRefreshCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		clearAdminRefreshCookie(w, r, h.svc.TrustProxy())
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	var req protocol.ChangePasswordRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.ChangePassword(r.Context(), p.UserID, p.SessionID, req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUploadAvatar(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	data, err := readAvatarUploadBody(w, r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, err := h.svc.UploadAvatar(r.Context(), p.UserID, data)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, dto)
}

func (h *Handler) handleGetMyAvatar(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	h.serveAvatar(w, r, p, p.UserID)
}

func (h *Handler) handleGetUserAvatar(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	h.serveAvatar(w, r, p, r.PathValue("id"))
}

func (h *Handler) serveAvatar(w http.ResponseWriter, r *http.Request, p Principal, targetUserID string) {
	av, err := h.svc.GetAvatar(r.Context(), p, targetUserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	w.Header().Set("Content-Type", av.ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if av.ETag != "" {
		w.Header().Set("ETag", av.ETag)
		if matchETag(r.Header.Get("If-None-Match"), av.ETag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(av.Data)
}

func (h *Handler) handleDeleteAvatar(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	dto, err := h.svc.DeleteAvatar(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, dto)
}

func (h *Handler) handleMe(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	resp, err := h.svc.Me(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	var req protocol.ResetPasswordRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	if err := h.svc.ResetPasswordWithRateKey(r.Context(), req, clientIP(r, h.svc.TrustProxy())); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"ok": true})
}

func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			// Scan from right to left so client-supplied leftmost spoofed entries cannot bypass rate limiting;
			// the rightmost valid IP is the one appended by the trusted reverse proxy.
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				cand := strings.TrimSpace(parts[i])
				if cand == "" {
					continue
				}
				if h, _, err := net.SplitHostPort(cand); err == nil {
					cand = h
				}
				cand = strings.Trim(cand, "[]")
				if ip := net.ParseIP(cand); ip != nil {
					return ip.String()
				}
			}
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}
