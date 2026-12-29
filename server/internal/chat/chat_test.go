package chat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/config"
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
	usageSvc := usage.NewService(st)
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

func sendMsgStep(id, content string, usage llm.TokenUsage) llm.FakeStreamStep {
	raw, _ := json.Marshal(map[string]any{"content": content})
	return llm.FakeStreamStep{
		ToolCalls: []llm.ToolCall{{
			ID:        id,
			Name:      agent.ToolNameSendMessage,
			Arguments: raw,
		}},
		Usage: usage,
	}
}

func lastMsgIsSendMessageResult(req llm.StreamRequest) bool {
	if len(req.Messages) == 0 {
		return false
	}
	last := req.Messages[len(req.Messages)-1]
	return last.Role == llm.RoleTool && last.ToolResult != nil && last.ToolResult.Name == agent.ToolNameSendMessage
}

func TestSingleFlightPerBotAndCrossBotConcurrency(t *testing.T) {
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if lastMsgIsSendMessageResult(req) {
			return llm.FakeStreamStep{}
		}
		if len(req.Messages) > 0 && strings.Contains(req.Messages[len(req.Messages)-1].Content, "Hold bot 1") {
			return llm.FakeStreamStep{WaitOnCancel: true}
		}
		return sendMsgStep("tc-bot2", "Bot 2 reply", llm.TokenUsage{InputTokens: 50, OutputTokens: 10})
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
	svc, st, _, _, bot1, _, mod := setupChatTest(t, fp)
	ctx := context.Background()
	// Exercise non-FC downgrade partial text stop path (V2.11 FC multi-bubble stop is tested in v211_e2e_test.go).
	mod.SupportsTools = false
	if _, err := st.UpdateModel(ctx, mod); err != nil {
		t.Fatalf("UpdateModel: %v", err)
	}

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
	turnMsgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
	if err != nil || len(turnMsgs) != 1 {
		t.Fatalf("ListTurnAssistantMessages: got %d err=%v", len(turnMsgs), err)
	}
	msg := turnMsgs[0]
	if msg.Status != protocol.MessageStatusStopped || msg.Content == "" {
		t.Fatalf("expected saved partial stopped message, got status=%s content=%q", msg.Status, msg.Content)
	}
	entries, _ := st.ListUsageEntries(ctx, store.UsageQueryFilter{})
	if len(entries) == 0 {
		t.Fatalf("expected partial usage billed into usage_ledger")
	}
}

