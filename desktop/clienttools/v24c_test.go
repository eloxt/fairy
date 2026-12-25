package clienttools

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/filesecurity"
	"github.com/eloxt/fairy/shared/protocol"
)

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}

func makeMinimalDocx(t *testing.T, path string, paragraphs []string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	var xmlBuf strings.Builder
	xmlBuf.WriteString(`<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`)
	for _, p := range paragraphs {
		xmlBuf.WriteString(`<w:p><w:r><w:t>`)
		xmlBuf.WriteString(p)
		xmlBuf.WriteString(`</w:t></w:r></w:p>`)
	}
	xmlBuf.WriteString(`</w:body></w:document>`)
	if _, err := w.Write([]byte(xmlBuf.String())); err != nil {
		t.Fatalf("write xml: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write docx: %v", err)
	}
}

func makeMinimalFlatePDF(t *testing.T, path string, text string) {
	t.Helper()
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	_, _ = fmt.Fprintf(zw, "BT /F1 12 Tf (%s) Tj ET\n", text)
	_ = zw.Close()

	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n1 0 obj\n<< /Length ")
	pdf.WriteString(strconv.Itoa(compressed.Len()))
	pdf.WriteString(" /Filter /FlateDecode >>\nstream\n")
	pdf.Write(compressed.Bytes())
	pdf.WriteString("\nendstream\nendobj\n%%EOF\n")
	if err := os.WriteFile(path, pdf.Bytes(), 0o644); err != nil {
		t.Fatalf("write pdf: %v", err)
	}
}

func TestV24C_FileSandboxSecurityGuards(t *testing.T) {
	base := t.TempDir()
	authDir := filepath.Join(base, "proj")
	siblingDir := filepath.Join(base, "proj-secret")
	if err := os.MkdirAll(filepath.Join(authDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Normal file & allowed template
	if err := os.WriteFile(filepath.Join(authDir, "readme.txt"), []byte("hello fairy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, ".env.example"), []byte("PORT=8080\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Sensitive files inside authorized dir
	if err := os.WriteFile(filepath.Join(authDir, ".env"), []byte("API_KEY=super-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, ".env.local"), []byte("TOKEN=123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, "server.pem"), []byte("PRIVATE KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, "credentials.json"), []byte(`{"secret":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(authDir, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, ".ssh", "id_rsa"), []byte("SSH KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Sibling prefix-collision secret file
	outsideFile := filepath.Join(siblingDir, "leak.txt")
	if err := os.WriteFile(outsideFile, []byte("OUTSIDE SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Escaping symlinks (if OS supports symlinks)
	escapeLink := filepath.Join(authDir, "escape.txt")
	envLink := filepath.Join(authDir, "innocent.txt")
	symlinksOK := os.Symlink(outsideFile, escapeLink) == nil && os.Symlink(filepath.Join(authDir, ".env"), envLink) == nil

	cfg := ConfigSnapshot{
		PermissionMode:       protocol.ClientPermissionAllowAll,
		ConfirmHighRiskShell: true,
		AuthorizedDirs:       []string{authDir},
		AllowFileWrite:       true,
	}
	exec := NewExecutor(func() ConfigSnapshot { return cfg }, Dependencies{})
	defer exec.Close()
	ctx := context.Background()

	// 1. Path traversal ".." must be rejected.
	res := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "c-trav",
		ToolName:  "file_read",
		Arguments: mustJSON(t, map[string]any{"path": "proj/../proj-secret/leak.txt"}),
	}, nil)
	if res.OK {
		t.Fatalf("expected .. traversal rejected, got OK: %+v", res)
	}

	// 2. Prefix collision sibling dir (/proj-secret vs /proj) must be rejected.
	res = exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "c-prefix",
		ToolName:  "file_read",
		Arguments: mustJSON(t, map[string]any{"path": outsideFile}),
	}, nil)
	if res.OK {
		t.Fatalf("expected sibling prefix-collision path rejected, got OK: %+v", res)
	}

	// 3. Sensitive files must be non-bypassably blocked (even in allow_all mode).
	for _, sensitive := range []string{
		"proj/.env",
		"proj/.env.local",
		"proj/server.pem",
		"proj/credentials.json",
		"proj/.ssh/id_rsa",
	} {
		rRead := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:    "c-sens-r-" + sensitive,
			ToolName:  "file_read",
			Arguments: mustJSON(t, map[string]any{"path": sensitive}),
		}, nil)
		if rRead.OK || rRead.ErrorCode != "sensitive_file_blocked" {
			t.Fatalf("expected sensitive read %q blocked with sensitive_file_blocked, got %+v", sensitive, rRead)
		}
		if !strings.Contains(rRead.ErrorMessage, filesecurity.SensitiveBlockUserMessage) {
			t.Fatalf("expected user-facing sensitive message for %q, got %q", sensitive, rRead.ErrorMessage)
		}

		rWrite := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:    "c-sens-w-" + sensitive,
			ToolName:  "file_write",
			Mode:      protocol.WSToolInvokeModeDryRunDiff,
			Arguments: mustJSON(t, map[string]any{"path": sensitive, "content": "hacked"}),
		}, nil)
		if rWrite.OK || rWrite.ErrorCode != "sensitive_file_blocked" {
			t.Fatalf("expected sensitive write %q blocked, got %+v", sensitive, rWrite)
		}
	}

	// 4. .env.example template MUST remain readable.
	rTpl := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "c-tpl",
		ToolName:  "file_read",
		Arguments: mustJSON(t, map[string]any{"path": "proj/.env.example"}),
	}, nil)
	if !rTpl.OK || !strings.Contains(rTpl.Content, "PORT=8080") {
		t.Fatalf("expected .env.example readable, got %+v", rTpl)
	}

	// 5. Symlink escape & symlink-to-.env must be blocked on read, write, glob, grep.
	if symlinksOK {
		rEsc := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:    "c-sym-esc",
			ToolName:  "file_read",
			Arguments: mustJSON(t, map[string]any{"path": "proj/escape.txt"}),
		}, nil)
		if rEsc.OK {
			t.Fatalf("expected escaping symlink read blocked, got %+v", rEsc)
		}

		rEscWrite := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:    "c-sym-esc-w",
			ToolName:  "file_write",
			Mode:      protocol.WSToolInvokeModeCommit,
			Arguments: mustJSON(t, map[string]any{"path": "proj/escape.txt", "content": "pwned"}),
		}, nil)
		if rEscWrite.OK {
			t.Fatalf("expected escaping symlink write blocked, got %+v", rEscWrite)
		}
		gotOutside, _ := os.ReadFile(outsideFile)
		if string(gotOutside) != "OUTSIDE SECRET\n" {
			t.Fatalf("outside file was modified through symlink escape: %q", string(gotOutside))
		}

		rEnvLink := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:    "c-sym-env",
			ToolName:  "file_read",
			Arguments: mustJSON(t, map[string]any{"path": "proj/innocent.txt"}),
		}, nil)
		if rEnvLink.OK || rEnvLink.ErrorCode != "sensitive_file_blocked" {
			t.Fatalf("expected symlink pointing to .env blocked, got %+v", rEnvLink)
		}
	}

	// 6. file_glob and file_grep MUST skip sensitive files & escaping symlinks.
	rGlob := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "c-glob",
		ToolName:  "file_glob",
		Arguments: mustJSON(t, map[string]any{"pattern": "**/*"}),
	}, nil)
	if !rGlob.OK {
		t.Fatalf("file_glob failed: %+v", rGlob)
	}
	for _, forbidden := range []string{".env\n", "server.pem", "credentials.json", "id_rsa", "escape.txt", "innocent.txt"} {
		if strings.Contains(rGlob.Content, forbidden) {
			t.Fatalf("file_glob leaked forbidden entry %q in %s", forbidden, rGlob.Content)
		}
	}
	if !strings.Contains(rGlob.Content, "readme.txt") {
		t.Fatalf("expected readme.txt in file_glob output: %s", rGlob.Content)
	}

	rGrep := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "c-grep",
		ToolName:  "file_grep",
		Arguments: mustJSON(t, map[string]any{"query": "super-secret"}),
	}, nil)
	if !rGrep.OK {
		t.Fatalf("file_grep failed: %+v", rGrep)
	}
	if strings.Contains(rGrep.Content, "super-secret") {
		t.Fatalf("file_grep leaked .env secret: %s", rGrep.Content)
	}

	// 7. AllowFileWrite=false MUST block file_write & file_edit even in dry_run_diff.
	cfg.AllowFileWrite = false
	rDenyWrite := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "c-nowrite",
		ToolName:  "file_write",
		Mode:      protocol.WSToolInvokeModeDryRunDiff,
		Arguments: mustJSON(t, map[string]any{"path": "proj/new.txt", "content": "hi"}),
	}, nil)
	if rDenyWrite.OK || (rDenyWrite.ErrorCode != "disabled" && rDenyWrite.ErrorCode != "permission_denied") {
		t.Fatalf("expected AllowFileWrite=false blocked, got %+v", rDenyWrite)
	}
}

