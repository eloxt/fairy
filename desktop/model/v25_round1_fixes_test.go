package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// TestSendMessageInFlightSessionGuardZeroCrossAccountPollution validates [P0-1]:
// When User A has in-flight SendMessageWithAttachments and SendMessageWithEphemeralContext calls
// and logs out / switches to User B before they return, both calls are canceled/dropped cleanly
// with zero pollution to User B's SQLite, MessageLedger, UI signals, or active SSE runs.
func TestSendMessageInFlightSessionGuardZeroCrossAccountPollution(t *testing.T) {
	started := make(chan string, 2)
	release := make(chan struct{})
	var sseHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-shared/messages":
			var req protocol.SendMessageRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			tag := "attach"
			if req.EphemeralContext != nil {
				tag = "ephemeral"
			}
			started <- tag
			// Wait until Logout happens (even if client cancels ctx, simulate a race where
			// server responds right around logout or client ignores cancel).
			<-release
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SendMessageResponse{
				UserMessage: protocol.MessageDTO{
					ID: "u-leak-" + tag, BotID: "bot-shared", Seq: 99,
					Role: protocol.MessageRoleUser, Content: "Account A secret " + tag,
				},
				AssistantMessage: protocol.MessageDTO{
					ID: "a-leak-" + tag, BotID: "bot-shared", Seq: 100,
					Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming,
				},
				RunID: "run-leak-" + tag,
			}))
			return
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-leak-attach/stream",
			r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-leak-ephemeral/stream":
			sseHits.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "p0_1.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-p0-1", secrets, nil)
	app := NewAppState(st, client, secrets)
	app.SetDispatch(func(fn func()) { fn() })
	defer app.Shutdown()

	// Account A active
	app.SetCurrentUser(&protocol.UserDTO{ID: "user-A", Nickname: "Alice"})
	app.SetGate(GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-shared", UserID: "user-A", Name: "Fairy", IsDefault: true}})
	app.SetSelectedBotID("bot-shared")

	var wg sync.WaitGroup
	errs := make(chan error, 2)

	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := app.SendMessageWithAttachments(context.Background(), "bot-shared", "secret attach", nil, nil)
		errs <- err
	}()
	go func() {
		defer wg.Done()
		_, err := app.SendMessageWithEphemeralContext(context.Background(), "bot-shared", "secret ephemeral", &protocol.EphemeralContextDTO{
			AppName: "Notes",
		})
		errs <- err
	}()

	// Wait until both HTTP requests are in flight at the mock server.
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for in-flight send requests")
		}
	}

	// Logout User A (bumps authGen and cancels sessionContext) and switch to User B!
	app.Logout(context.Background(), false)
	app.SetCurrentUser(&protocol.UserDTO{ID: "user-B", Nickname: "Bob"})
	app.SetGate(GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-shared", UserID: "user-B", Name: "Fairy", IsDefault: true}})
	app.SetSelectedBotID("bot-shared")

	close(release)
	wg.Wait()
	close(errs)

	for sendErr := range errs {
		if sendErr == nil {
			t.Fatal("expected in-flight send across logout to return cancellation error, got nil")
		}
	}

	// Assert 0 pollution in User B SQLite, MessageLedger, UI signals, and active SSE runs.
	msgsB, err := st.ListMessages("user-B", "bot-shared", 50)
	if err != nil {
		t.Fatalf("ListMessages user-B: %v", err)
	}
	if len(msgsB) != 0 {
		t.Fatalf("User B SQLite polluted by User A in-flight send: %+v", msgsB)
	}
	if snap := app.Ledger().Snapshot("bot-shared"); len(snap) != 0 {
		t.Fatalf("MessageLedger polluted by User A in-flight send: %+v", snap)
	}
	if uiMsgs := app.Messages.Peek(); len(uiMsgs) != 0 {
		t.Fatalf("UI Messages signal polluted: %+v", uiMsgs)
	}
	if run := app.ActiveRunForBot("bot-shared"); run != nil {
		t.Fatalf("ActiveRunStream polluted by User A in-flight send: %+v", run)
	}
	if sseHits.Load() != 0 {
		t.Fatalf("expected 0 SSE stream hits for canceled Account A runs, got %d", sseHits.Load())
	}
}

