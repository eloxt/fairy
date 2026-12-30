package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV28_ExtractPureUserText_StripsInjectedBlocksPreservesUserBrackets(t *testing.T) {
	raw := strings.Join([]string{
		"[Message sent-at: 2026-12-28T09:00:00Z]",
		"<hot_memories>\n[m:11111111] (global) User lives in Shanghai\n</hot_memories>",
		"<procedural_update>\n+ [p:aaaa1111] (override) (global) Reply concisely\n</procedural_update>",
		"<retrieved_context>\n[Relevant Long-Term Memories]\n- old fact\n</retrieved_context>",
		"[紧急] 3月2日到6日去东京出差，记得查 ERR_CONN_RESET 和 v2.8.1 的问题",
		"```go\nfunc main() { fmt.Println(\"code dump\") }\n```",
	}, "\n\n")

	pure := ExtractPureUserText(raw)
	if strings.Contains(pure, "User lives in Shanghai") || strings.Contains(pure, "Reply concisely") || strings.Contains(pure, "old fact") || strings.Contains(pure, "Message sent-at") || strings.Contains(pure, "code dump") {
		t.Fatalf("injected XML/system/code leaked into pure user text: %q", pure)
	}
	if !strings.Contains(pure, "[紧急] 3月2日到6日去东京出差") || !strings.Contains(pure, "ERR_CONN_RESET") || !strings.Contains(pure, "v2.8.1") {
		t.Fatalf("user text or bracketed dates/anchors lost: %q", pure)
	}
}

func TestV28_NeedsQueryRewrite_SkipDirectTriggerReferential(t *testing.T) {
	skipCases := []string{
		"杭州今天天气怎么样",
		"查一下 https://example.com/docs/v2.8",
		"帮我看下 server/internal/memory/rewriter.go",
		"panic: runtime error at line 42",
		"Go 1.24 release notes",
	}
	for _, q := range skipCases {
		if NeedsQueryRewrite(q, true) {
			t.Fatalf("expected direct/anchor query %q to skip rewrite at 0ms", q)
		}
	}

	triggerCases := []struct {
		q          string
		hasHistory bool
	}{
		{"那个方案后来怎么样了", false},
		{"你记得我什么", false},
		{"他上周怎么说的", true},
		{"what do you know about me", false},
		{"how did it go with that plan", true},
		{"我搬家前以前住在哪", false},
	}
	for _, tc := range triggerCases {
		if !NeedsQueryRewrite(tc.q, tc.hasHistory) {
			t.Fatalf("expected query %q (hasHistory=%v) to trigger rewrite", tc.q, tc.hasHistory)
		}
	}
}

