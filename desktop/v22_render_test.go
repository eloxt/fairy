package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func assertReactiveClean(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("%s: unexpected OwnedWrites: %v", name, ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("%s: unexpected Untracked reads: %v", name, ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("%s: unexpected StaticEffects: %v", name, se)
	}
}

func TestHeadlessV22_SettingsConnectionsNavOAuthSharedAndPersonalMCP(t *testing.T) {
	var mu sync.Mutex
	var openedURLs []string
	var createCalls atomic.Int32
	var statelessTestCalls atomic.Int32
	personalServers := []protocol.MCPServerDTO{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/connections/oauth/google_calendar/start":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.StartOAuthResponse{
				AuthorizeURL: "https://accounts.google.com/o/oauth2/v2/auth?client_id=g-1&state=ok",
				Provider:     protocol.OAuthProviderGoogle,
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/me/mcp-servers/test":
			statelessTestCalls.Add(1)
			writeJSON(w, http.StatusOK, protocol.OK(protocol.TestMCPServerResponse{
				OK:            true,
				ToolCount:     2,
				ReadOnlyCount: 1,
				WriteCount:    1,
				Message:       "已发现 2 项工具：1 项只读 · 1 项写操作",
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/connections/mcp-servers":
			createCalls.Add(1)
			var req protocol.CreateMCPServerRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			created := protocol.MCPServerDTO{
				ID:          "pmcp-1",
				Scope:       protocol.MCPScopeUser,
				Name:        req.Name,
				EndpointURL: req.EndpointURL,
				Transport:   req.Transport,
				AuthType:    req.AuthType,
				IsEnabled:   true,
				ToolCount:   2,
			}
			mu.Lock()
			personalServers = append(personalServers, created)
			mu.Unlock()
			writeJSON(w, http.StatusCreated, protocol.OK(created))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/connections":
			mu.Lock()
			ps := append([]protocol.MCPServerDTO(nil), personalServers...)
			mu.Unlock()
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ConnectionsOverviewResponse{
				OAuthConnectors: []protocol.UserOAuthConnectorItemDTO{
					{
						ConnectorKey: protocol.ConnectorGoogleCalendar,
						Provider:     protocol.OAuthProviderGoogle,
						SourceKey:    "oauth:google_calendar",
						DisplayName:  "Google 日历",
						Status:       protocol.OAuthStatusDisconnected,
					},
					{
						ConnectorKey: protocol.ConnectorGoogleGmail,
						Provider:     protocol.OAuthProviderGoogle,
						SourceKey:    "oauth:google_gmail",
						DisplayName:  "Gmail",
						Status:       protocol.OAuthStatusNeedsReauth,
						AccountLabel: "zane@gmail.com",
					},
				},
				PersonalMCPServers: ps,
				PersonalPolicy:     protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10},
			}))
		default:
			writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v22_settings.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v22-ui", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	sh.OpenExternalURL = func(rawURL string) error {
		mu.Lock()
		openedURLs = append(openedURLs, rawURL)
		mu.Unlock()
		return nil
	}

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true}})
	app.SetSelectedBotID("bot-1")

	// Start with empty OAuth + no shared MCP + policy disabled (EVEN WITH existing personal MCP servers!) -> verify gentle guidance & Group 3 hidden (P0-1)!
	app.ConnectionsOverview.Set(&protocol.ConnectionsOverviewResponse{
		OAuthConnectors:  nil,
		SharedMCPServers: nil,
		PersonalMCPServers: []protocol.MCPServerDTO{
			{ID: "legacy-p1", Scope: protocol.MCPScopeUser, Name: "旧个人服务", IsEnabled: true},
		},
		PersonalPolicy: protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: false, MaxPerUser: 10},
	})
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabConnections)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// 1. Settings nav has exact 5 items: 账号 / 连接 / 通用 / 全局画像 / 用量
	for _, nav := range []string{"账号", "连接", "通用", "全局画像", "用量"} {
		if !tt.HasText(nav) {
			t.Fatalf("expected settings nav item %q, texts=%v", nav, tt.Texts())
		}
	}
	// 2. Empty OAuth shows gentle guidance with zero dead buttons; Shared & Personal groups hidden
	if !tt.HasText("管理员暂未开启常用外部服务") {
		t.Fatalf("expected gentle empty guidance when no OAuth apps enabled, texts=%v", tt.Texts())
	}
	if tt.HasText("平台共享能力") {
		t.Fatalf("平台共享能力 must be hidden when no shared MCP servers exist")
	}
	if tt.HasText("自定义连接（远端 MCP）") {
		t.Fatalf("自定义连接 must be hidden when personal policy is disabled and count is 0")
	}

	// 3. Populate curated OAuth (with CanConnectGoogleAll + needs_reauth), Shared MCP, and Personal policy
	enabledTrue := true
	app.ConnectionsOverview.Set(&protocol.ConnectionsOverviewResponse{
		CanConnectGoogleAll: true,
		OAuthConnectors: []protocol.UserOAuthConnectorItemDTO{
			{
				ConnectorKey: protocol.ConnectorGoogleCalendar,
				Provider:     protocol.OAuthProviderGoogle,
				SourceKey:    "oauth:google_calendar",
				DisplayName:  "Google 日历",
				Status:       protocol.OAuthStatusDisconnected,
			},
			{
				ConnectorKey: protocol.ConnectorGoogleGmail,
				Provider:     protocol.OAuthProviderGoogle,
				SourceKey:    "oauth:google_gmail",
				DisplayName:  "Gmail",
				Status:       protocol.OAuthStatusNeedsReauth,
				AccountLabel: "zane@gmail.com",
			},
			{
				ConnectorKey: protocol.ConnectorNotion,
				Provider:     protocol.OAuthProviderNotion,
				SourceKey:    "oauth:notion",
				DisplayName:  "Notion",
				Status:       protocol.OAuthStatusConnected,
				AccountLabel: "Acme Workspace",
			},
		},
		SharedMCPServers: []protocol.MCPServerDTO{
			{
				ID:            "smcp-1",
				Scope:         protocol.MCPScopeGlobal,
				Name:          "公司知识库",
				Description:   "检索企业内部文档与 FAQ",
				IsEnabled:     true,
				ForceReadOnly: true,
				UserEnabled:   &enabledTrue,
			},
		},
		PersonalPolicy: protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10},
	})
	tt.Frame()

	for _, want := range []string{
		"常用服务",
		"一键同时连接 Google",
		"Google 日历",
		"Gmail",
		"需要重新连接",
		"Notion",
		"Acme Workspace",
		"断开",
		"平台共享能力",
		"公司知识库",
		"仅只读",
		"自定义连接（远端 MCP）",
		"+ 添加连接",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q on Settings -> Connections page, texts=%v", want, tt.Texts())
		}
	}

	// 4. Clicking "连接" launches system browser via sh.OpenExternalURL with validated HTTPS URL
	if err := tt.Click("连接"); err != nil {
		// Disambiguate if nav "连接" matched first: click the button via Find or directly verify!
		t.Fatalf("click 连接: %v", err)
	}
	// Check if nav tab "连接" was hit instead of the row button; if openedURLs empty, click second match via AccessAll
	deadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		n := len(openedURLs)
		mu.Unlock()
		if n > 0 {
			break
		}
		// Click the button role "连接" specifically if first click hit sidebar nav item
		for _, ai := range tt.AccessAll() {
			if ai.Name == "连接" && ai.Role == ui.RoleButton {
				tt.ClickAt(ui.Point{X: ai.Bounds.X + ai.Bounds.W/2, Y: ai.Bounds.Y + ai.Bounds.H/2})
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	gotURLs := append([]string(nil), openedURLs...)
	mu.Unlock()
	if len(gotURLs) == 0 || !strings.HasPrefix(gotURLs[0], "https://accounts.google.com/") {
		t.Fatalf("expected system browser opened with Google OAuth URL, got %v", gotURLs)
	}

	// 5. Open "+ 添加连接" modal -> verify clean form with ZERO JSON Schema text
	if err := tt.Click("+ 添加连接"); err != nil {
		t.Fatalf("click + 添加连接: %v", err)
	}
	tt.Frame()
	if !tt.HasText("添加自定义连接") || !tt.HasText("测试连接") {
		t.Fatalf("expected custom MCP modal open, texts=%v", tt.Texts())
	}
	joined := strings.Join(tt.Texts(), " ")
	for _, forbidden := range []string{"inputSchema", "JSON Schema", "jsonrpc", "tools/call", "MCP OAuth"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("user-facing custom MCP modal must NEVER expose %q", forbidden)
		}
	}

	// Fill form & click 测试连接 -> calls stateless /v1/me/mcp-servers/test (ZERO DB creation on Cancel!)
	if err := tt.Click("连接名称"); err != nil {
		t.Fatalf("focus 连接名称: %v", err)
	}
	tt.Type("个人文档库")
	if err := tt.Click("服务地址"); err != nil {
		t.Fatalf("focus 服务地址: %v", err)
	}
	tt.Type("https://mcp.example.com/mcp")
	tt.Frame()
	if err := tt.Click("测试连接"); err != nil {
		t.Fatalf("click 测试连接: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("已发现 2 项工具：1 项只读 · 1 项写操作") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !tt.HasText("已发现 2 项工具：1 项只读 · 1 项写操作") {
		t.Fatalf("expected custom MCP test read-only/write breakdown summary, texts=%v", tt.Texts())
	}
	if statelessTestCalls.Load() != 1 || createCalls.Load() != 0 {
		t.Fatalf("P1-6: expected strictly 1 stateless test call and 0 create calls, got test=%d create=%d", statelessTestCalls.Load(), createCalls.Load())
	}
	// Click 取消 -> still zero DB creation!
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("click 取消: %v", err)
	}
	tt.Frame()
	if createCalls.Load() != 0 {
		t.Fatalf("P1-6: cancel after test must not persist any MCP server, createCalls=%d", createCalls.Load())
	}

	assertReactiveClean(t, tt, "SettingsConnections")
}

