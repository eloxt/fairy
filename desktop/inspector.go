package main

import (
	"context"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

type inspectorHeroMeta struct {
	ID               string
	Name             string
	AvatarIcon       string
	AvatarColor      string
	IsPinned         bool
	AllowClientTools bool
	IsDefault        bool
}

type inspectorBotFormState struct {
	nameSig             *ui.Signal[string]
	iconSig             *ui.Signal[string]
	colorSig            *ui.Signal[string]
	pinnedSig           *ui.Signal[bool]
	allowClientToolsSig *ui.Signal[bool]
	saveErr             *ui.Signal[string]
	lastSaved           protocol.BotDTO
	nameFocused         bool
	inFlightCount       int
}

// renderInspectorResizer renders the V4.5 right-edge 1px hairline divider between Chat Canvas and
// docked right Inspector, overlaid with an 8px invisible col-resize hotzone, 2px centered highlight
// (neutral on hover, theme blue on drag — 100% parity with left sidebar resizer), dynamic clamping
// protecting center chat canvas >= 420px, double-click reset to 282px, and ZERO floating pixel badges.
func renderInspectorResizer(sh *ShellUI, winWidthMemo, leftWidthMemo *ui.Memo[float32], inspectorDragging *ui.Signal[bool]) {
	ctx := ui.Current()
	if inspectorDragging == nil {
		inspectorDragging = ui.NewSignal(false)
	}
	hovered := ui.NewSignal(false)
	var dragging bool
	var startX, startW float32

	ui.OnCleanup(func() {
		if !dragging && !inspectorDragging.Peek() {
			return
		}
		dragging = false
		w := model.ClampInspectorWidth(sh.App.InspectorWidth.Peek())
		finish := func() {
			inspectorDragging.Set(false)
			_ = sh.App.SetInspectorWidth(w)
		}
		if ctx != nil {
			ctx.Post(finish)
		} else {
			finish()
		}
	})

	peekDims := func() (float32, float32) {
		var winW, leftW float32
		if winWidthMemo != nil {
			winW = winWidthMemo.Peek()
		}
		if leftWidthMemo != nil {
			leftW = leftWidthMemo.Peek()
		}
		return winW, leftW
	}

	ui.Box().Style(
		s.Width(1),
		s.Height(s.Fill),
		s.NoShrink(true),
		s.Background(s.Palette.Border),
		s.ZIndex(25),
	).Children(func() {
		// 8px centered invisible hit area (-3.5px left, +3.5px right of the 1px hairline)
		grip := ui.Box().
			Label("调整右侧栏宽度").
			Tooltip("拖拽调整宽度（248–420px · 双击复位 282px）").
			Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Left(-3.5),
				s.Width(8),
				s.Cursor(s.CursorResizeColumn),
			)
		grip.OnHover(func(in bool) {
			hovered.Set(in)
		})
		grip.OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				if ev.Button != 0 {
					return
				}
				if ev.Clicks >= 2 {
					dragging = false
					inspectorDragging.Set(false)
					sh.ResetInspectorWidth()
					return
				}
				dragging = true
				startX = ev.Window.X
				winW, leftW := peekDims()
				startW = model.ClampInspectorWidthForWindow(sh.App.InspectorWidth.Peek(), winW, leftW)
				inspectorDragging.Set(true)
			case ui.PointerMove:
				if !dragging || !inspectorDragging.Peek() {
					dragging = false
					return
				}
				// Dragging left widens Inspector; dragging right narrows it.
				raw := startW - (ev.Window.X - startX)
				winW, leftW := peekDims()
				clamped := model.ClampInspectorWidthForWindow(raw, winW, leftW)
				sh.App.InspectorWidth.Set(clamped)
			case ui.PointerRelease, ui.PointerCancel:
				if !dragging {
					return
				}
				dragging = false
				inspectorDragging.Set(false)
				_ = sh.App.SetInspectorWidth(sh.App.InspectorWidth.Peek())
			}
		})
		grip.Children(func() {
			// Centered 2px highlight indicator line: neutral on hover, theme blue on drag (ZERO pixel badges / black blocks)
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Left(3),
				s.Width(2),
				s.Dynamic(func() s.Attr {
					if inspectorDragging.Get() {
						return s.Background(resizerDragBlueColor())
					}
					if hovered.Get() {
						return s.Background(resizerHoverColor())
					}
					return s.Background(s.Transparent)
				}),
				ui.Animate(&ui.Transition{Colors: true, Animation: animHover150}),
			).PassThrough(true)
		})
	})
}

