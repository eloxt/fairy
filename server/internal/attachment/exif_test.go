package attachment

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

// injectEXIFOrientation inserts a minimal valid JPEG APP1 Exif segment carrying
// IFD0 Orientation tag (0x0112) right after the JPEG SOI marker (0xFF 0xD8).
func injectEXIFOrientation(t *testing.T, jpg []byte, orientation uint16, byteOrder string) []byte {
	t.Helper()
	if len(jpg) < 2 || jpg[0] != 0xFF || jpg[1] != 0xD8 {
		t.Fatalf("not a JPEG")
	}
	var bo binary.ByteOrder
	switch byteOrder {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		t.Fatalf("unsupported byteOrder %q", byteOrder)
	}

	// Build minimal TIFF body:
	// [0..2]: "II" or "MM"
	// [2..4]: 42 (0x002A)
	// [4..8]: IFD0 offset = 8
	// [8..10]: entry count = 1
	// [10..22]: entry: tag=0x0112, type=SHORT(3), count=1, value=orientation
	// [22..26]: next IFD offset = 0
	tiff := make([]byte, 26)
	copy(tiff[0:2], byteOrder)
	bo.PutUint16(tiff[2:4], 0x002A)
	bo.PutUint32(tiff[4:8], 8)
	bo.PutUint16(tiff[8:10], 1)
	bo.PutUint16(tiff[10:12], 0x0112)
	bo.PutUint16(tiff[12:14], 3) // SHORT
	bo.PutUint32(tiff[14:18], 1) // count = 1
	bo.PutUint16(tiff[18:20], orientation)
	bo.PutUint32(tiff[22:26], 0)

	payload := append([]byte("Exif\x00\x00"), tiff...)
	segLen := uint16(len(payload) + 2)

	var out bytes.Buffer
	out.Write(jpg[:2])
	out.Write([]byte{0xFF, 0xE1})
	var lenBuf [2]byte
	binary.BigEndian.PutUint16(lenBuf[:], segLen)
	out.Write(lenBuf[:])
	out.Write(payload)
	out.Write(jpg[2:])
	return out.Bytes()
}