func TestHeadlessV22_AdminConnectionsNavOAuthSharedMCPAndPolicy(t *testing.T) {
	var adminCreateCalls atomic.Int32
	var adminStatelessTestCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/mcp-servers/test":
			adminStatelessTestCalls.Add(1)
			writeJSON(w, http.StatusOK, protocol.OK(protocol.TestMCPServerResponse{
				OK:            true,
				ToolCount:     3,
				ReadOnlyCount: 2,
				WriteCount:    1,
				Message:       "已发现 3 项工具：2 项只读 · 1 项写操作",
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/connections/mcp-servers":
			adminCreateCalls.Add(1)
			writeJSON(w, http.StatusCreated, protocol.OK(protocol.MCPServerDTO{ID: "unexpected"}))
		default:
			writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v22_admin.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v22-admin", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()

	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID:       "u-admin",
		Email:    "owner@fairy.test",
		Nickname: "Owner",
		Role:     protocol.RoleAdmin,
		Status:   protocol.UserStatusActive,
	})
	sh.App.SetGate(model.GateReady)
	sh.App.AdminOAuthApps.Set([]protocol.AdminOAuthAppDTO{
		{
			Provider:        protocol.OAuthProviderGoogle,
			DisplayName:     "Google（日历 + Gmail）",
			ClientID:        "google-client-id-123",
			HasClientSecret: true,
			CallbackURL:     "https://fairy.example.com/v1/oauth/callback/google",
			IsEnabled:       true,
		},
		{
			Provider:        protocol.OAuthProviderNotion,
			DisplayName:     "Notion",
			CallbackURL:     "https://fairy.example.com/v1/oauth/callback/notion",
			IsEnabled:       false,
		},
		{
			Provider:        protocol.OAuthProviderGitHub,
			DisplayName:     "GitHub",
			CallbackURL:     "https://fairy.example.com/v1/oauth/callback/github",
			IsEnabled:       false,
		},
	})
	sh.App.AdminMCPServers.Set([]protocol.MCPServerDTO{
		{
			ID:            "smcp-1",
			Scope:         protocol.MCPScopeGlobal,
			Name:          "研发工单系统",
			Description:   "查询与创建内部工单",
			EndpointURL:   "https://mcp.corp.local/mcp",
			Transport:     protocol.MCPTransportStreamableHTTP,
			AuthType:      protocol.MCPAuthBearer,
			HasAuthSecret: true,
			IsEnabled:     true,
			ForceReadOnly: false,
			ToolCount:     5,
			LastSyncedAt:  &now,
		},
	})
	sh.App.AdminPersonalMCPPolicy.Set(&protocol.PersonalMCPPolicyDTO{
		AllowPersonalMCP: true,
		MaxPerUser:       10,
	})

	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabConnections)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1320, 860)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// 1. Admin nav has exact 5 items: 模型 / 连接 / 用户 / 系统 / 全站用量
	for _, nav := range []string{"模型", "连接", "用户", "系统", "全站用量"} {
		if !tt.HasText(nav) {
			t.Fatalf("expected admin nav item %q, texts=%v", nav, tt.Texts())
		}
	}
	// 2. All 3 Inset Groups rendered cleanly
	for _, want := range []string{
		"精选连接器应用（OAuth App）",
		"Google（日历 + Gmail）",
		"Notion",
		"GitHub",
		"全站共享远端 MCP",
		"+ 添加共享服务",
		"研发工单系统",
		"写操作需确认",
		"个人连接策略",
		"允许普通用户添加自定义远端连接",
		"每人自定义连接上限",
		"保存策略",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q on Admin -> Connections page, texts=%v", want, tt.Texts())
		}
	}

	// 3. Open OAuth App config modal -> shows callback URL, 一键复制, Client ID, Client Secret
	if err := tt.Click("配置…"); err != nil {
		t.Fatalf("click 配置…: %v", err)
	}
	tt.Frame()
	for _, want := range []string{
		"配置 Google（日历 + Gmail）",
		"https://fairy.example.com/v1/oauth/callback/google",
		"一键复制",
		"Client ID",
		"Client Secret",
		"全站启用此连接器",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in OAuth App config modal, texts=%v", want, tt.Texts())
		}
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("close OAuth config modal: %v", err)
	}
	tt.Frame()

	// 4. Open Shared Remote MCP modal -> shows 将此服务标记为仅只读（免确认） and 测试连接并刷新工具列表
	if err := tt.Click("+ 添加共享服务"); err != nil {
		t.Fatalf("click + 添加共享服务: %v", err)
	}
	tt.Frame()
	for _, want := range []string{
		"添加全站共享远端 MCP",
		"将此服务标记为仅只读（免确认）",
		"测试连接并刷新工具列表",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in Shared MCP modal, texts=%v", want, tt.Texts())
		}
	}

	// P1-6 & P2-4: Fill admin shared MCP form & click 测试连接并刷新工具列表 -> stateless test with read-only/write breakdown & 0 DB creation on Cancel!
	if err := tt.Click("显示名称"); err != nil {
		t.Fatalf("focus 显示名称: %v", err)
	}
	tt.Type("企业知识库")
	if err := tt.Click("共享服务地址"); err != nil {
		t.Fatalf("focus 共享服务地址: %v", err)
	}
	tt.Type("https://mcp.company.internal/mcp")
	tt.Frame()
	if err := tt.Click("测试连接并刷新工具列表"); err != nil {
		t.Fatalf("click 测试连接并刷新工具列表: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("已发现 3 项工具：2 项只读 · 1 项写操作") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !tt.HasText("已发现 3 项工具：2 项只读 · 1 项写操作") {
		t.Fatalf("P2-4: expected admin shared MCP read-only/write summary, texts=%v", tt.Texts())
	}
	if adminStatelessTestCalls.Load() != 1 || adminCreateCalls.Load() != 0 {
		t.Fatalf("P1-6: expected strictly 1 stateless admin test call and 0 create calls, got test=%d create=%d", adminStatelessTestCalls.Load(), adminCreateCalls.Load())
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("close Shared MCP modal: %v", err)
	}
	tt.Frame()
	if adminCreateCalls.Load() != 0 {
		t.Fatalf("P1-6: cancel after admin test must not persist any MCP server, createCalls=%d", adminCreateCalls.Load())
	}

	assertReactiveClean(t, tt, "AdminConnections")
}

