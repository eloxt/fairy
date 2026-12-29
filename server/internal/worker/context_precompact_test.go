package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func enqueueContextPrecompact(t *testing.T, st *store.MemoryStore, userID, botID, segID string, runAt time.Time) store.BGJob {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{
		"user_id":    userID,
		"bot_id":     botID,
		"segment_id": segID,
	})
	job, err := st.EnqueueJob(context.Background(), store.BGJob{
		Kind:        store.JobKindContextPrecompact,
		DedupeKey:   "context_precompact:" + segID,
		Payload:     payload,
		RunAfter:    runAt,
		MaxAttempts: 2,
	})
	if err != nil {
		t.Fatalf("EnqueueJob context_precompact: %v", err)
	}
	return job
}

func seedHeavySegmentForPrecompact(t *testing.T, st *store.MemoryStore, userID, botID, segID string, turns int, baseTime time.Time) (msgs []store.Message, attID string) {
	t.Helper()
	ctx := context.Background()
	for i := 1; i <= turns; i++ {
		uMsg, err := st.CreateMessage(ctx, store.Message{
			BotID:          botID,
			UserID:         userID,
			TopicSegmentID: &segID,
			Role:           protocol.MessageRoleUser,
			Content:        fmt.Sprintf("第%d轮排查任务：%s", i, strings.Repeat("详细讨论单活时间线上下文预压缩与结构化指针规范。", 14)),
			Status:         protocol.MessageStatusCompleted,
			CreatedAt:      baseTime.Add(time.Duration(i*2-1) * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateMessage u%d: %v", i, err)
		}
		if i == 1 {
			att, err := st.CreateAttachment(ctx, store.Attachment{
				ID:                 "att-precompact-1",
				UserID:             userID,
				BotID:              botID,
				MessageID:          &uMsg.ID,
				Filename:           "architecture.pdf",
				MIMEType:           "application/pdf",
				SizeBytes:          4096,
				SummaryPlaceholder: "[PDF: architecture.pdf]",
				Status:             "ready",
			})
			if err != nil {
				t.Fatalf("CreateAttachment: %v", err)
			}
			attID = att.ID
		}
		parentID := uMsg.ID
		aMsg, err := st.CreateMessage(ctx, store.Message{
			BotID:               botID,
			UserID:              userID,
			TopicSegmentID:      &segID,
			Role:                protocol.MessageRoleAssistant,
			Content:             fmt.Sprintf("第%d轮确认结论：%s", i, strings.Repeat("已验证多租户隔离与条件原子晋升边界条件。", 14)),
			ParentUserMessageID: &parentID,
			Status:              protocol.MessageStatusCompleted,
			CreatedAt:           baseTime.Add(time.Duration(i*2) * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateMessage a%d: %v", i, err)
		}
		msgs = append(msgs, uMsg, aMsg)
	}
	return msgs, attID
}

func TestV214_ContextPrecompact_PendingOnlyLockThrottleAndSanitization(t *testing.T) {
	ctx := context.Background()
	var llmCalls atomic.Int32
	var capturedModel string
	var validMsgID string

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		llmCalls.Add(1)
		capturedModel = req.Model.ProviderModelID
		// Return <analysis> scratchpad + 1 real msg pointer + 1 real att pointer + 1 hallucinated msg + 1 cross-tenant att!
		body := fmt.Sprintf(`<analysis>internal reasoning should never be persisted</analysis>
## 核心目标与当前进展
- 推进 V2.14 上下文预压缩落地，参考 [msg:%s | 2026-12-29 10:01] 与伪造 [msg:hallucinated-999 | 2026-12-29 10:02]。

## 已敲定结论与约束
- 必须严格校验 [att:att-precompact-1 | architecture.pdf]，剔除越权 [att:other-tenant-att | secret.pdf]。

## 待办与下一步
- 运行竞态测试。

## 关键实体与原文指针
- [msg:%s | 2026-12-29 10:01] 重复指针应去重`, validMsgID, validMsgID)
		return llm.FakeStreamStep{
			Chunks: []string{body},
			Usage:  llm.TokenUsage{InputTokens: 1200, OutputTokens: 200},
		}
	}

	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	// Configure dedicated small-window main model on bot so 6 turns (~4800 tokens) cross 70% of 6400!
	smallMain, err := st.CreateModel(ctx, store.Model{
		ID:              "m-main-8k",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		ContextWindow:   8000, // Effective=6400, 70%=4480
		MaxOutputTokens: 512,
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel smallMain: %v", err)
	}
	bot.ModelID = &smallMain.ID
	_, _ = st.UpdateBot(ctx, bot)

	// Configure dedicated context_compact_model_id (M_cmp) to verify M_cmp takes priority over M_ext.
	cmpMod, err := st.CreateModel(ctx, store.Model{
		ID:                "m-cmp-dedicated",
		Provider:          protocol.ProviderOpenAICompat,
		ProviderModelID:   "gemini-flash-compact",
		PriceInputMicros:  50_000,
		PriceOutputMicros: 150_000,
		IsEnabled:         false,
	})
	if err != nil {
		t.Fatalf("CreateModel cmpMod: %v", err)
	}
	rawCmp, _ := json.Marshal(cmpMod.ID)
	_, _ = st.SetSetting(ctx, "context_compact_model_id", rawCmp)

	spyCache := &spyPreheatStateCache{StateCache: realtime.NewMemoryStateCache()}
	w.SetStateCache(spyCache)
	var logBuf bytes.Buffer
	w.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-precompact-1",
		UserID:   "user-1",
		BotID:    bot.ID,
		StartSeq: 1,
		EndSeq:   12,
		Status:   store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}
	msgs, _ := seedHeavySegmentForPrecompact(t, st, "user-1", bot.ID, seg.ID, 6, t0)
	validMsgID = msgs[0].ID
	// Record realistic 72% waterline prompt telemetry (as ChatService does after a completed turn).
	if err := st.UpdateTopicSegmentPromptTelemetry(ctx, "user-1", seg.ID, 4600, 4600, false, store.CompactionStateNormal); err != nil {
		t.Fatalf("UpdateTopicSegmentPromptTelemetry: %v", err)
	}

	// 1. Run precompact job -> writes pending_* ONLY, uses M_cmp, bills context_compact, strips <analysis> & fake pointers.
	job1 := enqueueContextPrecompact(t, st, "user-1", bot.ID, seg.ID, t0.Add(15*time.Minute))
	if err := w.handleContextPrecompact(ctx, job1, t0.Add(15*time.Minute)); err != nil {
		t.Fatalf("handleContextPrecompact 1: %v", err)
	}
	if llmCalls.Load() != 1 || capturedModel != "gemini-flash-compact" {
		t.Fatalf("expected 1 call to M_cmp (gemini-flash-compact), got calls=%d model=%q", llmCalls.Load(), capturedModel)
	}
	gotSeg, _ := st.GetTopicSegmentByID(ctx, "user-1", seg.ID)
	if gotSeg.CompactionSummary != "" || gotSeg.CompactedThroughSeq != 0 {
		t.Fatalf("precompact MUST NEVER touch hot compaction columns: %+v", gotSeg)
	}
	if gotSeg.PendingCompactionSummary == "" || gotSeg.PendingCompactedThroughSeq <= 0 || gotSeg.PendingCompactionCreatedAt == nil {
		t.Fatalf("expected pending_* populated: %+v", gotSeg)
	}
	for _, forbidden := range []string{"<analysis>", "internal reasoning", "hallucinated-999", "other-tenant-att"} {
		if strings.Contains(gotSeg.PendingCompactionSummary, forbidden) {
			t.Fatalf("pending summary leaked %q:\n%s", forbidden, gotSeg.PendingCompactionSummary)
		}
	}
	for _, want := range []string{"[msg:" + validMsgID + " |", "[att:att-precompact-1 | architecture.pdf]"} {
		if !strings.Contains(gotSeg.PendingCompactionSummary, want) {
			t.Fatalf("pending summary missing valid pointer %q:\n%s", want, gotSeg.PendingCompactionSummary)
		}
	}
	if strings.Count(gotSeg.PendingCompactionSummary, "msg:"+validMsgID) != 1 {
		t.Fatalf("expected duplicate msg pointer deduplicated to 1:\n%s", gotSeg.PendingCompactionSummary)
	}
	if !strings.Contains(logBuf.String(), "summary_pointers_sanitized") {
		t.Fatalf("expected summary_pointers_sanitized warning logged:\n%s", logBuf.String())
	}
	// Verify StateCache lock key & TTL = 2m.
	if len(spyCache.lockKeys) != 1 || spyCache.lockKeys[0] != "fairy:context_precompact:lock:"+seg.ID || spyCache.lockTTLs[0] != 2*time.Minute {
		t.Fatalf("unexpected lock acquisition: keys=%v ttls=%v", spyCache.lockKeys, spyCache.lockTTLs)
	}
	if len(spyCache.releaseKeys) != 1 || spyCache.releaseKeys[0] != "fairy:context_precompact:lock:"+seg.ID {
		t.Fatalf("expected lock released: %v", spyCache.releaseKeys)
	}
	// Verify usage_ledger recorded CallTypeContextCompact.
	uid := "user-1"
	ledger, _ := st.ListUsageEntries(ctx, store.UsageQueryFilter{
		UserID:    &uid,
		CallTypes: []protocol.UsageCallType{protocol.CallTypeContextCompact},
	})
	foundCompactUsage := false
	for _, entry := range ledger {
		if entry.CallType == protocol.CallTypeContextCompact && entry.ModelID != nil && *entry.ModelID == cmpMod.ID {
			foundCompactUsage = true
		}
	}
	if !foundCompactUsage {
		t.Fatalf("expected usage_ledger entry with call_type=context_compact model=%s, got %+v", cmpMod.ID, ledger)
	}

	// 2. Refresh throttle: running again with no significant new turns (<3 turns and <8000 tokens) skips with 0 LLM calls!
	job2 := enqueueContextPrecompact(t, st, "user-1", bot.ID, seg.ID, t0.Add(16*time.Minute))
	if err := w.handleContextPrecompact(ctx, job2, t0.Add(16*time.Minute)); err != nil {
		t.Fatalf("handleContextPrecompact throttled: %v", err)
	}
	if llmCalls.Load() != 1 {
		t.Fatalf("expected refresh throttle to skip with 0 new LLM calls, got %d", llmCalls.Load())
	}

	// 3. Single-flight lock dedupe: if lock is held by another worker, skip with 0 LLM calls!
	acquired, _ := spyCache.AcquireLock(ctx, "fairy:context_precompact:lock:"+seg.ID, "other-worker", time.Minute)
	if !acquired {
		t.Fatalf("failed to pre-acquire lock for dedupe test")
	}
	job3 := enqueueContextPrecompact(t, st, "user-1", bot.ID, seg.ID, t0.Add(17*time.Minute))
	if err := w.handleContextPrecompact(ctx, job3, t0.Add(17*time.Minute)); err != nil {
		t.Fatalf("handleContextPrecompact locked: %v", err)
	}
	if llmCalls.Load() != 1 {
		t.Fatalf("expected lock dedupe to skip with 0 new LLM calls, got %d", llmCalls.Load())
	}
	_ = spyCache.ReleaseLock(ctx, "fairy:context_precompact:lock:"+seg.ID, "other-worker")
}

func TestV214_ContextPrecompact_V212ModelGuardrail_NoFallbackWrite_AndClosedRace(t *testing.T) {
	ctx := context.Background()
	var llmCalls atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		llmCalls.Add(1)
		return llm.FakeStreamStep{Err: errors.New("auxiliary model 503")}
	}

	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	smallMain, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-main-guard",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		ContextWindow:   8000,
		MaxOutputTokens: 512,
		IsEnabled:       true,
	})
	bot.ModelID = &smallMain.ID
	_, _ = st.UpdateBot(ctx, bot)

	t0 := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)
	seg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-guard",
		UserID:   "user-1",
		BotID:    bot.ID,
		StartSeq: 1,
		EndSeq:   12,
		Status:   store.TopicSegmentOpen,
	})
	seedHeavySegmentForPrecompact(t, st, "user-1", bot.ID, seg.ID, 6, t0)
	if err := st.UpdateTopicSegmentPromptTelemetry(ctx, "user-1", seg.ID, 4600, 4600, false, store.CompactionStateNormal); err != nil {
		t.Fatalf("UpdateTopicSegmentPromptTelemetry: %v", err)
	}

	// Case A: Clear both context_compact_model_id and extract_model_id -> MUST skip with 0 LLM calls, NEVER use main model!
	_, _ = st.SetSetting(ctx, "context_compact_model_id", json.RawMessage(`""`))
	_, _ = st.SetSetting(ctx, "extract_model_id", json.RawMessage(`""`))
	jobNoAux := enqueueContextPrecompact(t, st, "user-1", bot.ID, seg.ID, t0.Add(15*time.Minute))
	if err := w.handleContextPrecompact(ctx, jobNoAux, t0.Add(15*time.Minute)); err != nil {
		t.Fatalf("expected graceful skip with no auxiliary model, got err=%v", err)
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("precompact MUST NEVER fall back to main model: got %d LLM calls", llmCalls.Load())
	}

	// Case B: Configure M_ext which returns 503 -> MUST NOT write deterministic Go fallback to pending_*!
	_, _ = st.SetSetting(ctx, "extract_model_id", json.RawMessage(`"m-aux-extract"`))
	jobErr := enqueueContextPrecompact(t, st, "user-1", bot.ID, seg.ID, t0.Add(16*time.Minute))
	if err := w.handleContextPrecompact(ctx, jobErr, t0.Add(16*time.Minute)); err == nil {
		t.Fatalf("expected error propagated on auxiliary LLM failure so bg_jobs can retry")
	}
	gotSeg, _ := st.GetTopicSegmentByID(ctx, "user-1", seg.ID)
	if gotSeg.PendingCompactionSummary != "" || gotSeg.PendingCompactedThroughSeq != 0 {
		t.Fatalf("failed precompact MUST NEVER write deterministic fallback to pending_*: %+v", gotSeg)
	}

	// Case C: Segment closed mid-flight while LLM is running -> conditional SQL rejects write!
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		cur, _ := st.GetTopicSegmentByID(ctx, "user-1", seg.ID)
		cur.Status = store.TopicSegmentClosed
		_, _ = st.UpdateTopicSegment(ctx, cur)
		return llm.FakeStreamStep{
			Chunks: []string{"## 核心目标与当前进展\n- 并发关闭测试\n## 已敲定结论与约束\n- 无\n## 待办与下一步\n- 无\n## 关键实体与原文指针\n- 无"},
			Usage:  llm.TokenUsage{InputTokens: 500, OutputTokens: 80},
		}
	}
	jobRace := enqueueContextPrecompact(t, st, "user-1", bot.ID, seg.ID, t0.Add(17*time.Minute))
	if err := w.handleContextPrecompact(ctx, jobRace, t0.Add(17*time.Minute)); err != nil {
		t.Fatalf("closed race should succeed cleanly as no-op: %v", err)
	}
	closedSeg, _ := st.GetTopicSegmentByID(ctx, "user-1", seg.ID)
	if closedSeg.PendingCompactionSummary != "" || closedSeg.PendingCompactedThroughSeq != 0 {
		t.Fatalf("closed segment MUST reject pending write: %+v", closedSeg)
	}
}

