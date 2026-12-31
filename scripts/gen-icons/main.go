// Command gen-icons deterministically generates Fairy V6.0 "Obsidian Clover"
// cross-platform application icons, macOS menu bar template icon, multi-size
// Windows .ico, Linux PNGs, and pure-Go Windows COFF .syso resource objects.
//
// Zero CGO, zero external binary dependencies; run via `make desktop-icons`
// or verify byte-for-byte reproducibility via `go run ./scripts/gen-icons --verify`.
package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

const (
	appName       = "Fairy"
	appIdentifier = "com.eloxt.fairy"
	appCopyright  = "Copyright © 2026 Fairy"
	appPublisher  = "Fairy"
)

var windowsIconSizes = []int{16, 24, 32, 48, 64, 128, 256}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fatalf("%v", err)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("gen-icons", flag.ContinueOnError)
	verify := fs.Bool("verify", false, "verify on-disk icon assets match deterministic generator output")
	repoFlag := fs.String("repo", ".", "path to repository root (for -target desktop)")
	targetFlag := fs.String("target", "desktop", "icon target: desktop (default) or macos (Assets.xcassets)")
	outFlag := fs.String("out", "", "output directory for -target macos (e.g. path/to/Assets.xcassets)")
	sourceFlag := fs.String("source", "", "optional source PNG path for -target macos (defaults to analytical SDF renderer)")
	menubarFlag := fs.Bool("menubar", true, "include MenubarTemplateIcon.imageset for -target macos")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	target, err := validateTargetMode(*targetFlag)
	if err != nil {
		return err
	}

	if target == "macos" {
		outDir := strings.TrimSpace(*outFlag)
		if outDir == "" {
			return fmt.Errorf("-out is required when -target macos is specified")
		}
		absOut, err := filepath.Abs(outDir)
		if err != nil {
			return fmt.Errorf("resolve -out dir: %w", err)
		}
		artifacts, err := generateMacOSAssets(*sourceFlag, *menubarFlag)
		if err != nil {
			return fmt.Errorf("generate macOS icons: %w", err)
		}
		return writeOrVerifyArtifacts(absOut, artifacts, *verify, "target=macos")
	}

	repoRoot, err := filepath.Abs(*repoFlag)
	if err != nil {
		return fmt.Errorf("resolve repo root: %w", err)
	}
	versionBytes, err := os.ReadFile(filepath.Join(repoRoot, "VERSION"))
	if err != nil {
		return fmt.Errorf("read VERSION: %w", err)
	}
	version := strings.TrimSpace(string(versionBytes))
	if version == "" {
		version = "2.5.0"
	}

	artifacts, err := generateAll(version)
	if err != nil {
		return fmt.Errorf("generate icons: %w", err)
	}
	return writeOrVerifyArtifacts(repoRoot, artifacts, *verify, "version="+version)
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "gen-icons: "+format+"\n", args...)
	os.Exit(1)
}

type artifact struct {
	relPath string
	data    []byte
}