func seedRewriteModel(t *testing.T, st *store.MemoryStore, modelID string) store.Model {
	t.Helper()
	ctx := context.Background()
	m, err := st.CreateModel(ctx, store.Model{
		ID:              modelID,
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "qwen-turbo-test",
		DisplayName:     "Fast Rewrite Model",
		ContextWindow:   32000,
		MaxOutputTokens: 1024,
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	return m
}

func TestV28_QueryRewriter_D2SkipWhenExtractModelUnset(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	var llmCalls atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		llmCalls.Add(1)
		return llm.FakeStreamStep{Chunks: []string{`{"subqueries":["上次方案进展"],"keywords":["方案","进展"]}`}}
	}
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	mainModel := seedRewriteModel(t, st, "main-model-1")

	rewriter := NewQueryRewriter(st, router, nil, realtime.NewMemoryStateCache())

	// V2.12 strict red line: when decision_model_id and extract_model_id are unset, skip at 0ms, 0 LLM calls.
	res := rewriter.Rewrite(ctx, RewriteInput{
		UserID:            "u1",
		RawUserText:       "那个方案后来怎么样了",
		FallbackMainModel: &mainModel,
	})
	if res.Rewritten || res.SkippedReason != "no_decision_model" {
		t.Fatalf("expected skip with no_decision_model, got %+v", res)
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 LLM calls when decision/extract models unset, got %d", llmCalls.Load())
	}

	// Even if legacy query_rewrite_fallback_to_main=true is present in DB, V2.12 NEVER falls back to main model.
	pol := store.DefaultMemoryV3Policy()
	pol.QueryRewriteFallbackToMain = true
	rawPol, _ := json.Marshal(pol)
	_, _ = st.SetSetting(ctx, "memory_v3_policy", rawPol)

	res2 := rewriter.Rewrite(ctx, RewriteInput{
		UserID:            "u1",
		RawUserText:       "那个方案后来怎么样了",
		FallbackMainModel: &mainModel,
	})
	if res2.Rewritten || res2.SkippedReason != "no_decision_model" || llmCalls.Load() != 0 {
		t.Fatalf("V2.12 red line: must NEVER fallback to main model, got res=%+v calls=%d", res2, llmCalls.Load())
	}
}

func TestV28_QueryRewriter_SameLanguageSuccessAndAntiDriftGuard(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	extractModel := seedRewriteModel(t, st, "extract-model-1")
	rawModelID, _ := json.Marshal(extractModel.ID)
	_, _ = st.SetSetting(ctx, "extract_model_id", rawModelID)

	var nextReply atomic.Value
	nextReply.Store(`{"subqueries":["用户之前关于 Fairy 项目的部署方案","Fairy 部署方案进展"],"keywords":["Fairy","部署","方案"]}`)

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		return llm.FakeStreamStep{
			Chunks: []string{nextReply.Load().(string)},
			Usage:  llm.TokenUsage{InputTokens: 80, OutputTokens: 25},
		}
	}
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	usageSvc := usage.NewService(st)
	rewriter := NewQueryRewriter(st, router, usageSvc, realtime.NewMemoryStateCache())

	// 1. Valid same-language Chinese rewrite succeeds and bills usage_ledger asynchronously.
	okRes := rewriter.Rewrite(ctx, RewriteInput{
		UserID:      "u1",
		RawUserText: "上次说的 Fairy 那个方案后来怎么样了",
		RecentTurns: []RewriteTurn{
			{Role: "user", Content: "<hot_memories>secret</hot_memories>\n我们在讨论 Fairy 部署方案"},
		},
	})
	if !okRes.Rewritten || len(okRes.Subqueries) != 2 || len(okRes.Keywords) != 3 {
		t.Fatalf("expected successful Chinese rewrite, got %+v", okRes)
	}

	// Poll briefly for async usage_ledger write.
	deadline := time.Now().Add(2 * time.Second)
	var billed bool
	for time.Now().Before(deadline) {
		entries, err := st.ListUsageEntries(ctx, store.UsageQueryFilter{UserID: strPtr("u1")})
		if err == nil {
			for _, e := range entries {
				if e.CallType == store.CallTypeMemoryRewrite {
					billed = true
					break
				}
			}
		}
		if billed {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !billed {
		t.Fatal("expected async usage_ledger entry with CallTypeMemoryRewrite")
	}

	// 2. PM-694 Anti-Drift Guard: Chinese query translated into pure English -> MUST fall back to original Chinese.
	nextReply.Store(`{"subqueries":["user deployment plan progress","Fairy rollout status"],"keywords":["deployment","status"]}`)
	driftLang := rewriter.Rewrite(ctx, RewriteInput{
		UserID:      "u1",
		RawUserText: "上次说的那个部署方案进展怎么样",
	})
	if driftLang.Rewritten || driftLang.SkippedReason != "drift_guard" {
		t.Fatalf("expected cross-language drift to trigger fallback, got %+v", driftLang)
	}
	if driftLang.PrimaryQuery != "上次说的那个部署方案进展怎么样" {
		t.Fatalf("expected fallback primary query to stay original Chinese, got %q", driftLang.PrimaryQuery)
	}

	// 3. PM-694 Anti-Drift Guard: Dropped strict technical anchor (ERR_CONN_RESET / v2.8.1) -> MUST fall back.
	nextReply.Store(`{"subqueries":["上次网络错误排查进展"],"keywords":["网络错误","排查"]}`)
	driftAnchor := rewriter.Rewrite(ctx, RewriteInput{
		UserID:      "u1",
		RawUserText: "上次那个 ERR_CONN_RESET 和 v2.8.1 问题后来怎么样了",
	})
	if driftAnchor.Rewritten || driftAnchor.SkippedReason != "drift_guard" {
		t.Fatalf("expected dropped technical anchor to trigger fallback, got %+v", driftAnchor)
	}
}

func TestV28_QueryRewriter_TimeoutAndCircuitBreaker30mRecovery(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	extractModel := seedRewriteModel(t, st, "extract-cb-1")
	rawModelID, _ := json.Marshal(extractModel.ID)
	_, _ = st.SetSetting(ctx, "extract_model_id", rawModelID)

	pol := store.DefaultMemoryV3Policy()
	pol.QueryRewriteTimeoutMs = 40 // fast deterministic test timeout
	pol.QueryRewriteCBThreshold = 3
	pol.QueryRewriteCBCooldownMins = 30
	rawPol, _ := json.Marshal(pol)
	_, _ = st.SetSetting(ctx, "memory_v3_policy", rawPol)

	var calls atomic.Int32
	var slow atomic.Bool
	slow.Store(true)

	fp := llm.NewFakeProvider()
	fp.Handler = func(callCtx context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		calls.Add(1)
		if slow.Load() {
			select {
			case <-callCtx.Done():
				return llm.FakeStreamStep{Err: callCtx.Err()}
			case <-time.After(300 * time.Millisecond):
			}
		}
		return llm.FakeStreamStep{Chunks: []string{`{"subqueries":["上次那个方案进度"],"keywords":["方案","进度"]}`}}
	}
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	stateCache := realtime.NewMemoryStateCache()

	curTime := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	rewriter := NewQueryRewriter(st, router, nil, stateCache)
	rewriter.SetNowFunc(func() time.Time { return curTime })

	// 3 consecutive timeouts -> opens circuit breaker in StateCache under fairy:mem_rewrite_cb:<model_key>.
	for i := 1; i <= 3; i++ {
		res := rewriter.Rewrite(ctx, RewriteInput{
			UserID:      "u1",
			RawUserText: "上次那个方案进展怎么样",
		})
		if res.Rewritten || (res.SkippedReason != "timeout" && res.SkippedReason != "error") {
			t.Fatalf("attempt %d: expected timeout/error fallback, got %+v", i, res)
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("expected 3 provider calls, got %d", calls.Load())
	}

	// Verify Redis/StateCache key is written with fairy:mem_rewrite_cb: prefix.
	cbKey := RewriteCircuitKey(rewriteModelKey(extractModel))
	if !strings.HasPrefix(cbKey, "fairy:mem_rewrite_cb:") {
		t.Fatalf("expected fairy:mem_rewrite_cb: prefix, got %q", cbKey)
	}
	if rawVal, ok, err := stateCache.GetKV(ctx, cbKey); err != nil || !ok || len(rawVal) == 0 {
		t.Fatalf("expected circuit breaker key %q in StateCache, ok=%v err=%v", cbKey, ok, err)
	}

	// 4th call within 30m cooldown MUST skip at 0ms without invoking LLM!
	res4 := rewriter.Rewrite(ctx, RewriteInput{
		UserID:      "u1",
		RawUserText: "上次那个方案进展怎么样",
	})
	if res4.Rewritten || res4.SkippedReason != "circuit_open" {
		t.Fatalf("expected circuit_open skip, got %+v", res4)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected 0 extra LLM calls while circuit open, got %d", calls.Load())
	}

	// Advance clock by 31m -> half-open probe succeeds and closes breaker!
	curTime = curTime.Add(31 * time.Minute)
	// Also clear expired StateCache key since MemoryStateCache uses real wall clock TTL.
	_ = stateCache.DeleteKV(ctx, cbKey)
	slow.Store(false)

	res5 := rewriter.Rewrite(ctx, RewriteInput{
		UserID:      "u1",
		RawUserText: "上次那个方案进展怎么样",
	})
	if !res5.Rewritten || calls.Load() != 4 {
		t.Fatalf("expected half-open probe to succeed after 30m cooldown, got res=%+v calls=%d", res5, calls.Load())
	}
}

func TestV28_HistoryIntent_AndFaultTolerantEvolutionChain(t *testing.T) {
	if !DetectHistoryRecallIntent("我搬家前以前住在哪？") {
		t.Fatal("expected CN history recall intent = true")
	}
	if !DetectHistoryRecallIntent("Where did I live before I moved last year?") {
		t.Fatal("expected EN history recall intent = true")
	}
	if DetectHistoryRecallIntent("我现在住在上海") {
		t.Fatal("expected present-tense statement to have history recall intent = false")
	}

	// Fault-tolerant rendering even when intermediate version was deleted and SupersededBy is nil.
	t1 := time.Date(2025, 1, 10, 0, 0, 0, 0, time.UTC)
	t2 := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)
	chain := []store.Memory{
		// Deliberately unsorted input to test deterministic valid_from ASC sorting.
		{ID: "v3", Content: "现在住在上海", Status: protocol.MemoryStatusActive, ValidFrom: t3, CreatedAt: t3},
		{ID: "v1", Content: "最初住在北京", Status: protocol.MemoryStatusSuperseded, ValidFrom: t1, ValidUntil: &t2, SupersededBy: nil, CreatedAt: t1},
	}
	block := FormatEvolutionChainBlock(protocol.MemoryScopeGlobal, chain)
	idxV1 := strings.Index(block, "最初住在北京")
	idxV3 := strings.Index(block, "现在住在上海")
	if idxV1 < 0 || idxV3 < 0 || idxV1 > idxV3 {
		t.Fatalf("expected chronological valid_from ASC ordering, got:\n%s", block)
	}
	if !strings.Contains(block, "[Memory Evolution Chain (global)]") || !strings.Contains(block, "2025-01-10 -> 2025-06-01 (superseded)") || !strings.Contains(block, "since 2026-03-15 (current)") {
		t.Fatalf("unexpected evolution chain formatting:\n%s", block)
	}

	dto := BuildEvolutionChainDTO(chain)
	if len(dto) != 2 || dto[0].IsCurrent || !dto[1].IsCurrent || dto[0].ValidUntil == nil || *dto[0].ValidUntil != "2025-06-01" {
		t.Fatalf("unexpected evolution chain DTO: %+v", dto)
	}
}

func TestV28_D4_InferManualMemoryKind_ConservativeWhitelist(t *testing.T) {
	exp := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	if got := InferManualMemoryKind("明天下午三点开会", &exp); got != store.MemoryKindEpisodic {
		t.Fatalf("expected episodic when expires_at != nil, got %q", got)
	}

	proceduralCases := []string{
		"以后回复先给结论再展开",
		"回复风格：简洁直接，不要客套",
		"代码规范：Go 错误必须 wrap",
		"Output format: always use bullet points",
		"Always reply in English",
	}
	for _, c := range proceduralCases {
		if got := InferManualMemoryKind(c, nil); got != store.MemoryKindProcedural {
			t.Fatalf("expected procedural for %q, got %q", c, got)
		}
	}

	semanticCases := []string{
		"我以后去上海工作",
		"以后想去日本旅游",
		"我住在杭州，喜欢喝美式",
		"My favorite editor is Neovim",
	}
	for _, c := range semanticCases {
		if got := InferManualMemoryKind(c, nil); got != store.MemoryKindSemantic {
			t.Fatalf("expected semantic (NOT misclassified as procedural) for %q, got %q", c, got)
		}
	}
}

func TestV28_ProceduralIndependentBudget_AndEvictionPriority(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()

	// Regular hot budget: max 3 count, 500 tokens, 0% soft buffer for deterministic eviction testing.
	rawBudget, _ := json.Marshal(protocol.MemoryBudgetConfig{
		HotMaxTokens:    500,
		HotMaxCount:     3,
		SoftBufferRatio: 0.0,
	})
	_, _ = st.SetSetting(ctx, "memory_budget", rawBudget)

	// Procedural short-slot budget: 2 items / 200 tokens (small for deterministic test).
	pol := store.DefaultMemoryV3Policy()
	pol.ProceduralMaxCount = 2
	pol.ProceduralMaxTokens = 200
	rawPol, _ := json.Marshal(pol)
	_, _ = st.SetSetting(ctx, "memory_v3_policy", rawPol)

	svc := NewService(st, realtime.NewMemoryBus(), nil)
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time {
		now = now.Add(time.Second)
		return now
	}

	// 1. Add 2 procedural rules -> both stay hot in procedural short slot.
	p1, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "以后回复先给结论", Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil || p1.Memory.MemoryKind != store.MemoryKindProcedural {
		t.Fatalf("p1 failed: %+v err=%v", p1, err)
	}
	p2, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "回复风格：极简", Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil || p2.Memory.MemoryKind != store.MemoryKindProcedural {
		t.Fatalf("p2 failed: %+v err=%v", p2, err)
	}

	// 2. Fill regular hot budget (3/3) with profile, semantic, episodic -> procedural rules MUST NOT count or be evicted!
	prof, _ := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "用户是资深后端工程师", MemoryKind: store.MemoryKindProfile, Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	})
	sem, _ := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "公司主栈是 Go 和 PostgreSQL", MemoryKind: store.MemoryKindSemantic, Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	})
	epi, _ := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "本周五需要提交演示文稿", MemoryKind: store.MemoryKindEpisodic, Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	})

	listResp, err := svc.ListMemories(ctx, "u1", protocol.MemoryScopeGlobal, nil, nil)
	if err != nil {
		t.Fatalf("ListMemories: %v", err)
	}
	if listResp.Budget.UsedCount != 3 {
		t.Fatalf("expected regular hot budget count=3 (excluding 2 procedural), got %d", listResp.Budget.UsedCount)
	}

	// Verify ordinary user MemoryDTO leaks ZERO internal V2.8 fields.
	rawDTO, _ := json.Marshal(listResp.Memories[0])
	dtoJSON := string(rawDTO)
	for _, forbidden := range []string{"memory_kind", "access_count", "valid_from", "valid_until", "superseded_by", "fact_group_id", "archived_reason"} {
		if strings.Contains(dtoJSON, forbidden) {
			t.Fatalf("ordinary user MemoryDTO leaked internal V2.8 field %q: %s", forbidden, dtoJSON)
		}
	}

	// 3. Adding a 4th regular memory MUST evict episodic first, then semantic, keeping profile & procedural hot!
	_, err = svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "喜欢使用暗色主题", MemoryKind: store.MemoryKindSemantic, Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("4th regular upsert: %v", err)
	}
	epiAfter, _ := st.GetMemoryByID(ctx, "u1", epi.Memory.ID)
	semAfter, _ := st.GetMemoryByID(ctx, "u1", sem.Memory.ID)
	profAfter, _ := st.GetMemoryByID(ctx, "u1", prof.Memory.ID)
	p1After, _ := st.GetMemoryByID(ctx, "u1", p1.Memory.ID)
	if epiAfter.Tier != protocol.MemoryTierCold || epiAfter.ArchivedReason != store.MemoryArchivedReasonBudgetEvict {
		t.Fatalf("expected episodic to be evicted first to cold/budget_evict, got %+v", epiAfter)
	}
	if semAfter.Tier != protocol.MemoryTierHot || profAfter.Tier != protocol.MemoryTierHot || p1After.Tier != protocol.MemoryTierHot {
		t.Fatalf("expected semantic, profile, and procedural to remain hot")
	}

	// 4. Adding a 3rd procedural rule overflows procedural short slot (max 2) -> p1 demoted to cold/budget_evict (never deleted).
	p3, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "代码规范：禁止全局变量", Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil || p3.Memory.Tier != protocol.MemoryTierHot {
		t.Fatalf("p3 upsert failed: %+v err=%v", p3, err)
	}
	p1Evicted, _ := st.GetMemoryByID(ctx, "u1", p1.Memory.ID)
	if p1Evicted.Tier != protocol.MemoryTierCold || p1Evicted.Status != protocol.MemoryStatusActive || p1Evicted.ArchivedReason != store.MemoryArchivedReasonBudgetEvict {
		t.Fatalf("expected oldest procedural rule p1 evicted to cold/active/budget_evict, got %+v", p1Evicted)
	}
}

