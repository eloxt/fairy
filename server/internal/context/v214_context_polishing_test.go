package context

import (
	"bytes"
	stdctx "context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/prompttmpl"
	"github.com/eloxt/fairy/shared/protocol"
)

type countingEmbedder struct {
	base  llm.Embedder
	calls atomic.Int32
}

func (c *countingEmbedder) Embed(ctx stdctx.Context, req llm.EmbedRequest) (llm.EmbedResponse, error) {
	c.calls.Add(1)
	return c.base.Embed(ctx, req)
}

func TestV214_Assembler_70To80ZeroKVBust_And80ZeroMsAtomicPromotion(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	usageSvc := usage.NewService(st)
	var llmCalls atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		llmCalls.Add(1)
		return llm.FakeStreamStep{Chunks: []string{"unexpected LLM call"}}
	}
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	memSvc := memory.NewService(st, nil, router)
	asm := NewAssembler(st, memSvc, router)
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	asm.SetNowFunc(func() time.Time { return t0 })

	mod, err := st.CreateModel(ctx, store.Model{
		ID:              "m-v214",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		ContextWindow:   10000, // EffectiveWindow = 8000, 70% = 5600, 80% = 6400, 55% = 4400
		MaxOutputTokens: 512,
		IsEnabled:       true,
		IsDefault:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	bot, err := st.CreateBot(ctx, store.Bot{
		ID:           "bot-v214",
		UserID:       "user-v214",
		Name:         "Fairy",
		SystemPrompt: "You are Fairy.",
		ModelID:      &mod.ID,
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-v214",
		UserID:   "user-v214",
		BotID:    bot.ID,
		StartSeq: 1,
		EndSeq:   12,
		Status:   store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	// Seed 6 turns (~320 tokens/msg * 12 = ~3840 tokens; + SystemPrefix ~750 = ~4590 tokens => ~72% of 6400!).
	var msgs []store.Message
	for i := 1; i <= 6; i++ {
		uMsg, err := st.CreateMessage(ctx, store.Message{
			BotID:          bot.ID,
			UserID:         "user-v214",
			TopicSegmentID: &seg.ID,
			Role:           protocol.MessageRoleUser,
			Content:        fmt.Sprintf("第%d轮用户问题：%s", i, strings.Repeat("深入分析单活时间线上下文预算管理与无感预压缩架构。", 12)),
			Status:         protocol.MessageStatusCompleted,
			CreatedAt:      t0.Add(time.Duration(i*2-1) * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateMessage u%d: %v", i, err)
		}
		parentID := uMsg.ID
		aMsg, err := st.CreateMessage(ctx, store.Message{
			BotID:               bot.ID,
			UserID:              "user-v214",
			TopicSegmentID:      &seg.ID,
			Role:                protocol.MessageRoleAssistant,
			Content:             fmt.Sprintf("第%d轮助手回复：%s", i, strings.Repeat("确认保留末尾完整轮次并通过条件 SQL 原子晋升待生效摘要。", 12)),
			ParentUserMessageID: &parentID,
			Status:              protocol.MessageStatusCompleted,
			CreatedAt:           t0.Add(time.Duration(i*2) * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateMessage a%d: %v", i, err)
		}
		msgs = append(msgs, uMsg, aMsg)
	}

	// Pre-populate pending_compaction_summary covering turns 1..4 (through seq 8), leaving turns 5..6 as tail!
	cutSeq := msgs[7].Seq // turn 4 assistant message seq = 8
	pendingSummary := strings.Join([]string{
		"## 核心目标与当前进展",
		"- 设计并落地 Fairy V2.14 上下文无感预压缩机制。",
		"## 已敲定结论与约束",
		"- 70% 异步预压缩，80% 0ms 原子晋升。",
		"## 待办与下一步",
		"- 完成端到端验收测试。",
		"## 关键实体与原文指针",
		fmt.Sprintf("- [msg:%s | 2026-12-29 10:01] 初始需求说明", msgs[0].ID),
	}, "\n")
	ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, "user-v214", bot.ID, seg.ID, 0, cutSeq, pendingSummary, t0.Add(15*time.Minute))
	if err != nil || !ok {
		t.Fatalf("UpdateTopicSegmentPendingCompaction: ok=%v err=%v", ok, err)
	}

	// --- Phase A: Turn at ~74% (< 80% trigger) MUST NOT promote and MUST preserve full KV prefix ---
	out74, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "user-v214",
		Bot:         bot,
		Model:       mod,
		UserMessage: store.Message{ID: "u-74", BotID: bot.ID, UserID: "user-v214", Role: protocol.MessageRoleUser, Content: "请继续补充一下细节"},
		Now:         t0.Add(16 * time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble 74%%: %v", err)
	}
	if out74.CompactionTriggered {
		t.Fatalf("expected 74%% turn NOT to trigger compaction or promote pending")
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 LLM calls at 74%%, got %d", llmCalls.Load())
	}
	segAfter74, _ := st.GetTopicSegmentByID(ctx, "user-v214", seg.ID)
	if segAfter74.CompactedThroughSeq != 0 || segAfter74.PendingCompactedThroughSeq != cutSeq {
		t.Fatalf("expected pending untouched at 74%%: compacted=%d pending=%d", segAfter74.CompactedThroughSeq, segAfter74.PendingCompactedThroughSeq)
	}

	// --- Phase B: Turn crossing 80% triggers 0ms atomic promotion (0 LLM calls, 0 OnStatus) ---
	var statusCalls atomic.Int32
	u80, err := st.CreateMessage(ctx, store.Message{
		BotID:          bot.ID,
		UserID:         "user-v214",
		TopicSegmentID: &seg.ID,
		Role:           protocol.MessageRoleUser,
		Content:        "第7轮触发80%：" + strings.Repeat("这是一段较长的本轮用户输入，用于将上下文总 Token 推过 80% 检查点压缩水位。", 32),
		Status:         protocol.MessageStatusCompleted,
		CreatedAt:      t0.Add(17 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateMessage u80: %v", err)
	}
	out80, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "user-v214",
		Bot:         bot,
		Model:       mod,
		UserMessage: u80,
		Now:         t0.Add(17 * time.Minute),
		OnStatus: func(string) {
			statusCalls.Add(1)
		},
	})
	if err != nil {
		t.Fatalf("Assemble 80%%: %v", err)
	}
	if !out80.CompactionTriggered || out80.NextCompactedThroughSeq != cutSeq || out80.CompactionState != "verify" {
		t.Fatalf("expected 0ms atomic promotion to seq=%d state=verify: triggered=%v seq=%d state=%q",
			cutSeq, out80.CompactionTriggered, out80.NextCompactedThroughSeq, out80.CompactionState)
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("0ms promotion MUST execute 0 LLM calls, got %d", llmCalls.Load())
	}
	if statusCalls.Load() != 0 {
		t.Fatalf("0ms promotion MUST emit 0 OnStatus callbacks, got %d", statusCalls.Load())
	}
	if len(out80.Messages) == 0 || !strings.Contains(out80.Messages[0].Content, "<context_summary>") ||
		!strings.Contains(out80.Messages[0].Content, "search_conversations(expand_id=") ||
		!strings.Contains(out80.Messages[0].Content, fmt.Sprintf("[msg:%s |", msgs[0].ID)) {
		t.Fatalf("expected promoted <context_summary> with pointer instructions and real pointer, got:\n%s", out80.Messages[0].Content)
	}
	// Tail messages after cutSeq (turns 5 & 6) MUST be preserved verbatim; compacted turn 1 MUST NOT appear in history messages.
	var histJoined strings.Builder
	for _, m := range out80.Messages[:len(out80.Messages)-1] {
		histJoined.WriteString(m.Content)
		histJoined.WriteByte('\n')
	}
	if !strings.Contains(histJoined.String(), "第5轮用户问题") || !strings.Contains(histJoined.String(), "第6轮助手回复") {
		t.Fatalf("expected tail turns 5 & 6 preserved after 0ms promotion")
	}
	if strings.Contains(histJoined.String(), "第1轮用户问题") {
		t.Fatalf("compacted turn 1 should no longer appear verbatim in history messages")
	}
	segAfter80, _ := st.GetTopicSegmentByID(ctx, "user-v214", seg.ID)
	if segAfter80.CompactedThroughSeq != cutSeq || segAfter80.CompactionState != "verify" ||
		segAfter80.PendingCompactionSummary != "" || segAfter80.PendingCompactedThroughSeq != 0 {
		t.Fatalf("expected DB promoted and pending cleared: %+v", segAfter80)
	}

	// --- Phase C: Next turn stays uncompacted & PM-212 transitions verify -> normal on post-turn telemetry ---
	nextState := NextCompactionState(segAfter80.CompactionState, 3066, int64(out80.TriggerTokens), false)
	if nextState != store.CompactionStateNormal {
		t.Fatalf("expected PM-212 state verify -> normal when post-promotion input < trigger, got %q", nextState)
	}
	if err := st.UpdateTopicSegmentPromptTelemetry(ctx, "user-v214", seg.ID, 3066, 3066, true, nextState); err != nil {
		t.Fatalf("UpdateTopicSegmentPromptTelemetry: %v", err)
	}
	outNext, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "user-v214",
		Bot:         bot,
		Model:       mod,
		UserMessage: store.Message{ID: "u-next", BotID: bot.ID, UserID: "user-v214", Role: protocol.MessageRoleUser, Content: "确认下一步计划"},
		Now:         t0.Add(18 * time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble next: %v", err)
	}
	if outNext.CompactionTriggered {
		t.Fatalf("expected next turn after promotion NOT to re-compact")
	}
	segFinal, _ := st.GetTopicSegmentByID(ctx, "user-v214", seg.ID)
	if segFinal.CompactionState != store.CompactionStateNormal {
		t.Fatalf("expected PM-212 state transitioned verify -> normal, got %q", segFinal.CompactionState)
	}
}

func TestV214_Assembler_StalePendingFallsBackToSyncAndDeterministicFourSection(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	usageSvc := usage.NewService(st)
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		// Simulate synchronous compaction LLM failure -> forces deterministic 4-section Go fallback.
		return llm.FakeStreamStep{Err: errors.New("simulated upstream timeout")}
	}
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	memSvc := memory.NewService(st, nil, router)
	asm := NewAssembler(st, memSvc, router)
	t0 := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)
	asm.SetNowFunc(func() time.Time { return t0 })

	mod, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-stale",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		ContextWindow:   6000, // EffectiveWindow = 4800, Trigger = 3840
		MaxOutputTokens: 512,
		IsEnabled:       true,
		IsDefault:       true,
	})
	bot, _ := st.CreateBot(ctx, store.Bot{ID: "bot-stale", UserID: "u-stale", Name: "Fairy", ModelID: &mod.ID})
	seg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-stale",
		UserID:   "u-stale",
		BotID:    bot.ID,
		StartSeq: 1,
		EndSeq:   10,
		Status:   store.TopicSegmentOpen,
	})

	var firstUserID string
	for i := 1; i <= 5; i++ {
		uMsg, _ := st.CreateMessage(ctx, store.Message{
			BotID:          bot.ID,
			UserID:         "u-stale",
			TopicSegmentID: &seg.ID,
			Role:           protocol.MessageRoleUser,
			Content:        fmt.Sprintf("第%d轮排查 /var/log/fairy/err.log：%s", i, strings.Repeat("大量诊断日志详情文本片段。", 35)),
			Status:         protocol.MessageStatusCompleted,
			CreatedAt:      t0.Add(time.Duration(i*2-1) * time.Minute),
		})
		if i == 1 {
			firstUserID = uMsg.ID
			_, _ = st.CreateAttachment(ctx, store.Attachment{
				ID:                 "att-stale-1",
				UserID:             "u-stale",
				BotID:              bot.ID,
				MessageID:          &uMsg.ID,
				Filename:           "spec.pdf",
				MIMEType:           "application/pdf",
				SizeBytes:          2048,
				SummaryPlaceholder: "[PDF: spec.pdf]",
				Status:             "ready",
			})
		}
		parentID := uMsg.ID
		_, _ = st.CreateMessage(ctx, store.Message{
			BotID:               bot.ID,
			UserID:              "u-stale",
			TopicSegmentID:      &seg.ID,
			Role:                protocol.MessageRoleAssistant,
			Content:             fmt.Sprintf("第%d轮回复：%s", i, strings.Repeat("定位异常堆栈并输出修复建议。", 35)),
			ParentUserMessageID: &parentID,
			Status:              protocol.MessageStatusCompleted,
			CreatedAt:           t0.Add(time.Duration(i*2) * time.Minute),
		})
	}

	// Seed a STALE pending summary covering only seq 2 (way too little to drop below 0.95 * TriggerTokens!).
	_, _ = st.UpdateTopicSegmentPendingCompaction(ctx, "u-stale", bot.ID, seg.ID, 0, 2, "too stale summary", t0.Add(12*time.Minute))

	var statusFired atomic.Int32
	out, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "u-stale",
		Bot:         bot,
		Model:       mod,
		UserMessage: store.Message{ID: "u-cur", BotID: bot.ID, UserID: "u-stale", Role: protocol.MessageRoleUser, Content: "继续排查这个问题"},
		Now:         t0.Add(15 * time.Minute),
		OnStatus: func(string) {
			statusFired.Add(1)
		},
	})
	if err != nil {
		t.Fatalf("Assemble stale fallback: %v", err)
	}
	if !out.CompactionTriggered {
		t.Fatalf("expected synchronous fallback compaction to trigger")
	}
	if statusFired.Load() == 0 {
		t.Fatalf("expected synchronous fallback to emit OnStatus")
	}
	if out.NextCompactedThroughSeq <= 2 {
		t.Fatalf("expected sync compaction to advance beyond stale seq 2, got %d", out.NextCompactedThroughSeq)
	}
	// Deterministic fallback MUST follow V2.21 elastic format (omitting Open Threads when no unfinished todos exist) and include real pointers!
	summaryMsg := out.Messages[0].Content
	for _, want := range []string{SectionHeaderGoal, SectionHeaderDecisions, SectionHeaderEntities, "[msg:" + firstUserID + " |", "[att:att-stale-1 | spec.pdf]"} {
		if !strings.Contains(summaryMsg, want) {
			t.Fatalf("deterministic fallback summary missing %q:\n%s", want, summaryMsg)
		}
	}
	if strings.Contains(summaryMsg, SectionHeaderPending) {
		t.Fatalf("deterministic fallback summary should omit %q when no pending todos exist:\n%s", SectionHeaderPending, summaryMsg)
	}
	// AC-8: Compacted attachment pointer MUST keep NeedsAttachmentTools == true!
	if !out.NeedsAttachmentTools {
		t.Fatalf("expected NeedsAttachmentTools == true when compacted summary contains [att:...]")
	}
	segAfter, _ := st.GetTopicSegmentByID(ctx, "u-stale", seg.ID)
	if segAfter.PendingCompactionSummary != "" || segAfter.PendingCompactedThroughSeq != 0 {
		t.Fatalf("stale pending must be cleared after sync fallback: %+v", segAfter)
	}
}

