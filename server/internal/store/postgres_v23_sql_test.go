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

	// ListDueSchedules must lock due rows in deterministic order with FOR UPDATE SKIP LOCKED.
	dueBody := extractFunc("func (s *PostgresStore) ListDueSchedules(")
	if !strings.Contains(dueBody, "ORDER BY next_run_at ASC, id ASC") || !strings.Contains(dueBody, "FOR UPDATE SKIP LOCKED") {
		t.Fatalf("ListDueSchedules must include ORDER BY next_run_at ASC, id ASC and FOR UPDATE SKIP LOCKED:\n%s", dueBody)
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

	// CompleteScheduleRun must guard against overwriting terminal runs.
	completeBody := extractFunc("func (s *PostgresStore) CompleteScheduleRun(")
	if !strings.Contains(completeBody, "AND status IN ('running', 'late_noticed')") {
		t.Fatalf("CompleteScheduleRun must guard with AND status IN ('running', 'late_noticed'):\n%s", completeBody)
	}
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
