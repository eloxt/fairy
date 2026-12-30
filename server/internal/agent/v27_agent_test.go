package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV27_CoreSlot9_ApprovalDecideAndLargeMCPGuard(t *testing.T) {
	if MaxAlwaysLoadedCore != 11 {
		t.Fatalf("expected MaxAlwaysLoadedCore=11, got %d", MaxAlwaysLoadedCore)
	}

	// Build a large remote MCP server (> 12 tools) + core tools including approval_decide.
	var mcpDescs []ToolDescriptor
	for i := 1; i <= 15; i++ {
		id := fmt.Sprintf("mcp_bigsrv_op_%02d", i)
		var comps []string
		if i == 1 {
			comps = []string{"mcp_bigsrv_op_02", "mcp_bigsrv_op_03"}
		}
		mcpDescs = append(mcpDescs, ToolDescriptor{
			ID:             id,
			Source:         ToolSourceRemoteMCP,
			SourceKey:      "mcp:bigsrv",
			DomainGroup:    "mcp:bigsrv",
			CompanionTools: comps,
			AlwaysLoaded:   false,
			Definition: llm.ToolDefinition{
				Name:        id,
				Description: fmt.Sprintf("Big MCP server operation %d for analytics", i),
			},
		})
	}
	coreProv := &catalogStubProvider{
		name: "core",
		descs: []ToolDescriptor{
			{ID: "tool_search", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "tool_search"}},
			{ID: "read_tool_overflow", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "read_tool_overflow"}},
			{ID: "memory_search", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "memory_search"}},
			{ID: "memory_upsert", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "memory_upsert"}},
			{ID: "memory_forget", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "memory_forget"}},
			{ID: "web_search", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "web_search"}},
			{ID: "ask_user_question", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "ask_user_question"}},
			{ID: "todo_write", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "todo_write"}},
			{ID: "approval_decide", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "approval_decide"}},
		},
	}
	mcpProv := &catalogStubProvider{name: "big_mcp", descs: mcpDescs}
	reg := NewToolRegistry(coreProv, mcpProv)

	// ClientOnline=false must NOT hide catalog tools (KV cache stability).
	cat := reg.BuildCatalog(context.Background(), ExecutionContext{
		UserID:           "u1",
		BotID:            "b1",
		AllowClientTools: true,
		ClientOnline:     false,
		Model:            store.Model{SupportsTools: true},
	})
	if len(cat.CoreIDs) != 9 {
		t.Fatalf("expected all 9 core tools loaded, got %d: %v", len(cat.CoreIDs), cat.CoreIDs)
	}
	if cat.CoreIDs[8] != "approval_decide" {
		t.Fatalf("expected approval_decide in canonical slot 9, got %q", cat.CoreIDs[8])
	}
	if !cat.IsLargeMCPServer("mcp:bigsrv") {
		t.Fatalf("expected mcp:bigsrv (15 tools > 12) flagged as large MCP server")
	}

	// ExpandCompanions must NOT auto-expand all 15 tools of a large MCP server.
	expanded := cat.ExpandCompanions([]string{"mcp_bigsrv_op_01"})
	if len(expanded) != 1 || expanded[0] != "mcp_bigsrv_op_01" {
		t.Fatalf("expected large MCP server NOT to bulk-expand companions, got %v", expanded)
	}

	// Broad lexical query matching the server domain must cap / avoid dumping all 15 tools,
	// while explicit single tool name match returns that exact tool.
	tsProv := &ToolSearchProvider{}
	exactHits, _ := tsProv.lexicalSearch(cat, cat.DeferredIDs, "mcp_bigsrv_op_07", 5)
	if len(exactHits) == 0 || exactHits[0] != "mcp_bigsrv_op_07" {
		t.Fatalf("expected exact match for mcp_bigsrv_op_07, got %v", exactHits)
	}
	broadHits, _ := tsProv.lexicalSearch(cat, cat.DeferredIDs, "bigsrv analytics", 15)
	if len(broadHits) > 1 {
		t.Fatalf("expected large MCP server guarded against broad bulk expansion, got %d hits: %v", len(broadHits), broadHits)
	}
}

