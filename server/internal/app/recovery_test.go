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
	// MemoryStore UpdateBotActiveRun sets UpdatedAt to time.Now(), so advance recovery clock by 3m
	// so botRecent is stale (>= StartupRecoveryStaleAge = 2m) while still inside the 30m window.
	now = time.Now().UTC().Add(3 * time.Minute)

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

	cache := realtime.NewMemoryStateCache()
	defer cache.Close()

	report, err := app.RunStartupRecovery(ctx, st, bus, cache, nil, now, nil)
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

func TestStartupRecovery_Round1Hardening_FreshLockedPaginationAdvisoryLockAndGhostRealtime(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	defer bus.Close()
	cache := realtime.NewMemoryStateCache()
	defer cache.Close()

	user, err := st.CreateUser(ctx, store.User{
		ID:           uuid.NewString(),
		Email:        "hardening@fairy.local",
		Nickname:     "HardenUser",
		PasswordHash: "hash",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	baseNow := time.Now().UTC()

	// 1. Fresh (<2m) active run + streaming message must NOT be killed during rolling deploys.
	freshRunID := uuid.NewString()
	freshBot, _ := st.CreateBot(ctx, store.Bot{ID: uuid.NewString(), UserID: user.ID, Name: "FreshBot"})
	_ = st.UpdateBotActiveRun(ctx, user.ID, freshBot.ID, &freshRunID)
	freshMsg, _ := st.CreateMessage(ctx, store.Message{
		ID:        uuid.NewString(),
		BotID:     freshBot.ID,
		UserID:    user.ID,
		Role:      protocol.MessageRoleAssistant,
		Content:   "still streaming",
		Status:    protocol.MessageStatusStreaming,
		CreatedAt: baseNow.Add(2*time.Minute + 30*time.Second),
		UpdatedAt: baseNow.Add(2*time.Minute + 30*time.Second),
	})

	// 2. Stale (>=2m) active run + streaming message WITH live StateCache lock must NOT be killed.
	lockedRunID := uuid.NewString()
	lockedBot, _ := st.CreateBot(ctx, store.Bot{ID: uuid.NewString(), UserID: user.ID, Name: "LockedBot"})
	_ = st.UpdateBotActiveRun(ctx, user.ID, lockedBot.ID, &lockedRunID)
	lockedMsg, _ := st.CreateMessage(ctx, store.Message{
		ID:        uuid.NewString(),
		BotID:     lockedBot.ID,
		UserID:    user.ID,
		Role:      protocol.MessageRoleAssistant,
		Content:   "active on sibling replica",
		Status:    protocol.MessageStatusStreaming,
		CreatedAt: baseNow.Add(-5 * time.Minute),
		UpdatedAt: baseNow.Add(-5 * time.Minute),
	})
	if ok, err := cache.AcquireBotRunLock(ctx, lockedBot.ID, lockedRunID, 5*time.Minute); err != nil || !ok {
		t.Fatalf("AcquireBotRunLock lockedBot: ok=%v err=%v", ok, err)
	}

	// 3. Stale (>=2m) unlocked orphan bot + 215 stale empty streaming messages (>200 pagination batch).
	orphanRunID := uuid.NewString()
	orphanBot, _ := st.CreateBot(ctx, store.Bot{ID: uuid.NewString(), UserID: user.ID, Name: "OrphanBot"})
	_ = st.UpdateBotActiveRun(ctx, user.ID, orphanBot.ID, &orphanRunID)
	var firstGhostID string
	for i := 0; i < 215; i++ {
		m, err := st.CreateMessage(ctx, store.Message{
			ID:        uuid.NewString(),
			BotID:     orphanBot.ID,
			UserID:    user.ID,
			Role:      protocol.MessageRoleAssistant,
			Content:   "",
			Status:    protocol.MessageStatusStreaming,
			CreatedAt: baseNow.Add(-6 * time.Minute),
			UpdatedAt: baseNow.Add(-6 * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateMessage %d: %v", i, err)
		}
		if i == 0 {
			firstGhostID = m.ID
		}
	}

	// Keep freshBot UpdatedAt fresh relative to recoveryNow while lockedBot & orphanBot are 3m stale.
	recoveryNow := baseNow.Add(3 * time.Minute)
	// Refresh freshBot timestamp to 30s before recoveryNow using UpdateBot.
	gotFreshBot, _ := st.GetBotByID(ctx, user.ID, freshBot.ID)
	gotFreshBot.UpdatedAt = recoveryNow.Add(-30 * time.Second)
	// UpdateBot overwrites UpdatedAt to time.Now(), so instead create freshBot at baseNow+2m30s via CreateBot directly.
	freshRunID2 := uuid.NewString()
	freshBot2, _ := st.CreateBot(ctx, store.Bot{
		ID:          uuid.NewString(),
		UserID:      user.ID,
		Name:        "FreshBot2",
		ActiveRunID: &freshRunID2,
		CreatedAt:   recoveryNow.Add(-30 * time.Second),
		UpdatedAt:   recoveryNow.Add(-30 * time.Second),
	})
	_ = st.UpdateBotActiveRun(ctx, user.ID, freshBot.ID, nil) // clear helper bot

	// 4. Advisory lock mutual exclusion: while held, RunStartupRecovery must skip cleanly.
	releaseHeld, acquired, err := st.TryAcquireStartupRecoveryLock(ctx)
	if err != nil || !acquired {
		t.Fatalf("TryAcquireStartupRecoveryLock: acquired=%v err=%v", acquired, err)
	}
	skippedRep, err := app.RunStartupRecovery(ctx, st, bus, cache, nil, recoveryNow, nil)
	if err != nil {
		t.Fatalf("RunStartupRecovery while locked: %v", err)
	}
	if !skippedRep.SkippedDueToLock || skippedRep.DeletedEmptyStreaming != 0 || skippedRep.ClearedActiveRuns != 0 {
		t.Fatalf("expected skipped recovery while advisory lock held, got %+v", skippedRep)
	}
	releaseHeld(ctx)

	// Subscribe to UserEvents to verify empty streaming deletion publishes realtime ghost purge event.
	sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(user.ID))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	// 5. Run real recovery after advisory lock is released.
	rep, err := app.RunStartupRecovery(ctx, st, bus, cache, nil, recoveryNow, nil)
	if err != nil {
		t.Fatalf("RunStartupRecovery: %v", err)
	}
	if rep.SkippedDueToLock {
		t.Fatal("recovery should not be skipped after advisory lock released")
	}
	if rep.DeletedEmptyStreaming != 215 {
		t.Fatalf("DeletedEmptyStreaming = %d, want 215 (pagination loop must drain >200 rows)", rep.DeletedEmptyStreaming)
	}
	if rep.ClearedActiveRuns != 1 {
		t.Fatalf("ClearedActiveRuns = %d, want 1 (only orphanBot)", rep.ClearedActiveRuns)
	}
	if rep.SkippedActiveLockedRuns < 2 {
		t.Fatalf("SkippedActiveLockedRuns = %d, want >= 2 (lockedMsg + lockedBot)", rep.SkippedActiveLockedRuns)
	}

	// Fresh (<2m) bot & message must remain untouched.
	gotFreshBot2, _ := st.GetBotByID(ctx, user.ID, freshBot2.ID)
	if gotFreshBot2.ActiveRunID == nil || *gotFreshBot2.ActiveRunID != freshRunID2 {
		t.Fatalf("fresh (<2m) active_run_id must NOT be cleared, got %v", gotFreshBot2.ActiveRunID)
	}
	gotFreshMsg, _ := st.GetMessageByID(ctx, user.ID, freshBot.ID, freshMsg.ID)
	if gotFreshMsg.Status != protocol.MessageStatusStreaming {
		t.Fatalf("fresh (<2m) streaming message must NOT be touched, got %s", gotFreshMsg.Status)
	}

	// Live-locked sibling bot & message must remain untouched.
	gotLockedBot, _ := st.GetBotByID(ctx, user.ID, lockedBot.ID)
	if gotLockedBot.ActiveRunID == nil || *gotLockedBot.ActiveRunID != lockedRunID {
		t.Fatalf("live-locked sibling active_run_id must NOT be cleared, got %v", gotLockedBot.ActiveRunID)
	}
	gotLockedMsg, _ := st.GetMessageByID(ctx, user.ID, lockedBot.ID, lockedMsg.ID)
	if gotLockedMsg.Status != protocol.MessageStatusStreaming {
		t.Fatalf("live-locked sibling streaming message must NOT be touched, got %s", gotLockedMsg.Status)
	}

	// Orphan bot must be cleared and ghost deletion must have emitted a realtime UserEventMessageCreated.
	gotOrphanBot, _ := st.GetBotByID(ctx, user.ID, orphanBot.ID)
	if gotOrphanBot.ActiveRunID != nil {
		t.Fatalf("orphan bot active_run_id must be cleared, got %v", *gotOrphanBot.ActiveRunID)
	}
	if _, err := st.GetMessageByID(ctx, user.ID, orphanBot.ID, firstGhostID); err == nil {
		t.Fatal("expected ghost streaming message to be deleted")
	}

	gotGhostRealtime := false
	deadline := time.After(500 * time.Millisecond)
drainGhost:
	for {
		select {
		case raw := <-sub.Messages():
			var env protocol.UserEventEnvelope
			if json.Unmarshal(raw, &env) == nil && env.Event == protocol.UserEventMessageCreated && env.ChangeSeq > 0 {
				b, _ := json.Marshal(env.Data)
				var d protocol.MessageCreatedEventData
				if json.Unmarshal(b, &d) == nil && d.BotID == orphanBot.ID && d.Message.Status == protocol.MessageStatusFailed && d.Message.Content == "" {
					gotGhostRealtime = true
					break drainGhost
				}
			}
		case <-deadline:
			break drainGhost
		}
	}
	if !gotGhostRealtime {
		t.Fatal("expected realtime UserEventMessageCreated ghost-purge notification when empty streaming message is deleted")
	}
}

func TestStartupRecovery_R1P2_6_TodoOnlyStaleMessageDeletedAsZeroBody(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	defer bus.Close()
	cache := realtime.NewMemoryStateCache()
	defer cache.Close()

	user, err := st.CreateUser(ctx, store.User{
		ID:           uuid.NewString(),
		Email:        "todo-ghost@fairy.local",
		Nickname:     "GhostUser",
		PasswordHash: "hash",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	bot, err := st.CreateBot(ctx, store.Bot{ID: uuid.NewString(), UserID: user.ID, Name: "GhostBot"})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	now := time.Now().UTC()
	staleAt := now.Add(-10 * time.Minute)
	todoGhost, err := st.CreateMessage(ctx, store.Message{
		ID:      uuid.NewString(),
		BotID:   bot.ID,
		UserID:  user.ID,
		Role:    protocol.MessageRoleAssistant,
		Content: "",
		Status:  protocol.MessageStatusStreaming,
		TodoItems: []protocol.TodoItemDTO{
			{ID: "t1", Title: "Legacy todo", Status: protocol.TodoStatusInProgress},
		},
		UIBlocks: []protocol.UIBlockDTO{
			{BlockID: "b-todo", Type: protocol.UIBlockType(" TODO "), Title: "Legacy Todo Block"},
		},
		CreatedAt: staleAt,
		UpdatedAt: staleAt,
	})
	if err != nil {
		t.Fatalf("CreateMessage todoGhost: %v", err)
	}

	chartMsg, err := st.CreateMessage(ctx, store.Message{
		ID:      uuid.NewString(),
		BotID:   bot.ID,
		UserID:  user.ID,
		Role:    protocol.MessageRoleAssistant,
		Content: "",
		Status:  protocol.MessageStatusStreaming,
		UIBlocks: []protocol.UIBlockDTO{
			{BlockID: "b-chart", Type: protocol.UIBlockTypeChart, Title: "Real Chart"},
		},
		CreatedAt: staleAt,
		UpdatedAt: staleAt,
	})
	if err != nil {
		t.Fatalf("CreateMessage chartMsg: %v", err)
	}

	rep, err := app.RunStartupRecovery(ctx, st, bus, cache, nil, now, nil)
	if err != nil {
		t.Fatalf("RunStartupRecovery: %v", err)
	}
	if rep.DeletedEmptyStreaming != 1 {
		t.Fatalf("expected legacy todo-only stale streaming message deleted as zero-body, got %+v", rep)
	}
	if _, err := st.GetMessageByID(ctx, user.ID, bot.ID, todoGhost.ID); err == nil {
		t.Fatalf("expected todo-only ghost message %s to be deleted", todoGhost.ID)
	}
	gotChart, err := st.GetMessageByID(ctx, user.ID, bot.ID, chartMsg.ID)
	if err != nil || gotChart.Status != protocol.MessageStatusFailed {
		t.Fatalf("expected real chart stale message preserved as failed, got msg=%+v err=%v", gotChart, err)
	}
}
