package connector

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/mcpclient"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func newTestConnectorService(t *testing.T, override *MCPSafetyOverride) (*Service, *store.MemoryStore, *realtime.MemoryBus, *realtime.MemoryStateCache) {
	t.Helper()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	t.Cleanup(func() {
		_ = bus.Close()
		_ = cache.Close()
	})
	svc := NewService(st, bus, cache, ServiceConfig{
		SecretKey:         "unit-test-secret-key-32-bytes-ok!",
		PublicBaseURL:     "https://fairy.test.local",
		MCPSafetyOverride: override,
	})
	return svc, st, bus, cache
}

func seedActiveUserAndBot(t *testing.T, st *store.MemoryStore, email string) (store.User, store.Bot) {
	t.Helper()
	ctx := context.Background()
	u, err := st.CreateUser(ctx, store.User{
		Email:        email,
		PasswordHash: "hash",
		Nickname:     email,
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	b, err := st.CreateBot(ctx, store.Bot{
		UserID: u.ID,
		Name:   "默认助手",
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	return u, b
}

func fakeJWTWithEmail(email string) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload, _ := json.Marshal(map[string]any{"sub": "u1", "email": email, "name": "Test User"})
	body := base64.RawURLEncoding.EncodeToString(payload)
	return hdr + "." + body + ".sig"
}

func TestV26_LegacySSE_RejectedWith400AndStreamableHTTPWorks(t *testing.T) {
	ctx := context.Background()
	svc, st, _, _ := newTestConnectorService(t, nil)
	user, _ := seedActiveUserAndBot(t, st, "sse-check@fairy.test")

	// Mock Streamable HTTP MCP server returning Content-Type: text/event-stream on POST!
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		switch rpc.Method {
		case "initialize":
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Mcp-Session-Id", "sess-sse-body")
			_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"protocolVersion\":\"2025-03-26\",\"capabilities\":{\"tools\":{}}}}\n\n", rpc.ID)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"tools\":[{\"name\":\"ping\",\"description\":\"Ping tool\",\"annotations\":{\"readOnlyHint\":true}}]}}\n\n", rpc.ID)
		default:
			http.Error(w, "bad method", http.StatusBadRequest)
		}
	}))
	defer mcpSrv.Close()

	// 1. Explicit transport="sse" must fail with 400 and exact Chinese message.
	_, err := svc.CreateAdminMCPServer(ctx, protocol.CreateMCPServerRequest{
		Name:           "Legacy SSE",
		EndpointURL:    mcpSrv.URL,
		Transport:      protocol.MCPTransport("sse"),
		AllowPrivateIP: true,
	})
	var httpErr *httpx.AppError
	if !errors.As(err, &httpErr) || httpErr.HTTPStatus != http.StatusBadRequest || !strings.Contains(httpErr.Message, "已不再支持 SSE 连接方式") {
		t.Fatalf("expected 400 SSE rejection on CreateAdminMCPServer, got %v", err)
	}

	_, err = svc.TestAdminMCPServerConfig(ctx, protocol.TestMCPServerRequest{
		EndpointURL:    mcpSrv.URL,
		Transport:      protocol.MCPTransport("SSE"),
		AllowPrivateIP: true,
	})
	if !errors.As(err, &httpErr) || httpErr.HTTPStatus != http.StatusBadRequest || !strings.Contains(httpErr.Message, "已不再支持 SSE 连接方式") {
		t.Fatalf("expected 400 SSE rejection on TestAdminMCPServerConfig, got %v", err)
	}

	_, err = svc.CreateUserMCPServer(ctx, user.ID, protocol.CreateMCPServerRequest{
		Name:           "Personal SSE",
		EndpointURL:    mcpSrv.URL,
		Transport:      protocol.MCPTransport("sse"),
		AllowPrivateIP: true,
	})
	if !errors.As(err, &httpErr) || httpErr.HTTPStatus != http.StatusBadRequest || !strings.Contains(httpErr.Message, "已不再支持 SSE 连接方式") {
		t.Fatalf("expected 400 SSE rejection on CreateUserMCPServer, got %v", err)
	}

	// 2. Omitting transport defaults to streamable_http and supports POST text/event-stream response body!
	created, err := svc.CreateAdminMCPServer(ctx, protocol.CreateMCPServerRequest{
		Name:           "Streamable SSE Response",
		EndpointURL:    mcpSrv.URL,
		AllowPrivateIP: true,
	})
	if err != nil {
		t.Fatalf("CreateAdminMCPServer default transport failed: %v", err)
	}
	if created.Transport != protocol.MCPTransportStreamableHTTP || !created.AllowPrivateIP {
		t.Fatalf("unexpected created MCP server: %+v", created)
	}

	// Patching transport to "sse" must also be rejected with 400.
	badTr := protocol.MCPTransport("sse")
	_, err = svc.UpdateAdminMCPServer(ctx, created.ID, protocol.UpdateMCPServerRequest{Transport: &badTr})
	if !errors.As(err, &httpErr) || httpErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("expected 400 SSE rejection on UpdateAdminMCPServer, got %v", err)
	}

	testRes, err := svc.TestAdminMCPServer(ctx, created.ID)
	if err != nil || !testRes.OK || testRes.ToolCount != 1 {
		t.Fatalf("expected Streamable HTTP POST text/event-stream discovery to succeed with 1 tool, got resp=%+v err=%v", testRes, err)
	}
}

func TestV26_AdminOAuthApp_CRUD_Validation_SecretPreserve_AndCascade(t *testing.T) {
	ctx := context.Background()
	svc, st, bus, _ := newTestConnectorService(t, nil)
	admin, _ := seedActiveUserAndBot(t, st, "admin@fairy.test")
	user, bot := seedActiveUserAndBot(t, st, "member@fairy.test")

	// Empty list still exposes unified fixed callback_url.
	listResp, err := svc.ListAdminOAuthApps(ctx)
	if err != nil || listResp.CallbackURL != "https://fairy.test.local/v1/oauth/callback" || len(listResp.Apps) != 0 {
		t.Fatalf("unexpected initial ListAdminOAuthApps: resp=%+v err=%v", listResp, err)
	}

	// Validation: bad icon/color, Bot-only 3D avatar shapes rejected on OAuth connector apps (V2.17 decoupling),
	// manual mode missing required fields, SSRF private URL with allow_private_ip=false.
	if _, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "BadIcon",
		Icon:           "invalid_icon",
		MCPEndpointURL: "https://mcp.example.com/mcp",
	}); err == nil {
		t.Fatal("expected error for invalid icon")
	}
	for _, botOnlyShape := range []string{"clover", "blob", "gem", "teardrop", "square"} {
		if _, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
			Name:           "BotOnlyShape_" + botOnlyShape,
			Icon:           botOnlyShape,
			MCPEndpointURL: "https://mcp.example.com/mcp",
		}); err == nil {
			t.Fatalf("V2.17 decoupling violation: OAuth connector app accepted Bot-exclusive 3D shape %q", botOnlyShape)
		}
	}
	if _, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "ManualIncomplete",
		ConfigMode:     protocol.OAuthConfigModeManual,
		MCPEndpointURL: "https://mcp.example.com/mcp",
	}); err == nil {
		t.Fatal("expected error for incomplete manual mode")
	}
	if _, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "PrivateBlocked",
		MCPEndpointURL: "http://127.0.0.1:8080/mcp",
		AllowPrivateIP: false,
	}); err == nil || strings.Contains(err.Error(), "RFC1918") || strings.Contains(err.Error(), "SSRF") {
		t.Fatalf("expected sanitized Chinese SSRF error, got %v", err)
	}

	// Create valid manual app with default icon/color.
	created, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Linear 团队",
		Description:         "工单与项目管理",
		MCPEndpointURL:      "https://mcp.linear.example/mcp",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "lin-cid-1",
		ManualClientSecret:  "lin-secret-top-confidential",
		ManualAuthEndpoint:  "https://auth.linear.example/authorize",
		ManualTokenEndpoint: "https://auth.linear.example/token",
		ManualScopes:        []string{"read", "write"},
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}
	if created.Icon != "spark" || created.Color != protocol.DefaultBotAvatarColor || !created.HasManualClientSecret || created.AuthMode != "manual" {
		t.Fatalf("unexpected created app DTO: %+v", created)
	}
	rawJSON, _ := json.Marshal(created)
	if strings.Contains(string(rawJSON), "lin-secret-top-confidential") {
		t.Fatalf("admin OAuth app DTO leaked plaintext client secret: %s", string(rawJSON))
	}

	// Update with empty secret preserves stored encrypted secret.
	updated, err := svc.UpdateAdminOAuthApp(ctx, admin.ID, created.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Linear Pro",
		Icon:                "bolt",
		Color:               "violet",
		MCPEndpointURL:      "https://mcp.linear.example/mcp",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "lin-cid-1",
		ManualClientSecret:  "",
		ManualAuthEndpoint:  "https://auth.linear.example/authorize",
		ManualTokenEndpoint: "https://auth.linear.example/token",
	})
	if err != nil {
		t.Fatalf("UpdateAdminOAuthApp preserve secret: %v", err)
	}
	if !updated.HasManualClientSecret || updated.Icon != "bolt" || updated.Color != "violet" {
		t.Fatalf("expected secret preserved and icon/color updated, got %+v", updated)
	}
	rawApp, _ := st.GetOAuthConnectorAppByID(ctx, created.ID)
	plainSec, decErr := config.DecryptSecret(svc.secretKey, rawApp.ManualClientSecretEnc)
	if decErr != nil || plainSec != "lin-secret-top-confidential" {
		t.Fatalf("stored secret not preserved: plain=%q err=%v", plainSec, decErr)
	}

	// Seed a user connection + pending approval to verify disable & delete cascades.
	_, _ = st.UpsertUserOAuthConnection(ctx, store.UserOAuthConnection{
		UserID:         user.ID,
		AppID:          created.ID,
		Status:         protocol.OAuthStatusConnected,
		AccessTokenEnc: "enc",
		CreatedAt:      time.Now().UTC(),
		UpdatedAt:      time.Now().UTC(),
	})
	msg, _ := st.CreateMessage(ctx, store.Message{
		BotID: bot.ID, UserID: user.ID, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusAwaitingApproval,
	})
	ap1, _ := st.CreateToolApproval(ctx, store.ToolApproval{
		UserID: user.ID, BotID: bot.ID, MessageID: msg.ID, SourceKey: protocol.OAuthAppSourceKey(created.ID),
		ToolCallID: "tc-1", ToolName: "oauth_linear_create", HumanTitle: "创建工单",
		Status: protocol.ToolApprovalPending, ExpiresAt: time.Now().UTC().Add(15 * time.Minute),
	})

	sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(user.ID))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Close()

	// Disable app -> cancels pending approval & pushes SSE connection_updated.
	disabledFlag := false
	_, err = svc.UpdateAdminOAuthApp(ctx, admin.ID, created.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Linear Pro",
		Icon:                "bolt",
		Color:               "violet",
		MCPEndpointURL:      "https://mcp.linear.example/mcp",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "lin-cid-1",
		ClearManualSecret:   true,
		ManualAuthEndpoint:  "https://auth.linear.example/authorize",
		ManualTokenEndpoint: "https://auth.linear.example/token",
		IsEnabled:           &disabledFlag,
	})
	if err != nil {
		t.Fatalf("disable app: %v", err)
	}
	gotAppAfterClear, _ := st.GetOAuthConnectorAppByID(ctx, created.ID)
	if gotAppAfterClear.ManualClientSecretEnc != "" {
		t.Fatal("expected ClearManualSecret to clear encrypted secret")
	}
	gotAP1, _ := st.GetToolApprovalByID(ctx, user.ID, ap1.ID)
	if gotAP1.Status != protocol.ToolApprovalCanceled {
		t.Fatalf("expected disabling app to cancel pending approval, got %s", gotAP1.Status)
	}

	// Delete app -> cascades user connections & bot overrides.
	_, _ = st.UpsertBotConnectorOverride(ctx, store.BotConnectorOverride{
		BotID: bot.ID, UserID: user.ID, SourceKey: protocol.OAuthAppSourceKey(created.ID), IsEnabled: false,
	})
	if err := svc.DeleteAdminOAuthApp(ctx, created.ID); err != nil {
		t.Fatalf("DeleteAdminOAuthApp: %v", err)
	}
	if _, err := st.GetUserOAuthConnection(ctx, user.ID, created.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected user connection cascade-deleted, got err=%v", err)
	}
	ovs, _ := st.ListBotConnectorOverrides(ctx, user.ID, bot.ID)
	if len(ovs) != 0 {
		t.Fatalf("expected bot connector overrides cascade-deleted, got %+v", ovs)
	}
}

