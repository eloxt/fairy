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

func assertNoForbiddenJargon(t *testing.T, texts []string, context string) {
	t.Helper()
	joined := strings.Join(texts, " ")
	for _, forbidden := range []string{
		"SSRF",
		"RFC1918",
		"CIDR",
		"OAuth 2.1",
		"PKCE",
		"DCR",
		"RFC 9728",
		"RFC 8414",
		"JSON Schema",
		"inputSchema",
		"169.254",
		"一键同时连接 Google",
	} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("%s: UI must never expose forbidden jargon/legacy string %q (texts=%v)", context, forbidden, texts)
		}
	}
}

func TestHeadlessV26_ZeroSSEControlsAndLegacySSEMigrationHint(t *testing.T) {
	for _, mode := range []string{"light", "dark"} {
		t.Run("theme_"+mode, func(t *testing.T) {
			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			_ = sh.App.SetAppearance(mode)
			sh.App.SetCurrentUser(&protocol.UserDTO{
				ID:       "u-admin",
				Email:    "admin@fairy.test",
				Nickname: "Admin",
				Role:     protocol.RoleAdmin,
				Status:   protocol.UserStatusActive,
			})
			sh.App.SetGate(model.GateReady)
			sh.App.AdminOAuthCallbackURL.Set("https://fairy.example.com/v1/oauth/callback")
			sh.App.AdminMCPServers.Set([]protocol.MCPServerDTO{
				{
					ID:          "smcp-active",
					Scope:       protocol.MCPScopeGlobal,
					Name:        "在线知识库",
					EndpointURL: "https://mcp.corp.example.com/mcp",
					Transport:   protocol.MCPTransportStreamableHTTP,
					IsEnabled:   true,
					ToolCount:   5,
				},
				{
					ID:          "smcp-legacy-sse",
					Scope:       protocol.MCPScopeGlobal,
					Name:        "旧版工单服务",
					EndpointURL: "https://legacy.corp.example.com/sse",
					Transport:   protocol.MCPTransportStreamableHTTP,
					IsEnabled:   false,
					ToolCount:   3,
					LastError:   model.LegacySSEMigrationDefaultNotice,
				},
			})
			sh.App.AdminPersonalMCPPolicy.Set(&protocol.PersonalMCPPolicyDTO{
				AllowPersonalMCP: true,
				MaxPerUser:       10,
			})
			sh.App.ConnectionsOverview.Set(&protocol.ConnectionsOverviewResponse{
				PersonalMCPServers: []protocol.MCPServerDTO{
					{
						ID:          "pmcp-legacy-sse",
						Scope:       protocol.MCPScopeUser,
						Name:        "旧版个人服务",
						EndpointURL: "https://me.example.com/sse",
						Transport:   protocol.MCPTransportStreamableHTTP,
						IsEnabled:   false,
						ToolCount:   2,
						LastError:   "已移除 SSE 连接方式，请确认服务端支持 Streamable HTTP 后重新测试并启用",
					},
				},
				PersonalPolicy: protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10},
			})

			sh.ActiveRoute.Set(RouteAdmin)
			sh.AdminTab.Set(AdminTabConnections)

			tt := ui.NewTester(func() { renderRootView(sh) }, 1320, 880)
			tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
			tt.Frame()

			// Admin Shared MCP list subtitle omits transport label & shows legacy SSE recovery hint.
			if !tt.HasText("5 项工具 · 尚未同步") {
				t.Fatalf("expected Admin Shared MCP subtitle without transport label, texts=%v", tt.Texts())
			}
			if !tt.HasText(model.LegacySSEMigrationDefaultNotice) {
				t.Fatalf("expected Admin Shared MCP legacy SSE recovery notice, texts=%v", tt.Texts())
			}
			assertNoForbiddenJargon(t, tt.Texts(), "AdminConnectionsList_"+mode)

			// Admin Add OAuth App modal has zero Streamable HTTP / SSE controls.
			if err := tt.Click("+ 添加连接器应用"); err != nil {
				t.Fatalf("click + 添加连接器应用: %v", err)
			}
			tt.Frame()
			for _, ai := range tt.AccessAll() {
				if ai.Name == "Streamable HTTP" || ai.Name == "SSE" || strings.Contains(ai.Name, "传输协议") {
					t.Fatalf("Admin OAuth modal must not render SSE/transport control: %+v", ai)
				}
			}
			assertNoForbiddenJargon(t, tt.Texts(), "AdminOAuthModal_"+mode)
			if err := tt.Click("取消"); err != nil {
				t.Fatalf("close OAuth modal: %v", err)
			}
			tt.Frame()

			// Admin Add Shared MCP modal has zero Streamable HTTP / SSE controls.
			if err := tt.Click("+ 添加共享服务"); err != nil {
				t.Fatalf("click + 添加共享服务: %v", err)
			}
			tt.Frame()
			for _, ai := range tt.AccessAll() {
				if ai.Name == "Streamable HTTP" || ai.Name == "SSE" || strings.Contains(ai.Name, "传输协议") {
					t.Fatalf("Admin Shared MCP modal must not render SSE/transport control: %+v", ai)
				}
			}
			assertNoForbiddenJargon(t, tt.Texts(), "AdminSharedMCPModal_"+mode)
			if err := tt.Click("取消"); err != nil {
				t.Fatalf("close Shared MCP modal: %v", err)
			}
			tt.Frame()

			// Switch to User Settings -> Connections: verify legacy SSE recovery hint & zero SSE control in Personal MCP modal.
			sh.ActiveRoute.Set(RouteSettings)
			sh.SettingsTab.Set(SettingsTabConnections)
			tt.Frame()
			if !tt.HasText("旧版个人服务") || !tt.HasText(model.LegacySSEMigrationDefaultNotice) {
				t.Fatalf("expected User Personal MCP legacy SSE recovery notice, texts=%v", tt.Texts())
			}
			if err := tt.Click("+ 添加连接"); err != nil {
				t.Fatalf("click + 添加连接: %v", err)
			}
			tt.Frame()
			for _, ai := range tt.AccessAll() {
				if ai.Name == "Streamable HTTP" || ai.Name == "SSE" || strings.Contains(ai.Name, "传输协议") {
					t.Fatalf("User Custom MCP modal must not render SSE/transport control: %+v", ai)
				}
			}
			assertNoForbiddenJargon(t, tt.Texts(), "UserCustomMCPModal_"+mode)
			if err := tt.Click("取消"); err != nil {
				t.Fatalf("close Custom MCP modal: %v", err)
			}
			tt.Frame()

			assertReactiveClean(t, tt, "V26_ZeroSSE_"+mode)
		})
	}
}

