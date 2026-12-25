package model

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV24B_ZeroPrivacyCapabilitiesAndSQLitePersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v24b.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	instID1, err := st.GetOrCreateClientInstanceID()
	if err != nil || !strings.HasPrefix(instID1, "inst_") {
		t.Fatalf("GetOrCreateClientInstanceID failed: id=%q err=%v", instID1, err)
	}
	instID2, err := st.GetOrCreateClientInstanceID()
	if err != nil || instID2 != instID1 {
		t.Fatalf("client_instance_id must be stable across calls: %q vs %q (err=%v)", instID1, instID2, err)
	}

	cfg := LocalToolsConfig{
		PermissionMode:       protocol.ClientPermissionAllowAll,
		ConfirmHighRiskShell: true,
		AllowScreenCapture:   true,
		AllowClipboard:       true,
		AuthorizedDirs: []string{
			"/Users/alice/PrivateVault/Projects",
			"/Users/alice/OtherSecret/Projects",
			`C:\Users\Bob\Documents\Reports`,
		},
		AllowFileWrite:    true,
		AllowOpenResource: true,
		AllowShellExec:    false,
	}
	if err := st.SaveLocalToolsConfig("user-a", cfg); err != nil {
		t.Fatalf("SaveLocalToolsConfig: %v", err)
	}
	loadedA, err := st.LoadLocalToolsConfig("user-a")
	if err != nil {
		t.Fatalf("LoadLocalToolsConfig user-a: %v", err)
	}
	if loadedA.PermissionMode != protocol.ClientPermissionAllowAll || !loadedA.AllowScreenCapture || len(loadedA.AuthorizedDirs) != 3 {
		t.Fatalf("unexpected loaded user-a config: %+v", loadedA)
	}
	// User B must be strictly isolated and start with safe defaults.
	loadedB, err := st.LoadLocalToolsConfig("user-b")
	if err != nil {
		t.Fatalf("LoadLocalToolsConfig user-b: %v", err)
	}
	if loadedB.PermissionMode != protocol.ClientPermissionTiered || loadedB.AllowScreenCapture || len(loadedB.AuthorizedDirs) != 0 {
		t.Fatalf("expected isolated default config for user-b, got %+v", loadedB)
	}

	// Zero-privacy capability manifest verification: NEVER contains any absolute path, username, or drive letter.
	caps := BuildClientCapabilities(cfg, instID1, "darwin", "2.4.0")
	rawCaps, _ := json.Marshal(caps)
	wire := string(rawCaps)
	for _, forbidden := range []string{"/Users", "alice", "PrivateVault", "OtherSecret", `C:`, "Bob", "Documents"} {
		if strings.Contains(wire, forbidden) {
			t.Fatalf("capability manifest leaked private path token %q: %s", forbidden, wire)
		}
	}
	if caps.Platform != "macos" || caps.AuthorizedDirCount != 3 || len(caps.AuthorizedDirAliases) != 3 {
		t.Fatalf("unexpected caps metadata: %+v", caps)
	}
	if caps.AuthorizedDirAliases[0] != "Projects" || caps.AuthorizedDirAliases[1] != "Projects (2)" || caps.AuthorizedDirAliases[2] != "Reports" {
		t.Fatalf("unexpected disambiguated aliases: %+v", caps.AuthorizedDirAliases)
	}
	if !caps.UIRich || !caps.AskUserQuestion || !caps.TodoWrite || !caps.ScreenCapture || !caps.ClipboardRead || !caps.ClipboardWrite || !caps.OpenResource || !caps.FileRead || !caps.FileWrite || caps.ShellExec {
		t.Fatalf("unexpected capability flags: %+v", caps)
	}

	// Checklist local state persistence + ClearUserData cleanup.
	if err := st.SetChecklistItemState("user-a", "msg-1", "blk-1", "item-1", true); err != nil {
		t.Fatalf("SetChecklistItemState: %v", err)
	}
	if err := st.SetChecklistItemState("user-a", "msg-1", "blk-1", "item-2", false); err != nil {
		t.Fatalf("SetChecklistItemState 2: %v", err)
	}
	states, err := st.GetChecklistStates("user-a", "msg-1", "blk-1")
	if err != nil || !states["item-1"] || states["item-2"] {
		t.Fatalf("unexpected checklist states: %+v err=%v", states, err)
	}
	if err := st.ClearUserData("user-a"); err != nil {
		t.Fatalf("ClearUserData: %v", err)
	}
	cleared, _ := st.GetChecklistStates("user-a", "msg-1", "blk-1")
	if len(cleared) != 0 {
		t.Fatalf("expected checklist states cleared after ClearUserData, got %+v", cleared)
	}
	_ = st.Close()

	// Reopen DB and verify client_instance_id persisted across restarts.
	st2, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("reopen LocalStore: %v", err)
	}
	defer st2.Close()
	instID3, err := st2.GetOrCreateClientInstanceID()
	if err != nil || instID3 != instID1 {
		t.Fatalf("client_instance_id not persisted across reopen: %q vs %q", instID1, instID3)
	}
}

