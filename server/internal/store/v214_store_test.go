package store

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestPostgresV214_SQLInvariants(t *testing.T) {
	rawV214, err := os.ReadFile("postgres_v214.go")
	if err != nil {
		t.Fatalf("read postgres_v214.go: %v", err)
	}
	srcV214 := string(rawV214)
	if strings.Contains(srcV214, "_, _ =") {
		t.Fatalf("postgres_v214.go must never swallow Exec/Query errors")
	}

	extractFunc := func(src, sig string) string {
		idx := strings.Index(src, sig)
		if idx < 0 {
			t.Fatalf("%s not found", sig)
		}
		end := strings.Index(src[idx+len(sig):], "\nfunc (s *PostgresStore)")
		if end < 0 {
			return src[idx:]
		}
		return src[idx : idx+len(sig)+end]
	}

	updPending := extractFunc(srcV214, "func (s *PostgresStore) UpdateTopicSegmentPendingCompaction(")
	for _, needle := range []string{
		"pending_compaction_summary = $6",
		"pending_compacted_through_seq = $5",
		"pending_compaction_created_at = $7",
		"WHERE id = $1::uuid",
		"AND user_id = $2::uuid",
		"AND bot_id = $3::uuid",
		"AND status = 'open'",
		"AND compaction_state = 'normal'",
		"AND compacted_through_seq = $4",
		"AND compacted_through_seq < $5",
		"AND pending_compacted_through_seq < $5",
		"tag.RowsAffected() > 0",
	} {
		if !strings.Contains(updPending, needle) {
			t.Fatalf("UpdateTopicSegmentPendingCompaction missing %q:\n%s", needle, updPending)
		}
	}

	promote := extractFunc(srcV214, "func (s *PostgresStore) PromotePendingCompactionAtomic(")
	for _, needle := range []string{
		"compaction_summary = pending_compaction_summary",
		"compacted_through_seq = pending_compacted_through_seq",
		"compaction_state = $5",
		"compaction_count = compaction_count + 1",
		"pending_compaction_summary = ''",
		"pending_compacted_through_seq = 0",
		"pending_compaction_created_at = NULL",
		"WHERE id = $1::uuid",
		"AND user_id = $2::uuid",
		"AND bot_id = $3::uuid",
		"AND status = 'open'",
		"AND compaction_state = 'normal'",
		"AND pending_compacted_through_seq = $4",
		"AND pending_compacted_through_seq > compacted_through_seq",
		"AND pending_compaction_summary <> ''",
		"RETURNING",
	} {
		if !strings.Contains(promote, needle) {
			t.Fatalf("PromotePendingCompactionAtomic missing %q:\n%s", needle, promote)
		}
	}

	clearPending := extractFunc(srcV214, "func (s *PostgresStore) ClearPendingCompaction(")
	for _, needle := range []string{
		"pending_compaction_summary = ''",
		"pending_compacted_through_seq = 0",
		"pending_compaction_created_at = NULL",
		"WHERE id = $1::uuid",
		"AND user_id = $2::uuid",
		"AND bot_id = $3::uuid",
		"pending_compacted_through_seq >= $4",
	} {
		if !strings.Contains(clearPending, needle) {
			t.Fatalf("ClearPendingCompaction missing %q:\n%s", needle, clearPending)
		}
	}

	rawP2, err := os.ReadFile("postgres_phase2.go")
	if err != nil {
		t.Fatalf("read postgres_phase2.go: %v", err)
	}
	srcP2 := string(rawP2)
	for _, fragment := range []string{
		"pending_compaction_summary",
		"pending_compacted_through_seq",
		"pending_compaction_created_at",
		"system_prompt_version",
		"system_prompt_snapshot",
		"system_prompt_hash",
		"WHEN status = 'closed' OR $19 = 'closed' THEN ''",
		"ELSE pending_compaction_summary",
		"JobKindContextPrecompact",
	} {
		if !strings.Contains(srcP2, fragment) {
			t.Fatalf("postgres_phase2.go missing V2.11/V2.14 fragment %q", fragment)
		}
	}

	rawV27, err := os.ReadFile("postgres_v27.go")
	if err != nil {
		t.Fatalf("read postgres_v27.go: %v", err)
	}
	for _, fragment := range []string{
		"pending_compaction_summary = ''",
		"pending_compacted_through_seq = 0",
		"pending_compaction_created_at = NULL",
	} {
		if !strings.Contains(string(rawV27), fragment) {
			t.Fatalf("postgres_v27.go UpdateTopicSegmentCompaction missing %q", fragment)
		}
	}

	rawV29, err := os.ReadFile("postgres_v29.go")
	if err != nil {
		t.Fatalf("read postgres_v29.go: %v", err)
	}
	for _, fragment := range []string{
		"pending_compaction_summary = ''",
		"pending_compacted_through_seq = 0",
		"pending_compaction_created_at = NULL",
	} {
		if !strings.Contains(string(rawV29), fragment) {
			t.Fatalf("postgres_v29.go SwitchTopicSegmentAtomic missing %q", fragment)
		}
	}
}

