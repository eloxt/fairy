package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/eloxt/fairy/shared/protocol"
)

func (s *PostgresStore) UpdateTopicSegmentToolState(ctx context.Context, userID, segmentID string, loadedTools []string, clearedThrough *int64) (TopicSegment, error) {
	if _, err := uuid.Parse(strings.TrimSpace(segmentID)); err != nil {
		return TopicSegment{}, ErrNotFound
	}
	var updated TopicSegment
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		pgTx := tx.(*PostgresStore)
		cur, err := scanTopicSegment(pgTx.db.QueryRow(ctx, `
			SELECT `+segmentSelectCols+`
			FROM topic_segments
			WHERE id = $1::uuid AND user_id = $2::uuid
			FOR UPDATE`,
			segmentID, userID,
		))
		if err != nil {
			return err
		}
		merged := cur.LoadedTools
		if len(loadedTools) > 0 {
			merged = mergeMonotonicTools(cur.LoadedTools, loadedTools)
		}
		loadedJSON := "[]"
		if len(merged) > 0 {
			if raw, mErr := json.Marshal(merged); mErr == nil {
				loadedJSON = string(raw)
			}
		}
		nextCleared := cur.ToolOutputsClearedThrough
		if clearedThrough != nil && *clearedThrough > nextCleared {
			nextCleared = *clearedThrough
		}
		seg, err := scanTopicSegment(pgTx.db.QueryRow(ctx, `
			UPDATE topic_segments
			SET loaded_tools = $3::jsonb,
			    tool_outputs_cleared_through = GREATEST(tool_outputs_cleared_through, $4),
			    updated_at = now()
			WHERE id = $1::uuid AND user_id = $2::uuid
			RETURNING `+segmentSelectCols,
			segmentID, userID, loadedJSON, nextCleared,
		))
		if err != nil {
			return err
		}
		updated = seg
		return nil
	})
	if err != nil {
		return TopicSegment{}, err
	}
	return updated, nil
}

func (s *PostgresStore) AppendMessageToolTraces(ctx context.Context, userID, botID, msgID string, traces []protocol.ToolTraceDTO, citations []protocol.CitationDTO) (Message, error) {
	if _, err := uuid.Parse(strings.TrimSpace(msgID)); err != nil {
		return Message{}, ErrNotFound
	}
	cur, err := s.GetMessageByID(ctx, userID, botID, msgID)
	if err != nil {
		return Message{}, err
	}
	nextTraces := append([]protocol.ToolTraceDTO(nil), cur.ToolTraces...)
	if len(traces) > 0 {
		nextTraces = append(nextTraces, traces...)
	}
	nextCitations := mergeCitations(cur.Citations, citations)

	tracesJSON := "[]"
	if len(nextTraces) > 0 {
		if raw, mErr := json.Marshal(nextTraces); mErr == nil {
			tracesJSON = string(raw)
		}
	}
	citationsJSON := "[]"
	if len(nextCitations) > 0 {
		if raw, mErr := json.Marshal(nextCitations); mErr == nil {
			citationsJSON = string(raw)
		}
	}

	return scanMessage(s.db.QueryRow(ctx, `
		UPDATE messages
		SET tool_traces = $4::jsonb,
		    citations = $5::jsonb,
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid
		RETURNING `+messageSelectCols,
		msgID, userID, botID, tracesJSON, citationsJSON,
	))
}

func (s *PostgresStore) ClaimToolApprovalForExecutionWithAudit(ctx context.Context, userID, approvalID string, audit ToolApprovalDecisionAudit, now time.Time) (ToolApproval, bool, error) {
	return s.transitionPendingApproval(ctx, userID, approvalID, protocol.ToolApprovalExecuting, audit, now)
}

func (s *PostgresStore) CancelToolApprovalWithAudit(ctx context.Context, userID, approvalID string, audit ToolApprovalDecisionAudit, now time.Time) (ToolApproval, bool, error) {
	return s.transitionPendingApproval(ctx, userID, approvalID, protocol.ToolApprovalCanceled, audit, now)
}

const toolOverflowCols = `user_id::text, ref_id, content, char_count, byte_size, tool_name, created_at, last_accessed_at, expires_at`

func scanToolOverflowBlob(row pgx.Row) (ToolOverflowBlob, error) {
	var b ToolOverflowBlob
	err := row.Scan(
		&b.UserID, &b.RefID, &b.Content, &b.CharCount, &b.ByteSize,
		&b.ToolName, &b.CreatedAt, &b.LastAccessedAt, &b.ExpiresAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ToolOverflowBlob{}, ErrNotFound
	}
	if err != nil {
		return ToolOverflowBlob{}, err
	}
	return b, nil
}

