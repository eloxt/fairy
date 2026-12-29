package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func strPtr(s string) *string { return &s }

func writeOK(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(protocol.OK(data))
}

func writeErr(w http.ResponseWriter, status int, code protocol.ErrorCode, msg string, details any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(protocol.Fail(code, msg, details))
}

func writeSSEEnvelope(w http.ResponseWriter, id string, event protocol.SSEEventType, runID string, data any) {
	raw, _ := json.Marshal(protocol.SSEEnvelope{
		ID:        id,
		Event:     event,
		RunID:     runID,
		Timestamp: time.Now().UTC(),
		Data:      data,
	})
	fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", id, event, raw)
}

func TestLocalStoreMultiUserIsolationAndHydration(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "fairy_cache.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	userA := protocol.UserDTO{ID: "u-a", Email: "a@fairy.test", Nickname: "Alice", Role: protocol.RoleUser, Status: protocol.UserStatusActive, CreatedAt: now}
	userB := protocol.UserDTO{ID: "u-b", Email: "b@fairy.test", Nickname: "Bob", Role: protocol.RoleAdmin, Status: protocol.UserStatusActive, CreatedAt: now}
	if err := st.SaveUser(userA); err != nil {
		t.Fatalf("SaveUser A: %v", err)
	}
	if err := st.SaveUser(userB); err != nil {
		t.Fatalf("SaveUser B: %v", err)
	}

	botA := protocol.BotDTO{ID: "bot-a", UserID: "u-a", Name: "Fairy A", AvatarIcon: "spark", AvatarColor: "emerald", IsPinned: true, UnreadCount: 2, LastMessageAt: &now, UpdatedAt: now}
	botB := protocol.BotDTO{ID: "bot-b", UserID: "u-b", Name: "Fairy B", AvatarIcon: "terminal", AvatarColor: "sky", LastMessageAt: &now, UpdatedAt: now}
	if err := st.ReplaceBots("u-a", []protocol.BotDTO{botA}); err != nil {
		t.Fatalf("ReplaceBots A: %v", err)
	}
	if err := st.ReplaceBots("u-b", []protocol.BotDTO{botB}); err != nil {
		t.Fatalf("ReplaceBots B: %v", err)
	}

	if err := st.UpsertMessages("u-a", []protocol.MessageDTO{
		{ID: "msg-a1", BotID: "bot-a", UserID: "u-a", Seq: 1, Role: protocol.MessageRoleUser, Content: "hello A", Status: protocol.MessageStatusCompleted, CreatedAt: now},
	}); err != nil {
		t.Fatalf("UpsertMessages A: %v", err)
	}
	if err := st.UpsertMessages("u-b", []protocol.MessageDTO{
		{ID: "msg-b1", BotID: "bot-b", UserID: "u-b", Seq: 1, Role: protocol.MessageRoleUser, Content: "secret B", Status: protocol.MessageStatusCompleted, CreatedAt: now},
	}); err != nil {
		t.Fatalf("UpsertMessages B: %v", err)
	}
	if err := st.SaveDraft("u-a", "bot-a", LocalDraft{Content: "draft A", ReplyToMessageID: "msg-a1", UpdatedAt: now}); err != nil {
		t.Fatalf("SaveDraft: %v", err)
	}
	if err := st.SetSyncCursor("u-a", 42); err != nil {
		t.Fatalf("SetSyncCursor: %v", err)
	}

	// Verify strict user_id isolation
	botsA, _ := st.ListBots("u-a")
	if len(botsA) != 1 || botsA[0].ID != "bot-a" {
		t.Fatalf("expected only bot-a for u-a, got %+v", botsA)
	}
	msgsA, _ := st.ListMessages("u-a", "bot-b", 50)
	if len(msgsA) != 0 {
		t.Fatalf("user u-a must not see u-b messages, got %+v", msgsA)
	}
	cursorA, _ := st.GetSyncCursor("u-a")
	cursorB, _ := st.GetSyncCursor("u-b")
	if cursorA != 42 || cursorB != 0 {
		t.Fatalf("unexpected cursors: A=%d B=%d", cursorA, cursorB)
	}

	// Test cold-start HydrateFromCache for user A
	prefs, _ := st.LoadPrefs()
	prefs.LastUserID = "u-a"
	_ = st.SavePrefs(prefs)
	secrets := NewMemorySecretStore()
	appState := NewAppState(st, nil, secrets)
	if !appState.HydrateFromCache() {
		t.Fatalf("expected HydrateFromCache=true")
	}
	if appState.CurrentUser.Peek() == nil || appState.CurrentUser.Peek().ID != "u-a" {
		t.Fatalf("expected hydrated user u-a")
	}
	if appState.SelectedBotID.Peek() != "bot-a" {
		t.Fatalf("expected hydrated bot-a, got %q", appState.SelectedBotID.Peek())
	}
	if appState.ComposerText.Peek() != "draft A" {
		t.Fatalf("expected hydrated draft A, got %q", appState.ComposerText.Peek())
	}
	if len(appState.Messages.Peek()) != 1 || appState.Messages.Peek()[0].Content != "hello A" {
		t.Fatalf("expected hydrated message hello A")
	}

	// Clear user A data and ensure user B remains untouched
	if err := st.ClearUserData("u-a"); err != nil {
		t.Fatalf("ClearUserData: %v", err)
	}
	if botsAfter, _ := st.ListBots("u-a"); len(botsAfter) != 0 {
		t.Fatalf("expected u-a bots wiped")
	}
	if botsB, _ := st.ListBots("u-b"); len(botsB) != 1 || botsB[0].ID != "bot-b" {
		t.Fatalf("u-b data must remain untouched, got %+v", botsB)
	}
}

func TestClientTokenRotationAndRevocation(t *testing.T) {
	var refreshCalls atomic.Int32
	var revoked atomic.Bool
	exp := time.Now().Add(15 * time.Minute).UTC()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/login":
			writeOK(w, http.StatusOK, protocol.AuthTokenResponse{
				AccessToken:      "access-v1",
				AccessExpiresAt:  exp,
				RefreshToken:     "refresh-v1",
				RefreshExpiresAt: exp.Add(24 * time.Hour),
				User:             protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Status: protocol.UserStatusActive},
			})
		case "/v1/auth/refresh":
			var req protocol.RefreshRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			n := refreshCalls.Add(1)
			if n == 1 {
				if req.RefreshToken != "refresh-v1" {
					t.Errorf("expected refresh-v1, got %q", req.RefreshToken)
				}
				writeOK(w, http.StatusOK, protocol.AuthTokenResponse{
					AccessToken:      "access-v2",
					AccessExpiresAt:  exp,
					RefreshToken:     "refresh-v2",
					RefreshExpiresAt: exp.Add(24 * time.Hour),
					User:             protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Status: protocol.UserStatusActive},
				})
				return
			}
			writeErr(w, http.StatusForbidden, protocol.ErrAccountDisabled, "Account disabled by admin", nil)
		case "/v1/auth/me":
			auth := r.Header.Get("Authorization")
			if auth == "Bearer access-v1" {
				writeErr(w, http.StatusUnauthorized, protocol.ErrUnauthorized, "token expired", nil)
				return
			}
			if auth == "Bearer access-v2" {
				writeOK(w, http.StatusOK, protocol.MeResponse{
					User: protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Status: protocol.UserStatusActive},
				})
				return
			}
			writeErr(w, http.StatusUnauthorized, protocol.ErrUnauthorized, "unauthorized", nil)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	secrets := NewMemorySecretStore()
	c := NewClient(srv.URL, "dev-1", secrets, srv.Client())
	c.SetOnAuthRevoked(func(code protocol.ErrorCode, message string) {
		revoked.Store(true)
	})

	ctx := context.Background()
	if _, err := c.Login(ctx, "u1@fairy.test", "secret"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	if tok, _ := secrets.Get(refreshTokenSecretKey); tok != "refresh-v1" {
		t.Fatalf("expected refresh-v1 in secret store, got %q", tok)
	}

	// Me() hits 401 on access-v1 -> auto-refreshes -> rotates refresh-v2 -> retries with access-v2
	u, err := c.Me(ctx)
	if err != nil {
		t.Fatalf("Me after refresh: %v", err)
	}
	if u.ID != "u1" {
		t.Fatalf("unexpected user: %+v", u)
	}
	if tok, _ := secrets.Get(refreshTokenSecretKey); tok != "refresh-v2" {
		t.Fatalf("expected rotated refresh-v2 in secret store, got %q", tok)
	}

	// Second refresh hits ERR_ACCOUNT_DISABLED -> wipes secret store and triggers revocation callback
	if _, err := c.Refresh(ctx); err == nil {
		t.Fatalf("expected error on disabled refresh")
	}
	if !revoked.Load() {
		t.Fatalf("expected OnAuthRevoked to fire")
	}
	if c.HasRefreshToken() {
		t.Fatalf("refresh token must be wiped on revocation")
	}
}

func TestPendingApprovalGateAndTransitionToReady(t *testing.T) {
	var approved atomic.Bool
	now := time.Now().UTC()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/login":
			writeOK(w, http.StatusOK, protocol.AuthTokenResponse{
				AccessToken:      "tok-pending",
				AccessExpiresAt:  now.Add(15 * time.Minute),
				RefreshToken:     "ref-pending",
				RefreshExpiresAt: now.Add(24 * time.Hour),
				User:             protocol.UserDTO{ID: "u-new", Email: "new@fairy.test", Nickname: "Newbie", Role: protocol.RoleUser, Status: protocol.UserStatusPending, CreatedAt: now},
			})
		case "/v1/auth/me":
			st := protocol.UserStatusPending
			if approved.Load() {
				st = protocol.UserStatusActive
			}
			writeOK(w, http.StatusOK, protocol.MeResponse{
				User: protocol.UserDTO{ID: "u-new", Email: "new@fairy.test", Nickname: "Newbie", Role: protocol.RoleUser, Status: st, CreatedAt: now},
			})
		case "/v1/sync/bootstrap":
			writeOK(w, http.StatusOK, protocol.SyncBootstrapResponse{
				User:      protocol.UserDTO{ID: "u-new", Email: "new@fairy.test", Nickname: "Newbie", Role: protocol.RoleUser, Status: protocol.UserStatusActive, CreatedAt: now},
				Models:    []protocol.ModelDTO{{ID: "m1", DisplayName: "Claude Sonnet", IsDefault: true, IsEnabled: true}},
				Bots:      []protocol.BotDTO{{ID: "bot-fairy", UserID: "u-new", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, UpdatedAt: now}},
				ChangeSeq: 5,
			})
		case "/v1/bots/bot-fairy/messages":
			writeOK(w, http.StatusOK, protocol.ListMessagesResponse{Messages: nil})
		case "/v1/memories":
			writeOK(w, http.StatusOK, protocol.ListMemoriesResponse{Budget: protocol.MemoryBudgetDTO{MaxTokens: 2500, MaxCount: 100}})
		case "/v1/memories/revisions":
			writeOK(w, http.StatusOK, protocol.ListMemoryRevisionsResponse{})
		case "/v1/memories/blocklist":
			writeOK(w, http.StatusOK, protocol.ListMemoryBlocklistResponse{})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "cache.db"))
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-1", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	ctx := context.Background()
	if err := app.Login(ctx, "new@fairy.test", "pw"); err != nil {
		t.Fatalf("Login pending user: %v", err)
	}
	if app.Gate.Peek() != GatePending {
		t.Fatalf("expected GatePending, got %s", app.Gate.Peek())
	}

	// Admin approves -> RefreshAccountStatus unlocks GateReady & bootstraps default Fairy bot
	approved.Store(true)
	if err := app.RefreshAccountStatus(ctx); err != nil {
		t.Fatalf("RefreshAccountStatus: %v", err)
	}
	if app.Gate.Peek() != GateReady {
		t.Fatalf("expected GateReady after approval, got %s", app.Gate.Peek())
	}
	if len(app.Bots.Peek()) != 1 || app.Bots.Peek()[0].Name != "Fairy" {
		t.Fatalf("expected default Fairy bot after approval, got %+v", app.Bots.Peek())
	}
}

