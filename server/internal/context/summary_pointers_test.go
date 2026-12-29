package context

import (
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV214_StripReasoningScratchpad(t *testing.T) {
	raw := `<analysis>
Let me inspect the turns carefully...
Internal note: drop older chatter.
</analysis>

<THINKING>step 1: pick pointers</THINKING>
## 核心目标与当前进展
- 完成了 PG 分区迁移方案。

<scratchpad>double check</scratchpad>
## 已敲定结论与约束
- 禁止使用 CONCURRENTLY。`

	got := StripReasoningScratchpad(raw)
	for _, forbidden := range []string{"<analysis>", "</analysis>", "Internal note", "<THINKING>", "step 1", "<scratchpad>", "double check"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("StripReasoningScratchpad leaked %q:\n%s", forbidden, got)
		}
	}
	for _, want := range []string{"## 核心目标与当前进展", "完成了 PG 分区迁移方案", "## 已敲定结论与约束", "禁止使用 CONCURRENTLY"} {
		if !strings.Contains(got, want) {
			t.Fatalf("StripReasoningScratchpad dropped %q:\n%s", want, got)
		}
	}
}

func TestV214_ValidateAndSanitizeSummaryPointers(t *testing.T) {
	allowedMsgs := map[string]struct{}{
		"msg-real-1": {},
		"msg-real-2": {},
	}
	allowedAtts := map[string]struct{}{
		"att-real-1": {},
	}

	input := strings.Join([]string{
		"## 核心目标与当前进展",
		"- 正在排查数据库慢查询，参考 [msg:msg-real-1 | 2026-12-28 18:00] 与误编的 [msg:fake-uuid-999 | 2026-12-28 18:01]。",
		"## 已敲定结论与约束",
		"- 严格遵守架构文档 [att:att-real-1 | arch.pdf]，忽略跨租户 [att:other-tenant-att | secret.pdf]。",
		"## 关键实体与原文指针",
		"- 重复引用 [msg:msg-real-1 | 2026-12-28 18:00] 应去重，保留 [msg:msg-real-2 | 2026-12-28 18:05]。",
	}, "\n")

	sanitized, stats := ValidateAndSanitizeSummaryPointers(input, allowedMsgs, allowedAtts, MaxCheckpointSummaryPointers)
	if stats.Kept != 3 {
		t.Fatalf("expected 3 unique valid pointers kept, got %+v\n%s", stats, sanitized)
	}
	if stats.StrippedHallucinated != 2 {
		t.Fatalf("expected 2 hallucinated pointers stripped, got %+v\n%s", stats, sanitized)
	}
	if stats.StrippedDuplicate != 1 {
		t.Fatalf("expected 1 duplicate pointer stripped, got %+v\n%s", stats, sanitized)
	}
	for _, kept := range []string{"[msg:msg-real-1 | 2026-12-28 18:00]", "[att:att-real-1 | arch.pdf]", "[msg:msg-real-2 | 2026-12-28 18:05]"} {
		if !strings.Contains(sanitized, kept) {
			t.Fatalf("expected valid pointer %q preserved:\n%s", kept, sanitized)
		}
	}
	for _, stripped := range []string{"fake-uuid-999", "other-tenant-att"} {
		if strings.Contains(sanitized, stripped) {
			t.Fatalf("hallucinated pointer %q was NOT stripped:\n%s", stripped, sanitized)
		}
	}
	// Surrounding summary prose MUST survive sanitization.
	for _, prose := range []string{"正在排查数据库慢查询", "严格遵守架构文档", "应去重"} {
		if !strings.Contains(sanitized, prose) {
			t.Fatalf("prose %q damaged during sanitization:\n%s", prose, sanitized)
		}
	}

	// Overflow cap test: allow 6 real pointers, cap at MaxCompactSummaryPointers (4).
	manyAllowed := map[string]struct{}{
		"m1": {}, "m2": {}, "m3": {}, "m4": {}, "m5": {}, "m6": {},
	}
	manyText := "关键指针：[msg:m1 | 2026-12-28 10:01] [msg:m2 | 2026-12-28 10:02] [msg:m3 | 2026-12-28 10:03] [msg:m4 | 2026-12-28 10:04] [msg:m5 | 2026-12-28 10:05] [msg:m6 | 2026-12-28 10:06]"
	capped, capStats := ValidateAndSanitizeSummaryPointers(manyText, manyAllowed, nil, MaxCompactSummaryPointers)
	if capStats.Kept != 4 || capStats.StrippedOverflow != 2 {
		t.Fatalf("expected 4 kept & 2 overflow stripped, got %+v\n%s", capStats, capped)
	}
	if strings.Contains(capped, "msg:m5") || strings.Contains(capped, "msg:m6") {
		t.Fatalf("overflow pointers were not stripped:\n%s", capped)
	}

	if !ContainsAttachmentPointer(sanitized) {
		t.Fatalf("expected ContainsAttachmentPointer == true")
	}
	if ContainsAttachmentPointer("只包含普通文本和 [msg:m1 | 2026-12-28 10:01]") {
		t.Fatalf("expected ContainsAttachmentPointer == false when only msg pointers exist")
	}
}

