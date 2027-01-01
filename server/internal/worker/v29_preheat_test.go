package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type spyPreheatStateCache struct {
	realtime.StateCache
	mu          sync.Mutex
	lockKeys    []string
	lockTTLs    []time.Duration
	releaseKeys []string
}

func (s *spyPreheatStateCache) AcquireLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	s.mu.Lock()
	s.lockKeys = append(s.lockKeys, key)
	s.lockTTLs = append(s.lockTTLs, ttl)
	s.mu.Unlock()
	return s.StateCache.AcquireLock(ctx, key, token, ttl)
}

func (s *spyPreheatStateCache) ReleaseLock(ctx context.Context, key, token string) error {
	s.mu.Lock()
	s.releaseKeys = append(s.releaseKeys, key)
	s.mu.Unlock()
	return s.StateCache.ReleaseLock(ctx, key, token)
}

func setupV29PreheatTest(t *testing.T, fp *llm.FakeProvider) (*Worker, *store.MemoryStore, store.Bot, store.Model, store.Model) {
	t.Helper()
	w, st, _, bot := setupWorkerTest(t, fp)
	w.router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	ctx := context.Background()

	// Dedicated lightweight auxiliary model (saved inactive, matching Fairy V1.7 single-active-main architecture).
	auxMod, err := st.CreateModel(ctx, store.Model{
		ID:                "m-aux-extract",
		Provider:          protocol.ProviderOpenAICompat,
		ProviderModelID:   "qwen-turbo",
		DisplayName:       "Qwen Turbo Aux",
		PriceInputMicros:  100_000,
		PriceOutputMicros: 300_000,
		IsEnabled:         false,
		IsDefault:         false,
	})
	if err != nil {
		t.Fatalf("CreateModel aux: %v", err)
	}
	rawAuxID, _ := json.Marshal(auxMod.ID)
	if _, err := st.SetSetting(ctx, "extract_model_id", rawAuxID); err != nil {
		t.Fatalf("SetSetting extract_model_id: %v", err)
	}

	mainMod, err := st.GetModelByID(ctx, "m1")
	if err != nil {
		t.Fatalf("GetModelByID m1: %v", err)
	}
	return w, st, bot, mainMod, auxMod
}

func seedRegularTurns(
	t *testing.T,
	st *store.MemoryStore,
	userID, botID, segID string,
	turns int,
	baseTime time.Time,
) (firstSeq, lastSeq int64) {
	t.Helper()
	ctx := context.Background()
	for i := 1; i <= turns; i++ {
		uMsg, err := st.CreateMessage(ctx, store.Message{
			BotID:          botID,
			UserID:         userID,
			Role:           protocol.MessageRoleUser,
			Content:        fmt.Sprintf("Regular turn %d question about PostgreSQL migration", i),
			Status:         protocol.MessageStatusCompleted,
			TopicSegmentID: &segID,
			CreatedAt:      baseTime.Add(time.Duration(i*2-1) * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateMessage user %d: %v", i, err)
		}
		if firstSeq == 0 {
			firstSeq = uMsg.Seq
		}
		parentID := uMsg.ID
		aMsg, err := st.CreateMessage(ctx, store.Message{
			BotID:               botID,
			UserID:              userID,
			Role:                protocol.MessageRoleAssistant,
			Content:             fmt.Sprintf("Regular turn %d answer explaining partition design", i),
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: &parentID,
			TopicSegmentID:      &segID,
			CreatedAt:           baseTime.Add(time.Duration(i*2) * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateMessage assistant %d: %v", i, err)
		}
		lastSeq = aMsg.Seq
	}
	return firstSeq, lastSeq
}

func enqueueTopicPreheat(t *testing.T, st *store.MemoryStore, userID, botID, segID string, runAt time.Time) store.BGJob {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{
		"user_id":    userID,
		"bot_id":     botID,
		"segment_id": segID,
	})
	job, err := st.EnqueueJob(context.Background(), store.BGJob{
		Kind:        store.JobKindTopicPreheat,
		DedupeKey:   "topic_preheat:" + segID,
		Payload:     payload,
		RunAfter:    runAt,
		MaxAttempts: 2,
	})
	if err != nil {
		t.Fatalf("EnqueueJob topic_preheat: %v", err)
	}
	return job
}

func TestV29_TopicPreheat_DisabledPolicySkipsGracefully(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{"Should never be called"},
		Usage:  llm.TokenUsage{InputTokens: 10, OutputTokens: 5},
	})
	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	lastInter := now.Add(-15 * time.Minute)

	_, _ = st.SetSetting(ctx, store.SettingKeyIdleTopicRoutingPolicy, json.RawMessage(`{"enabled":false}`))
	firstSeq, lastSeq := seedRegularTurns(t, st, "user-1", bot.ID, "seg-disabled", 5, now.Add(-40*time.Minute))
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    "seg-disabled",
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstSeq,
		EndSeq:                lastSeq,
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})

	enqueueTopicPreheat(t, st, "user-1", bot.ID, "seg-disabled", now)
	processed, err := w.ProcessOne(ctx, now)
	if !processed || err != nil {
		t.Fatalf("ProcessOne expected graceful skip: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 0 {
		t.Fatalf("expected 0 LLM calls when policy.Enabled==false, got %d", len(fp.CapturedRequests()))
	}
	seg, _ := st.GetTopicSegmentByID(ctx, "user-1", "seg-disabled")
	if seg.PreheatedSummary != "" || seg.PreheatedThroughSeq != 0 {
		t.Fatalf("expected untouched segment when disabled, got summary=%q seq=%d", seg.PreheatedSummary, seg.PreheatedThroughSeq)
	}
}

