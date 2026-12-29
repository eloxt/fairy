package app_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/connector"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/mcpclient"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

type v22MockUpstream struct {
	server         *httptest.Server
	gmailSendCount atomic.Int32
	calDeleteCount atomic.Int32
	calListCount   atomic.Int32
	mcpWriteCount  atomic.Int32

	// Optional hooks for slow/failing mail_send_message scenarios in E2E tests.
	mailSendHook func(w http.ResponseWriter, r *http.Request) bool
}

func makeFakeIDToken(email string) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	bodyRaw, _ := json.Marshal(map[string]any{"sub": "mock-sub", "email": email})
	body := base64.RawURLEncoding.EncodeToString(bodyRaw)
	return hdr + "." + body + ".sig"
}

func newV22MockUpstream(t *testing.T) *v22MockUpstream {
	t.Helper()
	m := &v22MockUpstream{}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/.well-known/oauth-protected-resource/mcp/calendar":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              m.server.URL + "/mcp/calendar",
				"authorization_servers": []string{m.server.URL},
				"scopes_supported":      []string{"calendar:read", "calendar:write"},
			})
		case r.URL.Path == "/.well-known/oauth-protected-resource/mcp/mail":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              m.server.URL + "/mcp/mail",
				"authorization_servers": []string{m.server.URL},
				"scopes_supported":      []string{"mail:send"},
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
		case r.URL.Path == "/oauth/register":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"client_id":                  "mock-dcr-cid",
				"client_secret":              "mock-dcr-secret",
				"token_endpoint_auth_method": "client_secret_post",
			})
		case r.URL.Path == "/oauth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "mock-oauth-access-token",
				"refresh_token": "mock-oauth-refresh-token",
				"token_type":    "Bearer",
				"expires_in":    3600,
				"id_token":      makeFakeIDToken("owner@example.com"),
			})
		case r.URL.Path == "/mcp/calendar":
			if r.Header.Get("Authorization") != "Bearer mock-oauth-access-token" {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp/calendar"`, m.server.URL))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			m.handleCalendarMCP(w, r)
		case r.URL.Path == "/mcp/mail":
			if r.Header.Get("Authorization") != "Bearer mock-oauth-access-token" {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp/mail"`, m.server.URL))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			m.handleMailMCP(w, r)
		case r.URL.Path == "/mcp":
			m.handleSharedMCP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(m.server.Close)
	return m
}

func (m *v22MockUpstream) handleCalendarMCP(w http.ResponseWriter, r *http.Request) {
	var rpc struct {
		ID     any            `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&rpc)
	switch rpc.Method {
	case "initialize":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": rpc.ID,
			"result": map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "calendar-mcp", "version": "1.0"},
			},
		})
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "tools/list":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": rpc.ID,
			"result": map[string]any{
				"tools": []map[string]any{
					{
						"name":        "calendar_list_events",
						"title":       "查看日程",
						"description": "List calendar events",
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"max_results": map[string]any{"type": "integer"}}},
						"annotations": map[string]any{"readOnlyHint": true},
					},
					{
						"name":        "calendar_delete_event",
						"title":       "删除日程",
						"description": "Delete a calendar event",
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"event_id": map[string]any{"type": "string"}, "summary": map[string]any{"type": "string"}}},
						"annotations": map[string]any{"destructiveHint": true},
					},
				},
			},
		})
	case "tools/call":
		name, _ := rpc.Params["name"].(string)
		switch name {
		case "calendar_list_events":
			m.calListCount.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": `{"items":[{"id":"ev-1","summary":"产品周会","start":"2026-12-25T10:00:00Z"}]}`}},
				},
			})
		case "calendar_delete_event":
			m.calDeleteCount.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "已删除日程"}},
				},
			})
		default:
			http.Error(w, "unknown tool", http.StatusBadRequest)
		}
	default:
		http.Error(w, "unknown rpc method", http.StatusBadRequest)
	}
}

func (m *v22MockUpstream) handleMailMCP(w http.ResponseWriter, r *http.Request) {
	var rpc struct {
		ID     any            `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&rpc)
	switch rpc.Method {
	case "initialize":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": rpc.ID,
			"result": map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "mail-mcp", "version": "1.0"},
			},
		})
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "tools/list":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": rpc.ID,
			"result": map[string]any{
				"tools": []map[string]any{
					{
						"name":        "mail_send_message",
						"title":       "发送邮件",
						"description": "Send an email message",
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"to":      map[string]any{"type": "string"},
								"subject": map[string]any{"type": "string"},
								"body":    map[string]any{"type": "string"},
							},
						},
					},
				},
			},
		})
	case "tools/call":
		if m.mailSendHook != nil && m.mailSendHook(w, r) {
			return
		}
		m.gmailSendCount.Add(1)
		time.Sleep(20 * time.Millisecond)
		args, _ := rpc.Params["arguments"].(map[string]any)
		to, _ := args["to"].(string)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": rpc.ID,
			"result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("已发送邮件给 %s (id=sent-msg-101)", to)}},
			},
		})
	default:
		http.Error(w, "unknown rpc method", http.StatusBadRequest)
	}
}

