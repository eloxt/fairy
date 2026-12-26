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

	mux.Handle("GET /v1/bots/{id}/scheduled-send", active(h.handleGetScheduledSend))
	mux.Handle("PUT /v1/bots/{id}/scheduled-send", active(h.handleUpsertScheduledSend))
	mux.Handle("DELETE /v1/bots/{id}/scheduled-send", active(h.handleCancelScheduledSend))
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

	resp, err := h.svc.ListSchedulesV25(r.Context(), p.UserID, botIDPtr, includeCompleted)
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
	var req CreateScheduleRequestV25
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	headerTZ := strings.TrimSpace(r.Header.Get(protocol.HeaderFairyTimezone))
	dto, err := h.svc.CreateScheduleV25(r.Context(), p.UserID, req, "ui", headerTZ)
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
	var req UpdateScheduleRequestV25
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, err := h.svc.UpdateScheduleV25(r.Context(), p.UserID, r.PathValue("id"), req)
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

func (h *Handler) handleGetScheduledSend(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	dto, err := h.svc.GetScheduledSend(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, GetScheduledSendResponse{ScheduledSend: dto})
}

func (h *Handler) handleUpsertScheduledSend(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	var req UpsertScheduledSendRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, err := h.svc.UpsertScheduledSend(r.Context(), p.UserID, r.PathValue("id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, dto)
}

func (h *Handler) handleCancelScheduledSend(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "missing auth context"))
		return
	}
	canceled, err := h.svc.CancelScheduledSend(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"canceled": canceled})
}
