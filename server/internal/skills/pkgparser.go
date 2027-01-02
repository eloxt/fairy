package skills

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// ParsedPackage is the normalized, fully validated output of importing a .zip, .skill, or SKILL.md.
type ParsedPackage struct {
	Slug        string
	Name        string
	Description string
	Content     string
	Meta        protocol.SkillFrontmatterMeta
	Files       []store.SkillFile
	Assets      []store.SkillAsset
}

type rawZipEntry struct {
	Path string
	Data []byte
}

// ParsePackage parses and validates an uploaded .zip, .skill, or standalone .md / SKILL.md file.
func ParsePackage(filename string, raw []byte) (ParsedPackage, error) {
	if len(raw) == 0 {
		return ParsedPackage{}, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillMissingEntrypoint, "uploaded skill package is empty")
	}
	if len(raw) > protocol.SkillMaxPackageBytes {
		return ParsedPackage{}, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrSkillPackageTooLarge, "skill package exceeds 20 MiB limit")
	}

	lowerName := strings.ToLower(strings.TrimSpace(filename))
	isZipMagic := len(raw) >= 4 && binary.LittleEndian.Uint32(raw[:4]) == 0x04034b50
	isEmptyZipMagic := len(raw) >= 4 && binary.LittleEndian.Uint32(raw[:4]) == 0x06054b50

	if !isZipMagic && !isEmptyZipMagic && (strings.HasSuffix(lowerName, ".md") || strings.HasSuffix(lowerName, ".markdown")) {
		return parseStandaloneMarkdown(filename, raw)
	}
	if !isZipMagic && !isEmptyZipMagic && !strings.HasSuffix(lowerName, ".zip") && !strings.HasSuffix(lowerName, ".skill") {
		// Allow plain UTF-8 SKILL.md without extension if it looks like UTF-8 text.
		if utf8.Valid(raw) && bytes.IndexByte(raw, 0) < 0 {
			return parseStandaloneMarkdown(filename, raw)
		}
		return ParsedPackage{}, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "unsupported skill package format; expected SKILL.md, .zip, or .skill")
	}

	return parseZipPackage(filename, raw)
}

func parseStandaloneMarkdown(filename string, raw []byte) (ParsedPackage, error) {
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return ParsedPackage{}, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillContentInvalid, "SKILL.md must be valid UTF-8 text without NUL bytes")
	}
	parsed, err := ParseSkillMarkdown(string(raw), filename)
	if err != nil {
		return ParsedPackage{}, err
	}
	slug, err := resolveParsedSlug(parsed, "", filename)
	if err != nil {
		return ParsedPackage{}, err
	}
	meta := parsed.Meta
	meta.AdaptationHints = DetectAdaptationHints(parsed.Content, nil)

	if err := ValidateSkillDraft(parsed.Name, slug, parsed.Description, parsed.Content, meta, nil, nil); err != nil {
		return ParsedPackage{}, err
	}
	return ParsedPackage{
		Slug:        slug,
		Name:        strings.TrimSpace(parsed.Name),
		Description: strings.TrimSpace(parsed.Description),
		Content:     strings.TrimSpace(parsed.Content),
		Meta:        meta,
		Files:       nil,
		Assets:      nil,
	}, nil
}

