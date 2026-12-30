package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	clientDesktop              = "desktop"
	clientMacOS                = "macos"
	defaultMacOSReleaseTargets = "darwin-arm64,darwin-amd64"
	defaultMacOSScheme         = "FairyMac"
	defaultMacOSProjectName    = "FairyMac.xcodeproj"
)

// MacOSProjectConfig captures release-critical settings parsed from macos/project.yml.
type MacOSProjectConfig struct {
	ProjectName             string
	MarketingVersion        string
	CurrentProjectVersion   string
	ProductName             string
	ProductBundleIdentifier string
	EntitlementsRelPath     string
	HasFairyMacScheme       bool
}

// XcodeArchiveOptions configures a single-architecture xcodebuild archive invocation.
type XcodeArchiveOptions struct {
	ProjectName   string
	Scheme        string
	Configuration string
	ArchivePath   string
	Arch          string // "arm64" or "x86_64"
	Version       string
	BaseURL       string
	Channel       string
	PubKey        string
	SignIdentity  string
	SkipSignApp   bool
}

// MacOSBuildOptions configures BuildMacOSTargetArtifacts.
type MacOSBuildOptions struct {
	RepoRoot      string
	OutDir        string
	Target        string // "darwin-arm64" or "darwin-amd64"
	Version       string
	BaseURL       string
	Channel       string
	SignIdentity  string
	NotaryProfile string
	Keys          ReleaseKeyPair
	DryRun        bool
	SkipBuild     bool
	SkipSignApp   bool
	SkipNotarize  bool
	KeepXcodeProj bool
	PrebuiltApp   string
}

// runMacOSCmd is an overridable command hook for unit tests to verify exact
// working directory, environment (e.g. COPYFILE_DISABLE=1), and argv ordering.
var runMacOSCmd = func(dir string, extraEnv []string, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	return cmd.CombinedOutput()
}

// ValidateClientMode checks that client is either "desktop" or "macos".
func ValidateClientMode(client string) (string, error) {
	c := strings.TrimSpace(client)
	if c == "" {
		return clientDesktop, nil
	}
	if c != clientDesktop && c != clientMacOS {
		return "", fmt.Errorf("invalid --client %q (must be %q or %q)", client, clientDesktop, clientMacOS)
	}
	return c, nil
}

// ResolveReleaseTargets resolves and validates targets for the given client mode.
// When targetsExplicit is false and rawTargets is empty, mode-specific defaults are used.
func ResolveReleaseTargets(client, rawTargets string, targetsExplicit bool) ([]string, error) {
	c, err := ValidateClientMode(client)
	if err != nil {
		return nil, err
	}
	raw := strings.TrimSpace(rawTargets)
	if raw == "" && !targetsExplicit {
		if c == clientMacOS {
			raw = defaultMacOSReleaseTargets
		} else {
			raw = defaultReleaseTargets
		}
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	var targets []string
	for _, p := range parts {
		t := strings.TrimSpace(p)
		if t == "" {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		targets = append(targets, t)
	}
	if len(targets) == 0 {
		return nil, errors.New("no target platforms specified")
	}
	if c == clientMacOS {
		for _, t := range targets {
			if t != "darwin-arm64" && t != "darwin-amd64" {
				return nil, fmt.Errorf("--client macos only supports darwin-arm64 and darwin-amd64 targets; got %q", t)
			}
		}
	}
	return targets, nil
}

// MacOSArchForTarget maps a Fairy release target to the corresponding Xcode ARCHS value.
func MacOSArchForTarget(target string) (string, error) {
	switch strings.TrimSpace(target) {
	case "darwin-arm64":
		return "arm64", nil
	case "darwin-amd64":
		return "x86_64", nil
	default:
		return "", fmt.Errorf("unsupported macOS target %q (expected darwin-arm64 or darwin-amd64)", target)
	}
}

// ParsePrebuiltAppMap parses --prebuilt-app into a target -> Fairy.app path map.
// Accepts either a single path (applied to all requested targets) or comma-separated
// target=path pairs (e.g. "darwin-arm64=/a/Fairy.app,darwin-amd64=/b/Fairy.app").
func ParsePrebuiltAppMap(spec string, targets []string) (map[string]string, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	res := make(map[string]string, len(targets))
	if !strings.Contains(spec, "=") {
		for _, t := range targets {
			res[t] = spec
		}
		return res, nil
	}
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		k, v, ok := strings.Cut(item, "=")
		if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("invalid --prebuilt-app entry %q (expected <target>=<path>)", item)
		}
		res[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	for _, t := range targets {
		if _, ok := res[t]; !ok {
			return nil, fmt.Errorf("--prebuilt-app missing entry for target %q", t)
		}
	}
	return res, nil
}

// ParseMacOSProjectYML extracts key XcodeGen fields from macos/project.yml content
// using a deterministic indentation-aware YAML scanner (zero external dependencies).
func ParseMacOSProjectYML(content string) (MacOSProjectConfig, error) {
	type stackFrame struct {
		indent int
		key    string
	}
	var stack []stackFrame
	values := make(map[string]string)

	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(rawLine) - len(strings.TrimLeft(rawLine, " "))
		// Skip YAML sequence entries ("- ..."), while resetting deeper frames.
		if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
			for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
				stack = stack[:len(stack)-1]
			}
			continue
		}

		colonIdx := indexUnquotedColon(trimmed)
		if colonIdx <= 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:colonIdx])
		valRaw := strings.TrimSpace(trimmed[colonIdx+1:])
		val := unquoteYAMLScalar(stripYAMLInlineComment(valRaw))

		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		stack = append(stack, stackFrame{indent: indent, key: key})

		pathParts := make([]string, len(stack))
		for i, f := range stack {
			pathParts[i] = f.key
		}
		fullKey := strings.Join(pathParts, ".")
		if val != "" {
			values[fullKey] = val
		} else {
			if _, exists := values[fullKey]; !exists {
				values[fullKey] = ""
			}
		}
	}

	cfg := MacOSProjectConfig{
		ProjectName:           values["name"],
		MarketingVersion:      firstNonEmpty(values["targets.Fairy.settings.base.MARKETING_VERSION"], values["settings.base.MARKETING_VERSION"]),
		CurrentProjectVersion: firstNonEmpty(values["targets.Fairy.settings.base.CURRENT_PROJECT_VERSION"], values["settings.base.CURRENT_PROJECT_VERSION"]),
		ProductName:           firstNonEmpty(values["targets.Fairy.settings.base.PRODUCT_NAME"], values["settings.base.PRODUCT_NAME"]),
		ProductBundleIdentifier: firstNonEmpty(
			values["targets.Fairy.settings.base.PRODUCT_BUNDLE_IDENTIFIER"],
			values["settings.base.PRODUCT_BUNDLE_IDENTIFIER"],
		),
		EntitlementsRelPath: firstNonEmpty(
			values["targets.Fairy.settings.base.CODE_SIGN_ENTITLEMENTS"],
			values["settings.base.CODE_SIGN_ENTITLEMENTS"],
		),
	}
	if _, ok := values["schemes.FairyMac"]; ok {
		cfg.HasFairyMacScheme = true
	}

	if cfg.MarketingVersion == "" {
		return MacOSProjectConfig{}, errors.New("macos/project.yml missing MARKETING_VERSION")
	}
	if cfg.ProductBundleIdentifier == "" {
		return MacOSProjectConfig{}, errors.New("macos/project.yml missing PRODUCT_BUNDLE_IDENTIFIER")
	}
	return cfg, nil
}

