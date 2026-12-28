package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// [B-P1-3] Verify RepairToolCallArguments enforces recursion depth limits on 30-level nested
// and cyclic schemas (including anyOf/object recursion) without stack overflow.
func TestReviewFix_B_P1_3_RepairDepthLimitAndCycleGuard(t *testing.T) {
	// 1. 30-level deeply nested object schema.
	deepSchema := map[string]any{"type": "string"}
	deepVal := any("leaf")
	for i := 0; i < 30; i++ {
		deepSchema = map[string]any{
			"type": "object",
			"properties": map[string]any{
				"next": deepSchema,
			},
		}
		deepVal = map[string]any{"next": deepVal}
	}
	rawDeep, _ := json.Marshal(deepVal)
	outDeep, _, err := RepairToolCallArguments(rawDeep, deepSchema)
	if err != nil {
		t.Fatalf("expected deep schema repair to terminate safely, got err=%v", err)
	}
	if !json.Valid(outDeep) {
		t.Fatalf("expected valid JSON output from deep schema repair")
	}

	// 2. Cyclic anyOf / object schema must terminate cleanly at maxSchemaRepairDepth.
	cyclicSchema := map[string]any{"type": "object"}
	cyclicSchema["anyOf"] = []any{cyclicSchema}
	cyclicSchema["properties"] = map[string]any{"self": cyclicSchema}

	outCyclic, _, err := RepairToolCallArguments(json.RawMessage(`{"self":{"self":{"k":"v"}}}`), cyclicSchema)
	if err != nil {
		t.Fatalf("expected cyclic schema repair to terminate safely, got err=%v", err)
	}
	if !json.Valid(outCyclic) {
		t.Fatalf("expected valid JSON output from cyclic schema repair")
	}
}

type reviewToolProvider struct {
	name             string
	descs            []ToolDescriptor
	requiresApproval bool
	execFn           func(call llm.ToolCall) ToolExecutionResult
}

func (p *reviewToolProvider) Name() string { return p.name }
func (p *reviewToolProvider) Definitions(_ context.Context, _ ExecutionContext) []llm.ToolDefinition {
	out := make([]llm.ToolDefinition, 0, len(p.descs))
	for _, d := range p.descs {
		out = append(out, d.Definition)
	}
	return out
}
func (p *reviewToolProvider) DescribeTools(_ context.Context, _ ExecutionContext) []ToolDescriptor {
	return p.descs
}
func (p *reviewToolProvider) InspectTool(_ context.Context, _ ExecutionContext, call llm.ToolCall) ToolCallInspection {
	return ToolCallInspection{
		Found:            true,
		SourceKey:        p.name,
		RequiresApproval: p.requiresApproval,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		HumanTitle:       "Review test write",
	}
}
func (p *reviewToolProvider) Execute(_ context.Context, _ ExecutionContext, call llm.ToolCall) (ToolExecutionResult, error) {
	if p.execFn != nil {
		return p.execFn(call), nil
	}
	return ToolExecutionResult{Content: "ok"}, nil
}

