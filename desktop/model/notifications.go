package model

import (
	"strings"
)

// NotificationKind classifies stateless desktop notification targets.
type NotificationKind string

const (
	NotificationKindChat     NotificationKind = "chat"
	NotificationKindSchedule NotificationKind = "schedule"
	NotificationKindApproval NotificationKind = "approval"
)

// NotificationTarget is the decoded payload of a stateless Fairy notification ID.
type NotificationTarget struct {
	Kind       NotificationKind
	BotID      string
	RunID      string
	ApprovalID string
}

// FormatChatNotificationID builds the stateless notification ID for a finished chat reply:
// fairy:chat:<botID>
func FormatChatNotificationID(botID string) string {
	id := strings.TrimSpace(botID)
	if id == "" {
		return ""
	}
	return "fairy:chat:" + id
}

// FormatScheduleNotificationID builds the stateless notification ID for a scheduled reminder/routine delivery:
// fairy:schedule:<botID>:<runID>
func FormatScheduleNotificationID(botID, runID string) string {
	bid := strings.TrimSpace(botID)
	rid := strings.TrimSpace(runID)
	if bid == "" {
		return ""
	}
	if rid == "" {
		rid = "run"
	}
	return "fairy:schedule:" + bid + ":" + rid
}

// FormatApprovalNotificationID builds the stateless notification ID for an unattended/pending write confirmation card:
// fairy:approval:<botID>:<approvalID>
func FormatApprovalNotificationID(botID, approvalID string) string {
	bid := strings.TrimSpace(botID)
	aid := strings.TrimSpace(approvalID)
	if bid == "" || aid == "" {
		return ""
	}
	return "fairy:approval:" + bid + ":" + aid
}

const (
	maxNotificationIDLen    = 256
	maxNotificationTokenLen = 128
)

// isValidNotificationToken enforces a strict [A-Za-z0-9_-] whitelist (and bounded length)
// so malformed or hostile OS notification IDs (including '/', '\', '..', ':', whitespace, or control chars)
// never cause panics, path traversal, or injection into routing/state.
func isValidNotificationToken(s string) bool {
	if s == "" || len(s) > maxNotificationTokenLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		isAlphaNum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		if !isAlphaNum && b != '_' && b != '-' {
			return false
		}
	}
	return true
}

// ParseNotificationID parses stateless V2.3 notification IDs (as well as legacy V1.8 "fairy-bot-<botID>")
// without depending on any in-memory map, enabling click-to-focus even after hide-to-tray or macOS cold launch.
func ParseNotificationID(raw string) (NotificationTarget, bool) {
	if len(raw) > maxNotificationIDLen {
		return NotificationTarget{}, false
	}
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > maxNotificationIDLen {
		return NotificationTarget{}, false
	}

	// Legacy V1.8 fallback: "fairy-bot-<botID>"
	if strings.HasPrefix(id, "fairy-bot-") {
		botID := strings.TrimPrefix(id, "fairy-bot-")
		if !isValidNotificationToken(botID) {
			return NotificationTarget{}, false
		}
		return NotificationTarget{
			Kind:  NotificationKindChat,
			BotID: botID,
		}, true
	}

	if !strings.HasPrefix(id, "fairy:") {
		return NotificationTarget{}, false
	}
	parts := strings.Split(id, ":")
	if len(parts) < 3 || len(parts) > 4 {
		return NotificationTarget{}, false
	}

	kind := NotificationKind(parts[1])
	botID := parts[2]
	if !isValidNotificationToken(botID) {
		return NotificationTarget{}, false
	}

	switch kind {
	case NotificationKindChat:
		if len(parts) != 3 {
			return NotificationTarget{}, false
		}
		return NotificationTarget{
			Kind:  NotificationKindChat,
			BotID: botID,
		}, true

	case NotificationKindSchedule:
		if len(parts) != 4 {
			return NotificationTarget{}, false
		}
		runID := parts[3]
		if !isValidNotificationToken(runID) {
			return NotificationTarget{}, false
		}
		return NotificationTarget{
			Kind:  NotificationKindSchedule,
			BotID: botID,
			RunID: runID,
		}, true

	case NotificationKindApproval:
		if len(parts) != 4 {
			return NotificationTarget{}, false
		}
		approvalID := parts[3]
		if !isValidNotificationToken(approvalID) {
			return NotificationTarget{}, false
		}
		return NotificationTarget{
			Kind:       NotificationKindApproval,
			BotID:      botID,
			ApprovalID: approvalID,
		}, true

	default:
		return NotificationTarget{}, false
	}
}

// NotificationRouteActions abstracts desktop window navigation so notification click routing
// can be verified deterministically in headless tests.
type NotificationRouteActions struct {
	CanRouteBot           func(botID string) bool
	HasStandaloneWindow   func(botID string) bool
	FocusStandaloneWindow func(botID string)
	FocusMainWindow       func()
	NavigateChat          func()
	SelectBot             func(botID string)
	HighlightApproval     func(botID, approvalID string)
}

// RouteNotificationClick resolves a stateless notification ID and routes focus:
//   - If target is invalid or CanRouteBot denies it (e.g. logged out or cross-account/deleted bot),
//     only focuses the main window safely without selecting or highlighting across accounts.
//   - If target.ApprovalID is present, highlights/locates that approval card.
//   - If a standalone single-bot window is already open for target.BotID, focuses it directly.
//   - Otherwise shows & focuses the main window, switches to RouteChat, and selects target.BotID.
func RouteNotificationClick(id string, actions NotificationRouteActions) (NotificationTarget, bool) {
	target, ok := ParseNotificationID(id)
	if !ok || target.BotID == "" {
		if actions.FocusMainWindow != nil {
			actions.FocusMainWindow()
		}
		return NotificationTarget{}, false
	}

	if actions.CanRouteBot != nil && !actions.CanRouteBot(target.BotID) {
		if actions.FocusMainWindow != nil {
			actions.FocusMainWindow()
		}
		return NotificationTarget{}, false
	}

	if target.ApprovalID != "" && actions.HighlightApproval != nil {
		actions.HighlightApproval(target.BotID, target.ApprovalID)
	}

	if actions.HasStandaloneWindow != nil && actions.HasStandaloneWindow(target.BotID) {
		if actions.FocusStandaloneWindow != nil {
			actions.FocusStandaloneWindow(target.BotID)
		}
		return target, true
	}

	if actions.FocusMainWindow != nil {
		actions.FocusMainWindow()
	}
	if actions.NavigateChat != nil {
		actions.NavigateChat()
	}
	if actions.SelectBot != nil {
		actions.SelectBot(target.BotID)
	}
	return target, true
}

// DeliverDesktopNotification attempts native OS notification delivery when supported,
// and silently degrades to an in-app Toast callback when unsupported (e.g. macOS `go run`)
// or denied by OS permissions — never blocking or surfacing technical errors.
func DeliverDesktopNotification(supported bool, sendNative func() error, onFallbackToast func()) (usedNative bool) {
	if supported && sendNative != nil {
		if err := sendNative(); err == nil {
			return true
		}
	}
	if onFallbackToast != nil {
		onFallbackToast()
	}
	return false
}
