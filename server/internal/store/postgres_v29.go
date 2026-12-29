package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// SwitchTopicSegmentAtomic atomically closes ExpectedOpenSegID and inserts a fresh open
// topic segment inside a single PostgreSQL transaction protected by a per-(user,bot)
// advisory lock and row-level FOR UPDATE lock.
//
// If ExpectedOpenSegID has already been closed concurrently, switched=false is returned
// along with the closed segment and the current latest open segment (if any) without
// creating duplicate open segments or empty segments.
func (s *PostgresStore) SwitchTopicSegmentAtomic(
	ctx context.Context,
	in SwitchTopicSegmentInput,
) (*TopicSegment, TopicSegment, bool, error) {
	userID := strings.TrimSpace(in.UserID)
	botID := strings.TrimSpace(in.BotID)
	expectedID := strings.TrimSpace(in.ExpectedOpenSegID)
	if userID == "" || botID == "" || expectedID == "" {
		return nil, TopicSegment{}, false, ErrNotFound
	}
	if in.NewStartSeq <= 0 {
		return nil, TopicSegment{}, false, fmt.Errorf("invalid new_start_seq %d: must be > 0", in.NewStartSeq)
	}
	if in.ClosedEndSeq < 0 || (in.ClosedEndSeq > 0 && in.ClosedEndSeq >= in.NewStartSeq) {
		return nil, TopicSegment{}, false, fmt.Errorf("invalid closed_end_seq %d for new_start_seq %d", in.ClosedEndSeq, in.NewStartSeq)
	}
	now := in.Now.UTC()
	if in.Now.IsZero() {
		now = time.Now().UTC()
	}
	newSegID := strings.TrimSpace(in.NewSegmentID)
	if newSegID == "" {
		newSegID = uuid.NewString()
	}
	routingMetaJSON := string(normalizeRoutingMetaJSON(in.RoutingMeta))
	userMsgID := strings.TrimSpace(in.UserMessageID)

	var (
		closedOld *TopicSegment
		activeNew TopicSegment
		switched  bool
	)

	err := s.InTx(ctx, func(txCtx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)

		if _, err := ptx.db.Exec(txCtx,
			`SELECT pg_advisory_xact_lock(hashtextextended('topic_seg:' || $1 || ':' || $2, 0))`,
			userID, botID,
		); err != nil {
			return err
		}

		cur, err := scanTopicSegment(ptx.db.QueryRow(txCtx, `
			SELECT `+segmentSelectCols+`
			FROM topic_segments
			WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid
			FOR UPDATE`, expectedID, userID, botID))
		if err != nil {
			return err
		}

		var closedSeg TopicSegment
		if cur.Status != TopicSegmentOpen {
			latestOpen, openErr := scanTopicSegment(ptx.db.QueryRow(txCtx, `
				SELECT `+segmentSelectCols+`
				FROM topic_segments
				WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status = 'open'
				ORDER BY start_seq DESC, created_at DESC
				LIMIT 1`, userID, botID))
			if openErr != nil && !errors.Is(openErr, ErrNotFound) {
				return openErr
			}
			if openErr == nil {
				closedCopy := cur
				closedOld = &closedCopy
				activeNew = latestOpen
				switched = false
				return nil
			}
			// cur was already closed (e.g. concurrent manual CloseTopicSegment) and no open
			// segment exists: keep cur closed with its original ended_at and create a fresh
			// open segment directly under the same advisory lock.
			closedSeg = cur
		} else {
			closedEndSeq := in.ClosedEndSeq
			if closedEndSeq <= 0 {
				closedEndSeq = cur.EndSeq
				if closedEndSeq >= in.NewStartSeq {
					closedEndSeq = in.NewStartSeq - 1
				}
			}

			var closeErr error
			closedSeg, closeErr = scanTopicSegment(ptx.db.QueryRow(txCtx, `
				UPDATE topic_segments
				SET status = 'closed',
				    end_seq = $4,
				    ended_at = $5,
				    pending_compaction_summary = '',
				    pending_compacted_through_seq = 0,
				    pending_compaction_created_at = NULL,
				    updated_at = $5
				WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid
				RETURNING `+segmentSelectCols,
				expectedID, userID, botID, closedEndSeq, now,
			))
			if closeErr != nil {
				return closeErr
			}
		}

		insertedNew, err := scanTopicSegment(ptx.db.QueryRow(txCtx, `
			INSERT INTO topic_segments (
				id, bot_id, user_id, start_seq, end_seq, summary, key_entities,
				loaded_tools, tool_outputs_cleared_through,
				compacted_through_seq, compaction_summary, compaction_state, compaction_count,
				last_prompt_input_tokens, last_prompt_est_tokens, last_prompt_was_compacted, tool_clear_marks,
				procedural_snapshot, status,
				last_user_interaction_at, carryover_summary, routing_meta,
				created_at, updated_at
			)
			VALUES (
				$1::uuid, $2::uuid, $3::uuid, $4, $4, '', '{}'::text[],
				'[]'::jsonb, 0,
				0, '', 'normal', 0,
				0, 0, false, '[]'::jsonb,
				$5, 'open',
				$6, $7, $8::jsonb,
				$6, $6
			)
			RETURNING `+segmentSelectCols,
			newSegID, botID, userID, in.NewStartSeq,
			in.ProceduralSnapshot, now, in.CarryoverSummary, routingMetaJSON,
		))
		if err != nil {
			return err
		}

		if userMsgID != "" {
			tag, err := ptx.db.Exec(txCtx, `
				UPDATE messages
				SET topic_segment_id = $4::uuid,
				    updated_at = $5
				WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid`,
				userMsgID, userID, botID, insertedNew.ID, now,
			)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return ErrNotFound
			}
		}

		closedOld = &closedSeg
		activeNew = insertedNew
		switched = true
		return nil
	})
	if err != nil {
		return nil, TopicSegment{}, false, err
	}
	return closedOld, activeNew, switched, nil
}

