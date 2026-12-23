package chat

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func setupChatTest(t *testing.T, fp *llm.FakeProvider) (*Service, *store.MemoryStore, *memory.Service, *usage.Service, store.Bot, store.Bot, store.Model) {
	t.Helper()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	usageSvc := usage.NewService(st, 7.2)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	router.SetEmbedder(llm.NewFakeEmbedder(16))
	memSvc := memory.NewService(st, bus, router)
	asm := chatctx.NewAssembler(st, memSvc, router)
	svc := NewService(st, bus, cache, router, memSvc, usageSvc, asm)

	ctx := context.Background()
	mod, err := st.CreateModel(ctx, store.Model{
		ID:                    "model-1",
		Provider:              protocol.ProviderAnthropic,
		ProviderModelID:       "claude-sonnet-4",
		DisplayName:           "Claude Sonnet 4",
		SupportsTools:         true,
		SupportsCaching:       true,
		ContextWindow:         200000,
		MaxOutputTokens:       4096,
		PriceInputMicros:      3000000,
		PriceCacheWriteMicros: 3750000,
		PriceCacheReadMicros:  300000,
		PriceOutputMicros:     15000000,
		IsDefault:             true,
		IsEnabled:             true,
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	bot1, err := st.CreateBot(ctx, store.Bot{
		ID:                "bot-1",
		UserID:            "user-1",
		Name:              "Fairy",
		SystemPrompt:      "You are Fairy.",
		ModelID:           &mod.ID,
		AutoMemoryEnabled: true,
	})
	if err != nil {
		t.Fatalf("CreateBot 1: %v", err)
	}
	bot2, err := st.CreateBot(ctx, store.Bot{
		ID:                "bot-2",
		UserID:            "user-1",
		Name:              "Coder",
		SystemPrompt:      "You are Coder.",
		ModelID:           &mod.ID,
		AutoMemoryEnabled: true,
	})
	if err != nil {
		t.Fatalf("CreateBot 2: %v", err)
	}
	return svc, st, memSvc, usageSvc, bot1, bot2, mod
}

func waitRunDone(t *testing.T, svc *Service, runID string) {
	t.Helper()
	rs, err := svc.getRunForUser("user-1", runID)
	if err != nil {
		t.Fatalf("getRunForUser: %v", err)
	}
	select {
	case <-rs.doneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for run %s", runID)
	}
}

func TestSingleFlightPerBotAndCrossBotConcurrency(t *testing.T) {
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if len(req.Messages) > 0 && req.Messages[len(req.Messages)-1].Content == "Hold bot 1" {
			return llm.FakeStreamStep{WaitOnCancel: true}
		}
		return llm.FakeStreamStep{Chunks: []string{"Bot 2 reply"}, Usage: llm.TokenUsage{InputTokens: 50, OutputTokens: 10}}
	}
	svc, _, _, _, bot1, bot2, _ := setupChatTest(t, fp)
	ctx := context.Background()

	// Start blocking run on bot1
	resp1, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Hold bot 1",
	})
	if err != nil {
		t.Fatalf("SendMessage bot1: %v", err)
	}

	// Second message to same bot1 MUST fail with 409 ERR_BOT_BUSY
	_, err = svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Concurrent on bot 1",
	})
	var httpErr *httpx.AppError
	if !errors.As(err, &httpErr) || httpErr.Code != protocol.ErrBotBusy {
		t.Fatalf("expected ERR_BOT_BUSY for same bot, got %v", err)
	}

	// Message to different bot2 MUST succeed concurrently!
	resp2, err := svc.SendMessage(ctx, "user-1", bot2.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Hello bot 2",
	})
	if err != nil {
		t.Fatalf("SendMessage bot2 concurrently: %v", err)
	}
	waitRunDone(t, svc, resp2.RunID)

	// Stop bot1 (0 chars generated -> EmptyCanceled=true, no empty AI bubble!)
	stopResp, err := svc.StopRun(ctx, "user-1", resp1.RunID)
	if err != nil {
		t.Fatalf("StopRun bot1: %v", err)
	}
	if !stopResp.EmptyCanceled || stopResp.Status != protocol.MessageStatusStopped {
		t.Fatalf("expected EmptyCanceled=true, got %+v", stopResp)
	}

	// Verify bot1 history has user message ONLY (no empty assistant bubble)
	list, err := svc.ListMessages(ctx, "user-1", bot1.ID, nil, nil, nil, 50)
	if err != nil {
		t.Fatalf("ListMessages bot1: %v", err)
	}
	if len(list.Messages) != 1 || list.Messages[0].Role != protocol.MessageRoleUser {
		t.Fatalf("expected only user message after 0-char cancel, got %+v", list.Messages)
	}
}

