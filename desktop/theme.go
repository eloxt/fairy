package main

import (
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/glass"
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

const (
	SettingsTabGeneral = 0
	SettingsTabProfile = 1
	SettingsTabUsage   = 2
)

const (
	AdminTabModels = 0
	AdminTabUsers  = 1
	AdminTabSystem = 2
	AdminTabUsage  = 3
)

const (
	InspectorTabMemory = 0
	InspectorTabConfig = 1
)

// ShellUI holds desktop view-layer navigation and dialog signals (decoupled from model.AppState).
type ShellUI struct {
	App              *model.AppState
	ActiveRoute      *ui.Signal[string]
	SettingsTab      *ui.Signal[int]
	AdminTab         *ui.Signal[int]
	InspectorOpen    *ui.Signal[bool]
	InspectorTab     *ui.Signal[int]
	ChatSearchOpen   *ui.Signal[bool]
	SidebarWidth     *ui.Signal[float32]
	InspectorWidth   *ui.Signal[float32]
	PaletteState     *command.State
	GlobalSearchHits *ui.Signal[[]protocol.SearchMessageHitDTO]
	NewBotDialogOpen *ui.Signal[bool]

	// PlatformOS optionally overrides runtime.GOOS ("darwin" / "windows") in tests.
	PlatformOS string

	// Optional callbacks wired to OS shell (global shortcut & updater).
	OnShortcutChanged func(accelerator string) error
	OnCheckUpdates    func()
	OnAutoUpdateSet   func(on bool)
}

func NewShellUI(app *model.AppState) *ShellUI {
	pal := command.NewState()
	pal.Label = "快速切换与全局消息搜索"
	pal.Placeholder = "搜索助手、命令或历史消息…"
	pal.EmptyText = "未找到匹配的助手或消息"
	pal.Width = 560
	pal.Height = 340

	return &ShellUI{
		App:              app,
		ActiveRoute:      ui.NewSignal(RouteChat),
		SettingsTab:      ui.NewSignal(SettingsTabGeneral),
		AdminTab:         ui.NewSignal(AdminTabModels),
		InspectorOpen:    ui.NewSignal(true),
		InspectorTab:     ui.NewSignal(InspectorTabMemory),
		ChatSearchOpen:   ui.NewSignal(false),
		SidebarWidth:     ui.NewSignal[float32](232),
		InspectorWidth:   ui.NewSignal[float32](282),
		PaletteState:     pal,
		GlobalSearchHits: ui.NewSignalFunc([]protocol.SearchMessageHitDTO(nil), nil),
		NewBotDialogOpen: ui.NewSignal(false),
	}
}

func (sh *ShellUI) IsMacOS() bool {
	if sh != nil && sh.PlatformOS != "" {
		return sh.PlatformOS == "darwin"
	}
	return runtime.GOOS == "darwin"
}

func (sh *ShellUI) ShortcutLabel(mac, win string) string {
	if sh != nil && sh.IsMacOS() {
		return mac
	}
	return win
}

func (sh *ShellUI) ControlRadius() float32 {
	if sh != nil && sh.IsMacOS() {
		return 8
	}
	return 5
}

func (sh *ShellUI) PillRadius() float32 {
	if sh != nil && sh.IsMacOS() {
		return 999
	}
	return 5
}

// --- Dual-Platform Native Themes (macOS Liquid Glass / Windows 11 Fluent 2) ---

func buildMacLightTheme(prefs ui.Preferences) *ui.Theme {
	t := *ui.LightTheme()
	t.Dark = false
	// Subtle cool-neutral paper canvas (#F2F4F8) instead of blinding #FFFFFF so Liquid Glass
	// floating capsules, specular rims, and shadows clearly separate from the canvas.
	t.Background = s.Hex("#F2F4F8")
	t.Surface = s.Hex("#E8ECF3")
	t.SurfaceHover = s.RGBA(15, 23, 42, 0.045)
	t.SurfacePressed = s.RGBA(15, 23, 42, 0.08)
	t.Border = s.RGBA(15, 23, 42, 0.085)
	t.BorderStrong = s.RGBA(15, 23, 42, 0.145)
	t.Text = s.Hex("#1D1D1F")
	t.TextMuted = s.Hex("#5C5C63")
	t.Accent = s.Hex("#007AFF")
	t.AccentHover = s.Hex("#0066D6")
	t.AccentPressed = s.Hex("#0055B3")
	t.AccentText = s.Hex("#FFFFFF")
	t.InactiveAccent = s.Hex("#98989D")
	t.Warning = s.Hex("#C77700")
	t.Danger = s.Hex("#D92D20")
	t.Success = s.Hex("#16A34A")
	t.Selection = s.RGBA(0, 122, 255, 0.10)
	t.Focus = s.RGBA(0, 122, 255, 0.45)
	t.Radius = 8
	t.FontSize = 13
	return t.WithPreferences(prefs)
}

func buildMacDarkTheme(prefs ui.Preferences) *ui.Theme {
	t := *ui.DarkTheme()
	t.Dark = true
	t.Background = s.Hex("#181A1F")
	t.Surface = s.Hex("#22242B")
	t.SurfaceHover = s.RGBA(255, 255, 255, 0.06)
	t.SurfacePressed = s.RGBA(255, 255, 255, 0.10)
	t.Border = s.RGBA(255, 255, 255, 0.09)
	t.BorderStrong = s.RGBA(255, 255, 255, 0.16)
	t.Text = s.Hex("#F5F5F7")
	t.TextMuted = s.Hex("#AEAEB2")
	t.Accent = s.Hex("#0A84FF")
	t.AccentHover = s.Hex("#3B9EFF")
	t.AccentPressed = s.Hex("#006CE0")
	t.AccentText = s.Hex("#FFFFFF")
	t.InactiveAccent = s.Hex("#636366")
	t.Warning = s.Hex("#FBBF24")
	t.Danger = s.Hex("#FF6961")
	t.Success = s.Hex("#34D399")
	t.Selection = s.RGBA(10, 132, 255, 0.19)
	t.Focus = s.RGBA(10, 132, 255, 0.55)
	t.Radius = 8
	t.FontSize = 13
	return t.WithPreferences(prefs)
}

func buildWinLightTheme(prefs ui.Preferences) *ui.Theme {
	t := *ui.LightTheme()
	t.Dark = false
	t.Background = s.Hex("#FFFFFF")
	t.Surface = s.Hex("#F3F6FB")
	t.SurfaceHover = s.RGBA(0, 0, 0, 0.036)
	t.SurfacePressed = s.RGBA(0, 0, 0, 0.065)
	t.Border = s.RGBA(0, 0, 0, 0.072)
	t.BorderStrong = s.RGBA(0, 0, 0, 0.12)
	t.Text = s.Hex("#1B1B1B")
	t.TextMuted = s.Hex("#5D5D5D")
	t.Accent = s.Hex("#0067C0")
	t.AccentHover = s.Hex("#005A9E")
	t.AccentPressed = s.Hex("#004C87")
	t.AccentText = s.Hex("#FFFFFF")
	t.InactiveAccent = s.Hex("#8A8A8A")
	t.Warning = s.Hex("#C77700")
	t.Danger = s.Hex("#D92D20")
	t.Success = s.Hex("#0F7B0F")
	t.Selection = s.RGBA(0, 103, 192, 0.09)
	t.Focus = s.RGBA(0, 103, 192, 0.45)
	t.Radius = 5
	t.FontSize = 14
	return t.WithPreferences(prefs)
}

func buildWinDarkTheme(prefs ui.Preferences) *ui.Theme {
	t := *ui.DarkTheme()
	t.Dark = true
	t.Background = s.Hex("#27282B")
	t.Surface = s.Hex("#202227")
	t.SurfaceHover = s.RGBA(255, 255, 255, 0.055)
	t.SurfacePressed = s.RGBA(255, 255, 255, 0.085)
	t.Border = s.RGBA(255, 255, 255, 0.078)
	t.BorderStrong = s.RGBA(255, 255, 255, 0.14)
	t.Text = s.Hex("#FFFFFF")
	t.TextMuted = s.Hex("#C5C5C5")
	t.Accent = s.Hex("#60CDFF")
	t.AccentHover = s.Hex("#7AD5FF")
	t.AccentPressed = s.Hex("#47B8F0")
	t.AccentText = s.Hex("#0B1622")
	t.InactiveAccent = s.Hex("#767676")
	t.Warning = s.Hex("#FBBF24")
	t.Danger = s.Hex("#FF6961")
	t.Success = s.Hex("#6CCB5F")
	t.Selection = s.RGBA(96, 205, 255, 0.14)
	t.Focus = s.RGBA(96, 205, 255, 0.55)
	t.Radius = 5
	t.FontSize = 14
	return t.WithPreferences(prefs)
}

func applyAppearanceTheme(c *ui.Context, sh *ShellUI) {
	if c == nil || sh == nil {
		return
	}
	prefs := c.Preferences()
	var light, dark *ui.Theme
	if sh.IsMacOS() {
		light = buildMacLightTheme(prefs)
		dark = buildMacDarkTheme(prefs)
	} else {
		light = buildWinLightTheme(prefs)
		dark = buildWinDarkTheme(prefs)
	}
	mode := "auto"
	if sh.App != nil && sh.App.Appearance != nil {
		mode = sh.App.Appearance.Get()
	}
	switch mode {
	case "light":
		c.SetTheme(light)
	case "dark":
		c.SetTheme(dark)
	default:
		c.SetTheme(nil)
		c.SetThemes(light, dark)
	}
}

// --- Semantic Colors & Fallback Surfaces ---

// sidebarSurfaceColor returns transparent when OS vibrancy (macOS VibrancySidebar / Win11 Mica)
// is active, and gracefully falls back to opaque native palette colors (e.g. Windows 10) otherwise.
func sidebarSurfaceColor(vibrant, isMac bool) s.Color {
	if vibrant {
		return s.Transparent
	}
	if isMac {
		return s.LightDark(s.Hex("#F4F6FA"), s.Hex("#1E2028"))
	}
	return s.LightDark(s.Hex("#F3F6FB"), s.Hex("#202227"))
}

func inspectorSurfaceColor(isMac bool) s.Color {
	if isMac {
		return s.LightDark(s.Hex("#ECEFF5"), s.Hex("#1D1F25"))
	}
	return s.LightDark(s.Hex("#FAFBFD"), s.Hex("#232428"))
}

func userBubbleColor(isMac bool) s.Color {
	if isMac {
		return s.LightDark(s.RGBA(0, 122, 255, 0.115), s.RGBA(10, 132, 255, 0.22))
	}
	return s.LightDark(s.Hex("#EFF6FC"), s.RGBA(96, 205, 255, 0.13))
}

// --- macOS Liquid Glass Capsule Styling ---

func liquidGlassTint() s.Color {
	return s.LightDark(s.RGBA(255, 255, 255, 0.44), s.RGBA(44, 48, 58, 0.36))
}

func liquidGlassBorderColor() s.Color {
	return s.LightDark(s.RGBA(15, 23, 42, 0.105), s.RGBA(255, 255, 255, 0.16))
}

// liquidGlassCapsuleStyle adds a 360-degree crisp hairline border, soft ambient floating shadow,
// and subtle top inner specular highlight so glass capsules remain cleanly defined on both Light
// and Dark canvases (glass.metal's own rim has l=abs(n.y)=1.0 on horizontal edges and casts no shadow).
func liquidGlassCapsuleStyle() s.Attr {
	return s.Of(
		s.BorderWidth(1),
		s.BorderColor(liquidGlassBorderColor()),
		s.Shadow(
			s.BoxShadow{Y: 4, Blur: 16, Color: s.LightDark(s.RGBA(15, 23, 42, 0.085), s.RGBA(0, 0, 0, 0.38))},
			s.BoxShadow{Y: 1, Blur: 3, Color: s.LightDark(s.RGBA(15, 23, 42, 0.05), s.RGBA(0, 0, 0, 0.24))},
			s.BoxShadow{Y: 1, Blur: 0, Color: s.LightDark(s.RGBA(255, 255, 255, 0.88), s.RGBA(255, 255, 255, 0.15)), Inset: true},
		),
	)
}

// frostedLiquidGlass composes a soft backdrop Gaussian blur beneath Liquid Glass refraction
// (following egoist/lorca's frostedGlass material pattern) so content scrolling behind floating
// header capsules and the composer frosts softly while preserving edge glass refraction.
type frostedLiquidGlass struct {
	tint        s.Color
	interactive bool
	blurRadius  float32
}

func (g frostedLiquidGlass) PaintMaterial(p *ui.Painter, box ui.Rect, radii [4]float32) {
	if g.blurRadius > 0 {
		glass.Blur{Radius: g.blurRadius}.PaintMaterial(p, box, radii)
	}
	glass.Glass{
		Tint:        g.tint,
		Interactive: g.interactive,
	}.PaintMaterial(p, box, radii)
}

func applyLiquidGlass(el ui.Element, interactive bool) ui.Element {
	return el.Style(liquidGlassCapsuleStyle()).Material(frostedLiquidGlass{
		tint:        liquidGlassTint(),
		interactive: interactive,
		blurRadius:  5,
	})
}

func activeNavBg() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.065), s.RGBA(255, 255, 255, 0.105))
}

