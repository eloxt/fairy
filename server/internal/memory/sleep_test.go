package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"sync/atomic"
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
	runHalluc, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now.Add(15*time.Minute))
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
	runBlocked, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now.Add(30*time.Minute))
	if err != nil || runBlocked.SynthesizedCount != 0 {
		t.Fatalf("expected blocklisted synthesis rejected, got %+v err=%v", runBlocked, err)
	}

	// Case D: Valid merge -> creates synthesized hot memory, downgrades sources, bills memory_sleep, and atomic batch revert undoes all!
	stepQueue = append(stepQueue, llm.FakeStreamStep{
		Chunks: []string{`{"actions":[{"op":"merge","source_ids":["` + m1.ID + `","` + m2.ID + `"],"content":"用户居住在上海徐汇区"}]}`},
		Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 45},
	})
	runOK, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now.Add(45*time.Minute))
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

func TestMemoryRevertRevision_PreFlightConflictAndBatchIDNil(t *testing.T) {
	// B-P1-4 & B-P2-2: RevertRevision must pre-flight verify all batch memories (409 on edit/pin/forget with zero partial mutation),
	// and on clean revert must set BatchID=nil on the newly created revert revision.
	ctx := context.Background()
	st, memSvc, sc, _, u1, _ := setupSleepTestEnv(t, nil)
	now := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)

	vecA := []float32{1, 0, 0, 0, 0, 0, 0, 0}
	vecB := []float32{0.995, float32(math.Sqrt(1 - 0.995*0.995)), 0, 0, 0, 0, 0, 0}
	m1, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u1.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "我偏好暗色主题", ContentHash: "h-rv-1", TokenEstimate: 8, Embedding: vecA, Version: 1,
		CreatedAt: now.Add(-10 * 24 * time.Hour), UpdatedAt: now.Add(-10 * 24 * time.Hour),
	})
	m2, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u1.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "我偏好暗色主题和紧凑布局", ContentHash: "h-rv-2", TokenEstimate: 12, Embedding: vecB, Version: 1,
		CreatedAt: now.Add(-9 * 24 * time.Hour), UpdatedAt: now.Add(-9 * 24 * time.Hour),
	})

	run, err := sc.RunForUser(ctx, u1.ID, store.MemorySleepTriggerManual, now)
	if err != nil || run.ArchivedSimilarity < 1 {
		t.Fatalf("expected sleep merge >= 1, run=%+v err=%v", run, err)
	}

	revs, _ := st.ListMemoryRevisions(ctx, u1.ID, nil, 20)
	var batchRev store.MemoryRevision
	for _, r := range revs {
		if r.BatchID != nil && *r.BatchID != "" {
			batchRev = r
			break
		}
	}
	if batchRev.ID == "" {
		t.Fatalf("expected a sleep batch revision, got %+v", revs)
	}

	// 1. Manually pin m2 (or edit m1/m2) -> RevertRevision must fail 409 without mutating the batch!
	m1Cur, _ := st.GetMemoryByID(ctx, u1.ID, m1.ID)
	m2Cur, _ := st.GetMemoryByID(ctx, u1.ID, m2.ID)
	targetToEdit := m1Cur
	if batchRev.MemoryID != nil && *batchRev.MemoryID == m2.ID {
		targetToEdit = m2Cur
	}
	newContent := targetToEdit.Content + "（手动修改）"
	if _, err := memSvc.UpdateMemory(ctx, u1.ID, targetToEdit.ID, protocol.UpdateMemoryRequest{
		Content: &newContent,
		Version: targetToEdit.Version,
	}); err != nil {
		t.Fatalf("manual UpdateMemory: %v", err)
	}

	_, err = memSvc.RevertRevision(ctx, u1.ID, batchRev.ID)
	var appErr *httpx.AppError
	if err == nil || !errorsAsAppErr(err, &appErr) || appErr.HTTPStatus != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when batch memory was manually edited, got %v", err)
	}

	// 2. Now run a fresh clean merge on two new memories, revert cleanly, and verify BatchID==nil on the revert revision!
	vecC := []float32{0, 1, 0, 0, 0, 0, 0, 0}
	vecD := []float32{float32(math.Sqrt(1 - 0.995*0.995)), 0.995, 0, 0, 0, 0, 0, 0}
	m3, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u1.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "我常用 Go 语言开发后端", ContentHash: "h-rv-3", TokenEstimate: 10, Embedding: vecC, Version: 1,
		CreatedAt: now.Add(-5 * 24 * time.Hour), UpdatedAt: now.Add(-5 * 24 * time.Hour),
	})
	_, _ = st.CreateMemory(ctx, store.Memory{
		UserID: u1.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "我常用 Go 语言开发后端服务", ContentHash: "h-rv-4", TokenEstimate: 12, Embedding: vecD, Version: 1,
		CreatedAt: now.Add(-4 * 24 * time.Hour), UpdatedAt: now.Add(-4 * 24 * time.Hour),
	})
	run2, err := sc.RunForUser(ctx, u1.ID, store.MemorySleepTriggerManual, now.Add(15*time.Minute))
	if err != nil || run2.ArchivedSimilarity < 1 {
		t.Fatalf("expected 2nd sleep merge >= 1, run2=%+v err=%v", run2, err)
	}
	revs2, _ := st.ListMemoryRevisions(ctx, u1.ID, nil, 30)
	var cleanBatchRev store.MemoryRevision
	for _, r := range revs2 {
		if r.MemoryID != nil && *r.MemoryID == m3.ID && r.BatchID != nil {
			cleanBatchRev = r
			break
		}
	}
	if cleanBatchRev.ID == "" {
		t.Fatalf("expected batch revision for m3, got %+v", revs2)
	}
	if _, err := memSvc.RevertRevision(ctx, u1.ID, cleanBatchRev.ID); err != nil {
		t.Fatalf("expected clean batch revert to succeed, got %v", err)
	}
	revsAfter, _ := st.ListMemoryRevisions(ctx, u1.ID, nil, 30)
	var foundRevert bool
	for _, r := range revsAfter {
		if r.Action == protocol.MemoryActionRevert {
			foundRevert = true
			if r.BatchID != nil {
				t.Fatalf("B-P2-2 violated: revert revision %s must have BatchID == nil, got %q", r.ID, *r.BatchID)
			}
		}
	}
	if !foundRevert {
		t.Fatalf("expected at least one MemoryActionRevert revision")
	}
}

