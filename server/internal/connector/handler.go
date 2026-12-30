package connector

import (
	"bytes"
	"html/template"
	"net/http"
	"net/url"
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
	adminOnly := func(fn http.HandlerFunc) http.Handler {
		return httpx.LocaleMiddleware(h.authSvc.Authenticate(false, auth.RequireAdmin(fn)))
	}
	activeUser := func(fn http.HandlerFunc) http.Handler {
		return httpx.LocaleMiddleware(h.authSvc.Authenticate(false, fn))
	}

	// Admin Dynamic OAuth Connector Apps (canonical V2.6 + /v1/admin/connections/oauth-apps aliases)
	mux.Handle("GET /v1/admin/oauth-apps", adminOnly(h.handleAdminListOAuthApps))
	mux.Handle("POST /v1/admin/oauth-apps", adminOnly(h.handleAdminCreateOAuthApp))
	mux.Handle("PUT /v1/admin/oauth-apps/{id}", adminOnly(h.handleAdminUpdateOAuthApp))
	mux.Handle("PATCH /v1/admin/oauth-apps/{id}", adminOnly(h.handleAdminUpdateOAuthApp))
	mux.Handle("DELETE /v1/admin/oauth-apps/{id}", adminOnly(h.handleAdminDeleteOAuthApp))
	mux.Handle("PUT /v1/admin/oauth-apps/{id}/icon", adminOnly(h.handleAdminUploadOAuthAppIcon))
	mux.Handle("DELETE /v1/admin/oauth-apps/{id}/icon", adminOnly(h.handleAdminDeleteOAuthAppIcon))
	mux.Handle("POST /v1/admin/oauth-apps/test", adminOnly(h.handleAdminTestOAuthAppConfig))
	mux.Handle("POST /v1/admin/oauth-apps/{id}/test", adminOnly(h.handleAdminTestOAuthApp))

	mux.Handle("GET /v1/admin/connections/oauth-apps", adminOnly(h.handleAdminListOAuthApps))
	mux.Handle("POST /v1/admin/connections/oauth-apps", adminOnly(h.handleAdminCreateOAuthApp))
	mux.Handle("PUT /v1/admin/connections/oauth-apps/{id}", adminOnly(h.handleAdminUpdateOAuthApp))
	mux.Handle("PATCH /v1/admin/connections/oauth-apps/{id}", adminOnly(h.handleAdminUpdateOAuthApp))
	mux.Handle("DELETE /v1/admin/connections/oauth-apps/{id}", adminOnly(h.handleAdminDeleteOAuthApp))
	mux.Handle("PUT /v1/admin/connections/oauth-apps/{id}/icon", adminOnly(h.handleAdminUploadOAuthAppIcon))
	mux.Handle("DELETE /v1/admin/connections/oauth-apps/{id}/icon", adminOnly(h.handleAdminDeleteOAuthAppIcon))
	mux.Handle("POST /v1/admin/connections/oauth-apps/test", adminOnly(h.handleAdminTestOAuthAppConfig))
	mux.Handle("POST /v1/admin/connections/oauth-apps/{id}/test", adminOnly(h.handleAdminTestOAuthApp))

	// Admin Shared Remote MCP Servers
	mux.Handle("GET /v1/admin/connections/mcp-servers", adminOnly(h.handleAdminListMCPServers))
	mux.Handle("POST /v1/admin/connections/mcp-servers", adminOnly(h.handleAdminCreateMCPServer))
	mux.Handle("PATCH /v1/admin/connections/mcp-servers/{id}", adminOnly(h.handleAdminUpdateMCPServer))
	mux.Handle("DELETE /v1/admin/connections/mcp-servers/{id}", adminOnly(h.handleAdminDeleteMCPServer))
	mux.Handle("POST /v1/admin/connections/mcp-servers/{id}/test", adminOnly(h.handleAdminTestMCPServer))
	mux.Handle("POST /v1/admin/mcp-servers/test", adminOnly(h.handleAdminTestMCPServerConfig))
	mux.Handle("POST /v1/admin/connections/mcp-servers/test", adminOnly(h.handleAdminTestMCPServerConfig))

	// Admin Personal MCP Policy
	mux.Handle("GET /v1/admin/connections/policy", adminOnly(h.handleAdminGetPolicy))
	mux.Handle("PUT /v1/admin/connections/policy", adminOnly(h.handleAdminUpdatePolicy))

	// User Connections Overview & Dynamic OAuth 2.1 Flow
	mux.Handle("GET /v1/connectors", activeUser(h.handleUserConnectionsOverview))
	mux.Handle("GET /v1/connections", activeUser(h.handleUserConnectionsOverview))
	mux.Handle("GET /v1/connectors/oauth-apps/{id}/icon", activeUser(h.handleGetOAuthAppIcon))
	mux.Handle("GET /v1/connections/oauth-apps/{id}/icon", activeUser(h.handleGetOAuthAppIcon))
	mux.Handle("POST /v1/connectors/oauth/{app_id}/start", activeUser(h.handleUserStartOAuth))
	mux.Handle("POST /v1/connectors/oauth/{app_id}/sync", activeUser(h.handleUserSyncOAuthTools))
	mux.Handle("DELETE /v1/connectors/oauth/{app_id}", activeUser(h.handleUserDisconnectOAuth))
	mux.Handle("POST /v1/connections/oauth/{app_id}/start", activeUser(h.handleUserStartOAuth))
	mux.Handle("POST /v1/connections/oauth/{app_id}/sync", activeUser(h.handleUserSyncOAuthTools))
	mux.Handle("DELETE /v1/connections/oauth/{app_id}", activeUser(h.handleUserDisconnectOAuth))

	// Public Unified Fixed OAuth 2.1 Callback (authenticated strictly via single-use SHA-256 hashed state)
	mux.HandleFunc("GET /v1/oauth/callback", h.handleOAuthCallback)

	// User Shared MCP Preference & Personal MCP CRUD
	mux.Handle("PATCH /v1/connections/shared-mcp/{id}", activeUser(h.handleUserSetSharedMCPPref))
	mux.Handle("POST /v1/connections/mcp-servers", activeUser(h.handleUserCreateMCPServer))
	mux.Handle("PATCH /v1/connections/mcp-servers/{id}", activeUser(h.handleUserUpdateMCPServer))
	mux.Handle("DELETE /v1/connections/mcp-servers/{id}", activeUser(h.handleUserDeleteMCPServer))
	mux.Handle("POST /v1/connections/mcp-servers/{id}/test", activeUser(h.handleUserTestMCPServer))
	mux.Handle("POST /v1/me/mcp-servers/test", activeUser(h.handleUserTestMCPServerConfig))
	mux.Handle("POST /v1/connections/mcp-servers/test", activeUser(h.handleUserTestMCPServerConfig))

	// Per-Bot External Connector Overrides (rolling-upgrade compatibility) & Bot-Exclusive MCP Servers (V2.16)
	mux.Handle("GET /v1/bots/{id}/connectors", activeUser(h.handleListBotConnectors))
	mux.Handle("PUT /v1/bots/{id}/connectors/{source_key}", activeUser(h.handleUpdateBotConnector))
	mux.Handle("GET /v1/bots/{id}/mcp-servers", activeUser(h.handleBotListMCPServers))
	mux.Handle("POST /v1/bots/{id}/mcp-servers", activeUser(h.handleBotCreateMCPServer))
	mux.Handle("PATCH /v1/bots/{id}/mcp-servers/{server_id}", activeUser(h.handleBotUpdateMCPServer))
	mux.Handle("DELETE /v1/bots/{id}/mcp-servers/{server_id}", activeUser(h.handleBotDeleteMCPServer))
	mux.Handle("POST /v1/bots/{id}/mcp-servers/{server_id}/test", activeUser(h.handleBotTestMCPServer))
	mux.Handle("POST /v1/bots/{id}/mcp-servers/test", activeUser(h.handleBotTestMCPServerConfig))
}

