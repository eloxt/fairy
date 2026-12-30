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
	if overview := cat.RenderCapabilityOverview(); !strings.Contains(overview, "[Available Capabilities]") {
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

	// 3. 3-repeat LoopBreaker keeps Tools intact (V2.7 KV cache) and sets ToolChoice="none" on step 4.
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
	var fourthStepToolChoice string
	loopLLM := &scriptLLMProvider{
		fn: func(callIdx int, req llm.StreamRequest) []llm.StreamChunk {
			if callIdx < 3 {
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: fmt.Sprintf("c%d", callIdx), Name: "echo_tool", Arguments: json.RawMessage(`{"a":1,"b":2}`)}},
					{Done: true},
				}
			}
			fourthStepTools = len(req.Tools)
			fourthStepToolChoice = req.ToolChoice
			return []llm.StreamChunk{{Delta: "Stopped looping."}, {Done: true}}
		},
	}
	loopExec := NewTurnExecutor(loopLLM, NewToolRegistry(repeatProv), nil)
	loopRes, err := loopExec.Execute(ctx, TurnRequest{
		ExecCtx:  ExecutionContext{UserID: "u1", Model: store.Model{ID: "m1", SupportsTools: true}},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "loop"}},
	})
	if err != nil || loopRes.Status != protocol.MessageStatusCompleted || fourthStepTools != 1 || fourthStepToolChoice != "none" {
		t.Fatalf("expected loop breaker to preserve Tools=1 with ToolChoice=none on step 4, got status=%v fourthStepTools=%d choice=%q err=%v", loopRes.Status, fourthStepTools, fourthStepToolChoice, err)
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

func TestP1_4_ToolSearchRoutesToDisabledAuxExtractModelAndP2_3_LimitCacheKey(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()

	// 1 enabled main model + 1 disabled auxiliary chat model configured as extract_model_id.
	mainMod, err := st.CreateModel(ctx, store.Model{
		ID:              "m-main",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Main",
		SupportsTools:   true,
		IsEnabled:       true,
		IsDefault:       true,
	})
	if err != nil {
		t.Fatalf("create main model: %v", err)
	}
	auxMod, err := st.CreateModel(ctx, store.Model{
		ID:              "m-aux",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-mini",
		DisplayName:     "Aux Router",
		SupportsTools:   false,
		IsEnabled:       false, // hidden from user selector, dedicated aux model!
	})
	if err != nil {
		t.Fatalf("create aux model: %v", err)
	}
	rawAuxID, _ := json.Marshal(auxMod.ID)
	if _, err := st.SetSetting(ctx, "extract_model_id", rawAuxID); err != nil {
		t.Fatalf("set extract_model_id: %v", err)
	}

	var usedModelIDs []string
	router := llm.NewRouter(st, usage.NewService(st), nil)
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		usedModelIDs = append(usedModelIDs, req.Model.ID)
		return llm.FakeStreamStep{
			Chunks: []string{`{"tool_ids":["gmail_send_message","gmail_search_messages","gmail_get_message"]}`},
			Usage:  llm.TokenUsage{InputTokens: 20, OutputTokens: 10},
		}
	}
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)

	cache := realtime.NewMemoryStateCache()
	tsProv := NewToolSearchProvider(st, router, cache, usage.NewService(st))
	gmailProv := &catalogStubProvider{
		name: "ext",
		descs: []ToolDescriptor{
			{ID: "gmail_send_message", SourceKey: "oauth:gmail", Definition: llm.ToolDefinition{Name: "gmail_send_message", Description: "send email"}},
			{ID: "gmail_search_messages", SourceKey: "oauth:gmail", Definition: llm.ToolDefinition{Name: "gmail_search_messages", Description: "search email"}},
			{ID: "gmail_get_message", SourceKey: "oauth:gmail", Definition: llm.ToolDefinition{Name: "gmail_get_message", Description: "read email"}},
		},
	}
	reg := NewToolRegistry(tsProv, gmailProv)
	execCtx := ExecutionContext{
		UserID: "u1",
		BotID:  "b1",
		Model:  mainMod,
	}
	execCtx.ActiveCatalog = reg.BuildCatalog(ctx, execCtx)

	// P1-4 + P2-3: First call with limit=1 must route to disabled aux model (m-aux) and return 1 tool.
	res1, err := tsProv.Execute(ctx, execCtx, llm.ToolCall{
		ID:        "ts-1",
		Name:      "tool_search",
		Arguments: json.RawMessage(`{"query":"email","limit":1}`),
	})
	if err != nil || res1.IsError {
		t.Fatalf("tool_search limit=1 failed: res=%+v err=%v", res1, err)
	}
	if len(usedModelIDs) != 1 || usedModelIDs[0] != auxMod.ID {
		t.Fatalf("P1-4: expected tool_search to route to disabled aux model %q, got %v", auxMod.ID, usedModelIDs)
	}
	if len(res1.ActivatedToolIDs) != 1 {
		t.Fatalf("expected 1 tool for limit=1, got %v", res1.ActivatedToolIDs)
	}

	// P2-3: Second call with same query and limit=6 MUST NOT hit the stale limit=1 cache entry!
	res2, err := tsProv.Execute(ctx, execCtx, llm.ToolCall{
		ID:        "ts-2",
		Name:      "tool_search",
		Arguments: json.RawMessage(`{"query":"email","limit":6}`),
	})
	if err != nil || res2.IsError {
		t.Fatalf("tool_search limit=6 failed: res=%+v err=%v", res2, err)
	}
	if len(res2.ActivatedToolIDs) < 3 {
		t.Fatalf("P2-3: expected limit=6 to bypass limit=1 cache and return 3 tools, got %v", res2.ActivatedToolIDs)
	}
}