func TestV28_D3_Supersede_PrecisionForget_Safeguards_AndRevert(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	emb := llm.NewFakeEmbedder(4)
	emb.SetOverride("北京", []float32{1, 0, 0, 0})
	emb.SetOverride("杭州", []float32{0, 1, 0, 0})
	emb.SetOverride("上海", []float32{0, 0, 1, 0})

	router := llm.NewRouter(st, nil, nil)
	router.SetEmbedder(emb)
	svc := NewService(st, bus, router)

	curTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return curTime }

	// Version 1: Beijing (pinned).
	v1, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "目前住在北京朝阳区", Source: protocol.MemorySourceExplicit, Actor: protocol.MemoryActorUser, IsPinned: true,
	})
	if err != nil {
		t.Fatalf("v1: %v", err)
	}

	// Version 2: Supersede Beijing -> Hangzhou.
	curTime = time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC)
	v2, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "搬家后住在杭州西湖区", Source: protocol.MemorySourceExplicit, Actor: protocol.MemoryActorAssistantTool, TargetMemoryID: &v1.Memory.ID,
	})
	if err != nil {
		t.Fatalf("v2 supersede: %v", err)
	}
	if v2.Memory.FactGroupID != v1.Memory.FactGroupID || !v2.Memory.IsPinned {
		t.Fatalf("expected v2 to share fact_group_id and inherit is_pinned=true, got %+v", v2.Memory)
	}
	v1After, _ := st.GetMemoryByID(ctx, "u1", v1.Memory.ID)
	if v1After.Status != protocol.MemoryStatusSuperseded || v1After.ValidUntil == nil || v1After.SupersededBy == nil || *v1After.SupersededBy != v2.Memory.ID {
		t.Fatalf("expected v1 superseded by v2, got %+v", v1After)
	}

	// Version 3: Supersede Hangzhou -> Shanghai.
	curTime = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	v3, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "现在住在上海徐汇区", Source: protocol.MemorySourceExplicit, Actor: protocol.MemoryActorAssistantTool, TargetMemoryID: &v2.Memory.ID,
	})
	if err != nil {
		t.Fatalf("v3 supersede: %v", err)
	}

	// Mode A (default): only active Shanghai returned.
	modeA, err := svc.SearchMemoriesV28(ctx, SearchV28Input{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Query: "北京", IncludeHistory: false, TopK: 5,
	})
	if err != nil {
		t.Fatalf("Mode A search: %v", err)
	}
	for _, h := range modeA.Hits {
		if h.Memory.ID == v1.Memory.ID {
			t.Fatalf("Mode A must NOT return superseded v1")
		}
	}

	// Mode B (include_history=true): returns superseded Beijing AND full 3-version evolution chain.
	modeB, err := svc.SearchMemoriesV28(ctx, SearchV28Input{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Query: "北京", IncludeHistory: true, TopK: 5,
	})
	if err != nil {
		t.Fatalf("Mode B search: %v", err)
	}
	if len(modeB.Hits) == 0 || len(modeB.EvolutionChains[v1.Memory.FactGroupID]) != 3 {
		t.Fatalf("Mode B expected superseded hit + 3-version chain, got hits=%d chain=%d", len(modeB.Hits), len(modeB.EvolutionChains[v1.Memory.FactGroupID]))
	}

	// Verify memory_search tool with include_history=true returns evolution_chain, and memory_upsert accepts kind="procedural".
	toolProv := NewInternalToolProvider(svc)
	execCtx := agent.ExecutionContext{UserID: "u1", BotID: "bot-1"}
	searchToolRes, err := toolProv.Execute(ctx, execCtx, llm.ToolCall{
		ID:        "tc-1",
		Name:      "memory_search",
		Arguments: json.RawMessage(`{"query":"北京","scope":"global","include_history":true}`),
	})
	if err != nil || !strings.Contains(searchToolRes.Content, "evolution_chain") || !strings.Contains(searchToolRes.Content, "现在住在上海徐汇区") {
		t.Fatalf("memory_search(include_history=true) failed: err=%v content=%s", err, searchToolRes.Content)
	}
	upsertToolRes, err := toolProv.Execute(ctx, execCtx, llm.ToolCall{
		ID:        "tc-2",
		Name:      "memory_upsert",
		Arguments: json.RawMessage(`{"scope":"global","content":"回复不要超过三段","kind":"procedural"}`),
	})
	if err != nil || upsertToolRes.IsError {
		t.Fatalf("memory_upsert(kind=procedural) failed: err=%v res=%+v", err, upsertToolRes)
	}
	var upPayload struct {
		MemoryID string `json:"memory_id"`
	}
	_ = json.Unmarshal([]byte(upsertToolRes.Content), &upPayload)
	toolMem, _ := st.GetMemoryByID(ctx, "u1", upPayload.MemoryID)
	if toolMem.MemoryKind != store.MemoryKindProcedural {
		t.Fatalf("expected memory_upsert kind=procedural, got %q", toolMem.MemoryKind)
	}

	// D3 Safeguard 2: Precision forget intermediate superseded node ("杭州") clears v1.SupersededBy and keeps v1 + v3 timeline intact!
	fgHz, err := svc.ForgetMemories(ctx, ForgetInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Query: "杭州", Actor: protocol.MemoryActorAssistantTool,
	})
	if err != nil {
		t.Fatalf("ForgetMemories 杭州: %v", err)
	}
	if len(fgHz.RemovedMemories) != 1 || fgHz.RemovedMemories[0].ID != v2.Memory.ID {
		t.Fatalf("expected only intermediate v2 (杭州) removed, got %+v", fgHz.RemovedMemories)
	}
	v1PostHz, _ := st.GetMemoryByID(ctx, "u1", v1.Memory.ID)
	v3PostHz, _ := st.GetMemoryByID(ctx, "u1", v3.Memory.ID)
	if v1PostHz.SupersededBy != nil {
		t.Fatalf("D3 Safeguard 2 violated: expected v1.SupersededBy cleared after deleting v2, got %v", *v1PostHz.SupersededBy)
	}
	if v3PostHz.Status != protocol.MemoryStatusActive {
		t.Fatalf("expected active v3 (上海) untouched, got %+v", v3PostHz)
	}
	chainsPostHz, err := st.ListMemoryVersionChainsByFactGroups(ctx, "u1", []string{v1.Memory.FactGroupID}, 5)
	if err != nil || len(chainsPostHz[v1.Memory.FactGroupID]) != 2 {
		t.Fatalf("expected 2 remaining versions (v1, v3) in chain without error, err=%v len=%d", err, len(chainsPostHz[v1.Memory.FactGroupID]))
	}
	rendered := FormatEvolutionChainBlock(protocol.MemoryScopeGlobal, chainsPostHz[v1.Memory.FactGroupID])
	if !strings.Contains(rendered, "北京") || !strings.Contains(rendered, "上海") || strings.Contains(rendered, "杭州") {
		t.Fatalf("unexpected chain after deleting intermediate node:\n%s", rendered)
	}

	// Revert v3 supersede revision -> first test 409 conflict if v3 was edited by user, then test clean revert on a fresh supersede.
	v3Edit, err := svc.UpdateMemory(ctx, "u1", v3.Memory.ID, protocol.UpdateMemoryRequest{
		Content: strPtr("现在住在上海静安区"),
		Version: v3.Memory.Version,
	})
	if err != nil {
		t.Fatalf("UpdateMemory v3: %v", err)
	}
	_, revertConflictErr := svc.RevertRevision(ctx, "u1", v3.Revision.ID)
	var appErr *httpx.AppError
	if !errors.As(revertConflictErr, &appErr) || appErr.HTTPStatus != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when reverting supersede whose new version was edited, got %v", revertConflictErr)
	}

	// Create a clean supersede v3 -> v4, then revert v4 cleanly back to v3!
	curTime = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	v4, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "现在住在深圳南山区", Source: protocol.MemorySourceExplicit, Actor: protocol.MemoryActorAssistantTool, TargetMemoryID: &v3Edit.ID,
	})
	if err != nil {
		t.Fatalf("v4 supersede: %v", err)
	}
	revOut, err := svc.RevertRevision(ctx, "u1", v4.Revision.ID)
	if err != nil {
		t.Fatalf("RevertRevision supersede v4: %v", err)
	}
	if len(revOut.RestoredMemoryIDs) != 1 || revOut.RestoredMemoryIDs[0] != v3.Memory.ID {
		t.Fatalf("expected v3 restored, got %+v", revOut)
	}
	v3Restored, _ := st.GetMemoryByID(ctx, "u1", v3.Memory.ID)
	v4Deleted, _ := st.GetMemoryByID(ctx, "u1", v4.Memory.ID)
	if v3Restored.Status != protocol.MemoryStatusActive || v3Restored.ValidUntil != nil || v3Restored.SupersededBy != nil {
		t.Fatalf("expected v3 fully restored active, got %+v", v3Restored)
	}
	if v4Deleted.Status != protocol.MemoryStatusDeleted {
		t.Fatalf("expected v4 soft-deleted after supersede revert, got %+v", v4Deleted)
	}

	// D3 Safeguard 1: Forgetting active v3 ("上海") MUST NEVER resurrect superseded v1 ("北京")!
	_, err = svc.ForgetMemories(ctx, ForgetInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Query: "上海", Actor: protocol.MemoryActorAssistantTool,
	})
	if err != nil {
		t.Fatalf("ForgetMemories 上海: %v", err)
	}
	v3Forgotten, _ := st.GetMemoryByID(ctx, "u1", v3.Memory.ID)
	v1StillSuperseded, _ := st.GetMemoryByID(ctx, "u1", v1.Memory.ID)
	if v3Forgotten.Status != protocol.MemoryStatusDeleted {
		t.Fatalf("expected v3 deleted, got %+v", v3Forgotten)
	}
	if v1StillSuperseded.Status != protocol.MemoryStatusSuperseded || v1StillSuperseded.ValidUntil == nil {
		t.Fatalf("D3 Safeguard 1 violated: forgetting active v3 resurrected superseded v1: %+v", v1StillSuperseded)
	}

	// CompleteMemory + RevertRevision (complete & cancel).
	tmp, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "本周五去牙科复诊", MemoryKind: store.MemoryKindEpisodic, Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	})
	if err != nil {
		t.Fatalf("upsert episodic: %v", err)
	}
	compOut, err := svc.CompleteMemory(ctx, CompleteInput{
		UserID: "u1", MemoryID: tmp.Memory.ID, Action: store.MemoryActionComplete, Actor: protocol.MemoryActorAsyncWorker,
	})
	if err != nil || compOut.Skipped || compOut.Memory.Tier != protocol.MemoryTierCold || compOut.Memory.Status != protocol.MemoryStatusExpired || compOut.Memory.ArchivedReason != store.MemoryArchivedReasonCompleted {
		t.Fatalf("CompleteMemory failed: err=%v out=%+v", err, compOut)
	}
	if _, err := svc.RevertRevision(ctx, "u1", compOut.Revision.ID); err != nil {
		t.Fatalf("RevertRevision complete: %v", err)
	}
	tmpRestored, _ := st.GetMemoryByID(ctx, "u1", tmp.Memory.ID)
	if tmpRestored.Status != protocol.MemoryStatusActive || tmpRestored.Tier != protocol.MemoryTierHot || tmpRestored.ValidUntil != nil {
		t.Fatalf("expected completed memory restored to hot/active, got %+v", tmpRestored)
	}

	cancelOut, err := svc.CompleteMemory(ctx, CompleteInput{
		UserID: "u1", MemoryID: tmp.Memory.ID, Action: store.MemoryActionCancel, Actor: protocol.MemoryActorAsyncWorker,
	})
	if err != nil || cancelOut.Memory.ArchivedReason != store.MemoryArchivedReasonCanceled {
		t.Fatalf("CompleteMemory(cancel) failed: err=%v out=%+v", err, cancelOut)
	}
	if _, err := svc.RevertRevision(ctx, "u1", cancelOut.Revision.ID); err != nil {
		t.Fatalf("RevertRevision cancel: %v", err)
	}
}

