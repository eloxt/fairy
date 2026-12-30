package attachment

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"os"
	"strings"
	"testing"
	"unicode"

	"golang.org/x/text/encoding/simplifiedchinese"
	xunicode "golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func makeZipWithEntries(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	return makeDocxBytes(t, entries)
}

func makeZipWithSymlink(t *testing.T, baseEntries map[string][]byte, linkName, linkTarget string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range baseEntries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip.Create(%s): %v", name, err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatalf("zip write(%s): %v", name, err)
		}
	}
	hdr := &zip.FileHeader{
		Name:   linkName,
		Method: zip.Deflate,
	}
	hdr.SetMode(os.ModeSymlink | 0o777)
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatalf("zip.CreateHeader symlink: %v", err)
	}
	if _, err := w.Write([]byte(linkTarget)); err != nil {
		t.Fatalf("zip write symlink: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip.Close: %v", err)
	}
	return buf.Bytes()
}

func TestParseUpload_V210LightweightFormatsAndEncodings(t *testing.T) {
	ctx := context.Background()

	// 1. Valid .xlsx -> lightweight metadata, zero ExtractedText.
	xlsxBytes := makeZipWithEntries(t, map[string][]byte{
		"[Content_Types].xml": []byte(`<Types/>`),
		"xl/workbook.xml":     []byte(`<workbook><sheets><sheet name="Q3预算" sheetId="1"/></sheets></workbook>`),
	})
	parsedXLSX, err := ParseUpload(ctx, "Q3预算.xlsx", "application/octet-stream", xlsxBytes)
	if err != nil {
		t.Fatalf("ParseUpload .xlsx: %v", err)
	}
	if parsedXLSX.MIMEType != protocol.AttachmentMIMEXLSX || parsedXLSX.ExtractedText != "" || parsedXLSX.ExtractedTruncated {
		t.Fatalf("unexpected xlsx parsed: %+v", parsedXLSX)
	}
	if !strings.HasPrefix(parsedXLSX.SummaryPlaceholder, "[Spreadsheet: Q3预算.xlsx") {
		t.Fatalf("unexpected xlsx placeholder: %q", parsedXLSX.SummaryPlaceholder)
	}

	// 2. Valid .pptx -> lightweight metadata, zero ExtractedText.
	pptxBytes := makeZipWithEntries(t, map[string][]byte{
		"[Content_Types].xml":  []byte(`<Types/>`),
		"ppt/presentation.xml": []byte(`<p:presentation/>`),
	})
	parsedPPTX, err := ParseUpload(ctx, "方案.pptx", "", pptxBytes)
	if err != nil {
		t.Fatalf("ParseUpload .pptx: %v", err)
	}
	if parsedPPTX.MIMEType != protocol.AttachmentMIMEPPTX || parsedPPTX.ExtractedText != "" {
		t.Fatalf("unexpected pptx parsed: %+v", parsedPPTX)
	}
	if !strings.HasPrefix(parsedPPTX.SummaryPlaceholder, "[Presentation: 方案.pptx") {
		t.Fatalf("unexpected pptx placeholder: %q", parsedPPTX.SummaryPlaceholder)
	}

	// 3. GBK / GB18030 Chinese CSV -> accepted with TextEncoding="gb18030" and raw bytes SHA256 preserved.
	utf8CSV := "部门,季度,预算金额\n研发中心,Q3,1280000\n市场部,Q3,640000\n"
	gbkCSV, _, err := transform.Bytes(simplifiedchinese.GB18030.NewEncoder(), []byte(utf8CSV))
	if err != nil {
		t.Fatalf("encode GB18030: %v", err)
	}
	parsedGBK, err := ParseUpload(ctx, "finance.csv", "text/csv", gbkCSV)
	if err != nil {
		t.Fatalf("ParseUpload GB18030 CSV: %v", err)
	}
	wantSHA := sha256.Sum256(gbkCSV)
	if parsedGBK.TextEncoding != "gb18030" || parsedGBK.ExtractedText != "" || parsedGBK.SHA256 != hex.EncodeToString(wantSHA[:]) {
		t.Fatalf("unexpected GB18030 parsed: enc=%q text=%q sha=%s", parsedGBK.TextEncoding, parsedGBK.ExtractedText, parsedGBK.SHA256)
	}

	// 4. UTF-16LE BOM and UTF-16BE BOM text documents.
	for _, tc := range []struct {
		name    string
		endian  xunicode.Endianness
		wantEnc string
	}{
		{"utf16le.txt", xunicode.LittleEndian, "utf-16le"},
		{"utf16be.txt", xunicode.BigEndian, "utf-16be"},
	} {
		enc := xunicode.UTF16(tc.endian, xunicode.UseBOM).NewEncoder()
		encoded, _, err := transform.Bytes(enc, []byte("Fairy V2.10 UTF-16 测试文档\n第二行内容\n"))
		if err != nil {
			t.Fatalf("encode %s: %v", tc.name, err)
		}
		parsed, err := ParseUpload(ctx, tc.name, "text/plain", encoded)
		if err != nil {
			t.Fatalf("ParseUpload %s: %v", tc.name, err)
		}
		if parsed.TextEncoding != tc.wantEnc || parsed.ExtractedText != "" {
			t.Fatalf("%s: enc=%q want=%q text=%q", tc.name, parsed.TextEncoding, tc.wantEnc, parsed.ExtractedText)
		}
	}

	// 5. PDF mentioning "/Encrypt" inside plain text content stream is NOT falsely flagged as encrypted.
	pdfMentioningEncrypt := buildMinimalTextPDF("This document explains how PDF /Encrypt dictionaries work.")
	parsedPDF, err := ParseUpload(ctx, "guide.pdf", "application/pdf", pdfMentioningEncrypt)
	if err != nil {
		t.Fatalf("ParseUpload guide.pdf: %v", err)
	}
	if parsedPDF.IsEncrypted {
		t.Fatalf("PDF mentioning /Encrypt inside content stream was falsely marked IsEncrypted=true")
	}
	if parsedPDF.PageCount == nil || *parsedPDF.PageCount != 1 {
		t.Fatalf("expected PageCount=1, got %v", parsedPDF.PageCount)
	}
	if parsedPDF.ExtractedText != "" {
		t.Fatalf("expected lightweight PDF upload with empty ExtractedText")
	}
}