func TestV29_TopicPreheat_SkipsWhenBotBusyOrIdleTooShort(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{"Should never be called"},
		Usage:  llm.TokenUsage{InputTokens: 10, OutputTokens: 5},
	})
	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	firstSeq, lastSeq := seedRegularTurns(t, st, "user-1", bot.ID, "seg-busy-idle", 5, now.Add(-30*time.Minute))
	idleEnough := now.Add(-15 * time.Minute)
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    "seg-busy-idle",
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstSeq,
		EndSeq:                lastSeq,
		LastUserInteractionAt: &idleEnough,
		Status:                store.TopicSegmentOpen,
	})

	// Case 1: bot.ActiveRunID != nil -> skip with 0 LLM calls.
	runID := "active-run-123"
	if err := st.UpdateBotActiveRun(ctx, "user-1", bot.ID, &runID); err != nil {
		t.Fatalf("UpdateBotActiveRun: %v", err)
	}
	enqueueTopicPreheat(t, st, "user-1", bot.ID, "seg-busy-idle", now)
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("busy bot ProcessOne: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 0 {
		t.Fatalf("expected 0 LLM calls when bot is busy, got %d", len(fp.CapturedRequests()))
	}

	// Clear active run, but advance LastUserInteractionAt to 5m ago (< default 10m preheat_idle_minutes).
	if err := st.UpdateBotActiveRun(ctx, "user-1", bot.ID, nil); err != nil {
		t.Fatalf("clear ActiveRun: %v", err)
	}
	if err := st.UpdateTopicSegmentLastUserInteraction(ctx, "user-1", bot.ID, "seg-busy-idle", now.Add(-5*time.Minute)); err != nil {
		t.Fatalf("UpdateTopicSegmentLastUserInteraction: %v", err)
	}
	enqueueTopicPreheat(t, st, "user-1", bot.ID, "seg-busy-idle", now.Add(time.Second))
	if processed, err := w.ProcessOne(ctx, now.Add(time.Second)); !processed || err != nil {
		t.Fatalf("short idle ProcessOne: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 0 {
		t.Fatalf("expected 0 LLM calls when idle < preheat_idle_minutes, got %d", len(fp.CapturedRequests()))
	}
}

func TestV29_TopicPreheat_ExcludesScheduledBroadcastsFromTurnsAndPrompt(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{"讨论了数据库迁移计划。"},
		Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 30},
	})
	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	lastInter := now.Add(-20 * time.Minute)

	// Case 1: Segment containing ONLY scheduled broadcasts (role=assistant, parent_user_message_id=nil) -> skipped!
	const broadcastMarker = "SCHEDULED_MORNING_WEATHER_BROADCAST_XYZ"
	segOnlySched := "seg-only-sched"
	var firstS, lastS int64
	for i := 1; i <= 6; i++ {
		m, err := st.CreateMessage(ctx, store.Message{
			BotID:          bot.ID,
			UserID:         "user-1",
			Role:           protocol.MessageRoleAssistant,
			Content:        fmt.Sprintf("%s #%d", broadcastMarker, i),
			Status:         protocol.MessageStatusCompleted,
			TopicSegmentID: &segOnlySched,
			CreatedAt:      now.Add(-time.Duration(30-i) * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateMessage scheduled %d: %v", i, err)
		}
		if firstS == 0 {
			firstS = m.Seq
		}
		lastS = m.Seq
	}
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    segOnlySched,
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstS,
		EndSeq:                lastS,
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})
	enqueueTopicPreheat(t, st, "user-1", bot.ID, segOnlySched, now)
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("scheduled-only ProcessOne: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 0 {
		t.Fatalf("expected 0 LLM calls for scheduled-broadcast-only segment, got %d", len(fp.CapturedRequests()))
	}

	// Case 2: Mixed segment with 4 regular turns + 2 scheduled broadcasts -> preheats ONLY regular turns,
	// scheduled broadcast text must NEVER pollute the prompt or latestRegularSeq!
	segMixed := "seg-mixed-sched"
	firstR, lastR := seedRegularTurns(t, st, "user-1", bot.ID, segMixed, 4, now.Add(-45*time.Minute))
	schedAfter, err := st.CreateMessage(ctx, store.Message{
		BotID:          bot.ID,
		UserID:         "user-1",
		Role:           protocol.MessageRoleAssistant,
		Content:        broadcastMarker + " trailing digest",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &segMixed,
		CreatedAt:      now.Add(-5 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateMessage trailing scheduled: %v", err)
	}
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    segMixed,
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstR,
		EndSeq:                schedAfter.Seq,
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})
	enqueueTopicPreheat(t, st, "user-1", bot.ID, segMixed, now.Add(time.Second))
	if processed, err := w.ProcessOne(ctx, now.Add(time.Second)); !processed || err != nil {
		t.Fatalf("mixed ProcessOne: processed=%v err=%v", processed, err)
	}

	reqs := fp.CapturedRequests()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 preheat LLM call, got %d", len(reqs))
	}
	prompt := reqs[0].Messages[0].CombinedText()
	if strings.Contains(prompt, broadcastMarker) {
		t.Fatalf("scheduled broadcast polluted preheat prompt:\n%s", prompt)
	}
	gotSeg, _ := st.GetTopicSegmentByID(ctx, "user-1", segMixed)
	if gotSeg.PreheatedThroughSeq != lastR {
		t.Fatalf("expected preheated_through_seq=%d (last regular seq, excluding scheduled seq %d), got %d", lastR, schedAfter.Seq, gotSeg.PreheatedThroughSeq)
	}
}

