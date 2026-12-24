package agent

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type stubToolProvider struct {
	called atomic.Int32
}

func (s *stubToolProvider) Name() string { return "stub_memory" }

func (s *stubToolProvider) Definitions(_ context.Context, _ ExecutionContext) []llm.ToolDefinition {
	return []llm.ToolDefinition{{
		Name:        "memory_upsert",
		Description: "store memory",
		InputSchema: map[string]any{"type": "object"},
	}}
}

func (s *stubToolProvider) Execute(_ context.Context, _ ExecutionContext, call llm.ToolCall) (ToolExecutionResult, error) {
	s.called.Add(1)
	return ToolExecutionResult{
		Content: `{"ok":true}`,
		Summary: "已记住 1 条偏好",
		MemoryEvents: []protocol.MemoryEventDTO{{
			Action:     protocol.MemoryActionCreate,
			Scope:      protocol.MemoryScopeGlobal,
			RevisionID: "rev-1",
			Summary:    "已记住 1 条偏好",
			CanRevert:  true,
		}},
	}, nil
}

func TestTurnExecutor_ToolLoopAndUsageHook(t *testing.T) {
	fakeLLM := llm.NewFakeProvider(
		llm.FakeStreamStep{
			ToolCalls: []llm.ToolCall{{
				ID:        "c1",
				Name:      "memory_upsert",
				Arguments: json.RawMessage(`{"scope":"global","content":"likes dark mode"}`),
			}},
			Usage: llm.TokenUsage{InputTokens: 200, CacheReadTokens: 800, OutputTokens: 30},
		},
		llm.FakeStreamStep{
			Chunks: []string{"Got it, ", "saved your preference!"},
			Usage:  llm.TokenUsage{InputTokens: 250, CacheReadTokens: 800, OutputTokens: 20},
		},
	)

	toolProv := &stubToolProvider{}
	var usageCalls atomic.Int32
	exec := NewTurnExecutor(fakeLLM, NewToolRegistry(toolProv), func(_ context.Context, _ ExecutionContext, u llm.TokenUsage) (int64, error) {
		usageCalls.Add(1)
		return u.InputTokens + u.OutputTokens, nil
	})

	var eventTypes []protocol.SSEEventType
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx: ExecutionContext{
			UserID: "u1",
			BotID:  "b1",
			RunID:  "r1",
			Model:  store.Model{ID: "m1", Provider: protocol.ProviderAnthropic, DisplayName: "Fake", SupportsTools: true},
		},
		SystemPrefix: "stable prefix",
		Messages:     []llm.ChatMessage{{Role: llm.RoleUser, Content: "Remember I like dark mode"}},
		OnEvent: func(evt AgentEvent) {
			eventTypes = append(eventTypes, evt.Type)
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Status != protocol.MessageStatusCompleted || res.Content != "Got it, saved your preference!" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Steps != 2 || toolProv.called.Load() != 1 || usageCalls.Load() != 2 {
		t.Fatalf("steps=%d toolCalls=%d usageCalls=%d", res.Steps, toolProv.called.Load(), usageCalls.Load())
	}
	if len(res.MemoryEvents) != 1 || res.MemoryEvents[0].RevisionID != "rev-1" {
		t.Fatalf("expected 1 memory event, got %+v", res.MemoryEvents)
	}
	if len(eventTypes) == 0 {
		t.Fatal("expected emitted agent events")
	}
}

func TestTurnExecutor_CancelZeroCharsAndPartialChars(t *testing.T) {
	// 1. Cancel before 1st char -> EmptyCanceled = true
	zeroLLM := llm.NewFakeProvider(llm.FakeStreamStep{WaitOnCancel: true})
	execZero := NewTurnExecutor(zeroLLM, nil, nil)
	ctx1, cancel1 := context.WithCancel(context.Background())
	go func() {
		time.Sleep(25 * time.Millisecond)
		cancel1()
	}()
	res1, err := execZero.Execute(ctx1, TurnRequest{
		ExecCtx:  ExecutionContext{Model: store.Model{ID: "m1", Provider: protocol.ProviderAnthropic}},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("zero cancel err: %v", err)
	}
	if res1.Status != protocol.MessageStatusStopped || !res1.EmptyCanceled {
		t.Fatalf("expected stopped+EmptyCanceled, got %+v", res1)
	}

	// 2. Cancel after partial output -> EmptyCanceled = false, partial usage recorded
	partialLLM := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks:     []string{"Part 1 ", "Part 2 ", "Part 3"},
		ChunkDelay: 40 * time.Millisecond,
	})
	var billed atomic.Int32
	execPartial := NewTurnExecutor(partialLLM, nil, func(_ context.Context, _ ExecutionContext, _ llm.TokenUsage) (int64, error) {
		billed.Add(1)
		return 100, nil
	})
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() {
		time.Sleep(65 * time.Millisecond)
		cancel2()
	}()
	res2, err := execPartial.Execute(ctx2, TurnRequest{
		ExecCtx:  ExecutionContext{Model: store.Model{ID: "m1", Provider: protocol.ProviderAnthropic}},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "write a long story"}},
	})
	if err != nil {
		t.Fatalf("partial cancel err: %v", err)
	}
	if res2.Status != protocol.MessageStatusStopped || res2.EmptyCanceled || res2.Content == "" {
		t.Fatalf("expected non-empty stopped result, got %+v", res2)
	}
	if billed.Load() != 1 {
		t.Fatalf("expected partial usage hook to be billed once, got %d", billed.Load())
	}
}

