package clienttools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/eloxt/fairy/shared/filesecurity"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	maxGlobScannedEntries = 50000
	maxGlobResults        = 200
	maxGrepResults        = 100
	maxGrepFileBytes      = 5 << 20 // 5 MiB
	maxGrepWorkers        = 4
	maxTextReadBytes      = 10 << 20 // 10 MiB
	maxFileWriteBytes     = 2 << 20  // 2 MiB
	textSniffBytes        = 8192
)

// buildAuthorizedDirs converts raw local directory paths into deduplicated AuthorizedDir slices
// using the shared AssignAuthorizedDirAliases disambiguation scheme ("Projects", "Projects (2)")
// identically to model.BuildClientCapabilities and open_resource.go.
func buildAuthorizedDirs(rawDirs []string) []filesecurity.AuthorizedDir {
	if len(rawDirs) == 0 {
		return nil
	}
	cleanDirs := make([]string, 0, len(rawDirs))
	seen := make(map[string]struct{}, len(rawDirs))
	for _, raw := range rawDirs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		clean := filepath.Clean(trimmed)
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		cleanDirs = append(cleanDirs, clean)
	}
	assigned := AssignAuthorizedDirAliases(cleanDirs)
	if len(assigned) == 0 {
		return nil
	}
	out := make([]filesecurity.AuthorizedDir, 0, len(assigned))
	for _, entry := range assigned {
		out = append(out, filesecurity.AuthorizedDir{
			Alias: entry.Alias,
			Path:  entry.Dir,
		})
	}
	return out
}

func mapFileSecurityError(err error) (code string, msg string) {
	switch {
	case errors.Is(err, filesecurity.ErrNoAuthorizedDirs):
		return "no_authorized_dirs", ctT("ct.files.no_auth_dirs")
	case errors.Is(err, filesecurity.ErrSensitiveFileBlocked):
		return "sensitive_file_blocked", ctT("ct.files.sensitive_blocked")
	case errors.Is(err, filesecurity.ErrPathOutsideAuthorizedDirs):
		return "path_denied", ctT("ct.files.path_denied")
	case errors.Is(err, filesecurity.ErrDirectoryRequired):
		return "directory_required", ctT("ct.files.dir_required")
	case errors.Is(err, filesecurity.ErrInvalidPath):
		return "invalid_path", ctT("ct.files.invalid_path")
	case errors.Is(err, os.ErrNotExist):
		return "not_found", ctT("ct.files.not_found")
	default:
		return "io_error", sanitizeFSError(ctT("ct.fs.action_access"), err)
	}
}

func resolveRealAuthorizedRoots(dirs []filesecurity.AuthorizedDir) []string {
	roots := make([]string, 0, len(dirs))
	for _, d := range dirs {
		rr, err := filepath.EvalSymlinks(filepath.Clean(d.Path))
		if err != nil {
			continue
		}
		roots = append(roots, filepath.Clean(rr))
	}
	return roots
}

// --- file_glob ---

type globHit struct {
	displayPath string
	size        int64
	modTime     time.Time
}

