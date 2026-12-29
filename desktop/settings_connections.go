package main

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func defaultOpenExternalURL(rawURL string) error {
	return mygo.Shell.OpenExternal(rawURL)
}

func (sh *ShellUI) openExternalOAuthURL(rawURL string, allowPrivateIP bool) error {
	baseURL := ""
	if sh != nil && sh.App != nil && sh.App.Client != nil {
		baseURL = sh.App.Client.BaseURL()
	}
	cleanURL, err := model.NormalizeAndValidateOAuthAuthorizeURL(rawURL, baseURL, allowPrivateIP)
	if err != nil {
		return err
	}
	opener := defaultOpenExternalURL
	if sh != nil && sh.OpenExternalURL != nil {
		opener = sh.OpenExternalURL
	}
	return opener(cleanURL)
}

func mcpAuthTypeLabel(a protocol.MCPAuthType) string {
	switch a {
	case protocol.MCPAuthBearer:
		return "Bearer Token"
	case protocol.MCPAuthAPIKey:
		return "API Key"
	case protocol.MCPAuthCustomHeaders:
		return "自定义请求头"
	case protocol.MCPAuthOAuth:
		return "MCP OAuth"
	default:
		return "无需认证"
	}
}

func parseCustomHeadersInput(raw string) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	out := make(map[string]string)
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idx := strings.Index(line, ":")
		if idx <= 0 {
			return nil, fmt.Errorf("请求头格式不正确，请按每行「Header: Value」填写")
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		if k == "" || v == "" {
			return nil, fmt.Errorf("请求头名称与值均不能为空")
		}
		out[k] = v
	}
	return out, nil
}

func cloneStringBoolMap(src map[string]bool) map[string]bool {
	out := make(map[string]bool, len(src))
	for k, v := range src {
		if v {
			out[k] = true
		}
	}
	return out
}

