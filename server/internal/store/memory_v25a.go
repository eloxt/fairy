package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func cloneMemorySleepRun(r MemorySleepRun) MemorySleepRun {
	if r.FinishedAt != nil {
		t := r.FinishedAt.UTC()
		r.FinishedAt = &t
	}
	return r
}

func cloneBotScheduledSend(ss BotScheduledSend) BotScheduledSend {
	if ss.NextRetryAt != nil {
		t := ss.NextRetryAt.UTC()
		ss.NextRetryAt = &t
	}
	if ss.SentMessageID != nil {
		v := *ss.SentMessageID
		ss.SentMessageID = &v
	}
	return ss
}

func (m *MemoryStore) UpdateUserTimezone(_ context.Context, userID, tz string) error {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return nil
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return fmt.Errorf("invalid timezone: %w", err)
	}
	unlock := m.lock()
	defer unlock()
	u, ok := m.state.users[userID]
	if !ok {
		return ErrNotFound
	}
	if u.Timezone != tz {
		u.Timezone = tz
		u.UpdatedAt = time.Now().UTC()
		m.state.users[userID] = u
	}
	return nil
}

func (m *MemoryStore) ListMemoryRevisionsByBatch(_ context.Context, userID, batchID string) ([]MemoryRevision, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]MemoryRevision, 0)
	for _, rev := range m.state.memoryRevisions {
		if rev.UserID == userID && rev.BatchID != nil && *rev.BatchID == batchID {
			out = append(out, rev)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) TryStartMemorySleepRun(_ context.Context, run MemorySleepRun) (MemorySleepRun, bool, error) {
	unlock := m.lock()
	defer unlock()
	for _, existing := range m.state.memorySleepRuns {
		if existing.UserID == run.UserID && existing.Status == MemorySleepStatusRunning {
			return MemorySleepRun{}, false, nil
		}
	}
	if run.ID == "" {
		run.ID = uuid.NewString()
	}
	now := run.StartedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	run.StartedAt = now
	if run.HeartbeatAt.IsZero() {
		run.HeartbeatAt = now
	} else {
		run.HeartbeatAt = run.HeartbeatAt.UTC()
	}
	if run.CreatedAt.IsZero() {
		run.CreatedAt = now
	}
	if run.Timezone == "" {
		run.Timezone = "Asia/Shanghai"
	}
	if run.RunDate == "" {
		loc, _ := resolveUserLocation(run.Timezone)
		run.RunDate = now.In(loc).Format("2006-01-02")
	}
	if run.Trigger == "" {
		run.Trigger = MemorySleepTriggerScheduled
	}
	run.Status = MemorySleepStatusRunning
	saved := cloneMemorySleepRun(run)
	m.state.memorySleepRuns[saved.ID] = saved
	return cloneMemorySleepRun(saved), true, nil
}

func (m *MemoryStore) UpdateMemorySleepRunHeartbeat(_ context.Context, runID string, now time.Time) error {
	unlock := m.lock()
	defer unlock()
	r, ok := m.state.memorySleepRuns[runID]
	if !ok || r.Status != MemorySleepStatusRunning {
		return ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	r.HeartbeatAt = now.UTC()
	m.state.memorySleepRuns[runID] = r
	return nil
}

func (m *MemoryStore) CompleteMemorySleepRun(_ context.Context, run MemorySleepRun) (MemorySleepRun, error) {
	unlock := m.lock()
	defer unlock()
	existing, ok := m.state.memorySleepRuns[run.ID]
	if !ok || existing.UserID != run.UserID || existing.Status != MemorySleepStatusRunning {
		return MemorySleepRun{}, ErrNotFound
	}
	fin := time.Now().UTC()
	if run.FinishedAt != nil && !run.FinishedAt.IsZero() {
		fin = run.FinishedAt.UTC()
	}
	existing.Status = run.Status
	existing.ExaminedCount = run.ExaminedCount
	existing.ArchivedExact = run.ArchivedExact
	existing.ArchivedExpired = run.ArchivedExpired
	existing.ArchivedSimilarity = run.ArchivedSimilarity
	existing.ArchivedLLM = run.ArchivedLLM
	existing.SynthesizedCount = run.SynthesizedCount
	existing.LLMCalls = run.LLMCalls
	existing.InputTokens = run.InputTokens
	existing.OutputTokens = run.OutputTokens
	existing.CostUSDMicros = run.CostUSDMicros
	existing.ErrorMessage = run.ErrorMessage
	existing.HeartbeatAt = fin
	existing.FinishedAt = &fin
	m.state.memorySleepRuns[run.ID] = existing
	return cloneMemorySleepRun(existing), nil
}

func (m *MemoryStore) HealInterruptedSleepRuns(_ context.Context, staleBefore, now time.Time) (int64, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	staleBefore = staleBefore.UTC()
	var count int64
	for id, r := range m.state.memorySleepRuns {
		if r.Status == MemorySleepStatusRunning && r.HeartbeatAt.Before(staleBefore) {
			r.Status = MemorySleepStatusFailed
			if r.ErrorMessage == "" {
				r.ErrorMessage = "interrupted by worker restart"
			}
			fin := now
			r.FinishedAt = &fin
			m.state.memorySleepRuns[id] = r
			count++
		}
	}
	return count, nil
}

func (m *MemoryStore) ListMemorySleepRuns(_ context.Context, userID string, limit int) ([]MemorySleepRun, error) {
	unlock := m.lock()
	defer unlock()
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	out := make([]MemorySleepRun, 0)
	for _, r := range m.state.memorySleepRuns {
		if r.UserID != userID {
			continue
		}
		out = append(out, cloneMemorySleepRun(r))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.After(out[j].StartedAt)
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) GetMemorySleepOverview(_ context.Context, since time.Time) (MemorySleepOverviewDTO, error) {
	unlock := m.lock()
	defer unlock()
	if since.IsZero() {
		since = time.Now().UTC().Add(-24 * time.Hour)
	} else {
		since = since.UTC()
	}
	var lastRunAt *time.Time
	completedUsers := make(map[string]struct{})
	failedUsers := make(map[string]struct{})
	for _, r := range m.state.memorySleepRuns {
		ts := r.StartedAt
		if r.FinishedAt != nil && !r.FinishedAt.IsZero() {
			ts = *r.FinishedAt
		}
		if lastRunAt == nil || ts.After(*lastRunAt) {
			t := ts.UTC()
			lastRunAt = &t
		}
		if !ts.Before(since) {
			if r.Status == MemorySleepStatusCompleted {
				completedUsers[r.UserID] = struct{}{}
			} else if r.Status == MemorySleepStatusFailed {
				failedUsers[r.UserID] = struct{}{}
			}
		}
	}
	return MemorySleepOverviewDTO{
		LastRunAt:         lastRunAt,
		LastStatus:        computeSleepOverviewStatus(len(completedUsers), len(failedUsers)),
		CompletedUsers24h: len(completedUsers),
		FailedUsers24h:    len(failedUsers),
	}, nil
}

func (m *MemoryStore) ListMemorySleepDueUsers(_ context.Context, now time.Time, dailyTime string, maxConsecutiveFail int, limit int) ([]User, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if maxConsecutiveFail <= 0 {
		maxConsecutiveFail = 3
	}
	if limit <= 0 {
		limit = 20
	}

	type candidate struct {
		user          User
		lastCompleted *time.Time
	}

	// Precompute per-user running status and last completed timestamp.
	runningUsers := make(map[string]bool)
	lastCompleted := make(map[string]time.Time)
	for _, r := range m.state.memorySleepRuns {
		if r.Status == MemorySleepStatusRunning {
			runningUsers[r.UserID] = true
		}
		if r.Status == MemorySleepStatusCompleted {
			ts := r.StartedAt
			if r.FinishedAt != nil && !r.FinishedAt.IsZero() {
				ts = *r.FinishedAt
			}
			if prev, ok := lastCompleted[r.UserID]; !ok || ts.After(prev) {
				lastCompleted[r.UserID] = ts
			}
		}
	}

	cands := make([]candidate, 0)
	for _, u := range m.state.users {
		if u.Status != protocol.UserStatusActive {
			continue
		}
		if runningUsers[u.ID] {
			continue
		}
		ok, runDate := isPastDailyTime(now, u.Timezone, dailyTime)
		if !ok {
			continue
		}
		completedToday := false
		failedToday := 0
		for _, r := range m.state.memorySleepRuns {
			if r.UserID != u.ID || r.RunDate != runDate {
				continue
			}
			if r.Status == MemorySleepStatusCompleted {
				completedToday = true
				break
			}
			if r.Status == MemorySleepStatusFailed {
				failedToday++
			}
		}
		if completedToday || failedToday >= maxConsecutiveFail {
			continue
		}
		var lc *time.Time
		if ts, ok := lastCompleted[u.ID]; ok {
			t := ts
			lc = &t
		}
		cands = append(cands, candidate{user: u, lastCompleted: lc})
	}

	// Fair ordering: never-run users first (NULLS FIRST), then oldest lastCompleted ASC, then createdAt ASC, then ID ASC.
	sort.Slice(cands, func(i, j int) bool {
		li, lj := cands[i].lastCompleted, cands[j].lastCompleted
		if (li == nil) != (lj == nil) {
			return li == nil
		}
		if li != nil && lj != nil && !li.Equal(*lj) {
			return li.Before(*lj)
		}
		if !cands[i].user.CreatedAt.Equal(cands[j].user.CreatedAt) {
			return cands[i].user.CreatedAt.Before(cands[j].user.CreatedAt)
		}
		return cands[i].user.ID < cands[j].user.ID
	})

	if len(cands) > limit {
		cands = cands[:limit]
	}
	out := make([]User, len(cands))
	for i, c := range cands {
		out[i] = c.user
	}
	return out, nil
}

func (m *MemoryStore) GetActiveScheduledSend(_ context.Context, userID, botID string) (*BotScheduledSend, error) {
	unlock := m.lock()
	defer unlock()
	for _, ss := range m.state.scheduledSends {
		if ss.UserID == userID && ss.BotID == botID && (ss.Status == ScheduledSendStatusPending || ss.Status == ScheduledSendStatusHolding) {
			cp := cloneBotScheduledSend(ss)
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *MemoryStore) ListActiveScheduledSendsByUser(_ context.Context, userID string) ([]BotScheduledSend, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]BotScheduledSend, 0)
	for _, ss := range m.state.scheduledSends {
		if ss.UserID == userID && (ss.Status == ScheduledSendStatusPending || ss.Status == ScheduledSendStatusHolding) {
			out = append(out, cloneBotScheduledSend(ss))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].SendAt.Equal(out[j].SendAt) {
			return out[i].SendAt.Before(out[j].SendAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) UpsertScheduledSend(_ context.Context, send BotScheduledSend) (BotScheduledSend, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	for id, existing := range m.state.scheduledSends {
		if existing.UserID == send.UserID && existing.BotID == send.BotID &&
			(existing.Status == ScheduledSendStatusPending || existing.Status == ScheduledSendStatusHolding) {
			existing.Status = ScheduledSendStatusCanceled
			existing.UpdatedAt = now
			m.state.scheduledSends[id] = existing
		}
	}
	if send.ID == "" {
		send.ID = uuid.NewString()
	}
	if send.Source == "" {
		send.Source = ScheduledSendSourceManual
	}
	send.Status = ScheduledSendStatusPending
	send.Attempts = 0
	send.NextRetryAt = nil
	send.SentMessageID = nil
	send.LastError = ""
	send.SendAt = send.SendAt.UTC()
	send.CreatedAt = now
	send.UpdatedAt = now
	saved := cloneBotScheduledSend(send)
	m.state.scheduledSends[saved.ID] = saved
	return cloneBotScheduledSend(saved), nil
}

func (m *MemoryStore) CancelScheduledSend(_ context.Context, userID, botID string, now time.Time) (bool, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	canceled := false
	for id, existing := range m.state.scheduledSends {
		if existing.UserID == userID && existing.BotID == botID &&
			(existing.Status == ScheduledSendStatusPending || existing.Status == ScheduledSendStatusHolding) {
			existing.Status = ScheduledSendStatusCanceled
			existing.UpdatedAt = now
			m.state.scheduledSends[id] = existing
			canceled = true
		}
	}
	return canceled, nil
}

func (m *MemoryStore) ListDueScheduledSends(_ context.Context, now time.Time, limit int) ([]BotScheduledSend, error) {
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
	dueTime := func(ss BotScheduledSend) time.Time {
		if ss.NextRetryAt != nil {
			return ss.NextRetryAt.UTC()
		}
		return ss.SendAt.UTC()
	}
	out := make([]BotScheduledSend, 0)
	for _, ss := range m.state.scheduledSends {
		if ss.Status != ScheduledSendStatusPending && ss.Status != ScheduledSendStatusHolding {
			continue
		}
		if dueTime(ss).After(now) {
			continue
		}
		u, ok := m.state.users[ss.UserID]
		if !ok || u.Status != protocol.UserStatusActive {
			continue
		}
		b, ok := m.state.bots[ss.BotID]
		if !ok || b.DeletedAt != nil {
			continue
		}
		out = append(out, cloneBotScheduledSend(ss))
	}
	sort.Slice(out, func(i, j int) bool {
		di, dj := dueTime(out[i]), dueTime(out[j])
		if !di.Equal(dj) {
			return di.Before(dj)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) HasActiveHoldingScheduledSends(_ context.Context) (bool, error) {
	unlock := m.lock()
	defer unlock()
	for _, ss := range m.state.scheduledSends {
		if ss.Status != ScheduledSendStatusHolding {
			continue
		}
		u, ok := m.state.users[ss.UserID]
		if !ok || u.Status != protocol.UserStatusActive {
			continue
		}
		b, ok := m.state.bots[ss.BotID]
		if !ok || b.DeletedAt != nil {
			continue
		}
		return true, nil
	}
	return false, nil
}

func (m *MemoryStore) MarkScheduledSendHolding(_ context.Context, id string, nextRetryAt time.Time, attempts int, lastErr string, now time.Time) (BotScheduledSend, error) {
	unlock := m.lock()
	defer unlock()
	ss, ok := m.state.scheduledSends[id]
	if !ok || (ss.Status != ScheduledSendStatusPending && ss.Status != ScheduledSendStatusHolding) {
		return BotScheduledSend{}, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	t := nextRetryAt.UTC()
	ss.Status = ScheduledSendStatusHolding
	ss.NextRetryAt = &t
	ss.Attempts = attempts
	ss.LastError = lastErr
	ss.UpdatedAt = now.UTC()
	m.state.scheduledSends[id] = ss
	return cloneBotScheduledSend(ss), nil
}

func (m *MemoryStore) ClaimScheduledSendForDispatch(_ context.Context, id string, now time.Time) (BotScheduledSend, bool, error) {
	unlock := m.lock()
	defer unlock()
	ss, ok := m.state.scheduledSends[id]
	if !ok || (ss.Status != ScheduledSendStatusPending && ss.Status != ScheduledSendStatusHolding) {
		return BotScheduledSend{}, false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ss.Status = ScheduledSendStatusDispatching
	ss.NextRetryAt = nil
	ss.UpdatedAt = now.UTC()
	m.state.scheduledSends[id] = ss
	return cloneBotScheduledSend(ss), true, nil
}

func (m *MemoryStore) ReholdDispatchingScheduledSend(_ context.Context, id string, nextRetryAt time.Time, attempts int, lastErr string, now time.Time) (BotScheduledSend, bool, error) {
	unlock := m.lock()
	defer unlock()
	ss, ok := m.state.scheduledSends[id]
	if !ok || ss.Status != ScheduledSendStatusDispatching {
		return BotScheduledSend{}, false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	for otherID, other := range m.state.scheduledSends {
		if otherID != id && other.UserID == ss.UserID && other.BotID == ss.BotID &&
			(other.Status == ScheduledSendStatusPending || other.Status == ScheduledSendStatusHolding) {
			ss.Status = ScheduledSendStatusCanceled
			ss.NextRetryAt = nil
			ss.LastError = "superseded by newer scheduled send"
			ss.UpdatedAt = now.UTC()
			m.state.scheduledSends[id] = ss
			return cloneBotScheduledSend(ss), false, nil
		}
	}
	t := nextRetryAt.UTC()
	ss.Status = ScheduledSendStatusHolding
	ss.NextRetryAt = &t
	ss.Attempts = attempts
	ss.LastError = lastErr
	ss.UpdatedAt = now.UTC()
	m.state.scheduledSends[id] = ss
	return cloneBotScheduledSend(ss), true, nil
}

func (m *MemoryStore) MarkScheduledSendSent(_ context.Context, id, msgID string, now time.Time) (BotScheduledSend, error) {
	unlock := m.lock()
	defer unlock()
	ss, ok := m.state.scheduledSends[id]
	if !ok || (ss.Status != ScheduledSendStatusDispatching && ss.Status != ScheduledSendStatusPending && ss.Status != ScheduledSendStatusHolding) {
		return BotScheduledSend{}, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ss.Status = ScheduledSendStatusSent
	ss.SentMessageID = normalizeOptionalUUIDPtr(&msgID)
	ss.NextRetryAt = nil
	ss.UpdatedAt = now.UTC()
	m.state.scheduledSends[id] = ss
	return cloneBotScheduledSend(ss), nil
}

func (m *MemoryStore) ReclaimStaleDispatchingScheduledSends(_ context.Context, staleBefore, now time.Time, maxHoldDuration time.Duration) (int64, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	staleBefore = staleBefore.UTC()
	var reclaimed int64
	for id, ss := range m.state.scheduledSends {
		if ss.Status != ScheduledSendStatusDispatching || !ss.UpdatedAt.Before(staleBefore) {
			continue
		}
		hasActive := false
		for otherID, other := range m.state.scheduledSends {
			if otherID != id && other.UserID == ss.UserID && other.BotID == ss.BotID &&
				(other.Status == ScheduledSendStatusPending || other.Status == ScheduledSendStatusHolding) {
				hasActive = true
				break
			}
		}
		if hasActive {
			ss.Status = ScheduledSendStatusCanceled
			ss.NextRetryAt = nil
			ss.LastError = "superseded by newer scheduled send"
			ss.UpdatedAt = now
			m.state.scheduledSends[id] = ss
			reclaimed++
			continue
		}
		if maxHoldDuration > 0 && now.Sub(ss.SendAt) < maxHoldDuration {
			t := now
			ss.Status = ScheduledSendStatusHolding
			ss.NextRetryAt = &t
			ss.Attempts++
			ss.LastError = "reclaimed after dispatch interruption"
			ss.UpdatedAt = now
			m.state.scheduledSends[id] = ss
			reclaimed++
			continue
		}
		ss.Status = ScheduledSendStatusFailed
		ss.NextRetryAt = nil
		ss.LastError = "定时发送派发中断且已超过等待窗口"
		ss.UpdatedAt = now
		m.state.scheduledSends[id] = ss
		reclaimed++
	}
	return reclaimed, nil
}

func (m *MemoryStore) ClaimAndMarkScheduledSendSent(_ context.Context, id string, now time.Time) (BotScheduledSend, bool, error) {
	unlock := m.lock()
	defer unlock()
	ss, ok := m.state.scheduledSends[id]
	if !ok || (ss.Status != ScheduledSendStatusPending && ss.Status != ScheduledSendStatusHolding) {
		return BotScheduledSend{}, false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ss.Status = ScheduledSendStatusSent
	ss.NextRetryAt = nil
	ss.UpdatedAt = now.UTC()
	m.state.scheduledSends[id] = ss
	return cloneBotScheduledSend(ss), true, nil
}

func (m *MemoryStore) SetScheduledSendMessageID(_ context.Context, id, msgID string, now time.Time) error {
	unlock := m.lock()
	defer unlock()
	ss, ok := m.state.scheduledSends[id]
	if !ok {
		return ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ss.SentMessageID = normalizeOptionalUUIDPtr(&msgID)
	ss.UpdatedAt = now.UTC()
	m.state.scheduledSends[id] = ss
	return nil
}

func (m *MemoryStore) MarkScheduledSendFailed(_ context.Context, id, errMsg string, now time.Time) (BotScheduledSend, error) {
	unlock := m.lock()
	defer unlock()
	ss, ok := m.state.scheduledSends[id]
	if !ok || (ss.Status != ScheduledSendStatusPending && ss.Status != ScheduledSendStatusHolding && ss.Status != ScheduledSendStatusDispatching && ss.Status != ScheduledSendStatusSent) {
		return BotScheduledSend{}, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ss.Status = ScheduledSendStatusFailed
	ss.NextRetryAt = nil
	ss.LastError = errMsg
	ss.UpdatedAt = now.UTC()
	m.state.scheduledSends[id] = ss
	return cloneBotScheduledSend(ss), nil
}
