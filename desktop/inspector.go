package main

import (
	"context"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

type inspectorHeroMeta struct {
	ID        string
	Name      string
	Avatar    string
	IsDefault bool
}

func renderInspector(sh *ShellUI, animateEnter bool) {
	deleteConfirmOpen := ui.NewSignal(false)

	// Subscribe only to active bot ID presence so background unread refreshes on Bots
	// never tear down active form edits or open memory dialogs.
	activeBotID := ui.NewMemo(func() string {
		id := sh.App.SelectedBotID.Get()
		if id == "" {
			return ""
		}
		for _, b := range sh.App.Bots.Get() {
			if b.ID == id {
				return b.ID
			}
		}
		return ""
	})

	// V4.1 Motion #2: Smooth 240ms right Inspector collapse/expand (s.Collapse(true) + Opacity).
	col := ui.Column().Style(
		s.Width(272),
		s.NoShrink(true),
		s.Height(s.Fill),
		s.Background(inspectorSurfaceColor()),
		s.BorderWidth(0, 0, 0, 1),
		s.BorderColor(s.Palette.Border),
		s.Overflow(s.Clip),
		ui.Animate(&ui.Transition{Width: true, Opacity: true, Animation: animInspector240}),
		s.Exit(s.Collapse(true), s.Opacity(0)),
	)
	if animateEnter {
		col.Style(s.Enter(s.Collapse(true), s.Opacity(0)))
	}
	col.Children(func() {
		// Top 52px bar: Left circular ⚙ (toggles 记忆/设置), Right circular × (collapses Inspector)
		topBar := ui.Row().Style(
			s.Width(s.Fill),
			s.Height(52),
			s.NoShrink(true),
			s.Padding(0, 14),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
		)
		if sh.IsMacOS() {
			topBar.DragWindow()
		}
		topBar.Children(func() {
			ui.Dynamic(func() {
				inConfig := sh.InspectorTab.Get() == InspectorTabConfig
				renderCircleIconBtn(sh, "切换助手设置", "助手设置", "gearshape", svgSettings, 14, inConfig, false, func() {
					if sh.InspectorTab.Peek() == InspectorTabConfig {
						sh.InspectorTab.Set(InspectorTabMemory)
					} else {
						sh.InspectorTab.Set(InspectorTabConfig)
					}
				})
			})
			renderCircleIconBtn(sh, "收起右侧栏", "收起右侧栏 ("+sh.ShortcutLabel("⌘⇧\\", "Ctrl+Shift+\\")+")", "xmark", svgClose, 13.5, false, false, func() {
				sh.InspectorOpen.Set(false)
			})
		})

		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
			ui.Dynamic(func() {
				botID := activeBotID.Get()
				bot := sh.App.BotByID(botID)
				if bot == nil {
					ui.Box().Style(s.Padding(16)).Children(func() {
						ui.Text("未选择助手").Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
					})
					return
				}
				b := *bot

				// Local form signals bound once per activeBotID (unaffected by background unread refreshes)
				nameSig := ui.NewSignal(b.Name)
				avatarSig := ui.NewSignal(b.Avatar)
				bioSig := ui.NewSignal(b.Bio)
				promptSig := ui.NewSignal(b.SystemPrompt)
				autoMemSig := ui.NewSignal(b.AutoMemoryEnabled)
				pinnedSig := ui.NewSignal(b.IsPinned)
				initialModelID := ""
				if b.ModelID != nil {
					initialModelID = *b.ModelID
				}
				selectedModelID := ui.NewSignal(initialModelID)
				saving := ui.NewSignal(false)
				saveNote := ui.NewSignal("")
				saveErr := ui.NewSignal("")

				// Fine-grained reactive Hero memo: updates Hero avatar, title, and delete dialog title
				// on rename/avatar change without tearing down Settings tab form signals on unread refreshes.
				heroMeta := ui.NewMemo(func() inspectorHeroMeta {
					for _, item := range sh.App.Bots.Get() {
						if item.ID == b.ID {
							return inspectorHeroMeta{
								ID:        item.ID,
								Name:      item.Name,
								Avatar:    item.Avatar,
								IsDefault: item.IsDefault,
							}
						}
					}
					return inspectorHeroMeta{
						ID:        b.ID,
						Name:      b.Name,
						Avatar:    b.Avatar,
						IsDefault: b.IsDefault,
					}
				})

				// Centered Hero: 58px multi-color geometric avatar (micro-pop on bot switch) + bold 17px Bot Name
				ui.Column().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Padding(4, 16, 14, 16),
					s.Gap(8),
				).Children(func() {
					ui.Box().Style(
						s.Size(58),
						s.Align(s.Center),
						s.Justify(s.Center),
						ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animPop220}),
						s.Enter(s.Opacity(0.35), s.Scale(0.86), s.Rotate(-6)),
					).Children(func() {
						ui.Dynamic(func() {
							hm := heroMeta.Get()
							renderBotAvatar(sh, hm.ID, hm.Avatar, hm.Name, hm.IsDefault, 58)
						})
					})
					ui.Text(func() string {
						return heroMeta.Get().Name
					}).Style(
						s.FontSize(17),
						s.FontWeight(s.Semibold),
						s.TextColor(s.Palette.Text),
						s.SingleLine(true),
					)
				})

				// V4.1 Motion #5: Borderless Sliding White Pill Tabs (记忆 | 设置) — ZERO outer track!
				ui.Box().Style(s.Width(s.Fill), s.Padding(0, 14, 10, 14)).Children(func() {
					ui.Box().Label("右侧栏视图").Style(
						s.Width(s.Fill),
						s.Height(32),
					).Children(func() {
						// Persistent sliding white capsule indicator (50% width, TranslatePercent 0% <-> 100%)
						ui.Box().Style(
							s.Position(s.Absolute),
							s.Top(0),
							s.Bottom(0),
							s.Left(0),
							s.Width(s.Percent(50)),
							s.Radius(999),
							sidebarSelectedStyle(),
							ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: animTabPill220}),
							s.Dynamic(func() s.Attr {
								if sh.InspectorTab.Get() == InspectorTabConfig {
									return s.TranslatePercent(100, 0)
								}
								return s.TranslatePercent(0, 0)
							}),
						)

						ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
							renderInspectorTabBtn(sh, "记忆", InspectorTabMemory)
							renderInspectorTabBtn(sh, "设置", InspectorTabConfig)
						})
					})
				})

				// Tab Content with subtle 190ms glide-in transition
				ui.Box().Style(s.Width(s.Fill), s.Padding(4, 14, 18, 14)).Children(func() {
					ui.Dynamic(func() {
						if sh.InspectorTab.Get() == InspectorTabConfig {
							ui.Box().Style(
								s.Width(s.Fill),
								ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animTabPanel190}),
								s.Enter(s.Opacity(0), s.X(6)),
							).Children(func() {
								renderInspectorConfigTab(sh, b, nameSig, avatarSig, bioSig, promptSig, selectedModelID, autoMemSig, pinnedSig, saving, saveNote, saveErr, deleteConfirmOpen)
							})
							return
						}
						ui.Box().Style(
							s.Width(s.Fill),
							ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animTabPanel190}),
							s.Enter(s.Opacity(0), s.X(-6)),
						).Children(func() {
							botIDCopy := b.ID
							renderMemoryPanel(sh, protocol.MemoryScopeBot, &botIDCopy, sh.App.BotMemory, true)
						})
					})
				})

				// Delete custom Bot AlertDialog with exact isolation warning (reactively tracks heroMeta.Name)
				platformAlertDialog(
					sh,
					deleteConfirmOpen,
					func() string { return "删除助手“" + heroMeta.Get().Name + "”？" },
					"删除该助手将同时永久清空其所有聊天记录与该助手专属记忆（不影响您的全局个人画像与其他助手）。此操作不可撤销。",
					ui.AlertButton{Label: "取消"},
					ui.AlertButton{
						Label:       "确认删除",
						Destructive: true,
						OnClick: func() {
							go func() { _ = sh.App.DeleteBot(context.Background(), b.ID) }()
						},
					},
				)
			})
		})
	})
}

