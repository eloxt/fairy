package store

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func cloneSchedule(sc Schedule) Schedule {
	if sc.RunAt != nil {
		t := sc.RunAt.UTC()
		sc.RunAt = &t
	}
	if sc.Weekdays != nil {
		sc.Weekdays = append([]int(nil), sc.Weekdays...)
	}
	if sc.DayOfMonth != nil {
		v := *sc.DayOfMonth
		sc.DayOfMonth = &v
	}
	if sc.NextRunAt != nil {
		t := sc.NextRunAt.UTC()
		sc.NextRunAt = &t
	}
	if sc.LastRunAt != nil {
		t := sc.LastRunAt.UTC()
		sc.LastRunAt = &t
	}
	if sc.LastCheckedAt != nil {
		t := sc.LastCheckedAt.UTC()
		sc.LastCheckedAt = &t
	}
	return sc
}

func cloneScheduleRun(r ScheduleRun) ScheduleRun {
	if r.RetryAfter != nil {
		t := r.RetryAfter.UTC()
		r.RetryAfter = &t
	}
	if r.AssistantMessageID != nil {
		v := *r.AssistantMessageID
		r.AssistantMessageID = &v
	}
	if r.ApprovalID != nil {
		v := *r.ApprovalID
		r.ApprovalID = &v
	}
	if r.StartedAt != nil {
		t := r.StartedAt.UTC()
		r.StartedAt = &t
	}
	if r.FinishedAt != nil {
		t := r.FinishedAt.UTC()
		r.FinishedAt = &t
	}
	return r
}

func scheduleRunWindowKey(scheduleID, windowKey string) string {
	return scheduleID + "|" + windowKey
}

func (m *MemoryStore) AcquireUserScheduleLock(_ context.Context, _ string) error {
	// MemoryStore InTx holds the global store mutex, so per-user serialization is already guaranteed.
	return nil
}

