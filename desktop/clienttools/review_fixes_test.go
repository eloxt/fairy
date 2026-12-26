package clienttools

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dslipak/pdf"

	"github.com/eloxt/fairy/shared/protocol"
)

type fakeResourceOpener struct {
	openPathFn func(absPath string) error
}

func (f fakeResourceOpener) OpenExternal(string) error { return nil }
func (f fakeResourceOpener) OpenPath(absPath string) error {
	if f.openPathFn != nil {
		return f.openPathFn(absPath)
	}
	return nil
}
func (f fakeResourceOpener) RevealItem(string) error { return nil }
func (f fakeResourceOpener) LaunchApp(string) error  { return nil }

type fakeClipboardProvider struct {
	img  []byte
	text string
}

func (f fakeClipboardProvider) ReadText() string   { return f.text }
func (f fakeClipboardProvider) WriteText(string)   {}
func (f fakeClipboardProvider) ReadImage() []byte  { return f.img }

// [P0-1] Verify OS filesystem error sanitization strips host absolute paths and usernames
// across shell_exec, file_write, open_resource, and mapFileSecurityError.
func TestReviewFix_P0_1_FSErrorSanitizationNoHostPaths(t *testing.T) {
	secretDir := filepath.Join(t.TempDir(), "secret_user_workspace_xyz")
	if err := os.MkdirAll(secretDir, 0o755); err != nil {
		t.Fatal(err)
	}

	assertNoHostPathLeak := func(label, msg string) {
		t.Helper()
		for _, forbidden := range []string{secretDir, "secret_user_workspace_xyz", "/Users/", "/tmp/", "/var/", "/private/"} {
			if strings.Contains(msg, forbidden) {
				t.Fatalf("%s leaked host path fragment %q in message: %q", label, forbidden, msg)
			}
		}
	}

	// 1. Direct sanitizeFSError & mapFileSecurityError on *os.PathError and *os.LinkError.
	fakeAbs := filepath.Join(secretDir, "private.txt")
	pathErr := &os.PathError{Op: "open", Path: fakeAbs, Err: os.ErrPermission}
	assertNoHostPathLeak("sanitizeFSError(PathError)", sanitizeFSError("无法读取目标路径", pathErr))
	_, mappedMsg := mapFileSecurityError(pathErr)
	assertNoHostPathLeak("mapFileSecurityError(PathError)", mappedMsg)

	linkErr := &os.LinkError{Op: "rename", Old: fakeAbs, New: fakeAbs + ".new", Err: os.ErrNotExist}
	assertNoHostPathLeak("sanitizeFSError(LinkError)", sanitizeFSError("写入失败", linkErr))

	// 2. OpenResource failure must never leak host paths.
	cfg := ConfigSnapshot{
		AuthorizedDirs:    []string{secretDir},
		AllowShellExec:    true,
		AllowFileWrite:    true,
		AllowOpenResource: true,
		PermissionMode:    protocol.ClientPermissionAllowAll,
	}
	exec := NewExecutor(func() ConfigSnapshot { return cfg }, Dependencies{
		Resource: fakeResourceOpener{
			openPathFn: func(p string) error {
				return &os.PathError{Op: "open", Path: p, Err: os.ErrPermission}
			},
		},
	})
	sampleFile := filepath.Join(secretDir, "doc.txt")
	if err := os.WriteFile(sampleFile, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	openRes := exec.execOpenResource(context.Background(), cfg, protocol.WSToolInvokePayload{
		CallID:   "c-open-err",
		ToolName: "open_resource",
		Arguments: mustJSON(t, map[string]any{
			"action": "open_file",
			"target": sampleFile,
		}),
	})
	if openRes.OK {
		t.Fatalf("expected open_resource error")
	}
	assertNoHostPathLeak("open_resource error", openRes.ErrorMessage)

	// 3. Permission-denied directory test (Unix non-root only).
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		noAccessDir := filepath.Join(secretDir, "no_access")
		if err := os.MkdirAll(noAccessDir, 0o755); err != nil {
			t.Fatal(err)
		}
		lockedSub := filepath.Join(noAccessDir, "inner")
		if err := os.MkdirAll(lockedSub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(noAccessDir, 0o000); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(noAccessDir, 0o755) }()

		// shell_exec with unreadable cwd
		shRes := exec.execShellExec(context.Background(), cfg, protocol.WSToolInvokePayload{
			CallID:     "c-sh-eperm",
			ApprovalID: "ap-sh-eperm",
			ToolName:   "shell_exec",
			Arguments: mustJSON(t, map[string]any{
				"command": "echo hi",
				"cwd":     lockedSub,
			}),
		}, nil)
		if shRes.OK {
			t.Fatalf("expected shell_exec to fail on unreadable cwd")
		}
		assertNoHostPathLeak("shell_exec EACCES", shRes.ErrorMessage)

		// file_write into unreadable parent
		fwRes := exec.execFileWrite(context.Background(), cfg, protocol.WSToolInvokePayload{
			CallID:     "c-fw-eperm",
			ApprovalID: "ap-fw-eperm",
			ToolName:   "file_write",
			Arguments: mustJSON(t, map[string]any{
				"path":    filepath.Join(lockedSub, "out.txt"),
				"content": "hello",
			}),
		})
		if fwRes.OK {
			t.Fatalf("expected file_write to fail in unreadable parent")
		}
		assertNoHostPathLeak("file_write EACCES", fwRes.ErrorMessage)
	}
}