// TestMessageLedgerVanishGuardAcceptsAuthoritativeDeletionAndProtectsLiveRace validates [P1-5]:
// (a) When fetchStartedAt > lastLiveWriteAt and no active run holds a deleted message,
//     authoritative fetch removes it cleanly without firing ledger! false positives.
// (b) When a live write races with fetchStartedAt (liveWriteRaced) or an active run holds the message,
//     VanishGuard continues to preserve it.
func TestMessageLedgerVanishGuardAcceptsAuthoritativeDeletionAndProtectsLiveRace(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	l := NewMessageLedger()
	l.SetNowFunc(func() time.Time { return now })

	var vanishCalls int
	l.SetOnVanishGuarded(func(_ string, _ []string) { vanishCalls++ })

	// Seed local messages at T+0.
	l.ApplyLiveWrite("bot-1",
		protocol.MessageDTO{ID: "u-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hi"},
		protocol.MessageDTO{ID: "a-empty-orphan", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming, Content: ""},
	)

	// (a1) Server recovery deleted the empty streaming placeholder; authoritative fetch started AFTER lastLiveWriteAt.
	fetchAfterWrite := now.Add(5 * time.Second)
	merged, vanished := l.ApplyAuthoritativeFetch("bot-1", []protocol.MessageDTO{
		{ID: "u-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hi"},
	}, fetchAfterWrite, "", "", "")

	if len(vanished) != 0 || vanishCalls != 0 {
		t.Fatalf("authoritative server deletion must not trigger VanishGuard: vanished=%v calls=%d", vanished, vanishCalls)
	}
	if len(merged) != 1 || merged[0].ID != "u-1" {
		t.Fatalf("expected only u-1 after authoritative deletion, got %+v", merged)
	}

	// (a2) Server deletes even the last remaining message (empty server response) after lastLiveWriteAt.
	mergedEmpty, vanishedEmpty := l.ApplyAuthoritativeFetch("bot-1", nil, fetchAfterWrite.Add(time.Second), "", "", "")
	if len(vanishedEmpty) != 0 || vanishCalls != 0 {
		t.Fatalf("empty authoritative response must not resurrect deleted message: vanished=%v calls=%d", vanishedEmpty, vanishCalls)
	}
	if len(mergedEmpty) != 0 {
		t.Fatalf("expected 0 messages after authoritative empty response, got %+v", mergedEmpty)
	}

	// (b) Concurrent live write raced with fetchStartedAt -> VanishGuard MUST still protect it!
	fetchBeforeLive := now.Add(10 * time.Second)
	now = now.Add(12 * time.Second)
	l.ApplyLiveWrite("bot-1", protocol.MessageDTO{
		ID: "u-raced", BotID: "bot-1", Seq: 3, Role: protocol.MessageRoleUser, Content: "just sent",
	})
	mergedRaced, vanishedRaced := l.ApplyAuthoritativeFetch("bot-1", []protocol.MessageDTO{
		{ID: "u-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hi"},
	}, fetchBeforeLive, "", "", "")
	if len(vanishedRaced) != 1 || vanishedRaced[0] != "u-raced" || vanishCalls != 1 {
		t.Fatalf("expected VanishGuard to protect raced live write, got vanished=%v calls=%d", vanishedRaced, vanishCalls)
	}
	if len(mergedRaced) != 2 {
		t.Fatalf("expected 2 messages with raced write preserved, got %+v", mergedRaced)
	}
}

// TestHydrateAndResolveQuickChatBotIDReadsMutexCache validates [P2-3] (desktop side):
// HydrateFromCache sets botsCacheSynced=true and ResolveQuickChatBotID reads cachedBots safely under lock.
func TestHydrateAndResolveQuickChatBotIDReadsMutexCache(t *testing.T) {
	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "p2_3.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	u := protocol.UserDTO{ID: "u-cache", Nickname: "Tester", Status: protocol.UserStatusActive}
	if err := st.SaveUser(u); err != nil {
		t.Fatalf("SaveUser: %v", err)
	}
	prefs, _ := st.LoadPrefs()
	prefs.LastUserID = u.ID
	if err := st.SavePrefs(prefs); err != nil {
		t.Fatalf("SavePrefs: %v", err)
	}
	if err := st.ReplaceBots(u.ID, []protocol.BotDTO{
		{ID: "bot-def", UserID: u.ID, Name: "Fairy", IsDefault: true},
		{ID: "bot-work", UserID: u.ID, Name: "Work"},
	}); err != nil {
		t.Fatalf("ReplaceBots: %v", err)
	}

	app := NewAppState(st, nil, NewMemorySecretStore())
	app.SetDispatch(func(fn func()) { fn() })
	defer app.Shutdown()

	if !app.HydrateFromCache() {
		t.Fatal("HydrateFromCache returned false")
	}
	app.mu.RLock()
	synced := app.botsCacheSynced
	app.mu.RUnlock()
	if !synced {
		t.Fatal("expected HydrateFromCache to set botsCacheSynced=true")
	}

	// Concurrent reads via ResolveQuickChatBotID + writes via SetBots must be 0-race.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			id := app.ResolveQuickChatBotID("bot-work")
			if id != "bot-work" && id != "bot-def" {
				t.Errorf("unexpected resolved bot ID %q", id)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			app.SetBots([]protocol.BotDTO{
				{ID: "bot-def", UserID: u.ID, Name: "Fairy", IsDefault: true},
				{ID: "bot-work", UserID: u.ID, Name: "Work"},
			})
		}
	}()
	wg.Wait()
}

