package worker

import (
	"context"
	"encoding/json"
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

func setupWorkerTest(t *testing.T, fp *llm.FakeProvider) (*Worker, *store.MemoryStore, *memory.Service, store.Bot) {
	t.Helper()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.SetEmbedder(llm.NewFakeEmbedder(16))
	memSvc := memory.NewService(st, bus, router)
	w := New(st, router, memSvc, usageSvc, nil)

	ctx := context.Background()
	mod, _ := st.CreateModel(ctx, store.Model{
		ID:                "m1",
		Provider:          protocol.ProviderAnthropic,
		ProviderModelID:   "claude-sonnet-4",
		DisplayName:       "Claude Sonnet 4",
		PriceInputMicros:  3000000,
		PriceOutputMicros: 15000000,
		IsDefault:         true,
		IsEnabled:         true,
	})
	bot, _ := st.CreateBot(ctx, store.Bot{
		ID:                "bot-1",
		UserID:            "user-1",
		Name:              "Fairy",
		ModelID:           &mod.ID,
		AutoMemoryEnabled: true,
	})
	return w, st, memSvc, bot
}

func TestWorker_MemoryExtractGroundingAndBilling(t *testing.T) {
	extractJSON := `[
		{
			"scope": "global",
			"action": "create",
			"content": "User lives in Hangzhou and has a budget of 5000 RMB",
			"source_message_id": "msg-u1",
			"source_quote": "I live in Hangzhou and my budget is 5000 RMB."
		},
		{
			"scope": "global",
			"action": "create",
			"content": "User budget is 99999 RMB",
			"source_message_id": "msg-u1",
			"source_quote": "my budget is 5000 RMB."
		},
		{
			"scope": "bot",
			"action": "create",
			"content": "User phone is 13800138000",
			"source_message_id": "msg-a1",
			"source_quote": "Your phone is 13800138000"
		}
	]`
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{extractJSON},
		Usage:  llm.TokenUsage{InputTokens: 200, OutputTokens: 80},
	})
	w, st, memSvc, bot := setupWorkerTest(t, fp)
	ctx := context.Background()

	_, _ = st.CreateMessage(ctx, store.Message{
		ID:      "msg-u1",
		BotID:   bot.ID,
		UserID:  "user-1",
		Role:    protocol.MessageRoleUser,
		Content: "I live in Hangzhou and my budget is 5000 RMB.",
		Status:  protocol.MessageStatusCompleted,
	})
	_, _ = st.CreateMessage(ctx, store.Message{
		ID:      "msg-a1",
		BotID:   bot.ID,
		UserID:  "user-1",
		Role:    protocol.MessageRoleAssistant,
		Content: "Got it! Your phone is 13800138000.",
		Status:  protocol.MessageStatusCompleted,
	})

	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID})
	now := time.Now().UTC()
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "memory_extract:user-1:" + bot.ID,
		Payload:   payload,
		RunAfter:  now,
	})

	processed, err := w.ProcessOne(ctx, now)
	if err != nil || !processed {
		t.Fatalf("ProcessOne: processed=%v err=%v", processed, err)
	}

	gList, _ := memSvc.ListMemories(ctx, "user-1", protocol.MemoryScopeGlobal, nil, nil)
	if len(gList.Memories) != 1 || gList.Memories[0].Content != "User lives in Hangzhou and has a budget of 5000 RMB" {
		t.Fatalf("expected exactly 1 grounded global memory, got %+v", gList.Memories)
	}
	bID := bot.ID
	bList, _ := memSvc.ListMemories(ctx, "user-1", protocol.MemoryScopeBot, &bID, nil)
	if len(bList.Memories) != 0 {
		t.Fatalf("expected assistant-quoted candidate to be rejected, got %+v", bList.Memories)
	}

	entries, _ := st.ListUsageEntries(ctx, store.UsageQueryFilter{CallTypes: []protocol.UsageCallType{protocol.CallTypeMemoryExtract}})
	if len(entries) != 1 || entries[0].InputTokens != 200 || entries[0].OutputTokens != 80 {
		t.Fatalf("expected 1 memory_extract usage ledger row, got %+v", entries)
	}
}

