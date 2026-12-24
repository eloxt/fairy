package main

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

func renderSettingsView(sh *ShellUI) {
	ctx := ui.Current()
	isMac := sh.IsMacOS()

	ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		// Left 208px Gray Settings Navigation Rail (hides Bot list)
		ui.Column().Style(
			s.Width(208),
			s.NoShrink(true),
			s.Height(s.Fill),
			s.Background(sidebarSurfaceColor()),
		).Children(func() {
			if isMac {
				ui.Row().Style(s.Dynamic(func() s.Attr {
					left := float32(78)
					if ctx != nil {
						if tb := ctx.TitleBar().Get(); tb.Left > 0 {
							left = tb.Left + 10
						}
					}
					return s.Of(s.Width(s.Fill), s.Height(52), s.NoShrink(true), s.Padding(0, 12, 0, left), s.Align(s.Center))
				})).DragWindow()
			}

			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(6, 12, 12, 12),
				s.Align(s.Center),
				s.Gap(10),
			).Children(func() {
				renderCircleIconBtn(sh, "返回", "返回对话", "chevron.left", svgChevronLeft, 14, false, false, func() {
					sh.ActiveRoute.Set(RouteChat)
				})
				ui.Text("设置").Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			})

			ui.Column().Style(s.Width(s.Fill), s.Padding(2, 10), s.Gap(3)).Children(func() {
				ui.Dynamic(func() {
					active := sh.SettingsTab.Get()
					renderNavSidebarItem(sh, "通用", active == SettingsTabGeneral, 0, func() {
						sh.SettingsTab.Set(SettingsTabGeneral)
					})
					renderNavSidebarItem(sh, "全局画像", active == SettingsTabProfile, 0, func() {
						sh.SettingsTab.Set(SettingsTabProfile)
						go func() { _ = sh.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil) }()
					})
					renderNavSidebarItem(sh, "用量", active == SettingsTabUsage, 0, func() {
						sh.SettingsTab.Set(SettingsTabUsage)
						go func() { _ = sh.App.LoadMyUsage(context.Background()) }()
					})
				})
			})
		})

		// Right Pure Opaque Content Surface (Centered 720px Inset Grouped Canvas)
		renderMainSurface(sh, func() {
			ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Padding(28, 36, 48, 36)).Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.MaxWidth(720), s.AlignSelf(s.Center)).Children(func() {
						ui.Dynamic(func() {
							switch sh.SettingsTab.Get() {
							case SettingsTabProfile:
								renderGlobalMemoryTab(sh)
							case SettingsTabUsage:
								renderPersonalUsageTab(sh)
							default:
								renderPersonalPrefsTab(sh)
							}
						})
					})
				})
			})
		})
	})
}

func appearanceModeToIndex(mode string) int {
	switch mode {
	case "light":
		return 1
	case "dark":
		return 2
	default:
		return 0
	}
}

func appearanceIndexToMode(idx int) string {
	switch idx {
	case 1:
		return "light"
	case 2:
		return "dark"
	default:
		return "auto"
	}
}

func userAvatarInitial(nickname, email string) string {
	src := strings.TrimSpace(nickname)
	if src == "" {
		src = strings.TrimSpace(email)
	}
	if src == "" {
		return "U"
	}
	r, _ := utf8.DecodeRuneInString(src)
	return strings.ToUpper(string(r))
}