func TestMemorySleep_SweepExpiredPreserves7DayGraceAndPin(t *testing.T) {
	// B-P1-5: SweepExpiredMemories marks expired unpinned memories as status='expired' WITHOUT demoting tier to cold,
	// skips pinned memories completely, and lets Sleep Layer 1b enforce the 7-day grace period with archived_reason='expired'.
	ctx := context.Background()
	st, _, sc, _, u1, _ := setupSleepTestEnv(t, nil)
	now := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)

	exp3d := now.Add(-3 * 24 * time.Hour)
	exp10d := now.Add(-10 * 24 * time.Hour)

	mRecentExp, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u1.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "3天前过期的临时事项", ContentHash: "h-exp-3d", TokenEstimate: 10, ExpiresAt: &exp3d, Version: 1,
		CreatedAt: now.Add(-20 * 24 * time.Hour), UpdatedAt: now.Add(-20 * 24 * time.Hour),
	})
	mOldExp, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u1.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "10天前过期的临时事项", ContentHash: "h-exp-10d", TokenEstimate: 10, ExpiresAt: &exp10d, Version: 1,
		CreatedAt: now.Add(-20 * 24 * time.Hour), UpdatedAt: now.Add(-20 * 24 * time.Hour),
	})
	mPinnedExp, _ := st.CreateMemory(ctx, store.Memory{
		UserID: u1.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		IsPinned: true, Content: "置顶但带过期时间的记忆", ContentHash: "h-exp-pin", TokenEstimate: 10, ExpiresAt: &exp10d, Version: 1,
		CreatedAt: now.Add(-20 * 24 * time.Hour), UpdatedAt: now.Add(-20 * 24 * time.Hour),
	})

	swept, err := st.SweepExpiredMemories(ctx, now)
	if err != nil {
		t.Fatalf("SweepExpiredMemories: %v", err)
	}
	if swept != 2 {
		t.Fatalf("expected 2 unpinned expired memories marked expired, got %d", swept)
	}
	gotRecent, _ := st.GetMemoryByID(ctx, u1.ID, mRecentExp.ID)
	gotOld, _ := st.GetMemoryByID(ctx, u1.ID, mOldExp.ID)
	gotPin, _ := st.GetMemoryByID(ctx, u1.ID, mPinnedExp.ID)
	if gotRecent.Tier != protocol.MemoryTierHot || gotRecent.Status != protocol.MemoryStatusExpired {
		t.Fatalf("expected <7d expired memory kept hot+expired, got %+v", gotRecent)
	}
	if gotOld.Tier != protocol.MemoryTierHot || gotOld.Status != protocol.MemoryStatusExpired {
		t.Fatalf("expected >7d expired memory kept hot+expired until Sleep Layer 1b, got %+v", gotOld)
	}
	if gotPin.Tier != protocol.MemoryTierHot || gotPin.Status != protocol.MemoryStatusActive {
		t.Fatalf("expected pinned expired memory untouched (hot+active), got %+v", gotPin)
	}

	// Run Sleep Layer 1b -> archives ONLY mOldExp (>7d unpinned) with archived_reason='expired' + undo revision!
	if _, err := sc.RunForUser(ctx, u1.ID, store.MemorySleepTriggerManual, now); err != nil {
		t.Fatalf("RunForUser: %v", err)
	}
	gotRecent, _ = st.GetMemoryByID(ctx, u1.ID, mRecentExp.ID)
	gotOld, _ = st.GetMemoryByID(ctx, u1.ID, mOldExp.ID)
	gotPin, _ = st.GetMemoryByID(ctx, u1.ID, mPinnedExp.ID)
	if gotRecent.Tier != protocol.MemoryTierHot {
		t.Fatalf("expected <7d expired memory still in 7-day grace period (hot), got %+v", gotRecent)
	}
	if gotOld.Tier != protocol.MemoryTierCold || gotOld.ArchivedReason != store.MemoryArchivedReasonExpired {
		t.Fatalf("expected >7d expired memory cold with archived_reason='expired', got %+v", gotOld)
	}
	if gotPin.Tier != protocol.MemoryTierHot || gotPin.Status != protocol.MemoryStatusActive {
		t.Fatalf("expected pinned memory still hot+active after Sleep, got %+v", gotPin)
	}
}

