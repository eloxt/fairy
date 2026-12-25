package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

type catalogStubProvider struct {
	name    string
	descs   []ToolDescriptor
	onExec  func(call llm.ToolCall) (ToolExecutionResult, error)
	inspMap map[string]ToolCallInspection
}

func (p *catalogStubProvider) Name() string { return p.name }
func (p *catalogStubProvider) Definitions(_ context.Context, _ ExecutionContext) []llm.ToolDefinition {
	out := make([]llm.ToolDefinition, 0, len(p.descs))
	for _, d := range p.descs {
		out = append(out, d.Definition)
	}
	return out
}
func (p *catalogStubProvider) Descriptors(_ context.Context, _ ExecutionContext) []ToolDescriptor {
	return p.descs
}
func (p *catalogStubProvider) InspectTool(_ context.Context, _ ExecutionContext, call llm.ToolCall) ToolCallInspection {
	if p.inspMap != nil {
		if insp, ok := p.inspMap[call.Name]; ok {
			return insp
		}
	}
	return ToolCallInspection{}
}
func (p *catalogStubProvider) Execute(_ context.Context, _ ExecutionContext, call llm.ToolCall) (ToolExecutionResult, error) {
	if p.onExec != nil {
		return p.onExec(call)
	}
	return ToolExecutionResult{Content: `{"ok":true}`, Summary: "ran " + call.Name}, nil
}

type scriptLLMProvider struct {
	calls atomic.Int32
	fn    func(callIdx int, req llm.StreamRequest) []llm.StreamChunk
}

func (s *scriptLLMProvider) Stream(_ context.Context, req llm.StreamRequest) (<-chan llm.StreamChunk, error) {
	idx := int(s.calls.Add(1)) - 1
	chunks := s.fn(idx, req)
	ch := make(chan llm.StreamChunk, len(chunks))
	for _, c := range chunks {
		ch <- c
	}
	close(ch)
	return ch, nil
}