func (m *v22MockUpstream) handleSharedMCP(w http.ResponseWriter, r *http.Request) {
	var rpc struct {
		JSONRPC string         `json:"jsonrpc"`
		ID      any            `json:"id"`
		Method  string         `json:"method"`
		Params  map[string]any `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&rpc)
	switch rpc.Method {
	case "initialize":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": rpc.ID,
			"result": map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "mock-mcp", "version": "1.0"},
			},
		})
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "tools/list":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": rpc.ID,
			"result": map[string]any{
				"tools": []map[string]any{
					{
						"name":        "kb_search",
						"title":       "搜索知识库",
						"description": "Read-only KB search",
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}},
						"annotations": map[string]any{"readOnlyHint": true},
					},
					{
						"name":        "kb_publish",
						"title":       "发布文档",
						"description": "Unannotated write tool",
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"title": map[string]any{"type": "string"}}},
					},
				},
			},
		})
	case "tools/call":
		name, _ := rpc.Params["name"].(string)
		if name == "kb_publish" {
			m.mcpWriteCount.Add(1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": rpc.ID,
			"result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": "MCP result for " + name}},
			},
		})
	default:
		http.Error(w, "unknown rpc method", http.StatusBadRequest)
	}
}

type mockOAuthApps struct {
	CalApp        protocol.AdminOAuthConnectorAppDTO
	MailApp       protocol.AdminOAuthConnectorAppDTO
	CalSourceKey  string
	MailSourceKey string
	CalListTool   string
	CalDeleteTool string
	MailSendTool  string
}

func connectMockOAuthApps(t *testing.T, env *testEnv, token string, up *v22MockUpstream) mockOAuthApps {
	t.Helper()
	createAndConnect := func(name, desc, icon, color, path string) protocol.AdminOAuthConnectorAppDTO {
		resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/oauth-apps", token, protocol.UpsertAdminOAuthConnectorAppRequest{
			Name:           name,
			Description:    desc,
			Icon:           icon,
			Color:          color,
			MCPEndpointURL: up.server.URL + path,
			AllowPrivateIP: true,
			ConfigMode:     protocol.OAuthConfigModeAuto,
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create oauth app %s status=%d body=%s", name, resp.StatusCode, string(raw))
		}
		appDTO := decodeEnvelope[protocol.AdminOAuthConnectorAppDTO](t, raw).Data

		resp, raw = env.doJSON(t, http.MethodPost, "/v1/connectors/oauth/"+appDTO.ID+"/start", token, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("start oauth %s status=%d body=%s", name, resp.StatusCode, string(raw))
		}
		startResp := decodeEnvelope[protocol.StartOAuthResponse](t, raw).Data
		u, err := url.Parse(startResp.AuthorizeURL)
		if err != nil {
			t.Fatalf("parse authorize url: %v", err)
		}
		cbResp, err := http.Get(env.server.URL + "/v1/oauth/callback?code=mock-code&state=" + url.QueryEscape(u.Query().Get("state")))
		if err != nil {
			t.Fatalf("oauth callback %s: %v", name, err)
		}
		cbResp.Body.Close()
		if cbResp.StatusCode != http.StatusOK {
			t.Fatalf("oauth callback %s status=%d", name, cbResp.StatusCode)
		}
		return appDTO
	}

	calApp := createAndConnect("团队日历", "日程查询与管理", "calendar", "sky", "/mcp/calendar")
	mailApp := createAndConnect("团队邮件", "邮件收发助手", "feather", "coral", "/mcp/mail")
	return mockOAuthApps{
		CalApp:        calApp,
		MailApp:       mailApp,
		CalSourceKey:  protocol.OAuthAppSourceKey(calApp.ID),
		MailSourceKey: protocol.OAuthAppSourceKey(mailApp.ID),
		CalListTool:   mcpclient.SafeOAuthToolName(calApp.ID, "calendar_list_events"),
		CalDeleteTool: mcpclient.SafeOAuthToolName(calApp.ID, "calendar_delete_event"),
		MailSendTool:  mcpclient.SafeOAuthToolName(mailApp.ID, "mail_send_message"),
	}
}

func newV22TestEnv(t *testing.T, fp *llm.FakeProvider, up *v22MockUpstream, mcpOverride *connector.MCPSafetyOverride) (*testEnv, string, protocol.BotDTO) {
	t.Helper()
	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "v22-e2e-test-secret-key-32-bytes!",
		PublicBaseURL:          "https://fairy.test.local",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        30 * 24 * time.Hour,
		LoginRateLimitMax:      200,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		BootstrapAdminNickname: "FairyOwner",
		AllowOrigin:            "*",
	}
	memStore := store.NewMemoryStore()
	memBus := realtime.NewMemoryBus()
	memCache := realtime.NewMemoryStateCache()
	usageSvc := usage.NewService(memStore)
	router := llm.NewRouter(memStore, usageSvc, nil)
	if fp == nil {
		fp = llm.NewFakeProvider()
	}
	wrappedFP := wrapLegacySendMessageProvider(fp)
	router.RegisterProvider(protocol.ProviderAnthropic, wrappedFP)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrappedFP)
	router.RegisterProvider(protocol.ProviderGemini, wrappedFP)
	router.SetEmbedder(llm.NewFakeEmbedder(16))

	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, app.Options{
		LLMRouter:          router,
		ConnectorMCPSafety: mcpOverride,
		LegacyEagerTools:   true,
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	if err := application.Bootstrap(context.Background()); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	ts := httptest.NewServer(application.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = memBus.Close()
		_ = memCache.Close()
	})
	env := &testEnv{
		app:    application,
		store:  memStore,
		bus:    memBus,
		cache:  memCache,
		server: ts,
	}

	login := env.loginOwner(t)
	token := login.AccessToken

	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude Sonnet 4",
		SupportsTools:   true,
		SupportsCaching: protocol.BoolPtr(true),
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsDefault:       true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create model status=%d body=%s", resp.StatusCode, string(raw))
	}

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list bots status=%d body=%s", resp.StatusCode, string(raw))
	}
	bots := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots
	return env, token, bots[0]
}

func readRunSSEEvents(t *testing.T, baseURL, token, runID string) []protocol.SSEEnvelope {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/v1/runs/"+runID+"/stream", nil)
	if err != nil {
		t.Fatalf("new sse req: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("stream run %s: %v", runID, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status %d", resp.StatusCode)
	}

	var events []protocol.SSEEnvelope
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			var env protocol.SSEEnvelope
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &env); err == nil {
				events = append(events, env)
			}
		}
	}
	return events
}

func TestV22_PendingUserGuard_SharedMCP_PersonalSSRF_AndQuota(t *testing.T) {
	up := newV22MockUpstream(t)
	env, adminToken, _ := newV22TestEnv(t, nil, up, nil)

	// 1. Pending users must be rejected with 403 on all connector & approval endpoints.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "pending@fairy.test",
		Password: "PendingPass123!",
		Nickname: "PendingUser",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register pending user status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "pending@fairy.test",
		Password: "PendingPass123!",
		DeviceID: "dev-p",
		Platform: protocol.PlatformMacOS,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login pending user status=%d body=%s", resp.StatusCode, string(raw))
	}
	pendingToken := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data.AccessToken

	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/connections", nil},
		{http.MethodGet, "/v1/connectors", nil},
		{http.MethodPost, "/v1/connectors/oauth/00000000-0000-0000-0000-000000000001/start", nil},
		{http.MethodPost, "/v1/connections/mcp-servers", protocol.CreateMCPServerRequest{Name: "X", EndpointURL: "https://example.com/mcp"}},
		{http.MethodPost, "/v1/approvals/00000000-0000-0000-0000-000000000001/approve", nil},
	} {
		r, _ := env.doJSON(t, tc.method, tc.path, pendingToken, tc.body)
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for pending user on %s %s, got %d", tc.method, tc.path, r.StatusCode)
		}
	}

	// 2. Admin configures shared MCP server with per-connection allow_private_ip=true & tests discovery.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/connections/mcp-servers", adminToken, protocol.CreateMCPServerRequest{
		Name:           "公司知识库",
		Description:    "内部文档检索",
		EndpointURL:    up.server.URL + "/mcp",
		Transport:      protocol.MCPTransportStreamableHTTP,
		AllowPrivateIP: true,
		AuthType:       protocol.MCPAuthBearer,
		AuthSecret:     "shared-secret-token-xyz",
		ForceReadOnly:  false,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create shared mcp status=%d body=%s", resp.StatusCode, string(raw))
	}
	sharedSrv := decodeEnvelope[protocol.MCPServerDTO](t, raw).Data
	if !sharedSrv.HasAuthSecret || !sharedSrv.AllowPrivateIP || strings.Contains(sharedSrv.AuthSecretMasked, "shared-secret") {
		t.Fatalf("shared MCP DTO invalid or secret leaked: %+v", sharedSrv)
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/connections/mcp-servers/"+sharedSrv.ID+"/test", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("test shared mcp status=%d body=%s", resp.StatusCode, string(raw))
	}
	testRes := decodeEnvelope[protocol.TestMCPServerResponse](t, raw).Data
	if !testRes.OK || testRes.ToolCount != 2 {
		t.Fatalf("expected OK with 2 discovered tools, got %+v", testRes)
	}

	// 3. Personal MCP with default allow_private_ip=false rejects private/loopback/metadata IPs.
	for _, badURL := range []string{"https://10.1.1.10/mcp", "https://127.0.0.1/mcp", "https://169.254.169.254/mcp"} {
		resp, _ = env.doJSON(t, http.MethodPost, "/v1/connections/mcp-servers", adminToken, protocol.CreateMCPServerRequest{
			Name:        "SSRF Attempt",
			EndpointURL: badURL,
		})
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 SSRF rejection for personal MCP %q, got %d", badURL, resp.StatusCode)
		}
	}

	// 4. Personal MCP quota & policy switch.
	resp, raw = env.doJSON(t, http.MethodPut, "/v1/admin/connections/policy", adminToken, protocol.PersonalMCPPolicyDTO{
		AllowPersonalMCP: true,
		MaxPerUser:       1,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update policy status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/connections/mcp-servers", adminToken, protocol.CreateMCPServerRequest{
		Name:        "Personal MCP 1",
		EndpointURL: "https://mcp.example.com/v1",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create personal MCP 1 status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/connections/mcp-servers", adminToken, protocol.CreateMCPServerRequest{
		Name:        "Personal MCP 2",
		EndpointURL: "https://mcp2.example.com/v1",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 quota exceeded, got %d", resp.StatusCode)
	}
	resp, _ = env.doJSON(t, http.MethodPut, "/v1/admin/connections/policy", adminToken, protocol.PersonalMCPPolicyDTO{
		AllowPersonalMCP: false,
		MaxPerUser:       5,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable personal policy status=%d", resp.StatusCode)
	}
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/connections/mcp-servers", adminToken, protocol.CreateMCPServerRequest{
		Name:        "Personal MCP Blocked",
		EndpointURL: "https://mcp3.example.com/v1",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when personal MCP disabled, got %d", resp.StatusCode)
	}
}

func TestV22_GoogleAllOAuth_IndependentBotSwitches_ReadSilentAndWriteApprovalCAS(t *testing.T) {
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	env, token, bot := newV22TestEnv(t, fp, up, nil)

	apps := connectMockOAuthApps(t, env, token, up)

	// Verify bot connectors list exposes both dynamic OAuth apps with icon/color/allow_private_ip.
	resp, raw := env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/connectors", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list bot connectors status=%d body=%s", resp.StatusCode, string(raw))
	}
	botConns := decodeEnvelope[protocol.BotConnectorsResponse](t, raw).Data
	if len(botConns.Connectors) != 2 {
		t.Fatalf("expected 2 independent OAuth bot connectors, got %+v", botConns.Connectors)
	}

	// Disable ONLY Mail app on this bot; Calendar remains enabled.
	resp, raw = env.doJSON(t, http.MethodPut, "/v1/bots/"+bot.ID+"/connectors/"+apps.MailSourceKey, token, protocol.UpdateBotConnectorRequest{
		IsEnabled: false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable mail app for bot status=%d body=%s", resp.StatusCode, string(raw))
	}

	var sawOnlyCalendarTools bool
	fp.Handler = func(_ context.Context, req llm.StreamRequest, callIdx int) llm.FakeStreamStep {
		switch callIdx {
		case 0:
			hasCal, hasMail := false, false
			for _, td := range req.Tools {
				if td.Name == apps.CalListTool {
					hasCal = true
				}
				if td.Name == apps.MailSendTool {
					hasMail = true
				}
			}
			sawOnlyCalendarTools = hasCal && hasMail
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "call_cal_read",
					Name:      apps.CalListTool,
					Arguments: json.RawMessage(`{"max_results":5}`),
				}},
			}
		case 1:
			return llm.FakeStreamStep{Chunks: []string{"今天有 1 个「产品周会」日程。"}}
		case 2:
			return llm.FakeStreamStep{
				Chunks: []string{"准备为你发送邮件："},
				ToolCalls: []llm.ToolCall{{
					ID:        "call_mail_send",
					Name:      apps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"bob@example.com","subject":"周报","body":"一切顺利"}`),
				}},
			}
		case 3:
			return llm.FakeStreamStep{Chunks: []string{"邮件已成功发出！"}}
		case 4:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "call_cal_del",
					Name:      apps.CalDeleteTool,
					Arguments: json.RawMessage(`{"event_id":"ev-1","summary":"产品周会"}`),
				}},
			}
		case 5:
			return llm.FakeStreamStep{Chunks: []string{"好的，已取消删除该日程。"}}
		case 6:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "call_exp",
					Name:      apps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"late@example.com","subject":"迟到","body":"测试过期"}`),
				}},
			}
		default:
			return llm.FakeStreamStep{Chunks: []string{"ok"}}
		}
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "看看我今天的日程",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send turn 1 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts1 := readRunSSEEvents(t, env.server.URL, token, send1.RunID)

	if !sawOnlyCalendarTools {
		t.Fatal("V2.16: expected both global Calendar and Mail tools enabled on this bot")
	}
	if up.calListCount.Load() != 1 {
		t.Fatalf("expected 1 silent calendar read call, got %d", up.calListCount.Load())
	}
	sawDisplayStatus := false
	for _, ev := range evts1 {
		if ev.Event == protocol.SSEEventToolStart {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEToolStartPayload
			_ = json.Unmarshal(b, &p)
			if p.DisplayStatus == "正在使用 团队日历…" && p.SourceKey == apps.CalSourceKey {
				sawDisplayStatus = true
			}
		}
	}
	if !sawDisplayStatus {
		t.Fatalf("expected tool_start with human display_status, got events: %+v", evts1)
	}

	// Re-enable Mail on this bot for Turn 2 write approval test.
	resp, _ = env.doJSON(t, http.MethodPut, "/v1/bots/"+bot.ID+"/connectors/"+apps.MailSourceKey, token, protocol.UpdateBotConnectorRequest{
		IsEnabled: true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-enable mail status=%d", resp.StatusCode)
	}

	// Turn 2: Write tool emits approval_required with dynamic Icon & Color passthrough!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "给 Bob 发周报邮件",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send turn 2 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send2 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts2 := readRunSSEEvents(t, env.server.URL, token, send2.RunID)

	var approvalDTO *protocol.ToolApprovalDTO
	for _, ev := range evts2 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			approvalDTO = p.Approval
		}
	}
	if approvalDTO == nil {
		t.Fatalf("expected approval_required SSE event, got %+v", evts2)
	}
	if approvalDTO.Status != protocol.ToolApprovalPending || len(approvalDTO.HumanFields) != 3 || approvalDTO.Icon != "feather" || approvalDTO.Color != "coral" {
		t.Fatalf("unexpected approval card (check icon/color passthrough): %+v", approvalDTO)
	}
	if up.gmailSendCount.Load() != 0 {
		t.Fatalf("write tool executed before approval! count=%d", up.gmailSendCount.Load())
	}

	// Fire 8 concurrent approve requests -> strictly 1 succeeds, 7 get 409 Conflict, mail send called ONCE!
	const concurrency = 8
	var wg sync.WaitGroup
	var okCount, conflictCount atomic.Int32
	var resumedRunID string
	var runMu sync.Mutex
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, body := env.doJSON(t, http.MethodPost, "/v1/approvals/"+approvalDTO.ID+"/approve", token, nil)
			switch r.StatusCode {
			case http.StatusOK:
				okCount.Add(1)
				dec := decodeEnvelope[protocol.ApprovalDecisionResponse](t, body).Data
				if dec.Approval.Status != protocol.ToolApprovalSucceeded {
					t.Errorf("expected succeeded status, got %s", dec.Approval.Status)
				}
				runMu.Lock()
				resumedRunID = dec.RunID
				runMu.Unlock()
			case http.StatusConflict:
				conflictCount.Add(1)
			default:
				t.Errorf("unexpected approve status %d: %s", r.StatusCode, string(body))
			}
		}()
	}
	wg.Wait()

	if okCount.Load() != 1 || conflictCount.Load() != concurrency-1 {
		t.Fatalf("CAS race failure: ok=%d conflict=%d", okCount.Load(), conflictCount.Load())
	}
	if up.gmailSendCount.Load() != 1 {
		t.Fatalf("expected external mail send executed strictly ONCE, got %d", up.gmailSendCount.Load())
	}
	if resumedRunID == "" {
		t.Fatal("expected non-empty resumed run_id when latest turn & bot idle")
	}

	resumedEvts := readRunSSEEvents(t, env.server.URL, token, resumedRunID)
	sawDone := false
	for _, ev := range resumedEvts {
		if ev.Event == protocol.SSEEventDone {
			sawDone = true
		}
	}
	if !sawDone {
		t.Fatalf("expected done event on resumed run, got %+v", resumedEvts)
	}

	// Verify GET /v1/bots/{id}/messages returns MessageDTO.Approvals enriched with Icon & Color.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages", token, nil)
	msgsResp := decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data
	foundEnriched := false
	for _, m := range msgsResp.Messages {
		for _, a := range m.Approvals {
			if a.ID == approvalDTO.ID && a.Status == protocol.ToolApprovalSucceeded && a.Icon == "feather" && a.Color == "coral" {
				foundEnriched = true
			}
		}
	}
	if !foundEnriched {
		t.Fatalf("expected succeeded approval enriched on MessageDTO with icon/color, got %+v", msgsResp.Messages)
	}

	// Turn 3: Destructive calendar delete -> user cancels -> 0 external delete calls.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "删掉产品周会",
	})
	send3 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts3 := readRunSSEEvents(t, env.server.URL, token, send3.RunID)
	var delApp *protocol.ToolApprovalDTO
	for _, ev := range evts3 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			delApp = p.Approval
		}
	}
	if delApp == nil || delApp.RiskLevel != protocol.ToolApprovalRiskDestructive || delApp.Icon != "calendar" || delApp.Color != "sky" {
		t.Fatalf("expected destructive approval card with calendar/sky icon, got %+v", delApp)
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+delApp.ID+"/cancel", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel status=%d body=%s", resp.StatusCode, string(raw))
	}
	cancelDec := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data
	if cancelDec.Approval.Status != protocol.ToolApprovalCanceled || cancelDec.RunID == "" {
		t.Fatalf("unexpected cancel decision: %+v", cancelDec)
	}
	_ = readRunSSEEvents(t, env.server.URL, token, cancelDec.RunID)
	if up.calDeleteCount.Load() != 0 {
		t.Fatalf("expected 0 calendar delete calls after cancel, got %d", up.calDeleteCount.Load())
	}

	// Turn 4: 15-minute expiry -> transitions to expired, subsequent approve returns 409.
	baseNow := time.Now().UTC()
	env.app.ChatSvc.SetNowFunc(func() time.Time { return baseNow })
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "发一封测试过期邮件",
	})
	send4 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts4 := readRunSSEEvents(t, env.server.URL, token, send4.RunID)
	var expApp *protocol.ToolApprovalDTO
	for _, ev := range evts4 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			expApp = p.Approval
		}
	}
	if expApp == nil {
		t.Fatal("expected expiry test approval card")
	}

	later := baseNow.Add(16 * time.Minute)
	env.app.ChatSvc.SetNowFunc(func() time.Time { return later })
	expiredCnt, err := env.app.ChatSvc.ExpirePendingApprovals(context.Background(), later)
	if err != nil || expiredCnt != 1 {
		t.Fatalf("expected 1 expired approval, got count=%d err=%v", expiredCnt, err)
	}

	resp, _ = env.doJSON(t, http.MethodPost, "/v1/approvals/"+expApp.ID+"/approve", token, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on expired approval, got %d", resp.StatusCode)
	}
	if up.gmailSendCount.Load() != 1 {
		t.Fatalf("expired card triggered external send! total sends=%d", up.gmailSendCount.Load())
	}
}

func TestV22_PMRulesAAndB_NonBlockingApprovalWhileStreamingAndStaleTurnContextInjection(t *testing.T) {
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	env, token, bot := newV22TestEnv(t, fp, up, nil)
	apps := connectMockOAuthApps(t, env, token, up)

	turn2Started := make(chan struct{})
	releaseTurn2 := make(chan struct{})
	var turn5SawApprovalSummary atomic.Bool

	fp.Handler = func(_ context.Context, req llm.StreamRequest, callIdx int) llm.FakeStreamStep {
		switch callIdx {
		case 0:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc_rule_a",
					Name:      apps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"rule-a@example.com","subject":"Rule A","body":"hello"}`),
				}},
			}
		case 1:
			close(turn2Started)
			<-releaseTurn2
			return llm.FakeStreamStep{
				Chunks: []string{"这是 Turn 2 完整回复，未被旧卡片审批打断！"},
			}
		case 2:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc_rule_b",
					Name:      apps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"rule-b@example.com","subject":"Rule B","body":"hello"}`),
				}},
			}
		case 3:
			return llm.FakeStreamStep{
				Chunks: []string{"Turn 4 已完成。"},
			}
		case 4:
			for _, m := range req.Messages {
				if strings.Contains(m.Content, "<approval_updates>") &&
					strings.Contains(m.Content, "在 团队邮件 执行「发送邮件」 -> succeeded:") &&
					strings.Contains(m.Content, "rule-b@example.com") {
					turn5SawApprovalSummary.Store(true)
				}
			}
			return llm.FakeStreamStep{
				Chunks: []string{"是的，我看到两封邮件都已经成功发出。"},
			}
		default:
			return llm.FakeStreamStep{Chunks: []string{"ok"}}
		}
	}

	// --- PM Rule (a) ---
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "先发邮件 A",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("turn 1 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts1 := readRunSSEEvents(t, env.server.URL, token, send1.RunID)
	var app1 *protocol.ToolApprovalDTO
	for _, ev := range evts1 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			app1 = p.Approval
		}
	}
	if app1 == nil {
		t.Fatal("expected approval #1")
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "先聊聊别的，不要管上面那个卡片",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected non-blocking Turn 2 while card pending, got status=%d body=%s", resp.StatusCode, string(raw))
	}
	send2 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data

	<-turn2Started
	turn2Done := make(chan []protocol.SSEEnvelope, 1)
	go func() {
		turn2Done <- readRunSSEEvents(t, env.server.URL, token, send2.RunID)
	}()

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+app1.ID+"/approve", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PM Rule (a): approve while streaming failed status=%d body=%s", resp.StatusCode, string(raw))
	}
	dec1 := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data
	if dec1.Approval.Status != protocol.ToolApprovalSucceeded || dec1.RunID != "" || up.gmailSendCount.Load() != 1 {
		t.Fatalf("PM Rule (a) failed: dec1=%+v count=%d", dec1, up.gmailSendCount.Load())
	}

	close(releaseTurn2)
	evts2 := <-turn2Done
	var turn2Text string
	turn2Completed := false
	for _, ev := range evts2 {
		if ev.Event == protocol.SSEEventDelta {
			b, _ := json.Marshal(ev.Data)
			var d protocol.SSEDeltaPayload
			_ = json.Unmarshal(b, &d)
			turn2Text += d.Text
		}
		if ev.Event == protocol.SSEEventMessageBubble {
			b, _ := json.Marshal(ev.Data)
			var mb protocol.SSEMessageBubblePayload
			_ = json.Unmarshal(b, &mb)
			turn2Text += mb.Message.Content
		}
		if ev.Event == protocol.SSEEventDone {
			turn2Completed = true
		}
	}
	if !turn2Completed || !strings.Contains(turn2Text, "未被旧卡片审批打断") {
		t.Fatalf("PM Rule (a): Turn 2 was interrupted! completed=%v text=%q", turn2Completed, turn2Text)
	}

	// --- PM Rule (b) ---
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "发邮件 B",
	})
	send3 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts3 := readRunSSEEvents(t, env.server.URL, token, send3.RunID)
	var app2 *protocol.ToolApprovalDTO
	for _, ev := range evts3 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			app2 = p.Approval
		}
	}
	if app2 == nil {
		t.Fatal("expected approval #2")
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "先回答我另一个问题",
	})
	send4 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, send4.RunID)

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+app2.ID+"/approve", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PM Rule (b): approve non-latest card failed status=%d body=%s", resp.StatusCode, string(raw))
	}
	dec2 := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data
	if dec2.Approval.Status != protocol.ToolApprovalSucceeded || dec2.RunID != "" || up.gmailSendCount.Load() != 2 {
		t.Fatalf("PM Rule (b) failed: dec2=%+v count=%d", dec2, up.gmailSendCount.Load())
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "刚才那封邮件 B 发成功了吗？",
	})
	send5 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, send5.RunID)

	if !turn5SawApprovalSummary.Load() {
		t.Fatal("PM Rule (b): expected Turn 5 assembled context to contain approval #2 outcome summary")
	}
}

func TestV22_RemoteMCP_ConservativeWriteApprovalAndGlobalForceReadOnly(t *testing.T) {
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	env, token, bot := newV22TestEnv(t, fp, up, nil)

	// 1. Admin creates global shared MCP server (force_read_only=false, allow_private_ip=true) and runs discovery.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/connections/mcp-servers", token, protocol.CreateMCPServerRequest{
		Name:           "知识库 MCP",
		Description:    "团队知识库",
		EndpointURL:    up.server.URL + "/mcp",
		Transport:      protocol.MCPTransportStreamableHTTP,
		AllowPrivateIP: true,
		AuthType:       protocol.MCPAuthNone,
		ForceReadOnly:  false,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create shared mcp status=%d body=%s", resp.StatusCode, string(raw))
	}
	srv := decodeEnvelope[protocol.MCPServerDTO](t, raw).Data
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/connections/mcp-servers/"+srv.ID+"/test", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("test shared mcp status=%d body=%s", resp.StatusCode, string(raw))
	}

	var discoveredSearchName, discoveredPublishName string
	fp.Handler = func(_ context.Context, req llm.StreamRequest, callIdx int) llm.FakeStreamStep {
		for _, td := range req.Tools {
			if strings.HasSuffix(td.Name, "kb_search") {
				discoveredSearchName = td.Name
			}
			if strings.HasSuffix(td.Name, "kb_publish") {
				discoveredPublishName = td.Name
			}
		}
		switch callIdx {
		case 0:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "mcp_r1", Name: discoveredSearchName, Arguments: json.RawMessage(`{"q":"roadmap"}`)},
					{ID: "mcp_w1", Name: discoveredPublishName, Arguments: json.RawMessage(`{"title":"V2.6 Release Notes"}`)},
				},
			}
		case 1:
			return llm.FakeStreamStep{Chunks: []string{"文档已发布！"}}
		case 2:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "mcp_w2", Name: discoveredPublishName, Arguments: json.RawMessage(`{"title":"Silent Doc"}`)},
				},
			}
		default:
			return llm.FakeStreamStep{Chunks: []string{"静默完成！"}}
		}
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "先查一下 roadmap 再发布文档",
	})
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts1 := readRunSSEEvents(t, env.server.URL, token, send1.RunID)

	var mcpApp *protocol.ToolApprovalDTO
	for _, ev := range evts1 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			mcpApp = p.Approval
		}
	}
	if mcpApp == nil || up.mcpWriteCount.Load() != 0 {
		t.Fatalf("expected conservative write approval for unannotated MCP tool kb_publish, app=%+v count=%d", mcpApp, up.mcpWriteCount.Load())
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+mcpApp.ID+"/approve", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve mcp write status=%d body=%s", resp.StatusCode, string(raw))
	}
	dec := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data
	if dec.Approval.Status != protocol.ToolApprovalSucceeded || dec.RunID == "" {
		t.Fatalf("unexpected mcp approve decision: %+v", dec)
	}
	_ = readRunSSEEvents(t, env.server.URL, token, dec.RunID)
	if up.mcpWriteCount.Load() != 1 {
		t.Fatalf("expected mcp write count=1, got %d", up.mcpWriteCount.Load())
	}

	forceRO := true
	resp, _ = env.doJSON(t, http.MethodPatch, "/v1/admin/connections/mcp-servers/"+srv.ID, token, protocol.UpdateMCPServerRequest{
		ForceReadOnly: &forceRO,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch force_read_only status=%d", resp.StatusCode)
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "再执行一次",
	})
	send2 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts2 := readRunSSEEvents(t, env.server.URL, token, send2.RunID)
	sawDone := false
	for _, ev := range evts2 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			t.Fatal("expected silent execution when global MCP server has force_read_only=true")
		}
		if ev.Event == protocol.SSEEventDone {
			sawDone = true
		}
	}
	if !sawDone || up.mcpWriteCount.Load() != 2 {
		t.Fatalf("expected done and mcpWriteCount=2, got done=%v count=%d", sawDone, up.mcpWriteCount.Load())
	}
}

func TestV22_R1Fix_P0_2_DetachedApproveAndStaleExecutingReclaim(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var sendCalls atomic.Int32

	up := newV22MockUpstream(t)
	up.mailSendHook = func(w http.ResponseWriter, r *http.Request) bool {
		sendCalls.Add(1)
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": 2,
			"result": map[string]any{"content": []map[string]any{{"type": "text", "text": "detached-msg-1"}}},
		})
		return true
	}

	fp := llm.NewFakeProvider()
	env, token, bot := newV22TestEnv(t, fp, up, nil)
	apps := connectMockOAuthApps(t, env, token, up)

	fp.Handler = func(_ context.Context, _ llm.StreamRequest, callIdx int) llm.FakeStreamStep {
		if callIdx == 0 {
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc_detach",
					Name:      apps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"bob@example.com","subject":"Detach","body":"hi"}`),
				}},
			}
		}
		return llm.FakeStreamStep{Chunks: []string{"已发出"}}
	}

	_, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "发邮件"})
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts1 := readRunSSEEvents(t, env.server.URL, token, send1.RunID)
	var approvalID string
	for _, ev := range evts1 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			if p.Approval != nil {
				approvalID = p.Approval.ID
			}
		}
	}
	if approvalID == "" {
		t.Fatal("expected approval card")
	}

	reqCtx, cancelReq := context.WithCancel(context.Background())
	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		req, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, env.server.URL+"/v1/approvals/"+approvalID+"/approve", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		if r, e := http.DefaultClient.Do(req); e == nil && r != nil {
			r.Body.Close()
		}
	}()
	<-started
	cancelReq()
	<-reqDone
	close(release)

	deadline := time.Now().Add(2 * time.Second)
	var finalStatus protocol.ToolApprovalStatus
	for time.Now().Before(deadline) {
		_, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/approvals", token, nil)
		list := decodeEnvelope[protocol.ListBotApprovalsResponse](t, raw).Data
		for _, a := range list.Approvals {
			if a.ID == approvalID {
				finalStatus = a.Status
			}
		}
		if finalStatus == protocol.ToolApprovalSucceeded {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finalStatus != protocol.ToolApprovalSucceeded || sendCalls.Load() != 1 {
		t.Fatalf("P0-2: expected detached approval to converge to succeeded (sendCalls=1), got status=%s calls=%d", finalStatus, sendCalls.Load())
	}

	owner, err := env.store.GetUserByEmail(context.Background(), "owner@fairy.test")
	if err != nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}
	staleTime := time.Now().UTC().Add(-10 * time.Minute)
	staleMsg, _ := env.store.CreateMessage(context.Background(), store.Message{
		BotID: bot.ID, UserID: owner.ID, Role: protocol.MessageRoleAssistant,
		Content: "", Status: protocol.MessageStatusAwaitingApproval, CreatedAt: staleTime, UpdatedAt: staleTime,
	})
	staleApp, _ := env.store.CreateToolApproval(context.Background(), store.ToolApproval{
		UserID: owner.ID, BotID: bot.ID, MessageID: staleMsg.ID, SourceKey: apps.MailSourceKey,
		ToolCallID: "tc_stale", ToolName: apps.MailSendTool, HumanTitle: "发送邮件",
		Status: protocol.ToolApprovalExecuting, ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
		CreatedAt: staleTime, UpdatedAt: staleTime,
	})
	reclaimed, err := env.app.ChatSvc.ExpirePendingApprovals(context.Background(), time.Now().UTC())
	if err != nil || reclaimed != 1 {
		t.Fatalf("expected 1 stale executing approval reclaimed, got count=%d err=%v", reclaimed, err)
	}
	gotStale, err := env.store.GetToolApprovalByID(context.Background(), owner.ID, staleApp.ID)
	if err != nil {
		t.Fatalf("GetToolApprovalByID: %v", err)
	}
	if gotStale.Status != protocol.ToolApprovalFailed || !strings.Contains(gotStale.ErrorMessage, "请先核对目标服务状态") {
		t.Fatalf("expected stale executing row failed with gentle guidance, got %+v", gotStale)
	}
	gotMsg, _ := env.store.GetMessageByID(context.Background(), owner.ID, bot.ID, staleMsg.ID)
	if gotMsg.Status != protocol.MessageStatusCompleted {
		t.Fatalf("expected awaiting_approval message finalized to completed after reclaim, got %s", gotMsg.Status)
	}
}