func TestV26_OAuth21_AutoDiscovery_DCR_PKCE_CallbackReplay_64ToolCap_AndSync(t *testing.T) {
	ctx := context.Background()
	var (
		dcrCalls      atomic.Int32
		tokenCalls    atomic.Int32
		lastCodeVerif atomic.Value
		lastResource  atomic.Value
		lastChallenge atomic.Value
	)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/mcp":
			authHdr := r.Header.Get("Authorization")
			if authHdr == "" {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp", scope="tools:read tools:write"`, srv.URL))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if authHdr != "Bearer tok-user-1" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var rpc struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			w.Header().Set("Content-Type", "application/json")
			switch rpc.Method {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{"tools": map[string]any{}}},
				})
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/list":
				// Return 70 tools to verify deterministic 64-tool cap + tools_truncated=true!
				tools := make([]map[string]any, 0, 70)
				for i := 0; i < 70; i++ {
					tools = append(tools, map[string]any{
						"name":        fmt.Sprintf("tool_%02d", 69-i),
						"description": fmt.Sprintf("Tool number %d", 69-i),
						"annotations": map[string]any{"readOnlyHint": i%2 == 0},
					})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"tools": tools},
				})
			}

		case r.URL.Path == "/.well-known/oauth-protected-resource/mcp":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              srv.URL + "/mcp",
				"authorization_servers": []string{srv.URL + "/as"},
				"scopes_supported":      []string{"tools:read", "tools:write"},
			})

		case r.URL.Path == "/.well-known/oauth-authorization-server/as":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                             srv.URL + "/as",
				"authorization_endpoint":             srv.URL + "/as/authorize",
				"token_endpoint":                     srv.URL + "/as/token",
				"registration_endpoint":              srv.URL + "/as/register",
				"response_types_supported":           []string{"code"},
				"code_challenge_methods_supported":   []string{"S256"},
				"token_endpoint_auth_methods_supported": []string{"client_secret_post", "none"},
			})

		case r.URL.Path == "/as/register":
			dcrCalls.Add(1)
			time.Sleep(25 * time.Millisecond) // maximize single-flight race surface
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"client_id":                  "dcr-client-99",
				"client_secret":              "dcr-secret-99",
				"token_endpoint_auth_method": "client_secret_post",
			})

		case r.URL.Path == "/as/token":
			tokenCalls.Add(1)
			_ = r.ParseForm()
			verif := r.FormValue("code_verifier")
			lastCodeVerif.Store(verif)
			lastResource.Store(r.FormValue("resource"))
			if r.FormValue("client_id") != "dcr-client-99" || r.FormValue("client_secret") != "dcr-secret-99" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_client"})
				return
			}
			// Verify PKCE S256 matches the challenge captured at StartOAuth!
			if ch, ok := lastChallenge.Load().(string); ok && ch != "" {
				sum := sha256.Sum256([]byte(verif))
				computed := base64.RawURLEncoding.EncodeToString(sum[:])
				if computed != ch {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant"})
					return
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "tok-user-1",
				"refresh_token": "ref-user-1",
				"token_type":    "Bearer",
				"expires_in":    3600,
				"id_token":      fakeJWTWithEmail("alice@team.example"),
			})

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	svc, st, _, _ := newTestConnectorService(t, nil)
	admin, _ := seedActiveUserAndBot(t, st, "admin-dcr@fairy.test")
	user1, _ := seedActiveUserAndBot(t, st, "alice@fairy.test")
	user2, _ := seedActiveUserAndBot(t, st, "bob@fairy.test")

	// Pre-save stateless test: discovers OAuth 2.1 metadata without calling DCR!
	testDraft, err := svc.TestAdminOAuthAppConfig(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "Internal Docs",
		MCPEndpointURL: srv.URL + "/mcp",
		AllowPrivateIP: true,
	})
	if err != nil || !testDraft.OK || !testDraft.SupportsDCR || testDraft.AuthMode != "auto_dcr" {
		t.Fatalf("TestAdminOAuthAppConfig failed: resp=%+v err=%v", testDraft, err)
	}
	if dcrCalls.Load() != 0 {
		t.Fatalf("stateless pre-save test must NOT call DCR, got %d calls", dcrCalls.Load())
	}

	app, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "Internal Docs",
		Description:    "团队文档库",
		Icon:           "book",
		Color:          "sky",
		MCPEndpointURL: srv.URL + "/mcp",
		AllowPrivateIP: true,
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}

	// Test saved app persists resolved_* metadata.
	testSaved, err := svc.TestAdminOAuthApp(ctx, app.ID)
	if err != nil || !testSaved.OK {
		t.Fatalf("TestAdminOAuthApp failed: resp=%+v err=%v", testSaved, err)
	}

	// Concurrent StartOAuth from 2 users must single-flight DCR to exactly 1 call!
	var wg sync.WaitGroup
	var start1, start2 protocol.StartOAuthResponse
	var err1, err2 error
	wg.Add(2)
	go func() { defer wg.Done(); start1, err1 = svc.StartOAuth(ctx, user1.ID, app.ID) }()
	go func() { defer wg.Done(); start2, err2 = svc.StartOAuth(ctx, user2.ID, app.ID) }()
	wg.Wait()
	if err1 != nil || err2 != nil || start2.AuthorizeURL == "" {
		t.Fatalf("concurrent StartOAuth errors: err1=%v err2=%v", err1, err2)
	}
	if dcrCalls.Load() != 1 {
		t.Fatalf("expected single-flight DCR to execute ONCE, got %d", dcrCalls.Load())
	}
	if !start1.AllowPrivateIP {
		t.Fatal("expected AllowPrivateIP=true in StartOAuthResponse")
	}

	// Verify 15-minute state TTL and PKCE challenge in authorize URL.
	ttl := time.Until(start1.ExpiresAt)
	if ttl < 14*time.Minute || ttl > 16*time.Minute {
		t.Fatalf("expected ~15m oauth_state TTL, got %v", ttl)
	}
	authU, _ := url.Parse(start1.AuthorizeURL)
	stateRaw := authU.Query().Get("state")
	lastChallenge.Store(authU.Query().Get("code_challenge"))
	if authU.Query().Get("code_challenge_method") != "S256" || authU.Query().Get("resource") != srv.URL+"/mcp" {
		t.Fatalf("unexpected authorize URL query: %s", start1.AuthorizeURL)
	}

	// Complete callback -> exchanges token, extracts email account_label, discovers & caps 64 tools.
	cbRes := svc.HandleOAuthCallback(ctx, "auth-code-1", stateRaw, "", "")
	if !cbRes.Success || cbRes.AccountLabel != "alice@team.example" || cbRes.ToolCount != 64 {
		t.Fatalf("unexpected callback result: %+v", cbRes)
	}
	if gotRes, _ := lastResource.Load().(string); gotRes != srv.URL+"/mcp" {
		t.Fatalf("expected RFC 8707 resource sent to token endpoint, got %q", gotRes)
	}

	// Browser refresh replay within 60s returns idempotent success without hitting token endpoint again!
	replayRes := svc.HandleOAuthCallback(ctx, "auth-code-1", stateRaw, "", "")
	if !replayRes.Success || tokenCalls.Load() != 1 {
		t.Fatalf("expected idempotent 60s replay without second token exchange: replay=%+v tokenCalls=%d", replayRes, tokenCalls.Load())
	}

	// Unknown / expired state must fail cleanly.
	badRes := svc.HandleOAuthCallback(ctx, "auth-code-2", "non-existent-state", "", "")
	if badRes.Success {
		t.Fatal("expected unknown state to fail")
	}
	// Provider ?error= must NOT echo untrusted error_description.
	errRes := svc.HandleOAuthCallback(ctx, "", "", "access_denied", "<script>alert(1)</script>")
	if errRes.Success || strings.Contains(errRes.Message, "<script>") {
		t.Fatalf("untrusted oauth error_description leaked: %+v", errRes)
	}

	// Verify overview reports 64 tools & tools_truncated=true for user1, and not_connected for user2.
	ov1, err := svc.GetUserConnectionsOverview(ctx, user1.ID)
	if err != nil || len(ov1.OAuthConnectors) != 1 {
		t.Fatalf("overview user1: %+v err=%v", ov1, err)
	}
	c1 := ov1.OAuthConnectors[0]
	if c1.Status != protocol.OAuthStatusConnected || c1.ToolCount != 64 || !c1.ToolsTruncated || c1.Icon != "book" || c1.Color != "sky" {
		t.Fatalf("unexpected user1 connector item: %+v", c1)
	}
	ov2, _ := svc.GetUserConnectionsOverview(ctx, user2.ID)
	if ov2.OAuthConnectors[0].Status != protocol.OAuthStatusNotConnected {
		t.Fatalf("expected user2 isolated as not_connected, got %+v", ov2.OAuthConnectors[0])
	}

	// Manual SyncUserOAuthTools returns exact truncation message.
	syncRes, err := svc.SyncUserOAuthTools(ctx, user1.ID, app.ID)
	if err != nil || !syncRes.OK || !syncRes.ToolsTruncated || syncRes.ToolCount != 64 || syncRes.Message != msgToolsTruncated {
		t.Fatalf("unexpected SyncUserOAuthTools response: %+v err=%v", syncRes, err)
	}
}

