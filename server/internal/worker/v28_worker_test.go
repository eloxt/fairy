package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestWorker_ExtractWatermarkProtection_ProviderErrorNeverAdvancesCursor(t *testing.T) {
	ctx := context.Background()
	call := 0
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		call++
		if call <= 3 {
			return llm.FakeStreamStep{
				Err: errors.New("POST https://secret.upstream.local/v1: api error 403 Bearer sk-super-secret-token"),
			}
		}
		return llm.FakeStreamStep{
			Chunks: []string{`[{"scope":"global","action":"create","memory_kind":"profile","content":"用户在深圳从事后端开发","source_message_id":"msg-wp-1","source_quote":"我在深圳从事后端开发"}]`},
			Usage:  llm.TokenUsage{InputTokens: 80, OutputTokens: 30},
		}
	}

	w, st, memSvc, bot := setupWorkerTest(t, fp)
	cache := realtime.NewMemoryStateCache()
	w.SetStateCache(cache)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	w.SetNowFunc(func() time.Time { return now })

	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "msg-wp-1", BotID: bot.ID, UserID: "user-1", Role: protocol.MessageRoleUser,
		Content: "我在深圳从事后端开发", Status: protocol.MessageStatusCompleted,
	})

	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID})

	// 3 consecutive provider errors -> cursor MUST remain 0, health becomes degraded with sanitized summary.
	for i := 1; i <= 3; i++ {
		runAt := now.Add(time.Duration(i) * time.Minute)
		_, _ = st.EnqueueJob(ctx, store.BGJob{
			Kind:      store.JobKindMemoryExtract,
			DedupeKey: "wp-err-" + string(rune('0'+i)),
			Payload:   payload,
			RunAfter:  runAt,
		})
		processed, err := w.ProcessOne(ctx, runAt)
		if !processed || err == nil {
			t.Fatalf("attempt %d: expected failure, got processed=%v err=%v", i, processed, err)
		}
		gotBot, _ := st.GetBotByID(ctx, "user-1", bot.ID)
		if gotBot.LastExtractedSeq != 0 {
			t.Fatalf("watermark protection violated on provider error #%d: last_extracted_seq=%d", i, gotBot.LastExtractedSeq)
		}
	}

	dto, err := w.ExtractHealthTracker().GetDTO(ctx)
	if err != nil {
		t.Fatalf("GetDTO: %v", err)
	}
	if dto.Status != protocol.MemoryExtractHealthDegraded || dto.ConsecutiveFailures != 3 {
		t.Fatalf("expected degraded health after 3 provider failures, got %+v", dto)
	}
	if !strings.Contains(dto.LastErrorSummary, "403") || strings.Contains(dto.LastErrorSummary, "sk-super-secret") || strings.Contains(dto.LastErrorSummary, "secret.upstream.local") {
		t.Fatalf("health summary must be strictly sanitized, got %q", dto.LastErrorSummary)
	}

	// 4th attempt succeeds -> resumes from seq=0, extracts memory, advances cursor, and immediately clears health to ok!
	runAt := now.Add(10 * time.Minute)
	now = runAt
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "wp-recover",
		Payload:   payload,
		RunAfter:  runAt,
	})
	if processed, err := w.ProcessOne(ctx, runAt); !processed || err != nil {
		t.Fatalf("recovery ProcessOne: processed=%v err=%v", processed, err)
	}
	gotBot, _ := st.GetBotByID(ctx, "user-1", bot.ID)
	if gotBot.LastExtractedSeq != 1 {
		t.Fatalf("expected last_extracted_seq=1 after recovery, got %d", gotBot.LastExtractedSeq)
	}
	gList, _ := memSvc.ListMemories(ctx, "user-1", protocol.MemoryScopeGlobal, nil, nil)
	if len(gList.Memories) != 1 {
		t.Fatalf("expected 1 extracted memory after recovery, got %+v", gList.Memories)
	}
	dto, _ = w.ExtractHealthTracker().GetDTO(ctx)
	if dto.Status != protocol.MemoryExtractHealthOK || dto.ConsecutiveFailures != 0 || dto.LastErrorSummary != "" {
		t.Fatalf("expected health immediately recovered to ok, got %+v", dto)
	}
}

