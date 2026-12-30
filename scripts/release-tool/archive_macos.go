package main

import (
	"archive/tar"
	"bufio"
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
	"regexp"
	"sort"
	"strings"
)

const (
	clientDesktop              = "desktop"
	clientMacOS                = "macos"
	defaultMacOSReleaseTargets = "darwin-arm64,darwin-amd64"
	defaultMacOSScheme         = "FairyMac"
	defaultMacOSProjectName    = "FairyMac.xcodeproj"
	maxSymlinkExpansionDepth   = 32
)

// Overridable in tests to verify decompression-bomb rejection without allocating 2 GiB.
var maxMacOSArchiveDecompressedBytes int64 = 2 << 30 // 2 GiB

var bundleVersionPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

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

// MacAppUpdateMetadataExpectation specifies expected update keys in Info.plist
// for real/prebuilt macOS app bundles (aligned with PlanAUpdater.swift).
type MacAppUpdateMetadataExpectation struct {
	PubKey string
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
	SkipUpload    bool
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

// runMacOSCmdSplit separates stdout and stderr (used e.g. for plutil XML conversion
// so diagnostic warnings on stderr never corrupt parsed XML).
var runMacOSCmdSplit = func(dir string, extraEnv []string, name string, args ...string) (stdout, stderr []byte, err error) {
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), err
}