func TestMemorySleep_Disabled403AndManualCooldown429(t *testing.T) {
	// B-P1-7: memory_sleep_policy.enabled=false returns 403 on manual trigger;
	// 2nd manual trigger within 10m returns 429 with details.retry_after_seconds + HTTP Retry-After header.
	ctx := context.Background()
	st, memSvc, sc, _, u1, _ := setupSleepTestEnv(t, nil)
	now := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)

	pol := store.DefaultMemorySleepPolicy()
	pol.Enabled = false
	raw, _ := json.Marshal(pol)
	_, _ = st.SetSetting(ctx, "memory_sleep_policy", raw)

	_, err := sc.RunForUser(ctx, u1.ID, store.MemorySleepTriggerManual, now)
	var appErr *httpx.AppError
	if err == nil || !errorsAsAppErr(err, &appErr) || appErr.HTTPStatus != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden when policy disabled, got %v", err)
	}

	// Re-enable policy and trigger twice within 10 minutes -> 2nd returns 429 with details.retry_after_seconds > 0.
	pol.Enabled = true
	raw, _ = json.Marshal(pol)
	_, _ = st.SetSetting(ctx, "memory_sleep_policy", raw)

	if _, err := sc.RunForUser(ctx, u1.ID, store.MemorySleepTriggerManual, now); err != nil {
		t.Fatalf("expected first manual sleep run to succeed, got %v", err)
	}
	_, err = sc.RunForUser(ctx, u1.ID, store.MemorySleepTriggerManual, now.Add(2*time.Minute))
	var appErr2 *httpx.AppError
	if err == nil || !errorsAsAppErr(err, &appErr2) || appErr2.HTTPStatus != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests on 2nd manual run within 10m, got %v", err)
	}
	details, _ := appErr2.Details.(map[string]any)
	secs, _ := details["retry_after_seconds"].(int)
	if secs <= 0 {
		t.Fatalf("expected positive details.retry_after_seconds, got %+v", appErr2.Details)
	}
	// Slight backward clock skew (elapsed < 0) must still enforce cooldown rather than bypassing it.
	_, errSkew := sc.RunForUser(ctx, u1.ID, store.MemorySleepTriggerManual, now.Add(-5*time.Second))
	var appErrSkew *httpx.AppError
	if errSkew == nil || !errorsAsAppErr(errSkew, &appErrSkew) || appErrSkew.HTTPStatus != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on backward clock skew within cooldown, got %v", errSkew)
	}
	_ = memSvc
}