func indexUnquotedColon(s string) int {
	inSingle := false
	inDouble := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case ':':
			if !inSingle && !inDouble {
				if i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t' {
					return i
				}
			}
		}
	}
	return -1
}

func stripYAMLInlineComment(s string) string {
	inSingle := false
	inDouble := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			if !inSingle && !inDouble && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
				return strings.TrimSpace(s[:i])
			}
		}
	}
	return strings.TrimSpace(s)
}

func unquoteYAMLScalar(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ValidateMacOSProjectYML reads macos/project.yml under repoRoot and validates that
// MARKETING_VERSION matches expectedVersion and PRODUCT_BUNDLE_IDENTIFIER == com.eloxt.fairy.
func ValidateMacOSProjectYML(repoRoot, expectedVersion string) (MacOSProjectConfig, error) {
	ymlPath := filepath.Join(repoRoot, "macos", "project.yml")
	raw, err := os.ReadFile(ymlPath)
	if err != nil {
		return MacOSProjectConfig{}, fmt.Errorf("read macos/project.yml: %w", err)
	}
	cfg, err := ParseMacOSProjectYML(string(raw))
	if err != nil {
		return MacOSProjectConfig{}, err
	}
	wantVer := strings.TrimPrefix(strings.TrimSpace(expectedVersion), "v")
	gotVer := strings.TrimPrefix(strings.TrimSpace(cfg.MarketingVersion), "v")
	if gotVer != wantVer {
		return MacOSProjectConfig{}, fmt.Errorf("macos/project.yml MARKETING_VERSION %q does not match release version %q", cfg.MarketingVersion, expectedVersion)
	}
	if cfg.ProductBundleIdentifier != fairyAppIdentifier {
		return MacOSProjectConfig{}, fmt.Errorf("macos/project.yml PRODUCT_BUNDLE_IDENTIFIER %q does not match required %q", cfg.ProductBundleIdentifier, fairyAppIdentifier)
	}
	return cfg, nil
}

// BuildXcodeGenArgs returns the xcodegen CLI arguments.
func BuildXcodeGenArgs() []string {
	return []string{"generate"}
}

// BuildXcodeArchiveArgs constructs the xcodebuild archive command arguments.
func BuildXcodeArchiveArgs(opts XcodeArchiveOptions) ([]string, error) {
	proj := strings.TrimSpace(opts.ProjectName)
	if proj == "" {
		proj = defaultMacOSProjectName
	}
	scheme := strings.TrimSpace(opts.Scheme)
	if scheme == "" {
		scheme = defaultMacOSScheme
	}
	cfg := strings.TrimSpace(opts.Configuration)
	if cfg == "" {
		cfg = "Release"
	}
	arch := strings.TrimSpace(opts.Arch)
	if arch != "arm64" && arch != "x86_64" {
		return nil, fmt.Errorf("invalid Xcode ARCHS %q (expected arm64 or x86_64)", arch)
	}
	if strings.TrimSpace(opts.ArchivePath) == "" {
		return nil, errors.New("empty archive path")
	}
	version := strings.TrimPrefix(strings.TrimSpace(opts.Version), "v")
	if version == "" {
		return nil, errors.New("empty MARKETING_VERSION for xcodebuild archive")
	}

	args := []string{
		"archive",
		"-project", proj,
		"-scheme", scheme,
		"-configuration", cfg,
		"-destination", "generic/platform=macOS",
		"-archivePath", opts.ArchivePath,
		"ARCHS=" + arch,
		"ONLY_ACTIVE_ARCH=NO",
		"MARKETING_VERSION=" + version,
	}
	if base := strings.TrimSpace(opts.BaseURL); base != "" {
		args = append(args, "FAIRY_UPDATE_FEED_BASE_URL="+base)
	}
	if ch := strings.TrimSpace(opts.Channel); ch != "" {
		args = append(args, "FAIRY_UPDATE_CHANNEL="+ch)
	}
	if pk := strings.TrimSpace(opts.PubKey); pk != "" {
		args = append(args, "FAIRY_UPDATE_ED25519_PUBKEY="+pk)
	}

	id := strings.TrimSpace(opts.SignIdentity)
	if opts.SkipSignApp || id == "" || id == "-" {
		args = append(args,
			"CODE_SIGNING_ALLOWED=NO",
			"CODE_SIGNING_REQUIRED=NO",
			"CODE_SIGN_IDENTITY=",
		)
	} else {
		args = append(args,
			"CODE_SIGN_STYLE=Manual",
			"CODE_SIGN_IDENTITY="+id,
			"ENABLE_HARDENED_RUNTIME=YES",
		)
	}
	return args, nil
}

// BuildMacOSCodesignArgs constructs the codesign invocation for Fairy.app.
func BuildMacOSCodesignArgs(appDir, signIdentity, entitlementsPath string) []string {
	id := strings.TrimSpace(signIdentity)
	if id == "" {
		id = "-"
	}
	args := []string{"--force", "--deep"}
	if id != "-" {
		args = append(args, "--options", "runtime", "--timestamp")
		if ent := strings.TrimSpace(entitlementsPath); ent != "" {
			args = append(args, "--entitlements", ent)
		}
	}
	args = append(args, "--sign", id, appDir)
	return args
}

// ParseInfoPlistStrings parses top-level string keys from an XML Info.plist payload.
func ParseInfoPlistStrings(xmlBytes []byte) (map[string]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(xmlBytes))
	out := make(map[string]string)

	inTopDict := false
	dictDepth := 0
	var currentKey string
	expectingVal := false

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse Info.plist XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "dict":
				dictDepth++
				if dictDepth == 1 {
					inTopDict = true
				} else if inTopDict && dictDepth == 2 && expectingVal {
					// Nested dict value for currentKey: consume via depth tracking.
					currentKey = ""
					expectingVal = false
				}
			case "key":
				if inTopDict && dictDepth == 1 {
					var k string
					if err := dec.DecodeElement(&k, &t); err != nil {
						return nil, fmt.Errorf("decode plist key: %w", err)
					}
					currentKey = strings.TrimSpace(k)
					expectingVal = true
				}
			case "string":
				if inTopDict && dictDepth == 1 && expectingVal {
					var v string
					if err := dec.DecodeElement(&v, &t); err != nil {
						return nil, fmt.Errorf("decode plist string for %q: %w", currentKey, err)
					}
					out[currentKey] = strings.TrimSpace(v)
					currentKey = ""
					expectingVal = false
				}
			default:
				if inTopDict && dictDepth == 1 && expectingVal {
					if err := dec.Skip(); err != nil {
						return nil, fmt.Errorf("skip plist element %q: %w", t.Name.Local, err)
					}
					currentKey = ""
					expectingVal = false
				}
			}
		case xml.EndElement:
			if t.Name.Local == "dict" {
				dictDepth--
				if dictDepth <= 0 {
					inTopDict = false
				}
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("Info.plist contains no string keys")
	}
	return out, nil
}