func TestChatSSEResumeStopZeroCharAndCrossBotConcurrency(t *testing.T) {
	var mu sync.Mutex
	streamAttempts := map[string]int{}
	lastEventIDs := map[string]string{}
	run2Stopped := make(chan struct{})
	var run2StopOnce sync.Once
	now := time.Now().UTC()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/messages":
			writeOK(w, http.StatusCreated, protocol.SendMessageResponse{
				UserMessage:      protocol.MessageDTO{ID: "u-m1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hello 1", Status: protocol.MessageStatusCompleted, CreatedAt: now},
				AssistantMessage: protocol.MessageDTO{ID: "a-m1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming, CreatedAt: now},
				RunID:            "run-1",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-2/messages":
			writeOK(w, http.StatusCreated, protocol.SendMessageResponse{
				UserMessage:      protocol.MessageDTO{ID: "u-m2", BotID: "bot-2", Seq: 1, Role: protocol.MessageRoleUser, Content: "hello 2", Status: protocol.MessageStatusCompleted, CreatedAt: now},
				AssistantMessage: protocol.MessageDTO{ID: "a-m2", BotID: "bot-2", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming, CreatedAt: now},
				RunID:            "run-2",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-1/stream":
			mu.Lock()
			streamAttempts["run-1"]++
			attempt := streamAttempts["run-1"]
			if lid := r.Header.Get("Last-Event-ID"); lid != "" {
				lastEventIDs["run-1"] = lid
			}
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			if attempt == 1 {
				// First attempt sends recall_meta + partial delta, then drops connection to test Last-Event-ID resume
				writeSSEEnvelope(w, "1", protocol.SSEEventRecallMeta, "run-1", protocol.RecallMetaDTO{
					Summary:         "Recalled 1 cold memory",
					ColdMemoryCount: 1,
				})
				writeSSEEnvelope(w, "2", protocol.SSEEventDelta, "run-1", protocol.SSEDeltaPayload{Text: "Hello "})
				flusher.Flush()
				return
			}
			// Resumed attempt sends remaining delta + memory_event + done
			writeSSEEnvelope(w, "3", protocol.SSEEventDelta, "run-1", protocol.SSEDeltaPayload{Text: "Fairy!"})
			writeSSEEnvelope(w, "4", protocol.SSEEventMemoryEvent, "run-1", protocol.MemoryEventDTO{
				Action:     protocol.MemoryActionCreate,
				Scope:      protocol.MemoryScopeGlobal,
				MemoryID:   strPtr("mem-1"),
				RevisionID: "rev-1",
				Summary:    "Likes Go",
				CanRevert:  true,
			})
			writeSSEEnvelope(w, "5", protocol.SSEEventDone, "run-1", protocol.SSEDonePayload{
				Message: protocol.MessageDTO{
					ID:           "a-m1",
					BotID:        "bot-1",
					UserID:       "u1",
					Seq:          2,
					Role:         protocol.MessageRoleAssistant,
					Content:      "Hello Fairy!",
					Status:       protocol.MessageStatusCompleted,
					RecallMeta:   &protocol.RecallMetaDTO{Summary: "Recalled 1 cold memory", ColdMemoryCount: 1},
					MemoryEvents: []protocol.MemoryEventDTO{{Action: protocol.MemoryActionCreate, Scope: protocol.MemoryScopeGlobal, MemoryID: strPtr("mem-1"), RevisionID: "rev-1", Summary: "Likes Go", CanRevert: true}},
					CreatedAt:    now,
				},
			})
			flusher.Flush()
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-2/stream":
			// Hold open until client calls StopRun, then emit stopped event
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
			select {
			case <-run2Stopped:
				writeSSEEnvelope(w, "1", protocol.SSEEventStopped, "run-2", protocol.SSEStoppedPayload{
					EmptyCanceled: true,
				})
				flusher.Flush()
			case <-r.Context().Done():
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v1/runs/run-2/stop":
			run2StopOnce.Do(func() { close(run2Stopped) })
			writeOK(w, http.StatusOK, protocol.StopRunResponse{
				RunID:         "run-2",
				Status:        protocol.MessageStatusStopped,
				EmptyCanceled: true, // 0-char stop!
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/messages":
			writeOK(w, http.StatusOK, protocol.ListMessagesResponse{Messages: []protocol.MessageDTO{
				{ID: "u-m1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hello 1", Status: protocol.MessageStatusCompleted, CreatedAt: now},
				{ID: "a-m1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "Hello Fairy!", Status: protocol.MessageStatusCompleted, CreatedAt: now},
			}})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "chat.db"))
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-1", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.SetGate(GateReady)
	app.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u1", Name: "Bot One"},
		{ID: "bot-2", UserID: "u1", Name: "Bot Two"},
	})
	app.SetSelectedBotID("bot-1")

	ctx := context.Background()
	// Start bot-2 stream first (cross-bot concurrency)
	if _, err := app.SendMessage(ctx, "bot-2", "hello 2", nil); err != nil {
		t.Fatalf("SendMessage bot-2: %v", err)
	}
	// Simultaneously start bot-1 stream
	if _, err := app.SendMessage(ctx, "bot-1", "hello 1", nil); err != nil {
		t.Fatalf("SendMessage bot-1: %v", err)
	}

	isStreaming := func(botID string) bool {
		var active bool
		app.RunOnUI(func() { active = app.StreamingBotIDs.Peek()[botID] })
		return active
	}

	// Wait for bot-1 to resume via Last-Event-ID and complete
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !isStreaming("bot-1") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if isStreaming("bot-1") {
		t.Fatalf("bot-1 stream did not finish in time")
	}
	mu.Lock()
	lid := lastEventIDs["run-1"]
	mu.Unlock()
	if lid != "2" {
		t.Fatalf("expected Last-Event-ID=2 on reconnect, got %q", lid)
	}
	if !isStreaming("bot-2") {
		t.Fatalf("expected bot-2 still streaming concurrently")
	}

	// Verify bot-1 completed message & recall_meta & memory_event persisted
	msgs1, _ := st.ListMessages("u1", "bot-1", 10)
	if len(msgs1) != 2 || msgs1[1].Content != "Hello Fairy!" || msgs1[1].RecallMeta == nil || len(msgs1[1].MemoryEvents) != 1 {
		t.Fatalf("unexpected persisted bot-1 messages: %+v", msgs1)
	}

	// Now stop bot-2 with 0 generated characters -> assistant bubble removed, user prompt retryable!
	app.SetSelectedBotID("bot-2")
	app.RunOnUI(func() {
		app.Messages.Set([]protocol.MessageDTO{
			{ID: "u-m2", BotID: "bot-2", Seq: 1, Role: protocol.MessageRoleUser, Content: "hello 2", Status: protocol.MessageStatusCompleted},
			{ID: "a-m2", BotID: "bot-2", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming},
		})
	})
	stopResp, err := app.StopRun(ctx, "bot-2")
	if err != nil {
		t.Fatalf("StopRun bot-2: %v", err)
	}
	if !stopResp.EmptyCanceled {
		t.Fatalf("expected EmptyCanceled=true")
	}
	var retryable bool
	var msgsAfter []protocol.MessageDTO
	app.RunOnUI(func() {
		retryable = app.RetryableMsgIDs.Peek()["u-m2"]
		msgsAfter = append([]protocol.MessageDTO(nil), app.Messages.Peek()...)
	})
	if !retryable {
		t.Fatalf("expected u-m2 marked retryable after 0-char stop")
	}
	if len(msgsAfter) != 1 || msgsAfter[0].ID != "u-m2" {
		t.Fatalf("expected empty assistant bubble hidden after 0-char stop, got %+v", msgsAfter)
	}
}

func TestMemoryOptimisticLock409PreservesDraftAndRevert(t *testing.T) {
	var mu sync.Mutex
	serverMem := protocol.MemoryDTO{
		ID:      "mem-1",
		Scope:   protocol.MemoryScopeGlobal,
		Tier:    protocol.MemoryTierHot,
		Status:  protocol.MemoryStatusActive,
		Content: "Updated remotely on phone",
		Version: 3,
	}
	var lastPutVersion int
	var revertedRevID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/memories/mem-1":
			var req protocol.UpdateMemoryRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			defer mu.Unlock()
			lastPutVersion = req.Version
			if req.Version != serverMem.Version {
				writeErr(w, http.StatusConflict, protocol.ErrConflict, "version mismatch", protocol.MemoryConflictDetails{
					ExpectedVersion: req.Version,
					Latest:          serverMem,
				})
				return
			}
			if req.Content != nil {
				serverMem.Content = *req.Content
			}
			serverMem.Version++
			writeOK(w, http.StatusOK, serverMem)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/memories/revisions/rev-9/revert":
			mu.Lock()
			revertedRevID = "rev-9"
			serverMem.Content = "Original before auto-memory"
			serverMem.Version++
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.RevertMemoryRevisionResponse{
				RevertRevision:    protocol.MemoryRevisionDTO{ID: "rev-10", Action: protocol.MemoryActionRevert},
				RestoredMemoryIDs: []string{"mem-1"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			mu.Lock()
			m := serverMem
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.ListMemoriesResponse{
				Scope:    protocol.MemoryScopeGlobal,
				Memories: []protocol.MemoryDTO{m},
				Budget:   protocol.MemoryBudgetDTO{UsedTokens: 2100, MaxTokens: 2500, SoftMaxTokens: 3000, UsedCount: 80, MaxCount: 100, SoftMaxCount: 120, UsageRatio: 0.84, Warning: true},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/revisions":
			writeOK(w, http.StatusOK, protocol.ListMemoryRevisionsResponse{})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/blocklist":
			writeOK(w, http.StatusOK, protocol.ListMemoryBlocklistResponse{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "mem.db"))
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-1", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})

	ctx := context.Background()
	staleMem := protocol.MemoryDTO{ID: "mem-1", Scope: protocol.MemoryScopeGlobal, Content: "Old local text", Version: 2}
	_, err := app.UpdateMemory(ctx, staleMem, "My carefully edited draft", false, nil, false)
	if err == nil {
		t.Fatalf("expected 409 conflict error")
	}
	conflict := app.MemoryConflict.Peek()
	if conflict == nil {
		t.Fatalf("expected MemoryConflict draft to be set")
	}
	if conflict.DraftContent != "My carefully edited draft" {
		t.Fatalf("user draft was lost! got %q", conflict.DraftContent)
	}
	if conflict.ServerLatest.Version != 3 || conflict.ServerLatest.Content != "Updated remotely on phone" {
		t.Fatalf("unexpected ServerLatest: %+v", conflict.ServerLatest)
	}

	// Overwrite with latest version succeeds and clears conflict
	if err := app.ResolveMemoryConflictOverwrite(ctx); err != nil {
		t.Fatalf("ResolveMemoryConflictOverwrite: %v", err)
	}
	if app.MemoryConflict.Peek() != nil {
		t.Fatalf("expected MemoryConflict cleared after overwrite")
	}
	mu.Lock()
	verUsed := lastPutVersion
	mu.Unlock()
	if verUsed != 3 {
		t.Fatalf("expected overwrite to send version=3, got %d", verUsed)
	}

	// Atomic revert
	if err := app.RevertRevision(ctx, "rev-9", protocol.MemoryScopeGlobal, nil); err != nil {
		t.Fatalf("RevertRevision: %v", err)
	}
	mu.Lock()
	gotRev := revertedRevID
	mu.Unlock()
	if gotRev != "rev-9" {
		t.Fatalf("expected rev-9 reverted, got %q", gotRev)
	}
	if len(app.GlobalMemory.Memories.Peek()) != 1 || app.GlobalMemory.Memories.Peek()[0].Content != "Original before auto-memory" {
		t.Fatalf("expected reverted memory refreshed in signal, got %+v", app.GlobalMemory.Memories.Peek())
	}
}

func TestIncrementalSyncResetNeededAndRealtimeRevocation(t *testing.T) {
	var changesCall atomic.Int32
	var bootstrapCalls atomic.Int32
	now := time.Now().UTC()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sync/changes":
			n := changesCall.Add(1)
			if n == 1 {
				writeOK(w, http.StatusOK, protocol.SyncChangesResponse{
					Events: []protocol.SyncEventDTO{
						{
							ChangeSeq:  11,
							UserID:     "u1",
							EntityType: protocol.SyncEntityMessage,
							EntityID:   "m-sync-1",
							Op:         protocol.SyncOpUpsert,
							Payload: protocol.MessageDTO{
								ID: "m-sync-1", BotID: "bot-1", UserID: "u1", Seq: 10, Role: protocol.MessageRoleAssistant, Content: "synced msg", Status: protocol.MessageStatusCompleted, CreatedAt: now,
							},
							CreatedAt: now,
						},
					},
					LatestSeq: 11,
				})
				return
			}
			// Second call signals reset_needed -> must fall back to full bootstrap
			writeOK(w, http.StatusOK, protocol.SyncChangesResponse{ResetNeeded: true})
		case "/v1/sync/bootstrap":
			bootstrapCalls.Add(1)
			writeOK(w, http.StatusOK, protocol.SyncBootstrapResponse{
				User:      protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Role: protocol.RoleUser, Status: protocol.UserStatusActive, CreatedAt: now},
				Bots:      []protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", UpdatedAt: now}},
				ChangeSeq: 99,
			})
		case "/v1/sync/events":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			env, _ := json.Marshal(protocol.UserEventEnvelope{
				Event:     protocol.UserEventAccountRevoked,
				UserID:    "u1",
				Timestamp: now,
				Data: protocol.AccountRevokedEventData{
					Reason: "admin_disabled",
					Status: protocol.UserStatusDisabled,
				},
			})
			fmt.Fprintf(w, "id: 100\nevent: account_revoked\ndata: %s\n\n", env)
			flusher.Flush()
		case "/v1/bots/bot-1/messages":
			writeOK(w, http.StatusOK, protocol.ListMessagesResponse{Messages: nil})
		case "/v1/memories":
			writeOK(w, http.StatusOK, protocol.ListMemoriesResponse{})
		case "/v1/memories/revisions":
			writeOK(w, http.StatusOK, protocol.ListMemoryRevisionsResponse{})
		case "/v1/memories/blocklist":
			writeOK(w, http.StatusOK, protocol.ListMemoryBlocklistResponse{})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "sync.db"))
	defer st.Close()
	secrets := NewMemorySecretStore()
	_ = secrets.Set(refreshTokenSecretKey, "ref-valid")
	client := NewClient(srv.URL, "dev-1", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Status: protocol.UserStatusActive})
	app.SetGate(GateReady)
	app.SetSelectedBotID("bot-1")
	_ = st.SetSyncCursor("u1", 10)

	ctx := context.Background()
	applied, err := app.SyncChanges(ctx)
	if err != nil || applied != 1 {
		t.Fatalf("SyncChanges #1: applied=%d err=%v", applied, err)
	}
	if cur, _ := st.GetSyncCursor("u1"); cur != 11 {
		t.Fatalf("expected cursor 11, got %d", cur)
	}
	if len(app.Messages.Peek()) != 1 || app.Messages.Peek()[0].Content != "synced msg" {
		t.Fatalf("expected synced message in active timeline, got %+v", app.Messages.Peek())
	}

	// Second call triggers reset_needed -> full bootstrap -> cursor jumps to 99
	if _, err := app.SyncChanges(ctx); err != nil {
		t.Fatalf("SyncChanges reset_needed: %v", err)
	}
	if bootstrapCalls.Load() != 1 {
		t.Fatalf("expected 1 bootstrap fallback, got %d", bootstrapCalls.Load())
	}
	if cur, _ := st.GetSyncCursor("u1"); cur != 99 {
		t.Fatalf("expected cursor 99 after fallback bootstrap, got %d", cur)
	}

	// StartRealtimeLoop receives account_revoked -> instant wipe & GateDisabled
	rtCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.StartRealtimeLoop(rtCtx)
	getGate := func() AuthGate {
		var g AuthGate
		app.RunOnUI(func() { g = app.Gate.Peek() })
		return g
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if getGate() == GateDisabled {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if getGate() != GateDisabled {
		t.Fatalf("expected instant GateDisabled on account_revoked, got %s", app.Gate.Peek())
	}
	if client.HasRefreshToken() {
		t.Fatalf("expected refresh token wiped on account_revoked")
	}
	if botsLeft, _ := st.ListBots("u1"); len(botsLeft) != 0 {
		t.Fatalf("expected local SQLite user data wiped on account_revoked")
	}
}

func TestUsageAndAdminLoaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/usage/me":
			writeOK(w, http.StatusOK, protocol.UserUsageResponse{
				Today: protocol.UsagePeriodSummary{
					Total:      protocol.TokenUsageSummary{InputTokens: 1000, CacheReadTokens: 4000, OutputTokens: 500, CostUSDMicros: 25000, CacheHitRate: 0.8},
					ChatMain:   protocol.TokenUsageSummary{CostUSDMicros: 20000},
					Background: protocol.TokenUsageSummary{CostUSDMicros: 5000},
					ByBot:      []protocol.BotUsageSummary{{BotID: strPtr("b1"), BotName: "Fairy", Summary: protocol.TokenUsageSummary{CostUSDMicros: 25000}}},
				},
				ThisMonth: protocol.UsagePeriodSummary{
					Total: protocol.TokenUsageSummary{InputTokens: 10000, CacheReadTokens: 40000, OutputTokens: 5000, CostUSDMicros: 250000, CacheHitRate: 0.8},
				},
				AllTime: protocol.UsagePeriodSummary{
					Total: protocol.TokenUsageSummary{CostUSDMicros: 1250000},
				},
			})
		case "/v1/admin/users":
			writeOK(w, http.StatusOK, protocol.AdminListUsersResponse{Users: []protocol.UserDTO{{ID: "u-pending", Email: "p@fairy.test", Status: protocol.UserStatusPending}}})
		case "/v1/admin/models":
			writeOK(w, http.StatusOK, protocol.AdminListModelsResponse{Models: []protocol.AdminModelDTO{{ModelDTO: protocol.ModelDTO{ID: "m1", DisplayName: "Claude Sonnet", IsDefault: true, IsEnabled: true}}}})
		case "/v1/admin/settings":
			writeOK(w, http.StatusOK, protocol.SystemSettingsDTO{MemoryBudget: protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2}})
		case "/v1/admin/usage":
			writeOK(w, http.StatusOK, protocol.AdminUsageResponse{
				Total:  protocol.TokenUsageSummary{CostUSDMicros: 5000000},
				ByUser: []protocol.AdminUserUsageRow{{UserID: "u1", Nickname: "Owner", Email: "o@fairy.test", Summary: protocol.TokenUsageSummary{CostUSDMicros: 5000000}}},
			})
		default:
			if strings.HasPrefix(r.URL.Path, "/v1/") {
				writeOK(w, http.StatusOK, map[string]any{})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "usage.db"))
	defer st.Close()
	client := NewClient(srv.URL, "dev-1", NewMemorySecretStore(), srv.Client())
	app := NewAppState(st, client, NewMemorySecretStore())

	ctx := context.Background()
	if err := app.LoadMyUsage(ctx); err != nil {
		t.Fatalf("LoadMyUsage: %v", err)
	}
	if app.MyUsage.Peek() == nil || app.MyUsage.Peek().Today.Total.CostUSDMicros != 25000 {
		t.Fatalf("unexpected MyUsage: %+v", app.MyUsage.Peek())
	}

	if err := app.LoadAdminAll(ctx); err != nil {
		t.Fatalf("LoadAdminAll: %v", err)
	}
	if len(app.AdminUsers.Peek()) != 1 || len(app.AdminModels.Peek()) != 1 || app.AdminSettings.Peek() == nil || app.AdminUsage.Peek() == nil {
		t.Fatalf("admin signals not fully populated")
	}
}

func TestClientMsgIDPureUUIDAndInPlaceRetry(t *testing.T) {
	var mu sync.Mutex
	var gotClientMsgID string
	var sendCalls int
	var retryCalls int
	var retryBody string
	now := time.Now().UTC()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/messages":
			var req protocol.SendMessageRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			sendCalls++
			gotClientMsgID = req.ClientMsgID
			mu.Unlock()
			writeOK(w, http.StatusCreated, protocol.SendMessageResponse{
				UserMessage:      protocol.MessageDTO{ID: "u-m1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: req.Content, Status: protocol.MessageStatusCompleted, CreatedAt: now},
				AssistantMessage: protocol.MessageDTO{ID: "a-m1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming, CreatedAt: now},
				RunID:            "run-init",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/messages/u-m1/retry":
			var raw json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&raw)
			mu.Lock()
			retryCalls++
			retryBody = strings.TrimSpace(string(raw))
			mu.Unlock()
			writeOK(w, http.StatusCreated, protocol.SendMessageResponse{
				UserMessage:      protocol.MessageDTO{ID: "u-m1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hello uuid", Status: protocol.MessageStatusCompleted, CreatedAt: now},
				AssistantMessage: protocol.MessageDTO{ID: "a-m2", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming, CreatedAt: now},
				RunID:            "run-retry",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-init/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			writeSSEEnvelope(w, "1", protocol.SSEEventError, "run-init", protocol.SSEErrorPayload{Message: "upstream timeout"})
			flusher.Flush()
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-retry/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			writeSSEEnvelope(w, "1", protocol.SSEEventDone, "run-retry", protocol.SSEDonePayload{
				Message: protocol.MessageDTO{ID: "a-m2", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "Retried reply", Status: protocol.MessageStatusCompleted, CreatedAt: now},
			})
			flusher.Flush()
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "retry.db"))
	defer st.Close()
	client := NewClient(srv.URL, "dev-1", NewMemorySecretStore(), srv.Client())
	app := NewAppState(st, client, NewMemorySecretStore())
	defer app.Shutdown()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.SetSelectedBotID("bot-1")

	ctx := context.Background()
	resp, err := app.SendMessage(ctx, "bot-1", "hello uuid", nil)
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	// Verify P0-2: client_msg_id is pure UUID (no "cm_" prefix)
	mu.Lock()
	cid := gotClientMsgID
	mu.Unlock()
	if strings.HasPrefix(cid, "cm_") {
		t.Fatalf("client_msg_id must not have cm_ prefix, got %q", cid)
	}
	if _, err := uuid.Parse(cid); err != nil {
		t.Fatalf("client_msg_id must be valid UUID, got %q: %v", cid, err)
	}

	// Wait for run-init error event to finish
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if app.ActiveRunForBot("bot-1") == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Remove failed assistant bubble to simulate clean retry state, then call RetryUserMessage
	app.RunOnUI(func() {
		app.Messages.Set([]protocol.MessageDTO{resp.UserMessage})
	})

	retryResp, err := app.RetryUserMessage(ctx, "bot-1", resp.UserMessage)
	if err != nil {
		t.Fatalf("RetryUserMessage: %v", err)
	}
	if retryResp.RunID != "run-retry" || retryResp.UserMessage.ID != "u-m1" || retryResp.AssistantMessage.ID != "a-m2" {
		t.Fatalf("unexpected retry response: %+v", retryResp)
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if app.ActiveRunForBot("bot-1") == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	sc, rc, rb := sendCalls, retryCalls, retryBody
	mu.Unlock()
	if sc != 1 || rc != 1 || rb != "{}" {
		t.Fatalf("expected 1 send + 1 retry with '{}', got send=%d retry=%d body=%q", sc, rc, rb)
	}
	// Verify NO duplicate user bubble was created
	var userCount int
	var gotAssistant string
	app.RunOnUI(func() {
		for _, m := range app.Messages.Peek() {
			if m.Role == protocol.MessageRoleUser {
				userCount++
			}
			if m.ID == "a-m2" {
				gotAssistant = m.Content
			}
		}
	})
	if userCount != 1 {
		t.Fatalf("expected exactly 1 user bubble after in-place retry, got %d", userCount)
	}
	if gotAssistant != "Retried reply" {
		t.Fatalf("expected finalized retried reply, got %q", gotAssistant)
	}
}

func TestRetryUserMessageImmediatelySupersedesFailedAssistantAndPreservesAnchor(t *testing.T) {
	now := time.Now().UTC()
	releaseStream := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseStream) }) }
	defer release()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/messages/u-m1/retry":
			writeOK(w, http.StatusCreated, protocol.SendMessageResponse{
				UserMessage:      protocol.MessageDTO{ID: "u-m1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "需要重试的提问", Status: protocol.MessageStatusCompleted, CreatedAt: now},
				AssistantMessage: protocol.MessageDTO{ID: "a-new-2", BotID: "bot-1", Seq: 3, Role: protocol.MessageRoleAssistant, ParentUserMessageID: strPtr("u-m1"), Status: protocol.MessageStatusStreaming, CreatedAt: now.Add(2 * time.Second)},
				RunID:            "run-retry-hold",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-retry-hold/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
			select {
			case <-releaseStream:
			case <-r.Context().Done():
			}
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "retry_supersede.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	client := NewClient(srv.URL, "dev-1", NewMemorySecretStore(), srv.Client())
	app := NewAppState(st, client, NewMemorySecretStore())
	defer app.Shutdown()

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u1", Name: "Fairy", LastMessagePreview: "初始预览", UnreadCount: 0},
		{ID: "bot-2", UserID: "u1", Name: "Other", LastMessagePreview: "其他会话", UnreadCount: 0},
	})
	app.SetSelectedBotID("bot-1")

	userMsg := protocol.MessageDTO{ID: "u-m1", BotID: "bot-1", UserID: "u1", Seq: 1, Role: protocol.MessageRoleUser, Content: "需要重试的提问", Status: protocol.MessageStatusCompleted, CreatedAt: now}
	failedAsst := protocol.MessageDTO{ID: "a-fail-1", BotID: "bot-1", UserID: "u1", Seq: 2, Role: protocol.MessageRoleAssistant, ParentUserMessageID: strPtr("u-m1"), Content: "旧失败气泡", Status: protocol.MessageStatusFailed, CreatedAt: now.Add(time.Second)}
	if err := st.UpsertMessages("u1", []protocol.MessageDTO{userMsg, failedAsst}); err != nil {
		t.Fatalf("seed UpsertMessages: %v", err)
	}
	app.Messages.Set([]protocol.MessageDTO{userMsg, failedAsst})
	app.RetryableMsgIDs.Set(map[string]bool{"u-m1": true})

	// Retry while SSE stream is still open: old failed assistant bubble MUST vanish immediately!
	if _, err := app.RetryUserMessage(context.Background(), "bot-1", userMsg); err != nil {
		t.Fatalf("RetryUserMessage: %v", err)
	}

	var curMsgs []protocol.MessageDTO
	app.RunOnUI(func() { curMsgs = append([]protocol.MessageDTO(nil), app.Messages.Peek()...) })
	if len(curMsgs) != 2 {
		t.Fatalf("expected exactly 2 messages (u-m1 + a-new-2) immediately after retry, got %+v", curMsgs)
	}
	if curMsgs[0].ID != "u-m1" || curMsgs[0].Seq != 1 {
		t.Fatalf("expected original user quote anchor (u-m1, seq=1) preserved, got %+v", curMsgs[0])
	}
	if curMsgs[1].ID != "a-new-2" {
		t.Fatalf("expected new streaming assistant a-new-2 (and old a-fail-1 gone), got %+v", curMsgs[1])
	}

	// SQLite local cache must also exclude superseded a-fail-1
	cached, err := st.ListMessages("u1", "bot-1", 50)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	for _, m := range cached {
		if m.ID == "a-fail-1" {
			t.Fatalf("superseded failed assistant a-fail-1 must not remain visible in SQLite cache: %+v", cached)
		}
	}

	// Realtime superseded broadcast on a non-selected bot must remove from cache without bumping unread/preview
	supOther := protocol.MessageDTO{ID: "a-other-fail", BotID: "bot-2", UserID: "u1", Seq: 5, Role: protocol.MessageRoleAssistant, Content: "旧错误", Status: protocol.MessageStatusSuperseded, CreatedAt: now}
	rawSup, _ := json.Marshal(protocol.MessageCreatedEventData{BotID: "bot-2", Message: supOther})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{
		Event:     protocol.UserEventMessageCreated,
		UserID:    "u1",
		ChangeSeq: 1,
	}, rawSup)
	b2 := app.BotByID("bot-2")
	if b2 == nil || b2.UnreadCount != 0 || b2.LastMessagePreview != "其他会话" {
		t.Fatalf("superseded realtime event must not bump unread or overwrite preview on background bot, got %+v", b2)
	}

	// Cleanly release the held SSE stream and wait for the background stream goroutine to exit before returning.
	release()
	app.Shutdown()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var streaming bool
		app.RunOnUI(func() { streaming = app.StreamingBotIDs.Peek()["bot-1"] })
		if app.ActiveRunForBot("bot-1") == nil && !streaming {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStopRunWaitsForStoppedSSEAndFallbackTimeout(t *testing.T) {
	now := time.Now().UTC()
	run1StopCh := make(chan struct{})
	var run1StopOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/messages":
			writeOK(w, http.StatusCreated, protocol.SendMessageResponse{
				UserMessage:      protocol.MessageDTO{ID: "u1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hi", Status: protocol.MessageStatusCompleted, CreatedAt: now},
				AssistantMessage: protocol.MessageDTO{ID: "a1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming, CreatedAt: now},
				RunID:            "run-partial",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-partial/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			writeSSEEnvelope(w, "1", protocol.SSEEventDelta, "run-partial", protocol.SSEDeltaPayload{Text: "Partial output"})
			flusher.Flush()
			select {
			case <-run1StopCh:
				// Simulate slight server delay before delivering terminal stopped event
				time.Sleep(40 * time.Millisecond)
				writeSSEEnvelope(w, "2", protocol.SSEEventStopped, "run-partial", protocol.SSEStoppedPayload{
					EmptyCanceled: false,
					Message: &protocol.MessageDTO{
						ID:        "a1",
						BotID:     "bot-1",
						Seq:       2,
						Role:      protocol.MessageRoleAssistant,
						Content:   "Partial output [finalized]",
						Status:    protocol.MessageStatusStopped,
						CreatedAt: now,
					},
				})
				flusher.Flush()
			case <-r.Context().Done():
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v1/runs/run-partial/stop":
			run1StopOnce.Do(func() { close(run1StopCh) })
			writeOK(w, http.StatusOK, protocol.StopRunResponse{
				RunID:         "run-partial",
				Status:        protocol.MessageStatusStopped,
				EmptyCanceled: false,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-2/messages":
			writeOK(w, http.StatusCreated, protocol.SendMessageResponse{
				UserMessage:      protocol.MessageDTO{ID: "u2", BotID: "bot-2", Seq: 1, Role: protocol.MessageRoleUser, Content: "hang", Status: protocol.MessageStatusCompleted, CreatedAt: now},
				AssistantMessage: protocol.MessageDTO{ID: "a2", BotID: "bot-2", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming, CreatedAt: now},
				RunID:            "run-hang",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-hang/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			writeSSEEnvelope(w, "1", protocol.SSEEventDelta, "run-hang", protocol.SSEDeltaPayload{Text: "Buffered text"})
			flusher.Flush()
			<-r.Context().Done()
		case r.Method == http.MethodPost && r.URL.Path == "/v1/runs/run-hang/stop":
			writeOK(w, http.StatusOK, protocol.StopRunResponse{
				RunID:         "run-hang",
				Status:        protocol.MessageStatusStopped,
				EmptyCanceled: false,
			})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "stop.db"))
	defer st.Close()
	client := NewClient(srv.URL, "dev-1", NewMemorySecretStore(), srv.Client())
	app := NewAppState(st, client, NewMemorySecretStore())
	defer app.Shutdown()
	app.stopWaitTimeout = 200 * time.Millisecond
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.SetSelectedBotID("bot-1")

	ctx := context.Background()
	// Case A: server pushes terminal stopped event after HTTP stop -> finalized content preserved, status=stopped
	if _, err := app.SendMessage(ctx, "bot-1", "hi", nil); err != nil {
		t.Fatalf("SendMessage bot-1: %v", err)
	}
	time.Sleep(40 * time.Millisecond)
	if _, err := app.StopRun(ctx, "bot-1"); err != nil {
		t.Fatalf("StopRun bot-1: %v", err)
	}
	var msgA1 protocol.MessageDTO
	app.RunOnUI(func() {
		for _, m := range app.Messages.Peek() {
			if m.ID == "a1" {
				msgA1 = m
			}
		}
	})
	if msgA1.Status != protocol.MessageStatusStopped || msgA1.Content != "Partial output [finalized]" {
		t.Fatalf("expected stopped finalized partial message, got %+v", msgA1)
	}

	// Case B: server never pushes terminal event -> fallback timeout cancels SSE and marks stopped
	app.SetSelectedBotID("bot-2")
	if _, err := app.SendMessage(ctx, "bot-2", "hang", nil); err != nil {
		t.Fatalf("SendMessage bot-2: %v", err)
	}
	time.Sleep(40 * time.Millisecond)
	if _, err := app.StopRun(ctx, "bot-2"); err != nil {
		t.Fatalf("StopRun bot-2: %v", err)
	}
	var msgA2 protocol.MessageDTO
	app.RunOnUI(func() {
		for _, m := range app.Messages.Peek() {
			if m.ID == "a2" {
				msgA2 = m
			}
		}
	})
	if msgA2.Status != protocol.MessageStatusStopped || msgA2.Content != "Buffered text" {
		t.Fatalf("expected fallback stopped message with buffered text, got %+v", msgA2)
	}
}

func TestCreateMemoryEnvelopeUnpackAndGlobalRevisionScope(t *testing.T) {
	var mu sync.Mutex
	var revQueries []string
	now := time.Now().UTC()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
			writeOK(w, http.StatusCreated, CreateMemoryResponse{
				Memory: protocol.MemoryDTO{
					ID:        "mem-new-1",
					Scope:     protocol.MemoryScopeGlobal,
					Tier:      protocol.MemoryTierHot,
					Status:    protocol.MemoryStatusActive,
					Content:   "已脱敏后的内容 [REDACTED]",
					Source:    protocol.MemorySourceManual,
					Version:   1,
					CreatedAt: now,
				},
				Revision: protocol.MemoryRevisionDTO{
					ID:     "rev-new-1",
					Action: protocol.MemoryActionCreate,
					Actor:  protocol.MemoryActorUser,
				},
				RedactedSecrets: true,
				SoftLengthWarn:  true,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			writeOK(w, http.StatusOK, protocol.ListMemoriesResponse{
				Scope: protocol.MemoryScopeGlobal,
				Memories: []protocol.MemoryDTO{
					{ID: "mem-new-1", Scope: protocol.MemoryScopeGlobal, Tier: protocol.MemoryTierHot, Content: "已脱敏后的内容 [REDACTED]", Version: 1},
				},
				Budget: protocol.MemoryBudgetDTO{UsedTokens: 50, MaxTokens: 2500, UsedCount: 1, MaxCount: 100},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/revisions":
			mu.Lock()
			revQueries = append(revQueries, r.URL.RawQuery)
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.ListMemoryRevisionsResponse{})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/blocklist":
			writeOK(w, http.StatusOK, protocol.ListMemoryBlocklistResponse{})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "mem_env.db"))
	defer st.Close()
	client := NewClient(srv.URL, "dev-1", NewMemorySecretStore(), srv.Client())
	app := NewAppState(st, client, NewMemorySecretStore())
	defer app.Shutdown()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})

	var toastTitle, toastDesc string
	app.OnToast = func(title, desc, kind string) {
		toastTitle = title
		toastDesc = desc
	}

	res, err := app.CreateMemory(context.Background(), protocol.CreateMemoryRequest{
		Scope:   protocol.MemoryScopeGlobal,
		Content: "secret sk-1234567890",
	})
	if err != nil {
		t.Fatalf("CreateMemory: %v", err)
	}
	if res.Memory.ID != "mem-new-1" || !res.RedactedSecrets || !res.SoftLengthWarn {
		t.Fatalf("unexpected CreateMemoryResponse: %+v", res)
	}
	if len(app.GlobalMemory.Memories.Peek()) != 1 || app.GlobalMemory.Memories.Peek()[0].ID != "mem-new-1" {
		t.Fatalf("expected real MemoryDTO written to state, got %+v", app.GlobalMemory.Memories.Peek())
	}
	warn := app.GlobalMemory.Warning.Peek()
	if !strings.Contains(warn, "已自动隐藏疑似密码或密钥内容") || !strings.Contains(warn, "建议拆成几条") {
		t.Fatalf("expected redacted_secrets and soft_length_warn in panel Warning, got %q", warn)
	}
	if strings.Contains(warn, "脱敏") || strings.Contains(warn, "400") {
		t.Fatalf("P2-1: panel Warning must be de-technified (no 脱敏 or 400), got %q", warn)
	}
	if toastTitle == "" || !strings.Contains(toastDesc, "已自动隐藏疑似密码或密钥内容") || !strings.Contains(toastDesc, "内容较长，建议拆成几条") {
		t.Fatalf("expected de-technified toast warning, got title=%q desc=%q", toastTitle, toastDesc)
	}

	// Verify P1-8: global revision query explicitly sends scope=global
	mu.Lock()
	queries := append([]string(nil), revQueries...)
	mu.Unlock()
	if len(queries) == 0 || !strings.Contains(queries[0], "scope=global") {
		t.Fatalf("expected scope=global on global revision query, got %v", queries)
	}
}

func TestOpenRegisterAutoLoginPendingAndEmailExists(t *testing.T) {
	var approved atomic.Bool
	var meAuthHeader string
	var syncEventsCount atomic.Int32
	var mu sync.Mutex
	now := time.Now().UTC()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/register":
			var req protocol.RegisterRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Email == "dup@fairy.test" {
				writeErr(w, http.StatusConflict, protocol.ErrEmailExists, "email already registered", nil)
				return
			}
			writeOK(w, http.StatusCreated, protocol.RegisterResponse{
				User: protocol.UserDTO{ID: "u-reg", Email: req.Email, Nickname: req.Nickname, Role: protocol.RoleUser, Status: protocol.UserStatusPending, CreatedAt: now},
			})
		case "/v1/auth/login":
			var req protocol.LoginRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Email == "rejected@fairy.test" {
				writeErr(w, http.StatusForbidden, protocol.ErrAccountRejected, "account rejected", nil)
				return
			}
			writeOK(w, http.StatusOK, protocol.AuthTokenResponse{
				AccessToken:      "pending-access-tok",
				AccessExpiresAt:  now.Add(15 * time.Minute),
				RefreshToken:     "pending-refresh-tok",
				RefreshExpiresAt: now.Add(24 * time.Hour),
				User:             protocol.UserDTO{ID: "u-reg", Email: req.Email, Nickname: "RegUser", Role: protocol.RoleUser, Status: protocol.UserStatusPending, CreatedAt: now},
			})
		case "/v1/auth/me":
			mu.Lock()
			meAuthHeader = r.Header.Get("Authorization")
			mu.Unlock()
			if r.Header.Get("Authorization") != "Bearer pending-access-tok" {
				writeErr(w, http.StatusUnauthorized, protocol.ErrUnauthorized, "missing token", nil)
				return
			}
			st := protocol.UserStatusPending
			if approved.Load() {
				st = protocol.UserStatusActive
			}
			writeOK(w, http.StatusOK, protocol.MeResponse{
				User: protocol.UserDTO{ID: "u-reg", Email: "reg@fairy.test", Nickname: "RegUser", Role: protocol.RoleUser, Status: st, CreatedAt: now},
			})
		case "/v1/sync/bootstrap":
			writeOK(w, http.StatusOK, protocol.SyncBootstrapResponse{
				User:      protocol.UserDTO{ID: "u-reg", Email: "reg@fairy.test", Nickname: "RegUser", Role: protocol.RoleUser, Status: protocol.UserStatusActive, CreatedAt: now},
				Bots:      []protocol.BotDTO{{ID: "bot-fairy", UserID: "u-reg", Name: "Fairy", IsDefault: true, UpdatedAt: now}},
				ChangeSeq: 1,
			})
		case "/v1/sync/events":
			syncEventsCount.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, ": connected\n\n")
			flusher.Flush()
			<-r.Context().Done()
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "reg.db"))
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-1", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	ctx := context.Background()

	// PM #1: duplicate email shows clear Chinese prompt
	if _, err := app.Register(ctx, protocol.RegisterRequest{Email: "dup@fairy.test", Password: "password123", Nickname: "Dup"}); err == nil {
		t.Fatalf("expected error on duplicate email")
	}
	if app.AuthError.Peek() != "该邮箱已注册，请直接登录查看状态或联系管理员" {
		t.Fatalf("unexpected duplicate email message: %q", app.AuthError.Peek())
	}

	// PM #1: rejected login transitions to GateRejected
	if err := app.Login(ctx, "rejected@fairy.test", "password123"); err == nil {
		t.Fatalf("expected error on rejected login")
	}
	if app.Gate.Peek() != GateRejected {
		t.Fatalf("expected GateRejected, got %s", app.Gate.Peek())
	}

	// P0-6: open registration auto-logs in to acquire pending token, then RefreshAccountStatus succeeds without 401
	if _, err := app.Register(ctx, protocol.RegisterRequest{Email: "reg@fairy.test", Password: "password123", Nickname: "RegUser"}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if app.Gate.Peek() != GatePending {
		t.Fatalf("expected GatePending after register, got %s", app.Gate.Peek())
	}
	if !client.HasRefreshToken() {
		t.Fatalf("expected pending refresh token stored after register auto-login")
	}

	// Refresh while still pending -> succeeds with Bearer pending-access-tok
	if err := app.RefreshAccountStatus(ctx); err != nil {
		t.Fatalf("RefreshAccountStatus while pending: %v", err)
	}
	mu.Lock()
	gotAuth := meAuthHeader
	mu.Unlock()
	if gotAuth != "Bearer pending-access-tok" {
		t.Fatalf("expected Bearer pending-access-tok on /v1/auth/me, got %q", gotAuth)
	}

	// Approve -> RefreshAccountStatus enters GateReady, selects Fairy, and auto-starts single-instance realtime loop!
	approved.Store(true)
	if err := app.RefreshAccountStatus(ctx); err != nil {
		t.Fatalf("RefreshAccountStatus after approve: %v", err)
	}
	if app.Gate.Peek() != GateReady {
		t.Fatalf("expected GateReady after approval, got %s", app.Gate.Peek())
	}
	if app.SelectedBotID.Peek() != "bot-fairy" {
		t.Fatalf("expected Fairy auto-selected, got %q", app.SelectedBotID.Peek())
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if syncEventsCount.Load() >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if syncEventsCount.Load() != 1 {
		t.Fatalf("expected realtime loop started once on GateReady, got %d", syncEventsCount.Load())
	}
	// Idempotent second call must NOT spawn a duplicate stream
	app.StartRealtimeLoopIfReady()
	time.Sleep(50 * time.Millisecond)
	if syncEventsCount.Load() != 1 {
		t.Fatalf("expected idempotent single-instance realtime loop, got %d", syncEventsCount.Load())
	}
}

func TestRealtimeCursorGapTriggersSyncChangesCatchup(t *testing.T) {
	var syncChangesSince []string
	var mu sync.Mutex
	now := time.Now().UTC()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sync/changes":
			mu.Lock()
			syncChangesSince = append(syncChangesSince, r.URL.Query().Get("since_seq"))
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.SyncChangesResponse{
				Events: []protocol.SyncEventDTO{
					{
						ChangeSeq:  12,
						UserID:     "u1",
						EntityType: protocol.SyncEntityMessage,
						EntityID:   "m-missed-12",
						Op:         protocol.SyncOpUpsert,
						Payload: protocol.MessageDTO{
							ID: "m-missed-12", BotID: "bot-1", UserID: "u1", Seq: 12, Role: protocol.MessageRoleAssistant, Content: "missed msg 12", Status: protocol.MessageStatusCompleted, CreatedAt: now,
						},
						CreatedAt: now,
					},
					{
						ChangeSeq:  13,
						UserID:     "u1",
						EntityType: protocol.SyncEntityMessage,
						EntityID:   "m-missed-13",
						Op:         protocol.SyncOpUpsert,
						Payload: protocol.MessageDTO{
							ID: "m-missed-13", BotID: "bot-1", UserID: "u1", Seq: 13, Role: protocol.MessageRoleAssistant, Content: "missed msg 13", Status: protocol.MessageStatusCompleted, CreatedAt: now,
						},
						CreatedAt: now,
					},
				},
				LatestSeq: 14,
			})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "gap.db"))
	defer st.Close()
	client := NewClient(srv.URL, "dev-1", NewMemorySecretStore(), srv.Client())
	app := NewAppState(st, client, NewMemorySecretStore())
	defer app.Shutdown()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.SetSelectedBotID("bot-1")
	_ = st.SetSyncCursor("u1", 10)

	ctx := context.Background()
	// 1. Contiguous event (seq=11 == cursor+1) -> advances directly without SyncChanges
	msg11, _ := json.Marshal(protocol.MessageCreatedEventData{
		BotID:   "bot-1",
		Message: protocol.MessageDTO{ID: "m-11", BotID: "bot-1", UserID: "u1", Seq: 11, Role: protocol.MessageRoleAssistant, Content: "msg 11", Status: protocol.MessageStatusCompleted, CreatedAt: now},
	})
	app.handleRealtimeUserEvent(ctx, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMessageCreated,
		UserID:    "u1",
		ChangeSeq: 11,
	}, msg11)
	if cur, _ := st.GetSyncCursor("u1"); cur != 11 {
		t.Fatalf("expected contiguous cursor=11, got %d", cur)
	}
	mu.Lock()
	callsAfter11 := len(syncChangesSince)
	mu.Unlock()
	if callsAfter11 != 0 {
		t.Fatalf("expected 0 SyncChanges calls for contiguous seq=11, got %d", callsAfter11)
	}

	// 2. Gap event (seq=15 > 11+1) -> MUST pull SyncChanges(since_seq=11) first, then advance to 15
	msg15, _ := json.Marshal(protocol.MessageCreatedEventData{
		BotID:   "bot-1",
		Message: protocol.MessageDTO{ID: "m-15", BotID: "bot-1", UserID: "u1", Seq: 15, Role: protocol.MessageRoleAssistant, Content: "msg 15", Status: protocol.MessageStatusCompleted, CreatedAt: now},
	})
	app.handleRealtimeUserEvent(ctx, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMessageCreated,
		UserID:    "u1",
		ChangeSeq: 15,
	}, msg15)

	mu.Lock()
	sinceCalls := append([]string(nil), syncChangesSince...)
	mu.Unlock()
	if len(sinceCalls) != 1 || sinceCalls[0] != "11" {
		t.Fatalf("expected SyncChanges(since_seq=11) on gap, got %v", sinceCalls)
	}
	if cur, _ := st.GetSyncCursor("u1"); cur != 15 {
		t.Fatalf("expected cursor=15 after catch-up, got %d", cur)
	}
	if len(app.Messages.Peek()) != 4 {
		t.Fatalf("expected all 4 messages (11,12,13,15) applied, got %+v", app.Messages.Peek())
	}
}

func TestAdminEmbeddingConfigContractAndUsageDateRange(t *testing.T) {
	var mu sync.Mutex
	storedCfg := AdminEmbeddingConfigDTO{
		Provider:         "openai_compat",
		BaseURL:          "https://api.openai.com/v1",
		ProviderModelID:  "text-embedding-3-small",
		DisplayName:      "OpenAI Small",
		APIKeyMasked:     "sk-****abcd",
		HasAPIKey:        true,
		Dimensions:       1536,
		PriceInputMicros: 130000,
		Enabled:          true,
	}
	var lastPutReq UpdateAdminEmbeddingConfigRequest
	var lastUsageQuery string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/admin/embedding-config" && r.Method == http.MethodGet:
			mu.Lock()
			cfg := storedCfg
			mu.Unlock()
			writeOK(w, http.StatusOK, cfg)
		case r.URL.Path == "/v1/admin/embedding-config" && r.Method == http.MethodPut:
			var req UpdateAdminEmbeddingConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastPutReq = req
			storedCfg.Provider = req.Provider
			storedCfg.BaseURL = req.BaseURL
			storedCfg.ProviderModelID = req.ProviderModelID
			storedCfg.DisplayName = req.DisplayName
			storedCfg.Dimensions = req.Dimensions
			storedCfg.PriceInputMicros = req.PriceInputMicros
			storedCfg.Enabled = req.Enabled
			if req.APIKey != "" {
				storedCfg.APIKeyMasked = "sk-****9999"
				storedCfg.HasAPIKey = true
			}
			cfg := storedCfg
			mu.Unlock()
			writeOK(w, http.StatusOK, cfg)
		case r.URL.Path == "/v1/admin/usage" && r.Method == http.MethodGet:
			mu.Lock()
			lastUsageQuery = r.URL.RawQuery
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.AdminUsageResponse{
				Total: protocol.TokenUsageSummary{RequestCount: 7, CostUSDMicros: 900000},
			})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "emb.db"))
	defer st.Close()
	client := NewClient(srv.URL, "dev-1", NewMemorySecretStore(), srv.Client())
	app := NewAppState(st, client, NewMemorySecretStore())
	defer app.Shutdown()

	ctx := context.Background()
	if err := app.LoadAdminEmbeddingConfig(ctx); err != nil {
		t.Fatalf("LoadAdminEmbeddingConfig: %v", err)
	}
	cfg := app.AdminEmbeddingConfig.Peek()
	if cfg == nil || cfg.APIKeyMasked != "sk-****abcd" || !cfg.HasAPIKey || cfg.Dimensions != 1536 {
		t.Fatalf("unexpected embedding config: %+v", cfg)
	}

	// PUT with blank api_key preserves existing masked key
	updated, err := app.SaveAdminEmbeddingConfig(ctx, UpdateAdminEmbeddingConfigRequest{
		Provider:         "gemini",
		BaseURL:          "https://generativelanguage.googleapis.com",
		ProviderModelID:  "gemini-embedding-001",
		DisplayName:      "Gemini Embedding",
		APIKey:           "",
		Dimensions:       768,
		PriceInputMicros: 100000,
		Enabled:          true,
	})
	if err != nil {
		t.Fatalf("SaveAdminEmbeddingConfig: %v", err)
	}
	mu.Lock()
	gotReq := lastPutReq
	mu.Unlock()
	if gotReq.Provider != "gemini" || gotReq.APIKey != "" || updated.APIKeyMasked != "sk-****abcd" || updated.Dimensions != 768 {
		t.Fatalf("unexpected PUT result: req=%+v updated=%+v", gotReq, updated)
	}

	// P2-6: LoadAdminUsage with from & to
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 1, 31, 23, 59, 59, 0, time.UTC)
	if err := app.LoadAdminUsage(ctx, &from, &to); err != nil {
		t.Fatalf("LoadAdminUsage: %v", err)
	}
	mu.Lock()
	uq := lastUsageQuery
	mu.Unlock()
	if !strings.Contains(uq, "from=2026-01-01T00%3A00%3A00Z") || !strings.Contains(uq, "to=2026-01-31T23%3A59%3A59Z") {
		t.Fatalf("expected from & to RFC3339 params, got %q", uq)
	}
}

