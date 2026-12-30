package main

import (
	"bytes"
	"embed"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

//go:embed assets/icons/*.svg assets/avatars/*.svg assets/icon.svg assets/icon.png assets/tray-template.png assets/tray-color.png
var embeddedIconsFS embed.FS

var (
	trayTemplateOnce  sync.Once
	trayTemplateBytes []byte

	trayColorOnce  sync.Once
	trayColorBytes []byte

	brandBitmapOnce sync.Once
	brandBitmap     *ui.Bitmap
)

// trayTemplatePNG returns the 32x32 (@2x 16pt) pure-black + alpha hollow-eye
// Obsidian Clover template icon for macOS NSStatusItem (IconIsTemplate: true).
func trayTemplatePNG() []byte {
	trayTemplateOnce.Do(func() {
		raw, err := embeddedIconsFS.ReadFile("assets/tray-template.png")
		if err == nil && len(raw) > 0 {
			trayTemplateBytes = raw
		}
	})
	return append([]byte(nil), trayTemplateBytes...)
}

// trayColorPNG returns the 32x32 high-contrast multi-color Obsidian Clover PNG
// for Windows and Linux system trays (IconIsTemplate: false).
func trayColorPNG() []byte {
	trayColorOnce.Do(func() {
		raw, err := embeddedIconsFS.ReadFile("assets/tray-color.png")
		if err == nil && len(raw) > 0 {
			trayColorBytes = raw
		}
	})
	return append([]byte(nil), trayColorBytes...)
}

// trayIconPNG returns the 32x32 color tray icon bytes (retained for compatibility).
func trayIconPNG() []byte {
	return trayColorPNG()
}

// appBrandBitmap lazily decodes the embedded 1024x1024 Obsidian Clover PNG into
// a cached 256px bitmap for crisp in-app brand marks (Login, Windows titlebar, Settings -> About).
func appBrandBitmap() *ui.Bitmap {
	brandBitmapOnce.Do(func() {
		raw, err := embeddedIconsFS.ReadFile("assets/icon.png")
		if err != nil || len(raw) == 0 {
			return
		}
		bmp, err := ui.DecodeBitmapScaled(raw, 256)
		if err == nil {
			brandBitmap = bmp
		}
	})
	return brandBitmap
}

func mustLoadEmbeddedSVG(path string) *ui.SVG {
	raw, err := embeddedIconsFS.ReadFile(path)
	if err != nil {
		panic("load embedded svg " + path + ": " + err.Error())
	}
	return ui.MustParseSVG(raw)
}

type sceneSymbolPreset struct {
	ID   string
	Name string
	SVG  *ui.SVG
}

var (
	svgPlus         = mustLoadEmbeddedSVG("assets/icons/plus.svg")
	svgSearch       = mustLoadEmbeddedSVG("assets/icons/search.svg")
	svgSettings     = mustLoadEmbeddedSVG("assets/icons/settings.svg")
	svgShield       = mustLoadEmbeddedSVG("assets/icons/shield.svg")
	svgLogout       = mustLoadEmbeddedSVG("assets/icons/logout.svg")
	svgArrowUp      = mustLoadEmbeddedSVG("assets/icons/arrow-up.svg")
	svgArrowDown    = mustLoadEmbeddedSVG("assets/icons/arrow-down.svg")
	svgArrowLeft    = mustLoadEmbeddedSVG("assets/icons/arrow-left.svg")
	svgExternalLink = mustLoadEmbeddedSVG("assets/icons/external-link.svg")
	svgStopSquare   = mustLoadEmbeddedSVG("assets/icons/square.svg")
	svgPin          = mustLoadEmbeddedSVG("assets/icons/pin.svg")
	svgClock        = mustLoadEmbeddedSVG("assets/icons/clock.svg")
	svgHistory      = mustLoadEmbeddedSVG("assets/icons/history.svg")
	svgBan          = mustLoadEmbeddedSVG("assets/icons/ban.svg")
	svgChevronLeft  = mustLoadEmbeddedSVG("assets/icons/chevron-left.svg")
	svgChevronDown  = mustLoadEmbeddedSVG("assets/icons/chevron-down.svg")
	svgChevronRight = mustLoadEmbeddedSVG("assets/icons/chevron-right.svg")
	svgClose        = mustLoadEmbeddedSVG("assets/icons/x.svg")
	svgSparkles     = mustLoadEmbeddedSVG("assets/icons/sparkles.svg")
	svgCopy         = mustLoadEmbeddedSVG("assets/icons/copy.svg")
	svgReply        = mustLoadEmbeddedSVG("assets/icons/reply.svg")
	svgRefresh      = mustLoadEmbeddedSVG("assets/icons/refresh.svg")
	svgTrash        = mustLoadEmbeddedSVG("assets/icons/trash.svg")
	svgPencil       = mustLoadEmbeddedSVG("assets/icons/pencil.svg")
	svgCheck        = mustLoadEmbeddedSVG("assets/icons/check.svg")
	svgAlert        = mustLoadEmbeddedSVG("assets/icons/alert.svg")
	svgLayoutGrid   = mustLoadEmbeddedSVG("assets/icons/layout-grid.svg")
	svgUser         = mustLoadEmbeddedSVG("assets/icons/user.svg")

	svgEye       = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></svg>`))
	svgEyeOff    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M10.733 5.076a10.744 10.744 0 0 1 11.205 6.575 1 1 0 0 1 0 .696 10.747 10.747 0 0 1-1.444 2.49"/><path d="M14.084 14.158a3 3 0 0 1-4.242-4.242"/><path d="M17.479 17.499a10.75 10.75 0 0 1-15.417-5.151 1 1 0 0 1 0-.696 10.75 10.75 0 0 1 4.446-5.143"/><path d="m2 2 20 20"/></svg>`))
	svgImageFile = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><rect width="18" height="18" x="3" y="3" rx="2" ry="2"/><circle cx="9" cy="9" r="2"/><path d="m21 15-3.086-3.086a2 2 0 0 0-2.828 0L6 21"/></svg>`))
	svgFileDoc   = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M14 2v4a2 2 0 0 0 2 2h4"/></svg>`))
	svgFolder    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/></svg>`))
	svgLink      = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"/><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"/></svg>`))
	svgMinus     = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M5 12h14"/></svg>`))

	// 16 pure-path flat scene-symbol SVGs for non-Bot UI (OAuth connectors, summary_card, approval badges).
	// Strictly decoupled from the 14 V2.17 3D Bot avatar shapes (bot3DShapePresets).
	sceneSymbolPresets = []sceneSymbolPreset{
		{ID: "spark", Name: "General", SVG: mustLoadEmbeddedSVG("assets/avatars/spark.svg")},
		{ID: "terminal", Name: "Code", SVG: mustLoadEmbeddedSVG("assets/avatars/terminal.svg")},
		{ID: "feather", Name: "Writing", SVG: mustLoadEmbeddedSVG("assets/avatars/feather.svg")},
		{ID: "book", Name: "Reading", SVG: mustLoadEmbeddedSVG("assets/avatars/book.svg")},
		{ID: "compass", Name: "Explore", SVG: mustLoadEmbeddedSVG("assets/avatars/compass.svg")},
		{ID: "bolt", Name: "Quick", SVG: mustLoadEmbeddedSVG("assets/avatars/bolt.svg")},
		{ID: "coffee", Name: "Daily", SVG: mustLoadEmbeddedSVG("assets/avatars/coffee.svg")},
		{ID: "bulb", Name: "Ideas", SVG: mustLoadEmbeddedSVG("assets/avatars/bulb.svg")},
		{ID: "globe", Name: "Translate", SVG: mustLoadEmbeddedSVG("assets/avatars/globe.svg")},
		{ID: "calendar", Name: "Schedule", SVG: mustLoadEmbeddedSVG("assets/avatars/calendar.svg")},
		{ID: "chart", Name: "Data", SVG: mustLoadEmbeddedSVG("assets/avatars/chart.svg")},
		{ID: "wallet", Name: "Finance", SVG: mustLoadEmbeddedSVG("assets/avatars/wallet.svg")},
		{ID: "plane", Name: "Travel", SVG: mustLoadEmbeddedSVG("assets/avatars/plane.svg")},
		{ID: "heart", Name: "Health", SVG: mustLoadEmbeddedSVG("assets/avatars/heart.svg")},
		{ID: "music", Name: "Creative", SVG: mustLoadEmbeddedSVG("assets/avatars/music.svg")},
		{ID: "briefcase", Name: "Work", SVG: mustLoadEmbeddedSVG("assets/avatars/briefcase.svg")},
	}

	sceneSymbolMap = func() map[string]*ui.SVG {
		m := make(map[string]*ui.SVG, len(sceneSymbolPresets))
		for _, item := range sceneSymbolPresets {
			m[item.ID] = item.SVG
		}
		return m
	}()
)