func TestTurnExecutor_CanceledStreamEstimatesInputTokensIncludingHistory(t *testing.T) {
	partialLLM := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks:     []string{"Partial ", "output ", "still streaming"},
		ChunkDelay: 40 * time.Millisecond,
	})
	var capturedUsage llm.TokenUsage
	var billed atomic.Int32
	exec := NewTurnExecutor(partialLLM, nil, func(_ context.Context, _ ExecutionContext, u llm.TokenUsage) (int64, error) {
		capturedUsage = u
		billed.Add(1)
		return u.InputTokens + u.OutputTokens, nil
	})

	sysPrefix := "short system prefix"
	historyContent := "This is a substantial historical user message with plenty of context tokens about PostgreSQL HNSW vector indexes and distributed transaction isolation semantics. " +
		"Repeating additional technical details so history tokens clearly dominate the short system prefix."
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(65 * time.Millisecond)
		cancel()
	}()

	res, err := exec.Execute(ctx, TurnRequest{
		ExecCtx:      ExecutionContext{Model: store.Model{ID: "m1", Provider: protocol.ProviderAnthropic}},
		SystemPrefix: sysPrefix,
		Messages: []llm.ChatMessage{
			{Role: llm.RoleUser, Content: historyContent},
			{Role: llm.RoleAssistant, Content: historyContent},
			{Role: llm.RoleUser, Content: "Summarize everything above."},
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Status != protocol.MessageStatusStopped || res.EmptyCanceled {
		t.Fatalf("expected non-empty stopped result, got %+v", res)
	}
	if billed.Load() != 1 {
		t.Fatalf("expected usage hook called once, got %d", billed.Load())
	}
	sysOnlyTokens := int64(store.EstimateTokens(sysPrefix))
	if capturedUsage.InputTokens <= sysOnlyTokens*3 {
		t.Fatalf("expected canceled stream InputTokens (%d) to include conversation history, not just SystemPrefix (%d)", capturedUsage.InputTokens, sysOnlyTokens)
	}
	if capturedUsage.OutputTokens <= 0 {
		t.Fatalf("expected positive OutputTokens for partial output, got %d", capturedUsage.OutputTokens)
	}
}

type approvalTestProvider struct {
	name       string
	defs       []llm.ToolDefinition
	writeTools map[string]bool
	sleepDur   time.Duration
	execOrder  []string
}

func (p *approvalTestProvider) Name() string { return p.name }

func (p *approvalTestProvider) Definitions(_ context.Context, _ ExecutionContext) []llm.ToolDefinition {
	return p.defs
}

func (p *approvalTestProvider) InspectTool(_ context.Context, _ ExecutionContext, call llm.ToolCall) ToolCallInspection {
	for _, d := range p.defs {
		if d.Name == call.Name {
			reqApp := p.writeTools[call.Name]
			return ToolCallInspection{
				Found:            true,
				SourceKey:        "oauth:google_calendar",
				ServiceLabel:     "Google 日历",
				DisplayStatus:    "正在查看 Google 日历…",
				RequiresApproval: reqApp,
				RiskLevel:        protocol.ToolApprovalRiskWrite,
				HumanTitle:       "在 Google 日历创建日程",
				HumanFields:      []protocol.ToolApprovalFieldDTO{{Label: "主题", Value: "会议"}},
			}
		}
	}
	return ToolCallInspection{}
}

func (p *approvalTestProvider) Execute(ctx context.Context, _ ExecutionContext, call llm.ToolCall) (ToolExecutionResult, error) {
	if p.sleepDur > 0 {
		select {
		case <-time.After(p.sleepDur):
		case <-ctx.Done():
			return ToolExecutionResult{Content: ctx.Err().Error(), IsError: true}, ctx.Err()
		}
	}
	p.execOrder = append(p.execOrder, call.Name)
	return ToolExecutionResult{Content: `{"ok":true}`, Summary: "done " + call.Name}, nil
}

func TestToolRegistry_DeterministicOrdering(t *testing.T) {
	memProv := &approvalTestProvider{
		name: "internal_memory",
		defs: []llm.ToolDefinition{
			{Name: "memory_upsert"},
			{Name: "memory_forget"},
		},
	}
	extProv := &approvalTestProvider{
		name: "external_connectors",
		defs: []llm.ToolDefinition{
			{Name: "google_calendar_list_events"},
			{Name: "gmail_search_messages"},
		},
	}
	reg := NewToolRegistry(memProv, extProv)
	defs := reg.Definitions(context.Background(), ExecutionContext{})
	if len(defs) != 4 {
		t.Fatalf("expected 4 tools, got %d", len(defs))
	}
	// Built-in memory tools sorted alphabetically first; external tools preserve deterministic order from provider.
	want := []string{"memory_forget", "memory_upsert", "google_calendar_list_events", "gmail_search_messages"}
	for i, w := range want {
		if defs[i].Name != w {
			t.Fatalf("defs[%d] = %q, want %q", i, defs[i].Name, w)
		}
	}
}

func TestTurnExecutor_WriteToolPauseAndStatelessResume(t *testing.T) {
	prov := &approvalTestProvider{
		name: "external_connectors",
		defs: []llm.ToolDefinition{
			{Name: "google_calendar_list_events"},
			{Name: "google_calendar_create_event"},
		},
		writeTools: map[string]bool{"google_calendar_create_event": true},
	}

	// Step 1 calls a read tool + a write tool in the same turn.
	fake1 := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{"我先查一下日程。"},
		ToolCalls: []llm.ToolCall{
			{ID: "tc_read", Name: "google_calendar_list_events", Arguments: json.RawMessage(`{}`)},
			{ID: "tc_write", Name: "google_calendar_create_event", Arguments: json.RawMessage(`{"summary":"评审"}`)},
		},
	})

	var sawDisplayStatus string
	exec1 := NewTurnExecutor(fake1, NewToolRegistry(prov), nil)
	res1, err := exec1.Execute(context.Background(), TurnRequest{
		ExecCtx: ExecutionContext{
			Model: store.Model{ID: "m1", Provider: protocol.ProviderAnthropic, SupportsTools: true},
		},
		SystemPrefix: "sys",
		Messages:     []llm.ChatMessage{{Role: llm.RoleUser, Content: "帮我查完日历再建个会"}},
		OnEvent: func(evt AgentEvent) {
			if evt.Type == protocol.SSEEventToolStart {
				if p, ok := evt.Data.(protocol.SSEToolStartPayload); ok {
					sawDisplayStatus = p.DisplayStatus
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("Execute pause: %v", err)
	}
	if res1.Status != protocol.MessageStatusAwaitingApproval || res1.PendingApproval == nil {
		t.Fatalf("expected awaiting_approval with PendingApproval, got %+v", res1)
	}
	if sawDisplayStatus != "正在查看 Google 日历…" {
		t.Fatalf("expected human display_status on read tool, got %q", sawDisplayStatus)
	}
	if len(prov.execOrder) != 1 || prov.execOrder[0] != "google_calendar_list_events" {
		t.Fatalf("expected only read tool executed before pause, got %+v", prov.execOrder)
	}
	if res1.PendingApproval.ToolCall.ID != "tc_write" || res1.PendingApproval.PrefixContent != "我先查一下日程。" {
		t.Fatalf("unexpected PendingApproval snapshot: %+v", res1.PendingApproval)
	}

	// Stateless resume: append approved tool result and continue from step 2.
	resumedMsgs := append(append([]llm.ChatMessage(nil), res1.PendingApproval.Messages...), llm.ChatMessage{
		Role: llm.RoleTool,
		ToolResult: &llm.ToolResult{
			CallID:  "tc_write",
			Name:    "google_calendar_create_event",
			Content: `{"id":"ev-1"}`,
		},
	})
	fake2 := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{"已为你创建「评审」日程！"},
	})
	exec2 := NewTurnExecutor(fake2, NewToolRegistry(prov), nil)
	res2, err := exec2.Execute(context.Background(), TurnRequest{
		ExecCtx: ExecutionContext{
			Model: store.Model{ID: "m1", Provider: protocol.ProviderAnthropic, SupportsTools: true},
		},
		SystemPrefix:   res1.PendingApproval.SystemPrefix,
		Messages:       resumedMsgs,
		StartStep:      res1.PendingApproval.StepsUsed + 1,
		InitialContent: res1.PendingApproval.PrefixContent,
		MaxSteps:       DefaultMaxSteps,
	})
	if err != nil {
		t.Fatalf("Execute resume: %v", err)
	}
	if res2.Status != protocol.MessageStatusCompleted {
		t.Fatalf("expected completed on resume, got %+v", res2)
	}
	if res2.Content != "我先查一下日程。已为你创建「评审」日程！" {
		t.Fatalf("unexpected combined resumed content: %q", res2.Content)
	}
}

func TestTurnExecutor_ToolCallTimeout(t *testing.T) {
	slowProv := &approvalTestProvider{
		name:     "external_connectors",
		defs:     []llm.ToolDefinition{{Name: "slow_read"}},
		sleepDur: 200 * time.Millisecond,
	}
	fake := llm.NewFakeProvider(
		llm.FakeStreamStep{
			ToolCalls: []llm.ToolCall{{ID: "t1", Name: "slow_read", Arguments: json.RawMessage(`{}`)}},
		},
		llm.FakeStreamStep{
			Chunks: []string{"Timed out gracefully."},
		},
	)
	exec := NewTurnExecutor(fake, NewToolRegistry(slowProv), nil)
	var toolFailed bool
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:     ExecutionContext{Model: store.Model{ID: "m1", Provider: protocol.ProviderAnthropic, SupportsTools: true}},
		Messages:    []llm.ChatMessage{{Role: llm.RoleUser, Content: "check"}},
		ToolTimeout: 30 * time.Millisecond,
		OnEvent: func(evt AgentEvent) {
			if evt.Type == protocol.SSEEventToolEnd {
				if p, ok := evt.Data.(protocol.SSEToolEndPayload); ok && !p.Succeeded {
					toolFailed = true
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !toolFailed || res.Status != protocol.MessageStatusCompleted {
		t.Fatalf("expected timed-out tool reported gracefully: toolFailed=%v res=%+v", toolFailed, res)
	}
}

func TestP2_6_SSEToolEndOmitsRawOutput(t *testing.T) {
	prov := &approvalTestProvider{
		name: "external_connectors",
		defs: []llm.ToolDefinition{{Name: "google_calendar_list_events"}},
	}
	fake := llm.NewFakeProvider(
		llm.FakeStreamStep{
			ToolCalls: []llm.ToolCall{{ID: "t1", Name: "google_calendar_list_events", Arguments: json.RawMessage(`{}`)}},
		},
		llm.FakeStreamStep{Chunks: []string{"Done."}},
	)
	exec := NewTurnExecutor(fake, NewToolRegistry(prov), nil)
	var sawToolEnd bool
	_, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:  ExecutionContext{Model: store.Model{ID: "m1", Provider: protocol.ProviderAnthropic, SupportsTools: true}},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "check"}},
		OnEvent: func(evt AgentEvent) {
			if evt.Type == protocol.SSEEventToolEnd {
				p, ok := evt.Data.(protocol.SSEToolEndPayload)
				if !ok {
					t.Fatalf("unexpected tool_end data type: %T", evt.Data)
				}
				sawToolEnd = true
				if p.Output != nil {
					t.Fatalf("expected SSEEventToolEnd.Output to be omitted/nil, got %+v", p.Output)
				}
				if !p.Succeeded || p.Summary == "" {
					t.Fatalf("expected Succeeded=true and non-empty Summary, got %+v", p)
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !sawToolEnd {
		t.Fatal("expected SSEEventToolEnd event")
	}
}
