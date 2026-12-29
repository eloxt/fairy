package worker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func seedV212WorkerMatrix(t *testing.T, fp *llm.FakeProvider) (*Worker, *store.MemoryStore, store.Bot, store.Model, store.Model, store.Model, store.Model) {
	t.Helper()
	w, st, _, bot := setupWorkerTest(t, fp)
	w.router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	w.router.RegisterProvider(protocol.ProviderGemini, fp)
	ctx := context.Background()

	mMain, err := st.GetModelByID(ctx, "m1")
	if err != nil {
		t.Fatalf("get m1: %v", err)
	}
	mDec, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-dec",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "jev",
		DisplayName:     "Decision Model",
		IsEnabled:       false,
	})
	mExt, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-ext",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-mini",
		DisplayName:     "Extract Model",
		IsEnabled:       false,
	})
	mCmp, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-cmp",
		Provider:        protocol.ProviderGemini,
		ProviderModelID: "gemini-2.5-flash",
		DisplayName:     "Compact Model",
		IsEnabled:       false,
	})
	return w, st, bot, mMain, mDec, mExt, mCmp
}

func TestV212_TopicPreheatAndCompactThreeTierFallbackNeverMain(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	setSlot := func(st *store.MemoryStore, key, val string) {
		raw, _ := json.Marshal(val)
		_, _ = st.SetSetting(ctx, key, raw)
	}

	// Scene A: context_compact_model_id = mCmp AND extract_model_id = mExt AND decision_model_id = mDec
	// -> BOTH topic_preheat and topic_compact MUST prefer mCmp!
	t.Run("SceneA_CompactModelPreferredOverExtract", func(t *testing.T) {
		fp := llm.NewFakeProvider(
			llm.FakeStreamStep{
				Chunks: []string{`{"summary":"Preheated by compact model."}`},
				Usage:  llm.TokenUsage{InputTokens: 90, OutputTokens: 20},
			},
			llm.FakeStreamStep{
				Chunks: []string{`{"summary":"Compacted by compact model.","key_entities":["pgvector"]}`},
				Usage:  llm.TokenUsage{InputTokens: 100, OutputTokens: 25},
			},
		)
		w, st, bot, _, mDec, mExt, mCmp := seedV212WorkerMatrix(t, fp)
		setSlot(st, store.SettingKeyDecisionModelID, mDec.ID)
		setSlot(st, store.SettingKeyExtractModelID, mExt.ID)
		setSlot(st, store.SettingKeyCompactModelID, mCmp.ID)

		// 1. topic_preheat
		firstSeq, lastSeq := seedRegularTurns(t, st, "user-1", bot.ID, "seg-preheat-a", 5, now.Add(-40*time.Minute))
		lastInter := now.Add(-15 * time.Minute)
		_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
			ID:                    "seg-preheat-a",
			UserID:                "user-1",
			BotID:                 bot.ID,
			StartSeq:              firstSeq,
			EndSeq:                lastSeq,
			LastUserInteractionAt: &lastInter,
			Status:                store.TopicSegmentOpen,
		})
		enqueueTopicPreheat(t, st, "user-1", bot.ID, "seg-preheat-a", now)
		if ok, err := w.ProcessOne(ctx, now); !ok || err != nil {
			t.Fatalf("preheat SceneA: ok=%v err=%v", ok, err)
		}

		// 2. topic_compact (without matching preheated_summary)
		cFirst, cLast := seedRegularTurns(t, st, "user-1", bot.ID, "seg-compact-a", 2, now.Add(-20*time.Minute))
		_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
			ID:       "seg-compact-a",
			UserID:   "user-1",
			BotID:    bot.ID,
			StartSeq: cFirst,
			EndSeq:   cLast,
			Status:   store.TopicSegmentClosed,
		})
		payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID, "segment_id": "seg-compact-a"})
		_, _ = st.EnqueueJob(ctx, store.BGJob{Kind: store.JobKindTopicCompact, DedupeKey: "tc:a", Payload: payload, RunAfter: now})
		if ok, err := w.ProcessOne(ctx, now); !ok || err != nil {
			t.Fatalf("compact SceneA: ok=%v err=%v", ok, err)
		}

		reqs := fp.CapturedRequests()
		if len(reqs) != 2 {
			t.Fatalf("expected 2 LLM requests, got %d", len(reqs))
		}
		if reqs[0].Model.ID != mCmp.ID || !reqs[0].DisableThinking {
			t.Fatalf("topic_preheat expected mCmp with DisableThinking=true, got model=%s dt=%v", reqs[0].Model.ID, reqs[0].DisableThinking)
		}
		if reqs[1].Model.ID != mCmp.ID || !reqs[1].DisableThinking {
			t.Fatalf("topic_compact expected mCmp with DisableThinking=true, got model=%s dt=%v", reqs[1].Model.ID, reqs[1].DisableThinking)
		}
	})

	// Scene B: context_compact_model_id unset, extract_model_id = mExt -> BOTH borrow mExt.
	t.Run("SceneB_BorrowsExtractModelWhenCompactUnset", func(t *testing.T) {
		fp := llm.NewFakeProvider(
			llm.FakeStreamStep{Chunks: []string{`{"summary":"Preheated by extract."}`}, Usage: llm.TokenUsage{InputTokens: 60, OutputTokens: 15}},
			llm.FakeStreamStep{Chunks: []string{`{"summary":"Compacted by extract.","key_entities":["extract"]}`}, Usage: llm.TokenUsage{InputTokens: 70, OutputTokens: 18}},
		)
		w, st, bot, _, mDec, mExt, _ := seedV212WorkerMatrix(t, fp)
		setSlot(st, store.SettingKeyDecisionModelID, mDec.ID)
		setSlot(st, store.SettingKeyExtractModelID, mExt.ID)

		firstSeq, lastSeq := seedRegularTurns(t, st, "user-1", bot.ID, "seg-preheat-b", 5, now.Add(-40*time.Minute))
		lastInter := now.Add(-15 * time.Minute)
		_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
			ID:                    "seg-preheat-b",
			UserID:                "user-1",
			BotID:                 bot.ID,
			StartSeq:              firstSeq,
			EndSeq:                lastSeq,
			LastUserInteractionAt: &lastInter,
			Status:                store.TopicSegmentOpen,
		})
		enqueueTopicPreheat(t, st, "user-1", bot.ID, "seg-preheat-b", now)
		if ok, err := w.ProcessOne(ctx, now); !ok || err != nil {
			t.Fatalf("preheat SceneB: ok=%v err=%v", ok, err)
		}

		cFirst, cLast := seedRegularTurns(t, st, "user-1", bot.ID, "seg-compact-b", 2, now.Add(-20*time.Minute))
		_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
			ID:       "seg-compact-b",
			UserID:   "user-1",
			BotID:    bot.ID,
			StartSeq: cFirst,
			EndSeq:   cLast,
			Status:   store.TopicSegmentClosed,
		})
		payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID, "segment_id": "seg-compact-b"})
		_, _ = st.EnqueueJob(ctx, store.BGJob{Kind: store.JobKindTopicCompact, DedupeKey: "tc:b", Payload: payload, RunAfter: now})
		if ok, err := w.ProcessOne(ctx, now); !ok || err != nil {
			t.Fatalf("compact SceneB: ok=%v err=%v", ok, err)
		}

		reqs := fp.CapturedRequests()
		if len(reqs) != 2 || reqs[0].Model.ID != mExt.ID || reqs[1].Model.ID != mExt.ID {
			t.Fatalf("expected both preheat and compact to borrow mExt, got %d reqs: %+v", len(reqs), reqs)
		}
	})

	// Scene C: BOTH compact and extract unset (even if decision_model_id and main model exist)
	// -> 0 LLM calls to mMain/mDec!
	// -> topic_preheat silently skips; topic_compact writes deterministic summary + SearchTokens + Embedding!
	t.Run("SceneC_ZeroLLMFallbackNeverCallsMainModel", func(t *testing.T) {
		fp := llm.NewFakeProvider(
			llm.FakeStreamStep{Chunks: []string{`SHOULD_NEVER_BE_CALLED`}},
		)
		w, st, bot, _, mDec, _, _ := seedV212WorkerMatrix(t, fp)
		setSlot(st, store.SettingKeyDecisionModelID, mDec.ID)

		firstSeq, lastSeq := seedRegularTurns(t, st, "user-1", bot.ID, "seg-preheat-c", 5, now.Add(-40*time.Minute))
		lastInter := now.Add(-15 * time.Minute)
		_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
			ID:                    "seg-preheat-c",
			UserID:                "user-1",
			BotID:                 bot.ID,
			StartSeq:              firstSeq,
			EndSeq:                lastSeq,
			LastUserInteractionAt: &lastInter,
			Status:                store.TopicSegmentOpen,
		})
		enqueueTopicPreheat(t, st, "user-1", bot.ID, "seg-preheat-c", now)
		if ok, err := w.ProcessOne(ctx, now); !ok || err != nil {
			t.Fatalf("preheat SceneC: ok=%v err=%v", ok, err)
		}

		cFirst, cLast := seedRegularTurns(t, st, "user-1", bot.ID, "seg-compact-c", 2, now.Add(-20*time.Minute))
		_, _ = st.CreateTopicSegment(ctx, store.TopicSegment{
			ID:       "seg-compact-c",
			UserID:   "user-1",
			BotID:    bot.ID,
			StartSeq: cFirst,
			EndSeq:   cLast,
			Status:   store.TopicSegmentClosed,
		})
		payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID, "segment_id": "seg-compact-c"})
		_, _ = st.EnqueueJob(ctx, store.BGJob{Kind: store.JobKindTopicCompact, DedupeKey: "tc:c", Payload: payload, RunAfter: now})
		if ok, err := w.ProcessOne(ctx, now); !ok || err != nil {
			t.Fatalf("compact SceneC: ok=%v err=%v", ok, err)
		}

		if len(fp.CapturedRequests()) != 0 {
			t.Fatalf("V2.12 red line: expected 0 LLM calls in Scene C, got %d", len(fp.CapturedRequests()))
		}
		preSeg, _ := st.GetTopicSegmentByID(ctx, "user-1", "seg-preheat-c")
		if preSeg.PreheatedSummary != "" {
			t.Fatalf("topic_preheat must silently skip in Scene C, got summary=%q", preSeg.PreheatedSummary)
		}
		cmpSeg, err := st.GetTopicSegmentByID(ctx, "user-1", "seg-compact-c")
		if err != nil {
			t.Fatalf("GetTopicSegmentByID: %v", err)
		}
		if strings.TrimSpace(cmpSeg.Summary) == "" {
			t.Fatalf("topic_compact must persist deterministic Go summary in Scene C")
		}
		if strings.TrimSpace(cmpSeg.SearchTokens) == "" {
			t.Fatalf("topic_compact must persist search_tsv / SearchTokens in Scene C")
		}
		if len(cmpSeg.Embedding) == 0 {
			t.Fatalf("topic_compact must still persist Embedding in Scene C when embedder is configured")
		}
	})
}

