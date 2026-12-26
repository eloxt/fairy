package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestDeveloperIDNotarizesAndStaplesMacAppBeforeTarGz validates [P0-3]:
// In Developer ID mode, execution order is strictly:
//   codesign -> codesign --verify -> ditto -> notarytool submit --wait -> stapler staple -> stapler validate
// BEFORE WriteTarGzArchive packs Fairy.app into .tar.gz. Ad-hoc "-" skips notarization.
func TestDeveloperIDNotarizesAndStaplesMacAppBeforeTarGz(t *testing.T) {
	origRunner := runExternalCmd
	origDarwin := isDarwinHost
	defer func() {
		runExternalCmd = origRunner
		isDarwinHost = origDarwin
	}()
	isDarwinHost = func() bool { return true }

	var cmds []string
	runExternalCmd = func(name string, args ...string) ([]byte, error) {
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		return []byte("ok"), nil
	}

	stage := t.TempDir()
	appDir := filepath.Join(stage, "Fairy.app")
	if err := os.MkdirAll(filepath.Join(appDir, "Contents", "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "Contents", "MacOS", "Fairy"), []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Developer ID mode executes full sign -> verify -> ditto -> notarytool -> staple -> validate sequence.
	if err := codesignMacApp(appDir, "Developer ID Application: Fairy Inc (TEAM123)", "fairy-notary"); err != nil {
		t.Fatalf("codesignMacApp Developer ID: %v", err)
	}
	tarPath := filepath.Join(t.TempDir(), "Fairy-2.5.0-darwin-arm64.tar.gz")
	if err := WriteTarGzArchive(tarPath, stage, []string{"Fairy.app"}, "Fairy.app/Contents/MacOS/Fairy"); err != nil {
		t.Fatalf("WriteTarGzArchive: %v", err)
	}
	cmds = append(cmds, "WriteTarGzArchive "+filepath.Base(tarPath))

	wantSeq := []string{
		"codesign --force --deep --sign Developer ID Application: Fairy Inc (TEAM123) --options runtime --timestamp",
		"codesign --verify --deep --strict",
		"ditto -c -k --keepParent",
		"xcrun notarytool submit",
		"xcrun stapler staple",
		"xcrun stapler validate",
		"WriteTarGzArchive Fairy-2.5.0-darwin-arm64.tar.gz",
	}
	if len(cmds) != len(wantSeq) {
		t.Fatalf("command count = %d, want %d:\n%s", len(cmds), len(wantSeq), strings.Join(cmds, "\n"))
	}
	for i, prefix := range wantSeq {
		if !strings.HasPrefix(cmds[i], prefix) {
			t.Fatalf("step %d = %q, want prefix %q", i, cmds[i], prefix)
		}
	}
	if !strings.Contains(cmds[3], "--keychain-profile fairy-notary --wait") {
		t.Fatalf("notarytool missing --keychain-profile/--wait: %q", cmds[3])
	}
	// Ensure temporary notary zip was cleaned up.
	if _, err := os.Stat(filepath.Join(stage, "Fairy-notary.zip")); !os.IsNotExist(err) {
		t.Fatal("expected temporary Fairy-notary.zip to be removed after notarization")
	}

	// 2. Ad-hoc "-" mode skips ditto/notarytool/stapler.
	cmds = nil
	if err := codesignMacApp(appDir, "-", ""); err != nil {
		t.Fatalf("codesignMacApp ad-hoc: %v", err)
	}
	if len(cmds) != 2 {
		t.Fatalf("ad-hoc mode expected exactly 2 codesign commands, got %d: %v", len(cmds), cmds)
	}
}

// TestFusionCDNRefreshValidatesJSONCodeAndInvalidURLs validates [P0-4]:
// HTTP 200 with code:400034 (quota), code:400031 + invalidUrls, or invalid JSON all return error
// (failing fast without pointless retry); only HTTP 200 + code:200 + empty invalidUrls returns nil.
func TestFusionCDNRefreshValidatesJSONCodeAndInvalidURLs(t *testing.T) {
	cases := []struct {
		name         string
		body         string
		wantErr      bool
		wantAttempts int32
	}{
		{
			name:         "quota_400034_fails_fast",
			body:         `{"code":400034,"error":"refresh url surplus not enough"}`,
			wantErr:      true,
			wantAttempts: 1,
		},
		{
			name:         "invalid_urls_400031_fails_fast",
			body:         `{"code":400031,"error":"invalid url","invalidUrls":["https://dl.example.com/bad"]}`,
			wantErr:      true,
			wantAttempts: 1,
		},
		{
			name:         "code_200_but_nonempty_invalidUrls_fails_fast",
			body:         `{"code":200,"invalidUrls":["https://dl.example.com/bad"]}`,
			wantErr:      true,
			wantAttempts: 1,
		},
		{
			name:         "invalid_json_fails_fast",
			body:         `not-json-at-all`,
			wantErr:      true,
			wantAttempts: 1,
		},
		{
			name:         "code_200_empty_invalidUrls_succeeds",
			body:         `{"code":200,"error":"success","invalidUrls":[]}`,
			wantErr:      false,
			wantAttempts: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			cfg := QiniuConfig{
				AccessKey:     "ak-test",
				SecretKey:     "sk-test",
				Bucket:        "fairy-dl",
				CDNDomain:     "dl.example.com",
				FusionBaseURL: srv.URL,
				HTTPClient:    srv.Client(),
				BackoffBase:   time.Millisecond,
			}
			err := RefreshFusionCDN(context.Background(), cfg, []string{"https://dl.example.com/fairy/releases/beta/latest.json"})
			if (err != nil) != tc.wantErr {
				t.Fatalf("RefreshFusionCDN err=%v, wantErr=%v", err, tc.wantErr)
			}
			if got := attempts.Load(); got != tc.wantAttempts {
				t.Fatalf("attempts=%d, want %d", got, tc.wantAttempts)
			}
		})
	}
}

// TestQiniuEnvPrecedenceAndDefaultPrefix validates [P1-6]:
// QINIU_ACCESS_KEY / QINIU_SECRET_KEY take precedence over QINIU_AK / QINIU_SK,
// falling back cleanly when unset, and default object prefix is "fairy/releases".
func TestQiniuEnvPrecedenceAndDefaultPrefix(t *testing.T) {
	t.Setenv("QINIU_ACCESS_KEY", "")
	t.Setenv("QINIU_SECRET_KEY", "")
	t.Setenv("QINIU_AK", "legacy-ak")
	t.Setenv("QINIU_SK", "legacy-sk")

	ak, sk := resolveQiniuCredentials()
	if ak != "legacy-ak" || sk != "legacy-sk" {
		t.Fatalf("expected fallback to QINIU_AK/QINIU_SK, got ak=%q sk=%q", ak, sk)
	}

	t.Setenv("QINIU_ACCESS_KEY", "preferred-ak")
	t.Setenv("QINIU_SECRET_KEY", "preferred-sk")
	ak, sk = resolveQiniuCredentials()
	if ak != "preferred-ak" || sk != "preferred-sk" {
		t.Fatalf("expected QINIU_ACCESS_KEY/QINIU_SECRET_KEY precedence, got ak=%q sk=%q", ak, sk)
	}

	cfg := QiniuConfig{CDNDomain: "dl.example.com"}
	if got := cfg.objectKey("beta/latest.json"); got != "fairy/releases/beta/latest.json" {
		t.Fatalf("unexpected default objectKey: %q", got)
	}
	if got := cfg.cdnPublicBaseURL(); got != "https://dl.example.com/fairy/releases" {
		t.Fatalf("unexpected default cdnPublicBaseURL: %q", got)
	}
}

// TestResolveUploadHostRedactsAccessKeyOnNetworkError validates [P1-9]:
// Dial failure to uc.qiniuapi.com scrubs ?ak= and raw AK/SK from the returned error string.
func TestResolveUploadHostRedactsAccessKeyOnNetworkError(t *testing.T) {
	secretAK := "SUPER_SECRET_QINIU_AK_987654321"
	secretSK := "SUPER_SECRET_QINIU_SK_123456789"
	cfg := QiniuConfig{
		AccessKey: secretAK,
		SecretKey: secretSK,
		Bucket:    "fairy-dl",
		CDNDomain: "dl.example.com",
		UCBaseURL: "http://127.0.0.1:1", // guaranteed connection refused
		HTTPClient: &http.Client{
			Timeout: 2 * time.Second,
		},
	}
	_, err := ResolveUploadHost(context.Background(), cfg)
	if err == nil {
		t.Fatal("expected dial error to fail")
	}
	msg := err.Error()
	if strings.Contains(msg, secretAK) || strings.Contains(msg, secretSK) {
		t.Fatalf("error leaked raw AK/SK: %s", msg)
	}
	if !strings.Contains(msg, "ak=***") {
		t.Fatalf("expected scrubbed ak=*** marker in error, got: %s", msg)
	}
}

// TestVerifyCDNHeadContentLengthAndRollbackPreValidation validates [P1-10]:
// - VerifyCDNHead rejects Content-Length mismatch or missing Content-Length.
// - RollbackChannel aborts with 0 live overwrites if any archived update-<target>.json is missing
//   or has a mismatched version.
func TestVerifyCDNHeadContentLengthAndRollbackPreValidation(t *testing.T) {
	keys, err := GenerateEphemeralDryRunKey()
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	objects := make(map[string][]byte)
	var liveUploads []string
	var headLenOverride string

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/upload":
			_ = r.ParseMultipartForm(10 << 20)
			key := r.FormValue("key")
			mu.Lock()
			liveUploads = append(liveUploads, key)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		case r.Method == http.MethodHead:
			key := strings.TrimLeft(r.URL.Path, "/")
			mu.Lock()
			data, ok := objects[key]
			ovr := headLenOverride
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if ovr != "" {
				w.Header().Set("Content-Length", ovr)
			} else {
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			}
			w.WriteHeader(http.StatusOK)
			return
		case r.Method == http.MethodGet:
			key := strings.TrimLeft(r.URL.Path, "/")
			mu.Lock()
			data, ok := objects[key]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	srvURL = srv.URL
	bareHost := strings.TrimPrefix(srvURL, "http://")

	cfg := QiniuConfig{
		AccessKey:  "ak",
		SecretKey:  "sk",
		Bucket:     "fairy-dl",
		CDNDomain:  bareHost,
		UploadHost: srvURL + "/upload",
		CDNScheme:  "http",
		HTTPClient: srv.Client(),
	}

	// 1. VerifyCDNHead Content-Length mismatch fails; exact match succeeds.
	objects["fairy/releases/v2.5.0/test.bin"] = []byte("1234567890")
	headLenOverride = "9"
	if err := VerifyCDNHead(context.Background(), cfg, "fairy/releases/v2.5.0/test.bin", 10); err == nil {
		t.Fatal("expected VerifyCDNHead to fail on Content-Length mismatch")
	}
	headLenOverride = ""
	if err := VerifyCDNHead(context.Background(), cfg, "fairy/releases/v2.5.0/test.bin", 10); err != nil {
		t.Fatalf("expected VerifyCDNHead to pass on exact Content-Length: %v", err)
	}

	// 2. RollbackChannel aborts with 0 live overwrites when one platform update-<target>.json is missing.
	latest := LatestManifest{
		SchemaVersion: 1,
		Channel:       "beta",
		Version:       "2.5.0",
		Platforms: map[string]LatestPlatformEntry{
			"darwin-arm64":  {MyGoManifestURL: "https://" + bareHost + "/fairy/releases/beta/update-darwin-arm64.json"},
			"windows-amd64": {MyGoManifestURL: "https://" + bareHost + "/fairy/releases/beta/update-windows-amd64.json"},
		},
	}
	rawLatest, _ := json.Marshal(latest)
	sigLatest, _ := keys.SignLatestManifest(rawLatest)
	objects["fairy/releases/v2.5.0/manifests/latest.json"] = rawLatest
	objects["fairy/releases/v2.5.0/manifests/latest.json.sig"] = []byte(sigLatest + "\n")
	// Only darwin-arm64 exists; windows-amd64 is missing!
	goodMac, _ := json.Marshal(MyGoManifest{Version: "2.5.0", URL: "https://dl.example.com/a", Signature2: "sig2"})
	objects["fairy/releases/v2.5.0/manifests/update-darwin-arm64.json"] = goodMac

	if err := RollbackChannel(context.Background(), cfg, "beta", "2.5.0", keys); err == nil {
		t.Fatal("expected RollbackChannel to fail when archived windows-amd64 manifest is missing")
	}
	mu.Lock()
	if len(liveUploads) != 0 {
		t.Fatalf("expected 0 live channel overwrites before full pre-validation, got %v", liveUploads)
	}
	mu.Unlock()

	// 3. RollbackChannel aborts with 0 live overwrites when windows-amd64 manifest has wrong version.
	badWin, _ := json.Marshal(MyGoManifest{Version: "2.4.9", URL: "https://dl.example.com/b", Signature2: "sig2"})
	objects["fairy/releases/v2.5.0/manifests/update-windows-amd64.json"] = badWin
	if err := RollbackChannel(context.Background(), cfg, "beta", "2.5.0", keys); err == nil {
		t.Fatal("expected RollbackChannel to fail on platform manifest version mismatch")
	}
	mu.Lock()
	if len(liveUploads) != 0 {
		t.Fatalf("expected 0 live channel overwrites on version mismatch, got %v", liveUploads)
	}
	mu.Unlock()
}

// TestArchiveSkipsJunkFilesAndPlistIncludesNotificationAndCopyright validates [P2-5]:
// - WriteTarGzArchive skips .DS_Store, ._*, .git, and .env files.
// - renderMacInfoPlist includes NSUserNotificationAlertStyle and NSHumanReadableCopyright.
// - populateMacAppIcon reads desktop/assets/icon.png.
func TestArchiveSkipsJunkFilesAndPlistIncludesNotificationAndCopyright(t *testing.T) {
	stage := t.TempDir()
	appDir := filepath.Join(stage, "Fairy.app")
	macDir := filepath.Join(appDir, "Contents", "MacOS")
	gitDir := filepath.Join(appDir, ".git")
	if err := os.MkdirAll(macDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(macDir, "Fairy"), []byte("bin"), 0o755)
	_ = os.WriteFile(filepath.Join(appDir, ".DS_Store"), []byte("junk"), 0o644)
	_ = os.WriteFile(filepath.Join(macDir, "._Fairy"), []byte("appledouble"), 0o644)
	_ = os.WriteFile(filepath.Join(appDir, ".env"), []byte("SECRET=1"), 0o600)
	_ = os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main"), 0o644)

	tarPath := filepath.Join(t.TempDir(), "clean.tar.gz")
	if err := WriteTarGzArchive(tarPath, stage, []string{"Fairy.app"}, "Fairy.app/Contents/MacOS/Fairy"); err != nil {
		t.Fatalf("WriteTarGzArchive: %v", err)
	}

	f, err := os.Open(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{".DS_Store", "._Fairy", ".git", ".env"} {
			if strings.Contains(hdr.Name, forbidden) {
				t.Fatalf("archive included forbidden entry %q", hdr.Name)
			}
		}
	}

	plist := renderMacInfoPlist("2.5.0")
	for _, want := range []string{"NSUserNotificationAlertStyle", "NSHumanReadableCopyright"} {
		if !strings.Contains(plist, want) {
			t.Fatalf("Info.plist missing %q:\n%s", want, plist)
		}
	}

	// Verify populateMacAppIcon copies desktop/assets/icon.png.
	fakeRepo := t.TempDir()
	_ = os.MkdirAll(filepath.Join(fakeRepo, "desktop", "assets"), 0o755)
	_ = os.WriteFile(filepath.Join(fakeRepo, "desktop", "assets", "icon.png"), []byte("pngdata"), 0o644)
	resDir := t.TempDir()
	origDarwin := isDarwinHost
	isDarwinHost = func() bool { return false }
	populateMacAppIcon(fakeRepo, resDir)
	isDarwinHost = origDarwin
	if got, err := os.ReadFile(filepath.Join(resDir, "AppIcon.png")); err != nil || string(got) != "pngdata" {
		t.Fatalf("expected AppIcon.png copied from desktop/assets/icon.png, err=%v got=%q", err, string(got))
	}
}

// TestGitCleanGateAndPostRefreshRemoteSmokeVerify validates [P2-7]:
// - checkGitWorktreeClean rejects dirty git repo and passes clean git repo.
// - VerifyPublishedChannelSmoke verifies remote latest.json + latest.json.sig with Ed25519 pubkey
//   and fails when remote CDN returns tampered or stale content.
func TestGitCleanGateAndPostRefreshRemoteSmokeVerify(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(repo, "README.md"), []byte("clean\n"), 0o644)
	runGit("add", "README.md")
	runGit("commit", "-m", "init")

	if err := checkGitWorktreeClean(repo); err != nil {
		t.Fatalf("expected clean git worktree to pass: %v", err)
	}
	_ = os.WriteFile(filepath.Join(repo, "dirty.txt"), []byte("uncommitted"), 0o644)
	if err := checkGitWorktreeClean(repo); err == nil {
		t.Fatal("expected dirty git worktree to fail checkGitWorktreeClean")
	}

	// Post-CDN-refresh remote pull + Ed25519 verify smoke check.
	keys, err := GenerateEphemeralDryRunKey()
	if err != nil {
		t.Fatal(err)
	}
	manifest := LatestManifest{
		SchemaVersion: 1,
		Channel:       "beta",
		Version:       "2.6.0",
		Platforms: map[string]LatestPlatformEntry{
			"darwin-arm64": {MyGoManifestURL: "https://dl.example.com/fairy/releases/beta/update-darwin-arm64.json"},
		},
	}
	rawJSON, _ := json.Marshal(manifest)
	sig, _ := keys.SignLatestManifest(rawJSON)

	tamper := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fairy/releases/beta/latest.json":
			w.WriteHeader(http.StatusOK)
			if tamper {
				bad := append([]byte(nil), rawJSON...)
				bad[0] ^= 0x01
				_, _ = w.Write(bad)
				return
			}
			_, _ = w.Write(rawJSON)
		case "/fairy/releases/beta/latest.json.sig":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(sig + "\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := QiniuConfig{
		CDNDomain:  strings.TrimPrefix(srv.URL, "http://"),
		CDNScheme:  "http",
		HTTPClient: srv.Client(),
	}
	if err := VerifyPublishedChannelSmoke(context.Background(), cfg, "beta", "2.6.0", keys.Public); err != nil {
		t.Fatalf("VerifyPublishedChannelSmoke valid failed: %v", err)
	}
	if err := VerifyPublishedChannelSmoke(context.Background(), cfg, "beta", "2.6.1", keys.Public); err == nil {
		t.Fatal("expected VerifyPublishedChannelSmoke to fail on version mismatch")
	}
	tamper = true
	if err := VerifyPublishedChannelSmoke(context.Background(), cfg, "beta", "2.6.0", keys.Public); err == nil {
		t.Fatal("expected VerifyPublishedChannelSmoke to fail on tampered latest.json")
	}
}
