package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const turnContextSelectCols = `message_id::text, user_id::text, bot_id::text, segment_id::text, memory_block, dynamic_block, attachment_block, once_tags, created_at`

func scanMessageTurnContext(row pgx.Row) (MessageTurnContext, error) {
	var tc MessageTurnContext
	var onceTagsRaw []byte
	err := row.Scan(
		&tc.MessageID, &tc.UserID, &tc.BotID, &tc.SegmentID,
		&tc.MemoryBlock, &tc.DynamicBlock, &tc.AttachmentBlock, &onceTagsRaw, &tc.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return MessageTurnContext{}, ErrNotFound
	}
	if err != nil {
		return MessageTurnContext{}, err
	}
	if len(onceTagsRaw) > 0 && string(onceTagsRaw) != "null" {
		var tags []string
		if json.Unmarshal(onceTagsRaw, &tags) == nil && len(tags) > 0 {
			tc.OnceTags = tags
		}
	}
	return tc, nil
}

func isValidCompactionState(state string) bool {
	switch state {
	case CompactionStateNormal, CompactionStateVerify, CompactionStateSuspended:
		return true
	default:
		return false
	}
}

func mergeToolClearMarks(existing []ToolClearMark, mark ToolClearMark, now time.Time) ([]ToolClearMark, int64) {
	mark.ToolCallID = strings.TrimSpace(mark.ToolCallID)
	out := make([]ToolClearMark, 0, len(existing)+1)
	var maxSeq int64
	for _, m := range existing {
		if m.ToolSeq > maxSeq {
			maxSeq = m.ToolSeq
		}
		if mark.ToolCallID != "" && m.ToolCallID == mark.ToolCallID {
			continue
		}
		out = append(out, m)
	}
	if mark.ToolCallID != "" {
		if mark.ClearedAt.IsZero() {
			mark.ClearedAt = now
		} else {
			mark.ClearedAt = mark.ClearedAt.UTC()
		}
		out = append(out, mark)
	}
	if mark.ToolSeq > maxSeq {
		maxSeq = mark.ToolSeq
	}
	if len(out) > MaxTopicToolClearMarks {
		out = out[len(out)-MaxTopicToolClearMarks:]
	}
	return out, maxSeq
}

func (s *PostgresStore) SaveMessageTurnContextOnce(ctx context.Context, tc MessageTurnContext) (MessageTurnContext, bool, error) {
	msgID := strings.TrimSpace(tc.MessageID)
	userID := strings.TrimSpace(tc.UserID)
	botID := strings.TrimSpace(tc.BotID)
	if _, err := uuid.Parse(msgID); err != nil {
		return MessageTurnContext{}, false, ErrNotFound
	}
	if _, err := uuid.Parse(userID); err != nil {
		return MessageTurnContext{}, false, ErrNotFound
	}
	if _, err := uuid.Parse(botID); err != nil {
		return MessageTurnContext{}, false, ErrNotFound
	}
	var segID *string
	if tc.SegmentID != nil && strings.TrimSpace(*tc.SegmentID) != "" {
		trimmed := strings.TrimSpace(*tc.SegmentID)
		if _, err := uuid.Parse(trimmed); err != nil {
			return MessageTurnContext{}, false, fmt.Errorf("invalid segment_id: %w", err)
		}
		segID = &trimmed
	}
	onceTagsJSON := "[]"
	if len(tc.OnceTags) > 0 {
		if raw, err := json.Marshal(tc.OnceTags); err == nil {
			onceTagsJSON = string(raw)
		}
	}
	createdAt := tc.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	} else {
		createdAt = createdAt.UTC()
	}

	var (
		out     MessageTurnContext
		created bool
	)
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		pgTx := tx.(*PostgresStore)
		var msgExists int
		if err := pgTx.db.QueryRow(ctx, `
			SELECT 1 FROM messages
			WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid`,
			msgID, userID, botID,
		).Scan(&msgExists); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if segID != nil {
			var segExists int
			if err := pgTx.db.QueryRow(ctx, `
				SELECT 1 FROM topic_segments
				WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid`,
				*segID, userID, botID,
			).Scan(&segExists); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrNotFound
				}
				return err
			}
		}

		inserted, err := scanMessageTurnContext(pgTx.db.QueryRow(ctx, `
			INSERT INTO message_turn_contexts (
				message_id, user_id, bot_id, segment_id,
				memory_block, dynamic_block, attachment_block, once_tags, created_at
			)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5, $6, $7, $8::jsonb, $9)
			ON CONFLICT (message_id) DO NOTHING
			RETURNING `+turnContextSelectCols,
			msgID, userID, botID, segID,
			tc.MemoryBlock, tc.DynamicBlock, tc.AttachmentBlock, onceTagsJSON, createdAt,
		))
		if err == nil {
			out = inserted
			created = true
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}

		// Row already existed: return the immutable first-send snapshot scoped strictly by user_id & bot_id.
		existing, err := scanMessageTurnContext(pgTx.db.QueryRow(ctx, `
			SELECT `+turnContextSelectCols+`
			FROM message_turn_contexts
			WHERE message_id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid`,
			msgID, userID, botID,
		))
		if err != nil {
			return err
		}
		out = existing
		created = false
		return nil
	})
	if err != nil {
		return MessageTurnContext{}, false, err
	}
	return out, created, nil
}

