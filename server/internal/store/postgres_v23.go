package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/eloxt/fairy/shared/protocol"
)

const scheduleSelectCols = `id::text, user_id::text, bot_id::text, title, instruction, kind, run_at, time_of_day, weekdays, day_of_month, last_day_of_month, timezone, status, pause_reason, next_run_at, last_run_at, consecutive_failures, last_error, silent_if_no_change, last_check_status, last_checked_at, created_by, created_at, updated_at`

const scheduleAliasedSelectCols = `s.id::text, s.user_id::text, s.bot_id::text, s.title, s.instruction, s.kind, s.run_at, s.time_of_day, s.weekdays, s.day_of_month, s.last_day_of_month, s.timezone, s.status, s.pause_reason, s.next_run_at, s.last_run_at, s.consecutive_failures, s.last_error, s.silent_if_no_change, s.last_check_status, s.last_checked_at, s.created_by, s.created_at, s.updated_at`

func normalizeOptionalUUIDPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	if v == "" {
		return nil
	}
	return &v
}

func intsToInt16s(src []int) []int16 {
	if len(src) == 0 {
		return []int16{}
	}
	out := make([]int16, len(src))
	for i, v := range src {
		out[i] = int16(v)
	}
	return out
}

func int16sToInts(src []int16) []int {
	if len(src) == 0 {
		return nil
	}
	out := make([]int, len(src))
	for i, v := range src {
		out[i] = int(v)
	}
	return out
}

func intPtrToInt16Ptr(p *int) *int16 {
	if p == nil {
		return nil
	}
	v := int16(*p)
	return &v
}

func scanSchedule(row pgx.Row) (Schedule, error) {
	var (
		sc       Schedule
		kind     string
		status   string
		weekdays []int16
		dom      *int16
	)
	err := row.Scan(
		&sc.ID, &sc.UserID, &sc.BotID, &sc.Title, &sc.Instruction, &kind,
		&sc.RunAt, &sc.TimeOfDay, &weekdays, &dom, &sc.LastDayOfMonth,
		&sc.Timezone, &status, &sc.PauseReason, &sc.NextRunAt, &sc.LastRunAt,
		&sc.ConsecutiveFailures, &sc.LastError, &sc.SilentIfNoChange, &sc.LastCheckStatus, &sc.LastCheckedAt,
		&sc.CreatedBy, &sc.CreatedAt, &sc.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Schedule{}, ErrNotFound
	}
	if err != nil {
		return Schedule{}, err
	}
	sc.Kind = protocol.ScheduleKind(kind)
	sc.Status = protocol.ScheduleStatus(status)
	sc.Weekdays = int16sToInts(weekdays)
	if dom != nil {
		v := int(*dom)
		sc.DayOfMonth = &v
	}
	return sc, nil
}

func (s *PostgresStore) AcquireUserScheduleLock(ctx context.Context, userID string) error {
	_, err := s.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('sched:' || $1))`, userID)
	return err
}

func (s *PostgresStore) CreateSchedule(ctx context.Context, sc Schedule) (Schedule, error) {
	if sc.ID == "" {
		sc.ID = uuid.NewString()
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
	row := s.db.QueryRow(ctx, `
		INSERT INTO schedules (
			id, user_id, bot_id, title, instruction, kind, run_at, time_of_day,
			weekdays, day_of_month, last_day_of_month, timezone, status, pause_reason,
			next_run_at, last_run_at, consecutive_failures, last_error, silent_if_no_change,
			last_check_status, last_checked_at, created_by
		)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22)
		RETURNING `+scheduleSelectCols,
		sc.ID, sc.UserID, sc.BotID, sc.Title, sc.Instruction, string(sc.Kind),
		sc.RunAt, sc.TimeOfDay, intsToInt16s(sc.Weekdays), intPtrToInt16Ptr(sc.DayOfMonth),
		sc.LastDayOfMonth, sc.Timezone, string(sc.Status), sc.PauseReason,
		sc.NextRunAt, sc.LastRunAt, sc.ConsecutiveFailures, sc.LastError, sc.SilentIfNoChange,
		sc.LastCheckStatus, sc.LastCheckedAt, sc.CreatedBy,
	)
	return scanSchedule(row)
}

func (s *PostgresStore) GetScheduleByID(ctx context.Context, userID, scheduleID string) (Schedule, error) {
	if _, err := uuid.Parse(strings.TrimSpace(scheduleID)); err != nil {
		return Schedule{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		SELECT `+scheduleSelectCols+`
		FROM schedules
		WHERE id = $1::uuid AND user_id = $2::uuid AND status <> 'deleted'`,
		scheduleID, userID,
	)
	return scanSchedule(row)
}