func TestV27_PromptCacheKey_StableWithoutSegmentID(t *testing.T) {
	k1 := computePromptCacheKey("user-1", "bot-1")
	k2 := computePromptCacheKey("user-1", "bot-1")
	kOtherBot := computePromptCacheKey("user-1", "bot-2")
	kOtherUser := computePromptCacheKey("user-2", "bot-1")

	if !strings.HasPrefix(k1, "fairy_") || len(k1) != len("fairy_")+24 {
		t.Fatalf("unexpected cache key format: %q", k1)
	}
	if k1 != k2 {
		t.Fatalf("expected deterministic cache key, got %q vs %q", k1, k2)
	}
	if k1 == kOtherBot || k1 == kOtherUser {
		t.Fatalf("expected distinct cache keys across tenants/bots: %q / %q / %q", k1, kOtherBot, kOtherUser)
	}
}

func TestV27_ForceFinalStep_PreservesToolsSetsToolChoiceNoneAndIgnoresToolCalls(t *testing.T) {
	repeatProv := &catalogStubProvider{
		name: "loop_prov",
		descs: []ToolDescriptor{{
			ID: "echo_tool", AlwaysLoaded: true,
			Definition: llm.ToolDefinition{Name: "echo_tool"},
		}},
		onExec: func(_ llm.ToolCall) (ToolExecutionResult, error) {
			return ToolExecutionResult{Content: "identical_output"}, nil
		},
	}

	var (
		step0ToolsHash string
		step3ToolsHash string
		step3Choice    string
		step3CallCount atomic.Int32
	)
	loopLLM := &scriptLLMProvider{
		fn: func(callIdx int, req llm.StreamRequest) []llm.StreamChunk {
			fp := ComputePrefixFingerprint(req.Tools, req.SystemPrefix, req.Messages)
			if callIdx == 0 {
				step0ToolsHash = fp.ToolsHash
			}
			if callIdx < 3 {
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: fmt.Sprintf("c%d", callIdx), Name: "echo_tool", Arguments: json.RawMessage(`{"x":1}`)}},
					{Done: true},
				}
			}
			step3CallCount.Add(1)
			step3ToolsHash = fp.ToolsHash
			step3Choice = req.ToolChoice
			// Even if an upstream model ignores tool_choice="none" and emits a tool call + text,
			// V2.7 TurnExecutor MUST ignore the tool call and finish cleanly without executing it!
			return []llm.StreamChunk{
				{Delta: "Converged answer."},
				{ToolCall: &llm.ToolCall{ID: "ignored_call", Name: "echo_tool", Arguments: json.RawMessage(`{"x":1}`)}},
				{Done: true},
			}
		},
	}

	exec := NewTurnExecutor(loopLLM, NewToolRegistry(repeatProv), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:  ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{ID: "m1", SupportsTools: true}},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "do something"}},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Status != protocol.MessageStatusCompleted || res.Content != "Converged answer." {
		t.Fatalf("expected clean converged completion, got status=%s content=%q", res.Status, res.Content)
	}
	if step0ToolsHash == "" || step3ToolsHash != step0ToolsHash {
		t.Fatalf("forceFinalStep MUST preserve byte-identical tools[]! step0=%q step3=%q", step0ToolsHash, step3ToolsHash)
	}
	if step3Choice != "none" {
		t.Fatalf("forceFinalStep MUST set ToolChoice=none, got %q", step3Choice)
	}
	if step3CallCount.Load() != 1 {
		t.Fatalf("expected exactly 1 final convergence step (no re-loop on ignored tool call), got %d", step3CallCount.Load())
	}
}

