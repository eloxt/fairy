package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

const embeddingSwitchWarningText = "切换向量模型可能影响已有历史记忆与对话的向量检索匹配度"

func renderAdminView(sh *ShellUI) {
	// Strict double RBAC guard inside the view itself
	u := sh.App.CurrentUser.Get()
	if u == nil || !u.Role.IsAdmin() {
		renderMainSurface(sh, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(12),
			).Children(func() {
				ui.Text("无权限访问管理后台").Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Danger))
				ghostActionBtn(sh, "返回对话", func() { sh.ActiveRoute.Set(RouteChat) })
			})
		})
		return
	}

	ctx := ui.Current()
	isMac := sh.IsMacOS()

	ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		// Left 204px Docked Admin Navigation Rail (hides Bot list!)
		ui.Column().Style(
			s.Width(204),
			s.NoShrink(true),
			s.Height(s.Fill),
		).Children(func() {
			if isMac {
				ui.Row().Style(s.Dynamic(func() s.Attr {
					left := float32(78)
					if ctx != nil {
						if tb := ctx.TitleBar().Get(); tb.Left > 0 {
							left = tb.Left + 10
						}
					}
					return s.Of(s.Width(s.Fill), s.Height(48), s.NoShrink(true), s.Padding(0, 12, 0, left))
				})).DragWindow()
			} else {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Height(42),
					s.NoShrink(true),
					s.Padding(0, 14),
					s.Align(s.Center),
				).Children(func() {
					ui.Text("管理后台").Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				})
			}

			ui.Column().Style(s.Width(s.Fill), s.Padding(4, 8), s.Gap(2)).Children(func() {
				ui.ButtonBase().
					Label("返回").
					Style(
						s.Width(s.Fill),
						s.Padding(7, 10),
						s.Radius(sh.ControlRadius()),
						s.Align(s.Center),
						s.Gap(6),
						s.MarginBottom(8),
						s.Hover(s.Background(s.Palette.SurfaceHover)),
					).
					OnClick(func() { sh.ActiveRoute.Set(RouteChat) }).
					Children(func() {
						renderIcon(sh, "chevron.left", svgChevronLeft, 13, s.Palette.Accent)
						ui.Text("返回").Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
					})

				ui.Dynamic(func() {
					active := sh.AdminTab.Get()
					pending := pendingUserCount(sh.App.AdminUsers.Get())
					renderNavSidebarItem(sh, "模型", active == AdminTabModels, 0, func() {
						sh.AdminTab.Set(AdminTabModels)
					})
					renderNavSidebarItem(sh, "用户", active == AdminTabUsers, pending, func() {
						sh.AdminTab.Set(AdminTabUsers)
					})
					renderNavSidebarItem(sh, "系统", active == AdminTabSystem, 0, func() {
						sh.AdminTab.Set(AdminTabSystem)
					})
					renderNavSidebarItem(sh, "全站用量", active == AdminTabUsage, 0, func() {
						sh.AdminTab.Set(AdminTabUsage)
					})
				})
			})
		})

		// Right Flush Content Surface
		renderMainSurface(sh, func() {
			ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Box().Style(s.Width(s.Fill), s.Padding(26, 34)).Children(func() {
					ui.Box().Style(s.Width(s.Fill), s.MaxWidth(760)).Children(func() {
						ui.Dynamic(func() {
							switch sh.AdminTab.Get() {
							case AdminTabUsers:
								renderAdminUsersTab(sh)
							case AdminTabSystem:
								renderAdminSettingsTab(sh)
							case AdminTabUsage:
								renderAdminUsageTab(sh)
							default:
								renderAdminModelsTab(sh)
							}
						})
					})
				})
			})
		})
	})
}

