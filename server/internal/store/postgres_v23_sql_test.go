package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestPostgresV23_ScheduleLockingDedupeAndCASInvariants(t *testing.T) {
	raw, err := os.ReadFile("postgres_v23.go")
	if err != nil {
		t.Fatalf("read postgres_v23.go: %v", err)
	}
	src := string(raw)

	extractFunc := func(sig string) string {
		idx := strings.Index(src, sig)
		if idx < 0 {
			t.Fatalf("%s not found in postgres_v23.go", sig)
		}
		end := strings.Index(src[idx+len(sig):], "\nfunc (s *PostgresStore)")
		if end < 0 {
			return src[idx:]
		}
		return src[idx : idx+len(sig)+end]
	}

	// AcquireUserScheduleLock must acquire a per-user transactional advisory lock to prevent TOCTOU cap bypass.
	lockBody := extractFunc("func (s *PostgresStore) AcquireUserScheduleLock(")
	if !strings.Contains(lockBody, "pg_advisory_xact_lock") {
		t.Fatalf("AcquireUserScheduleLock must use pg_advisory_xact_lock:\n%s", lockBody)
	}

	// ListDueSchedules must filter active users and lock due rows in deterministic order with FOR UPDATE OF s SKIP LOCKED.
	dueBody := extractFunc("func (s *PostgresStore) ListDueSchedules(")
	if !strings.Contains(dueBody, "JOIN users u") || !strings.Contains(dueBody, "u.status = 'active'") ||
		!strings.Contains(dueBody, "ORDER BY s.next_run_at ASC, s.id ASC") || !strings.Contains(dueBody, "FOR UPDATE OF s SKIP LOCKED") {
		t.Fatalf("ListDueSchedules must join users (u.status = 'active'), order by s.next_run_at ASC, s.id ASC and FOR UPDATE OF s SKIP LOCKED:\n%s", dueBody)
	}

	// UpdateSchedule must guard against resurrecting deleted schedules.
	updateBody := extractFunc("func (s *PostgresStore) UpdateSchedule(")
	if !strings.Contains(updateBody, "AND status <> 'deleted'") {
		t.Fatalf("UpdateSchedule must enforce AND status <> 'deleted':\n%s", updateBody)
	}

	// TryCreateScheduleRun must deduplicate via ON CONFLICT (schedule_id, window_key) DO NOTHING.
	tryBody := extractFunc("func (s *PostgresStore) TryCreateScheduleRun(")
	if !strings.Contains(tryBody, "ON CONFLICT (schedule_id, window_key) DO NOTHING") {
		t.Fatalf("TryCreateScheduleRun must enforce ON CONFLICT (schedule_id, window_key) DO NOTHING:\n%s", tryBody)
	}

	// ClaimDueScheduleRun must claim deterministically with ORDER BY ... id ASC and FOR UPDATE SKIP LOCKED.
	claimBody := extractFunc("func (s *PostgresStore) ClaimDueScheduleRun(")
	if !strings.Contains(claimBody, "id ASC") || !strings.Contains(claimBody, "FOR UPDATE SKIP LOCKED") {
		t.Fatalf("ClaimDueScheduleRun must include id ASC ordering and FOR UPDATE SKIP LOCKED:\n%s", claimBody)
	}

	// RequeueScheduleRun must enforce status = 'running' CAS guard.
	requeueBody := extractFunc("func (s *PostgresStore) RequeueScheduleRun(")
	if !strings.Contains(requeueBody, "AND status = 'running'") {
		t.Fatalf("RequeueScheduleRun must enforce AND status = 'running':\n%s", requeueBody)
	}

	// CompleteScheduleRun must guard against overwriting terminal runs and normalize blank UUID pointers.
	completeBody := extractFunc("func (s *PostgresStore) CompleteScheduleRun(")
	if !strings.Contains(completeBody, "AND status IN ('running', 'late_noticed')") || !strings.Contains(completeBody, "normalizeOptionalUUIDPtr") {
		t.Fatalf("CompleteScheduleRun must guard with AND status IN ('running', 'late_noticed') and normalizeOptionalUUIDPtr:\n%s", completeBody)
	}

	// ReclaimStaleRunningScheduleRuns must claim deterministically with ORDER BY id ASC LIMIT ... FOR UPDATE SKIP LOCKED.
	reclaimBody := extractFunc("func (s *PostgresStore) ReclaimStaleRunningScheduleRuns(")
	if !strings.Contains(reclaimBody, "status = 'running'") || !strings.Contains(reclaimBody, "ORDER BY id ASC") || !strings.Contains(reclaimBody, "FOR UPDATE SKIP LOCKED") {
		t.Fatalf("ReclaimStaleRunningScheduleRuns must include status='running', ORDER BY id ASC, FOR UPDATE SKIP LOCKED:\n%s", reclaimBody)
	}

	// ConvergeOrphanOnceSchedules must converge active once schedules with NULL next_run_at and no pending/running runs.
	orphanBody := extractFunc("func (s *PostgresStore) ConvergeOrphanOnceSchedules(")
	if !strings.Contains(orphanBody, "s.kind = 'once'") || !strings.Contains(orphanBody, "s.next_run_at IS NULL") || !strings.Contains(orphanBody, "FOR UPDATE OF s SKIP LOCKED") {
		t.Fatalf("ConvergeOrphanOnceSchedules must guard kind='once', next_run_at IS NULL, FOR UPDATE OF s SKIP LOCKED:\n%s", orphanBody)
	}

	// CancelPendingToolApprovalsBySchedule must cancel pending approvals tied to schedule_runs with FOR UPDATE.
	cancelBody := extractFunc("func (s *PostgresStore) CancelPendingToolApprovalsBySchedule(")
	if !strings.Contains(cancelBody, "t.status = 'pending'") || !strings.Contains(cancelBody, "FROM schedule_runs r") || !strings.Contains(cancelBody, "FOR UPDATE") {
		t.Fatalf("CancelPendingToolApprovalsBySchedule must filter pending approvals linked to schedule_runs with FOR UPDATE:\n%s", cancelBody)
	}
}

