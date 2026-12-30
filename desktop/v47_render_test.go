package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

type fakeMainWindow struct {
	mu         sync.Mutex
	visible    bool
	showCalls  int
	focusCalls int
	hideCalls  int
}

func (f *fakeMainWindow) Show() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.visible = true
	f.showCalls++
}

func (f *fakeMainWindow) Focus() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.focusCalls++
}

func (f *fakeMainWindow) Hide() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.visible = false
	f.hideCalls++
}

func (f *fakeMainWindow) IsVisible() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.visible
}

func (f *fakeMainWindow) IsFocused() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.visible
}

type fakeV47StandaloneWin struct {
	mu        sync.Mutex
	destroyed bool
	onClosed  func()
}

func (w *fakeV47StandaloneWin) Show()           {}
func (w *fakeV47StandaloneWin) Focus()          {}
func (w *fakeV47StandaloneWin) SetTitle(string) {}
func (w *fakeV47StandaloneWin) IsDestroyed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.destroyed
}
func (w *fakeV47StandaloneWin) Close() {
	w.mu.Lock()
	already := w.destroyed
	w.destroyed = true
	cb := w.onClosed
	w.mu.Unlock()
	if !already && cb != nil {
		cb()
	}
}

func makeV47TestPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 12, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeV47TestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 12, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 60, G: 110, B: 230, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeV47TestWebP() []byte {
	// Genuine 1x1 VP8 WebP image (decodable by golang.org/x/image/webp)
	return []byte{
		0x52, 0x49, 0x46, 0x46, 0x24, 0x00, 0x00, 0x00,
		0x57, 0x45, 0x42, 0x50, 0x56, 0x50, 0x38, 0x20,
		0x18, 0x00, 0x00, 0x00, 0x30, 0x01, 0x00, 0x9d,
		0x01, 0x2a, 0x01, 0x00, 0x01, 0x00, 0x02, 0x00,
		0x34, 0x25, 0xa4, 0x00, 0x03, 0x70, 0x00, 0xfe,
		0xfb, 0xfd, 0x50, 0x00,
	}
}

