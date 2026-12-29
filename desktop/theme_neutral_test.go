package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/syntax"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func assertZeroChromaColor(t *testing.T, name string, c s.Color) {
	t.Helper()
	if !c.IsSet() {
		t.Fatalf("neutral color %s is unset", name)
	}
	if light, dark, ok := c.Pair(); ok {
		assertZeroChromaColor(t, name+".Light", light)
		assertZeroChromaColor(t, name+".Dark", dark)
		return
	}
	if c.R != c.G || c.G != c.B {
		t.Errorf("neutral color %s has non-zero chroma: RGBA(%d,%d,%d,%d) (#%02X%02X%02X)", name, c.R, c.G, c.B, c.A, c.R, c.G, c.B)
	}
}

func assertExactHex(t *testing.T, name string, c s.Color, wantHex string) {
	t.Helper()
	want := s.Hex(wantHex)
	if c.R != want.R || c.G != want.G || c.B != want.B || c.A != want.A {
		t.Errorf("color %s = #%02X%02X%02X (A=%d), want %s (A=%d)", name, c.R, c.G, c.B, c.A, wantHex, want.A)
	}
}

func assertLightDarkHex(t *testing.T, name string, c s.Color, wantLight, wantDark string) {
	t.Helper()
	l, d, ok := c.Pair()
	if !ok {
		t.Fatalf("color %s is not a LightDark pair", name)
	}
	assertExactHex(t, name+".Light", l, wantLight)
	assertExactHex(t, name+".Dark", d, wantDark)
}