// ValidateMacAppInfoPlist hard-verifies that <appDir>/Contents/Info.plist has
// CFBundleIdentifier == expectedBundleID and CFBundleShortVersionString == expectedVersion (without leading "v").
func ValidateMacAppInfoPlist(appDir, expectedBundleID, expectedVersion string) error {
	plistPath := filepath.Join(appDir, "Contents", "Info.plist")
	raw, err := os.ReadFile(plistPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", plistPath, err)
	}
	// Binary plist support (Xcode sometimes compiles Info.plist into bplist00 format).
	if bytes.HasPrefix(raw, []byte("bplist")) {
		xmlOut, convErr := runMacOSCmd("", nil, "plutil", "-convert", "xml1", "-o", "-", plistPath)
		if convErr != nil {
			return fmt.Errorf("convert binary Info.plist via plutil: %w (%s)", convErr, strings.TrimSpace(string(xmlOut)))
		}
		raw = xmlOut
	}
	kv, err := ParseInfoPlistStrings(raw)
	if err != nil {
		return fmt.Errorf("parse %s: %w", plistPath, err)
	}

	gotID := strings.TrimSpace(kv["CFBundleIdentifier"])
	if gotID != expectedBundleID {
		return fmt.Errorf("Info.plist CFBundleIdentifier mismatch: got %q, want %q", gotID, expectedBundleID)
	}

	wantVer := strings.TrimPrefix(strings.TrimSpace(expectedVersion), "v")
	gotVer := strings.TrimSpace(kv["CFBundleShortVersionString"])
	if gotVer != wantVer {
		return fmt.Errorf("Info.plist CFBundleShortVersionString mismatch: got %q, want %q", gotVer, wantVer)
	}
	return nil
}

