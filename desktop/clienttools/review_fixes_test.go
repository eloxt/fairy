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
	openExternalFn func(rawURL string) error
	openPathFn     func(absPath string) error
	revealItemFn   func(absPath string) error
	launchAppFn    func(appName string) error
}

func (f fakeResourceOpener) OpenExternal(rawURL string) error {
	if f.openExternalFn != nil {
		return f.openExternalFn(rawURL)
	}
	return nil
}
func (f fakeResourceOpener) OpenPath(absPath string) error {
	if f.openPathFn != nil {
		return f.openPathFn(absPath)
	}
	return nil
}
func (f fakeResourceOpener) RevealItem(absPath string) error {
	if f.revealItemFn != nil {
		return f.revealItemFn(absPath)
	}
	return nil
}
func (f fakeResourceOpener) LaunchApp(appName string) error {
	if f.launchAppFn != nil {
		return f.launchAppFn(appName)
	}
	return nil
}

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

	// 2. OpenResource failures (file/reveal/url/app + nonexistent alias target) must never leak host paths.
	cfg := ConfigSnapshot{
		AuthorizedDirs:    []string{secretDir},
		AllowShellExec:    true,
		AllowFileWrite:    true,
		AllowOpenResource: true,
		PermissionMode:    protocol.ClientPermissionAllowAll,
	}
	exec := NewExecutor(func() ConfigSnapshot { return cfg }, Dependencies{
		Resource: fakeResourceOpener{
			openExternalFn: func(rawURL string) error {
				return &os.PathError{Op: "open", Path: fakeAbs, Err: os.ErrPermission}
			},
			openPathFn: func(p string) error {
				return &os.PathError{Op: "open", Path: p, Err: os.ErrPermission}
			},
			revealItemFn: func(p string) error {
				return &os.PathError{Op: "reveal", Path: p, Err: os.ErrPermission}
			},
			launchAppFn: func(appName string) error {
				if appName == "MissingApp" {
					return fmt.Errorf("%w「%s」", ErrAppNotFound, appName)
				}
				return &os.PathError{Op: "fork/exec", Path: fakeAbs, Err: os.ErrPermission}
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
			"action": "file",
			"target": sampleFile,
		}),
	})
	if openRes.OK || openRes.ErrorCode != "open_failed" {
		t.Fatalf("expected open_resource action=file error with ErrorCode=open_failed, got %+v", openRes)
	}
	assertNoHostPathLeak("open_resource file error", openRes.ErrorMessage)

	revealRes := exec.execOpenResource(context.Background(), cfg, protocol.WSToolInvokePayload{
		CallID:   "c-reveal-err",
		ToolName: "open_resource",
		Arguments: mustJSON(t, map[string]any{
			"action": "reveal",
			"target": sampleFile,
		}),
	})
	if revealRes.OK || revealRes.ErrorCode != "open_failed" {
		t.Fatalf("expected open_resource action=reveal error with ErrorCode=open_failed, got %+v", revealRes)
	}
	assertNoHostPathLeak("open_resource reveal error", revealRes.ErrorMessage)

	urlRes := exec.execOpenResource(context.Background(), cfg, protocol.WSToolInvokePayload{
		CallID:   "c-url-err",
		ToolName: "open_resource",
		Arguments: mustJSON(t, map[string]any{
			"action": "url",
			"target": "https://example.com",
		}),
	})
	if urlRes.OK || urlRes.ErrorCode != "open_failed" {
		t.Fatalf("expected open_resource action=url error with ErrorCode=open_failed, got %+v", urlRes)
	}
	assertNoHostPathLeak("open_resource url error", urlRes.ErrorMessage)

	appNotFoundRes := exec.execOpenResource(context.Background(), cfg, protocol.WSToolInvokePayload{
		CallID:   "c-app-notfound",
		ToolName: "open_resource",
		Arguments: mustJSON(t, map[string]any{
			"action": "app",
			"target": "MissingApp",
		}),
	})
	if appNotFoundRes.OK || appNotFoundRes.ErrorCode != "launch_failed" || appNotFoundRes.ErrorMessage != "未找到已安装的应用「MissingApp」" {
		t.Fatalf("expected safe Chinese app-not-found message, got %+v", appNotFoundRes)
	}

	appOSRes := exec.execOpenResource(context.Background(), cfg, protocol.WSToolInvokePayload{
		CallID:   "c-app-oserr",
		ToolName: "open_resource",
		Arguments: mustJSON(t, map[string]any{
			"action": "app",
			"target": "Safari",
		}),
	})
	if appOSRes.OK || appOSRes.ErrorCode != "launch_failed" {
		t.Fatalf("expected open_resource action=app OS error with ErrorCode=launch_failed, got %+v", appOSRes)
	}
	assertNoHostPathLeak("open_resource app OS error", appOSRes.ErrorMessage)

	// Non-existent target under authorized alias for both action="file" and action="reveal"
	aliasMissing := filepath.Base(secretDir) + "/nonexistent_report.pdf"
	for _, act := range []string{"file", "reveal"} {
		missRes := exec.execOpenResource(context.Background(), cfg, protocol.WSToolInvokePayload{
			CallID:   "c-missing-" + act,
			ToolName: "open_resource",
			Arguments: mustJSON(t, map[string]any{
				"action": act,
				"target": aliasMissing,
			}),
		})
		if missRes.OK || missRes.ErrorCode != "path_denied" {
			t.Fatalf("expected open_resource action=%s missing target to fail with path_denied, got %+v", act, missRes)
		}
		assertNoHostPathLeak("open_resource missing "+act, missRes.ErrorMessage)
	}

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

		// open_resource action="file" and action="reveal" into unreadable subdir under authorized alias
		aliasLocked := filepath.Base(secretDir) + "/no_access/inner/secret.txt"
		for _, act := range []string{"file", "reveal"} {
			lockedRes := exec.execOpenResource(context.Background(), cfg, protocol.WSToolInvokePayload{
				CallID:   "c-open-eperm-" + act,
				ToolName: "open_resource",
				Arguments: mustJSON(t, map[string]any{
					"action": act,
					"target": aliasLocked,
				}),
			})
			if lockedRes.OK || lockedRes.ErrorCode != "path_denied" {
				t.Fatalf("expected open_resource action=%s EACCES to fail with path_denied, got %+v", act, lockedRes)
			}
			assertNoHostPathLeak("open_resource EACCES "+act, lockedRes.ErrorMessage)
		}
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

