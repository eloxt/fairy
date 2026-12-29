package memory

import (
	"context"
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

func TestV212_QueryRewriter_DecisionSlotBillingCrossReplicaClearAndIsolation(t *testing.T) {
	ctx := context.Background()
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
		ProviderModelID: "gemini-decision",
		DisplayName:     "Gemini Decision 2",
		IsEnabled:       false,
	})
	mExt, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-ext",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-mini",
		DisplayName:     "Extract Mini",
		IsEnabled:       false,
	})

	setSlot := func(k, v string) {
		raw, _ := json.Marshal(v)
		_, _ = st.SetSetting(ctx, k, raw)
	}
	setSlot(store.SettingKeyDecisionModelID, mDec1.ID)
	setSlot(store.SettingKeyExtractModelID, mExt.ID)

	var failDec1 atomic.Bool
	var lastModelID atomic.Value
	var lastDisableThinking atomic.Bool
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		lastModelID.Store(req.Model.ID)
		lastDisableThinking.Store(req.DisableThinking)
		if req.Model.ID == mDec1.ID && failDec1.Load() {
			return llm.FakeStreamStep{Err: errors.New("upstream 503")}
		}
		return llm.FakeStreamStep{
			Chunks: []string{`{"subqueries":["上次 Fairy 部署方案进展"],"keywords":["Fairy","部署","方案"]}`},
			Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 30},
		}
	}
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)

	curTime := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	rw := NewQueryRewriter(st, router, usageSvc, cache)
	rw.SetNowFunc(func() time.Time { return curTime })

	// 1. AC-3: hits mDec1, DisableThinking=true, bills memory_rewrite to mDec1.
	res := rw.Rewrite(ctx, RewriteInput{
		UserID:      "u1",
		RawUserText: "上次那个方案后来怎么样了",
	})
	if !res.Rewritten || lastModelID.Load() != mDec1.ID || !lastDisableThinking.Load() {
		t.Fatalf("expected rewrite via mDec1 with DisableThinking=true, got res=%+v model=%v dt=%v", res, lastModelID.Load(), lastDisableThinking.Load())
	}
	deadline := time.Now().Add(2 * time.Second)
	var entries []store.UsageEntry
	for time.Now().Before(deadline) {
		entries, _ = st.ListUsageEntries(ctx, store.UsageQueryFilter{CallTypes: []protocol.UsageCallType{protocol.CallTypeMemoryRewrite}})
		if len(entries) >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(entries) != 1 || entries[0].ModelID == nil || *entries[0].ModelID != mDec1.ID {
		t.Fatalf("expected 1 memory_rewrite usage entry attributed to mDec1, got %+v", entries)
	}

	// 2. AC-8: Trip circuit breaker on mDec1 -> local mirror & StateCache both open.
	failDec1.Store(true)
	for i := 0; i < 3; i++ {
		r := rw.Rewrite(ctx, RewriteInput{UserID: "u1", RawUserText: "上次那个方案后来怎么样了"})
		if r.Rewritten {
			t.Fatalf("attempt %d expected failure", i)
		}
	}
	rOpen := rw.Rewrite(ctx, RewriteInput{UserID: "u1", RawUserText: "上次那个方案后来怎么样了"})
	if rOpen.SkippedReason != "circuit_open" {
		t.Fatalf("expected circuit_open on mDec1, got %+v", rOpen)
	}

	// Switch decision_model_id -> mDec2 immediately works (circuit isolated per resolved model key).
	setSlot(store.SettingKeyDecisionModelID, mDec2.ID)
	rDec2 := rw.Rewrite(ctx, RewriteInput{UserID: "u1", RawUserText: "上次那个方案后来怎么样了"})
	if !rDec2.Rewritten || lastModelID.Load() != mDec2.ID {
		t.Fatalf("switching to mDec2 must bypass mDec1 circuit immediately, got res=%+v model=%v", rDec2, lastModelID.Load())
	}

	// Switch back to mDec1 (still open) -> simulate Admin clearing StateCache key (cross-replica clear!)
	setSlot(store.SettingKeyDecisionModelID, mDec1.ID)
	failDec1.Store(false)
	if err := cache.DeleteKV(ctx, RewriteCircuitKey(mDec1.ID)); err != nil {
		t.Fatalf("DeleteKV: %v", err)
	}
	rRecovered := rw.Rewrite(ctx, RewriteInput{UserID: "u1", RawUserText: "上次那个方案后来怎么样了"})
	if !rRecovered.Rewritten || lastModelID.Load() != mDec1.ID {
		t.Fatalf("Admin StateCache DeleteKV must immediately clear local QueryRewriter mirror, got %+v", rRecovered)
	}

	// 3. AC-9: Dirty ref in decision_model_id degrades to mExt cleanly.
	setSlot(store.SettingKeyDecisionModelID, "deleted-decision-id")
	rDirty := rw.Rewrite(ctx, RewriteInput{UserID: "u1", RawUserText: "上次那个方案后来怎么样了"})
	if !rDirty.Rewritten || lastModelID.Load() != mExt.ID {
		t.Fatalf("dirty decision_model_id must degrade to mExt, got res=%+v model=%v", rDirty, lastModelID.Load())
	}
}
