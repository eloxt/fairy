package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func parseDailyTimeHM(dailyTime string) (int, int) {
	parts := strings.Split(strings.TrimSpace(dailyTime), ":")
	if len(parts) != 2 {
		return 3, 0
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 3, 0
	}
	return h, m
}

func resolveUserLocation(tz string) (*time.Location, string) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		return loc, tz
	}
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return loc, "Asia/Shanghai"
	}
	return time.UTC, "UTC"
}

func isPastDailyTime(now time.Time, tz, dailyTime string) (bool, string) {
	loc, _ := resolveUserLocation(tz)
	localNow := now.In(loc)
	runDate := localNow.Format("2006-01-02")
	h, m := parseDailyTimeHM(dailyTime)
	cutoff := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), h, m, 0, 0, loc)
	return !localNow.Before(cutoff), runDate
}

func (s *PostgresStore) UpdateUserTimezone(ctx context.Context, userID, tz string) error {
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return ErrNotFound
	}
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return nil
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return fmt.Errorf("invalid timezone: %w", err)
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE users
		SET timezone = $2,
		    updated_at = CASE WHEN timezone <> $2 THEN now() ELSE updated_at END
		WHERE id = $1::uuid`,
		userID, tz,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) ListMemoryRevisionsByBatch(ctx context.Context, userID, batchID string) ([]MemoryRevision, error) {
	if _, err := uuid.Parse(strings.TrimSpace(batchID)); err != nil {
		return []MemoryRevision{}, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+revisionSelectCols+`
		FROM memory_revisions
		WHERE user_id = $1::uuid AND batch_id = $2::uuid
		ORDER BY created_at ASC, id ASC`,
		userID, batchID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MemoryRevision, 0)
	for rows.Next() {
		rev, err := scanMemoryRevision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rev)
	}
	return out, rows.Err()
}

const memorySleepRunSelectCols = `id::text, user_id::text, to_char(run_date, 'YYYY-MM-DD'), timezone, trigger, status, examined_count, archived_exact, archived_expired, archived_similarity, archived_llm, synthesized_count, llm_calls, input_tokens, output_tokens, cost_usd_micros, error_message, started_at, heartbeat_at, finished_at, created_at`

func scanMemorySleepRun(row pgx.Row) (MemorySleepRun, error) {
	var (
		r       MemorySleepRun
		trigger string
		status  string
	)
	err := row.Scan(
		&r.ID, &r.UserID, &r.RunDate, &r.Timezone, &trigger, &status,
		&r.ExaminedCount, &r.ArchivedExact, &r.ArchivedExpired, &r.ArchivedSimilarity,
		&r.ArchivedLLM, &r.SynthesizedCount, &r.LLMCalls, &r.InputTokens,
		&r.OutputTokens, &r.CostUSDMicros, &r.ErrorMessage,
		&r.StartedAt, &r.HeartbeatAt, &r.FinishedAt, &r.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return MemorySleepRun{}, ErrNotFound
	}
	if err != nil {
		return MemorySleepRun{}, err
	}
	r.Trigger = MemorySleepRunTrigger(trigger)
	r.Status = MemorySleepRunStatus(status)
	return r, nil
}

func (s *PostgresStore) TryStartMemorySleepRun(ctx context.Context, run MemorySleepRun) (MemorySleepRun, bool, error) {
	if run.ID == "" {
		run.ID = uuid.NewString()
	}
	now := run.StartedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if run.HeartbeatAt.IsZero() {
		run.HeartbeatAt = now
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

	row := s.db.QueryRow(ctx, `
		INSERT INTO memory_sleep_runs (
			id, user_id, run_date, timezone, trigger, status, started_at, heartbeat_at
		)
		VALUES ($1::uuid, $2::uuid, $3::date, $4, $5, 'running', $6, $7)
		ON CONFLICT (user_id) WHERE status = 'running' DO NOTHING
		RETURNING `+memorySleepRunSelectCols,
		run.ID, run.UserID, run.RunDate, run.Timezone, string(run.Trigger), now, run.HeartbeatAt.UTC(),
	)
	created, err := scanMemorySleepRun(row)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return MemorySleepRun{}, false, nil
		}
		return MemorySleepRun{}, false, err
	}
	return created, true, nil
}

func (s *PostgresStore) UpdateMemorySleepRunHeartbeat(ctx context.Context, runID string, now time.Time) error {
	if _, err := uuid.Parse(strings.TrimSpace(runID)); err != nil {
		return ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE memory_sleep_runs
		SET heartbeat_at = $2
		WHERE id = $1::uuid AND status = 'running'`,
		runID, now.UTC(),
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) CompleteMemorySleepRun(ctx context.Context, run MemorySleepRun) (MemorySleepRun, error) {
	if _, err := uuid.Parse(strings.TrimSpace(run.ID)); err != nil {
		return MemorySleepRun{}, ErrNotFound
	}
	fin := time.Now().UTC()
	if run.FinishedAt != nil && !run.FinishedAt.IsZero() {
		fin = run.FinishedAt.UTC()
	}
	row := s.db.QueryRow(ctx, `
		UPDATE memory_sleep_runs
		SET status = $2,
		    examined_count = $3,
		    archived_exact = $4,
		    archived_expired = $5,
		    archived_similarity = $6,
		    archived_llm = $7,
		    synthesized_count = $8,
		    llm_calls = $9,
		    input_tokens = $10,
		    output_tokens = $11,
		    cost_usd_micros = $12,
		    error_message = $13,
		    heartbeat_at = $14,
		    finished_at = $14
		WHERE id = $1::uuid AND user_id = $15::uuid AND status = 'running'
		RETURNING `+memorySleepRunSelectCols,
		run.ID, string(run.Status), run.ExaminedCount, run.ArchivedExact, run.ArchivedExpired,
		run.ArchivedSimilarity, run.ArchivedLLM, run.SynthesizedCount, run.LLMCalls,
		run.InputTokens, run.OutputTokens, run.CostUSDMicros, run.ErrorMessage, fin, run.UserID,
	)
	return scanMemorySleepRun(row)
}

