package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/push"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	dueBatchSize                   = 20
	maxBusyBackoffWait             = 10 * time.Minute
	DefaultStaleScheduleRunTimeout = 10 * time.Minute
	detachedPersistTimeout         = 10 * time.Second
)

func detachedPersistCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), detachedPersistTimeout)
}

var busyBackoffDelays = []time.Duration{
	15 * time.Second,
	30 * time.Second,
	60 * time.Second,
}

func busyBackoffDelay(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(busyBackoffDelays) {
		return busyBackoffDelays[len(busyBackoffDelays)-1]
	}
	return busyBackoffDelays[attempt]
}

// Run starts the two-phase proactive scheduler loop until ctx is canceled (zero goroutine leaks).
func (s *Service) Run(ctx context.Context) {
	scanInterval, queueInterval := s.getIntervals()

	scanTicker := time.NewTicker(scanInterval)
	defer scanTicker.Stop()

	queueTicker := time.NewTicker(queueInterval)
	defer queueTicker.Stop()

	sendInterval := DefaultScheduledSendInterval
	scheduledSendTicker := time.NewTicker(sendInterval)
	defer scheduledSendTicker.Stop()

	// Run an immediate initial pass on startup so recently missed reminders & due scheduled sends are caught up right away.
	if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
		slog.Warn("scheduler initial tick failed", "error", err)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-scanTicker.C:
			if _, err := s.ScanDueSchedules(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("scheduler scan due schedules failed", "error", err)
			}
		case <-queueTicker.C:
			if _, err := s.ProcessQueuedRuns(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("scheduler process queued runs failed", "error", err)
			}
		case <-scheduledSendTicker.C:
			_, hasHolding, err := s.ProcessDueScheduledSends(ctx)
			if err != nil && ctx.Err() == nil {
				slog.Warn("scheduler process due scheduled sends failed", "error", err)
			}
			wantInterval := DefaultScheduledSendInterval
			if hasHolding {
				wantInterval = HoldingScheduledSendInterval
			}
			if wantInterval != sendInterval {
				sendInterval = wantInterval
				scheduledSendTicker.Reset(sendInterval)
			}
		}
	}
}

// SetPushDispatcher attaches the asynchronous mobile push dispatcher for schedule_triggered events.
func (s *Service) SetPushDispatcher(d *push.Dispatcher) {
	s.cfgMu.Lock()
	s.pushDispatcher = d
	s.cfgMu.Unlock()
}

func (s *Service) getPushDispatcher() *push.Dispatcher {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.pushDispatcher
}

// Tick executes one full Phase A (due scan) + Phase B (queued run execution) + one-shot scheduled send pass deterministically.
func (s *Service) Tick(ctx context.Context) error {
	if _, err := s.ScanDueSchedules(ctx); err != nil {
		return err
	}
	if _, err := s.ProcessQueuedRuns(ctx); err != nil {
		return err
	}
	_, _, err := s.ProcessDueScheduledSends(ctx)
	return err
}

