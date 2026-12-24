package connector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

	_, err := svc.UpsertAdminOAuthApp(ctx, "admin-1", protocol.OAuthProviderGoogle, protocol.UpsertOAuthAppRequest{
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
	out, summary, isErr, err := svc.ExecuteApprovedTool(ctx, "u1", protocol.ConnectorGoogleGmail.SourceKey(), "gmail_send_message", json.RawMessage(`{"to":"bob@example.com","subject":"周报","body":"Hi"}`), "op-id-123")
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
}