func parseZipPackage(filename string, raw []byte) (ParsedPackage, error) {
	rawEntries, err := extractSafeZipEntries(raw)
	if err != nil {
		return ParsedPackage{}, err
	}

	entries, rootDir := unwrapSingleTopDirectory(rawEntries)
	skillIdx := -1
	for i, e := range entries {
		if strings.EqualFold(e.Path, "SKILL.md") {
			if skillIdx >= 0 {
				return ParsedPackage{}, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "archive contains duplicate SKILL.md entries")
			}
			skillIdx = i
		}
	}
	if skillIdx < 0 {
		return ParsedPackage{}, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillMissingEntrypoint, "skill archive must contain SKILL.md at the package root")
	}

	skillBytes := entries[skillIdx].Data
	if !utf8.Valid(skillBytes) || bytes.IndexByte(skillBytes, 0) >= 0 {
		return ParsedPackage{}, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillContentInvalid, "SKILL.md must be valid UTF-8 text without NUL bytes")
	}

	fallbackName := rootDir
	if fallbackName == "" {
		fallbackName = filename
	}
	parsedMD, err := ParseSkillMarkdown(string(skillBytes), fallbackName)
	if err != nil {
		return ParsedPackage{}, err
	}

	files := make([]store.SkillFile, 0)
	assets := make([]store.SkillAsset, 0)

	for i, e := range entries {
		if i == skillIdx {
			continue
		}
		if IsExecutableMagicOrExt(e.Path, e.Data) {
			return ParsedPackage{}, httpx.NewError(
				http.StatusBadRequest,
				protocol.ErrSkillExecutableForbidden,
				fmt.Sprintf("executable binary %q is forbidden in skill packages", e.Path),
			)
		}

		ext := strings.ToLower(path.Ext(e.Path))
		_, isForceBinary := forceBinaryExts[ext]
		isValidUTF8Text := utf8.Valid(e.Data) && bytes.IndexByte(e.Data, 0) < 0
		isUnderAssets := strings.HasPrefix(strings.ToLower(e.Path), "assets/")

		if !isUnderAssets {
			// Per PRD §2.1: all companion files outside assets/* must be pure UTF-8 text (stored in files_json).
			if isForceBinary || !isValidUTF8Text {
				return ParsedPackage{}, httpx.NewError(
					http.StatusBadRequest,
					protocol.ErrSkillCompanionFileInvalid,
					fmt.Sprintf("companion file %q outside assets/ must be valid UTF-8 text (place binary templates under assets/)", e.Path),
				)
			}
			normalizedText := NormalizeTextNewlines(string(e.Data))
			if len(normalizedText) > protocol.SkillMaxCompanionFileBytes || utf8.RuneCountInString(normalizedText) > protocol.SkillMaxCompanionFileRunes {
				return ParsedPackage{}, httpx.NewError(
					http.StatusBadRequest,
					protocol.ErrSkillCompanionFileInvalid,
					fmt.Sprintf("companion text file %q exceeds 256 KiB / 60,000 characters limit", e.Path),
				)
			}
			files = append(files, store.SkillFile{
				FilePath:  e.Path,
				Content:   normalizedText,
				SizeBytes: len(normalizedText),
			})
			continue
		}

		// Under assets/*: explicit binary templates (or non-UTF-8 files, e.g. legacy-encoded .csv)
		// route to skill_assets; valid UTF-8 non-force-binary text files (including UTF-8 .csv) route to files_json.
		if !isForceBinary && isValidUTF8Text {
			normalizedText := NormalizeTextNewlines(string(e.Data))
			if len(normalizedText) > protocol.SkillMaxCompanionFileBytes || utf8.RuneCountInString(normalizedText) > protocol.SkillMaxCompanionFileRunes {
				return ParsedPackage{}, httpx.NewError(
					http.StatusBadRequest,
					protocol.ErrSkillCompanionFileInvalid,
					fmt.Sprintf("companion text file %q exceeds 256 KiB / 60,000 characters limit", e.Path),
				)
			}
			files = append(files, store.SkillFile{
				FilePath:  e.Path,
				Content:   normalizedText,
				SizeBytes: len(normalizedText),
			})
		} else {
			mime, shaHex, err := ValidateBinaryAsset(e.Path, e.Data)
			if err != nil {
				return ParsedPackage{}, err
			}
			assets = append(assets, store.SkillAsset{
				Path:      e.Path,
				Filename:  path.Base(e.Path),
				MIMEType:  mime,
				SizeBytes: len(e.Data),
				SHA256:    shaHex,
				Data:      append([]byte(nil), e.Data...),
			})
		}
	}

	sort.Slice(files, func(i, j int) bool { return files[i].FilePath < files[j].FilePath })
	sort.Slice(assets, func(i, j int) bool { return assets[i].Path < assets[j].Path })

	slug, err := resolveParsedSlug(parsedMD, rootDir, filename)
	if err != nil {
		return ParsedPackage{}, err
	}
	meta := parsedMD.Meta
	meta.AdaptationHints = DetectAdaptationHints(parsedMD.Content, files)

	if err := ValidateSkillDraft(parsedMD.Name, slug, parsedMD.Description, parsedMD.Content, meta, files, assets); err != nil {
		return ParsedPackage{}, err
	}

	return ParsedPackage{
		Slug:        slug,
		Name:        strings.TrimSpace(parsedMD.Name),
		Description: strings.TrimSpace(parsedMD.Description),
		Content:     strings.TrimSpace(parsedMD.Content),
		Meta:        meta,
		Files:       files,
		Assets:      assets,
	}, nil
}

