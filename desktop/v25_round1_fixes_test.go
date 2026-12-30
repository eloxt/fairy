package main

import (
	"context"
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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/protocol"
)

// TestUpdaterRedirectDowngradeBlockedInReleaseMode validates [P0-2] (probe V25BC-3):
// An HTTPS endpoint returning 302 -> http://127.0.0.1/... is strictly blocked when allowHTTP=false
// across CheckSync, httpUpdateSource.Manifest/Open, and runInstallerFallback, with 0 hits to plaintext HTTP.
func TestUpdaterRedirectDowngradeBlockedInReleaseMode(t *testing.T) {
	var httpHits atomic.Int32
	plainHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("plaintext-downgraded-payload"))
	}))
	defer plainHTTP.Close()

	_, priv, pubB64 := newTestEd25519Pair(t)
	installerBytes := []byte("installer-binary")
	sum := sha256.Sum256(installerBytes)
	instHex := hex.EncodeToString(sum[:])
	instSig := signInstaller(priv, "darwin-arm64", "2.6.0", instHex)

	var tlsBase string
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/beta/latest.json":
			http.Redirect(w, r, plainHTTP.URL+"/beta/latest.json", http.StatusFound)
		case "/beta/update-darwin-arm64.json":
			http.Redirect(w, r, plainHTTP.URL+"/beta/update-darwin-arm64.json", http.StatusFound)
		case "/v2.6.0/Fairy-2.6.0-darwin-arm64.dmg":
			http.Redirect(w, r, plainHTTP.URL+"/v2.6.0/Fairy-2.6.0-darwin-arm64.dmg", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tlsSrv.Close()
	tlsBase = tlsSrv.URL

	app := newTestAppForUpdater(t)
	mgr := NewUpdateManager(app, nil)
	mgr.httpClient = tlsSrv.Client()
	mgr.targetPlatform = "darwin-arm64"
	mgr.currentVerFn = func() string { return "2.5.0" }
	mgr.allowHTTPInDevFn = func() bool { return false }
	mgr.configFn = func() (string, string, string, bool) { return tlsBase, "beta", pubB64, true }

	// 1. CheckSync blocks HTTPS -> HTTP 302 redirect.
	if err := mgr.CheckSync(context.Background(), true); err == nil {
		t.Fatal("expected CheckSync to reject HTTPS->HTTP redirect downgrade")
	}

	// 2. httpUpdateSource.Manifest & Open block HTTPS -> HTTP 302 redirect.
	src := &httpUpdateSource{
		manifestURL:    tlsBase + "/beta/update-darwin-arm64.json",
		metaClient:     tlsSrv.Client(),
		downloadClient: tlsSrv.Client(),
		allowHTTP:      false,
	}
	if rc, err := src.Manifest(context.Background(), false); err == nil {
		_ = rc.Close()
		t.Fatal("expected httpUpdateSource.Manifest to reject HTTPS->HTTP redirect downgrade")
	}
	if rc, err := src.Open(context.Background(), tlsBase+"/v2.6.0/Fairy-2.6.0-darwin-arm64.dmg"); err == nil {
		_ = rc.Close()
		t.Fatal("expected httpUpdateSource.Open to reject HTTPS->HTTP redirect downgrade")
	}

	// 3. runInstallerFallback blocks HTTPS -> HTTP 302 redirect.
	err := mgr.runInstallerFallback(
		context.Background(),
		tlsSrv.Client(),
		pubB64,
		"darwin-arm64",
		"2.6.0",
		"2026-12-26",
		[]string{"notes"},
		false,
		LatestPlatformEntry{
			InstallerURL:    tlsBase + "/v2.6.0/Fairy-2.6.0-darwin-arm64.dmg",
			InstallerSize:   int64(len(installerBytes)),
			InstallerSHA256: instHex,
			InstallerSig:    instSig,
		},
		t.TempDir(),
		nil,
		func(int64, int64) {},
	)
	if err == nil {
		t.Fatal("expected runInstallerFallback to reject HTTPS->HTTP redirect downgrade")
	}
	if httpHits.Load() != 0 {
		t.Fatalf("expected 0 hits on plaintext HTTP server during downgrade attempts, got %d", httpHits.Load())
	}
}

