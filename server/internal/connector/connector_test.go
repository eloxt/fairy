package connector

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func setupConnectorTestEnv(t *testing.T, endpoints Endpoints, allowPrivateShared bool) (*Service, *store.MemoryStore, *realtime.MemoryBus, *Handler) {
	t.Helper()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	svc := NewService(st, bus, cache, ServiceConfig{
		SecretKey:             "test-secret-key-v22",
		PublicBaseURL:         "https://fairy.example.com",
		AllowPrivateSharedMCP: allowPrivateShared,
		Endpoints:             endpoints,
	})
	authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{
		JWTSecret:       "test-secret-key-v22",
		AccessTokenTTL:  time.Hour,
		RefreshTokenTTL: 24 * time.Hour,
	})
	h := NewHandler(svc, authSvc)
	return svc, st, bus, h
}

func TestOAuthAppsSecretEncryptionAndNoPlaintextLeak(t *testing.T) {
	svc, st, _, _ := setupConnectorTestEnv(t, DefaultEndpoints(), false)
	ctx := context.Background()

	dto, err := svc.UpsertAdminOAuthApp(ctx, "admin-1", protocol.OAuthProviderGoogle, protocol.UpsertOAuthAppRequest{
		ClientID:     "google-client-id-123",
		ClientSecret: "GOCSPX-super-secret-value-9999",
		IsEnabled:    true,
	})
	if err != nil {
		t.Fatalf("UpsertAdminOAuthApp: %v", err)
	}
	if dto.CallbackURL != "https://fairy.example.com/v1/oauth/callback/google" {
		t.Fatalf("unexpected callback URL: %q", dto.CallbackURL)
	}
	if !dto.HasClientSecret || strings.Contains(dto.ClientSecretMasked, "super-secret") {
		t.Fatalf("secret leaked in DTO: %+v", dto)
	}

	rawRow, err := st.GetOAuthApp(ctx, protocol.OAuthProviderGoogle)
	if err != nil {
		t.Fatalf("GetOAuthApp: %v", err)
	}
	if !strings.HasPrefix(rawRow.ClientSecretEnc, "enc:v1:") {
		t.Fatalf("expected enc:v1: encrypted secret in store, got %q", rawRow.ClientSecretEnc)
	}
	if strings.Contains(rawRow.ClientSecretEnc, "GOCSPX-super-secret") {
		t.Fatal("plaintext secret found inside encrypted column")
	}

	// Updating enabled status without resending secret must preserve encrypted secret.
	dto2, err := svc.UpsertAdminOAuthApp(ctx, "admin-1", protocol.OAuthProviderGoogle, protocol.UpsertOAuthAppRequest{
		ClientID:  "google-client-id-123",
		IsEnabled: true,
	})
	if err != nil || !dto2.HasClientSecret {
		t.Fatalf("expected secret preserved on update: err=%v dto=%+v", err, dto2)
	}
}

func TestOAuthFlow_GoogleAllReplayProtectionXSSAndConcurrentRefresh(t *testing.T) {
	var refreshCalls atomic.Int32
	var tokenVersion atomic.Int32
	tokenVersion.Store(1)

	mockGoogle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			grant := r.FormValue("grant_type")
			w.Header().Set("Content-Type", "application/json")
			if grant == "authorization_code" {
				if r.FormValue("code_verifier") == "" {
					http.Error(w, "missing pkce verifier", http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "google-access-v1",
					"refresh_token": "google-refresh-v1",
					"expires_in":    60, // expires in 60s (within 5m early refresh window)
				})
				return
			}
			if grant == "refresh_token" {
				refreshCalls.Add(1)
				time.Sleep(30 * time.Millisecond) // exaggerate concurrency window to verify lock serialization
				v := tokenVersion.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "google-access-v" + string(rune('0'+v)),
					"refresh_token": "google-refresh-v2",
					"expires_in":    3600,
				})
				return
			}
			http.Error(w, "bad grant", http.StatusBadRequest)
		case "/userinfo":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"email": "alice@gmail.com"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockGoogle.Close()

	eps := DefaultEndpoints()
	eps.GoogleAuthURL = mockGoogle.URL + "/auth"
	eps.GoogleTokenURL = mockGoogle.URL + "/token"
	eps.GoogleUserInfoURL = mockGoogle.URL + "/userinfo"

	svc, st, _, h := setupConnectorTestEnv(t, eps, false)
	ctx := context.Background()

	_, err := st.CreateUser(ctx, store.User{
		ID:       "user-A",
		Email:    "alice@fairy.test",
		Nickname: "Alice",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	_, err = svc.UpsertAdminOAuthApp(ctx, "admin-1", protocol.OAuthProviderGoogle, protocol.UpsertOAuthAppRequest{
		ClientID:     "g-cid",
		ClientSecret: "g-csec",
		IsEnabled:    true,
	})
	if err != nil {
		t.Fatalf("UpsertAdminOAuthApp: %v", err)
	}

	// Start google_all OAuth for user-A.
	startResp, err := svc.StartOAuth(ctx, "user-A", protocol.ConnectorGoogleAll)
	if err != nil {
		t.Fatalf("StartOAuth: %v", err)
	}
	parsedAuth, err := url.Parse(startResp.AuthorizeURL)
	if err != nil {
		t.Fatalf("parse authorize_url: %v", err)
	}
	stateVal := parsedAuth.Query().Get("state")
	if stateVal == "" || parsedAuth.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("missing state or PKCE S256 in %s", startResp.AuthorizeURL)
	}

	// Execute callback via HTTP handler to also verify HTML CSP & headers.
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/oauth/callback/google?code=authcode-1&state="+url.QueryEscape(stateVal), nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("missing strict CSP header: %q", csp)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", cc)
	}
	if !strings.Contains(rec.Body.String(), "alice@gmail.com") {
		t.Fatalf("expected account label in success HTML: %s", rec.Body.String())
	}

	// Verify BOTH google_calendar and google_gmail rows exist independently for user-A, encrypted.
	connsA, _ := st.ListUserOAuthConnections(ctx, "user-A")
	if len(connsA) != 2 {
		t.Fatalf("expected 2 Google connections for google_all, got %d", len(connsA))
	}
	for _, c := range connsA {
		if !strings.HasPrefix(c.AccessTokenEnc, "enc:v1:") || !strings.HasPrefix(c.RefreshTokenEnc, "enc:v1:") {
			t.Fatalf("tokens not encrypted: %+v", c)
		}
	}
	// Cross-user isolation: user-B must have 0 connections.
	connsB, _ := st.ListUserOAuthConnections(ctx, "user-B")
	if len(connsB) != 0 {
		t.Fatalf("cross-user leak: user-B saw %d connections", len(connsB))
	}

	// Replay same state must fail (single-use state).
	recReplay := httptest.NewRecorder()
	reqReplay := httptest.NewRequest(http.MethodGet, "/v1/oauth/callback/google?code=authcode-1&state="+url.QueryEscape(stateVal), nil)
	mux.ServeHTTP(recReplay, reqReplay)
	if recReplay.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on state replay, got %d", recReplay.Code)
	}

	// XSS payload in callback query must never be reflected into HTML.
	recXSS := httptest.NewRecorder()
	reqXSS := httptest.NewRequest(http.MethodGet, `/v1/oauth/callback/google?error=%3Cscript%3Ealert(1)%3C/script%3E&error_description=%3Cimg%20src=x%20onerror=alert(1)%3E`, nil)
	mux.ServeHTTP(recXSS, reqXSS)
	if recXSS.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on oauth error, got %d", recXSS.Code)
	}
	if strings.Contains(recXSS.Body.String(), "<script>") || strings.Contains(recXSS.Body.String(), "onerror=") {
		t.Fatalf("XSS reflected in callback HTML: %s", recXSS.Body.String())
	}

	// Concurrent token refresh lock: 10 goroutines requesting token simultaneously trigger only 1 refresh HTTP call!
	var wg sync.WaitGroup
	tokens := make([]string, 10)
	errs := make([]error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tok, e := svc.getValidAccessToken(ctx, "user-A", protocol.ConnectorGoogleCalendar, false)
			tokens[idx] = tok
			errs[idx] = e
		}(i)
	}
	wg.Wait()
	for i := 0; i < 10; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d error: %v", i, errs[i])
		}
		if tokens[i] != "google-access-v2" {
			t.Fatalf("goroutine %d got token %q, want google-access-v2", i, tokens[i])
		}
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("expected strictly 1 upstream refresh call under concurrent load, got %d", got)
	}
}

