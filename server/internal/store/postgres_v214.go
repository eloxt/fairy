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