func TestV47ParseServerFlag(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{nil, ""},
		{[]string{"-psn_0_12345"}, ""},
		{[]string{"--server", "http://127.0.0.1:18080"}, "http://127.0.0.1:18080"},
		{[]string{"-psn_0_99", "--server=https://preview.fairy.example/"}, "https://preview.fairy.example/"},
		{[]string{"-server", "http://localhost:8080"}, "http://localhost:8080"},
		{[]string{"-server=http://localhost:8081"}, "http://localhost:8081"},
	}
	for _, tc := range cases {
		if got := parseServerFlag(tc.args); got != tc.want {
			t.Fatalf("parseServerFlag(%v) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestV47WindowCloseHideDockReopenExplicitQuitAndStandalone(t *testing.T) {
	sh := newTestShell(t)
	sh.App.Bots.Set([]protocol.BotDTO{{ID: "bot-1", Name: "Fairy", IsDefault: true}})
	ds := NewDesktopShell(sh)
	ds.onShowApp = func() {}
	ds.onQuitApp = func() {}
	win := &fakeMainWindow{visible: true}
	ds.AttachMainWindowHandle(win)

	// 1. Clicking close button (non-quit) MUST intercept close and hide main window
	if intercepted := ds.HandleMainWindowClose(false); !intercepted {
		t.Fatalf("expected non-quit main window close to be intercepted")
	}
	if ds.IsMainWindowVisible() || win.IsVisible() || win.hideCalls != 1 {
		t.Fatalf("expected main window hidden after close interception: visible=%v hideCalls=%d", win.IsVisible(), win.hideCalls)
	}

	// 2. Clicking Dock icon (macOS OnActivate) MUST bring main window back and focus it
	ds.HandleDockReopen(false)
	if !ds.IsMainWindowVisible() || !win.IsVisible() || win.showCalls != 1 || win.focusCalls != 1 {
		t.Fatalf("expected Dock reopen to show & focus main window: visible=%v show=%d focus=%d", win.IsVisible(), win.showCalls, win.focusCalls)
	}

	// 3. Global shortcut toggle hides when visible, shows & focuses when hidden
	ds.ToggleWindow()
	if win.IsVisible() || win.hideCalls != 2 {
		t.Fatalf("expected ToggleWindow to hide visible window")
	}
	ds.ToggleWindow()
	if !win.IsVisible() || win.showCalls != 2 || win.focusCalls != 2 {
		t.Fatalf("expected ToggleWindow to show & focus hidden window")
	}

	// 4. Standalone bot window close only closes standalone window without hiding or quitting main app
	mgr := NewStandaloneWindowManager(sh)
	var created *fakeV47StandaloneWin
	mgr.Factory = func(_ mygo.WindowOptions, onClosed func()) StandaloneWindowHandle {
		created = &fakeV47StandaloneWin{onClosed: onClosed}
		return created
	}
	if !mgr.OpenOrFocus("bot-1") || created == nil {
		t.Fatalf("expected standalone window created for bot-1")
	}
	created.Close()
	if !created.IsDestroyed() {
		t.Fatalf("expected standalone window destroyed")
	}
	if !win.IsVisible() || ds.IsExplicitQuit() {
		t.Fatalf("closing standalone bot window must not hide or quit main app")
	}

	// 5. Explicit Quit (Cmd+Q / Menu Quit / Tray Quit) allows main window close cleanly
	ds.MarkExplicitQuit(true)
	if intercepted := ds.HandleMainWindowClose(false); intercepted {
		t.Fatalf("expected explicit quit to allow main window close without interception")
	}
	ds.MarkExplicitQuit(false)
	if intercepted := ds.HandleMainWindowClose(true); intercepted {
		t.Fatalf("expected OS/App quitting=true to allow main window close without interception")
	}

	// 6. P1-4: Valid 32x32 PNG tray icon + platform/trayAvailable close policy
	iconBytes := trayIconPNG()
	cfg, err := png.DecodeConfig(bytes.NewReader(iconBytes))
	if err != nil || cfg.Width != 32 || cfg.Height != 32 {
		t.Fatalf("expected valid 32x32 PNG trayIconPNG(), got %dx%d err=%v", cfg.Width, cfg.Height, err)
	}
	// macOS without tray still intercepts close (Dock can reopen)
	ds.SetPlatformOS("darwin")
	ds.SetTrayAvailable(false)
	win.Show()
	if !ds.HandleMainWindowClose(false) || ds.ShouldQuitOnWindowAllClosed() {
		t.Fatal("macOS should still hide to Dock even if tray is unavailable")
	}
	// Windows / Linux WITH tray intercepts close (tray can reopen)
	for _, osName := range []string{"windows", "linux"} {
		ds.SetPlatformOS(osName)
		ds.SetTrayAvailable(true)
		win.Show()
		if !ds.HandleMainWindowClose(false) || ds.ShouldQuitOnWindowAllClosed() {
			t.Fatalf("%s with tray available should intercept close and hide to tray", osName)
		}
		// Windows / Linux WITHOUT tray MUST allow close cleanly (no unrecoverable zombie process)
		ds.SetTrayAvailable(false)
		win.Show()
		if ds.HandleMainWindowClose(false) || !ds.ShouldQuitOnWindowAllClosed() {
			t.Fatalf("%s without tray must allow close and quit on all windows closed", osName)
		}
	}
}

func TestHeadlessV47AuthZeroCardZeroTabZeroServerURL(t *testing.T) {
	var resetCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/auth/reset-password" {
			resetCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v47_auth_ui.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v47-auth", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1200, 800)

	// Verify pure flat Light (#FFFFFF) & Dark (#141414) zero-card canvas (no card container box)
	_ = app.SetAppearance("light")
	uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	tt.Frame()
	lightImg := tt.Image()
	bgCorner := lightImg.RGBAAt(20, 400)
	bgNearCenter := lightImg.RGBAAt(420, 260)
	if bgCorner.R != 0xFF || bgCorner.G != 0xFF || bgCorner.B != 0xFF || bgCorner != bgNearCenter {
		t.Fatalf("V4.7 Light login canvas must be pure flat #FFFFFF with zero card, corner=%v nearCenter=%v", bgCorner, bgNearCenter)
	}

	// Default Login view: zero tabs, zero server URL
	for _, want := range []string{"登录 Fairy", "邮箱", "密码", "登录", "去注册", "使用重置口令"} {
		if !tt.HasText(want) {
			t.Fatalf("V4.7 Login view missing %q, texts=%v", want, tt.Texts())
		}
	}
	for _, forbidden := range []string{"服务器地址", "更改", "fairy.eloxt.cn", "127.0.0.1", "注册", "重置"} {
		// Note: "去注册" / "使用重置口令" are allowed text links; exact tab labels "注册"/"重置" must NOT exist
		if forbidden == "注册" || forbidden == "重置" {
			if _, ok := tt.Find(forbidden); ok {
				t.Fatalf("V4.7 Login view must NOT render segmented tab %q", forbidden)
			}
			continue
		}
		if tt.HasText(forbidden) {
			t.Fatalf("V4.7 Login view must NOT render %q, texts=%v", forbidden, tt.Texts())
		}
	}

	// Password visibility toggle works
	if err := tt.Click("显示密码"); err != nil {
		t.Fatalf("click 显示密码: %v", err)
	}
	tt.Frame()
	if !tt.HasText("隐藏密码") {
		t.Fatalf("expected 隐藏密码 after toggling password visibility, texts=%v", tt.Texts())
	}

	// Switch to standalone Register view via text link
	if err := tt.Click("去注册"); err != nil {
		t.Fatalf("click 去注册: %v", err)
	}
	tt.Frame()
	if !tt.HasText("创建账号") || !tt.HasText("提交注册") || !tt.HasText("返回登录") {
		t.Fatalf("expected standalone Register view, texts=%v", tt.Texts())
	}
	if tt.HasText("服务器地址") {
		t.Fatalf("Register view must NOT show server URL")
	}

	// Return to Login, then switch to standalone Reset view
	if err := tt.Click("返回登录"); err != nil {
		t.Fatalf("click 返回登录: %v", err)
	}
	tt.Frame()
	if err := tt.Click("使用重置口令"); err != nil {
		t.Fatalf("click 使用重置口令: %v", err)
	}
	tt.Frame()
	if !tt.HasText("重置密码") || !tt.HasText("一次性重置口令") || !tt.HasText("返回登录") {
		t.Fatalf("expected standalone Reset view, texts=%v", tt.Texts())
	}

	// Submit valid reset -> automatically returns to Login view with success notice
	_ = tt.Click("邮箱")
	tt.Type("zane@fairy.test")
	_ = tt.Click("一次性重置口令")
	tt.Type("RESET-CODE-123")
	_ = tt.Click("新密码")
	tt.Type("NewPassword123!")
	_ = tt.Click("确认新密码")
	tt.Type("NewPassword123!")
	tt.Frame()
	if err := tt.Click("重置密码"); err != nil {
		t.Fatalf("click 重置密码: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("密码已重置，请使用新密码登录") && tt.HasText("登录 Fairy") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if resetCalls.Load() != 1 || !tt.HasText("密码已重置，请使用新密码登录") {
		t.Fatalf("expected reset to succeed and return to Login view with notice, calls=%d texts=%v", resetCalls.Load(), tt.Texts())
	}

	// Pending / Rejected / Disabled gate views: zero card, zero server URL
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Email: "u@fairy.test", Nickname: "Waiter", Status: protocol.UserStatusPending})
	app.Gate.Set(model.GatePending)
	tt.Frame()
	if !tt.HasText("等待管理员审核") || !tt.HasText("刷新状态") || tt.HasText("服务器地址") {
		t.Fatalf("unexpected Pending gate view, texts=%v", tt.Texts())
	}

	app.Gate.Set(model.GateRejected)
	tt.Frame()
	if !tt.HasText("注册申请未通过") || !tt.HasText("返回登录") || tt.HasText("服务器地址") {
		t.Fatalf("unexpected Rejected gate view, texts=%v", tt.Texts())
	}

	app.Gate.Set(model.GateDisabled)
	tt.Frame()
	if !tt.HasText("账号已停用") || !tt.HasText("返回登录") || tt.HasText("服务器地址") {
		t.Fatalf("unexpected Disabled gate view, texts=%v", tt.Texts())
	}

	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestHeadlessV47FirstOpenInspectorCollapsedAndDefaultFairyProtected(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID: "u1", Email: "zane@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-fairy", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, UpdatedAt: now},
	})
	sh.App.SelectedBotID.Set("bot-fairy")
	sh.App.Gate.Set(model.GateReady)

	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)

	// 1. First open MUST default InspectorOpen = false
	if sh.InspectorOpen.Peek() {
		t.Fatalf("V4.7 first open must default InspectorOpen=false")
	}
	if tt.HasText("记忆容量") {
		t.Fatalf("Inspector must stay collapsed on first open, texts=%v", tt.Texts())
	}

	// 2. Clicking centered Bot pill toggles Inspector open -> protected Fairy hides delete button
	if err := tt.Click("切换右侧详情"); err != nil {
		t.Fatalf("click 切换右侧详情: %v", err)
	}
	tt.Advance(260 * time.Millisecond)
	if !sh.InspectorOpen.Peek() {
		t.Fatalf("expected InspectorOpen=true after clicking centered Bot pill")
	}
	if err := tt.Click("助手设置"); err != nil {
		t.Fatalf("click 助手设置: %v", err)
	}
	tt.Frame()
	if tt.HasText("删除助手") {
		t.Fatalf("default Fairy bot must be protected and hide 删除助手, texts=%v", tt.Texts())
	}
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestHeadlessV47SettingsAccountAvatarPasswordSessionsAndSlimGeneral(t *testing.T) {
	pngData := makeV47TestPNG(t, 22, 154, 86)
	jpgData := makeV47TestJPEG(t)
	webpData := makeV47TestWebP()
	tmpDir := t.TempDir()
	pngPath := filepath.Join(tmpDir, "avatar.png")
	jpgPath := filepath.Join(tmpDir, "avatar.jpg")
	webpPath := filepath.Join(tmpDir, "avatar.webp")
	svgPath := filepath.Join(tmpDir, "bad.svg")
	hugePath := filepath.Join(tmpDir, "huge.png")
	_ = os.WriteFile(pngPath, pngData, 0o600)
	_ = os.WriteFile(jpgPath, jpgData, 0o600)
	_ = os.WriteFile(webpPath, webpData, 0o600)
	_ = os.WriteFile(svgPath, []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), 0o600)
	_ = os.WriteFile(hugePath, bytes.Repeat([]byte{0x41}, protocol.MaxUserAvatarBytes+10), 0o600)

	// Confirm ui.DecodeBitmap decodes PNG, JPEG, and WebP cleanly (via blank webp import)
	for name, data := range map[string][]byte{"png": pngData, "jpeg": jpgData, "webp": webpData} {
		bmp, err := ui.DecodeBitmap(data)
		if err != nil || bmp == nil {
			t.Fatalf("ui.DecodeBitmap(%s) failed: bmp=%v err=%v", name, bmp, err)
		}
	}

	var mu sync.Mutex
	var avatarVer int
	var changePwdCalls atomic.Int32
	var logoutAllCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/v1/me/avatar":
			_, _ = io.ReadAll(r.Body)
			mu.Lock()
			avatarVer++
			url := "/v1/me/avatar?v=" + string(rune('0'+avatarVer))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.UserDTO{
					ID: "u1", Email: "zane@fairy.test", Nickname: "Zane",
					Role: protocol.RoleOwner, Status: protocol.UserStatusActive, AvatarURL: url,
				},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/me/avatar":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.UserDTO{
					ID: "u1", Email: "zane@fairy.test", Nickname: "Zane",
					Role: protocol.RoleOwner, Status: protocol.UserStatusActive, AvatarURL: "",
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/change-password":
			var req protocol.ChangePasswordRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.CurrentPassword != "OldPass123!" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid current password"})
				return
			}
			changePwdCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.ChangePasswordResponse{OK: true, RevokedOtherSessions: 1},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/logout-all":
			logoutAllCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v47_settings.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v47-settings", secrets, srv.Client())
	_ = client.SetTokens("tok-a", time.Now().Add(time.Hour), "tok-r")
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

	app.CurrentUser.Set(&protocol.UserDTO{
		ID: "u1", Email: "zane@fairy.test", Nickname: "Zane",
		Role: protocol.RoleOwner, Status: protocol.UserStatusActive,
	})
	app.Bots.Set([]protocol.BotDTO{
		{ID: "bot-fairy", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true},
	})
	app.SelectedBotID.Set("bot-fairy")
	app.Gate.Set(model.GateReady)

	var nextPickPath atomic.Value
	nextPickPath.Store(pngPath)
	sh.PickAvatarFile = func() (string, error) {
		p, _ := nextPickPath.Load().(string)
		return p, nil
	}

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 880)

	// 1. Open Settings -> default tab MUST be SettingsTabGeneral (V2.20 5-item nav: 通用/账号/记忆/用量/权限), then switch to 账号
	sh.ActiveRoute.Set(RouteSettings)
	tt.Frame()
	if sh.SettingsTab.Peek() != SettingsTabGeneral {
		t.Fatalf("expected default SettingsTabGeneral, got %d", sh.SettingsTab.Peek())
	}
	sh.SettingsTab.Set(SettingsTabAccount)
	tt.Frame()
	for _, want := range []string{"通用", "账号", "记忆", "用量", "权限", "个人资料", "上传头像", "登录安全", "修改密码…", "设备会话", "退出当前设备", "退出全部设备"} {
		if !tt.HasText(want) {
			t.Fatalf("Settings -> 账号 missing %q, texts=%v", want, tt.Texts())
		}
	}

	// 2. Upload valid PNG -> button switches to 更换头像, 移除头像 appears, UserAvatar updated
	if err := tt.Click("上传头像"); err != nil {
		t.Fatalf("click 上传头像: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("更换头像") && tt.HasText("移除头像") && len(app.UserAvatar.Peek().Data) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("更换头像") || !tt.HasText("移除头像") {
		t.Fatalf("expected 更换头像 & 移除头像 after PNG upload, texts=%v", tt.Texts())
	}

	// Verify sidebar expanded & 88px compact rail both render custom avatar cleanly without panicking
	sh.ActiveRoute.Set(RouteChat)
	tt.Frame()
	if !tt.HasText("侧栏用户头像") {
		t.Fatalf("expected 侧栏用户头像 in expanded sidebar")
	}
	_ = app.SetSidebarCompact(true)
	tt.Frame()
	if !tt.HasText("侧栏用户头像") {
		t.Fatalf("expected 侧栏用户头像 in 88px compact rail")
	}
	_ = app.SetSidebarCompact(false)

	// Return to Settings -> 账号: reject oversized file & invalid SVG with friendly error
	sh.ActiveRoute.Set(RouteSettings)
	tt.Frame()
	nextPickPath.Store(hugePath)
	if err := tt.Click("更换头像"); err != nil {
		t.Fatalf("click 更换头像 (huge): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("头像文件大小不能超过 2 MB") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("头像文件大小不能超过 2 MB") {
		t.Fatalf("expected friendly size limit error, texts=%v", tt.Texts())
	}

	nextPickPath.Store(svgPath)
	if err := tt.Click("更换头像"); err != nil {
		t.Fatalf("click 更换头像 (svg): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("仅支持 PNG、JPEG 或 WebP 格式的有效图片") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("仅支持 PNG、JPEG 或 WebP 格式的有效图片") {
		t.Fatalf("expected friendly invalid-format error, texts=%v", tt.Texts())
	}

	// Remove avatar -> reverts to 上传头像 & placeholder
	if err := tt.Click("移除头像"); err != nil {
		t.Fatalf("click 移除头像: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("上传头像") && len(app.UserAvatar.Peek().Data) == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, hasRemoveBtn := tt.Find("移除头像"); !tt.HasText("上传头像") || hasRemoveBtn {
		t.Fatalf("expected 上传头像 restored and 移除头像 button hidden after remove, texts=%v", tt.Texts())
	}

	// 3. Change Password 360px modal: mismatch validation, wrong current pwd error, success + clears inputs
	if err := tt.Click("修改密码…"); err != nil {
		t.Fatalf("click 修改密码…: %v", err)
	}
	tt.Frame()
	if !tt.HasText("修改登录密码") {
		t.Fatalf("expected 修改登录密码 modal open, texts=%v", tt.Texts())
	}
	_ = tt.Click("当前密码")
	tt.Type("WrongPass!")
	_ = tt.Click("新密码")
	tt.Type("NewPass123!")
	_ = tt.Click("确认新密码")
	tt.Type("Different123!")
	tt.Frame()
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 (mismatch): %v", err)
	}
	tt.Frame()
	if !tt.HasText("两次输入的新密码不一致") {
		t.Fatalf("expected mismatch inline error, texts=%v", tt.Texts())
	}

	// Press Escape -> closes modal and wipes password inputs!
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText("修改登录密码") {
		t.Fatalf("expected Escape to close change password modal")
	}

	// Re-open -> fields must be empty; submit valid change password
	if err := tt.Click("修改密码…"); err != nil {
		t.Fatalf("re-open 修改密码…: %v", err)
	}
	tt.Frame()
	if tt.HasText("WrongPass!") || tt.HasText("NewPass123!") {
		t.Fatalf("password fields must be cleared on modal close/re-open")
	}
	_ = tt.Click("当前密码")
	tt.Type("OldPass123!")
	_ = tt.Click("新密码")
	tt.Type("BrandNewPass123!")
	_ = tt.Click("确认新密码")
	tt.Type("BrandNewPass123!")
	tt.Frame()
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 (valid): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if changePwdCalls.Load() == 1 && tt.HasText("密码已更新") && !tt.HasText("修改登录密码") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if changePwdCalls.Load() != 1 || !tt.HasText("密码已更新") {
		t.Fatalf("expected password change succeeded with toast, calls=%d texts=%v", changePwdCalls.Load(), tt.Texts())
	}

	// 4. Switch to Settings -> 通用: verify V5.2 groups, ZERO server URL, ZERO 切换左栏图标模式
	if err := tt.Click("通用"); err != nil {
		t.Fatalf("click 通用: %v", err)
	}
	tt.Frame()
	for _, want := range []string{"外观", "自动", "浅色", "深色", "关于与更新", "自动检查更新", "快捷键", "全局唤起 Fairy"} {
		if !tt.HasText(want) {
			t.Fatalf("Settings -> 通用 missing %q, texts=%v", want, tt.Texts())
		}
	}
	if tt.HasText("重置") {
		t.Fatalf("Settings -> 通用 must hide on-demand 重置 when shortcuts equal platform defaults, texts=%v", tt.Texts())
	}
	for _, forbidden := range []string{"服务器地址", "应用与连接", "切换左栏图标模式", "⌘\\", "Ctrl+\\", "退出全部设备"} {
		if tt.HasText(forbidden) {
			t.Fatalf("Settings -> 通用 must NOT show %q, texts=%v", forbidden, tt.Texts())
		}
	}

	// 5. Switch back to 账号 -> Logout All Devices secondary confirmation -> calls /v1/auth/logout-all
	if err := tt.Click("账号"); err != nil {
		t.Fatalf("click 账号: %v", err)
	}
	tt.Frame()
	if err := tt.Click("全部退出"); err != nil {
		t.Fatalf("click 全部退出: %v", err)
	}
	tt.Frame()
	if !tt.HasText("退出全部设备？") || !tt.HasText("将退出当前设备及其他全部已登录设备") {
		t.Fatalf("expected logout-all secondary confirmation dialog, texts=%v", tt.Texts())
	}
	// Click confirm button in modal dialog (hits the top-most 全部退出 button inside the modal)
	if err := tt.Click("全部退出"); err != nil {
		t.Fatalf("click confirm 全部退出: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if logoutAllCalls.Load() == 1 && app.Gate.Peek() == model.GateLogin {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if logoutAllCalls.Load() != 1 || app.Gate.Peek() != model.GateLogin {
		t.Fatalf("expected logout-all to hit /v1/auth/logout-all and return to GateLogin, calls=%d gate=%s", logoutAllCalls.Load(), app.Gate.Peek())
	}

	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestHeadlessV47ChangePasswordModalGenGuardPreventsStaleClose(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/auth/change-password" {
			close(started)
			<-release
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "stale error from closed modal"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	closeRelease := func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}
	defer func() {
		closeRelease()
		srv.Close()
	}()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v47_pwd_gen.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-pwd-gen", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Email: "z@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.Gate.Set(model.GateReady)
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabAccount)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)

	// Open Change Password modal & submit slow request
	if err := tt.Click("修改密码…"); err != nil {
		t.Fatalf("click 修改密码…: %v", err)
	}
	tt.Frame()
	_ = tt.Click("当前密码")
	tt.Type("OldPass123!")
	_ = tt.Click("新密码")
	tt.Type("NewPass123!")
	_ = tt.Click("确认新密码")
	tt.Type("NewPass123!")
	tt.Frame()
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存: %v", err)
	}
	<-started
	tt.Frame()

	// V6.1 saving guard refuses Escape while save is in flight (anti-accidental-close)
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !tt.HasText("修改登录密码") {
		t.Fatalf("V6.1 saving guard must keep change password modal open on Escape while saving")
	}

	// Release response -> error appears, then closing & reopening gives a clean modal with zero stale error!
	closeRelease()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("stale error") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)
	if err := tt.Click("修改密码…"); err != nil {
		t.Fatalf("re-open 修改密码…: %v", err)
	}
	tt.Frame()
	if !tt.HasText("修改登录密码") {
		t.Fatalf("newly opened change password modal must remain open")
	}
	if tt.HasText("stale error") {
		t.Fatalf("stale error from previous modal generation leaked into fresh modal, texts=%v", tt.Texts())
	}
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestHeadlessV47AuthSwitchSubViewCancelsInFlightAndResetsBusy(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan struct{})
	stopSrv := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/auth/login" {
			// Drain request body so net/http HTTP/1.1 server starts backgroundRead and observes client disconnect.
			_, _ = io.Copy(io.Discard, r.Body)
			close(started)
			select {
			case <-r.Context().Done():
				close(canceled)
			case <-stopSrv:
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"stale login failure"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer func() {
		close(stopSrv)
		srv.Close()
	}()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v47_auth_cancel.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-cancel", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1200, 800)

	_ = tt.Click("邮箱")
	tt.Type("slow@fairy.test")
	_ = tt.Click("密码")
	tt.Type("Password123!")
	tt.Frame()
	if err := tt.Click("登录"); err != nil {
		t.Fatalf("click 登录: %v", err)
	}
	<-started
	tt.Frame()
	if !tt.HasText("登录中…") {
		t.Fatalf("expected busy state 登录中…, texts=%v", tt.Texts())
	}

	// Switch to Register while login is in-flight -> cancels login request and immediately resets busy!
	if err := tt.Click("去注册"); err != nil {
		t.Fatalf("click 去注册: %v", err)
	}
	tt.Frame()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected switching auth subView to cancel in-flight login request")
	}
	if !tt.HasText("提交注册") || tt.HasText("提交中…") {
		t.Fatalf("expected busy reset on Register view, texts=%v", tt.Texts())
	}
	// Verify >128 char password rejected in Register view
	_ = tt.Click("昵称")
	tt.Type("Zane")
	_ = tt.Click("密码")
	tt.Type(strings.Repeat("x", 129))
	_ = tt.Click("确认密码")
	tt.Type(strings.Repeat("x", 129))
	tt.Frame()
	if err := tt.Click("提交注册"); err != nil {
		t.Fatalf("click 提交注册: %v", err)
	}
	tt.Frame()
	if !tt.HasText("密码长度不能超过 128 位") {
		t.Fatalf("expected >128 char validation in Register view, texts=%v", tt.Texts())
	}
	if tt.HasText("stale login failure") {
		t.Fatalf("canceled login error leaked into Register view, texts=%v", tt.Texts())
	}

	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestV47DecodedAvatarBitmapDownscalesLargePNG(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 600, 400))
	for y := 0; y < 400; y++ {
		for x := 0; x < 600; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 22, G: 154, B: 86, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	sh := newTestShell(t)
	bmp := sh.decodedAvatarBitmap(model.UserAvatarSnapshot{
		Key:     "u1|/v1/me/avatar?v=large",
		Data:    buf.Bytes(),
		Version: 1,
	})
	if bmp == nil {
		t.Fatal("expected decodedAvatarBitmap to return non-nil bitmap")
	}
	w, h := bmp.Size()
	if w > 256 || h > 256 || w <= 0 || h <= 0 {
		t.Fatalf("expected decodedAvatarBitmap downscaled to <= 256px max side, got %dx%d", w, h)
	}
}