func (s *PostgresStore) GetScheduleByIDInternal(ctx context.Context, scheduleID string) (Schedule, error) {
	if _, err := uuid.Parse(strings.TrimSpace(scheduleID)); err != nil {
		return Schedule{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		SELECT `+scheduleSelectCols+`
		FROM schedules
		WHERE id = $1::uuid`,
		scheduleID,
	)
	return scanSchedule(row)
}

func (s *PostgresStore) ListSchedules(ctx context.Context, filter ScheduleFilter) ([]Schedule, error) {
	var (
		clauses = []string{"user_id = $1::uuid", "status <> 'deleted'"}
		args    = []any{filter.UserID}
		idx     = 2
	)
	if filter.BotID != nil && strings.TrimSpace(*filter.BotID) != "" {
		if _, err := uuid.Parse(strings.TrimSpace(*filter.BotID)); err != nil {
			return []Schedule{}, nil
		}
		clauses = append(clauses, fmt.Sprintf("bot_id = $%d::uuid", idx))
		args = append(args, strings.TrimSpace(*filter.BotID))
		idx++
	}
	if len(filter.Statuses) > 0 {
		sts := make([]string, len(filter.Statuses))
		for i, st := range filter.Statuses {
			sts[i] = string(st)
		}
		clauses = append(clauses, fmt.Sprintf("status = ANY($%d::text[])", idx))
		args = append(args, sts)
		idx++
	} else if !filter.IncludeCompleted {
		clauses = append(clauses, "status <> 'completed'")
	}

	query := `SELECT ` + scheduleSelectCols + `
		FROM schedules
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY next_run_at ASC NULLS LAST, created_at DESC, id ASC`

	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Schedule, 0)
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CountActiveSchedules(ctx context.Context, userID string) (int, error) {
	var count int
	err := s.db.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM schedules
		WHERE user_id = $1::uuid AND status = 'active'`,
		userID,
	).Scan(&count)
	return count, err
}

func (s *PostgresStore) UpdateSchedule(ctx context.Context, sc Schedule) (Schedule, error) {
	if _, err := uuid.Parse(strings.TrimSpace(sc.ID)); err != nil {
		return Schedule{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		UPDATE schedules
		SET title = $3,
		    instruction = $4,
		    kind = $5,
		    run_at = $6,
		    time_of_day = $7,
		    weekdays = $8,
		    day_of_month = $9,
		    last_day_of_month = $10,
		    timezone = $11,
		    status = $12,
		    pause_reason = $13,
		    next_run_at = $14,
		    last_run_at = $15,
		    consecutive_failures = $16,
		    last_error = $17,
		    silent_if_no_change = $18,
		    last_check_status = $19,
		    last_checked_at = $20,
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid AND status <> 'deleted'
		RETURNING `+scheduleSelectCols,
		sc.ID, sc.UserID, sc.Title, sc.Instruction, string(sc.Kind),
		sc.RunAt, sc.TimeOfDay, intsToInt16s(sc.Weekdays), intPtrToInt16Ptr(sc.DayOfMonth),
		sc.LastDayOfMonth, sc.Timezone, string(sc.Status), sc.PauseReason,
		sc.NextRunAt, sc.LastRunAt, sc.ConsecutiveFailures, sc.LastError,
		sc.SilentIfNoChange, sc.LastCheckStatus, sc.LastCheckedAt,
	)
	return scanSchedule(row)
}

func (s *PostgresStore) DeleteSchedule(ctx context.Context, userID, scheduleID string) (Schedule, error) {
	if _, err := uuid.Parse(strings.TrimSpace(scheduleID)); err != nil {
		return Schedule{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		UPDATE schedules
		SET status = 'deleted', next_run_at = NULL, updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid AND status <> 'deleted'
		RETURNING `+scheduleSelectCols,
		scheduleID, userID,
	)
	return scanSchedule(row)
}

func (s *PostgresStore) ListDueSchedules(ctx context.Context, now time.Time, limit int) ([]Schedule, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+scheduleAliasedSelectCols+`
		FROM schedules s
		JOIN users u ON u.id = s.user_id
		WHERE s.status = 'active'
		  AND s.next_run_at IS NOT NULL
		  AND s.next_run_at <= $1
		  AND u.status = 'active'
		ORDER BY s.next_run_at ASC, s.id ASC
		LIMIT $2
		FOR UPDATE OF s SKIP LOCKED`,
		now, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Schedule, 0)
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

const scheduleRunSelectCols = `id::text, schedule_id::text, user_id::text, bot_id::text, window_key, scheduled_for, status, retry_after, backoff_attempts, assistant_message_id::text, approval_id::text, error_message, started_at, finished_at, created_at, updated_at`

func scanScheduleRun(row pgx.Row) (ScheduleRun, error) {
	var (
		r      ScheduleRun
		status string
	)
	err := row.Scan(
		&r.ID, &r.ScheduleID, &r.UserID, &r.BotID, &r.WindowKey,
		&r.ScheduledFor, &status, &r.RetryAfter, &r.BackoffAttempts,
		&r.AssistantMessageID, &r.ApprovalID, &r.ErrorMessage,
		&r.StartedAt, &r.FinishedAt, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ScheduleRun{}, ErrNotFound
	}
	if err != nil {
		return ScheduleRun{}, err
	}
	r.Status = protocol.ScheduleRunStatus(status)
	return r, nil
}

func (s *PostgresStore) TryCreateScheduleRun(ctx context.Context, run ScheduleRun) (ScheduleRun, bool, error) {
	if run.ID == "" {
		run.ID = uuid.NewString()
	}
	if run.Status == "" {
		run.Status = protocol.ScheduleRunStatusQueued
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO schedule_runs (
			id, schedule_id, user_id, bot_id, window_key, scheduled_for, status,
			retry_after, backoff_attempts, assistant_message_id, approval_id,
			error_message, started_at, finished_at
		)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5, $6, $7, $8, $9, $10::uuid, $11::uuid, $12, $13, $14)
		ON CONFLICT (schedule_id, window_key) DO NOTHING
		RETURNING `+scheduleRunSelectCols,
		run.ID, run.ScheduleID, run.UserID, run.BotID, run.WindowKey, run.ScheduledFor.UTC(),
		string(run.Status), run.RetryAfter, run.BackoffAttempts, normalizeOptionalUUIDPtr(run.AssistantMessageID),
		normalizeOptionalUUIDPtr(run.ApprovalID), run.ErrorMessage, run.StartedAt, run.FinishedAt,
	)
	created, err := scanScheduleRun(row)
	if errors.Is(err, ErrNotFound) {
		return ScheduleRun{}, false, nil
	}
	if err != nil {
		return ScheduleRun{}, false, err
	}
	return created, true, nil
}

func (s *PostgresStore) ClaimDueScheduleRun(ctx context.Context, now time.Time) (*ScheduleRun, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	row := s.db.QueryRow(ctx, `
		WITH candidate AS (
			SELECT id
			FROM schedule_runs
			WHERE status = 'queued' AND (retry_after IS NULL OR retry_after <= $1)
			ORDER BY COALESCE(retry_after, scheduled_for) ASC, created_at ASC, id ASC
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE schedule_runs
		SET status = 'running',
		    started_at = COALESCE(started_at, $1),
		    updated_at = $1
		FROM candidate
		WHERE schedule_runs.id = candidate.id
		RETURNING schedule_runs.id::text, schedule_runs.schedule_id::text, schedule_runs.user_id::text,
		          schedule_runs.bot_id::text, schedule_runs.window_key, schedule_runs.scheduled_for,
		          schedule_runs.status, schedule_runs.retry_after, schedule_runs.backoff_attempts,
		          schedule_runs.assistant_message_id::text, schedule_runs.approval_id::text,
		          schedule_runs.error_message, schedule_runs.started_at, schedule_runs.finished_at,
		          schedule_runs.created_at, schedule_runs.updated_at`,
		now,
	)
	run, err := scanScheduleRun(row)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}

func (s *PostgresStore) RequeueScheduleRun(ctx context.Context, runID string, retryAfter time.Time, backoffAttempts int, errMsg string) (ScheduleRun, error) {
	if _, err := uuid.Parse(strings.TrimSpace(runID)); err != nil {
		return ScheduleRun{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		UPDATE schedule_runs
		SET status = 'queued',
		    retry_after = $2,
		    backoff_attempts = $3,
		    error_message = $4,
		    updated_at = now()
		WHERE id = $1::uuid AND status = 'running'
		RETURNING `+scheduleRunSelectCols,
		runID, retryAfter.UTC(), backoffAttempts, errMsg,
	)
	return scanScheduleRun(row)
}

func (s *PostgresStore) CompleteScheduleRun(ctx context.Context, runID string, status protocol.ScheduleRunStatus, assistantMsgID *string, approvalID *string, errMsg string, finishedAt time.Time) (ScheduleRun, error) {
	if _, err := uuid.Parse(strings.TrimSpace(runID)); err != nil {
		return ScheduleRun{}, ErrNotFound
	}
	if finishedAt.IsZero() {
		finishedAt = time.Now().UTC()
	} else {
		finishedAt = finishedAt.UTC()
	}
	assistantMsgID = normalizeOptionalUUIDPtr(assistantMsgID)
	approvalID = normalizeOptionalUUIDPtr(approvalID)
	row := s.db.QueryRow(ctx, `
		UPDATE schedule_runs
		SET status = $2,
		    assistant_message_id = COALESCE($3::uuid, assistant_message_id),
		    approval_id = COALESCE($4::uuid, approval_id),
		    error_message = $5,
		    finished_at = $6,
		    updated_at = $6
		WHERE id = $1::uuid AND status IN ('running', 'late_noticed')
		RETURNING `+scheduleRunSelectCols,
		runID, string(status), assistantMsgID, approvalID, errMsg, finishedAt,
	)
	return scanScheduleRun(row)
}

func (s *PostgresStore) ListScheduleRuns(ctx context.Context, scheduleID string, limit int) ([]ScheduleRun, error) {
	if _, err := uuid.Parse(strings.TrimSpace(scheduleID)); err != nil {
		return []ScheduleRun{}, nil
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+scheduleRunSelectCols+`
		FROM schedule_runs
		WHERE schedule_id = $1::uuid
		ORDER BY created_at DESC, id ASC
		LIMIT $2`,
		scheduleID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ScheduleRun, 0)
	for rows.Next() {
		r, err := scanScheduleRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

const scheduleRunAliasedCols = `r.id::text, r.schedule_id::text, r.user_id::text, r.bot_id::text, r.window_key, r.scheduled_for, r.status, r.retry_after, r.backoff_attempts, r.assistant_message_id::text, r.approval_id::text, r.error_message, r.started_at, r.finished_at, r.created_at, r.updated_at`

func (s *PostgresStore) ReclaimStaleRunningScheduleRuns(ctx context.Context, staleBefore time.Time, errMsg string, now time.Time, limit int) ([]ScheduleRun, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	staleBefore = staleBefore.UTC()
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.Query(ctx, `
		WITH due AS (
			SELECT id
			FROM schedule_runs
			WHERE status = 'running' AND updated_at <= $1
			ORDER BY id ASC
			LIMIT $4
			FOR UPDATE SKIP LOCKED
		)
		UPDATE schedule_runs r
		SET status = 'failed',
		    error_message = $2,
		    finished_at = $3,
		    updated_at = $3
		FROM due
		WHERE r.id = due.id
		RETURNING `+scheduleRunAliasedCols,
		staleBefore, errMsg, now, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ScheduleRun, 0)
	for rows.Next() {
		r, err := scanScheduleRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ConvergeOrphanOnceSchedules(ctx context.Context, staleBefore time.Time, now time.Time, limit int) ([]Schedule, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	staleBefore = staleBefore.UTC()
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.Query(ctx, `
		WITH orphan AS (
			SELECT s.id
			FROM schedules s
			WHERE s.status = 'active'
			  AND s.kind = 'once'
			  AND s.next_run_at IS NULL
			  AND s.updated_at <= $1
			  AND NOT EXISTS (
			      SELECT 1
			      FROM schedule_runs r
			      WHERE r.schedule_id = s.id
			        AND (r.status IN ('queued', 'running') OR r.updated_at > $1)
			  )
			ORDER BY s.id ASC
			LIMIT $3
			FOR UPDATE OF s SKIP LOCKED
		)
		UPDATE schedules s
		SET status = 'completed',
		    last_error = CASE WHEN s.last_error = '' THEN 'recovered_orphan_once_schedule' ELSE s.last_error END,
		    updated_at = $2
		FROM orphan
		WHERE s.id = orphan.id
		RETURNING `+scheduleAliasedSelectCols,
		staleBefore, now, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Schedule, 0)
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CancelPendingToolApprovalsBySchedule(ctx context.Context, userID, scheduleID string, now time.Time) ([]ToolApproval, error) {
	if _, err := uuid.Parse(strings.TrimSpace(scheduleID)); err != nil {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	rows, err := s.db.Query(ctx, `
		WITH due AS (
			SELECT t.id
			FROM tool_approvals t
			WHERE t.user_id = $1::uuid
			  AND t.status = 'pending'
			  AND EXISTS (
			      SELECT 1
			      FROM schedule_runs r
			      WHERE r.schedule_id = $2::uuid
			        AND r.user_id = $1::uuid
			        AND (r.approval_id = t.id OR (r.assistant_message_id IS NOT NULL AND r.assistant_message_id = t.message_id))
			  )
			ORDER BY t.id ASC
			FOR UPDATE
		)
		UPDATE tool_approvals t
		SET status = 'canceled',
		    decided_at = $3,
		    updated_at = $3
		FROM due
		WHERE t.id = due.id
		RETURNING `+toolApprovalAliasedCols,
		userID, scheduleID, now,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ToolApproval, 0)
	for rows.Next() {
		a, err := scanToolApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