func TestPersonalMCPSSRFBlockedEvenWhenSharedAllowsPrivate(t *testing.T) {
	// Even when admin enables FAIRY_ALLOW_PRIVATE_SHARED_MCP=true for shared MCP,
	// personal user MCP must ALWAYS block private, loopback, and cloud metadata endpoints.
	svc, _, _, _ := setupConnectorTestEnv(t, DefaultEndpoints(), true)
	ctx := context.Background()

	forbiddenURLs := []string{
		"http://127.0.0.1:8080/mcp",
		"https://127.0.0.1/mcp",
		"https://10.1.1.50/mcp",
		"https://192.168.1.10/mcp",
		"https://169.254.169.254/latest/meta-data/",
		"https://localhost/mcp",
	}
	for _, ep := range forbiddenURLs {
		_, err := svc.CreateUserMCPServer(ctx, "user-1", protocol.CreateMCPServerRequest{
			Name:        "Evil Personal MCP",
			EndpointURL: ep,
		})
		if err == nil {
			t.Fatalf("expected SSRF rejection for personal MCP endpoint %q, got nil", ep)
		}
	}
}

func TestBuiltinHumanizerAndWriteExecution(t *testing.T) {
	var seenOpID string
	mockAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenOpID = r.Header.Get("X-Idempotency-Key")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/users/me/messages/send"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "gmail-msg-1"})
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/calendars/primary/events/evt-9"):
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockAPI.Close()

	eps := DefaultEndpoints()
	eps.GoogleGmailBaseURL = mockAPI.URL
	eps.GoogleCalendarBaseURL = mockAPI.URL
	svc, st, _, _ := setupConnectorTestEnv(t, eps, false)
	ctx := context.Background()

	_, err := svc.UpsertAdminOAuthApp(ctx, "admin-1", protocol.OAuthProviderGoogle, protocol.UpsertOAuthAppRequest{
		ClientID:     "g-cid",
		ClientSecret: "g-csec",
		IsEnabled:    true,
	})
	if err != nil {
		t.Fatalf("UpsertAdminOAuthApp: %v", err)
	}

	encTok, _ := config.EncryptSecret("test-secret-key-v22", "valid-tok")
	exp := time.Now().UTC().Add(time.Hour)
	for _, ck := range []protocol.OAuthConnectorKey{protocol.ConnectorGoogleGmail, protocol.ConnectorGoogleCalendar} {
		_, _ = st.UpsertUserOAuthConnection(ctx, store.UserOAuthConnection{
			ID:             "conn-" + string(ck),
			UserID:         "u1",
			Provider:       protocol.OAuthProviderGoogle,
			ConnectorKey:   ck,
			AccountLabel:   "alice@gmail.com",
			AccessTokenEnc: encTok,
			TokenExpiresAt: &exp,
			Status:         protocol.OAuthStatusConnected,
		})
	}

	// Humanizer check for Gmail send.
	specSend, ok := BuiltinSpecByName("gmail_send_message")
	if !ok || !specSend.RequiresApproval || specSend.RiskLevel != protocol.ToolApprovalRiskWrite {
		t.Fatalf("unexpected gmail_send_message spec: %+v", specSend)
	}
	title, fields, risk := HumanizeBuiltinApproval(specSend, json.RawMessage(`{"to":"bob@example.com","subject":"周报","body":"本周进展顺利"}`))
	if title != "通过 Gmail 发送邮件" || risk != protocol.ToolApprovalRiskWrite || len(fields) != 3 {
		t.Fatalf("unexpected humanizer output: title=%q risk=%s fields=%+v", title, risk, fields)
	}

	// Humanizer check for Calendar delete (destructive risk level).
	specDel, ok := BuiltinSpecByName("google_calendar_delete_event")
	if !ok || specDel.RiskLevel != protocol.ToolApprovalRiskDestructive {
		t.Fatalf("expected destructive risk on delete event: %+v", specDel)
	}
	_, _, delRisk := HumanizeBuiltinApproval(specDel, json.RawMessage(`{"event_id":"evt-9","summary":"例会"}`))
	if delRisk != protocol.ToolApprovalRiskDestructive {
		t.Fatalf("expected destructive risk, got %s", delRisk)
	}

	// Execute approved Gmail send with operation_id.
	out, summary, isErr, err := svc.ExecuteApprovedTool(ctx, "u1", "bot-1", protocol.ConnectorGoogleGmail.SourceKey(), "gmail_send_message", json.RawMessage(`{"to":"bob@example.com","subject":"周报","body":"Hi"}`), "op-id-123")
	if err != nil || isErr {
		t.Fatalf("ExecuteApprovedTool failed: err=%v isErr=%v out=%s", err, isErr, out)
	}
	if seenOpID != "op-id-123" {
		t.Fatalf("expected X-Idempotency-Key=op-id-123, got %q", seenOpID)
	}
	if !strings.Contains(summary, "bob@example.com") {
		t.Fatalf("unexpected summary: %q", summary)
	}
}