func (s *PostgresStore) ListMessageTurnContextsByIDs(ctx context.Context, userID string, messageIDs []string) (map[string]MessageTurnContext, error) {
	out := make(map[string]MessageTurnContext)
	if len(messageIDs) == 0 {
		return out, nil
	}
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return out, nil
	}
	validIDs := make([]string, 0, len(messageIDs))
	seen := make(map[string]struct{}, len(messageIDs))
	for _, id := range messageIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, err := uuid.Parse(id); err != nil {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		validIDs = append(validIDs, id)
	}
	if len(validIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+turnContextSelectCols+`
		FROM message_turn_contexts
		WHERE user_id = $1::uuid AND message_id = ANY($2::uuid[])`,
		strings.TrimSpace(userID), validIDs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		tc, scanErr := scanMessageTurnContext(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out[tc.MessageID] = tc
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateTopicSegmentCompaction(ctx context.Context, userID, segmentID string, patch TopicSegmentCompactionPatch) (TopicSegment, error) {
	if _, err := uuid.Parse(strings.TrimSpace(segmentID)); err != nil {
		return TopicSegment{}, ErrNotFound
	}
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return TopicSegment{}, ErrNotFound
	}
	state := strings.TrimSpace(patch.CompactionState)
	if state != "" && !isValidCompactionState(state) {
		return TopicSegment{}, fmt.Errorf("invalid compaction_state %q", state)
	}
	inc := 0
	if patch.IncrementCount {
		inc = 1
	}
	return scanTopicSegment(s.db.QueryRow(ctx, `
		UPDATE topic_segments
		SET compacted_through_seq = GREATEST(compacted_through_seq, $3),
		    compaction_summary = $4,
		    compaction_state = CASE WHEN $5 <> '' THEN $5 ELSE compaction_state END,
		    compaction_count = compaction_count + $6,
		    pending_compaction_summary = '',
		    pending_compacted_through_seq = 0,
		    pending_compaction_created_at = NULL,
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid
		RETURNING `+segmentSelectCols,
		strings.TrimSpace(segmentID), strings.TrimSpace(userID),
		patch.CompactedThroughSeq, patch.CompactionSummary, state, inc,
	))
}

func (s *PostgresStore) UpdateTopicSegmentPromptTelemetry(ctx context.Context, userID, segmentID string, measuredInput, estInput int64, wasCompacted bool, nextState string) error {
	if _, err := uuid.Parse(strings.TrimSpace(segmentID)); err != nil {
		return ErrNotFound
	}
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return ErrNotFound
	}
	state := strings.TrimSpace(nextState)
	if state != "" && !isValidCompactionState(state) {
		return fmt.Errorf("invalid compaction_state %q", state)
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE topic_segments
		SET last_prompt_input_tokens = $3,
		    last_prompt_est_tokens = $4,
		    last_prompt_was_compacted = $5,
		    compaction_state = CASE WHEN $6 <> '' THEN $6 ELSE compaction_state END,
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid`,
		strings.TrimSpace(segmentID), strings.TrimSpace(userID),
		measuredInput, estInput, wasCompacted, state,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) AppendTopicSegmentToolClearMark(ctx context.Context, userID, segmentID string, mark ToolClearMark) error {
	if _, err := uuid.Parse(strings.TrimSpace(segmentID)); err != nil {
		return ErrNotFound
	}
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return ErrNotFound
	}
	return s.InTx(ctx, func(ctx context.Context, tx Store) error {
		pgTx := tx.(*PostgresStore)
		cur, err := scanTopicSegment(pgTx.db.QueryRow(ctx, `
			SELECT `+segmentSelectCols+`
			FROM topic_segments
			WHERE id = $1::uuid AND user_id = $2::uuid
			FOR UPDATE`,
			strings.TrimSpace(segmentID), strings.TrimSpace(userID),
		))
		if err != nil {
			return err
		}
		nextMarks, maxSeq := mergeToolClearMarks(cur.ToolClearMarks, mark, time.Now().UTC())
		if cur.ToolOutputsClearedThrough > maxSeq {
			maxSeq = cur.ToolOutputsClearedThrough
		}
		marksJSON := "[]"
		if len(nextMarks) > 0 {
			raw, mErr := json.Marshal(nextMarks)
			if mErr != nil {
				return mErr
			}
			marksJSON = string(raw)
		}
		tag, err := pgTx.db.Exec(ctx, `
			UPDATE topic_segments
			SET tool_clear_marks = $3::jsonb,
			    tool_outputs_cleared_through = GREATEST(tool_outputs_cleared_through, $4),
			    updated_at = now()
			WHERE id = $1::uuid AND user_id = $2::uuid`,
			strings.TrimSpace(segmentID), strings.TrimSpace(userID), marksJSON, maxSeq,
		)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

const toolStepSelectCols = `id::text, user_id::text, bot_id::text, assistant_message_id::text, step_index, assistant_text, tool_calls, tool_results, created_at`

func scanMessageToolStep(row pgx.Row) (MessageToolStep, error) {
	var st MessageToolStep
	var callsRaw, resultsRaw []byte
	err := row.Scan(
		&st.ID, &st.UserID, &st.BotID, &st.AssistantMessageID,
		&st.StepIndex, &st.AssistantText, &callsRaw, &resultsRaw, &st.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return MessageToolStep{}, ErrNotFound
	}
	if err != nil {
		return MessageToolStep{}, err
	}
	if len(callsRaw) > 0 && string(callsRaw) != "null" {
		var calls []PersistedToolCall
		if json.Unmarshal(callsRaw, &calls) == nil && len(calls) > 0 {
			st.ToolCalls = calls
		}
	}
	if len(resultsRaw) > 0 && string(resultsRaw) != "null" {
		var results []PersistedToolResult
		if json.Unmarshal(resultsRaw, &results) == nil && len(results) > 0 {
			st.ToolResults = results
		}
	}
	return st, nil
}

func (s *PostgresStore) SaveMessageToolSteps(ctx context.Context, userID, botID, assistantMessageID string, steps []MessageToolStep) error {
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return ErrNotFound
	}
	if _, err := uuid.Parse(strings.TrimSpace(botID)); err != nil {
		return ErrNotFound
	}
	if _, err := uuid.Parse(strings.TrimSpace(assistantMessageID)); err != nil {
		return ErrNotFound
	}
	return s.InTx(ctx, func(ctx context.Context, tx Store) error {
		pgTx := tx.(*PostgresStore)
		var exists int
		if err := pgTx.db.QueryRow(ctx, `
			SELECT 1 FROM messages
			WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid`,
			strings.TrimSpace(assistantMessageID), strings.TrimSpace(userID), strings.TrimSpace(botID),
		).Scan(&exists); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}

		if len(steps) == 0 {
			if _, err := pgTx.db.Exec(ctx, `
				DELETE FROM message_tool_steps
				WHERE user_id = $1::uuid AND bot_id = $2::uuid AND assistant_message_id = $3::uuid`,
				strings.TrimSpace(userID), strings.TrimSpace(botID), strings.TrimSpace(assistantMessageID),
			); err != nil {
				return err
			}
			return nil
		}

		keepIndices := make([]int, 0, len(steps))
		now := time.Now().UTC()
		for _, step := range steps {
			stepID := strings.TrimSpace(step.ID)
			if stepID == "" {
				stepID = uuid.NewString()
			}
			callsJSON := "[]"
			if len(step.ToolCalls) > 0 {
				raw, err := json.Marshal(step.ToolCalls)
				if err != nil {
					return err
				}
				callsJSON = string(raw)
			}
			resultsJSON := "[]"
			if len(step.ToolResults) > 0 {
				raw, err := json.Marshal(step.ToolResults)
				if err != nil {
					return err
				}
				resultsJSON = string(raw)
			}
			createdAt := step.CreatedAt
			if createdAt.IsZero() {
				createdAt = now
			} else {
				createdAt = createdAt.UTC()
			}
			if _, err := pgTx.db.Exec(ctx, `
				INSERT INTO message_tool_steps (
					id, user_id, bot_id, assistant_message_id, step_index,
					assistant_text, tool_calls, tool_results, created_at
				)
				VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5, $6, $7::jsonb, $8::jsonb, $9)
				ON CONFLICT (assistant_message_id, step_index) DO UPDATE
				SET assistant_text = EXCLUDED.assistant_text,
				    tool_calls = EXCLUDED.tool_calls,
				    tool_results = EXCLUDED.tool_results`,
				stepID, strings.TrimSpace(userID), strings.TrimSpace(botID), strings.TrimSpace(assistantMessageID),
				step.StepIndex, step.AssistantText, callsJSON, resultsJSON, createdAt,
			); err != nil {
				return err
			}
			keepIndices = append(keepIndices, step.StepIndex)
		}

		if _, err := pgTx.db.Exec(ctx, `
			DELETE FROM message_tool_steps
			WHERE user_id = $1::uuid AND bot_id = $2::uuid AND assistant_message_id = $3::uuid
			  AND NOT (step_index = ANY($4::int[]))`,
			strings.TrimSpace(userID), strings.TrimSpace(botID), strings.TrimSpace(assistantMessageID), keepIndices,
		); err != nil {
			return err
		}
		return nil
	})
}

func (s *PostgresStore) ListMessageToolStepsByAssistantIDs(ctx context.Context, userID, botID string, assistantMessageIDs []string) (map[string][]MessageToolStep, error) {
	out := make(map[string][]MessageToolStep)
	if len(assistantMessageIDs) == 0 {
		return out, nil
	}
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return out, nil
	}
	if _, err := uuid.Parse(strings.TrimSpace(botID)); err != nil {
		return out, nil
	}
	validIDs := make([]string, 0, len(assistantMessageIDs))
	seen := make(map[string]struct{}, len(assistantMessageIDs))
	for _, id := range assistantMessageIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, err := uuid.Parse(id); err != nil {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		validIDs = append(validIDs, id)
	}
	if len(validIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+toolStepSelectCols+`
		FROM message_tool_steps
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND assistant_message_id = ANY($3::uuid[])
		ORDER BY assistant_message_id ASC, step_index ASC`,
		strings.TrimSpace(userID), strings.TrimSpace(botID), validIDs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		st, scanErr := scanMessageToolStep(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out[st.AssistantMessageID] = append(out[st.AssistantMessageID], st)
	}
	return out, rows.Err()
}

func (s *PostgresStore) PruneOldCompactedToolSteps(ctx context.Context, olderThan time.Time, limit int) (int64, error) {
	if limit <= 0 {
		limit = 500
	}
	tag, err := s.db.Exec(ctx, `
		WITH doomed AS (
			SELECT s.id
			FROM message_tool_steps s
			JOIN messages m ON m.id = s.assistant_message_id
			JOIN topic_segments ts ON ts.id = m.topic_segment_id
			WHERE s.created_at < $1
			  AND (ts.status = 'closed' OR m.seq <= ts.compacted_through_seq)
			ORDER BY s.created_at ASC
			LIMIT $2
		)
		DELETE FROM message_tool_steps
		WHERE id IN (SELECT id FROM doomed)`,
		olderThan.UTC(), limit,
	)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
