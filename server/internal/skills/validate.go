package skills

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

var forbiddenExecutableExts = map[string]struct{}{
	".exe":   {},
	".dll":   {},
	".dylib": {},
	".so":    {},
	".bin":   {},
	".app":   {},
	".msi":   {},
	".bat":   {},
	".cmd":   {},
	".com":   {},
	".scr":   {},
	".pkg":   {},
	".dmg":   {},
}

var allowedBinaryAssetMIME = map[string]string{
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".xls":  "application/vnd.ms-excel",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".pdf":  "application/pdf",
	".csv":  "text/csv",
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
}

// forceBinaryExts are extensions always routed to binary asset validation (never decoded as UTF-8 text).
var forceBinaryExts = map[string]struct{}{
	".xlsx": {},
	".xls":  {},
	".docx": {},
	".doc":  {},
	".pptx": {},
	".ppt":  {},
	".pdf":  {},
	".png":  {},
	".jpg":  {},
	".jpeg": {},
	".gif":  {},
	".webp": {},
	".bmp":  {},
	".ico":  {},
	".svg":  {},
	".zip":  {},
	".skill": {},
	".gz":   {},
	".tar":  {},
	".7z":   {},
	".woff": {},
	".woff2": {},
	".ttf":  {},
	".otf":  {},
	".mp3":  {},
	".mp4":  {},
	".wav":  {},
}

var (
	// Matches relative companion path references under references/, scripts/, templates/, assets/.
	reReferencedSkillPath = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_./:-])((?:references|scripts|templates|assets)/[A-Za-z0-9._/@-]+)`)
	reURLWithSkillDir     = regexp.MustCompile(`(?i)https?://[^\s)\]"'<>]*`)

	// Credential leak detectors (hard blocking).
	rePEMPrivateKey = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	reOpenAIKey     = regexp.MustCompile(`\bsk-(?:proj-|ant-[A-Za-z0-9_-]+-)?[A-Za-z0-9_-]{20,}\b`)
	reGitHubPAT     = regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b|\bgithub_pat_[A-Za-z0-9_]{20,}\b`)
	reSlackToken    = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)
	reAWSAccessKey  = regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)
	reAuthBearer    = regexp.MustCompile(`(?i)Authorization\s*:\s*Bearer\s+([A-Za-z0-9._~+/-]{20,}=*)`)
	reSecretAssign  = regexp.MustCompile(`(?i)\b(?:api[_-]?key|access[_-]?token|secret[_-]?key|client[_-]?secret|auth[_-]?token|password|passwd)\b\s*[:=]\s*["']?([^\s"'` + "`" + `;,]{12,})["']?`)

	// Adaptation hint detectors (non-blocking).
	reHostPaths       = regexp.MustCompile(`(?i)(?:~/\.|/Users/[A-Za-z0-9._-]+/|/home/[A-Za-z0-9._-]+/|[A-Z]:\\Users\\|\$CODEX_HOME|\$HOME/\.|%USERPROFILE%)`)
	rePackageInstall  = regexp.MustCompile(`(?im)(?:^|[\s` + "`" + `(;&|])(?:pip3?\s+install|uv\s+pip\s+install|npm\s+(?:install|i)\s|npx\s+|yarn\s+add|pnpm\s+add|brew\s+install|apt(?:-get)?\s+install|cargo\s+install|go\s+install)\b`)
	reScriptFileExt   = regexp.MustCompile(`(?i)\.(?:sh|bash|zsh|ps1|py|rb|pl)$`)
	reScriptShellCall = regexp.MustCompile(`(?im)(?:^|[\s` + "`" + `])(?:bash|sh|zsh|python3?|node)\s+scripts/[A-Za-z0-9._/-]+`)
)

// ValidateRelativePath validates and normalizes a POSIX relative path for a companion file or asset.
// Enforces: non-empty, no leading `/`, no `\`, `:`, NUL/control chars, no `.` or `..` segments,
// max depth <= 5, max byte length <= 180.
func ValidateRelativePath(raw string, errCode protocol.ErrorCode) (string, error) {
	if errCode == "" {
		errCode = protocol.ErrSkillCompanionFileInvalid
	}
	if strings.ContainsAny(raw, "\\:") {
		return "", httpx.NewError(http.StatusBadRequest, errCode, fmt.Sprintf("invalid relative path %q: backslashes and colons are forbidden", raw))
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", httpx.NewError(http.StatusBadRequest, errCode, fmt.Sprintf("invalid relative path %q: control characters are forbidden", raw))
		}
	}
	trimmed := strings.TrimSpace(raw)
	for strings.HasPrefix(trimmed, "./") {
		trimmed = strings.TrimPrefix(trimmed, "./")
	}
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || strings.HasSuffix(trimmed, "/") {
		return "", httpx.NewError(http.StatusBadRequest, errCode, fmt.Sprintf("invalid relative path %q", raw))
	}
	if len(trimmed) > protocol.SkillMaxPathBytes {
		return "", httpx.NewError(http.StatusBadRequest, errCode, fmt.Sprintf("path %q exceeds %d bytes limit", trimmed, protocol.SkillMaxPathBytes))
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) > protocol.SkillMaxPathDepth {
		return "", httpx.NewError(http.StatusBadRequest, errCode, fmt.Sprintf("path %q exceeds max depth %d", trimmed, protocol.SkillMaxPathDepth))
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", httpx.NewError(http.StatusBadRequest, errCode, fmt.Sprintf("path %q contains disallowed segment", raw))
		}
	}
	return trimmed, nil
}