// [D-P1-2] Verify shell scratch directory refuses directory-level symlinks and
// pruneOldScratchEntries only unlinks child symlinks without ever deleting external targets.
func TestReviewFix_D_P1_2_ShellScratchSymlinkProtection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}

	externalDir := t.TempDir()
	preciousFile := filepath.Join(externalDir, "precious.txt")
	if err := os.WriteFile(preciousFile, []byte("do-not-delete"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Directory-level symlink: base/fairy/shell-scratch -> externalDir must be rejected (returns "").
	base1 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base1, "fairy"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(externalDir, filepath.Join(base1, "fairy", "shell-scratch")); err != nil {
		t.Fatal(err)
	}
	if got := ensureShellScratchDir(base1, false); got != "" {
		t.Fatalf("expected ensureShellScratchDir to reject symlinked fairy/shell-scratch, got %q", got)
	}

	// 2. Parent-level symlink: base/fairy -> externalDir must be rejected.
	base2 := t.TempDir()
	if err := os.Symlink(externalDir, filepath.Join(base2, "fairy")); err != nil {
		t.Fatal(err)
	}
	if got := ensureShellScratchDir(base2, false); got != "" {
		t.Fatalf("expected ensureShellScratchDir to reject symlinked fairy parent dir, got %q", got)
	}

	// 3. Shared fallback mode creates a per-user subdirectory (fairy-uid-<uid>).
	sharedBase := t.TempDir()
	gotShared := ensureShellScratchDir(sharedBase, true)
	if gotShared == "" || !strings.Contains(gotShared, shellFallbackUserDirName()) {
		t.Fatalf("expected per-user subdir %q in shared fallback path, got %q", shellFallbackUserDirName(), gotShared)
	}

	// 4. Child-level symlink inside scratch dir pointing to externalDir:
	// pruneOldScratchEntries MUST unlink only the symlink and preserve externalDir/precious.txt!
	scratchDir := ensureShellScratchDir(t.TempDir(), false)
	if scratchDir == "" {
		t.Fatalf("expected valid scratchDir")
	}
	childLink := filepath.Join(scratchDir, "old-link")
	if err := os.Symlink(externalDir, childLink); err != nil {
		t.Fatal(err)
	}
	// Pass a future `now` so the child symlink's ModTime is strictly before now.Add(-maxAge).
	pruneOldScratchEntries(scratchDir, time.Second, time.Now().Add(time.Hour))

	if _, err := os.Lstat(childLink); !os.IsNotExist(err) {
		t.Fatalf("expected expired child symlink itself to be unlinked")
	}
	data, err := os.ReadFile(preciousFile)
	if err != nil || string(data) != "do-not-delete" {
		t.Fatalf("pruneOldScratchEntries MUST NEVER follow symlinks into externalDir: err=%v data=%q", err, string(data))
	}
}

// [D-P1-4] Verify PDF decompression bomb pre-screen blocks high-ratio FlateDecode streams
// and a panic in dslipak/pdf recovers cleanly and falls back to parsePDFContentStreams.
func TestReviewFix_D_P1_4_PDFDecompressionBudgetAndPanicFallback(t *testing.T) {
	// 1. High-ratio FlateDecode bomb: 2 MiB zeros compresses to ~2 KiB (> 100x ratio).
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	_, _ = zw.Write(bytes.Repeat([]byte{'0'}, 2*1024*1024))
	_ = zw.Close()

	var bombPDF bytes.Buffer
	bombPDF.WriteString("%PDF-1.4\n1 0 obj\n<< /Filter /FlateDecode /Length ")
	bombPDF.WriteString(fmt.Sprintf("%d", comp.Len()))
	bombPDF.WriteString(" >>\nstream\n")
	bombPDF.Write(comp.Bytes())
	bombPDF.WriteString("\nendstream\nendobj\n%%EOF\n")

	if err := checkPDFDecompressionBudget(context.Background(), bombPDF.Bytes()); err == nil {
		t.Fatalf("expected high-ratio FlateDecode PDF bomb to be blocked by checkPDFDecompressionBudget")
	}

	// 2. Panic inside dslipakPDFReaderFn must recover cleanly and fall back to parsePDFContentStreams.
	origHook := dslipakPDFReaderFn
	defer func() { dslipakPDFReaderFn = origHook }()
	dslipakPDFReaderFn = func(data []byte) (*pdf.Reader, error) {
		panic("simulated dslipak parser panic on malformed xref")
	}

	// Build a minimal PDF with a plain uncompressed BT/ET text stream readable by parsePDFContentStreams.
	fallbackPDF := []byte("%PDF-1.4\n1 0 obj\n<< /Length 36 >>\nstream\nBT /F1 12 Tf (Fallback PDF Text) Tj ET\nendstream\nendobj\n%%EOF\n")
	text, _, _, err := extractPDFTextLocal(context.Background(), fallbackPDF, 0, 0)
	if err != nil {
		t.Fatalf("expected clean fallback on dslipak panic, got err=%v", err)
	}
	if !strings.Contains(text, "Fallback PDF Text") {
		t.Fatalf("expected fallback parsePDFContentStreams text, got %q", text)
	}
}

// [D-P1-5] Verify DecodeImageUpright rejects pixel-bomb dimensions via image.DecodeConfig
// before full pixel allocation, protecting both file_read and clipboard_read.
func TestReviewFix_D_P1_5_DecodeImageUprightPixelBombGuard(t *testing.T) {
	// Construct a tiny 33-byte valid PNG header declaring 25000 x 25000 pixels (625M pixels > 40M cap).
	var ihdr bytes.Buffer
	ihdr.WriteString("IHDR")
	_ = binary.Write(&ihdr, binary.BigEndian, uint32(25000))
	_ = binary.Write(&ihdr, binary.BigEndian, uint32(25000))
	ihdr.Write([]byte{8, 2, 0, 0, 0})

	var pngHeader bytes.Buffer
	pngHeader.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) // PNG signature
	_ = binary.Write(&pngHeader, binary.BigEndian, uint32(13))
	pngHeader.Write(ihdr.Bytes())
	_ = binary.Write(&pngHeader, binary.BigEndian, crc32.ChecksumIEEE(ihdr.Bytes()))

	// 1. Direct DecodeImageUpright call rejects immediately.
	_, _, err := DecodeImageUpright(pngHeader.Bytes())
	if err == nil || !strings.Contains(err.Error(), "25000x25000") {
		t.Fatalf("expected pixel-bomb rejection with dimensions, got err=%v", err)
	}

	// 2. clipboard_read route rejects the same spoofed image without OOM.
	cfg := ConfigSnapshot{
		AllowClipboard: true,
		PermissionMode: protocol.ClientPermissionAllowAll,
	}
	exec := NewExecutor(func() ConfigSnapshot { return cfg }, Dependencies{
		Clipboard: fakeClipboardProvider{img: pngHeader.Bytes()},
	})
	res := exec.execClipboardRead(context.Background(), cfg, protocol.WSToolInvokePayload{
		CallID:   "c-clip-bomb",
		ToolName: "clipboard_read",
	})
	if res.OK {
		t.Fatalf("expected clipboard_read to reject 25000x25000 pixel bomb")
	}
}