func (s *PostgresStore) HealInterruptedSleepRuns(ctx context.Context, staleBefore, now time.Time) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE memory_sleep_runs
		SET status = 'failed',
		    error_message = CASE WHEN error_message = '' THEN 'interrupted by worker restart' ELSE error_message END,
		    finished_at = $2
		WHERE status = 'running' AND heartbeat_at < $1`,
		staleBefore.UTC(), now.UTC(),
	)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *PostgresStore) ListMemorySleepRuns(ctx context.Context, userID string, limit int) ([]MemorySleepRun, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+memorySleepRunSelectCols+`
		FROM memory_sleep_runs
		WHERE user_id = $1::uuid
		ORDER BY started_at DESC, id DESC
		LIMIT $2`,
		userID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MemorySleepRun, 0)
	for rows.Next() {
		r, err := scanMemorySleepRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PostgresStore) GetMemorySleepOverview(ctx context.Context, since time.Time) (MemorySleepOverviewDTO, error) {
	var ov MemorySleepOverviewDTO
	if since.IsZero() {
		since = time.Now().UTC().Add(-24 * time.Hour)
	}
	err := s.db.QueryRow(ctx, `
		SELECT
			MAX(COALESCE(finished_at, started_at)),
			COUNT(DISTINCT CASE WHEN status = 'completed' AND COALESCE(finished_at, started_at) >= $1 THEN user_id END),
			COUNT(DISTINCT CASE WHEN status = 'failed' AND COALESCE(finished_at, started_at) >= $1 THEN user_id END)
		FROM memory_sleep_runs`,
		since.UTC(),
	).Scan(&ov.LastRunAt, &ov.CompletedUsers24h, &ov.FailedUsers24h)
	if err != nil {
		return MemorySleepOverviewDTO{}, err
	}
	ov.LastStatus = computeSleepOverviewStatus(ov.CompletedUsers24h, ov.FailedUsers24h)
	return ov, nil
}

func computeSleepOverviewStatus(completed24h, failed24h int) string {
	if failed24h > 0 {
		return "degraded"
	}
	if completed24h > 0 {
		return "healthy"
	}
	return "idle"
}

func (s *PostgresStore) ListMemorySleepDueUsers(ctx context.Context, now time.Time, dailyTime string, maxConsecutiveFail int, limit int) ([]User, error) {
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
	hour, minute := parseDailyTimeHM(dailyTime)

	// Single aggregated SQL query with LIMIT, per-user local timezone conversion,
	// and COALESCE(finished_at, started_at) aligned with MemoryStore & GetMemorySleepOverview.
	rows, err := s.db.Query(ctx, `
		WITH user_local AS (
			SELECT
				u.id, u.email, u.password_hash, u.nickname, u.signup_note,
				u.role, u.status, u.token_version, u.timezone, u.avatar_updated_at,
				u.reviewed_by, u.reviewed_at, u.created_at, u.updated_at,
				($1::timestamptz AT TIME ZONE COALESCE(
					(SELECT name FROM pg_timezone_names WHERE name = NULLIF(BTRIM(u.timezone), '') LIMIT 1),
					'Asia/Shanghai'
				)) AS local_now
			FROM users u
			WHERE u.status = 'active'
			  AND NOT EXISTS (
				SELECT 1 FROM memory_sleep_runs rr
				WHERE rr.user_id = u.id AND rr.status = 'running'
			  )
		),
		run_stats AS (
			SELECT
				r.user_id,
				MAX(CASE WHEN r.status = 'completed' THEN COALESCE(r.finished_at, r.started_at) END) AS last_completed_at,
				COUNT(*) FILTER (WHERE r.status = 'completed' AND r.run_date = ul.local_now::date) AS completed_today,
				COUNT(*) FILTER (WHERE r.status = 'failed' AND r.run_date = ul.local_now::date) AS failed_today
			FROM user_local ul
			JOIN memory_sleep_runs r ON r.user_id = ul.id
			GROUP BY r.user_id
		)
		SELECT
			ul.id::text, ul.email::text, ul.password_hash, ul.nickname, ul.signup_note,
			ul.role, ul.status, ul.token_version, ul.timezone, ul.avatar_updated_at,
			ul.reviewed_by::text, ul.reviewed_at, ul.created_at, ul.updated_at
		FROM user_local ul
		LEFT JOIN run_stats rs ON rs.user_id = ul.id
		WHERE ul.local_now::time >= make_time($2::int, $3::int, 0)
		  AND COALESCE(rs.completed_today, 0) = 0
		  AND COALESCE(rs.failed_today, 0) < $4
		ORDER BY rs.last_completed_at ASC NULLS FIRST, ul.created_at ASC, ul.id ASC
		LIMIT $5`,
		now, hour, minute, maxConsecutiveFail, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	due := make([]User, 0, limit)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		due = append(due, u)
	}
	return due, rows.Err()
}

const scheduledSendSelectCols = `id::text, user_id::text, bot_id::text, content, send_at, status, source, attempts, next_retry_at, sent_message_id::text, last_error, created_at, updated_at`

func scanBotScheduledSend(row pgx.Row) (BotScheduledSend, error) {
	var (
		ss     BotScheduledSend
		status string
		source string
	)
	err := row.Scan(
		&ss.ID, &ss.UserID, &ss.BotID, &ss.Content, &ss.SendAt,
		&status, &source, &ss.Attempts, &ss.NextRetryAt,
		&ss.SentMessageID, &ss.LastError, &ss.CreatedAt, &ss.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return BotScheduledSend{}, ErrNotFound
	}
	if err != nil {
		return BotScheduledSend{}, err
	}
	ss.Status = ScheduledSendStatus(status)
	ss.Source = ScheduledSendSource(source)
	return ss, nil
}

func (s *PostgresStore) GetActiveScheduledSend(ctx context.Context, userID, botID string) (*BotScheduledSend, error) {
	if _, err := uuid.Parse(strings.TrimSpace(botID)); err != nil {
		return nil, nil
	}
	ss, err := scanBotScheduledSend(s.db.QueryRow(ctx, `
		SELECT `+scheduledSendSelectCols+`
		FROM bot_scheduled_sends
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status IN ('pending', 'holding')
		LIMIT 1`,
		userID, botID,
	))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ss, nil
}

func (s *PostgresStore) ListActiveScheduledSendsByUser(ctx context.Context, userID string) ([]BotScheduledSend, error) {
	rows, err := s.db.Query(ctx, `
		SELECT `+scheduledSendSelectCols+`
		FROM bot_scheduled_sends
		WHERE user_id = $1::uuid AND status IN ('pending', 'holding')
		ORDER BY send_at ASC, id ASC`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BotScheduledSend, 0)
	for rows.Next() {
		ss, err := scanBotScheduledSend(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ss)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpsertScheduledSend(ctx context.Context, send BotScheduledSend) (BotScheduledSend, error) {
	if send.ID == "" {
		send.ID = uuid.NewString()
	}
	if send.Source == "" {
		send.Source = ScheduledSendSourceManual
	}
	var saved BotScheduledSend
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		if _, err := ptx.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('ssend:' || $1 || ':' || $2))`, send.UserID, send.BotID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `
			UPDATE bot_scheduled_sends
			SET status = 'canceled', updated_at = now()
			WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status IN ('pending', 'holding')`,
			send.UserID, send.BotID,
		); err != nil {
			return err
		}
		var insErr error
		saved, insErr = scanBotScheduledSend(ptx.db.QueryRow(ctx, `
			INSERT INTO bot_scheduled_sends (
				id, user_id, bot_id, content, send_at, status, source, attempts
			)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, 'pending', $6, 0)
			RETURNING `+scheduledSendSelectCols,
			send.ID, send.UserID, send.BotID, send.Content, send.SendAt.UTC(), string(send.Source),
		))
		return insErr
	})
	if err != nil {
		return BotScheduledSend{}, err
	}
	return saved, nil
}