func TestV24B_WSClientAuthReconnectHeartbeatAndLogout(t *testing.T) {
	// 1. Verify BuildWSURL converts scheme, preserves subpath, and strips query/fragment (strict header-only auth).
	wsURL, err := clienttools.BuildWSURL("https://fairy.example.com/api?token=leaked#frag")
	if err != nil {
		t.Fatalf("BuildWSURL: %v", err)
	}
	if wsURL != "wss://fairy.example.com/api/v1/client-tools/ws" {
		t.Fatalf("unexpected wsURL: %q", wsURL)
	}
	wsRoot, err := clienttools.BuildWSURL("https://fairy.example.com?token=leaked")
	if err != nil || wsRoot != "wss://fairy.example.com/v1/client-tools/ws" {
		t.Fatalf("unexpected root wsURL: %q err=%v", wsRoot, err)
	}

	// 2. Verify exponential backoff covers >= 60s reconnect window (OPS-1) even under worst-case -20% jitter.
	var totalBase time.Duration
	for attempt := 0; attempt < 6; attempt++ {
		d := clienttools.ReconnectDelay(attempt, time.Second, clienttools.MaxReconnectDelay, func() float64 { return 0.0 })
		if d <= 0 {
			t.Fatalf("non-positive delay at attempt %d: %v", attempt, d)
		}
		totalBase += d
	}
	// Minimum possible with -20% jitter on 1+2+4+8+16+30=61s is 48.8s; adding one more 30s attempt guarantees >=72s.
	totalBase += clienttools.ReconnectDelay(6, time.Second, clienttools.MaxReconnectDelay, func() float64 { return 0.0 })
	if totalBase < 60*time.Second {
		t.Fatalf("expected backoff schedule to cover >= 60s reconnect window, got %v", totalBase)
	}

	// 3. Live WS server verifying headers, hello/ack, live capabilities_update, heartbeat, reconnect, and logout disconnect.
	var (
		mu              sync.Mutex
		connectCount    atomic.Int32
		heartbeatCount  atomic.Int32
		sawAuthHeader   string
		sawInstanceHdr  string
		sawQuery        string
		capsUpdates     []protocol.ClientCapabilitiesDTO
		rawUpdateFrames []string
		disconnectedCh  = make(chan struct{}, 4)
		dropFirstOnce   sync.Once
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/auth/logout" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{"ok": true}))
			return
		}
		if r.URL.Path != "/v1/client-tools/ws" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		sawAuthHeader = r.Header.Get("Authorization")
		sawInstanceHdr = r.Header.Get(protocol.HeaderFairyClientInstanceID)
		sawQuery = r.URL.RawQuery
		mu.Unlock()

		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() {
			_ = conn.Close(websocket.StatusNormalClosure, "bye")
			select {
			case disconnectedCh <- struct{}{}:
			default:
			}
		}()

		n := connectCount.Add(1)
		ctx := r.Context()
		for {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var env protocol.WSClientEnvelope
			if json.Unmarshal(raw, &env) != nil {
				continue
			}
			switch env.Type {
			case protocol.WSMsgHello:
				var p protocol.WSHelloPayload
				_ = json.Unmarshal(env.Payload, &p)
				mu.Lock()
				capsUpdates = append(capsUpdates, p.Capabilities)
				rawUpdateFrames = append(rawUpdateFrames, string(raw))
				mu.Unlock()
				ackRaw, _ := json.Marshal(protocol.WSHelloAckPayload{
					InstanceID:        r.Header.Get(protocol.HeaderFairyClientInstanceID),
					ServerTime:        time.Now().UTC(),
					HeartbeatInterval: 45,
					PresenceTTL:       90,
				})
				ackEnv, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgHelloAck, Payload: ackRaw})
				_ = conn.Write(ctx, websocket.MessageText, ackEnv)
				if n == 1 {
					// Simulate single-instance Docker Compose restart / Traefik reload on first connection.
					dropFirstOnce.Do(func() {
						go func() {
							time.Sleep(40 * time.Millisecond)
							_ = conn.Close(websocket.StatusGoingAway, "server restarting")
						}()
					})
				}
			case protocol.WSMsgCapabilitiesUpdate:
				var p protocol.ClientCapabilitiesDTO
				_ = json.Unmarshal(env.Payload, &p)
				mu.Lock()
				capsUpdates = append(capsUpdates, p)
				rawUpdateFrames = append(rawUpdateFrames, string(raw))
				mu.Unlock()
			case protocol.WSMsgHeartbeat:
				heartbeatCount.Add(1)
				ackEnv, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgHeartbeatAck})
				_ = conn.Write(ctx, websocket.MessageText, ackEnv)
			}
		}
	}))
	defer srv.Close()

	dbPath := filepath.Join(t.TempDir(), "ws_test.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	cli := NewClient(srv.URL, "dev-ws", secrets, srv.Client())
	_ = cli.SetTokens("ws-access-token", time.Now().Add(time.Hour), "ws-refresh-token")

	app := NewAppState(st, cli, secrets)
	defer app.Shutdown()
	app.SetClientToolsWSOptions(srv.Client(), 60*time.Millisecond)
	app.SetCurrentUser(&protocol.UserDTO{ID: "u-ws", Email: "ws@test.local", Status: protocol.UserStatusActive})
	app.SetGate(GateReady)
	app.StartClientToolsWS(context.Background())

	// Wait for reconnect after first connection is dropped (connectCount >= 2) + heartbeat received.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if connectCount.Load() >= 2 && heartbeatCount.Load() >= 1 && app.ClientToolsWSConnected() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if connectCount.Load() < 2 {
		t.Fatalf("expected automatic WS reconnect after drop, connectCount=%d", connectCount.Load())
	}
	if heartbeatCount.Load() < 1 {
		t.Fatalf("expected application heartbeat frames, got %d", heartbeatCount.Load())
	}

	mu.Lock()
	gotAuth, gotInst, gotQuery := sawAuthHeader, sawInstanceHdr, sawQuery
	mu.Unlock()
	if gotAuth != "Bearer ws-access-token" {
		t.Fatalf("expected Authorization Bearer header, got %q", gotAuth)
	}
	if gotInst != app.ClientInstanceID() || !strings.HasPrefix(gotInst, "inst_") {
		t.Fatalf("expected X-Fairy-Client-Instance-ID=%q, got %q", app.ClientInstanceID(), gotInst)
	}
	if gotQuery != "" {
		t.Fatalf("WS URL must NEVER carry query parameters, got %q", gotQuery)
	}

	// Mutate local tools config + add an authorized dir and verify live capabilities_update with zero absolute path leak.
	if err := app.UpdateLocalToolsConfig(func(cfg *LocalToolsConfig) {
		cfg.AllowClipboard = true
		cfg.AllowOpenResource = true
	}); err != nil {
		t.Fatalf("UpdateLocalToolsConfig: %v", err)
	}
	if err := app.AddAuthorizedDirs([]string{"/Users/secretowner/TopSecretDir/WorkspaceAlpha"}); err != nil {
		t.Fatalf("AddAuthorizedDirs: %v", err)
	}

	deadline = time.Now().Add(3 * time.Second)
	var latestCaps protocol.ClientCapabilitiesDTO
	for time.Now().Before(deadline) {
		mu.Lock()
		if len(capsUpdates) > 0 {
			latestCaps = capsUpdates[len(capsUpdates)-1]
		}
		mu.Unlock()
		if latestCaps.AuthorizedDirCount == 1 && latestCaps.ClipboardRead && latestCaps.OpenResource {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if latestCaps.AuthorizedDirCount != 1 || len(latestCaps.AuthorizedDirAliases) != 1 || latestCaps.AuthorizedDirAliases[0] != "WorkspaceAlpha" {
		t.Fatalf("expected live capabilities_update with alias WorkspaceAlpha, got %+v", latestCaps)
	}
	mu.Lock()
	for _, frame := range rawUpdateFrames {
		if strings.Contains(frame, "secretowner") || strings.Contains(frame, "TopSecretDir") {
			t.Fatalf("WS frame leaked absolute path: %s", frame)
		}
	}
	mu.Unlock()

	// Logout must immediately disconnect WS and flip ClientToolsConnected -> false.
	app.Logout(context.Background(), false)
	if app.ClientToolsWSConnected() || app.ClientToolsConnected.Peek() {
		t.Fatalf("expected WS client immediately disconnected on Logout")
	}
}

type fakeScreenCapturer struct {
	hasAccess bool
	fullImg   *image.RGBA
	fullCalls int
}

func (f *fakeScreenCapturer) HasAccess() bool { return f.hasAccess }
func (f *fakeScreenCapturer) ListWindows(_ context.Context) ([]clienttools.ScreenWindowInfo, error) {
	return []clienttools.ScreenWindowInfo{{ID: 42, Title: "Main", App: "Fairy"}}, nil
}
func (f *fakeScreenCapturer) CaptureFull(_ context.Context) (*image.RGBA, error) {
	f.fullCalls++
	return f.fullImg, nil
}
func (f *fakeScreenCapturer) CaptureWindow(_ context.Context, _ uint64) (*image.RGBA, error) {
	return f.fullImg, nil
}

type fakePermChecker struct {
	granted   bool
	supported bool
}

func (f fakePermChecker) CheckScreenRecording() (bool, bool, error) {
	return f.granted, f.supported, nil
}
func (f fakePermChecker) OpenScreenRecordingSettings() error { return nil }

type fakeClipboard struct {
	text string
	img  []byte
}

func (f *fakeClipboard) ReadText() string  { return f.text }
func (f *fakeClipboard) WriteText(s string) { f.text = s }
func (f *fakeClipboard) ReadImage() []byte { return f.img }

type fakeOpener struct {
	openedURLs  []string
	openedPaths []string
	revealed    []string
	launched    []string
}

func (f *fakeOpener) OpenExternal(u string) error {
	f.openedURLs = append(f.openedURLs, u)
	return nil
}
func (f *fakeOpener) OpenPath(p string) error {
	f.openedPaths = append(f.openedPaths, p)
	return nil
}
func (f *fakeOpener) RevealItem(p string) error {
	f.revealed = append(f.revealed, p)
	return nil
}
func (f *fakeOpener) LaunchApp(name string) error {
	f.launched = append(f.launched, name)
	return nil
}

func makeTestRGBA(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y += 8 {
		for x := 0; x < w; x += 8 {
			img.SetRGBA(x, y, color.RGBA{R: 22, G: 154, B: 86, A: 255})
		}
	}
	return img
}

func TestV24B_NativeLocalToolExecutors(t *testing.T) {
	authDir := t.TempDir()
	allowedFile := filepath.Join(authDir, "notes.md")
	if err := os.WriteFile(allowedFile, []byte("hello"), 0o600); err != nil {
		t.Fatalf("write allowedFile: %v", err)
	}
	envFile := filepath.Join(authDir, ".env")
	if err := os.WriteFile(envFile, []byte("SECRET=1"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}

	cfg := clienttools.ConfigSnapshot{
		PermissionMode:     protocol.ClientPermissionTiered,
		AllowScreenCapture: true,
		AllowClipboard:     true,
		AllowOpenResource:  true,
		AuthorizedDirs:     []string{authDir},
	}

	// 1. screen_capture on macOS without Screen Recording permission -> friendly guidance + restart hint.
	macDeniedExec := clienttools.NewExecutor(func() clienttools.ConfigSnapshot { return cfg }, clienttools.Dependencies{
		Platform:   "darwin",
		Screen:     &fakeScreenCapturer{hasAccess: false, fullImg: makeTestRGBA(2560, 1440)},
		Permission: fakePermChecker{granted: false, supported: true},
	})
	resMacDenied := macDeniedExec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:   "c-mac-denied",
		ToolName: "screen_capture",
	}, nil)
	if resMacDenied.OK || resMacDenied.ErrorCode != "permission_required" {
		t.Fatalf("expected permission_required on macOS without permission, got %+v", resMacDenied)
	}
	if !strings.Contains(resMacDenied.ErrorMessage, clienttools.MacOSScreenPermissionRestartHint) {
		t.Fatalf("expected restart hint %q in error message, got %q", clienttools.MacOSScreenPermissionRestartHint, resMacDenied.ErrorMessage)
	}

	// 2. screen_capture on Linux with region="window" -> graceful fallback to full + JPEG <= 1024px (PM-5).
	linuxScreen := &fakeScreenCapturer{hasAccess: true, fullImg: makeTestRGBA(2560, 1440)}
	linuxExec := clienttools.NewExecutor(func() clienttools.ConfigSnapshot { return cfg }, clienttools.Dependencies{
		Platform:   "linux",
		Screen:     linuxScreen,
		Permission: fakePermChecker{granted: true, supported: false},
	})
	resLinux := linuxExec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:    "c-linux-cap",
		ToolName:  "screen_capture",
		Arguments: json.RawMessage(`{"region":"window"}`),
	}, nil)
	if !resLinux.OK || resLinux.RegionActual != "full" || resLinux.FallbackNote == "" || !strings.Contains(resLinux.Summary, "降级为全屏") || !strings.Contains(resLinux.FallbackNote, "Linux") {
		t.Fatalf("expected Linux window->full graceful fallback, got %+v", resLinux)
	}
	rawJPEG, err := base64.StdEncoding.DecodeString(resLinux.ImageBase64)
	if err != nil || len(rawJPEG) == 0 {
		t.Fatalf("expected valid base64 JPEG, err=%v len=%d", err, len(rawJPEG))
	}
	decodedImg, err := jpeg.Decode(bytes.NewReader(rawJPEG))
	if err != nil {
		t.Fatalf("jpeg.Decode: %v", err)
	}
	if decodedImg.Bounds().Dx() > clienttools.MaxCapturedImageWidth {
		t.Fatalf("expected scaled width <= %d, got %d", clienttools.MaxCapturedImageWidth, decodedImg.Bounds().Dx())
	}

	// 3. clipboard_read / clipboard_write (tiered defense-in-depth vs allow_all receipt).
	cb := &fakeClipboard{text: "copied text"}
	opener := &fakeOpener{}
	exec := clienttools.NewExecutor(func() clienttools.ConfigSnapshot { return cfg }, clienttools.Dependencies{
		Platform:  "darwin",
		Clipboard: cb,
		Resource:  opener,
	})
	rdRes := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:   "c-cb-read",
		ToolName: "clipboard_read",
	}, nil)
	if !rdRes.OK || rdRes.Content != "copied text" {
		t.Fatalf("clipboard_read failed: %+v", rdRes)
	}
	// Tiered mode without approval_id must reject clipboard_write.
	wrDenied := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:    "c-cb-write-denied",
		ToolName:  "clipboard_write",
		Arguments: json.RawMessage(`{"text":"new text"}`),
	}, nil)
	if wrDenied.OK || wrDenied.ErrorCode != "approval_required" {
		t.Fatalf("expected approval_required in tiered mode without approval_id, got %+v", wrDenied)
	}
	// Allow-all mode writes clipboard and returns exact receipt summary "已复制到剪贴板".
	cfg.PermissionMode = protocol.ClientPermissionAllowAll
	wrOK := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:    "c-cb-write-ok",
		ToolName:  "clipboard_write",
		Arguments: json.RawMessage(`{"text":"new clipboard value"}`),
	}, nil)
	if !wrOK.OK || cb.text != "new clipboard value" || wrOK.Summary != "已复制到剪贴板" {
		t.Fatalf("unexpected clipboard_write allow_all result: %+v cb=%q", wrOK, cb.text)
	}

	// 4. open_resource protocol allowlist & sensitive file boundary checks.
	for _, badURL := range []string{"javascript:alert(1)", "file:///etc/passwd", "data:text/html,hi", "ftp://example.com"} {
		badRes := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
			CallID:    "c-open-bad",
			ToolName:  "open_resource",
			Arguments: json.RawMessage(fmt.Sprintf(`{"action":"url","target":%q}`, badURL)),
		}, nil)
		if badRes.OK || badRes.ErrorCode != "unsafe_url" {
			t.Fatalf("expected dangerous URL %q to be rejected with unsafe_url, got %+v", badURL, badRes)
		}
	}
	goodURLRes := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:    "c-open-url",
		ToolName:  "open_resource",
		Arguments: json.RawMessage(`{"action":"url","target":"https://docs.eloxt.cn/guide"}`),
	}, nil)
	if !goodURLRes.OK || len(opener.openedURLs) != 1 || opener.openedURLs[0] != "https://docs.eloxt.cn/guide" {
		t.Fatalf("expected https URL to open, got %+v urls=%v", goodURLRes, opener.openedURLs)
	}
	// Sensitive file (.env) inside authorized dir must still be blocked.
	envBlocked := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:    "c-open-env",
		ToolName:  "open_resource",
		Arguments: json.RawMessage(fmt.Sprintf(`{"action":"file","target":%q}`, envFile)),
	}, nil)
	if envBlocked.OK || envBlocked.ErrorCode != "path_denied" || !strings.Contains(envBlocked.ErrorMessage, "敏感文件") {
		t.Fatalf("expected .env blocked as sensitive file, got %+v", envBlocked)
	}
	// Valid file inside authorized dir succeeds.
	okFileRes := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:    "c-open-file",
		ToolName:  "open_resource",
		Arguments: json.RawMessage(fmt.Sprintf(`{"action":"file","target":%q}`, allowedFile)),
	}, nil)
	if !okFileRes.OK || len(opener.openedPaths) != 1 {
		t.Fatalf("expected authorized file to open, got %+v paths=%v", okFileRes, opener.openedPaths)
	}
}