func TestV214_DeterministicCheckpointAndFourLineAndLegacyCompat(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	prevSummary := strings.Join([]string{
		"## 核心目标与当前进展",
		"- 构建 Fairy V2.14 上下文压缩引擎。",
		"## 已敲定结论与约束",
		"- 强制 CGO_ENABLED=0 且禁止改 desktop/。",
		"## 待办与下一步",
		"- 完成单测。",
		"## 关键实体与原文指针",
		"- [msg:prev-1 | 2026-12-28 11:00] 早期约束确认",
	}, "\n")

	dropped := []CompactionTurn{
		{
			Messages: []store.Message{
				{ID: "msg-u3", Role: protocol.MessageRoleUser, Content: "请核对 /etc/fairy/prod.yaml 与文档设计", Seq: 3, CreatedAt: t0},
				{ID: "msg-a4", Role: protocol.MessageRoleAssistant, Content: "已核对完毕，确认阈值 70%/80%。", Seq: 4, CreatedAt: t0.Add(time.Minute)},
			},
			ChatMessages: []llm.ChatMessage{
				{Role: llm.RoleUser, Content: "请核对 /etc/fairy/prod.yaml 与文档设计"},
				{Role: llm.RoleAssistant, Content: "已核对完毕，确认阈值 70%/80%。"},
			},
		},
	}
	attByMsgID := map[string][]store.Attachment{
		"msg-u3": {{ID: "att-yaml-1", Filename: "design.pdf", SummaryPlaceholder: "[PDF: design.pdf]"}},
	}
	todos := []protocol.TodoItemDTO{
		{ID: "td-1", Title: "补齐 12 条 AC 验收单测", Status: protocol.TodoStatusInProgress},
		{ID: "td-2", Title: "已完成迁移文件", Status: protocol.TodoStatusCompleted},
	}

	cp := BuildDeterministicCheckpointSummaryWithMeta(prevSummary, dropped, attByMsgID, "Asia/Shanghai", todos, 900)
	for _, want := range []string{
		SectionHeaderGoal,
		SectionHeaderDecisions,
		SectionHeaderPending,
		SectionHeaderEntities,
		"强制 CGO_ENABLED=0 且禁止改 desktop/",
		"补齐 12 条 AC 验收单测",
		"[att:att-yaml-1 | design.pdf]",
		"[msg:msg-u3 |",
		"/etc/fairy/prod.yaml",
	} {
		if !strings.Contains(cp, want) {
			t.Fatalf("deterministic checkpoint summary missing %q:\n%s", want, cp)
		}
	}
	if strings.Contains(cp, "已完成迁移文件") {
		t.Fatalf("completed todo should not appear in pending section:\n%s", cp)
	}

	// Compress structured 4-section checkpoint to <= 300-token compact 4-line summary.
	compact := CompressCheckpointToCompactFourLines(cp, PrevSummaryMaxTokens)
	for _, prefix := range []string{"目标：", "结论：", "待办：", "关键指针："} {
		if !strings.Contains(compact, prefix) {
			t.Fatalf("compressed 4-line summary missing %q:\n%s", prefix, compact)
		}
	}
	if store.EstimateTokens(compact) > PrevSummaryMaxTokens {
		t.Fatalf("compressed 4-line summary exceeded %d tokens: %d", PrevSummaryMaxTokens, store.EstimateTokens(compact))
	}

	// AC-11: Legacy free-text summary without ## headings passes through untouched (bounded by maxTokens).
	legacy := "用户和助手之前讨论了东京旅行行程，已预订新宿酒店，待确认JR Pass。"
	if got := CompressCheckpointToCompactFourLines(legacy, PrevSummaryMaxTokens); got != legacy {
		t.Fatalf("legacy free-text summary should pass through cleanly: got %q want %q", got, legacy)
	}
}