func TestHeadlessV26_AdminDynamicOAuthCRUDModalAndBlocking(t *testing.T) {
	for _, mode := range []string{"light", "dark"} {
		t.Run("theme_"+mode, func(t *testing.T) {
			var mu sync.Mutex
			var apps []protocol.AdminOAuthConnectorAppDTO
			var lastTestReq protocol.UpsertAdminOAuthConnectorAppRequest
			var lastCreateReq protocol.UpsertAdminOAuthConnectorAppRequest
			var testCalls atomic.Int32
			var createCalls atomic.Int32
			var deleteCalls atomic.Int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/oauth-apps":
					mu.Lock()
					list := append([]protocol.AdminOAuthConnectorAppDTO(nil), apps...)
					mu.Unlock()
					writeJSON(w, http.StatusOK, protocol.OK(protocol.AdminOAuthAppsResponse{
						Apps:        list,
						CallbackURL: "https://fairy.example.com/v1/oauth/callback",
					}))
				case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/oauth-apps/test":
					testCalls.Add(1)
					var req protocol.UpsertAdminOAuthConnectorAppRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					mu.Lock()
					lastTestReq = req
					mu.Unlock()
					writeJSON(w, http.StatusOK, protocol.OK(protocol.TestOAuthConnectorAppResponse{
						OK:          true,
						SupportsDCR: true,
						Message:     "配置检测通过，已自动发现授权地址且支持自动注册",
					}))
				case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/oauth-apps":
					createCalls.Add(1)
					var req protocol.UpsertAdminOAuthConnectorAppRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					enabled := true
					if req.IsEnabled != nil {
						enabled = *req.IsEnabled
					}
					created := protocol.AdminOAuthConnectorAppDTO{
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
						IsEnabled:      enabled,
					}
					mu.Lock()
					lastCreateReq = req
					apps = append(apps, created)
					mu.Unlock()
					writeJSON(w, http.StatusCreated, protocol.OK(created))
				case r.Method == http.MethodDelete && r.URL.Path == "/v1/admin/oauth-apps/app-lan-1":
					deleteCalls.Add(1)
					mu.Lock()
					apps = nil
					mu.Unlock()
					writeJSON(w, http.StatusOK, protocol.OK(map[string]any{"deleted": true}))
				default:
					writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
				}
			}))
			defer srv.Close()

			st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v26_admin_"+mode+".db"))
			if err != nil {
				t.Fatalf("OpenLocalStore: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			sec := model.NewMemorySecretStore()
			client := model.NewClient(srv.URL, "dev-v26-admin", sec, srv.Client())
			app := model.NewAppState(st, client, sec)
			t.Cleanup(app.Shutdown)
			_ = app.SetAppearance(mode)
			sh := NewShellUI(app)
			sh.PlatformOS = "darwin"
			app.SetCurrentUser(&protocol.UserDTO{
				ID:       "u-admin",
				Email:    "owner@fairy.test",
				Nickname: "Owner",
				Role:     protocol.RoleAdmin,
				Status:   protocol.UserStatusActive,
			})
			app.SetGate(model.GateReady)
			app.AdminOAuthCallbackURL.Set("https://fairy.example.com/v1/oauth/callback")
			app.AdminOAuthApps.Set(nil)
			app.AdminPersonalMCPPolicy.Set(&protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10})

			sh.ActiveRoute.Set(RouteAdmin)
			sh.AdminTab.Set(AdminTabConnections)

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				}
				renderRootView(sh)
			}, 1320, 900)
			tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
			tt.Frame()

			// 1. 0-app empty state
			if !tt.HasText("暂未添加连接器应用，点击右上角添加支持用户账号授权的远端 MCP 应用") {
				t.Fatalf("expected 0-app empty state guidance, texts=%v", tt.Texts())
			}
			if sh.HasBlockingModalOpen() {
				t.Fatalf("expected no blocking modal open initially")
			}

			// 2. Open "+ 添加连接器应用" modal -> BindBlockingModal active, 11 colors + 16 icons + fixed Redirect URI
			if err := tt.Click("+ 添加连接器应用"); err != nil {
				t.Fatalf("click + 添加连接器应用: %v", err)
			}
			tt.Frame()
			if !sh.HasBlockingModalOpen() {
				t.Fatalf("expected BindBlockingModal active while Admin OAuth modal is open")
			}

			colorSwatches := 0
			iconButtons := 0
			for _, ai := range tt.AccessAll() {
				if strings.HasPrefix(ai.Name, "颜色 ") {
					colorSwatches++
				}
				if strings.HasPrefix(ai.Name, "图标 ") {
					iconButtons++
				}
			}
			if colorSwatches != 11 {
				t.Fatalf("expected 11 color swatches, got %d", colorSwatches)
			}
			if iconButtons != 16 {
				t.Fatalf("expected 16 icon buttons, got %d", iconButtons)
			}

			if !tt.HasText("https://fairy.example.com/v1/oauth/callback") {
				t.Fatalf("expected unified fixed callback URL visible immediately before save, texts=%v", tt.Texts())
			}

			// 3. One-click copy Redirect URI
			if err := tt.Click("一键复制"); err != nil {
				t.Fatalf("click 一键复制: %v", err)
			}
			tt.Frame()
			if !tt.HasText("已复制") {
				t.Fatalf("expected 已复制 feedback after clicking 一键复制, texts=%v", tt.Texts())
			}
			if got := uiCtx.Clipboard().Text(); got != "https://fairy.example.com/v1/oauth/callback" {
				t.Fatalf("expected clipboard to contain callback URL, got %q", got)
			}

			// 4. Reactive allow_private_ip linkage
			if !tt.HasText("服务地址（HTTPS）") {
				t.Fatalf("expected default HTTPS label before checking allow_private_ip, texts=%v", tt.Texts())
			}
			if err := tt.Click("允许连接器访问本地或内网地址"); err != nil {
				t.Fatalf("toggle allow_private_ip checkbox: %v", err)
			}
			tt.Frame()
			if !tt.HasText("服务地址（支持本地或内网 HTTP）") {
				t.Fatalf("expected reactive label after checking allow_private_ip, texts=%v", tt.Texts())
			}
			if !tt.HasText("允许连接本机、局域网或 Docker 内网中的 MCP 服务，且支持使用 http:// 地址") {
				t.Fatalf("expected fade-in helper text after checking allow_private_ip, texts=%v", tt.Texts())
			}

			// 5. Scroll down inside modal to verify auto-discovery collapsible pre-registered credentials & Manual mode 5 fields
			modalCenter := ui.Point{X: 660, Y: 450}
			tt.Scroll(modalCenter, 0, 500)
			tt.Frame()
			if err := tt.Click("展开预先申请的凭据"); err != nil {
				t.Fatalf("click 展开预先申请的凭据: %v", err)
			}
			tt.Frame()
			if !tt.HasText("Client ID（可选）") || !tt.HasText("Client Secret（可选）") {
				t.Fatalf("expected collapsible pre-registered credentials inputs, texts=%v", tt.Texts())
			}
			if err := tt.Click("手动配置"); err != nil {
				t.Fatalf("switch to 手动配置: %v", err)
			}
			tt.Frame()
			for _, want := range []string{
				"授权地址（Authorization URL）",
				"令牌地址（Token URL）",
				"Client ID",
				"Client Secret",
				"权限范围（Scopes，空格分隔，可选）",
			} {
				if !tt.HasText(want) {
					t.Fatalf("expected manual mode field %q, texts=%v", want, tt.Texts())
				}
			}
			if err := tt.Click("自动发现（推荐）"); err != nil {
				t.Fatalf("switch back to 自动发现（推荐）: %v", err)
			}
			tt.Frame()

			// 6. Scroll back to top of modal, pick custom color & icon, fill form, then scroll down to test draft & save
			tt.Scroll(modalCenter, 0, -600)
			tt.Frame()
			if err := tt.Click("颜色 晴空蓝"); err != nil {
				t.Fatalf("select color 晴空蓝: %v", err)
			}
			if err := tt.Click("图标 阅读"); err != nil {
				t.Fatalf("select icon 阅读: %v", err)
			}
			if err := tt.Click("连接器应用名称"); err != nil {
				t.Fatalf("focus 连接器应用名称: %v", err)
			}
			tt.Type("内网知识库")
			if err := tt.Click("连接器应用用途说明"); err != nil {
				t.Fatalf("focus 连接器应用用途说明: %v", err)
			}
			tt.Type("检索研发内部知识文档")
			if err := tt.Click("连接器服务地址"); err != nil {
				t.Fatalf("focus 连接器服务地址: %v", err)
			}
			tt.Type("http://10.0.0.12:8080/mcp")
			tt.Frame()

			tt.Scroll(modalCenter, 0, 700)
			tt.Frame()
			if err := tt.Click("测试配置"); err != nil {
				t.Fatalf("click 测试配置: %v", err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("配置检测通过，已自动发现授权地址且支持自动注册") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if !tt.HasText("配置检测通过，已自动发现授权地址且支持自动注册") {
				t.Fatalf("expected draft test success message, texts=%v", tt.Texts())
			}
			mu.Lock()
			gotTest := lastTestReq
			mu.Unlock()
			if testCalls.Load() != 1 || !gotTest.AllowPrivateIP || gotTest.MCPEndpointURL != "http://10.0.0.12:8080/mcp" {
				t.Fatalf("unexpected draft test request: calls=%d req=%+v", testCalls.Load(), gotTest)
			}

			if err := tt.Click("保存"); err != nil {
				t.Fatalf("click 保存: %v", err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if !sh.HasBlockingModalOpen() && tt.HasText("内网知识库") && tt.HasText("内网") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if sh.HasBlockingModalOpen() {
				t.Fatalf("expected OAuth modal closed after save")
			}
			if !tt.HasText("内网知识库") || !tt.HasText("内网") {
				t.Fatalf("expected saved OAuth app row with 内网 pill, texts=%v", tt.Texts())
			}
			mu.Lock()
			gotCreate := lastCreateReq
			mu.Unlock()
			if createCalls.Load() != 1 || gotCreate.Icon != "book" || gotCreate.Color != "sky" || !gotCreate.AllowPrivateIP {
				t.Fatalf("unexpected create request: calls=%d req=%+v", createCalls.Load(), gotCreate)
			}

			// 7. Cascade-disconnect delete confirmation
			if err := tt.Click("删除"); err != nil {
				t.Fatalf("click 删除: %v", err)
			}
			tt.Frame()
			if !sh.HasBlockingModalOpen() {
				t.Fatalf("expected BindBlockingModal active on delete confirmation dialog")
			}
			if !tt.HasText("删除连接器应用“内网知识库”？") || !tt.HasText("删除后，所有已授权该应用的用户的连接将同步断开，且无法恢复。") {
				t.Fatalf("expected cascade-disconnect confirmation copy, texts=%v", tt.Texts())
			}
			if err := tt.Click("确认删除"); err != nil {
				t.Fatalf("click 确认删除: %v", err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if deleteCalls.Load() == 1 && tt.HasText("暂未添加连接器应用，点击右上角添加支持用户账号授权的远端 MCP 应用") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if deleteCalls.Load() != 1 {
				t.Fatalf("expected DELETE /v1/admin/oauth-apps/app-lan-1 called once, got %d", deleteCalls.Load())
			}

			assertNoForbiddenJargon(t, tt.Texts(), "AdminDynamicOAuth_"+mode)
			assertReactiveClean(t, tt, "AdminDynamicOAuth_"+mode)
		})
	}
}

func TestHeadlessV26_UserSettingsConnectionsDynamicCopyRefreshAndPrivateIP(t *testing.T) {
	for _, mode := range []string{"light", "dark"} {
		t.Run("theme_"+mode, func(t *testing.T) {
			var mu sync.Mutex
			syncStarted := make(chan struct{}, 1)
			releaseSync := make(chan struct{})
			var syncCalls atomic.Int32
			var createCalls atomic.Int32
			var lastCreateReq protocol.CreateMCPServerRequest
			var personalServers []protocol.MCPServerDTO

			oauthItems := []protocol.UserOAuthConnectorItemDTO{
				{
					AppID:          "app-1",
					SourceKey:      "oauth:app-1",
					Name:           "日历助手",
					Description:    "查看与安排会议日程",
					Icon:           "calendar",
					Color:          "sky",
					Status:         protocol.OAuthStatusConnected,
					AccountLabel:   "alice@corp.com",
					ToolCount:      12,
					ToolsTruncated: false,
				},
				{
					AppID:          "app-2",
					SourceKey:      "oauth:app-2",
					Name:           "团队文档",
					Description:    "搜索与整理项目文档",
					Icon:           "book",
					Color:          "violet",
					Status:         protocol.OAuthStatusConnected,
					AccountLabel:   "Acme Space",
					ToolCount:      64,
					ToolsTruncated: true,
				},
				{
					AppID:          "app-3",
					SourceKey:      "oauth:app-3",
					Name:           "研发看板",
					Description:    "追踪任务状态",
					Icon:           "briefcase",
					Color:          "amber",
					Status:         protocol.OAuthStatusConnected,
					AccountLabel:   "",
					ToolCount:      8,
					ToolsTruncated: false,
				},
				{
					AppID:          "app-4",
					SourceKey:      "oauth:app-4",
					Name:           "超大规模工具集",
					Description:    "企业级自动化接口",
					Icon:           "terminal",
					Color:          "emerald",
					Status:         protocol.OAuthStatusConnected,
					AccountLabel:   "",
					ToolCount:      64,
					ToolsTruncated: true,
				},
				{
					AppID:       "app-5",
					SourceKey:   "oauth:app-5",
					Name:        "未连接服务",
					Description: "尚未授权的外部服务",
					Icon:        "globe",
					Color:       "cobalt",
					Status:      protocol.OAuthStatusNotConnected,
				},
				{
					AppID:        "app-6",
					SourceKey:    "oauth:app-6",
					Name:         "已过期服务",
					Description:  "需要重新授权的外部服务",
					Icon:         "shield",
					Color:        "coral",
					Status:       protocol.OAuthStatusNeedsReauth,
					AccountLabel: "old@corp.com",
				},
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/connectors/oauth/app-1/sync":
					syncCalls.Add(1)
					select {
					case syncStarted <- struct{}{}:
					default:
					}
					<-releaseSync
					writeJSON(w, http.StatusOK, protocol.OK(protocol.SyncOAuthConnectorToolsResponse{
						OK:        true,
						ToolCount: 12,
						Connector: oauthItems[0],
					}))
				case r.Method == http.MethodPost && r.URL.Path == "/v1/connections/mcp-servers":
					createCalls.Add(1)
					var req protocol.CreateMCPServerRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					created := protocol.MCPServerDTO{
						ID:             "pmcp-lan-1",
						Scope:          protocol.MCPScopeUser,
						Name:           req.Name,
						EndpointURL:    req.EndpointURL,
						Transport:      req.Transport,
						AllowPrivateIP: req.AllowPrivateIP,
						AuthType:       req.AuthType,
						IsEnabled:      true,
						ToolCount:      4,
					}
					mu.Lock()
					lastCreateReq = req
					personalServers = append(personalServers, created)
					mu.Unlock()
					writeJSON(w, http.StatusCreated, protocol.OK(created))
				case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors":
					mu.Lock()
					ps := append([]protocol.MCPServerDTO(nil), personalServers...)
					mu.Unlock()
					writeJSON(w, http.StatusOK, protocol.OK(protocol.ConnectionsOverviewResponse{
						OAuthConnectors:    oauthItems,
						PersonalMCPServers: ps,
						PersonalPolicy:     protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10},
					}))
				default:
					writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
				}
			}))
			defer srv.Close()

			st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v26_settings_"+mode+".db"))
			if err != nil {
				t.Fatalf("OpenLocalStore: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			sec := model.NewMemorySecretStore()
			client := model.NewClient(srv.URL, "dev-v26-user", sec, srv.Client())
			app := model.NewAppState(st, client, sec)
			t.Cleanup(app.Shutdown)
			_ = app.SetAppearance(mode)
			sh := NewShellUI(app)
			sh.PlatformOS = "darwin"
			app.SetCurrentUser(&protocol.UserDTO{
				ID:       "u1",
				Email:    "u1@fairy.test",
				Nickname: "Alice",
				Role:     protocol.RoleUser,
				Status:   protocol.UserStatusActive,
			})
			app.SetGate(model.GateReady)

			sh.ActiveRoute.Set(RouteSettings)
			sh.SettingsTab.Set(SettingsTabConnections)

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				}
				renderRootView(sh)
			}, 1280, 1100)
			tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})

			// 1. 0 enabled OAuth apps with shared MCP -> 常用服务 hidden, 平台共享能力 shown
			enabledTrue := true
			app.ConnectionsOverview.Set(&protocol.ConnectionsOverviewResponse{
				SharedMCPServers: []protocol.MCPServerDTO{
					{
						ID:             "smcp-lan",
						Scope:          protocol.MCPScopeGlobal,
						Name:           "公司内网文档",
						Description:    "检索内部知识库",
						AllowPrivateIP: true,
						IsEnabled:      true,
						ForceReadOnly:  true,
						UserEnabled:    &enabledTrue,
					},
				},
				PersonalPolicy: protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: false, MaxPerUser: 10},
			})
			tt.Frame()
			if tt.HasText("常用服务") {
				t.Fatalf("常用服务 must be hidden when 0 enabled OAuth apps")
			}
			if !tt.HasText("平台共享能力") || !tt.HasText("公司内网文档") || !tt.HasText("内网") {
				t.Fatalf("expected 平台共享能力 with 内网 pill, texts=%v", tt.Texts())
			}

			// 2. All 3 groups unavailable -> single-line gentle guidance
			app.ConnectionsOverview.Set(&protocol.ConnectionsOverviewResponse{
				PersonalPolicy: protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: false, MaxPerUser: 10},
			})
			tt.Frame()
			if !tt.HasText("暂未开启任何外部连接服务，如需接入常用外部应用请联系管理员") {
				t.Fatalf("expected single-line gentle empty state, texts=%v", tt.Texts())
			}

			// 3. Populate all 6 OAuth states + PersonalPolicy enabled
			app.ConnectionsOverview.Set(&protocol.ConnectionsOverviewResponse{
				OAuthConnectors: oauthItems,
				PersonalPolicy:  protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10},
			})
			tt.Frame()

			for _, want := range []string{
				"常用服务",
				"alice@corp.com",
				"Acme Space · 已加载前 64 项能力",
				"搜索与整理项目文档",
				"已连接 · 8 项能力",
				"已连接 · 已加载前 64 项能力",
				"需要重新连接",
				"重新连接",
				"连接",
			} {
				if !tt.HasText(want) {
					t.Fatalf("expected %q in user OAuth rows, texts=%v", want, tt.Texts())
				}
			}

			// Verify 刷新 button exists ONLY for connected items (4 items), NOT for not_connected / needs_reauth
			refreshButtons := 0
			for _, ai := range tt.AccessAll() {
				if strings.HasPrefix(ai.Name, "刷新 ") {
					refreshButtons++
					if ai.Name == "刷新 未连接服务" || ai.Name == "刷新 已过期服务" {
						t.Fatalf("refresh button must NOT appear for non-connected row %q", ai.Name)
					}
				}
			}
			if refreshButtons != 4 {
				t.Fatalf("expected exactly 4 refresh buttons (connected rows only), got %d", refreshButtons)
			}

			// 4. Click "刷新 日历助手" -> enters 刷新中… disabled state -> release -> notice shown
			if err := tt.Click("刷新 日历助手"); err != nil {
				t.Fatalf("click 刷新 日历助手: %v", err)
			}
			select {
			case <-syncStarted:
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for POST /v1/connectors/oauth/app-1/sync")
			}
			tt.Frame()
			if !tt.HasText("刷新中…") {
				t.Fatalf("expected 刷新中… while sync is in flight, texts=%v", tt.Texts())
			}
			close(releaseSync)
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("已同步 日历助手 的最新能力") && !tt.HasText("刷新中…") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if syncCalls.Load() != 1 || !tt.HasText("已同步 日历助手 的最新能力") {
				t.Fatalf("expected sync completion notice, calls=%d texts=%v", syncCalls.Load(), tt.Texts())
			}

			// Offline disables refresh button
			app.OfflineMode.Set(true)
			tt.Frame()
			foundDisabledRefresh := false
			for _, ai := range tt.AccessAll() {
				if ai.Name == "刷新 日历助手" && ai.Disabled {
					foundDisabledRefresh = true
					break
				}
			}
			if !foundDisabledRefresh {
				t.Fatalf("expected refresh button disabled when OfflineMode=true")
			}
			app.OfflineMode.Set(false)
			tt.Frame()

			// 5. Personal MCP modal: allow_private_ip linkage, public http:// rejection, metadata guard, LAN save
			if err := tt.Click("+ 添加连接"); err != nil {
				t.Fatalf("click + 添加连接: %v", err)
			}
			tt.Frame()
			if !sh.HasBlockingModalOpen() {
				t.Fatalf("expected BindBlockingModal active when Personal MCP modal opens")
			}
			if err := tt.Click("连接名称"); err != nil {
				t.Fatalf("focus 连接名称: %v", err)
			}
			tt.Type("本地 MCP")
			if err := tt.Click("服务地址"); err != nil {
				t.Fatalf("focus 服务地址: %v", err)
			}
			tt.Type("http://public.example.com/mcp")
			tt.Frame()
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("click 保存 on public http: %v", err)
			}
			tt.Frame()
			if !tt.HasText("未勾选「允许访问本地或内网地址」时，仅支持公网 https:// 地址") {
				t.Fatalf("expected unchecked http error, texts=%v", tt.Texts())
			}

			// Enable allow_private_ip -> verify reactive label, public http still rejected, metadata blocked without jargon
			if err := tt.Click("允许自定义连接访问本地或内网地址"); err != nil {
				t.Fatalf("toggle allow_private_ip: %v", err)
			}
			tt.Frame()
			if !tt.HasText("服务地址（支持本地或内网 HTTP）") {
				t.Fatalf("expected reactive label in Personal MCP modal, texts=%v", tt.Texts())
			}
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("click 保存 on public http with allow_private_ip=true: %v", err)
			}
			tt.Frame()
			if !tt.HasText("公网地址请使用 https://") {
				t.Fatalf("expected public http still rejected when allow_private_ip=true, texts=%v", tt.Texts())
			}

			// Replace endpoint with cloud metadata address -> blocked without SSRF/169.254 jargon
			if err := tt.Click("服务地址"); err != nil {
				t.Fatalf("focus 服务地址: %v", err)
			}
			tt.Key(ui.Cmd, ui.KeyA)
			tt.Key(0, ui.KeyBackspace)
			tt.Type("http://169.254.169.254/mcp")
			tt.Frame()
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("click 保存 on metadata address: %v", err)
			}
			tt.Frame()
			if !tt.HasText("出于安全限制，不允许访问该地址或端口") {
				t.Fatalf("expected consumer-friendly metadata block error, texts=%v", tt.Texts())
			}
			filteredTexts := make([]string, 0, len(tt.Texts()))
			for _, txt := range tt.Texts() {
				if txt == "http://169.254.169.254/mcp" {
					continue
				}
				filteredTexts = append(filteredTexts, txt)
			}
			assertNoForbiddenJargon(t, filteredTexts, "PersonalMCPMetadataError_"+mode)

			// Replace endpoint with localhost http:// -> succeeds with allow_private_ip=true & streamable_http
			if err := tt.Click("服务地址"); err != nil {
				t.Fatalf("focus 服务地址: %v", err)
			}
			tt.Key(ui.Cmd, ui.KeyA)
			tt.Key(0, ui.KeyBackspace)
			tt.Type("http://127.0.0.1:8080/mcp")
			tt.Frame()
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("click 保存 on localhost http: %v", err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if !sh.HasBlockingModalOpen() && tt.HasText("本地 MCP") && tt.HasText("内网") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if sh.HasBlockingModalOpen() || createCalls.Load() != 1 {
				t.Fatalf("expected Personal MCP saved and modal closed, open=%v calls=%d", sh.HasBlockingModalOpen(), createCalls.Load())
			}
			mu.Lock()
			gotCreate := lastCreateReq
			mu.Unlock()
			if !gotCreate.AllowPrivateIP || gotCreate.Transport != protocol.MCPTransportStreamableHTTP || gotCreate.EndpointURL != "http://127.0.0.1:8080/mcp" {
				t.Fatalf("unexpected Personal MCP create payload: %+v", gotCreate)
			}

			assertNoForbiddenJargon(t, tt.Texts(), "UserSettingsConnections_"+mode)
			assertReactiveClean(t, tt, "UserSettingsConnections_"+mode)
		})
	}
}

