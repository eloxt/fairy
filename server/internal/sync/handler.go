package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/push"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/shared/protocol"
)

const mobileForegroundSSELeaseTTL = 45 * time.Second

type Handler struct {
	svc         *Service
	authSvc     *auth.Service
	cache       realtime.StateCache
	shutdownCtx context.Context
}

func NewHandler(svc *Service, authSvc *auth.Service) *Handler {
	return &Handler{svc: svc, authSvc: authSvc}
}

func (h *Handler) SetStateCache(cache realtime.StateCache) {
	h.cache = cache
}

func (h *Handler) SetShutdownContext(ctx context.Context) {
	h.shutdownCtx = ctx
}

func (h *Handler) shutdownDone() <-chan struct{} {
	if h.shutdownCtx != nil {
		return h.shutdownCtx.Done()
	}
	return nil
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	active := func(fn http.HandlerFunc) http.Handler {
		return h.authSvc.Authenticate(false, fn)
	}
	mux.Handle("GET /v1/sync/bootstrap", active(h.handleBootstrap))
	mux.Handle("GET /v1/sync/changes", active(h.handleChanges))
	mux.Handle("GET /v1/sync/events", active(h.handleEvents))
}

func (h *Handler) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	resp, err := h.svc.BootstrapV25(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleChanges(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	q := r.URL.Query()
	var sinceSeq int64
	if raw := strings.TrimSpace(q.Get("since_seq")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid since_seq"))
			return
		}
		sinceSeq = v
	}
	limit := 200
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid limit"))
			return
		}
		limit = v
	}
	resp, err := h.svc.ListChanges(r.Context(), p.UserID, sinceSeq, limit)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleEvents(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	sub, err := h.svc.SubscribeUserEvents(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	defer sub.Close()

	// Track active mobile foreground SSE stream in StateCache so APNs popups are suppressed
	// for this specific session while the user is actively viewing the app.
	var (
		fgKey   string
		fgToken []byte
	)
	clientPlatform := strings.ToLower(strings.TrimSpace(r.Header.Get(protocol.HeaderFairyClientPlatform)))
	if (clientPlatform == string(protocol.PushPlatformIOS) || clientPlatform == string(protocol.PushPlatformAndroid)) &&
		strings.TrimSpace(p.SessionID) != "" && h.cache != nil {
		fgKey = push.MobileForegroundCacheKey(p.UserID, p.SessionID)
		fgToken = []byte(uuid.NewString())
		_ = h.cache.SetKV(r.Context(), fgKey, fgToken, mobileForegroundSSELeaseTTL)
		defer func() {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, _ = h.cache.CompareAndDeleteKV(cleanCtx, fgKey, fgToken)
		}()
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	_, _ = fmt.Fprint(w, ": connected\n\n")
	if flusher != nil {
		flusher.Flush()
	}

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.shutdownDone():
			return
		case raw, open := <-sub.Messages():
			if !open {
				return
			}
			var env struct {
				Event     protocol.UserEventType `json:"event"`
				ChangeSeq int64                  `json:"change_seq,omitempty"`
				Data      json.RawMessage        `json:"data,omitempty"`
			}
			if err := json.Unmarshal(raw, &env); err != nil {
				continue
			}
			if env.Event == protocol.UserEventAccountRevoked && len(env.Data) > 0 {
				var revData protocol.AccountRevokedEventData
				if json.Unmarshal(env.Data, &revData) == nil {
					if revData.TargetSessionID != "" && p.SessionID != revData.TargetSessionID {
						continue
					}
					if revData.ExceptSessionID != "" && p.SessionID == revData.ExceptSessionID {
						continue
					}
				}
			}
			if env.ChangeSeq > 0 {
				_, _ = fmt.Fprintf(w, "id: %d\n", env.ChangeSeq)
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", env.Event, raw); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
			if env.Event == protocol.UserEventAccountRevoked {
				return
			}
		case <-ticker.C:
			if fgKey != "" && h.cache != nil {
				_ = h.cache.SetKV(r.Context(), fgKey, fgToken, mobileForegroundSSELeaseTTL)
			}
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}
