package app_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestStartupRecovery_30MinWindow_3StepOrder_AndResetBroadcast(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	defer bus.Close()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	user, err := st.CreateUser(ctx, store.User{
		ID:           uuid.NewString(),
		Email:        "recover@fairy.local",
		Nickname:     "RecoverUser",
		PasswordHash: "hash",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	recentRunID := uuid.NewString()
	oldRunID := uuid.NewString()

	botRecent, err := st.CreateBot(ctx, store.Bot{
		ID:          uuid.NewString(),
		UserID:      user.ID,
		Name:        "RecentBot",
		ActiveRunID: &recentRunID,
		UpdatedAt:   now.Add(-10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateBot recent: %v", err)
	}
	// CreateBot may overwrite UpdatedAt with time.Now(); set deterministic recent timestamp via UpdateBot.
	botRecent.ActiveRunID = &recentRunID
	botRecent.UpdatedAt = now.Add(-10 * time.Minute)
	botRecent, _ = st.UpdateBot(ctx, botRecent)
	_ = st.UpdateBotActiveRun(ctx, user.ID, botRecent.ID, &recentRunID)
	// MemoryStore UpdateBotActiveRun sets UpdatedAt to time.Now(), so test clock around time.Now()!
	now = time.Now().UTC()

	// Create a second bot whose active_run_id is older than 30 minutes (must be untouched!).
	botOld, err := st.CreateBot(ctx, store.Bot{
		ID:          uuid.NewString(),
		UserID:      user.ID,
		Name:        "OldBot",
		ActiveRunID: &oldRunID,
		CreatedAt:   now.Add(-45 * time.Minute),
		UpdatedAt:   now.Add(-45 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateBot old: %v", err)
	}

	// 1) Empty streaming message within 30m -> MUST be deleted.
	emptyStream, err := st.CreateMessage(ctx, store.Message{
		ID:        uuid.NewString(),
		BotID:     botRecent.ID,
		UserID:    user.ID,
		Role:      protocol.MessageRoleAssistant,
		Content:   "   ",
		Status:    protocol.MessageStatusStreaming,
		CreatedAt: now.Add(-8 * time.Minute),
		UpdatedAt: now.Add(-8 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateMessage empty: %v", err)
	}

	// 2) Partial streaming message within 30m -> MUST be marked failed (not deleted).
	partialStream, err := st.CreateMessage(ctx, store.Message{
		ID:        uuid.NewString(),
		BotID:     botRecent.ID,
		UserID:    user.ID,
		Role:      protocol.MessageRoleAssistant,
		Content:   "已经生成了一半的内容",
		Status:    protocol.MessageStatusStreaming,
		CreatedAt: now.Add(-6 * time.Minute),
		UpdatedAt: now.Add(-6 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateMessage partial: %v", err)
	}

	// 3) Streaming message older than 30m -> MUST remain untouched!
	oldStream, err := st.CreateMessage(ctx, store.Message{
		ID:        uuid.NewString(),
		BotID:     botOld.ID,
		UserID:    user.ID,
		Role:      protocol.MessageRoleAssistant,
		Content:   "old-stream",
		Status:    protocol.MessageStatusStreaming,
		CreatedAt: now.Add(-40 * time.Minute),
		UpdatedAt: now.Add(-40 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateMessage old: %v", err)
	}

	// 4) Executing tool approvals: one 10m old (in [5m, 30m] -> fail), one 40m old (>30m -> untouched).
	appRecent, err := st.CreateToolApproval(ctx, store.ToolApproval{
		ID:        uuid.NewString(),
		UserID:    user.ID,
		BotID:     botRecent.ID,
		MessageID: partialStream.ID,
		RunID:     &recentRunID,
		ToolName:  "gmail_send",
		Status:    protocol.ToolApprovalExecuting,
		ExpiresAt: now.Add(time.Hour),
		CreatedAt: now.Add(-12 * time.Minute),
		UpdatedAt: now.Add(-12 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateToolApproval recent: %v", err)
	}
	appOld, err := st.CreateToolApproval(ctx, store.ToolApproval{
		ID:        uuid.NewString(),
		UserID:    user.ID,
		BotID:     botOld.ID,
		MessageID: oldStream.ID,
		RunID:     &oldRunID,
		ToolName:  "gmail_send",
		Status:    protocol.ToolApprovalExecuting,
		ExpiresAt: now.Add(time.Hour),
		CreatedAt: now.Add(-40 * time.Minute),
		UpdatedAt: now.Add(-40 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateToolApproval old: %v", err)
	}

	// 5) Interrupted sleep run (>10m heartbeat stale).
	_, started, err := st.TryStartMemorySleepRun(ctx, store.MemorySleepRun{
		ID:          uuid.NewString(),
		UserID:      user.ID,
		RunDate:     "2026-12-26",
		Timezone:    "Asia/Shanghai",
		Trigger:     store.MemorySleepTriggerScheduled,
		Status:      store.MemorySleepStatusRunning,
		StartedAt:   now.Add(-20 * time.Minute),
		HeartbeatAt: now.Add(-20 * time.Minute),
		CreatedAt:   now.Add(-20 * time.Minute),
	})
	if err != nil || !started {
		t.Fatalf("TryStartMemorySleepRun: err=%v started=%v", err, started)
	}

	// Subscribe to UserEvents to assert Step 2 broadcasts Reason == "reset".
	sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(user.ID))
	if err != nil {
		t.Fatalf("Subscribe user events: %v", err)
	}
	defer func() { _ = sub.Close() }()
	evCh := sub.Messages()

	report, err := app.RunStartupRecovery(ctx, st, bus, nil, now, nil)
	if err != nil {
		t.Fatalf("RunStartupRecovery: %v", err)
	}

	// Verify exact 3-step order.
	wantOrder := []string{
		"step1_approvals_and_streaming",
		"step2_clear_active_runs_reset",
		"step3_sleep_and_schedules",
	}
	if len(report.StepOrder) != len(wantOrder) {
		t.Fatalf("unexpected StepOrder: %v", report.StepOrder)
	}
	for i := range wantOrder {
		if report.StepOrder[i] != wantOrder[i] {
			t.Fatalf("StepOrder[%d] = %q, want %q", i, report.StepOrder[i], wantOrder[i])
		}
	}

	if report.FailedApprovals != 1 {
		t.Fatalf("FailedApprovals = %d, want 1", report.FailedApprovals)
	}
	if report.DeletedEmptyStreaming != 1 {
		t.Fatalf("DeletedEmptyStreaming = %d, want 1", report.DeletedEmptyStreaming)
	}
	if report.FailedPartialStreaming != 1 {
		t.Fatalf("FailedPartialStreaming = %d, want 1", report.FailedPartialStreaming)
	}
	if report.ClearedActiveRuns != 1 {
		t.Fatalf("ClearedActiveRuns = %d, want 1", report.ClearedActiveRuns)
	}
	if report.HealedSleepRuns != 1 {
		t.Fatalf("HealedSleepRuns = %d, want 1", report.HealedSleepRuns)
	}

	// Verify empty streaming deleted & partial streaming marked failed & old streaming untouched.
	if _, err := st.GetMessageByID(ctx, user.ID, botRecent.ID, emptyStream.ID); err == nil {
		t.Fatal("expected empty streaming message to be deleted")
	}
	gotPartial, err := st.GetMessageByID(ctx, user.ID, botRecent.ID, partialStream.ID)
	if err != nil || gotPartial.Status != protocol.MessageStatusFailed {
		t.Fatalf("expected partial streaming message to be failed, err=%v status=%v", err, gotPartial.Status)
	}
	gotOldMsg, err := st.GetMessageByID(ctx, user.ID, botOld.ID, oldStream.ID)
	if err != nil || gotOldMsg.Status != protocol.MessageStatusStreaming {
		t.Fatalf("expected >30m old streaming message to remain untouched, err=%v status=%v", err, gotOldMsg.Status)
	}

	// Verify recent approval failed & >30m old approval untouched.
	gotRecentApp, _ := st.GetToolApprovalByID(ctx, user.ID, appRecent.ID)
	if gotRecentApp.Status != protocol.ToolApprovalFailed {
		t.Fatalf("expected recent executing approval to be failed, got %s", gotRecentApp.Status)
	}
	gotOldApp, _ := st.GetToolApprovalByID(ctx, user.ID, appOld.ID)
	if gotOldApp.Status != protocol.ToolApprovalExecuting {
		t.Fatalf("expected >30m executing approval to remain untouched, got %s", gotOldApp.Status)
	}

	// Verify recent bot active_run_id cleared & >30m old bot untouched.
	gotRecentBot, _ := st.GetBotByID(ctx, user.ID, botRecent.ID)
	if gotRecentBot.ActiveRunID != nil {
		t.Fatalf("expected recent bot active_run_id cleared, got %v", *gotRecentBot.ActiveRunID)
	}
	gotOldBot, _ := st.GetBotByID(ctx, user.ID, botOld.ID)
	if gotOldBot.ActiveRunID == nil || *gotOldBot.ActiveRunID != oldRunID {
		t.Fatalf("expected >30m old bot active_run_id untouched, got %v", gotOldBot.ActiveRunID)
	}

	// Verify UserEventRunFinished with Reason == "reset" was published on bus.
	foundReset := false
	deadline := time.After(500 * time.Millisecond)
drain:
	for {
		select {
		case raw := <-evCh:
			var env protocol.UserEventEnvelope
			if json.Unmarshal(raw, &env) == nil && env.Event == protocol.UserEventRunFinished {
				b, _ := json.Marshal(env.Data)
				var d protocol.RunFinishedEventData
				if json.Unmarshal(b, &d) == nil && d.BotID == botRecent.ID && d.Reason == protocol.RunFinishedReasonReset {
					foundReset = true
					break drain
				}
			}
		case <-deadline:
			break drain
		}
	}
	if !foundReset {
		t.Fatal("expected UserEventRunFinished with reason='reset' to be published for recovered bot")
	}
}