// ScanDueSchedules executes Phase A:
// claims due active schedules, atomically inserts idempotent schedule_runs keyed by (schedule_id, window_key),
// applies the PM-approved catch-up / missed-window policy, and advances next_run_at.
func (s *Service) ScanDueSchedules(ctx context.Context) (int, error) {
	now := s.now()
	policy := s.GetPolicy(ctx)
	catchupWindow := time.Duration(policy.CatchupWindowMinutes) * time.Minute
	onceLateNoticeMax := time.Duration(policy.OnceLateNoticeMaxHours) * time.Hour

	type lateNoticePending struct {
		schedule store.Schedule
		bot      store.Bot
		run      store.ScheduleRun
		dueAt    time.Time
	}
	type updatedEvent struct {
		userID    string
		botID     string
		schedID   string
		dto       store.ScheduleDTOV25
		changeSeq int64
	}
	type staleOnceCompletion struct {
		scheduleID          string
		userID              string
		dueAt               time.Time
		lastError           string
		requireInactiveUser bool
	}

	var (
		processed            int
		lateNotices          []lateNoticePending
		updatedEvts          []updatedEvent
		staleOnceCompletions []staleOnceCompletion
	)

	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		dueList, txErr := tx.ListDueSchedules(ctx, now, dueBatchSize)
		if txErr != nil {
			return txErr
		}
		for _, sc := range dueList {
			if sc.NextRunAt == nil {
				continue
			}
			dueAt := sc.NextRunAt.UTC()

			// Verify account is active and bot still exists.
			u, uErr := tx.GetUserByID(ctx, sc.UserID)
			if uErr != nil || u.Status != protocol.UserStatusActive {
				// Skip disabled/pending/deleted users without consuming LLM quota.
				if sc.Kind == protocol.ScheduleKindOnce {
					staleOnceCompletions = append(staleOnceCompletions, staleOnceCompletion{
						scheduleID:          sc.ID,
						userID:              sc.UserID,
						dueAt:               dueAt,
						requireInactiveUser: true,
					})
				} else if next, calcErr := ComputeNextRun(scheduleToSpec(sc), now); calcErr == nil {
					sc.NextRunAt = &next
					sc.UpdatedAt = now
					_, _ = tx.UpdateSchedule(ctx, sc)
				}
				continue
			}
			bot, bErr := tx.GetBotByID(ctx, sc.UserID, sc.BotID)
			if bErr != nil || bot.DeletedAt != nil {
				sc.Status = protocol.ScheduleStatusDeleted
				sc.NextRunAt = nil
				sc.UpdatedAt = now
				_, _ = tx.UpdateSchedule(ctx, sc)
				continue
			}

			wk := WindowKey(sc.Kind, dueAt, sc.Timezone)
			lag := now.Sub(dueAt)

			switch {
			case lag <= catchupWindow:
				// Within catch-up window (<= 15m): atomically queue for execution once.
				_, created, runErr := tx.TryCreateScheduleRun(ctx, store.ScheduleRun{
					ID:           uuid.NewString(),
					ScheduleID:   sc.ID,
					UserID:       sc.UserID,
					BotID:        sc.BotID,
					WindowKey:    wk,
					ScheduledFor: dueAt,
					Status:       protocol.ScheduleRunStatusQueued,
					CreatedAt:    now,
					UpdatedAt:    now,
				})
				if runErr != nil {
					return runErr
				}
				if !created {
					// Duplicate (schedule_id, window_key) conflict: skip triggering, but advance next_run_at
					// so ListDueSchedules does not hot-loop on an already-recorded window.
					if sc.Kind == protocol.ScheduleKindOnce {
						sc.NextRunAt = nil
					} else {
						base := now
						if dueAt.After(base) {
							base = dueAt
						}
						if next, calcErr := ComputeNextRun(scheduleToSpec(sc), base); calcErr == nil {
							sc.NextRunAt = &next
						}
					}
					sc.UpdatedAt = now
					_, _ = tx.UpdateSchedule(ctx, sc)
					continue
				}
				processed++
				if sc.Kind == protocol.ScheduleKindOnce {
					sc.NextRunAt = nil
				} else {
					base := now
					if dueAt.After(base) {
						base = dueAt
					}
					next, calcErr := ComputeNextRun(scheduleToSpec(sc), base)
					if calcErr != nil {
						return calcErr
					}
					sc.NextRunAt = &next
				}
				sc.UpdatedAt = now
				saved, upErr := tx.UpdateSchedule(ctx, sc)
				if upErr != nil {
					return upErr
				}
				dto := enrichScheduleDTOV25WithBot(saved, &bot)
				raw, _ := json.Marshal(dto)
				seq, seqErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
					UserID:     saved.UserID,
					EntityType: protocol.SyncEntitySchedule,
					EntityID:   saved.ID,
					Op:         protocol.SyncOpUpsert,
					Payload:    raw,
				})
				if seqErr != nil {
					return seqErr
				}
				updatedEvts = append(updatedEvts, updatedEvent{
					userID: saved.UserID, botID: saved.BotID, schedID: saved.ID, dto: dto, changeSeq: seq,
				})

			case sc.Kind != protocol.ScheduleKindOnce:
				// Recurring task missed by > 15m: record skipped run and advance directly to next future slot (no storm).
				fin := now
				_, created, runErr := tx.TryCreateScheduleRun(ctx, store.ScheduleRun{
					ID:           uuid.NewString(),
					ScheduleID:   sc.ID,
					UserID:       sc.UserID,
					BotID:        sc.BotID,
					WindowKey:    wk,
					ScheduledFor: dueAt,
					Status:       protocol.ScheduleRunStatusSkipped,
					ErrorMessage: "missed_catchup_window",
					FinishedAt:   &fin,
					CreatedAt:    now,
					UpdatedAt:    now,
				})
				if runErr != nil {
					return runErr
				}
				if !created {
					if next, calcErr := ComputeNextRun(scheduleToSpec(sc), now); calcErr == nil {
						sc.NextRunAt = &next
						sc.UpdatedAt = now
						_, _ = tx.UpdateSchedule(ctx, sc)
					}
					continue
				}
				processed++
				next, calcErr := ComputeNextRun(scheduleToSpec(sc), now)
				if calcErr != nil {
					return calcErr
				}
				sc.NextRunAt = &next
				sc.UpdatedAt = now
				saved, upErr := tx.UpdateSchedule(ctx, sc)
				if upErr != nil {
					return upErr
				}
				dto := enrichScheduleDTOV25WithBot(saved, &bot)
				raw, _ := json.Marshal(dto)
				seq, seqErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
					UserID:     saved.UserID,
					EntityType: protocol.SyncEntitySchedule,
					EntityID:   saved.ID,
					Op:         protocol.SyncOpUpsert,
					Payload:    raw,
				})
				if seqErr != nil {
					return seqErr
				}
				updatedEvts = append(updatedEvts, updatedEvent{
					userID: saved.UserID, botID: saved.BotID, schedID: saved.ID, dto: dto, changeSeq: seq,
				})

			case lag <= onceLateNoticeMax:
				// PM decision (15m < delta <= 24h for once):
				// DO NOT invoke LLM or any external tool/write! Insert a gentle late notice directly into the timeline.
				fin := now
				runRow, created, runErr := tx.TryCreateScheduleRun(ctx, store.ScheduleRun{
					ID:           uuid.NewString(),
					ScheduleID:   sc.ID,
					UserID:       sc.UserID,
					BotID:        sc.BotID,
					WindowKey:    wk,
					ScheduledFor: dueAt,
					Status:       protocol.ScheduleRunStatusLateNoticed,
					ErrorMessage: "late_noticed_after_downtime",
					FinishedAt:   &fin,
					CreatedAt:    now,
					UpdatedAt:    now,
				})
				if runErr != nil {
					return runErr
				}
				if !created {
					staleOnceCompletions = append(staleOnceCompletions, staleOnceCompletion{
						scheduleID: sc.ID,
						userID:     sc.UserID,
						dueAt:      dueAt,
						lastError:  "late_noticed_after_downtime",
					})
					continue
				}
				processed++
				lastAt := now
				sc.Status = protocol.ScheduleStatusCompleted
				sc.NextRunAt = nil
				sc.LastRunAt = &lastAt
				sc.LastError = "late_noticed_after_downtime"
				sc.UpdatedAt = now
				saved, upErr := tx.UpdateSchedule(ctx, sc)
				if upErr != nil {
					return upErr
				}
				dto := enrichScheduleDTOV25WithBot(saved, &bot)
				raw, _ := json.Marshal(dto)
				seq, seqErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
					UserID:     saved.UserID,
					EntityType: protocol.SyncEntitySchedule,
					EntityID:   saved.ID,
					Op:         protocol.SyncOpUpsert,
					Payload:    raw,
				})
				if seqErr != nil {
					return seqErr
				}
				updatedEvts = append(updatedEvts, updatedEvent{
					userID: saved.UserID, botID: saved.BotID, schedID: saved.ID, dto: dto, changeSeq: seq,
				})
				lateNotices = append(lateNotices, lateNoticePending{
					schedule: saved,
					bot:      bot,
					run:      runRow,
					dueAt:    dueAt,
				})

			default:
				// PM decision (delta > 24h for once): silently mark completed & run skipped to prevent spam.
				fin := now
				_, created, runErr := tx.TryCreateScheduleRun(ctx, store.ScheduleRun{
					ID:           uuid.NewString(),
					ScheduleID:   sc.ID,
					UserID:       sc.UserID,
					BotID:        sc.BotID,
					WindowKey:    wk,
					ScheduledFor: dueAt,
					Status:       protocol.ScheduleRunStatusSkipped,
					ErrorMessage: "missed_over_24h",
					FinishedAt:   &fin,
					CreatedAt:    now,
					UpdatedAt:    now,
				})
				if runErr != nil {
					return runErr
				}
				if !created {
					staleOnceCompletions = append(staleOnceCompletions, staleOnceCompletion{
						scheduleID: sc.ID,
						userID:     sc.UserID,
						dueAt:      dueAt,
						lastError:  "missed_over_24h",
					})
					continue
				}
				processed++
				sc.Status = protocol.ScheduleStatusCompleted
				sc.NextRunAt = nil
				sc.LastError = "missed_over_24h"
				sc.UpdatedAt = now
				saved, upErr := tx.UpdateSchedule(ctx, sc)
				if upErr != nil {
					return upErr
				}
				dto := enrichScheduleDTOV25WithBot(saved, &bot)
				raw, _ := json.Marshal(dto)
				seq, seqErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
					UserID:     saved.UserID,
					EntityType: protocol.SyncEntitySchedule,
					EntityID:   saved.ID,
					Op:         protocol.SyncOpUpsert,
					Payload:    raw,
				})
				if seqErr != nil {
					return seqErr
				}
				updatedEvts = append(updatedEvts, updatedEvent{
					userID: saved.UserID, botID: saved.BotID, schedID: saved.ID, dto: dto, changeSeq: seq,
				})
			}
		}
		return nil
	})
	if err != nil {
		return processed, err
	}

	// Complete any defensively matched inactive-user or duplicate-window expired `once` schedules
	// under the per-user schedule lock (consistent lock order, never overwriting concurrent deletes or reschedules).
	for _, item := range staleOnceCompletions {
		var (
			ev  updatedEvent
			hit bool
		)
		compErr := s.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
			if lockErr := tx.AcquireUserScheduleLock(txCtx, item.userID); lockErr != nil {
				return lockErr
			}
			latest, gErr := tx.GetScheduleByIDInternal(txCtx, item.scheduleID)
			if gErr != nil {
				if errors.Is(gErr, store.ErrNotFound) {
					return nil
				}
				return gErr
			}
			if latest.Status != protocol.ScheduleStatusActive || latest.Kind != protocol.ScheduleKindOnce || latest.NextRunAt == nil || !latest.NextRunAt.UTC().Equal(item.dueAt) {
				return nil
			}
			if item.requireInactiveUser {
				if u, uErr := tx.GetUserByID(txCtx, item.userID); uErr == nil && u.Status == protocol.UserStatusActive {
					return nil
				}
			}
			latest.Status = protocol.ScheduleStatusCompleted
			latest.NextRunAt = nil
			if item.lastError != "" && strings.TrimSpace(latest.LastError) == "" {
				latest.LastError = item.lastError
			}
			latest.UpdatedAt = now
			saved, uErr := tx.UpdateSchedule(txCtx, latest)
			if uErr != nil {
				if errors.Is(uErr, store.ErrNotFound) {
					return nil
				}
				return uErr
			}
			var botPtr *store.Bot
			if b, bErr := tx.GetBotByID(txCtx, saved.UserID, saved.BotID); bErr == nil {
				botPtr = &b
			}
			dto := enrichScheduleDTOV25WithBot(saved, botPtr)
			raw, _ := json.Marshal(dto)
			seq, seqErr := tx.AppendSyncEvent(txCtx, store.SyncEvent{
				UserID:     saved.UserID,
				EntityType: protocol.SyncEntitySchedule,
				EntityID:   saved.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    raw,
			})
			if seqErr != nil {
				return seqErr
			}
			ev = updatedEvent{userID: saved.UserID, botID: saved.BotID, schedID: saved.ID, dto: dto, changeSeq: seq}
			hit = true
			return nil
		})
		if compErr != nil {
			slog.Warn("scheduler stale once completion failed", "schedule_id", item.scheduleID, "error", compErr)
			continue
		}
		if hit {
			updatedEvts = append(updatedEvts, ev)
		}
	}

	for _, ev := range updatedEvts {
		d := ev.dto
		s.publishScheduleUpdatedV25(ctx, ev.userID, ev.botID, ev.schedID, &d, false, ev.changeSeq)
	}

	// Post gentle late-notice messages outside the scan transaction.
	runner := s.getTurnRunner()
	for _, ln := range lateNotices {
		reminderBody := strings.TrimSpace(ln.schedule.Instruction)
		if reminderBody == "" {
			reminderBody = strings.TrimSpace(ln.schedule.Title)
		}
		hhmm := FormatLocalHHMM(ln.dueAt, ln.schedule.Timezone)
		noticeText := fmt.Sprintf("原定 %s 的提醒因服务维护未能准点送达：%s", hhmm, reminderBody)

		var msgID string
		if runner != nil {
			if msgDTO, postErr := runner.PostSystemAssistantMessage(ctx, ln.schedule.UserID, ln.schedule.BotID, noticeText); postErr == nil {
				msgID = msgDTO.ID
				_, _ = s.store.CompleteScheduleRun(ctx, ln.run.ID, protocol.ScheduleRunStatusLateNoticed, &msgID, nil, "late_noticed_after_downtime", now)
			}
		}
		s.publishScheduleTriggered(ctx, ln.schedule.UserID, protocol.ScheduleTriggeredEventData{
			BotID:         ln.bot.ID,
			BotName:       ln.bot.Name,
			ScheduleID:    ln.schedule.ID,
			ScheduleTitle: ln.schedule.Title,
			ScheduleRunID: ln.run.ID,
			MessageID:     msgID,
			Preview:       noticeText,
			LateNoticed:   true,
		}, 0)
	}

	return processed, nil
}