func generateAll(version string) ([]artifact, error) {
	svgBytes := []byte(renderMasterSVG())

	// 1. Master 1024x1024 RGBA PNG (Apple macOS HIG 824x824 safe frame, rx~185).
	masterImg := renderAppIcon(1024, 4, true)
	masterPNG, err := encodePNG(masterImg)
	if err != nil {
		return nil, fmt.Errorf("encode icon.png: %w", err)
	}

	// 2. Linux 512x512 and 256x256 PNGs.
	png512, err := encodePNG(renderAppIcon(512, 4, true))
	if err != nil {
		return nil, fmt.Errorf("encode icon_512.png: %w", err)
	}
	png256, err := encodePNG(renderAppIcon(256, 6, true))
	if err != nil {
		return nil, fmt.Errorf("encode icon_256.png: %w", err)
	}

	// 3. macOS 32x32 (@2x 16pt) pure black + alpha hollow-eye template tray icon.
	trayTemplatePNG, err := encodePNG(renderTrayTemplate(32, 16))
	if err != nil {
		return nil, fmt.Errorf("encode tray-template.png: %w", err)
	}

	// 4. Windows/Linux 32x32 high-contrast full-color Obsidian Clover tray icon.
	trayColorPNG, err := encodePNG(renderAppIcon(32, 16, false))
	if err != nil {
		return nil, fmt.Errorf("encode tray-color.png: %w", err)
	}

	// 5. Multi-size Windows icon.ico (16, 24, 32, 48, 64, 128 DIB BMP + 256 PNG).
	icoBytes, err := buildWindowsICO()
	if err != nil {
		return nil, fmt.Errorf("build icon.ico: %w", err)
	}

	// 6. Pure-Go Windows COFF .syso resource objects (amd64 + arm64).
	sysoAMD64, err := buildWinResSyso("amd64", version, icoBytes)
	if err != nil {
		return nil, fmt.Errorf("build rsrc_windows_amd64.syso: %w", err)
	}
	sysoARM64, err := buildWinResSyso("arm64", version, icoBytes)
	if err != nil {
		return nil, fmt.Errorf("build rsrc_windows_arm64.syso: %w", err)
	}

	return []artifact{
		{relPath: "desktop/assets/icon.svg", data: svgBytes},
		{relPath: "desktop/assets/icon.png", data: masterPNG},
		{relPath: "desktop/assets/icon_512.png", data: png512},
		{relPath: "desktop/assets/icon_256.png", data: png256},
		{relPath: "desktop/assets/tray-template.png", data: trayTemplatePNG},
		{relPath: "desktop/assets/tray-color.png", data: trayColorPNG},
		{relPath: "desktop/assets/icon.ico", data: icoBytes},
		{relPath: "desktop/rsrc_windows_amd64.syso", data: sysoAMD64},
		{relPath: "desktop/rsrc_windows_arm64.syso", data: sysoARM64},
	}, nil
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// --- Analytical SDF Geometry for Scheme A: Obsidian Clover ---
// All coordinates are expressed in the 1024x1024 canonical design space.

const (
	cloverRollDeg = 12.0
	cloverRollRad = cloverRollDeg * math.Pi / 180.0
)

var (
	cloverCos = math.Cos(-cloverRollRad) // inverse rotation for sampling
	cloverSin = math.Sin(-cloverRollRad)
)

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func smoothstep(edge0, edge1, x float64) float64 {
	t := clamp01((x - edge0) / (edge1 - edge0))
	return t * t * (3 - 2*t)
}

func lerp(a, b, t float64) float64 {
	return a + (b-a)*t
}

func smin(a, b, k float64) float64 {
	if k <= 0 {
		return math.Min(a, b)
	}
	h := clamp01(0.5 + 0.5*(b-a)/k)
	return lerp(b, a, h) - k*h*(1-h)
}

// sdSquircle computes a smooth continuous-curvature Apple-style squircle SDF
// centered at (0,0) with half-extent halfSize and nominal corner radius r.
func sdSquircle(px, py, halfSize, r float64) float64 {
	ax := math.Abs(px)
	ay := math.Abs(py)
	// Blend classic rounded-box distance with Lp=5 superellipse near corners
	// for authentic Apple continuous corner curvature while matching 824x824 rx=185.
	bx := ax - (halfSize - r)
	by := ay - (halfSize - r)
	qx := math.Max(bx, 0)
	qy := math.Max(by, 0)
	dBox := math.Hypot(qx, qy) + math.Min(math.Max(bx, by), 0) - r

	const p = 5.0
	nx := ax / halfSize
	ny := ay / halfSize
	lp := math.Pow(math.Pow(nx, p)+math.Pow(ny, p), 1.0/p)
	dSuper := (lp - 1.0) * halfSize
	return lerp(dBox, dSuper, 0.35)
}

// sdClover matches Fairy's signature 3D Bot avatar clover SDF (desktop/bot_avatar_3d.go:326-330):
// 4 plump symmetric lobes smoothly bridged into a full center, rotated +12 deg clockwise.
func sdClover(px, py, scale float64) float64 {
	// Rotate into clover-local coordinates (+12° clockwise screen rotation).
	lx := (px*cloverCos - py*cloverSin) / scale
	ly := (px*cloverSin + py*cloverCos) / scale
	qx := math.Abs(lx)
	qy := math.Abs(ly)
	dLobe := math.Hypot(qx-0.32, qy-0.32) - 0.46
	dCenter := math.Hypot(lx, ly) - 0.46
	return smin(dLobe, dCenter, 0.14) * scale
}

// sdVerticalCapsule computes a vertical pill SDF centered at (cx, cy) with
// total width w, total height h, and corner radius rx = w/2.
func sdVerticalCapsule(px, py, cx, cy, w, h float64) float64 {
	r := w * 0.5
	halfSeg := math.Max(0, h*0.5-r)
	dx := px - cx
	dy := math.Abs(py-cy) - halfSeg
	if dy < 0 {
		dy = 0
	}
	return math.Hypot(dx, dy) - r
}

// sdObsidianEyes returns the signed distance to the pair of vertical pill eyes
// in 1024px canonical coordinates (60x134px, rx=30, center spacing 116px).
func sdObsidianEyes(px, py, eyeScale float64) float64 {
	halfSpacing := 58.0 * eyeScale // 116 / 2
	w := 60.0 * eyeScale
	h := 134.0 * eyeScale
	dL := sdVerticalCapsule(px, py, -halfSpacing, 0, w, h)
	dR := sdVerticalCapsule(px, py, +halfSpacing, 0, w, h)
	return math.Min(dL, dR)
}

type rgbaF struct {
	r, g, b, a float64 // straight-alpha channels in [0, 1]
}

// over composites src over dst using standard premultiplied Porter-Duff source-over.
func over(dst, src rgbaF) rgbaF {
	outA := src.a + dst.a*(1-src.a)
	if outA <= 1e-9 {
		return rgbaF{}
	}
	r := (src.r*src.a + dst.r*dst.a*(1-src.a)) / outA
	g := (src.g*src.a + dst.g*dst.a*(1-src.a)) / outA
	b := (src.b*src.a + dst.b*dst.a*(1-src.a)) / outA
	return rgbaF{r: r, g: g, b: b, a: outA}
}

// renderAppIcon renders Scheme A: Obsidian Clover at the requested pixel size
// using ss x ss analytical supersampling.
// When higMargin is true (macOS/Linux master), uses Apple HIG 824/1024 safe frame.
// When higMargin is false (small Windows/Linux tray & ICO small frames), uses a
// slightly fuller 912/1024 frame so 16-32px icons stay crisp and prominent.
func renderAppIcon(size, ss int, higMargin bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	halfChassis := 412.0 // 824 / 2
	cornerR := 185.0
	cloverScale := 288.0 // plump clover spanning ~544px inside 824px obsidian chassis
	eyeScale := 1.0
	rimWidth := 4.0
	shadowDY := 18.0
	shadowBlur := 20.0

	if !higMargin {
		// Tighter frame for 16-48px Windows/Linux tray & taskbar clarity.
		halfChassis = 456.0
		cornerR = 205.0
		cloverScale = 326.0
		eyeScale = 1.14
		rimWidth = 8.0
	}

	pxPerDesign := float64(size) / 1024.0
	aaDesign := 0.75 / pxPerDesign // crisp 0.75px analytical AA feather

	invSS := 1.0 / float64(ss)
	samples := float64(ss * ss)

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var accR, accG, accB, accA float64
			for sy := 0; sy < ss; sy++ {
				fy := (float64(y) + (float64(sy)+0.5)*invSS) * (1024.0 / float64(size))
				py := fy - 512.0
				for sx := 0; sx < ss; sx++ {
					fx := (float64(x) + (float64(sx)+0.5)*invSS) * (1024.0 / float64(size))
					px := fx - 512.0

					col := sampleObsidianClover(px, py, halfChassis, cornerR, cloverScale, eyeScale, rimWidth, shadowDY, shadowBlur, aaDesign)
					// Accumulate premultiplied for correct subpixel alpha filtering.
					accR += col.r * col.a
					accG += col.g * col.a
					accB += col.b * col.a
					accA += col.a
				}
			}
			a := accA / samples
			if a <= 1e-6 {
				continue
			}
			r := clamp01(accR / accA)
			g := clamp01(accG / accA)
			b := clamp01(accB / accA)
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(math.Round(r * 255)),
				G: uint8(math.Round(g * 255)),
				B: uint8(math.Round(b * 255)),
				A: uint8(math.Round(clamp01(a) * 255)),
			})
		}
	}
	return img
}

