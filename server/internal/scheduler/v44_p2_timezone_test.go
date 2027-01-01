package scheduler

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
)

func TestV44Phase2_P2_1_SchedulerExecuteUsesExecutionContextTimezone(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	u, bot := seedUserAndBot(t, st)
	clk := newManualClock(time.Date(2026, 6, 15, 2, 0, 0, 0, time.UTC))
	runner := &stubTurnRunner{}
	svc := NewService(st, nil, runner)
	svc.SetClock(clk)
	prov := svc.NewToolProvider()

	args, err := json.Marshal(map[string]any{
		"title":       "Tokyo Morning Check",
		"instruction": "Summarize updates",
		"kind":        "daily",
		"time_of_day": "09:00",
	})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}

	// Case 1: ExecutionContext.Timezone set with nil Metadata (e.g. web-taint approval resume).
	res, err := prov.Execute(ctx, agent.ExecutionContext{
		UserID:   u.ID,
		BotID:    bot.ID,
		Timezone: "Asia/Tokyo",
		Metadata: nil,
	}, llm.ToolCall{
		ID:        "tc_tz_direct",
		Name:      "schedule_create",
		Arguments: args,
	})
	if err != nil || res.IsError {
		t.Fatalf("Execute with execCtx.Timezone failed: err=%v content=%s", err, res.Content)
	}
	var created1 struct {
		OK       bool `json:"ok"`
		Schedule struct {
			Timezone string `json:"timezone"`
		} `json:"schedule"`
	}
	if err := json.Unmarshal([]byte(res.Content), &created1); err != nil {
		t.Fatalf("unmarshal result 1: %v (raw=%s)", err, res.Content)
	}
	if created1.Schedule.Timezone != "Asia/Tokyo" {
		t.Fatalf("expected schedule timezone Asia/Tokyo from execCtx.Timezone, got %q (raw=%s)", created1.Schedule.Timezone, res.Content)
	}

	// Case 2: ExecutionContext.Timezone empty -> falls back to Metadata["timezone"].
	res2, err := prov.Execute(ctx, agent.ExecutionContext{
		UserID:   u.ID,
		BotID:    bot.ID,
		Timezone: "",
		Metadata: map[string]any{"timezone": "America/New_York"},
	}, llm.ToolCall{
		ID:        "tc_tz_meta",
		Name:      "schedule_create",
		Arguments: args,
	})
	if err != nil || res2.IsError {
		t.Fatalf("Execute with Metadata[timezone] failed: err=%v content=%s", err, res2.Content)
	}
	var created2 struct {
		OK       bool `json:"ok"`
		Schedule struct {
			Timezone string `json:"timezone"`
		} `json:"schedule"`
	}
	if err := json.Unmarshal([]byte(res2.Content), &created2); err != nil {
		t.Fatalf("unmarshal result 2: %v (raw=%s)", err, res2.Content)
	}
	if created2.Schedule.Timezone != "America/New_York" {
		t.Fatalf("expected schedule timezone America/New_York from Metadata fallback, got %q (raw=%s)", created2.Schedule.Timezone, res2.Content)
	}
}