func TestV214_MemoryV3PolicyParsingAndDefaults(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	rec, ok, err := st.GetSetting(ctx, "memory_v3_policy")
	if err != nil || !ok {
		t.Fatalf("expected seeded memory_v3_policy: ok=%v err=%v", ok, err)
	}
	seeded := ParseMemoryV3Policy(rec.ValueJSON)
	if !seeded.RecallLightGateEnabled {
		t.Fatalf("expected seeded memory_v3_policy.recall_light_gate_enabled == true")
	}

	// Legacy JSON missing recall_light_gate_enabled MUST default to true.
	legacy := ParseMemoryV3Policy(json.RawMessage(`{"procedural_max_count":12,"query_rewrite_timeout_ms":900}`))
	if !legacy.RecallLightGateEnabled {
		t.Fatalf("expected missing recall_light_gate_enabled to default to true")
	}
	if legacy.ProceduralMaxCount != 12 || legacy.QueryRewriteTimeoutMs != 900 {
		t.Fatalf("expected other fields parsed cleanly: %+v", legacy)
	}

	// Explicit false MUST disable the light gate while preserving other defaults.
	disabled := ParseMemoryV3Policy(json.RawMessage(`{"recall_light_gate_enabled":false}`))
	if disabled.RecallLightGateEnabled {
		t.Fatalf("expected explicit recall_light_gate_enabled=false to be honored")
	}
	if disabled.ProceduralMaxCount != DefaultMemoryV3Policy().ProceduralMaxCount {
		t.Fatalf("expected default procedural_max_count preserved, got %d", disabled.ProceduralMaxCount)
	}
}