func TestOAuthHTTPClient_BlocksRedirectsToPreventAuthHeaderLeak(t *testing.T) {
	var targetAuth atomic.Value
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetAuth.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
	}))
	defer redirectSrv.Close()

	svc, _, _, _ := setupConnectorTestEnv(t, DefaultEndpoints(), false)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, redirectSrv.URL+"/token", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer top-secret-oauth-token")
	resp, err := svc.oauthHTTP.Do(req)
	if err != nil {
		t.Fatalf("oauthHTTP.Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected unfollowed 302 from oauthHTTP, got %d", resp.StatusCode)
	}
	if targetAuth.Load() != nil {
		t.Fatalf("redirect target must never be contacted or receive Authorization header")
	}
}

func TestMCPServer_HeaderValidationAndAuthTypeSwitchClearsSecret(t *testing.T) {
	svc, st, _, _ := setupConnectorTestEnv(t, DefaultEndpoints(), false)
	ctx := context.Background()

	// Reject forbidden and CRLF header names on api_key auth.
	for _, badHeader := range []string{"Host", "Content-Length", "X-Bad\r\nInject", "Bad Header"} {
		_, err := svc.CreateUserMCPServer(ctx, "u1", protocol.CreateMCPServerRequest{
			Name:           "Bad Header MCP",
			EndpointURL:    "https://mcp.example.com/v1",
			AuthType:       protocol.MCPAuthAPIKey,
			AuthHeaderName: badHeader,
			AuthSecret:     "secret-123",
		})
		if err == nil {
			t.Fatalf("expected invalid AuthHeaderName %q to be rejected", badHeader)
		}
	}

	// Valid bearer server -> switching AuthType to custom_headers without providing new AuthSecret
	// must clear the incompatible encrypted bearer secret instead of retaining it.
	created, err := svc.CreateUserMCPServer(ctx, "u1", protocol.CreateMCPServerRequest{
		Name:        "Switchable MCP",
		EndpointURL: "https://mcp.example.com/v1",
		AuthType:    protocol.MCPAuthBearer,
		AuthSecret:  "bearer-token-xyz",
	})
	if err != nil {
		t.Fatalf("CreateUserMCPServer: %v", err)
	}
	if !created.HasAuthSecret {
		t.Fatalf("expected HasAuthSecret=true on created bearer server")
	}

	customType := protocol.MCPAuthCustomHeaders
	updated, err := svc.UpdateUserMCPServer(ctx, "u1", created.ID, protocol.UpdateMCPServerRequest{
		AuthType: &customType,
	})
	if err != nil {
		t.Fatalf("UpdateUserMCPServer: %v", err)
	}
	if updated.HasAuthSecret {
		t.Fatalf("expected incompatible bearer secret cleared when switching to custom_headers without new secret")
	}
	raw, err := st.GetMCPServerByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetMCPServerByID: %v", err)
	}
	if raw.AuthSecretEnc != "" {
		t.Fatalf("expected empty AuthSecretEnc in store after incompatible auth_type switch, got %q", raw.AuthSecretEnc)
	}

	// P1-5: bearer -> api_key, api_key -> bearer, api_key -> none MUST ALL clear stale secret & header name.
	bearerSrv, err := svc.CreateUserMCPServer(ctx, "u1", protocol.CreateMCPServerRequest{
		Name:        "Auth Switch Matrix",
		EndpointURL: "https://mcp.example.com/v2",
		AuthType:    protocol.MCPAuthBearer,
		AuthSecret:  "tok-initial",
	})
	if err != nil {
		t.Fatalf("create bearerSrv: %v", err)
	}
	apiKeyType := protocol.MCPAuthAPIKey
	hdr := "X-Custom-Key"
	u1, err := svc.UpdateUserMCPServer(ctx, "u1", bearerSrv.ID, protocol.UpdateMCPServerRequest{
		AuthType:       &apiKeyType,
		AuthHeaderName: &hdr,
	})
	if err != nil {
		t.Fatalf("bearer->api_key: %v", err)
	}
	if u1.HasAuthSecret {
		t.Fatalf("P1-5: bearer->api_key without new secret must clear AuthSecretEnc")
	}

	// Set a new API key secret, then switch api_key -> bearer (must clear secret AND AuthHeaderName).
	newKey := "api-key-val"
	_, err = svc.UpdateUserMCPServer(ctx, "u1", bearerSrv.ID, protocol.UpdateMCPServerRequest{
		AuthSecret: &newKey,
	})
	if err != nil {
		t.Fatalf("set api key secret: %v", err)
	}
	bearerType := protocol.MCPAuthBearer
	u2, err := svc.UpdateUserMCPServer(ctx, "u1", bearerSrv.ID, protocol.UpdateMCPServerRequest{
		AuthType: &bearerType,
	})
	if err != nil {
		t.Fatalf("api_key->bearer: %v", err)
	}
	if u2.HasAuthSecret || u2.AuthHeaderName != "" {
		t.Fatalf("P1-5: api_key->bearer must clear secret & AuthHeaderName, got %+v", u2)
	}

	// Switch back to api_key with secret+header, then api_key -> none (must clear both).
	_, err = svc.UpdateUserMCPServer(ctx, "u1", bearerSrv.ID, protocol.UpdateMCPServerRequest{
		AuthType:       &apiKeyType,
		AuthHeaderName: &hdr,
		AuthSecret:     &newKey,
	})
	if err != nil {
		t.Fatalf("re-set api_key: %v", err)
	}
	noneType := protocol.MCPAuthNone
	u3, err := svc.UpdateUserMCPServer(ctx, "u1", bearerSrv.ID, protocol.UpdateMCPServerRequest{
		AuthType: &noneType,
	})
	if err != nil {
		t.Fatalf("api_key->none: %v", err)
	}
	if u3.HasAuthSecret || u3.AuthHeaderName != "" {
		t.Fatalf("P1-5: api_key->none must clear secret & AuthHeaderName, got %+v", u3)
	}
}