// TestUpdaterConcurrentCheckAndInstallRaceSafe validates [P1-7]:
// Concurrent CheckSync and InstallPendingSync run with 0 data races (no lockless State.Peek
// and mutual exclusion between m.checking and m.downloading).
func TestUpdaterConcurrentCheckAndInstallRaceSafe(t *testing.T) {
	_, priv, pubB64 := newTestEd25519Pair(t)
	var baseURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		manifest := LatestManifest{
			SchemaVersion:       1,
			Channel:             "beta",
			Version:             "2.6.0",
			MinSupportedVersion: "2.5.5",
			ReleaseNotes:        []string{"并行测试"},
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
		checkUp: &fakePendingUpdate{version: "2.6.0"},
	}
	mgr := NewUpdateManager(app, nil)
	mgr.httpClient = srv.Client()
	mgr.engine = eng
	mgr.targetPlatform = "darwin-arm64"
	mgr.currentVerFn = func() string { return "2.5.0" }
	mgr.allowHTTPInDevFn = func() bool { return true }
	mgr.configFn = func() (string, string, string, bool) { return baseURL, "beta", pubB64, true }

	if err := mgr.CheckSync(context.Background(), true); err != nil {
		t.Fatalf("initial CheckSync: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_ = mgr.CheckSync(context.Background(), true)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_ = mgr.InstallPendingSync(context.Background())
		}
	}()
	wg.Wait()
}

// TestUpdaterClientTimeoutsAndFallbackErrorStateTransitions validates [P1-8]:
//   - metaHTTPClient has 30s timeout while downloadHTTPClient has Timeout==0.
//   - Interrupted download, disk write failure, and hash/sig mismatch all exit UpdateStatusDownloading
//     and accurately distinguish UpdateStatusError (network/IO) from UpdateStatusVerifyFailed (verify).
func TestUpdaterClientTimeoutsAndFallbackErrorStateTransitions(t *testing.T) {
	app := newTestAppForUpdater(t)
	mgr := NewUpdateManager(app, nil)
	if mgr.metaHTTPClient == nil || mgr.metaHTTPClient.Timeout != 30*time.Second {
		t.Fatalf("expected metaHTTPClient timeout 30s, got %+v", mgr.metaHTTPClient)
	}
	if mgr.downloadHTTPClient == nil || mgr.downloadHTTPClient.Timeout != 0 {
		t.Fatalf("expected downloadHTTPClient Timeout==0 (context controlled), got %+v", mgr.downloadHTTPClient)
	}

	_, priv, pubB64 := newTestEd25519Pair(t)
	payload := []byte("0123456789abcdef0123456789abcdef")
	sum := sha256.Sum256(payload)
	instHex := hex.EncodeToString(sum[:])
	instSig := signInstaller(priv, "darwin-arm64", "2.6.0", instHex)

	// 1. Interrupted download stream -> UpdateStatusError (NOT VerifyFailed).
	truncSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("partial"))
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 1024\r\n\r\npartial")
		_ = buf.Flush()
		_ = conn.Close()
	}))
	defer truncSrv.Close()

	mgr.allowHTTPInDevFn = func() bool { return true }
	err := mgr.runInstallerFallback(
		context.Background(),
		truncSrv.Client(),
		pubB64, "darwin-arm64", "2.6.0", "2026-12-26", nil, false,
		LatestPlatformEntry{
			InstallerURL:    truncSrv.URL + "/Fairy-2.6.0-darwin-arm64.dmg",
			InstallerSize:   int64(len(payload)),
			InstallerSHA256: instHex,
			InstallerSig:    instSig,
		},
		t.TempDir(), nil, func(int64, int64) {},
	)
	if err == nil {
		t.Fatal("expected interrupted stream download to fail")
	}
	if snap := mgr.State.Peek(); snap.Status != UpdateStatusError {
		t.Fatalf("expected UpdateStatusError on interrupted download, got %+v", snap)
	}

	// 2. Disk write failure (cacheDir points to an existing regular file) -> UpdateStatusError.
	notADir := filepath.Join(t.TempDir(), "file-not-dir")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = mgr.runInstallerFallback(
		context.Background(),
		truncSrv.Client(),
		pubB64, "darwin-arm64", "2.6.0", "2026-12-26", nil, false,
		LatestPlatformEntry{
			InstallerURL:    truncSrv.URL + "/Fairy-2.6.0-darwin-arm64.dmg",
			InstallerSize:   int64(len(payload)),
			InstallerSHA256: instHex,
			InstallerSig:    instSig,
		},
		notADir, nil, func(int64, int64) {},
	)
	if err == nil {
		t.Fatal("expected unwritable cacheDir to fail")
	}
	if snap := mgr.State.Peek(); snap.Status != UpdateStatusError {
		t.Fatalf("expected UpdateStatusError on disk failure, got %+v", snap)
	}

	// 3. Real SHA-256 mismatch -> UpdateStatusVerifyFailed.
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("corrupted-bytes-matching-length!"))
	}))
	defer badSrv.Close()
	err = mgr.runInstallerFallback(
		context.Background(),
		badSrv.Client(),
		pubB64, "darwin-arm64", "2.6.0", "2026-12-26", nil, false,
		LatestPlatformEntry{
			InstallerURL:    badSrv.URL + "/Fairy-2.6.0-darwin-arm64.dmg",
			InstallerSize:   int64(len(payload)),
			InstallerSHA256: instHex,
			InstallerSig:    instSig,
		},
		t.TempDir(), nil, func(int64, int64) {},
	)
	if err == nil {
		t.Fatal("expected sha256 mismatch to fail")
	}
	if snap := mgr.State.Peek(); snap.Status != UpdateStatusVerifyFailed {
		t.Fatalf("expected UpdateStatusVerifyFailed on hash mismatch, got %+v", snap)
	}
}