func TestV24B_SSEUIBlocksTodoAndQuestionsStateTransitions(t *testing.T) {
	now := time.Now().UTC()
	var (
		seenClientInstanceID string
		answeredPayload      protocol.AnswerToolQuestionRequest
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/messages":
			var req protocol.SendMessageRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			seenClientInstanceID = req.ClientInstanceID
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SendMessageResponse{
				UserMessage: protocol.MessageDTO{
					ID: "u-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: req.Content, Status: protocol.MessageStatusCompleted, CreatedAt: now,
				},
				AssistantMessage: protocol.MessageDTO{
					ID: "a-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "", Status: protocol.MessageStatusStreaming, CreatedAt: now.Add(time.Millisecond),
				},
				RunID: "run-1",
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-1/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			writeSSE := func(ev protocol.SSEEventType, payload any) {
				b, _ := json.Marshal(protocol.SSEEnvelope{Event: ev, Data: payload})
				fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, string(b))
				if fl != nil {
					fl.Flush()
				}
			}
			writeSSE(protocol.SSEEventTodoUpdated, protocol.SSETodoUpdatedPayload{
				MessageID: "a-1",
				Items: []protocol.TodoItemDTO{
					{ID: "t1", Title: "分析需求", Status: protocol.TodoStatusCompleted},
					{ID: "t2", Title: "确认目标格式", Status: protocol.TodoStatusInProgress},
					{ID: "t3", Title: "生成图表", Status: protocol.TodoStatusPending},
				},
			})
			writeSSE(protocol.SSEEventUIBlockAdded, protocol.SSEUIBlockAddedPayload{
				MessageID: "a-1",
				Block: protocol.UIBlockDTO{
					BlockID: "blk_chart_1",
					Type:    protocol.UIBlockTypeChart,
					Title:   "季度营收",
					Chart: &protocol.UIChartSpec{
						ChartType: protocol.UIChartTypeBar,
						Title:     "季度营收",
						Labels:    []string{"Q1", "Q2"},
						Series:    []protocol.UIChartSeries{{Name: "营收", Values: []float64{120, 180}}},
					},
				},
			})
			q := &protocol.ToolQuestionDTO{
				ID:        "q-1",
				BotID:     "bot-1",
				MessageID: "a-1",
				Status:    protocol.ToolQuestionPending,
				Questions: []protocol.ToolQuestionItemDTO{
					{
						ID:     "qi-1",
						Prompt: "希望按哪个维度汇总？",
						Options: []protocol.ToolQuestionOptionDTO{
							{ID: "opt-month", Label: "按月", Recommended: true},
							{ID: "opt-quarter", Label: "按季度"},
						},
					},
				},
			}
			writeSSE(protocol.SSEEventQuestionRequired, protocol.SSEQuestionRequiredPayload{
				QuestionID: q.ID,
				MessageID:  "a-1",
				Question:   q,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/questions/q-1/answer":
			_ = json.NewDecoder(r.Body).Decode(&answeredPayload)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.QuestionDecisionResponse{
				RunID: "run-2",
				Question: protocol.ToolQuestionDTO{
					ID:        "q-1",
					BotID:     "bot-1",
					MessageID: "a-1",
					Status:    protocol.ToolQuestionAnswered,
					Answers:   answeredPayload.Answers,
				},
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-2/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			b, _ := json.Marshal(protocol.SSEEnvelope{
				Event: protocol.SSEEventDone,
				Data: protocol.SSEDonePayload{
					Message: protocol.MessageDTO{
						ID:        "a-1",
						BotID:     "bot-1",
						Seq:       2,
						Role:      protocol.MessageRoleAssistant,
						Content:   "已按月汇总完毕。",
						Status:    protocol.MessageStatusCompleted,
						CreatedAt: now.Add(time.Second),
						TodoItems: []protocol.TodoItemDTO{
							{ID: "t1", Title: "分析需求", Status: protocol.TodoStatusCompleted},
							{ID: "t2", Title: "确认目标格式", Status: protocol.TodoStatusCompleted},
							{ID: "t3", Title: "生成图表", Status: protocol.TodoStatusCompleted},
						},
					},
				},
			})
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", protocol.SSEEventDone, string(b))
			if fl != nil {
				fl.Flush()
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dbPath := filepath.Join(t.TempDir(), "sse_v24b.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	cli := NewClient(srv.URL, "dev-sse", secrets, srv.Client())
	_ = cli.SetTokens("tok-sse", time.Now().Add(time.Hour), "ref-sse")

	app := NewAppState(st, cli, secrets)
	defer app.Shutdown()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u-sse", Status: protocol.UserStatusActive})
	app.SetGate(GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u-sse", Name: "Fairy", AllowClientTools: true}})
	app.SetSelectedBotID("bot-1")

	if _, err := app.SendMessage(context.Background(), "bot-1", "分析季度数据", nil); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if seenClientInstanceID != app.ClientInstanceID() {
		t.Fatalf("expected SendMessage to carry ClientInstanceID=%q, got %q", app.ClientInstanceID(), seenClientInstanceID)
	}

	// Wait for question_required terminal event to release single-flight lock and populate UIBlocks/TodoItems/Questions.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if app.ActiveRunForBot("bot-1") == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if app.ActiveRunForBot("bot-1") != nil {
		t.Fatalf("expected question_required to terminate active run and release single-flight lock")
	}

	var asst protocol.MessageDTO
	for _, m := range app.Messages.Peek() {
		if m.ID == "a-1" {
			asst = m
		}
	}
	if len(asst.TodoItems) != 3 || len(asst.UIBlocks) != 1 || len(asst.Questions) != 1 {
		t.Fatalf("expected 3 todos, 1 ui_block, 1 pending question; got todos=%d blocks=%d questions=%d", len(asst.TodoItems), len(asst.UIBlocks), len(asst.Questions))
	}
	if asst.Questions[0].Status != protocol.ToolQuestionPending {
		t.Fatalf("expected pending question, got %s", asst.Questions[0].Status)
	}

	// Answer the question -> resumes run-2 -> done.
	decResp, err := app.AnswerToolQuestion(context.Background(), asst.Questions[0], []protocol.ToolQuestionAnswerDTO{
		{QuestionID: "qi-1", SelectedOptionIDs: []string{"opt-month"}},
	})
	if err != nil || decResp.Question.Status != protocol.ToolQuestionAnswered {
		t.Fatalf("AnswerToolQuestion failed: resp=%+v err=%v", decResp, err)
	}
	if answeredPayload.ClientInstanceID != app.ClientInstanceID() {
		t.Fatalf("expected AnswerToolQuestion to carry ClientInstanceID=%q, got %q", app.ClientInstanceID(), answeredPayload.ClientInstanceID)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if app.ActiveRunForBot("bot-1") == nil {
			for _, m := range app.Messages.Peek() {
				if m.ID == "a-1" && m.Status == protocol.MessageStatusCompleted {
					asst = m
				}
			}
			if asst.Status == protocol.MessageStatusCompleted {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if asst.Status != protocol.MessageStatusCompleted || asst.Content != "已按月汇总完毕。" {
		t.Fatalf("expected resumed completed message, got %+v", asst)
	}
}

func TestV24B_HardeningURLUserinfoJPEGCapGhostFilterAndLogoutCleanup(t *testing.T) {
	// 1. ValidateOpenResourceURL rejects userinfo spoofing and dangerous schemes.
	for _, bad := range []string{
		"https://trusted.com@evil.com/path",
		"http://user:pass@evil.com",
		"vbscript:msgbox(1)",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"data:text/html,<h1>x</h1>",
	} {
		if _, err := clienttools.ValidateOpenResourceURL(bad); err == nil {
			t.Fatalf("expected ValidateOpenResourceURL to reject %q", bad)
		}
	}
	if _, err := clienttools.ValidateOpenResourceURL("https://docs.eloxt.cn/guide?v=1"); err != nil {
		t.Fatalf("expected valid https URL accepted, got %v", err)
	}

	// 2. ResizeImageToJPEG enforces MaxCapturedImageBytes even on large high-entropy noise images.
	noisy := image.NewRGBA(image.Rect(0, 0, 1200, 4800))
	var seed uint32 = 0x12345678
	for y := 0; y < 4800; y++ {
		for x := 0; x < 1200; x++ {
			seed = seed*1664525 + 1013904223
			noisy.SetRGBA(x, y, color.RGBA{
				R: uint8(seed >> 24),
				G: uint8(seed >> 16),
				B: uint8(seed >> 8),
				A: 255,
			})
		}
	}
	jpegBytes, err := clienttools.ResizeImageToJPEG(noisy, clienttools.MaxCapturedImageWidth, 95)
	if err != nil {
		t.Fatalf("ResizeImageToJPEG high-entropy image failed: %v", err)
	}
	if len(jpegBytes) == 0 || len(jpegBytes) > clienttools.MaxCapturedImageBytes {
		t.Fatalf("expected JPEG size in (0, %d], got %d", clienttools.MaxCapturedImageBytes, len(jpegBytes))
	}

	// 3. isGhostEmptyFailedAssistant preserves messages with UIBlocks, TodoItems, or Questions.
	baseFailed := protocol.MessageDTO{
		ID:     "m-ghost",
		Role:   protocol.MessageRoleAssistant,
		Status: protocol.MessageStatusFailed,
	}
	if !isGhostEmptyFailedAssistant(baseFailed) {
		t.Fatalf("expected empty failed assistant message to be detected as ghost")
	}
	withBlock := baseFailed
	withBlock.UIBlocks = []protocol.UIBlockDTO{{BlockID: "b1", Type: protocol.UIBlockTypeChart}}
	if isGhostEmptyFailedAssistant(withBlock) {
		t.Fatalf("failed assistant with UIBlocks must NOT be treated as empty ghost")
	}
	withTodo := baseFailed
	withTodo.TodoItems = []protocol.TodoItemDTO{{ID: "t1", Title: "Step 1", Status: protocol.TodoStatusCompleted}}
	if isGhostEmptyFailedAssistant(withTodo) {
		t.Fatalf("failed assistant with TodoItems must NOT be treated as empty ghost")
	}
	withQ := baseFailed
	withQ.Questions = []protocol.ToolQuestionDTO{{ID: "q1", Status: protocol.ToolQuestionPending}}
	if isGhostEmptyFailedAssistant(withQ) {
		t.Fatalf("failed assistant with Questions must NOT be treated as empty ghost")
	}

	// 4. Logout clears QuestionBusyIDs, resets LocalTools to defaults, and clears ClientToolsConnected.
	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "logout_v24b.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	app := NewAppState(st, NewClient("http://127.0.0.1:1", "", secrets, nil), secrets)
	app.mu.Lock()
	app.cachedUserID = "u-logout"
	app.questionInFlight["q-busy"] = true
	app.cachedLocalTools = LocalToolsConfig{
		PermissionMode:     protocol.ClientPermissionAllowAll,
		AllowScreenCapture: true,
		AllowClipboard:     true,
	}
	app.mu.Unlock()
	app.QuestionBusyIDs.Set(map[string]bool{"q-busy": true})
	app.LocalTools.Set(LocalToolsConfig{
		PermissionMode:     protocol.ClientPermissionAllowAll,
		AllowScreenCapture: true,
	})
	app.ClientToolsConnected.Set(true)

	app.Logout(context.Background(), false)

	if len(app.QuestionBusyIDs.Peek()) != 0 {
		t.Fatalf("expected QuestionBusyIDs cleared on Logout")
	}
	if app.ClientToolsConnected.Peek() {
		t.Fatalf("expected ClientToolsConnected=false on Logout")
	}
	if got := app.LocalTools.Peek(); got.PermissionMode != protocol.ClientPermissionTiered || got.AllowScreenCapture {
		t.Fatalf("expected LocalTools reset to defaults on Logout, got %+v", got)
	}
}

// TestV24B_ApprovalProgressEventAndClearUserDataLocalTools verifies P2-4 (desktop consumption
// of UserEventApprovalProgress + cleanup on terminal approval status) and P2-6 (ClearUserData
// & HandleAccountRevoked wiping local_tool_settings in SQLite).
func TestV24B_ApprovalProgressEventAndClearUserDataLocalTools(t *testing.T) {
	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "p24_p26.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	// P2-6: Save custom local_tool_settings for user-revoked and user-keep.
	customCfg := LocalToolsConfig{
		PermissionMode:     protocol.ClientPermissionAllowAll,
		AllowScreenCapture: true,
		AllowClipboard:     true,
		AllowShellExec:     true,
		AuthorizedDirs:     []string{"/tmp/secret-dir"},
	}
	if err := st.SaveLocalToolsConfig("user-revoked", customCfg); err != nil {
		t.Fatalf("SaveLocalToolsConfig user-revoked: %v", err)
	}
	if err := st.SaveLocalToolsConfig("user-keep", customCfg); err != nil {
		t.Fatalf("SaveLocalToolsConfig user-keep: %v", err)
	}

	secrets := NewMemorySecretStore()
	app := NewAppState(st, NewClient("http://127.0.0.1:1", "", secrets, nil), secrets)
	defer app.Shutdown()
	app.SetCurrentUser(&protocol.UserDTO{ID: "user-revoked", Status: protocol.UserStatusActive})
	app.SetGate(GateReady)

	// P2-4: Handle UserEventApprovalProgress and verify ApprovalProgress signal updates.
	progPayload, _ := json.Marshal(protocol.ApprovalProgressEventData{
		BotID:      "bot-1",
		MessageID:  "msg-1",
		ApprovalID: "appr-live-1",
		ToolName:   "clipboard_write",
		Status:     "running",
		Message:    "正在写入剪贴板…",
		OutputTail: "step 2/3",
		ElapsedMs:  120,
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{
		Event:  protocol.UserEventApprovalProgress,
		UserID: "user-revoked",
	}, progPayload)

	gotProg, ok := app.ApprovalProgress.Peek()["appr-live-1"]
	if !ok || gotProg.Message != "正在写入剪贴板…" || gotProg.OutputTail != "step 2/3" {
		t.Fatalf("P2-4 violation: expected live ApprovalProgress recorded, got ok=%v prog=%+v", ok, gotProg)
	}

	// Terminal approval_updated clears ApprovalProgress for that card.
	updPayload, _ := json.Marshal(protocol.ApprovalUpdatedEventData{
		BotID:     "bot-1",
		MessageID: "msg-1",
		Approval: protocol.ToolApprovalDTO{
			ID:        "appr-live-1",
			BotID:     "bot-1",
			MessageID: "msg-1",
			Status:    protocol.ToolApprovalSucceeded,
		},
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{
		Event:  protocol.UserEventApprovalUpdated,
		UserID: "user-revoked",
	}, updPayload)
	if _, still := app.ApprovalProgress.Peek()["appr-live-1"]; still {
		t.Fatalf("expected ApprovalProgress cleared when approval transitions to succeeded")
	}

	// P2-6: HandleAccountRevoked calls ClearUserData -> wipes local_tool_settings for user-revoked ONLY.
	app.HandleAccountRevoked(protocol.ErrAccountDisabled, "disabled")
	reloadedRevoked, err := st.LoadLocalToolsConfig("user-revoked")
	if err != nil {
		t.Fatalf("LoadLocalToolsConfig user-revoked: %v", err)
	}
	if reloadedRevoked.PermissionMode != protocol.ClientPermissionTiered || reloadedRevoked.AllowScreenCapture || reloadedRevoked.AllowShellExec || len(reloadedRevoked.AuthorizedDirs) != 0 {
		t.Fatalf("P2-6 violation: expected user-revoked local_tool_settings wiped on ClearUserData, got %+v", reloadedRevoked)
	}
	reloadedKeep, err := st.LoadLocalToolsConfig("user-keep")
	if err != nil {
		t.Fatalf("LoadLocalToolsConfig user-keep: %v", err)
	}
	if reloadedKeep.PermissionMode != protocol.ClientPermissionAllowAll || !reloadedKeep.AllowShellExec {
		t.Fatalf("expected other user's local_tool_settings preserved, got %+v", reloadedKeep)
	}
}

func TestV24C_Round2Alignment_StoppedIgnoresLateProgressAndToggleShellKillsActive(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v24c_r2.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	app := NewAppState(st, NewClient("http://127.0.0.1:1", "dev-r2", NewMemorySecretStore(), nil), NewMemorySecretStore())
	defer app.Shutdown()

	app.setCachedUserID("user-r2")
	app.cachedBotMessages["bot-1"] = []protocol.MessageDTO{{
		ID:    "msg-1",
		BotID: "bot-1",
		Approvals: []protocol.ToolApprovalDTO{{
			ID:        "appr-sh-stop",
			BotID:     "bot-1",
			MessageID: "msg-1",
			ToolName:  "shell_exec",
			Status:    protocol.ToolApprovalExecuting,
		}},
	}}

	// 1. Live UserEventApprovalProgress updates AppState.ApprovalProgress.
	livePayload, _ := json.Marshal(protocol.ApprovalProgressEventData{
		BotID:      "bot-1",
		MessageID:  "msg-1",
		ApprovalID: "appr-sh-stop",
		ToolName:   "shell_exec",
		Status:     "running",
		OutputTail: "LIVE_STREAM_LINE_1",
		ElapsedMs:  400,
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{
		Event:  protocol.UserEventApprovalProgress,
		UserID: "user-r2",
	}, livePayload)
	snap, ok := app.ApprovalProgressFor("appr-sh-stop")
	if !ok || snap.OutputTail != "LIVE_STREAM_LINE_1" || snap.ElapsedMs != 400 {
		t.Fatalf("expected live shell progress recorded, got ok=%v snap=%+v", ok, snap)
	}

	// 2. Approval transitions to stopped via UserEventApprovalUpdated -> progress cleared.
	stopPayload, _ := json.Marshal(protocol.ApprovalUpdatedEventData{
		BotID:     "bot-1",
		MessageID: "msg-1",
		Approval: protocol.ToolApprovalDTO{
			ID:            "appr-sh-stop",
			BotID:         "bot-1",
			MessageID:     "msg-1",
			ToolName:      "shell_exec",
			Status:        protocol.ToolApprovalStopped,
			ResultSummary: "已手动停止",
		},
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{
		Event:  protocol.UserEventApprovalUpdated,
		UserID: "user-r2",
	}, stopPayload)
	if _, still := app.ApprovalProgressFor("appr-sh-stop"); still {
		t.Fatalf("expected ApprovalProgress cleared on stopped transition")
	}

	// 3. P2-4: Late-arriving UserEventApprovalProgress for the stopped approval MUST be ignored.
	latePayload, _ := json.Marshal(protocol.ApprovalProgressEventData{
		BotID:      "bot-1",
		MessageID:  "msg-1",
		ApprovalID: "appr-sh-stop",
		ToolName:   "shell_exec",
		Status:     "running",
		OutputTail: "STALE_LATE_LINE_AFTER_STOP",
		ElapsedMs:  1200,
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{
		Event:  protocol.UserEventApprovalProgress,
		UserID: "user-r2",
	}, latePayload)
	if _, resurrected := app.ApprovalProgressFor("appr-sh-stop"); resurrected {
		t.Fatalf("P2-4 violation: late UserEventApprovalProgress resurrected stopped approval progress")
	}
	if !app.isApprovalStoppedLocally("bot-1", "msg-1", "appr-sh-stop") {
		t.Fatalf("expected approval to remain in stopped terminal status")
	}

	// 4. P1-2: Turning off AllowShellExec in UpdateLocalToolsConfig immediately terminates active local shell processes.
	if runtime.GOOS != "windows" {
		workDir := filepath.Join(t.TempDir(), "shwork")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := app.UpdateLocalToolsConfig(func(cfg *LocalToolsConfig) {
			cfg.PermissionMode = protocol.ClientPermissionAllowAll
			cfg.AllowShellExec = true
			cfg.AuthorizedDirs = []string{workDir}
		}); err != nil {
			t.Fatalf("enable AllowShellExec: %v", err)
		}

		exec := clienttools.NewExecutor(func() clienttools.ConfigSnapshot {
			app.mu.RLock()
			cfg := app.cachedLocalTools.Clone()
			app.mu.RUnlock()
			return cfg.toExecutorSnapshot()
		}, clienttools.Dependencies{})
		app.mu.Lock()
		app.wsExec = exec
		app.mu.Unlock()

		argsRaw, _ := json.Marshal(map[string]any{"command": "sleep 20", "background": true})
		bgRes := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
			CallID:        "bg-toggle-off",
			ApprovalID:    "appr-bg-toggle",
			ApprovalToken: "tok-bg-toggle",
			ToolName:      "shell_exec",
			Arguments:     argsRaw,
		}, nil)
		if !bgRes.OK || app.ActiveLocalShellCount() != 1 {
			t.Fatalf("expected 1 active bg shell before toggle-off, res=%+v count=%d", bgRes, app.ActiveLocalShellCount())
		}

		if err := app.UpdateLocalToolsConfig(func(cfg *LocalToolsConfig) {
			cfg.AllowShellExec = false
		}); err != nil {
			t.Fatalf("disable AllowShellExec: %v", err)
		}
		if got := app.ActiveLocalShellCount(); got != 0 {
			t.Fatalf("P1-2 violation: expected 0 active local shells after disabling AllowShellExec, got %d", got)
		}

		// 5. Round 2 P0-2: Clearing AuthorizedDirs to empty while AllowShellExec=true flips Caps.ShellExec=false
		// and immediately terminates active local shells.
		workDir2 := filepath.Join(t.TempDir(), "Projects")
		workDir3 := filepath.Join(t.TempDir(), "sub", "Projects")
		if err := os.MkdirAll(workDir2, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(workDir3, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workDir2, "a.txt"), []byte("a"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workDir3, "b.txt"), []byte("b"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := app.UpdateLocalToolsConfig(func(cfg *LocalToolsConfig) {
			cfg.PermissionMode = protocol.ClientPermissionAllowAll
			cfg.AllowShellExec = true
			cfg.AuthorizedDirs = []string{workDir2, workDir3}
		}); err != nil {
			t.Fatalf("re-enable shell with 2 dirs: %v", err)
		}
		if caps := app.CurrentClientCapabilities(); !caps.ShellExec || caps.AuthorizedDirCount != 2 {
			t.Fatalf("expected ShellExec=true with 2 dirs, got %+v", caps)
		}
		// P1-1: ResolveAuthorizedPathForReveal resolves disambiguated aliases.
		rA, err := app.ResolveAuthorizedPathForReveal("Projects/a.txt")
		if err != nil {
			t.Fatalf("ResolveAuthorizedPathForReveal Projects/a.txt: %v", err)
		}
		rB, err := app.ResolveAuthorizedPathForReveal("Projects (2)/b.txt")
		if err != nil {
			t.Fatalf("ResolveAuthorizedPathForReveal Projects (2)/b.txt: %v", err)
		}
		if rA == rB {
			t.Fatalf("expected distinct real paths for Projects vs Projects (2), got %q", rA)
		}

		bgRes2 := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
			CallID:        "bg-clear-dirs",
			ApprovalID:    "appr-bg-clear",
			ApprovalToken: "tok-bg-clear",
			ToolName:      "shell_exec",
			Arguments:     argsRaw,
		}, nil)
		if !bgRes2.OK || app.ActiveLocalShellCount() != 1 {
			t.Fatalf("expected 1 active bg shell before clearing dirs, res=%+v count=%d", bgRes2, app.ActiveLocalShellCount())
		}
		if err := app.UpdateLocalToolsConfig(func(cfg *LocalToolsConfig) {
			cfg.AuthorizedDirs = nil
		}); err != nil {
			t.Fatalf("clear AuthorizedDirs: %v", err)
		}
		if caps := app.CurrentClientCapabilities(); caps.ShellExec || caps.AuthorizedDirCount != 0 {
			t.Fatalf("P0-2 violation: expected ShellExec=false when AuthorizedDirs is empty, got %+v", caps)
		}
		if got := app.ActiveLocalShellCount(); got != 0 {
			t.Fatalf("P0-2 violation: expected 0 active local shells after clearing AuthorizedDirs, got %d", got)
		}
	}
}