func TestParseUpload_OfficeZipBombDefensesAcrossDocxXlsxPptx(t *testing.T) {
	ctx := context.Background()

	formats := []struct {
		filename string
		required map[string][]byte
	}{
		{
			filename: "doc.docx",
			required: map[string][]byte{
				"[Content_Types].xml": []byte(`<Types/>`),
				"word/document.xml":   []byte(`<w:document/>`),
			},
		},
		{
			filename: "sheet.xlsx",
			required: map[string][]byte{
				"[Content_Types].xml": []byte(`<Types/>`),
				"xl/workbook.xml":     []byte(`<workbook/>`),
			},
		},
		{
			filename: "deck.pptx",
			required: map[string][]byte{
				"[Content_Types].xml":  []byte(`<Types/>`),
				"ppt/presentation.xml": []byte(`<p:presentation/>`),
			},
		},
	}

	for _, f := range formats {
		var apiErr *httpx.AppError

		// 1. >256 entries.
		many := map[string][]byte{}
		for k, v := range f.required {
			many[k] = v
		}
		for i := 0; i < 260; i++ {
			many[fmt.Sprintf("extra/item_%03d.xml", i)] = []byte("<x/>")
		}
		if _, err := ParseUpload(ctx, f.filename, "", makeZipWithEntries(t, many)); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
			t.Fatalf("%s >256 entries err=%v, want 400", f.filename, err)
		}

		// 2. Single entry >8 MiB.
		bigEntry := map[string][]byte{}
		for k, v := range f.required {
			bigEntry[k] = v
		}
		bigEntry["payload/huge.xml"] = bytes.Repeat([]byte("A"), 9*1024*1024)
		if _, err := ParseUpload(ctx, f.filename, "", makeZipWithEntries(t, bigEntry)); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
			t.Fatalf("%s >8MiB entry err=%v, want 400", f.filename, err)
		}

		// 3. Compression ratio >100x (5 MiB of 'A' compresses to ~5 KiB -> >1000x ratio even though <8 MiB single entry).
		ratioBomb := map[string][]byte{}
		for k, v := range f.required {
			ratioBomb[k] = v
		}
		ratioBomb["payload/ratio.xml"] = bytes.Repeat([]byte("Z"), 5*1024*1024)
		if _, err := ParseUpload(ctx, f.filename, "", makeZipWithEntries(t, ratioBomb)); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
			t.Fatalf("%s >100x ratio err=%v, want 400", f.filename, err)
		}

		// 4. Path traversal entry.
		traversal := map[string][]byte{}
		for k, v := range f.required {
			traversal[k] = v
		}
		traversal["../escape.txt"] = []byte("evil")
		if _, err := ParseUpload(ctx, f.filename, "", makeZipWithEntries(t, traversal)); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
			t.Fatalf("%s path traversal err=%v, want 400", f.filename, err)
		}

		// 5. Symlink entry.
		symlinkZip := makeZipWithSymlink(t, f.required, "xl/link.xml", "/etc/passwd")
		if _, err := ParseUpload(ctx, f.filename, "", symlinkZip); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
			t.Fatalf("%s symlink err=%v, want 400", f.filename, err)
		}

		// 6. Missing required manifest entry.
		missing := map[string][]byte{"[Content_Types].xml": []byte(`<Types/>`)}
		if _, err := ParseUpload(ctx, f.filename, "", makeZipWithEntries(t, missing)); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
			t.Fatalf("%s missing required entry err=%v, want 400", f.filename, err)
		}
	}

	// Mismatched extensions and plain .zip rejected.
	var apiErr *httpx.AppError
	if _, err := ParseUpload(ctx, "fake.xlsx", "", []byte("not a zip")); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
		t.Fatalf("non-zip .xlsx err=%v, want 400", err)
	}
	if _, err := ParseUpload(ctx, "fake.pptx", "", []byte("not a zip")); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
		t.Fatalf("non-zip .pptx err=%v, want 400", err)
	}
	genericZip := makeZipWithEntries(t, map[string][]byte{"a.txt": []byte("hello")})
	if _, err := ParseUpload(ctx, "archive.zip", "", genericZip); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
		t.Fatalf("plain .zip err=%v, want 400", err)
	}
}