func TestRealtimeLoopAutoStartAllPaths(t *testing.T) {
	var streamOpens atomic.Int32
	var activeStreams atomic.Int32
	now := time.Now().UTC()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/login", "/v1/auth/refresh":
			writeOK(w, http.StatusOK, protocol.AuthTokenResponse{
				AccessToken:      "acc-1",
				AccessExpiresAt:  now.Add(15 * time.Minute),
				RefreshToken:     "ref-1",
				RefreshExpiresAt: now.Add(24 * time.Hour),
				User:             protocol.UserDTO{ID: "u-rt", Email: "rt@fairy.test", Nickname: "RT", Role: protocol.RoleUser, Status: protocol.UserStatusActive, CreatedAt: now},
			})
		case "/v1/auth/logout":
			writeOK(w, http.StatusOK, map[string]any{})
		case "/v1/sync/bootstrap":
			writeOK(w, http.StatusOK, protocol.SyncBootstrapResponse{
				User:      protocol.UserDTO{ID: "u-rt", Email: "rt@fairy.test", Nickname: "RT", Role: protocol.RoleUser, Status: protocol.UserStatusActive, CreatedAt: now},
				Bots:      []protocol.BotDTO{{ID: "bot-fairy", UserID: "u-rt", Name: "Fairy", IsDefault: true, UpdatedAt: now}},
				ChangeSeq: 1,
			})
		case "/v1/sync/events":
			streamOpens.Add(1)
			activeStreams.Add(1)
			defer activeStreams.Add(-1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, ": ready\n\n")
			flusher.Flush()
			<-r.Context().Done()
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "rt.db"))
	defer st.Close()
	secrets := NewMemorySecretStore()
	_ = secrets.Set(refreshTokenSecretKey, "ref-1")
	client := NewClient(srv.URL, "dev-1", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	ctx := context.Background()
	waitOpens := func(want int32) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if streamOpens.Load() >= want {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("expected at least %d /v1/sync/events opens, got %d", want, streamOpens.Load())
	}

	// 1. Cold start RestoreSession auto-starts single realtime loop
	if err := app.RestoreSession(ctx); err != nil {
		t.Fatalf("RestoreSession: %v", err)
	}
	waitOpens(1)
	if !app.RealtimeLoopRunning() {
		t.Fatalf("expected RealtimeLoopRunning=true after RestoreSession")
	}
	// Idempotent call must not open a second stream
	app.StartRealtimeLoopIfReady()
	time.Sleep(40 * time.Millisecond)
	if streamOpens.Load() != 1 || activeStreams.Load() != 1 {
		t.Fatalf("expected single realtime stream, opens=%d active=%d", streamOpens.Load(), activeStreams.Load())
	}

	// 2. Logout cancels the loop cleanly
	app.Logout(ctx, false)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if activeStreams.Load() == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if app.RealtimeLoopRunning() || activeStreams.Load() != 0 {
		t.Fatalf("expected realtime loop stopped after Logout, running=%v active=%d", app.RealtimeLoopRunning(), activeStreams.Load())
	}

	// 3. Interactive Login auto-starts a fresh single realtime loop
	if err := app.Login(ctx, "rt@fairy.test", "password123"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	waitOpens(2)
	if !app.RealtimeLoopRunning() || activeStreams.Load() != 1 {
		t.Fatalf("expected fresh single realtime loop after interactive Login, running=%v active=%d", app.RealtimeLoopRunning(), activeStreams.Load())
	}
}

func TestLocalPrefsAppearancePersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "prefs_appearance.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	secrets := NewMemorySecretStore()
	client := NewClient("http://127.0.0.1:1", "dev-1", secrets, nil)
	app := NewAppState(st, client, secrets)

	if got := app.Appearance.Peek(); got != "auto" {
		t.Fatalf("expected default appearance 'auto', got %q", got)
	}
	if err := app.SetAppearance("dark"); err != nil {
		t.Fatalf("SetAppearance(dark): %v", err)
	}
	if got := app.Appearance.Peek(); got != "dark" {
		t.Fatalf("expected signal 'dark', got %q", got)
	}
	// Invalid mode normalizes to auto
	if err := app.SetAppearance("invalid-mode"); err != nil {
		t.Fatalf("SetAppearance(invalid): %v", err)
	}
	if got := app.Appearance.Peek(); got != "auto" {
		t.Fatalf("expected invalid mode normalized to 'auto', got %q", got)
	}
	// Persist light mode and verify across store reopen
	if err := app.SetAppearance("light"); err != nil {
		t.Fatalf("SetAppearance(light): %v", err)
	}
	// UpdatePrefs must preserve persisted Appearance
	if err := app.UpdatePrefs("http://localhost:9090", "Cmd+Shift+F", false); err != nil {
		t.Fatalf("UpdatePrefs: %v", err)
	}
	app.Shutdown()
	_ = st.Close()

	st2, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("reopen LocalStore: %v", err)
	}
	defer st2.Close()
	prefs, err := st2.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs: %v", err)
	}
	if prefs.Appearance != "light" || prefs.ServerURL != DefaultServerURL || prefs.GlobalShortcut != "Cmd+Shift+F" || prefs.AutoUpdate != false {
		t.Fatalf("expected persisted appearance 'light', default ServerURL %q (V4.7 ignores SQLite server_url), and updated prefs, got %+v", DefaultServerURL, prefs)
	}
	app2 := NewAppState(st2, client, secrets)
	defer app2.Shutdown()
	if got := app2.Appearance.Peek(); got != "light" {
		t.Fatalf("expected hydrated AppState.Appearance='light', got %q", got)
	}
}

