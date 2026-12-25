package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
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

func TestSynthesizeToolStatus_SemanticFallbacksSanitizationAndSilence(t *testing.T) {
	// PM-1 & internal silence.
	for _, silent := range []string{"memory_upsert", "memory_forget", "approval_decide"} {
		if got := SynthesizeToolStatus(silent, json.RawMessage(`{"content":"secret"}`), ToolDescriptor{}, ToolCallInspection{}); got != "" {
			t.Fatalf("expected %s to remain completely silent, got %q", silent, got)
		}
	}

	// web_search short query, long query truncation, sensitive query redaction.
	if got := SynthesizeToolStatus("web_search", json.RawMessage(`{"query":"上海天气"}`), ToolDescriptor{}, ToolCallInspection{}); got != "正在搜索「上海天气」" {
		t.Fatalf("web_search short: got %q", got)
	}
	longGot := SynthesizeToolStatus("web_search", json.RawMessage(`{"query":"这是一段非常非常非常长的中文搜索查询语句"}`), ToolDescriptor{}, ToolCallInspection{})
	if !strings.HasPrefix(longGot, "正在搜索「") || !strings.HasSuffix(longGot, "…」") {
		t.Fatalf("web_search long truncation: got %q", longGot)
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(longGot, "正在搜索「"), "」")
	if utf8.RuneCountInString(inner) > MaxStatusParamRunes {
		t.Fatalf("expected truncated param <= %d runes, got %d (%q)", MaxStatusParamRunes, utf8.RuneCountInString(inner), inner)
	}
	for _, sensitiveQ := range []string{
		`{"query":"Bearer sk-abcdef1234567890"}`,
		`{"query":"https://secret.example.com/path?token=abc"}`,
		`{"query":"api_key=123456"}`,
		`{"query":"abcdefghijklmnopqrstuvwxyz1234"}`,
	} {
		if got := SynthesizeToolStatus("web_search", json.RawMessage(sensitiveQ), ToolDescriptor{}, ToolCallInspection{}); got != "正在搜索网页" {
			t.Fatalf("expected sensitive query %s degraded to 正在搜索网页, got %q", sensitiveQ, got)
		}
	}

	// Built-ins.
	if got := SynthesizeToolStatus("web_fetch", json.RawMessage(`{"url":"https://example.com/secret?key=1"}`), ToolDescriptor{}, ToolCallInspection{}); got != "正在查阅网页资料" {
		t.Fatalf("web_fetch: got %q", got)
	}
	if got := SynthesizeToolStatus("memory_search", json.RawMessage(`{"query":"coffee"}`), ToolDescriptor{}, ToolCallInspection{}); got != "正在回忆相关记录" {
		t.Fatalf("memory_search: got %q", got)
	}
	if got := SynthesizeToolStatus("tool_search", json.RawMessage(`{"query":"calendar"}`), ToolDescriptor{}, ToolCallInspection{}); got != "正在准备所需工具" {
		t.Fatalf("tool_search: got %q", got)
	}
	if got := SynthesizeToolStatus("file_read", json.RawMessage(`{"path":"/Users/alice/private/docs/方案.md"}`), ToolDescriptor{}, ToolCallInspection{}); got != "正在查看「方案.md」" {
		t.Fatalf("file_read basename only: got %q", got)
	}
	if got := SynthesizeToolStatus("screen_capture", json.RawMessage(`{}`), ToolDescriptor{}, ToolCallInspection{}); got != "正在查看当前屏幕" {
		t.Fatalf("screen_capture: got %q", got)
	}

	// External connector uses human label, never raw English tool_id.
	if got := SynthesizeToolStatus("google_calendar_list_events", json.RawMessage(`{}`), ToolDescriptor{}, ToolCallInspection{
		DisplayStatus: "正在查看 Google 日历…",
		ServiceLabel:  "Google 日历",
	}); got != "正在查看 Google 日历" {
		t.Fatalf("connector status: got %q", got)
	}
	if got := SynthesizeToolStatus("mcp_custom_raw_tool_id", json.RawMessage(`{}`), ToolDescriptor{
		ID:          "mcp_custom_raw_tool_id",
		DomainGroup: "扩展工具",
	}, ToolCallInspection{}); got != "正在处理请求" {
		t.Fatalf("unknown raw tool should degrade to generic Chinese phrase, got %q", got)
	}
}
