package main

import (
	"errors"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestShortcutDesktopShellClearColdStartAndPauseResume(t *testing.T) {
	sh := newTestShell(t)
	ds := NewDesktopShell(sh)
	defer SetShortcutPauseHook(sh, nil)
	ds.SetPlatformOS("darwin")

	var mu sync.Mutex
	active := map[string]func(){}
	var regCalls []string
	var unregCalls []string
	failOn := map[string]bool{"Alt+X": true}

	ds.SetShortcutHooks(
		func(acc string, cb func()) error {
			mu.Lock()
			defer mu.Unlock()
			regCalls = append(regCalls, acc)
			if strings.TrimSpace(acc) == "" {
				return errors.New("must never pass empty accelerator to OS register")
			}
			if failOn[acc] {
				return errors.New("hotkey already taken")
			}
			active[acc] = cb
			return nil
		},
		func(acc string) {
			mu.Lock()
			defer mu.Unlock()
			unregCalls = append(unregCalls, acc)
			delete(active, acc)
		},
	)

	// 1. Cold-start with empty shortcuts skips registration silently with 0 OS calls.
	if err := ds.RegisterGlobalShortcut(""); err != nil {
		t.Fatalf("cold-start RegisterGlobalShortcut(\"\"): %v", err)
	}
	if err := ds.RegisterQuickChatShortcut(""); err != nil {
		t.Fatalf("cold-start RegisterQuickChatShortcut(\"\"): %v", err)
	}
	mu.Lock()
	if len(regCalls) != 0 || len(unregCalls) != 0 {
		t.Fatalf("cold-start empty must make 0 OS calls, got reg=%v unreg=%v", regCalls, unregCalls)
	}
	mu.Unlock()

	// 2. Register both defaults, then clear QuickChat and Main -> each unregisters previous and never calls regFn("").
	if err := ds.RegisterGlobalShortcut(quickchat.DefaultMainShortcut); err != nil {
		t.Fatalf("RegisterGlobalShortcut default: %v", err)
	}
	if err := ds.RegisterQuickChatShortcut("Alt+Space"); err != nil {
		t.Fatalf("RegisterQuickChatShortcut default: %v", err)
	}
	if err := ds.RegisterQuickChatShortcut(""); err != nil {
		t.Fatalf("clear QuickChat shortcut: %v", err)
	}
	mu.Lock()
	_, qcActive := active["Alt+Space"]
	_, mainActive := active[quickchat.DefaultMainShortcut]
	mu.Unlock()
	if qcActive || !mainActive {
		t.Fatalf("after clearing QuickChat: qcActive=%v mainActive=%v", qcActive, mainActive)
	}

	if err := ds.RegisterGlobalShortcut(""); err != nil {
		t.Fatalf("clear Main shortcut: %v", err)
	}
	mu.Lock()
	if len(active) != 0 {
		t.Fatalf("expected 0 active hotkeys after clearing both, got %v", active)
	}
	for _, r := range regCalls {
		if strings.TrimSpace(r) == "" {
			t.Fatalf("regFn was unexpectedly called with empty accelerator: %v", regCalls)
		}
	}
	mu.Unlock()

	// 3. SetShortcutsPaused(true) temporarily unregisters both; clearing one while paused means resume only restores the remaining non-empty one.
	if err := ds.RegisterGlobalShortcut(quickchat.DefaultMainShortcut); err != nil {
		t.Fatalf("re-register Main: %v", err)
	}
	if err := ds.RegisterQuickChatShortcut("Alt+Space"); err != nil {
		t.Fatalf("re-register QuickChat: %v", err)
	}

	ds.SetShortcutsPaused(true)
	ds.SetShortcutsPaused(true) // idempotent
	mu.Lock()
	if len(active) != 0 {
		t.Fatalf("expected 0 active hotkeys while paused, got %v", active)
	}
	mu.Unlock()

	// Clear QuickChat while paused -> must stay cleared on resume.
	if err := ds.RegisterQuickChatShortcut(""); err != nil {
		t.Fatalf("clear QuickChat while paused: %v", err)
	}

	ds.SetShortcutsPaused(false)
	ds.SetShortcutsPaused(false) // idempotent
	mu.Lock()
	_, qcAfterResume := active["Alt+Space"]
	_, mainAfterResume := active[quickchat.DefaultMainShortcut]
	mu.Unlock()
	if qcAfterResume || !mainAfterResume {
		t.Fatalf("resume must only restore remaining non-empty hotkey: qc=%v main=%v", qcAfterResume, mainAfterResume)
	}

	// 4. While paused, OS-rejected shortcut still returns error; valid shortcut is activated upon resume.
	ds.SetShortcutsPaused(true)
	if err := ds.RegisterQuickChatShortcut("Alt+X"); err == nil {
		t.Fatalf("expected OS error for Alt+X while paused")
	}
	if err := ds.RegisterQuickChatShortcut("Alt+Shift+Q"); err != nil {
		t.Fatalf("register Alt+Shift+Q while paused: %v", err)
	}
	mu.Lock()
	if len(active) != 0 {
		t.Fatalf("hotkeys must stay inactive while paused, got %v", active)
	}
	mu.Unlock()
	ds.SetShortcutsPaused(false)
	mu.Lock()
	_, newQCActive := active["Alt+Shift+Q"]
	_, mainStillActive := active[quickchat.DefaultMainShortcut]
	mu.Unlock()
	if !newQCActive || !mainStillActive {
		t.Fatalf("expected both Alt+Shift+Q and main shortcut active after resume: qc=%v main=%v", newQCActive, mainStillActive)
	}

	// 5. Concurrent access under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			switch idx % 4 {
			case 0:
				ds.SetShortcutsPaused(true)
			case 1:
				ds.SetShortcutsPaused(false)
			case 2:
				_ = ds.RegisterQuickChatShortcut("Alt+Shift+Q")
			case 3:
				_ = ds.RegisterGlobalShortcut(quickchat.DefaultMainShortcut)
			}
		}(i)
	}
	wg.Wait()
	ds.SetShortcutsPaused(false)
}

func assertNoEnglishShortcutLeak(t *testing.T, texts []string, stage string) {
	t.Helper()
	banned := []string{"Record Shortcut", "Press Shortcut", "Used by"}
	for _, txt := range texts {
		for _, bad := range banned {
			if strings.Contains(txt, bad) {
				t.Fatalf("%s: leaked English shortcut text %q in %q (all texts=%v)", stage, bad, txt, texts)
			}
		}
	}
}