func renderAdminModelsTab(sh *ShellUI) {
	// --- Section 1: Chat Models state ---
	addOpen := ui.NewSignal(false)
	provider := ui.NewSignal(string(protocol.ProviderAnthropic))
	providerModelID := ui.NewSignal("")
	displayName := ui.NewSignal("")
	baseURL := ui.NewSignal("")
	apiKeyRef := ui.NewSignal("")
	ctxWindow := ui.NewSignal("200000")
	maxOut := ui.NewSignal("4096")
	pIn := ui.NewSignal("3000000")
	pCW := ui.NewSignal("3750000")
	pCR := ui.NewSignal("300000")
	pOut := ui.NewSignal("15000000")
	supportsTools := ui.NewSignal(true)
	supportsCaching := ui.NewSignal(true)
	isDefault := ui.NewSignal(false)
	isEnabled := ui.NewSignal(true)
	addErr := ui.NewSignal("")

	editOpen := ui.NewSignal(false)
	editingID := ui.NewSignal("")
	editDisplayName := ui.NewSignal("")
	editProviderModelID := ui.NewSignal("")
	editAPIKeyRef := ui.NewSignal("")
	editBaseURL := ui.NewSignal("")
	editCtxWindow := ui.NewSignal("200000")
	editMaxOut := ui.NewSignal("4096")
	editPIn := ui.NewSignal("0")
	editPCW := ui.NewSignal("0")
	editPCR := ui.NewSignal("0")
	editPOut := ui.NewSignal("0")
	editSupportsTools := ui.NewSignal(true)
	editSupportsCaching := ui.NewSignal(true)
	editIsDefault := ui.NewSignal(false)
	editIsEnabled := ui.NewSignal(true)
	editErr := ui.NewSignal("")

	deleteConfirmOpen := ui.NewSignal(false)
	pendingDeleteModel := ui.NewSignalFunc[*protocol.AdminModelDTO](nil, nil)

	errMsg := ui.NewSignal("")

	// --- Section 2: Global Embedding Config state ---
	embProvider := ui.NewSignal(string(protocol.ProviderOpenAICompat))
	embBaseURL := ui.NewSignal("")
	embModelID := ui.NewSignal("")
	embDisplayName := ui.NewSignal("")
	embAPIKey := ui.NewSignal("")
	embDimensions := ui.NewSignal("1536")
	embPriceInput := ui.NewSignal("130000")
	embEnabled := ui.NewSignal(false)
	embErr := ui.NewSignal("")
	embSavedNote := ui.NewSignal("")
	embSwitchConfirmOpen := ui.NewSignal(false)

	applyEmbeddingConfig := func(cfg *model.AdminEmbeddingConfigDTO) {
		if cfg == nil {
			return
		}
		if strings.TrimSpace(cfg.Provider) != "" {
			embProvider.Set(cfg.Provider)
		}
		embBaseURL.Set(cfg.BaseURL)
		embModelID.Set(cfg.ProviderModelID)
		embDisplayName.Set(cfg.DisplayName)
		embAPIKey.Set("")
		if cfg.Dimensions > 0 {
			embDimensions.Set(strconv.Itoa(cfg.Dimensions))
		}
		embPriceInput.Set(strconv.FormatInt(cfg.PriceInputMicros, 10))
		embEnabled.Set(cfg.Enabled)
	}
	applyEmbeddingConfig(sh.App.AdminEmbeddingConfig.Peek())
	ui.Watch(func() *model.AdminEmbeddingConfigDTO { return sh.App.AdminEmbeddingConfig.Get() }, func(cfg, _ *model.AdminEmbeddingConfigDTO) {
		applyEmbeddingConfig(cfg)
	})

	isEmbeddingSwitched := func(readReactive bool) bool {
		var orig *model.AdminEmbeddingConfigDTO
		var curProv, curMod string
		if readReactive {
			orig = sh.App.AdminEmbeddingConfig.Get()
			curProv = strings.TrimSpace(embProvider.Get())
			curMod = strings.TrimSpace(embModelID.Get())
		} else {
			orig = sh.App.AdminEmbeddingConfig.Peek()
			curProv = strings.TrimSpace(embProvider.Peek())
			curMod = strings.TrimSpace(embModelID.Peek())
		}
		if orig == nil {
			return false
		}
		origProv := strings.TrimSpace(orig.Provider)
		origMod := strings.TrimSpace(orig.ProviderModelID)
		if origProv == "" && origMod == "" {
			return false
		}
		return (origProv != "" && curProv != origProv) || (origMod != "" && curMod != origMod)
	}

	commitEmbeddingSave := func(wasSwitched bool) {
		dims, _ := strconv.Atoi(strings.TrimSpace(embDimensions.Peek()))
		priceIn, _ := strconv.ParseInt(strings.TrimSpace(embPriceInput.Peek()), 10, 64)
		req := model.UpdateAdminEmbeddingConfigRequest{
			Provider:         strings.TrimSpace(embProvider.Peek()),
			BaseURL:          strings.TrimSpace(embBaseURL.Peek()),
			ProviderModelID:  strings.TrimSpace(embModelID.Peek()),
			DisplayName:      strings.TrimSpace(embDisplayName.Peek()),
			APIKey:           strings.TrimSpace(embAPIKey.Peek()),
			Dimensions:       dims,
			PriceInputMicros: priceIn,
			Enabled:          embEnabled.Peek(),
		}
		embErr.Set("")
		embSavedNote.Set("")
		go func() {
			_, err := sh.App.SaveAdminEmbeddingConfig(context.Background(), req)
			sh.App.RunOnUI(func() {
				if err != nil {
					embErr.Set("保存失败：" + err.Error())
					return
				}
				embAPIKey.Set("")
				if wasSwitched {
					embSavedNote.Set("向量检索模型配置已更新（" + embeddingSwitchWarningText + "）")
				} else {
					embSavedNote.Set("向量检索模型配置已保存")
				}
			})
		}()
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(22)).Children(func() {
		// Top row: H1 + Add Chat Model button
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("模型").Style(s.FontSize(18), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			primaryActionBtn(sh, "添加对话模型", nil, func() {
				addErr.Set("")
				addOpen.Set(true)
			})
		})

		// ===== Section 1: Chat Models Hairline Table (strictly excludes Embedding, ZERO cards!) =====
		ui.Column().Style(
			s.Width(s.Fill),
			s.PaddingBottom(22),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
			s.Gap(8),
		).Children(func() {
			flatSectionHead("对话模型", nil)

			ui.Show(func() bool { return errMsg.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), errMsg)
			})

			ui.Dynamic(func() {
				rawModels := sh.App.AdminModels.Get()
				var models []protocol.AdminModelDTO
				for _, m := range rawModels {
					if m.Provider == protocol.ProviderEmbedding {
						continue
					}
					models = append(models, m)
				}
				if len(models) == 0 {
					ui.Text("尚未配置对话模型").Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()), s.Padding(8, 0))
					return
				}

				// Table header
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(6, 0, 8, 0),
					s.BorderWidth(0, 0, 1, 0),
					s.BorderColor(s.Palette.Border),
					s.Gap(10),
				).Children(func() {
					ui.Text("名称").Style(s.Grow(1), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()))
					ui.Text("供应商").Style(s.Width(96), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()))
					ui.Text("输入 / 输出（1M）").Style(s.Width(136), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
					ui.Box().Style(s.Width(132))
				})

				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					for idx, item := range models {
						m := item
						bw := s.BorderWidth(0, 0, 1, 0)
						if idx == len(models)-1 {
							bw = s.BorderWidth(0)
						}
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(11, 0),
							bw,
							s.BorderColor(s.Palette.Border),
							s.Align(s.Center),
							s.Gap(10),
						).Children(func() {
							// Name + quiet metadata (default 7px accent dot; ZERO "已启用" badge!)
							ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
									if m.IsDefault {
										statusDot(s.Palette.Accent).Label("默认模型")
									}
									ui.Text(m.DisplayName).Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), s.SingleLine(true))
									if !m.IsEnabled {
										ui.Text("已禁用").Style(s.FontSize(11), s.TextColor(s.Palette.Danger))
									}
								})
								sub := m.ProviderModelID
								if m.IsDefault {
									sub = "默认 · " + sub
								}
								if strings.TrimSpace(m.APIKeyRef) != "" {
									sub += " · " + m.APIKeyRef
								}
								ui.Text(sub).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), s.SingleLine(true))
							})

							ui.Text(providerLabel(m.Provider)).Style(
								s.Width(96), s.FontSize(12.5), s.TextColor(s.Palette.TextMuted), s.NoShrink(true),
							)

							ui.Textf("%s / %s", formatUSDMicros(m.PriceInputMicros), formatUSDMicros(m.PriceOutputMicros)).Style(
								s.Width(136), s.FontSize(12.5), s.TextAlign(s.End), s.TextColor(s.Palette.Text), tnumAttr(), s.NoShrink(true),
							)

							ui.Row().Style(s.Width(132), s.Align(s.Center), s.Justify(s.End), s.Gap(6), s.NoShrink(true)).Children(func() {
								textLinkBtn("编辑", s.Palette.Accent, func() {
									editingID.Set(m.ID)
									editDisplayName.Set(m.DisplayName)
									editProviderModelID.Set(m.ProviderModelID)
									editAPIKeyRef.Set(m.APIKeyRef)
									if m.BaseURL != nil {
										editBaseURL.Set(*m.BaseURL)
									} else {
										editBaseURL.Set("")
									}
									editCtxWindow.Set(strconv.Itoa(m.ContextWindow))
									editMaxOut.Set(strconv.Itoa(m.MaxOutputTokens))
									editPIn.Set(strconv.FormatInt(m.PriceInputMicros, 10))
									editPCW.Set(strconv.FormatInt(m.PriceCacheWriteMicros, 10))
									editPCR.Set(strconv.FormatInt(m.PriceCacheReadMicros, 10))
									editPOut.Set(strconv.FormatInt(m.PriceOutputMicros, 10))
									editSupportsTools.Set(m.SupportsTools)
									editSupportsCaching.Set(m.SupportsCaching)
									editIsDefault.Set(m.IsDefault)
									editIsEnabled.Set(m.IsEnabled)
									editErr.Set("")
									editOpen.Set(true)
								})
								if !m.IsDefault {
									textLinkBtn("设默认", s.Palette.Accent, func() {
										t := true
										go func() {
											if _, err := sh.App.Client.AdminUpdateModel(context.Background(), m.ID, protocol.UpdateModelRequest{IsDefault: &t}); err != nil {
												sh.App.RunOnUI(func() { errMsg.Set(err.Error()) })
												return
											}
											_ = sh.App.LoadAdminAll(context.Background())
										}()
									})
								}
								toggleTxt := "禁用"
								if !m.IsEnabled {
									toggleTxt = "启用"
								}
								textLinkBtn(toggleTxt, textTertiaryColor(), func() {
									next := !m.IsEnabled
									go func() {
										if _, err := sh.App.Client.AdminUpdateModel(context.Background(), m.ID, protocol.UpdateModelRequest{IsEnabled: &next}); err != nil {
											sh.App.RunOnUI(func() { errMsg.Set(err.Error()) })
											return
										}
										_ = sh.App.LoadAdminAll(context.Background())
									}()
								})
								textLinkBtn("删除", s.Palette.Danger, func() {
									cp := m
									pendingDeleteModel.Set(&cp)
									deleteConfirmOpen.Set(true)
								})
							})
						})
					}
				})
			})
		})

		// ===== Section 2: Global Embedding Model Config (Flat hairline section, ZERO cards!) =====
		ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
			flatSectionHead("全局向量检索模型（Embedding）", func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Text("启用").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
					ui.Switch(embEnabled, "").Label("启用全局向量检索模型")
				})
			})

			ui.Row().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Field("服务商", func() {
						ui.SelectNamed(embProvider, []string{
							string(protocol.ProviderOpenAICompat),
							string(protocol.ProviderGemini),
						}, func(v string) string {
							return providerLabel(protocol.ModelProvider(v))
						}).Style(s.Width(s.Fill))
					})
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Field("向量模型名", func() {
						ui.TextInput(embModelID).Placeholder("text-embedding-3-small").Style(s.Width(s.Fill))
					})
				})
			})

			ui.Row().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Field("展示名称", func() {
						ui.TextInput(embDisplayName).Placeholder("OpenAI Embedding 3 Small").Style(s.Width(s.Fill))
					})
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Field("Base URL", func() {
						ui.TextInput(embBaseURL).Placeholder("https://api.openai.com/v1").Style(s.Width(s.Fill))
					})
				})
			})

			ui.Field("API Key", func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.TextInput(embAPIKey).Password(true).Placeholder("留空保持原密钥不变").Style(s.Width(s.Fill))
					ui.Dynamic(func() {
						cfg := sh.App.AdminEmbeddingConfig.Get()
						if cfg != nil && cfg.HasAPIKey && cfg.APIKeyMasked != "" {
							ui.Textf("当前密钥：%s（留空不修改）", cfg.APIKeyMasked).Style(
								s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr(),
							)
						}
					})
				})
			})

			ui.Row().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Field("向量维度", func() {
						ui.TextInput(embDimensions).Placeholder("1536").Style(s.Width(s.Fill), tnumAttr())
					})
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Field("输入单价（μ$/1M）", func() {
						ui.TextInput(embPriceInput).Placeholder("130000").Style(s.Width(s.Fill), tnumAttr())
					})
				})
			})

			// Live warning when admin changes existing provider or model name
			ui.Show(func() bool { return isEmbeddingSwitched(true) }, func() {
				flatInlineNotice(s.Palette.Warning, warnSoftColor(), embeddingSwitchWarningText)
			})

			ui.Show(func() bool { return embErr.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), embErr)
			})
			ui.Show(func() bool { return embSavedNote.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Success, subtleFillColor(), embSavedNote)
			})

			ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
				primaryActionBtn(sh, "保存向量模型配置", nil, func() {
					if isEmbeddingSwitched(false) {
						embSwitchConfirmOpen.Set(true)
						return
					}
					commitEmbeddingSave(false)
				})
			})
		})
	})

	// Delete Chat Model Confirmation Dialog
	platformAlertDialog(
		sh,
		deleteConfirmOpen,
		"删除对话模型？",
		"删除后该模型将从可用列表移除。确认继续删除吗？",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "确认删除",
			Destructive: true,
			OnClick: func() {
				m := pendingDeleteModel.Peek()
				if m == nil {
					return
				}
				go func(id string) {
					if err := sh.App.Client.AdminDeleteModel(context.Background(), id); err != nil {
						sh.App.RunOnUI(func() { errMsg.Set(err.Error()) })
						return
					}
					_ = sh.App.LoadAdminAll(context.Background())
				}(m.ID)
			},
		},
	)

	// Confirm AlertDialog when switching an existing embedding provider/model
	platformAlertDialog(
		sh,
		embSwitchConfirmOpen,
		"确认切换全局向量检索模型？",
		embeddingSwitchWarningText+"。确认继续保存新配置吗？",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label: "确认保存",
			OnClick: func() {
				commitEmbeddingSave(true)
			},
		},
	)

	// Add Chat Model Dialog (ScrollView wrapped to prevent clipping at 620px height!)
	ui.Dialog(addOpen, func(el ui.Element) {
		el.Style(s.Width(520), s.MaxHeight(560), s.Padding(20), s.Gap(12))
		ui.Text("添加对话模型").Style(s.FontSize(16), s.FontWeight(s.Semibold))
		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(420)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(10), s.Padding(2, 0)).Children(func() {
				ui.Form(func() {
					ui.Field("供应商", func() {
						ui.SelectNamed(provider, []string{
							string(protocol.ProviderAnthropic),
							string(protocol.ProviderOpenAICompat),
							string(protocol.ProviderGemini),
						}, func(v string) string {
							return providerLabel(protocol.ModelProvider(v))
						}).Style(s.Width(s.Fill))
					})
					ui.Field("展示名称", func() {
						ui.TextInput(displayName).Placeholder("例如：Claude Sonnet 4").Style(s.Width(s.Fill))
					})
					ui.Field("模型 ID", func() {
						ui.TextInput(providerModelID).Placeholder("例如：claude-sonnet-4-20250514").Style(s.Width(s.Fill))
					})
					ui.Field("API Key Ref", func() {
						ui.TextInput(apiKeyRef).Placeholder("环境变量名，如 ANTHROPIC_API_KEY").Style(s.Width(s.Fill))
					})
					ui.Field("Base URL", func() {
						ui.TextInput(baseURL).Placeholder("自定义 Base URL（选填）").Style(s.Width(s.Fill))
					})
					ui.Field("上下文窗口", func() {
						ui.TextInput(ctxWindow).Style(s.Width(s.Fill), tnumAttr())
					})
					ui.Field("最大输出", func() {
						ui.TextInput(maxOut).Style(s.Width(s.Fill), tnumAttr())
					})
					ui.Field("输入单价 (μ$/1M)", func() {
						ui.TextInput(pIn).Style(s.Width(s.Fill), tnumAttr())
					})
					ui.Field("缓存写入 (μ$/1M)", func() {
						ui.TextInput(pCW).Style(s.Width(s.Fill), tnumAttr())
					})
					ui.Field("缓存读取 (μ$/1M)", func() {
						ui.TextInput(pCR).Style(s.Width(s.Fill), tnumAttr())
					})
					ui.Field("输出单价 (μ$/1M)", func() {
						ui.TextInput(pOut).Style(s.Width(s.Fill), tnumAttr())
					})
				})

				kvRow("支持工具调用", func() { ui.Switch(supportsTools, "") })
				kvRow("支持缓存", func() { ui.Switch(supportsCaching, "") })
				kvRow("设为默认模型", func() { ui.Switch(isDefault, "") })
				kvRow("立即启用", func() { ui.Switch(isEnabled, "") })

				ui.Show(func() bool { return addErr.Get() != "" }, func() {
					flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), addErr)
				})
			})
		})

		dialogFooter(sh,
			func() { ghostActionBtn(sh, "取消", func() { addOpen.Set(false) }) },
			func() {
				primaryActionBtn(sh, "创建模型", nil, func() {
					cw, _ := strconv.Atoi(strings.TrimSpace(ctxWindow.Peek()))
					mo, _ := strconv.Atoi(strings.TrimSpace(maxOut.Peek()))
					inM, _ := strconv.ParseInt(strings.TrimSpace(pIn.Peek()), 10, 64)
					cwM, _ := strconv.ParseInt(strings.TrimSpace(pCW.Peek()), 10, 64)
					crM, _ := strconv.ParseInt(strings.TrimSpace(pCR.Peek()), 10, 64)
					outM, _ := strconv.ParseInt(strings.TrimSpace(pOut.Peek()), 10, 64)
					var bURL *string
					if u := strings.TrimSpace(baseURL.Peek()); u != "" {
						bURL = &u
					}
					req := protocol.CreateModelRequest{
						Provider:              protocol.ModelProvider(provider.Peek()),
						ProviderModelID:       strings.TrimSpace(providerModelID.Peek()),
						BaseURL:               bURL,
						APIKeyRef:             strings.TrimSpace(apiKeyRef.Peek()),
						DisplayName:           strings.TrimSpace(displayName.Peek()),
						SupportsTools:         supportsTools.Peek(),
						SupportsCaching:       supportsCaching.Peek(),
						ContextWindow:         cw,
						MaxOutputTokens:       mo,
						PriceInputMicros:      inM,
						PriceCacheWriteMicros: cwM,
						PriceCacheReadMicros:  crM,
						PriceOutputMicros:     outM,
						IsDefault:             isDefault.Peek(),
						IsEnabled:             isEnabled.Peek(),
					}
					go func() {
						if _, err := sh.App.Client.AdminCreateModel(context.Background(), req); err != nil {
							sh.App.RunOnUI(func() { addErr.Set(err.Error()) })
							return
						}
						_ = sh.App.LoadAdminAll(context.Background())
						sh.App.RunOnUI(func() {
							addErr.Set("")
							addOpen.Set(false)
						})
					}()
				})
			},
		)
	})

	// Edit Existing Chat Model Dialog (PATCH /v1/admin/models/{id}, wrapped in ScrollView!)
	ui.Dialog(editOpen, func(el ui.Element) {
		el.Style(s.Width(520), s.MaxHeight(560), s.Padding(20), s.Gap(12))
		ui.Text("编辑对话模型").Style(s.FontSize(16), s.FontWeight(s.Semibold))
		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(420)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(10), s.Padding(2, 0)).Children(func() {
				ui.Form(func() {
					ui.Field("展示名称", func() {
						ui.TextInput(editDisplayName).Style(s.Width(s.Fill))
					})
					ui.Field("模型 ID", func() {
						ui.TextInput(editProviderModelID).Style(s.Width(s.Fill))
					})
					ui.Field("API Key Ref", func() {
						ui.TextInput(editAPIKeyRef).Style(s.Width(s.Fill))
					})
					ui.Field("Base URL", func() {
						ui.TextInput(editBaseURL).Placeholder("选填").Style(s.Width(s.Fill))
					})
					ui.Field("上下文窗口", func() {
						ui.TextInput(editCtxWindow).Style(s.Width(s.Fill), tnumAttr())
					})
					ui.Field("最大输出", func() {
						ui.TextInput(editMaxOut).Style(s.Width(s.Fill), tnumAttr())
					})
					ui.Field("输入单价 (μ$/1M)", func() {
						ui.TextInput(editPIn).Style(s.Width(s.Fill), tnumAttr())
					})
					ui.Field("缓存写入 (μ$/1M)", func() {
						ui.TextInput(editPCW).Style(s.Width(s.Fill), tnumAttr())
					})
					ui.Field("缓存读取 (μ$/1M)", func() {
						ui.TextInput(editPCR).Style(s.Width(s.Fill), tnumAttr())
					})
					ui.Field("输出单价 (μ$/1M)", func() {
						ui.TextInput(editPOut).Style(s.Width(s.Fill), tnumAttr())
					})
				})

				kvRow("支持工具调用", func() { ui.Switch(editSupportsTools, "") })
				kvRow("支持缓存", func() { ui.Switch(editSupportsCaching, "") })
				kvRow("设为默认模型", func() { ui.Switch(editIsDefault, "") })
				kvRow("启用模型", func() { ui.Switch(editIsEnabled, "") })

				ui.Show(func() bool { return editErr.Get() != "" }, func() {
					flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), editErr)
				})
			})
		})

		dialogFooter(sh,
			func() { ghostActionBtn(sh, "取消", func() { editOpen.Set(false) }) },
			func() {
				primaryActionBtn(sh, "保存模型修改", nil, func() {
					mid := editingID.Peek()
					if mid == "" {
						return
					}
					dn := strings.TrimSpace(editDisplayName.Peek())
					pmID := strings.TrimSpace(editProviderModelID.Peek())
					akRef := strings.TrimSpace(editAPIKeyRef.Peek())
					bURL := strings.TrimSpace(editBaseURL.Peek())
					cw, _ := strconv.Atoi(strings.TrimSpace(editCtxWindow.Peek()))
					mo, _ := strconv.Atoi(strings.TrimSpace(editMaxOut.Peek()))
					inM, _ := strconv.ParseInt(strings.TrimSpace(editPIn.Peek()), 10, 64)
					cwM, _ := strconv.ParseInt(strings.TrimSpace(editPCW.Peek()), 10, 64)
					crM, _ := strconv.ParseInt(strings.TrimSpace(editPCR.Peek()), 10, 64)
					outM, _ := strconv.ParseInt(strings.TrimSpace(editPOut.Peek()), 10, 64)
					tools := editSupportsTools.Peek()
					caching := editSupportsCaching.Peek()
					def := editIsDefault.Peek()
					en := editIsEnabled.Peek()

					req := protocol.UpdateModelRequest{
						DisplayName:           &dn,
						ProviderModelID:       &pmID,
						APIKeyRef:             &akRef,
						BaseURL:               &bURL,
						SupportsTools:         &tools,
						SupportsCaching:       &caching,
						ContextWindow:         &cw,
						MaxOutputTokens:       &mo,
						PriceInputMicros:      &inM,
						PriceCacheWriteMicros: &cwM,
						PriceCacheReadMicros:  &crM,
						PriceOutputMicros:     &outM,
						IsDefault:             &def,
						IsEnabled:             &en,
					}
					go func() {
						if _, err := sh.App.Client.AdminUpdateModel(context.Background(), mid, req); err != nil {
							sh.App.RunOnUI(func() { editErr.Set(err.Error()) })
							return
						}
						_ = sh.App.LoadAdminAll(context.Background())
						sh.App.RunOnUI(func() {
							editErr.Set("")
							editOpen.Set(false)
						})
					}()
				})
			},
		)
	})
}