// IsExecutableMagicOrExt returns true if the file extension or binary magic header indicates
// a native executable or shared library (ELF, Mach-O, PE, or forbidden extensions).
func IsExecutableMagicOrExt(filePath string, data []byte) bool {
	ext := strings.ToLower(path.Ext(filePath))
	if _, forbidden := forbiddenExecutableExts[ext]; forbidden {
		return true
	}
	if len(data) >= 4 {
		// ELF: 0x7F 'E' 'L' 'F'
		if data[0] == 0x7f && data[1] == 'E' && data[2] == 'L' && data[3] == 'F' {
			return true
		}
		// Mach-O 32/64 & Universal fat binary magic numbers.
		magic := uint32(data[0])<<24 | uint32(data[1])<<16 | uint32(data[2])<<8 | uint32(data[3])
		switch magic {
		case 0xFEEDFACE, 0xFEEDFACF, 0xCEFAEDFE, 0xCFFAEDFE, 0xCAFEBABE, 0xBEBAFECA:
			return true
		}
	}
	// PE / DOS executable: 'M' 'Z' (only block when binary or PE header present; avoids false positives on plain text starting with "MZ")
	if len(data) >= 2 && data[0] == 'M' && data[1] == 'Z' {
		if bytes.IndexByte(data[:minInt(len(data), 512)], 0) >= 0 {
			return true
		}
	}
	return false
}

// ValidateBinaryAsset validates a binary template asset's safety, extension allowlist, and size (1B..5MiB).
func ValidateBinaryAsset(assetPath string, data []byte) (mimeType string, sha256Hex string, err error) {
	if IsExecutableMagicOrExt(assetPath, data) {
		return "", "", httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrSkillExecutableForbidden,
			fmt.Sprintf("executable binary %q is forbidden in skill packages", assetPath),
		)
	}
	if len(data) == 0 || len(data) > protocol.SkillMaxBinaryAssetBytes {
		return "", "", httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrSkillAssetInvalid,
			fmt.Sprintf("binary asset %q must be between 1 byte and 5 MiB", assetPath),
		)
	}
	ext := strings.ToLower(path.Ext(assetPath))
	mime, ok := allowedBinaryAssetMIME[ext]
	if !ok {
		return "", "", httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrSkillAssetInvalid,
			fmt.Sprintf("unsupported binary asset type %q for %q", ext, assetPath),
		)
	}
	sum := sha256.Sum256(data)
	return mime, hex.EncodeToString(sum[:]), nil
}

