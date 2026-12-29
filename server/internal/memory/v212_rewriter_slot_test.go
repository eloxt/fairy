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
	// V2.15 AC-7: QueryRewriter uses explicit extract_model_id, ignoring deprecated decision_model_id
	// and NEVER calling dedicated decision_config or main chat model.
	setSlot(store.SettingKeyDecisionModelID, mDec1.ID)
	setSlot(store.SettingKeyExtractModelID, mExt.ID)
	// Also enable dedicated decision_config in store to prove QueryRewriter never touches it.
	_, _ = st.SetSetting(ctx, "decision_config", json.RawMessage(`{"enabled":true,"protocol":"openai_decisions","model_id":"gpt-6-luna"}`))

	var failExt atomic.Bool
	var lastModelID atomic.Value
	var lastDisableThinking atomic.Bool
	var mainCalls atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if req.Model.ID == "m-main" {
			mainCalls.Add(1)
		}
		lastModelID.Store(req.Model.ID)
		lastDisableThinking.Store(req.DisableThinking)
		if req.Model.ID == mExt.ID && failExt.Load() {
			return llm.FakeStreamStep{Err: errors.New("upstream 503")}
		}
		return llm.FakeStreamStep{
			Chunks: []string{`{"subqueries":["上次 Fairy 部署方案进展"],"keywords":["Fairy","部署","方案"]}`},
			Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 30},
		}
	}
	var decisionAPICalls atomic.Int32
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.SetDecisionClient(fakeDecisionClientFunc(func(_ context.Context, _ llm.DecisionRequest) (llm.DecisionResponse, error) {
		decisionAPICalls.Add(1)
		return llm.DecisionResponse{}, errors.New("rewriter must never call decision API")
	}))

	curTime := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	rw := NewQueryRewriter(st, router, usageSvc, cache)
	rw.SetNowFunc(func() time.Time { return curTime })

	// 1. AC-7: hits mExt with DisableThinking=true, bills memory_rewrite to mExt, 0 calls to decision API.
	res := rw.Rewrite(ctx, RewriteInput{
		UserID:      "u1",
		RawUserText: "上次那个方案后来怎么样了",
	})
	if !res.Rewritten || lastModelID.Load() != mExt.ID || !lastDisableThinking.Load() {
		t.Fatalf("expected rewrite via mExt with DisableThinking=true, got res=%+v model=%v dt=%v", res, lastModelID.Load(), lastDisableThinking.Load())
	}
	if decisionAPICalls.Load() != 0 {
		t.Fatalf("QueryRewriter must NEVER call dedicated Decision API, got %d calls", decisionAPICalls.Load())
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
	if len(entries) != 1 || entries[0].ModelID == nil || *entries[0].ModelID != mExt.ID {
		t.Fatalf("expected 1 memory_rewrite usage entry attributed to mExt, got %+v", entries)
	}

	// 2. Trip circuit breaker on mExt -> local mirror & StateCache both open.
	failExt.Store(true)
	for i := 0; i < 3; i++ {
		r := rw.Rewrite(ctx, RewriteInput{UserID: "u1", RawUserText: "上次那个方案后来怎么样了"})
		if r.Rewritten {
			t.Fatalf("attempt %d expected failure", i)
		}
	}
	rOpen := rw.Rewrite(ctx, RewriteInput{UserID: "u1", RawUserText: "上次那个方案后来怎么样了"})
	if rOpen.SkippedReason != "circuit_open" {
		t.Fatalf("expected circuit_open on mExt, got %+v", rOpen)
	}

	// Switch extract_model_id -> mDec2 immediately works (circuit isolated per resolved model key).
	setSlot(store.SettingKeyExtractModelID, mDec2.ID)
	rDec2 := rw.Rewrite(ctx, RewriteInput{UserID: "u1", RawUserText: "上次那个方案后来怎么样了"})
	if !rDec2.Rewritten || lastModelID.Load() != mDec2.ID {
		t.Fatalf("switching extract_model_id to mDec2 must bypass mExt circuit immediately, got res=%+v model=%v", rDec2, lastModelID.Load())
	}

	// Switch back to mExt (still open) -> simulate Admin clearing StateCache key (cross-replica clear!)
	setSlot(store.SettingKeyExtractModelID, mExt.ID)
	failExt.Store(false)
	if err := cache.DeleteKV(ctx, RewriteCircuitKey(mExt.ID)); err != nil {
		t.Fatalf("DeleteKV: %v", err)
	}
	rRecovered := rw.Rewrite(ctx, RewriteInput{UserID: "u1", RawUserText: "上次那个方案后来怎么样了"})
	if !rRecovered.Rewritten || lastModelID.Load() != mExt.ID {
		t.Fatalf("Admin StateCache DeleteKV must immediately clear local QueryRewriter mirror, got %+v", rRecovered)
	}

	// 3. AC-7: Cleared or dirty extract_model_id skips 0ms; 0 calls to decision API and 0 calls to main model.
	setSlot(store.SettingKeyExtractModelID, "")
	rSkip := rw.Rewrite(ctx, RewriteInput{UserID: "u1", RawUserText: "上次那个方案后来怎么样了"})
	if rSkip.Rewritten || rSkip.SkippedReason != "no_decision_model" {
		t.Fatalf("cleared extract_model_id must 0ms skip, got %+v", rSkip)
	}
	if decisionAPICalls.Load() != 0 || mainCalls.Load() != 0 {
		t.Fatalf("expected 0 decision API calls and 0 main model calls, got dec=%d main=%d", decisionAPICalls.Load(), mainCalls.Load())
	}
}

type fakeDecisionClientFunc func(context.Context, llm.DecisionRequest) (llm.DecisionResponse, error)

func (f fakeDecisionClientFunc) Decide(ctx context.Context, req llm.DecisionRequest) (llm.DecisionResponse, error) {
	return f(ctx, req)
}