// ProcessQueuedRuns executes Phase B:
// claims due queued schedule_runs and runs them sequentially via TurnRunner,
// backing off smoothly on ErrBotBusy and auto-pausing after consecutive failures reach policy limit.
func (s *Service) ProcessQueuedRuns(ctx context.Context) (int, error) {
	runner := s.getTurnRunner()
	if runner == nil {
		return 0, nil
	}
	processed := 0
	for {
		if ctx.Err() != nil {
			return processed, ctx.Err()
		}
		now := s.now()
		run, err := s.store.ClaimDueScheduleRun(ctx, now)
		if err != nil {
			return processed, err
		}
		if run == nil {
			break
		}
		processed++
		s.executeClaimedRun(ctx, runner, *run)
	}
	return processed, nil
}

func (s *Service) executeClaimedRun(ctx context.Context, runner TurnRunner, run store.ScheduleRun) {
	now := s.now()
	persistCtx, cancelPersist := detachedPersistCtx()
	defer cancelPersist()

	sc, err := s.store.GetScheduleByIDInternal(ctx, run.ScheduleID)
	if err != nil || sc.Status == protocol.ScheduleStatusDeleted {
		if _, cErr := s.store.CompleteScheduleRun(persistCtx, run.ID, protocol.ScheduleRunStatusSkipped, nil, nil, "schedule deleted", now); cErr != nil {
			slog.Warn("scheduler skip deleted schedule run failed", "run_id", run.ID, "error", cErr)
		}
		return
	}
	u, err := s.store.GetUserByID(ctx, sc.UserID)
	if err != nil || u.Status != protocol.UserStatusActive {
		if _, cErr := s.store.CompleteScheduleRun(persistCtx, run.ID, protocol.ScheduleRunStatusSkipped, nil, nil, "user not active", now); cErr != nil {
			slog.Warn("scheduler skip inactive user run failed", "run_id", run.ID, "error", cErr)
		}
		return
	}
	bot, err := s.store.GetBotByID(ctx, sc.UserID, sc.BotID)
	if err != nil || bot.DeletedAt != nil {
		if _, cErr := s.store.CompleteScheduleRun(persistCtx, run.ID, protocol.ScheduleRunStatusSkipped, nil, nil, "bot deleted", now); cErr != nil {
			slog.Warn("scheduler skip deleted bot run failed", "run_id", run.ID, "error", cErr)
		}
		return
	}

	res, execErr := runner.ExecuteScheduledTurn(ctx, ScheduledTurnInput{
		UserID:        sc.UserID,
		Bot:           bot,
		Schedule:      sc,
		ScheduleRunID: run.ID,
		ScheduledFor:  run.ScheduledFor,
	})

	succeeded := execErr == nil && (res.Status == protocol.MessageStatusCompleted || res.Status == protocol.MessageStatusAwaitingApproval)

	// P1-4: Graceful shutdown / context cancellation before completion -> requeue safely using detached context
	// without incrementing consecutive_failures or triggering 3-failure auto-pause.
	if !succeeded && ctx.Err() != nil {
		if _, rqErr := s.store.RequeueScheduleRun(persistCtx, run.ID, s.now(), run.BackoffAttempts, "interrupted_by_shutdown"); rqErr != nil {
			slog.Warn("scheduler shutdown requeue failed", "run_id", run.ID, "error", rqErr)
		}
		return
	}

	// Single-flight conflict: bot is busy with a live user chat -> smooth exponential backoff without incrementing failures!
	if isBotBusyError(execErr) {
		elapsed := now.Sub(run.CreatedAt)
		if elapsed < maxBusyBackoffWait {
			delay := busyBackoffDelay(run.BackoffAttempts)
			if _, rqErr := s.store.RequeueScheduleRun(persistCtx, run.ID, now.Add(delay), run.BackoffAttempts+1, "bot busy, backing off"); rqErr != nil {
				slog.Warn("scheduler busy requeue failed", "run_id", run.ID, "error", rqErr)
			}
			return
		}
		execErr = errors.New("助手持续繁忙，定时任务等待超时")
	}

	finishTime := s.now()
	if succeeded {
		runStatus := protocol.ScheduleRunStatusSucceeded
		checkStatus := store.ScheduleLastCheckAlerted
		if res.SuppressedNoOutput {
			// schedule_runs records granular "silent_no_output"; schedules.last_check_status intentionally
			// stays "normal" per 0013 CHECK (last_check_status IN ('', 'normal', 'alerted', 'failed')).
			runStatus = store.ScheduleRunStatusSilentNoOutput
			checkStatus = store.ScheduleLastCheckNormal
		} else if res.Status == protocol.MessageStatusAwaitingApproval {
			runStatus = protocol.ScheduleRunStatusAwaitingApproval
		}
		var msgIDPtr *string
		if !res.SuppressedNoOutput && strings.TrimSpace(res.AssistantMessageID) != "" {
			v := strings.TrimSpace(res.AssistantMessageID)
			msgIDPtr = &v
		}
		if _, cErr := s.store.CompleteScheduleRun(persistCtx, run.ID, runStatus, msgIDPtr, res.ApprovalID, "", finishTime); cErr != nil {
			slog.Warn("scheduler complete run failed", "run_id", run.ID, "error", cErr)
		}

		// P1-3: Acquire user schedule lock and re-read latest row to avoid resurrecting deleted schedules,
		// clobbering concurrent edits, or prematurely completing a rescheduled `once` reminder.
		var (
			updatedDTO store.ScheduleDTOV25
			changeSeq  int64
		)
		if txErr := s.store.InTx(persistCtx, func(txCtx context.Context, tx store.Store) error {
			if lockErr := tx.AcquireUserScheduleLock(txCtx, sc.UserID); lockErr != nil {
				return lockErr
			}
			latest, gErr := tx.GetScheduleByIDInternal(txCtx, sc.ID)
			if gErr != nil {
				if errors.Is(gErr, store.ErrNotFound) {
					return nil
				}
				return gErr
			}
			if latest.Status == protocol.ScheduleStatusDeleted {
				return nil
			}
			latest.ConsecutiveFailures = 0
			latest.LastError = ""
			t := finishTime
			latest.LastRunAt = &t
			latest.LastCheckStatus = checkStatus
			checkedAt := finishTime
			latest.LastCheckedAt = &checkedAt
			if latest.Kind == protocol.ScheduleKindOnce && latest.NextRunAt == nil && latest.Status == protocol.ScheduleStatusActive {
				latest.Status = protocol.ScheduleStatusCompleted
			}
			latest.UpdatedAt = finishTime
			saved, uErr := tx.UpdateSchedule(txCtx, latest)
			if uErr != nil {
				if errors.Is(uErr, store.ErrNotFound) {
					return nil
				}
				return uErr
			}
			updatedDTO = enrichScheduleDTOV25WithBot(saved, &bot)
			raw, _ := json.Marshal(updatedDTO)
			changeSeq, uErr = tx.AppendSyncEvent(txCtx, store.SyncEvent{
				UserID:     saved.UserID,
				EntityType: protocol.SyncEntitySchedule,
				EntityID:   saved.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    raw,
			})
			return uErr
		}); txErr != nil {
			slog.Warn("scheduler success writeback failed", "schedule_id", sc.ID, "run_id", run.ID, "error", txErr)
		}
		if updatedDTO.ID != "" {
			s.publishScheduleUpdatedV25(persistCtx, sc.UserID, sc.BotID, sc.ID, &updatedDTO, false, changeSeq)
		}
		if res.SuppressedNoOutput {
			// Silent monitoring suppressed: never push schedule.triggered, never wake unread badge or OS notification.
			return
		}
		triggerTitle := sc.Title
		if updatedDTO.Title != "" {
			triggerTitle = updatedDTO.Title
		}
		s.publishScheduleTriggered(persistCtx, sc.UserID, protocol.ScheduleTriggeredEventData{
			BotID:         bot.ID,
			BotName:       bot.Name,
			ScheduleID:    sc.ID,
			ScheduleTitle: triggerTitle,
			ScheduleRunID: run.ID,
			MessageID:     res.AssistantMessageID,
			ApprovalID:    res.ApprovalID,
			Preview:       res.Preview,
		}, changeSeq)
		if res.ApprovalID == nil || strings.TrimSpace(*res.ApprovalID) == "" {
			s.getPushDispatcher().NotifyScheduleTriggered(sc.UserID, bot.ID, bot.Name, run.ID, res.AssistantMessageID, res.Preview)
		}
		return
	}

	// Failure path: record failure, increment consecutive_failures, auto-pause when threshold reached.
	errMsg := res.ErrorMessage
	if errMsg == "" && execErr != nil {
		errMsg = execErr.Error()
	}
	if errMsg == "" {
		errMsg = "定时任务执行失败"
	}
	if _, cErr := s.store.CompleteScheduleRun(persistCtx, run.ID, protocol.ScheduleRunStatusFailed, nil, nil, errMsg, finishTime); cErr != nil {
		slog.Warn("scheduler complete failed run failed", "run_id", run.ID, "error", cErr)
	}

	policy := s.GetPolicy(persistCtx)
	var (
		autoPaused bool
		updatedDTO store.ScheduleDTOV25
		changeSeq  int64
	)
	if txErr := s.store.InTx(persistCtx, func(txCtx context.Context, tx store.Store) error {
		if lockErr := tx.AcquireUserScheduleLock(txCtx, sc.UserID); lockErr != nil {
			return lockErr
		}
		latest, gErr := tx.GetScheduleByIDInternal(txCtx, sc.ID)
		if gErr != nil {
			if errors.Is(gErr, store.ErrNotFound) {
				return nil
			}
			return gErr
		}
		if latest.Status == protocol.ScheduleStatusDeleted {
			return nil
		}
		latest.ConsecutiveFailures++
		latest.LastError = errMsg
		t := finishTime
		latest.LastRunAt = &t
		latest.LastCheckStatus = store.ScheduleLastCheckFailed
		checkedAt := finishTime
		latest.LastCheckedAt = &checkedAt
		if latest.Status == protocol.ScheduleStatusActive {
			if latest.ConsecutiveFailures >= policy.MaxConsecutiveFailures {
				latest.Status = protocol.ScheduleStatusPaused
				latest.PauseReason = fmt.Sprintf("连续失败 %d 次已自动暂停：%s", latest.ConsecutiveFailures, summarizeErrorReason(errMsg))
				latest.NextRunAt = nil
				autoPaused = true
			} else if latest.Kind == protocol.ScheduleKindOnce && latest.NextRunAt == nil {
				// A failed once schedule has no future next_run_at; pause it so it does not remain an orphaned active row.
				latest.Status = protocol.ScheduleStatusPaused
				latest.PauseReason = fmt.Sprintf("执行失败已暂停：%s", summarizeErrorReason(errMsg))
				latest.NextRunAt = nil
			}
		}
		latest.UpdatedAt = finishTime
		saved, uErr := tx.UpdateSchedule(txCtx, latest)
		if uErr != nil {
			if errors.Is(uErr, store.ErrNotFound) {
				return nil
			}
			return uErr
		}
		updatedDTO = enrichScheduleDTOV25WithBot(saved, &bot)
		raw, _ := json.Marshal(updatedDTO)
		changeSeq, uErr = tx.AppendSyncEvent(txCtx, store.SyncEvent{
			UserID:     saved.UserID,
			EntityType: protocol.SyncEntitySchedule,
			EntityID:   saved.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    raw,
		})
		return uErr
	}); txErr != nil {
		slog.Warn("scheduler failure writeback failed", "schedule_id", sc.ID, "run_id", run.ID, "error", txErr)
	}

	if updatedDTO.ID != "" {
		s.publishScheduleUpdatedV25(persistCtx, sc.UserID, sc.BotID, sc.ID, &updatedDTO, false, changeSeq)
	}
	if autoPaused && updatedDTO.ID != "" {
		notice := fmt.Sprintf(
			"定时任务「%s」因 %s 连续失败 %d 次，已自动暂停。处理后可在右侧「提醒」中重新开启。",
			updatedDTO.Title,
			summarizeErrorReason(errMsg),
			updatedDTO.ConsecutiveFailures,
		)
		var noticeMsgID string
		if runner != nil {
			if msgDTO, pErr := runner.PostSystemAssistantMessage(persistCtx, sc.UserID, sc.BotID, notice); pErr == nil {
				noticeMsgID = msgDTO.ID
			}
		}
		s.publishScheduleTriggered(persistCtx, sc.UserID, protocol.ScheduleTriggeredEventData{
			BotID:         bot.ID,
			BotName:       bot.Name,
			ScheduleID:    sc.ID,
			ScheduleTitle: updatedDTO.Title,
			ScheduleRunID: run.ID,
			MessageID:     noticeMsgID,
			Preview:       notice,
		}, changeSeq)
	}
}