func TestShortcutHeadlessSettingsClearAndLocalizedRecorder(t *testing.T) {
	for _, mode := range []string{"light", "dark"} {
		t.Run("theme_"+mode, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "settings_shortcut_"+mode+".db")
			st, err := model.OpenLocalStore(dbPath)
			if err != nil {
				t.Fatalf("OpenLocalStore: %v", err)
			}
			defer st.Close()

			secrets := model.NewMemorySecretStore()
			app := model.NewAppState(st, nil, secrets)
			defer app.Shutdown()
			app.SetAppearance(mode)
			app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane"})
			app.SetGate(model.GateReady)

			sh := NewShellUI(app)
			sh.PlatformOS = "darwin"
			sh.ActiveRoute.Set(RouteSettings)
			sh.SettingsTab.Set(SettingsTabGeneral)

			ds := NewDesktopShell(sh)
			defer SetShortcutPauseHook(sh, nil)
			ds.SetPlatformOS("darwin")

			var osMu sync.Mutex
			osActive := map[string]bool{}
			var osRegCalls []string
			var osUnregCalls []string
			ds.SetShortcutHooks(
				func(acc string, _ func()) error {
					osMu.Lock()
					defer osMu.Unlock()
					osRegCalls = append(osRegCalls, acc)
					if strings.TrimSpace(acc) == "" {
						return errors.New("empty acc passed to register")
					}
					osActive[acc] = true
					return nil
				},
				func(acc string) {
					osMu.Lock()
					defer osMu.Unlock()
					osUnregCalls = append(osUnregCalls, acc)
					delete(osActive, acc)
				},
			)
			sh.OnShortcutChanged = ds.RegisterGlobalShortcut
			sh.OnQuickChatShortcutChanged = ds.RegisterQuickChatShortcut
			if err := ds.RegisterGlobalShortcut(app.GlobalShortcut.Peek()); err != nil {
				t.Fatalf("init RegisterGlobalShortcut: %v", err)
			}
			if err := ds.RegisterQuickChatShortcut(app.QuickChatShortcut.Peek()); err != nil {
				t.Fatalf("init RegisterQuickChatShortcut: %v", err)
			}

			newSettingsTester := func(shell *ShellUI) *ui.Tester {
				var uiCtx *ui.Context
				tt := ui.NewTester(func() {
					if uiCtx == nil {
						uiCtx = ui.Current()
						shell.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
					}
					renderRootView(shell)
				}, 1360, 900)
				tt.Frame()
				return tt
			}

			tt := newSettingsTester(sh)

			// 1. Default state: platform chords visible, "重置" hidden, zero recording hint, zero permanent footer hint, zero English.
			if !tt.HasText("⌥ Space") || !tt.HasText("⌘⇧F") {
				t.Fatalf("expected macOS formatted default shortcuts, texts=%v", tt.Texts())
			}
			if tt.HasText("重置") {
				t.Fatalf("expected 重置 hidden when both shortcuts equal platform defaults, texts=%v", tt.Texts())
			}
			if tt.HasText(shortcutRecordingHintText) {
				t.Fatalf("expected recording header hint hidden at rest, texts=%v", tt.Texts())
			}
			for _, txt := range tt.Texts() {
				if strings.Contains(txt, "点击录入新快捷键") {
					t.Fatalf("must not render permanent grey footer hint under shortcuts group, found %q", txt)
				}
			}
			assertNoEnglishShortcutLeak(t, tt.Texts(), "default_"+mode)
			assertV25BZeroReactiveDiag(t, tt, "default_"+mode)

			// Verify both capsules have exact V6.0 geometry (Height 28, MinWidth 112) and align to the exact same right edge.
			qcRect, okQC := tt.Find("瞬时悬浮问（QuickChat）快捷键")
			mainRect, okMain := tt.Find("全局唤起 Fairy快捷键")
			if !okQC || !okMain {
				t.Fatalf("missing shortcut capsule bounds: okQC=%v okMain=%v", okQC, okMain)
			}
			if math.Abs(float64(qcRect.H-28)) > 0.5 || qcRect.W < 111.5 {
				t.Fatalf("QuickChat capsule geometry mismatch (want H=28 W>=112): %+v", qcRect)
			}
			if math.Abs(float64(mainRect.H-28)) > 0.5 || mainRect.W < 111.5 {
				t.Fatalf("Global capsule geometry mismatch (want H=28 W>=112): %+v", mainRect)
			}
			if math.Abs(float64((qcRect.X+qcRect.W)-(mainRect.X+mainRect.W))) > 1.0 {
				t.Fatalf("shortcut capsules right edges misaligned: qc=%+v main=%+v", qcRect, mainRect)
			}
			// Clear × button sits strictly to the left of the capsule.
			clearRect, okClear := tt.Find("清除瞬时悬浮问（QuickChat）")
			if !okClear {
				t.Fatalf("missing clear × bounds for QuickChat")
			}
			if clearRect.X+clearRect.W > qcRect.X {
				t.Fatalf("expected × clear button to the left of capsule: clear=%+v capsule=%+v", clearRect, qcRect)
			}

			// 2. Click × button to clear QuickChat shortcut.
			if err := tt.Click("清除瞬时悬浮问（QuickChat）"); err != nil {
				t.Fatalf("click clear QuickChat: %v", err)
			}
			tt.Frame()
			tt.Frame()

			if !tt.HasText(shortcutClearedNotice) {
				t.Fatalf("expected %q notice after clearing QuickChat, texts=%v", shortcutClearedNotice, tt.Texts())
			}
			if !tt.HasText(shortcutUnassignedLabel) {
				t.Fatalf("expected %q after clearing QuickChat, texts=%v", shortcutUnassignedLabel, tt.Texts())
			}
			if !tt.HasText("重置") {
				t.Fatalf("expected on-demand 重置 button visible after clearing QuickChat, texts=%v", tt.Texts())
			}
			if sh.App.QuickChatShortcut.Peek() != "" {
				t.Fatalf("AppState.QuickChatShortcut = %q, want empty", sh.App.QuickChatShortcut.Peek())
			}
			osMu.Lock()
			_, qcStillOS := osActive["Alt+Space"]
			osMu.Unlock()
			if qcStillOS {
				t.Fatalf("QuickChat OS hotkey was not unregistered on clear")
			}
			assertNoEnglishShortcutLeak(t, tt.Texts(), "after_clear_x_"+mode)

			// Capsules remain strictly right-aligned even when one row has 重置 and no × while the other has × and no 重置.
			qcRect2, _ := tt.Find("瞬时悬浮问（QuickChat）快捷键")
			mainRect2, _ := tt.Find("全局唤起 Fairy快捷键")
			if math.Abs(float64((qcRect2.X+qcRect2.W)-(mainRect2.X+mainRect2.W))) > 1.0 {
				t.Fatalf("right edges drifted after clearing one row: qc=%+v main=%+v", qcRect2, mainRect2)
			}
			// Reset button is positioned strictly to the left of the capsule.
			resetRect, okReset := tt.Find("重置瞬时悬浮问（QuickChat）")
			if !okReset {
				t.Fatalf("expected bounds for 重置瞬时悬浮问（QuickChat）")
			}
			if resetRect.X+resetRect.W > qcRect2.X {
				t.Fatalf("expected 重置 button to the left of capsule: reset=%+v capsule=%+v", resetRect, qcRect2)
			}
			// Clear × button is NOT rendered when unassigned.
			if _, stillClear := tt.Find("清除瞬时悬浮问（QuickChat）"); stillClear {
				t.Fatalf("expected clear × hidden when shortcut is unassigned")
			}

			// 3. Switch tab away and back -> must remain "未设置" (zero Split-Brain snap-back!).
			sh.SettingsTab.Set(SettingsTabAccount)
			tt.Frame()
			sh.SettingsTab.Set(SettingsTabGeneral)
			tt.Frame()
			if !tt.HasText(shortcutUnassignedLabel) || !tt.HasText("重置") {
				t.Fatalf("reopening General tab snapped back cleared shortcut! texts=%v", tt.Texts())
			}
			assertNoEnglishShortcutLeak(t, tt.Texts(), "after_tab_reopen_"+mode)

			// 4. Click "重置" -> restores platform default, re-registers OS hotkey, hides "重置".
			if err := tt.Click("重置瞬时悬浮问（QuickChat）"); err != nil {
				t.Fatalf("click 重置 QuickChat: %v", err)
			}
			tt.Frame()
			tt.Frame()
			if !tt.HasText(shortcutUpdatedNotice) {
				t.Fatalf("expected %q after reset, texts=%v", shortcutUpdatedNotice, tt.Texts())
			}
			if tt.HasText("重置") {
				t.Fatalf("expected 重置 button hidden after restoring default, texts=%v", tt.Texts())
			}
			if !tt.HasText("⌥ Space") {
				t.Fatalf("expected ⌥ Space restored after reset, texts=%v", tt.Texts())
			}
			osMu.Lock()
			if len(osActive) != 2 {
				t.Fatalf("expected both OS hotkeys re-registered after reset, got %v", osActive)
			}
			osMu.Unlock()

			// 5. Enter recording mode: shows "请按下快捷键…", header hint appears, OS hotkeys pause; live modifier echo & Esc cancel.
			if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
				t.Fatalf("click QuickChat capsule to record: %v", err)
			}
			tt.Frame()
			if !tt.HasText(shortcutRecordingLabel) || !tt.HasText(shortcutRecordingHintText) {
				t.Fatalf("expected recording prompt + header hint while recording, texts=%v", tt.Texts())
			}
			assertNoEnglishShortcutLeak(t, tt.Texts(), "recording_"+mode)
			osMu.Lock()
			if len(osActive) != 0 {
				t.Fatalf("expected OS hotkeys paused while recording, active=%v", osActive)
			}
			osMu.Unlock()

			// Holding modifier keys previews live chord prefix (⌘⇧…) without English leakage.
			tt.Key(ui.Super|ui.Shift, ui.KeyUnknown)
			tt.Frame()
			if !tt.HasText("⌘⇧…") {
				t.Fatalf("expected live held modifier preview ⌘⇧…, texts=%v", tt.Texts())
			}

			// Press Esc -> cancels recording, preserves value, hides header hint, resumes OS hotkeys.
			tt.Key(0, ui.KeyEscape)
			tt.Frame()
			if tt.HasText(shortcutRecordingLabel) || tt.HasText(shortcutRecordingHintText) {
				t.Fatalf("expected recording prompt and header hint hidden after Esc, texts=%v", tt.Texts())
			}
			if !tt.HasText("⌥ Space") || sh.App.QuickChatShortcut.Peek() == "" {
				t.Fatalf("Esc must preserve previous QuickChat shortcut, texts=%v val=%q", tt.Texts(), sh.App.QuickChatShortcut.Peek())
			}
			osMu.Lock()
			if len(osActive) != 2 {
				t.Fatalf("expected OS hotkeys resumed after Esc, active=%v", osActive)
			}
			osMu.Unlock()

			// 6. Recording mode click × cancels recording and preserves value (must NOT clear!).
			if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
				t.Fatalf("click QuickChat capsule again: %v", err)
			}
			tt.Frame()
			if err := tt.Click("取消录制瞬时悬浮问（QuickChat）"); err != nil {
				t.Fatalf("click cancel × while recording: %v", err)
			}
			tt.Frame()
			if tt.HasText(shortcutRecordingLabel) || !tt.HasText("⌥ Space") || sh.App.QuickChatShortcut.Peek() == "" {
				t.Fatalf("clicking × during recording must cancel and preserve original value, texts=%v val=%q", tt.Texts(), sh.App.QuickChatShortcut.Peek())
			}
			osMu.Lock()
			if len(osActive) != 2 {
				t.Fatalf("expected OS hotkeys resumed after cancel ×, active=%v", osActive)
			}
			osMu.Unlock()

			// 7. Recording mode Backspace clears GlobalShortcut; resume only re-registers QuickChat!
			if err := tt.Click("全局唤起 Fairy快捷键"); err != nil {
				t.Fatalf("click Global capsule: %v", err)
			}
			tt.Frame()
			tt.Key(0, ui.KeyBackspace)
			tt.Frame()
			tt.Frame()
			if !tt.HasText(shortcutClearedNotice) || !tt.HasText(shortcutUnassignedLabel) || !tt.HasText("重置") {
				t.Fatalf("expected Backspace to clear GlobalShortcut, texts=%v", tt.Texts())
			}
			if sh.App.GlobalShortcut.Peek() != "" {
				t.Fatalf("GlobalShortcut = %q after Backspace, want empty", sh.App.GlobalShortcut.Peek())
			}
			osMu.Lock()
			if len(osActive) != 1 {
				t.Fatalf("expected only QuickChat OS hotkey resumed after clearing Global, active=%v", osActive)
			}
			osMu.Unlock()

			// 8. Recording mode on unassigned row: pressing built-in app menu shortcut (Cmd+K) shows Chinese conflict and rolls back to 未设置 (zero "Used by").
			if err := tt.Click("全局唤起 Fairy快捷键"); err != nil {
				t.Fatalf("click unassigned Global capsule: %v", err)
			}
			tt.Frame()
			tt.Key(ui.Super, ui.KeyK)
			tt.Frame()
			tt.Frame()
			wantMenuConflict := formatAppMenuConflictNotice("命令面板")
			if !tt.HasText(wantMenuConflict) {
				t.Fatalf("expected Chinese menu conflict %q, texts=%v", wantMenuConflict, tt.Texts())
			}
			if sh.App.GlobalShortcut.Peek() != "" || !tt.HasText(shortcutUnassignedLabel) {
				t.Fatalf("menu conflict on unassigned row must keep 未设置, val=%q texts=%v", sh.App.GlobalShortcut.Peek(), tt.Texts())
			}
			assertNoEnglishShortcutLeak(t, tt.Texts(), "menu_conflict_"+mode)

			// 9. Recording mode Delete also clears (reset Global first, then clear with Delete).
			if err := tt.Click("重置全局唤起 Fairy"); err != nil {
				t.Fatalf("click 重置全局唤起 Fairy: %v", err)
			}
			tt.Frame()
			tt.Frame()
			if err := tt.Click("全局唤起 Fairy快捷键"); err != nil {
				t.Fatalf("click Global capsule for Delete: %v", err)
			}
			tt.Frame()
			tt.Key(0, ui.KeyDelete)
			tt.Frame()
			tt.Frame()
			if sh.App.GlobalShortcut.Peek() != "" || !tt.HasText(shortcutClearedNotice) {
				t.Fatalf("Delete must clear GlobalShortcut, val=%q texts=%v", sh.App.GlobalShortcut.Peek(), tt.Texts())
			}

			// 10. Switching tab away while recording MUST resume paused OS hotkeys (zero leak).
			if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
				t.Fatalf("click QuickChat capsule before tab switch: %v", err)
			}
			tt.Frame()
			osMu.Lock()
			if len(osActive) != 0 {
				t.Fatalf("expected paused before tab switch, active=%v", osActive)
			}
			osMu.Unlock()
			sh.SettingsTab.Set(SettingsTabAccount)
			tt.Frame()
			osMu.Lock()
			if len(osActive) != 1 {
				t.Fatalf("expected remaining QuickChat hotkey resumed on tab switch cleanup, active=%v", osActive)
			}
			osMu.Unlock()

			// 11. Rebuilding settings from reopened SQLite store preserves cleared GlobalShortcut as "未设置".
			stReload, err := model.OpenLocalStore(dbPath)
			if err != nil {
				t.Fatalf("reopen store: %v", err)
			}
			defer stReload.Close()
			appReload := model.NewAppState(stReload, nil, model.NewMemorySecretStore())
			defer appReload.Shutdown()
			appReload.SetAppearance(mode)
			appReload.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane"})
			appReload.SetGate(model.GateReady)
			shReload := NewShellUI(appReload)
			shReload.PlatformOS = "darwin"
			shReload.ActiveRoute.Set(RouteSettings)
			shReload.SettingsTab.Set(SettingsTabGeneral)
			ttReload := newSettingsTester(shReload)
			if !ttReload.HasText(shortcutUnassignedLabel) || !ttReload.HasText("⌥ Space") {
				t.Fatalf("reopened app must render Global=未设置 and QuickChat=⌥ Space, texts=%v", ttReload.Texts())
			}
			assertNoEnglishShortcutLeak(t, ttReload.Texts(), "reopened_"+mode)
			assertV25BZeroReactiveDiag(t, ttReload, "reopened_"+mode)
			assertV25BZeroReactiveDiag(t, tt, "final_"+mode)
		})
	}
}

