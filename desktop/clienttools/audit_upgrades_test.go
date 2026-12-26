package clienttools

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestAudit_StripANSIAndShellReliability(t *testing.T) {
	// 1. StripANSI: CSI colors, OSC hyperlink/title, charset switch, \r progress overwrite, C0 control chars.
	raw := "\x1b]0;Terminal Title\x07\x1b[32mOK\x1b[0m \x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\\n10%\r50%\r100% 完成\n\x01\x02hello\tworld\n"
	got := StripANSI(raw)
	want := "OK link\n100% 完成\nhello\tworld\n"
	if got != want {
		t.Fatalf("StripANSI mismatch:\ngot:  %q\nwant: %q", got, want)
	}

	// 2. sanitizeShellEnvWithScratch: blocks __CFBundleIdentifier & injects app-owned scratch TMPDIR/TMP/TEMP.
	t.Setenv("__CFBundleIdentifier", "com.apple.Terminal")
	scratchDir := filepath.Join(t.TempDir(), "scratch")
	env := sanitizeShellEnvWithScratch(os.Environ(), scratchDir)
	var sawCFBundle, sawTMPDIR, sawTMP, sawTEMP bool
	for _, kv := range env {
		key, val, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(key) {
		case "__CFBUNDLEIDENTIFIER":
			sawCFBundle = true
		case "TMPDIR":
			sawTMPDIR = (val == scratchDir)
		case "TMP":
			sawTMP = (val == scratchDir)
		case "TEMP":
			sawTEMP = (val == scratchDir)
		}
	}
	if sawCFBundle {
		t.Fatalf("__CFBundleIdentifier must be stripped from shell env")
	}
	if !sawTMPDIR || !sawTMP || !sawTEMP {
		t.Fatalf("expected TMPDIR/TMP/TEMP=%q, got flags (%v,%v,%v)", scratchDir, sawTMPDIR, sawTMP, sawTEMP)
	}

	// 3. pruneOldScratchEntries removes entries >7d old and keeps fresh entries.
	pruneRoot := t.TempDir()
	oldFile := filepath.Join(pruneRoot, "old.tmp")
	newFile := filepath.Join(pruneRoot, "fresh.tmp")
	if err := os.WriteFile(oldFile, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newFile, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	tenDaysAgo := time.Now().Add(-10 * 24 * time.Hour)
	if err := os.Chtimes(oldFile, tenDaysAgo, tenDaysAgo); err != nil {
		t.Fatal(err)
	}
	pruneOldScratchEntries(pruneRoot, 7*24*time.Hour, time.Now())
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected old scratch file to be pruned")
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatalf("expected fresh scratch file to be preserved: %v", err)
	}

	// 4. Missing cwd returns clear Chinese error before spawning process.
	authDir := t.TempDir()
	cfg := ConfigSnapshot{
		AuthorizedDirs: []string{authDir},
		AllowShellExec: true,
		PermissionMode: protocol.ClientPermissionAllowAll,
	}
	exec := NewExecutor(func() ConfigSnapshot { return cfg }, Dependencies{
		ShellSilentHeartbeatInterval: 30 * time.Millisecond,
	})
	missingCwd := filepath.Join(authDir, "does-not-exist-subdir")
	missingRes := exec.execShellExec(context.Background(), cfg, protocol.WSToolInvokePayload{
		CallID:     "c-missing",
		ApprovalID: "ap-missing",
		ToolName:   "shell_exec",
		Arguments: mustJSON(t, map[string]any{
			"command": "echo hi",
			"cwd":     missingCwd,
		}),
	}, nil)
	if missingRes.OK || missingRes.ErrorCode != "not_found" || !strings.Contains(missingRes.ErrorMessage, "不存在") {
		t.Fatalf("expected clear Chinese missing-cwd error, got: %+v", missingRes)
	}

	if runtime.GOOS == "windows" {
		return
	}

	// 5. Real shell_exec: stderr tagged with [stderr] , ANSI stripped, silent heartbeat updates ElapsedMs.
	var mu sync.Mutex
	var progressEvents []protocol.WSToolProgressPayload
	cmdStr := `printf '\033[31mout-line\033[0m\n'; printf 'err-line\n' >&2; sleep 0.14; printf 'done-line\n'`
	res := exec.execShellExec(context.Background(), cfg, protocol.WSToolInvokePayload{
		CallID:     "c-shell-1",
		ApprovalID: "ap-shell-1",
		ToolName:   "shell_exec",
		Arguments: mustJSON(t, map[string]any{
			"command": cmdStr,
			"cwd":     authDir,
		}),
	}, func(ev protocol.WSToolProgressPayload) {
		mu.Lock()
		progressEvents = append(progressEvents, ev)
		mu.Unlock()
	})
	if !res.OK {
		t.Fatalf("execShellExec failed: %+v", res)
	}
	if strings.Contains(res.Content, "\x1b[") {
		t.Fatalf("expected ANSI stripped from shell result content, got: %q", res.Content)
	}
	if !strings.Contains(res.Content, "out-line") {
		t.Fatalf("expected stdout 'out-line' in content, got: %q", res.Content)
	}
	if !strings.Contains(res.Content, ShellStderrLinePrefix+"err-line") {
		t.Fatalf("expected tagged stderr %q in content, got: %q", ShellStderrLinePrefix+"err-line", res.Content)
	}
	mu.Lock()
	evCopy := append([]protocol.WSToolProgressPayload(nil), progressEvents...)
	mu.Unlock()
	if len(evCopy) < 2 {
		t.Fatalf("expected multiple progress/heartbeat events during silent sleep, got %d", len(evCopy))
	}
	var sawHeartbeatAdvance bool
	for _, ev := range evCopy {
		if strings.Contains(ev.OutputTail, "\x1b[") {
			t.Fatalf("expected ANSI stripped in progress OutputTail, got %q", ev.OutputTail)
		}
		if ev.ElapsedMs >= 30 {
			sawHeartbeatAdvance = true
		}
	}
	if !sawHeartbeatAdvance {
		t.Fatalf("expected silent heartbeat ElapsedMs >= 30ms, events=%+v", evCopy)
	}
}

