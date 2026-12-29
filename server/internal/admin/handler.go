package admin

import (
	"net/http"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/usage"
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
	adminOnly := func(fn http.HandlerFunc) http.Handler {
		return h.authSvc.Authenticate(false, auth.RequireAdmin(fn))
	}

	mux.Handle("GET /v1/admin/users", adminOnly(h.handleListUsers))
	mux.Handle("POST /v1/admin/users/{id}/approve", adminOnly(h.handleApproveUser))
	mux.Handle("POST /v1/admin/users/{id}/reject", adminOnly(h.handleRejectUser))
	mux.Handle("POST /v1/admin/users/{id}/disable", adminOnly(h.handleDisableUser))
	mux.Handle("POST /v1/admin/users/{id}/restore", adminOnly(h.handleRestoreUser))
	mux.Handle("POST /v1/admin/users/{id}/reset-code", adminOnly(h.handleGenerateResetCode))

	mux.Handle("GET /v1/admin/models", adminOnly(h.handleListModels))
	mux.Handle("POST /v1/admin/models", adminOnly(h.handleCreateModel))
	mux.Handle("POST /v1/admin/models/discover", adminOnly(h.handleDiscoverModels))
	mux.Handle("POST /v1/admin/models/lookup", adminOnly(h.handleLookupModelMetadata))
	mux.Handle("POST /v1/admin/models/{id}/activate", adminOnly(h.handleActivateModel))
	mux.Handle("PATCH /v1/admin/models/{id}", adminOnly(h.handleUpdateModel))
	mux.Handle("DELETE /v1/admin/models/{id}", adminOnly(h.handleDeleteModel))

	mux.Handle("GET /v1/admin/settings", adminOnly(h.handleGetSettings))
	mux.Handle("PUT /v1/admin/settings", adminOnly(h.handleUpdateSettings))
	mux.Handle("PATCH /v1/admin/settings", adminOnly(h.handleUpdateSettings))
	mux.Handle("GET /v1/admin/system-settings", adminOnly(h.handleGetSettings))
	mux.Handle("PUT /v1/admin/system-settings", adminOnly(h.handleUpdateSettings))
	mux.Handle("PATCH /v1/admin/system-settings", adminOnly(h.handleUpdateSettings))
	mux.Handle("GET /v1/admin/embedding-config", adminOnly(h.handleGetEmbeddingConfig))
	mux.Handle("PUT /v1/admin/embedding-config", adminOnly(h.handleUpdateEmbeddingConfig))
	mux.Handle("POST /v1/admin/embedding-config/test", adminOnly(h.handleTestEmbeddingConfig))
	mux.Handle("GET /v1/admin/decision-config", adminOnly(h.handleGetDecisionConfig))
	mux.Handle("PUT /v1/admin/decision-config", adminOnly(h.handleUpdateDecisionConfig))
	mux.Handle("POST /v1/admin/decision-config/test", adminOnly(h.handleTestDecisionConfig))
	mux.Handle("GET /v1/admin/settings/web-search", adminOnly(h.handleGetWebSearchConfig))
	mux.Handle("PUT /v1/admin/settings/web-search", adminOnly(h.handleUpdateWebSearchConfig))
	mux.Handle("POST /v1/admin/settings/web-search/test", adminOnly(h.handleTestWebSearch))
	mux.Handle("GET /v1/admin/attachment-storage", adminOnly(h.handleGetAttachmentStorage))
	mux.Handle("PUT /v1/admin/attachment-storage", adminOnly(h.handleUpdateAttachmentStorage))
	mux.Handle("POST /v1/admin/attachment-storage/test", adminOnly(h.handleTestAttachmentStorage))

	mux.Handle("GET /v1/admin/system-prompt", adminOnly(h.HandleGetSystemPrompt))
	mux.Handle("PUT /v1/admin/system-prompt", adminOnly(h.HandleUpdateSystemPrompt))
	mux.Handle("POST /v1/admin/system-prompt/reset", adminOnly(h.HandleResetSystemPrompt))
	mux.Handle("POST /v1/admin/system-prompt/preview", adminOnly(h.HandlePreviewSystemPrompt))

	mux.Handle("GET /v1/admin/usage", adminOnly(h.handleGetUsage))
}