func TestNormalizeOptionalUUIDPtr_AndMemoryStoreRound1Invariants(t *testing.T) {
	// P2-3: empty and whitespace-only *string must normalize to nil so Postgres ::uuid casts never fail.
	if got := normalizeOptionalUUIDPtr(nil); got != nil {
		t.Fatalf("expected nil for nil ptr, got %v", *got)
	}
	empty := ""
	if got := normalizeOptionalUUIDPtr(&empty); got != nil {
		t.Fatalf("expected nil for empty string, got %q", *got)
	}
	spaces := "   \t\n "
	if got := normalizeOptionalUUIDPtr(&spaces); got != nil {
		t.Fatalf("expected nil for whitespace string, got %q", *got)
	}
	valid := " 00000000-0000-0000-0000-000000000001 "
	if got := normalizeOptionalUUIDPtr(&valid); got == nil || *got != "00000000-0000-0000-0000-000000000001" {
		t.Fatalf("expected trimmed UUID, got %v", got)
	}

	ctx := context.Background()
	st := NewMemoryStore()
	now := time.Now().UTC()

	// P1-1: ListDueSchedules skips disabled users.
	_, _ = st.CreateUser(ctx, User{ID: "u-dis", Email: "dis@t.local", Status: protocol.UserStatusDisabled})
	_, _ = st.CreateUser(ctx, User{ID: "u-act", Email: "act@t.local", Status: protocol.UserStatusActive})
	past := now.Add(-time.Minute)
	scDis, _ := st.CreateSchedule(ctx, Schedule{UserID: "u-dis", BotID: "b1", Title: "Dis", Kind: protocol.ScheduleKindOnce, Status: protocol.ScheduleStatusActive, NextRunAt: &past})
	scAct, _ := st.CreateSchedule(ctx, Schedule{UserID: "u-act", BotID: "b2", Title: "Act", Kind: protocol.ScheduleKindOnce, Status: protocol.ScheduleStatusActive, NextRunAt: &past})
	due, err := st.ListDueSchedules(ctx, now, 10)
	if err != nil || len(due) != 1 || due[0].ID != scAct.ID {
		t.Fatalf("expected only active user's schedule due, got %+v err=%v", due, err)
	}

	// P1-3: UpdateSchedule rejects deleted schedules with ErrNotFound.
	if _, err := st.DeleteSchedule(ctx, "u-dis", scDis.ID); err != nil {
		t.Fatalf("DeleteSchedule: %v", err)
	}
	scDis.Status = protocol.ScheduleStatusActive
	if _, err := st.UpdateSchedule(ctx, scDis); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound updating deleted schedule, got %v", err)
	}

	// P2-3: MemoryStore.CompleteScheduleRun ignores whitespace-only UUID pointers.
	run, created, err := st.TryCreateScheduleRun(ctx, ScheduleRun{
		ScheduleID: scAct.ID, UserID: "u-act", BotID: "b2", WindowKey: "once@1", ScheduledFor: past, Status: protocol.ScheduleRunStatusQueued,
	})
	if err != nil || !created {
		t.Fatalf("TryCreateScheduleRun: created=%v err=%v", created, err)
	}
	claimed, _ := st.ClaimDueScheduleRun(ctx, now)
	blank := "   "
	done, err := st.CompleteScheduleRun(ctx, claimed.ID, protocol.ScheduleRunStatusSucceeded, &blank, &blank, "", now)
	if err != nil {
		t.Fatalf("CompleteScheduleRun with blank ptrs: %v", err)
	}
	if done.AssistantMessageID != nil || done.ApprovalID != nil {
		t.Fatalf("expected nil AssistantMessageID/ApprovalID for blank ptrs, got msg=%v ap=%v", done.AssistantMessageID, done.ApprovalID)
	}
	_ = run
}

