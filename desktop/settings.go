package main

import (
	"context"
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"

	"github.com/eloxt/fairy/shared/protocol"
)

func renderSettingsView(sh *ShellUI) {
	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
	).Children(func() {
		// Top header
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(12, 20),
			s.Background(s.Palette.Surface),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(12)).Children(func() {
				ui.Button("← 返回对话").OnClick(func() { sh.ActiveRoute.Set(RouteChat) })
				ui.Text("设置与用量").Style(s.FontSize(17), s.FontWeight(s.Bold))
			})
			ui.Button("刷新数据").OnClick(func() {
				go func() {
					_ = sh.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil)
					_ = sh.App.LoadMyUsage(context.Background())
				}()
			})
		})
		ui.Divider()

		ui.Column().Style(s.Grow(1), s.Width(s.Fill), s.Padding(16, 24), s.Gap(14)).Children(func() {
			ui.Tabs(sh.SettingsTab, "个人设置", "全局个人画像", "用量统计")
			ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill)).Children(func() {
				ui.TabPanels(
					sh.SettingsTab,
					func() { renderPersonalPrefsTab(sh) },
					func() { renderGlobalMemoryTab(sh) },
					func() { renderPersonalUsageTab(sh) },
				)
			})
		})
	})
}

func renderPersonalPrefsTab(sh *ShellUI) {
	serverInput := ui.NewSignal(sh.App.ServerURL.Peek())
	autoUpdate := ui.NewSignal(sh.App.AutoUpdate.Peek())
	initialKey, err := ui.ParseKeyShortcut(sh.App.GlobalShortcut.Peek())
	if err != nil || initialKey.IsZero() {
		initialKey = ui.KeyShortcut{Mods: ui.Cmd | ui.Shift, Key: ui.KeyF}
	}
	shortcutSig := ui.NewSignal(initialKey)
	statusMsg := ui.NewSignal("")

	ui.Column().Style(s.Width(s.Fill), s.MaxWidth(640), s.Gap(16), s.Padding(8, 0)).Children(func() {
		// Server & Shortcut Card
		ui.Column().Style(cardStyle(), s.Gap(12)).Children(func() {
			sectionTitle("连接与全局快捷键")
			ui.Column().Style(s.Gap(4)).Children(func() {
				ui.Text("Fairy Server 地址").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
				ui.TextInput(serverInput).Label("服务器地址").Placeholder("https://fairy.example.com")
			})

			ui.Column().Style(s.Gap(4)).Children(func() {
				ui.Text("全局唤起快捷键（默认 Cmd/Ctrl+Shift+F）").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
				ui.ShortcutRecorder(shortcutSig).Label("全局唤起快捷键")
			})

			ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
				ui.PrimaryButton("保存偏好设置").OnClick(func() {
					acc := shortcutSig.Peek().Accelerator()
					if acc == "" {
						acc = "CommandOrControl+Shift+F"
					}
					if err := sh.App.UpdatePrefs(strings.TrimSpace(serverInput.Peek()), acc, autoUpdate.Peek()); err != nil {
						statusMsg.Set("保存失败：" + err.Error())
						return
					}
					if sh.OnShortcutChanged != nil {
						if err := sh.OnShortcutChanged(acc); err != nil {
							statusMsg.Set("已保存，但系统快捷键注册提示：" + err.Error())
							return
						}
					}
					statusMsg.Set("偏好设置已保存")
				})
				ui.Show(func() bool { return statusMsg.Get() != "" }, func() {
					ui.Text(statusMsg).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
				})
			})
		})

		// Desktop Auto-Update Card
		ui.Column().Style(cardStyle(), s.Gap(10)).Children(func() {
			sectionTitle("桌面端自动更新")
			ui.Toggle(autoUpdate, "自动在后台检查新版本").OnChange(func() {
				on := autoUpdate.Peek()
				_ = sh.App.UpdatePrefs(sh.App.ServerURL.Peek(), sh.App.GlobalShortcut.Peek(), on)
				if sh.OnAutoUpdateSet != nil {
					sh.OnAutoUpdateSet(on)
				}
			})
			ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
				ui.Button("立即检查更新").OnClick(func() {
					if sh.OnCheckUpdates != nil {
						sh.OnCheckUpdates()
					} else {
						statusMsg.Set("当前为开发构建，未配置在线更新签名源")
					}
				})
				ui.Text("支持基于 GitHub Releases 的跨平台自动更新（开发构建自动降级提示）。").Style(
					s.FontSize(11),
					s.TextColor(s.Palette.TextMuted),
				)
			})
		})

		// Account Security Card
		ui.Column().Style(cardStyle(), s.Gap(10)).Children(func() {
			sectionTitle("账号与多端会话")
			ui.Text("Refresh Token 仅存储在操作系统原生钥匙串（Keychain / Credential Manager / Secret Service），绝不落盘明文。").Style(
				s.FontSize(12),
				s.TextColor(s.Palette.TextMuted),
			)
			ui.Row().Style(s.Gap(10)).Children(func() {
				ui.Button("退出当前设备").OnClick(func() {
					go sh.App.Logout(context.Background(), false)
				})
				ui.Button("退出全部已登录设备").Style(s.TextColor(s.Palette.Danger)).OnClick(func() {
					go sh.App.Logout(context.Background(), true)
				})
			})
		})
	})
}

