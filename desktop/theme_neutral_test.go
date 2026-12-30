package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io/fs"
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

func assertAppleNeutralColor(t *testing.T, name string, c s.Color) {
	t.Helper()
	if !c.IsSet() {
		t.Fatalf("neutral color %s is unset", name)
	}
	if light, dark, ok := c.Pair(); ok {
		assertAppleNeutralColor(t, name+".Light", light)
		assertAppleNeutralColor(t, name+".Dark", dark)
		return
	}
	diffGR := int(c.G) - int(c.R)
	if diffGR < 0 {
		diffGR = -diffGR
	}
	diffBR := int(c.B) - int(c.R)
	if diffGR > 1 || diffBR < 0 || diffBR > 3 {
		t.Errorf("neutral color %s exceeds Apple cool-neutral budget (|G-R|<=1, 0<=B-R<=3): RGBA(%d,%d,%d,%d) (#%02X%02X%02X)",
			name, c.R, c.G, c.B, c.A, c.R, c.G, c.B)
	}
}

func assertLightDarkRGBA(t *testing.T, name string, c s.Color, wantLight, wantDark s.Color) {
	t.Helper()
	l, d, ok := c.Pair()
	if !ok {
		t.Fatalf("color %s is not a LightDark pair", name)
	}
	assertExactRGBA(t, name+".Light", l, wantLight)
	assertExactRGBA(t, name+".Dark", d, wantDark)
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
		if wantLight == wantDark {
			assertExactHex(t, name, c, wantLight)
			return
		}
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

			// All neutral slots must satisfy calibrated Apple cool-neutral budget (|G-R| <= 1, 0 <= B-R <= 3)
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
				assertAppleNeutralColor(t, name, col)
			}

			// Exact V6.0 locked values
			assertExactHex(t, "Light.Background", l.Background, "#FFFFFF")
			assertExactHex(t, "Light.Surface", l.Surface, "#F3F3F5")
			assertExactRGBA(t, "Light.SurfaceHover", l.SurfaceHover, s.RGBA(0, 0, 0, 0.055))
			assertExactRGBA(t, "Light.SurfacePressed", l.SurfacePressed, s.RGBA(0, 0, 0, 0.14))
			assertExactRGBA(t, "Light.Border", l.Border, s.RGBA(0, 0, 0, 0.07))
			assertExactRGBA(t, "Light.BorderStrong", l.BorderStrong, s.RGBA(0, 0, 0, 0.11))
			assertExactHex(t, "Light.Text", l.Text, "#171717")
			assertExactHex(t, "Light.TextMuted", l.TextMuted, "#6B6B6B")
			assertExactHex(t, "Light.InactiveAccent", l.InactiveAccent, "#8E8E8E")

			assertExactHex(t, "Dark.Background", d.Background, "#141414")
			assertExactHex(t, "Dark.Surface", d.Surface, "#0F0F10")
			assertExactRGBA(t, "Dark.SurfaceHover", d.SurfaceHover, s.RGBA(255, 255, 255, 0.065))
			assertExactRGBA(t, "Dark.SurfacePressed", d.SurfacePressed, s.RGBA(255, 255, 255, 0.16))
			assertExactRGBA(t, "Dark.Border", d.Border, s.RGBA(255, 255, 255, 0.07))
			assertExactRGBA(t, "Dark.BorderStrong", d.BorderStrong, s.RGBA(255, 255, 255, 0.11))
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
				assertAppleNeutralColor(t, aname, acol)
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
		"hairlineSubtleColor":       hairlineSubtleColor(),
		"hairlineDefaultColor":      hairlineDefaultColor(),
		"hairlineStrongColor":       hairlineStrongColor(),
		"pressedSurfaceColor":       pressedSurfaceColor(),
		"inspectorSegmentedTrackBg": inspectorSegmentedTrackBgColor(),
		"inspectorSegmentedThumbBg": inspectorSegmentedThumbBgColor(),
	}
	for name, col := range allNeutralPairs {
		assertAppleNeutralColor(t, name, col)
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
	assertAppleNeutralColor(t, "shimmer.LightBase", lBase)
	assertAppleNeutralColor(t, "shimmer.LightShine", lShine)
	assertAppleNeutralColor(t, "shimmer.DarkBase", dBase)
	assertAppleNeutralColor(t, "shimmer.DarkShine", dShine)
	assertExactHex(t, "shimmer.LightBase", lBase, "#999999")
	assertExactHex(t, "shimmer.LightShine", lShine, "#404040")
	assertExactHex(t, "shimmer.DarkBase", dBase, "#737373")
	assertExactHex(t, "shimmer.DarkShine", dShine, "#E5E5E5")

	// 3. Exact V6.0 Apple cool-neutral surface & translucent ink locks
	assertLightDarkHex(t, "sidebarSurfaceColor", sidebarSurfaceColor(), "#F3F3F5", "#0F0F10")
	assertLightDarkHex(t, "assistantBubbleColor", assistantBubbleColor(), "#F3F3F5", "#202023")
	assertLightDarkHex(t, "userBubbleBgColor", userBubbleBgColor(), "#171717", "#303030")
	assertLightDarkHex(t, "userBubbleTextColor", userBubbleTextColor(), "#FFFFFF", "#F2F2F2")
	assertLightDarkHex(t, "idleSendIconColor", idleSendIconColor(), "#8E8E8E", "#666666")
	assertLightDarkHex(t, "activeNeutralBadgeText", activeNeutralBadgeTextColor(), "#171717", "#F2F2F2")
	assertLightDarkHex(t, "dragAccentBlueColor", dragAccentBlueColor(), "#171717", "#F2F2F2")
	assertLightDarkRGBA(t, "resizerDragBlueColor", resizerDragBlueColor(), s.RGBA(0, 0, 0, 0.34), s.RGBA(255, 255, 255, 0.38))
	assertLightDarkHex(t, "md.Link", assistantMarkdownTheme.Link, "#171717", "#F2F2F2")
	assertLightDarkHex(t, "md.Checkbox", assistantMarkdownTheme.Checkbox, "#171717", "#525252")
	if !assistantMarkdownTheme.LinkUnderline {
		t.Errorf("assistantMarkdownTheme.LinkUnderline must be true so monochrome links stand out from body text")
	}
	assertLightDarkHex(t, "inspectorSurfaceColor", inspectorSurfaceColor(), "#F5F5F7", "#161617")
	assertLightDarkHex(t, "canvasSurfaceColor", canvasSurfaceColor(), "#FFFFFF", "#141414")
	assertLightDarkHex(t, "elevatedSurfaceColor", elevatedSurfaceColor(), "#FFFFFF", "#1F1F21")
	assertLightDarkHex(t, "inspectorSegmentedThumbBgColor", inspectorSegmentedThumbBgColor(), "#FFFFFF", "#2C2C2F")
	assertLightDarkRGBA(t, "inspectorSegmentedTrackBgColor", inspectorSegmentedTrackBgColor(), s.RGBA(0, 0, 0, 0.06), s.RGBA(255, 255, 255, 0.07))
	assertLightDarkRGBA(t, "hairlineSubtleColor", hairlineSubtleColor(), s.RGBA(0, 0, 0, 0.07), s.RGBA(255, 255, 255, 0.07))
	assertLightDarkRGBA(t, "elevatedBorderColor", elevatedBorderColor(), s.RGBA(0, 0, 0, 0.11), s.RGBA(255, 255, 255, 0.11))
	assertLightDarkRGBA(t, "btnBorderColor", btnBorderColor(), s.RGBA(0, 0, 0, 0.11), s.RGBA(255, 255, 255, 0.11))
	assertLightDarkRGBA(t, "hoverSurfaceColor", hoverSurfaceColor(), s.RGBA(0, 0, 0, 0.055), s.RGBA(255, 255, 255, 0.065))
	assertLightDarkRGBA(t, "sidebarSelectedBg", sidebarSelectedBg(), s.RGBA(0, 0, 0, 0.075), s.RGBA(255, 255, 255, 0.095))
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
	assertLightDarkRGBA(t, "resizerHoverColor", resizerHoverColor(), s.RGBA(0, 0, 0, 0.20), s.RGBA(255, 255, 255, 0.22))
	assertLightDarkHex(t, "messageSideIconColor", messageSideIconColor(), "#8E8E8E", "#808080")
	assertLightDarkHex(t, "diffCommentColor", syntaxTokenColor(syntax.TokenComment, s.Color{}), "#737373", "#9E9E9E")
	assertLightDarkHex(t, "insetGroupBgColor", insetGroupBgColor(), "#FFFFFF", "#1F1F21")
	assertLightDarkRGBA(t, "insetSelectedBgColor", insetSelectedBgColor(), s.RGBA(0, 0, 0, 0.075), s.RGBA(255, 255, 255, 0.095))
	assertLightDarkHex(t, "mutedBadgeTextColor", mutedBadgeTextColor(), "#555555", "#A8A8A8")
	assertLightDarkHex(t, "quickChatCardBg", quickChatCardBg(), "#FFFFFF", "#1F1F21")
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
		name         string
		buildLight   func(ui.Preferences) *ui.Theme
		buildDark    func(ui.Preferences) *ui.Theme
		baseFontSize float32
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
			assertAppleNeutralColor(t, "Light.Selection", l.Selection)
			assertAppleNeutralColor(t, "Light.Focus", l.Focus)

			assertExactRGBA(t, "Dark.Selection", d.Selection, s.RGBA(255, 255, 255, 0.18))
			assertExactRGBA(t, "Dark.Focus", d.Focus, s.RGBA(255, 255, 255, 0.28))
			assertExactHex(t, "Dark.Accent", d.Accent, "#F2F2F2")
			assertExactHex(t, "Dark.AccentHover", d.AccentHover, "#FFFFFF")
			assertExactHex(t, "Dark.AccentPressed", d.AccentPressed, "#D9D9D9")
			assertExactHex(t, "Dark.AccentText", d.AccentText, "#141414")
			assertAppleNeutralColor(t, "Dark.Selection", d.Selection)
			assertAppleNeutralColor(t, "Dark.Focus", d.Focus)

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
			assertAppleNeutralColor(t, "LightHC.Selection", lHC.Selection)
			assertAppleNeutralColor(t, "DarkHC.Selection", dHC.Selection)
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
	assertExactHex(t, "QuickChat.Light.Surface", lt.Surface, "#F3F3F5")
	assertExactHex(t, "QuickChat.Light.Background", lt.Background, "#FFFFFF")
	assertExactRGBA(t, "QuickChat.Light.Selection", lt.Selection, s.RGBA(0, 0, 0, 0.12))
	assertExactRGBA(t, "QuickChat.Light.Focus", lt.Focus, s.RGBA(0, 0, 0, 0.22))
	assertAppleNeutralColor(t, "QuickChat.Light.Selection", lt.Selection)
	assertAppleNeutralColor(t, "QuickChat.Light.Focus", lt.Focus)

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
	assertExactHex(t, "QuickChat.Dark.Surface", dt.Surface, "#0F0F10")
	assertExactHex(t, "QuickChat.Dark.Background", dt.Background, "#141414")
	assertExactRGBA(t, "QuickChat.Dark.Selection", dt.Selection, s.RGBA(255, 255, 255, 0.18))
	assertExactRGBA(t, "QuickChat.Dark.Focus", dt.Focus, s.RGBA(255, 255, 255, 0.28))
	assertAppleNeutralColor(t, "QuickChat.Dark.Selection", dt.Selection)
	assertAppleNeutralColor(t, "QuickChat.Dark.Focus", dt.Focus)

	// 3. Auto mode follows system dark/light toggle
	_ = sh.App.SetAppearance("auto")
	tt.SetDark(false)
	tt.Frame()
	if uiCtx.Theme().Dark {
		t.Fatalf("expected Auto+Light to resolve Light theme")
	}
	assertExactHex(t, "QuickChat.AutoLight.Surface", uiCtx.Theme().Surface, "#F3F3F5")

	tt.SetDark(true)
	tt.Frame()
	if !uiCtx.Theme().Dark {
		t.Fatalf("expected Auto+Dark to resolve Dark theme")
	}
	assertExactHex(t, "QuickChat.AutoDark.Surface", uiCtx.Theme().Surface, "#0F0F10")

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

	lightSidebarCol := color.RGBA{0xF3, 0xF3, 0xF5, 0xFF}
	lightCanvasCol := color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}
	lightBubbleCol := color.RGBA{0xF3, 0xF3, 0xF5, 0xFF}
	lightCodeBlockCol := color.RGBA{0xFA, 0xFA, 0xFA, 0xFF}
	lightInspectorCol := color.RGBA{0xF5, 0xF5, 0xF7, 0xFF}

	assertPixelRGBA(t, "Light chat left sidebar", chatLightImg, 20, 420, lightSidebarCol)
	assertPixelRGBA(t, "Light chat center canvas", chatLightImg, 275, 420, lightCanvasCol)
	assertPixelRGBA(t, "Light chat right inspector", chatLightImg, 1260, 760, lightInspectorCol)

	bubblePxCount, bx0, by0, bx1, by1 := countExactColorInRect(chatLightImg, 270, 70, 960, 730, lightBubbleCol)
	if bubblePxCount < 2000 {
		t.Fatalf("Light chat assistant bubble (#F3F3F5) pixel count too low: got %d (want >=2000)", bubblePxCount)
	}
	codePxCount, _, _, _, _ := countExactColorInRect(chatLightImg, bx0, by0, bx1+1, by1+1, lightCodeBlockCol)
	if codePxCount < 1000 {
		t.Fatalf("Light chat fenced code block (#FAFAFA) inside assistant bubble [%d,%d..%d,%d] pixel count too low: got %d (want >=1000)",
			bx0, by0, bx1, by1, codePxCount)
	}
	t.Logf("Light chat verified: bubble(#F3F3F5)=%dpx in [%d,%d..%d,%d], codeBlock(#FAFAFA)=%dpx",
		bubblePxCount, bx0, by0, bx1, by1, codePxCount)

	// --- 2. Dark Chat ---
	uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
	tt.SetDark(true)
	tt.Advance(350 * time.Millisecond)

	chatDarkImg := tt.Image()
	saveVisualShotIfRequested(t, shotsDir, "chat-dark.png", chatDarkImg)

	darkSidebarCol := color.RGBA{0x0F, 0x0F, 0x10, 0xFF}
	darkCanvasCol := color.RGBA{0x14, 0x14, 0x14, 0xFF}
	darkBubbleCol := color.RGBA{0x20, 0x20, 0x23, 0xFF}
	darkCodeBlockCol := color.RGBA{0x1B, 0x1B, 0x1B, 0xFF}
	darkInspectorCol := color.RGBA{0x16, 0x16, 0x17, 0xFF}

	assertPixelRGBA(t, "Dark chat left sidebar", chatDarkImg, 20, 420, darkSidebarCol)
	assertPixelRGBA(t, "Dark chat center canvas", chatDarkImg, 275, 420, darkCanvasCol)
	assertPixelRGBA(t, "Dark chat right inspector", chatDarkImg, 1260, 760, darkInspectorCol)

	darkBubbleCount, dbx0, dby0, dbx1, dby1 := countExactColorInRect(chatDarkImg, 270, 70, 960, 730, darkBubbleCol)
	if darkBubbleCount < 2000 {
		t.Fatalf("Dark chat assistant bubble (#202023) pixel count too low: got %d (want >=2000)", darkBubbleCount)
	}
	darkCodeCount, _, _, _, _ := countExactColorInRect(chatDarkImg, dbx0, dby0, dbx1+1, dby1+1, darkCodeBlockCol)
	if darkCodeCount < 1000 {
		t.Fatalf("Dark chat fenced code block (#1B1B1B) inside assistant bubble [%d,%d..%d,%d] pixel count too low: got %d (want >=1000)",
			dbx0, dby0, dbx1, dby1, darkCodeCount)
	}
	t.Logf("Dark chat verified: bubble(#202023)=%dpx in [%d,%d..%d,%d], codeBlock(#1B1B1B)=%dpx",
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
	assertPixelRGBA(t, "Light admin main canvas", adminLightImg, 1240, 420, lightInspectorCol)
	lightInsetCount, _, _, _, _ := countExactColorInRect(adminLightImg, 250, 80, 1220, 780, color.RGBA{0xFF, 0xFF, 0xFF, 0xFF})
	if lightInsetCount < 1000 {
		t.Fatalf("Light admin insetGroup (#FFFFFF) pixel count too low: got %d (want >=1000)", lightInsetCount)
	}

	// --- 4. Dark Admin ---
	uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
	tt.SetDark(true)
	tt.Advance(350 * time.Millisecond)

	adminDarkImg := tt.Image()
	saveVisualShotIfRequested(t, shotsDir, "admin-dark.png", adminDarkImg)

	assertPixelRGBA(t, "Dark admin left sidebar", adminDarkImg, 20, 420, darkSidebarCol)
	assertPixelRGBA(t, "Dark admin main canvas", adminDarkImg, 1240, 420, darkInspectorCol)
	darkInsetCount, _, _, _, _ := countExactColorInRect(adminDarkImg, 250, 80, 1220, 780, color.RGBA{0x1F, 0x1F, 0x21, 0xFF})
	if darkInsetCount < 1000 {
		t.Fatalf("Dark admin insetGroup (#1F1F21) pixel count too low: got %d (want >=1000)", darkInsetCount)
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

func hexToRGBA(hex string) color.RGBA {
	c := s.Hex(hex)
	return color.RGBA{c.R, c.G, c.B, c.A}
}

// TestV55BotBubblePresets_All11WCAGAAAndDualChannel locks all 11 dual-channel Bot presets:
//  1. Exact LightHex/DarkIconHex (avatar icons) & LightBubbleHex/DarkBubbleHex/DarkBubbleFg (user bubbles).
//  2. Mathematical WCAG AA lock: every preset satisfies >= 4.5:1 in both Light and Dark themes
//     (graphite >= 17.9:1 / >= 11.7:1).
//  3. Search-highlight border/halo rules: Light graphite=#8E8E8E, Light colored=#171717, Dark all=#FFFFFF.
func TestV55BotBubblePresets_All11WCAGAAAndDualChannel(t *testing.T) {
	wantTable := []botColorPreset{
		{ID: "graphite", NameKey: "color.graphite", LightHex: "#171717", DarkIconHex: "#E5E5E5", LightBubbleHex: "#171717", DarkBubbleHex: "#303030", DarkBubbleFg: "#F2F2F2"},
		{ID: "caramel", NameKey: "color.caramel", LightHex: "#9A6537", DarkIconHex: "#C88B57", LightBubbleHex: "#9A6537", DarkBubbleHex: "#8F5D32", DarkBubbleFg: "#FFFFFF"},
		{ID: "coral", NameKey: "color.coral", LightHex: "#E53945", DarkIconHex: "#FF5C66", LightBubbleHex: "#D9303C", DarkBubbleHex: "#C62834", DarkBubbleFg: "#FFFFFF"},
		{ID: "orange", NameKey: "color.orange", LightHex: "#E86412", DarkIconHex: "#FF8438", LightBubbleHex: "#C94F08", DarkBubbleHex: "#B84706", DarkBubbleFg: "#FFFFFF"},
		{ID: "amber", NameKey: "color.amber", LightHex: "#D9840B", DarkIconHex: "#F5AD31", LightBubbleHex: "#A96300", DarkBubbleHex: "#9C5B00", DarkBubbleFg: "#FFFFFF"},
		{ID: "emerald", NameKey: "color.emerald", LightHex: "#169A56", DarkIconHex: "#2AC774", LightBubbleHex: "#12854A", DarkBubbleHex: "#0F7641", DarkBubbleFg: "#FFFFFF"},
		{ID: "teal", NameKey: "color.teal", LightHex: "#0F9B8E", DarkIconHex: "#25C4B5", LightBubbleHex: "#0B8277", DarkBubbleHex: "#097268", DarkBubbleFg: "#FFFFFF"},
		{ID: "sky", NameKey: "color.sky", LightHex: "#1D84FF", DarkIconHex: "#4DA3FF", LightBubbleHex: "#1472E6", DarkBubbleHex: "#1266D0", DarkBubbleFg: "#FFFFFF"},
		{ID: "violet", NameKey: "color.violet", LightHex: "#7B5CE8", DarkIconHex: "#9E82FF", LightBubbleHex: "#7B5CE8", DarkBubbleHex: "#6D4ED9", DarkBubbleFg: "#FFFFFF"},
		{ID: "rose", NameKey: "color.rose", LightHex: "#DF2E88", DarkIconHex: "#FF5CA8", LightBubbleHex: "#D4267E", DarkBubbleHex: "#BE1F6E", DarkBubbleFg: "#FFFFFF"},
		{ID: "slate", NameKey: "color.slate", LightHex: "#737373", DarkIconHex: "#A3A3A3", LightBubbleHex: "#737373", DarkBubbleHex: "#525252", DarkBubbleFg: "#FFFFFF"},
	}

	if len(botColorPresets) != len(wantTable) {
		t.Fatalf("expected %d botColorPresets, got %d", len(wantTable), len(botColorPresets))
	}

	for i, want := range wantTable {
		got := botColorPresets[i]
		if got != want {
			t.Errorf("preset[%d] (%s) = %+v, want %+v", i, want.ID, got, want)
		}

		// Helper pair locks
		assertLightDarkHex(t, "botBubbleColorForID."+want.ID, botBubbleColorForID(want.ID), want.LightBubbleHex, want.DarkBubbleHex)
		assertLightDarkHex(t, "botBubbleTextColorForID."+want.ID, botBubbleTextColorForID(want.ID), "#FFFFFF", want.DarkBubbleFg)

		// WCAG AA contrast mathematical lock (>= 4.5:1 in both Light and Dark)
		lightCR := contrastRatio(s.Hex(got.LightBubbleHex), s.Hex("#FFFFFF"))
		darkCR := contrastRatio(s.Hex(got.DarkBubbleHex), s.Hex(got.DarkBubbleFg))
		if lightCR < 4.5 {
			t.Errorf("preset %s Light bubble contrast %.2f:1 < 4.5:1 (%s on #FFFFFF)", got.ID, lightCR, got.LightBubbleHex)
		}
		if darkCR < 4.5 {
			t.Errorf("preset %s Dark bubble contrast %.2f:1 < 4.5:1 (%s on %s)", got.ID, darkCR, got.DarkBubbleHex, got.DarkBubbleFg)
		}
		if got.ID == "graphite" {
			if lightCR < 17.9 || darkCR < 11.7 {
				t.Errorf("graphite contrast out of expected bounds: Light=%.2f:1 (want ~17.93), Dark=%.2f:1 (want ~11.79)", lightCR, darkCR)
			}
		}

		// Search highlight border & halo rules
		hlBorder, hlHalo := botUserBubbleSearchHighlightForID(want.ID)
		if want.ID == "graphite" {
			assertLightDarkHex(t, "searchHighlight.border.graphite", hlBorder, "#8E8E8E", "#FFFFFF")
			lHalo, dHalo, ok := hlHalo.Pair()
			if !ok {
				t.Fatalf("searchHighlight.halo.graphite is not LightDark")
			}
			assertExactRGBA(t, "searchHighlight.halo.graphite.Light", lHalo, s.RGBA(0, 0, 0, 0.28))
			assertExactRGBA(t, "searchHighlight.halo.graphite.Dark", dHalo, s.RGBA(255, 255, 255, 0.28))
		} else {
			assertLightDarkHex(t, "searchHighlight.border."+want.ID, hlBorder, "#171717", "#FFFFFF")
			lHalo, dHalo, ok := hlHalo.Pair()
			if !ok {
				t.Fatalf("searchHighlight.halo.%s is not LightDark", want.ID)
			}
			assertExactRGBA(t, "searchHighlight.halo."+want.ID+".Light", lHalo, s.RGBA(0, 0, 0, 0.22))
			assertExactRGBA(t, "searchHighlight.halo."+want.ID+".Dark", dHalo, s.RGBA(255, 255, 255, 0.28))
		}
	}

	// Fallback for unknown/empty color IDs must resolve to graphite
	assertLightDarkHex(t, "botBubbleColorForID.fallback", botBubbleColorForID("nonexistent"), "#171717", "#303030")
	assertLightDarkHex(t, "botBubbleTextColorForID.fallback", botBubbleTextColorForID(""), "#FFFFFF", "#F2F2F2")
}

// TestV55MonochromeUserBubbleAndSendBtn_DecoupledFromBotColor verifies V5.5 Item 141 behavior:
//  1. Default protected Fairy (graphite) renders pure monochrome user bubbles (#171717/#FFFFFF Light, #303030/#F2F2F2 Dark).
//  2. Custom colored Bots (coral, amber, sky, emerald) dynamically color ONLY user bubbles using calibrated
//     LightBubbleHex / DarkBubbleHex (including live in-place updates when AvatarColor changes), while
//     assistant bubbles (#F4F4F4/#222222), send buttons (#171717/#F2F2F2), and sidebar unread dots stay pure monochrome.
//  3. Search highlight borders distinguish Light graphite (#8E8E8E) vs Light colored (#171717) and Dark (#FFFFFF).
//  4. Hovering messages renders zero hover timestamps / exact-time tooltips (Item 129).
//  5. When FAIRY_V55_BUBBLE_SHOTS_DIR is set, exports all 4 verification screenshots:
//     01-fairy-graphite-light.png, 02-colored-bot-light.png, 03-colored-bot-dark.png, 04-11-presets-bubble-grid.png.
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

	makeBots := func(customColor string) []protocol.BotDTO {
		return []protocol.BotDTO{
			{
				ID:                 "bot-fairy",
				UserID:             "u-v55",
				Name:               "Fairy",
				AvatarIcon:         protocol.DefaultBotAvatarIcon,
				AvatarColor:        protocol.DefaultBotAvatarColor, // graphite
				IsDefault:          true,
				IsPinned:           true,
				LastMessagePreview: "默认 Fairy 呈纯黑白灰对话体验",
				LastMessageAt:      &tPlus12m,
			},
			{
				ID:                 "bot-custom",
				UserID:             "u-v55",
				Name:               "设计评审助手",
				AvatarIcon:         "feather",
				AvatarColor:        customColor,
				UnreadCount:        2,
				LastMessagePreview: "自建彩色助手用户气泡随 Bot 颜色动态变化",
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
		}
	}
	sh.App.SetBots(makeBots("sky"))

	fairyMsgs := []protocol.MessageDTO{
		{
			ID:        "v55-f-u1",
			BotID:     "bot-fairy",
			Seq:       1,
			Role:      protocol.MessageRoleUser,
			Content:   "默认受保护的 Fairy 助手在浅色模式下应该呈现纯净黑白灰用户气泡吗？",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: tBase,
		},
		{
			ID:        "v55-f-a1",
			BotID:     "bot-fairy",
			Seq:       2,
			Role:      protocol.MessageRoleAssistant,
			Content:   "是的，默认 `Fairy` 绑定 `graphite` 预设，用户气泡为 `#171717` / `#303030`，助手气泡保持 `#F4F4F4` / `#222222`，发送钮与全局控件保持纯黑白灰。",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: tPlus12m,
		},
	}
	customMsgs := []protocol.MessageDTO{
		{
			ID:        "v55-c-u1",
			BotID:     "bot-custom",
			Seq:       1,
			Role:      protocol.MessageRoleUser,
			Content:   "切换到自建彩色助手后，用户消息气泡应跟随 Bot 颜色动态变化，同时发送按钮和助手气泡保持纯黑白灰。",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: tBase,
			ReplyToPreview: &protocol.QuoteReplyPreviewDTO{
				MessageID: "v55-c-a0",
				Seq:       1,
				Role:      protocol.MessageRoleAssistant,
				Snippet:   "全 11 色系均通过 WCAG AA 4.56:1+ 对比度校验",
			},
		},
		{
			ID:        "v55-c-a1",
			BotID:     "bot-custom",
			Seq:       2,
			Role:      protocol.MessageRoleAssistant,
			Content:   "已确认：**用户消息气泡** 动态消费校准色板，**助手气泡** 锁定 `#F4F4F4` / `#222222`，**发送按钮与侧栏未读点** 维持纯中性黑白灰；点击 [查看设计规范](https://example.com) 核验链接。",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: tPlus12m,
		},
	}

	sh.App.SetSelectedBotID("bot-fairy")
	sh.App.Messages.Set(fairyMsgs)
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

	shotsDir := os.Getenv("FAIRY_V55_BUBBLE_SHOTS_DIR")
	if shotsDir == "" {
		shotsDir = os.Getenv("FAIRY_V55_SHOTS_DIR")
	}

	// Helper asserting active send button is pure monochrome (no bot-color bleed)
	assertMonochromeSendBtn := func(img *image.RGBA, dark bool, forbidColor color.RGBA) {
		t.Helper()
		sendRect, ok := tt.Find("发送")
		if !ok {
			t.Fatalf("expected active 发送 button")
		}
		wantSend := color.RGBA{0x17, 0x17, 0x17, 0xFF}
		if dark {
			wantSend = color.RGBA{0xF2, 0xF2, 0xF2, 0xFF}
		}
		x0, y0, x1, y1 := int(sendRect.X), int(sendRect.Y), int(sendRect.X+sendRect.W), int(sendRect.Y+sendRect.H)
		sendPx, _, _, _, _ := countExactColorInRect(img, x0, y0, x1, y1, wantSend)
		if sendPx < 200 {
			t.Fatalf("active send button (dark=%v) must be monochrome #%02X%02X%02X, got %d px", dark, wantSend.R, wantSend.G, wantSend.B, sendPx)
		}
		if forbidColor.A != 0 && forbidColor != wantSend {
			bleedPx, _, _, _, _ := countExactColorInRect(img, x0, y0, x1, y1, forbidColor)
			if bleedPx > 0 {
				t.Fatalf("active send button leaked bot bubble color #%02X%02X%02X (%d px)", forbidColor.R, forbidColor.G, forbidColor.B, bleedPx)
			}
		}
	}

	// --- 1. Default Fairy (graphite) Light & Dark ---
	uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	tt.SetDark(false)
	tt.Advance(350 * time.Millisecond)

	fairyLightImg := tt.Image()
	saveVisualShotIfRequested(t, shotsDir, "01-fairy-graphite-light.png", fairyLightImg)

	fairyLightBubblePx, _, _, _, _ := countExactColorInRect(fairyLightImg, 450, 70, 1240, 680, color.RGBA{0x17, 0x17, 0x17, 0xFF})
	if fairyLightBubblePx < 3000 {
		t.Fatalf("Fairy (graphite) Light user bubble (#171717) pixel count too low: got %d (want >=3000)", fairyLightBubblePx)
	}
	fairyLightAsstPx, _, _, _, _ := countExactColorInRect(fairyLightImg, 270, 140, 1100, 680, color.RGBA{0xF3, 0xF3, 0xF5, 0xFF})
	if fairyLightAsstPx < 3000 {
		t.Fatalf("Fairy Light assistant bubble (#F3F3F5) pixel count too low: got %d (want >=3000)", fairyLightAsstPx)
	}
	assertMonochromeSendBtn(fairyLightImg, false, color.RGBA{})

	// Verify Light graphite search highlight border (#8E8E8E)
	sh.App.HighlightedSeq.Set(1)
	tt.Advance(250 * time.Millisecond)
	fairyLightHLImg := tt.Image()
	graphiteHLPx, _, _, _, _ := countExactColorInRect(fairyLightHLImg, 450, 70, 1240, 420, color.RGBA{0x8E, 0x8E, 0x8E, 0xFF})
	if graphiteHLPx < 120 {
		t.Fatalf("Fairy (graphite) Light search highlight border (#8E8E8E) pixel count too low: got %d (want >=120)", graphiteHLPx)
	}
	sh.App.HighlightedSeq.Set(0)

	// Fairy Dark mode (#303030 user bubble + #222222 assistant bubble + #FFFFFF search highlight)
	uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
	tt.SetDark(true)
	tt.Advance(350 * time.Millisecond)
	fairyDarkImg := tt.Image()
	fairyDarkBubblePx, _, _, _, _ := countExactColorInRect(fairyDarkImg, 450, 70, 1240, 680, color.RGBA{0x30, 0x30, 0x30, 0xFF})
	if fairyDarkBubblePx < 3000 {
		t.Fatalf("Fairy (graphite) Dark user bubble (#303030) pixel count too low: got %d (want >=3000)", fairyDarkBubblePx)
	}
	fairyDarkAsstPx, _, _, _, _ := countExactColorInRect(fairyDarkImg, 270, 140, 1100, 680, color.RGBA{0x20, 0x20, 0x23, 0xFF})
	if fairyDarkAsstPx < 3000 {
		t.Fatalf("Fairy Dark assistant bubble (#202023) pixel count too low: got %d (want >=3000)", fairyDarkAsstPx)
	}
	assertMonochromeSendBtn(fairyDarkImg, true, color.RGBA{})

	// --- 2. Switch to custom colored Bot + verify live color switching across sky, coral, amber, emerald ---
	sh.App.SetSelectedBotID("bot-custom")
	sh.App.Messages.Set(customMsgs)

	for _, colorID := range []string{"sky", "coral", "amber", "emerald"} {
		preset := lookupBotColorPreset(colorID)
		sh.App.SetBots(makeBots(colorID))

		// Light mode check
		uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
		tt.SetDark(false)
		tt.Advance(350 * time.Millisecond)
		lightImg := tt.Image()
		if colorID == "sky" {
			saveVisualShotIfRequested(t, shotsDir, "02-colored-bot-light.png", lightImg)
		}

		wantLightBubble := hexToRGBA(preset.LightBubbleHex)
		lightBubblePx, _, _, _, _ := countExactColorInRect(lightImg, 450, 70, 1240, 680, wantLightBubble)
		if lightBubblePx < 3000 {
			t.Fatalf("%s Light user bubble (%s) pixel count too low: got %d (want >=3000)", colorID, preset.LightBubbleHex, lightBubblePx)
		}
		lightAsstPx, _, _, _, _ := countExactColorInRect(lightImg, 270, 140, 1100, 680, color.RGBA{0xF3, 0xF3, 0xF5, 0xFF})
		if lightAsstPx < 3000 {
			t.Fatalf("%s Light assistant bubble (#F3F3F5) pixel count too low: got %d (want >=3000)", colorID, lightAsstPx)
		}
		assertMonochromeSendBtn(lightImg, false, wantLightBubble)

		// Sidebar unread dot must remain pure monochrome #171717 (zero bubble-color bleed on sidebar right gutter x in [205, 245])
		sidebarDotPx, _, _, _, _ := countExactColorInRect(lightImg, 200, 100, 250, 280, color.RGBA{0x17, 0x17, 0x17, 0xFF})
		if sidebarDotPx < 10 {
			t.Fatalf("%s Light sidebar unread dot must render monochrome #171717, got %d px", colorID, sidebarDotPx)
		}
		sidebarBleedPx, _, _, _, _ := countExactColorInRect(lightImg, 200, 100, 250, 280, wantLightBubble)
		if sidebarBleedPx > 0 {
			t.Fatalf("%s Light sidebar unread dot leaked bot color %s (%d px)", colorID, preset.LightBubbleHex, sidebarBleedPx)
		}

		// Light colored search highlight border (#171717) with unhighlighted baseline vs highlighted delta
		if colorID == "coral" {
			_, bx0, by0, bx1, by1 := countExactColorInRect(lightImg, 450, 70, 1240, 420, wantLightBubble)
			baseHLPx, _, _, _, _ := countExactColorInRect(lightImg, bx0-6, by0-6, bx1+7, by1+10, color.RGBA{0x17, 0x17, 0x17, 0xFF})
			sh.App.HighlightedSeq.Set(1)
			tt.Advance(250 * time.Millisecond)
			coralLightHLImg := tt.Image()
			hlPx, _, _, _, _ := countExactColorInRect(coralLightHLImg, bx0-6, by0-6, bx1+7, by1+10, color.RGBA{0x17, 0x17, 0x17, 0xFF})
			if delta := hlPx - baseHLPx; delta < 500 {
				t.Fatalf("coral Light search highlight border (#171717) delta too low: base=%d hl=%d delta=%d (want >=500)", baseHLPx, hlPx, delta)
			}
			sh.App.HighlightedSeq.Set(0)
			tt.Advance(200 * time.Millisecond)
		}

		// Dark mode check
		uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
		tt.SetDark(true)
		tt.Advance(350 * time.Millisecond)
		darkImg := tt.Image()
		if colorID == "sky" {
			saveVisualShotIfRequested(t, shotsDir, "03-colored-bot-dark.png", darkImg)
		}

		wantDarkBubble := hexToRGBA(preset.DarkBubbleHex)
		darkBubblePx, dbx0, dby0, dbx1, dby1 := countExactColorInRect(darkImg, 450, 70, 1240, 680, wantDarkBubble)
		if darkBubblePx < 3000 {
			t.Fatalf("%s Dark user bubble (%s) pixel count too low: got %d (want >=3000)", colorID, preset.DarkBubbleHex, darkBubblePx)
		}
		darkAsstPx, _, _, _, _ := countExactColorInRect(darkImg, 270, 140, 1100, 680, color.RGBA{0x20, 0x20, 0x23, 0xFF})
		if darkAsstPx < 3000 {
			t.Fatalf("%s Dark assistant bubble (#202023) pixel count too low: got %d (want >=3000)", colorID, darkAsstPx)
		}
		assertMonochromeSendBtn(darkImg, true, wantDarkBubble)

		// Dark search highlight border (#FFFFFF): compare unhighlighted vs highlighted delta AND outer 2px border band
		// so white body text inside the bubble can never mask a missing border (P2-1).
		if colorID == "coral" || colorID == "sky" {
			whiteCol := color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}
			baseTotalWhite, _, _, _, _ := countExactColorInRect(darkImg, dbx0-6, dby0-6, dbx1+7, dby1+10, whiteCol)

			sh.App.HighlightedSeq.Set(1)
			tt.Advance(250 * time.Millisecond)
			darkHLImg := tt.Image()

			// Re-measure bubble interior bounds on darkHLImg because BorderWidth(2) expands outer box edges by 2px per side.
			_, hbx0, hby0, hbx1, hby1 := countExactColorInRect(darkHLImg, 450, 70, 1240, 680, wantDarkBubble)
			baseTopEdgeWhite, _, _, _, _ := countExactColorInRect(darkImg, hbx0+20, hby0-3, hbx1-20, hby0, whiteCol)
			baseBotEdgeWhite, _, _, _, _ := countExactColorInRect(darkImg, hbx0+20, hby1+1, hbx1-20, hby1+4, whiteCol)
			hlTotalWhite, _, _, _, _ := countExactColorInRect(darkHLImg, dbx0-6, dby0-6, dbx1+7, dby1+10, whiteCol)
			hlTopEdgeWhite, _, _, _, _ := countExactColorInRect(darkHLImg, hbx0+20, hby0-3, hbx1-20, hby0, whiteCol)
			hlBotEdgeWhite, _, _, _, _ := countExactColorInRect(darkHLImg, hbx0+20, hby1+1, hbx1-20, hby1+4, whiteCol)

			if delta := hlTotalWhite - baseTotalWhite; delta < 500 {
				t.Fatalf("%s Dark search highlight border (#FFFFFF) total delta too low: base=%d hl=%d delta=%d (want >=500)", colorID, baseTotalWhite, hlTotalWhite, delta)
			}
			if topDelta := hlTopEdgeWhite - baseTopEdgeWhite; topDelta < 150 {
				t.Fatalf("%s Dark search highlight top 2px border band missing: base=%d hl=%d delta=%d (want >=150)", colorID, baseTopEdgeWhite, hlTopEdgeWhite, topDelta)
			}
			if botDelta := hlBotEdgeWhite - baseBotEdgeWhite; botDelta < 150 {
				t.Fatalf("%s Dark search highlight bottom 2px border band missing: base=%d hl=%d delta=%d (want >=150)", colorID, baseBotEdgeWhite, hlBotEdgeWhite, botDelta)
			}
			sh.App.HighlightedSeq.Set(0)
			tt.Advance(200 * time.Millisecond)
		}
	}

	// --- 3. Hover check (Item 129: zero hover timestamp / zero exact tooltip) ---
	uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	tt.SetDark(false)
	tt.Advance(250 * time.Millisecond)
	userMsgText := "切换到自建彩色助手后，用户消息气泡应跟随 Bot 颜色动态变化，同时发送按钮和助手气泡保持纯黑白灰。"
	msgRect, ok := tt.Find(userMsgText)
	if !ok {
		t.Fatalf("expected user message bubble %q to be findable, texts=%v", userMsgText, tt.Texts())
	}
	tt.MoveTo(ui.Point{X: msgRect.X + msgRect.W/2, Y: msgRect.Y + msgRect.H/2})
	tt.Advance(900 * time.Millisecond)
	exactYear := fmt.Sprintf("%d年", nowLocal.Year())
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, exactYear) {
			t.Fatalf("hovered message unexpectedly rendered exact-time tooltip: %q", txt)
		}
		if txt == "10:15" || txt == "10:27" {
			t.Fatalf("hovered message unexpectedly rendered side hover timestamp: %q", txt)
		}
	}

	// Reactive hygiene lock
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites (%d): %s", len(ow), fmt.Sprint(ow))
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked (%d): %s", len(ut), fmt.Sprint(ut))
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects (%d): %s", len(se), fmt.Sprint(se))
	}

	// --- 4. Export 11-Preset Light & Dark User Bubble Overview Grid when requested ---
	if shotsDir != "" {
		renderGridColumn := func(dark bool) {
			canvasBg := s.Hex("#FFFFFF")
			titleCol := s.Hex("#171717")
			metaCol := s.Hex("#6B6B6B")
			heading := "Light 浅色画布（#FFFFFF）· 11 色用户气泡"
			if dark {
				canvasBg = s.Hex("#141414")
				titleCol = s.Hex("#F2F2F2")
				metaCol = s.Hex("#9E9E9E")
				heading = "Dark 深色画布（#141414）· 11 色用户气泡"
			}
			ui.Column().Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Height(s.Fill),
				s.Background(canvasBg),
				s.Padding(22, 24),
				s.Gap(10),
			).Children(func() {
				ui.Text(heading).Style(s.FontSize(14.5), s.FontWeight(s.Semibold), s.TextColor(titleCol))
				for _, p := range botColorPresets {
					preset := p
					bgHex := preset.LightBubbleHex
					fgHex := "#FFFFFF"
					iconHex := preset.LightHex
					if dark {
						bgHex = preset.DarkBubbleHex
						fgHex = preset.DarkBubbleFg
						iconHex = preset.DarkIconHex
					}
					cr := contrastRatio(s.Hex(bgHex), s.Hex(fgHex))
					ui.Row().Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(10),
					).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
							ui.Box().Style(s.Size(12), s.Radius(999), s.Background(s.Hex(iconHex)), s.NoShrink(true))
							ui.Textf("%s (%s)", preset.DisplayName(), preset.ID).Style(
								s.Width(135),
								s.FontSize(12),
								s.FontWeight(s.Medium),
								s.TextColor(titleCol),
							)
							ui.Textf("%s · %.2f:1", bgHex, cr).Style(
								s.Width(122),
								s.FontSize(11.5),
								s.TextColor(metaCol),
								tnumAttr(),
							)
						})
						ui.Box().Style(
							s.Grow(1),
							s.MinWidth(0),
							s.Radius(18),
							s.Background(s.Hex(bgHex)),
							s.Padding(8, 14),
						).Children(func() {
							ui.Textf("%s · 用户消息气泡白字对比度达标", preset.DisplayName()).Style(
								s.FontSize(12.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Hex(fgHex)),
								s.SingleLine(true),
							)
						})
					})
				}
			})
		}

		var gridCtx *ui.Context
		gridTT := ui.NewTester(func() {
			if gridCtx == nil {
				gridCtx = ui.Current()
				gridCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
			}
			ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				renderGridColumn(false)
				ui.Box().Style(s.Width(1), s.Height(s.Fill), s.Background(s.Hex("#303030")))
				renderGridColumn(true)
			})
		}, 1280, 620)
		gridTT.Advance(250 * time.Millisecond)
		saveVisualShotIfRequested(t, shotsDir, "04-11-presets-bubble-grid.png", gridTT.Image())
	}
}

