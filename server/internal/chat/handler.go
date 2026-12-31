package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/shared/protocol"
)

type Handler struct {
	svc         *Service
	authSvc     *auth.Service
	shutdownCtx context.Context
}

func NewHandler(svc *Service, authSvc *auth.Service) *Handler {
	return &Handler{svc: svc, authSvc: authSvc}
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
		return httpx.LocaleMiddleware(h.authSvc.Authenticate(false, fn))
	}
	mux.Handle("POST /v1/bots/{id}/messages", active(h.handleSendMessage))
	mux.Handle("GET /v1/bots/{id}/messages", active(h.handleListMessages))
	mux.Handle("POST /v1/bots/{id}/messages/{msg_id}/retry", active(h.handleRetryMessage))
	mux.Handle("GET /v1/runs/{run_id}/stream", active(h.handleStreamRun))
	mux.Handle("POST /v1/runs/{run_id}/stop", active(h.handleStopRun))
	mux.Handle("GET /v1/search/messages", active(h.handleSearchMessages))
	mux.Handle("POST /v1/approvals/{id}/approve", active(h.handleApproveToolApproval))
	mux.Handle("POST /v1/approvals/{id}/cancel", active(h.handleCancelToolApproval))
	mux.Handle("POST /v1/approvals/{id}/stop", active(h.handleStopToolApproval))
	mux.Handle("GET /v1/bots/{id}/approvals", active(h.handleListBotApprovals))
	mux.Handle("POST /v1/questions/{id}/answer", active(h.handleAnswerToolQuestion))
	mux.Handle("POST /v1/questions/{id}/cancel", active(h.handleCancelToolQuestion))
	mux.Handle("POST /v1/browser-handoffs/{id}/resume", active(h.handleResumeBrowserHandoff))
	mux.Handle("POST /v1/browser-handoffs/{id}/cancel", active(h.handleCancelBrowserHandoff))
	mux.Handle("GET /v1/browser-handoffs/{id}/qr", active(h.handleGetBrowserHandoffQR))
}