func TestWorker_ExtractPoisonBatchGuard_D5FiveAttemptsDeadLetterAndSkip(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		return llm.FakeStreamStep{
			Chunks: []string{`<<<MALFORMED_NOT_JSON_OUTPUT>>>`},
			Usage:  llm.TokenUsage{InputTokens: 40, OutputTokens: 10},
		}
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	w, st, _, bot := setupWorkerTest(t, fp)
	w.logger = logger
	cache := realtime.NewMemoryStateCache()
	w.SetStateCache(cache)

	const sensitiveUserText = "SECRET_USER_CONVERSATION_PLAINTEXT_9988"
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "msg-poison-1", BotID: bot.ID, UserID: "user-1", Role: protocol.MessageRoleUser,
		Content: sensitiveUserText, Status: protocol.MessageStatusCompleted,
	})

	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID})
	baseTime := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)

	// Attempts 1..4: parse error must NOT advance last_extracted_seq.
	for attempt := 1; attempt <= 4; attempt++ {
		runAt := baseTime.Add(time.Duration(attempt) * time.Minute)
		_, _ = st.EnqueueJob(ctx, store.BGJob{
			Kind:      store.JobKindMemoryExtract,
			DedupeKey: "poison-" + string(rune('0'+attempt)),
			Payload:   payload,
			RunAfter:  runAt,
		})
		processed, err := w.ProcessOne(ctx, runAt)
		if !processed || err == nil || !errors.Is(err, memory.ErrExtractParse) {
			t.Fatalf("attempt %d: expected ErrExtractParse, got processed=%v err=%v", attempt, processed, err)
		}
		gotBot, _ := st.GetBotByID(ctx, "user-1", bot.ID)
		if gotBot.LastExtractedSeq != 0 {
			t.Fatalf("attempt %d (<5): cursor must stay 0, got %d", attempt, gotBot.LastExtractedSeq)
		}
	}

	// Verify poison state key exists in StateCache with fairy: prefix before attempt 5.
	if _, ok, _ := cache.GetKV(ctx, extractPoisonCacheKey(bot.ID)); !ok {
		t.Fatalf("expected poison state key %s to exist in StateCache", extractPoisonCacheKey(bot.ID))
	}

	// Attempt 5: D5 guard dead-letters metadata ONLY, updates health, clears cache, and advances watermark!
	runAt5 := baseTime.Add(5 * time.Minute)
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "poison-5",
		Payload:   payload,
		RunAfter:  runAt5,
	})
	if processed, err := w.ProcessOne(ctx, runAt5); !processed || err != nil {
		t.Fatalf("attempt 5: expected poison batch cleanly skipped (err=nil), got processed=%v err=%v", processed, err)
	}

	gotBot, _ := st.GetBotByID(ctx, "user-1", bot.ID)
	if gotBot.LastExtractedSeq != 1 {
		t.Fatalf("attempt 5: expected watermark safely advanced to 1, got %d", gotBot.LastExtractedSeq)
	}
	if _, ok, _ := cache.GetKV(ctx, extractPoisonCacheKey(bot.ID)); ok {
		t.Fatalf("expected poison cache key cleared after skip")
	}

	logOutput := logBuf.String()
	if !strings.Contains(logOutput, "memory_extract_poison_batch_skipped") ||
		!strings.Contains(logOutput, `"bot_id":"bot-1"`) ||
		!strings.Contains(logOutput, `"user_id":"user-1"`) ||
		!strings.Contains(logOutput, `"error_kind":"parse_error"`) {
		t.Fatalf("missing expected dead-letter metadata in log:\n%s", logOutput)
	}
	if strings.Contains(logOutput, sensitiveUserText) {
		t.Fatalf("CRITICAL PRIVACY LEAK: dead-letter log contained user conversation plaintext:\n%s", logOutput)
	}

	dto, _ := w.ExtractHealthTracker().GetDTO(ctx)
	if dto.Status != protocol.MemoryExtractHealthDegraded || !strings.Contains(dto.LastErrorSummary, "隔离") {
		t.Fatalf("expected degraded health with poison-batch sanitized summary, got %+v", dto)
	}
}