func TestPrepareImagesForLLM_3700KB_AnthropicSafe(t *testing.T) {
	// Generate a high-entropy 2200x2200 random-noise PNG (incompressible as PNG, >14 MB raw PNG).
	rng := rand.New(rand.NewSource(42))
	img := image.NewNRGBA(image.Rect(0, 0, 2200, 2200))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = uint8(rng.Intn(256))
		img.Pix[i+1] = uint8(rng.Intn(256))
		img.Pix[i+2] = uint8(rng.Intn(256))
		img.Pix[i+3] = 255
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}

	// Deliberately pass a wrong declared MIME ("image/webp") to confirm real magic-byte MIME wins.
	slices, err := PrepareImagesForLLM(pngBuf.Bytes(), "image/webp")
	if err != nil {
		t.Fatalf("PrepareImagesForLLM: %v", err)
	}
	if len(slices) != 1 {
		t.Fatalf("expected 1 slice for 2200x2200 square image, got %d", len(slices))
	}
	s := slices[0]
	if len(s.Data) == 0 || len(s.Data) > protocol.MaxAttachmentLLMImageBytes {
		t.Fatalf("encoded bytes %d exceed MaxAttachmentLLMImageBytes (%d)", len(s.Data), protocol.MaxAttachmentLLMImageBytes)
	}
	base64Len := ((len(s.Data) + 2) / 3) * 4
	if base64Len >= 5_000_000 {
		t.Fatalf("Base64 size %d >= 5,000,000 Anthropic limit", base64Len)
	}
	realMIME, ok := sniffExactImageMIME(s.Data)
	if !ok || s.MIMEType != realMIME {
		t.Fatalf("MIMEType %q does not match sniffed magic %q (ok=%v)", s.MIMEType, realMIME, ok)
	}

	// Also verify a small JPEG passed with spoofed declared MIME "image/png" returns real "image/jpeg".
	smallJPG := makeTestJPEG(t, 128, 128)
	jpgSlices, err := PrepareImagesForLLM(smallJPG, "image/png")
	if err != nil {
		t.Fatalf("PrepareImagesForLLM small JPEG: %v", err)
	}
	if len(jpgSlices) != 1 || jpgSlices[0].MIMEType != "image/jpeg" {
		t.Fatalf("expected real image/jpeg MIME, got %+v", jpgSlices)
	}
}