func subtleFillColor() s.Color {
	return s.LightDark(s.RGBA(120, 125, 138, 0.085), s.RGBA(255, 255, 255, 0.07))
}

func textTertiaryColor() s.Color {
	return s.LightDark(s.Hex("#8E8E93"), s.Hex("#76767D"))
}

func dangerSoftColor() s.Color {
	return s.LightDark(s.RGBA(217, 45, 32, 0.09), s.RGBA(255, 105, 97, 0.15))
}

func warnSoftColor() s.Color {
	return s.LightDark(s.RGBA(199, 119, 0, 0.09), s.RGBA(251, 191, 36, 0.14))
}

func tnumAttr() s.Attr {
	return s.FontFeatures("tnum")
}

// --- Shared Native UI Primitives (Zero-Card Hairline Design) ---

func statusDot(col s.Color) ui.Element {
	return ui.Box().Style(
		s.Size(7),
		s.Radius(999),
		s.Background(col),
		s.NoShrink(true),
	)
}

func hairlineDivider() ui.Element {
	return ui.Box().Style(
		s.Width(s.Fill),
		s.Height(1),
		s.Background(s.Palette.Border),
		s.NoShrink(true),
	)
}

func flatSectionHead(title string, trailing func()) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.MarginBottom(10),
	).Children(func() {
		ui.Text(title).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted))
		if trailing != nil {
			trailing()
		}
	})
}