func TestDesktopNeutralTokens_ZeroChromaAndExactF4F4F4(t *testing.T) {
	// 1. Validate both macOS and Windows Light & Dark theme structs
	for _, tc := range []struct {
		name  string
		light *ui.Theme
		dark  *ui.Theme
	}{
		{"macOS", buildMacLightTheme(ui.Preferences{}), buildMacDarkTheme(ui.Preferences{})},
		{"Windows", buildWinLightTheme(ui.Preferences{}), buildWinDarkTheme(ui.Preferences{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, d := tc.light, tc.dark

			// All neutral slots must satisfy R == G == B (zero chroma)
			neutralSlots := map[string]s.Color{
				"Light.Background":     l.Background,
				"Light.Surface":        l.Surface,
				"Light.SurfaceHover":   l.SurfaceHover,
				"Light.SurfacePressed": l.SurfacePressed,
				"Light.Border":         l.Border,
				"Light.BorderStrong":   l.BorderStrong,
				"Light.Text":           l.Text,
				"Light.TextMuted":      l.TextMuted,
				"Light.InactiveAccent": l.InactiveAccent,
				"Light.Selection":      l.Selection,
				"Light.Focus":          l.Focus,
				"Dark.Background":      d.Background,
				"Dark.Surface":         d.Surface,
				"Dark.SurfaceHover":    d.SurfaceHover,
				"Dark.SurfacePressed":  d.SurfacePressed,
				"Dark.Border":          d.Border,
				"Dark.BorderStrong":    d.BorderStrong,
				"Dark.Text":            d.Text,
				"Dark.TextMuted":       d.TextMuted,
				"Dark.InactiveAccent":  d.InactiveAccent,
				"Dark.Selection":       d.Selection,
				"Dark.Focus":           d.Focus,
			}
			for name, col := range neutralSlots {
				assertZeroChromaColor(t, name, col)
			}

			// Exact locked values
			assertExactHex(t, "Light.Background", l.Background, "#FFFFFF")
			assertExactHex(t, "Light.Surface", l.Surface, "#F4F4F4")
			assertExactHex(t, "Light.SurfaceHover", l.SurfaceHover, "#EBEBEB")
			assertExactHex(t, "Light.SurfacePressed", l.SurfacePressed, "#E5E5E5")
			assertExactHex(t, "Light.Border", l.Border, "#E5E5E5")
			assertExactHex(t, "Light.BorderStrong", l.BorderStrong, "#DCDCDC")
			assertExactHex(t, "Light.Text", l.Text, "#171717")
			assertExactHex(t, "Light.TextMuted", l.TextMuted, "#6B6B6B")
			assertExactHex(t, "Light.InactiveAccent", l.InactiveAccent, "#8E8E8E")

			assertExactHex(t, "Dark.Background", d.Background, "#141414")
			assertExactHex(t, "Dark.Surface", d.Surface, "#1C1C1C")
			assertExactHex(t, "Dark.SurfaceHover", d.SurfaceHover, "#242424")
			assertExactHex(t, "Dark.SurfacePressed", d.SurfacePressed, "#2C2C2C")
			assertExactHex(t, "Dark.Border", d.Border, "#2B2B2B")
			assertExactHex(t, "Dark.BorderStrong", d.BorderStrong, "#363636")
			assertExactHex(t, "Dark.Text", d.Text, "#F2F2F2")
			assertExactHex(t, "Dark.TextMuted", d.TextMuted, "#9E9E9E")
			assertExactHex(t, "Dark.InactiveAccent", d.InactiveAccent, "#737373")

			// Brand accent preserved
			assertExactHex(t, "Light.Accent", l.Accent, "#169A56")
			assertExactHex(t, "Dark.Accent", d.Accent, "#169A56")
		})
	}

	// 2. Validate every LightDark neutral helper token across theme.go, chat.go, quickchat_panel.go, shimmer.go
	allNeutralPairs := map[string]s.Color{
		"sidebarSurfaceColor":     sidebarSurfaceColor(),
		"inspectorSurfaceColor":   inspectorSurfaceColor(),
		"canvasSurfaceColor":      canvasSurfaceColor(),
		"elevatedSurfaceColor":    elevatedSurfaceColor(),
		"elevatedBorderColor":     elevatedBorderColor(),
		"btnBorderColor":          btnBorderColor(),
		"hoverSurfaceColor":       hoverSurfaceColor(),
		"sidebarHoverColor":       sidebarHoverColor(),
		"sidebarSelectedBg":       sidebarSelectedBg(),
		"assistantBubbleColor":    assistantBubbleColor(),
		"inlineCodeBgColor":       inlineCodeBgColor(),
		"codeBlockBgColor":        codeBlockBgColor(),
		"codeBlockBorderColor":    codeBlockBorderColor(),
		"quoteBarColor":           quoteBarColor(),
		"tableBorderColor":        tableBorderColor(),
		"tableHeaderBgColor":      tableHeaderBgColor(),
		"markdownRuleColor":       markdownRuleColor(),
		"idleSendBgColor":         idleSendBgColor(),
		"subtleFillColor":         subtleFillColor(),
		"textTertiaryColor":       textTertiaryColor(),
		"sectionHeaderTextColor":  sectionHeaderTextColor(),
		"sectionHeaderHoverColor": sectionHeaderHoverColor(),
		"compactRailHairline":     compactRailHairlineColor(),
		"ungroupedHairline":       ungroupedHairlineColor(),
		"dragDashedBorderColor":   dragDashedBorderColor(),
		"resizerHoverColor":       resizerHoverColor(),
		"messageSideIconColor":    messageSideIconColor(),
		"diffCommentColor":        syntaxTokenColor(syntax.TokenComment, s.Color{}),
		"insetGroupBgColor":       insetGroupBgColor(),
		"insetGroupBorderColor":   insetGroupBorderColor(),
		"insetRowHoverColor":      insetRowHoverColor(),
		"insetDividerColor":       insetDividerColor(),
		"insetSelectedBgColor":    insetSelectedBgColor(),
		"mutedBadgeBgColor":       mutedBadgeBgColor(),
		"mutedBadgeTextColor":     mutedBadgeTextColor(),
		"quickChatCardBg":         quickChatCardBg(),
		"quickChatChipBg":         quickChatChipBg(),
		"quickChatChipHoverBg":    quickChatChipHoverBg(),
		"quickChatBorderColor":    quickChatBorderColor(),
		"quickChatPreviewBg":      quickChatPreviewBg(),
		"chatTopFade.From":        chatTopFadeGradient.From,
		"chatTopFade.To":          chatTopFadeGradient.To,
		"chatBottomFade.From":     chatBottomFadeGradient.From,
		"chatBottomFade.To":       chatBottomFadeGradient.To,
		"md.CodeBackground":       assistantMarkdownTheme.CodeBackground,
		"md.CodeBlockBackground":  assistantMarkdownTheme.CodeBlockBackground,
		"md.CodeBlockBorder":      assistantMarkdownTheme.CodeBlockBorder,
		"md.QuoteBar":             assistantMarkdownTheme.QuoteBar,
		"md.TableBorder":          assistantMarkdownTheme.TableBorder,
		"md.TableHeader":          assistantMarkdownTheme.TableHeader,
		"md.Rule":                 assistantMarkdownTheme.Rule,
	}
	for name, col := range allNeutralPairs {
		assertZeroChromaColor(t, name, col)
	}

	// Shimmer palette
	lBase, lShine := shimmerPaletteColors(false)
	dBase, dShine := shimmerPaletteColors(true)
	assertZeroChromaColor(t, "shimmer.LightBase", lBase)
	assertZeroChromaColor(t, "shimmer.LightShine", lShine)
	assertZeroChromaColor(t, "shimmer.DarkBase", dBase)
	assertZeroChromaColor(t, "shimmer.DarkShine", dShine)
	assertExactHex(t, "shimmer.LightBase", lBase, "#999999")
	assertExactHex(t, "shimmer.LightShine", lShine, "#404040")
	assertExactHex(t, "shimmer.DarkBase", dBase, "#737373")
	assertExactHex(t, "shimmer.DarkShine", dShine, "#E5E5E5")

	// 3. Exact hex pair locks (especially exact #F4F4F4 for Light sidebar & assistant bubble)
	assertLightDarkHex(t, "sidebarSurfaceColor", sidebarSurfaceColor(), "#F4F4F4", "#1C1C1C")
	assertLightDarkHex(t, "assistantBubbleColor", assistantBubbleColor(), "#F4F4F4", "#222222")
	assertLightDarkHex(t, "inspectorSurfaceColor", inspectorSurfaceColor(), "#F7F7F7", "#1A1A1A")
	assertLightDarkHex(t, "canvasSurfaceColor", canvasSurfaceColor(), "#FFFFFF", "#141414")
	assertLightDarkHex(t, "elevatedSurfaceColor", elevatedSurfaceColor(), "#FFFFFF", "#1F1F1F")
	assertLightDarkHex(t, "elevatedBorderColor", elevatedBorderColor(), "#E5E5E5", "#303030")
	assertLightDarkHex(t, "btnBorderColor", btnBorderColor(), "#DCDCDC", "#363636")
	assertLightDarkHex(t, "hoverSurfaceColor", hoverSurfaceColor(), "#EBEBEB", "#262626")
	assertLightDarkHex(t, "sidebarSelectedBg", sidebarSelectedBg(), "#FFFFFF", "#2B2B2B")
	assertLightDarkHex(t, "inlineCodeBgColor", inlineCodeBgColor(), "#E6E6E6", "#2E2E2E")
	assertLightDarkHex(t, "codeBlockBgColor", codeBlockBgColor(), "#FAFAFA", "#1B1B1B")
	assertLightDarkHex(t, "codeBlockBorderColor", codeBlockBorderColor(), "#E5E5E5", "#2E2E2E")
	assertLightDarkHex(t, "quoteBarColor", quoteBarColor(), "#D4D4D4", "#3E3E3E")
	assertLightDarkHex(t, "tableBorderColor", tableBorderColor(), "#E4E4E4", "#2E2E2E")
	assertLightDarkHex(t, "markdownRuleColor", markdownRuleColor(), "#E5E5E5", "#2E2E2E")
	assertLightDarkHex(t, "idleSendBgColor", idleSendBgColor(), "#E5E5E5", "#2C2C2C")
	assertLightDarkHex(t, "textTertiaryColor", textTertiaryColor(), "#8E8E8E", "#737373")
	assertLightDarkHex(t, "sectionHeaderTextColor", sectionHeaderTextColor(), "#666666", "#8F8F8F")
	assertLightDarkHex(t, "sectionHeaderHoverColor", sectionHeaderHoverColor(), "#333333", "#D4D4D4")
	assertLightDarkHex(t, "dragDashedBorderColor", dragDashedBorderColor(), "#C8C8C8", "#424242")
	assertLightDarkHex(t, "resizerHoverColor", resizerHoverColor(), "#C8C8C8", "#4A4A4A")
	assertLightDarkHex(t, "messageSideIconColor", messageSideIconColor(), "#8E8E8E", "#808080")
	assertLightDarkHex(t, "diffCommentColor", syntaxTokenColor(syntax.TokenComment, s.Color{}), "#737373", "#9E9E9E")
	assertLightDarkHex(t, "insetGroupBgColor", insetGroupBgColor(), "#F6F6F6", "#242424")
	assertLightDarkHex(t, "insetSelectedBgColor", insetSelectedBgColor(), "#FFFFFF", "#323232")
	assertLightDarkHex(t, "mutedBadgeTextColor", mutedBadgeTextColor(), "#555555", "#A8A8A8")
	assertLightDarkHex(t, "quickChatCardBg", quickChatCardBg(), "#FFFFFF", "#1F1F1F")
	assertLightDarkHex(t, "quickChatChipBg", quickChatChipBg(), "#F4F4F4", "#282828")
	assertLightDarkHex(t, "quickChatChipHoverBg", quickChatChipHoverBg(), "#E8E8E8", "#323232")
	assertLightDarkHex(t, "quickChatPreviewBg", quickChatPreviewBg(), "#FAFAFA", "#242424")

	// 11-color bot presets preserved untouched
	if len(botColorPresets) != 11 {
		t.Fatalf("expected 11 preserved botColorPresets, got %d", len(botColorPresets))
	}
}

func assertExactRGBA(t *testing.T, name string, got, want s.Color) {
	t.Helper()
	if got.R != want.R || got.G != want.G || got.B != want.B || got.A != want.A {
		t.Errorf("color %s = RGBA(%d,%d,%d,%d), want RGBA(%d,%d,%d,%d)",
			name, got.R, got.G, got.B, got.A, want.R, want.G, want.B, want.A)
	}
}

func TestDesktopNeutralTheme_IgnoresSystemAccentPreservesAccessibilityPrefs(t *testing.T) {
	prefs := ui.Preferences{
		Accent:    s.Hex("#007AFF"),
		TextScale: 1.1,
	}

	for _, tc := range []struct {
		name              string
		buildLight        func(ui.Preferences) *ui.Theme
		buildDark         func(ui.Preferences) *ui.Theme
		baseFontSize      float32
	}{
		{"macOS", buildMacLightTheme, buildMacDarkTheme, 13},
		{"Windows", buildWinLightTheme, buildWinDarkTheme, 13.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := tc.buildLight(prefs)
			d := tc.buildDark(prefs)

			// OS Accent (#007AFF) MUST NOT override brand emerald Accent or pure neutral Selection/Focus.
			assertExactRGBA(t, "Light.Selection", l.Selection, s.RGBA(0, 0, 0, 0.12))
			assertExactRGBA(t, "Light.Focus", l.Focus, s.RGBA(0, 0, 0, 0.22))
			assertExactHex(t, "Light.Accent", l.Accent, "#169A56")
			assertExactHex(t, "Light.AccentHover", l.AccentHover, "#13874B")
			assertExactHex(t, "Light.AccentPressed", l.AccentPressed, "#0F7440")
			assertZeroChromaColor(t, "Light.Selection", l.Selection)
			assertZeroChromaColor(t, "Light.Focus", l.Focus)

			assertExactRGBA(t, "Dark.Selection", d.Selection, s.RGBA(255, 255, 255, 0.18))
			assertExactRGBA(t, "Dark.Focus", d.Focus, s.RGBA(255, 255, 255, 0.28))
			assertExactHex(t, "Dark.Accent", d.Accent, "#169A56")
			assertExactHex(t, "Dark.AccentHover", d.AccentHover, "#1CB265")
			assertExactHex(t, "Dark.AccentPressed", d.AccentPressed, "#128449")
			assertZeroChromaColor(t, "Dark.Selection", d.Selection)
			assertZeroChromaColor(t, "Dark.Focus", d.Focus)

			// TextScale accessibility preference MUST still apply cleanly.
			wantFont := tc.baseFontSize * 1.1
			if math.Abs(float64(l.FontSize-wantFont)) > 0.05 {
				t.Errorf("Light.FontSize = %.3f, want %.3f (TextScale=1.1)", l.FontSize, wantFont)
			}
			if math.Abs(float64(d.FontSize-wantFont)) > 0.05 {
				t.Errorf("Dark.FontSize = %.3f, want %.3f (TextScale=1.1)", d.FontSize, wantFont)
			}

			// HighContrast accessibility preference must still strengthen theme without leaking system accent.
			hcPrefs := ui.Preferences{
				Accent:       s.Hex("#007AFF"),
				HighContrast: true,
				TextScale:    1.1,
			}
			lHC := tc.buildLight(hcPrefs)
			dHC := tc.buildDark(hcPrefs)
			assertExactHex(t, "LightHC.Accent", lHC.Accent, "#169A56")
			assertExactHex(t, "DarkHC.Accent", dHC.Accent, "#169A56")
			assertZeroChromaColor(t, "LightHC.Selection", lHC.Selection)
			assertZeroChromaColor(t, "DarkHC.Selection", dHC.Selection)
		})
	}
}