func sampleObsidianClover(px, py, halfChassis, cornerR, cloverScale, eyeScale, rimWidth, shadowDY, shadowBlur, aa float64) rgbaF {
	dBase := sdSquircle(px, py, halfChassis, cornerR)
	baseCov := 1.0 - smoothstep(-aa, aa, dBase)
	if baseCov <= 1e-6 {
		return rgbaF{}
	}

	// 1. Velvet obsidian vertical gradient: #28282C (top) -> #111113 (bottom).
	tY := clamp01((py + halfChassis) / (2.0 * halfChassis))
	bgR := lerp(0x28/255.0, 0x11/255.0, tY)
	bgG := lerp(0x28/255.0, 0x11/255.0, tY)
	bgB := lerp(0x2C/255.0, 0x13/255.0, tY)
	// Subtle top specular bloom for velvety obsidian depth.
	radTop := math.Hypot(px/(halfChassis*1.05), (py+halfChassis*0.72)/(halfChassis*0.95))
	bloom := math.Exp(-radTop*radTop*2.6) * 0.032
	cur := rgbaF{
		r: clamp01(bgR + bloom),
		g: clamp01(bgG + bloom),
		b: clamp01(bgB + bloom*1.12),
		a: 1.0,
	}

	// 2. Cool silver inner specular rim (4px @ 1024px): top 0.26 -> mid 0.04 -> bottom 0.08.
	if dBase > -(rimWidth+aa) && dBase < aa {
		innerEdge := smoothstep(-(rimWidth + aa), -(rimWidth - aa), dBase)
		outerEdge := 1.0 - smoothstep(-aa, aa, dBase)
		rimCov := innerEdge * outerEdge
		var rimAlpha float64
		if tY < 0.52 {
			rimAlpha = lerp(0.26, 0.04, tY/0.52)
		} else {
			rimAlpha = lerp(0.04, 0.08, (tY-0.52)/0.48)
		}
		cur = over(cur, rgbaF{r: 0.94, g: 0.96, b: 1.0, a: rimCov * rimAlpha})
	}

	// 3. Soft contact shadow beneath the clover (dy: 18, blur: 20, #000 45%).
	dShadow := sdClover(px, py-shadowDY, cloverScale)
	if dShadow < shadowBlur*2.8 {
		// Smooth analytical approximation to gaussian-blurred silhouette.
		sCov := 1.0 - smoothstep(-shadowBlur*0.9, shadowBlur*1.85, dShadow)
		cur = over(cur, rgbaF{r: 0, g: 0, b: 0, a: sCov * 0.45})
	}

	// 4. Porcelain-white clover sculpture (+12 deg clockwise): #FFFFFF -> #E7E7EB.
	dClover := sdClover(px, py, cloverScale)
	cloverCov := 1.0 - smoothstep(-aa, aa, dClover)
	if cloverCov > 1e-6 {
		cTY := clamp01((py + cloverScale*0.95) / (cloverScale * 1.9))
		cR := lerp(0xFF/255.0, 0xE7/255.0, cTY)
		cG := lerp(0xFF/255.0, 0xE7/255.0, cTY)
		cB := lerp(0xFF/255.0, 0xEB/255.0, cTY)
		cur = over(cur, rgbaF{r: cR, g: cG, b: cB, a: cloverCov})
	}

	// 5. Iconic obsidian vertical capsule eyes (#161618).
	dEyes := sdObsidianEyes(px, py, eyeScale)
	eyeCov := 1.0 - smoothstep(-aa, aa, dEyes)
	if eyeCov > 1e-6 {
		cur = over(cur, rgbaF{
			r: 0x16 / 255.0,
			g: 0x16 / 255.0,
			b: 0x18 / 255.0,
			a: eyeCov,
		})
	}

	cur.a = baseCov
	return cur
}