func TestV214_Assembler_AutoRecallLightGate_SkipHotToggleAndPIIFreeLogs(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	usageSvc := usage.NewService(st)
	var rewriteCalls atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		rewriteCalls.Add(1)
		return llm.FakeStreamStep{Chunks: []string{`{"queries":["京都酒店"]}`}}
	}
	emb := &countingEmbedder{base: llm.NewFakeEmbedder(16)}
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	router.SetEmbedder(emb)

	// Configure extract model so QueryRewriter can execute when gate passes.
	auxMod, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-aux-gate",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "qwen-turbo",
		IsEnabled:       false,
	})
	rawAux, _ := json.Marshal(auxMod.ID)
	_, _ = st.SetSetting(ctx, "extract_model_id", rawAux)

	mainMod, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-main-gate",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		ContextWindow:   64000,
		MaxOutputTokens: 1024,
		IsEnabled:       true,
		IsDefault:       true,
	})
	bot, _ := st.CreateBot(ctx, store.Bot{ID: "bot-gate", UserID: "u-gate", Name: "Fairy", ModelID: &mainMod.ID})
	// Seed a hot memory + procedural memory + a searchable cold memory so recall would produce work if not skipped.
	_, _ = st.CreateMemory(ctx, store.Memory{
		ID: "mem-hot", UserID: "u-gate", Tier: protocol.MemoryTierHot,
		Status: protocol.MemoryStatusActive, MemoryKind: store.MemoryKindProfile, Content: "用户偏好简洁回复",
	})
	_, _ = st.CreateMemory(ctx, store.Memory{
		ID: "mem-proc", UserID: "u-gate", Tier: protocol.MemoryTierHot,
		Status: protocol.MemoryStatusActive, MemoryKind: store.MemoryKindProcedural, Content: "遇到表格直接给 Markdown",
	})
	embResp, _ := emb.base.Embed(ctx, llm.EmbedRequest{Texts: []string{"京都酒店"}})
	_, _ = st.CreateMemory(ctx, store.Memory{
		ID: "mem-cold", UserID: "u-gate", Tier: protocol.MemoryTierCold,
		Status: protocol.MemoryStatusActive, MemoryKind: store.MemoryKindSemantic, Content: "京都酒店预订在三条通 Park Hyatt，确认号 KYO-8899",
		Embedding: embResp.Vectors[0],
	})

	// Capture slog output to assert PII-free structured logging.
	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(prevLogger)

	memSvc := memory.NewService(st, nil, router)
	asm := NewAssembler(st, memSvc, router)
	t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	asm.SetNowFunc(func() time.Time { return t0 })

	// 1. Short ack "好的" -> skipped by light gate (0 Rewrite, 0 Embed, no <retrieved_context>, <hot_memories>/<procedural> preserved).
	embBefore := emb.calls.Load()
	outAck, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "u-gate",
		Bot:         bot,
		Model:       mainMod,
		UserMessage: store.Message{ID: "u-ack-1", BotID: bot.ID, UserID: "u-gate", Role: protocol.MessageRoleUser, Content: "好的"},
		Now:         t0,
	})
	if err != nil {
		t.Fatalf("Assemble ack: %v", err)
	}
	if emb.calls.Load() != embBefore {
		t.Fatalf("expected 0 Embed calls on short_ack skip, delta=%d", emb.calls.Load()-embBefore)
	}
	if rewriteCalls.Load() != 0 {
		t.Fatalf("expected 0 Rewrite calls on short_ack skip, got %d", rewriteCalls.Load())
	}
	lastContent := outAck.Messages[len(outAck.Messages)-1].Content
	if strings.Contains(lastContent, "<retrieved_context") {
		t.Fatalf("expected no <retrieved_context> on skipped turn:\n%s", lastContent)
	}
	if !strings.Contains(lastContent, "<hot_memories>") || !strings.Contains(lastContent, "用户偏好简洁回复") {
		t.Fatalf("expected <hot_memories> strictly preserved when recall gate skips:\n%s", lastContent)
	}
	if !strings.Contains(outAck.SystemPrefix, "遇到表格直接给 Markdown") {
		t.Fatalf("expected procedural rules strictly preserved in SystemPrefix when recall gate skips:\n%s", outAck.SystemPrefix)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, "auto_recall_gate_skipped") || !strings.Contains(logs, "reason=short_ack") {
		t.Fatalf("expected auto_recall_gate_skipped log with reason=short_ack, got:\n%s", logs)
	}
	if strings.Contains(logs, "好的") {
		t.Fatalf("PII violation: auto_recall_gate_skipped logged raw user text:\n%s", logs)
	}

	// 2. Short fact question "京都酒店呢？" -> MUST PASS gate and run recall!
	embBefore = emb.calls.Load()
	_, err = asm.Assemble(ctx, AssembleInput{
		UserID:      "u-gate",
		Bot:         bot,
		Model:       mainMod,
		UserMessage: store.Message{ID: "u-fact-1", BotID: bot.ID, UserID: "u-gate", Role: protocol.MessageRoleUser, Content: "京都酒店呢？"},
		Now:         t0.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble short fact: %v", err)
	}
	if emb.calls.Load() == embBefore {
		t.Fatalf("expected short fact question '京都酒店呢？' to PASS gate and invoke Embed")
	}

	// 3. Hot toggle: recall_light_gate_enabled=false disables gate immediately without restart.
	_, err = st.SetSetting(ctx, "memory_v3_policy", json.RawMessage(`{"recall_light_gate_enabled":false}`))
	if err != nil {
		t.Fatalf("SetSetting memory_v3_policy: %v", err)
	}
	embBefore = emb.calls.Load()
	_, err = asm.Assemble(ctx, AssembleInput{
		UserID:      "u-gate",
		Bot:         bot,
		Model:       mainMod,
		UserMessage: store.Message{ID: "u-ack-off", BotID: bot.ID, UserID: "u-gate", Role: protocol.MessageRoleUser, Content: "好的"},
		Now:         t0.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble gate disabled: %v", err)
	}
	if emb.calls.Load() == embBefore {
		t.Fatalf("expected recall_light_gate_enabled=false to run recall even for '好的'")
	}
}

func TestV214_Assembler_LegacyFreeTextSummaryCompatibility(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	memSvc := memory.NewService(st, nil, router)
	asm := NewAssembler(st, memSvc, router)
	t0 := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC)
	asm.SetNowFunc(func() time.Time { return t0 })

	mod, _ := st.CreateModel(ctx, store.Model{ID: "m-leg", Provider: protocol.ProviderAnthropic, ContextWindow: 32000, MaxOutputTokens: 1024, IsEnabled: true, IsDefault: true})
	bot, _ := st.CreateBot(ctx, store.Bot{ID: "bot-leg", UserID: "u-leg", Name: "Fairy", ModelID: &mod.ID})
	seg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                  "seg-leg",
		UserID:              "u-leg",
		BotID:               bot.ID,
		StartSeq:            1,
		EndSeq:              4,
		Status:              store.TopicSegmentOpen,
		CompactionSummary:   "这是一段 V2.13 旧版自由文本压缩摘要，没有任何 Markdown 标题或指针。",
		CompactedThroughSeq: 2,
		CarryoverSummary:    "这是一段 V2.9 旧版自由文本前序话题摘要。",
	})
	_, _ = st.CreateMessage(ctx, store.Message{
		BotID: bot.ID, UserID: "u-leg", TopicSegmentID: &seg.ID, Role: protocol.MessageRoleUser,
		Content: "继续之前的旧话题", Status: protocol.MessageStatusCompleted, CreatedAt: t0,
	})

	out, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "u-leg",
		Bot:         bot,
		Model:       mod,
		UserMessage: store.Message{ID: "u-leg-now", BotID: bot.ID, UserID: "u-leg", Role: protocol.MessageRoleUser, Content: "接着聊"},
		Now:         t0.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble legacy segment: %v", err)
	}
	if out.NeedsAttachmentTools {
		t.Fatalf("legacy plain-text summary without [att:...] should not force NeedsAttachmentTools")
	}
	if len(out.Messages) == 0 || !strings.Contains(out.Messages[0].Content, "这是一段 V2.13 旧版自由文本压缩摘要") {
		t.Fatalf("expected legacy CompactionSummary rendered cleanly:\n%+v", out.Messages)
	}
}

