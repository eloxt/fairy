package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/rearview"
)

type fakePendingUpdate struct {
	version    string
	installErr error
	installed  atomic.Bool
}

func (f *fakePendingUpdate) UpdateVersion() string { return f.version }
func (f *fakePendingUpdate) Install(_ context.Context, progress func(downloaded, total int64)) error {
	if progress != nil {
		progress(50, 100)
		progress(100, 100)
	}
	if f.installErr != nil {
		return f.installErr
	}
	f.installed.Store(true)
	return nil
}

type fakeUpdaterEngine struct {
	enabled    bool
	rolledBack string
	checkUp    pendingMyGoUpdate
	checkErr   error
	lastSource mygo.UpdateSource
}

func (e *fakeUpdaterEngine) Enabled() bool                 { return e.enabled }
func (e *fakeUpdaterEngine) SetSource(s mygo.UpdateSource) { e.lastSource = s }
func (e *fakeUpdaterEngine) RolledBack() string            { return e.rolledBack }
func (e *fakeUpdaterEngine) Check(_ context.Context) (pendingMyGoUpdate, error) {
	return e.checkUp, e.checkErr
}

func newTestEd25519Pair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return pub, priv, base64.StdEncoding.EncodeToString(pub)
}

func signLatest(priv ed25519.PrivateKey, raw []byte) string {
	payload := append([]byte(latestSigDomainPrefix), raw...)
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payload))
}

func signInstaller(priv ed25519.PrivateKey, target, version, shaHex string) string {
	stmt := InstallerSignatureStatement(target, version, shaHex)
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, stmt))
}

func newTestAppForUpdater(t *testing.T) *model.AppState {
	t.Helper()
	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "prefs.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	app := model.NewAppState(st, nil, nil)
	app.SetDispatch(func(fn func()) { fn() })
	return app
}

func TestUpdaterEmptyConfigSilentDegradationAndZeroNetwork(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	app := newTestAppForUpdater(t)
	mgr := NewUpdateManager(app, nil)
	mgr.httpClient = srv.Client()
	mgr.configFn = func() (string, string, string, bool) { return "", "", "", false }

	// Background check does nothing and sends 0 network requests.
	if err := mgr.CheckSync(context.Background(), false); err != nil {
		t.Fatalf("background CheckSync error: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests when unconfigured, got %d", hits.Load())
	}
	if snap := mgr.State.Peek(); snap.HasUpdateBadge || snap.Status != UpdateStatusIdle {
		t.Fatalf("unexpected background state when unconfigured: %+v", snap)
	}

	// Manual check also sends 0 HTTP requests and displays gentle Chinese copy.
	if err := mgr.CheckSync(context.Background(), true); err != nil {
		t.Fatalf("manual CheckSync error: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests on manual unconfigured check, got %d", hits.Load())
	}
	snap := mgr.State.Peek()
	if snap.Status != UpdateStatusUnconfigured || snap.Message != "暂未配置更新通道" || snap.HasUpdateBadge {
		t.Fatalf("unexpected manual unconfigured state: %+v", snap)
	}
}

func TestParseAndVerifyLatestManifestValidationMatrix(t *testing.T) {
	_, priv, pubB64 := newTestEd25519Pair(t)
	valid := LatestManifest{
		SchemaVersion: 1,
		Channel:       "beta",
		Version:       "2.6.0",
		ReleasedAt:    "2026-12-26T09:00:00Z",
		ReleaseNotes:  []string{"支持自动更新"},
		Platforms: map[string]LatestPlatformEntry{
			"darwin-arm64": {
				MyGoManifestURL: "https://dl.example.com/beta/update-darwin-arm64.json",
			},
		},
	}
	raw, _ := json.Marshal(valid)
	sig := signLatest(priv, raw)

	// 1. Valid manifest + valid signature succeeds.
	m, plat, err := ParseAndVerifyLatestManifest(pubB64, "beta", "darwin-arm64", raw, sig, false)
	if err != nil || m.Version != "2.6.0" || plat.MyGoManifestURL == "" {
		t.Fatalf("expected valid manifest to pass, err=%v m=%+v", err, m)
	}

	// 2. Tampered byte fails signature verification BEFORE JSON parse.
	tampered := append([]byte(nil), raw...)
	tampered[len(tampered)-1] = ' '
	if _, _, err := ParseAndVerifyLatestManifest(pubB64, "beta", "darwin-arm64", tampered, sig, false); err == nil {
		t.Fatal("expected tampered manifest to fail verification")
	}

	// 3. Invalid signature length (not 64 bytes) fails.
	shortSig := base64.StdEncoding.EncodeToString(make([]byte, 63))
	if _, _, err := ParseAndVerifyLatestManifest(pubB64, "beta", "darwin-arm64", raw, shortSig, false); err == nil {
		t.Fatal("expected 63-byte signature to fail")
	}

	// 4. Wrong channel rejected.
	if _, _, err := ParseAndVerifyLatestManifest(pubB64, "stable", "darwin-arm64", raw, sig, false); err == nil {
		t.Fatal("expected channel mismatch to fail")
	}

	// 5. Unsupported schema_version rejected.
	badSchema := valid
	badSchema.SchemaVersion = 2
	badRaw, _ := json.Marshal(badSchema)
	if _, _, err := ParseAndVerifyLatestManifest(pubB64, "beta", "darwin-arm64", badRaw, signLatest(priv, badRaw), false); err == nil {
		t.Fatal("expected schema_version=2 to fail")
	}

	// 6. Plain HTTP URL rejected when allowHTTPInDev == false.
	httpMan := valid
	httpMan.Platforms = map[string]LatestPlatformEntry{
		"darwin-arm64": {MyGoManifestURL: "http://dl.example.com/beta/update-darwin-arm64.json"},
	}
	httpRaw, _ := json.Marshal(httpMan)
	if _, _, err := ParseAndVerifyLatestManifest(pubB64, "beta", "darwin-arm64", httpRaw, signLatest(priv, httpRaw), false); err == nil {
		t.Fatal("expected http:// mygo_manifest_url to be rejected in release mode")
	}
}