func TestV214_PendingCompactionLifecycleAndMultiTenantCAS(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	userA := uuid.NewString()
	userB := uuid.NewString()
	botA, err := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: userA, Name: "Fairy A"})
	if err != nil {
		t.Fatalf("CreateBot A: %v", err)
	}
	botOther, err := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: userA, Name: "Fairy Other"})
	if err != nil {
		t.Fatalf("CreateBot Other: %v", err)
	}
	seg, err := st.CreateTopicSegment(ctx, TopicSegment{
		ID:       uuid.NewString(),
		UserID:   userA,
		BotID:    botA.ID,
		StartSeq: 1,
		EndSeq:   20,
		Status:   TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	// 1. UpdateTopicSegmentPendingCompaction rejects empty summary, non-positive seq, wrong user, wrong bot, wrong expectedCompactedThroughSeq.
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 0, 10, "   ", t0); err != nil || ok {
		t.Fatalf("expected blank summary rejected: ok=%v err=%v", ok, err)
	}
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 0, 0, "valid", t0); err != nil || ok {
		t.Fatalf("expected zero seq rejected: ok=%v err=%v", ok, err)
	}
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 5, 10, "valid", t0); err != nil || ok {
		t.Fatalf("expected mismatched expectedCompactedThroughSeq rejected: ok=%v err=%v", ok, err)
	}
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userB, botA.ID, seg.ID, 0, 10, "valid", t0); err != nil || ok {
		t.Fatalf("expected cross-user write rejected: ok=%v err=%v", ok, err)
	}
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botOther.ID, seg.ID, 0, 10, "valid", t0); err != nil || ok {
		t.Fatalf("expected cross-bot write rejected: ok=%v err=%v", ok, err)
	}

	// 2. Valid pending write succeeds without touching hot compaction_summary / compacted_through_seq.
	ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 0, 10, "pending summary v1", t0)
	if err != nil || !ok {
		t.Fatalf("UpdateTopicSegmentPendingCompaction v1: ok=%v err=%v", ok, err)
	}
	got, _ := st.GetTopicSegmentByID(ctx, userA, seg.ID)
	if got.CompactionSummary != "" || got.CompactedThroughSeq != 0 {
		t.Fatalf("pending write polluted hot columns: %+v", got)
	}
	if got.PendingCompactionSummary != "pending summary v1" || got.PendingCompactedThroughSeq != 10 || got.PendingCompactionCreatedAt == nil {
		t.Fatalf("unexpected pending state: %+v", got)
	}

	// 3. Monotonic CAS rejects equal or older throughSeq, accepts strictly newer throughSeq.
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 0, 10, "stale", t0.Add(time.Minute)); err != nil || ok {
		t.Fatalf("expected equal throughSeq rejected: ok=%v err=%v", ok, err)
	}
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 0, 8, "older", t0.Add(time.Minute)); err != nil || ok {
		t.Fatalf("expected older throughSeq rejected: ok=%v err=%v", ok, err)
	}
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 0, 14, "pending summary v2", t0.Add(2*time.Minute)); err != nil || !ok {
		t.Fatalf("expected newer throughSeq accepted: ok=%v err=%v", ok, err)
	}

	// 4. UpdateTopicSegment while still open preserves pending_* fields.
	got, _ = st.GetTopicSegmentByID(ctx, userA, seg.ID)
	got.EndSeq = 22
	got.PendingCompactionSummary = "" // simulate stale caller struct without pending populated
	got.PendingCompactedThroughSeq = 0
	if _, err := st.UpdateTopicSegment(ctx, got); err != nil {
		t.Fatalf("UpdateTopicSegment open: %v", err)
	}
	got, _ = st.GetTopicSegmentByID(ctx, userA, seg.ID)
	if got.PendingCompactionSummary != "pending summary v2" || got.PendingCompactedThroughSeq != 14 {
		t.Fatalf("UpdateTopicSegment(open) unexpectedly wiped pending_*: %+v", got)
	}

	// 5. ClearPendingCompaction with minAffectedSeq > pending_compacted_through_seq is a no-op;
	// with minAffectedSeq <= pending_compacted_through_seq clears pending_*.
	if err := st.ClearPendingCompaction(ctx, userB, botA.ID, seg.ID, 1); err != nil {
		t.Fatalf("ClearPendingCompaction wrong tenant: %v", err)
	}
	got, _ = st.GetTopicSegmentByID(ctx, userA, seg.ID)
	if got.PendingCompactedThroughSeq != 14 {
		t.Fatalf("wrong tenant cleared pending_*: %+v", got)
	}
	if err := st.ClearPendingCompaction(ctx, userA, botA.ID, seg.ID, 15); err != nil {
		t.Fatalf("ClearPendingCompaction non-overlapping: %v", err)
	}
	got, _ = st.GetTopicSegmentByID(ctx, userA, seg.ID)
	if got.PendingCompactedThroughSeq != 14 {
		t.Fatalf("non-overlapping ClearPendingCompaction(15) should preserve seq 14: %+v", got)
	}
	if err := st.ClearPendingCompaction(ctx, userA, botA.ID, seg.ID, 14); err != nil {
		t.Fatalf("ClearPendingCompaction overlapping: %v", err)
	}
	got, _ = st.GetTopicSegmentByID(ctx, userA, seg.ID)
	if got.PendingCompactionSummary != "" || got.PendingCompactedThroughSeq != 0 || got.PendingCompactionCreatedAt != nil {
		t.Fatalf("overlapping ClearPendingCompaction(14) failed to clear: %+v", got)
	}

	// 6. Re-populate and test PromotePendingCompactionAtomic CAS + multi-tenant isolation.
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 0, 16, "ready to promote", t0.Add(3*time.Minute)); err != nil || !ok {
		t.Fatalf("re-populate pending: ok=%v err=%v", ok, err)
	}
	if _, promoted, err := st.PromotePendingCompactionAtomic(ctx, userB, botA.ID, seg.ID, 16, CompactionStateVerify); err != nil || promoted {
		t.Fatalf("cross-tenant promote must fail: promoted=%v err=%v", promoted, err)
	}
	if _, promoted, err := st.PromotePendingCompactionAtomic(ctx, userA, botA.ID, seg.ID, 14, CompactionStateVerify); err != nil || promoted {
		t.Fatalf("mismatched expectedPendingSeq promote must fail: promoted=%v err=%v", promoted, err)
	}
	promotedSeg, promoted, err := st.PromotePendingCompactionAtomic(ctx, userA, botA.ID, seg.ID, 16, CompactionStateVerify)
	if err != nil || !promoted {
		t.Fatalf("PromotePendingCompactionAtomic: promoted=%v err=%v", promoted, err)
	}
	if promotedSeg.CompactionSummary != "ready to promote" || promotedSeg.CompactedThroughSeq != 16 || promotedSeg.CompactionState != CompactionStateVerify || promotedSeg.CompactionCount != 1 {
		t.Fatalf("unexpected promoted hot fields: %+v", promotedSeg)
	}
	if promotedSeg.PendingCompactionSummary != "" || promotedSeg.PendingCompactedThroughSeq != 0 || promotedSeg.PendingCompactionCreatedAt != nil {
		t.Fatalf("promote failed to clear pending fields: %+v", promotedSeg)
	}
	// Second promote on same seq must be rejected by CAS.
	if _, promotedAgain, err := st.PromotePendingCompactionAtomic(ctx, userA, botA.ID, seg.ID, 16, CompactionStateVerify); err != nil || promotedAgain {
		t.Fatalf("duplicate promote must fail: promoted=%v err=%v", promotedAgain, err)
	}
	// While compaction_state == 'verify', pending write must be rejected.
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 16, 18, "during verify", t0.Add(4*time.Minute)); err != nil || ok {
		t.Fatalf("pending write during compaction_state=verify must fail: ok=%v err=%v", ok, err)
	}
	// Reset compaction_state -> normal so further tests proceed.
	if err := st.UpdateTopicSegmentPromptTelemetry(ctx, userA, seg.ID, 1000, 1000, false, CompactionStateNormal); err != nil {
		t.Fatalf("UpdateTopicSegmentPromptTelemetry: %v", err)
	}
	// Stale pending write <= compacted_through_seq (16) must be rejected.
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 16, 16, "stale after promote", t0.Add(4*time.Minute)); err != nil || ok {
		t.Fatalf("pending write <= compacted_through_seq must fail: ok=%v err=%v", ok, err)
	}

	// 7. UpdateTopicSegmentCompaction clears pending_*.
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 16, 18, "pending before sync", t0.Add(5*time.Minute)); err != nil || !ok {
		t.Fatalf("pending before sync: ok=%v err=%v", ok, err)
	}
	if _, err := st.UpdateTopicSegmentCompaction(ctx, userA, seg.ID, TopicSegmentCompactionPatch{
		CompactionSummary:   "sync summary",
		CompactedThroughSeq: 19,
		CompactionState:     CompactionStateNormal,
	}); err != nil {
		t.Fatalf("UpdateTopicSegmentCompaction: %v", err)
	}
	got, _ = st.GetTopicSegmentByID(ctx, userA, seg.ID)
	if got.PendingCompactionSummary != "" || got.PendingCompactedThroughSeq != 0 {
		t.Fatalf("UpdateTopicSegmentCompaction must clear pending_*: %+v", got)
	}

	// 8. SwitchTopicSegmentAtomic clears old segment's pending_*.
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 19, 21, "pending before switch", t0.Add(6*time.Minute)); err != nil || !ok {
		t.Fatalf("pending before switch: ok=%v err=%v", ok, err)
	}
	closedOld, newSeg, switched, err := st.SwitchTopicSegmentAtomic(ctx, SwitchTopicSegmentInput{
		UserID:            userA,
		BotID:             botA.ID,
		ExpectedOpenSegID: seg.ID,
		ClosedEndSeq:      22,
		NewSegmentID:      uuid.NewString(),
		NewStartSeq:       23,
		Now:               t0.Add(7 * time.Minute),
	})
	if err != nil || !switched || closedOld == nil {
		t.Fatalf("SwitchTopicSegmentAtomic: switched=%v err=%v", switched, err)
	}
	closedOldRow, _ := st.GetTopicSegmentByID(ctx, userA, seg.ID)
	if closedOldRow.Status != TopicSegmentClosed || closedOldRow.PendingCompactionSummary != "" || closedOldRow.PendingCompactedThroughSeq != 0 {
		t.Fatalf("SwitchTopicSegmentAtomic must close and clear pending_*: %+v", closedOldRow)
	}
	// Closed segment rejects subsequent pending writes.
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, seg.ID, 19, 25, "late write", t0.Add(8*time.Minute)); err != nil || ok {
		t.Fatalf("closed segment must reject pending write: ok=%v err=%v", ok, err)
	}

	// 9. EnqueueJob defaults MaxAttempts=2 for JobKindContextPrecompact and deduplicates by dedupe_key.
	j1, err := st.EnqueueJob(ctx, BGJob{
		Kind:      JobKindContextPrecompact,
		DedupeKey: "context_precompact:" + newSeg.ID,
		Payload:   json.RawMessage(`{"segment_id":"` + newSeg.ID + `"}`),
		RunAfter:  t0,
	})
	if err != nil {
		t.Fatalf("EnqueueJob context_precompact: %v", err)
	}
	if j1.MaxAttempts != 2 {
		t.Fatalf("expected JobKindContextPrecompact MaxAttempts=2, got %d", j1.MaxAttempts)
	}
	j2, err := st.EnqueueJob(ctx, BGJob{
		Kind:      JobKindContextPrecompact,
		DedupeKey: "context_precompact:" + newSeg.ID,
		Payload:   json.RawMessage(`{"segment_id":"` + newSeg.ID + `"}`),
		RunAfter:  t0.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("EnqueueJob dedupe: %v", err)
	}
	if j2.ID != j1.ID {
		t.Fatalf("expected deduplicated job ID %s, got %s", j1.ID, j2.ID)
	}

	// 10. UpdateTopicSegment closing an open segment clears its pending_*.
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA, botA.ID, newSeg.ID, 0, 24, "pending before close", t0.Add(9*time.Minute)); err != nil || !ok {
		t.Fatalf("pending on newSeg: ok=%v err=%v", ok, err)
	}
	closedNew, _ := st.GetTopicSegmentByID(ctx, userA, newSeg.ID)
	closedNew.Status = TopicSegmentClosed
	if _, err := st.UpdateTopicSegment(ctx, closedNew); err != nil {
		t.Fatalf("UpdateTopicSegment close: %v", err)
	}
	closedNew, _ = st.GetTopicSegmentByID(ctx, userA, newSeg.ID)
	if closedNew.PendingCompactionSummary != "" || closedNew.PendingCompactedThroughSeq != 0 {
		t.Fatalf("UpdateTopicSegment(closed) must clear pending_*: %+v", closedNew)
	}
}

