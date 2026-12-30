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
	ID          string
	Name        string
	AvatarIcon  string
	AvatarColor string
	IsDefault   bool
}

type inspectorHeroEditState struct {
	nameSig       *ui.Signal[string]
	editingName   *ui.Signal[bool]
	pickerOpen    *ui.Signal[bool]
	iconSig       *ui.Signal[string]
	colorSig      *ui.Signal[string]
	heroErr       *ui.Signal[string]
	lastSaved     protocol.BotDTO
	nameFocused   bool
	inFlightCount int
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
		s.Width(0),
		s.BorderWidth(0, 0, 0, 0.5),
		s.BorderColor(hairlineSubtleColor()),
		s.Height(s.Fill),
		s.NoShrink(true),
		s.ZIndex(25),
	).Children(func() {
		// 8px centered invisible hit area (-4px left, +4px right of the 0.5dip hairline)
		grip := ui.Box().
			Label(trFn(sh, "inspector.resize_a11y")).
			Tooltip(trFn(sh, "inspector.resize_tip")).
			Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Left(-4),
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
			// Centered 1.5px soft translucent highlight line on hover/drag (100% parity with left sidebar resizer)
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Left(3.25),
				s.Width(1.5),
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
	// never tear down active form edits or open dialogs.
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
	// A-04 + A-05 unified: Delete Bot confirmation is mounted once at window root (renderDeleteBotDialog).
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
	col := ui.Column().Label(trFn(sh, "inspector.panel_a11y")).Style(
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
			s.BorderWidth(0, 0, 0, 0.5),
			s.BorderColor(hairlineDefaultColor()),
			elevation3Shadow(),
		)
	}
	if animateEnter {
		col.Style(s.Enter(s.Collapse(true), s.Opacity(0)))
	}
	col.Children(func() {
		// Top bar: right-aligned borderless 26x26 r6 × close button only (leaves Win11 caption controls clear if standalone).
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
			renderBorderlessIconBtn(sh, trFn(sh, "inspector.collapse"), trfFn(sh, "inspector.collapse_tip", sh.ShortcutLabel("⌘⇧\\", "Ctrl+Shift+\\")), "xmark", svgClose, 26, 6, 13.5, false, func() {
				bindings.InspectorOpen.Set(false)
			})
		})

		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
			ui.Dynamic(func() {
				botID := activeBotID.Get()
				bot := sh.App.BotByID(botID)
				if bot == nil {
					ui.Box().Style(s.Padding(16)).Children(func() {
						ui.Text(trFn(sh, "inspector.no_bot")).Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
					})
					return
				}
				b := *bot
				b.AvatarIcon = protocol.NormalizeBotAvatarIcon(b.AvatarIcon)
				b.AvatarColor = protocol.NormalizeBotAvatarColor(b.AvatarColor)

				ctx := ui.Current()
				var alive atomic.Bool
				alive.Store(true)
				var nameInput *ui.TextInputElement

				hero := &inspectorHeroEditState{
					nameSig:     ui.NewSignal(b.Name),
					editingName: ui.NewSignal(false),
					pickerOpen:  ui.NewSignal(false),
					iconSig:     ui.NewSignal(b.AvatarIcon),
					colorSig:    ui.NewSignal(b.AvatarColor),
					heroErr:     ui.NewSignal(""),
					lastSaved:   b,
				}
				sh.BindBlockingModal(hero.pickerOpen)

				// Fine-grained reactive Hero memo: updates Hero avatar, title, and delete dialog title
				// without tearing down Inspector sub-views on background unread refreshes.
				heroMeta := ui.NewMemo(func() inspectorHeroMeta {
					for _, item := range sh.App.Bots.Get() {
						if item.ID == b.ID {
							return inspectorHeroMeta{
								ID:          item.ID,
								Name:        item.Name,
								AvatarIcon:  protocol.NormalizeBotAvatarIcon(item.AvatarIcon),
								AvatarColor: protocol.NormalizeBotAvatarColor(item.AvatarColor),
								IsDefault:   item.IsDefault,
							}
						}
					}
					return inspectorHeroMeta{
						ID:          b.ID,
						Name:        b.Name,
						AvatarIcon:  protocol.NormalizeBotAvatarIcon(b.AvatarIcon),
						AvatarColor: protocol.NormalizeBotAvatarColor(b.AvatarColor),
						IsDefault:   b.IsDefault,
					}
				})

				buildRollbackSnapshot := func() protocol.BotDTO {
					snap := hero.lastSaved
					if cur := sh.App.BotByID(b.ID); cur != nil {
						merged := *cur
						merged.Name = hero.lastSaved.Name
						merged.AvatarIcon = protocol.NormalizeBotAvatarIcon(hero.lastSaved.AvatarIcon)
						merged.AvatarColor = protocol.NormalizeBotAvatarColor(hero.lastSaved.AvatarColor)
						snap = merged
					}
					return snap
				}

				rollbackHeroToLastSaved := func(resetName bool) {
					snap := buildRollbackSnapshot()
					hero.iconSig.Set(protocol.NormalizeBotAvatarIcon(snap.AvatarIcon))
					hero.colorSig.Set(protocol.NormalizeBotAvatarColor(snap.AvatarColor))
					if resetName {
						hero.nameSig.Set(snap.Name)
					}
					sh.App.RestoreBotLocalSnapshot(snap)
				}

				currentAccountID := func() string {
					if u := sh.App.CurrentUser.Peek(); u != nil {
						return u.ID
					}
					return ""
				}
				startUID := currentAccountID()

				submitHeroPatch := func(req protocol.UpdateBotRequest, optimisticMutate func(*protocol.BotDTO)) {
					if sh.App.OfflineMode.Peek() {
						hero.heroErr.Set(model.T("err.offline_readonly"))
						rollbackHeroToLastSaved(false)
						return
					}
					reqUID := currentAccountID()
					if reqUID != startUID || sh.App.BotByID(b.ID) == nil {
						return
					}
					if optimisticMutate != nil {
						sh.App.ApplyBotLocalPreview(b.ID, optimisticMutate)
					}
					hero.heroErr.Set("")
					hero.inFlightCount++
					sh.App.EnqueueUpdateBot(sh.App.SessionContext(), b.ID, req, func(seq uint64, saved protocol.BotDTO, latest bool, err error) {
						sh.App.RunOnUI(func() {
							if !alive.Load() || currentAccountID() != reqUID || sh.App.BotByID(b.ID) == nil {
								return
							}
							if hero.inFlightCount > 0 {
								hero.inFlightCount--
							}
							if err == nil {
								saved.AvatarIcon = protocol.NormalizeBotAvatarIcon(saved.AvatarIcon)
								saved.AvatarColor = protocol.NormalizeBotAvatarColor(saved.AvatarColor)
								hero.lastSaved = saved
							}
							if !latest || !sh.App.IsLatestBotUpdate(b.ID, seq) {
								return
							}
							if err != nil {
								hero.heroErr.Set(trfPeek(sh, "inspector.save_failed", formatAdminAPIError(err)))
								rollbackHeroToLastSaved(true)
								return
							}
							hero.heroErr.Set("")
							if hero.iconSig.Peek() != saved.AvatarIcon {
								hero.iconSig.Set(saved.AvatarIcon)
							}
							if hero.colorSig.Peek() != saved.AvatarColor {
								hero.colorSig.Set(saved.AvatarColor)
							}
							if !hero.editingName.Peek() && hero.nameSig.Peek() != saved.Name {
								hero.nameSig.Set(saved.Name)
							}
						})
					})
				}

				commitAvatarFields := func() {
					ic := protocol.NormalizeBotAvatarIcon(hero.iconSig.Peek())
					col := protocol.NormalizeBotAvatarColor(hero.colorSig.Peek())
					submitHeroPatch(
						protocol.UpdateBotRequest{
							AvatarIcon:  &ic,
							AvatarColor: &col,
						},
						func(item *protocol.BotDTO) {
							item.AvatarIcon = ic
							item.AvatarColor = col
						},
					)
				}

				cancelInlineName := func() {
					hero.heroErr.Set("")
					hero.nameSig.Set(hero.lastSaved.Name)
					sh.App.ApplyBotLocalPreview(b.ID, func(item *protocol.BotDTO) {
						item.Name = hero.lastSaved.Name
					})
					hero.editingName.Set(false)
				}

				commitInlineName := func() {
					if !hero.editingName.Peek() {
						return
					}
					trimmed := strings.TrimSpace(hero.nameSig.Peek())
					if trimmed == "" {
						cancelInlineName()
						return
					}
					if utf8.RuneCountInString(trimmed) > 50 {
						hero.heroErr.Set(trPeek(sh, "inspector.bot_name_too_long"))
						sh.App.ApplyBotLocalPreview(b.ID, func(item *protocol.BotDTO) {
							item.Name = hero.lastSaved.Name
						})
						return
					}
					if trimmed == strings.TrimSpace(hero.lastSaved.Name) {
						hero.heroErr.Set("")
						hero.nameSig.Set(hero.lastSaved.Name)
						hero.editingName.Set(false)
						return
					}
					hero.editingName.Set(false)
					n := trimmed
					submitHeroPatch(
						protocol.UpdateBotRequest{Name: &n},
						func(item *protocol.BotDTO) {
							item.Name = n
						},
					)
				}

				// Sync external Bot updates (SSE bot_updated, standalone window) without boolean sync flags.
				extInit := false
				ui.Watch(heroMeta.Get, func(cur, _ inspectorHeroMeta) {
					if !extInit {
						extInit = true
						return
					}
					if hero.inFlightCount > 0 {
						return
					}
					if cur.AvatarIcon != hero.iconSig.Peek() && cur.AvatarIcon != protocol.NormalizeBotAvatarIcon(hero.lastSaved.AvatarIcon) {
						hero.lastSaved.AvatarIcon = cur.AvatarIcon
						hero.iconSig.Set(cur.AvatarIcon)
					}
					if cur.AvatarColor != hero.colorSig.Peek() && cur.AvatarColor != protocol.NormalizeBotAvatarColor(hero.lastSaved.AvatarColor) {
						hero.lastSaved.AvatarColor = cur.AvatarColor
						hero.colorSig.Set(cur.AvatarColor)
					}
					if !hero.editingName.Peek() && !hero.nameFocused && cur.Name != hero.lastSaved.Name {
						hero.lastSaved.Name = cur.Name
						if hero.nameSig.Peek() != cur.Name {
							hero.nameSig.Set(cur.Name)
						}
					}
				})

				// Live preview while editing Hero Name inline (memory-only preview; never writes SQLite).
				nameWatchInit := false
				ui.Watch(hero.nameSig.Get, func(val, _ string) {
					if !nameWatchInit {
						nameWatchInit = true
						return
					}
					if !hero.editingName.Peek() {
						return
					}
					trimmed := strings.TrimSpace(val)
					if trimmed == strings.TrimSpace(hero.lastSaved.Name) {
						hero.heroErr.Set("")
						if cur := sh.App.BotByID(b.ID); cur != nil && cur.Name != hero.lastSaved.Name {
							sh.App.ApplyBotLocalPreview(b.ID, func(item *protocol.BotDTO) {
								item.Name = hero.lastSaved.Name
							})
						}
						return
					}
					if trimmed == "" {
						hero.heroErr.Set("")
						return
					}
					if utf8.RuneCountInString(trimmed) > 50 {
						hero.heroErr.Set(trPeek(sh, "inspector.bot_name_too_long"))
						return
					}
					hero.heroErr.Set("")
					sh.App.ApplyBotLocalPreview(b.ID, func(item *protocol.BotDTO) {
						item.Name = trimmed
					})
				})

				ui.OnCleanup(func() {
					alive.Store(false)
					hero.nameFocused = false
					if !hero.editingName.Peek() {
						return
					}
					if currentAccountID() != startUID || sh.App.BotByID(b.ID) == nil {
						return
					}
					trimmed := strings.TrimSpace(hero.nameSig.Peek())
					if trimmed == strings.TrimSpace(hero.lastSaved.Name) {
						return
					}
					if !sh.App.OfflineMode.Peek() && trimmed != "" && utf8.RuneCountInString(trimmed) <= 50 && hero.inFlightCount == 0 && hero.heroErr.Peek() == "" {
						n := trimmed
						sh.App.EnqueueUpdateBot(sh.App.SessionContext(), b.ID, protocol.UpdateBotRequest{Name: &n}, nil)
						return
					}
					if hero.inFlightCount == 0 {
						rollbackHeroToLastSaved(true)
					}
				})

				// V6.0 Persistent Centered Hero (across Memory | Schedules | Settings, including default Fairy):
				// - Borderless 64x64 Live 3D Hero (exact 64x64 box, <=0.5px centering, zero hover gray box/border)
				//   with gentle 1.05x hover lift (disabled under ReduceMotion) + 20x20 bottom-right edit pencil badge fading in on hover
				//   -> 332px Popover carrying unified renderBot3DAppearancePicker (2x7 14 3D shapes + 1px divider + 11 colors)
				// - Clickable centered 17px Semibold name -> inline 208x32 TextInput (Enter/blur submit, Esc/empty revert)
				heroGaze := newBotAvatarGazeHandle(100)
				heroCol := ui.Column().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Padding(4, 16, 14, 16),
					s.Gap(8),
				)
				heroGaze.AttachHotzone(heroCol)
				heroCol.Children(func() {
					avatarBtn := ui.ButtonBase().Group().
						Label(trFn(sh, "inspector.change_avatar_a11y")).
						Tooltip(trFn(sh, "inspector.change_avatar_tip")).
						Style(
							s.Position(s.Relative),
							s.Size(64),
							s.Radius(16),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Overflow(s.Visible),
							s.Background(s.Transparent),
							s.BorderWidth(0),
							s.Cursor(s.CursorPointer),
							heroHoverScaleAttr(),
							pressScaleAttr(),
							ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animPop220}),
							s.Enter(s.Opacity(0.35), s.Scale(0.86), s.Rotate(-6)),
						).
						OnClick(func() {
							if sh.App.OfflineMode.Peek() {
								hero.heroErr.Set(model.T("err.offline_readonly"))
								return
							}
							hero.heroErr.Set("")
							hero.pickerOpen.Set(!hero.pickerOpen.Peek())
						}).
						Children(func() {
							renderBotAvatarView(BotAvatarProps{
								BotID:         b.ID,
								Scene:         AvatarSceneInspectorHero,
								ReactiveIcon:  func() string { return heroMeta.Get().AvatarIcon },
								ReactiveColor: func() string { return heroMeta.Get().AvatarColor },
								BoxSize:       64,
								IconSize:      64,
								Shell:         sh,
								Gaze:          heroGaze,
								MaxFPS:        60,
								WindowFocused: bindings.WindowFocused,
							})
							// V6.0 AC-05: 20x20 bottom-right edit pencil badge fades in on hover (Opacity 0 at rest, PassThrough)
							ui.Box().Label(trFn(sh, "inspector.edit_avatar_badge")).Style(
								s.Position(s.Absolute),
								s.Bottom(-2),
								s.Right(-2),
								s.Size(20),
								s.Radius(999),
								s.Background(elevatedSurfaceColor()),
								s.BorderWidth(0.5),
								s.BorderColor(hairlineDefaultColor()),
								elevation1Shadow(),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.Opacity(0),
								s.GroupHover(s.Opacity(1)),
								ui.Animate(&ui.Transition{Opacity: true, Animation: animHover140}),
							).PassThrough(true).Children(func() {
								renderIcon(sh, "pencil", svgPencil, 10.5, s.Palette.TextMuted)
							})
						})

					ui.PopoverBase(avatarBtn, hero.pickerOpen, func(panel ui.Element) {
						panel.Label(trFn(sh, "inspector.pick_avatar_panel")).Style(
							s.Direction(s.Vertical),
							s.Width(332),
							s.Padding(14),
							s.Gap(10),
							s.Radius(14),
							s.Background(elevatedSurfaceColor()),
							s.BorderWidth(0.5),
							s.BorderColor(hairlineDefaultColor()),
							elevation3Shadow(),
							popoverMotionAttr(),
						)
						ui.Dynamic(func() {
							_ = activeUILang(sh)
							renderBot3DAppearancePicker(
								hero.iconSig,
								hero.colorSig,
								true,
								nil,
								elevatedSurfaceColor(),
								func(_, _ string) { commitAvatarFields() },
							)
						})
						ui.Show(func() bool { return hero.heroErr.Get() != "" }, func() {
							flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), hero.heroErr)
						})
					}, ui.Placement{
						Side:       ui.SideBottom,
						Align:      s.Center,
						Offset:     8,
						EdgeMargin: 12,
					})

					// Inline Rename: view button <-> centered compact TextInput
					ui.Show(hero.editingName, func() {
						inp := ui.TextInput(hero.nameSig).
							Placeholder(trFn(sh, "inspector.bot_name_placeholder")).
							OnSubmit(commitInlineName).
							OnTextKey(func(k ui.TextKey) bool {
								if k.Key == ui.KeyEscape {
									cancelInlineName()
									return true
								}
								return false
							})
						inp.Label(trFn(sh, "inspector.bot_name_input_a11y")).
							Style(
								s.Width(208),
								s.Height(32),
								s.FontSize(15.5),
								s.FontWeight(s.Semibold),
								s.TextAlign(s.Center),
								s.Radius(8),
								s.Padding(0, 8),
								s.Background(elevatedSurfaceColor()),
								s.BorderWidth(1),
								s.BorderColor(s.Palette.Border),
								fairyInputFocusAttr(),
							).
							OnFocus(func(focused bool) {
								hero.nameFocused = focused
								if !focused && hero.editingName.Peek() {
									commitInlineName()
								}
							})
						nameInput = inp
						if ctx != nil {
							ctx.Post(func() {
								if nameInput != nil && nameInput.Valid() {
									nameInput.Focus()
									if n := utf8.RuneCountInString(hero.nameSig.Peek()); n > 0 {
										nameInput.SetTextSelection(0, n)
									}
								}
							})
						}
					}, func() {
						ui.ButtonBase().
							Label(trFn(sh, "inspector.edit_bot_name_a11y")).
							Tooltip(trFn(sh, "inspector.edit_bot_name_tip")).
							Style(
								s.MaxWidth(220),
								s.Padding(3, 10),
								s.Radius(8),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.Background(s.Transparent),
								s.Hover(s.Background(insetRowHoverColor())),
								s.Cursor(s.CursorText),
								ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
							).
							OnClick(func() {
								if sh.App.OfflineMode.Peek() {
									hero.heroErr.Set(model.T("err.offline_readonly"))
									return
								}
								hero.heroErr.Set("")
								curName := heroMeta.Peek().Name
								hero.lastSaved.Name = curName
								hero.nameSig.Set(curName)
								hero.editingName.Set(true)
							}).
							Children(func() {
								ui.Text(func() string {
									return heroMeta.Get().Name
								}).Style(
									typoTitle(),
									s.TextColor(s.Palette.Text),
									s.SingleLine(true),
								)
							})
					})

					ui.Show(func() bool { return hero.heroErr.Get() != "" }, func() {
						ui.Text(func() string { return hero.heroErr.Get() }).Style(
							s.FontSize(11.5),
							s.TextColor(s.Palette.Danger),
							s.TextAlign(s.Center),
							s.MaxWidth(232),
							s.LineHeight(1.35),
						)
					})
				})

				// V6.0 AC-05 Native macOS Recessed Segmented Control (记忆 | 提醒 | 设置)
				// Outer 28px r8 recessed track + 2px padding + sliding r6 elevated thumb (#FFFFFF Light / #2C2C2F Dark)
				ui.Box().Style(s.Width(s.Fill), s.Padding(0, 14, 10, 14)).Children(func() {
					ui.Box().Label(trFn(sh, "inspector.tabs_a11y")).Style(
						s.Width(s.Fill),
						s.Height(28),
						s.Radius(8),
						s.Padding(2),
						s.Background(inspectorSegmentedTrackBgColor()),
					).Children(func() {
						ui.Box().Style(
							s.Position(s.Relative),
							s.Width(s.Fill),
							s.Height(s.Fill),
						).Children(func() {
							ui.Box().Label(trFn(sh, "inspector.tab_thumb_a11y")).Style(
								s.Position(s.Absolute),
								s.Top(0),
								s.Bottom(0),
								s.Left(0),
								s.Width(s.Percent(100.0/3.0)),
								s.Radius(6),
								s.Background(inspectorSegmentedThumbBgColor()),
								s.BorderWidth(0.5),
								s.BorderColor(hairlineDefaultColor()),
								elevation1Shadow(),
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
								renderInspectorTabBtn(sh, bindings.InspectorTab, "inspector.tab.memory", InspectorTabMemory, nil)
								renderInspectorTabBtn(sh, bindings.InspectorTab, "inspector.tab.reminders", InspectorTabSchedules, func() {
									if sh.App != nil && !sh.App.OfflineMode.Peek() && !sh.App.SchedulesLoading.Peek() {
										go func() { _, _ = sh.App.LoadSchedules(context.Background()) }()
									}
								})
								renderInspectorTabBtn(sh, bindings.InspectorTab, "inspector.tab.settings", InspectorTabConfig, func() {
									if sh.App != nil && !sh.App.OfflineMode.Peek() {
										bs := sh.App.BotState(b.ID)
										if bs == nil || bs.BotMCPLoading == nil || !bs.BotMCPLoading.Peek() {
											sessCtx := sh.App.SessionContext()
											go func() { _, _ = sh.App.LoadBotMCPServers(sessCtx, b.ID) }()
										}
									}
								})
							})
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
								renderInspectorConfigTab(sh, b, heroMeta, bindings.SourceWindowID)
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

			})
		})
	})
}

