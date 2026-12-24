package main

import (
	"fmt"
	"math"
	"runtime"
	"strconv"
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

// --- V4.1 Motion Curves & Restrained Durations (120ms - 240ms) ---

var (
	easeGlide = ui.CubicBezier(0.22, 1, 0.36, 1)
	easePop   = ui.CubicBezier(0.34, 1.35, 0.64, 1)

	animSidebar240   = ui.Animation{Duration: 240 * time.Millisecond, Ease: easeGlide}
	animInspector240 = ui.Animation{Duration: 240 * time.Millisecond, Ease: easeGlide}
	animBotSwitch180 = ui.Animation{Duration: 180 * time.Millisecond, Ease: easeGlide}
	animSearch200    = ui.Animation{Duration: 200 * time.Millisecond, Ease: easeGlide}
	animTabPill220   = ui.Animation{Duration: 220 * time.Millisecond, Ease: easeGlide}
	animTabPanel190  = ui.Animation{Duration: 190 * time.Millisecond, Ease: easeGlide}
	animMessageIn200 = ui.Animation{Duration: 200 * time.Millisecond, Ease: easeGlide}
	animScrollBtn180 = ui.Animation{Duration: 180 * time.Millisecond, Ease: easePop}
	animPop200       = ui.Animation{Duration: 200 * time.Millisecond, Ease: easePop}
	animPop220       = ui.Animation{Duration: 220 * time.Millisecond, Ease: easePop}
	animHover150     = ui.Animation{Duration: 150 * time.Millisecond, Ease: easeGlide}
	animQuote180     = ui.Animation{Duration: 180 * time.Millisecond, Ease: easeGlide}
	animPress120     = ui.Animation{Duration: 120 * time.Millisecond, Ease: easeGlide}
	animModal200     = ui.Animation{Duration: 200 * time.Millisecond, Ease: easePop}
	animCapBar240    = ui.Animation{Duration: 240 * time.Millisecond, Ease: easeGlide}
)

// ShellUI holds desktop view-layer navigation and dialog signals (decoupled from model.AppState).
type ShellUI struct {
	App               *model.AppState
	ActiveRoute       *ui.Signal[string]
	SettingsTab       *ui.Signal[int]
	AdminTab          *ui.Signal[int]
	InspectorOpen     *ui.Signal[bool]
	InspectorTab      *ui.Signal[int]
	ChatSearchOpen    *ui.Signal[bool]
	SidebarSearchOpen *ui.Signal[bool]
	SidebarDragging   *ui.Signal[bool]
	PaletteState      *command.State
	GlobalSearchHits  *ui.Signal[[]protocol.SearchMessageHitDTO]
	NewBotDialogOpen  *ui.Signal[bool]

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
		App:               app,
		ActiveRoute:       ui.NewSignal(RouteChat),
		SettingsTab:       ui.NewSignal(SettingsTabGeneral),
		AdminTab:          ui.NewSignal(AdminTabModels),
		InspectorOpen:     ui.NewSignal(true),
		InspectorTab:      ui.NewSignal(InspectorTabMemory),
		ChatSearchOpen:    ui.NewSignal(false),
		SidebarSearchOpen: ui.NewSignal(false),
		SidebarDragging:   ui.NewSignal(false),
		PaletteState:      pal,
		GlobalSearchHits:  ui.NewSignalFunc([]protocol.SearchMessageHitDTO(nil), nil),
		NewBotDialogOpen:  ui.NewSignal(false),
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
		return 10
	}
	return 8
}

func (sh *ShellUI) PillRadius() float32 {
	return 999
}

func (sh *ShellUI) ToggleSidebar() {
	if sh == nil || sh.App == nil {
		return
	}
	nextCompact := !sh.App.SidebarCompact.Peek()
	if nextCompact {
		sh.SidebarSearchOpen.Set(false)
		sh.App.BotSearchQuery.Set("")
	}
	if sh.SidebarDragging.Peek() {
		sh.SidebarDragging.Set(false)
		_ = sh.App.SetSidebarState(sh.App.SidebarWidth.Peek(), nextCompact)
		return
	}
	_ = sh.App.SetSidebarCompact(nextCompact)
}

