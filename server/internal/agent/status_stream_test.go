package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func runParserWithChunks(initialBody bool, chunks []string) (body string, deltas []string, statuses []string, hasVisible bool) {
	var bodyBuf strings.Builder
	p := NewStatusTagParser(
		initialBody,
		func(d string) {
			deltas = append(deltas, d)
			bodyBuf.WriteString(d)
		},
		func(s string) {
			statuses = append(statuses, s)
		},
	)
	for _, c := range chunks {
		p.Feed(c)
	}
	p.Flush()
	return bodyBuf.String(), deltas, statuses, p.HasVisibleBody()
}

func splitEveryByte(s string) []string {
	out := make([]string, len(s))
	for i := 0; i < len(s); i++ {
		out[i] = s[i : i+1]
	}
	return out
}

func TestStatusTagParser_OneByteSplitAndLeadingWhitespace(t *testing.T) {
	input := "  \r\n<fairy_status>正在检查在线玩家</fairy_status>\n\n当前有 3 位玩家在线。"
	body, deltas, statuses, hasVis := runParserWithChunks(false, splitEveryByte(input))

	if !hasVis {
		t.Fatal("expected hasVisibleBody=true")
	}
	if len(statuses) != 1 || statuses[0] != "正在检查在线玩家" {
		t.Fatalf("unexpected statuses: %#v", statuses)
	}
	if body != "当前有 3 位玩家在线。" {
		t.Fatalf("unexpected body: %q", body)
	}
	for i, d := range deltas {
		if !utf8.ValidString(d) {
			t.Fatalf("delta[%d] is not valid UTF-8: %x", i, []byte(d))
		}
		if strings.Contains(d, "fairy_status") {
			t.Fatalf("delta[%d] leaked protocol tag: %q", i, d)
		}
	}
	if len(deltas) == 0 || strings.TrimSpace(deltas[0]) == "" {
		t.Fatalf("first delta must be a real visible character, got %#v", deltas)
	}
}

func TestStatusTagParser_SplitTagBoundariesAndMultipleTags(t *testing.T) {
	chunks := []string{
		"\n  ",
		"<",
		"fai",
		"ry_status>正",
		"在搜索上海天气",
		"</",
		"fairy_stat",
		"us>",
		"\n",
		"<fairy_status>正在整理天气预报</fairy_status>",
		"   \n\n",
		"上海今天晴，24°C。",
	}
	body, _, statuses, hasVis := runParserWithChunks(false, chunks)
	if !hasVis {
		t.Fatal("expected hasVisibleBody=true")
	}
	if len(statuses) != 2 || statuses[0] != "正在搜索上海天气" || statuses[1] != "正在整理天气预报" {
		t.Fatalf("expected 2 statuses, got %#v", statuses)
	}
	if body != "上海今天晴，24°C。" {
		t.Fatalf("unexpected body: %q", body)
	}
}

func TestStatusTagParser_MidBodySecondaryStatusTag(t *testing.T) {
	input := "我先帮你查一下。\n<fairy_status>正在查阅网页资料</fairy_status>\n查到了：结果如下。"
	body, _, statuses, hasVis := runParserWithChunks(false, splitEveryByte(input))
	if !hasVis {
		t.Fatal("expected hasVisibleBody=true")
	}
	if len(statuses) != 1 || statuses[0] != "正在查阅网页资料" {
		t.Fatalf("unexpected mid-body statuses: %#v", statuses)
	}
	if body != "我先帮你查一下。\n\n查到了：结果如下。" {
		t.Fatalf("unexpected mid-body text: %q", body)
	}
}

func TestStatusTagParser_NormalHTMLAndAngleBracketsPreserved(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		expect string
	}{
		{name: "math less-than", input: "if a < b && c < 10 then ok", expect: "if a < b && c < 10 then ok"},
		{name: "leading html tag", input: "<details><summary>标题</summary>内容</details>", expect: "<details><summary>标题</summary>内容</details>"},
		{name: "heart emoticon", input: "<3 Fairy", expect: "<3 Fairy"},
		{name: "partial prefix mismatch", input: "<fairy_note>keep me</fairy_note>", expect: "<fairy_note>keep me</fairy_note>"},
		{name: "double open angle before status", input: "a <<fairy_status>正在处理</fairy_status>b", expect: "a <b"},
		{name: "trailing bare less-than in body", input: "x <", expect: "x <"},
		{name: "trailing partial prefix in body", input: "value <fai", expect: "value <fai"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, _, _, hasVis := runParserWithChunks(false, splitEveryByte(tc.input))
			if !hasVis {
				t.Fatalf("expected hasVisibleBody=true for %q", tc.input)
			}
			if body != tc.expect {
				t.Fatalf("got %q, want %q", body, tc.expect)
			}
		})
	}
}

