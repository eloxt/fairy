package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/scheduler"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// StartupRecoveryWindow bounds all startup recovery scans strictly to records updated within
	// the last 30 minutes so historical data is never mutated across restarts (docs/arch/v2.5.md §5.2.4).
	StartupRecoveryWindow   = 30 * time.Minute
	StartupApprovalStaleAge = 5 * time.Minute
	StartupSleepStaleAge    = 10 * time.Minute
	startupRecoveryBatchMax = 200
)

// StartupRecoveryReport summarizes work performed by RunStartupRecovery in strict Step 1 -> 2 -> 3 order.
type StartupRecoveryReport struct {
	FailedApprovals        int
	DeletedEmptyStreaming  int
	FailedPartialStreaming int
	ClearedActiveRuns      int
	HealedSleepRuns        int64
	ReclaimedScheduleRuns  int
	ConvergedOrphanScheds  int
	ProcessedScheduledSend int
	StepOrder              []string
}

func messageHasReceiptToolTrace(traces []protocol.ToolTraceDTO) bool {
	for _, tr := range traces {
		if tr.CapsuleMode == agent.CapsuleModeReceipt {
			return true
		}
	}
	return false
}

// RunStartupRecovery performs idempotent, 30-minute-bounded crash/restart recovery in strict order:
//   Step 1: Fail stale executing tool approvals (5m..30m) and converge stale streaming messages (<=30m)
//           based on persisted content/artifacts (empty -> delete; partial/artifacts -> failed).
//   Step 2: Strictly AFTER Step 1 finishes, clear bots.active_run_id (<=30m) and publish
//           UserEventRunFinished{Reason: RunFinishedReasonReset}.
//   Step 3: Heal interrupted sleep runs (>10m), reclaim stale schedule runs & orphan once schedules,
//           and trigger ProcessDueScheduledSends.
func RunStartupRecovery(
	ctx context.Context,
	st store.Store,
	bus realtime.RealtimeBus,
	sched *scheduler.Service,
	now time.Time,
	logger *slog.Logger,
) (StartupRecoveryReport, error) {
	var report StartupRecoveryReport
	if st == nil {
		return report, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if logger == nil {
		logger = slog.Default()
	}

	cutoff := now.Add(-StartupRecoveryWindow)

	// --- Step 1: Converge stale executing approvals & stale streaming messages ---
	report.StepOrder = append(report.StepOrder, "step1_approvals_and_streaming")

	approvalStaleBefore := now.Add(-StartupApprovalStaleAge)
	failedApps, err := st.FailStaleExecutingToolApprovalsSince(
		ctx,
		cutoff,
		approvalStaleBefore,
		"server restarted during tool execution",
		now,
		startupRecoveryBatchMax,
	)
	if err != nil {
		return report, err
	}
	for _, ap := range failedApps {
		report.FailedApprovals++
		dto := ap.ToDTO()
		raw, _ := json.Marshal(dto)
		seq, _ := st.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     ap.UserID,
			EntityType: protocol.SyncEntityApproval,
			EntityID:   ap.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    raw,
		})
		if bus != nil {
			_ = realtime.PublishUserEvent(ctx, bus, protocol.UserEventEnvelope{
				Event:     protocol.UserEventApprovalUpdated,
				UserID:    ap.UserID,
				ChangeSeq: seq,
				Data: protocol.ApprovalUpdatedEventData{
					BotID:     ap.BotID,
					MessageID: ap.MessageID,
					Approval:  dto,
				},
			})
		}
	}

	staleMsgs, err := st.ListStaleStreamingMessages(ctx, cutoff, startupRecoveryBatchMax)
	if err != nil {
		return report, err
	}
	for _, msg := range staleMsgs {
		isZeroBody := strings.TrimSpace(msg.Content) == "" &&
			!messageHasReceiptToolTrace(msg.ToolTraces) &&
			len(msg.UIBlocks) == 0 &&
			len(msg.TodoItems) == 0
		if isZeroBody {
			appMap, appErr := st.ListToolApprovalsByMessageIDs(ctx, msg.UserID, []string{msg.ID})
			qMap, qErr := st.ListToolQuestionsByMessageIDs(ctx, msg.UserID, []string{msg.ID})
			if appErr == nil && len(appMap[msg.ID]) == 0 && qErr == nil && len(qMap[msg.ID]) == 0 {
				if delErr := st.DeleteMessage(ctx, msg.UserID, msg.BotID, msg.ID); delErr == nil {
					report.DeletedEmptyStreaming++
					raw, _ := json.Marshal(map[string]string{"id": msg.ID, "bot_id": msg.BotID})
					_, _ = st.AppendSyncEvent(ctx, store.SyncEvent{
						UserID:     msg.UserID,
						EntityType: protocol.SyncEntityMessage,
						EntityID:   msg.ID,
						Op:         protocol.SyncOpDelete,
						Payload:    raw,
					})
				}
				continue
			}
		}

		msg.Status = protocol.MessageStatusFailed
		msg.UpdatedAt = now
		updated, uErr := st.UpdateMessage(ctx, msg)
		if uErr == nil {
			report.FailedPartialStreaming++
			dto := updated.ToDTO()
			raw, _ := json.Marshal(dto)
			seq, _ := st.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     updated.UserID,
				EntityType: protocol.SyncEntityMessage,
				EntityID:   updated.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    raw,
			})
			if bus != nil {
				_ = realtime.PublishUserEvent(ctx, bus, protocol.UserEventEnvelope{
					Event:     protocol.UserEventMessageCreated,
					UserID:    updated.UserID,
					ChangeSeq: seq,
					Data: protocol.MessageCreatedEventData{
						BotID:   updated.BotID,
						Message: dto,
					},
				})
			}
		}
	}

	// --- Step 2: Strictly AFTER Step 1 finishes, clear bots.active_run_id & emit reason="reset" ---
	report.StepOrder = append(report.StepOrder, "step2_clear_active_runs_reset")

	activeBots, err := st.ListBotsWithActiveRunSince(ctx, cutoff, startupRecoveryBatchMax)
	if err != nil {
		return report, err
	}
	for _, b := range activeBots {
		runID := ""
		if b.ActiveRunID != nil {
			runID = *b.ActiveRunID
		}
		if err := st.UpdateBotActiveRun(ctx, b.UserID, b.ID, nil); err != nil {
			logger.Warn("startup recovery failed to clear active_run_id", "bot_id", b.ID, "error", err)
			continue
		}
		report.ClearedActiveRuns++
		if bus != nil {
			_ = realtime.PublishUserEvent(ctx, bus, protocol.UserEventEnvelope{
				Event:  protocol.UserEventRunFinished,
				UserID: b.UserID,
				Data: protocol.RunFinishedEventData{
					BotID:  b.ID,
					RunID:  runID,
					Status: protocol.MessageStatusFailed,
					Reason: protocol.RunFinishedReasonReset,
				},
			})
		}
	}

	// --- Step 3: Heal interrupted sleep runs, reclaim schedules, trigger due scheduled sends ---
	report.StepOrder = append(report.StepOrder, "step3_sleep_and_schedules")

	if healed, hErr := st.HealInterruptedSleepRuns(ctx, now.Add(-StartupSleepStaleAge), now); hErr == nil {
		report.HealedSleepRuns = healed
	} else {
		logger.Warn("startup recovery heal interrupted sleep runs failed", "error", hErr)
	}

	if sched != nil {
		if reclaimed, converged, rErr := sched.ReclaimStaleRunsAndOrphans(ctx, now); rErr == nil {
			report.ReclaimedScheduleRuns = reclaimed
			report.ConvergedOrphanScheds = converged
		} else {
			logger.Warn("startup recovery schedule reclaim failed", "error", rErr)
		}
		if processed, _, sErr := sched.ProcessDueScheduledSends(ctx); sErr == nil {
			report.ProcessedScheduledSend = processed
		} else {
			logger.Warn("startup recovery process due scheduled sends failed", "error", sErr)
		}
	}

	logger.Info("startup recovery finished",
		"failed_approvals", report.FailedApprovals,
		"deleted_empty_streaming", report.DeletedEmptyStreaming,
		"failed_partial_streaming", report.FailedPartialStreaming,
		"cleared_active_runs", report.ClearedActiveRuns,
		"healed_sleep_runs", report.HealedSleepRuns,
		"reclaimed_schedule_runs", report.ReclaimedScheduleRuns,
		"converged_orphan_schedules", report.ConvergedOrphanScheds,
		"processed_scheduled_sends", report.ProcessedScheduledSend,
	)
	return report, nil
}