func TestWorker_TopicCompactAndTTLSweep(t *testing.T) {
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{`{"summary":"Discussed PostgreSQL pgvector indexing and RRF ranking.","key_entities":["PostgreSQL","pgvector","RRF"]}`},
		Usage:  llm.TokenUsage{InputTokens: 150, OutputTokens: 40},
	})
	w, st, _, bot := setupWorkerTest(t, fp)
	ctx := context.Background()
	rawCompactID, _ := json.Marshal("m1")
	_, _ = st.SetSetting(ctx, store.SettingKeyCompactModelID, rawCompactID)
	now := time.Now().UTC()

	m1, _ := st.CreateMessage(ctx, store.Message{BotID: bot.ID, UserID: "user-1", Role: protocol.MessageRoleUser, Content: "How does pgvector HNSW work?", Status: protocol.MessageStatusCompleted})
	m2, _ := st.CreateMessage(ctx, store.Message{BotID: bot.ID, UserID: "user-1", Role: protocol.MessageRoleAssistant, Content: "HNSW builds a navigable graph for fast cosine search.", Status: protocol.MessageStatusCompleted})
	seg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-1",
		BotID:    bot.ID,
		UserID:   "user-1",
		StartSeq: m1.Seq,
		EndSeq:   m2.Seq,
		Status:   store.TopicSegmentClosed,
	})

	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID, "segment_id": seg.ID})
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindTopicCompact,
		DedupeKey: "topic_compact:" + seg.ID,
		Payload:   payload,
		RunAfter:  now,
	})

	processed, err := w.ProcessOne(ctx, now)
	if err != nil || !processed {
		t.Fatalf("ProcessOne topic_compact: processed=%v err=%v", processed, err)
	}

	updatedSeg, err := st.GetTopicSegmentByID(ctx, "user-1", seg.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if updatedSeg.Summary == "" || len(updatedSeg.KeyEntities) != 3 || len(updatedSeg.Embedding) == 0 {
		t.Fatalf("expected compacted summary, entities, and embedding, got %+v", updatedSeg)
	}

	compactEntries, _ := st.ListUsageEntries(ctx, store.UsageQueryFilter{CallTypes: []protocol.UsageCallType{protocol.CallTypeContextCompact}})
	if len(compactEntries) != 1 {
		t.Fatalf("expected 1 context_compact usage entry, got %d", len(compactEntries))
	}

	past := now.Add(-time.Hour)
	_, _ = st.CreateMemory(ctx, store.Memory{
		ID:            "exp-mem",
		UserID:        "user-1",
		Tier:          protocol.MemoryTierHot,
		Status:        protocol.MemoryStatusActive,
		Content:       "Temporary reminder",
		ExpiresAt:     &past,
		TokenEstimate: 3,
	})
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindTTLSweep,
		DedupeKey: "ttl_sweep",
		Payload:   json.RawMessage(`{}`),
		RunAfter:  now,
	})
	processed, err = w.ProcessOne(ctx, now)
	if err != nil || !processed {
		t.Fatalf("ProcessOne ttl_sweep: processed=%v err=%v", processed, err)
	}
	swept, _ := st.GetMemoryByID(ctx, "user-1", "exp-mem")
	if swept.Status != protocol.MemoryStatusExpired {
		t.Fatalf("expected expired memory to be marked expired by ttl_sweep, got %s", swept.Status)
	}
}

