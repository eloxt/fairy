package main

import (
	"archive/tar"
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
	"testing"
	"time"
)

func TestMacOSClientModeAndTargetValidation(t *testing.T) {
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

	// CLI rejects invalid --client and invalid targets for --client macos.
	if err := runCLI([]string{"--client", "invalid", "--dry-run"}); err == nil {
		t.Fatal("expected runCLI to reject --client invalid")
	}
	if err := runCLI([]string{"--client", "macos", "--targets", "windows-amd64", "--dry-run"}); err == nil {
		t.Fatal("expected runCLI --client macos to reject --targets windows-amd64")
	}
	if err := runCLI([]string{"--client", "desktop", "--prebuilt-app", "/tmp/Fairy.app", "--dry-run"}); err == nil {
		t.Fatal("expected runCLI --client desktop to reject --prebuilt-app")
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
		t.Fatalf("ProductBundleIdentifier = %q, want com.eloxt.fairy (must not pick FairyMacTests)", cfg.ProductBundleIdentifier)
	}
	if cfg.MarketingVersion == "" {
		t.Fatal("expected non-empty MARKETING_VERSION in repo macos/project.yml")
	}
	if cfg.CurrentProjectVersion == "" {
		t.Fatal("expected non-empty CURRENT_PROJECT_VERSION in repo macos/project.yml")
	}
	if !cfg.HasFairyMacScheme {
		t.Fatal("expected schemes.FairyMac to be detected in repo macos/project.yml")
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

	// 2. Bundle ID mismatch must fail.
	tmpRepo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpRepo, "macos"), 0o755); err != nil {
		t.Fatal(err)
	}
	badBundleYML := `name: FairyMac
settings:
  base:
    MARKETING_VERSION: "4.0.0"
targets:
  Fairy:
    settings:
      base:
        PRODUCT_NAME: Fairy
        PRODUCT_BUNDLE_IDENTIFIER: com.wrong.bundle
`
	if err := os.WriteFile(filepath.Join(tmpRepo, "macos", "project.yml"), []byte(badBundleYML), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateMacOSProjectYML(tmpRepo, "4.0.0"); err == nil || !strings.Contains(err.Error(), "PRODUCT_BUNDLE_IDENTIFIER") {
		t.Fatalf("expected bundle ID mismatch error, got: %v", err)
	}

	// 3. Missing MARKETING_VERSION must fail.
	missingVerYML := `name: FairyMac
targets:
  Fairy:
    settings:
      base:
        PRODUCT_BUNDLE_IDENTIFIER: com.eloxt.fairy
`
	if err := os.WriteFile(filepath.Join(tmpRepo, "macos", "project.yml"), []byte(missingVerYML), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateMacOSProjectYML(tmpRepo, "4.0.0"); err == nil {
		t.Fatal("expected missing MARKETING_VERSION to fail")
	}
}

func makeFakeFairyApp(t *testing.T, parentDir, bundleID, version string) string {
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
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleExecutable</key>
	<string>Fairy</string>
	<key>CFBundleIdentifier</key>
	<string>%s</string>
	<key>CFBundleName</key>
	<string>Fairy</string>
	<key>CFBundleShortVersionString</key>
	<string>%s</string>
	<key>CFBundleVersion</key>
	<string>1</string>
	<key>NSHighResolutionCapable</key>
	<true/>
	<key>CFBundleLocalizations</key>
	<array>
		<string>en</string>
		<string>zh-Hans</string>
	</array>
</dict>
</plist>
`, bundleID, version)
	if err := os.WriteFile(filepath.Join(appDir, "Contents", "Info.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	return appDir
}

func TestValidateMacAppInfoPlist(t *testing.T) {
	goodApp := makeFakeFairyApp(t, t.TempDir(), "com.eloxt.fairy", "4.0.0")
	if err := ValidateMacAppInfoPlist(goodApp, "com.eloxt.fairy", "4.0.0"); err != nil {
		t.Fatalf("expected valid Info.plist to pass: %v", err)
	}
	if err := ValidateMacAppInfoPlist(goodApp, "com.eloxt.fairy", "v4.0.0"); err != nil {
		t.Fatalf("expected leading v in expected version to normalize and pass: %v", err)
	}

	// Wrong bundle ID rejected.
	badIDApp := makeFakeFairyApp(t, t.TempDir(), "com.evil.fairy", "4.0.0")
	if err := ValidateMacAppInfoPlist(badIDApp, "com.eloxt.fairy", "4.0.0"); err == nil || !strings.Contains(err.Error(), "CFBundleIdentifier") {
		t.Fatalf("expected CFBundleIdentifier mismatch error, got: %v", err)
	}

	// Wrong version rejected.
	badVerApp := makeFakeFairyApp(t, t.TempDir(), "com.eloxt.fairy", "3.9.9")
	if err := ValidateMacAppInfoPlist(badVerApp, "com.eloxt.fairy", "4.0.0"); err == nil || !strings.Contains(err.Error(), "CFBundleShortVersionString") {
		t.Fatalf("expected CFBundleShortVersionString mismatch error, got: %v", err)
	}

	// Missing Info.plist rejected.
	emptyApp := filepath.Join(t.TempDir(), "Fairy.app")
	if err := os.MkdirAll(filepath.Join(emptyApp, "Contents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ValidateMacAppInfoPlist(emptyApp, "com.eloxt.fairy", "4.0.0"); err == nil {
		t.Fatal("expected missing Info.plist to fail")
	}
}

func TestPackAndVerifyMacAppTarGzStrictSecurity(t *testing.T) {
	// 1. Happy path: clean Fairy.app with internal framework symlink & junk files on disk -> packed cleanly & verified.
	stage := t.TempDir()
	appDir := makeFakeFairyApp(t, stage, "com.eloxt.fairy", "4.0.0")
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
	// Inject junk files on disk; PackMacAppTarGz must omit them so VerifyMacAppTarGz passes.
	_ = os.WriteFile(filepath.Join(appDir, "._Info.plist"), []byte("appledouble"), 0o644)
	_ = os.WriteFile(filepath.Join(appDir, ".DS_Store"), []byte("dsstore"), 0o644)

	tarPath := filepath.Join(t.TempDir(), "Fairy-4.0.0-darwin-arm64.tar.gz")
	if err := PackMacAppTarGz(appDir, tarPath); err != nil {
		t.Fatalf("PackMacAppTarGz valid bundle failed: %v", err)
	}
	if err := VerifyMacAppTarGz(tarPath); err != nil {
		t.Fatalf("VerifyMacAppTarGz valid archive failed: %v", err)
	}

	// 2. Malicious/corrupt archive rejection tests.
	writeCustomTarGz := func(t *testing.T, entries []tar.Header) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "bad.tar.gz")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		for _, h := range entries {
			hdr := h
			var body []byte
			if hdr.Typeflag == tar.TypeReg {
				body = []byte("x")
				hdr.Size = int64(len(body))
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
		_ = tw.Close()
		_ = gz.Close()
		_ = f.Close()
		return p
	}

	badCases := []struct {
		name    string
		entries []tar.Header
	}{
		{
			name: "appledouble_entry",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
				{Name: "Fairy.app/Contents/._Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
			},
		},
		{
			name: "multiple_top_level_dirs",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
				{Name: "ExtraDir/evil.txt", Typeflag: tar.TypeReg, Mode: 0o644},
			},
		},
		{
			name: "path_traversal",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
				{Name: "Fairy.app/../../etc/passwd", Typeflag: tar.TypeReg, Mode: 0o644},
			},
		},
		{
			name: "absolute_path",
			entries: []tar.Header{
				{Name: "/Applications/Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
			},
		},
		{
			name: "escaping_symlink",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
				{Name: "Fairy.app/Contents/escape", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "../../../etc/passwd"},
			},
		},
		{
			name: "absolute_symlink",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
				{Name: "Fairy.app/Contents/abs", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "/Applications"},
			},
		},
		{
			name: "cyclic_symlink",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
				{Name: "Fairy.app/Contents/a", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "b"},
				{Name: "Fairy.app/Contents/b", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "a"},
			},
		},
		{
			name: "setuid_bit",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644},
				{Name: "Fairy.app/Contents/MacOS/Fairy", Typeflag: tar.TypeReg, Mode: 0o4755},
			},
		},
		{
			name: "leaked_host_uname",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/Info.plist", Typeflag: tar.TypeReg, Mode: 0o644, Uname: "alice"},
			},
		},
		{
			name: "missing_info_plist",
			entries: []tar.Header{
				{Name: "Fairy.app/Contents/MacOS/Fairy", Typeflag: tar.TypeReg, Mode: 0o755},
			},
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeCustomTarGz(t, tc.entries)
			if err := VerifyMacAppTarGz(p); err == nil {
				t.Fatalf("VerifyMacAppTarGz(%s) unexpectedly succeeded", tc.name)
			}
		})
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

	// 2. Stubbed full Developer ID Xcode build -> sign -> notarize -> tar.gz -> dmg -> notarize pipeline.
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

	var calls []string
	runMacOSCmd = func(dir string, extraEnv []string, name string, args ...string) ([]byte, error) {
		calls = append(calls, fmt.Sprintf("%s %s (dir=%s env=%v)", name, strings.Join(args, " "), filepath.Base(dir), extraEnv))
		switch name {
		case "xcodegen":
			// Simulate creating FairyMac.xcodeproj inside macos/.
			if err := os.MkdirAll(filepath.Join(dir, "FairyMac.xcodeproj"), 0o755); err != nil {
				return nil, err
			}
		case "xcodebuild":
			// Find -archivePath and synthesize Products/Applications/Fairy.app.
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-archivePath" {
					prodApps := filepath.Join(args[i+1], "Products", "Applications")
					if err := os.MkdirAll(prodApps, 0o755); err != nil {
						return nil, err
					}
					makeFakeFairyApp(t, prodApps, "com.eloxt.fairy", "4.0.0")
				}
			}
		case "hdiutil":
			// Last arg is dmgPath.
			dmgPath := args[len(args)-1]
			if err := os.WriteFile(dmgPath, []byte("fake-dmg-udzo"), 0o644); err != nil {
				return nil, err
			}
		}
		return []byte("ok"), nil
	}

	keys, err := GenerateEphemeralDryRunKey()
	if err != nil {
		t.Fatal(err)
	}
	outDir := t.TempDir()
	projCfg := MacOSProjectConfig{
		MarketingVersion:        "4.0.0",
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

	// Verify generated FairyMac.xcodeproj was cleaned up so repo stays clean!
	if _, err := os.Stat(filepath.Join(tmpRepo, "macos", "FairyMac.xcodeproj")); !os.IsNotExist(err) {
		t.Fatalf("expected generated macos/FairyMac.xcodeproj to be cleaned up after build, err=%v", err)
	}

	// Verify exact command sequence including --entitlements, COPYFILE_DISABLE=1, notarytool, and stapler.
	wantSubstrings := []string{
		"xcodegen generate (dir=macos",
		"xcodebuild archive -project FairyMac.xcodeproj -scheme FairyMac",
		"codesign --force --deep --options runtime --timestamp --entitlements " + entFile + " --sign Developer ID Application: Fairy Inc (TEAM123)",
		"codesign --verify --deep --strict",
		"ditto -c -k --keepParent",
		"xcrun notarytool submit",
		"xcrun stapler staple",
		"xcrun stapler validate",
		"cp -R",
		"hdiutil create -volname Fairy",
		"codesign --force --sign Developer ID Application: Fairy Inc (TEAM123) --timestamp",
		"xcrun notarytool submit",
		"xcrun stapler staple",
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
	// Set up an isolated temp repository matching VERSION == macos/project.yml == CHANGELOG.md == 4.0.0.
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

	// Write a temporary Ed25519 private key file so we can externally cross-verify all 5 domains.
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

	// Prepare prebuilt Fairy.app bundles for arm64 and amd64.
	armApp := makeFakeFairyApp(t, t.TempDir(), "com.eloxt.fairy", "4.0.0")
	amdApp := makeFakeFairyApp(t, t.TempDir(), "com.eloxt.fairy", "4.0.0")

	// Stub isDarwinHost=false so DMG uses deterministic dry-run payload without needing hdiutil.
	origDarwin := isDarwinHost
	isDarwinHost = func() bool { return false }
	defer func() { isDarwinHost = origDarwin }()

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

	// Read all emitted files and verify exact byte-level compatibility with Ed25519Verifier.swift
	// AND both legacy MyGo (MyGoManifest) and FairyMac (LatestManifest / TargetUpdateManifest).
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

	// Validate latest.json contract (MyGo + FairyMac).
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

		// Verify tar.gz archive structure + Domains 4 & 5 against update-<target>.json.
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

		// Domain 5: "mygo-update-file-2\napp com.eloxt.fairy\nkind archive\ntarget <t>\nversion 4.0.0\nfrom \nsha256 <hex>\n"
		domain5Payload := []byte(fmt.Sprintf("mygo-update-file-2\napp com.eloxt.fairy\nkind archive\ntarget %s\nversion 4.0.0\nfrom \nsha256 %s\n", target, strings.ToLower(archHex)))
		sig2Bytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(mm.Signature2))
		if err != nil || !ed25519.Verify(keys.Public, domain5Payload, sig2Bytes) {
			t.Fatalf("Domain 5 (V2 signature2 for %s) failed Ed25519Verifier.swift check", target)
		}

		// Cross-domain isolation check: signature2 must not verify Domain 4 digest and vice versa.
		if ed25519.Verify(keys.Public, archDigest, sig2Bytes) {
			t.Fatalf("Domain 5 signature2 must not verify Domain 4 payload for %s", target)
		}
		if ed25519.Verify(keys.Public, domain5Payload, sig1Bytes) {
			t.Fatalf("Domain 4 signature must not verify Domain 5 payload for %s", target)
		}
	}

	// Verify exact byte parity between signing.go constants and Ed25519Verifier.swift source in repo.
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

func TestMacOSQiniuPublishOrderPreserved(t *testing.T) {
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
		ProductName:             "Fairy",
		ProductBundleIdentifier: "com.eloxt.fairy",
	}

	var mu sync.Mutex
	var uploads []string
	objects := make(map[string][]byte)
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/upload":
			_ = r.ParseMultipartForm(10 << 20)
			key := r.FormValue("key")
			f, _, _ := r.FormFile("file")
			data, _ := io.ReadAll(f)
			_ = f.Close()
			mu.Lock()
			uploads = append(uploads, key)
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
	if err := PublishToQiniu(context.Background(), cfg, "4.0.0", "stable", updatedArts, latestJSON, latestSig, sumsTxt, sumsSig, keys.Public); err != nil {
		t.Fatalf("PublishToQiniu macos: %v", err)
	}

	// Verify immutable v4.0.0/* precede mutable stable/* and stable/latest.json.sig is strictly LAST.
	mu.Lock()
	defer mu.Unlock()
	var mutableKeys []string
	seenMutable := false
	for _, k := range uploads {
		if strings.HasPrefix(k, "fairy/releases/stable/") {
			seenMutable = true
			mutableKeys = append(mutableKeys, k)
		} else if seenMutable {
			t.Fatalf("immutable key %q uploaded AFTER mutable channel pointer", k)
		}
	}
	wantMutable := []string{
		"fairy/releases/stable/update-darwin-arm64.json",
		"fairy/releases/stable/update-darwin-amd64.json",
		"fairy/releases/stable/latest.json",
		"fairy/releases/stable/latest.json.sig",
	}
	if strings.Join(mutableKeys, ",") != strings.Join(wantMutable, ",") {
		t.Fatalf("mutable upload order = %v, want %v", mutableKeys, wantMutable)
	}
}

func TestVerifyAllFiveDomainsRejectsTamperingInEveryDomain(t *testing.T) {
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
		ProductName:             "Fairy",
		ProductBundleIdentifier: "com.eloxt.fairy",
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

	// Domain 3 tamper (flip installer_sig inside latest.json and re-sign latest.json so only Domain 3 fails)
	var latestObj LatestManifest
	_ = json.Unmarshal(latestJSON, &latestObj)
	p := latestObj.Platforms["darwin-arm64"]
	p.InstallerSig = sumsSig // wrong domain signature
	latestObj.Platforms["darwin-arm64"] = p
	d3LatestJSON, _ := json.MarshalIndent(latestObj, "", "  ")
	d3LatestSig, _ := keys.SignLatestManifest(d3LatestJSON)
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", d3LatestJSON, d3LatestSig, sumsTxt, sumsSig, updatedArts); err == nil {
		t.Fatal("expected Domain 3 tamper to fail")
	}

	// Domain 4 tamper (swap V1 signature)
	var mm MyGoManifest
	_ = json.Unmarshal(updatedArts[0].ManifestJSON, &mm)
	badD4 := updatedArts[0]
	mm4 := mm
	mm4.Signature = mm.Signature2 // cross-domain swap
	badD4.ManifestJSON, _ = json.Marshal(mm4)
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", latestJSON, latestSig, sumsTxt, sumsSig, []TargetArtifact{badD4}); err == nil {
		t.Fatal("expected Domain 4 tamper to fail")
	}

	// Domain 5 tamper (swap V2 signature2)
	badD5 := updatedArts[0]
	mm5 := mm
	mm5.Signature2 = mm.Signature // cross-domain swap
	badD5.ManifestJSON, _ = json.Marshal(mm5)
	if err := VerifyAllFiveDomains(keys.Public, "4.0.0", latestJSON, latestSig, sumsTxt, sumsSig, []TargetArtifact{badD5}); err == nil {
		t.Fatal("expected Domain 5 tamper to fail")
	}
}