// renderTrayTemplate renders the 32x32 (@2x 16pt) macOS menu bar template icon:
// pure black (#000000) + alpha, +12 deg clover silhouette with completely hollow
// (alpha=0) vertical capsule eyes, no outer square chassis.
func renderTrayTemplate(size, ss int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	// Full-bleed clover inside 32x32 with clean 2.5px breathing room (~27px span).
	cloverScale := 430.0
	eyeScale := 1.50
	pxPerDesign := float64(size) / 1024.0
	aa := 0.75 / pxPerDesign

	invSS := 1.0 / float64(ss)
	samples := float64(ss * ss)

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var accA float64
			for sy := 0; sy < ss; sy++ {
				fy := (float64(y) + (float64(sy)+0.5)*invSS) * (1024.0 / float64(size))
				py := fy - 512.0
				for sx := 0; sx < ss; sx++ {
					fx := (float64(x) + (float64(sx)+0.5)*invSS) * (1024.0 / float64(size))
					px := fx - 512.0

					dClover := sdClover(px, py, cloverScale)
					dEyes := sdObsidianEyes(px, py, eyeScale)
					// Subtract eyes from clover silhouette so eyes are completely transparent.
					dShape := math.Max(dClover, -dEyes)
					cov := 1.0 - smoothstep(-aa, aa, dShape)
					accA += cov
				}
			}
			a := clamp01(accA / samples)
			if a <= 1e-6 {
				continue
			}
			// Pure #000000 + alpha for NSImage.setTemplate(true).
			img.SetNRGBA(x, y, color.NRGBA{
				R: 0,
				G: 0,
				B: 0,
				A: uint8(math.Round(a * 255)),
			})
		}
	}
	return img
}