func TestV28_TouchMemoryAccessAsync_NoUpdatedAtOrVersionMutation(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	svc := NewService(st, realtime.NewMemoryBus(), nil)

	t0 := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return t0 }

	up, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "喜欢手冲耶加雪菲咖啡", Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("UpsertMemory: %v", err)
	}
	beforeUpdatedAt := up.Memory.UpdatedAt
	beforeVersion := up.Memory.Version

	t1 := t0.Add(48 * time.Hour)
	svc.nowFn = func() time.Time { return t1 }

	_, err = svc.SearchMemoriesV28(ctx, SearchV28Input{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Tiers: []protocol.MemoryTier{protocol.MemoryTierHot, protocol.MemoryTierCold}, Query: "耶加雪菲咖啡", TopK: 5, TouchAccess: true,
	})
	if err != nil {
		t.Fatalf("SearchMemoriesV28: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var after store.Memory
	for time.Now().Before(deadline) {
		after, _ = st.GetMemoryByID(ctx, "u1", up.Memory.ID)
		if after.AccessCount >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if after.AccessCount != 1 || after.LastAccessedAt == nil {
		t.Fatalf("expected access_count=1 and last_accessed_at set, got count=%d last=%v", after.AccessCount, after.LastAccessedAt)
	}
	if !after.UpdatedAt.Equal(beforeUpdatedAt) || after.Version != beforeVersion {
		t.Fatalf("TouchMemoryAccess MUST NOT mutate updated_at or version: before=(%v,v%d) after=(%v,v%d)", beforeUpdatedAt, beforeVersion, after.UpdatedAt, after.Version)
	}
}

func strPtr(s string) *string { return &s }

func TestV28_ProceduralSnapshot_DeterministicFormat(t *testing.T) {
	t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	g := []store.Memory{
		{ID: "bbbbbbbb-1", FactGroupID: "bbbbbbbb-1", Content: "Rule G2", CreatedAt: t2},
		{ID: "aaaaaaaa-1", FactGroupID: "aaaaaaaa-1", Content: "Rule G1", CreatedAt: t1},
	}
	botID := "bot-1"
	b := []store.Memory{
		{ID: "cccccccc-1", FactGroupID: "cccccccc-1", BotID: &botID, Content: "Rule B1", CreatedAt: t1},
	}
	snap := FormatProceduralSnapshot(g, b, 15, 600)
	want := fmt.Sprintf("[p:aaaaaaaa] (global) Rule G1\n[p:bbbbbbbb] (global) Rule G2\n[p:cccccccc] (bot) Rule B1")
	if snap != want {
		t.Fatalf("unexpected deterministic procedural snapshot:\nwant:\n%s\ngot:\n%s", want, snap)
	}
}

func TestV28_SupersedeExtractedMemory_RespectsHotAndProceduralBudgets(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	svc := NewService(st, realtime.NewMemoryBus(), nil)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return now }

	// 1. Regular hot budget paused (+20% red-light state) -> SupersedeExtractedMemory on regular hot
	//    memory MUST abort transaction, leave old version active & intact, and return SkippedByBudget=true.
	budgetRaw, _ := json.Marshal(protocol.MemoryBudgetConfig{
		HotMaxTokens:    2000,
		HotMaxCount:     1,
		SoftBufferRatio: 0.2,
	})
	_, _ = st.SetSetting(ctx, "memory_budget", budgetRaw)

	// Seed 2 pinned regular memories (occupying hard cap + soft buffer -> red-light pause even after excluding target).
	m1, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u-bud", Scope: protocol.MemoryScopeGlobal, Content: "老常驻事实：住在杭州",
		Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser, IsPinned: true,
	})
	if err != nil {
		t.Fatalf("seed m1: %v", err)
	}
	// Manually seed a second pinned regular hot memory directly in store so excluding m1 still leaves count == 1 == HotMaxCount.
	_, err = st.CreateMemory(ctx, store.Memory{
		ID: "m-pin-blocker", UserID: "u-bud", Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		MemoryKind: store.MemoryKindSemantic, Content: "第二个置顶事实", Source: protocol.MemorySourceManual,
		IsPinned: true, TokenEstimate: 20, Version: 1,
	})
	if err != nil {
		t.Fatalf("seed pinned blocker: %v", err)
	}

	supRes, err := svc.SupersedeExtractedMemory(ctx, ExtractSupersedeInput{
		UserID:         "u-bud",
		Scope:          protocol.MemoryScopeGlobal,
		TargetMemoryID: m1.Memory.ID,
		Content:        "演进事实：搬到上海",
		MemoryKind:     store.MemoryKindSemantic,
		Source:         protocol.MemorySourceAuto,
		Actor:          protocol.MemoryActorAsyncWorker,
	})
	if err != nil {
		t.Fatalf("SupersedeExtractedMemory under red-light pause must not error, got: %v", err)
	}
	if !supRes.SkippedByBudget {
		t.Fatalf("expected SkippedByBudget=true under red-light pause, got %+v", supRes)
	}
	gotM1, _ := st.GetMemoryByID(ctx, "u-bud", m1.Memory.ID)
	if gotM1.Status != protocol.MemoryStatusActive || gotM1.ValidUntil != nil || gotM1.Content != "老常驻事实：住在杭州" {
		t.Fatalf("old memory must remain 100%% active & intact when supersede is budget-blocked, got %+v", gotM1)
	}

	// 2. Procedural short slot full (15 pinned rules) -> evolving a hot semantic memory into procedural
	//    MUST be blocked with SkippedByBudget=true, keeping the original semantic memory intact.
	// Raise regular hot budget so only procedural short-slot cap triggers.
	wideBudget, _ := json.Marshal(protocol.MemoryBudgetConfig{HotMaxTokens: 10000, HotMaxCount: 100, SoftBufferRatio: 0.2})
	_, _ = st.SetSetting(ctx, "memory_budget", wideBudget)

	for i := 1; i <= DefaultProceduralMaxCount; i++ {
		_, err := st.CreateMemory(ctx, store.Memory{
			ID:            fmt.Sprintf("proc-pin-%02d", i),
			UserID:        "u-bud",
			Tier:          protocol.MemoryTierHot,
			Status:        protocol.MemoryStatusActive,
			MemoryKind:    store.MemoryKindProcedural,
			Content:       fmt.Sprintf("固定置顶规则 %d", i),
			Source:        protocol.MemorySourceManual,
			IsPinned:      true,
			TokenEstimate: 10,
			Version:       1,
		})
		if err != nil {
			t.Fatalf("seed pinned procedural %d: %v", i, err)
		}
	}

	semMem, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u-bud", Scope: protocol.MemoryScopeGlobal, Content: "平时喜欢写 Go 代码",
		MemoryKind: store.MemoryKindSemantic, Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	})
	if err != nil {
		t.Fatalf("seed semMem: %v", err)
	}

	reclassRes, err := svc.SupersedeExtractedMemory(ctx, ExtractSupersedeInput{
		UserID:         "u-bud",
		Scope:          protocol.MemoryScopeGlobal,
		TargetMemoryID: semMem.Memory.ID,
		Content:        "以后写代码默认用 Go",
		MemoryKind:     store.MemoryKindProcedural,
		Source:         protocol.MemorySourceAuto,
		Actor:          protocol.MemoryActorAsyncWorker,
	})
	if err != nil {
		t.Fatalf("SupersedeExtractedMemory(semantic->procedural at cap) must not error, got: %v", err)
	}
	if !reclassRes.SkippedByBudget {
		t.Fatalf("expected SkippedByBudget=true when procedural short slot is full, got %+v", reclassRes)
	}
	gotSem, _ := st.GetMemoryByID(ctx, "u-bud", semMem.Memory.ID)
	if gotSem.Status != protocol.MemoryStatusActive || gotSem.ValidUntil != nil || gotSem.MemoryKind != store.MemoryKindSemantic {
		t.Fatalf("original semantic memory must stay intact on procedural cap rejection, got %+v", gotSem)
	}
}

