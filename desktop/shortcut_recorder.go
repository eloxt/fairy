package main

import (
	"runtime"
	"strings"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/quickchat"
)

var (
	shortcutUnassignedLabel   = trLang(model.LangZhHans, "shortcut.unassigned")
	shortcutRecordingLabel    = trLang(model.LangZhHans, "shortcut.recording")
	shortcutRecordingHintText = trLang(model.LangZhHans, "shortcut.recording_hint")
	shortcutClearedNotice     = trLang(model.LangZhHans, "shortcut.cleared_notice")
	shortcutUpdatedNotice     = trLang(model.LangZhHans, "shortcut.updated_notice")
	shortcutConflictNotice    = trLang(model.LangZhHans, "shortcut.conflict_notice")
)

var (
	shortcutPauseHooksMu sync.RWMutex
	shortcutPauseHooks   = map[*ShellUI]func(bool){}
)

// SetShortcutPauseHook binds a per-ShellUI callback invoked when any shortcut recorder enters
// or leaves recording mode, allowing DesktopShell to suspend/resume OS global hotkeys cleanly.
func SetShortcutPauseHook(sh *ShellUI, fn func(paused bool)) {
	if sh == nil {
		return
	}
	shortcutPauseHooksMu.Lock()
	if fn == nil {
		delete(shortcutPauseHooks, sh)
	} else {
		shortcutPauseHooks[sh] = fn
	}
	shortcutPauseHooksMu.Unlock()
}

func setShellShortcutsPaused(sh *ShellUI, paused bool) {
	if sh == nil {
		return
	}
	shortcutPauseHooksMu.RLock()
	fn := shortcutPauseHooks[sh]
	shortcutPauseHooksMu.RUnlock()
	if fn != nil {
		fn(paused)
	}
}

func isMacPlatform(platformOS string) bool {
	p := strings.ToLower(strings.TrimSpace(platformOS))
	if p == "" {
		p = runtime.GOOS
	}
	return p == "darwin" || p == "macos"
}

func defaultMainKeyShortcutForPlatform(platformOS string) ui.KeyShortcut {
	if isMacPlatform(platformOS) {
		return ui.KeyShortcut{Mods: ui.Super | ui.Shift, Key: ui.KeyF}
	}
	return ui.KeyShortcut{Mods: ui.Ctrl | ui.Shift, Key: ui.KeyF}
}

func defaultQuickChatKeyShortcutForPlatform(platformOS string) ui.KeyShortcut {
	if isMacPlatform(platformOS) {
		return ui.KeyShortcut{Mods: ui.Alt, Key: ui.KeySpace}
	}
	return ui.KeyShortcut{Mods: ui.Alt | ui.Shift, Key: ui.KeySpace}
}

// parseShortcutForPlatform parses an accelerator string for the target platformOS.
// Empty string returns (KeyShortcut{}, nil) so explicitly cleared shortcuts remain unassigned.
func parseShortcutForPlatform(raw, platformOS string) (ui.KeyShortcut, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ui.KeyShortcut{}, nil
	}
	norm := trimmed
	parts := strings.Split(trimmed, "+")
	for i, part := range parts {
		tok := strings.ToLower(strings.TrimSpace(part))
		if tok == "cmdorctrl" || tok == "commandorcontrol" {
			if isMacPlatform(platformOS) {
				parts[i] = "Super"
			} else {
				parts[i] = "Ctrl"
			}
		}
	}
	norm = strings.Join(parts, "+")
	return ui.ParseKeyShortcut(norm)
}

// shortcutsEqualForPlatform compares two accelerator strings canonically on platformOS.
// Two empty strings are equal; an empty string never equals a non-empty default.
func shortcutsEqualForPlatform(a, b, platformOS string) bool {
	ca := quickchat.CanonicalAccelerator(a, platformOS)
	cb := quickchat.CanonicalAccelerator(b, platformOS)
	return ca == cb
}

type appMenuShortcutEntry struct {
	accelerator string
	labelKey    string
	macOnly     bool
	nonMacOnly  bool
}