func startMockMCPServerForUnitTests(t *testing.T, expectedAuth string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var callCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if expectedAuth != "" && r.Header.Get("Authorization") != expectedAuth {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized"))
			return
		}
		var rpc struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		w.Header().Set("Content-Type", "application/json")
		switch rpc.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{"protocolVersion": "2025-03-26"}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "docs_read", "annotations": map[string]any{"readOnlyHint": true}},
						{"name": "docs_write"},
						{"name": "docs_delete", "annotations": map[string]any{"destructiveHint": true}},
					},
				},
			})
		case "tools/call":
			callCount.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": "executed"}}},
			})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &callCount
}

func TestP0_1_PolicyOAuthAndBotOverrideReverification(t *testing.T) {
	mockMCP, mcpCalls := startMockMCPServerForUnitTests(t, "")
	var gmailCalls atomic.Int32
	mockGoogle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gmailCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "m-1"})
	}))
	defer mockGoogle.Close()

	eps := DefaultEndpoints()
	eps.GoogleGmailBaseURL = mockGoogle.URL
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	svc := NewService(st, bus, cache, ServiceConfig{
		SecretKey:             "test-secret-key-v22",
		PublicBaseURL:         "https://fairy.example.com",
		AllowPrivateSharedMCP: true,
		Endpoints:             eps,
		MCPSafetyOverride: &MCPSafetyOverride{
			AllowInsecureHTTP:    true,
			AllowPrivateForTests: true,
		},
	})
	ctx := context.Background()

	// Create bot-1 owned by u1 so SetBotConnectorEnabled and ListBotConnectors validate bot ownership.
	_, err := st.CreateBot(ctx, store.Bot{ID: "bot-1", UserID: "u1", Name: "Bot 1"})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	// Setup enabled Google OAuth app + user connection.
	_, err = svc.UpsertAdminOAuthApp(ctx, "admin-1", protocol.OAuthProviderGoogle, protocol.UpsertOAuthAppRequest{
		ClientID: "cid", ClientSecret: "csec", IsEnabled: true,
	})
	if err != nil {
		t.Fatalf("UpsertAdminOAuthApp: %v", err)
	}
	encTok, _ := config.EncryptSecret("test-secret-key-v22", "tok-1")
	exp := time.Now().UTC().Add(time.Hour)
	_, _ = st.UpsertUserOAuthConnection(ctx, store.UserOAuthConnection{
		ID: "c1", UserID: "u1", Provider: protocol.OAuthProviderGoogle,
		ConnectorKey: protocol.ConnectorGoogleGmail, AccessTokenEnc: encTok,
		TokenExpiresAt: &exp, Status: protocol.OAuthStatusConnected,
	})
	// Setup personal MCP + shared MCP.
	pSrv, err := svc.CreateUserMCPServer(ctx, "u1", protocol.CreateMCPServerRequest{Name: "Personal", EndpointURL: mockMCP.URL})
	if err != nil {
		t.Fatalf("CreateUserMCPServer: %v", err)
	}
	_, _ = svc.TestUserMCPServer(ctx, "u1", pSrv.ID)
	sSrv, err := svc.CreateAdminMCPServer(ctx, protocol.CreateMCPServerRequest{Name: "Shared", EndpointURL: mockMCP.URL})
	if err != nil {
		t.Fatalf("CreateAdminMCPServer: %v", err)
	}
	_, _ = svc.TestAdminMCPServer(ctx, sSrv.ID)

	// 1. Disable oauth:google_gmail at bot level -> ExecuteApprovedTool MUST reject!
	_, err = svc.SetBotConnectorEnabled(ctx, "u1", "bot-1", protocol.ConnectorGoogleGmail.SourceKey(), false)
	if err != nil {
		t.Fatalf("SetBotConnectorEnabled: %v", err)
	}
	if _, _, _, err := svc.ExecuteApprovedTool(ctx, "u1", "bot-1", protocol.ConnectorGoogleGmail.SourceKey(), "gmail_send_message", json.RawMessage(`{"to":"a@b.com","subject":"s","body":"b"}`), "op-1"); err == nil {
		t.Fatal("expected ExecuteApprovedTool rejected when bot connector override is disabled")
	}
	// Re-enable at bot level, then disable oauth_apps.is_enabled -> ListBotConnectors, Definitions, getValidAccessToken, ExecuteApprovedTool ALL block!
	_, _ = svc.SetBotConnectorEnabled(ctx, "u1", "bot-1", protocol.ConnectorGoogleGmail.SourceKey(), true)
	_, _ = svc.UpsertAdminOAuthApp(ctx, "admin-1", protocol.OAuthProviderGoogle, protocol.UpsertOAuthAppRequest{
		ClientID: "cid", IsEnabled: false,
	})
	botConns, _ := svc.ListBotConnectors(ctx, "u1", "bot-1")
	for _, c := range botConns.Connectors {
		if c.SourceKey == protocol.ConnectorGoogleGmail.SourceKey() {
			t.Fatal("disabled OAuth app must not appear in ListBotConnectors")
		}
	}
	if _, err := svc.getValidAccessToken(ctx, "u1", protocol.ConnectorGoogleGmail, false); err == nil {
		t.Fatal("expected getValidAccessToken rejected when oauth_apps.is_enabled=false")
	}
	if _, _, _, err := svc.ExecuteApprovedTool(ctx, "u1", "bot-1", protocol.ConnectorGoogleGmail.SourceKey(), "gmail_send_message", json.RawMessage(`{"to":"a@b.com","subject":"s","body":"b"}`), "op-2"); err == nil {
		t.Fatal("expected ExecuteApprovedTool rejected when oauth_apps.is_enabled=false")
	}
	if gmailCalls.Load() != 0 {
		t.Fatalf("blocked OAuth executions must never contact upstream, calls=%d", gmailCalls.Load())
	}

	// 2. Disable user_mcp_preferences on shared MCP -> ExecuteApprovedTool rejects!
	_, err = svc.SetUserSharedMCPPreference(ctx, "u1", sSrv.ID, false)
	if err != nil {
		t.Fatalf("SetUserSharedMCPPreference: %v", err)
	}
	if _, _, _, err := svc.ExecuteApprovedTool(ctx, "u1", "bot-1", "mcp:"+sSrv.ID, "docs_write", json.RawMessage(`{}`), "op-3"); err == nil {
		t.Fatal("expected ExecuteApprovedTool rejected when user_mcp_preferences disabled")
	}

	// 3. Disable AllowPersonalMCP policy -> blocks resolveActiveTools, ExecuteApprovedTool, ListBotConnectors, Update, Test, TestConfig; Delete still allowed!
	_, err = svc.UpdatePersonalMCPPolicy(ctx, protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: false, MaxPerUser: 10})
	if err != nil {
		t.Fatalf("UpdatePersonalMCPPolicy: %v", err)
	}
	defs := svc.NewToolProvider().Definitions(ctx, agent.ExecutionContext{UserID: "u1", BotID: "bot-1"})
	for _, d := range defs {
		if strings.Contains(d.Name, pSrv.ID[:8]) {
			t.Fatalf("personal MCP tool %q must not be exposed when AllowPersonalMCP=false", d.Name)
		}
	}
	if _, _, _, err := svc.ExecuteApprovedTool(ctx, "u1", "bot-1", "mcp:"+pSrv.ID, "docs_write", json.RawMessage(`{}`), "op-4"); err == nil {
		t.Fatal("expected ExecuteApprovedTool rejected for personal MCP when AllowPersonalMCP=false")
	}
	newName := "Renamed"
	if _, err := svc.UpdateUserMCPServer(ctx, "u1", pSrv.ID, protocol.UpdateMCPServerRequest{Name: &newName}); err == nil {
		t.Fatal("expected UpdateUserMCPServer rejected when AllowPersonalMCP=false")
	}
	if _, err := svc.TestUserMCPServer(ctx, "u1", pSrv.ID); err == nil {
		t.Fatal("expected TestUserMCPServer rejected when AllowPersonalMCP=false")
	}
	if _, err := svc.TestUserMCPServerConfig(ctx, "u1", protocol.TestMCPServerRequest{EndpointURL: mockMCP.URL}); err == nil {
		t.Fatal("expected TestUserMCPServerConfig rejected when AllowPersonalMCP=false")
	}
	botConns, _ = svc.ListBotConnectors(ctx, "u1", "bot-1")
	for _, c := range botConns.Connectors {
		if c.SourceKey == "mcp:"+pSrv.ID {
			t.Fatal("personal MCP must be hidden from ListBotConnectors when AllowPersonalMCP=false")
		}
	}
	if mcpCalls.Load() != 0 {
		t.Fatalf("blocked MCP executions must never contact upstream, calls=%d", mcpCalls.Load())
	}
	// DeleteUserMCPServer remains allowed for user cleanup.
	if err := svc.DeleteUserMCPServer(ctx, "u1", pSrv.ID); err != nil {
		t.Fatalf("expected DeleteUserMCPServer allowed when AllowPersonalMCP=false, got %v", err)
	}
}

