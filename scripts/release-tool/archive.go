package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"debug/pe"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
)

// MyGoManifest matches github.com/egoist/mygo/internal/update.Manifest JSON schema exactly.
type MyGoManifest struct {
	Version    string            `json:"version"`
	Notes      string            `json:"notes,omitempty"`
	Date       string            `json:"date,omitempty"`
	URL        string            `json:"url"`
	Size       int64             `json:"size"`
	Signature  string            `json:"signature"`
	Signature2 string            `json:"signature2,omitempty"`
	Deltas     []MyGoDelta       `json:"deltas,omitempty"`
	Previous   []MyGoArchiveHist `json:"previous,omitempty"`
}

type MyGoDelta struct {
	From       string `json:"from"`
	URL        string `json:"url"`
	Size       int64  `json:"size"`
	Signature  string `json:"signature"`
	Signature2 string `json:"signature2,omitempty"`
}

type MyGoArchiveHist struct {
	Version    string `json:"version"`
	URL        string `json:"url"`
	Size       int64  `json:"size"`
	Signature  string `json:"signature"`
	Signature2 string `json:"signature2,omitempty"`
}

// LatestManifest matches desktop/updater.go LatestManifest JSON schema exactly.
type LatestManifest struct {
	SchemaVersion       int                            `json:"schema_version"`
	Channel             string                         `json:"channel"`
	Version             string                         `json:"version"`
	MinSupportedVersion string                         `json:"min_supported_version,omitempty"`
	ReleasedAt          string                         `json:"released_at,omitempty"`
	ReleaseNotes        []string                       `json:"release_notes,omitempty"`
	DownloadPageURL     string                         `json:"download_page_url,omitempty"`
	Platforms           map[string]LatestPlatformEntry `json:"platforms"`
}

type LatestPlatformEntry struct {
	MyGoManifestURL string `json:"mygo_manifest_url"`
	InstallerURL    string `json:"installer_url,omitempty"`
	InstallerSize   int64  `json:"installer_size,omitempty"`
	InstallerSHA256 string `json:"installer_sha256,omitempty"`
	InstallerSig    string `json:"installer_sig,omitempty"`
}

// TargetArtifact describes the built & signed files for one target platform.
type TargetArtifact struct {
	Target        string
	ArchiveName   string
	ArchivePath   string
	ArchiveSHA256 string
	ArchiveSize   int64
	ArchiveSig1   string
	ArchiveSig2   string

	InstallerName   string
	InstallerPath   string
	InstallerSHA256 string
	InstallerSize   int64
	InstallerSig    string

	ManifestName string
	ManifestPath string
	ManifestJSON []byte
}

// Command runner hooks (overridable in unit tests to assert exact execution order).
var (
	runExternalCmd = func(name string, args ...string) ([]byte, error) {
		return exec.Command(name, args...).CombinedOutput()
	}
	isDarwinHost = func() bool {
		return runtime.GOOS == "darwin"
	}
)

func shouldSkipArchiveEntry(name string) bool {
	if name == ".DS_Store" || strings.HasPrefix(name, "._") || name == ".git" || name == ".env" || strings.HasPrefix(name, ".env.") {
		return true
	}
	return false
}

// WriteTarGzArchive writes relative entries from baseDir into destPath as a gzip-compressed tar archive
// with clean relative paths (zero host absolute paths, zero host usernames).
func WriteTarGzArchive(destPath, baseDir string, entries []string, executables ...string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	f, err := os.Create(destPath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewWriterLevel(f, gzip.BestCompression)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)

	for _, entry := range entries {
		root := filepath.Join(baseDir, entry)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			base := d.Name()
			if shouldSkipArchiveEntry(base) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(baseDir, p)
			if err != nil {
				return err
			}
			relSlash := path.Clean(filepath.ToSlash(rel))
			if strings.HasPrefix(relSlash, "..") || strings.HasPrefix(relSlash, "/") {
				return fmt.Errorf("unsafe archive path %q", relSlash)
			}

			link := ""
			if info.Mode()&fs.ModeSymlink != 0 {
				if link, err = os.Readlink(p); err != nil {
					return err
				}
			}
			hdr, err := tar.FileInfoHeader(info, link)
			if err != nil {
				return err
			}
			hdr.Name = relSlash
			// Scrub host UID/GID/Uname/Gname so zero host usernames ever enter uploaded artifacts.
			hdr.Uid = 0
			hdr.Gid = 0
			hdr.Uname = ""
			hdr.Gname = ""
			switch {
			case d.IsDir():
				hdr.Mode = 0o755
			case info.Mode()&fs.ModeSymlink != 0:
				hdr.Mode &= 0o777
			default:
				if slices.Contains(executables, relSlash) {
					hdr.Mode = 0o755
				} else if hdr.Mode&0o111 != 0 {
					hdr.Mode = 0o755
				} else {
					hdr.Mode = 0o644
				}
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if d.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
				return nil
			}
			src, err := os.Open(p)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(tw, src)
			_ = src.Close()
			return copyErr
		})
		if err != nil {
			_ = tw.Close()
			_ = gz.Close()
			return err
		}
	}
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		return err
	}
	return gz.Close()
}