// TestUpdaterStrictBase64SemVerAndBaseNameSanitization validates [P2-6]:
// - Embedded \r/\n inside Base64 pubkey or signature is rejected.
// - Non-SemVer version in latest.json is rejected.
// - URL ending in "/.." uses safe fallback filename instead of parent dir escape.
func TestUpdaterStrictBase64SemVerAndBaseNameSanitization(t *testing.T) {
	_, priv, pubB64 := newTestEd25519Pair(t)
	valid := LatestManifest{
		SchemaVersion: 1,
		Channel:       "beta",
		Version:       "2.6.0",
		Platforms: map[string]LatestPlatformEntry{
			"darwin-arm64": {MyGoManifestURL: "https://dl.example.com/beta/update-darwin-arm64.json"},
		},
	}
	raw, _ := json.Marshal(valid)
	sig := signLatest(priv, raw)

	// 1. Embedded newline/CR in signature or public key must be rejected.
	nlSig := sig[:10] + "\n" + sig[10:]
	if _, _, err := ParseAndVerifyLatestManifest(pubB64, "beta", "darwin-arm64", raw, nlSig, false); err == nil {
		t.Fatal("expected embedded newline in signature to be rejected")
	}
	crPub := pubB64[:8] + "\r\n" + pubB64[8:]
	if _, _, err := ParseAndVerifyLatestManifest(crPub, "beta", "darwin-arm64", raw, sig, false); err == nil {
		t.Fatal("expected embedded CR/LF in public key to be rejected")
	}

	// 2. Non-SemVer version rejected.
	badVer := valid
	badVer.Version = "not-a-semver"
	badRaw, _ := json.Marshal(badVer)
	if _, _, err := ParseAndVerifyLatestManifest(pubB64, "beta", "darwin-arm64", badRaw, signLatest(priv, badRaw), false); err == nil {
		t.Fatal("expected non-SemVer version to be rejected")
	}
	badMin := valid
	badMin.MinSupportedVersion = "2.5"
	badMinRaw, _ := json.Marshal(badMin)
	if _, _, err := ParseAndVerifyLatestManifest(pubB64, "beta", "darwin-arm64", badMinRaw, signLatest(priv, badMinRaw), false); err == nil {
		t.Fatal("expected non-SemVer min_supported_version to be rejected")
	}

	// 3. baseName == ".." in InstallerURL safely falls back to Fairy-<ver>-<target>.bin inside cacheDir.
	payload := []byte("safe-installer-bytes")
	sum := sha256.Sum256(payload)
	instHex := hex.EncodeToString(sum[:])
	instSig := signInstaller(priv, "darwin-arm64", "2.6.0", instHex)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	cacheDir := filepath.Join(t.TempDir(), "sub")
	app := newTestAppForUpdater(t)
	mgr := NewUpdateManager(app, nil)
	mgr.allowHTTPInDevFn = func() bool { return true }
	var revealed string
	err := mgr.runInstallerFallback(
		context.Background(),
		srv.Client(),
		pubB64, "darwin-arm64", "2.6.0", "2026-12-26", nil, false,
		LatestPlatformEntry{
			InstallerURL:    srv.URL + "/a/..",
			InstallerSize:   int64(len(payload)),
			InstallerSHA256: instHex,
			InstallerSig:    instSig,
		},
		cacheDir,
		func(p string) error { revealed = p; return nil },
		func(int64, int64) {},
	)
	if err != nil {
		t.Fatalf("expected fallback installer with /.. URL to sanitize filename, got err: %v", err)
	}
	if !strings.HasPrefix(revealed, cacheDir+string(os.PathSeparator)) || !strings.HasSuffix(revealed, "Fairy-2.6.0-darwin-arm64.bin") {
		t.Fatalf("unexpected sanitized destination path %q (cacheDir=%q)", revealed, cacheDir)
	}
}

