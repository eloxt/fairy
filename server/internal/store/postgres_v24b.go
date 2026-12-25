package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/eloxt/fairy/shared/protocol"
)

func cloneAnyMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		cp := make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
		return cp
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		cp := make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
		return cp
	}
	return out
}

func mergeUIBlocks(existing, added []protocol.UIBlockDTO) []protocol.UIBlockDTO {
	if len(added) == 0 {
		return existing
	}
	out := make([]protocol.UIBlockDTO, 0, len(existing)+len(added))
	indexByID := make(map[string]int, len(existing))
	for _, b := range existing {
		indexByID[b.BlockID] = len(out)
		out = append(out, b)
	}
	for _, b := range added {
		if b.BlockID != "" {
			if idx, ok := indexByID[b.BlockID]; ok {
				out[idx] = b
				continue
			}
			indexByID[b.BlockID] = len(out)
		}
		out = append(out, b)
	}
	return out
}

func (s *PostgresStore) AppendMessageUIBlocks(ctx context.Context, userID, botID, msgID string, blocks []protocol.UIBlockDTO) (Message, error) {
	if _, err := uuid.Parse(strings.TrimSpace(msgID)); err != nil {
		return Message{}, ErrNotFound
	}
	if !s.inTx {
		var out Message
		err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
			var txErr error
			out, txErr = tx.AppendMessageUIBlocks(ctx, userID, botID, msgID, blocks)
			return txErr
		})
		return out, err
	}
	existing, err := scanMessage(s.db.QueryRow(ctx, `
		SELECT `+messageSelectCols+` FROM messages
		WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid
		FOR UPDATE`,
		msgID, userID, botID,
	))
	if err != nil {
		return Message{}, err
	}
	merged := mergeUIBlocks(existing.UIBlocks, blocks)
	payload := "[]"
	if len(merged) > 0 {
		raw, err := json.Marshal(merged)
		if err != nil {
			return Message{}, err
		}
		payload = string(raw)
	}
	return scanMessage(s.db.QueryRow(ctx, `
		UPDATE messages
		SET ui_blocks = $4::jsonb,
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid
		RETURNING `+messageSelectCols,
		msgID, userID, botID, payload,
	))
}

func (s *PostgresStore) SetMessageTodoItems(ctx context.Context, userID, botID, msgID string, items []protocol.TodoItemDTO) (Message, error) {
	if _, err := uuid.Parse(strings.TrimSpace(msgID)); err != nil {
		return Message{}, ErrNotFound
	}
	payload := "[]"
	if len(items) > 0 {
		raw, err := json.Marshal(items)
		if err != nil {
			return Message{}, err
		}
		payload = string(raw)
	}
	return scanMessage(s.db.QueryRow(ctx, `
		UPDATE messages
		SET todo_items = $4::jsonb,
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid
		RETURNING `+messageSelectCols,
		msgID, userID, botID, payload,
	))
}

