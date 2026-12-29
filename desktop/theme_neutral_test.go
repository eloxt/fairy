package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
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

			// V5.5 pure monochrome Accent +反色前景 (100% R==G==B) & preserved semantic status colors
			assertExactHex(t, "Light.Accent", l.Accent, "#171717")
			assertExactHex(t, "Light.AccentHover", l.AccentHover, "#2E2E2E")
			assertExactHex(t, "Light.AccentPressed", l.AccentPressed, "#0A0A0A")
			assertExactHex(t, "Light.AccentText", l.AccentText, "#FFFFFF")
			assertExactHex(t, "Light.Success", l.Success, "#169A56")
			assertExactHex(t, "Light.Warning", l.Warning, "#D97706")
			assertExactHex(t, "Light.Danger", l.Danger, "#DC2626")

			assertExactHex(t, "Dark.Accent", d.Accent, "#F2F2F2")
			assertExactHex(t, "Dark.AccentHover", d.AccentHover, "#FFFFFF")
			assertExactHex(t, "Dark.AccentPressed", d.AccentPressed, "#D9D9D9")
			assertExactHex(t, "Dark.AccentText", d.AccentText, "#141414")
			assertExactHex(t, "Dark.Success", d.Success, "#34D399")
			assertExactHex(t, "Dark.Warning", d.Warning, "#FBBF24")
			assertExactHex(t, "Dark.Danger", d.Danger, "#FF6961")

			for aname, acol := range map[string]s.Color{
				"Light.Accent":        l.Accent,
				"Light.AccentHover":   l.AccentHover,
				"Light.AccentPressed": l.AccentPressed,
				"Light.AccentText":    l.AccentText,
				"Dark.Accent":         d.Accent,
				"Dark.AccentHover":    d.AccentHover,
				"Dark.AccentPressed":  d.AccentPressed,
				"Dark.AccentText":     d.AccentText,
			} {
				assertZeroChromaColor(t, aname, acol)
			}
		})
	}

	// 2. Validate every LightDark neutral helper token across theme.go, chat.go, quickchat_panel.go, shimmer.go
	allNeutralPairs := map[string]s.Color{
		"sidebarSurfaceColor":       sidebarSurfaceColor(),
		"inspectorSurfaceColor":     inspectorSurfaceColor(),
		"canvasSurfaceColor":        canvasSurfaceColor(),
		"elevatedSurfaceColor":      elevatedSurfaceColor(),
		"elevatedBorderColor":       elevatedBorderColor(),
		"btnBorderColor":            btnBorderColor(),
		"hoverSurfaceColor":         hoverSurfaceColor(),
		"sidebarHoverColor":         sidebarHoverColor(),
		"sidebarSelectedBg":         sidebarSelectedBg(),
		"assistantBubbleColor":      assistantBubbleColor(),
		"userBubbleBgColor":         userBubbleBgColor(),
		"userBubbleTextColor":       userBubbleTextColor(),
		"inlineCodeBgColor":         inlineCodeBgColor(),
		"codeBlockBgColor":          codeBlockBgColor(),
		"codeBlockBorderColor":      codeBlockBorderColor(),
		"quoteBarColor":             quoteBarColor(),
		"tableBorderColor":          tableBorderColor(),
		"tableHeaderBgColor":        tableHeaderBgColor(),
		"markdownRuleColor":         markdownRuleColor(),
		"idleSendBgColor":           idleSendBgColor(),
		"idleSendIconColor":         idleSendIconColor(),
		"subtleFillColor":           subtleFillColor(),
		"textTertiaryColor":         textTertiaryColor(),
		"sectionHeaderTextColor":    sectionHeaderTextColor(),
		"sectionHeaderHoverColor":   sectionHeaderHoverColor(),
		"compactRailHairline":       compactRailHairlineColor(),
		"ungroupedHairline":         ungroupedHairlineColor(),
		"dragAccentBlueColor":       dragAccentBlueColor(),
		"dragDropTintColor":         dragDropTintColor(),
		"dragSectionTintColor":      dragSectionTintColor(),
		"dragDashedBorderColor":     dragDashedBorderColor(),
		"resizerHoverColor":         resizerHoverColor(),
		"resizerDragBlueColor":      resizerDragBlueColor(),
		"messageSideIconColor":      messageSideIconColor(),
		"diffCommentColor":          syntaxTokenColor(syntax.TokenComment, s.Color{}),
		"insetGroupBgColor":         insetGroupBgColor(),
		"insetGroupBorderColor":     insetGroupBorderColor(),
		"insetRowHoverColor":        insetRowHoverColor(),
		"insetDividerColor":         insetDividerColor(),
		"insetSelectedBgColor":      insetSelectedBgColor(),
		"activeNeutralBadgeBg":      activeNeutralBadgeBgColor(),
		"activeNeutralBadgeText":    activeNeutralBadgeTextColor(),
		"mutedBadgeBgColor":         mutedBadgeBgColor(),
		"mutedBadgeTextColor":       mutedBadgeTextColor(),
		"quickChatCardBg":           quickChatCardBg(),
		"quickChatChipBg":           quickChatChipBg(),
		"quickChatChipHoverBg":      quickChatChipHoverBg(),
		"quickChatBorderColor":      quickChatBorderColor(),
		"quickChatPreviewBg":        quickChatPreviewBg(),
		"chatTopFade.From":          chatTopFadeGradient.From,
		"chatTopFade.To":            chatTopFadeGradient.To,
		"chatBottomFade.From":       chatBottomFadeGradient.From,
		"chatBottomFade.To":         chatBottomFadeGradient.To,
		"md.Link":                   assistantMarkdownTheme.Link,
		"md.Checkbox":               assistantMarkdownTheme.Checkbox,
		"md.CodeBackground":         assistantMarkdownTheme.CodeBackground,
		"md.CodeBlockBackground":    assistantMarkdownTheme.CodeBlockBackground,
		"md.CodeBlockBorder":        assistantMarkdownTheme.CodeBlockBorder,
		"md.QuoteBar":               assistantMarkdownTheme.QuoteBar,
		"md.TableBorder":            assistantMarkdownTheme.TableBorder,
		"md.TableHeader":            assistantMarkdownTheme.TableHeader,
		"md.Rule":                   assistantMarkdownTheme.Rule,
		"promptEditorBg":            promptEditorBgColor(),
		"promptEditorBorder":        promptEditorBorderColor(),
		"promptEditorFocusBorder":   promptEditorFocusBorderColor(),
		"promptChipBg":              promptChipBgColor(),
		"promptChipBorder":          promptChipBorderColor(),
		"promptChipHoverBg":         promptChipHoverBgColor(),
		"promptRangeValidBg":        promptRangeValidBgColor(),
		"promptRangeValidText":      promptRangeValidTextColor(),
	}
	for name, col := range allNeutralPairs {
		assertZeroChromaColor(t, name, col)
	}
	assertLightDarkHex(t, "promptEditorBg", promptEditorBgColor(), "#FFFFFF", "#1B1B1B")
	assertLightDarkHex(t, "promptEditorBorder", promptEditorBorderColor(), "#E5E5E5", "#2E2E2E")
	assertLightDarkHex(t, "promptEditorFocusBorder", promptEditorFocusBorderColor(), "#171717", "#F2F2F2")
	assertLightDarkHex(t, "promptChipBg", promptChipBgColor(), "#FFFFFF", "#2C2C2C")
	assertLightDarkHex(t, "promptChipHoverBg", promptChipHoverBgColor(), "#EBEBEB", "#363636")
	assertLightDarkHex(t, "promptRangeValidText", promptRangeValidTextColor(), "#171717", "#F2F2F2")
	assertLightDarkHex(t, "promptRangeErrorText", promptRangeErrorTextColor(), "#DC2626", "#FF6961")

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
	assertLightDarkHex(t, "userBubbleBgColor", userBubbleBgColor(), "#171717", "#303030")
	assertLightDarkHex(t, "userBubbleTextColor", userBubbleTextColor(), "#FFFFFF", "#F2F2F2")
	assertLightDarkHex(t, "idleSendIconColor", idleSendIconColor(), "#8E8E8E", "#666666")
	assertLightDarkHex(t, "activeNeutralBadgeText", activeNeutralBadgeTextColor(), "#171717", "#F2F2F2")
	assertLightDarkHex(t, "dragAccentBlueColor", dragAccentBlueColor(), "#171717", "#F2F2F2")
	assertLightDarkHex(t, "resizerDragBlueColor", resizerDragBlueColor(), "#171717", "#F2F2F2")
	assertLightDarkHex(t, "md.Link", assistantMarkdownTheme.Link, "#171717", "#F2F2F2")
	assertLightDarkHex(t, "md.Checkbox", assistantMarkdownTheme.Checkbox, "#171717", "#525252")
	if !assistantMarkdownTheme.LinkUnderline {
		t.Errorf("assistantMarkdownTheme.LinkUnderline must be true so monochrome links stand out from body text")
	}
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

			// OS Accent (#007AFF) MUST NOT override V5.5 monochrome Accent or pure neutral Selection/Focus.
			assertExactRGBA(t, "Light.Selection", l.Selection, s.RGBA(0, 0, 0, 0.12))
			assertExactRGBA(t, "Light.Focus", l.Focus, s.RGBA(0, 0, 0, 0.22))
			assertExactHex(t, "Light.Accent", l.Accent, "#171717")
			assertExactHex(t, "Light.AccentHover", l.AccentHover, "#2E2E2E")
			assertExactHex(t, "Light.AccentPressed", l.AccentPressed, "#0A0A0A")
			assertExactHex(t, "Light.AccentText", l.AccentText, "#FFFFFF")
			assertZeroChromaColor(t, "Light.Selection", l.Selection)
			assertZeroChromaColor(t, "Light.Focus", l.Focus)

			assertExactRGBA(t, "Dark.Selection", d.Selection, s.RGBA(255, 255, 255, 0.18))
			assertExactRGBA(t, "Dark.Focus", d.Focus, s.RGBA(255, 255, 255, 0.28))
			assertExactHex(t, "Dark.Accent", d.Accent, "#F2F2F2")
			assertExactHex(t, "Dark.AccentHover", d.AccentHover, "#FFFFFF")
			assertExactHex(t, "Dark.AccentPressed", d.AccentPressed, "#D9D9D9")
			assertExactHex(t, "Dark.AccentText", d.AccentText, "#141414")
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
			assertExactHex(t, "LightHC.Accent", lHC.Accent, "#171717")
			assertExactHex(t, "LightHC.AccentText", lHC.AccentText, "#FFFFFF")
			assertExactHex(t, "DarkHC.Accent", dHC.Accent, "#F2F2F2")
			assertExactHex(t, "DarkHC.AccentText", dHC.AccentText, "#141414")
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
	assertExactHex(t, "QuickChat.Light.Accent", lt.Accent, "#171717")
	assertExactHex(t, "QuickChat.Light.AccentText", lt.AccentText, "#FFFFFF")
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
	assertExactHex(t, "QuickChat.Dark.Accent", dt.Accent, "#F2F2F2")
	assertExactHex(t, "QuickChat.Dark.AccentText", dt.AccentText, "#141414")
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

