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
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	dueBatchSize       = 20
	maxBusyBackoffWait = 10 * time.Minute
)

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

	// Run an immediate initial pass on startup so recently missed reminders are caught up right away.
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
		}
	}
}

// Tick executes one full Phase A (due scan) + Phase B (queued run execution) pass deterministically.
func (s *Service) Tick(ctx context.Context) error {
	if _, err := s.ScanDueSchedules(ctx); err != nil {
		return err
	}
	_, err := s.ProcessQueuedRuns(ctx)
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
		dto       protocol.ScheduleDTO
		changeSeq int64
	}

	var (
		processed   int
		lateNotices []lateNoticePending
		updatedEvts []updatedEvent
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
				if sc.Kind != protocol.ScheduleKindOnce {
					if next, calcErr := ComputeNextRun(scheduleToSpec(sc), now); calcErr == nil {
						sc.NextRunAt = &next
						sc.UpdatedAt = now
						_, _ = tx.UpdateSchedule(ctx, sc)
					}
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
				dto := enrichScheduleDTOWithBot(saved, &bot)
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
				dto := enrichScheduleDTOWithBot(saved, &bot)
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
				dto := enrichScheduleDTOWithBot(saved, &bot)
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
				dto := enrichScheduleDTOWithBot(saved, &bot)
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

	for _, ev := range updatedEvts {
		d := ev.dto
		s.publishScheduleUpdated(ctx, ev.userID, ev.botID, ev.schedID, &d, false, ev.changeSeq)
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
	sc, err := s.store.GetScheduleByIDInternal(ctx, run.ScheduleID)
	if err != nil || sc.Status == protocol.ScheduleStatusDeleted {
		_, _ = s.store.CompleteScheduleRun(ctx, run.ID, protocol.ScheduleRunStatusSkipped, nil, nil, "schedule deleted", now)
		return
	}
	u, err := s.store.GetUserByID(ctx, sc.UserID)
	if err != nil || u.Status != protocol.UserStatusActive {
		_, _ = s.store.CompleteScheduleRun(ctx, run.ID, protocol.ScheduleRunStatusSkipped, nil, nil, "user not active", now)
		return
	}
	bot, err := s.store.GetBotByID(ctx, sc.UserID, sc.BotID)
	if err != nil || bot.DeletedAt != nil {
		_, _ = s.store.CompleteScheduleRun(ctx, run.ID, protocol.ScheduleRunStatusSkipped, nil, nil, "bot deleted", now)
		return
	}

	res, execErr := runner.ExecuteScheduledTurn(ctx, ScheduledTurnInput{
		UserID:        sc.UserID,
		Bot:           bot,
		Schedule:      sc,
		ScheduleRunID: run.ID,
		ScheduledFor:  run.ScheduledFor,
	})

	// Single-flight conflict: bot is busy with a live user chat -> smooth exponential backoff without incrementing failures!
	if isBotBusyError(execErr) {
		elapsed := now.Sub(run.CreatedAt)
		if elapsed < maxBusyBackoffWait {
			delay := busyBackoffDelay(run.BackoffAttempts)
			_, _ = s.store.RequeueScheduleRun(ctx, run.ID, now.Add(delay), run.BackoffAttempts+1, "bot busy, backing off")
			return
		}
		execErr = errors.New("助手持续繁忙，定时任务等待超时")
	}

	finishTime := s.now()
	if execErr == nil && (res.Status == protocol.MessageStatusCompleted || res.Status == protocol.MessageStatusAwaitingApproval) {
		runStatus := protocol.ScheduleRunStatusSucceeded
		if res.Status == protocol.MessageStatusAwaitingApproval {
			runStatus = protocol.ScheduleRunStatusAwaitingApproval
		}
		var msgIDPtr *string
		if res.AssistantMessageID != "" {
			v := res.AssistantMessageID
			msgIDPtr = &v
		}
		_, _ = s.store.CompleteScheduleRun(ctx, run.ID, runStatus, msgIDPtr, res.ApprovalID, "", finishTime)

		// Update schedule: reset consecutive failures; mark once schedule completed.
		var (
			updatedDTO protocol.ScheduleDTO
			changeSeq  int64
		)
		_ = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
			latest, gErr := tx.GetScheduleByIDInternal(ctx, sc.ID)
			if gErr != nil || latest.Status == protocol.ScheduleStatusDeleted {
				return gErr
			}
			latest.ConsecutiveFailures = 0
			latest.LastError = ""
			t := finishTime
			latest.LastRunAt = &t
			if latest.Kind == protocol.ScheduleKindOnce {
				latest.Status = protocol.ScheduleStatusCompleted
				latest.NextRunAt = nil
			}
			latest.UpdatedAt = finishTime
			saved, uErr := tx.UpdateSchedule(ctx, latest)
			if uErr != nil {
				return uErr
			}
			updatedDTO = enrichScheduleDTOWithBot(saved, &bot)
			raw, _ := json.Marshal(updatedDTO)
			changeSeq, uErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     saved.UserID,
				EntityType: protocol.SyncEntitySchedule,
				EntityID:   saved.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    raw,
			})
			return uErr
		})
		if updatedDTO.ID != "" {
			s.publishScheduleUpdated(ctx, sc.UserID, sc.BotID, sc.ID, &updatedDTO, false, changeSeq)
		}
		s.publishScheduleTriggered(ctx, sc.UserID, protocol.ScheduleTriggeredEventData{
			BotID:         bot.ID,
			BotName:       bot.Name,
			ScheduleID:    sc.ID,
			ScheduleTitle: sc.Title,
			ScheduleRunID: run.ID,
			MessageID:     res.AssistantMessageID,
			ApprovalID:    res.ApprovalID,
			Preview:       res.Preview,
		}, changeSeq)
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
	_, _ = s.store.CompleteScheduleRun(ctx, run.ID, protocol.ScheduleRunStatusFailed, nil, nil, errMsg, finishTime)

	policy := s.GetPolicy(ctx)
	var (
		autoPaused bool
		updatedDTO protocol.ScheduleDTO
		changeSeq  int64
	)
	_ = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		latest, gErr := tx.GetScheduleByIDInternal(ctx, sc.ID)
		if gErr != nil || latest.Status == protocol.ScheduleStatusDeleted {
			return gErr
		}
		latest.ConsecutiveFailures++
		latest.LastError = errMsg
		t := finishTime
		latest.LastRunAt = &t
		if latest.ConsecutiveFailures >= policy.MaxConsecutiveFailures {
			latest.Status = protocol.ScheduleStatusPaused
			latest.PauseReason = fmt.Sprintf("连续失败 %d 次已自动暂停：%s", latest.ConsecutiveFailures, summarizeErrorReason(errMsg))
			latest.NextRunAt = nil
			autoPaused = true
		} else if latest.Kind == protocol.ScheduleKindOnce {
			// A failed once schedule has no future next_run_at; pause it so it does not remain an orphaned active row.
			latest.Status = protocol.ScheduleStatusPaused
			latest.PauseReason = fmt.Sprintf("执行失败已暂停：%s", summarizeErrorReason(errMsg))
			latest.NextRunAt = nil
		}
		latest.UpdatedAt = finishTime
		saved, uErr := tx.UpdateSchedule(ctx, latest)
		if uErr != nil {
			return uErr
		}
		updatedDTO = enrichScheduleDTOWithBot(saved, &bot)
		raw, _ := json.Marshal(updatedDTO)
		changeSeq, uErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     saved.UserID,
			EntityType: protocol.SyncEntitySchedule,
			EntityID:   saved.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    raw,
		})
		return uErr
	})

	if updatedDTO.ID != "" {
		s.publishScheduleUpdated(ctx, sc.UserID, sc.BotID, sc.ID, &updatedDTO, false, changeSeq)
	}
	if autoPaused {
		notice := fmt.Sprintf(
			"定时任务「%s」因 %s 连续失败 %d 次，已自动暂停。处理后可在右侧「提醒」中重新开启。",
			sc.Title,
			summarizeErrorReason(errMsg),
			updatedDTO.ConsecutiveFailures,
		)
		var noticeMsgID string
		if runner != nil {
			if msgDTO, pErr := runner.PostSystemAssistantMessage(ctx, sc.UserID, sc.BotID, notice); pErr == nil {
				noticeMsgID = msgDTO.ID
			}
		}
		s.publishScheduleTriggered(ctx, sc.UserID, protocol.ScheduleTriggeredEventData{
			BotID:         bot.ID,
			BotName:       bot.Name,
			ScheduleID:    sc.ID,
			ScheduleTitle: sc.Title,
			ScheduleRunID: run.ID,
			MessageID:     noticeMsgID,
			Preview:       notice,
		}, changeSeq)
	}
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
