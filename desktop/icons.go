package main

import (
	"embed"
	"fmt"
	"strings"
	"sync"

	"github.com/egoist/mygo/plugins/sfsymbols"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

//go:embed assets/icons/*.svg assets/icon.svg
var embeddedIconsFS embed.FS

func mustLoadEmbeddedSVG(path string) *ui.SVG {
	raw, err := embeddedIconsFS.ReadFile(path)
	if err != nil {
		panic("load embedded svg " + path + ": " + err.Error())
	}
	return ui.MustParseSVG(raw)
}

var (
	svgBrandLogo    = mustLoadEmbeddedSVG("assets/icon.svg")
	svgPlus         = mustLoadEmbeddedSVG("assets/icons/plus.svg")
	svgSearch       = mustLoadEmbeddedSVG("assets/icons/search.svg")
	svgSettings     = mustLoadEmbeddedSVG("assets/icons/settings.svg")
	svgShield       = mustLoadEmbeddedSVG("assets/icons/shield.svg")
	svgLogout       = mustLoadEmbeddedSVG("assets/icons/logout.svg")
	svgPanelLeft    = mustLoadEmbeddedSVG("assets/icons/panel-left.svg")
	svgPanelRight   = mustLoadEmbeddedSVG("assets/icons/panel-right.svg")
	svgArrowUp      = mustLoadEmbeddedSVG("assets/icons/arrow-up.svg")
	svgArrowDown    = mustLoadEmbeddedSVG("assets/icons/arrow-down.svg")
	svgStopSquare   = mustLoadEmbeddedSVG("assets/icons/square.svg")
	svgPin          = mustLoadEmbeddedSVG("assets/icons/pin.svg")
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

	svgBrandStar = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="currentColor"><path d="M12 3.5c1.1 4.1 4.4 7.4 8.5 8.5-4.1 1.1-7.4 4.4-8.5 8.5-1.1-4.1-4.4-7.4-8.5-8.5 4.1-1.1 7.4-4.4 8.5-8.5Z"/></svg>`))
	svgMiniStar  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="currentColor"><path d="M12 2l2.9 6.6 7.1.6-5.4 4.7 1.6 7-6.2-3.7-6.2 3.7 1.6-7L2 9.2l7.1-.6L12 2z"/></svg>`))
)

var (
	geoSVGMu    sync.Mutex
	geoSVGCache = map[string]*ui.SVG{}
)