func (e *Executor) execFileGlob(ctx context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	dirs := buildAuthorizedDirs(cfg.AuthorizedDirs)
	if len(dirs) == 0 {
		return fileErrResult(req, "no_authorized_dirs", ctT("ct.files.glob_no_auth_dirs"))
	}

	var args struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path,omitempty"`
		Limit   int    `json:"limit,omitempty"`
	}
	if len(req.Arguments) > 0 {
		if err := json.Unmarshal(req.Arguments, &args); err != nil {
			return fileErrResult(req, "invalid_arguments", ctTf("ct.files.glob_invalid_args", err))
		}
	}
	pattern := strings.TrimSpace(args.Pattern)
	if pattern == "" {
		pattern = "**/*"
	}
	limit := args.Limit
	if limit <= 0 || limit > maxGlobResults {
		limit = maxGlobResults
	}

	type walkRoot struct {
		realPath string
		alias    string
		prefix   string
	}
	var roots []walkRoot
	if strings.TrimSpace(args.Path) != "" {
		resolved, err := filesecurity.ResolveAndValidateFS(dirs, args.Path, filesecurity.ResolveOptions{})
		if err != nil {
			code, msg := mapFileSecurityError(err)
			return fileErrResult(req, code, msg)
		}
		prefix := resolved.RootAlias
		if resolved.RelPath != "" && resolved.RelPath != "." {
			prefix = resolved.RootAlias + "/" + resolved.RelPath
		}
		roots = append(roots, walkRoot{
			realPath: resolved.RealPath,
			alias:    resolved.RootAlias,
			prefix:   prefix,
		})
	} else {
		for _, d := range dirs {
			rr, err := filepath.EvalSymlinks(d.Path)
			if err != nil {
				continue
			}
			cleanRR := filepath.Clean(rr)
			if blocked, _ := filesecurity.CheckSensitivePath(cleanRR); blocked {
				continue
			}
			roots = append(roots, walkRoot{
				realPath: cleanRR,
				alias:    d.Alias,
				prefix:   d.Alias,
			})
		}
	}

	realRoots := resolveRealAuthorizedRoots(dirs)
	var hits []globHit
	scanned := 0
	cappedScan := false

	for _, wr := range roots {
		if ctx.Err() != nil {
			return fileErrResult(req, "canceled", ctT("ct.files.glob_canceled"))
		}
		info, statErr := os.Stat(wr.realPath)
		if statErr != nil {
			continue
		}
		if !info.IsDir() {
			if blocked, _ := filesecurity.CheckSensitivePath(wr.realPath); !blocked {
				if matchGlobPattern(pattern, wr.prefix, filepath.Base(wr.realPath)) {
					hits = append(hits, globHit{displayPath: wr.prefix, size: info.Size(), modTime: info.ModTime()})
				}
			}
			continue
		}

		_ = filepath.WalkDir(wr.realPath, func(p string, d fs.DirEntry, walkErr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if walkErr != nil {
				return nil
			}
			if p == wr.realPath {
				return nil
			}
			scanned++
			if scanned > maxGlobScannedEntries {
				cappedScan = true
				return fs.SkipAll
			}

			name := d.Name()
			if filesecurity.ShouldIgnoreWalkEntry(name) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if blocked, _ := filesecurity.CheckSensitivePath(p); blocked {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}

			// Symlink guard: verify target stays strictly inside authorized roots & not sensitive; never recurse symlink dirs.
			if d.Type()&os.ModeSymlink != 0 {
				target, symErr := filepath.EvalSymlinks(p)
				if symErr != nil {
					return nil
				}
				if _, _, valErr := filesecurity.ValidateAuthorizedPath(realRoots, target); valErr != nil {
					return nil
				}
				tInfo, stErr := os.Stat(target)
				if stErr != nil || tInfo.IsDir() {
					return nil
				}
				rel, relErr := filepath.Rel(wr.realPath, p)
				if relErr != nil {
					return nil
				}
				relSlash := filepath.ToSlash(rel)
				disp := wr.prefix + "/" + relSlash
				if matchGlobPattern(pattern, relSlash, disp) {
					hits = append(hits, globHit{displayPath: disp, size: tInfo.Size(), modTime: tInfo.ModTime()})
				}
				return nil
			}

			if d.IsDir() {
				return nil
			}

			rel, relErr := filepath.Rel(wr.realPath, p)
			if relErr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			disp := wr.prefix + "/" + relSlash
			if !matchGlobPattern(pattern, relSlash, disp) {
				return nil
			}
			fInfo, iErr := d.Info()
			if iErr != nil {
				return nil
			}
			hits = append(hits, globHit{
				displayPath: disp,
				size:        fInfo.Size(),
				modTime:     fInfo.ModTime(),
			})
			return nil
		})
	}

	if ctx.Err() != nil {
		return fileErrResult(req, "canceled", ctT("ct.files.glob_canceled"))
	}

	sort.Slice(hits, func(i, j int) bool {
		if !hits[i].modTime.Equal(hits[j].modTime) {
			return hits[i].modTime.After(hits[j].modTime)
		}
		return hits[i].displayPath < hits[j].displayPath
	})

	totalMatched := len(hits)
	if len(hits) > limit {
		hits = hits[:limit]
	}

	if len(hits) == 0 {
		return protocol.WSToolResultPayload{
			CallID:   req.CallID,
			ToolName: "file_glob",
			OK:       true,
			Summary:  ctT("ct.files.glob_none_summary"),
			Content:  ctT("ct.files.glob_none_content"),
		}
	}

	var sb strings.Builder
	for _, h := range hits {
		fmt.Fprintf(&sb, "%s (%d B, %s)\n", h.displayPath, h.size, h.modTime.Format("2006-01-02 15:04"))
	}
	if totalMatched > len(hits) {
		sb.WriteString(ctTf("ct.files.glob_more", totalMatched, len(hits)))
	}
	if cappedScan {
		sb.WriteString(ctT("ct.files.glob_capped"))
	}

	out, _ := TruncateUTF83070(strings.TrimSpace(sb.String()), MaxLocalOutputRunes)
	return protocol.WSToolResultPayload{
		CallID:   req.CallID,
		ToolName: "file_glob",
		OK:       true,
		Summary:  ctPlural("ct.files.glob_found_one", "ct.files.glob_found_many", len(hits)),
		Content:  out,
	}
}

// --- file_grep ---

type grepCandidate struct {
	realPath    string
	displayPath string
}

type grepMatch struct {
	displayPath string
	lineNo      int
	snippet     string
}

