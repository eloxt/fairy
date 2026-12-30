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
		return tUI("conn.auth.custom_headers")
	case protocol.MCPAuthOAuth:
		return "MCP OAuth"
	default:
		return tUI("conn.auth.none")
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
			return nil, fmt.Errorf("%s", tUI("conn.err.header_format"))
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		if k == "" || v == "" {
			return nil, fmt.Errorf("%s", tUI("conn.err.header_empty"))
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

// renderConnectionsModal implements V6.2 independent "连接" modal (WIDE 760 x min(680, 80vh)):
//   - Fixed 52px Header with title "连接", connected count, and close ×
//   - Fixed top error/notice banner slot
//   - Layer 3 surfaceGrouped ScrollView carrying 3 Layer 4 insetGroup sections:
//     1. 常用服务（OAuth 连接器，36×36 r9 上传图标/首字母兜底；空时隐藏）
//     2. 平台共享能力（共享 MCP；空时隐藏）
//     3. 自定义连接（个人全局 MCP；按 AllowPersonalMCP 显隐）
//   - Nested child modals (添加/编辑自定义连接, 断开 OAuth, 删除自定义连接) mount AFTER the
//     outer fairyModal with IsNested: true so z-order sits strictly above and Esc closes only the top layer.
func renderConnectionsModal(sh *ShellUI) {
	if sh == nil || sh.ConnectionsModalOpen == nil {
		return
	}
	pageNotice := ui.NewSignal("")
	pageErr := ui.NewSignal("")
	pendingOAuthAppID := ui.NewSignal("")
	syncingOAuthApps := ui.NewSignalFunc(map[string]bool{}, nil)
	testingPersonalMCPs := ui.NewSignalFunc(map[string]bool{}, nil)

	disconnectOpen := ui.NewSignal(false)
	disconnectTarget := ui.NewSignalFunc[*protocol.UserOAuthConnectorItemDTO](nil, nil)

	deleteMCPOpen := ui.NewSignal(false)
	deleteMCPTarget := ui.NewSignalFunc[*protocol.MCPServerDTO](nil, nil)

	var oauthGen atomic.Uint64
	var oauthStartCancel context.CancelFunc
	var tabAlive atomic.Bool
	tabAlive.Store(true)

	var openCreateModal func()
	var openEditModal func(srv protocol.MCPServerDTO)
	var closeMCPModal func()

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
		cancelPendingOAuth()
	})

	closeAllConnectionsOverlays := func(closeOuter bool) {
		cancelPendingOAuth()
		pendingOAuthAppID.Set("")
		syncingOAuthApps.Set(map[string]bool{})
		testingPersonalMCPs.Set(map[string]bool{})
		disconnectOpen.Set(false)
		deleteMCPOpen.Set(false)
		if closeMCPModal != nil {
			closeMCPModal()
		}
		if closeOuter {
			sh.ConnectionsModalOpen.Set(false)
		}
		if sh.ConnectionsLoadErr != nil {
			sh.ConnectionsLoadErr.Set("")
		}
		pageErr.Set("")
		pageNotice.Set("")
	}

	// Clear transient notices and nested dialogs when Connections modal closes.
	connModalWatchInit := false
	ui.Watch(sh.ConnectionsModalOpen.Get, func(open, prev bool) {
		if !connModalWatchInit {
			connModalWatchInit = true
			return
		}
		if !open && prev {
			disconnectOpen.Set(false)
			deleteMCPOpen.Set(false)
			if closeMCPModal != nil {
				closeMCPModal()
			}
			if sh.ConnectionsLoadErr != nil {
				sh.ConnectionsLoadErr.Set("")
			}
			pageErr.Set("")
			pageNotice.Set("")
		}
	})

	// Reset modals, pending OAuth state, and busy flags ONLY on real account switch or logout (uid change),
	// never on same-account CurrentUser pointer refresh (SSE reconnect / user_updated / profile edit).
	lastObservedUserID := currentAccountID()
	ui.Watch(sh.App.CurrentUser.Get, func(cur, _ *protocol.UserDTO) {
		uid := ""
		if cur != nil {
			uid = cur.ID
		}
		if uid == lastObservedUserID {
			return
		}
		lastObservedUserID = uid
		closeAllConnectionsOverlays(true)
	})

	// Close outer + nested modals and cancel pending OAuth when leaving GateReady.
	gateWatchInit := false
	ui.Watch(sh.App.Gate.Get, func(g, _ model.AuthGate) {
		if !gateWatchInit {
			gateWatchInit = true
			return
		}
		if g != model.GateReady {
			closeAllConnectionsOverlays(true)
		}
	})

	// Clear waiting OAuth badge automatically when SSE refreshes the connector to connected,
	// or when the app is disabled/deleted by an admin while waiting.
	ovWatchInit := false
	ui.Watch(sh.App.ConnectionsOverview.Get, func(ov, _ *protocol.ConnectionsOverviewResponse) {
		if !ovWatchInit {
			ovWatchInit = true
			return
		}
		if ov != nil && sh.ConnectionsLoadErr != nil && sh.ConnectionsLoadErr.Peek() != "" {
			sh.ConnectionsLoadErr.Set("")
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
					pageNotice.Set(trfPeek(sh, "conn.oauth_connected_notice", item.Name))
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

	startOAuth := func(conn protocol.UserOAuthConnectorItemDTO) {
		if sh.App.OfflineMode.Peek() {
			pageErr.Set(trPeek(sh, "conn.err.offline"))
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
					pageErr.Set(trfPeek(sh, "conn.err.open_browser", openErr.Error()))
					return
				}
				pageNotice.Set(trPeek(sh, "conn.oauth_browser_opened"))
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
						msg = trfPeek(sh, "conn.oauth_sync_failed", appName)
					}
					pageErr.Set(msg)
					return
				}
				pageErr.Set("")
				pageNotice.Set(trfPeek(sh, "conn.oauth_synced", appName))
			})
		}(conn.AppID, conn.Name)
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
						msg = trPeek(sh, "conn.mcp_test_failed_default")
					}
					pageErr.Set(msg)
					return
				}
				pageErr.Set("")
				pageNotice.Set(trfPeek(sh, "conn.mcp_test_ok", serverName, resp.ToolCount))
			})
		}(srv.ID, srv.Name)
	}

	connectedCountMemo := ui.NewMemo(func() int {
		ov := sh.App.ConnectionsOverview.Get()
		if ov == nil {
			return 0
		}
		n := 0
		for _, item := range ov.OAuthConnectors {
			if item.Status == protocol.OAuthStatusConnected {
				n++
			}
		}
		for _, item := range ov.SharedMCPServers {
			if item.UserEnabled == nil || *item.UserEnabled {
				n++
			}
		}
		for _, item := range ov.PersonalMCPServers {
			if item.IsEnabled {
				n++
			}
		}
		return n
	})

	fairyModal(sh, ModalSpec{
		Open:          sh.ConnectionsModalOpen,
		Size:          ModalSizeWide,
		A11yLabel:     trFn(sh, "conn.title"),
		NoHeader:      true,
		NoBodyPadding: true,
		Body: func(panel ui.Element) {
			ctx := ui.Current()
			// P2-3: Focus the modal panel container rather than the top-right × button so
			// pressing Space or Enter immediately after opening never accidentally closes the modal.
			panel.TabStop(true)
			panel.Focus()
			if ctx != nil {
				ctx.Post(func() {
					if panel.Valid() {
						panel.Focus()
					}
				})
			}
			// Fixed 52px Header (Layer 4 elevated surface, 0.5dip bottom divider)
			ui.Row().Style(
				s.Width(s.Fill),
				s.Height(52),
				s.Padding(0, 16, 0, 20),
				s.Background(elevatedSurfaceColor()),
				s.BorderWidth(0, 0, 0.5, 0),
				s.BorderColor(hairlineSubtleColor()),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(12),
				s.NoShrink(true),
			).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
					ui.Text(trFn(sh, "conn.title")).Style(
						s.FontSize(16),
						s.FontWeight(s.Semibold),
						s.LetterSpacing(-0.18),
						s.TextColor(s.Palette.Text),
					)
					ui.Show(func() bool { return connectedCountMemo.Get() > 0 }, func() {
						ui.Text(func() string {
							return trfLive(sh, "conn.connected_count", connectedCountMemo.Get())
						}).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), tnumAttr())
					})
				})
				renderIconButton(sh, trFn(sh, "modal.close_dialog"), trFn(sh, "common.close"), "xmark", svgClose, 13, false, func() {
					sh.ConnectionsModalOpen.Set(false)
				})
			})

			// Fixed top message banner slot (outside ScrollView, zero height when empty)
			ui.Show(func() bool { return pageErr.Get() != "" || pageNotice.Get() != "" }, func() {
				ui.Column().Style(
					s.Width(s.Fill),
					s.Background(modalWellBgColor()),
					s.Padding(12, 20, 0, 20),
					s.Gap(8),
					s.NoShrink(true),
				).Children(func() {
					ui.Show(func() bool { return pageErr.Get() != "" }, func() {
						flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), pageErr)
					})
					ui.Show(func() bool { return pageNotice.Get() != "" }, func() {
						flatInlineNoticeSig(emeraldBadgeTextColor(), emeraldBadgeBgColor(), pageNotice)
					})
				})
			})

			// Layer 3 surfaceGrouped ScrollView carrying Layer 4 insetGroup cards
			ui.ScrollView().Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Background(modalWellBgColor()),
				s.Dynamic(func() s.Attr {
					mh := modalViewportMaxHeightForSize(ctx, ModalSizeWide, 680) - 56
					if mh < 180 {
						mh = 180
					}
					return s.MaxHeight(mh)
				}),
			).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Padding(18, 20, 22, 20), s.Gap(20)).Children(func() {
					ui.Dynamic(func() {
			_ = activeUILang(sh)
			ov := sh.App.ConnectionsOverview.Get()
			if ov == nil {
				loadErr := ""
				if sh.ConnectionsLoadErr != nil {
					loadErr = strings.TrimSpace(sh.ConnectionsLoadErr.Get())
				}
				if loadErr != "" {
					insetGroup(func() {
						ui.Column().Style(
							s.Width(s.Fill),
							s.Padding(20, 16),
							s.Align(s.Center),
							s.Gap(10),
						).Children(func() {
							ui.Text(trf(sh, "conn.load_failed", loadErr)).Style(
								s.FontSize(12.5),
								s.TextColor(s.Palette.Danger),
								s.LineHeight(1.5),
							)
							ghostActionBtn(sh, tr(sh, "common.retry"), func() {
								sh.ReloadConnectionsOverview()
							})
						})
					})
					return
				}
				insetGroup(func() {
					ui.Box().Style(s.Width(s.Fill), s.Padding(20, 16), s.Align(s.Center)).Children(func() {
						ui.Text(tr(sh, "conn.loading")).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
					})
				})
				return
			}

			// If all 3 connection groups are unavailable, show a single-line gentle empty state.
			if len(ov.OAuthConnectors) == 0 && len(ov.SharedMCPServers) == 0 && !ov.PersonalPolicy.AllowPersonalMCP {
				insetGroup(func() {
					ui.Box().Style(s.Width(s.Fill), s.Padding(20, 16), s.Align(s.Center)).Children(func() {
						ui.Text(tr(sh, "conn.empty_all")).Style(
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
						sectionHeader(tr(sh, "conn.sec_apps"), nil)
						insetGroup(func() {
							for i, item := range ov.OAuthConnectors {
								if i > 0 {
									insetGroupDivider()
								}
								conn := item
								desc := strings.TrimSpace(conn.Description)
								if desc == "" {
									desc = tr(sh, "conn.oauth_default_desc")
								}
								statusMeta := model.FormatUserOAuthStatusMeta(conn)
								needsReauth := conn.Status == protocol.OAuthStatusNeedsReauth || conn.Status == protocol.OAuthStatusError

								ui.Row().Style(
									s.Width(s.Fill),
									s.MinHeight(64),
									s.Padding(12, 16),
									s.Align(s.Center),
									s.Justify(s.SpaceBetween),
									s.Gap(12),
									s.Hover(s.Background(insetRowHoverColor())),
									ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
								).Children(func() {
									ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(12)).Children(func() {
										renderConnectorAppIcon(sh, conn.AppID, conn.Name, conn.IconURL, 36, 9)
										ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
											ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
												ui.Text(conn.Name).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), s.NoShrink(true))
												if statusMeta != "" {
													ui.Text(statusMeta).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), tnumAttr())
												}
												if needsReauth {
													statusPill(tr(sh, "conn.badge_needs_reauth"), reauthBadgeTextColor(), reauthBadgeBgColor())
												}
											})
											ui.Text(desc).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.4))
										})
									})
									ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
										ui.Dynamic(func() {
											_ = activeUILang(sh)
											if pendingOAuthAppID.Get() == conn.AppID {
												ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
													ui.Text(tr(sh, "conn.authorizing")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
													ghostActionBtn(sh, tr(sh, "common.cancel"), func() {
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
												refreshLabel := tr(sh, "common.refresh")
												if isSyncing {
													refreshLabel = tr(sh, "common.refreshing")
												}
												refreshBtn := ui.ButtonBase().
													Label(trf(sh, "conn.refresh_app_a11y", conn.Name)).
													Tooltip(tr(sh, "conn.refresh_app_tip")).
													Style(
														s.Padding(5, 8),
														s.Radius(7),
														s.Background(s.Transparent),
														s.Hover(s.Background(insetRowHoverColor())),
														pressScaleAttr(),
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

												ghostActionBtn(sh, tr(sh, "conn.btn_disconnect"), func() {
													cp := conn
													disconnectTarget.Set(&cp)
													disconnectOpen.Set(true)
												})
											case protocol.OAuthStatusNeedsReauth, protocol.OAuthStatusError:
												primaryActionBtn(sh, tr(sh, "conn.btn_reconnect"), sh.App.OfflineMode, func() {
													startOAuth(conn)
												})
											default:
												primaryActionBtn(sh, tr(sh, "conn.btn_connect"), sh.App.OfflineMode, func() {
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
						sectionHeader(tr(sh, "conn.sec_shared"), nil)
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
								lastConfirmed := enabledInit
								swInFlight := false
								ui.Watch(rowToggle.Get, func(on, prev bool) {
									if on == prev || on == lastConfirmed {
										return
									}
									if swInFlight {
										rowToggle.Set(lastConfirmed)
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
												rowToggle.Set(lastConfirmed)
												pageErr.Set(formatAdminAPIError(err))
												return
											}
											lastConfirmed = next
										})
									}(srv.ID, on)
								})

								desc := strings.TrimSpace(srv.Description)
								if desc == "" {
									desc = tr(sh, "conn.shared_default_desc")
								}
								dotCol := s.Palette.Success
								if strings.TrimSpace(srv.LastError) != "" {
									dotCol = s.Palette.Warning
								}
								ui.Row().Style(
									s.Width(s.Fill),
									s.MinHeight(56),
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
													statusPill(tr(sh, "conn.badge_readonly"), mutedBadgeTextColor(), mutedBadgeBgColor())
												}
												if srv.AllowPrivateIP {
													statusPill(tr(sh, "conn.badge_local"), mutedBadgeTextColor(), mutedBadgeBgColor())
												}
											})
											ui.Text(desc).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.4))
										})
									})
									fairySwitch(rowToggle, "").Label(trf(sh, "conn.enable_srv_a11y", srv.Name))
								})
							}
						})
					})
				}

				// Group 3: 自定义连接（个人全局外部连接；受管理员个人连接策略与统一配额控制）
				if ov.PersonalPolicy.AllowPersonalMCP {
					maxCount := ov.PersonalPolicy.MaxPerUser
					if maxCount <= 0 {
						maxCount = 10
					}
					curCount := ov.TotalPersonalMCPCount
					if curCount == 0 && len(ov.PersonalMCPServers) > 0 {
						curCount = len(ov.PersonalMCPServers)
					}
					atLimit := curCount >= maxCount
					headerTitle := tr(sh, "conn.sec_custom")
					if curCount > 0 {
						headerTitle = trf(sh, "conn.sec_custom_count", curCount, maxCount)
					}
					ui.Column().Style(s.Width(s.Fill)).Children(func() {
						trailing := func() {
							btn := primaryActionBtn(sh, tr(sh, "conn.btn_add"), func() bool {
								return sh.App.OfflineMode.Get() || atLimit
							}, func() {
								if openCreateModal != nil {
									openCreateModal()
								}
							})
							if atLimit {
								btn.Tooltip(trf(sh, "conn.personal_limit_tip", maxCount))
							}
						}
						sectionHeader(headerTitle, trailing)
						insetGroup(func() {
							if len(ov.PersonalMCPServers) == 0 {
								ui.Box().Style(s.Width(s.Fill), s.Padding(20, 16), s.Align(s.Center)).Children(func() {
									ui.Text(tr(sh, "conn.custom_empty")).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
								})
								return
							}
							for i, item := range ov.PersonalMCPServers {
								if i > 0 {
									insetGroupDivider()
								}
								srv := item
								rowToggle := ui.NewSignal(srv.IsEnabled)
								lastConfirmed := srv.IsEnabled
								swInFlight := false
								ui.Watch(rowToggle.Get, func(on, prev bool) {
									if on == prev || on == lastConfirmed {
										return
									}
									if swInFlight {
										rowToggle.Set(lastConfirmed)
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
												rowToggle.Set(lastConfirmed)
												pageErr.Set(formatAdminAPIError(err))
												return
											}
											lastConfirmed = next
										})
									}(srv.ID, on)
								})

								legacySSEDisabled := !srv.IsEnabled && model.IsLegacySSEMigrationNotice(srv.LastError)
								dotCol := s.Palette.Success
								statusText := trCount(sh, srv.ToolCount, "conn.tool_count_one", "conn.tool_count", srv.ToolCount)
								statusTextCol := s.Palette.TextMuted
								if legacySSEDisabled {
									dotCol = s.Palette.Warning
									statusText = model.LegacySSEMigrationDefaultNoticeText()
									statusTextCol = reauthBadgeTextColor()
								} else if !srv.IsEnabled {
									dotCol = textTertiaryColor()
									statusText = tr(sh, "common.disabled")
								} else if strings.TrimSpace(srv.LastError) != "" {
									dotCol = s.Palette.Warning
									statusText = tr(sh, "conn.status_error")
								} else if srv.ToolCount == 0 {
									statusText = tr(sh, "conn.status_pending_test")
								}

								ui.Row().Style(
									s.Width(s.Fill),
									s.MinHeight(56),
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
													statusPill(tr(sh, "conn.badge_local"), mutedBadgeTextColor(), mutedBadgeBgColor())
												}
											})
											ui.Text(statusText).Style(s.FontSize(12), s.TextColor(statusTextCol), s.LineHeight(1.4), tnumAttr())
										})
									})
									ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
										fairySwitch(rowToggle, "").Label(trf(sh, "conn.enable_srv_a11y", srv.Name))
										ui.ButtonBase().
											Label(trf(sh, "conn.test_srv_a11y", srv.Name)).
											Style(
												s.Padding(5, 8),
												s.Radius(7),
												s.Background(s.Transparent),
												s.Hover(s.Background(insetRowHoverColor())),
												pressScaleAttr(),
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
														return trLive(sh, "common.testing")
													}
													return trLive(sh, "common.test")
												}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
											})
										ghostActionBtn(sh, tr(sh, "common.edit"), func() {
											if openEditModal != nil {
												openEditModal(srv)
											}
										})
										textLinkBtn(tr(sh, "common.delete"), s.Palette.Danger, func() {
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
			})
		},
	})

	// Nested child modals mounted AFTER the outer Connections modal so z-order sits strictly above
	// and Esc/Cancel closes only the top nested dialog without dismissing Connections modal.
	mcpModal := mountSharedMCPModal(sh, mcpModalConfig{
		Scope:    mcpModalScopeUser,
		IsNested: true,
		OnSaved: func(notice, testWarn string) {
			pageNotice.Set(notice)
			pageErr.Set(testWarn)
		},
		OnPageErr: func(errMsg string) {
			pageErr.Set(errMsg)
		},
	})
	openCreateModal = mcpModal.OpenCreate
	openEditModal = mcpModal.OpenEdit
	closeMCPModal = mcpModal.Close

	// Disconnect OAuth destructive confirmation (nested above Connections modal)
	fairyAlert(sh, AlertSpec{
		Open:     disconnectOpen,
		Severity: AlertDestructive,
		Icon:     svgLink,
		IsNested: true,
		Title: func() string {
			if t := disconnectTarget.Get(); t != nil {
				return trfLive(sh, "conn.disconnect_title_named", t.Name)
			}
			return trLive(sh, "conn.disconnect_title")
		},
		Message:        trFn(sh, "conn.disconnect_msg"),
		CancelLabelFn:  trFn(sh, "common.cancel"),
		PrimaryLabelFn: trFn(sh, "conn.disconnect_confirm"),
		OnPrimary: func() {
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
					pageNotice.Set(trfPeek(sh, "conn.disconnected_notice", label))
				})
			}(t.AppID, t.Name)
		},
	})

	// Delete personal MCP destructive confirmation (nested above Connections modal)
	fairyAlert(sh, AlertSpec{
		Open:     deleteMCPOpen,
		Severity: AlertDestructive,
		Icon:     svgTrash,
		IsNested: true,
		Title: func() string {
			if t := deleteMCPTarget.Get(); t != nil {
				return trfLive(sh, "conn.delete_custom_title_named", t.Name)
			}
			return trLive(sh, "conn.delete_custom_title")
		},
		Message:        trFn(sh, "conn.delete_custom_msg"),
		CancelLabelFn:  trFn(sh, "common.cancel"),
		PrimaryLabelFn: trFn(sh, "conn.delete_custom_confirm"),
		OnPrimary: func() {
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
					pageNotice.Set(trfPeek(sh, "conn.deleted_custom_notice", name))
				})
			}(t.ID, t.Name)
		},
	})
}