// ValidateSigningPolicy enforces fail-closed Apple notarization when a real Developer ID is specified.
func ValidateSigningPolicy(signIdentity, notaryProfile string) error {
	id := strings.TrimSpace(signIdentity)
	if id == "" || id == "-" {
		return nil
	}
	if strings.TrimSpace(notaryProfile) == "" {
		return fmt.Errorf("signing with Developer ID %q requires APPLE_NOTARY_PROFILE to be set (fail-closed)", id)
	}
	return nil
}

// BuildDesktopLDFlags produces the complete release ldflags injecting buildinfo + mygo production flags.
func BuildDesktopLDFlags(version, commitSHA, buildTime, baseURL, channel, pubKey, target string, isWindows bool) string {
	feedURL := ""
	if baseURL != "" && channel != "" {
		feedURL = strings.TrimRight(baseURL, "/") + "/" + channel + "/update-" + target + ".json"
	}
	parts := []string{"-s", "-w"}
	if isWindows {
		parts = append(parts, "-H=windowsgui")
	}
	inject := func(sym, val string) {
		if val == "" {
			return
		}
		parts = append(parts, fmt.Sprintf("-X '%s=%s'", sym, val))
	}
	inject("github.com/eloxt/fairy/desktop/buildinfo.Version", version)
	inject("github.com/eloxt/fairy/desktop/buildinfo.CommitSHA", commitSHA)
	inject("github.com/eloxt/fairy/desktop/buildinfo.BuildTime", buildTime)
	inject("github.com/eloxt/fairy/desktop/buildinfo.UpdateFeedBaseURL", baseURL)
	inject("github.com/eloxt/fairy/desktop/buildinfo.UpdateChannel", channel)
	inject("github.com/eloxt/fairy/desktop/buildinfo.UpdateEd25519PubKey", pubKey)
	inject("github.com/egoist/mygo.production", "1")
	inject("github.com/egoist/mygo.packageName", "Fairy")
	inject("github.com/egoist/mygo.packageVersion", version)
	inject("github.com/egoist/mygo.packageIdentifier", fairyAppIdentifier)
	inject("github.com/egoist/mygo.packageUpdateTarget", target)
	if feedURL != "" {
		inject("github.com/egoist/mygo.packageUpdateFeed", feedURL)
	}
	if pubKey != "" {
		inject("github.com/egoist/mygo.packageUpdateKey", pubKey)
	}
	return strings.Join(parts, " ")
}

// GenerateWindowsNSISScript produces the per-user NSIS installer script targeting %LOCALAPPDATA%\Programs\Fairy
// (zero admin UAC prompt, aligned with mygo auto-updater writable install directory) with Scheme A icon.ico wired
// into the installer, uninstaller, and Start Menu shortcut.
func GenerateWindowsNSISScript(version, arch, exeFilename, outInstallerFilename string) string {
	return fmt.Sprintf(`Unicode true
RequestExecutionLevel user
Name "Fairy %s"
OutFile "%s"
Icon "icon.ico"
UninstallIcon "icon.ico"
InstallDir "$LOCALAPPDATA\Programs\Fairy"
InstallDirRegKey HKCU "Software\Fairy" "InstallDir"

Page directory
Page instfiles

Section "Fairy"
  SetOutPath "$INSTDIR"
  File "%s"
  File "icon.ico"
  WriteRegStr HKCU "Software\Fairy" "InstallDir" "$INSTDIR"
  WriteRegStr HKCU "Software\Fairy" "Version" "%s"
  WriteRegStr HKCU "Software\Fairy" "Arch" "%s"
  CreateDirectory "$SMPROGRAMS\Fairy"
  CreateShortcut "$SMPROGRAMS\Fairy\Fairy.lnk" "$INSTDIR\%s" "" "$INSTDIR\%s" 0
  WriteUninstaller "$INSTDIR\Uninstall.exe"
SectionEnd

Section "Uninstall"
  Delete "$INSTDIR\%s"
  Delete "$INSTDIR\icon.ico"
  Delete "$INSTDIR\Uninstall.exe"
  Delete "$SMPROGRAMS\Fairy\Fairy.lnk"
  RMDir "$SMPROGRAMS\Fairy"
  RMDir "$INSTDIR"
  DeleteRegKey HKCU "Software\Fairy"
SectionEnd
`, version, outInstallerFilename, exeFilename, version, arch, exeFilename, exeFilename, exeFilename)
}