func alphaCompositeOver(fg, bg s.Color) s.Color {
	a := float64(fg.A) / 255.0
	blend := func(fc, bc uint8) uint8 {
		v := math.Round(float64(fc)*a + float64(bc)*(1.0-a))
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return uint8(v)
	}
	return s.RGB(blend(fg.R, bg.R), blend(fg.G, bg.G), blend(fg.B, bg.B))
}

// TestV55UserBubbleDocCapsuleBadges_All8TypesWCAGAAAndHeadlessPixels enforces [P1-1]:
//  1. Mathematical lock: all 8 document badge classes x all 11 Bot presets x Light/Dark
//     (compositing RGBA(255,255,255,0.92) over each bubble hex) satisfy WCAG 2.1 >= 4.5:1
//     and never return a Dark-mode LightDark pastel.
//  2. Headless pixel verification: renders Light & Dark colored (sky/coral) and graphite user bubbles
//     containing JSON/GO/XLSX/PDF/DOCX/PPTX/MD/TXT doc capsules, asserting near-white badge background,
//     dark high-contrast badge foreground pixels, and ZERO dark-pastel (#FBBF24/#2DD4BF/#34D399/#F87171) leakage.
//  3. When FAIRY_V55_BUBBLE_SHOTS_DIR is set, exports 05-doc-capsule-badges-light-dark.png.
func TestV55UserBubbleDocCapsuleBadges_All8TypesWCAGAAAndHeadlessPixels(t *testing.T) {
	samples := []struct {
		filename   string
		wantBadge  string
		wantHex    string
		forbidDark color.RGBA
	}{
		{"report.pdf", "PDF", "#B91C1C", color.RGBA{0xF8, 0x71, 0x71, 0xFF}},
		{"spec.docx", "DOCX", "#1D4ED8", color.RGBA{0x60, 0xA5, 0xFA, 0xFF}},
		{"metrics.xlsx", "XLSX", "#047857", color.RGBA{0x34, 0xD3, 0x99, 0xFF}},
		{"deck.pptx", "PPTX", "#9A3412", color.RGBA{0xFB, 0x92, 0x3C, 0xFF}},
		{"notes.md", "MD", "#6D28D9", color.RGBA{0xA7, 0x8B, 0xFA, 0xFF}},
		{"config.json", "JSON", "#92400E", color.RGBA{0xFB, 0xBF, 0x24, 0xFF}},
		{"main.go", "GO", "#0F766E", color.RGBA{0x2D, 0xD4, 0xBF, 0xFF}},
		{"readme.txt", "TXT", "#404040", color.RGBA{0x9E, 0x9E, 0x9E, 0xFF}},
	}

	badgeOverlay := s.RGBA(255, 255, 255, 0.92)

	// 1. Mathematical lock across all 8 doc types x 11 presets x Light/Dark (176 combinations)
	for _, sample := range samples {
		gotBadge, gotCol := attachmentFileBadgeOnWhiteSurface(sample.filename)
		if gotBadge != sample.wantBadge {
			t.Errorf("attachmentFileBadgeOnWhiteSurface(%q) badge = %q, want %q", sample.filename, gotBadge, sample.wantBadge)
		}
		if _, _, isPair := gotCol.Pair(); isPair {
			t.Errorf("attachmentFileBadgeOnWhiteSurface(%q) must be a single static dark color (not LightDark), got pair", sample.filename)
		}
		assertExactHex(t, "badgeOnWhite."+sample.wantBadge, gotCol, sample.wantHex)

		// Also confirm non-user-bubble semantic LightDark badge remains preserved untouched
		semBadge, semCol := attachmentFileBadge(sample.filename)
		if semBadge != sample.wantBadge {
			t.Errorf("attachmentFileBadge(%q) badge = %q, want %q", sample.filename, semBadge, sample.wantBadge)
		}
		if _, _, isPair := semCol.Pair(); !isPair {
			t.Errorf("attachmentFileBadge(%q) must preserve LightDark semantic pair for assistant/composer surfaces", sample.filename)
		}

		for _, preset := range botColorPresets {
			for _, theme := range []struct {
				name      string
				bubbleHex string
			}{
				{"Light", preset.LightBubbleHex},
				{"Dark", preset.DarkBubbleHex},
			} {
				bg := alphaCompositeOver(badgeOverlay, s.Hex(theme.bubbleHex))
				cr := contrastRatio(gotCol, bg)
				if cr < 4.5 {
					t.Errorf("badge %s (%s) on %s %s bubble (%s -> composited #%02X%02X%02X): contrast %.2f:1 < 4.5:1",
						sample.wantBadge, sample.wantHex, preset.ID, theme.name, theme.bubbleHex, bg.R, bg.G, bg.B, cr)
				}
			}
		}
	}

	// 2. Headless pixel verification across Light & Dark for sky, coral, and graphite user bubbles
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID:       "u-doc-badge",
		Email:    "owner@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleAdmin,
		Status:   protocol.UserStatusActive,
	})
	sh.App.SetGate(model.GateReady)

	keyDocs := []protocol.AttachmentDTO{
		{ID: "att-json", Kind: protocol.AttachmentKindDocument, Filename: "config.json", SizeBytes: 4096},
		{ID: "att-go", Kind: protocol.AttachmentKindDocument, Filename: "main.go", SizeBytes: 8192},
		{ID: "att-xlsx", Kind: protocol.AttachmentKindDocument, Filename: "metrics.xlsx", SizeBytes: 24576},
		{ID: "att-pdf", Kind: protocol.AttachmentKindDocument, Filename: "report.pdf", SizeBytes: 102400},
	}

	for _, colorID := range []string{"sky", "coral", "graphite"} {
		for _, dark := range []bool{false, true} {
			mode := "Light"
			themeFn := buildMacLightTheme
			if dark {
				mode = "Dark"
				themeFn = buildMacDarkTheme
			}
			t.Run(colorID+"_"+mode, func(t *testing.T) {
				preset := lookupBotColorPreset(colorID)
				bubbleHex := preset.LightBubbleHex
				if dark {
					bubbleHex = preset.DarkBubbleHex
				}
				var uiCtx *ui.Context
				tt := ui.NewTester(func() {
					if uiCtx == nil {
						uiCtx = ui.Current()
						uiCtx.SetTheme(themeFn(ui.Preferences{}))
					}
					ui.Column().Style(
						s.Width(s.Fill),
						s.Height(s.Fill),
						s.Background(canvasSurfaceColor()),
						s.Padding(20),
					).Children(func() {
						ui.Column().Style(
							s.Width(380),
							s.Radius(18),
							s.Background(s.Hex(bubbleHex)),
							s.Padding(12, 16),
							s.Gap(8),
						).Children(func() {
							for _, d := range keyDocs {
								renderTimelineDocCapsule(sh, d, true)
							}
						})
					})
				}, 440, 320)
				tt.SetDark(dark)
				tt.Advance(200 * time.Millisecond)

				img := tt.Image()
				// Verify near-white badge background pixels exist (>= 4 badges x ~700px interior)
				nearWhitePx := 0
				for y := 20; y < 300; y++ {
					for x := 30; x < 110; x++ {
						px := img.RGBAAt(x, y)
						if px.R >= 225 && px.G >= 225 && px.B >= 225 {
							nearWhitePx++
						}
					}
				}
				if nearWhitePx < 1500 {
					t.Fatalf("%s/%s: expected near-white badge surfaces inside user bubble, got %d px", colorID, mode, nearWhitePx)
				}

				// Strictly forbid dark-mode pastel badge colors (#FBBF24/#2DD4BF/#34D399/#F87171)
				for _, forbid := range []struct {
					name string
					col  color.RGBA
				}{
					{"JSON_pastel_#FBBF24", color.RGBA{0xFB, 0xBF, 0x24, 0xFF}},
					{"GO_pastel_#2DD4BF", color.RGBA{0x2D, 0xD4, 0xBF, 0xFF}},
					{"XLSX_pastel_#34D399", color.RGBA{0x34, 0xD3, 0x99, 0xFF}},
					{"PDF_pastel_#F87171", color.RGBA{0xF8, 0x71, 0x71, 0xFF}},
				} {
					badPx, _, _, _, _ := countExactColorInRect(img, 20, 20, 400, 300, forbid.col)
					if badPx > 0 {
						t.Fatalf("%s/%s: user bubble doc badge leaked dark pastel %s (%d px)", colorID, mode, forbid.name, badPx)
					}
				}

				// Verify high-contrast dark foreground ink pixels appear inside the left badge column (x in [30, 100])
				darkInkPx := 0
				for y := 20; y < 300; y++ {
					for x := 30; x < 100; x++ {
						px := img.RGBAAt(x, y)
						// Any crisp glyph pixel with relative luminance < 0.25 inside the badge gutter
						if relativeLuminance(s.RGB(px.R, px.G, px.B)) < 0.25 {
							// Exclude the outer bubble background itself by checking it's not exact bubble color
							if px != hexToRGBA(bubbleHex) {
								darkInkPx++
							}
						}
					}
				}
				if darkInkPx < 80 {
					t.Fatalf("%s/%s: expected high-contrast dark badge text pixels in badge gutter, got %d", colorID, mode, darkInkPx)
				}
			})
		}
	}

	// 3. Export 05-doc-capsule-badges-light-dark.png when requested
	shotsDir := os.Getenv("FAIRY_V55_BUBBLE_SHOTS_DIR")
	if shotsDir == "" {
		shotsDir = os.Getenv("FAIRY_V55_SHOTS_DIR")
	}
	if shotsDir != "" {
		all8Docs := []protocol.AttachmentDTO{
			{ID: "s-pdf", Kind: protocol.AttachmentKindDocument, Filename: "architecture-spec.pdf", SizeBytes: 184320},
			{ID: "s-docx", Kind: protocol.AttachmentKindDocument, Filename: "product-review.docx", SizeBytes: 94208},
			{ID: "s-xlsx", Kind: protocol.AttachmentKindDocument, Filename: "q4-metrics.xlsx", SizeBytes: 61440},
			{ID: "s-pptx", Kind: protocol.AttachmentKindDocument, Filename: "design-deck.pptx", SizeBytes: 524288},
			{ID: "s-md", Kind: protocol.AttachmentKindDocument, Filename: "color-tokens-v5-5.md", SizeBytes: 14336},
			{ID: "s-json", Kind: protocol.AttachmentKindDocument, Filename: "tokens-config.json", SizeBytes: 6144},
			{ID: "s-go", Kind: protocol.AttachmentKindDocument, Filename: "attachments_ui.go", SizeBytes: 38912},
			{ID: "s-txt", Kind: protocol.AttachmentKindDocument, Filename: "release-notes.txt", SizeBytes: 3072},
		}

		renderDocShotCol := func(dark bool) {
			canvasBg := s.Hex("#FFFFFF")
			titleCol := s.Hex("#171717")
			subCol := s.Hex("#6B6B6B")
			heading := "Light 浅色模式 · 彩色用户气泡内 8 类文档徽章"
			skyBg := lookupBotColorPreset("sky").LightBubbleHex
			coralBg := lookupBotColorPreset("coral").LightBubbleHex
			if dark {
				canvasBg = s.Hex("#141414")
				titleCol = s.Hex("#F2F2F2")
				subCol = s.Hex("#9E9E9E")
				heading = "Dark 深色模式 · 彩色用户气泡内 8 类文档徽章"
				skyBg = lookupBotColorPreset("sky").DarkBubbleHex
				coralBg = lookupBotColorPreset("coral").DarkBubbleHex
			}
			ui.Column().Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Height(s.Fill),
				s.Background(canvasBg),
				s.Padding(22, 24),
				s.Gap(12),
			).Children(func() {
				ui.Text(heading).Style(s.FontSize(14.5), s.FontWeight(s.Semibold), s.TextColor(titleCol))
				ui.Text("白底 RGBA(255,255,255,0.92) + 8 类静态高对比深色徽章字（全 11 色 × 双主题 >= WCAG AA 4.5:1）").Style(
					s.FontSize(11.5), s.TextColor(subCol),
				)
				ui.Row().Style(s.Width(s.Fill), s.Gap(14), s.Align(s.Start)).Children(func() {
					ui.Column().Style(
						s.Grow(1), s.MinWidth(0),
						s.Radius(18), s.Background(s.Hex(skyBg)),
						s.Padding(12, 14), s.Gap(8),
					).Children(func() {
						ui.Text("晴空蓝 (sky) 用户气泡").Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Hex("#FFFFFF")))
						for _, d := range all8Docs[:4] {
							renderTimelineDocCapsule(sh, d, true)
						}
					})
					ui.Column().Style(
						s.Grow(1), s.MinWidth(0),
						s.Radius(18), s.Background(s.Hex(coralBg)),
						s.Padding(12, 14), s.Gap(8),
					).Children(func() {
						ui.Text("珊瑚红 (coral) 用户气泡").Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Hex("#FFFFFF")))
						for _, d := range all8Docs[4:] {
							renderTimelineDocCapsule(sh, d, true)
						}
					})
				})
			})
		}

		renderHalf := func(dark bool) *image.RGBA {
			themeFn := buildMacLightTheme
			if dark {
				themeFn = buildMacDarkTheme
			}
			var halfCtx *ui.Context
			halfTT := ui.NewTester(func() {
				if halfCtx == nil {
					halfCtx = ui.Current()
					halfCtx.SetTheme(themeFn(ui.Preferences{}))
				}
				renderDocShotCol(dark)
			}, 720, 420)
			halfTT.SetDark(dark)
			halfTT.Advance(250 * time.Millisecond)
			return halfTT.Image()
		}

		lightHalf := renderHalf(false)
		darkHalf := renderHalf(true)
		combined := image.NewRGBA(image.Rect(0, 0, 1441, 420))
		for y := 0; y < 420; y++ {
			for x := 0; x < 720; x++ {
				combined.SetRGBA(x, y, lightHalf.RGBAAt(x, y))
				combined.SetRGBA(x+721, y, darkHalf.RGBAAt(x, y))
			}
			combined.SetRGBA(720, y, color.RGBA{0x30, 0x30, 0x30, 0xFF})
		}
		saveVisualShotIfRequested(t, shotsDir, "05-doc-capsule-badges-light-dark.png", combined)
	}
}