func renderAdminUsersTab(sh *ShellUI) {
	statusIdx := ui.NewSignal(0) // 0=全部, 1=待审核, 2=已激活, 3=已停用, 4=已拒绝
	resetCodeBanner := ui.NewSignal("")
	actionErr := ui.NewSignal("")

	rejectConfirmOpen := ui.NewSignal(false)
	disableConfirmOpen := ui.NewSignal(false)
	targetUser := ui.NewSignalFunc[*protocol.UserDTO](nil, nil)

	refreshUsers := func() {
		go func() { _ = sh.App.LoadAdminAll(context.Background()) }()
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		ui.Text("用户").Style(s.FontSize(18), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.Segmented(statusIdx, "全部", "待审核", "已激活", "已停用", "已拒绝").
			Label("用户状态筛选").
			Style(s.MaxWidth(420))

		ui.Show(func() bool { return resetCodeBanner.Get() != "" }, func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Background(subtleFillColor()),
				s.Radius(6),
				s.Padding(8, 12),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(8),
			).Children(func() {
				ui.Text(resetCodeBanner).Selectable().Style(s.FontSize(12), s.TextColor(s.Palette.Success), s.Grow(1))
				renderIconButton(sh, "关闭", "关闭", "xmark", svgClose, 12, false, func() {
					resetCodeBanner.Set("")
				})
			})
		})
		ui.Show(func() bool { return actionErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), actionErr)
		})

		ui.Dynamic(func() {
			users := sh.App.AdminUsers.Get()
			idx := statusIdx.Get()
			filterKeys := []string{"all", "pending", "active", "disabled", "rejected"}
			f := filterKeys[0]
			if idx >= 0 && idx < len(filterKeys) {
				f = filterKeys[idx]
			}

			var list []protocol.UserDTO
			for _, u := range users {
				if f != "all" && string(u.Status) != f {
					continue
				}
				list = append(list, u)
			}
			if len(list) == 0 {
				ui.Text("当前筛选条件下暂无用户").Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()), s.Padding(12, 0))
				return
			}

			ui.Column().Style(
				s.Width(s.Fill),
				s.BorderWidth(1, 0, 0, 0),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				for i, item := range list {
					usr := item
					bw := s.BorderWidth(0, 0, 1, 0)
					if i == len(list)-1 {
						bw = s.BorderWidth(0)
					}
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(12, 0),
						bw,
						s.BorderColor(s.Palette.Border),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(12),
					).Children(func() {
						ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
								if usr.Status == protocol.UserStatusPending {
									statusDot(s.Palette.Warning).Label("待审核")
								}
								ui.Text(usr.Nickname).Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
								if usr.Role.IsAdmin() {
									ui.Text(roleLabel(usr.Role)).Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
								}
								// Exception states only (NO "已激活" decorative badge!)
								if usr.Status == protocol.UserStatusDisabled || usr.Status == protocol.UserStatusRejected {
									ui.Text(userStatusLabel(usr.Status)).Style(s.FontSize(11), s.TextColor(s.Palette.Danger))
								}
							})
							meta := usr.Email
							if strings.TrimSpace(usr.SignupNote) != "" {
								meta += " · 「" + usr.SignupNote + "」"
							}
							ui.Text(meta).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()), s.SingleLine(true))
						})

						ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
							switch usr.Status {
							case protocol.UserStatusPending:
								ghostActionBtn(sh, "拒绝", func() {
									cp := usr
									targetUser.Set(&cp)
									rejectConfirmOpen.Set(true)
								})
								primaryActionBtn(sh, "通过", nil, func() {
									go func() {
										if _, err := sh.App.Client.AdminApproveUser(context.Background(), usr.ID); err != nil {
											sh.App.RunOnUI(func() { actionErr.Set(err.Error()) })
											return
										}
										refreshUsers()
									}()
								})
							case protocol.UserStatusActive:
								ghostActionBtn(sh, "重置码", func() {
									go func() {
										resp, err := sh.App.Client.AdminGenerateResetCode(context.Background(), usr.ID)
										sh.App.RunOnUI(func() {
											if err != nil {
												actionErr.Set(err.Error())
												return
											}
											resetCodeBanner.Set(fmt.Sprintf("已为 %s 生成一次性重置码：%s（有效期至 %s）", usr.Email, resp.Code, formatShortTime(resp.ExpiresAt)))
										})
									}()
								})
								if usr.Role != protocol.RoleOwner {
									dangerSoftBtn(sh, "停用", func() {
										cp := usr
										targetUser.Set(&cp)
										disableConfirmOpen.Set(true)
									})
								}
							case protocol.UserStatusDisabled:
								primaryActionBtn(sh, "恢复启用", nil, func() {
									go func() {
										if _, err := sh.App.Client.AdminRestoreUser(context.Background(), usr.ID); err != nil {
											sh.App.RunOnUI(func() { actionErr.Set(err.Error()) })
											return
										}
										refreshUsers()
									}()
								})
							case protocol.UserStatusRejected:
								primaryActionBtn(sh, "恢复通过", nil, func() {
									go func() {
										if _, err := sh.App.Client.AdminRestoreUser(context.Background(), usr.ID); err != nil {
											sh.App.RunOnUI(func() { actionErr.Set(err.Error()) })
											return
										}
										refreshUsers()
									}()
								})
							}
						})
					})
				}
			})
		})
	})

	// Secondary confirmation for Rejecting a pending user
	platformAlertDialog(
		sh,
		rejectConfirmOpen,
		"拒绝该注册申请？",
		"拒绝后该用户将无法进入 Fairy，后续可在「已拒绝」列表中随时恢复通过。",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "确认拒绝",
			Destructive: true,
			OnClick: func() {
				u := targetUser.Peek()
				if u == nil {
					return
				}
				go func(id string) {
					if _, err := sh.App.Client.AdminRejectUser(context.Background(), id); err != nil {
						sh.App.RunOnUI(func() { actionErr.Set(err.Error()) })
						return
					}
					refreshUsers()
				}(u.ID)
			},
		},
	)

	// Secondary confirmation for Disabling an active user
	platformAlertDialog(
		sh,
		disableConfirmOpen,
		"停用该用户账号？",
		"停用后该用户将被立即登出并撤销令牌，停用期间无法登录或对话。",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "确认停用",
			Destructive: true,
			OnClick: func() {
				u := targetUser.Peek()
				if u == nil {
					return
				}
				go func(id string) {
					if _, err := sh.App.Client.AdminDisableUser(context.Background(), id); err != nil {
						sh.App.RunOnUI(func() { actionErr.Set(err.Error()) })
						return
					}
					refreshUsers()
				}(u.ID)
			},
		},
	)
}

