package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

// renderEndpointWithPrivateIPField renders the shared V5.3 URL input + per-record allow_private_ip
// checkbox with reactive label, placeholder, and fade-in helper text (without rebuilding the input).
func renderEndpointWithPrivateIPField(
	sh *ShellUI,
	endpointSig *ui.Signal[string],
	allowPrivSig *ui.Signal[bool],
	inputLabel string,
	checkboxLabel string,
) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			ui.Text(func() string {
				if allowPrivSig.Get() {
					return trLive(sh, "admin_conn.endpoint_priv_label")
				}
				return trLive(sh, "admin_conn.endpoint_https_label")
			}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))

			inp := fairyTextInput(endpointSig).
				Placeholder("https://mcp.example.com/mcp").
				Label(inputLabel)
			inp.Style(s.Width(s.Fill))
			ui.Effect(func() {
				_ = activeUILang(sh)
				if allowPrivSig.Get() {
					inp.Placeholder(tr(sh, "admin_conn.endpoint_priv_ph"))
				} else {
					inp.Placeholder("https://mcp.example.com/mcp")
				}
			})
		})

		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(12),
				s.Padding(2, 0),
			).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Text(func() string { return trLive(sh, "admin_conn.allow_priv_title") }).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
					ui.Show(allowPrivSig, func() {
						ui.Text(func() string { return trLive(sh, "admin_conn.allow_priv_desc") }).Style(
							s.FontSize(11.5),
							s.TextColor(s.Palette.TextMuted),
							s.LineHeight(1.45),
						)
					})
				})
				fairySwitch(allowPrivSig, "").Label(checkboxLabel)
			})
		})
	})
}