func TestV24A_MinimalCoreSet_ToolSearchCache_MonotonicLoaded_SelfHeal_Max32Invariant(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()
	usageSvc := usage.NewService(st)

	// Auxiliary LLM for tool_search that verifies DisableThinking=true & bills CallTypeToolSearch.
	var auxCalls atomic.Int32
	auxLLM := &scriptLLMProvider{
		fn: func(_ int, req llm.StreamRequest) []llm.StreamChunk {
			auxCalls.Add(1)
			if !req.DisableThinking {
				t.Errorf("tool_search auxiliary LLM MUST set DisableThinking=true")
			}
			return []llm.StreamChunk{
				{Delta: `{"tool_ids":["mcp_tool_01","web_fetch"]}`},
				{Usage: &llm.TokenUsage{InputTokens: 120, OutputTokens: 20}, Done: true},
			}
		},
	}

	overflowMgr := NewOverflowManager(st)
	searchProv := NewToolSearchProvider(st, auxLLM, cache, usageSvc)
	overflowProv := NewOverflowToolProvider(overflowMgr)

	// Build 55 deferred tools (>50) + 4 core tools (web_search, memory_search, memory_upsert, memory_forget) => total 6 core tools <= 6!
	coreExtras := &catalogStubProvider{
		name: "core_extras",
		descs: []ToolDescriptor{
			{ID: "web_search", AlwaysLoaded: true, CompanionTools: []string{"web_fetch"}, CapsuleMode: CapsuleModeReadGroup, Definition: llm.ToolDefinition{Name: "web_search"}},
			{ID: "memory_search", AlwaysLoaded: true, CapsuleMode: CapsuleModeReadGroup, Definition: llm.ToolDefinition{Name: "memory_search"}},
			{ID: "memory_upsert", AlwaysLoaded: true, CapsuleMode: CapsuleModeHidden, Definition: llm.ToolDefinition{Name: "memory_upsert"}},
			{ID: "memory_forget", AlwaysLoaded: true, CapsuleMode: CapsuleModeHidden, Definition: llm.ToolDefinition{Name: "memory_forget"}},
		},
	}
	deferredDescs := make([]ToolDescriptor, 0, 56)
	deferredDescs = append(deferredDescs, ToolDescriptor{
		ID: "web_fetch", AlwaysLoaded: false, DomainGroup: "联网浏览", CapsuleMode: CapsuleModeReadGroup,
		Definition: llm.ToolDefinition{Name: "web_fetch", Description: "fetch webpage"},
	})
	for i := 1; i <= 55; i++ {
		id := fmt.Sprintf("mcp_tool_%02d", i)
		deferredDescs = append(deferredDescs, ToolDescriptor{
			ID: id, AlwaysLoaded: false, DomainGroup: "扩展 MCP", CapsuleMode: CapsuleModeReadGroup,
			Definition: llm.ToolDefinition{Name: id, Description: fmt.Sprintf("deferred tool %d", i)},
		})
	}
	deferredProv := &catalogStubProvider{name: "deferred_mcp", descs: deferredDescs}

	reg := NewToolRegistry(searchProv, overflowProv, coreExtras, deferredProv)
	execCtx := ExecutionContext{
		UserID: "u-v24a",
		BotID:  "b-v24a",
		Model:  store.Model{ID: "m1", Provider: protocol.ProviderAnthropic, DisplayName: "TestModel", SupportsTools: true},
	}

	// Verify initial catalog core count is strictly 6 (<= 8) and EnforceActiveToolsInvariant caps at <= 32.
	cat := reg.BuildCatalog(ctx, execCtx)
	if len(cat.CoreIDs) != 6 {
		t.Fatalf("expected strictly 6 always-loaded core tools in Phase 1, got %d: %v", len(cat.CoreIDs), cat.CoreIDs)
	}
	if overview := cat.RenderCapabilityOverview(); !strings.Contains(overview, "[可用能力概览]") {
		t.Fatalf("expected capability overview, got %q", overview)
	}

	// Test <=32 invariant guard with 45 loaded tools: never falls back to full catalog, preserves core + used.
	manyLoaded := make([]string, 0, 45)
	for i := 1; i <= 45; i++ {
		manyLoaded = append(manyLoaded, fmt.Sprintf("mcp_tool_%02d", i))
	}
	defs32, ids32, pruned := cat.EnforceActiveToolsInvariant(manyLoaded, map[string]bool{"mcp_tool_02": true}, 32)
	if !pruned || len(defs32) != 32 || len(ids32) != 32 {
		t.Fatalf("expected pruned active tools == 32, got pruned=%v len=%d", pruned, len(ids32))
	}
	foundUsed := false
	for _, id := range ids32 {
		if id == "mcp_tool_02" {
			foundUsed = true
		}
	}
	if !foundUsed {
		t.Fatalf("expected used tool mcp_tool_02 preserved after pruning")
	}

	// Test full TurnExecutor flow:
	// Step 0: sees strictly 6 tools -> calls tool_search("check mcp and webpage")
	// Step 1: sees 6 core + 2 newly loaded (mcp_tool_01, web_fetch) in monotonic order -> invokes deferred mcp_tool_09 directly (triggers silent self-healing!)
	// Step 2: sees mcp_tool_09 appended at end -> calls mcp_tool_09 and finishes!
	var seenToolCounts []int
	var sseEvents []AgentEvent
	mainLLM := &scriptLLMProvider{
		fn: func(callIdx int, req llm.StreamRequest) []llm.StreamChunk {
			seenToolCounts = append(seenToolCounts, len(req.Tools))
			switch callIdx {
			case 0:
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "ts1", Name: "tool_search", Arguments: json.RawMessage(`{"query":"need mcp_tool_01 and webpage"}`)}},
					{Done: true},
				}
			case 1:
				// Verify monotonic order: first 6 are core, followed by mcp_tool_01, web_fetch.
				if len(req.Tools) != 8 || req.Tools[6].Name != "mcp_tool_01" || req.Tools[7].Name != "web_fetch" {
					t.Errorf("unexpected tools after tool_search: %v", toolNames(req.Tools))
				}
				// Call unloaded mcp_tool_09 to trigger silent self-healing.
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "sh1", Name: "mcp_tool_09", Arguments: json.RawMessage(`{}`)}},
					{Done: true},
				}
			case 2:
				if len(req.Tools) != 9 || req.Tools[8].Name != "mcp_tool_09" {
					t.Errorf("expected mcp_tool_09 monotonically appended at index 8, got %v", toolNames(req.Tools))
				}
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "run9", Name: "mcp_tool_09", Arguments: json.RawMessage(`{}`)}},
					{Done: true},
				}
			default:
				return []llm.StreamChunk{{Delta: "All done!"}, {Done: true}}
			}
		},
	}

	exec := NewTurnExecutor(mainLLM, reg, nil)
	res, err := exec.Execute(ctx, TurnRequest{
		ExecCtx:  execCtx,
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "test lazy tools"}},
		OnEvent:  func(e AgentEvent) { sseEvents = append(sseEvents, e) },
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Status != protocol.MessageStatusCompleted || res.Content != "All done!" {
		t.Fatalf("unexpected turn result: %+v", res)
	}
	if len(seenToolCounts) != 4 || seenToolCounts[0] != 6 || seenToolCounts[1] != 8 || seenToolCounts[2] != 9 {
		t.Fatalf("unexpected tool counts across steps: %v", seenToolCounts)
	}
	// Verify zero SSE error events and zero tool_start for self-healed call sh1 or hidden tool_search ts1!
	for _, ev := range sseEvents {
		if ev.Type == protocol.SSEEventError {
			t.Fatalf("expected ZERO SSE error events during self-healing, got %+v", ev.Data)
		}
		if ev.Type == protocol.SSEEventToolStart {
			p := ev.Data.(protocol.SSEToolStartPayload)
			if p.CallID == "ts1" || p.CallID == "sh1" {
				t.Fatalf("expected tool_search and self-heal to stay completely silent to SSE, got tool_start %+v", p)
			}
		}
	}

	// Verify 30m StateCache hit on repeated tool_search (auxCalls stays 1!).
	execCtx.ActiveCatalog = cat
	_, err = searchProv.Execute(ctx, execCtx, llm.ToolCall{
		ID: "ts2", Name: "tool_search", Arguments: json.RawMessage(`{"query":"need mcp_tool_01 and webpage"}`),
	})
	if err != nil {
		t.Fatalf("cached tool_search: %v", err)
	}
	if auxCalls.Load() != 1 {
		t.Fatalf("expected 30m tool_search cache hit (auxCalls=1), got %d", auxCalls.Load())
	}
}