// ValidateCLIArgSafety rejects leading-dash flag-injection values for signing identity
// (except exact "-" for ad-hoc signing) and notary profile.
func ValidateCLIArgSafety(signIdentity, notaryProfile string) error {
	id := strings.TrimSpace(signIdentity)
	if id != "" && id != "-" && strings.HasPrefix(id, "-") {
		return fmt.Errorf("invalid --sign-identity %q: leading '-' is only permitted for ad-hoc '-'", signIdentity)
	}
	np := strings.TrimSpace(notaryProfile)
	if strings.HasPrefix(np, "-") {
		return fmt.Errorf("invalid APPLE_NOTARY_PROFILE %q: must not start with '-'", notaryProfile)
	}
	return nil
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

// ParsePrebuiltAppMap parses --prebuilt-app into a target -> absolute Fairy.app path map.
// Accepts either a single path (applied to all requested targets) or comma-separated
// target=path pairs (e.g. "darwin-arm64=/a/Fairy.app,darwin-amd64=/b/Fairy.app").
func ParsePrebuiltAppMap(spec string, targets []string) (map[string]string, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	res := make(map[string]string, len(targets))
	if !strings.Contains(spec, "=") {
		absPath, err := filepath.Abs(spec)
		if err != nil {
			return nil, fmt.Errorf("resolve --prebuilt-app path %q: %w", spec, err)
		}
		for _, t := range targets {
			res[t] = absPath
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
		absPath, err := filepath.Abs(strings.TrimSpace(v))
		if err != nil {
			return nil, fmt.Errorf("resolve --prebuilt-app path %q: %w", v, err)
		}
		res[strings.TrimSpace(k)] = absPath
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
// Rejects illegal leading tab indentation.
func ParseMacOSProjectYML(content string) (MacOSProjectConfig, error) {
	type stackFrame struct {
		indent int
		key    string
	}
	var stack []stackFrame
	values := make(map[string]string)

	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	for lineNo, rawLine := range lines {
		// Reject leading tab indentation (forbidden by YAML 1.2).
		leading := rawLine[:len(rawLine)-len(strings.TrimLeft(rawLine, " \t"))]
		if strings.ContainsRune(leading, '\t') {
			return MacOSProjectConfig{}, fmt.Errorf("macos/project.yml line %d: illegal tab indentation in YAML", lineNo+1)
		}
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(leading)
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

func containsUnexpandedXcodeMacro(v string) bool {
	return strings.Contains(v, "$(") || strings.Contains(v, "${")
}

// ValidateMacOSProjectYML reads macos/project.yml under repoRoot and validates:
//   - MARKETING_VERSION matches expectedVersion
//   - PRODUCT_BUNDLE_IDENTIFIER == com.eloxt.fairy
//   - PRODUCT_NAME == Fairy
//   - schemes.FairyMac exists
//   - CURRENT_PROJECT_VERSION is non-empty and matches ^[0-9]+(\.[0-9]+)*$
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
	if cfg.ProductName != "Fairy" {
		return MacOSProjectConfig{}, fmt.Errorf("macos/project.yml PRODUCT_NAME %q does not match required %q", cfg.ProductName, "Fairy")
	}
	if !cfg.HasFairyMacScheme {
		return MacOSProjectConfig{}, errors.New("macos/project.yml missing required scheme FairyMac")
	}
	if !bundleVersionPattern.MatchString(strings.TrimSpace(cfg.CurrentProjectVersion)) {
		return MacOSProjectConfig{}, fmt.Errorf("macos/project.yml CURRENT_PROJECT_VERSION %q must match ^[0-9]+(\\.[0-9]+)*$", cfg.CurrentProjectVersion)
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
	if err := ValidateCLIArgSafety(opts.SignIdentity, ""); err != nil {
		return nil, err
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

// BuildMacOSCodesignArgs constructs the codesign invocation for Fairy.app with `--` delimiter.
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
	args = append(args, "--sign", id, "--", appDir)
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

// ValidateMacAppInfoPlist hard-verifies base bundle identity & version fields in Info.plist
// while ensuring appDir, Contents, and Contents/Info.plist are not symlinks.
func ValidateMacAppInfoPlist(appDir, expectedBundleID, expectedVersion string) error {
	return ValidateMacAppInfoPlistWithMetadata(appDir, expectedBundleID, expectedVersion, nil)
}

// ValidateMacAppInfoPlistWithMetadata performs full Info.plist validation:
//  1. Lstat confirms appDir (dir, non-symlink), Contents (dir, non-symlink),
//     and Contents/Info.plist (regular file, non-symlink).
//  2. Converts bplist via `plutil -convert xml1 -o - -- <absPath>` with isolated stdout/stderr.
//  3. Verifies CFBundleIdentifier, CFBundleShortVersionString, CFBundleExecutable ("Fairy"),
//     and CFBundleVersion (^[0-9]+(\.[0-9]+)*$).
//  4. When expectUpdateMeta != nil (real / prebuilt builds), verifies update keys matching
//     PlanAUpdater.swift (FAIRY_UPDATE_* with fallback UPDATE_*): non-empty, no unexpanded
//     Xcode macros $(...) / ${...}, and Ed25519 pubkey exact match.
func ValidateMacAppInfoPlistWithMetadata(
	appDir, expectedBundleID, expectedVersion string,
	expectUpdateMeta *MacAppUpdateMetadataExpectation,
) error {
	absAppDir, err := filepath.Abs(appDir)
	if err != nil {
		return fmt.Errorf("resolve appDir: %w", err)
	}
	appInfo, err := os.Lstat(absAppDir)
	if err != nil {
		return fmt.Errorf("lstat %s: %w", absAppDir, err)
	}
	if appInfo.Mode()&os.ModeSymlink != 0 || !appInfo.IsDir() {
		return fmt.Errorf("app bundle %s must be a real directory (not symlink)", absAppDir)
	}

	contentsDir := filepath.Join(absAppDir, "Contents")
	contentsInfo, err := os.Lstat(contentsDir)
	if err != nil {
		return fmt.Errorf("lstat %s: %w", contentsDir, err)
	}
	if contentsInfo.Mode()&os.ModeSymlink != 0 || !contentsInfo.IsDir() {
		return fmt.Errorf("%s must be a real directory (not symlink)", contentsDir)
	}

	plistPath := filepath.Join(contentsDir, "Info.plist")
	plistInfo, err := os.Lstat(plistPath)
	if err != nil {
		return fmt.Errorf("lstat %s: %w", plistPath, err)
	}
	if plistInfo.Mode()&os.ModeSymlink != 0 || !plistInfo.Mode().IsRegular() {
		return fmt.Errorf("%s must be a regular file (not symlink)", plistPath)
	}

	raw, err := os.ReadFile(plistPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", plistPath, err)
	}
	// Binary plist support (Xcode sometimes compiles Info.plist into bplist00 format).
	if bytes.HasPrefix(raw, []byte("bplist")) {
		xmlOut, errOut, convErr := runMacOSCmdSplit("", nil, "plutil", "-convert", "xml1", "-o", "-", "--", plistPath)
		if convErr != nil {
			return fmt.Errorf("convert binary Info.plist via plutil: %w (stderr: %s)", convErr, strings.TrimSpace(string(errOut)))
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

	gotExec := strings.TrimSpace(kv["CFBundleExecutable"])
	if gotExec != "Fairy" {
		return fmt.Errorf("Info.plist CFBundleExecutable mismatch: got %q, want %q", gotExec, "Fairy")
	}

	gotBundleVer := strings.TrimSpace(kv["CFBundleVersion"])
	if !bundleVersionPattern.MatchString(gotBundleVer) {
		return fmt.Errorf("Info.plist CFBundleVersion %q is empty or invalid (expected ^[0-9]+(\\.[0-9]+)*$)", gotBundleVer)
	}

	if expectUpdateMeta != nil {
		// Reject any unexpanded Xcode macro in any update key present in Info.plist.
		for _, k := range []string{
			"FAIRY_UPDATE_ED25519_PUBKEY", "UPDATE_ED25519_PUBKEY",
			"FAIRY_UPDATE_FEED_BASE_URL", "UPDATE_FEED_BASE_URL",
			"FAIRY_UPDATE_CHANNEL", "UPDATE_CHANNEL",
		} {
			if val, exists := kv[k]; exists && containsUnexpandedXcodeMacro(val) {
				return fmt.Errorf("Info.plist %s contains unexpanded Xcode macro %q", k, val)
			}
		}

		pubKey := firstNonEmpty(kv["FAIRY_UPDATE_ED25519_PUBKEY"], kv["UPDATE_ED25519_PUBKEY"])
		if expectUpdateMeta.PubKey != "" {
			if pubKey == "" {
				return errors.New("Info.plist missing UPDATE_ED25519_PUBKEY / FAIRY_UPDATE_ED25519_PUBKEY")
			}
			if pubKey != strings.TrimSpace(expectUpdateMeta.PubKey) {
				return fmt.Errorf("Info.plist UPDATE_ED25519_PUBKEY mismatch: got %q, want %q", pubKey, expectUpdateMeta.PubKey)
			}
		}

		feedURL := firstNonEmpty(kv["FAIRY_UPDATE_FEED_BASE_URL"], kv["UPDATE_FEED_BASE_URL"])
		if feedURL == "" {
			return errors.New("Info.plist missing UPDATE_FEED_BASE_URL / FAIRY_UPDATE_FEED_BASE_URL")
		}
		channel := firstNonEmpty(kv["FAIRY_UPDATE_CHANNEL"], kv["UPDATE_CHANNEL"])
		if channel == "" {
			return errors.New("Info.plist missing UPDATE_CHANNEL / FAIRY_UPDATE_CHANNEL")
		}
	}

	return nil
}

// PackMacAppTarGz packages Fairy.app into destPath (.tar.gz) using pure-Go WriteTarGzArchive
// (zero AppleDouble xattrs, zero host UID/GID/username metadata, stripped special mode bits)
// and immediately self-verifies the archive via VerifyMacAppTarGz.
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

	parentDir := filepath.Dir(cleanApp)
	if err := WriteTarGzArchive(destPath, parentDir, []string{"Fairy.app"}, "Fairy.app/Contents/MacOS/Fairy"); err != nil {
		return fmt.Errorf("pack %s: %w", filepath.Base(destPath), err)
	}
	if err := VerifyMacAppTarGz(destPath); err != nil {
		return fmt.Errorf("verify packed archive %s: %w", filepath.Base(destPath), err)
	}
	return nil
}

// resolveVirtualPathInsideBundle resolves targetComponents starting at initialComponents
// through symlinks up to maxSymlinkExpansionDepth, ensuring every intermediate step and
// final landing point stays strictly inside "Fairy.app".
func resolveVirtualPathInsideBundle(
	initialComponents []string,
	targetComponents []string,
	symlinks map[string]string,
	entryLabel string,
	rawTarget string,
) ([]string, error) {
	current := append([]string(nil), initialComponents...)
	queue := append([]string(nil), targetComponents...)
	expansions := 0

	targetDesc := rawTarget
	if targetDesc == "" {
		targetDesc = strings.Join(targetComponents, "/")
	}

	for len(queue) > 0 {
		part := queue[0]
		queue = queue[1:]
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			if len(current) <= 1 {
				return nil, fmt.Errorf("escaping symlink or path %q -> %q (attempts to step above Fairy.app)", entryLabel, targetDesc)
			}
			current = current[:len(current)-1]
			continue
		}

		current = append(current, part)
		key := strings.Join(current, "/")
		if linkedTarget, ok := symlinks[key]; ok {
			expansions++
			if expansions > maxSymlinkExpansionDepth {
				return nil, fmt.Errorf("cyclic or overly deep symlink chain (>%d) at %q -> %q", maxSymlinkExpansionDepth, entryLabel, targetDesc)
			}
			if linkedTarget == "" || strings.HasPrefix(linkedTarget, "/") || strings.ContainsRune(linkedTarget, '\x00') || strings.Contains(linkedTarget, "\\") {
				return nil, fmt.Errorf("unsafe symlink target %q -> %q", key, linkedTarget)
			}
			current = current[:len(current)-1]
			expandedParts := strings.Split(linkedTarget, "/")
			nextQueue := make([]string, 0, len(expandedParts)+len(queue))
			nextQueue = append(nextQueue, expandedParts...)
			nextQueue = append(nextQueue, queue...)
			queue = nextQueue
		}
	}

	if len(current) == 0 || current[0] != "Fairy.app" {
		return nil, fmt.Errorf("resolved path %q -> %q escapes Fairy.app (got %q)", entryLabel, targetDesc, strings.Join(current, "/"))
	}
	return current, nil
}

// VerifyMacAppTarGz performs strict pure-Go archive/tar + compress/gzip inspection
// aligned with macos/FairyMac/Updater/AppBundleInstaller.swift:
//   - single-member gzip (Multistream(false)), zero concatenated trailing bytes after gzip trailer
//   - decompressed tar stream capped at maxMacOSArchiveDecompressedBytes (default 2 GiB)
//   - zero non-zero trailing bytes after tar EOF blocks
//   - strictly single top-level directory "Fairy.app"
//   - zero AppleDouble (._*), .DS_Store, .git, .env entries
//   - zero path traversal (".."), absolute paths, or backslashes
//   - only Dir / Reg / Symlink entries, zero special permission bits (0o7000)
//   - component-by-component virtual path expansion for EVERY entry's ancestors and EVERY symlink
//     (starting from each symlink's fully expanded real parent directory, max depth 32)
//   - zero host UID/GID/Uname/Gname leakage
//   - contains Fairy.app/Contents/Info.plist (regular) AND Fairy.app/Contents/MacOS/Fairy (regular + executable)
func VerifyMacAppTarGz(tarGzPath string) error {
	f, err := os.Open(tarGzPath)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()

	// Use bufio.Reader so compress/gzip does not over-read beyond the exact gzip trailer
	// when Multistream(false) is active.
	br := bufio.NewReader(f)
	gz, err := gzip.NewReader(br)
	if err != nil {
		return fmt.Errorf("open gzip stream: %w", err)
	}
	gz.Multistream(false)
	defer gz.Close()

	limited := &io.LimitedReader{R: gz, N: maxMacOSArchiveDecompressedBytes + 1}
	tr := tar.NewReader(limited)

	topLevels := make(map[string]struct{})
	symlinks := make(map[string]string)
	var allEntrySegments [][]string
	var allEntryLabels []string

	hasInfoPlist := false
	hasMainExecutable := false
	entryCount := 0

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if limited.N == 0 {
				return fmt.Errorf("archive exceeds max decompressed size limit (%d bytes)", maxMacOSArchiveDecompressedBytes)
			}
			return fmt.Errorf("read tar header: %w", err)
		}
		if limited.N == 0 {
			return fmt.Errorf("archive exceeds max decompressed size limit (%d bytes)", maxMacOSArchiveDecompressedBytes)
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
			if cleanPath == "Fairy.app/Contents/MacOS/Fairy" {
				if hdr.Mode&0o111 == 0 {
					return fmt.Errorf("main executable %q is missing executable permission bits (mode 0o%o)", cleanPath, hdr.Mode)
				}
				hasMainExecutable = true
			}
			// Drain payload through limited reader so decompression bombs inside regular files are caught.
			if _, err := io.Copy(io.Discard, tr); err != nil {
				if limited.N == 0 {
					return fmt.Errorf("archive exceeds max decompressed size limit (%d bytes)", maxMacOSArchiveDecompressedBytes)
				}
				return fmt.Errorf("read entry payload %q: %w", rawName, err)
			}
			if limited.N == 0 {
				return fmt.Errorf("archive exceeds max decompressed size limit (%d bytes)", maxMacOSArchiveDecompressedBytes)
			}
		case tar.TypeSymlink:
			target := hdr.Linkname
			if target == "" || strings.HasPrefix(target, "/") || strings.ContainsRune(target, '\x00') || strings.Contains(target, "\\") {
				return fmt.Errorf("unsafe symlink %q -> %q", rawName, target)
			}
			symlinks[cleanPath] = target
		default:
			return fmt.Errorf("unsupported tar entry type %q on %q", string(hdr.Typeflag), rawName)
		}

		allEntrySegments = append(allEntrySegments, segments)
		allEntryLabels = append(allEntryLabels, rawName)
	}

	if limited.N == 0 {
		return fmt.Errorf("archive exceeds max decompressed size limit (%d bytes)", maxMacOSArchiveDecompressedBytes)
	}

	// Drain remaining decompressed bytes after tar EOF and assert every byte is 0x00.
	buf := make([]byte, 4096)
	for {
		n, readErr := limited.Read(buf)
		for i := 0; i < n; i++ {
			if buf[i] != 0x00 {
				return fmt.Errorf("archive contains non-zero trailing byte 0x%02x after tar EOF", buf[i])
			}
		}
		if limited.N == 0 {
			return fmt.Errorf("archive exceeds max decompressed size limit (%d bytes)", maxMacOSArchiveDecompressedBytes)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return fmt.Errorf("drain trailing tar stream: %w", readErr)
		}
	}

	if err := gz.Close(); err != nil {
		return fmt.Errorf("close/verify gzip trailer: %w", err)
	}

	// Reject any concatenated trailing garbage or second gzip stream after gzip trailer.
	if b, err := br.ReadByte(); err == nil {
		return fmt.Errorf("archive contains concatenated trailing byte 0x%02x after gzip stream", b)
	} else if err != io.EOF {
		return fmt.Errorf("verify underlying archive EOF: %w", err)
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
	if !hasMainExecutable {
		return errors.New("archive missing executable regular file Fairy.app/Contents/MacOS/Fairy")
	}

	// Full virtual path expansion pass:
	// 1. Validate every entry's parent directory path through the complete symlink table.
	for i, segs := range allEntrySegments {
		if len(segs) <= 1 {
			continue
		}
		parentSegs := segs[:len(segs)-1]
		if _, err := resolveVirtualPathInsideBundle(nil, parentSegs, symlinks, allEntryLabels[i], ""); err != nil {
			return err
		}
	}

	// 2. Validate every symlink starting from its FULLY EXPANDED real parent directory.
	symKeys := make([]string, 0, len(symlinks))
	for k := range symlinks {
		symKeys = append(symKeys, k)
	}
	sort.Strings(symKeys)
	for _, symKey := range symKeys {
		symTarget := symlinks[symKey]
		parts := strings.Split(symKey, "/")
		literalParent := parts[:len(parts)-1]
		realParent, err := resolveVirtualPathInsideBundle(nil, literalParent, symlinks, symKey, symTarget)
		if err != nil {
			return err
		}
		targetParts := strings.Split(symTarget, "/")
		if _, err := resolveVirtualPathInsideBundle(realParent, targetParts, symlinks, symKey, symTarget); err != nil {
			return err
		}
	}

	return nil
}

// resolveMacOSEntitlementsPath resolves and strictly confines the entitlements file under <repoRoot>/macos/.
func resolveMacOSEntitlementsPath(repoRoot string, projCfg MacOSProjectConfig) (string, error) {
	macosRoot, err := filepath.Abs(filepath.Join(repoRoot, "macos"))
	if err != nil {
		return "", fmt.Errorf("resolve macos root: %w", err)
	}

	checkContainedFile := func(candidate string) (string, error) {
		absCand, err := filepath.Abs(candidate)
		if err != nil {
			return "", fmt.Errorf("resolve entitlements path: %w", err)
		}
		rel, err := filepath.Rel(macosRoot, absCand)
		if err != nil {
			return "", fmt.Errorf("rel entitlements path: %w", err)
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
			return "", fmt.Errorf("entitlements path %q escapes macos/ directory", candidate)
		}
		st, err := os.Lstat(absCand)
		if err != nil {
			return "", err
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return "", fmt.Errorf("entitlements path %q must be a regular file", absCand)
		}
		return absCand, nil
	}

	if rel := strings.TrimSpace(projCfg.EntitlementsRelPath); rel != "" {
		if filepath.IsAbs(rel) {
			return "", fmt.Errorf("entitlements path %q must be relative to macos/", rel)
		}
		cand := filepath.Join(macosRoot, filepath.FromSlash(rel))
		absCand, err := checkContainedFile(cand)
		if err != nil {
			return "", fmt.Errorf("invalid CODE_SIGN_ENTITLEMENTS %q: %w", rel, err)
		}
		return absCand, nil
	}

	fallbacks := []string{
		filepath.Join(macosRoot, "FairyMac", "Resources", "FairyMac.entitlements"),
		filepath.Join(macosRoot, "FairyMac", "FairyMac.entitlements"),
	}
	for _, cand := range fallbacks {
		if absCand, err := checkContainedFile(cand); err == nil {
			return absCand, nil
		}
	}
	return "", fmt.Errorf("missing macOS entitlements file under %s", macosRoot)
}

func codesignAndNotarizeMacOSApp(appDir, signIdentity, notaryProfile, entitlementsPath string, skipSignApp, skipNotarize bool) error {
	if skipSignApp {
		return nil
	}
	if err := ValidateCLIArgSafety(signIdentity, notaryProfile); err != nil {
		return err
	}
	absAppDir, err := filepath.Abs(appDir)
	if err != nil {
		return fmt.Errorf("resolve appDir: %w", err)
	}
	id := strings.TrimSpace(signIdentity)
	if id == "" {
		id = "-"
	}
	signArgs := BuildMacOSCodesignArgs(absAppDir, id, entitlementsPath)
	if out, err := runMacOSCmd("", []string{"COPYFILE_DISABLE=1"}, "codesign", signArgs...); err != nil {
		return fmt.Errorf("codesign macOS app failed: %w\n%s", err, string(out))
	}
	if out, err := runMacOSCmd("", nil, "codesign", "--verify", "--deep", "--strict", "--", absAppDir); err != nil {
		return fmt.Errorf("codesign verify macOS app failed: %w\n%s", err, string(out))
	}

	if id != "-" && !skipNotarize && strings.TrimSpace(notaryProfile) != "" {
		notaryZip := filepath.Join(filepath.Dir(absAppDir), "Fairy-notary.zip")
		_ = os.Remove(notaryZip)
		defer os.Remove(notaryZip)

		if out, err := runMacOSCmd("", []string{"COPYFILE_DISABLE=1"}, "ditto", "-c", "-k", "--keepParent", absAppDir, notaryZip); err != nil {
			return fmt.Errorf("ditto zip for notarization failed: %w\n%s", err, string(out))
		}
		if out, err := runMacOSCmd("", nil, "xcrun", "notarytool", "submit", notaryZip, "--keychain-profile", notaryProfile, "--wait"); err != nil {
			return fmt.Errorf("notarytool submit app failed: %w\n%s", err, string(out))
		}
		if out, err := runMacOSCmd("", nil, "xcrun", "stapler", "staple", absAppDir); err != nil {
			return fmt.Errorf("stapler staple app failed: %w\n%s", err, string(out))
		}
		if out, err := runMacOSCmd("", nil, "xcrun", "stapler", "validate", absAppDir); err != nil {
			return fmt.Errorf("stapler validate app failed: %w\n%s", err, string(out))
		}
	}
	return nil
}

func buildMacOSDMG(appDir, dmgPath, signIdentity, notaryProfile string, skipSignApp, skipNotarize bool) error {
	if err := ValidateCLIArgSafety(signIdentity, notaryProfile); err != nil {
		return err
	}
	absAppDir, err := filepath.Abs(appDir)
	if err != nil {
		return fmt.Errorf("resolve appDir: %w", err)
	}
	absDMGPath, err := filepath.Abs(dmgPath)
	if err != nil {
		return fmt.Errorf("resolve dmgPath: %w", err)
	}

	_ = os.Remove(absDMGPath)
	dmgStage := absDMGPath + ".stage"
	_ = os.RemoveAll(dmgStage)
	if err := os.MkdirAll(dmgStage, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(dmgStage)

	if out, err := runMacOSCmd("", []string{"COPYFILE_DISABLE=1"}, "cp", "-R", "--", absAppDir, filepath.Join(dmgStage, "Fairy.app")); err != nil {
		return fmt.Errorf("stage dmg app failed: %w\n%s", err, string(out))
	}
	if err := os.Symlink("/Applications", filepath.Join(dmgStage, "Applications")); err != nil {
		return fmt.Errorf("create /Applications symlink in DMG stage: %w", err)
	}

	if out, err := runMacOSCmd("", []string{"COPYFILE_DISABLE=1"}, "hdiutil", "create", "-volname", "Fairy", "-srcfolder", dmgStage, "-ov", "-format", "UDZO", absDMGPath); err != nil {
		return fmt.Errorf("hdiutil create dmg failed: %w\n%s", err, string(out))
	}

	id := strings.TrimSpace(signIdentity)
	if !skipSignApp && id != "" && id != "-" {
		if out, err := runMacOSCmd("", nil, "codesign", "--force", "--sign", id, "--timestamp", "--", absDMGPath); err != nil {
			return fmt.Errorf("codesign dmg failed: %w\n%s", err, string(out))
		}
		if out, err := runMacOSCmd("", nil, "codesign", "--verify", "--strict", "--", absDMGPath); err != nil {
			return fmt.Errorf("codesign verify dmg failed: %w\n%s", err, string(out))
		}
		if !skipNotarize && strings.TrimSpace(notaryProfile) != "" {
			if out, err := runMacOSCmd("", nil, "xcrun", "notarytool", "submit", absDMGPath, "--keychain-profile", notaryProfile, "--wait"); err != nil {
				return fmt.Errorf("notarytool submit dmg failed: %w\n%s", err, string(out))
			}
			if out, err := runMacOSCmd("", nil, "xcrun", "stapler", "staple", absDMGPath); err != nil {
				return fmt.Errorf("stapler staple dmg failed: %w\n%s", err, string(out))
			}
			if out, err := runMacOSCmd("", nil, "xcrun", "stapler", "validate", absDMGPath); err != nil {
				return fmt.Errorf("stapler validate dmg failed: %w\n%s", err, string(out))
			}
		}
	}
	return nil
}

// copyDirClean dereferences a symlinked source root, verifies it is a directory,
// and copies only directories, symlinks, and regular files while skipping AppleDouble/junk
// files and immediately rejecting special files (FIFO, socket, device).
func copyDirClean(srcDir, dstDir string) error {
	resolvedSrc, err := filepath.EvalSymlinks(srcDir)
	if err != nil {
		return fmt.Errorf("resolve source dir %s: %w", srcDir, err)
	}
	rootInfo, err := os.Stat(resolvedSrc)
	if err != nil {
		return fmt.Errorf("stat source dir %s: %w", resolvedSrc, err)
	}
	if !rootInfo.IsDir() {
		return fmt.Errorf("source path %s is not a directory", resolvedSrc)
	}

	return filepath.WalkDir(resolvedSrc, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p != resolvedSrc && shouldSkipArchiveEntry(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(resolvedSrc, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(dstDir, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode()
		switch {
		case mode&os.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			return os.Symlink(link, dst)
		case d.IsDir():
			return os.MkdirAll(dst, 0o755)
		case mode.IsRegular():
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			perm := mode.Perm()
			if perm == 0 {
				perm = 0o644
			}
			return os.WriteFile(dst, data, perm)
		default:
			return fmt.Errorf("refusing to copy non-regular special file %q (mode %s)", p, mode.String())
		}
	})
}

// BuildMacOSTargetArtifacts builds (via XcodeGen + xcodebuild archive, or from prebuiltApp / skipBuild),
// validates Info.plist, signs/notarizes, packs Fairy-<ver>-darwin-<arch>.tar.gz + .dmg, and signs
// the archive (Domains 4 & 5) and installer (Domain 3) with Ed25519.
func BuildMacOSTargetArtifacts(opts MacOSBuildOptions, projCfg MacOSProjectConfig) (TargetArtifact, error) {
	// Defensive fail-closed guard: never allow skipping build/sign/notarize in uploadable publish mode.
	if !opts.DryRun && !opts.SkipUpload && (opts.SkipBuild || opts.SkipSignApp || opts.SkipNotarize) {
		return TargetArtifact{}, errors.New("SkipBuild, SkipSignApp, and SkipNotarize are forbidden outside local non-upload mode (DryRun or SkipUpload)")
	}
	if err := ValidateCLIArgSafety(opts.SignIdentity, opts.NotaryProfile); err != nil {
		return TargetArtifact{}, err
	}
	xcodeArch, err := MacOSArchForTarget(opts.Target)
	if err != nil {
		return TargetArtifact{}, err
	}
	if !opts.SkipSignApp && !opts.SkipNotarize {
		if err := ValidateSigningPolicy(opts.SignIdentity, opts.NotaryProfile); err != nil {
			return TargetArtifact{}, err
		}
	}

	absOutDir, err := filepath.Abs(opts.OutDir)
	if err != nil {
		return TargetArtifact{}, fmt.Errorf("resolve OutDir: %w", err)
	}
	stageDir := filepath.Join(absOutDir, "stage", opts.Target)
	_ = os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return TargetArtifact{}, err
	}

	appDir := filepath.Join(stageDir, "Fairy.app")
	archiveName := fmt.Sprintf("Fairy-%s-%s.tar.gz", opts.Version, opts.Target)
	archivePath := filepath.Join(absOutDir, archiveName)
	dmgName := fmt.Sprintf("Fairy-%s-%s.dmg", opts.Version, opts.Target)
	dmgPath := filepath.Join(absOutDir, dmgName)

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

	// Hard-verify Info.plist (base identity/version fields + update metadata for non-SkipBuild bundles).
	var updateMeta *MacAppUpdateMetadataExpectation
	if !opts.SkipBuild {
		updateMeta = &MacAppUpdateMetadataExpectation{
			PubKey: opts.Keys.PubB64,
		}
	}
	if err := ValidateMacAppInfoPlistWithMetadata(appDir, fairyAppIdentifier, opts.Version, updateMeta); err != nil {
		return TargetArtifact{}, fmt.Errorf("validate %s Info.plist: %w", opts.Target, err)
	}

	// Sign and optionally notarize/staple Fairy.app before packing .tar.gz and .dmg.
	if isDarwinHost() && !opts.SkipBuild && !opts.SkipSignApp {
		entPath := ""
		id := strings.TrimSpace(opts.SignIdentity)
		if id != "" && id != "-" {
			entPath, err = resolveMacOSEntitlementsPath(opts.RepoRoot, projCfg)
			if err != nil {
				return TargetArtifact{}, err
			}
		}
		if err := codesignAndNotarizeMacOSApp(appDir, opts.SignIdentity, opts.NotaryProfile, entPath, opts.SkipSignApp, opts.SkipNotarize); err != nil {
			return TargetArtifact{}, err
		}
	}

	// Pack and strictly self-verify Fairy-<ver>-darwin-<arch>.tar.gz.
	if err := PackMacAppTarGz(appDir, archivePath); err != nil {
		return TargetArtifact{}, err
	}

	// Pack Fairy-<ver>-darwin-<arch>.dmg.
	// Only --skip-build may synthesize a placeholder DMG; real/prebuilt builds require a darwin host.
	var installerName, installerPath string
	switch {
	case opts.SkipBuild:
		if err := os.WriteFile(dmgPath, []byte("dry-run-fairymac-dmg-"+opts.Target+"-"+opts.Version), 0o644); err != nil {
			return TargetArtifact{}, err
		}
		installerName = dmgName
		installerPath = dmgPath
	case isDarwinHost():
		if err := buildMacOSDMG(appDir, dmgPath, opts.SignIdentity, opts.NotaryProfile, opts.SkipSignApp, opts.SkipNotarize); err != nil {
			return TargetArtifact{}, err
		}
		installerName = dmgName
		installerPath = dmgPath
	default:
		return TargetArtifact{}, fmt.Errorf("packaging real macOS DMG for %s requires a darwin host (pass --skip-build in local dry-run mode to skip DMG creation)", opts.Target)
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

func parseSHA256SumsStrict(raw []byte) (map[string]string, error) {
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	out := make(map[string]string)
	for i, line := range lines {
		if line == "" {
			// Allow trailing newline(s) at end of file only.
			if i == len(lines)-1 {
				continue
			}
			return nil, fmt.Errorf("SHA256SUMS.txt line %d: unexpected blank line", i+1)
		}
		hashStr, name, ok := strings.Cut(line, "  ")
		if !ok || len(hashStr) != 64 || name == "" || strings.Contains(name, "/") || strings.Contains(name, "\\") {
			return nil, fmt.Errorf("SHA256SUMS.txt line %d: malformed entry %q", i+1, line)
		}
		if _, err := hex.DecodeString(hashStr); err != nil {
			return nil, fmt.Errorf("SHA256SUMS.txt line %d: invalid hex digest %q", i+1, hashStr)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("SHA256SUMS.txt line %d: duplicate filename %q", i+1, name)
		}
		out[name] = strings.ToLower(hashStr)
	}
	if len(out) == 0 {
		return nil, errors.New("SHA256SUMS.txt contains no entries")
	}
	return out, nil
}

// VerifyAllFiveDomains cross-verifies all 5 Fairy Plan A+ Ed25519 signature domains
// and cross-field metadata consistency locally against generated manifests and artifacts:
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
	if len(artifacts) == 0 {
		return errors.New("no target artifacts to verify")
	}
	wantVer := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if wantVer == "" {
		return errors.New("empty expected release version")
	}

	// Domain 1
	if err := VerifyLatestManifestSig(pub, latestJSON, latestSig); err != nil {
		return fmt.Errorf("domain 1 (latest.json.sig): %w", err)
	}
	var latest LatestManifest
	if err := json.Unmarshal(latestJSON, &latest); err != nil {
		return fmt.Errorf("parse latest.json: %w", err)
	}
	if strings.TrimPrefix(strings.TrimSpace(latest.Version), "v") != wantVer {
		return fmt.Errorf("latest.json version mismatch: got %q, want %q", latest.Version, wantVer)
	}

	// Domain 2
	if err := VerifySHA256SumsSig(pub, sumsTxt, sumsSig); err != nil {
		return fmt.Errorf("domain 2 (SHA256SUMS.txt.sig): %w", err)
	}
	sumsMap, err := parseSHA256SumsStrict(sumsTxt)
	if err != nil {
		return fmt.Errorf("parse SHA256SUMS.txt: %w", err)
	}

	for _, art := range artifacts {
		gotArchHash, ok := sumsMap[art.ArchiveName]
		if !ok {
			return fmt.Errorf("SHA256SUMS.txt missing row for %s", art.ArchiveName)
		}
		if gotArchHash != strings.ToLower(art.ArchiveSHA256) {
			return fmt.Errorf("SHA256SUMS.txt hash mismatch for %s: got %q, want %q", art.ArchiveName, gotArchHash, art.ArchiveSHA256)
		}

		// Domain 3: installer_sig & cross-field equality in latest.json
		plat, ok := latest.Platforms[art.Target]
		if !ok {
			return fmt.Errorf("latest.json missing platform %q", art.Target)
		}
		if art.InstallerName != "" {
			gotInstHash, ok := sumsMap[art.InstallerName]
			if !ok {
				return fmt.Errorf("SHA256SUMS.txt missing row for %s", art.InstallerName)
			}
			if gotInstHash != strings.ToLower(art.InstallerSHA256) {
				return fmt.Errorf("SHA256SUMS.txt hash mismatch for %s: got %q, want %q", art.InstallerName, gotInstHash, art.InstallerSHA256)
			}
			if strings.ToLower(plat.InstallerSHA256) != strings.ToLower(art.InstallerSHA256) {
				return fmt.Errorf("latest.json platforms.%s installer_sha256 mismatch: got %q, want %q", art.Target, plat.InstallerSHA256, art.InstallerSHA256)
			}
			if plat.InstallerSize != art.InstallerSize {
				return fmt.Errorf("latest.json platforms.%s installer_size mismatch: got %d, want %d", art.Target, plat.InstallerSize, art.InstallerSize)
			}
			if plat.InstallerSig == "" {
				return fmt.Errorf("latest.json platforms.%s missing installer_sig", art.Target)
			}
			if err := VerifyInstallerSig(pub, art.Target, wantVer, plat.InstallerSHA256, plat.InstallerSig); err != nil {
				return fmt.Errorf("domain 3 (installer_sig for %s): %w", art.Target, err)
			}
		}

		// Parse update-<target>.json and verify cross-field metadata + Domains 4 & 5.
		var mm MyGoManifest
		if err := json.Unmarshal(art.ManifestJSON, &mm); err != nil {
			return fmt.Errorf("parse %s: %w", art.ManifestName, err)
		}
		if strings.TrimPrefix(strings.TrimSpace(mm.Version), "v") != wantVer {
			return fmt.Errorf("%s version mismatch: got %q, want %q", art.ManifestName, mm.Version, wantVer)
		}
		if mm.Size != art.ArchiveSize {
			return fmt.Errorf("%s size mismatch: got %d, want %d", art.ManifestName, mm.Size, art.ArchiveSize)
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
