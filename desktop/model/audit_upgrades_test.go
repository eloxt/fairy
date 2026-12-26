package model

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestAudit_BotLoadSeqDropsStaleAndReconcilesLiveState(t *testing.T) {
	now := time.Now().UTC()

	req1Started := make(chan struct{})
	releaseReq1 := make(chan struct{})
	var msgCallCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/messages":
			n := msgCallCount.Add(1)
			if n == 1 {
				close(req1Started)
				<-releaseReq1
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMessagesResponse{
					Messages: []protocol.MessageDTO{
						{ID: "m-stale", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleAssistant, Content: "stale-old", Status: protocol.MessageStatusCompleted, CreatedAt: now},
					},
				}))
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMessagesResponse{
				Messages: []protocol.MessageDTO{
					{ID: "m-fresh", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "fresh-new", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(time.Second)},
				},
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/memories":
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMemoriesResponse{}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store, err := OpenLocalStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-audit-seq", secrets, srv.Client())
	app := NewAppState(store, client, secrets)
	defer app.Shutdown()
	app.SelectedBotID.Set("bot-1")

	errCh1 := make(chan error, 1)
	go func() {
		errCh1 <- app.LoadBotConversation(context.Background(), "bot-1")
	}()
	<-req1Started

	// Launch newer LoadBotConversation #2 while #1 is in flight.
	if err := app.LoadBotConversation(context.Background(), "bot-1"); err != nil {
		t.Fatalf("LoadBotConversation #2 failed: %v", err)
	}
	if msgs := app.Messages.Peek(); len(msgs) != 1 || msgs[0].ID != "m-fresh" {
		t.Fatalf("expected fresh-new after #2, got %+v", msgs)
	}

	// Unblock stale #1 and ensure it does NOT overwrite #2.
	close(releaseReq1)
	if err := <-errCh1; err != nil {
		t.Fatalf("LoadBotConversation #1 error: %v", err)
	}
	if msgs := app.Messages.Peek(); len(msgs) != 1 || msgs[0].ID != "m-fresh" {
		t.Fatalf("stale LoadBotConversation overwrote newer messages: %+v", msgs)
	}

	// Reconcile monotonicity: terminal approval/question states + live SSE UIBlocks/TodoItems must never regress.
	existing := []protocol.MessageDTO{
		{
			ID:      "m-1",
			BotID:   "bot-1",
			Seq:     1,
			Role:    protocol.MessageRoleAssistant,
			Content: "longer live streamed content",
			Status:  protocol.MessageStatusStreaming,
			Approvals: []protocol.ToolApprovalDTO{
				{ID: "ap-1", Status: protocol.ToolApprovalSucceeded, ResultSummary: "done"},
			},
			Questions: []protocol.ToolQuestionDTO{
				{ID: "q-1", Status: protocol.ToolQuestionAnswered},
			},
			UIBlocks: []protocol.UIBlockDTO{
				{BlockID: "blk-1", Type: protocol.UIBlockTypeWidget, Title: "Summary"},
			},
			TodoItems: []protocol.TodoItemDTO{
				{ID: "t-1", Title: "Step 1", Status: protocol.TodoStatusCompleted},
			},
		},
		{
			ID:      "m-inflight",
			BotID:   "bot-1",
			Seq:     2,
			Role:    protocol.MessageRoleAssistant,
			Content: "streaming now",
			Status:  protocol.MessageStatusStreaming,
		},
	}
	app.setCachedBotMessages("bot-1", existing)
	app.RunOnUI(func() {
		app.Messages.Set(existing)
		app.BotState("bot-1").Messages.Set(existing)
	})
	app.mu.Lock()
	app.activeRuns["bot-1"] = &ActiveRunStream{AssistantMsgID: "m-inflight"}
	app.mu.Unlock()

	incoming := []protocol.MessageDTO{
		{
			ID:      "m-1",
			BotID:   "bot-1",
			Seq:     1,
			Role:    protocol.MessageRoleAssistant,
			Content: "short",
			Status:  protocol.MessageStatusStreaming,
			Approvals: []protocol.ToolApprovalDTO{
				{ID: "ap-1", Status: protocol.ToolApprovalPending},
			},
			Questions: []protocol.ToolQuestionDTO{
				{ID: "q-1", Status: protocol.ToolQuestionPending},
			},
		},
	}
	merged := app.reconcileLoadedMessages("bot-1", incoming)
	if len(merged) != 2 {
		t.Fatalf("expected 2 merged messages (preserving active run), got %d", len(merged))
	}
	if merged[0].Approvals[0].Status != protocol.ToolApprovalSucceeded {
		t.Fatalf("approval status regressed to %q", merged[0].Approvals[0].Status)
	}
	if merged[0].Questions[0].Status != protocol.ToolQuestionAnswered {
		t.Fatalf("question status regressed to %q", merged[0].Questions[0].Status)
	}
	if len(merged[0].UIBlocks) != 1 || merged[0].UIBlocks[0].BlockID != "blk-1" {
		t.Fatalf("UIBlocks lost during reconcile: %+v", merged[0].UIBlocks)
	}
	if len(merged[0].TodoItems) != 1 || merged[0].TodoItems[0].ID != "t-1" {
		t.Fatalf("TodoItems lost during reconcile: %+v", merged[0].TodoItems)
	}
	if merged[0].Content != "longer live streamed content" {
		t.Fatalf("streaming content regressed to %q", merged[0].Content)
	}
}