func makeBandedImage(w, h int, vertical bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	topBand := color.NRGBA{R: 255, G: 0, B: 0, A: 255}    // Red at start
	midBand := color.NRGBA{R: 0, G: 255, B: 0, A: 255}    // Green in middle
	tailBand := color.NRGBA{R: 0, G: 0, B: 255, A: 255}   // Blue at end
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			pos, total := y, h
			if !vertical {
				pos, total = x, w
			}
			var c color.NRGBA
			switch {
			case pos < 120:
				c = topBand
			case pos >= total-120:
				c = tailBand
			default:
				c = midBand
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func encodeTestPNGImage(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestPrepareImagesForLLM_VerticalSlice_And_RetinaNoFalseSlice(t *testing.T) {
	// 1. 1080x5000 vertical scrolling screenshot -> sliced with 64px overlap, <=8 slices, full coverage.
	vertImg := makeBandedImage(1080, 5000, true)
	vertPlans := planImageSlices(vertImg.Bounds())
	if len(vertPlans) < 2 || len(vertPlans) > llmSliceMaxCount {
		t.Fatalf("1080x5000 plan count = %d, want 2..8", len(vertPlans))
	}
	for i := 1; i < len(vertPlans); i++ {
		overlapSrc := vertPlans[i-1].srcRect.Max.Y - vertPlans[i].srcRect.Min.Y
		if overlapSrc < 60 {
			t.Fatalf("1080x5000 slice %d-%d overlap too small: %dpx", i-1, i, overlapSrc)
		}
	}
	if vertPlans[0].srcRect.Min.Y != 0 || vertPlans[len(vertPlans)-1].srcRect.Max.Y != 5000 {
		t.Fatalf("1080x5000 slices did not cover full height [0, 5000]: first=%v last=%v",
			vertPlans[0].srcRect, vertPlans[len(vertPlans)-1].srcRect)
	}

	vertSlices, err := PrepareImagesForLLM(encodeTestPNGImage(t, vertImg), "image/png")
	if err != nil {
		t.Fatalf("PrepareImagesForLLM 1080x5000: %v", err)
	}
	if len(vertSlices) != len(vertPlans) {
		t.Fatalf("slice count = %d, want %d", len(vertSlices), len(vertPlans))
	}
	for i, s := range vertSlices {
		if s.SliceIdx != i || s.Total != len(vertSlices) {
			t.Fatalf("slice %d metadata mismatch: idx=%d total=%d", i, s.SliceIdx, s.Total)
		}
		if s.Width > llmSliceShortMax || s.Height > llmSliceLong {
			t.Fatalf("slice %d dims %dx%d exceed %dx%d", i, s.Width, s.Height, llmSliceShortMax, llmSliceLong)
		}
		if len(s.Data) > protocol.MaxAttachmentLLMImageBytes {
			t.Fatalf("slice %d bytes %d exceed budget", i, len(s.Data))
		}
	}
	// Verify top red band is in first slice and bottom blue band is in last slice.
	firstImg, err := jpeg.Decode(bytes.NewReader(vertSlices[0].Data))
	if err != nil {
		t.Fatalf("decode first slice: %v", err)
	}
	assertColorClose(t, "1080x5000 first slice top", firstImg.At(firstImg.Bounds().Dx()/2, 8), color.NRGBA{R: 255, G: 0, B: 0, A: 255})

	lastImg, err := jpeg.Decode(bytes.NewReader(vertSlices[len(vertSlices)-1].Data))
	if err != nil {
		t.Fatalf("decode last slice: %v", err)
	}
	assertColorClose(t, "1080x5000 last slice bottom", lastImg.At(lastImg.Bounds().Dx()/2, lastImg.Bounds().Dy()-8), color.NRGBA{R: 0, G: 0, B: 255, A: 255})

	// 2. 1080x20000 ultra-long image -> proportionally downscaled to 11840px and cut into EXACTLY 8 slices covering 100% (no tail drop).
	ultraImg := makeBandedImage(1080, 20000, true)
	ultraPlans := planImageSlices(ultraImg.Bounds())
	if len(ultraPlans) != 8 {
		t.Fatalf("1080x20000 plan count = %d, want exactly 8", len(ultraPlans))
	}
	if ultraPlans[0].srcRect.Min.Y != 0 || ultraPlans[7].srcRect.Max.Y != 20000 {
		t.Fatalf("1080x20000 must cover 100%% [0, 20000], got first=%v last=%v", ultraPlans[0].srcRect, ultraPlans[7].srcRect)
	}
	ultraSlices, err := prepareLLMImagesFromImage(ultraImg, "png")
	if err != nil {
		t.Fatalf("prepareLLMImagesFromImage 1080x20000: %v", err)
	}
	if len(ultraSlices) != 8 {
		t.Fatalf("1080x20000 slice count = %d, want 8", len(ultraSlices))
	}
	ultraLast, err := jpeg.Decode(bytes.NewReader(ultraSlices[7].Data))
	if err != nil {
		t.Fatalf("decode ultra last slice: %v", err)
	}
	assertColorClose(t, "1080x20000 slice 7 bottom (no tail drop)", ultraLast.At(ultraLast.Bounds().Dx()/2, ultraLast.Bounds().Dy()-4), color.NRGBA{R: 0, G: 0, B: 255, A: 255})

	// 3. 2880x1800 Retina desktop screenshot -> MUST NOT be sliced (PM-715).
	retinaPNG := makeTestPNG(t, 2880, 1800)
	retinaSlices, err := PrepareImagesForLLM(retinaPNG, "image/png")
	if err != nil {
		t.Fatalf("PrepareImagesForLLM 2880x1800: %v", err)
	}
	if len(retinaSlices) != 1 || retinaSlices[0].Total != 1 {
		t.Fatalf("2880x1800 Retina screenshot must NOT be sliced, got %d slices", len(retinaSlices))
	}
	if retinaSlices[0].Width > protocol.MaxAttachmentLLMImageEdge || retinaSlices[0].Height > protocol.MaxAttachmentLLMImageEdge {
		t.Fatalf("Retina scaled dims %dx%d exceed %d", retinaSlices[0].Width, retinaSlices[0].Height, protocol.MaxAttachmentLLMImageEdge)
	}

	// 4. 5000x1000 horizontal panorama -> sliced horizontally (>4000px & aspect 5.0 > 2.5).
	horizImg := makeBandedImage(5000, 1000, false)
	horizSlices, err := PrepareImagesForLLM(encodeTestPNGImage(t, horizImg), "image/png")
	if err != nil {
		t.Fatalf("PrepareImagesForLLM 5000x1000: %v", err)
	}
	if len(horizSlices) < 2 || len(horizSlices) > llmSliceMaxCount {
		t.Fatalf("5000x1000 horizontal image slice count = %d, want 2..8", len(horizSlices))
	}

	// 5. EXIF orientation=6 vertical long JPEG (stored sideways as 5000x1080 + EXIF=6) -> uprighted to 1080x5000 and sliced vertically!
	sideways := ApplyOrientation(vertImg, inverseOrientation(6))
	var sidewaysJPG bytes.Buffer
	if err := jpeg.Encode(&sidewaysJPG, sideways, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg.Encode sideways: %v", err)
	}
	exifVertJPG := injectEXIFOrientation(t, sidewaysJPG.Bytes(), 6, "II")
	exifSlices, err := PrepareImagesForLLM(exifVertJPG, "image/jpeg")
	if err != nil {
		t.Fatalf("PrepareImagesForLLM EXIF-6 long JPEG: %v", err)
	}
	if len(exifSlices) != len(vertPlans) {
		t.Fatalf("EXIF-6 1080x5000 slice count = %d, want %d", len(exifSlices), len(vertPlans))
	}
	if exifSlices[0].Width > exifSlices[0].Height {
		t.Fatalf("expected upright vertical slices (W <= H), got %dx%d", exifSlices[0].Width, exifSlices[0].Height)
	}
}

func TestPrepareImagesForLLMWithMaxSlices_R1_P23_PreservesTailAndBoundsAggregateBytes(t *testing.T) {
	// 1. 1080x20000 tall banded image (Red top, Green mid, Blue bottom) constrained to maxSlices=4
	// MUST scale proportionally and cover 100% of [0, 20000] so the bottom blue band is preserved.
	ultraImg := makeBandedImage(1080, 20000, true)
	plans := planImageSlicesWithMax(ultraImg.Bounds(), 4)
	if len(plans) != 4 {
		t.Fatalf("planImageSlicesWithMax(4) count = %d, want 4", len(plans))
	}
	if plans[0].srcRect.Min.Y != 0 || plans[len(plans)-1].srcRect.Max.Y != 20000 {
		t.Fatalf("maxSlices=4 failed to cover full [0, 20000]: first=%v last=%v", plans[0].srcRect, plans[len(plans)-1].srcRect)
	}

	rawTall := encodeTestPNGImage(t, makeBandedImage(1080, 7500, true))
	slices4, err := PrepareImagesForLLMWithMaxSlices(rawTall, "image/png", 4)
	if err != nil {
		t.Fatalf("PrepareImagesForLLMWithMaxSlices(4): %v", err)
	}
	if len(slices4) < 2 || len(slices4) > 4 {
		t.Fatalf("expected 2..4 slices for 1080x7500 with maxSlices=4, got %d", len(slices4))
	}
	lastImg, err := jpeg.Decode(bytes.NewReader(slices4[len(slices4)-1].Data))
	if err != nil {
		t.Fatalf("decode last slice: %v", err)
	}
	assertColorClose(t, "maxSlices=4 last slice bottom (tail preserved)", lastImg.At(lastImg.Bounds().Dx()/2, lastImg.Bounds().Dy()-4), color.NRGBA{R: 0, G: 0, B: 255, A: 255})

	// 2. Multi-slice aggregate byte budget: noisy tall image sliced into n > 1 slices
	// obeys per-slice tightened cap min(MaxAttachmentLLMImageBytes, 18_000_000/n) and total <= 18_000_000.
	rng := rand.New(rand.NewSource(99))
	noisy := image.NewNRGBA(image.Rect(0, 0, 600, 4000))
	for i := 0; i < len(noisy.Pix); i += 4 {
		noisy.Pix[i] = uint8(rng.Intn(256))
		noisy.Pix[i+1] = uint8(rng.Intn(256))
		noisy.Pix[i+2] = uint8(rng.Intn(256))
		noisy.Pix[i+3] = 255
	}
	noisySlices, err := prepareLLMImagesFromImageWithMax(noisy, "png", 8)
	if err != nil {
		t.Fatalf("prepareLLMImagesFromImageWithMax noisy: %v", err)
	}
	if len(noisySlices) < 2 {
		t.Fatalf("expected >=2 slices for 600x4000 noisy image, got %d", len(noisySlices))
	}
	wantPerSliceCap := min(protocol.MaxAttachmentLLMImageBytes, llmMultiSliceAggregateBudgetBytes/len(noisySlices))
	var totalBytes int
	for i, s := range noisySlices {
		if len(s.Data) > wantPerSliceCap {
			t.Fatalf("slice %d size %d exceeds tightened per-slice cap %d", i, len(s.Data), wantPerSliceCap)
		}
		totalBytes += len(s.Data)
	}
	if totalBytes > llmMultiSliceAggregateBudgetBytes {
		t.Fatalf("aggregate multi-slice raw bytes %d exceed %d", totalBytes, llmMultiSliceAggregateBudgetBytes)
	}
}

func containsHanAttachment(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestV221_R2_P1_3_And_P2_1_ImagePlaceholderAndPDFParseWarningPureEnglish(t *testing.T) {
	ctx := context.Background()

	// P1-3: Image attachment SummaryPlaceholder must be pure English "[Image: ... (WxH)]" with 0 CJK.
	img := image.NewNRGBA(image.Rect(0, 0, 24, 16))
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	parsedImg, err := ParseUpload(ctx, "sample_chart.png", "image/png", pngBuf.Bytes())
	if err != nil {
		t.Fatalf("ParseUpload image: %v", err)
	}
	wantPlaceholder := "[Image: sample_chart.png (24x16)]"
	if parsedImg.SummaryPlaceholder != wantPlaceholder {
		t.Fatalf("image SummaryPlaceholder = %q, want %q", parsedImg.SummaryPlaceholder, wantPlaceholder)
	}
	if containsHanAttachment(parsedImg.SummaryPlaceholder) {
		t.Fatalf("image SummaryPlaceholder contains CJK: %q", parsedImg.SummaryPlaceholder)
	}

	// P2-1: Malformed PDF warning in doc_reader / attachment_read output must be pure English (0 CJK).
	corruptPDF := []byte("%PDF-1.7\nnot a valid xref or trailer structure\n%%EOF\n")
	attRow := &store.Attachment{
		ID:       "att-corrupt-r2",
		Filename: "broken.pdf",
		MIMEType: "application/pdf",
	}
	doc, err := parsePDFDocument(ctx, attRow, corruptPDF)
	if err != nil {
		t.Fatalf("parsePDFDocument unexpected error: %v", err)
	}
	if doc.PDFParseWarning == "" {
		t.Fatalf("expected non-empty PDFParseWarning for malformed PDF")
	}
	if containsHanAttachment(doc.PDFParseWarning) {
		t.Fatalf("doc.PDFParseWarning contains CJK: %q", doc.PDFParseWarning)
	}
	readRes := (&AttachmentToolProvider{}).readPDF(ctx, AttachmentToolContext{}, attRow, doc, corruptPDF, AttachmentReadArgs{Offset: 1, Limit: 5}, true)
	if containsHanAttachment(readRes.Content) {
		t.Fatalf("attachment_read output for malformed PDF contains CJK:\n%s", readRes.Content)
	}
	if !strings.Contains(readRes.Content, doc.PDFParseWarning) {
		t.Fatalf("attachment_read output missing English PDFParseWarning:\n%s", readRes.Content)
	}
}
