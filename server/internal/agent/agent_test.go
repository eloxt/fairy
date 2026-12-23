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
