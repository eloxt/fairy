package email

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
	activeUser := func(fn http.HandlerFunc) http.Handler {
		return httpx.LocaleMiddleware(h.authSvc.Authenticate(false, fn))
	}

	mux.Handle("GET /v1/connections/email-presets", activeUser(h.handleListPresets))
	mux.Handle("GET /v1/connections/email-accounts", activeUser(h.handleListAccounts))
	mux.Handle("POST /v1/connections/email-accounts", activeUser(h.handleCreateAccount))
	mux.Handle("PATCH /v1/connections/email-accounts/{id}", activeUser(h.handleUpdateAccount))
	mux.Handle("DELETE /v1/connections/email-accounts/{id}", activeUser(h.handleDeleteAccount))
	mux.Handle("POST /v1/connections/email-accounts/test", activeUser(h.handleTestAccountConfig))
	mux.Handle("POST /v1/connections/email-accounts/{id}/test", activeUser(h.handleTestAccountByID))
}

func (h *Handler) handleListPresets(w http.ResponseWriter, r *http.Request) {
	httpx.WriteOK(w, http.StatusOK, h.svc.ListPresets())
}

func (h *Handler) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.ListAccounts(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleCreateAccount(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.CreateEmailAccountRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.CreateAccount(r.Context(), p.UserID, req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, resp)
}

func (h *Handler) handleUpdateAccount(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.UpdateEmailAccountRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UpdateAccount(r.Context(), p.UserID, strings.TrimSpace(r.PathValue("id")), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	if err := h.svc.DeleteAccount(r.Context(), p.UserID, strings.TrimSpace(r.PathValue("id"))); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) handleTestAccountConfig(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.TestEmailAccountRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.TestAccountConfig(r.Context(), p.UserID, req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleTestAccountByID(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.TestAccountByID(r.Context(), p.UserID, strings.TrimSpace(r.PathValue("id")))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}
