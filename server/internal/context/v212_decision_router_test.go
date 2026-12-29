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
	setSlot(store.SettingKeyDecisionModelID, mDec1.ID)
	setSlot(store.SettingKeyExtractModelID, mExt.ID)
	setSlot(store.SettingKeyCompactModelID, mCmp.ID)

	var failDec1 atomic.Bool
	var lastModelID atomic.Value
	var lastDisableThinking atomic.Bool
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		lastModelID.Store(req.Model.ID)
		lastDisableThinking.Store(req.DisableThinking)
		if req.Model.ID == mDec1.ID && failDec1.Load() {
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

	// 1. AC-3: 4 models coexisting -> hits mDec1, DisableThinking=true, bills topic_routing to mDec1.
	dec, _ := ir.Evaluate(ctx, makeIn())
	if !dec.Switch || dec.ModelKey != mDec1.ID || lastModelID.Load() != mDec1.ID || !lastDisableThinking.Load() {
		t.Fatalf("expected L2 decision via mDec1 with DisableThinking=true, got dec=%+v lastModel=%v dt=%v", dec, lastModelID.Load(), lastDisableThinking.Load())
	}
	// Wait briefly for async billing goroutine.
	deadline := time.Now().Add(2 * time.Second)
	var entries []store.UsageEntry
	for time.Now().Before(deadline) {
		entries, _ = st.ListUsageEntries(ctx, store.UsageQueryFilter{CallTypes: []protocol.UsageCallType{protocol.CallTypeTopicRouting}})
		if len(entries) >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(entries) != 1 || entries[0].ModelID == nil || *entries[0].ModelID != mDec1.ID {
		t.Fatalf("expected 1 topic_routing usage entry attributed to mDec1, got %+v", entries)
	}

	// 2. AC-8: Trip circuit breaker on mDec1 (3 failures) -> open.
	failDec1.Store(true)
	for i := 0; i < 3; i++ {
		d, _ := ir.Evaluate(ctx, makeIn())
		if d.Switch {
			t.Fatalf("attempt %d expected conservative keep on error, got %+v", i, d)
		}
	}
	dOpen, _ := ir.Evaluate(ctx, makeIn())
	if dOpen.Reason != "l2_circuit_open" {
		t.Fatalf("expected l2_circuit_open on mDec1, got %+v", dOpen)
	}

	// Switching decision_model_id -> mDec2 immediately executes without being blocked by mDec1 circuit!
	setSlot(store.SettingKeyDecisionModelID, mDec2.ID)
	d2, _ := ir.Evaluate(ctx, makeIn())
	if !d2.Switch || d2.ModelKey != mDec2.ID || lastModelID.Load() != mDec2.ID {
		t.Fatalf("switching to mDec2 must bypass mDec1 circuit immediately, got dec=%+v lastModel=%v", d2, lastModelID.Load())
	}

	// 3. AC-4 & AC-9: Dirty ref in decision_model_id degrades to mExt; clearing both skips 0ms (never mMain/mCmp).
	setSlot(store.SettingKeyDecisionModelID, "deleted-model-uuid")
	dDirty, _ := ir.Evaluate(ctx, makeIn())
	if !dDirty.Switch || dDirty.ModelKey != mExt.ID || lastModelID.Load() != mExt.ID {
		t.Fatalf("dirty decision_model_id must degrade to mExt, got dec=%+v lastModel=%v", dDirty, lastModelID.Load())
	}
	setSlot(store.SettingKeyDecisionModelID, "")
	setSlot(store.SettingKeyExtractModelID, "")
	dSkip, _ := ir.Evaluate(ctx, makeIn())
	if dSkip.Switch || dSkip.Reason != "l2_no_decision_model" {
		t.Fatalf("when both decision and extract are cleared (with mCmp & mMain set), must skip 0ms, got %+v", dSkip)
	}
}