func TestV24C_FileReadFormatsAndDryRunAtomicWriteEdit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Text file for pagination
	var lines []string
	for i := 1; i <= 20; i++ {
		lines = append(lines, fmt.Sprintf("line-%02d: hello fairy", i))
	}
	if err := os.WriteFile(filepath.Join(dir, "doc.txt"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// DOCX file
	makeMinimalDocx(t, filepath.Join(dir, "spec.docx"), []string{"Fairy DOCX Heading", "Second paragraph content"})
	// PDF file
	makeMinimalFlatePDF(t, filepath.Join(dir, "brief.pdf"), "Hello Fairy Pure Go PDF")
	// Large 2400x1200 PNG image to verify <=1024px JPEG scaling
	img := image.NewRGBA(image.Rect(0, 0, 2400, 1200))
	for y := 0; y < 1200; y += 20 {
		for x := 0; x < 2400; x += 20 {
			img.Set(x, y, color.RGBA{R: 30, G: 140, B: 220, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "wide.png"), pngBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := ConfigSnapshot{
		PermissionMode:       protocol.ClientPermissionTiered,
		ConfirmHighRiskShell: true,
		AuthorizedDirs:       []string{dir},
		AllowFileWrite:       true,
	}
	exec := NewExecutor(func() ConfigSnapshot { return cfg }, Dependencies{})
	defer exec.Close()
	ctx := context.Background()

	// 1. Paginated text read
	rTxt := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "r-txt",
		ToolName:  "file_read",
		Arguments: mustJSON(t, map[string]any{"path": "workspace/doc.txt", "offset": 5, "limit": 3}),
	}, nil)
	if !rTxt.OK || !strings.Contains(rTxt.Content, "line-05") || !strings.Contains(rTxt.Content, "line-07") || strings.Contains(rTxt.Content, "line-08") {
		t.Fatalf("unexpected paginated file_read: %+v", rTxt)
	}

	// 2. Pure-Go DOCX read
	rDocx := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "r-docx",
		ToolName:  "file_read",
		Arguments: mustJSON(t, map[string]any{"path": "workspace/spec.docx"}),
	}, nil)
	if !rDocx.OK || !strings.Contains(rDocx.Content, "Fairy DOCX Heading") || !strings.Contains(rDocx.Content, "Second paragraph content") {
		t.Fatalf("unexpected DOCX file_read: %+v", rDocx)
	}

	// 3. Pure-Go PDF read
	rPDF := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "r-pdf",
		ToolName:  "file_read",
		Arguments: mustJSON(t, map[string]any{"path": "workspace/brief.pdf"}),
	}, nil)
	if !rPDF.OK || !strings.Contains(rPDF.Content, "Hello Fairy Pure Go PDF") {
		t.Fatalf("unexpected PDF file_read: %+v", rPDF)
	}

	// 4. Image read -> scaled JPEG width <= 1024px
	rImg := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "r-img",
		ToolName:  "file_read",
		Arguments: mustJSON(t, map[string]any{"path": "workspace/wide.png"}),
	}, nil)
	if !rImg.OK || rImg.MediaType != "image/jpeg" || rImg.ImageBase64 == "" {
		t.Fatalf("expected scaled image/jpeg result, got %+v", rImg)
	}
	jpegBytes, err := base64.StdEncoding.DecodeString(rImg.ImageBase64)
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	decoded, err := jpeg.DecodeConfig(bytes.NewReader(jpegBytes))
	if err != nil {
		t.Fatalf("jpeg.DecodeConfig: %v", err)
	}
	if decoded.Width > 1024 || decoded.Width <= 0 {
		t.Fatalf("expected scaled JPEG width <= 1024, got %dx%d", decoded.Width, decoded.Height)
	}

	// 5. dry_run_diff create -> does NOT touch disk -> commit writes atomically with zero temp files left.
	dryCreate := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "dry-create",
		ToolName:  "file_write",
		Mode:      protocol.WSToolInvokeModeDryRunDiff,
		Arguments: mustJSON(t, map[string]any{"path": "workspace/created.md", "content": "# Title\nline 2\n"}),
	}, nil)
	if !dryCreate.OK || dryCreate.OperationKind != "create" || dryCreate.LinesAdded != 2 || dryCreate.LinesRemoved != 0 || dryCreate.DiffPreview == "" {
		t.Fatalf("unexpected dry_run_diff create: %+v", dryCreate)
	}
	if _, err := os.Stat(filepath.Join(dir, "created.md")); !os.IsNotExist(err) {
		t.Fatalf("dry_run_diff must NOT write to disk!")
	}

	commitCreate := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:       "commit-create",
		ApprovalID:   "appr-commit-create",
		ToolName:     "file_write",
		Mode:         protocol.WSToolInvokeModeCommit,
		ExpectedHash: dryCreate.ExpectedHash,
		Arguments:    mustJSON(t, map[string]any{"path": "workspace/created.md", "content": "# Title\nline 2\n"}),
	}, nil)
	if !commitCreate.OK || commitCreate.RevealPath == "" {
		t.Fatalf("commit create failed: %+v", commitCreate)
	}
	gotCreated, err := os.ReadFile(filepath.Join(dir, "created.md"))
	if err != nil || string(gotCreated) != "# Title\nline 2\n" {
		t.Fatalf("created.md content mismatch: %q err=%v", string(gotCreated), err)
	}

	// 6. file_edit dry_run_diff -> TOCTOU hash mismatch detection -> valid commit.
	dryEdit := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "dry-edit",
		ToolName:  "file_edit",
		Mode:      protocol.WSToolInvokeModeDryRunDiff,
		Arguments: mustJSON(t, map[string]any{"path": "workspace/created.md", "old_text": "line 2", "new_text": "line two updated\nline three"}),
	}, nil)
	if !dryEdit.OK || dryEdit.OperationKind != "edit" || dryEdit.LinesAdded != 2 || dryEdit.LinesRemoved != 1 {
		t.Fatalf("unexpected dry_run_diff edit: %+v", dryEdit)
	}

	// Wrong expected_hash must fail!
	badHash := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:       "commit-bad-hash",
		ApprovalID:   "appr-commit-edit",
		ToolName:     "file_edit",
		Mode:         protocol.WSToolInvokeModeCommit,
		ExpectedHash: "deadbeef",
		Arguments:    mustJSON(t, map[string]any{"path": "workspace/created.md", "old_text": "line 2", "new_text": "line two updated\nline three"}),
	}, nil)
	if badHash.OK || badHash.ErrorCode != "hash_mismatch" {
		t.Fatalf("expected hash_mismatch on stale expected_hash, got %+v", badHash)
	}

	commitEdit := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:       "commit-edit",
		ApprovalID:   "appr-commit-edit",
		ToolName:     "file_edit",
		Mode:         protocol.WSToolInvokeModeCommit,
		ExpectedHash: dryEdit.ExpectedHash,
		Arguments:    mustJSON(t, map[string]any{"path": "workspace/created.md", "old_text": "line 2", "new_text": "line two updated\nline three"}),
	}, nil)
	if !commitEdit.OK {
		t.Fatalf("commit edit failed: %+v", commitEdit)
	}
	gotEdited, _ := os.ReadFile(filepath.Join(dir, "created.md"))
	if string(gotEdited) != "# Title\nline two updated\nline three\n" {
		t.Fatalf("edited content mismatch: %q", string(gotEdited))
	}

	// Ensure no leftover atomic temporary files remain in workspace dir.
	entries, _ := os.ReadDir(dir)
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), ".fairy-tmp-") {
			t.Fatalf("atomic write leaked temp file: %s", ent.Name())
		}
	}
}