func TestV214_PendingCompactionConcurrencyRace(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	userID := uuid.NewString()
	bot, _ := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: userID, Name: "Race Bot"})
	seg, _ := st.CreateTopicSegment(ctx, TopicSegment{
		ID:       uuid.NewString(),
		UserID:   userID,
		BotID:    bot.ID,
		StartSeq: 1,
		EndSeq:   100,
		Status:   TopicSegmentOpen,
	})

	var wg sync.WaitGroup
	for i := 1; i <= 24; i++ {
		seq := int64(i * 2)
		wg.Add(1)
		go func(s int64) {
			defer wg.Done()
			_, _ = st.UpdateTopicSegmentPendingCompaction(ctx, userID, bot.ID, seg.ID, 0, s, "summary", time.Now().UTC())
			_, _, _ = st.PromotePendingCompactionAtomic(ctx, userID, bot.ID, seg.ID, s, CompactionStateVerify)
			if s%6 == 0 {
				_ = st.ClearPendingCompaction(ctx, userID, bot.ID, seg.ID, s)
			}
		}(seq)
	}
	wg.Wait()

	finalSeg, err := st.GetTopicSegmentByID(ctx, userID, seg.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if finalSeg.PendingCompactedThroughSeq > 0 && finalSeg.PendingCompactedThroughSeq <= finalSeg.CompactedThroughSeq {
		t.Fatalf("invariant violated: pending_seq=%d <= compacted_seq=%d", finalSeg.PendingCompactedThroughSeq, finalSeg.CompactedThroughSeq)
	}
	_ = protocol.MessageRoleUser
}