func (sh *ShellUI) ResetSidebarWidth() {
	if sh == nil || sh.App == nil {
		return
	}
	_ = sh.App.SetSidebarState(model.DefaultSidebarWidth, false)
}

// --- V4.1 Pure Flat Themes (Unified macOS & Windows Light / Dark Surfaces, Zero Glass) ---

func buildV4LightTheme(prefs ui.Preferences, isMac bool) *ui.Theme {
	t := *ui.LightTheme()
	t.Dark = false
	t.Background = s.Hex("#FFFFFF")
	t.Surface = s.Hex("#F3F4F6")
	t.SurfaceHover = s.Hex("#F2F3F6")
	t.SurfacePressed = s.Hex("#E7E9EE")
	t.Border = s.Hex("#E5E7EB")
	t.BorderStrong = s.Hex("#DFE1E6")
	t.Text = s.Hex("#171717")
	t.TextMuted = s.Hex("#686B73")
	t.Accent = s.Hex("#169A56")
	t.AccentHover = s.Hex("#13874B")
	t.AccentPressed = s.Hex("#0F7440")
	t.AccentText = s.Hex("#FFFFFF")
	t.InactiveAccent = s.Hex("#969AA3")
	t.Warning = s.Hex("#D97706")
	t.Danger = s.Hex("#DC2626")
	t.Success = s.Hex("#169A56")
	t.Selection = s.RGBA(22, 154, 86, 0.12)
	t.Focus = s.RGBA(22, 154, 86, 0.35)
	if isMac {
		t.Radius = 9
		t.FontSize = 13
	} else {
		t.Radius = 8
		t.FontSize = 13.5
	}
	return t.WithPreferences(prefs)
}

func buildV4DarkTheme(prefs ui.Preferences, isMac bool) *ui.Theme {
	t := *ui.DarkTheme()
	t.Dark = true
	t.Background = s.Hex("#131316")
	t.Surface = s.Hex("#1D1D21")
	t.SurfaceHover = s.Hex("#222228")
	t.SurfacePressed = s.Hex("#2C2C34")
	t.Border = s.Hex("#2B2B31")
	t.BorderStrong = s.Hex("#34343D")
	t.Text = s.Hex("#F2F2F5")
	t.TextMuted = s.Hex("#9B9CA6")
	t.Accent = s.Hex("#169A56")
	t.AccentHover = s.Hex("#1CB265")
	t.AccentPressed = s.Hex("#128449")
	t.AccentText = s.Hex("#FFFFFF")
	t.InactiveAccent = s.Hex("#6C6E78")
	t.Warning = s.Hex("#FBBF24")
	t.Danger = s.Hex("#FF6961")
	t.Success = s.Hex("#34D399")
	t.Selection = s.RGBA(22, 154, 86, 0.22)
	t.Focus = s.RGBA(22, 154, 86, 0.45)
	if isMac {
		t.Radius = 9
		t.FontSize = 13
	} else {
		t.Radius = 8
		t.FontSize = 13.5
	}
	return t.WithPreferences(prefs)
}

func buildMacLightTheme(prefs ui.Preferences) *ui.Theme { return buildV4LightTheme(prefs, true) }
func buildMacDarkTheme(prefs ui.Preferences) *ui.Theme  { return buildV4DarkTheme(prefs, true) }
func buildWinLightTheme(prefs ui.Preferences) *ui.Theme { return buildV4LightTheme(prefs, false) }
func buildWinDarkTheme(prefs ui.Preferences) *ui.Theme  { return buildV4DarkTheme(prefs, false) }