func TestShortcutClearAfterOtherTakesItsDefaultHasNoFalseConflict(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane"})
	sh.App.SetGate(model.GateReady)

	ds := NewDesktopShell(sh)
	defer SetShortcutPauseHook(sh, nil)
	ds.SetPlatformOS("darwin")
	ds.SetShortcutHooks(
		func(acc string, _ func()) error { return nil },
		func(acc string) {},
	)
	sh.OnShortcutChanged = ds.RegisterGlobalShortcut
	sh.OnQuickChatShortcutChanged = ds.RegisterQuickChatShortcut

	// Move QuickChat to Alt+Shift+Q, then set Global to Alt+Space (QuickChat's platform default).
	if err := ds.RegisterQuickChatShortcut("Alt+Shift+Q"); err != nil {
		t.Fatalf("RegisterQuickChatShortcut(Alt+Shift+Q): %v", err)
	}
	if err := sh.App.UpdateQuickChatShortcut("Alt+Shift+Q"); err != nil {
		t.Fatalf("UpdateQuickChatShortcut: %v", err)
	}
	if err := ds.RegisterGlobalShortcut("Alt+Space"); err != nil {
		t.Fatalf("RegisterGlobalShortcut(Alt+Space): %v", err)
	}
	if err := sh.App.UpdateGlobalShortcut("Alt+Space"); err != nil {
		t.Fatalf("UpdateGlobalShortcut: %v", err)
	}

	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabGeneral)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 900)
	tt.Frame()

	// Clearing QuickChat must NOT collide with GlobalShortcut holding Alt+Space (QuickChat's default).
	if err := tt.Click("清除瞬时悬浮问（QuickChat）"); err != nil {
		t.Fatalf("click clear QuickChat: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if sh.App.QuickChatShortcut.Peek() != "" {
		t.Fatalf("expected QuickChat cleared to empty without false conflict rollback, got %q", sh.App.QuickChatShortcut.Peek())
	}
	if !tt.HasText(shortcutClearedNotice) || tt.HasText(shortcutConflictNotice) {
		t.Fatalf("unexpected conflict on clearing QuickChat: texts=%v", tt.Texts())
	}
	assertV25BZeroReactiveDiag(t, tt, "clear_other_holds_default")
}

