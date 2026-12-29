package main

import (
	"bytes"
	"embed"
	"image"
	"image/color"
	"image/png"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo/plugins/sfsymbols"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

//go:embed assets/icons/*.svg assets/avatars/*.svg assets/icon.svg assets/icon.png
var embeddedIconsFS embed.FS

var (
	trayIconOnce  sync.Once
	trayIconBytes []byte
)

// trayIconPNG returns a valid 32x32 RGBA PNG byte slice suitable for system tray icons
// on macOS, Windows, and Linux (CGO-free pure Go downscaling from embedded assets/icon.png).
func trayIconPNG() []byte {
	trayIconOnce.Do(func() {
		raw, err := embeddedIconsFS.ReadFile("assets/icon.png")
		if err != nil || len(raw) == 0 {
			return
		}
		src, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			trayIconBytes = raw
			return
		}
		const targetSize = 32
		sb := src.Bounds()
		if sb.Dx() <= 0 || sb.Dy() <= 0 {
			trayIconBytes = raw
			return
		}
		dst := image.NewRGBA(image.Rect(0, 0, targetSize, targetSize))
		for dy := 0; dy < targetSize; dy++ {
			sy0 := sb.Min.Y + (dy*sb.Dy())/targetSize
			sy1 := sb.Min.Y + ((dy+1)*sb.Dy())/targetSize
			if sy1 <= sy0 {
				sy1 = sy0 + 1
			}
			for dx := 0; dx < targetSize; dx++ {
				sx0 := sb.Min.X + (dx*sb.Dx())/targetSize
				sx1 := sb.Min.X + ((dx+1)*sb.Dx())/targetSize
				if sx1 <= sx0 {
					sx1 = sx0 + 1
				}
				var rSum, gSum, bSum, aSum, count uint64
				for sy := sy0; sy < sy1 && sy < sb.Max.Y; sy++ {
					for sx := sx0; sx < sx1 && sx < sb.Max.X; sx++ {
						r, g, b, a := src.At(sx, sy).RGBA()
						rSum += uint64(r)
						gSum += uint64(g)
						bSum += uint64(b)
						aSum += uint64(a)
						count++
					}
				}
				if count > 0 {
					dst.SetRGBA(dx, dy, color.RGBA{
						R: uint8((rSum / count) >> 8),
						G: uint8((gSum / count) >> 8),
						B: uint8((bSum / count) >> 8),
						A: uint8((aSum / count) >> 8),
					})
				}
			}
		}
		var out bytes.Buffer
		if err := png.Encode(&out, dst); err != nil {
			trayIconBytes = raw
			return
		}
		trayIconBytes = out.Bytes()
	})
	return append([]byte(nil), trayIconBytes...)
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
	svgBrandLogo    = mustLoadEmbeddedSVG("assets/icon.svg")
	svgPlus         = mustLoadEmbeddedSVG("assets/icons/plus.svg")
	svgSearch       = mustLoadEmbeddedSVG("assets/icons/search.svg")
	svgSettings     = mustLoadEmbeddedSVG("assets/icons/settings.svg")
	svgShield       = mustLoadEmbeddedSVG("assets/icons/shield.svg")
	svgLogout       = mustLoadEmbeddedSVG("assets/icons/logout.svg")
	svgArrowUp      = mustLoadEmbeddedSVG("assets/icons/arrow-up.svg")
	svgArrowDown    = mustLoadEmbeddedSVG("assets/icons/arrow-down.svg")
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

	svgBrandStar = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="currentColor"><path d="M12 3.5c1.1 4.1 4.4 7.4 8.5 8.5-4.1 1.1-7.4 4.4-8.5 8.5-1.1-4.1-4.4-7.4-8.5-8.5 4.1-1.1 7.4-4.4 8.5-8.5Z"/></svg>`))
	svgEye       = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></svg>`))
	svgEyeOff    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M10.733 5.076a10.744 10.744 0 0 1 11.205 6.575 1 1 0 0 1 0 .696 10.747 10.747 0 0 1-1.444 2.49"/><path d="M14.084 14.158a3 3 0 0 1-4.242-4.242"/><path d="M17.479 17.499a10.75 10.75 0 0 1-15.417-5.151 1 1 0 0 1 0-.696 10.75 10.75 0 0 1 4.446-5.143"/><path d="m2 2 20 20"/></svg>`))
	svgImageFile      = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="18" height="18" x="3" y="3" rx="2" ry="2"/><circle cx="9" cy="9" r="2"/><path d="m21 15-3.086-3.086a2 2 0 0 0-2.828 0L6 21"/></svg>`))
	svgFileDoc        = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M14 2v4a2 2 0 0 0 2 2h4"/></svg>`))
	svgFolder    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/></svg>`))
	svgLink      = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"/><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"/></svg>`))

	// 16 pure-path flat scene-symbol SVGs for non-Bot UI (OAuth connectors, summary_card, approval badges, login brand mark).
	// Strictly decoupled from the 14 V2.17 3D Bot avatar shapes (bot3DShapePresets).
	sceneSymbolPresets = []sceneSymbolPreset{
		{ID: "spark", Name: "综合", SVG: mustLoadEmbeddedSVG("assets/avatars/spark.svg")},
		{ID: "terminal", Name: "编程", SVG: mustLoadEmbeddedSVG("assets/avatars/terminal.svg")},
		{ID: "feather", Name: "写作", SVG: mustLoadEmbeddedSVG("assets/avatars/feather.svg")},
		{ID: "book", Name: "阅读", SVG: mustLoadEmbeddedSVG("assets/avatars/book.svg")},
		{ID: "compass", Name: "探索", SVG: mustLoadEmbeddedSVG("assets/avatars/compass.svg")},
		{ID: "bolt", Name: "速答", SVG: mustLoadEmbeddedSVG("assets/avatars/bolt.svg")},
		{ID: "coffee", Name: "日常", SVG: mustLoadEmbeddedSVG("assets/avatars/coffee.svg")},
		{ID: "bulb", Name: "灵感", SVG: mustLoadEmbeddedSVG("assets/avatars/bulb.svg")},
		{ID: "globe", Name: "翻译", SVG: mustLoadEmbeddedSVG("assets/avatars/globe.svg")},
		{ID: "calendar", Name: "日程", SVG: mustLoadEmbeddedSVG("assets/avatars/calendar.svg")},
		{ID: "chart", Name: "数据", SVG: mustLoadEmbeddedSVG("assets/avatars/chart.svg")},
		{ID: "wallet", Name: "财务", SVG: mustLoadEmbeddedSVG("assets/avatars/wallet.svg")},
		{ID: "plane", Name: "旅行", SVG: mustLoadEmbeddedSVG("assets/avatars/plane.svg")},
		{ID: "heart", Name: "健康", SVG: mustLoadEmbeddedSVG("assets/avatars/heart.svg")},
		{ID: "music", Name: "创意", SVG: mustLoadEmbeddedSVG("assets/avatars/music.svg")},
		{ID: "briefcase", Name: "工作", SVG: mustLoadEmbeddedSVG("assets/avatars/briefcase.svg")},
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

// renderRailIconBtn creates a V4.2 borderless 36x36 minimalist icon button for the 88px compact rail footer.
func renderRailIconBtn(sh *ShellUI, label, tooltip, sfName string, fallback *ui.SVG, iconSize float32, onClick func()) ui.Element {
	return ui.ButtonBase().
		Label(label).
		Tooltip(tooltip).
		Style(
			s.Size(36),
			s.Radius(10),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.Hover(s.Background(sidebarHoverColor())),
			s.Pressed(s.Scale(0.93)),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			renderIcon(sh, sfName, fallback, iconSize, s.Palette.TextMuted)
		})
}