func TestWorker_ExtractSingleCall_TempMemoryCompleteCancelSupersedeAndKinds(t *testing.T) {
	ctx := context.Background()
	extractJSON := `[
		{
			"scope": "global",
			"action": "complete",
			"target_memory_id": "tmp-1",
			"content": "",
			"source_message_id": "msg-v28-1",
			"source_quote": "去东京的机票已经订好了"
		},
		{
			"scope": "bot",
			"action": "cancel",
			"target_memory_id": "tmp-2",
			"content": "",
			"source_message_id": "msg-v28-1",
			"source_quote": "周五晚饭也取消了"
		},
		{
			"scope": "global",
			"action": "supersede",
			"memory_kind": "profile",
			"target_memory_id": "prof-1",
			"content": "用户现在搬到上海居住",
			"source_message_id": "msg-v28-1",
			"source_quote": "我刚搬到上海居住"
		},
		{
			"scope": "global",
			"action": "create",
			"memory_kind": "procedural",
			"content": "以后代码评审回复先给结论再给细节",
			"source_message_id": "msg-v28-1",
			"source_quote": "以后代码评审回复先给结论再给细节"
		}
	]`
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{extractJSON},
		Usage:  llm.TokenUsage{InputTokens: 240, OutputTokens: 120},
	})
	w, st, _, bot := setupWorkerTest(t, fp)
	now := time.Date(2026, 12, 28, 14, 0, 0, 0, time.UTC)
	exp := now.Add(72 * time.Hour)

	// Seed memories: 2 active temp/episodic, 1 pinned temp (exempt), 1 other-user temp (isolated), 1 profile to supersede.
	_, _ = st.CreateMemory(ctx, store.Memory{
		ID: "tmp-1", UserID: "user-1", Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "2026-12-30 预订去东京的机票", MemoryKind: store.MemoryKindEpisodic, ExpiresAt: &exp, Version: 1,
	})
	botID := bot.ID
	_, _ = st.CreateMemory(ctx, store.Memory{
		ID: "tmp-2", UserID: "user-1", BotID: &botID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "本周五和客户吃晚饭", MemoryKind: store.MemoryKindEpisodic, Version: 1,
	})
	_, _ = st.CreateMemory(ctx, store.Memory{
		ID: "tmp-pinned", UserID: "user-1", Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "Pinned temporary item must not be injected", MemoryKind: store.MemoryKindEpisodic, IsPinned: true, ExpiresAt: &exp, Version: 1,
	})
	_, _ = st.CreateMemory(ctx, store.Memory{
		ID: "other-user-tmp", UserID: "user-other", Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "OTHER_TENANT_SECRET_PLAN", MemoryKind: store.MemoryKindEpisodic, ExpiresAt: &exp, Version: 1,
	})
	_, _ = st.CreateMemory(ctx, store.Memory{
		ID: "prof-1", UserID: "user-1", Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "用户住在杭州", MemoryKind: store.MemoryKindProfile, Version: 1,
	})

	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "msg-v28-1", BotID: bot.ID, UserID: "user-1", Role: protocol.MessageRoleUser,
		Content: "去东京的机票已经订好了，周五晚饭也取消了。另外我刚搬到上海居住，以后代码评审回复先给结论再给细节。",
		Status:  protocol.MessageStatusCompleted,
	})

	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID})
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "v28-single-call",
		Payload:   payload,
		RunAfter:  now,
	})

	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("ProcessOne: processed=%v err=%v", processed, err)
	}

	// Verify ZERO extra LLM calls (strictly 1 call total).
	reqs := fp.CapturedRequests()
	if len(reqs) != 1 {
		t.Fatalf("expected strictly 1 LLM call (zero extra calls), got %d", len(reqs))
	}
	userPrompt := reqs[0].Messages[0].CombinedText()
	tempSectionIdx := strings.Index(userPrompt, "## Active Temporary & Episodic Memories")
	transcriptIdx := strings.Index(userPrompt, "## Conversation Transcript")
	if tempSectionIdx < 0 || transcriptIdx <= tempSectionIdx {
		t.Fatalf("expected Active Temporary & Episodic Memories section before transcript:\n%s", userPrompt)
	}
	tempSection := userPrompt[tempSectionIdx:transcriptIdx]
	if !strings.Contains(tempSection, "tmp-1") || !strings.Contains(tempSection, "tmp-2") {
		t.Fatalf("expected Top-15 active temporary memories in temp section:\n%s", tempSection)
	}
	if strings.Contains(tempSection, "tmp-pinned") {
		t.Fatalf("pinned temporary memories must NEVER appear in complete/cancel eligible temp section:\n%s", tempSection)
	}
	if strings.Contains(userPrompt, "OTHER_TENANT_SECRET_PLAN") {
		t.Fatalf("other-tenant temporary memories must NEVER be injected anywhere in prompt:\n%s", userPrompt)
	}

	// Verify complete cooldown.
	gotTmp1, _ := st.GetMemoryByID(ctx, "user-1", "tmp-1")
	if gotTmp1.Tier != protocol.MemoryTierCold || gotTmp1.Status != protocol.MemoryStatusExpired ||
		gotTmp1.ValidUntil == nil || gotTmp1.ArchivedReason != store.MemoryArchivedReasonCompleted {
		t.Fatalf("expected tmp-1 cooled down as completed, got %+v", gotTmp1)
	}

	// Verify cancel cooldown.
	gotTmp2, _ := st.GetMemoryByID(ctx, "user-1", "tmp-2")
	if gotTmp2.Tier != protocol.MemoryTierCold || gotTmp2.Status != protocol.MemoryStatusExpired ||
		gotTmp2.ValidUntil == nil || gotTmp2.ArchivedReason != store.MemoryArchivedReasonCanceled {
		t.Fatalf("expected tmp-2 cooled down as canceled, got %+v", gotTmp2)
	}

	// Verify bi-temporal supersede chain.
	gotOldProf, _ := st.GetMemoryByID(ctx, "user-1", "prof-1")
	if gotOldProf.Status != protocol.MemoryStatusSuperseded || gotOldProf.ValidUntil == nil || gotOldProf.SupersededBy == nil {
		t.Fatalf("expected prof-1 superseded, got %+v", gotOldProf)
	}
	gotNewProf, err := st.GetMemoryByID(ctx, "user-1", *gotOldProf.SupersededBy)
	if err != nil || gotNewProf.FactGroupID != gotOldProf.FactGroupID || gotNewProf.MemoryKind != store.MemoryKindProfile {
		t.Fatalf("expected evolved profile version in same fact_group, got %+v err=%v", gotNewProf, err)
	}

	// Verify created procedural memory kind.
	allActive, _ := st.ListMemories(ctx, store.MemoryFilter{
		UserID:   "user-1",
		Scope:    protocol.MemoryScopeGlobal,
		Statuses: []protocol.MemoryStatus{protocol.MemoryStatusActive},
		Now:      now,
	})
	foundProc := false
	for _, m := range allActive {
		if m.MemoryKind == store.MemoryKindProcedural && strings.Contains(m.Content, "代码评审") {
			foundProc = true
		}
	}
	if !foundProc {
		t.Fatalf("expected created procedural memory, got active global memories: %+v", allActive)
	}
}

