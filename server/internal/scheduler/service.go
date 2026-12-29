package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/push"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// Clock provides controllable time for deterministic unit and E2E tests.
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now().UTC() }

// ScheduledTurnInput is passed to TurnRunner when a due schedule run is ready to execute.
type ScheduledTurnInput struct {
	UserID        string
	Bot           store.Bot
	Schedule      store.Schedule
	ScheduleRunID string
	ScheduledFor  time.Time
}

// ScheduledTurnResult describes the outcome of executing a scheduled assistant turn.
type ScheduledTurnResult struct {
	Status             protocol.MessageStatus
	AssistantMessageID string
	ApprovalID         *string
	Preview            string
	ErrorMessage       string
	SuppressedNoOutput bool
}

// CreateScheduleRequestV25 extends protocol.CreateScheduleRequest with V2.5-A silent monitoring.
type CreateScheduleRequestV25 struct {
	protocol.CreateScheduleRequest
	SilentIfNoChange *bool `json:"silent_if_no_change,omitempty"`
}

// UpdateScheduleRequestV25 extends protocol.UpdateScheduleRequest with V2.5-A silent monitoring.
type UpdateScheduleRequestV25 struct {
	protocol.UpdateScheduleRequest
	SilentIfNoChange *bool `json:"silent_if_no_change,omitempty"`
}

// ListSchedulesResponseV25 mirrors protocol.ListSchedulesResponse using V2.5-A schedule DTOs.
type ListSchedulesResponseV25 struct {
	Active    []store.ScheduleDTOV25 `json:"active"`
	Paused    []store.ScheduleDTOV25 `json:"paused"`
	Completed []store.ScheduleDTOV25 `json:"completed"`
}

type scheduleUpdatedEventDataV25 struct {
	ScheduleID string                `json:"schedule_id"`
	BotID      string                `json:"bot_id"`
	Deleted    bool                  `json:"deleted,omitempty"`
	Schedule   *store.ScheduleDTOV25 `json:"schedule,omitempty"`
}

// TurnRunner executes proactive scheduled turns and posts system notices/events into bot timelines.
type TurnRunner interface {
	ExecuteScheduledTurn(ctx context.Context, in ScheduledTurnInput) (ScheduledTurnResult, error)
	PostSystemAssistantMessage(ctx context.Context, userID, botID, content string) (protocol.MessageDTO, error)
	PostScheduleSystemEvent(ctx context.Context, userID, botID string, evt protocol.SystemEventDTO) (protocol.MessageDTO, error)
}

type Service struct {
	store store.Store
	bus   realtime.RealtimeBus

	cfgMu               sync.RWMutex
	turnRunner          TurnRunner
	scheduledSendSender ScheduledSendSender
	pushDispatcher      *push.Dispatcher
	onApprovalCanceled  func(context.Context, store.ToolApproval)
	scanInterval        time.Duration
	queueInterval       time.Duration

	clockMu sync.RWMutex
	clock   Clock
}

const (
	DefaultScanInterval  = 15 * time.Second
	DefaultQueueInterval = 5 * time.Second
)

func NewService(st store.Store, bus realtime.RealtimeBus, runner TurnRunner) *Service {
	return &Service{
		store:         st,
		bus:           bus,
		turnRunner:    runner,
		clock:         realClock{},
		scanInterval:  DefaultScanInterval,
		queueInterval: DefaultQueueInterval,
	}
}

func (s *Service) SetTurnRunner(runner TurnRunner) {
	s.cfgMu.Lock()
	s.turnRunner = runner
	s.cfgMu.Unlock()
}

func (s *Service) getTurnRunner() TurnRunner {
	s.cfgMu.RLock()
	r := s.turnRunner
	s.cfgMu.RUnlock()
	return r
}

func (s *Service) SetOnApprovalCanceled(fn func(context.Context, store.ToolApproval)) {
	s.cfgMu.Lock()
	s.onApprovalCanceled = fn
	s.cfgMu.Unlock()
}

func (s *Service) getOnApprovalCanceled() func(context.Context, store.ToolApproval) {
	s.cfgMu.RLock()
	fn := s.onApprovalCanceled
	s.cfgMu.RUnlock()
	return fn
}