func (e *Executor) execFileGrep(ctx context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	dirs := buildAuthorizedDirs(cfg.AuthorizedDirs)
	if len(dirs) == 0 {
		return fileErrResult(req, "no_authorized_dirs", ctT("ct.files.grep_no_auth_dirs"))
	}

	var args struct {
		Query         string `json:"query"`
		Path          string `json:"path,omitempty"`
		Glob          string `json:"glob,omitempty"`
		IsRegex       bool   `json:"is_regex,omitempty"`
		CaseSensitive bool   `json:"case_sensitive,omitempty"`
		Limit         int    `json:"limit,omitempty"`
	}
	if err := json.Unmarshal(req.Arguments, &args); err != nil {
		return fileErrResult(req, "invalid_arguments", ctTf("ct.files.grep_invalid_args", err))
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return fileErrResult(req, "invalid_arguments", ctT("ct.files.grep_missing_query"))
	}
	limit := args.Limit
	if limit <= 0 || limit > maxGrepResults {
		limit = maxGrepResults
	}

	expr := query
	if !args.IsRegex {
		expr = regexp.QuoteMeta(query)
	}
	if !args.CaseSensitive {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return fileErrResult(req, "invalid_regex", ctTf("ct.files.grep_invalid_regex", err))
	}

	type walkRoot struct {
		realPath string
		prefix   string
	}
	var roots []walkRoot
	if strings.TrimSpace(args.Path) != "" {
		resolved, err := filesecurity.ResolveAndValidateFS(dirs, args.Path, filesecurity.ResolveOptions{})
		if err != nil {
			code, msg := mapFileSecurityError(err)
			return fileErrResult(req, code, msg)
		}
		roots = append(roots, walkRoot{realPath: resolved.RealPath, prefix: resolved.DisplayPath})
	} else {
		for _, d := range dirs {
			rr, err := filepath.EvalSymlinks(d.Path)
			if err != nil {
				continue
			}
			cleanRR := filepath.Clean(rr)
			if blocked, _ := filesecurity.CheckSensitivePath(cleanRR); blocked {
				continue
			}
			roots = append(roots, walkRoot{realPath: cleanRR, prefix: d.Alias})
		}
	}

	realRoots := resolveRealAuthorizedRoots(dirs)
	globFilter := strings.TrimSpace(args.Glob)

	var candidates []grepCandidate
	scanned := 0
	for _, wr := range roots {
		if ctx.Err() != nil {
			return fileErrResult(req, "canceled", ctT("ct.files.grep_canceled"))
		}
		info, statErr := os.Stat(wr.realPath)
		if statErr != nil {
			continue
		}
		if !info.IsDir() {
			if info.Size() <= maxGrepFileBytes {
				if blocked, _ := filesecurity.CheckSensitivePath(wr.realPath); !blocked {
					candidates = append(candidates, grepCandidate{realPath: wr.realPath, displayPath: wr.prefix})
				}
			}
			continue
		}
		_ = filepath.WalkDir(wr.realPath, func(p string, d fs.DirEntry, walkErr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if walkErr != nil || p == wr.realPath {
				return nil
			}
			scanned++
			if scanned > maxGlobScannedEntries {
				return fs.SkipAll
			}
			if filesecurity.ShouldIgnoreWalkEntry(d.Name()) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if blocked, _ := filesecurity.CheckSensitivePath(p); blocked {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			targetPath := p
			if d.Type()&os.ModeSymlink != 0 {
				t, symErr := filepath.EvalSymlinks(p)
				if symErr != nil {
					return nil
				}
				if _, _, valErr := filesecurity.ValidateAuthorizedPath(realRoots, t); valErr != nil {
					return nil
				}
				st, stErr := os.Stat(t)
				if stErr != nil || st.IsDir() || st.Size() > maxGrepFileBytes {
					return nil
				}
				targetPath = t
			} else if d.IsDir() {
				return nil
			} else {
				fi, iErr := d.Info()
				if iErr != nil || fi.Size() > maxGrepFileBytes {
					return nil
				}
			}

			rel, relErr := filepath.Rel(wr.realPath, p)
			if relErr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			disp := wr.prefix + "/" + relSlash
			if globFilter != "" && !matchGlobPattern(globFilter, relSlash, disp) {
				return nil
			}
			candidates = append(candidates, grepCandidate{realPath: targetPath, displayPath: disp})
			return nil
		})
	}

	if ctx.Err() != nil {
		return fileErrResult(req, "canceled", ctT("ct.files.grep_canceled"))
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].displayPath < candidates[j].displayPath
	})

	// Bounded concurrent grep workers (4 workers max).
	jobCh := make(chan grepCandidate)
	var (
		mu      sync.Mutex
		matches []grepMatch
		wg      sync.WaitGroup
	)
	grepCtx, grepCancel := context.WithCancel(ctx)
	defer grepCancel()

	workerCount := maxGrepWorkers
	if len(candidates) < workerCount {
		workerCount = len(candidates)
	}
	if workerCount < 1 {
		workerCount = 1
	}

	for w := 0; w < workerCount; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for cand := range jobCh {
				if grepCtx.Err() != nil {
					continue
				}
				fileHits := grepSingleFile(cand, re, limit)
				if len(fileHits) == 0 {
					continue
				}
				mu.Lock()
				for _, h := range fileHits {
					if len(matches) >= limit {
						grepCancel()
						break
					}
					matches = append(matches, h)
				}
				mu.Unlock()
			}
		}()
	}

	for _, c := range candidates {
		if grepCtx.Err() != nil {
			break
		}
		select {
		case jobCh <- c:
		case <-grepCtx.Done():
		}
	}
	close(jobCh)
	wg.Wait()

	if ctx.Err() != nil {
		return fileErrResult(req, "canceled", ctT("ct.files.grep_canceled"))
	}

	sort.Slice(matches, func(i, j int) bool {
		if matches[i].displayPath != matches[j].displayPath {
			return matches[i].displayPath < matches[j].displayPath
		}
		return matches[i].lineNo < matches[j].lineNo
	})

	if len(matches) == 0 {
		return protocol.WSToolResultPayload{
			CallID:   req.CallID,
			ToolName: "file_grep",
			OK:       true,
			Summary:  ctT("ct.files.grep_none_summary"),
			Content:  ctT("ct.files.grep_none_content"),
		}
	}

	var sb strings.Builder
	for _, m := range matches {
		fmt.Fprintf(&sb, "%s:%d\n%s\n---\n", m.displayPath, m.lineNo, m.snippet)
	}
	out, _ := TruncateUTF83070(strings.TrimSpace(sb.String()), MaxLocalOutputRunes)
	return protocol.WSToolResultPayload{
		CallID:   req.CallID,
		ToolName: "file_grep",
		OK:       true,
		Summary:  ctPlural("ct.files.grep_found_one", "ct.files.grep_found_many", len(matches)),
		Content:  out,
	}
}

func grepSingleFile(cand grepCandidate, re *regexp.Regexp, maxPerFile int) []grepMatch {
	raw, _, err := readRegularFileBounded(cand.realPath, maxGrepFileBytes)
	if err != nil || len(raw) == 0 {
		return nil
	}
	sniff := raw
	if len(sniff) > 512 {
		sniff = sniff[:512]
	}
	if bytes.IndexByte(sniff, 0) >= 0 {
		return nil // skip binary file
	}

	norm := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	var hits []grepMatch
	for idx, line := range lines {
		if !re.MatchString(line) {
			continue
		}
		var ctxLines []string
		if idx > 0 {
			ctxLines = append(ctxLines, fmt.Sprintf("  L%d: %s", idx, trimGrepLine(lines[idx-1])))
		}
		ctxLines = append(ctxLines, fmt.Sprintf("> L%d: %s", idx+1, trimGrepLine(line)))
		if idx+1 < len(lines) {
			ctxLines = append(ctxLines, fmt.Sprintf("  L%d: %s", idx+2, trimGrepLine(lines[idx+1])))
		}
		hits = append(hits, grepMatch{
			displayPath: cand.displayPath,
			lineNo:      idx + 1,
			snippet:     strings.Join(ctxLines, "\n"),
		})
		if len(hits) >= maxPerFile {
			break
		}
	}
	return hits
}

