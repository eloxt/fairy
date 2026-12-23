package bot

import (
	"net/http"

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
	mux.Handle("GET /v1/models", active(h.handleListModels))
	mux.Handle("GET /v1/bots", active(h.handleListBots))
	mux.Handle("POST /v1/bots", active(h.handleCreateBot))
	mux.Handle("GET /v1/bots/{id}", active(h.handleGetBot))
	mux.Handle("PATCH /v1/bots/{id}", active(h.handleUpdateBot))
	mux.Handle("DELETE /v1/bots/{id}", active(h.handleDeleteBot))
	mux.Handle("POST /v1/bots/{id}/read", active(h.handleMarkRead))
}

func (h *Handler) handleListModels(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.ListEnabledModels(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleListBots(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	q := r.URL.Query().Get("q")
	resp, err := h.svc.ListBots(r.Context(), p.UserID, q)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleCreateBot(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.CreateBotRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, err := h.svc.CreateBot(r.Context(), p.UserID, req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, dto)
}

func (h *Handler) handleGetBot(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	botID := r.PathValue("id")
	dto, err := h.svc.GetBot(r.Context(), p.UserID, botID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, dto)
}

func (h *Handler) handleUpdateBot(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	botID := r.PathValue("id")
	var req protocol.UpdateBotRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, err := h.svc.UpdateBot(r.Context(), p.UserID, botID, req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, dto)
}

func (h *Handler) handleDeleteBot(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	botID := r.PathValue("id")
	if err := h.svc.DeleteBot(r.Context(), p.UserID, botID); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) handleMarkRead(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	botID := r.PathValue("id")
	var req protocol.MarkBotReadRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, err := h.svc.MarkRead(r.Context(), p.UserID, botID, req.LastReadSeq)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, dto)
}
