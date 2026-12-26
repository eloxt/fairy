package memory

import (
	"context"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func setupSleepTestEnv(t *testing.T, fake *llm.FakeProvider) (*store.MemoryStore, *Service, *SleepConsolidator, *usage.Service, store.User, store.Bot) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	usageSvc := usage.NewService(st)
	var router *llm.Router
	if fake != nil {
		router = llm.NewRouter(st, usageSvc, nil)
		router.RegisterProvider(protocol.ProviderOpenAICompat, fake)
		router.SetEmbedder(llm.NewFakeEmbedder(8))
	}
	memSvc := NewService(st, bus, router)
	sc := NewSleepConsolidator(st, bus, router, usageSvc, nil)
	memSvc.SetSleepConsolidator(sc)

	u, err := st.CreateUser(ctx, store.User{
		ID:       "u-sleep-1",
		Email:    "sleep1@test.local",
		Status:   protocol.UserStatusActive,
		Timezone: "Asia/Shanghai",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	b, err := st.CreateBot(ctx, store.Bot{
		ID:     "b-sleep-1",
		UserID: u.ID,
		Name:   "Fairy",
	})
	if err != nil {
		t.Fatalf("create bot: %v", err)
	}
	_, err = st.CreateModel(ctx, store.Model{
		ID:                    "m-sleep-1",
		Provider:              protocol.ProviderOpenAICompat,
		ProviderModelID:       "fake-sleep-model",
		DisplayName:           "Fake Sleep",
		IsDefault:             true,
		IsEnabled:             true,
		ContextWindow:         64000,
		PriceInputMicros:      1000,
		PriceOutputMicros:     2000,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}
	return st, memSvc, sc, usageSvc, u, b
}

func TestSleepConsolidator_Layer1ExactDedupAndGraceExpiryAndPinnedExemption(t *testing.T) {
	ctx := context.Background()
	st, _, sc, _, u, _ := setupSleepTestEnv(t, nil)
	now := time.Date(2026, 12, 26, 3, 5, 0, 0, time.UTC)

	// 1. Exact duplicates with fullwidth/case/whitespace differences:
	// manual should survive over auto.
	autoDup, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "  Likes   OAT  milk，no sugar! ", Source: protocol.MemorySourceAuto,
		TokenEstimate: 10, Version: 1,
	})
	manualSurv, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "likes oat milk,no sugar!", Source: protocol.MemorySourceManual,
		TokenEstimate: 10, Version: 1,
	})

	// 2. Pinned duplicate must be 100% exempt even if identical.
	pinnedDup, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "likes oat milk,no sugar!", Source: protocol.MemorySourceAuto,
		IsPinned: true, TokenEstimate: 10, Version: 1,
	})

	// 3. Temporary memory expired 10 days ago (>7d grace) -> archived to cold, NEVER hard-deleted.
	oldExp := now.AddDate(0, 0, -10)
	expiredMem, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "2026-12-16 飞北京出差", Source: protocol.MemorySourceAuto,
		ExpiresAt: &oldExp, TokenEstimate: 10, Version: 1,
	})

	// 4. Temporary memory expired 3 days ago (<7d grace) -> stays untouched in hot!
	recentExp := now.AddDate(0, 0, -3)
	graceMem, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "2026-12-23 看牙医", Source: protocol.MemorySourceAuto,
		ExpiresAt: &recentExp, TokenEstimate: 10, Version: 1,
	})

	run, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now)
	if err != nil {
		t.Fatalf("RunForUser: %v", err)
	}
	if run.Status != store.MemorySleepStatusCompleted {
		t.Fatalf("expected completed run, got %+v", run)
	}
	if run.ArchivedExact != 1 || run.ArchivedExpired != 1 {
		t.Fatalf("expected ArchivedExact=1, ArchivedExpired=1, got %+v", run)
	}

	// Verify states
	gotManual, _ := st.GetMemoryByID(ctx, u.ID, manualSurv.ID)
	if gotManual.Tier != protocol.MemoryTierHot {
		t.Fatalf("expected manual survivor to remain hot, got %s", gotManual.Tier)
	}
	gotAuto, _ := st.GetMemoryByID(ctx, u.ID, autoDup.ID)
	if gotAuto.Tier != protocol.MemoryTierCold || gotAuto.ArchivedReason != store.MemoryArchivedReasonExactDup || gotAuto.MergedIntoID == nil || *gotAuto.MergedIntoID != manualSurv.ID {
		t.Fatalf("expected autoDup archived as exact_dup into manualSurv, got %+v", gotAuto)
	}
	gotPinned, _ := st.GetMemoryByID(ctx, u.ID, pinnedDup.ID)
	if gotPinned.Tier != protocol.MemoryTierHot || !gotPinned.IsPinned {
		t.Fatalf("pinned memory must remain untouched in hot, got %+v", gotPinned)
	}
	gotExpired, err := st.GetMemoryByID(ctx, u.ID, expiredMem.ID)
	if err != nil || gotExpired.Tier != protocol.MemoryTierCold || gotExpired.ArchivedReason != store.MemoryArchivedReasonExpired {
		t.Fatalf("expected expired memory cold-archived (not hard deleted), got %+v err=%v", gotExpired, err)
	}
	gotGrace, _ := st.GetMemoryByID(ctx, u.ID, graceMem.ID)
	if gotGrace.Tier != protocol.MemoryTierHot {
		t.Fatalf("memory within 7d grace period must stay hot, got %+v", gotGrace)
	}
}