func trimGrepLine(s string) string {
	r := []rune(s)
	if len(r) > 300 {
		return string(r[:300]) + "…"
	}
	return s
}

// --- file_read ---

func (e *Executor) execFileRead(ctx context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	dirs := buildAuthorizedDirs(cfg.AuthorizedDirs)
	if len(dirs) == 0 {
		return fileErrResult(req, "no_authorized_dirs", ctT("ct.files.read_no_auth_dirs"))
	}

	var args struct {
		Path      string `json:"path"`
		Offset    int    `json:"offset,omitempty"`
		Limit     int    `json:"limit,omitempty"`
		PageStart int    `json:"page_start,omitempty"`
		PageEnd   int    `json:"page_end,omitempty"`
	}
	if err := json.Unmarshal(req.Arguments, &args); err != nil {
		return fileErrResult(req, "invalid_arguments", ctTf("ct.files.read_invalid_args", err))
	}
	args.Path = strings.TrimSpace(args.Path)
	if args.Path == "" {
		return fileErrResult(req, "invalid_arguments", ctT("ct.files.read_missing_path"))
	}

	resolved, err := filesecurity.ResolveAndValidateFS(dirs, args.Path, filesecurity.ResolveOptions{AllowNonExistent: false})
	if err != nil {
		code, msg := mapFileSecurityError(err)
		return fileErrResult(req, code, msg)
	}
	if e.fileLocks != nil {
		unlock := e.fileLocks.Lock(resolved.RealPath)
		defer unlock()
	}

	raw, info, err := readRegularFileBounded(resolved.RealPath, localDocMaxBytes)
	if err != nil {
		if errors.Is(err, errLocalIsDir) {
			return fileErrResult(req, "is_directory", ctT("ct.files.read_is_dir"))
		}
		if errors.Is(err, errLocalNotRegular) {
			return fileErrResult(req, "invalid_file", ctT("ct.files.read_not_regular"))
		}
		if errors.Is(err, errLocalFileTooLarge) {
			return fileErrResult(req, "file_too_large", ctT("ct.files.read_too_large_20m"))
		}
		code, msg := mapFileSecurityError(err)
		return fileErrResult(req, code, msg)
	}

	ext := strings.ToLower(filepath.Ext(resolved.RealPath))

	// 1. Image branch (PNG/JPEG/WebP/GIF) -> pure Go scale width <= 1024px & encode JPEG for multimodal pipeline.
	if _, isImg := detectLocalImageMagic(raw); isImg {
		jpegBytes, w, h, imgErr := decodeAndResizeLocalImage(raw)
		if imgErr != nil {
			return fileErrResult(req, "image_decode_failed", imgErr.Error())
		}
		return protocol.WSToolResultPayload{
			CallID:        req.CallID,
			ToolName:      "file_read",
			OK:            true,
			Summary:       ctTf("ct.files.read_img_summary", resolved.DisplayPath, w, h),
			MediaType:     "image/jpeg",
			ImageBase64:   base64.StdEncoding.EncodeToString(jpegBytes),
			TargetRelPath: resolved.DisplayPath,
		}
	}

	// 2. PDF branch
	if bytes.HasPrefix(raw, magicPDF) || ext == ".pdf" {
		text, totalPages, truncated, pdfErr := extractPDFTextLocal(ctx, raw, args.PageStart, args.PageEnd)
		if pdfErr != nil {
			return fileErrResult(req, "pdf_parse_failed", pdfErr.Error())
		}
		if text == "" {
			text = ctT("ct.files.read_pdf_empty")
		}
		out, trunc2 := TruncateUTF83070(text, MaxLocalRawOutputRunes)
		return protocol.WSToolResultPayload{
			CallID:          req.CallID,
			ToolName:        "file_read",
			OK:              true,
			Summary:         ctTf("ct.files.read_pdf_summary", resolved.DisplayPath, totalPages),
			Content:         out,
			TargetRelPath:   resolved.DisplayPath,
			OutputTruncated: truncated || trunc2,
		}
	}

	// 3. DOCX branch
	if (bytes.HasPrefix(raw, magicZIP) && ext == ".docx") || ext == ".docx" {
		text, truncated, docxErr := extractDocxTextLocal(ctx, raw)
		if docxErr != nil {
			return fileErrResult(req, "docx_parse_failed", docxErr.Error())
		}
		if text == "" {
			text = ctT("ct.files.read_docx_empty")
		}
		out, trunc2 := TruncateUTF83070(text, MaxLocalRawOutputRunes)
		return protocol.WSToolResultPayload{
			CallID:          req.CallID,
			ToolName:        "file_read",
			OK:              true,
			Summary:         ctTf("ct.files.read_docx_summary", resolved.DisplayPath),
			Content:         out,
			TargetRelPath:   resolved.DisplayPath,
			OutputTruncated: truncated || trunc2,
		}
	}

	// 4. Text / code / structured file branch
	if int64(len(raw)) > maxTextReadBytes || info.Size() > maxTextReadBytes {
		return fileErrResult(req, "file_too_large", ctT("ct.files.read_text_too_large"))
	}
	sniff := raw
	if len(sniff) > textSniffBytes {
		sniff = sniff[:textSniffBytes]
	}
	if bytes.IndexByte(sniff, 0) >= 0 {
		return fileErrResult(req, "binary_file", ctT("ct.files.read_binary"))
	}

	offset := args.Offset
	if offset <= 0 {
		offset = 1
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 500
	}
	if limit > 2000 {
		limit = 2000
	}

	norm := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" && strings.HasSuffix(norm, "\n") {
		lines = lines[:len(lines)-1]
	}
	totalLines := len(lines)
	if totalLines == 0 {
		return protocol.WSToolResultPayload{
			CallID:        req.CallID,
			ToolName:      "file_read",
			OK:            true,
			Summary:       ctTf("ct.files.read_empty_summary", resolved.DisplayPath),
			Content:       ctT("ct.files.read_empty_content"),
			TargetRelPath: resolved.DisplayPath,
		}
	}

	startIdx := offset - 1
	if startIdx >= totalLines {
		return protocol.WSToolResultPayload{
			CallID:        req.CallID,
			ToolName:      "file_read",
			OK:            true,
			Summary:       ctTf("ct.files.read_lines_summary", resolved.DisplayPath, totalLines),
			Content:       ctTf("ct.files.read_offset_oob", offset, totalLines),
			TargetRelPath: resolved.DisplayPath,
		}
	}
	endIdx := startIdx + limit
	if endIdx > totalLines {
		endIdx = totalLines
	}

	var sb strings.Builder
	sb.WriteString(ctTf("ct.files.read_header", resolved.DisplayPath, startIdx+1, endIdx, totalLines))
	for i := startIdx; i < endIdx; i++ {
		fmt.Fprintf(&sb, "L%04d: %s\n", i+1, lines[i])
	}
	if endIdx < totalLines {
		sb.WriteString(ctTf("ct.files.read_more_lines", totalLines-endIdx, endIdx+1))
	}

	out, trunc := TruncateUTF83070(strings.TrimRight(sb.String(), "\n"), MaxLocalRawOutputRunes)
	return protocol.WSToolResultPayload{
		CallID:          req.CallID,
		ToolName:        "file_read",
		OK:              true,
		Summary:         ctTf("ct.files.read_range_summary", resolved.DisplayPath, startIdx+1, endIdx),
		Content:         out,
		TargetRelPath:   resolved.DisplayPath,
		OutputTruncated: trunc,
	}
}

