package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

func adminOAuthDisplayName(provider protocol.OAuthProvider, fallback string) string {
	switch provider {
	case protocol.OAuthProviderGoogle:
		return "Google（日历 + Gmail）"
	case protocol.OAuthProviderNotion:
		return "Notion"
	case protocol.OAuthProviderGitHub:
		return "GitHub"
	default:
		if strings.TrimSpace(fallback) != "" {
			return fallback
		}
		return string(provider)
	}
}

func defaultAdminOAuthAppPlaceholders(baseURL string) []protocol.AdminOAuthAppDTO {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	return []protocol.AdminOAuthAppDTO{
		{Provider: protocol.OAuthProviderGoogle, DisplayName: "Google（日历 + Gmail）", CallbackURL: base + "/v1/oauth/callback/google"},
		{Provider: protocol.OAuthProviderNotion, DisplayName: "Notion", CallbackURL: base + "/v1/oauth/callback/notion"},
		{Provider: protocol.OAuthProviderGitHub, DisplayName: "GitHub", CallbackURL: base + "/v1/oauth/callback/github"},
	}
}

// renderAdminConnectionsTab implements V2.2 "管理后台 → 连接" (840px centered, 3 Inset Groups).
func renderAdminConnectionsTab(sh *ShellUI) {
	pageErr := ui.NewSignal("")
	pageNotice := ui.NewSignal("")

	// --- Group 1: OAuth App Config Modal (440px, oauthModalGen guarded) ---
	oauthModalOpen := ui.NewSignal(false)
	oauthProviderSig := ui.NewSignal(string(protocol.OAuthProviderGoogle))
	oauthTitleSig := ui.NewSignal("Google（日历 + Gmail）")
	oauthCallbackSig := ui.NewSignal("")
	oauthClientIDSig := ui.NewSignal("")
	oauthSecretSig := ui.NewSignal("")
	oauthHasSecretSig := ui.NewSignal(false)
	oauthEnabledSig := ui.NewSignal(true)
	oauthSavingSig := ui.NewSignal(false)
	oauthErrSig := ui.NewSignal("")
	oauthCopiedSig := ui.NewSignal(false)

	// --- Group 2: Shared Remote MCP Modal (460px, mcpModalGen guarded) ---
	mcpModalOpen := ui.NewSignal(false)
	mcpModalMode := ui.NewSignal("create") // "create" | "edit"
	mcpEditID := ui.NewSignal("")
	mcpEditHasSecret := ui.NewSignal(false)
	mcpNameSig := ui.NewSignal("")
	mcpDescSig := ui.NewSignal("")
	mcpTransportIdx := ui.NewSignal(0) // 0=Streamable HTTP, 1=SSE
	mcpEndpointSig := ui.NewSignal("")
	mcpAuthTypeSig := ui.NewSignal(string(protocol.MCPAuthNone))
	mcpAuthHeaderSig := ui.NewSignal("X-API-Key")
	mcpAuthSecretSig := ui.NewSignal("")
	mcpCustomHeadersSig := ui.NewSignal("")
	mcpForceReadOnlySig := ui.NewSignal(false)
	mcpSavingSig := ui.NewSignal(false)
	mcpTestingSig := ui.NewSignal(false)
	mcpErrSig := ui.NewSignal("")
	mcpTestOKSig := ui.NewSignal("")

	deleteSharedOpen := ui.NewSignal(false)
	deleteSharedTarget := ui.NewSignalFunc[*protocol.MCPServerDTO](nil, nil)

	// --- Group 3: Personal MCP Policy ---
	initAllow := true
	initMax := "10"
	if p := sh.App.AdminPersonalMCPPolicy.Peek(); p != nil {
		initAllow = p.AllowPersonalMCP
		if p.MaxPerUser > 0 {
			initMax = strconv.Itoa(p.MaxPerUser)
		}
	}
	policyAllowSig := ui.NewSignal(initAllow)
	policyMaxSig := ui.NewSignal(initMax)
	policySavingSig := ui.NewSignal(false)
	policySavedSig := ui.NewSignal("")
	policyErrSig := ui.NewSignal("")

	var oauthModalGen uint64
	var mcpModalGen uint64
	var policyGen uint64
	var copyGen uint64
	var copyTimer *time.Timer
	tabAlive := true

	currentAccountID := func() string {
		if u := sh.App.CurrentUser.Peek(); u != nil {
			return u.ID
		}
		return ""
	}

	stopCopyTimer := func() {
		if copyTimer != nil {
			copyTimer.Stop()
			copyTimer = nil
		}
	}

	ui.OnCleanup(func() {
		tabAlive = false
		oauthModalGen++
		mcpModalGen++
		policyGen++
		copyGen++
		stopCopyTimer()
	})

	// Reset all modals, timers, and busy flags on account switch or logout so nothing sticks across accounts.
	userWatchInit := false
	ui.Watch(sh.App.CurrentUser.Get, func(_, _ *protocol.UserDTO) {
		if !userWatchInit {
			userWatchInit = true
			return
		}
		oauthModalGen++
		mcpModalGen++
		policyGen++
		copyGen++
		stopCopyTimer()
		oauthModalOpen.Set(false)
		mcpModalOpen.Set(false)
		deleteSharedOpen.Set(false)
		oauthSavingSig.Set(false)
		oauthErrSig.Set("")
		oauthSecretSig.Set("")
		oauthCopiedSig.Set(false)
		mcpSavingSig.Set(false)
		mcpTestingSig.Set(false)
		mcpErrSig.Set("")
		mcpTestOKSig.Set("")
		mcpAuthSecretSig.Set("")
		mcpCustomHeadersSig.Set("")
		policySavingSig.Set(false)
		policyErrSig.Set("")
		policySavedSig.Set("")
		pageErr.Set("")
		pageNotice.Set("")
	})

	ui.Watch(sh.App.AdminPersonalMCPPolicy.Get, func(p, _ *protocol.PersonalMCPPolicyDTO) {
		if p == nil {
			return
		}
		policyAllowSig.Set(p.AllowPersonalMCP)
		if p.MaxPerUser > 0 {
			policyMaxSig.Set(strconv.Itoa(p.MaxPerUser))
		}
	})

	oauthWatchInit := false
	ui.Watch(oauthModalOpen.Get, func(open, prev bool) {
		if !oauthWatchInit {
			oauthWatchInit = true
			return
		}
		if !open && prev {
			oauthModalGen++
			copyGen++
			stopCopyTimer()
			oauthSavingSig.Set(false)
			oauthErrSig.Set("")
			oauthSecretSig.Set("")
			oauthCopiedSig.Set(false)
		}
	})

	mcpWatchInit := false
	ui.Watch(mcpModalOpen.Get, func(open, prev bool) {
		if !mcpWatchInit {
			mcpWatchInit = true
			return
		}
		if !open && prev {
			mcpModalGen++
			mcpSavingSig.Set(false)
			mcpTestingSig.Set(false)
			mcpErrSig.Set("")
			mcpTestOKSig.Set("")
			mcpAuthSecretSig.Set("")
			mcpCustomHeadersSig.Set("")
		}
	})

	openOAuthConfigModal := func(app protocol.AdminOAuthAppDTO) {
		oauthModalGen++
		copyGen++
		stopCopyTimer()
		oauthProviderSig.Set(string(app.Provider))
		oauthTitleSig.Set(adminOAuthDisplayName(app.Provider, app.DisplayName))
		oauthCallbackSig.Set(app.CallbackURL)
		oauthClientIDSig.Set(app.ClientID)
		oauthSecretSig.Set("")
		oauthHasSecretSig.Set(app.HasClientSecret)
		oauthEnabledSig.Set(app.IsEnabled || strings.TrimSpace(app.ClientID) == "")
		oauthSavingSig.Set(false)
		oauthErrSig.Set("")
		oauthCopiedSig.Set(false)
		oauthModalOpen.Set(true)
	}

	submitOAuthApp := func() {
		if oauthSavingSig.Peek() {
			return
		}
		provider := protocol.OAuthProvider(oauthProviderSig.Peek())
		clientID := strings.TrimSpace(oauthClientIDSig.Peek())
		secret := strings.TrimSpace(oauthSecretSig.Peek())
		enabled := oauthEnabledSig.Peek()
		if clientID == "" {
			oauthErrSig.Set("请输入 Client ID")
			return
		}
		if !oauthHasSecretSig.Peek() && secret == "" {
			oauthErrSig.Set("首次配置请输入 Client Secret")
			return
		}
		oauthModalGen++
		gen := oauthModalGen
		startUID := currentAccountID()
		oauthErrSig.Set("")
		oauthSavingSig.Set(true)
		go func() {
			_, err := sh.App.AdminUpsertOAuthApp(context.Background(), provider, protocol.UpsertOAuthAppRequest{
				ClientID:     clientID,
				ClientSecret: secret,
				IsEnabled:    enabled,
			})
			sh.App.RunOnUI(func() {
				if !tabAlive || oauthModalGen != gen || currentAccountID() != startUID {
					return
				}
				oauthSavingSig.Set(false)
				if err != nil {
					oauthErrSig.Set(formatAdminAPIError(err))
					return
				}
				oauthModalOpen.Set(false)
				pageErr.Set("")
				pageNotice.Set(adminOAuthDisplayName(provider, "") + " 配置已保存")
			})
		}()
	}

	openCreateSharedMCP := func() {
		mcpModalGen++
		mcpModalMode.Set("create")
		mcpEditID.Set("")
		mcpEditHasSecret.Set(false)
		mcpNameSig.Set("")
		mcpDescSig.Set("")
		mcpTransportIdx.Set(0)
		mcpEndpointSig.Set("")
		mcpAuthTypeSig.Set(string(protocol.MCPAuthNone))
		mcpAuthHeaderSig.Set("X-API-Key")
		mcpAuthSecretSig.Set("")
		mcpCustomHeadersSig.Set("")
		mcpForceReadOnlySig.Set(false)
		mcpSavingSig.Set(false)
		mcpTestingSig.Set(false)
		mcpErrSig.Set("")
		mcpTestOKSig.Set("")
		mcpModalOpen.Set(true)
	}

	openEditSharedMCP := func(srv protocol.MCPServerDTO) {
		mcpModalGen++
		mcpModalMode.Set("edit")
		mcpEditID.Set(srv.ID)
		mcpEditHasSecret.Set(srv.HasAuthSecret)
		mcpNameSig.Set(srv.Name)
		mcpDescSig.Set(srv.Description)
		if srv.Transport == protocol.MCPTransportSSE {
			mcpTransportIdx.Set(1)
		} else {
			mcpTransportIdx.Set(0)
		}
		mcpEndpointSig.Set(srv.EndpointURL)
		if srv.AuthType.IsValid() {
			mcpAuthTypeSig.Set(string(srv.AuthType))
		} else {
			mcpAuthTypeSig.Set(string(protocol.MCPAuthNone))
		}
		if strings.TrimSpace(srv.AuthHeaderName) != "" {
			mcpAuthHeaderSig.Set(srv.AuthHeaderName)
		} else {
			mcpAuthHeaderSig.Set("X-API-Key")
		}
		mcpAuthSecretSig.Set("")
		mcpCustomHeadersSig.Set("")
		mcpForceReadOnlySig.Set(srv.ForceReadOnly)
		mcpSavingSig.Set(false)
		mcpTestingSig.Set(false)
		mcpErrSig.Set("")
		mcpTestOKSig.Set("")
		mcpModalOpen.Set(true)
	}

	buildAdminMCPForm := func() (
		name, desc, endpoint string,
		transport protocol.MCPTransport,
		authType protocol.MCPAuthType,
		headerName, secret string,
		headers map[string]string,
		forceReadOnly bool,
		valErr string,
	) {
		name = strings.TrimSpace(mcpNameSig.Peek())
		desc = strings.TrimSpace(mcpDescSig.Peek())
		endpoint = strings.TrimSpace(mcpEndpointSig.Peek())
		if name == "" {
			return "", "", "", "", "", "", "", nil, false, "请输入显示名称"
		}
		if endpoint == "" {
			return "", "", "", "", "", "", "", nil, false, "请输入服务地址（HTTPS）"
		}
		transport = protocol.MCPTransportStreamableHTTP
		if mcpTransportIdx.Peek() == 1 {
			transport = protocol.MCPTransportSSE
		}
		authType = protocol.MCPAuthType(strings.TrimSpace(mcpAuthTypeSig.Peek()))
		if !authType.IsValid() {
			authType = protocol.MCPAuthNone
		}
		headerName = strings.TrimSpace(mcpAuthHeaderSig.Peek())
		secret = strings.TrimSpace(mcpAuthSecretSig.Peek())
		if authType == protocol.MCPAuthCustomHeaders {
			parsed, pErr := parseCustomHeadersInput(mcpCustomHeadersSig.Peek())
			if pErr != nil {
				return "", "", "", "", "", "", "", nil, false, pErr.Error()
			}
			headers = parsed
		}
		forceReadOnly = mcpForceReadOnlySig.Peek()
		return name, desc, endpoint, transport, authType, headerName, secret, headers, forceReadOnly, ""
	}

	saveOrUpdateAdminMCP := func(ctx context.Context, isEdit bool, targetID, name, desc, endpoint string, transport protocol.MCPTransport, authType protocol.MCPAuthType, headerName, secret string, headers map[string]string, forceReadOnly bool) (protocol.MCPServerDTO, error) {
		if !isEdit || targetID == "" {
			return sh.App.AdminCreateMCPServer(ctx, protocol.CreateMCPServerRequest{
				Name:           name,
				Description:    desc,
				EndpointURL:    endpoint,
				Transport:      transport,
				AuthType:       authType,
				AuthHeaderName: headerName,
				AuthSecret:     secret,
				CustomHeaders:  headers,
				ForceReadOnly:  forceReadOnly,
			})
		}
		req := protocol.UpdateMCPServerRequest{
			Name:          &name,
			Description:   &desc,
			EndpointURL:   &endpoint,
			Transport:     &transport,
			AuthType:      &authType,
			ForceReadOnly: &forceReadOnly,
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
		return sh.App.AdminUpdateMCPServer(ctx, targetID, req)
	}

	submitSharedMCP := func() {
		if mcpSavingSig.Peek() || mcpTestingSig.Peek() {
			return
		}
		name, desc, endpoint, transport, authType, headerName, secret, headers, forceRO, valErr := buildAdminMCPForm()
		if valErr != "" {
			mcpErrSig.Set(valErr)
			return
		}
		isEdit := mcpModalMode.Peek() == "edit" && mcpEditID.Peek() != ""
		targetID := mcpEditID.Peek()
		mcpModalGen++
		gen := mcpModalGen
		startUID := currentAccountID()
		mcpErrSig.Set("")
		mcpSavingSig.Set(true)
		go func() {
			_, err := saveOrUpdateAdminMCP(context.Background(), isEdit, targetID, name, desc, endpoint, transport, authType, headerName, secret, headers, forceRO)
			sh.App.RunOnUI(func() {
				if !tabAlive || mcpModalGen != gen || currentAccountID() != startUID {
					return
				}
				mcpSavingSig.Set(false)
				if err != nil {
					mcpErrSig.Set(formatAdminAPIError(err))
					return
				}
				mcpModalOpen.Set(false)
				pageErr.Set("")
				pageNotice.Set("全站共享远端 MCP 服务已保存")
			})
		}()
	}

	testSharedMCP := func() {
		if mcpSavingSig.Peek() || mcpTestingSig.Peek() {
			return
		}
		name, desc, endpoint, transport, authType, headerName, secret, headers, forceRO, valErr := buildAdminMCPForm()
		if valErr != "" {
			mcpErrSig.Set(valErr)
			return
		}
		isEdit := mcpModalMode.Peek() == "edit" && mcpEditID.Peek() != ""
		targetID := mcpEditID.Peek()
		mcpModalGen++
		gen := mcpModalGen
		startUID := currentAccountID()
		mcpErrSig.Set("")
		mcpTestOKSig.Set("")
		mcpTestingSig.Set(true)
		go func() {
			saved, saveErr := saveOrUpdateAdminMCP(context.Background(), isEdit, targetID, name, desc, endpoint, transport, authType, headerName, secret, headers, forceRO)
			if saveErr != nil {
				sh.App.RunOnUI(func() {
					if !tabAlive || mcpModalGen != gen || currentAccountID() != startUID {
						return
					}
					mcpTestingSig.Set(false)
					mcpErrSig.Set(formatAdminAPIError(saveErr))
				})
				return
			}
			resp, testErr := sh.App.AdminTestMCPServer(context.Background(), saved.ID)
			sh.App.RunOnUI(func() {
				if !tabAlive || mcpModalGen != gen || currentAccountID() != startUID {
					return
				}
				mcpTestingSig.Set(false)
				mcpModalMode.Set("edit")
				mcpEditID.Set(saved.ID)
				mcpEditHasSecret.Set(saved.HasAuthSecret)
				mcpAuthSecretSig.Set("")
				mcpCustomHeadersSig.Set("")
				if testErr != nil {
					mcpErrSig.Set(formatAdminAPIError(testErr))
					return
				}
				if !resp.OK {
					msg := strings.TrimSpace(resp.Message)
					if msg == "" {
						msg = "连接测试失败，请检查地址与认证配置"
					}
					mcpErrSig.Set(msg)
					return
				}
				mcpErrSig.Set("")
				mcpTestOKSig.Set(fmt.Sprintf("已发现 %d 项工具并刷新列表", resp.ToolCount))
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

		// Group 1: 精选连接器应用（OAuth App）
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader("精选连接器应用（OAuth App）", nil)
			insetGroup(func() {
				ui.Dynamic(func() {
					apps := sh.App.AdminOAuthApps.Get()
					if len(apps) == 0 {
						baseURL := ""
						if sh.App.Client != nil {
							baseURL = sh.App.Client.BaseURL()
						}
						apps = defaultAdminOAuthAppPlaceholders(baseURL)
					}
					for i, item := range apps {
						if i > 0 {
							insetGroupDivider()
						}
						app := item
						configured := strings.TrimSpace(app.ClientID) != "" && app.HasClientSecret
						rowSwitch := ui.NewSignal(app.IsEnabled)
						swInit := false
						swReverting := false
						ui.Watch(rowSwitch.Get, func(on, prev bool) {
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
							if !configured {
								swReverting = true
								rowSwitch.Set(false)
								openOAuthConfigModal(app)
								return
							}
							startUID := currentAccountID()
							go func(a protocol.AdminOAuthAppDTO, next bool) {
								_, err := sh.App.AdminUpsertOAuthApp(context.Background(), a.Provider, protocol.UpsertOAuthAppRequest{
									ClientID:  a.ClientID,
									IsEnabled: next,
								})
								if err != nil {
									sh.App.RunOnUI(func() {
										if !tabAlive || currentAccountID() != startUID {
											return
										}
										swReverting = true
										rowSwitch.Set(!next)
										pageErr.Set(formatAdminAPIError(err))
									})
								}
							}(app, on)
						})

						ui.Row().Style(
							s.Width(s.Fill),
							s.MinHeight(60),
							s.Padding(12, 16),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(12),
						).Children(func() {
							ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(12)).Children(func() {
								renderConnectorServiceIcon(string(app.Provider), 32)
								ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
									ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
										ui.Text(adminOAuthDisplayName(app.Provider, app.DisplayName)).Style(
											s.FontSize(14),
											s.FontWeight(s.Semibold),
											s.TextColor(s.Palette.Text),
										)
										if app.IsEnabled && configured {
											statusPill("已启用", emeraldBadgeTextColor(), emeraldBadgeBgColor())
										} else if configured {
											statusPill("未启用", mutedBadgeTextColor(), mutedBadgeBgColor())
										} else {
											statusPill("未配置", reauthBadgeTextColor(), reauthBadgeBgColor())
										}
									})
									if configured {
										ui.Text("Client ID: "+truncateText(app.ClientID, 36)).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
									} else {
										ui.Text("尚未配置 OAuth 应用凭据").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
									}
								})
							})
							ui.Row().Style(s.Align(s.Center), s.Gap(10), s.NoShrink(true)).Children(func() {
								ghostActionBtn(sh, "配置…", func() { openOAuthConfigModal(app) })
								ui.Switch(rowSwitch, "").Label("启用 " + adminOAuthDisplayName(app.Provider, app.DisplayName))
							})
						})
					}
				})
			})
		})

		// Group 2: 全站共享远端 MCP
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader("全站共享远端 MCP", func() {
				primaryActionBtn(sh, "+ 添加共享服务", nil, openCreateSharedMCP)
			})
			insetGroup(func() {
				ui.Dynamic(func() {
					servers := sh.App.AdminMCPServers.Get()
					if len(servers) == 0 {
						ui.Box().Style(s.Width(s.Fill), s.Padding(20, 16), s.Align(s.Center)).Children(func() {
							ui.Text("暂无全站共享远端 MCP 服务").Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
						})
						return
					}
					for i, item := range servers {
						if i > 0 {
							insetGroupDivider()
						}
						srv := item
						rowSwitch := ui.NewSignal(srv.IsEnabled)
						swInit := false
						swReverting := false
						ui.Watch(rowSwitch.Get, func(on, prev bool) {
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
							startUID := currentAccountID()
							go func(id string, next bool) {
								_, err := sh.App.AdminUpdateMCPServer(context.Background(), id, protocol.UpdateMCPServerRequest{
									IsEnabled: &next,
								})
								if err != nil {
									sh.App.RunOnUI(func() {
										if !tabAlive || currentAccountID() != startUID {
											return
										}
										swReverting = true
										rowSwitch.Set(!next)
										pageErr.Set(formatAdminAPIError(err))
									})
								}
							}(srv.ID, on)
						})

						dotCol := s.Palette.Success
						if !srv.IsEnabled {
							dotCol = textTertiaryColor()
						} else if strings.TrimSpace(srv.LastError) != "" {
							dotCol = s.Palette.Warning
						}
						syncLabel := "尚未同步"
						if srv.LastSyncedAt != nil && !srv.LastSyncedAt.IsZero() {
							syncLabel = "上次同步 " + formatRelativeTime(*srv.LastSyncedAt)
						}
						metaLine := fmt.Sprintf("%s · %d 项工具 · %s", mcpTransportLabel(srv.Transport), srv.ToolCount, syncLabel)

						ui.Row().Style(
							s.Width(s.Fill),
							s.MinHeight(62),
							s.Padding(12, 16),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(12),
						).Children(func() {
							ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(12)).Children(func() {
								renderConnectorServiceIcon("mcp:"+srv.ID, 32)
								ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
									ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
										statusDot(dotCol)
										ui.Text(srv.Name).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
										if srv.ForceReadOnly {
											statusPill("仅只读", emeraldBadgeTextColor(), emeraldBadgeBgColor())
										} else {
											statusPill("写操作需确认", mutedBadgeTextColor(), mutedBadgeBgColor())
										}
									})
									ui.Text(metaLine).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), tnumAttr())
								})
							})
							ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
								ui.Switch(rowSwitch, "").Label("启用 " + srv.Name)
								ghostActionBtn(sh, "编辑", func() { openEditSharedMCP(srv) })
								textLinkBtn("删除", s.Palette.Danger, func() {
									cp := srv
									deleteSharedTarget.Set(&cp)
									deleteSharedOpen.Set(true)
								})
							})
						})
					}
				})
			})
		})

		// Group 3: 个人连接策略（组内 0 分割线）
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader("个人连接策略", nil)
			insetGroup(func() {
				insetRow("允许普通用户添加自定义远端连接", "开启后用户可在「设置 → 连接」中添加自己的远端 MCP 服务", false, func() {
					ui.Switch(policyAllowSig, "").Label("允许普通用户添加自定义远端连接")
				})
				insetRow("每人自定义连接上限", "每位普通用户最多可添加的个人远端 MCP 数量（1–50，默认 10）", false, func() {
					inp := ui.TextInput(policyMaxSig).Label("每人自定义连接上限").Style(s.Width(100), tnumAttr())
					inp.Disabled(func() bool { return !policyAllowSig.Get() })
				})
			})
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.PaddingTop(12),
			).Children(func() {
				ui.Dynamic(func() {
					if e := policyErrSig.Get(); e != "" {
						ui.Text(e).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
						return
					}
					if ok := policySavedSig.Get(); ok != "" {
						ui.Text(ok).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
						return
					}
					ui.Box()
				})
				primaryActionBtn(sh, "保存策略", policySavingSig, func() {
					if policySavingSig.Peek() {
						return
					}
					policyErrSig.Set("")
					policySavedSig.Set("")
					maxPerUser, err := strconv.Atoi(strings.TrimSpace(policyMaxSig.Peek()))
					if err != nil || maxPerUser < 1 || maxPerUser > 50 {
						policyErrSig.Set("请输入 1 到 50 之间的整数上限")
						return
					}
					req := protocol.PersonalMCPPolicyDTO{
						AllowPersonalMCP: policyAllowSig.Peek(),
						MaxPerUser:       maxPerUser,
					}
					policyGen++
					gen := policyGen
					startUID := currentAccountID()
					policySavingSig.Set(true)
					go func() {
						_, err := sh.App.AdminUpdatePersonalMCPPolicy(context.Background(), req)
						sh.App.RunOnUI(func() {
							if !tabAlive || policyGen != gen || currentAccountID() != startUID {
								return
							}
							policySavingSig.Set(false)
							if err != nil {
								policyErrSig.Set("保存失败：" + formatAdminAPIError(err))
								return
							}
							policySavedSig.Set("个人连接策略已更新")
						})
					}()
				})
			})
		})
	})

	// OAuth App Config Modal (440px)
	ui.Dialog(oauthModalOpen, func(panel ui.Element) {
		panel.Label("配置 OAuth 应用").Style(modalPanelStyle(440, 520))
		ui.Text(func() string {
			return "配置 " + oauthTitleSig.Get()
		}).Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
				ui.Text("回调地址（Redirect URI）").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(8, 10),
					s.Radius(9),
					s.Background(insetGroupBgColor()),
					s.BorderWidth(1),
					s.BorderColor(insetGroupBorderColor()),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(8),
				).Children(func() {
					ui.Text(oauthCallbackSig).Selectable().Style(
						s.Grow(1),
						s.MinWidth(0),
						s.FontSize(11.5),
						s.TextColor(s.Palette.Text),
					)
					ui.Dynamic(func() {
						label := "一键复制"
						if oauthCopiedSig.Get() {
							label = "已复制"
						}
						ghostActionBtn(sh, label, func() {
							cb := oauthCallbackSig.Peek()
							if ctx := ui.Current(); ctx != nil {
								ctx.Clipboard().SetText(cb)
							}
							copyGen++
							g := copyGen
							stopCopyTimer()
							oauthCopiedSig.Set(true)
							copyTimer = time.AfterFunc(1200*time.Millisecond, func() {
								sh.App.RunOnUI(func() {
									if tabAlive && copyGen == g {
										oauthCopiedSig.Set(false)
										copyTimer = nil
									}
								})
							})
						})
					})
				})
			})

			ui.Field("Client ID", func() {
				ui.TextInput(oauthClientIDSig).Placeholder("输入 OAuth Client ID").Label("Client ID").Style(s.Width(s.Fill))
			})
			ui.Field("Client Secret", func() {
				ui.Dynamic(func() {
					ph := "输入 OAuth Client Secret"
					if oauthHasSecretSig.Get() {
						ph = "已加密保存（留空保持不变）"
					}
					ui.TextInput(oauthSecretSig).Password(true).Placeholder(ph).Label("Client Secret").Style(s.Width(s.Fill))
				})
			})
			kvRow("全站启用此连接器", func() {
				ui.Switch(oauthEnabledSig, "").Label("全站启用此连接器")
			})

			ui.Show(func() bool { return oauthErrSig.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), oauthErrSig)
			})
		})

		dialogFooter(sh, func() {
			ghostActionBtn(sh, "取消", func() { oauthModalOpen.Set(false) })
		}, func() {
			primaryActionBtn(sh, "保存", oauthSavingSig, submitOAuthApp)
		})
	})

	// Shared Remote MCP Add / Edit Modal (460px)
	ui.Dialog(mcpModalOpen, func(panel ui.Element) {
		panel.Label("全站共享远端 MCP").Style(modalPanelStyle(460, 620))
		ui.Text(func() string {
			if mcpModalMode.Get() == "edit" {
				return "编辑全站共享远端 MCP"
			}
			return "添加全站共享远端 MCP"
		}).Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(440)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12), s.Padding(2, 0)).Children(func() {
				ui.Field("显示名称", func() {
					ui.TextInput(mcpNameSig).Placeholder("例如：公司知识库").Label("显示名称").Style(s.Width(s.Fill))
				})
				ui.Field("一句话用途说明", func() {
					ui.TextInput(mcpDescSig).Placeholder("展示给普通用户的通俗用途说明").Label("一句话用途说明").Style(s.Width(s.Fill))
				})
				ui.Field("传输协议", func() {
					ui.Segmented(mcpTransportIdx, "Streamable HTTP", "SSE").Label("共享传输协议").Style(s.Width(s.Fill))
				})
				ui.Field("服务地址（HTTPS）", func() {
					ui.TextInput(mcpEndpointSig).Placeholder("https://mcp.company.internal/mcp").Label("共享服务地址").Style(s.Width(s.Fill))
				})
				ui.Field("认证方式", func() {
					ui.SelectNamed(mcpAuthTypeSig, []string{
						string(protocol.MCPAuthNone),
						string(protocol.MCPAuthBearer),
						string(protocol.MCPAuthAPIKey),
						string(protocol.MCPAuthCustomHeaders),
					}, func(v string) string {
						return mcpAuthTypeLabel(protocol.MCPAuthType(v))
					}).Label("共享认证方式").Style(s.Width(s.Fill))
				})

				ui.Dynamic(func() {
					at := protocol.MCPAuthType(mcpAuthTypeSig.Get())
					hasSec := mcpEditHasSecret.Get()
					ph := "输入认证凭据"
					if hasSec {
						ph = "已加密保存（留空保持不变）"
					}
					switch at {
					case protocol.MCPAuthBearer:
						ui.Field("Bearer Token", func() {
							ui.TextInput(mcpAuthSecretSig).Password(true).Placeholder(ph).Label("共享 Bearer Token").Style(s.Width(s.Fill))
						})
					case protocol.MCPAuthAPIKey:
						ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
							ui.Field("Header 名称", func() {
								ui.TextInput(mcpAuthHeaderSig).Placeholder("X-API-Key").Label("共享 Header 名称").Style(s.Width(s.Fill))
							})
							ui.Field("API Key", func() {
								ui.TextInput(mcpAuthSecretSig).Password(true).Placeholder(ph).Label("共享 API Key").Style(s.Width(s.Fill))
							})
						})
					case protocol.MCPAuthCustomHeaders:
						ui.Field("自定义请求头（每行 Header: Value）", func() {
							hph := "X-Team-ID: core"
							if hasSec {
								hph = "已加密保存（留空保持不变）"
							}
							ui.TextArea(mcpCustomHeadersSig).Placeholder(hph).Label("共享自定义请求头").Style(s.Width(s.Fill), s.Height(72))
						})
					}
				})

				kvRow("将此服务标记为仅只读（免确认）", func() {
					ui.Switch(mcpForceReadOnlySig, "").Label("将此服务标记为仅只读（免确认）")
				})

				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
					ghostActionBtn(sh, "测试连接并刷新工具列表", testSharedMCP)
					ui.Show(func() bool { return mcpTestingSig.Get() }, func() {
						ui.Text("正在探测工具…").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
					})
				})

				ui.Show(func() bool { return mcpTestOKSig.Get() != "" }, func() {
					flatInlineNoticeSig(emeraldBadgeTextColor(), emeraldBadgeBgColor(), mcpTestOKSig)
				})
				ui.Show(func() bool { return mcpErrSig.Get() != "" }, func() {
					flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), mcpErrSig)
				})
			})
		})

		dialogFooter(sh, func() {
			ghostActionBtn(sh, "取消", func() { mcpModalOpen.Set(false) })
		}, func() {
			primaryActionBtn(sh, "保存", func() bool {
				return mcpSavingSig.Get() || mcpTestingSig.Get()
			}, submitSharedMCP)
		})
	})

	// Delete Shared MCP confirmation dialog
	platformAlertDialog(
		sh,
		deleteSharedOpen,
		func() string {
			if t := deleteSharedTarget.Get(); t != nil {
				return "删除全站共享服务“" + t.Name + "”？"
			}
			return "删除全站共享服务？"
		},
		"删除后全站所有用户的助手都将不再使用该共享服务。",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "删除",
			Destructive: true,
			OnClick: func() {
				t := deleteSharedTarget.Peek()
				if t == nil {
					return
				}
				startUID := currentAccountID()
				go func(id, name string) {
					err := sh.App.AdminDeleteMCPServer(context.Background(), id)
					sh.App.RunOnUI(func() {
						if !tabAlive || currentAccountID() != startUID {
							return
						}
						if err != nil {
							pageErr.Set(formatAdminAPIError(err))
							return
						}
						pageErr.Set("")
						pageNotice.Set("已删除共享服务「" + name + "」")
					})
				}(t.ID, t.Name)
			},
		},
	)
}