func TestAttachRunStream_SameRunIDRaceReusesStreamAndStopWorks(t *testing.T) {
	now := time.Now().UTC()
	var streamCalls atomic.Int32
	var stopCalls atomic.Int32
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	streamOpened := make(chan struct{}, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-race-1/stream":
			streamCalls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			writeSSEEnvelope(w, "1", protocol.SSEEventDelta, "run-race-1", protocol.SSEDeltaPayload{Text: ""})
			flusher.Flush()
			select {
			case streamOpened <- struct{}{}:
			default:
			}
			select {
			case <-stopCh:
				writeSSEEnvelope(w, "2", protocol.SSEEventStopped, "run-race-1", protocol.SSEStoppedPayload{
					EmptyCanceled: true,
				})
				flusher.Flush()
			case <-r.Context().Done():
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v1/runs/run-race-1/stop":
			stopCalls.Add(1)
			stopOnce.Do(func() { close(stopCh) })
			writeOK(w, http.StatusOK, protocol.StopRunResponse{
				RunID:         "run-race-1",
				Status:        protocol.MessageStatusStopped,
				EmptyCanceled: true,
			})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "race.db"))
	defer st.Close()
	client := NewClient(srv.URL, "dev-1", NewMemorySecretStore(), srv.Client())
	app := NewAppState(st, client, NewMemorySecretStore())
	defer app.Shutdown()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.SetSelectedBotID("bot-1")
	app.Messages.Set([]protocol.MessageDTO{
		{ID: "u-race-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hello", Status: protocol.MessageStatusCompleted, CreatedAt: now},
		{ID: "a-race-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "", Status: protocol.MessageStatusStreaming, CreatedAt: now},
	})

	// Step 1: run_started SSE arrives first with empty UserMsgID.
	run1 := app.AttachRunStream("bot-1", "run-race-1", "", "a-race-1")
	select {
	case <-streamOpened:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial SSE stream open")
	}

	// Step 2: SendMessage HTTP response returns concurrently with the same runID and full IDs.
	var wg sync.WaitGroup
	wg.Add(3)
	var run2 *ActiveRunStream
	go func() {
		defer wg.Done()
		run2 = app.AttachRunStream("bot-1", "run-race-1", "u-race-1", "a-race-1")
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			if active := app.ActiveRunForBot("bot-1"); active != nil {
				_, _ = active.GetMessageIDs()
			}
			time.Sleep(time.Millisecond)
		}
	}()
	go func() {
		defer wg.Done()
		_ = app.AttachRunStream("bot-1", "run-race-1", "u-race-1", "a-race-1")
	}()
	wg.Wait()

	if run2 != run1 {
		t.Fatalf("expected same *ActiveRunStream reused for identical runID, got %p vs %p", run2, run1)
	}
	if calls := streamCalls.Load(); calls != 1 {
		t.Fatalf("expected exactly 1 SSE stream connection (no cancel/reconnect), got %d", calls)
	}
	active := app.ActiveRunForBot("bot-1")
	if active == nil {
		t.Fatal("expected ActiveRunForBot to remain non-nil after duplicate AttachRunStream")
	}
	uID, aID := active.GetMessageIDs()
	if uID != "u-race-1" || aID != "a-race-1" {
		t.Fatalf("expected in-place filled IDs (u-race-1, a-race-1), got (%q, %q)", uID, aID)
	}

	// Step 3: StopRun MUST hit /stop and remove the empty assistant placeholder cleanly.
	stopResp, err := app.StopRun(context.Background(), "bot-1")
	if err != nil {
		t.Fatalf("StopRun failed: %v", err)
	}
	if !stopResp.EmptyCanceled || stopCalls.Load() != 1 {
		t.Fatalf("expected 1 stop call with EmptyCanceled=true, got calls=%d resp=%+v", stopCalls.Load(), stopResp)
	}
	if app.ActiveRunForBot("bot-1") != nil {
		t.Fatal("expected active run cleared after StopRun")
	}
	var msgs []protocol.MessageDTO
	app.RunOnUI(func() { msgs = append([]protocol.MessageDTO(nil), app.Messages.Peek()...) })
	if len(msgs) != 1 || msgs[0].ID != "u-race-1" {
		t.Fatalf("expected only user message remaining after 0-char cancel, got %+v", msgs)
	}
}