func relativeLuminance(c s.Color) float64 {
	lin := func(ch uint8) float64 {
		v := float64(ch) / 255.0
		if v <= 0.03928 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

func contrastRatio(a, b s.Color) float64 {
	la, lb := relativeLuminance(a), relativeLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// TestV55MonochromeSwitch_LightDarkContrastAndPixels locks the fairySwitch custom monochrome switch:
// Light: OFF #D4D4D4/#FFFFFF, ON #171717/#FFFFFF (>17:1)
// Dark:  OFF #3A3A3A/#D4D4D4, ON #F2F2F2/#141414 (>16:1 — solving mygo ui.Switch white-on-white bug).
func TestV55MonochromeSwitch_LightDarkContrastAndPixels(t *testing.T) {
	lOffTrack, lOffKnob := fairySwitchColors(false, false)
	lOnTrack, lOnKnob := fairySwitchColors(false, true)
	dOffTrack, dOffKnob := fairySwitchColors(true, false)
	dOnTrack, dOnKnob := fairySwitchColors(true, true)

	assertExactHex(t, "switch.LightOffTrack", lOffTrack, "#D4D4D4")
	assertExactHex(t, "switch.LightOffKnob", lOffKnob, "#FFFFFF")
	assertExactHex(t, "switch.LightOnTrack", lOnTrack, "#171717")
	assertExactHex(t, "switch.LightOnKnob", lOnKnob, "#FFFFFF")
	assertExactHex(t, "switch.DarkOffTrack", dOffTrack, "#3A3A3A")
	assertExactHex(t, "switch.DarkOffKnob", dOffKnob, "#D4D4D4")
	assertExactHex(t, "switch.DarkOnTrack", dOnTrack, "#F2F2F2")
	assertExactHex(t, "switch.DarkOnKnob", dOnKnob, "#141414")

	if cr := contrastRatio(lOnTrack, lOnKnob); cr < 15.0 {
		t.Fatalf("Light ON switch track/knob contrast too low: %.2f (want >=15:1)", cr)
	}
	if cr := contrastRatio(dOnTrack, dOnKnob); cr < 15.0 {
		t.Fatalf("Dark ON switch track/knob contrast too low: %.2f (want >=15:1)", cr)
	}

	// Render ON & OFF switches headlessly in Dark mode and verify actual #F2F2F2 track + #141414 knob pixels
	onSig := ui.NewSignal(true)
	offSig := ui.NewSignal(false)
	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
		}
		ui.Row().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Background(s.Hex("#1C1C1C")),
			s.Padding(20),
			s.Gap(24),
			s.Align(s.Center),
		).Children(func() {
			fairySwitch(onSig, "").Label("测试开启开关")
			fairySwitch(offSig, "").Label("测试关闭开关")
		})
	}, 200, 80)
	tt.SetDark(true)
	tt.Advance(250 * time.Millisecond)

	img := tt.Image()
	onTrackPx, _, _, _, _ := countExactColorInRect(img, 16, 16, 68, 64, color.RGBA{0xF2, 0xF2, 0xF2, 0xFF})
	onKnobPx, _, _, _, _ := countExactColorInRect(img, 16, 16, 68, 64, color.RGBA{0x14, 0x14, 0x14, 0xFF})
	if onTrackPx < 40 || onKnobPx < 40 {
		t.Fatalf("Dark ON fairySwitch must render #F2F2F2 track and #141414 dark knob, got trackPx=%d knobPx=%d", onTrackPx, onKnobPx)
	}
	offTrackPx, _, _, _, _ := countExactColorInRect(img, 70, 16, 130, 64, color.RGBA{0x3A, 0x3A, 0x3A, 0xFF})
	offKnobPx, _, _, _, _ := countExactColorInRect(img, 70, 16, 130, 64, color.RGBA{0xD4, 0xD4, 0xD4, 0xFF})
	if offTrackPx < 40 || offKnobPx < 40 {
		t.Fatalf("Dark OFF fairySwitch must render #3A3A3A track and #D4D4D4 knob, got trackPx=%d knobPx=%d", offTrackPx, offKnobPx)
	}
}