// TestQuickChatSummonGenIsolatesStaleSendAndCaptureCallbacks validates [P2-1]:
// An in-flight Send() or AttachCurrentScreen() started during summon #1 cannot pollute
// summon #2 after Dismiss() + Summon().
func TestQuickChatSummonGenIsolatesStaleSendAndCaptureCallbacks(t *testing.T) {
	sendStarted := make(chan struct{}, 1)
	sendRelease := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/messages" {
			sendStarted <- struct{}{}
			<-sendRelease
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SendMessageResponse{
				UserMessage:      protocol.MessageDTO{ID: "u-old", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "old question"},
				AssistantMessage: protocol.MessageDTO{ID: "a-old", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming},
				RunID:            "run-old",
			}))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "qc_p2_1.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-qc", secrets, nil)
	app := model.NewAppState(st, client, secrets)
	app.SetDispatch(func(fn func()) { fn() })
	defer app.Shutdown()

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Tester", Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})

	sh := NewShellUI(app)
	sh.PlatformOS = "linux"
	qc := NewQuickChatManager(sh)
	qc.prober = nil
	qc.workAreaFn = func() quickchat.DisplayWorkArea {
		return quickchat.DisplayWorkArea{Width: 1440, Height: 900}
	}
	qc.windowFactory = func() QuickChatWindowHandle { return nil }

	capStarted := make(chan struct{}, 1)
	capRelease := make(chan struct{})
	qc.screenCaptureFn = func(_ context.Context, _ uint64) ([]byte, error) {
		capStarted <- struct{}{}
		<-capRelease
		return []byte("stale-jpeg-bytes"), nil
	}

	// Summon #1: start both AttachCurrentScreen and Send.
	qc.Summon()
	qc.AttachCurrentScreen()
	<-capStarted

	qc.InputText.Set("old question")
	qc.Send()
	<-sendStarted

	// Dismiss + Summon #2 while both callbacks are still in flight.
	qc.Dismiss()
	qc.Summon()
	qc.InputText.Set("fresh question")

	// Release stale callbacks from summon #1.
	close(capRelease)
	close(sendRelease)
	time.Sleep(80 * time.Millisecond)

	if got := qc.InputText.Peek(); got != "fresh question" {
		t.Fatalf("stale Send callback clobbered summon #2 InputText: got %q", got)
	}
	if qc.Expanded.Peek() {
		t.Fatal("stale Send callback expanded summon #2 panel")
	}
	if qc.LastQuestionText.Peek() != "" || qc.LastRunID.Peek() != "" {
		t.Fatalf("stale Send callback leaked LastQuestionText=%q LastRunID=%q", qc.LastQuestionText.Peek(), qc.LastRunID.Peek())
	}
	if len(qc.ScreenshotJPEG.Peek()) != 0 {
		t.Fatalf("stale AttachCurrentScreen callback leaked screenshot bytes into summon #2")
	}
}