func TestV27_FreezeToolExpansion_BlocksSelfHealAllowsExplicitToolSearch(t *testing.T) {
	defProv := &catalogStubProvider{
		name: "deferred_prov",
		descs: []ToolDescriptor{
			{
				ID: "tool_search", Source: ToolSourceBuiltinServer, AlwaysLoaded: true,
				Definition: llm.ToolDefinition{Name: "tool_search"},
			},
			{
				ID: "calendar_list", Source: ToolSourceConnectorOAuth, DomainGroup: "connectors", AlwaysLoaded: false,
				Definition: llm.ToolDefinition{Name: "calendar_list", Description: "List Google Calendar events"},
			},
		},
		onExec: func(call llm.ToolCall) (ToolExecutionResult, error) {
			if call.Name == "tool_search" {
				return ToolExecutionResult{
					Content:          `{"activated":["calendar_list"]}`,
					ActivatedToolIDs: []string{"calendar_list"},
				}, nil
			}
			return ToolExecutionResult{Content: "events: standup at 10am"}, nil
		},
	}

	// Case A: FreezeToolExpansion=true blocks implicit self-heal on unloaded calendar_list.
	var step1HasCalendarAfterSelfHeal bool
	var selfHealErrContent string
	llmA := &scriptLLMProvider{
		fn: func(callIdx int, req llm.StreamRequest) []llm.StreamChunk {
			if callIdx == 0 {
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "sh1", Name: "calendar_list", Arguments: json.RawMessage(`{}`)}},
					{Done: true},
				}
			}
			for _, td := range req.Tools {
				if td.Name == "calendar_list" {
					step1HasCalendarAfterSelfHeal = true
				}
			}
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil && m.ToolResult.CallID == "sh1" {
					selfHealErrContent = m.ToolResult.Content
				}
			}
			return []llm.StreamChunk{{Delta: "done"}, {Done: true}}
		},
	}
	execA := NewTurnExecutor(llmA, NewToolRegistry(defProv), nil)
	if _, err := execA.Execute(context.Background(), TurnRequest{
		ExecCtx:             ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{ID: "m1", SupportsTools: true}},
		Messages:            []llm.ChatMessage{{Role: llm.RoleUser, Content: "check calendar"}},
		FreezeToolExpansion: true,
	}); err != nil {
		t.Fatalf("Case A Execute: %v", err)
	}
	if step1HasCalendarAfterSelfHeal {
		t.Fatalf("FreezeToolExpansion=true MUST block implicit self-heal from mutating req.Tools")
	}
	if !strings.Contains(selfHealErrContent, "tool_search") {
		t.Fatalf("expected frozen self-heal refusal to instruct calling tool_search, got %q", selfHealErrContent)
	}

	// Case B (Owner Option A #5): FreezeToolExpansion=true MUST still allow explicit tool_search ActivatedToolIDs!
	var step1HasCalendarAfterExplicitSearch bool
	llmB := &scriptLLMProvider{
		fn: func(callIdx int, req llm.StreamRequest) []llm.StreamChunk {
			if callIdx == 0 {
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "ts1", Name: "tool_search", Arguments: json.RawMessage(`{"query":"calendar"}`)}},
					{Done: true},
				}
			}
			for _, td := range req.Tools {
				if td.Name == "calendar_list" {
					step1HasCalendarAfterExplicitSearch = true
				}
			}
			return []llm.StreamChunk{{Delta: "calendar loaded"}, {Done: true}}
		},
	}
	execB := NewTurnExecutor(llmB, NewToolRegistry(defProv), nil)
	resB, err := execB.Execute(context.Background(), TurnRequest{
		ExecCtx:             ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{ID: "m1", SupportsTools: true}},
		Messages:            []llm.ChatMessage{{Role: llm.RoleUser, Content: "search calendar tool"}},
		FreezeToolExpansion: true,
	})
	if err != nil {
		t.Fatalf("Case B Execute: %v", err)
	}
	if !step1HasCalendarAfterExplicitSearch {
		t.Fatalf("Owner Option A #5: explicit tool_search MUST expand req.Tools even when FreezeToolExpansion=true")
	}
	foundLoaded := false
	for _, id := range resB.LoadedTools {
		if id == "calendar_list" {
			foundLoaded = true
		}
	}
	if !foundLoaded {
		t.Fatalf("expected calendar_list persisted in LoadedTools, got %v", resB.LoadedTools)
	}
}

