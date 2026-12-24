package attachment

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/shared/protocol"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 200, G: uint8((x + y) % 256), B: 80, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeAnimatedGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{
		color.RGBA{R: 255, G: 0, B: 0, A: 255},
		color.RGBA{R: 0, G: 255, B: 0, A: 255},
	}
	f1 := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	f2 := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	for i := range f2.Pix {
		f2.Pix[i] = 1
	}
	g := &gif.GIF{
		Image: []*image.Paletted{f1, f2},
		Delay: []int{10, 10},
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return buf.Bytes()
}

func makeSpoofedVP8XStub() []byte {
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(22))
	buf.WriteString("WEBP")
	buf.WriteString("VP8X")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(10))
	buf.Write([]byte{0x00, 0x00, 0x00, 0x00, 0x07, 0x00, 0x00, 0x07, 0x00, 0x00})
	return buf.Bytes() // 30 bytes, no VP8/VP8L frame chunk
}

func makeDocxBytes(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := fw.Write(content); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

// buildMinimalTextPDF produces a valid 1-page PDF 1.4 document with extractable ASCII text.
func buildMinimalTextPDF(text string) []byte {
	escaped := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`).Replace(text)
	stream := fmt.Sprintf("BT\n/F1 12 Tf\n72 720 Td\n(%s) Tj\nET\n", escaped)

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, 6)

	writeObj := func(num int, body string) {
		offsets[num] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", num, body)
	}
	writeObj(1, `<< /Type /Catalog /Pages 2 0 R >>`)
	writeObj(2, `<< /Type /Pages /Kids [3 0 R] /Count 1 >>`)
	writeObj(3, `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>`)
	writeObj(4, `<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>`)
	writeObj(5, fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream))

	xrefOffset := buf.Len()
	buf.WriteString("xref\n0 6\n0000000000 65535 f \n")
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefOffset)
	return buf.Bytes()
}

// buildScannedPDFWithJPEG produces a minimal 1-page PDF with zero text layer and an embedded JPEG DCTDecode stream.
func buildScannedPDFWithJPEG(jpegBytes []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, 5)

	writeObj := func(num int, body []byte) {
		offsets[num] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n", num)
		buf.Write(body)
		buf.WriteString("\nendobj\n")
	}
	writeObj(1, []byte(`<< /Type /Catalog /Pages 2 0 R >>`))
	writeObj(2, []byte(`<< /Type /Pages /Kids [3 0 R] /Count 1 >>`))
	writeObj(3, []byte(`<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /XObject << /Im0 4 0 R >> >> >>`))

	var imgObj bytes.Buffer
	fmt.Fprintf(&imgObj, "<< /Type /XObject /Subtype /Image /Width 64 /Height 64 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>\nstream\n", len(jpegBytes))
	imgObj.Write(jpegBytes)
	imgObj.WriteString("\nendstream")
	writeObj(4, imgObj.Bytes())

	xrefOffset := buf.Len()
	buf.WriteString("xref\n0 5\n0000000000 65535 f \n")
	for i := 1; i <= 4; i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size 5 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefOffset)
	return buf.Bytes()
}

func TestLocalFSStorage_AtomicWritePermissionsAndNoTmpDependency(t *testing.T) {
	// Point TMPDIR to a non-existent path to prove read_only: true container compatibility (zero /tmp writes).
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "does-not-exist", "readonly-tmp"))

	baseDir := filepath.Join(t.TempDir(), "attachments")
	st, err := NewLocalFSStorage(baseDir)
	if err != nil {
		t.Fatalf("NewLocalFSStorage: %v", err)
	}
	if st.Driver() != "local" {
		t.Fatalf("Driver() = %q, want local", st.Driver())
	}

	ctx := context.Background()
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	key := BuildStorageKey(now, "ab123456-7890-4abc-9def-1234567890ab")
	payload := []byte("hello atomic local storage")

	if err := st.Put(ctx, key, bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatalf("Put: %v", err)
	}

	ok, err := st.Exists(ctx, key)
	if err != nil || !ok {
		t.Fatalf("Exists = (%v, %v), want (true, nil)", ok, err)
	}

	rc, err := st.Open(ctx, key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("Open content = %q err=%v, want %q", got, err, payload)
	}

	// Verify file permissions 0600, shard dir permissions 0700, and zero leftover .tmp files.
	fullPath := filepath.Join(baseDir, filepath.FromSlash(key))
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(fullPath)
		if err != nil {
			t.Fatalf("stat blob: %v", err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("blob perm = %o, want 0600", fi.Mode().Perm())
		}
		di, err := os.Stat(filepath.Dir(fullPath))
		if err != nil {
			t.Fatalf("stat shard dir: %v", err)
		}
		if di.Mode().Perm() != 0o700 {
			t.Fatalf("shard dir perm = %o, want 0700", di.Mode().Perm())
		}
	}
	entries, err := os.ReadDir(filepath.Dir(fullPath))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("unexpected leftover temp file: %s", e.Name())
		}
	}

	// Reject path traversal & invalid keys.
	badKeys := []string{
		"../etc/passwd",
		"/etc/passwd",
		"2026/12/ab/../../secret.bin",
		"2026/12/ab/foo.exe",
		"2026/12/ab/UPPERCASE.bin",
		"2026/12/ab/id_p6.jpg",
	}
	for _, bk := range badKeys {
		if err := st.Put(ctx, bk, bytes.NewReader([]byte("x")), 1); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("Put(%q) err = %v, want ErrInvalidStorageKey", bk, err)
		}
		if _, err := st.Open(ctx, bk); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("Open(%q) err = %v, want ErrInvalidStorageKey", bk, err)
		}
		if err := st.Delete(ctx, bk); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("Delete(%q) err = %v, want ErrInvalidStorageKey", bk, err)
		}
	}

	// Delete removes file cleanly and is idempotent.
	if err := st.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := st.Delete(ctx, key); err != nil {
		t.Fatalf("second Delete (idempotent): %v", err)
	}
	if ok, err := st.Exists(ctx, key); err != nil || ok {
		t.Fatalf("Exists after Delete = (%v, %v), want (false, nil)", ok, err)
	}
	if _, err := st.Open(ctx, key); !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("Open after Delete err = %v, want ErrBlobNotFound", err)
	}
}

func TestMemoryAttachmentStorage_CRUDAndKeyValidation(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryAttachmentStorage()
	if m.Driver() != "memory" {
		t.Fatalf("Driver() = %q", m.Driver())
	}
	key := BuildScannedPageKey(time.Now().UTC(), "cd987654-3210-4def-8abc-1234567890cd", 2)
	if err := m.Put(ctx, key, bytes.NewReader([]byte("jpgdata")), 7); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if m.Count() != 1 {
		t.Fatalf("Count = %d, want 1", m.Count())
	}
	rc, err := m.Open(ctx, key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != "jpgdata" {
		t.Fatalf("got %q, want jpgdata", got)
	}
	if err := m.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if m.Count() != 0 {
		t.Fatalf("Count after delete = %d, want 0", m.Count())
	}
	if err := m.Put(ctx, "../bad.bin", bytes.NewReader([]byte("x")), 1); !errors.Is(err, ErrInvalidStorageKey) {
		t.Fatalf("expected ErrInvalidStorageKey, got %v", err)
	}
}

func TestParseUpload_ImagesAndPrepareImageForLLM(t *testing.T) {
	ctx := context.Background()

	// 1. Valid PNG (800x600) produces thumbnail <= 360px & <= 128 KiB.
	pngBytes := makeTestPNG(t, 800, 600)
	parsed, err := ParseUpload(ctx, "screenshot.png", "application/octet-stream", pngBytes)
	if err != nil {
		t.Fatalf("ParseUpload PNG: %v", err)
	}
	if parsed.Kind != protocol.AttachmentKindImage || parsed.MIMEType != "image/png" {
		t.Fatalf("unexpected kind/mime: %s / %s", parsed.Kind, parsed.MIMEType)
	}
	if parsed.Width == nil || *parsed.Width != 800 || parsed.Height == nil || *parsed.Height != 600 {
		t.Fatalf("unexpected dims: %v x %v", parsed.Width, parsed.Height)
	}
	if len(parsed.ThumbData) == 0 || len(parsed.ThumbData) > protocol.MaxAttachmentThumbBytes {
		t.Fatalf("invalid thumb size: %d", len(parsed.ThumbData))
	}
	thumbCfg, _, err := image.DecodeConfig(bytes.NewReader(parsed.ThumbData))
	if err != nil {
		t.Fatalf("decode thumb config: %v", err)
	}
	if thumbCfg.Width > protocol.MaxAttachmentThumbEdge || thumbCfg.Height > protocol.MaxAttachmentThumbEdge {
		t.Fatalf("thumb exceeds max edge: %dx%d", thumbCfg.Width, thumbCfg.Height)
	}

	// 2. Animated GIF extracts first frame and PrepareImageForLLM converts to static PNG/JPEG.
	gifBytes := makeAnimatedGIF(t, 64, 48)
	parsedGIF, err := ParseUpload(ctx, "anim.gif", "image/gif", gifBytes)
	if err != nil {
		t.Fatalf("ParseUpload GIF: %v", err)
	}
	if parsedGIF.MIMEType != "image/gif" || len(parsedGIF.ThumbData) == 0 {
		t.Fatalf("unexpected GIF parse: mime=%s thumb=%d", parsedGIF.MIMEType, len(parsedGIF.ThumbData))
	}
	llmData, llmMIME, err := PrepareImageForLLM(gifBytes, "image/gif")
	if err != nil {
		t.Fatalf("PrepareImageForLLM GIF: %v", err)
	}
	if llmMIME == "image/gif" || len(llmData) == 0 {
		t.Fatalf("expected GIF to be converted to static image, got %s", llmMIME)
	}

	// 3. Large image (2400x1200) is downscaled by PrepareImageForLLM to <= 1568px.
	bigPNG := makeTestPNG(t, 2400, 1200)
	scaledData, _, err := PrepareImageForLLM(bigPNG, "image/png")
	if err != nil {
		t.Fatalf("PrepareImageForLLM large PNG: %v", err)
	}
	scaledCfg, _, err := image.DecodeConfig(bytes.NewReader(scaledData))
	if err != nil {
		t.Fatalf("decode scaled config: %v", err)
	}
	if scaledCfg.Width > protocol.MaxAttachmentLLMImageEdge || scaledCfg.Height > protocol.MaxAttachmentLLMImageEdge {
		t.Fatalf("scaled image still exceeds %dpx: %dx%d", protocol.MaxAttachmentLLMImageEdge, scaledCfg.Width, scaledCfg.Height)
	}
}

func TestParseUpload_ImageSecurityRejections(t *testing.T) {
	ctx := context.Background()

	// 1. Oversized image (>10 MiB) -> 413.
	over10MiB := make([]byte, protocol.MaxImageAttachmentBytes+64)
	copy(over10MiB, makeTestPNG(t, 8, 8))
	_, err := ParseUpload(ctx, "huge.png", "image/png", over10MiB)
	var apiErr *httpx.AppError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus != 413 {
		t.Fatalf("oversized image err = %v, want 413 AppError", err)
	}

	// 2. SVG spoofed as .png -> 400.
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	if _, err := ParseUpload(ctx, "xss.png", "image/png", svg); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
		t.Fatalf("spoofed SVG err = %v, want 400 AppError", err)
	}

	// 3. HTML spoofed as .jpg -> 400.
	html := []byte(`<!doctype html><html><body><script>alert(1)</script></body></html>`)
	if _, err := ParseUpload(ctx, "page.jpg", "image/jpeg", html); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
		t.Fatalf("spoofed HTML err = %v, want 400 AppError", err)
	}

	// 4. Spoofed 30-byte VP8X WebP stub -> 400.
	if _, err := ParseUpload(ctx, "stub.webp", "image/webp", makeSpoofedVP8XStub()); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
		t.Fatalf("spoofed VP8X WebP err = %v, want 400 AppError", err)
	}

	// 5. Image exceeding 4096px dimension limit -> 400.
	widePNG := makeTestPNG(t, 4100, 16)
	if _, err := ParseUpload(ctx, "wide.png", "image/png", widePNG); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
		t.Fatalf(">4096px PNG err = %v, want 400 AppError", err)
	}

	// 6. Executable ELF disguised as .txt -> 400.
	elf := append([]byte{0x7F, 'E', 'L', 'F', 0x02, 0x01, 0x01, 0x00}, bytes.Repeat([]byte{0x00}, 64)...)
	if _, err := ParseUpload(ctx, "notes.txt", "text/plain", elf); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
		t.Fatalf("ELF disguised as txt err = %v, want 400 AppError", err)
	}
}

func TestParseUpload_DocxExtractionAndZipBombDefenses(t *testing.T) {
	ctx := context.Background()

	// 1. Valid .docx with heading, paragraph, and table.
	docXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p>
      <w:pPr><w:pStyle w:val="Heading1"/></w:pPr>
      <w:r><w:t>Architecture Plan</w:t></w:r>
    </w:p>
    <w:p>
      <w:r><w:t>Fairy V2.1 supports multimodal documents.</w:t></w:r>
    </w:p>
    <w:tbl>
      <w:tr>
        <w:tc><w:p><w:r><w:t>Tier</w:t></w:r></w:p></w:tc>
        <w:tc><w:p><w:r><w:t>Limit</w:t></w:r></w:p></w:tc>
      </w:tr>
      <w:tr>
        <w:tc><w:p><w:r><w:t>Doc</w:t></w:r></w:p></w:tc>
        <w:tc><w:p><w:r><w:t>20MiB</w:t></w:r></w:p></w:tc>
      </w:tr>
    </w:tbl>
  </w:body>
</w:document>`
	docxBytes := makeDocxBytes(t, map[string][]byte{
		"[Content_Types].xml": []byte(`<Types/>`),
		"word/document.xml":   []byte(docXML),
	})
	parsed, err := ParseUpload(ctx, "spec.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", docxBytes)
	if err != nil {
		t.Fatalf("ParseUpload valid docx: %v", err)
	}
	if parsed.Kind != protocol.AttachmentKindDocument {
		t.Fatalf("kind = %s, want document", parsed.Kind)
	}
	for _, want := range []string{"# Architecture Plan", "Fairy V2.1 supports multimodal documents.", "Tier", "20MiB"} {
		if !strings.Contains(parsed.ExtractedText, want) {
			t.Fatalf("docx extracted text missing %q; got:\n%s", want, parsed.ExtractedText)
		}
	}

	// 2. Zip Bomb: path traversal entry.
	var apiErr *httpx.AppError
	traversalZip := makeDocxBytes(t, map[string][]byte{
		"word/document.xml": []byte(docXML),
		"../../evil.txt":    []byte("boom"),
	})
	if _, err := ParseUpload(ctx, "traversal.docx", "", traversalZip); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
		t.Fatalf("traversal docx err = %v, want 400", err)
	}

	// 3. Zip Bomb: >256 entries.
	manyFiles := map[string][]byte{"word/document.xml": []byte(docXML)}
	for i := 0; i < 260; i++ {
		manyFiles[fmt.Sprintf("extra/f%03d.xml", i)] = []byte("<x/>")
	}
	manyZip := makeDocxBytes(t, manyFiles)
	if _, err := ParseUpload(ctx, "many.docx", "", manyZip); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
		t.Fatalf(">256 entries docx err = %v, want 400", err)
	}

	// 4. Zip Bomb: high compression ratio (>100x) / oversized single entry (>8 MiB).
	bombPayload := bytes.Repeat([]byte("A"), 9*1024*1024)
	bombDocXML := append([]byte(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>`), bombPayload...)
	bombDocXML = append(bombDocXML, []byte(`</w:t></w:r></w:p></w:body></w:document>`)...)
	bombZip := makeDocxBytes(t, map[string][]byte{
		"word/document.xml": bombDocXML,
	})
	if _, err := ParseUpload(ctx, "bomb.docx", "", bombZip); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
		t.Fatalf("zip bomb docx err = %v, want 400", err)
	}
}

func TestParseUpload_PDFTextScannedBitmapAndFriendlyWarning(t *testing.T) {
	ctx := context.Background()

	// 1. Text PDF extracts text cleanly and is NOT flagged as scanned.
	textPDF := buildMinimalTextPDF("Fairy V2.1 pure Go PDF extraction works cleanly across all platforms without CGO.")
	parsedText, err := ParseUpload(ctx, "report.pdf", "application/pdf", textPDF)
	if err != nil {
		t.Fatalf("ParseUpload text PDF: %v", err)
	}
	if parsedText.IsScannedPDF {
		t.Fatalf("text PDF unexpectedly flagged as scanned: warning=%q text=%q", parsedText.ParseWarning, parsedText.ExtractedText)
	}
	if !strings.Contains(parsedText.ExtractedText, "Fairy V2.1 pure Go PDF extraction") {
		t.Fatalf("unexpected extracted PDF text: %q", parsedText.ExtractedText)
	}

	// 2. Scanned PDF with embedded JPEG (DCTDecode) extracts page bitmap for vision models.
	pageJPEG := makeTestJPEG(t, 64, 64)
	scannedJPEG := buildScannedPDFWithJPEG(pageJPEG)
	parsedScanned, err := ParseUpload(ctx, "scan.pdf", "application/pdf", scannedJPEG)
	if err != nil {
		t.Fatalf("ParseUpload scanned JPEG PDF: %v", err)
	}
	if !parsedScanned.IsScannedPDF {
		t.Fatalf("expected IsScannedPDF=true")
	}
	if len(parsedScanned.ScannedPageImages) != 1 {
		t.Fatalf("expected 1 extracted scanned page image, got %d", len(parsedScanned.ScannedPageImages))
	}

	// 3. Unreadable / corrupted PDF falls back cleanly to fixed friendly warning with ZERO codec jargon.
	corruptPDF := []byte("%PDF-1.7\n1 0 obj\n<< /Encrypt << /Filter /Standard >> /JBIG2Decode /DCTDecode >>\nendobj\n%%EOF\n")
	parsedCorrupt, err := ParseUpload(ctx, "encrypted.pdf", "application/pdf", corruptPDF)
	if err != nil {
		t.Fatalf("ParseUpload unreadable PDF should fallback gracefully, got err: %v", err)
	}
	if !parsedCorrupt.IsScannedPDF {
		t.Fatalf("expected IsScannedPDF=true on unreadable PDF")
	}
	if parsedCorrupt.ParseWarning != protocol.ScannedPDFUnreadableWarning {
		t.Fatalf("ParseWarning = %q, want %q", parsedCorrupt.ParseWarning, protocol.ScannedPDFUnreadableWarning)
	}
	for _, forbidden := range []string{"JBIG2", "DCTDecode", "FlateDecode", "CCITTFax", "JPXDecode"} {
		if strings.Contains(strings.ToUpper(parsedCorrupt.ParseWarning), strings.ToUpper(forbidden)) ||
			strings.Contains(strings.ToUpper(parsedCorrupt.SummaryPlaceholder), strings.ToUpper(forbidden)) {
			t.Fatalf("user-facing warning/summary leaked technical PDF term %q: warn=%q summary=%q", forbidden, parsedCorrupt.ParseWarning, parsedCorrupt.SummaryPlaceholder)
		}
	}
}

func TestParseUpload_TextMarkdownTruncationAndFilenameSanitization(t *testing.T) {
	ctx := context.Background()

	// 1. Long Markdown (>128 KiB) sets ExtractedTruncated=true and caps stored text.
	longMD := strings.Repeat("# Section\nThis is a detailed engineering note about Fairy V2.1 multimodal context budgets.\n", 2500)
	parsed, err := ParseUpload(ctx, "../../notes/my\x00doc\r\n.md", "text/markdown", []byte(longMD))
	if err != nil {
		t.Fatalf("ParseUpload long md: %v", err)
	}
	if !parsed.ExtractedTruncated {
		t.Fatalf("expected ExtractedTruncated=true for >128 KiB doc")
	}
	if len(parsed.ExtractedText) > maxExtractedTextBytes {
		t.Fatalf("ExtractedText exceeded 128 KiB: %d", len(parsed.ExtractedText))
	}
	if strings.ContainsAny(parsed.Filename, "/\\\x00\r\n") {
		t.Fatalf("SanitizeFilename left unsafe chars: %q", parsed.Filename)
	}

	// 2. Invalid UTF-8 rejected.
	var apiErr *httpx.AppError
	if _, err := ParseUpload(ctx, "bad.txt", "text/plain", []byte{0xff, 0xfe, 0xfd}); !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 {
		t.Fatalf("invalid UTF-8 err = %v, want 400", err)
	}

	// 3. ETag matching helper.
	if !MatchETag(`"abc123"`, `"abc123"`) || !MatchETag(`W/"abc123", "other"`, `"abc123"`) || !MatchETag(`*`, `"abc123"`) {
		t.Fatalf("MatchETag failed positive cases")
	}
	if MatchETag(`"different"`, `"abc123"`) {
		t.Fatalf("MatchETag matched mismatched ETag")
	}
}