// TestV55MonochromeUserBubbleAndSendBtn_DecoupledFromBotColor verifies:
// 1. Even when chatting with a coral/emerald custom Bot, user bubbles and send buttons stay pure monochrome
//    (Light #171717/#FFFFFF, Dark #303030/#F2F2F2 user bubble & #F2F2F2/#141414 send button).
// 2. When FAIRY_V55_SHOTS_DIR is set, exports all 4 high-resolution V5.5 verification screenshots:
//    01-chat-light.png, 02-chat-dark.png, 03-chat-hover-no-time.png, 04-controls-dark.png.
func TestV55MonochromeUserBubbleAndSendBtn_DecoupledFromBotColor(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	nowLocal := time.Now().In(time.Local)
	tBase := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 10, 15, 0, 0, time.Local).UTC()
	tPlus12m := tBase.Add(12 * time.Minute)

	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID:       "u-v55",
		Email:    "owner@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleAdmin,
		Status:   protocol.UserStatusActive,
	})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{
		{
			ID:                 "bot-fairy",
			UserID:             "u-v55",
			Name:               "Fairy",
			AvatarIcon:         protocol.DefaultBotAvatarIcon,
			AvatarColor:        protocol.DefaultBotAvatarColor, // graphite
			IsDefault:          true,
			IsPinned:           true,
			LastMessagePreview: "已完成 V5.5 黑白灰视觉升级检查",
			LastMessageAt:      &tPlus12m,
		},
		{
			ID:                 "bot-coral",
			UserID:             "u-v55",
			Name:               "设计评审助手",
			AvatarIcon:         "feather",
			AvatarColor:        "coral",
			LastMessagePreview: "用户气泡与发送钮应保持黑白灰",
			LastMessageAt:      &tPlus12m,
		},
		{
			ID:                 "bot-emerald",
			UserID:             "u-v55",
			Name:               "运维巡检助手",
			AvatarIcon:         "terminal",
			AvatarColor:        "emerald",
			LastMessagePreview: "服务健康状态正常",
			LastMessageAt:      &tBase,
		},
	})
	sh.App.SetSelectedBotID("bot-coral")
	sh.App.Messages.Set([]protocol.MessageDTO{
		{
			ID:        "v55-u1",
			BotID:     "bot-coral",
			Seq:       1,
			Role:      protocol.MessageRoleUser,
			Content:   "切换到珊瑚红头像的自建助手后，用户消息气泡和发送按钮是否仍为纯黑白灰？",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: tBase,
		},
		{
			ID:        "v55-a1",
			BotID:     "bot-coral",
			Seq:       2,
			Role:      protocol.MessageRoleAssistant,
			Content:   "是的，**V5.5 黑白灰规范** 已将用户气泡与发送钮彻底解耦 Bot `color_id`，仅保留头像可选色；点击 [查看设计规范](https://example.com) 验证带下划线的黑白灰链接。",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: tPlus12m,
		},
	})
	sh.App.ComposerText.Set("继续验证黑白灰发送按钮")
	sh.InspectorOpen.Set(false)
	sh.ActiveRoute.Set(RouteChat)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})

	shotsDir := os.Getenv("FAIRY_V55_SHOTS_DIR")

	// 1. Light mode with coral custom bot: user bubble MUST be #171717 (ZERO coral #E53945 bleed!)
	uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	tt.SetDark(false)
	tt.Advance(350 * time.Millisecond)

	lightImg := tt.Image()
	saveVisualShotIfRequested(t, shotsDir, "01-chat-light.png", lightImg)

	lightUserBubblePx, _, _, _, _ := countExactColorInRect(lightImg, 450, 70, 1240, 680, color.RGBA{0x17, 0x17, 0x17, 0xFF})
	if lightUserBubblePx < 3000 {
		t.Fatalf("Light user bubble (#171717) pixel count too low on coral bot: got %d (want >=3000)", lightUserBubblePx)
	}
	coralBleedPx, _, _, _, _ := countExactColorInRect(lightImg, 450, 70, 1240, 790, color.RGBA{0xE5, 0x39, 0x45, 0xFF})
	if coralBleedPx > 0 {
		t.Fatalf("Light chat canvas/user-bubble/send-button leaked coral (#E53945) pixels: got %d", coralBleedPx)
	}
	emeraldBleedPx, _, _, _, _ := countExactColorInRect(lightImg, 450, 70, 1240, 790, color.RGBA{0x16, 0x9A, 0x56, 0xFF})
	if emeraldBleedPx > 0 {
		t.Fatalf("Light chat canvas leaked legacy brand emerald (#169A56) pixels: got %d", emeraldBleedPx)
	}

	// Verify active monochrome send button pixel (#171717) in composer area
	if sendRect, ok := tt.Find("发送"); ok {
		sendPx, _, _, _, _ := countExactColorInRect(lightImg, int(sendRect.X), int(sendRect.Y), int(sendRect.X+sendRect.W), int(sendRect.Y+sendRect.H), color.RGBA{0x17, 0x17, 0x17, 0xFF})
		if sendPx < 200 {
			t.Fatalf("Light active send button must be monochrome #171717, got %d px", sendPx)
		}
	} else {
		t.Fatalf("expected active 发送 button in Light chat")
	}

	// 2. Hover state screenshot + assertion (Part B: zero hover timestamp / zero exact tooltip)
	userMsgText := "切换到珊瑚红头像的自建助手后，用户消息气泡和发送按钮是否仍为纯黑白灰？"
	msgRect, ok := tt.Find(userMsgText)
	if !ok {
		t.Fatalf("expected user message bubble %q to be findable in Light chat, texts=%v", userMsgText, tt.Texts())
	}
	tt.MoveTo(ui.Point{X: msgRect.X + msgRect.W/2, Y: msgRect.Y + msgRect.H/2})
	tt.Advance(900 * time.Millisecond)
	hoverImg := tt.Image()
	saveVisualShotIfRequested(t, shotsDir, "03-chat-hover-no-time.png", hoverImg)
	exactYear := fmt.Sprintf("%d年", nowLocal.Year())
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, exactYear) {
			t.Fatalf("hovered message unexpectedly rendered exact-time tooltip: %q", txt)
		}
		if txt == "10:15" || txt == "10:27" {
			t.Fatalf("hovered message unexpectedly rendered side hover timestamp: %q", txt)
		}
	}
	// Move cursor away before Dark mode screenshot
	tt.MoveTo(ui.Point{X: 10, Y: 10})
	tt.Advance(100 * time.Millisecond)

	// 3. Dark mode with coral custom bot: user bubble MUST be #303030, assistant #222222, send btn #F2F2F2
	uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
	tt.SetDark(true)
	tt.Advance(350 * time.Millisecond)

	darkImg := tt.Image()
	saveVisualShotIfRequested(t, shotsDir, "02-chat-dark.png", darkImg)

	darkUserBubblePx, _, _, _, _ := countExactColorInRect(darkImg, 450, 70, 1240, 680, color.RGBA{0x30, 0x30, 0x30, 0xFF})
	if darkUserBubblePx < 3000 {
		t.Fatalf("Dark user bubble (#303030) pixel count too low on coral bot: got %d (want >=3000)", darkUserBubblePx)
	}
	darkCoralBleedPx, _, _, _, _ := countExactColorInRect(darkImg, 450, 70, 1240, 790, color.RGBA{0xD1, 0x32, 0x3E, 0xFF})
	if darkCoralBleedPx > 0 {
		t.Fatalf("Dark chat canvas/user-bubble/send-button leaked coral (#D1323E) pixels: got %d", darkCoralBleedPx)
	}
	if sendRect, ok := tt.Find("发送"); ok {
		sendPx, _, _, _, _ := countExactColorInRect(darkImg, int(sendRect.X), int(sendRect.Y), int(sendRect.X+sendRect.W), int(sendRect.Y+sendRect.H), color.RGBA{0xF2, 0xF2, 0xF2, 0xFF})
		if sendPx < 200 {
			t.Fatalf("Dark active send button must be monochrome #F2F2F2, got %d px", sendPx)
		}
	}

	// 4. Optional Dark Controls Overview screenshot (fairySwitch ON/OFF, radio/checkbox, primary 允许执行 btn,
	//    activeNeutralBadge, restrained semantic green online dot & copy-success checkmark)
	if shotsDir != "" {
		swOn := ui.NewSignal(true)
		swOff := ui.NewSignal(false)
		chkOn := ui.NewSignal(true)
		var ctrlCtx *ui.Context
		ctrlTT := ui.NewTester(func() {
			if ctrlCtx == nil {
				ctrlCtx = ui.Current()
				ctrlCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
			}
			ui.Column().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Background(canvasSurfaceColor()),
				s.Padding(28),
				s.Gap(18),
			).Children(func() {
				ui.Text("Fairy V5.5 深色模式黑白灰控件总览").Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				insetGroup(func() {
					ui.Row().Style(s.Width(s.Fill), s.Padding(14, 16), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Text("开关开启态（#F2F2F2 亮轨 + #141414 深炭圆钮）").Style(s.FontSize(13), s.TextColor(s.Palette.Text))
						fairySwitch(swOn, "").Label("开启开关")
					})
					insetGroupDivider()
					ui.Row().Style(s.Width(s.Fill), s.Padding(14, 16), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Text("开关关闭态（#3A3A3A 暗轨 + #D4D4D4 浅灰圆钮）").Style(s.FontSize(13), s.TextColor(s.Palette.Text))
						fairySwitch(swOff, "").Label("关闭开关")
					})
					insetGroupDivider()
					ui.Row().Style(s.Width(s.Fill), s.Padding(14, 16), s.Align(s.Center), s.Gap(16)).Children(func() {
						ui.Checkbox(chkOn, "本轮同类不再询问（#F2F2F2 底 + #141414 勾）")
						ui.Box().Style(
							s.Size(16), s.Radius(999), s.Background(s.Palette.Accent),
							s.Align(s.Center), s.Justify(s.Center),
						).Children(func() {
							ui.Box().Style(s.Size(6), s.Radius(999), s.Background(s.Palette.AccentText))
						})
						ui.Text("单选选中态").Style(s.FontSize(13), s.TextColor(s.Palette.Text))
					})
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(10), s.Wrap(true)).Children(func() {
					primaryActionBtn(sh, "允许执行", false, func() {})
					ghostActionBtn(sh, "拒绝", func() {})
					dangerSolidBtn(sh, "删除助手", false, func() {})
					statusPill("使用中", activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
					statusPill("已启用", activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
					statusPill("仅只读", mutedBadgeTextColor(), mutedBadgeBgColor())
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(14)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						statusDot(s.Palette.Success)
						ui.Text("在线状态绿点（语义白名单）").Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
					})
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Icon(svgCheck).Style(s.Size(14), s.TextColor(s.Palette.Success))
						ui.Text("复制成功绿勾（绑定 Success）").Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
					})
				})
			})
		}, 760, 380)
		ctrlTT.SetDark(true)
		ctrlTT.Advance(250 * time.Millisecond)
		saveVisualShotIfRequested(t, shotsDir, "04-controls-dark.png", ctrlTT.Image())
	}
}