func TestV29_TopicPreheat_VolumeThresholdAndCompactedTailBypass(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{"接续前期压缩摘要并更新了最新两轮排查进度。"},
		Usage:  llm.TokenUsage{InputTokens: 160, OutputTokens: 35},
	})
	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	lastInter := now.Add(-15 * time.Minute)

	// Case 1: CompactedThroughSeq == 0, 2 short turns (< 4 turns and < 2000 tokens) -> skipped!
	segSmall := "seg-small"
	firstSmall, lastSmall := seedRegularTurns(t, st, "user-1", bot.ID, segSmall, 2, now.Add(-30*time.Minute))
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    segSmall,
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstSmall,
		EndSeq:                lastSmall,
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})
	enqueueTopicPreheat(t, st, "user-1", bot.ID, segSmall, now)
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("small seg ProcessOne: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 0 {
		t.Fatalf("expected 0 LLM calls for below-threshold segment, got %d", len(fp.CapturedRequests()))
	}

	// Case 2: CompactedThroughSeq > 0 with only 2 tail turns (< 4 turns) -> MUST preheat and include <earlier_summary>!
	segCompacted := "seg-compacted-tail"
	firstOld, lastOld := seedRegularTurns(t, st, "user-1", bot.ID, segCompacted, 2, now.Add(-60*time.Minute))
	_, lastTail := seedRegularTurns(t, st, "user-1", bot.ID, segCompacted, 2, now.Add(-25*time.Minute))
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    segCompacted,
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstOld,
		EndSeq:                lastTail,
		CompactedThroughSeq:   lastOld,
		CompactionSummary:     "此前已完成项目星火的架构评审与索引设计。",
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})
	enqueueTopicPreheat(t, st, "user-1", bot.ID, segCompacted, now.Add(time.Second))
	if processed, err := w.ProcessOne(ctx, now.Add(time.Second)); !processed || err != nil {
		t.Fatalf("compacted tail ProcessOne: processed=%v err=%v", processed, err)
	}
	reqs := fp.CapturedRequests()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 LLM call for compacted tail segment, got %d", len(reqs))
	}
	prompt := reqs[0].Messages[0].CombinedText()
	if !strings.Contains(prompt, "<earlier_summary>") || !strings.Contains(prompt, "项目星火的架构评审") {
		t.Fatalf("expected <earlier_summary> in compacted tail preheat prompt, got:\n%s", prompt)
	}
	gotSeg, _ := st.GetTopicSegmentByID(ctx, "user-1", segCompacted)
	if gotSeg.PreheatedThroughSeq != lastTail || gotSeg.PreheatedSummary == "" {
		t.Fatalf("expected preheated summary written through seq %d, got seq=%d summary=%q", lastTail, gotSeg.PreheatedThroughSeq, gotSeg.PreheatedSummary)
	}
}