func renderPersonalPrefsTab(sh *ShellUI) {
	appearanceIdx := ui.NewSignal(appearanceModeToIndex(sh.App.Appearance.Peek()))
	serverInput := ui.NewSignal(sh.App.ServerURL.Peek())
	autoUpdate := ui.NewSignal(sh.App.AutoUpdate.Peek())
	initialKey, err := ui.ParseKeyShortcut(sh.App.GlobalShortcut.Peek())
	if err != nil || initialKey.IsZero() {
		initialKey = ui.KeyShortcut{Mods: ui.Cmd | ui.Shift, Key: ui.KeyF}
	}
	shortcutSig := ui.NewSignal(initialKey)
	statusMsg := ui.NewSignal("")
	errMsg := ui.NewSignal("")
	logoutAllConfirm := ui.NewSignal(false)

	// Persist Appearance immediately when Segmented changes (skip initial mount callback)
	appearanceInit := false
	ui.Watch(appearanceIdx.Get, func(idx, prev int) {
		if !appearanceInit {
			appearanceInit = true
			return
		}
		if idx == prev {
			return
		}
		_ = sh.App.SetAppearance(appearanceIndexToMode(idx))
	})
	// Persist AutoUpdate immediately when Switch changes (skip initial mount callback)
	autoUpdateInit := false
	ui.Watch(autoUpdate.Get, func(on, prev bool) {
		if !autoUpdateInit {
			autoUpdateInit = true
			return
		}
		if on == prev {
			return
		}
		_ = sh.App.UpdatePrefs(sh.App.ServerURL.Peek(), sh.App.GlobalShortcut.Peek(), on)
		if sh.OnAutoUpdateSet != nil {
			sh.OnAutoUpdateSet(on)
		}
	})

	ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Text("通用").Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		// Section 1: Appearance (0 internal dividers)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader("外观", nil)
			insetGroup(func() {
				insetRow("外观模式", "", false, func() {
					ui.Segmented(appearanceIdx, "自动", "浅色", "深色").Label("外观模式").Style(s.Width(210))
				})
			})
		})

		// Section 2: Account summary (shown when logged in, 0 internal dividers)
		ui.Show(func() bool { return sh.App.CurrentUser.Get() != nil }, func() {
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader("账号", nil)
				insetGroup(func() {
					ui.Dynamic(func() {
						u := sh.App.CurrentUser.Get()
						if u == nil {
							return
						}
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(14, 16),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(12),
						).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(12), s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Box().Style(
									s.Size(36),
									s.Radius(999),
									s.Background(s.LightDark(s.Hex("#171717"), s.Hex("#3A3A44"))),
									s.Align(s.Center),
									s.Justify(s.Center),
									s.NoShrink(true),
								).Children(func() {
									ui.Text(userAvatarInitial(u.Nickname, u.Email)).Style(
										s.FontSize(14),
										s.FontWeight(s.Semibold),
										s.TextColor(s.Hex("#FFFFFF")),
									)
								})
								ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
									ui.Text(u.Nickname).Style(
										s.FontSize(14),
										s.FontWeight(s.Semibold),
										s.TextColor(s.Palette.Text),
										s.SingleLine(true),
									)
									ui.Text(u.Email).Style(
										s.FontSize(12),
										s.TextColor(s.Palette.TextMuted),
										s.SingleLine(true),
									)
								})
							})
							statusPill(roleLabel(u.Role), s.Palette.TextMuted, subtleFillColor())
						})
					})
				})
			})
		})

		// Section 3: App & Connection (0 internal dividers inside short group)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader("应用与连接", nil)
			insetGroup(func() {
				insetRow("自动更新", "", true, func() {
					textLinkBtn("检查更新", s.Palette.Accent, func() {
						if sh.OnCheckUpdates != nil {
							sh.OnCheckUpdates()
						} else {
							statusMsg.Set("当前为开发构建，未配置在线更新签名源")
						}
					})
					ui.Switch(autoUpdate, "").Label("自动更新")
				})
				insetRow("服务器地址", "", false, func() {
					ui.TextInput(serverInput).Placeholder("https://fairy.example.com").Label("服务器地址").Style(s.Width(260))
				})
				insetRow("全局快捷键", "", false, func() {
					ui.ShortcutRecorder(shortcutSig).Label("全局快捷键")
				})
				insetRow("切换左栏图标模式", "", false, func() {
					ui.Box().Style(
						s.Padding(4, 10),
						s.Radius(8),
						s.Background(elevatedSurfaceColor()),
						s.BorderWidth(1),
						s.BorderColor(s.Palette.Border),
					).Children(func() {
						ui.Text(sh.ShortcutLabel("⌘\\", "Ctrl+\\")).Style(
							s.FontSize(12),
							s.FontWeight(s.Medium),
							s.TextColor(s.Palette.TextMuted),
							tnumAttr(),
						)
					})
				})
			})

			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.PaddingTop(12),
			).Children(func() {
				ui.Dynamic(func() {
					if em := errMsg.Get(); em != "" {
						ui.Text(em).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
						return
					}
					if sm := statusMsg.Get(); sm != "" {
						ui.Text(sm).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
						return
					}
					ui.Box()
				})
				primaryActionBtn(sh, "保存偏好", nil, func() {
					errMsg.Set("")
					statusMsg.Set("")
					acc := shortcutSig.Peek().Accelerator()
					if acc == "" {
						acc = "CommandOrControl+Shift+F"
					}
					if err := sh.App.UpdatePrefs(strings.TrimSpace(serverInput.Peek()), acc, autoUpdate.Peek()); err != nil {
						errMsg.Set("保存失败：" + err.Error())
						return
					}
					if sh.OnShortcutChanged != nil {
						if err := sh.OnShortcutChanged(acc); err != nil {
							errMsg.Set("已保存偏好，但快捷键注册失败：" + err.Error())
							return
						}
					}
					statusMsg.Set("已保存")
				})
			})
		})

		resetOverlays := func() {
			sh.ActiveRoute.Set(RouteChat)
			sh.PaletteState.Open.Set(false)
			sh.NewBotDialogOpen.Set(false)
			sh.ChatSearchOpen.Set(false)
		}

		// Section 4: Session Sign-out (0 internal dividers)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader("会话", nil)
			insetGroup(func() {
				insetRow("退出当前设备", "仅清除本机登录状态", true, func() {
					ghostActionBtn(sh, "退出当前设备", func() {
						resetOverlays()
						go sh.App.Logout(context.Background(), false)
					})
				})
				insetRow("退出全部设备", "撤销所有已登录设备的登录状态", true, func() {
					dangerSoftBtn(sh, "退出全部设备", func() {
						logoutAllConfirm.Set(true)
					})
				})
			})
		})
	})

	platformAlertDialog(
		sh,
		logoutAllConfirm,
		"退出全部设备？",
		"此操作将撤销您在所有已登录设备上的登录状态，其他设备需要重新登录。",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "确认退出全部",
			Destructive: true,
			OnClick: func() {
				sh.ActiveRoute.Set(RouteChat)
				sh.PaletteState.Open.Set(false)
				sh.NewBotDialogOpen.Set(false)
				sh.ChatSearchOpen.Set(false)
				go sh.App.Logout(context.Background(), true)
			},
		},
	)
}