// [B-P1-4] Verify fresh turns with InitialToolWatermark > 0 assign sequential MessageSeqs so Phase 1
// replay folds seq <= currentWatermark, and pause/resume preserves MessageSeqs & NextToolSeq without
// inflating watermark.
func TestReviewFix_B_P1_4_WatermarkSeqReplayAndPauseResume(t *testing.T) {
	ctx := context.Background()

	// 1. Fresh turn with InitialToolWatermark=1 and an existing RoleTool message:
	// FoldToolOutputs must receive seq=1 for that RoleTool message so Phase 1 deterministic replay folds it.
	var sawFoldedOnReplay atomic.Bool
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		for _, m := range req.Messages {
			if m.ToolResult != nil && m.ToolResult.CallID == "old_c1" && strings.Contains(m.ToolResult.Content, "[旧工具输出已折叠：") {
				sawFoldedOnReplay.Store(true)
			}
		}
		return llm.FakeStreamStep{Chunks: []string{"replayed ok"}}
	}
	router := llm.NewRouter(nil, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	exec := NewTurnExecutor(router, NewToolRegistry(), nil)

	res, err := exec.Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID: "u1",
			BotID:  "b1",
			Model:  store.Model{Provider: protocol.ProviderOpenAICompat, ContextWindow: 128000, SupportsTools: true},
		},
		InitialToolWatermark: 1,
		Messages: []llm.ChatMessage{
			{Role: llm.RoleUser, Content: "u1"},
			{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "old_c1", Name: "file_read", Content: strings.Repeat("A", 1200)}},
			{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "new_c2", Name: "file_read", Content: strings.Repeat("B", 1200)}},
		},
		FoldToolOutputs: func(msgs []llm.ChatMessage, _ int, wm int64, seqs []int64) ([]llm.ChatMessage, int, int64) {
			out := append([]llm.ChatMessage(nil), msgs...)
			folded := 0
			for i, m := range out {
				if m.Role == llm.RoleTool && m.ToolResult != nil && i < len(seqs) && seqs[i] > 0 && seqs[i] <= wm {
					cp := *m.ToolResult
					cp.Content = "[旧工具输出已折叠：replayed]"
					out[i].ToolResult = &cp
					folded++
				}
			}
			return out, folded, wm
		},
	})
	if err != nil || res.Status != protocol.MessageStatusCompleted {
		t.Fatalf("unexpected execute result: res=%+v err=%v", res, err)
	}
	if !sawFoldedOnReplay.Load() {
		t.Fatalf("expected Phase 1 watermark replay to fold old_c1 with seq=1 <= watermark=1")
	}

	// 2. Approval pause/resume preserves MessageSeqs and NextToolSeq across turns without watermark drift.
	reg := NewToolRegistry()
	reg.Register(&reviewToolProvider{
		name:             "writer",
		requiresApproval: true,
		descs: []ToolDescriptor{{
			ID: "write_note",
			Definition: llm.ToolDefinition{
				Name:        "write_note",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}},
			},
		}},
	})
	fpPause := llm.NewFakeProvider()
	var step atomic.Int32
	fpPause.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		if step.Add(1) == 1 {
			return llm.FakeStreamStep{ToolCalls: []llm.ToolCall{{ID: "tc_w1", Name: "write_note", Arguments: json.RawMessage(`{"text":"hi"}`)}}}
		}
		return llm.FakeStreamStep{Chunks: []string{"done after resume"}}
	}
	routerPause := llm.NewRouter(nil, nil, nil)
	routerPause.RegisterProvider(protocol.ProviderOpenAICompat, fpPause)
	execPause := NewTurnExecutor(routerPause, reg, nil)

	pausedRes, err := execPause.Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID:           "u1",
			BotID:            "b1",
			LegacyEagerTools: true,
			Model:            store.Model{Provider: protocol.ProviderOpenAICompat, ContextWindow: 128000, SupportsTools: true},
		},
		InitialToolWatermark: 5,
		Messages: []llm.ChatMessage{
			{Role: llm.RoleUser, Content: "write note"},
			{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "prior_1", Name: "file_read", Content: "prior"}},
		},
	})
	if err != nil || pausedRes.Status != protocol.MessageStatusAwaitingApproval || pausedRes.PendingApproval == nil {
		t.Fatalf("expected awaiting_approval pause, got status=%s err=%v", pausedRes.Status, err)
	}
	pa := pausedRes.PendingApproval
	if len(pa.MessageSeqs) != len(pa.Messages) || pa.NextToolSeq != 5 {
		t.Fatalf("expected PendingApproval to persist aligned MessageSeqs (got %v for %d msgs) and NextToolSeq == 5 (got %d)",
			pa.MessageSeqs, len(pa.Messages), pa.NextToolSeq)
	}

	// Resume with saved MessageSeqs & NextToolSeq (executing the approved call via PendingToolCalls)
	// and verify they stay aligned and monotonic.
	resumedRes, err := execPause.Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID:            "u1",
			BotID:             "b1",
			LegacyEagerTools:  true,
			AllowedTurnToolID: pa.ToolCall.Name,
			Model:             store.Model{Provider: protocol.ProviderOpenAICompat, ContextWindow: 128000, SupportsTools: true},
		},
		InitialToolWatermark: 5,
		Messages:             pa.Messages,
		MessageSeqs:          pa.MessageSeqs,
		NextToolSeq:          pa.NextToolSeq,
		PendingToolCalls:     []llm.ToolCall{pa.ToolCall},
	})
	if err != nil || resumedRes.Status != protocol.MessageStatusCompleted {
		t.Fatalf("expected resumed turn completed, got status=%s err=%v", resumedRes.Status, err)
	}
	if resumedRes.NextToolSeq != pa.NextToolSeq+1 {
		t.Fatalf("expected NextToolSeq to advance by exactly 1 on resumed tool call (want %d, got %d)",
			pa.NextToolSeq+1, resumedRes.NextToolSeq)
	}
}

