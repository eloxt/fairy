package model

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

	botA := protocol.BotDTO{ID: "bot-a", UserID: "u-a", Name: "Fairy A", ModelID: strPtr("m-1"), IsPinned: true, UnreadCount: 2, LastMessageAt: &now, UpdatedAt: now}
	botB := protocol.BotDTO{ID: "bot-b", UserID: "u-b", Name: "Fairy B", ModelID: strPtr("m-1"), LastMessageAt: &now, UpdatedAt: now}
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
				Bots:      []protocol.BotDTO{{ID: "bot-fairy", UserID: "u-new", Name: "Fairy", ModelID: strPtr("m1"), IsDefault: true, UpdatedAt: now}},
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
			// Hold open until client calls StopRun
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
			<-r.Context().Done()
		case r.Method == http.MethodPost && r.URL.Path == "/v1/runs/run-2/stop":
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
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.Gate.Set(GateReady)
	app.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u1", Name: "Bot One"},
		{ID: "bot-2", UserID: "u1", Name: "Bot Two"},
	})
	app.SelectedBotID.Set("bot-1")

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
	app.RunOnUI(func() {
		app.SelectedBotID.Set("bot-2")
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
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})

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
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Status: protocol.UserStatusActive})
	app.Gate.Set(GateReady)
	app.SelectedBotID.Set("bot-1")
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
				USDToCNYRate: 7.2,
				Today: protocol.UsagePeriodSummary{
					Total:      protocol.TokenUsageSummary{InputTokens: 1000, CacheReadTokens: 4000, OutputTokens: 500, CostUSDMicros: 25000, CostCNYMicros: 180000, CacheHitRate: 0.8},
					ChatMain:   protocol.TokenUsageSummary{CostUSDMicros: 20000, CostCNYMicros: 144000},
					Background: protocol.TokenUsageSummary{CostUSDMicros: 5000, CostCNYMicros: 36000},
					ByBot:      []protocol.BotUsageSummary{{BotID: strPtr("b1"), BotName: "Fairy", Summary: protocol.TokenUsageSummary{CostUSDMicros: 25000, CostCNYMicros: 180000}}},
				},
				ThisMonth: protocol.UsagePeriodSummary{
					Total: protocol.TokenUsageSummary{InputTokens: 10000, CacheReadTokens: 40000, OutputTokens: 5000, CostUSDMicros: 250000, CostCNYMicros: 1800000, CacheHitRate: 0.8},
				},
				AllTime: protocol.UsagePeriodSummary{
					Total: protocol.TokenUsageSummary{CostUSDMicros: 1250000, CostCNYMicros: 9000000},
				},
			})
		case "/v1/admin/users":
			writeOK(w, http.StatusOK, protocol.AdminListUsersResponse{Users: []protocol.UserDTO{{ID: "u-pending", Email: "p@fairy.test", Status: protocol.UserStatusPending}}})
		case "/v1/admin/models":
			writeOK(w, http.StatusOK, protocol.AdminListModelsResponse{Models: []protocol.AdminModelDTO{{ModelDTO: protocol.ModelDTO{ID: "m1", DisplayName: "Claude Sonnet", IsDefault: true, IsEnabled: true}}}})
		case "/v1/admin/settings":
			writeOK(w, http.StatusOK, protocol.SystemSettingsDTO{USDToCNYRate: 7.25, MemoryBudget: protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2}})
		case "/v1/admin/usage":
			writeOK(w, http.StatusOK, protocol.AdminUsageResponse{
				USDToCNYRate: 7.25,
				Total:        protocol.TokenUsageSummary{CostUSDMicros: 5000000, CostCNYMicros: 36250000},
				ByUser:       []protocol.AdminUserUsageRow{{UserID: "u1", Nickname: "Owner", Email: "o@fairy.test", Summary: protocol.TokenUsageSummary{CostUSDMicros: 5000000, CostCNYMicros: 36250000}}},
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