func (h *Handler) handleListUsers(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	resp, err := h.svc.ListUsers(r.Context(), status)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleApproveUser(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.ApproveUser(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleRejectUser(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.RejectUser(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleDisableUser(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.DisableUser(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleRestoreUser(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.RestoreUser(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleGenerateResetCode(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.GenerateResetCode(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, resp)
}

func (h *Handler) handleListModels(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.ListModels(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleCreateModel(w http.ResponseWriter, r *http.Request) {
	var req protocol.CreateModelRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.CreateModel(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, resp)
}

func (h *Handler) handleUpdateModel(w http.ResponseWriter, r *http.Request) {
	var req protocol.UpdateModelRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UpdateModel(r.Context(), r.PathValue("id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleDeleteModel(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteModel(r.Context(), r.PathValue("id")); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) handleActivateModel(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.ActivateModel(r.Context(), r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleDiscoverModels(w http.ResponseWriter, r *http.Request) {
	var req protocol.DiscoverModelsRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.DiscoverModels(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleLookupModelMetadata(w http.ResponseWriter, r *http.Request) {
	var req protocol.LookupModelMetadataRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.LookupModelMetadata(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.GetSystemSettingsV25(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req UpdateSystemSettingsRequestV25
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UpdateSystemSettingsV25(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleGetEmbeddingConfig(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.GetEmbeddingConfig(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUpdateEmbeddingConfig(w http.ResponseWriter, r *http.Request) {
	var req protocol.UpdateEmbeddingConfigRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UpdateEmbeddingConfig(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleGetWebSearchConfig(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.GetWebSearchConfig(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUpdateWebSearchConfig(w http.ResponseWriter, r *http.Request) {
	var req protocol.UpdateWebSearchConfigRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UpdateWebSearchConfig(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleTestWebSearch(w http.ResponseWriter, r *http.Request) {
	var req protocol.TestWebSearchRequest
	if err := httpx.DecodeOptionalJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.TestWebSearch(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleGetAttachmentStorage(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.GetAttachmentStorageConfig(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUpdateAttachmentStorage(w http.ResponseWriter, r *http.Request) {
	var req protocol.UpdateAttachmentStorageRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UpdateAttachmentStorageConfig(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleTestAttachmentStorage(w http.ResponseWriter, r *http.Request) {
	var req protocol.TestAttachmentStorageRequest
	if err := httpx.DecodeOptionalJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.TestAttachmentStorageConfig(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) HandleGetSystemPrompt(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.GetSystemPrompt(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) HandleUpdateSystemPrompt(w http.ResponseWriter, r *http.Request) {
	var req protocol.UpdateAdminSystemPromptRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.UpdateSystemPrompt(r.Context(), p.UserID, "", req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) HandleResetSystemPrompt(w http.ResponseWriter, r *http.Request) {
	var req protocol.ResetAdminSystemPromptRequest
	if err := httpx.DecodeOptionalJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.ResetSystemPrompt(r.Context(), p.UserID, "", req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) HandlePreviewSystemPrompt(w http.ResponseWriter, r *http.Request) {
	var req protocol.PreviewAdminSystemPromptRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.PreviewSystemPrompt(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleGetDecisionConfig(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.GetDecisionConfig(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUpdateDecisionConfig(w http.ResponseWriter, r *http.Request) {
	var req protocol.UpdateDecisionConfigRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UpdateDecisionConfig(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleTestDecisionConfig(w http.ResponseWriter, r *http.Request) {
	var req protocol.TestDecisionConfigRequest
	if err := httpx.DecodeOptionalJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.TestDecisionConfig(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleTestEmbeddingConfig(w http.ResponseWriter, r *http.Request) {
	var req protocol.TestEmbeddingConfigRequest
	if err := httpx.DecodeOptionalJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.TestEmbeddingConfig(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleGetUsage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var aq usage.AdminQuery

	if v := strings.TrimSpace(q.Get("from")); v != "" {
		t, err := parseQueryTime(v, false)
		if err != nil {
			httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid from timestamp"))
			return
		}
		aq.From = &t
	}
	if v := strings.TrimSpace(q.Get("to")); v != "" {
		t, err := parseQueryTime(v, true)
		if err != nil {
			httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid to timestamp"))
			return
		}
		aq.To = &t
	}
	if v := strings.TrimSpace(q.Get("user_id")); v != "" {
		aq.UserID = &v
	}
	if v := strings.TrimSpace(q.Get("model_id")); v != "" {
		aq.ModelID = &v
	}
	aq.CallType = strings.TrimSpace(q.Get("call_type"))

	resp, err := h.svc.GetGlobalUsage(r.Context(), aq)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func parseQueryTime(raw string, endOfDay bool) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	d, err := time.Parse("2006-01-02", raw)
	if err != nil {
		return time.Time{}, err
	}
	if endOfDay {
		return d.UTC().Add(24 * time.Hour), nil
	}
	return d.UTC(), nil
}