func renderInspectorTabBtn(sh *ShellUI, tabSig *ui.Signal[int], titleKey string, tabIdx int, onActivate func()) {
	ui.ButtonBase().
		Label(func() string { return trfLive(sh, "inspector.tab_a11y", trLive(sh, titleKey)) }).
		Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Height(s.Fill),
			s.Padding(0, 4),
			s.Radius(6),
			s.Align(s.Center),
			s.Justify(s.Center),
			pressScaleAttr(),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(func() {
			tabSig.Set(tabIdx)
			if onActivate != nil {
				onActivate()
			}
		}).
		Children(func() {
			ui.Text(trFn(sh, titleKey)).Style(s.Dynamic(func() s.Attr {
				fs := float32(12.5)
				if isEnglishUI(sh) {
					fs = 12
				}
				if tabSig.Get() == tabIdx {
					return s.Of(s.FontSize(fs), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), s.SingleLine(true))
				}
				return s.Of(s.FontSize(fs), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
			}))
		})
}

// renderInspectorConfigTab implements V5.9 §4.2 ultra-minimal Bot Settings tab:
// Strictly ONLY "专属外部连接" (3-state insetGroup + shared 440x580 modal with edit-mode delete)
// and bottom "删除助手" (hidden for default Fairy).
func renderInspectorConfigTab(
	sh *ShellUI,
	b protocol.BotDTO,
	heroMeta *ui.Memo[inspectorHeroMeta],
	sourceWindowID string,
) {
	bs := sh.App.BotState(b.ID)
	tabErr := ui.NewSignal("")
	tabNotice := ui.NewSignal("")
	var alive atomic.Bool
	alive.Store(true)
	ui.OnCleanup(func() { alive.Store(false) })

	currentAccountID := func() string {
		if u := sh.App.CurrentUser.Peek(); u != nil {
			return u.ID
		}
		return ""
	}

	mcpModal := mountSharedMCPModal(sh, mcpModalConfig{
		Scope: mcpModalScopeBot,
		BotID: b.ID,
		OnSaved: func(notice, testWarn string) {
			tabNotice.Set(notice)
			tabErr.Set(testWarn)
		},
		OnDeleted: func(serverName string) {
			tabErr.Set("")
			if serverName != "" {
				tabNotice.Set(trfPeek(sh, "inspector.mcp_deleted_named", serverName))
			} else {
				tabNotice.Set(trPeek(sh, "inspector.mcp_deleted"))
			}
		},
		OnPageErr: func(errMsg string) {
			tabErr.Set(errMsg)
		},
	})

	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		ui.Show(func() bool { return tabErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), tabErr)
		})
		ui.Show(func() bool { return tabNotice.Get() != "" }, func() {
			flatInlineNoticeSig(emeraldBadgeTextColor(), emeraldBadgeBgColor(), tabNotice)
		})

		// Block 1: 专属外部连接
		ui.Dynamic(func() {
			_ = activeUILang(sh)
			var servers []protocol.MCPServerDTO
			var policy protocol.PersonalMCPPolicyDTO
			var hasPolicy bool
			var totalPersonal int
			if bs != nil {
				if bs.BotMCPServers != nil {
					servers = bs.BotMCPServers.Get()
				}
				if bs.BotMCPPolicy != nil {
					if p := bs.BotMCPPolicy.Get(); p != nil {
						policy = *p
						hasPolicy = true
					}
				}
				if bs.BotMCPTotalPersonalCount != nil {
					totalPersonal = bs.BotMCPTotalPersonalCount.Get()
				}
			}
			// Fallback to global ConnectionsOverview policy before the first BotMCP load resolves.
			if !hasPolicy {
				if ov := sh.App.ConnectionsOverview.Get(); ov != nil {
					policy = ov.PersonalPolicy
					if totalPersonal == 0 {
						totalPersonal = ov.TotalPersonalMCPCount
					}
				}
			}
			maxCount := policy.MaxPerUser
			if maxCount <= 0 {
				maxCount = 10
			}
			atLimit := totalPersonal >= maxCount

			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				var addBtn func()
				if policy.AllowPersonalMCP {
					addBtn = func() {
						btn := ui.ButtonBase().
							Label(tr(sh, "inspector.mcp_add_a11y")).
							Style(
								s.Height(26),
								s.Padding(0, 10),
								s.Radius(7),
								s.Background(elevatedSurfaceColor()),
								s.BorderWidth(0.5),
								s.BorderColor(hairlineDefaultColor()),
								elevation1Shadow(),
								s.Hover(s.Background(hoverSurfaceColor())),
								pressScaleAttr(),
								s.Disabled(s.Opacity(0.45)),
								s.NoShrink(true),
								s.Align(s.Center),
								s.Justify(s.Center),
								ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
							).
							Disabled(func() bool {
								return sh.App.OfflineMode.Get() || atLimit
							}).
							OnClick(func() {
								tabErr.Set("")
								tabNotice.Set("")
								mcpModal.OpenCreate()
							}).
							Children(func() {
								ui.Text(tr(sh, "inspector.mcp_add_btn")).Style(
									s.FontSize(11.5),
									s.FontWeight(s.Medium),
									s.TextColor(s.Palette.Text),
								)
							})
						if sh.App.OfflineMode.Get() {
							btn.Tooltip(tr(sh, "inspector.mcp_offline_tip"))
						} else if atLimit {
							btn.Tooltip(trf(sh, "inspector.mcp_limit_tip", maxCount))
						}
					}
				}
				sectionHeader(tr(sh, "inspector.mcp_section_title"), addBtn)

				ui.Text(tr(sh, "inspector.mcp_section_desc")).Style(
					s.FontSize(11.5),
					s.TextColor(s.Palette.TextMuted),
					s.Padding(0, 6),
					s.MarginBottom(6),
					s.LineHeight(1.4),
				)

				insetGroup(func() {
					if !policy.AllowPersonalMCP {
						ui.Box().Style(s.Width(s.Fill), s.Padding(18, 14), s.Align(s.Center)).Children(func() {
							ui.Text(tr(sh, "inspector.mcp_admin_disabled")).Style(
								s.FontSize(12),
								s.TextColor(s.Palette.TextMuted),
								s.TextAlign(s.Center),
								s.LineHeight(1.45),
							)
						})
						return
					}
					if len(servers) == 0 {
						ui.Box().Style(s.Width(s.Fill), s.Padding(20, 14), s.Align(s.Center)).Children(func() {
							ui.Text(tr(sh, "inspector.mcp_empty")).Style(
								s.FontSize(12),
								s.TextColor(textTertiaryColor()),
								s.TextAlign(s.Center),
							)
						})
						return
					}
					for i, item := range servers {
						if i > 0 {
							insetGroupDivider()
						}
						srv := item
						rowToggle := ui.NewSignal(srv.IsEnabled)
						lastConfirmed := srv.IsEnabled
						swInFlight := ui.NewSignal(false)
						ui.Watch(rowToggle.Get, func(on, prev bool) {
							if on == prev || on == lastConfirmed {
								return
							}
							if swInFlight.Peek() {
								rowToggle.Set(lastConfirmed)
								return
							}
							if sh.App.OfflineMode.Peek() {
								rowToggle.Set(lastConfirmed)
								tabErr.Set(model.T("err.offline_readonly"))
								return
							}
							swInFlight.Set(true)
							startUID := currentAccountID()
							sessCtx := sh.App.SessionContext()
							go func(serverID string, next bool) {
								_, err := sh.App.UpdateBotMCPServer(sessCtx, b.ID, serverID, protocol.UpdateMCPServerRequest{
									IsEnabled: &next,
								})
								sh.App.RunOnUI(func() {
									if !alive.Load() || currentAccountID() != startUID {
										return
									}
									swInFlight.Set(false)
									if err != nil {
										rowToggle.Set(lastConfirmed)
										tabErr.Set(formatAdminAPIError(err))
										return
									}
									lastConfirmed = next
									tabErr.Set("")
								})
							}(srv.ID, on)
						})

						dotCol := s.Palette.Success
						statusText := trCount(sh, srv.ToolCount, "inspector.mcp_status_tools_one", "inspector.mcp_status_tools", srv.ToolCount)
						if !srv.IsEnabled {
							dotCol = textTertiaryColor()
							statusText = tr(sh, "common.disabled")
						} else if strings.TrimSpace(srv.LastError) != "" {
							dotCol = s.Palette.Warning
							statusText = tr(sh, "inspector.mcp_status_error")
						} else if srv.ToolCount == 0 {
							statusText = tr(sh, "inspector.mcp_status_pending")
						}

						// Strictly isolated left clickable detail button + right fairySwitch hotzone.
						ui.Row().Style(
							s.Width(s.Fill),
							s.Align(s.Center),
						).Children(func() {
							ui.ButtonBase().
								Label(trf(sh, "inspector.mcp_edit_a11y", srv.Name)).
								Style(
									s.Grow(1),
									s.MinWidth(0),
									s.Padding(10, 8, 10, 12),
									s.Align(s.Start),
									s.Justify(s.Center),
									s.Cursor(s.CursorPointer),
									s.Hover(s.Background(insetRowHoverColor())),
									ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
								).
								OnClick(func() {
									tabErr.Set("")
									tabNotice.Set("")
									mcpModal.OpenEdit(srv)
								}).
								Children(func() {
									ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
										ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
											statusDot(dotCol)
											ui.Text(srv.Name).Style(
												s.FontSize(13),
												s.FontWeight(s.Medium),
												s.TextColor(s.Palette.Text),
												s.SingleLine(true),
												s.Shrink(1),
												s.MinWidth(0),
											)
											if srv.AllowPrivateIP {
												statusPill(tr(sh, "inspector.mcp_local_badge"), mutedBadgeTextColor(), mutedBadgeBgColor())
											}
										})
										ui.Text(statusText).Style(
											s.FontSize(11.5),
											s.TextColor(s.Palette.TextMuted),
											s.SingleLine(true),
											tnumAttr(),
										)
									})
								})

							ui.Box().Style(
								s.Padding(0, 12, 0, 4),
								s.NoShrink(true),
							).Children(func() {
								fairySwitch(rowToggle, "").
									Label(trf(sh, "inspector.mcp_enable_a11y", srv.Name)).
									Disabled(func() bool {
										return sh.App.OfflineMode.Get() || swInFlight.Get()
									})
							})
						})
					}
				})
			})
		})

		// Block 2: Delete custom Bot (strictly hidden for default Fairy, reactive to live bot updates)
		ui.Show(func() bool {
			return !heroMeta.Get().IsDefault
		}, func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.Start),
				s.Padding(12, 2, 2, 2),
				s.BorderWidth(0.5, 0, 0, 0),
				s.BorderColor(hairlineSubtleColor()),
			).Children(func() {
				textLinkBtn(trFn(sh, "inspector.delete_bot"), s.Palette.Danger, func() {
					curBot := b
					if latest := sh.App.BotByID(b.ID); latest != nil {
						curBot = *latest
					} else {
						meta := heroMeta.Peek()
						curBot.Name = meta.Name
						curBot.IsDefault = meta.IsDefault
					}
					sh.OpenDeleteBotDialogForWindow(curBot, sourceWindowID)
				})
			})
		})
	})
}