// ValidateSkillDraft performs all V4.5 §2.3 & §2.4 validation rules on a complete skill draft
// (text lengths, UTF-8/NUL checks, path guards, case-insensitive uniqueness, executable blocking,
// dangling file references, and credential leak blocking).
func ValidateSkillDraft(
	name string,
	slug string,
	description string,
	content string,
	meta protocol.SkillFrontmatterMeta,
	files []store.SkillFile,
	assets []store.SkillAsset,
) error {
	nameTrim := strings.TrimSpace(name)
	nameRunes := utf8.RuneCountInString(nameTrim)
	if nameRunes < 1 || nameRunes > protocol.SkillMaxNameRunes || !utf8.ValidString(nameTrim) {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillContentInvalid, "skill name must be 1-128 valid UTF-8 characters")
	}
	for _, r := range nameTrim {
		if r == '\n' || r == '\r' || r < 0x20 || r == 0x7f {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillContentInvalid, "skill name cannot contain newlines or control characters")
		}
	}

	if !reSlugValid.MatchString(slug) {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "invalid skill slug format")
	}

	descTrim := strings.TrimSpace(description)
	descRunes := utf8.RuneCountInString(descTrim)
	if descRunes < protocol.SkillMinDescriptionRunes || descRunes > protocol.SkillMaxDescriptionRunes || !utf8.ValidString(descTrim) || strings.ContainsRune(descTrim, 0) {
		return httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrSkillContentInvalid,
			fmt.Sprintf("skill description must be %d-%d valid UTF-8 characters", protocol.SkillMinDescriptionRunes, protocol.SkillMaxDescriptionRunes),
		)
	}

	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillContentInvalid, "skill instructions must be valid UTF-8 without NUL bytes")
	}
	contentTrim := strings.TrimSpace(content)
	contentRunes := utf8.RuneCountInString(contentTrim)
	if contentRunes < 1 || contentRunes > protocol.SkillMaxContentRunes {
		return httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrSkillContentInvalid,
			fmt.Sprintf("skill instructions must be 1-%d characters", protocol.SkillMaxContentRunes),
		)
	}

	if utf8.RuneCountInString(meta.License) > protocol.SkillMaxLicenseRunes {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter, "license exceeds 256 characters")
	}
	if len(meta.Metadata) > 0 {
		rawMeta, err := json.Marshal(meta.Metadata)
		if err != nil || len(rawMeta) > protocol.SkillMaxMetadataJSONBytes {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter, "frontmatter metadata exceeds 8 KiB limit")
		}
	}

	if len(files) > protocol.SkillMaxCompanionFiles {
		return httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrSkillCompanionFileInvalid,
			fmt.Sprintf("too many companion text files: maximum is %d", protocol.SkillMaxCompanionFiles),
		)
	}
	if len(assets) > protocol.SkillMaxBinaryAssets {
		return httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrSkillAssetInvalid,
			fmt.Sprintf("too many binary template assets: maximum is %d", protocol.SkillMaxBinaryAssets),
		)
	}

	seenLowerPaths := make(map[string]struct{}, len(files)+len(assets))
	existingPaths := make(map[string]struct{}, len(files)+len(assets))

	for _, f := range files {
		cleanPath, err := ValidateRelativePath(f.FilePath, protocol.ErrSkillCompanionFileInvalid)
		if err != nil {
			return err
		}
		if strings.EqualFold(cleanPath, "SKILL.md") {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillCompanionFileInvalid, "companion file cannot be named SKILL.md")
		}
		if IsExecutableMagicOrExt(cleanPath, []byte(f.Content)) {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillExecutableForbidden, fmt.Sprintf("executable file %q is forbidden", cleanPath))
		}
		lower := strings.ToLower(cleanPath)
		if _, dup := seenLowerPaths[lower]; dup {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillCompanionFileInvalid, fmt.Sprintf("duplicate companion path %q", cleanPath))
		}
		seenLowerPaths[lower] = struct{}{}
		existingPaths[cleanPath] = struct{}{}

		if !utf8.ValidString(f.Content) || strings.ContainsRune(f.Content, 0) {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillCompanionFileInvalid, fmt.Sprintf("companion file %q must be valid UTF-8 text without NUL bytes", cleanPath))
		}
		if len(f.Content) > protocol.SkillMaxCompanionFileBytes || utf8.RuneCountInString(f.Content) > protocol.SkillMaxCompanionFileRunes {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillCompanionFileInvalid, fmt.Sprintf("companion file %q exceeds 256 KiB / 60,000 characters limit", cleanPath))
		}
	}

	for _, a := range assets {
		cleanPath, err := ValidateRelativePath(a.Path, protocol.ErrSkillAssetInvalid)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(strings.ToLower(cleanPath), "assets/") {
			return httpx.NewError(
				http.StatusBadRequest,
				protocol.ErrSkillAssetInvalid,
				fmt.Sprintf("binary asset %q must be placed under assets/", cleanPath),
			)
		}
		lower := strings.ToLower(cleanPath)
		if _, dup := seenLowerPaths[lower]; dup {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillAssetInvalid, fmt.Sprintf("duplicate asset path %q", cleanPath))
		}
		seenLowerPaths[lower] = struct{}{}
		existingPaths[cleanPath] = struct{}{}

		if len(a.Data) > 0 {
			if _, _, err := ValidateBinaryAsset(cleanPath, a.Data); err != nil {
				return err
			}
		} else {
			if IsExecutableMagicOrExt(cleanPath, nil) {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillExecutableForbidden, fmt.Sprintf("executable asset %q is forbidden", cleanPath))
			}
			ext := strings.ToLower(path.Ext(cleanPath))
			if _, ok := allowedBinaryAssetMIME[ext]; !ok {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillAssetInvalid, fmt.Sprintf("unsupported binary asset type %q", ext))
			}
			if a.SizeBytes <= 0 || a.SizeBytes > protocol.SkillMaxBinaryAssetBytes {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillAssetInvalid, fmt.Sprintf("binary asset %q exceeds 5 MiB limit", cleanPath))
			}
		}
	}

	// Dangling companion file reference check.
	if missing := MissingReferencedSkillFiles(contentTrim, existingPaths); len(missing) > 0 {
		return httpx.NewErrorWithDetails(
			http.StatusBadRequest,
			protocol.ErrSkillMissingReferencedFile,
			fmt.Sprintf("skill instructions reference missing companion files: %s", strings.Join(missing, ", ")),
			map[string]any{"missing_paths": missing},
		)
	}

	// Credential leak gate (scans name, description, instructions, and all companion text files).
	textsToScan := make([]string, 0, 3+len(files))
	textsToScan = append(textsToScan, nameTrim, descTrim, contentTrim)
	for _, f := range files {
		textsToScan = append(textsToScan, f.Content)
	}
	if reason, found := FindCredentialLeak(textsToScan...); found {
		return httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrSkillContainsCredentials,
			"skill contains hardcoded credentials or secret tokens ("+reason+"); remove sensitive credentials before saving",
		)
	}

	return nil
}