// BuildTargetArtifacts compiles and packages one target (darwin-arm64, darwin-amd64, windows-amd64, windows-arm64).
func BuildTargetArtifacts(
	repoRoot, outDir, target, version, commitSHA, buildTime, baseURL, channel, signIdentity, notaryProfile string,
	keys ReleaseKeyPair,
	dryRun, skipBuild bool,
) (TargetArtifact, error) {
	goos, goarch, ok := strings.Cut(target, "-")
	if !ok || (goos != "darwin" && goos != "windows") || (goarch != "arm64" && goarch != "amd64") {
		return TargetArtifact{}, fmt.Errorf("unsupported target %q", target)
	}
	if goos == "darwin" {
		if err := ValidateSigningPolicy(signIdentity, notaryProfile); err != nil {
			return TargetArtifact{}, err
		}
	}

	stageDir := filepath.Join(outDir, "stage", target)
	_ = os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return TargetArtifact{}, err
	}

	archiveName := fmt.Sprintf("Fairy-%s-%s.tar.gz", version, target)
	archivePath := filepath.Join(outDir, archiveName)
	var installerName, installerPath string

	tags := "mygo_updates"
	isWin := goos == "windows"
	if isWin {
		tags = "mygo_updates,mygo_nowebview"
	}
	ldflags := BuildDesktopLDFlags(version, commitSHA, buildTime, baseURL, channel, keys.PubB64, target, isWin)

	if isWin {
		exeName := "Fairy.exe"
		exePath := filepath.Join(stageDir, exeName)
		if skipBuild {
			if err := os.WriteFile(exePath, []byte("dry-run-windows-exe-"+target+"-"+version), 0o755); err != nil {
				return TargetArtifact{}, err
			}
		} else {
			restoreSyso, err := syncWindowsSysoForBuild(repoRoot, goarch, version)
			if err != nil {
				return TargetArtifact{}, fmt.Errorf("sync windows .syso %s: %w", target, err)
			}
			defer func() { _ = restoreSyso() }()
			if err := runGoBuild(repoRoot, goos, goarch, tags, ldflags, exePath); err != nil {
				return TargetArtifact{}, err
			}
			if err := restoreSyso(); err != nil {
				return TargetArtifact{}, fmt.Errorf("restore windows .syso %s: %w", target, err)
			}
			if err := verifyWindowsPEHasRsrc(exePath); err != nil {
				return TargetArtifact{}, fmt.Errorf("verify windows icon resources %s: %w", target, err)
			}
		}
		if icoBytes, icoErr := os.ReadFile(filepath.Join(repoRoot, "desktop", "assets", "icon.ico")); icoErr == nil && len(icoBytes) > 0 {
			if err := os.WriteFile(filepath.Join(stageDir, "icon.ico"), icoBytes, 0o644); err != nil {
				return TargetArtifact{}, fmt.Errorf("stage icon.ico: %w", err)
			}
		} else if !skipBuild {
			return TargetArtifact{}, fmt.Errorf("missing desktop/assets/icon.ico for Windows packaging: %w", icoErr)
		}
		if err := WriteTarGzArchive(archivePath, stageDir, []string{exeName}, exeName); err != nil {
			return TargetArtifact{}, fmt.Errorf("pack %s: %w", archiveName, err)
		}

		// Generate NSIS installer script targeting %LOCALAPPDATA%\Programs\Fairy.
		installerCandidate := fmt.Sprintf("Fairy-%s-%s-setup.exe", version, target)
		nsiPath := filepath.Join(stageDir, "fairy-"+target+".nsi")
		nsiBody := GenerateWindowsNSISScript(version, goarch, exeName, filepath.Join(outDir, installerCandidate))
		if err := os.WriteFile(nsiPath, []byte(nsiBody), 0o644); err != nil {
			return TargetArtifact{}, err
		}
		if makensis, err := exec.LookPath("makensis"); err == nil && !skipBuild {
			cmd := exec.Command(makensis, nsiPath)
			cmd.Dir = stageDir
			if out, runErr := cmd.CombinedOutput(); runErr != nil {
				return TargetArtifact{}, fmt.Errorf("makensis %s failed: %w\n%s", target, runErr, string(out))
			}
			installerName = installerCandidate
			installerPath = filepath.Join(outDir, installerCandidate)
		} else if !dryRun && !skipBuild {
			// In real publish mode without makensis on macOS host, still produce a valid tar.gz auto-update archive;
			// skip installer_url unless makensis produced the setup exe.
			fmt.Fprintf(os.Stderr, "[release-tool] note: makensis not installed; skipping %s (auto-update tar.gz ready)\n", installerCandidate)
		}
	} else {
		// macOS .app bundle + optional codesign/notarization + .dmg
		appName := "Fairy.app"
		appDir := filepath.Join(stageDir, appName)
		macOSDir := filepath.Join(appDir, "Contents", "MacOS")
		resDir := filepath.Join(appDir, "Contents", "Resources")
		if err := os.MkdirAll(macOSDir, 0o755); err != nil {
			return TargetArtifact{}, err
		}
		if err := os.MkdirAll(resDir, 0o755); err != nil {
			return TargetArtifact{}, err
		}
		binPath := filepath.Join(macOSDir, "Fairy")
		if skipBuild {
			if err := os.WriteFile(binPath, []byte("dry-run-darwin-bin-"+target+"-"+version), 0o755); err != nil {
				return TargetArtifact{}, err
			}
		} else {
			if err := runGoBuild(repoRoot, goos, goarch, tags, ldflags, binPath); err != nil {
				return TargetArtifact{}, err
			}
		}
		plist := renderMacInfoPlist(version)
		if err := os.WriteFile(filepath.Join(appDir, "Contents", "Info.plist"), []byte(plist), 0o644); err != nil {
			return TargetArtifact{}, err
		}

		// Populate macOS app icon from desktop/assets/icon.png (lossless 1024px -> AppIcon.icns).
		if err := populateMacAppIconChecked(repoRoot, resDir); err != nil && !skipBuild {
			return TargetArtifact{}, fmt.Errorf("populate macOS AppIcon.icns: %w", err)
		}

		if isDarwinHost() && !skipBuild {
			if err := codesignMacApp(appDir, signIdentity, notaryProfile); err != nil {
				return TargetArtifact{}, err
			}
		}

		if err := WriteTarGzArchive(archivePath, stageDir, []string{appName}, "Fairy.app/Contents/MacOS/Fairy"); err != nil {
			return TargetArtifact{}, fmt.Errorf("pack %s: %w", archiveName, err)
		}

		dmgName := fmt.Sprintf("Fairy-%s-%s.dmg", version, target)
		dmgPath := filepath.Join(outDir, dmgName)
		if isDarwinHost() && !skipBuild {
			if err := buildMacDMG(appDir, dmgPath, signIdentity, notaryProfile); err != nil {
				return TargetArtifact{}, err
			}
			installerName = dmgName
			installerPath = dmgPath
		} else if skipBuild {
			if err := os.WriteFile(dmgPath, []byte("dry-run-dmg-"+target+"-"+version), 0o644); err != nil {
				return TargetArtifact{}, err
			}
			installerName = dmgName
			installerPath = dmgPath
		}
	}

	digest, shaHex, size, err := FileSHA256(archivePath)
	if err != nil {
		return TargetArtifact{}, err
	}
	sig1, sig2, err := keys.SignMyGoArtifact("archive", target, version, "", digest)
	if err != nil {
		return TargetArtifact{}, err
	}

	art := TargetArtifact{
		Target:        target,
		ArchiveName:   archiveName,
		ArchivePath:   archivePath,
		ArchiveSHA256: shaHex,
		ArchiveSize:   size,
		ArchiveSig1:   sig1,
		ArchiveSig2:   sig2,
		ManifestName:  "update-" + target + ".json",
	}

	if installerPath != "" {
		_, instHex, instSize, err := FileSHA256(installerPath)
		if err != nil {
			return TargetArtifact{}, err
		}
		instSig, err := keys.SignInstaller(target, version, instHex)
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

func runGoBuild(repoRoot, goos, goarch, tags, ldflags, outPath string) error {
	cmd := exec.Command("go", "build", "-trimpath", "-tags", tags, "-ldflags", ldflags, "-o", outPath, "./desktop")
	cmd.Dir = repoRoot
	env := make([]string, 0, len(os.Environ())+4)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GOWORK=") {
			continue
		}
		env = append(env, kv)
	}
	if goWorkPath := filepath.Join(repoRoot, "go.work"); func() bool { _, err := os.Stat(goWorkPath); return err == nil }() {
		env = append(env, "GOWORK="+goWorkPath)
	}
	cmd.Env = append(env,
		"CGO_ENABLED=0",
		"GOOS="+goos,
		"GOARCH="+goarch,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("go build %s-%s failed: %w\n%s", goos, goarch, err, string(out))
	}
	return nil
}