func TestV214_EmptyCarrierFilteredAndMultiBubblePreserved(t *testing.T) {
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	u1 := store.Message{
		ID: "msg-u1", Role: protocol.MessageRoleUser, Seq: 1,
		Content: "帮我查一下 Redis 配置并分两段回复", CreatedAt: t0,
	}
	a1Carrier := store.Message{
		ID: "msg-a1-carrier", Role: protocol.MessageRoleAssistant, Seq: 2,
		IsCarrier: true, BubbleIndex: 0, Content: "   ",
		TodoItems: []protocol.TodoItemDTO{
			{ID: "td-carrier", Title: "核对 Valkey noeviction 参数", Status: protocol.TodoStatusInProgress},
		},
		CreatedAt: t0.Add(10 * time.Second),
	}
	a1Bubble1 := store.Message{
		ID: "msg-a1-b1", Role: protocol.MessageRoleAssistant, Seq: 3,
		IsCarrier: false, BubbleIndex: 1, Content: "第一条气泡：已确认 Valkey 使用 noeviction。",
		CreatedAt: t0.Add(20 * time.Second),
	}
	a1Bubble2 := store.Message{
		ID: "msg-a1-b2", Role: protocol.MessageRoleAssistant, Seq: 4,
		IsCarrier: false, BubbleIndex: 2, Content: "第二条气泡：所有临时键均带 TTL=2m。",
		CreatedAt: t0.Add(30 * time.Second),
	}

	if !IsEmptyCarrierMessage(a1Carrier) {
		t.Fatalf("expected IsEmptyCarrierMessage(a1Carrier) == true")
	}
	if IsEmptyCarrierMessage(a1Bubble1) || IsEmptyCarrierMessage(u1) {
		t.Fatalf("non-carrier messages must not be treated as empty carrier")
	}

	rendered := map[string][]llm.ChatMessage{
		u1.ID:        {{Role: llm.RoleUser, Content: u1.Content}},
		a1Bubble1.ID: {{Role: llm.RoleAssistant, Content: a1Bubble1.Content}},
		a1Bubble2.ID: {{Role: llm.RoleAssistant, Content: a1Bubble2.Content}},
	}
	turns := GroupHistoryTurns([]store.Message{u1, a1Carrier, a1Bubble1, a1Bubble2}, rendered)
	if len(turns) != 1 {
		t.Fatalf("expected multi-bubble turn grouped as 1 turn, got %d", len(turns))
	}
	if turns[0].MinSeq != 1 || turns[0].MaxSeq != 4 {
		t.Fatalf("expected turn seq range [1..4], got [%d..%d]", turns[0].MinSeq, turns[0].MaxSeq)
	}

	built := BuildStructuredCompactionTranscript("", turns, nil, "Asia/Shanghai")
	if _, forbidden := built.AllowedMsgIDs[a1Carrier.ID]; forbidden {
		t.Fatalf("empty is_carrier ID MUST NOT enter AllowedMsgIDs")
	}
	for _, wantID := range []string{u1.ID, a1Bubble1.ID, a1Bubble2.ID} {
		if _, ok := built.AllowedMsgIDs[wantID]; !ok {
			t.Fatalf("expected real message ID %q in AllowedMsgIDs", wantID)
		}
	}
	if strings.Contains(built.Transcript, a1Carrier.ID) {
		t.Fatalf("empty is_carrier ID leaked into compaction transcript:\n%s", built.Transcript)
	}
	if !strings.Contains(built.Transcript, "第一条气泡") || !strings.Contains(built.Transcript, "第二条气泡") {
		t.Fatalf("expected all visible multi-bubble replies in transcript:\n%s", built.Transcript)
	}
	if len(built.ActiveTodos) != 1 || built.ActiveTodos[0].Title != "核对 Valkey noeviction 参数" {
		t.Fatalf("expected TodoItems on carrier preserved, got %+v", built.ActiveTodos)
	}

	// Sanitizer must strip hallucinated pointer to empty carrier while keeping visible bubble pointers.
	raw := "结论：[msg:msg-a1-carrier | 2026-12-29 18:00] 与 [msg:msg-a1-b1 | 2026-12-29 18:00] 及 [msg:msg-a1-b2 | 2026-12-29 18:00]。"
	sanitized, stats := ValidateAndSanitizeSummaryPointers(raw, built.AllowedMsgIDs, built.AllowedAttIDs, MaxCheckpointSummaryPointers)
	if stats.StrippedHallucinated != 1 || stats.Kept != 2 || strings.Contains(sanitized, "msg-a1-carrier") {
		t.Fatalf("expected empty carrier pointer stripped and both bubble pointers kept: stats=%+v out=%q", stats, sanitized)
	}

	// Deterministic checkpoint & 4-line summaries must also never point to empty carrier rows.
	cp := BuildDeterministicCheckpointSummaryWithMeta("", turns, nil, "Asia/Shanghai", built.ActiveTodos, 600)
	if strings.Contains(cp, a1Carrier.ID) {
		t.Fatalf("deterministic checkpoint summary pointed to empty carrier:\n%s", cp)
	}
	four := BuildDeterministicFourLineSummary([]store.Message{u1, a1Carrier, a1Bubble1, a1Bubble2}, nil, "Asia/Shanghai", built.ActiveTodos, nil, 300)
	if strings.Contains(four, a1Carrier.ID) {
		t.Fatalf("deterministic 4-line summary pointed to empty carrier:\n%s", four)
	}
}