func TestShortcutHeadlessSettingsWindowsFormattingZeroJitterAndAutoUpdateToggle(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "windows"
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane"})
	sh.App.SetGate(model.GateReady)
	// Align initial stored QuickChat shortcut to Windows platform default.
	if err := sh.App.UpdateQuickChatShortcut(quickchat.DefaultShortcutForPlatform("windows")); err != nil {
		t.Fatalf("UpdateQuickChatShortcut(windows default): %v", err)
	}
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabGeneral)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 900)
	tt.Frame()

	// Windows platform chords render as Alt+Shift+Space and Ctrl+Shift+F; 重置 hidden on defaults.
	if !tt.HasText("Alt+Shift+Space") || !tt.HasText("Ctrl+Shift+F") {
		t.Fatalf("expected Windows formatted defaults, texts=%v", tt.Texts())
	}
	if tt.HasText("重置") {
		t.Fatalf("expected 重置 hidden on Windows defaults, texts=%v", tt.Texts())
	}
	beforeRec, okBefore := tt.Find("瞬时悬浮问（QuickChat）快捷键")
	if !okBefore {
		t.Fatalf("missing QuickChat capsule bounds on Windows")
	}

	// Entering recording mode keeps capsule width >= previous chord width (zero horizontal shrink)
	// and previews Windows modifier prefix Ctrl+Shift+….
	if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
		t.Fatalf("click QuickChat capsule: %v", err)
	}
	tt.Frame()
	duringRec, okDuring := tt.Find("瞬时悬浮问（QuickChat）快捷键")
	if !okDuring {
		t.Fatalf("missing QuickChat capsule bounds during recording")
	}
	if duringRec.W+0.5 < beforeRec.W {
		t.Fatalf("capsule shrank during recording on wide chord Alt+Shift+Space: before=%+v during=%+v", beforeRec, duringRec)
	}
	tt.Key(ui.Ctrl|ui.Shift, ui.KeyUnknown)
	tt.Frame()
	if !tt.HasText("Ctrl+Shift+…") {
		t.Fatalf("expected Windows held modifier preview Ctrl+Shift+…, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// Clear GlobalShortcut then toggle AutoUpdate switch -> GlobalShortcut stays cleared.
	if err := tt.Click("清除全局唤起 Fairy"); err != nil {
		t.Fatalf("click clear Global: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if sh.App.GlobalShortcut.Peek() != "" {
		t.Fatalf("GlobalShortcut = %q, want empty", sh.App.GlobalShortcut.Peek())
	}
	beforeAU := sh.App.AutoUpdate.Peek()
	if err := tt.Click("自动检查更新"); err != nil {
		t.Fatalf("click 自动检查更新 switch: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if sh.App.AutoUpdate.Peek() == beforeAU {
		t.Fatalf("expected AutoUpdate toggled from %v", beforeAU)
	}
	if sh.App.GlobalShortcut.Peek() != "" {
		t.Fatalf("toggling AutoUpdate backfilled cleared GlobalShortcut: %q", sh.App.GlobalShortcut.Peek())
	}
	assertNoEnglishShortcutLeak(t, tt.Texts(), "windows_final")
	assertV25BZeroReactiveDiag(t, tt, "windows_final")
}

func menuHasAcceleratorOrRole(m *mygo.Menu) bool {
	if m == nil {
		return false
	}
	var walk func(items []*mygo.MenuItem) bool
	walk = func(items []*mygo.MenuItem) bool {
		for _, it := range items {
			if it == nil {
				continue
			}
			if strings.TrimSpace(it.Accelerator) != "" || it.Role != "" {
				return true
			}
			if len(it.Submenu) > 0 && walk(it.Submenu) {
				return true
			}
		}
		return false
	}
	return walk(m.Items())
}

func TestShortcutRecordingMenuInterceptionAndLifecycle(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane"})
	sh.App.SetGate(model.GateReady)
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabGeneral)

	// 1. Verify recording-safe app menu strips 100% of accelerators and system roles,
	//    while normal native app menu retains them.
	if !menuHasAcceleratorOrRole(buildNativeAppMenu(sh)) {
		t.Fatalf("expected buildNativeAppMenu to include accelerators and system roles")
	}
	if menuHasAcceleratorOrRole(buildRecordingSafeAppMenu()) {
		t.Fatalf("buildRecordingSafeAppMenu must strip all accelerators and system roles")
	}

	ds := NewDesktopShell(sh)
	defer SetShortcutPauseHook(sh, nil)
	ds.SetPlatformOS("darwin")
	ds.SetAppMenuBuilders(
		func() *mygo.Menu { return buildNativeAppMenu(sh) },
		buildRecordingSafeAppMenu,
	)

	var mu sync.Mutex
	var menuLog []string
	osActive := map[string]bool{}
	var osEvents []string
	ds.SetAppMenuHook(func(m *mygo.Menu) {
		mu.Lock()
		defer mu.Unlock()
		if menuHasAcceleratorOrRole(m) {
			menuLog = append(menuLog, "normal")
		} else {
			menuLog = append(menuLog, "recording_safe")
		}
	})
	ds.SetShortcutHooks(
		func(acc string, _ func()) error {
			mu.Lock()
			defer mu.Unlock()
			osActive[acc] = true
			osEvents = append(osEvents, "reg:"+acc)
			return nil
		},
		func(acc string) {
			mu.Lock()
			defer mu.Unlock()
			delete(osActive, acc)
			osEvents = append(osEvents, "unreg:"+acc)
		},
	)
	sh.OnShortcutChanged = ds.RegisterGlobalShortcut
	sh.OnQuickChatShortcutChanged = ds.RegisterQuickChatShortcut

	ds.InstallNativeAppMenu()
	if err := ds.RegisterGlobalShortcut(sh.App.GlobalShortcut.Peek()); err != nil {
		t.Fatalf("init global shortcut: %v", err)
	}
	if err := ds.RegisterQuickChatShortcut(sh.App.QuickChatShortcut.Peek()); err != nil {
		t.Fatalf("init quickchat shortcut: %v", err)
	}
	if ds.IsAppMenuSwappedForRecording() {
		t.Fatalf("expected normal menu initially")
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

	assertPaused := func(stage string, want bool) {
		t.Helper()
		mu.Lock()
		activeCnt := len(osActive)
		mu.Unlock()
		if ds.IsAppMenuSwappedForRecording() != want {
			t.Fatalf("%s: IsAppMenuSwappedForRecording() = %v, want %v (menuLog=%v)", stage, ds.IsAppMenuSwappedForRecording(), want, menuLog)
		}
		if want && activeCnt != 0 {
			t.Fatalf("%s: expected 0 active OS hotkeys while paused, got %d", stage, activeCnt)
		}
		if !want && activeCnt == 0 {
			t.Fatalf("%s: expected OS hotkeys resumed, got 0", stage)
		}
	}

	// 2. Enter recording on Row 1 -> recording-safe menu active & OS hotkeys paused.
	if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
		t.Fatalf("click Row 1: %v", err)
	}
	tt.Frame()
	assertPaused("row1_enter", true)

	// 3. Direct switch from Row 1 to Row 2 MUST keep pause + recording-safe menu active without any release gap.
	mu.Lock()
	menuBeforeSwitch := len(menuLog)
	osBeforeSwitch := len(osEvents)
	mu.Unlock()
	if err := tt.Click("全局唤起 Fairy快捷键"); err != nil {
		t.Fatalf("click Row 2 directly while Row 1 recording: %v", err)
	}
	tt.Frame()
	tt.Frame()
	assertPaused("row1_to_row2_switch", true)
	mu.Lock()
	if len(menuLog) != menuBeforeSwitch || len(osEvents) != osBeforeSwitch {
		t.Fatalf("direct Row 1 -> Row 2 switch prematurely released menu or hotkeys: menu=%v os=%v", menuLog[menuBeforeSwitch:], osEvents[osBeforeSwitch:])
	}
	mu.Unlock()

	// 4. Exit via Esc restores menu & OS hotkeys.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	assertPaused("after_esc", false)

	// 5. Exit via Tab restores menu & OS hotkeys.
	if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
		t.Fatalf("click Row 1 for Tab: %v", err)
	}
	tt.Frame()
	assertPaused("before_tab", true)
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	assertPaused("after_tab", false)
	if tt.HasText(shortcutRecordingLabel) || tt.HasText(shortcutRecordingHintText) {
		t.Fatalf("Tab must exit recording mode, texts=%v", tt.Texts())
	}

	// 6. Exit via focus blur (clicking another control) restores menu & OS hotkeys.
	if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
		t.Fatalf("click Row 1 for blur: %v", err)
	}
	tt.Frame()
	assertPaused("before_blur", true)
	if err := tt.Focus("全局唤起 Fairy快捷键"); err != nil {
		t.Fatalf("focus Row 2 to blur Row 1: %v", err)
	}
	tt.Frame()
	tt.Frame()
	assertPaused("after_blur", false)

	// 7. Exit via SurfaceBlur (tt.SetFocused(false)) restores menu & OS hotkeys.
	if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
		t.Fatalf("click Row 1 for SurfaceBlur: %v", err)
	}
	tt.Frame()
	assertPaused("before_surface_blur", true)
	tt.SetFocused(false)
	tt.Frame()
	assertPaused("after_surface_blur", false)
	tt.SetFocused(true)
	tt.Frame()

	// 8. Exit via recording a valid chord (Alt+Shift+Q) restores menu & activates new hotkey.
	if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
		t.Fatalf("click Row 1 to record chord: %v", err)
	}
	tt.Frame()
	assertPaused("before_record_chord", true)
	tt.Key(ui.Alt|ui.Shift, ui.KeyQ)
	tt.Frame()
	tt.Frame()
	assertPaused("after_record_chord", false)
	mu.Lock()
	hasNewQC := osActive["Alt+Shift+Q"]
	mu.Unlock()
	if !hasNewQC {
		t.Fatalf("expected Alt+Shift+Q registered after recording complete, active=%v", osActive)
	}

	// 9. Exit via cancel × restores menu & OS hotkeys.
	if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
		t.Fatalf("click Row 1 for cancel ×: %v", err)
	}
	tt.Frame()
	assertPaused("before_cancel_x", true)
	if err := tt.Click("取消录制瞬时悬浮问（QuickChat）"); err != nil {
		t.Fatalf("click cancel ×: %v", err)
	}
	tt.Frame()
	assertPaused("after_cancel_x", false)

	// 10. Exit via tab switch (OnCleanup) restores menu & OS hotkeys.
	if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
		t.Fatalf("click Row 1 for OnCleanup: %v", err)
	}
	tt.Frame()
	assertPaused("before_tab_cleanup", true)
	sh.SettingsTab.Set(SettingsTabAccount)
	tt.Frame()
	assertPaused("after_tab_cleanup", false)

	// 11. Quitting mid-recording (OnWillQuit -> CleanupOnQuit) restores normal menu without transiently re-registering OS hotkeys.
	sh.SettingsTab.Set(SettingsTabGeneral)
	tt.Frame()
	if err := tt.Click("全局唤起 Fairy快捷键"); err != nil {
		t.Fatalf("click Row 2 before quit: %v", err)
	}
	tt.Frame()
	assertPaused("before_quit", true)
	mu.Lock()
	osBeforeQuit := len(osEvents)
	mu.Unlock()
	ds.CleanupOnQuit()
	if ds.IsAppMenuSwappedForRecording() {
		t.Fatalf("CleanupOnQuit must restore normal app menu")
	}
	mu.Lock()
	lastMenu := menuLog[len(menuLog)-1]
	osAfterQuit := osEvents[osBeforeQuit:]
	mu.Unlock()
	if lastMenu != "normal" {
		t.Fatalf("expected last installed menu after CleanupOnQuit to be normal, got %q", lastMenu)
	}
	if len(osAfterQuit) != 0 {
		t.Fatalf("CleanupOnQuit must not transiently re-register OS hotkeys, got %v", osAfterQuit)
	}
	assertV25BZeroReactiveDiag(t, tt, "menu_interception_lifecycle")
}

