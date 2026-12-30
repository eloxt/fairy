package main

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

// mcpModalScope distinguishes Settings global personal connections vs Inspector bot-exclusive connections.
type mcpModalScope uint8

const (
	mcpModalScopeUser mcpModalScope = iota
	mcpModalScopeBot
)

// mcpModalConfig configures the shared 480px Streamable HTTP external connection modal.
type mcpModalConfig struct {
	Scope     mcpModalScope
	BotID     string // required when Scope == mcpModalScopeBot
	IsNested  bool
	OnSaved   func(notice string, testWarn string)
	OnDeleted func(serverName string)
	OnPageErr func(errMsg string)
}

// mcpModalController exposes openCreate / openEdit / close handles for the mounted modal.
type mcpModalController struct {
	OpenCreate func()
	OpenEdit   func(srv protocol.MCPServerDTO)
	Close      func()
}

func renderDeJargonizedEndpointField(
	endpointSig *ui.Signal[string],
	allowPrivSig *ui.Signal[bool],
	inputLabel string,
	checkboxLabel string,
) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			ui.Text(func() string {
				if allowPrivSig.Get() {
					return "服务地址（支持本地或内网 HTTP）"
				}
				return "服务地址（HTTPS）"
			}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(modalLabelColor()))

			inp := ui.TextInput(endpointSig).
				Placeholder(func() string {
					if allowPrivSig.Get() {
						return "http://127.0.0.1:8080/service 或 https://..."
					}
					return "https://example.com/service"
				}).
				Label(inputLabel)
			inp.Style(modalInputStyle())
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
					ui.Text("允许访问本地或内网地址").Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
					ui.Show(allowPrivSig, func() {
						ui.Text("允许连接本机、局域网或内网中的外部服务，且支持使用 http:// 地址").Style(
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

func mountSharedMCPModal(sh *ShellUI, cfg mcpModalConfig) mcpModalController {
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
	modalDeleting := ui.NewSignal(false)
	modalBusyGuard := ui.NewSignal(false)
	modalErr := ui.NewSignal("")
	modalTestOK := ui.NewSignal("")

	setModalSaving := func(v bool) {
		modalSaving.Set(v)
		modalBusyGuard.Set(v || modalDeleting.Peek())
	}
	setModalDeleting := func(v bool) {
		modalDeleting.Set(v)
		modalBusyGuard.Set(modalSaving.Peek() || v)
	}
	clearModalBusy := func() {
		modalSaving.Set(false)
		modalTesting.Set(false)
		modalDeleting.Set(false)
		modalBusyGuard.Set(false)
	}

	deleteConfirmOpen := ui.NewSignal(false)

	var connModalGen uint64
	var editBaseline *protocol.MCPServerDTO
	var alive atomic.Bool
	alive.Store(true)

	isBotScope := cfg.Scope == mcpModalScopeBot
	nounLabel := "自定义连接"
	createTitle := "添加自定义连接"
	editTitle := "编辑自定义连接"
	dialogA11yLabel := "自定义连接"
	if isBotScope {
		nounLabel = "专属外部连接"
		createTitle = "添加专属外部连接"
		editTitle = "编辑专属外部连接"
		dialogA11yLabel = "专属外部连接"
	}

	currentAccountID := func() string {
		if u := sh.App.CurrentUser.Peek(); u != nil {
			return u.ID
		}
		return ""
	}

	ui.OnCleanup(func() {
		alive.Store(false)
		connModalGen++
	})

	closeModal := func() {
		connModalGen++
		editBaseline = nil
		clearModalBusy()
		deleteConfirmOpen.Set(false)
		modalOpen.Set(false)
		modalErr.Set("")
		modalTestOK.Set("")
		authSecretSig.Set("")
		customHeadersSig.Set("")
	}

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
		closeModal()
	})

	gateWatchInit := false
	ui.Watch(sh.App.Gate.Get, func(g, _ model.AuthGate) {
		if !gateWatchInit {
			gateWatchInit = true
			return
		}
		if g != model.GateReady {
			closeModal()
		}
	})

	modalWatchInit := false
	ui.Watch(modalOpen.Get, func(open, prev bool) {
		if !modalWatchInit {
			modalWatchInit = true
			return
		}
		if !open && prev {
			if modalSaving.Peek() || modalDeleting.Peek() {
				return
			}
			connModalGen++
			clearModalBusy()
			modalErr.Set("")
			modalTestOK.Set("")
			authSecretSig.Set("")
			customHeadersSig.Set("")
		}
	})

	openCreate := func() {
		connModalGen++
		editBaseline = nil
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
		clearModalBusy()
		modalErr.Set("")
		modalTestOK.Set("")
		modalOpen.Set(true)
	}

	openEdit := func(srv protocol.MCPServerDTO) {
		connModalGen++
		cp := srv
		editBaseline = &cp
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
		clearModalBusy()
		modalErr.Set("")
		modalTestOK.Set("")
		modalOpen.Set(true)
	}

	buildPayload := func() (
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

	isEditUnchanged := func(endpoint string, allowPrivateIP bool, authType protocol.MCPAuthType, headerName, secret string, headers map[string]string) bool {
		if editBaseline == nil {
			return false
		}
		b := editBaseline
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

	saveOrUpdate := func(ctx context.Context, isEdit bool, targetID string, name, endpoint string, allowPrivateIP bool, authType protocol.MCPAuthType, headerName, secret string, headers map[string]string) (protocol.MCPServerDTO, error) {
		transport := protocol.MCPTransportStreamableHTTP
		if !isEdit || targetID == "" {
			req := protocol.CreateMCPServerRequest{
				Name:           name,
				EndpointURL:    endpoint,
				Transport:      transport,
				AllowPrivateIP: allowPrivateIP,
				AuthType:       authType,
				AuthHeaderName: headerName,
				AuthSecret:     secret,
				CustomHeaders:  headers,
			}
			if isBotScope {
				return sh.App.CreateBotMCPServer(ctx, cfg.BotID, req)
			}
			return sh.App.CreateUserMCPServer(ctx, req)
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
		if isBotScope {
			return sh.App.UpdateBotMCPServer(ctx, cfg.BotID, targetID, req)
		}
		return sh.App.UpdateUserMCPServer(ctx, targetID, req)
	}

	submitForm := func() {
		if modalSaving.Peek() || modalTesting.Peek() || modalDeleting.Peek() {
			return
		}
		if sh.App.OfflineMode.Peek() {
			modalErr.Set("当前处于离线状态，无法保存连接")
			return
		}
		name, endpoint, allowPriv, authType, headerName, secret, headers, valErr := buildPayload()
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
		setModalSaving(true)
		go func() {
			saved, err := saveOrUpdate(sessCtx, isEdit, targetID, name, endpoint, allowPriv, authType, headerName, secret, headers)
			var (
				testResp protocol.TestMCPServerResponse
				testErr  error
			)
			if err == nil && saved.ID != "" {
				if isBotScope {
					testResp, testErr = sh.App.TestBotMCPServer(sessCtx, cfg.BotID, saved.ID)
				} else {
					testResp, testErr = sh.App.TestUserMCPServer(sessCtx, saved.ID)
				}
			}
			sh.App.RunOnUI(func() {
				if !alive.Load() || connModalGen != gen || currentAccountID() != startUID {
					return
				}
				setModalSaving(false)
				if err != nil {
					modalErr.Set(formatAdminAPIError(err))
					return
				}
				modalOpen.Set(false)
				if cfg.OnSaved != nil {
					if testErr != nil {
						cfg.OnSaved(nounLabel+"已保存", "连接测试未完成："+formatAdminAPIError(testErr))
					} else if !testResp.OK {
						msg := strings.TrimSpace(testResp.Message)
						if msg == "" {
							msg = "连接测试未通过，请检查服务地址与凭据"
						}
						cfg.OnSaved(nounLabel+"已保存", msg)
					} else {
						cfg.OnSaved(fmt.Sprintf("%s已保存，已发现 %d 项能力", nounLabel, testResp.ToolCount), "")
					}
				}
			})
		}()
	}

	testConnection := func() {
		if modalSaving.Peek() || modalTesting.Peek() || modalDeleting.Peek() {
			return
		}
		if sh.App.OfflineMode.Peek() {
			modalErr.Set("当前处于离线状态，无法测试连接")
			return
		}
		name, endpoint, allowPriv, authType, headerName, secret, headers, valErr := buildPayload()
		if valErr != "" {
			modalErr.Set(valErr)
			return
		}
		isEdit := modalMode.Peek() == "edit" && editingID.Peek() != ""
		targetID := ""
		if isEdit {
			targetID = editingID.Peek()
		}
		useSavedTest := isEdit && isEditUnchanged(endpoint, allowPriv, authType, headerName, secret, headers)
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
			if isBotScope {
				if useSavedTest {
					testResp, testErr = sh.App.TestBotMCPServer(sessCtx, cfg.BotID, targetID)
				} else {
					testResp, testErr = sh.App.TestBotMCPServerConfig(sessCtx, cfg.BotID, req)
				}
			} else {
				if useSavedTest {
					testResp, testErr = sh.App.TestUserMCPServer(sessCtx, targetID)
				} else {
					testResp, testErr = sh.App.TestUserMCPServerConfig(sessCtx, req)
				}
			}
			sh.App.RunOnUI(func() {
				if !alive.Load() || connModalGen != gen || currentAccountID() != startUID {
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

	// Shared V6.1 MD (480px) Add / Edit External Connection Modal
	actionBusy := func() bool {
		return sh.App.OfflineMode.Get() || modalSaving.Get() || modalTesting.Get() || modalDeleting.Get()
	}
	fairyModal(sh, ModalSpec{
		Open:       modalOpen,
		Size:       ModalSizeMD,
		Scrollable: true,
		Saving:     modalBusyGuard,
		IsNested:   cfg.IsNested,
		A11yLabel:  dialogA11yLabel,
		Title: func() string {
			if modalMode.Get() == "edit" {
				return editTitle
			}
			return createTitle
		},
		Body: func(_ ui.Element) {
			modalField("连接名称", func() {
				inp := ui.TextInput(nameSig).Placeholder("例如：公司知识库").Label("连接名称").Style(modalInputStyle())
				inp.Focus()
			})

			renderDeJargonizedEndpointField(
				endpointSig,
				allowPrivSig,
				"服务地址",
				"允许访问本地或内网地址",
			)

			modalField("认证方式", func() {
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
					modalField("Bearer Token", func() {
						ui.TextInput(authSecretSig).Password(true).Placeholder(secPlaceholder).Label("Bearer Token").Style(modalInputStyle())
					})
				case protocol.MCPAuthAPIKey:
					ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
						modalField("Header 名称", func() {
							ui.TextInput(authHeaderSig).Placeholder("X-API-Key").Label("Header 名称").Style(modalInputStyle())
						})
						modalField("API Key", func() {
							ui.TextInput(authSecretSig).Password(true).Placeholder(secPlaceholder).Label("API Key").Style(modalInputStyle())
						})
					})
				case protocol.MCPAuthCustomHeaders:
					modalField("自定义请求头（每行 Header: Value）", func() {
						ph := "X-Workspace-ID: team-1"
						if hasSec {
							ph = "已加密保存（留空保持不变）"
						}
						fairyTextArea(customHeadersSig).Placeholder(ph).Label("自定义请求头").Style(s.Width(s.Fill), s.Height(76))
					})
				}
			})
		},
		Banners: func() {
			ui.Show(func() bool { return modalTestOK.Get() != "" }, func() {
				flatInlineNoticeSig(emeraldBadgeTextColor(), emeraldBadgeBgColor(), modalTestOK)
			})
			ui.Show(func() bool { return modalErr.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), modalErr)
			})
		},
		FooterLeft: func() {
			if isBotScope {
				ui.Show(func() bool { return modalMode.Get() == "edit" && editingID.Get() != "" }, func() {
					delBtn := textLinkBtn("删除", s.Palette.Danger, func() {
						if sh.App.OfflineMode.Peek() || modalSaving.Peek() || modalDeleting.Peek() {
							return
						}
						deleteConfirmOpen.Set(true)
					})
					delBtn.Label("删除专属外部连接").Disabled(func() bool {
						return sh.App.OfflineMode.Get() || modalSaving.Get() || modalDeleting.Get()
					})
				})
			}
			ghostActionBtnDisabled(sh, "测试连接", func() string {
				if modalTesting.Get() {
					return "测试中…"
				}
				return "测试连接"
			}, actionBusy, testConnection)
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, "取消", nil, func() bool {
				return modalSaving.Get() || modalDeleting.Get()
			}, func() {
				if modalBusyGuard.Peek() {
					return
				}
				modalOpen.Set(false)
			})
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, "保存", func() string {
				if modalSaving.Get() {
					return "保存中…"
				}
				return "保存"
			}, actionBusy, submitForm)
		},
	})

	// Nested destructive confirmation Alert (used by bot-scope modal edit footer)
	if isBotScope {
		fairyAlert(sh, AlertSpec{
			Open:     deleteConfirmOpen,
			Severity: AlertDestructive,
			Icon:     svgTrash,
			IsNested: true,
			Title: func() string {
				if n := strings.TrimSpace(nameSig.Get()); n != "" {
					return "删除专属外部连接「" + n + "」？"
				}
				return "删除专属外部连接？"
			},
			Message:      "删除后将清除该连接配置及认证凭据，且该助手无法再使用其能力。",
			CancelLabel:  "取消",
			PrimaryLabel: "删除连接",
			OnPrimary: func() {
				id := editingID.Peek()
				name := strings.TrimSpace(nameSig.Peek())
				if id == "" {
					return
				}
				connModalGen++
				gen := connModalGen
				startUID := currentAccountID()
				sessCtx := sh.App.SessionContext()
				setModalDeleting(true)
				go func(serverID, serverName string) {
					err := sh.App.DeleteBotMCPServer(sessCtx, cfg.BotID, serverID)
					sh.App.RunOnUI(func() {
						if !alive.Load() || connModalGen != gen || currentAccountID() != startUID {
							return
						}
						setModalDeleting(false)
						if err != nil {
							modalErr.Set(formatAdminAPIError(err))
							return
						}
						modalOpen.Set(false)
						if cfg.OnDeleted != nil {
							cfg.OnDeleted(serverName)
						}
					})
				}(id, name)
			},
		})
	}

	return mcpModalController{
		OpenCreate: openCreate,
		OpenEdit:   openEdit,
		Close:      closeModal,
	}
}