// renderConnectionsSettingsTab implements V2.6 / V5.3 "设置 → 连接" (3 macOS Inset Groups, centered 720px):
//   - Group 1: 常用服务（动态 OAuth 连接器；0 启用应用时整组隐藏）
//   - Group 2: 平台共享能力（0 共享服务时整组隐藏）
//   - Group 3: 自定义连接（远端 MCP，Streamable HTTP only + per-record allow_private_ip）
//   - All 3 unavailable: single-line gentle empty state
func renderConnectionsSettingsTab(sh *ShellUI) {
	pageNotice := ui.NewSignal("")
	pageErr := ui.NewSignal("")
	pendingOAuthAppID := ui.NewSignal("")
	syncingOAuthApps := ui.NewSignalFunc(map[string]bool{}, nil)
	testingPersonalMCPs := ui.NewSignalFunc(map[string]bool{}, nil)

	disconnectOpen := ui.NewSignal(false)
	disconnectTarget := ui.NewSignalFunc[*protocol.UserOAuthConnectorItemDTO](nil, nil)

	deleteMCPOpen := ui.NewSignal(false)
	deleteMCPTarget := ui.NewSignalFunc[*protocol.MCPServerDTO](nil, nil)

	// Custom Remote MCP Add/Edit Modal state (guarded by connModalGen, Streamable HTTP only).
	modalOpen := ui.NewSignal(false)
	modalMode := ui.NewSignal("create") // "create" | "edit"
	editingID := ui.NewSignal("")
	editHasSecret := ui.NewSignal(false)

	nameSig := ui.NewSignal("")
	endpointSig := ui.NewSignal("")
	allowPrivSig := ui.NewSignal(false)
	authTypeSig := ui.NewSignal(string(protocol.MCPAuthNone))
	authHeaderSig := ui.NewSignal("X-API-Key")
	authSecretSig := ui.NewSignal("")
	customHeadersSig := ui.NewSignal("")

	modalSaving := ui.NewSignal(false)
	modalTesting := ui.NewSignal(false)
	modalErr := ui.NewSignal("")
	modalTestOK := ui.NewSignal("")

	sh.BindBlockingModal(disconnectOpen)
	sh.BindBlockingModal(deleteMCPOpen)
	sh.BindBlockingModal(modalOpen)

	var connModalGen uint64
	var oauthGen atomic.Uint64
	var oauthStartCancel context.CancelFunc
	var mcpEditBaseline *protocol.MCPServerDTO
	var tabAlive atomic.Bool
	tabAlive.Store(true)

	cancelPendingOAuth := func() {
		oauthGen.Add(1)
		if oauthStartCancel != nil {
			oauthStartCancel()
			oauthStartCancel = nil
		}
	}

	currentAccountID := func() string {
		if u := sh.App.CurrentUser.Peek(); u != nil {
			return u.ID
		}
		return ""
	}

	setSyncingOAuthApp := func(appID string, busy bool) {
		next := cloneStringBoolMap(syncingOAuthApps.Peek())
		if busy {
			next[appID] = true
		} else {
			delete(next, appID)
		}
		syncingOAuthApps.Set(next)
	}

	setTestingPersonalMCP := func(serverID string, busy bool) {
		next := cloneStringBoolMap(testingPersonalMCPs.Peek())
		if busy {
			next[serverID] = true
		} else {
			delete(next, serverID)
		}
		testingPersonalMCPs.Set(next)
	}

	ui.OnCleanup(func() {
		tabAlive.Store(false)
		connModalGen++
		cancelPendingOAuth()
	})

	// Reset modals, pending OAuth state, and busy flags on account switch or logout.
	userWatchInit := false
	ui.Watch(sh.App.CurrentUser.Get, func(_, _ *protocol.UserDTO) {
		if !userWatchInit {
			userWatchInit = true
			return
		}
		connModalGen++
		cancelPendingOAuth()
		mcpEditBaseline = nil
		pendingOAuthAppID.Set("")
		syncingOAuthApps.Set(map[string]bool{})
		testingPersonalMCPs.Set(map[string]bool{})
		disconnectOpen.Set(false)
		deleteMCPOpen.Set(false)
		modalOpen.Set(false)
		modalSaving.Set(false)
		modalTesting.Set(false)
		modalErr.Set("")
		modalTestOK.Set("")
		authSecretSig.Set("")
		customHeadersSig.Set("")
		pageErr.Set("")
		pageNotice.Set("")
	})

	// Clear waiting OAuth badge automatically when SSE refreshes the connector to connected,
	// or when the app is disabled/deleted by an admin while waiting.
	ovWatchInit := false
	ui.Watch(sh.App.ConnectionsOverview.Get, func(ov, _ *protocol.ConnectionsOverviewResponse) {
		if !ovWatchInit {
			ovWatchInit = true
			return
		}
		pending := pendingOAuthAppID.Peek()
		if pending == "" || ov == nil {
			return
		}
		found := false
		for _, item := range ov.OAuthConnectors {
			if item.AppID == pending {
				found = true
				if item.Status == protocol.OAuthStatusConnected {
					pendingOAuthAppID.Set("")
					pageNotice.Set(item.Name + " 已连接")
				}
				return
			}
		}
		if !found {
			cancelPendingOAuth()
			pendingOAuthAppID.Set("")
			pageNotice.Set("")
		}
	})

	// Bump connModalGen on close so any in-flight save/test callback is discarded.
	modalWatchInit := false
	ui.Watch(modalOpen.Get, func(open, prev bool) {
		if !modalWatchInit {
			modalWatchInit = true
			return
		}
		if !open && prev {
			connModalGen++
			modalSaving.Set(false)
			modalTesting.Set(false)
			modalErr.Set("")
			modalTestOK.Set("")
			authSecretSig.Set("")
			customHeadersSig.Set("")
		}
	})

	openCreateModal := func() {
		connModalGen++
		mcpEditBaseline = nil
		modalMode.Set("create")
		editingID.Set("")
		editHasSecret.Set(false)
		nameSig.Set("")
		endpointSig.Set("")
		allowPrivSig.Set(false)
		authTypeSig.Set(string(protocol.MCPAuthNone))
		authHeaderSig.Set("X-API-Key")
		authSecretSig.Set("")
		customHeadersSig.Set("")
		modalSaving.Set(false)
		modalTesting.Set(false)
		modalErr.Set("")
		modalTestOK.Set("")
		modalOpen.Set(true)
	}

	openEditModal := func(srv protocol.MCPServerDTO) {
		connModalGen++
		cp := srv
		mcpEditBaseline = &cp
		modalMode.Set("edit")
		editingID.Set(srv.ID)
		editHasSecret.Set(srv.HasAuthSecret)
		nameSig.Set(srv.Name)
		endpointSig.Set(srv.EndpointURL)
		allowPrivSig.Set(srv.AllowPrivateIP)
		if srv.AuthType.IsValid() && srv.AuthType != protocol.MCPAuthOAuth {
			authTypeSig.Set(string(srv.AuthType))
		} else {
			authTypeSig.Set(string(protocol.MCPAuthNone))
		}
		if strings.TrimSpace(srv.AuthHeaderName) != "" {
			authHeaderSig.Set(srv.AuthHeaderName)
		} else {
			authHeaderSig.Set("X-API-Key")
		}
		authSecretSig.Set("")
		customHeadersSig.Set("")
		modalSaving.Set(false)
		modalTesting.Set(false)
		modalErr.Set("")
		modalTestOK.Set("")
		modalOpen.Set(true)
	}

	startOAuth := func(conn protocol.UserOAuthConnectorItemDTO) {
		if sh.App.OfflineMode.Peek() {
			pageErr.Set("当前处于离线状态，无法连接外部服务")
			return
		}
		if pendingOAuthAppID.Peek() == conn.AppID {
			return
		}
		cancelPendingOAuth()
		gen := oauthGen.Load()
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		reqCtx, cancelReq := context.WithCancel(sessCtx)
		oauthStartCancel = cancelReq
		pageErr.Set("")
		pageNotice.Set("")
		pendingOAuthAppID.Set(conn.AppID)
		go func(appID string) {
			resp, err := sh.App.StartOAuthConnection(reqCtx, appID)
			sh.App.RunOnUI(func() {
				defer cancelReq()
				if !tabAlive.Load() || oauthGen.Load() != gen || reqCtx.Err() != nil || sessCtx.Err() != nil || currentAccountID() != startUID {
					return
				}
				oauthStartCancel = nil
				if err != nil {
					pendingOAuthAppID.Set("")
					pageErr.Set(formatAdminAPIError(err))
					return
				}
				openErr := sh.openExternalOAuthURL(resp.AuthorizeURL, resp.AllowPrivateIP)
				if openErr != nil {
					pendingOAuthAppID.Set("")
					pageErr.Set("无法打开系统浏览器：" + openErr.Error())
					return
				}
				pageNotice.Set("已在系统浏览器中打开授权页面，完成授权后将自动刷新状态")
			})
		}(conn.AppID)
	}

	syncOAuth := func(conn protocol.UserOAuthConnectorItemDTO) {
		if sh.App.OfflineMode.Peek() || syncingOAuthApps.Peek()[conn.AppID] {
			return
		}
		gen := oauthGen.Load()
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		pageErr.Set("")
		setSyncingOAuthApp(conn.AppID, true)
		go func(appID, appName string) {
			resp, err := sh.App.SyncOAuthConnection(sessCtx, appID)
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || currentAccountID() != startUID {
					return
				}
				setSyncingOAuthApp(appID, false)
				if oauthGen.Load() != gen {
					return
				}
				if err != nil {
					pageNotice.Set("")
					pageErr.Set(formatAdminAPIError(err))
					return
				}
				if !resp.OK {
					pageNotice.Set("")
					msg := strings.TrimSpace(resp.Message)
					if msg == "" {
						msg = "刷新 " + appName + " 能力失败，请检查授权状态后重试"
					}
					pageErr.Set(msg)
					return
				}
				pageErr.Set("")
				pageNotice.Set("已同步 " + appName + " 的最新能力")
			})
		}(conn.AppID, conn.Name)
	}

	buildMCPFormPayload := func() (
		name string,
		endpoint string,
		allowPrivateIP bool,
		authType protocol.MCPAuthType,
		headerName string,
		secret string,
		headers map[string]string,
		errMsg string,
	) {
		name = strings.TrimSpace(nameSig.Peek())
		endpoint = strings.TrimSpace(endpointSig.Peek())
		allowPrivateIP = allowPrivSig.Peek()
		if name == "" {
			return "", "", false, "", "", "", nil, "请输入连接名称"
		}
		if vErr := model.ValidateMCPEndpointInput(endpoint, allowPrivateIP); vErr != "" {
			return "", "", false, "", "", "", nil, vErr
		}
		authType = protocol.MCPAuthType(strings.TrimSpace(authTypeSig.Peek()))
		if !authType.IsValid() {
			authType = protocol.MCPAuthNone
		}
		headerName = strings.TrimSpace(authHeaderSig.Peek())
		secret = strings.TrimSpace(authSecretSig.Peek())
		if authType == protocol.MCPAuthCustomHeaders {
			parsed, pErr := parseCustomHeadersInput(customHeadersSig.Peek())
			if pErr != nil {
				return "", "", false, "", "", "", nil, pErr.Error()
			}
			headers = parsed
		}
		return name, endpoint, allowPrivateIP, authType, headerName, secret, headers, ""
	}

	saveOrUpdateUserMCP := func(ctx context.Context, isEdit bool, targetID string, name, endpoint string, allowPrivateIP bool, authType protocol.MCPAuthType, headerName, secret string, headers map[string]string) (protocol.MCPServerDTO, error) {
		transport := protocol.MCPTransportStreamableHTTP
		if !isEdit || targetID == "" {
			return sh.App.CreateUserMCPServer(ctx, protocol.CreateMCPServerRequest{
				Name:           name,
				EndpointURL:    endpoint,
				Transport:      transport,
				AllowPrivateIP: allowPrivateIP,
				AuthType:       authType,
				AuthHeaderName: headerName,
				AuthSecret:     secret,
				CustomHeaders:  headers,
			})
		}
		req := protocol.UpdateMCPServerRequest{
			Name:           &name,
			EndpointURL:    &endpoint,
			Transport:      &transport,
			AllowPrivateIP: &allowPrivateIP,
			AuthType:       &authType,
		}
		if authType == protocol.MCPAuthAPIKey && headerName != "" {
			req.AuthHeaderName = &headerName
		}
		if secret != "" {
			req.AuthSecret = &secret
		}
		if len(headers) > 0 {
			req.CustomHeaders = headers
		}
		return sh.App.UpdateUserMCPServer(ctx, targetID, req)
	}

	isPersonalMCPEditUnchanged := func(endpoint string, allowPrivateIP bool, authType protocol.MCPAuthType, headerName, secret string, headers map[string]string) bool {
		if mcpEditBaseline == nil {
			return false
		}
		b := mcpEditBaseline
		baseAuth := b.AuthType
		if baseAuth == "" {
			baseAuth = protocol.MCPAuthNone
		}
		if strings.TrimSpace(b.EndpointURL) != endpoint || b.AllowPrivateIP != allowPrivateIP || baseAuth != authType {
			return false
		}
		if secret != "" || len(headers) > 0 {
			return false
		}
		if authType == protocol.MCPAuthAPIKey {
			baseHdr := strings.TrimSpace(b.AuthHeaderName)
			if baseHdr == "" {
				baseHdr = "X-API-Key"
			}
			if baseHdr != headerName {
				return false
			}
		}
		return true
	}

	testSavedPersonalMCP := func(srv protocol.MCPServerDTO) {
		if sh.App.OfflineMode.Peek() || testingPersonalMCPs.Peek()[srv.ID] {
			return
		}
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		pageErr.Set("")
		setTestingPersonalMCP(srv.ID, true)
		go func(serverID, serverName string) {
			resp, err := sh.App.TestUserMCPServer(sessCtx, serverID)
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || currentAccountID() != startUID {
					return
				}
				setTestingPersonalMCP(serverID, false)
				if err != nil {
					pageNotice.Set("")
					pageErr.Set(formatAdminAPIError(err))
					return
				}
				if !resp.OK {
					pageNotice.Set("")
					msg := strings.TrimSpace(resp.Message)
					if msg == "" {
						msg = "无法连接到该地址，请检查服务地址与凭据"
					}
					pageErr.Set(msg)
					return
				}
				pageErr.Set("")
				pageNotice.Set(fmt.Sprintf("「%s」测试通过，已发现 %d 项能力", serverName, resp.ToolCount))
			})
		}(srv.ID, srv.Name)
	}

	submitUserMCP := func() {
		if modalSaving.Peek() || modalTesting.Peek() {
			return
		}
		name, endpoint, allowPriv, authType, headerName, secret, headers, valErr := buildMCPFormPayload()
		if valErr != "" {
			modalErr.Set(valErr)
			return
		}
		isEdit := modalMode.Peek() == "edit" && editingID.Peek() != ""
		targetID := editingID.Peek()
		connModalGen++
		gen := connModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		modalErr.Set("")
		modalSaving.Set(true)
		go func() {
			saved, err := saveOrUpdateUserMCP(sessCtx, isEdit, targetID, name, endpoint, allowPriv, authType, headerName, secret, headers)
			var (
				testResp protocol.TestMCPServerResponse
				testErr  error
			)
			if err == nil && saved.ID != "" {
				// Run persistent server test so discovered tools are stored and stale last_error (e.g. legacy SSE migration notice) is cleared.
				testResp, testErr = sh.App.TestUserMCPServer(sessCtx, saved.ID)
			}
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || connModalGen != gen || currentAccountID() != startUID {
					return
				}
				modalSaving.Set(false)
				if err != nil {
					modalErr.Set(formatAdminAPIError(err))
					return
				}
				modalOpen.Set(false)
				if testErr != nil {
					pageNotice.Set("自定义连接已保存")
					pageErr.Set("连接测试未完成：" + formatAdminAPIError(testErr))
					return
				}
				if !testResp.OK {
					pageNotice.Set("自定义连接已保存")
					msg := strings.TrimSpace(testResp.Message)
					if msg == "" {
						msg = "连接测试未通过，请检查服务地址与凭据"
					}
					pageErr.Set(msg)
					return
				}
				pageErr.Set("")
				pageNotice.Set(fmt.Sprintf("自定义连接已保存，已发现 %d 项能力", testResp.ToolCount))
			})
		}()
	}

	testUserMCP := func() {
		if modalSaving.Peek() || modalTesting.Peek() {
			return
		}
		name, endpoint, allowPriv, authType, headerName, secret, headers, valErr := buildMCPFormPayload()
		if valErr != "" {
			modalErr.Set(valErr)
			return
		}
		isEdit := modalMode.Peek() == "edit" && editingID.Peek() != ""
		targetID := ""
		if isEdit {
			targetID = editingID.Peek()
		}
		useSavedTest := isEdit && isPersonalMCPEditUnchanged(endpoint, allowPriv, authType, headerName, secret, headers)
		req := protocol.TestMCPServerRequest{
			ServerID:       targetID,
			Name:           name,
			EndpointURL:    endpoint,
			Transport:      protocol.MCPTransportStreamableHTTP,
			AllowPrivateIP: allowPriv,
			AuthType:       authType,
			AuthHeaderName: headerName,
			AuthSecret:     secret,
			CustomHeaders:  headers,
		}
		connModalGen++
		gen := connModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		modalErr.Set("")
		modalTestOK.Set("")
		modalTesting.Set(true)
		go func() {
			var (
				testResp protocol.TestMCPServerResponse
				testErr  error
			)
			if useSavedTest {
				testResp, testErr = sh.App.TestUserMCPServer(sessCtx, targetID)
			} else {
				testResp, testErr = sh.App.TestUserMCPServerConfig(sessCtx, req)
			}
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || connModalGen != gen || currentAccountID() != startUID {
					return
				}
				modalTesting.Set(false)
				if testErr != nil {
					modalErr.Set(formatAdminAPIError(testErr))
					return
				}
				if !testResp.OK {
					msg := strings.TrimSpace(testResp.Message)
					if msg == "" {
						msg = "无法连接到该地址，请检查服务地址与凭据"
					}
					modalErr.Set(msg)
					return
				}
				modalErr.Set("")
				modalTestOK.Set(fmt.Sprintf("已发现 %d 项能力：%d 项只读 · %d 项写操作", testResp.ToolCount, testResp.ReadOnlyCount, testResp.WriteCount))
			})
		}()
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Text("连接").Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.Show(func() bool { return pageErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), pageErr)
		})
		ui.Show(func() bool { return pageNotice.Get() != "" }, func() {
			flatInlineNoticeSig(emeraldBadgeTextColor(), emeraldBadgeBgColor(), pageNotice)
		})

		ui.Dynamic(func() {
			ov := sh.App.ConnectionsOverview.Get()
			if ov == nil {
				insetGroup(func() {
					ui.Box().Style(s.Width(s.Fill), s.Padding(20, 16), s.Align(s.Center)).Children(func() {
						ui.Text("正在加载连接状态…").Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
					})
				})
				return
			}

			// If all 3 connection groups are unavailable, show a single-line gentle empty state.
			if len(ov.OAuthConnectors) == 0 && len(ov.SharedMCPServers) == 0 && !ov.PersonalPolicy.AllowPersonalMCP {
				insetGroup(func() {
					ui.Box().Style(s.Width(s.Fill), s.Padding(20, 16), s.Align(s.Center)).Children(func() {
						ui.Text("暂未开启任何外部连接服务，如需接入常用外部应用请联系管理员").Style(
							s.FontSize(12.5),
							s.TextColor(s.Palette.TextMuted),
							s.LineHeight(1.5),
						)
					})
				})
				return
			}

			ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
				// Group 1: 常用服务（动态 OAuth 连接器；0 启用应用时整组隐藏）
				if len(ov.OAuthConnectors) > 0 {
					ui.Column().Style(s.Width(s.Fill)).Children(func() {
						sectionHeader("常用服务", nil)
						insetGroup(func() {
							for i, item := range ov.OAuthConnectors {
								if i > 0 {
									insetGroupDivider()
								}
								conn := item
								desc := strings.TrimSpace(conn.Description)
								if desc == "" {
									desc = "连接外部服务供助手安全调用"
								}
								statusMeta := model.FormatUserOAuthStatusMeta(conn)
								needsReauth := conn.Status == protocol.OAuthStatusNeedsReauth || conn.Status == protocol.OAuthStatusError

								ui.Row().Style(
									s.Width(s.Fill),
									s.MinHeight(62),
									s.Padding(12, 16),
									s.Align(s.Center),
									s.Justify(s.SpaceBetween),
									s.Gap(12),
									s.Hover(s.Background(insetRowHoverColor())),
									ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
								).Children(func() {
									ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(12)).Children(func() {
										renderConnectorServiceIcon(conn.Icon, conn.Color, 32)
										ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
											ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
												ui.Text(conn.Name).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), s.NoShrink(true))
												if statusMeta != "" {
													ui.Text(statusMeta).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), tnumAttr())
												}
												if needsReauth {
													statusPill("需要重新连接", reauthBadgeTextColor(), reauthBadgeBgColor())
												}
											})
											ui.Text(desc).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.4))
										})
									})
									ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
										ui.Dynamic(func() {
											if pendingOAuthAppID.Get() == conn.AppID {
												ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
													ui.Text("授权中…").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
													ghostActionBtn(sh, "取消", func() {
														cancelPendingOAuth()
														pendingOAuthAppID.Set("")
													})
												})
												return
											}
											switch conn.Status {
											case protocol.OAuthStatusConnected:
												// Lightweight borderless ghost refresh button immediately left of 断开 (connected state only).
												isSyncing := syncingOAuthApps.Get()[conn.AppID]
												refreshLabel := "刷新"
												if isSyncing {
													refreshLabel = "刷新中…"
												}
												refreshBtn := ui.ButtonBase().
													Label("刷新 " + conn.Name).
													Tooltip("同步远端最新能力").
													Style(
														s.Padding(5, 8),
														s.Radius(sh.PillRadius()),
														s.Background(s.Transparent),
														s.Hover(s.Background(insetRowHoverColor())),
														s.Pressed(s.Scale(0.96)),
														s.Disabled(s.Opacity(0.4)),
														s.NoShrink(true),
														ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
													).
													Disabled(func() bool {
														return sh.App.OfflineMode.Get() || syncingOAuthApps.Get()[conn.AppID]
													}).
													OnClick(func() {
														syncOAuth(conn)
													}).
													Children(func() {
														ui.Text(refreshLabel).Style(
															s.FontSize(12),
															s.FontWeight(s.Medium),
															s.TextColor(s.Palette.TextMuted),
														)
													})
												_ = refreshBtn

												ghostActionBtn(sh, "断开", func() {
													cp := conn
													disconnectTarget.Set(&cp)
													disconnectOpen.Set(true)
												})
											case protocol.OAuthStatusNeedsReauth, protocol.OAuthStatusError:
												primaryActionBtn(sh, "重新连接", sh.App.OfflineMode, func() {
													startOAuth(conn)
												})
											default:
												primaryActionBtn(sh, "连接", sh.App.OfflineMode, func() {
													startOAuth(conn)
												})
											}
										})
									})
								})
							}
						})
					})
				}

				// Group 2: 平台共享能力（例外显露：管理员未启用全站共享 MCP 时整组隐藏）
				if len(ov.SharedMCPServers) > 0 {
					ui.Column().Style(s.Width(s.Fill)).Children(func() {
						sectionHeader("平台共享能力", nil)
						insetGroup(func() {
							for i, item := range ov.SharedMCPServers {
								if i > 0 {
									insetGroupDivider()
								}
								srv := item
								enabledInit := true
								if srv.UserEnabled != nil {
									enabledInit = *srv.UserEnabled
								}
								rowToggle := ui.NewSignal(enabledInit)
								swInit := false
								swReverting := false
								swInFlight := false
								ui.Watch(rowToggle.Get, func(on, prev bool) {
									if !swInit {
										swInit = true
										return
									}
									if swReverting {
										swReverting = false
										return
									}
									if on == prev {
										return
									}
									if swInFlight {
										swReverting = true
										rowToggle.Set(prev)
										return
									}
									swInFlight = true
									startUID := currentAccountID()
									sessCtx := sh.App.SessionContext()
									go func(serverID string, next bool) {
										_, err := sh.App.SetSharedMCPPreference(sessCtx, serverID, next)
										sh.App.RunOnUI(func() {
											if !tabAlive.Load() || currentAccountID() != startUID {
												return
											}
											swInFlight = false
											if err != nil {
												swReverting = true
												rowToggle.Set(!next)
												pageErr.Set(formatAdminAPIError(err))
											}
										})
									}(srv.ID, on)
								})

								desc := strings.TrimSpace(srv.Description)
								if desc == "" {
									desc = "平台共享服务"
								}
								dotCol := s.Palette.Success
								if strings.TrimSpace(srv.LastError) != "" {
									dotCol = s.Palette.Warning
								}
								ui.Row().Style(
									s.Width(s.Fill),
									s.MinHeight(58),
									s.Padding(12, 16),
									s.Align(s.Center),
									s.Justify(s.SpaceBetween),
									s.Gap(12),
								).Children(func() {
									ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(12)).Children(func() {
										renderConnectorServiceIcon("", "", 32)
										ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
											ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
												statusDot(dotCol)
												ui.Text(srv.Name).Style(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
												if srv.ForceReadOnly {
													statusPill("仅只读", mutedBadgeTextColor(), mutedBadgeBgColor())
												}
												if srv.AllowPrivateIP {
													statusPill("内网", mutedBadgeTextColor(), mutedBadgeBgColor())
												}
											})
											ui.Text(desc).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.4))
										})
									})
									fairySwitch(rowToggle, "").Label("启用 " + srv.Name)
								})
							}
						})
					})
				}

				// Group 3: 自定义连接（远端 MCP）（受管理员个人连接策略控制）
				if ov.PersonalPolicy.AllowPersonalMCP {
					maxCount := ov.PersonalPolicy.MaxPerUser
					if maxCount <= 0 {
						maxCount = 10
					}
					curCount := len(ov.PersonalMCPServers)
					atLimit := curCount >= maxCount
					headerTitle := "自定义连接（远端 MCP）"
					if curCount > 0 {
						headerTitle = fmt.Sprintf("自定义连接（远端 MCP） %d / %d", curCount, maxCount)
					}
					ui.Column().Style(s.Width(s.Fill)).Children(func() {
						trailing := func() {
							btn := primaryActionBtn(sh, "+ 添加连接", func() bool {
								return sh.App.OfflineMode.Get() || atLimit
							}, openCreateModal)
							if atLimit {
								btn.Tooltip(fmt.Sprintf("已达个人连接上限（%d 个）", maxCount))
							}
						}
						sectionHeader(headerTitle, trailing)
						insetGroup(func() {
							if len(ov.PersonalMCPServers) == 0 {
								ui.Box().Style(s.Width(s.Fill), s.Padding(20, 16), s.Align(s.Center)).Children(func() {
									ui.Text("可添加支持远端 MCP 协议的外部服务").Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
								})
								return
							}
							for i, item := range ov.PersonalMCPServers {
								if i > 0 {
									insetGroupDivider()
								}
								srv := item
								rowToggle := ui.NewSignal(srv.IsEnabled)
								swInit := false
								swReverting := false
								swInFlight := false
								ui.Watch(rowToggle.Get, func(on, prev bool) {
									if !swInit {
										swInit = true
										return
									}
									if swReverting {
										swReverting = false
										return
									}
									if on == prev {
										return
									}
									if swInFlight {
										swReverting = true
										rowToggle.Set(prev)
										return
									}
									swInFlight = true
									startUID := currentAccountID()
									sessCtx := sh.App.SessionContext()
									go func(serverID string, next bool) {
										_, err := sh.App.UpdateUserMCPServer(sessCtx, serverID, protocol.UpdateMCPServerRequest{
											IsEnabled: &next,
										})
										sh.App.RunOnUI(func() {
											if !tabAlive.Load() || currentAccountID() != startUID {
												return
											}
											swInFlight = false
											if err != nil {
												swReverting = true
												rowToggle.Set(!next)
												pageErr.Set(formatAdminAPIError(err))
											}
										})
									}(srv.ID, on)
								})

								legacySSEDisabled := !srv.IsEnabled && model.IsLegacySSEMigrationNotice(srv.LastError)
								dotCol := s.Palette.Success
								statusText := fmt.Sprintf("%d 项能力", srv.ToolCount)
								statusTextCol := s.Palette.TextMuted
								if legacySSEDisabled {
									dotCol = s.Palette.Warning
									statusText = model.LegacySSEMigrationDefaultNotice
									statusTextCol = reauthBadgeTextColor()
								} else if !srv.IsEnabled {
									dotCol = textTertiaryColor()
									statusText = "已停用"
								} else if strings.TrimSpace(srv.LastError) != "" {
									dotCol = s.Palette.Warning
									statusText = "连接异常"
								} else if srv.ToolCount == 0 {
									statusText = "已添加 · 待测试"
								}

								ui.Row().Style(
									s.Width(s.Fill),
									s.MinHeight(58),
									s.Padding(12, 16),
									s.Align(s.Center),
									s.Justify(s.SpaceBetween),
									s.Gap(12),
								).Children(func() {
									ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(12)).Children(func() {
										renderConnectorServiceIcon("", "", 32)
										ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
											ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
												statusDot(dotCol)
												ui.Text(srv.Name).Style(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
												if srv.AllowPrivateIP {
													statusPill("内网", mutedBadgeTextColor(), mutedBadgeBgColor())
												}
											})
											ui.Text(statusText).Style(s.FontSize(12), s.TextColor(statusTextCol), s.LineHeight(1.4), tnumAttr())
										})
									})
									ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
										fairySwitch(rowToggle, "").Label("启用 " + srv.Name)
										ui.ButtonBase().
											Label("测试 " + srv.Name).
											Style(
												s.Padding(5, 8),
												s.Radius(sh.PillRadius()),
												s.Background(s.Transparent),
												s.Hover(s.Background(insetRowHoverColor())),
												s.Pressed(s.Scale(0.96)),
												s.Disabled(s.Opacity(0.4)),
												s.NoShrink(true),
												ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
											).
											Disabled(func() bool {
												return sh.App.OfflineMode.Get() || testingPersonalMCPs.Get()[srv.ID]
											}).
											OnClick(func() {
												testSavedPersonalMCP(srv)
											}).
											Children(func() {
												ui.Text(func() string {
													if testingPersonalMCPs.Get()[srv.ID] {
														return "测试中…"
													}
													return "测试"
												}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
											})
										ghostActionBtn(sh, "编辑", func() { openEditModal(srv) })
										textLinkBtn("删除", s.Palette.Danger, func() {
											cp := srv
											deleteMCPTarget.Set(&cp)
											deleteMCPOpen.Set(true)
										})
									})
								})
							}
						})
					})
				}
			})
		})
	})

	// Disconnect OAuth confirmation dialog
	platformAlertDialog(
		sh,
		disconnectOpen,
		func() string {
			if t := disconnectTarget.Get(); t != nil {
				return "断开与“" + t.Name + "”的连接？"
			}
			return "断开外部连接？"
		},
		"断开后，您的所有助手将不再访问该服务，已保存的授权凭证将立即撤销。",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "断开连接",
			Destructive: true,
			OnClick: func() {
				t := disconnectTarget.Peek()
				if t == nil {
					return
				}
				startUID := currentAccountID()
				sessCtx := sh.App.SessionContext()
				go func(appID, label string) {
					err := sh.App.DisconnectOAuthConnection(sessCtx, appID)
					sh.App.RunOnUI(func() {
						if !tabAlive.Load() || currentAccountID() != startUID {
							return
						}
						if err != nil {
							pageErr.Set(formatAdminAPIError(err))
							return
						}
						pageErr.Set("")
						pageNotice.Set("已断开与 " + label + " 的连接")
					})
				}(t.AppID, t.Name)
			},
		},
	)

	// Delete personal MCP confirmation dialog
	platformAlertDialog(
		sh,
		deleteMCPOpen,
		func() string {
			if t := deleteMCPTarget.Get(); t != nil {
				return "删除自定义连接“" + t.Name + "”？"
			}
			return "删除自定义连接？"
		},
		"删除后将清除该连接配置及认证凭据，且助手无法再使用其能力。",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "删除",
			Destructive: true,
			OnClick: func() {
				t := deleteMCPTarget.Peek()
				if t == nil {
					return
				}
				startUID := currentAccountID()
				sessCtx := sh.App.SessionContext()
				go func(id, name string) {
					err := sh.App.DeleteUserMCPServer(sessCtx, id)
					sh.App.RunOnUI(func() {
						if !tabAlive.Load() || currentAccountID() != startUID {
							return
						}
						if err != nil {
							pageErr.Set(formatAdminAPIError(err))
							return
						}
						pageErr.Set("")
						pageNotice.Set("已删除自定义连接「" + name + "」")
					})
				}(t.ID, t.Name)
			},
		},
	)

	// Add / Edit Custom Remote MCP Modal (440px, Streamable HTTP only + allow_private_ip, connModalGen guarded)
	ui.Dialog(modalOpen, func(panel ui.Element) {
		panel.Label("自定义连接").Style(modalPanelStyle(440, 580))
		ui.Text(func() string {
			if modalMode.Get() == "edit" {
				return "编辑自定义连接"
			}
			return "添加自定义连接"
		}).Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(410)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12), s.Padding(2, 0)).Children(func() {
				ui.Field("连接名称", func() {
					ui.TextInput(nameSig).Placeholder("例如：公司知识库").Label("连接名称").Style(s.Width(s.Fill))
				})

				renderEndpointWithPrivateIPField(
					endpointSig,
					allowPrivSig,
					"服务地址",
					"允许自定义连接访问本地或内网地址",
				)

				ui.Field("认证方式", func() {
					ui.SelectNamed(authTypeSig, []string{
						string(protocol.MCPAuthNone),
						string(protocol.MCPAuthBearer),
						string(protocol.MCPAuthAPIKey),
						string(protocol.MCPAuthCustomHeaders),
					}, func(v string) string {
						return mcpAuthTypeLabel(protocol.MCPAuthType(v))
					}).Label("认证方式").Style(s.Width(s.Fill))
				})

				ui.Dynamic(func() {
					at := protocol.MCPAuthType(authTypeSig.Get())
					hasSec := editHasSecret.Get()
					secPlaceholder := "输入访问令牌或密钥"
					if hasSec {
						secPlaceholder = "已加密保存（留空保持不变）"
					}
					switch at {
					case protocol.MCPAuthBearer:
						ui.Field("Bearer Token", func() {
							ui.TextInput(authSecretSig).Password(true).Placeholder(secPlaceholder).Label("Bearer Token").Style(s.Width(s.Fill))
						})
					case protocol.MCPAuthAPIKey:
						ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
							ui.Field("Header 名称", func() {
								ui.TextInput(authHeaderSig).Placeholder("X-API-Key").Label("Header 名称").Style(s.Width(s.Fill))
							})
							ui.Field("API Key", func() {
								ui.TextInput(authSecretSig).Password(true).Placeholder(secPlaceholder).Label("API Key").Style(s.Width(s.Fill))
							})
						})
					case protocol.MCPAuthCustomHeaders:
						ui.Field("自定义请求头（每行 Header: Value）", func() {
							ph := "X-Workspace-ID: team-1"
							if hasSec {
								ph = "已加密保存（留空保持不变）"
							}
							ui.TextArea(customHeadersSig).Placeholder(ph).Label("自定义请求头").Style(s.Width(s.Fill), s.Height(76))
						})
					}
				})

				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
					ghostActionBtn(sh, "测试连接", testUserMCP)
					ui.Show(func() bool { return modalTesting.Get() }, func() {
						ui.Text("正在测试连接…").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
					})
				})

				ui.Show(func() bool { return modalTestOK.Get() != "" }, func() {
					flatInlineNoticeSig(emeraldBadgeTextColor(), emeraldBadgeBgColor(), modalTestOK)
				})
				ui.Show(func() bool { return modalErr.Get() != "" }, func() {
					flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), modalErr)
				})
			})
		})

		dialogFooter(sh, func() {
			ghostActionBtn(sh, "取消", func() { modalOpen.Set(false) })
		}, func() {
			primaryActionBtn(sh, "保存", func() bool {
				return modalSaving.Get() || modalTesting.Get()
			}, submitUserMCP)
		})
	})
}