func resolveParsedSlug(parsed ParsedMarkdown, rootDir, filename string) (string, error) {
	if strings.TrimSpace(parsed.Slug) != "" {
		return ValidateExplicitSlug(parsed.Slug)
	}
	if strings.TrimSpace(rootDir) != "" {
		if s := NormalizeSlug(rootDir); s != "" {
			return s, nil
		}
	}
	if strings.TrimSpace(parsed.Name) != "" {
		return NormalizeSlug(parsed.Name), nil
	}
	stem := strings.TrimSuffix(path.Base(strings.ReplaceAll(filename, "\\", "/")), path.Ext(filename))
	return NormalizeSlug(stem), nil
}

func findEOCDOffset(buf []byte) int {
	if len(buf) < 22 {
		return -1
	}
	minOffset := len(buf) - 65557
	if minOffset < 0 {
		minOffset = 0
	}
	for off := len(buf) - 22; off >= minOffset; off-- {
		if binary.LittleEndian.Uint32(buf[off:off+4]) == 0x06054b50 {
			commentLen := int(binary.LittleEndian.Uint16(buf[off+20 : off+22]))
			if off+22+commentLen == len(buf) {
				return off
			}
		}
	}
	for off := len(buf) - 22; off >= minOffset; off-- {
		if binary.LittleEndian.Uint32(buf[off:off+4]) == 0x06054b50 {
			return off
		}
	}
	return -1
}

// AuditSkillZipArchive performs the shared hardened Central Directory pre-check and streaming
// decompression audit for chat-uploaded .zip / .skill archives (reused by attachment.parseSkillArchiveAttachment).
// It enforces identical security guardrails to ParsePackage (ZIP64/encryption/symlink/special-node/
// traversal/colon/control-char/case-collision/200-entry/35-MiB streaming cap without office compression-ratio
// false positives) and verifies that a root (or single-top-dir wrapped) SKILL.md entrypoint exists.
func AuditSkillZipArchive(ctx context.Context, archive []byte) error {
	if len(archive) == 0 {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillMissingEntrypoint, "uploaded skill package is empty")
	}
	if len(archive) > protocol.SkillMaxPackageBytes {
		return httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrSkillPackageTooLarge, "skill package exceeds 20 MiB limit")
	}
	rawEntries, err := extractSafeZipEntriesWithContext(ctx, archive)
	if err != nil {
		return err
	}
	entries, _ := unwrapSingleTopDirectory(rawEntries)
	skillCount := 0
	for _, e := range entries {
		if strings.EqualFold(e.Path, "SKILL.md") {
			skillCount++
		}
	}
	if skillCount == 0 {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillMissingEntrypoint, "skill archive must contain SKILL.md at the package root")
	}
	if skillCount > 1 {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "archive contains duplicate SKILL.md entries")
	}
	return nil
}

