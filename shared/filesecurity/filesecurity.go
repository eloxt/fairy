package filesecurity

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var (
	ErrNoAuthorizedDirs          = errors.New("no_authorized_dirs")
	ErrInvalidPath               = errors.New("invalid_path")
	ErrPathOutsideAuthorizedDirs = errors.New("path_outside_authorized_dirs")
	ErrSensitiveFileBlocked      = errors.New("sensitive_file_blocked")
	ErrDirectoryRequired         = errors.New("directory_required")
)

const (
	// SensitiveBlockUserMessage is the user-facing Chinese explanation shown when a sensitive
	// credential, key, certificate, or env file is blocked (non-bypassable even in allow_all mode).
	SensitiveBlockUserMessage = "出于账号与密钥安全保护，Fairy 不会读取或修改密钥、证书及环境变量等敏感文件"
)

// AuthorizedDir describes a single user-authorized root directory and its sanitized display alias.
type AuthorizedDir struct {
	Alias string `json:"alias"`
	Path  string `json:"path"`
}

// ResolveOptions configures filesystem path resolution and validation.
type ResolveOptions struct {
	AllowNonExistent bool // true for file_write creating new files/parents
	RequireDir       bool // true for shell_exec cwd
}

// ResolvedPath is the canonicalized, verified result returned by ResolveAndValidateFS.
type ResolvedPath struct {
	RealPath    string
	RealRoot    string
	RootAlias   string
	RelPath     string // forward-slash relative path inside RealRoot (or "." for root itself)
	DisplayPath string // "<alias>/<rel>" or "<alias>"
}

var blockedDirSegments = map[string]struct{}{
	".ssh":             {},
	".aws":             {},
	".kube":            {},
	".gnupg":           {},
	"gnupg":            {},
	".docker":          {},
	".npmrc":           {},
	".netrc":           {},
	".password-store":  {},
	".git-credentials": {},
	"keychains":        {},
	"keychain":         {},
	"microsoft edge":   {},
	"bravesoftware":    {},
	"safari":           {},
	"firefox":          {},
}

var blockedDirSegmentPairs = [][2]string{
	{"google", "chrome"},
	{"google", "chrome canary"},
	{"application support", "fairy"},
	{"application support", "com.eloxt.fairy"},
	{"application support", "arc"},
	{"application support", "vivaldi"},
	{"application support", "chromium"},
}

var blockedExactFiles = map[string]struct{}{
	".env":             {},
	".envrc":           {},
	".npmrc":           {},
	".pypirc":          {},
	".netrc":           {},
	".git-credentials": {},
	"credentials":      {},
	"credentials.json": {},
	"secrets.yaml":     {},
	"secrets.yml":      {},
	"secrets.json":     {},
	"master.key":       {},
	".htpasswd":        {},
	"htpasswd":         {},
	"fairy.db":               {},
	"fairy.db-wal":           {},
	"fairy.db-shm":           {},
	"fairy.db-journal":       {},
	"fairy_cache.db":         {},
	"fairy_cache.db-wal":     {},
	"fairy_cache.db-shm":     {},
	"fairy_cache.db-journal": {},
	"authorized_keys":        {},
}

var allowedEnvTemplates = map[string]struct{}{
	".env.example":  {},
	".env.sample":   {},
	".env.template": {},
	".env.dist":     {},
	".env.schema":   {},
}

var blockedFileExtensions = []string{
	".pem",
	".key",
	".p12",
	".pfx",
	".jks",
	".kdbx",
	".keychain",
	".keychain-db",
	".ppk",
	".ovpn",
}

var defaultIgnoredWalkEntries = map[string]struct{}{
	".git":         {},
	"node_modules": {},
	".DS_Store":    {},
	".venv":        {},
	"__pycache__":  {},
	"target":       {},
	"dist":         {},
}

// ShouldIgnoreWalkEntry reports whether a directory/file entry should be skipped during file_glob/file_grep.
func ShouldIgnoreWalkEntry(name string) bool {
	_, ok := defaultIgnoredWalkEntries[name]
	return ok
}

// NormalizeSlash converts backslashes to forward slashes and trims surrounding whitespace.
func NormalizeSlash(raw string) string {
	return strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
}