func TestV29_TopicPreheat_SuccessAnchorsBudgetParamsBillingAndAttachmentSafety(t *testing.T) {
	ctx := context.Background()
	// Intentionally return a long summary (>300 tokens) omitting unfinished todos and opaque identifiers.
	longSummary := strings.Repeat("这是一个关于服务端架构升级、缓存前缀优化与灰度发布方案的详细过程回顾。", 18)
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{longSummary},
		Usage:  llm.TokenUsage{InputTokens: 320, OutputTokens: 280},
	})
	w, st, bot, _, auxMod := setupV29PreheatTest(t, fp)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	lastInter := now.Add(-15 * time.Minute)
	segID := "seg-full-success"

	firstSeq, _ := seedRegularTurns(t, st, "user-1", bot.ID, segID, 3, now.Add(-40*time.Minute))

	// Turn 4 includes system note header, XML block, opaque identifiers, and an attachment with ExtractedText.
	const fullDocSecret = "FULL_EXTRACTED_DOCUMENT_BODY_MUST_NOT_BE_SENT"
	u4, err := st.CreateMessage(ctx, store.Message{
		BotID:  bot.ID,
		UserID: "user-1",
		Role:   protocol.MessageRoleUser,
		Content: "[Message sent-at: 2026-12-28 11:40]\n<hot_memories>\nshould be stripped\n</hot_memories>\n" +
			"请排查 PR-901 和 /srv/fairy/config.yaml 以及 ovf_a1b2c3d4e5f6 的问题",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &segID,
		CreatedAt:      now.Add(-16 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateMessage u4: %v", err)
	}
	_, err = st.CreateAttachment(ctx, store.Attachment{
		ID:                 "att-preheat-1",
		UserID:             "user-1",
		BotID:              bot.ID,
		MessageID:          &u4.ID,
		Kind:               protocol.AttachmentKindDocument,
		Filename:           "runbook.pdf",
		MIMEType:           "application/pdf",
		SizeBytes:          4096,
		SHA256:             "sha-att-1",
		StorageKey:         "user-1/bot-1/runbook.pdf",
		SummaryPlaceholder: "[曾发送文档：runbook.pdf（5 页）]",
		ExtractedText:      fullDocSecret,
		Status:             protocol.AttachmentStatusAttached,
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	u4ID := u4.ID
	a4, err := st.CreateMessage(ctx, store.Message{
		BotID:               bot.ID,
		UserID:              "user-1",
		Role:                protocol.MessageRoleAssistant,
		Content:             "已定位配置项并列出待办。",
		ParentUserMessageID: &u4ID,
		TopicSegmentID:      &segID,
		TodoItems: []protocol.TodoItemDTO{
			{ID: "t1", Title: "已完成压测脚本", Status: protocol.TodoStatusCompleted},
			{ID: "t2", Title: "补充灰度回滚检查单", Status: protocol.TodoStatusPending},
		},
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: now.Add(-15 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateMessage a4: %v", err)
	}

	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    segID,
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstSeq,
		EndSeq:                a4.Seq,
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})

	enqueueTopicPreheat(t, st, "user-1", bot.ID, segID, now)
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("ProcessOne: processed=%v err=%v", processed, err)
	}

	// Assert LLM request parameters.
	reqs := fp.CapturedRequests()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 preheat LLM request, got %d", len(reqs))
	}
	req := reqs[0]
	if req.Model.ID != auxMod.ID {
		t.Fatalf("expected aux model %s, got %s", auxMod.ID, req.Model.ID)
	}
	if !req.DisableThinking {
		t.Fatalf("expected DisableThinking=true")
	}
	if req.Temperature == nil || *req.Temperature != 0.0 {
		t.Fatalf("expected Temperature=0.0, got %v", req.Temperature)
	}
	if req.MaxTokens != TopicPreheatMaxTokens {
		t.Fatalf("expected MaxTokens=%d, got %d", TopicPreheatMaxTokens, req.MaxTokens)
	}
	prompt := req.Messages[0].CombinedText()
	if strings.Contains(prompt, "[Message sent-at:") || strings.Contains(prompt, "<hot_memories>") {
		t.Fatalf("expected system note header and injected XML stripped from preheat prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "[曾发送文档：runbook.pdf（5 页）]") {
		t.Fatalf("expected attachment SummaryPlaceholder in prompt:\n%s", prompt)
	}
	if strings.Contains(prompt, fullDocSecret) {
		t.Fatalf("SECURITY VIOLATION: attachment ExtractedText leaked into preheat prompt")
	}

	// Assert written segment preheat fields + anchors + <= 300 tokens cap.
	gotSeg, err := st.GetTopicSegmentByID(ctx, "user-1", segID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if gotSeg.PreheatedThroughSeq != a4.Seq {
		t.Fatalf("expected preheated_through_seq=%d, got %d", a4.Seq, gotSeg.PreheatedThroughSeq)
	}
	if gotSeg.PreheatedAt == nil || !gotSeg.PreheatedAt.Equal(now) {
		t.Fatalf("expected preheated_at=%v, got %v", now, gotSeg.PreheatedAt)
	}
	if est := store.EstimateTokens(gotSeg.PreheatedSummary); est > 300 {
		t.Fatalf("expected preheated_summary <= 300 tokens, got %d tokens:\n%s", est, gotSeg.PreheatedSummary)
	}
	if strings.Contains(prompt, "<active_todos>") || strings.Contains(prompt, "补充灰度回滚检查单") {
		t.Fatalf("historical TodoItems must not be injected into preheat prompt:\n%s", prompt)
	}
	if strings.Contains(gotSeg.PreheatedSummary, "<active_todos>") || strings.Contains(gotSeg.PreheatedSummary, "补充灰度回滚检查单") {
		t.Fatalf("historical unfinished todo must not be injected into preheated_summary, got:\n%s", gotSeg.PreheatedSummary)
	}
	if strings.Contains(gotSeg.PreheatedSummary, "已完成压测脚本") {
		t.Fatalf("completed todo must not be force-appended to preheated_summary, got:\n%s", gotSeg.PreheatedSummary)
	}
	for _, wantID := range []string{"PR-901", "/srv/fairy/config.yaml", "ovf_a1b2c3d4e5f6"} {
		if !strings.Contains(gotSeg.PreheatedSummary, wantID) {
			t.Fatalf("expected identifier %q preserved in preheated_summary, got:\n%s", wantID, gotSeg.PreheatedSummary)
		}
	}

	// Assert usage billed under CallTypeContextCompact.
	entries, err := st.ListUsageEntries(ctx, store.UsageQueryFilter{
		CallTypes: []protocol.UsageCallType{protocol.CallTypeContextCompact},
	})
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 context_compact usage entry, got len=%d err=%v", len(entries), err)
	}
	if entries[0].InputTokens != 320 || entries[0].OutputTokens != 280 || entries[0].ModelID == nil || *entries[0].ModelID != auxMod.ID {
		t.Fatalf("unexpected usage ledger row: %+v", entries[0])
	}
}

func TestV29_TopicPreheat_IdempotentSameWatermarkZeroLLMCalls(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider(
		llm.FakeStreamStep{Chunks: []string{"首次预热摘要内容。"}, Usage: llm.TokenUsage{InputTokens: 100, OutputTokens: 20}},
		llm.FakeStreamStep{Chunks: []string{"第二次不应被触发。"}, Usage: llm.TokenUsage{InputTokens: 100, OutputTokens: 20}},
	)
	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	lastInter := now.Add(-15 * time.Minute)
	segID := "seg-idempotent"

	firstSeq, lastSeq := seedRegularTurns(t, st, "user-1", bot.ID, segID, 4, now.Add(-40*time.Minute))
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    segID,
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstSeq,
		EndSeq:                lastSeq,
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})

	// Run 1 -> succeeds and writes preheated_through_seq = lastSeq.
	enqueueTopicPreheat(t, st, "user-1", bot.ID, segID, now)
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("run 1 ProcessOne: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 1 {
		t.Fatalf("expected 1 LLM call after run 1, got %d", len(fp.CapturedRequests()))
	}

	// Run 2 at the same watermark -> MUST be 0 additional LLM calls!
	enqueueTopicPreheat(t, st, "user-1", bot.ID, segID, now.Add(time.Minute))
	if processed, err := w.ProcessOne(ctx, now.Add(time.Minute)); !processed || err != nil {
		t.Fatalf("run 2 ProcessOne: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 1 {
		t.Fatalf("expected 0 extra LLM calls on idempotent rerun, total calls=%d", len(fp.CapturedRequests()))
	}
}

func TestV29_TopicPreheat_DistributedLockConflictSkipsAndReleasesWith2mTTL(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{"获取锁后正常预热。"},
		Usage:  llm.TokenUsage{InputTokens: 90, OutputTokens: 20},
	})
	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	spyCache := &spyPreheatStateCache{StateCache: realtime.NewMemoryStateCache()}
	w.SetStateCache(spyCache)

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	lastInter := now.Add(-15 * time.Minute)
	segID := "seg-lock-test"
	firstSeq, lastSeq := seedRegularTurns(t, st, "user-1", bot.ID, segID, 4, now.Add(-40*time.Minute))
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    segID,
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstSeq,
		EndSeq:                lastSeq,
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})

	// Hold lock from another replica -> worker MUST skip gracefully with 0 LLM calls.
	expectedKey := "fairy:topic_preheat:lock:" + segID
	acquired, err := spyCache.StateCache.AcquireLock(ctx, expectedKey, "other-replica-token", 2*time.Minute)
	if err != nil || !acquired {
		t.Fatalf("pre-acquire lock: acquired=%v err=%v", acquired, err)
	}
	enqueueTopicPreheat(t, st, "user-1", bot.ID, segID, now)
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("contended ProcessOne: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 0 {
		t.Fatalf("expected 0 LLM calls when lock is held, got %d", len(fp.CapturedRequests()))
	}

	// Verify lock key prefix and 2m TTL.
	spyCache.mu.Lock()
	if len(spyCache.lockKeys) != 1 || spyCache.lockKeys[0] != expectedKey || spyCache.lockTTLs[0] != 2*time.Minute {
		t.Fatalf("unexpected lock key/ttl: keys=%v ttls=%v", spyCache.lockKeys, spyCache.lockTTLs)
	}
	spyCache.mu.Unlock()

	// Release competing lock -> next run acquires lock, executes preheat, and releases lock cleanly.
	_ = spyCache.StateCache.ReleaseLock(ctx, expectedKey, "other-replica-token")
	enqueueTopicPreheat(t, st, "user-1", bot.ID, segID, now.Add(time.Second))
	if processed, err := w.ProcessOne(ctx, now.Add(time.Second)); !processed || err != nil {
		t.Fatalf("uncontended ProcessOne: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 1 {
		t.Fatalf("expected 1 LLM call after lock released, got %d", len(fp.CapturedRequests()))
	}
	spyCache.mu.Lock()
	if len(spyCache.releaseKeys) != 1 || spyCache.releaseKeys[0] != expectedKey {
		t.Fatalf("expected lock released after completion, releaseKeys=%v", spyCache.releaseKeys)
	}
	spyCache.mu.Unlock()
}