func (s *Service) SetClock(c Clock) {
	s.clockMu.Lock()
	if c == nil {
		s.clock = realClock{}
	} else {
		s.clock = c
	}
	s.clockMu.Unlock()
}

func (s *Service) SetNowFunc(fn func() time.Time) {
	if fn == nil {
		s.SetClock(realClock{})
		return
	}
	s.SetClock(funcClock(fn))
}

type funcClock func() time.Time

func (f funcClock) Now() time.Time { return f().UTC() }

func (s *Service) SetIntervals(scanInterval, queueInterval time.Duration) {
	s.cfgMu.Lock()
	if scanInterval > 0 {
		s.scanInterval = scanInterval
	}
	if queueInterval > 0 {
		s.queueInterval = queueInterval
	}
	s.cfgMu.Unlock()
}

func (s *Service) getIntervals() (time.Duration, time.Duration) {
	s.cfgMu.RLock()
	scan := s.scanInterval
	queue := s.queueInterval
	s.cfgMu.RUnlock()
	if scan <= 0 {
		scan = DefaultScanInterval
	}
	if queue <= 0 {
		queue = DefaultQueueInterval
	}
	return scan, queue
}

func (s *Service) now() time.Time {
	s.clockMu.RLock()
	c := s.clock
	s.clockMu.RUnlock()
	if c != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

// GetPolicy reads schedule_policy from system_settings with safe defaults.
func (s *Service) GetPolicy(ctx context.Context) protocol.SchedulePolicyConfig {
	return LoadSchedulePolicy(ctx, s.store)
}

// LoadSchedulePolicy loads schedule_policy from any store (used by both scheduler and admin).
func LoadSchedulePolicy(ctx context.Context, st store.Store) protocol.SchedulePolicyConfig {
	pol := protocol.DefaultSchedulePolicy()
	if st == nil {
		return pol
	}
	rec, ok, err := st.GetSetting(ctx, "schedule_policy")
	if err != nil || !ok {
		return pol
	}
	var parsed protocol.SchedulePolicyConfig
	if json.Unmarshal(rec.ValueJSON, &parsed) != nil {
		return pol
	}
	if parsed.MaxActivePerUser >= protocol.MinSchedulePolicyMaxActive && parsed.MaxActivePerUser <= protocol.MaxSchedulePolicyMaxActive {
		pol.MaxActivePerUser = parsed.MaxActivePerUser
	}
	if parsed.CatchupWindowMinutes > 0 {
		pol.CatchupWindowMinutes = parsed.CatchupWindowMinutes
	}
	if parsed.OnceLateNoticeMaxHours > 0 {
		pol.OnceLateNoticeMaxHours = parsed.OnceLateNoticeMaxHours
	}
	if parsed.MaxConsecutiveFailures > 0 {
		pol.MaxConsecutiveFailures = parsed.MaxConsecutiveFailures
	}
	return pol
}

func (s *Service) ListSchedules(ctx context.Context, userID string, botID *string, includeCompleted bool) (protocol.ListSchedulesResponse, error) {
	v25, err := s.ListSchedulesV25(ctx, userID, botID, includeCompleted)
	if err != nil {
		return protocol.ListSchedulesResponse{}, err
	}
	resp := protocol.ListSchedulesResponse{
		Active:    make([]protocol.ScheduleDTO, 0, len(v25.Active)),
		Paused:    make([]protocol.ScheduleDTO, 0, len(v25.Paused)),
		Completed: make([]protocol.ScheduleDTO, 0, len(v25.Completed)),
	}
	for _, item := range v25.Active {
		resp.Active = append(resp.Active, item.ScheduleDTO)
	}
	for _, item := range v25.Paused {
		resp.Paused = append(resp.Paused, item.ScheduleDTO)
	}
	for _, item := range v25.Completed {
		resp.Completed = append(resp.Completed, item.ScheduleDTO)
	}
	return resp, nil
}

func (s *Service) ListSchedulesV25(ctx context.Context, userID string, botID *string, includeCompleted bool) (ListSchedulesResponseV25, error) {
	if botID != nil && strings.TrimSpace(*botID) != "" {
		bid := strings.TrimSpace(*botID)
		if _, err := s.store.GetBotByID(ctx, userID, bid); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return ListSchedulesResponseV25{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
			}
			return ListSchedulesResponseV25{}, err
		}
		botID = &bid
	} else {
		botID = nil
	}

	rows, err := s.store.ListSchedules(ctx, store.ScheduleFilter{
		UserID:           userID,
		BotID:            botID,
		IncludeCompleted: includeCompleted,
	})
	if err != nil {
		return ListSchedulesResponseV25{}, err
	}

	botCache := make(map[string]store.Bot)
	if bots, bErr := s.store.ListBots(ctx, userID, ""); bErr == nil {
		for _, b := range bots {
			botCache[b.ID] = b
		}
	}

	resp := ListSchedulesResponseV25{
		Active:    []store.ScheduleDTOV25{},
		Paused:    []store.ScheduleDTOV25{},
		Completed: []store.ScheduleDTOV25{},
	}
	for _, sc := range rows {
		dto := enrichScheduleDTOV25(sc, botCache)
		switch sc.Status {
		case protocol.ScheduleStatusActive:
			resp.Active = append(resp.Active, dto)
		case protocol.ScheduleStatusPaused:
			resp.Paused = append(resp.Paused, dto)
		case protocol.ScheduleStatusCompleted:
			resp.Completed = append(resp.Completed, dto)
		}
	}
	return resp, nil
}

