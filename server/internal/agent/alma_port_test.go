package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestResolveToolName_PrefixesCasingAndAliases(t *testing.T) {
	descs := []ToolDescriptor{
		{ID: "web_search", Definition: llm.ToolDefinition{Name: "web_search"}},
		{ID: "file_read", Definition: llm.ToolDefinition{Name: "file_read"}},
		{ID: "file_grep", Definition: llm.ToolDefinition{Name: "file_grep"}},
		{ID: "shell_exec", Definition: llm.ToolDefinition{Name: "shell_exec"}},
		{ID: "todo_write", Definition: llm.ToolDefinition{Name: "todo_write"}},
	}
	byID := make(map[string]ToolDescriptor, len(descs))
	for _, d := range descs {
		byID[d.ID] = d
	}
	catalog := &ToolCatalog{All: descs, ByID: byID}

	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"web_search", "web_search", false},
		{"default_api:web_search", "web_search", true},
		{"functions.file_read", "file_read", true},
		{"tools.file_grep", "file_grep", true},
		{"WEB-SEARCH", "web_search", true},
		{"grep", "file_grep", true},
		{"read_file", "file_read", true},
		{"bash", "shell_exec", true},
		{"todo", "todo_write", true},
		{"nonexistent_xyz", "nonexistent_xyz", false},
	}

	for _, tc := range cases {
		got, ok := ResolveToolName(tc.in, catalog)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ResolveToolName(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestRepairToolCallArguments_ComprehensiveAlmaPort(t *testing.T) {
	// 1. Relaxed JSON: invalid escapes (\d, C:\Users), raw newlines, extra trailing brace, apostrophe inside double quotes.
	def1 := llm.ToolDefinition{
		Name: "file_grep",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":   map[string]any{"type": "string"},
				"path":    map[string]any{"type": "string"},
				"glob":    map[string]any{"type": "string"},
				"recency": map[string]any{"type": "string", "enum": []string{"day", "week", "month"}},
			},
			"required": []string{"query"},
		},
	}
	raw1 := json.RawMessage(`{"pattern": "don't match \d+ line1
line2", "path": "C:\Users\zane\app", "glob": null, "recency": "WEEK"}}`)
	rep1, repaired, err := RepairToolCallArguments(raw1, def1.InputSchema)
	if err != nil || !repaired {
		t.Fatalf("expected successful repair, repaired=%v err=%v raw=%s", repaired, err, string(rep1))
	}
	var m1 map[string]any
	if err := json.Unmarshal(rep1, &m1); err != nil {
		t.Fatalf("repaired JSON invalid: %v (%s)", err, string(rep1))
	}
	if m1["query"] != "don't match \\d+ line1\nline2" {
		t.Fatalf("unexpected repaired query: %q", m1["query"])
	}
	if m1["path"] != `C:\Users\zane\app` {
		t.Fatalf("unexpected repaired path: %q", m1["path"])
	}
	if _, hasNullGlob := m1["glob"]; hasNullGlob {
		t.Fatalf("expected optional null field stripped")
	}
	if m1["recency"] != "week" {
		t.Fatalf("expected enum case corrected to 'week', got %#v", m1["recency"])
	}

	// 2. Single-quoted JSON preserves apostrophe inside double-quoted values.
	rawSQ := json.RawMessage(`{'query': 'hello', 'path': "don't_break"}`)
	repSQ, _, err := RepairToolCallArguments(rawSQ, def1.InputSchema)
	if err != nil {
		t.Fatalf("single-quoted repair failed: %v", err)
	}
	var mSQ map[string]any
	if err := json.Unmarshal(repSQ, &mSQ); err != nil || mSQ["path"] != "don't_break" {
		t.Fatalf("apostrophe corrupted: %s", string(repSQ))
	}

	// 3. Nested array items (todo_write: todos->items, content->title) and shell_exec timeout_ms->timeout_seconds + run_in_background->background.
	todoDef := llm.ToolDefinition{
		Name: "todo_write",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"items": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"id":     map[string]any{"type": "string"},
							"title":  map[string]any{"type": "string"},
							"status": map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed"}},
						},
						"required": []string{"id", "title", "status"},
					},
				},
			},
			"required": []string{"items"},
		},
	}
	repTodo, _, err := RepairToolCallArguments(json.RawMessage(`{"todos":[{"id":"1","content":"Ship V2.4","status":"IN_PROGRESS"}]}`), todoDef.InputSchema)
	if err != nil {
		t.Fatalf("todo repair failed: %v", err)
	}
	var mTodo struct {
		Items []struct {
			Title  string `json:"title"`
			Status string `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(repTodo, &mTodo); err != nil || len(mTodo.Items) != 1 || mTodo.Items[0].Title != "Ship V2.4" || mTodo.Items[0].Status != "in_progress" {
		t.Fatalf("unexpected repaired todo payload: %s", string(repTodo))
	}

	shellDef := llm.ToolDefinition{
		Name: "shell_exec",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command":         map[string]any{"type": "string"},
				"timeout_seconds": map[string]any{"type": "integer"},
				"background":      map[string]any{"type": "boolean"},
			},
			"required": []string{"command"},
		},
	}
	repShell, _, err := RepairToolCallArguments(json.RawMessage(`{"cmd":"go test ./...","timeout_ms":15000,"run_in_background":"true"}`), shellDef.InputSchema)
	if err != nil {
		t.Fatalf("shell repair failed: %v", err)
	}
	var mShell map[string]any
	_ = json.Unmarshal(repShell, &mShell)
	if mShell["command"] != "go test ./..." || mShell["timeout_seconds"] != float64(15) || mShell["background"] != true {
		t.Fatalf("unexpected repaired shell payload: %s", string(repShell))
	}

	// 4. Union schema (anyOf with integer + null) coerces stringified number cleanly.
	unionDef := llm.ToolDefinition{
		Name: "union_tool",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"limit": map[string]any{
					"anyOf": []any{
						map[string]any{"type": "integer"},
						map[string]any{"type": "null"},
					},
				},
			},
		},
	}
	repUnion, _, err := RepairToolCallArguments(json.RawMessage(`{"limit":"42"}`), unionDef.InputSchema)
	if err != nil {
		t.Fatalf("union repair failed: %v", err)
	}
	var mUnion map[string]any
	_ = json.Unmarshal(repUnion, &mUnion)
	if mUnion["limit"] != float64(42) {
		t.Fatalf("expected union stringified int coerced to 42, got %#v", mUnion["limit"])
	}
}

func TestLoopBreaker_FullResultHashAvoidsFalsePositiveAfter1KB(t *testing.T) {
	lb := NewLoopBreaker(3)
	sharedPrefix := strings.Repeat("A", 1500)
	args := json.RawMessage(`{"session_id":"sess_1"}`)

	for i := 0; i < 4; i++ {
		res := sharedPrefix + fmt.Sprintf("progress_tail_step_%d", i)
		if tripped, _ := lb.Record("shell_output", args, res, false); tripped {
			t.Fatalf("unexpected false-positive loop trip at iteration %d when output tail changed past 1KB", i)
		}
	}

	// Truly identical full outputs still trip at repeat limit (3).
	lb2 := NewLoopBreaker(3)
	same := sharedPrefix + "identical_tail"
	if tripped, _ := lb2.Record("shell_output", args, same, false); tripped {
		t.Fatal("should not trip on 1st")
	}
	if tripped, _ := lb2.Record("shell_output", args, same, false); tripped {
		t.Fatal("should not trip on 2nd")
	}
	if tripped, _ := lb2.Record("shell_output", args, same, false); !tripped {
		t.Fatal("expected trip on 3rd identical full result")
	}
}

func TestTruncateToolOutput3070_NewlineSnapAndPM228HonestyNotice(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`{"truncated":false,"complete":true,"lines":[`)
	for i := 0; i < 400; i++ {
		sb.WriteString(fmt.Sprintf("\nline_%04d_payload_%s", i, strings.Repeat("x", 100)))
	}
	sb.WriteString("\n]}")
	raw := sb.String()

	out, truncated, _ := TruncateToolOutput3070(raw, 4000, "ovf_12345678")
	if !truncated {
		t.Fatalf("expected truncation")
	}
	if !strings.Contains(out, "lines /") {
		t.Fatalf("expected omitted lines and chars count in separator, got:\n%s", out)
	}
	if !strings.Contains(out, `query="keyword"`) || !strings.Contains(out, "offset") {
		t.Fatalf("expected both search query and offset/limit hints in separator")
	}
	if !strings.Contains(out, "The output above was truncated and is NOT complete") {
		t.Fatalf("expected PM-228 non-complete honesty notice when truncated content claims complete:true / truncated:false")
	}
}

func TestOverflowManager_SearchBlobAndUserIsolation(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	mgr := NewOverflowManager(st)

	content := strings.Join([]string{
		"line 1: boot sequence started",
		"line 2: config loaded",
		"line 3: WARN slow query 420ms",
		"line 4: ERROR database connection refused",
		"line 5: retry attempt 1",
		"line 6: ERROR timeout waiting for lock",
		"line 7: shutdown complete",
	}, "\n")

	refID, err := mgr.StoreOverflow(ctx, "user-a", "bot-1", "shell_exec", content)
	if err != nil {
		t.Fatalf("store overflow: %v", err)
	}

	// Literal search with context lines.
	res, err := mgr.SearchBlob(ctx, "user-a", refID, "error", false, 1, 10)
	if err != nil {
		t.Fatalf("literal search: %v", err)
	}
	if res.MatchCount != 2 || !strings.Contains(res.Formatted, "database connection refused") || !strings.Contains(res.Formatted, "timeout waiting for lock") {
		t.Fatalf("unexpected literal search result (count=%d):\n%s", res.MatchCount, res.Formatted)
	}

	// Regex search via tool provider.
	prov := NewOverflowToolProvider(mgr)
	execRes, err := prov.Execute(ctx, ExecutionContext{UserID: "user-a", BotID: "bot-1"}, llm.ToolCall{
		ID:        "ovf-call-1",
		Name:      "read_tool_overflow",
		Arguments: json.RawMessage(fmt.Sprintf(`{"ref_id":%q,"query":"slow query \\d+ms","is_regex":true,"context_lines":0}`, refID)),
	})
	if err != nil || execRes.IsError || !strings.Contains(execRes.Content, "420ms") {
		t.Fatalf("regex search via provider failed: res=%+v err=%v", execRes, err)
	}

	// Strict multi-user isolation: user-b MUST NOT read or search user-a's overflow blob.
	if _, err := mgr.SearchBlob(ctx, "user-b", refID, "error", false, 1, 10); err == nil {
		t.Fatalf("expected cross-user SearchBlob to fail")
	}
}

func TestToolSearch_ScopeFilterSynonymsAndTimeoutConfig(t *testing.T) {
	ctx := context.Background()
	reg := NewToolRegistry(&staticTestProvider{
		name: "test_mixed",
		descs: []ToolDescriptor{
			{ID: "web_fetch", Source: ToolSourceBuiltinCloud, AlwaysLoaded: false, DisplayLabel: "抓取网页", Definition: llm.ToolDefinition{Name: "web_fetch", Description: "fetch webpage"}},
			{ID: "screen_capture", Source: ToolSourceBuiltinClient, AlwaysLoaded: false, DisplayLabel: "截取屏幕", SearchKeywords: []string{"screenshot", "截屏"}, Definition: llm.ToolDefinition{Name: "screen_capture", Description: "capture screen"}},
			{ID: "ui_chart", Source: ToolSourceBuiltinClient, AlwaysLoaded: false, DisplayLabel: "绘制图表", SearchKeywords: []string{"chart", "图表"}, Definition: llm.ToolDefinition{Name: "ui_chart", Description: "render chart"}},
			{ID: "google_calendar_list", Source: ToolSourceConnectorOAuth, AlwaysLoaded: false, DisplayLabel: "查询日历", SearchKeywords: []string{"calendar", "日历"}, Definition: llm.ToolDefinition{Name: "google_calendar_list", Description: "list calendar events"}},
		},
	})

	tsp := NewToolSearchProvider(nil, nil, nil, nil)
	tsp.SetLLMTimeout(3 * time.Second)
	if tsp.llmTimeout != 3*time.Second {
		t.Fatalf("expected configurable timeout 3s, got %v", tsp.llmTimeout)
	}
	cat := reg.BuildCatalog(ctx, ExecutionContext{
		UserID:           "u1",
		BotID:            "b1",
		AllowClientTools: true,
		ClientOnline:     true,
	})

	// Scope=client + Phase 2 Chinese synonym ("柱状图" -> ui_chart).
	resChart, err := tsp.Execute(ctx, ExecutionContext{UserID: "u1", BotID: "b1", ActiveCatalog: cat}, llm.ToolCall{
		ID:        "ts-1",
		Name:      "tool_search",
		Arguments: json.RawMessage(`{"query":"画一个柱状图","scope":"client"}`),
	})
	if err != nil || resChart.IsError || !strings.Contains(resChart.Content, "ui_chart") {
		t.Fatalf("expected ui_chart match for 柱状图 under scope=client, got %+v err=%v", resChart, err)
	}
	if strings.Contains(resChart.Content, "google_calendar_list") {
		t.Fatalf("scope=client must exclude connector tools")
	}

	// Scope=connectors excludes client/cloud tools.
	resConn, err := tsp.Execute(ctx, ExecutionContext{UserID: "u1", BotID: "b1", ActiveCatalog: cat}, llm.ToolCall{
		ID:        "ts-2",
		Name:      "tool_search",
		Arguments: json.RawMessage(`{"query":"日历","scope":"connectors"}`),
	})
	if err != nil || resConn.IsError || !strings.Contains(resConn.Content, "google_calendar_list") {
		t.Fatalf("expected google_calendar_list under scope=connectors, got %+v err=%v", resConn, err)
	}
}

type staticTestProvider struct {
	name          string
	descs         []ToolDescriptor
	precheckError string
	execCalls     atomic.Int32
}

func (p *staticTestProvider) Name() string { return p.name }
func (p *staticTestProvider) Definitions(_ context.Context, _ ExecutionContext) []llm.ToolDefinition {
	out := make([]llm.ToolDefinition, 0, len(p.descs))
	for _, d := range p.descs {
		out = append(out, d.Definition)
	}
	return out
}
func (p *staticTestProvider) Descriptors(_ context.Context, _ ExecutionContext) []ToolDescriptor {
	return p.descs
}
func (p *staticTestProvider) InspectTool(_ context.Context, _ ExecutionContext, call llm.ToolCall) ToolCallInspection {
	for _, d := range p.descs {
		if d.ID == call.Name {
			return ToolCallInspection{
				Found:         true,
				PrecheckError: p.precheckError,
			}
		}
	}
	return ToolCallInspection{}
}
func (p *staticTestProvider) Execute(_ context.Context, _ ExecutionContext, call llm.ToolCall) (ToolExecutionResult, error) {
	p.execCalls.Add(1)
	return ToolExecutionResult{Content: "ok:" + call.Name}, nil
}

func TestTurnExecutor_IrreparableJSON_RunawayAlternation_PrecheckSeq_AndTokenLimitRecovery(t *testing.T) {
	ctx := context.Background()

	// 1. Irreparable tool JSON returns structured IsError instead of calling provider, AND Prefixed tool name resolves.
	prov := &staticTestProvider{
		name: "demo",
		descs: []ToolDescriptor{
			{
				ID:           "demo_tool",
				Source:       ToolSourceBuiltinCloud,
				AlwaysLoaded: true,
				Definition: llm.ToolDefinition{
					Name:        "demo_tool",
					Description: "demo",
					InputSchema: map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}},
				},
			},
		},
	}
	reg := NewToolRegistry(prov)

	fp := llm.NewFakeProvider()
	var step atomic.Int32
	var sawStructuredBadJSONErr atomic.Bool
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		switch step.Add(1) {
		case 1:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					// Prefixed tool name with broken irreparable JSON -> should resolve name & return structured error without invoking Execute.
					{ID: "c1", Name: "default_api:demo_tool", Arguments: json.RawMessage(`<<<not json at all>>>`)},
				},
			}
		default:
			for _, m := range req.Messages {
				if m.ToolResult != nil && m.ToolResult.CallID == "c1" && m.ToolResult.IsError && strings.Contains(m.ToolResult.Content, "not a valid JSON object") {
					sawStructuredBadJSONErr.Store(true)
				}
			}
			return llm.FakeStreamStep{Chunks: []string{"fixed"}}
		}
	}

	router := llm.NewRouter(nil, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	exec := NewTurnExecutor(router, reg, nil)
	res, err := exec.Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID: "u1",
			BotID:  "b1",
			Model:  store.Model{Provider: protocol.ProviderOpenAICompat, SupportsTools: true},
		},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "run demo"}},
	})
	if err != nil || res.Status != protocol.MessageStatusCompleted {
		t.Fatalf("unexpected result: res=%+v err=%v", res, err)
	}
	if !sawStructuredBadJSONErr.Load() || prov.execCalls.Load() != 0 {
		t.Fatalf("expected structured bad JSON error without calling Execute, sawErr=%v execCalls=%d", sawStructuredBadJSONErr.Load(), prov.execCalls.Load())
	}

	// 2. Runaway abort with partial assistant text preserves strict RoleAssistant -> RoleUser alternation & includes sample.
	fpRun := llm.NewFakeProvider()
	var runStep atomic.Int32
	var sawAlternationOK atomic.Bool
	fpRun.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if runStep.Add(1) == 1 {
			return llm.FakeStreamStep{
				Chunks: []string{"部分思考正文"},
				Err: &llm.RunawayToolArgsError{
					CallID:         "c_run",
					ToolName:       "demo_tool",
					Period:         12,
					RepeatedSample: "loop_sample_",
				},
			}
		}
		n := len(req.Messages)
		if n >= 3 &&
			req.Messages[n-2].Role == llm.RoleAssistant && strings.Contains(req.Messages[n-2].Content, "部分思考正文") &&
			req.Messages[n-1].Role == llm.RoleUser && strings.Contains(req.Messages[n-1].Content, "demo_tool") && strings.Contains(req.Messages[n-1].Content, "loop_sample_") {
			sawAlternationOK.Store(true)
		}
		return llm.FakeStreamStep{Chunks: []string{"恢复完成"}}
	}
	routerRun := llm.NewRouter(nil, nil, nil)
	routerRun.RegisterProvider(protocol.ProviderOpenAICompat, fpRun)
	execRun := NewTurnExecutor(routerRun, reg, nil)
	resRun, err := execRun.Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID: "u1",
			BotID:  "b1",
			Model:  store.Model{Provider: protocol.ProviderOpenAICompat, SupportsTools: true},
		},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "go"}},
	})
	if err != nil || resRun.Status != protocol.MessageStatusCompleted || !sawAlternationOK.Load() {
		t.Fatalf("expected clean runaway recovery with RoleAssistant alternation, res=%+v err=%v altOK=%v", resRun, err, sawAlternationOK.Load())
	}

	// 3. P2-2: Single emergency token-limit recovery strips <retrieved_context> and folds old tool outputs then retries once.
	fpTok := llm.NewFakeProvider()
	var tokStep atomic.Int32
	var sawSlimmedPrompt atomic.Bool
	fpTok.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if tokStep.Add(1) == 1 {
			return llm.FakeStreamStep{Err: errors.New("prompt is too long: maximum context length exceeded")}
		}
		hasRetrieved := false
		oldFolded := false
		for _, m := range req.Messages {
			if strings.Contains(m.Content, "<retrieved_context") {
				hasRetrieved = true
			}
			if m.ToolResult != nil && m.ToolResult.CallID == "old_t" && strings.Contains(m.ToolResult.Content, "[Folded earlier tool output:") {
				oldFolded = true
			}
		}
		if !hasRetrieved && oldFolded {
			sawSlimmedPrompt.Store(true)
		}
		return llm.FakeStreamStep{Chunks: []string{"slimmed ok"}}
	}
	routerTok := llm.NewRouter(nil, nil, nil)
	routerTok.RegisterProvider(protocol.ProviderOpenAICompat, fpTok)
	execTok := NewTurnExecutor(routerTok, reg, nil)
	resTok, err := execTok.Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID: "u1",
			BotID:  "b1",
			Model:  store.Model{Provider: protocol.ProviderOpenAICompat, SupportsTools: true},
		},
		Messages: []llm.ChatMessage{
			{Role: llm.RoleUser, Content: "<retrieved_context>huge old recall</retrieved_context>\n当前问题"},
			{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "old_t", Name: "demo_tool", Content: strings.Repeat("x", 2000)}},
			{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "new_t", Name: "demo_tool", Content: "latest output"}},
		},
	})
	if err != nil || resTok.Status != protocol.MessageStatusCompleted || !sawSlimmedPrompt.Load() {
		t.Fatalf("expected single emergency token-limit recovery, res=%+v err=%v slimmed=%v", resTok, err, sawSlimmedPrompt.Load())
	}

	// 4. PrecheckError uses appendMessage so len(seqs) stays synced with len(msgs) for FoldToolOutputs.
	preProv := &staticTestProvider{
		name:          "pre_demo",
		precheckError: `{"ok":false,"error":"file_edit mismatch"}`,
		descs: []ToolDescriptor{{
			ID:           "file_edit",
			Source:       ToolSourceBuiltinClient,
			AlwaysLoaded: true,
			Definition:   llm.ToolDefinition{Name: "file_edit", Description: "edit", InputSchema: map[string]any{"type": "object"}},
		}},
	}
	regPre := NewToolRegistry(preProv)
	fpPre := llm.NewFakeProvider()
	var preStep atomic.Int32
	fpPre.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if preStep.Add(1) == 1 {
			return llm.FakeStreamStep{ToolCalls: []llm.ToolCall{{ID: "pe1", Name: "file_edit", Arguments: json.RawMessage(`{}`)}}}
		}
		return llm.FakeStreamStep{Chunks: []string{"done"}}
	}
	var seqMismatch atomic.Bool
	routerPre := llm.NewRouter(nil, nil, nil)
	routerPre.RegisterProvider(protocol.ProviderOpenAICompat, fpPre)
	execPre := NewTurnExecutor(routerPre, regPre, nil)
	_, err = execPre.Execute(ctx, TurnRequest{
		ExecCtx: ExecutionContext{
			UserID: "u1",
			BotID:  "b1",
			Model:  store.Model{Provider: protocol.ProviderOpenAICompat, SupportsTools: true},
		},
		Messages:                []llm.ChatMessage{{Role: llm.RoleUser, Content: "edit"}},
		ContextHardBudgetTokens: 8000,
		FoldToolOutputs: func(msgs []llm.ChatMessage, hardBudget int, wm int64, seqs []int64) ([]llm.ChatMessage, int, int64) {
			if len(msgs) != len(seqs) {
				seqMismatch.Store(true)
			}
			return msgs, 0, wm
		},
	})
	if err != nil || seqMismatch.Load() {
		t.Fatalf("PrecheckError broke messageSeqs alignment: err=%v mismatch=%v", err, seqMismatch.Load())
	}
}