var builtInAppMenuShortcuts = []appMenuShortcutEntry{
	{accelerator: "CmdOrCtrl+,", labelKey: "shortcut.menu.settings"},
	{accelerator: "CmdOrCtrl+N", labelKey: "shortcut.menu.new_bot"},
	{accelerator: "CmdOrCtrl+K", labelKey: "shortcut.menu.palette"},
	{accelerator: "CmdOrCtrl+F", labelKey: "shortcut.menu.find_in_chat"},
	{accelerator: "CmdOrCtrl+\\", labelKey: "shortcut.menu.toggle_side"},
	{accelerator: "CmdOrCtrl+Shift+\\", labelKey: "shortcut.menu.toggle_insp"},
	{accelerator: "CmdOrCtrl+W", labelKey: "shortcut.menu.close_win"},
	{accelerator: "CmdOrCtrl+Q", labelKey: "shortcut.menu.quit", macOnly: true},
	{accelerator: "CmdOrCtrl+H", labelKey: "shortcut.menu.hide", macOnly: true},
	{accelerator: "CmdOrCtrl+Alt+H", labelKey: "shortcut.menu.hide_others", macOnly: true},
	{accelerator: "CmdOrCtrl+M", labelKey: "shortcut.menu.minimize", macOnly: true},
	{accelerator: "Ctrl+Super+F", labelKey: "shortcut.menu.fullscreen", macOnly: true},
	{accelerator: "F11", labelKey: "shortcut.menu.fullscreen", nonMacOnly: true},
	{accelerator: "CmdOrCtrl+Z", labelKey: "shortcut.menu.undo"},
	{accelerator: "CmdOrCtrl+Shift+Z", labelKey: "shortcut.menu.redo"},
	{accelerator: "Ctrl+Y", labelKey: "shortcut.menu.redo", nonMacOnly: true},
	{accelerator: "CmdOrCtrl+X", labelKey: "shortcut.menu.cut"},
	{accelerator: "CmdOrCtrl+C", labelKey: "shortcut.menu.copy"},
	{accelerator: "CmdOrCtrl+V", labelKey: "shortcut.menu.paste"},
	{accelerator: "CmdOrCtrl+A", labelKey: "shortcut.menu.select_all"},
}

// appMenuShortcutName returns the localized menu item label if acc collides with a built-in
// in-app menu accelerator on platformOS.
func appMenuShortcutName(acc, platformOS string) (string, bool) {
	if strings.TrimSpace(acc) == "" {
		return "", false
	}
	isMac := isMacPlatform(platformOS)
	for _, entry := range builtInAppMenuShortcuts {
		if entry.macOnly && !isMac {
			continue
		}
		if entry.nonMacOnly && isMac {
			continue
		}
		if quickchat.ShortcutsConflict(acc, entry.accelerator, platformOS) {
			return tUI(entry.labelKey), true
		}
	}
	return "", false
}

func formatAppMenuConflictNotice(menuLabel string) string {
	return tUIf("shortcut.app_menu_conflict", menuLabel)
}

func isRecordableShortcut(ks ui.KeyShortcut) bool {
	if ks.IsZero() || ks.Accelerator() == "" {
		return false
	}
	if ks.Key >= ui.KeyF1 && ks.Key <= ui.KeyF12 {
		return true
	}
	return ks.Mods&(ui.Super|ui.Ctrl|ui.Alt) != 0
}

var shortcutDisplayKeyNames = map[ui.Key]string{
	ui.KeyEnter:        "Enter",
	ui.KeyTab:          "Tab",
	ui.KeySpace:        "Space",
	ui.KeyBackspace:    "Backspace",
	ui.KeyDelete:       "Delete",
	ui.KeyEscape:       "Esc",
	ui.KeyLeft:         "←",
	ui.KeyRight:        "→",
	ui.KeyUp:           "↑",
	ui.KeyDown:         "↓",
	ui.KeyHome:         "Home",
	ui.KeyEnd:          "End",
	ui.KeyPageUp:       "PgUp",
	ui.KeyPageDown:     "PgDn",
	ui.KeyF1:           "F1",
	ui.KeyF2:           "F2",
	ui.KeyF3:           "F3",
	ui.KeyF4:           "F4",
	ui.KeyF5:           "F5",
	ui.KeyF6:           "F6",
	ui.KeyF7:           "F7",
	ui.KeyF8:           "F8",
	ui.KeyF9:           "F9",
	ui.KeyF10:          "F10",
	ui.KeyF11:          "F11",
	ui.KeyF12:          "F12",
	ui.KeyMinus:        "-",
	ui.KeyEqual:        "=",
	ui.KeyComma:        ",",
	ui.KeyPeriod:       ".",
	ui.KeySlash:        "/",
	ui.KeySemicolon:    ";",
	ui.KeyQuote:        "'",
	ui.KeyBracketLeft:  "[",
	ui.KeyBracketRight: "]",
	ui.KeyBackslash:    "\\",
	ui.KeyBackquote:    "`",
}