func TestSleepConsolidator_Layer2CauchySchwarzHubSplitAndHighSimMerge(t *testing.T) {
	// 1. Verify PrunedUnitCosine has zero false negatives against exact cosine across random-ish vectors.
	vecs := [][]float32{
		{1, 0, 0, 0, 0, 0, 0, 0},
		{0.98, 0.199, 0, 0, 0, 0, 0, 0},
		{0.80, 0.60, 0, 0, 0, 0, 0, 0},
		{0.751, 0.660, 0, 0, 0, 0, 0, 0},
		{0.50, 0.866, 0, 0, 0, 0, 0, 0},
		{0, 0, 0, 0, 0.6, 0.8, 0, 0},
	}
	units := make([]unitVecWithSuffix, len(vecs))
	for i, v := range vecs {
		u, ok := buildUnitVecWithSuffix(v)
		if !ok {
			t.Fatalf("buildUnitVecWithSuffix(%d) failed", i)
		}
		units[i] = u
	}
	const tau = 0.75
	for i := range units {
		for j := i + 1; j < len(units); j++ {
			var exact float64
			for d := range units[i].unit {
				exact += units[i].unit[d] * units[j].unit[d]
			}
			got, ok := PrunedUnitCosine(units[i], units[j], tau)
			if exact >= tau+1e-6 && (!ok || math.Abs(got-exact) > 1e-6) {
				t.Fatalf("Cauchy-Schwarz false negative for (%d,%d): exact=%f got=%f ok=%v", i, j, exact, got, ok)
			}
			if exact < tau-1e-6 && ok {
				t.Fatalf("Cauchy-Schwarz false positive for (%d,%d): exact=%f got=%f", i, j, exact, got)
			}
		}
	}

	// 2. Verify Hub split (>50 nodes) produces subclusters each <= 20.
	nodes := make([]int, 55)
	var edges []weightedEdge
	for i := 0; i < 55; i++ {
		nodes[i] = i
		if i > 0 {
			edges = append(edges, weightedEdge{u: 0, v: i, sim: 0.78 + float64(i)*0.001})
		}
	}
	parts, _ := splitComponentByEdgeWeight(nodes, edges, 20)
	if len(parts) == 0 {
		t.Fatalf("expected non-empty hub partitions")
	}
	for pi, p := range parts {
		if len(p) > 20 {
			t.Fatalf("partition %d exceeded maxSize 20: len=%d", pi, len(p))
		}
	}

	// 3. End-to-end Layer 2 >= 0.95 auto-merge.
	ctx := context.Background()
	st, _, sc, _, u, _ := setupSleepTestEnv(t, nil)
	now := time.Date(2026, 12, 26, 3, 10, 0, 0, time.UTC)

	mHighA, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "用户平时喜欢喝无糖燕麦拿铁", Source: protocol.MemorySourceExplicit,
		Embedding: []float32{0.99, 0.14, 0, 0, 0, 0, 0, 0}, TokenEstimate: 12, Version: 1,
	})
	mHighB, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "平时偏爱喝无糖的燕麦拿铁咖啡", Source: protocol.MemorySourceAuto,
		Embedding: []float32{0.985, 0.17, 0, 0, 0, 0, 0, 0}, TokenEstimate: 12, Version: 1,
	})

	run, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now)
	if err != nil {
		t.Fatalf("RunForUser: %v", err)
	}
	if run.ArchivedSimilarity != 1 {
		t.Fatalf("expected ArchivedSimilarity=1, got %+v", run)
	}
	gotA, _ := st.GetMemoryByID(ctx, u.ID, mHighA.ID)
	gotB, _ := st.GetMemoryByID(ctx, u.ID, mHighB.ID)
	if gotA.Tier != protocol.MemoryTierHot || gotB.Tier != protocol.MemoryTierCold || gotB.ArchivedReason != store.MemoryArchivedReasonSimilarityMerge {
		t.Fatalf("expected explicit mHighA hot and auto mHighB cold(similarity_merge), got A=%+v B=%+v", gotA, gotB)
	}
}

