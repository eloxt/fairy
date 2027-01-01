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
	StartupRecoveryStaleAge = 2 * time.Minute
	StartupApprovalStaleAge = 5 * time.Minute
	StartupSleepStaleAge    = 10 * time.Minute
	startupRecoveryBatchMax = 200
	startupRecoveryMaxPages = 50
)

// StartupRecoveryReport summarizes work performed by RunStartupRecovery in strict Step 1 -> 2 -> 3 order.
type StartupRecoveryReport struct {
	SkippedDueToLock        bool
	SkippedActiveLockedRuns int
	FailedApprovals         int
	DeletedEmptyStreaming   int
	FailedPartialStreaming  int
	ClearedActiveRuns       int
	HealedSleepRuns         int64
	ReclaimedScheduleRuns   int
	ConvergedOrphanScheds   int
	ProcessedScheduledSend  int
	StepOrder               []string
}

func messageHasReceiptToolTrace(traces []protocol.ToolTraceDTO) bool {
	for _, tr := range traces {
		if tr.CapsuleMode == agent.CapsuleModeReceipt {
			return true
		}
	}
	return false
}

// botHasLiveRunLock checks whether a bot currently holds an active single-flight lock in StateCache
// (e.g. a healthy sibling instance during rolling deploy). On cache read error, fails safe (true)
// so a transient Redis error never kills a live sibling run.
func botHasLiveRunLock(ctx context.Context, cache realtime.StateCache, botID, expectedRunID string) bool {
	if cache == nil || strings.TrimSpace(botID) == "" {
		return false
	}
	holder, ok, err := cache.GetBotRunLock(ctx, botID)
	if err != nil {
		return true
	}
	if !ok || strings.TrimSpace(holder) == "" {
		return false
	}
	if expectedRunID == "" {
		return true
	}
	return holder == expectedRunID
}