// renderMasterSVG emits a 1:1 vector master matching Scheme A: Obsidian Clover
// in 1024x1024 canonical coordinates.
func renderMasterSVG() string {
	// Trace the exact clover zero-isosurface as a smooth closed SVG path in
	// unrotated clover coordinates centered at (512, 512), then rotate +12 deg.
	cloverPath := traceCloverSVGPath(512, 512, 288, 96)
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="1024" height="1024" viewBox="0 0 1024 1024" fill="none">
  <defs>
    <linearGradient id="obsidian-bg" x1="512" y1="100" x2="512" y2="924" gradientUnits="userSpaceOnUse">
      <stop offset="0%%" stop-color="#28282C"/>
      <stop offset="100%%" stop-color="#111113"/>
    </linearGradient>
    <linearGradient id="obsidian-rim" x1="512" y1="100" x2="512" y2="924" gradientUnits="userSpaceOnUse">
      <stop offset="0%%" stop-color="#F0F5FF" stop-opacity="0.26"/>
      <stop offset="52%%" stop-color="#F0F5FF" stop-opacity="0.04"/>
      <stop offset="100%%" stop-color="#F0F5FF" stop-opacity="0.08"/>
    </linearGradient>
    <linearGradient id="clover-fill" x1="512" y1="238" x2="512" y2="786" gradientUnits="userSpaceOnUse">
      <stop offset="0%%" stop-color="#FFFFFF"/>
      <stop offset="100%%" stop-color="#E7E7EB"/>
    </linearGradient>
    <filter id="clover-shadow" x="140" y="160" width="744" height="744" filterUnits="userSpaceOnUse" color-interpolation-filters="sRGB">
      <feDropShadow dx="0" dy="18" stdDeviation="20" flood-color="#000000" flood-opacity="0.45"/>
    </filter>
  </defs>
  <rect x="100" y="100" width="824" height="824" rx="185" fill="url(#obsidian-bg)"/>
  <rect x="102" y="102" width="820" height="820" rx="183" stroke="url(#obsidian-rim)" stroke-width="4"/>
  <g filter="url(#clover-shadow)">
    <path d="%s" transform="rotate(12 512 512)" fill="url(#clover-fill)"/>
  </g>
  <rect x="424" y="445" width="60" height="134" rx="30" fill="#161618"/>
  <rect x="540" y="445" width="60" height="134" rx="30" fill="#161618"/>
</svg>
`, cloverPath)
}

func traceCloverSVGPath(cx, cy, scale float64, steps int) string {
	var b strings.Builder
	for i := 0; i < steps; i++ {
		theta := 2.0 * math.Pi * float64(i) / float64(steps)
		dx := math.Cos(theta)
		dy := math.Sin(theta)
		// Binary search the clover SDF along ray (dx, dy) in unrotated local space.
		lo, hi := 0.0, 1.3
		for iter := 0; iter < 32; iter++ {
			mid := 0.5 * (lo + hi)
			lx, ly := mid*dx, mid*dy
			qx, qy := math.Abs(lx), math.Abs(ly)
			dLobe := math.Hypot(qx-0.32, qy-0.32) - 0.46
			dCenter := math.Hypot(lx, ly) - 0.46
			if smin(dLobe, dCenter, 0.14) < 0 {
				lo = mid
			} else {
				hi = mid
			}
		}
		x := cx + lo*scale*dx
		y := cy + lo*scale*dy
		if i == 0 {
			fmt.Fprintf(&b, "M%.2f %.2f", x, y)
		} else {
			fmt.Fprintf(&b, " L%.2f %.2f", x, y)
		}
	}
	b.WriteString(" Z")
	return b.String()
}

// --- Multi-size Windows ICO encoder (32-bit BGRA DIB for <=128, PNG for 256) ---

func buildWindowsICO() ([]byte, error) {
	payloads := make([][]byte, len(windowsIconSizes))
	for i, sz := range windowsIconSizes {
		ss := 16
		higMargin := false
		if sz >= 128 {
			ss = 6
			higMargin = true
		} else if sz >= 64 {
			ss = 8
			higMargin = true
		}
		img := renderAppIcon(sz, ss, higMargin)
		if sz >= 256 {
			p, err := encodePNG(img)
			if err != nil {
				return nil, err
			}
			payloads[i] = p
		} else {
			payloads[i] = encodeICODIB(img)
		}
	}

	var out bytes.Buffer
	le := binary.LittleEndian
	_ = binary.Write(&out, le, [3]uint16{0, 1, uint16(len(windowsIconSizes))})
	offset := uint32(6 + 16*len(windowsIconSizes))
	for i, sz := range windowsIconSizes {
		dim := byte(sz)
		if sz >= 256 {
			dim = 0
		}
		out.Write([]byte{dim, dim, 0, 0})
		_ = binary.Write(&out, le, [2]uint16{1, 32})
		_ = binary.Write(&out, le, [2]uint32{uint32(len(payloads[i])), offset})
		offset += uint32(len(payloads[i]))
	}
	for _, p := range payloads {
		out.Write(p)
	}
	return out.Bytes(), nil
}

// encodeICODIB encodes a square NRGBA image as a 32-bit BGRA Windows ICO DIB
// (BITMAPINFOHEADER with doubled height + bottom-up BGRA pixels + 1-bit AND mask).
// Compatible with Win32 LoadIcon, Explorer, NSIS makensis, and MyGo icoResources.
func encodeICODIB(img *image.NRGBA) []byte {
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()
	andStride := ((w + 31) / 32) * 4
	xorBytes := w * h * 4
	andBytes := andStride * h

	var buf bytes.Buffer
	buf.Grow(40 + xorBytes + andBytes)
	le := binary.LittleEndian
	// BITMAPINFOHEADER (40 bytes)
	_ = binary.Write(&buf, le, uint32(40))       // biSize
	_ = binary.Write(&buf, le, int32(w))         // biWidth
	_ = binary.Write(&buf, le, int32(h*2))       // biHeight (XOR + AND)
	_ = binary.Write(&buf, le, uint16(1))        // biPlanes
	_ = binary.Write(&buf, le, uint16(32))       // biBitCount
	_ = binary.Write(&buf, le, uint32(0))        // biCompression (BI_RGB)
	_ = binary.Write(&buf, le, uint32(xorBytes)) // biSizeImage
	_ = binary.Write(&buf, le, int32(0))         // biXPelsPerMeter
	_ = binary.Write(&buf, le, int32(0))         // biYPelsPerMeter
	_ = binary.Write(&buf, le, uint32(0))        // biClrUsed
	_ = binary.Write(&buf, le, uint32(0))        // biClrImportant

	// Bottom-up BGRA pixel data.
	for y := h - 1; y >= 0; y-- {
		for x := 0; x < w; x++ {
			c := img.NRGBAAt(x, y)
			buf.Write([]byte{c.B, c.G, c.R, c.A})
		}
	}

	// Bottom-up 1-bit AND mask (bit=1 means transparent).
	row := make([]byte, andStride)
	for y := h - 1; y >= 0; y-- {
		clear(row)
		for x := 0; x < w; x++ {
			if img.NRGBAAt(x, y).A < 128 {
				row[x/8] |= 1 << (7 - uint(x%8))
			}
		}
		buf.Write(row)
	}
	return buf.Bytes()
}

// --- Pure-Go COFF .syso builder (matching github.com/egoist/mygo/cmd/mygo/winres.go) ---

func icoResources(src []byte) ([]byte, map[uint16][]byte, error) {
	le := binary.LittleEndian
	if len(src) < 6 || le.Uint16(src) != 0 || le.Uint16(src[2:]) != 1 {
		return nil, nil, fmt.Errorf("invalid ICO header")
	}
	count := int(le.Uint16(src[4:]))
	end := 6 + 16*count
	if count == 0 || end > len(src) {
		return nil, nil, fmt.Errorf("invalid ICO directory")
	}
	group := make([]byte, 6, 6+14*count)
	copy(group, src[:6])
	images := make(map[uint16][]byte, count)
	for i := 0; i < count; i++ {
		entry := src[6+16*i:]
		sz := int64(le.Uint32(entry[8:]))
		off := int64(le.Uint32(entry[12:]))
		if sz == 0 || off < int64(end) || off+sz > int64(len(src)) {
			return nil, nil, fmt.Errorf("invalid ICO image %d offset/size", i+1)
		}
		id := uint16(i + 1)
		images[id] = src[off : off+sz]
		group = append(group, entry[:12]...)
		group = le.AppendUint16(group, id)
	}
	return group, images, nil
}

func buildWinResSyso(goarch, version string, icoBytes []byte) ([]byte, error) {
	arch, ok := map[string]struct{ machine, relocation uint16 }{
		"amd64": {0x8664, 0x0003}, // IMAGE_REL_AMD64_ADDR32NB
		"arm64": {0xAA64, 0x0002}, // IMAGE_REL_ARM64_ADDR32NB
	}[goarch]
	if !ok {
		return nil, fmt.Errorf("unsupported Windows arch %q", goarch)
	}

	const (
		rtIcon      = 3
		rtGroupIcon = 14
		rtVersion   = 16
		rtManifest  = 24
		langENUS    = 0x0409
	)

	group, images, err := icoResources(icoBytes)
	if err != nil {
		return nil, err
	}

	res := map[uint16]map[uint16][]byte{
		rtIcon:      images,
		rtGroupIcon: {1: group},
		rtVersion:   {1: buildVersionInfo(version, langENUS)},
		rtManifest:  {1: []byte(buildWindowsManifest(version))},
	}

	types := sortedKeys(res)
	dirSize := func(n int) int { return 16 + 8*n }
	size := dirSize(len(types))
	for _, t := range types {
		size += dirSize(len(res[t])) + len(res[t])*dirSize(1)
	}
	entriesAt := size
	count := 0
	for _, t := range types {
		count += len(res[t])
	}
	dataAt := entriesAt + 16*count

	raw := make([]byte, dataAt)
	le := binary.LittleEndian
	dir := func(at, n int) { le.PutUint16(raw[at+14:], uint16(n)) }

	var relocs []uint32
	var data bytes.Buffer
	dir(0, len(types))
	next := dirSize(len(types))
	entry := entriesAt
	for i, t := range types {
		le.PutUint32(raw[16+8*i:], uint32(t))
		le.PutUint32(raw[16+8*i+4:], uint32(next)|0x80000000)
		ids := sortedKeys(res[t])
		idDir := next
		dir(idDir, len(ids))
		next += dirSize(len(ids))
		for j, id := range ids {
			le.PutUint32(raw[idDir+16+8*j:], uint32(id))
			le.PutUint32(raw[idDir+16+8*j+4:], uint32(next)|0x80000000)
			dir(next, 1)
			le.PutUint32(raw[next+16:], uint32(langENUS))
			le.PutUint32(raw[next+20:], uint32(entry))
			next += dirSize(1)

			for data.Len()%8 != 0 {
				data.WriteByte(0)
			}
			le.PutUint32(raw[entry:], uint32(dataAt+data.Len()))
			le.PutUint32(raw[entry+4:], uint32(len(res[t][id])))
			relocs = append(relocs, uint32(entry))
			entry += 16
			data.Write(res[t][id])
		}
	}
	raw = append(raw, data.Bytes()...)
	for len(raw)%4 != 0 {
		raw = append(raw, 0)
	}

	var out bytes.Buffer
	const headerSize, sectionHeaderSize = 20, 40
	rawAt := headerSize + sectionHeaderSize
	relocAt := rawAt + len(raw)
	symbolsAt := relocAt + 10*len(relocs)
	_ = binary.Write(&out, le, struct {
		Machine, Sections                   uint16
		Time, Symbols, SymbolCount          uint32
		OptionalHeaderSize, Characteristics uint16
	}{arch.machine, 1, 0, uint32(symbolsAt), 1, 0, 0})
	_ = binary.Write(&out, le, struct {
		Name                                        [8]byte
		VirtualSize, VirtualAddress, RawSize, RawAt uint32
		RelocAt, LineNumbersAt                      uint32
		Relocs, LineNumbers                         uint16
		Characteristics                             uint32
	}{[8]byte{'.', 'r', 's', 'r', 'c'}, 0, 0, uint32(len(raw)), uint32(rawAt), uint32(relocAt), 0, uint16(len(relocs)), 0, 0x40000040})
	out.Write(raw)
	for _, r := range relocs {
		_ = binary.Write(&out, le, r)
		_ = binary.Write(&out, le, uint32(0))
		_ = binary.Write(&out, le, arch.relocation)
	}
	out.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	_ = binary.Write(&out, le, uint32(0))
	_ = binary.Write(&out, le, uint16(1))
	_ = binary.Write(&out, le, uint16(0))
	out.Write([]byte{3, 0})
	_ = binary.Write(&out, le, uint32(4))
	return out.Bytes(), nil
}

func sortedKeys[V any](m map[uint16]V) []uint16 {
	keys := make([]uint16, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func parseWinVersion(v string) [4]uint16 {
	var out [4]uint16
	v, _, _ = strings.Cut(strings.TrimPrefix(strings.TrimSpace(v), "v"), "-")
	for i, part := range strings.SplitN(v, ".", 4) {
		n, _ := strconv.Atoi(part)
		out[i] = uint16(n)
	}
	return out
}

func buildWindowsManifest(version string) string {
	v := parseWinVersion(version)
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <assemblyIdentity type="win32" name="%s" version="%d.%d.%d.%d" processorArchitecture="*"/>
  <dependency>
    <dependentAssembly>
      <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
    </dependentAssembly>
  </dependency>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1">
    <application>
      <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
    </application>
  </compatibility>
  <application xmlns="urn:schemas-microsoft-com:asm.v3">
    <windowsSettings>
      <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware>
      <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2</dpiAwareness>
      <activeCodePage xmlns="http://schemas.microsoft.com/SMI/2019/WindowsSettings">UTF-8</activeCodePage>
    </windowsSettings>
  </application>
</assembly>
`, appIdentifier, v[0], v[1], v[2], v[3])
}