func TestV24A_Repair_Truncate3070_Overflow_LoopBreaker_RunawayAndCutoff(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()

	// 1. toolCallRepair 4 passes: malformed JSON + alias + double-encoded JSON + default fill.
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query":   map[string]any{"type": "string"},
			"limit":   map[string]any{"type": "integer", "default": 5},
			"filters": map[string]any{"type": "object"},
			"strict":  map[string]any{"type": "boolean"},
		},
	}
	badRaw := json.RawMessage("```json\n{'q': 'golang', 'filters': '{\"lang\":\"go\"}', 'strict': 'true',}\n```")
	repaired, changed, err := RepairToolCallArguments(badRaw, schema)
	if err != nil || !changed {
		t.Fatalf("expected repair success, err=%v changed=%v", err, changed)
	}
	var parsed map[string]any
	if err := json.Unmarshal(repaired, &parsed); err != nil {
		t.Fatalf("repaired JSON invalid: %v (%s)", err, string(repaired))
	}
	if parsed["query"] != "golang" || parsed["strict"] != true || parsed["limit"] != float64(5) {
		t.Fatalf("unexpected repaired args: %#v", parsed)
	}
	if f, ok := parsed["filters"].(map[string]any); !ok || f["lang"] != "go" {
		t.Fatalf("expected double-encoded filters decoded, got %#v", parsed["filters"])
	}

	// 2. 30/70 UTF-8 rune-safe truncation + OverflowManager + read_tool_overflow.
	bigCJK := strings.Repeat("头部甲", 5000) + strings.Repeat("中间乙", 5000) + strings.Repeat("尾部丙", 5000) // 45,000 runes
	ovfMgr := NewOverflowManager(st)
	refID, err := ovfMgr.StoreOverflow(ctx, "u1", "b1", "web_fetch", bigCJK)
	if err != nil || !strings.HasPrefix(refID, "ovf_") {
		t.Fatalf("StoreOverflow: refID=%q err=%v", refID, err)
	}
	trunc, wasTrunc, origRunes := TruncateToolOutput3070(bigCJK, 30000, refID)
	if !wasTrunc || origRunes != 45000 || !utf8.ValidString(trunc) {
		t.Fatalf("unexpected truncation: wasTrunc=%v orig=%d validUTF8=%v", wasTrunc, origRunes, utf8.ValidString(trunc))
	}
	if !strings.HasPrefix(trunc, strings.Repeat("头部甲", 100)) || !strings.HasSuffix(trunc, strings.Repeat("尾部丙", 100)) {
		t.Fatalf("expected 30%% head and 70%% tail preserved")
	}
	slice, total, hasMore, err := ovfMgr.ReadSlice(ctx, "u1", refID, 15000, 300)
	if err != nil || total != 45000 || !hasMore || !strings.Contains(slice, "中间乙") {
		t.Fatalf("ReadSlice middle failed: total=%d hasMore=%v err=%v", total, hasMore, err)
	}

	// 3. 3-repeat LoopBreaker clears Tools on step 4 and forces convergence.
	repeatProv := &catalogStubProvider{
		name: "repeat_prov",
		descs: []ToolDescriptor{{
			ID: "echo_tool", AlwaysLoaded: true, CapsuleMode: CapsuleModeReadGroup,
			Definition: llm.ToolDefinition{Name: "echo_tool"},
		}},
		onExec: func(_ llm.ToolCall) (ToolExecutionResult, error) {
			return ToolExecutionResult{Content: "same_result"}, nil
		},
	}
	var fourthStepTools int = -1
	loopLLM := &scriptLLMProvider{
		fn: func(callIdx int, req llm.StreamRequest) []llm.StreamChunk {
			if callIdx < 3 {
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: fmt.Sprintf("c%d", callIdx), Name: "echo_tool", Arguments: json.RawMessage(`{"a":1,"b":2}`)}},
					{Done: true},
				}
			}
			fourthStepTools = len(req.Tools)
			return []llm.StreamChunk{{Delta: "Stopped looping."}, {Done: true}}
		},
	}
	loopExec := NewTurnExecutor(loopLLM, NewToolRegistry(repeatProv), nil)
	loopRes, err := loopExec.Execute(ctx, TurnRequest{
		ExecCtx:  ExecutionContext{UserID: "u1", Model: store.Model{ID: "m1", SupportsTools: true}},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "loop"}},
	})
	if err != nil || loopRes.Status != protocol.MessageStatusCompleted || fourthStepTools != 0 {
		t.Fatalf("expected loop breaker to clear Tools on step 4, got status=%v fourthStepTools=%d err=%v", loopRes.Status, fourthStepTools, err)
	}

	// 4. Runaway retry-1 + Cutoff retry-1 recover transparently.
	recoverLLM := &scriptLLMProvider{
		fn: func(callIdx int, _ llm.StreamRequest) []llm.StreamChunk {
			switch callIdx {
			case 0:
				return []llm.StreamChunk{{Err: fmt.Errorf("%w: tool=web_search", llm.ErrRunawayToolArgs)}}
			case 1:
				return []llm.StreamChunk{{Err: &llm.CutoffToolCallError{ToolName: "web_search", StopReason: "max_tokens"}}}
			default:
				return []llm.StreamChunk{{Delta: "Recovered cleanly!"}, {Done: true}}
			}
		},
	}
	recExec := NewTurnExecutor(recoverLLM, nil, nil)
	recRes, err := recExec.Execute(ctx, TurnRequest{
		ExecCtx:  ExecutionContext{UserID: "u1", Model: store.Model{ID: "m1", SupportsTools: true}},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "recover"}},
	})
	if err != nil || recRes.Status != protocol.MessageStatusCompleted || recRes.Content != "Recovered cleanly!" {
		t.Fatalf("expected transparent recovery from runaway+cutoff, got %+v err=%v", recRes, err)
	}

	// 5. PM-6: L2 same_tool remember-for-turn skips approval & emits receipt; L3 destructive NEVER skips!
	writeProv := &catalogStubProvider{
		name: "write_prov",
		descs: []ToolDescriptor{
			{ID: "gmail_send_message", AlwaysLoaded: true, RiskLevel: RiskL2Write, CapsuleMode: CapsuleModeApproval, Definition: llm.ToolDefinition{Name: "gmail_send_message"}},
			{ID: "danger_rm", AlwaysLoaded: true, RiskLevel: RiskL3Exec, CapsuleMode: CapsuleModeApproval, Definition: llm.ToolDefinition{Name: "danger_rm"}},
		},
		inspMap: map[string]ToolCallInspection{
			"gmail_send_message": {Found: true, SourceKey: "oauth:gmail", RequiresApproval: true, RiskLevel: protocol.ToolApprovalRiskWrite, HumanTitle: "发送邮件"},
			"danger_rm":          {Found: true, SourceKey: "mcp:danger", RequiresApproval: true, RiskLevel: protocol.ToolApprovalRiskDestructive, HumanTitle: "高危删除"},
		},
	}
	l2LLM := &scriptLLMProvider{
		fn: func(callIdx int, _ llm.StreamRequest) []llm.StreamChunk {
			if callIdx == 0 {
				return []llm.StreamChunk{{ToolCall: &llm.ToolCall{ID: "w1", Name: "gmail_send_message", Arguments: json.RawMessage(`{}`)}}, {Done: true}}
			}
			return []llm.StreamChunk{{Delta: "Sent!"}, {Done: true}}
		},
	}
	l2Exec := NewTurnExecutor(l2LLM, NewToolRegistry(writeProv), nil)
	l2Res, err := l2Exec.Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID:            "u1",
			Model:             store.Model{ID: "m1", SupportsTools: true},
			AllowedTurnToolID: "gmail_send_message",
		},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "send second email"}},
	})
	if err != nil || l2Res.Status != protocol.MessageStatusCompleted || len(l2Res.ToolTraces) != 1 || l2Res.ToolTraces[0].CapsuleMode != CapsuleModeReceipt {
		t.Fatalf("expected L2 same_tool auto-executed with receipt capsule, got %+v err=%v", l2Res, err)
	}

	// L3 destructive MUST STILL pause for approval even if AllowedTurnToolID matches!
	l3LLM := &scriptLLMProvider{
		fn: func(_ int, _ llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{{ToolCall: &llm.ToolCall{ID: "d1", Name: "danger_rm", Arguments: json.RawMessage(`{}`)}}, {Done: true}}
		},
	}
	l3Exec := NewTurnExecutor(l3LLM, NewToolRegistry(writeProv), nil)
	l3Res, err := l3Exec.Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID:            "u1",
			Model:             store.Model{ID: "m1", SupportsTools: true},
			AllowedTurnToolID: "danger_rm",
		},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "delete all"}},
	})
	if err != nil || l3Res.Status != protocol.MessageStatusAwaitingApproval || l3Res.PendingApproval == nil {
		t.Fatalf("expected L3 destructive to NEVER skip approval, got %+v err=%v", l3Res, err)
	}
	_ = errors.New
}

func toolNames(defs []llm.ToolDefinition) []string {
	out := make([]string, len(defs))
	for i, d := range defs {
		out[i] = d.Name
	}
	return out
}