func TestV214_V211TopicSegmentSixColumnsCoexistence(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	userID := uuid.NewString()
	bot, err := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: userID, Name: "Coexist Bot"})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	createdAt := t0
	seg, err := st.CreateTopicSegment(ctx, TopicSegment{
		ID:                         uuid.NewString(),
		UserID:                     userID,
		BotID:                      bot.ID,
		StartSeq:                   1,
		EndSeq:                     20,
		Status:                     TopicSegmentOpen,
		SystemPromptVersion:        3,
		SystemPromptSnapshot:       "Pinned V2.11 Prompt v3",
		SystemPromptHash:           "deadbeef01234567",
		PendingCompactionSummary:   "initial pending",
		PendingCompactedThroughSeq: 8,
		PendingCompactionCreatedAt: &createdAt,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}
	if seg.SystemPromptVersion != 3 || seg.SystemPromptSnapshot != "Pinned V2.11 Prompt v3" || seg.SystemPromptHash != "deadbeef01234567" ||
		seg.PendingCompactionSummary != "initial pending" || seg.PendingCompactedThroughSeq != 8 || seg.PendingCompactionCreatedAt == nil {
		t.Fatalf("CreateTopicSegment failed to preserve all 3+3 V2.11/V2.14 columns: %+v", seg)
	}

	// UpdateTopicSegmentPendingCompaction MUST preserve V2.11 SystemPrompt* columns.
	ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userID, bot.ID, seg.ID, 0, 12, "pending v2", t0.Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("UpdateTopicSegmentPendingCompaction: ok=%v err=%v", ok, err)
	}
	got, _ := st.GetTopicSegmentByID(ctx, userID, seg.ID)
	if got.SystemPromptVersion != 3 || got.SystemPromptSnapshot != "Pinned V2.11 Prompt v3" || got.SystemPromptHash != "deadbeef01234567" {
		t.Fatalf("UpdateTopicSegmentPendingCompaction clobbered V2.11 system_prompt_*: %+v", got)
	}

	// UpdateTopicSegmentSystemPrompt MUST preserve V2.14 PendingCompaction* columns.
	if err := st.UpdateTopicSegmentSystemPrompt(ctx, userID, seg.ID, 4, "Pinned V2.11 Prompt v4", "cafebabe89abcdef"); err != nil {
		t.Fatalf("UpdateTopicSegmentSystemPrompt: %v", err)
	}
	got, _ = st.GetTopicSegmentByID(ctx, userID, seg.ID)
	if got.PendingCompactionSummary != "pending v2" || got.PendingCompactedThroughSeq != 12 || got.SystemPromptVersion != 4 {
		t.Fatalf("UpdateTopicSegmentSystemPrompt clobbered V2.14 pending_*: %+v", got)
	}

	// Stale UpdateTopicSegment(open) omitting both 3+3 groups MUST preserve all 6 columns.
	staleOpen := got
	staleOpen.EndSeq = 24
	staleOpen.SystemPromptVersion = 0
	staleOpen.SystemPromptSnapshot = ""
	staleOpen.SystemPromptHash = ""
	staleOpen.PendingCompactionSummary = ""
	staleOpen.PendingCompactedThroughSeq = 0
	staleOpen.PendingCompactionCreatedAt = nil
	if _, err := st.UpdateTopicSegment(ctx, staleOpen); err != nil {
		t.Fatalf("UpdateTopicSegment(open): %v", err)
	}
	got, _ = st.GetTopicSegmentByID(ctx, userID, seg.ID)
	if got.SystemPromptVersion != 4 || got.SystemPromptSnapshot != "Pinned V2.11 Prompt v4" || got.SystemPromptHash != "cafebabe89abcdef" ||
		got.PendingCompactionSummary != "pending v2" || got.PendingCompactedThroughSeq != 12 {
		t.Fatalf("UpdateTopicSegment(open) failed to preserve 3+3 columns: %+v", got)
	}

	// PromotePendingCompactionAtomic MUST promote pending_* while preserving V2.11 system_prompt_*.
	promoted, ok, err := st.PromotePendingCompactionAtomic(ctx, userID, bot.ID, seg.ID, 12, CompactionStateVerify)
	if err != nil || !ok {
		t.Fatalf("PromotePendingCompactionAtomic: ok=%v err=%v", ok, err)
	}
	if promoted.CompactionSummary != "pending v2" || promoted.CompactedThroughSeq != 12 || promoted.PendingCompactedThroughSeq != 0 ||
		promoted.SystemPromptVersion != 4 || promoted.SystemPromptSnapshot != "Pinned V2.11 Prompt v4" || promoted.SystemPromptHash != "cafebabe89abcdef" {
		t.Fatalf("PromotePendingCompactionAtomic broke 3+3 coexistence: %+v", promoted)
	}

	// Reset compaction_state -> normal, re-populate pending_*, then close segment:
	// closing MUST clear pending_* while preserving V2.11 system_prompt_*.
	_ = st.UpdateTopicSegmentPromptTelemetry(ctx, userID, seg.ID, 1000, 1000, false, CompactionStateNormal)
	_, _ = st.UpdateTopicSegmentPendingCompaction(ctx, userID, bot.ID, seg.ID, 12, 18, "pending before close", t0.Add(2*time.Minute))
	closing, _ := st.GetTopicSegmentByID(ctx, userID, seg.ID)
	closing.Status = TopicSegmentClosed
	closed, err := st.UpdateTopicSegment(ctx, closing)
	if err != nil {
		t.Fatalf("UpdateTopicSegment(closed): %v", err)
	}
	if closed.PendingCompactionSummary != "" || closed.PendingCompactedThroughSeq != 0 || closed.PendingCompactionCreatedAt != nil {
		t.Fatalf("UpdateTopicSegment(closed) must clear pending_*: %+v", closed)
	}
	if closed.SystemPromptVersion != 4 || closed.SystemPromptSnapshot != "Pinned V2.11 Prompt v4" || closed.SystemPromptHash != "cafebabe89abcdef" {
		t.Fatalf("UpdateTopicSegment(closed) must preserve V2.11 system_prompt_*: %+v", closed)
	}
}