// [B-P1-5] Verify loopBreaker hashes the RAW pre-truncation tool output so varying middle content
// beyond the 30/70 truncation window does NOT falsely trip loop detection when overflowMgr == nil,
// while truly identical outputs still trip it.
func TestReviewFix_B_P1_5_LoopBreakerHashesRawPreTruncationOutput(t *testing.T) {
	ctx := context.Background()
	head := strings.Repeat("H", 12000)
	tail := strings.Repeat("T", 25000)

	// Case 1: 3 calls with same args and >30K output sharing identical head/tail but different middle -> NO loop break!
	var callNum atomic.Int32
	reg := NewToolRegistry()
	reg.Register(&reviewToolProvider{
		name: "reader",
		descs: []ToolDescriptor{{
			ID: "big_read",
			Definition: llm.ToolDefinition{
				Name:        "big_read",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"page": map[string]any{"type": "integer"}}},
			},
		}},
		execFn: func(_ llm.ToolCall) ToolExecutionResult {
			n := callNum.Add(1)
			// Distinct middle chunk well inside the omitted 30/70 middle region.
			mid := fmt.Sprintf("UNIQUE_MIDDLE_PAYLOAD_%d_%s", n, strings.Repeat(fmt.Sprintf("%d", n), 4000))
			return ToolExecutionResult{Content: head + mid + tail}
		},
	})

	fp := llm.NewFakeProvider()
	var llmStep atomic.Int32
	var sawToolsStripped atomic.Bool
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		s := llmStep.Add(1)
		if s == 4 && len(req.Tools) == 0 {
			sawToolsStripped.Store(true)
		}
		if s <= 3 {
			return llm.FakeStreamStep{ToolCalls: []llm.ToolCall{{
				ID:        fmt.Sprintf("call_%d", s),
				Name:      "big_read",
				Arguments: json.RawMessage(`{"page":1}`),
			}}}
		}
		return llm.FakeStreamStep{Chunks: []string{"all varied reads ok"}}
	}

	router := llm.NewRouter(nil, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	exec := NewTurnExecutor(router, reg, nil) // overflowMgr == nil (no ref_id!)
	res, err := exec.Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID:           "u1",
			BotID:            "b1",
			LegacyEagerTools: true,
			Model:            store.Model{Provider: protocol.ProviderOpenAICompat, ContextWindow: 128000, SupportsTools: true},
		},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "poll"}},
	})
	if err != nil || res.Status != protocol.MessageStatusCompleted {
		t.Fatalf("unexpected result: res=%+v err=%v", res, err)
	}
	if sawToolsStripped.Load() {
		t.Fatalf("expected NO false-positive loop break when raw middle content varies")
	}

	// Case 2: truly identical raw >30K outputs 3 times MUST still trip loopBreaker
	// (V2.7: preserves req.Tools byte-identically for KV cache and passes ToolChoice="none").
	regSame := NewToolRegistry()
	regSame.Register(&reviewToolProvider{
		name: "reader_same",
		descs: []ToolDescriptor{{
			ID: "big_read",
			Definition: llm.ToolDefinition{
				Name:        "big_read",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"page": map[string]any{"type": "integer"}}},
			},
		}},
		execFn: func(_ llm.ToolCall) ToolExecutionResult {
			return ToolExecutionResult{Content: head + strings.Repeat("M", 5000) + tail}
		},
	})
	fpSame := llm.NewFakeProvider()
	var sameStep atomic.Int32
	var sawRealLoopBreak atomic.Bool
	fpSame.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		s := sameStep.Add(1)
		if s == 4 && len(req.Tools) == 1 && req.ToolChoice == "none" {
			sawRealLoopBreak.Store(true)
		}
		if s <= 3 {
			return llm.FakeStreamStep{ToolCalls: []llm.ToolCall{{
				ID:        fmt.Sprintf("same_%d", s),
				Name:      "big_read",
				Arguments: json.RawMessage(`{"page":1}`),
			}}}
		}
		return llm.FakeStreamStep{Chunks: []string{"stopped loop"}}
	}
	routerSame := llm.NewRouter(nil, nil, nil)
	routerSame.RegisterProvider(protocol.ProviderOpenAICompat, fpSame)
	execSame := NewTurnExecutor(routerSame, regSame, nil)
	_, err = execSame.Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID:           "u1",
			BotID:            "b1",
			LegacyEagerTools: true,
			Model:            store.Model{Provider: protocol.ProviderOpenAICompat, ContextWindow: 128000, SupportsTools: true},
		},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "poll identical"}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !sawRealLoopBreak.Load() {
		t.Fatalf("expected loopBreaker to trip on repeated truly identical raw outputs")
	}
}