// --- file_write & file_edit (dry_run_diff precheck + atomic commit) ---

func (e *Executor) execFileWrite(ctx context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	if ctx.Err() != nil {
		return fileErrResult(req, "canceled", ctT("ct.files.write_canceled"))
	}
	dirs := buildAuthorizedDirs(cfg.AuthorizedDirs)
	if len(dirs) == 0 {
		return fileErrResult(req, "no_authorized_dirs", ctT("ct.files.write_no_auth_dirs"))
	}
	if !cfg.AllowFileWrite {
		return fileErrResult(req, "disabled", ctT("ct.files.write_disabled"))
	}
	// Defense-in-depth (P1-1): in local tiered mode, unconditionally require a non-empty approval_id
	// on actual file commits (never trust remote WS frame permission_mode to bypass local tiered mode).
	// dry_run_diff is strictly read-only precheck before approval creation.
	if req.Mode != protocol.WSToolInvokeModeDryRunDiff &&
		cfg.PermissionMode.Normalize() == protocol.ClientPermissionTiered &&
		strings.TrimSpace(req.ApprovalID) == "" {
		return fileErrResult(req, "approval_required", ctT("ct.files.write_approval"))
	}

	var args struct {
		Path         string `json:"path"`
		Content      string `json:"content"`
		ExpectedHash string `json:"expected_hash,omitempty"`
	}
	if err := json.Unmarshal(req.Arguments, &args); err != nil {
		return fileErrResult(req, "invalid_arguments", ctTf("ct.files.write_invalid_args", err))
	}
	args.Path = strings.TrimSpace(args.Path)
	if args.Path == "" {
		return fileErrResult(req, "invalid_arguments", ctT("ct.files.write_missing_path"))
	}
	if len(args.Content) > maxFileWriteBytes {
		return fileErrResult(req, "content_too_large", ctT("ct.files.write_too_large"))
	}

	resolved, err := filesecurity.ResolveAndValidateFS(dirs, args.Path, filesecurity.ResolveOptions{AllowNonExistent: true})
	if err != nil {
		code, msg := mapFileSecurityError(err)
		return fileErrResult(req, code, msg)
	}
	if err := rejectEscapingSymlinkAncestors(resolved.RealPath, resolveRealAuthorizedRoots(dirs)); err != nil {
		code, msg := mapFileSecurityError(err)
		return fileErrResult(req, code, msg)
	}

	if e.fileLocks != nil {
		unlock := e.fileLocks.Lock(resolved.RealPath)
		defer unlock()
	}

	expectedHash := strings.TrimSpace(req.ExpectedHash)
	if expectedHash == "" {
		expectedHash = strings.TrimSpace(args.ExpectedHash)
	}

	const absentFileHashSentinel = "__absent__"

	var (
		opKind          = "create"
		existingContent string
		existingMode    os.FileMode = 0o644
		actualHash                  = absentFileHashSentinel
	)

	if st, statErr := os.Lstat(resolved.RealPath); statErr == nil {
		if st.IsDir() {
			return fileErrResult(req, "is_directory", ctT("ct.files.write_is_dir"))
		}
		if st.Mode()&os.ModeSymlink != 0 {
			// Verify symlink target is strictly inside authorized roots & not sensitive.
			if _, vErr := filesecurity.ResolveAndValidateFS(dirs, resolved.RealPath, filesecurity.ResolveOptions{}); vErr != nil {
				code, msg := mapFileSecurityError(vErr)
				return fileErrResult(req, code, msg)
			}
		}
		rawOld, _, rErr := readRegularFileBounded(resolved.RealPath, maxTextReadBytes)
		if rErr != nil {
			if errors.Is(rErr, errLocalFileTooLarge) {
				return fileErrResult(req, "file_too_large", ctT("ct.files.write_existing_large"))
			}
			if errors.Is(rErr, errLocalNotRegular) {
				return fileErrResult(req, "invalid_file", ctT("ct.files.write_not_regular"))
			}
			return fileErrResult(req, "io_error", sanitizeFSError(ctT("ct.fs.action_read_existing"), rErr))
		}
		actualHash = sha256HexBytes(rawOld)
		existingContent = string(rawOld)
		existingMode = st.Mode().Perm()
		if existingMode == 0 {
			existingMode = 0o644
		}
		opKind = "overwrite"
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fileErrResult(req, "io_error", sanitizeFSError(ctT("ct.fs.action_check_target"), statErr))
	}

	if expectedHash != "" && actualHash != expectedHash {
		return fileErrResult(req, "hash_mismatch", ctT("ct.files.write_hash_mismatch"))
	}

	diff := ComputeUnifiedDiff(resolved.DisplayPath, existingContent, args.Content)
	uiMeta := map[string]any{
		"operation_kind":   opKind,
		"target_rel_path":  resolved.DisplayPath,
		"lines_added":      diff.LinesAdded,
		"lines_removed":    diff.LinesRemoved,
		"diff_total_lines": diff.DiffTotalLines,
		"expected_hash":    actualHash,
		"reveal_path":      resolved.DisplayPath,
	}

	if req.Mode == protocol.WSToolInvokeModeDryRunDiff {
		return protocol.WSToolResultPayload{
			CallID:         req.CallID,
			ApprovalID:     req.ApprovalID,
			ToolName:       "file_write",
			OK:             true,
			OperationKind:  opKind,
			TargetRelPath:  resolved.DisplayPath,
			LinesAdded:     diff.LinesAdded,
			LinesRemoved:   diff.LinesRemoved,
			DiffTotalLines: diff.DiffTotalLines,
			DiffPreview:    diff.DiffPreview,
			ExpectedHash:   actualHash,
			RevealPath:     resolved.DisplayPath,
			UIMeta:         uiMeta,
			Summary:        ctTf("ct.files.dry_run_summary", resolved.DisplayPath, diff.LinesAdded, diff.LinesRemoved),
		}
	}

	// Commit: create parent directories inside authorized root, re-verify TOCTOU, then atomic write in same dir.
	if err := os.MkdirAll(filepath.Dir(resolved.RealPath), 0o755); err != nil {
		return fileErrResult(req, "io_error", sanitizeFSError(ctT("ct.fs.action_mkdir"), err))
	}
	reResolved, err := filesecurity.ResolveAndValidateFS(dirs, args.Path, filesecurity.ResolveOptions{AllowNonExistent: true})
	if err != nil {
		code, msg := mapFileSecurityError(err)
		return fileErrResult(req, code, msg)
	}
	if err := atomicWriteFileInDir(reResolved.RealPath, []byte(args.Content), existingMode, dirs); err != nil {
		code, msg := mapFileSecurityError(err)
		return fileErrResult(req, code, msg)
	}

	summary := ctTf("ct.files.write_created_summary", reResolved.DisplayPath)
	if opKind == "overwrite" {
		summary = ctTf("ct.files.write_overwrote_summary", reResolved.DisplayPath)
	}
	uiMeta["target_rel_path"] = reResolved.DisplayPath
	uiMeta["reveal_path"] = reResolved.DisplayPath
	return protocol.WSToolResultPayload{
		CallID:         req.CallID,
		ApprovalID:     req.ApprovalID,
		ToolName:       "file_write",
		OK:             true,
		OperationKind:  opKind,
		TargetRelPath:  reResolved.DisplayPath,
		LinesAdded:     diff.LinesAdded,
		LinesRemoved:   diff.LinesRemoved,
		DiffTotalLines: diff.DiffTotalLines,
		DiffPreview:    diff.DiffPreview,
		RevealPath:     reResolved.DisplayPath,
		UIMeta:         uiMeta,
		Summary:        summary,
	}
}