func hexToRGBAWithAlpha(hex string, alpha float32) s.Color {
	h := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(h) != 6 {
		return s.RGBA(115, 115, 115, alpha)
	}
	r, err1 := strconv.ParseUint(h[0:2], 16, 8)
	g, err2 := strconv.ParseUint(h[2:4], 16, 8)
	b, err3 := strconv.ParseUint(h[4:6], 16, 8)
	if err1 != nil || err2 != nil || err3 != nil {
		return s.RGBA(115, 115, 115, alpha)
	}
	return s.RGBA(uint8(r), uint8(g), uint8(b), alpha)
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

	if strings.TrimSpace(icon) != "" {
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

// renderBrandBadge renders the V4.1 crisp circular Fairy 4-point star emblem.
func renderBrandBadge(_ *ShellUI, boxSize float32) {
	iconSize := boxSize * 0.50
	if iconSize < 10 {
		iconSize = 10
	}
	ui.Box().Style(
		s.Size(boxSize),
		s.Radius(999),
		s.Background(s.LightDark(s.Hex("#171717"), s.Hex("#F2F2F2"))),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	).Children(func() {
		ui.Icon(svgBrandStar).Style(
			s.Size(iconSize),
			s.TextColor(s.LightDark(s.Hex("#FFFFFF"), s.Hex("#141414"))),
		)
	})
}