func TestUpdaterDualManifestCDNVersionConsistencyGate(t *testing.T) {
	_, priv, pubB64 := newTestEd25519Pair(t)
	var baseURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		manifest := LatestManifest{
			SchemaVersion: 1,
			Channel:       "beta",
			Version:       "2.6.0",
			ReleaseNotes:  []string{"全新体验"},
			Platforms: map[string]LatestPlatformEntry{
				"darwin-arm64": {MyGoManifestURL: baseURL + "/beta/update-darwin-arm64.json"},
			},
		}
		raw, _ := json.Marshal(manifest)
		switch r.URL.Path {
		case "/beta/latest.json":
			_, _ = w.Write(raw)
		case "/beta/latest.json.sig":
			_, _ = w.Write([]byte(signLatest(priv, raw)))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	baseURL = srv.URL

	app := newTestAppForUpdater(t)
	eng := &fakeUpdaterEngine{
		enabled: true,
		// Simulate CDN refresh window where update-darwin-arm64.json still returns 2.5.9 instead of 2.6.0.
		checkUp: &fakePendingUpdate{version: "2.5.9"},
	}
	mgr := NewUpdateManager(app, nil)
	mgr.httpClient = srv.Client()
	mgr.engine = eng
	mgr.targetPlatform = "darwin-arm64"
	mgr.currentVerFn = func() string { return "2.5.0" }
	mgr.allowHTTPInDevFn = func() bool { return true }
	mgr.configFn = func() (string, string, string, bool) { return baseURL, "beta", pubB64, true }

	if err := mgr.CheckSync(context.Background(), true); err == nil {
		t.Fatal("expected mismatch between latest.Version and up.Version to defer with error")
	}
	snap := mgr.State.Peek()
	if snap.Status != UpdateStatusCheckFailed || snap.Message != msgUpdateSyncDefer || snap.HasUpdateBadge {
		t.Fatalf("unexpected state on CDN version mismatch: %+v", snap)
	}

	// Once CDN converges to 2.6.0, check succeeds and enables install + relaunch.
	up := &fakePendingUpdate{version: "2.6.0"}
	eng.checkUp = up
	if err := mgr.CheckSync(context.Background(), true); err != nil {
		t.Fatalf("expected converged check to succeed: %v", err)
	}
	snap = mgr.State.Peek()
	if snap.Status != UpdateStatusAvailable || snap.AvailableVersion != "2.6.0" || !snap.HasUpdateBadge {
		t.Fatalf("unexpected available snapshot: %+v", snap)
	}

	var relaunched atomic.Bool
	mgr.relaunchFn = func() { relaunched.Store(true) }
	if err := mgr.InstallPendingSync(context.Background()); err != nil {
		t.Fatalf("InstallPendingSync failed: %v", err)
	}
	if !up.installed.Load() || mgr.State.Peek().Status != UpdateStatusReadyToRelaunch {
		t.Fatalf("expected ReadyToRelaunch after install, got %+v", mgr.State.Peek())
	}
	mgr.RelaunchNow()
	if !relaunched.Load() {
		t.Fatal("expected RelaunchNow to invoke relaunch callback")
	}
}

func TestUpdaterMandatorySkipAndTamperedFallbackInstaller(t *testing.T) {
	_, priv, pubB64 := newTestEd25519Pair(t)
	installerBytes := []byte("verified-fairy-dmg-binary-payload")
	sum := sha256.Sum256(installerBytes)
	instHex := hex.EncodeToString(sum[:])
	goodInstSig := signInstaller(priv, "darwin-arm64", "2.6.0", instHex)

	var baseURL string
	tamperInstaller := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		manifest := LatestManifest{
			SchemaVersion:       1,
			Channel:             "stable",
			Version:             "2.6.0",
			MinSupportedVersion: "2.5.5",
			ReleaseNotes:        []string{"重要安全更新"},
			Platforms: map[string]LatestPlatformEntry{
				"darwin-arm64": {
					MyGoManifestURL: baseURL + "/stable/update-darwin-arm64.json",
					InstallerURL:    baseURL + "/v2.6.0/Fairy-2.6.0-darwin-arm64.dmg",
					InstallerSize:   int64(len(installerBytes)),
					InstallerSHA256: instHex,
					InstallerSig:    goodInstSig,
				},
			},
		}
		raw, _ := json.Marshal(manifest)
		switch r.URL.Path {
		case "/stable/latest.json":
			_, _ = w.Write(raw)
		case "/stable/latest.json.sig":
			_, _ = w.Write([]byte(signLatest(priv, raw)))
		case "/v2.6.0/Fairy-2.6.0-darwin-arm64.dmg":
			if tamperInstaller {
				bad := append([]byte(nil), installerBytes...)
				bad[0] ^= 0xFF
				_, _ = w.Write(bad)
				return
			}
			_, _ = w.Write(installerBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	baseURL = srv.URL

	app := newTestAppForUpdater(t)
	rvDir := t.TempDir()
	rv := rearview.NewLedger(rvDir)
	eng := &fakeUpdaterEngine{
		enabled:    true,
		rolledBack: "2.4.9",
		checkUp:    &fakePendingUpdate{version: "2.6.0", installErr: os.ErrPermission},
	}

	var revealedPath string
	mgr := NewUpdateManager(app, rv)
	mgr.httpClient = srv.Client()
	mgr.engine = eng
	mgr.targetPlatform = "darwin-arm64"
	mgr.cacheDir = t.TempDir()
	mgr.currentVerFn = func() string { return "2.5.0" }
	mgr.allowHTTPInDevFn = func() bool { return true }
	mgr.configFn = func() (string, string, string, bool) { return baseURL, "stable", pubB64, true }
	mgr.revealItemFn = func(p string) error {
		revealedPath = p
		return nil
	}

	// Start records RolledBack() into Rearview as updater!.
	mgr.initialDelay = 1000 * 1e9 // won't fire during test
	mgr.Start(context.Background())
	defer mgr.Stop()

	if err := mgr.CheckSync(context.Background(), true); err != nil {
		t.Fatalf("CheckSync failed: %v", err)
	}
	snap := mgr.State.Peek()
	if snap.Status != UpdateStatusMandatoryRequired || !snap.Mandatory {
		t.Fatalf("expected MandatoryRequired for 2.5.0 < min_supported 2.5.5, got %+v", snap)
	}
	// Mandatory update cannot be dismissed or skipped.
	mgr.RemindLater()
	mgr.SkipAvailableVersion()
	if mgr.State.Peek().Status != UpdateStatusMandatoryRequired {
		t.Fatal("mandatory update must not be dismissed by RemindLater or SkipAvailableVersion")
	}

	// Tampered installer download must fail verification and NOT reveal file.
	tamperInstaller = true
	if err := mgr.InstallPendingSync(context.Background()); err == nil {
		t.Fatal("expected tampered fallback installer to fail verification")
	}
	if mgr.State.Peek().Status != UpdateStatusVerifyFailed || mgr.State.Peek().Message != msgUpdateVerifyFailed {
		t.Fatalf("unexpected verify failed state: %+v", mgr.State.Peek())
	}
	if revealedPath != "" {
		t.Fatalf("tampered installer must not be revealed, got %q", revealedPath)
	}

	// Clean installer download verifies SHA-256 + Ed25519 installer_sig and reveals folder.
	tamperInstaller = false
	if err := mgr.InstallPendingSync(context.Background()); err != nil {
		t.Fatalf("expected verified fallback installer to succeed: %v", err)
	}
	if mgr.State.Peek().Status != UpdateStatusFallbackFolderOpened || revealedPath == "" {
		t.Fatalf("expected FallbackFolderOpened with revealed path, got state=%+v path=%q", mgr.State.Peek(), revealedPath)
	}
	if !strings.HasSuffix(revealedPath, "Fairy-2.6.0-darwin-arm64.dmg") {
		t.Fatalf("unexpected revealed path %q", revealedPath)
	}

	// Also verify Signature2 error from mygo.Updater maps to VerifyFailed with clean copy.
	eng.checkUp = &fakePendingUpdate{version: "2.6.0", installErr: errors.New("the update is not signed with the app's key")}
	if err := mgr.CheckSync(context.Background(), true); err != nil {
		t.Fatalf("CheckSync for Signature2 test failed: %v", err)
	}
	if err := mgr.InstallPendingSync(context.Background()); err == nil {
		t.Fatal("expected Signature2 error to fail")
	}
	if mgr.State.Peek().Status != UpdateStatusVerifyFailed || mgr.State.Peek().Message != msgUpdateVerifyFailed {
		t.Fatalf("expected VerifyFailed on Signature2 mismatch, got %+v", mgr.State.Peek())
	}
}