// PackMacAppTarGz packages Fairy.app into destPath (.tar.gz) with COPYFILE_DISABLE=1
// and zero host UID/GID/username metadata, then immediately self-verifies the archive
// with pure-Go archive/tar + compress/gzip.
func PackMacAppTarGz(appDir, destPath string) error {
	cleanApp := filepath.Clean(appDir)
	if filepath.Base(cleanApp) != "Fairy.app" {
		return fmt.Errorf("expected Fairy.app bundle path, got %q", appDir)
	}
	info, err := os.Stat(cleanApp)
	if err != nil {
		return fmt.Errorf("stat %s: %w", cleanApp, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", cleanApp)
	}

	// Ensure COPYFILE_DISABLE=1 is active in process env during packaging as well as child commands.
	prevCopyfile, hadCopyfile := os.LookupEnv("COPYFILE_DISABLE")
	_ = os.Setenv("COPYFILE_DISABLE", "1")
	defer func() {
		if hadCopyfile {
			_ = os.Setenv("COPYFILE_DISABLE", prevCopyfile)
		} else {
			_ = os.Unsetenv("COPYFILE_DISABLE")
		}
	}()

	parentDir := filepath.Dir(cleanApp)
	if err := WriteTarGzArchive(destPath, parentDir, []string{"Fairy.app"}, "Fairy.app/Contents/MacOS/Fairy"); err != nil {
		return fmt.Errorf("pack %s: %w", filepath.Base(destPath), err)
	}
	if err := VerifyMacAppTarGz(destPath); err != nil {
		return fmt.Errorf("verify packed archive %s: %w", filepath.Base(destPath), err)
	}
	return nil
}

// VerifyMacAppTarGz performs strict pure-Go archive/tar + compress/gzip inspection
// aligned with macos/FairyMac/Updater/AppBundleInstaller.swift:
//   - non-empty archive
//   - strictly single top-level directory "Fairy.app"
//   - zero AppleDouble (._*), .DS_Store, .git, .env entries
//   - zero path traversal (".."), absolute paths, or backslashes
//   - only Dir / Reg / Symlink entries, zero special permission bits (setuid/setgid/sticky)
//   - zero escaping, absolute, or cyclic symlinks
//   - zero host UID/GID/Uname/Gname leakage
//   - contains Fairy.app/Contents/Info.plist
func VerifyMacAppTarGz(tarGzPath string) error {
	f, err := os.Open(tarGzPath)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open gzip stream: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	topLevels := make(map[string]struct{})
	symlinks := make(map[string]string)
	hasInfoPlist := false
	entryCount := 0

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar header: %w", err)
		}
		if hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		entryCount++

		rawName := hdr.Name
		if rawName == "" || strings.ContainsRune(rawName, '\x00') || strings.Contains(rawName, "\\") {
			return fmt.Errorf("unsafe archive entry path %q", rawName)
		}
		if strings.HasPrefix(rawName, "/") {
			return fmt.Errorf("unsafe absolute archive path %q", rawName)
		}
		trimmed := strings.TrimPrefix(rawName, "./")
		trimmed = strings.TrimSuffix(trimmed, "/")
		if trimmed == "" || trimmed == "." {
			return fmt.Errorf("unsafe root archive entry %q", rawName)
		}

		segments := strings.Split(trimmed, "/")
		for _, seg := range segments {
			if seg == "" || seg == "." || seg == ".." {
				return fmt.Errorf("unsafe path traversal segment in %q", rawName)
			}
			if shouldSkipArchiveEntry(seg) {
				return fmt.Errorf("forbidden junk/AppleDouble entry %q", rawName)
			}
		}

		topLevels[segments[0]] = struct{}{}
		if segments[0] != "Fairy.app" {
			return fmt.Errorf("unexpected top-level archive entry %q (expected strictly Fairy.app)", segments[0])
		}

		// Reject special permission bits (setuid/setgid/sticky).
		if hdr.Mode&0o7000 != 0 {
			return fmt.Errorf("unsafe special permission bits 0o%o on %q", hdr.Mode, rawName)
		}

		// Reject leaked host user metadata.
		if hdr.Uid != 0 || hdr.Gid != 0 || hdr.Uname != "" || hdr.Gname != "" {
			return fmt.Errorf("leaked host user metadata on %q (uid=%d gid=%d uname=%q gname=%q)", rawName, hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname)
		}

		cleanPath := path.Clean(trimmed)
		switch hdr.Typeflag {
		case tar.TypeDir:
			// valid
		case tar.TypeReg, tar.TypeRegA:
			if cleanPath == "Fairy.app/Contents/Info.plist" {
				hasInfoPlist = true
			}
		case tar.TypeSymlink:
			target := hdr.Linkname
			if target == "" || strings.HasPrefix(target, "/") || strings.ContainsRune(target, '\x00') || strings.Contains(target, "\\") {
				return fmt.Errorf("unsafe symlink %q -> %q", rawName, target)
			}
			resolved := path.Clean(path.Join(path.Dir(cleanPath), target))
			if resolved != "Fairy.app" && !strings.HasPrefix(resolved, "Fairy.app/") {
				return fmt.Errorf("escaping symlink %q -> %q (resolves to %q)", rawName, target, resolved)
			}
			symlinks[cleanPath] = resolved
		default:
			return fmt.Errorf("unsupported tar entry type %q on %q", string(hdr.Typeflag), rawName)
		}
	}

	if entryCount == 0 {
		return errors.New("archive is empty")
	}
	if len(topLevels) != 1 {
		found := make([]string, 0, len(topLevels))
		for k := range topLevels {
			found = append(found, k)
		}
		sort.Strings(found)
		return fmt.Errorf("archive must have strictly one top-level Fairy.app directory, found: %v", found)
	}
	if _, ok := topLevels["Fairy.app"]; !ok {
		return errors.New("archive missing top-level Fairy.app directory")
	}
	if !hasInfoPlist {
		return errors.New("archive missing Fairy.app/Contents/Info.plist")
	}

	// Detect cyclic symlink chains.
	for start := range symlinks {
		visited := map[string]bool{start: true}
		cur := symlinks[start]
		for steps := 0; steps < len(symlinks)+2; steps++ {
			next, ok := symlinks[cur]
			if !ok {
				break
			}
			if visited[next] {
				return fmt.Errorf("cyclic symlink detected at %q", start)
			}
			visited[next] = true
			cur = next
		}
	}

	return nil
}

