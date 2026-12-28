package memory

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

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
	mux.Handle("GET /v1/memories", active(h.handleListMemories))
	mux.Handle("POST /v1/memories", active(h.handleCreateMemory))
	mux.Handle("PATCH /v1/memories/{id}", active(h.handleUpdateMemory))
	mux.Handle("DELETE /v1/memories/{id}", active(h.handleDeleteMemory))
	mux.Handle("GET /v1/memories/revisions", active(h.handleListRevisions))
	mux.Handle("POST /v1/memories/revisions/{id}/revert", active(h.handleRevertRevision))
	mux.Handle("GET /v1/memories/blocklist", active(h.handleListBlocklist))
	mux.Handle("DELETE /v1/memories/blocklist/{id}", active(h.handleDeleteBlocklistItem))
	mux.Handle("GET /v1/memories/sleep/runs", active(h.handleListSleepRuns))
	mux.Handle("POST /v1/memories/sleep/run", active(h.handleTriggerSleepRun))
}

func (h *Handler) handleListMemories(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	q := r.URL.Query()
	scope := protocol.MemoryScope(strings.TrimSpace(q.Get("scope")))
	var botID *string
	if v := strings.TrimSpace(q.Get("bot_id")); v != "" {
		botID = &v
	}
	var tier *protocol.MemoryTier
	if v := strings.TrimSpace(q.Get("tier")); v != "" {
		t := protocol.MemoryTier(v)
		tier = &t
	}
	resp, err := h.svc.ListMemoriesV25(r.Context(), p.UserID, scope, botID, tier)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleCreateMemory(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.CreateMemoryRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	out, err := h.svc.UpsertMemory(r.Context(), UpsertInput{
		UserID:    p.UserID,
		Scope:     req.Scope,
		BotID:     req.BotID,
		Content:   req.Content,
		Source:    protocol.MemorySourceManual,
		Actor:     protocol.MemoryActorUser,
		IsPinned:  req.IsPinned,
		ExpiresAt: req.ExpiresAt,
	})
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, protocol.CreateMemoryResponse{
		Memory:          out.Memory.ToDTO(),
		Revision:        out.Revision.ToDTO(),
		RedactedSecrets: out.RedactedSecrets,
		SoftLengthWarn:  out.SoftLengthWarn,
	})
}

func (h *Handler) handleUpdateMemory(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.UpdateMemoryRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, err := h.svc.UpdateMemory(r.Context(), p.UserID, r.PathValue("id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, dto)
}

func (h *Handler) handleDeleteMemory(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	rev, err := h.svc.DeleteMemory(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]any{
		"deleted":  true,
		"revision": rev,
	})
}

func (h *Handler) handleListRevisions(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	q := r.URL.Query()
	scope := protocol.MemoryScope(strings.TrimSpace(q.Get("scope")))
	var botID *string
	if v := strings.TrimSpace(q.Get("bot_id")); v != "" {
		botID = &v
	}
	limit := 50
	if v := strings.TrimSpace(q.Get("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	resp, err := h.svc.ListRevisionsV25(r.Context(), p.UserID, scope, botID, limit)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleRevertRevision(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.RevertRevision(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleListBlocklist(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	q := r.URL.Query()
	scope := protocol.MemoryScope(strings.TrimSpace(q.Get("scope")))
	var botID *string
	if v := strings.TrimSpace(q.Get("bot_id")); v != "" {
		botID = &v
	}
	resp, err := h.svc.ListBlocklist(r.Context(), p.UserID, scope, botID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleDeleteBlocklistItem(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	if err := h.svc.DeleteBlocklistItem(r.Context(), p.UserID, r.PathValue("id")); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) handleListSleepRuns(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	limit := 20
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	resp, err := h.svc.ListSleepRuns(r.Context(), p.UserID, limit)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleTriggerSleepRun(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	run, err := h.svc.TriggerSleepRun(r.Context(), p.UserID)
	if err != nil {
		var appErr *httpx.AppError
		if errors.As(err, &appErr) && appErr.HTTPStatus == http.StatusTooManyRequests {
			if details, ok := appErr.Details.(map[string]any); ok {
				if secs, ok := details["retry_after_seconds"].(int); ok && secs > 0 {
					w.Header().Set("Retry-After", strconv.Itoa(secs))
				}
			}
		}
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, run)
}
