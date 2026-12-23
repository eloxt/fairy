package chat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/shared/protocol"
)

type Handler struct {
	svc     *Service
	authSvc *auth.Service
}

func NewHandler(svc *Service, authSvc *auth.Service) *Handler {
	return &Handler{svc: svc, authSvc: authSvc}
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	active := func(fn http.HandlerFunc) http.Handler {
		return h.authSvc.Authenticate(false, fn)
	}
	mux.Handle("POST /v1/bots/{id}/messages", active(h.handleSendMessage))
	mux.Handle("GET /v1/bots/{id}/messages", active(h.handleListMessages))
	mux.Handle("POST /v1/bots/{id}/messages/{msg_id}/regenerate", active(h.handleRegenerate))
	mux.Handle("GET /v1/runs/{run_id}/stream", active(h.handleStreamRun))
	mux.Handle("POST /v1/runs/{run_id}/stop", active(h.handleStopRun))
	mux.Handle("GET /v1/search/messages", active(h.handleSearchMessages))
}

func (h *Handler) handleSendMessage(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	botID := r.PathValue("id")
	var req protocol.SendMessageRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.SendMessage(r.Context(), claims.UserID, botID, req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, resp)
}

func (h *Handler) handleListMessages(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	botID := r.PathValue("id")
	q := r.URL.Query()
	parseOptInt64 := func(name string) (*int64, error) {
		raw := strings.TrimSpace(q.Get(name))
		if raw == "" {
			return nil, nil
		}
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("invalid %s", name))
		}
		return &v, nil
	}
	beforeSeq, err := parseOptInt64("before_seq")
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	afterSeq, err := parseOptInt64("after_seq")
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	aroundSeq, err := parseOptInt64("around_seq")
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	limit := 50
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid limit"))
			return
		}
		limit = v
	}

	resp, err := h.svc.ListMessages(r.Context(), claims.UserID, botID, beforeSeq, afterSeq, aroundSeq, limit)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleRegenerate(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	botID := r.PathValue("id")
	msgID := r.PathValue("msg_id")
	resp, err := h.svc.RegenerateMessage(r.Context(), claims.UserID, botID, msgID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleStopRun(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	runID := r.PathValue("run_id")
	resp, err := h.svc.StopRun(r.Context(), claims.UserID, runID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleSearchMessages(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	q := r.URL.Query()
	query := q.Get("q")
	var botIDPtr *string
	if bid := strings.TrimSpace(q.Get("bot_id")); bid != "" {
		botIDPtr = &bid
	}
	limit := 30
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			limit = v
		}
	}
	resp, err := h.svc.SearchMessages(r.Context(), claims.UserID, botIDPtr, query, limit)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleStreamRun(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	runID := r.PathValue("run_id")
	rs, err := h.svc.getRunForUser(claims.UserID, runID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}

	var afterSeq int64
	lastIDRaw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if lastIDRaw == "" {
		lastIDRaw = strings.TrimSpace(r.URL.Query().Get("last_event_id"))
	}
	if lastIDRaw != "" {
		if v, err := strconv.ParseInt(lastIDRaw, 10, 64); err == nil && v >= 0 {
			afterSeq = v
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	writeEvent := func(be bufferedEvent) error {
		payload, err := json.Marshal(be.envelope)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", be.seq, be.envelope.Event, payload); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	backlog, ch, unsub, alreadyFinished := rs.snapshotAndSubscribe(afterSeq)
	defer unsub()

	for _, be := range backlog {
		if err := writeEvent(be); err != nil {
			return
		}
		if isTerminalSSEEvent(be.envelope.Event) {
			return
		}
	}
	if alreadyFinished || ch == nil {
		return
	}

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case be, open := <-ch:
			if !open {
				return
			}
			if err := writeEvent(be); err != nil {
				return
			}
			if isTerminalSSEEvent(be.envelope.Event) {
				return
			}
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func isTerminalSSEEvent(ev protocol.SSEEventType) bool {
	return ev == protocol.SSEEventDone || ev == protocol.SSEEventStopped || ev == protocol.SSEEventError
}