func TestAudit_SSERetry5AttemptsAndFallbackConvergence(t *testing.T) {
	now := time.Now().UTC()
	var sseAttempts atomic.Int32
	var listMessagesCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/messages":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SendMessageResponse{
				RunID: "run-retry-1",
				UserMessage: protocol.MessageDTO{
					ID: "u-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hello", Status: protocol.MessageStatusCompleted, CreatedAt: now,
				},
				AssistantMessage: protocol.MessageDTO{
					ID: "a-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "", Status: protocol.MessageStatusStreaming, CreatedAt: now,
				},
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-retry-1/stream":
			sseAttempts.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			b, _ := json.Marshal(protocol.SSEEnvelope{
				ID:    "1",
				Event: protocol.SSEEventDelta,
				RunID: "run-retry-1",
				Data:  protocol.SSEDeltaPayload{Text: "part"},
			})
			_, _ = fmt.Fprintf(w, "id: 1\nevent: delta\ndata: %s\n\n", b)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/messages":
			listMessagesCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMessagesResponse{
				Messages: []protocol.MessageDTO{
					{ID: "u-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hello", Status: protocol.MessageStatusCompleted, CreatedAt: now},
					{ID: "a-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "final converged answer", Status: protocol.MessageStatusCompleted, CreatedAt: now},
				},
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/memories":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMemoriesResponse{}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store, err := OpenLocalStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-audit-sse", secrets, srv.Client())
	app := NewAppState(store, client, secrets)
	defer app.Shutdown()
	app.SetRunStreamRetryDelaysForTest([]time.Duration{
		0,
		5 * time.Millisecond,
		5 * time.Millisecond,
		5 * time.Millisecond,
		5 * time.Millisecond,
	})
	app.SelectedBotID.Set("bot-1")

	if _, err := app.SendMessage(context.Background(), "bot-1", "hello", nil); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	var finalMsgs []protocol.MessageDTO
	for time.Now().Before(deadline) {
		app.RunOnUI(func() {
			finalMsgs = append([]protocol.MessageDTO(nil), app.Messages.Peek()...)
		})
		if len(finalMsgs) == 2 && finalMsgs[1].Content == "final converged answer" && finalMsgs[1].Status == protocol.MessageStatusCompleted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if got := sseAttempts.Load(); got != 5 {
		t.Fatalf("expected 5 SSE retry attempts, got %d", got)
	}
	if listMessagesCalls.Load() < 1 {
		t.Fatalf("expected fallback LoadBotConversation after non-terminal SSE exit")
	}
	if len(finalMsgs) != 2 || finalMsgs[1].Content != "final converged answer" {
		t.Fatalf("expected converged final message, got %+v", finalMsgs)
	}
}