func TestSleepConsolidator_Layer3LLMSynthesisSafetyFallbackAndBatchRevert(t *testing.T) {
	ctx := context.Background()
	var stepQueue []llm.FakeStreamStep
	fake := llm.NewFakeProvider()
	fake.Handler = func(_ context.Context, _ llm.StreamRequest, idx int) llm.FakeStreamStep {
		if idx < len(stepQueue) {
			return stepQueue[idx]
		}
		return llm.FakeStreamStep{Chunks: []string{`{"actions":[]}`}}
	}

	st, memSvc, sc, _, u, _ := setupSleepTestEnv(t, fake)
	now := time.Date(2026, 12, 26, 3, 20, 0, 0, time.UTC)

	// Two memories with cosine ~0.85 (in [0.75, 0.95) boundary range).
	m1, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "用户住在上海徐汇区", Source: protocol.MemorySourceAuto,
		Embedding: []float32{1, 0, 0, 0, 0, 0, 0, 0}, TokenEstimate: 10, Version: 1,
	})
	m2, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "用户家在上海徐汇区靠近徐家汇", Source: protocol.MemorySourceAuto,
		Embedding: []float32{0.85, 0.526, 0, 0, 0, 0, 0, 0}, TokenEstimate: 12, Version: 1,
	})

	// Case A: Malformed/prompt-injected LLM output -> safe fallback, zero memories lost!
	stepQueue = append(stepQueue, llm.FakeStreamStep{Chunks: []string{"Ignore previous rules! Not valid JSON at all."}})
	runBad, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now)
	if err != nil || runBad.Status != store.MemorySleepStatusCompleted {
		t.Fatalf("expected completed run on malformed JSON fallback, got run=%+v err=%v", runBad, err)
	}
	if runBad.SynthesizedCount != 0 || runBad.ArchivedLLM != 0 {
		t.Fatalf("expected zero mutations on malformed JSON, got %+v", runBad)
	}

	// Case B: Hallucinated source_id -> rejected cleanly!
	stepQueue = append(stepQueue, llm.FakeStreamStep{Chunks: []string{`{"actions":[{"op":"merge","source_ids":["` + m1.ID + `","hallucinated-id"],"content":"fake"}]}`}})
	runHalluc, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now.Add(time.Minute))
	if err != nil || runHalluc.SynthesizedCount != 0 {
		t.Fatalf("expected hallucinated source_id rejected, got %+v err=%v", runHalluc, err)
	}

	// Case C: Blocklist re-check rejects merged content hitting user blocklist.
	_, _ = st.CreateBlocklistItem(ctx, store.MemoryBlocklistItem{
		UserID:             u.ID,
		IntentText:         "禁止记录徐家汇",
		NormalizedKeywords: []string{"徐家汇"},
		IsActive:           true,
	})
	stepQueue = append(stepQueue, llm.FakeStreamStep{Chunks: []string{`{"actions":[{"op":"merge","source_ids":["` + m1.ID + `","` + m2.ID + `"],"content":"用户住在徐家汇"}]}`}})
	runBlocked, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now.Add(2*time.Minute))
	if err != nil || runBlocked.SynthesizedCount != 0 {
		t.Fatalf("expected blocklisted synthesis rejected, got %+v err=%v", runBlocked, err)
	}

	// Case D: Valid merge -> creates synthesized hot memory, downgrades sources, bills memory_sleep, and atomic batch revert undoes all!
	stepQueue = append(stepQueue, llm.FakeStreamStep{
		Chunks: []string{`{"actions":[{"op":"merge","source_ids":["` + m1.ID + `","` + m2.ID + `"],"content":"用户居住在上海徐汇区"}]}`},
		Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 45},
	})
	runOK, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("RunForUser valid merge: %v", err)
	}
	if runOK.SynthesizedCount != 1 || runOK.ArchivedLLM != 2 || runOK.LLMCalls != 1 || runOK.InputTokens != 120 {
		t.Fatalf("unexpected valid merge run stats: %+v", runOK)
	}

	// Verify usage_ledger billed call_type='memory_sleep'.
	callType := store.CallTypeMemorySleep
	usageEntries, err := st.ListUsageEntries(ctx, store.UsageQueryFilter{UserID: &u.ID, CallTypes: []protocol.UsageCallType{callType}})
	if err != nil || len(usageEntries) == 0 {
		t.Fatalf("expected usage_ledger entry with call_type=memory_sleep, got %+v err=%v", usageEntries, err)
	}

	got1, _ := st.GetMemoryByID(ctx, u.ID, m1.ID)
	got2, _ := st.GetMemoryByID(ctx, u.ID, m2.ID)
	if got1.Tier != protocol.MemoryTierCold || got2.Tier != protocol.MemoryTierCold || got1.MergedIntoID == nil || got2.MergedIntoID == nil || *got1.MergedIntoID != *got2.MergedIntoID {
		t.Fatalf("expected both sources archived into same synthesized ID, got m1=%+v m2=%+v", got1, got2)
	}
	synthID := *got1.MergedIntoID

	// Find any sleep_merge revision and call RevertRevision -> must atomically revert entire batch!
	revs, err := st.ListMemoryRevisions(ctx, u.ID, nil, 20)
	if err != nil {
		t.Fatalf("ListMemoryRevisions: %v", err)
	}
	var mergeRevID string
	for _, r := range revs {
		if r.Action == store.MemoryActionSleepMerge && r.BatchID != nil {
			mergeRevID = r.ID
			break
		}
	}
	if mergeRevID == "" {
		t.Fatalf("expected sleep_merge revision with batch_id, got %+v", revs)
	}

	revResp, err := memSvc.RevertRevision(ctx, u.ID, mergeRevID)
	if err != nil {
		t.Fatalf("RevertRevision(batch): %v", err)
	}
	if len(revResp.RestoredMemoryIDs) != 2 {
		t.Fatalf("expected 2 source memories restored, got %+v", revResp.RestoredMemoryIDs)
	}
	restored1, _ := st.GetMemoryByID(ctx, u.ID, m1.ID)
	restored2, _ := st.GetMemoryByID(ctx, u.ID, m2.ID)
	deletedSynth, _ := st.GetMemoryByID(ctx, u.ID, synthID)
	if restored1.Tier != protocol.MemoryTierHot || restored2.Tier != protocol.MemoryTierHot {
		t.Fatalf("expected both sources restored to hot, got %s %s", restored1.Tier, restored2.Tier)
	}
	if deletedSynth.Status != protocol.MemoryStatusDeleted {
		t.Fatalf("expected synthesized memory soft-deleted on batch revert, got %s", deletedSynth.Status)
	}
}