// [R2-P2-1] Verify checkPDFDecompressionBudget catches FlateDecode bombs even when
// there is no newline before endstream (stream\n<zlib>endstream) or CR-only after stream (stream\r<zlib>endstream).
func TestReviewFix_R2_P2_1_PDFDecompressionBudgetNoNewlineAndCRStream(t *testing.T) {
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	_, _ = zw.Write(bytes.Repeat([]byte{'Z'}, 2*1024*1024))
	_ = zw.Close()

	cases := []struct {
		name      string
		streamSep string
		endSep    string
	}{
		{name: "no_newline_before_endstream", streamSep: "\n", endSep: ""},
		{name: "cr_only_after_stream_and_no_end_newline", streamSep: "\r", endSep: ""},
		{name: "cr_only_both_sides", streamSep: "\r", endSep: "\r"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var pdfBuf bytes.Buffer
			pdfBuf.WriteString("%PDF-1.4\n1 0 obj\n<< /Filter /FlateDecode /Length ")
			pdfBuf.WriteString(fmt.Sprintf("%d", comp.Len()))
			pdfBuf.WriteString(" >>\nstream")
			pdfBuf.WriteString(tc.streamSep)
			pdfBuf.Write(comp.Bytes())
			pdfBuf.WriteString(tc.endSep)
			pdfBuf.WriteString("endstream\nendobj\n%%EOF\n")

			if err := checkPDFDecompressionBudget(context.Background(), pdfBuf.Bytes()); err == nil {
				t.Fatalf("%s: expected FlateDecode bomb to be blocked by checkPDFDecompressionBudget", tc.name)
			}
		})
	}
}

// [R2-P2-3] Verify execShellExec does NOT emit a trailing "running" progress frame when
// terminated externally via sess.Stop("stopped") (e.g. KillByApprovalID / shell_kill / StopAll).
func TestReviewFix_R2_P2_3_ExternalShellStopSuppressesTrailingRunningProgress(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	dir := t.TempDir()
	cfg := ConfigSnapshot{
		AuthorizedDirs: []string{dir},
		AllowShellExec: true,
		PermissionMode: protocol.ClientPermissionAllowAll,
	}
	// Long progress/heartbeat intervals ensure output accumulates in ring with lastReportedBytes == 0
	// so WaitLoop exiting on <-sess.done would emit a trailing "running" frame unless guarded by status.
	exec := NewExecutor(func() ConfigSnapshot { return cfg }, Dependencies{
		ShellProgressInterval:        5 * time.Second,
		ShellSilentHeartbeatInterval: 5 * time.Second,
	})

	var mu sync.Mutex
	var runningFrames int

	doneKill := make(chan bool, 1)
	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			time.Sleep(40 * time.Millisecond)
			if exec.shells.KillByApprovalID("ap-ext-stop") {
				doneKill <- true
				return
			}
		}
		doneKill <- false
	}()

	res := exec.execShellExec(context.Background(), cfg, protocol.WSToolInvokePayload{
		CallID:     "c-ext-stop",
		ApprovalID: "ap-ext-stop",
		ToolName:   "shell_exec",
		Arguments: mustJSON(t, map[string]any{
			"command": "echo 'buffered output before external stop'; sleep 5",
			"cwd":     dir,
		}),
	}, func(ev protocol.WSToolProgressPayload) {
		mu.Lock()
		if ev.Status == "running" {
			runningFrames++
		}
		mu.Unlock()
	})

	if killed := <-doneKill; !killed {
		t.Fatalf("expected KillByApprovalID to find and stop active shell session")
	}
	if res.OK || res.ErrorCode != "stopped" {
		t.Fatalf("expected externally stopped shell_exec to return ErrorCode=stopped, got %+v", res)
	}
	mu.Lock()
	gotRunning := runningFrames
	mu.Unlock()
	if gotRunning != 0 {
		t.Fatalf("expected 0 trailing 'running' progress frames on external sess.Stop, got %d", gotRunning)
	}
}