func (h *Handler) handleAdminListOAuthApps(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.ListAdminOAuthApps(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleAdminCreateOAuthApp(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.UpsertAdminOAuthConnectorAppRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.CreateAdminOAuthApp(r.Context(), p.UserID, req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, resp)
}

func (h *Handler) handleAdminUpdateOAuthApp(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.UpsertAdminOAuthConnectorAppRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UpdateAdminOAuthApp(r.Context(), p.UserID, strings.TrimSpace(r.PathValue("id")), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleAdminDeleteOAuthApp(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteAdminOAuthApp(r.Context(), strings.TrimSpace(r.PathValue("id"))); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) handleAdminUploadOAuthAppIcon(w http.ResponseWriter, r *http.Request) {
	data, err := auth.ReadImageUploadBody(w, r, []string{"file", "icon"}, "应用图标")
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UploadAdminOAuthAppIcon(r.Context(), strings.TrimSpace(r.PathValue("id")), data)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleAdminDeleteOAuthAppIcon(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.DeleteAdminOAuthAppIcon(r.Context(), strings.TrimSpace(r.PathValue("id")))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleGetOAuthAppIcon(w http.ResponseWriter, r *http.Request) {
	icon, err := h.svc.GetOAuthAppIcon(r.Context(), strings.TrimSpace(r.PathValue("id")))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	w.Header().Set("Content-Type", icon.ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, max-age=60")
	if icon.ETag != "" {
		w.Header().Set("ETag", icon.ETag)
		if auth.MatchETag(r.Header.Get("If-None-Match"), icon.ETag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(icon.Data)
}

func (h *Handler) handleAdminTestOAuthAppConfig(w http.ResponseWriter, r *http.Request) {
	var req protocol.UpsertAdminOAuthConnectorAppRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.TestAdminOAuthAppConfig(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleAdminTestOAuthApp(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.TestAdminOAuthApp(r.Context(), strings.TrimSpace(r.PathValue("id")))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleAdminListMCPServers(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.ListAdminMCPServers(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleAdminCreateMCPServer(w http.ResponseWriter, r *http.Request) {
	var req protocol.CreateMCPServerRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.CreateAdminMCPServer(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, resp)
}

func (h *Handler) handleAdminUpdateMCPServer(w http.ResponseWriter, r *http.Request) {
	var req protocol.UpdateMCPServerRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UpdateAdminMCPServer(r.Context(), r.PathValue("id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleAdminDeleteMCPServer(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteAdminMCPServer(r.Context(), r.PathValue("id")); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) handleAdminTestMCPServer(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.TestAdminMCPServer(r.Context(), r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleAdminTestMCPServerConfig(w http.ResponseWriter, r *http.Request) {
	var req protocol.TestMCPServerRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.TestAdminMCPServerConfig(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleAdminGetPolicy(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.GetPersonalMCPPolicy(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleAdminUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	var req protocol.PersonalMCPPolicyDTO
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UpdatePersonalMCPPolicy(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUserConnectionsOverview(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.GetUserConnectionsOverview(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUserStartOAuth(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	appID := strings.TrimSpace(r.PathValue("app_id"))
	var req protocol.StartOAuthRequest
	if err := httpx.DecodeOptionalJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.StartOAuthWithOptions(r.Context(), p.UserID, appID, req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUserSyncOAuthTools(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	appID := strings.TrimSpace(r.PathValue("app_id"))
	resp, err := h.svc.SyncUserOAuthTools(r.Context(), p.UserID, appID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUserDisconnectOAuth(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	appID := strings.TrimSpace(r.PathValue("app_id"))
	if err := h.svc.DisconnectOAuth(r.Context(), p.UserID, appID); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"disconnected": true})
}

func safeOAuthErrorCode(code string) string {
	switch strings.TrimSpace(code) {
	case "oauth_denied", "state_invalid", "account_inactive", "app_disabled", "token_exchange_failed", "internal_error":
		return strings.TrimSpace(code)
	default:
		return "internal_error"
	}
}

func (h *Handler) handleOAuthCallback(w http.ResponseWriter, r *http.Request) {
	ctx := httpx.RequestContextWithLocale(r)
	q := r.URL.Query()
	res := h.svc.HandleOAuthCallback(
		ctx,
		q.Get("code"),
		q.Get("state"),
		q.Get("error"),
		q.Get("error_description"),
		q.Get("iss"),
	)

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if res.MobileRedirectURI != "" {
		if validatedURI, err := validateMobileReturnURI(res.MobileRedirectURI, h.svc.MobileUniversalLinkCallback()); err == nil && validatedURI != "" {
			params := url.Values{}
			if res.Success {
				params.Set("status", "success")
			} else {
				params.Set("status", "error")
				params.Set("error_code", safeOAuthErrorCode(res.ErrorCode))
			}
			if strings.TrimSpace(res.AppID) != "" {
				params.Set("app_id", strings.TrimSpace(res.AppID))
			}
			http.Redirect(w, r, validatedURI+"?"+params.Encode(), http.StatusFound)
			return
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.Header().Set("X-Frame-Options", "DENY")

	status := http.StatusOK
	if !res.Success {
		status = http.StatusBadRequest
	}
	w.WriteHeader(status)
	_, _ = w.Write(renderOAuthCallbackHTML(res, httpx.IsEnglish(ctx)))
}

func (h *Handler) handleUserSetSharedMCPPref(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.UpdateSharedMCPPreferenceRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.SetUserSharedMCPPreference(r.Context(), p.UserID, r.PathValue("id"), req.IsEnabled)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUserCreateMCPServer(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.CreateMCPServerRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.CreateUserMCPServer(r.Context(), p.UserID, req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, resp)
}

func (h *Handler) handleUserUpdateMCPServer(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.UpdateMCPServerRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UpdateUserMCPServer(r.Context(), p.UserID, r.PathValue("id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUserDeleteMCPServer(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	if err := h.svc.DeleteUserMCPServer(r.Context(), p.UserID, r.PathValue("id")); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) handleUserTestMCPServer(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.TestUserMCPServer(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUserTestMCPServerConfig(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.TestMCPServerRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.TestUserMCPServerConfig(r.Context(), p.UserID, req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleListBotConnectors(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.ListBotConnectors(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleUpdateBotConnector(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.UpdateBotConnectorRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.SetBotConnectorEnabled(r.Context(), p.UserID, r.PathValue("id"), r.PathValue("source_key"), req.IsEnabled)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleBotListMCPServers(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.ListBotMCPServers(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleBotCreateMCPServer(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.CreateMCPServerRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.CreateBotMCPServer(r.Context(), p.UserID, r.PathValue("id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, resp)
}

func (h *Handler) handleBotUpdateMCPServer(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.UpdateMCPServerRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.UpdateBotMCPServer(r.Context(), p.UserID, r.PathValue("id"), r.PathValue("server_id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleBotDeleteMCPServer(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	if err := h.svc.DeleteBotMCPServer(r.Context(), p.UserID, r.PathValue("id"), r.PathValue("server_id")); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) handleBotTestMCPServer(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.TestBotMCPServer(r.Context(), p.UserID, r.PathValue("id"), r.PathValue("server_id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleBotTestMCPServerConfig(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.TestMCPServerRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	resp, err := h.svc.TestBotMCPServerConfig(r.Context(), p.UserID, r.PathValue("id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

var oauthCallbackTemplate = template.Must(template.New("oauth_callback").Parse(`<!DOCTYPE html>
<html lang="{{if .IsEnglish}}en{{else}}zh-CN{{end}}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{if .IsEnglish}}{{if .Success}}Connected - Fairy{{else}}Connection Incomplete - Fairy{{end}}{{else}}{{if .Success}}连接成功 - Fairy{{else}}连接未完成 - Fairy{{end}}{{end}}</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background: #f5f5f7; color: #1d1d1f; display: flex; align-items: center; justify-content: center; min-height: 100vh; margin: 0; }
  .card { background: #ffffff; border-radius: 16px; padding: 32px; max-width: 420px; width: 90%; box-shadow: 0 8px 28px rgba(0,0,0,0.08); text-align: center; }
  .badge { display: inline-block; padding: 4px 12px; border-radius: 999px; font-size: 13px; font-weight: 600; margin-bottom: 14px; }
  .ok { background: #e8f7ee; color: #1a7f37; }
  .err { background: #fdecea; color: #b42318; }
  h1 { font-size: 20px; margin: 0 0 10px; }
  p { font-size: 14px; color: #515154; line-height: 1.6; margin: 0 0 8px; }
  .acct { font-weight: 600; color: #1d1d1f; }
</style>
</head>
<body>
  <div class="card">
    {{if .Success}}
      <div class="badge ok">{{if .IsEnglish}}Authorized{{else}}授权成功{{end}}</div>
      <h1>{{if .IsEnglish}}Connected to Fairy{{else}}已连接到 Fairy{{end}}</h1>
      {{if .AppName}}<p>{{if .IsEnglish}}Connected app: {{else}}已连接应用：{{end}}{{.AppName}}</p>{{end}}
      {{if .AccountLabel}}<p class="acct">{{.AccountLabel}}</p>{{end}}
      <p>{{.Message}}</p>
    {{else}}
      <div class="badge err">{{if .IsEnglish}}Connection Incomplete{{else}}连接未完成{{end}}</div>
      <h1>{{if .IsEnglish}}Authorization Failed{{else}}未能完成授权{{end}}</h1>
      <p>{{.Message}}</p>
    {{end}}
  </div>
</body>
</html>`))

func renderOAuthCallbackHTML(res OAuthCallbackResult, isEn bool) []byte {
	data := struct {
		IsEnglish    bool
		Success      bool
		AppName      string
		AccountLabel string
		Message      string
	}{
		IsEnglish:    isEn,
		Success:      res.Success,
		AppName:      res.AppName,
		AccountLabel: res.AccountLabel,
		Message:      res.Message,
	}
	var buf bytes.Buffer
	_ = oauthCallbackTemplate.Execute(&buf, data)
	return buf.Bytes()
}
