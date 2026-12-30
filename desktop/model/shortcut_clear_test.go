package model

import (
	"path/filepath"
	"testing"

	"github.com/eloxt/fairy/desktop/quickchat"
)

func TestShortcutClearPersistenceAndRestartNoBackfill(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "shortcut_clear.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}

	// 1. Fresh empty SQLite DB returns platform defaults.
	wantMainDefault := quickchat.DefaultMainShortcut
	wantQCDefault := quickchat.DefaultShortcutForPlatform("")
	initialPrefs, err := st.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs fresh: %v", err)
	}
	if initialPrefs.GlobalShortcut != wantMainDefault {
		t.Fatalf("fresh GlobalShortcut = %q, want %q", initialPrefs.GlobalShortcut, wantMainDefault)
	}
	if initialPrefs.QuickChatShortcut != wantQCDefault {
		t.Fatalf("fresh QuickChatShortcut = %q, want %q", initialPrefs.QuickChatShortcut, wantQCDefault)
	}

	app := NewAppState(st, nil, NewMemorySecretStore())
	app.SetDispatch(func(fn func()) { fn() })

	// 2. Clearing both shortcuts persists "" cleanly with zero errors.
	if err := app.UpdateGlobalShortcut(""); err != nil {
		t.Fatalf("UpdateGlobalShortcut(\"\"): %v", err)
	}
	if err := app.UpdateQuickChatShortcut(""); err != nil {
		t.Fatalf("UpdateQuickChatShortcut(\"\"): %v", err)
	}
	if got := app.GlobalShortcut.Peek(); got != "" {
		t.Fatalf("GlobalShortcut signal = %q, want empty", got)
	}
	if got := app.QuickChatShortcut.Peek(); got != "" {
		t.Fatalf("QuickChatShortcut signal = %q, want empty", got)
	}

	// Verify SQLite presence distinction directly.
	if val, exists, err := st.getMetaWithPresence("global_shortcut"); err != nil || !exists || val != "" {
		t.Fatalf("global_shortcut meta = (%q, exists=%v, err=%v), want (\"\", true, nil)", val, exists, err)
	}
	if val, exists, err := st.getMetaWithPresence("quickchat_shortcut"); err != nil || !exists || val != "" {
		t.Fatalf("quickchat_shortcut meta = (%q, exists=%v, err=%v), want (\"\", true, nil)", val, exists, err)
	}

	// 3. Toggling SetAutoUpdate(false) / SetAutoUpdate(true) must NOT touch or backfill cleared shortcuts.
	if err := app.SetAutoUpdate(false); err != nil {
		t.Fatalf("SetAutoUpdate(false): %v", err)
	}
	if app.AutoUpdate.Peek() != false {
		t.Fatalf("AutoUpdate signal = true, want false")
	}
	if app.GlobalShortcut.Peek() != "" || app.QuickChatShortcut.Peek() != "" {
		t.Fatalf("SetAutoUpdate(false) backfilled cleared shortcuts: main=%q qc=%q", app.GlobalShortcut.Peek(), app.QuickChatShortcut.Peek())
	}
	if err := app.SetAutoUpdate(true); err != nil {
		t.Fatalf("SetAutoUpdate(true): %v", err)
	}
	if app.AutoUpdate.Peek() != true {
		t.Fatalf("AutoUpdate signal = false, want true")
	}
	if app.GlobalShortcut.Peek() != "" || app.QuickChatShortcut.Peek() != "" {
		t.Fatalf("SetAutoUpdate(true) backfilled cleared shortcuts: main=%q qc=%q", app.GlobalShortcut.Peek(), app.QuickChatShortcut.Peek())
	}

	app.Shutdown()
	if err := st.Close(); err != nil {
		t.Fatalf("Close store 1: %v", err)
	}

	// 4. Simulate cold restart: reopen LocalStore and verify both remain "" (no default backfill).
	st2, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("reopen LocalStore: %v", err)
	}
	reloaded, err := st2.LoadPrefs()
	if err != nil {
		_ = st2.Close()
		t.Fatalf("LoadPrefs after restart: %v", err)
	}
	if reloaded.GlobalShortcut != "" || reloaded.QuickChatShortcut != "" {
		_ = st2.Close()
		t.Fatalf("restart backfilled cleared shortcuts: main=%q qc=%q", reloaded.GlobalShortcut, reloaded.QuickChatShortcut)
	}
	app2 := NewAppState(st2, nil, NewMemorySecretStore())
	app2.SetDispatch(func(fn func()) { fn() })
	if app2.GlobalShortcut.Peek() != "" || app2.QuickChatShortcut.Peek() != "" {
		app2.Shutdown()
		_ = st2.Close()
		t.Fatalf("AppState after restart backfilled shortcuts: main=%q qc=%q", app2.GlobalShortcut.Peek(), app2.QuickChatShortcut.Peek())
	}

	// 5. Restore defaults and verify restart reloads defaults cleanly.
	if err := app2.UpdateGlobalShortcut(wantMainDefault); err != nil {
		t.Fatalf("restore GlobalShortcut: %v", err)
	}
	if err := app2.UpdateQuickChatShortcut(wantQCDefault); err != nil {
		t.Fatalf("restore QuickChatShortcut: %v", err)
	}
	app2.Shutdown()
	if err := st2.Close(); err != nil {
		t.Fatalf("Close store 2: %v", err)
	}

	st3, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("reopen LocalStore 3: %v", err)
	}
	defer st3.Close()
	restored, err := st3.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs after restore: %v", err)
	}
	if restored.GlobalShortcut != wantMainDefault || restored.QuickChatShortcut != wantQCDefault {
		t.Fatalf("restored prefs = (%q, %q), want (%q, %q)", restored.GlobalShortcut, restored.QuickChatShortcut, wantMainDefault, wantQCDefault)
	}
}

func TestUpdateGeneralPrefsDoesNotSwallowClearedShortcut(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "general_prefs_clear.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	app := NewAppState(st, nil, NewMemorySecretStore())
	app.SetDispatch(func(fn func()) { fn() })
	defer app.Shutdown()

	if err := app.UpdateGeneralPrefs("", false); err != nil {
		t.Fatalf("UpdateGeneralPrefs(\"\", false): %v", err)
	}
	if got := app.GlobalShortcut.Peek(); got != "" {
		t.Fatalf("GlobalShortcut = %q, want empty", got)
	}
	loaded, err := st.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs: %v", err)
	}
	if loaded.GlobalShortcut != "" || loaded.AutoUpdate != false {
		t.Fatalf("loaded prefs = %+v, want empty GlobalShortcut and AutoUpdate=false", loaded)
	}
}
