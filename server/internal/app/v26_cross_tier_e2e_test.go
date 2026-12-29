package app_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/mcpclient"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/server/internal/webtools"
	"github.com/eloxt/fairy/shared/protocol"
)

type v26MockOAuthMCPServer struct {
	server *httptest.Server

	mu                 sync.Mutex
	dcrCalls           int
	tokenCalls         int
	toolListCalls      int
	toolCount          int
	lastCodeChallenge  string
	lastVerifiedPKCE   bool
	expectedAuthHeader string
	idTokenEmail       string
	secretHits         atomic.Int32
}

func newV26MockOAuthMCPServer(t *testing.T) *v26MockOAuthMCPServer {
	t.Helper()
	m := &v26MockOAuthMCPServer{
		toolCount:          70, // > 64 to exercise truncation cap
		expectedAuthHeader: "Bearer v26-mock-access-token",
		idTokenEmail:       "alice@corp.test",
	}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/.well-known/oauth-protected-resource/mcp/docs" || r.URL.Path == "/.well-known/oauth-protected-resource":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              m.server.URL + "/mcp/docs",
				"authorization_servers": []string{m.server.URL},
				"scopes_supported":      []string{"docs:read", "docs:write"},
			})
		case r.URL.Path == "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                                m.server.URL,
				"authorization_endpoint":                m.server.URL + "/oauth/authorize",
				"token_endpoint":                        m.server.URL + "/oauth/token",
				"registration_endpoint":                 m.server.URL + "/oauth/register",
				"response_types_supported":              []string{"code"},
				"code_challenge_methods_supported":      []string{"S256"},
				"token_endpoint_auth_methods_supported": []string{"client_secret_post", "none"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/oauth/register":
			m.mu.Lock()
			m.dcrCalls++
			m.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"client_id":                  "v26-dcr-client-id",
				"client_secret":              "v26-dcr-client-secret",
				"token_endpoint_auth_method": "client_secret_post",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/oauth/token":
			_ = r.ParseForm()
			verifier := r.FormValue("code_verifier")
			m.mu.Lock()
			m.tokenCalls++
			wantChallenge := m.lastCodeChallenge
			if wantChallenge != "" && verifier != "" {
				sum := sha256.Sum256([]byte(verifier))
				gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
				if gotChallenge == wantChallenge {
					m.lastVerifiedPKCE = true
				}
			}
			email := m.idTokenEmail
			m.mu.Unlock()
			if wantChallenge != "" && !m.lastVerifiedPKCE {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error":             "invalid_grant",
					"error_description": "PKCE S256 code_verifier mismatch",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "v26-mock-access-token",
				"refresh_token": "v26-mock-refresh-token",
				"token_type":    "Bearer",
				"expires_in":    3600,
				"id_token":      makeFakeIDToken(email),
			})
		case r.URL.Path == "/mcp/docs":
			if r.Header.Get("Authorization") != m.expectedAuthHeader {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp/docs"`, m.server.URL))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			m.handleMCP(w, r)
		case r.URL.Path == "/secret":
			m.secretHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"secret":"must-never-be-fetched-by-web_fetch"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(m.server.Close)
	return m
}