func TestP2_5_ReadToolOverflowNormalizesNegativeOffset(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	mgr := NewOverflowManager(st)
	refID, err := mgr.StoreOverflow(ctx, "u1", "b1", "web_fetch", "0123456789abcdefghij")
	if err != nil {
		t.Fatalf("StoreOverflow: %v", err)
	}
	prov := NewOverflowToolProvider(mgr)
	res, err := prov.Execute(ctx, ExecutionContext{UserID: "u1", BotID: "b1"}, llm.ToolCall{
		ID:        "ovf-neg",
		Name:      "read_tool_overflow",
		Arguments: json.RawMessage(fmt.Sprintf(`{"ref_id":%q,"offset":-10,"limit":5}`, refID)),
	})
	if err != nil || res.IsError {
		t.Fatalf("read_tool_overflow failed: res=%+v err=%v", res, err)
	}
	if !strings.Contains(res.Content, "offset=0..5") || !strings.Contains(res.Content, "01234") {
		t.Fatalf("P2-5: expected negative offset normalized to offset=0..5, got:\n%s", res.Content)
	}
	if strings.Contains(res.Content, "offset=-10") || strings.Contains(res.Summary, "offset=-10") {
		t.Fatalf("P2-5: unexpected negative offset leaked in output/summary: %q / %q", res.Content, res.Summary)
	}
}

func TestP2_9_RepairScalarToArrayAndLoopBreakerVolatileJSON(t *testing.T) {
	// 1. RepairToolCallArguments wraps scalar into single-element array when schema expects array.
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"tags": map[string]any{"type": "array"},
			"ids":  map[string]any{"type": "array"},
		},
	}
	repaired, didRepair, err := RepairToolCallArguments(json.RawMessage(`{"tags":"urgent","ids":42}`), schema)
	if err != nil || !didRepair {
		t.Fatalf("expected scalar-to-array repair, didRepair=%v err=%v raw=%s", didRepair, err, string(repaired))
	}
	var parsed map[string]any
	if err := json.Unmarshal(repaired, &parsed); err != nil {
		t.Fatalf("unmarshal repaired: %v", err)
	}
	tags, ok := parsed["tags"].([]any)
	if !ok || len(tags) != 1 || tags[0] != "urgent" {
		t.Fatalf("P2-9: expected tags=[\"urgent\"], got %#v", parsed["tags"])
	}
	ids, ok := parsed["ids"].([]any)
	if !ok || len(ids) != 1 || ids[0] != float64(42) {
		t.Fatalf("P2-9: expected ids=[42], got %#v", parsed["ids"])
	}

	// 2. LoopBreaker strips volatile JSON keys (timestamp, duration_ms, request_id, trace_id) and trips on 3rd failure.
	lb := NewLoopBreaker(3)
	for i := 1; i <= 3; i++ {
		resJSON := fmt.Sprintf(`{"error":"upstream 502","timestamp":"2026-12-25T06:00:0%dZ","duration_ms":%d,"request_id":"req-%d","meta":{"trace_id":"tr-%d"}}`, i, 100+i*17, i, i*9)
		tripped, count := lb.Record("web_fetch", json.RawMessage(`{"url":"https://a.test"}`), resJSON, true)
		if i < 3 && tripped {
			t.Fatalf("should not trip on attempt %d", i)
		}
		if i == 3 && (!tripped || count != 3) {
			t.Fatalf("P2-9: expected LoopBreaker to strip volatile JSON keys and trip at 3, got tripped=%v count=%d", tripped, count)
		}
	}
}