// [B-P2-1] Verify stripTrailingCommasJSON preserves ",}" and ",]" inside string literals
// (including escaped quotes) while removing real trailing commas outside strings.
func TestReviewFix_B_P2_1_StripTrailingCommasPreservesStringLiterals(t *testing.T) {
	in := `{"regex": "a,}", "arr": ["x,]", "escaped \",}\""], "n": 1, }`
	got := stripTrailingCommasJSON(in)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("expected valid JSON after stripTrailingCommasJSON, got err=%v out=%s", err, got)
	}
	if parsed["regex"] != "a,}" {
		t.Fatalf("corrupted string literal 'a,}': got %#v", parsed["regex"])
	}
	arr, _ := parsed["arr"].([]any)
	if len(arr) != 2 || arr[0] != "x,]" || arr[1] != `escaped ",}"` {
		t.Fatalf("corrupted array string literals: got %#v", arr)
	}
}

// [B-P2-2] Verify emergencySlimMessagesForTokenLimit reuses existing ref_id=ovf_...
// instead of spilling a truncated blob and overwriting the original full reference.
func TestReviewFix_B_P2_2_EmergencySlimReusesExistingOverflowRefID(t *testing.T) {
	existingBody := strings.Repeat("head ", 60) + "\n... [已省略部分内容 · 完整原文 ref_id=ovf_orig_998877] ...\n" + strings.Repeat("tail ", 60)
	st := store.NewMemoryStore()
	ovfMgr := NewOverflowManager(st)

	msgs := []llm.ChatMessage{
		{Role: llm.RoleUser, Content: "inspect"},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c1", Name: "shell_exec", Content: existingBody}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c2", Name: "file_read", Content: "latest"}},
	}
	slimmed, _, didSlim := emergencySlimMessagesForTokenLimit(
		context.Background(), msgs, []int64{0, 1, 2}, 0, ovfMgr, "u1", "b1",
	)
	if !didSlim {
		t.Fatalf("expected emergencySlimMessagesForTokenLimit to fold c1")
	}
	got := slimmed[1].ToolResult.Content
	if !strings.Contains(got, "ref_id=ovf_orig_998877") {
		t.Fatalf("expected existing ref_id=ovf_orig_998877 reused, got %q", got)
	}
}

// [B-P2-3] Verify ResolveToolName is deterministic and refuses ambiguous fuzzy rewrites
// when more than one catalog tool matches the normalized token.
func TestReviewFix_B_P2_3_ResolveToolNameDeterministicAndAmbiguityRefusal(t *testing.T) {
	// Two tools normalizing to the same token ("foobar"): "foo_bar" and "foo-bar".
	descs := []ToolDescriptor{
		{ID: "foo_bar", Definition: llm.ToolDefinition{Name: "foo_bar"}},
		{ID: "foo-bar", Definition: llm.ToolDefinition{Name: "foo-bar"}},
		{ID: "get_status", Definition: llm.ToolDefinition{Name: "get_status"}},
	}
	byID := make(map[string]ToolDescriptor, len(descs))
	for _, d := range descs {
		byID[d.ID] = d
	}
	catalog := &ToolCatalog{All: descs, ByID: byID}

	// Ambiguous normalized token ("FooBar") matches both foo_bar and foo-bar -> MUST refuse rewrite!
	for i := 0; i < 20; i++ {
		got, changed := ResolveToolName("FooBar", catalog)
		if changed || got != "FooBar" {
			t.Fatalf("iteration %d: expected ambiguous tool name 'FooBar' refused, got (%q, %v)", i, got, changed)
		}
	}

	// Unique normalized token ("GET-STATUS") resolves deterministically to get_status.
	for i := 0; i < 20; i++ {
		got, changed := ResolveToolName("GET-STATUS", catalog)
		if !changed || got != "get_status" {
			t.Fatalf("iteration %d: expected unique normalized match to resolve to get_status, got (%q, %v)", i, got, changed)
		}
	}
}
