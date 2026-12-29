package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// UpdateTopicSegmentPendingCompaction conditionally persists a background pre-compaction
// snapshot into the independent pending_compaction_* columns without touching hot
// compacted_through_seq / compaction_summary / compaction_state / compaction_count.
func (s *PostgresStore) UpdateTopicSegmentPendingCompaction(
	ctx context.Context,
	userID, botID, segmentID string,
	expectedCompactedThroughSeq, pendingThroughSeq int64,
	pendingSummary string,
	createdAt time.Time,
) (bool, error) {
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	segmentID = strings.TrimSpace(segmentID)
	pendingSummary = strings.TrimSpace(pendingSummary)
	if _, err := uuid.Parse(userID); err != nil {
		return false, ErrNotFound
	}
	if _, err := uuid.Parse(botID); err != nil {
		return false, ErrNotFound
	}
	if _, err := uuid.Parse(segmentID); err != nil {
		return false, ErrNotFound
	}
	if expectedCompactedThroughSeq < 0 || pendingThroughSeq <= 0 || pendingThroughSeq <= expectedCompactedThroughSeq || pendingSummary == "" {
		return false, nil
	}
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	} else {
		createdAt = createdAt.UTC()
	}

	tag, err := s.db.Exec(ctx, `
		UPDATE topic_segments
		SET pending_compaction_summary = $6,
		    pending_compacted_through_seq = $5,
		    pending_compaction_created_at = $7,
		    updated_at = now()
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND bot_id = $3::uuid
		  AND status = 'open'
		  AND compaction_state = 'normal'
		  AND compacted_through_seq = $4
		  AND compacted_through_seq < $5
		  AND pending_compacted_through_seq < $5`,
		segmentID, userID, botID, expectedCompactedThroughSeq, pendingThroughSeq, pendingSummary, createdAt,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// PromotePendingCompactionAtomic performs a single-statement CAS promotion of the pending
// pre-compaction snapshot into active compacted_through_seq / compaction_summary while
// clearing pending_compaction_* columns atomically.
func (s *PostgresStore) PromotePendingCompactionAtomic(
	ctx context.Context,
	userID, botID, segmentID string,
	expectedPendingThroughSeq int64,
	newState string,
) (TopicSegment, bool, error) {
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	segmentID = strings.TrimSpace(segmentID)
	if _, err := uuid.Parse(userID); err != nil {
		return TopicSegment{}, false, ErrNotFound
	}
	if _, err := uuid.Parse(botID); err != nil {
		return TopicSegment{}, false, ErrNotFound
	}
	if _, err := uuid.Parse(segmentID); err != nil {
		return TopicSegment{}, false, ErrNotFound
	}
	if expectedPendingThroughSeq <= 0 {
		return TopicSegment{}, false, nil
	}
	state := strings.TrimSpace(newState)
	if state == "" {
		state = CompactionStateVerify
	}
	if !isValidCompactionState(state) {
		return TopicSegment{}, false, fmt.Errorf("invalid compaction_state %q", state)
	}

	seg, err := scanTopicSegment(s.db.QueryRow(ctx, `
		UPDATE topic_segments
		SET compacted_through_seq = pending_compacted_through_seq,
		    compaction_summary = pending_compaction_summary,
		    compaction_state = $5,
		    compaction_count = compaction_count + 1,
		    pending_compaction_summary = '',
		    pending_compacted_through_seq = 0,
		    pending_compaction_created_at = NULL,
		    updated_at = now()
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND bot_id = $3::uuid
		  AND status = 'open'
		  AND compaction_state = 'normal'
		  AND pending_compacted_through_seq = $4
		  AND pending_compacted_through_seq > compacted_through_seq
		  AND pending_compaction_summary <> ''
		RETURNING `+segmentSelectCols,
		segmentID, userID, botID, expectedPendingThroughSeq, state,
	))
	if errors.Is(err, ErrNotFound) || errors.Is(err, pgx.ErrNoRows) {
		return TopicSegment{}, false, nil
	}
	if err != nil {
		return TopicSegment{}, false, err
	}
	return seg, true, nil
}

// ClearPendingCompaction clears pending_compaction_* columns on the tenant-scoped segment.
// When minAffectedSeq <= 0, clears unconditionally; when minAffectedSeq > 0, clears only
// when pending_compacted_through_seq >= minAffectedSeq (e.g. RetryMessage invalidation).
func (s *PostgresStore) ClearPendingCompaction(
	ctx context.Context,
	userID, botID, segmentID string,
	minAffectedSeq int64,
) error {
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	segmentID = strings.TrimSpace(segmentID)
	if _, err := uuid.Parse(userID); err != nil {
		return nil
	}
	if _, err := uuid.Parse(botID); err != nil {
		return nil
	}
	if _, err := uuid.Parse(segmentID); err != nil {
		return nil
	}

	if minAffectedSeq <= 0 {
		_, err := s.db.Exec(ctx, `
			UPDATE topic_segments
			SET pending_compaction_summary = '',
			    pending_compacted_through_seq = 0,
			    pending_compaction_created_at = NULL,
			    updated_at = now()
			WHERE id = $1::uuid
			  AND user_id = $2::uuid
			  AND bot_id = $3::uuid
			  AND (pending_compacted_through_seq > 0 OR pending_compaction_summary <> '' OR pending_compaction_created_at IS NOT NULL)`,
			segmentID, userID, botID,
		)
		return err
	}

	_, err := s.db.Exec(ctx, `
		UPDATE topic_segments
		SET pending_compaction_summary = '',
		    pending_compacted_through_seq = 0,
		    pending_compaction_created_at = NULL,
		    updated_at = now()
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND bot_id = $3::uuid
		  AND pending_compacted_through_seq >= $4`,
		segmentID, userID, botID, minAffectedSeq,
	)
	return err
}

// FilterOwnedMessageIDs returns the subset of ids that exist in messages for (userID, botID)
// and are active (excluding superseded, failed, and empty carrier shells).
// Invalid or forged non-UUID inputs are silently ignored (fail-closed) without SQL cast errors.
func (s *PostgresStore) FilterOwnedMessageIDs(
	ctx context.Context,
	userID, botID string,
	ids []string,
) (map[string]struct{}, error) {
	out := make(map[string]struct{})
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	if _, err := uuid.Parse(userID); err != nil {
		return out, nil
	}
	if _, err := uuid.Parse(botID); err != nil {
		return out, nil
	}
	validIDs := dedupeValidUUIDs(ids)
	if len(validIDs) == 0 {
		return out, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT id::text
		FROM messages
		WHERE user_id = $1::uuid
		  AND bot_id = $2::uuid
		  AND id = ANY($3::uuid[])
		  AND role <> 'system_event'
		  AND status NOT IN ('superseded', 'failed')
		  AND NOT (is_carrier AND btrim(content) = '')`,
		userID, botID, validIDs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			return nil, scanErr
		}
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			out[trimmed] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// FilterOwnedAttachmentIDs returns the subset of ids that exist in attachments for (userID, botID).
// Invalid or forged non-UUID inputs are silently ignored (fail-closed) without SQL cast errors.
func (s *PostgresStore) FilterOwnedAttachmentIDs(
	ctx context.Context,
	userID, botID string,
	ids []string,
) (map[string]struct{}, error) {
	out := make(map[string]struct{})
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	if _, err := uuid.Parse(userID); err != nil {
		return out, nil
	}
	if _, err := uuid.Parse(botID); err != nil {
		return out, nil
	}
	validIDs := dedupeValidUUIDs(ids)
	if len(validIDs) == 0 {
		return out, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT id::text
		FROM attachments
		WHERE user_id = $1::uuid
		  AND bot_id = $2::uuid
		  AND id = ANY($3::uuid[])`,
		userID, botID, validIDs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			return nil, scanErr
		}
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			out[trimmed] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func dedupeValidUUIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		u, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		canonical := u.String()
		if _, dup := seen[canonical]; dup {
			continue
		}
		seen[canonical] = struct{}{}
		out = append(out, canonical)
	}
	return out
}