// TestV55StaticGuards_ZeroUiSwitchZeroEmeraldSolidBtnAndCopySuccess enforces V5.5 architectural locks
// across all non-test desktop/*.go files so legacy brand emerald or broken ui.Switch can never regress.
func TestV55StaticGuards_ZeroUiSwitchZeroEmeraldSolidBtnAndCopySuccess(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir desktop: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		raw, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		src := string(raw)
		if strings.Contains(src, "ui.Switch(") {
			t.Errorf("%s contains forbidden ui.Switch( (must use fairySwitch for Dark ON contrast)", e.Name())
		}
		if strings.Contains(src, "emeraldSolidBtn") {
			t.Errorf("%s contains forbidden emeraldSolidBtn (must use monochrome primaryActionBtn)", e.Name())
		}
		for _, legacyFn := range []string{"botBubbleColor(", "botBubbleTextColor(", "botAccentColor("} {
			if strings.Contains(src, legacyFn) {
				t.Errorf("%s contains forbidden %s (bot color_id must only apply to avatars)", e.Name(), legacyFn)
			}
		}
		if e.Name() == "chat.go" {
			if !strings.Contains(src, "ui.Icon(svgCheck).Style(s.Size(15), s.TextColor(s.Palette.Success))") {
				t.Errorf("chat.go copy-success checkmark must bind s.Palette.Success (not s.Palette.Accent)")
			}
			if strings.Contains(src, "formatFullMinuteTooltip") || strings.Contains(src, "formatHoverMinuteTime") {
				t.Errorf("chat.go must not contain hover timestamp or exact-time tooltip calls (V5.5 Item 129)")
			}
		}
	}

	// Verify AttachmentStorageStatusBadge uses neutral "active" / "muted" tones (no legacy "emerald")
	if lbl, tone := model.AttachmentStorageStatusBadge(&protocol.AttachmentStorageConfigDTO{Driver: protocol.AttachmentStorageDriverLocal}); lbl != "使用中 · 本地磁盘" || tone != "active" {
		t.Errorf("local attachment badge = (%q, %q), want (使用中 · 本地磁盘, active)", lbl, tone)
	}
	if lbl, tone := model.AttachmentStorageStatusBadge(&protocol.AttachmentStorageConfigDTO{Driver: protocol.AttachmentStorageDriverS3}); lbl != "使用中 · 对象存储" || tone != "active" {
		t.Errorf("s3 attachment badge = (%q, %q), want (使用中 · 对象存储, active)", lbl, tone)
	}
	if lbl, tone := model.AttachmentStorageStatusBadge(&protocol.AttachmentStorageConfigDTO{Source: protocol.AttachmentStorageSourceEnvDefault}); lbl != "环境变量默认" || tone != "muted" {
		t.Errorf("env default attachment badge = (%q, %q), want (环境变量默认, muted)", lbl, tone)
	}
}