// sceneSymbolSVG resolves a non-Bot flat scene-symbol SVG with smooth fallback to "spark".
func sceneSymbolSVG(iconID string) *ui.SVG {
	norm := protocol.NormalizeSceneIcon(iconID)
	if svg, ok := sceneSymbolMap[norm]; ok && svg != nil {
		return svg
	}
	return sceneSymbolMap[protocol.DefaultSceneIcon]
}

// renderIcon routes all UI chrome icons through the unified V6.0 stroke-width="1.6"
// embedded SVG system across macOS, Windows, and Linux to eliminate visual weight
// splitting between SF Symbols and fine-line vector icons.
func renderIcon(_ *ShellUI, _ string, fallback *ui.SVG, size float32, color s.Color) ui.Element {
	return ui.Icon(fallback).Style(s.Size(size), s.TextColor(color), s.NoShrink(true))
}

// renderBorderlessIconBtn creates a V6.0 native borderless toolbar icon button
// (transparent at rest, translucent hover ink wash, Scale(0.98) press, HitSlop(3)).
func renderBorderlessIconBtn[V1, V2 ui.StringValue](sh *ShellUI, label V1, tooltip V2, sfName string, fallback *ui.SVG, boxSize, radius, iconSize float32, active bool, onClick func()) ui.Element {
	fg := s.Palette.TextMuted
	bg := s.Transparent
	if active {
		fg = s.Palette.Text
		bg = sidebarSelectedBg()
	}
	return ui.ButtonBase().
		Label(label).
		Tooltip(tooltip).
		Style(
			s.Size(boxSize),
			s.Radius(radius),
			s.Background(bg),
			s.BorderWidth(0),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.HitSlop(3),
			s.Hover(s.Background(hoverSurfaceColor())),
			pressScaleAttr(),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			renderIcon(sh, sfName, fallback, iconSize, fg)
		})
}