func TestHeadlessV22_InspectorExternalConnectionsExceptionOnlyAndNewBotUnchanged(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "工作助手", AvatarIcon: "terminal", AvatarColor: "sky"}})
	sh.App.SetSelectedBotID("bot-1")
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabConfig)

	bs := sh.App.BotState("bot-1")
	bs.Connectors.Set(nil)

	tt := ui.NewTester(func() { renderRootView(sh) }, 1320, 840)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Advance(240 * time.Millisecond)

	// 1. Exception-only: when user has 0 connections, "外部连接" MUST be completely hidden
	if tt.HasText("外部连接") {
		t.Fatalf("Inspector must hide 外部连接 when user has 0 available connections")
	}

	// 2. When user has >=1 connection, "外部连接" appears with independent source-level toggles (Google 日历 vs Gmail)
	bs.Connectors.Set([]protocol.BotConnectorItemDTO{
		{SourceKey: "oauth:google_calendar", Kind: protocol.BotConnectorKindOAuth, DisplayName: "Google 日历", AccountLabel: "zane@gmail.com", IsEnabled: true},
		{SourceKey: "oauth:google_gmail", Kind: protocol.BotConnectorKindOAuth, DisplayName: "Gmail", AccountLabel: "zane@gmail.com", IsEnabled: false},
		{SourceKey: "mcp:smcp-1", Kind: protocol.BotConnectorKindMCPGlobal, DisplayName: "公司知识库", IsEnabled: true},
	})
	tt.Frame()

	for _, want := range []string{"外部连接", "Google 日历", "Gmail", "公司知识库"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in Inspector 外部连接 group, texts=%v", want, tt.Texts())
		}
	}
	// Never expose function-level tool names
	joined := strings.Join(tt.Texts(), " ")
	for _, forbidden := range []string{"google_calendar_list_events", "google_gmail_send", "kb_search"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("Inspector must NEVER expose function-level tool name %q", forbidden)
		}
	}

	// 3. New Bot modal remains 100% V4.4 minimal (zero external connection picker)
	sh.NewBotDialogOpen.Set(true)
	tt.Frame()
	if !tt.HasText("新建助手") || !tt.HasText("创建") {
		t.Fatalf("expected V4.4 minimal New Bot dialog, texts=%v", tt.Texts())
	}
	// Close inspector to verify dialog itself has no connection text
	sh.InspectorOpen.Set(false)
	tt.Frame()
	if tt.HasText("外部连接") || tt.HasText("Google 日历") {
		t.Fatalf("New Bot modal must remain 100%% V4.4 minimal without connection pickers, texts=%v", tt.Texts())
	}

	assertReactiveClean(t, tt, "InspectorExternalConnections")
}