func TestV29_TopicPreheat_ConcurrentSoftSwitchClosesSegment_ConditionalWriteIgnored(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider()
	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	lastInter := now.Add(-20 * time.Minute)
	segID := "seg-race-close"

	firstSeq, lastSeq := seedRegularTurns(t, st, "user-1", bot.ID, segID, 4, now.Add(-45*time.Minute))
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    segID,
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstSeq,
		EndSeq:                lastSeq,
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})

	// Simulate concurrent SwitchTopicSegmentAtomic closing segID while preheat LLM call is in-flight!
	fp.Handler = func(hCtx context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		_, _, switched, swErr := st.SwitchTopicSegmentAtomic(hCtx, store.SwitchTopicSegmentInput{
			UserID:            "user-1",
			BotID:             bot.ID,
			ExpectedOpenSegID: segID,
			ClosedEndSeq:      lastSeq,
			NewSegmentID:      "seg-new-epoch",
			NewStartSeq:       lastSeq + 1,
			CarryoverSummary:  "deterministic carryover",
			Now:               now,
		})
		if swErr != nil || !switched {
			t.Errorf("concurrent SwitchTopicSegmentAtomic failed: switched=%v err=%v", switched, swErr)
		}
		return llm.FakeStreamStep{
			Chunks: []string{"LATE_STALE_PREHEAT_SUMMARY_MUST_NOT_OVERWRITE_CLOSED"},
			Usage:  llm.TokenUsage{InputTokens: 100, OutputTokens: 25},
		}
	}

	enqueueTopicPreheat(t, st, "user-1", bot.ID, segID, now)
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("concurrent close ProcessOne: processed=%v err=%v", processed, err)
	}

	closedSeg, err := st.GetTopicSegmentByID(ctx, "user-1", segID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if closedSeg.Status != store.TopicSegmentClosed {
		t.Fatalf("expected segment status=closed, got %s", closedSeg.Status)
	}
	if closedSeg.PreheatedSummary != "" || closedSeg.PreheatedThroughSeq != 0 {
		t.Fatalf("closed segment MUST NOT be dirty-written by late preheat, got summary=%q seq=%d", closedSeg.PreheatedSummary, closedSeg.PreheatedThroughSeq)
	}
}

