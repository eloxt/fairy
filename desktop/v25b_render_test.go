package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/protocol"
)

type fakeQuickChatWin struct {
	mu        sync.Mutex
	visible   bool
	focused   bool
	destroyed bool
	x, y      int
	w, h      int
	posCalls  []quickchat.WindowRect
	sizeCalls []quickchat.WindowRect
}

func (f *fakeQuickChatWin) Show()           { f.mu.Lock(); f.visible = true; f.mu.Unlock() }
func (f *fakeQuickChatWin) Hide()           { f.mu.Lock(); f.visible = false; f.focused = false; f.mu.Unlock() }
func (f *fakeQuickChatWin) Focus()          { f.mu.Lock(); f.focused = true; f.mu.Unlock() }
func (f *fakeQuickChatWin) IsVisible() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.visible }
func (f *fakeQuickChatWin) IsFocused() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.focused }
func (f *fakeQuickChatWin) SetPosition(x, y int) {
	f.mu.Lock()
	f.x, f.y = x, y
	f.posCalls = append(f.posCalls, quickchat.WindowRect{X: x, Y: y, Width: f.w, Height: f.h})
	f.mu.Unlock()
}
func (f *fakeQuickChatWin) SetSize(w, h int) {
	f.mu.Lock()
	f.w, f.h = w, h
	f.sizeCalls = append(f.sizeCalls, quickchat.WindowRect{X: f.x, Y: f.y, Width: w, Height: h})
	f.mu.Unlock()
}
func (f *fakeQuickChatWin) Close()            { f.mu.Lock(); f.destroyed = true; f.visible = false; f.mu.Unlock() }
func (f *fakeQuickChatWin) IsDestroyed() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.destroyed }
func (f *fakeQuickChatWin) sizeCount() int    { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sizeCalls) }
func (f *fakeQuickChatWin) posCount() int     { f.mu.Lock(); defer f.mu.Unlock(); return len(f.posCalls) }

type fakeProber struct {
	mu           sync.Mutex
	ctx          quickchat.FrontContext
	acc          quickchat.AccessibilityStatus
	restoredHWND uintptr
	openedAcc    int
}

func (p *fakeProber) ProbeFrontmost(_ context.Context) quickchat.FrontContext {
	p.mu.Lock()
	defer p.mu.Unlock()
	return quickchat.SanitizeFrontContext(p.ctx)
}
func (p *fakeProber) CheckAccessibility() quickchat.AccessibilityStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.acc
}
func (p *fakeProber) OpenAccessibilitySettings() error {
	p.mu.Lock()
	p.openedAcc++
	p.mu.Unlock()
	return nil
}
func (p *fakeProber) RestoreForegroundWindow(hwnd uintptr) {
	p.mu.Lock()
	p.restoredHWND = hwnd
	p.mu.Unlock()
}

func makeFakeJPEGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 12, 12))
	img.Set(2, 2, color.RGBA{R: 16, G: 185, B: 129, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("jpeg encode: %v", err)
	}
	return buf.Bytes()
}