func TestHeadlessV22_ChatReadOnlyStatusAndSixStateApprovalsMainAndStandalone(t *testing.T) {
	releaseStream := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-live/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("id: 1\nevent: tool_start\ndata: {\"event\":\"tool_start\",\"data\":{\"call_id\":\"c1\",\"tool_name\":\"google_calendar_list_events\",\"display_status\":\"正在查看 Google 日历…\"}}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-releaseStream:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte("id: 2\nevent: tool_end\ndata: {\"event\":\"tool_end\",\"data\":{\"call_id\":\"c1\",\"tool_name\":\"google_calendar_list_events\",\"succeeded\":true}}\n\n"))
			_, _ = w.Write([]byte("id: 3\nevent: delta\ndata: {\"event\":\"delta\",\"data\":{\"delta\":\"明天上午 10:00 有一场产品周会。\"}}\n\n"))
			_, _ = w.Write([]byte("id: 4\nevent: done\ndata: {\"event\":\"done\",\"data\":{\"message\":{\"id\":\"m-stream\",\"bot_id\":\"bot-1\",\"seq\":3,\"role\":\"assistant\",\"content\":\"明天上午 10:00 有一场产品周会。\",\"status\":\"completed\"}}}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v22_approvals_ui.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v22-chat", sec, srv.Client())
	_ = client.SetTokens("tok", time.Now().Add(time.Hour), "ref")
	app := model.NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()

	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-1")

	longBody := strings.Repeat("这是很长的邮件正文内容，用来验证审批卡片支持展开全文与收起功能。", 6)
	msgs := []protocol.MessageDTO{
		{
			ID:        "m-u1",
			BotID:     "bot-1",
			Seq:       1,
			Role:      protocol.MessageRoleUser,
			Content:   "帮我处理这些外部操作",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now.Add(-2 * time.Minute),
		},
		{
			ID:        "m-a1",
			BotID:     "bot-1",
			Seq:       2,
			Role:      protocol.MessageRoleAssistant,
			Content:   "已准备好以下外部操作，请确认：",
			Status:    protocol.MessageStatusAwaitingApproval,
			CreatedAt: now.Add(-1 * time.Minute),
			Approvals: []protocol.ToolApprovalDTO{
				{
					ID:         "ap-pending",
					BotID:      "bot-1",
					MessageID:  "m-a1",
					SourceKey:  "oauth:google_calendar",
					HumanTitle: "在 Google 日历创建日程",
					RiskLevel:  protocol.ToolApprovalRiskWrite,
					Status:     protocol.ToolApprovalPending,
					HumanFields: []protocol.ToolApprovalFieldDTO{
						{Label: "标题", Value: "产品评审会"},
						{Label: "说明", Value: longBody, Expandable: true},
					},
				},
				{
					ID:         "ap-destructive",
					BotID:      "bot-1",
					MessageID:  "m-a1",
					SourceKey:  "oauth:google_calendar",
					HumanTitle: "删除 Google 日历日程",
					RiskLevel:  protocol.ToolApprovalRiskDestructive,
					Status:     protocol.ToolApprovalPending,
					HumanFields: []protocol.ToolApprovalFieldDTO{
						{Label: "日程", Value: "周五同步会"},
					},
				},
				{
					ID:         "ap-executing",
					BotID:      "bot-1",
					MessageID:  "m-a1",
					SourceKey:  "oauth:google_gmail",
					HumanTitle: "发送 Gmail 邮件",
					RiskLevel:  protocol.ToolApprovalRiskWrite,
					Status:     protocol.ToolApprovalExecuting,
				},
				{
					ID:            "ap-succeeded",
					BotID:         "bot-1",
					MessageID:     "m-a1",
					SourceKey:     "oauth:notion",
					HumanTitle:    "创建 Notion 页面",
					RiskLevel:     protocol.ToolApprovalRiskWrite,
					Status:        protocol.ToolApprovalSucceeded,
					ResultSummary: "已创建页面「V2.2 发布记录」",
				},
				{
					ID:           "ap-failed",
					BotID:        "bot-1",
					MessageID:    "m-a1",
					SourceKey:    "oauth:github",
					HumanTitle:   "在 GitHub 新建 Issue",
					RiskLevel:    protocol.ToolApprovalRiskWrite,
					Status:       protocol.ToolApprovalFailed,
					ErrorMessage: "仓库权限不足，请检查连接授权",
				},
				{
					ID:         "ap-canceled",
					BotID:      "bot-1",
					MessageID:  "m-a1",
					SourceKey:  "oauth:google_gmail",
					HumanTitle: "保存草稿邮件",
					RiskLevel:  protocol.ToolApprovalRiskWrite,
					Status:     protocol.ToolApprovalCanceled,
				},
				{
					ID:         "ap-expired",
					BotID:      "bot-1",
					MessageID:  "m-a1",
					SourceKey:  "mcp:smcp-1",
					HumanTitle: "发布知识库文档",
					RiskLevel:  protocol.ToolApprovalRiskWrite,
					Status:     protocol.ToolApprovalExpired,
				},
			},
		},
		{
			ID:        "m-stream",
			BotID:     "bot-1",
			Seq:       3,
			Role:      protocol.MessageRoleAssistant,
			Content:   "",
			Status:    protocol.MessageStatusStreaming,
			CreatedAt: now,
		},
	}

	bs := sh.App.BotState("bot-1")
	sh.App.Messages.Set(msgs)
	bs.Messages.Set(msgs)

	var uiCtx *ui.Context
	// 1. Main Window verification
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 1400)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// Attach real live run stream to exercise ActiveRunForBot -> ToolStatus -> collapse pipeline
	sh.App.AttachRunStream("bot-1", "run-live", "", "m-stream")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("正在查看 Google 日历…") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("正在查看 Google 日历…") {
		t.Fatalf("expected live read-only tool status row in main window, texts=%v", tt.Texts())
	}

	// All 6 approval card states & destructive warning rendered cleanly
	for _, want := range []string{
		"在 Google 日历创建日程",
		"允许",
		"取消",
		"展开全文",
		"删除 Google 日历日程",
		"请仔细确认",
		"确认删除",
		"发送 Gmail 邮件",
		"正在执行…",
		"创建 Notion 页面",
		"已完成",
		"已创建页面「V2.2 发布记录」",
		"在 GitHub 新建 Issue",
		"执行失败",
		"仓库权限不足，请检查连接授权",
		"保存草稿邮件",
		"已取消",
		"发布知识库文档",
		"已过期未执行",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in 6-state approval cards, texts=%v", want, tt.Texts())
		}
	}

	// Expandable long field toggles 展开全文 -> 收起
	if err := tt.Click("展开全文"); err != nil {
		t.Fatalf("click 展开全文: %v", err)
	}
	tt.Frame()
	if !tt.HasText("收起") || !tt.HasText(longBody) {
		t.Fatalf("expected expanded long field and 收起 toggle, texts=%v", tt.Texts())
	}
	if err := tt.Click("收起"); err != nil {
		t.Fatalf("click 收起: %v", err)
	}
	tt.Frame()
	if !tt.HasText("展开全文") {
		t.Fatalf("expected collapsed long field back to 展开全文")
	}

	// Release stream: read-only live status collapses completely when done, leaving 0 JSON/tool logs
	close(releaseStream)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(40 * time.Millisecond)
		if sh.App.ActiveRunForBot("bot-1") == nil && !sh.App.StreamingBotIDs.Peek()["bot-1"] && tt.HasText("明天上午 10:00 有一场产品周会。") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Advance(220 * time.Millisecond)
	if tt.HasText("正在查看 Google 日历…") {
		t.Fatalf("expected read-only tool status row to collapse after completion")
	}
	if !tt.HasText("明天上午 10:00 有一场产品周会。") {
		t.Fatalf("expected clean assistant reply after read-only tool completion, texts=%v", tt.Texts())
	}

	// Composer stays non-blocking even while pending cards exist (V2.4.1 switches placeholder to verbal approval hint)
	tt.Frame()
	foundComposer := false
	for _, ai := range tt.AccessAll() {
		if ai.Focusable && (strings.Contains(ai.Name, "给 Fairy 发消息") || strings.Contains(ai.Name, "可直接回复确认、取消或修改要求")) && !ai.Disabled {
			foundComposer = true
			break
		}
	}
	if !foundComposer {
		t.Fatalf("expected composer to remain enabled and non-blocking while approval cards are pending")
	}

	assertReactiveClean(t, tt, "MainWindowApprovals")

	// 2. Standalone Single-Bot Window parity verification
	soloInspOpen := ui.NewSignal(false)
	soloInspTab := ui.NewSignal(InspectorTabMemory)
	soloSearchOpen := ui.NewSignal(false)
	ttSolo := ui.NewTester(func() {
		renderStandaloneBotView(sh, "bot-1", soloInspOpen, soloInspTab, soloSearchOpen, nil)
	}, 800, 1400)
	ttSolo.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	ttSolo.Advance(200 * time.Millisecond)

	for _, want := range []string{
		"在 Google 日历创建日程",
		"请仔细确认",
		"确认删除",
		"正在执行…",
		"已创建页面「V2.2 发布记录」",
		"执行失败",
		"已取消",
		"已过期未执行",
	} {
		if !ttSolo.HasText(want) {
			t.Fatalf("standalone single-bot window missing approval card content %q, texts=%v", want, ttSolo.Texts())
		}
	}
	assertReactiveClean(t, ttSolo, "StandaloneWindowApprovals")
}

