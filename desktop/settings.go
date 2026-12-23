package main

import (
	"context"
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

func renderSettingsView(sh *ShellUI) {
	ctx := ui.Current()
	isMac := sh.IsMacOS()

	ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		// Left 204px Docked Settings Navigation Rail (hides Bot list!)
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
					ui.Text("设置").Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				})
			}

			ui.Column().Style(s.Width(s.Fill), s.Padding(4, 8), s.Gap(2)).Children(func() {
				// Back to Chat button
				ui.ButtonBase().
					Label("返回").
					Style(
						s.Width(s.Fill),
						s.Padding(7, 10),
						s.Radius(sh.ControlRadius()),
						s.Align(s.Center),
						s.Justify(s.Start),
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

		// Right Flush Content Surface
		renderMainSurface(sh, func() {
			ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Box().Style(s.Width(s.Fill), s.Padding(26, 34)).Children(func() {
					ui.Box().Style(s.Width(s.Fill), s.MaxWidth(640)).Children(func() {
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

	ui.Column().Style(s.Width(s.Fill), s.Gap(0)).Children(func() {
		ui.Text("通用").Style(s.FontSize(18), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), s.MarginBottom(16))

		// Flat Hairline Key-Value Settings Rows (ZERO cards, ZERO helper subtexts!)
		kvRow("外观", func() {
			ui.Segmented(appearanceIdx, "自动", "浅色", "深色").Label("外观模式").Style(s.Width(210))
		})

		kvRow("自动更新", func() {
			textLinkBtn("检查更新", s.Palette.Accent, func() {
				if sh.OnCheckUpdates != nil {
					sh.OnCheckUpdates()
				} else {
					statusMsg.Set("当前为开发构建，未配置在线更新签名源")
				}
			})
			ui.Switch(autoUpdate, "").Label("自动更新")
		})

		kvRow("服务器地址", func() {
			ui.TextInput(serverInput).Label("服务器地址").Placeholder("https://fairy.example.com").Style(s.Width(260))
		})

		kvRow("全局快捷键", func() {
			ui.ShortcutRecorder(shortcutSig).Label("全局快捷键")
		})

		// Save row
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Padding(16, 0)).Children(func() {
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

		hairlineDivider()

		resetOverlays := func() {
			sh.ActiveRoute.Set(RouteChat)
			sh.PaletteState.Open.Set(false)
			sh.NewBotDialogOpen.Set(false)
			sh.ChatSearchOpen.Set(false)
		}

		// Session sign-out actions (secondary confirm on Logout All Devices)
		ui.Row().Style(s.Align(s.Center), s.Gap(10), s.PaddingTop(18)).Children(func() {
			ghostActionBtn(sh, "退出当前设备", func() {
				resetOverlays()
				go sh.App.Logout(context.Background(), false)
			})
			dangerSoftBtn(sh, "退出全部设备", func() {
				logoutAllConfirm.Set(true)
			})
		})
	})

	platformAlertDialog(
		sh,
		logoutAllConfirm,
		"退出全部设备？",
		"此操作将撤销您在所有已登录设备上的会话令牌，其他设备需要重新登录。",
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
	renderMemoryPanel(sh, protocol.MemoryScopeGlobal, nil, sh.App.GlobalMemory, false)
}

func renderPersonalUsageTab(sh *ShellUI) {
	periodIdx := ui.NewSignal(1) // 0=今日, 1=本月, 2=累计
	showTokenDetails := ui.NewSignal(false)

	ui.Column().Style(s.Width(s.Fill), s.Gap(20)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("用量").Style(s.FontSize(18), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			renderIconButton(sh, "刷新用量", "刷新用量", "arrow.clockwise", svgRefresh, 14, false, func() {
				go func() { _ = sh.App.LoadMyUsage(context.Background()) }()
			})
		})

		ui.Dynamic(func() {
			usage := sh.App.MyUsage.Get()
			if usage == nil {
				ui.Row().Style(s.Align(s.Center), s.Gap(12), s.Padding(12, 0)).Children(func() {
					ui.Text("暂无用量数据").Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
					ghostActionBtn(sh, "加载用量", func() {
						go func() { _ = sh.App.LoadMyUsage(context.Background()) }()
					})
				})
				return
			}

			// Horizontal 3-Column Metric Strip with vertical 1px hairlines & bottom accent underline
			renderMetricStrip([]metricCellData{
				{
					Label:    "今日",
					Value:    formatUSDMicros(usage.Today.Total.CostUSDMicros),
					Sub:      formatCNYMicros(usage.Today.Total.CostCNYMicros),
					Selected: periodIdx.Get() == 0,
					OnClick:  func() { periodIdx.Set(0) },
				},
				{
					Label:    "本月",
					Value:    formatUSDMicros(usage.ThisMonth.Total.CostUSDMicros),
					Sub:      formatCNYMicros(usage.ThisMonth.Total.CostCNYMicros),
					Selected: periodIdx.Get() == 1,
					OnClick:  func() { periodIdx.Set(1) },
				},
				{
					Label:    "累计",
					Value:    formatUSDMicros(usage.AllTime.Total.CostUSDMicros),
					Sub:      formatCNYMicros(usage.AllTime.Total.CostCNYMicros),
					Selected: periodIdx.Get() == 2,
					OnClick:  func() { periodIdx.Set(2) },
				},
			})

			var active protocol.UsagePeriodSummary
			switch periodIdx.Get() {
			case 0:
				active = usage.Today
			case 2:
				active = usage.AllTime
			default:
				active = usage.ThisMonth
			}

			// Cost Composition Progress Bars (ZERO cards!)
			ui.Column().Style(
				s.Width(s.Fill),
				s.PaddingBottom(20),
				s.BorderWidth(0, 0, 1, 0),
				s.BorderColor(s.Palette.Border),
				s.Gap(10),
			).Children(func() {
				flatSectionHead("费用构成", func() {
					ui.Textf("缓存命中 %s", formatPercent(active.Total.CacheHitRate)).Style(
						s.FontSize(11.5), s.TextColor(textTertiaryColor()), tnumAttr(),
					)
				})
				totalMicros := active.ChatMain.CostUSDMicros + active.Background.CostUSDMicros
				chatPct := float32(0)
				bgPct := float32(0)
				if totalMicros > 0 {
					chatPct = float32(active.ChatMain.CostUSDMicros) * 100 / float32(totalMicros)
					bgPct = float32(active.Background.CostUSDMicros) * 100 / float32(totalMicros)
				}
				renderProportionBarRow("对话", chatPct, s.Palette.Accent, formatUSDMicros(active.ChatMain.CostUSDMicros))
				renderProportionBarRow("记忆与检索", bgPct, s.Palette.Warning, formatUSDMicros(active.Background.CostUSDMicros))
			})

			// Per-Bot Hairline Table + Expandable 4D Token Breakdown
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				flatSectionHead("按助手", func() {
					textLinkBtn("4 维 Token 明细", s.Palette.Accent, func() {
						showTokenDetails.Set(!showTokenDetails.Peek())
					})
				})

				ui.Show(showTokenDetails, func() {
					t := active.Total
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(10, 0),
						s.BorderWidth(0, 0, 1, 0),
						s.BorderColor(s.Palette.Border),
						s.Justify(s.SpaceBetween),
						s.Wrap(true),
						s.Gap(14),
					).Children(func() {
						renderTokenStat("输入", formatTokenCount(t.InputTokens))
						renderTokenStat("缓存写入", formatTokenCount(t.CacheWriteTokens))
						renderTokenStat("缓存读取", formatTokenCount(t.CacheReadTokens))
						renderTokenStat("输出", formatTokenCount(t.OutputTokens))
						renderTokenStat("请求次数", fmt.Sprintf("%d", t.RequestCount))
					})
				})

				if len(active.ByBot) == 0 {
					ui.Text("该周期内暂无消耗记录").Style(s.FontSize(12), s.TextColor(textTertiaryColor()), s.Padding(8, 0))
				} else {
					renderHairlineUsageBotTable(active.ByBot)
				}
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

func renderMetricStrip(cells []metricCellData) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.BorderWidth(1, 0, 1, 0),
		s.BorderColor(s.Palette.Border),
	).Children(func() {
		for idx, c := range cells {
			cell := c
			rightBorder := float32(1)
			if idx == len(cells)-1 {
				rightBorder = 0
			}
			padLeft := float32(16)
			if idx == 0 {
				padLeft = 2
			}
			col := ui.Column().Style(
				s.Grow(1),
				s.MinWidth(0),
				s.BorderWidth(0, rightBorder, 0, 0),
				s.BorderColor(s.Palette.Border),
			)
			if cell.OnClick != nil {
				col.Style(s.Hover(s.Background(s.Palette.SurfaceHover))).OnClick(cell.OnClick)
			}
			col.Children(func() {
				ui.Column().Style(s.Padding(14, 14, 12, padLeft), s.Gap(2)).Children(func() {
					ui.Text(cell.Label).Style(s.FontSize(11.5), s.TextColor(s.Palette.TextMuted))
					ui.Text(cell.Value).Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), tnumAttr())
					if cell.Sub != "" {
						ui.Text(cell.Sub).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr())
					}
				})
				lineCol := s.Transparent
				if cell.Selected {
					lineCol = s.Palette.Accent
				}
				ui.Box().Style(s.Width(s.Fill), s.Height(2), s.Background(lineCol))
			})
		}
	})
}

func renderProportionBarRow(label string, pct float32, barColor s.Color, val string) {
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
			s.Width(68),
			s.FontSize(12.5),
			s.FontWeight(s.Medium),
			s.TextAlign(s.End),
			s.TextColor(s.Palette.Text),
			tnumAttr(),
			s.NoShrink(true),
		)
	})
}

func renderHairlineUsageBotTable(rows []protocol.BotUsageSummary) {
	// Header row
	ui.Row().Style(
		s.Width(s.Fill),
		s.Padding(6, 0, 8, 0),
		s.BorderWidth(0, 0, 1, 0),
		s.BorderColor(s.Palette.Border),
		s.Gap(8),
	).Children(func() {
		ui.Text("助手").Style(s.Grow(1), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()))
		ui.Text("请求").Style(s.Width(64), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
		ui.Text("缓存命中").Style(s.Width(76), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
		ui.Text("费用").Style(s.Width(96), s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
	})

	for idx, r := range rows {
		bw := s.BorderWidth(0, 0, 1, 0)
		if idx == len(rows)-1 {
			bw = s.BorderWidth(0)
		}
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(10, 0),
			bw,
			s.BorderColor(s.Palette.Border),
			s.Align(s.Center),
			s.Gap(8),
		).Children(func() {
			ui.Text(r.BotName).Style(s.Grow(1), s.FontSize(12.5), s.TextColor(s.Palette.Text), s.SingleLine(true))
			ui.Textf("%d", r.Summary.RequestCount).Style(s.Width(64), s.FontSize(12.5), s.TextAlign(s.End), tnumAttr())
			ui.Text(formatPercent(r.Summary.CacheHitRate)).Style(s.Width(76), s.FontSize(12.5), s.TextAlign(s.End), tnumAttr())
			ui.Text(formatUSDMicros(r.Summary.CostUSDMicros)).Style(s.Width(96), s.FontSize(12.5), s.FontWeight(s.Medium), s.TextAlign(s.End), tnumAttr())
		})
	}
}

func renderTokenStat(label, val string) {
	ui.Column().Style(s.Gap(2)).Children(func() {
		ui.Text(label).Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
		ui.Text(val).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), tnumAttr())
	})
}