func (s *PostgresStore) CancelScheduledSend(ctx context.Context, userID, botID string, now time.Time) (bool, error) {
	if _, err := uuid.Parse(strings.TrimSpace(botID)); err != nil {
		return false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE bot_scheduled_sends
		SET status = 'canceled', updated_at = $3
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status IN ('pending', 'holding')`,
		userID, botID, now.UTC(),
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (s *PostgresStore) ListDueScheduledSends(ctx context.Context, now time.Time, limit int) ([]BotScheduledSend, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(ctx, `
		SELECT ss.id::text, ss.user_id::text, ss.bot_id::text, ss.content, ss.send_at,
		       ss.status, ss.source, ss.attempts, ss.next_retry_at,
		       ss.sent_message_id::text, ss.last_error, ss.created_at, ss.updated_at
		FROM bot_scheduled_sends ss
		JOIN users u ON u.id = ss.user_id
		JOIN bots b ON b.id = ss.bot_id AND b.deleted_at IS NULL
		WHERE ss.status IN ('pending', 'holding')
		  AND COALESCE(ss.next_retry_at, ss.send_at) <= $1
		  AND u.status = 'active'
		ORDER BY COALESCE(ss.next_retry_at, ss.send_at) ASC, ss.id ASC
		LIMIT $2`,
		now, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BotScheduledSend, 0)
	for rows.Next() {
		ss, err := scanBotScheduledSend(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ss)
	}
	return out, rows.Err()
}

func (s *PostgresStore) HasActiveHoldingScheduledSends(ctx context.Context) (bool, error) {
	var exists bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM bot_scheduled_sends ss
			JOIN users u ON u.id = ss.user_id
			JOIN bots b ON b.id = ss.bot_id AND b.deleted_at IS NULL
			WHERE ss.status = 'holding' AND u.status = 'active'
		)`).Scan(&exists)
	return exists, err
}

