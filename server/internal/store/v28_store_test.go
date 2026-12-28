package store

import (
	"context"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestPostgresV28_SQLInvariants(t *testing.T) {
	rawV28, err := os.ReadFile("postgres_v28.go")
	if err != nil {
		t.Fatalf("read postgres_v28.go: %v", err)
	}
	srcV28 := string(rawV28)
	if strings.Contains(srcV28, "_, _ =") {
		t.Fatalf("postgres_v28.go must never swallow Exec/Query errors")
	}

	extractFunc := func(src, sig string) string {
		idx := strings.Index(src, sig)
		if idx < 0 {
			t.Fatalf("%s not found", sig)
		}
		end := strings.Index(src[idx+len(sig):], "\n}\n")
		if end < 0 {
			return src[idx:]
		}
		return src[idx : idx+len(sig)+end+2]
	}

	// Security & mode invariants on SearchMemoriesHybridV28
	baseFn := extractFunc(srcV28, "func buildMemorySearchBaseClauses(")
	for _, needle := range []string{
		`"user_id = $1::uuid"`,
		`"status IN ('active', 'superseded')"`,
		`"valid_until IS NULL"`,
	} {
		if !strings.Contains(baseFn, needle) {
			t.Fatalf("buildMemorySearchBaseClauses missing %q:\n%s", needle, baseFn)
		}
	}

	searchFn := extractFunc(srcV28, "func (s *PostgresStore) SearchMemoriesHybridV28(")
	for _, needle := range []string{
		"search_tsv @@ to_tsquery('simple', NULLIF(",
		"search_tsv IS NULL",
		"ComputeCognitiveMemoryScore(",
		"SortScoredMemories(",
	} {
		if !strings.Contains(searchFn, needle) {
			t.Fatalf("SearchMemoriesHybridV28 missing %q:\n%s", needle, searchFn)
		}
	}

	// TouchMemoryAccess MUST NEVER modify updated_at or version.
	touchFn := extractFunc(srcV28, "func (s *PostgresStore) TouchMemoryAccess(")
	if !strings.Contains(touchFn, "WHERE user_id = $1::uuid") {
		t.Fatalf("TouchMemoryAccess missing user_id isolation:\n%s", touchFn)
	}
	if strings.Contains(touchFn, "updated_at") || strings.Contains(touchFn, "version") {
		t.Fatalf("TouchMemoryAccess MUST NOT touch updated_at or version:\n%s", touchFn)
	}

	// ListMemoryVersionChainsByFactGroups must group by fact_group_id and order chronologically without superseded_by traversal.
	chainFn := extractFunc(srcV28, "func (s *PostgresStore) ListMemoryVersionChainsByFactGroups(")
	for _, needle := range []string{
		"WHERE user_id = $1::uuid",
		"fact_group_id = ANY($2::uuid[])",
		"status IN ('active', 'superseded')",
		"ORDER BY fact_group_id ASC, valid_from ASC, created_at ASC, id ASC",
	} {
		if !strings.Contains(chainFn, needle) {
			t.Fatalf("ListMemoryVersionChainsByFactGroups missing %q:\n%s", needle, chainFn)
		}
	}

	// SoftDeleteMemoryVersion D3 safety: clears incoming superseded_by without resurrecting predecessors.
	delFn := extractFunc(srcV28, "func (s *PostgresStore) SoftDeleteMemoryVersion(")
	for _, needle := range []string{
		"SET status = 'deleted'",
		"valid_until = COALESCE(valid_until, $3)",
		"SET superseded_by = NULL",
		"WHERE user_id = $1::uuid AND superseded_by = $2::uuid",
	} {
		if !strings.Contains(delFn, needle) {
			t.Fatalf("SoftDeleteMemoryVersion missing %q:\n%s", needle, delFn)
		}
	}

	// Backfill batch functions MUST NEVER touch updated_at or version.
	for _, fnName := range []string{
		"func (s *PostgresStore) BackfillMemorySearchTokensBatch(",
		"func (s *PostgresStore) BackfillTopicSegmentSearchTokensBatch(",
		"func (s *PostgresStore) BackfillMessageSearchTokensBatch(",
	} {
		fn := extractFunc(srcV28, fnName)
		if strings.Contains(fn, "updated_at") || strings.Contains(fn, "version") {
			t.Fatalf("%s MUST NOT modify updated_at or version:\n%s", fnName, fn)
		}
		if !strings.Contains(fn, "search_tsv IS NULL") {
			t.Fatalf("%s missing search_tsv IS NULL predicate:\n%s", fnName, fn)
		}
	}
}

func TestCognitiveReranking_MathematicalInvariants(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	// 1. Authority weights: Pinned(1.35) > Manual/Explicit(1.20) > Auto(1.00)
	pinned := Memory{IsPinned: true, Source: protocol.MemorySourceAuto}
	manual := Memory{Source: protocol.MemorySourceManual}
	explicit := Memory{Source: protocol.MemorySourceExplicit}
	autoMem := Memory{Source: protocol.MemorySourceAuto}

	if got := AuthorityWeight(pinned); got != 1.35 {
		t.Fatalf("AuthorityWeight(pinned) = %v, want 1.35", got)
	}
	if got := AuthorityWeight(manual); got != 1.20 {
		t.Fatalf("AuthorityWeight(manual) = %v, want 1.20", got)
	}
	if got := AuthorityWeight(explicit); got != 1.20 {
		t.Fatalf("AuthorityWeight(explicit) = %v, want 1.20", got)
	}
	if got := AuthorityWeight(autoMem); got != 1.00 {
		t.Fatalf("AuthorityWeight(auto) = %v, want 1.00", got)
	}

	// 2. Four-kind recency decay after 365 days
	yearAgo := now.Add(-365 * 24 * time.Hour)
	profDecay := RecencyDecayWeight(Memory{MemoryKind: MemoryKindProfile, ValidFrom: yearAgo, UpdatedAt: yearAgo}, now, false)
	procDecay := RecencyDecayWeight(Memory{MemoryKind: MemoryKindProcedural, ValidFrom: yearAgo, UpdatedAt: yearAgo}, now, false)
	semDecay := RecencyDecayWeight(Memory{MemoryKind: MemoryKindSemantic, ValidFrom: yearAgo, UpdatedAt: yearAgo}, now, false)
	epiDecay := RecencyDecayWeight(Memory{MemoryKind: MemoryKindEpisodic, ValidFrom: yearAgo, UpdatedAt: yearAgo}, now, false)
	histSupDecay := RecencyDecayWeight(Memory{MemoryKind: MemoryKindEpisodic, Status: protocol.MemoryStatusSuperseded, ValidFrom: yearAgo, UpdatedAt: yearAgo}, now, true)

	if profDecay < 0.90 || procDecay < 0.90 {
		t.Fatalf("profile/procedural 365d decay must stay >= 0.90, got profile=%v procedural=%v", profDecay, procDecay)
	}
	if math.Abs(semDecay-0.65) > 1e-6 {
		t.Fatalf("semantic 365d decay should hit floor 0.65, got %v", semDecay)
	}
	if math.Abs(epiDecay-0.45) > 1e-6 {
		t.Fatalf("episodic 365d decay should hit floor 0.45, got %v", epiDecay)
	}
	if math.Abs(histSupDecay-0.70) > 1e-6 {
		t.Fatalf("Mode B superseded 365d decay should hit floor 0.70, got %v", histSupDecay)
	}
	if !(profDecay > semDecay && semDecay > epiDecay) {
		t.Fatalf("expected profile > semantic > episodic decay ordering, got %v, %v, %v", profDecay, semDecay, epiDecay)
	}

	// 3. ACT-R access reinforcement bounds
	if got := AccessFrequencyWeight(0); got != 1.0 {
		t.Fatalf("AccessFrequencyWeight(0) = %v, want 1.0", got)
	}
	w3 := AccessFrequencyWeight(3)
	w10 := AccessFrequencyWeight(10)
	w1000 := AccessFrequencyWeight(1000)
	if !(w3 > 1.0 && w10 > w3 && w10 < 1.30 && w1000 == 1.30) {
		t.Fatalf("unexpected ACT-R weights: w3=%v w10=%v w1000=%v", w3, w10, w1000)
	}
}

func TestV28MemoryExtractHealthRecord_D6StatusDerivation(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 30, 0, 0, time.UTC)

	// Empty state: never succeeded, 0 failures.
	dto := (MemoryExtractHealthRecord{}).ToDTO()
	if dto.Status != protocol.MemoryExtractHealthEmpty || dto.LastErrorSummary != "" {
		t.Fatalf("expected empty status, got %+v", dto)
	}

	// Empty state: 2 transient failures before any success (D6 rule).
	dto2 := (MemoryExtractHealthRecord{
		ConsecutiveFailures: 2,
		LastFailureAt:       &now,
		LastErrorSummary:    "记忆模型触发限流（429），将自动重试",
	}).ToDTO()
	if dto2.Status != protocol.MemoryExtractHealthEmpty || dto2.LastErrorSummary != "" {
		t.Fatalf("expected empty status for <3 failures without prior success, got %+v", dto2)
	}

	// OK state: succeeded once, even with 1 transient failure afterwards.
	dtoOK := (MemoryExtractHealthRecord{
		ConsecutiveFailures: 1,
		LastSuccessAt:       &now,
		LastFailureAt:       &now,
		LastErrorSummary:    "记忆模型请求超时",
	}).ToDTO()
	if dtoOK.Status != protocol.MemoryExtractHealthOK || dtoOK.LastErrorSummary != "" {
		t.Fatalf("expected ok status, got %+v", dtoOK)
	}

	// Degraded state: >= 3 consecutive failures.
	dtoDeg := (MemoryExtractHealthRecord{
		ConsecutiveFailures: 3,
		LastSuccessAt:       &now,
		LastFailureAt:       &now,
		LastErrorSummary:    "记忆模型鉴权失败（403），请检查模型配置或 API Key",
	}).ToDTO()
	if dtoDeg.Status != protocol.MemoryExtractHealthDegraded || dtoDeg.LastErrorSummary == "" {
		t.Fatalf("expected degraded status with sanitized summary, got %+v", dtoDeg)
	}
}