func TestMemoryStore_ScheduleRunDedupeAndCASGuards(t *testing.T) {
	st := NewMemoryStore()
	ctx := context.Background()
	now := time.Now().UTC()

	// 1. Unique (schedule_id, window_key) deduplication.
	run1, created, err := st.TryCreateScheduleRun(ctx, ScheduleRun{
		ScheduleID:   "sc-1",
		UserID:       "u-1",
		BotID:        "b-1",
		WindowKey:    "2026-06-01T08:00@UTC",
		ScheduledFor: now,
		Status:       protocol.ScheduleRunStatusQueued,
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	if err != nil || !created {
		t.Fatalf("first TryCreateScheduleRun failed: created=%v err=%v", created, err)
	}
	_, dupCreated, err := st.TryCreateScheduleRun(ctx, ScheduleRun{
		ScheduleID:   "sc-1",
		UserID:       "u-1",
		BotID:        "b-1",
		WindowKey:    "2026-06-01T08:00@UTC",
		ScheduledFor: now,
		Status:       protocol.ScheduleRunStatusQueued,
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	if err != nil || dupCreated {
		t.Fatalf("duplicate TryCreateScheduleRun must return created=false, got created=%v err=%v", dupCreated, err)
	}

	// 2. Completing or requeuing an unclaimed queued run must be rejected.
	if _, err := st.RequeueScheduleRun(ctx, run1.ID, now.Add(time.Minute), 1, "busy"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound requeuing queued run, got %v", err)
	}
	if _, err := st.CompleteScheduleRun(ctx, run1.ID, protocol.ScheduleRunStatusSucceeded, nil, nil, "", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound completing queued run, got %v", err)
	}

	// 3. Claim -> Requeue -> Claim -> Complete succeeds, then second Complete fails.
	claimed, err := st.ClaimDueScheduleRun(ctx, now)
	if err != nil || claimed == nil || claimed.Status != protocol.ScheduleRunStatusRunning {
		t.Fatalf("ClaimDueScheduleRun failed: claimed=%+v err=%v", claimed, err)
	}
	requeued, err := st.RequeueScheduleRun(ctx, claimed.ID, now.Add(15*time.Second), 1, "bot busy")
	if err != nil || requeued.Status != protocol.ScheduleRunStatusQueued {
		t.Fatalf("RequeueScheduleRun on running failed: %+v err=%v", requeued, err)
	}
	claimed2, err := st.ClaimDueScheduleRun(ctx, now.Add(20*time.Second))
	if err != nil || claimed2 == nil || claimed2.ID != run1.ID {
		t.Fatalf("second ClaimDueScheduleRun failed: %+v err=%v", claimed2, err)
	}
	done, err := st.CompleteScheduleRun(ctx, claimed2.ID, protocol.ScheduleRunStatusSucceeded, nil, nil, "", now.Add(21*time.Second))
	if err != nil || done.Status != protocol.ScheduleRunStatusSucceeded {
		t.Fatalf("CompleteScheduleRun on running failed: %+v err=%v", done, err)
	}
	if _, err := st.CompleteScheduleRun(ctx, claimed2.ID, protocol.ScheduleRunStatusFailed, nil, nil, "overwrite", now.Add(22*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound overwriting terminal schedule run, got %v", err)
	}
}