func TestHeadlessV47AccountLogoutConfirmPassword128AndAutoDismiss(t *testing.T) {
	origDelay := pwdSuccessDismissDelay
	pwdSuccessDismissDelay = 80 * time.Millisecond
	t.Cleanup(func() { pwdSuccessDismissDelay = origDelay })

	var logoutCalls atomic.Int32
	var changePwdCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/change-password":
			changePwdCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.ChangePasswordResponse{OK: true}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/logout":
			logoutCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v47_p24.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-p24", secrets, srv.Client())
	_ = client.SetTokens("tok-a", time.Now().Add(time.Hour), "tok-r")
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Email: "z@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.Gate.Set(model.GateReady)
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabAccount)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)

	// 1. Change Password >128 char validation + 1.5s (80ms in test) auto-dismiss of "密码已更新"
	if err := tt.Click("修改密码…"); err != nil {
		t.Fatalf("click 修改密码…: %v", err)
	}
	tt.Frame()
	_ = tt.Click("当前密码")
	tt.Type("OldPass123!")
	_ = tt.Click("新密码")
	tt.Type(strings.Repeat("a", 129))
	_ = tt.Click("确认新密码")
	tt.Type(strings.Repeat("a", 129))
	tt.Frame()
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 (>128): %v", err)
	}
	tt.Frame()
	if !tt.HasText("新密码长度不能超过 128 位") {
		t.Fatalf("expected >128 char error in Change Password modal, texts=%v", tt.Texts())
	}

	// Dismiss and re-open to submit valid password -> "密码已更新" appears then auto-dismisses
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if err := tt.Click("修改密码…"); err != nil {
		t.Fatalf("re-open 修改密码…: %v", err)
	}
	tt.Frame()
	_ = tt.Click("当前密码")
	tt.Type("OldPass123!")
	_ = tt.Click("新密码")
	tt.Type("ValidNewPass123!")
	_ = tt.Click("确认新密码")
	tt.Type("ValidNewPass123!")
	tt.Frame()
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 (valid): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if changePwdCalls.Load() == 1 && tt.HasText("密码已更新") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !tt.HasText("密码已更新") {
		t.Fatalf("expected 密码已更新 status notice, texts=%v", tt.Texts())
	}
	// Wait for auto-dismiss
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if !tt.HasText("密码已更新") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if tt.HasText("密码已更新") {
		t.Fatalf("expected 密码已更新 notice to auto-dismiss, texts=%v", tt.Texts())
	}

	// 2. Logout Current Device shows light confirmation dialog; Cancel stays logged in; Confirm logs out
	if err := tt.Click("退出登录"); err != nil {
		t.Fatalf("click 退出登录: %v", err)
	}
	tt.Frame()
	if !tt.HasText("退出当前设备？") {
		t.Fatalf("expected light confirmation dialog 退出当前设备？, texts=%v", tt.Texts())
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("click 取消: %v", err)
	}
	tt.Frame()
	if logoutCalls.Load() != 0 || app.Gate.Peek() != model.GateReady {
		t.Fatalf("canceling logout confirmation must stay logged in")
	}
	if err := tt.Click("退出登录"); err != nil {
		t.Fatalf("click 退出登录 again: %v", err)
	}
	tt.Frame()
	// Confirm button inside alert dialog (top-most "退出登录")
	if err := tt.Click("退出登录"); err != nil {
		t.Fatalf("click confirm 退出登录: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if logoutCalls.Load() == 1 && app.Gate.Peek() == model.GateLogin {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if logoutCalls.Load() != 1 || app.Gate.Peek() != model.GateLogin {
		t.Fatalf("expected confirmed logout to call /v1/auth/logout and transition to GateLogin, calls=%d gate=%s", logoutCalls.Load(), app.Gate.Peek())
	}

	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}