func (m *MemoryStore) CreateSchedule(_ context.Context, sc Schedule) (Schedule, error) {
	unlock := m.lock()
	defer unlock()

	if sc.ID == "" {
		sc.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	if sc.CreatedAt.IsZero() {
		sc.CreatedAt = now
	}
	if sc.UpdatedAt.IsZero() {
		sc.UpdatedAt = sc.CreatedAt
	}
	if sc.Status == "" {
		sc.Status = protocol.ScheduleStatusActive
	}
	if sc.CreatedBy == "" {
		sc.CreatedBy = "chat"
	}
	if sc.Timezone == "" {
		sc.Timezone = "UTC"
	}
	saved := cloneSchedule(sc)
	m.state.schedules[saved.ID] = saved
	return cloneSchedule(saved), nil
}

func (m *MemoryStore) GetScheduleByID(_ context.Context, userID, scheduleID string) (Schedule, error) {
	unlock := m.lock()
	defer unlock()

	sc, ok := m.state.schedules[scheduleID]
	if !ok || sc.UserID != userID || sc.Status == protocol.ScheduleStatusDeleted {
		return Schedule{}, ErrNotFound
	}
	return cloneSchedule(sc), nil
}

func (m *MemoryStore) GetScheduleByIDInternal(_ context.Context, scheduleID string) (Schedule, error) {
	unlock := m.lock()
	defer unlock()

	sc, ok := m.state.schedules[scheduleID]
	if !ok {
		return Schedule{}, ErrNotFound
	}
	return cloneSchedule(sc), nil
}

func (m *MemoryStore) ListSchedules(_ context.Context, filter ScheduleFilter) ([]Schedule, error) {
	unlock := m.lock()
	defer unlock()

	statusSet := make(map[protocol.ScheduleStatus]struct{}, len(filter.Statuses))
	for _, st := range filter.Statuses {
		statusSet[st] = struct{}{}
	}

	out := make([]Schedule, 0)
	for _, sc := range m.state.schedules {
		if sc.UserID != filter.UserID {
			continue
		}
		if sc.Status == protocol.ScheduleStatusDeleted {
			continue
		}
		if filter.BotID != nil && *filter.BotID != "" && sc.BotID != *filter.BotID {
			continue
		}
		if len(statusSet) > 0 {
			if _, ok := statusSet[sc.Status]; !ok {
				continue
			}
		} else if !filter.IncludeCompleted && sc.Status == protocol.ScheduleStatusCompleted {
			continue
		}
		out = append(out, cloneSchedule(sc))
	}

	sort.Slice(out, func(i, j int) bool {
		// Active/paused sorted by next_run_at ASC (NULLS LAST), then created_at DESC.
		ai, aj := out[i].NextRunAt, out[j].NextRunAt
		if ai != nil && aj != nil && !ai.Equal(*aj) {
			return ai.Before(*aj)
		}
		if (ai != nil) != (aj != nil) {
			return ai != nil
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) CountActiveSchedules(_ context.Context, userID string) (int, error) {
	unlock := m.lock()
	defer unlock()

	count := 0
	for _, sc := range m.state.schedules {
		if sc.UserID == userID && sc.Status == protocol.ScheduleStatusActive {
			count++
		}
	}
	return count, nil
}

func (m *MemoryStore) UpdateSchedule(_ context.Context, sc Schedule) (Schedule, error) {
	unlock := m.lock()
	defer unlock()

	existing, ok := m.state.schedules[sc.ID]
	if !ok || existing.UserID != sc.UserID || existing.Status == protocol.ScheduleStatusDeleted {
		return Schedule{}, ErrNotFound
	}
	sc.CreatedAt = existing.CreatedAt
	if sc.UpdatedAt.IsZero() {
		sc.UpdatedAt = time.Now().UTC()
	}
	saved := cloneSchedule(sc)
	m.state.schedules[saved.ID] = saved
	return cloneSchedule(saved), nil
}

func (m *MemoryStore) DeleteSchedule(_ context.Context, userID, scheduleID string) (Schedule, error) {
	unlock := m.lock()
	defer unlock()

	sc, ok := m.state.schedules[scheduleID]
	if !ok || sc.UserID != userID || sc.Status == protocol.ScheduleStatusDeleted {
		return Schedule{}, ErrNotFound
	}
	sc.Status = protocol.ScheduleStatusDeleted
	sc.NextRunAt = nil
	sc.UpdatedAt = time.Now().UTC()
	m.state.schedules[scheduleID] = sc
	return cloneSchedule(sc), nil
}

func (m *MemoryStore) ListDueSchedules(_ context.Context, now time.Time, limit int) ([]Schedule, error) {
	unlock := m.lock()
	defer unlock()

	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 {
		limit = 20
	}

	due := make([]Schedule, 0)
	for _, sc := range m.state.schedules {
		if sc.Status == protocol.ScheduleStatusActive && sc.NextRunAt != nil && !sc.NextRunAt.After(now) {
			u, ok := m.state.users[sc.UserID]
			if !ok || u.Status != protocol.UserStatusActive {
				continue
			}
			due = append(due, cloneSchedule(sc))
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].NextRunAt.Equal(*due[j].NextRunAt) {
			return due[i].NextRunAt.Before(*due[j].NextRunAt)
		}
		return due[i].ID < due[j].ID
	})
	if len(due) > limit {
		due = due[:limit]
	}
	return due, nil
}

func (m *MemoryStore) TryCreateScheduleRun(_ context.Context, run ScheduleRun) (ScheduleRun, bool, error) {
	unlock := m.lock()
	defer unlock()

	wk := scheduleRunWindowKey(run.ScheduleID, run.WindowKey)
	if _, exists := m.state.scheduleRunWindows[wk]; exists {
		return ScheduleRun{}, false, nil
	}
	if run.ID == "" {
		run.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	if run.CreatedAt.IsZero() {
		run.CreatedAt = now
	}
	if run.UpdatedAt.IsZero() {
		run.UpdatedAt = run.CreatedAt
	}
	if run.Status == "" {
		run.Status = protocol.ScheduleRunStatusQueued
	}
	run.ScheduledFor = run.ScheduledFor.UTC()
	saved := cloneScheduleRun(run)
	m.state.scheduleRuns[saved.ID] = saved
	m.state.scheduleRunWindows[wk] = saved.ID
	return cloneScheduleRun(saved), true, nil
}

func (m *MemoryStore) ClaimDueScheduleRun(_ context.Context, now time.Time) (*ScheduleRun, error) {
	unlock := m.lock()
	defer unlock()

	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	var candidates []ScheduleRun
	for _, r := range m.state.scheduleRuns {
		if r.Status != protocol.ScheduleRunStatusQueued {
			continue
		}
		if r.RetryAfter != nil && r.RetryAfter.After(now) {
			continue
		}
		candidates = append(candidates, r)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		ti := candidates[i].ScheduledFor
		if candidates[i].RetryAfter != nil {
			ti = *candidates[i].RetryAfter
		}
		tj := candidates[j].ScheduledFor
		if candidates[j].RetryAfter != nil {
			tj = *candidates[j].RetryAfter
		}
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		if !candidates[i].CreatedAt.Equal(candidates[j].CreatedAt) {
			return candidates[i].CreatedAt.Before(candidates[j].CreatedAt)
		}
		return candidates[i].ID < candidates[j].ID
	})

	chosen := candidates[0]
	chosen.Status = protocol.ScheduleRunStatusRunning
	if chosen.StartedAt == nil {
		t := now
		chosen.StartedAt = &t
	}
	chosen.UpdatedAt = now
	m.state.scheduleRuns[chosen.ID] = chosen
	cp := cloneScheduleRun(chosen)
	return &cp, nil
}

func (m *MemoryStore) RequeueScheduleRun(_ context.Context, runID string, retryAfter time.Time, backoffAttempts int, errMsg string) (ScheduleRun, error) {
	unlock := m.lock()
	defer unlock()

	r, ok := m.state.scheduleRuns[runID]
	if !ok || r.Status != protocol.ScheduleRunStatusRunning {
		return ScheduleRun{}, ErrNotFound
	}
	t := retryAfter.UTC()
	r.Status = protocol.ScheduleRunStatusQueued
	r.RetryAfter = &t
	r.BackoffAttempts = backoffAttempts
	r.ErrorMessage = errMsg
	r.UpdatedAt = time.Now().UTC()
	m.state.scheduleRuns[runID] = r
	return cloneScheduleRun(r), nil
}

func (m *MemoryStore) CompleteScheduleRun(_ context.Context, runID string, status protocol.ScheduleRunStatus, assistantMsgID *string, approvalID *string, errMsg string, finishedAt time.Time) (ScheduleRun, error) {
	unlock := m.lock()
	defer unlock()

	r, ok := m.state.scheduleRuns[runID]
	if !ok || (r.Status != protocol.ScheduleRunStatusRunning && r.Status != protocol.ScheduleRunStatusLateNoticed) {
		return ScheduleRun{}, ErrNotFound
	}
	if finishedAt.IsZero() {
		finishedAt = time.Now().UTC()
	} else {
		finishedAt = finishedAt.UTC()
	}
	r.Status = status
	if normalized := normalizeOptionalUUIDPtr(assistantMsgID); normalized != nil {
		v := *normalized
		r.AssistantMessageID = &v
	}
	if normalized := normalizeOptionalUUIDPtr(approvalID); normalized != nil {
		v := *normalized
		r.ApprovalID = &v
	}
	r.ErrorMessage = errMsg
	t := finishedAt
	r.FinishedAt = &t
	r.UpdatedAt = finishedAt
	m.state.scheduleRuns[runID] = r
	return cloneScheduleRun(r), nil
}

func (m *MemoryStore) ListScheduleRuns(_ context.Context, scheduleID string, limit int) ([]ScheduleRun, error) {
	unlock := m.lock()
	defer unlock()

	if limit <= 0 {
		limit = 50
	}
	out := make([]ScheduleRun, 0)
	for _, r := range m.state.scheduleRuns {
		if r.ScheduleID == scheduleID {
			out = append(out, cloneScheduleRun(r))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) ReclaimStaleRunningScheduleRuns(_ context.Context, staleBefore time.Time, errMsg string, now time.Time, limit int) ([]ScheduleRun, error) {
	unlock := m.lock()
	defer unlock()

	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	staleBefore = staleBefore.UTC()
	if limit <= 0 {
		limit = 100
	}

	var ids []string
	for id, r := range m.state.scheduleRuns {
		if r.Status == protocol.ScheduleRunStatusRunning && !r.UpdatedAt.After(staleBefore) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if len(ids) > limit {
		ids = ids[:limit]
	}

	out := make([]ScheduleRun, 0, len(ids))
	for _, id := range ids {
		r := m.state.scheduleRuns[id]
		r.Status = protocol.ScheduleRunStatusFailed
		r.ErrorMessage = errMsg
		t := now
		r.FinishedAt = &t
		r.UpdatedAt = now
		m.state.scheduleRuns[id] = r
		out = append(out, cloneScheduleRun(r))
	}
	return out, nil
}

func (m *MemoryStore) ConvergeOrphanOnceSchedules(_ context.Context, staleBefore time.Time, now time.Time, limit int) ([]Schedule, error) {
	unlock := m.lock()
	defer unlock()

	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	staleBefore = staleBefore.UTC()
	if limit <= 0 {
		limit = 100
	}

	blocked := make(map[string]struct{})
	for _, r := range m.state.scheduleRuns {
		if r.Status == protocol.ScheduleRunStatusQueued || r.Status == protocol.ScheduleRunStatusRunning || r.UpdatedAt.After(staleBefore) {
			blocked[r.ScheduleID] = struct{}{}
		}
	}

	var ids []string
	for id, sc := range m.state.schedules {
		if sc.Status != protocol.ScheduleStatusActive || sc.Kind != protocol.ScheduleKindOnce || sc.NextRunAt != nil {
			continue
		}
		if sc.UpdatedAt.After(staleBefore) {
			continue
		}
		if _, isBlocked := blocked[id]; isBlocked {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) > limit {
		ids = ids[:limit]
	}

	out := make([]Schedule, 0, len(ids))
	for _, id := range ids {
		sc := m.state.schedules[id]
		sc.Status = protocol.ScheduleStatusCompleted
		if strings.TrimSpace(sc.LastError) == "" {
			sc.LastError = "recovered_orphan_once_schedule"
		}
		sc.UpdatedAt = now
		m.state.schedules[id] = sc
		out = append(out, cloneSchedule(sc))
	}
	return out, nil
}

func (m *MemoryStore) CancelPendingToolApprovalsBySchedule(_ context.Context, userID, scheduleID string, now time.Time) ([]ToolApproval, error) {
	unlock := m.lock()
	defer unlock()

	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	approvalIDs := make(map[string]struct{})
	messageIDs := make(map[string]struct{})
	for _, r := range m.state.scheduleRuns {
		if r.ScheduleID == scheduleID && r.UserID == userID {
			if r.ApprovalID != nil && strings.TrimSpace(*r.ApprovalID) != "" {
				approvalIDs[strings.TrimSpace(*r.ApprovalID)] = struct{}{}
			}
			if r.AssistantMessageID != nil && strings.TrimSpace(*r.AssistantMessageID) != "" {
				messageIDs[strings.TrimSpace(*r.AssistantMessageID)] = struct{}{}
			}
		}
	}

	var matched []string
	for id, a := range m.state.toolApprovals {
		if a.UserID != userID || a.Status != protocol.ToolApprovalPending {
			continue
		}
		_, matchApp := approvalIDs[a.ID]
		_, matchMsg := messageIDs[a.MessageID]
		if matchApp || matchMsg {
			matched = append(matched, id)
		}
	}
	sort.Strings(matched)

	out := make([]ToolApproval, 0, len(matched))
	for _, id := range matched {
		a := m.state.toolApprovals[id]
		a.Status = protocol.ToolApprovalCanceled
		t := now
		a.DecidedAt = &t
		a.UpdatedAt = now
		m.state.toolApprovals[id] = a
		out = append(out, cloneToolApproval(a))
	}
	return out, nil
}