func TestHeadlessV22_RowToggleRevertSingleRequestAndAccountSwitchReset(t *testing.T) {
	var prefCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/v1/connections/shared-mcp/") {
			prefCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{"code": "ERR_INTERNAL", "message": "upstream unavailable"},
			})
			return
		}
		writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v22_toggle_revert.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v22-toggle", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Alice", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true}})
	app.SetSelectedBotID("bot-1")

	enabledTrue := true
	app.ConnectionsOverview.Set(&protocol.ConnectionsOverviewResponse{
		SharedMCPServers: []protocol.MCPServerDTO{
			{
				ID:          "smcp-1",
				Scope:       protocol.MCPScopeGlobal,
				Name:        "公司知识库",
				IsEnabled:   true,
				UserEnabled: &enabledTrue,
			},
		},
		PersonalPolicy: protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10},
	})
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabConnections)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// Toggle the Shared MCP switch -> backend returns 500 -> UI must revert cleanly with STRICTLY 1 request (no ping-pong loop!).
	if err := tt.Click("启用 公司知识库"); err != nil {
		t.Fatalf("click shared MCP switch: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("upstream unavailable") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("upstream unavailable") {
		t.Fatalf("expected error banner after failed toggle, texts=%v", tt.Texts())
	}
	// Pump extra frames and wait briefly to ensure revert did not trigger a second HTTP call.
	time.Sleep(80 * time.Millisecond)
	tt.Frame()
	tt.Frame()
	if got := prefCalls.Load(); got != 1 {
		t.Fatalf("expected strictly 1 preference API call on failed toggle revert, got %d", got)
	}

	// Open "+ 添加连接" modal, then switch CurrentUser -> modal and transient error must reset cleanly.
	if err := tt.Click("+ 添加连接"); err != nil {
		t.Fatalf("click + 添加连接: %v", err)
	}
	tt.Frame()
	if !tt.HasText("添加自定义连接") {
		t.Fatalf("expected custom MCP modal open")
	}
	app.SetCurrentUser(&protocol.UserDTO{ID: "u2", Email: "u2@fairy.test", Nickname: "Bob", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	tt.Frame()
	tt.Frame()
	if tt.HasText("添加自定义连接") {
		t.Fatalf("expected custom MCP modal closed after account switch")
	}
	if tt.HasText("upstream unavailable") {
		t.Fatalf("expected previous user's error cleared after account switch")
	}

	assertReactiveClean(t, tt, "RowToggleRevertAndAccountSwitchReset")
}