// validateRawZipEntryPath guards EVERY central-directory entry (including directory and noise entries)
// against path traversal, drive colons, backslashes, leading slashes, and control characters
// BEFORE skipping directories or stripping OS/build noise.
func validateRawZipEntryPath(raw string) error {
	if raw == "" {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "empty ZIP entry path")
	}
	if strings.ContainsAny(raw, "\\:") {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, fmt.Sprintf("unsafe ZIP entry path %q: backslashes and colons are forbidden", raw))
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, fmt.Sprintf("unsafe ZIP entry path %q: control characters are forbidden", raw))
		}
	}
	if strings.HasPrefix(raw, "/") {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, fmt.Sprintf("unsafe ZIP entry path %q: leading slash is forbidden", raw))
	}
	trimmed := raw
	for strings.HasPrefix(trimmed, "./") {
		trimmed = strings.TrimPrefix(trimmed, "./")
	}
	trimmed = strings.TrimSuffix(trimmed, "/")
	if trimmed == "" {
		// Allow bare "./" root directory entry if present, otherwise reject.
		if strings.Trim(raw, "./") == "" && raw != "." && raw != ".." {
			return nil
		}
		return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, fmt.Sprintf("unsafe ZIP entry path %q", raw))
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, fmt.Sprintf("unsafe ZIP entry path %q: disallowed path segment", raw))
		}
	}
	return nil
}

// extractSafeZipEntries reads and validates the ZIP Central Directory directly, enforcing:
// - non-ZIP64, non-encrypted entries only
// - <= 200 total central directory entries
// - zero symlinks or Unix device/FIFO/socket nodes
// - strict unsafe path pre-check on ALL entries (including directory & noise entries)
// - noise directory/file stripping (__MACOSX, .DS_Store, .git, node_modules, __pycache__, .venv, etc.)
// - strict POSIX relative path guard (no .., \, :, leading /, control chars, depth <= 5, len <= 180)
// - case-insensitive duplicate/collision path rejection
// - streaming total uncompressed byte cap <= 35 MiB (zip-bomb defense)
func extractSafeZipEntries(archive []byte) ([]rawZipEntry, error) {
	return extractSafeZipEntriesWithContext(context.Background(), archive)
}