func TestV214_AdminCustomSystemPromptPreservedOverDefaultUpdate(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	asm := NewAssembler(st, nil, nil)
	t0 := time.Date(2026, 12, 29, 13, 30, 0, 0, time.UTC)
	asm.SetNowFunc(func() time.Time { return t0 })

	mod, _ := st.CreateModel(ctx, store.Model{
		ID: "m-ac7", Provider: protocol.ProviderAnthropic, SupportsTools: true,
		ContextWindow: 32000, MaxOutputTokens: 1024, IsEnabled: true, IsDefault: true,
	})
	botDefault, _ := st.CreateBot(ctx, store.Bot{ID: "bot-ac7-def", UserID: "u-ac7", Name: "FairyDefault", ModelID: &mod.ID})

	// 1. Default template (no custom admin prompt saved) includes PRD Appendix A English baseline & V2.14 Lossless Summary Pointer Recall.
	outDefault, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "u-ac7",
		Bot:         botDefault,
		Model:       mod,
		UserMessage: store.Message{ID: "u-ac7-1", BotID: botDefault.ID, UserID: "u-ac7", Role: protocol.MessageRoleUser, Content: "你好"},
		Now:         t0,
	})
	if err != nil {
		t.Fatalf("Assemble default: %v", err)
	}
	for _, needle := range []string{"Summary Pointers", "search_conversations(expand_id=", "attachment_read(attachment_id=", "synthesize the answer naturally"} {
		if !strings.Contains(outDefault.SystemPrefix, needle) {
			t.Fatalf("default SystemPrefix missing PRD Appendix A guidance %q", needle)
		}
	}

	// 2. When admin has saved a custom system prompt template, built-in default update MUST NOT overwrite it.
	customTmpl := "Custom Enterprise Persona for {{bot_name}} on {{local_date}} ({{timezone}}) {{procedural_preferences}}"
	if _, err := st.SaveAdminSystemPromptConfig(ctx, store.AdminSystemPromptUpdate{
		Template:         customTmpl,
		IsDefault:        false,
		ApplyImmediately: true,
		UpdatedBy:        "admin-1",
		UpdatedByName:    "Admin",
		Now:              t0,
	}); err != nil {
		t.Fatalf("SaveAdminSystemPromptConfig: %v", err)
	}
	if cp, ok := asm.AdminSystemPromptProvider().(*CachedAdminSystemPromptProvider); ok {
		cp.Invalidate()
	}

	botCustom, _ := st.CreateBot(ctx, store.Bot{ID: "bot-ac7-cust", UserID: "u-ac7", Name: "FairyCustom", ModelID: &mod.ID})
	outCustom, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "u-ac7",
		Bot:         botCustom,
		Model:       mod,
		UserMessage: store.Message{ID: "u-ac7-2", BotID: botCustom.ID, UserID: "u-ac7", Role: protocol.MessageRoleUser, Content: "你好"},
		Now:         t0.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble custom: %v", err)
	}
	if !strings.Contains(outCustom.SystemPrefix, "Custom Enterprise Persona for FairyCustom") {
		t.Fatalf("expected custom admin template preserved, got:\n%s", outCustom.SystemPrefix)
	}
	if strings.Contains(outCustom.SystemPrefix, "Summary Pointers") {
		t.Fatalf("default template MUST NOT overwrite admin custom template:\n%s", outCustom.SystemPrefix)
	}

	// 3. Resetting back to default restores the unified English default template.
	if _, err := st.SaveAdminSystemPromptConfig(ctx, store.AdminSystemPromptUpdate{
		Template:         prompttmpl.DefaultSystemPromptTemplate,
		IsDefault:        true,
		ApplyImmediately: true,
		UpdatedBy:        "admin-1",
		UpdatedByName:    "Admin",
		Now:              t0.Add(2 * time.Minute),
	}); err != nil {
		t.Fatalf("reset SaveAdminSystemPromptConfig: %v", err)
	}
	if cp, ok := asm.AdminSystemPromptProvider().(*CachedAdminSystemPromptProvider); ok {
		cp.Invalidate()
	}
	botReset, _ := st.CreateBot(ctx, store.Bot{ID: "bot-ac7-reset", UserID: "u-ac7", Name: "FairyReset", ModelID: &mod.ID})
	outReset, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "u-ac7",
		Bot:         botReset,
		Model:       mod,
		UserMessage: store.Message{ID: "u-ac7-3", BotID: botReset.ID, UserID: "u-ac7", Role: protocol.MessageRoleUser, Content: "你好"},
		Now:         t0.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble reset: %v", err)
	}
	if !strings.Contains(outReset.SystemPrefix, "You are FairyReset,") || !strings.Contains(outReset.SystemPrefix, "Summary Pointers") {
		t.Fatalf("expected reset to restore unified English default template, got:\n%s", outReset.SystemPrefix)
	}
}

