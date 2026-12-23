package worker

import (
	"context"
	"encoding/json"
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
	usageSvc := usage.NewService(st, 7.2)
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