func (h *Handler) handleSendMessage(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	botID := r.PathValue("id")
	var req protocol.SendMessageRequest
	if err := httpx.DecodeJSONWithLimit(r, &req, 4<<20); err != nil {
		httpx.WriteError(w, err)
		return
	}
	ctx := WithClientTimezone(r.Context(), r.Header.Get(protocol.HeaderFairyTimezone))
	ctx = WithClientInstanceID(ctx, r.Header.Get(protocol.HeaderFairyClientInstanceID))
	resp, err := h.svc.SendMessage(ctx, claims.UserID, botID, req)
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

func (h *Handler) handleRetryMessage(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	botID := r.PathValue("id")
	msgID := r.PathValue("msg_id")
	ctx := WithClientTimezone(r.Context(), r.Header.Get(protocol.HeaderFairyTimezone))
	ctx = WithClientInstanceID(ctx, r.Header.Get(protocol.HeaderFairyClientInstanceID))
	resp, err := h.svc.RetryMessage(ctx, claims.UserID, botID, msgID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, resp)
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

	rs, foundLocal, err := h.svc.getLocalRunForUser(claims.UserID, runID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if foundLocal {
		h.streamLocalRun(w, r, rs, afterSeq)
		return
	}

	// Cross-instance SSE fallback via StateCache replay + RealtimeBus subscription.
	meta, err := h.svc.getRemoteRunMeta(r.Context(), claims.UserID, runID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	h.streamRemoteRun(w, r, meta, afterSeq)
}

func (h *Handler) streamLocalRun(w http.ResponseWriter, r *http.Request, rs *runState, afterSeq int64) {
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
	if flusher != nil {
		flusher.Flush()
	}

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.shutdownDone():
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

func (h *Handler) streamRemoteRun(w http.ResponseWriter, r *http.Request, meta *realtime.RunMeta, afterSeq int64) {
	var sub realtime.Subscription
	if !meta.Finished && h.svc.bus != nil {
		s, err := h.svc.bus.Subscribe(r.Context(), realtime.RunStreamChannel(meta.RunID))
		if err != nil {
			httpx.WriteError(w, err)
			return
		}
		sub = s
		defer sub.Close()
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	lastSentSeq := afterSeq

	writeRaw := func(seq int64, evtName string, raw []byte) error {
		if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", seq, evtName, raw); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	// Replay cached events first.
	if h.svc.cache != nil {
		if cached, err := h.svc.cache.ListRunEvents(r.Context(), meta.RunID, afterSeq); err == nil {
			for _, ev := range cached {
				if ev.ID <= lastSentSeq {
					continue
				}
				raw, err := json.Marshal(ev.Data)
				if err != nil {
					continue
				}
				if err := writeRaw(ev.ID, ev.Event, raw); err != nil {
					return
				}
				lastSentSeq = ev.ID
				if isTerminalSSEEvent(protocol.SSEEventType(ev.Event)) {
					return
				}
			}
		}
		if latest, ok, _ := h.svc.cache.GetRunMeta(r.Context(), meta.RunID); ok && latest != nil && latest.Finished {
			return
		}
	}
	if meta.Finished || sub == nil {
		return
	}

	ticker := time.NewTicker(15 * time.Second)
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
			var env protocol.SSEEnvelope
			if err := json.Unmarshal(raw, &env); err != nil {
				continue
			}
			seq, _ := strconv.ParseInt(env.ID, 10, 64)
			if seq > 0 && seq <= lastSentSeq {
				continue
			}
			if err := writeRaw(seq, string(env.Event), raw); err != nil {
				return
			}
			if seq > lastSentSeq {
				lastSentSeq = seq
			}
			if isTerminalSSEEvent(env.Event) {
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

func (h *Handler) handleApproveToolApproval(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	var req protocol.ApproveToolApprovalRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, err)
			return
		}
	}
	scope := strings.TrimSpace(req.RememberForTurnScope)
	if scope == "" && req.RememberForTurn {
		scope = protocol.RememberForTurnScopeSameTool
	}
	if scope != "" &&
		scope != protocol.RememberForTurnScopeNone &&
		scope != protocol.RememberForTurnScopeSameTool {
		httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid remember_for_turn_scope"))
		return
	}
	ctx := WithClientInstanceID(r.Context(), r.Header.Get(protocol.HeaderFairyClientInstanceID))
	resp, err := h.svc.ApproveToolApprovalWithOptions(ctx, claims.UserID, claims.SessionID, r.PathValue("id"), ApproveOptions{
		RememberForTurnScope: scope,
		DecidedVia:           "button",
	})
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleCancelToolApproval(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	resp, err := h.svc.CancelToolApproval(r.Context(), claims.UserID, claims.SessionID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleStopToolApproval(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	resp, err := h.svc.StopToolApproval(r.Context(), claims.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleAnswerToolQuestion(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	var req protocol.AnswerToolQuestionRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	ctx := WithClientInstanceID(r.Context(), r.Header.Get(protocol.HeaderFairyClientInstanceID))
	resp, err := h.svc.AnswerToolQuestion(ctx, claims.UserID, r.PathValue("id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleCancelToolQuestion(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	resp, err := h.svc.CancelToolQuestion(r.Context(), claims.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleResumeBrowserHandoff(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	var req protocol.BrowserHandoffResumeRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, err)
			return
		}
	}
	ctx := WithClientInstanceID(r.Context(), r.Header.Get(protocol.HeaderFairyClientInstanceID))
	resp, err := h.svc.ResumeBrowserHandoff(ctx, claims.UserID, r.PathValue("id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleCancelBrowserHandoff(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	resp, err := h.svc.CancelBrowserHandoff(r.Context(), claims.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleGetBrowserHandoffQR(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	imgBytes, mediaType, err := h.svc.GetBrowserHandoffQR(r.Context(), claims.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Cache-Control", "no-store, no-cache, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(imgBytes)
}

func (h *Handler) handleListBotApprovals(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	var statusFilter *protocol.ToolApprovalStatus
	if raw := strings.TrimSpace(r.URL.Query().Get("status")); raw != "" {
		st := protocol.ToolApprovalStatus(raw)
		statusFilter = &st
	}
	resp, err := h.svc.ListBotApprovals(r.Context(), claims.UserID, r.PathValue("id"), statusFilter)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func isTerminalSSEEvent(ev protocol.SSEEventType) bool {
	return ev == protocol.SSEEventDone ||
		ev == protocol.SSEEventStopped ||
		ev == protocol.SSEEventError ||
		ev == protocol.SSEEventApprovalRequired ||
		ev == protocol.SSEEventQuestionRequired ||
		ev == protocol.SSEEventBrowserHandoffRequired
}