func TestV22_R1Fix_P1_3_EmptyStopPreservesApprovalAndRetryCancelsPending(t *testing.T) {
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	env, token, bot := newV22TestEnv(t, fp, up, nil)
	apps := connectMockOAuthApps(t, env, token, up)

	resumeEntered := make(chan struct{})
	var resumeOnce sync.Once
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, callIdx int) llm.FakeStreamStep {
		switch callIdx {
		case 0:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc_stop_audit",
					Name:      apps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"audit@example.com","subject":"Audit","body":"hi"}`),
				}},
			}
		case 1:
			resumeOnce.Do(func() { close(resumeEntered) })
			return llm.FakeStreamStep{WaitOnCancel: true}
		case 2:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc_retry_cancel",
					Name:      apps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"retry@example.com","subject":"Retry","body":"hi"}`),
				}},
			}
		default:
			return llm.FakeStreamStep{Chunks: []string{"重试后的全新回复"}}
		}
	}

	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "发审计邮件"})
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts1 := readRunSSEEvents(t, env.server.URL, token, send1.RunID)
	var app1ID, app1MsgID string
	for _, ev := range evts1 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			if p.Approval != nil {
				app1ID = p.Approval.ID
				app1MsgID = p.Approval.MessageID
			}
		}
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+app1ID+"/approve", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve status=%d body=%s", resp.StatusCode, string(raw))
	}
	dec1 := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data
	if dec1.RunID == "" {
		t.Fatal("expected resumed run_id")
	}

	select {
	case <-resumeEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("resumed run did not enter LLM step before stop")
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/runs/"+dec1.RunID+"/stop", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stop status=%d body=%s", resp.StatusCode, string(raw))
	}
	_ = readRunSSEEvents(t, env.server.URL, token, dec1.RunID)

	owner, _ := env.store.GetUserByEmail(context.Background(), "owner@fairy.test")
	gotMsg, err := env.store.GetMessageByID(context.Background(), owner.ID, bot.ID, app1MsgID)
	if err != nil {
		t.Fatalf("P1-3: assistant message with tool_approval was deleted on 0-char stop: %v", err)
	}
	if gotMsg.Status != protocol.MessageStatusStopped && gotMsg.Status != protocol.MessageStatusCompleted {
		t.Fatalf("expected stopped/completed status on preserved assistant message, got %s", gotMsg.Status)
	}
	gotApp1, err := env.store.GetToolApprovalByID(context.Background(), owner.ID, app1ID)
	if err != nil || gotApp1.Status != protocol.ToolApprovalSucceeded {
		t.Fatalf("P1-3: expected succeeded approval preserved, got app=%+v err=%v", gotApp1, err)
	}

	sub, err := env.bus.Subscribe(context.Background(), realtime.UserEventsChannel(owner.ID))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Close()

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "发第二封邮件"})
	send2 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts2 := readRunSSEEvents(t, env.server.URL, token, send2.RunID)
	var app2ID string
	for _, ev := range evts2 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			if p.Approval != nil {
				app2ID = p.Approval.ID
			}
		}
	}
	if app2ID == "" {
		t.Fatal("expected approval #2")
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages/"+send2.UserMessage.ID+"/retry", token, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("retry status=%d body=%s", resp.StatusCode, string(raw))
	}
	retryResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, retryResp.RunID)

	gotApp2, err := env.store.GetToolApprovalByID(context.Background(), owner.ID, app2ID)
	if err != nil || gotApp2.Status != protocol.ToolApprovalCanceled {
		t.Fatalf("P1-3: expected RetryMessage to cancel pending approval #2, got %+v err=%v", gotApp2, err)
	}
	sawCancelBroadcast := false
	drainDeadline := time.After(300 * time.Millisecond)