// renderIconButton creates a compact 26x26 r6 borderless micro icon button.
func renderIconButton[V1, V2 ui.StringValue](sh *ShellUI, label V1, tooltip V2, sfName string, fallback *ui.SVG, size float32, active bool, onClick func()) ui.Element {
	return renderBorderlessIconBtn(sh, label, tooltip, sfName, fallback, 26, 6, size, active, onClick)
}

// renderCircleIconBtn creates a V6.0 borderless 28x28 r7 toolbar icon button (or subtle
// floating optical pill when floatingShadow is requested).
func renderCircleIconBtn[V1, V2 ui.StringValue](sh *ShellUI, label V1, tooltip V2, sfName string, fallback *ui.SVG, iconSize float32, active bool, floatingShadow bool, onClick func()) ui.Element {
	if !floatingShadow {
		return renderBorderlessIconBtn(sh, label, tooltip, sfName, fallback, 28, 7, iconSize, active, onClick)
	}

	return ui.ButtonBase().
		Label(label).
		Tooltip(tooltip).
		Style(
			s.Size(30),
			s.Radius(999),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(0.5),
			s.BorderColor(hairlineDefaultColor()),
			elevation2Shadow(),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.HitSlop(3),
			s.Hover(s.Background(hoverSurfaceColor())),
			pressScaleAttr(),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			renderIcon(sh, sfName, fallback, iconSize, s.Palette.Text)
		})
}

// renderSquareIconBtn creates a V6.0 borderless 26x26 r7 footer icon button.
func renderSquareIconBtn[V1, V2 ui.StringValue](sh *ShellUI, label V1, tooltip V2, sfName string, fallback *ui.SVG, iconSize float32, onClick func()) ui.Element {
	return renderBorderlessIconBtn(sh, label, tooltip, sfName, fallback, 26, 7, iconSize, false, onClick)
}

// renderRailIconBtn creates a V6.2 borderless 32x32 r8 minimalist icon button for the compact rail footer.
func renderRailIconBtn[V1, V2 ui.StringValue](sh *ShellUI, label V1, tooltip V2, sfName string, fallback *ui.SVG, iconSize float32, onClick func()) ui.Element {
	return ui.ButtonBase().
		Label(label).
		Tooltip(tooltip).
		Style(
			s.Size(32),
			s.Radius(8),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.HitSlop(2),
			s.Hover(s.Background(hoverSurfaceColor())),
			pressScaleAttr(),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			renderIcon(sh, sfName, fallback, iconSize, s.Palette.TextMuted)
		})
}

