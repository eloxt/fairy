package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV25BLocalPrefsQuickChatShortcutAndAutoContextPersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v25b_prefs.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	// 1. Default QuickChatShortcut matches platform default and stays independent of GlobalShortcut
	prefs, err := st.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs: %v", err)
	}
	wantDefault := quickchat.DefaultShortcutForPlatform("")
	if prefs.QuickChatShortcut != wantDefault {
		t.Fatalf("expected default QuickChatShortcut %q, got %q", wantDefault, prefs.QuickChatShortcut)
	}

	app := NewAppState(st, nil, NewMemorySecretStore())
	app.SetDispatch(func(fn func()) { fn() })
	if err := app.UpdateQuickChatShortcut("Alt+Shift+Q"); err != nil {
		t.Fatalf("UpdateQuickChatShortcut: %v", err)
	}
	if app.QuickChatShortcut.Peek() != "Alt+Shift+Q" {
		t.Fatalf("signal not updated: %q", app.QuickChatShortcut.Peek())
	}
	if app.GlobalShortcut.Peek() != "CommandOrControl+Shift+F" {
		t.Fatalf("GlobalShortcut mutated unexpectedly: %q", app.GlobalShortcut.Peek())
	}
	reloaded, err := st.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs reload: %v", err)
	}
	if reloaded.QuickChatShortcut != "Alt+Shift+Q" || reloaded.GlobalShortcut != "CommandOrControl+Shift+F" {
		t.Fatalf("unexpected reloaded shortcuts: %+v", reloaded)
	}

	// 2. QuickChatAutoContext defaults to true even when loading legacy JSON lacking the key
	_, err = st.db.Exec(
		`INSERT INTO local_tool_settings(user_id, payload, updated_at) VALUES(?, ?, ?)`,
		"u-legacy", `{"permission_mode":"tiered","allow_screen_capture":true}`, 1700000000,
	)
	if err != nil {
		t.Fatalf("insert legacy local_tool_settings: %v", err)
	}
	legacyCfg, err := st.LoadLocalToolsConfig("u-legacy")
	if err != nil {
		t.Fatalf("LoadLocalToolsConfig legacy: %v", err)
	}
	if !legacyCfg.QuickChatAutoContext || !legacyCfg.AllowScreenCapture {
		t.Fatalf("expected legacy config to default QuickChatAutoContext=true while preserving existing flags, got %+v", legacyCfg)
	}

	// 3. Explicit toggle OFF persists cleanly
	legacyCfg.QuickChatAutoContext = false
	if err := st.SaveLocalToolsConfig("u-legacy", legacyCfg); err != nil {
		t.Fatalf("SaveLocalToolsConfig: %v", err)
	}
	afterOff, err := st.LoadLocalToolsConfig("u-legacy")
	if err != nil {
		t.Fatalf("LoadLocalToolsConfig after off: %v", err)
	}
	if afterOff.QuickChatAutoContext {
		t.Fatalf("expected QuickChatAutoContext=false persisted, got true")
	}
}

func TestV25BResolveQuickChatBotAndSendWithEphemeralPreservesMainDraft(t *testing.T) {
	var mu sync.Mutex
	var gotReq protocol.SendMessageRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-2/messages" {
			_ = json.NewDecoder(r.Body).Decode(&gotReq)
			mu.Lock()
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SendMessageResponse{
				UserMessage: protocol.MessageDTO{
					ID: "m-u1", BotID: "bot-2", Seq: 1, Role: protocol.MessageRoleUser, Content: gotReq.Content,
				},
				AssistantMessage: protocol.MessageDTO{
					ID: "m-a1", BotID: "bot-2", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming,
				},
				RunID: "run-qc-1",
			}))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v25b_send.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-1", secrets, nil)
	app := NewAppState(st, client, secrets)
	app.SetDispatch(func(fn func()) { fn() })
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane"})
	app.SetGate(GateReady)
	app.SetBots([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true},
		{ID: "bot-2", UserID: "u1", Name: "工作助手"},
	})

	// Bot resolution: remembered -> default Fairy -> fallback when deleted
	if got := app.ResolveQuickChatBotID(""); got != "bot-1" {
		t.Fatalf("expected default Fairy bot-1, got %q", got)
	}
	if got := app.ResolveQuickChatBotID("bot-2"); got != "bot-2" {
		t.Fatalf("expected remembered bot-2, got %q", got)
	}
	if got := app.ResolveQuickChatBotID("deleted-bot"); got != "bot-1" {
		t.Fatalf("expected fallback to Fairy bot-1 for deleted bot, got %q", got)
	}

	// Main window has an unsent draft on bot-2; QuickChat send must preserve it!
	app.SetSelectedBotID("bot-2")
	bs := app.BotState("bot-2")
	bs.ComposerText.Set("主窗口未发完的长草稿")
	app.ComposerText.Set("主窗口未发完的长草稿")

	resp, err := app.SendMessageWithEphemeralContext(context.Background(), "bot-2", "帮我看一下这个报错", &protocol.EphemeralContextDTO{
		AppName:      "Safari",
		WindowTitle:  "Fairy Docs",
		SelectedText: "nil pointer dereference",
	})
	if err != nil {
		t.Fatalf("SendMessageWithEphemeralContext: %v", err)
	}
	if resp.RunID != "run-qc-1" {
		t.Fatalf("unexpected run ID: %q", resp.RunID)
	}
	if gotReq.EphemeralContext == nil || gotReq.EphemeralContext.AppName != "Safari" || gotReq.EphemeralContext.SelectedText != "nil pointer dereference" {
		t.Fatalf("ephemeral context not forwarded over HTTP: %+v", gotReq.EphemeralContext)
	}
	if bs.ComposerText.Peek() != "主窗口未发完的长草稿" || app.ComposerText.Peek() != "主窗口未发完的长草稿" {
		t.Fatalf("QuickChat send wiped main window unsent draft!")
	}
	app.Shutdown()
}