// UpdateTopicSegmentLastUserInteraction monotonically advances last_user_interaction_at
// on an open topic segment owned by (userID, botID). Closed segments and older timestamps
// are silently ignored (0 rows affected).
func (s *PostgresStore) UpdateTopicSegmentLastUserInteraction(
	ctx context.Context,
	userID, botID, segmentID string,
	at time.Time,
) error {
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	segmentID = strings.TrimSpace(segmentID)
	if userID == "" || botID == "" || segmentID == "" {
		return ErrNotFound
	}
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}

	_, err := s.db.Exec(ctx, `
		UPDATE topic_segments
		SET last_user_interaction_at = $4,
		    updated_at = now()
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND bot_id = $3::uuid
		  AND status = 'open'
		  AND COALESCE(last_user_interaction_at, to_timestamp(0)) < $4`,
		segmentID, userID, botID, at,
	)
	return err
}

// UpdateTopicSegmentPreheat conditionally writes a background-preheated rolling summary
// to an open topic segment only if throughSeq strictly advances preheated_through_seq.
func (s *PostgresStore) UpdateTopicSegmentPreheat(
	ctx context.Context,
	userID, botID, segmentID, summary string,
	throughSeq int64,
	at time.Time,
) (bool, error) {
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	segmentID = strings.TrimSpace(segmentID)
	if userID == "" || botID == "" || segmentID == "" {
		return false, ErrNotFound
	}
	if throughSeq < 0 {
		return false, nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}

	tag, err := s.db.Exec(ctx, `
		UPDATE topic_segments
		SET preheated_summary = $4,
		    preheated_through_seq = $5,
		    preheated_at = $6,
		    updated_at = now()
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND bot_id = $3::uuid
		  AND status = 'open'
		  AND preheated_through_seq < $5`,
		segmentID, userID, botID, summary, throughSeq, at,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}
