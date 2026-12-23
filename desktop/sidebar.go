package main

import (
	"context"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

func renderSidebar(sh *ShellUI) {
	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Surface),
		s.BorderWidth(0, 1, 0, 0),
		s.BorderColor(s.Palette.Border),
		s.Padding(12),
		s.Gap(10),
	).Children(func() {
		// Header: Brand + Offline indicator + New Bot
		ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Text("Fairy").Style(s.FontSize(17), s.FontWeight(s.Bold))
				ui.Show(sh.App.OfflineMode, func() {
					ui.Badge("离线只读").Style(s.Background(s.Palette.Warning), s.TextColor(s.Palette.InverseText))
				})
			})
			ui.Row().Style(s.Gap(4)).Children(func() {
				ui.Button("⌘K").Tooltip("快速切换与全局消息搜索").OnClick(func() {
					sh.PaletteState.Open.Set(true)
				})
				ui.PrimaryButton("+ Bot").Label("新建 Bot").OnClick(func() {
					sh.NewBotDialogOpen.Set(true)
				})
			})
		})

		// Bot SearchField
		ui.SearchField(sh.App.BotSearchQuery).Placeholder("筛选 Bot…").Label("筛选 Bot")

		// Scrollable Bot list (Pinned + All)
		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill)).Children(func() {
			ui.Dynamic(func() {
				allBots := sh.App.Bots.Get()
				query := strings.ToLower(strings.TrimSpace(sh.App.BotSearchQuery.Get()))
				selectedID := sh.App.SelectedBotID.Get()
				activeRoute := sh.ActiveRoute.Get()
				streamingMap := sh.App.StreamingBotIDs.Get()

				var pinned, regular []protocol.BotDTO
				for _, b := range allBots {
					if query != "" && !strings.Contains(strings.ToLower(b.Name), query) &&
						!strings.Contains(strings.ToLower(b.Bio), query) {
						continue
					}
					if b.IsPinned {
						pinned = append(pinned, b)
					} else {
						regular = append(regular, b)
					}
				}

				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					if len(pinned) > 0 {
						sectionTitle("置顶").Style(s.Padding(4, 6))
						for _, b := range pinned {
							renderSidebarBotItem(sh, b, activeRoute == RouteChat && b.ID == selectedID, streamingMap[b.ID])
						}
					}
					if len(regular) > 0 {
						if len(pinned) > 0 {
							sectionTitle("全部助手").Style(s.Padding(8, 6, 4, 6))
						}
						for _, b := range regular {
							renderSidebarBotItem(sh, b, activeRoute == RouteChat && b.ID == selectedID, streamingMap[b.ID])
						}
					}
					if len(pinned) == 0 && len(regular) == 0 {
						ui.Text("暂无匹配的 Bot").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.Padding(16, 8))
					}
				})
			})
		})

		ui.Divider()

		// Bottom navigation: Settings & Usage + Admin (strictly RBAC-gated)
		ui.Column().Style(s.Gap(6)).Children(func() {
			ui.Button("设置与用量").Style(
				s.Width(s.Fill),
				s.When(func() bool { return sh.ActiveRoute.Get() == RouteSettings },
					s.Background(s.Palette.Accent),
					s.TextColor(s.Palette.AccentText),
				),
			).OnClick(func() {
				sh.ActiveRoute.Set(RouteSettings)
				go func() {
					_ = sh.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil)
					_ = sh.App.LoadMyUsage(context.Background())
				}()
			})

			// RBAC: Admin entry MUST ONLY render for owner / admin
			ui.Show(func() bool {
				u := sh.App.CurrentUser.Get()
				return u != nil && u.Role.IsAdmin()
			}, func() {
				ui.Button("管理员后台").Style(
					s.Width(s.Fill),
					s.When(func() bool { return sh.ActiveRoute.Get() == RouteAdmin },
						s.Background(s.Palette.Accent),
						s.TextColor(s.Palette.AccentText),
					),
				).OnClick(func() {
					sh.ActiveRoute.Set(RouteAdmin)
					go func() { _ = sh.App.LoadAdminAll(context.Background()) }()
				})
			})

			// Current user footer
			ui.Dynamic(func() {
				u := sh.App.CurrentUser.Get()
				if u == nil {
					return
				}
				ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.PaddingTop(4)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Avatar(u.Nickname, nil).Style(s.Size(26))
						ui.Column().Style(s.Gap(1)).Children(func() {
							ui.Text(u.Nickname).Style(s.FontSize(12), s.FontWeight(s.Medium), s.SingleLine(true))
							ui.Text(string(u.Role)).Style(s.FontSize(10), s.TextColor(s.Palette.TextMuted))
						})
					})
					ui.Button("退出").OnClick(func() {
						go sh.App.Logout(context.Background(), false)
					})
				})
			})
		})
	})

	// New Bot Modal Dialog
	renderNewBotDialog(sh)
}