func TestV28_UpdateMemory_BlocksDeletedSupersededCompletedCanceled(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	svc := NewService(st, realtime.NewMemoryBus(), nil)

	// 1. Deleted memory -> 404 Not Found.
	mDel, _ := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u-patch", Scope: protocol.MemoryScopeGlobal, Content: "待删除记忆",
		Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if _, err := svc.DeleteMemory(ctx, "u-patch", mDel.Memory.ID); err != nil {
		t.Fatalf("DeleteMemory: %v", err)
	}

	// 2. Superseded memory -> 409 Conflict.
	mSupOld, _ := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u-patch", Scope: protocol.MemoryScopeGlobal, Content: "旧版本：住在北京",
		Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if _, err := svc.SupersedeExtractedMemory(ctx, ExtractSupersedeInput{
		UserID: "u-patch", Scope: protocol.MemoryScopeGlobal, TargetMemoryID: mSupOld.Memory.ID,
		Content: "新版本：住在上海", Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	}); err != nil {
		t.Fatalf("SupersedeExtractedMemory: %v", err)
	}

	// 3. Completed & Canceled temporary memories -> 409 Conflict.
	mComp, _ := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u-patch", Scope: protocol.MemoryScopeGlobal, Content: "明早交周报",
		MemoryKind: store.MemoryKindEpisodic, Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	})
	if _, err := svc.CompleteOrCancelMemory(ctx, CompleteOrCancelInput{
		UserID: "u-patch", TargetMemoryID: mComp.Memory.ID, Action: store.MemoryActionComplete,
	}); err != nil {
		t.Fatalf("CompleteOrCancelMemory(complete): %v", err)
	}
	mCanc, _ := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u-patch", Scope: protocol.MemoryScopeGlobal, Content: "周六去露营",
		MemoryKind: store.MemoryKindEpisodic, Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	})
	if _, err := svc.CompleteOrCancelMemory(ctx, CompleteOrCancelInput{
		UserID: "u-patch", TargetMemoryID: mCanc.Memory.ID, Action: store.MemoryActionCancel,
	}); err != nil {
		t.Fatalf("CompleteOrCancelMemory(cancel): %v", err)
	}

	evtsBefore, _, _ := st.ListSyncEvents(ctx, "u-patch", 0, 500)
	edited := "试图篡改非现行版本"
	assertStatus := func(label string, memID string, wantStatus int) {
		t.Helper()
		cur, _ := st.GetMemoryByID(ctx, "u-patch", memID)
		_, err := svc.UpdateMemory(ctx, "u-patch", memID, protocol.UpdateMemoryRequest{
			Content: &edited,
			Version: cur.Version,
		})
		var appErr *httpx.AppError
		if !errors.As(err, &appErr) || appErr.HTTPStatus != wantStatus {
			t.Fatalf("%s: expected HTTP %d, got err=%v", label, wantStatus, err)
		}
	}
	assertStatus("deleted", mDel.Memory.ID, http.StatusNotFound)
	assertStatus("superseded", mSupOld.Memory.ID, http.StatusConflict)
	assertStatus("completed", mComp.Memory.ID, http.StatusConflict)
	assertStatus("canceled", mCanc.Memory.ID, http.StatusConflict)

	evtsAfter, _, _ := st.ListSyncEvents(ctx, "u-patch", 0, 500)
	if len(evtsAfter) != len(evtsBefore) {
		t.Fatalf("rejected PATCH must not emit SyncOpUpsert events: before=%d after=%d", len(evtsBefore), len(evtsAfter))
	}
}

