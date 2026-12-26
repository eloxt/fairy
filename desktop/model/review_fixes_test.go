package model

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// [D-P1-3] Verify non-terminal SSE fallback reload:
//  1. When the bot has a stale ActiveRunID and ListMessages returns non-streaming messages,
//     stale ActiveRunID is cleared locally (cache + SQLite) and SSE is NOT re-attached (zero storm).
//  2. Even if ListMessages still returns a streaming assistant message on non-terminal SSE exit,
//     autoAttachSSE=false prevents an infinite reconnect loop.
func TestReviewFix_D_P1_3_NonTerminalSSEFallbackClearsStaleActiveRunNoStorm(t *testing.T) {
	now := time.Now().UTC()

	t.Run("clears_stale_active_run_when_timeline_completed", func(t *testing.T) {
		var sseAttempts atomic.Int32
		var listCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-stale-1/stream":
				sseAttempts.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
			case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/messages":
				listCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMessagesResponse{
					Messages: []protocol.MessageDTO{
						{ID: "u-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hi", Status: protocol.MessageStatusCompleted, CreatedAt: now},
						{ID: "a-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "done", Status: protocol.MessageStatusCompleted, CreatedAt: now},
					},
				}))
			case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/memories":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMemoriesResponse{}))
			case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/connectors":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{"connectors": []any{}}))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		st, err := OpenLocalStore(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		secrets := NewMemorySecretStore()
		client := NewClient(srv.URL, "dev-d-p1-3", secrets, srv.Client())
		app := NewAppState(st, client, secrets)
		defer app.Shutdown()
		app.SetRunStreamRetryDelaysForTest([]time.Duration{0, 2 * time.Millisecond, 2 * time.Millisecond, 2 * time.Millisecond, 2 * time.Millisecond})

		staleRunID := "run-stale-1"
		app.upsertBotLocal(protocol.BotDTO{
			ID:          "bot-1",
			UserID:      "u-1",
			Name:        "Bot 1",
			ActiveRunID: &staleRunID,
			UpdatedAt:   now,
		})
		app.SelectedBotID.Set("bot-1")

		// Attach SSE to the stale run; all 5 attempts fail -> triggers non-terminal fallback reload.
		app.AttachRunStream("bot-1", staleRunID, "u-1", "a-1")

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if listCalls.Load() >= 1 && app.ActiveRunForBot("bot-1") == nil {
				if b := app.findBot("bot-1"); b != nil && b.ActiveRunID == nil {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		// Give extra grace period to confirm NO reconnect storm fires.
		time.Sleep(80 * time.Millisecond)

		if got := sseAttempts.Load(); got != 5 {
			t.Fatalf("expected exactly 5 SSE attempts (zero reconnect storm), got %d", got)
		}
		if b := app.findBot("bot-1"); b == nil || b.ActiveRunID != nil {
			t.Fatalf("expected stale ActiveRunID cleared to nil, got %+v", b)
		}
	})

	t.Run("no_reattach_storm_even_if_server_still_reports_streaming", func(t *testing.T) {
		var sseAttempts atomic.Int32
		var listCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-stuck-1/stream":
				sseAttempts.Add(1)
				w.WriteHeader(http.StatusBadGateway)
			case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/messages":
				listCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMessagesResponse{
					Messages: []protocol.MessageDTO{
						{ID: "u-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hi", Status: protocol.MessageStatusCompleted, CreatedAt: now},
						{ID: "a-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "partial", Status: protocol.MessageStatusStreaming, CreatedAt: now},
					},
				}))
			case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/memories":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMemoriesResponse{}))
			case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/connectors":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{"connectors": []any{}}))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		st, err := OpenLocalStore(filepath.Join(t.TempDir(), "state2.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		secrets := NewMemorySecretStore()
		client := NewClient(srv.URL, "dev-d-p1-3-b", secrets, srv.Client())
		app := NewAppState(st, client, secrets)
		defer app.Shutdown()
		app.SetRunStreamRetryDelaysForTest([]time.Duration{0, 2 * time.Millisecond, 2 * time.Millisecond, 2 * time.Millisecond, 2 * time.Millisecond})

		stuckRunID := "run-stuck-1"
		app.upsertBotLocal(protocol.BotDTO{
			ID:          "bot-1",
			UserID:      "u-1",
			Name:        "Bot 1",
			ActiveRunID: &stuckRunID,
			UpdatedAt:   now,
		})
		app.SelectedBotID.Set("bot-1")

		app.AttachRunStream("bot-1", stuckRunID, "u-1", "a-1")

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if listCalls.Load() >= 1 && app.ActiveRunForBot("bot-1") == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(80 * time.Millisecond)

		if got := sseAttempts.Load(); got != 5 {
			t.Fatalf("expected autoAttachSSE=false to stop reconnect storm at 5 attempts, got %d", got)
		}
	})
}