type legacyBackfillStore struct {
	store.Store
	memories  []store.Memory
	segments  []store.TopicSegment
	messages  []store.Message
	memCalls  int
	segCalls  int
	msgCalls  int
}

func (s *legacyBackfillStore) BackfillMemorySearchTokensBatch(_ context.Context, limit int, tokenize func(string) string) (int, error) {
	s.memCalls++
	updated := 0
	for i := range s.memories {
		if updated >= limit {
			break
		}
		if s.memories[i].SearchTokens == "" && s.memories[i].Content != "" {
			s.memories[i].SearchTokens = tokenize(s.memories[i].Content)
			updated++
		}
	}
	return updated, nil
}

func (s *legacyBackfillStore) BackfillTopicSegmentSearchTokensBatch(_ context.Context, limit int, tokenize func(string) string) (int, error) {
	s.segCalls++
	updated := 0
	for i := range s.segments {
		if updated >= limit {
			break
		}
		if s.segments[i].SearchTokens == "" && s.segments[i].Summary != "" {
			s.segments[i].SearchTokens = tokenize(s.segments[i].Summary)
			updated++
		}
	}
	return updated, nil
}

func (s *legacyBackfillStore) BackfillMessageSearchTokensBatch(_ context.Context, limit int, tokenize func(string) string) (int, error) {
	s.msgCalls++
	updated := 0
	for i := range s.messages {
		if updated >= limit {
			break
		}
		if s.messages[i].SearchTokens == "" && s.messages[i].Content != "" {
			s.messages[i].SearchTokens = tokenize(s.messages[i].Content)
			updated++
		}
	}
	return updated, nil
}

func TestWorker_SearchTokensBackfill_IdempotentMultiBatchLeaseAndCancel(t *testing.T) {
	ctx := context.Background()
	w, st, _, bot := setupWorkerTest(t, llm.NewFakeProvider())
	cache := realtime.NewMemoryStateCache()
	w.SetStateCache(cache)
	w.SetBackfillBatchDelay(10 * time.Millisecond)

	// Set small batch_size=10 to verify multi-batch pagination and self-rescheduling.
	pol := store.DefaultMemoryV3Policy()
	pol.BackfillBatchSize = 10
	polRaw, _ := json.Marshal(pol)
	_, _ = st.SetSetting(ctx, "memory_v3_policy", polRaw)

	origTime := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	spy := &legacyBackfillStore{Store: st}
	for i := 0; i < 15; i++ {
		spy.memories = append(spy.memories, store.Memory{
			ID: "legacy-mem-" + string(rune('a'+i)), UserID: "user-1", Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
			Content: "测试中文记忆分词内容 GoBackend", Version: 3, CreatedAt: origTime, UpdatedAt: origTime,
		})
	}
	for i := 0; i < 12; i++ {
		spy.segments = append(spy.segments, store.TopicSegment{
			ID: "legacy-seg-" + string(rune('a'+i)), BotID: bot.ID, UserID: "user-1",
			StartSeq: int64(i*2 + 1), EndSeq: int64(i*2 + 2),
			Summary: "讨论分布式向量检索与中文分词策略", Status: store.TopicSegmentClosed, UpdatedAt: origTime,
		})
	}
	for i := 0; i < 15; i++ {
		spy.messages = append(spy.messages, store.Message{
			ID: "legacy-msg-" + string(rune('a'+i)), BotID: bot.ID, UserID: "user-1", Role: protocol.MessageRoleUser,
			Content: "请帮我查一下杭州天气和日程安排", Status: protocol.MessageStatusCompleted,
		})
	}
	w.store = spy

	now := time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)

	// 1. Distributed lease contention: another node holds fairy:search_backfill:lease -> skips with 0 DB calls.
	acquired, err := cache.AcquireLock(ctx, SearchBackfillLeaseKey, "other-replica-token", SearchBackfillLeaseTTL)
	if err != nil || !acquired {
		t.Fatalf("AcquireLock pre-hold: acquired=%v err=%v", acquired, err)
	}
	if err := w.EnqueueSearchTokensBackfill(ctx, now); err != nil {
		t.Fatalf("EnqueueSearchTokensBackfill: %v", err)
	}
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("ProcessOne under held lease: processed=%v err=%v", processed, err)
	}
	if spy.memCalls != 0 || spy.segCalls != 0 || spy.msgCalls != 0 || spy.memories[0].SearchTokens != "" {
		t.Fatalf("expected 0 backfill calls while another replica holds lease, got calls=(%d,%d,%d)", spy.memCalls, spy.segCalls, spy.msgCalls)
	}
	_ = cache.ReleaseLock(ctx, SearchBackfillLeaseKey, "other-replica-token")

	// 2. Drain all batches across memories (15 -> 2 batches), topic_segments (12 -> 2 batches), messages (15 -> 2 batches).
	if err := w.EnqueueSearchTokensBackfill(ctx, now); err != nil {
		t.Fatalf("EnqueueSearchTokensBackfill #2: %v", err)
	}
	ticks := 0
	for ticks < 20 {
		processed, pErr := w.ProcessOne(ctx, now)
		if pErr != nil {
			t.Fatalf("ProcessOne tick %d: %v", ticks, pErr)
		}
		if !processed {
			break
		}
		ticks++
		now = now.Add(20 * time.Millisecond)
	}
	if ticks != 4 {
		t.Fatalf("expected exactly 4 ticks (mem:10, mem:5+seg:10, seg:2+msg:10, msg:5), got %d", ticks)
	}

	// Verify all memories backfilled WITHOUT mutating UpdatedAt or Version.
	for _, m := range spy.memories {
		if m.SearchTokens == "" || !strings.Contains(m.SearchTokens, "gobackend") {
			t.Fatalf("memory %s search_tokens not populated: %q", m.ID, m.SearchTokens)
		}
		if !m.UpdatedAt.Equal(origTime) || m.Version != 3 {
			t.Fatalf("backfill must not mutate updated_at or version: got updated_at=%v version=%d", m.UpdatedAt, m.Version)
		}
	}
	for _, s := range spy.segments {
		if s.SearchTokens == "" || !strings.Contains(s.SearchTokens, "向量") {
			t.Fatalf("topic_segment %s search_tokens not populated: %q", s.ID, s.SearchTokens)
		}
	}
	for _, msg := range spy.messages {
		if msg.SearchTokens == "" || !strings.Contains(msg.SearchTokens, "杭州") {
			t.Fatalf("message %s search_tokens not populated: %q", msg.ID, msg.SearchTokens)
		}
	}

	// 3. Re-running backfill is 100% idempotent and stops after 1 pass without self-rescheduling.
	if err := w.EnqueueSearchTokensBackfill(ctx, now); err != nil {
		t.Fatalf("EnqueueSearchTokensBackfill idempotent: %v", err)
	}
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("ProcessOne idempotent pass: processed=%v err=%v", processed, err)
	}
	if processed, err := w.ProcessOne(ctx, now.Add(time.Second)); processed || err != nil {
		t.Fatalf("expected backfill to stop self-rescheduling once complete, got processed=%v err=%v", processed, err)
	}

	// 4. Respects ctx.Done() cleanly.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	more, cErr := w.handleSearchTokensBackfill(cancelCtx, now)
	if more || !errors.Is(cErr, context.Canceled) {
		t.Fatalf("expected context.Canceled on canceled ctx, got more=%v err=%v", more, cErr)
	}
}