func renderMacInfoPlist(version string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleDevelopmentRegion</key>
	<string>zh_CN</string>
	<key>CFBundleExecutable</key>
	<string>Fairy</string>
	<key>CFBundleIconFile</key>
	<string>AppIcon</string>
	<key>CFBundleIdentifier</key>
	<string>%s</string>
	<key>CFBundleInfoDictionaryVersion</key>
	<string>6.0</string>
	<key>CFBundleName</key>
	<string>Fairy</string>
	<key>CFBundleDisplayName</key>
	<string>Fairy</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleShortVersionString</key>
	<string>%s</string>
	<key>CFBundleVersion</key>
	<string>%s</string>
	<key>LSMinimumSystemVersion</key>
	<string>13.0</string>
	<key>NSHighResolutionCapable</key>
	<true/>
	<key>NSHumanReadableCopyright</key>
	<string>Copyright © 2026 Fairy</string>
	<key>NSUserNotificationAlertStyle</key>
	<string>alert</string>
	<key>NSAppleEventsUsageDescription</key>
	<string>Fairy 需要读取当前应用的窗口信息，以便在瞬时悬浮问中提供上下文帮助。</string>
	<key>NSScreenCaptureUsageDescription</key>
	<string>Fairy 仅在你明确触发本机截屏或悬浮问附带当前屏幕时截取画面，用于回答你的问题。</string>
</dict>
</plist>
`, fairyAppIdentifier, version, version)
}

func populateMacAppIcon(repoRoot, resDir string) {
	_ = populateMacAppIconChecked(repoRoot, resDir)
}

func populateMacAppIconChecked(repoRoot, resDir string) error {
	pngSrc := filepath.Join(repoRoot, "desktop", "assets", "icon.png")
	icnsDst := filepath.Join(resDir, "AppIcon.icns")
	data, err := os.ReadFile(pngSrc)
	if err != nil {
		iconSrc := filepath.Join(repoRoot, "desktop", "icon.icns")
		if prebuilt, preErr := os.ReadFile(iconSrc); preErr == nil && bytes.HasPrefix(prebuilt, []byte("icns")) {
			return os.WriteFile(icnsDst, prebuilt, 0o644)
		}
		return fmt.Errorf("read %s: %w", pngSrc, err)
	}
	if err := os.WriteFile(filepath.Join(resDir, "AppIcon.png"), data, 0o644); err != nil {
		return fmt.Errorf("write AppIcon.png: %w", err)
	}
	if isDarwinHost() {
		if _, err1 := exec.LookPath("sips"); err1 == nil {
			if _, err2 := exec.LookPath("iconutil"); err2 == nil {
				tmpDir, err := os.MkdirTemp("", "fairy-iconset-*")
				if err != nil {
					return err
				}
				defer os.RemoveAll(tmpDir)
				iconsetDir := filepath.Join(tmpDir, "AppIcon.iconset")
				if err := os.MkdirAll(iconsetDir, 0o755); err != nil {
					return err
				}
				for _, sz := range []int{16, 32, 128, 256, 512} {
					szStr := fmt.Sprintf("%d", sz)
					sz2Str := fmt.Sprintf("%d", sz*2)
					if out, err := runExternalCmd("sips", "-z", szStr, szStr, pngSrc, "--out", filepath.Join(iconsetDir, fmt.Sprintf("icon_%dx%d.png", sz, sz))); err != nil {
						return fmt.Errorf("sips %dx%d failed: %w\n%s", sz, sz, err, string(out))
					}
					if out, err := runExternalCmd("sips", "-z", sz2Str, sz2Str, pngSrc, "--out", filepath.Join(iconsetDir, fmt.Sprintf("icon_%dx%d@2x.png", sz, sz))); err != nil {
						return fmt.Errorf("sips %dx%d@2x failed: %w\n%s", sz, sz, err, string(out))
					}
				}
				if out, err := runExternalCmd("iconutil", "-c", "icns", iconsetDir, "-o", icnsDst); err != nil {
					return fmt.Errorf("iconutil failed: %w\n%s", err, string(out))
				}
				icnsBytes, err := os.ReadFile(icnsDst)
				if err != nil || !bytes.HasPrefix(icnsBytes, []byte("icns")) {
					return fmt.Errorf("generated AppIcon.icns is invalid (missing icns magic)")
				}
				return nil
			}
		}
	}
	// Pure-Go .icns fallback for non-macOS CI hosts (real Apple ICNS container with PNG chunks).
	icnsBytes, err := pngToICNS(data)
	if err != nil {
		return fmt.Errorf("pure-Go pngToICNS failed: %w", err)
	}
	return os.WriteFile(icnsDst, icnsBytes, 0o644)
}

func verifyWindowsPEHasRsrc(exePath string) error {
	f, err := pe.Open(exePath)
	if err != nil {
		return fmt.Errorf("open PE %s: %w", exePath, err)
	}
	defer f.Close()
	sec := f.Section(".rsrc")
	if sec == nil || sec.Size == 0 {
		return fmt.Errorf("PE %s missing non-empty .rsrc section (Windows icon resources not embedded)", exePath)
	}
	return nil
}

// pngToICNS assembles a valid Apple .icns container with PNG payloads
// (matching github.com/egoist/mygo/cmd/mygo/icon.go).
func pngToICNS(src []byte) ([]byte, error) {
	img, err := png.Decode(bytes.NewReader(src))
	if err != nil {
		return nil, err
	}
	entries := []struct {
		kind string
		size int
	}{
		{"ic11", 32}, {"ic12", 64}, {"ic07", 128}, {"ic13", 256}, {"ic08", 256},
		{"ic14", 512}, {"ic09", 512}, {"ic10", 1024},
	}
	var body bytes.Buffer
	for _, e := range entries {
		var p bytes.Buffer
		if err := png.Encode(&p, resizeIconSquare(img, e.size)); err != nil {
			return nil, err
		}
		body.WriteString(e.kind)
		_ = binary.Write(&body, binary.BigEndian, uint32(p.Len()+8))
		body.Write(p.Bytes())
	}
	var out bytes.Buffer
	out.WriteString("icns")
	_ = binary.Write(&out, binary.BigEndian, uint32(body.Len()+8))
	out.Write(body.Bytes())
	return out.Bytes(), nil
}

func resizeIconSquare(img image.Image, size int) *image.NRGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, size, size))
	if w == 0 || h == 0 {
		return dst
	}
	sx, sy := float64(w)/float64(size), float64(h)/float64(size)
	at := func(x, y int) (float64, float64, float64, float64) {
		cx := min(max(x, 0), w-1)
		cy := min(max(y, 0), h-1)
		c := color.NRGBAModel.Convert(img.At(b.Min.X+cx, b.Min.Y+cy)).(color.NRGBA)
		a := float64(c.A)
		return float64(c.R) * a, float64(c.G) * a, float64(c.B) * a, a
	}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var r, g, bl, a, n float64
			if sx >= 1 {
				x0, x1 := int(float64(x)*sx), max(int(float64(x+1)*sx), int(float64(x)*sx)+1)
				y0, y1 := int(float64(y)*sy), max(int(float64(y+1)*sy), int(float64(y)*sy)+1)
				for yy := y0; yy < y1; yy++ {
					for xx := x0; xx < x1; xx++ {
						cr, cg, cb, ca := at(xx, yy)
						r, g, bl, a, n = r+cr, g+cg, bl+cb, a+ca, n+1
					}
				}
			} else {
				fx, fy := (float64(x)+0.5)*sx-0.5, (float64(y)+0.5)*sy-0.5
				x0, y0 := int(math.Floor(fx)), int(math.Floor(fy))
				dx, dy := fx-float64(x0), fy-float64(y0)
				for _, pt := range [4]struct {
					x, y int
					wt   float64
				}{{x0, y0, (1 - dx) * (1 - dy)}, {x0 + 1, y0, dx * (1 - dy)}, {x0, y0 + 1, (1 - dx) * dy}, {x0 + 1, y0 + 1, dx * dy}} {
					cr, cg, cb, ca := at(pt.x, pt.y)
					r, g, bl, a, n = r+cr*pt.wt, g+cg*pt.wt, bl+cb*pt.wt, a+ca*pt.wt, n+pt.wt
				}
			}
			if a == 0 {
				continue
			}
			dst.SetNRGBA(x, y, color.NRGBA{
				R: uint8(r/a + 0.5),
				G: uint8(g/a + 0.5),
				B: uint8(bl/a + 0.5),
				A: uint8(a/n + 0.5),
			})
		}
	}
	return dst
}

func codesignMacApp(appDir, signIdentity, notaryProfile string) error {
	id := strings.TrimSpace(signIdentity)
	if id == "" {
		id = "-"
	}
	args := []string{"--force", "--deep", "--sign", id}
	if id != "-" {
		args = append(args, "--options", "runtime", "--timestamp")
	}
	args = append(args, appDir)
	if out, err := runExternalCmd("codesign", args...); err != nil {
		return fmt.Errorf("codesign app failed: %w\n%s", err, string(out))
	}
	if out, err := runExternalCmd("codesign", "--verify", "--deep", "--strict", appDir); err != nil {
		return fmt.Errorf("codesign verify failed: %w\n%s", err, string(out))
	}
	// In Developer ID mode, notarize and staple Fairy.app BEFORE packing .tar.gz / .dmg
	// so auto-update .tar.gz archives carry a notarized + stapled .app bundle.
	if id != "-" {
		notaryZip := filepath.Join(filepath.Dir(appDir), "Fairy-notary.zip")
		_ = os.Remove(notaryZip)
		defer os.Remove(notaryZip)

		if out, err := runExternalCmd("ditto", "-c", "-k", "--keepParent", appDir, notaryZip); err != nil {
			return fmt.Errorf("ditto zip for notarization failed: %w\n%s", err, string(out))
		}
		if out, err := runExternalCmd("xcrun", "notarytool", "submit", notaryZip, "--keychain-profile", notaryProfile, "--wait"); err != nil {
			return fmt.Errorf("notarytool submit app failed: %w\n%s", err, string(out))
		}
		if out, err := runExternalCmd("xcrun", "stapler", "staple", appDir); err != nil {
			return fmt.Errorf("stapler staple app failed: %w\n%s", err, string(out))
		}
		if out, err := runExternalCmd("xcrun", "stapler", "validate", appDir); err != nil {
			return fmt.Errorf("stapler validate app failed: %w\n%s", err, string(out))
		}
	}
	return nil
}

func buildMacDMG(appDir, dmgPath, signIdentity, notaryProfile string) error {
	_ = os.Remove(dmgPath)
	dmgStage := dmgPath + ".stage"
	_ = os.RemoveAll(dmgStage)
	if err := os.MkdirAll(dmgStage, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(dmgStage)

	if out, err := runExternalCmd("cp", "-R", appDir, filepath.Join(dmgStage, "Fairy.app")); err != nil {
		return fmt.Errorf("stage dmg app failed: %w\n%s", err, string(out))
	}
	_ = os.Symlink("/Applications", filepath.Join(dmgStage, "Applications"))

	if out, err := runExternalCmd("hdiutil", "create", "-volname", "Fairy", "-srcfolder", dmgStage, "-ov", "-format", "UDZO", dmgPath); err != nil {
		return fmt.Errorf("hdiutil create dmg failed: %w\n%s", err, string(out))
	}

	id := strings.TrimSpace(signIdentity)
	if id != "" && id != "-" {
		if out, err := runExternalCmd("codesign", "--force", "--sign", id, "--timestamp", dmgPath); err != nil {
			return fmt.Errorf("codesign dmg failed: %w\n%s", err, string(out))
		}
		if out, err := runExternalCmd("xcrun", "notarytool", "submit", dmgPath, "--keychain-profile", notaryProfile, "--wait"); err != nil {
			return fmt.Errorf("notarytool submit dmg failed: %w\n%s", err, string(out))
		}
		if out, err := runExternalCmd("xcrun", "stapler", "staple", dmgPath); err != nil {
			return fmt.Errorf("stapler staple dmg failed: %w\n%s", err, string(out))
		}
	}
	return nil
}

// GenerateReleaseManifests produces update-<target>.json for every target, SHA256SUMS.txt(.sig),
// and latest.json(.sig) with 100% single-source notes from CHANGELOG.md.
func GenerateReleaseManifests(
	outDir, baseURL, channel, version, minSupported, downloadPageURL string,
	changelog ExtractedChangelog,
	artifacts []TargetArtifact,
	keys ReleaseKeyPair,
	now time.Time,
) (latestJSON []byte, latestSig string, sumsTxt []byte, sumsSig string, updatedArtifacts []TargetArtifact, err error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil, "", nil, "", nil, errors.New("empty release base URL")
	}
	versionPrefix := baseURL + "/v" + version
	channelPrefix := baseURL + "/" + channel
	releasedAt := now.Format(time.RFC3339)

	platforms := make(map[string]LatestPlatformEntry, len(artifacts))
	updatedArtifacts = make([]TargetArtifact, len(artifacts))
	checksumRows := make(map[string]string)

	for i, art := range artifacts {
		archiveURL := versionPrefix + "/" + art.ArchiveName
		m := MyGoManifest{
			Version:    version,
			Notes:      changelog.Markdown,
			Date:       releasedAt,
			URL:        archiveURL,
			Size:       art.ArchiveSize,
			Signature:  art.ArchiveSig1,
			Signature2: art.ArchiveSig2,
		}
		rawM, mErr := json.MarshalIndent(m, "", "  ")
		if mErr != nil {
			return nil, "", nil, "", nil, mErr
		}
		rawM = append(rawM, '\n')
		manifestPath := filepath.Join(outDir, art.ManifestName)
		if err := os.WriteFile(manifestPath, rawM, 0o644); err != nil {
			return nil, "", nil, "", nil, err
		}
		art.ManifestPath = manifestPath
		art.ManifestJSON = rawM
		updatedArtifacts[i] = art

		checksumRows[art.ArchiveName] = art.ArchiveSHA256
		platEntry := LatestPlatformEntry{
			MyGoManifestURL: channelPrefix + "/" + art.ManifestName,
		}
		if art.InstallerName != "" && art.InstallerSHA256 != "" && art.InstallerSig != "" {
			platEntry.InstallerURL = versionPrefix + "/" + art.InstallerName
			platEntry.InstallerSize = art.InstallerSize
			platEntry.InstallerSHA256 = art.InstallerSHA256
			platEntry.InstallerSig = art.InstallerSig
			checksumRows[art.InstallerName] = art.InstallerSHA256
		}
		platforms[art.Target] = platEntry
	}

	// Write SHA256SUMS.txt + SHA256SUMS.txt.sig (deterministic sorted basenames, zero absolute paths).
	names := make([]string, 0, len(checksumRows))
	for name := range checksumRows {
		names = append(names, name)
	}
	sort.Strings(names)
	var sb strings.Builder
	for _, name := range names {
		fmt.Fprintf(&sb, "%s  %s\n", checksumRows[name], name)
	}
	sumsTxt = []byte(sb.String())
	if err := os.WriteFile(filepath.Join(outDir, "SHA256SUMS.txt"), sumsTxt, 0o644); err != nil {
		return nil, "", nil, "", nil, err
	}
	sumsSig, err = keys.SignSHA256Sums(sumsTxt)
	if err != nil {
		return nil, "", nil, "", nil, err
	}
	if err := os.WriteFile(filepath.Join(outDir, "SHA256SUMS.txt.sig"), []byte(sumsSig+"\n"), 0o644); err != nil {
		return nil, "", nil, "", nil, err
	}

	// Write latest.json + latest.json.sig.
	latest := LatestManifest{
		SchemaVersion:       1,
		Channel:             channel,
		Version:             version,
		MinSupportedVersion: strings.TrimSpace(minSupported),
		ReleasedAt:          releasedAt,
		ReleaseNotes:        changelog.ReleaseNotes,
		DownloadPageURL:     strings.TrimSpace(downloadPageURL),
		Platforms:           platforms,
	}
	latestJSON, err = json.MarshalIndent(latest, "", "  ")
	if err != nil {
		return nil, "", nil, "", nil, err
	}
	latestJSON = append(latestJSON, '\n')
	if err := os.WriteFile(filepath.Join(outDir, "latest.json"), latestJSON, 0o644); err != nil {
		return nil, "", nil, "", nil, err
	}
	latestSig, err = keys.SignLatestManifest(latestJSON)
	if err != nil {
		return nil, "", nil, "", nil, err
	}
	if err := os.WriteFile(filepath.Join(outDir, "latest.json.sig"), []byte(latestSig+"\n"), 0o644); err != nil {
		return nil, "", nil, "", nil, err
	}

	return latestJSON, latestSig, sumsTxt, sumsSig, updatedArtifacts, nil
}