func TestV29_TopicPreheat_NoAuxiliaryModelSkipsGracefullyNeverCallsMainModel(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{"Should use compact aux only when configured"},
		Usage:  llm.TokenUsage{InputTokens: 80, OutputTokens: 20},
	})
	// setupWorkerTest only configures active default main model m1 (neither extract_model_id nor context_compact_model_id).
	w, st, _, bot := setupWorkerTest(t, fp)
	w.router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	var logBuf bytes.Buffer
	w.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	lastInter := now.Add(-15 * time.Minute)
	segID := "seg-no-aux"
	firstSeq, lastSeq := seedRegularTurns(t, st, "user-1", bot.ID, segID, 4, now.Add(-40*time.Minute))
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    segID,
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstSeq,
		EndSeq:                lastSeq,
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})

	enqueueTopicPreheat(t, st, "user-1", bot.ID, segID, now)
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("no-aux ProcessOne expected graceful skip: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 0 {
		t.Fatalf("CRITICAL: topic_preheat MUST NOT fall back to default main model m1, got %d calls", len(fp.CapturedRequests()))
	}
	if !strings.Contains(logBuf.String(), "no auxiliary model configured") {
		t.Fatalf("expected structured info log for skipped preheat, got:\n%s", logBuf.String())
	}

	// Verify job was marked completed (not failed/retried).
	jobs, _ := st.ListJobs(ctx, store.JobStatusDone)
	if len(jobs) != 1 {
		t.Fatalf("expected skipped preheat job completed cleanly, got %+v", jobs)
	}

	// Now bind ONLY context_compact_model_id (extract_model_id still unset) -> MUST use context_compact_model_id!
	compactMod, err := st.CreateModel(ctx, store.Model{
		ID:              "m-aux-compact",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-mini",
		DisplayName:     "Compact Aux",
		IsEnabled:       false,
	})
	if err != nil {
		t.Fatalf("CreateModel compact aux: %v", err)
	}
	rawCompactID, _ := json.Marshal(compactMod.ID)
	_, _ = st.SetSetting(ctx, "context_compact_model_id", rawCompactID)

	enqueueTopicPreheat(t, st, "user-1", bot.ID, segID, now.Add(time.Second))
	if processed, err := w.ProcessOne(ctx, now.Add(time.Second)); !processed || err != nil {
		t.Fatalf("compact-aux ProcessOne: processed=%v err=%v", processed, err)
	}
	reqs := fp.CapturedRequests()
	if len(reqs) != 1 || reqs[0].Model.ID != compactMod.ID {
		t.Fatalf("expected preheat to use context_compact_model_id %s, got %+v", compactMod.ID, reqs)
	}
}

func TestV29_TopicCompact_ReusesCompletePreheatedSummarySkipsLLMAndRefreshesSearchTokens(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{`{"summary":"SHOULD NOT CALL LLM","key_entities":[]}`},
		Usage:  llm.TokenUsage{InputTokens: 100, OutputTokens: 20},
	})
	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	segID := "seg-reuse-preheat"

	firstSeq, lastSeq := seedRegularTurns(t, st, "user-1", bot.ID, segID, 2, now.Add(-30*time.Minute))
	preheatedAt := now.Add(-5 * time.Minute)
	const preSummary = "星火项目 PostgreSQL 分区方案已确认，关联 PR-778 与 /srv/db/partition.sql。"
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                  segID,
		UserID:              "user-1",
		BotID:               bot.ID,
		StartSeq:            firstSeq,
		EndSeq:              lastSeq,
		PreheatedSummary:    preSummary,
		PreheatedThroughSeq: lastSeq, // >= EndSeq -> 100% coverage!
		PreheatedAt:         &preheatedAt,
		Status:              store.TopicSegmentClosed,
	})

	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID, "segment_id": segID})
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindTopicCompact,
		DedupeKey: "topic_compact:" + segID,
		Payload:   payload,
		RunAfter:  now,
	})

	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("ProcessOne topic_compact reuse: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 0 {
		t.Fatalf("expected 0 summary LLM calls when preheated_through_seq >= end_seq, got %d", len(fp.CapturedRequests()))
	}

	updated, err := st.GetTopicSegmentByID(ctx, "user-1", segID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if updated.Summary != preSummary {
		t.Fatalf("expected Summary reused verbatim from PreheatedSummary, got %q", updated.Summary)
	}
	if len(updated.Embedding) == 0 {
		t.Fatalf("expected Embedding backfilled on reused segment")
	}
	if strings.TrimSpace(updated.SearchTokens) == "" {
		t.Fatalf("expected SearchTokens (search_tsv equivalent) refreshed on UpdateTopicSegment")
	}
	joinedEnt := strings.Join(updated.KeyEntities, ",")
	if !strings.Contains(joinedEnt, "PR-778") || !strings.Contains(joinedEnt, "/srv/db/partition.sql") {
		t.Fatalf("expected pure-Go extracted identifiers in KeyEntities, got %v", updated.KeyEntities)
	}
}