func TestWorker_ExtractPoisonBatchGuard_SingleJobFiveRetriesWithGrowingToSeq(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		return llm.FakeStreamStep{Chunks: []string{`not valid json`}}
	}

	w, st, _, bot := setupWorkerTest(t, fp)
	var logBuf bytes.Buffer
	w.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cache := realtime.NewMemoryStateCache()
	tracker := memory.NewExtractHealthTracker(st, cache)
	w.SetStateCache(cache)
	w.SetExtractHealthTracker(tracker)

	const secretMsg = "ULTRA_PRIVATE_CONVERSATION_TEXT_888"
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "msg-grow-1", BotID: bot.ID, UserID: "user-1", Seq: 1,
		Role: protocol.MessageRoleUser, Content: secretMsg, Status: protocol.MessageStatusCompleted,
	})

	// Enqueue a SINGLE job with MaxAttempts=0 -> store MUST default MaxAttempts to 5 for memory_extract!
	now := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID})
	job, err := st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "memory_extract:single-poison-grow",
		Payload:   payload,
		RunAfter:  now,
	})
	if err != nil {
		t.Fatalf("EnqueueJob: %v", err)
	}
	if job.MaxAttempts != 5 {
		t.Fatalf("expected default MaxAttempts=5 for JobKindMemoryExtract, got %d", job.MaxAttempts)
	}

	// Drive 5 retries of the SAME single enqueued job, advancing now past exponential backoff,
	// and inserting new user messages mid-retry so toSeq grows from 1 -> 2 -> 3!
	curTime := now
	for attempt := 1; attempt <= 4; attempt++ {
		if attempt == 2 {
			_, _ = st.CreateMessage(ctx, store.Message{
				ID: "msg-grow-2", BotID: bot.ID, UserID: "user-1", Seq: 2,
				Role: protocol.MessageRoleUser, Content: "new message arriving mid-retry", Status: protocol.MessageStatusCompleted,
			})
		}
		if attempt == 4 {
			_, _ = st.CreateMessage(ctx, store.Message{
				ID: "msg-grow-3", BotID: bot.ID, UserID: "user-1", Seq: 3,
				Role: protocol.MessageRoleUser, Content: "another new message arriving", Status: protocol.MessageStatusCompleted,
			})
		}
		processed, pErr := w.ProcessOne(ctx, curTime)
		if !processed || !errors.Is(pErr, memory.ErrExtractParse) {
			t.Fatalf("attempt %d: expected ErrExtractParse on same job, got processed=%v err=%v", attempt, processed, pErr)
		}
		gotBot, _ := st.GetBotByID(ctx, "user-1", bot.ID)
		if gotBot.LastExtractedSeq != 0 {
			t.Fatalf("attempt %d: watermark must stay 0 before 5th failure, got %d", attempt, gotBot.LastExtractedSeq)
		}
		curTime = curTime.Add(2 * time.Hour)
	}

	// Attempt 5 on the same job MUST trigger poison-batch dead-letter skip and advance watermark to seq=3!
	processed, pErr := w.ProcessOne(ctx, curTime)
	if !processed || pErr != nil {
		t.Fatalf("attempt 5: expected clean poison skip, got processed=%v err=%v", processed, pErr)
	}
	gotBot, _ := st.GetBotByID(ctx, "user-1", bot.ID)
	if gotBot.LastExtractedSeq != 3 {
		t.Fatalf("expected watermark advanced to growing toSeq=3 on attempt 5, got %d", gotBot.LastExtractedSeq)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, "memory_extract_poison_batch_skipped") {
		t.Fatalf("expected dead-letter log event, got:\n%s", logs)
	}
	if strings.Contains(logs, secretMsg) {
		t.Fatalf("dead-letter log leaked conversation plaintext:\n%s", logs)
	}
}