func TestMemorySleep_Layer2CandidateCap(t *testing.T) {
	// B-P2-3: Layer 2 vector clustering caps candidates at sleepLayer2MaxCandidates (1000) cleanly.
	ctx := context.Background()
	st, _, sc, _, u1, _ := setupSleepTestEnv(t, nil)
	now := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)

	total := sleepLayer2MaxCandidates + 25
	for i := 0; i < total; i++ {
		angle := float64(i) * (math.Pi / float64(total))
		_, _ = st.CreateMemory(ctx, store.Memory{
			UserID: u1.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
			Content:       fmt.Sprintf("记忆条目 #%d", i),
			ContentHash:   fmt.Sprintf("cap-hash-%d", i),
			TokenEstimate: 6,
			Version:       1,
			Embedding:     []float32{float32(math.Cos(angle)), float32(math.Sin(angle)), 0, 0, 0, 0, 0, 0},
			CreatedAt:     now.Add(-time.Duration(total-i) * time.Minute),
			UpdatedAt:     now.Add(-time.Duration(total-i) * time.Minute),
		})
	}

	run, err := sc.RunForUser(ctx, u1.ID, store.MemorySleepTriggerManual, now)
	if err != nil {
		t.Fatalf("RunForUser with >1000 candidates failed: %v", err)
	}
	if run.Status != store.MemorySleepStatusCompleted {
		t.Fatalf("expected completed run, got %+v", run)
	}
}

type sleepHookStore struct {
	store.Store
	onListRuns func(ctx context.Context, userID string, limit int) ([]store.MemorySleepRun, error)
}

func (s *sleepHookStore) ListMemorySleepRuns(ctx context.Context, userID string, limit int) ([]store.MemorySleepRun, error) {
	if s.onListRuns != nil {
		return s.onListRuns(ctx, userID, limit)
	}
	return s.Store.ListMemorySleepRuns(ctx, userID, limit)
}