func assertV25BZeroReactiveDiag(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("%s: unexpected OwnedWrites: %v", name, ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("%s: unexpected Untracked reads: %v", name, ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("%s: unexpected StaticEffects: %v", name, se)
	}
}

func assertV25BNoTechnicalJargon(t *testing.T, texts []string, contextName string) {
	t.Helper()
	banned := []string{"ephemeralContext", "ephemeral_context", "SHA-256", "Ed25519", "NO_OUTPUT", "SetSize"}
	for _, txt := range texts {
		low := strings.ToLower(txt)
		for _, bad := range banned {
			if strings.Contains(low, strings.ToLower(bad)) {
				t.Fatalf("%s: leaked technical jargon %q in UI text %q", contextName, bad, txt)
			}
		}
	}
}

func TestV25BQuickChatManagerLifecycleLayoutAndBlurProtection(t *testing.T) {
	var sendMu sync.Mutex
	var gotReq protocol.SendMessageRequest
	var sendDone atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/messages" {
			var req protocol.SendMessageRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			sendMu.Lock()
			gotReq = req
			sendMu.Unlock()
			sendDone.Store(true)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SendMessageResponse{
				UserMessage: protocol.MessageDTO{
					ID: "u-qc-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: req.Content,
				},
				AssistantMessage: protocol.MessageDTO{
					ID: "a-qc-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming,
				},
				RunID: "run-qc-1",
			}))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	sh := newTestShell(t)
	sh.App.Client.SetBaseURL(srv.URL)
	uiQueue := make(chan func(), 64)
	sh.App.SetDispatch(func(fn func()) { uiQueue <- fn })
	drainUI := func() {
		for {
			select {
			case fn := <-uiQueue:
				fn()
			default:
				return
			}
		}
	}
	sh.PlatformOS = "windows"

	fakeWin := &fakeQuickChatWin{}
	prober := &fakeProber{
		ctx: quickchat.FrontContext{
			AppName:              "Visual Studio Code",
			BundleID:             "Code.exe",
			WindowTitle:          "main.go — C:\\Users\\zane\\fairy",
			SelectedText:         "panic: runtime error",
			PrevHWND:             0xBEEF,
			AccessibilityGranted: true,
		},
		acc: quickchat.AccessibilityStatus{Supported: false, Granted: true},
	}

	var needLoginCalls atomic.Int32
	var openedMainBot atomic.Value

	mgr := sh.QuickChat
	mgr.SetWindowFactory(func() QuickChatWindowHandle { return fakeWin })
	mgr.SetProber(prober)
	mgr.SetWorkAreaFunc(func() quickchat.DisplayWorkArea {
		return quickchat.DisplayWorkArea{X: 0, Y: 0, Width: 1440, Height: 900}
	})
	mgr.SetNavigationHooks(
		func() { needLoginCalls.Add(1) },
		func(botID string) { openedMainBot.Store(botID) },
	)

	// 1. Unauthenticated summon redirects to main window login instead of opening QuickChat
	sh.App.SetGate(model.GateLogin)
	drainUI()
	mgr.Toggle()
	if needLoginCalls.Load() != 1 || fakeWin.IsVisible() {
		t.Fatalf("expected unauthenticated toggle to trigger login redirect only, loginCalls=%d visible=%v", needLoginCalls.Load(), fakeWin.IsVisible())
	}

	// 2. Authenticated summon probes active window and anchors top-left at (420, 180)
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane"})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true},
		{ID: "bot-2", UserID: "u1", Name: "Coder", AvatarIcon: "terminal", AvatarColor: "sky"},
	})
	drainUI()

	mgr.Summon()
	if !fakeWin.IsVisible() || mgr.BotID.Peek() != "bot-1" {
		t.Fatalf("expected visible QuickChat with default Fairy bot-1, visible=%v bot=%q", fakeWin.IsVisible(), mgr.BotID.Peek())
	}
	if !mgr.HasActiveAppChip() || !mgr.HasActiveSelectedChip() {
		t.Fatalf("expected both app and selected-text chips after summon")
	}
	anchorBefore := mgr.LayoutAnchor()
	if anchorBefore.Width != quickchat.MaxPanelWidth || anchorBefore.Height != quickchat.HeightWithChipsBase {
		t.Fatalf("unexpected initial Tier 2 bounds: %+v", anchorBefore)
	}

	// 3. Backspace on empty input pops selected-text chip; top-edge stays fixed
	if !mgr.PopLastChip() || mgr.HasActiveSelectedChip() || !mgr.HasActiveAppChip() {
		t.Fatalf("expected PopLastChip to dismiss selected-text chip while keeping app chip")
	}

	// 4. Send expands ONCE to Tier 3 and streaming token deltas emit ZERO SetSize calls
	sizeCallsBeforeSend := fakeWin.sizeCount()
	posCallsBeforeSend := fakeWin.posCount()
	mgr.InputText.Set("帮我看这个报错")
	mgr.Send()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !mgr.Expanded.Peek() {
		select {
		case fn := <-uiQueue:
			fn()
		case <-time.After(10 * time.Millisecond):
		}
	}
	drainUI()
	if !mgr.Expanded.Peek() {
		t.Fatalf("expected QuickChat to expand after Send")
	}
	if fakeWin.posCount() != posCallsBeforeSend {
		t.Fatalf("SetPosition must NOT be called after summon (top-edge anchor invariant)")
	}
	if fakeWin.sizeCount() != sizeCallsBeforeSend+1 {
		t.Fatalf("expected exactly 1 SetSize call on Send expansion, got delta=%d", fakeWin.sizeCount()-sizeCallsBeforeSend)
	}
	anchorAfterSend := mgr.LayoutAnchor()
	if anchorAfterSend.X != anchorBefore.X || anchorAfterSend.Y != anchorBefore.Y || anchorAfterSend.Height != quickchat.HeightMaxExpanded {
		t.Fatalf("unexpected Tier 3 anchor: want (%d,%d,h=%d), got %+v", anchorBefore.X, anchorBefore.Y, quickchat.HeightMaxExpanded, anchorAfterSend)
	}

	sendMu.Lock()
	if gotReq.EphemeralContext == nil || gotReq.EphemeralContext.AppName != "Visual Studio Code" || gotReq.EphemeralContext.SelectedText != "" {
		sendMu.Unlock()
		t.Fatalf("dismissed selected-text chip leaked or app chip missing: %+v", gotReq.EphemeralContext)
	}
	sendMu.Unlock()

	// Simulate streaming token deltas -> 0 additional SetSize calls
	sizeCallsAfterSend := fakeWin.sizeCount()
	if run := sh.App.ActiveRunForBot("bot-1"); run != nil {
		for _, tok := range []string{"第1段", "第2段\n", "第3段代码示例", "第4段总结"} {
			run.AppendText(tok)
			mgr.SyncWindowSize()
		}
	}
	if fakeWin.sizeCount() != sizeCallsAfterSend {
		t.Fatalf("streaming token deltas must trigger 0 SetSize calls, got %d", fakeWin.sizeCount()-sizeCallsAfterSend)
	}

	// 5. Pin protects against blur auto-dismiss
	mgr.Pinned.Set(true)
	mgr.HandleBlur()
	if !fakeWin.IsVisible() {
		t.Fatalf("pinned QuickChat must not auto-dismiss on blur")
	}
	mgr.Pinned.Set(false)

	// 6. Pending approval card protects against blur auto-dismiss
	bs := sh.App.BotState("bot-1")
	bs.Messages.Set([]protocol.MessageDTO{
		{ID: "u-qc-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "帮我看这个报错"},
		{
			ID: "a-qc-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant,
			Status: protocol.MessageStatusAwaitingApproval,
			Approvals: []protocol.ToolApprovalDTO{
				{ID: "ap-1", Status: protocol.ToolApprovalPending, HumanTitle: "创建 Issue"},
			},
		},
	})
	mgr.HandleBlur()
	if !fakeWin.IsVisible() {
		t.Fatalf("QuickChat with pending approval card must not auto-dismiss on blur")
	}

	// 7. Once approval is no longer pending, blur hides panel AND restores Windows prevHWND WITHOUT canceling active cloud run
	bs.Messages.Set([]protocol.MessageDTO{
		{ID: "u-qc-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "帮我看这个报错"},
		{ID: "a-qc-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming},
	})
	mgr.HandleBlur()
	if fakeWin.IsVisible() {
		t.Fatalf("expected QuickChat to auto-dismiss on blur when unpinned and no pending confirmation")
	}
	prober.mu.Lock()
	restored := prober.restoredHWND
	prober.mu.Unlock()
	if restored != 0xBEEF {
		t.Fatalf("expected Windows prevHWND 0xBEEF restored on dismiss, got %#x", restored)
	}
	if sh.App.ActiveRunForBot("bot-1") == nil {
		t.Fatalf("blur dismiss must NOT cancel running cloud generation")
	}

	// 8. OpenInMainWindow hides panel and navigates to active Bot
	mgr.Summon()
	mgr.SelectBot("bot-2")
	mgr.OpenInMainWindow()
	if fakeWin.IsVisible() {
		t.Fatalf("expected QuickChat hidden after OpenInMainWindow")
	}
	if got, _ := openedMainBot.Load().(string); got != "bot-2" {
		t.Fatalf("expected OpenInMainWindow to pass bot-2, got %q", got)
	}
}

func TestV25BDualGlobalShortcutRegistrationAndConflictRollback(t *testing.T) {
	sh := newTestShell(t)
	ds := NewDesktopShell(sh)
	ds.SetPlatformOS("darwin")

	var mu sync.Mutex
	registered := make(map[string]func())
	failOn := map[string]bool{"Alt+X": true}

	ds.SetShortcutHooks(
		func(acc string, cb func()) error {
			mu.Lock()
			defer mu.Unlock()
			if failOn[acc] {
				return errors.New("hotkey already taken by OS")
			}
			registered[acc] = cb
			return nil
		},
		func(acc string) {
			mu.Lock()
			delete(registered, acc)
			mu.Unlock()
		},
	)

	if err := ds.RegisterGlobalShortcut("CommandOrControl+Shift+F"); err != nil {
		t.Fatalf("RegisterGlobalShortcut: %v", err)
	}
	if err := ds.RegisterQuickChatShortcut("Alt+Space"); err != nil {
		t.Fatalf("RegisterQuickChatShortcut: %v", err)
	}

	// Conflict with main shortcut rejected without unregistering existing QuickChat shortcut
	if err := ds.RegisterQuickChatShortcut("Cmd+Shift+F"); err == nil {
		t.Fatalf("expected conflict error when QuickChat collides with Main shortcut")
	}
	mu.Lock()
	_, qcStillRegistered := registered["Alt+Space"]
	_, mainStillRegistered := registered["CommandOrControl+Shift+F"]
	mu.Unlock()
	if !qcStillRegistered || !mainStillRegistered {
		t.Fatalf("conflict must not unregister existing shortcuts: qc=%v main=%v", qcStillRegistered, mainStillRegistered)
	}

	// OS registration failure rolls back previous QuickChat shortcut cleanly
	if err := ds.RegisterQuickChatShortcut("Alt+X"); err == nil {
		t.Fatalf("expected OS registration error for Alt+X")
	}
	mu.Lock()
	_, rolledBack := registered["Alt+Space"]
	mu.Unlock()
	if !rolledBack {
		t.Fatalf("expected rollback to Alt+Space after failed registration")
	}

	// Concurrent reads/updates under -race
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				_ = ds.RegisterQuickChatShortcut("Alt+Space")
			} else {
				_ = ds.RegisterGlobalShortcut("CommandOrControl+Shift+F")
			}
		}(i)
	}
	wg.Wait()
}