func resolveMacOSEntitlementsPath(repoRoot string, projCfg MacOSProjectConfig) string {
	candidates := []string{}
	if rel := strings.TrimSpace(projCfg.EntitlementsRelPath); rel != "" {
		candidates = append(candidates, filepath.Join(repoRoot, "macos", filepath.FromSlash(rel)))
	}
	candidates = append(candidates,
		filepath.Join(repoRoot, "macos", "FairyMac", "Resources", "FairyMac.entitlements"),
		filepath.Join(repoRoot, "macos", "FairyMac", "FairyMac.entitlements"),
	)
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	if len(candidates) > 0 {
		return candidates[0]
	}
	return ""
}

func codesignAndNotarizeMacOSApp(appDir, signIdentity, notaryProfile, entitlementsPath string, skipSignApp, skipNotarize bool) error {
	if skipSignApp {
		return nil
	}
	id := strings.TrimSpace(signIdentity)
	if id == "" {
		id = "-"
	}
	signArgs := BuildMacOSCodesignArgs(appDir, id, entitlementsPath)
	if out, err := runMacOSCmd("", []string{"COPYFILE_DISABLE=1"}, "codesign", signArgs...); err != nil {
		return fmt.Errorf("codesign macOS app failed: %w\n%s", err, string(out))
	}
	if out, err := runMacOSCmd("", nil, "codesign", "--verify", "--deep", "--strict", appDir); err != nil {
		return fmt.Errorf("codesign verify macOS app failed: %w\n%s", err, string(out))
	}

	if id != "-" && !skipNotarize && strings.TrimSpace(notaryProfile) != "" {
		notaryZip := filepath.Join(filepath.Dir(appDir), "Fairy-notary.zip")
		_ = os.Remove(notaryZip)
		defer os.Remove(notaryZip)

		if out, err := runMacOSCmd("", []string{"COPYFILE_DISABLE=1"}, "ditto", "-c", "-k", "--keepParent", appDir, notaryZip); err != nil {
			return fmt.Errorf("ditto zip for notarization failed: %w\n%s", err, string(out))
		}
		if out, err := runMacOSCmd("", nil, "xcrun", "notarytool", "submit", notaryZip, "--keychain-profile", notaryProfile, "--wait"); err != nil {
			return fmt.Errorf("notarytool submit app failed: %w\n%s", err, string(out))
		}
		if out, err := runMacOSCmd("", nil, "xcrun", "stapler", "staple", appDir); err != nil {
			return fmt.Errorf("stapler staple app failed: %w\n%s", err, string(out))
		}
		if out, err := runMacOSCmd("", nil, "xcrun", "stapler", "validate", appDir); err != nil {
			return fmt.Errorf("stapler validate app failed: %w\n%s", err, string(out))
		}
	}
	return nil
}

