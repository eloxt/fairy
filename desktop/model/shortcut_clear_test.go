package model

import (
	"bytes"
	"log"
	"path/filepath"
	"strings"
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

func TestShortcutWhitespaceNormalization(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "shortcut_whitespace.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	app := NewAppState(st, nil, NewMemorySecretStore())
	app.SetDispatch(func(fn func()) { fn() })
	defer app.Shutdown()

	// 1. Writing whitespace-only strings normalizes to "" in signals, prefs, and SQLite.
	if err := app.UpdateGlobalShortcut("   \t "); err != nil {
		t.Fatalf("UpdateGlobalShortcut(whitespace): %v", err)
	}
	if err := app.UpdateQuickChatShortcut("   "); err != nil {
		t.Fatalf("UpdateQuickChatShortcut(whitespace): %v", err)
	}
	if app.GlobalShortcut.Peek() != "" || app.QuickChatShortcut.Peek() != "" {
		t.Fatalf("whitespace shortcuts were not normalized to empty: main=%q qc=%q", app.GlobalShortcut.Peek(), app.QuickChatShortcut.Peek())
	}
	if val, exists, err := st.getMetaWithPresence("global_shortcut"); err != nil || !exists || val != "" {
		t.Fatalf("global_shortcut meta = (%q, exists=%v, err=%v), want (\"\", true, nil)", val, exists, err)
	}
	if val, exists, err := st.getMetaWithPresence("quickchat_shortcut"); err != nil || !exists || val != "" {
		t.Fatalf("quickchat_shortcut meta = (%q, exists=%v, err=%v), want (\"\", true, nil)", val, exists, err)
	}

	// 2. Direct whitespace-only rows in SQLite meta are read as "" (not backfilled to default).
	if err := st.setMeta("global_shortcut", "   "); err != nil {
		t.Fatalf("setMeta global_shortcut: %v", err)
	}
	if err := st.setMeta("quickchat_shortcut", " \t "); err != nil {
		t.Fatalf("setMeta quickchat_shortcut: %v", err)
	}
	loaded, err := st.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs: %v", err)
	}
	if loaded.GlobalShortcut != "" || loaded.QuickChatShortcut != "" {
		t.Fatalf("LoadPrefs must normalize whitespace-only meta rows to empty, got main=%q qc=%q", loaded.GlobalShortcut, loaded.QuickChatShortcut)
	}
}

func TestShortcutClosedDBReturnsRealError(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "shortcut_closed_db.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Real DB error must NOT be misclassified as sql.ErrNoRows (err == nil).
	val, exists, err := st.getMetaWithPresence("global_shortcut")
	if err == nil {
		t.Fatalf("expected non-nil error on closed DB, got val=%q exists=%v err=nil", val, exists)
	}
	if exists {
		t.Fatalf("expected exists=false on closed DB error")
	}
	if _, err := st.getMeta("quickchat_shortcut"); err == nil {
		t.Fatalf("expected non-nil error from getMeta on closed DB")
	}

	// LoadPrefs must log explicit warning rather than silently swallowing DB read errors.
	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	_, _ = st.LoadPrefs()
	if !strings.Contains(logBuf.String(), "LoadPrefs read meta") {
		t.Fatalf("expected LoadPrefs to log warning on closed DB, got %q", logBuf.String())
	}
}