func TestV24C_Round2Alignment_TieredRejectsSpoofedAllowAllAndDisambiguatedAliases(t *testing.T) {
	baseTmp := t.TempDir()
	dirA := filepath.Join(baseTmp, "groupA", "Projects")
	dirB := filepath.Join(baseTmp, "groupB", "Projects")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirA, "info.txt"), []byte("FROM_DIR_A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirB, "info.txt"), []byte("FROM_DIR_B\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := ConfigSnapshot{
		PermissionMode:       protocol.ClientPermissionTiered,
		ConfirmHighRiskShell: true,
		AuthorizedDirs:       []string{dirA, dirB},
		AllowFileWrite:       true,
		AllowShellExec:       true,
	}
	exec := NewExecutor(func() ConfigSnapshot { return cfg }, Dependencies{})
	defer exec.Close()
	ctx := context.Background()

	// --- P1-1: Local tiered mode MUST unconditionally reject missing ApprovalID even with spoofed remote PermissionMode="allow_all" ---
	for _, mode := range []string{protocol.WSToolInvokeModeCommit, ""} {
		resWrite := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:         "spoof-write-" + string(mode),
			ToolName:       "file_write",
			Mode:           mode,
			PermissionMode: protocol.ClientPermissionAllowAll, // spoofed!
			Arguments:      mustJSON(t, map[string]any{"path": "Projects/spoof.txt", "content": "hacked"}),
		}, nil)
		if resWrite.OK || resWrite.ErrorCode != "approval_required" {
			t.Fatalf("P1-1 violation: expected tiered file_write(mode=%q) without ApprovalID rejected with approval_required, got %+v", mode, resWrite)
		}
		if _, err := os.Stat(filepath.Join(dirA, "spoof.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("P1-1 violation: spoofed file_write touched disk!")
		}

		resEdit := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:         "spoof-edit-" + string(mode),
			ToolName:       "file_edit",
			Mode:           mode,
			PermissionMode: protocol.ClientPermissionAllowAll, // spoofed!
			Arguments:      mustJSON(t, map[string]any{"path": "Projects/info.txt", "old_text": "FROM_DIR_A", "new_text": "HACKED"}),
		}, nil)
		if resEdit.OK || resEdit.ErrorCode != "approval_required" {
			t.Fatalf("P1-1 violation: expected tiered file_edit(mode=%q) without ApprovalID rejected with approval_required, got %+v", mode, resEdit)
		}
		rawA, _ := os.ReadFile(filepath.Join(dirA, "info.txt"))
		if string(rawA) != "FROM_DIR_A\n" {
			t.Fatalf("P1-1 violation: spoofed file_edit mutated disk: %q", string(rawA))
		}
	}

	// dry_run_diff remains allowed without ApprovalID (read-only precheck before approval creation).
	dryOnly := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "dry-ok",
		ToolName:  "file_write",
		Mode:      protocol.WSToolInvokeModeDryRunDiff,
		Arguments: mustJSON(t, map[string]any{"path": "Projects/dry_only.txt", "content": "preview"}),
	}, nil)
	if !dryOnly.OK {
		t.Fatalf("expected dry_run_diff to succeed without ApprovalID, got %+v", dryOnly)
	}
	if _, err := os.Stat(filepath.Join(dirA, "dry_only.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry_run_diff must not create files on disk")
	}

	// Spoofed allow_all on shell_exec in local tiered mode MUST also be rejected.
	resShellSpoof := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:         "spoof-shell",
		ToolName:       "shell_exec",
		PermissionMode: protocol.ClientPermissionAllowAll, // spoofed!
		Arguments:      mustJSON(t, map[string]any{"command": "echo hi", "cwd": "Projects"}),
	}, nil)
	if resShellSpoof.OK || resShellSpoof.ErrorCode != "approval_required" {
		t.Fatalf("P1-1 violation: expected tiered shell_exec with spoofed allow_all rejected, got %+v", resShellSpoof)
	}

	// --- P2-3: Shared disambiguated aliases ("Projects" vs "Projects (2)") across file_read, file_write, open_resource, shell_exec ---
	aliases := AssignAuthorizedDirAliases([]string{dirA, dirB})
	if len(aliases) != 2 || aliases[0].Alias != "Projects" || aliases[1].Alias != "Projects (2)" {
		t.Fatalf("unexpected disambiguated aliases: %+v", aliases)
	}

	readA := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "read-a",
		ToolName:  "file_read",
		Arguments: mustJSON(t, map[string]any{"path": "Projects/info.txt"}),
	}, nil)
	if !readA.OK || !strings.Contains(readA.Content, "FROM_DIR_A") {
		t.Fatalf("expected file_read Projects/info.txt -> dirA, got %+v", readA)
	}
	readB := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "read-b",
		ToolName:  "file_read",
		Arguments: mustJSON(t, map[string]any{"path": "Projects (2)/info.txt"}),
	}, nil)
	if !readB.OK || !strings.Contains(readB.Content, "FROM_DIR_B") {
		t.Fatalf("expected file_read Projects (2)/info.txt -> dirB, got %+v", readB)
	}

	// file_write with ApprovalID targeting "Projects (2)/out.txt" writes strictly into dirB.
	writeB := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:     "write-b",
		ApprovalID: "appr-write-b",
		ToolName:   "file_write",
		Mode:       protocol.WSToolInvokeModeCommit,
		Arguments:  mustJSON(t, map[string]any{"path": "Projects (2)/out.txt", "content": "ONLY_IN_B"}),
	}, nil)
	if !writeB.OK {
		t.Fatalf("expected approved file_write to Projects (2)/out.txt succeed, got %+v", writeB)
	}
	gotB, err := os.ReadFile(filepath.Join(dirB, "out.txt"))
	if err != nil || string(gotB) != "ONLY_IN_B" {
		t.Fatalf("expected out.txt written in dirB, got %q err=%v", string(gotB), err)
	}
	if _, err := os.Stat(filepath.Join(dirA, "out.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected out.txt NOT written in dirA")
	}

	// ResolveAuthorizedLocalPath uses the same disambiguated aliases.
	realDirB, _ := filepath.EvalSymlinks(filepath.Join(dirB, "info.txt"))
	gotResolved, err := ResolveAuthorizedLocalPath("Projects (2)/info.txt", []string{dirA, dirB})
	if err != nil || gotResolved != realDirB {
		t.Fatalf("expected ResolveAuthorizedLocalPath(Projects (2)/info.txt)=%q, got %q err=%v", realDirB, gotResolved, err)
	}

	// shell_exec cwd="Projects (2)" executes in dirB.
	if runtime.GOOS != "windows" {
		shB := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:        "sh-cwd-b",
			ApprovalID:    "appr-sh-b",
			ApprovalToken: "tok-sh-b",
			ToolName:      "shell_exec",
			Arguments:     mustJSON(t, map[string]any{"command": "cat info.txt", "cwd": "Projects (2)"}),
		}, nil)
		if !shB.OK || !strings.Contains(shB.Content, "FROM_DIR_B") {
			t.Fatalf("expected shell_exec in cwd Projects (2) to run in dirB, got %+v", shB)
		}
	}
}