// IsUnsafeRawPath rejects empty paths, NUL/control characters, and Windows UNC/device paths.
func IsUnsafeRawPath(raw string) (bool, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true, "path is empty"
	}
	for _, r := range trimmed {
		if r == 0 || r < 0x20 || r == 0x7f {
			return true, "path contains control or NUL characters"
		}
	}
	// Reject Windows UNC or extended/device paths (\\server\share, //server/share, \\?\..., \\.\...).
	if strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, "//") {
		return true, "UNC and device paths are forbidden"
	}
	return false, ""
}

// IsOtherUserTildePath reports whether raw uses cross-user tilde notation such as "~otheruser" or "~root".
func IsOtherUserTildePath(raw string) bool {
	norm := NormalizeSlash(raw)
	if !strings.HasPrefix(norm, "~") {
		return false
	}
	return norm != "~" && !strings.HasPrefix(norm, "~/")
}

// HasRelativeParentEscape reports whether a raw relative or ~/ home-relative path escapes above its
// starting root (e.g., "../secret", "a/../../etc/passwd", "~/Documents/../../etc/hosts", "~/../otheruser/secret.txt").
// Absolute paths are not evaluated by this helper.
func HasRelativeParentEscape(raw string) bool {
	norm := NormalizeSlash(raw)
	if norm == "" || strings.HasPrefix(norm, "/") || hasWindowsDrivePrefix(norm) {
		return false
	}
	if norm == "~" {
		return false
	}
	if strings.HasPrefix(norm, "~/") {
		norm = strings.TrimPrefix(norm, "~/")
	}
	cleaned := path.Clean(norm)
	return cleaned == ".." || strings.HasPrefix(cleaned, "../")
}

var blockedSystemPathPrefixes = []string{
	"/etc",
	"/private/etc",
	"/system",
	"/proc",
	"/sys",
	"/var/root",
	"/private/var/root",
	"/var/db",
	"/private/var/db",
	"c:/windows",
	"c:/programdata",
}

// CheckSensitivePath checks whether rawPath touches any blacklisted sensitive credential
// directory or file (e.g., .env, ~/.ssh, ~/.aws, ~/.kube, ~/.gnupg, *id_rsa*, *id_ed25519*,
// *.pem, *.key, keychain, credentials.json, fairy.db, fairy_cache.db, or sensitive system dirs).
// Safe template files (.env.example, .env.sample, .env.template, .env.dist, .env.schema) are permitted.
func CheckSensitivePath(rawPath string) (blocked bool, reason string) {
	norm := NormalizeSlash(rawPath)
	if norm == "" {
		return false, ""
	}
	// Block sensitive OS/system root directories while keeping /tmp, /private/tmp, /var/folders, /private/var/folders usable.
	if drive, cleaned, isAbs := cleanPurePath(norm); isAbs {
		cmp := strings.ToLower(cleaned)
		if drive != "" {
			cmp = drive + cmp
		}
		for _, prefix := range blockedSystemPathPrefixes {
			if cmp == prefix || strings.HasPrefix(cmp, prefix+"/") {
				return true, fmt.Sprintf("system sensitive directory %q is blocked", prefix)
			}
		}
	}
	// Strip leading tilde home notation like ~/.ssh/id_rsa -> .ssh/id_rsa for segment matching.
	norm = strings.TrimPrefix(norm, "~/")
	if norm == "~" {
		return false, ""
	}

	parts := strings.Split(norm, "/")
	nonEmpty := make([]string, 0, len(parts))
	for _, seg := range parts {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." {
			continue
		}
		nonEmpty = append(nonEmpty, seg)
	}
	if len(nonEmpty) == 0 {
		return false, ""
	}

	// Check every directory and leaf segment against directory blacklist and keychain pattern.
	for _, seg := range nonEmpty {
		for _, cand := range sensitiveSegmentVariants(seg) {
			if _, ok := blockedDirSegments[cand]; ok {
				return true, fmt.Sprintf("sensitive directory %q is blocked", seg)
			}
			if strings.Contains(cand, "keychain") {
				return true, fmt.Sprintf("keychain path %q is blocked", seg)
			}
		}
	}

	// Check adjacent directory segment pairs (e.g. Google/Chrome, Application Support/Fairy).
	if len(nonEmpty) >= 2 {
		for i := 0; i < len(nonEmpty)-1; i++ {
			firstVars := sensitiveSegmentVariants(nonEmpty[i])
			secondVars := sensitiveSegmentVariants(nonEmpty[i+1])
			for _, pair := range blockedDirSegmentPairs {
				firstMatch := false
				for _, fv := range firstVars {
					if fv == pair[0] {
						firstMatch = true
						break
					}
				}
				if !firstMatch {
					continue
				}
				for _, sv := range secondVars {
					if sv == pair[1] {
						return true, fmt.Sprintf("sensitive browser/app directory %q/%q is blocked", nonEmpty[i], nonEmpty[i+1])
					}
				}
			}
		}
	}

	// Check leaf filename patterns (including Windows trailing-dot/space & NTFS ADS variants).
	leaf := nonEmpty[len(nonEmpty)-1]
	leafVariants := sensitiveSegmentVariants(leaf)
	if len(leafVariants) == 0 {
		return false, ""
	}

	// Safe env template allowlist ONLY applies when the exact normalized leaf is a safe template
	// (e.g. ".env.example") and has no ADS/trailing-dot obfuscation.
	exactLower := strings.ToLower(leaf)
	if _, allowed := allowedEnvTemplates[exactLower]; allowed {
		return false, ""
	}

	for _, lowerLeaf := range leafVariants {
		if _, exact := blockedExactFiles[lowerLeaf]; exact {
			return true, fmt.Sprintf("sensitive file %q is blocked", leaf)
		}
		if strings.HasPrefix(lowerLeaf, ".env.") {
			return true, fmt.Sprintf("environment file %q is blocked", leaf)
		}
		for _, ext := range blockedFileExtensions {
			if strings.HasSuffix(lowerLeaf, ext) {
				return true, fmt.Sprintf("sensitive key/certificate extension %q is blocked", ext)
			}
		}
		if strings.Contains(lowerLeaf, "id_rsa") ||
			strings.Contains(lowerLeaf, "id_ed25519") ||
			strings.Contains(lowerLeaf, "id_ecdsa") ||
			strings.Contains(lowerLeaf, "id_dsa") {
			return true, fmt.Sprintf("SSH private key file %q is blocked", leaf)
		}
		if strings.HasSuffix(lowerLeaf, ".json") {
			if strings.HasPrefix(lowerLeaf, "service-account") ||
				strings.Contains(lowerLeaf, "service_account") ||
				strings.Contains(lowerLeaf, "secret") ||
				strings.Contains(lowerLeaf, "credential") {
				return true, fmt.Sprintf("sensitive credential JSON %q is blocked", leaf)
			}
		}
	}
	return false, ""
}