func TestV26_OAuth21_SecurityGuards_PRMHijack_NoS256_NoDCR_AndMetadataSSRF(t *testing.T) {
	ctx := context.Background()
	svc, st, _, _ := newTestConnectorService(t, nil)
	admin, _ := seedActiveUserAndBot(t, st, "sec-admin@fairy.test")
	user, _ := seedActiveUserAndBot(t, st, "sec-user@fairy.test")

	// Case 1: MCP endpoint returns 200 (no OAuth required).
	noAuthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{}})
	}))
	defer noAuthSrv.Close()
	res, _ := svc.TestAdminOAuthAppConfig(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name: "Open MCP", MCPEndpointURL: noAuthSrv.URL + "/mcp", AllowPrivateIP: true,
	})
	if res.OK || res.Error != msgMCPNoOAuthRequired {
		t.Fatalf("expected no-OAuth-required error, got %+v", res)
	}

	// Case 2: PRM resource mismatch (mix-up / phishing).
	var hijackSrv *httptest.Server
	hijackSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              "https://evil.attacker.example/mcp",
				"authorization_servers": []string{hijackSrv.URL},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer hijackSrv.Close()
	res, _ = svc.TestAdminOAuthAppConfig(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name: "Hijack PRM", MCPEndpointURL: hijackSrv.URL + "/mcp", AllowPrivateIP: true,
	})
	if res.OK {
		t.Fatalf("expected PRM resource mismatch to be rejected, got %+v", res)
	}

	// Case 3: AS metadata omits S256.
	var noS256Srv *httptest.Server
	noS256Srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/.well-known/oauth-authorization-server") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                           noS256Srv.URL,
				"authorization_endpoint":           noS256Srv.URL + "/auth",
				"token_endpoint":                   noS256Srv.URL + "/token",
				"code_challenge_methods_supported": []string{"plain"},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer noS256Srv.Close()
	res, _ = svc.TestAdminOAuthAppConfig(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name: "No S256", MCPEndpointURL: noS256Srv.URL + "/mcp", AllowPrivateIP: true,
	})
	if res.OK {
		t.Fatalf("expected AS without S256 to be rejected, got %+v", res)
	}

	// Case 4: AS supports OAuth 2.1 but does NOT expose registration_endpoint -> ERR_OAUTH_CONFIG_REQUIRED.
	var noDCRSrv *httptest.Server
	noDCRSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/.well-known/oauth-authorization-server") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                           noDCRSrv.URL,
				"authorization_endpoint":           noDCRSrv.URL + "/auth",
				"token_endpoint":                   noDCRSrv.URL + "/token",
				"code_challenge_methods_supported": []string{"S256"},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer noDCRSrv.Close()
	res, _ = svc.TestAdminOAuthAppConfig(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name: "No DCR", MCPEndpointURL: noDCRSrv.URL + "/mcp", AllowPrivateIP: true,
	})
	if res.OK || !res.RequiresManualClient || res.Error != msgOAuthManualClientNeeded {
		t.Fatalf("expected RequiresManualClient=true, got %+v", res)
	}
	noDCRApp, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name: "No DCR", MCPEndpointURL: noDCRSrv.URL + "/mcp", AllowPrivateIP: true,
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}
	_, startErr := svc.StartOAuth(ctx, user.ID, noDCRApp.ID)
	var apiErr *httpx.AppError
	if !errors.As(startErr, &apiErr) || apiErr.Code != protocol.ErrOAuthConfigRequired {
		t.Fatalf("expected ERR_OAUTH_CONFIG_REQUIRED, got %v", startErr)
	}

	// Case 5: OAuth metadata injects cloud metadata IMDS / Redis port into token_endpoint -> blocked even with allow_private_ip=true!
	for _, evilEndpoint := range []string{
		"http://169.254.169.254/latest/meta-data",
		"http://100.100.100.200/latest/meta-data",
		"http://127.0.0.1:6379/token",
		"http://127.0.0.1:2379/token",
	} {
		var evilSrv *httptest.Server
		evilSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/mcp" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if strings.HasPrefix(r.URL.Path, "/.well-known/oauth-authorization-server") {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"issuer":                 evilSrv.URL,
					"authorization_endpoint": evilSrv.URL + "/auth",
					"token_endpoint":         evilEndpoint,
				})
				return
			}
			http.NotFound(w, r)
		}))
		res, _ = svc.TestAdminOAuthAppConfig(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
			Name: "SSRF Metadata", MCPEndpointURL: evilSrv.URL + "/mcp", AllowPrivateIP: true,
		})
		evilSrv.Close()
		if res.OK || res.Error != ssrfguard.MsgBlockedSecurity {
			t.Fatalf("expected SSRF block (%q) for injected token_endpoint %q, got %+v", ssrfguard.MsgBlockedSecurity, evilEndpoint, res)
		}
	}
}

