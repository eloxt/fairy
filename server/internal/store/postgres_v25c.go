package store

import (
	"context"
	"time"
)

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

func (s *PostgresStore) ListStaleStreamingMessages(ctx context.Context, since time.Time, limit int) ([]Message, error) {
	since = since.UTC()
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+messageSelectCols+`
		FROM messages
		WHERE status = 'streaming'
		  AND updated_at >= $1
		ORDER BY updated_at ASC, id ASC
		LIMIT $2`,
		since, limit,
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

func (s *PostgresStore) ListBotsWithActiveRunSince(ctx context.Context, since time.Time, limit int) ([]Bot, error) {
	since = since.UTC()
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+botSelectCols+`
		FROM bots
		WHERE active_run_id IS NOT NULL
		  AND deleted_at IS NULL
		  AND updated_at >= $1
		ORDER BY updated_at ASC, id ASC
		LIMIT $2`,
		since, limit,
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