func TestSleepConsolidator_ManualLockPerUserAndFailClosedOnListError(t *testing.T) {
	ctx := context.Background()
	base := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	defer bus.Close()

	uA, _ := base.CreateUser(ctx, store.User{ID: "u-lock-a", Email: "a@test.local", Status: protocol.UserStatusActive, Timezone: "Asia/Shanghai"})
	uB, _ := base.CreateUser(ctx, store.User{ID: "u-lock-b", Email: "b@test.local", Status: protocol.UserStatusActive, Timezone: "Asia/Shanghai"})
	uC, _ := base.CreateUser(ctx, store.User{ID: "u-lock-c", Email: "c@test.local", Status: protocol.UserStatusActive, Timezone: "Asia/Shanghai"})

	userAEntered := make(chan struct{})
	releaseUserA := make(chan struct{})
	errListBoom := errors.New("simulated list sleep runs db outage")

	hookSt := &sleepHookStore{
		Store: base,
		onListRuns: func(ctx context.Context, userID string, limit int) ([]store.MemorySleepRun, error) {
			switch userID {
			case uA.ID:
				close(userAEntered)
				<-releaseUserA
				return base.ListMemorySleepRuns(ctx, userID, limit)
			case uC.ID:
				return nil, errListBoom
			default:
				return base.ListMemorySleepRuns(ctx, userID, limit)
			}
		},
	}

	sc := NewSleepConsolidator(hookSt, bus, nil, usage.NewService(hookSt), nil)
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)

	// 1. Start manual run for User A and pause inside User A's per-user manual lock.
	doneA := make(chan error, 1)
	go func() {
		_, err := sc.RunForUser(ctx, uA.ID, store.MemorySleepTriggerManual, now)
		doneA <- err
	}()
	<-userAEntered

	// 2. While User A holds its manual lock, User B MUST complete without blocking on User A!
	doneB := make(chan error, 1)
	go func() {
		runB, err := sc.RunForUser(ctx, uB.ID, store.MemorySleepTriggerManual, now)
		if err == nil && runB.Status != store.MemorySleepStatusCompleted {
			err = fmt.Errorf("expected completed run for user B, got %s", runB.Status)
		}
		doneB <- err
	}()
	select {
	case errB := <-doneB:
		if errB != nil {
			close(releaseUserA)
			t.Fatalf("User B manual sleep run failed while User A held lock: %v", errB)
		}
	case <-time.After(3 * time.Second):
		close(releaseUserA)
		t.Fatal("User B blocked on User A manual lock (mutex is still global instead of per-user)")
	}
	close(releaseUserA)
	if errA := <-doneA; errA != nil {
		t.Fatalf("User A manual sleep run failed: %v", errA)
	}

	// 3. When ListMemorySleepRuns returns an error, RunForUser MUST fail closed (never start a run).
	_, errC := sc.RunForUser(ctx, uC.ID, store.MemorySleepTriggerManual, now)
	if !errors.Is(errC, errListBoom) {
		t.Fatalf("expected fail-closed error %v, got %v", errListBoom, errC)
	}
	runsC, err := base.ListMemorySleepRuns(ctx, uC.ID, 10)
	if err != nil {
		t.Fatalf("ListMemorySleepRuns uC: %v", err)
	}
	if len(runsC) != 0 {
		t.Fatalf("expected 0 sleep runs created when ListMemorySleepRuns errors, got %d", len(runsC))
	}
}