// botGeometricSVG builds and caches a multi-color geometric Bot avatar SVG matching the V4.1 spec
// (6 geometric character shapes with crisp white eyes).
func botGeometricSVG(shape, colorHex string) *ui.SVG {
	if !strings.HasPrefix(colorHex, "#") || len(colorHex) != 7 {
		colorHex = "#169A56"
	}
	key := shape + ":" + strings.ToUpper(colorHex)
	geoSVGMu.Lock()
	if cached, ok := geoSVGCache[key]; ok {
		geoSVGMu.Unlock()
		return cached
	}
	geoSVGMu.Unlock()

	const eyes = `<rect x="11.5" y="13" width="2.4" height="6" rx="1.2" fill="#FFFFFF"/><rect x="17.2" y="13" width="2.4" height="6" rx="1.2" fill="#FFFFFF"/>`
	var body string
	switch shape {
	case "clover":
		body = fmt.Sprintf(
			`<circle cx="16" cy="9.5" r="6" fill="%s"/><circle cx="16" cy="22.5" r="6" fill="%s"/><circle cx="9.5" cy="16" r="6" fill="%s"/><circle cx="22.5" cy="16" r="6" fill="%s"/><circle cx="16" cy="16" r="6" fill="%s"/>%s`,
			colorHex, colorHex, colorHex, colorHex, colorHex, eyes,
		)
	case "hex":
		body = fmt.Sprintf(
			`<g transform="rotate(14 16 16)"><path d="M16 3.5 26.5 9.5v13L16 28.5 5.5 22.5v-13Z" stroke="%s" stroke-width="3" stroke-linejoin="round" fill="%s"/>%s</g>`,
			colorHex, colorHex, eyes,
		)
	case "blob":
		body = fmt.Sprintf(
			`<path d="M10.5 5.5c5.8-2.4 13.5 1.8 16 8.3 2.3 6-.6 12.2-6.8 13.4-6.4 1.2-13.5-2.6-14.4-9.2-.8-5.5 1.2-10.8 5.2-12.5Z" fill="%s"/>%s`,
			colorHex, eyes,
		)
	case "star":
		body = fmt.Sprintf(
			`<path d="M16 3c2.2 0 3 3.8 5 4.9 2 1.1 5.6-.7 6.7 1.3 1.1 2-1.8 4.8-1.8 6.8s2.9 4.8 1.8 6.8c-1.1 2-4.7.2-6.7 1.3-2 1.1-2.8 4.9-5 4.9s-3-3.8-5-4.9c-2-1.1-5.6.7-6.7-1.3-1.1-2 1.8-4.8 1.8-6.8S3.2 11.2 4.3 9.2c1.1-2 4.7-.2 6.7-1.3C13 6.8 13.8 3 16 3Z" fill="%s"/>%s`,
			colorHex, eyes,
		)
	case "heart":
		body = fmt.Sprintf(
			`<g transform="rotate(-10 16 16)"><path d="M16 26.5S5.5 20.2 5.5 12.4C5.5 8.5 8.5 5.8 12 5.8c2 0 3.5 1 4 2.2.5-1.2 2-2.2 4-2.2 3.5 0 6.5 2.7 6.5 6.6 0 7.8-10.5 14.1-10.5 14.1Z" fill="%s"/>%s</g>`,
			colorHex, eyes,
		)
	default: // "tile"
		body = fmt.Sprintf(
			`<g transform="rotate(-12 16 16)"><rect x="4" y="4" width="24" height="24" rx="7" fill="%s"/>%s</g>`,
			colorHex, eyes,
		)
	}

	raw := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="32" height="32" viewBox="0 0 32 32">%s</svg>`, body)
	parsed := ui.MustParseSVG([]byte(raw))

	geoSVGMu.Lock()
	geoSVGCache[key] = parsed
	geoSVGMu.Unlock()
	return parsed
}

// renderIcon renders Apple SF Symbols on macOS with automatic embedded Lucide SVG fallback,
// and directly renders the embedded Lucide SVG on Windows / other platforms.
func renderIcon(sh *ShellUI, sfName string, fallback *ui.SVG, size float32, color s.Color) ui.Element {
	if sh != nil && sh.IsMacOS() && sfName != "" {
		return ui.Untrack(func() ui.Element {
			return sfsymbols.Symbol(sfName).
				Size(size).
				Color(color).
				Fallback(fallback).Element
		})
	}
	return ui.Icon(fallback).Style(s.Size(size), s.TextColor(color))
}

// renderIconButton creates a compact borderless micro icon button with subtle press feedback.
func renderIconButton(sh *ShellUI, label, tooltip, sfName string, fallback *ui.SVG, size float32, active bool, onClick func()) ui.Element {
	radius := float32(6)
	if sh != nil && sh.IsMacOS() {
		radius = 999
	}
	fg := s.Palette.TextMuted
	bg := s.Transparent
	if active {
		fg = s.Palette.Text
		bg = hoverSurfaceColor()
	}
	return ui.ButtonBase().
		Label(label).
		Tooltip(tooltip).
		Style(
			s.Size(26),
			s.Radius(radius),
			s.Background(bg),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.Hover(s.Background(hoverSurfaceColor())),
			s.Pressed(s.Scale(0.92)),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			renderIcon(sh, sfName, fallback, size, fg)
		})
}

// renderCircleIconBtn creates a V4.1 32x32 crisp circular white-outlined icon button.
func renderCircleIconBtn(sh *ShellUI, label, tooltip, sfName string, fallback *ui.SVG, iconSize float32, active bool, floatingShadow bool, onClick func()) ui.Element {
	borderCol := btnBorderColor()
	if active {
		borderCol = textTertiaryColor()
	}
	btn := ui.ButtonBase().
		Label(label).
		Tooltip(tooltip).
		Style(
			s.Size(32),
			s.Radius(999),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(1),
			s.BorderColor(borderCol),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.Hover(s.Background(hoverSurfaceColor())),
			s.Pressed(s.Scale(0.93)),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick)
	if floatingShadow {
		btn.Style(floatingPillShadow())
	}
	return btn.Children(func() {
		renderIcon(sh, sfName, fallback, iconSize, s.Palette.Text)
	})
}

// renderSquareIconBtn creates a V4.1 30x30 rounded-square white-outlined icon button (bottom-right footer).
func renderSquareIconBtn(sh *ShellUI, label, tooltip, sfName string, fallback *ui.SVG, iconSize float32, onClick func()) ui.Element {
	return ui.ButtonBase().
		Label(label).
		Tooltip(tooltip).
		Style(
			s.Size(30),
			s.Radius(9),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(1),
			s.BorderColor(btnBorderColor()),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.Hover(s.Background(hoverSurfaceColor())),
			s.Pressed(s.Scale(0.93)),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			renderIcon(sh, sfName, fallback, iconSize, s.Palette.Text)
		})
}

// renderBrandBadge renders the V4.1 crisp circular Fairy 4-point star emblem.
func renderBrandBadge(_ *ShellUI, boxSize float32) {
	iconSize := boxSize * 0.50
	if iconSize < 10 {
		iconSize = 10
	}
	ui.Box().Style(
		s.Size(boxSize),
		s.Radius(999),
		s.Background(s.LightDark(s.Hex("#141416"), s.Hex("#F2F2F5"))),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	).Children(func() {
		ui.Icon(svgBrandStar).Style(
			s.Size(iconSize),
			s.TextColor(s.LightDark(s.Hex("#FFFFFF"), s.Hex("#131316"))),
		)
	})
}

// renderSidebarBrandCenterpiece renders the centered 48px Fairy mark + amber star badge + "Fairy" title.
func renderSidebarBrandCenterpiece(sh *ShellUI) {
	ui.Column().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Padding(10, 12, 14, 12),
		s.Gap(7),
		s.NoShrink(true),
	).Children(func() {
		ui.Box().Style(
			s.Size(48),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Hover(s.Scale(1.05)),
			ui.Animate(&ui.Transition{Pose: true, Animation: animPop200}),
		).Children(func() {
			renderBrandBadge(sh, 48)
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Right(-2),
				s.Bottom(-1),
				s.Size(16),
				s.Radius(999),
				s.Background(s.Hex("#F59E0B")),
				s.BorderWidth(2),
				s.BorderColor(sidebarSurfaceColor()),
				s.Align(s.Center),
				s.Justify(s.Center),
			).Children(func() {
				ui.Icon(svgMiniStar).Style(s.Size(8.5), s.TextColor(s.Hex("#FFFFFF")))
			})
		})
		ui.Text("Fairy").Style(
			s.FontSize(12.5),
			s.FontWeight(s.Medium),
			s.TextColor(s.Palette.TextMuted),
		)
	})
}