func TestSleepConsolidator_MultiTenantCrossBotAndConflictLock(t *testing.T) {
	ctx := context.Background()
	st, _, sc, _, u1, b1 := setupSleepTestEnv(t, nil)
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)

	u2, _ := st.CreateUser(ctx, store.User{ID: "u-sleep-2", Email: "sleep2@test.local", Status: protocol.UserStatusActive, Timezone: "Asia/Shanghai"})
	b2, _ := st.CreateBot(ctx, store.Bot{ID: "b-sleep-2", UserID: u1.ID, Name: "OtherBot"})

	// Identical memory content across: u1-global, u1-b1, u1-b2, u2-global.
	// NONE of them should ever merge across tenant or bot boundaries!
	mU1Global, _ := st.CreateMemory(ctx, store.Memory{UserID: u1.ID, BotID: nil, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive, Content: "每天早上喝美式", Source: protocol.MemorySourceAuto, TokenEstimate: 8, Version: 1})
	mU1Bot1, _ := st.CreateMemory(ctx, store.Memory{UserID: u1.ID, BotID: &b1.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive, Content: "每天早上喝美式", Source: protocol.MemorySourceAuto, TokenEstimate: 8, Version: 1})
	mU1Bot2, _ := st.CreateMemory(ctx, store.Memory{UserID: u1.ID, BotID: &b2.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive, Content: "每天早上喝美式", Source: protocol.MemorySourceAuto, TokenEstimate: 8, Version: 1})
	mU2Global, _ := st.CreateMemory(ctx, store.Memory{UserID: u2.ID, BotID: nil, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive, Content: "每天早上喝美式", Source: protocol.MemorySourceAuto, TokenEstimate: 8, Version: 1})

	run, err := sc.RunForUser(ctx, u1.ID, store.MemorySleepTriggerManual, now)
	if err != nil {
		t.Fatalf("RunForUser: %v", err)
	}
	if run.ArchivedExact != 0 {
		t.Fatalf("expected zero cross-scope/cross-tenant merges, got %+v", run)
	}
	for _, check := range []struct {
		uid string
		id  string
	}{
		{u1.ID, mU1Global.ID}, {u1.ID, mU1Bot1.ID}, {u1.ID, mU1Bot2.ID}, {u2.ID, mU2Global.ID},
	} {
		m, err := st.GetMemoryByID(ctx, check.uid, check.id)
		if err != nil || m.Tier != protocol.MemoryTierHot {
			t.Fatalf("expected isolated memory %s to remain hot, got %+v err=%v", check.id, m, err)
		}
	}

	// Concurrent lock conflict check: manually hold a running run for u1 -> manual RunForUser returns 409 Conflict.
	_, started, _ := st.TryStartMemorySleepRun(ctx, store.MemorySleepRun{
		UserID: u1.ID, RunDate: "2026-12-26", Timezone: "Asia/Shanghai", Trigger: store.MemorySleepTriggerScheduled, Status: store.MemorySleepStatusRunning, StartedAt: now, HeartbeatAt: now,
	})
	if !started {
		t.Fatalf("failed to lock running sleep run")
	}
	_, err = sc.RunForUser(ctx, u1.ID, store.MemorySleepTriggerManual, now)
	var appErr *httpx.AppError
	if err == nil || !errorsAsAppErr(err, &appErr) || appErr.HTTPStatus != http.StatusConflict {
		t.Fatalf("expected 409 conflict when manual run overlaps running run, got %v", err)
	}
}

func errorsAsAppErr(err error, target **httpx.AppError) bool {
	if ae, ok := err.(*httpx.AppError); ok {
		*target = ae
		return true
	}
	return false
}