// RunStartupRecovery performs idempotent, advisory-locked, 30-minute-bounded crash/restart recovery
// in strict order:
//   Step 1: Fail stale executing tool approvals (5m..30m) and converge stale streaming messages (2m..30m,
//           skipping bots with a live StateCache run lock) via conditional SQL mutations
//           (empty -> delete + sync/realtime purge; partial/artifacts -> failed).
//   Step 2: Strictly AFTER Step 1 finishes, clear stale bots.active_run_id (2m..30m, skipping live-locked
//           runs) via conditional active_run_id WHERE guard, release any stale cache lock, and publish
//           UserEventRunFinished{Reason: RunFinishedReasonReset}.
//   Step 3: Heal interrupted sleep runs (>10m), reclaim stale schedule runs & orphan once schedules,
//           and trigger ProcessDueScheduledSends.
func RunStartupRecovery(
	ctx context.Context,
	st store.Store,
	bus realtime.RealtimeBus,
	cache realtime.StateCache,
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

	releaseLock, acquired, err := st.TryAcquireStartupRecoveryLock(ctx)
	if err != nil {
		return report, err
	}
	if !acquired {
		report.SkippedDueToLock = true
		logger.Info("startup recovery skipped: advisory lock already held by another instance")
		return report, nil
	}
	defer releaseLock(context.Background())

	cutoff := now.Add(-StartupRecoveryWindow)
	staleBefore := now.Add(-StartupRecoveryStaleAge)

	// --- Step 1: Converge stale executing approvals & stale streaming messages ---
	report.StepOrder = append(report.StepOrder, "step1_approvals_and_streaming")

	approvalStaleBefore := now.Add(-StartupApprovalStaleAge)
	for page := 0; page < startupRecoveryMaxPages; page++ {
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
		if len(failedApps) < startupRecoveryBatchMax {
			break
		}
	}

	skippedMsgs := make(map[string]struct{})
	for page := 0; page < startupRecoveryMaxPages; page++ {
		staleMsgs, err := st.ListStaleStreamingMessages(ctx, cutoff, staleBefore, startupRecoveryBatchMax)
		if err != nil {
			return report, err
		}
		if len(staleMsgs) == 0 {
			break
		}
		progressed := 0
		for _, msg := range staleMsgs {
			if _, seen := skippedMsgs[msg.ID]; seen {
				continue
			}
			if botHasLiveRunLock(ctx, cache, msg.BotID, "") {
				skippedMsgs[msg.ID] = struct{}{}
				report.SkippedActiveLockedRuns++
				continue
			}

			hasNonTodoUIBlocks := false
			for _, blk := range msg.UIBlocks {
				if !strings.EqualFold(strings.TrimSpace(string(blk.Type)), "todo") {
					hasNonTodoUIBlocks = true
					break
				}
			}
			isZeroBody := strings.TrimSpace(msg.Content) == "" &&
				!messageHasReceiptToolTrace(msg.ToolTraces) &&
				!hasNonTodoUIBlocks
			if isZeroBody {
				appMap, appErr := st.ListToolApprovalsByMessageIDs(ctx, msg.UserID, []string{msg.ID})
				qMap, qErr := st.ListToolQuestionsByMessageIDs(ctx, msg.UserID, []string{msg.ID})
				bhMap, bhErr := st.ListBrowserHandoffsByMessageIDs(ctx, msg.UserID, []string{msg.ID})
				if appErr == nil && len(appMap[msg.ID]) == 0 && qErr == nil && len(qMap[msg.ID]) == 0 && bhErr == nil && len(bhMap[msg.ID]) == 0 {
					deleted, delErr := st.DeleteStreamingMessageIfEmpty(ctx, msg.UserID, msg.BotID, msg.ID)
					if delErr == nil && deleted {
						progressed++
						report.DeletedEmptyStreaming++
						raw, _ := json.Marshal(map[string]string{"id": msg.ID, "bot_id": msg.BotID})
						seq, _ := st.AppendSyncEvent(ctx, store.SyncEvent{
							UserID:     msg.UserID,
							EntityType: protocol.SyncEntityMessage,
							EntityID:   msg.ID,
							Op:         protocol.SyncOpDelete,
							Payload:    raw,
						})
						// Notify online clients immediately so ghost empty placeholders vanish without waiting for reconnect.
						if bus != nil {
							ghostDTO := msg.ToDTO()
							ghostDTO.Content = ""
							ghostDTO.Status = protocol.MessageStatusFailed
							_ = realtime.PublishUserEvent(ctx, bus, protocol.UserEventEnvelope{
								Event:     protocol.UserEventMessageCreated,
								UserID:    msg.UserID,
								ChangeSeq: seq,
								Data: protocol.MessageCreatedEventData{
									BotID:   msg.BotID,
									Message: ghostDTO,
								},
							})
						}
					} else {
						skippedMsgs[msg.ID] = struct{}{}
					}
					continue
				}
			}

			updated, ok, uErr := st.FailStreamingMessageIfStreaming(ctx, msg.UserID, msg.BotID, msg.ID, now)
			if uErr == nil && ok {
				progressed++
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
			} else {
				skippedMsgs[msg.ID] = struct{}{}
			}
		}
		if len(staleMsgs) < startupRecoveryBatchMax || progressed == 0 {
			break
		}
	}

	// --- Step 2: Strictly AFTER Step 1 finishes, clear bots.active_run_id & emit reason="reset" ---
	report.StepOrder = append(report.StepOrder, "step2_clear_active_runs_reset")

	skippedBots := make(map[string]struct{})
	for page := 0; page < startupRecoveryMaxPages; page++ {
		activeBots, err := st.ListBotsWithActiveRunSince(ctx, cutoff, staleBefore, startupRecoveryBatchMax)
		if err != nil {
			return report, err
		}
		if len(activeBots) == 0 {
			break
		}
		progressed := 0
		for _, b := range activeBots {
			if _, seen := skippedBots[b.ID]; seen {
				continue
			}
			runID := ""
			if b.ActiveRunID != nil {
				runID = *b.ActiveRunID
			}
			if runID == "" {
				skippedBots[b.ID] = struct{}{}
				continue
			}
			if botHasLiveRunLock(ctx, cache, b.ID, runID) {
				skippedBots[b.ID] = struct{}{}
				report.SkippedActiveLockedRuns++
				continue
			}
			cleared, err := st.ClearBotActiveRunIfMatch(ctx, b.UserID, b.ID, runID, now)
			if err != nil {
				logger.Warn("startup recovery failed to clear active_run_id", "bot_id", b.ID, "error", err)
				skippedBots[b.ID] = struct{}{}
				continue
			}
			if !cleared {
				skippedBots[b.ID] = struct{}{}
				continue
			}
			progressed++
			report.ClearedActiveRuns++
			if cache != nil {
				_ = cache.ReleaseBotRunLock(ctx, b.ID, runID)
			}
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
		if len(activeBots) < startupRecoveryBatchMax || progressed == 0 {
			break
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
		"skipped_active_locked_runs", report.SkippedActiveLockedRuns,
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