func (s *PostgresStore) MarkScheduledSendHolding(ctx context.Context, id string, nextRetryAt time.Time, attempts int, lastErr string, now time.Time) (BotScheduledSend, error) {
	if _, err := uuid.Parse(strings.TrimSpace(id)); err != nil {
		return BotScheduledSend{}, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return scanBotScheduledSend(s.db.QueryRow(ctx, `
		UPDATE bot_scheduled_sends
		SET status = 'holding',
		    next_retry_at = $2,
		    attempts = $3,
		    last_error = $4,
		    updated_at = $5
		WHERE id = $1::uuid AND status IN ('pending', 'holding')
		RETURNING `+scheduledSendSelectCols,
		id, nextRetryAt.UTC(), attempts, lastErr, now.UTC(),
	))
}

func (s *PostgresStore) ClaimScheduledSendForDispatch(ctx context.Context, id string, now time.Time) (BotScheduledSend, bool, error) {
	if _, err := uuid.Parse(strings.TrimSpace(id)); err != nil {
		return BotScheduledSend{}, false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ss, err := scanBotScheduledSend(s.db.QueryRow(ctx, `
		UPDATE bot_scheduled_sends
		SET status = 'dispatching',
		    next_retry_at = NULL,
		    updated_at = $2
		WHERE id = $1::uuid AND status IN ('pending', 'holding')
		RETURNING `+scheduledSendSelectCols,
		id, now.UTC(),
	))
	if errors.Is(err, ErrNotFound) {
		return BotScheduledSend{}, false, nil
	}
	if err != nil {
		return BotScheduledSend{}, false, err
	}
	return ss, true, nil
}

func (s *PostgresStore) ReholdDispatchingScheduledSend(ctx context.Context, id string, nextRetryAt time.Time, attempts int, lastErr string, now time.Time) (BotScheduledSend, bool, error) {
	if _, err := uuid.Parse(strings.TrimSpace(id)); err != nil {
		return BotScheduledSend{}, false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var (
		out      BotScheduledSend
		reheld   bool
	)
	err := s.InTx(ctx, func(txCtx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		cur, gErr := scanBotScheduledSend(ptx.db.QueryRow(txCtx, `
			SELECT `+scheduledSendSelectCols+`
			FROM bot_scheduled_sends
			WHERE id = $1::uuid AND status = 'dispatching'
			FOR UPDATE`,
			id,
		))
		if errors.Is(gErr, ErrNotFound) {
			return nil
		}
		if gErr != nil {
			return gErr
		}
		if _, err := ptx.db.Exec(txCtx, `SELECT pg_advisory_xact_lock(hashtext('ssend:' || $1 || ':' || $2))`, cur.UserID, cur.BotID); err != nil {
			return err
		}
		var hasActive bool
		if err := ptx.db.QueryRow(txCtx, `
			SELECT EXISTS (
				SELECT 1 FROM bot_scheduled_sends
				WHERE user_id = $1::uuid AND bot_id = $2::uuid
				  AND status IN ('pending', 'holding') AND id <> $3::uuid
			)`,
			cur.UserID, cur.BotID, cur.ID,
		).Scan(&hasActive); err != nil {
			return err
		}
		if hasActive {
			// User concurrently created a newer scheduled send while this row was dispatching:
			// cleanly cancel this stale dispatching row without touching the newer one.
			canceledRow, cErr := scanBotScheduledSend(ptx.db.QueryRow(txCtx, `
				UPDATE bot_scheduled_sends
				SET status = 'canceled',
				    next_retry_at = NULL,
				    last_error = 'superseded by newer scheduled send',
				    updated_at = $2
				WHERE id = $1::uuid AND status = 'dispatching'
				RETURNING `+scheduledSendSelectCols,
				cur.ID, now.UTC(),
			))
			if cErr != nil {
				return cErr
			}
			out = canceledRow
			reheld = false
			return nil
		}
		heldRow, hErr := scanBotScheduledSend(ptx.db.QueryRow(txCtx, `
			UPDATE bot_scheduled_sends
			SET status = 'holding',
			    next_retry_at = $2,
			    attempts = $3,
			    last_error = $4,
			    updated_at = $5
			WHERE id = $1::uuid AND status = 'dispatching'
			RETURNING `+scheduledSendSelectCols,
			cur.ID, nextRetryAt.UTC(), attempts, lastErr, now.UTC(),
		))
		if hErr != nil {
			return hErr
		}
		out = heldRow
		reheld = true
		return nil
	})
	if err != nil {
		return BotScheduledSend{}, false, err
	}
	return out, reheld, nil
}

func (s *PostgresStore) MarkScheduledSendSent(ctx context.Context, id, msgID string, now time.Time) (BotScheduledSend, error) {
	if _, err := uuid.Parse(strings.TrimSpace(id)); err != nil {
		return BotScheduledSend{}, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return scanBotScheduledSend(s.db.QueryRow(ctx, `
		UPDATE bot_scheduled_sends
		SET status = 'sent',
		    sent_message_id = $2::uuid,
		    next_retry_at = NULL,
		    updated_at = $3
		WHERE id = $1::uuid AND status IN ('dispatching', 'pending', 'holding')
		RETURNING `+scheduledSendSelectCols,
		id, normalizeOptionalUUIDPtr(&msgID), now.UTC(),
	))
}

func (s *PostgresStore) ReclaimStaleDispatchingScheduledSends(ctx context.Context, staleBefore, now time.Time, maxHoldDuration time.Duration) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	staleBefore = staleBefore.UTC()
	rows, err := s.db.Query(ctx, `
		SELECT `+scheduledSendSelectCols+`
		FROM bot_scheduled_sends
		WHERE status = 'dispatching' AND updated_at < $1
		ORDER BY updated_at ASC, id ASC
		LIMIT 50`,
		staleBefore,
	)
	if err != nil {
		return 0, err
	}
	var stale []BotScheduledSend
	for rows.Next() {
		ss, scanErr := scanBotScheduledSend(rows)
		if scanErr != nil {
			rows.Close()
			return 0, scanErr
		}
		stale = append(stale, ss)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var reclaimed int64
	for _, ss := range stale {
		didReclaim := false
		txErr := s.InTx(ctx, func(txCtx context.Context, tx Store) error {
			ptx := tx.(*PostgresStore)
			if _, err := ptx.db.Exec(txCtx, `SELECT pg_advisory_xact_lock(hashtext('ssend:' || $1 || ':' || $2))`, ss.UserID, ss.BotID); err != nil {
				return err
			}
			// Always check hasActive FIRST (matching MemoryStore) so an expired stale dispatching row
			// superseded by a newer pending/holding send consistently terminates as 'canceled'.
			var hasActive bool
			if err := ptx.db.QueryRow(txCtx, `
				SELECT EXISTS (
					SELECT 1 FROM bot_scheduled_sends
					WHERE user_id = $1::uuid AND bot_id = $2::uuid
					  AND status IN ('pending', 'holding') AND id <> $3::uuid
				)`,
				ss.UserID, ss.BotID, ss.ID,
			).Scan(&hasActive); err != nil {
				return err
			}
			if hasActive {
				tag, err := ptx.db.Exec(txCtx, `
					UPDATE bot_scheduled_sends
					SET status = 'canceled',
					    next_retry_at = NULL,
					    last_error = 'superseded by newer scheduled send',
					    updated_at = $2
					WHERE id = $1::uuid AND status = 'dispatching'`,
					ss.ID, now,
				)
				if err != nil {
					return err
				}
				didReclaim = tag.RowsAffected() > 0
				return nil
			}
			if maxHoldDuration > 0 && now.Sub(ss.SendAt) < maxHoldDuration {
				tag, err := ptx.db.Exec(txCtx, `
					UPDATE bot_scheduled_sends
					SET status = 'holding',
					    next_retry_at = $2,
					    attempts = attempts + 1,
					    last_error = 'reclaimed after dispatch interruption',
					    updated_at = $2
					WHERE id = $1::uuid AND status = 'dispatching'`,
					ss.ID, now,
				)
				if err != nil {
					return err
				}
				didReclaim = tag.RowsAffected() > 0
				return nil
			}
			tag, err := ptx.db.Exec(txCtx, `
				UPDATE bot_scheduled_sends
				SET status = 'failed',
				    next_retry_at = NULL,
				    last_error = '定时发送派发中断且已超过等待窗口',
				    updated_at = $2
				WHERE id = $1::uuid AND status = 'dispatching'`,
				ss.ID, now,
			)
			if err != nil {
				return err
			}
			didReclaim = tag.RowsAffected() > 0
			return nil
		})
		if txErr == nil && didReclaim {
			reclaimed++
		}
	}
	return reclaimed, nil
}

func (s *PostgresStore) ClaimAndMarkScheduledSendSent(ctx context.Context, id string, now time.Time) (BotScheduledSend, bool, error) {
	if _, err := uuid.Parse(strings.TrimSpace(id)); err != nil {
		return BotScheduledSend{}, false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ss, err := scanBotScheduledSend(s.db.QueryRow(ctx, `
		UPDATE bot_scheduled_sends
		SET status = 'sent',
		    next_retry_at = NULL,
		    updated_at = $2
		WHERE id = $1::uuid AND status IN ('pending', 'holding')
		RETURNING `+scheduledSendSelectCols,
		id, now.UTC(),
	))
	if errors.Is(err, ErrNotFound) {
		return BotScheduledSend{}, false, nil
	}
	if err != nil {
		return BotScheduledSend{}, false, err
	}
	return ss, true, nil
}

func (s *PostgresStore) SetScheduledSendMessageID(ctx context.Context, id, msgID string, now time.Time) error {
	if _, err := uuid.Parse(strings.TrimSpace(id)); err != nil {
		return ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE bot_scheduled_sends
		SET sent_message_id = $2::uuid, updated_at = $3
		WHERE id = $1::uuid`,
		id, normalizeOptionalUUIDPtr(&msgID), now.UTC(),
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) MarkScheduledSendFailed(ctx context.Context, id, errMsg string, now time.Time) (BotScheduledSend, error) {
	if _, err := uuid.Parse(strings.TrimSpace(id)); err != nil {
		return BotScheduledSend{}, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return scanBotScheduledSend(s.db.QueryRow(ctx, `
		UPDATE bot_scheduled_sends
		SET status = 'failed',
		    next_retry_at = NULL,
		    last_error = $2,
		    updated_at = $3
		WHERE id = $1::uuid AND status IN ('pending', 'holding', 'dispatching', 'sent')
		RETURNING `+scheduledSendSelectCols,
		id, errMsg, now.UTC(),
	))
}