func buildVersionInfo(version string, langID uint16) []byte {
	v := parseWinVersion(version)
	fixed := make([]byte, 52)
	le := binary.LittleEndian
	le.PutUint32(fixed[0:], 0xFEEF04BD)
	le.PutUint32(fixed[4:], 0x00010000)
	le.PutUint32(fixed[8:], uint32(v[0])<<16|uint32(v[1]))
	le.PutUint32(fixed[12:], uint32(v[2])<<16|uint32(v[3]))
	copy(fixed[16:24], fixed[8:16])
	le.PutUint32(fixed[24:], 0x3F)
	le.PutUint32(fixed[32:], 0x00040004)
	le.PutUint32(fixed[36:], 1)

	exe := "Fairy.exe"
	var table []verNode
	for _, kv := range [][2]string{
		{"CompanyName", appPublisher},
		{"FileDescription", appName},
		{"FileVersion", version},
		{"InternalName", exe},
		{"LegalCopyright", appCopyright},
		{"OriginalFilename", exe},
		{"ProductName", appName},
		{"ProductVersion", version},
		{"MyGoIdentifier", appIdentifier},
	} {
		text := utf16.Encode([]rune(kv[1] + "\x00"))
		val := make([]byte, 2*len(text))
		for i, u := range text {
			le.PutUint16(val[2*i:], u)
		}
		table = append(table, verNode{key: kv[0], text: true, value: val, valueLen: len(text)})
	}
	tables := []verNode{{key: fmt.Sprintf("%04x%04x", langID, 1200), text: true, children: table}}
	translation := []byte{byte(langID), byte(langID >> 8), 0xB0, 0x04}
	root := verNode{
		key: "VS_VERSION_INFO", value: fixed, valueLen: len(fixed),
		children: []verNode{
			{key: "StringFileInfo", text: true, children: tables},
			{key: "VarFileInfo", text: true, children: []verNode{{key: "Translation", value: translation, valueLen: len(translation)}}},
		},
	}
	return root.encode()
}

type verNode struct {
	key      string
	text     bool
	value    []byte
	valueLen int
	children []verNode
}

func (n verNode) encode() []byte {
	b := make([]byte, 6)
	for _, u := range utf16.Encode([]rune(n.key + "\x00")) {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	pad := func() {
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
	}
	pad()
	b = append(b, n.value...)
	for _, child := range n.children {
		pad()
		b = append(b, child.encode()...)
	}
	binary.LittleEndian.PutUint16(b[0:], uint16(len(b)))
	binary.LittleEndian.PutUint16(b[2:], uint16(n.valueLen))
	if n.text {
		binary.LittleEndian.PutUint16(b[4:], 1)
	}
	return b
}