func applyAppearanceTheme(c *ui.Context, sh *ShellUI) {
	if c == nil || sh == nil {
		return
	}
	prefs := c.Preferences()
	light := buildV4LightTheme(prefs, sh.IsMacOS())
	dark := buildV4DarkTheme(prefs, sh.IsMacOS())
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

// --- V4.1 Three-Column Solid Surface Tokens ---

// sidebarSurfaceColor returns the distinct neutral gray Left Sidebar & Sub-Nav surface.
func sidebarSurfaceColor() s.Color {
	return s.LightDark(s.Hex("#F3F4F6"), s.Hex("#1D1D21"))
}

// inspectorSurfaceColor returns the soft tinted gray Right Inspector surface.
func inspectorSurfaceColor() s.Color {
	return s.LightDark(s.Hex("#F7F7F9"), s.Hex("#1A1A1E"))
}

// canvasSurfaceColor returns the pure focus Center Canvas surface.
func canvasSurfaceColor() s.Color {
	return s.LightDark(s.Hex("#FFFFFF"), s.Hex("#131316"))
}

// elevatedSurfaceColor returns the floating capsule / button / modal surface.
func elevatedSurfaceColor() s.Color {
	return s.LightDark(s.Hex("#FFFFFF"), s.Hex("#1E1E23"))
}

func elevatedBorderColor() s.Color {
	return s.LightDark(s.Hex("#E6E7EB"), s.Hex("#303038"))
}

func btnBorderColor() s.Color {
	return s.LightDark(s.Hex("#DFE1E6"), s.Hex("#34343D"))
}

func hoverSurfaceColor() s.Color {
	return s.LightDark(s.Hex("#F2F3F6"), s.Hex("#25252C"))
}

func sidebarHoverColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.045), s.RGBA(255, 255, 255, 0.055))
}

func sidebarSelectedBg() s.Color {
	return s.LightDark(s.Hex("#FFFFFF"), s.Hex("#2B2B32"))
}

func sidebarSelectedStyle() s.Attr {
	return s.Of(
		s.Background(sidebarSelectedBg()),
		s.BorderWidth(1),
		s.BorderColor(s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(255, 255, 255, 0.07))),
		s.Shadow(s.BoxShadow{
			Y:     1,
			Blur:  3,
			Color: s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(0, 0, 0, 0.30)),
		}),
	)
}

func floatingPillShadow() s.Attr {
	return s.Shadow(s.BoxShadow{
		Y:     2,
		Blur:  10,
		Color: s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(0, 0, 0, 0.36)),
	})
}

func composerPillShadow() s.Attr {
	return s.Shadow(s.BoxShadow{
		Y:     2,
		Blur:  14,
		Color: s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(0, 0, 0, 0.36)),
	})
}

func assistantBubbleColor() s.Color {
	return s.LightDark(s.Hex("#F3F4F6"), s.Hex("#212126"))
}

func memoryWarnColor() s.Color {
	return s.LightDark(s.Hex("#D97706"), s.Hex("#F59E0B"))
}

func memoryDangerColor() s.Color {
	return s.LightDark(s.Hex("#DC2626"), s.Hex("#F87171"))
}

func inlineCodeBgColor() s.Color {
	return s.LightDark(s.Hex("#E5E7EB"), s.Hex("#2E2E35"))
}

func idleSendBgColor() s.Color {
	return s.LightDark(s.Hex("#E7E9EE"), s.Hex("#2C2C34"))
}

func subtleFillColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.055), s.RGBA(255, 255, 255, 0.07))
}

func textTertiaryColor() s.Color {
	return s.LightDark(s.Hex("#969AA3"), s.Hex("#6C6E78"))
}

func dangerSoftColor() s.Color {
	return s.LightDark(s.RGBA(220, 38, 38, 0.09), s.RGBA(255, 105, 97, 0.15))
}

func warnSoftColor() s.Color {
	return s.LightDark(s.RGBA(217, 119, 6, 0.09), s.RGBA(251, 191, 36, 0.14))
}

func tnumAttr() s.Attr {
	return s.FontFeatures("tnum")
}