func renderInspector(sh *ShellUI, animateEnter bool, widthMemo *ui.Memo[float32], inspectorDragging *ui.Signal[bool]) {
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
	renderInspectorForBot(sh, activeBotID, mainWindowChatBindings(sh), widthMemo, animateEnter, false, inspectorDragging)
}

func renderInspectorForBot(
	sh *ShellUI,
	activeBotID *ui.Memo[string],
	bindings chatViewBindings,
	widthMemo *ui.Memo[float32],
	animateEnter bool,
	isDrawer bool,
	inspectorDragging *ui.Signal[bool],
) {
	deleteConfirmOpen := ui.NewSignal(false)
	if inspectorDragging == nil {
		inspectorDragging = ui.NewSignal(false)
	}
	if widthMemo == nil {
		widthMemo = ui.NewMemo(func() float32 {
			return model.ClampInspectorWidth(sh.App.InspectorWidth.Get())
		})
	}

	// V4.5 Right Inspector: dynamic width (default 282px, range 248..420px, dynamically clamped by window width),
	// disables Width transition while dragging for 1:1 pointer tracking, smooth 240ms glide otherwise.
	col := ui.Column().Label("右侧详情栏").Style(
		s.Width(widthMemo),
		s.NoShrink(true),
		s.Height(s.Fill),
		s.Background(inspectorSurfaceColor()),
		s.Overflow(s.Clip),
		s.Dynamic(func() s.Attr {
			if inspectorDragging.Get() {
				return ui.Animate(&ui.Transition{Opacity: true, Animation: animInspector240})
			}
			return ui.Animate(&ui.Transition{Width: true, Opacity: true, Animation: animInspector240})
		}),
		s.Exit(s.Collapse(true), s.Opacity(0)),
	)
	if isDrawer {
		col.Style(
			s.BorderWidth(0, 0, 0, 1),
			s.BorderColor(s.Palette.Border),
			s.Shadow(s.BoxShadow{
				X:     -8,
				Y:     0,
				Blur:  24,
				Color: s.LightDark(s.RGBA(0, 0, 0, 0.08), s.RGBA(0, 0, 0, 0.36)),
			}),
		)
	}
	if animateEnter {
		col.Style(s.Enter(s.Collapse(true), s.Opacity(0)))
	}
	col.Children(func() {
		// Top bar: right-aligned circular × close button only (leaves Win11 caption controls clear if standalone).
		topBarH := float32(52)
		if bindings.IsStandalone && !sh.IsMacOS() {
			topBarH = 44
		}
		topBar := ui.Row().Style(
			s.Width(s.Fill),
			s.Height(topBarH),
			s.NoShrink(true),
			s.Padding(0, 14),
			s.Align(s.Center),
			s.Justify(s.End),
		)
		if sh.IsMacOS() && !isDrawer {
			topBar.DragWindow()
		}
		topBar.Children(func() {
			renderCircleIconBtn(sh, "收起右侧栏", "收起右侧栏 ("+sh.ShortcutLabel("⌘⇧\\", "Ctrl+Shift+\\")+")", "xmark", svgClose, 13.5, false, false, func() {
				bindings.InspectorOpen.Set(false)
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
					nameSig:             ui.NewSignal(b.Name),
					iconSig:             ui.NewSignal(b.AvatarIcon),
					colorSig:            ui.NewSignal(b.AvatarColor),
					pinnedSig:           ui.NewSignal(b.IsPinned),
					allowClientToolsSig: ui.NewSignal(b.AllowClientTools),
					saveErr:             ui.NewSignal(""),
					lastSaved:           b,
				}

				// Fine-grained reactive Hero memo: updates 56px Hero icon, title, pinned state, and delete dialog title
				// on rename/icon/color/pin change without tearing down Settings tab form signals on unread refreshes.
				heroMeta := ui.NewMemo(func() inspectorHeroMeta {
					for _, item := range sh.App.Bots.Get() {
						if item.ID == b.ID {
							return inspectorHeroMeta{
								ID:               item.ID,
								Name:             item.Name,
								AvatarIcon:       protocol.NormalizeBotAvatarIcon(item.AvatarIcon),
								AvatarColor:      protocol.NormalizeBotAvatarColor(item.AvatarColor),
								IsPinned:         item.IsPinned,
								AllowClientTools: item.AllowClientTools,
								IsDefault:        item.IsDefault,
							}
						}
					}
					return inspectorHeroMeta{
						ID:               b.ID,
						Name:             b.Name,
						AvatarIcon:       protocol.NormalizeBotAvatarIcon(b.AvatarIcon),
						AvatarColor:      protocol.NormalizeBotAvatarColor(b.AvatarColor),
						IsPinned:         b.IsPinned,
						AllowClientTools: b.AllowClientTools,
						IsDefault:        b.IsDefault,
					}
				})

				// P2-4: Sync external Bot updates (sidebar right-click pin, SSE bot_updated, standalone window)
				// into open Inspector form signals. Never clobber in-flight local PATCHes or an actively focused Name input.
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
					if cur.AllowClientTools != form.allowClientToolsSig.Peek() && cur.AllowClientTools != form.lastSaved.AllowClientTools {
						form.lastSaved.AllowClientTools = cur.AllowClientTools
						form.allowClientToolsSig.Set(cur.AllowClientTools)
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

				// Borderless Sliding White Pill Tabs (记忆 | 提醒 | 设置) — ZERO outer track!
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
							s.Width(s.Percent(100.0/3.0)),
							s.Radius(999),
							sidebarSelectedStyle(),
							ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: animTabPill220}),
							s.Dynamic(func() s.Attr {
								switch bindings.InspectorTab.Get() {
								case InspectorTabSchedules:
									return s.TranslatePercent(100, 0)
								case InspectorTabConfig:
									return s.TranslatePercent(200, 0)
								default:
									return s.TranslatePercent(0, 0)
								}
							}),
						)

						ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
							renderInspectorTabBtn(bindings.InspectorTab, "记忆", InspectorTabMemory, nil)
							renderInspectorTabBtn(bindings.InspectorTab, "提醒", InspectorTabSchedules, func() {
								if sh.App != nil && !sh.App.OfflineMode.Peek() && !sh.App.SchedulesLoading.Peek() {
									go func() { _, _ = sh.App.LoadSchedules(context.Background()) }()
								}
							})
							renderInspectorTabBtn(bindings.InspectorTab, "设置", InspectorTabConfig, nil)
						})
					})
				})

				// Tab Content with subtle 190ms glide-in transition
				ui.Box().Style(s.Width(s.Fill), s.Padding(4, 14, 18, 14)).Children(func() {
					ui.Dynamic(func() {
						switch bindings.InspectorTab.Get() {
						case InspectorTabConfig:
							ui.Box().Style(
								s.Width(s.Fill),
								ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animTabPanel190}),
								s.Enter(s.Opacity(0), s.X(6)),
							).Children(func() {
								renderInspectorConfigTab(sh, b, widthMemo, form, deleteConfirmOpen)
							})
						case InspectorTabSchedules:
							ui.Box().Style(
								s.Width(s.Fill),
								ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animTabPanel190}),
								s.Enter(s.Opacity(0), s.X(4)),
							).Children(func() {
								renderInspectorSchedulesTab(sh, b, bindings)
							})
						default:
							ui.Box().Style(
								s.Width(s.Fill),
								ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animTabPanel190}),
								s.Enter(s.Opacity(0), s.X(-6)),
							).Children(func() {
								botIDCopy := b.ID
								renderMemoryPanel(sh, protocol.MemoryScopeBot, &botIDCopy, bindings.Memory, true, bindings.SourceWindowID)
							})
						}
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
							if cur := sh.App.BotByID(b.ID); cur == nil || cur.IsDefault {
								return
							}
							go func() { _ = sh.App.DeleteBot(context.Background(), b.ID) }()
						},
					},
				)
			})
		})
	})
}

