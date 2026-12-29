package scheduler

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV216_ScheduleSystemEvents_CreateUpdatePauseResumeDeleteAndTitleRederive(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	clk := newManualClock(time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC))
	runner := &stubTurnRunner{}

	u, err := st.CreateUser(ctx, store.User{
		ID:       uuid.NewString(),
		Email:    "v216-sched@example.com",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
		Timezone: "Asia/Shanghai",
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	b, err := st.CreateBot(ctx, store.Bot{
		ID:     uuid.NewString(),
		UserID: u.ID,
		Name:   "提醒助手",
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	svc := NewService(st, bus, runner)
	svc.SetClock(clk)

	// 1. Create schedule -> derives title & emits created system_event.
	created, err := svc.CreateSchedule(ctx, u.ID, protocol.CreateScheduleRequest{
		BotID:       b.ID,
		Instruction: "每天早上 8 点提醒我查看当日日程并总结待办",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "08:00",
		Timezone:    "Asia/Shanghai",
	}, "user", "Asia/Shanghai")
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	if created.Title == "" {
		t.Fatalf("expected derived non-empty title")
	}
	if len(runner.sysEvents) != 1 || runner.sysEvents[0].Action != protocol.ScheduleEventCreated || runner.sysEvents[0].ScheduleID != created.ID {
		t.Fatalf("expected 1 created system_event, got %+v", runner.sysEvents)
	}
	origNextRunAt := created.NextRunAt
	if origNextRunAt == nil {
		t.Fatalf("expected non-nil NextRunAt on created schedule")
	}

	// 2. Pure pause & resume -> emits ZERO system_events.
	paused := protocol.ScheduleStatusPaused
	if _, err := svc.UpdateSchedule(ctx, u.ID, created.ID, protocol.UpdateScheduleRequest{Status: &paused}); err != nil {
		t.Fatalf("pause schedule: %v", err)
	}
	active := protocol.ScheduleStatusActive
	resumed, err := svc.UpdateSchedule(ctx, u.ID, created.ID, protocol.UpdateScheduleRequest{Status: &active})
	if err != nil {
		t.Fatalf("resume schedule: %v", err)
	}
	if len(runner.sysEvents) != 1 {
		t.Fatalf("pure pause/resume must emit 0 system_events, got %+v", runner.sysEvents)
	}
	if resumed.NextRunAt == nil {
		t.Fatalf("expected NextRunAt recomputed on resume")
	}
	nextAfterResume := *resumed.NextRunAt

	// 3. Instruction-only update (Title==nil, !specChanged) -> emits updated event,
	//    recomputes Title from new Instruction, and preserves NextRunAt!
	clk.Advance(2 * time.Hour)
	newInstr := "每周五汇总一次项目里程碑"
	updated, err := svc.UpdateSchedule(ctx, u.ID, created.ID, protocol.UpdateScheduleRequest{
		Instruction: &newInstr,
	})
	if err != nil {
		t.Fatalf("update instruction: %v", err)
	}
	if updated.Title != deriveScheduleTitle(newInstr) {
		t.Fatalf("expected Title re-derived to %q, got %q", deriveScheduleTitle(newInstr), updated.Title)
	}
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(nextAfterResume) {
		t.Fatalf("expected NextRunAt preserved (%v) on instruction-only edit, got %v", nextAfterResume, updated.NextRunAt)
	}
	if len(runner.sysEvents) != 2 || runner.sysEvents[1].Action != protocol.ScheduleEventUpdated || runner.sysEvents[1].Title != updated.Title {
		t.Fatalf("expected 2nd system_event action=updated with new title, got %+v", runner.sysEvents)
	}

	// 4. Delete via schedule_delete tool -> emits deleted event carrying the deleted title & returns title in JSON.
	tp := svc.NewToolProvider()
	delArgs, _ := json.Marshal(map[string]string{"schedule_id": created.ID})
	res, err := tp.Execute(ctx, agent.ExecutionContext{
		UserID: u.ID,
		BotID:  b.ID,
	}, llm.ToolCall{
		ID:        "tc-del",
		Name:      "schedule_delete",
		Arguments: delArgs,
	})
	if err != nil || res.IsError {
		t.Fatalf("schedule_delete tool failed: res=%+v err=%v", res, err)
	}
	if len(runner.sysEvents) != 3 || runner.sysEvents[2].Action != protocol.ScheduleEventDeleted || runner.sysEvents[2].Title != updated.Title {
		t.Fatalf("expected 3rd system_event action=deleted with title %q, got %+v", updated.Title, runner.sysEvents)
	}
}