// TestRetryAndJumpInFlightSessionGuardZeroCrossAccountPollution validates [R2-P1-1]:
// When User A has in-flight RetryUserMessage and JumpToMessageForBot calls and logs out /
// switches to User B before they return, both calls are canceled/dropped cleanly with zero
// pollution to User B's SQLite, MessageLedger, cachedBotMessages, UI signals, or active SSE runs.
func TestRetryAndJumpInFlightSessionGuardZeroCrossAccountPollution(t *testing.T) {
	started := make(chan string, 2)
	release := make(chan struct{})
	var sseHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-shared/messages/u-retry-A/retry":
			started <- "retry"
			<-release
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SendMessageResponse{
				UserMessage: protocol.MessageDTO{
					ID: "u-retry-A", BotID: "bot-shared", Seq: 41,
					Role: protocol.MessageRoleUser, Content: "Account A retry prompt",
				},
				AssistantMessage: protocol.MessageDTO{
					ID: "a-retry-leak", BotID: "bot-shared", Seq: 42,
					Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming,
				},
				RunID: "run-retry-leak",
			}))
			return
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-shared/messages":
			started <- "jump"
			<-release
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMessagesResponse{
				Messages: []protocol.MessageDTO{
					{
						ID: "u-jump-leak", BotID: "bot-shared", Seq: 12,
						Role: protocol.MessageRoleUser, Content: "Account A jump secret",
					},
				},
				HasMoreBefore: true,
				HasMoreAfter:  true,
			}))
			return
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-retry-leak/stream":
			sseHits.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "r2_p1_1.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-r2-p1-1", secrets, nil)
	app := NewAppState(st, client, secrets)
	app.SetDispatch(func(fn func()) { fn() })
	defer app.Shutdown()

	// Account A active
	app.SetCurrentUser(&protocol.UserDTO{ID: "user-A", Nickname: "Alice"})
	app.SetGate(GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-shared", UserID: "user-A", Name: "Fairy", IsDefault: true}})
	app.SetSelectedBotID("bot-shared")

	var wg sync.WaitGroup
	errs := make(chan error, 2)

	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := app.RetryUserMessage(context.Background(), "bot-shared", protocol.MessageDTO{
			ID: "u-retry-A", BotID: "bot-shared", Seq: 41, Role: protocol.MessageRoleUser, Content: "Account A retry prompt",
		})
		errs <- err
	}()
	go func() {
		defer wg.Done()
		err := app.JumpToMessageForBot(context.Background(), "bot-shared", 12)
		errs <- err
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for in-flight retry/jump requests")
		}
	}

	// Logout User A and switch to User B while HTTP requests are still in flight.
	app.Logout(context.Background(), false)
	app.SetCurrentUser(&protocol.UserDTO{ID: "user-B", Nickname: "Bob"})
	app.SetGate(GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-shared", UserID: "user-B", Name: "Fairy", IsDefault: true}})
	app.SetSelectedBotID("bot-shared")

	close(release)
	wg.Wait()
	close(errs)

	for callErr := range errs {
		if callErr == nil {
			t.Fatal("expected in-flight RetryUserMessage/JumpToMessageForBot across logout to return cancellation error, got nil")
		}
	}

	// Assert 0 pollution in User B SQLite, MessageLedger, cachedBotMessages, UI signals, and active SSE runs.
	msgsB, err := st.ListMessages("user-B", "bot-shared", 50)
	if err != nil {
		t.Fatalf("ListMessages user-B: %v", err)
	}
	if len(msgsB) != 0 {
		t.Fatalf("User B SQLite polluted by User A retry/jump: %+v", msgsB)
	}
	if snap := app.Ledger().Snapshot("bot-shared"); len(snap) != 0 {
		t.Fatalf("MessageLedger polluted by User A retry/jump: %+v", snap)
	}
	app.mu.RLock()
	cachedBot := append([]protocol.MessageDTO(nil), app.cachedBotMessages["bot-shared"]...)
	cachedSel := append([]protocol.MessageDTO(nil), app.cachedMessages...)
	app.mu.RUnlock()
	if len(cachedBot) != 0 || len(cachedSel) != 0 {
		t.Fatalf("cachedBotMessages/cachedMessages polluted: bot=%+v sel=%+v", cachedBot, cachedSel)
	}
	if uiMsgs := app.Messages.Peek(); len(uiMsgs) != 0 {
		t.Fatalf("UI Messages signal polluted: %+v", uiMsgs)
	}
	if bs := app.peekBotState("bot-shared"); bs != nil && len(bs.Messages.Peek()) != 0 {
		t.Fatalf("BotChatState Messages polluted: %+v", bs.Messages.Peek())
	}
	if app.HighlightedSeq.Peek() != 0 {
		t.Fatalf("UI HighlightedSeq polluted: %d", app.HighlightedSeq.Peek())
	}
	if run := app.ActiveRunForBot("bot-shared"); run != nil {
		t.Fatalf("ActiveRunStream polluted by User A retry: %+v", run)
	}
	if sseHits.Load() != 0 {
		t.Fatalf("expected 0 SSE stream hits for canceled Account A retry run, got %d", sseHits.Load())
	}
}