// TestSettingsShortcutConflictRollbackKeepsAmberHint validates [P2-4]:
// When QuickChat or global shortcut conflicts or OS registration fails, the recorder signal
// rolls back to the previous shortcut while preserving the amber conflict hint and 0 reactive warnings.
func TestSettingsShortcutConflictRollbackKeepsAmberHint(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.Gate.Set(model.GateReady)
	sh.App.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Email: "u@fairy.local", Nickname: "U", Role: protocol.RoleUser})
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabGeneral)

	wantPrevQC := sh.App.QuickChatShortcut.Peek()
	sh.OnQuickChatShortcutChanged = func(acc string) error {
		return errors.New("os hotkey already registered")
	}

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 900)
	tt.Frame()
	assertV25CZeroReactiveDiag(t, tt, "p2-4/initial")

	// Also verify UpdateStatusError renders cleanly without jargon or reactive diagnostics.
	sh.Updater.State.Set(UpdateSnapshot{
		Status:           UpdateStatusError,
		Message:          msgUpdateDownloadFailed,
		AvailableVersion: "2.6.0",
		HasUpdateBadge:   true,
		Configured:       true,
	})
	tt.Frame()
	assertV25CZeroReactiveDiag(t, tt, "p2-4/update-error")
	assertV25CNoTechnicalJargon(t, tt, "p2-4/update-error")
	if !strings.Contains(strings.Join(tt.Texts(), "\n"), msgUpdateDownloadFailed) {
		t.Fatalf("expected UpdateStatusError notice %q in Settings UI", msgUpdateDownloadFailed)
	}

	// Verify direct rollback behavior for conflicting shortcut & OS registration failure via production watchShortcutRecorder.
	mustParseKS := func(acc string) ui.KeyShortcut {
		t.Helper()
		ks, err := ui.ParseKeyShortcut(acc)
		if err != nil {
			t.Fatalf("ParseKeyShortcut(%q): %v", acc, err)
		}
		return ks
	}
	qcSig := ui.NewSignal(mustParseKS(wantPrevQC))
	conflictMsg := ui.NewSignal("")
	errMsg := ui.NewSignal("")
	statusMsg := ui.NewSignal("")
	ttWatch := ui.NewTester(func() {
		watchShortcutRecorder(
			qcSig,
			quickchat.DefaultShortcutForPlatform("darwin"),
			func() string { return sh.App.GlobalShortcut.Peek() },
			"darwin",
			sh.OnQuickChatShortcutChanged,
			sh.App.UpdateQuickChatShortcut,
			conflictMsg,
			errMsg,
			statusMsg,
		)
		ui.Text(func() string { return qcSig.Get().Accelerator() + "|" + conflictMsg.Get() })
	}, 400, 120)
	ttWatch.Frame()

	// 1. Trigger conflict with GlobalShortcut.
	qcSig.Set(mustParseKS(sh.App.GlobalShortcut.Peek()))
	ttWatch.Frame()
	ttWatch.Frame()
	if got := qcSig.Peek().Accelerator(); got != wantPrevQC {
		t.Fatalf("expected conflicting shortcut to roll back to %q, got %q", wantPrevQC, got)
	}
	if conflictMsg.Peek() == "" {
		t.Fatal("expected amber conflict hint to remain visible after rollback")
	}

	// 2. Trigger OS registration error on a non-conflicting shortcut.
	qcSig.Set(mustParseKS("Alt+Shift+K"))
	ttWatch.Frame()
	ttWatch.Frame()
	if got := qcSig.Peek().Accelerator(); got != wantPrevQC {
		t.Fatalf("expected OS-rejected shortcut to roll back to %q, got %q", wantPrevQC, got)
	}
	if conflictMsg.Peek() == "" {
		t.Fatal("expected amber conflict hint to remain visible after OS registration failure")
	}
	assertV25CZeroReactiveDiag(t, ttWatch, "p2-4/watch-rollback")
}

// Verify base64 helper compiles and handles strict inputs cleanly.
var _ = base64.StdEncoding