func TestMemoryConflictResolve_PreservesExpiryWhenNotCleared(t *testing.T) {
	now := time.Now().UTC()
	exp := now.Add(24 * time.Hour)
	var mu sync.Mutex
	var patchReqs []protocol.UpdateMemoryRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/memories/mem-exp-1":
			var req protocol.UpdateMemoryRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			patchReqs = append(patchReqs, req)
			n := len(patchReqs)
			mu.Unlock()
			if n == 1 {
				writeErr(w, http.StatusConflict, protocol.ErrConflict, "version conflict", map[string]any{
					"latest": protocol.MemoryDTO{
						ID:        "mem-exp-1",
						Scope:     protocol.MemoryScopeGlobal,
						Tier:      protocol.MemoryTierHot,
						Status:    protocol.MemoryStatusActive,
						Content:   "server latest content",
						Version:   2,
						ExpiresAt: &exp,
						CreatedAt: now,
						UpdatedAt: now,
					},
				})
				return
			}
			writeOK(w, http.StatusOK, protocol.MemoryDTO{
				ID:        "mem-exp-1",
				Scope:     protocol.MemoryScopeGlobal,
				Tier:      protocol.MemoryTierHot,
				Status:    protocol.MemoryStatusActive,
				Content:   *req.Content,
				Version:   3,
				ExpiresAt: &exp,
				CreatedAt: now,
				UpdatedAt: now,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			writeOK(w, http.StatusOK, protocol.ListMemoriesResponse{Scope: protocol.MemoryScopeGlobal})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/revisions":
			writeOK(w, http.StatusOK, protocol.ListMemoryRevisionsResponse{})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/blocklist":
			writeOK(w, http.StatusOK, protocol.ListMemoryBlocklistResponse{})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "conflict_exp.db"))
	defer st.Close()
	client := NewClient(srv.URL, "dev-1", NewMemorySecretStore(), srv.Client())
	app := NewAppState(st, client, NewMemorySecretStore())
	defer app.Shutdown()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})

	orig := protocol.MemoryDTO{
		ID:        "mem-exp-1",
		Scope:     protocol.MemoryScopeGlobal,
		Content:   "original content",
		Version:   1,
		ExpiresAt: &exp,
	}

	// Update with expiresAt=nil and clearExpiry=false -> triggers 409 conflict.
	_, err := app.UpdateMemory(context.Background(), orig, "user draft", false, nil, false)
	var conflictErr *MemoryConflictError
	if !errors.As(err, &conflictErr) {
		t.Fatalf("expected MemoryConflictError, got %v", err)
	}
	draft := app.MemoryConflict.Peek()
	if draft == nil || draft.DraftClearExpiry {
		t.Fatalf("expected DraftClearExpiry=false, got %+v", draft)
	}

	// Resolving conflict MUST NOT accidentally send clear_expiry=true!
	if err := app.ResolveMemoryConflictSubmit(context.Background(), "merged content"); err != nil {
		t.Fatalf("ResolveMemoryConflictSubmit: %v", err)
	}

	mu.Lock()
	reqs := append([]protocol.UpdateMemoryRequest(nil), patchReqs...)
	mu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 PATCH requests, got %d", len(reqs))
	}
	if reqs[1].ClearExpiry {
		t.Fatalf("expected ClearExpiry=false on conflict retry, got true: %+v", reqs[1])
	}
	if reqs[1].Version != 2 {
		t.Fatalf("expected Version=2 on conflict retry, got %d", reqs[1].Version)
	}
}


func TestLocalPrefsSidebarAndBotAccentPersistence(t *testing.T) {
	if got := ClampSidebarWidth(120); got != MinSidebarWidth {
		t.Fatalf("ClampSidebarWidth(120)=%.1f, want %.1f", got, MinSidebarWidth)
	}
	if got := ClampSidebarWidth(179); got != MinSidebarWidth {
		t.Fatalf("ClampSidebarWidth(179)=%.1f, want %.1f", got, MinSidebarWidth)
	}
	if got := ClampSidebarWidth(500); got != MaxSidebarWidth {
		t.Fatalf("ClampSidebarWidth(500)=%.1f, want %.1f", got, MaxSidebarWidth)
	}
	if got := ClampSidebarWidth(0); got != DefaultSidebarWidth {
		t.Fatalf("ClampSidebarWidth(0)=%.1f, want %.1f", got, DefaultSidebarWidth)
	}
	if got := ClampSidebarWidth(285); got != 285 {
		t.Fatalf("ClampSidebarWidth(285)=%.1f, want 285", got)
	}

	dbPath := filepath.Join(t.TempDir(), "v42_prefs.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	secrets := NewMemorySecretStore()
	client := NewClient("http://127.0.0.1:1", "dev-v42", secrets, nil)
	app := NewAppState(st, client, secrets)

	// Defaults on fresh store
	if got := app.SidebarWidth.Peek(); got != DefaultSidebarWidth {
		t.Fatalf("default SidebarWidth=%.1f, want %.1f", got, DefaultSidebarWidth)
	}
	if app.SidebarCompact.Peek() {
		t.Fatalf("default SidebarCompact=true, want false")
	}

	// Persist clamped sidebar width and compact rail state
	if err := app.SetSidebarWidth(312); err != nil {
		t.Fatalf("SetSidebarWidth: %v", err)
	}
	if err := app.SetSidebarCompact(true); err != nil {
		t.Fatalf("SetSidebarCompact: %v", err)
	}
	app.Shutdown()
	_ = st.Close()

	// Re-open store and confirm persistence across restarts
	st2, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("reopen OpenLocalStore: %v", err)
	}
	defer st2.Close()
	app2 := NewAppState(st2, client, secrets)
	defer app2.Shutdown()

	if got := app2.SidebarWidth.Peek(); got != 312 {
		t.Fatalf("reloaded SidebarWidth=%.1f, want 312", got)
	}
	if !app2.SidebarCompact.Peek() {
		t.Fatalf("reloaded SidebarCompact=false, want true")
	}

	// Toggle back to expanded and reset via SetSidebarState
	if err := app2.ToggleSidebarCompact(); err != nil {
		t.Fatalf("ToggleSidebarCompact: %v", err)
	}
	if app2.SidebarCompact.Peek() {
		t.Fatalf("expected SidebarCompact=false after toggle")
	}
	if err := app2.SetSidebarState(200, true); err != nil {
		t.Fatalf("SetSidebarState: %v", err)
	}
	if app2.SidebarWidth.Peek() != 200 || !app2.SidebarCompact.Peek() {
		t.Fatalf("expected width=200 compact=true, got width=%.1f compact=%v", app2.SidebarWidth.Peek(), app2.SidebarCompact.Peek())
	}
}

func TestLocalStoreV3AndV41LegacyUpgradeDefaultsAndPreservesMeta(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy_v3.db")

	// Seed a pure V3 SQLite database with only V3 meta keys (no V4.1/V4.2 sidebar_width /
	// sidebar_compact / bot_accent_colors keys).
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open legacy db: %v", err)
	}
	v3DDL := []string{
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);`,
		`INSERT INTO meta(key, value) VALUES ('server_url', 'https://v3.fairy.example');`,
		`INSERT INTO meta(key, value) VALUES ('last_user_id', 'u-legacy-1');`,
		`INSERT INTO meta(key, value) VALUES ('device_id', 'desktop-v3-legacy');`,
		`INSERT INTO meta(key, value) VALUES ('global_shortcut', 'CommandOrControl+Alt+F');`,
		`INSERT INTO meta(key, value) VALUES ('auto_update', '0');`,
		`INSERT INTO meta(key, value) VALUES ('appearance', 'dark');`,
	}
	for _, stmt := range v3DDL {
		if _, err := rawDB.Exec(stmt); err != nil {
			_ = rawDB.Close()
			t.Fatalf("seed legacy v3 stmt %q: %v", stmt, err)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close legacy rawDB: %v", err)
	}

	// Open with V4.2 LocalStore + AppState: must upgrade seamlessly with safe defaults
	// and preserve every legacy V3 preference.
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore on V3 DB: %v", err)
	}
	prefs, err := st.LoadPrefs()
	if err != nil {
		_ = st.Close()
		t.Fatalf("LoadPrefs on V3 DB: %v", err)
	}
	if prefs.ServerURL != DefaultServerURL ||
		prefs.LastUserID != "u-legacy-1" ||
		prefs.DeviceID != "desktop-v3-legacy" ||
		prefs.GlobalShortcut != "CommandOrControl+Alt+F" ||
		prefs.AutoUpdate != false ||
		prefs.Appearance != "dark" {
		_ = st.Close()
		t.Fatalf("legacy V3 prefs were not preserved on upgrade (or stale server_url leaked): %+v", prefs)
	}
	if prefs.SidebarWidth != DefaultSidebarWidth || prefs.SidebarCompact {
		_ = st.Close()
		t.Fatalf("unexpected V4.2 defaults on V3 upgrade: width=%.1f compact=%v",
			prefs.SidebarWidth, prefs.SidebarCompact)
	}

	secrets := NewMemorySecretStore()
	client := NewClient(prefs.ServerURL, prefs.DeviceID, secrets, nil)
	app := NewAppState(st, client, secrets)
	if app.SidebarWidth.Peek() != DefaultSidebarWidth || app.SidebarCompact.Peek() {
		app.Shutdown()
		_ = st.Close()
		t.Fatalf("AppState V4.2 signals did not initialize cleanly from V3 DB")
	}

	// Persist V4.2 prefs on top of upgraded DB and verify legacy V3 keys survive intact.
	if err := app.SetSidebarWidth(276); err != nil {
		t.Fatalf("SetSidebarWidth: %v", err)
	}
	if err := app.SetSidebarCompact(true); err != nil {
		t.Fatalf("SetSidebarCompact: %v", err)
	}
	app.Shutdown()
	_ = st.Close()

	// Re-open and confirm both V3 legacy prefs and V4.2 prefs persisted cleanly.
	st2, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("reopen upgraded DB: %v", err)
	}
	prefs2, err := st2.LoadPrefs()
	if err != nil {
		_ = st2.Close()
		t.Fatalf("LoadPrefs after V4.2 write: %v", err)
	}
	if prefs2.ServerURL != DefaultServerURL ||
		prefs2.LastUserID != "u-legacy-1" ||
		prefs2.DeviceID != "desktop-v3-legacy" ||
		prefs2.GlobalShortcut != "CommandOrControl+Alt+F" ||
		prefs2.AutoUpdate != false ||
		prefs2.Appearance != "dark" {
		_ = st2.Close()
		t.Fatalf("legacy V3 prefs clobbered after V4.2 save: %+v", prefs2)
	}
	if prefs2.SidebarWidth != 276 || !prefs2.SidebarCompact {
		_ = st2.Close()
		t.Fatalf("V4.2 prefs not persisted after upgrade: %+v", prefs2)
	}
	_ = st2.Close()

	// Legacy V4.1 database with sidebar_collapsed='1' (and no sidebar_compact) must migrate cleanly to SidebarCompact=true.
	v41Path := filepath.Join(t.TempDir(), "legacy_v41.db")
	v41DB, err := sql.Open("sqlite", v41Path)
	if err != nil {
		t.Fatalf("sql.Open legacy v41 db: %v", err)
	}
	for _, stmt := range []string{
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);`,
		`INSERT INTO meta(key, value) VALUES ('server_url', 'https://v41.fairy.example');`,
		`INSERT INTO meta(key, value) VALUES ('sidebar_width', '264');`,
		`INSERT INTO meta(key, value) VALUES ('sidebar_collapsed', '1');`,
	} {
		if _, err := v41DB.Exec(stmt); err != nil {
			_ = v41DB.Close()
			t.Fatalf("seed legacy v41 stmt: %v", err)
		}
	}
	_ = v41DB.Close()

	stV41, err := OpenLocalStore(v41Path)
	if err != nil {
		t.Fatalf("OpenLocalStore v41: %v", err)
	}
	prefsV41, err := stV41.LoadPrefs()
	_ = stV41.Close()
	if err != nil {
		t.Fatalf("LoadPrefs v41: %v", err)
	}
	if prefsV41.SidebarWidth != 264 || !prefsV41.SidebarCompact {
		t.Fatalf("expected legacy V4.1 sidebar_collapsed=1 to migrate to SidebarCompact=true width=264, got %+v", prefsV41)
	}

	// Corrupt V4.2 meta rows (NaN/invalid width) must gracefully fall back.
	corruptDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for corrupt meta test: %v", err)
	}
	_, _ = corruptDB.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES ('sidebar_width', 'not-a-number')`)
	_, _ = corruptDB.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES ('bot_accent_colors', '{invalid-json')`)
	_ = corruptDB.Close()

	st3, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore with corrupt V4.2 meta: %v", err)
	}
	defer st3.Close()
	prefs3, err := st3.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs with corrupt V4.2 meta: %v", err)
	}
	if prefs3.SidebarWidth != DefaultSidebarWidth {
		t.Fatalf("corrupt V4.2 meta did not fall back safely: width=%.1f", prefs3.SidebarWidth)
	}
}

// TestLocalStoreV43ToV44CachedBotsUpgradeAndFallback verifies that an existing V4.3 SQLite cache
// without avatar_icon / avatar_color columns upgrades idempotently and normalizes legacy bot payloads.
func TestLocalStoreV43ToV44CachedBotsUpgradeAndFallback(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy_v43_bots.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open legacy v43 db: %v", err)
	}
	v43Stmts := []string{
		`CREATE TABLE cached_bots (
			user_id TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			is_pinned INTEGER NOT NULL DEFAULT 0,
			last_message_at INTEGER NOT NULL DEFAULT 0,
			payload TEXT NOT NULL,
			PRIMARY KEY (user_id, bot_id)
		);`,
		`INSERT INTO cached_bots(user_id, bot_id, is_pinned, last_message_at, payload) VALUES (
			'u-v43', 'bot-default', 1, 200,
			'{"id":"bot-default","user_id":"u-v43","name":"Fairy","avatar":"sparkles","bio":"old bio","model_id":"m1","auto_memory_enabled":false,"is_pinned":true,"is_default":true}'
		);`,
		`INSERT INTO cached_bots(user_id, bot_id, is_pinned, last_message_at, payload) VALUES (
			'u-v43', 'bot-emoji', 0, 100,
			'{"id":"bot-emoji","user_id":"u-v43","name":"老助手","avatar":"🤖","bio":"legacy","is_pinned":false,"is_default":false}'
		);`,
	}
	for _, stmt := range v43Stmts {
		if _, err := rawDB.Exec(stmt); err != nil {
			_ = rawDB.Close()
			t.Fatalf("seed v43 cached_bots: %v", err)
		}
	}
	_ = rawDB.Close()

	// First open: migrates schema and adds avatar_icon / avatar_color columns cleanly.
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore v43 upgrade: %v", err)
	}
	bots, err := st.ListBots("u-v43")
	if err != nil {
		_ = st.Close()
		t.Fatalf("ListBots after v43 upgrade: %v", err)
	}
	if len(bots) != 2 {
		_ = st.Close()
		t.Fatalf("expected 2 bots after upgrade, got %d", len(bots))
	}
	for _, b := range bots {
		if b.AvatarIcon != protocol.DefaultBotAvatarIcon || b.AvatarColor != protocol.DefaultBotAvatarColor {
			_ = st.Close()
			t.Fatalf("expected legacy bot %s normalized to spark/emerald, got %s/%s", b.ID, b.AvatarIcon, b.AvatarColor)
		}
	}

	// Persist a V4.4 bot with custom icon & color and re-open to verify idempotency.
	if err := st.UpsertBot("u-v43", protocol.BotDTO{
		ID:          "bot-v44",
		UserID:      "u-v43",
		Name:        "代码助手",
		AvatarIcon:  "terminal",
		AvatarColor: "graphite",
	}); err != nil {
		_ = st.Close()
		t.Fatalf("UpsertBot v44: %v", err)
	}
	_ = st.Close()

	st2, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("second OpenLocalStore (idempotent migrate): %v", err)
	}
	defer st2.Close()
	bots2, err := st2.ListBots("u-v43")
	if err != nil {
		t.Fatalf("ListBots after reopen: %v", err)
	}
	foundV44 := false
	for _, b := range bots2 {
		if b.ID == "bot-v44" {
			foundV44 = true
			if b.AvatarIcon != "square" || b.AvatarColor != "graphite" {
				t.Fatalf("expected bot-v44 legacy terminal normalized to square/graphite, got %s/%s", b.AvatarIcon, b.AvatarColor)
			}
		}
	}
	if !foundV44 {
		t.Fatalf("bot-v44 not found after reopen")
	}
}