func TestV212_MemoryExtractIgnoresDecisionAndCompactSlots(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{`[]`},
		Usage:  llm.TokenUsage{InputTokens: 80, OutputTokens: 10},
	})
	w, st, bot, mMain, mDec, _, mCmp := seedV212WorkerMatrix(t, fp)
	rawDec, _ := json.Marshal(mDec.ID)
	rawCmp, _ := json.Marshal(mCmp.ID)
	_, _ = st.SetSetting(ctx, store.SettingKeyDecisionModelID, rawDec)
	_, _ = st.SetSetting(ctx, store.SettingKeyCompactModelID, rawCmp)

	_, _ = st.CreateMessage(ctx, store.Message{
		ID:      "msg-ext-only-main",
		BotID:   bot.ID,
		UserID:  "user-1",
		Role:    protocol.MessageRoleUser,
		Content: "我偏好简洁的代码风格。",
		Status:  protocol.MessageStatusCompleted,
	})
	payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID})
	_, _ = st.EnqueueJob(ctx, store.BGJob{Kind: store.JobKindMemoryExtract, DedupeKey: "me:v212", Payload: payload, RunAfter: now})
	if ok, err := w.ProcessOne(ctx, now); !ok || err != nil {
		t.Fatalf("ProcessOne memory_extract: ok=%v err=%v", ok, err)
	}
	reqs := fp.CapturedRequests()
	if len(reqs) != 1 || reqs[0].Model.ID != mMain.ID {
		t.Fatalf("memory_extract with unset extract_model_id must follow main %s (ignoring decision/compact), got %+v", mMain.ID, reqs)
	}
}