func TestWorker_MemoryExtractAlwaysEnabled_LegacyFalseAndSoftBufferPause(t *testing.T) {
	extractJSON := `[
		{
			"scope": "bot",
			"action": "create",
			"content": "User prefers dark mode in terminal",
			"source_message_id": "msg-legacy-u1",
			"source_quote": "I always use dark mode in terminal."
		}
	]`
	fp := llm.NewFakeProvider(
		llm.FakeStreamStep{
			Chunks: []string{extractJSON},
			Usage:  llm.TokenUsage{InputTokens: 100, OutputTokens: 40},
		},
		llm.FakeStreamStep{
			Chunks: []string{extractJSON},
			Usage:  llm.TokenUsage{InputTokens: 100, OutputTokens: 40},
		},
	)
	w, st, memSvc, _ := setupWorkerTest(t, fp)
	ctx := context.Background()
	now := time.Now().UTC()

	// Legacy bot has AutoMemoryEnabled=false -> extraction MUST still execute per PRD v1.5!
	legacyBot, err := st.CreateBot(ctx, store.Bot{
		ID:                "bot-legacy-auto-false",
		UserID:            "user-1",
		Name:              "LegacyBot",
		AutoMemoryEnabled: false,
	})
	if err != nil {
		t.Fatalf("CreateBot legacy: %v", err)
	}
	_, _ = st.CreateMessage(ctx, store.Message{
		ID:      "msg-legacy-u1",
		BotID:   legacyBot.ID,
		UserID:  "user-1",
		Role:    protocol.MessageRoleUser,
		Content: "I always use dark mode in terminal.",
		Status:  protocol.MessageStatusCompleted,
	})
	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": legacyBot.ID})
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "memory_extract:user-1:" + legacyBot.ID,
		Payload:   payload,
		RunAfter:  now,
	})
	processed, err := w.ProcessOne(ctx, now)
	if err != nil || !processed {
		t.Fatalf("ProcessOne legacy bot: processed=%v err=%v", processed, err)
	}

	bID := legacyBot.ID
	bList, err := memSvc.ListMemories(ctx, "user-1", protocol.MemoryScopeBot, &bID, nil)
	if err != nil || len(bList.Memories) != 1 {
		t.Fatalf("expected 1 auto-extracted bot memory even when legacy AutoMemoryEnabled=false, got %+v err=%v", bList.Memories, err)
	}

	// Now fill BOTH global and bot hot budgets to 100% -> V2.8 P2-4 allows extraction to run
	// (so decoupled procedural rules and temporary complete/cancel are never starved), while
	// transactional hot-budget guards block adding any new regular hot memory.
	budgetJSON, _ := json.Marshal(protocol.MemoryBudgetConfig{
		HotMaxTokens:    1000,
		HotMaxCount:     1,
		SoftBufferRatio: 0.2,
	})
	_, _ = st.SetSetting(ctx, "memory_budget", budgetJSON)
	_, err = memSvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID:   "user-1",
		Scope:    protocol.MemoryScopeGlobal,
		Content:  "Pinned global memory filling 100% count budget",
		Source:   protocol.MemorySourceManual,
		Actor:    protocol.MemoryActorUser,
		IsPinned: true,
	})
	if err != nil {
		t.Fatalf("seed global full budget: %v", err)
	}
	_, _ = st.CreateMessage(ctx, store.Message{
		ID:      "msg-legacy-u2",
		BotID:   legacyBot.ID,
		UserID:  "user-1",
		Role:    protocol.MessageRoleUser,
		Content: "I also prefer Go 1.24 for backend services.",
		Status:  protocol.MessageStatusCompleted,
	})
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "memory_extract:user-1:" + legacyBot.ID,
		Payload:   payload,
		RunAfter:  now.Add(time.Second),
	})
	processed, err = w.ProcessOne(ctx, now.Add(time.Second))
	if err != nil || !processed {
		t.Fatalf("ProcessOne soft buffer pause: processed=%v err=%v", processed, err)
	}

	bListAfter, err := memSvc.ListMemories(ctx, "user-1", protocol.MemoryScopeBot, &bID, nil)
	if err != nil || len(bListAfter.Memories) != 1 {
		t.Fatalf("expected transactional hot-budget guard to block extra regular memory when paused, got %+v err=%v", bListAfter.Memories, err)
	}
}

func TestWorker_InactiveSavedModelForExtractAndCompactFallback(t *testing.T) {
	fp := llm.NewFakeProvider(
		llm.FakeStreamStep{
			Chunks: []string{`[]`},
			Usage:  llm.TokenUsage{InputTokens: 1000, OutputTokens: 500},
		},
		llm.FakeStreamStep{
			Chunks: []string{`{"summary":"Compacted via active default model.","key_entities":["Default"]}`},
			Usage:  llm.TokenUsage{InputTokens: 1000, OutputTokens: 200},
		},
	)
	w, st, _, bot := setupWorkerTest(t, fp)
	w.router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	ctx := context.Background()

	// Create an INACTIVE saved model (IsEnabled=false) and bind it to extract_model_id only.
	// Leave context_compact_model_id unset so topic_compact must fall back directly to active main model (m1), NOT extract_model_id!
	inactiveMod, err := st.CreateModel(ctx, store.Model{
		ID:                "m-inactive-extract",
		Provider:          protocol.ProviderOpenAICompat,
		ProviderModelID:   "gpt-4o-mini",
		DisplayName:       "GPT-4o Mini",
		PriceInputMicros:  150_000,
		PriceOutputMicros: 600_000,
		IsEnabled:         false,
		IsDefault:         false,
	})
	if err != nil {
		t.Fatalf("CreateModel inactive: %v", err)
	}
	rawID, _ := json.Marshal(inactiveMod.ID)
	_, _ = st.SetSetting(ctx, "extract_model_id", rawID)

	now := time.Now().UTC()
	_, _ = st.CreateMessage(ctx, store.Message{
		ID:      "msg-inact-1",
		BotID:   bot.ID,
		UserID:  "user-1",
		Role:    protocol.MessageRoleUser,
		Content: "Testing inactive extract model.",
		Status:  protocol.MessageStatusCompleted,
	})
	seg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-inact-1",
		BotID:    bot.ID,
		UserID:   "user-1",
		StartSeq: 1,
		EndSeq:   1,
		Status:   store.TopicSegmentClosed,
	})

	extPayload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID})
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "inact-extract",
		Payload:   extPayload,
		RunAfter:  now,
	})
	cmpPayload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID, "segment_id": seg.ID})
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindTopicCompact,
		DedupeKey: "inact-compact",
		Payload:   cmpPayload,
		RunAfter:  now.Add(time.Millisecond),
	})

	for i := 0; i < 2; i++ {
		if ok, err := w.ProcessOne(ctx, now.Add(time.Second)); err != nil || !ok {
			t.Fatalf("ProcessOne %d: ok=%v err=%v", i, ok, err)
		}
	}

	reqs := fp.CapturedRequests()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(reqs))
	}
	if reqs[0].Model.ID != inactiveMod.ID {
		t.Fatalf("extract should use inactive saved model %s, got %s", inactiveMod.ID, reqs[0].Model.ID)
	}
	// V2.12 AC-7 Scene B: when context_compact_model_id is unset and extract_model_id is set,
	// topic_compact borrows extract_model_id (and NEVER falls back to main model m1).
	if reqs[1].Model.ID != inactiveMod.ID {
		t.Fatalf("compact with unset context_compact_model_id should borrow extract_model_id %s, got %s", inactiveMod.ID, reqs[1].Model.ID)
	}
}

