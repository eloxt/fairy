package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
)

var macOSAppIconSizes = []int{16, 32, 64, 128, 256, 512, 1024}

type xcassetsInfo struct {
	Author  string `json:"author"`
	Version int    `json:"version"`
}

type xcassetsRootContents struct {
	Info xcassetsInfo `json:"info"`
}

type appIconImageEntry struct {
	Filename string `json:"filename"`
	Idiom    string `json:"idiom"`
	Scale    string `json:"scale"`
	Size     string `json:"size"`
}

type appIconContents struct {
	Images []appIconImageEntry `json:"images"`
	Info   xcassetsInfo        `json:"info"`
}

type menubarImageEntry struct {
	Filename string `json:"filename"`
	Idiom    string `json:"idiom"`
	Scale    string `json:"scale"`
}

type menubarContents struct {
	Images     []menubarImageEntry `json:"images"`
	Info       xcassetsInfo        `json:"info"`
	Properties map[string]string   `json:"properties"`
}

// generateMacOSAssets generates the complete macOS Assets.xcassets icon artifacts:
//   - Contents.json
//   - AppIcon.appiconset/Contents.json + icon_{16,32,64,128,256,512,1024}.png
//   - (when includeMenubar is true) MenubarTemplateIcon.imageset/Contents.json +
//     menubar-template.png (16x16 @1x) + menubar-template@2x.png (32x32 @2x)
//
// When sourcePNGPath is non-empty, AppIcon PNGs are high-quality resized from that PNG;
// otherwise they are analytically rendered from Fairy's Obsidian Clover SDF.
func generateMacOSAssets(sourcePNGPath string, includeMenubar bool) ([]artifact, error) {
	var srcImg image.Image
	if p := strings.TrimSpace(sourcePNGPath); p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read -source PNG %s: %w", p, err)
		}
		decoded, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("decode -source PNG %s: %w", p, err)
		}
		b := decoded.Bounds()
		if b.Dx() <= 0 || b.Dy() <= 0 {
			return nil, fmt.Errorf("invalid -source PNG dimensions %dx%d", b.Dx(), b.Dy())
		}
		srcImg = decoded
	}

	var out []artifact

	// Root Assets.xcassets/Contents.json
	rootJSON, err := marshalXcodeJSON(xcassetsRootContents{
		Info: xcassetsInfo{Author: "xcode", Version: 1},
	})
	if err != nil {
		return nil, fmt.Errorf("marshal root Contents.json: %w", err)
	}
	out = append(out, artifact{relPath: "Contents.json", data: rootJSON})

	// AppIcon.appiconset/Contents.json covering all 10 macOS slots (16..512 @1x/@2x).
	appIconSpec := appIconContents{
		Images: []appIconImageEntry{
			{Filename: "icon_16.png", Idiom: "mac", Scale: "1x", Size: "16x16"},
			{Filename: "icon_32.png", Idiom: "mac", Scale: "2x", Size: "16x16"},
			{Filename: "icon_32.png", Idiom: "mac", Scale: "1x", Size: "32x32"},
			{Filename: "icon_64.png", Idiom: "mac", Scale: "2x", Size: "32x32"},
			{Filename: "icon_128.png", Idiom: "mac", Scale: "1x", Size: "128x128"},
			{Filename: "icon_256.png", Idiom: "mac", Scale: "2x", Size: "128x128"},
			{Filename: "icon_256.png", Idiom: "mac", Scale: "1x", Size: "256x256"},
			{Filename: "icon_512.png", Idiom: "mac", Scale: "2x", Size: "256x256"},
			{Filename: "icon_512.png", Idiom: "mac", Scale: "1x", Size: "512x512"},
			{Filename: "icon_1024.png", Idiom: "mac", Scale: "2x", Size: "512x512"},
		},
		Info: xcassetsInfo{Author: "xcode", Version: 1},
	}
	appIconJSON, err := marshalXcodeJSON(appIconSpec)
	if err != nil {
		return nil, fmt.Errorf("marshal AppIcon Contents.json: %w", err)
	}
	out = append(out, artifact{
		relPath: filepath.Join("AppIcon.appiconset", "Contents.json"),
		data:    appIconJSON,
	})

	for _, sz := range macOSAppIconSizes {
		var img *image.NRGBA
		if srcImg != nil {
			img = resizeSquareHQ(srcImg, sz)
		} else {
			ss := 4
			if sz <= 64 {
				ss = 12
			} else if sz <= 256 {
				ss = 6
			}
			img = renderAppIcon(sz, ss, true)
		}
		pngBytes, err := encodePNG(img)
		if err != nil {
			return nil, fmt.Errorf("encode AppIcon icon_%d.png: %w", sz, err)
		}
		out = append(out, artifact{
			relPath: filepath.Join("AppIcon.appiconset", fmt.Sprintf("icon_%d.png", sz)),
			data:    pngBytes,
		})
	}

	if includeMenubar {
		mbSpec := menubarContents{
			Images: []menubarImageEntry{
				{Filename: "menubar-template.png", Idiom: "mac", Scale: "1x"},
				{Filename: "menubar-template@2x.png", Idiom: "mac", Scale: "2x"},
			},
			Info: xcassetsInfo{Author: "xcode", Version: 1},
			Properties: map[string]string{
				"template-rendering-intent": "template",
			},
		}
		mbJSON, err := marshalXcodeJSON(mbSpec)
		if err != nil {
			return nil, fmt.Errorf("marshal MenubarTemplateIcon Contents.json: %w", err)
		}
		mb1x, err := encodePNG(renderTrayTemplate(16, 16))
		if err != nil {
			return nil, fmt.Errorf("encode menubar-template.png: %w", err)
		}
		mb2x, err := encodePNG(renderTrayTemplate(32, 16))
		if err != nil {
			return nil, fmt.Errorf("encode menubar-template@2x.png: %w", err)
		}
		out = append(out,
			artifact{relPath: filepath.Join("MenubarTemplateIcon.imageset", "Contents.json"), data: mbJSON},
			artifact{relPath: filepath.Join("MenubarTemplateIcon.imageset", "menubar-template.png"), data: mb1x},
			artifact{relPath: filepath.Join("MenubarTemplateIcon.imageset", "menubar-template@2x.png"), data: mb2x},
		)
	}

	return out, nil
}