func TestHeadlessQuickChatPanel_MountsV54NeutralTheme(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-qc-theme",
		Email:    "qc@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-qc-theme", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-1")
	sh.QuickChat.BotID.Set("bot-1")
	sh.QuickChat.Pinned.Set(true)
	_ = sh.App.SetAppearance("light")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderQuickChatPanel(sh, sh.QuickChat)
	}, 640, 260)
	tt.Frame()

	if uiCtx == nil || uiCtx.Theme() == nil {
		t.Fatalf("QuickChat panel failed to mount ui.Theme")
	}

	// 1. Light mode
	lt := uiCtx.Theme()
	if lt.Dark {
		t.Fatalf("expected Light theme on Appearance=light")
	}
	assertExactHex(t, "QuickChat.Light.Accent", lt.Accent, "#169A56")
	assertExactHex(t, "QuickChat.Light.Surface", lt.Surface, "#F4F4F4")
	assertExactHex(t, "QuickChat.Light.Background", lt.Background, "#FFFFFF")
	assertExactRGBA(t, "QuickChat.Light.Selection", lt.Selection, s.RGBA(0, 0, 0, 0.12))
	assertExactRGBA(t, "QuickChat.Light.Focus", lt.Focus, s.RGBA(0, 0, 0, 0.22))
	assertZeroChromaColor(t, "QuickChat.Light.Selection", lt.Selection)
	assertZeroChromaColor(t, "QuickChat.Light.Focus", lt.Focus)

	// 2. Dark mode via sh.App.Appearance signal
	_ = sh.App.SetAppearance("dark")
	tt.SetDark(true)
	tt.Frame()

	dt := uiCtx.Theme()
	if !dt.Dark {
		t.Fatalf("expected Dark theme on Appearance=dark")
	}
	assertExactHex(t, "QuickChat.Dark.Accent", dt.Accent, "#169A56")
	assertExactHex(t, "QuickChat.Dark.Surface", dt.Surface, "#1C1C1C")
	assertExactHex(t, "QuickChat.Dark.Background", dt.Background, "#141414")
	assertExactRGBA(t, "QuickChat.Dark.Selection", dt.Selection, s.RGBA(255, 255, 255, 0.18))
	assertExactRGBA(t, "QuickChat.Dark.Focus", dt.Focus, s.RGBA(255, 255, 255, 0.28))
	assertZeroChromaColor(t, "QuickChat.Dark.Selection", dt.Selection)
	assertZeroChromaColor(t, "QuickChat.Dark.Focus", dt.Focus)

	// 3. Auto mode follows system dark/light toggle
	_ = sh.App.SetAppearance("auto")
	tt.SetDark(false)
	tt.Frame()
	if uiCtx.Theme().Dark {
		t.Fatalf("expected Auto+Light to resolve Light theme")
	}
	assertExactHex(t, "QuickChat.AutoLight.Surface", uiCtx.Theme().Surface, "#F4F4F4")

	tt.SetDark(true)
	tt.Frame()
	if !uiCtx.Theme().Dark {
		t.Fatalf("expected Auto+Dark to resolve Dark theme")
	}
	assertExactHex(t, "QuickChat.AutoDark.Surface", uiCtx.Theme().Surface, "#1C1C1C")

	// 4. Reactive hygiene: zero OwnedWrites / Untracked / StaticEffects
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("QuickChat panel unexpected OwnedWrites (%d): %s", len(ow), fmt.Sprint(ow))
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("QuickChat panel unexpected Untracked (%d): %s", len(ut), fmt.Sprint(ut))
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("QuickChat panel unexpected StaticEffects (%d): %s", len(se), fmt.Sprint(se))
	}
}