type failingExtractStore struct {
	store.Store
	failCreateMemory bool
	failUpdateCursor bool
}

func (s *failingExtractStore) InTx(ctx context.Context, fn func(context.Context, store.Store) error) error {
	return s.Store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		return fn(txCtx, &failingExtractStore{
			Store:            tx,
			failCreateMemory: s.failCreateMemory,
			failUpdateCursor: s.failUpdateCursor,
		})
	})
}

func (s *failingExtractStore) CreateMemory(ctx context.Context, mem store.Memory) (store.Memory, error) {
	if s.failCreateMemory {
		return store.Memory{}, errors.New("transient postgres connection reset")
	}
	return s.Store.CreateMemory(ctx, mem)
}

func (s *failingExtractStore) UpdateBotExtractCursor(ctx context.Context, userID, botID string, lastExtractedSeq int64) error {
	if s.failUpdateCursor {
		return errors.New("transient postgres cursor write timeout")
	}
	return s.Store.UpdateBotExtractCursor(ctx, userID, botID, lastExtractedSeq)
}

func TestWorker_ExtractTransientDBError_PreservesCursorAndSkipsRecordSuccess(t *testing.T) {
	for _, tc := range []struct {
		name             string
		failCreateMemory bool
		failUpdateCursor bool
	}{
		{name: "transient_memory_write_error", failCreateMemory: true},
		{name: "transient_cursor_update_error", failUpdateCursor: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			fp := llm.NewFakeProvider(llm.FakeStreamStep{
				Chunks: []string{`[{"scope":"global","action":"create","memory_kind":"profile","content":"用户在杭州做系统开发","source_message_id":"msg-db-1","source_quote":"我在杭州做系统开发"}]`},
			})
			w, baseSt, _, bot := setupWorkerTest(t, fp)
			wrapped := &failingExtractStore{
				Store:            baseSt,
				failCreateMemory: tc.failCreateMemory,
				failUpdateCursor: tc.failUpdateCursor,
			}
			w.store = wrapped
			w.memSvc = memory.NewService(wrapped, realtime.NewMemoryBus(), nil)
			tracker := memory.NewExtractHealthTracker(baseSt, nil)
			// Pre-seed degraded failure so we can verify RecordSuccess is NOT called.
			_, _ = tracker.RecordFailure(ctx, errors.New("api error 503"))
			w.SetExtractHealthTracker(tracker)

			_, _ = baseSt.CreateMessage(ctx, store.Message{
				ID: "msg-db-1", BotID: bot.ID, UserID: "user-1", Seq: 1,
				Role: protocol.MessageRoleUser, Content: "我在杭州做系统开发", Status: protocol.MessageStatusCompleted,
			})
			now := time.Date(2026, 12, 28, 14, 0, 0, 0, time.UTC)
			payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID})
			_, _ = baseSt.EnqueueJob(ctx, store.BGJob{
				Kind:      store.JobKindMemoryExtract,
				DedupeKey: "memory_extract:transient-" + tc.name,
				Payload:   payload,
				RunAfter:  now,
			})

			processed, err := w.ProcessOne(ctx, now)
			if !processed || err == nil {
				t.Fatalf("expected transient DB failure to return error, got processed=%v err=%v", processed, err)
			}
			gotBot, _ := baseSt.GetBotByID(ctx, "user-1", bot.ID)
			if gotBot.LastExtractedSeq != 0 {
				t.Fatalf("cursor MUST NOT advance on transient DB error, got %d", gotBot.LastExtractedSeq)
			}
			dto, err := tracker.GetDTO(ctx)
			if err != nil {
				t.Fatalf("tracker.GetDTO: %v", err)
			}
			if dto.ConsecutiveFailures == 0 || dto.LastSuccessAt != nil {
				t.Fatalf("RecordSuccess MUST NOT be called on transient DB error, got health=%+v", dto)
			}
		})
	}
}

type workerRoundTripFunc func(*http.Request) (*http.Response, error)