func (e *Executor) execFileEdit(ctx context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	if ctx.Err() != nil {
		return fileErrResult(req, "canceled", ctT("ct.files.edit_canceled"))
	}
	dirs := buildAuthorizedDirs(cfg.AuthorizedDirs)
	if len(dirs) == 0 {
		return fileErrResult(req, "no_authorized_dirs", ctT("ct.files.edit_no_auth_dirs"))
	}
	if !cfg.AllowFileWrite {
		return fileErrResult(req, "disabled", ctT("ct.files.write_disabled"))
	}
	// Defense-in-depth (P1-1): in local tiered mode, unconditionally require a non-empty approval_id
	// on actual file commits (never trust remote WS frame permission_mode to bypass local tiered mode).
	// dry_run_diff is strictly read-only precheck before approval creation.
	if req.Mode != protocol.WSToolInvokeModeDryRunDiff &&
		cfg.PermissionMode.Normalize() == protocol.ClientPermissionTiered &&
		strings.TrimSpace(req.ApprovalID) == "" {
		return fileErrResult(req, "approval_required", ctT("ct.files.edit_approval"))
	}

	var args struct {
		Path         string `json:"path"`
		OldText      string `json:"old_text"`
		NewText      string `json:"new_text"`
		ExpectedHash string `json:"expected_hash,omitempty"`
	}
	if err := json.Unmarshal(req.Arguments, &args); err != nil {
		return fileErrResult(req, "invalid_arguments", ctTf("ct.files.edit_invalid_args", err))
	}
	args.Path = strings.TrimSpace(args.Path)
	if args.Path == "" {
		return fileErrResult(req, "invalid_arguments", ctT("ct.files.edit_missing_path"))
	}
	if args.OldText == "" {
		return fileErrResult(req, "invalid_arguments", ctT("ct.files.edit_empty_old"))
	}
	if args.OldText == args.NewText {
		return fileErrResult(req, "invalid_arguments", ctT("ct.files.edit_identical"))
	}
	if len(args.NewText) > maxFileWriteBytes {
		return fileErrResult(req, "content_too_large", ctT("ct.files.edit_repl_too_large"))
	}

	resolved, err := filesecurity.ResolveAndValidateFS(dirs, args.Path, filesecurity.ResolveOptions{AllowNonExistent: false})
	if err != nil {
		code, msg := mapFileSecurityError(err)
		return fileErrResult(req, code, msg)
	}
	if e.fileLocks != nil {
		unlock := e.fileLocks.Lock(resolved.RealPath)
		defer unlock()
	}
	rawOld, st, err := readRegularFileBounded(resolved.RealPath, maxFileWriteBytes)
	if err != nil {
		if errors.Is(err, errLocalIsDir) {
			return fileErrResult(req, "is_directory", ctT("ct.files.edit_is_dir"))
		}
		if errors.Is(err, errLocalNotRegular) {
			return fileErrResult(req, "invalid_file", ctT("ct.files.edit_not_regular"))
		}
		if errors.Is(err, errLocalFileTooLarge) {
			return fileErrResult(req, "file_too_large", ctT("ct.files.edit_file_too_large"))
		}
		code, msg := mapFileSecurityError(err)
		return fileErrResult(req, code, msg)
	}
	sniff := rawOld
	if len(sniff) > textSniffBytes {
		sniff = sniff[:textSniffBytes]
	}
	if bytes.IndexByte(sniff, 0) >= 0 {
		return fileErrResult(req, "binary_file", ctT("ct.files.edit_binary"))
	}

	actualHash := sha256HexBytes(rawOld)
	expectedHash := strings.TrimSpace(req.ExpectedHash)
	if expectedHash == "" {
		expectedHash = strings.TrimSpace(args.ExpectedHash)
	}
	if expectedHash != "" && actualHash != expectedHash {
		return fileErrResult(req, "hash_mismatch", ctT("ct.files.edit_hash_mismatch"))
	}

	oldContent := string(rawOld)
	newContent, matchErrCode, matchErrMsg := matchAndReplaceFileEdit(oldContent, args.OldText, args.NewText)
	if matchErrCode != "" {
		return fileErrResult(req, matchErrCode, matchErrMsg)
	}
	if len(newContent) > maxFileWriteBytes {
		return fileErrResult(req, "content_too_large", ctT("ct.files.edit_result_too_large"))
	}

	diff := ComputeUnifiedDiff(resolved.DisplayPath, oldContent, newContent)
	uiMeta := map[string]any{
		"operation_kind":   "edit",
		"target_rel_path":  resolved.DisplayPath,
		"lines_added":      diff.LinesAdded,
		"lines_removed":    diff.LinesRemoved,
		"diff_total_lines": diff.DiffTotalLines,
		"expected_hash":    actualHash,
		"reveal_path":      resolved.DisplayPath,
	}

	if req.Mode == protocol.WSToolInvokeModeDryRunDiff {
		return protocol.WSToolResultPayload{
			CallID:         req.CallID,
			ApprovalID:     req.ApprovalID,
			ToolName:       "file_edit",
			OK:             true,
			OperationKind:  "edit",
			TargetRelPath:  resolved.DisplayPath,
			LinesAdded:     diff.LinesAdded,
			LinesRemoved:   diff.LinesRemoved,
			DiffTotalLines: diff.DiffTotalLines,
			DiffPreview:    diff.DiffPreview,
			ExpectedHash:   actualHash,
			RevealPath:     resolved.DisplayPath,
			UIMeta:         uiMeta,
			Summary:        ctTf("ct.files.dry_run_summary", resolved.DisplayPath, diff.LinesAdded, diff.LinesRemoved),
		}
	}

	reResolved, err := filesecurity.ResolveAndValidateFS(dirs, args.Path, filesecurity.ResolveOptions{AllowNonExistent: false})
	if err != nil {
		code, msg := mapFileSecurityError(err)
		return fileErrResult(req, code, msg)
	}
	existingMode := st.Mode().Perm()
	if existingMode == 0 {
		existingMode = 0o644
	}
	if err := atomicWriteFileInDir(reResolved.RealPath, []byte(newContent), existingMode, dirs); err != nil {
		code, msg := mapFileSecurityError(err)
		return fileErrResult(req, code, msg)
	}

	uiMeta["target_rel_path"] = reResolved.DisplayPath
	uiMeta["reveal_path"] = reResolved.DisplayPath
	return protocol.WSToolResultPayload{
		CallID:         req.CallID,
		ApprovalID:     req.ApprovalID,
		ToolName:       "file_edit",
		OK:             true,
		OperationKind:  "edit",
		TargetRelPath:  reResolved.DisplayPath,
		LinesAdded:     diff.LinesAdded,
		LinesRemoved:   diff.LinesRemoved,
		DiffTotalLines: diff.DiffTotalLines,
		DiffPreview:    diff.DiffPreview,
		RevealPath:     reResolved.DisplayPath,
		UIMeta:         uiMeta,
		Summary:        ctTf("ct.files.edit_summary", reResolved.DisplayPath),
	}
}