func TestShortcutPersistFailureFourLayerRollback(t *testing.T) {
	t.Run("prev_non_empty", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "rollback_non_empty.db")
		st, err := model.OpenLocalStore(dbPath)
		if err != nil {
			t.Fatalf("OpenLocalStore: %v", err)
		}
		app := model.NewAppState(st, nil, model.NewMemorySecretStore())
		defer app.Shutdown()
		app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane"})
		app.SetGate(model.GateReady)

		sh := NewShellUI(app)
		sh.PlatformOS = "darwin"
		sh.ActiveRoute.Set(RouteSettings)
		sh.SettingsTab.Set(SettingsTabGeneral)

		ds := NewDesktopShell(sh)
		defer SetShortcutPauseHook(sh, nil)
		ds.SetPlatformOS("darwin")

		var osMu sync.Mutex
		osActive := map[string]bool{}
		var emptyRegErr bool
		ds.SetShortcutHooks(
			func(acc string, _ func()) error {
				osMu.Lock()
				defer osMu.Unlock()
				if strings.TrimSpace(acc) == "" {
					emptyRegErr = true
					return errors.New("empty acc")
				}
				osActive[acc] = true
				return nil
			},
			func(acc string) {
				osMu.Lock()
				defer osMu.Unlock()
				delete(osActive, acc)
			},
		)
		sh.OnShortcutChanged = ds.RegisterGlobalShortcut
		sh.OnQuickChatShortcutChanged = ds.RegisterQuickChatShortcut
		if err := ds.RegisterGlobalShortcut(app.GlobalShortcut.Peek()); err != nil {
			t.Fatalf("init global: %v", err)
		}
		if err := ds.RegisterQuickChatShortcut(app.QuickChatShortcut.Peek()); err != nil {
			t.Fatalf("init qc: %v", err)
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

		// Close SQLite DB so SavePrefs fails.
		if err := st.Close(); err != nil {
			t.Fatalf("Close store: %v", err)
		}

		// 1. Clicking × to clear QuickChat fails SavePrefs -> all 4 layers roll back to Alt+Space.
		if err := tt.Click("清除瞬时悬浮问（QuickChat）"); err != nil {
			t.Fatalf("click clear QuickChat: %v", err)
		}
		tt.Frame()
		tt.Frame()

		if !tt.HasText("⌥ Space") || tt.HasText(shortcutUnassignedLabel) {
			t.Fatalf("UI capsule did not roll back to ⌥ Space on persist failure, texts=%v", tt.Texts())
		}
		if sh.App.QuickChatShortcut.Peek() != "Alt+Space" {
			t.Fatalf("AppState.QuickChatShortcut = %q, want Alt+Space", sh.App.QuickChatShortcut.Peek())
		}
		osMu.Lock()
		qcActive := osActive["Alt+Space"]
		gotEmptyReg := emptyRegErr
		osMu.Unlock()
		if !qcActive || gotEmptyReg {
			t.Fatalf("OS hotkey did not roll back cleanly: qcActive=%v emptyRegErr=%v active=%v", qcActive, gotEmptyReg, osActive)
		}

		// 2. Recording a new chord (Alt+Shift+G) on Global fails SavePrefs -> all 4 layers roll back to CommandOrControl+Shift+F.
		if err := tt.Click("全局唤起 Fairy快捷键"); err != nil {
			t.Fatalf("click Global capsule: %v", err)
		}
		tt.Frame()
		tt.Key(ui.Alt|ui.Shift, ui.KeyG)
		tt.Frame()
		tt.Frame()

		if !tt.HasText("⌘⇧F") {
			t.Fatalf("Global UI capsule did not roll back to ⌘⇧F on persist failure, texts=%v", tt.Texts())
		}
		if sh.App.GlobalShortcut.Peek() != quickchat.DefaultMainShortcut {
			t.Fatalf("AppState.GlobalShortcut = %q, want %q", sh.App.GlobalShortcut.Peek(), quickchat.DefaultMainShortcut)
		}
		osMu.Lock()
		mainRestored := false
		for acc := range osActive {
			if quickchat.ShortcutsConflict(acc, quickchat.DefaultMainShortcut, "darwin") {
				mainRestored = true
			}
		}
		badRemained := osActive["Alt+Shift+G"]
		osMu.Unlock()
		if !mainRestored || badRemained {
			t.Fatalf("OS Global hotkey did not roll back: mainRestored=%v badRemained=%v active=%v", mainRestored, badRemained, osActive)
		}

		// 3. Reopen DB on disk to verify persistence remained untouched.
		stVerify, err := model.OpenLocalStore(dbPath)
		if err != nil {
			t.Fatalf("reopen verify store: %v", err)
		}
		defer stVerify.Close()
		diskPrefs, err := stVerify.LoadPrefs()
		if err != nil {
			t.Fatalf("LoadPrefs verify: %v", err)
		}
		if diskPrefs.QuickChatShortcut != "Alt+Space" || diskPrefs.GlobalShortcut != quickchat.DefaultMainShortcut {
			t.Fatalf("disk prefs unexpectedly changed: %+v", diskPrefs)
		}
		assertV25BZeroReactiveDiag(t, tt, "rollback_non_empty")
	})

	t.Run("prev_empty", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "rollback_empty.db")
		st, err := model.OpenLocalStore(dbPath)
		if err != nil {
			t.Fatalf("OpenLocalStore: %v", err)
		}
		app := model.NewAppState(st, nil, model.NewMemorySecretStore())
		app.SetDispatch(func(fn func()) { fn() })
		defer app.Shutdown()
		app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane"})
		app.SetGate(model.GateReady)
		if err := app.UpdateQuickChatShortcut(""); err != nil {
			t.Fatalf("pre-clear QuickChat: %v", err)
		}

		sh := NewShellUI(app)
		sh.PlatformOS = "darwin"
		sh.ActiveRoute.Set(RouteSettings)
		sh.SettingsTab.Set(SettingsTabGeneral)

		ds := NewDesktopShell(sh)
		defer SetShortcutPauseHook(sh, nil)
		ds.SetPlatformOS("darwin")

		var osMu sync.Mutex
		osActive := map[string]bool{}
		var emptyRegCalled bool
		ds.SetShortcutHooks(
			func(acc string, _ func()) error {
				osMu.Lock()
				defer osMu.Unlock()
				if strings.TrimSpace(acc) == "" {
					emptyRegCalled = true
					return errors.New("empty acc")
				}
				osActive[acc] = true
				return nil
			},
			func(acc string) {
				osMu.Lock()
				defer osMu.Unlock()
				delete(osActive, acc)
			},
		)
		sh.OnShortcutChanged = ds.RegisterGlobalShortcut
		sh.OnQuickChatShortcutChanged = ds.RegisterQuickChatShortcut
		if err := ds.RegisterGlobalShortcut(app.GlobalShortcut.Peek()); err != nil {
			t.Fatalf("init global: %v", err)
		}
		if err := ds.RegisterQuickChatShortcut(""); err != nil {
			t.Fatalf("init empty qc: %v", err)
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

		// Close SQLite DB so SavePrefs fails when user records Alt+Shift+Q on the unassigned row.
		if err := st.Close(); err != nil {
			t.Fatalf("Close store: %v", err)
		}
		if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
			t.Fatalf("click unassigned QuickChat capsule: %v", err)
		}
		tt.Frame()
		tt.Key(ui.Alt|ui.Shift, ui.KeyQ)
		tt.Frame()
		tt.Frame()

		// All 4 layers MUST roll back to "" / 未设置, unbinding Alt+Shift+Q without calling regFn("").
		if !tt.HasText(shortcutUnassignedLabel) {
			t.Fatalf("UI capsule did not roll back to 未设置, texts=%v", tt.Texts())
		}
		if sh.App.QuickChatShortcut.Peek() != "" {
			t.Fatalf("AppState.QuickChatShortcut = %q, want empty", sh.App.QuickChatShortcut.Peek())
		}
		osMu.Lock()
		leakedNew := osActive["Alt+Shift+Q"]
		gotEmptyReg := emptyRegCalled
		osMu.Unlock()
		if leakedNew || gotEmptyReg {
			t.Fatalf("OS hotkey rollback failed for prev==\"\": leakedNew=%v emptyRegCalled=%v active=%v", leakedNew, gotEmptyReg, osActive)
		}

		stVerify, err := model.OpenLocalStore(dbPath)
		if err != nil {
			t.Fatalf("reopen verify store: %v", err)
		}
		defer stVerify.Close()
		diskPrefs, err := stVerify.LoadPrefs()
		if err != nil {
			t.Fatalf("LoadPrefs verify: %v", err)
		}
		if diskPrefs.QuickChatShortcut != "" {
			t.Fatalf("disk QuickChatShortcut = %q, want empty", diskPrefs.QuickChatShortcut)
		}
		assertV25BZeroReactiveDiag(t, tt, "rollback_empty")
	})
}

