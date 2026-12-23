package main

import (
	"context"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

func renderSidebar(sh *ShellUI) {
	ctx := ui.Current()
	isMac := sh.IsMacOS()

	ui.Column().Style(
		s.Width(232),
		s.NoShrink(true),
		s.Height(s.Fill),
	).Children(func() {
		// Top Header: macOS 48pt traffic-light safe area (draggable) / Win11 42px heading + New Bot icon button
		if isMac {
			ui.Row().Style(s.Dynamic(func() s.Attr {
				left := float32(78)
				if ctx != nil {
					if tb := ctx.TitleBar().Get(); tb.Left > 0 {
						left = tb.Left + 10
					}
				}
				return s.Of(
					s.Width(s.Fill),
					s.Height(48),
					s.NoShrink(true),
					s.Padding(0, 10, 0, left),
					s.Align(s.Center),
					s.Justify(s.End),
					s.Gap(4),
				)
			})).DragWindow().Children(func() {
				renderIconButton(sh, "新建助手", "新建助手 ("+sh.ShortcutLabel("⌘N", "Ctrl+N")+")", "plus", svgPlus, 15, false, func() {
					sh.NewBotDialogOpen.Set(true)
				})
			})
		} else {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Height(42),
				s.NoShrink(true),
				s.Padding(0, 10, 0, 14),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
			).Children(func() {
				ui.Text("助手").Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				renderIconButton(sh, "新建助手", "新建助手 (Ctrl+N)", "plus", svgPlus, 15, false, func() {
					sh.NewBotDialogOpen.Set(true)
				})
			})
		}

		// Exception state: Offline banner only when offline
		ui.Show(sh.App.OfflineMode, func() {
			ui.Box().Style(s.Padding(0, 10, 8, 10)).Children(func() {
				flatInlineNotice(s.Palette.Warning, warnSoftColor(), "离线只读模式")
			})
		})

		// Command Palette Search Trigger Bar (right-aligned ⌘K / Ctrl+K)
		ui.Box().Style(s.Width(s.Fill), s.Padding(2, 10, 10, 10), s.NoShrink(true)).Children(func() {
			ui.ButtonBase().
				Label("搜索").
				Tooltip("快速切换与全局消息搜索 ("+sh.ShortcutLabel("⌘K", "Ctrl+K")+")").
				Style(
					s.Width(s.Fill),
					s.Padding(6, 9),
					s.Radius(sh.ControlRadius()),
					s.Background(subtleFillColor()),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(6),
					s.Hover(s.Background(s.Palette.SurfaceHover)),
				).
				OnClick(func() {
					sh.PaletteState.Open.Set(true)
				}).
				Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						renderIcon(sh, "magnifyingglass", svgSearch, 13, textTertiaryColor())
						ui.Text("搜索").Style(s.FontSize(12), s.TextColor(textTertiaryColor()))
					})
					ui.Text(sh.ShortcutLabel("⌘K", "Ctrl+K")).Style(
						s.FontSize(10.5),
						s.TextColor(textTertiaryColor()),
						tnumAttr(),
					)
				})
		})

		// Scrollable Bot List (single hairline divider between pinned & regular bots; NO section titles!)
		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
			ui.Dynamic(func() {
				allBots := sh.App.Bots.Get()
				selectedID := sh.App.SelectedBotID.Get()
				activeRoute := sh.ActiveRoute.Get()
				streamingMap := sh.App.StreamingBotIDs.Get()

				var pinned, regular []protocol.BotDTO
				for _, b := range allBots {
					if b.IsPinned {
						pinned = append(pinned, b)
					} else {
						regular = append(regular, b)
					}
				}

				ui.Column().Style(s.Width(s.Fill), s.Padding(0, 8, 8, 8), s.Gap(1)).Children(func() {
					for _, b := range pinned {
						renderSidebarBotItem(sh, b, activeRoute == RouteChat && b.ID == selectedID, streamingMap[b.ID])
					}
					if len(pinned) > 0 && len(regular) > 0 {
						ui.Box().Style(s.Width(s.Fill), s.Padding(6, 10)).Children(func() {
							hairlineDivider()
						})
					}
					for _, b := range regular {
						renderSidebarBotItem(sh, b, activeRoute == RouteChat && b.ID == selectedID, streamingMap[b.ID])
					}
					if len(pinned) == 0 && len(regular) == 0 {
						ui.Text("暂无助手").Style(
							s.FontSize(12),
							s.TextColor(textTertiaryColor()),
							s.Padding(16, 10),
						)
					}
				})
			})
		})

		// Bottom Footer separated by 1px hairline
		ui.Column().Style(
			s.Width(s.Fill),
			s.BorderWidth(1, 0, 0, 0),
			s.BorderColor(s.Palette.Border),
			s.Padding(7, 8, 8, 8),
			s.Gap(1),
			s.NoShrink(true),
		).Children(func() {
			// Settings entry (explicitly Justify(Start) because ButtonBase defaults to Justify(Center))
			ui.ButtonBase().
				Label("设置").
				Style(
					s.Width(s.Fill),
					s.Padding(6, 9),
					s.Radius(sh.ControlRadius()),
					s.Align(s.Center),
					s.Justify(s.Start),
					s.Gap(8),
					s.Hover(s.Background(s.Palette.SurfaceHover)),
				).
				OnClick(func() {
					sh.ActiveRoute.Set(RouteSettings)
					go func() {
						_ = sh.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil)
						_ = sh.App.LoadMyUsage(context.Background())
					}()
				}).
				Children(func() {
					renderIcon(sh, "gearshape", svgSettings, 14, s.Palette.TextMuted)
					ui.Text("设置").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
				})

			// Admin entry (strictly RBAC-gated: owner/admin only; quiet right-aligned pending count)
			ui.Show(func() bool {
				u := sh.App.CurrentUser.Get()
				return u != nil && u.Role.IsAdmin()
			}, func() {
				ui.ButtonBase().
					Label("管理后台").
					Style(
						s.Width(s.Fill),
						s.Padding(6, 9),
						s.Radius(sh.ControlRadius()),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(8),
						s.Hover(s.Background(s.Palette.SurfaceHover)),
					).
					OnClick(func() {
						sh.ActiveRoute.Set(RouteAdmin)
						go func() { _ = sh.App.LoadAdminAll(context.Background()) }()
					}).
					Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
							renderIcon(sh, "shield", svgShield, 14, s.Palette.TextMuted)
							ui.Text("管理后台").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
						})
						ui.Dynamic(func() {
							if n := pendingUserCount(sh.App.AdminUsers.Get()); n > 0 {
								ui.Textf("%d", n).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr())
							}
						})
					})
			})

			// Current user strip: Avatar + Nickname + Logout icon (NO raw English role label!)
			ui.Dynamic(func() {
				u := sh.App.CurrentUser.Get()
				if u == nil {
					return
				}
				initial := botAvatarGlyph("", u.Nickname)
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Padding(6, 4, 2, 9),
					s.Gap(8),
				).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Box().Style(
							s.Size(22),
							s.Radius(999),
							s.Background(s.Palette.Selection),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
						).Children(func() {
							ui.Text(initial).Style(s.FontSize(10.5), s.FontWeight(s.Bold), s.TextColor(s.Palette.Accent))
						})
						ui.Text(u.Nickname).Style(
							s.FontSize(12),
							s.FontWeight(s.Medium),
							s.TextColor(s.Palette.Text),
							s.SingleLine(true),
							s.Grow(1),
						)
					})
					renderIconButton(sh, "退出登录", "退出登录", "rectangle.portrait.and.arrow.right", svgLogout, 13.5, false, func() {
						go sh.App.Logout(context.Background(), false)
					})
				})
			})
		})
	})
}