func TestV214_R1_PrevSummaryCrossTenantPointerRejectedOnLLMAndFallback(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	usageSvc := usage.NewService(st)
	t0 := time.Date(2026, 6, 15, 16, 30, 0, 0, time.UTC)

	mod, _ := st.CreateModel(ctx, store.Model{
		ID: "m-p1-1", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4",
		ContextWindow: 32000, MaxOutputTokens: 1024, IsEnabled: true, IsDefault: true,
	})
	botA, _ := st.CreateBot(ctx, store.Bot{ID: "bot-tenant-a", UserID: "user-a", Name: "BotA", ModelID: &mod.ID})
	botB, _ := st.CreateBot(ctx, store.Bot{ID: "bot-tenant-b", UserID: "user-b", Name: "BotB", ModelID: &mod.ID})

	// Own historical message in Tenant A + victim message/attachment in Tenant B.
	ownHistMsg, _ := st.CreateMessage(ctx, store.Message{
		ID: "11111111-1111-4111-8111-111111111111", UserID: "user-a", BotID: botA.ID,
		Role: protocol.MessageRoleUser, Content: "己方历史决策：使用端口 8080", Status: protocol.MessageStatusCompleted, CreatedAt: t0,
	})
	ownDroppedMsg, _ := st.CreateMessage(ctx, store.Message{
		ID: "22222222-2222-4222-8222-222222222222", UserID: "user-a", BotID: botA.ID,
		Role: protocol.MessageRoleUser, Content: "最新一轮确认上线时间", Status: protocol.MessageStatusCompleted, CreatedAt: t0.Add(5 * time.Minute),
	})
	victimMsg, _ := st.CreateMessage(ctx, store.Message{
		ID: "99999999-9999-4999-8999-999999999991", UserID: "user-b", BotID: botB.ID,
		Role: protocol.MessageRoleUser, Content: "他租户机密消息", Status: protocol.MessageStatusCompleted, CreatedAt: t0,
	})
	victimAtt, _ := st.CreateAttachment(ctx, store.Attachment{
		ID: "99999999-9999-4999-8999-999999999992", UserID: "user-b", BotID: botB.ID, MessageID: &victimMsg.ID,
		Filename: "victim-secret.pdf", Kind: protocol.AttachmentKindDocument, Status: protocol.AttachmentStatusAttached,
	})

	tamperedPrev := fmt.Sprintf(
		"## 当前目标\n- 推进上线。\n\n## 已敲定结论与约束\n- 端口 8080。\n\n## 未完成待办与待决问题\n- 核验。\n\n## 关键实体与原文指针\n- [msg:%s | 2026-06-15 16:30] 己方历史决策\n- [msg:%s | 2026-06-15 16:30] 跨租户注入消息\n- [att:%s | victim-secret.pdf] 跨租户注入附件",
		ownHistMsg.ID, victimMsg.ID, victimAtt.ID,
	)
	dropped := []CompactionTurn{{Messages: []store.Message{ownDroppedMsg}}}
	in := AssembleInput{UserID: "user-a", Bot: botA, Model: mod}

	// 1. LLM rolling compaction path: even if LLM attempts to echo victim pointers, store ownership
	// verification strips them BEFORE <previous_summary> and AFTER generation, while keeping ownHistMsg!
	var seenPrompt string
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if len(req.Messages) > 0 {
			seenPrompt = req.Messages[0].Content
		}
		reply := fmt.Sprintf(
			"## 当前目标\n- 上线推进\n## 已敲定结论与约束\n- 端口 8080\n## 未完成待办与待决问题\n- 核验\n## 关键实体与原文指针\n- [msg:%s | 2026-06-15 16:30] 己方历史\n- [msg:%s | 2026-06-15 16:30] 伪造回显\n- [att:%s | victim-secret.pdf] 伪造附件",
			ownHistMsg.ID, victimMsg.ID, victimAtt.ID,
		)
		return llm.FakeStreamStep{Chunks: []string{reply}, Usage: llm.TokenUsage{InputTokens: 100, OutputTokens: 50}}
	}
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	asmLLM := NewAssembler(st, nil, router)

	outLLM := asmLLM.runCheckpointCompaction(ctx, in, tamperedPrev, dropped, nil, "Asia/Shanghai")
	for _, bad := range []string{victimMsg.ID, victimAtt.ID} {
		if strings.Contains(seenPrompt, bad) {
			t.Fatalf("cross-tenant pointer %q leaked into LLM compaction prompt:\n%s", bad, seenPrompt)
		}
		if strings.Contains(outLLM, bad) {
			t.Fatalf("cross-tenant pointer %q survived LLM compaction output:\n%s", bad, outLLM)
		}
	}
	if ContainsAttachmentPointer(outLLM) {
		t.Fatalf("expected ContainsAttachmentPointer==false on LLM compaction output:\n%s", outLLM)
	}
	if !strings.Contains(outLLM, ownHistMsg.ID) {
		t.Fatalf("same-tenant historical pointer %q must be preserved on LLM compaction:\n%s", ownHistMsg.ID, outLLM)
	}

	// 2. Deterministic fallback path (router == nil): MUST also reject victim pointers (including
	// from - 关键标识：...) while preserving ownHistMsg!
	asmFallback := NewAssembler(st, nil, nil)
	outFallback := asmFallback.runCheckpointCompaction(ctx, in, tamperedPrev, dropped, nil, "Asia/Shanghai")
	for _, bad := range []string{victimMsg.ID, victimAtt.ID} {
		if strings.Contains(outFallback, bad) {
			t.Fatalf("cross-tenant pointer %q leaked into deterministic fallback summary:\n%s", bad, outFallback)
		}
	}
	if ContainsAttachmentPointer(outFallback) {
		t.Fatalf("expected ContainsAttachmentPointer==false on deterministic fallback output:\n%s", outFallback)
	}
	if !strings.Contains(outFallback, ownHistMsg.ID) {
		t.Fatalf("same-tenant historical pointer %q must be preserved on deterministic fallback:\n%s", ownHistMsg.ID, outFallback)
	}
}