func TestStatusTagParser_UnclosedTagsAndSafetyThreshold(t *testing.T) {
	// 1. Short unclosed <fairy_status> before tool_call / EOF: must drop silently, zero leak, zero bubble.
	body, deltas, statuses, hasVis := runParserWithChunks(false, splitEveryByte("<fairy_status>正在查询日程"))
	if hasVis || body != "" || len(deltas) != 0 || len(statuses) != 0 {
		t.Fatalf("expected short unclosed status dropped silently, got body=%q deltas=%v statuses=%v hasVis=%v", body, deltas, statuses, hasVis)
	}

	// 2. Partial opening tag at EOF before visible body: must drop silently, zero leak.
	body, deltas, _, hasVis = runParserWithChunks(false, splitEveryByte("  <fairy_stat"))
	if hasVis || body != "" || len(deltas) != 0 {
		t.Fatalf("expected partial opening tag dropped silently, got body=%q deltas=%v hasVis=%v", body, deltas, hasVis)
	}

	// 3. Whitespace-only output: zero deltas, zero visible body.
	body, deltas, _, hasVis = runParserWithChunks(false, splitEveryByte("   \t\r\n  "))
	if hasVis || body != "" || len(deltas) != 0 {
		t.Fatalf("expected whitespace-only output suppressed, got body=%q deltas=%v hasVis=%v", body, deltas, hasVis)
	}

	// 4. Oversized unclosed <fairy_status> (> 64 runes) in StateLeading: breaks out without hanging,
	//    never leaks <fairy_status>, and subsequent text streams cleanly.
	longUnclosed := "<fairy_status>" + strings.Repeat("甲", 70) + "后续正文恢复输出"
	body, _, statuses, hasVis = runParserWithChunks(false, splitEveryByte(longUnclosed))
	if strings.Contains(body, "<fairy_status>") || strings.Contains(body, "</fairy_status>") {
		t.Fatalf("unclosed tag leaked into body: %q", body)
	}
	if len(statuses) != 0 {
		t.Fatalf("expected 0 statuses for unclosed tag, got %#v", statuses)
	}
	if !hasVis || !strings.Contains(body, "后续正文恢复输出") {
		t.Fatalf("expected stream to recover after safety limit without hanging, got hasVis=%v body=%q", hasVis, body)
	}

	// 5. Oversized unclosed <fairy_status> in StateBodyStreaming: breaks out, replays non-tag content, never leaks tag.
	midLong := "前面正文。" + "<fairy_status>" + strings.Repeat("乙", 70) + "尾部继续"
	body, _, _, _ = runParserWithChunks(false, splitEveryByte(midLong))
	if strings.Contains(body, "<fairy_status>") {
		t.Fatalf("unclosed mid-body tag leaked: %q", body)
	}
	if !strings.HasPrefix(body, "前面正文。") || !strings.HasSuffix(body, "尾部继续") {
		t.Fatalf("expected mid-body safety replay to preserve surrounding prose, got %q", body)
	}

	// 6. Exact 64-rune status properly closed MUST still succeed (not prematurely aborted by </fairy_status> length).
	exact64 := "<fairy_status>" + strings.Repeat("好", 64) + "</fairy_status>正文"
	body, _, statuses, _ = runParserWithChunks(false, splitEveryByte(exact64))
	if len(statuses) != 1 || utf8.RuneCountInString(statuses[0]) != MaxStatusDisplayRunes {
		t.Fatalf("expected 64-rune closed status sanitized to %d runes, got %#v", MaxStatusDisplayRunes, statuses)
	}
	if body != "正文" {
		t.Fatalf("expected body=正文, got %q", body)
	}
}