// MissingReferencedSkillFiles scans Markdown instructions for relative references to
// references/*, scripts/*, templates/*, assets/* (ignoring http/https URLs) and returns sorted missing paths.
func MissingReferencedSkillFiles(content string, existingPaths map[string]struct{}) []string {
	stripped := reURLWithSkillDir.ReplaceAllString(content, " ")
	matches := reReferencedSkillPath.FindAllStringSubmatch(stripped, -1)
	if len(matches) == 0 {
		return nil
	}
	lowerExisting := make(map[string]struct{}, len(existingPaths))
	for p := range existingPaths {
		lowerExisting[strings.ToLower(p)] = struct{}{}
	}
	missingSet := make(map[string]struct{})
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		ref := strings.TrimRight(m[1], ".,;:!?)'\"`]")
		// Skip bare directory mentions like "references/" or wildcard patterns like "scripts/*.py".
		if ref == "" || strings.HasSuffix(ref, "/") || strings.ContainsAny(ref, "*?<>[]{}") {
			continue
		}
		// Must have a file segment after the directory prefix.
		parts := strings.Split(ref, "/")
		if len(parts) < 2 || parts[len(parts)-1] == "" {
			continue
		}
		// Skip obvious template placeholder names like scripts/<name>.py or assets/example...
		// Only exact paths with non-placeholder characters reach here because `<` and `{` were filtered above.
		if _, ok := existingPaths[ref]; ok {
			continue
		}
		if _, ok := lowerExisting[strings.ToLower(ref)]; ok {
			continue
		}
		missingSet[ref] = struct{}{}
	}
	if len(missingSet) == 0 {
		return nil
	}
	out := make([]string, 0, len(missingSet))
	for p := range missingSet {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// FindCredentialLeak inspects texts for hardcoded PEM private keys, API tokens, or secret assignments.
func FindCredentialLeak(texts ...string) (string, bool) {
	for _, text := range texts {
		if text == "" {
			continue
		}
		if rePEMPrivateKey.MatchString(text) {
			return "PEM private key", true
		}
		for _, match := range reOpenAIKey.FindAllString(text, -1) {
			if !isLikelyPlaceholderSecret(match) {
				return "API key token", true
			}
		}
		for _, match := range reGitHubPAT.FindAllString(text, -1) {
			if !isLikelyPlaceholderSecret(match) {
				return "GitHub personal access token", true
			}
		}
		for _, match := range reSlackToken.FindAllString(text, -1) {
			if !isLikelyPlaceholderSecret(match) {
				return "Slack token", true
			}
		}
		for _, match := range reAWSAccessKey.FindAllString(text, -1) {
			if !isLikelyPlaceholderSecret(match) {
				return "AWS access key", true
			}
		}
		for _, sub := range reAuthBearer.FindAllStringSubmatch(text, -1) {
			if len(sub) >= 2 && !isLikelyPlaceholderSecret(sub[1]) {
				return "Bearer token", true
			}
		}
		for _, sub := range reSecretAssign.FindAllStringSubmatch(text, -1) {
			if len(sub) >= 2 && !isLikelyPlaceholderSecret(sub[1]) {
				return "hardcoded secret assignment", true
			}
		}
	}
	return "", false
}

func isLikelyPlaceholderSecret(val string) bool {
	v := strings.TrimSpace(val)
	if v == "" {
		return true
	}
	lower := strings.ToLower(v)
	// Environment variable / template placeholders.
	if strings.HasPrefix(v, "$") || strings.HasPrefix(v, "{") || strings.HasPrefix(v, "<") || strings.HasPrefix(v, "%") {
		return true
	}
	if strings.Contains(lower, "your_") || strings.Contains(lower, "your-") ||
		strings.Contains(lower, "example") || strings.Contains(lower, "placeholder") ||
		strings.Contains(lower, "replace") || strings.Contains(lower, "dummy") ||
		strings.Contains(lower, "changeme") || strings.Contains(lower, "redacted") ||
		strings.Contains(lower, "process.env") || strings.Contains(lower, "os.environ") ||
		strings.Contains(lower, "os.getenv") || strings.Contains(lower, "env.") {
		return true
	}
	// Repeated single char like xxxxxxxxxxxx or 000000000000.
	trimmedPrefix := strings.TrimPrefix(lower, "sk-")
	trimmedPrefix = strings.TrimPrefix(trimmedPrefix, "ghp_")
	if isLowEntropyPlaceholder(trimmedPrefix) {
		return true
	}
	return false
}

func isLowEntropyPlaceholder(s string) bool {
	if len(s) == 0 {
		return true
	}
	uniq := make(map[rune]struct{})
	alnum := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			alnum++
			uniq[unicode.ToLower(r)] = struct{}{}
		}
	}
	return alnum == 0 || len(uniq) <= 2
}