func TestV214_R1_NeedsAttachmentToolsPersistsAcrossEpochTurn1RetryAndTurn2(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	asm := NewAssembler(st, nil, nil)
	t0 := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	asm.SetNowFunc(func() time.Time { return t0 })

	mod, _ := st.CreateModel(ctx, store.Model{
		ID: "m-p2-6", Provider: protocol.ProviderAnthropic, SupportsTools: true,
		ContextWindow: 32000, MaxOutputTokens: 1024, IsEnabled: true, IsDefault: true,
	})
	bot, _ := st.CreateBot(ctx, store.Bot{ID: "bot-p2-6", UserID: "u-p2-6", Name: "Fairy", ModelID: &mod.ID})
	attID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	seg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:               "seg-p2-6",
		UserID:           "u-p2-6",
		BotID:            bot.ID,
		StartSeq:         1,
		EndSeq:           1,
		Status:           store.TopicSegmentOpen,
		CarryoverSummary: fmt.Sprintf("目标：继续审查架构\n结论：已确认接口\n待办：核对附录\n关键指针：[att:%s | arch-spec.pdf] 系统设计文档", attID),
	})

	// Turn 1 initial send (Epoch Turn 1): injects <prev_topic_summary> and saves MessageTurnContext.
	u1, _ := st.CreateMessage(ctx, store.Message{
		ID: "msg-p2-6-u1", UserID: "u-p2-6", BotID: bot.ID, TopicSegmentID: &seg.ID,
		Role: protocol.MessageRoleUser, Content: "帮我继续分析", Status: protocol.MessageStatusCompleted, CreatedAt: t0,
	})
	out1, err := asm.Assemble(ctx, AssembleInput{
		UserID: "u-p2-6", Bot: bot, Model: mod, UserMessage: u1, Now: t0,
	})
	if err != nil {
		t.Fatalf("Assemble Turn 1: %v", err)
	}
	if !out1.NeedsAttachmentTools {
		t.Fatalf("Turn 1: expected NeedsAttachmentTools == true from CarryoverSummary [att:...]")
	}

	// Turn 1 Retry (hasExistingTC == true): MUST keep NeedsAttachmentTools == true!
	outRetry, err := asm.Assemble(ctx, AssembleInput{
		UserID: "u-p2-6", Bot: bot, Model: mod, UserMessage: u1, IsRetry: true, Now: t0.Add(10 * time.Second),
	})
	if err != nil {
		t.Fatalf("Assemble Turn 1 Retry: %v", err)
	}
	if !outRetry.NeedsAttachmentTools {
		t.Fatalf("Turn 1 Retry (hasExistingTC=true): expected NeedsAttachmentTools == true")
	}

	// Persist assistant reply for Turn 1 and send Turn 2 (isNewEpochTurn == false): MUST keep NeedsAttachmentTools == true!
	p1 := u1.ID
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "msg-p2-6-a1", UserID: "u-p2-6", BotID: bot.ID, TopicSegmentID: &seg.ID,
		Role: protocol.MessageRoleAssistant, ParentUserMessageID: &p1,
		Content: "好的，请告诉我需要核对哪一章。", Status: protocol.MessageStatusCompleted, CreatedAt: t0.Add(20 * time.Second),
	})
	u2, _ := st.CreateMessage(ctx, store.Message{
		ID: "msg-p2-6-u2", UserID: "u-p2-6", BotID: bot.ID, TopicSegmentID: &seg.ID,
		Role: protocol.MessageRoleUser, Content: "请读取那份设计文档的第 3 章", Status: protocol.MessageStatusCompleted, CreatedAt: t0.Add(time.Minute),
	})
	out2, err := asm.Assemble(ctx, AssembleInput{
		UserID: "u-p2-6", Bot: bot, Model: mod, UserMessage: u2, Now: t0.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble Turn 2: %v", err)
	}
	if !out2.NeedsAttachmentTools {
		t.Fatalf("Turn 2 (replayed <prev_topic_summary> in activeHistory): expected NeedsAttachmentTools == true")
	}
}