func TestV29_TopicCompact_DeterministicFallbackWhenNoModelOrLLMFailure(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	// Subcase A: No models configured at all -> falls back to CompactionSummary -> pure Go rule summary, writes SearchTokens.
	stA := store.NewMemoryStore()
	botA, _ := stA.CreateBot(ctx, store.Bot{ID: "bot-a", UserID: "user-1", Name: "Fairy"})
	wA := New(stA, nil, nil, nil, nil)

	u1, _ := stA.CreateMessage(ctx, store.Message{
		BotID:   botA.ID,
		UserID:  "user-1",
		Role:    protocol.MessageRoleUser,
		Content: "[Message sent-at: 2026-12-28 10:00]\n我们需要推进星火项目的 ISSUE-555 分库方案",
		Status:  protocol.MessageStatusCompleted,
	})
	u1ID := u1.ID
	a1, _ := stA.CreateMessage(ctx, store.Message{
		BotID:               botA.ID,
		UserID:              "user-1",
		Role:                protocol.MessageRoleAssistant,
		Content:             "已确认按月分区并归档历史冷数据。",
		ParentUserMessageID: &u1ID,
		Status:              protocol.MessageStatusCompleted,
	})
	segA, _ := stA.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-fallback-rules",
		UserID:   "user-1",
		BotID:    botA.ID,
		StartSeq: u1.Seq,
		EndSeq:   a1.Seq,
		Status:   store.TopicSegmentClosed,
	})
	pA, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": botA.ID, "segment_id": segA.ID})
	_, _ = stA.EnqueueJob(ctx, store.BGJob{Kind: store.JobKindTopicCompact, DedupeKey: "tc:" + segA.ID, Payload: pA, RunAfter: now})
	if processed, err := wA.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("no-model fallback ProcessOne: processed=%v err=%v", processed, err)
	}
	gotA, _ := stA.GetTopicSegmentByID(ctx, "user-1", segA.ID)
	if gotA.Summary == "" || strings.TrimSpace(gotA.SearchTokens) == "" {
		t.Fatalf("expected fallback Summary & SearchTokens written, got summary=%q tokens=%q", gotA.Summary, gotA.SearchTokens)
	}
	if strings.Contains(gotA.Summary, "[Message sent-at:") {
		t.Fatalf("expected system note header stripped from rule fallback summary, got:\n%s", gotA.Summary)
	}
	if !strings.Contains(gotA.Summary, "ISSUE-555") || store.EstimateTokens(gotA.Summary) > 300 {
		t.Fatalf("expected identifier preserved within 300 tokens, got est=%d summary=%q", store.EstimateTokens(gotA.Summary), gotA.Summary)
	}

	// Subcase B: LLM fails with Gemini key & PII -> fallback prefers partial PreheatedSummary, then CompactionSummary,
	// persists Summary + SearchTokens + Embedding, and logs ONLY sanitized error (zero key/PII leak).
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Err: errors.New(`POST https://generativelanguage.googleapis.com/v1beta/models/gemini:streamGenerateContent?key=AIzaPreHeatSecret999: status 500 body: SECRET_PREHEAT_PII`),
	})
	wB, stB, botB, _, _ := setupV29PreheatTest(t, fp)
	var logBuf bytes.Buffer
	wB.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	firstB, lastB := seedRegularTurns(t, stB, "user-1", botB.ID, "seg-llm-err", 2, now.Add(-20*time.Minute))
	_, _ = stB.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                  "seg-llm-err",
		UserID:              "user-1",
		BotID:               botB.ID,
		StartSeq:            firstB,
		EndSeq:              lastB,
		PreheatedSummary:    "半程预热摘要：涵盖核心方案与 PR-404。",
		PreheatedThroughSeq: firstB, // < EndSeq -> triggers LLM compact which fails!
		CompactionSummary:   "更早的压缩摘要",
		Status:              store.TopicSegmentClosed,
	})
	pB, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": botB.ID, "segment_id": "seg-llm-err"})
	_, _ = stB.EnqueueJob(ctx, store.BGJob{Kind: store.JobKindTopicCompact, DedupeKey: "tc:seg-llm-err", Payload: pB, RunAfter: now})
	if processed, err := wB.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("llm-fail fallback ProcessOne: processed=%v err=%v", processed, err)
	}
	gotB, _ := stB.GetTopicSegmentByID(ctx, "user-1", "seg-llm-err")
	if !strings.Contains(gotB.Summary, "半程预热摘要") || strings.TrimSpace(gotB.SearchTokens) == "" || len(gotB.Embedding) == 0 {
		t.Fatalf("expected fallback from PreheatedSummary + SearchTokens + Embedding, got %+v", gotB)
	}
	if strings.Contains(logBuf.String(), "AIzaPreHeatSecret999") || strings.Contains(logBuf.String(), "SECRET_PREHEAT_PII") {
		t.Fatalf("SECURITY LEAK in topic_compact logs:\n%s", logBuf.String())
	}
}

func TestV29_TopicPreheat_ErrorSanitizationRedline_NoSecretOrPIIInLogsOrBGJobs(t *testing.T) {
	ctx := context.Background()
	const (
		secretKey = "AIzaPreHeatSecret999"
		userPII   = "SECRET_PREHEAT_PII"
	)
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Err: fmt.Errorf("Post \"https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:streamGenerateContent?key=%s\": api error 500: upstream echoed %s", secretKey, userPII),
	})
	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	var logBuf bytes.Buffer
	w.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	lastInter := now.Add(-15 * time.Minute)
	segID := "seg-secret-redline"

	var firstSeq, lastSeq int64
	for i := 1; i <= 4; i++ {
		uMsg, _ := st.CreateMessage(ctx, store.Message{
			BotID:          bot.ID,
			UserID:         "user-1",
			Role:           protocol.MessageRoleUser,
			Content:        fmt.Sprintf("turn %d contains %s", i, userPII),
			Status:         protocol.MessageStatusCompleted,
			TopicSegmentID: &segID,
			CreatedAt:      now.Add(-time.Duration(30-i) * time.Minute),
		})
		if firstSeq == 0 {
			firstSeq = uMsg.Seq
		}
		lastSeq = uMsg.Seq
	}
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    segID,
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstSeq,
		EndSeq:                lastSeq,
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})

	enqueueTopicPreheat(t, st, "user-1", bot.ID, segID, now)
	processed, err := w.ProcessOne(ctx, now)
	if !processed || err == nil {
		t.Fatalf("expected sanitized provider error, got processed=%v err=%v", processed, err)
	}

	// Check returned error.
	if strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), userPII) || strings.Contains(err.Error(), "?key=") {
		t.Fatalf("SECURITY LEAK in returned error: %q", err.Error())
	}

	// Check captured structured logs.
	logOut := logBuf.String()
	if strings.Contains(logOut, secretKey) || strings.Contains(logOut, userPII) || strings.Contains(logOut, "?key=") {
		t.Fatalf("SECURITY LEAK in worker logs:\n%s", logOut)
	}

	// Check bg_jobs.last_error persisted by FailJob.
	jobs, listErr := st.ListJobs(ctx, "")
	if listErr != nil || len(jobs) != 1 {
		t.Fatalf("ListJobs: len=%d err=%v", len(jobs), listErr)
	}
	if strings.TrimSpace(jobs[0].LastError) == "" {
		t.Fatalf("expected sanitized last_error recorded on bg_job, got %+v", jobs[0])
	}
	lastErrStr := jobs[0].LastError
	if strings.Contains(lastErrStr, secretKey) || strings.Contains(lastErrStr, userPII) || strings.Contains(lastErrStr, "?key=") {
		t.Fatalf("SECURITY LEAK in bg_jobs.last_error: %q", lastErrStr)
	}
}