func TestStreamMemoryEventSilentNoToast(t *testing.T) {
	now := time.Now().UTC()
	var memoryRefreshCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/messages":
			writeOK(w, http.StatusCreated, protocol.SendMessageResponse{
				UserMessage:      protocol.MessageDTO{ID: "u-m1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "忘掉我的测试配置", Status: protocol.MessageStatusCompleted, CreatedAt: now},
				AssistantMessage: protocol.MessageDTO{ID: "a-m1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming, CreatedAt: now},
				RunID:            "run-silent",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-silent/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			writeSSEEnvelope(w, "1", protocol.SSEEventRecallMeta, "run-silent", protocol.RecallMetaDTO{
				Summary:         "Recalled 1 cold memory",
				ColdMemoryCount: 1,
			})
			writeSSEEnvelope(w, "2", protocol.SSEEventDelta, "run-silent", protocol.SSEDeltaPayload{Text: "好的，已记住。"})
			writeSSEEnvelope(w, "3", protocol.SSEEventMemoryEvent, "run-silent", protocol.MemoryEventDTO{
				Action:     protocol.MemoryActionForget,
				Scope:      protocol.MemoryScopeBot,
				MemoryID:   strPtr("mem-1"),
				RevisionID: "rev-1",
				Summary:    "已遗忘并加入屏蔽列表（遗忘屏蔽规则）",
				CanRevert:  true,
			})
			writeSSEEnvelope(w, "4", protocol.SSEEventDone, "run-silent", protocol.SSEDonePayload{
				Message: protocol.MessageDTO{
					ID:           "a-m1",
					BotID:        "bot-1",
					UserID:       "u1",
					Seq:          2,
					Role:         protocol.MessageRoleAssistant,
					Content:      "好的，已记住。",
					Status:       protocol.MessageStatusCompleted,
					RecallMeta:   &protocol.RecallMetaDTO{Summary: "Recalled 1 cold memory", ColdMemoryCount: 1},
					MemoryEvents: []protocol.MemoryEventDTO{{Action: protocol.MemoryActionForget, Scope: protocol.MemoryScopeBot, MemoryID: strPtr("mem-1"), RevisionID: "rev-1", Summary: "已遗忘并加入屏蔽列表（遗忘屏蔽规则）", CanRevert: true}},
					CreatedAt:    now,
				},
			})
			flusher.Flush()
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			memoryRefreshCalls.Add(1)
			writeOK(w, http.StatusOK, protocol.ListMemoriesResponse{
				Memories: []protocol.MemoryDTO{},
				Budget:   protocol.MemoryBudgetDTO{MaxTokens: 2500, MaxCount: 100},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/revisions":
			writeOK(w, http.StatusOK, protocol.ListMemoryRevisionsResponse{})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/blocklist":
			writeOK(w, http.StatusOK, protocol.ListMemoryBlocklistResponse{})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "silent_memory_event.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-silent", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	var toastMu sync.Mutex
	var toasts []string
	app.OnToast = func(title, msg, kind string) {
		toastMu.Lock()
		toasts = append(toasts, fmt.Sprintf("%s|%s|%s", kind, title, msg))
		toastMu.Unlock()
	}

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.SetGate(GateReady)
	app.Bots.Set([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	app.SetSelectedBotID("bot-1")

	if _, err := app.SendMessage(context.Background(), "bot-1", "忘掉我的测试配置", nil); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var streaming bool
		app.RunOnUI(func() { streaming = app.StreamingBotIDs.Peek()["bot-1"] })
		if !streaming && memoryRefreshCalls.Load() >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	var stillStreaming bool
	app.RunOnUI(func() { stillStreaming = app.StreamingBotIDs.Peek()["bot-1"] })
	if stillStreaming {
		t.Fatalf("stream did not finish in time")
	}
	if got := memoryRefreshCalls.Load(); got < 2 {
		t.Fatalf("expected silent global+bot memory refresh on SSEEventDone, got %d calls", got)
	}
	toastMu.Lock()
	gotToasts := append([]string(nil), toasts...)
	toastMu.Unlock()
	if len(gotToasts) != 0 {
		t.Fatalf("P1-1: live memory_event / recall_meta must stay completely silent with 0 toasts, got %v", gotToasts)
	}

	msgs, err := st.ListMessages("u1", "bot-1", 10)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 2 || msgs[1].Content != "好的，已记住。" {
		t.Fatalf("expected persisted completed assistant message, got %+v", msgs)
	}
}

func TestV45SQLiteIdempotentMigrationAndLocalPrefs(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy_v44.db")
	// Simulate a pre-V4.5 SQLite database (no cached_bot_sections table, no section_id/sort_order/pinned_order columns).
	legacyDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open legacy: %v", err)
	}
	legacySchema := `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE cached_bots (
	user_id TEXT NOT NULL,
	bot_id TEXT NOT NULL,
	is_pinned INTEGER NOT NULL DEFAULT 0,
	last_message_at INTEGER NOT NULL DEFAULT 0,
	avatar_icon TEXT NOT NULL DEFAULT 'spark',
	avatar_color TEXT NOT NULL DEFAULT 'emerald',
	payload TEXT NOT NULL,
	PRIMARY KEY (user_id, bot_id)
);
INSERT INTO cached_bots (user_id, bot_id, is_pinned, last_message_at, avatar_icon, avatar_color, payload)
VALUES ('u1', 'bot-legacy', 1, 0, 'spark', 'emerald', '{"id":"bot-legacy","user_id":"u1","name":"Fairy","avatar_icon":"spark","avatar_color":"emerald","is_default":true,"is_pinned":true}');
`
	if _, err := legacyDB.Exec(legacySchema); err != nil {
		_ = legacyDB.Close()
		t.Fatalf("seed legacy schema: %v", err)
	}
	_ = legacyDB.Close()

	// Re-open with V4.5 OpenLocalStore -> must upgrade idempotently without losing legacy rows.
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore upgrade: %v", err)
	}
	defer st.Close()

	bots, err := st.ListBots("u1")
	if err != nil || len(bots) != 1 || bots[0].ID != "bot-legacy" || bots[0].SectionID != nil {
		t.Fatalf("expected legacy bot preserved after V4.5 migration, got bots=%+v err=%v", bots, err)
	}

	now := time.Now().UTC()
	sec := protocol.BotSectionDTO{ID: "sec-1", UserID: "u1", Name: "工作", SortOrder: 10, CreatedAt: now, UpdatedAt: now}
	if err := st.UpsertBotSection("u1", sec); err != nil {
		t.Fatalf("UpsertBotSection: %v", err)
	}
	secID := "sec-1"
	bots[0].SectionID = &secID
	bots[0].SortOrder = 20
	bots[0].PinnedOrder = 5
	if err := st.UpsertBot("u1", bots[0]); err != nil {
		t.Fatalf("UpsertBot with section_id/sort_order/pinned_order: %v", err)
	}
	reloaded, err := st.ListBots("u1")
	if err != nil || len(reloaded) != 1 || reloaded[0].SectionID == nil || *reloaded[0].SectionID != "sec-1" || reloaded[0].SortOrder != 20 || reloaded[0].PinnedOrder != 5 {
		t.Fatalf("expected V4.5 columns persisted, got %+v err=%v", reloaded, err)
	}

	// Deleting a cached section MUST clear section_id on bots while preserving the bots themselves.
	if err := st.DeleteBotSection("u1", "sec-1"); err != nil {
		t.Fatalf("DeleteBotSection: %v", err)
	}
	afterDel, err := st.ListBots("u1")
	if err != nil || len(afterDel) != 1 || afterDel[0].SectionID != nil {
		t.Fatalf("DeleteBotSection must clear section_id without deleting bot, got %+v err=%v", afterDel, err)
	}
	secs, err := st.ListBotSections("u1")
	if err != nil || len(secs) != 0 {
		t.Fatalf("expected 0 cached sections after delete, got %+v err=%v", secs, err)
	}

	// LocalPrefs: InspectorWidth (default 282, clamped 248..420) & CollapsedSectionIDs persistence.
	prefs, err := st.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs default: %v", err)
	}
	if prefs.InspectorWidth != DefaultInspectorWidth {
		t.Fatalf("expected default InspectorWidth=%.0f, got %.1f", DefaultInspectorWidth, prefs.InspectorWidth)
	}
	prefs.InspectorWidth = 360
	prefs.CollapsedSectionIDs = []string{"sec-a", "sec-b"}
	if err := st.SavePrefs(prefs); err != nil {
		t.Fatalf("SavePrefs: %v", err)
	}
	prefs2, err := st.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs reload: %v", err)
	}
	if prefs2.InspectorWidth != 360 || len(prefs2.CollapsedSectionIDs) != 2 {
		t.Fatalf("expected persisted InspectorWidth=360 & 2 collapsed sections, got %+v", prefs2)
	}
	if got := ClampInspectorWidthForWindow(420, 1000, 240); got != 340 {
		t.Fatalf("expected ClampInspectorWidthForWindow(420, 1000, 240)=340 protecting 420px canvas, got %.1f", got)
	}
}

func TestV45OrganizeRollbackMarkReadAndPerBotWindowState(t *testing.T) {
	var failOrganize atomic.Bool
	var markReadCalls atomic.Int32
	now := time.Now().UTC()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/b2/organize":
			if failOrganize.Load() {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"code":"ERR_INTERNAL","message":"boom"}}`))
				return
			}
			var req protocol.OrganizeBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			b2 := protocol.BotDTO{ID: "b2", UserID: "u1", Name: "WorkBot", IsPinned: req.IsPinned != nil && *req.IsPinned, SectionID: req.SectionID, CreatedAt: now, UpdatedAt: now}
			writeOK(w, http.StatusOK, protocol.OrganizeBotResponse{Bot: b2, Bots: []protocol.BotDTO{
				{ID: "b1", UserID: "u1", Name: "Fairy", IsDefault: true, IsPinned: true, CreatedAt: now, UpdatedAt: now},
				b2,
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/b2/read":
			markReadCalls.Add(1)
			secWork := "sec-work"
			writeOK(w, http.StatusOK, protocol.BotDTO{
				ID:          "b2",
				UserID:      "u1",
				Name:        "WorkBot",
				SectionID:   &secWork,
				UnreadCount: 0,
				CreatedAt:   now,
				UpdatedAt:   now,
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/bots/b2":
			w.WriteHeader(http.StatusNoContent)
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v45_state.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v45", sec, srv.Client())
	app := NewAppState(st, client, sec)
	defer app.Shutdown()

	var deletedBotID string
	app.OnBotDeleted = func(botID string) { deletedBotID = botID }

	secWork := "sec-work"
	initialBots := []protocol.BotDTO{
		{ID: "b1", UserID: "u1", Name: "Fairy", IsDefault: true, IsPinned: true, CreatedAt: now, UpdatedAt: now},
		{ID: "b2", UserID: "u1", Name: "WorkBot", IsPinned: false, SectionID: &secWork, UnreadCount: 3, CreatedAt: now, UpdatedAt: now},
	}
	if err := st.ReplaceBots("u1", initialBots); err != nil {
		t.Fatalf("seed ReplaceBots: %v", err)
	}
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.SetGate(GateReady)
	app.SetBots(initialBots)
	app.SetSelectedBotID("b1")

	// 1. OrganizeBot failure rolls back optimistic state cleanly WITHOUT polluting SQLite, and remains retryable!
	failOrganize.Store(true)
	pinTrue := true
	if _, err := app.OrganizeBot(context.Background(), "b2", protocol.OrganizeBotRequest{IsPinned: &pinTrue}); err == nil {
		t.Fatalf("expected OrganizeBot error when server returns 500")
	}
	if b2 := app.BotByID("b2"); b2 == nil || b2.IsPinned || b2.SectionID == nil || *b2.SectionID != secWork {
		t.Fatalf("expected OrganizeBot rollback to preserve original state, got %+v", b2)
	}
	dbBots, err := st.ListBots("u1")
	if err != nil {
		t.Fatalf("ListBots after failed OrganizeBot: %v", err)
	}
	for _, b := range dbBots {
		if b.ID == "b2" && b.IsPinned {
			t.Fatalf("P1-1: failed OrganizeBot MUST NOT pollute SQLite, got %+v", b)
		}
	}

	// 2. MarkBotRead clears unread on b2 WITHOUT switching SelectedBotID away from b1.
	if _, err := app.MarkBotRead(context.Background(), "b2"); err != nil {
		t.Fatalf("MarkBotRead: %v", err)
	}
	if app.SelectedBotID.Peek() != "b1" {
		t.Fatalf("MarkBotRead must NOT switch SelectedBotID, got %s", app.SelectedBotID.Peek())
	}
	if b2 := app.BotByID("b2"); b2 == nil || b2.UnreadCount != 0 {
		t.Fatalf("expected b2 UnreadCount=0 after MarkBotRead, got %+v", b2)
	}
	if markReadCalls.Load() != 1 {
		t.Fatalf("expected 1 POST /v1/bots/b2/read call, got %d", markReadCalls.Load())
	}

	// 3. Per-bot BotChatState isolation & OnBotDeleted trigger.
	bs1 := app.BotState("b1")
	bs2 := app.BotState("b2")
	bs1.ComposerText.Set("draft for fairy")
	bs2.ComposerText.Set("draft for workbot")
	if bs1.ComposerText.Peek() != "draft for fairy" || bs2.ComposerText.Peek() != "draft for workbot" {
		t.Fatalf("expected isolated per-bot composer state")
	}
	if err := app.DeleteBot(context.Background(), "b2"); err != nil {
		t.Fatalf("DeleteBot: %v", err)
	}
	if deletedBotID != "b2" {
		t.Fatalf("expected OnBotDeleted('b2') callback, got %q", deletedBotID)
	}
}

// TestV44Round2_ConcurrentRaceSafetyAndAsyncDispatchDeleteSelectBot verifies P0-1, P0-2, and P2-2:
// 1. High-concurrency background CreateBot/SelectBot/findBot/DeleteBot/LoadOlderMessages/StartRealtimeLoopIfReady
//    + ApplyBotLocalPreview + concurrent SSE handleRealtimeUserEvent with an ASYNC dispatcher has ZERO -race issues.
// 2. DeleteBot on the active bot with async SetDispatch ALWAYS computes nextID safely and calls SelectBot(nextID).
// 3. Out-of-order UpdateBot responses NEVER overwrite newer state in memory or SQLite.
func TestV44Round2_ConcurrentRaceSafetyAndAsyncDispatchDeleteSelectBot(t *testing.T) {
	now := time.Now().UTC()
	var mu sync.Mutex
	botsByID := map[string]protocol.BotDTO{
		"bot-default": {ID: "bot-default", UserID: "u-race", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, CreatedAt: now, UpdatedAt: now},
		"bot-del":     {ID: "bot-del", UserID: "u-race", Name: "Temp", AvatarIcon: "terminal", AvatarColor: "sky", CreatedAt: now, UpdatedAt: now},
	}
	var selectBotMessagesCalls atomic.Int32
	var createdSeq atomic.Int32
	var patchCount atomic.Int32
	var patchInFlight atomic.Int32
	var maxPatchInFlight atomic.Int32
	var patchArrival []string
	firstPatchStarted := make(chan struct{})
	releaseFirstPatch := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			mu.Lock()
			list := make([]protocol.BotDTO, 0, len(botsByID))
			for _, b := range botsByID {
				list = append(list, b)
			}
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.SyncBootstrapResponse{
				User:      protocol.UserDTO{ID: "u-race", Email: "race@fairy.test", Nickname: "Race", Role: protocol.RoleUser, Status: protocol.UserStatusActive},
				Bots:      list,
				ChangeSeq: 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots":
			var req protocol.CreateBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			n := createdSeq.Add(1)
			b := protocol.BotDTO{
				ID:          fmt.Sprintf("bot-new-%d", n),
				UserID:      "u-race",
				Name:        req.Name,
				AvatarIcon:  protocol.NormalizeBotAvatarIcon(req.AvatarIcon),
				AvatarColor: protocol.NormalizeBotAvatarColor(req.AvatarColor),
				CreatedAt:   time.Now().UTC(),
				UpdatedAt:   time.Now().UTC(),
			}
			mu.Lock()
			botsByID[b.ID] = b
			mu.Unlock()
			writeOK(w, http.StatusCreated, b)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/v1/bots/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/bots/")
			cur := patchInFlight.Add(1)
			defer patchInFlight.Add(-1)
			for {
				prev := maxPatchInFlight.Load()
				if cur <= prev || maxPatchInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			var req protocol.UpdateBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			n := patchCount.Add(1)
			if id == "bot-default" && n == 1 {
				close(firstPatchStarted)
				<-releaseFirstPatch
			}
			mu.Lock()
			b := botsByID[id]
			if req.Name != nil {
				b.Name = *req.Name
			}
			if req.AvatarIcon != nil {
				b.AvatarIcon = protocol.NormalizeBotAvatarIcon(*req.AvatarIcon)
			}
			if req.AvatarColor != nil {
				b.AvatarColor = protocol.NormalizeBotAvatarColor(*req.AvatarColor)
			}
			if req.IsPinned != nil {
				b.IsPinned = *req.IsPinned
			}
			botsByID[id] = b
			patchArrival = append(patchArrival, b.AvatarColor+"/"+b.AvatarIcon)
			respBot := b
			mu.Unlock()
			writeOK(w, http.StatusOK, respBot)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/bots/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/bots/")
			mu.Lock()
			delete(botsByID, id)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/messages"):
			botID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/bots/"), "/messages")
			if botID == "bot-default" {
				selectBotMessagesCalls.Add(1)
			}
			writeOK(w, http.StatusOK, protocol.ListMessagesResponse{
				Messages: []protocol.MessageDTO{
					{ID: "m-" + botID + "-1", BotID: botID, UserID: "u-race", Seq: 5, Role: protocol.MessageRoleUser, Content: "hi", Status: protocol.MessageStatusCompleted, CreatedAt: now},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			writeOK(w, http.StatusOK, protocol.ListMemoriesResponse{Scope: protocol.MemoryScopeBot})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/revisions":
			writeOK(w, http.StatusOK, protocol.ListMemoryRevisionsResponse{})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/blocklist":
			writeOK(w, http.StatusOK, protocol.ListMemoryBlocklistResponse{})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "round2_race.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-race", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	// Configure a genuinely ASYNC single-threaded UI dispatcher (simulating mygo.RunOnMain / ctx.Post)
	uiQueue := make(chan func(), 512)
	uiDone := make(chan struct{})
	go func() {
		defer close(uiDone)
		for fn := range uiQueue {
			fn()
		}
	}()
	app.SetDispatch(func(fn func()) {
		select {
		case uiQueue <- fn:
		default:
			fn()
		}
	})
	drainUI := func() {
		done := make(chan struct{})
		uiQueue <- func() { close(done) }
		<-done
	}
	defer func() {
		app.Shutdown()
		close(uiQueue)
		<-uiDone
	}()

	ctx := context.Background()
	app.SetGate(GateReady)
	if err := app.BootstrapAndSync(ctx); err != nil {
		t.Fatalf("BootstrapAndSync: %v", err)
	}
	drainUI()

	// 1. P0-2: Delete active bot with async dispatcher MUST trigger SelectBot(nextID) cleanly!
	if err := app.SelectBot(ctx, "bot-del"); err != nil {
		t.Fatalf("SelectBot(bot-del): %v", err)
	}
	drainUI()
	beforeSelectCalls := selectBotMessagesCalls.Load()
	if err := app.DeleteBot(ctx, "bot-del"); err != nil {
		t.Fatalf("DeleteBot(bot-del): %v", err)
	}
	drainUI()
	if got := app.selectedBotID(); got != "bot-default" {
		t.Fatalf("expected DeleteBot to fall back to bot-default under async dispatch, got %q", got)
	}
	if selectBotMessagesCalls.Load() <= beforeSelectCalls {
		t.Fatalf("expected DeleteBot to invoke SelectBot(bot-default) under async dispatch")
	}

	// 2. R2-P1-1: Per-bot UpdateBot calls serialize strictly FIFO (no concurrent wire overlap, strict arrival order)
	var wgPatch sync.WaitGroup
	wgPatch.Add(1)
	go func() {
		defer wgPatch.Done()
		c1 := "coral"
		_, _ = app.UpdateBot(ctx, "bot-default", protocol.UpdateBotRequest{AvatarColor: &c1})
	}()
	<-firstPatchStarted
	secondDone := make(chan error, 1)
	c2 := "violet"
	i2 := "compass"
	app.EnqueueUpdateBot(ctx, "bot-default", protocol.UpdateBotRequest{AvatarColor: &c2, AvatarIcon: &i2}, func(_ uint64, _ protocol.BotDTO, latest bool, err error) {
		if !latest && err == nil {
			err = fmt.Errorf("expected second enqueued update to be latest")
		}
		secondDone <- err
	})
	time.Sleep(30 * time.Millisecond)
	if got := patchCount.Load(); got != 1 {
		t.Fatalf("expected second UpdateBot queued while first in-flight, got patchCount=%d", got)
	}
	close(releaseFirstPatch)
	wgPatch.Wait()
	if err := <-secondDone; err != nil {
		t.Fatalf("second UpdateBot failed: %v", err)
	}
	drainUI()

	if maxPatchInFlight.Load() != 1 {
		t.Fatalf("expected max concurrent in-flight PATCHes = 1, got %d", maxPatchInFlight.Load())
	}
	mu.Lock()
	gotArrival := append([]string(nil), patchArrival...)
	mu.Unlock()
	if len(gotArrival) != 2 || gotArrival[0] != "coral/spark" || gotArrival[1] != "violet/sparkle" {
		t.Fatalf("expected strict FIFO server arrival [coral/spark violet/sparkle], got %v", gotArrival)
	}

	gotBot := app.findBot("bot-default")
	if gotBot == nil || gotBot.AvatarColor != "violet" || gotBot.AvatarIcon != "sparkle" {
		t.Fatalf("serialized UpdateBot did not converge memory state: %+v", gotBot)
	}
	dbBots, err := st.ListBots("u-race")
	if err != nil {
		t.Fatalf("ListBots: %v", err)
	}
	var dbDefault *protocol.BotDTO
	for i := range dbBots {
		if dbBots[i].ID == "bot-default" {
			dbDefault = &dbBots[i]
		}
	}
	if dbDefault == nil || dbDefault.AvatarColor != "violet" || dbDefault.AvatarIcon != "sparkle" {
		t.Fatalf("serialized UpdateBot did not converge SQLite state: %+v", dbDefault)
	}

	// 3. P0-1 & P0-2 stress: concurrent CreateBot/SelectBot/findBot/LoadOlderMessages/StartRealtimeLoopIfReady
	//    + ApplyBotLocalPreview + simulated SSE bot_updated & message_created under -race
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				_ = app.findBot("bot-default")
				_ = app.SelectBot(ctx, "bot-default")
				_ = app.LoadOlderMessages(ctx, "bot-default")
				app.StartRealtimeLoopIfReady()
				app.ApplyBotLocalPreview("bot-default", func(b *protocol.BotDTO) {
					b.AvatarIcon = "compass"
				})
				if i%4 == 0 {
					_, _ = app.CreateBot(ctx, protocol.CreateBotRequest{
						Name:        fmt.Sprintf("Worker-%d-%d", worker, i),
						AvatarIcon:  "spark",
						AvatarColor: "emerald",
					})
				}
				rawBot, _ := json.Marshal(protocol.BotUpdatedEventData{
					BotID: "bot-default",
					Bot: &protocol.BotDTO{
						ID:          "bot-default",
						UserID:      "u-race",
						Name:        "Fairy",
						AvatarIcon:  "compass",
						AvatarColor: "violet",
						IsDefault:   true,
						UnreadCount: int64(i),
					},
				})
				app.handleRealtimeUserEvent(ctx, protocol.UserEventEnvelope{Event: protocol.UserEventBotUpdated}, rawBot)
			}
		}(g)
	}
	wg.Wait()
	drainUI()
}

// TestV45Hardening_AsyncDispatchOrganizeRollbackRetryAndConcurrentRaceSafety verifies V4.5 P0/P1/P2 hardening:
// 1. P1-1: OrganizeBot fails fast when offline, rolls back cleanly on HTTP 500 without polluting SQLite,
//    and succeeds on subsequent retry once recovered.
// 2. V4.5 strict FIFO serialization (R2-P1-1 parity): OrganizeBot / EnqueueOrganizeBot shares a single-user
//    strictly FIFO botMutationQueue with EnqueueUpdateBot / UpdateBot so rapid drag-reorder, context-menu
//    pin/move, and Inspector PATCHes execute strictly one-by-one (maxInFlight == 1) in exact submission order
//    and converge cleanly in memory and SQLite.
// 3. P0-1/P0-2: High-concurrency V4.5 operations (OrganizeBot, Sections CRUD, MarkBotRead, LoadBotConversation,
//    JumpToMessageForBot, LoadOlderMessages, IsSectionCollapsed/SetSectionCollapsed, SetInspectorWidth, and
//    concurrent SSE events with standalone HasOpenWindowForBot) have ZERO -race issues under an ASYNC dispatcher.
func TestV45Hardening_AsyncDispatchOrganizeRollbackRetryAndConcurrentRaceSafety(t *testing.T) {
	now := time.Now().UTC()
	var mu sync.Mutex
	secA := protocol.BotSectionDTO{ID: "sec-a", UserID: "u-v45", Name: "工作", SortOrder: 0, CreatedAt: now, UpdatedAt: now}
	secAID := secA.ID
	botsByID := map[string]protocol.BotDTO{
		"bot-fairy": {ID: "bot-fairy", UserID: "u-v45", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, IsPinned: true, PinnedOrder: 0, CreatedAt: now, UpdatedAt: now},
		"bot-work":  {ID: "bot-work", UserID: "u-v45", Name: "Work", AvatarIcon: "terminal", AvatarColor: "sky", IsPinned: false, SectionID: &secAID, SortOrder: 0, UnreadCount: 2, LastMessageSeq: 5, CreatedAt: now, UpdatedAt: now},
	}
	sectionsByID := map[string]protocol.BotSectionDTO{
		secA.ID: secA,
	}

	var failOrganize atomic.Bool
	var stallFirstOrganize atomic.Bool
	var recordFIFO atomic.Bool
	firstOrgStarted := make(chan struct{})
	releaseFirstOrg := make(chan struct{})
	var secCounter atomic.Int32
	var inFlightMut atomic.Int32
	var maxMutInFlight atomic.Int32
	var mutArrivalCount atomic.Int32
	var arrivalOrder []string

	trackInFlight := func() func() {
		cur := inFlightMut.Add(1)
		for {
			prev := maxMutInFlight.Load()
			if cur <= prev || maxMutInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		return func() {
			inFlightMut.Add(-1)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			mu.Lock()
			bList := make([]protocol.BotDTO, 0, len(botsByID))
			for _, b := range botsByID {
				bList = append(bList, b)
			}
			sList := make([]protocol.BotSectionDTO, 0, len(sectionsByID))
			for _, sc := range sectionsByID {
				sList = append(sList, sc)
			}
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.SyncBootstrapResponse{
				User:        protocol.UserDTO{ID: "u-v45", Email: "v45@fairy.test", Nickname: "V45", Role: protocol.RoleUser, Status: protocol.UserStatusActive},
				Bots:        bList,
				BotSections: sList,
				ChangeSeq:   1,
			})
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/v1/bots/"):
			doneTrack := trackInFlight()
			defer doneTrack()
			id := strings.TrimPrefix(r.URL.Path, "/v1/bots/")
			var req protocol.UpdateBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if recordFIFO.Load() {
				mutArrivalCount.Add(1)
				label := "update:"
				if req.Name != nil {
					label += *req.Name
				}
				mu.Lock()
				arrivalOrder = append(arrivalOrder, label)
				mu.Unlock()
			}
			mu.Lock()
			b := botsByID[id]
			if req.Name != nil {
				b.Name = *req.Name
			}
			if req.IsPinned != nil {
				b.IsPinned = *req.IsPinned
			}
			botsByID[id] = b
			mu.Unlock()
			writeOK(w, http.StatusOK, b)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/organize"):
			doneTrack := trackInFlight()
			defer doneTrack()
			if failOrganize.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"code":"ERR_INTERNAL","message":"server unavailable"}}`))
				return
			}
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/bots/"), "/organize")
			var req protocol.OrganizeBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if recordFIFO.Load() {
				mutArrivalCount.Add(1)
				label := "organize:pin=nil"
				if req.IsPinned != nil {
					label = fmt.Sprintf("organize:pin=%v", *req.IsPinned)
				}
				mu.Lock()
				arrivalOrder = append(arrivalOrder, label)
				mu.Unlock()
			}
			if id == "bot-work" && stallFirstOrganize.CompareAndSwap(true, false) {
				close(firstOrgStarted)
				<-releaseFirstOrg
			}
			mu.Lock()
			b := botsByID[id]
			if req.IsPinned != nil {
				b.IsPinned = *req.IsPinned
			}
			if req.ClearSection != nil && *req.ClearSection {
				b.SectionID = nil
			} else if req.SectionID != nil {
				cp := *req.SectionID
				b.SectionID = &cp
			}
			botsByID[id] = b
			bList := make([]protocol.BotDTO, 0, len(botsByID))
			for _, item := range botsByID {
				bList = append(bList, item)
			}
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.OrganizeBotResponse{Bot: b, Bots: bList})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bot-sections":
			var req protocol.CreateBotSectionRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			n := secCounter.Add(1)
			sc := protocol.BotSectionDTO{
				ID:        fmt.Sprintf("sec-dyn-%d", n),
				UserID:    "u-v45",
				Name:      req.Name,
				SortOrder: int(n) * 10,
				CreatedAt: now,
				UpdatedAt: now,
			}
			mu.Lock()
			sectionsByID[sc.ID] = sc
			mu.Unlock()
			writeOK(w, http.StatusCreated, sc)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/v1/bot-sections/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/bot-sections/")
			var req protocol.UpdateBotSectionRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			sc := sectionsByID[id]
			if req.Name != nil {
				sc.Name = *req.Name
			}
			sectionsByID[id] = sc
			mu.Unlock()
			writeOK(w, http.StatusOK, sc)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/bot-sections/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/bot-sections/")
			mu.Lock()
			delete(sectionsByID, id)
			for bid, b := range botsByID {
				if b.SectionID != nil && *b.SectionID == id {
					b.SectionID = nil
					botsByID[bid] = b
				}
			}
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.DeleteBotSectionResponse{Deleted: true, SectionID: id})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/read"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/bots/"), "/read")
			mu.Lock()
			b := botsByID[id]
			b.UnreadCount = 0
			botsByID[id] = b
			mu.Unlock()
			writeOK(w, http.StatusOK, b)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/messages"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/bots/"), "/messages")
			writeOK(w, http.StatusOK, protocol.ListMessagesResponse{
				Messages: []protocol.MessageDTO{
					{ID: "m-" + id + "-1", BotID: id, UserID: "u-v45", Seq: 5, Role: protocol.MessageRoleUser, Content: "hello", Status: protocol.MessageStatusCompleted, CreatedAt: now},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			writeOK(w, http.StatusOK, protocol.ListMemoriesResponse{Scope: protocol.MemoryScopeBot})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/revisions":
			writeOK(w, http.StatusOK, protocol.ListMemoryRevisionsResponse{})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/blocklist":
			writeOK(w, http.StatusOK, protocol.ListMemoryBlocklistResponse{})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v45_hardening.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v45-harden", secrets, srv.Client())
	app := NewAppState(st, client, secrets)

	// Genuinely ASYNC single-threaded UI dispatcher.
	uiQueue := make(chan func(), 512)
	uiDone := make(chan struct{})
	go func() {
		defer close(uiDone)
		for fn := range uiQueue {
			fn()
		}
	}()
	app.SetDispatch(func(fn func()) {
		select {
		case uiQueue <- fn:
		default:
			fn()
		}
	})
	drainUI := func() {
		done := make(chan struct{})
		uiQueue <- func() { close(done) }
		<-done
	}
	defer func() {
		app.Shutdown()
		close(uiQueue)
		<-uiDone
	}()

	var standaloneOpen atomic.Bool
	standaloneOpen.Store(true)
	app.HasOpenWindowForBot = func(botID string) bool {
		return botID == "bot-work" && standaloneOpen.Load()
	}

	ctx := context.Background()
	app.SetGate(GateReady)
	if err := app.BootstrapAndSync(ctx); err != nil {
		t.Fatalf("BootstrapAndSync: %v", err)
	}
	drainUI()

	// 1a. Offline fail-fast: OrganizeBot MUST fail immediately without mutating memory or SQLite.
	app.SetOfflineMode(true)
	drainUI()
	pinTrue := true
	if _, err := app.OrganizeBot(ctx, "bot-work", protocol.OrganizeBotRequest{IsPinned: &pinTrue}); err == nil {
		t.Fatalf("expected OrganizeBot error in offline mode")
	}
	drainUI()
	if b := app.findBot("bot-work"); b == nil || b.IsPinned {
		t.Fatalf("offline OrganizeBot must not mutate memory state, got %+v", b)
	}
	app.SetOfflineMode(false)
	drainUI()

	// 1b. HTTP 500 rollback + zero SQLite pollution + clean retry after recovery under async dispatch.
	failOrganize.Store(true)
	if _, err := app.OrganizeBot(ctx, "bot-work", protocol.OrganizeBotRequest{IsPinned: &pinTrue}); err == nil {
		t.Fatalf("expected OrganizeBot error on HTTP 500")
	}
	drainUI()
	if b := app.findBot("bot-work"); b == nil || b.IsPinned || b.SectionID == nil || *b.SectionID != secAID {
		t.Fatalf("expected OrganizeBot 500 rollback in cachedBots, got %+v", b)
	}
	var uiWork *protocol.BotDTO
	uiQueue <- func() { uiWork = app.BotByID("bot-work") }
	drainUI()
	if uiWork == nil || uiWork.IsPinned || uiWork.SectionID == nil || *uiWork.SectionID != secAID {
		t.Fatalf("expected OrganizeBot 500 rollback in UI Bots signal, got %+v", uiWork)
	}
	dbBots, _ := st.ListBots("u-v45")
	for _, b := range dbBots {
		if b.ID == "bot-work" && b.IsPinned {
			t.Fatalf("P1-1: failed OrganizeBot must never pollute SQLite, got %+v", b)
		}
	}

	// Retry after server recovers -> succeeds and persists to SQLite.
	failOrganize.Store(false)
	if _, err := app.OrganizeBot(ctx, "bot-work", protocol.OrganizeBotRequest{IsPinned: &pinTrue}); err != nil {
		t.Fatalf("retry OrganizeBot after recovery failed: %v", err)
	}
	drainUI()
	if b := app.findBot("bot-work"); b == nil || !b.IsPinned {
		t.Fatalf("expected retried OrganizeBot to pin bot-work, got %+v", b)
	}

	// 2. V4.5 strict FIFO serialization across OrganizeBot & UpdateBot (single-user shared botMutationQueue):
	//    Enqueue OrganizeBot(pin=false) [stalled], then UpdateBot(name="Work-Renamed"), then OrganizeBot(pin=true).
	//    Requests 2 & 3 MUST wait behind request 1 (maxInFlight == 1, exact FIFO server arrival order) and converge cleanly!
	maxMutInFlight.Store(0)
	mutArrivalCount.Store(0)
	mu.Lock()
	arrivalOrder = nil
	mu.Unlock()
	recordFIFO.Store(true)
	stallFirstOrganize.Store(true)

	pinFalse := false
	renamed := "Work-Renamed"
	done1 := make(chan struct{})
	done2 := make(chan struct{})
	done3 := make(chan struct{})
	var latest1, latest2, latest3 bool
	var err1, err2, err3 error

	if _, err := app.EnqueueOrganizeBot(ctx, "bot-work", protocol.OrganizeBotRequest{IsPinned: &pinFalse}, func(_ uint64, _ protocol.OrganizeBotResponse, latest bool, err error) {
		latest1, err1 = latest, err
		close(done1)
	}); err != nil {
		t.Fatalf("EnqueueOrganizeBot #1 failed: %v", err)
	}
	<-firstOrgStarted

	app.EnqueueUpdateBot(ctx, "bot-work", protocol.UpdateBotRequest{Name: &renamed}, func(_ uint64, _ protocol.BotDTO, latest bool, err error) {
		latest2, err2 = latest, err
		close(done2)
	})
	if _, err := app.EnqueueOrganizeBot(ctx, "bot-work", protocol.OrganizeBotRequest{IsPinned: &pinTrue}, func(_ uint64, _ protocol.OrganizeBotResponse, latest bool, err error) {
		latest3, err3 = latest, err
		close(done3)
	}); err != nil {
		t.Fatalf("EnqueueOrganizeBot #3 failed: %v", err)
	}

	// While request #1 is stalled, neither #2 nor #3 may hit the server concurrently!
	time.Sleep(50 * time.Millisecond)
	if got := mutArrivalCount.Load(); got != 1 {
		t.Fatalf("strict FIFO violated: expected only 1 in-flight mutation while #1 stalled, got %d", got)
	}

	close(releaseFirstOrg)
	<-done1
	<-done2
	<-done3
	recordFIFO.Store(false)
	drainUI()

	if err1 != nil || err2 != nil || err3 != nil {
		t.Fatalf("expected all 3 serialized mutations to succeed, got errs=%v %v %v", err1, err2, err3)
	}
	if latest1 || latest2 || !latest3 {
		t.Fatalf("expected latest flags [false false true], got [%v %v %v]", latest1, latest2, latest3)
	}
	if got := maxMutInFlight.Load(); got != 1 {
		t.Fatalf("strict FIFO violated: expected maxMutInFlight == 1, got %d", got)
	}
	mu.Lock()
	gotOrder := append([]string(nil), arrivalOrder...)
	mu.Unlock()
	wantOrder := []string{"organize:pin=false", "update:Work-Renamed", "organize:pin=true"}
	if len(gotOrder) != len(wantOrder) || gotOrder[0] != wantOrder[0] || gotOrder[1] != wantOrder[1] || gotOrder[2] != wantOrder[2] {
		t.Fatalf("expected strict FIFO server arrival order %v, got %v", wantOrder, gotOrder)
	}
	if b := app.findBot("bot-work"); b == nil || !b.IsPinned || b.Name != "Work-Renamed" {
		t.Fatalf("expected converged bot-work (IsPinned=true, Name=Work-Renamed) in memory, got %+v", b)
	}
	// Wait briefly for task #3 SQLite persistence (runs right after onOrganize callback).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var okDB bool
		if persisted, err := st.ListBots("u-v45"); err == nil {
			for _, b := range persisted {
				if b.ID == "bot-work" && b.IsPinned && b.Name == "Work-Renamed" {
					okDB = true
				}
			}
		}
		if okDB {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	persistedBots, _ := st.ListBots("u-v45")
	foundConverged := false
	for _, b := range persistedBots {
		if b.ID == "bot-work" && b.IsPinned && b.Name == "Work-Renamed" {
			foundConverged = true
		}
	}
	if !foundConverged {
		t.Fatalf("expected SQLite convergence to (IsPinned=true, Name=Work-Renamed), got %+v", persistedBots)
	}

	// 3. P0-1/P0-2 high-concurrency V4.5 stress under -race + async dispatch.
	maxMutInFlight.Store(0)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				_ = app.LoadBotConversation(ctx, "bot-work")
				_ = app.LoadOlderMessages(ctx, "bot-work")
				_ = app.JumpToMessageForBot(ctx, "bot-work", 5)
				_, _ = app.MarkBotRead(ctx, "bot-work")
				_ = app.SetSectionCollapsed("sec-a", i%2 == 0)
				_ = app.IsSectionCollapsed("sec-a")
				_ = app.SetInspectorWidth(float32(280 + i*10))
				p := i%2 == 0
				_, _ = app.OrganizeBot(ctx, "bot-work", protocol.OrganizeBotRequest{IsPinned: &p})
				if i%4 == 0 {
					sc, err := app.CreateBotSection(ctx, fmt.Sprintf("分组-%d-%d", worker, i))
					if err == nil && sc.ID != "" {
						renamed := sc.Name + "-改"
						_, _ = app.UpdateBotSection(ctx, sc.ID, protocol.UpdateBotSectionRequest{Name: &renamed})
						_, _ = app.DeleteBotSection(ctx, sc.ID)
					}
				}
				rawMsg, _ := json.Marshal(protocol.MessageCreatedEventData{
					BotID: "bot-work",
					Message: protocol.MessageDTO{
						ID:        fmt.Sprintf("sse-m-%d-%d", worker, i),
						BotID:     "bot-work",
						UserID:    "u-v45",
						Seq:       int64(100 + worker*20 + i),
						Role:      protocol.MessageRoleAssistant,
						Content:   "concurrent reply",
						Status:    protocol.MessageStatusCompleted,
						CreatedAt: now,
					},
				})
				app.handleRealtimeUserEvent(ctx, protocol.UserEventEnvelope{Event: protocol.UserEventMessageCreated}, rawMsg)
				rawSec, _ := json.Marshal(protocol.BotSectionUpdatedEventData{
					SectionID: "sec-a",
					Section:   &secA,
				})
				app.handleRealtimeUserEvent(ctx, protocol.UserEventEnvelope{Event: protocol.UserEventBotSectionUpdated}, rawSec)
			}
		}(g)
	}
	wg.Wait()
	drainUI()
	if got := maxMutInFlight.Load(); got > 1 {
		t.Fatalf("concurrent stress violated single-user bot mutation serialization: maxMutInFlight=%d", got)
	}
}