// renderAdminConnectionsTab implements V2.6 / V5.3 "管理后台 → 连接" (840px centered, 3 Inset Groups):
//   - Group 1: 连接器应用（用户 OAuth）— dynamic CRUD + 480px modal + cascade delete confirm
//   - Group 2: 全站共享远端 MCP — Streamable HTTP only + per-record allow_private_ip + legacy SSE notice
//   - Group 3: 个人连接策略
func renderAdminConnectionsTab(sh *ShellUI) {
	pageErr := ui.NewSignal("")
	pageNotice := ui.NewSignal("")
	testingAdminMCPs := ui.NewSignalFunc(map[string]bool{}, nil)

	// --- Group 1: Dynamic OAuth Connector App Modal (V6.2 LG 560px, oauthModalGen guarded) ---
	oauthModalOpen := ui.NewSignal(false)
	oauthModalMode := ui.NewSignal("create") // "create" | "edit"
	oauthEditID := ui.NewSignal("")
	oauthNameSig := ui.NewSignal("")
	oauthDescSig := ui.NewSignal("")
	oauthIconSig := ui.NewSignal(protocol.DefaultSceneIcon)
	oauthColorSig := ui.NewSignal(protocol.DefaultBotAvatarColor)
	oauthExistingIconURLSig := ui.NewSignal("")
	oauthPendingIconRemove := ui.NewSignal(false)
	oauthPendingIconVer := ui.NewSignal[uint64](0)
	oauthIconErrSig := ui.NewSignal("")
	var pendingIconBytes []byte
	var pendingIconContentType string
	var pendingIconBmp *ui.Bitmap
	clearPendingIcon := func() {
		pendingIconBytes = nil
		pendingIconContentType = ""
		pendingIconBmp = nil
		oauthPendingIconRemove.Set(false)
		oauthIconErrSig.Set("")
		oauthPendingIconVer.Set(oauthPendingIconVer.Peek() + 1)
	}
	oauthEndpointSig := ui.NewSignal("")
	oauthAllowPrivSig := ui.NewSignal(false)
	oauthCallbackSig := ui.NewSignal("")
	oauthModeIdxSig := ui.NewSignal(0) // 0=自动发现（推荐）, 1=手动配置
	oauthAutoPreRegOpen := ui.NewSignal(false)
	oauthManualAuthSig := ui.NewSignal("")
	oauthManualTokenSig := ui.NewSignal("")
	oauthManualScopesSig := ui.NewSignal("")
	oauthClientIDSig := ui.NewSignal("")
	oauthSecretSig := ui.NewSignal("")
	oauthHasSecretSig := ui.NewSignal(false)
	oauthForceReadOnlySig := ui.NewSignal(false)
	oauthEnabledSig := ui.NewSignal(true)
	oauthSavingSig := ui.NewSignal(false)
	oauthTestingSig := ui.NewSignal(false)
	oauthErrSig := ui.NewSignal("")
	oauthTestOKSig := ui.NewSignal("")

	deleteOAuthOpen := ui.NewSignal(false)
	deleteOAuthTarget := ui.NewSignalFunc[*protocol.AdminOAuthConnectorAppDTO](nil, nil)

	// --- Group 2: Shared Remote MCP Modal (460px, mcpModalGen guarded, Streamable HTTP only) ---
	mcpModalOpen := ui.NewSignal(false)
	mcpModalMode := ui.NewSignal("create") // "create" | "edit"
	mcpEditID := ui.NewSignal("")
	mcpEditHasSecret := ui.NewSignal(false)
	mcpNameSig := ui.NewSignal("")
	mcpDescSig := ui.NewSignal("")
	mcpEndpointSig := ui.NewSignal("")
	mcpAllowPrivSig := ui.NewSignal(false)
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
	var tabAlive atomic.Bool
	tabAlive.Store(true)

	// Track initial snapshots when editing so "测试配置"/"测试连接" know if form is unchanged.
	var oauthEditBaseline *protocol.AdminOAuthConnectorAppDTO
	var mcpEditBaseline *protocol.MCPServerDTO

	currentAccountID := func() string {
		if u := sh.App.CurrentUser.Peek(); u != nil {
			return u.ID
		}
		return ""
	}

	resolveUnifiedCallbackURL := func(appCallback string) string {
		if cb := strings.TrimSpace(appCallback); cb != "" {
			return cb
		}
		if cb := strings.TrimSpace(sh.App.AdminOAuthCallbackURL.Peek()); cb != "" {
			return cb
		}
		baseURL := ""
		if sh.App.Client != nil {
			baseURL = sh.App.Client.BaseURL()
		}
		return model.DefaultOAuthCallbackURL(baseURL)
	}

	setTestingAdminMCP := func(serverID string, busy bool) {
		next := cloneStringBoolMap(testingAdminMCPs.Peek())
		if busy {
			next[serverID] = true
		} else {
			delete(next, serverID)
		}
		testingAdminMCPs.Set(next)
	}

	ui.OnCleanup(func() {
		tabAlive.Store(false)
		oauthModalGen++
		mcpModalGen++
		policyGen++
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
		oauthEditBaseline = nil
		mcpEditBaseline = nil
		testingAdminMCPs.Set(map[string]bool{})
		oauthModalOpen.Set(false)
		deleteOAuthOpen.Set(false)
		mcpModalOpen.Set(false)
		deleteSharedOpen.Set(false)
		oauthSavingSig.Set(false)
		oauthTestingSig.Set(false)
		oauthErrSig.Set("")
		oauthTestOKSig.Set("")
		oauthSecretSig.Set("")
		oauthExistingIconURLSig.Set("")
		clearPendingIcon()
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
			if oauthSavingSig.Peek() {
				return
			}
			oauthModalGen++
			oauthEditBaseline = nil
			oauthSavingSig.Set(false)
			oauthTestingSig.Set(false)
			oauthErrSig.Set("")
			oauthTestOKSig.Set("")
			oauthSecretSig.Set("")
			oauthExistingIconURLSig.Set("")
			clearPendingIcon()
		}
	})

	mcpWatchInit := false
	ui.Watch(mcpModalOpen.Get, func(open, prev bool) {
		if !mcpWatchInit {
			mcpWatchInit = true
			return
		}
		if !open && prev {
			if mcpSavingSig.Peek() {
				return
			}
			mcpModalGen++
			mcpSavingSig.Set(false)
			mcpTestingSig.Set(false)
			mcpErrSig.Set("")
			mcpTestOKSig.Set("")
			mcpAuthSecretSig.Set("")
			mcpCustomHeadersSig.Set("")
		}
	})

	openCreateOAuthApp := func() {
		oauthModalGen++
		oauthEditBaseline = nil
		oauthModalMode.Set("create")
		oauthEditID.Set("")
		oauthNameSig.Set("")
		oauthDescSig.Set("")
		oauthIconSig.Set(protocol.DefaultSceneIcon)
		oauthColorSig.Set(protocol.DefaultBotAvatarColor)
		oauthExistingIconURLSig.Set("")
		clearPendingIcon()
		oauthEndpointSig.Set("")
		oauthAllowPrivSig.Set(false)
		oauthCallbackSig.Set(resolveUnifiedCallbackURL(""))
		oauthModeIdxSig.Set(0)
		oauthAutoPreRegOpen.Set(false)
		oauthManualAuthSig.Set("")
		oauthManualTokenSig.Set("")
		oauthManualScopesSig.Set("")
		oauthClientIDSig.Set("")
		oauthSecretSig.Set("")
		oauthHasSecretSig.Set(false)
		oauthForceReadOnlySig.Set(false)
		oauthEnabledSig.Set(true)
		oauthSavingSig.Set(false)
		oauthTestingSig.Set(false)
		oauthErrSig.Set("")
		oauthTestOKSig.Set("")
		oauthModalOpen.Set(true)
	}

	openEditOAuthApp := func(app protocol.AdminOAuthConnectorAppDTO) {
		oauthModalGen++
		cp := app
		oauthEditBaseline = &cp
		oauthModalMode.Set("edit")
		oauthEditID.Set(app.ID)
		oauthNameSig.Set(app.Name)
		oauthDescSig.Set(app.Description)
		oauthIconSig.Set(protocol.NormalizeSceneIcon(app.Icon))
		oauthColorSig.Set(protocol.NormalizeBotAvatarColor(app.Color))
		oauthExistingIconURLSig.Set(strings.TrimSpace(app.IconURL))
		clearPendingIcon()
		oauthEndpointSig.Set(app.MCPEndpointURL)
		oauthAllowPrivSig.Set(app.AllowPrivateIP)
		oauthCallbackSig.Set(resolveUnifiedCallbackURL(app.CallbackURL))
		isManual := strings.EqualFold(strings.TrimSpace(app.ConfigMode), protocol.OAuthConfigModeManual)
		if isManual {
			oauthModeIdxSig.Set(1)
		} else {
			oauthModeIdxSig.Set(0)
		}
		oauthAutoPreRegOpen.Set(!isManual && (strings.TrimSpace(app.ManualClientID) != "" || app.HasManualClientSecret))
		oauthManualAuthSig.Set(app.ManualAuthEndpoint)
		oauthManualTokenSig.Set(app.ManualTokenEndpoint)
		oauthManualScopesSig.Set(model.FormatScopesInput(app.ManualScopes))
		oauthClientIDSig.Set(app.ManualClientID)
		oauthSecretSig.Set("")
		oauthHasSecretSig.Set(app.HasManualClientSecret)
		oauthForceReadOnlySig.Set(app.ForceReadOnly)
		oauthEnabledSig.Set(app.IsEnabled)
		oauthSavingSig.Set(false)
		oauthTestingSig.Set(false)
		oauthErrSig.Set("")
		oauthTestOKSig.Set("")
		oauthModalOpen.Set(true)
	}

	buildOAuthAppRequest := func(requireName bool) (protocol.UpsertAdminOAuthConnectorAppRequest, string) {
		name := strings.TrimSpace(oauthNameSig.Peek())
		desc := strings.TrimSpace(oauthDescSig.Peek())
		endpoint := strings.TrimSpace(oauthEndpointSig.Peek())
		allowPriv := oauthAllowPrivSig.Peek()
		icon := protocol.NormalizeSceneIcon(oauthIconSig.Peek())
		color := protocol.NormalizeBotAvatarColor(oauthColorSig.Peek())
		isManual := oauthModeIdxSig.Peek() == 1
		configMode := protocol.OAuthConfigModeAuto
		if isManual {
			configMode = protocol.OAuthConfigModeManual
		}

		if requireName {
			if name == "" {
				return protocol.UpsertAdminOAuthConnectorAppRequest{}, tr(sh, "admin_conn.err_app_name_req")
			}
			if utf8.RuneCountInString(name) > 40 {
				return protocol.UpsertAdminOAuthConnectorAppRequest{}, tr(sh, "admin_conn.err_app_name_max")
			}
		}
		if utf8.RuneCountInString(desc) > 80 {
			return protocol.UpsertAdminOAuthConnectorAppRequest{}, tr(sh, "admin_conn.err_desc_max")
		}
		if errMsg := model.ValidateMCPEndpointInput(endpoint, allowPriv); errMsg != "" {
			return protocol.UpsertAdminOAuthConnectorAppRequest{}, errMsg
		}

		clientID := strings.TrimSpace(oauthClientIDSig.Peek())
		secret := strings.TrimSpace(oauthSecretSig.Peek())
		manualAuth := strings.TrimSpace(oauthManualAuthSig.Peek())
		manualToken := strings.TrimSpace(oauthManualTokenSig.Peek())
		manualScopes := model.ParseScopesInput(oauthManualScopesSig.Peek())

		if isManual {
			if manualAuth == "" {
				return protocol.UpsertAdminOAuthConnectorAppRequest{}, tr(sh, "admin_conn.err_auth_url_req")
			}
			if errMsg := model.ValidateMCPEndpointInput(manualAuth, allowPriv); errMsg != "" {
				return protocol.UpsertAdminOAuthConnectorAppRequest{}, trf(sh, "admin_conn.err_auth_url_invalid", errMsg)
			}
			if manualToken == "" {
				return protocol.UpsertAdminOAuthConnectorAppRequest{}, tr(sh, "admin_conn.err_token_url_req")
			}
			if errMsg := model.ValidateMCPEndpointInput(manualToken, allowPriv); errMsg != "" {
				return protocol.UpsertAdminOAuthConnectorAppRequest{}, trf(sh, "admin_conn.err_token_url_invalid", errMsg)
			}
			if clientID == "" {
				return protocol.UpsertAdminOAuthConnectorAppRequest{}, tr(sh, "admin_conn.err_client_id_req")
			}
		} else {
			manualAuth = ""
			manualToken = ""
			manualScopes = nil
		}

		enabled := oauthEnabledSig.Peek()
		req := protocol.UpsertAdminOAuthConnectorAppRequest{
			Name:                name,
			Description:         desc,
			Icon:                icon,
			Color:               color,
			MCPEndpointURL:      endpoint,
			AllowPrivateIP:      allowPriv,
			ConfigMode:          configMode,
			ManualClientID:      clientID,
			ManualClientSecret:  secret,
			ManualAuthEndpoint:  manualAuth,
			ManualTokenEndpoint: manualToken,
			ManualScopes:        manualScopes,
			ForceReadOnly:       oauthForceReadOnlySig.Peek(),
			IsEnabled:           &enabled,
		}
		return req, ""
	}

	isOAuthEditConfigUnchanged := func(req protocol.UpsertAdminOAuthConnectorAppRequest) bool {
		if oauthEditBaseline == nil {
			return false
		}
		b := oauthEditBaseline
		baseMode := strings.TrimSpace(b.ConfigMode)
		if baseMode == "" {
			baseMode = protocol.OAuthConfigModeAuto
		}
		return strings.TrimSpace(b.MCPEndpointURL) == req.MCPEndpointURL &&
			b.AllowPrivateIP == req.AllowPrivateIP &&
			baseMode == req.ConfigMode &&
			strings.TrimSpace(b.ManualClientID) == req.ManualClientID &&
			req.ManualClientSecret == "" &&
			strings.TrimSpace(b.ManualAuthEndpoint) == req.ManualAuthEndpoint &&
			strings.TrimSpace(b.ManualTokenEndpoint) == req.ManualTokenEndpoint &&
			model.FormatScopesInput(b.ManualScopes) == model.FormatScopesInput(req.ManualScopes)
	}

	testOAuthApp := func() {
		if oauthSavingSig.Peek() || oauthTestingSig.Peek() {
			return
		}
		req, valErr := buildOAuthAppRequest(false)
		if valErr != "" {
			oauthErrSig.Set(valErr)
			oauthTestOKSig.Set("")
			return
		}
		isEdit := oauthModalMode.Peek() == "edit" && oauthEditID.Peek() != ""
		targetID := oauthEditID.Peek()
		useSavedEndpoint := isEdit && isOAuthEditConfigUnchanged(req)

		oauthModalGen++
		gen := oauthModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		oauthErrSig.Set("")
		oauthTestOKSig.Set("")
		oauthTestingSig.Set(true)
		go func() {
			var (
				resp protocol.TestOAuthConnectorAppResponse
				err  error
			)
			if useSavedEndpoint {
				resp, err = sh.App.AdminTestOAuthApp(sessCtx, targetID)
			} else {
				resp, err = sh.App.AdminTestOAuthAppDraft(sessCtx, req)
			}
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || oauthModalGen != gen || currentAccountID() != startUID {
					return
				}
				oauthTestingSig.Set(false)
				if err != nil {
					oauthErrSig.Set(formatAdminAPIError(err))
					return
				}
				if resp.RequiresManualClient {
					oauthAutoPreRegOpen.Set(true)
					msg := strings.TrimSpace(resp.Message)
					if msg == "" {
						msg = strings.TrimSpace(resp.Error)
					}
					if msg == "" {
						msg = tr(sh, "admin_conn.oauth_needs_client_id")
					}
					oauthErrSig.Set(msg)
					oauthTestOKSig.Set("")
					return
				}
				if !resp.OK {
					msg := strings.TrimSpace(resp.Error)
					if msg == "" {
						msg = strings.TrimSpace(resp.Message)
					}
					if msg == "" {
						msg = tr(sh, "admin_conn.oauth_discover_failed")
					}
					oauthErrSig.Set(msg)
					oauthTestOKSig.Set("")
					return
				}
				msg := strings.TrimSpace(resp.Message)
				if msg == "" || strings.Contains(msg, "OAuth") {
					if resp.SupportsDCR {
						msg = tr(sh, "admin_conn.oauth_test_ok_dcr")
					} else {
						msg = tr(sh, "admin_conn.oauth_test_ok")
					}
				}
				oauthErrSig.Set("")
				oauthTestOKSig.Set(msg)
			})
		}()
	}

	pickOAuthAppIcon := func() {
		if oauthSavingSig.Peek() {
			return
		}
		picker := sh.PickConnectorIconFile
		if picker == nil {
			picker = defaultPickConnectorIconFile
		}
		gen := oauthModalGen
		startUID := currentAccountID()
		go func() {
			path, err := picker()
			if err != nil {
				sh.App.RunOnUI(func() {
					if !tabAlive.Load() || oauthModalGen != gen || currentAccountID() != startUID {
						return
					}
					oauthIconErrSig.Set(trf(sh, "admin_conn.err_picker_open", err.Error()))
				})
				return
			}
			if strings.TrimSpace(path) == "" {
				return
			}
			data, ct, valErr := readAndValidateConnectorIconFile(path)
			var bmp *ui.Bitmap
			if valErr == nil && len(data) > 0 {
				var decErr error
				bmp, decErr = ui.DecodeBitmapScaled(data, 192)
				if decErr != nil {
					valErr = fmt.Errorf("%s", tUI("admin_conn.err_icon_decode"))
				}
			}
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || oauthModalGen != gen || currentAccountID() != startUID {
					return
				}
				if valErr != nil {
					oauthIconErrSig.Set(valErr.Error())
					return
				}
				pendingIconBytes = append([]byte(nil), data...)
				pendingIconContentType = ct
				pendingIconBmp = bmp
				oauthPendingIconRemove.Set(false)
				oauthIconErrSig.Set("")
				oauthPendingIconVer.Set(oauthPendingIconVer.Peek() + 1)
			})
		}()
	}

	submitOAuthApp := func() {
		if oauthSavingSig.Peek() || oauthTestingSig.Peek() {
			return
		}
		req, valErr := buildOAuthAppRequest(true)
		if valErr != "" {
			oauthErrSig.Set(valErr)
			return
		}
		isEdit := oauthModalMode.Peek() == "edit" && oauthEditID.Peek() != ""
		targetID := oauthEditID.Peek()
		stagedBytes := append([]byte(nil), pendingIconBytes...)
		stagedCT := pendingIconContentType
		stagedRemove := oauthPendingIconRemove.Peek()
		oauthModalGen++
		gen := oauthModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		oauthErrSig.Set("")
		oauthIconErrSig.Set("")
		oauthSavingSig.Set(true)
		go func() {
			var (
				saved protocol.AdminOAuthConnectorAppDTO
				err   error
			)
			if isEdit {
				saved, err = sh.App.AdminUpdateOAuthApp(sessCtx, targetID, req)
			} else {
				saved, err = sh.App.AdminCreateOAuthApp(sessCtx, req)
			}
			var iconErr error
			if err == nil && saved.ID != "" {
				if len(stagedBytes) > 0 {
					var updated protocol.AdminOAuthConnectorAppDTO
					updated, iconErr = sh.App.AdminUploadOAuthAppIcon(sessCtx, saved.ID, stagedCT, stagedBytes)
					if iconErr == nil && updated.ID != "" {
						saved = updated
					}
				} else if stagedRemove && isEdit {
					var updated protocol.AdminOAuthConnectorAppDTO
					updated, iconErr = sh.App.AdminDeleteOAuthAppIcon(sessCtx, saved.ID)
					if iconErr == nil && updated.ID != "" {
						saved = updated
					}
				}
			}
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || oauthModalGen != gen || currentAccountID() != startUID {
					return
				}
				oauthSavingSig.Set(false)
				if err != nil {
					oauthErrSig.Set(formatAdminAPIError(err))
					return
				}
				if iconErr != nil {
					// Preserve created/updated app, switch to edit mode for created app so retry updates in place.
					cp := saved
					oauthEditBaseline = &cp
					oauthModalMode.Set("edit")
					oauthEditID.Set(saved.ID)
					oauthExistingIconURLSig.Set(strings.TrimSpace(saved.IconURL))
					if !isEdit {
						oauthErrSig.Set(trf(sh, "admin_conn.err_created_icon_fail", formatAdminAPIError(iconErr)))
					} else if stagedRemove {
						oauthErrSig.Set(trf(sh, "admin_conn.err_saved_icon_rm_fail", formatAdminAPIError(iconErr)))
					} else {
						oauthErrSig.Set(trf(sh, "admin_conn.err_saved_icon_up_fail", formatAdminAPIError(iconErr)))
					}
					return
				}
				clearPendingIcon()
				oauthExistingIconURLSig.Set(strings.TrimSpace(saved.IconURL))
				oauthModalOpen.Set(false)
				pageErr.Set("")
				if isEdit {
					pageNotice.Set(trf(sh, "admin_conn.oauth_updated", req.Name))
				} else {
					pageNotice.Set(trf(sh, "admin_conn.oauth_created", req.Name))
				}
			})
		}()
	}

	openCreateSharedMCP := func() {
		mcpModalGen++
		mcpEditBaseline = nil
		mcpModalMode.Set("create")
		mcpEditID.Set("")
		mcpEditHasSecret.Set(false)
		mcpNameSig.Set("")
		mcpDescSig.Set("")
		mcpEndpointSig.Set("")
		mcpAllowPrivSig.Set(false)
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
		cp := srv
		mcpEditBaseline = &cp
		mcpModalMode.Set("edit")
		mcpEditID.Set(srv.ID)
		mcpEditHasSecret.Set(srv.HasAuthSecret)
		mcpNameSig.Set(srv.Name)
		mcpDescSig.Set(srv.Description)
		mcpEndpointSig.Set(srv.EndpointURL)
		mcpAllowPrivSig.Set(srv.AllowPrivateIP)
		if srv.AuthType.IsValid() && srv.AuthType != protocol.MCPAuthOAuth {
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
		allowPrivateIP bool,
		authType protocol.MCPAuthType,
		headerName, secret string,
		headers map[string]string,
		forceReadOnly bool,
		valErr string,
	) {
		name = strings.TrimSpace(mcpNameSig.Peek())
		desc = strings.TrimSpace(mcpDescSig.Peek())
		endpoint = strings.TrimSpace(mcpEndpointSig.Peek())
		allowPrivateIP = mcpAllowPrivSig.Peek()
		if name == "" {
			return "", "", "", false, "", "", "", nil, false, tr(sh, "admin_conn.err_display_name_req")
		}
		if errMsg := model.ValidateMCPEndpointInput(endpoint, allowPrivateIP); errMsg != "" {
			return "", "", "", false, "", "", "", nil, false, errMsg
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
				return "", "", "", false, "", "", "", nil, false, pErr.Error()
			}
			headers = parsed
		}
		forceReadOnly = mcpForceReadOnlySig.Peek()
		return name, desc, endpoint, allowPrivateIP, authType, headerName, secret, headers, forceReadOnly, ""
	}

	saveOrUpdateAdminMCP := func(ctx context.Context, isEdit bool, targetID, name, desc, endpoint string, allowPrivateIP bool, authType protocol.MCPAuthType, headerName, secret string, headers map[string]string, forceReadOnly bool) (protocol.MCPServerDTO, error) {
		transport := protocol.MCPTransportStreamableHTTP
		if !isEdit || targetID == "" {
			return sh.App.AdminCreateMCPServer(ctx, protocol.CreateMCPServerRequest{
				Name:           name,
				Description:    desc,
				EndpointURL:    endpoint,
				Transport:      transport,
				AllowPrivateIP: allowPrivateIP,
				AuthType:       authType,
				AuthHeaderName: headerName,
				AuthSecret:     secret,
				CustomHeaders:  headers,
				ForceReadOnly:  forceReadOnly,
			})
		}
		req := protocol.UpdateMCPServerRequest{
			Name:           &name,
			Description:    &desc,
			EndpointURL:    &endpoint,
			Transport:      &transport,
			AllowPrivateIP: &allowPrivateIP,
			AuthType:       &authType,
			ForceReadOnly:  &forceReadOnly,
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

	isAdminMCPEditUnchanged := func(endpoint string, allowPrivateIP bool, authType protocol.MCPAuthType, headerName, secret string, headers map[string]string, forceReadOnly bool) bool {
		if mcpEditBaseline == nil {
			return false
		}
		b := mcpEditBaseline
		baseAuth := b.AuthType
		if baseAuth == "" {
			baseAuth = protocol.MCPAuthNone
		}
		if strings.TrimSpace(b.EndpointURL) != endpoint || b.AllowPrivateIP != allowPrivateIP || baseAuth != authType || b.ForceReadOnly != forceReadOnly {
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

	testSavedSharedMCP := func(srv protocol.MCPServerDTO) {
		if testingAdminMCPs.Peek()[srv.ID] {
			return
		}
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		pageErr.Set("")
		setTestingAdminMCP(srv.ID, true)
		go func(serverID, serverName string) {
			resp, err := sh.App.AdminTestMCPServer(sessCtx, serverID)
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || currentAccountID() != startUID {
					return
				}
				setTestingAdminMCP(serverID, false)
				if err != nil {
					pageNotice.Set("")
					pageErr.Set(formatAdminAPIError(err))
					return
				}
				if !resp.OK {
					pageNotice.Set("")
					msg := strings.TrimSpace(resp.Message)
					if msg == "" {
						msg = tr(sh, "admin_conn.mcp_test_failed_default")
					}
					pageErr.Set(msg)
					return
				}
				pageErr.Set("")
				pageNotice.Set(trf(sh, "admin_conn.mcp_test_ok_named", serverName, resp.ToolCount))
			})
		}(srv.ID, srv.Name)
	}

	submitSharedMCP := func() {
		if mcpSavingSig.Peek() || mcpTestingSig.Peek() {
			return
		}
		name, desc, endpoint, allowPriv, authType, headerName, secret, headers, forceRO, valErr := buildAdminMCPForm()
		if valErr != "" {
			mcpErrSig.Set(valErr)
			return
		}
		isEdit := mcpModalMode.Peek() == "edit" && mcpEditID.Peek() != ""
		targetID := mcpEditID.Peek()
		mcpModalGen++
		gen := mcpModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		mcpErrSig.Set("")
		mcpSavingSig.Set(true)
		go func() {
			saved, err := saveOrUpdateAdminMCP(sessCtx, isEdit, targetID, name, desc, endpoint, allowPriv, authType, headerName, secret, headers, forceRO)
			var (
				testResp protocol.TestMCPServerResponse
				testErr  error
			)
			if err == nil && saved.ID != "" {
				// Run persistent server test so discovered tools are stored and stale last_error (e.g. legacy SSE migration notice) is cleared.
				testResp, testErr = sh.App.AdminTestMCPServer(sessCtx, saved.ID)
			}
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || mcpModalGen != gen || currentAccountID() != startUID {
					return
				}
				mcpSavingSig.Set(false)
				if err != nil {
					mcpErrSig.Set(formatAdminAPIError(err))
					return
				}
				mcpModalOpen.Set(false)
				if testErr != nil {
					pageNotice.Set(tr(sh, "admin_conn.shared_saved"))
					pageErr.Set(trf(sh, "admin_conn.shared_test_incomplete", formatAdminAPIError(testErr)))
					return
				}
				if !testResp.OK {
					pageNotice.Set(tr(sh, "admin_conn.shared_saved"))
					msg := strings.TrimSpace(testResp.Message)
					if msg == "" {
						msg = tr(sh, "admin_conn.shared_test_failed")
					}
					pageErr.Set(msg)
					return
				}
				pageErr.Set("")
				pageNotice.Set(trf(sh, "admin_conn.shared_saved_tools", testResp.ToolCount))
			})
		}()
	}

	testSharedMCP := func() {
		if mcpSavingSig.Peek() || mcpTestingSig.Peek() {
			return
		}
		name, _, endpoint, allowPriv, authType, headerName, secret, headers, forceRO, valErr := buildAdminMCPForm()
		if valErr != "" {
			mcpErrSig.Set(valErr)
			return
		}
		isEdit := mcpModalMode.Peek() == "edit" && mcpEditID.Peek() != ""
		targetID := ""
		if isEdit {
			targetID = mcpEditID.Peek()
		}
		useSavedTest := isEdit && isAdminMCPEditUnchanged(endpoint, allowPriv, authType, headerName, secret, headers, forceRO)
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
			ForceReadOnly:  forceRO,
		}
		mcpModalGen++
		gen := mcpModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		mcpErrSig.Set("")
		mcpTestOKSig.Set("")
		mcpTestingSig.Set(true)
		go func() {
			var (
				resp    protocol.TestMCPServerResponse
				testErr error
			)
			if useSavedTest {
				resp, testErr = sh.App.AdminTestMCPServer(sessCtx, targetID)
			} else {
				resp, testErr = sh.App.AdminTestMCPServerConfig(sessCtx, req)
			}
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || mcpModalGen != gen || currentAccountID() != startUID {
					return
				}
				mcpTestingSig.Set(false)
				if testErr != nil {
					mcpErrSig.Set(formatAdminAPIError(testErr))
					return
				}
				if !resp.OK {
					msg := strings.TrimSpace(resp.Message)
					if msg == "" {
						msg = tr(sh, "admin_conn.mcp_test_failed_default")
					}
					mcpErrSig.Set(msg)
					return
				}
				mcpErrSig.Set("")
				mcpTestOKSig.Set(trf(sh, "admin_conn.mcp_test_summary", resp.ToolCount, resp.ReadOnlyCount, resp.WriteCount))
			})
		}()
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Text(func() string { return trLive(sh, "admin_conn.page_title") }).Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.Show(func() bool { return pageErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), pageErr)
		})
		ui.Show(func() bool { return pageNotice.Get() != "" }, func() {
			flatInlineNoticeSig(emeraldBadgeTextColor(), emeraldBadgeBgColor(), pageNotice)
		})

		// Group 1: OAuth 连接器
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				sectionHeader(tr(sh, "admin_conn.sec_oauth"), func() {
					primaryActionBtn(sh, tr(sh, "admin_conn.add_oauth_btn"), nil, openCreateOAuthApp)
				})
			})
			insetGroup(func() {
				ui.Dynamic(func() {
					_ = activeUILang(sh)
					apps := sh.App.AdminOAuthApps.Get()
					if len(apps) == 0 {
						ui.Box().Style(s.Width(s.Fill), s.Padding(20, 16), s.Align(s.Center)).Children(func() {
							ui.Text(tr(sh, "admin_conn.oauth_empty")).Style(
								s.FontSize(12.5),
								s.TextColor(s.Palette.TextMuted),
								s.LineHeight(1.5),
							)
						})
						return
					}
					for i, item := range apps {
						if i > 0 {
							insetGroupDivider()
						}
						app := item
						rowSwitch := ui.NewSignal(app.IsEnabled)
						swInit := false
						swReverting := false
						swInFlight := false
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
							if swInFlight {
								swReverting = true
								rowSwitch.Set(prev)
								return
							}
							swInFlight = true
							startUID := currentAccountID()
							sessCtx := sh.App.SessionContext()
							go func(a protocol.AdminOAuthConnectorAppDTO, next bool) {
								en := next
								_, err := sh.App.AdminUpdateOAuthApp(sessCtx, a.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
									Name:                a.Name,
									Description:         a.Description,
									Icon:                a.Icon,
									Color:               a.Color,
									MCPEndpointURL:      a.MCPEndpointURL,
									AllowPrivateIP:      a.AllowPrivateIP,
									ConfigMode:          a.ConfigMode,
									ManualClientID:      a.ManualClientID,
									ManualAuthEndpoint:  a.ManualAuthEndpoint,
									ManualTokenEndpoint: a.ManualTokenEndpoint,
									ManualScopes:        a.ManualScopes,
									ForceReadOnly:       a.ForceReadOnly,
									IsEnabled:           &en,
								})
								sh.App.RunOnUI(func() {
									if !tabAlive.Load() || currentAccountID() != startUID {
										return
									}
									swInFlight = false
									if err != nil {
										swReverting = true
										rowSwitch.Set(!next)
										pageErr.Set(formatAdminAPIError(err))
									}
								})
							}(app, on)
						})

						subText := strings.TrimSpace(app.Description)
						if subText == "" {
							subText = truncateText(app.MCPEndpointURL, 48)
						}
						if app.ConnectedUserCount > 0 {
							if subText != "" {
								subText = trf(sh, "admin_conn.authorized_users_sub", subText, app.ConnectedUserCount)
							} else {
								subText = trf(sh, "admin_conn.authorized_users", app.ConnectedUserCount)
							}
						}

						ui.Row().Style(
							s.Width(s.Fill),
							s.MinHeight(62),
							s.Padding(12, 16),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(12),
						).Children(func() {
							ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(12)).Children(func() {
								renderConnectorAppIcon(sh, app.ID, app.Name, app.IconURL, 32, 8)
								ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
									ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
										ui.Text(app.Name).Style(
											s.FontSize(14),
											s.FontWeight(s.Semibold),
											s.TextColor(s.Palette.Text),
											s.SingleLine(true),
										)
										if app.ForceReadOnly {
											statusPill(tr(sh, "admin_conn.badge_readonly"), mutedBadgeTextColor(), mutedBadgeBgColor())
										}
										if app.AllowPrivateIP {
											statusPill(tr(sh, "admin_conn.badge_private"), mutedBadgeTextColor(), mutedBadgeBgColor())
										}
									})
									if subText != "" {
										ui.Text(subText).Style(
											s.FontSize(12),
											s.TextColor(s.Palette.TextMuted),
											s.LineHeight(1.4),
											tnumAttr(),
										)
									}
								})
							})
							ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
								fairySwitch(rowSwitch, "").Label(trf(sh, "admin_conn.enable_a11y", app.Name))
								ghostActionBtn(sh, tr(sh, "common.edit"), func() { openEditOAuthApp(app) })
								textLinkBtn(tr(sh, "common.delete"), s.Palette.Danger, func() {
									cp := app
									deleteOAuthTarget.Set(&cp)
									deleteOAuthOpen.Set(true)
								})
							})
						})
					}
				})
			})
		})

		// Group 2: 共享 MCP
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				sectionHeader(tr(sh, "admin_conn.sec_shared"), func() {
					primaryActionBtn(sh, tr(sh, "admin_conn.add_shared_btn"), nil, openCreateSharedMCP)
				})
			})
			insetGroup(func() {
				ui.Dynamic(func() {
					_ = activeUILang(sh)
					servers := sh.App.AdminMCPServers.Get()
					if len(servers) == 0 {
						ui.Box().Style(s.Width(s.Fill), s.Padding(20, 16), s.Align(s.Center)).Children(func() {
							ui.Text(tr(sh, "admin_conn.shared_empty")).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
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
						swInFlight := false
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
							if swInFlight {
								swReverting = true
								rowSwitch.Set(prev)
								return
							}
							swInFlight = true
							startUID := currentAccountID()
							sessCtx := sh.App.SessionContext()
							go func(id string, next bool) {
								_, err := sh.App.AdminUpdateMCPServer(sessCtx, id, protocol.UpdateMCPServerRequest{
									IsEnabled: &next,
								})
								sh.App.RunOnUI(func() {
									if !tabAlive.Load() || currentAccountID() != startUID {
										return
									}
									swInFlight = false
									if err != nil {
										swReverting = true
										rowSwitch.Set(!next)
										pageErr.Set(formatAdminAPIError(err))
									}
								})
							}(srv.ID, on)
						})

						legacySSEDisabled := !srv.IsEnabled && model.IsLegacySSEMigrationNotice(srv.LastError)
						dotCol := s.Palette.Success
						if legacySSEDisabled {
							dotCol = s.Palette.Warning
						} else if !srv.IsEnabled {
							dotCol = textTertiaryColor()
						} else if strings.TrimSpace(srv.LastError) != "" {
							dotCol = s.Palette.Warning
						}
						syncLabel := tr(sh, "admin_conn.sync_never")
						if srv.LastSyncedAt != nil && !srv.LastSyncedAt.IsZero() {
							syncLabel = trf(sh, "admin_conn.sync_last", formatRelativeTime(*srv.LastSyncedAt))
						}
						metaLine := trCount(sh, srv.ToolCount, "admin_conn.shared_meta_one", "admin_conn.shared_meta", srv.ToolCount, syncLabel)

						ui.Row().Style(
							s.Width(s.Fill),
							s.MinHeight(62),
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
										ui.Text(srv.Name).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
										if srv.ForceReadOnly {
											statusPill(tr(sh, "admin_conn.badge_readonly"), mutedBadgeTextColor(), mutedBadgeBgColor())
										}
										if srv.AllowPrivateIP {
											statusPill(tr(sh, "admin_conn.badge_private"), mutedBadgeTextColor(), mutedBadgeBgColor())
										}
									})
									ui.Text(metaLine).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), tnumAttr())
									if legacySSEDisabled {
										ui.Text(model.LegacySSEMigrationDefaultNoticeText()).Style(
											s.FontSize(11.5),
											s.TextColor(reauthBadgeTextColor()),
											s.LineHeight(1.4),
										)
									}
								})
							})
							ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
								fairySwitch(rowSwitch, "").Label(trf(sh, "admin_conn.enable_a11y", srv.Name))
								ui.ButtonBase().
									Label(trf(sh, "admin_conn.test_a11y", srv.Name)).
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
										return testingAdminMCPs.Get()[srv.ID]
									}).
									OnClick(func() {
										testSavedSharedMCP(srv)
									}).
									Children(func() {
										ui.Text(func() string {
											if testingAdminMCPs.Get()[srv.ID] {
												return trLive(sh, "common.testing")
											}
											return trLive(sh, "common.test")
										}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
									})
								ghostActionBtn(sh, tr(sh, "common.edit"), func() { openEditSharedMCP(srv) })
								textLinkBtn(tr(sh, "common.delete"), s.Palette.Danger, func() {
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
		ui.Dynamic(func() {
			_ = activeUILang(sh)
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader(tr(sh, "admin_conn.sec_policy"), nil)
				insetGroup(func() {
					insetRow(tr(sh, "admin_conn.policy_allow"), "", false, func() {
						fairySwitch(policyAllowSig, "").Label(tr(sh, "admin_conn.policy_allow"))
					})
					insetRow(tr(sh, "admin_conn.policy_max"), "", false, func() {
						inp := fairyTextInput(policyMaxSig).Placeholder("1–50").Label(tr(sh, "admin_conn.policy_max")).Style(s.Width(100), tnumAttr())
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
					primaryActionBtn(sh, tr(sh, "admin_conn.policy_save_btn"), policySavingSig, func() {
						if policySavingSig.Peek() {
							return
						}
						policyErrSig.Set("")
						policySavedSig.Set("")
						maxPerUser, err := strconv.Atoi(strings.TrimSpace(policyMaxSig.Peek()))
						if err != nil || maxPerUser < 1 || maxPerUser > 50 {
							policyErrSig.Set(tr(sh, "admin_conn.policy_err_range"))
							return
						}
						req := protocol.PersonalMCPPolicyDTO{
							AllowPersonalMCP: policyAllowSig.Peek(),
							MaxPerUser:       maxPerUser,
						}
						policyGen++
						gen := policyGen
						startUID := currentAccountID()
						sessCtx := sh.App.SessionContext()
						policySavingSig.Set(true)
						go func() {
							_, err := sh.App.AdminUpdatePersonalMCPPolicy(sessCtx, req)
							sh.App.RunOnUI(func() {
								if !tabAlive.Load() || policyGen != gen || currentAccountID() != startUID {
									return
								}
								policySavingSig.Set(false)
								if err != nil {
									policyErrSig.Set(trf(sh, "admin_conn.policy_save_failed", formatAdminAPIError(err)))
									return
								}
								policySavedSig.Set(tr(sh, "admin_conn.policy_saved"))
							})
						}()
					})
				})
			})
		})
	})

	// Dynamic OAuth Connector App Add / Edit Modal (V6.1 LG 560px)
	oauthActionBusy := func() bool {
		return oauthSavingSig.Get() || oauthTestingSig.Get()
	}
	fairyModal(sh, ModalSpec{
		Open:       oauthModalOpen,
		Size:       ModalSizeLG,
		Scrollable: true,
		Saving:     oauthSavingSig,
		A11yLabel:  trFn(sh, "admin_conn.oauth_modal_a11y"),
		Title: func() string {
			if oauthModalMode.Get() == "edit" {
				return trLive(sh, "admin_conn.oauth_modal_edit")
			}
			return trLive(sh, "admin_conn.oauth_modal_create")
		},
		Body: func(_ ui.Element) {
			focusedOnce := false
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				// Block 1: Basic Info
				ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					modalSectionCaption(tr(sh, "admin_conn.sec_basic_info"))
					ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
						// V6.2 App Icon Upload Row (48x48 r11 live preview + choose/replace + clear, zero dirty writes on Cancel)
						ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
							ui.Text(tr(sh, "admin_conn.field_app_icon")).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(modalLabelColor()))
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(14), s.Padding(4, 0)).Children(func() {
								ui.Dynamic(func() {
									_ = oauthPendingIconVer.Get()
									appID := oauthEditID.Get()
									appName := oauthNameSig.Get()
									existingURL := oauthExistingIconURLSig.Get()
									rem := oauthPendingIconRemove.Get()
									renderConnectorAppIconPreview(sh, appID, appName, existingURL, pendingIconBmp, rem, 48, 11)
								})
								ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(6)).Children(func() {
									ui.Dynamic(func() {
										_ = activeUILang(sh)
										_ = oauthPendingIconVer.Get()
										hasIcon := (len(pendingIconBytes) > 0 && !oauthPendingIconRemove.Get()) ||
											(strings.TrimSpace(oauthExistingIconURLSig.Get()) != "" && !oauthPendingIconRemove.Get())
										pickLabel := tr(sh, "admin_conn.btn_pick_image")
										if hasIcon {
											pickLabel = tr(sh, "admin_conn.btn_replace_image")
										}
										ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
											ghostActionBtnDisabled(sh, pickLabel, nil, oauthSavingSig, pickOAuthAppIcon)
											if hasIcon {
												ghostActionBtnDisabled(sh, tr(sh, "common.clear"), nil, oauthSavingSig, func() {
													pendingIconBytes = nil
													pendingIconContentType = ""
													pendingIconBmp = nil
													oauthPendingIconRemove.Set(true)
													oauthIconErrSig.Set("")
													oauthPendingIconVer.Set(oauthPendingIconVer.Peek() + 1)
												})
											}
										})
									})
									ui.Text(tr(sh, "admin_conn.icon_hint")).Style(
										s.FontSize(11.5),
										s.TextColor(textTertiaryColor()),
									)
									ui.Show(func() bool { return oauthIconErrSig.Get() != "" }, func() {
										ui.Text(oauthIconErrSig).Style(
											s.FontSize(12),
											s.TextColor(s.Palette.Danger),
											s.LineHeight(1.4),
										)
									})
								})
							})
						})

						ui.Field(tr(sh, "admin_conn.field_name"), func() {
							inp := fairyTextInput(oauthNameSig).
								Placeholder(tr(sh, "admin_conn.field_name_ph")).
								Label(tr(sh, "admin_conn.field_name_a11y")).
								Style(s.Width(s.Fill))
							if !focusedOnce {
								focusedOnce = true
								inp.Focus()
							}
						})
						ui.Field(tr(sh, "admin_conn.field_desc"), func() {
							fairyTextInput(oauthDescSig).
								Placeholder(tr(sh, "admin_conn.field_desc_ph")).
								Label(tr(sh, "admin_conn.field_desc_a11y")).
								Style(s.Width(s.Fill))
						})
					})
				})

				// Block 2: Service Endpoint & Redirect URI
				ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
					modalSectionCaption(tr(sh, "admin_conn.sec_endpoint"))
					modalWell(func() {
						renderEndpointWithPrivateIPField(
							sh,
							oauthEndpointSig,
							oauthAllowPrivSig,
							tr(sh, "admin_conn.oauth_endpoint_a11y"),
							tr(sh, "admin_conn.oauth_allow_priv_a11y"),
						)

						// Unified fixed Redirect URI copy box (0.5dip well, monospace URL, in-place green copy button)
						ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
							ui.Text(tr(sh, "admin_conn.field_redirect_uri")).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(modalLabelColor()))
							ui.Row().Style(
								s.Width(s.Fill),
								s.Padding(8, 10),
								s.Radius(8),
								s.Background(elevatedSurfaceColor()),
								s.BorderWidth(0.5),
								s.BorderColor(modalWellBorderColor()),
								s.Align(s.Center),
								s.Justify(s.SpaceBetween),
								s.Gap(8),
							).Children(func() {
								ui.Text(oauthCallbackSig).Selectable().Style(
									s.Grow(1),
									s.MinWidth(0),
									s.Font("monospace"),
									s.FontSize(11.5),
									s.TextColor(s.Palette.Text),
								)
								modalCopyButton(sh, tr(sh, "admin_conn.btn_copy_once"), func() string {
									return oauthCallbackSig.Peek()
								}, false)
							})
						})
					})
				})

				// Block 3: OAuth Authorization Config
				ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					modalSectionCaption(tr(sh, "admin_conn.sec_auth_cfg"))
					ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
						ui.Segmented(oauthModeIdxSig, tr(sh, "admin_conn.mode_auto"), tr(sh, "admin_conn.mode_manual")).
							Label(tr(sh, "admin_conn.mode_a11y")).
							Style(s.Width(s.Fill))

						ui.Dynamic(func() {
							_ = activeUILang(sh)
							hasSec := oauthHasSecretSig.Get()
							secPlaceholder := tr(sh, "admin_conn.secret_opt_ph")
							if hasSec {
								secPlaceholder = tr(sh, "admin_conn.secret_saved_ph")
							}
							if oauthModeIdxSig.Get() == 0 {
								// Auto discovery mode + collapsible pre-registered Client ID / Secret
								ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
									ui.ButtonBase().
										Label(tr(sh, "admin_conn.prereg_toggle_a11y")).
										Style(
											s.Padding(2, 0),
											s.Align(s.Center),
											s.Justify(s.Start),
										).
										OnClick(func() {
											oauthAutoPreRegOpen.Set(!oauthAutoPreRegOpen.Peek())
										}).
										Children(func() {
											ui.Text(func() string {
												if oauthAutoPreRegOpen.Get() {
													return trLive(sh, "admin_conn.prereg_collapse")
												}
												return trLive(sh, "admin_conn.prereg_expand")
											}).Style(
												s.FontSize(12),
												s.FontWeight(s.Medium),
												s.TextColor(s.Palette.Accent),
											)
										})

									ui.Show(oauthAutoPreRegOpen, func() {
										modalWell(func() {
											ui.Field(tr(sh, "admin_conn.field_client_id_opt"), func() {
												fairyTextInput(oauthClientIDSig).
													Placeholder(tr(sh, "admin_conn.field_client_id_opt_ph")).
													Label(tr(sh, "admin_conn.field_client_id_pre")).
													Style(s.Width(s.Fill))
											})
											ui.Field(tr(sh, "admin_conn.field_secret_opt"), func() {
												fairyTextInput(oauthSecretSig).
													Password(true).
													Placeholder(secPlaceholder).
													Label(tr(sh, "admin_conn.field_secret_pre")).
													Style(s.Width(s.Fill))
											})
										})
									})
								})
								return
							}

							// Manual mode (5 fields)
							modalWell(func() {
								ui.Field(tr(sh, "admin_conn.field_auth_url"), func() {
									fairyTextInput(oauthManualAuthSig).
										Placeholder("https://provider.example.com/oauth/authorize").
										Label(tr(sh, "admin_conn.field_auth_url_a11y")).
										Style(s.Width(s.Fill))
								})
								ui.Field(tr(sh, "admin_conn.field_token_url"), func() {
									fairyTextInput(oauthManualTokenSig).
										Placeholder("https://provider.example.com/oauth/token").
										Label(tr(sh, "admin_conn.field_token_url_a11y")).
										Style(s.Width(s.Fill))
								})
								ui.Field("Client ID", func() {
									fairyTextInput(oauthClientIDSig).
										Placeholder(tr(sh, "admin_conn.field_client_id_man_ph")).
										Label(tr(sh, "admin_conn.field_client_id_man")).
										Style(s.Width(s.Fill))
								})
								ui.Field("Client Secret", func() {
									fairyTextInput(oauthSecretSig).
										Password(true).
										Placeholder(secPlaceholder).
										Label(tr(sh, "admin_conn.field_secret_man")).
										Style(s.Width(s.Fill))
								})
								ui.Field(tr(sh, "admin_conn.field_scopes"), func() {
									fairyTextInput(oauthManualScopesSig).
										Placeholder(tr(sh, "admin_conn.field_scopes_ph")).
										Label(tr(sh, "admin_conn.field_scopes_a11y")).
										Style(s.Width(s.Fill))
								})
							})
						})
					})
				})

				// Block 4: Switches
				ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					modalSectionCaption(tr(sh, "admin_conn.sec_access"))
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12), s.Padding(2, 0)).Children(func() {
						ui.Text(tr(sh, "admin_conn.mark_readonly_app")).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
						fairySwitch(oauthForceReadOnlySig, "").Label(tr(sh, "admin_conn.mark_readonly_app"))
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12), s.Padding(2, 0)).Children(func() {
						ui.Text(tr(sh, "admin_conn.enable_sitewide")).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
						fairySwitch(oauthEnabledSig, "").Label(tr(sh, "admin_conn.enable_sitewide"))
					})
				})
			})
		},
		Banners: func() {
			ui.Show(oauthTestingSig, func() {
				ui.Text(func() string { return trLive(sh, "admin_conn.testing_auth_cfg") }).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			})
			ui.Show(func() bool { return oauthTestOKSig.Get() != "" }, func() {
				flatInlineNoticeSig(emeraldBadgeTextColor(), emeraldBadgeBgColor(), oauthTestOKSig)
			})
			ui.Show(func() bool { return oauthErrSig.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), oauthErrSig)
			})
		},
		FooterLeft: func() {
			ghostActionBtnDisabled(sh, tr(sh, "admin_conn.btn_test_cfg"), func() string {
				if oauthTestingSig.Get() {
					return trLive(sh, "common.testing")
				}
				return trLive(sh, "admin_conn.btn_test_cfg")
			}, oauthActionBusy, testOAuthApp)
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, tr(sh, "common.cancel"), func() string { return trLive(sh, "common.cancel") }, oauthSavingSig, func() { oauthModalOpen.Set(false) })
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, tr(sh, "common.save"), func() string {
				if oauthSavingSig.Get() {
					return trLive(sh, "common.saving")
				}
				return trLive(sh, "common.save")
			}, oauthActionBusy, submitOAuthApp)
		},
	})

	// Delete OAuth Connector App cascade-disconnect destructive confirmation (C-11)
	fairyAlert(sh, AlertSpec{
		Open:     deleteOAuthOpen,
		Severity: AlertDestructive,
		Icon:     svgTrash,
		Title: func() string {
			if t := deleteOAuthTarget.Get(); t != nil {
				return trfLive(sh, "admin_conn.del_oauth_title_named", t.Name)
			}
			return trLive(sh, "admin_conn.del_oauth_title")
		},
		Message:        func() string { return trLive(sh, "admin_conn.del_oauth_msg") },
		CancelLabelFn:  func() string { return trLive(sh, "common.cancel") },
		PrimaryLabelFn: func() string { return trLive(sh, "admin_conn.del_oauth_btn") },
		OnPrimary: func() {
			t := deleteOAuthTarget.Peek()
			if t == nil {
				return
			}
			startUID := currentAccountID()
			sessCtx := sh.App.SessionContext()
			go func(id, name string) {
				err := sh.App.AdminDeleteOAuthApp(sessCtx, id)
				sh.App.RunOnUI(func() {
					if !tabAlive.Load() || currentAccountID() != startUID {
						return
					}
					if err != nil {
						pageErr.Set(formatAdminAPIError(err))
						return
					}
					pageErr.Set("")
					pageNotice.Set(trf(sh, "admin_conn.del_oauth_done", name))
				})
			}(t.ID, t.Name)
		},
	})

	// Shared Remote MCP Add / Edit Modal (V6.1 MD 480px, Streamable HTTP only + allow_private_ip)
	mcpActionBusy := func() bool {
		return mcpSavingSig.Get() || mcpTestingSig.Get()
	}
	fairyModal(sh, ModalSpec{
		Open:       mcpModalOpen,
		Size:       ModalSizeMD,
		Scrollable: true,
		Saving:     mcpSavingSig,
		A11yLabel:  trFn(sh, "admin_conn.shared_modal_a11y"),
		Title: func() string {
			if mcpModalMode.Get() == "edit" {
				return trLive(sh, "admin_conn.shared_modal_edit")
			}
			return trLive(sh, "admin_conn.shared_modal_create")
		},
		Body: func(_ ui.Element) {
			focusedOnce := false
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				ui.Field(tr(sh, "admin_conn.field_display_name"), func() {
					inp := fairyTextInput(mcpNameSig).Placeholder(tr(sh, "mcp.field_name_ph")).Label(tr(sh, "admin_conn.field_display_name")).Style(s.Width(s.Fill))
					if !focusedOnce {
						focusedOnce = true
						inp.Focus()
					}
				})
				ui.Field(tr(sh, "admin_conn.field_desc"), func() {
					fairyTextInput(mcpDescSig).Placeholder(tr(sh, "admin_conn.field_shared_desc_ph")).Label(tr(sh, "admin_conn.field_desc")).Style(s.Width(s.Fill))
				})

				renderEndpointWithPrivateIPField(
					sh,
					mcpEndpointSig,
					mcpAllowPrivSig,
					tr(sh, "admin_conn.shared_endpoint_a11y"),
					tr(sh, "admin_conn.shared_allow_priv_a11y"),
				)

				ui.Field(tr(sh, "mcp.field_auth_type"), func() {
					ui.SelectNamed(mcpAuthTypeSig, []string{
						string(protocol.MCPAuthNone),
						string(protocol.MCPAuthBearer),
						string(protocol.MCPAuthAPIKey),
						string(protocol.MCPAuthCustomHeaders),
					}, func(v string) string {
						return mcpAuthTypeLabel(protocol.MCPAuthType(v))
					}).Label(tr(sh, "admin_conn.shared_auth_a11y")).Style(s.Width(s.Fill))
				})

				ui.Dynamic(func() {
					_ = activeUILang(sh)
					at := protocol.MCPAuthType(mcpAuthTypeSig.Get())
					hasSec := mcpEditHasSecret.Get()
					ph := tr(sh, "admin_conn.shared_cred_ph")
					if hasSec {
						ph = tr(sh, "admin_conn.secret_saved_ph")
					}
					switch at {
					case protocol.MCPAuthBearer:
						ui.Field("Bearer Token", func() {
							fairyTextInput(mcpAuthSecretSig).Password(true).Placeholder(ph).Label(tr(sh, "admin_conn.shared_bearer_a11y")).Style(s.Width(s.Fill))
						})
					case protocol.MCPAuthAPIKey:
						ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
							ui.Field(tr(sh, "mcp.field_header_name"), func() {
								fairyTextInput(mcpAuthHeaderSig).Placeholder("X-API-Key").Label(tr(sh, "admin_conn.shared_header_a11y")).Style(s.Width(s.Fill))
							})
							ui.Field("API Key", func() {
								fairyTextInput(mcpAuthSecretSig).Password(true).Placeholder(ph).Label(tr(sh, "admin_conn.shared_apikey_a11y")).Style(s.Width(s.Fill))
							})
						})
					case protocol.MCPAuthCustomHeaders:
						ui.Field(tr(sh, "mcp.field_custom_headers"), func() {
							hph := "X-Team-ID: core"
							if hasSec {
								hph = tr(sh, "admin_conn.secret_saved_ph")
							}
							fairyTextArea(mcpCustomHeadersSig).Placeholder(hph).Label(tr(sh, "admin_conn.shared_custom_hdr_a11y")).Style(s.Width(s.Fill), s.Height(72))
						})
					}
				})

				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12), s.Padding(2, 0)).Children(func() {
					ui.Text(tr(sh, "admin_conn.mark_readonly_srv")).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
					fairySwitch(mcpForceReadOnlySig, "").Label(tr(sh, "admin_conn.mark_readonly_srv"))
				})
			})
		},
		Banners: func() {
			ui.Show(func() bool { return mcpTestOKSig.Get() != "" }, func() {
				flatInlineNoticeSig(emeraldBadgeTextColor(), emeraldBadgeBgColor(), mcpTestOKSig)
			})
			ui.Show(func() bool { return mcpErrSig.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), mcpErrSig)
			})
		},
		FooterLeft: func() {
			ghostActionBtnDisabled(sh, tr(sh, "mcp.test_btn"), func() string {
				if mcpTestingSig.Get() {
					return trLive(sh, "common.testing")
				}
				return trLive(sh, "mcp.test_btn")
			}, mcpActionBusy, testSharedMCP)
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, tr(sh, "common.cancel"), func() string { return trLive(sh, "common.cancel") }, mcpSavingSig, func() { mcpModalOpen.Set(false) })
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, tr(sh, "common.save"), func() string {
				if mcpSavingSig.Get() {
					return trLive(sh, "common.saving")
				}
				return trLive(sh, "common.save")
			}, mcpActionBusy, submitSharedMCP)
		},
	})

	// Delete Shared MCP destructive confirmation (C-13)
	fairyAlert(sh, AlertSpec{
		Open:     deleteSharedOpen,
		Severity: AlertDestructive,
		Icon:     svgTrash,
		Title: func() string {
			if t := deleteSharedTarget.Get(); t != nil {
				return trfLive(sh, "admin_conn.del_shared_title_named", t.Name)
			}
			return trLive(sh, "admin_conn.del_shared_title")
		},
		Message:        func() string { return trLive(sh, "admin_conn.del_shared_msg") },
		CancelLabelFn:  func() string { return trLive(sh, "common.cancel") },
		PrimaryLabelFn: func() string { return trLive(sh, "admin_conn.del_shared_btn") },
		OnPrimary: func() {
			t := deleteSharedTarget.Peek()
			if t == nil {
				return
			}
			startUID := currentAccountID()
			sessCtx := sh.App.SessionContext()
			go func(id, name string) {
				err := sh.App.AdminDeleteMCPServer(sessCtx, id)
				sh.App.RunOnUI(func() {
					if !tabAlive.Load() || currentAccountID() != startUID {
						return
					}
					if err != nil {
						pageErr.Set(formatAdminAPIError(err))
						return
					}
					pageErr.Set("")
					pageNotice.Set(trf(sh, "admin_conn.del_shared_done", name))
				})
			}(t.ID, t.Name)
		},
	})
}