func kvRow(label string, control func()) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(16),
		s.Padding(12, 0),
		s.BorderWidth(0, 0, 1, 0),
		s.BorderColor(s.Palette.Border),
	).Children(func() {
		ui.Text(label).Style(s.FontSize(13), s.TextColor(s.Palette.Text), s.NoShrink(true))
		ui.Row().Style(s.Align(s.Center), s.Justify(s.End), s.Gap(8), s.MaxWidth(320), s.Grow(1)).Children(control)
	})
}

func flatInlineNotice(col, bg s.Color, text string) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Background(bg),
		s.Radius(6),
		s.Padding(8, 12),
	).Children(func() {
		ui.Text(text).Style(s.FontSize(12), s.TextColor(col), s.LineHeight(1.45))
	})
}

func flatInlineNoticeSig(col, bg s.Color, textSig *ui.Signal[string]) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Background(bg),
		s.Radius(6),
		s.Padding(8, 12),
	).Children(func() {
		ui.Text(textSig).Style(s.FontSize(12), s.TextColor(col), s.LineHeight(1.45))
	})
}

func textLinkBtn(label string, col s.Color, onClick func()) ui.Element {
	return ui.ButtonBase().
		Label(label).
		Style(
			s.Padding(2, 4),
			s.Radius(4),
			s.Hover(s.Background(s.Palette.SurfaceHover)),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(col))
		})
}