func renderSidebarBotItem(sh *ShellUI, bot protocol.BotDTO, selected, streaming bool) {
	b := bot
	isMac := sh.IsMacOS()
	timeText := ""
	if b.LastMessageAt != nil {
		timeText = formatShortTime(*b.LastMessageAt)
	}
	preview := truncateText(b.LastMessagePreview, 24)
	if preview == "" {
		preview = truncateText(b.Bio, 24)
	}

	bg := s.Transparent
	nameWeight := s.Medium
	if selected {
		bg = activeNavBg()
		nameWeight = s.Semibold
	}

	ui.Row().Style(
		s.Width(s.Fill),
		s.Padding(7, 9),
		s.Radius(sh.ControlRadius()),
		s.Gap(9),
		s.Align(s.Center),
		s.Background(bg),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	).OnClick(func() {
		sh.ActiveRoute.Set(RouteChat)
		go func() { _ = sh.App.SelectBot(context.Background(), b.ID) }()
	}).ContextMenu(func(m *ui.Menu) {
		pinLabel := "置顶助手"
		if b.IsPinned {
			pinLabel = "取消置顶"
		}
		m.Item(pinLabel).OnClick(func() {
			next := !b.IsPinned
			go func() {
				_, _ = sh.App.UpdateBot(context.Background(), b.ID, protocol.UpdateBotRequest{IsPinned: &next})
			}()
		})
		m.Item("记忆与设置").OnClick(func() {
			sh.ActiveRoute.Set(RouteChat)
			sh.InspectorOpen.Set(true)
			go func() { _ = sh.App.SelectBot(context.Background(), b.ID) }()
		})
	}).Children(func() {
		// Windows 11 3px left accent vertical bar on selected item
		if !isMac {
			barCol := s.Transparent
			if selected {
				barCol = s.Palette.Accent
			}
			ui.Box().Style(s.Width(3), s.Height(18), s.Radius(99), s.Background(barCol), s.NoShrink(true))
		}

		renderBotAvatar(sh, b.ID, b.Avatar, b.Name, 28, false)

		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
				ui.Text(b.Name).Style(
					s.FontSize(12.5),
					s.FontWeight(nameWeight),
					s.TextColor(s.Palette.Text),
					s.SingleLine(true),
					s.Grow(1),
				)
				if streaming {
					statusDot(s.Palette.Accent).Tooltip("生成中")
				} else if timeText != "" {
					ui.Text(timeText).Style(
						s.FontSize(10.5),
						s.TextColor(textTertiaryColor()),
						tnumAttr(),
						s.NoShrink(true),
					)
				}
			})
			ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
				ui.Text(preview).Style(
					s.FontSize(11.5),
					s.TextColor(textTertiaryColor()),
					s.SingleLine(true),
					s.Grow(1),
				)
				if b.UnreadCount > 0 {
					statusDot(s.Palette.Accent).Label("未读")
				}
			})
		})
	})
}