func (s *Service) CreateSchedule(ctx context.Context, userID string, req protocol.CreateScheduleRequest, createdBy string, headerTimezone string) (protocol.ScheduleDTO, error) {
	dto, err := s.CreateScheduleV25(ctx, userID, CreateScheduleRequestV25{CreateScheduleRequest: req}, createdBy, headerTimezone)
	if err != nil {
		return protocol.ScheduleDTO{}, err
	}
	return dto.ScheduleDTO, nil
}

func (s *Service) CreateScheduleV25(ctx context.Context, userID string, req CreateScheduleRequestV25, createdBy string, headerTimezone string) (store.ScheduleDTOV25, error) {
	botID := strings.TrimSpace(req.BotID)
	if botID == "" {
		return store.ScheduleDTOV25{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "bot_id is required")
	}
	title := strings.TrimSpace(req.Title)
	instruction := strings.TrimSpace(req.Instruction)
	if title == "" && instruction != "" {
		title = deriveScheduleTitle(instruction)
	}
	if instruction == "" && title != "" {
		instruction = title
	}
	if title == "" {
		return store.ScheduleDTOV25{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "title or instruction is required")
	}
	if utf8.RuneCountInString(title) > 120 {
		return store.ScheduleDTOV25{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "title must be at most 120 characters")
	}
	if utf8.RuneCountInString(instruction) > 2000 {
		return store.ScheduleDTOV25{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "instruction must be at most 2000 characters")
	}

	_, tz, err := ResolveOptionalTimezone(req.Timezone, headerTimezone)
	if err != nil {
		return store.ScheduleDTOV25{}, err
	}

	spec := RecurrenceSpec{
		Kind:           req.Kind,
		RunAt:          req.RunAt,
		TimeOfDay:      req.TimeOfDay,
		Weekdays:       req.Weekdays,
		DayOfMonth:     req.DayOfMonth,
		LastDayOfMonth: req.LastDayOfMonth,
		Timezone:       tz,
	}
	normSpec, _, err := NormalizeAndValidateSpec(spec)
	if err != nil {
		return store.ScheduleDTOV25{}, err
	}

	now := s.now()
	nextRun, err := ComputeNextRun(normSpec, now)
	if err != nil {
		return store.ScheduleDTOV25{}, err
	}

	if createdBy != "chat" && createdBy != "ui" {
		createdBy = "ui"
	}
	silent := false
	if req.SilentIfNoChange != nil {
		silent = *req.SilentIfNoChange
	}

	var (
		saved     store.Schedule
		bot       store.Bot
		changeSeq int64
		dto       store.ScheduleDTOV25
	)
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var txErr error
		if txErr = tx.AcquireUserScheduleLock(ctx, userID); txErr != nil {
			return txErr
		}
		bot, txErr = tx.GetBotByID(ctx, userID, botID)
		if txErr != nil {
			if errors.Is(txErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
			}
			return txErr
		}

		policy := LoadSchedulePolicy(ctx, tx)
		activeCount, txErr := tx.CountActiveSchedules(ctx, userID)
		if txErr != nil {
			return txErr
		}
		if activeCount >= policy.MaxActivePerUser {
			return httpx.NewError(
				http.StatusBadRequest,
				protocol.ErrValidation,
				fmt.Sprintf("活跃定时提醒已达上限（最多 %d 个），请先暂停或删除不再需要的提醒", policy.MaxActivePerUser),
			)
		}

		nextPtr := nextRun
		saved, txErr = tx.CreateSchedule(ctx, store.Schedule{
			ID:               uuid.NewString(),
			UserID:           userID,
			BotID:            bot.ID,
			Title:            title,
			Instruction:      instruction,
			Kind:             normSpec.Kind,
			RunAt:            normSpec.RunAt,
			TimeOfDay:        normSpec.TimeOfDay,
			Weekdays:         normSpec.Weekdays,
			DayOfMonth:       normSpec.DayOfMonth,
			LastDayOfMonth:   normSpec.LastDayOfMonth,
			Timezone:         normSpec.Timezone,
			Status:           protocol.ScheduleStatusActive,
			NextRunAt:        &nextPtr,
			SilentIfNoChange: silent,
			CreatedBy:        createdBy,
			CreatedAt:        now,
			UpdatedAt:        now,
		})
		if txErr != nil {
			return txErr
		}

		dto = enrichScheduleDTOV25WithBot(saved, &bot)
		raw, _ := json.Marshal(dto)
		changeSeq, txErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntitySchedule,
			EntityID:   saved.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    raw,
		})
		return txErr
	})
	if err != nil {
		return store.ScheduleDTOV25{}, err
	}

	s.publishScheduleUpdatedV25(ctx, userID, saved.BotID, saved.ID, &dto, false, changeSeq)
	s.emitScheduleSystemEvent(ctx, userID, saved.BotID, protocol.ScheduleEventCreated, saved.ID, effectiveScheduleEventTitle(saved.Title, saved.Instruction))
	return dto, nil
}