func renderInspectorTabBtn(tabSig *ui.Signal[int], title string, tabIdx int, onActivate func()) {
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
			tabSig.Set(tabIdx)
			if onActivate != nil {
				onActivate()
			}
		}).
		Children(func() {
			ui.Text(title).Style(s.Dynamic(func() s.Attr {
				if tabSig.Get() == tabIdx {
					return s.Of(s.FontSize(12.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				}
				return s.Of(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
			}))
		})
}

// renderInspectorConfigTab implements V4.4/V4.5 ultra-minimal Bot settings:
// Strictly ONLY Name, adaptive 11-Color Swatches (6+5 < 320px / 11 single row >= 320px),
// 4x4 16-Icon Grid, Pin Switch (atomic organize preserving section_id), and Delete button (hidden for default Fairy).
func renderInspectorConfigTab(
	sh *ShellUI,
	b protocol.BotDTO,
	widthMemo *ui.Memo[float32],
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
			merged.AllowClientTools = form.lastSaved.AllowClientTools
			snap = merged
		}
		return snap
	}

	rollbackToLastSaved := func(resetName bool) {
		snap := buildRollbackSnapshot()
		form.iconSig.Set(protocol.NormalizeBotAvatarIcon(snap.AvatarIcon))
		form.colorSig.Set(protocol.NormalizeBotAvatarColor(snap.AvatarColor))
		form.pinnedSig.Set(snap.IsPinned)
		form.allowClientToolsSig.Set(snap.AllowClientTools)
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
				if form.allowClientToolsSig.Peek() != saved.AllowClientTools {
					form.allowClientToolsSig.Set(saved.AllowClientTools)
				}
			})
		})
	}

	// Commit instant toggle/picker fields together so rapid out-of-order clicks
	// always converge to the latest complete selection without clobbering each other.
	commitInstantFields := func() {
		ic := protocol.NormalizeBotAvatarIcon(form.iconSig.Peek())
		col := protocol.NormalizeBotAvatarColor(form.colorSig.Peek())
		pin := form.pinnedSig.Peek()
		allowLocal := form.allowClientToolsSig.Peek()
		submitPatch(
			protocol.UpdateBotRequest{
				AvatarIcon:       &ic,
				AvatarColor:      &col,
				IsPinned:         &pin,
				AllowClientTools: &allowLocal,
			},
			func(item *protocol.BotDTO) {
				item.AvatarIcon = ic
				item.AvatarColor = col
				item.IsPinned = pin
				item.AllowClientTools = allowLocal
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

	allowLocalInit := false
	ui.Watch(form.allowClientToolsSig.Get, func(allow, prev bool) {
		if !allowLocalInit {
			allowLocalInit = true
			return
		}
		if allow == prev || allow == form.lastSaved.AllowClientTools {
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

	wideSwatchMemo := ui.NewMemo(func() bool {
		return widthMemo != nil && widthMemo.Get() >= 320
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

		// 2. 11-Color Dual-Mode Swatches (6+5 rows < 320px; single 11-color row >= 320px)
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			ui.Text("颜色").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
			onSelectColor := func(_ string) {
				commitInstantFields()
			}
			ui.Show(wideSwatchMemo, func() {
				renderBotColorSwatches(
					form.colorSig,
					20,
					6,
					[][]botColorPreset{botColorPresets},
					inspectorSurfaceColor(),
					onSelectColor,
				)
			}, func() {
				renderBotColorSwatches(
					form.colorSig,
					20,
					8,
					[][]botColorPreset{botColorPresets[:6], botColorPresets[6:]},
					inspectorSurfaceColor(),
					onSelectColor,
				)
			})
		})

		// 3. 4x4 Grid of 16 Style B Scene-Symbol Icons (live tinted with selected color; equal-width cells, max height 46)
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
			fairySwitch(form.pinnedSig, "").Label("侧栏置顶")
		})

		// 4.5 V2.2 External Connections (Exception-Only Visibility: hidden when user has 0 available connectors;
		// strictly source-level granularity with Google Calendar & Gmail independent, never function-level tools)
		renderInspectorExternalConnections(sh, b.ID, form.saveErr)

		// 4.6 V2.4-B Per-bot local tools isolation toggle (below External Connections, above Delete Bot)
		ui.Column().Style(
			s.Width(s.Fill),
			s.Gap(8),
			s.PaddingTop(10),
			s.BorderWidth(1, 0, 0, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			insetGroup(func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.MinHeight(44),
					s.Padding(9, 12),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(8),
				).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						ui.Text("允许本助手使用本机工具").Style(
							s.FontSize(12.5),
							s.FontWeight(s.Medium),
							s.TextColor(s.Palette.Text),
						)
						ui.Text("关闭后该助手将无法使用任何本机能力").Style(
							s.FontSize(11),
							s.TextColor(s.Palette.TextMuted),
							s.LineHeight(1.35),
						)
					})
					fairySwitch(form.allowClientToolsSig, "").Label("允许本助手使用本机工具")
				})
			})
		})

		ui.Show(func() bool { return form.saveErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), form.saveErr)
		})

		// 5. Delete custom Bot (strictly hidden for default Fairy, reactive to live bot updates)
		ui.Show(func() bool {
			for _, it := range sh.App.Bots.Get() {
				if it.ID == b.ID {
					return !it.IsDefault
				}
			}
			return !b.IsDefault
		}, func() {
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
		})
	})
}