func TestHeadlessV26_InspectorAndApprovalDynamicIcons(t *testing.T) {
	for _, mode := range []string{"light", "dark"} {
		t.Run("theme_"+mode, func(t *testing.T) {
			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			_ = sh.App.SetAppearance(mode)
			now := time.Now().UTC()

			sh.App.SetCurrentUser(&protocol.UserDTO{
				ID:       "u1",
				Email:    "u1@fairy.test",
				Nickname: "Zane",
				Role:     protocol.RoleUser,
				Status:   protocol.UserStatusActive,
			})
			sh.App.SetGate(model.GateReady)
			sh.App.SetBots([]protocol.BotDTO{
				{ID: "bot-1", UserID: "u1", Name: "工作助手", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true},
			})
			sh.App.SetSelectedBotID("bot-1")
			sh.App.ConnectionsOverview.Set(&protocol.ConnectionsOverviewResponse{
				OAuthConnectors: []protocol.UserOAuthConnectorItemDTO{
					{
						AppID:     "app-fallback",
						SourceKey: "oauth:app-fallback",
						Name:      "团队看板",
						Icon:      "briefcase",
						Color:     "amber",
						Status:    protocol.OAuthStatusConnected,
					},
				},
			})

			bs := sh.App.BotState("bot-1")
			bs.Connectors.Set([]protocol.BotConnectorItemDTO{
				{
					SourceKey:    "oauth:app-doc",
					Kind:         protocol.BotConnectorKindOAuth,
					DisplayName:  "企业文档",
					AccountLabel: "zane@corp.com",
					Icon:         "book",
					Color:        "violet",
					IsEnabled:    true,
				},
				{
					SourceKey:   "mcp:smcp-1",
					Kind:        protocol.BotConnectorKindMCPGlobal,
					DisplayName: "全站知识库",
					IsEnabled:   true,
				},
			})

			msgs := []protocol.MessageDTO{
				{
					ID:        "m-u1",
					BotID:     "bot-1",
					Seq:       1,
					Role:      protocol.MessageRoleUser,
					Content:   "帮我更新文档和看板",
					Status:    protocol.MessageStatusCompleted,
					CreatedAt: now.Add(-time.Minute),
				},
				{
					ID:        "m-a1",
					BotID:     "bot-1",
					Seq:       2,
					Role:      protocol.MessageRoleAssistant,
					Content:   "请确认以下操作：",
					Status:    protocol.MessageStatusAwaitingApproval,
					CreatedAt: now,
					Approvals: []protocol.ToolApprovalDTO{
						{
							ID:         "ap-meta",
							BotID:      "bot-1",
							MessageID:  "m-a1",
							SourceKey:  "oauth:app-doc",
							Icon:       "book",
							Color:      "violet",
							HumanTitle: "在企业文档新建页面",
							RiskLevel:  protocol.ToolApprovalRiskWrite,
							Status:     protocol.ToolApprovalPending,
							HumanFields: []protocol.ToolApprovalFieldDTO{
								{Label: "标题", Value: "V2.6 接入指南"},
							},
						},
						{
							ID:         "ap-fallback",
							BotID:      "bot-1",
							MessageID:  "m-a1",
							SourceKey:  "oauth:app-fallback",
							HumanTitle: "在团队看板移动卡片",
							RiskLevel:  protocol.ToolApprovalRiskWrite,
							Status:     protocol.ToolApprovalPending,
							HumanFields: []protocol.ToolApprovalFieldDTO{
								{Label: "目标列", Value: "已完成"},
							},
						},
					},
				},
			}
			sh.App.Messages.Set(msgs)
			bs.Messages.Set(msgs)
			sh.InspectorOpen.Set(true)
			sh.InspectorTab.Set(InspectorTabConfig)

			// Verify helper resolution for both UIMeta and overview cache fallback.
			if ic, col := resolveApprovalConnectorIconColor(sh, msgs[1].Approvals[0]); ic != "book" || col != "violet" {
				t.Fatalf("expected UIMeta icon/color book/violet, got %q/%q", ic, col)
			}
			if ic, col := resolveApprovalConnectorIconColor(sh, msgs[1].Approvals[1]); ic != "briefcase" || col != "amber" {
				t.Fatalf("expected fallback icon/color briefcase/amber, got %q/%q", ic, col)
			}

			// Main window render
			tt := ui.NewTester(func() { renderRootView(sh) }, 1320, 900)
			tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
			tt.Advance(240 * time.Millisecond)

			for _, want := range []string{"外部连接", "企业文档", "全站知识库", "在企业文档新建页面", "在团队看板移动卡片"} {
				if !tt.HasText(want) {
					t.Fatalf("expected %q in main window, texts=%v", want, tt.Texts())
				}
			}
			assertNoForbiddenJargon(t, tt.Texts(), "MainWindowDynamicIcons_"+mode)
			assertReactiveClean(t, tt, "MainWindowDynamicIcons_"+mode)

			// Standalone window render
			soloInspOpen := ui.NewSignal(false)
			soloInspTab := ui.NewSignal(InspectorTabMemory)
			soloSearchOpen := ui.NewSignal(false)
			ttStandalone := ui.NewTester(func() {
				renderStandaloneBotView(sh, "bot-1", soloInspOpen, soloInspTab, soloSearchOpen, nil)
			}, 920, 780)
			ttStandalone.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
			ttStandalone.Advance(200 * time.Millisecond)
			for _, want := range []string{"在企业文档新建页面", "在团队看板移动卡片"} {
				if !ttStandalone.HasText(want) {
					t.Fatalf("expected %q in standalone window, texts=%v", want, ttStandalone.Texts())
				}
			}
			assertNoForbiddenJargon(t, ttStandalone.Texts(), "StandaloneWindowDynamicIcons_"+mode)
			assertReactiveClean(t, ttStandalone, "StandaloneWindowDynamicIcons_"+mode)
		})
	}
}