func renderGlobalMemoryTab(sh *ShellUI) {
	renderMemoryPanel(sh, protocol.MemoryScopeGlobal, nil, sh.App.GlobalMemory, false, "")
}

func renderPersonalUsageTab(sh *ShellUI) {
	periodIdx := ui.NewSignal(1) // 0=今日, 1=本月, 2=累计

	ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("用量").Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			renderIconButton(sh, "刷新用量", "刷新用量", "arrow.clockwise", svgRefresh, 14, false, func() {
				go func() { _ = sh.App.LoadMyUsage(context.Background()) }()
			})
		})

		ui.Dynamic(func() {
			usage := sh.App.MyUsage.Get()
			bots := sh.App.Bots.Get()
			curPeriod := periodIdx.Get()
			if usage == nil {
				insetGroup(func() {
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(28, 16),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Gap(12),
					).Children(func() {
						ui.Text("暂无用量记录").Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
						ghostActionBtn(sh, "加载用量", func() {
							go func() { _ = sh.App.LoadMyUsage(context.Background()) }()
						})
					})
				})
				return
			}

			// Section 1: Pure USD 3-Column Overview inside Inset Group (ZERO CNY, ZERO technical terms)
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader("费用概览（USD）", nil)
				renderInsetCostSelector([]metricCellData{
					{
						Label:    "今日",
						Value:    formatUSDMicros(usage.Today.Total.CostUSDMicros),
						Selected: curPeriod == 0,
						OnClick:  func() { periodIdx.Set(0) },
					},
					{
						Label:    "本月",
						Value:    formatUSDMicros(usage.ThisMonth.Total.CostUSDMicros),
						Selected: curPeriod == 1,
						OnClick:  func() { periodIdx.Set(1) },
					},
					{
						Label:    "累计",
						Value:    formatUSDMicros(usage.AllTime.Total.CostUSDMicros),
						Selected: curPeriod == 2,
						OnClick:  func() { periodIdx.Set(2) },
					},
				})
			})

			var active protocol.UsagePeriodSummary
			switch curPeriod {
			case 0:
				active = usage.Today
			case 2:
				active = usage.AllTime
			default:
				active = usage.ThisMonth
			}

			// Section 2: Per-bot pure USD distribution inside Inset Group
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader("按助手分布", nil)
				insetGroup(func() {
					if len(active.ByBot) == 0 {
						ui.Row().Style(s.Width(s.Fill), s.Padding(28, 16), s.Justify(s.Center)).Children(func() {
							ui.Text("暂无用量记录").Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
						})
						return
					}
					renderInsetUsageBotRows(active.ByBot, bots)
				})
			})
		})
	})
}