func renderAdminSettingsTab(sh *ShellUI) {
	rateSig := ui.NewSignal("7.2")
	extractModelID := ui.NewSignal("")
	compactModelID := ui.NewSignal("")
	hotTokensSig := ui.NewSignal("2500")
	hotCountSig := ui.NewSignal("100")
	softRatioSig := ui.NewSignal("0.2")
	savedNote := ui.NewSignal("")

	applySettings := func(cfg *protocol.SystemSettingsDTO) {
		if cfg == nil {
			return
		}
		if cfg.USDToCNYRate > 0 {
			rateSig.Set(fmt.Sprintf("%.4f", cfg.USDToCNYRate))
		}
		if cfg.ExtractModelID != nil {
			extractModelID.Set(*cfg.ExtractModelID)
		} else {
			extractModelID.Set("")
		}
		if cfg.ContextCompactModelID != nil {
			compactModelID.Set(*cfg.ContextCompactModelID)
		} else {
			compactModelID.Set("")
		}
		if cfg.MemoryBudget.HotMaxTokens > 0 {
			hotTokensSig.Set(strconv.Itoa(cfg.MemoryBudget.HotMaxTokens))
		}
		if cfg.MemoryBudget.HotMaxCount > 0 {
			hotCountSig.Set(strconv.Itoa(cfg.MemoryBudget.HotMaxCount))
		}
		if cfg.MemoryBudget.SoftBufferRatio > 0 {
			softRatioSig.Set(fmt.Sprintf("%.2f", cfg.MemoryBudget.SoftBufferRatio))
		}
	}

	// Hydrate immediately on mount from already-loaded AdminSettings (P1-11c)
	applySettings(sh.App.AdminSettings.Peek())

	ui.Watch(func() *protocol.SystemSettingsDTO { return sh.App.AdminSettings.Get() }, func(cfg, _ *protocol.SystemSettingsDTO) {
		applySettings(cfg)
	})

	// Build chat model options from enabled chat models (excludes Embedding)
	buildModelSelect := func(sig *ui.Signal[string], label string) {
		ui.Dynamic(func() {
			ids := []string{""}
			idToName := map[string]string{"": "跟随平台默认"}
			seen := map[string]bool{"": true}
			for _, m := range sh.App.AdminModels.Get() {
				if m.IsEnabled && m.Provider != protocol.ProviderEmbedding && !seen[m.ID] {
					ids = append(ids, m.ID)
					idToName[m.ID] = m.DisplayName
					seen[m.ID] = true
				}
			}
			// Fallback to user-visible Models list if AdminModels wasn't loaded yet
			if len(ids) == 1 {
				for _, m := range sh.App.Models.Get() {
					if m.IsEnabled && m.Provider != protocol.ProviderEmbedding && !seen[m.ID] {
						ids = append(ids, m.ID)
						idToName[m.ID] = m.DisplayName
						seen[m.ID] = true
					}
				}
			}
			// Preserve an already-configured model ID even if currently disabled/unlisted
			if cur := sig.Get(); cur != "" && !seen[cur] {
				ids = append(ids, cur)
				idToName[cur] = cur
			}
			ui.SelectNamed(sig, ids, func(v string) string {
				if name, ok := idToName[v]; ok {
					return name
				}
				return "跟随平台默认"
			}).Label(label).Style(s.Width(250))
		})
	}

	ui.Column().Style(s.Width(s.Fill), s.MaxWidth(640), s.Gap(0)).Children(func() {
		ui.Text("系统").Style(s.FontSize(18), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), s.MarginBottom(16))

		hairlineDivider()

		kvRow("记忆提取模型", func() {
			buildModelSelect(extractModelID, "记忆提取模型")
		})
		kvRow("上下文压缩模型", func() {
			buildModelSelect(compactModelID, "上下文压缩模型")
		})
		kvRow("USD / CNY 汇率", func() {
			ui.TextInput(rateSig).Label("USD / CNY 汇率").Style(s.Width(250), tnumAttr())
		})
		kvRow("热记忆 Token 上限", func() {
			ui.TextInput(hotTokensSig).Label("热记忆 Token 上限").Style(s.Width(250), tnumAttr())
		})
		kvRow("热记忆条数上限", func() {
			ui.TextInput(hotCountSig).Label("热记忆条数上限").Style(s.Width(250), tnumAttr())
		})
		kvRow("软缓冲比例", func() {
			ui.TextInput(softRatioSig).Label("软缓冲比例").Style(s.Width(250), tnumAttr())
		})

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.PaddingTop(16)).Children(func() {
			ui.Show(func() bool { return savedNote.Get() != "" }, func() {
				ui.Text(savedNote).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
			}, func() {
				ui.Box()
			})
			primaryActionBtn(sh, "保存系统设置", nil, func() {
				req := protocol.UpdateSystemSettingsRequest{}
				if r, err := strconv.ParseFloat(strings.TrimSpace(rateSig.Peek()), 64); err == nil && r > 0 {
					req.USDToCNYRate = &r
				}
				if em := strings.TrimSpace(extractModelID.Peek()); em != "" {
					req.ExtractModelID = &em
				}
				if cm := strings.TrimSpace(compactModelID.Peek()); cm != "" {
					req.ContextCompactModelID = &cm
				}
				ht, _ := strconv.Atoi(strings.TrimSpace(hotTokensSig.Peek()))
				hc, _ := strconv.Atoi(strings.TrimSpace(hotCountSig.Peek()))
				sr, _ := strconv.ParseFloat(strings.TrimSpace(softRatioSig.Peek()), 64)
				if ht > 0 && hc > 0 {
					req.MemoryBudget = &protocol.MemoryBudgetConfig{
						HotMaxTokens:    ht,
						HotMaxCount:     hc,
						SoftBufferRatio: sr,
					}
				}
				go func() {
					updated, err := sh.App.Client.AdminUpdateSettings(context.Background(), req)
					sh.App.RunOnUI(func() {
						if err != nil {
							savedNote.Set("保存失败：" + err.Error())
							return
						}
						sh.App.AdminSettings.Set(&updated)
						savedNote.Set("系统设置已更新")
					})
				}()
			})
		})
	})
}