func buildMacOSDMG(appDir, dmgPath, signIdentity, notaryProfile string, skipSignApp, skipNotarize bool) error {
	_ = os.Remove(dmgPath)
	dmgStage := dmgPath + ".stage"
	_ = os.RemoveAll(dmgStage)
	if err := os.MkdirAll(dmgStage, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(dmgStage)

	if out, err := runMacOSCmd("", []string{"COPYFILE_DISABLE=1"}, "cp", "-R", appDir, filepath.Join(dmgStage, "Fairy.app")); err != nil {
		return fmt.Errorf("stage dmg app failed: %w\n%s", err, string(out))
	}
	_ = os.Symlink("/Applications", filepath.Join(dmgStage, "Applications"))

	if out, err := runMacOSCmd("", []string{"COPYFILE_DISABLE=1"}, "hdiutil", "create", "-volname", "Fairy", "-srcfolder", dmgStage, "-ov", "-format", "UDZO", dmgPath); err != nil {
		return fmt.Errorf("hdiutil create dmg failed: %w\n%s", err, string(out))
	}

	id := strings.TrimSpace(signIdentity)
	if !skipSignApp && id != "" && id != "-" {
		if out, err := runMacOSCmd("", nil, "codesign", "--force", "--sign", id, "--timestamp", dmgPath); err != nil {
			return fmt.Errorf("codesign dmg failed: %w\n%s", err, string(out))
		}
		if !skipNotarize && strings.TrimSpace(notaryProfile) != "" {
			if out, err := runMacOSCmd("", nil, "xcrun", "notarytool", "submit", dmgPath, "--keychain-profile", notaryProfile, "--wait"); err != nil {
				return fmt.Errorf("notarytool submit dmg failed: %w\n%s", err, string(out))
			}
			if out, err := runMacOSCmd("", nil, "xcrun", "stapler", "staple", dmgPath); err != nil {
				return fmt.Errorf("stapler staple dmg failed: %w\n%s", err, string(out))
			}
		}
	}
	return nil
}

// copyDirClean copies srcDir to dstDir preserving regular files, directories, executable bits,
// and symlinks while skipping AppleDouble/junk files.
func copyDirClean(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if shouldSkipArchiveEntry(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(dstDir, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, dst)
		}
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		return os.WriteFile(dst, data, mode)
	})
}