// modalPanelStyle gives every Dialog V4.1 elevated surface styling and smooth fade+scale Enter/Exit (#9).
func modalPanelStyle(width, maxHeight float32) s.Attr {
	return s.Of(
		s.Width(width),
		s.MaxHeight(maxHeight),
		s.Padding(20),
		s.Gap(12),
		s.Radius(18),
		s.Background(elevatedSurfaceColor()),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.Shadow(s.BoxShadow{
			Y:     20,
			Blur:  48,
			Color: s.LightDark(s.RGBA(0, 0, 0, 0.16), s.RGBA(0, 0, 0, 0.52)),
		}),
		ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animModal200}),
		s.Enter(s.Opacity(0), s.Scale(0.95), s.Y(6)),
		s.Exit(s.Opacity(0), s.Scale(0.96), s.Y(4)),
	)
}

// --- V4.1 6-Color High-Contrast Bot Theme Swatches & Geometric Shapes ---

type botAccentSwatch struct {
	Hex  string
	Name string
}

var botAccentSwatches = []botAccentSwatch{
	{Hex: "#169A56", Name: "翠绿"},
	{Hex: "#966748", Name: "暖棕"},
	{Hex: "#DF7216", Name: "暖橙"},
	{Hex: "#7356E8", Name: "柔紫"},
	{Hex: "#12A164", Name: "薄荷"},
	{Hex: "#DC3B4B", Name: "珊瑚"},
}

var botGeometricShapes = []string{"tile", "clover", "hex", "blob", "star", "heart"}

func botHashIndex(botID string) int {
	h := 0
	for _, r := range botID {
		h = h*31 + int(r)
	}
	if h < 0 {
		h = -h
	}
	return h
}

func botGeometricShape(botID string, isDefault bool) string {
	if isDefault {
		return "tile"
	}
	return botGeometricShapes[botHashIndex(botID)%len(botGeometricShapes)]
}

func defaultBotAccentHex(botID string, isDefault bool) string {
	if isDefault {
		return botAccentSwatches[0].Hex
	}
	return botAccentSwatches[botHashIndex(botID)%len(botAccentSwatches)].Hex
}

// botAccentHex returns the reactive accent color hex for a bot (subscribes to App.BotAccentColors).
func botAccentHex(sh *ShellUI, botID string, isDefault bool) string {
	if sh != nil && sh.App != nil && sh.App.BotAccentColors != nil {
		if m := sh.App.BotAccentColors.Get(); m != nil {
			if c, ok := m[botID]; ok && strings.HasPrefix(c, "#") && len(c) == 7 {
				return strings.ToUpper(c)
			}
		}
	}
	return defaultBotAccentHex(botID, isDefault)
}

func botAccentColor(sh *ShellUI, botID string, isDefault bool) s.Color {
	return s.Hex(botAccentHex(sh, botID, isDefault))
}

func botAccentSoftColor(hex string) s.Color {
	c := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(c) != 6 {
		return s.RGBA(22, 154, 86, 0.13)
	}
	r, err1 := strconv.ParseUint(c[0:2], 16, 8)
	g, err2 := strconv.ParseUint(c[2:4], 16, 8)
	b, err3 := strconv.ParseUint(c[4:6], 16, 8)
	if err1 != nil || err2 != nil || err3 != nil {
		return s.RGBA(22, 154, 86, 0.13)
	}
	return s.RGBA(uint8(r), uint8(g), uint8(b), 0.14)
}

// botAvatarColor returns a deterministic swatch color for callers without ShellUI context.
func botAvatarColor(botID string) s.Color {
	return s.Hex(defaultBotAccentHex(botID, false))
}

// --- Shared Native UI Primitives (V4.1 Pure Flat Hairline Design) ---