func renderSidebarBotItem(sh *ShellUI, bot protocol.BotDTO, selected, streaming bool) {
	b := bot
	avatarLabel := b.Avatar
	if strings.TrimSpace(avatarLabel) == "" {
		avatarLabel = b.Name
	}
	timeText := ""
	if b.LastMessageAt != nil {
		timeText = formatShortTime(*b.LastMessageAt)
	}
	preview := truncateText(b.LastMessagePreview, 24)
	if preview == "" {
		preview = truncateText(b.Bio, 24)
	}
	if preview == "" {
		preview = "开始新对话…"
	}

	bg := s.Palette.Surface
	fg := s.Palette.Text
	muted := s.Palette.TextMuted
	if selected {
		bg = s.Palette.Selection
	}

	ui.Row().Style(
		s.Width(s.Fill),
		s.Padding(8, 10),
		s.Radius(8),
		s.Gap(10),
		s.Align(s.Center),
		s.Background(bg),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	).OnClick(func() {
		sh.ActiveRoute.Set(RouteChat)
		go func() { _ = sh.App.SelectBot(context.Background(), b.ID) }()
	}).ContextMenu(func(m *ui.Menu) {
		pinLabel := "置顶 Bot"
		if b.IsPinned {
			pinLabel = "取消置顶"
		}
		m.Item(pinLabel).OnClick(func() {
			next := !b.IsPinned
			go func() {
				_, _ = sh.App.UpdateBot(context.Background(), b.ID, protocol.UpdateBotRequest{IsPinned: &next})
			}()
		})
		m.Item("打开 Bot 信息与记忆面板").OnClick(func() {
			sh.ActiveRoute.Set(RouteChat)
			sh.InspectorOpen.Set(true)
			go func() { _ = sh.App.SelectBot(context.Background(), b.ID) }()
		})
	}).Children(func() {
		ui.Avatar(avatarLabel, nil).Style(s.Size(34), s.NoShrink(true))
		ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(4)).Children(func() {
				ui.Text(b.Name).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(fg), s.SingleLine(true))
				ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
					if streaming {
						ui.Spinner().Style(s.Size(12)).Label("生成中")
					}
					if timeText != "" {
						ui.Text(timeText).Style(s.FontSize(10), s.TextColor(muted))
					}
				})
			})
			ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
				ui.Text(preview).Style(s.FontSize(11), s.TextColor(muted), s.SingleLine(true), s.Grow(1))
				if b.UnreadCount > 0 {
					ui.Badge(formatTokenCount(b.UnreadCount)).Style(
						s.Background(s.Palette.Accent),
						s.TextColor(s.Palette.AccentText),
					)
				}
			})
		})
	})
}

func renderNewBotDialog(sh *ShellUI) {
	name := ui.NewSignal("")
	avatar := ui.NewSignal("✨")
	bio := ui.NewSignal("")
	sysPrompt := ui.NewSignal("")
	selectedModelName := ui.NewSignal("系统默认模型")
	autoMemory := ui.NewSignal(true)
	pinned := ui.NewSignal(false)
	errMsg := ui.NewSignal("")
	saving := ui.NewSignal(false)

	ui.Dialog(sh.NewBotDialogOpen, func(panel ui.Element) {
		panel.Style(s.Width(460), s.Padding(20), s.Gap(12))
		ui.Text("新建 Bot").Style(s.FontSize(18), s.FontWeight(s.Bold))

		ui.Show(func() bool { return errMsg.Get() != "" }, func() {
			ui.Text(errMsg).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
		})

		ui.Row().Style(s.Gap(10)).Children(func() {
			ui.TextInput(avatar).Placeholder("✨").Label("头像").Style(s.Width(72))
			ui.TextInput(name).Placeholder("例如：英语口语教练 / Go 架构师").Label("名称").Style(s.Grow(1))
		})
		ui.TextInput(bio).Placeholder("简短描述该助手的角色与专长").Label("简介")
		ui.TextArea(sysPrompt).Lines(3, 6).Placeholder("系统提示词（人设、语气、输出偏好…）").Label("System Prompt")

		models := sh.App.Models.Get()
		modelNames := []string{"系统默认模型"}
		nameToID := map[string]string{}
		for _, m := range models {
			if m.IsEnabled && m.Provider != protocol.ProviderEmbedding {
				modelNames = append(modelNames, m.DisplayName)
				nameToID[m.DisplayName] = m.ID
			}
		}
		ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
			ui.Text("绑定模型").Style(s.FontSize(13))
			ui.Select(selectedModelName, modelNames).Style(s.Grow(1))
		})

		ui.Toggle(autoMemory, "开启自动记忆提取（独立记忆空间）")
		ui.Checkbox(pinned, "创建后置顶显示")

		ui.Row().Style(s.Justify(s.End), s.Gap(8), s.MarginTop(8)).Children(func() {
			ui.Button("取消").OnClick(func() {
				sh.NewBotDialogOpen.Set(false)
			})
			ui.PrimaryButton("创建").Disabled(saving).OnClick(func() {
				trimmed := strings.TrimSpace(name.Peek())
				if trimmed == "" {
					errMsg.Set("请输入 Bot 名称")
					return
				}
				errMsg.Set("")
				saving.Set(true)
				auto := autoMemory.Peek()
				req := protocol.CreateBotRequest{
					Name:              trimmed,
					Avatar:            strings.TrimSpace(avatar.Peek()),
					Bio:               strings.TrimSpace(bio.Peek()),
					SystemPrompt:      sysPrompt.Peek(),
					AutoMemoryEnabled: &auto,
					IsPinned:          pinned.Peek(),
				}
				if id, ok := nameToID[selectedModelName.Peek()]; ok {
					req.ModelID = &id
				}
				go func() {
					bot, err := sh.App.CreateBot(context.Background(), req)
					sh.App.RunOnUI(func() {
						saving.Set(false)
						if err != nil {
							errMsg.Set(err.Error())
							return
						}
						name.Set("")
						bio.Set("")
						sysPrompt.Set("")
						sh.NewBotDialogOpen.Set(false)
						sh.ActiveRoute.Set(RouteChat)
						go func() { _ = sh.App.SelectBot(context.Background(), bot.ID) }()
					})
				}()
			})
		})
	})
}