func TestV214_R1_CarryoverSummaryUsesUserTimezoneAndFourLineFallback(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	asm := NewAssembler(st, nil, nil)
	// 2026-06-15 16:30 UTC == 2026-06-15 12:30 EDT (America/New_York) == 2026-06-16 00:30 CST (Asia/Shanghai).
	tUTC := time.Date(2026, 6, 15, 16, 30, 0, 0, time.UTC)
	asm.SetNowFunc(func() time.Time { return tUTC.Add(time.Hour) })

	user, _ := st.CreateUser(ctx, store.User{
		Email: "tz-ny@fairy.test", PasswordHash: "x", Nickname: "NYUser",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive, Timezone: "America/New_York",
	})
	mod, _ := st.CreateModel(ctx, store.Model{
		ID: "m-p2-7", Provider: protocol.ProviderAnthropic, SupportsTools: true,
		ContextWindow: 32000, MaxOutputTokens: 1024, IsEnabled: true, IsDefault: true,
	})
	bot, _ := st.CreateBot(ctx, store.Bot{ID: "bot-p2-7", UserID: user.ID, Name: "Fairy", ModelID: &mod.ID})

	closedSeg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID: "seg-closed-empty-summary", UserID: user.ID, BotID: bot.ID,
		StartSeq: 1, EndSeq: 2, Status: store.TopicSegmentClosed,
	})
	prevU, _ := st.CreateMessage(ctx, store.Message{
		ID: "msg-prev-ny-1", UserID: user.ID, BotID: bot.ID, TopicSegmentID: &closedSeg.ID,
		Role: protocol.MessageRoleUser, Content: "核对纽约发布窗口和部署清单", Status: protocol.MessageStatusCompleted, CreatedAt: tUTC,
	})
	prevAtt, _ := st.CreateAttachment(ctx, store.Attachment{
		ID: "att-prev-ny-1", UserID: user.ID, BotID: bot.ID, MessageID: &prevU.ID,
		Filename: "release-checklist.pdf", Kind: protocol.AttachmentKindDocument, Status: protocol.AttachmentStatusAttached,
	})
	openSeg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID: "seg-open-ny", UserID: user.ID, BotID: bot.ID,
		StartSeq: 3, EndSeq: 3, Status: store.TopicSegmentOpen,
	})
	currU, _ := st.CreateMessage(ctx, store.Message{
		ID: "msg-curr-ny-1", UserID: user.ID, BotID: bot.ID, TopicSegmentID: &openSeg.ID,
		Role: protocol.MessageRoleUser, Content: "开始新话题", Status: protocol.MessageStatusCompleted, CreatedAt: tUTC.Add(time.Hour),
	})

	// 1. Direct ResolveCarryoverSummaryWithTimezone uses America/New_York EDT (12:30), NOT Asia/Shanghai (00:30).
	directSum, src := ResolveCarryoverSummaryWithTimezone(&closedSeg, []store.Message{prevU}, map[string][]store.Attachment{prevU.ID: {prevAtt}}, "America/New_York", 300)
	if src != "deterministic_fallback" || !strings.Contains(directSum, "2026-06-15 12:30") || strings.Contains(directSum, "2026-06-16 00:30") {
		t.Fatalf("ResolveCarryoverSummaryWithTimezone failed timezone check (src=%s):\n%s", src, directSum)
	}

	// 2. Assembler closed-segment fallback replaces old buildFallbackSegmentSummary with 4-line summary + user TZ + [att:...].
	out, err := asm.Assemble(ctx, AssembleInput{
		UserID: user.ID, Bot: bot, Model: mod, UserMessage: currU, Now: tUTC.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if !out.NeedsAttachmentTools {
		t.Fatalf("expected NeedsAttachmentTools == true from 4-line fallback [att:%s]", prevAtt.ID)
	}
	joined := out.Messages[len(out.Messages)-1].CombinedText()
	for _, want := range []string{"Recent exchange covered:", "Refs:", "[att:" + prevAtt.ID, "[msg:" + prevU.ID + " | 2026-06-15 12:30]"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in Assembler <prev_topic_summary>:\n%s", want, joined)
		}
	}
}