// BuildMacOSTargetArtifacts builds (via XcodeGen + xcodebuild archive, or from prebuiltApp / skipBuild),
// validates Info.plist, signs/notarizes, packs Fairy-<ver>-darwin-<arch>.tar.gz + .dmg, and signs
// the archive (Domains 4 & 5) and installer (Domain 3) with Ed25519.
func BuildMacOSTargetArtifacts(opts MacOSBuildOptions, projCfg MacOSProjectConfig) (TargetArtifact, error) {
	xcodeArch, err := MacOSArchForTarget(opts.Target)
	if err != nil {
		return TargetArtifact{}, err
	}
	if !opts.SkipSignApp && !opts.SkipNotarize {
		if err := ValidateSigningPolicy(opts.SignIdentity, opts.NotaryProfile); err != nil {
			return TargetArtifact{}, err
		}
	}

	stageDir := filepath.Join(opts.OutDir, "stage", opts.Target)
	_ = os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return TargetArtifact{}, err
	}

	appDir := filepath.Join(stageDir, "Fairy.app")
	archiveName := fmt.Sprintf("Fairy-%s-%s.tar.gz", opts.Version, opts.Target)
	archivePath := filepath.Join(opts.OutDir, archiveName)
	dmgName := fmt.Sprintf("Fairy-%s-%s.dmg", opts.Version, opts.Target)
	dmgPath := filepath.Join(opts.OutDir, dmgName)

	switch {
	case strings.TrimSpace(opts.PrebuiltApp) != "":
		if err := copyDirClean(opts.PrebuiltApp, appDir); err != nil {
			return TargetArtifact{}, fmt.Errorf("stage prebuilt Fairy.app from %s: %w", opts.PrebuiltApp, err)
		}

	case opts.SkipBuild:
		macOSDir := filepath.Join(appDir, "Contents", "MacOS")
		if err := os.MkdirAll(macOSDir, 0o755); err != nil {
			return TargetArtifact{}, err
		}
		if err := os.WriteFile(filepath.Join(macOSDir, "Fairy"), []byte("dry-run-fairymac-"+opts.Target+"-"+opts.Version), 0o755); err != nil {
			return TargetArtifact{}, err
		}
		plist := renderMacInfoPlist(opts.Version)
		if err := os.WriteFile(filepath.Join(appDir, "Contents", "Info.plist"), []byte(plist), 0o644); err != nil {
			return TargetArtifact{}, err
		}

	default:
		macosDir := filepath.Join(opts.RepoRoot, "macos")
		projDir := filepath.Join(macosDir, defaultMacOSProjectName)
		_, statErr := os.Stat(projDir)
		existedBefore := statErr == nil

		if out, err := runMacOSCmd(macosDir, nil, "xcodegen", BuildXcodeGenArgs()...); err != nil {
			return TargetArtifact{}, fmt.Errorf("xcodegen generate failed: %w\n%s", err, string(out))
		}
		if !existedBefore && !opts.KeepXcodeProj {
			defer os.RemoveAll(projDir)
		}

		xcarchivePath := filepath.Join(stageDir, fmt.Sprintf("FairyMac-%s.xcarchive", xcodeArch))
		archiveArgs, err := BuildXcodeArchiveArgs(XcodeArchiveOptions{
			ProjectName:   defaultMacOSProjectName,
			Scheme:        defaultMacOSScheme,
			Configuration: "Release",
			ArchivePath:   xcarchivePath,
			Arch:          xcodeArch,
			Version:       opts.Version,
			BaseURL:       opts.BaseURL,
			Channel:       opts.Channel,
			PubKey:        opts.Keys.PubB64,
			SignIdentity:  opts.SignIdentity,
			SkipSignApp:   opts.SkipSignApp,
		})
		if err != nil {
			return TargetArtifact{}, err
		}
		if out, err := runMacOSCmd(macosDir, []string{"COPYFILE_DISABLE=1"}, "xcodebuild", archiveArgs...); err != nil {
			return TargetArtifact{}, fmt.Errorf("xcodebuild archive %s failed: %w\n%s", opts.Target, err, string(out))
		}

		archivedApp := filepath.Join(xcarchivePath, "Products", "Applications", "Fairy.app")
		if err := copyDirClean(archivedApp, appDir); err != nil {
			return TargetArtifact{}, fmt.Errorf("extract Fairy.app from %s: %w", xcarchivePath, err)
		}
	}

	// Hard-verify Info.plist (CFBundleIdentifier == com.eloxt.fairy and CFBundleShortVersionString == version).
	if err := ValidateMacAppInfoPlist(appDir, fairyAppIdentifier, opts.Version); err != nil {
		return TargetArtifact{}, fmt.Errorf("validate %s Info.plist: %w", opts.Target, err)
	}

	// Sign and optionally notarize/staple Fairy.app before packing .tar.gz and .dmg.
	if isDarwinHost() && !opts.SkipBuild && !opts.SkipSignApp {
		entPath := resolveMacOSEntitlementsPath(opts.RepoRoot, projCfg)
		if err := codesignAndNotarizeMacOSApp(appDir, opts.SignIdentity, opts.NotaryProfile, entPath, opts.SkipSignApp, opts.SkipNotarize); err != nil {
			return TargetArtifact{}, err
		}
	}

	// Pack and strictly self-verify Fairy-<ver>-darwin-<arch>.tar.gz.
	if err := PackMacAppTarGz(appDir, archivePath); err != nil {
		return TargetArtifact{}, err
	}

	// Pack Fairy-<ver>-darwin-<arch>.dmg.
	var installerName, installerPath string
	if isDarwinHost() && !opts.SkipBuild {
		if err := buildMacOSDMG(appDir, dmgPath, opts.SignIdentity, opts.NotaryProfile, opts.SkipSignApp, opts.SkipNotarize); err != nil {
			return TargetArtifact{}, err
		}
		installerName = dmgName
		installerPath = dmgPath
	} else if opts.SkipBuild || opts.DryRun {
		if err := os.WriteFile(dmgPath, []byte("dry-run-fairymac-dmg-"+opts.Target+"-"+opts.Version), 0o644); err != nil {
			return TargetArtifact{}, err
		}
		installerName = dmgName
		installerPath = dmgPath
	}

	digest, shaHex, size, err := FileSHA256(archivePath)
	if err != nil {
		return TargetArtifact{}, err
	}
	sig1, sig2, err := opts.Keys.SignMyGoArtifact("archive", opts.Target, opts.Version, "", digest)
	if err != nil {
		return TargetArtifact{}, err
	}

	art := TargetArtifact{
		Target:        opts.Target,
		ArchiveName:   archiveName,
		ArchivePath:   archivePath,
		ArchiveSHA256: shaHex,
		ArchiveSize:   size,
		ArchiveSig1:   sig1,
		ArchiveSig2:   sig2,
		ManifestName:  "update-" + opts.Target + ".json",
	}

	if installerPath != "" {
		_, instHex, instSize, err := FileSHA256(installerPath)
		if err != nil {
			return TargetArtifact{}, err
		}
		instSig, err := opts.Keys.SignInstaller(opts.Target, opts.Version, instHex)
		if err != nil {
			return TargetArtifact{}, err
		}
		art.InstallerName = installerName
		art.InstallerPath = installerPath
		art.InstallerSHA256 = instHex
		art.InstallerSize = instSize
		art.InstallerSig = instSig
	}

	return art, nil
}