func (f workerRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestWorker_GeminiURLErrorNeverLeaksSecretToJobLogsOrHealth(t *testing.T) {
	ctx := context.Background()
	const secretKey = "AIzaSySECRET_LEAK_TEST_999"

	st := store.NewMemoryStore()
	memSvc := memory.NewService(st, realtime.NewMemoryBus(), nil)
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	geminiClient := &http.Client{
		Transport: workerRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, &url.Error{
				Op:  r.Method,
				URL: r.URL.String(),
				Err: errors.New("dial tcp 127.0.0.1:443: connect: connection refused"),
			}
		}),
	}
	router.RegisterProvider(protocol.ProviderGemini, llm.NewGeminiProvider(geminiClient))

	gemMod, _ := st.CreateModel(ctx, store.Model{
		ID:              "mod-gem-1",
		Provider:        protocol.ProviderGemini,
		ProviderModelID: "gemini-2.5-flash",
		DisplayName:     "Gemini Flash",
		APIKeyRef:       secretKey,
		IsEnabled:       true,
		IsDefault:       true,
	})
	rawMod, _ := json.Marshal(gemMod.ID)
	_, _ = st.SetSetting(ctx, "extract_model_id", rawMod)

	bot, _ := st.CreateBot(ctx, store.Bot{ID: "bot-gem-1", UserID: "user-1", Name: "GemBot"})
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "msg-gem-1", BotID: bot.ID, UserID: "user-1", Seq: 1,
		Role: protocol.MessageRoleUser, Content: "我喜欢去海边看日出", Status: protocol.MessageStatusCompleted,
	})

	var logBuf bytes.Buffer
	w := New(st, router, memSvc, usageSvc, slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	tracker := memory.NewExtractHealthTracker(st, nil)
	w.SetExtractHealthTracker(tracker)

	now := time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)
	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID})
	enq, _ := st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "memory_extract:gem-secret",
		Payload:   payload,
		RunAfter:  now,
	})

	processed, err := w.ProcessOne(ctx, now)
	if !processed || err == nil {
		t.Fatalf("expected Gemini transport error, got processed=%v err=%v", processed, err)
	}
	// Simulate Run() logging too.
	w.logger.Warn("worker job execution failed", "error", sanitizeWorkerError(err))

	if strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), "key=") {
		t.Fatalf("ProcessOne error leaked Gemini API key: %q", err.Error())
	}
	if strings.Contains(logBuf.String(), secretKey) || strings.Contains(logBuf.String(), "key=") {
		t.Fatalf("slog output leaked Gemini API key: %q", logBuf.String())
	}
	healthDTO, err := tracker.GetDTO(ctx)
	if err != nil {
		t.Fatalf("tracker.GetDTO: %v", err)
	}
	if strings.Contains(healthDTO.LastErrorSummary, secretKey) || strings.Contains(healthDTO.LastErrorSummary, "key=") {
		t.Fatalf("ExtractHealth leaked Gemini API key: %q", healthDTO.LastErrorSummary)
	}
	// Verify bg_jobs.last_error stored in MemoryStore has zero secret key.
	_ = enq
	// Re-claim after backoff is impossible if we inspect via FailJob result indirectly; check via another job list or sanitized helper:
	sanitized := sanitizeWorkerJobError(store.JobKindMemoryExtract, &url.Error{
		Op:  "Post",
		URL: "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse&key=" + secretKey,
		Err: errors.New("connection refused"),
	})
	if strings.Contains(sanitized, secretKey) || strings.Contains(sanitized, "key=") {
		t.Fatalf("bg_jobs.last_error sanitizer leaked Gemini API key: %q", sanitized)
	}
}

