package push

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

var validPushTokenRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{32,512}$`)

type Handler struct {
	store           store.Store
	authSvc         *auth.Service
	defaultBundleID string
}

func NewHandler(st store.Store, authSvc *auth.Service, defaultBundleID string) *Handler {
	return &Handler{
		store:           st,
		authSvc:         authSvc,
		defaultBundleID: strings.TrimSpace(defaultBundleID),
	}
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.Handle("POST /v1/devices/push-token", h.authSvc.Authenticate(false, http.HandlerFunc(h.handleRegisterPushToken)))
	mux.Handle("DELETE /v1/devices/push-token", h.authSvc.Authenticate(false, http.HandlerFunc(h.handleDeletePushToken)))
}

func (h *Handler) handleRegisterPushToken(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "unauthorized"))
		return
	}
	if strings.TrimSpace(p.SessionID) == "" {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "active session is required to register a push token"))
		return
	}

	var req protocol.RegisterPushTokenRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}

	platform := strings.ToLower(strings.TrimSpace(req.Platform))
	if platform != string(protocol.PushPlatformIOS) && platform != string(protocol.PushPlatformAndroid) {
		httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "platform must be ios or android"))
		return
	}
	env := strings.ToLower(strings.TrimSpace(req.Environment))
	if env == "" {
		env = string(protocol.PushEnvironmentProduction)
	}
	if env != string(protocol.PushEnvironmentSandbox) && env != string(protocol.PushEnvironmentProduction) {
		httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "environment must be sandbox or production"))
		return
	}
	token := strings.TrimSpace(req.PushToken)
	if !validPushTokenRe.MatchString(token) {
		httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "push_token must be 32-512 printable ASCII characters"))
		return
	}
	bundleID := strings.TrimSpace(req.BundleID)
	if len(bundleID) > 128 {
		httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "bundle_id exceeds 128 characters"))
		return
	}
	if bundleID == "" {
		bundleID = h.defaultBundleID
	}

	if req.QuietStartHour < 0 || req.QuietStartHour > 23 || req.QuietEndHour < 0 || req.QuietEndHour > 23 {
		httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "quiet hours must be between 0 and 23"))
		return
	}
	if req.QuietHoursEnabled && req.QuietStartHour == req.QuietEndHour {
		httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "quiet_start_hour and quiet_end_hour cannot be equal when quiet hours are enabled"))
		return
	}

	tz := strings.TrimSpace(req.Timezone)
	if tz == "" {
		tz = "UTC"
	} else if len(tz) > 64 || strings.EqualFold(tz, "Local") {
		httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid IANA timezone"))
		return
	} else if _, err := time.LoadLocation(tz); err != nil {
		httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid IANA timezone"))
		return
	}

	// Verify session exists, belongs to principal, and is active.
	sess, err := h.store.GetSessionByID(r.Context(), p.SessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "session not found"))
			return
		}
		httpx.WriteError(w, err)
		return
	}
	if sess.UserID != p.UserID || sess.RevokedAt != nil || !sess.ExpiresAt.After(time.Now().UTC()) {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "session is inactive or revoked"))
		return
	}

	locale := protocol.NormalizeLocale(req.Locale)
	if strings.TrimSpace(req.Locale) == "" {
		if hdrLocale := protocol.ParseAcceptLanguageOptional(r.Header.Get(protocol.HeaderAcceptLanguage)); hdrLocale != "" {
			locale = hdrLocale
		}
	}

	saved, err := h.store.UpsertPushToken(r.Context(), store.UserPushToken{
		UserID:            p.UserID,
		SessionID:         sess.ID,
		DeviceID:          sess.DeviceID,
		Platform:          platform,
		Environment:       env,
		PushToken:         token,
		BundleID:          bundleID,
		QuietHoursEnabled: req.QuietHoursEnabled,
		QuietStartHour:    req.QuietStartHour,
		QuietEndHour:      req.QuietEndHour,
		Timezone:          tz,
		Locale:            locale,
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "session not found"))
			return
		}
		httpx.WriteError(w, err)
		return
	}

	// Never echo raw push_token back in HTTP responses.
	httpx.WriteOK(w, http.StatusOK, protocol.PushTokenStatusResponse{
		OK:                true,
		Platform:          saved.Platform,
		Environment:       saved.Environment,
		QuietHoursEnabled: saved.QuietHoursEnabled,
		QuietStartHour:    saved.QuietStartHour,
		QuietEndHour:      saved.QuietEndHour,
		Timezone:          saved.Timezone,
		Locale:            saved.Locale,
	})
}

func (h *Handler) handleDeletePushToken(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "unauthorized"))
		return
	}

	var req protocol.DeletePushTokenRequest
	if err := httpx.DecodeOptionalJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}

	token := strings.TrimSpace(req.PushToken)
	if token != "" {
		platform := strings.ToLower(strings.TrimSpace(req.Platform))
		if platform == "" {
			platform = string(protocol.PushPlatformIOS)
		}
		if platform != string(protocol.PushPlatformIOS) && platform != string(protocol.PushPlatformAndroid) {
			httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "platform must be ios or android"))
			return
		}
		if _, err := h.store.DeletePushTokenForUser(r.Context(), p.UserID, platform, token); err != nil {
			httpx.WriteError(w, err)
			return
		}
		httpx.WriteOK(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	if strings.TrimSpace(p.SessionID) != "" {
		if _, err := h.store.DeletePushTokensBySessionID(r.Context(), p.SessionID); err != nil {
			httpx.WriteError(w, err)
			return
		}
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"ok": true})
}