func TestV214_R1_FilterOwnedIDs_SQLInvariantsAndMemoryIsolation(t *testing.T) {
	// 1. SQL invariants on postgres_v214.go & migration 0021 Part 1 (P1-1, P2-3).
	rawV214, err := os.ReadFile("postgres_v214.go")
	if err != nil {
		t.Fatalf("read postgres_v214.go: %v", err)
	}
	srcV214 := string(rawV214)
	for _, needle := range []string{
		"func (s *PostgresStore) FilterOwnedMessageIDs(",
		"AND bot_id = $2::uuid",
		"AND id = ANY($3::uuid[])",
		"AND status NOT IN ('superseded', 'failed')",
		"AND NOT (is_carrier AND btrim(content) = '')",
		"func (s *PostgresStore) FilterOwnedAttachmentIDs(",
		"FROM attachments",
	} {
		if !strings.Contains(srcV214, needle) {
			t.Fatalf("postgres_v214.go missing required ownership filter invariant %q", needle)
		}
	}

	rawMig, err := os.ReadFile("../../migrations/0021_v214_context_polishing.sql")
	if err != nil {
		t.Fatalf("read 0021 migration: %v", err)
	}
	migPart1 := string(rawMig)
	if idx := strings.Index(migPart1, "-- Part 2:"); idx > 0 {
		migPart1 = migPart1[:idx]
	}
	for _, needle := range []string{"JOIN pg_class t ON t.oid = c.conrelid", "AND t.relname = 'topic_segments'"} {
		if !strings.Contains(migPart1, needle) {
			t.Fatalf("0021 migration Part 1 missing %q:\n%s", needle, migPart1)
		}
	}

	// 2. MemoryStore behavior parity for FilterOwnedMessageIDs & FilterOwnedAttachmentIDs.
	ctx := context.Background()
	st := NewMemoryStore()
	userA, userB := uuid.NewString(), uuid.NewString()
	botA1, _ := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: userA, Name: "A1"})
	botA2, _ := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: userA, Name: "A2"})
	botB1, _ := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: userB, Name: "B1"})

	mOwn, _ := st.CreateMessage(ctx, Message{ID: uuid.NewString(), UserID: userA, BotID: botA1.ID, Role: protocol.MessageRoleUser, Content: "hello", Status: protocol.MessageStatusCompleted})
	mSup, _ := st.CreateMessage(ctx, Message{ID: uuid.NewString(), UserID: userA, BotID: botA1.ID, Role: protocol.MessageRoleAssistant, Content: "old", Status: protocol.MessageStatusSuperseded})
	mFail, _ := st.CreateMessage(ctx, Message{ID: uuid.NewString(), UserID: userA, BotID: botA1.ID, Role: protocol.MessageRoleAssistant, Content: "err", Status: protocol.MessageStatusFailed})
	mHollowCarrier, _ := st.CreateMessage(ctx, Message{ID: uuid.NewString(), UserID: userA, BotID: botA1.ID, Role: protocol.MessageRoleAssistant, Content: "  ", IsCarrier: true, Status: protocol.MessageStatusCompleted})
	mOtherBot, _ := st.CreateMessage(ctx, Message{ID: uuid.NewString(), UserID: userA, BotID: botA2.ID, Role: protocol.MessageRoleUser, Content: "bot2", Status: protocol.MessageStatusCompleted})
	mOtherUser, _ := st.CreateMessage(ctx, Message{ID: uuid.NewString(), UserID: userB, BotID: botB1.ID, Role: protocol.MessageRoleUser, Content: "userB", Status: protocol.MessageStatusCompleted})

	gotMsgs, err := st.FilterOwnedMessageIDs(ctx, userA, botA1.ID, []string{
		strings.ToUpper(mOwn.ID), mSup.ID, mFail.ID, mHollowCarrier.ID, mOtherBot.ID, mOtherUser.ID, "nonexistent",
	})
	if err != nil {
		t.Fatalf("FilterOwnedMessageIDs: %v", err)
	}
	if len(gotMsgs) != 1 {
		t.Fatalf("expected 1 owned active message, got %+v", gotMsgs)
	}
	if _, ok := gotMsgs[mOwn.ID]; !ok {
		t.Fatalf("expected mOwn.ID=%q in gotMsgs, got %+v", mOwn.ID, gotMsgs)
	}

	attOwn, _ := st.CreateAttachment(ctx, Attachment{ID: uuid.NewString(), UserID: userA, BotID: botA1.ID, Filename: "a.pdf", Kind: protocol.AttachmentKindDocument})
	attOtherBot, _ := st.CreateAttachment(ctx, Attachment{ID: uuid.NewString(), UserID: userA, BotID: botA2.ID, Filename: "b.pdf", Kind: protocol.AttachmentKindDocument})
	attOtherUser, _ := st.CreateAttachment(ctx, Attachment{ID: uuid.NewString(), UserID: userB, BotID: botB1.ID, Filename: "c.pdf", Kind: protocol.AttachmentKindDocument})

	gotAtts, err := st.FilterOwnedAttachmentIDs(ctx, userA, botA1.ID, []string{
		strings.ToUpper(attOwn.ID), attOtherBot.ID, attOtherUser.ID, "nonexistent",
	})
	if err != nil {
		t.Fatalf("FilterOwnedAttachmentIDs: %v", err)
	}
	if len(gotAtts) != 1 {
		t.Fatalf("expected 1 owned attachment, got %+v", gotAtts)
	}
	if _, ok := gotAtts[attOwn.ID]; !ok {
		t.Fatalf("expected attOwn.ID=%q in gotAtts, got %+v", attOwn.ID, gotAtts)
	}
}

