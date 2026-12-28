package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV26_ValidateOAuthAuthorizeURL_PrivateIPAndMetadataGuard(t *testing.T) {
	const prodServer = "https://fairy.eloxt.cn"
	cases := []struct {
		name           string
		authURL        string
		serverURL      string
		allowPrivateIP bool
		wantErr        bool
	}{
		// Public HTTPS
		{name: "public https allowPrivate=false", authURL: "https://oauth.example.com/authorize?state=1", serverURL: prodServer, allowPrivateIP: false, wantErr: false},
		{name: "public https allowPrivate=true", authURL: "https://oauth.example.com/authorize?state=1", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		// Public plaintext HTTP always rejected
		{name: "public http domain rejected allowPrivate=false", authURL: "http://oauth.example.com/authorize", serverURL: prodServer, allowPrivateIP: false, wantErr: true},
		{name: "public http domain rejected allowPrivate=true", authURL: "http://oauth.example.com/authorize", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "public http ip rejected allowPrivate=true", authURL: "http://8.8.8.8:8080/authorize", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		// Private / LAN / Docker HTTP gated on allowPrivateIP
		{name: "http 127.0.0.1 rejected allowPrivate=false on https prod", authURL: "http://127.0.0.1:8080/auth", serverURL: prodServer, allowPrivateIP: false, wantErr: true},
		{name: "http 127.0.0.1 allowed allowPrivate=true", authURL: "http://127.0.0.1:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		{name: "http ipv6 loopback allowed allowPrivate=true", authURL: "http://[::1]:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		{name: "http rfc1918 10.x allowed allowPrivate=true", authURL: "http://10.0.0.5:8080/realms/team/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		{name: "http rfc1918 172.16.x allowed allowPrivate=true", authURL: "http://172.16.1.20:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		{name: "http rfc1918 192.168.x allowed allowPrivate=true", authURL: "http://192.168.1.20:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		{name: "http rfc1918 192.168.x rejected allowPrivate=false", authURL: "http://192.168.1.20:8080/auth", serverURL: prodServer, allowPrivateIP: false, wantErr: true},
		{name: "http cgnat 100.64.x allowed allowPrivate=true", authURL: "http://100.64.0.5:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		{name: "http ula fd12::1 allowed allowPrivate=true", authURL: "http://[fd12:3456::1]:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		{name: "http localhost allowed allowPrivate=true", authURL: "http://localhost:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		{name: "http sub.localhost allowed allowPrivate=true", authURL: "http://dex.localhost:5556/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		{name: "http .local allowed allowPrivate=true", authURL: "http://keycloak.local:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		{name: "http host.docker.internal allowed allowPrivate=true", authURL: "http://host.docker.internal:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		{name: "http single-label docker host allowed allowPrivate=true", authURL: "http://keycloak:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: false},
		// Always-blocked cloud metadata / link-local / unspecified / multicast / reserved (even allowPrivateIP=true & even https!)
		{name: "aws/gcp metadata 169.254.169.254 http blocked", authURL: "http://169.254.169.254/latest/meta-data/", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "aws/gcp metadata 169.254.169.254 https blocked", authURL: "https://169.254.169.254/latest/meta-data/", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "ipv6 link-local fe80::1 blocked", authURL: "http://[fe80::1]/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "alibaba metadata 100.100.100.200 http blocked", authURL: "http://100.100.100.200/latest/meta-data/", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "alibaba metadata 100.100.100.200 https blocked", authURL: "https://100.100.100.200/latest/meta-data/", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "aws imdsv2 ipv6 fd00:ec2::254 blocked", authURL: "http://[fd00:ec2::254]/latest/meta-data/", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "gcp metadata.google.internal blocked", authURL: "http://metadata.google.internal/computeMetadata/v1/", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "gcp metadata.google.internal https blocked", authURL: "https://metadata.google.internal/computeMetadata/v1/", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "unspecified 0.0.0.0 blocked", authURL: "http://0.0.0.0:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "unspecified :: blocked", authURL: "http://[::]:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "multicast 224.0.0.1 blocked", authURL: "http://224.0.0.1/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "reserved 240.0.0.1 blocked", authURL: "http://240.0.0.1/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		// Dangerous schemes & userinfo
		{name: "javascript blocked even allowPrivate=true", authURL: "javascript:alert(1)", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "file blocked even allowPrivate=true", authURL: "file:///etc/passwd", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "data blocked even allowPrivate=true", authURL: "data:text/html,hi", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
		{name: "embedded userinfo blocked", authURL: "http://admin:secret@127.0.0.1:8080/auth", serverURL: prodServer, allowPrivateIP: true, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateOAuthAuthorizeURL(tc.authURL, tc.serverURL, tc.allowPrivateIP)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for url=%q allowPrivateIP=%v, got nil", tc.authURL, tc.allowPrivateIP)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("expected nil error for url=%q allowPrivateIP=%v, got %v", tc.authURL, tc.allowPrivateIP, err)
			}
		})
	}
}

func TestV26_ValidateMCPEndpointInput(t *testing.T) {
	if msg := ValidateMCPEndpointInput("https://mcp.notion.com/mcp", false); msg != "" {
		t.Fatalf("expected public https valid, got %q", msg)
	}
	if msg := ValidateMCPEndpointInput("http://127.0.0.1:8080/mcp", false); msg == "" {
		t.Fatalf("expected loopback http rejected when allowPrivateIP=false")
	}
	if msg := ValidateMCPEndpointInput("http://127.0.0.1:8080/mcp", true); msg != "" {
		t.Fatalf("expected loopback http valid when allowPrivateIP=true, got %q", msg)
	}
	if msg := ValidateMCPEndpointInput("http://mcp-jira:8080/mcp", true); msg != "" {
		t.Fatalf("expected single-label docker http valid when allowPrivateIP=true, got %q", msg)
	}
	if msg := ValidateMCPEndpointInput("http://mcp.example.com/mcp", true); msg != "公网地址请使用 https://" {
		t.Fatalf("expected public http message '公网地址请使用 https://', got %q", msg)
	}
	for _, blocked := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://[fd00:ec2::254]/mcp",
		"http://metadata.google.internal/mcp",
	} {
		msg := ValidateMCPEndpointInput(blocked, true)
		if msg == "" {
			t.Fatalf("expected always-blocked %q rejected even with allowPrivateIP=true", blocked)
		}
		for _, jargon := range []string{"SSRF", "RFC1918", "169.254", "CIDR"} {
			if strings.Contains(strings.ToUpper(msg), strings.ToUpper(jargon)) {
				t.Fatalf("validation message must not leak jargon %q: %q", jargon, msg)
			}
		}
	}
}

func TestV26_FormatUserOAuthStatusMeta(t *testing.T) {
	cases := []struct {
		name string
		item protocol.UserOAuthConnectorItemDTO
		want string
	}{
		{
			name: "connected with label not truncated",
			item: protocol.UserOAuthConnectorItemDTO{Status: protocol.OAuthStatusConnected, AccountLabel: "zane@acme.com", ToolCount: 12},
			want: "zane@acme.com",
		},
		{
			name: "connected with label and truncated",
			item: protocol.UserOAuthConnectorItemDTO{Status: protocol.OAuthStatusConnected, AccountLabel: "zane@acme.com", ToolCount: 64, ToolsTruncated: true},
			want: "zane@acme.com · 已加载前 64 项能力",
		},
		{
			name: "connected without label not truncated",
			item: protocol.UserOAuthConnectorItemDTO{Status: protocol.OAuthStatusConnected, ToolCount: 8},
			want: "已连接 · 8 项能力",
		},
		{
			name: "connected without label and truncated",
			item: protocol.UserOAuthConnectorItemDTO{Status: protocol.OAuthStatusConnected, ToolCount: 64, ToolsTruncated: true},
			want: "已连接 · 已加载前 64 项能力",
		},
		{
			name: "needs_reauth with label",
			item: protocol.UserOAuthConnectorItemDTO{Status: protocol.OAuthStatusNeedsReauth, AccountLabel: "zane@acme.com"},
			want: "zane@acme.com",
		},
		{
			name: "not_connected empty",
			item: protocol.UserOAuthConnectorItemDTO{Status: protocol.OAuthStatusNotConnected, AccountLabel: "ignored"},
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatUserOAuthStatusMeta(tc.item); got != tc.want {
				t.Fatalf("FormatUserOAuthStatusMeta = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestV26_DynamicOAuthAdminCRUDAndUserSyncLifecycle(t *testing.T) {
	var mu sync.Mutex
	apps := []protocol.AdminOAuthConnectorAppDTO{}
	toolCount := 5
	startAuthURL := "http://192.168.1.20:8080/realms/team/auth?state=lan1"
	startAllowPriv := true

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/oauth-apps":
			mu.Lock()
			cp := append([]protocol.AdminOAuthConnectorAppDTO(nil), apps...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.AdminOAuthAppsResponse{
				CallbackURL: "https://fairy.example.com/v1/oauth/callback",
				Apps:        cp,
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/oauth-apps/test":
			var req protocol.UpsertAdminOAuthConnectorAppRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.TestOAuthConnectorAppResponse{
				OK:          true,
				AuthMode:    "auto_dcr",
				SupportsDCR: true,
				Message:     "配置检测通过，已自动发现授权地址",
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/oauth-apps":
			var req protocol.UpsertAdminOAuthConnectorAppRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			dto := protocol.AdminOAuthConnectorAppDTO{
				ID:             "app-lan-1",
				Name:           req.Name,
				Description:    req.Description,
				Icon:           req.Icon,
				Color:          req.Color,
				MCPEndpointURL: req.MCPEndpointURL,
				AllowPrivateIP: req.AllowPrivateIP,
				ConfigMode:     req.ConfigMode,
				CallbackURL:    "https://fairy.example.com/v1/oauth/callback",
				ForceReadOnly:  req.ForceReadOnly,
				IsEnabled:      req.IsEnabled == nil || *req.IsEnabled,
			}
			mu.Lock()
			apps = append(apps, dto)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": dto})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/oauth-apps/app-lan-1":
			var req protocol.UpsertAdminOAuthConnectorAppRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			for i := range apps {
				if apps[i].ID == "app-lan-1" {
					apps[i].Name = req.Name
					apps[i].ForceReadOnly = req.ForceReadOnly
					if req.IsEnabled != nil {
						apps[i].IsEnabled = *req.IsEnabled
					}
				}
			}
			updated := apps[0]
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": updated})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/oauth-apps/app-lan-1/test":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.TestOAuthConnectorAppResponse{
				OK:      true,
				Message: "已保存配置检测通过",
			}})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/admin/oauth-apps/app-lan-1":
			mu.Lock()
			apps = nil
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]bool{"ok": true}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/connections/mcp-servers":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.ListMCPServersResponse{}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/connections/policy":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors":
			mu.Lock()
			tc := toolCount
			hasApp := len(apps) > 0
			mu.Unlock()
			var items []protocol.UserOAuthConnectorItemDTO
			if hasApp {
				items = []protocol.UserOAuthConnectorItemDTO{{
					AppID:          "app-lan-1",
					SourceKey:      protocol.OAuthAppSourceKey("app-lan-1"),
					Name:           "内网工单",
					Description:    "查询和更新工单",
					Icon:           "briefcase",
					Color:          "sky",
					AllowPrivateIP: true,
					Status:         protocol.OAuthStatusConnected,
					ToolCount:      tc,
				}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.ConnectionsOverviewResponse{
				OAuthConnectors: items,
				PersonalPolicy:  protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/connectors/oauth/app-lan-1/start":
			mu.Lock()
			u, priv := startAuthURL, startAllowPriv
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.StartOAuthResponse{
				AppID:          "app-lan-1",
				AuthorizeURL:   u,
				AllowPrivateIP: priv,
				ExpiresAt:      time.Now().Add(15 * time.Minute),
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/connectors/oauth/app-lan-1/sync":
			mu.Lock()
			toolCount = 14
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.SyncOAuthConnectorToolsResponse{
				OK:        true,
				ToolCount: 14,
				Connector: protocol.UserOAuthConnectorItemDTO{
					AppID:     "app-lan-1",
					SourceKey: protocol.OAuthAppSourceKey("app-lan-1"),
					Name:      "内网工单",
					Status:    protocol.OAuthStatusConnected,
					ToolCount: 14,
				},
			}})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/connectors/oauth/app-lan-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]bool{"ok": true}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/logout":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]bool{"ok": true}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
		}
	}))
	defer srv.Close()

	store, err := OpenLocalStore(filepath.Join(t.TempDir(), "v26-model.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v26", secrets, srv.Client())
	_ = client.SetTokens("tok-admin", time.Now().Add(time.Hour), "ref-admin")
	st := NewAppState(store, client, secrets)
	defer st.Shutdown()

	ctx := context.Background()
	st.SetCurrentUser(&protocol.UserDTO{ID: "admin-1", Email: "admin@fairy.test", Role: protocol.RoleAdmin, Status: protocol.UserStatusActive})
	st.SetGate(GateReady)

	// 1. LoadAdminConnections populates unified callback URL + empty apps
	if err := st.LoadAdminConnections(ctx); err != nil {
		t.Fatalf("LoadAdminConnections: %v", err)
	}
	if got := st.AdminOAuthCallbackURL.Peek(); got != "https://fairy.example.com/v1/oauth/callback" {
		t.Fatalf("AdminOAuthCallbackURL = %q", got)
	}

	// 2. Test draft + Create + Test saved + Update
	en := true
	draftReq := protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "内网工单",
		Description:    "查询和更新工单",
		Icon:           "briefcase",
		Color:          "sky",
		MCPEndpointURL: "http://192.168.1.20:8080/mcp",
		AllowPrivateIP: true,
		ConfigMode:     protocol.OAuthConfigModeAuto,
		IsEnabled:      &en,
	}
	testDraftResp, err := st.AdminTestOAuthAppDraft(ctx, draftReq)
	if err != nil || !testDraftResp.OK || !testDraftResp.SupportsDCR {
		t.Fatalf("AdminTestOAuthAppDraft: resp=%+v err=%v", testDraftResp, err)
	}
	created, err := st.AdminCreateOAuthApp(ctx, draftReq)
	if err != nil || created.ID != "app-lan-1" {
		t.Fatalf("AdminCreateOAuthApp: dto=%+v err=%v", created, err)
	}
	if len(st.AdminOAuthApps.Peek()) != 1 {
		t.Fatalf("expected 1 admin oauth app after create, got %d", len(st.AdminOAuthApps.Peek()))
	}
	savedTestResp, err := st.AdminTestOAuthApp(ctx, created.ID)
	if err != nil || !savedTestResp.OK {
		t.Fatalf("AdminTestOAuthApp: resp=%+v err=%v", savedTestResp, err)
	}
	draftReq.ForceReadOnly = true
	if _, err := st.AdminUpdateOAuthApp(ctx, created.ID, draftReq); err != nil {
		t.Fatalf("AdminUpdateOAuthApp: %v", err)
	}

	// 3. StartOAuthConnection honors allow_private_ip=true for private LAN http://, rejects when false, always blocks 169.254.169.254
	if resp, err := st.StartOAuthConnection(ctx, created.ID); err != nil || !resp.AllowPrivateIP {
		t.Fatalf("expected private LAN http authorize URL allowed when allow_private_ip=true, resp=%+v err=%v", resp, err)
	}
	mu.Lock()
	startAllowPriv = false
	mu.Unlock()
	if _, err := st.StartOAuthConnection(ctx, created.ID); err == nil {
		t.Fatalf("expected private LAN http authorize URL rejected when allow_private_ip=false")
	}
	mu.Lock()
	startAuthURL = "http://169.254.169.254/latest/meta-data/"
	startAllowPriv = true
	mu.Unlock()
	if _, err := st.StartOAuthConnection(ctx, created.ID); err == nil {
		t.Fatalf("expected cloud metadata URL always rejected even when allow_private_ip=true")
	}

	// 4. SyncOAuthConnection refreshes tools count and reloads overview
	synced, err := st.SyncOAuthConnection(ctx, created.ID)
	if err != nil || !synced.OK || synced.ToolCount != 14 || synced.Connector.ToolCount != 14 {
		t.Fatalf("SyncOAuthConnection: resp=%+v err=%v", synced, err)
	}
	if ov := st.CachedConnectionsOverview(); ov == nil || len(ov.OAuthConnectors) != 1 || ov.OAuthConnectors[0].ToolCount != 14 {
		t.Fatalf("expected refreshed overview tool count 14, got %+v", ov)
	}

	// 5. Disconnect & Delete
	if err := st.DisconnectOAuthConnection(ctx, created.ID); err != nil {
		t.Fatalf("DisconnectOAuthConnection: %v", err)
	}
	if err := st.AdminDeleteOAuthApp(ctx, created.ID); err != nil {
		t.Fatalf("AdminDeleteOAuthApp: %v", err)
	}
	if len(st.AdminOAuthApps.Peek()) != 0 {
		t.Fatalf("expected 0 admin oauth apps after delete")
	}

	// 6. Logout wipes AdminOAuthCallbackURL & caches
	st.Logout(ctx, false)
	if st.AdminOAuthCallbackURL.Peek() != "" {
		t.Fatalf("expected AdminOAuthCallbackURL cleared on Logout, got %q", st.AdminOAuthCallbackURL.Peek())
	}
	if st.CachedConnectionsOverview() != nil {
		t.Fatalf("expected CachedConnectionsOverview cleared on Logout")
	}
}

func TestR2_P0_1_DesktopURLValidationHardening(t *testing.T) {
	const prodServer = "https://fairy.eloxt.cn"

	// 1. Control characters (\r, \n, \t, \x00, \x7f) and embedded spaces MUST be rejected BEFORE trimming!
	controlAndSpaceBad := []string{
		"https://oauth.example.com/auth\n",
		"\nhttps://oauth.example.com/auth",
		"https://oauth.example.com/auth\r\nHost: evil",
		"\thttps://oauth.example.com/auth",
		"https://oauth.example.com/auth\t",
		"https://oauth.example.com/\x00auth",
		"https://oauth.example.com/\x7fauth",
		"https://oauth.example.com/auth?a=1 b=2",
		"https://oauth.example.com/a\u00a0b",
	}
	for _, raw := range controlAndSpaceBad {
		if _, err := NormalizeAndValidateOAuthAuthorizeURL(raw, prodServer, true); err == nil {
			t.Fatalf("P0-1: NormalizeAndValidateOAuthAuthorizeURL must reject %q", raw)
		}
		if msg := ValidateMCPEndpointInput(raw, true); msg == "" {
			t.Fatalf("P0-1: ValidateMCPEndpointInput must reject %q", raw)
		}
	}
	// Leading/trailing plain ASCII space is trimmed and returned cleanly by NormalizeAndValidateOAuthAuthorizeURL.
	clean, err := NormalizeAndValidateOAuthAuthorizeURL("  https://oauth.example.com/auth?state=1  ", prodServer, false)
	if err != nil || clean != "https://oauth.example.com/auth?state=1" {
		t.Fatalf("P0-1: expected trimmed clean URL, got clean=%q err=%v", clean, err)
	}

	// 2. Non-canonical IPv4 hosts MUST be rejected in both OAuth and MCP validators.
	nonCanonicalIPs := []string{
		"http://2852039166/latest/meta-data/",
		"https://2852039166/mcp",
		"http://1684300900/latest/meta-data/",
		"http://134744072/mcp",
		"http://0xa9fea9fe/latest/meta-data/",
		"http://0251.0376.0251.0376/latest/meta-data/",
		"http://169.254.43518/latest/meta-data/",
		"http://127.1:8080/mcp",
		"http://0177.0.0.1:8080/mcp",
	}
	for _, raw := range nonCanonicalIPs {
		if err := ValidateOAuthAuthorizeURL(raw, prodServer, true); err == nil {
			t.Fatalf("P0-1: ValidateOAuthAuthorizeURL must reject non-canonical IPv4 %q", raw)
		}
		if msg := ValidateMCPEndpointInput(raw, true); msg == "" {
			t.Fatalf("P0-1: ValidateMCPEndpointInput must reject non-canonical IPv4 %q", raw)
		}
	}

	// 3. Invalid ports, 22 sensitive ports, and non-80/443 privileged ports (<1024) MUST be rejected even with allowPrivateIP=true.
	blockedPortURLs := []string{
		"http://127.0.0.1:0/mcp",
		"http://127.0.0.1:65536/mcp",
		"http://127.0.0.1:22/mcp",
		"http://127.0.0.1:2379/mcp",
		"http://127.0.0.1:5432/mcp",
		"http://127.0.0.1:6379/mcp",
		"http://127.0.0.1:1/mcp",
		"http://127.0.0.1:79/mcp",
		"http://127.0.0.1:514/mcp",
		"https://oauth.example.com:6379/auth",
		"https://oauth.example.com:80/auth",
	}
	for _, raw := range blockedPortURLs {
		if err := ValidateOAuthAuthorizeURL(raw, prodServer, true); err == nil {
			t.Fatalf("P0-1: ValidateOAuthAuthorizeURL must reject blocked port URL %q", raw)
		}
		if msg := ValidateMCPEndpointInput(raw, true); msg == "" {
			t.Fatalf("P0-1: ValidateMCPEndpointInput must reject blocked port URL %q", raw)
		}
	}
	// Valid ports 80, 443, 1024, 8080 allowed on private host when allowPrivateIP=true.
	for _, okURL := range []string{
		"http://127.0.0.1:80/mcp",
		"https://127.0.0.1:443/mcp",
		"http://127.0.0.1:1024/mcp",
		"http://127.0.0.1:8080/mcp",
	} {
		if err := ValidateOAuthAuthorizeURL(okURL, prodServer, true); err != nil {
			t.Fatalf("P0-1: ValidateOAuthAuthorizeURL should allow %q, got %v", okURL, err)
		}
		if msg := ValidateMCPEndpointInput(okURL, true); msg != "" {
			t.Fatalf("P0-1: ValidateMCPEndpointInput should allow %q, got %q", okURL, msg)
		}
	}

	// 4. metadata.goog / *.metadata.goog and IPv6 transition prefixes MUST be blocked even with allowPrivateIP=true,
	// while [::1] stays allowed.
	blockedMetaAndV6 := []string{
		"http://metadata.goog/computeMetadata/v1/",
		"https://metadata.goog/computeMetadata/v1/",
		"https://sub.metadata.goog/computeMetadata/v1/",
		"http://[64:ff9b::169.254.169.254]/mcp",
		"http://[64:ff9b::100.100.100.200]/mcp",
		"http://[64:ff9b:1::10.0.0.1]/mcp",
		"http://[::169.254.169.254]/mcp",
		"http://[2002:a9fe:a9fe::1]/mcp",
		"http://[2001:0:4136:e378::1]/mcp",
		"http://[100::1]/mcp",
	}
	for _, raw := range blockedMetaAndV6 {
		if err := ValidateOAuthAuthorizeURL(raw, prodServer, true); err == nil {
			t.Fatalf("P0-1: ValidateOAuthAuthorizeURL must reject %q", raw)
		}
		if msg := ValidateMCPEndpointInput(raw, true); msg == "" {
			t.Fatalf("P0-1: ValidateMCPEndpointInput must reject %q", raw)
		}
	}
	if err := ValidateOAuthAuthorizeURL("http://[::1]:8080/auth", prodServer, true); err != nil {
		t.Fatalf("P0-1: [::1] must remain allowed with allowPrivateIP=true, got %v", err)
	}
}

func TestR2_P2_9_And_P1_6_AuthGenGuardsLoadAdminAllAndStartOAuth(t *testing.T) {
	adminReqStarted := make(chan struct{}, 1)
	releaseAdmin := make(chan struct{})
	oauthStartStarted := make(chan struct{}, 1)
	releaseOAuthStart := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/models":
			select {
			case adminReqStarted <- struct{}{}:
			default:
			}
			<-releaseAdmin
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []protocol.ModelDTO{{ID: "m-stale", DisplayName: "Stale Model"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/oauth-apps":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.AdminOAuthAppsResponse{
				CallbackURL: "https://stale.example/v1/oauth/callback",
				Apps:        []protocol.AdminOAuthConnectorAppDTO{{ID: "stale-app", Name: "Stale App"}},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/connectors/oauth/app-1/start":
			select {
			case oauthStartStarted <- struct{}{}:
			default:
			}
			<-releaseOAuthStart
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.StartOAuthResponse{
				AppID:        "app-1",
				AuthorizeURL: "https://accounts.example.com/authorize?state=stale",
			}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
		}
	}))
	defer srv.Close()

	store, err := OpenLocalStore(filepath.Join(t.TempDir(), "r2-authgen.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-r2-authgen", secrets, srv.Client())
	_ = client.SetTokens("tok-admin", time.Now().Add(time.Hour), "ref-admin")
	st := NewAppState(store, client, secrets)
	defer st.Shutdown()

	st.SetCurrentUser(&protocol.UserDTO{ID: "admin-1", Email: "admin@fairy.test", Role: protocol.RoleAdmin, Status: protocol.UserStatusActive})
	st.SetGate(GateReady)

	// 1. Start LoadAdminAll with detached context (simulating stale caller) and Logout while in flight.
	doneAdmin := make(chan struct{})
	go func() {
		defer close(doneAdmin)
		st.LoadAdminAll(context.Background())
	}()
	select {
	case <-adminReqStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for LoadAdminAll request")
	}

	// Start StartOAuthConnection in parallel before Logout.
	var oauthErr error
	doneOAuth := make(chan struct{})
	go func() {
		defer close(doneOAuth)
		_, oauthErr = st.StartOAuthConnection(context.Background(), "app-1")
	}()
	select {
	case <-oauthStartStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for StartOAuthConnection request")
	}

	// Logout bumps authGen and cancels session context while both requests are in flight!
	st.Logout(context.Background(), false)
	close(releaseAdmin)
	close(releaseOAuthStart)

	<-doneAdmin
	<-doneOAuth

	if len(st.AdminModels.Peek()) != 0 || len(st.AdminOAuthApps.Peek()) != 0 || st.AdminOAuthCallbackURL.Peek() != "" {
		t.Fatalf("P2-9: stale LoadAdminAll polluted post-logout state: models=%d apps=%d cb=%q",
			len(st.AdminModels.Peek()), len(st.AdminOAuthApps.Peek()), st.AdminOAuthCallbackURL.Peek())
	}
	if oauthErr == nil {
		t.Fatalf("P1-6: StartOAuthConnection must return error when authGen changes mid-flight")
	}
}