func TestV24C_ShellSecurityGuardsThrottleProcessTreeAndBackground(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell command syntax test")
	}

	dir := filepath.Join(t.TempDir(), "shellwork")
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	cfg := ConfigSnapshot{
		PermissionMode:       protocol.ClientPermissionAllowAll,
		ConfirmHighRiskShell: true,
		AuthorizedDirs:       []string{dir},
		AllowShellExec:       false,
	}
	exec := NewExecutor(func() ConfigSnapshot {
		mu.Lock()
		defer mu.Unlock()
		return cfg
	}, Dependencies{})
	defer exec.Close()
	ctx := context.Background()

	// 1. AllowShellExec=false MUST reject.
	rDenied := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "sh-denied",
		ToolName:  "shell_exec",
		Arguments: mustJSON(t, map[string]any{"command": "echo hi"}),
	}, nil)
	if rDenied.OK || rDenied.ErrorCode != "permission_denied" {
		t.Fatalf("expected AllowShellExec=false rejected, got %+v", rDenied)
	}

	mu.Lock()
	cfg.AllowShellExec = true
	mu.Unlock()

	// 2. High-risk command without ApprovalID/ApprovalToken MUST be rejected when ConfirmHighRiskShell=true (even in allow_all).
	rHigh := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "sh-high-no-appr",
		ToolName:  "shell_exec",
		Arguments: mustJSON(t, map[string]any{"command": "rm -rf /tmp/nonexistent_fairy_test"}),
	}, nil)
	if rHigh.OK || rHigh.ErrorCode != "high_risk_approval_required" {
		t.Fatalf("expected high_risk command without approval rejected, got %+v", rHigh)
	}

	// 3. Tiered mode without ApprovalID MUST be rejected even for read-only command.
	mu.Lock()
	cfg.PermissionMode = protocol.ClientPermissionTiered
	mu.Unlock()
	rTiered := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "sh-tiered-no-appr",
		ToolName:  "shell_exec",
		Arguments: mustJSON(t, map[string]any{"command": "echo hi"}),
	}, nil)
	if rTiered.OK || rTiered.ErrorCode != "approval_required" {
		t.Fatalf("expected tiered shell_exec without approval rejected, got %+v", rTiered)
	}

	// 4. Out-of-bounds CWD MUST be rejected even with approval token.
	rBadCWD := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:        "sh-bad-cwd",
		ApprovalID:    "appr-1",
		ApprovalToken: "tok-1",
		ToolName:      "shell_exec",
		Arguments:     mustJSON(t, map[string]any{"command": "pwd", "cwd": outside}),
	}, nil)
	if rBadCWD.OK || rBadCWD.ErrorCode != "path_denied" {
		t.Fatalf("expected out-of-bounds cwd rejected with path_denied, got %+v", rBadCWD)
	}

	// 5. 250ms throttled progress reporting: rapid output loop emits bounded progress frames.
	var progMu sync.Mutex
	var progFrames []protocol.WSToolProgressPayload
	rProg := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:        "sh-prog",
		ApprovalID:    "appr-prog",
		ApprovalToken: "tok-prog",
		ToolName:      "shell_exec",
		Arguments: mustJSON(t, map[string]any{
			"command": "for i in 1 2 3 4 5 6; do echo tick-$i; sleep 0.1; done",
		}),
	}, func(p protocol.WSToolProgressPayload) {
		progMu.Lock()
		progFrames = append(progFrames, p)
		progMu.Unlock()
	})
	if !rProg.OK || !strings.Contains(rProg.Content, "tick-6") {
		t.Fatalf("throttled shell_exec failed: %+v", rProg)
	}
	progMu.Lock()
	nFrames := len(progFrames)
	progMu.Unlock()
	if nFrames < 1 || nFrames > 6 {
		t.Fatalf("expected 250ms-throttled progress frames in [1..6], got %d", nFrames)
	}

	// 6. Process-group isolation: spawn grandchild sleep process, kill by ApprovalID, verify ZERO orphans!
	pidFile := filepath.Join(dir, "grandchild.pid")
	doneCh := make(chan protocol.WSToolResultPayload, 1)
	go func() {
		doneCh <- exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:        "sh-tree",
			ApprovalID:    "appr-tree",
			ApprovalToken: "tok-tree",
			ToolName:      "shell_exec",
			Arguments: mustJSON(t, map[string]any{
				"command": fmt.Sprintf("sleep 30 & echo $! > %q; echo READY; wait", pidFile),
			}),
		}, nil)
	}()

	// Wait until grandchild PID file is written.
	var grandPID int
	dl := time.Now().Add(4 * time.Second)
	for time.Now().Before(dl) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if p, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && p > 0 {
				grandPID = p
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if grandPID <= 0 {
		t.Fatalf("grandchild pid file was not written in time")
	}

	// Kill via ApprovalID -> must kill entire process group (-pgid) including grandchild sleep!
	if !exec.KillApproval("appr-tree") {
		t.Fatalf("expected KillApproval(appr-tree) to return true")
	}
	treeRes := <-doneCh
	if treeRes.OK || treeRes.ErrorCode != "stopped" {
		t.Fatalf("expected stopped result after KillApproval, got %+v", treeRes)
	}

	// Verify grandchild PID is genuinely dead (ESRCH) with a brief poll for OS reaping.
	alive := true
	reapDL := time.Now().Add(2 * time.Second)
	for time.Now().Before(reapDL) {
		if !testProcessAlive(grandPID) {
			alive = false
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if alive {
		testForceKillPID(grandPID)
		t.Fatalf("orphan grandchild process %d survived process-group kill!", grandPID)
	}

	// 7. Background session: shell_exec(background=true) -> shell_output(cursor) -> shell_kill.
	bgRes := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:        "sh-bg",
		ApprovalID:    "appr-bg",
		ApprovalToken: "tok-bg",
		ToolName:      "shell_exec",
		Arguments: mustJSON(t, map[string]any{
			"command":    "echo bg-hello; sleep 20",
			"background": true,
		}),
	}, nil)
	if !bgRes.OK || bgRes.SessionID == "" {
		t.Fatalf("background shell_exec failed: %+v", bgRes)
	}

	// Poll shell_output until bg-hello appears.
	var nextCursor int64
	gotBGOutput := false
	bgDL := time.Now().Add(3 * time.Second)
	for time.Now().Before(bgDL) {
		outRes := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:    "sh-bg-out",
			ToolName:  "shell_output",
			Arguments: mustJSON(t, map[string]any{"session_id": bgRes.SessionID, "cursor": nextCursor}),
		}, nil)
		if outRes.OK {
			var parsed struct {
				Output     string `json:"output"`
				NextCursor int64  `json:"next_cursor"`
			}
			_ = json.Unmarshal([]byte(outRes.Content), &parsed)
			nextCursor = parsed.NextCursor
			if strings.Contains(parsed.Output, "bg-hello") {
				gotBGOutput = true
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !gotBGOutput {
		t.Fatalf("expected bg-hello from shell_output")
	}

	killRes := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "sh-bg-kill",
		ToolName:  "shell_kill",
		Arguments: mustJSON(t, map[string]any{"session_id": bgRes.SessionID}),
	}, nil)
	if !killRes.OK {
		t.Fatalf("shell_kill failed: %+v", killRes)
	}
	if exec.ActiveShellCount() != 0 {
		t.Fatalf("expected 0 active shells after shell_kill, got %d", exec.ActiveShellCount())
	}

	// 8. Large output truncation (>30,000 runes) sets OutputTruncated=true and preserves head + tail.
	mu.Lock()
	cfg.PermissionMode = protocol.ClientPermissionAllowAll
	mu.Unlock()
	bigRes := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:   "sh-big",
		ToolName: "shell_exec",
		Arguments: mustJSON(t, map[string]any{
			"command": `printf 'HEAD_MARKER\n'; awk 'BEGIN{for(i=0;i<3500;i++) printf "0123456789"}'; printf '\nTAIL_MARKER\n'`,
		}),
	}, nil)
	if !bigRes.OK || !bigRes.OutputTruncated {
		t.Fatalf("expected OutputTruncated=true on >30K output, got ok=%v trunc=%v len=%d", bigRes.OK, bigRes.OutputTruncated, len(bigRes.Content))
	}
	if !strings.Contains(bigRes.Content, "HEAD_MARKER") || !strings.Contains(bigRes.Content, "TAIL_MARKER") {
		t.Fatalf("expected 30/70 truncation to preserve both HEAD_MARKER and TAIL_MARKER")
	}

	// 9. allow_all + ConfirmHighRiskShell=true blocks inline interpreter (python3 -c) without approval token.
	pyBlocked := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "sh-py-blocked",
		ToolName:  "shell_exec",
		Arguments: mustJSON(t, map[string]any{"command": `python3 -c "print(1)"`}),
	}, nil)
	if pyBlocked.OK || pyBlocked.ErrorCode != "high_risk_approval_required" {
		t.Fatalf("expected python3 -c blocked by high-risk red line, got %+v", pyBlocked)
	}
}