func TestStopPartialOutput_SavesStoppedAndBills(t *testing.T) {
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks:     []string{"Part one ", "Part two ", "Part three"},
		ChunkDelay: 40 * time.Millisecond,
	})
	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	ctx := context.Background()

	resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Write a long essay",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	// Wait until first delta arrives
	time.Sleep(60 * time.Millisecond)
	stopResp, err := svc.StopRun(ctx, "user-1", resp.RunID)
	if err != nil {
		t.Fatalf("StopRun: %v", err)
	}
	if stopResp.EmptyCanceled {
		t.Fatalf("expected partial stop EmptyCanceled=false, got %+v", stopResp)
	}
	msg, err := st.GetMessageByID(ctx, "user-1", bot1.ID, resp.AssistantMessage.ID)
	if err != nil {
		t.Fatalf("GetMessageByID: %v", err)
	}
	if msg.Status != protocol.MessageStatusStopped || msg.Content == "" {
		t.Fatalf("expected saved partial stopped message, got status=%s content=%q", msg.Status, msg.Content)
	}
	entries, _ := st.ListUsageEntries(ctx, store.UsageQueryFilter{})
	if len(entries) == 0 {
		t.Fatalf("expected partial usage billed into usage_ledger")
	}
}

func TestRegenerate_LatestOnlyPreservesQuoteAndMemoryIdempotency(t *testing.T) {
	toolArgs, _ := json.Marshal(map[string]any{
		"scope":   "global",
		"content": "User loves black coffee",
	})
	fp := llm.NewFakeProvider(
		// Turn 1: initial answer
		llm.FakeStreamStep{Chunks: []string{"First answer"}, Usage: llm.TokenUsage{InputTokens: 50, OutputTokens: 10}},
		// Turn 2 (with quote): calls memory_upsert tool then replies
		llm.FakeStreamStep{
			ToolCalls: []llm.ToolCall{{ID: "tc1", Name: "memory_upsert", Arguments: toolArgs}},
			Usage:     llm.TokenUsage{InputTokens: 60, OutputTokens: 15},
		},
		llm.FakeStreamStep{Chunks: []string{"Noted your coffee preference v1"}, Usage: llm.TokenUsage{InputTokens: 80, OutputTokens: 20}},
		// Regenerate of Turn 2: calls memory_upsert tool AGAIN with same fact, then replies v2
		llm.FakeStreamStep{
			ToolCalls: []llm.ToolCall{{ID: "tc2", Name: "memory_upsert", Arguments: toolArgs}},
			Usage:     llm.TokenUsage{InputTokens: 60, OutputTokens: 15},
		},
		llm.FakeStreamStep{Chunks: []string{"Noted your coffee preference v2"}, Usage: llm.TokenUsage{InputTokens: 80, OutputTokens: 20}},
	)
	svc, _, memSvc, _, bot1, _, _ := setupChatTest(t, fp)
	ctx := context.Background()

	// Turn 1
	r1, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Hello Fairy",
	})
	if err != nil {
		t.Fatalf("SendMessage t1: %v", err)
	}
	waitRunDone(t, svc, r1.RunID)

	// Turn 2 quoting Turn 1's assistant reply
	qID := r1.AssistantMessage.ID
	r2, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID:      uuid.NewString(),
		Content:          "Remember I love black coffee",
		ReplyToMessageID: &qID,
	})
	if err != nil {
		t.Fatalf("SendMessage t2: %v", err)
	}
	waitRunDone(t, svc, r2.RunID)

	// Trying to regenerate older Turn 1 MUST fail with ERR_REGENERATE_NOT_LATEST
	_, err = svc.RegenerateMessage(ctx, "user-1", bot1.ID, r1.AssistantMessage.ID)
	var httpErr *httpx.AppError
	if !errors.As(err, &httpErr) || httpErr.Code != protocol.ErrRegenerateNotLatest {
		t.Fatalf("expected ERR_REGENERATE_NOT_LATEST for non-latest msg, got %v", err)
	}

	// Regenerating latest Turn 2 MUST succeed, supersede old msg, preserve quote anchor, and keep memory idempotent (1 item, not 2!)
	regen, err := svc.RegenerateMessage(ctx, "user-1", bot1.ID, r2.AssistantMessage.ID)
	if err != nil {
		t.Fatalf("RegenerateMessage: %v", err)
	}
	waitRunDone(t, svc, regen.RunID)

	list, err := svc.ListMessages(ctx, "user-1", bot1.ID, nil, nil, nil, 50)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	// Superseded r2 assistant message is excluded -> 4 messages remain (u1, a1, u2, a2_regen)
	if len(list.Messages) != 4 {
		t.Fatalf("expected 4 visible messages after regenerate, got %d", len(list.Messages))
	}
	last := list.Messages[3]
	if last.Content != "Noted your coffee preference v2" {
		t.Fatalf("expected regenerated content v2, got %q", last.Content)
	}
	if last.RecallMeta == nil || !last.RecallMeta.QuotePairAdded {
		t.Fatalf("expected regenerated message to preserve quote anchor RecallMeta, got %+v", last.RecallMeta)
	}

	mems, err := memSvc.ListMemories(ctx, "user-1", protocol.MemoryScopeGlobal, nil, nil)
	if err != nil {
		t.Fatalf("ListMemories: %v", err)
	}
	if len(mems.Memories) != 1 {
		t.Fatalf("expected regenerate memory idempotency (1 memory, not duplicate), got %d", len(mems.Memories))
	}
}