func TestV214_R1_ParseMemoryV3Policy_EdgeCases(t *testing.T) {
	def := DefaultMemoryV3Policy()
	tests := []struct {
		name      string
		raw       string
		wantGate  bool
		wantCount int
		wantTok   int
		wantBatch int
	}{
		{name: "empty_json_object", raw: `{}`, wantGate: true, wantCount: def.ProceduralMaxCount, wantTok: def.ProceduralMaxTokens, wantBatch: def.BackfillBatchSize},
		{name: "malformed_json", raw: `{not-json`, wantGate: true, wantCount: def.ProceduralMaxCount, wantTok: def.ProceduralMaxTokens, wantBatch: def.BackfillBatchSize},
		{name: "non_positive_numerics_fallback", raw: `{"procedural_max_count":0,"procedural_max_tokens":-10,"backfill_batch_size":-5,"query_rewrite_timeout_ms":0}`, wantGate: true, wantCount: 15, wantTok: 600, wantBatch: 200},
		{name: "explicit_gate_false_preserved", raw: `{"recall_light_gate_enabled":false,"procedural_max_count":20,"backfill_batch_size":50}`, wantGate: false, wantCount: 20, wantTok: 600, wantBatch: 50},
		{name: "legacy_payload_without_gate_defaults_true", raw: `{"procedural_max_count":12,"procedural_max_tokens":500}`, wantGate: true, wantCount: 12, wantTok: 500, wantBatch: 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseMemoryV3Policy([]byte(tc.raw))
			if got.RecallLightGateEnabled != tc.wantGate ||
				got.ProceduralMaxCount != tc.wantCount ||
				got.ProceduralMaxTokens != tc.wantTok ||
				got.BackfillBatchSize != tc.wantBatch ||
				got.QueryRewriteTimeoutMs <= 0 ||
				got.QueryRewriteCBThreshold <= 0 ||
				got.QueryRewriteCBCooldownMins <= 0 {
				t.Fatalf("ParseMemoryV3Policy(%s) = %+v, want gate=%v count=%d tok=%d batch=%d",
					tc.raw, got, tc.wantGate, tc.wantCount, tc.wantTok, tc.wantBatch)
			}
		})
	}
}