func TestV214_ContextPrecompact_MultiBubbleAndEmptyCarrierFiltering(t *testing.T) {
	ctx := context.Background()
	var carrierID, bubble1ID, bubble2ID string

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		// Deliberately try to emit a pointer to the empty is_carrier shell alongside real visible bubbles!
		body := fmt.Sprintf(`## 核心目标与当前进展
- 多气泡回复归档验证，误引空壳 [msg:%s | 2026-12-29 10:02] 与真实气泡 [msg:%s | 2026-12-29 10:02]。

## 已敲定结论与约束
- 第二条气泡内容 [msg:%s | 2026-12-29 10:02] 完整保留。

## 待办与下一步
- 继续验证。

## 关键实体与原文指针
- [msg:%s | 2026-12-29 10:02]`, carrierID, bubble1ID, bubble2ID, bubble1ID)
		return llm.FakeStreamStep{
			Chunks: []string{body},
			Usage:  llm.TokenUsage{InputTokens: 900, OutputTokens: 160},
		}
	}

	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	smallMain, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-main-mb",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		ContextWindow:   10000, // Effective=8000, 70%=5600
		MaxOutputTokens: 512,
		IsEnabled:       true,
	})
	bot.ModelID = &smallMain.ID
	_, _ = st.UpdateBot(ctx, bot)

	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	seg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-multibubble",
		UserID:   "user-1",
		BotID:    bot.ID,
		StartSeq: 1,
		EndSeq:   24,
		Status:   store.TopicSegmentOpen,
	})

	turnEndSeqs := make(map[int64]bool)
	for i := 1; i <= 6; i++ {
		uMsg, _ := st.CreateMessage(ctx, store.Message{
			BotID: bot.ID, UserID: "user-1", TopicSegmentID: &seg.ID, Role: protocol.MessageRoleUser,
			Content:   fmt.Sprintf("第%d轮多气泡提问：%s", i, strings.Repeat("验证多气泡轮次不拆分及空壳过滤。", 14)),
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: t0.Add(time.Duration(i*3-2) * time.Minute),
		})
		parentID := uMsg.ID
		// V2.11 empty is_carrier row (BubbleIndex=0) + 2 visible bubbles (BubbleIndex=1, 2).
		carrier, _ := st.CreateMessage(ctx, store.Message{
			BotID: bot.ID, UserID: "user-1", TopicSegmentID: &seg.ID, Role: protocol.MessageRoleAssistant,
			ParentUserMessageID: &parentID, IsCarrier: true, BubbleIndex: 0, Content: "",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: t0.Add(time.Duration(i*3-1) * time.Minute),
		})
		b1, _ := st.CreateMessage(ctx, store.Message{
			BotID: bot.ID, UserID: "user-1", TopicSegmentID: &seg.ID, Role: protocol.MessageRoleAssistant,
			ParentUserMessageID: &parentID, IsCarrier: false, BubbleIndex: 1,
			Content:   fmt.Sprintf("第%d轮气泡1：%s", i, strings.Repeat("前置诊断与工具执行摘要。", 8)),
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: t0.Add(time.Duration(i*3-1)*time.Minute + 10*time.Second),
		})
		b2, _ := st.CreateMessage(ctx, store.Message{
			BotID: bot.ID, UserID: "user-1", TopicSegmentID: &seg.ID, Role: protocol.MessageRoleAssistant,
			ParentUserMessageID: &parentID, IsCarrier: false, BubbleIndex: 2,
			Content:   fmt.Sprintf("第%d轮气泡2：%s", i, strings.Repeat("最终建议与收尾确认。", 8)),
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: t0.Add(time.Duration(i*3) * time.Minute),
		})
		turnEndSeqs[b2.Seq] = true
		if i == 1 {
			carrierID = carrier.ID
			bubble1ID = b1.ID
			bubble2ID = b2.ID
		}
	}
	if err := st.UpdateTopicSegmentPromptTelemetry(ctx, "user-1", seg.ID, 5800, 5800, false, store.CompactionStateNormal); err != nil {
		t.Fatalf("UpdateTopicSegmentPromptTelemetry: %v", err)
	}

	job := enqueueContextPrecompact(t, st, "user-1", bot.ID, seg.ID, t0.Add(30*time.Minute))
	if err := w.handleContextPrecompact(ctx, job, t0.Add(30*time.Minute)); err != nil {
		t.Fatalf("handleContextPrecompact multi-bubble: %v", err)
	}
	got, _ := st.GetTopicSegmentByID(ctx, "user-1", seg.ID)
	if got.PendingCompactedThroughSeq <= 0 || !turnEndSeqs[got.PendingCompactedThroughSeq] {
		t.Fatalf("pending_compacted_through_seq=%d must land strictly on a full multi-bubble turn boundary (%v)",
			got.PendingCompactedThroughSeq, turnEndSeqs)
	}
	if strings.Contains(got.PendingCompactionSummary, carrierID) {
		t.Fatalf("empty is_carrier pointer %q leaked into pending summary:\n%s", carrierID, got.PendingCompactionSummary)
	}
	for _, wantID := range []string{bubble1ID, bubble2ID} {
		if !strings.Contains(got.PendingCompactionSummary, "[msg:"+wantID+" |") {
			t.Fatalf("visible multi-bubble pointer %q missing from pending summary:\n%s", wantID, got.PendingCompactionSummary)
		}
	}
}