func statusDot(col s.Color) ui.Element {
	return ui.Box().Style(
		s.Size(6.5),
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
		ui.Text(title).Style(s.FontSize(12.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted))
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
		ui.Text(label).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text), s.NoShrink(true))
		ui.Row().Style(s.Align(s.Center), s.Justify(s.End), s.Gap(8), s.MaxWidth(320), s.Grow(1)).Children(control)
	})
}

func flatInlineNotice(col, bg s.Color, text string) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Background(bg),
		s.Radius(8),
		s.Padding(8, 12),
	).Children(func() {
		ui.Text(text).Style(s.FontSize(12), s.TextColor(col), s.LineHeight(1.45))
	})
}

func flatInlineNoticeSig(col, bg s.Color, textSig *ui.Signal[string]) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Background(bg),
		s.Radius(8),
		s.Padding(8, 12),
	).Children(func() {
		ui.Text(textSig).Style(s.FontSize(12), s.TextColor(col), s.LineHeight(1.45))
	})
}

func textLinkBtn(label string, col s.Color, onClick func()) ui.Element {
	return ui.ButtonBase().
		Label(label).
		Style(
			s.Padding(2, 5),
			s.Radius(5),
			s.Hover(s.Background(hoverSurfaceColor())),
			s.Pressed(s.Scale(0.95)),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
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
			s.Padding(6, 13),
			s.Radius(sh.PillRadius()),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(1),
			s.BorderColor(btnBorderColor()),
			s.Hover(s.Background(hoverSurfaceColor())),
			s.Pressed(s.Scale(0.96)),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
		})
}

func primaryActionBtn(sh *ShellUI, label string, disabled any, onClick func()) ui.Element {
	btn := ui.ButtonBase().
		Label(label).
		Style(
			s.Padding(6.5, 15),
			s.Radius(sh.PillRadius()),
			s.Background(s.LightDark(s.Hex("#171717"), s.Hex("#F2F2F5"))),
			s.Hover(s.Opacity(0.88)),
			s.Pressed(s.Scale(0.96)),
			s.Disabled(s.Opacity(0.35)),
			ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(
				s.FontSize(12.5),
				s.FontWeight(s.Medium),
				s.TextColor(s.LightDark(s.Hex("#FFFFFF"), s.Hex("#131316"))),
			)
		})
	switch d := disabled.(type) {
	case *ui.Signal[bool]:
		if d != nil {
			btn.Disabled(d)
		}
	case *ui.Memo[bool]:
		if d != nil {
			btn.Disabled(d)
		}
	case func() bool:
		if d != nil {
			btn.Disabled(d)
		}
	case bool:
		btn.Disabled(d)
	}
	return btn
}