func TestV214_R1_UpdateTopicSegmentToolState_ClonesPendingFields(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	userID := uuid.NewString()
	bot, _ := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: userID, Name: "Fairy"})
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	seg, _ := st.CreateTopicSegment(ctx, TopicSegment{
		UserID:                     userID,
		BotID:                      bot.ID,
		StartSeq:                   1,
		EndSeq:                     10,
		Status:                     TopicSegmentOpen,
		PendingCompactionSummary:   "pending snapshot",
		PendingCompactedThroughSeq: 6,
		PendingCompactionCreatedAt: &t0,
	})

	updated, err := st.UpdateTopicSegmentToolState(ctx, userID, seg.ID, []string{"web_search"}, nil)
	if err != nil {
		t.Fatalf("UpdateTopicSegmentToolState: %v", err)
	}
	if updated.PendingCompactionCreatedAt == nil {
		t.Fatalf("expected PendingCompactionCreatedAt preserved")
	}
	// Mutating the returned pointer MUST NOT mutate the stored TopicSegment.
	mutated := t0.Add(24 * time.Hour)
	*updated.PendingCompactionCreatedAt = mutated
	got, _ := st.GetTopicSegmentByID(ctx, userID, seg.ID)
	if got.PendingCompactionCreatedAt == nil || !got.PendingCompactionCreatedAt.Equal(t0) {
		t.Fatalf("UpdateTopicSegmentToolState returned aliased PendingCompactionCreatedAt: got=%v want=%v", got.PendingCompactionCreatedAt, t0)
	}
}
