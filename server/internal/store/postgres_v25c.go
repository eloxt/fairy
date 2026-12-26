package store

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// startupRecoveryAdvisoryLockKey is the process-wide PostgreSQL session advisory lock ID
// serializing bounded 30-minute startup recovery across concurrent replicas ("fairy25c").
const startupRecoveryAdvisoryLockKey int64 = 0x6661697279323563

func (s *PostgresStore) TryAcquireStartupRecoveryLock(ctx context.Context) (func(context.Context), bool, error) {
	if s.pool == nil {
		return nil, false, errors.New("postgres pool is nil")
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	var acquired bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, startupRecoveryAdvisoryLockKey).Scan(&acquired); err != nil {
		conn.Release()
		return nil, false, err
	}
	if !acquired {
		conn.Release()
		return nil, false, nil
	}
	var once sync.Once
	release := func(unlockCtx context.Context) {
		once.Do(func() {
			defer conn.Release()
			if unlockCtx == nil {
				unlockCtx = context.Background()
			}
			uCtx, cancel := context.WithTimeout(unlockCtx, 5*time.Second)
			defer cancel()
			_, _ = conn.Exec(uCtx, `SELECT pg_advisory_unlock($1)`, startupRecoveryAdvisoryLockKey)
		})
	}
	return release, true, nil
}

func (s *PostgresStore) FailStaleExecutingToolApprovalsSince(ctx context.Context, since, staleBefore time.Time, errMsg string, now time.Time, limit int) ([]ToolApproval, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	since = since.UTC()
	staleBefore = staleBefore.UTC()
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.Query(ctx, `
		WITH due AS (
			SELECT id
			FROM tool_approvals
			WHERE status = 'executing'
			  AND updated_at >= $1
			  AND updated_at <= $2
			ORDER BY id ASC
			LIMIT $5
			FOR UPDATE SKIP LOCKED
		)
		UPDATE tool_approvals t
		SET status = 'failed',
		    error_message = $3,
		    updated_at = $4
		FROM due
		WHERE t.id = due.id
		RETURNING `+toolApprovalAliasedCols,
		since, staleBefore, errMsg, now, limit,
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

func (s *PostgresStore) ListStaleStreamingMessages(ctx context.Context, since, staleBefore time.Time, limit int) ([]Message, error) {
	since = since.UTC()
	staleBefore = staleBefore.UTC()
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+messageSelectCols+`
		FROM messages
		WHERE status = 'streaming'
		  AND updated_at >= $1
		  AND updated_at <= $2
		ORDER BY updated_at ASC, id ASC
		LIMIT $3`,
		since, staleBefore, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Message, 0)
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListBotsWithActiveRunSince(ctx context.Context, since, staleBefore time.Time, limit int) ([]Bot, error) {
	since = since.UTC()
	staleBefore = staleBefore.UTC()
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+botSelectCols+`
		FROM bots
		WHERE active_run_id IS NOT NULL
		  AND deleted_at IS NULL
		  AND updated_at >= $1
		  AND updated_at <= $2
		ORDER BY updated_at ASC, id ASC
		LIMIT $3`,
		since, staleBefore, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Bot, 0)
	for rows.Next() {
		b, err := scanBot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *PostgresStore) DeleteStreamingMessageIfEmpty(ctx context.Context, userID, botID, msgID string) (bool, error) {
	tag, err := s.db.Exec(ctx, `
		DELETE FROM messages
		WHERE id = $1
		  AND user_id = $2
		  AND bot_id = $3
		  AND status = 'streaming'
		  AND btrim(content) = ''`,
		msgID, userID, botID,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (s *PostgresStore) FailStreamingMessageIfStreaming(ctx context.Context, userID, botID, msgID string, updatedAt time.Time) (Message, bool, error) {
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	} else {
		updatedAt = updatedAt.UTC()
	}
	row := s.db.QueryRow(ctx, `
		UPDATE messages
		SET status = 'failed',
		    updated_at = $4
		WHERE id = $1
		  AND user_id = $2
		  AND bot_id = $3
		  AND status = 'streaming'
		RETURNING `+messageSelectCols,
		msgID, userID, botID, updatedAt,
	)
	msg, err := scanMessage(row)
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, pgx.ErrNoRows) {
			return Message{}, false, nil
		}
		return Message{}, false, err
	}
	return msg, true, nil
}

func (s *PostgresStore) ClearBotActiveRunIfMatch(ctx context.Context, userID, botID, expectedRunID string, now time.Time) (bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE bots
		SET active_run_id = NULL,
		    updated_at = $4
		WHERE id = $1
		  AND user_id = $2
		  AND deleted_at IS NULL
		  AND active_run_id = $3`,
		botID, userID, expectedRunID, now,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}