func TestSleepConsolidator_ShardedManualLocksMutexIsolationAndConstantMemory(t *testing.T) {
	ctx := context.Background()
	base := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	defer bus.Close()

	uSame, _ := base.CreateUser(ctx, store.User{ID: "u-shard-same", Email: "same@test.local", Status: protocol.UserStatusActive, Timezone: "Asia/Shanghai"})
	uDiff1, _ := base.CreateUser(ctx, store.User{ID: "u-shard-alpha", Email: "alpha@test.local", Status: protocol.UserStatusActive, Timezone: "Asia/Shanghai"})
	// Pick a second user ID guaranteed to map to a distinct shard from uDiff1.
	uDiff2ID := "u-shard-beta"
	if manualLockShardIndex(uDiff1.ID, 256) == manualLockShardIndex(uDiff2ID, 256) {
		uDiff2ID = "u-shard-gamma-alt"
	}
	uDiff2, _ := base.CreateUser(ctx, store.User{ID: uDiff2ID, Email: "beta@test.local", Status: protocol.UserStatusActive, Timezone: "Asia/Shanghai"})

	if manualLockShardIndex(uDiff1.ID, 256) == manualLockShardIndex(uDiff2.ID, 256) {
		t.Fatalf("expected distinct shards for %q and %q", uDiff1.ID, uDiff2.ID)
	}

	var sameConcurrent atomic.Int32
	var sameMaxConcurrent atomic.Int32
	sameEntered := make(chan struct{}, 1)
	releaseSame := make(chan struct{})
	diff1Entered := make(chan struct{})
	releaseDiff1 := make(chan struct{})

	hookSt := &sleepHookStore{
		Store: base,
		onListRuns: func(ctx context.Context, userID string, limit int) ([]store.MemorySleepRun, error) {
			switch userID {
			case uSame.ID:
				cur := sameConcurrent.Add(1)
				for {
					prev := sameMaxConcurrent.Load()
					if cur <= prev || sameMaxConcurrent.CompareAndSwap(prev, cur) {
						break
					}
				}
				select {
				case sameEntered <- struct{}{}:
					<-releaseSame
				default:
				}
				res, err := base.ListMemorySleepRuns(ctx, userID, limit)
				sameConcurrent.Add(-1)
				return res, err
			case uDiff1.ID:
				close(diff1Entered)
				<-releaseDiff1
				return base.ListMemorySleepRuns(ctx, userID, limit)
			default:
				return base.ListMemorySleepRuns(ctx, userID, limit)
			}
		},
	}

	sc := NewSleepConsolidator(hookSt, bus, nil, usage.NewService(hookSt), nil)
	if len(sc.manualLockShards) != 256 {
		t.Fatalf("expected fixed 256 sharded locks, got %d", len(sc.manualLockShards))
	}
	now := time.Date(2026, 12, 26, 5, 0, 0, 0, time.UTC)

	// 1. Same user concurrent manual triggers are strictly serialized (max in-flight == 1, second hits cooldown/conflict).
	errCh := make(chan error, 2)
	go func() {
		_, err := sc.RunForUser(ctx, uSame.ID, store.MemorySleepTriggerManual, now)
		errCh <- err
	}()
	<-sameEntered
	go func() {
		_, err := sc.RunForUser(ctx, uSame.ID, store.MemorySleepTriggerManual, now)
		errCh <- err
	}()
	time.Sleep(40 * time.Millisecond)
	close(releaseSame)
	err1, err2 := <-errCh, <-errCh
	if sameMaxConcurrent.Load() != 1 {
		t.Fatalf("expected same-user manual lock to serialize ListMemorySleepRuns (max=1), got max=%d", sameMaxConcurrent.Load())
	}
	successes := 0
	if err1 == nil {
		successes++
	}
	if err2 == nil {
		successes++
	}
	if successes != 1 {
		t.Fatalf("expected exactly 1 succeeded manual run and 1 rejected (409/429) for concurrent same-user triggers, got err1=%v err2=%v", err1, err2)
	}

	// 2. Different-shard users do NOT block each other.
	doneDiff1 := make(chan error, 1)
	go func() {
		_, err := sc.RunForUser(ctx, uDiff1.ID, store.MemorySleepTriggerManual, now)
		doneDiff1 <- err
	}()
	<-diff1Entered

	doneDiff2 := make(chan error, 1)
	go func() {
		_, err := sc.RunForUser(ctx, uDiff2.ID, store.MemorySleepTriggerManual, now)
		doneDiff2 <- err
	}()
	select {
	case err := <-doneDiff2:
		if err != nil {
			close(releaseDiff1)
			t.Fatalf("different-shard user failed while first user held shard lock: %v", err)
		}
	case <-time.After(3 * time.Second):
		close(releaseDiff1)
		t.Fatal("different-shard user blocked on unrelated user's shard lock")
	}
	close(releaseDiff1)
	if err := <-doneDiff1; err != nil {
		t.Fatalf("first user manual sleep run failed: %v", err)
	}

	// 3. Concurrency & O(1) memory smoke across 2,000 distinct user IDs under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 250; i++ {
				unlock := sc.lockManualUser(fmt.Sprintf("user-o1-%d-%d", worker, i))
				unlock()
			}
		}(g)
	}
	wg.Wait()
}
