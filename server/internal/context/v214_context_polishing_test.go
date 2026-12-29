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
	// Deterministic fallback MUST follow 4-section format and include real pointers!
	summaryMsg := out.Messages[0].Content
	for _, want := range []string{SectionHeaderGoal, SectionHeaderDecisions, SectionHeaderPending, SectionHeaderEntities, "[msg:" + firstUserID + " |", "[att:att-stale-1 | spec.pdf]"} {
		if !strings.Contains(summaryMsg, want) {
			t.Fatalf("deterministic fallback summary missing %q:\n%s", want, summaryMsg)
		}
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

	// 1. Default template (no custom admin prompt saved) includes V2.14 [压缩摘要指针回溯].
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
	for _, needle := range []string{"[压缩摘要指针回溯]", "search_conversations(expand_id=", "attachment_read(attachment_id="} {
		if !strings.Contains(outDefault.SystemPrefix, needle) {
			t.Fatalf("default SystemPrefix missing V2.14 pointer guidance %q", needle)
		}
	}

	// 2. When admin has saved a custom system prompt template, V2.14 built-in update MUST NOT overwrite it.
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
	if strings.Contains(outCustom.SystemPrefix, "[压缩摘要指针回溯]") {
		t.Fatalf("V2.14 default template MUST NOT overwrite admin custom template:\n%s", outCustom.SystemPrefix)
	}
}