// sensitiveSegmentVariants produces lowercase normalized variants of a path segment,
// stripping Windows trailing dots/spaces and NTFS Alternate Data Stream suffixes (":...").
func sensitiveSegmentVariants(seg string) []string {
	lower := strings.ToLower(strings.TrimSpace(seg))
	if lower == "" {
		return nil
	}
	out := []string{lower}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		for _, existing := range out {
			if existing == v {
				return
			}
		}
		out = append(out, v)
	}
	stripped := strings.TrimRight(lower, " .")
	add(stripped)
	if idx := strings.IndexByte(lower, ':'); idx > 0 {
		// Skip Windows drive letter like "c:" (length 2, idx == 1).
		if !(idx == 1 && len(lower) == 2 && lower[0] >= 'a' && lower[0] <= 'z') {
			beforeColon := lower[:idx]
			add(beforeColon)
			add(strings.TrimRight(beforeColon, " ."))
		}
	}
	return out
}

func hasWindowsDrivePrefix(norm string) bool {
	if len(norm) < 2 {
		return false
	}
	c := norm[0]
	return ((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) && norm[1] == ':'
}

// cleanPurePath normalizes either a POSIX path or a Windows drive-letter path using forward slashes.
func cleanPurePath(p string) (drive string, cleaned string, isAbs bool) {
	norm := NormalizeSlash(p)
	if hasWindowsDrivePrefix(norm) {
		drive = strings.ToLower(norm[:2])
		rest := norm[2:]
		if rest == "" || rest == "/" {
			return drive, "/", true
		}
		if !strings.HasPrefix(rest, "/") {
			return drive, path.Clean(rest), false
		}
		return drive, path.Clean(rest), true
	}
	if strings.HasPrefix(norm, "/") {
		return "", path.Clean(norm), true
	}
	return "", path.Clean(norm), false
}

// IsWithinRoot checks whether target resides inside root (or equals root) using pure path semantics.
// Supports both POSIX paths and Windows drive-letter paths (case-insensitive on drive paths).
// Callers performing filesystem operations MUST resolve symlinks first via filepath.EvalSymlinks.
func IsWithinRoot(root, target string) (rel string, ok bool) {
	if unsafe, _ := IsUnsafeRawPath(root); unsafe {
		return "", false
	}
	if unsafe, _ := IsUnsafeRawPath(target); unsafe {
		return "", false
	}

	rootDrive, rootClean, rootAbs := cleanPurePath(root)
	targetDrive, targetClean, targetAbs := cleanPurePath(target)

	if !rootAbs || !targetAbs {
		return "", false
	}
	if rootDrive != targetDrive {
		return "", false
	}

	cmpRoot := rootClean
	cmpTarget := targetClean
	if rootDrive != "" {
		// Windows drive paths are case-insensitive.
		cmpRoot = strings.ToLower(cmpRoot)
		cmpTarget = strings.ToLower(cmpTarget)
	}

	if cmpTarget == cmpRoot {
		return ".", true
	}

	prefix := cmpRoot
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	if !strings.HasPrefix(cmpTarget, prefix) {
		return "", false
	}
	// Preserve original casing from targetClean for the relative portion.
	rawPrefixLen := len(rootClean)
	if !strings.HasSuffix(rootClean, "/") {
		rawPrefixLen++
	}
	if rawPrefixLen > len(targetClean) {
		return "", false
	}
	rel = targetClean[rawPrefixLen:]
	if rel == "" {
		rel = "."
	}
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return rel, true
}

// ValidateAuthorizedPath checks that realTarget is inside at least one authorized root
// AND does not match the sensitive credential/key blacklist.
func ValidateAuthorizedPath(realRoots []string, realTarget string) (matchedRoot string, rel string, err error) {
	if len(realRoots) == 0 {
		return "", "", ErrNoAuthorizedDirs
	}
	if unsafe, reason := IsUnsafeRawPath(realTarget); unsafe {
		return "", "", fmt.Errorf("%w: %s", ErrInvalidPath, reason)
	}
	if blocked, reason := CheckSensitivePath(realTarget); blocked {
		return "", "", fmt.Errorf("%w: %s", ErrSensitiveFileBlocked, reason)
	}
	for _, root := range realRoots {
		if r, ok := IsWithinRoot(root, realTarget); ok {
			return root, r, nil
		}
	}
	return "", "", ErrPathOutsideAuthorizedDirs
}

// ResolveAliasInput maps a user/model-supplied path (either absolute, "<alias>/<rel>", or plain relative
// when a single authorized directory exists) into an un-resolved candidate OS path plus matched root.
func ResolveAliasInput(rawPath string, dirs []AuthorizedDir) (candidatePath string, dir AuthorizedDir, err error) {
	if len(dirs) == 0 {
		return "", AuthorizedDir{}, ErrNoAuthorizedDirs
	}
	if unsafe, reason := IsUnsafeRawPath(rawPath); unsafe {
		return "", AuthorizedDir{}, fmt.Errorf("%w: %s", ErrInvalidPath, reason)
	}
	trimmed := strings.TrimSpace(rawPath)
	norm := NormalizeSlash(trimmed)

	// Reject explicit home-dir expansion (~...) unless it matches an authorized dir after resolution;
	// on the shared pure layer, treat ~/... as invalid unless expanded by caller.
	if norm == "~" || strings.HasPrefix(norm, "~/") {
		if blocked, reason := CheckSensitivePath(norm); blocked {
			return "", AuthorizedDir{}, fmt.Errorf("%w: %s", ErrSensitiveFileBlocked, reason)
		}
		return "", AuthorizedDir{}, ErrPathOutsideAuthorizedDirs
	}

	// Absolute path: return directly; containment against all roots will be verified post-EvalSymlinks.
	if strings.HasPrefix(norm, "/") || hasWindowsDrivePrefix(norm) {
		return filepath.Clean(trimmed), AuthorizedDir{}, nil
	}

	// Check alias prefix ("<alias>" or "<alias>/<subpath>").
	for _, d := range dirs {
		alias := strings.TrimSpace(d.Alias)
		if alias == "" {
			continue
		}
		if norm == alias {
			return filepath.Clean(d.Path), d, nil
		}
		if strings.HasPrefix(norm, alias+"/") {
			sub := strings.TrimPrefix(norm, alias+"/")
			return filepath.Join(d.Path, filepath.FromSlash(sub)), d, nil
		}
	}

	// Single authorized directory default: relative path resolves inside dirs[0].
	if len(dirs) == 1 {
		return filepath.Join(dirs[0].Path, filepath.FromSlash(norm)), dirs[0], nil
	}

	// Multiple authorized directories without alias prefix: if caller passed "." or relative path,
	// default to dirs[0] only when it does not escape; otherwise require alias prefix.
	return filepath.Join(dirs[0].Path, filepath.FromSlash(norm)), dirs[0], nil
}

// ResolveAndValidateFS resolves symlinks on both authorized roots and the target path (walking up
// to the nearest existing ancestor when AllowNonExistent is true), verifies strict containment,
// enforces the non-bypassable sensitive file blacklist, and optionally verifies directory type.
func ResolveAndValidateFS(dirs []AuthorizedDir, rawPath string, opts ResolveOptions) (ResolvedPath, error) {
	if len(dirs) == 0 {
		return ResolvedPath{}, ErrNoAuthorizedDirs
	}
	if unsafe, reason := IsUnsafeRawPath(rawPath); unsafe {
		return ResolvedPath{}, fmt.Errorf("%w: %s", ErrInvalidPath, reason)
	}
	if blocked, reason := CheckSensitivePath(rawPath); blocked {
		return ResolvedPath{}, fmt.Errorf("%w: %s", ErrSensitiveFileBlocked, reason)
	}

	type resolvedRoot struct {
		alias    string
		realPath string
	}
	realRoots := make([]resolvedRoot, 0, len(dirs))
	rawRoots := make([]string, 0, len(dirs))
	for _, d := range dirs {
		cleanRoot := filepath.Clean(strings.TrimSpace(d.Path))
		if cleanRoot == "" {
			continue
		}
		rr, err := filepath.EvalSymlinks(cleanRoot)
		if err != nil {
			continue
		}
		rr = filepath.Clean(rr)
		alias := strings.TrimSpace(d.Alias)
		if alias == "" {
			alias = filepath.Base(rr)
		}
		realRoots = append(realRoots, resolvedRoot{alias: alias, realPath: rr})
		rawRoots = append(rawRoots, rr)
	}
	if len(realRoots) == 0 {
		return ResolvedPath{}, ErrNoAuthorizedDirs
	}

	candidate, _, err := ResolveAliasInput(rawPath, dirs)
	if err != nil {
		return ResolvedPath{}, err
	}
	absCandidate, err := filepath.Abs(candidate)
	if err != nil {
		return ResolvedPath{}, fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}

	realTarget, err := evalSymlinksTarget(absCandidate, opts.AllowNonExistent)
	if err != nil {
		return ResolvedPath{}, err
	}

	matchedRoot, rel, err := ValidateAuthorizedPath(rawRoots, realTarget)
	if err != nil {
		return ResolvedPath{}, err
	}

	if opts.RequireDir {
		info, statErr := os.Stat(realTarget)
		if statErr != nil {
			return ResolvedPath{}, statErr
		}
		if !info.IsDir() {
			return ResolvedPath{}, ErrDirectoryRequired
		}
	}

	alias := filepath.Base(matchedRoot)
	for _, rr := range realRoots {
		if rr.realPath == matchedRoot {
			alias = rr.alias
			break
		}
	}
	display := alias
	if rel != "" && rel != "." {
		display = alias + "/" + rel
	}

	return ResolvedPath{
		RealPath:    realTarget,
		RealRoot:    matchedRoot,
		RootAlias:   alias,
		RelPath:     rel,
		DisplayPath: display,
	}, nil
}

func evalSymlinksTarget(absPath string, allowNonExistent bool) (string, error) {
	realPath, err := filepath.EvalSymlinks(absPath)
	if err == nil {
		return filepath.Clean(realPath), nil
	}
	if !allowNonExistent || !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	// Walk upward to the closest existing ancestor, resolve symlinks there, and re-append
	// the non-existent tail components cleanly. Never walk past a dangling symlink.
	var tail []string
	cur := filepath.Clean(absPath)
	for {
		if lst, lErr := os.Lstat(cur); lErr == nil && lst.Mode()&os.ModeSymlink != 0 {
			if target, rErr := os.Readlink(cur); rErr == nil {
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(cur), target)
				}
				if blocked, reason := CheckSensitivePath(target); blocked {
					return "", fmt.Errorf("%w: %s", ErrSensitiveFileBlocked, reason)
				}
			}
			return "", ErrPathOutsideAuthorizedDirs
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		resolvedParent, pErr := filepath.EvalSymlinks(cur)
		if pErr == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolvedParent)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		if !errors.Is(pErr, os.ErrNotExist) {
			return "", pErr
		}
	}
}