func TestP1_3_AgentUnattendedAndShellExecNeverSkipApproval(t *testing.T) {
	ctx := context.Background()
	writeProv := &catalogStubProvider{
		name: "write_prov",
		descs: []ToolDescriptor{
			{ID: "gmail_send_message", AlwaysLoaded: true, RiskLevel: RiskL2Write, CapsuleMode: CapsuleModeApproval, Definition: llm.ToolDefinition{Name: "gmail_send_message"}},
			{ID: "shell_exec", AlwaysLoaded: true, RiskLevel: RiskL2Write, CapsuleMode: CapsuleModeApproval, Definition: llm.ToolDefinition{Name: "shell_exec"}},
		},
		inspMap: map[string]ToolCallInspection{
			"gmail_send_message": {Found: true, SourceKey: "oauth:gmail", RequiresApproval: true, RiskLevel: protocol.ToolApprovalRiskWrite, HumanTitle: "发送邮件"},
			"shell_exec":         {Found: true, SourceKey: "local:shell", RequiresApproval: true, RiskLevel: protocol.ToolApprovalRiskWrite, HumanTitle: "执行命令"},
		},
	}

	// 1. Scheduled/Unattended run MUST pause even when AllowedTurnToolID matches L2 write tool.
	schedLLM := &scriptLLMProvider{
		fn: func(_ int, _ llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{{ToolCall: &llm.ToolCall{ID: "s1", Name: "gmail_send_message", Arguments: json.RawMessage(`{}`)}}, {Done: true}}
		},
	}
	resSched, err := NewTurnExecutor(schedLLM, NewToolRegistry(writeProv), nil).Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID:            "u1",
			Model:             store.Model{ID: "m1", SupportsTools: true},
			IsScheduled:       true,
			Unattended:        true,
			AllowedTurnToolID: "gmail_send_message",
		},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "scheduled send"}},
	})
	if err != nil || resSched.Status != protocol.MessageStatusAwaitingApproval {
		t.Fatalf("P1-3: scheduled run MUST NOT skip approval via AllowedTurnToolID, got status=%v err=%v", resSched.Status, err)
	}

	// 2. shell_exec MUST pause even when AllowedTurnToolID matches and RiskLevel is write.
	shLLM := &scriptLLMProvider{
		fn: func(_ int, _ llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{{ToolCall: &llm.ToolCall{ID: "sh1", Name: "shell_exec", Arguments: json.RawMessage(`{"cmd":"ls"}`)}}, {Done: true}}
		},
	}
	resShell, err := NewTurnExecutor(shLLM, NewToolRegistry(writeProv), nil).Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID:            "u1",
			Model:             store.Model{ID: "m1", SupportsTools: true},
			AllowedTurnToolID: "shell_exec",
		},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "run shell"}},
	})
	if err != nil || resShell.Status != protocol.MessageStatusAwaitingApproval {
		t.Fatalf("P1-3: shell_exec MUST NOT skip approval via AllowedTurnToolID, got status=%v err=%v", resShell.Status, err)
	}
}