func shortcutKeyLabel(key ui.Key, isMac bool) string {
	if key >= ui.KeyA && key <= ui.KeyZ {
		return string(rune('A' + (key - ui.KeyA)))
	}
	if key >= ui.Key0 && key <= ui.Key9 {
		return string(rune('0' + (key - ui.Key0)))
	}
	if isMac {
		switch key {
		case ui.KeyEnter:
			return "↩"
		case ui.KeyTab:
			return "⇥"
		case ui.KeyBackspace:
			return "⌫"
		case ui.KeyDelete:
			return "⌦"
		case ui.KeyEscape:
			return "⎋"
		case ui.KeyPageUp:
			return "⇞"
		case ui.KeyPageDown:
			return "⇟"
		case ui.KeyHome:
			return "↖"
		case ui.KeyEnd:
			return "↘"
		}
	}
	if name, ok := shortcutDisplayKeyNames[key]; ok {
		return name
	}
	return ui.KeyShortcut{Key: key}.String()
}

// formatKeyShortcutForPlatform renders a recorded shortcut in native platform typography:
// macOS uses Fairy's V6.0 modifier glyph order (⌃⌥⌘⇧, with a space before Space, e.g. "⌥ Space", "⌘⇧F");
// Windows/other uses "Ctrl+Alt+Shift+Win+Key" (e.g. "Alt+Shift+Space", "Ctrl+Shift+F").
func formatKeyShortcutForPlatform(ks ui.KeyShortcut, platformOS string) string {
	if ks.IsZero() {
		return ""
	}
	isMac := isMacPlatform(platformOS)
	keyLabel := shortcutKeyLabel(ks.Key, isMac)
	if isMac {
		var b strings.Builder
		if ks.Mods&ui.Ctrl != 0 {
			b.WriteString("⌃")
		}
		if ks.Mods&ui.Alt != 0 {
			b.WriteString("⌥")
		}
		if ks.Mods&ui.Super != 0 {
			b.WriteString("⌘")
		}
		if ks.Mods&ui.Shift != 0 {
			b.WriteString("⇧")
		}
		if b.Len() > 0 && ks.Key == ui.KeySpace {
			b.WriteByte(' ')
		}
		b.WriteString(keyLabel)
		return b.String()
	}

	parts := make([]string, 0, 5)
	if ks.Mods&ui.Ctrl != 0 {
		parts = append(parts, "Ctrl")
	}
	if ks.Mods&ui.Alt != 0 {
		parts = append(parts, "Alt")
	}
	if ks.Mods&ui.Shift != 0 {
		parts = append(parts, "Shift")
	}
	if ks.Mods&ui.Super != 0 {
		if strings.EqualFold(strings.TrimSpace(platformOS), "windows") {
			parts = append(parts, "Win")
		} else {
			parts = append(parts, "Super")
		}
	}
	parts = append(parts, keyLabel)
	return strings.Join(parts, "+")
}

// formatModifiersHeldForPlatform renders live held modifiers during recording,
// e.g. "⌘⇧…" on macOS or "Ctrl+Shift+…" on Windows.
func formatModifiersHeldForPlatform(mods ui.Modifiers, platformOS string) string {
	mods &= ui.Super | ui.Ctrl | ui.Alt | ui.Shift
	if mods == 0 {
		return ""
	}
	if isMacPlatform(platformOS) {
		var b strings.Builder
		if mods&ui.Ctrl != 0 {
			b.WriteString("⌃")
		}
		if mods&ui.Alt != 0 {
			b.WriteString("⌥")
		}
		if mods&ui.Super != 0 {
			b.WriteString("⌘")
		}
		if mods&ui.Shift != 0 {
			b.WriteString("⇧")
		}
		b.WriteString("…")
		return b.String()
	}
	parts := make([]string, 0, 4)
	if mods&ui.Ctrl != 0 {
		parts = append(parts, "Ctrl")
	}
	if mods&ui.Alt != 0 {
		parts = append(parts, "Alt")
	}
	if mods&ui.Shift != 0 {
		parts = append(parts, "Shift")
	}
	if mods&ui.Super != 0 {
		if strings.EqualFold(strings.TrimSpace(platformOS), "windows") {
			parts = append(parts, "Win")
		} else {
			parts = append(parts, "Super")
		}
	}
	return strings.Join(parts, "+") + "+…"
}