func TestAudit_FileEditTiersAndConcurrentLocks(t *testing.T) {
	// 1. L2 CRLF preservation (zero \r\r\n) when model sends LF old_text/new_text.
	origCRLF := "line1\r\nalpha = 1\r\nbeta = 2\r\n"
	updated, errCode, errMsg := matchAndReplaceFileEdit(origCRLF, "alpha = 1\nbeta = 2", "alpha = 10\nbeta = 20")
	if errCode != "" || errMsg != "" {
		t.Fatalf("L2 CRLF match failed: code=%q msg=%q", errCode, errMsg)
	}
	if strings.Contains(updated, "\r\r\n") {
		t.Fatalf("must never produce \\r\\r\\n, got %q", updated)
	}
	wantCRLF := "line1\r\nalpha = 10\r\nbeta = 20\r\n"
	if updated != wantCRLF {
		t.Fatalf("CRLF mismatch:\ngot:  %q\nwant: %q", updated, wantCRLF)
	}

	// 2. L3 trailing whitespace/tab tolerant unique match.
	origWS := "func main() {   \n\tfmt.Println(\"hi\")\t \n}\n"
	updatedWS, errCodeWS, errMsgWS := matchAndReplaceFileEdit(origWS, "func main() {\n\tfmt.Println(\"hi\")", "func main() {\n\tfmt.Println(\"hello\")")
	if errCodeWS != "" || errMsgWS != "" {
		t.Fatalf("L3 trailing-ws match failed: code=%q msg=%q", errCodeWS, errMsgWS)
	}
	if !strings.Contains(updatedWS, `fmt.Println("hello")`) {
		t.Fatalf("unexpected L3 result: %q", updatedWS)
	}

	// 3. Multi-match error lists all 1-based line numbers.
	dupText := "header\nfoo = 1\nmid\nfoo = 1\nend\n"
	_, errCode, errMsg = matchAndReplaceFileEdit(dupText, "foo = 1", "foo = 2")
	if errCode != "old_text_ambiguous" || !strings.Contains(errMsg, "2") || !strings.Contains(errMsg, "4") {
		t.Fatalf("expected multi-match error listing lines 2 and 4, got code=%q msg=%q", errCode, errMsg)
	}

	// 4. Zero-match error lists closest candidate lines with line numbers.
	nearText := "alpha\nconfig_timeout = 30\nomega\n"
	_, errCode, errMsg = matchAndReplaceFileEdit(nearText, "config_timeout = 99", "config_timeout = 60")
	if errCode != "old_text_not_found" || !strings.Contains(errMsg, "L2:") || !strings.Contains(errMsg, "config_timeout = 30") {
		t.Fatalf("expected 0-match error with closest candidate L2, got code=%q msg=%q", errCode, errMsg)
	}

	// 5. 5-way concurrent file_edit serialized by pathLockTable with zero lost updates.
	authDir := t.TempDir()
	target := filepath.Join(authDir, "concurrent.txt")
	var initial strings.Builder
	for i := 0; i < 5; i++ {
		fmt.Fprintf(&initial, "slot_%d = OLD\n", i)
	}
	if err := os.WriteFile(target, []byte(initial.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := ConfigSnapshot{
		AuthorizedDirs: []string{authDir},
		AllowFileWrite: true,
		PermissionMode: protocol.ClientPermissionAllowAll,
	}
	exec := NewExecutor(func() ConfigSnapshot { return cfg }, Dependencies{})
	var wg sync.WaitGroup
	errs := make(chan string, 5)
	for i := 0; i < 5; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := exec.execFileEdit(context.Background(), cfg, protocol.WSToolInvokePayload{
				CallID:     fmt.Sprintf("edit-%d", i),
				ApprovalID: fmt.Sprintf("ap-edit-%d", i),
				ToolName:   "file_edit",
				Arguments: mustJSON(t, map[string]any{
					"path":     target,
					"old_text": fmt.Sprintf("slot_%d = OLD", i),
					"new_text": fmt.Sprintf("slot_%d = NEW_%d", i, i),
				}),
			})
			if !res.OK {
				errs <- res.ErrorMessage
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent file_edit failed: %s", e)
	}
	finalBytes, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	finalStr := string(finalBytes)
	for i := 0; i < 5; i++ {
		wantLine := fmt.Sprintf("slot_%d = NEW_%d", i, i)
		if !strings.Contains(finalStr, wantLine) {
			t.Fatalf("lost concurrent edit for %q in:\n%s", wantLine, finalStr)
		}
	}
}

// buildValidCIDUnicodePDF generates a real spec-compliant PDF with xref table, /ToUnicode CMap,
// and two pages of CJK text so github.com/dslipak/pdf parses it end-to-end.
func buildValidCIDUnicodePDF(t *testing.T, path string) {
	t.Helper()
	cmap := strings.Join([]string{
		"/CIDInit /ProcSet findresource begin",
		"12 dict begin",
		"begincmap",
		"/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def",
		"/CMapName /Adobe-Identity-UCS def",
		"/CMapType 2 def",
		"1 begincodespacerange",
		"<0000> <FFFF>",
		"endcodespacerange",
		"4 beginbfchar",
		"<0001> <4F60>", // 你
		"<0002> <597D>", // 好
		"<0003> <4E16>", // 世
		"<0004> <754C>", // 界
		"endbfchar",
		"endcmap",
		"CMapName currentdict /CMap defineresource pop",
		"end",
		"end",
	}, "\n")

	page1Stream := "BT /F1 12 Tf 72 720 Td <00010002> Tj ET\n"
	page2Stream := "BT /F1 12 Tf 72 720 Td <00030004> Tj ET\n"

	objs := []string{
		"1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n",
		"2 0 obj\n<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>\nendobj\n",
		"3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 5 0 R >> >> /Contents 7 0 R >>\nendobj\n",
		"4 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 5 0 R >> >> /Contents 8 0 R >>\nendobj\n",
		"5 0 obj\n<< /Type /Font /Subtype /Type0 /BaseFont /SimSun /Encoding /Identity-H /ToUnicode 6 0 R /DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /SimSun >>] >>\nendobj\n",
		fmt.Sprintf("6 0 obj\n<< /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(cmap), cmap),
		fmt.Sprintf("7 0 obj\n<< /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(page1Stream), page1Stream),
		fmt.Sprintf("8 0 obj\n<< /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(page2Stream), page2Stream),
	}

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, obj := range objs {
		offsets[i] = buf.Len()
		buf.WriteString(obj)
	}
	xrefOffset := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n", len(objs)+1)
	buf.WriteString("0000000000 65535 f \n")
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xrefOffset)
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write CID PDF: %v", err)
	}
}

func TestAudit_PDFDslipakCIDFontAndFallback(t *testing.T) {
	dir := t.TempDir()

	// 1. Real CIDFont + ToUnicode CMap Chinese PDF parsed by dslipak/pdf.
	cidPath := filepath.Join(dir, "chinese_cid.pdf")
	buildValidCIDUnicodePDF(t, cidPath)

	cidBytes, err := os.ReadFile(cidPath)
	if err != nil {
		t.Fatal(err)
	}
	textAll, totalPages, _, err := extractPDFTextLocal(context.Background(), cidBytes, 0, 0)
	if err != nil {
		t.Fatalf("extractPDFTextLocal CID PDF failed: %v", err)
	}
	if totalPages != 2 {
		t.Fatalf("expected 2 pages, got %d", totalPages)
	}
	if !strings.Contains(textAll, "你好") || !strings.Contains(textAll, "世界") {
		t.Fatalf("expected Chinese CID text '你好' and '世界', got %q", textAll)
	}

	// Page range slicing: page 2 only.
	textP2, _, _, err := extractPDFTextLocal(context.Background(), cidBytes, 2, 2)
	if err != nil {
		t.Fatalf("extractPDFTextLocal page 2 failed: %v", err)
	}
	if !strings.Contains(textP2, "世界") || strings.Contains(textP2, "你好") {
		t.Fatalf("expected only page 2 ('世界'), got %q", textP2)
	}

	// 2. Synthetic xref-less FlateDecode PDF falls back cleanly to parsePDFContentStreams.
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	_, _ = zw.Write([]byte("BT /F1 12 Tf (Synthetic Fallback Text 1234567890 ABCDEFGHIJ) Tj ET\n"))
	_ = zw.Close()
	synPDF := "%PDF-1.4\n1 0 obj\n<< /Length " + strconv.Itoa(comp.Len()) + " /Filter /FlateDecode >>\nstream\n" + comp.String() + "\nendstream\nendobj\n%%EOF\n"
	synText, _, _, err := extractPDFTextLocal(context.Background(), []byte(synPDF), 0, 0)
	if err != nil {
		t.Fatalf("fallback PDF parse failed: %v", err)
	}
	if !strings.Contains(synText, "Synthetic Fallback Text") {
		t.Fatalf("expected fallback text, got %q", synText)
	}

	// 3. Empty/scanned PDF returns empty/low text safely without error.
	emptyPDF := []byte("%PDF-1.4\n1 0 obj\n<< /Length 0 >>\nstream\n\nendstream\nendobj\n%%EOF\n")
	emptyText, _, _, err := extractPDFTextLocal(context.Background(), emptyPDF, 0, 0)
	if err != nil {
		t.Fatalf("scanned PDF returned unexpected error: %v", err)
	}
	if strings.TrimSpace(emptyText) != "" {
		t.Fatalf("expected empty text for scanned PDF, got %q", emptyText)
	}
}

// buildJPEGWithExifOrientation encodes img to JPEG and injects an APP1 Exif header with orientation (1..8).
func buildJPEGWithExifOrientation(t *testing.T, img image.Image, orient int) []byte {
	t.Helper()
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, img, &jpeg.Options{Quality: 98}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	data := raw.Bytes()
	if len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
		t.Fatalf("invalid SOI")
	}

	var tiff bytes.Buffer
	tiff.Write([]byte{'M', 'M'})
	_ = binary.Write(&tiff, binary.BigEndian, uint16(42))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(8))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(1))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0x0112))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(3))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(1))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(orient))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(0))

	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	segLen := uint16(len(payload) + 2)

	var out bytes.Buffer
	out.Write(data[:2])
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, segLen)
	out.Write(payload)
	out.Write(data[2:])
	return out.Bytes()
}