func dangerSoftBtn(sh *ShellUI, label string, onClick func()) ui.Element {
	return ui.ButtonBase().
		Label(label).
		Style(
			s.Padding(6, 13),
			s.Radius(sh.PillRadius()),
			s.Background(dangerSoftColor()),
			s.TextColor(s.Palette.Danger),
			s.Hover(s.Background(s.Palette.Danger), s.TextColor(s.Hex("#FFFFFF"))),
			s.Pressed(s.Scale(0.96)),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(s.FontSize(12.5), s.FontWeight(s.Medium))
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
func platformAlertDialog[T, M ui.StringValue](sh *ShellUI, open *ui.Signal[bool], title T, msg M, cancel, primary ui.AlertButton) {
	if sh != nil && !sh.IsMacOS() {
		ui.AlertDialog(open, title, msg, primary, cancel)
		return
	}
	ui.AlertDialog(open, title, msg, cancel, primary)
}

// renderMainSurface wraps the pure-white (Dark #131316) primary content surface for Settings & Admin.
func renderMainSurface(_ *ShellUI, children func()) {
	ui.Row().Style(
		s.Grow(1),
		s.MinWidth(0),
		s.Height(s.Fill),
		s.Background(canvasSurfaceColor()),
		s.BorderWidth(0, 0, 0, 1),
		s.BorderColor(s.Palette.Border),
		s.Overflow(s.Clip),
	).Children(children)
}

// renderNavSidebarItem renders a V4.1 Settings / Admin left nav item over the gray rail.
// Active items elevate as a crisp pure-white (Dark #2B2B32) capsule.
func renderNavSidebarItem(sh *ShellUI, label string, active bool, trailingCount int, onClick func()) {
	fg := s.Palette.TextMuted
	weight := s.Medium
	if active {
		fg = s.Palette.Text
		weight = s.Semibold
	}
	btn := ui.ButtonBase().
		Label(label).
		Style(
			s.Width(s.Fill),
			s.Padding(8, 11),
			s.Radius(10),
			s.Background(s.Transparent),
			s.BorderWidth(1),
			s.BorderColor(s.Transparent),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
			s.Hover(s.Background(sidebarHoverColor())),
			ui.Animate(&ui.Transition{Colors: true, Shadow: true, Animation: animPress120}),
		).
		OnClick(onClick)
	if active {
		btn.Style(sidebarSelectedStyle(), s.Hover(s.Background(sidebarSelectedBg())))
	}
	btn.Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			if sh != nil && !sh.IsMacOS() {
				barCol := s.Transparent
				if active {
					barCol = s.Palette.Accent
				}
				ui.Box().Style(s.Width(3), s.Height(16), s.Radius(99), s.Background(barCol), s.NoShrink(true))
			}
			ui.Text(label).Style(s.FontSize(13), s.FontWeight(weight), s.TextColor(fg))
		})
		if trailingCount > 0 {
			ui.Textf("%d", trailingCount).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()), tnumAttr())
		}
	})
}

// --- Bot Avatar Helpers ---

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

func isASCIIIdentifier(str string) bool {
	if len(str) == 0 {
		return false
	}
	for _, r := range str {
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

// renderBotAvatar renders the V4.1 multi-color geometric SVG character avatar for a Bot.
func renderBotAvatar(sh *ShellUI, botID, _ string, _ string, isDefault bool, size float32) ui.Element {
	shape := botGeometricShape(botID, isDefault)
	return ui.Box().Style(
		s.Size(size),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	).Children(func() {
		ui.Dynamic(func() {
			hex := botAccentHex(sh, botID, isDefault)
			svg := botGeometricSVG(shape, hex)
			ui.Image(svg).Style(s.Size(size), s.NoShrink(true))
		})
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
	case protocol.MemoryActionCreate, protocol.MemoryActionRestore:
		return "新增"
	case protocol.MemoryActionUpdate, protocol.MemoryActionArchive:
		return "修改"
	case protocol.MemoryActionDelete, protocol.MemoryActionForget:
		return "删除"
	case protocol.MemoryActionRevert:
		return "已撤销"
	default:
		return "修改"
	}
}

func formatRelativeTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	now := time.Now()
	d := now.Sub(t)
	if d < time.Minute {
		return "刚刚"
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟前", int(d.Minutes()))
	}
	local := t.Local()
	if sameLocalDate(local, now) {
		return fmt.Sprintf("%d 小时前", int(d.Hours()))
	}
	yesterday := now.AddDate(0, 0, -1)
	if sameLocalDate(local, yesterday) {
		return "昨天"
	}
	if d < 7*24*time.Hour {
		return fmt.Sprintf("%d 天前", int(d.Hours()/24))
	}
	if local.Year() == now.Year() {
		return local.Format("01-02")
	}
	return local.Format("2006-01-02")
}

func formatExpiryCleanLabel(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	hours := time.Until(*t).Hours()
	if hours <= 0 {
		return "即将清理"
	}
	days := int(math.Ceil(hours / 24.0))
	if days <= 90 {
		return fmt.Sprintf("%d 天后清理", days)
	}
	return fmt.Sprintf("将于 %s 清理", t.Local().Format("01/02"))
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

func pendingUserCount(users []protocol.UserDTO) int {
	n := 0
	for _, u := range users {
		if u.Status == protocol.UserStatusPending {
			n++
		}
	}
	return n
}
