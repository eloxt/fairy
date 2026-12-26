package quickchat

import (
	"runtime"
	"sort"
	"strings"
)

const (
	DefaultShortcutDarwin  = "Alt+Space"
	DefaultShortcutWindows = "Alt+Shift+Space"
	DefaultShortcutOther   = "Alt+Shift+Space"
	DefaultMainShortcut    = "CommandOrControl+Shift+F"
)

// DefaultShortcutForPlatform returns the locked-in V2.5-B default global shortcut
// for QuickChat: Option+Space (Alt+Space) on macOS and Alt+Shift+Space on Windows/other.
func DefaultShortcutForPlatform(goos string) string {
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "":
		return DefaultShortcutForPlatform(runtime.GOOS)
	case "darwin", "macos":
		return DefaultShortcutDarwin
	case "windows":
		return DefaultShortcutWindows
	default:
		return DefaultShortcutOther
	}
}

// CanonicalAccelerator normalizes modifier aliases and ordering so two shortcuts
// representing the same physical chord compare equal on the given platform.
func CanonicalAccelerator(acc, goos string) string {
	raw := strings.TrimSpace(acc)
	if raw == "" {
		return ""
	}
	plat := strings.ToLower(strings.TrimSpace(goos))
	if plat == "" {
		plat = runtime.GOOS
	}
	isMac := plat == "darwin" || plat == "macos"

	parts := strings.Split(raw, "+")
	mods := make([]string, 0, len(parts))
	modSeen := make(map[string]struct{}, len(parts))
	var key string

	for i, p := range parts {
		tok := strings.ToLower(strings.TrimSpace(p))
		if tok == "" {
			continue
		}
		isLast := i == len(parts)-1
		var normMod string
		switch tok {
		case "cmdorctrl", "commandorcontrol":
			if isMac {
				normMod = "meta"
			} else {
				normMod = "ctrl"
			}
		case "cmd", "command", "meta", "super", "win", "⌘":
			normMod = "meta"
		case "ctrl", "control", "⌃":
			normMod = "ctrl"
		case "alt", "option", "opt", "⌥":
			normMod = "alt"
		case "shift", "⇧":
			normMod = "shift"
		}
		if normMod != "" && !isLast {
			if _, ok := modSeen[normMod]; !ok {
				modSeen[normMod] = struct{}{}
				mods = append(mods, normMod)
			}
			continue
		}
		if normMod != "" && isLast && key == "" {
			// Pure modifier without key; keep as-is so it won't falsely collide with full chords.
			key = normMod
			continue
		}
		key = normalizeKeyToken(tok)
	}

	sort.Strings(mods)
	if key == "" {
		return strings.Join(mods, "+")
	}
	if len(mods) == 0 {
		return key
	}
	return strings.Join(mods, "+") + "+" + key
}

// ShortcutsConflict reports whether two accelerator strings resolve to the same chord
// on the given platform. Empty shortcuts never conflict.
func ShortcutsConflict(a, b, goos string) bool {
	ca := CanonicalAccelerator(a, goos)
	cb := CanonicalAccelerator(b, goos)
	return ca != "" && cb != "" && ca == cb
}

func normalizeKeyToken(tok string) string {
	switch tok {
	case " ", "spacebar", "space":
		return "space"
	case "esc", "escape":
		return "escape"
	case "return", "enter":
		return "return"
	default:
		return tok
	}
}