func (s *Service) UpdateSchedule(ctx context.Context, userID, scheduleID string, req protocol.UpdateScheduleRequest) (protocol.ScheduleDTO, error) {
	dto, err := s.UpdateScheduleV25(ctx, userID, scheduleID, UpdateScheduleRequestV25{UpdateScheduleRequest: req})
	if err != nil {
		return protocol.ScheduleDTO{}, err
	}
	return dto.ScheduleDTO, nil
}

func (s *Service) UpdateScheduleV25(ctx context.Context, userID, scheduleID string, req UpdateScheduleRequestV25) (store.ScheduleDTOV25, error) {
	now := s.now()
	var (
		updated              store.Schedule
		dto                  store.ScheduleDTOV25
		changeSeq            int64
		contentOrSpecChanged bool
	)

	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if err := tx.AcquireUserScheduleLock(ctx, userID); err != nil {
			return err
		}
		existing, err := tx.GetScheduleByID(ctx, userID, scheduleID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "schedule not found")
			}
			return err
		}

		wasActive := existing.Status == protocol.ScheduleStatusActive
		targetStatus := existing.Status
		prevTitle := existing.Title
		prevInstruction := existing.Instruction
		prevSpec := RecurrenceSpec{
			Kind:           existing.Kind,
			RunAt:          existing.RunAt,
			TimeOfDay:      existing.TimeOfDay,
			Weekdays:       append([]int(nil), existing.Weekdays...),
			DayOfMonth:     existing.DayOfMonth,
			LastDayOfMonth: existing.LastDayOfMonth,
			Timezone:       existing.Timezone,
		}

		if req.Title != nil {
			t := strings.TrimSpace(*req.Title)
			if t == "" || utf8.RuneCountInString(t) > 120 {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "title must be between 1 and 120 characters")
			}
			existing.Title = t
		}
		if req.Instruction != nil {
			ins := strings.TrimSpace(*req.Instruction)
			if ins == "" || utf8.RuneCountInString(ins) > 2000 {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "instruction must be between 1 and 2000 characters")
			}
			existing.Instruction = ins
			if req.Title == nil && ins != strings.TrimSpace(prevInstruction) {
				existing.Title = deriveScheduleTitle(ins)
			}
		}
		if req.Kind != nil {
			existing.Kind = *req.Kind
		}
		if req.RunAt != nil {
			t := req.RunAt.UTC()
			existing.RunAt = &t
		}
		if req.TimeOfDay != nil {
			existing.TimeOfDay = strings.TrimSpace(*req.TimeOfDay)
		}
		if req.Weekdays != nil {
			existing.Weekdays = append([]int(nil), (*req.Weekdays)...)
		}
		if req.DayOfMonth != nil {
			v := *req.DayOfMonth
			existing.DayOfMonth = &v
			if v == -1 {
				existing.LastDayOfMonth = true
				existing.DayOfMonth = nil
			} else if req.LastDayOfMonth == nil {
				existing.LastDayOfMonth = false
			}
		}
		if req.LastDayOfMonth != nil {
			existing.LastDayOfMonth = *req.LastDayOfMonth
			if existing.LastDayOfMonth {
				existing.DayOfMonth = nil
			}
		}
		if req.Timezone != nil {
			existing.Timezone = strings.TrimSpace(*req.Timezone)
		}
		if req.SilentIfNoChange != nil {
			existing.SilentIfNoChange = *req.SilentIfNoChange
		}
		if req.Status != nil {
			st := *req.Status
			if st != protocol.ScheduleStatusActive && st != protocol.ScheduleStatusPaused {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "status can only be updated to active or paused")
			}
			targetStatus = st
		}

		spec := RecurrenceSpec{
			Kind:           existing.Kind,
			RunAt:          existing.RunAt,
			TimeOfDay:      existing.TimeOfDay,
			Weekdays:       existing.Weekdays,
			DayOfMonth:     existing.DayOfMonth,
			LastDayOfMonth: existing.LastDayOfMonth,
			Timezone:       existing.Timezone,
		}
		normSpec, _, err := NormalizeAndValidateSpec(spec)
		if err != nil {
			return err
		}
		existing.Kind = normSpec.Kind
		existing.RunAt = normSpec.RunAt
		existing.TimeOfDay = normSpec.TimeOfDay
		existing.Weekdays = normSpec.Weekdays
		existing.DayOfMonth = normSpec.DayOfMonth
		existing.LastDayOfMonth = normSpec.LastDayOfMonth
		existing.Timezone = normSpec.Timezone

		specChanged := !recurrenceSpecsEqual(prevSpec, normSpec)
		contentOrSpecChanged = existing.Title != prevTitle || strings.TrimSpace(existing.Instruction) != strings.TrimSpace(prevInstruction) || specChanged

		if targetStatus == protocol.ScheduleStatusActive {
			if !wasActive {
				policy := LoadSchedulePolicy(ctx, tx)
				activeCount, countErr := tx.CountActiveSchedules(ctx, userID)
				if countErr != nil {
					return countErr
				}
				if activeCount >= policy.MaxActivePerUser {
					return httpx.NewError(
						http.StatusBadRequest,
						protocol.ErrValidation,
						fmt.Sprintf("活跃定时提醒已达上限（最多 %d 个），请先暂停或删除不再需要的提醒", policy.MaxActivePerUser),
					)
				}
				// Re-enabling a paused/completed schedule resets consecutive failure counters and pause metadata.
				existing.ConsecutiveFailures = 0
				existing.PauseReason = ""
				existing.LastError = ""
			}
			// V2.16 AC-03: Preserve existing.NextRunAt untouched when only instruction/title changed on an active schedule.
			if !wasActive || specChanged || existing.NextRunAt == nil {
				nextRun, calcErr := ComputeNextRun(normSpec, now)
				if calcErr != nil {
					return calcErr
				}
				existing.NextRunAt = &nextRun
			}
			existing.Status = protocol.ScheduleStatusActive
		} else if targetStatus == protocol.ScheduleStatusPaused {
			existing.Status = protocol.ScheduleStatusPaused
			existing.NextRunAt = nil
			if existing.PauseReason == "" {
				existing.PauseReason = "已手动暂停"
			}
		} else {
			// Completed schedule edited without explicitly reactivating remains completed.
			existing.Status = protocol.ScheduleStatusCompleted
			existing.NextRunAt = nil
		}

		existing.UpdatedAt = now
		updated, err = tx.UpdateSchedule(ctx, existing)
		if err != nil {
			return err
		}

		var botPtr *store.Bot
		if b, bErr := tx.GetBotByID(ctx, userID, updated.BotID); bErr == nil {
			botPtr = &b
		}
		dto = enrichScheduleDTOV25WithBot(updated, botPtr)
		raw, _ := json.Marshal(dto)
		changeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntitySchedule,
			EntityID:   updated.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    raw,
		})
		return err
	})
	if err != nil {
		return store.ScheduleDTOV25{}, err
	}

	s.publishScheduleUpdatedV25(ctx, userID, updated.BotID, updated.ID, &dto, false, changeSeq)
	if contentOrSpecChanged {
		s.emitScheduleSystemEvent(ctx, userID, updated.BotID, protocol.ScheduleEventUpdated, updated.ID, effectiveScheduleEventTitle(updated.Title, updated.Instruction))
	}
	return dto, nil
}