// TestV55MarkdownTaskListCheckbox_DarkModeContrastAndPixels prevents the Dark-mode GFM task list
// regression where MyGo's default Checkbox=Palette.Accent (#F2F2F2) renders a hardcoded #FFFFFF
// checkmark nearly invisible (1.12:1). With assistantMarkdownTheme.Checkbox = LightDark(#171717, #525252),
// the checked box renders #525252 in Dark (#171717 in Light) with a high-contrast bright white checkmark.
func TestV55MarkdownTaskListCheckbox_DarkModeContrastAndPixels(t *testing.T) {
	const gfmTask = "- [x] 已完成任务\n- [ ] 待办任务"

	for _, tc := range []struct {
		name      string
		dark      bool
		themeFn   func(ui.Preferences) *ui.Theme
		boxColor  color.RGBA
		forbidBg  color.RGBA
	}{
		{
			name:     "Dark",
			dark:     true,
			themeFn:  buildMacDarkTheme,
			boxColor: color.RGBA{0x52, 0x52, 0x52, 0xFF},
			forbidBg: color.RGBA{0xF2, 0xF2, 0xF2, 0xFF},
		},
		{
			name:     "Light",
			dark:     false,
			themeFn:  buildMacLightTheme,
			boxColor: color.RGBA{0x17, 0x17, 0x17, 0xFF},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					uiCtx.SetTheme(tc.themeFn(ui.Preferences{}))
				}
				ui.Column().Style(
					s.Width(s.Fill),
					s.Height(s.Fill),
					s.Background(canvasSurfaceColor()),
					s.Padding(20),
				).Children(func() {
					ui.Box().Style(
						s.Width(320),
						s.Background(assistantBubbleColor()),
						s.Radius(14),
						s.Padding(12, 16),
					).Children(func() {
						markdown.View(gfmTask, &markdown.Options{Theme: assistantMarkdownTheme})
					})
				})
			}, 400, 180)
			tt.SetDark(tc.dark)
			tt.Advance(150 * time.Millisecond)

			img := tt.Image()
			// Locate the checked checkbox rectangle in the left gutter of the assistant bubble (x in [20, 80]).
			boxPx, minX, minY, maxX, maxY := countExactColorInRect(img, 20, 20, 80, 120, tc.boxColor)
			if boxPx < 60 {
				t.Fatalf("%s GFM checked checkbox (%02X%02X%02X) pixel count too low: got %d (want >=60)",
					tc.name, tc.boxColor.R, tc.boxColor.G, tc.boxColor.B, boxPx)
			}

			// Verify crisp bright white checkmark pixels exist INSIDE the checked box bounding rect
			whiteCheckPx := 0
			for y := minY; y <= maxY; y++ {
				for x := minX; x <= maxX; x++ {
					px := img.RGBAAt(x, y)
					if px.R >= 235 && px.G >= 235 && px.B >= 235 && px.R == px.G && px.G == px.B {
						whiteCheckPx++
					}
				}
			}
			if whiteCheckPx < 8 {
				t.Fatalf("%s GFM checked checkbox (%d,%d)-(%d,%d) missing high-contrast white checkmark pixels: got %d (want >=8)",
					tc.name, minX, minY, maxX, maxY, whiteCheckPx)
			}

			// In Dark mode, strictly forbid #F2F2F2 checkbox background regression in the checkbox gutter
			if tc.forbidBg.A != 0 {
				badPx, _, _, _, _ := countExactColorInRect(img, minX, minY, maxX+1, maxY+1, tc.forbidBg)
				if badPx > 20 {
					t.Fatalf("Dark GFM checkbox regressed to #F2F2F2 Accent background (%d px inside box)", badPx)
				}
			}
		})
	}
}
