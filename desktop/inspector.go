package main

import (
	"context"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

type inspectorHeroMeta struct {
	ID          string
	Name        string
	AvatarIcon  string
	AvatarColor string
	IsPinned    bool
	IsDefault   bool
}

type inspectorBotFormState struct {
	nameSig       *ui.Signal[string]
	iconSig       *ui.Signal[string]
	colorSig      *ui.Signal[string]
	pinnedSig     *ui.Signal[bool]
	saveErr       *ui.Signal[string]
	lastSaved     protocol.BotDTO
	nameFocused   bool
	inFlightCount int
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
		// Top 52px bar: right-aligned circular × close button only.
		topBar := ui.Row().Style(
			s.Width(s.Fill),
			s.Height(52),
			s.NoShrink(true),
			s.Padding(0, 14),
			s.Align(s.Center),
			s.Justify(s.End),
		)
		if sh.IsMacOS() {
			topBar.DragWindow()
		}
		topBar.Children(func() {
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

				// Local form signals bound once per activeBotID (unaffected by background unread refreshes).
				b.AvatarIcon = protocol.NormalizeBotAvatarIcon(b.AvatarIcon)
				b.AvatarColor = protocol.NormalizeBotAvatarColor(b.AvatarColor)
				form := &inspectorBotFormState{
					nameSig:   ui.NewSignal(b.Name),
					iconSig:   ui.NewSignal(b.AvatarIcon),
					colorSig:  ui.NewSignal(b.AvatarColor),
					pinnedSig: ui.NewSignal(b.IsPinned),
					saveErr:   ui.NewSignal(""),
					lastSaved: b,
				}

				// Fine-grained reactive Hero memo: updates 56px Hero icon, title, and delete dialog title
				// on rename/icon/color/pin change without tearing down Settings tab form signals on unread refreshes.
				heroMeta := ui.NewMemo(func() inspectorHeroMeta {
					for _, item := range sh.App.Bots.Get() {
						if item.ID == b.ID {
							return inspectorHeroMeta{
								ID:          item.ID,
								Name:        item.Name,
								AvatarIcon:  protocol.NormalizeBotAvatarIcon(item.AvatarIcon),
								AvatarColor: protocol.NormalizeBotAvatarColor(item.AvatarColor),
								IsPinned:    item.IsPinned,
								IsDefault:   item.IsDefault,
							}
						}
					}
					return inspectorHeroMeta{
						ID:          b.ID,
						Name:        b.Name,
						AvatarIcon:  protocol.NormalizeBotAvatarIcon(b.AvatarIcon),
						AvatarColor: protocol.NormalizeBotAvatarColor(b.AvatarColor),
						IsPinned:    b.IsPinned,
						IsDefault:   b.IsDefault,
					}
				})

				// P2-4: Sync external Bot updates (sidebar right-click pin, SSE bot_updated) into open Inspector form signals.
				// Never clobber in-flight local PATCHes or an actively focused Name input.
				extInit := false
				ui.Watch(heroMeta.Get, func(cur, _ inspectorHeroMeta) {
					if !extInit {
						extInit = true
						return
					}
					if form.inFlightCount > 0 {
						return
					}
					if cur.AvatarIcon != form.iconSig.Peek() && cur.AvatarIcon != protocol.NormalizeBotAvatarIcon(form.lastSaved.AvatarIcon) {
						form.lastSaved.AvatarIcon = cur.AvatarIcon
						form.iconSig.Set(cur.AvatarIcon)
					}
					if cur.AvatarColor != form.colorSig.Peek() && cur.AvatarColor != protocol.NormalizeBotAvatarColor(form.lastSaved.AvatarColor) {
						form.lastSaved.AvatarColor = cur.AvatarColor
						form.colorSig.Set(cur.AvatarColor)
					}
					if cur.IsPinned != form.pinnedSig.Peek() && cur.IsPinned != form.lastSaved.IsPinned {
						form.lastSaved.IsPinned = cur.IsPinned
						form.pinnedSig.Set(cur.IsPinned)
					}
					if !form.nameFocused &&
						cur.Name != form.nameSig.Peek() &&
						strings.TrimSpace(form.nameSig.Peek()) == strings.TrimSpace(form.lastSaved.Name) &&
						cur.Name != form.lastSaved.Name {
						form.lastSaved.Name = cur.Name
						form.nameSig.Set(cur.Name)
					}
				})

				// Centered Hero: 56px Style B scene-symbol avatar (micro-pop on bot switch) + bold 17px Bot Name.
				ui.Column().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Padding(4, 16, 14, 16),
					s.Gap(8),
				).Children(func() {
					ui.Box().Style(
						s.Size(56),
						s.Align(s.Center),
						s.Justify(s.Center),
						ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animPop220}),
						s.Enter(s.Opacity(0.35), s.Scale(0.86), s.Rotate(-6)),
					).Children(func() {
						renderBotAvatarDynamic(
							func() string { return heroMeta.Get().AvatarIcon },
							func() string { return heroMeta.Get().AvatarColor },
							56,
							52,
						)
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

				// Borderless Sliding White Pill Tabs (记忆 | 设置) — ZERO outer track!
				ui.Box().Style(s.Width(s.Fill), s.Padding(0, 14, 10, 14)).Children(func() {
					ui.Box().Label("右侧栏视图").Style(
						s.Width(s.Fill),
						s.Height(32),
					).Children(func() {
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
								renderInspectorConfigTab(sh, b, form, deleteConfirmOpen)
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

// renderInspectorConfigTab implements V4.4 ultra-minimal Bot settings:
// Strictly ONLY Name, 11-Color Swatches (6+5), 4x4 16-Icon Grid, Pin Switch, and Delete button (hidden for default Fairy).
func renderInspectorConfigTab(
	sh *ShellUI,
	b protocol.BotDTO,
	form *inspectorBotFormState,
	deleteConfirmOpen *ui.Signal[bool],
) {
	// Capture latest authoritative non-name snapshot from App.Bots so rollback never overwrites newer unread/preview metadata.
	buildRollbackSnapshot := func() protocol.BotDTO {
		snap := form.lastSaved
		if cur := sh.App.BotByID(b.ID); cur != nil {
			merged := *cur
			merged.Name = form.lastSaved.Name
			merged.AvatarIcon = protocol.NormalizeBotAvatarIcon(form.lastSaved.AvatarIcon)
			merged.AvatarColor = protocol.NormalizeBotAvatarColor(form.lastSaved.AvatarColor)
			merged.IsPinned = form.lastSaved.IsPinned
			snap = merged
		}
		return snap
	}

	rollbackToLastSaved := func(resetName bool) {
		snap := buildRollbackSnapshot()
		form.iconSig.Set(protocol.NormalizeBotAvatarIcon(snap.AvatarIcon))
		form.colorSig.Set(protocol.NormalizeBotAvatarColor(snap.AvatarColor))
		form.pinnedSig.Set(snap.IsPinned)
		if resetName {
			form.nameSig.Set(snap.Name)
		}
		sh.App.RestoreBotLocalSnapshot(snap)
	}

	// R2-P1-1 + P1-1: Synchronously enqueue PATCH into AppState's per-bot strictly FIFO queue
	// using a single authoritative monotonic sequence, preserving rollback and retry semantics.
	submitPatch := func(req protocol.UpdateBotRequest, optimisticMutate func(*protocol.BotDTO)) {
		if sh.App.OfflineMode.Peek() {
			form.saveErr.Set("当前处于离线只读模式")
			rollbackToLastSaved(false)
			return
		}
		if optimisticMutate != nil {
			sh.App.ApplyBotLocalPreview(b.ID, optimisticMutate)
		}
		form.saveErr.Set("")
		form.inFlightCount++

		sh.App.EnqueueUpdateBot(context.Background(), b.ID, req, func(seq uint64, saved protocol.BotDTO, latest bool, err error) {
			sh.App.RunOnUI(func() {
				if form.inFlightCount > 0 {
					form.inFlightCount--
				}
				if err == nil {
					saved.AvatarIcon = protocol.NormalizeBotAvatarIcon(saved.AvatarIcon)
					saved.AvatarColor = protocol.NormalizeBotAvatarColor(saved.AvatarColor)
					form.lastSaved = saved
				}
				// Discard stale error/control sync if a newer edit has already been enqueued.
				if !latest || !sh.App.IsLatestBotUpdate(b.ID, seq) {
					return
				}
				if err != nil {
					form.saveErr.Set("保存失败：" + err.Error())
					rollbackToLastSaved(false)
					return
				}
				form.saveErr.Set("")
				if form.iconSig.Peek() != saved.AvatarIcon {
					form.iconSig.Set(saved.AvatarIcon)
				}
				if form.colorSig.Peek() != saved.AvatarColor {
					form.colorSig.Set(saved.AvatarColor)
				}
				if form.pinnedSig.Peek() != saved.IsPinned {
					form.pinnedSig.Set(saved.IsPinned)
				}
			})
		})
	}

	// Commit all 3 instant toggle/picker fields together so rapid out-of-order color+icon clicks
	// always converge to the latest complete selection without clobbering each other.
	commitInstantFields := func() {
		ic := protocol.NormalizeBotAvatarIcon(form.iconSig.Peek())
		col := protocol.NormalizeBotAvatarColor(form.colorSig.Peek())
		pin := form.pinnedSig.Peek()
		submitPatch(
			protocol.UpdateBotRequest{
				AvatarIcon:  &ic,
				AvatarColor: &col,
				IsPinned:    &pin,
			},
			func(item *protocol.BotDTO) {
				item.AvatarIcon = ic
				item.AvatarColor = col
				item.IsPinned = pin
			},
		)
	}

	persistName := func() {
		trimmed := strings.TrimSpace(form.nameSig.Peek())
		if trimmed == "" {
			form.saveErr.Set("助手名称不能为空")
			rollbackToLastSaved(false)
			return
		}
		if utf8.RuneCountInString(trimmed) > 50 {
			form.saveErr.Set("助手名称不能超过 50 个字符")
			rollbackToLastSaved(false)
			return
		}
		if trimmed == strings.TrimSpace(form.lastSaved.Name) {
			form.saveErr.Set("")
			return
		}
		// P1-1: Never update form.lastSaved.Name before PATCH succeeds, so retry with the same name always works!
		n := trimmed
		ic := protocol.NormalizeBotAvatarIcon(form.iconSig.Peek())
		col := protocol.NormalizeBotAvatarColor(form.colorSig.Peek())
		pin := form.pinnedSig.Peek()
		submitPatch(
			protocol.UpdateBotRequest{
				Name:        &n,
				AvatarIcon:  &ic,
				AvatarColor: &col,
				IsPinned:    &pin,
			},
			func(item *protocol.BotDTO) {
				item.Name = n
				item.AvatarIcon = ic
				item.AvatarColor = col
				item.IsPinned = pin
			},
		)
	}

	// Live preview as user edits Name (memory-only preview; never writes SQLite).
	nameInit := false
	ui.Watch(form.nameSig.Get, func(val, _ string) {
		if !nameInit {
			nameInit = true
			return
		}
		trimmed := strings.TrimSpace(val)
		if trimmed == strings.TrimSpace(form.lastSaved.Name) {
			form.saveErr.Set("")
			if cur := sh.App.BotByID(b.ID); cur != nil && cur.Name != form.lastSaved.Name {
				sh.App.ApplyBotLocalPreview(b.ID, func(item *protocol.BotDTO) {
					item.Name = form.lastSaved.Name
				})
			}
			return
		}
		if trimmed == "" {
			return
		}
		if utf8.RuneCountInString(trimmed) > 50 {
			form.saveErr.Set("助手名称不能超过 50 个字符")
			return
		}
		form.saveErr.Set("")
		sh.App.ApplyBotLocalPreview(b.ID, func(item *protocol.BotDTO) {
			item.Name = trimmed
		})
	})

	// Immediate sync when toggling Pin switch (skip if value already matches lastSaved from rollback or external P2-4 sync).
	pinInit := false
	ui.Watch(form.pinnedSig.Get, func(pinned, prev bool) {
		if !pinInit {
			pinInit = true
			return
		}
		if pinned == prev || pinned == form.lastSaved.IsPinned {
			return
		}
		commitInstantFields()
	})

	// P1-1: When leaving Settings tab or closing Inspector, submit valid uncommitted Name if online;
	// otherwise cleanly roll back any dirty in-memory preview to lastSaved.
	ui.OnCleanup(func() {
		form.nameFocused = false
		trimmed := strings.TrimSpace(form.nameSig.Peek())
		if trimmed == strings.TrimSpace(form.lastSaved.Name) {
			return
		}
		if !sh.App.OfflineMode.Peek() && trimmed != "" && utf8.RuneCountInString(trimmed) <= 50 && form.inFlightCount == 0 && form.saveErr.Peek() == "" {
			persistName()
			return
		}
		if form.inFlightCount == 0 {
			rollbackToLastSaved(true)
		}
	})

	ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
		// 1. Name
		ui.Field("名称", func() {
			inp := ui.TextInput(form.nameSig).
				Placeholder("例如：代码助手").
				OnSubmit(persistName)
			inp.Label("名称").
				Style(s.Width(s.Fill)).
				OnFocus(func(focused bool) {
					form.nameFocused = focused
					if !focused {
						persistName()
					}
				})
		})

		// 2. 11-Color Dual-Mode Swatches (6 + 5 rows inside 244px Inspector width)
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			ui.Text("颜色").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
			renderBotColorSwatches(
				form.colorSig,
				20,
				8,
				[][]botColorPreset{botColorPresets[:6], botColorPresets[6:]},
				inspectorSurfaceColor(),
				func(_ string) {
					commitInstantFields()
				},
			)
		})

		// 3. 4x4 Grid of 16 Style B Scene-Symbol Icons (live tinted with selected color)
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			ui.Text("头像").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
			renderBotAvatarGrid(
				form.iconSig,
				form.colorSig,
				4,
				0,
				42,
				26,
				6,
				func(_ string) {
					commitInstantFields()
				},
			)
		})

		// 4. Pin Switch
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Padding(11, 0),
			s.BorderWidth(1, 0, 0, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Text("侧栏置顶").Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
			ui.Switch(form.pinnedSig, "").Label("侧栏置顶")
		})

		ui.Show(func() bool { return form.saveErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), form.saveErr)
		})

		// 5. Delete custom Bot (strictly hidden for default Fairy)
		if !b.IsDefault {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.Start),
				s.Padding(11, 0, 2, 0),
				s.BorderWidth(1, 0, 0, 0),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				textLinkBtn("删除助手", s.Palette.Danger, func() {
					deleteConfirmOpen.Set(true)
				})
			})
		}
	})
}