func renderNewBotDialog(sh *ShellUI) {
	name := ui.NewSignal("")
	avatar := ui.NewSignal("")
	bio := ui.NewSignal("")
	sysPrompt := ui.NewSignal("")
	selectedModelID := ui.NewSignal("")
	autoMemory := ui.NewSignal(true)
	pinned := ui.NewSignal(false)
	errMsg := ui.NewSignal("")
	saving := ui.NewSignal(false)

	ui.Dialog(sh.NewBotDialogOpen, func(panel ui.Element) {
		panel.Style(s.Width(460), s.MaxHeight(560), s.Padding(20), s.Gap(12))
		ui.Text("新建助手").Style(s.FontSize(16), s.FontWeight(s.Semibold))

		ui.Show(func() bool { return errMsg.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), errMsg)
		})

		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(410)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12), s.Padding(2, 0)).Children(func() {
				ui.Form(func() {
					ui.Field("名称", func() {
						ui.TextInput(name).Placeholder("例如：英语教练 / Go 架构助手").Style(s.Width(s.Fill))
					})
					ui.Field("头像字符", func() {
						ui.TextInput(avatar).Placeholder("留空则取名称首字").Style(s.Width(s.Fill))
					})
					ui.Field("简介", func() {
						ui.TextInput(bio).Placeholder("选填").Style(s.Width(s.Fill))
					})
					ui.Field("模型", func() {
						ui.Dynamic(func() {
							models := sh.App.Models.Get()
							ids := []string{""}
							idToLabel := map[string]string{"": "跟随平台默认"}
							for _, m := range models {
								if m.IsEnabled && m.Provider != protocol.ProviderEmbedding {
									ids = append(ids, m.ID)
									idToLabel[m.ID] = m.DisplayName
								}
							}
							ui.SelectNamed(selectedModelID, ids, func(v string) string {
								if lbl, ok := idToLabel[v]; ok {
									return lbl
								}
								return "跟随平台默认"
							}).Style(s.Width(s.Fill))
						})
					})
					ui.Field("System Prompt", func() {
						ui.TextArea(sysPrompt).Lines(3, 6).Placeholder("人设、语气或输出偏好").Style(s.Width(s.Fill))
					})
				})

				kvRow("自动记忆", func() {
					ui.Switch(autoMemory, "")
				})
				kvRow("侧栏置顶", func() {
					ui.Switch(pinned, "")
				})
			})
		})

		dialogFooter(sh,
			func() {
				ghostActionBtn(sh, "取消", func() {
					errMsg.Set("")
					sh.NewBotDialogOpen.Set(false)
				})
			},
			func() {
				primaryActionBtn(sh, "创建", saving, func() {
					trimmed := strings.TrimSpace(name.Peek())
					if trimmed == "" {
						errMsg.Set("请输入助手名称")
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
					if mid := strings.TrimSpace(selectedModelID.Peek()); mid != "" {
						req.ModelID = &mid
					}
					go func() {
						_, err := sh.App.CreateBot(context.Background(), req)
						sh.App.RunOnUI(func() {
							saving.Set(false)
							if err != nil {
								errMsg.Set(err.Error())
								return
							}
							name.Set("")
							avatar.Set("")
							bio.Set("")
							sysPrompt.Set("")
							selectedModelID.Set("")
							sh.NewBotDialogOpen.Set(false)
							sh.ActiveRoute.Set(RouteChat)
						})
					}()
				})
			},
		)
	})
}