// VerifyAllFiveDomains cross-verifies all 5 Fairy Plan A+ Ed25519 signature domains
// locally against generated manifests and artifacts (aligned with Ed25519Verifier.swift):
//   - Domain 1: latest.json.sig ("fairy-latest-v1\n" + rawJSON)
//   - Domain 2: SHA256SUMS.txt.sig ("fairy-sha256sums-v1\n" + rawSums)
//   - Domain 3: platforms.<target>.installer_sig ("fairy-installer-v1\n...")
//   - Domain 4: update-<target>.json -> signature (raw 32-byte SHA-256 digest)
//   - Domain 5: update-<target>.json -> signature2 ("mygo-update-file-2\n...")
func VerifyAllFiveDomains(
	pub ed25519.PublicKey,
	version string,
	latestJSON []byte,
	latestSig string,
	sumsTxt []byte,
	sumsSig string,
	artifacts []TargetArtifact,
) error {
	// Domain 1
	if err := VerifyLatestManifestSig(pub, latestJSON, latestSig); err != nil {
		return fmt.Errorf("domain 1 (latest.json.sig): %w", err)
	}
	var latest LatestManifest
	if err := json.Unmarshal(latestJSON, &latest); err != nil {
		return fmt.Errorf("parse latest.json: %w", err)
	}

	// Domain 2
	if err := VerifySHA256SumsSig(pub, sumsTxt, sumsSig); err != nil {
		return fmt.Errorf("domain 2 (SHA256SUMS.txt.sig): %w", err)
	}
	sumsStr := string(sumsTxt)

	for _, art := range artifacts {
		expectedArchiveRow := fmt.Sprintf("%s  %s\n", art.ArchiveSHA256, art.ArchiveName)
		if !strings.Contains(sumsStr, expectedArchiveRow) {
			return fmt.Errorf("SHA256SUMS.txt missing row for %s", art.ArchiveName)
		}

		// Domain 3: installer_sig in latest.json
		plat, ok := latest.Platforms[art.Target]
		if !ok {
			return fmt.Errorf("latest.json missing platform %q", art.Target)
		}
		if art.InstallerName != "" {
			expectedInstRow := fmt.Sprintf("%s  %s\n", art.InstallerSHA256, art.InstallerName)
			if !strings.Contains(sumsStr, expectedInstRow) {
				return fmt.Errorf("SHA256SUMS.txt missing row for %s", art.InstallerName)
			}
			if plat.InstallerSig == "" {
				return fmt.Errorf("latest.json platforms.%s missing installer_sig", art.Target)
			}
			if err := VerifyInstallerSig(pub, art.Target, version, plat.InstallerSHA256, plat.InstallerSig); err != nil {
				return fmt.Errorf("domain 3 (installer_sig for %s): %w", art.Target, err)
			}
		}

		// Parse update-<target>.json and verify Domains 4 & 5.
		var mm MyGoManifest
		if err := json.Unmarshal(art.ManifestJSON, &mm); err != nil {
			return fmt.Errorf("parse %s: %w", art.ManifestName, err)
		}
		digest, err := hex.DecodeString(art.ArchiveSHA256)
		if err != nil || len(digest) != 32 {
			return fmt.Errorf("decode archive sha256 for %s: %w", art.Target, err)
		}

		// Domain 4: legacy V1 raw 32-byte digest signature
		sig1Raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(mm.Signature))
		if err != nil || len(sig1Raw) != ed25519.SignatureSize {
			return fmt.Errorf("domain 4 (signature for %s): invalid base64 signature", art.Target)
		}
		if !ed25519.Verify(pub, digest, sig1Raw) {
			return fmt.Errorf("domain 4 (signature for %s): verification failed", art.Target)
		}

		// Domain 5: V2 domain-separated statement signature2
		sig2Raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(mm.Signature2))
		if err != nil || len(sig2Raw) != ed25519.SignatureSize {
			return fmt.Errorf("domain 5 (signature2 for %s): invalid base64 signature2", art.Target)
		}
		stmt := MyGoFileStatement("archive", art.Target, mm.Version, "", digest)
		if !ed25519.Verify(pub, stmt, sig2Raw) {
			return fmt.Errorf("domain 5 (signature2 for %s): verification failed", art.Target)
		}
	}

	return nil
}