// StopExecutingToolApproval atomically transitions status 'executing' -> 'stopped' (CAS).
func (s *PostgresStore) StopExecutingToolApproval(ctx context.Context, userID, approvalID, resultSummary, errMsg string, now time.Time) (ToolApproval, bool, error) {
	if _, err := uuid.Parse(strings.TrimSpace(approvalID)); err != nil {
		return ToolApproval{}, false, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	row := s.db.QueryRow(ctx, `
		UPDATE tool_approvals
		SET status = 'stopped',
		    result_summary = CASE WHEN $3 <> '' THEN $3 ELSE result_summary END,
		    error_message = CASE WHEN $4 <> '' THEN $4 ELSE error_message END,
		    cancel_reason = 'user_stopped',
		    updated_at = $5
		WHERE id = $1::uuid AND user_id = $2::uuid AND status = 'executing'
		RETURNING `+toolApprovalCols,
		approvalID, userID, resultSummary, errMsg, now,
	)
	stopped, err := scanToolApproval(row)
	if err == nil {
		return stopped, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return ToolApproval{}, false, err
	}
	current, curErr := s.GetToolApprovalByID(ctx, userID, approvalID)
	if curErr != nil {
		return ToolApproval{}, false, curErr
	}
	return current, false, nil
}

func (s *PostgresStore) UpdateToolApprovalExecutionMeta(ctx context.Context, userID, approvalID, diffPreview, revealPath string, uiMeta map[string]any, now time.Time) (ToolApproval, error) {
	if _, err := uuid.Parse(strings.TrimSpace(approvalID)); err != nil {
		return ToolApproval{}, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	uiMetaJSON := "{}"
	if len(uiMeta) > 0 {
		if raw, err := json.Marshal(uiMeta); err == nil {
			uiMetaJSON = string(raw)
		}
	}
	return scanToolApproval(s.db.QueryRow(ctx, `
		UPDATE tool_approvals
		SET diff_preview = CASE WHEN $3 <> '' THEN $3 ELSE diff_preview END,
		    reveal_path = CASE WHEN $4 <> '' THEN $4 ELSE reveal_path END,
		    ui_meta = CASE WHEN $5::jsonb <> '{}'::jsonb THEN $5::jsonb ELSE ui_meta END,
		    updated_at = $6
		WHERE id = $1::uuid AND user_id = $2::uuid
		RETURNING `+toolApprovalCols,
		approvalID, userID, diffPreview, revealPath, uiMetaJSON, now,
	))
}

const toolQuestionCols = `id::text, user_id::text, bot_id::text, message_id::text, run_id::text, tool_call_id, questions_json, answers_json, continuation_state_enc, status, answered_by_message_id::text, answered_at, expires_at, created_at, updated_at`
const toolQuestionAliasedCols = `q.id::text, q.user_id::text, q.bot_id::text, q.message_id::text, q.run_id::text, q.tool_call_id, q.questions_json, q.answers_json, q.continuation_state_enc, q.status, q.answered_by_message_id::text, q.answered_at, q.expires_at, q.created_at, q.updated_at`

func scanToolQuestion(row pgx.Row) (ToolQuestion, error) {
	var (
		q            ToolQuestion
		status       string
		questionsRaw []byte
		answersRaw   []byte
	)
	err := row.Scan(
		&q.ID, &q.UserID, &q.BotID, &q.MessageID, &q.RunID,
		&q.ToolCallID, &questionsRaw, &answersRaw, &q.ContinuationStateEnc,
		&status, &q.AnsweredByMessageID, &q.AnsweredAt, &q.ExpiresAt,
		&q.CreatedAt, &q.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ToolQuestion{}, ErrNotFound
	}
	if err != nil {
		return ToolQuestion{}, err
	}
	q.Status = protocol.ToolQuestionStatus(status)
	if len(questionsRaw) > 0 && string(questionsRaw) != "null" {
		_ = json.Unmarshal(questionsRaw, &q.Questions)
	}
	if len(answersRaw) > 0 && string(answersRaw) != "null" {
		_ = json.Unmarshal(answersRaw, &q.Answers)
	}
	return q, nil
}

func (s *PostgresStore) CreateToolQuestion(ctx context.Context, q ToolQuestion) (ToolQuestion, error) {
	if q.ID == "" {
		q.ID = uuid.NewString()
	}
	if q.Status == "" {
		q.Status = protocol.ToolQuestionPending
	}
	questionsJSON, err := json.Marshal(q.Questions)
	if err != nil {
		return ToolQuestion{}, err
	}
	var answersJSON any
	if len(q.Answers) > 0 {
		raw, err := json.Marshal(q.Answers)
		if err != nil {
			return ToolQuestion{}, err
		}
		answersJSON = string(raw)
	}
	return scanToolQuestion(s.db.QueryRow(ctx, `
		INSERT INTO tool_questions (
			id, user_id, bot_id, message_id, run_id, tool_call_id,
			questions_json, answers_json, continuation_state_enc,
			status, answered_by_message_id, answered_at, expires_at
		)
		VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::uuid, $6,
			$7::jsonb, $8::jsonb, $9,
			$10, $11::uuid, $12, $13
		)
		RETURNING `+toolQuestionCols,
		q.ID, q.UserID, q.BotID, q.MessageID, q.RunID, q.ToolCallID,
		string(questionsJSON), answersJSON, q.ContinuationStateEnc,
		string(q.Status), q.AnsweredByMessageID, q.AnsweredAt, q.ExpiresAt.UTC(),
	))
}

func (s *PostgresStore) GetToolQuestionByID(ctx context.Context, userID, questionID string) (ToolQuestion, error) {
	if _, err := uuid.Parse(strings.TrimSpace(questionID)); err != nil {
		return ToolQuestion{}, ErrNotFound
	}
	return scanToolQuestion(s.db.QueryRow(ctx, `
		SELECT `+toolQuestionCols+`
		FROM tool_questions
		WHERE id = $1::uuid AND user_id = $2::uuid`,
		questionID, userID,
	))
}

func (s *PostgresStore) ListToolQuestionsByMessageIDs(ctx context.Context, userID string, messageIDs []string) (map[string][]ToolQuestion, error) {
	result := make(map[string][]ToolQuestion)
	validIDs := make([]string, 0, len(messageIDs))
	seen := make(map[string]struct{}, len(messageIDs))
	for _, rawID := range messageIDs {
		id := strings.TrimSpace(rawID)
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
		return result, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+toolQuestionCols+`
		FROM tool_questions
		WHERE user_id = $1::uuid AND message_id = ANY($2::uuid[])
		ORDER BY created_at ASC, id ASC`,
		userID, validIDs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		q, err := scanToolQuestion(rows)
		if err != nil {
			return nil, err
		}
		result[q.MessageID] = append(result[q.MessageID], q)
	}
	return result, rows.Err()
}

func (s *PostgresStore) ListPendingToolQuestionsByBot(ctx context.Context, userID, botID string) ([]ToolQuestion, error) {
	if _, err := uuid.Parse(strings.TrimSpace(botID)); err != nil {
		return []ToolQuestion{}, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+toolQuestionCols+`
		FROM tool_questions
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status = 'pending'
		ORDER BY created_at DESC, id DESC`,
		userID, botID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ToolQuestion, 0)
	for rows.Next() {
		q, err := scanToolQuestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// AnswerToolQuestion atomically transitions status 'pending' -> 'answered' when expires_at > now (CAS).
func (s *PostgresStore) AnswerToolQuestion(ctx context.Context, userID, questionID string, answers []protocol.ToolQuestionAnswerDTO, now time.Time) (ToolQuestion, bool, error) {
	if _, err := uuid.Parse(strings.TrimSpace(questionID)); err != nil {
		return ToolQuestion{}, false, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	answersJSON, err := json.Marshal(answers)
	if err != nil {
		return ToolQuestion{}, false, err
	}
	row := s.db.QueryRow(ctx, `
		UPDATE tool_questions
		SET status = 'answered',
		    answers_json = $3::jsonb,
		    answered_at = $4,
		    updated_at = $4
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND status = 'pending'
		  AND expires_at > $4
		RETURNING `+toolQuestionCols,
		questionID, userID, string(answersJSON), now,
	)
	answered, err := scanToolQuestion(row)
	if err == nil {
		return answered, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return ToolQuestion{}, false, err
	}

	// Lazy expiration if pending and overdue.
	expRow := s.db.QueryRow(ctx, `
		UPDATE tool_questions
		SET status = 'expired',
		    updated_at = $3
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND status = 'pending'
		  AND expires_at <= $3
		RETURNING `+toolQuestionCols,
		questionID, userID, now,
	)
	expired, expErr := scanToolQuestion(expRow)
	if expErr == nil {
		return expired, false, nil
	}
	if !errors.Is(expErr, ErrNotFound) {
		return ToolQuestion{}, false, expErr
	}

	current, curErr := s.GetToolQuestionByID(ctx, userID, questionID)
	if curErr != nil {
		return ToolQuestion{}, false, curErr
	}
	return current, false, nil
}

// CancelToolQuestion atomically transitions status 'pending' -> 'canceled' (CAS).
func (s *PostgresStore) CancelToolQuestion(ctx context.Context, userID, questionID string, now time.Time) (ToolQuestion, bool, error) {
	if _, err := uuid.Parse(strings.TrimSpace(questionID)); err != nil {
		return ToolQuestion{}, false, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	row := s.db.QueryRow(ctx, `
		UPDATE tool_questions
		SET status = 'canceled',
		    updated_at = $3
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND status = 'pending'
		  AND expires_at > $3
		RETURNING `+toolQuestionCols,
		questionID, userID, now,
	)
	canceled, err := scanToolQuestion(row)
	if err == nil {
		return canceled, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return ToolQuestion{}, false, err
	}

	expRow := s.db.QueryRow(ctx, `
		UPDATE tool_questions
		SET status = 'expired',
		    updated_at = $3
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND status = 'pending'
		  AND expires_at <= $3
		RETURNING `+toolQuestionCols,
		questionID, userID, now,
	)
	expired, expErr := scanToolQuestion(expRow)
	if expErr == nil {
		return expired, false, nil
	}
	if !errors.Is(expErr, ErrNotFound) {
		return ToolQuestion{}, false, expErr
	}

	current, curErr := s.GetToolQuestionByID(ctx, userID, questionID)
	if curErr != nil {
		return ToolQuestion{}, false, curErr
	}
	return current, false, nil
}

// MarkPendingToolQuestionsAnsweredByMessage converges pending questionnaires when the user replies directly in chat.
func (s *PostgresStore) MarkPendingToolQuestionsAnsweredByMessage(ctx context.Context, userID, botID, userMessageID string, now time.Time) ([]ToolQuestion, error) {
	if _, err := uuid.Parse(strings.TrimSpace(botID)); err != nil {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	var msgPtr *string
	if trimmed := strings.TrimSpace(userMessageID); trimmed != "" {
		if _, err := uuid.Parse(trimmed); err == nil {
			msgPtr = &trimmed
		}
	}
	rows, err := s.db.Query(ctx, `
		WITH due AS (
			SELECT id
			FROM tool_questions
			WHERE user_id = $1::uuid
			  AND bot_id = $2::uuid
			  AND status = 'pending'
			ORDER BY created_at ASC, id ASC
			FOR UPDATE
		)
		UPDATE tool_questions q
		SET status = 'answered_by_message',
		    answered_by_message_id = $3::uuid,
		    answered_at = $4,
		    updated_at = $4
		FROM due
		WHERE q.id = due.id
		RETURNING `+toolQuestionAliasedCols,
		userID, botID, msgPtr, now,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ToolQuestion, 0)
	for rows.Next() {
		q, err := scanToolQuestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ExpirePendingToolQuestions(ctx context.Context, now time.Time, limit int) ([]ToolQuestion, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.Query(ctx, `
		WITH due AS (
			SELECT id
			FROM tool_questions
			WHERE status = 'pending' AND expires_at <= $1
			ORDER BY id ASC
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		UPDATE tool_questions q
		SET status = 'expired',
		    updated_at = $1
		FROM due
		WHERE q.id = due.id
		RETURNING `+toolQuestionAliasedCols,
		now, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ToolQuestion, 0)
	for rows.Next() {
		q, err := scanToolQuestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}