// build4CornerQuadrantImage builds a WxH image with 4 distinct vivid quadrant colors
// (surviving JPEG YCbCr round-trip cleanly):
//   - Top-Left:     Red   (255, 0, 0)
//   - Top-Right:    Green (0, 255, 0)
//   - Bottom-Left:  Blue  (0, 0, 255)
//   - Bottom-Right: Yellow(255, 255, 0)
func build4CornerQuadrantImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	midX, midY := w/2, h/2
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var c color.NRGBA
			switch {
			case x < midX && y < midY:
				c = color.NRGBA{R: 255, G: 0, B: 0, A: 255}
			case x >= midX && y < midY:
				c = color.NRGBA{R: 0, G: 255, B: 0, A: 255}
			case x < midX && y >= midY:
				c = color.NRGBA{R: 0, G: 0, B: 255, A: 255}
			default:
				c = color.NRGBA{R: 255, G: 255, B: 0, A: 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

// inverseOrientation returns the orientation transform that turns an upright image
// into the raw camera-sensor layout described by EXIF orientation o (1..8).
func inverseOrientation(o int) int {
	switch o {
	case 6:
		return 8
	case 8:
		return 6
	default:
		// 1, 2, 3, 4, 5, 7 are self-inverse.
		return o
	}
}

func assertColorClose(t *testing.T, label string, got color.Color, want color.NRGBA) {
	t.Helper()
	r, g, b, _ := got.RGBA()
	gr, gg, gb := int(r>>8), int(g>>8), int(b>>8)
	dr := gr - int(want.R)
	dg := gg - int(want.G)
	db := gb - int(want.B)
	if dr < 0 {
		dr = -dr
	}
	if dg < 0 {
		dg = -dg
	}
	if db < 0 {
		db = -db
	}
	if dr > 25 || dg > 25 || db > 25 {
		t.Fatalf("%s color mismatch: got RGB(%d,%d,%d), want ~RGB(%d,%d,%d)", label, gr, gg, gb, want.R, want.G, want.B)
	}
}

func TestEXIF_All8Orientations_4CornerPixels(t *testing.T) {
	// Asymmetric 64x32 dimensions guarantee 90/270-degree orientations swap W and H visibly,
	// while 32x16 quadrant blocks stay completely immune to JPEG 8x8 chroma subsampling bleed.
	const uprightW, uprightH = 64, 32
	uprightRef := build4CornerQuadrantImage(uprightW, uprightH)

	wantTL := color.NRGBA{R: 255, G: 0, B: 0, A: 255}
	wantTR := color.NRGBA{R: 0, G: 255, B: 0, A: 255}
	wantBL := color.NRGBA{R: 0, G: 0, B: 255, A: 255}
	wantBR := color.NRGBA{R: 255, G: 255, B: 0, A: 255}

	for _, bo := range []string{"II", "MM"} {
		for orient := 1; orient <= 8; orient++ {
			// Prepare raw camera-sensor image by applying the inverse transform to uprightRef.
			sensorImg := ApplyOrientation(uprightRef, inverseOrientation(orient))

			var jpgBuf bytes.Buffer
			if err := jpeg.Encode(&jpgBuf, sensorImg, &jpeg.Options{Quality: 100}); err != nil {
				t.Fatalf("jpeg.Encode(%s, %d): %v", bo, orient, err)
			}
			withEXIF := injectEXIFOrientation(t, jpgBuf.Bytes(), uint16(orient), bo)

			gotOrient := ReadJPEGEXIFOrientation(withEXIF)
			if gotOrient != orient {
				t.Fatalf("ReadJPEGEXIFOrientation(%s, %d) = %d, want %d", bo, orient, gotOrient, orient)
			}

			decoded, format, oriented, err := DecodeUprightImage(withEXIF)
			if err != nil {
				t.Fatalf("DecodeUprightImage(%s, %d): %v", bo, orient, err)
			}
			if format != "jpeg" {
				t.Fatalf("format = %q, want jpeg", format)
			}
			wantOriented := orient >= 2
			if oriented != wantOriented {
				t.Fatalf("oriented(%s, %d) = %v, want %v", bo, orient, oriented, wantOriented)
			}
			if decoded.Bounds().Dx() != uprightW || decoded.Bounds().Dy() != uprightH {
				t.Fatalf("upright dims(%s, %d) = %dx%d, want %dx%d",
					bo, orient, decoded.Bounds().Dx(), decoded.Bounds().Dy(), uprightW, uprightH)
			}

			// Sample deep inside each of the 4 corners (inset by 4px to stay clear of JPEG block edges).
			assertColorClose(t, "TL", decoded.At(4, 4), wantTL)
			assertColorClose(t, "TR", decoded.At(uprightW-5, 4), wantTR)
			assertColorClose(t, "BL", decoded.At(4, uprightH-5), wantBL)
			assertColorClose(t, "BR", decoded.At(uprightW-5, uprightH-5), wantBR)
		}
	}
}

func TestEXIF_ParseUploadAndThumbnailUpright(t *testing.T) {
	// Portrait photo stored sideways (sensor 120x60) with EXIF orientation 6 -> upright 60x120.
	upright := build4CornerQuadrantImage(60, 120)
	sensor := ApplyOrientation(upright, inverseOrientation(6))

	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, sensor, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	raw := injectEXIFOrientation(t, jpgBuf.Bytes(), 6, "MM")

	parsed, err := ParseUpload(context.Background(), "portrait.jpg", "image/jpeg", raw)
	if err != nil {
		t.Fatalf("ParseUpload: %v", err)
	}
	if !parsed.EXIFOriented {
		t.Fatalf("expected EXIFOriented=true")
	}
	if parsed.Width == nil || parsed.Height == nil || *parsed.Width != 60 || *parsed.Height != 120 {
		t.Fatalf("expected upright dims 60x120, got %v x %v", parsed.Width, parsed.Height)
	}
	thumbCfg, _, err := image.DecodeConfig(bytes.NewReader(parsed.ThumbData))
	if err != nil {
		t.Fatalf("decode thumb config: %v", err)
	}
	if thumbCfg.Width >= thumbCfg.Height {
		t.Fatalf("expected upright portrait thumbnail (W < H), got %dx%d", thumbCfg.Width, thumbCfg.Height)
	}
}

func TestEXIF_MalformedInputsAndDimensionGuards(t *testing.T) {
	// 1. Non-JPEG / empty / truncated / out-of-bounds IFD0 -> safely return 1 without panic.
	cases := [][]byte{
		nil,
		{},
		makeTestPNG(t, 16, 16),
		{0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x04, 0x00, 0x00},                                                // truncated APP1
		{0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x10, 'E', 'x', 'i', 'f', 0, 0, 'I', 'I', 0x2A, 0x00, 0xFF, 0xFF}, // OOB IFD offset
		{0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x12, 'E', 'x', 'i', 'f', 0, 0, 'X', 'X', 0x00, 0x2A, 0, 0, 0, 8}, // invalid byte order
	}
	for i, raw := range cases {
		if got := ReadJPEGEXIFOrientation(raw); got != 1 {
			t.Fatalf("malformed case %d: ReadJPEGEXIFOrientation = %d, want 1", i, got)
		}
	}

	// 2. Out-of-range orientation values (0 and 9) safely fall back to 1.
	baseJPG := makeTestJPEG(t, 16, 16)
	for _, bad := range []uint16{0, 9, 99} {
		withBad := injectEXIFOrientation(t, baseJPG, bad, "II")
		if got := ReadJPEGEXIFOrientation(withBad); got != 1 {
			t.Fatalf("bad orientation %d: got %d, want 1", bad, got)
		}
	}

	// 3. Dimension guard (>8192px) rejected before decode.
	overEdge := makeTestPNG(t, 8200, 8)
	if _, _, _, err := DecodeUprightImage(overEdge); !errors.Is(err, ErrImageDimensionsExceeded) {
		t.Fatalf("8200x8 PNG err = %v, want ErrImageDimensionsExceeded", err)
	}

	// 4. Pixel-count guard (>32Mpx even when each edge <= 8192px: 6000x6000 = 36Mpx) rejected via header before decode.
	// Patch a real 1x1 JPEG SOF0 header to 6000x6000 so test runs in <1ms without allocating 36Mpx.
	rawJPG := makeTestJPEG(t, 1, 1)
	for i := 0; i+9 < len(rawJPG); i++ {
		if rawJPG[i] == 0xFF && rawJPG[i+1] == 0xC0 {
			binary.BigEndian.PutUint16(rawJPG[i+5:i+7], 6000)
			binary.BigEndian.PutUint16(rawJPG[i+7:i+9], 6000)
			break
		}
	}
	if _, _, _, err := DecodeUprightImage(rawJPG); !errors.Is(err, ErrImageDimensionsExceeded) {
		t.Fatalf("6000x6000 JPEG err = %v, want ErrImageDimensionsExceeded", err)
	}

	// 5. Spoofed 30-byte VP8X WebP stub rejected cleanly.
	if _, _, _, err := DecodeUprightImage(makeSpoofedVP8XStub()); !errors.Is(err, ErrUnsupportedImageFormat) {
		t.Fatalf("spoofed VP8X err = %v, want ErrUnsupportedImageFormat", err)
	}
}