func (s *Service) DeleteSchedule(ctx context.Context, userID, scheduleID string) error {
	_, err := s.DeleteScheduleReturning(ctx, userID, scheduleID)
	return err
}

func (s *Service) DeleteScheduleReturning(ctx context.Context, userID, scheduleID string) (store.Schedule, error) {
	now := s.now()
	type canceledApprovalEvent struct {
		row       store.ToolApproval
		changeSeq int64
	}
	var (
		deleted        store.Schedule
		changeSeq      int64
		canceledEvents []canceledApprovalEvent
	)
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var txErr error
		if txErr = tx.AcquireUserScheduleLock(ctx, userID); txErr != nil {
			return txErr
		}
		deleted, txErr = tx.DeleteSchedule(ctx, userID, scheduleID)
		if txErr != nil {
			if errors.Is(txErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "schedule not found")
			}
			return txErr
		}
		canceledApprovals, cancelErr := tx.CancelPendingToolApprovalsBySchedule(ctx, userID, deleted.ID, now)
		if cancelErr != nil {
			return cancelErr
		}
		raw, _ := json.Marshal(map[string]string{
			"id":     deleted.ID,
			"bot_id": deleted.BotID,
		})
		changeSeq, txErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntitySchedule,
			EntityID:   deleted.ID,
			Op:         protocol.SyncOpDelete,
			Payload:    raw,
		})
		if txErr != nil {
			return txErr
		}
		for _, ca := range canceledApprovals {
			dto := ca.ToDTO()
			caRaw, _ := json.Marshal(dto)
			caSeq, seqErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     ca.UserID,
				EntityType: protocol.SyncEntityApproval,
				EntityID:   ca.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    caRaw,
			})
			if seqErr != nil {
				return seqErr
			}
			canceledEvents = append(canceledEvents, canceledApprovalEvent{row: ca, changeSeq: caSeq})
		}
		return nil
	})
	if err != nil {
		return store.Schedule{}, err
	}
	s.publishScheduleUpdated(ctx, userID, deleted.BotID, deleted.ID, nil, true, changeSeq)
	s.emitScheduleSystemEvent(ctx, userID, deleted.BotID, protocol.ScheduleEventDeleted, deleted.ID, effectiveScheduleEventTitle(deleted.Title, deleted.Instruction))
	onCanceled := s.getOnApprovalCanceled()
	for _, ev := range canceledEvents {
		if s.bus != nil {
			_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
				Event:     protocol.UserEventApprovalUpdated,
				UserID:    ev.row.UserID,
				ChangeSeq: ev.changeSeq,
				Data: protocol.ApprovalUpdatedEventData{
					BotID:     ev.row.BotID,
					MessageID: ev.row.MessageID,
					Approval:  ev.row.ToDTO(),
				},
			})
		}
		if onCanceled != nil {
			onCanceled(ctx, ev.row)
		}
	}
	return deleted, nil
}