func TestHeadlessV25BQuickChatDualThemeRenderAndZeroReactiveDiag(t *testing.T) {
	tinyJPEG := makeFakeJPEGBytes(t)

	for _, mode := range []string{"light", "dark"} {
		t.Run("theme_"+mode, func(t *testing.T) {
			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			sh.App.SetAppearance(mode)
			sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane"})
			sh.App.SetGate(model.GateReady)
			sh.App.SetBots([]protocol.BotDTO{
				{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true},
				{ID: "bot-2", UserID: "u1", Name: "代码助手", AvatarIcon: "terminal", AvatarColor: "sky", IsPinned: true},
			})

			var accSettingsOpened atomic.Int32
			var screenSettingsOpened atomic.Int32
			var copiedText atomic.Value
			sh.OpenAccessibilitySettings = func() error {
				accSettingsOpened.Add(1)
				return nil
			}
			sh.OpenScreenRecordingSettings = func() error {
				screenSettingsOpened.Add(1)
				return nil
			}
			sh.CheckScreenRecording = func() clienttools.ScreenRecordingStatus {
				return clienttools.ScreenRecordingStatus{Supported: true, Granted: false}
			}
			sh.WriteClipboard = func(text string) {
				copiedText.Store(text)
			}

			mgr := sh.QuickChat
			mgr.copyResetDelay = 40 * time.Millisecond
			mgr.BotID.Set("bot-1")
			// macOS ungranted Accessibility silent degradation: app name only
			mgr.FrontCtx.Set(quickchat.FrontContext{
				AppName:              "Safari",
				AccessibilityGranted: false,
			})

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				}
				renderQuickChatPanel(sh, mgr)
			}, 600, 540)
			tt.Frame()

			// Top bar shows Esc hint and MUST NOT hardcode summon shortcut
			if !tt.HasText("Esc") {
				t.Fatalf("expected Esc hint in QuickChat top bar, texts=%v", tt.Texts())
			}
			for _, txt := range tt.Texts() {
				if strings.Contains(txt, "Option+Space") || strings.Contains(txt, "Alt+Space") || strings.Contains(txt, "Alt+Shift+Space") {
					t.Fatalf("QuickChat top bar must not hardcode summon shortcut, found %q", txt)
				}
			}
			if !tt.HasText("Safari") {
				t.Fatalf("expected silent-degraded Safari app chip, texts=%v", tt.Texts())
			}

			// Open chip hover preview -> verify macOS Accessibility light link
			mgr.HoverPreviewOpen.Set(true)
			tt.Frame()
			if !tt.HasText("开启辅助功能权限后可自动感知标题与选中文字 · 去设置") {
				t.Fatalf("expected macOS Accessibility light link in chip preview card, texts=%v", tt.Texts())
			}

			// Trigger AttachCurrentScreen when Screen Recording denied -> inline soft-orange guide
			mgr.AttachCurrentScreen()
			tt.Frame()
			if !tt.HasText("尚未开启屏幕录制权限") || !tt.HasText(clienttools.MacOSScreenPermissionRestartHint) {
				t.Fatalf("expected inline Screen Recording permission banner + restart hint, texts=%v", tt.Texts())
			}

			// Attach screenshot chip directly and verify chip renders
			mgr.PermissionBanner.Set("")
			mgr.ScreenshotJPEG.Set(tinyJPEG)
			mgr.ScreenshotDismissed.Set(false)
			tt.Frame()
			if !tt.HasText("当前画面") {
				t.Fatalf("expected screenshot chip, texts=%v", tt.Texts())
			}

			// Expanded reply state: Shimmer -> Completed Markdown -> Copy feedback -> Pending Approval escape hatch
			mgr.LastQuestionText.Set("总结这个网页")
			mgr.LastAssistantMsgID.Set("a-qc-render")
			mgr.Expanded.Set(true)
			tt.Frame()
			if !tt.HasText(model.DefaultThinkingStatus) {
				t.Fatalf("expected Shimmer thinking status before first visible token, texts=%v", tt.Texts())
			}

			bs := sh.App.BotState("bot-1")
			bs.Messages.Set([]protocol.MessageDTO{
				{
					ID:      "a-qc-render",
					BotID:   "bot-1",
					Seq:     2,
					Role:    protocol.MessageRoleAssistant,
					Content: "这是**清晰**的总结结果。",
					Status:  protocol.MessageStatusCompleted,
					Approvals: []protocol.ToolApprovalDTO{
						{ID: "ap-r1", Status: protocol.ToolApprovalPending, HumanTitle: "发送邮件确认"},
					},
				},
			})
			tt.Frame()
			if !tt.HasText("复制回答") || !tt.HasText("继续追问") || !tt.HasText("在主窗口打开") || !tt.HasText("转主窗口处理 ↗") {
				t.Fatalf("expected 3 bottom actions + approval escape link, texts=%v", tt.Texts())
			}

			mgr.CopyLastReply()
			tt.Frame()
			if !tt.HasText("✓ 已复制") {
				t.Fatalf("expected ✓ 已复制 feedback after copy, texts=%v", tt.Texts())
			}
			if got, _ := copiedText.Load().(string); got != "这是**清晰**的总结结果。" {
				t.Fatalf("unexpected copied text: %q", got)
			}

			assertV25BNoTechnicalJargon(t, tt.Texts(), "QuickChat_"+mode)
			assertV25BZeroReactiveDiag(t, tt, "QuickChat_"+mode)
		})
	}
}

