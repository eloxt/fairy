package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

const embeddingSwitchWarningText = "切换向量模型可能影响已有历史记忆与对话的向量检索匹配度"

func renderAdminView(sh *ShellUI) {
	// Double RBAC guard inside the view itself
	u := sh.App.CurrentUser.Get()
	if u == nil || !u.Role.IsAdmin() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Gap(10),
		).Children(func() {
			ui.Text("无权限访问管理员后台").Style(s.FontSize(18), s.FontWeight(s.Bold), s.TextColor(s.Palette.Danger))
			ui.Button("返回对话").OnClick(func() { sh.ActiveRoute.Set(RouteChat) })
		})
		return
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(12, 20),
			s.Background(s.Palette.Surface),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(12)).Children(func() {
				ui.Button("← 返回对话").OnClick(func() { sh.ActiveRoute.Set(RouteChat) })
				ui.Text("管理员后台").Style(s.FontSize(17), s.FontWeight(s.Bold))
				ui.Badge(string(u.Role)).Style(s.Background(s.Palette.Accent), s.TextColor(s.Palette.AccentText))
			})
			ui.Button("刷新后台数据").OnClick(func() {
				go func() { _ = sh.App.LoadAdminAll(context.Background()) }()
			})
		})
		ui.Divider()

		ui.Column().Style(s.Grow(1), s.Width(s.Fill), s.Padding(16, 24), s.Gap(14)).Children(func() {
			ui.Tabs(sh.AdminTab, "用户审核与管理", "平台模型配置", "系统设置", "全局用量分析")
			ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill)).Children(func() {
				ui.TabPanels(
					sh.AdminTab,
					func() { renderAdminUsersTab(sh) },
					func() { renderAdminModelsTab(sh) },
					func() { renderAdminSettingsTab(sh) },
					func() { renderAdminUsageTab(sh) },
				)
			})
		})
	})
}