func (s *Service) emitScheduleSystemEvent(ctx context.Context, userID, botID string, action protocol.ScheduleEventAction, scheduleID, title string) {
	runner := s.getTurnRunner()
	if runner == nil {
		return
	}
	if _, err := runner.PostScheduleSystemEvent(ctx, userID, botID, protocol.SystemEventDTO{
		Type:       protocol.SystemEventScheduleChanged,
		Action:     action,
		ScheduleID: scheduleID,
		Title:      title,
	}); err != nil {
		slog.Warn("scheduler: emit schedule system event failed",
			"user_id", userID,
			"bot_id", botID,
			"schedule_id", scheduleID,
			"action", string(action),
			"err", err,
		)
	}
}

func deriveScheduleTitle(instruction string) string {
	firstLine := strings.TrimSpace(instruction)
	if idx := strings.IndexAny(firstLine, "\r\n"); idx >= 0 {
		firstLine = strings.TrimSpace(firstLine[:idx])
	}
	if firstLine == "" {
		return "定时提醒"
	}
	r := []rune(firstLine)
	if len(r) <= 24 {
		return firstLine
	}
	return string(r[:24]) + "…"
}

func effectiveScheduleEventTitle(title, instruction string) string {
	if t := strings.TrimSpace(title); t != "" {
		return t
	}
	return deriveScheduleTitle(instruction)
}

