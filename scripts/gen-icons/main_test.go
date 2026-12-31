package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestMacOSAppIconSetAnalyticalAndVerify(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "Assets.xcassets")

	// Generate macOS AppIcon.appiconset + MenubarTemplateIcon.imageset into t.TempDir().
	if err := run([]string{"-target", "macos", "-out", outDir}); err != nil {
		t.Fatalf("run -target macos: %v", err)
	}

	// Verify byte-for-byte determinism via --verify.
	if err := run([]string{"-target", "macos", "-out", outDir, "-verify"}); err != nil {
		t.Fatalf("run -target macos -verify: %v", err)
	}

	// Validate root Contents.json.
	rootRaw, err := os.ReadFile(filepath.Join(outDir, "Contents.json"))
	if err != nil {
		t.Fatalf("read root Contents.json: %v", err)
	}
	var rootDoc xcassetsRootContents
	if err := json.Unmarshal(rootRaw, &rootDoc); err != nil {
		t.Fatalf("parse root Contents.json: %v", err)
	}
	if rootDoc.Info.Author != "xcode" || rootDoc.Info.Version != 1 {
		t.Fatalf("unexpected root Contents.json info: %+v", rootDoc.Info)
	}

	// Validate AppIcon.appiconset/Contents.json structure & all 10 macOS slots.
	appIconDir := filepath.Join(outDir, "AppIcon.appiconset")
	contentsRaw, err := os.ReadFile(filepath.Join(appIconDir, "Contents.json"))
	if err != nil {
		t.Fatalf("read AppIcon Contents.json: %v", err)
	}
	var appDoc appIconContents
	if err := json.Unmarshal(contentsRaw, &appDoc); err != nil {
		t.Fatalf("parse AppIcon Contents.json: %v", err)
	}
	if len(appDoc.Images) != 10 {
		t.Fatalf("AppIcon Contents.json images count = %d, want 10", len(appDoc.Images))
	}
	if appDoc.Info.Author != "xcode" || appDoc.Info.Version != 1 {
		t.Fatalf("unexpected AppIcon info: %+v", appDoc.Info)
	}

	expectedPixelsBySlot := map[string]int{
		"16x16@1x":   16,
		"16x16@2x":   32,
		"32x32@1x":   32,
		"32x32@2x":   64,
		"128x128@1x": 128,
		"128x128@2x": 256,
		"256x256@1x": 256,
		"256x256@2x": 512,
		"512x512@1x": 512,
		"512x512@2x": 1024,
	}
	seenSlots := make(map[string]bool)
	for _, entry := range appDoc.Images {
		if entry.Idiom != "mac" {
			t.Fatalf("unexpected idiom %q in %+v", entry.Idiom, entry)
		}
		slotKey := entry.Size + "@" + entry.Scale
		wantPx, ok := expectedPixelsBySlot[slotKey]
		if !ok {
			t.Fatalf("unexpected slot %q", slotKey)
		}
		seenSlots[slotKey] = true

		pngPath := filepath.Join(appIconDir, entry.Filename)
		raw, err := os.ReadFile(pngPath)
		if err != nil {
			t.Fatalf("read %s: %v", pngPath, err)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("decode %s: %v", pngPath, err)
		}
		b := img.Bounds()
		if b.Dx() != wantPx || b.Dy() != wantPx {
			t.Fatalf("%s (%s) dimensions = %dx%d, want %dx%d", entry.Filename, slotKey, b.Dx(), b.Dy(), wantPx, wantPx)
		}
	}
	if len(seenSlots) != len(expectedPixelsBySlot) {
		t.Fatalf("missing AppIcon slots: got %d want %d", len(seenSlots), len(expectedPixelsBySlot))
	}

	// Validate MenubarTemplateIcon.imageset (16x16 @1x + 32x32 @2x pure monochrome template PNGs).
	mbDir := filepath.Join(outDir, "MenubarTemplateIcon.imageset")
	mbRaw, err := os.ReadFile(filepath.Join(mbDir, "Contents.json"))
	if err != nil {
		t.Fatalf("read MenubarTemplateIcon Contents.json: %v", err)
	}
	var mbDoc menubarContents
	if err := json.Unmarshal(mbRaw, &mbDoc); err != nil {
		t.Fatalf("parse MenubarTemplateIcon Contents.json: %v", err)
	}
	if mbDoc.Properties["template-rendering-intent"] != "template" {
		t.Fatalf("MenubarTemplateIcon missing template-rendering-intent=template: %+v", mbDoc.Properties)
	}
	for filename, wantPx := range map[string]int{
		"menubar-template.png":    16,
		"menubar-template@2x.png": 32,
	} {
		raw, err := os.ReadFile(filepath.Join(mbDir, filename))
		if err != nil {
			t.Fatalf("read %s: %v", filename, err)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("decode %s: %v", filename, err)
		}
		b := img.Bounds()
		if b.Dx() != wantPx || b.Dy() != wantPx {
			t.Fatalf("%s dimensions = %dx%d, want %dx%d", filename, b.Dx(), b.Dy(), wantPx, wantPx)
		}
		// Verify monochrome template property: every non-transparent pixel is pure black (#000000).
		nonZero := 0
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
				if c.A > 0 {
					nonZero++
					if c.R != 0 || c.G != 0 || c.B != 0 {
						t.Fatalf("%s pixel (%d,%d) not pure black template: %+v", filename, x, y, c)
					}
				}
			}
		}
		if nonZero == 0 {
			t.Fatalf("%s is completely transparent", filename)
		}
	}
}