// DetectAdaptationHints analyzes instructions and companion files and returns deterministic
// structured non-blocking adaptation hint enums.
func DetectAdaptationHints(content string, files []store.SkillFile) []string {
	hasScripts := false
	hasHostPaths := false
	hasPkgInstall := false

	allTexts := make([]string, 0, 1+len(files))
	allTexts = append(allTexts, content)
	for _, f := range files {
		allTexts = append(allTexts, f.Content)
		if strings.HasPrefix(strings.ToLower(f.FilePath), "scripts/") || reScriptFileExt.MatchString(f.FilePath) {
			hasScripts = true
		}
	}
	combined := strings.Join(allTexts, "\n")
	if !hasScripts && reScriptShellCall.MatchString(combined) {
		hasScripts = true
	}
	if reHostPaths.MatchString(combined) {
		hasHostPaths = true
	}
	if rePackageInstall.MatchString(combined) {
		hasPkgInstall = true
	}

	var hints []string
	if hasScripts {
		hints = append(hints, protocol.SkillHintContainsLocalScripts)
	}
	if hasHostPaths {
		hints = append(hints, protocol.SkillHintContainsHostPaths)
	}
	if hasPkgInstall {
		hints = append(hints, protocol.SkillHintContainsPackageInstallCommands)
	}
	return hints
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