// TestV55StaticGuards_ZeroUiSwitchZeroEmeraldSolidBtnAndCopySuccess enforces V5.5 architectural locks
// recursively across all non-test desktop/**/*.go files so legacy brand emerald, broken ui.Switch,
// or unauthorized botBubbleColor* consumption can never regress.
func TestV55StaticGuards_ZeroUiSwitchZeroEmeraldSolidBtnAndCopySuccess(t *testing.T) {
	allBubbleFns := []string{
		"botBubbleColor(",
		"botBubbleTextColor(",
		"botBubbleColorForID(",
		"botBubbleTextColorForID(",
		"botUserBubbleSearchHighlight(",
		"botUserBubbleSearchHighlightForID(",
	}
	chatAllowedCounts := map[string]int{
		"botBubbleColor(":                    1,
		"botBubbleTextColor(":                1,
		"botUserBubbleSearchHighlight(":      1,
		"botBubbleColorForID(":               0,
		"botBubbleTextColorForID(":           0,
		"botUserBubbleSearchHighlightForID(": 0,
	}

	scannedFiles := 0
	chatSeen := false
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		scannedFiles++
		rel := filepath.ToSlash(path)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		src := string(raw)
		if strings.Contains(src, "ui.Switch(") {
			t.Errorf("%s contains forbidden ui.Switch( (must use fairySwitch for Dark ON contrast)", rel)
		}
		if strings.Contains(src, "emeraldSolidBtn") {
			t.Errorf("%s contains forbidden emeraldSolidBtn (must use monochrome primaryActionBtn)", rel)
		}
		if strings.Contains(src, "botAccentColor(") {
			t.Errorf("%s contains forbidden botAccentColor( (must never tint chrome controls)", rel)
		}

		switch rel {
		case "theme.go":
			// Definitions live here.
		case "chat.go":
			chatSeen = true
			for fn, wantCount := range chatAllowedCounts {
				if gotCount := strings.Count(src, fn); gotCount != wantCount {
					t.Errorf("chat.go has %d calls to %s, want exactly %d (user bubble only; never flow into chrome)", gotCount, fn, wantCount)
				}
			}
			if !strings.Contains(src, "ui.Icon(svgCheck).Style(s.Size(15), s.TextColor(s.Palette.Success))") {
				t.Errorf("chat.go copy-success checkmark must bind s.Palette.Success (not s.Palette.Accent)")
			}
			if strings.Contains(src, "formatFullMinuteTooltip") || strings.Contains(src, "formatHoverMinuteTime") {
				t.Errorf("chat.go must not contain hover timestamp or exact-time tooltip calls (V5.5 Item 129)")
			}
		default:
			for _, bubbleFn := range allBubbleFns {
				if strings.Contains(src, bubbleFn) {
					t.Errorf("%s contains forbidden %s (user bubble color helpers may only be consumed by user message bubbles in chat.go)", rel, bubbleFn)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir desktop: %v", err)
	}
	if scannedFiles < 20 || !chatSeen {
		t.Fatalf("expected recursive desktop walk to scan >=20 non-test .go files including chat.go, got scannedFiles=%d chatSeen=%v", scannedFiles, chatSeen)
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
		name     string
		dark     bool
		themeFn  func(ui.Preferences) *ui.Theme
		boxColor color.RGBA
		forbidBg color.RGBA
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