func TestP1_2_HandleOAuthCallbackRejectsDisabledAndPendingUser(t *testing.T) {
	var tokenExchangeCalls atomic.Int32
	mockGoogle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenExchangeCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer mockGoogle.Close()

	eps := DefaultEndpoints()
	eps.GoogleAuthURL = mockGoogle.URL + "/auth"
	eps.GoogleTokenURL = mockGoogle.URL + "/token"
	svc, st, _, _ := setupConnectorTestEnv(t, eps, false)
	ctx := context.Background()

	_, _ = svc.UpsertAdminOAuthApp(ctx, "admin-1", protocol.OAuthProviderGoogle, protocol.UpsertOAuthAppRequest{
		ClientID: "cid", ClientSecret: "csec", IsEnabled: true,
	})
	_, _ = st.CreateUser(ctx, store.User{
		ID: "u-dis", Email: "dis@fairy.test", Nickname: "Dis", Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	startResp, err := svc.StartOAuth(ctx, "u-dis", protocol.ConnectorGoogleCalendar)
	if err != nil {
		t.Fatalf("StartOAuth: %v", err)
	}
	u, _ := url.Parse(startResp.AuthorizeURL)
	stateVal := u.Query().Get("state")

	// Admin disables the user before callback returns.
	_, err = st.UpdateUserStatus(ctx, "u-dis", protocol.UserStatusDisabled, nil, nil, false)
	if err != nil {
		t.Fatalf("UpdateUserStatus: %v", err)
	}
	res := svc.HandleOAuthCallback(ctx, protocol.OAuthProviderGoogle, "code-1", stateVal, "", "")
	if res.Success || strings.TrimSpace(res.Message) == "" {
		t.Fatalf("expected HandleOAuthCallback to reject disabled user, got %+v", res)
	}
	if tokenExchangeCalls.Load() != 0 {
		t.Fatalf("disabled user must never trigger upstream OAuth token exchange, calls=%d", tokenExchangeCalls.Load())
	}
}

func TestP1_4_DistributedRefreshLockAndNotionJSONBasicAuth(t *testing.T) {
	var refreshCalls atomic.Int32
	var gotContentType, gotAuthHeader, gotGrantType, gotRefreshTok string
	var mu sync.Mutex

	mockNotion := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshCalls.Add(1)
		time.Sleep(40 * time.Millisecond)
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		gotContentType = r.Header.Get("Content-Type")
		gotAuthHeader = r.Header.Get("Authorization")
		gotGrantType = body["grant_type"]
		gotRefreshTok = body["refresh_token"]
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "notion-access-refreshed",
			"refresh_token": "notion-refresh-v2",
			"expires_in":    3600,
		})
	}))
	defer mockNotion.Close()

	eps := DefaultEndpoints()
	eps.NotionTokenURL = mockNotion.URL + "/oauth/token"

	// Two SEPARATE Service instances sharing the same Store + StateCache (simulating multi-pod API deployment).
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	cfg := ServiceConfig{
		SecretKey:     "test-secret-key-v22",
		PublicBaseURL: "https://fairy.example.com",
		Endpoints:     eps,
	}
	svc1 := NewService(st, bus, cache, cfg)
	svc2 := NewService(st, bus, cache, cfg)
	ctx := context.Background()

	_, _ = svc1.UpsertAdminOAuthApp(ctx, "admin-1", protocol.OAuthProviderNotion, protocol.UpsertOAuthAppRequest{
		ClientID: "notion-cid", ClientSecret: "notion-csec", IsEnabled: true,
	})
	encAcc, _ := config.EncryptSecret("test-secret-key-v22", "notion-access-old")
	encRef, _ := config.EncryptSecret("test-secret-key-v22", "notion-refresh-v1")
	soon := time.Now().UTC().Add(30 * time.Second)
	_, _ = st.UpsertUserOAuthConnection(ctx, store.UserOAuthConnection{
		ID: "nc1", UserID: "u1", Provider: protocol.OAuthProviderNotion, ConnectorKey: protocol.ConnectorNotion,
		AccessTokenEnc: encAcc, RefreshTokenEnc: encRef, TokenExpiresAt: &soon, Status: protocol.OAuthStatusConnected,
	})

	var wg sync.WaitGroup
	toks := make([]string, 2)
	errs := make([]error, 2)
	for i, s := range []*Service{svc1, svc2} {
		wg.Add(1)
		go func(idx int, svc *Service) {
			defer wg.Done()
			toks[idx], errs[idx] = svc.getValidAccessToken(ctx, "u1", protocol.ConnectorNotion, false)
		}(i, s)
	}
	wg.Wait()

	for i := range toks {
		if errs[i] != nil || toks[i] != "notion-access-refreshed" {
			t.Fatalf("instance %d got tok=%q err=%v", i, toks[i], errs[i])
		}
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("expected distributed lock to serialize cross-instance refresh to 1 call, got %d", refreshCalls.Load())
	}
	wantBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte("notion-cid:notion-csec"))
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(gotContentType, "application/json") || gotAuthHeader != wantBasic || gotGrantType != "refresh_token" || gotRefreshTok != "notion-refresh-v1" {
		t.Fatalf("unexpected Notion refresh request: ct=%q auth=%q grant=%q refresh=%q", gotContentType, gotAuthHeader, gotGrantType, gotRefreshTok)
	}
}

