package scheduler

import (
	"net/http"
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
	mux.Handle("GET /v1/schedules", active(h.handleListSchedules))
	mux.Handle("POST /v1/schedules", active(h.handleCreateSchedule))
	mux.Handle("PATCH /v1/schedules/{id}", active(h.handleUpdateSchedule))
	mux.Handle("DELETE /v1/schedules/{id}", active(h.handleDeleteSchedule))
}

func (h *Handler) handleListSchedules(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	q := r.URL.Query()
	var botIDPtr *string
	if bid := strings.TrimSpace(q.Get("bot_id")); bid != "" {
		botIDPtr = &bid
	}
	includeCompleted := true
	if raw := strings.TrimSpace(q.Get("include_completed")); raw != "" {
		includeCompleted = strings.EqualFold(raw, "true") || raw == "1"
	}

	resp, err := h.svc.ListSchedules(r.Context(), p.UserID, botIDPtr, includeCompleted)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleCreateSchedule(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	var req protocol.CreateScheduleRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	headerTZ := strings.TrimSpace(r.Header.Get(protocol.HeaderFairyTimezone))
	dto, err := h.svc.CreateSchedule(r.Context(), p.UserID, req, "ui", headerTZ)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, dto)
}

func (h *Handler) handleUpdateSchedule(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	var req protocol.UpdateScheduleRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, err := h.svc.UpdateSchedule(r.Context(), p.UserID, r.PathValue("id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, dto)
}

func (h *Handler) handleDeleteSchedule(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	if err := h.svc.DeleteSchedule(r.Context(), p.UserID, r.PathValue("id")); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"deleted": true})
}