func renderInspectorExternalConnections(sh *ShellUI, botID string, errSig *ui.Signal[string]) {
	bs := sh.App.BotState(botID)
	if bs == nil || bs.Connectors == nil {
		return
	}
	var alive atomic.Bool
	alive.Store(true)
	ui.OnCleanup(func() { alive.Store(false) })

	ui.Show(func() bool { return len(bs.Connectors.Get()) > 0 }, func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Gap(8),
			s.PaddingTop(10),
			s.BorderWidth(1, 0, 0, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Text("外部连接").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
			insetGroup(func() {
				ui.Dynamic(func() {
					items := bs.Connectors.Get()
					for i, item := range items {
						if i > 0 {
							insetGroupDivider()
						}
						conn := item
						rowSig := ui.NewSignal(conn.IsEnabled)
						swInit := false
						swReverting := false
						swInFlight := false
						ui.Watch(rowSig.Get, func(on, prev bool) {
							if !swInit {
								swInit = true
								return
							}
							if swReverting {
								swReverting = false
								return
							}
							if on == prev {
								return
							}
							if swInFlight {
								swReverting = true
								rowSig.Set(prev)
								return
							}
							if sh.App.OfflineMode.Peek() {
								swReverting = true
								rowSig.Set(!on)
								if errSig != nil {
									errSig.Set("当前处于离线只读模式")
								}
								return
							}
							swInFlight = true
							startUID := ""
							if u := sh.App.CurrentUser.Peek(); u != nil {
								startUID = u.ID
							}
							sessCtx := sh.App.SessionContext()
							go func(srcKey string, next bool) {
								_, err := sh.App.UpdateBotConnector(sessCtx, botID, srcKey, next)
								sh.App.RunOnUI(func() {
									curUID := ""
									if u := sh.App.CurrentUser.Peek(); u != nil {
										curUID = u.ID
									}
									if !alive.Load() || curUID != startUID {
										return
									}
									swInFlight = false
									if err != nil {
										swReverting = true
										rowSig.Set(!next)
										if errSig != nil {
											errSig.Set("更新外部连接失败：" + formatAdminAPIError(err))
										}
									}
								})
							}(conn.SourceKey, on)
						})

						ui.Row().Style(
							s.Width(s.Fill),
							s.MinHeight(42),
							s.Padding(8, 12),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(8),
						).Children(func() {
							ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(8)).Children(func() {
								renderConnectorServiceIcon(conn.Icon, conn.Color, 22)
								ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
									ui.Text(conn.DisplayName).Style(
										s.FontSize(12.5),
										s.FontWeight(s.Medium),
										s.TextColor(s.Palette.Text),
										s.SingleLine(true),
									)
									if strings.TrimSpace(conn.AccountLabel) != "" {
										ui.Text(conn.AccountLabel).Style(
											s.FontSize(11),
											s.TextColor(s.Palette.TextMuted),
											s.SingleLine(true),
										)
									}
								})
							})
							fairySwitch(rowSig, "").Label("允许此助手使用 " + conn.DisplayName)
						})
					}
				})
			})
		})
	})
}