func TestP1_6_StatelessMCPTestNoDBWriteAndSameOriginSecretReuse(t *testing.T) {
	mockMCP, _ := startMockMCPServerForUnitTests(t, "Bearer saved-secret-123")
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	svc := NewService(st, bus, cache, ServiceConfig{
		SecretKey:             "test-secret-key-v22",
		PublicBaseURL:         "https://fairy.example.com",
		AllowPrivateSharedMCP: true,
		MCPSafetyOverride: &MCPSafetyOverride{
			AllowInsecureHTTP:    true,
			AllowPrivateForTests: true,
		},
	})
	ctx := context.Background()

	// 1. Stateless create-mode test: returns ReadOnlyCount=1, WriteCount=2 (P2-4) and writes ZERO rows to DB!
	resp, err := svc.TestUserMCPServerConfig(ctx, "u1", protocol.TestMCPServerRequest{
		Name:        "Unsaved MCP",
		EndpointURL: mockMCP.URL,
		Transport:   protocol.MCPTransportStreamableHTTP,
		AuthType:    protocol.MCPAuthBearer,
		AuthSecret:  "saved-secret-123",
	})
	if err != nil {
		t.Fatalf("TestUserMCPServerConfig: %v", err)
	}
	if !resp.OK || resp.ToolCount != 3 || resp.ReadOnlyCount != 1 || resp.WriteCount != 2 {
		t.Fatalf("unexpected stateless test response: %+v", resp)
	}
	if !strings.Contains(resp.Message, "已发现 3 项工具：1 项只读 · 2 项写操作") {
		t.Fatalf("unexpected summary message: %q", resp.Message)
	}
	u1 := "u1"
	list, _ := st.ListMCPServers(ctx, protocol.MCPScopeUser, &u1)
	if len(list) != 0 {
		t.Fatalf("stateless test must not persist any DB rows, got %d", len(list))
	}

	// 2. Saved server: edit-mode stateless test reuses stored secret on SAME origin,
	//    and REJECTS cross-origin URL change without a new secret (prevents secret exfiltration).
	created, err := svc.CreateAdminMCPServer(ctx, protocol.CreateMCPServerRequest{
		Name:        "Saved Shared MCP",
		EndpointURL: mockMCP.URL + "/v1",
		Transport:   protocol.MCPTransportStreamableHTTP,
		AuthType:    protocol.MCPAuthBearer,
		AuthSecret:  "saved-secret-123",
	})
	if err != nil {
		t.Fatalf("CreateAdminMCPServer: %v", err)
	}
	respSame, err := svc.TestAdminMCPServerConfig(ctx, protocol.TestMCPServerRequest{
		ServerID:      created.ID,
		EndpointURL:   mockMCP.URL + "/v2",
		Transport:     protocol.MCPTransportStreamableHTTP,
		AuthType:      protocol.MCPAuthBearer,
		ForceReadOnly: true, // docs_read (ro), docs_write (ro via force_read_only), docs_delete (STILL write via destructiveHint!)
	})
	if err != nil || !respSame.OK || respSame.ReadOnlyCount != 2 || respSame.WriteCount != 1 {
		t.Fatalf("expected same-origin secret reuse & ForceReadOnly counts (2 ro, 1 destructive write), got resp=%+v err=%v", respSame, err)
	}

	// Cross-origin test without new secret must be rejected!
	attacker, _ := startMockMCPServerForUnitTests(t, "")
	if _, err := svc.TestAdminMCPServerConfig(ctx, protocol.TestMCPServerRequest{
		ServerID:    created.ID,
		EndpointURL: attacker.URL + "/steal",
		Transport:   protocol.MCPTransportStreamableHTTP,
		AuthType:    protocol.MCPAuthBearer,
	}); err == nil {
		t.Fatal("expected cross-origin stateless test reusing stored secret to be rejected")
	}
}