func hexToRGBAWithAlpha(hex string, alpha float32) s.Color {
	h := bytes.TrimSpace([]byte(hex))
	if len(h) > 0 && h[0] == '#' {
		h = h[1:]
	}
	if len(h) != 6 {
		return s.RGBA(115, 115, 115, alpha)
	}
	parseByte := func(hi, lo byte) (uint8, bool) {
		nibble := func(b byte) (uint8, bool) {
			switch {
			case b >= '0' && b <= '9':
				return b - '0', true
			case b >= 'a' && b <= 'f':
				return b - 'a' + 10, true
			case b >= 'A' && b <= 'F':
				return b - 'A' + 10, true
			default:
				return 0, false
			}
		}
		a, ok1 := nibble(hi)
		b, ok2 := nibble(lo)
		if !ok1 || !ok2 {
			return 0, false
		}
		return a<<4 | b, true
	}
	r, ok1 := parseByte(h[0], h[1])
	g, ok2 := parseByte(h[2], h[3])
	b, ok3 := parseByte(h[4], h[5])
	if !ok1 || !ok2 || !ok3 {
		return s.RGBA(115, 115, 115, alpha)
	}
	return s.RGBA(r, g, b, alpha)
}

func connectorSoftBgForColorID(colorID string) s.Color {
	p := lookupBotColorPreset(colorID)
	lightAlpha := float32(0.12)
	darkAlpha := float32(0.16)
	if p.ID == "graphite" {
		lightAlpha = 0.08
		darkAlpha = 0.14
	}
	return s.LightDark(
		hexToRGBAWithAlpha(p.LightHex, lightAlpha),
		hexToRGBAWithAlpha(p.DarkIconHex, darkAlpha),
	)
}

// renderConnectorServiceIcon renders a unified dynamic vector badge for V2.6 OAuth connector apps
// (16 scene symbols + 11 dual-mode calibrated colors) and remote MCP services (neutral graphite link badge).
// Sizes follow V5.3 §1.2: 32px (r9) in Admin & Settings, 22px (r6) in Bot Inspector, 18px (r5) in Approval cards.
func renderConnectorServiceIcon(icon, colorID string, boxSize float32) ui.Element {
	svg := svgLink
	fg := botIconColorForID(protocol.DefaultBotAvatarColor)
	bg := connectorSoftBgForColorID(protocol.DefaultBotAvatarColor)

	if len(bytes.TrimSpace([]byte(icon))) > 0 {
		svg = sceneSymbolSVG(icon)
		normColor := protocol.NormalizeBotAvatarColor(colorID)
		fg = botIconColorForID(normColor)
		bg = connectorSoftBgForColorID(normColor)
	}

	iconSize := boxSize * 0.58
	if iconSize < 11 {
		iconSize = 11
	}
	radius := float32(int(boxSize*0.28 + 0.5))
	if boxSize <= 18 {
		radius = 5
	} else if boxSize <= 22 {
		radius = 6
	} else if radius < 6 {
		radius = 6
	}
	return ui.Box().Style(
		s.Size(boxSize),
		s.Radius(radius),
		s.Background(bg),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	).Children(func() {
		ui.Icon(svg).Style(s.Size(iconSize), s.TextColor(fg), s.NoShrink(true))
	})
}

// renderObsidianCloverMark renders the unified V6.0 Scheme A "Obsidian Clover"
// brand mark (pixel-identical to the OS application icon) across Login (48px),
// Settings -> About & Updates (40px), and Windows custom titlebar (20px).
func renderObsidianCloverMark(boxSize float32, shOpt ...*ShellUI) ui.Element {
	var sh *ShellUI
	if len(shOpt) > 0 {
		sh = shOpt[0]
	}
	// The 1024px master includes 9.8% macOS HIG margin; scaling the image slightly
	// inside an overflow-clipped squircle frame makes small in-app marks (20/40/48px)
	// align tightly to the exact requested visual boxSize without extra outer dead space.
	imgSize := boxSize / 0.805
	radius := boxSize * 0.225
	bmp := appBrandBitmap()
	return ui.Box().Label(trFn(sh, "a11y.brand_mark")).Style(
		s.Size(boxSize),
		s.Radius(radius),
		s.Overflow(s.Clip),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	).Children(func() {
		if bmp != nil {
			ui.Image(bmp).
				Fit(ui.Cover).
				Style(s.Size(imgSize), s.NoShrink(true))
			return
		}
		// Defensive fallback if bitmap decoding is unavailable.
		ui.Box().Style(
			s.Size(boxSize),
			s.Radius(radius),
			s.Background(s.Hex("#1A1A1D")),
		)
	})
}

// renderBrandBadge renders the unified V6.0 Obsidian Clover brand emblem.
func renderBrandBadge(sh *ShellUI, boxSize float32) {
	renderObsidianCloverMark(boxSize, sh)
}