func TestToolBatchNeverSynthesizesToolStatus(t *testing.T) {
	toolProv := &catalogStubProvider{
		name: "search_prov",
		descs: []ToolDescriptor{{
			ID:           "web_search",
			AlwaysLoaded: true,
			RunningLabel: "正在联网搜索…",
			DomainGroup:  "联网搜索",
			Definition: llm.ToolDefinition{
				Name:        "web_search",
				InputSchema: map[string]any{"type": "object"},
			},
		}},
	}
	reg := NewToolRegistry(toolProv)

	// Case 1: Model invokes web_search WITHOUT emitting <fairy_status> -> server MUST emit zero SSEEventStatus.
	var statusesNoTag []string
	llmNoTag := newStepLLM(
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{
					ID:        "tc_ws_1",
					Name:      "web_search",
					Arguments: json.RawMessage(`{"query":"上海天气"}`),
				}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{
				{Delta: "上海今天晴。"},
				{Done: true},
			}
		},
	)
	exec := NewTurnExecutor(llmNoTag, reg, nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx: ExecutionContext{
			UserID: "u1",
			BotID:  "b1",
			Model:  store.Model{SupportsTools: true},
		},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "上海天气怎么样"}},
		OnEvent: func(evt AgentEvent) {
			if evt.Type == protocol.SSEEventStatus {
				if p, ok := evt.Data.(protocol.SSEStatusPayload); ok && p.Text != "" {
					statusesNoTag = append(statusesNoTag, p.Text)
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Content != "上海今天晴。" {
		t.Fatalf("unexpected content: %q", res.Content)
	}
	if len(statusesNoTag) != 0 {
		t.Fatalf("expected zero synthesized SSEEventStatus when model emits no <fairy_status>, got %#v", statusesNoTag)
	}

	// Case 2: Model explicitly emits <fairy_status> -> forwarded verbatim after sanitization.
	var statusesWithTag []string
	llmWithTag := newStepLLM(
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{
				{Delta: "<fairy_status>正在查上海今天的天气</fairy_status>"},
				{ToolCall: &llm.ToolCall{
					ID:        "tc_ws_2",
					Name:      "web_search",
					Arguments: json.RawMessage(`{"query":"上海天气"}`),
				}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{
				{Delta: "上海今天晴，24°C。"},
				{Done: true},
			}
		},
	)
	exec2 := NewTurnExecutor(llmWithTag, reg, nil)
	if _, err := exec2.Execute(context.Background(), TurnRequest{
		ExecCtx: ExecutionContext{
			UserID: "u1",
			BotID:  "b1",
			Model:  store.Model{SupportsTools: true},
		},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "上海天气怎么样"}},
		OnEvent: func(evt AgentEvent) {
			if evt.Type == protocol.SSEEventStatus {
				if p, ok := evt.Data.(protocol.SSEStatusPayload); ok && p.Text != "" {
					statusesWithTag = append(statusesWithTag, p.Text)
				}
			}
		},
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(statusesWithTag) != 1 || statusesWithTag[0] != "正在查上海今天的天气" {
		t.Fatalf("expected exactly 1 model-emitted status, got %#v", statusesWithTag)
	}
}

func TestStatusTagParserSanitizesAndDropsMalformed(t *testing.T) {
	if !IsSilentStatusTool(ToolNameSendMessage) {
		t.Fatalf("expected send_message to be silent status tool")
	}

	// Sensitive tokens, URLs, and raw snake_case tool IDs must be dropped by SanitizeStatusText.
	for _, bad := range []string{
		"https://secret.example.com/path?token=abc",
		"Bearer sk-abcdef1234567890",
		"api_key=123456",
		"web_search",
		"gmail_list_messages",
		`{"raw":"json"}`,
	} {
		if got := SanitizeStatusText(bad); got != "" {
			t.Fatalf("expected SanitizeStatusText(%q) to drop sensitive/raw text, got %q", bad, got)
		}
	}

	// Overlong valid Chinese status is bounded to <= MaxStatusDisplayRunes (24).
	longStatus := "正在仔细核对并整理你上周发送的多份项目季度财务数据报表"
	got := SanitizeStatusText(longStatus)
	if got == "" || utf8.RuneCountInString(got) > MaxStatusDisplayRunes {
		t.Fatalf("expected bounded status <= %d runes, got %q (%d)", MaxStatusDisplayRunes, got, utf8.RuneCountInString(got))
	}

	// Malformed unclosed status tag is dropped silently without leaking tag text.
	body, _, statuses, _ := runParserWithChunks(false, splitEveryByte("<fairy_status>未闭合状态"))
	if body != "" || len(statuses) != 0 {
		t.Fatalf("expected malformed unclosed tag dropped silently, got body=%q statuses=%#v", body, statuses)
	}
}