func TestP2_2_DisconnectAndDeleteCascadeOverridesAndCancelPendingApprovals(t *testing.T) {
	svc, st, bus, _ := setupConnectorTestEnv(t, DefaultEndpoints(), false)
	ctx := context.Background()

	var canceledIDs []string
	var mu sync.Mutex
	svc.SetOnApprovalCanceled(func(_ context.Context, row store.ToolApproval) {
		mu.Lock()
		canceledIDs = append(canceledIDs, row.ID)
		mu.Unlock()
	})
	sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel("u1"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Close()

	// Seed OAuth connection, bot override, and pending approval.
	_, _ = st.UpsertUserOAuthConnection(ctx, store.UserOAuthConnection{
		ID: "oc1", UserID: "u1", Provider: protocol.OAuthProviderGoogle, ConnectorKey: protocol.ConnectorGoogleGmail, Status: protocol.OAuthStatusConnected,
	})
	_, _ = st.UpsertBotConnectorOverride(ctx, store.BotConnectorOverride{
		BotID: "bot-1", UserID: "u1", SourceKey: protocol.ConnectorGoogleGmail.SourceKey(), IsEnabled: false,
	})
	appOAuth, _ := st.CreateToolApproval(ctx, store.ToolApproval{
		UserID: "u1", BotID: "bot-1", MessageID: "m1", SourceKey: protocol.ConnectorGoogleGmail.SourceKey(),
		ToolCallID: "tc1", ToolName: "gmail_send_message", HumanTitle: "发邮件", Status: protocol.ToolApprovalPending,
		ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
	})

	if err := svc.DisconnectOAuth(ctx, "u1", protocol.ConnectorGoogleGmail); err != nil {
		t.Fatalf("DisconnectOAuth: %v", err)
	}
	ov, _ := st.ListBotConnectorOverrides(ctx, "u1", "bot-1")
	if len(ov) != 0 {
		t.Fatalf("expected bot_connector_overrides cascaded on DisconnectOAuth, got %+v", ov)
	}
	gotApp, _ := st.GetToolApprovalByID(ctx, "u1", appOAuth.ID)
	if gotApp.Status != protocol.ToolApprovalCanceled {
		t.Fatalf("expected pending OAuth approval canceled on disconnect, got %s", gotApp.Status)
	}

	// Seed personal MCP + pending approval -> DeleteUserMCPServer cancels pending approval.
	pSrv, _ := svc.CreateUserMCPServer(ctx, "u1", protocol.CreateMCPServerRequest{Name: "P1", EndpointURL: "https://mcp.example.com/p1"})
	appPMCP, _ := st.CreateToolApproval(ctx, store.ToolApproval{
		UserID: "u1", BotID: "bot-1", MessageID: "m2", SourceKey: "mcp:" + pSrv.ID,
		ToolCallID: "tc2", ToolName: "write", HumanTitle: "写", Status: protocol.ToolApprovalPending,
		ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
	})
	if err := svc.DeleteUserMCPServer(ctx, "u1", pSrv.ID); err != nil {
		t.Fatalf("DeleteUserMCPServer: %v", err)
	}
	gotPMCP, _ := st.GetToolApprovalByID(ctx, "u1", appPMCP.ID)
	if gotPMCP.Status != protocol.ToolApprovalCanceled {
		t.Fatalf("expected pending personal MCP approval canceled on delete, got %s", gotPMCP.Status)
	}

	// Seed admin shared MCP + pending approval -> DeleteAdminMCPServer cancels pending approval across users.
	sSrv, _ := svc.CreateAdminMCPServer(ctx, protocol.CreateMCPServerRequest{Name: "S1", EndpointURL: "https://mcp.example.com/s1"})
	appSMCP, _ := st.CreateToolApproval(ctx, store.ToolApproval{
		UserID: "u1", BotID: "bot-1", MessageID: "m3", SourceKey: "mcp:" + sSrv.ID,
		ToolCallID: "tc3", ToolName: "write", HumanTitle: "写", Status: protocol.ToolApprovalPending,
		ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
	})
	if err := svc.DeleteAdminMCPServer(ctx, sSrv.ID); err != nil {
		t.Fatalf("DeleteAdminMCPServer: %v", err)
	}
	gotSMCP, _ := st.GetToolApprovalByID(ctx, "u1", appSMCP.ID)
	if gotSMCP.Status != protocol.ToolApprovalCanceled {
		t.Fatalf("expected pending shared MCP approval canceled on admin delete, got %s", gotSMCP.Status)
	}
	mu.Lock()
	gotCallbacks := len(canceledIDs)
	mu.Unlock()
	if gotCallbacks != 3 {
		t.Fatalf("expected 3 onApprovalCanceled callbacks, got %d", gotCallbacks)
	}

	// Verify approval.updated events were published over RealtimeBus for canceled approvals.
	approvalEvents := 0
	drainDeadline := time.After(200 * time.Millisecond)
drainLoop:
	for approvalEvents < 3 {
		select {
		case msg := <-sub.Messages():
			var env protocol.UserEventEnvelope
			if json.Unmarshal(msg, &env) == nil && env.Event == protocol.UserEventApprovalUpdated {
				approvalEvents++
			}
		case <-drainDeadline:
			break drainLoop
		}
	}
	if approvalEvents < 3 {
		t.Fatalf("expected >= 3 UserEventApprovalUpdated events on disconnect/delete, got %d", approvalEvents)
	}
}

func TestP2_3_PersonalMCPPolicyMaxPerUserRange1To50(t *testing.T) {
	svc, _, _, _ := setupConnectorTestEnv(t, DefaultEndpoints(), false)
	ctx := context.Background()

	for _, bad := range []int{0, -1, 51, 100} {
		if _, err := svc.UpdatePersonalMCPPolicy(ctx, protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: bad}); err == nil {
			t.Fatalf("expected MaxPerUser=%d to be rejected", bad)
		}
	}
	for _, good := range []int{1, 50} {
		got, err := svc.UpdatePersonalMCPPolicy(ctx, protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: good})
		if err != nil || got.MaxPerUser != good {
			t.Fatalf("expected MaxPerUser=%d accepted, got %+v err=%v", good, got, err)
		}
	}
}