func TestWorker_TopicCompactIncludesAttachmentSummaryPlaceholders(t *testing.T) {
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{`{"summary":"Reviewed uploaded architecture spec PDF.","key_entities":["spec.pdf","Architecture"]}`},
		Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 30},
	})
	w, st, _, bot := setupWorkerTest(t, fp)
	ctx := context.Background()
	rawCompactID, _ := json.Marshal("m1")
	_, _ = st.SetSetting(ctx, store.SettingKeyCompactModelID, rawCompactID)
	now := time.Now().UTC()

	// Attachment-only user message (Content == "") followed by assistant reply.
	m1, err := st.CreateMessage(ctx, store.Message{
		ID:      "msg-att-only",
		BotID:   bot.ID,
		UserID:  "user-1",
		Role:    protocol.MessageRoleUser,
		Content: "",
		Status:  protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage m1: %v", err)
	}
	if _, err := st.CreateAttachment(ctx, store.Attachment{
		ID:                 "att-compact-1",
		UserID:             "user-1",
		BotID:              bot.ID,
		MessageID:          &m1.ID,
		Kind:               protocol.AttachmentKindDocument,
		Filename:           "spec.pdf",
		MIMEType:           "application/pdf",
		SizeBytes:          1024,
		SHA256:             "abc",
		StorageKey:         "user-1/bot-1/spec.pdf",
		SummaryPlaceholder: "[曾发送文档：spec.pdf（3 页） — 摘录：Fairy V2.1 架构规范]",
		Status:             protocol.AttachmentStatusAttached,
	}); err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	m2, err := st.CreateMessage(ctx, store.Message{
		ID:      "msg-att-reply",
		BotID:   bot.ID,
		UserID:  "user-1",
		Role:    protocol.MessageRoleAssistant,
		Content: "这份架构规范包含三个核心模块。",
		Status:  protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage m2: %v", err)
	}
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-att-compact",
		BotID:    bot.ID,
		UserID:   "user-1",
		StartSeq: m1.Seq,
		EndSeq:   m2.Seq,
		Status:   store.TopicSegmentClosed,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID, "segment_id": seg.ID})
	_, _ = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindTopicCompact,
		DedupeKey: "topic_compact:" + seg.ID,
		Payload:   payload,
		RunAfter:  now,
	})
	if processed, err := w.ProcessOne(ctx, now); err != nil || !processed {
		t.Fatalf("ProcessOne topic_compact: processed=%v err=%v", processed, err)
	}

	reqs := fp.CapturedRequests()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 compact LLM request, got %d", len(reqs))
	}
	prompt := reqs[0].Messages[0].CombinedText()
	if !strings.Contains(prompt, "[曾发送文档：spec.pdf（3 页） — 摘录：Fairy V2.1 架构规范]") {
		t.Fatalf("expected topic_compact prompt to include attachment summary_placeholder, got:\n%s", prompt)
	}
	if strings.Contains(prompt, "user: \n") {
		t.Fatalf("topic_compact prompt must not contain blank attachment-only 'user: ' line:\n%s", prompt)
	}
}