func ghostActionBtn(sh *ShellUI, label string, onClick func()) ui.Element {
	return ui.ButtonBase().
		Label(label).
		Style(
			s.Padding(5, 12),
			s.Radius(sh.PillRadius()),
			s.Background(subtleFillColor()),
			s.Hover(s.Background(s.Palette.SurfaceHover)),
			s.Pressed(s.Background(s.Palette.SurfacePressed)),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
		})
}

func primaryActionBtn(sh *ShellUI, label string, disabled any, onClick func()) ui.Element {
	btn := ui.ButtonBase().
		Label(label).
		Style(
			s.Padding(5, 13),
			s.Radius(sh.PillRadius()),
			s.Background(s.Palette.Accent),
			s.Hover(s.Background(s.Palette.AccentHover)),
			s.Pressed(s.Background(s.Palette.AccentPressed)),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.AccentText))
		})
	if sig, ok := disabled.(*ui.Signal[bool]); ok && sig != nil {
		btn.Disabled(sig)
	}
	return btn
}

func dangerSoftBtn(sh *ShellUI, label string, onClick func()) ui.Element {
	return ui.ButtonBase().
		Label(label).
		Style(
			s.Padding(5, 12),
			s.Radius(sh.PillRadius()),
			s.Background(dangerSoftColor()),
			s.TextColor(s.Palette.Danger),
			s.Hover(s.Background(s.Palette.Danger), s.TextColor(s.Palette.AccentText)),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(s.FontSize(12), s.FontWeight(s.Medium))
		})
}

