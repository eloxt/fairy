package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestPostgresV29_SQLInvariants(t *testing.T) {
	rawV29, err := os.ReadFile("postgres_v29.go")
	if err != nil {
		t.Fatalf("read postgres_v29.go: %v", err)
	}
	srcV29 := string(rawV29)
	if strings.Contains(srcV29, "_, _ =") {
		t.Fatalf("postgres_v29.go must never swallow Exec/Query errors")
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

	sw := extractFunc(srcV29, "func (s *PostgresStore) SwitchTopicSegmentAtomic(")
	for _, needle := range []string{
		"s.InTx(",
		"pg_advisory_xact_lock(hashtextextended('topic_seg:' || $1 || ':' || $2, 0))",
		"WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid",
		"FOR UPDATE",
		"SET status = 'closed'",
		"ended_at = $5",
		"last_user_interaction_at, carryover_summary, routing_meta",
		"UPDATE messages",
		"SET topic_segment_id = $4::uuid",
	} {
		if !strings.Contains(sw, needle) {
			t.Fatalf("SwitchTopicSegmentAtomic missing %q:\n%s", needle, sw)
		}
	}

	updInter := extractFunc(srcV29, "func (s *PostgresStore) UpdateTopicSegmentLastUserInteraction(")
	for _, needle := range []string{
		"SET last_user_interaction_at = $4",
		"AND user_id = $2::uuid",
		"AND bot_id = $3::uuid",
		"AND status = 'open'",
		"COALESCE(last_user_interaction_at, to_timestamp(0)) < $4",
	} {
		if !strings.Contains(updInter, needle) {
			t.Fatalf("UpdateTopicSegmentLastUserInteraction missing %q:\n%s", needle, updInter)
		}
	}

	updPreheat := extractFunc(srcV29, "func (s *PostgresStore) UpdateTopicSegmentPreheat(")
	for _, needle := range []string{
		"SET preheated_summary = $4",
		"preheated_through_seq = $5",
		"preheated_at = $6",
		"AND user_id = $2::uuid",
		"AND bot_id = $3::uuid",
		"AND status = 'open'",
		"AND preheated_through_seq < $5",
		"tag.RowsAffected() > 0",
	} {
		if !strings.Contains(updPreheat, needle) {
			t.Fatalf("UpdateTopicSegmentPreheat missing %q:\n%s", needle, updPreheat)
		}
	}

	rawP2, err := os.ReadFile("postgres_phase2.go")
	if err != nil {
		t.Fatalf("read postgres_phase2.go: %v", err)
	}
	srcP2 := string(rawP2)
	for _, col := range []string{
		"ended_at",
		"last_user_interaction_at",
		"preheated_summary",
		"preheated_through_seq",
		"preheated_at",
		"carryover_summary",
		"routing_meta",
		"WHEN $19 = 'closed' THEN COALESCE(ended_at, now())",
		"JobKindTopicPreheat",
	} {
		if !strings.Contains(srcP2, col) {
			t.Fatalf("postgres_phase2.go missing V2.9 fragment %q", col)
		}
	}
}

func TestV29_IdleTopicRoutingPolicyParsingAndClamping(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	// MemoryStore seeds the canonical default policy.
	rec, ok, err := st.GetSetting(ctx, SettingKeyIdleTopicRoutingPolicy)
	if err != nil || !ok {
		t.Fatalf("expected seeded %s in MemoryStore: ok=%v err=%v", SettingKeyIdleTopicRoutingPolicy, ok, err)
	}
	seeded := ParseIdleTopicRoutingPolicy(rec.ValueJSON)
	def := DefaultIdleTopicRoutingPolicy()
	if seeded != def {
		t.Fatalf("seeded policy mismatch: got %+v want %+v", seeded, def)
	}

	// Partial override preserves defaults (including enabled=false vs omitted enabled=true).
	disabled := ParseIdleTopicRoutingPolicy(json.RawMessage(`{"enabled": false}`))
	if disabled.Enabled {
		t.Fatal("expected enabled=false override to be honored")
	}
	if disabled.IdleMinutes != def.IdleMinutes || disabled.LongIdleHours != def.LongIdleHours || disabled.MinTurns != def.MinTurns || disabled.CarryoverMaxTokens != def.CarryoverMaxTokens {
		t.Fatalf("expected omitted fields to retain defaults, got %+v", disabled)
	}

	partial := ParseIdleTopicRoutingPolicy(json.RawMessage(`{"idle_minutes": 45, "carryover_max_tokens": 250}`))
	if !partial.Enabled || partial.IdleMinutes != 45 || partial.CarryoverMaxTokens != 250 || partial.TimeoutMs != def.TimeoutMs {
		t.Fatalf("unexpected partial parse: %+v", partial)
	}

	// Empty, null, or malformed JSON safely falls back to defaults.
	for _, raw := range []json.RawMessage{nil, json.RawMessage(``), json.RawMessage(`null`), json.RawMessage(`{invalid`)} {
		if got := ParseIdleTopicRoutingPolicy(raw); got != def {
			t.Fatalf("expected default for %q, got %+v", string(raw), got)
		}
	}

	// Lower-bound clamping + cross-field enforcement:
	// idle_minutes=1 -> 5; preheat_idle_minutes=99 -> 60 -> clamped < idle_minutes => 4;
	// long_idle_hours=0 -> 1 (60m > 5m).
	low := ParseIdleTopicRoutingPolicy(json.RawMessage(`{
		"idle_minutes": 1,
		"long_idle_hours": 0,
		"min_turns": 0,
		"min_tokens": 10,
		"timeout_ms": 50,
		"circuit_failures": 0,
		"circuit_cooldown_minutes": 0,
		"preheat_idle_minutes": 99,
		"carryover_max_tokens": 10
	}`))
	if low.IdleMinutes != 5 || low.LongIdleHours != 1 || low.MinTurns != 1 || low.MinTokens != 200 ||
		low.TimeoutMs != 300 || low.CircuitFailures != 1 || low.CircuitCooldownMinutes != 1 ||
		low.PreheatIdleMinutes != 4 || low.CarryoverMaxTokens != 100 {
		t.Fatalf("unexpected lower-clamped policy: %+v", low)
	}

	// Upper-bound clamping + cross-field long_idle_hours*60 > idle_minutes:
	// idle_minutes=2000 -> 1440 (24h); long_idle_hours=24 -> 1440m <= 1440m => bumped to 25h.
	high := ParseIdleTopicRoutingPolicy(json.RawMessage(`{
		"idle_minutes": 2000,
		"long_idle_hours": 24,
		"min_turns": 500,
		"min_tokens": 999999,
		"timeout_ms": 10000,
		"circuit_failures": 99,
		"circuit_cooldown_minutes": 999,
		"preheat_idle_minutes": 120,
		"carryover_max_tokens": 5000
	}`))
	if high.IdleMinutes != 1440 || high.LongIdleHours != 25 || high.MinTurns != 100 || high.MinTokens != 100000 ||
		high.TimeoutMs != 3000 || high.CircuitFailures != 20 || high.CircuitCooldownMinutes != 240 ||
		high.PreheatIdleMinutes != 60 || high.CarryoverMaxTokens != 600 {
		t.Fatalf("unexpected upper-clamped policy: %+v", high)
	}
	if high.LongIdleHours*60 <= high.IdleMinutes {
		t.Fatalf("expected long_idle_hours*60 > idle_minutes, got %+v", high)
	}
	if high.PreheatIdleMinutes >= high.IdleMinutes {
		t.Fatalf("expected preheat_idle_minutes < idle_minutes, got %+v", high)
	}
}

func TestV29_SwitchTopicSegmentAtomic_NormalAndIsolation(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	u1 := uuid.NewString()
	u2 := uuid.NewString()
	b1 := uuid.NewString()
	b2 := uuid.NewString()

	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	seg1, err := st.CreateTopicSegment(ctx, TopicSegment{
		UserID: u1, BotID: b1, StartSeq: 1, EndSeq: 8, Status: TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	u1Msg, err := st.CreateMessage(ctx, Message{
		UserID: u1, BotID: b1, Role: protocol.MessageRoleUser, Content: "new topic", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage u1: %v", err)
	}
	u2Msg, err := st.CreateMessage(ctx, Message{
		UserID: u2, BotID: b1, Role: protocol.MessageRoleUser, Content: "other tenant", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage u2: %v", err)
	}

	// Cross-user and cross-bot attempts must be rejected cleanly with ErrNotFound.
	if _, _, _, err := st.SwitchTopicSegmentAtomic(ctx, SwitchTopicSegmentInput{
		UserID: u2, BotID: b1, ExpectedOpenSegID: seg1.ID, ClosedEndSeq: 8, NewStartSeq: 9, Now: t0,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user switch, got %v", err)
	}
	if _, _, _, err := st.SwitchTopicSegmentAtomic(ctx, SwitchTopicSegmentInput{
		UserID: u1, BotID: b2, ExpectedOpenSegID: seg1.ID, ClosedEndSeq: 8, NewStartSeq: 9, Now: t0,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-bot switch, got %v", err)
	}

	// Cross-user UserMessageID must fail atomically without closing seg1.
	if _, _, _, err := st.SwitchTopicSegmentAtomic(ctx, SwitchTopicSegmentInput{
		UserID: u1, BotID: b1, ExpectedOpenSegID: seg1.ID, ClosedEndSeq: 8, NewStartSeq: 9, UserMessageID: u2Msg.ID, Now: t0,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user UserMessageID, got %v", err)
	}
	stillOpen, err := st.GetTopicSegmentByID(ctx, u1, seg1.ID)
	if err != nil || stillOpen.Status != TopicSegmentOpen {
		t.Fatalf("seg1 must remain open after failed atomic switch: seg=%+v err=%v", stillOpen, err)
	}

	// Normal atomic switch.
	newID := uuid.NewString()
	meta := json.RawMessage(`{"reason":"l2_unrelated","idle_seconds":7200,"summary_source":"preheated"}`)
	closedOld, activeNew, switched, err := st.SwitchTopicSegmentAtomic(ctx, SwitchTopicSegmentInput{
		UserID:             u1,
		BotID:              b1,
		ExpectedOpenSegID:  seg1.ID,
		ClosedEndSeq:       8,
		NewSegmentID:       newID,
		NewStartSeq:        u1Msg.Seq,
		UserMessageID:      u1Msg.ID,
		CarryoverSummary:   "Earlier we fixed PG pool timeouts.",
		ProceduralSnapshot: "- Always reply concisely.",
		RoutingMeta:        meta,
		Now:                t0,
	})
	if err != nil {
		t.Fatalf("SwitchTopicSegmentAtomic: %v", err)
	}
	if !switched {
		t.Fatal("expected switched=true")
	}
	if closedOld == nil || closedOld.ID != seg1.ID || closedOld.Status != TopicSegmentClosed || closedOld.EndSeq != 8 || closedOld.EndedAt == nil || !closedOld.EndedAt.Equal(t0) {
		t.Fatalf("unexpected closedOld: %+v", closedOld)
	}
	if activeNew.ID != newID || activeNew.Status != TopicSegmentOpen || activeNew.StartSeq != u1Msg.Seq || activeNew.EndSeq != u1Msg.Seq {
		t.Fatalf("unexpected activeNew: %+v", activeNew)
	}
	if activeNew.CarryoverSummary != "Earlier we fixed PG pool timeouts." || activeNew.ProceduralSnapshot != "- Always reply concisely." {
		t.Fatalf("expected carryover and procedural snapshot persisted, got %+v", activeNew)
	}
	if activeNew.LastUserInteractionAt == nil || !activeNew.LastUserInteractionAt.Equal(t0) {
		t.Fatalf("expected LastUserInteractionAt=%v, got %+v", t0, activeNew.LastUserInteractionAt)
	}
	if string(activeNew.RoutingMeta) != string(meta) {
		t.Fatalf("expected routing_meta=%s, got %s", string(meta), string(activeNew.RoutingMeta))
	}

	// Verify u1Msg.TopicSegmentID is atomically bound to activeNew.ID.
	reloadedMsg, err := st.GetMessageByID(ctx, u1, b1, u1Msg.ID)
	if err != nil || reloadedMsg.TopicSegmentID == nil || *reloadedMsg.TopicSegmentID != newID {
		t.Fatalf("expected message bound to new segment %s, got %+v err=%v", newID, reloadedMsg, err)
	}

	// Re-invoking with the already-closed seg1 ID must be idempotent (switched=false, returns activeNew).
	closedAgain, latestOpen, switchedAgain, err := st.SwitchTopicSegmentAtomic(ctx, SwitchTopicSegmentInput{
		UserID: u1, BotID: b1, ExpectedOpenSegID: seg1.ID, ClosedEndSeq: 8, NewStartSeq: u1Msg.Seq, Now: t0.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("idempotent SwitchTopicSegmentAtomic: %v", err)
	}
	if switchedAgain {
		t.Fatal("expected switched=false on already-closed segment")
	}
	if closedAgain == nil || closedAgain.ID != seg1.ID || latestOpen.ID != newID {
		t.Fatalf("expected idempotent return of seg1 + %s, got closed=%+v open=%+v", newID, closedAgain, latestOpen)
	}
}

func TestV29_SwitchTopicSegmentAtomic_ConcurrentIdempotent(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	u1 := uuid.NewString()
	b1 := uuid.NewString()
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	seg1, err := st.CreateTopicSegment(ctx, TopicSegment{
		UserID: u1, BotID: b1, StartSeq: 1, EndSeq: 10, Status: TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	const workers = 20
	var (
		wg          sync.WaitGroup
		mu          sync.Mutex
		switchedCnt int
		seenOpenIDs = make(map[string]struct{})
		errs        []error
	)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, activeNew, switched, err := st.SwitchTopicSegmentAtomic(ctx, SwitchTopicSegmentInput{
				UserID:            u1,
				BotID:             b1,
				ExpectedOpenSegID: seg1.ID,
				ClosedEndSeq:      10,
				NewStartSeq:       11,
				CarryoverSummary:  "carryover",
				Now:               t0.Add(time.Duration(idx) * time.Millisecond),
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			if switched {
				switchedCnt++
			}
			seenOpenIDs[activeNew.ID] = struct{}{}
		}(i)
	}
	close(start)
	wg.Wait()

	if len(errs) > 0 {
		t.Fatalf("unexpected concurrent errors: %v", errs)
	}
	if switchedCnt != 1 {
		t.Fatalf("expected exactly 1 goroutine to switch, got %d", switchedCnt)
	}
	if len(seenOpenIDs) != 1 {
		t.Fatalf("expected all 20 goroutines to observe the single open segment, got %d distinct IDs: %v", len(seenOpenIDs), seenOpenIDs)
	}

	// Verify exact store state: 1 closed segment (seg1), 1 open segment, zero empty segments.
	closedSegs, err := st.ListClosedTopicSegments(ctx, u1, b1, 10)
	if err != nil {
		t.Fatalf("ListClosedTopicSegments: %v", err)
	}
	if len(closedSegs) != 1 || closedSegs[0].ID != seg1.ID {
		t.Fatalf("expected exactly 1 closed segment (%s), got %+v", seg1.ID, closedSegs)
	}
	openCount := 0
	for _, seg := range st.state.topicSegments {
		if seg.UserID == u1 && seg.BotID == b1 && seg.Status == TopicSegmentOpen {
			openCount++
		}
	}
	if openCount != 1 {
		t.Fatalf("expected exactly 1 open segment, got %d", openCount)
	}
}

func TestV29_UpdateTopicSegmentLastUserInteraction_MonotonicAndOpenOnly(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	u1 := uuid.NewString()
	u2 := uuid.NewString()
	b1 := uuid.NewString()
	t1 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	t0 := t1.Add(-10 * time.Minute)
	t2 := t1.Add(15 * time.Minute)
	t3 := t2.Add(5 * time.Minute)

	seg, err := st.CreateTopicSegment(ctx, TopicSegment{
		UserID: u1, BotID: b1, StartSeq: 1, EndSeq: 4, Status: TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	if err := st.UpdateTopicSegmentLastUserInteraction(ctx, u1, b1, seg.ID, t1); err != nil {
		t.Fatalf("initial update: %v", err)
	}
	got, _ := st.GetTopicSegmentByID(ctx, u1, seg.ID)
	if got.LastUserInteractionAt == nil || !got.LastUserInteractionAt.Equal(t1) {
		t.Fatalf("expected %v, got %v", t1, got.LastUserInteractionAt)
	}

	// Older timestamp must NOT regress last_user_interaction_at.
	if err := st.UpdateTopicSegmentLastUserInteraction(ctx, u1, b1, seg.ID, t0); err != nil {
		t.Fatalf("older update: %v", err)
	}
	got, _ = st.GetTopicSegmentByID(ctx, u1, seg.ID)
	if !got.LastUserInteractionAt.Equal(t1) {
		t.Fatalf("older timestamp regressed clock: got %v want %v", got.LastUserInteractionAt, t1)
	}

	// Cross-user update must NOT affect u1's segment.
	if err := st.UpdateTopicSegmentLastUserInteraction(ctx, u2, b1, seg.ID, t2); err != nil {
		t.Fatalf("cross-user update: %v", err)
	}
	got, _ = st.GetTopicSegmentByID(ctx, u1, seg.ID)
	if !got.LastUserInteractionAt.Equal(t1) {
		t.Fatalf("cross-user update mutated u1 segment: got %v", got.LastUserInteractionAt)
	}

	// Newer timestamp advances monotonically.
	if err := st.UpdateTopicSegmentLastUserInteraction(ctx, u1, b1, seg.ID, t2); err != nil {
		t.Fatalf("newer update: %v", err)
	}
	got, _ = st.GetTopicSegmentByID(ctx, u1, seg.ID)
	if !got.LastUserInteractionAt.Equal(t2) {
		t.Fatalf("expected %v, got %v", t2, got.LastUserInteractionAt)
	}

	// Closing the segment must prevent any subsequent updates (and auto-populate ended_at).
	got.Status = TopicSegmentClosed
	closed, err := st.UpdateTopicSegment(ctx, got)
	if err != nil {
		t.Fatalf("UpdateTopicSegment close: %v", err)
	}
	if closed.EndedAt == nil {
		t.Fatal("expected UpdateTopicSegment(status=closed) to populate EndedAt")
	}
	if err := st.UpdateTopicSegmentLastUserInteraction(ctx, u1, b1, seg.ID, t3); err != nil {
		t.Fatalf("closed segment update: %v", err)
	}
	afterClose, _ := st.GetTopicSegmentByID(ctx, u1, seg.ID)
	if !afterClose.LastUserInteractionAt.Equal(t2) {
		t.Fatalf("closed segment clock should not advance: got %v want %v", afterClose.LastUserInteractionAt, t2)
	}
}

func TestV29_UpdateTopicSegmentPreheat_ConditionalWriteback(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	u1 := uuid.NewString()
	u2 := uuid.NewString()
	b1 := uuid.NewString()
	t1 := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)
	t2 := t1.Add(10 * time.Minute)

	seg, err := st.CreateTopicSegment(ctx, TopicSegment{
		UserID: u1, BotID: b1, StartSeq: 1, EndSeq: 12, Status: TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	// Cross-user preheat ignored.
	updated, err := st.UpdateTopicSegmentPreheat(ctx, u2, b1, seg.ID, "hacked", 10, t1)
	if err != nil || updated {
		t.Fatalf("expected cross-user preheat to be ignored: updated=%v err=%v", updated, err)
	}

	// First high-watermark preheat succeeds.
	updated, err = st.UpdateTopicSegmentPreheat(ctx, u1, b1, seg.ID, "summary at seq 10", 10, t1)
	if err != nil || !updated {
		t.Fatalf("expected preheat at seq 10 to succeed: updated=%v err=%v", updated, err)
	}
	got, _ := st.GetTopicSegmentByID(ctx, u1, seg.ID)
	if got.PreheatedSummary != "summary at seq 10" || got.PreheatedThroughSeq != 10 || got.PreheatedAt == nil || !got.PreheatedAt.Equal(t1) {
		t.Fatalf("unexpected preheated segment: %+v", got)
	}

	// Equal or lower watermark ignored.
	for _, seq := range []int64{10, 6} {
		updated, err = st.UpdateTopicSegmentPreheat(ctx, u1, b1, seg.ID, "stale summary", seq, t2)
		if err != nil || updated {
			t.Fatalf("expected seq %d <= 10 to be ignored: updated=%v err=%v", seq, updated, err)
		}
	}
	got, _ = st.GetTopicSegmentByID(ctx, u1, seg.ID)
	if got.PreheatedSummary != "summary at seq 10" || got.PreheatedThroughSeq != 10 {
		t.Fatalf("stale writeback mutated segment: %+v", got)
	}

	// Higher watermark succeeds.
	updated, err = st.UpdateTopicSegmentPreheat(ctx, u1, b1, seg.ID, "summary at seq 14", 14, t2)
	if err != nil || !updated {
		t.Fatalf("expected preheat at seq 14 to succeed: updated=%v err=%v", updated, err)
	}
	got, _ = st.GetTopicSegmentByID(ctx, u1, seg.ID)
	if got.PreheatedSummary != "summary at seq 14" || got.PreheatedThroughSeq != 14 {
		t.Fatalf("unexpected updated preheat: %+v", got)
	}

	// Closed segment ignores subsequent preheat even with higher watermark.
	got.Status = TopicSegmentClosed
	if _, err := st.UpdateTopicSegment(ctx, got); err != nil {
		t.Fatalf("close seg: %v", err)
	}
	updated, err = st.UpdateTopicSegmentPreheat(ctx, u1, b1, seg.ID, "late summary", 20, t2.Add(time.Minute))
	if err != nil || updated {
		t.Fatalf("expected closed segment preheat to be ignored: updated=%v err=%v", updated, err)
	}
	finalSeg, _ := st.GetTopicSegmentByID(ctx, u1, seg.ID)
	if finalSeg.PreheatedSummary != "summary at seq 14" || finalSeg.PreheatedThroughSeq != 14 {
		t.Fatalf("closed segment was mutated by late preheat: %+v", finalSeg)
	}
}

func TestV29_EnqueueJob_TopicPreheatDebounceAndRunningGuard(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	dedupeKey := "topic_preheat:seg-1"

	j1, err := st.EnqueueJob(ctx, BGJob{
		Kind:      JobKindTopicPreheat,
		DedupeKey: dedupeKey,
		Payload:   json.RawMessage(`{"turn":1}`),
		RunAfter:  t0.Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("EnqueueJob 1: %v", err)
	}
	if j1.MaxAttempts != 2 {
		t.Fatalf("expected default MaxAttempts=2 for topic_preheat, got %d", j1.MaxAttempts)
	}

	// Second enqueue while pending debounces run_after forward without creating a duplicate job.
	tPush := t0.Add(15 * time.Minute)
	j2, err := st.EnqueueJob(ctx, BGJob{
		Kind:      JobKindTopicPreheat,
		DedupeKey: dedupeKey,
		Payload:   json.RawMessage(`{"turn":2}`),
		RunAfter:  tPush,
	})
	if err != nil {
		t.Fatalf("EnqueueJob 2: %v", err)
	}
	if j2.ID != j1.ID {
		t.Fatalf("expected dedupe to reuse job ID %s, got %s", j1.ID, j2.ID)
	}
	if !j2.RunAfter.Equal(tPush) || string(j2.Payload) != `{"turn":2}` {
		t.Fatalf("expected pending job debounced to %v payload={turn:2}, got %+v", tPush, j2)
	}

	// Claim the job so it transitions to running.
	claimed, err := st.ClaimNextJob(ctx, tPush.Add(time.Second))
	if err != nil || claimed == nil || claimed.ID != j1.ID || claimed.Status != JobStatusRunning {
		t.Fatalf("expected job claimed as running, got %+v err=%v", claimed, err)
	}

	// Enqueue while running must NOT reset running status, run_after, or payload.
	j3, err := st.EnqueueJob(ctx, BGJob{
		Kind:      JobKindTopicPreheat,
		DedupeKey: dedupeKey,
		Payload:   json.RawMessage(`{"turn":3}`),
		RunAfter:  tPush.Add(20 * time.Minute),
	})
	if err != nil {
		t.Fatalf("EnqueueJob while running: %v", err)
	}
	if j3.ID != j1.ID || j3.Status != JobStatusRunning || !j3.RunAfter.Equal(tPush) || string(j3.Payload) != `{"turn":2}` {
		t.Fatalf("running job must remain untouched on concurrent enqueue, got %+v", j3)
	}

	jobs, err := st.ListJobs(ctx, "")
	if err != nil {
		t.Fatalf("ListJobs: %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("expected exactly 1 job in queue, got %d", len(jobs))
	}
}