// ReclaimStaleRunsAndOrphans recovers crashed/orphaned `running` schedule runs older than DefaultStaleScheduleRunTimeout
// and converges orphaned active `once` schedules (next_run_at IS NULL with no active queued/running run) so per-user active quota is released.
func (s *Service) ReclaimStaleRunsAndOrphans(ctx context.Context, now time.Time) (int, int, error) {
	if now.IsZero() {
		now = s.now()
	} else {
		now = now.UTC()
	}
	staleBefore := now.Add(-DefaultStaleScheduleRunTimeout)
	const reclaimErrMsg = "执行超时或服务中断，本次定时任务未能完成"

	reclaimedRuns, err := s.store.ReclaimStaleRunningScheduleRuns(ctx, staleBefore, reclaimErrMsg, now, 100)
	if err != nil {
		return 0, 0, err
	}

	convergedCount := 0
	for _, r := range reclaimedRuns {
		var (
			updatedDTO store.ScheduleDTOV25
			changeSeq  int64
		)
		txErr := s.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
			if lockErr := tx.AcquireUserScheduleLock(txCtx, r.UserID); lockErr != nil {
				return lockErr
			}
			latest, gErr := tx.GetScheduleByIDInternal(txCtx, r.ScheduleID)
			if gErr != nil {
				if errors.Is(gErr, store.ErrNotFound) {
					return nil
				}
				return gErr
			}
			if latest.Status != protocol.ScheduleStatusActive || latest.Kind != protocol.ScheduleKindOnce || latest.NextRunAt != nil {
				return nil
			}
			latest.Status = protocol.ScheduleStatusCompleted
			if strings.TrimSpace(latest.LastError) == "" {
				latest.LastError = reclaimErrMsg
			}
			t := now
			latest.LastRunAt = &t
			latest.UpdatedAt = now
			saved, uErr := tx.UpdateSchedule(txCtx, latest)
			if uErr != nil {
				if errors.Is(uErr, store.ErrNotFound) {
					return nil
				}
				return uErr
			}
			var botPtr *store.Bot
			if b, bErr := tx.GetBotByID(txCtx, saved.UserID, saved.BotID); bErr == nil {
				botPtr = &b
			}
			updatedDTO = enrichScheduleDTOV25WithBot(saved, botPtr)
			raw, _ := json.Marshal(updatedDTO)
			changeSeq, uErr = tx.AppendSyncEvent(txCtx, store.SyncEvent{
				UserID:     saved.UserID,
				EntityType: protocol.SyncEntitySchedule,
				EntityID:   saved.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    raw,
			})
			return uErr
		})
		if txErr != nil {
			slog.Warn("scheduler converge reclaimed once schedule failed", "schedule_id", r.ScheduleID, "error", txErr)
			continue
		}
		if updatedDTO.ID != "" {
			convergedCount++
			s.publishScheduleUpdatedV25(ctx, r.UserID, r.BotID, r.ScheduleID, &updatedDTO, false, changeSeq)
		}
	}

	orphans, err := s.store.ConvergeOrphanOnceSchedules(ctx, staleBefore, now, 100)
	if err != nil {
		return len(reclaimedRuns), convergedCount, err
	}
	for _, sc := range orphans {
		convergedCount++
		var botPtr *store.Bot
		if b, bErr := s.store.GetBotByID(ctx, sc.UserID, sc.BotID); bErr == nil {
			botPtr = &b
		}
		dto := enrichScheduleDTOV25WithBot(sc, botPtr)
		raw, _ := json.Marshal(dto)
		seq, _ := s.store.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     sc.UserID,
			EntityType: protocol.SyncEntitySchedule,
			EntityID:   sc.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    raw,
		})
		s.publishScheduleUpdatedV25(ctx, sc.UserID, sc.BotID, sc.ID, &dto, false, seq)
	}

	return len(reclaimedRuns), convergedCount, nil
}

func scheduleToSpec(sc store.Schedule) RecurrenceSpec {
	return RecurrenceSpec{
		Kind:           sc.Kind,
		RunAt:          sc.RunAt,
		TimeOfDay:      sc.TimeOfDay,
		Weekdays:       sc.Weekdays,
		DayOfMonth:     sc.DayOfMonth,
		LastDayOfMonth: sc.LastDayOfMonth,
		Timezone:       sc.Timezone,
	}
}

func isBotBusyError(err error) bool {
	if err == nil {
		return false
	}
	var appErr *httpx.AppError
	if errors.As(err, &appErr) && appErr.Code == protocol.ErrBotBusy {
		return true
	}
	return false
}

func summarizeErrorReason(raw string) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if s == "" {
		return "服务异常"
	}
	runes := []rune(s)
	if len(runes) > 80 {
		return string(runes[:80]) + "..."
	}
	return s
}