func TestV29_TopicPreheat_MultiTenantIsolation(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{"Should never run across tenant boundary"},
		Usage:  llm.TokenUsage{InputTokens: 50, OutputTokens: 10},
	})
	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	lastInter := now.Add(-20 * time.Minute)
	segID := "seg-tenant-a"

	firstSeq, lastSeq := seedRegularTurns(t, st, "user-1", bot.ID, segID, 4, now.Add(-40*time.Minute))
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    segID,
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              firstSeq,
		EndSeq:                lastSeq,
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})

	// Cross-tenant payload (user-2 attempting to preheat user-1's segment) -> gracefully skipped, 0 LLM calls.
	enqueueTopicPreheat(t, st, "user-2", bot.ID, segID, now)
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("cross-tenant ProcessOne: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 0 {
		t.Fatalf("expected 0 LLM calls on cross-tenant segment attempt, got %d", len(fp.CapturedRequests()))
	}
}

func TestV29_P2_5_TopicCompactIgnoresScheduledBroadcastTodos(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	st := store.NewMemoryStore()
	bot, _ := st.CreateBot(ctx, store.Bot{ID: "bot-compact-todo", UserID: "user-1", Name: "Fairy"})
	w := New(st, nil, nil, nil, nil)

	segID := "seg-compact-sched-todo"
	u1, _ := st.CreateMessage(ctx, store.Message{
		BotID:          bot.ID,
		UserID:         "user-1",
		Role:           protocol.MessageRoleUser,
		Content:        "请推进星火项目分区改造",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &segID,
	})
	u1ID := u1.ID
	_, _ = st.CreateMessage(ctx, store.Message{
		BotID:               bot.ID,
		UserID:              "user-1",
		Role:                protocol.MessageRoleAssistant,
		Content:             "已拆解分区改造待办。",
		ParentUserMessageID: &u1ID,
		TopicSegmentID:      &segID,
		TodoItems: []protocol.TodoItemDTO{
			{ID: "t-user", Title: "用户真实待办项", Status: protocol.TodoStatusPending},
		},
		Status: protocol.MessageStatusCompleted,
	})
	// Trailing unattended scheduled broadcast carrying its own TodoItems (ParentUserMessageID == nil).
	schedMsg, _ := st.CreateMessage(ctx, store.Message{
		BotID:          bot.ID,
		UserID:         "user-1",
		Role:           protocol.MessageRoleAssistant,
		Content:        "每日定时播报：监控指标正常。",
		TopicSegmentID: &segID,
		TodoItems: []protocol.TodoItemDTO{
			{ID: "t-sched", Title: "定时播报待办不可污染", Status: protocol.TodoStatusPending},
		},
		Status: protocol.MessageStatusCompleted,
	})
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       segID,
		UserID:   "user-1",
		BotID:    bot.ID,
		StartSeq: u1.Seq,
		EndSeq:   schedMsg.Seq,
		Status:   store.TopicSegmentClosed,
	})

	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID, "segment_id": segID})
	_, _ = st.EnqueueJob(ctx, store.BGJob{Kind: store.JobKindTopicCompact, DedupeKey: "tc:" + segID, Payload: payload, RunAfter: now})
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("ProcessOne: processed=%v err=%v", processed, err)
	}
	got, err := st.GetTopicSegmentByID(ctx, "user-1", segID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if strings.Contains(got.Summary, "用户真实待办项") || strings.Contains(got.Summary, "<active_todos>") {
		t.Fatalf("historical TodoItems must not be injected into topic_compact summary:\n%s", got.Summary)
	}
	if strings.Contains(got.Summary, "定时播报待办不可污染") {
		t.Fatalf("scheduled broadcast todo polluted topic_compact summary:\n%s", got.Summary)
	}
}

func TestV29_P2_6_TopicPreheatIgnoresSystemPrefixPromptTokens(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{"Should NOT preheat short 1-turn chat"},
		Usage:  llm.TokenUsage{InputTokens: 50, OutputTokens: 10},
	})
	w, st, bot, _, _ := setupV29PreheatTest(t, fp)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	lastInter := now.Add(-15 * time.Minute)
	segID := "seg-short-high-prompt"

	u1, _ := st.CreateMessage(ctx, store.Message{
		BotID:          bot.ID,
		UserID:         "user-1",
		Role:           protocol.MessageRoleUser,
		Content:        "你好",
		TokenCount:     4,
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &segID,
		CreatedAt:      now.Add(-16 * time.Minute),
	})
	u1ID := u1.ID
	a1, _ := st.CreateMessage(ctx, store.Message{
		BotID:               bot.ID,
		UserID:              "user-1",
		Role:                protocol.MessageRoleAssistant,
		Content:             "你好！有什么可以帮您？",
		TokenCount:          12,
		ParentUserMessageID: &u1ID,
		Status:              protocol.MessageStatusCompleted,
		TopicSegmentID:      &segID,
		CreatedAt:           lastInter,
	})
	_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    segID,
		UserID:                "user-1",
		BotID:                 bot.ID,
		StartSeq:              u1.Seq,
		EndSeq:                a1.Seq,
		LastPromptInputTokens: 5000, // Static SystemPrefix + tools[] baseline, NOT conversation volume!
		CompactedThroughSeq:   0,
		LastUserInteractionAt: &lastInter,
		Status:                store.TopicSegmentOpen,
	})

	enqueueTopicPreheat(t, st, "user-1", bot.ID, segID, now)
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("ProcessOne: processed=%v err=%v", processed, err)
	}
	if len(fp.CapturedRequests()) != 0 {
		t.Fatalf("expected 0 preheat LLM calls for 1-turn short chat despite LastPromptInputTokens=5000, got %d", len(fp.CapturedRequests()))
	}
}