func marshalXcodeJSON(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// resizeSquareHQ performs high-quality premultiplied-alpha area-averaging downscale
// (or bilinear upscale when size > src) into a square NRGBA canvas.
func resizeSquareHQ(src image.Image, size int) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, size, size))
	if w <= 0 || h <= 0 || size <= 0 {
		return dst
	}

	// Pre-extract premultiplied RGBA floats for fast, crisp sampling.
	sx := float64(w) / float64(size)
	sy := float64(h) / float64(size)

	at := func(x, y int) (r, g, bl, a float64) {
		cx := min(max(x, 0), w-1)
		cy := min(max(y, 0), h-1)
		c := color.NRGBAModel.Convert(src.At(b.Min.X+cx, b.Min.Y+cy)).(color.NRGBA)
		af := float64(c.A)
		return float64(c.R) * af, float64(c.G) * af, float64(c.B) * af, af
	}

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var r, g, bl, a, weight float64
			if sx >= 1 && sy >= 1 {
				// Exact fractional box-area filter for smooth anti-aliased downscaling.
				fx0, fx1 := float64(x)*sx, float64(x+1)*sx
				fy0, fy1 := float64(y)*sy, float64(y+1)*sy
				ix0, ix1 := int(math.Floor(fx0)), int(math.Ceil(fx1))
				iy0, iy1 := int(math.Floor(fy0)), int(math.Ceil(fy1))
				for yy := iy0; yy < iy1; yy++ {
					wy := math.Min(float64(yy+1), fy1) - math.Max(float64(yy), fy0)
					if wy <= 0 {
						continue
					}
					for xx := ix0; xx < ix1; xx++ {
						wx := math.Min(float64(xx+1), fx1) - math.Max(float64(xx), fx0)
						if wx <= 0 {
							continue
						}
						wt := wx * wy
						cr, cg, cb, ca := at(xx, yy)
						r += cr * wt
						g += cg * wt
						bl += cb * wt
						a += ca * wt
						weight += wt
					}
				}
			} else {
				fx := (float64(x)+0.5)*sx - 0.5
				fy := (float64(y)+0.5)*sy - 0.5
				x0, y0 := int(math.Floor(fx)), int(math.Floor(fy))
				dx, dy := fx-float64(x0), fy-float64(y0)
				for _, pt := range [4]struct {
					x, y int
					wt   float64
				}{
					{x0, y0, (1 - dx) * (1 - dy)},
					{x0 + 1, y0, dx * (1 - dy)},
					{x0, y0 + 1, (1 - dx) * dy},
					{x0 + 1, y0 + 1, dx * dy},
				} {
					cr, cg, cb, ca := at(pt.x, pt.y)
					r += cr * pt.wt
					g += cg * pt.wt
					bl += cb * pt.wt
					a += ca * pt.wt
					weight += pt.wt
				}
			}
			if a <= 1e-6 || weight <= 1e-6 {
				continue
			}
			dst.SetNRGBA(x, y, color.NRGBA{
				R: uint8(math.Round(clamp01(r/(a*255.0)) * 255.0)),
				G: uint8(math.Round(clamp01(g/(a*255.0)) * 255.0)),
				B: uint8(math.Round(clamp01(bl/(a*255.0)) * 255.0)),
				A: uint8(math.Round(clamp01(a/(weight*255.0)) * 255.0)),
			})
		}
	}
	return dst
}

func validateTargetMode(target string) (string, error) {
	t := strings.TrimSpace(target)
	if t == "" {
		return "desktop", nil
	}
	if t != "desktop" && t != "macos" {
		return "", fmt.Errorf("invalid -target %q (must be \"desktop\" or \"macos\")", target)
	}
	return t, nil
}

func writeOrVerifyArtifacts(baseDir string, artifacts []artifact, verify bool, label string) error {
	if strings.TrimSpace(baseDir) == "" {
		return errors.New("empty output directory")
	}
	var mismatches []string
	for _, a := range artifacts {
		abs := filepath.Join(baseDir, a.relPath)
		if verify {
			disk, err := os.ReadFile(abs)
			if err != nil {
				mismatches = append(mismatches, fmt.Sprintf("%s: read error: %v", a.relPath, err))
				continue
			}
			if !bytes.Equal(disk, a.data) {
				mismatches = append(mismatches, fmt.Sprintf("%s: content mismatch (disk=%d bytes, expected=%d bytes)", a.relPath, len(disk), len(a.data)))
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", filepath.Dir(abs), err)
		}
		if err := os.WriteFile(abs, a.data, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", a.relPath, err)
		}
		fmt.Printf("wrote %-44s (%d bytes)\n", a.relPath, len(a.data))
	}
	if verify {
		if len(mismatches) > 0 {
			for _, m := range mismatches {
				fmt.Fprintln(os.Stderr, "MISMATCH:", m)
			}
			return fmt.Errorf("%d icon asset mismatch(es)", len(mismatches))
		}
		fmt.Printf("verified %d icon assets byte-for-byte (%s)\n", len(artifacts), label)
	}
	return nil
}