func TestHeadlessV25BSettingsQuickChatShortcutAndAutoContext(t *testing.T) {
	for _, mode := range []string{"light", "dark"} {
		t.Run("settings_"+mode, func(t *testing.T) {
			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			sh.App.SetAppearance(mode)
			sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane"})
			sh.App.SetGate(model.GateReady)
			sh.ActiveRoute.Set(RouteSettings)
			sh.SettingsTab.Set(SettingsTabGeneral)

			sh.CheckAccessibility = func() quickchat.AccessibilityStatus {
				return quickchat.AccessibilityStatus{Supported: true, Granted: false}
			}
			sh.CheckScreenRecording = func() clienttools.ScreenRecordingStatus {
				return clienttools.ScreenRecordingStatus{Supported: true, Granted: true}
			}
			var accOpened atomic.Int32
			sh.OpenAccessibilitySettings = func() error {
				accOpened.Add(1)
				return nil
			}

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				}
				renderRootView(sh)
			}, 1360, 860)
			tt.Frame()

			// 1. Settings -> 通用 -> 快捷键 has BOTH QuickChat + 全局唤起 Fairy
			if !tt.HasText("瞬时悬浮问（QuickChat）") || !tt.HasText("全局唤起 Fairy") {
				t.Fatalf("expected both shortcut rows in 设置→通用, texts=%v", tt.Texts())
			}
			assertV25BNoTechnicalJargon(t, tt.Texts(), "SettingsGeneral_"+mode)
			assertV25BZeroReactiveDiag(t, tt, "SettingsGeneral_"+mode)

			// 2. Settings -> 本机工具 -> 瞬时悬浮问感知 + macOS ungranted Accessibility inline hint
			sh.SettingsTab.Set(SettingsTabLocalTools)
			tt.Frame()
			if !tt.HasText("瞬时悬浮问感知") || !tt.HasText("呼出瞬时悬浮问时自动感知当前上下文") {
				t.Fatalf("expected QuickChat auto-context group in 设置→本机工具, texts=%v", tt.Texts())
			}
			if !tt.HasText("尚未开启辅助功能权限（当前仅感知应用名）") {
				t.Fatalf("expected macOS ungranted Accessibility inline status pill when switch ON, texts=%v", tt.Texts())
			}

			// Toggle switch OFF -> Accessibility hint hides and preference persists
			if err := tt.Click("呼出瞬时悬浮问时自动感知当前上下文"); err != nil {
				t.Fatalf("click auto-context switch: %v", err)
			}
			tt.Frame()
			if sh.App.LocalTools.Peek().QuickChatAutoContext {
				t.Fatalf("expected QuickChatAutoContext=false after clicking switch")
			}
			if tt.HasText("尚未开启辅助功能权限（当前仅感知应用名）") {
				t.Fatalf("expected Accessibility hint hidden when auto-context switch is OFF")
			}

			assertV25BNoTechnicalJargon(t, tt.Texts(), "SettingsLocalTools_"+mode)
			assertV25BZeroReactiveDiag(t, tt, "SettingsLocalTools_"+mode)
		})
	}
}
