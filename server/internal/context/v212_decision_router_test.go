package context

import (
	stdctx "context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV212_IdleTopicRouter_DecisionSlotPriorityBillingCircuitIsolationAndDirtyRef(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	usageSvc := usage.NewService(st)
	cache := realtime.NewMemoryStateCache()

	_, _ = st.CreateModel(ctx, store.Model{
		ID:              "m-main",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Main Claude",
		IsEnabled:       true,
		IsDefault:       true,
	})
	mDec1, _ := st.CreateModel(ctx, store.Model{
		ID:                "m-dec-1",
		Provider:          protocol.ProviderOpenAICompat,
		ProviderModelID:   "jev",
		DisplayName:       "Jev Decision 1",
		PriceInputMicros:  50_000,
		PriceOutputMicros: 100_000,
		IsEnabled:         false,
	})
	mDec2, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-dec-2",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-6-luna-decision",
		DisplayName:     "Luna Decision 2",
		IsEnabled:       false,
	})
	mExt, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-ext",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-mini",
		DisplayName:     "Extract Mini",
		IsEnabled:       false,
	})
	mCmp, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-cmp",
		Provider:        protocol.ProviderGemini,
		ProviderModelID: "gemini-2.5-flash",
		DisplayName:     "Compact Flash",
		IsEnabled:       false,
	})

	setSlot := func(k, v string) {
		raw, _ := json.Marshal(v)
		_, _ = st.SetSetting(ctx, k, raw)
	}
	// V2.15: deprecated decision_model_id is ignored; when decision_config is disabled, L2 uses explicit extract_model_id.
	setSlot(store.SettingKeyDecisionModelID, mDec1.ID)
	setSlot(store.SettingKeyExtractModelID, mExt.ID)
	setSlot(store.SettingKeyCompactModelID, mCmp.ID)

	var failExt atomic.Bool
	var lastModelID atomic.Value
	var lastDisableThinking atomic.Bool
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		lastModelID.Store(req.Model.ID)
		lastDisableThinking.Store(req.DisableThinking)
		if req.Model.ID == mExt.ID && failExt.Load() {
			return llm.FakeStreamStep{Err: errors.New("simulated timeout")}
		}
		return llm.FakeStreamStep{
			Chunks: []string{`{"related":false}`},
			Usage:  llm.TokenUsage{InputTokens: 200, OutputTokens: 12},
		}
	}
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	router.RegisterProvider(protocol.ProviderGemini, fp)

	ir := NewIdleTopicRouter(st, router, usageSvc, cache)
	t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	last2h := t0.Add(-2 * time.Hour)
	makeIn := func() IdleRouteInput {
		return IdleRouteInput{
			UserID:        "user-1",
			BotID:         "bot-1",
			OpenSegment:   &store.TopicSegment{ID: "seg-1", Status: store.TopicSegmentOpen, StartSeq: 1, EndSeq: 8, LastUserInteractionAt: &last2h},
			ActiveHistory: makeRegularHistory("seg-1", t0.Add(-3*time.Hour), 4),
			UserMessage:   store.Message{ID: "u-9", Seq: 9, Content: "周末去京都玩有什么推荐路线？"},
			Now:           t0,
		}
	}

	// 1. With decision_config disabled, L2 uses explicit extract_model_id (mExt), ignoring legacy decision_model_id.
	dec, _ := ir.Evaluate(ctx, makeIn())
	if !dec.Switch || dec.ModelKey != mExt.ID || lastModelID.Load() != mExt.ID || !lastDisableThinking.Load() {
		t.Fatalf("expected L2 fallback via mExt with DisableThinking=true, got dec=%+v lastModel=%v dt=%v", dec, lastModelID.Load(), lastDisableThinking.Load())
	}
	deadline := time.Now().Add(2 * time.Second)
	var entries []store.UsageEntry
	for time.Now().Before(deadline) {
		entries, _ = st.ListUsageEntries(ctx, store.UsageQueryFilter{CallTypes: []protocol.UsageCallType{protocol.CallTypeTopicRouting}})
		if len(entries) >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(entries) != 1 || entries[0].ModelID == nil || *entries[0].ModelID != mExt.ID {
		t.Fatalf("expected 1 topic_routing usage entry attributed to mExt, got %+v", entries)
	}

	// 2. Trip circuit breaker on mExt (3 failures) -> open; switching extract_model_id to mDec2 bypasses mExt circuit.
	failExt.Store(true)
	for i := 0; i < 3; i++ {
		d, _ := ir.Evaluate(ctx, makeIn())
		if d.Switch {
			t.Fatalf("attempt %d expected conservative keep on error, got %+v", i, d)
		}
	}
	dOpen, _ := ir.Evaluate(ctx, makeIn())
	if dOpen.Reason != "l2_circuit_open" {
		t.Fatalf("expected l2_circuit_open on mExt, got %+v", dOpen)
	}

	setSlot(store.SettingKeyExtractModelID, mDec2.ID)
	d2, _ := ir.Evaluate(ctx, makeIn())
	if !d2.Switch || d2.ModelKey != mDec2.ID || lastModelID.Load() != mDec2.ID {
		t.Fatalf("switching extract_model_id to mDec2 must bypass mExt circuit immediately, got dec=%+v lastModel=%v", d2, lastModelID.Load())
	}

	// 3. Dirty ref or cleared extract_model_id skips 0ms (never falls back to mMain or mCmp).
	setSlot(store.SettingKeyExtractModelID, "deleted-model-uuid")
	dDirty, _ := ir.Evaluate(ctx, makeIn())
	if dDirty.Switch || dDirty.Reason != "l2_no_decision_model" {
		t.Fatalf("dirty extract_model_id must skip 0ms, got %+v", dDirty)
	}
	setSlot(store.SettingKeyExtractModelID, "")
	dSkip, _ := ir.Evaluate(ctx, makeIn())
	if dSkip.Switch || dSkip.Reason != "l2_no_decision_model" {
		t.Fatalf("cleared extract_model_id (with mCmp & mMain set) must skip 0ms, got %+v", dSkip)
	}
}
