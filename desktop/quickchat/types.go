package quickchat

import "context"

// QuickChatTier represents the three explicit height tiers of the QuickChat panel.
type QuickChatTier int

const (
	// TierCompactInput is the initial input-only state (~116px) when no context chips are shown.
	TierCompactInput QuickChatTier = iota
	// TierContextChips is the input + context chips state (~146px).
	TierContextChips
	// TierReplyExpanded is the post-send reply state (min(540px, 68vh)), expanded once on send.
	TierReplyExpanded
)

// FrontContext describes the sanitized active window context probed right before
// summoning QuickChat. Local-only fields (BundleID, PID, WindowID, PrevHWND) are
// strictly excluded from cloud DTO serialization.
type FrontContext struct {
	AppName              string
	BundleID             string
	PID                  int32
	WindowID             uint64
	WindowTitle          string
	BrowserURL           string
	SelectedText         string
	SelectedTextRunes    int
	SelectedTruncated    bool
	PrevHWND             uintptr
	AccessibilityGranted bool
	Blocked              bool
}

// HasAppChip reports whether the app/window context chip should be displayed.
func (fc FrontContext) HasAppChip() bool {
	return !fc.Blocked && fc.AppName != ""
}

// HasSelectedTextChip reports whether the selected-text context chip should be displayed.
func (fc FrontContext) HasSelectedTextChip() bool {
	return !fc.Blocked && fc.SelectedText != ""
}

// AccessibilityStatus summarizes system accessibility permission for context probing.
type AccessibilityStatus struct {
	Supported bool
	Granted   bool
}

// DisplayWorkArea represents the usable screen bounds of the active display.
type DisplayWorkArea struct {
	X      int
	Y      int
	Width  int
	Height int
}

// WindowRect is an explicit top-left anchored window rectangle.
type WindowRect struct {
	X      int
	Y      int
	Width  int
	Height int
}

// LayoutInput captures the discrete panel states that govern explicit SetSize transitions.
// Streaming text content is intentionally absent so token deltas never trigger SetSize.
type LayoutInput struct {
	Tier             QuickChatTier
	HasChips         bool
	InputLines       int
	PermissionBanner bool
	HoverPreviewOpen bool
	BotMenuOpen      bool
	HasErrorBanner   bool
}

// Prober gathers active foreground window context without blocking the UI thread.
type Prober interface {
	ProbeFrontmost(ctx context.Context) FrontContext
	CheckAccessibility() AccessibilityStatus
	OpenAccessibilitySettings() error
	RestoreForegroundWindow(hwnd uintptr)
}