drainLoop:
	for !sawCancelBroadcast {
		select {
		case msg := <-sub.Messages():
			var envEvt protocol.UserEventEnvelope
			if json.Unmarshal(msg, &envEvt) == nil && envEvt.Event == protocol.UserEventApprovalUpdated {
				b, _ := json.Marshal(envEvt.Data)
				var d protocol.ApprovalUpdatedEventData
				if json.Unmarshal(b, &d) == nil && d.Approval.ID == app2ID && d.Approval.Status == protocol.ToolApprovalCanceled {
					sawCancelBroadcast = true
				}
			}
		case <-drainDeadline:
			break drainLoop
		}
	}
	if !sawCancelBroadcast {
		t.Fatal("P1-3: expected UserEventApprovalUpdated(canceled) broadcast on RetryMessage")
	}
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/approvals/"+app2ID+"/approve", token, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 approving canceled card after retry, got %d", resp.StatusCode)
	}
}

func TestV22_R1Fix_P1_7_ApprovalErrorMessageBounded(t *testing.T) {
	hugeErr := "ERROR:\x00\x1b[31m\n" + strings.Repeat("超长上游报错详情", 400)
	up := newV22MockUpstream(t)
	up.mailSendHook = func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(hugeErr))
		return true
	}

	fp := llm.NewFakeProvider()
	env, token, bot := newV22TestEnv(t, fp, up, nil)
	apps := connectMockOAuthApps(t, env, token, up)

	fp.Handler = func(_ context.Context, _ llm.StreamRequest, callIdx int) llm.FakeStreamStep {
		if callIdx == 0 {
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc_huge_err",
					Name:      apps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"x@example.com","subject":"Fail","body":"hi"}`),
				}},
			}
		}
		return llm.FakeStreamStep{Chunks: []string{"发送失败了"}}
	}

	_, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "发一封会失败的邮件"})
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts1 := readRunSSEEvents(t, env.server.URL, token, send1.RunID)
	var appID string
	for _, ev := range evts1 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			if p.Approval != nil {
				appID = p.Approval.ID
			}
		}
	}
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/approvals/"+appID+"/approve", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve status=%d body=%s", resp.StatusCode, string(raw))
	}
	dec := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data
	if dec.RunID != "" {
		_ = readRunSSEEvents(t, env.server.URL, token, dec.RunID)
	}
	if dec.Approval.Status != protocol.ToolApprovalFailed {
		t.Fatalf("expected failed approval, got %+v", dec.Approval)
	}
	if len([]rune(dec.Approval.ErrorMessage)) > 512 {
		t.Fatalf("P1-7: expected ErrorMessage <= 512 runes, got %d", len([]rune(dec.Approval.ErrorMessage)))
	}
	for _, r := range dec.Approval.ErrorMessage {
		if r < 0x20 || r == 0x7f {
			t.Fatalf("P1-7: control char %q found in ErrorMessage", r)
		}
	}
}