func TestV28_RevertCreateRevision_ConflictCheckAndSoftDelete(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	svc := NewService(st, realtime.NewMemoryBus(), nil)

	// 1. Clean create -> RevertRevision soft-deletes via SoftDeleteMemoryVersion (valid_until != nil, is_pinned = false).
	c1, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u-rev", Scope: protocol.MemoryScopeGlobal, Content: "干净新增记忆",
		Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser, IsPinned: true,
	})
	if err != nil {
		t.Fatalf("UpsertMemory c1: %v", err)
	}
	if _, err := svc.RevertRevision(ctx, "u-rev", c1.Revision.ID); err != nil {
		t.Fatalf("RevertRevision clean create: %v", err)
	}
	gotC1, _ := st.GetMemoryByID(ctx, "u-rev", c1.Memory.ID)
	if gotC1.Status != protocol.MemoryStatusDeleted || gotC1.ValidUntil == nil || gotC1.IsPinned {
		t.Fatalf("expected SoftDeleteMemoryVersion fields (deleted, valid_until!=nil, is_pinned=false), got %+v", gotC1)
	}

	// 2. Create then manually edit -> RevertRevision on original create revision MUST fail with 409 Conflict!
	c2, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u-rev", Scope: protocol.MemoryScopeGlobal, Content: "初始内容",
		Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	})
	if err != nil {
		t.Fatalf("UpsertMemory c2: %v", err)
	}
	newContent := "用户手动修改后的内容"
	if _, err := svc.UpdateMemory(ctx, "u-rev", c2.Memory.ID, protocol.UpdateMemoryRequest{
		Content: &newContent,
		Version: c2.Memory.Version,
	}); err != nil {
		t.Fatalf("UpdateMemory c2: %v", err)
	}
	_, err = svc.RevertRevision(ctx, "u-rev", c2.Revision.ID)
	var appErr *httpx.AppError
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when reverting create revision after manual edit, got %v", err)
	}
	gotC2, _ := st.GetMemoryByID(ctx, "u-rev", c2.Memory.ID)
	if gotC2.Status != protocol.MemoryStatusActive || gotC2.Content != newContent {
		t.Fatalf("edited memory must remain active and untouched after conflict, got %+v", gotC2)
	}
}