func inverseExifTransform(upright *image.RGBA, orient int) *image.RGBA {
	w := upright.Bounds().Dx()
	h := upright.Bounds().Dy()
	var rw, rh int
	if orient >= 5 && orient <= 8 {
		rw, rh = h, w
	} else {
		rw, rh = w, h
	}
	raw := image.NewRGBA(image.Rect(0, 0, rw, rh))
	for ry := 0; ry < rh; ry++ {
		for rx := 0; rx < rw; rx++ {
			var ux, uy int
			switch orient {
			case 1:
				ux, uy = rx, ry
			case 2:
				ux, uy = rw-1-rx, ry
			case 3:
				ux, uy = rw-1-rx, rh-1-ry
			case 4:
				ux, uy = rx, rh-1-ry
			case 5:
				ux, uy = ry, rx
			case 6:
				ux, uy = rh-1-ry, rx
			case 7:
				ux, uy = rh-1-ry, rw-1-rx
			case 8:
				ux, uy = ry, rw-1-rx
			}
			raw.Set(rx, ry, upright.At(ux, uy))
		}
	}
	return raw
}

func TestAudit_JPEGExifOrientationsAndSizeBudget(t *testing.T) {
	// 1. All 8 EXIF orientations decoded upright.
	const uw, uh = 48, 32
	upright := image.NewRGBA(image.Rect(0, 0, uw, uh))
	for y := 0; y < uh; y++ {
		for x := 0; x < uw; x++ {
			switch {
			case x < 16 && y < 12:
				upright.Set(x, y, color.RGBA{R: 230, G: 20, B: 20, A: 255})
			case x >= uw-16 && y >= uh-12:
				upright.Set(x, y, color.RGBA{R: 20, G: 40, B: 230, A: 255})
			default:
				upright.Set(x, y, color.RGBA{R: 240, G: 240, B: 240, A: 255})
			}
		}
	}

	for orient := 1; orient <= 8; orient++ {
		rawSensor := inverseExifTransform(upright, orient)
		jpgBytes := buildJPEGWithExifOrientation(t, rawSensor, orient)

		if gotOrient := ReadJPEGExifOrientation(jpgBytes); gotOrient != orient {
			t.Fatalf("orient %d: ReadJPEGExifOrientation = %d", orient, gotOrient)
		}
		decoded, _, err := DecodeImageUpright(jpgBytes)
		if err != nil {
			t.Fatalf("orient %d: DecodeImageUpright failed: %v", orient, err)
		}
		if decoded.Bounds().Dx() != uw || decoded.Bounds().Dy() != uh {
			t.Fatalf("orient %d: decoded size = %dx%d, want %dx%d", orient, decoded.Bounds().Dx(), decoded.Bounds().Dy(), uw, uh)
		}
		r1, g1, b1, _ := decoded.At(4, 4).RGBA()
		if r1>>8 < 180 || g1>>8 > 80 || b1>>8 > 80 {
			t.Fatalf("orient %d: expected red top-left pixel, got RGB=(%d,%d,%d)", orient, r1>>8, g1>>8, b1>>8)
		}
		r2, g2, b2, _ := decoded.At(uw-4, uh-4).RGBA()
		if b2>>8 < 180 || r2>>8 > 80 || g2>>8 > 100 {
			t.Fatalf("orient %d: expected blue bottom-right pixel, got RGB=(%d,%d,%d)", orient, r2>>8, g2>>8, b2>>8)
		}
	}

	// 2. EncodeLocalImageJPEG enforces MaxLocalImageLongestSide (1600) and MaxLocalImageBytes (320 KiB).
	big := image.NewRGBA(image.Rect(0, 0, 2400, 1800))
	for y := 0; y < 1800; y++ {
		for x := 0; x < 2400; x++ {
			v := uint8((x*73 ^ y*151 ^ (x*y)/7) & 0xFF)
			big.SetRGBA(x, y, color.RGBA{R: v, G: v ^ 0x5A, B: v ^ 0xA5, A: 200})
		}
	}
	encoded, err := EncodeLocalImageJPEG(big, MaxLocalImageLongestSide, MaxLocalImageBytes)
	if err != nil {
		t.Fatalf("EncodeLocalImageJPEG failed: %v", err)
	}
	if len(encoded) > MaxLocalImageBytes {
		t.Fatalf("encoded JPEG size %d exceeds %d bytes", len(encoded), MaxLocalImageBytes)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("jpeg.DecodeConfig failed: %v", err)
	}
	w, h := cfg.Width, cfg.Height
	if w > MaxLocalImageLongestSide || h > MaxLocalImageLongestSide {
		t.Fatalf("encoded JPEG dims %dx%d exceed longest side %d", w, h, MaxLocalImageLongestSide)
	}
	if math.Abs(float64(w)/float64(h)-2400.0/1800.0) > 0.05 {
		t.Fatalf("aspect ratio drifted: %dx%d", w, h)
	}
}

func TestAudit_WSClientKickInterruptsBackoff(t *testing.T) {
	c := NewWSClient(WSClientOptions{
		BaseURL: "http://127.0.0.1:1",
	})
	var woken atomic.Bool
	start := time.Now()
	done := make(chan bool, 1)
	go func() {
		kicked, ok := sleepOrKick(context.Background(), 30*time.Second, c.kickCh)
		woken.Store(kicked && ok)
		done <- (kicked && ok)
	}()

	time.Sleep(15 * time.Millisecond)
	c.Kick()

	select {
	case kicked := <-done:
		if !kicked {
			t.Fatalf("expected sleepOrKick to return true on Kick()")
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("Kick() took too long to break backoff: %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Kick() did not interrupt backoff sleep")
	}
}