func TestMacOSAppIconSetFromSourcePNGAndFlagValidation(t *testing.T) {
	// Synthesize a 1024x1024 source PNG in t.TempDir() and verify -source scaling.
	srcDir := t.TempDir()
	srcPath := filepath.Join(srcDir, "master.png")
	srcImg := image.NewNRGBA(image.Rect(0, 0, 1024, 1024))
	for y := 0; y < 1024; y++ {
		for x := 0; x < 1024; x++ {
			srcImg.SetNRGBA(x, y, color.NRGBA{
				R: uint8(x / 4),
				G: uint8(y / 4),
				B: 200,
				A: 255,
			})
		}
	}
	srcBytes, err := encodePNG(srcImg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcPath, srcBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(t.TempDir(), "FromSource.xcassets")
	if err := run([]string{"-target", "macos", "-source", srcPath, "-out", outDir, "-menubar=false"}); err != nil {
		t.Fatalf("run -target macos -source: %v", err)
	}
	for _, sz := range macOSAppIconSizes {
		p := filepath.Join(outDir, "AppIcon.appiconset", "icon_"+strconv.Itoa(sz)+".png")
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("decode %s: %v", p, err)
		}
		if img.Bounds().Dx() != sz || img.Bounds().Dy() != sz {
			t.Fatalf("%s size = %dx%d, want %dx%d", p, img.Bounds().Dx(), img.Bounds().Dy(), sz, sz)
		}
	}
	if _, err := os.Stat(filepath.Join(outDir, "MenubarTemplateIcon.imageset")); !os.IsNotExist(err) {
		t.Fatalf("expected MenubarTemplateIcon.imageset omitted when -menubar=false")
	}

	// Flag validation tests.
	if err := run([]string{"--help"}); err != nil {
		t.Fatalf("expected --help to return nil (exit 0), got: %v", err)
	}
	if err := run([]string{"-target", "invalid"}); err == nil {
		t.Fatal("expected invalid -target to fail")
	}
	if err := run([]string{"-target", "macos"}); err == nil {
		t.Fatal("expected -target macos without -out to fail")
	}
}

func TestDesktopDefaultModeBackwardCompatibility(t *testing.T) {
	// Verify default -target desktop still validates committed desktop assets byte-for-byte.
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if err := run([]string{"--repo", repoRoot, "--verify"}); err != nil {
		t.Fatalf("default desktop --verify regression: %v", err)
	}
}