// rejectEscapingSymlinkAncestors inspects targetPath and every existing parent component
// inside realRoots to reject dangling or escaping symlinks before MkdirAll or write.
func rejectEscapingSymlinkAncestors(targetPath string, realRoots []string) error {
	cur := filepath.Clean(targetPath)
	for {
		if lst, err := os.Lstat(cur); err == nil && lst.Mode()&os.ModeSymlink != 0 {
			realLink, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return filesecurity.ErrPathOutsideAuthorizedDirs
			}
			if _, _, vErr := filesecurity.ValidateAuthorizedPath(realRoots, realLink); vErr != nil {
				return vErr
			}
		}
		// Stop once we reach one of the verified authorized roots.
		isRoot := false
		for _, r := range realRoots {
			if cur == r {
				isRoot = true
				break
			}
		}
		if isRoot {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

// atomicWriteFileInDir writes data to a temporary file inside targetPath's own authorized directory
// (never /tmp), syncs it, re-checks TOCTOU symlink containment, and atomically renames it into place.
func atomicWriteFileInDir(targetPath string, data []byte, perm os.FileMode, dirs []filesecurity.AuthorizedDir) error {
	dir := filepath.Dir(targetPath)
	realRoots := resolveRealAuthorizedRoots(dirs)
	if _, _, err := filesecurity.ValidateAuthorizedPath(realRoots, targetPath); err != nil {
		return err
	}
	if err := rejectEscapingSymlinkAncestors(targetPath, realRoots); err != nil {
		return err
	}

	// Mitigate TOCTOU: reject replacing an escaping symlink right before write/rename.
	if lst, err := os.Lstat(targetPath); err == nil && lst.Mode()&os.ModeSymlink != 0 {
		realLink, evalErr := filepath.EvalSymlinks(targetPath)
		if evalErr != nil {
			return filesecurity.ErrPathOutsideAuthorizedDirs
		}
		if _, _, vErr := filesecurity.ValidateAuthorizedPath(realRoots, realLink); vErr != nil {
			return vErr
		}
	}

	tmpFile, err := os.CreateTemp(dir, ".fairy-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if perm != 0 {
		_ = os.Chmod(tmpPath, perm)
	}

	// Final pre-rename TOCTOU check on target path and all ancestor directories.
	if err := rejectEscapingSymlinkAncestors(targetPath, realRoots); err != nil {
		return err
	}
	if lst, err := os.Lstat(targetPath); err == nil && lst.Mode()&os.ModeSymlink != 0 {
		realLink, evalErr := filepath.EvalSymlinks(targetPath)
		if evalErr != nil {
			return filesecurity.ErrPathOutsideAuthorizedDirs
		}
		if _, _, vErr := filesecurity.ValidateAuthorizedPath(realRoots, realLink); vErr != nil {
			return vErr
		}
	}

	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

var (
	errLocalIsDir        = errors.New("is_directory")
	errLocalNotRegular   = errors.New("not_regular_file")
	errLocalFileTooLarge = errors.New("file_too_large")
)

func readRegularFileBounded(filePath string, maxBytes int64) ([]byte, os.FileInfo, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if st.IsDir() {
		return nil, st, errLocalIsDir
	}
	if !st.Mode().IsRegular() {
		return nil, st, errLocalNotRegular
	}
	if maxBytes > 0 && st.Size() > maxBytes {
		return nil, st, errLocalFileTooLarge
	}
	if maxBytes <= 0 {
		data, rErr := io.ReadAll(f)
		return data, st, rErr
	}
	data, rErr := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if rErr != nil {
		return nil, st, rErr
	}
	if int64(len(data)) > maxBytes {
		return nil, st, errLocalFileTooLarge
	}
	return data, st, nil
}

func sha256HexBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fileErrResult(req protocol.WSToolInvokePayload, code, msg string) protocol.WSToolResultPayload {
	return protocol.WSToolResultPayload{
		CallID:       req.CallID,
		ApprovalID:   req.ApprovalID,
		ToolName:     req.ToolName,
		OK:           false,
		ErrorCode:    code,
		ErrorMessage: msg,
	}
}

// matchGlobPattern supports standard globbing plus "**" multi-segment matching.
func matchGlobPattern(pattern, relSlash, displayPath string) bool {
	pat := strings.TrimSpace(strings.ReplaceAll(pattern, `\`, "/"))
	if pat == "" || pat == "*" || pat == "**" || pat == "**/*" {
		return true
	}
	// If pattern has no slash, match against basename as well as relative path.
	if !strings.Contains(pat, "/") {
		if ok, _ := path.Match(pat, path.Base(relSlash)); ok {
			return true
		}
	}
	if matchDoublestar(pat, relSlash) || matchDoublestar(pat, displayPath) {
		return true
	}
	return false
}

func matchDoublestar(pattern, target string) bool {
	rawPat := strings.Split(strings.Trim(pattern, "/"), "/")
	patSegs := make([]string, 0, len(rawPat))
	for _, seg := range rawPat {
		if seg == "**" && len(patSegs) > 0 && patSegs[len(patSegs)-1] == "**" {
			continue
		}
		patSegs = append(patSegs, seg)
	}
	tgtSegs := strings.Split(strings.Trim(target, "/"), "/")
	return matchSegsDP(patSegs, tgtSegs)
}

func matchSegsDP(pat, tgt []string) bool {
	pLen := len(pat)
	tLen := len(tgt)
	// dp[j] tracks whether pat[:i] matches tgt[:j].
	prev := make([]bool, tLen+1)
	curr := make([]bool, tLen+1)
	prev[0] = true

	for i := 1; i <= pLen; i++ {
		for j := range curr {
			curr[j] = false
		}
		p := pat[i-1]
		if p == "**" {
			matched := false
			for j := 0; j <= tLen; j++ {
				if prev[j] {
					matched = true
				}
				curr[j] = matched
			}
		} else {
			for j := 1; j <= tLen; j++ {
				if prev[j-1] {
					if ok, err := path.Match(p, tgt[j-1]); err == nil && ok {
						curr[j] = true
					}
				}
			}
		}
		prev, curr = curr, prev
	}
	return prev[tLen]
}