func TestRetry_FailedAndZeroCharPreservesQuoteAndMemoryIdempotency(t *testing.T) {
	toolArgs, _ := json.Marshal(map[string]any{
		"scope":   "global",
		"content": "User loves black coffee",
	})
	turn3BlockReady := make(chan struct{}, 1)
	var turn2Calls atomic.Int32
	var turn3Blocked atomic.Bool

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if lastMsgIsSendMessageResult(req) {
			return llm.FakeStreamStep{}
		}
		last := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == "user" && req.Messages[i].Content != "" {
				last = req.Messages[i].Content
				break
			}
		}
		switch {
		case strings.Contains(last, "Will be canceled at 0 chars"):
			if !turn3Blocked.Swap(true) {
				select {
				case turn3BlockReady <- struct{}{}:
				default:
				}
				return llm.FakeStreamStep{WaitOnCancel: true}
			}
			return sendMsgStep("tc-t3", "Recovered after 0-char stop", llm.TokenUsage{InputTokens: 40, OutputTokens: 12})
		case strings.Contains(last, "Remember I love black coffee"):
			switch turn2Calls.Add(1) {
			case 1:
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{ID: "tc1", Name: "memory_upsert", Arguments: toolArgs}},
					Usage:     llm.TokenUsage{InputTokens: 60, OutputTokens: 15},
				}
			case 2:
				return llm.FakeStreamStep{Err: errors.New("simulated upstream timeout after tool call")}
			case 3:
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{ID: "tc2", Name: "memory_upsert", Arguments: toolArgs}},
					Usage:     llm.TokenUsage{InputTokens: 60, OutputTokens: 15},
				}
			default:
				return sendMsgStep("tc-t2", "Noted your coffee preference after retry", llm.TokenUsage{InputTokens: 80, OutputTokens: 20})
			}
		case strings.Contains(last, "Hello Fairy"):
			return sendMsgStep("tc-t1", "First answer", llm.TokenUsage{InputTokens: 50, OutputTokens: 10})
		default:
			return sendMsgStep("tc-fb", "fallback", llm.TokenUsage{InputTokens: 10, OutputTokens: 5})
		}
	}
	svc, st, memSvc, _, bot1, _, _ := setupChatTest(t, fp)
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

	// Turn 2 quoting Turn 1's assistant reply (fails after tool call)
	t1Assistants, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, r1.UserMessage.ID)
	if err != nil || len(t1Assistants) != 1 {
		t.Fatalf("ListTurnAssistantMessages t1: got %d err=%v", len(t1Assistants), err)
	}
	qID := t1Assistants[0].ID
	r2, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID:      uuid.NewString(),
		Content:          "Remember I love black coffee",
		ReplyToMessageID: &qID,
	})
	if err != nil {
		t.Fatalf("SendMessage t2: %v", err)
	}
	waitRunDone(t, svc, r2.RunID)

	// Trying to retry older Turn 1 user message MUST fail with ERR_VALIDATION
	_, err = svc.RetryMessage(ctx, "user-1", bot1.ID, r1.UserMessage.ID)
	var httpErr *httpx.AppError
	if !errors.As(err, &httpErr) || httpErr.Code != protocol.ErrValidation {
		t.Fatalf("expected ERR_VALIDATION for non-latest user msg retry, got %v", err)
	}

	// Retrying failed Turn 2 MUST succeed, reuse user msg, supersede failed assistant msg,
	// preserve quote anchor, and keep memory idempotent (1 item, not 2!)
	retried, err := svc.RetryMessage(ctx, "user-1", bot1.ID, r2.UserMessage.ID)
	if err != nil {
		t.Fatalf("RetryMessage t2: %v", err)
	}
	if retried.UserMessage.ID != r2.UserMessage.ID {
		t.Fatalf("expected retry to reuse user msg %s, got %s", r2.UserMessage.ID, retried.UserMessage.ID)
	}
	waitRunDone(t, svc, retried.RunID)

	list, err := svc.ListMessages(ctx, "user-1", bot1.ID, nil, nil, nil, 50)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	// Superseded failed r2 assistant message is excluded -> 4 messages remain (u1, a1, u2, a2_retry)
	if len(list.Messages) != 4 {
		t.Fatalf("expected 4 visible messages after retry, got %d", len(list.Messages))
	}
	last := list.Messages[3]
	if last.Content != "Noted your coffee preference after retry" {
		t.Fatalf("expected retried content, got %q", last.Content)
	}
	if last.RecallMeta == nil || !last.RecallMeta.QuotePairAdded {
		t.Fatalf("expected retried message to preserve quote anchor RecallMeta, got %+v", last.RecallMeta)
	}

	mems, err := memSvc.ListMemories(ctx, "user-1", protocol.MemoryScopeGlobal, nil, nil)
	if err != nil {
		t.Fatalf("ListMemories: %v", err)
	}
	if len(mems.Memories) != 1 {
		t.Fatalf("expected retry memory idempotency (1 memory, not duplicate), got %d", len(mems.Memories))
	}

	// Retrying Turn 2 again now that it completed MUST fail with ERR_VALIDATION
	_, err = svc.RetryMessage(ctx, "user-1", bot1.ID, r2.UserMessage.ID)
	if !errors.As(err, &httpErr) || httpErr.Code != protocol.ErrValidation {
		t.Fatalf("expected ERR_VALIDATION when retrying completed message, got %v", err)
	}

	// Turn 3: 0-char stop followed by RetryMessage recovers cleanly in place
	r3, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Will be canceled at 0 chars",
	})
	if err != nil {
		t.Fatalf("SendMessage t3: %v", err)
	}
	select {
	case <-turn3BlockReady:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for turn 3 stream start")
	}
	stop3, err := svc.StopRun(ctx, "user-1", r3.RunID)
	if err != nil || !stop3.EmptyCanceled {
		t.Fatalf("expected 0-char stop EmptyCanceled=true, got resp=%+v err=%v", stop3, err)
	}
	retry3, err := svc.RetryMessage(ctx, "user-1", bot1.ID, r3.UserMessage.ID)
	if err != nil {
		t.Fatalf("RetryMessage after 0-char stop: %v", err)
	}
	if retry3.UserMessage.ID != r3.UserMessage.ID {
		t.Fatalf("expected 0-char retry to reuse user msg %s, got %s", r3.UserMessage.ID, retry3.UserMessage.ID)
	}
	waitRunDone(t, svc, retry3.RunID)

	list3, err := svc.ListMessages(ctx, "user-1", bot1.ID, nil, nil, nil, 50)
	if err != nil {
		t.Fatalf("ListMessages after t3 retry: %v", err)
	}
	if len(list3.Messages) != 6 || list3.Messages[5].Content != "Recovered after 0-char stop" {
		t.Fatalf("expected 6 messages ending with recovered reply, got %d last=%+v", len(list3.Messages), list3.Messages[len(list3.Messages)-1])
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
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		mode, _ := currentCase.Load().(string)
		switch mode {
		case "case-error":
			return llm.FakeStreamStep{Err: errors.New("simulated upstream failure")}
		case "case-stop-empty":
			return llm.FakeStreamStep{WaitOnCancel: true}
		case "case-stop-partial":
			if lastMsgIsSendMessageResult(req) {
				return llm.FakeStreamStep{WaitOnCancel: true}
			}
			return sendMsgStep("tc-partial", "partial-1", llm.TokenUsage{InputTokens: 10, OutputTokens: 5})
		default:
			if lastMsgIsSendMessageResult(req) {
				return llm.FakeStreamStep{}
			}
			return sendMsgStep("tc-ok", "ok", llm.TokenUsage{InputTokens: 10, OutputTokens: 5})
		}
	}

	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := &delayedReleaseStateCache{
		MemoryStateCache: realtime.NewMemoryStateCache(),
		releaseDelay:     8 * time.Millisecond,
	}
	usageSvc := usage.NewService(st)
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
					if tc.trigger == "stop-after-delta" && !stopTriggered && (ev.envelope.Event == protocol.SSEEventDelta || ev.envelope.Event == protocol.SSEEventMessageBubble) {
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
	usageSvc := usage.NewService(st)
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

func TestChat_AlwaysUsesPlatformDefaultModel_AndAlwaysSchedulesAutoMemory(t *testing.T) {
	var seenModels []string
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if lastMsgIsSendMessageResult(req) {
			return llm.FakeStreamStep{}
		}
		seenModels = append(seenModels, req.Model.ProviderModelID)
		return sendMsgStep("tc-model", "Reply from "+req.Model.ProviderModelID, llm.TokenUsage{InputTokens: 20, OutputTokens: 10})
	}

	svc, st, _, _, _, _, modelA := setupChatTest(t, fp)
	ctx := context.Background()

	// Create Model B (initially non-default).
	modelB, err := st.CreateModel(ctx, store.Model{
		ID:              "model-2",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-5-default",
		DisplayName:     "GPT-5 Default",
		SupportsTools:   true,
		ContextWindow:   128000,
		MaxOutputTokens: 4096,
		IsDefault:       false,
		IsEnabled:       false,
	})
	if err != nil {
		t.Fatalf("CreateModel B: %v", err)
	}

	// Seed a legacy bot pointing to Model A with AutoMemoryEnabled=false.
	legacyBot, err := st.CreateBot(ctx, store.Bot{
		ID:                "bot-legacy-model",
		UserID:            "user-1",
		Name:              "Legacy",
		Avatar:            "🤖",
		AvatarColor:       "",
		SystemPrompt:      "LEGACY_SHOULD_BE_IGNORED",
		ModelID:           &modelA.ID,
		AutoMemoryEnabled: false,
	})
	if err != nil {
		t.Fatalf("CreateBot legacy: %v", err)
	}

	// Turn 1 uses current platform default (Model A) AND schedules memory_extract despite AutoMemoryEnabled=false.
	r1, err := svc.SendMessage(ctx, "user-1", legacyBot.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "First turn on model A",
	})
	if err != nil {
		t.Fatalf("SendMessage 1: %v", err)
	}
	waitRunDone(t, svc, r1.RunID)

	jobs, err := st.ListJobs(ctx, store.JobStatusPending)
	if err != nil {
		t.Fatalf("ListJobs: %v", err)
	}
	foundExtract := false
	for _, j := range jobs {
		if j.Kind == store.JobKindMemoryExtract && j.DedupeKey == "memory_extract:user-1:"+legacyBot.ID {
			foundExtract = true
		}
	}
	if !foundExtract {
		t.Fatalf("expected memory_extract job scheduled even when legacy bot AutoMemoryEnabled=false, jobs=%+v", jobs)
	}

	// Admin atomically activates Model B as the sole active platform chat model (PRD v1.7).
	if _, err := st.ActivateModel(ctx, modelB.ID); err != nil {
		t.Fatalf("ActivateModel B: %v", err)
	}

	// Turn 2 on the SAME legacy bot (still storing ModelID=&modelA.ID) MUST immediately use Model B!
	r2, err := svc.SendMessage(ctx, "user-1", legacyBot.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Second turn after admin switched default model",
	})
	if err != nil {
		t.Fatalf("SendMessage 2: %v", err)
	}
	waitRunDone(t, svc, r2.RunID)

	if len(seenModels) != 2 || seenModels[0] != "claude-sonnet-4" || seenModels[1] != "gpt-5-default" {
		t.Fatalf("expected models [claude-sonnet-4, gpt-5-default], got %v", seenModels)
	}

	// Disabling platform default model MUST fail SendMessage with ERR_MODEL_DISABLED.
	modelB.IsEnabled = false
	if _, err := st.UpdateModel(ctx, modelB); err != nil {
		t.Fatalf("disable model B: %v", err)
	}
	_, err = svc.SendMessage(ctx, "user-1", legacyBot.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Should fail with no enabled default model",
	})
	var appErr *httpx.AppError
	if !errors.As(err, &appErr) || appErr.Code != protocol.ErrModelDisabled {
		t.Fatalf("expected ERR_MODEL_DISABLED when no default chat model is enabled, got %v", err)
	}
}