func saveVisualShotIfRequested(t *testing.T, dir, filename string, img *image.RGBA) {
	t.Helper()
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	fullPath := filepath.Join(dir, filename)
	f, err := os.Create(fullPath)
	if err != nil {
		t.Fatalf("create %s: %v", fullPath, err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode png %s: %v", fullPath, err)
	}
	t.Logf("exported visual screenshot: %s (%dx%d)", fullPath, img.Bounds().Dx(), img.Bounds().Dy())
}

func countExactColorInRect(img *image.RGBA, x0, y0, x1, y1 int, want color.RGBA) (count int, minX, minY, maxX, maxY int) {
	b := img.Bounds()
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if y0 < b.Min.Y {
		y0 = b.Min.Y
	}
	if x1 > b.Max.X {
		x1 = b.Max.X
	}
	if y1 > b.Max.Y {
		y1 = b.Max.Y
	}
	minX, minY = b.Max.X, b.Max.Y
	maxX, maxY = b.Min.X, b.Min.Y
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if img.RGBAAt(x, y) == want {
				count++
				if x < minX {
					minX = x
				}
				if x > maxX {
					maxX = x
				}
				if y < minY {
					minY = y
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}
	return count, minX, minY, maxX, maxY
}

func assertPixelRGBA(t *testing.T, label string, img *image.RGBA, x, y int, want color.RGBA) {
	t.Helper()
	got := img.RGBAAt(x, y)
	if got != want {
		t.Errorf("%s at (%d,%d): got RGBA(%d,%d,%d,%d) (#%02X%02X%02X), want RGBA(%d,%d,%d,%d) (#%02X%02X%02X)",
			label, x, y, got.R, got.G, got.B, got.A, got.R, got.G, got.B,
			want.R, want.G, want.B, want.A, want.R, want.G, want.B)
	}
}

func TestHeadlessDesktopNeutralPalette_LightAndDarkPixelVerification(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()
	botID := "bot-fairy"

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-owner",
		Email:    "owner@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Models.Set([]protocol.ModelDTO{
		{ID: "m-claude", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4-20250514", DisplayName: "Claude Sonnet 4", SupportsTools: true, SupportsVision: true, ContextWindow: 200000, IsDefault: true, IsEnabled: true},
		{ID: "m-gpt", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4.1", DisplayName: "GPT-4.1", SupportsTools: true, ContextWindow: 128000, IsEnabled: true},
	})
	sh.App.AdminModels.Set([]protocol.AdminModelDTO{
		{
			ModelDTO:     protocol.ModelDTO{ID: "m-claude", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4-20250514", DisplayName: "Claude Sonnet 4", SupportsTools: true, SupportsVision: true, ContextWindow: 200000, PriceInputMicros: 3_000_000, PriceOutputMicros: 15_000_000, IsDefault: true, IsEnabled: true},
			BaseURL:      strPtr("https://api.anthropic.com"),
			APIKeyMasked: "sk-ant-•••9f2a",
			HasAPIKey:    true,
		},
		{
			ModelDTO:     protocol.ModelDTO{ID: "m-gpt", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4.1", DisplayName: "GPT-4.1", SupportsTools: true, ContextWindow: 128000, PriceInputMicros: 2_000_000, PriceOutputMicros: 8_000_000, IsEnabled: true},
			BaseURL:      strPtr("https://api.openai.com/v1"),
			APIKeyMasked: "sk-proj-•••4c81",
			HasAPIKey:    true,
		},
	})
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: botID, UserID: "u-owner", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, IsPinned: true, LastMessagePreview: "纯中性灰 #F4F4F4 配色校验完成", LastMessageAt: &now},
		{ID: "bot-arch", UserID: "u-owner", Name: "架构师", AvatarIcon: "terminal", AvatarColor: "sky", LastMessagePreview: "三栏层次与对比度已锁定", LastMessageAt: &now},
		{ID: "bot-writer", UserID: "u-owner", Name: "文案润色", AvatarIcon: "pen", AvatarColor: "violet", LastMessagePreview: "发布说明草稿已就绪", LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set(botID)

	assistantMarkdown := "" +
		"已将桌面端中性灰底色切换至纯中性色阶（`R == G == B`），左侧栏与助手气泡在浅色模式下均为精确 `#F4F4F4`：\n\n" +
		"```go\n" +
		"func sidebarSurfaceColor() s.Color {\n" +
		"    return s.LightDark(s.Hex(\"#F4F4F4\"), s.Hex(\"#1C1C1C\"))\n" +
		"}\n" +
		"func assistantBubbleColor() s.Color {\n" +
		"    return s.LightDark(s.Hex(\"#F4F4F4\"), s.Hex(\"#222222\"))\n" +
		"}\n" +
		"```\n\n" +
		"> 划词选区与焦点态已改为纯黑/纯白透明叠加，彻底消除绿偏与冷偏。\n\n" +
		"| 视觉层级 | Light | Dark |\n" +
		"| --- | --- | --- |\n" +
		"| 左侧边栏 | `#F4F4F4` | `#1C1C1C` |\n" +
		"| 助手气泡 | `#F4F4F4` | `#222222` |\n" +
		"| 代码块 | `#FAFAFA` | `#1B1B1B` |\n"

	sh.App.Messages.Set([]protocol.MessageDTO{
		{
			ID:        "msg-u1",
			BotID:     botID,
			Seq:       1,
			Role:      protocol.MessageRoleUser,
			Content:   "请帮我确认浅色和深色模式下的纯中性灰三栏层次、代码块和表格样式。",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now.Add(-2 * time.Minute),
		},
		{
			ID:        "msg-a1",
			BotID:     botID,
			Seq:       2,
			Role:      protocol.MessageRoleAssistant,
			Content:   assistantMarkdown,
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now.Add(-1 * time.Minute),
		},
		{
			ID:        "msg-a2",
			BotID:     botID,
			Seq:       3,
			Role:      protocol.MessageRoleAssistant,
			Content:   "使用 `inlineCodeBgColor()`（`#E6E6E6` / `#2E2E2E`）与 `hoverSurfaceColor()`（`#EBEBEB` / `#262626`）可确保浅深双主题下交互层级清晰。",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now,
		},
	})
	sh.App.BotMemory.Memories.Set([]protocol.MemoryDTO{
		{
			ID:            "mem-1",
			UserID:        "u-owner",
			BotID:         &botID,
			Scope:         protocol.MemoryScopeBot,
			Tier:          protocol.MemoryTierHot,
			Status:        protocol.MemoryStatusActive,
			Content:       "桌面端界面偏好纯中性灰（零色相偏移），浅色侧边栏与助手气泡使用 #F4F4F4。",
			IsPinned:      true,
			TokenEstimate: 36,
			CreatedAt:     now.Add(-24 * time.Hour),
			UpdatedAt:     now,
		},
	})

	sh.InspectorOpen.Set(true)
	sh.ActiveRoute.Set(RouteChat)
	sh.App.Gate.Set(model.GateReady)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})

	shotsDir := os.Getenv("FAIRY_VISUAL_SHOTS")

	// --- 1. Light Chat ---
	uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	tt.SetDark(false)
	sh.ActiveRoute.Set(RouteChat)
	sh.InspectorOpen.Set(true)
	tt.Advance(350 * time.Millisecond)

	chatLightImg := tt.Image()
	saveVisualShotIfRequested(t, shotsDir, "chat-light.png", chatLightImg)

	lightSidebarCol := color.RGBA{0xF4, 0xF4, 0xF4, 0xFF}
	lightCanvasCol := color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}
	lightBubbleCol := color.RGBA{0xF4, 0xF4, 0xF4, 0xFF}
	lightCodeBlockCol := color.RGBA{0xFA, 0xFA, 0xFA, 0xFF}
	lightInspectorCol := color.RGBA{0xF7, 0xF7, 0xF7, 0xFF}

	assertPixelRGBA(t, "Light chat left sidebar", chatLightImg, 20, 420, lightSidebarCol)
	assertPixelRGBA(t, "Light chat center canvas", chatLightImg, 275, 420, lightCanvasCol)
	assertPixelRGBA(t, "Light chat right inspector", chatLightImg, 1260, 760, lightInspectorCol)

	bubblePxCount, bx0, by0, bx1, by1 := countExactColorInRect(chatLightImg, 270, 70, 960, 730, lightBubbleCol)
	if bubblePxCount < 2000 {
		t.Fatalf("Light chat assistant bubble (#F4F4F4) pixel count too low: got %d (want >=2000)", bubblePxCount)
	}
	codePxCount, _, _, _, _ := countExactColorInRect(chatLightImg, bx0, by0, bx1+1, by1+1, lightCodeBlockCol)
	if codePxCount < 1000 {
		t.Fatalf("Light chat fenced code block (#FAFAFA) inside assistant bubble [%d,%d..%d,%d] pixel count too low: got %d (want >=1000)",
			bx0, by0, bx1, by1, codePxCount)
	}
	t.Logf("Light chat verified: bubble(#F4F4F4)=%dpx in [%d,%d..%d,%d], codeBlock(#FAFAFA)=%dpx",
		bubblePxCount, bx0, by0, bx1, by1, codePxCount)

	// --- 2. Dark Chat ---
	uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
	tt.SetDark(true)
	tt.Advance(350 * time.Millisecond)

	chatDarkImg := tt.Image()
	saveVisualShotIfRequested(t, shotsDir, "chat-dark.png", chatDarkImg)

	darkSidebarCol := color.RGBA{0x1C, 0x1C, 0x1C, 0xFF}
	darkCanvasCol := color.RGBA{0x14, 0x14, 0x14, 0xFF}
	darkBubbleCol := color.RGBA{0x22, 0x22, 0x22, 0xFF}
	darkCodeBlockCol := color.RGBA{0x1B, 0x1B, 0x1B, 0xFF}
	darkInspectorCol := color.RGBA{0x1A, 0x1A, 0x1A, 0xFF}

	assertPixelRGBA(t, "Dark chat left sidebar", chatDarkImg, 20, 420, darkSidebarCol)
	assertPixelRGBA(t, "Dark chat center canvas", chatDarkImg, 275, 420, darkCanvasCol)
	assertPixelRGBA(t, "Dark chat right inspector", chatDarkImg, 1260, 760, darkInspectorCol)

	darkBubbleCount, dbx0, dby0, dbx1, dby1 := countExactColorInRect(chatDarkImg, 270, 70, 960, 730, darkBubbleCol)
	if darkBubbleCount < 2000 {
		t.Fatalf("Dark chat assistant bubble (#222222) pixel count too low: got %d (want >=2000)", darkBubbleCount)
	}
	darkCodeCount, _, _, _, _ := countExactColorInRect(chatDarkImg, dbx0, dby0, dbx1+1, dby1+1, darkCodeBlockCol)
	if darkCodeCount < 1000 {
		t.Fatalf("Dark chat fenced code block (#1B1B1B) inside assistant bubble [%d,%d..%d,%d] pixel count too low: got %d (want >=1000)",
			dbx0, dby0, dbx1, dby1, darkCodeCount)
	}
	t.Logf("Dark chat verified: bubble(#222222)=%dpx in [%d,%d..%d,%d], codeBlock(#1B1B1B)=%dpx",
		darkBubbleCount, dbx0, dby0, dbx1, dby1, darkCodeCount)

	// --- 3. Light Admin ---
	uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	tt.SetDark(false)
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)
	tt.Advance(350 * time.Millisecond)

	adminLightImg := tt.Image()
	saveVisualShotIfRequested(t, shotsDir, "admin-light.png", adminLightImg)

	assertPixelRGBA(t, "Light admin left sidebar", adminLightImg, 20, 420, lightSidebarCol)
	assertPixelRGBA(t, "Light admin main canvas", adminLightImg, 1240, 420, lightCanvasCol)
	lightInsetCount, _, _, _, _ := countExactColorInRect(adminLightImg, 250, 80, 1220, 780, color.RGBA{0xF6, 0xF6, 0xF6, 0xFF})
	if lightInsetCount < 1000 {
		t.Fatalf("Light admin insetGroup (#F6F6F6) pixel count too low: got %d (want >=1000)", lightInsetCount)
	}

	// --- 4. Dark Admin ---
	uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
	tt.SetDark(true)
	tt.Advance(350 * time.Millisecond)

	adminDarkImg := tt.Image()
	saveVisualShotIfRequested(t, shotsDir, "admin-dark.png", adminDarkImg)

	assertPixelRGBA(t, "Dark admin left sidebar", adminDarkImg, 20, 420, darkSidebarCol)
	assertPixelRGBA(t, "Dark admin main canvas", adminDarkImg, 1240, 420, darkCanvasCol)
	darkInsetCount, _, _, _, _ := countExactColorInRect(adminDarkImg, 250, 80, 1220, 780, color.RGBA{0x24, 0x24, 0x24, 0xFF})
	if darkInsetCount < 1000 {
		t.Fatalf("Dark admin insetGroup (#242424) pixel count too low: got %d (want >=1000)", darkInsetCount)
	}

	// --- 5. Reactive hygiene metrics ---
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites (%d): %s", len(ow), fmt.Sprint(ow))
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked (%d): %s", len(ut), fmt.Sprint(ut))
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects (%d): %s", len(se), fmt.Sprint(se))
	}
}