// TestV44Round3_RemoteBotDeleteSwitchesOrClearsActiveSelection verifies R2-P2-1 + V4.5 OnBotDeleted hook:
// Remote bot deletion via BOTH SyncChanges (SyncOpDelete) and SSE realtime (UserEventBotUpdated{Deleted:true})
// switches SelectedBotID & loads messages for nextID when another bot exists, clears selection/messages
// cleanly when the last bot is deleted, and dispatches OnBotDeleted so standalone windows auto-close.
func TestV44Round3_RemoteBotDeleteSwitchesOrClearsActiveSelection(t *testing.T) {
	now := time.Now().UTC()
	var mu sync.Mutex
	var fetchedMsgBotIDs []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/messages"):
			botID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/bots/"), "/messages")
			mu.Lock()
			fetchedMsgBotIDs = append(fetchedMsgBotIDs, botID)
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.ListMessagesResponse{
				Messages: []protocol.MessageDTO{
					{
						ID:        "msg-" + botID,
						BotID:     botID,
						UserID:    "u-del",
						Seq:       1,
						Role:      protocol.MessageRoleAssistant,
						Content:   "hello from " + botID,
						Status:    protocol.MessageStatusCompleted,
						CreatedAt: now,
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			writeOK(w, http.StatusOK, protocol.ListMemoriesResponse{Scope: protocol.MemoryScopeBot})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/revisions":
			writeOK(w, http.StatusOK, protocol.ListMemoryRevisionsResponse{})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/blocklist":
			writeOK(w, http.StatusOK, protocol.ListMemoryBlocklistResponse{})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "r3_remote_delete.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-del", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	var deletedNotified []string
	app.OnBotDeleted = func(botID string) {
		mu.Lock()
		deletedNotified = append(deletedNotified, botID)
		mu.Unlock()
	}

	bot1 := protocol.BotDTO{ID: "bot-1", UserID: "u-del", Name: "Bot One", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, CreatedAt: now, UpdatedAt: now}
	bot2 := protocol.BotDTO{ID: "bot-2", UserID: "u-del", Name: "Bot Two", AvatarIcon: "terminal", AvatarColor: "sky", CreatedAt: now, UpdatedAt: now}
	bot3 := protocol.BotDTO{ID: "bot-3", UserID: "u-del", Name: "Bot Three", AvatarIcon: "compass", AvatarColor: "coral", CreatedAt: now, UpdatedAt: now}
	for _, b := range []protocol.BotDTO{bot1, bot2, bot3} {
		_ = st.UpsertBot("u-del", b)
	}
	app.SetCurrentUser(&protocol.UserDTO{ID: "u-del", Email: "del@fairy.test", Nickname: "Del", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(GateReady)
	app.SetBots([]protocol.BotDTO{bot1, bot2, bot3})
	app.SetSelectedBotID("bot-2")

	ctx := context.Background()

	// 1. SyncChanges remote delete of active bot-2 -> MUST switch to bot-1, load bot-1 messages, and notify OnBotDeleted!
	app.applySyncEvent(ctx, protocol.SyncEventDTO{
		EntityType: protocol.SyncEntityBot,
		EntityID:   "bot-2",
		Op:         protocol.SyncOpDelete,
	})
	if got := app.SelectedBotID.Peek(); got != "bot-1" {
		t.Fatalf("SyncOpDelete of active bot-2 must switch SelectedBotID to bot-1, got %q", got)
	}
	if msgs := app.Messages.Peek(); len(msgs) != 1 || msgs[0].BotID != "bot-1" {
		t.Fatalf("SyncOpDelete of active bot-2 must load bot-1 messages, got %+v", msgs)
	}

	// 2. SSE UserEventBotUpdated{Deleted:true} of active bot-1 -> MUST switch to bot-3, load bot-3 messages, and notify OnBotDeleted!
	rawDel1, _ := json.Marshal(protocol.BotUpdatedEventData{BotID: "bot-1", Deleted: true})
	app.handleRealtimeUserEvent(ctx, protocol.UserEventEnvelope{Event: protocol.UserEventBotUpdated}, rawDel1)
	if got := app.SelectedBotID.Peek(); got != "bot-3" {
		t.Fatalf("SSE delete of active bot-1 must switch SelectedBotID to bot-3, got %q", got)
	}
	if msgs := app.Messages.Peek(); len(msgs) != 1 || msgs[0].BotID != "bot-3" {
		t.Fatalf("SSE delete of active bot-1 must load bot-3 messages, got %+v", msgs)
	}

	// 3. SSE UserEventBotUpdated{Deleted:true} of last active bot-3 -> MUST clear SelectedBotID & Messages and notify OnBotDeleted!
	rawDel3, _ := json.Marshal(protocol.BotUpdatedEventData{BotID: "bot-3", Deleted: true})
	app.handleRealtimeUserEvent(ctx, protocol.UserEventEnvelope{Event: protocol.UserEventBotUpdated}, rawDel3)
	if got := app.SelectedBotID.Peek(); got != "" {
		t.Fatalf("SSE delete of last bot must clear SelectedBotID, got %q", got)
	}
	if got := app.selectedBotID(); got != "" {
		t.Fatalf("SSE delete of last bot must clear cachedSelectedBotID, got %q", got)
	}
	if msgs := app.Messages.Peek(); len(msgs) != 0 {
		t.Fatalf("SSE delete of last bot must clear Messages, got %+v", msgs)
	}

	mu.Lock()
	gotFetches := append([]string(nil), fetchedMsgBotIDs...)
	gotDeleted := append([]string(nil), deletedNotified...)
	mu.Unlock()
	if len(gotFetches) != 2 || gotFetches[0] != "bot-1" || gotFetches[1] != "bot-3" {
		t.Fatalf("expected SelectBot fetches [bot-1 bot-3], got %v", gotFetches)
	}
	if len(gotDeleted) != 3 || gotDeleted[0] != "bot-2" || gotDeleted[1] != "bot-1" || gotDeleted[2] != "bot-3" {
		t.Fatalf("expected OnBotDeleted callbacks [bot-2 bot-1 bot-3], got %v", gotDeleted)
	}

	// 4. Nil OnBotDeleted guard: remote delete with nil callback must not panic.
	app.OnBotDeleted = nil
	bot4 := protocol.BotDTO{ID: "bot-4", UserID: "u-del", Name: "Bot Four", AvatarIcon: "spark", AvatarColor: "ink", CreatedAt: now, UpdatedAt: now}
	app.SetBots([]protocol.BotDTO{bot4})
	app.SetSelectedBotID("bot-4")
	app.applySyncEvent(ctx, protocol.SyncEventDTO{
		EntityType: protocol.SyncEntityBot,
		EntityID:   "bot-4",
		Op:         protocol.SyncOpDelete,
	})
	if got := app.SelectedBotID.Peek(); got != "" {
		t.Fatalf("expected SelectedBotID cleared after deleting bot-4 with nil OnBotDeleted, got %q", got)
	}
}

func TestV46AdminModelDiscoveryLookupActivateAndWindowConflictCleanup(t *testing.T) {
	var mu sync.Mutex
	var lastDiscoverReq protocol.DiscoverModelsRequest
	var lastLookupReq protocol.LookupModelMetadataRequest
	activeID := "m-1"

	modelsList := func() []protocol.AdminModelDTO {
		return []protocol.AdminModelDTO{
			{ModelDTO: protocol.ModelDTO{ID: "m-1", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4-20250514", DisplayName: "Claude Sonnet 4", IsEnabled: activeID == "m-1", IsDefault: activeID == "m-1"}},
			{ModelDTO: protocol.ModelDTO{ID: "m-2", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4o-mini", DisplayName: "GPT-4o mini", IsEnabled: activeID == "m-2", IsDefault: activeID == "m-2"}},
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models/discover":
			var req protocol.DiscoverModelsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastDiscoverReq = req
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.DiscoverModelsResponse{
				Provider: req.Provider,
				BaseURL:  "https://api.openai.com/v1",
				Models: []protocol.DiscoveredModelDTO{
					{ID: "gpt-4.1", DisplayName: "GPT-4.1"},
					{ID: "gpt-4o-mini", DisplayName: "GPT-4o mini"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models/lookup":
			var req protocol.LookupModelMetadataRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastLookupReq = req
			mu.Unlock()
			if req.ModelID == "gpt-4.1" {
				writeOK(w, http.StatusOK, protocol.LookupModelMetadataResponse{
					Found:  true,
					Source: "models.dev",
					Match: &protocol.ModelCatalogLookupMatch{
						CatalogProvider:       "openai",
						CatalogModelID:        "gpt-4.1",
						DisplayName:           "GPT-4.1",
						ContextWindow:         1000000,
						MaxOutputTokens:       32768,
						PriceInputMicros:      2000000,
						PriceOutputMicros:     8000000,
						PriceCacheReadMicros:  500000,
						PriceCacheWriteMicros: 0,
						SupportsTools:         true,
						SupportsCaching:       true,
					},
				})
				return
			}
			writeOK(w, http.StatusOK, protocol.LookupModelMetadataResponse{
				Found:   false,
				Source:  "models.dev",
				Message: "not found",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models/m-2/activate":
			mu.Lock()
			activeID = "m-2"
			list := modelsList()
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.ActivateModelResponse{
				Model:  list[1],
				Models: list,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/settings":
			mu.Lock()
			cur := activeID
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.SystemSettingsDTO{
				DefaultChatModelID: &cur,
				MemoryBudget:       protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
			})
		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "v46.db"))
	defer st.Close()
	client := NewClient(srv.URL, "dev-v46", NewMemorySecretStore(), srv.Client())
	app := NewAppState(st, client, NewMemorySecretStore())
	defer app.Shutdown()

	ctx := context.Background()
	disc, err := app.DiscoverAdminModels(ctx, protocol.DiscoverModelsRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ExistingModelID: "m-2",
	})
	if err != nil {
		t.Fatalf("DiscoverAdminModels: %v", err)
	}
	if len(disc.Models) != 2 || disc.Models[0].ID != "gpt-4.1" {
		t.Fatalf("unexpected discover response: %+v", disc)
	}
	mu.Lock()
	gotDisc := lastDiscoverReq
	mu.Unlock()
	if gotDisc.ExistingModelID != "m-2" || gotDisc.APIKey != "" {
		t.Fatalf("expected existing_model_id=m-2 with blank api_key, got %+v", gotDisc)
	}

	hit, err := app.LookupAdminModelCatalog(ctx, protocol.LookupModelMetadataRequest{
		Provider: protocol.ProviderOpenAICompat,
		ModelID:  "gpt-4.1",
	})
	if err != nil || !hit.Found || hit.Match == nil || hit.Match.ContextWindow != 1000000 {
		t.Fatalf("unexpected lookup hit: resp=%+v err=%v", hit, err)
	}
	mu.Lock()
	gotLookup := lastLookupReq
	mu.Unlock()
	if gotLookup.ModelID != "gpt-4.1" {
		t.Fatalf("unexpected lookup request: %+v", gotLookup)
	}

	miss, err := app.LookupAdminModelCatalog(ctx, protocol.LookupModelMetadataRequest{
		Provider: protocol.ProviderOpenAICompat,
		ModelID:  "custom-alias-x",
	})
	if err != nil || miss.Found {
		t.Fatalf("expected lookup miss without error, got resp=%+v err=%v", miss, err)
	}

	actResp, err := app.ActivateAdminModel(ctx, "m-2")
	if err != nil {
		t.Fatalf("ActivateAdminModel: %v", err)
	}
	if actResp.Model.ID != "m-2" || !actResp.Model.IsEnabled {
		t.Fatalf("expected m-2 activated, got %+v", actResp.Model)
	}
	if got := app.Models.Peek(); len(got) != 1 || got[0].ID != "m-2" {
		t.Fatalf("expected user Models synced to sole active m-2, got %+v", got)
	}
	if cfg := app.AdminSettings.Peek(); cfg == nil || cfg.DefaultChatModelID == nil || *cfg.DefaultChatModelID != "m-2" {
		t.Fatalf("expected AdminSettings.DefaultChatModelID synced to m-2, got %+v", cfg)
	}

	// ClearMemoryConflictForWindow only clears matching window conflicts
	app.SetMemoryConflict(&MemoryConflictDraft{SourceWindowID: "standalone:bot-2", MemoryID: "mem-1", DraftContent: "draft"})
	app.ClearMemoryConflictForWindow("standalone:bot-9")
	if app.MemoryConflict.Peek() == nil {
		t.Fatalf("clearing unrelated window must NOT clear standalone:bot-2 conflict")
	}
	app.ClearMemoryConflictForWindow("standalone:bot-2")
	if app.MemoryConflict.Peek() != nil {
		t.Fatalf("expected standalone:bot-2 conflict cleared")
	}
}