func extractSafeZipEntriesWithContext(ctx context.Context, archive []byte) ([]rawZipEntry, error) {
	if len(archive) < 22 {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "invalid or truncated ZIP archive")
	}
	eocd := findEOCDOffset(archive)
	if eocd < 0 {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "missing ZIP end-of-central-directory record")
	}

	// Reject ZIP64 End of Central Directory Locator right before EOCD.
	if eocd >= 20 && binary.LittleEndian.Uint32(archive[eocd-20:eocd-16]) == 0x07064b50 {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "ZIP64 archives are not supported")
	}

	totalEntries := int(binary.LittleEndian.Uint16(archive[eocd+10 : eocd+12]))
	cdSize := int(binary.LittleEndian.Uint32(archive[eocd+12 : eocd+16]))
	cdOffset := int(binary.LittleEndian.Uint32(archive[eocd+16 : eocd+20]))

	if totalEntries == 0xFFFF || uint32(cdSize) == 0xFFFFFFFF || uint32(cdOffset) == 0xFFFFFFFF {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "ZIP64 archives are not supported")
	}
	if totalEntries > protocol.SkillMaxZipEntries {
		return nil, httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrSkillTooManyEntries,
			fmt.Sprintf("ZIP archive contains %d entries, exceeding limit of %d", totalEntries, protocol.SkillMaxZipEntries),
		)
	}
	if cdOffset < 0 || cdSize < 0 || cdOffset+cdSize > eocd || cdOffset > len(archive) {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "corrupt ZIP central directory bounds")
	}

	entries := make([]rawZipEntry, 0, totalEntries)
	seenLower := make(map[string]string, totalEntries)
	var totalUncompressed int64
	ptr := cdOffset
	cdEnd := cdOffset + cdSize

	for i := 0; i < totalEntries; i++ {
		if ctx != nil && ctx.Err() != nil {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "ZIP security audit timed out")
		}
		if ptr+46 > cdEnd || ptr+46 > len(archive) {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "truncated ZIP central directory entry")
		}
		if binary.LittleEndian.Uint32(archive[ptr:ptr+4]) != 0x02014b50 {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "corrupt ZIP central directory signature")
		}

		flags := binary.LittleEndian.Uint16(archive[ptr+8 : ptr+10])
		method := binary.LittleEndian.Uint16(archive[ptr+10 : ptr+12])
		compSize := binary.LittleEndian.Uint32(archive[ptr+20 : ptr+24])
		uncompSize := binary.LittleEndian.Uint32(archive[ptr+24 : ptr+28])
		nameLen := int(binary.LittleEndian.Uint16(archive[ptr+28 : ptr+30]))
		extraLen := int(binary.LittleEndian.Uint16(archive[ptr+30 : ptr+32]))
		commentLen := int(binary.LittleEndian.Uint16(archive[ptr+32 : ptr+34]))
		extAttr := binary.LittleEndian.Uint32(archive[ptr+38 : ptr+42])
		localOffset := binary.LittleEndian.Uint32(archive[ptr+42 : ptr+46])

		if flags&0x0001 != 0 {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "encrypted ZIP entries are not supported")
		}
		if compSize == 0xFFFFFFFF || uncompSize == 0xFFFFFFFF || localOffset == 0xFFFFFFFF {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "ZIP64 entries are not supported")
		}

		nextPtr := ptr + 46 + nameLen + extraLen + commentLen
		if nextPtr > cdEnd || nextPtr > len(archive) {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "truncated ZIP central directory metadata")
		}
		rawName := string(archive[ptr+46 : ptr+46+nameLen])
		ptr = nextPtr

		// Check Unix file mode in upper 16 bits of external attributes.
		unixMode := (extAttr >> 16) & 0xF000
		switch unixMode {
		case 0xA000: // symlink
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, fmt.Sprintf("symbolic links are forbidden in skill archives (%q)", rawName))
		case 0x1000, 0x2000, 0x6000, 0xC000: // FIFO, char dev, block dev, socket
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, fmt.Sprintf("special filesystem entries are forbidden (%q)", rawName))
		}

		// Pre-validate EVERY entry path (including directories and noise like ../../.DS_Store)
		// before skipping directories or stripping OS/build noise.
		if err := validateRawZipEntryPath(rawName); err != nil {
			return nil, err
		}

		// Skip explicit directory entries.
		if strings.HasSuffix(rawName, "/") || (unixMode == 0x4000 && uncompSize == 0) {
			continue
		}

		// Strip well-known OS/build noise after unsafe path guard (e.g. __MACOSX/._SKILL.md).
		if isArchiveNoisePath(rawName) {
			continue
		}

		cleanPath, err := ValidateRelativePath(rawName, protocol.ErrSkillUnsafeArchiveEntry)
		if err != nil {
			return nil, err
		}
		if isArchiveNoisePath(cleanPath) {
			continue
		}

		lowerPath := strings.ToLower(cleanPath)
		if prev, dup := seenLower[lowerPath]; dup {
			return nil, httpx.NewError(
				http.StatusBadRequest,
				protocol.ErrSkillUnsafeArchiveEntry,
				fmt.Sprintf("archive contains case-colliding entries %q and %q", prev, cleanPath),
			)
		}
		seenLower[lowerPath] = cleanPath

		// Declared header check (defense in depth; real limit enforced while streaming below).
		if int64(uncompSize) > protocol.SkillMaxUncompressedBytes || totalUncompressed+int64(uncompSize) > protocol.SkillMaxUncompressedBytes {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUncompressedTooLarge, "uncompressed skill package exceeds 35 MiB limit")
		}

		localOff := int(localOffset)
		if localOff+30 > len(archive) || binary.LittleEndian.Uint32(archive[localOff:localOff+4]) != 0x04034b50 {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "corrupt ZIP local file header")
		}
		localFlags := binary.LittleEndian.Uint16(archive[localOff+6 : localOff+8])
		if localFlags&0x0001 != 0 {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "encrypted ZIP entries are not supported")
		}
		localNameLen := int(binary.LittleEndian.Uint16(archive[localOff+26 : localOff+28]))
		localExtraLen := int(binary.LittleEndian.Uint16(archive[localOff+28 : localOff+30]))
		dataStart := localOff + 30 + localNameLen + localExtraLen
		dataEnd := dataStart + int(compSize)
		if dataStart < 0 || dataEnd < dataStart || dataEnd > len(archive) {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "truncated ZIP entry data")
		}
		compSlice := archive[dataStart:dataEnd]

		remainingBudget := int64(protocol.SkillMaxUncompressedBytes) - totalUncompressed
		var data []byte
		switch method {
		case 0: // Store
			if int64(len(compSlice)) > remainingBudget {
				return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUncompressedTooLarge, "uncompressed skill package exceeds 35 MiB limit")
			}
			data = append([]byte(nil), compSlice...)
		case 8: // Deflate
			fr := flate.NewReader(bytes.NewReader(compSlice))
			limited := io.LimitReader(fr, remainingBudget+1)
			out, readErr := io.ReadAll(limited)
			_ = fr.Close()
			if readErr != nil {
				return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, "failed to decompress ZIP entry: "+readErr.Error())
			}
			if int64(len(out)) > remainingBudget {
				return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUncompressedTooLarge, "uncompressed skill package exceeds 35 MiB limit")
			}
			data = out
		default:
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry, fmt.Sprintf("unsupported ZIP compression method %d", method))
		}

		totalUncompressed += int64(len(data))
		if totalUncompressed > protocol.SkillMaxUncompressedBytes {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillUncompressedTooLarge, "uncompressed skill package exceeds 35 MiB limit")
		}

		entries = append(entries, rawZipEntry{Path: cleanPath, Data: data})
	}

	return entries, nil
}