func renderInspectorTabBtn(sh *ShellUI, title string, tabIdx int) {
	ui.ButtonBase().
		Label("助手"+title).
		Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Height(s.Fill),
			s.Radius(999),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Pressed(s.Scale(0.97)),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(func() {
			sh.InspectorTab.Set(tabIdx)
		}).
		Children(func() {
			ui.Text(title).Style(s.Dynamic(func() s.Attr {
				if sh.InspectorTab.Get() == tabIdx {
					return s.Of(s.FontSize(12.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				}
				return s.Of(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
			}))
		})
}

func renderInspectorConfigTab(
	sh *ShellUI,
	b protocol.BotDTO,
	nameSig, avatarSig, bioSig, promptSig, selectedModelID *ui.Signal[string],
	autoMemSig, pinnedSig, saving *ui.Signal[bool],
	saveNote, saveErr *ui.Signal[string],
	deleteConfirmOpen *ui.Signal[bool],
) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		// V4.1 6-Color High-Contrast Bot Theme Swatches
		ui.Column().Style(s.Width(s.Fill), s.Gap(6), s.PaddingBottom(4)).Children(func() {
			ui.Text("主题色").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				for _, item := range botAccentSwatches {
					sw := item
					ui.ButtonBase().
						Label("主题色 "+sw.Name).
						Tooltip(sw.Name).
						Style(
							s.Size(22),
							s.Radius(999),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Hover(s.Scale(1.12)),
							s.Pressed(s.Scale(0.92)),
							ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: animPress120}),
							s.Dynamic(func() s.Attr {
								active := strings.EqualFold(botAccentHex(sh, b.ID, b.IsDefault), sw.Hex)
								if active {
									return s.Of(
										s.BorderWidth(2),
										s.BorderColor(s.Hex(sw.Hex)),
										s.Padding(2),
									)
								}
								return s.Of(s.BorderWidth(0), s.Padding(1))
							}),
						).
						OnClick(func() {
							_ = sh.App.SetBotAccentColor(b.ID, sw.Hex)
						}).
						Children(func() {
							ui.Box().Style(
								s.Width(s.Fill),
								s.Height(s.Fill),
								s.Radius(999),
								s.Background(s.Hex(sw.Hex)),
							)
						})
				}
			})
		})

		ui.Field("名称", func() {
			ui.TextInput(nameSig).Style(s.Width(s.Fill))
		})
		ui.Field("头像字符", func() {
			ui.TextInput(avatarSig).Placeholder("留空则取名称首字").Style(s.Width(s.Fill))
		})
		ui.Field("简介", func() {
			ui.TextInput(bioSig).Placeholder("选填").Style(s.Width(s.Fill))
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
			ui.TextArea(promptSig).Lines(4, 7).Style(s.Width(s.Fill))
		})

		kvRow("自动记忆", func() {
			ui.Switch(autoMemSig, "")
		})
		kvRow("侧栏置顶", func() {
			ui.Switch(pinnedSig, "")
		})

		ui.Show(func() bool { return saveErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), saveErr)
		})
		ui.Show(func() bool { return saveNote.Get() != "" }, func() {
			ui.Text(saveNote).Style(s.FontSize(11.5), s.TextColor(s.Palette.Success))
		})

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.MarginTop(6)).Children(func() {
			if !b.IsDefault {
				dangerSoftBtn(sh, "删除助手", func() {
					deleteConfirmOpen.Set(true)
				})
			} else {
				ui.Box()
			}
			primaryActionBtn(sh, "保存", saving, func() {
				n := strings.TrimSpace(nameSig.Peek())
				if n == "" {
					saveNote.Set("")
					saveErr.Set("助手名称不能为空")
					return
				}
				saveErr.Set("")
				saveNote.Set("")
				saving.Set(true)
				av := strings.TrimSpace(avatarSig.Peek())
				bio := strings.TrimSpace(bioSig.Peek())
				pr := promptSig.Peek()
				auto := autoMemSig.Peek()
				pin := pinnedSig.Peek()
				req := protocol.UpdateBotRequest{
					Name:              &n,
					Avatar:            &av,
					Bio:               &bio,
					SystemPrompt:      &pr,
					AutoMemoryEnabled: &auto,
					IsPinned:          &pin,
				}
				if mid := strings.TrimSpace(selectedModelID.Peek()); mid != "" {
					req.ModelID = &mid
				} else {
					req.ClearModelID = true
				}
				go func() {
					_, err := sh.App.UpdateBot(context.Background(), b.ID, req)
					sh.App.RunOnUI(func() {
						saving.Set(false)
						if err != nil {
							saveErr.Set("保存失败：" + err.Error())
							return
						}
						saveErr.Set("")
						saveNote.Set("已保存")
					})
				}()
			})
		})
	})
}