func TestV24C_RedTeamSecurityHardening(t *testing.T) {
	base := t.TempDir()
	authDir := filepath.Join(base, "work")
	if err := os.MkdirAll(authDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	cfg := ConfigSnapshot{
		PermissionMode:       protocol.ClientPermissionTiered,
		ConfirmHighRiskShell: true,
		AuthorizedDirs:       []string{authDir},
		AllowFileWrite:       true,
		AllowShellExec:       true,
	}
	exec := NewExecutor(func() ConfigSnapshot {
		mu.Lock()
		defer mu.Unlock()
		cp := cfg
		cp.AuthorizedDirs = append([]string(nil), cfg.AuthorizedDirs...)
		return cp
	}, Dependencies{})
	defer exec.Close()

	ctx := context.Background()

	// 1. Commit-time re-check: dry_run_diff passes, then user revokes authorized dir before commit -> commit MUST fail!
	dryRes := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "dry-revoke",
		ToolName:  "file_write",
		Mode:      protocol.WSToolInvokeModeDryRunDiff,
		Arguments: mustJSON(t, map[string]any{"path": "work/revoked.txt", "content": "hello"}),
	}, nil)
	if !dryRes.OK {
		t.Fatalf("expected dry_run_diff to succeed, got %+v", dryRes)
	}

	mu.Lock()
	cfg.AuthorizedDirs = nil
	mu.Unlock()

	commitRes := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:        "commit-revoke",
		ApprovalID:    "appr-revoke",
		ApprovalToken: "tok-revoke",
		ToolName:      "file_write",
		Mode:          protocol.WSToolInvokeModeCommit,
		Arguments:     mustJSON(t, map[string]any{"path": "work/revoked.txt", "content": "hello"}),
	}, nil)
	if commitRes.OK || commitRes.ErrorCode != "no_authorized_dirs" {
		t.Fatalf("expected commit rejected after revoking authorized dirs, got %+v", commitRes)
	}
	if _, err := os.Stat(filepath.Join(authDir, "revoked.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file must not be written after authorized dir revocation")
	}

	// Restore authorized dir for BotID shell ownership test.
	mu.Lock()
	cfg.AuthorizedDirs = []string{authDir}
	mu.Unlock()

	// 2. Shell session BotID ownership: Bot B must NOT be able to read output or kill Bot A's background shell.
	if runtime.GOOS != "windows" {
		bgRes := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:        "sh-own-bg",
			ApprovalID:    "appr-own-bg",
			ApprovalToken: "tok-own-bg",
			BotID:         "bot-A",
			ToolName:      "shell_exec",
			Arguments:     mustJSON(t, map[string]any{"command": "echo secret-a; sleep 20", "background": true}),
		}, nil)
		if !bgRes.OK || bgRes.SessionID == "" {
			t.Fatalf("failed to start bot-A bg shell: %+v", bgRes)
		}

		// Cross-bot shell_output MUST fail with permission_denied.
		outB := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:    "sh-own-out-b",
			BotID:     "bot-B",
			ToolName:  "shell_output",
			Arguments: mustJSON(t, map[string]any{"session_id": bgRes.SessionID}),
		}, nil)
		if outB.OK || outB.ErrorCode != "permission_denied" {
			t.Fatalf("expected cross-bot shell_output denied, got %+v", outB)
		}

		// Cross-bot shell_kill MUST fail with permission_denied and leave session alive.
		killB := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:    "sh-own-kill-b",
			BotID:     "bot-B",
			ToolName:  "shell_kill",
			Arguments: mustJSON(t, map[string]any{"session_id": bgRes.SessionID}),
		}, nil)
		if killB.OK || killB.ErrorCode != "permission_denied" {
			t.Fatalf("expected cross-bot shell_kill denied, got %+v", killB)
		}
		if exec.ActiveShellCount() != 1 {
			t.Fatalf("bot-A shell must still be running after unauthorized bot-B kill")
		}

		// Owner Bot A can read & kill cleanly.
		killA := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:    "sh-own-kill-a",
			BotID:     "bot-A",
			ToolName:  "shell_kill",
			Arguments: mustJSON(t, map[string]any{"session_id": bgRes.SessionID}),
		}, nil)
		if !killA.OK {
			t.Fatalf("expected owner bot-A shell_kill to succeed, got %+v", killA)
		}
	}

	// 3. Image decompression-bomb dimension guard: valid PNG IHDR claiming 30000x30000 MUST be rejected before pixel decode.
	ihdrBody := []byte{
		'I', 'H', 'D', 'R',
		0x00, 0x00, 0x75, 0x30, // width = 30000
		0x00, 0x00, 0x75, 0x30, // height = 30000
		0x08, 0x02, 0x00, 0x00, 0x00, // bit depth 8, RGB
	}
	var bombBuf bytes.Buffer
	bombBuf.Write([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})
	_ = binary.Write(&bombBuf, binary.BigEndian, uint32(13))
	bombBuf.Write(ihdrBody)
	_ = binary.Write(&bombBuf, binary.BigEndian, crc32.ChecksumIEEE(ihdrBody))
	if _, _, _, err := decodeAndResizeLocalImage(bombBuf.Bytes()); err == nil || !strings.Contains(err.Error(), "内存溢出") {
		t.Fatalf("expected decompression-bomb PNG rejected before pixel decode, got err=%v", err)
	}
}