// dialogFooter orders action buttons per platform convention:
// macOS: secondary (Cancel) left, primary right; Windows: primary left, secondary right.
func dialogFooter(sh *ShellUI, secondary func(), primary func()) {
	ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Align(s.Center), s.Gap(8), s.MarginTop(12)).Children(func() {
		if sh != nil && !sh.IsMacOS() {
			if primary != nil {
				primary()
			}
			if secondary != nil {
				secondary()
			}
			return
		}
		if secondary != nil {
			secondary()
		}
		if primary != nil {
			primary()
		}
	})
}

// platformAlertDialog opens a native AlertDialog with platform-ordered buttons.
func platformAlertDialog(sh *ShellUI, open *ui.Signal[bool], title, msg string, cancel, primary ui.AlertButton) {
	if sh != nil && !sh.IsMacOS() {
		ui.AlertDialog(open, title, msg, primary, cancel)
		return
	}
	ui.AlertDialog(open, title, msg, cancel, primary)
}

// renderMainSurface wraps the right primary workspace canvas.
// On Windows 11 it applies top-left 8px corner radius and 1px top/left hairline borders over Mica.
func renderMainSurface(sh *ShellUI, children func()) {
	if sh != nil && !sh.IsMacOS() {
		ui.Row().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Height(s.Fill),
			s.Background(s.Palette.Background),
			s.Radius(8, 0, 0, 0),
			s.BorderWidth(1, 0, 0, 1),
			s.BorderColor(s.Palette.Border),
			s.Overflow(s.Clip),
		).Children(children)
		return
	}
	ui.Row().Style(
		s.Grow(1),
		s.MinWidth(0),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
		s.BorderWidth(0, 0, 0, 1),
		s.BorderColor(s.Palette.Border),
		s.Overflow(s.Clip),
	).Children(children)
}