type failingAttachmentLookupStore struct {
	*store.MemoryStore
	failLookup atomic.Bool
}

func (s *failingAttachmentLookupStore) ListAttachmentsByMessageIDs(ctx context.Context, userID string, messageIDs []string) (map[string][]store.Attachment, error) {
	if s.failLookup.Load() {
		return nil, errors.New("simulated attachment lookup failure")
	}
	return s.MemoryStore.ListAttachmentsByMessageIDs(ctx, userID, messageIDs)
}

func TestRetryMessage_ReturnsErrorWhenAttachmentLookupFails(t *testing.T) {
	fp := llm.NewFakeProvider(llm.FakeStreamStep{Err: errors.New("initial failure")})
	st := &failingAttachmentLookupStore{MemoryStore: store.NewMemoryStore()}
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.SetEmbedder(llm.NewFakeEmbedder(16))
	memSvc := memory.NewService(st, bus, router)
	asm := chatctx.NewAssembler(st, memSvc, router)
	svc := NewService(st, bus, cache, router, memSvc, usageSvc, asm)

	ctx := context.Background()
	mod, err := st.CreateModel(ctx, store.Model{
		ID:              "m-retry-err",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude Sonnet 4",
		SupportsVision:  false,
		IsDefault:       true,
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	bot, err := st.CreateBot(ctx, store.Bot{
		ID:      "bot-retry-err",
		UserID:  "user-1",
		Name:    "Fairy",
		ModelID: &mod.ID,
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	resp, err := svc.SendMessage(ctx, "user-1", bot.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Trigger initial failure",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitRunDone(t, svc, resp.RunID)

	beforeCalls := len(fp.CapturedRequests())
	st.failLookup.Store(true)
	if _, err := svc.RetryMessage(ctx, "user-1", bot.ID, resp.UserMessage.ID); err == nil || !strings.Contains(err.Error(), "simulated attachment lookup failure") {
		t.Fatalf("expected RetryMessage to fail fast on attachment lookup error, got %v", err)
	}
	if afterCalls := len(fp.CapturedRequests()); afterCalls != beforeCalls {
		t.Fatalf("expected RetryMessage NOT to launch LLM run when attachment lookup fails, before=%d after=%d", beforeCalls, afterCalls)
	}
}

type interceptExecutingBus struct {
	*realtime.MemoryBus
	onExecuting func()
	fired       atomic.Bool
}

func (b *interceptExecutingBus) Publish(ctx context.Context, channel string, payload []byte) error {
	err := b.MemoryBus.Publish(ctx, channel, payload)
	if b.onExecuting != nil && strings.Contains(string(payload), `"status":"executing"`) && b.fired.CompareAndSwap(false, true) {
		b.onExecuting()
	}
	return err
}

type spyClientApprovedExec struct {
	calls atomic.Int32
}

func (s *spyClientApprovedExec) ExecuteApprovedClientTool(
	_ context.Context,
	_ store.ToolApproval,
	_ json.RawMessage,
	_ func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	s.calls.Add(1)
	return agent.ToolExecutionResult{Content: "should not run"}, nil
}

func TestP2_3_StopToolApprovalDuringExecutingBroadcastSkipsWSDispatch(t *testing.T) {
	fp := llm.NewFakeProvider()
	st := store.NewMemoryStore()
	memBus := realtime.NewMemoryBus()
	bus := &interceptExecutingBus{MemoryBus: memBus}
	cache := realtime.NewMemoryStateCache()
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.SetEmbedder(llm.NewFakeEmbedder(16))
	memSvc := memory.NewService(st, bus, router)
	asm := chatctx.NewAssembler(st, memSvc, router)
	svc := NewService(st, bus, cache, router, memSvc, usageSvc, asm)
	secretKey := "0123456789abcdef0123456789abcdef"
	svc.SetSecretKey(secretKey)
	spyExec := &spyClientApprovedExec{}
	svc.SetClientApprovedToolExecutor(spyExec)

	ctx := context.Background()
	bot, err := st.CreateBot(ctx, store.Bot{
		ID:     "bot-stop-race",
		UserID: "user-1",
		Name:   "Fairy",
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	msg, err := st.CreateMessage(ctx, store.Message{
		ID:     "msg-stop-race",
		BotID:  bot.ID,
		Role:   protocol.MessageRoleAssistant,
		Status: protocol.MessageStatusAwaitingApproval,
	})
	if err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	encArgs, err := config.EncryptSecret(secretKey, `{"command":"sleep 30"}`)
	if err != nil {
		t.Fatalf("EncryptSecret: %v", err)
	}
	now := time.Now().UTC()
	appr, err := st.CreateToolApproval(ctx, store.ToolApproval{
		ID:               "appr-stop-race",
		UserID:           "user-1",
		BotID:            bot.ID,
		MessageID:        msg.ID,
		ToolCallID:       "call-stop-race",
		OperationID:      "op-stop-race",
		SourceKey:        "client:local",
		ToolName:         "shell_exec",
		HumanTitle:       "执行本机命令",
		RiskLevel:        protocol.ToolApprovalRiskDestructive,
		ExecutionTarget:  "client",
		ClientInstanceID: "inst-stop-race",
		ArgumentsEnc:     encArgs,
		Status:           protocol.ToolApprovalPending,
		ExpiresAt:        now.Add(15 * time.Minute),
		CreatedAt:        now,
		UpdatedAt:        now,
	})
	if err != nil {
		t.Fatalf("CreateToolApproval: %v", err)
	}

	var stopErr error
	bus.onExecuting = func() {
		_, stopErr = svc.StopToolApproval(context.Background(), "user-1", appr.ID)
	}

	dec, err := svc.ApproveToolApprovalWithOptions(ctx, "user-1", "", appr.ID, ApproveOptions{})
	if err != nil {
		t.Fatalf("ApproveToolApprovalWithOptions: %v", err)
	}
	if stopErr != nil {
		t.Fatalf("StopToolApproval during executing broadcast failed: %v", stopErr)
	}
	if dec.Approval.Status != protocol.ToolApprovalStopped {
		t.Fatalf("P2-3: expected stopped terminal status, got %q", dec.Approval.Status)
	}
	if got := spyExec.calls.Load(); got != 0 {
		t.Fatalf("P2-3: expected 0 ExecuteApprovedClientTool dispatches when stopped right after executing broadcast, got %d", got)
	}
}