func parseAdminUsageDateRange(fromStr, toStr string) (*time.Time, *time.Time, error) {
	parseOne := func(raw string, endOfDay bool) (*time.Time, error) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return nil, nil
		}
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			u := t.UTC()
			return &u, nil
		}
		if t, err := time.Parse("2006-01-02", raw); err == nil {
			if endOfDay {
				t = t.Add(23*time.Hour + 59*time.Minute + 59*time.Second)
			}
			u := t.UTC()
			return &u, nil
		}
		return nil, fmt.Errorf("日期格式无效，请使用 YYYY-MM-DD（例如 2026-01-01）")
	}

	fromTime, err := parseOne(fromStr, false)
	if err != nil {
		return nil, nil, err
	}
	toTime, err := parseOne(toStr, true)
	if err != nil {
		return nil, nil, err
	}
	if fromTime != nil && toTime != nil && fromTime.After(*toTime) {
		return nil, nil, fmt.Errorf("开始日期不能晚于结束日期")
	}
	return fromTime, toTime, nil
}

func renderAdminUsageTab(sh *ShellUI) {
	fromInput := ui.NewSignal("")
	toInput := ui.NewSignal("")
	filterErr := ui.NewSignal("")
	loading := ui.NewSignal(false)

	runQuery := func() {
		fromTime, toTime, err := parseAdminUsageDateRange(fromInput.Peek(), toInput.Peek())
		if err != nil {
			filterErr.Set(err.Error())
			return
		}
		filterErr.Set("")
		loading.Set(true)
		go func() {
			err := sh.App.LoadAdminUsage(context.Background(), fromTime, toTime)
			sh.App.RunOnUI(func() {
				loading.Set(false)
				if err != nil {
					filterErr.Set("查询失败：" + err.Error())
				}
			})
		}()
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(20)).Children(func() {
		ui.Text("全站用量").Style(s.FontSize(18), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		// Flat Date Range Filter Strip (from / to)
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.End), s.Gap(10), s.Wrap(true)).Children(func() {
				ui.Box().Style(s.Width(190)).Children(func() {
					ui.Field("开始日期 (from)", func() {
						ui.TextInput(fromInput).Placeholder("YYYY-MM-DD").Style(s.Width(s.Fill), tnumAttr())
					})
				})
				ui.Box().Style(s.Width(190)).Children(func() {
					ui.Field("结束日期 (to)", func() {
						ui.TextInput(toInput).Placeholder("YYYY-MM-DD").Style(s.Width(s.Fill), tnumAttr())
					})
				})
				primaryActionBtn(sh, "查询", loading, runQuery)
				ghostActionBtn(sh, "重置", func() {
					fromInput.Set("")
					toInput.Set("")
					filterErr.Set("")
					runQuery()
				})
			})
			ui.Show(func() bool { return filterErr.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), filterErr)
			})
		})

		ui.Dynamic(func() {
			au := sh.App.AdminUsage.Get()
			if au == nil {
				ui.Text("暂无全站用量数据").Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
				return
			}

			// Horizontal 3-Column Metric Strip
			renderMetricStrip([]metricCellData{
				{
					Label:    "全站总费用",
					Value:    formatUSDMicros(au.Total.CostUSDMicros),
					Sub:      formatCNYMicros(au.Total.CostCNYMicros),
					Selected: true,
				},
				{
					Label: "缓存命中",
					Value: formatPercent(au.Total.CacheHitRate),
					Sub:   fmt.Sprintf("读取 %s", formatTokenCount(au.Total.CacheReadTokens)),
				},
				{
					Label: "请求次数",
					Value: fmt.Sprintf("%d", au.Total.RequestCount),
					Sub:   fmt.Sprintf("活跃用户 %d", len(au.ByUser)),
				},
			})

			// By Call Group Proportional Bars (natural Chinese labels, ZERO cards!)
			if len(au.ByCallGroup) > 0 {
				ui.Column().Style(
					s.Width(s.Fill),
					s.PaddingBottom(20),
					s.BorderWidth(0, 0, 1, 0),
					s.BorderColor(s.Palette.Border),
					s.Gap(10),
				).Children(func() {
					flatSectionHead("按调用分类", nil)
					var totalM int64
					for _, g := range au.ByCallGroup {
						totalM += g.Summary.CostUSDMicros
					}
					for _, g := range au.ByCallGroup {
						pct := float32(0)
						if totalM > 0 {
							pct = float32(g.Summary.CostUSDMicros) * 100 / float32(totalM)
						}
						col := s.Palette.Accent
						if g.Group == protocol.CallGroupBackgroundMemory {
							col = s.Palette.Warning
						} else if g.Group == protocol.CallGroupEmbedding {
							col = s.Palette.Success
						}
						renderProportionBarRow(callGroupLabel(g.Group), pct, col, formatUSDMicros(g.Summary.CostUSDMicros))
					}
				})
			}

			// By User Hairline Table
			ui.Column().Style(
				s.Width(s.Fill),
				s.PaddingBottom(20),
				s.BorderWidth(0, 0, 1, 0),
				s.BorderColor(s.Palette.Border),
				s.Gap(6),
			).Children(func() {
				flatSectionHead("按用户", nil)
				if len(au.ByUser) == 0 {
					ui.Text("暂无记录").Style(s.FontSize(12), s.TextColor(textTertiaryColor()))
				} else {
					ui.Row().Style(
						s.Width(s.Fill), s.Padding(6, 0, 8, 0),
						s.BorderWidth(0, 0, 1, 0), s.BorderColor(s.Palette.Border), s.Gap(8),
					).Children(func() {
						ui.Text("用户").Style(s.Grow(1), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()))
						ui.Text("请求").Style(s.Width(64), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
						ui.Text("缓存命中").Style(s.Width(76), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
						ui.Text("USD").Style(s.Width(84), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
						ui.Text("CNY").Style(s.Width(84), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
					})
					for i, r := range au.ByUser {
						bw := s.BorderWidth(0, 0, 1, 0)
						if i == len(au.ByUser)-1 {
							bw = s.BorderWidth(0)
						}
						ui.Row().Style(s.Width(s.Fill), s.Padding(10, 0), bw, s.BorderColor(s.Palette.Border), s.Align(s.Center), s.Gap(8)).Children(func() {
							ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
								ui.Text(r.Nickname).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.SingleLine(true))
								ui.Text(r.Email).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), s.SingleLine(true))
							})
							ui.Textf("%d", r.Summary.RequestCount).Style(s.Width(64), s.FontSize(12.5), s.TextAlign(s.End), tnumAttr())
							ui.Text(formatPercent(r.Summary.CacheHitRate)).Style(s.Width(76), s.FontSize(12.5), s.TextAlign(s.End), tnumAttr())
							ui.Text(formatUSDMicros(r.Summary.CostUSDMicros)).Style(s.Width(84), s.FontSize(12.5), s.FontWeight(s.Medium), s.TextAlign(s.End), tnumAttr())
							ui.Text(formatCNYMicros(r.Summary.CostCNYMicros)).Style(s.Width(84), s.FontSize(12.5), s.TextColor(s.Palette.TextMuted), s.TextAlign(s.End), tnumAttr())
						})
					}
				}
			})

			// By Model Hairline Table
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				flatSectionHead("按模型", nil)
				if len(au.ByModel) == 0 {
					ui.Text("暂无记录").Style(s.FontSize(12), s.TextColor(textTertiaryColor()))
				} else {
					ui.Row().Style(
						s.Width(s.Fill), s.Padding(6, 0, 8, 0),
						s.BorderWidth(0, 0, 1, 0), s.BorderColor(s.Palette.Border), s.Gap(8),
					).Children(func() {
						ui.Text("模型").Style(s.Grow(1), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()))
						ui.Text("供应商").Style(s.Width(100), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()))
						ui.Text("请求").Style(s.Width(64), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
						ui.Text("USD").Style(s.Width(84), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
						ui.Text("CNY").Style(s.Width(84), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
					})
					for i, r := range au.ByModel {
						bw := s.BorderWidth(0, 0, 1, 0)
						if i == len(au.ByModel)-1 {
							bw = s.BorderWidth(0)
						}
						ui.Row().Style(s.Width(s.Fill), s.Padding(10, 0), bw, s.BorderColor(s.Palette.Border), s.Align(s.Center), s.Gap(8)).Children(func() {
							ui.Text(r.ModelName).Style(s.Grow(1), s.FontSize(12.5), s.SingleLine(true))
							ui.Text(providerLabel(protocol.ModelProvider(r.Provider))).Style(s.Width(100), s.FontSize(12), s.TextColor(s.Palette.TextMuted))
							ui.Textf("%d", r.Summary.RequestCount).Style(s.Width(64), s.FontSize(12.5), s.TextAlign(s.End), tnumAttr())
							ui.Text(formatUSDMicros(r.Summary.CostUSDMicros)).Style(s.Width(84), s.FontSize(12.5), s.FontWeight(s.Medium), s.TextAlign(s.End), tnumAttr())
							ui.Text(formatCNYMicros(r.Summary.CostCNYMicros)).Style(s.Width(84), s.FontSize(12.5), s.TextColor(s.Palette.TextMuted), s.TextAlign(s.End), tnumAttr())
						})
					}
				}
			})
		})
	})
}