type shortcutSettingRowOpts struct {
	sh              *ShellUI
	id              string
	title           string
	titleKey        string
	sub             string
	subKey          string
	sig             *ui.Signal[ui.KeyShortcut]
	defaultShortcut ui.KeyShortcut
	defaultAcc      string
	platformName    string
	activeRecorder  *ui.Signal[string]
}

// renderShortcutSettingRow renders one V6.0 localized shortcut row inside "设置 → 通用 → 快捷键":
// Right-side controls align strictly left-to-right with the recorder capsule pinned to the right edge:
//
//	[ 重置 (on demand) ]  Gap(6)  [ 24x24 r6 × (fade-in on hover/focus, always visible when recording) ]  Gap(6)  [ Capsule (Height 28, MinWidth 112, r7) ]
func renderShortcutSettingRow(opts shortcutSettingRowOpts) {
	ctx := ui.Current()
	heldMods := ui.NewSignal(ui.Modifiers(0))
	rowFocused := ui.NewSignal(false)

	isRecording := ui.NewMemo(func() bool {
		return opts.activeRecorder.Get() == opts.id
	})
	isCustom := ui.NewMemo(func() bool {
		return !shortcutsEqualForPlatform(opts.sig.Get().Accelerator(), opts.defaultAcc, opts.platformName)
	})
	showClear := ui.NewMemo(func() bool {
		return !isRecording.Get() && !opts.sig.Get().IsZero()
	})
	shownText := ui.NewMemo(func() string {
		_ = activeUILang(opts.sh)
		if isRecording.Get() {
			mods := heldMods.Get()
			if ctx != nil {
				mods |= ctx.Modifiers()
			}
			if m := formatModifiersHeldForPlatform(mods, opts.platformName); m != "" {
				return m
			}
			return trLive(opts.sh, "shortcut.recording")
		}
		ks := opts.sig.Get()
		if ks.IsZero() {
			return trLive(opts.sh, "shortcut.unassigned")
		}
		return formatKeyShortcutForPlatform(ks, opts.platformName)
	})
	if ctx != nil {
		modsInit := false
		ui.Watch(ctx.Modifiers, func(cur, _ ui.Modifiers) {
			if !modsInit {
				modsInit = true
				return
			}
			if isRecording.Peek() {
				heldMods.Set(cur & (ui.Super | ui.Ctrl | ui.Alt | ui.Shift))
			}
		})
	}

	var capsuleEl ui.Element

	startRecording := func() {
		initialMods := ui.Modifiers(0)
		if ctx != nil {
			initialMods = ctx.Modifiers() & (ui.Super | ui.Ctrl | ui.Alt | ui.Shift)
		}
		heldMods.Set(initialMods)
		opts.activeRecorder.Set(opts.id)
		if capsuleEl.Valid() {
			capsuleEl.Focus()
		}
		if ctx != nil {
			ctx.Announce(trPeek(opts.sh, "shortcut.recording"))
		}
	}
	stopRecording := func() {
		heldMods.Set(0)
		if opts.activeRecorder.Peek() == opts.id {
			opts.activeRecorder.Set("")
		}
	}

	titleFn := func() string {
		if opts.titleKey != "" {
			return trLive(opts.sh, opts.titleKey)
		}
		return opts.title
	}
	subFn := func() string {
		if opts.subKey != "" {
			return trLive(opts.sh, opts.subKey)
		}
		return opts.sub
	}
	hasSub := opts.subKey != "" || strings.TrimSpace(opts.sub) != ""

	ui.Row().
		Group().
		Style(
			s.Width(s.Fill),
			s.MinHeight(48),
			s.Padding(11, 16),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(14),
		).
		Children(func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
				ui.Text(titleFn).Style(s.FontSize(13.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
				if hasSub {
					ui.Text(subFn).Style(typoCaption(), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.4))
				}
			})

			ui.Row().Style(s.Align(s.Center), s.Justify(s.End), s.Gap(6), s.NoShrink(true)).Children(func() {
				// 1. On-demand "重置"/"Reset" button: rendered ONLY when current value != platform default (including unassigned).
				ui.Show(isCustom, func() {
					ui.ButtonBase().
						Label(func() string { return trfLive(opts.sh, "shortcut.reset_a11y", titleFn()) }).
						Style(
							s.Padding(3, 6),
							s.Radius(6),
							s.Hover(s.Background(hoverSurfaceColor())),
							pressScaleAttr(),
							ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
						).
						OnFocus(func(in bool) { rowFocused.Set(in) }).
						OnClick(func() {
							stopRecording()
							opts.sig.Set(opts.defaultShortcut)
						}).
						Children(func() {
							ui.Text(trFn(opts.sh, "shortcut.reset")).Style(
								s.FontSize(12),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.TextMuted),
								s.Hover(s.TextColor(s.Palette.Text)),
							)
						})
				})

				// 2a. Recording-state × cancel button: always visible (Opacity 1), cancels recording without mutating value.
				ui.Show(isRecording, func() {
					ui.Box().
						Group().
						Role(ui.RoleButton).
						Label(func() string { return trfLive(opts.sh, "shortcut.cancel_rec_a11y", titleFn()) }).
						Tooltip(trFn(opts.sh, "shortcut.cancel_rec_tip")).
						Style(
							s.Size(24),
							s.Radius(6),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
							s.Cursor(s.CursorPointer),
							s.Opacity(1),
							s.Hover(s.Background(hoverSurfaceColor())),
							pressScaleAttr(),
							ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
						).
						OnClick(func() {
							stopRecording()
						}).
						Children(func() {
							renderIcon(opts.sh, "xmark", svgClose, 12, s.Palette.TextMuted).
								Style(s.GroupHover(s.TextColor(s.Palette.Text)))
						})
				})

				// 2b. Assigned-state × clear button: Opacity 0 at rest, 120ms fade-in on row hover or focus.
				// Hidden completely when unassigned ("未设置"/"Not set").
				ui.Show(showClear, func() {
					ui.Box().
						Group().
						Role(ui.RoleButton).
						Label(func() string { return trfLive(opts.sh, "shortcut.clear_a11y", titleFn()) }).
						Tooltip(trFn(opts.sh, "shortcut.clear_tip")).
						Style(
							s.Size(24),
							s.Radius(6),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
							s.Cursor(s.CursorPointer),
							s.Dynamic(func() s.Attr {
								if rowFocused.Get() {
									return s.Opacity(1)
								}
								return s.Opacity(0)
							}),
							s.GroupHover(s.Opacity(1)),
							s.Hover(s.Background(hoverSurfaceColor())),
							pressScaleAttr(),
							ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
						).
						OnClick(func() {
							stopRecording()
							opts.sig.Set(ui.KeyShortcut{})
						}).
						Children(func() {
							renderIcon(opts.sh, "xmark", svgClose, 12, s.Palette.TextMuted).
								Style(s.GroupHover(s.TextColor(s.Palette.Text)))
						})
				})

				// 3. Localized V6.0 + V3.2 D-4 shortcut recorder capsule (pinned to right edge, MinWidth 136, zero horizontal jitter).
				capsule := ui.Box().
					Ref(&capsuleEl).
					Focusable().
					Role(ui.RoleButton).
					Label(func() string { return trfLive(opts.sh, "shortcut.capsule_a11y", titleFn()) }).
					Value(shownText).
					Style(
						s.Height(28),
						s.MinWidth(136),
						s.Padding(0, 10),
						s.Radius(7),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.NoShrink(true),
						s.Cursor(s.CursorPointer),
						s.Dynamic(func() s.Attr {
							if isRecording.Get() {
								return s.Of(
									s.Background(s.LightDark(s.RGBA(0, 0, 0, 0.055), s.RGBA(255, 255, 255, 0.085))),
									s.BorderWidth(0.5),
									s.BorderColor(s.LightDark(s.RGBA(0, 0, 0, 0.24), s.RGBA(255, 255, 255, 0.28))),
									s.Shadow(s.BoxShadow{
										Spread: 2.5,
										Color:  s.LightDark(s.RGBA(0, 0, 0, 0.05), s.RGBA(255, 255, 255, 0.06)),
									}),
								)
							}
							if opts.sig.Get().IsZero() {
								return s.Of(
									s.Background(s.LightDark(s.RGBA(0, 0, 0, 0.025), s.RGBA(255, 255, 255, 0.035))),
									s.BorderWidth(0.5),
									s.BorderColor(hairlineSubtleColor()),
									s.Shadow(s.BoxShadow{}),
									s.Hover(
										s.Background(s.LightDark(s.RGBA(0, 0, 0, 0.05), s.RGBA(255, 255, 255, 0.065))),
										s.BorderColor(hairlineDefaultColor()),
									),
								)
							}
							return s.Of(
								s.Background(s.LightDark(s.Hex("#FFFFFF"), s.Hex("#262629"))),
								s.BorderWidth(0.5),
								s.BorderColor(hairlineDefaultColor()),
								s.Shadow(s.BoxShadow{
									Y:     0.5,
									Blur:  1.5,
									Color: s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(0, 0, 0, 0.30)),
								}),
								s.Hover(s.Background(s.LightDark(s.RGBA(0, 0, 0, 0.045), s.RGBA(255, 255, 255, 0.06)))),
							)
						}),
						pressScaleAttr(),
						ui.Animate(&ui.Transition{Colors: true, Shadow: true, Pose: true, Animation: animPress120}),
					).
					OnPointer(func(pe ui.PointerEvent) {
						// When switching directly from another active shortcut recorder row via mouse click,
						// hand off activeRecorder on primary PointerPress before the previous row's deferred
						// blur handler runs, keeping OS hotkey pause & recording-safe menu active uninterrupted.
						if pe.Kind == ui.PointerPress && pe.Button == 0 {
							cur := opts.activeRecorder.Peek()
							if cur != "" && cur != opts.id {
								startRecording()
							}
						}
					}).
					OnClick(func() {
						if !isRecording.Peek() {
							startRecording()
						}
					}).
					OnFocus(func(in bool) {
						rowFocused.Set(in)
						if !in {
							if ctx == nil {
								stopRecording()
								return
							}
							ctx.Post(func() {
								if !rowFocused.Peek() && opts.activeRecorder.Peek() == opts.id {
									stopRecording()
								}
							})
						}
					}).
					OnKey(func(k ui.KeyEvent) bool {
						if !isRecording.Peek() {
							if (k.Key == ui.KeyEnter || k.Key == ui.KeySpace) && k.Mods == 0 {
								startRecording()
								return true
							}
							return false
						}
						mods := k.Mods & (ui.Super | ui.Ctrl | ui.Alt | ui.Shift)
						switch {
						case k.Key == ui.KeyUnknown:
							heldMods.Set(mods)
							return true
						case k.Key == ui.KeyTab && k.Mods&^ui.Shift == 0:
							stopRecording()
							return false
						case k.Key == ui.KeyEscape && k.Mods == 0:
							stopRecording()
							return true
						case (k.Key == ui.KeyBackspace || k.Key == ui.KeyDelete) && k.Mods == 0:
							if !opts.sig.Peek().IsZero() {
								opts.sig.Set(ui.KeyShortcut{})
							}
							stopRecording()
							return true
						}
						ks := ui.KeyShortcut{Mods: mods, Key: k.Key}
						if !isRecordableShortcut(ks) {
							return true
						}
						cur := opts.sig.Peek()
						if !cur.IsZero() && shortcutsEqualForPlatform(ks.Accelerator(), cur.Accelerator(), opts.platformName) {
							stopRecording()
							return true
						}
						opts.sig.Set(ks)
						stopRecording()
						return true
					}).
					OnKeyUp(func(k ui.KeyEvent) bool {
						if !isRecording.Peek() {
							return false
						}
						if k.Key == ui.KeyUnknown {
							heldMods.Set(k.Mods & (ui.Super | ui.Ctrl | ui.Alt | ui.Shift))
							return true
						}
						return false
					})

				capsule.Children(func() {
					ui.Column().Style(s.Align(s.Center), s.Justify(s.Center)).Children(func() {
						ui.Text(shownText).Style(s.Dynamic(func() s.Attr {
							if isRecording.Get() {
								return s.Of(s.FontSize(12.5), s.FontWeight(s.Medium), tnumAttr(), s.SingleLine(true), s.TextColor(s.Palette.Text))
							}
							if opts.sig.Get().IsZero() {
								return s.Of(s.FontSize(12), s.FontWeight(s.Regular), s.SingleLine(true), s.TextColor(s.Palette.TextMuted))
							}
							return s.Of(s.FontSize(12.5), s.FontWeight(s.Medium), tnumAttr(), s.SingleLine(true), s.TextColor(s.Palette.Text))
						}))
						// Hold original chord width while recording so wide bindings (e.g. Alt+Shift+Space) never jump horizontally.
						ui.Show(func() bool {
							return isRecording.Get() && !opts.sig.Get().IsZero()
						}, func() {
							ui.Text(func() string {
								return formatKeyShortcutForPlatform(opts.sig.Get(), opts.platformName)
							}).Style(
								s.FontSize(12.5),
								s.FontWeight(s.Medium),
								tnumAttr(),
								s.SingleLine(true),
								s.Height(0),
								s.Opacity(0),
								s.Overflow(s.Clip),
							)
						})
					})
				})
			})
		})
}