func TestShortcutKeyboardRecordingEdgeCasesAndMutualExclusion(t *testing.T) {
	origDelay := shortcutStatusDismissDelay
	shortcutStatusDismissDelay = 40 * time.Millisecond
	defer func() { shortcutStatusDismissDelay = origDelay }()

	// 1. P2-4 built-in app menu conflict table checks (macOS Ctrl+Cmd+F, Windows F11 and Ctrl+Y).
	if label, ok := appMenuShortcutName("Ctrl+Super+F", "darwin"); !ok || label != "进入全屏" {
		t.Fatalf("macOS Ctrl+Super+F conflict = (%q, %v), want (进入全屏, true)", label, ok)
	}
	if _, ok := appMenuShortcutName("Ctrl+Super+F", "windows"); ok {
		t.Fatalf("Ctrl+Super+F should not be flagged as mac-only fullscreen menu conflict on Windows")
	}
	if label, ok := appMenuShortcutName("F11", "windows"); !ok || label != "进入全屏" {
		t.Fatalf("Windows F11 conflict = (%q, %v), want (进入全屏, true)", label, ok)
	}
	if _, ok := appMenuShortcutName("F11", "darwin"); ok {
		t.Fatalf("F11 should remain recordable on macOS")
	}
	if label, ok := appMenuShortcutName("Ctrl+Y", "windows"); !ok || label != "重做" {
		t.Fatalf("Windows Ctrl+Y conflict = (%q, %v), want (重做, true)", label, ok)
	}
	if _, ok := appMenuShortcutName("Ctrl+Y", "darwin"); ok {
		t.Fatalf("Ctrl+Y should not be flagged as Windows-only redo conflict on macOS")
	}

	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane"})
	sh.App.SetGate(model.GateReady)
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabGeneral)

	ds := NewDesktopShell(sh)
	defer SetShortcutPauseHook(sh, nil)
	ds.SetPlatformOS("darwin")
	ds.SetShortcutHooks(
		func(acc string, _ func()) error { return nil },
		func(acc string) {},
	)
	sh.OnShortcutChanged = ds.RegisterGlobalShortcut
	sh.OnQuickChatShortcutChanged = ds.RegisterQuickChatShortcut

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 900)
	tt.Frame()

	// 2. P2-3 hover on × clear button triggers group hover cleanly without reactive diagnostics.
	if err := tt.Hover("清除瞬时悬浮问（QuickChat）"); err != nil {
		t.Fatalf("hover clear × button: %v", err)
	}
	tt.Frame()

	// 3. P2-6 #4: Keyboard Enter and Space start recording when capsule is focused.
	if err := tt.Focus("瞬时悬浮问（QuickChat）快捷键"); err != nil {
		t.Fatalf("focus QuickChat capsule: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if !tt.HasText(shortcutRecordingLabel) || !tt.HasText(shortcutRecordingHintText) {
		t.Fatalf("Enter on focused capsule must start recording, texts=%v", tt.Texts())
	}

	// P2-1: Reactive ctx.Modifiers() preview via HoldModifiers + release back to prompt.
	tt.HoldModifiers(ui.Super | ui.Shift)
	tt.Frame()
	if !tt.HasText("⌘⇧…") {
		t.Fatalf("HoldModifiers(Super|Shift) must preview ⌘⇧…, texts=%v", tt.Texts())
	}
	tt.HoldModifiers(0)
	tt.Frame()
	if !tt.HasText(shortcutRecordingLabel) {
		t.Fatalf("releasing modifiers must return to %q, texts=%v", shortcutRecordingLabel, tt.Texts())
	}

	// Cancel with Esc, then re-enter with Space.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText(shortcutRecordingLabel) {
		t.Fatalf("Esc must cancel Enter-started recording")
	}
	tt.Key(0, ui.KeySpace)
	tt.Frame()
	if !tt.HasText(shortcutRecordingLabel) {
		t.Fatalf("Space on focused capsule must start recording, texts=%v", tt.Texts())
	}

	// 4. P2-6 #6: Plain letter A and Shift+A are ignored; F5 is accepted.
	tt.Key(0, ui.KeyA)
	tt.Frame()
	if !tt.HasText(shortcutRecordingHintText) || sh.App.QuickChatShortcut.Peek() != "Alt+Space" {
		t.Fatalf("plain letter A must be ignored during recording, texts=%v val=%q", tt.Texts(), sh.App.QuickChatShortcut.Peek())
	}
	tt.Key(ui.Shift, ui.KeyA)
	tt.Frame()
	if !tt.HasText(shortcutRecordingHintText) || sh.App.QuickChatShortcut.Peek() != "Alt+Space" {
		t.Fatalf("Shift+A must be ignored during recording, texts=%v val=%q", tt.Texts(), sh.App.QuickChatShortcut.Peek())
	}
	tt.HoldModifiers(0)
	tt.Key(0, ui.KeyF5)
	tt.Frame()
	tt.Frame()
	if tt.HasText(shortcutRecordingLabel) || !tt.HasText("F5") {
		t.Fatalf("F5 must be accepted as a valid shortcut, texts=%v", tt.Texts())
	}
	if sh.App.QuickChatShortcut.Peek() != "F5" {
		t.Fatalf("AppState.QuickChatShortcut = %q, want F5", sh.App.QuickChatShortcut.Peek())
	}
	if !tt.HasText(shortcutUpdatedNotice) {
		t.Fatalf("expected %q after recording F5, texts=%v", shortcutUpdatedNotice, tt.Texts())
	}

	// 5. P2-2: Entering recording immediately clears transient green notice and shows recording hint exclusively.
	if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
		t.Fatalf("click QuickChat capsule while green notice visible: %v", err)
	}
	tt.Frame()
	if tt.HasText(shortcutUpdatedNotice) {
		t.Fatalf("entering recording must clear transient green notice %q, texts=%v", shortcutUpdatedNotice, tt.Texts())
	}
	if !tt.HasText(shortcutRecordingHintText) {
		t.Fatalf("expected recording hint %q while recording, texts=%v", shortcutRecordingHintText, tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText(shortcutUpdatedNotice) || tt.HasText(shortcutRecordingHintText) {
		t.Fatalf("exiting recording after clearing notice must show neither green notice nor recording hint, texts=%v", tt.Texts())
	}

	// 6. P2-6 #7: Backspace/Delete while recording on an already-unassigned row exits quietly WITHOUT showing "快捷键已清除".
	if err := tt.Click("清除瞬时悬浮问（QuickChat）"); err != nil {
		t.Fatalf("clear QuickChat: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if !tt.HasText(shortcutClearedNotice) {
		t.Fatalf("expected %q on initial clear", shortcutClearedNotice)
	}
	for _, clearKey := range []ui.Key{ui.KeyBackspace, ui.KeyDelete} {
		if err := tt.Click("瞬时悬浮问（QuickChat）快捷键"); err != nil {
			t.Fatalf("click unassigned capsule: %v", err)
		}
		tt.Frame()
		tt.Key(0, clearKey)
		tt.Frame()
		tt.Frame()
		if tt.HasText(shortcutRecordingLabel) {
			t.Fatalf("key %v must exit recording on unassigned row", clearKey)
		}
		if tt.HasText(shortcutClearedNotice) {
			t.Fatalf("pressing %v on already-unassigned row must NOT show %q, texts=%v", clearKey, shortcutClearedNotice, tt.Texts())
		}
		if !tt.HasText(shortcutUnassignedLabel) {
			t.Fatalf("row must remain %q, texts=%v", shortcutUnassignedLabel, tt.Texts())
		}
	}

	// 7. P2-6 #9: Transient green status notice auto-dismisses deterministically after shortcutStatusDismissDelay.
	if err := tt.Click("重置瞬时悬浮问（QuickChat）"); err != nil {
		t.Fatalf("click 重置 to trigger status auto-dismiss: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if !tt.HasText(shortcutUpdatedNotice) {
		t.Fatalf("expected %q right after reset, texts=%v", shortcutUpdatedNotice, tt.Texts())
	}
	deadline := time.Now().Add(800 * time.Millisecond)
	dismissed := false
	for time.Now().Before(deadline) {
		tt.Frame()
		if !tt.HasText(shortcutUpdatedNotice) {
			dismissed = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !dismissed {
		t.Fatalf("expected %q to auto-dismiss after %v, texts=%v", shortcutUpdatedNotice, shortcutStatusDismissDelay, tt.Texts())
	}
	assertNoEnglishShortcutLeak(t, tt.Texts(), "keyboard_edge_cases")
	assertV25BZeroReactiveDiag(t, tt, "keyboard_edge_cases")
}