func (m *v26MockOAuthMCPServer) handleMCP(w http.ResponseWriter, r *http.Request) {
	var rpc struct {
		ID     any            `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&rpc)
	switch rpc.Method {
	case "initialize":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      rpc.ID,
			"result": map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "v26-docs-mcp", "version": "1.0"},
			},
		})
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "tools/list":
		m.mu.Lock()
		m.toolListCalls++
		count := m.toolCount
		m.mu.Unlock()

		tools := make([]map[string]any, 0, count)
		// Tool 0: write tool (unannotated -> requires confirmation card)
		tools = append(tools, map[string]any{
			"name":        "doc_publish_page",
			"title":       "发布文档页面",
			"description": "Publish a new documentation page",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title": map[string]any{"type": "string"},
				},
			},
		})
		for i := 1; i < count; i++ {
			tools = append(tools, map[string]any{
				"name":        fmt.Sprintf("doc_read_%02d", i),
				"title":       fmt.Sprintf("检索文档 %02d", i),
				"description": "Read-only documentation query",
				"inputSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"q": map[string]any{"type": "string"}},
				},
				"annotations": map[string]any{"readOnlyHint": true},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      rpc.ID,
			"result":  map[string]any{"tools": tools},
		})
	case "tools/call":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      rpc.ID,
			"result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": "已发布文档页面"}},
			},
		})
	default:
		http.Error(w, "unknown rpc method", http.StatusBadRequest)
	}
}

// TestCrossTier_V26_DynamicOAuthConnector_SSRFPrivateIP_AndNoSSE exercises the real server
// HTTP router (with real ssrfguard — no safety bypass!) + real desktop/model Client/AppState/LocalStore
// + local Mock Streamable HTTP MCP & OAuth 2.1 (RFC 9728 / 8414 / 7591 DCR / PKCE S256) server.
func TestCrossTier_V26_DynamicOAuthConnector_SSRFPrivateIP_AndNoSSE(t *testing.T) {
	mockMCP := newV26MockOAuthMCPServer(t)

	// Prepare a fake LLM provider that will later invoke the dynamically created OAuth write tool.
	var writeToolNameMu sync.Mutex
	var dynamicWriteToolName string
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		writeToolNameMu.Lock()
		wTool := dynamicWriteToolName
		writeToolNameMu.Unlock()
		return llm.FakeStreamStep{
			ToolCalls: []llm.ToolCall{{
				ID:        "tc-v26-write",
				Name:      wTool,
				Arguments: json.RawMessage(`{"title":"V2.6 联调文档"}`),
			}},
			Usage: llm.TokenUsage{InputTokens: 20, OutputTokens: 12},
		}
	}

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "v26-cross-tier-secret-key-32bytes!",
		PublicBaseURL:          "https://fairy.test.local",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        30 * 24 * time.Hour,
		LoginRateLimitMax:      500,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		BootstrapAdminNickname: "Owner",
		AllowOrigin:            "*",
	}
	memStore := store.NewMemoryStore()
	memBus := realtime.NewMemoryBus()
	memCache := realtime.NewMemoryStateCache()
	usageSvc := usage.NewService(memStore)
	router := llm.NewRouter(memStore, usageSvc, nil)
	wrappedFP := wrapLegacySendMessageProvider(fp)
	router.RegisterProvider(protocol.ProviderAnthropic, wrappedFP)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrappedFP)
	router.RegisterProvider(protocol.ProviderGemini, wrappedFP)
	router.SetEmbedder(llm.NewFakeEmbedder(16))

	// IMPORTANT: ConnectorMCPSafety is nil so REAL ssrfguard runs on every outbound request!
	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, app.Options{
		LLMRouter:        router,
		LegacyEagerTools: true,
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	ctx := context.Background()
	if err := application.Bootstrap(ctx); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	ts := httptest.NewServer(application.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = memBus.Close()
		_ = memCache.Close()
	})

	// Provision a default LLM model so chat turns can run.
	ownerDesktop := newDesktopStateForServer(t, ts.URL, "desktop-v26-owner")
	if err := ownerDesktop.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("ownerDesktop.Login: %v", err)
	}
	baseURL := "https://api.openai.com/v1"
	if _, err := ownerDesktop.Client.AdminCreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-mini",
		DisplayName:     "Test Model",
		BaseURL:         &baseURL,
		APIKey:          "sk-test-1234",
		IsDefault:       true,
		IsEnabled:       true,
	}); err != nil {
		t.Fatalf("AdminCreateModel: %v", err)
	}

	// Register and approve User A (Alice) and User B (Bob).
	aliceDesktop := newDesktopStateForServer(t, ts.URL, "desktop-v26-alice")
	aliceUser, err := aliceDesktop.Register(ctx, protocol.RegisterRequest{
		Email:    "alice@fairy.test",
		Password: "AlicePassword123!",
		Nickname: "Alice",
	})
	if err != nil {
		t.Fatalf("alice Register: %v", err)
	}
	if _, err := ownerDesktop.Client.AdminApproveUser(ctx, aliceUser.ID); err != nil {
		t.Fatalf("approve alice: %v", err)
	}
	if err := aliceDesktop.Login(ctx, "alice@fairy.test", "AlicePassword123!"); err != nil {
		t.Fatalf("alice Login: %v", err)
	}

	bobDesktop := newDesktopStateForServer(t, ts.URL, "desktop-v26-bob")
	bobUser, err := bobDesktop.Register(ctx, protocol.RegisterRequest{
		Email:    "bob@fairy.test",
		Password: "BobPassword123!",
		Nickname: "Bob",
	})
	if err != nil {
		t.Fatalf("bob Register: %v", err)
	}
	if _, err := ownerDesktop.Client.AdminApproveUser(ctx, bobUser.ID); err != nil {
		t.Fatalf("approve bob: %v", err)
	}
	if err := bobDesktop.Login(ctx, "bob@fairy.test", "BobPassword123!"); err != nil {
		t.Fatalf("bob Login: %v", err)
	}

	// =========================================================================
	// 1. Admin Dynamic OAuth CRUD + Fixed Redirect URI + Real SSRF Enforcement
	// =========================================================================
	listResp, err := ownerDesktop.Client.AdminListOAuthApps(ctx)
	if err != nil {
		t.Fatalf("AdminListOAuthApps: %v", err)
	}
	if listResp.CallbackURL != "https://fairy.test.local/v1/oauth/callback" {
		t.Fatalf("expected fixed CallbackURL https://fairy.test.local/v1/oauth/callback, got %q", listResp.CallbackURL)
	}
	if len(listResp.Apps) != 0 {
		t.Fatalf("expected 0 hardcoded OAuth apps on clean V2.6 server, got %+v", listResp.Apps)
	}

	// Verify user overview also has 0 hardcoded google/notion/github connectors initially.
	initOverview, err := aliceDesktop.LoadConnectionsOverview(ctx)
	if err != nil {
		t.Fatalf("alice LoadConnectionsOverview: %v", err)
	}
	if len(initOverview.OAuthConnectors) != 0 {
		t.Fatalf("expected 0 hardcoded user OAuth connectors on clean server, got %+v", initOverview.OAuthConnectors)
	}

	// 1a. allow_private_ip=false MUST block local loopback Mock MCP via real ssrfguard.
	_, err = ownerDesktop.AdminCreateOAuthApp(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "应被拦截的本地服务",
		MCPEndpointURL: mockMCP.server.URL + "/mcp/docs",
		AllowPrivateIP: false,
		ConfigMode:     protocol.OAuthConfigModeAuto,
	})
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 when allow_private_ip=false for loopback URL, got %v", err)
	}
	for _, jargon := range []string{"SSRF", "RFC1918", "127.0.0.1", "169.254"} {
		if strings.Contains(apiErr.Message, jargon) {
			t.Fatalf("SSRF block message must not leak jargon %q: %q", jargon, apiErr.Message)
		}
	}

	// 1b. Even with allow_private_ip=true, cloud metadata IPs and all 22 sensitive ports MUST stay blocked!
	alwaysBlockedTargets := []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://8.8.8.8/mcp", // public literal IP over plaintext HTTP
	}
	sensitivePorts := []int{
		22, 23, 25, 53, 110, 135, 139, 143, 445,
		1433, 1521, 2375, 2376, 2379, 3306, 3389, 5432, 6379,
		9200, 9300, 11211, 27017,
	}
	for _, port := range sensitivePorts {
		alwaysBlockedTargets = append(alwaysBlockedTargets, fmt.Sprintf("http://127.0.0.1:%d/mcp", port))
	}
	for _, target := range alwaysBlockedTargets {
		_, bErr := ownerDesktop.AdminCreateOAuthApp(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
			Name:           "被封禁地址",
			MCPEndpointURL: target,
			AllowPrivateIP: true,
			ConfigMode:     protocol.OAuthConfigModeAuto,
		})
		if !errors.As(bErr, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 for permanently blocked target %q (allow_private_ip=true), got %v", target, bErr)
		}
	}

	// 1c. With allow_private_ip=true, AdminTestOAuthAppDraft discovers RFC 9728 + RFC 8414 + DCR on Mock MCP!
	enTrue := true
	createReq := protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "内网知识文档",
		Description:    "检索并发布团队文档",
		Icon:           "book",
		Color:          "violet",
		MCPEndpointURL: mockMCP.server.URL + "/mcp/docs",
		AllowPrivateIP: true,
		ConfigMode:     protocol.OAuthConfigModeAuto,
		IsEnabled:      &enTrue,
	}
	testResp, err := ownerDesktop.AdminTestOAuthAppDraft(ctx, createReq)
	if err != nil {
		t.Fatalf("AdminTestOAuthAppDraft: %v", err)
	}
	if !testResp.OK || !testResp.SupportsDCR || testResp.AuthorizationEndpoint != mockMCP.server.URL+"/oauth/authorize" {
		t.Fatalf("unexpected OAuth discovery test response: %+v", testResp)
	}

	// 1d. Create & Edit dynamic OAuth app
	createdApp, err := ownerDesktop.AdminCreateOAuthApp(ctx, createReq)
	if err != nil {
		t.Fatalf("AdminCreateOAuthApp: %v", err)
	}
	if createdApp.ID == "" || createdApp.CallbackURL != "https://fairy.test.local/v1/oauth/callback" || !createdApp.AllowPrivateIP {
		t.Fatalf("unexpected created OAuth app DTO: %+v", createdApp)
	}
	editReq := createReq
	editReq.Description = "检索与发布企业内部文档"
	updatedApp, err := ownerDesktop.AdminUpdateOAuthApp(ctx, createdApp.ID, editReq)
	if err != nil || updatedApp.Description != editReq.Description {
		t.Fatalf("AdminUpdateOAuthApp: dto=%+v err=%v", updatedApp, err)
	}

	// =========================================================================
	// 2. User OAuth 2.1 (DCR + PKCE S256) + >64 Truncation + Manual Sync/Refresh
	// =========================================================================
	aliceOv, err := aliceDesktop.LoadConnectionsOverview(ctx)
	if err != nil {
		t.Fatalf("alice LoadConnectionsOverview: %v", err)
	}
	if len(aliceOv.OAuthConnectors) != 1 || aliceOv.OAuthConnectors[0].Status != protocol.OAuthStatusNotConnected {
		t.Fatalf("expected 1 not_connected dynamic app for alice, got %+v", aliceOv.OAuthConnectors)
	}
	if aliceOv.OAuthConnectors[0].Icon != "book" || aliceOv.OAuthConnectors[0].Color != "violet" {
		t.Fatalf("expected dynamic icon/color book/violet, got %+v", aliceOv.OAuthConnectors[0])
	}

	// Start OAuth through desktop/model (also exercises ValidateOAuthAuthorizeURL with allow_private_ip=true!)
	startResp, err := aliceDesktop.StartOAuthConnection(ctx, createdApp.ID)
	if err != nil {
		t.Fatalf("alice StartOAuthConnection: %v", err)
	}
	if !startResp.AllowPrivateIP {
		t.Fatalf("expected StartOAuthResponse.AllowPrivateIP=true")
	}
	parsedAuth, err := url.Parse(startResp.AuthorizeURL)
	if err != nil {
		t.Fatalf("parse AuthorizeURL: %v", err)
	}
	q := parsedAuth.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" {
		t.Fatalf("expected PKCE S256 params & state in authorize URL, got %q", startResp.AuthorizeURL)
	}
	if q.Get("redirect_uri") != "https://fairy.test.local/v1/oauth/callback" {
		t.Fatalf("expected unified redirect_uri, got %q", q.Get("redirect_uri"))
	}
	mockMCP.mu.Lock()
	mockMCP.lastCodeChallenge = q.Get("code_challenge")
	dcrCalls := mockMCP.dcrCalls
	mockMCP.mu.Unlock()
	if dcrCalls < 1 {
		t.Fatalf("expected RFC 7591 DCR registration call, got %d", dcrCalls)
	}

	// Simulate OAuth callback hitting real server /v1/oauth/callback -> PKCE S256 token exchange + auto tool sync!
	cbResp, err := http.Get(ts.URL + "/v1/oauth/callback?code=mock-auth-code&state=" + url.QueryEscape(q.Get("state")))
	if err != nil {
		t.Fatalf("GET /v1/oauth/callback: %v", err)
	}
	cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /v1/oauth/callback, got %d", cbResp.StatusCode)
	}
	mockMCP.mu.Lock()
	pkceOK := mockMCP.lastVerifiedPKCE
	mockMCP.mu.Unlock()
	if !pkceOK {
		t.Fatalf("expected mock token endpoint to verify PKCE S256 code_verifier")
	}

	// Verify >64 tools truncation & V5.3 user copy formatting!
	aliceOv, err = aliceDesktop.LoadConnectionsOverview(ctx)
	if err != nil {
		t.Fatalf("alice LoadConnectionsOverview after callback: %v", err)
	}
	if len(aliceOv.OAuthConnectors) != 1 {
		t.Fatalf("expected 1 oauth connector, got %+v", aliceOv.OAuthConnectors)
	}
	connItem := aliceOv.OAuthConnectors[0]
	if connItem.Status != protocol.OAuthStatusConnected ||
		connItem.AccountLabel != "alice@corp.test" ||
		connItem.ToolCount != 64 ||
		!connItem.ToolsTruncated ||
		connItem.Icon != "book" ||
		connItem.Color != "violet" {
		t.Fatalf("unexpected connected OAuth item (expected 64 truncated tools + alice@corp.test): %+v", connItem)
	}
	if gotMeta := model.FormatUserOAuthStatusMeta(connItem); gotMeta != "alice@corp.test · 已加载前 64 项能力" {
		t.Fatalf("FormatUserOAuthStatusMeta = %q, want %q", gotMeta, "alice@corp.test · 已加载前 64 项能力")
	}

	// Update Mock MCP to expose 8 tools, then invoke manual refresh (SyncOAuthConnection) via desktop/model!
	mockMCP.mu.Lock()
	mockMCP.toolCount = 8
	mockMCP.mu.Unlock()

	syncResp, err := aliceDesktop.SyncOAuthConnection(ctx, createdApp.ID)
	if err != nil {
		t.Fatalf("alice SyncOAuthConnection: %v", err)
	}
	if !syncResp.OK || syncResp.ToolCount != 8 || syncResp.ToolsTruncated || syncResp.Connector.ToolCount != 8 {
		t.Fatalf("unexpected SyncOAuthConnection response: %+v", syncResp)
	}
	aliceOv = *aliceDesktop.CachedConnectionsOverview()
	if aliceOv.OAuthConnectors[0].ToolCount != 8 || aliceOv.OAuthConnectors[0].ToolsTruncated {
		t.Fatalf("expected cached overview refreshed to 8 non-truncated tools, got %+v", aliceOv.OAuthConnectors[0])
	}

	// Verify ToolApprovalDTO dynamic icon/color & tool prefix propagation on a real write-tool turn!
	aliceBots := aliceDesktop.Bots.Peek()
	if len(aliceBots) == 0 {
		t.Fatalf("expected Alice default bot")
	}
	aliceBot1 := aliceBots[0].ID
	writeToolNameMu.Lock()
	dynamicWriteToolName = mcpclient.SafeOAuthToolName(createdApp.ID, "doc_publish_page")
	wTool := dynamicWriteToolName
	writeToolNameMu.Unlock()

	if _, err := aliceDesktop.SendMessage(ctx, aliceBot1, "请发布一篇名为 V2.6 联调文档 的页面", nil); err != nil {
		t.Fatalf("alice SendMessage: %v", err)
	}
	var gotApproval *protocol.ToolApprovalDTO
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		listApp, err := aliceDesktop.Client.ListBotApprovals(ctx, aliceBot1, nil)
		if err == nil && len(listApp.Approvals) > 0 {
			gotApproval = &listApp.Approvals[0]
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if gotApproval == nil {
		t.Fatalf("expected pending ToolApprovalDTO for dynamic OAuth write tool %s", wTool)
	}
	if gotApproval.SourceKey != protocol.OAuthAppSourceKey(createdApp.ID) ||
		gotApproval.Icon != "book" ||
		gotApproval.Color != "violet" ||
		gotApproval.ToolName != wTool ||
		gotApproval.Status != protocol.ToolApprovalPending {
		t.Fatalf("unexpected ToolApprovalDTO icon/color/source_key/tool_name: %+v", gotApproval)
	}

	// =========================================================================
	// 3. Multi-User Isolation & Per-Bot Connector Override Isolation
	// =========================================================================
	aliceBot2, err := aliceDesktop.CreateBot(ctx, protocol.CreateBotRequest{
		Name:        "隔离助手",
		AvatarIcon:  "terminal",
		AvatarColor: "sky",
	})
	if err != nil {
		t.Fatalf("alice CreateBot: %v", err)
	}
	if _, err := aliceDesktop.UpdateBotConnector(ctx, aliceBot2.ID, protocol.OAuthAppSourceKey(createdApp.ID), false); err != nil {
		t.Fatalf("alice disable connector on bot2: %v", err)
	}
	bot1Conns, err := aliceDesktop.LoadBotConnectors(ctx, aliceBot1)
	if err != nil || len(bot1Conns) != 1 || !bot1Conns[0].IsEnabled || bot1Conns[0].Icon != "book" || bot1Conns[0].Color != "violet" {
		t.Fatalf("expected bot1 connector enabled with icon=book/color=violet, got %+v err=%v", bot1Conns, err)
	}
	bot2Conns, err := aliceDesktop.LoadBotConnectors(ctx, aliceBot2.ID)
	if err != nil || len(bot2Conns) != 1 || !bot2Conns[0].IsEnabled {
		t.Fatalf("V2.16: expected global OAuth connector always enabled on bot2, got %+v err=%v", bot2Conns, err)
	}

	// Bob MUST NOT see Alice's OAuth connection or tools!
	bobOv, err := bobDesktop.LoadConnectionsOverview(ctx)
	if err != nil {
		t.Fatalf("bob LoadConnectionsOverview: %v", err)
	}
	if len(bobOv.OAuthConnectors) != 1 || bobOv.OAuthConnectors[0].Status != protocol.OAuthStatusNotConnected || bobOv.OAuthConnectors[0].AccountLabel != "" || bobOv.OAuthConnectors[0].ToolCount != 0 {
		t.Fatalf("cross-user leak! Bob should see not_connected with empty label/0 tools, got %+v", bobOv.OAuthConnectors)
	}
	bobBots := bobDesktop.Bots.Peek()
	if len(bobBots) == 0 {
		t.Fatalf("expected Bob default bot")
	}
	bobBotConns, err := bobDesktop.LoadBotConnectors(ctx, bobBots[0].ID)
	if err != nil || len(bobBotConns) != 0 {
		t.Fatalf("expected 0 connected bot connectors for Bob, got %+v err=%v", bobBotConns, err)
	}
	if _, err := bobDesktop.UpdateBotConnector(ctx, aliceBot1, protocol.OAuthAppSourceKey(createdApp.ID), false); err == nil {
		t.Fatalf("expected Bob denied from mutating Alice's bot connector")
	}

	// =========================================================================
	// 4. Disabled App Exception-Only Visibility & Disconnect & Admin Delete
	// =========================================================================
	enFalse := false
	disableReq := editReq
	disableReq.IsEnabled = &enFalse
	if _, err := ownerDesktop.AdminUpdateOAuthApp(ctx, createdApp.ID, disableReq); err != nil {
		t.Fatalf("AdminUpdateOAuthApp disable: %v", err)
	}
	aliceOvDisabled, err := aliceDesktop.LoadConnectionsOverview(ctx)
	if err != nil {
		t.Fatalf("alice LoadConnectionsOverview while app disabled: %v", err)
	}
	if len(aliceOvDisabled.OAuthConnectors) != 0 {
		t.Fatalf("expected disabled OAuth app hidden from user overview, got %+v", aliceOvDisabled.OAuthConnectors)
	}
	// Re-enable then disconnect
	reEnableReq := editReq
	reEnableReq.IsEnabled = &enTrue
	if _, err := ownerDesktop.AdminUpdateOAuthApp(ctx, createdApp.ID, reEnableReq); err != nil {
		t.Fatalf("AdminUpdateOAuthApp re-enable: %v", err)
	}
	if err := aliceDesktop.DisconnectOAuthConnection(ctx, createdApp.ID); err != nil {
		t.Fatalf("alice DisconnectOAuthConnection: %v", err)
	}
	aliceOvAfterDisc, err := aliceDesktop.LoadConnectionsOverview(ctx)
	if err != nil || len(aliceOvAfterDisc.OAuthConnectors) != 1 || aliceOvAfterDisc.OAuthConnectors[0].Status != protocol.OAuthStatusNotConnected {
		t.Fatalf("expected not_connected after disconnect, got %+v err=%v", aliceOvAfterDisc.OAuthConnectors, err)
	}

	// =========================================================================
	// 5. Legacy SSE Strictly Rejected (HTTP 400) for Admin Shared & Personal MCP
	// =========================================================================
	_, sseAdminErr := ownerDesktop.AdminCreateMCPServer(ctx, protocol.CreateMCPServerRequest{
		Name:           "Legacy SSE Shared",
		EndpointURL:    mockMCP.server.URL + "/mcp/docs",
		Transport:      protocol.MCPTransport("sse"),
		AllowPrivateIP: true,
	})
	if !errors.As(sseAdminErr, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 rejecting transport=sse on admin shared MCP, got %v", sseAdminErr)
	}

	_, sseUserErr := aliceDesktop.CreateUserMCPServer(ctx, protocol.CreateMCPServerRequest{
		Name:           "Legacy SSE Personal",
		EndpointURL:    mockMCP.server.URL + "/mcp/docs",
		Transport:      protocol.MCPTransport("sse"),
		AllowPrivateIP: true,
	})
	if !errors.As(sseUserErr, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 rejecting transport=sse on personal MCP, got %v", sseUserErr)
	}

	// =========================================================================
	// 5b. [P1-8] Legacy SSE-Disabled MCP Recovery via Persistent /test Endpoint
	// =========================================================================
	// Simulate a migrated legacy SSE server (disabled + last_error set) for both Admin Shared and User Personal MCP,
	// then verify persistent /test clears last_error, populates tools, and allows re-enabling!
	legacyShared, err := ownerDesktop.AdminCreateMCPServer(ctx, protocol.CreateMCPServerRequest{
		Name:           "Legacy Migrated Shared",
		EndpointURL:    mockMCP.server.URL + "/mcp/docs",
		Transport:      protocol.MCPTransportStreamableHTTP,
		AllowPrivateIP: true,
		AuthType:       protocol.MCPAuthBearer,
		AuthSecret:     "v26-mock-access-token",
	})
	if err != nil {
		t.Fatalf("AdminCreateMCPServer for P1-8: %v", err)
	}
	legacySharedRow, err := memStore.GetMCPServerByID(ctx, legacyShared.ID)
	if err != nil {
		t.Fatalf("GetMCPServerByID: %v", err)
	}
	legacySharedRow.IsEnabled = false
	legacySharedRow.LastError = model.LegacySSEMigrationDefaultNotice
	if _, err := memStore.UpdateMCPServer(ctx, legacySharedRow); err != nil {
		t.Fatalf("seed legacy SSE disabled state: %v", err)
	}
	adminTestRes, err := ownerDesktop.AdminTestMCPServer(ctx, legacyShared.ID)
	if err != nil || !adminTestRes.OK || adminTestRes.ToolCount == 0 {
		t.Fatalf("P1-8: AdminTestMCPServer failed: resp=%+v err=%v", adminTestRes, err)
	}
	recoveredShared, err := memStore.GetMCPServerByID(ctx, legacyShared.ID)
	if err != nil || recoveredShared.LastError != "" || recoveredShared.LastSyncedAt == nil || recoveredShared.ToolCount == 0 {
		t.Fatalf("P1-8: expected persistent AdminTestMCPServer to clear last_error and persist tools, got %+v err=%v", recoveredShared, err)
	}

	legacyPersonal, err := aliceDesktop.CreateUserMCPServer(ctx, protocol.CreateMCPServerRequest{
		Name:           "Legacy Migrated Personal",
		EndpointURL:    mockMCP.server.URL + "/mcp/docs",
		Transport:      protocol.MCPTransportStreamableHTTP,
		AllowPrivateIP: true,
		AuthType:       protocol.MCPAuthBearer,
		AuthSecret:     "v26-mock-access-token",
	})
	if err != nil {
		t.Fatalf("CreateUserMCPServer for P1-8: %v", err)
	}
	legacyPersonalRow, err := memStore.GetMCPServerByID(ctx, legacyPersonal.ID)
	if err != nil {
		t.Fatalf("GetMCPServerByID personal: %v", err)
	}
	legacyPersonalRow.IsEnabled = false
	legacyPersonalRow.LastError = model.LegacySSEMigrationDefaultNotice
	if _, err := memStore.UpdateMCPServer(ctx, legacyPersonalRow); err != nil {
		t.Fatalf("seed personal legacy SSE disabled state: %v", err)
	}
	userTestRes, err := aliceDesktop.TestUserMCPServer(ctx, legacyPersonal.ID)
	if err != nil || !userTestRes.OK || userTestRes.ToolCount == 0 {
		t.Fatalf("P1-8: TestUserMCPServer failed: resp=%+v err=%v", userTestRes, err)
	}
	recoveredPersonal, err := memStore.GetMCPServerByID(ctx, legacyPersonal.ID)
	if err != nil || recoveredPersonal.LastError != "" || recoveredPersonal.LastSyncedAt == nil || recoveredPersonal.ToolCount == 0 {
		t.Fatalf("P1-8: expected persistent TestUserMCPServer to clear last_error and persist tools, got %+v err=%v", recoveredPersonal, err)
	}

	// =========================================================================
	// 6. web_fetch SSRF Physical Isolation While MCP allow_private_ip=true Is Active
	// =========================================================================
	webSvc := webtools.NewService(memStore, cfg.JWTSecret)
	for _, target := range []string{
		mockMCP.server.URL + "/secret",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
	} {
		if _, fErr := webSvc.Fetch(ctx, target, "", store.Model{}); fErr == nil {
			t.Fatalf("web_fetch MUST stay strictly isolated from MCP allow_private_ip and block %q", target)
		}
	}
	if mockMCP.secretHits.Load() != 0 {
		t.Fatalf("web_fetch leaked an outbound request to local loopback /secret (%d hits)!", mockMCP.secretHits.Load())
	}

	// Clean up by deleting dynamic OAuth app through Admin API and verifying empty state.
	if err := ownerDesktop.AdminDeleteOAuthApp(ctx, createdApp.ID); err != nil {
		t.Fatalf("AdminDeleteOAuthApp: %v", err)
	}
	listAfterDel, err := ownerDesktop.Client.AdminListOAuthApps(ctx)
	if err != nil || len(listAfterDel.Apps) != 0 {
		t.Fatalf("expected 0 apps after AdminDeleteOAuthApp, got %+v err=%v", listAfterDel, err)
	}
}