func TestShortcutSavePrefsFailureAtomicRollback(t *testing.T) {
	for _, tc := range []struct {
		name      string
		initMain  string
		initQC    string
		nextMain  string
		nextQC    string
		initAuto  bool
		nextAuto  bool
	}{
		{
			name:     "prev_non_empty",
			initMain: quickchat.DefaultMainShortcut,
			initQC:   "Alt+Space",
			nextMain: "",
			nextQC:   "Alt+Shift+Q",
			initAuto: true,
			nextAuto: false,
		},
		{
			name:     "prev_empty",
			initMain: "",
			initQC:   "",
			nextMain: "Alt+Shift+M",
			nextQC:   "Alt+Shift+Q",
			initAuto: false,
			nextAuto: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "atomic_rollback_"+tc.name+".db")
			st, err := OpenLocalStore(dbPath)
			if err != nil {
				t.Fatalf("OpenLocalStore: %v", err)
			}
			app := NewAppState(st, nil, NewMemorySecretStore())
			app.SetDispatch(func(fn func()) { fn() })
			defer app.Shutdown()

			if err := app.UpdateGlobalShortcut(tc.initMain); err != nil {
				t.Fatalf("init UpdateGlobalShortcut: %v", err)
			}
			if err := app.UpdateQuickChatShortcut(tc.initQC); err != nil {
				t.Fatalf("init UpdateQuickChatShortcut: %v", err)
			}
			if err := app.SetAutoUpdate(tc.initAuto); err != nil {
				t.Fatalf("init SetAutoUpdate: %v", err)
			}

			// Close DB to force SavePrefs failure.
			if err := st.Close(); err != nil {
				t.Fatalf("Close store: %v", err)
			}

			if err := app.UpdateGlobalShortcut(tc.nextMain); err == nil {
				t.Fatalf("expected UpdateGlobalShortcut to fail on closed DB")
			}
			if err := app.UpdateQuickChatShortcut(tc.nextQC); err == nil {
				t.Fatalf("expected UpdateQuickChatShortcut to fail on closed DB")
			}
			if err := app.SetAutoUpdate(tc.nextAuto); err == nil {
				t.Fatalf("expected SetAutoUpdate to fail on closed DB")
			}
			if err := app.UpdateGeneralPrefs(tc.nextMain, tc.nextAuto); err == nil {
				t.Fatalf("expected UpdateGeneralPrefs to fail on closed DB")
			}

			// Signals and in-memory prefs must remain strictly unchanged at prev.
			if got := app.GlobalShortcut.Peek(); got != tc.initMain {
				t.Fatalf("GlobalShortcut mutated on failed SavePrefs: got %q want %q", got, tc.initMain)
			}
			if got := app.QuickChatShortcut.Peek(); got != tc.initQC {
				t.Fatalf("QuickChatShortcut mutated on failed SavePrefs: got %q want %q", got, tc.initQC)
			}
			if got := app.AutoUpdate.Peek(); got != tc.initAuto {
				t.Fatalf("AutoUpdate signal mutated on failed SavePrefs: got %v want %v", got, tc.initAuto)
			}
			if got := app.AutoUpdateEnabled(); got != tc.initAuto {
				t.Fatalf("AutoUpdateEnabled() mutated on failed SavePrefs: got %v want %v", got, tc.initAuto)
			}
			app.mu.RLock()
			inMemMain := app.prefs.GlobalShortcut
			inMemQC := app.prefs.QuickChatShortcut
			inMemAuto := app.prefs.AutoUpdate
			app.mu.RUnlock()
			if inMemMain != tc.initMain || inMemQC != tc.initQC || inMemAuto != tc.initAuto {
				t.Fatalf("in-memory prefs mutated on failed SavePrefs: got (%q, %q, %v), want (%q, %q, %v)",
					inMemMain, inMemQC, inMemAuto, tc.initMain, tc.initQC, tc.initAuto)
			}

			// Reopen SQLite from disk to verify persistence layer stayed strictly at prev.
			stCheck, err := OpenLocalStore(dbPath)
			if err != nil {
				t.Fatalf("reopen store: %v", err)
			}
			defer stCheck.Close()
			diskPrefs, err := stCheck.LoadPrefs()
			if err != nil {
				t.Fatalf("LoadPrefs from disk: %v", err)
			}
			if diskPrefs.GlobalShortcut != tc.initMain || diskPrefs.QuickChatShortcut != tc.initQC || diskPrefs.AutoUpdate != tc.initAuto {
				t.Fatalf("disk prefs mutated unexpectedly: got (%q, %q, %v), want (%q, %q, %v)",
					diskPrefs.GlobalShortcut, diskPrefs.QuickChatShortcut, diskPrefs.AutoUpdate, tc.initMain, tc.initQC, tc.initAuto)
			}
		})
	}
}