// renderNavSidebarItem renders a navigation item for Settings / Admin left rails.
// On Windows 11, active items display a 3px left accent indicator bar.
func renderNavSidebarItem(sh *ShellUI, label string, active bool, trailingCount int, onClick func()) {
	rad := sh.ControlRadius()
	bg := s.Transparent
	fg := s.Palette.TextMuted
	weight := s.Medium
	if active {
		bg = activeNavBg()
		fg = s.Palette.Text
		weight = s.Semibold
	}
	ui.ButtonBase().
		Label(label).
		Style(
			s.Width(s.Fill),
			s.Padding(7, 10),
			s.Radius(rad),
			s.Background(bg),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
			s.Hover(s.Background(s.Palette.SurfaceHover)),
		).
		OnClick(onClick).
		Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				if !sh.IsMacOS() {
					barCol := s.Transparent
					if active {
						barCol = s.Palette.Accent
					}
					ui.Box().Style(s.Width(3), s.Height(16), s.Radius(99), s.Background(barCol), s.NoShrink(true))
				}
				ui.Text(label).Style(s.FontSize(12.5), s.FontWeight(weight), s.TextColor(fg))
			})
			if trailingCount > 0 {
				ui.Textf("%d", trailingCount).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr())
			}
		})
}

// --- Bot Avatar Palette (clean colored rounded square / circle, no noisy emoji fallback) ---

var botAvatarColors = []s.Color{
	s.Hex("#2563EB"),
	s.Hex("#0D9488"),
	s.Hex("#4F46E5"),
	s.Hex("#D97706"),
	s.Hex("#7C3AED"),
	s.Hex("#DB2777"),
}

func botAvatarColor(botID string) s.Color {
	h := 0
	for _, r := range botID {
		h = h*31 + int(r)
	}
	if h < 0 {
		h = -h
	}
	return botAvatarColors[h%len(botAvatarColors)]
}

// botAvatarIcon maps preset icon / SF Symbol avatar identifiers (e.g. default bot's "sparkles")
// to their native SF Symbol name and embedded Lucide SVG fallback.
func botAvatarIcon(avatar string) (sfName string, fallback *ui.SVG, ok bool) {
	switch strings.ToLower(strings.TrimSpace(avatar)) {
	case "sparkles", "sparkle", "✨", "fairy", "star", "wand.and.stars":
		return "sparkles", svgSparkles, true
	case "shield", "shield.fill":
		return "shield", svgShield, true
	case "gearshape", "settings":
		return "gearshape", svgSettings, true
	case "magnifyingglass", "search":
		return "magnifyingglass", svgSearch, true
	case "pin", "pin.fill":
		return "pin", svgPin, true
	case "pencil", "edit":
		return "pencil", svgPencil, true
	default:
		return "", nil, false
	}
}