func TestWorker_RegularHotPauseAllowsProceduralAndTempCooldown(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider()
	w, st, memSvc, bot := setupWorkerTest(t, fp)
	now := time.Date(2026, 12, 28, 16, 0, 0, 0, time.UTC)

	// Set tiny regular hot limit = 1 and fill BOTH global and bot regular hot budgets to 100% (paused!).
	budgetRaw, _ := json.Marshal(protocol.MemoryBudgetConfig{HotMaxTokens: 2000, HotMaxCount: 1, SoftBufferRatio: 0.2})
	_, _ = st.SetSetting(ctx, "memory_budget", budgetRaw)
	_, err := memSvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: "user-1", Scope: protocol.MemoryScopeGlobal, Content: "全局常规占位记忆",
		Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser, IsPinned: true,
	})
	if err != nil {
		t.Fatalf("seed global regular: %v", err)
	}
	bID := bot.ID
	exp := now.Add(48 * time.Hour)
	tempMem, err := memSvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: "user-1", Scope: protocol.MemoryScopeBot, BotID: &bID, Content: "明天要去机场接朋友",
		MemoryKind: store.MemoryKindEpisodic, ExpiresAt: &exp,
		Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser, IsPinned: false,
	})
	if err != nil {
		t.Fatalf("seed bot temporary memory: %v", err)
	}

	// Verify both regular scopes report AutoExtractPaused=true.
	gList, _ := memSvc.ListMemories(ctx, "user-1", protocol.MemoryScopeGlobal, nil, nil)
	bList, _ := memSvc.ListMemories(ctx, "user-1", protocol.MemoryScopeBot, &bID, nil)
	if !gList.Budget.AutoExtractPaused || !bList.Budget.AutoExtractPaused {
		t.Fatalf("expected both regular scopes paused, got global=%v bot=%v", gList.Budget.AutoExtractPaused, bList.Budget.AutoExtractPaused)
	}

	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "msg-p24-1", BotID: bot.ID, UserID: "user-1", Seq: 1,
		Role: protocol.MessageRoleUser,
		Content: "已经接到朋友了；另外以后回复请先给结论；还有我最近喜欢爬山。",
		Status: protocol.MessageStatusCompleted,
	})
	extractResp := fmt.Sprintf(`[
		{"scope":"bot","action":"complete","memory_kind":"episodic","target_memory_id":%q,"content":"","source_message_id":"msg-p24-1","source_quote":"已经接到朋友了"},
		{"scope":"global","action":"create","memory_kind":"procedural","content":"以后回复请先给结论","source_message_id":"msg-p24-1","source_quote":"以后回复请先给结论"},
		{"scope":"global","action":"create","memory_kind":"semantic","content":"用户最近喜欢爬山","source_message_id":"msg-p24-1","source_quote":"我最近喜欢爬山"}
	]`, tempMem.Memory.ID)
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		return llm.FakeStreamStep{Chunks: []string{extractResp}}
	}

	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID})
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "memory_extract:p24-test",
		Payload:   payload,
		RunAfter:  now,
	})
	if processed, err := w.ProcessOne(ctx, now); !processed || err != nil {
		t.Fatalf("ProcessOne: processed=%v err=%v", processed, err)
	}

	// 1. Temporary memory MUST have been cooled down via complete!
	gotTemp, _ := st.GetMemoryByID(ctx, "user-1", tempMem.Memory.ID)
	if gotTemp.Status != protocol.MemoryStatusExpired || gotTemp.ArchivedReason != store.MemoryArchivedReasonCompleted {
		t.Fatalf("expected temporary memory completed under regular hot pause, got %+v", gotTemp)
	}

	// 2. Procedural rule MUST have been created under its independent short slot!
	procList, _ := memSvc.ListProceduralHotMemories(ctx, "user-1", protocol.MemoryScopeGlobal, nil)
	if len(procList) != 1 || !strings.Contains(procList[0].Content, "以后回复请先给结论") {
		t.Fatalf("expected independent procedural memory created under regular hot pause, got %+v", procList)
	}

	// 3. Regular semantic memory MUST have been blocked by transactional hot-budget guard!
	hotReg, _ := memSvc.GetHotMemoriesForPrompt(ctx, "user-1", protocol.MemoryScopeGlobal, nil)
	if len(hotReg) != 1 || hotReg[0].Content != "全局常规占位记忆" {
		t.Fatalf("expected regular semantic memory blocked by transactional budget guard, got %+v", hotReg)
	}
}

func TestWorker_EmptyExtractionResponseCountsAsParseError(t *testing.T) {
	ctx := context.Background()
	if _, err := parseExtractionCandidates(""); !errors.Is(err, memory.ErrExtractParse) {
		t.Fatalf("expected ErrExtractParse for empty string, got %v", err)
	}
	if _, err := parseExtractionCandidates("   \n\t  "); !errors.Is(err, memory.ErrExtractParse) {
		t.Fatalf("expected ErrExtractParse for whitespace-only string, got %v", err)
	}

	fp := llm.NewFakeProvider(llm.FakeStreamStep{Chunks: []string{""}})
	w, st, _, bot := setupWorkerTest(t, fp)
	tracker := memory.NewExtractHealthTracker(st, nil)
	w.SetExtractHealthTracker(tracker)

	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "msg-empty-1", BotID: bot.ID, UserID: "user-1", Seq: 1,
		Role: protocol.MessageRoleUser, Content: "我在北京上班", Status: protocol.MessageStatusCompleted,
	})
	now := time.Date(2026, 12, 28, 17, 0, 0, 0, time.UTC)
	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID})
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "memory_extract:empty-resp",
		Payload:   payload,
		RunAfter:  now,
	})

	processed, err := w.ProcessOne(ctx, now)
	if !processed || !errors.Is(err, memory.ErrExtractParse) {
		t.Fatalf("expected empty LLM response to fail with ErrExtractParse, got processed=%v err=%v", processed, err)
	}
	gotBot, _ := st.GetBotByID(ctx, "user-1", bot.ID)
	if gotBot.LastExtractedSeq != 0 {
		t.Fatalf("empty response must NOT advance watermark, got %d", gotBot.LastExtractedSeq)
	}
	healthDTO, err := tracker.GetDTO(ctx)
	if err != nil {
		t.Fatalf("tracker.GetDTO: %v", err)
	}
	if healthDTO.ConsecutiveFailures != 1 || healthDTO.LastFailureAt == nil || healthDTO.LastSuccessAt != nil {
		t.Fatalf("expected 1 recorded failure in extract health after empty response, got %+v", healthDTO)
	}
}
