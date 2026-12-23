package chat

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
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

type delayedReleaseStateCache struct {
	*realtime.MemoryStateCache
	releaseDelay time.Duration
}

func (c *delayedReleaseStateCache) ReleaseBotRunLock(ctx context.Context, botID, runID string) error {
	if c.releaseDelay > 0 {
		time.Sleep(c.releaseDelay)
	}
	return c.MemoryStateCache.ReleaseBotRunLock(ctx, botID, runID)
}

func TestTerminalSSE_ReleasesSingleFlightBeforeEvent_ZeroBotBusy(t *testing.T) {
	var currentCase atomic.Value
	currentCase.Store("")
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		mode, _ := currentCase.Load().(string)
		switch mode {
		case "case-error":
			return llm.FakeStreamStep{Err: errors.New("simulated upstream failure")}
		case "case-stop-empty":
			return llm.FakeStreamStep{WaitOnCancel: true}
		case "case-stop-partial":
			return llm.FakeStreamStep{Chunks: []string{"partial-1 ", "partial-2 ", "partial-3 ", "partial-4 ", "partial-5 "}, ChunkDelay: 40 * time.Millisecond}
		default:
			return llm.FakeStreamStep{Chunks: []string{"ok"}, Usage: llm.TokenUsage{InputTokens: 10, OutputTokens: 5}}
		}
	}

	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := &delayedReleaseStateCache{
		MemoryStateCache: realtime.NewMemoryStateCache(),
		releaseDelay:     8 * time.Millisecond,
	}
	usageSvc := usage.NewService(st, 7.2)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.SetEmbedder(llm.NewFakeEmbedder(16))
	memSvc := memory.NewService(st, bus, router)
	asm := chatctx.NewAssembler(st, memSvc, router)
	svc := NewService(st, bus, cache, router, memSvc, usageSvc, asm)

	ctx := context.Background()
	mod, err := st.CreateModel(ctx, store.Model{
		ID:              "model-r2",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude Sonnet 4",
		SupportsTools:   true,
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsDefault:       true,
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	bot, err := st.CreateBot(ctx, store.Bot{
		ID:           "bot-r2",
		UserID:       "user-1",
		Name:         "Fairy",
		SystemPrompt: "You are Fairy.",
		ModelID:      &mod.ID,
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	cases := []struct {
		prompt    string
		wantEvent protocol.SSEEventType
		trigger   string
	}{
		{"case-done-1", protocol.SSEEventDone, ""},
		{"case-error", protocol.SSEEventError, ""},
		{"case-stop-empty", protocol.SSEEventStopped, "stop-immediate"},
		{"case-stop-partial", protocol.SSEEventStopped, "stop-after-delta"},
		{"case-done-2", protocol.SSEEventDone, ""},
		{"case-error", protocol.SSEEventError, ""},
		{"case-stop-empty", protocol.SSEEventStopped, "stop-immediate"},
		{"case-done-3", protocol.SSEEventDone, ""},
		{"case-stop-partial", protocol.SSEEventStopped, "stop-after-delta"},
		{"case-done-4", protocol.SSEEventDone, ""},
	}

	for i, tc := range cases {
		currentCase.Store(tc.prompt)
		// Send immediately at 0ms after previous terminal SSE event!
		resp, err := svc.SendMessage(ctx, "user-1", bot.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     tc.prompt,
		})
		if err != nil {
			t.Fatalf("round %d (%s): unexpected SendMessage error (expected 0 ERR_BOT_BUSY): %v", i, tc.prompt, err)
		}

		rs, err := svc.getRunForUser("user-1", resp.RunID)
		if err != nil {
			t.Fatalf("round %d: getRunForUser: %v", i, err)
		}
		history, ch, unsub, finished := rs.snapshotAndSubscribe(0)

		var gotTerminal protocol.SSEEventType
		for _, ev := range history {
			if ev.envelope.Event == protocol.SSEEventDone || ev.envelope.Event == protocol.SSEEventStopped || ev.envelope.Event == protocol.SSEEventError {
				gotTerminal = ev.envelope.Event
			}
		}

		if gotTerminal == "" && !finished {
			if tc.trigger == "stop-immediate" {
				go func(runID string) {
					time.Sleep(15 * time.Millisecond)
					_, _ = svc.StopRun(context.Background(), "user-1", runID)
				}(resp.RunID)
			}
			timeout := time.After(4 * time.Second)
			stopTriggered := false
			for gotTerminal == "" {
				select {
				case ev, ok := <-ch:
					if !ok {
						unsub()
						t.Fatalf("round %d (%s): SSE channel closed before terminal event", i, tc.prompt)
					}
					if tc.trigger == "stop-after-delta" && !stopTriggered && ev.envelope.Event == protocol.SSEEventDelta {
						stopTriggered = true
						go func(runID string) {
							_, _ = svc.StopRun(context.Background(), "user-1", runID)
						}(resp.RunID)
					}
					if ev.envelope.Event == protocol.SSEEventDone || ev.envelope.Event == protocol.SSEEventStopped || ev.envelope.Event == protocol.SSEEventError {
						gotTerminal = ev.envelope.Event
					}
				case <-timeout:
					unsub()
					t.Fatalf("round %d (%s): timed out waiting for terminal SSE event %s", i, tc.prompt, tc.wantEvent)
				}
			}
		}
		unsub()

		if gotTerminal != tc.wantEvent {
			t.Fatalf("round %d (%s): terminal event = %q, want %q", i, tc.prompt, gotTerminal, tc.wantEvent)
		}
	}
}

func TestCrossInstanceStopRun_ZeroCharReturnsEmptyCanceled(t *testing.T) {
	fp := llm.NewFakeProvider(llm.FakeStreamStep{WaitOnCancel: true})
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	usageSvc := usage.NewService(st, 7.2)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.SetEmbedder(llm.NewFakeEmbedder(16))
	memSvc := memory.NewService(st, bus, router)
	asm := chatctx.NewAssembler(st, memSvc, router)

	// Two stateless API replicas sharing store, bus, and cache.
	svcA := NewService(st, bus, cache, router, memSvc, usageSvc, asm)
	svcB := NewService(st, bus, cache, router, memSvc, usageSvc, asm)

	ctx := context.Background()
	mod, err := st.CreateModel(ctx, store.Model{
		ID:              "model-xinst",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude Sonnet 4",
		IsDefault:       true,
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	bot, err := st.CreateBot(ctx, store.Bot{
		ID:           "bot-xinst",
		UserID:       "user-1",
		Name:         "Fairy",
		SystemPrompt: "You are Fairy.",
		ModelID:      &mod.ID,
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	resp, err := svcA.SendMessage(ctx, "user-1", bot.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Hold on instance A",
	})
	if err != nil {
		t.Fatalf("svcA.SendMessage: %v", err)
	}
	// Give executeRun a moment to subscribe to RunCancelChannel and seed RunMeta.
	time.Sleep(30 * time.Millisecond)

	// Instance B does NOT own the run in memory -> uses cross-instance pub/sub + RunMeta polling!
	stopResp, err := svcB.StopRun(ctx, "user-1", resp.RunID)
	if err != nil {
		t.Fatalf("svcB.StopRun: %v", err)
	}
	if !stopResp.EmptyCanceled {
		t.Fatalf("expected cross-instance 0-char stop EmptyCanceled=true, got %+v", stopResp)
	}
	if stopResp.Status != protocol.MessageStatusStopped {
		t.Fatalf("expected cross-instance stop Status=stopped, got %+v", stopResp)
	}
}