type metricCellData struct {
	Label    string
	Value    string
	Sub      string
	Selected bool
	OnClick  func()
}

func renderInsetCostSelector(cells []metricCellData) {
	insetGroup(func() {
		ui.Row().Style(s.Width(s.Fill), s.Padding(6), s.Gap(4)).Children(func() {
			for _, item := range cells {
				cell := item
				btn := ui.ButtonBase().
					Label(cell.Label).
					Style(
						s.Grow(1),
						s.MinWidth(0),
						s.Padding(14, 16),
						s.Radius(9),
						s.Background(s.Transparent),
						s.Align(s.Start),
						s.Justify(s.Start),
						s.Hover(s.Background(insetRowHoverColor())),
						ui.Animate(&ui.Transition{Colors: true, Shadow: true, Animation: animPress120}),
					)
				if cell.Selected {
					btn.Style(insetSelectedStyle(), s.Hover(s.Background(insetSelectedBgColor())))
				}
				if cell.OnClick != nil {
					btn.OnClick(cell.OnClick)
				}
				btn.Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(4), s.Align(s.Start)).Children(func() {
						ui.Text(cell.Label).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
						ui.Text(cell.Value).Style(s.FontSize(22), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), tnumAttr())
						if cell.Sub != "" {
							ui.Text(cell.Sub).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()), tnumAttr())
						}
					})
				})
			}
		})
	})
}

func renderProportionBarRow(label string, pct float32, barColor s.Color, val string, sub string) {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
		ui.Text(label).Style(s.Width(84), s.FontSize(12.5), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		ui.Box().Style(
			s.Grow(1),
			s.Height(6),
			s.Radius(99),
			s.Background(subtleFillColor()),
			s.Overflow(s.Clip),
		).Children(func() {
			if pct > 0 {
				ui.Box().Style(
					s.Width(s.Percent(pct)),
					s.Height(s.Fill),
					s.Radius(99),
					s.Background(barColor),
				)
			}
		})
		ui.Text(val).Style(
			s.Width(76),
			s.FontSize(12.5),
			s.FontWeight(s.Medium),
			s.TextAlign(s.End),
			s.TextColor(s.Palette.Text),
			tnumAttr(),
			s.NoShrink(true),
		)
		if sub != "" {
			ui.Text(sub).Style(
				s.Width(72),
				s.FontSize(12),
				s.TextAlign(s.End),
				s.TextColor(s.Palette.TextMuted),
				tnumAttr(),
				s.NoShrink(true),
			)
		}
	})
}

func renderInsetUsageBotRows(rows []protocol.BotUsageSummary, bots []protocol.BotDTO) {
	var totalMicros int64
	for _, r := range rows {
		totalMicros += r.Summary.CostUSDMicros
	}

	botsByID := make(map[string]protocol.BotDTO, len(bots))
	for _, b := range bots {
		botsByID[b.ID] = b
	}

	for idx, r := range rows {
		if idx > 0 {
			insetGroupDivider()
		}
		iconID := protocol.DefaultBotAvatarIcon
		colorID := protocol.DefaultBotAvatarColor
		if r.BotID != nil && *r.BotID != "" {
			if found, ok := botsByID[*r.BotID]; ok {
				iconID = protocol.NormalizeBotAvatarIcon(found.AvatarIcon)
				colorID = protocol.NormalizeBotAvatarColor(found.AvatarColor)
			}
		}

		pctText := ""
		if totalMicros > 0 {
			pct := float64(r.Summary.CostUSDMicros) * 100.0 / float64(totalMicros)
			pctText = fmt.Sprintf("%.0f%%", pct)
		}

		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(13, 16),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(12),
			s.Hover(s.Background(insetRowHoverColor())),
			ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(10), s.Grow(1), s.MinWidth(0)).Children(func() {
				renderBotAvatar(iconID, colorID, 22, 20)
				ui.Text(r.BotName).Style(s.FontSize(13.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text), s.SingleLine(true))
			})
			ui.Row().Style(s.Align(s.Center), s.Gap(10), s.NoShrink(true)).Children(func() {
				if pctText != "" {
					ui.Text(pctText).Style(s.FontSize(12), s.TextColor(textTertiaryColor()), tnumAttr())
				}
				ui.Text(formatUSDMicros(r.Summary.CostUSDMicros)).Style(
					s.FontSize(13.5),
					s.FontWeight(s.Medium),
					s.TextColor(s.Palette.Text),
					tnumAttr(),
				)
			})
		})
	}
}