func renderAdminUsersTab(sh *ShellUI) {
	statusFilter := ui.NewSignal("all")
	resetCodeBanner := ui.NewSignal("")
	actionErr := ui.NewSignal("")

	refreshUsers := func() {
		go func() { _ = sh.App.LoadAdminAll(context.Background()) }()
	}

	ui.Column().Style(s.Width(s.Fill), s.MaxWidth(920), s.Gap(12), s.Padding(8, 0)).Children(func() {
		ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
			filterBtn := func(id, label string) {
				ui.Button(label).Style(
					s.FontSize(12),
					s.When(func() bool { return statusFilter.Get() == id },
						s.Background(s.Palette.Accent),
						s.TextColor(s.Palette.AccentText),
					),
				).OnClick(func() { statusFilter.Set(id) })
			}
			filterBtn("all", "全部用户")
			filterBtn("pending", "待审核")
			filterBtn("active", "已激活")
			filterBtn("disabled", "已停用")
			filterBtn("rejected", "已拒绝")
		})

		ui.Show(func() bool { return resetCodeBanner.Get() != "" }, func() {
			ui.Row().Style(subtleBannerStyle(s.Palette.Success), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				ui.Text(resetCodeBanner).Selectable().Style(s.FontSize(12), s.TextColor(s.Palette.Success))
				ui.Button("关闭").OnClick(func() { resetCodeBanner.Set("") })
			})
		})
		ui.Show(func() bool { return actionErr.Get() != "" }, func() {
			ui.Box().Style(subtleBannerStyle(s.Palette.Danger)).Children(func() {
				ui.Text(actionErr).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
		})

		ui.Dynamic(func() {
			users := sh.App.AdminUsers.Get()
			f := statusFilter.Get()
			var list []protocol.UserDTO
			for _, u := range users {
				if f != "all" && string(u.Status) != f {
					continue
				}
				list = append(list, u)
			}
			if len(list) == 0 {
				ui.Text("当前筛选条件下暂无用户").Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted), s.Padding(12, 4))
				return
			}

			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				for _, item := range list {
					usr := item
					ui.Row().Style(cardStyle(), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12)).Children(func() {
						ui.Column().Style(s.Gap(3), s.Grow(1)).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
								ui.Text(usr.Nickname).Style(s.FontSize(14), s.FontWeight(s.Bold))
								ui.Text(usr.Email).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
								ui.Badge(string(usr.Role))
								ui.Badge(string(usr.Status))
							})
							if usr.SignupNote != "" {
								ui.Text("申请说明："+usr.SignupNote).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
							}
						})

						ui.Row().Style(s.Gap(6)).Children(func() {
							switch usr.Status {
							case protocol.UserStatusPending:
								ui.PrimaryButton("通过审核").OnClick(func() {
									go func() {
										if _, err := sh.App.Client.AdminApproveUser(context.Background(), usr.ID); err != nil {
											sh.App.RunOnUI(func() { actionErr.Set(err.Error()) })
											return
										}
										refreshUsers()
									}()
								})
								ui.Button("拒绝").Style(s.TextColor(s.Palette.Danger)).OnClick(func() {
									go func() {
										if _, err := sh.App.Client.AdminRejectUser(context.Background(), usr.ID); err != nil {
											sh.App.RunOnUI(func() { actionErr.Set(err.Error()) })
											return
										}
										refreshUsers()
									}()
								})
							case protocol.UserStatusActive:
								ui.Button("生成重置码").OnClick(func() {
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
									ui.Button("停用").Style(s.TextColor(s.Palette.Danger)).OnClick(func() {
										go func() {
											if _, err := sh.App.Client.AdminDisableUser(context.Background(), usr.ID); err != nil {
												sh.App.RunOnUI(func() { actionErr.Set(err.Error()) })
												return
											}
											refreshUsers()
										}()
									})
								}
							case protocol.UserStatusDisabled:
								ui.PrimaryButton("恢复启用").OnClick(func() {
									go func() {
										if _, err := sh.App.Client.AdminRestoreUser(context.Background(), usr.ID); err != nil {
											sh.App.RunOnUI(func() { actionErr.Set(err.Error()) })
											return
										}
										refreshUsers()
									}()
								})
							case protocol.UserStatusRejected:
								ui.PrimaryButton("恢复通过").OnClick(func() {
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
					embSavedNote.Set("向量检索模型配置已更新（提示：" + embeddingSwitchWarningText + "）")
				} else {
					embSavedNote.Set("向量检索模型配置已保存")
				}
			})
		}()
	}

	ui.Column().Style(s.Width(s.Fill), s.MaxWidth(920), s.Gap(16), s.Padding(8, 0)).Children(func() {
		// ===== Section 1: Chat Models List (strictly excludes Embedding) =====
		ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				sectionTitle("① 对话模型列表（4 维微美元定价 per 1M tokens）")
				ui.PrimaryButton("+ 添加模型").OnClick(func() {
					addErr.Set("")
					addOpen.Set(true)
				})
			})

			ui.Show(func() bool { return errMsg.Get() != "" }, func() {
				ui.Box().Style(subtleBannerStyle(s.Palette.Danger)).Children(func() {
					ui.Text(errMsg).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
				})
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
					ui.Text("尚未配置对话模型").Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
					return
				}
				ui.Column().Style(s.Gap(8)).Children(func() {
					for _, item := range models {
						m := item
						ui.Row().Style(cardStyle(), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
							ui.Column().Style(s.Gap(4), s.Grow(1)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
									ui.Text(m.DisplayName).Style(s.FontSize(14), s.FontWeight(s.Bold))
									ui.Badge(string(m.Provider))
									ui.Text(m.ProviderModelID).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
									if m.IsDefault {
										ui.Badge("默认模型").Style(s.Background(s.Palette.Accent), s.TextColor(s.Palette.AccentText))
									}
									if !m.IsEnabled {
										ui.Badge("已禁用").Style(s.Background(s.Palette.Danger), s.TextColor(s.Palette.AccentText))
									}
									if m.SupportsTools {
										ui.Badge("Tools")
									}
									if m.SupportsCaching {
										ui.Badge("Cache")
									}
								})
								ui.Textf("4D 单价 (micro-USD/1M): In=%d · CacheWrite=%d · CacheRead=%d · Out=%d · KeyRef=%s",
									m.PriceInputMicros, m.PriceCacheWriteMicros, m.PriceCacheReadMicros, m.PriceOutputMicros, m.APIKeyRef).Style(
									s.FontSize(11), s.TextColor(s.Palette.TextMuted),
								)
							})

							ui.Row().Style(s.Gap(6)).Children(func() {
								ui.Button("编辑").OnClick(func() {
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
									ui.Button("设为默认").OnClick(func() {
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
								ui.Button(toggleTxt).OnClick(func() {
									next := !m.IsEnabled
									go func() {
										if _, err := sh.App.Client.AdminUpdateModel(context.Background(), m.ID, protocol.UpdateModelRequest{IsEnabled: &next}); err != nil {
											sh.App.RunOnUI(func() { errMsg.Set(err.Error()) })
											return
										}
										_ = sh.App.LoadAdminAll(context.Background())
									}()
								})
								ui.Button("删除").Style(s.TextColor(s.Palette.Danger)).OnClick(func() {
									go func() {
										if err := sh.App.Client.AdminDeleteModel(context.Background(), m.ID); err != nil {
											sh.App.RunOnUI(func() { errMsg.Set(err.Error()) })
											return
										}
										_ = sh.App.LoadAdminAll(context.Background())
									}()
								})
							})
						})
					}
				})
			})
		})

		ui.Divider()

		// ===== Section 2: Global Embedding Model Config =====
		ui.Column().Style(cardStyle(), s.Width(s.Fill), s.Gap(12)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				sectionTitle("② 全局向量检索模型（Embedding）")
				ui.Toggle(embEnabled, "启用全局向量检索模型")
			})
			ui.Text("全局唯一向量模型，专用于历史对话与冷记忆的语义检索，不出现在对话模型列表中。").Style(
				s.FontSize(12), s.TextColor(s.Palette.TextMuted),
			)

			ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
				ui.Text("服务商").Style(s.FontSize(12))
				ui.Select(embProvider, []string{
					string(protocol.ProviderOpenAICompat),
					string(protocol.ProviderGemini),
				}).Style(s.Grow(1))
			})

			ui.Row().Style(s.Gap(8)).Children(func() {
				ui.TextInput(embModelID).Placeholder("例如：text-embedding-3-small / gemini-embedding-001").Label("向量模型名").Style(s.Grow(1))
				ui.TextInput(embDisplayName).Placeholder("例如：OpenAI Embedding 3 Small").Label("展示名称").Style(s.Grow(1))
			})

			ui.TextInput(embBaseURL).Placeholder("例如：https://api.openai.com/v1").Label("Base URL")

			ui.Column().Style(s.Gap(4)).Children(func() {
				ui.TextInput(embAPIKey).Password(true).Placeholder("输入新 API Key（留空则保持原密钥不变）").Label("API Key")
				ui.Dynamic(func() {
					cfg := sh.App.AdminEmbeddingConfig.Get()
					if cfg != nil && cfg.HasAPIKey {
						masked := cfg.APIKeyMasked
						if masked == "" {
							masked = "已配置"
						}
						ui.Textf("当前已配置 API Key：%s（留空不修改原密钥）", masked).Style(
							s.FontSize(11), s.TextColor(s.Palette.TextMuted),
						)
					} else {
						ui.Text("当前尚未配置 API Key").Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
					}
				})
			})

			ui.Row().Style(s.Gap(8)).Children(func() {
				ui.TextInput(embDimensions).Placeholder("1536").Label("向量维度 (Dimensions)").Style(s.Grow(1))
				ui.TextInput(embPriceInput).Placeholder("130000").Label("Input 单价 (微美元 / 1M tokens)").Style(s.Grow(1))
			})

			// Live warning when admin changes existing provider or model name
			ui.Show(func() bool { return isEmbeddingSwitched(true) }, func() {
				ui.Box().Style(subtleBannerStyle(s.Palette.Warning)).Children(func() {
					ui.Text("提示："+embeddingSwitchWarningText).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
				})
			})

			ui.Show(func() bool { return embErr.Get() != "" }, func() {
				ui.Box().Style(subtleBannerStyle(s.Palette.Danger)).Children(func() {
					ui.Text(embErr).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
				})
			})

			ui.Show(func() bool { return embSavedNote.Get() != "" }, func() {
				ui.Box().Style(subtleBannerStyle(s.Palette.Success)).Children(func() {
					ui.Text(embSavedNote).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
				})
			})

			ui.Row().Style(s.Justify(s.End), s.Gap(8)).Children(func() {
				ui.PrimaryButton("保存向量模型配置").OnClick(func() {
					if isEmbeddingSwitched(false) {
						embSwitchConfirmOpen.Set(true)
						return
					}
					commitEmbeddingSave(false)
				})
			})
		})
	})

	// Confirm AlertDialog when switching an existing embedding provider/model
	ui.AlertDialog(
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

	// Add Chat Model Dialog
	ui.Dialog(addOpen, func(el ui.Element) {
		el.Style(s.Width(520), s.Padding(20), s.Gap(10))
		ui.Text("添加对话模型").Style(s.FontSize(16), s.FontWeight(s.Bold))
		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Text("Provider").Style(s.FontSize(12))
			ui.Select(provider, []string{
				string(protocol.ProviderAnthropic),
				string(protocol.ProviderOpenAICompat),
				string(protocol.ProviderGemini),
			}).Style(s.Grow(1))
		})
		ui.TextInput(displayName).Placeholder("例如：Claude Sonnet 4").Label("展示名称")
		ui.TextInput(providerModelID).Placeholder("例如：claude-sonnet-4-20250514").Label("Provider Model ID")
		ui.TextInput(apiKeyRef).Placeholder("环境变量名，如 ANTHROPIC_API_KEY").Label("API Key Ref")
		ui.TextInput(baseURL).Placeholder("自定义 Base URL（选填）").Label("Base URL")
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.TextInput(ctxWindow).Label("Context Window").Style(s.Grow(1))
			ui.TextInput(maxOut).Label("Max Output").Style(s.Grow(1))
		})
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.TextInput(pIn).Label("Input μ$/1M").Style(s.Grow(1))
			ui.TextInput(pCW).Label("CacheWrite μ$/1M").Style(s.Grow(1))
		})
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.TextInput(pCR).Label("CacheRead μ$/1M").Style(s.Grow(1))
			ui.TextInput(pOut).Label("Output μ$/1M").Style(s.Grow(1))
		})
		ui.Row().Style(s.Gap(16), s.Wrap(true)).Children(func() {
			ui.Checkbox(supportsTools, "支持工具调用 (Tools)")
			ui.Checkbox(supportsCaching, "支持缓存 (Caching)")
			ui.Checkbox(isDefault, "设为默认模型")
			ui.Checkbox(isEnabled, "立即启用")
		})
		ui.Show(func() bool { return addErr.Get() != "" }, func() {
			ui.Box().Style(subtleBannerStyle(s.Palette.Danger)).Children(func() {
				ui.Text(addErr).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
		})
		ui.Row().Style(s.Justify(s.End), s.Gap(8), s.MarginTop(6)).Children(func() {
			ui.Button("取消").OnClick(func() { addOpen.Set(false) })
			ui.PrimaryButton("创建模型").OnClick(func() {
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
		})
	})

	// Edit Existing Chat Model Dialog (PATCH /v1/admin/models/{id})
	ui.Dialog(editOpen, func(el ui.Element) {
		el.Style(s.Width(520), s.Padding(20), s.Gap(10))
		ui.Text("编辑对话模型").Style(s.FontSize(16), s.FontWeight(s.Bold))
		ui.TextInput(editDisplayName).Label("展示名称")
		ui.TextInput(editProviderModelID).Label("Provider Model ID")
		ui.TextInput(editAPIKeyRef).Label("API Key Ref")
		ui.TextInput(editBaseURL).Placeholder("自定义 Base URL（选填）").Label("Base URL")
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.TextInput(editCtxWindow).Label("Context Window").Style(s.Grow(1))
			ui.TextInput(editMaxOut).Label("Max Output").Style(s.Grow(1))
		})
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.TextInput(editPIn).Label("Input μ$/1M").Style(s.Grow(1))
			ui.TextInput(editPCW).Label("CacheWrite μ$/1M").Style(s.Grow(1))
		})
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.TextInput(editPCR).Label("CacheRead μ$/1M").Style(s.Grow(1))
			ui.TextInput(editPOut).Label("Output μ$/1M").Style(s.Grow(1))
		})
		ui.Row().Style(s.Gap(16), s.Wrap(true)).Children(func() {
			ui.Checkbox(editSupportsTools, "支持工具调用 (Tools)")
			ui.Checkbox(editSupportsCaching, "支持缓存 (Caching)")
			ui.Checkbox(editIsDefault, "设为默认模型")
			ui.Checkbox(editIsEnabled, "启用模型")
		})
		ui.Show(func() bool { return editErr.Get() != "" }, func() {
			ui.Box().Style(subtleBannerStyle(s.Palette.Danger)).Children(func() {
				ui.Text(editErr).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
		})
		ui.Row().Style(s.Justify(s.End), s.Gap(8), s.MarginTop(6)).Children(func() {
			ui.Button("取消").OnClick(func() { editOpen.Set(false) })
			ui.PrimaryButton("保存模型修改").OnClick(func() {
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
		})
	})
}

func renderAdminSettingsTab(sh *ShellUI) {
	rateSig := ui.NewSignal("7.2")
	extractModelSig := ui.NewSignal("")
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
			extractModelSig.Set(*cfg.ExtractModelID)
		} else {
			extractModelSig.Set("")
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

	// Hydrate immediately on mount from already-loaded AdminSettings so re-entering the tab
	// never resets fields back to default "7.2" and overwrites server config on save.
	applySettings(sh.App.AdminSettings.Peek())

	ui.Watch(func() *protocol.SystemSettingsDTO { return sh.App.AdminSettings.Get() }, func(cfg, _ *protocol.SystemSettingsDTO) {
		applySettings(cfg)
	})

	ui.Column().Style(cardStyle(), s.MaxWidth(640), s.Gap(12), s.MarginTop(8)).Children(func() {
		sectionTitle("系统全局配置")
		ui.TextInput(rateSig).Label("USD → CNY 展示汇率")
		ui.TextInput(extractModelSig).Label("记忆提取与压缩小模型 ID（选填）")
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.TextInput(hotTokensSig).Label("热记忆 Token 上限").Style(s.Grow(1))
			ui.TextInput(hotCountSig).Label("热记忆条数上限").Style(s.Grow(1))
			ui.TextInput(softRatioSig).Label("软缓冲比例").Style(s.Grow(1))
		})
		ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
			ui.PrimaryButton("保存系统设置").OnClick(func() {
				req := protocol.UpdateSystemSettingsRequest{}
				if r, err := strconv.ParseFloat(strings.TrimSpace(rateSig.Peek()), 64); err == nil && r > 0 {
					req.USDToCNYRate = &r
				}
				if em := strings.TrimSpace(extractModelSig.Peek()); em != "" {
					req.ExtractModelID = &em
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
			ui.Show(func() bool { return savedNote.Get() != "" }, func() {
				ui.Text(savedNote).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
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

	ui.Column().Style(s.Width(s.Fill), s.MaxWidth(960), s.Gap(14), s.Padding(8, 0)).Children(func() {
		// Date Range Filter Bar (from / to)
		ui.Column().Style(cardStyle(), s.Width(s.Fill), s.Gap(8)).Children(func() {
			sectionTitle("按时间范围筛选全局费用")
			ui.Row().Style(s.Width(s.Fill), s.Align(s.End), s.Gap(10), s.Wrap(true)).Children(func() {
				ui.TextInput(fromInput).Placeholder("YYYY-MM-DD（选填）").Label("开始日期 (from)").Style(s.Width(200))
				ui.TextInput(toInput).Placeholder("YYYY-MM-DD（选填）").Label("结束日期 (to)").Style(s.Width(200))
				ui.PrimaryButton("查询").Disabled(loading).OnClick(runQuery)
				ui.Button("重置").Disabled(loading).OnClick(func() {
					fromInput.Set("")
					toInput.Set("")
					filterErr.Set("")
					runQuery()
				})
			})
			ui.Show(func() bool { return filterErr.Get() != "" }, func() {
				ui.Text(filterErr).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
		})

		ui.Dynamic(func() {
			au := sh.App.AdminUsage.Get()
			if au == nil {
				ui.Text("暂无全局用量数据").Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
				return
			}

			// Global Total Card
			ui.Row().Style(cardStyle(), s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(12)).Children(func() {
				renderTokenStat("全站总费用 (USD)", formatUSDMicros(au.Total.CostUSDMicros))
				renderTokenStat("全站总费用 (CNY)", formatCNYMicros(au.Total.CostCNYMicros))
				renderTokenStat("总请求次数", fmt.Sprintf("%d", au.Total.RequestCount))
				renderTokenStat("缓存命中率", formatPercent(au.Total.CacheHitRate))
				renderTokenStat("Input / CacheRead", fmt.Sprintf("%s / %s", formatTokenCount(au.Total.InputTokens), formatTokenCount(au.Total.CacheReadTokens)))
			})

			// Call Group Chart (chat vs background_memory vs embedding)
			if len(au.ByCallGroup) > 0 {
				ui.Column().Style(cardStyle(), s.Gap(8)).Children(func() {
					sectionTitle("按调用分类费用分布 (USD)")
					labels := make([]string, len(au.ByCallGroup))
					vals := make([]float64, len(au.ByCallGroup))
					maxV := 0.01
					for i, g := range au.ByCallGroup {
						labels[i] = string(g.Group)
						vals[i] = float64(g.Summary.CostUSDMicros) / 1_000_000.0
						if vals[i] > maxV {
							maxV = vals[i]
						}
					}
					x := chart.NewBand(labels...).Padding(0.3, 0.2)
					y := chart.NewLinear(0, maxV*1.2).Nice(4)
					chart.Plot(chart.Axes{Left: y.Ticks(4), Bottom: x.Ticks(), Gap: 8}, func(area ui.Element) {
						for i, v := range vals {
							chart.Rect(x.Band(i), y.Span(0, v)).
								Style(s.Background(s.Palette.Accent), s.Radius(4)).
								Tooltip(fmt.Sprintf("%s: $%.4f", labels[i], v))
						}
					}).Style(s.Width(s.Fill), s.Height(150))
				})
			}

			// By User Table
			ui.Column().Style(cardStyle(), s.Gap(8)).Children(func() {
				sectionTitle("按用户费用排行")
				cols := []ui.TableColumn{
					{Title: "用户", Width: 180},
					{Title: "邮箱", Width: 200},
					{Title: "请求数", Width: 80, Align: s.End},
					{Title: "USD", Width: 100, Align: s.End},
					{Title: "CNY", Width: 100, Align: s.End},
					{Title: "缓存命中率", Width: 100, Align: s.End},
				}
				ui.Table(au.ByUser, func(r protocol.AdminUserUsageRow) string { return r.UserID }, cols, func(r protocol.AdminUserUsageRow, col int) {
					switch col {
					case 0:
						ui.Text(r.Nickname)
					case 1:
						ui.Text(r.Email)
					case 2:
						ui.Textf("%d", r.Summary.RequestCount)
					case 3:
						ui.Text(formatUSDMicros(r.Summary.CostUSDMicros))
					case 4:
						ui.Text(formatCNYMicros(r.Summary.CostCNYMicros))
					case 5:
						ui.Text(formatPercent(r.Summary.CacheHitRate))
					}
				}).Style(s.Width(s.Fill), s.Height(200))
			})

			// By Model Table
			ui.Column().Style(cardStyle(), s.Gap(8)).Children(func() {
				sectionTitle("按模型费用分布")
				cols := []ui.TableColumn{
					{Title: "Provider", Width: 130},
					{Title: "模型", Width: 220},
					{Title: "请求数", Width: 80, Align: s.End},
					{Title: "USD", Width: 100, Align: s.End},
					{Title: "CNY", Width: 100, Align: s.End},
				}
				ui.Table(au.ByModel, func(r protocol.AdminModelUsageRow) string { return r.Provider + ":" + r.ModelName }, cols, func(r protocol.AdminModelUsageRow, col int) {
					switch col {
					case 0:
						ui.Text(r.Provider)
					case 1:
						ui.Text(r.ModelName)
					case 2:
						ui.Textf("%d", r.Summary.RequestCount)
					case 3:
						ui.Text(formatUSDMicros(r.Summary.CostUSDMicros))
					case 4:
						ui.Text(formatCNYMicros(r.Summary.CostCNYMicros))
					}
				}).Style(s.Width(s.Fill), s.Height(180))
			})
		})
	})
}