func TestV28Store_HybridSearchZeroEmbeddingAndIsolation(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	now := time.Now().UTC()

	u1 := uuid.NewString()
	u2 := uuid.NewString()
	bot1 := uuid.NewString()

	// Create cold memories for u1 (no embedding configured) + u2 (must remain isolated).
	mAuto, err := st.CreateMemory(ctx, Memory{
		UserID:     u1,
		Tier:       protocol.MemoryTierCold,
		Status:     protocol.MemoryStatusActive,
		Content:    "下周去上海出差住全季酒店，回来记得报销酒店费用",
		Source:     protocol.MemorySourceAuto,
		MemoryKind: MemoryKindSemantic,
	})
	if err != nil {
		t.Fatalf("create mAuto: %v", err)
	}
	mPinned, err := st.CreateMemory(ctx, Memory{
		UserID:     u1,
		Tier:       protocol.MemoryTierCold,
		Status:     protocol.MemoryStatusActive,
		Content:    "出差报销统一走飞书审批单，记得贴全季酒店发票",
		Source:     protocol.MemorySourceManual,
		IsPinned:   true,
		MemoryKind: MemoryKindProcedural,
	})
	if err != nil {
		t.Fatalf("create mPinned: %v", err)
	}
	// Another user's memory with identical content must NEVER leak.
	if _, err := st.CreateMemory(ctx, Memory{
		UserID:  u2,
		Tier:    protocol.MemoryTierCold,
		Status:  protocol.MemoryStatusActive,
		Content: "出差报销全季酒店费用",
		Source:  protocol.MemorySourceManual,
	}); err != nil {
		t.Fatalf("create u2 mem: %v", err)
	}

	// Pure lexical fallback (QueryVec == nil) with swapped Chinese query "出差报销".
	hits, err := st.SearchMemoriesHybridV28(ctx, MemorySearchOptions{
		UserID:         u1,
		Scope:          protocol.MemoryScopeGlobal,
		Tiers:          []protocol.MemoryTier{protocol.MemoryTierCold},
		Query:          "出差报销",
		QueryVec:       nil,
		IncludeHistory: false,
		Now:            now,
		TopK:           5,
	})
	if err != nil {
		t.Fatalf("SearchMemoriesHybridV28: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("expected 2 u1 hits for swapped Chinese query '出差报销', got %d: %+v", len(hits), hits)
	}
	for _, h := range hits {
		if h.Memory.UserID != u1 {
			t.Fatalf("cross-tenant leak detected: got user %s", h.Memory.UserID)
		}
	}
	// Pinned procedural memory should outrank auto semantic memory.
	if hits[0].Memory.ID != mPinned.ID {
		t.Fatalf("expected pinned procedural memory %s to rank #1 over auto %s, got #1=%s", mPinned.ID, mAuto.ID, hits[0].Memory.ID)
	}

	// Verify SearchColdMemoriesHybrid wrapper works identically with zero embedding.
	legacyHits, err := st.SearchColdMemoriesHybrid(ctx, u1, nil, "报销", nil, now, 5)
	if err != nil || len(legacyHits) != 2 {
		t.Fatalf("SearchColdMemoriesHybrid('报销') expected 2 hits, got len=%d err=%v", len(legacyHits), err)
	}

	// Verify topic_segments and messages Chinese hybrid search.
	if _, err := st.CreateBot(ctx, Bot{ID: bot1, UserID: u1, Name: "Fairy"}); err != nil {
		t.Fatalf("create bot1: %v", err)
	}
	if _, err := st.CreateTopicSegment(ctx, TopicSegment{
		UserID:      u1,
		BotID:       bot1,
		StartSeq:    1,
		EndSeq:      4,
		Summary:     "讨论升级 Fairy v2.8.1 以及排查 ERR_CONN_RESET 报错",
		KeyEntities: []string{"Fairy", "ERR_CONN_RESET"},
		Status:      TopicSegmentClosed,
	}); err != nil {
		t.Fatalf("create topic segment: %v", err)
	}
	segHits, err := st.SearchTopicSegmentsHybrid(ctx, u1, bot1, "ERR_CONN_RESET", nil, 5)
	if err != nil || len(segHits) != 1 {
		t.Fatalf("SearchTopicSegmentsHybrid expected 1 hit, got len=%d err=%v", len(segHits), err)
	}

	if _, err := st.CreateMessage(ctx, Message{
		UserID:  u1,
		BotID:   bot1,
		Role:    protocol.MessageRoleUser,
		Content: "周五记得预约牙医复查洗牙",
		Status:  protocol.MessageStatusCompleted,
	}); err != nil {
		t.Fatalf("create message: %v", err)
	}
	msgHits, err := st.SearchMessages(ctx, u1, &bot1, "牙医", 5)
	if err != nil || len(msgHits) != 1 {
		t.Fatalf("SearchMessages('牙医') expected 1 hit, got len=%d err=%v", len(msgHits), err)
	}
}

func TestV28Store_TouchMemoryAccess_PreservesUpdatedAtAndVersion(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u1 := uuid.NewString()
	u2 := uuid.NewString()

	created, err := st.CreateMemory(ctx, Memory{
		UserID:  u1,
		Tier:    protocol.MemoryTierCold,
		Status:  protocol.MemoryStatusActive,
		Content: "喜欢喝燕麦拿铁",
		Source:  protocol.MemorySourceAuto,
	})
	if err != nil {
		t.Fatalf("CreateMemory: %v", err)
	}
	origUpdatedAt := created.UpdatedAt
	origVersion := created.Version

	t1 := origUpdatedAt.Add(10 * time.Minute)
	if err := st.TouchMemoryAccess(ctx, u1, []string{created.ID, created.ID}, t1); err != nil {
		t.Fatalf("TouchMemoryAccess 1: %v", err)
	}
	// Cross-user touch must be a no-op.
	if err := st.TouchMemoryAccess(ctx, u2, []string{created.ID}, t1.Add(time.Minute)); err != nil {
		t.Fatalf("TouchMemoryAccess cross-user: %v", err)
	}

	got, err := st.GetMemoryByID(ctx, u1, created.ID)
	if err != nil {
		t.Fatalf("GetMemoryByID: %v", err)
	}
	if got.AccessCount != 1 {
		t.Fatalf("AccessCount = %d, want 1 (deduped within single call and cross-user ignored)", got.AccessCount)
	}
	if got.LastAccessedAt == nil || !got.LastAccessedAt.Equal(t1) {
		t.Fatalf("LastAccessedAt = %v, want %v", got.LastAccessedAt, t1)
	}
	if !got.UpdatedAt.Equal(origUpdatedAt) {
		t.Fatalf("INVARIANT VIOLATION: TouchMemoryAccess mutated updated_at from %v to %v", origUpdatedAt, got.UpdatedAt)
	}
	if got.Version != origVersion {
		t.Fatalf("INVARIANT VIOLATION: TouchMemoryAccess mutated version from %d to %d", origVersion, got.Version)
	}

	// Optimistic update with original version MUST still succeed (no spurious 409 conflict).
	got.Content = "喜欢喝少冰燕麦拿铁"
	if _, err := st.UpdateMemoryOptimistic(ctx, got, origVersion); err != nil {
		t.Fatalf("UpdateMemoryOptimistic after TouchMemoryAccess failed: %v", err)
	}
}

func TestV28Store_BiTemporalSupersedeAndD3Safeguards(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u1 := uuid.NewString()
	t0 := time.Date(2025, 3, 1, 8, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 1, 10, 8, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 6, 15, 8, 0, 0, 0, time.UTC)

	// V1: Beijing (pinned)
	v1, err := st.CreateMemory(ctx, Memory{
		UserID:     u1,
		Tier:       protocol.MemoryTierHot,
		Status:     protocol.MemoryStatusActive,
		Content:    "目前住在北京市朝阳区",
		Source:     protocol.MemorySourceManual,
		IsPinned:   true,
		MemoryKind: MemoryKindProfile,
		ValidFrom:  t0,
		CreatedAt:  t0,
		UpdatedAt:  t0,
	})
	if err != nil {
		t.Fatalf("create v1: %v", err)
	}

	// Evolve V1 -> V2 (Shanghai)
	res1, err := st.SupersedeMemoryTx(ctx, SupersedeMemoryInput{
		UserID:          u1,
		TargetMemoryID:  v1.ID,
		ExpectedVersion: v1.Version,
		EffectiveAt:     t1,
		NewMemory: Memory{
			Tier:    protocol.MemoryTierHot,
			Content: "刚搬到上海市静安区",
			Source:  protocol.MemorySourceAuto,
		},
	})
	if err != nil {
		t.Fatalf("SupersedeMemoryTx V1->V2: %v", err)
	}
	v2 := res1.NewMemory
	if res1.OldAfter.Status != protocol.MemoryStatusSuperseded ||
		res1.OldAfter.Tier != protocol.MemoryTierCold ||
		res1.OldAfter.IsPinned ||
		res1.OldAfter.ValidUntil == nil ||
		res1.OldAfter.SupersededBy == nil || *res1.OldAfter.SupersededBy != v2.ID ||
		res1.OldAfter.ArchivedReason != MemoryArchivedReasonSuperseded {
		t.Fatalf("unexpected superseded V1 state: %+v", res1.OldAfter)
	}
	if !v2.IsPinned || v2.FactGroupID != v1.FactGroupID || v2.ValidUntil != nil || v2.MemoryKind != MemoryKindProfile {
		t.Fatalf("unexpected evolved V2 state: %+v", v2)
	}

	// Mode A (default): only V2 (Shanghai) is visible.
	modeAList, err := st.ListMemories(ctx, MemoryFilter{
		UserID:   u1,
		Scope:    protocol.MemoryScopeGlobal,
		Statuses: []protocol.MemoryStatus{protocol.MemoryStatusActive},
		Now:      t2,
	})
	if err != nil || len(modeAList) != 1 || modeAList[0].ID != v2.ID {
		t.Fatalf("Mode A ListMemories expected only V2, got %+v err=%v", modeAList, err)
	}
	modeASearch, err := st.SearchMemoriesHybridV28(ctx, MemorySearchOptions{
		UserID:         u1,
		Scope:          protocol.MemoryScopeGlobal,
		Tiers:          []protocol.MemoryTier{protocol.MemoryTierHot, protocol.MemoryTierCold},
		Query:          "北京",
		IncludeHistory: false,
		Now:            t2,
		TopK:           5,
	})
	if err != nil || len(modeASearch) != 0 {
		t.Fatalf("Mode A search for superseded '北京' expected 0 hits, got %d err=%v", len(modeASearch), err)
	}

	// Mode B (history): finds superseded V1 and reconstructs full chain [V1, V2].
	modeBSearch, err := st.SearchMemoriesHybridV28(ctx, MemorySearchOptions{
		UserID:         u1,
		Scope:          protocol.MemoryScopeGlobal,
		Tiers:          []protocol.MemoryTier{protocol.MemoryTierHot, protocol.MemoryTierCold},
		Query:          "北京",
		IncludeHistory: true,
		Now:            t2,
		TopK:           5,
	})
	if err != nil || len(modeBSearch) != 1 || modeBSearch[0].Memory.ID != v1.ID {
		t.Fatalf("Mode B search for '北京' expected V1 hit, got %+v err=%v", modeBSearch, err)
	}

	// Evolve V2 -> V3 (Hangzhou)
	res2, err := st.SupersedeMemoryTx(ctx, SupersedeMemoryInput{
		UserID:          u1,
		TargetMemoryID:  v2.ID,
		ExpectedVersion: v2.Version,
		EffectiveAt:     t2,
		NewMemory: Memory{
			Tier:    protocol.MemoryTierHot,
			Content: "现定居杭州市西湖区",
			Source:  protocol.MemorySourceAuto,
		},
	})
	if err != nil {
		t.Fatalf("SupersedeMemoryTx V2->V3: %v", err)
	}
	v3 := res2.NewMemory

	// D3 Safeguard 2: delete intermediate superseded node V2 -> V1.SupersededBy must be cleared to nil,
	// V1 stays superseded, and ListMemoryVersionChainsByFactGroups cleanly renders [V1, V3].
	if _, err := st.SoftDeleteMemoryVersion(ctx, u1, v2.ID, t2.Add(time.Hour)); err != nil {
		t.Fatalf("SoftDeleteMemoryVersion(v2): %v", err)
	}
	v1AfterDelV2, err := st.GetMemoryByID(ctx, u1, v1.ID)
	if err != nil {
		t.Fatalf("get v1: %v", err)
	}
	if v1AfterDelV2.SupersededBy != nil {
		t.Fatalf("D3 Safeguard 2 failed: V1.SupersededBy should be cleared to nil, got %v", *v1AfterDelV2.SupersededBy)
	}
	if v1AfterDelV2.Status != protocol.MemoryStatusSuperseded || v1AfterDelV2.ValidUntil == nil {
		t.Fatalf("V1 should remain superseded, got %+v", v1AfterDelV2)
	}
	chains, err := st.ListMemoryVersionChainsByFactGroups(ctx, u1, []string{v1.FactGroupID}, 5)
	if err != nil {
		t.Fatalf("ListMemoryVersionChainsByFactGroups: %v", err)
	}
	chain := chains[v1.FactGroupID]
	if len(chain) != 2 || chain[0].ID != v1.ID || chain[1].ID != v3.ID {
		t.Fatalf("expected fault-tolerant chain [V1, V3] after deleting intermediate V2, got %+v", chain)
	}

	// D3 Safeguard 1: delete active V3 -> MUST NOT auto-resurrect older superseded V1!
	if _, err := st.SoftDeleteMemoryVersion(ctx, u1, v3.ID, t2.Add(2*time.Hour)); err != nil {
		t.Fatalf("SoftDeleteMemoryVersion(v3): %v", err)
	}
	v1AfterDelV3, err := st.GetMemoryByID(ctx, u1, v1.ID)
	if err != nil {
		t.Fatalf("get v1 after deleting v3: %v", err)
	}
	if v1AfterDelV3.Status != protocol.MemoryStatusSuperseded || v1AfterDelV3.ValidUntil == nil {
		t.Fatalf("D3 Safeguard 1 VIOLATION: deleting active V3 must NEVER resurrect V1, got %+v", v1AfterDelV3)
	}
	activeAfter, err := st.ListMemories(ctx, MemoryFilter{
		UserID:   u1,
		Scope:    protocol.MemoryScopeGlobal,
		Statuses: []protocol.MemoryStatus{protocol.MemoryStatusActive},
		Now:      t2.Add(3 * time.Hour),
	})
	if err != nil || len(activeAfter) != 0 {
		t.Fatalf("expected 0 active memories after deleting V3, got %+v err=%v", activeAfter, err)
	}
}

func TestV28Store_ListMemoriesKindFiltersAndExpiredSleepCompat(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u1 := uuid.NewString()
	now := time.Now().UTC()
	past := now.Add(-24 * time.Hour)

	proc, _ := st.CreateMemory(ctx, Memory{
		UserID:     u1,
		Tier:       protocol.MemoryTierHot,
		Status:     protocol.MemoryStatusActive,
		Content:    "回复先给结论再分三点",
		MemoryKind: MemoryKindProcedural,
	})
	sem, _ := st.CreateMemory(ctx, Memory{
		UserID:     u1,
		Tier:       protocol.MemoryTierHot,
		Status:     protocol.MemoryStatusActive,
		Content:    "团队使用 Go 语言开发",
		MemoryKind: MemoryKindSemantic,
	})
	exp, _ := st.CreateMemory(ctx, Memory{
		UserID:     u1,
		Tier:       protocol.MemoryTierHot,
		Status:     protocol.MemoryStatusExpired,
		Content:    "昨天下午三点开会",
		ExpiresAt:  &past,
		ValidUntil: &past,
		MemoryKind: MemoryKindEpisodic,
	})
	_, _ = st.CreateMemory(ctx, Memory{
		UserID:     u1,
		Tier:       protocol.MemoryTierCold,
		Status:     protocol.MemoryStatusSuperseded,
		Content:    "旧住址",
		ValidUntil: &past,
		MemoryKind: MemoryKindProfile,
	})

	onlyProc, err := st.ListMemories(ctx, MemoryFilter{
		UserID:      u1,
		Scope:       protocol.MemoryScopeGlobal,
		Statuses:    []protocol.MemoryStatus{protocol.MemoryStatusActive},
		MemoryKinds: []MemoryKind{MemoryKindProcedural},
		Now:         now,
	})
	if err != nil || len(onlyProc) != 1 || onlyProc[0].ID != proc.ID {
		t.Fatalf("expected only procedural memory, got %+v err=%v", onlyProc, err)
	}

	nonProc, err := st.ListMemories(ctx, MemoryFilter{
		UserID:       u1,
		Scope:        protocol.MemoryScopeGlobal,
		Statuses:     []protocol.MemoryStatus{protocol.MemoryStatusActive},
		ExcludeKinds: []MemoryKind{MemoryKindProcedural},
		Now:          now,
	})
	if err != nil || len(nonProc) != 1 || nonProc[0].ID != sem.ID {
		t.Fatalf("expected only non-procedural active memory, got %+v err=%v", nonProc, err)
	}

	// Sleep Layer 1b compatibility: IncludeExpired=true with IncludeHistory=false must return expired rows
	// (even with valid_until set) while excluding superseded rows.
	hotTier := protocol.MemoryTierHot
	sleepCands, err := st.ListMemories(ctx, MemoryFilter{
		UserID:         u1,
		Scope:          protocol.MemoryScopeGlobal,
		Tier:           &hotTier,
		Statuses:       []protocol.MemoryStatus{protocol.MemoryStatusActive, protocol.MemoryStatusExpired},
		IncludeExpired: true,
		IncludeHistory: false,
		Now:            now,
	})
	if err != nil || len(sleepCands) != 3 {
		t.Fatalf("expected 3 sleep candidates (proc+sem+exp), got %d err=%v", len(sleepCands), err)
	}
	foundExp := false
	for _, m := range sleepCands {
		if m.ID == exp.ID {
			foundExp = true
		}
		if m.Status == protocol.MemoryStatusSuperseded {
			t.Fatalf("superseded record leaked into sleep candidates")
		}
	}
	if !foundExp {
		t.Fatalf("expected expired record %s in sleep candidates", exp.ID)
	}
}

func TestV28Store_ProceduralSnapshotAndIdempotentBackfill(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u1 := uuid.NewString()
	u2 := uuid.NewString()
	bot1 := uuid.NewString()

	seg, err := st.CreateTopicSegment(ctx, TopicSegment{
		UserID:  u1,
		BotID:   bot1,
		Summary: "后端架构讨论",
		Status:  TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}
	snap := "[p:12345678] (global) 先给结论再分点"
	if err := st.UpdateTopicSegmentProceduralSnapshot(ctx, u2, seg.ID, "hacked"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for cross-user procedural snapshot update, got %v", err)
	}
	if err := st.UpdateTopicSegmentProceduralSnapshot(ctx, u1, seg.ID, snap); err != nil {
		t.Fatalf("UpdateTopicSegmentProceduralSnapshot: %v", err)
	}
	gotSeg, err := st.GetTopicSegmentByID(ctx, u1, seg.ID)
	if err != nil || gotSeg.ProceduralSnapshot != snap {
		t.Fatalf("expected ProceduralSnapshot=%q, got %q err=%v", snap, gotSeg.ProceduralSnapshot, err)
	}

	// Simulate pre-V2.8 legacy rows with SearchTokens == "" (including punctuation-only content).
	origTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m1, _ := st.CreateMemory(ctx, Memory{UserID: u1, Content: "北京租房合同", CreatedAt: origTime, UpdatedAt: origTime})
	m2, _ := st.CreateMemory(ctx, Memory{UserID: u1, Content: "!!!", CreatedAt: origTime.Add(time.Minute), UpdatedAt: origTime.Add(time.Minute)})
	// Clear SearchTokens directly to simulate legacy unbackfilled rows.
	st.mu.Lock()
	mm1 := st.state.memories[m1.ID]
	mm1.SearchTokens = ""
	st.state.memories[m1.ID] = mm1
	mm2 := st.state.memories[m2.ID]
	mm2.SearchTokens = ""
	st.state.memories[m2.ID] = mm2
	ss := st.state.topicSegments[seg.ID]
	ss.SearchTokens = ""
	st.state.topicSegments[seg.ID] = ss
	st.mu.Unlock()

	msg, _ := st.CreateMessage(ctx, Message{UserID: u1, BotID: bot1, Role: protocol.MessageRoleUser, Content: "报销流程说明", Status: protocol.MessageStatusCompleted, CreatedAt: origTime, UpdatedAt: origTime})
	st.mu.Lock()
	ms := st.state.messages[msg.ID]
	ms.SearchTokens = ""
	st.state.messages[msg.ID] = ms
	st.mu.Unlock()

	// Unbackfilled memory must STILL be findable via zero-gap fallback before backfill runs!
	preHits, err := st.SearchMemoriesHybridV28(ctx, MemorySearchOptions{
		UserID: u1,
		Scope:  protocol.MemoryScopeGlobal,
		Tiers:  []protocol.MemoryTier{protocol.MemoryTierHot},
		Query:  "租房",
		TopK:   5,
	})
	if err != nil || len(preHits) != 1 || preHits[0].Memory.ID != m1.ID {
		t.Fatalf("expected unbackfilled zero-gap fallback hit for '租房', got %+v err=%v", preHits, err)
	}

	// Run batched backfill (limit=1) and confirm convergence + unchanged UpdatedAt/Version.
	n1, err := st.BackfillMemorySearchTokensBatch(ctx, 1, nil)
	if err != nil || n1 != 1 {
		t.Fatalf("BackfillMemorySearchTokensBatch #1 = (%d, %v), want (1, nil)", n1, err)
	}
	n2, err := st.BackfillMemorySearchTokensBatch(ctx, 10, nil)
	if err != nil || n2 != 1 {
		t.Fatalf("BackfillMemorySearchTokensBatch #2 = (%d, %v), want (1, nil)", n2, err)
	}
	n3, err := st.BackfillMemorySearchTokensBatch(ctx, 10, nil)
	if err != nil || n3 != 0 {
		t.Fatalf("BackfillMemorySearchTokensBatch #3 should converge to 0, got (%d, %v)", n3, err)
	}

	gotM1, _ := st.GetMemoryByID(ctx, u1, m1.ID)
	if !gotM1.UpdatedAt.Equal(origTime) || gotM1.Version != m1.Version || !strings.Contains(gotM1.SearchTokens, "租房") {
		t.Fatalf("backfill violated immutability or failed to tokenize: %+v", gotM1)
	}

	segN, err := st.BackfillTopicSegmentSearchTokensBatch(ctx, 10, nil)
	if err != nil || segN != 1 {
		t.Fatalf("BackfillTopicSegmentSearchTokensBatch = (%d, %v), want (1, nil)", segN, err)
	}
	segN2, err := st.BackfillTopicSegmentSearchTokensBatch(ctx, 10, nil)
	if err != nil || segN2 != 0 {
		t.Fatalf("BackfillTopicSegmentSearchTokensBatch converge = (%d, %v), want (0, nil)", segN2, err)
	}

	msgN, err := st.BackfillMessageSearchTokensBatch(ctx, 10, nil)
	if err != nil || msgN != 1 {
		t.Fatalf("BackfillMessageSearchTokensBatch = (%d, %v), want (1, nil)", msgN, err)
	}
	msgN2, err := st.BackfillMessageSearchTokensBatch(ctx, 10, nil)
	if err != nil || msgN2 != 0 {
		t.Fatalf("BackfillMessageSearchTokensBatch converge = (%d, %v), want (0, nil)", msgN2, err)
	}
}
