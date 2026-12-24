package store

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestMemoryStore_V23SchedulesWindowIdempotencyAndBotDeleteCascade(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	u, err := st.CreateUser(ctx, User{
		ID:           uuid.NewString(),
		Email:        "store-v23@example.com",
		PasswordHash: "hash",
		Nickname:     "StoreV23",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	b, err := st.CreateBot(ctx, Bot{
		ID:     uuid.NewString(),
		UserID: u.ID,
		Name:   "测试助手",
	})
	if err != nil {
		t.Fatalf("create bot: %v", err)
	}

	due := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	sc, err := st.CreateSchedule(ctx, Schedule{
		UserID:      u.ID,
		BotID:       b.ID,
		Title:       "每日任务",
		Instruction: "汇报进度",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "08:00",
		Timezone:    "UTC",
		Status:      protocol.ScheduleStatusActive,
		NextRunAt:   &due,
	})
	if err != nil {
		t.Fatalf("create schedule: %v", err)
	}

	// Default schedule_policy setting should exist in MemoryStore (matching migration 0009).
	if pol, ok, err := st.GetSetting(ctx, "schedule_policy"); err != nil || !ok || len(pol.ValueJSON) == 0 {
		t.Fatalf("expected default schedule_policy setting in MemoryStore, ok=%v err=%v", ok, err)
	}

	// Idempotent (schedule_id, window_key) insert.
	run1, created1, err := st.TryCreateScheduleRun(ctx, ScheduleRun{
		ScheduleID:   sc.ID,
		UserID:       u.ID,
		BotID:        b.ID,
		WindowKey:    "2026-07-01T08:00@UTC",
		ScheduledFor: due,
		Status:       protocol.ScheduleRunStatusQueued,
	})
	if err != nil || !created1 {
		t.Fatalf("expected first TryCreateScheduleRun created=true, got %v err=%v", created1, err)
	}
	_, created2, err := st.TryCreateScheduleRun(ctx, ScheduleRun{
		ScheduleID:   sc.ID,
		UserID:       u.ID,
		BotID:        b.ID,
		WindowKey:    "2026-07-01T08:00@UTC",
		ScheduledFor: due,
		Status:       protocol.ScheduleRunStatusQueued,
	})
	if err != nil || created2 {
		t.Fatalf("expected duplicate window_key to return created=false, got %v err=%v", created2, err)
	}

	// Claim and requeue with future retry_after.
	claimed, err := st.ClaimDueScheduleRun(ctx, due)
	if err != nil || claimed == nil || claimed.ID != run1.ID {
		t.Fatalf("expected to claim run1, got %+v err=%v", claimed, err)
	}
	if _, err := st.RequeueScheduleRun(ctx, run1.ID, due.Add(15*time.Second), 1, "busy"); err != nil {
		t.Fatalf("requeue: %v", err)
	}
	if early, _ := st.ClaimDueScheduleRun(ctx, due.Add(5*time.Second)); early != nil {
		t.Fatalf("expected nil claim before retry_after, got %+v", early)
	}
	if ready, _ := st.ClaimDueScheduleRun(ctx, due.Add(15*time.Second)); ready == nil || ready.ID != run1.ID {
		t.Fatalf("expected claim at retry_after, got %+v", ready)
	}

	// DeleteBotIsolated cascades schedules and schedule_runs.
	if err := st.DeleteBotIsolated(ctx, u.ID, b.ID); err != nil {
		t.Fatalf("delete bot isolated: %v", err)
	}
	if _, err := st.GetScheduleByID(ctx, u.ID, sc.ID); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound after bot cascade delete, got %v", err)
	}
	runs, _ := st.ListScheduleRuns(ctx, sc.ID, 10)
	if len(runs) != 0 {
		t.Fatalf("expected 0 schedule_runs after bot cascade delete, got %d", len(runs))
	}
}
