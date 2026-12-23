package main

import (
	"embed"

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
	svgPanelRight   = mustLoadEmbeddedSVG("assets/icons/panel-right.svg")
	svgArrowUp      = mustLoadEmbeddedSVG("assets/icons/arrow-up.svg")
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
)

// renderIcon renders Apple SF Symbols on macOS with automatic embedded Lucide SVG fallback,
// and directly renders the embedded 1.5px Lucide SVG on Windows / other platforms.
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

// renderIconButton creates a borderless native icon button (circular pill on macOS, 5px square on Win11).
func renderIconButton(sh *ShellUI, label, tooltip, sfName string, fallback *ui.SVG, size float32, active bool, onClick func()) ui.Element {
	radius := float32(5)
	if sh != nil && sh.IsMacOS() {
		radius = 999
	}
	fg := s.Palette.TextMuted
	bg := s.Transparent
	if active {
		fg = s.Palette.Accent
		bg = s.Palette.Selection
	}
	return ui.ButtonBase().
		Label(label).
		Tooltip(tooltip).
		Style(
			s.Size(28),
			s.Radius(radius),
			s.Background(bg),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Hover(s.Background(s.Palette.SurfaceHover)),
			s.Pressed(s.Background(s.Palette.SurfacePressed)),
		).
		OnClick(onClick).
		Children(func() {
			renderIcon(sh, sfName, fallback, size, fg)
		})
}

// renderBrandBadge renders the clean Fairy sparkle app badge (macOS 11px / Windows 8px radius).
func renderBrandBadge(sh *ShellUI, boxSize float32) {
	rad := float32(8)
	if sh != nil && sh.IsMacOS() {
		rad = boxSize * 0.275
	}
	ui.Box().Style(
		s.Size(boxSize),
		s.Radius(rad),
		s.Background(s.Hex("#2563EB")),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	).Children(func() {
		renderIcon(sh, "sparkles", svgSparkles, boxSize*0.52, s.Hex("#FFFFFF"))
	})
}