func isASCIIIdentifier(s string) bool {
	if len(s) == 0 {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func botAvatarGlyph(avatar, name string) string {
	av := strings.TrimSpace(avatar)
	if _, _, isIcon := botAvatarIcon(av); !isIcon && av != "" {
		r := []rune(av)
		// Short explicit avatar text / emoji (1-2 runes) is displayed directly;
		// longer ASCII icon identifiers (e.g. unrecognized SF symbol names) fall back to Bot name initial.
		if len(r) <= 2 {
			if len(r) == 1 && r[0] >= 'a' && r[0] <= 'z' {
				return strings.ToUpper(av)
			}
			return av
		}
		if !isASCIIIdentifier(av) {
			return string(r[:1])
		}
	}
	n := strings.TrimSpace(name)
	if n != "" {
		r := []rune(n)
		return strings.ToUpper(string(r[0]))
	}
	return "F"
}

func renderBotAvatar(sh *ShellUI, botID, avatar, name string, size float32, circular bool) {
	rad := float32(6)
	if sh != nil && sh.IsMacOS() {
		rad = 8
	}
	if circular {
		rad = 999
	}
	ui.Box().Style(
		s.Size(size),
		s.Radius(rad),
		s.Background(botAvatarColor(botID)),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	).Children(func() {
		if sfName, fallback, ok := botAvatarIcon(avatar); ok {
			iconSize := size * 0.54
			if iconSize < 12 {
				iconSize = 12
			}
			renderIcon(sh, sfName, fallback, iconSize, s.Hex("#FFFFFF"))
			return
		}
		glyph := botAvatarGlyph(avatar, name)
		fontSize := size * 0.44
		if fontSize < 10.5 {
			fontSize = 10.5
		}
		ui.Text(glyph).Style(s.FontSize(fontSize), s.FontWeight(s.Semibold), s.TextColor(s.Hex("#FFFFFF")))
	})
}

// --- Natural Chinese Formatters (No raw technical enum leakage) ---

func providerLabel(p protocol.ModelProvider) string {
	switch p {
	case protocol.ProviderAnthropic:
		return "Anthropic"
	case protocol.ProviderOpenAICompat:
		return "OpenAI 兼容"
	case protocol.ProviderGemini:
		return "Gemini"
	case protocol.ProviderEmbedding:
		return "向量检索"
	default:
		if strings.TrimSpace(string(p)) == "" {
			return "未配置"
		}
		return string(p)
	}
}

func roleLabel(r protocol.UserRole) string {
	switch r {
	case protocol.RoleOwner:
		return "所有者"
	case protocol.RoleAdmin:
		return "管理员"
	default:
		return "成员"
	}
}

func userStatusLabel(st protocol.UserStatus) string {
	switch st {
	case protocol.UserStatusPending:
		return "待审核"
	case protocol.UserStatusActive:
		return "已激活"
	case protocol.UserStatusDisabled:
		return "已停用"
	case protocol.UserStatusRejected:
		return "已拒绝"
	default:
		return string(st)
	}
}

func memoryActionLabel(a protocol.MemoryRevisionAction) string {
	switch a {
	case protocol.MemoryActionCreate:
		return "新增"
	case protocol.MemoryActionUpdate:
		return "更新"
	case protocol.MemoryActionDelete:
		return "删除"
	case protocol.MemoryActionForget:
		return "遗忘"
	case protocol.MemoryActionArchive:
		return "归档"
	case protocol.MemoryActionRevert:
		return "撤销"
	default:
		return string(a)
	}
}

func memoryActorLabel(a protocol.MemoryRevisionActor) string {
	switch a {
	case protocol.MemoryActorUser:
		return "手动"
	case protocol.MemoryActorAssistantTool:
		return "对话记录"
	case protocol.MemoryActorAsyncWorker:
		return "自动提炼"
	default:
		return string(a)
	}
}

func callGroupLabel(g protocol.UsageCallGroup) string {
	switch g {
	case protocol.CallGroupChat:
		return "对话"
	case protocol.CallGroupBackgroundMemory:
		return "后台记忆"
	case protocol.CallGroupEmbedding:
		return "向量检索"
	default:
		return string(g)
	}
}

func scopeLabel(sc protocol.MemoryScope) string {
	if sc == protocol.MemoryScopeGlobal {
		return "全局画像"
	}
	return "助手记忆"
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
	yesterday := now.AddDate(0, 0, -1)
	if local.Year() == yesterday.Year() && local.YearDay() == yesterday.YearDay() {
		return "昨天"
	}
	if local.Year() == now.Year() {
		return local.Format("01-02")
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
			return m.DisplayName
		}
	}
	return "系统默认"
}

func pendingUserCount(users []protocol.UserDTO) int {
	n := 0
	for _, u := range users {
		if u.Status == protocol.UserStatusPending {
			n++
		}
	}
	return n
}
