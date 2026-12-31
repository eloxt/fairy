package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func makeFakeFairyAppWithMeta(t *testing.T, parentDir, bundleID, version, bundleVer, execName, pubKey, feedURL, channel string) string {
	t.Helper()
	appDir := filepath.Join(parentDir, "Fairy.app")
	macOSDir := filepath.Join(appDir, "Contents", "MacOS")
	resDir := filepath.Join(appDir, "Contents", "Resources")
	if err := os.MkdirAll(macOSDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(resDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(macOSDir, "Fairy"), []byte("#!/bin/sh\necho fairy\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var updateKeys strings.Builder
	if pubKey != "" {
		fmt.Fprintf(&updateKeys, "\t<key>UPDATE_ED25519_PUBKEY</key>\n\t<string>%s</string>\n", pubKey)
	}
	if feedURL != "" {
		fmt.Fprintf(&updateKeys, "\t<key>UPDATE_FEED_BASE_URL</key>\n\t<string>%s</string>\n", feedURL)
	}
	if channel != "" {
		fmt.Fprintf(&updateKeys, "\t<key>UPDATE_CHANNEL</key>\n\t<string>%s</string>\n", channel)
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleExecutable</key>
	<string>%s</string>
	<key>CFBundleIdentifier</key>
	<string>%s</string>
	<key>CFBundleName</key>
	<string>Fairy</string>
	<key>CFBundleShortVersionString</key>
	<string>%s</string>
	<key>CFBundleVersion</key>
	<string>%s</string>
	<key>NSHighResolutionCapable</key>
	<true/>
	<key>CFBundleLocalizations</key>
	<array>
		<string>en</string>
		<string>zh-Hans</string>
	</array>
%s</dict>
</plist>
`, execName, bundleID, version, bundleVer, updateKeys.String())
	if err := os.WriteFile(filepath.Join(appDir, "Contents", "Info.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	return appDir
}

func makeFakeFairyApp(t *testing.T, parentDir, bundleID, version string) string {
	t.Helper()
	return makeFakeFairyAppWithMeta(t, parentDir, bundleID, version, "1", "Fairy", "", "", "")
}

func TestMacOSClientModeTargetAndFailClosedGuards(t *testing.T) {
	// Default empty -> desktop
	if got, err := ValidateClientMode(""); err != nil || got != clientDesktop {
		t.Fatalf("ValidateClientMode('') = (%q, %v), want (%q, nil)", got, err, clientDesktop)
	}
	if got, err := ValidateClientMode("desktop"); err != nil || got != clientDesktop {
		t.Fatalf("ValidateClientMode('desktop') = (%q, %v)", got, err)
	}
	if got, err := ValidateClientMode("macos"); err != nil || got != clientMacOS {
		t.Fatalf("ValidateClientMode('macos') = (%q, %v)", got, err)
	}
	for _, bad := range []string{"ios", "linux", "windows", "MACOS"} {
		if _, err := ValidateClientMode(bad); err == nil {
			t.Fatalf("expected invalid --client %q to fail", bad)
		}
	}

	// Default targets for desktop remain unchanged (4 targets).
	deskTargets, err := ResolveReleaseTargets("desktop", "", false)
	if err != nil {
		t.Fatalf("ResolveReleaseTargets desktop default: %v", err)
	}
	if strings.Join(deskTargets, ",") != defaultReleaseTargets {
		t.Fatalf("desktop default targets = %v, want %s", deskTargets, defaultReleaseTargets)
	}

	// Default targets for macos are strictly darwin-arm64,darwin-amd64.
	macTargets, err := ResolveReleaseTargets("macos", "", false)
	if err != nil {
		t.Fatalf("ResolveReleaseTargets macos default: %v", err)
	}
	if strings.Join(macTargets, ",") != "darwin-arm64,darwin-amd64" {
		t.Fatalf("macos default targets = %v, want [darwin-arm64 darwin-amd64]", macTargets)
	}

	// Single valid darwin target passes.
	single, err := ResolveReleaseTargets("macos", "darwin-arm64", true)
	if err != nil || len(single) != 1 || single[0] != "darwin-arm64" {
		t.Fatalf("ResolveReleaseTargets macos single = (%v, %v)", single, err)
	}

	// Non-darwin targets must be rejected immediately in macos mode.
	for _, bad := range []string{"windows-amd64", "windows-arm64", "linux-amd64", "darwin-arm64,windows-amd64"} {
		if _, err := ResolveReleaseTargets("macos", bad, true); err == nil {
			t.Fatalf("expected --client macos to reject targets %q", bad)
		}
	}

	// [P2-4] --help returns nil (exit code 0).
	if err := runCLI([]string{"--help"}); err != nil {
		t.Fatalf("expected --help to return nil, got: %v", err)
	}

	// CLI rejects invalid --client and invalid targets for --client macos.
	if err := runCLI([]string{"--client", "invalid", "--dry-run"}); err == nil {
		t.Fatal("expected runCLI to reject --client invalid")
	}
	if err := runCLI([]string{"--client", "macos", "--targets", "windows-amd64", "--dry-run"}); err == nil {
		t.Fatal("expected runCLI --client macos to reject --targets windows-amd64")
	}

	// [P0-1] Non-local uploadable mode MUST reject --skip-build, --skip-sign-app, --skip-notarize.
	for _, flagName := range []string{"--skip-build", "--skip-sign-app", "--skip-notarize"} {
		if err := runCLI([]string{"--client", "macos", flagName}); err == nil {
			t.Fatalf("expected uploadable mode to reject %s", flagName)
		}
	}
	// [P0-1] -client desktop MUST reject macOS-only flags even in --dry-run.
	for _, extra := range [][]string{
		{"--skip-sign-app"},
		{"--skip-notarize"},
		{"--keep-xcodeproj"},
		{"--prebuilt-app", "/tmp/Fairy.app"},
	} {
		args := append([]string{"--client", "desktop", "--dry-run"}, extra...)
		if err := runCLI(args); err == nil {
			t.Fatalf("expected --client desktop to reject %v", extra)
		}
	}

	// [P0-1] BuildMacOSTargetArtifacts defensive guard rejects skip flags when !DryRun && !SkipUpload.
	keys, err := GenerateEphemeralDryRunKey()
	if err != nil {
		t.Fatal(err)
	}
	projCfg := MacOSProjectConfig{
		MarketingVersion:        "4.0.0",
		CurrentProjectVersion:   "1",
		ProductName:             "Fairy",
		ProductBundleIdentifier: "com.eloxt.fairy",
		HasFairyMacScheme:       true,
	}
	for _, tc := range []struct {
		name string
		opts MacOSBuildOptions
	}{
		{"skip_build_uploadable", MacOSBuildOptions{Target: "darwin-arm64", Version: "4.0.0", OutDir: t.TempDir(), Keys: keys, SkipBuild: true}},
		{"skip_sign_uploadable", MacOSBuildOptions{Target: "darwin-arm64", Version: "4.0.0", OutDir: t.TempDir(), Keys: keys, SkipSignApp: true}},
		{"skip_notarize_uploadable", MacOSBuildOptions{Target: "darwin-arm64", Version: "4.0.0", OutDir: t.TempDir(), Keys: keys, SkipNotarize: true}},
	} {
		if _, err := BuildMacOSTargetArtifacts(tc.opts, projCfg); err == nil {
			t.Fatalf("expected BuildMacOSTargetArtifacts(%s) to fail closed", tc.name)
		}
	}

	// [P0-1] Non-SkipBuild on non-Darwin host MUST fail instead of writing a fake DMG.
	origDarwin := isDarwinHost
	isDarwinHost = func() bool { return false }
	prebuilt := makeFakeFairyAppWithMeta(t, t.TempDir(), "com.eloxt.fairy", "4.0.0", "1", "Fairy", keys.PubB64, "https://releases.fairy.eloxt.cn/fairy/releases", "stable")
	_, nonDarwinErr := BuildMacOSTargetArtifacts(MacOSBuildOptions{
		RepoRoot:    t.TempDir(),
		OutDir:      t.TempDir(),
		Target:      "darwin-arm64",
		Version:     "4.0.0",
		BaseURL:     "https://releases.fairy.eloxt.cn/fairy/releases",
		Channel:     "stable",
		Keys:        keys,
		DryRun:      true,
		SkipSignApp: true,
		PrebuiltApp: prebuilt,
	}, projCfg)
	isDarwinHost = origDarwin
	if nonDarwinErr == nil || !strings.Contains(nonDarwinErr.Error(), "darwin host") {
		t.Fatalf("expected non-SkipBuild on non-darwin host to fail explicitly, got: %v", nonDarwinErr)
	}

	// [P1-4] Reject leading-dash flag injection on signIdentity and notaryProfile.
	if err := ValidateCLIArgSafety("-", ""); err != nil {
		t.Fatalf("ad-hoc '-' must be allowed: %v", err)
	}
	if err := ValidateCLIArgSafety("--options", ""); err == nil {
		t.Fatal("expected leading-dash signIdentity '--options' to be rejected")
	}
	if err := ValidateCLIArgSafety("Developer ID Application: Test", "--keychain"); err == nil {
		t.Fatal("expected leading-dash notaryProfile '--keychain' to be rejected")
	}
	if err := runCLI([]string{"--client", "macos", "--sign-identity", "--evil", "--dry-run"}); err == nil {
		t.Fatal("expected runCLI to reject --sign-identity --evil")
	}
	t.Setenv("APPLE_NOTARY_PROFILE", "-evil-profile")
	if err := runCLI([]string{"--client", "macos", "--dry-run"}); err == nil {
		t.Fatal("expected runCLI to reject leading-dash APPLE_NOTARY_PROFILE")
	}
}

func TestParseAndValidateMacOSProjectYML(t *testing.T) {
	// 1. Validate against the real macos/project.yml in this repository (read-only).
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	realYML, err := os.ReadFile(filepath.Join(repoRoot, "macos", "project.yml"))
	if err != nil {
		t.Fatalf("read repo macos/project.yml: %v", err)
	}
	cfg, err := ParseMacOSProjectYML(string(realYML))
	if err != nil {
		t.Fatalf("ParseMacOSProjectYML(real): %v", err)
	}
	if cfg.ProductName != "Fairy" {
		t.Fatalf("ProductName = %q, want Fairy", cfg.ProductName)
	}
	if cfg.ProductBundleIdentifier != "com.eloxt.fairy" {
		t.Fatalf("ProductBundleIdentifier = %q, want com.eloxt.fairy", cfg.ProductBundleIdentifier)
	}
	if cfg.EntitlementsRelPath != "FairyMac/Resources/FairyMac.entitlements" {
		t.Fatalf("EntitlementsRelPath = %q, want FairyMac/Resources/FairyMac.entitlements", cfg.EntitlementsRelPath)
	}
	if _, err := ValidateMacOSProjectYML(repoRoot, cfg.MarketingVersion); err != nil {
		t.Fatalf("ValidateMacOSProjectYML(repo, %s): %v", cfg.MarketingVersion, err)
	}
	if _, err := ValidateMacOSProjectYML(repoRoot, "9.9.9"); err == nil {
		t.Fatal("expected ValidateMacOSProjectYML to fail on version mismatch")
	}

	// [P2-2] Reject YAML leading tab indentation.
	tabYML := "name: FairyMac\nsettings:\n\tbase:\n\t\tMARKETING_VERSION: \"4.0.0\"\n"
	if _, err := ParseMacOSProjectYML(tabYML); err == nil || !strings.Contains(err.Error(), "tab") {
		t.Fatalf("expected tab indentation error, got: %v", err)
	}

	// Validation failure matrix: bad bundle ID, wrong PRODUCT_NAME, missing FairyMac scheme, bad CURRENT_PROJECT_VERSION.
	cases := []struct {
		name    string
		yml     string
		wantSub string
	}{
		{
			name: "bundle_id_mismatch",
			yml: `name: FairyMac
settings:
  base:
    MARKETING_VERSION: "4.0.0"
    CURRENT_PROJECT_VERSION: "1"
targets:
  Fairy:
    settings:
      base:
        PRODUCT_NAME: Fairy
        PRODUCT_BUNDLE_IDENTIFIER: com.wrong.bundle
schemes:
  FairyMac: {}
`,
			wantSub: "PRODUCT_BUNDLE_IDENTIFIER",
		},
		{
			name: "wrong_product_name",
			yml: `name: FairyMac
settings:
  base:
    MARKETING_VERSION: "4.0.0"
    CURRENT_PROJECT_VERSION: "1"
targets:
  Fairy:
    settings:
      base:
        PRODUCT_NAME: WrongApp
        PRODUCT_BUNDLE_IDENTIFIER: com.eloxt.fairy
schemes:
  FairyMac: {}
`,
			wantSub: "PRODUCT_NAME",
		},
		{
			name: "missing_fairymac_scheme",
			yml: `name: FairyMac
settings:
  base:
    MARKETING_VERSION: "4.0.0"
    CURRENT_PROJECT_VERSION: "1"
targets:
  Fairy:
    settings:
      base:
        PRODUCT_NAME: Fairy
        PRODUCT_BUNDLE_IDENTIFIER: com.eloxt.fairy
schemes:
  Other: {}
`,
			wantSub: "FairyMac",
		},
		{
			name: "invalid_current_project_version",
			yml: `name: FairyMac
settings:
  base:
    MARKETING_VERSION: "4.0.0"
    CURRENT_PROJECT_VERSION: "$(BUILD_NUMBER)"
targets:
  Fairy:
    settings:
      base:
        PRODUCT_NAME: Fairy
        PRODUCT_BUNDLE_IDENTIFIER: com.eloxt.fairy
schemes:
  FairyMac: {}
`,
			wantSub: "CURRENT_PROJECT_VERSION",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpRepo := t.TempDir()
			if err := os.MkdirAll(filepath.Join(tmpRepo, "macos"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tmpRepo, "macos", "project.yml"), []byte(tc.yml), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := ValidateMacOSProjectYML(tmpRepo, "4.0.0"); err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantSub, err)
			}
		})
	}
}

func TestValidateMacAppInfoPlistHardChecks(t *testing.T) {
	keys, err := GenerateEphemeralDryRunKey()
	if err != nil {
		t.Fatal(err)
	}
	meta := &MacAppUpdateMetadataExpectation{PubKey: keys.PubB64}

	// Valid full bundle passes base + update metadata checks.
	goodApp := makeFakeFairyAppWithMeta(
		t, t.TempDir(), "com.eloxt.fairy", "4.0.0", "1.2", "Fairy",
		keys.PubB64, "https://releases.fairy.eloxt.cn/fairy/releases", "stable",
	)
	if err := ValidateMacAppInfoPlistWithMetadata(goodApp, "com.eloxt.fairy", "v4.0.0", meta); err != nil {
		t.Fatalf("expected valid Info.plist to pass: %v", err)
	}

	// Base field failures: bundle ID, version, executable, CFBundleVersion.
	badID := makeFakeFairyApp(t, t.TempDir(), "com.evil.fairy", "4.0.0")
	if err := ValidateMacAppInfoPlist(badID, "com.eloxt.fairy", "4.0.0"); err == nil || !strings.Contains(err.Error(), "CFBundleIdentifier") {
		t.Fatalf("expected CFBundleIdentifier mismatch, got: %v", err)
	}
	badVer := makeFakeFairyApp(t, t.TempDir(), "com.eloxt.fairy", "3.9.9")
	if err := ValidateMacAppInfoPlist(badVer, "com.eloxt.fairy", "4.0.0"); err == nil || !strings.Contains(err.Error(), "CFBundleShortVersionString") {
		t.Fatalf("expected CFBundleShortVersionString mismatch, got: %v", err)
	}
	badExec := makeFakeFairyAppWithMeta(t, t.TempDir(), "com.eloxt.fairy", "4.0.0", "1", "NotFairy", "", "", "")
	if err := ValidateMacAppInfoPlist(badExec, "com.eloxt.fairy", "4.0.0"); err == nil || !strings.Contains(err.Error(), "CFBundleExecutable") {
		t.Fatalf("expected CFBundleExecutable mismatch, got: %v", err)
	}
	badBuildVer := makeFakeFairyAppWithMeta(t, t.TempDir(), "com.eloxt.fairy", "4.0.0", "$(CURRENT_PROJECT_VERSION)", "Fairy", "", "", "")
	if err := ValidateMacAppInfoPlist(badBuildVer, "com.eloxt.fairy", "4.0.0"); err == nil || !strings.Contains(err.Error(), "CFBundleVersion") {
		t.Fatalf("expected CFBundleVersion macro rejection, got: %v", err)
	}

	// [P1-2] Symlinked Info.plist must be rejected via Lstat.
	symApp := makeFakeFairyApp(t, t.TempDir(), "com.eloxt.fairy", "4.0.0")
	realPlist := filepath.Join(t.TempDir(), "outside.plist")
	rawOrig, _ := os.ReadFile(filepath.Join(symApp, "Contents", "Info.plist"))
	_ = os.WriteFile(realPlist, rawOrig, 0o644)
	_ = os.Remove(filepath.Join(symApp, "Contents", "Info.plist"))
	if err := os.Symlink(realPlist, filepath.Join(symApp, "Contents", "Info.plist")); err != nil {
		t.Fatal(err)
	}
	if err := ValidateMacAppInfoPlist(symApp, "com.eloxt.fairy", "4.0.0"); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("expected symlink Info.plist to be rejected, got: %v", err)
	}

	// [P1-2] Update metadata checks: pubkey mismatch, empty pubkey, unexpanded macro, missing feed/channel.
	mismatchPub := makeFakeFairyAppWithMeta(t, t.TempDir(), "com.eloxt.fairy", "4.0.0", "1", "Fairy", "WRONGPUBKEY", "https://releases.fairy.eloxt.cn/fairy/releases", "stable")
	if err := ValidateMacAppInfoPlistWithMetadata(mismatchPub, "com.eloxt.fairy", "4.0.0", meta); err == nil || !strings.Contains(err.Error(), "UPDATE_ED25519_PUBKEY mismatch") {
		t.Fatalf("expected pubkey mismatch rejection, got: %v", err)
	}
	emptyPub := makeFakeFairyAppWithMeta(t, t.TempDir(), "com.eloxt.fairy", "4.0.0", "1", "Fairy", "", "https://releases.fairy.eloxt.cn/fairy/releases", "stable")
	if err := ValidateMacAppInfoPlistWithMetadata(emptyPub, "com.eloxt.fairy", "4.0.0", meta); err == nil || !strings.Contains(err.Error(), "UPDATE_ED25519_PUBKEY") {
		t.Fatalf("expected empty pubkey rejection, got: %v", err)
	}
	macroPub := makeFakeFairyAppWithMeta(t, t.TempDir(), "com.eloxt.fairy", "4.0.0", "1", "Fairy", "$(FAIRY_UPDATE_ED25519_PUBKEY)", "https://releases.fairy.eloxt.cn/fairy/releases", "stable")
	if err := ValidateMacAppInfoPlistWithMetadata(macroPub, "com.eloxt.fairy", "4.0.0", meta); err == nil || !strings.Contains(err.Error(), "unexpanded Xcode macro") {
		t.Fatalf("expected unexpanded macro rejection, got: %v", err)
	}
	macroFeed := makeFakeFairyAppWithMeta(t, t.TempDir(), "com.eloxt.fairy", "4.0.0", "1", "Fairy", keys.PubB64, "$(FAIRY_UPDATE_FEED_BASE_URL)", "stable")
	if err := ValidateMacAppInfoPlistWithMetadata(macroFeed, "com.eloxt.fairy", "4.0.0", meta); err == nil || !strings.Contains(err.Error(), "unexpanded Xcode macro") {
		t.Fatalf("expected unexpanded feed URL macro rejection, got: %v", err)
	}

	// [P1-2] Binary plist plutil invocation isolates stdout from stderr warnings and passes `--`.
	bplistApp := makeFakeFairyApp(t, t.TempDir(), "com.eloxt.fairy", "4.0.0")
	xmlBackup, _ := os.ReadFile(filepath.Join(bplistApp, "Contents", "Info.plist"))
	_ = os.WriteFile(filepath.Join(bplistApp, "Contents", "Info.plist"), []byte("bplist00fake"), 0o644)
	origSplit := runMacOSCmdSplit
	var gotPlutilArgs []string
	runMacOSCmdSplit = func(dir string, extraEnv []string, name string, args ...string) ([]byte, []byte, error) {
		gotPlutilArgs = append([]string{name}, args...)
		return xmlBackup, []byte("plutil stderr diagnostic noise"), nil
	}
	bErr := ValidateMacAppInfoPlist(bplistApp, "com.eloxt.fairy", "4.0.0")
	runMacOSCmdSplit = origSplit
	if bErr != nil {
		t.Fatalf("expected binary plist with stderr noise to parse cleanly from stdout: %v", bErr)
	}
	if !strings.Contains(strings.Join(gotPlutilArgs, " "), "plutil -convert xml1 -o - -- ") {
		t.Fatalf("expected plutil to use '--' delimiter, got: %v", gotPlutilArgs)
	}
}

func TestPackAndVerifyMacAppTarGzStrictSecurity(t *testing.T) {
	// 1. Happy path + [P1-3] sticky/setgid directory mode (0o1755) normalized cleanly.
	stage := t.TempDir()
	appDir := makeFakeFairyApp(t, stage, "com.eloxt.fairy", "4.0.0")
	stickyDir := filepath.Join(appDir, "Contents", "Resources", "StickySub")
	if err := os.MkdirAll(stickyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stickyDir, os.ModeSticky|0o755); err != nil {
		t.Fatal(err)
	}
	fwDir := filepath.Join(appDir, "Contents", "Frameworks", "Demo.framework", "Versions", "A")
	if err := os.MkdirAll(fwDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fwDir, "Demo"), []byte("dylib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("A", filepath.Join(appDir, "Contents", "Frameworks", "Demo.framework", "Versions", "Current")); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(appDir, "._Info.plist"), []byte("appledouble"), 0o644)
	_ = os.WriteFile(filepath.Join(appDir, ".DS_Store"), []byte("dsstore"), 0o644)

	tarPath := filepath.Join(t.TempDir(), "Fairy-4.0.0-darwin-arm64.tar.gz")
	if err := PackMacAppTarGz(appDir, tarPath); err != nil {
		t.Fatalf("PackMacAppTarGz valid bundle (with sticky dir) failed: %v", err)
	}
	if err := VerifyMacAppTarGz(tarPath); err != nil {
		t.Fatalf("VerifyMacAppTarGz valid archive failed: %v", err)
	}

	// Helper to synthesize custom raw tar.gz archives for security attack tests.
	writeCustomTarGz := func(t *testing.T, entries []tar.Header, trailingTarBytes []byte, trailingRawBytes []byte) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "custom.tar.gz")
		var gzBuf bytes.Buffer
		gz := gzip.NewWriter(&gzBuf)
		tw := tar.NewWriter(gz)
		for _, h := range entries {
			hdr := h
			var body []byte
			if hdr.Typeflag == tar.TypeReg {
				if hdr.Size == 0 {
					body = []byte("x")
					hdr.Size = int64(len(body))
				} else {
					body = bytes.Repeat([]byte("A"), int(hdr.Size))
				}
			}
			if err := tw.WriteHeader(&hdr); err != nil {
				t.Fatal(err)
			}
			if len(body) > 0 {
				if _, err := tw.Write(body); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if len(trailingTarBytes) > 0 {
			if _, err := gz.Write(trailingTarBytes); err != nil {
				t.Fatal(err)
			}
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if len(trailingRawBytes) > 0 {
			gzBuf.Write(trailingRawBytes)
		}
		if err := os.WriteFile(p, gzBuf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	baseGoodEntries := []tar.Header{
		{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "Fairy.app/Contents/MacOS/Fairy", Typeflag: tar.TypeReg, Mode: 0o755},
	}

	badCases := []struct {
		name             string
		entries          []tar.Header
		trailingTarBytes []byte
		trailingRawBytes []byte
	}{
		{
			name:    "appledouble_entry",
			entries: append(append([]tar.Header(nil), baseGoodEntries...), tar.Header{Name: "Fairy.app/Contents/._Info.plist", Typeflag: tar.TypeReg, Mode: 0o644}),
		},
		{
			name:    "multiple_top_level_dirs",
			entries: append(append([]tar.Header(nil), baseGoodEntries...), tar.Header{Name: "ExtraDir/evil.txt", Typeflag: tar.TypeReg, Mode: 0o644}),
		},
		{
			name:    "path_traversal",
			entries: append(append([]tar.Header(nil), baseGoodEntries...), tar.Header{Name: "Fairy.app/../../etc/passwd", Typeflag: tar.TypeReg, Mode: 0o644}),
		},
		{
			name: "absolute_path",
			entries: []tar.Header{
				{Name: "/Applications/Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
			},
		},
		{
			name:    "escaping_symlink",
			entries: append(append([]tar.Header(nil), baseGoodEntries...), tar.Header{Name: "Fairy.app/Contents/escape", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "../../../etc/passwd"}),
		},
		{
			// [P1-1] Attack 1: multi-hop lexical collapse a/b/link1 -> ../.. + a/b/link2 -> link1/../outside
			name: "multihop_lexical_collapse_symlink",
			entries: append(append([]tar.Header(nil), baseGoodEntries...),
				tar.Header{Name: "Fairy.app/a/b/link1", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "../.."},
				tar.Header{Name: "Fairy.app/a/b/link2", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "link1/../outside"},
			),
		},
		{
			// [P1-1] Attack 2: symlink-ancestor escape Contents/sub -> .. + Contents/sub/escape -> ../outside
			name: "symlink_ancestor_escape",
			entries: append(append([]tar.Header(nil), baseGoodEntries...),
				tar.Header{Name: "Fairy.app/Contents/sub", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: ".."},
				tar.Header{Name: "Fairy.app/Contents/sub/escape", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "../outside"},
			),
		},
		{
			// [P1-1] Attack 3: prefix cyclic symlink Contents/loop -> loop/sub
			name: "prefix_cyclic_symlink",
			entries: append(append([]tar.Header(nil), baseGoodEntries...),
				tar.Header{Name: "Fairy.app/Contents/loop", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "loop/sub"},
			),
		},
		{
			name:    "absolute_symlink",
			entries: append(append([]tar.Header(nil), baseGoodEntries...), tar.Header{Name: "Fairy.app/Contents/abs", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "/Applications"}),
		},
		{
			name: "cyclic_symlink",
			entries: append(append([]tar.Header(nil), baseGoodEntries...),
				tar.Header{Name: "Fairy.app/Contents/a", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "b"},
				tar.Header{Name: "Fairy.app/Contents/b", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "a"},
			),
		},
		{
			name:    "setuid_bit",
			entries: append(append([]tar.Header(nil), baseGoodEntries...), tar.Header{Name: "Fairy.app/Contents/MacOS/Helper", Typeflag: tar.TypeReg, Mode: 0o4755}),
		},
		{
			name: "leaked_host_uname",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644, Uname: "alice"},
				{Name: "Fairy.app/Contents/MacOS/Fairy", Typeflag: tar.TypeReg, Mode: 0o755},
			},
		},
		{
			name: "missing_info_plist",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/MacOS/Fairy", Typeflag: tar.TypeReg, Mode: 0o755},
			},
		},
		{
			// [P1-1] Missing main executable Fairy.app/Contents/MacOS/Fairy
			name: "missing_main_executable",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
			},
		},
		{
			// [P1-1] Main executable lacks execute permission bits
			name: "non_executable_main_binary",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
				{Name: "Fairy.app/Contents/MacOS/Fairy", Typeflag: tar.TypeReg, Mode: 0o644},
			},
		},
		{
			// [P1-1] Non-zero trailing bytes inside gzip stream after tar EOF blocks
			name:             "nonzero_trailing_tar_bytes",
			entries:          baseGoodEntries,
			trailingTarBytes: []byte{0x00, 0x00, 0xde, 0xad},
		},
		{
			// [P1-1] Concatenated garbage bytes after gzip stream trailer
			name:             "concatenated_garbage_after_gzip",
			entries:          baseGoodEntries,
			trailingRawBytes: []byte("TRAILING_GARBAGE"),
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeCustomTarGz(t, tc.entries, tc.trailingTarBytes, tc.trailingRawBytes)
			if err := VerifyMacAppTarGz(p); err == nil {
				t.Fatalf("VerifyMacAppTarGz(%s) unexpectedly succeeded", tc.name)
			}
		})
	}

	// [P1-1] Decompression bomb limit check.
	origLimit := maxMacOSArchiveDecompressedBytes
	maxMacOSArchiveDecompressedBytes = 4096
	defer func() { maxMacOSArchiveDecompressedBytes = origLimit }()
	bombPath := writeCustomTarGz(t, []tar.Header{
		{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "Fairy.app/Contents/MacOS/Fairy", Typeflag: tar.TypeReg, Mode: 0o755, Size: 8192},
	}, nil, nil)
	if err := VerifyMacAppTarGz(bombPath); err == nil || !strings.Contains(err.Error(), "max decompressed size limit") {
		t.Fatalf("expected decompression bomb rejection, got: %v", err)
	}
}

func TestCopyDirCleanAndEntitlementsPathContainment(t *testing.T) {
	// [P1-4] copyDirClean dereferences symlinked root directory cleanly.
	realApp := makeFakeFairyApp(t, t.TempDir(), "com.eloxt.fairy", "4.0.0")
	linkParent := t.TempDir()
	symlinkApp := filepath.Join(linkParent, "FairyLink.app")
	if err := os.Symlink(realApp, symlinkApp); err != nil {
		t.Fatal(err)
	}
	dstApp := filepath.Join(t.TempDir(), "Fairy.app")
	if err := copyDirClean(symlinkApp, dstApp); err != nil {
		t.Fatalf("copyDirClean symlink root failed: %v", err)
	}
	if err := ValidateMacAppInfoPlist(dstApp, "com.eloxt.fairy", "4.0.0"); err != nil {
		t.Fatalf("copied app from symlink root invalid: %v", err)
	}

	// [P1-4] copyDirClean rejects FIFO special files immediately without blocking.
	fifoApp := makeFakeFairyApp(t, t.TempDir(), "com.eloxt.fairy", "4.0.0")
	fifoPath := filepath.Join(fifoApp, "Contents", "Resources", "trap.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if err := copyDirClean(fifoApp, filepath.Join(t.TempDir(), "Out.app")); err == nil || !strings.Contains(err.Error(), "non-regular special file") {
		t.Fatalf("expected copyDirClean to reject FIFO special file, got: %v", err)
	}

	// [P1-4] resolveMacOSEntitlementsPath rejects '../' traversal, absolute paths, and missing files.
	tmpRepo := t.TempDir()
	entDir := filepath.Join(tmpRepo, "macos", "FairyMac", "Resources")
	if err := os.MkdirAll(entDir, 0o755); err != nil {
		t.Fatal(err)
	}
	entFile := filepath.Join(entDir, "FairyMac.entitlements")
	if err := os.WriteFile(entFile, []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpRepo, "outside.entitlements"), []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}

	gotEnt, err := resolveMacOSEntitlementsPath(tmpRepo, MacOSProjectConfig{EntitlementsRelPath: "FairyMac/Resources/FairyMac.entitlements"})
	if err != nil || gotEnt != entFile {
		t.Fatalf("resolveMacOSEntitlementsPath valid = (%q, %v), want (%q, nil)", gotEnt, err, entFile)
	}
	if _, err := resolveMacOSEntitlementsPath(tmpRepo, MacOSProjectConfig{EntitlementsRelPath: "../outside.entitlements"}); err == nil {
		t.Fatal("expected resolveMacOSEntitlementsPath to reject '../' traversal")
	}
	if _, err := resolveMacOSEntitlementsPath(tmpRepo, MacOSProjectConfig{EntitlementsRelPath: "/etc/passwd"}); err == nil {
		t.Fatal("expected resolveMacOSEntitlementsPath to reject absolute path")
	}
	if _, err := resolveMacOSEntitlementsPath(tmpRepo, MacOSProjectConfig{EntitlementsRelPath: "FairyMac/Resources/Missing.entitlements"}); err == nil {
		t.Fatal("expected resolveMacOSEntitlementsPath to reject missing file")
	}
}

func TestXcodeArchiveCommandBuilderAndStubbedPipeline(t *testing.T) {
	// 1. Verify XcodeArchiveOptions argument generation for arm64 ad-hoc and amd64 Developer ID.
	armArgs, err := BuildXcodeArchiveArgs(XcodeArchiveOptions{
		ArchivePath:  "/tmp/FairyMac-arm64.xcarchive",
		Arch:         "arm64",
		Version:      "4.0.0",
		BaseURL:      "https://releases.fairy.eloxt.cn/fairy/releases",
		Channel:      "stable",
		PubKey:       "TESTPUBKEY",
		SignIdentity: "-",
	})
	if err != nil {
		t.Fatalf("BuildXcodeArchiveArgs arm64: %v", err)
	}
	joinedArm := strings.Join(armArgs, " ")
	for _, want := range []string{
		"archive -project FairyMac.xcodeproj -scheme FairyMac -configuration Release",
		"-destination generic/platform=macOS",
		"-archivePath /tmp/FairyMac-arm64.xcarchive",
		"ARCHS=arm64",
		"ONLY_ACTIVE_ARCH=NO",
		"MARKETING_VERSION=4.0.0",
		"FAIRY_UPDATE_FEED_BASE_URL=https://releases.fairy.eloxt.cn/fairy/releases",
		"FAIRY_UPDATE_CHANNEL=stable",
		"FAIRY_UPDATE_ED25519_PUBKEY=TESTPUBKEY",
		"CODE_SIGNING_ALLOWED=NO",
	} {
		if !strings.Contains(joinedArm, want) {
			t.Fatalf("arm64 xcodebuild args missing %q:\n%s", want, joinedArm)
		}
	}

	x64Args, err := BuildXcodeArchiveArgs(XcodeArchiveOptions{
		ArchivePath:  "/tmp/FairyMac-x86_64.xcarchive",
		Arch:         "x86_64",
		Version:      "4.0.0",
		SignIdentity: "Developer ID Application: Fairy Inc (TEAM123)",
	})
	if err != nil {
		t.Fatalf("BuildXcodeArchiveArgs x86_64: %v", err)
	}
	joinedX64 := strings.Join(x64Args, " ")
	for _, want := range []string{
		"ARCHS=x86_64",
		"ONLY_ACTIVE_ARCH=NO",
		"CODE_SIGN_STYLE=Manual",
		"CODE_SIGN_IDENTITY=Developer ID Application: Fairy Inc (TEAM123)",
		"ENABLE_HARDENED_RUNTIME=YES",
	} {
		if !strings.Contains(joinedX64, want) {
			t.Fatalf("x86_64 xcodebuild args missing %q:\n%s", want, joinedX64)
		}
	}

	// 2. Stubbed full Developer ID Xcode build -> sign -> notarize -> tar.gz -> dmg -> verify -> notarize -> validate pipeline.
	origMacCmd := runMacOSCmd
	origDarwin := isDarwinHost
	defer func() {
		runMacOSCmd = origMacCmd
		isDarwinHost = origDarwin
	}()
	isDarwinHost = func() bool { return true }

	tmpRepo := t.TempDir()
	entDir := filepath.Join(tmpRepo, "macos", "FairyMac", "Resources")
	if err := os.MkdirAll(entDir, 0o755); err != nil {
		t.Fatal(err)
	}
	entFile := filepath.Join(entDir, "FairyMac.entitlements")
	if err := os.WriteFile(entFile, []byte("<plist></plist>"), 0o644); err != nil {
		t.Fatal(err)
	}

	keys, err := GenerateEphemeralDryRunKey()
	if err != nil {
		t.Fatal(err)
	}

	var calls []string
	runMacOSCmd = func(dir string, extraEnv []string, name string, args ...string) ([]byte, error) {
		calls = append(calls, fmt.Sprintf("%s %s (dir=%s env=%v)", name, strings.Join(args, " "), filepath.Base(dir), extraEnv))
		switch name {
		case "xcodegen":
			if err := os.MkdirAll(filepath.Join(dir, "FairyMac.xcodeproj"), 0o755); err != nil {
				return nil, err
			}
		case "xcodebuild":
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-archivePath" {
					prodApps := filepath.Join(args[i+1], "Products", "Applications")
					if err := os.MkdirAll(prodApps, 0o755); err != nil {
						return nil, err
					}
					makeFakeFairyAppWithMeta(
						t, prodApps, "com.eloxt.fairy", "4.0.0", "1", "Fairy",
						keys.PubB64, "https://releases.fairy.eloxt.cn/fairy/releases", "stable",
					)
				}
			}
		case "hdiutil":
			dmgPath := args[len(args)-1]
			if err := os.WriteFile(dmgPath, []byte("fake-dmg-udzo"), 0o644); err != nil {
				return nil, err
			}
		}
		return []byte("ok"), nil
	}

	outDir := t.TempDir()
	projCfg := MacOSProjectConfig{
		MarketingVersion:        "4.0.0",
		CurrentProjectVersion:   "1",
		ProductName:             "Fairy",
		ProductBundleIdentifier: "com.eloxt.fairy",
		EntitlementsRelPath:     "FairyMac/Resources/FairyMac.entitlements",
		HasFairyMacScheme:       true,
	}

	art, err := BuildMacOSTargetArtifacts(MacOSBuildOptions{
		RepoRoot:      tmpRepo,
		OutDir:        outDir,
		Target:        "darwin-arm64",
		Version:       "4.0.0",
		BaseURL:       "https://releases.fairy.eloxt.cn/fairy/releases",
		Channel:       "stable",
		SignIdentity:  "Developer ID Application: Fairy Inc (TEAM123)",
		NotaryProfile: "fairy-notary",
		Keys:          keys,
	}, projCfg)
	if err != nil {
		t.Fatalf("BuildMacOSTargetArtifacts stubbed failed: %v", err)
	}

	// Verify generated FairyMac.xcodeproj was cleaned up so repo stays clean.
	if _, err := os.Stat(filepath.Join(tmpRepo, "macos", "FairyMac.xcodeproj")); !os.IsNotExist(err) {
		t.Fatalf("expected generated macos/FairyMac.xcodeproj to be cleaned up after build, err=%v", err)
	}

	// [P1-4] Verify full command sequence including `--`, DMG `codesign --verify --strict`, and `xcrun stapler validate` on DMG.
	wantSubstrings := []string{
		"xcodegen generate (dir=macos",
		"xcodebuild archive -project FairyMac.xcodeproj -scheme FairyMac",
		"codesign --force --deep --options runtime --timestamp --entitlements " + entFile + " --sign Developer ID Application: Fairy Inc (TEAM123) -- ",
		"codesign --verify --deep --strict -- ",
		"ditto -c -k --keepParent",
		"xcrun notarytool submit",
		"xcrun stapler staple",
		"xcrun stapler validate",
		"cp -R -- ",
		"hdiutil create -volname Fairy",
		"codesign --force --sign Developer ID Application: Fairy Inc (TEAM123) --timestamp -- ",
		"codesign --verify --strict -- ",
		"xcrun notarytool submit",
		"xcrun stapler staple",
		"xcrun stapler validate",
	}
	if len(calls) != len(wantSubstrings) {
		t.Fatalf("command count = %d, want %d:\n%s", len(calls), len(wantSubstrings), strings.Join(calls, "\n"))
	}
	for i, sub := range wantSubstrings {
		if !strings.Contains(calls[i], sub) {
			t.Fatalf("step %d = %q, want substring %q", i, calls[i], sub)
		}
	}
	if art.ArchiveName != "Fairy-4.0.0-darwin-arm64.tar.gz" || art.InstallerName != "Fairy-4.0.0-darwin-arm64.dmg" {
		t.Fatalf("unexpected artifact names: archive=%q installer=%q", art.ArchiveName, art.InstallerName)
	}
}

func TestMacOSOfflineEndToEndFiveDomainAndDualManifestCompatibility(t *testing.T) {
	tmpRepo := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpRepo, "VERSION"), []byte("4.0.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpRepo, "CHANGELOG.md"), []byte("# Changelog\n\n## [4.0.0] - 2026-12-30\n- 原生 macOS Swift 6 客户端\n- 纯 CryptoKit 5 域 Ed25519 自更新\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmpRepo, "macos"), 0o755); err != nil {
		t.Fatal(err)
	}
	projectYML := `name: FairyMac
settings:
  base:
    MARKETING_VERSION: "4.0.0"
    CURRENT_PROJECT_VERSION: "1"
targets:
  Fairy:
    type: application
    settings:
      base:
        PRODUCT_NAME: Fairy
        PRODUCT_BUNDLE_IDENTIFIER: com.eloxt.fairy
        CODE_SIGN_ENTITLEMENTS: FairyMac/Resources/FairyMac.entitlements
schemes:
  FairyMac: {}
`
	if err := os.WriteFile(filepath.Join(tmpRepo, "macos", "project.yml"), []byte(projectYML), 0o644); err != nil {
		t.Fatal(err)
	}

	keys, err := GenerateEphemeralDryRunKey()
	if err != nil {
		t.Fatal(err)
	}
	privKeyPath := filepath.Join(t.TempDir(), "ed25519.key")
	if err := os.WriteFile(privKeyPath, []byte(base64.StdEncoding.EncodeToString(keys.Private)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAIRY_UPDATE_PRIVKEY_FILE", privKeyPath)
	t.Setenv("QINIU_CDN_DOMAIN", "releases.fairy.eloxt.cn")

	armApp := makeFakeFairyAppWithMeta(t, t.TempDir(), "com.eloxt.fairy", "4.0.0", "1", "Fairy", keys.PubB64, "https://releases.fairy.eloxt.cn/fairy/releases", "stable")
	amdApp := makeFakeFairyAppWithMeta(t, t.TempDir(), "com.eloxt.fairy", "4.0.0", "1", "Fairy", keys.PubB64, "https://releases.fairy.eloxt.cn/fairy/releases", "stable")

	// Stub darwin host + hdiutil/cp so prebuilt real-DMG packaging executes end-to-end offline.
	origDarwin := isDarwinHost
	origMacCmd := runMacOSCmd
	isDarwinHost = func() bool { return true }
	runMacOSCmd = func(dir string, extraEnv []string, name string, args ...string) ([]byte, error) {
		if name == "hdiutil" {
			dmgPath := args[len(args)-1]
			if err := os.WriteFile(dmgPath, []byte("stub-udzo-dmg-"+filepath.Base(dmgPath)), 0o644); err != nil {
				return nil, err
			}
		}
		return []byte("ok"), nil
	}
	defer func() {
		isDarwinHost = origDarwin
		runMacOSCmd = origMacCmd
	}()

	outDir := filepath.Join(t.TempDir(), "dist-v4.0.0")
	err = runCLI([]string{
		"--client", "macos",
		"--repo-root", tmpRepo,
		"--out-dir", outDir,
		"--channel", "stable",
		"--min-supported", "2.5.0",
		"--prebuilt-app", fmt.Sprintf("darwin-arm64=%s,darwin-amd64=%s", armApp, amdApp),
		"--skip-sign-app",
		"--dry-run",
	})
	if err != nil {
		t.Fatalf("runCLI --client macos --dry-run failed: %v", err)
	}

	latestJSON, err := os.ReadFile(filepath.Join(outDir, "latest.json"))
	if err != nil {
		t.Fatalf("read latest.json: %v", err)
	}
	latestSigRaw, err := os.ReadFile(filepath.Join(outDir, "latest.json.sig"))
	if err != nil {
		t.Fatalf("read latest.json.sig: %v", err)
	}
	sumsTxt, err := os.ReadFile(filepath.Join(outDir, "SHA256SUMS.txt"))
	if err != nil {
		t.Fatalf("read SHA256SUMS.txt: %v", err)
	}
	sumsSigRaw, err := os.ReadFile(filepath.Join(outDir, "SHA256SUMS.txt.sig"))
	if err != nil {
		t.Fatalf("read SHA256SUMS.txt.sig: %v", err)
	}

	// Domain 1: exact Ed25519Verifier.swift payload = "fairy-latest-v1\n" + rawJSON
	latestSigBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(latestSigRaw)))
	if err != nil || len(latestSigBytes) != ed25519.SignatureSize {
		t.Fatalf("invalid latest.json.sig: err=%v len=%d", err, len(latestSigBytes))
	}
	domain1Payload := append([]byte("fairy-latest-v1\n"), latestJSON...)
	if !ed25519.Verify(keys.Public, domain1Payload, latestSigBytes) {
		t.Fatal("Domain 1 (latest.json.sig) failed Ed25519Verifier.swift canonical payload check")
	}

	// Domain 2: exact Ed25519Verifier.swift payload = "fairy-sha256sums-v1\n" + rawSums
	sumsSigBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sumsSigRaw)))
	if err != nil || len(sumsSigBytes) != ed25519.SignatureSize {
		t.Fatalf("invalid SHA256SUMS.txt.sig: err=%v len=%d", err, len(sumsSigBytes))
	}
	domain2Payload := append([]byte("fairy-sha256sums-v1\n"), sumsTxt...)
	if !ed25519.Verify(keys.Public, domain2Payload, sumsSigBytes) {
		t.Fatal("Domain 2 (SHA256SUMS.txt.sig) failed Ed25519Verifier.swift canonical payload check")
	}

	var latest LatestManifest
	if err := json.Unmarshal(latestJSON, &latest); err != nil {
		t.Fatalf("unmarshal latest.json: %v", err)
	}
	if latest.SchemaVersion != 1 || latest.Channel != "stable" || latest.Version != "4.0.0" || latest.MinSupportedVersion != "2.5.0" {
		t.Fatalf("unexpected latest.json header: %+v", latest)
	}
	if len(latest.Platforms) != 2 {
		t.Fatalf("expected exactly 2 macOS platforms in latest.json, got %d", len(latest.Platforms))
	}

	for _, target := range []string{"darwin-arm64", "darwin-amd64"} {
		plat, ok := latest.Platforms[target]
		if !ok {
			t.Fatalf("latest.json missing %s", target)
		}
		wantManifestURL := "https://releases.fairy.eloxt.cn/fairy/releases/stable/update-" + target + ".json"
		if plat.MyGoManifestURL != wantManifestURL {
			t.Fatalf("%s mygo_manifest_url = %q, want %q", target, plat.MyGoManifestURL, wantManifestURL)
		}

		// Domain 3: exact Ed25519Verifier.swift installerPayload
		dmgPath := filepath.Join(outDir, fmt.Sprintf("Fairy-4.0.0-%s.dmg", target))
		_, dmgHex, dmgSize, err := FileSHA256(dmgPath)
		if err != nil {
			t.Fatalf("FileSHA256 %s: %v", dmgPath, err)
		}
		if plat.InstallerSize != dmgSize || plat.InstallerSHA256 != dmgHex {
			t.Fatalf("%s installer metadata mismatch: got size=%d sha=%q, want size=%d sha=%q", target, plat.InstallerSize, plat.InstallerSHA256, dmgSize, dmgHex)
		}
		domain3Payload := []byte(fmt.Sprintf("fairy-installer-v1\napp com.eloxt.fairy\ntarget %s\nversion 4.0.0\nsha256 %s\n", target, strings.ToLower(dmgHex)))
		instSigBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(plat.InstallerSig))
		if err != nil || !ed25519.Verify(keys.Public, domain3Payload, instSigBytes) {
			t.Fatalf("Domain 3 (installer_sig for %s) failed Ed25519Verifier.swift canonical payload check", target)
		}

		tarPath := filepath.Join(outDir, fmt.Sprintf("Fairy-4.0.0-%s.tar.gz", target))
		if err := VerifyMacAppTarGz(tarPath); err != nil {
			t.Fatalf("VerifyMacAppTarGz(%s): %v", tarPath, err)
		}
		archDigest, archHex, archSize, err := FileSHA256(tarPath)
		if err != nil {
			t.Fatalf("FileSHA256 %s: %v", tarPath, err)
		}
		rawUpdate, err := os.ReadFile(filepath.Join(outDir, "update-"+target+".json"))
		if err != nil {
			t.Fatalf("read update-%s.json: %v", target, err)
		}
		var mm MyGoManifest
		if err := json.Unmarshal(rawUpdate, &mm); err != nil {
			t.Fatalf("unmarshal update-%s.json: %v", target, err)
		}
		if mm.Version != "4.0.0" || mm.Size != archSize || !strings.HasSuffix(mm.URL, "/v4.0.0/Fairy-4.0.0-"+target+".tar.gz") {
			t.Fatalf("unexpected update-%s.json: %+v", target, mm)
		}

		// Domain 4: raw 32-byte SHA-256 digest
		sig1Bytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(mm.Signature))
		if err != nil || !ed25519.Verify(keys.Public, archDigest, sig1Bytes) {
			t.Fatalf("Domain 4 (V1 signature for %s) failed Ed25519Verifier.swift check", target)
		}

		// Domain 5: mygo-update-file-2
		domain5Payload := []byte(fmt.Sprintf("mygo-update-file-2\napp com.eloxt.fairy\nkind archive\ntarget %s\nversion 4.0.0\nfrom \nsha256 %s\n", target, strings.ToLower(archHex)))
		sig2Bytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(mm.Signature2))
		if err != nil || !ed25519.Verify(keys.Public, domain5Payload, sig2Bytes) {
			t.Fatalf("Domain 5 (V2 signature2 for %s) failed Ed25519Verifier.swift check", target)
		}

		if ed25519.Verify(keys.Public, archDigest, sig2Bytes) {
			t.Fatalf("Domain 5 signature2 must not verify Domain 4 payload for %s", target)
		}
		if ed25519.Verify(keys.Public, domain5Payload, sig1Bytes) {
			t.Fatalf("Domain 4 signature must not verify Domain 5 payload for %s", target)
		}
	}

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	swiftBytes, err := os.ReadFile(filepath.Join(repoRoot, "macos", "FairyMac", "Updater", "Ed25519Verifier.swift"))
	if err != nil {
		t.Fatalf("read Ed25519Verifier.swift: %v", err)
	}
	swiftSrc := string(swiftBytes)
	for _, want := range []string{
		`appIdentifier = "com.eloxt.fairy"`,
		`latestPrefix = "fairy-latest-v1\n"`,
		`sha256SumsPrefix = "fairy-sha256sums-v1\n"`,
		`installerPrefix = "fairy-installer-v1\n"`,
		`archiveV2Prefix = "mygo-update-file-2\n"`,
	} {
		if !strings.Contains(swiftSrc, want) {
			t.Fatalf("Ed25519Verifier.swift missing expected constant %q", want)
		}
	}
}

func TestMacOSQiniuPublishOrderPutPolicyAndImmutableFailureAbort(t *testing.T) {
	keys, err := GenerateEphemeralDryRunKey()
	if err != nil {
		t.Fatal(err)
	}
	origDarwin := isDarwinHost
	isDarwinHost = func() bool { return false }
	defer func() { isDarwinHost = origDarwin }()

	outDir := t.TempDir()
	projCfg := MacOSProjectConfig{
		MarketingVersion:        "4.0.0",
		CurrentProjectVersion:   "1",
		ProductName:             "Fairy",
		ProductBundleIdentifier: "com.eloxt.fairy",
		HasFairyMacScheme:       true,
	}

	type uploadRecord struct {
		key        string
		scope      string
		insertOnly bool
	}

	var (
		mu             sync.Mutex
		uploads        []uploadRecord
		objects        = make(map[string][]byte)
		failOnKeyMatch string
	)
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/upload":
			_ = r.ParseMultipartForm(10 << 20)
			key := r.FormValue("key")
			tok := r.FormValue("token")
			parts := strings.Split(tok, ":")
			if len(parts) != 3 {
				http.Error(w, "invalid token", http.StatusUnauthorized)
				return
			}
			polRaw, err := base64.URLEncoding.DecodeString(parts[2])
			if err != nil {
				http.Error(w, "invalid putPolicy", http.StatusBadRequest)
				return
			}
			var pol map[string]any
			if err := json.Unmarshal(polRaw, &pol); err != nil {
				http.Error(w, "invalid putPolicy json", http.StatusBadRequest)
				return
			}
			scope, _ := pol["scope"].(string)
			ins := false
			if v, ok := pol["insertOnly"].(float64); ok && v == 1 {
				ins = true
			}

			mu.Lock()
			shouldFail := failOnKeyMatch != "" && strings.Contains(key, failOnKeyMatch)
			mu.Unlock()
			if shouldFail {
				http.Error(w, "simulated immutable upload failure", http.StatusInternalServerError)
				return
			}

			f, _, _ := r.FormFile("file")
			data, _ := io.ReadAll(f)
			_ = f.Close()
			mu.Lock()
			uploads = append(uploads, uploadRecord{key: key, scope: scope, insertOnly: ins})
			objects[key] = data
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"key":"` + key + `"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v2/tune/refresh":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":200,"invalidUrls":[]}`))
		case r.Method == http.MethodHead || r.Method == http.MethodGet:
			key := strings.TrimLeft(r.URL.Path, "/")
			mu.Lock()
			data, ok := objects[key]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = w.Write(data)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL
	bareHost := strings.TrimPrefix(srvURL, "http://")
	publicBase := "https://" + bareHost + "/fairy/releases"

	var arts []TargetArtifact
	for _, target := range []string{"darwin-arm64", "darwin-amd64"} {
		art, err := BuildMacOSTargetArtifacts(MacOSBuildOptions{
			RepoRoot:  outDir,
			OutDir:    outDir,
			Target:    target,
			Version:   "4.0.0",
			BaseURL:   publicBase,
			Channel:   "stable",
			Keys:      keys,
			DryRun:    true,
			SkipBuild: true,
		}, projCfg)
		if err != nil {
			t.Fatalf("BuildMacOSTargetArtifacts(%s): %v", target, err)
		}
		arts = append(arts, art)
	}

	cl := ExtractedChangelog{
		Version:      "4.0.0",
		ReleaseDate:  "2026-12-30",
		ReleaseNotes: []string{"Native macOS Swift 6 client"},
		Markdown:     "- Native macOS Swift 6 client",
	}
	latestJSON, latestSig, sumsTxt, sumsSig, updatedArts, err := GenerateReleaseManifests(
		outDir, publicBase, "stable", "4.0.0", "", "", cl, arts, keys, time.Now().UTC(),
	)
	if err != nil {
		t.Fatalf("GenerateReleaseManifests: %v", err)
	}
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", latestJSON, latestSig, sumsTxt, sumsSig, updatedArts); err != nil {
		t.Fatalf("VerifyAllFiveDomains: %v", err)
	}

	cfg := QiniuConfig{
		AccessKey:     "ak",
		SecretKey:     "sk",
		Bucket:        "fairy-dl",
		CDNDomain:     bareHost,
		UploadHost:    srvURL + "/upload",
		FusionBaseURL: srvURL,
		CDNScheme:     "http",
		HTTPClient:    srv.Client(),
		BackoffBase:   time.Millisecond,
	}

	// 1. [P2-3] Happy path: verify PutPolicy insertOnly=1 on all v4.0.0/* and bucket:key without insertOnly on all stable/*.
	if err := PublishToQiniu(context.Background(), cfg, "4.0.0", "stable", updatedArts, latestJSON, latestSig, sumsTxt, sumsSig, keys.Public); err != nil {
		t.Fatalf("PublishToQiniu macos: %v", err)
	}

	mu.Lock()
	var mutableKeys []string
	seenMutable := false
	for _, u := range uploads {
		if strings.HasPrefix(u.key, "fairy/releases/v4.0.0/") {
			if seenMutable {
				mu.Unlock()
				t.Fatalf("immutable key %q uploaded AFTER mutable channel pointer", u.key)
			}
			if !u.insertOnly || u.scope != "fairy-dl" {
				mu.Unlock()
				t.Fatalf("immutable key %q must have insertOnly=1 and bucket-only scope, got insertOnly=%v scope=%q", u.key, u.insertOnly, u.scope)
			}
		} else if strings.HasPrefix(u.key, "fairy/releases/stable/") {
			seenMutable = true
			if u.insertOnly || u.scope != "fairy-dl:"+u.key {
				mu.Unlock()
				t.Fatalf("mutable key %q must have insertOnly=false and scope fairy-dl:%s, got insertOnly=%v scope=%q", u.key, u.key, u.insertOnly, u.scope)
			}
			mutableKeys = append(mutableKeys, u.key)
		} else {
			mu.Unlock()
			t.Fatalf("unexpected key %q", u.key)
		}
	}
	mu.Unlock()

	wantMutable := []string{
		"fairy/releases/stable/update-darwin-arm64.json",
		"fairy/releases/stable/update-darwin-amd64.json",
		"fairy/releases/stable/latest.json",
		"fairy/releases/stable/latest.json.sig",
	}
	if strings.Join(mutableKeys, ",") != strings.Join(wantMutable, ",") {
		t.Fatalf("mutable upload order = %v, want %v", mutableKeys, wantMutable)
	}

	// 2. [P2-3] Negative test: if an immutable upload fails, mutable channel writes MUST be strictly 0.
	mu.Lock()
	uploads = nil
	objects = make(map[string][]byte)
	failOnKeyMatch = "Fairy-4.0.0-darwin-amd64.tar.gz"
	mu.Unlock()

	if err := PublishToQiniu(context.Background(), cfg, "4.0.0", "stable", updatedArts, latestJSON, latestSig, sumsTxt, sumsSig, keys.Public); err == nil {
		t.Fatal("expected PublishToQiniu to fail when immutable darwin-amd64 tar.gz upload fails")
	}
	mu.Lock()
	mutableAfterFail := 0
	for _, u := range uploads {
		if strings.HasPrefix(u.key, "fairy/releases/stable/") {
			mutableAfterFail++
		}
	}
	mu.Unlock()
	if mutableAfterFail != 0 {
		t.Fatalf("expected 0 mutable channel uploads after immutable upload failure, got %d", mutableAfterFail)
	}
}

func TestVerifyAllFiveDomainsRejectsTamperingEmptyAndCrossFieldMismatch(t *testing.T) {
	keys, err := GenerateEphemeralDryRunKey()
	if err != nil {
		t.Fatal(err)
	}
	origDarwin := isDarwinHost
	isDarwinHost = func() bool { return false }
	defer func() { isDarwinHost = origDarwin }()

	outDir := t.TempDir()
	art, err := BuildMacOSTargetArtifacts(MacOSBuildOptions{
		RepoRoot:  outDir,
		OutDir:    outDir,
		Target:    "darwin-arm64",
		Version:   "4.0.0",
		BaseURL:   "https://releases.fairy.eloxt.cn/fairy/releases",
		Channel:   "stable",
		Keys:      keys,
		DryRun:    true,
		SkipBuild: true,
	}, MacOSProjectConfig{
		MarketingVersion:        "4.0.0",
		CurrentProjectVersion:   "1",
		ProductName:             "Fairy",
		ProductBundleIdentifier: "com.eloxt.fairy",
		HasFairyMacScheme:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cl := ExtractedChangelog{
		Version:      "4.0.0",
		ReleaseNotes: []string{"Native macOS"},
		Markdown:     "- Native macOS",
	}
	latestJSON, latestSig, sumsTxt, sumsSig, updatedArts, err := GenerateReleaseManifests(
		outDir, "https://releases.fairy.eloxt.cn/fairy/releases", "stable", "4.0.0", "", "", cl, []TargetArtifact{art}, keys, time.Now().UTC(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", latestJSON, latestSig, sumsTxt, sumsSig, updatedArts); err != nil {
		t.Fatalf("baseline VerifyAllFiveDomains failed: %v", err)
	}

	// [P2-1] Reject empty artifacts slice.
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", latestJSON, latestSig, sumsTxt, sumsSig, nil); err == nil {
		t.Fatal("expected empty artifacts to be rejected")
	}

	// [P2-1] Reject expected version mismatch vs latest.json.
	if err := VerifyAllFiveDomains(keys.Public, "4.0.1", latestJSON, latestSig, sumsTxt, sumsSig, updatedArts); err == nil {
		t.Fatal("expected latest.json version mismatch to fail")
	}

	// [P2-1] Reject duplicate filename in SHA256SUMS.txt even if re-signed.
	dupSums := append(append([]byte(nil), sumsTxt...), sumsTxt...)
	dupSumsSig, _ := keys.SignSHA256Sums(dupSums)
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", latestJSON, latestSig, dupSums, dupSumsSig, updatedArts); err == nil {
		t.Fatal("expected duplicate SHA256SUMS.txt filename to fail")
	}

	// [P2-1] Reject mm.Size != art.ArchiveSize.
	badSizeArt := updatedArts[0]
	badSizeArt.ArchiveSize++
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", latestJSON, latestSig, sumsTxt, sumsSig, []TargetArtifact{badSizeArt}); err == nil {
		t.Fatal("expected update manifest size mismatch to fail")
	}

	// [P2-1] Reject plat.InstallerSize != art.InstallerSize.
	badInstSizeArt := updatedArts[0]
	badInstSizeArt.InstallerSize++
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", latestJSON, latestSig, sumsTxt, sumsSig, []TargetArtifact{badInstSizeArt}); err == nil {
		t.Fatal("expected installer_size mismatch to fail")
	}

	// Domain 1 tamper
	badLatest := append([]byte(nil), latestJSON...)
	badLatest[0] ^= 0x01
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", badLatest, latestSig, sumsTxt, sumsSig, updatedArts); err == nil {
		t.Fatal("expected Domain 1 tamper to fail")
	}

	// Domain 2 tamper
	badSums := append([]byte(nil), sumsTxt...)
	badSums[0] ^= 0x01
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", latestJSON, latestSig, badSums, sumsSig, updatedArts); err == nil {
		t.Fatal("expected Domain 2 tamper to fail")
	}

	// Domain 3 tamper
	var latestObj LatestManifest
	_ = json.Unmarshal(latestJSON, &latestObj)
	p := latestObj.Platforms["darwin-arm64"]
	p.InstallerSig = sumsSig
	latestObj.Platforms["darwin-arm64"] = p
	d3LatestJSON, _ := json.MarshalIndent(latestObj, "", "  ")
	d3LatestSig, _ := keys.SignLatestManifest(d3LatestJSON)
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", d3LatestJSON, d3LatestSig, sumsTxt, sumsSig, updatedArts); err == nil {
		t.Fatal("expected Domain 3 tamper to fail")
	}

	// Domain 4 tamper
	var mm MyGoManifest
	_ = json.Unmarshal(updatedArts[0].ManifestJSON, &mm)
	badD4 := updatedArts[0]
	mm4 := mm
	mm4.Signature = mm.Signature2
	badD4.ManifestJSON, _ = json.Marshal(mm4)
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", latestJSON, latestSig, sumsTxt, sumsSig, []TargetArtifact{badD4}); err == nil {
		t.Fatal("expected Domain 4 tamper to fail")
	}

	// Domain 5 tamper
	badD5 := updatedArts[0]
	mm5 := mm
	mm5.Signature2 = mm.Signature
	badD5.ManifestJSON, _ = json.Marshal(mm5)
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", latestJSON, latestSig, sumsTxt, sumsSig, []TargetArtifact{badD5}); err == nil {
		t.Fatal("expected Domain 5 tamper to fail")
	}
}