func renderGlobalMemoryTab(sh *ShellUI) {
	ui.Column().Style(s.Width(s.Fill), s.MaxWidth(780), s.Padding(8, 0)).Children(func() {
		renderMemoryPanel(sh, protocol.MemoryScopeGlobal, nil, sh.App.GlobalMemory)
	})
}

func renderPersonalUsageTab(sh *ShellUI) {
	periodIdx := ui.NewSignal(1) // 0=Today, 1=ThisMonth, 2=AllTime
	showDetails := ui.NewSignal(false)

	ui.Column().Style(s.Width(s.Fill), s.MaxWidth(880), s.Gap(16), s.Padding(8, 0)).Children(func() {
		ui.Dynamic(func() {
			usage := sh.App.MyUsage.Get()
			if usage == nil {
				ui.Column().Style(cardStyle(), s.Gap(8)).Children(func() {
					ui.Text("暂无用量数据").Style(s.FontSize(14), s.FontWeight(s.Medium))
					ui.Button("加载我的用量").OnClick(func() {
						go func() { _ = sh.App.LoadMyUsage(context.Background()) }()
					})
				})
				return
			}

			// Top-level concise 3-period overview cards
			ui.Row().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				renderUsageMetricCard("今日费用", usage.Today.Total, periodIdx.Get() == 0, func() { periodIdx.Set(0) })
				renderUsageMetricCard("本月费用", usage.ThisMonth.Total, periodIdx.Get() == 1, func() { periodIdx.Set(1) })
				renderUsageMetricCard("历史累计", usage.AllTime.Total, periodIdx.Get() == 2, func() { periodIdx.Set(2) })
			})

			var active protocol.UsagePeriodSummary
			periodName := "本月"
			switch periodIdx.Get() {
			case 0:
				active = usage.Today
				periodName = "今日"
			case 2:
				active = usage.AllTime
				periodName = "历史累计"
			default:
				active = usage.ThisMonth
			}

			// Chart: Chat vs Background Memory cost comparison
			ui.Column().Style(cardStyle(), s.Gap(10)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Textf("%s费用结构：对话主费用 vs 后台记忆费用（汇率 1 USD = %.2f CNY）", periodName, usage.USDToCNYRate).Style(
						s.FontSize(13), s.FontWeight(s.Bold),
					)
					ui.Textf("总计 %s / %s", formatUSDMicros(active.Total.CostUSDMicros), formatCNYMicros(active.Total.CostCNYMicros)).Style(
						s.FontSize(12), s.TextColor(s.Palette.TextMuted),
					)
				})

				chatUSD := float64(active.ChatMain.CostUSDMicros) / 1_000_000.0
				bgUSD := float64(active.Background.CostUSDMicros) / 1_000_000.0
				maxVal := chatUSD
				if bgUSD > maxVal {
					maxVal = bgUSD
				}
				if maxVal <= 0 {
					maxVal = 0.01
				}
				xScale := chart.NewBand("对话主费用", "后台记忆费用").Padding(0.35, 0.2)
				yScale := chart.NewLinear(0, maxVal*1.2).Nice(4)
				yScale.Format = func(v float64) string { return fmt.Sprintf("$%.3f", v) }

				chart.Plot(chart.Axes{Left: yScale.Ticks(4), Bottom: xScale.Ticks(), Gap: 8}, func(area ui.Element) {
					chart.Rect(xScale.Band(0), yScale.Span(0, chatUSD)).
						Style(s.Background(s.Palette.Accent), s.Radius(4)).
						Tooltip("对话主费用：" + formatUSDMicros(active.ChatMain.CostUSDMicros))
					chart.Rect(xScale.Band(1), yScale.Span(0, bgUSD)).
						Style(s.Background(s.Palette.Success), s.Radius(4)).
						Tooltip("后台记忆费用：" + formatUSDMicros(active.Background.CostUSDMicros))
				}).Style(s.Width(s.Fill), s.Height(150))

				ui.Row().Style(s.Gap(18)).Children(func() {
					ui.Textf("对话主费用：%s (%s)", formatUSDMicros(active.ChatMain.CostUSDMicros), formatCNYMicros(active.ChatMain.CostCNYMicros)).Style(s.FontSize(12))
					ui.Textf("后台记忆费用：%s (%s)", formatUSDMicros(active.Background.CostUSDMicros), formatCNYMicros(active.Background.CostCNYMicros)).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
				})
			})

			// Expandable 4-dimensional Token & Cache Hit Rate details
			ui.Collapsible("展开 4 维 Token 与 Prompt Cache 命中率明细", showDetails, func() {
				t := active.Total
				ui.Row().Style(cardStyle(), s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(12)).Children(func() {
					renderTokenStat("Input Tokens", formatTokenCount(t.InputTokens))
					renderTokenStat("Cache Write", formatTokenCount(t.CacheWriteTokens))
					renderTokenStat("Cache Read", formatTokenCount(t.CacheReadTokens))
					renderTokenStat("Output Tokens", formatTokenCount(t.OutputTokens))
					renderTokenStat("缓存命中率", formatPercent(t.CacheHitRate))
					renderTokenStat("请求次数", fmt.Sprintf("%d", t.RequestCount))
				})
			})

			// Per-Bot usage ui.Table
			ui.Column().Style(cardStyle(), s.Gap(8)).Children(func() {
				sectionTitle("按 Bot 费用分布（" + periodName + "）")
				if len(active.ByBot) == 0 {
					ui.Text("该周期内暂无 Bot 消耗记录").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
				} else {
					cols := []ui.TableColumn{
						{Title: "Bot", Width: 200},
						{Title: "请求数", Width: 80, Align: s.End},
						{Title: "费用 (USD)", Width: 110, Align: s.End},
						{Title: "费用 (CNY)", Width: 110, Align: s.End},
						{Title: "缓存命中率", Width: 100, Align: s.End},
					}
					ui.Table(active.ByBot, func(r protocol.BotUsageSummary) string {
						if r.BotID != nil {
							return *r.BotID
						}
						return r.BotName
					}, cols, func(r protocol.BotUsageSummary, col int) {
						switch col {
						case 0:
							ui.Text(r.BotName)
						case 1:
							ui.Textf("%d", r.Summary.RequestCount)
						case 2:
							ui.Text(formatUSDMicros(r.Summary.CostUSDMicros))
						case 3:
							ui.Text(formatCNYMicros(r.Summary.CostCNYMicros))
						case 4:
							ui.Text(formatPercent(r.Summary.CacheHitRate))
						}
					}).Style(s.Width(s.Fill), s.Height(180))
				}
			})
		})
	})
}

func renderUsageMetricCard(title string, sum protocol.TokenUsageSummary, selected bool, onClick func()) {
	border := s.Palette.Border
	if selected {
		border = s.Palette.Accent
	}
	ui.Column().Style(
		cardStyle(),
		s.Grow(1),
		s.BorderColor(border),
		s.Gap(4),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	).OnClick(onClick).Children(func() {
		ui.Text(title).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		ui.Text(formatUSDMicros(sum.CostUSDMicros)).Style(s.FontSize(22), s.FontWeight(s.Bold))
		ui.Textf("%s · %d 次请求", formatCNYMicros(sum.CostCNYMicros), sum.RequestCount).Style(
			s.FontSize(11), s.TextColor(s.Palette.TextMuted),
		)
	})
}

func renderTokenStat(label, val string) {
	ui.Column().Style(s.Gap(2)).Children(func() {
		ui.Text(label).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
		ui.Text(val).Style(s.FontSize(15), s.FontWeight(s.Bold))
	})
}