func TestV24C_Round2RedTeamFixes(t *testing.T) {
	base := t.TempDir()
	dir1 := filepath.Join(base, "a", "Projects")
	dir2 := filepath.Join(base, "b", "Projects")
	if err := os.MkdirAll(dir1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir2, 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	cfg := ConfigSnapshot{
		PermissionMode:       protocol.ClientPermissionAllowAll,
		ConfirmHighRiskShell: true,
		AuthorizedDirs:       nil, // start empty for P0-2 test
		AllowFileWrite:       true,
		AllowShellExec:       true,
		AllowOpenResource:    true,
	}
	exec := NewExecutor(func() ConfigSnapshot {
		mu.Lock()
		defer mu.Unlock()
		cp := cfg
		cp.AuthorizedDirs = append([]string(nil), cfg.AuthorizedDirs...)
		return cp
	}, Dependencies{})
	defer exec.Close()

	ctx := context.Background()

	// 1. P0-2: Empty AuthorizedDirs MUST reject shell_exec with no_authorized_dirs (no $HOME/TempDir fallback).
	if runtime.GOOS != "windows" {
		emptyRes := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:    "sh-empty-dirs",
			ToolName:  "shell_exec",
			Arguments: mustJSON(t, map[string]any{"command": "pwd"}),
		}, nil)
		if emptyRes.OK || emptyRes.ErrorCode != "no_authorized_dirs" {
			t.Fatalf("P0-2: expected shell_exec rejected with no_authorized_dirs when AuthorizedDirs is empty, got %+v", emptyRes)
		}
	}

	// Enable two colliding dirs ("Projects" and "Projects (2)") for P1-1 / P1-2 / P2-4 tests.
	mu.Lock()
	cfg.AuthorizedDirs = []string{dir1, dir2}
	mu.Unlock()

	// 2. P1-1 + P2-4: file_write dry_run on absent file returns ExpectedHash="__absent__" and alias-only RevealPath (zero abs path).
	dryCreate := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "fw-dry-absent",
		ToolName:  "file_write",
		Mode:      protocol.WSToolInvokeModeDryRunDiff,
		Arguments: mustJSON(t, map[string]any{"path": "Projects (2)/new.txt", "content": "line1\n"}),
	}, nil)
	if !dryCreate.OK {
		t.Fatalf("expected dry_run create to succeed, got %+v", dryCreate)
	}
	if dryCreate.ExpectedHash != "__absent__" {
		t.Fatalf("P2-4: expected ExpectedHash=__absent__ for create dry_run, got %q", dryCreate.ExpectedHash)
	}
	if dryCreate.RevealPath != "Projects (2)/new.txt" || strings.Contains(dryCreate.RevealPath, base) {
		t.Fatalf("P1-1: expected alias-relative RevealPath without abs path, got %q", dryCreate.RevealPath)
	}
	if _, hasDup := dryCreate.UIMeta["diff_preview"]; hasDup {
		t.Fatalf("P1-2: WS UIMeta must not duplicate diff_preview alongside DiffPreview")
	}
	if rp, _ := dryCreate.UIMeta["reveal_path"].(string); rp != "Projects (2)/new.txt" || strings.Contains(rp, base) {
		t.Fatalf("P1-1: expected alias-relative uiMeta[reveal_path], got %q", rp)
	}

	// P2-4 concurrent create conflict: external process creates file before commit -> MUST reject with hash_mismatch!
	extFile := filepath.Join(dir2, "new.txt")
	if err := os.WriteFile(extFile, []byte("external-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	conflictRes := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:       "fw-commit-conflict",
		ApprovalID:   "appr-conflict",
		ToolName:     "file_write",
		Mode:         protocol.WSToolInvokeModeCommit,
		ExpectedHash: dryCreate.ExpectedHash,
		Arguments:    mustJSON(t, map[string]any{"path": "Projects (2)/new.txt", "content": "overwriting-content"}),
	}, nil)
	if conflictRes.OK || conflictRes.ErrorCode != "hash_mismatch" {
		t.Fatalf("P2-4: expected concurrent create conflict rejected with hash_mismatch, got %+v", conflictRes)
	}
	if gotBytes, _ := os.ReadFile(extFile); string(gotBytes) != "external-content" {
		t.Fatalf("P2-4: external file must remain untouched, got %q", string(gotBytes))
	}

	// P1-1: file_edit dry_run & commit also return alias-relative RevealPath and resolve cleanly via ResolveAuthorizedLocalPath.
	editDry := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:    "fe-dry",
		ToolName:  "file_edit",
		Mode:      protocol.WSToolInvokeModeDryRunDiff,
		Arguments: mustJSON(t, map[string]any{"path": "Projects (2)/new.txt", "old_text": "external-content", "new_text": "updated-content"}),
	}, nil)
	if !editDry.OK || editDry.RevealPath != "Projects (2)/new.txt" || strings.Contains(editDry.RevealPath, base) {
		t.Fatalf("P1-1: expected alias-relative RevealPath on file_edit dry_run, got %+v", editDry)
	}
	if _, hasDup := editDry.UIMeta["diff_preview"]; hasDup {
		t.Fatalf("P1-2: file_edit WS UIMeta must not duplicate diff_preview")
	}
	editCommit := exec.Execute(ctx, protocol.WSToolInvokePayload{
		CallID:       "fe-commit",
		ApprovalID:   "appr-fe",
		ToolName:     "file_edit",
		Mode:         protocol.WSToolInvokeModeCommit,
		ExpectedHash: editDry.ExpectedHash,
		Arguments:    mustJSON(t, map[string]any{"path": "Projects (2)/new.txt", "old_text": "external-content", "new_text": "updated-content"}),
	}, nil)
	if !editCommit.OK || editCommit.RevealPath != "Projects (2)/new.txt" || strings.Contains(editCommit.RevealPath, base) {
		t.Fatalf("P1-1: expected alias-relative RevealPath on file_edit commit, got %+v", editCommit)
	}

	// ResolveAuthorizedLocalPath maps both "Projects/..." and "Projects (2)/..." to distinct real paths.
	file1 := filepath.Join(dir1, "one.txt")
	if err := os.WriteFile(file1, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	real1, err := ResolveAuthorizedLocalPath("Projects/one.txt", cfg.AuthorizedDirs)
	if err != nil {
		t.Fatalf("ResolveAuthorizedLocalPath Projects/one.txt: %v", err)
	}
	real2, err := ResolveAuthorizedLocalPath("Projects (2)/new.txt", cfg.AuthorizedDirs)
	if err != nil {
		t.Fatalf("ResolveAuthorizedLocalPath Projects (2)/new.txt: %v", err)
	}
	wantReal1, _ := filepath.EvalSymlinks(file1)
	wantReal2, _ := filepath.EvalSymlinks(extFile)
	if real1 != wantReal1 || real2 != wantReal2 || real1 == real2 {
		t.Fatalf("P1-1: disambiguated alias resolution mismatch: got (%q, %q), want (%q, %q)", real1, real2, wantReal1, wantReal2)
	}

	// 3. P1-2: ComputeUnifiedDiff bounds 2 MiB single-line file to <= 32 KiB total and <= 512 runes per line.
	hugeLine := strings.Repeat("X", 2<<20)
	diffRes := ComputeUnifiedDiff("Projects/min.js", "", hugeLine)
	if len(diffRes.DiffPreview) > MaxDiffPreviewBytes {
		t.Fatalf("P1-2: DiffPreview exceeded %d bytes: got %d", MaxDiffPreviewBytes, len(diffRes.DiffPreview))
	}
	for idx, line := range strings.Split(diffRes.DiffPreview, "\n") {
		if rc := len([]rune(line)); rc > MaxDiffPreviewLineRunes {
			t.Fatalf("P1-2: diff preview line %d exceeded %d runes: got %d", idx, MaxDiffPreviewLineRunes, rc)
		}
	}

	// Also verify multi-line large diff triggers total byte cap + truncation notice cleanly.
	var manyLines strings.Builder
	for i := 0; i < 80; i++ {
		manyLines.WriteString(strings.Repeat("中", 450))
		manyLines.WriteByte('\n')
	}
	multiDiff := ComputeUnifiedDiff("Projects/wide.txt", "", manyLines.String())
	if len(multiDiff.DiffPreview) > MaxDiffPreviewBytes {
		t.Fatalf("P1-2: multi-line DiffPreview exceeded %d bytes: got %d", MaxDiffPreviewBytes, len(multiDiff.DiffPreview))
	}
	if !strings.Contains(multiDiff.DiffPreview, "已截断") {
		t.Fatalf("P1-2: expected truncation notice in byte-capped DiffPreview")
	}

	// 4. P1-4: shell_exec sanitizes sensitive env vars while preserving PATH and HOME.
	sanitized := sanitizeShellEnv([]string{
		"PGPASSWORD=pg-secret-1",
		"pgpassword=pg-secret-lower",
		"MYSQL_PWD=mysql-secret-1",
		"mysql_pwd=mysql-secret-lower",
		"PATH=/usr/bin",
		"CUSTOM_HARMLESS_VAR=keep-me-visible",
	})
	joinedSanitized := strings.Join(sanitized, "\n")
	for _, leaked := range []string{"pg-secret-1", "pg-secret-lower", "mysql-secret-1", "mysql-secret-lower"} {
		if strings.Contains(joinedSanitized, leaked) {
			t.Fatalf("P2-1: DB password env value %q leaked through sanitizeShellEnv: %v", leaked, sanitized)
		}
	}
	if !strings.Contains(joinedSanitized, "PATH=/usr/bin") || !strings.Contains(joinedSanitized, "CUSTOM_HARMLESS_VAR=keep-me-visible") {
		t.Fatalf("P2-1: expected safe vars preserved in sanitizeShellEnv, got %v", sanitized)
	}

	if runtime.GOOS != "windows" {
		t.Setenv("AWS_SECRET_ACCESS_KEY", "super-secret-aws-123")
		t.Setenv("OPENAI_API_KEY", "sk-openai-secret-456")
		t.Setenv("FAIRY_SECRET_KEY", "fairy-secret-789")
		t.Setenv("DATABASE_URL", "postgres://user:pass@localhost/db")
		t.Setenv("PGPASSWORD", "pg-child-secret-111")
		t.Setenv("MYSQL_PWD", "mysql-child-secret-222")
		t.Setenv("MY_CUSTOM_TOKEN", "tok-custom-000")
		t.Setenv("FAIRY_SAFE_NO_WAIT", "should-be-filtered-by-fairy-prefix")
		t.Setenv("CUSTOM_HARMLESS_VAR", "keep-me-visible")

		envRes := exec.Execute(ctx, protocol.WSToolInvokePayload{
			CallID:   "sh-env-sanitize",
			ToolName: "shell_exec",
			Arguments: mustJSON(t, map[string]any{
				"command": `printf 'PATH=%s\nHOME=%s\nKEEP=%s\nAWS=%s\nOPENAI=%s\nFAIRY=%s\nDB=%s\nPG=%s\nMYSQL=%s\nTOK=%s\n' "$PATH" "$HOME" "$CUSTOM_HARMLESS_VAR" "$AWS_SECRET_ACCESS_KEY" "$OPENAI_API_KEY" "$FAIRY_SECRET_KEY" "$DATABASE_URL" "$PGPASSWORD" "$MYSQL_PWD" "$MY_CUSTOM_TOKEN"`,
			}),
		}, nil)
		if !envRes.OK {
			t.Fatalf("P1-4: env check shell_exec failed: %+v", envRes)
		}
		for _, leaked := range []string{"super-secret-aws-123", "sk-openai-secret-456", "fairy-secret-789", "postgres://user:pass", "pg-child-secret-111", "mysql-child-secret-222", "tok-custom-000"} {
			if strings.Contains(envRes.Content, leaked) {
				t.Fatalf("P1-4: sensitive env value %q leaked into child shell: %s", leaked, envRes.Content)
			}
		}
		if !strings.Contains(envRes.Content, "KEEP=keep-me-visible") || !strings.Contains(envRes.Content, "PATH=/") {
			t.Fatalf("P1-4: expected safe PATH/CUSTOM_HARMLESS_VAR preserved, got %q", envRes.Content)
		}
	}

	// 5. P2-1: default & max shell timeouts aligned to 60s / 300s.
	if defaultShellTimeoutSeconds != 60 || maxShellTimeoutSeconds != 300 {
		t.Fatalf("P2-1: expected shell timeouts 60/300, got %d/%d", defaultShellTimeoutSeconds, maxShellTimeoutSeconds)
	}

	// 6. P2-2: pathological consecutive ** glob pattern completes in milliseconds (no exponential blowup).
	globStart := time.Now()
	if matchDoublestar("a/**/**/**/**/**/**/**/**/**/**/b", "a/c/c/c/c/c/c/c/c/c/c/c/c/c/c/c/d") {
		t.Fatal("P2-2: expected non-matching glob to return false")
	}
	if !matchDoublestar("a/**/**/**/c/**/d", "a/x/y/c/z/w/d") {
		t.Fatal("P2-2: expected matching collapsed ** glob to return true")
	}
	if elapsed := time.Since(globStart); elapsed > 200*time.Millisecond {
		t.Fatalf("P2-2: matchDoublestar took too long (%v), possible exponential backtracking", elapsed)
	}

	// 7. P2-5: parsePDFContentStreams stops immediately on canceled context.
	var fakePDF bytes.Buffer
	fakePDF.WriteString("%PDF-1.4\n")
	for i := 0; i < 200; i++ {
		fakePDF.WriteString("<< /Length 25 >>\nstream\nBT (Hello Page) Tj ET\nendstream\n")
	}
	canceledCtx, cancelPDF := context.WithCancel(context.Background())
	cancelPDF()
	pdfStart := time.Now()
	txt, _, trunc := parsePDFContentStreams(canceledCtx, fakePDF.Bytes(), 0, 0)
	if txt != "" || !trunc {
		t.Fatalf("P2-5: expected canceled PDF parse to return empty+truncated, got txt=%q trunc=%v", txt, trunc)
	}
	if elapsed := time.Since(pdfStart); elapsed > 200*time.Millisecond {
		t.Fatalf("P2-5: canceled PDF parse took too long: %v", elapsed)
	}
}