// [D-P2-7] Verify case-insensitive / symlink-normalized file lock keys and that a canceled
// shell_exec never emits a trailing "running" progress event after cancellation.
func TestReviewFix_D_P2_7_CaseInsensitiveLockKeyAndStoppedShellProgress(t *testing.T) {
	// 1. Case-insensitive lock key normalization on darwin/windows & symlink normalization.
	dir := t.TempDir()
	pLower := filepath.Join(dir, "sample.txt")
	pUpper := filepath.Join(dir, "SAMPLE.TXT")
	if err := os.WriteFile(pLower, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		if normalizeLockPath(pLower) != normalizeLockPath(pUpper) {
			t.Fatalf("expected identical lock key for %q and %q on %s", pLower, pUpper, runtime.GOOS)
		}
	}
	if runtime.GOOS != "windows" {
		linkPath := filepath.Join(dir, "alias.txt")
		if err := os.Symlink(pLower, linkPath); err != nil {
			t.Fatal(err)
		}
		if normalizeLockPath(pLower) != normalizeLockPath(linkPath) {
			t.Fatalf("expected symlink %q and target %q to share identical lock key", linkPath, pLower)
		}
	}

	// 2. Canceled shell_exec must NOT emit a final running progress frame after stop.
	if runtime.GOOS == "windows" {
		return
	}
	cfg := ConfigSnapshot{
		AuthorizedDirs: []string{dir},
		AllowShellExec: true,
		PermissionMode: protocol.ClientPermissionAllowAll,
	}
	exec := NewExecutor(func() ConfigSnapshot { return cfg }, Dependencies{
		ShellSilentHeartbeatInterval: 20 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var eventsAfterCancel int
	var canceledAt time.Time
	go func() {
		time.Sleep(80 * time.Millisecond)
		mu.Lock()
		canceledAt = time.Now()
		mu.Unlock()
		cancel()
	}()

	res := exec.execShellExec(ctx, cfg, protocol.WSToolInvokePayload{
		CallID:     "c-sh-cancel",
		ApprovalID: "ap-sh-cancel",
		ToolName:   "shell_exec",
		Arguments: mustJSON(t, map[string]any{
			"command": "echo start; sleep 5; echo never",
			"cwd":     dir,
		}),
	}, func(ev protocol.WSToolProgressPayload) {
		mu.Lock()
		defer mu.Unlock()
		if !canceledAt.IsZero() && time.Since(canceledAt) > 25*time.Millisecond && ev.Status == "running" {
			eventsAfterCancel++
		}
	})
	if res.OK {
		t.Fatalf("expected canceled shell_exec to return non-OK")
	}
	mu.Lock()
	after := eventsAfterCancel
	mu.Unlock()
	if after != 0 {
		t.Fatalf("expected 0 trailing 'running' progress frames after cancel, got %d", after)
	}
}