func (s *PostgresStore) UpsertToolOverflow(ctx context.Context, blob ToolOverflowBlob) (ToolOverflowBlob, error) {
	now := blob.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	content, _ := TruncateUTF8Bytes(blob.Content, ToolOverflowMaxSingleBytes)
	blob.Content = content
	if strings.TrimSpace(blob.RefID) == "" {
		blob.RefID = ComputeOverflowRefID(blob.Content)
	}
	blob.CharCount = utf8.RuneCountInString(blob.Content)
	blob.ByteSize = len(blob.Content)
	if blob.LastAccessedAt.IsZero() {
		blob.LastAccessedAt = now
	} else {
		blob.LastAccessedAt = blob.LastAccessedAt.UTC()
	}
	if blob.ExpiresAt.IsZero() {
		blob.ExpiresAt = now.Add(ToolOverflowDefaultTTL)
	} else {
		blob.ExpiresAt = blob.ExpiresAt.UTC()
	}

	var saved ToolOverflowBlob
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		pgTx := tx.(*PostgresStore)
		row := pgTx.db.QueryRow(ctx, `
			INSERT INTO tool_overflow_blobs (
				user_id, ref_id, content, char_count, byte_size, tool_name, created_at, last_accessed_at, expires_at
			)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (user_id, ref_id) DO UPDATE
			SET content = EXCLUDED.content,
			    char_count = EXCLUDED.char_count,
			    byte_size = EXCLUDED.byte_size,
			    tool_name = CASE WHEN EXCLUDED.tool_name <> '' THEN EXCLUDED.tool_name ELSE tool_overflow_blobs.tool_name END,
			    last_accessed_at = EXCLUDED.last_accessed_at,
			    expires_at = EXCLUDED.expires_at
			RETURNING `+toolOverflowCols,
			blob.UserID, blob.RefID, blob.Content, blob.CharCount, blob.ByteSize,
			blob.ToolName, now, blob.LastAccessedAt, blob.ExpiresAt,
		)
		var scanErr error
		saved, scanErr = scanToolOverflowBlob(row)
		if scanErr != nil {
			return scanErr
		}

		// Enforce per-user LRU quota atomically inside the same transaction:
		// max 100 blobs and max 20 MiB total bytes (evict oldest last_accessed_at first).
		if _, evictErr := pgTx.db.Exec(ctx, `
			WITH ranked AS (
				SELECT ref_id,
				       ROW_NUMBER() OVER (ORDER BY last_accessed_at DESC, ref_id DESC) AS rn,
				       SUM(byte_size) OVER (ORDER BY last_accessed_at DESC, ref_id DESC ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW) AS cum_bytes
				FROM tool_overflow_blobs
				WHERE user_id = $1::uuid
			)
			DELETE FROM tool_overflow_blobs
			WHERE user_id = $1::uuid
			  AND ref_id <> $2
			  AND ref_id IN (
				SELECT ref_id FROM ranked
				WHERE rn > $3 OR cum_bytes > $4
			  )`,
			blob.UserID, saved.RefID, ToolOverflowMaxUserCount, ToolOverflowMaxUserBytes,
		); evictErr != nil {
			return evictErr
		}
		return nil
	})
	if err != nil {
		return ToolOverflowBlob{}, err
	}

	return saved, nil
}

func (s *PostgresStore) GetToolOverflow(ctx context.Context, userID, refID string, now time.Time) (ToolOverflowBlob, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	row := s.db.QueryRow(ctx, `
		UPDATE tool_overflow_blobs
		SET last_accessed_at = $3
		WHERE user_id = $1::uuid
		  AND ref_id = $2
		  AND expires_at > $3
		RETURNING `+toolOverflowCols,
		userID, strings.TrimSpace(refID), now,
	)
	return scanToolOverflowBlob(row)
}

func (s *PostgresStore) DeleteExpiredToolOverflows(ctx context.Context, now time.Time, limit int) (int64, int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 {
		limit = 500
	}
	var deleted, freed int64
	err := s.db.QueryRow(ctx, `
		WITH doomed AS (
			SELECT user_id, ref_id, byte_size
			FROM tool_overflow_blobs
			WHERE expires_at <= $1
			ORDER BY expires_at ASC
			LIMIT $2
		),
		removed AS (
			DELETE FROM tool_overflow_blobs t
			USING doomed d
			WHERE t.user_id = d.user_id AND t.ref_id = d.ref_id
			RETURNING t.byte_size
		)
		SELECT COUNT(*), COALESCE(SUM(byte_size), 0) FROM removed`,
		now, limit,
	).Scan(&deleted, &freed)
	return deleted, freed, err
}

func (s *PostgresStore) GetToolOverflowStats(ctx context.Context) (ToolOverflowStats, error) {
	var st ToolOverflowStats
	err := s.db.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(SUM(byte_size), 0)
		FROM tool_overflow_blobs`,
	).Scan(&st.BlobCount, &st.TotalBytes)
	return st, err
}