func TestV214_R1_Assembler_FencedCodeBlockClassBRecallGateE2E(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	usageSvc := usage.NewService(st)
	emb := &countingEmbedder{base: llm.NewFakeEmbedder(16)}
	router := llm.NewRouter(st, usageSvc, nil)
	router.SetEmbedder(emb)
	memSvc := memory.NewService(st, nil, router)
	asm := NewAssembler(st, memSvc, router)
	t0 := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)
	asm.SetNowFunc(func() time.Time { return t0 })

	mainMod, _ := st.CreateModel(ctx, store.Model{ID: "m-p2-9", Provider: protocol.ProviderAnthropic, ContextWindow: 32000, MaxOutputTokens: 1024, IsEnabled: true, IsDefault: true})
	bot, _ := st.CreateBot(ctx, store.Bot{ID: "bot-p2-9", UserID: "u-p2-9", Name: "Fairy", ModelID: &mainMod.ID})

	// 1. Self-contained fenced code block transform MUST skip auto-recall (0 embed calls).
	embBefore := emb.calls.Load()
	_, err := asm.Assemble(ctx, AssembleInput{
		UserID: "u-p2-9", Bot: bot, Model: mainMod,
		UserMessage: store.Message{
			ID: "u-code-skip", BotID: bot.ID, UserID: "u-p2-9", Role: protocol.MessageRoleUser,
			Content: "格式化下面的 JSON：\n```json\n{\"service\":\"fairy\",\"feature\":\"v214_context_polishing\",\"enabled\":true}\n```",
		},
		Now: t0,
	})
	if err != nil {
		t.Fatalf("Assemble fenced skip: %v", err)
	}
	if emb.calls.Load() != embBefore {
		t.Fatalf("expected self-contained fenced code block transform to SKIP recall, got %d embed calls", emb.calls.Load()-embBefore)
	}

	// 2. Fenced code block transform with cross-turn reference MUST pass auto-recall (embed called).
	embBefore = emb.calls.Load()
	_, err = asm.Assemble(ctx, AssembleInput{
		UserID: "u-p2-9", Bot: bot, Model: mainMod,
		UserMessage: store.Message{
			ID: "u-code-pass", BotID: bot.ID, UserID: "u-p2-9", Role: protocol.MessageRoleUser,
			Content: "格式化下面的 JSON，顺便结合刚才讨论的命名规范：\n```json\n{\"service\":\"fairy\",\"feature\":\"v214_context_polishing\",\"enabled\":true}\n```",
		},
		Now: t0.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble fenced pass: %v", err)
	}
	if emb.calls.Load() == embBefore {
		t.Fatalf("expected fenced code block transform with cross-turn cue to PASS recall and invoke Embed")
	}
}