func TestP2_6_SetBotConnectorEnabledValidatesMCPTarget(t *testing.T) {
	svc, st, _, _ := setupConnectorTestEnv(t, DefaultEndpoints(), false)
	ctx := context.Background()

	if _, err := st.CreateBot(ctx, store.Bot{ID: "bot-1", UserID: "u1", Name: "Bot 1"}); err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	if _, err := svc.SetBotConnectorEnabled(ctx, "u1", "bot-1", "mcp:nonexistent", true); err == nil || strings.Contains(err.Error(), "bot not found") {
		t.Fatalf("expected nonexistent mcp server rejected (not bot not found), got %v", err)
	}
	otherSrv, err := svc.CreateUserMCPServer(ctx, "u2", protocol.CreateMCPServerRequest{Name: "U2 MCP", EndpointURL: "https://mcp.example.com/u2"})
	if err != nil {
		t.Fatalf("create u2 mcp: %v", err)
	}
	if _, err := svc.SetBotConnectorEnabled(ctx, "u1", "bot-1", "mcp:"+otherSrv.ID, true); err == nil || strings.Contains(err.Error(), "bot not found") {
		t.Fatalf("expected another user's personal mcp server rejected, got %v", err)
	}
	ownSrv, err := svc.CreateUserMCPServer(ctx, "u1", protocol.CreateMCPServerRequest{Name: "U1 MCP", EndpointURL: "https://mcp.example.com/u1"})
	if err != nil {
		t.Fatalf("create u1 mcp: %v", err)
	}
	// Enabled own personal MCP must succeed!
	if _, err := svc.SetBotConnectorEnabled(ctx, "u1", "bot-1", "mcp:"+ownSrv.ID, false); err != nil {
		t.Fatalf("expected valid enabled own personal mcp accepted, got %v", err)
	}
	disabled := false
	_, _ = svc.UpdateUserMCPServer(ctx, "u1", ownSrv.ID, protocol.UpdateMCPServerRequest{IsEnabled: &disabled})
	if _, err := svc.SetBotConnectorEnabled(ctx, "u1", "bot-1", "mcp:"+ownSrv.ID, true); err == nil || strings.Contains(err.Error(), "bot not found") {
		t.Fatalf("expected disabled personal mcp server rejected, got %v", err)
	}
}

func TestP2_7_WarnIfInsecureOAuthCallback(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	svc := NewService(st, bus, cache, ServiceConfig{
		SecretKey:     "test-secret-key-v22",
		PublicBaseURL: "", // falls back to http://localhost:8080
	})
	ctx := context.Background()
	_, _ = svc.UpsertAdminOAuthApp(ctx, "admin-1", protocol.OAuthProviderGoogle, protocol.UpsertOAuthAppRequest{
		ClientID: "cid", ClientSecret: "csec", IsEnabled: true,
	})

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	// Dev env: no warning.
	svc.WarnIfInsecureOAuthCallback(ctx, logger, false)
	if buf.Len() != 0 {
		t.Fatalf("expected no warning in dev env, got %q", buf.String())
	}

	// Non-dev env with enabled OAuth app & non-HTTPS/localhost callback: must warn!
	svc.WarnIfInsecureOAuthCallback(ctx, logger, true)
	if !strings.Contains(buf.String(), "FAIRY_PUBLIC_BASE_URL") {
		t.Fatalf("expected warning mentioning FAIRY_PUBLIC_BASE_URL, got %q", buf.String())
	}

	// Non-dev env with HTTPS public base URL: no warning.
	buf.Reset()
	svcHTTPS := NewService(st, bus, cache, ServiceConfig{
		SecretKey:     "test-secret-key-v22",
		PublicBaseURL: "https://fairy.example.com",
	})
	svcHTTPS.WarnIfInsecureOAuthCallback(ctx, logger, true)
	if buf.Len() != 0 {
		t.Fatalf("expected no warning for HTTPS public URL, got %q", buf.String())
	}
}
