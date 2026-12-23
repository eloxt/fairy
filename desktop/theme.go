package main

import (
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/command"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	RouteChat     = "chat"
	RouteSettings = "settings"
	RouteAdmin    = "admin"
)

// ShellUI holds desktop view-layer navigation and dialog signals (decoupled from model.AppState).
type ShellUI struct {
	App              *model.AppState
	ActiveRoute      *ui.Signal[string]
	SettingsTab      *ui.Signal[int]
	AdminTab         *ui.Signal[int]
	InspectorOpen    *ui.Signal[bool]
	SidebarWidth     *ui.Signal[float32]
	InspectorWidth   *ui.Signal[float32]
	PaletteState     *command.State
	GlobalSearchHits *ui.Signal[[]protocol.SearchMessageHitDTO]
	NewBotDialogOpen *ui.Signal[bool]

	// Optional callbacks wired to OS shell (global shortcut & updater).
	OnShortcutChanged func(accelerator string) error
	OnCheckUpdates    func()
	OnAutoUpdateSet   func(on bool)
}

func NewShellUI(app *model.AppState) *ShellUI {
	pal := command.NewState()
	pal.Label = "快速切换与全局消息搜索"
	pal.Placeholder = "搜索 Bot、命令或全局历史消息…"
	pal.EmptyText = "未找到匹配的 Bot 或消息"
	pal.Width = 580
	pal.Height = 340

	return &ShellUI{
		App:              app,
		ActiveRoute:      ui.NewSignal(RouteChat),
		SettingsTab:      ui.NewSignal(0),
		AdminTab:         ui.NewSignal(0),
		InspectorOpen:    ui.NewSignal(true),
		SidebarWidth:     ui.NewSignal[float32](264),
		InspectorWidth:   ui.NewSignal[float32](336),
		PaletteState:     pal,
		GlobalSearchHits: ui.NewSignalFunc([]protocol.SearchMessageHitDTO(nil), nil),
		NewBotDialogOpen: ui.NewSignal(false),
	}
}

func formatUSDMicros(micros int64) string {
	dollars := float64(micros) / 1_000_000.0
	if dollars == 0 {
		return "$0.00"
	}
	if dollars < 0.01 {
		return fmt.Sprintf("$%.4f", dollars)
	}
	return fmt.Sprintf("$%.2f", dollars)
}

func formatCNYMicros(micros int64) string {
	yuan := float64(micros) / 1_000_000.0
	if yuan == 0 {
		return "¥0.00"
	}
	if yuan < 0.01 {
		return fmt.Sprintf("¥%.4f", yuan)
	}
	return fmt.Sprintf("¥%.2f", yuan)
}

func formatTokenCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000.0)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000.0)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func formatPercent(ratio float64) string {
	return fmt.Sprintf("%.1f%%", ratio*100)
}

func formatShortTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	local := t.Local()
	now := time.Now()
	if local.Year() == now.Year() && local.YearDay() == now.YearDay() {
		return local.Format("15:04")
	}
	if local.Year() == now.Year() {
		return local.Format("01-02 15:04")
	}
	return local.Format("2006-01-02")
}

func formatDateSeparator(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	local := t.Local()
	now := time.Now()
	if local.Year() == now.Year() && local.YearDay() == now.YearDay() {
		return "今天"
	}
	yesterday := now.AddDate(0, 0, -1)
	if local.Year() == yesterday.Year() && local.YearDay() == yesterday.YearDay() {
		return "昨天"
	}
	if local.Year() == now.Year() {
		return local.Format("01月02日")
	}
	return local.Format("2006年01月02日")
}

func sameLocalDate(a, b time.Time) bool {
	la, lb := a.Local(), b.Local()
	return la.Year() == lb.Year() && la.YearDay() == lb.YearDay()
}

func truncateText(text string, maxRunes int) string {
	clean := strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
	r := []rune(clean)
	if len(r) <= maxRunes {
		return clean
	}
	return string(r[:maxRunes]) + "…"
}

func botDisplayModelName(bot protocol.BotDTO, models []protocol.ModelDTO) string {
	if bot.ModelID != nil && *bot.ModelID != "" {
		for _, m := range models {
			if m.ID == *bot.ModelID {
				return m.DisplayName
			}
		}
	}
	for _, m := range models {
		if m.IsDefault {
			return m.DisplayName + " (默认)"
		}
	}
	return "系统默认模型"
}

func cardStyle() s.Attr {
	return s.Of(
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.Radius(10),
		s.Padding(14),
	)
}

func subtleBannerStyle(accent s.Color) s.Attr {
	return s.Of(
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(accent),
		s.Radius(8),
		s.Padding(8, 12),
	)
}

func sectionTitle(text string) ui.Element {
	return ui.Text(text).Style(
		s.FontSize(13),
		s.FontWeight(s.Bold),
		s.TextColor(s.Palette.TextMuted),
	)
}