func TestV27_PrefixDiagCache_LRUDiffAndMultiStepToolSteps(t *testing.T) {
	toolsA := []llm.ToolDefinition{{Name: "tool_a"}}
	toolsB := []llm.ToolDefinition{{Name: "tool_a"}, {Name: "tool_b"}}
	msgs1 := []llm.ChatMessage{
		{Role: llm.RoleUser, Content: "hello", Parts: []llm.ContentPart{
			{Type: llm.ContentPartText, Text: "hello"},
			{Type: llm.ContentPartImage, MIMEType: "image/png", Data: []byte("imgbytes")},
		}},
	}
	msgs2Append := append(append([]llm.ChatMessage(nil), msgs1...), llm.ChatMessage{Role: llm.RoleAssistant, Content: "hi"})
	msgs2Mutated := []llm.ChatMessage{
		{Role: llm.RoleUser, Content: "hello mutated"},
		{Role: llm.RoleAssistant, Content: "hi"},
	}

	fp1 := ComputePrefixFingerprint(toolsA, "sys-1", msgs1)
	if fp1.ImageCount != 1 || fp1.EstimatedTokens < AgentTokensPerImage {
		t.Fatalf("expected 1 image counted as 1600 tokens, got count=%d est=%d", fp1.ImageCount, fp1.EstimatedTokens)
	}
	fpAppend := ComputePrefixFingerprint(toolsA, "sys-1", msgs2Append)
	if diff := DiffPrefixFingerprint(fp1, fpAppend); diff != "none" {
		t.Fatalf("expected append-only diff=none, got %q", diff)
	}
	if diff := DiffPrefixFingerprint(fp1, ComputePrefixFingerprint(toolsB, "sys-1", msgs2Append)); diff != "tools" {
		t.Fatalf("expected diff=tools, got %q", diff)
	}
	if diff := DiffPrefixFingerprint(fp1, ComputePrefixFingerprint(toolsA, "sys-2", msgs2Append)); diff != "system" {
		t.Fatalf("expected diff=system, got %q", diff)
	}
	if diff := DiffPrefixFingerprint(fp1, ComputePrefixFingerprint(toolsA, "sys-1", msgs2Mutated)); diff != "msg[0]" {
		t.Fatalf("expected diff=msg[0], got %q", diff)
	}
	if diff := DiffPrefixFingerprint(fpAppend, fp1); diff != "msg_shrunk" {
		t.Fatalf("expected diff=msg_shrunk, got %q", diff)
	}

	// Bounded LRU cache eviction + thread safety.
	cache := NewPrefixDiagCache(2)
	cache.Set("u1", "b1", fp1)
	cache.Set("u1", "b2", fpAppend)
	// Touch (u1, b1) so (u1, b2) becomes LRU.
	if _, ok := cache.Get("u1", "b1"); !ok {
		t.Fatalf("expected (u1,b1) hit")
	}
	cache.Set("u1", "b3", fp1)
	if _, ok := cache.Get("u1", "b2"); ok {
		t.Fatalf("expected LRU entry (u1,b2) evicted")
	}
	if _, ok := cache.Get("u1", "b1"); !ok {
		t.Fatalf("expected recently touched (u1,b1) retained")
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				cache.Set("u-conc", fmt.Sprintf("b-%d", (id+j)%4), fp1)
				_, _ = cache.Get("u-conc", fmt.Sprintf("b-%d", id%4))
			}
		}(i)
	}
	wg.Wait()

	// Verify multi-step ToolSteps collection sanitizes inline images into placeholder text.
	imgProv := &catalogStubProvider{
		name: "img_tool_prov",
		descs: []ToolDescriptor{{
			ID: "screen_shot", AlwaysLoaded: true,
			Definition: llm.ToolDefinition{Name: "screen_shot"},
		}},
		onExec: func(_ llm.ToolCall) (ToolExecutionResult, error) {
			return ToolExecutionResult{
				Content: "captured screen",
				Images:  []llm.ContentPart{{Type: llm.ContentPartImage, MIMEType: "image/png", Data: []byte("raw-png-secret-bytes")}},
			}, nil
		},
	}
	stepLLM := &scriptLLMProvider{
		fn: func(callIdx int, _ llm.StreamRequest) []llm.StreamChunk {
			if callIdx == 0 {
				return []llm.StreamChunk{
					{Delta: "Let me look."},
					{ToolCall: &llm.ToolCall{ID: "call-img-1", Name: "screen_shot", Arguments: json.RawMessage(`{}`)}},
					{Done: true},
				}
			}
			return []llm.StreamChunk{{Delta: "I see your desktop."}, {Done: true}}
		},
	}
	exec := NewTurnExecutor(stepLLM, NewToolRegistry(imgProv), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{ID: "m1", SupportsTools: true}},
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "capture"}},
		PrefixDiagCache: cache,
	})
	if err != nil {
		t.Fatalf("Execute multi-step: %v", err)
	}
	if len(res.ToolSteps) != 1 || len(res.ToolSteps[0].ToolCalls) != 1 || len(res.ToolSteps[0].ToolResults) != 1 {
		t.Fatalf("expected 1 persisted ToolStep with 1 call & 1 result, got %+v", res.ToolSteps)
	}
	trContent := res.ToolSteps[0].ToolResults[0].Content
	if strings.Contains(trContent, "raw-png-secret-bytes") || !strings.Contains(trContent, "image") {
		t.Fatalf("expected image sanitized to placeholder in ToolSteps, got %q", trContent)
	}
}