func isArchiveNoisePath(rawPath string) bool {
	p := strings.TrimPrefix(strings.ReplaceAll(rawPath, "\\", "/"), "./")
	segments := strings.Split(p, "/")
	for _, seg := range segments {
		switch seg {
		case "__MACOSX", ".git", ".svn", "node_modules", "__pycache__", ".venv":
			return true
		}
		if strings.HasPrefix(seg, "._") {
			return true
		}
	}
	base := segments[len(segments)-1]
	switch base {
	case ".DS_Store", "Thumbs.db", "desktop.ini", ".gitignore":
		return true
	}
	lowerBase := strings.ToLower(base)
	if strings.HasSuffix(lowerBase, ".pyc") || strings.HasSuffix(lowerBase, ".pyo") {
		return true
	}
	return false
}

// unwrapSingleTopDirectory strips one shared root folder if no root SKILL.md exists
// and stripping that folder exposes SKILL.md at the root.
func unwrapSingleTopDirectory(entries []rawZipEntry) ([]rawZipEntry, string) {
	if len(entries) == 0 {
		return entries, ""
	}
	for _, e := range entries {
		if strings.EqualFold(e.Path, "SKILL.md") {
			return entries, ""
		}
	}
	var root string
	for _, e := range entries {
		idx := strings.IndexByte(e.Path, '/')
		if idx <= 0 {
			return entries, ""
		}
		dir := e.Path[:idx]
		if root == "" {
			root = dir
		} else if root != dir {
			return entries, ""
		}
	}
	if root == "" {
		return entries, ""
	}
	prefix := root + "/"
	stripped := make([]rawZipEntry, 0, len(entries))
	hasSkillMD := false
	for _, e := range entries {
		rel := strings.TrimPrefix(e.Path, prefix)
		if strings.EqualFold(rel, "SKILL.md") {
			hasSkillMD = true
		}
		stripped = append(stripped, rawZipEntry{Path: rel, Data: e.Data})
	}
	if !hasSkillMD {
		return entries, ""
	}
	return stripped, root
}