func recurrenceSpecsEqual(a, b RecurrenceSpec) bool {
	if a.Kind != b.Kind || a.TimeOfDay != b.TimeOfDay || a.LastDayOfMonth != b.LastDayOfMonth || a.Timezone != b.Timezone {
		return false
	}
	if (a.RunAt == nil) != (b.RunAt == nil) {
		return false
	}
	if a.RunAt != nil && !a.RunAt.UTC().Equal(b.RunAt.UTC()) {
		return false
	}
	if (a.DayOfMonth == nil) != (b.DayOfMonth == nil) {
		return false
	}
	if a.DayOfMonth != nil && *a.DayOfMonth != *b.DayOfMonth {
		return false
	}
	if len(a.Weekdays) != len(b.Weekdays) {
		return false
	}
	for i := range a.Weekdays {
		if a.Weekdays[i] != b.Weekdays[i] {
			return false
		}
	}
	return true
}

func (s *Service) publishScheduleUpdatedV25(ctx context.Context, userID, botID, scheduleID string, dto *store.ScheduleDTOV25, deleted bool, changeSeq int64) {
	if s.bus == nil {
		return
	}
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventScheduleUpdated,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: scheduleUpdatedEventDataV25{
			ScheduleID: scheduleID,
			BotID:      botID,
			Deleted:    deleted,
			Schedule:   dto,
		},
	})
}

func (s *Service) publishScheduleUpdated(ctx context.Context, userID, botID, scheduleID string, dto *protocol.ScheduleDTO, deleted bool, changeSeq int64) {
	var v25 *store.ScheduleDTOV25
	if dto != nil {
		v25 = &store.ScheduleDTOV25{ScheduleDTO: *dto}
	}
	s.publishScheduleUpdatedV25(ctx, userID, botID, scheduleID, v25, deleted, changeSeq)
}

func (s *Service) publishScheduleTriggered(ctx context.Context, userID string, data protocol.ScheduleTriggeredEventData, changeSeq int64) {
	if s.bus == nil {
		return
	}
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventScheduleTriggered,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data:      data,
	})
}

func enrichScheduleDTO(sc store.Schedule, bots map[string]store.Bot) protocol.ScheduleDTO {
	return enrichScheduleDTOV25(sc, bots).ScheduleDTO
}

func enrichScheduleDTOWithBot(sc store.Schedule, bot *store.Bot) protocol.ScheduleDTO {
	return enrichScheduleDTOV25WithBot(sc, bot).ScheduleDTO
}

func enrichScheduleDTOV25(sc store.Schedule, bots map[string]store.Bot) store.ScheduleDTOV25 {
	if b, ok := bots[sc.BotID]; ok {
		return enrichScheduleDTOV25WithBot(sc, &b)
	}
	return sc.ToDTOV25()
}

func enrichScheduleDTOV25WithBot(sc store.Schedule, bot *store.Bot) store.ScheduleDTOV25 {
	dto := sc.ToDTOV25()
	if bot != nil {
		dto.BotName = bot.Name
		dto.BotAvatarIcon = protocol.NormalizeBotAvatarIcon(bot.Avatar)
		dto.BotAvatarColor = protocol.NormalizeBotAvatarColor(bot.AvatarColor)
	}
	return dto
}

func truncateTitle(s string, maxRunes int) string {
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if utf8.RuneCountInString(cleaned) <= maxRunes {
		return cleaned
	}
	return string([]rune(cleaned)[:maxRunes])
}