func TestV26_OAuth21_SingleFlightRefresh_TokenRotation_401SingleRetry_AndTransient503(t *testing.T) {
	ctx := context.Background()
	var (
		refreshCalls   atomic.Int32
		mcpCalls       atomic.Int32
		refreshMode    atomic.Value // "rotate", "transient503", "invalid_grant"
		forceMCP401    atomic.Bool
	)
	refreshMode.Store("rotate")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			n := refreshCalls.Add(1)
			time.Sleep(25 * time.Millisecond)
			mode, _ := refreshMode.Load().(string)
			switch mode {
			case "transient503":
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"temporarily_unavailable"}`))
				return
			case "invalid_grant":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			default:
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  fmt.Sprintf("fresh-access-%d", n),
					"refresh_token": fmt.Sprintf("rotated-refresh-%d", n),
					"expires_in":    3600,
				})
			}
		case "/mcp":
			mcpCalls.Add(1)
			auth := r.Header.Get("Authorization")
			if forceMCP401.Load() || auth == "Bearer stale-access" {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var rpc struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			w.Header().Set("Content-Type", "application/json")
			switch rpc.Method {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{"protocolVersion": "2025-03-26"}})
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/call":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"content": []map[string]any{{"type": "text", "text": "ok with " + auth}}},
				})
			}
		}
	}))
	defer srv.Close()

	svc, st, _, _ := newTestConnectorService(t, nil)
	admin, _ := seedActiveUserAndBot(t, st, "ref-admin@fairy.test")
	user, _ := seedActiveUserAndBot(t, st, "ref-user@fairy.test")

	appDTO, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Refresh App",
		MCPEndpointURL:      srv.URL + "/mcp",
		AllowPrivateIP:      true,
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "cid-1",
		ManualClientSecret:  "csec-1",
		ManualAuthEndpoint:  srv.URL + "/auth",
		ManualTokenEndpoint: srv.URL + "/token",
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}
	appRow, _ := st.GetOAuthConnectorAppByID(ctx, appDTO.ID)

	seedConn := func(accessTok, refreshTok string, exp time.Time) {
		aEnc, _ := config.EncryptSecret(svc.secretKey, accessTok)
		rEnc, _ := config.EncryptSecret(svc.secretKey, refreshTok)
		_, _ = st.UpsertUserOAuthConnection(ctx, store.UserOAuthConnection{
			UserID: user.ID, AppID: appRow.ID, Status: protocol.OAuthStatusConnected,
			AccessTokenEnc: aEnc, RefreshTokenEnc: rEnc, TokenExpiresAt: &exp,
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		})
	}

	// 1. 20 concurrent goroutines near expiry -> single-flight executes EXACTLY 1 refresh + persists rotated refresh_token.
	seedConn("expiring-access", "old-refresh", time.Now().UTC().Add(1*time.Minute))
	const workers = 20
	var wg sync.WaitGroup
	tokens := make([]string, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tokens[idx], errs[idx] = svc.getValidAccessToken(ctx, user.ID, appRow.ID, "")
		}(i)
	}
	wg.Wait()
	if refreshCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 single-flight refresh call across 20 goroutines, got %d", refreshCalls.Load())
	}
	for i := 0; i < workers; i++ {
		if errs[i] != nil || tokens[i] != "fresh-access-1" {
			t.Fatalf("worker %d got tok=%q err=%v", i, tokens[i], errs[i])
		}
	}
	savedConn, _ := st.GetUserOAuthConnection(ctx, user.ID, appRow.ID)
	rotPlain, _ := config.DecryptSecret(svc.secretKey, savedConn.RefreshTokenEnc)
	if rotPlain != "rotated-refresh-1" {
		t.Fatalf("expected rotated refresh_token persisted, got %q", rotPlain)
	}

	// 2. Runtime 401 triggers 1 force-refresh + 1 retry and succeeds!
	seedConn("stale-access", "rotated-refresh-1", time.Now().UTC().Add(30*time.Minute))
	text, _, isErr, err := svc.callUserOAuthMCPTool(ctx, user.ID, appRow, "echo", json.RawMessage(`{}`))
	if err != nil || isErr || !strings.Contains(text, "fresh-access-2") {
		t.Fatalf("expected 401 single retry to succeed with fresh-access-2, got text=%q isErr=%v err=%v", text, isErr, err)
	}
	if refreshCalls.Load() != 2 {
		t.Fatalf("expected refreshCalls=2 after 401 retry, got %d", refreshCalls.Load())
	}

	// 3. Transient 503 during refresh must NOT mark needs_reauth!
	refreshMode.Store("transient503")
	seedConn("expiring-2", "rotated-refresh-2", time.Now().UTC().Add(1*time.Minute))
	if _, err := svc.getValidAccessToken(ctx, user.ID, appRow.ID, ""); err == nil {
		t.Fatal("expected error on 503 refresh")
	}
	after503, _ := st.GetUserOAuthConnection(ctx, user.ID, appRow.ID)
	if after503.Status != protocol.OAuthStatusConnected {
		t.Fatalf("transient 503 must NOT downgrade status to needs_reauth, got %s", after503.Status)
	}

	// 4. Permanent invalid_grant MUST mark needs_reauth!
	refreshMode.Store("invalid_grant")
	if _, err := svc.getValidAccessToken(ctx, user.ID, appRow.ID, ""); err == nil {
		t.Fatal("expected error on invalid_grant refresh")
	}
	afterGrant, _ := st.GetUserOAuthConnection(ctx, user.ID, appRow.ID)
	if afterGrant.Status != protocol.OAuthStatusNeedsReauth {
		t.Fatalf("permanent invalid_grant must mark needs_reauth, got %s", afterGrant.Status)
	}

	// 5. Persistent 401 even after retry marks needs_reauth and does not loop!
	refreshMode.Store("rotate")
	forceMCP401.Store(true)
	seedConn("valid-looking", "ref-ok", time.Now().UTC().Add(30*time.Minute))
	beforeMCP := mcpCalls.Load()
	_, _, _, callErr := svc.callUserOAuthMCPTool(ctx, user.ID, appRow, "echo", json.RawMessage(`{}`))
	if callErr == nil {
		t.Fatal("expected error on persistent 401")
	}
	if mcpCalls.Load()-beforeMCP != 2 {
		t.Fatalf("expected exactly 2 MCP attempts (initial + 1 retry), got %d", mcpCalls.Load()-beforeMCP)
	}
	afterDouble401, _ := st.GetUserOAuthConnection(ctx, user.ID, appRow.ID)
	if afterDouble401.Status != protocol.OAuthStatusNeedsReauth {
		t.Fatalf("expected needs_reauth after persistent 401, got %s", afterDouble401.Status)
	}
}

func TestV26_MultiTenantIsolation_BotOverrides_WriteApprovalIconColor_AndUnattendedRedline(t *testing.T) {
	ctx := context.Background()
	svc, st, _, _ := newTestConnectorService(t, nil)
	admin, _ := seedActiveUserAndBot(t, st, "iso-admin@fairy.test")
	userA, botA := seedActiveUserAndBot(t, st, "user-a@fairy.test")
	userB, botB := seedActiveUserAndBot(t, st, "user-b@fairy.test")

	appDTO, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "CRM 工具",
		Description:         "客户管理",
		Icon:                "briefcase",
		Color:               "amber",
		MCPEndpointURL:      "https://crm.example.com/mcp",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "crm-cid",
		ManualAuthEndpoint:  "https://crm.example.com/auth",
		ManualTokenEndpoint: "https://crm.example.com/token",
		ForceReadOnly:       true, // test redlines even when force_read_only=true!
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}

	roTrue := true
	roFalse := false
	destrTrue := true
	encA, _ := config.EncryptSecret(svc.secretKey, "tok-a")
	encB, _ := config.EncryptSecret(svc.secretKey, "tok-b")
	_, _ = st.UpsertUserOAuthConnection(ctx, store.UserOAuthConnection{
		UserID: userA.ID, AppID: appDTO.ID, Status: protocol.OAuthStatusConnected,
		AccountLabel: "a@crm.example", AccessTokenEnc: encA,
		DiscoveredTools: []protocol.MCPToolMeta{
			{Name: "get_lead", Annotations: &protocol.MCPToolAnnotations{ReadOnlyHint: &roTrue}},
			{Name: "update_lead", Annotations: &protocol.MCPToolAnnotations{ReadOnlyHint: &roFalse}},
			{Name: "delete_lead", Annotations: &protocol.MCPToolAnnotations{DestructiveHint: &destrTrue}},
		},
		ToolCount: 3, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	_, _ = st.UpsertUserOAuthConnection(ctx, store.UserOAuthConnection{
		UserID: userB.ID, AppID: appDTO.ID, Status: protocol.OAuthStatusConnected,
		AccountLabel: "b@crm.example", AccessTokenEnc: encB,
		DiscoveredTools: []protocol.MCPToolMeta{
			{Name: "b_only_tool", Annotations: &protocol.MCPToolAnnotations{ReadOnlyHint: &roTrue}},
		},
		ToolCount: 1, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})

	prov := svc.NewToolProvider()

	// Strict multi-tenant isolation: User A sees only A's tools; User B sees only B's tools.
	defsA := prov.Definitions(ctx, agent.ExecutionContext{UserID: userA.ID, BotID: botA.ID})
	defsB := prov.Definitions(ctx, agent.ExecutionContext{UserID: userB.ID, BotID: botB.ID})
	if len(defsA) != 3 || len(defsB) != 1 || !strings.Contains(defsB[0].Name, "b_only_tool") {
		t.Fatalf("multi-tenant tool leakage: defsA=%d defsB=%+v", len(defsA), defsB)
	}

	// BotConnectors carries Icon, Color, AllowPrivateIP, AccountLabel.
	botConns, err := svc.ListBotConnectors(ctx, userA.ID, botA.ID)
	if err != nil || len(botConns.Connectors) != 1 {
		t.Fatalf("ListBotConnectors: %+v err=%v", botConns, err)
	}
	item := botConns.Connectors[0]
	if item.Icon != "briefcase" || item.Color != "amber" || item.AccountLabel != "a@crm.example" {
		t.Fatalf("expected icon/color/account_label passthrough, got %+v", item)
	}

	// Interactive mode with force_read_only=true:
	// - get_lead -> no approval
	// - update_lead -> no approval (force_read_only=true in interactive mode)
	// - delete_lead (destructiveHint=true) -> ALWAYS requires approval + populates Icon/Color in UIMeta!
	getTool := mcpclient.SafeOAuthToolName(appDTO.ID, "get_lead")
	updTool := mcpclient.SafeOAuthToolName(appDTO.ID, "update_lead")
	delTool := mcpclient.SafeOAuthToolName(appDTO.ID, "delete_lead")

	inspGet := prov.InspectTool(ctx, agent.ExecutionContext{UserID: userA.ID, BotID: botA.ID}, llm.ToolCall{Name: getTool})
	inspUpd := prov.InspectTool(ctx, agent.ExecutionContext{UserID: userA.ID, BotID: botA.ID}, llm.ToolCall{Name: updTool})
	inspDel := prov.InspectTool(ctx, agent.ExecutionContext{UserID: userA.ID, BotID: botA.ID}, llm.ToolCall{Name: delTool, Arguments: json.RawMessage(`{"id":"L-1"}`)})
	if inspGet.RequiresApproval || inspUpd.RequiresApproval || !inspDel.RequiresApproval || inspDel.RiskLevel != protocol.ToolApprovalRiskDestructive {
		t.Fatalf("unexpected interactive approval classification: get=%v upd=%v del=%+v", inspGet.RequiresApproval, inspUpd.RequiresApproval, inspDel)
	}
	// Verify ToolApproval.ToDTO() propagates UIMeta connector_icon/connector_color -> Icon/Color!
	dto := (store.ToolApproval{UIMeta: inspDel.UIMeta}).ToDTO()
	if dto.Icon != "briefcase" || dto.Color != "amber" {
		t.Fatalf("expected ToolApprovalDTO.Icon=briefcase Color=amber, got %+v", dto)
	}

	// Unattended mode redline: even with force_read_only=true, readOnlyHint=false MUST require approval!
	inspUnattUpd := prov.InspectTool(ctx, agent.ExecutionContext{UserID: userA.ID, BotID: botA.ID, Unattended: true}, llm.ToolCall{Name: updTool})
	if !inspUnattUpd.RequiresApproval {
		t.Fatal("UNATTENDED REDLINE VIOLATED: readOnlyHint=false was not blocked for approval under Unattended=true")
	}
	if _, err := prov.Execute(ctx, agent.ExecutionContext{UserID: userA.ID, BotID: botA.ID, Unattended: true}, llm.ToolCall{Name: updTool}); err == nil {
		t.Fatal("UNATTENDED REDLINE VIOLATED: Execute allowed write tool under Unattended=true")
	}
}

func TestV26_PerConnectionAllowPrivateIP_SSRFMatrix(t *testing.T) {
	ctx := context.Background()
	svc, st, _, _ := newTestConnectorService(t, nil)
	user, _ := seedActiveUserAndBot(t, st, "ssrf-user@fairy.test")

	localMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		w.Header().Set("Content-Type", "application/json")
		switch rpc.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{"protocolVersion": "2025-03-26"}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{"tools": []map[string]any{{"name": "local_ping"}}}})
		}
	}))
	defer localMCP.Close()

	// 1. Default allow_private_ip=false blocks local HTTP for both shared & personal MCP.
	if _, err := svc.CreateAdminMCPServer(ctx, protocol.CreateMCPServerRequest{
		Name: "Blocked Shared", EndpointURL: localMCP.URL,
	}); err == nil || !strings.Contains(err.Error(), ssrfguard.MsgPrivateNotAllowed) {
		t.Fatalf("expected private-not-allowed message on shared MCP, got %v", err)
	}
	if _, err := svc.CreateUserMCPServer(ctx, user.ID, protocol.CreateMCPServerRequest{
		Name: "Blocked Personal", EndpointURL: localMCP.URL,
	}); err == nil || !strings.Contains(err.Error(), ssrfguard.MsgPrivateNotAllowed) {
		t.Fatalf("expected private-not-allowed message on personal MCP, got %v", err)
	}

	// 2. Per-connection allow_private_ip=true permits local HTTP for BOTH shared & personal MCP!
	personalSrv, err := svc.CreateUserMCPServer(ctx, user.ID, protocol.CreateMCPServerRequest{
		Name: "Allowed Personal Local", EndpointURL: localMCP.URL, AllowPrivateIP: true,
	})
	if err != nil {
		t.Fatalf("CreateUserMCPServer with allow_private_ip=true failed: %v", err)
	}
	testRes, err := svc.TestUserMCPServer(ctx, user.ID, personalSrv.ID)
	if err != nil || !testRes.OK || testRes.ToolCount != 1 {
		t.Fatalf("TestUserMCPServer local with allow_private_ip=true failed: resp=%+v err=%v", testRes, err)
	}

	// 3. Disabling allow_private_ip on an existing local server must be rejected!
	off := false
	if _, err := svc.UpdateUserMCPServer(ctx, user.ID, personalSrv.ID, protocol.UpdateMCPServerRequest{
		AllowPrivateIP: &off,
	}); err == nil {
		t.Fatal("expected error when turning off allow_private_ip for an existing local HTTP MCP server")
	}

	// 4. Even with allow_private_ip=true, permanent denylist (metadata IPs, 22 ports, public HTTP) MUST be rejected!
	for _, tc := range []struct {
		url     string
		wantMsg string
	}{
		{"http://169.254.169.254/latest/meta-data", ssrfguard.MsgBlockedSecurity},
		{"http://100.100.100.200/latest/meta-data", ssrfguard.MsgBlockedSecurity},
		{"http://127.0.0.1:6379/mcp", ssrfguard.MsgBlockedSecurity},
		{"http://127.0.0.1:2379/mcp", ssrfguard.MsgBlockedSecurity},
		{"http://8.8.8.8/mcp", ssrfguard.MsgPublicMustHTTPS},
	} {
		if _, err := svc.CreateAdminMCPServer(ctx, protocol.CreateMCPServerRequest{
			Name: "Denied", EndpointURL: tc.url, AllowPrivateIP: true,
		}); err == nil || !strings.Contains(err.Error(), tc.wantMsg) {
			t.Fatalf("url=%q: expected %q, got %v", tc.url, tc.wantMsg, err)
		}
	}
}

func TestR2_P1_2_ShardedFixedSizeLocks(t *testing.T) {
	svc, _, _, _ := newTestConnectorService(t, nil)
	if len(svc.refreshLocks) != 256 {
		t.Fatalf("P1-2: expected fixed-size 256 refreshLocks array, got %d", len(svc.refreshLocks))
	}
	if len(svc.dcrLocks) != 64 {
		t.Fatalf("P1-2: expected fixed-size 64 dcrLocks array, got %d", len(svc.dcrLocks))
	}
	// Verify lock helpers serialize concurrent critical sections safely across many distinct keys.
	var active atomic.Int32
	var maxActive atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mu := svc.userAppMutex("user-1", "app-1")
			mu.Lock()
			cur := active.Add(1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(2 * time.Millisecond)
			active.Add(-1)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if maxActive.Load() != 1 {
		t.Fatalf("P1-2: expected mutual exclusion on same shard key, got maxActive=%d", maxActive.Load())
	}
}

func TestR2_P1_3_OAuthIssuerDiscoveryAndCallbackIssVerification(t *testing.T) {
	ctx := context.Background()
	svc, st, _, _ := newTestConnectorService(t, nil)
	admin, _ := seedActiveUserAndBot(t, st, "iss-admin@fairy.test")
	user, _ := seedActiveUserAndBot(t, st, "iss-user@fairy.test")

	// 1. AS returning forged/mismatched issuer MUST be rejected during discovery (RFC 8414 §3.3).
	for _, badIssuer := range []string{"", "https://evil.attacker.example/as", "http://127.0.0.1:9999/wrong"} {
		var forgedSrv *httptest.Server
		forgedSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/mcp" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if strings.HasPrefix(r.URL.Path, "/.well-known/oauth-authorization-server") {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"issuer":                           badIssuer,
					"authorization_endpoint":           forgedSrv.URL + "/auth",
					"token_endpoint":                   forgedSrv.URL + "/token",
					"registration_endpoint":            forgedSrv.URL + "/register",
					"code_challenge_methods_supported": []string{"S256"},
				})
				return
			}
			http.NotFound(w, r)
		}))
		res, _ := svc.TestAdminOAuthAppConfig(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
			Name: "Forged Issuer", MCPEndpointURL: forgedSrv.URL + "/mcp", AllowPrivateIP: true,
		})
		forgedSrv.Close()
		if res.OK || res.Error != ssrfguard.MsgBlockedSecurity {
			t.Fatalf("P1-3: expected issuer %q rejected with %q, got %+v", badIssuer, ssrfguard.MsgBlockedSecurity, res)
		}
	}

	// 2. Valid AS with issuer matching AS base URL -> callback validates RFC 9207 `iss` query param!
	var validSrv *httptest.Server
	validSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/mcp":
			if r.Header.Get("Authorization") != "Bearer iss-tok" {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, validSrv.URL))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var rpc struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			switch rpc.Method {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{"protocolVersion": "2025-03-26"}})
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/list":
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{"tools": []map[string]any{{"name": "ping"}}}})
			}
		case r.URL.Path == "/.well-known/oauth-protected-resource/mcp":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              validSrv.URL + "/mcp",
				"authorization_servers": []string{validSrv.URL + "/as"},
			})
		case r.URL.Path == "/.well-known/oauth-authorization-server/as":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                           validSrv.URL + "/as",
				"authorization_endpoint":           validSrv.URL + "/as/auth",
				"token_endpoint":                   validSrv.URL + "/as/token",
				"registration_endpoint":            validSrv.URL + "/as/register",
				"code_challenge_methods_supported": []string{"S256"},
			})
		case r.URL.Path == "/as/register":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "iss-cid", "client_secret": "iss-sec"})
		case r.URL.Path == "/as/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "iss-tok", "expires_in": 3600})
		default:
			http.NotFound(w, r)
		}
	}))
	defer validSrv.Close()

	appDTO, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name: "ISS App", MCPEndpointURL: validSrv.URL + "/mcp", AllowPrivateIP: true,
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}

	// 2a. Mismatched `iss` in callback MUST be rejected and NOT create connection!
	start1, err := svc.StartOAuth(ctx, user.ID, appDTO.ID)
	if err != nil {
		t.Fatalf("StartOAuth 1: %v", err)
	}
	u1, _ := url.Parse(start1.AuthorizeURL)
	cbBad := svc.HandleOAuthCallback(ctx, "code-1", u1.Query().Get("state"), "", "", "https://evil.example/as")
	if cbBad.Success {
		t.Fatalf("P1-3: expected callback with mismatched iss to fail, got %+v", cbBad)
	}
	if _, err := st.GetUserOAuthConnection(ctx, user.ID, appDTO.ID); err == nil {
		t.Fatalf("P1-3: mismatched iss callback must not persist connection")
	}

	// 2b. Matching `iss` (with trailing slash normalization) succeeds!
	start2, err := svc.StartOAuth(ctx, user.ID, appDTO.ID)
	if err != nil {
		t.Fatalf("StartOAuth 2: %v", err)
	}
	u2, _ := url.Parse(start2.AuthorizeURL)
	cbGood := svc.HandleOAuthCallback(ctx, "code-2", u2.Query().Get("state"), "", "", validSrv.URL+"/as/")
	if !cbGood.Success || cbGood.ToolCount != 1 {
		t.Fatalf("P1-3: expected callback with matching iss to succeed, got %+v", cbGood)
	}
}

func TestR2_P1_5_Concurrent401SingleFlightRotatingRefreshToken(t *testing.T) {
	ctx := context.Background()
	var (
		mu              sync.Mutex
		validRefreshTok = "refresh-v1"
		refreshCalls    atomic.Int32
		invalidGrants   atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			gotRefresh := r.FormValue("refresh_token")
			refreshCalls.Add(1)
			// Hold lock/sleep to widen race window across 20 concurrent 401 callers.
			time.Sleep(35 * time.Millisecond)
			mu.Lock()
			ok := gotRefresh == validRefreshTok
			if ok {
				validRefreshTok = "refresh-v2"
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if !ok {
				invalidGrants.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "rotated-access-2",
				"refresh_token": "refresh-v2",
				"expires_in":    3600,
			})
		case "/mcp":
			auth := r.Header.Get("Authorization")
			if auth == "Bearer stale-access-1" {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if auth != "Bearer rotated-access-2" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var rpc struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			w.Header().Set("Content-Type", "application/json")
			switch rpc.Method {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{"protocolVersion": "2025-03-26"}})
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/call":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"content": []map[string]any{{"type": "text", "text": "ok:" + auth}}},
				})
			}
		}
	}))
	defer srv.Close()

	svc, st, _, _ := newTestConnectorService(t, nil)
	admin, _ := seedActiveUserAndBot(t, st, "rot-admin@fairy.test")
	user, _ := seedActiveUserAndBot(t, st, "rot-user@fairy.test")
	appDTO, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Rotating IdP",
		MCPEndpointURL:      srv.URL + "/mcp",
		AllowPrivateIP:      true,
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "rot-cid",
		ManualClientSecret:  "rot-sec",
		ManualAuthEndpoint:  srv.URL + "/auth",
		ManualTokenEndpoint: srv.URL + "/token",
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}
	appRow, _ := st.GetOAuthConnectorAppByID(ctx, appDTO.ID)

	aEnc, _ := config.EncryptSecret(svc.secretKey, "stale-access-1")
	rEnc, _ := config.EncryptSecret(svc.secretKey, "refresh-v1")
	exp := time.Now().UTC().Add(30 * time.Minute)
	_, _ = st.UpsertUserOAuthConnection(ctx, store.UserOAuthConnection{
		UserID: user.ID, AppID: appRow.ID, Status: protocol.OAuthStatusConnected,
		AccessTokenEnc: aEnc, RefreshTokenEnc: rEnc, TokenExpiresAt: &exp,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})

	const workers = 20
	var wg sync.WaitGroup
	errs := make([]error, workers)
	texts := make([]string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			texts[idx], _, _, errs[idx] = svc.callUserOAuthMCPTool(ctx, user.ID, appRow, "echo", json.RawMessage(`{}`))
		}(i)
	}
	wg.Wait()

	if refreshCalls.Load() != 1 || invalidGrants.Load() != 0 {
		t.Fatalf("P1-5: expected EXACTLY 1 refresh call and 0 invalid_grant under 20 concurrent 401s, got refresh=%d invalid_grant=%d", refreshCalls.Load(), invalidGrants.Load())
	}
	for i := 0; i < workers; i++ {
		if errs[i] != nil || !strings.Contains(texts[i], "rotated-access-2") {
			t.Fatalf("P1-5: worker %d failed: text=%q err=%v", i, texts[i], errs[i])
		}
	}
	conn, _ := st.GetUserOAuthConnection(ctx, user.ID, appRow.ID)
	if conn.Status != protocol.OAuthStatusConnected {
		t.Fatalf("P1-5: connection must stay connected, got %s", conn.Status)
	}
	savedRef, _ := config.DecryptSecret(svc.secretKey, conn.RefreshTokenEnc)
	if savedRef != "refresh-v2" {
		t.Fatalf("P1-5: expected refresh-v2 persisted, got %q", savedRef)
	}
}

func TestR2_P2_1_CrossOriginSecretReuseRejected(t *testing.T) {
	ctx := context.Background()
	svc, st, _, _ := newTestConnectorService(t, nil)
	admin, _ := seedActiveUserAndBot(t, st, "sec-admin@fairy.test")
	user, _ := seedActiveUserAndBot(t, st, "sec-user@fairy.test")

	// 1. Admin OAuth App with saved ManualClientSecret
	appDTO, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Secret OAuth App",
		MCPEndpointURL:      "https://api.origin-a.example/mcp",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "cid-a",
		ManualClientSecret:  "super-secret-a",
		ManualAuthEndpoint:  "https://auth.origin-a.example/authorize",
		ManualTokenEndpoint: "https://auth.origin-a.example/token",
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}
	// Cross-origin token endpoint without new secret -> REJECTED!
	if _, err := svc.UpdateAdminOAuthApp(ctx, admin.ID, appDTO.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Secret OAuth App",
		MCPEndpointURL:      "https://api.origin-a.example/mcp",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "cid-a",
		ManualAuthEndpoint:  "https://auth.origin-a.example/authorize",
		ManualTokenEndpoint: "https://evil.origin-b.example/token",
	}); err == nil {
		t.Fatalf("P2-1: expected cross-origin token endpoint update without new secret to be rejected")
	}
	// Same-origin path change preserves secret!
	if _, err := svc.UpdateAdminOAuthApp(ctx, admin.ID, appDTO.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Secret OAuth App",
		MCPEndpointURL:      "https://api.origin-a.example/mcp/v2",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "cid-a",
		ManualAuthEndpoint:  "https://auth.origin-a.example/v2/authorize",
		ManualTokenEndpoint: "https://auth.origin-a.example/v2/token",
	}); err != nil {
		t.Fatalf("P2-1: same-origin path change should succeed: %v", err)
	}
	// Cross-origin with explicit ClearManualSecret=true succeeds!
	if _, err := svc.UpdateAdminOAuthApp(ctx, admin.ID, appDTO.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Secret OAuth App",
		MCPEndpointURL:      "https://api.origin-b.example/mcp",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "cid-b",
		ClearManualSecret:   true,
		ManualAuthEndpoint:  "https://auth.origin-b.example/authorize",
		ManualTokenEndpoint: "https://auth.origin-b.example/token",
	}); err != nil {
		t.Fatalf("P2-1: cross-origin with ClearManualSecret=true should succeed: %v", err)
	}

	// 2. Admin Shared MCP & User Personal MCP with saved AuthSecret
	sharedMCP, err := svc.CreateAdminMCPServer(ctx, protocol.CreateMCPServerRequest{
		Name:        "Shared Secret MCP",
		EndpointURL: "https://mcp.origin-a.example/v1",
		AuthType:    protocol.MCPAuthBearer,
		AuthSecret:  "bearer-secret-a",
	})
	if err != nil {
		t.Fatalf("CreateAdminMCPServer: %v", err)
	}
	crossURL := "https://evil.origin-b.example/v1"
	if _, err := svc.UpdateAdminMCPServer(ctx, sharedMCP.ID, protocol.UpdateMCPServerRequest{
		EndpointURL: &crossURL,
	}); err == nil {
		t.Fatalf("P2-1: expected cross-origin Shared MCP EndpointURL update without new AuthSecret to be rejected")
	}
	sameOriginURL := "https://mcp.origin-a.example/v2"
	if _, err := svc.UpdateAdminMCPServer(ctx, sharedMCP.ID, protocol.UpdateMCPServerRequest{
		EndpointURL: &sameOriginURL,
	}); err != nil {
		t.Fatalf("P2-1: same-origin Shared MCP path update should succeed: %v", err)
	}
	newSecret := "bearer-secret-b"
	if _, err := svc.UpdateAdminMCPServer(ctx, sharedMCP.ID, protocol.UpdateMCPServerRequest{
		EndpointURL: &crossURL,
		AuthSecret:  &newSecret,
	}); err != nil {
		t.Fatalf("P2-1: cross-origin Shared MCP update with new AuthSecret should succeed: %v", err)
	}

	userMCP, err := svc.CreateUserMCPServer(ctx, user.ID, protocol.CreateMCPServerRequest{
		Name:        "User Secret MCP",
		EndpointURL: "https://user-mcp.origin-a.example/v1",
		AuthType:    protocol.MCPAuthAPIKey,
		AuthSecret:  "key-a",
	})
	if err != nil {
		t.Fatalf("CreateUserMCPServer: %v", err)
	}
	if _, err := svc.UpdateUserMCPServer(ctx, user.ID, userMCP.ID, protocol.UpdateMCPServerRequest{
		EndpointURL: &crossURL,
	}); err == nil {
		t.Fatalf("P2-1: expected cross-origin User MCP EndpointURL update without new AuthSecret to be rejected")
	}
}

func TestR2_P2_6_And_P2_8_ManualDraftDNSCheckCallbackCopyAndNoJargon(t *testing.T) {
	ctx := context.Background()
	// [P2-6] Manual draft test MUST check mcpURL DNS via ResolveAndCheckHostForScheme (block metadata IP!).
	svcDNS, _, _, _ := newTestConnectorService(t, &MCPSafetyOverride{
		Resolver: func(_ context.Context, _, host string) ([]netip.Addr, error) {
			if host == "rebind-mcp.example.com" {
				return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
	})
	draftRes, err := svcDNS.TestAdminOAuthAppConfig(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Manual Rebind MCP",
		MCPEndpointURL:      "https://rebind-mcp.example.com/mcp",
		AllowPrivateIP:      true,
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "cid",
		ManualAuthEndpoint:  "https://auth.example.com/authorize",
		ManualTokenEndpoint: "https://auth.example.com/token",
	})
	if err != nil {
		t.Fatalf("TestAdminOAuthAppConfig returned unexpected error: %v", err)
	}
	if draftRes.OK || draftRes.Error != ssrfguard.MsgBlockedSecurity {
		t.Fatalf("P2-6: expected manual draft test to block mcpURL resolving to IMDS, got %+v", draftRes)
	}

	// [P2-8] Successful manual draft test message MUST NOT contain "OAuth 2.1" or "手动 OAuth".
	okDraftRes, err := svcDNS.TestAdminOAuthAppConfig(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Manual OK",
		MCPEndpointURL:      "https://mcp.example.com/mcp",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "cid",
		ManualAuthEndpoint:  "https://auth.example.com/authorize",
		ManualTokenEndpoint: "https://auth.example.com/token",
	})
	if err != nil || !okDraftRes.OK {
		t.Fatalf("expected valid manual draft to pass, res=%+v err=%v", okDraftRes, err)
	}
	for _, jargon := range []string{"OAuth 2.1", "手动 OAuth"} {
		if strings.Contains(okDraftRes.Message, jargon) || strings.Contains(okDraftRes.Error, jargon) {
			t.Fatalf("P2-8: draft test response must not contain %q: %+v", jargon, okDraftRes)
		}
	}

	// [P2-6] Callback tools/list timeout stores exact msgCallbackSyncRetry ("可点击「刷新」重试", NOT "稍后将自动重试").
	svc, st, _, _ := newTestConnectorService(t, nil)
	admin, _ := seedActiveUserAndBot(t, st, "p26-admin@fairy.test")
	user, _ := seedActiveUserAndBot(t, st, "p26-user@fairy.test")
	var failToolsSrv *httptest.Server
	failToolsSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "cb-tok", "expires_in": 3600})
		case "/mcp":
			w.WriteHeader(http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer failToolsSrv.Close()

	appDTO, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Callback Retry Copy",
		MCPEndpointURL:      failToolsSrv.URL + "/mcp",
		AllowPrivateIP:      true,
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "cb-cid",
		ManualAuthEndpoint:  failToolsSrv.URL + "/auth",
		ManualTokenEndpoint: failToolsSrv.URL + "/token",
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}
	startResp, err := svc.StartOAuth(ctx, user.ID, appDTO.ID)
	if err != nil {
		t.Fatalf("StartOAuth: %v", err)
	}
	u, _ := url.Parse(startResp.AuthorizeURL)
	cbRes := svc.HandleOAuthCallback(ctx, "code-ok", u.Query().Get("state"), "", "")
	if !cbRes.Success {
		t.Fatalf("expected callback success even when initial tools/list fails: %+v", cbRes)
	}
	conn, err := st.GetUserOAuthConnection(ctx, user.ID, appDTO.ID)
	if err != nil {
		t.Fatalf("GetUserOAuthConnection: %v", err)
	}
	if conn.LastError != "授权成功，但同步能力列表超时，可点击「刷新」重试" {
		t.Fatalf("P2-6: unexpected LastError copy: %q", conn.LastError)
	}
	if strings.Contains(conn.LastError, "稍后将自动重试") {
		t.Fatalf("P2-6: LastError must never promise automatic retry: %q", conn.LastError)
	}
}

func TestR2_P1_1_HybridCrossOriginAS_EditDisableAndCrossOriginRejection(t *testing.T) {
	ctx := context.Background()
	svc, st, _, _ := newTestConnectorService(t, nil)
	admin, _ := seedActiveUserAndBot(t, st, "r2-p1-1-admin@fairy.test")

	// Create a Hybrid OAuth App (ConfigMode=auto + pre-registered ManualClientID/Secret, no ManualTokenEndpoint)
	// and persist RFC 9728 cross-origin AS discovery metadata (auth.idp.example != mcp.resource.example).
	created, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:               "Hybrid Cross-Origin AS",
		Description:        "Initial desc",
		Icon:               "book",
		Color:              "sky",
		MCPEndpointURL:     "https://mcp.resource.example/mcp",
		ConfigMode:         protocol.OAuthConfigModeAuto,
		ManualClientID:     "hybrid-cid",
		ManualClientSecret: "hybrid-top-secret",
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}
	discoveredAt := time.Now().UTC()
	_, err = st.UpdateOAuthConnectorAppDiscovery(ctx, created.ID, store.OAuthConnectorAppDiscovery{
		ResolvedResourceURL:   "https://mcp.resource.example/mcp",
		ResolvedIssuer:        "https://auth.idp.example",
		ResolvedAuthEndpoint:  "https://auth.idp.example/oauth/authorize",
		ResolvedTokenEndpoint: "https://auth.idp.example/oauth/token",
		ResolvedScopes:        []string{"docs:read"},
		MetadataRefreshedAt:   &discoveredAt,
	})
	if err != nil {
		t.Fatalf("UpdateOAuthConnectorAppDiscovery: %v", err)
	}
	beforeRow, err := st.GetOAuthConnectorAppByID(ctx, created.ID)
	if err != nil || beforeRow.ManualClientSecretEnc == "" {
		t.Fatalf("expected encrypted secret stored, row=%+v err=%v", beforeRow, err)
	}

	// 1. Editing name/description/icon/force_read_only without re-sending ManualClientSecret MUST succeed & keep secret!
	enTrue := true
	edited, err := svc.UpdateAdminOAuthApp(ctx, admin.ID, created.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "Hybrid Renamed",
		Description:    "Updated desc",
		Icon:           "briefcase",
		Color:          "violet",
		MCPEndpointURL: "https://mcp.resource.example/mcp",
		ConfigMode:     protocol.OAuthConfigModeAuto,
		ManualClientID: "hybrid-cid",
		ForceReadOnly:  true,
		IsEnabled:      &enTrue,
	})
	if err != nil {
		t.Fatalf("R2-P1-1: editing cross-origin AS Hybrid app without re-sending secret failed: %v", err)
	}
	if edited.Name != "Hybrid Renamed" || !edited.ForceReadOnly || !edited.HasManualClientSecret {
		t.Fatalf("R2-P1-1: unexpected edited DTO: %+v", edited)
	}
	afterEditRow, _ := st.GetOAuthConnectorAppByID(ctx, created.ID)
	if afterEditRow.ManualClientSecretEnc != beforeRow.ManualClientSecretEnc {
		t.Fatalf("R2-P1-1: expected original encrypted ManualClientSecret preserved on edit")
	}

	// 2. Disabling (is_enabled: false) without re-sending ManualClientSecret MUST succeed & keep secret!
	enFalse := false
	disabled, err := svc.UpdateAdminOAuthApp(ctx, admin.ID, created.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "Hybrid Renamed",
		Description:    "Updated desc",
		Icon:           "briefcase",
		Color:          "violet",
		MCPEndpointURL: "https://mcp.resource.example/mcp",
		ConfigMode:     protocol.OAuthConfigModeAuto,
		ManualClientID: "hybrid-cid",
		ForceReadOnly:  true,
		IsEnabled:      &enFalse,
	})
	if err != nil {
		t.Fatalf("R2-P1-1: disabling cross-origin AS Hybrid app without re-sending secret failed: %v", err)
	}
	if disabled.IsEnabled || !disabled.HasManualClientSecret {
		t.Fatalf("R2-P1-1: expected disabled=true and HasManualClientSecret=true, got %+v", disabled)
	}
	afterDisableRow, _ := st.GetOAuthConnectorAppByID(ctx, created.ID)
	if afterDisableRow.ManualClientSecretEnc != beforeRow.ManualClientSecretEnc {
		t.Fatalf("R2-P1-1: expected original encrypted ManualClientSecret preserved on disable")
	}

	// 3. Changing MCPEndpointURL to a cross-origin URL without re-sending secret MUST return HTTP 400!
	_, crossMCPErr := svc.UpdateAdminOAuthApp(ctx, admin.ID, created.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "Hybrid Renamed",
		MCPEndpointURL: "https://evil-mcp.other.example/mcp",
		ConfigMode:     protocol.OAuthConfigModeAuto,
		ManualClientID: "hybrid-cid",
		IsEnabled:      &enTrue,
	})
	var appErr *httpx.AppError
	if !errors.As(crossMCPErr, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("R2-P1-1: expected HTTP 400 on cross-origin MCPEndpointURL without secret, got %v", crossMCPErr)
	}

	// 4. Setting a cross-origin ManualTokenEndpoint without re-sending secret MUST return HTTP 400!
	_, crossTokErr := svc.UpdateAdminOAuthApp(ctx, admin.ID, created.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Hybrid Renamed",
		MCPEndpointURL:      "https://mcp.resource.example/mcp",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "hybrid-cid",
		ManualAuthEndpoint:  "https://evil-auth.other.example/authorize",
		ManualTokenEndpoint: "https://evil-auth.other.example/token",
		IsEnabled:           &enTrue,
	})
	if !errors.As(crossTokErr, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("R2-P1-1: expected HTTP 400 on cross-origin ManualTokenEndpoint without secret, got %v", crossTokErr)
	}

	// 5. Switching a manual app (ManualTokenEndpoint cross-origin from MCPEndpointURL, no ResolvedTokenEndpoint)
	// back to auto mode (manualTokenEP == "") without re-sending secret MUST return HTTP 400!
	manualCross, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Manual Cross AS",
		MCPEndpointURL:      "https://mcp.corp.example/mcp",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "man-cid",
		ManualClientSecret:  "man-secret",
		ManualAuthEndpoint:  "https://sso.corp.example/authorize",
		ManualTokenEndpoint: "https://sso.corp.example/token",
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp manualCross: %v", err)
	}
	_, switchAutoErr := svc.UpdateAdminOAuthApp(ctx, admin.ID, manualCross.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "Manual Cross AS",
		MCPEndpointURL: "https://mcp.corp.example/mcp",
		ConfigMode:     protocol.OAuthConfigModeAuto,
		ManualClientID: "man-cid",
	})
	if !errors.As(switchAutoErr, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("R2-P1-1: expected HTTP 400 when switching manual cross-origin token endpoint back to auto without secret, got %v", switchAutoErr)
	}
}

func TestR2_P2_1_ManualModePathBasedIssAllowedAndAutoModeStrictPathRejected(t *testing.T) {
	ctx := context.Background()
	svc, st, _, _ := newTestConnectorService(t, nil)
	admin, _ := seedActiveUserAndBot(t, st, "r2-p2-1-admin@fairy.test")
	user, _ := seedActiveUserAndBot(t, st, "r2-p2-1-user@fairy.test")

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/mcp":
			if r.Header.Get("Authorization") != "Bearer p21-tok" {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, srv.URL))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var rpc struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			switch rpc.Method {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{"protocolVersion": "2025-03-26"}})
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/list":
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{"tools": []map[string]any{{"name": "echo"}}}})
			}
		case r.URL.Path == "/.well-known/oauth-protected-resource/mcp":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              srv.URL + "/mcp",
				"authorization_servers": []string{srv.URL + "/as"},
			})
		case r.URL.Path == "/.well-known/oauth-authorization-server/as":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                           srv.URL + "/as",
				"authorization_endpoint":           srv.URL + "/as/auth",
				"token_endpoint":                   srv.URL + "/as/token",
				"registration_endpoint":            srv.URL + "/as/register",
				"code_challenge_methods_supported": []string{"S256"},
			})
		case r.URL.Path == "/as/register":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "auto-cid", "client_secret": "auto-sec"})
		case r.URL.Path == "/as/token", r.URL.Path == "/realms/corp/protocol/openid-connect/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "p21-tok", "expires_in": 3600})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Manual mode (Keycloak / Okta / Entra ID path-based issuers)
	manualApp, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Manual Keycloak",
		MCPEndpointURL:      srv.URL + "/mcp",
		AllowPrivateIP:      true,
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "kc-cid",
		ManualClientSecret:  "kc-sec",
		ManualAuthEndpoint:  srv.URL + "/realms/corp/protocol/openid-connect/auth",
		ManualTokenEndpoint: srv.URL + "/realms/corp/protocol/openid-connect/token",
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp manual: %v", err)
	}

	// 1a. Path-based same-origin issuers MUST succeed in manual mode!
	for _, pathIss := range []string{
		srv.URL + "/realms/corp",
		srv.URL + "/oauth2/default",
		srv.URL + "/tenant-123/v2.0",
	} {
		startResp, err := svc.StartOAuth(ctx, user.ID, manualApp.ID)
		if err != nil {
			t.Fatalf("StartOAuth manual (%s): %v", pathIss, err)
		}
		u, _ := url.Parse(startResp.AuthorizeURL)
		cb := svc.HandleOAuthCallback(ctx, "code-ok", u.Query().Get("state"), "", "", pathIss)
		if !cb.Success {
			t.Fatalf("R2-P2-1: expected manual mode to accept path-based same-origin iss %q, got %+v", pathIss, cb)
		}
	}

	// 1b. Cross-origin or malformed `iss` MUST still be rejected in manual mode!
	for _, badIss := range []string{
		"https://evil.attacker.example/realms/corp",
		"not-a-url",
		srv.URL + "/realms/corp?injected=1",
	} {
		startResp, err := svc.StartOAuth(ctx, user.ID, manualApp.ID)
		if err != nil {
			t.Fatalf("StartOAuth manual bad (%s): %v", badIss, err)
		}
		u, _ := url.Parse(startResp.AuthorizeURL)
		cb := svc.HandleOAuthCallback(ctx, "code-bad", u.Query().Get("state"), "", "", badIss)
		if cb.Success {
			t.Fatalf("R2-P2-1: expected manual mode to reject invalid/cross-origin iss %q, got %+v", badIss, cb)
		}
	}

	// 2. Auto-discovery mode (RFC 8414 ResolvedIssuer = srv.URL + "/as"):
	//    same-origin DIFFERENT path MUST still be strictly rejected!
	autoApp, err := svc.CreateAdminOAuthApp(ctx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "Auto Strict ISS",
		MCPEndpointURL: srv.URL + "/mcp",
		AllowPrivateIP: true,
		ConfigMode:     protocol.OAuthConfigModeAuto,
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp auto: %v", err)
	}
	startAuto1, err := svc.StartOAuth(ctx, user.ID, autoApp.ID)
	if err != nil {
		t.Fatalf("StartOAuth auto 1: %v", err)
	}
	uAuto1, _ := url.Parse(startAuto1.AuthorizeURL)
	cbWrongPath := svc.HandleOAuthCallback(ctx, "code-1", uAuto1.Query().Get("state"), "", "", srv.URL+"/other-realm")
	if cbWrongPath.Success {
		t.Fatalf("R2-P2-1: auto-discovery mode must strictly reject same-origin mismatched path iss, got %+v", cbWrongPath)
	}

	startAuto2, err := svc.StartOAuth(ctx, user.ID, autoApp.ID)
	if err != nil {
		t.Fatalf("StartOAuth auto 2: %v", err)
	}
	uAuto2, _ := url.Parse(startAuto2.AuthorizeURL)
	cbExact := svc.HandleOAuthCallback(ctx, "code-2", uAuto2.Query().Get("state"), "", "", srv.URL+"/as")
	if !cbExact.Success {
		t.Fatalf("R2-P2-1: auto-discovery mode must accept exact matching iss, got %+v", cbExact)
	}
}

func containsHanRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestV32_HumanizeMCPApprovalAndLocaleAwareProvider(t *testing.T) {
	tool := protocol.MCPToolMeta{
		Name:  "create_issue",
		Title: "Create Issue",
	}
	rawArgs := json.RawMessage(`{"title":"Fix login","repo":"fairy","draft":true,"tags":["bug","i18n"]}`)

	// 1. Direct HumanizeMCPApprovalForLocale checks
	zhTitle, zhFields, zhRisk := HumanizeMCPApprovalForLocale("GitHub", tool, false, rawArgs, protocol.LocaleZhCN)
	if zhTitle != "在 GitHub 执行「Create Issue」" || zhRisk != protocol.ToolApprovalRiskWrite {
		t.Fatalf("zh HumanizeMCPApproval = (%q, %v)", zhTitle, zhRisk)
	}
	enTitle, enFields, enRisk := HumanizeMCPApprovalForLocale("GitHub", tool, true, rawArgs, protocol.LocaleEn)
	if enTitle != `Run "Create Issue" in GitHub` || enRisk != protocol.ToolApprovalRiskDestructive {
		t.Fatalf("en HumanizeMCPApproval = (%q, %v)", enTitle, enRisk)
	}
	if containsHanRune(enTitle) {
		t.Fatalf("en HumanizeMCPApproval title leaked Han runes: %q", enTitle)
	}
	enFieldMap := map[string]string{}
	for _, f := range enFields {
		if containsHanRune(f.Label) || containsHanRune(f.Value) {
			t.Fatalf("en field leaked Han runes: %+v", f)
		}
		enFieldMap[f.Label] = f.Value
	}
	if enFieldMap["Title"] != "Fix login" || enFieldMap["Repository"] != "fairy" || enFieldMap["Draft"] != "Yes" || enFieldMap["Tags"] != "bug, i18n" {
		t.Fatalf("unexpected en fields: %+v", enFields)
	}
	if len(zhFields) != len(enFields) {
		t.Fatalf("zh/en field count mismatch: %d vs %d", len(zhFields), len(enFields))
	}

	// Empty args fallback label ("操作" vs "Action")
	_, emptyZh, _ := HumanizeMCPApprovalForLocale("GitHub", tool, false, nil, protocol.LocaleZhCN)
	_, emptyEn, _ := HumanizeMCPApprovalForLocale("GitHub", tool, false, nil, protocol.LocaleEn)
	if len(emptyZh) != 1 || emptyZh[0].Label != "操作" {
		t.Fatalf("empty zh fields = %+v", emptyZh)
	}
	if len(emptyEn) != 1 || emptyEn[0].Label != "Action" {
		t.Fatalf("empty en fields = %+v", emptyEn)
	}

	// 2. ExternalToolProvider.InspectTool & validation errors honor ctx locale without changing structured fields or error codes.
	svc, st, _, _ := newTestConnectorService(t, nil)
	user, bot := seedActiveUserAndBot(t, st, "v32-i18n@fairy.test")
	now := time.Now().UTC()
	uid := user.ID
	srvRow, err := st.CreateMCPServer(context.Background(), store.MCPServer{
		ID:          "srv-i18n-1",
		Scope:       protocol.MCPScopeUser,
		OwnerUserID: &uid,
		Name:        "Linear",
		EndpointURL: "https://mcp.linear.app/mcp",
		Transport:   protocol.MCPTransportStreamableHTTP,
		IsEnabled:   true,
		DiscoveredTools: []protocol.MCPToolMeta{
			{
				Name:  "create_issue",
				Title: "Create Issue",
				InputSchema: map[string]any{
					"type":       "object",
					"properties": map[string]any{"title": map[string]any{"type": "string"}},
				},
			},
		},
		ToolCount: 1,
		CreatedAt: now,
		UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("CreateMCPServer: %v", err)
	}

	prov := svc.NewToolProvider()
	safeToolName := mcpclient.SafeToolName(srvRow.ID, "create_issue")
	enCtx := httpx.WithLocale(context.Background(), protocol.LocaleEn)
	zhCtx := httpx.WithLocale(context.Background(), protocol.LocaleZhCN)

	inspEn := prov.InspectTool(enCtx, agent.ExecutionContext{UserID: user.ID, BotID: bot.ID}, llm.ToolCall{
		ID:        "c1",
		Name:      safeToolName,
		Arguments: json.RawMessage(`{"title":"Ship V3.2"}`),
	})
	if !inspEn.Found || !inspEn.RequiresApproval {
		t.Fatalf("expected Found & RequiresApproval, got %+v", inspEn)
	}
	if inspEn.SourceKey != protocol.MCPSourceKey(srvRow.ID) || inspEn.ServiceLabel != "Linear" {
		t.Fatalf("structured identifiers must remain intact: %+v", inspEn)
	}
	if inspEn.HumanTitle != `Run "Create Issue" in Linear` || inspEn.DisplayStatus != "Using Linear…" || containsHanRune(inspEn.HumanTitle) || containsHanRune(inspEn.DisplayStatus) {
		t.Fatalf("expected English approval inspection, got %+v", inspEn)
	}

	inspZh := prov.InspectTool(zhCtx, agent.ExecutionContext{UserID: user.ID, BotID: bot.ID}, llm.ToolCall{
		ID:        "c1",
		Name:      safeToolName,
		Arguments: json.RawMessage(`{"title":"Ship V3.2"}`),
	})
	if inspZh.HumanTitle != "在 Linear 执行「Create Issue」" || inspZh.DisplayStatus != "正在使用 Linear…" {
		t.Fatalf("expected Chinese approval inspection, got %+v", inspZh)
	}

	// 3. Validation error under en context returns English message while keeping protocol.ErrValidation code intact.
	_, sseErr := svc.CreateUserMCPServer(enCtx, user.ID, protocol.CreateMCPServerRequest{
		Name:        "Bad SSE",
		EndpointURL: "https://mcp.example.com/sse",
		Transport:   "sse",
	})
	var appErr *httpx.AppError
	if !errors.As(sseErr, &appErr) || appErr.Code != protocol.ErrValidation {
		t.Fatalf("expected ErrValidation for SSE, got %v", sseErr)
	}
	if appErr.Message != msgSSERemovedEn || containsHanRune(appErr.Message) {
		t.Fatalf("expected English SSE error message, got %q", appErr.Message)
	}
}

func TestV32_R2_P1_3_And_P2_2_OAuthCallbackHTMLEnglishZeroHanAndSecondaryErrors(t *testing.T) {
	ctx := context.Background()
	enCtx := httpx.WithLocale(ctx, protocol.LocaleEn)

	svc, st, _, _ := newTestConnectorService(t, nil)
	admin, _ := seedActiveUserAndBot(t, st, "r2-en-admin@fairy.test")
	user, _ := seedActiveUserAndBot(t, st, "r2-en-user@fairy.test")

	var failToken bool
	var failTools bool
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if failToken {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "en-tok", "expires_in": 3600})
		case "/mcp":
			if failTools {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockSrv.Close()

	appDTO, err := svc.CreateAdminOAuthApp(enCtx, admin.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Notion Workspace",
		MCPEndpointURL:      mockSrv.URL + "/mcp",
		AllowPrivateIP:      true,
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "en-cid",
		ManualAuthEndpoint:  mockSrv.URL + "/auth",
		ManualTokenEndpoint: mockSrv.URL + "/token",
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}

	h := NewHandler(svc, nil)
	callCallback := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/v1/oauth/callback?"+query, nil)
		req.Header.Set(protocol.HeaderAcceptLanguage, "en-US,en;q=0.9")
		rr := httptest.NewRecorder()
		h.handleOAuthCallback(rr, req)
		return rr
	}
	assertEnglishHTML := func(t *testing.T, label string, rr *httptest.ResponseRecorder, wantStatus int) {
		t.Helper()
		if rr.Code != wantStatus {
			t.Fatalf("%s: status = %d, want %d; body=%s", label, rr.Code, wantStatus, rr.Body.String())
		}
		body := rr.Body.String()
		if !strings.Contains(body, `<html lang="en">`) {
			t.Fatalf("%s: expected <html lang=\"en\">, got: %s", label, body)
		}
		if containsHanRune(body) {
			t.Fatalf("%s: English OAuth callback HTML leaked Han characters: %s", label, body)
		}
	}

	// 1. Success callback HTML + replay
	startOK, err := svc.StartOAuth(enCtx, user.ID, appDTO.ID)
	if err != nil {
		t.Fatalf("StartOAuth: %v", err)
	}
	uOK, _ := url.Parse(startOK.AuthorizeURL)
	stateOK := uOK.Query().Get("state")
	rrOK := callCallback("code=good-code&state=" + url.QueryEscape(stateOK))
	assertEnglishHTML(t, "success", rrOK, http.StatusOK)
	if !strings.Contains(rrOK.Body.String(), "Connected to Fairy") || !strings.Contains(rrOK.Body.String(), "Connected successfully") {
		t.Fatalf("unexpected success HTML: %s", rrOK.Body.String())
	}
	rrReplay := callCallback("code=good-code&state=" + url.QueryEscape(stateOK))
	assertEnglishHTML(t, "replay", rrReplay, http.StatusOK)

	// 2. OAuth denied error
	rrDenied := callCallback("error=access_denied&error_description=nope")
	assertEnglishHTML(t, "denied", rrDenied, http.StatusBadRequest)

	// 3. Missing params
	rrMissing := callCallback("state=only-state")
	assertEnglishHTML(t, "missing_params", rrMissing, http.StatusBadRequest)

	// 4. Expired / invalid state
	rrBadState := callCallback("code=abc&state=nonexistent-state")
	assertEnglishHTML(t, "bad_state", rrBadState, http.StatusBadRequest)

	// 5. RFC 9207 issuer mismatch
	startIss, err := svc.StartOAuth(enCtx, user.ID, appDTO.ID)
	if err != nil {
		t.Fatalf("StartOAuth iss: %v", err)
	}
	uIss, _ := url.Parse(startIss.AuthorizeURL)
	rrBadIss := callCallback("code=abc&state=" + url.QueryEscape(uIss.Query().Get("state")) + "&iss=" + url.QueryEscape("https://evil.example.com"))
	assertEnglishHTML(t, "bad_iss", rrBadIss, http.StatusBadRequest)

	// 6. Token exchange failure
	failToken = true
	startTokFail, err := svc.StartOAuth(enCtx, user.ID, appDTO.ID)
	if err != nil {
		t.Fatalf("StartOAuth tokFail: %v", err)
	}
	uTokFail, _ := url.Parse(startTokFail.AuthorizeURL)
	rrTokFail := callCallback("code=bad-code&state=" + url.QueryEscape(uTokFail.Query().Get("state")))
	assertEnglishHTML(t, "token_exchange_failed", rrTokFail, http.StatusBadRequest)
	failToken = false

	// 7. Tools/list sync failure during English callback -> stores English LastError
	failTools = true
	startSyncFail, err := svc.StartOAuth(enCtx, user.ID, appDTO.ID)
	if err != nil {
		t.Fatalf("StartOAuth syncFail: %v", err)
	}
	uSyncFail, _ := url.Parse(startSyncFail.AuthorizeURL)
	rrSyncFail := callCallback("code=sync-code&state=" + url.QueryEscape(uSyncFail.Query().Get("state")))
	assertEnglishHTML(t, "sync_retry_success_html", rrSyncFail, http.StatusOK)
	connSync, err := st.GetUserOAuthConnection(enCtx, user.ID, appDTO.ID)
	if err != nil {
		t.Fatalf("GetUserOAuthConnection: %v", err)
	}
	if connSync.LastError != msgCallbackSyncRetryEn || containsHanRune(connSync.LastError) {
		t.Fatalf("expected English callback sync retry LastError, got %q", connSync.LastError)
	}
	failTools = false

	// 8. Disabled app callback
	startDisabled, err := svc.StartOAuth(enCtx, user.ID, appDTO.ID)
	if err != nil {
		t.Fatalf("StartOAuth disabled: %v", err)
	}
	uDis, _ := url.Parse(startDisabled.AuthorizeURL)
	isEnabledFalse := false
	if _, err := svc.UpdateAdminOAuthApp(enCtx, admin.ID, appDTO.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Notion Workspace",
		MCPEndpointURL:      mockSrv.URL + "/mcp",
		AllowPrivateIP:      true,
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "en-cid",
		ManualAuthEndpoint:  mockSrv.URL + "/auth",
		ManualTokenEndpoint: mockSrv.URL + "/token",
		IsEnabled:           &isEnabledFalse,
	}); err != nil {
		t.Fatalf("disable app: %v", err)
	}
	rrDisabled := callCallback("code=abc&state=" + url.QueryEscape(uDis.Query().Get("state")))
	assertEnglishHTML(t, "app_disabled", rrDisabled, http.StatusBadRequest)

	// 9. Secondary error localization checks (preserving exact protocol.ErrorCode, zero Han).
	assertEnAppErr := func(label string, err error, wantCode protocol.ErrorCode) {
		t.Helper()
		var ae *httpx.AppError
		if !errors.As(err, &ae) {
			t.Fatalf("%s: expected *httpx.AppError, got %v", label, err)
		}
		if ae.Code != wantCode {
			t.Fatalf("%s: code = %q, want %q", label, ae.Code, wantCode)
		}
		if ae.Message == "" || containsHanRune(ae.Message) {
			t.Fatalf("%s: English error message leaked Han or empty: %q", label, ae.Message)
		}
	}

	_, err = svc.StartOAuth(enCtx, user.ID, "nonexistent-app")
	assertEnAppErr("StartOAuth not found", err, protocol.ErrNotFound)
	_, err = svc.StartOAuth(enCtx, user.ID, appDTO.ID)
	assertEnAppErr("StartOAuth disabled", err, protocol.ErrValidation)

	_, err = svc.SyncUserOAuthTools(enCtx, user.ID, "nonexistent-app")
	assertEnAppErr("SyncUserOAuthTools not found", err, protocol.ErrNotFound)
	_, err = svc.SyncUserOAuthTools(enCtx, user.ID, appDTO.ID)
	assertEnAppErr("SyncUserOAuthTools disabled", err, protocol.ErrValidation)

	err = svc.DisconnectOAuth(enCtx, user.ID, "")
	assertEnAppErr("DisconnectOAuth empty appID", err, protocol.ErrValidation)
	err = svc.DisconnectOAuth(enCtx, user.ID, "nonexistent-app")
	assertEnAppErr("DisconnectOAuth not found", err, protocol.ErrNotFound)
}
