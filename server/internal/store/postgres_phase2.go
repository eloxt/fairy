package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/eloxt/fairy/server/internal/searchtok"
	"github.com/eloxt/fairy/shared/protocol"
)

func (s *PostgresStore) UpdateBotActiveRun(ctx context.Context, userID, botID string, activeRunID *string) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE bots SET active_run_id = $3::uuid, updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL`,
		botID, userID, activeRunID,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) GetBotByActiveRunID(ctx context.Context, runID string) (Bot, error) {
	if _, err := uuid.Parse(strings.TrimSpace(runID)); err != nil {
		return Bot{}, ErrNotFound
	}
	return scanBot(s.db.QueryRow(ctx, `
		SELECT `+botSelectCols+` FROM bots
		WHERE active_run_id = $1::uuid AND deleted_at IS NULL
		LIMIT 1`, runID))
}

func (s *PostgresStore) UpdateBotLastMessage(ctx context.Context, userID, botID string, seq int64, at *time.Time, preview string) error {
	_, err := s.db.Exec(ctx, `
		UPDATE bots
		SET last_message_seq = GREATEST(last_message_seq, $3),
		    last_message_at = CASE WHEN $3 >= last_message_seq THEN $4 ELSE last_message_at END,
		    last_message_preview = CASE WHEN $3 >= last_message_seq THEN $5 ELSE last_message_preview END,
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL`,
		botID, userID, seq, at, preview,
	)
	return err
}

func (s *PostgresStore) UpdateBotExtractCursor(ctx context.Context, userID, botID string, lastExtractedSeq int64) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE bots
		SET last_extracted_seq = GREATEST(last_extracted_seq, $3),
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL`,
		botID, userID, lastExtractedSeq,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

const messageSelectCols = `id::text, bot_id::text, user_id::text, seq, client_msg_id::text, role, content, status, reply_to_message_id::text, parent_user_message_id::text, topic_segment_id::text, run_id::text, bubble_index, is_carrier, turn_outcome, recall_meta, memory_events, tool_traces, citations, ui_blocks, todo_items, system_event, sent_timezone, time_clues, token_count, created_at, updated_at`

func scanMessage(row pgx.Row) (Message, error) {
	var msg Message
	var role, status string
	var recallRaw, memEventsRaw, toolTracesRaw, citationsRaw, uiBlocksRaw, todoItemsRaw, sysEvtRaw, timeCluesRaw []byte
	err := row.Scan(
		&msg.ID, &msg.BotID, &msg.UserID, &msg.Seq, &msg.ClientMsgID,
		&role, &msg.Content, &status,
		&msg.ReplyToMessageID, &msg.ParentUserMessageID, &msg.TopicSegmentID,
		&msg.RunID, &msg.BubbleIndex, &msg.IsCarrier, &msg.TurnOutcome,
		&recallRaw, &memEventsRaw, &toolTracesRaw, &citationsRaw, &uiBlocksRaw, &todoItemsRaw, &sysEvtRaw, &msg.SentTimezone, &timeCluesRaw, &msg.TokenCount, &msg.CreatedAt, &msg.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	msg.Role = protocol.MessageRole(role)
	msg.Status = protocol.MessageStatus(status)
	if len(recallRaw) > 0 && string(recallRaw) != "null" {
		var rm protocol.RecallMetaDTO
		if json.Unmarshal(recallRaw, &rm) == nil {
			msg.RecallMeta = &rm
		}
	}
	if len(memEventsRaw) > 0 && string(memEventsRaw) != "null" {
		var evts []protocol.MemoryEventDTO
		if json.Unmarshal(memEventsRaw, &evts) == nil {
			msg.MemoryEvents = evts
		}
	}
	if len(toolTracesRaw) > 0 && string(toolTracesRaw) != "null" {
		var traces []protocol.ToolTraceDTO
		if json.Unmarshal(toolTracesRaw, &traces) == nil && len(traces) > 0 {
			msg.ToolTraces = traces
		}
	}
	if len(citationsRaw) > 0 && string(citationsRaw) != "null" {
		var cits []protocol.CitationDTO
		if json.Unmarshal(citationsRaw, &cits) == nil && len(cits) > 0 {
			msg.Citations = cits
		}
	}
	if len(uiBlocksRaw) > 0 && string(uiBlocksRaw) != "null" {
		var blocks []protocol.UIBlockDTO
		if json.Unmarshal(uiBlocksRaw, &blocks) == nil && len(blocks) > 0 {
			msg.UIBlocks = blocks
		}
	}
	if len(todoItemsRaw) > 0 && string(todoItemsRaw) != "null" {
		var todos []protocol.TodoItemDTO
		if json.Unmarshal(todoItemsRaw, &todos) == nil && len(todos) > 0 {
			msg.TodoItems = todos
		}
	}
	if len(sysEvtRaw) > 0 && string(sysEvtRaw) != "null" {
		var se protocol.SystemEventDTO
		if json.Unmarshal(sysEvtRaw, &se) == nil && se.Type != "" {
			msg.SystemEvent = &se
		}
	}
	if len(timeCluesRaw) > 0 && string(timeCluesRaw) != "null" {
		var clues []TimeClueDTO
		if json.Unmarshal(timeCluesRaw, &clues) == nil && len(clues) > 0 {
			msg.TimeClues = clues
		}
	}
	return msg, nil
}

func (s *PostgresStore) CreateMessage(ctx context.Context, msg Message) (Message, error) {
	if msg.ClientMsgID != nil && *msg.ClientMsgID != "" {
		existing, err := s.GetMessageByClientID(ctx, msg.UserID, msg.BotID, *msg.ClientMsgID)
		if err == nil {
			return existing, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return Message{}, err
		}
	}
	if msg.ID == "" {
		msg.ID = uuid.NewString()
	}
	if msg.Seq <= 0 {
		var nextSeq int64
		if err := s.db.QueryRow(ctx, `
			SELECT COALESCE(MAX(seq), 0) + 1 FROM messages WHERE bot_id = $1::uuid`, msg.BotID).Scan(&nextSeq); err != nil {
			return Message{}, err
		}
		msg.Seq = nextSeq
	}
	var recallJSON, memEventsJSON any
	if msg.RecallMeta != nil {
		raw, _ := json.Marshal(msg.RecallMeta)
		recallJSON = string(raw)
	}
	if len(msg.MemoryEvents) > 0 {
		raw, _ := json.Marshal(msg.MemoryEvents)
		memEventsJSON = string(raw)
	}
	toolTracesJSON := "[]"
	if len(msg.ToolTraces) > 0 {
		if raw, err := json.Marshal(msg.ToolTraces); err == nil {
			toolTracesJSON = string(raw)
		}
	}
	citationsJSON := "[]"
	if len(msg.Citations) > 0 {
		if raw, err := json.Marshal(msg.Citations); err == nil {
			citationsJSON = string(raw)
		}
	}
	uiBlocksJSON := "[]"
	if len(msg.UIBlocks) > 0 {
		if raw, err := json.Marshal(msg.UIBlocks); err == nil {
			uiBlocksJSON = string(raw)
		}
	}
	todoItemsJSON := "[]"
	if len(msg.TodoItems) > 0 {
		if raw, err := json.Marshal(msg.TodoItems); err == nil {
			todoItemsJSON = string(raw)
		}
	}
	timeCluesJSON := "[]"
	if len(msg.TimeClues) > 0 {
		if raw, err := json.Marshal(msg.TimeClues); err == nil {
			timeCluesJSON = string(raw)
		}
	}
	var sysEvtJSON any
	if msg.SystemEvent != nil {
		if raw, err := json.Marshal(msg.SystemEvent); err == nil {
			sysEvtJSON = string(raw)
		}
	}
	if msg.BubbleIndex < 0 {
		msg.BubbleIndex = 0
	}
	var searchTokens *string
	if msg.Role != protocol.MessageRoleSystemEvent {
		searchTokens = messageSearchTokensSQL(msg.Content, msg.Status)
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO messages (
			id, bot_id, user_id, seq, client_msg_id, role, content, status,
			reply_to_message_id, parent_user_message_id, topic_segment_id,
			run_id, bubble_index, is_carrier, turn_outcome,
			recall_meta, memory_events, tool_traces, citations, ui_blocks, todo_items, system_event, sent_timezone, time_clues, token_count, search_tsv
		)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5::uuid, $6, $7, $8, $9::uuid, $10::uuid, $11::uuid, $12::uuid, $13, $14, $15, $16::jsonb, $17::jsonb, $18::jsonb, $19::jsonb, $20::jsonb, $21::jsonb, $22::jsonb, $23, $24::jsonb, $25, to_tsvector('simple', $26::text))
		RETURNING `+messageSelectCols,
		msg.ID, msg.BotID, msg.UserID, msg.Seq, msg.ClientMsgID,
		string(msg.Role), msg.Content, string(msg.Status),
		msg.ReplyToMessageID, msg.ParentUserMessageID, msg.TopicSegmentID,
		msg.RunID, msg.BubbleIndex, msg.IsCarrier, msg.TurnOutcome,
		recallJSON, memEventsJSON, toolTracesJSON, citationsJSON, uiBlocksJSON, todoItemsJSON, sysEvtJSON, msg.SentTimezone, timeCluesJSON, msg.TokenCount, searchTokens,
	)
	created, err := scanMessage(row)
	if err != nil && isUniqueViolation(err) && msg.ClientMsgID != nil && *msg.ClientMsgID != "" {
		return s.GetMessageByClientID(ctx, msg.UserID, msg.BotID, *msg.ClientMsgID)
	}
	if err == nil && created.Role == protocol.MessageRoleSystemEvent {
		// Advance last_read_seq past system_event rows when the bot currently has zero unread
		// so subsequent real messages never suffer unread_count inflation from the seq gap.
		_, _ = s.db.Exec(ctx, `
			UPDATE bots
			SET last_read_seq = GREATEST(last_read_seq, $3)
			WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL
			  AND last_read_seq >= last_message_seq`,
			created.BotID, created.UserID, created.Seq,
		)
	}
	return created, err
}

func (s *PostgresStore) GetMessageByClientID(ctx context.Context, userID, botID, clientMsgID string) (Message, error) {
	return scanMessage(s.db.QueryRow(ctx, `
		SELECT `+messageSelectCols+` FROM messages
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND client_msg_id = $3::uuid`,
		userID, botID, clientMsgID))
}

func (s *PostgresStore) GetMessageByID(ctx context.Context, userID, botID, msgID string) (Message, error) {
	return scanMessage(s.db.QueryRow(ctx, `
		SELECT `+messageSelectCols+` FROM messages
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND id = $3::uuid`,
		userID, botID, msgID))
}

func (s *PostgresStore) GetMessageByIDForUser(ctx context.Context, userID, msgID string) (Message, error) {
	return scanMessage(s.db.QueryRow(ctx, `
		SELECT `+messageSelectCols+` FROM messages
		WHERE user_id = $1::uuid AND id = $2::uuid`,
		userID, msgID))
}

func (s *PostgresStore) UpdateMessage(ctx context.Context, msg Message) (Message, error) {
	var recallJSON, memEventsJSON any
	if msg.RecallMeta != nil {
		raw, _ := json.Marshal(msg.RecallMeta)
		recallJSON = string(raw)
	}
	if len(msg.MemoryEvents) > 0 {
		raw, _ := json.Marshal(msg.MemoryEvents)
		memEventsJSON = string(raw)
	}
	toolTracesJSON := "[]"
	if len(msg.ToolTraces) > 0 {
		if raw, err := json.Marshal(msg.ToolTraces); err == nil {
			toolTracesJSON = string(raw)
		}
	}
	citationsJSON := "[]"
	if len(msg.Citations) > 0 {
		if raw, err := json.Marshal(msg.Citations); err == nil {
			citationsJSON = string(raw)
		}
	}
	uiBlocksJSON := "[]"
	if len(msg.UIBlocks) > 0 {
		if raw, err := json.Marshal(msg.UIBlocks); err == nil {
			uiBlocksJSON = string(raw)
		}
	}
	todoItemsJSON := "[]"
	if len(msg.TodoItems) > 0 {
		if raw, err := json.Marshal(msg.TodoItems); err == nil {
			todoItemsJSON = string(raw)
		}
	}
	var searchTokens *string
	if msg.Role != protocol.MessageRoleSystemEvent {
		searchTokens = messageSearchTokensSQL(msg.Content, msg.Status)
	}
	return scanMessage(s.db.QueryRow(ctx, `
		UPDATE messages
		SET content = $4,
		    status = $5,
		    topic_segment_id = $6::uuid,
		    recall_meta = $7::jsonb,
		    memory_events = $8::jsonb,
		    tool_traces = $9::jsonb,
		    citations = $10::jsonb,
		    ui_blocks = $11::jsonb,
		    todo_items = $12::jsonb,
		    token_count = $13,
		    search_tsv = to_tsvector('simple', $14::text),
		    turn_outcome = $15,
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid
		RETURNING `+messageSelectCols,
		msg.ID, msg.UserID, msg.BotID, msg.Content, string(msg.Status),
		msg.TopicSegmentID, recallJSON, memEventsJSON, toolTracesJSON, citationsJSON, uiBlocksJSON, todoItemsJSON, msg.TokenCount, searchTokens, msg.TurnOutcome,
	))
}

func (s *PostgresStore) DeleteMessage(ctx context.Context, userID, botID, msgID string) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM messages WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid`, msgID, userID, botID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) GetLatestMessage(ctx context.Context, userID, botID string) (Message, error) {
	return scanMessage(s.db.QueryRow(ctx, `
		SELECT `+messageSelectCols+` FROM messages
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status <> 'superseded'
		ORDER BY seq DESC LIMIT 1`, userID, botID))
}

func (s *PostgresStore) ListMessages(ctx context.Context, filter MessageListFilter) ([]Message, bool, bool, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	excl := make([]string, len(filter.ExcludeStatuses))
	for i, st := range filter.ExcludeStatuses {
		excl[i] = string(st)
	}
	exclClause := ""
	if len(excl) > 0 {
		exclClause = " AND NOT (status = ANY($4::text[]))"
	}

	readRows := func(rows pgx.Rows) ([]Message, error) {
		defer rows.Close()
		var out []Message
		for rows.Next() {
			msg, err := scanMessage(rows)
			if err != nil {
				return nil, err
			}
			out = append(out, msg)
		}
		return out, rows.Err()
	}

	if filter.AroundSeq != nil {
		half := limit / 2
		argsBefore := []any{filter.UserID, filter.BotID, *filter.AroundSeq}
		qBefore := `SELECT ` + messageSelectCols + ` FROM messages WHERE user_id = $1::uuid AND bot_id = $2::uuid AND seq <= $3`
		if len(excl) > 0 {
			qBefore += exclClause
			argsBefore = append(argsBefore, excl)
		}
		qBefore += fmt.Sprintf(` ORDER BY seq DESC LIMIT %d`, half+2)
		rowsB, err := s.db.Query(ctx, qBefore, argsBefore...)
		if err != nil {
			return nil, false, false, err
		}
		before, err := readRows(rowsB)
		if err != nil {
			return nil, false, false, err
		}
		hasMoreBefore := len(before) > half+1
		if hasMoreBefore {
			before = before[:half+1]
		}
		for i, j := 0, len(before)-1; i < j; i, j = i+1, j-1 {
			before[i], before[j] = before[j], before[i]
		}

		remain := limit - len(before)
		if remain < 0 {
			remain = 0
		}
		argsAfter := []any{filter.UserID, filter.BotID, *filter.AroundSeq}
		qAfter := `SELECT ` + messageSelectCols + ` FROM messages WHERE user_id = $1::uuid AND bot_id = $2::uuid AND seq > $3`
		if len(excl) > 0 {
			qAfter += exclClause
			argsAfter = append(argsAfter, excl)
		}
		qAfter += fmt.Sprintf(` ORDER BY seq ASC LIMIT %d`, remain+1)
		rowsA, err := s.db.Query(ctx, qAfter, argsAfter...)
		if err != nil {
			return nil, false, false, err
		}
		after, err := readRows(rowsA)
		if err != nil {
			return nil, false, false, err
		}
		hasMoreAfter := len(after) > remain
		if hasMoreAfter {
			after = after[:remain]
		}
		return append(before, after...), hasMoreBefore, hasMoreAfter, nil
	}

	if filter.AfterSeq != nil {
		args := []any{filter.UserID, filter.BotID, *filter.AfterSeq}
		q := `SELECT ` + messageSelectCols + ` FROM messages WHERE user_id = $1::uuid AND bot_id = $2::uuid AND seq > $3`
		if len(excl) > 0 {
			q += exclClause
			args = append(args, excl)
		}
		q += fmt.Sprintf(` ORDER BY seq ASC LIMIT %d`, limit+1)
		rows, err := s.db.Query(ctx, q, args...)
		if err != nil {
			return nil, false, false, err
		}
		out, err := readRows(rows)
		if err != nil {
			return nil, false, false, err
		}
		hasMoreAfter := len(out) > limit
		if hasMoreAfter {
			out = out[:limit]
		}
		var hasMoreBefore bool
		if len(out) > 0 {
			beforeArgs := []any{filter.UserID, filter.BotID, out[0].Seq}
			beforeQ := `SELECT EXISTS (SELECT 1 FROM messages WHERE user_id = $1::uuid AND bot_id = $2::uuid AND seq < $3`
			if len(excl) > 0 {
				beforeQ += exclClause
				beforeArgs = append(beforeArgs, excl)
			}
			beforeQ += `)`
			if err := s.db.QueryRow(ctx, beforeQ, beforeArgs...).Scan(&hasMoreBefore); err != nil {
				return nil, false, false, err
			}
		}
		return out, hasMoreBefore, hasMoreAfter, nil
	}

	if filter.BeforeSeq != nil {
		args := []any{filter.UserID, filter.BotID, *filter.BeforeSeq}
		q := `SELECT ` + messageSelectCols + ` FROM messages WHERE user_id = $1::uuid AND bot_id = $2::uuid AND seq < $3`
		if len(excl) > 0 {
			q += exclClause
			args = append(args, excl)
		}
		q += fmt.Sprintf(` ORDER BY seq DESC LIMIT %d`, limit+1)
		rows, err := s.db.Query(ctx, q, args...)
		if err != nil {
			return nil, false, false, err
		}
		out, err := readRows(rows)
		if err != nil {
			return nil, false, false, err
		}
		hasMoreBefore := len(out) > limit
		if hasMoreBefore {
			out = out[:limit]
		}
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		var hasMoreAfter bool
		if len(out) > 0 {
			afterArgs := []any{filter.UserID, filter.BotID, out[len(out)-1].Seq}
			afterQ := `SELECT EXISTS (SELECT 1 FROM messages WHERE user_id = $1::uuid AND bot_id = $2::uuid AND seq > $3`
			if len(excl) > 0 {
				afterQ += exclClause
				afterArgs = append(afterArgs, excl)
			}
			afterQ += `)`
			if err := s.db.QueryRow(ctx, afterQ, afterArgs...).Scan(&hasMoreAfter); err != nil {
				return nil, false, false, err
			}
		}
		return out, hasMoreBefore, hasMoreAfter, nil
	}

	args := []any{filter.UserID, filter.BotID}
	q := `SELECT ` + messageSelectCols + ` FROM messages WHERE user_id = $1::uuid AND bot_id = $2::uuid`
	if len(excl) > 0 {
		q += ` AND NOT (status = ANY($3::text[]))`
		args = append(args, excl)
	}
	q += fmt.Sprintf(` ORDER BY seq DESC LIMIT %d`, limit+1)
	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, false, false, err
	}
	out, err := readRows(rows)
	if err != nil {
		return nil, false, false, err
	}
	hasMoreBefore := len(out) > limit
	if hasMoreBefore {
		out = out[:limit]
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, hasMoreBefore, false, nil
}

func (s *PostgresStore) ListMessagesBySeqRange(ctx context.Context, userID, botID string, startSeq, endSeq int64) ([]Message, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if endSeq > 0 {
		rows, err = s.db.Query(ctx, `
			SELECT `+messageSelectCols+` FROM messages
			WHERE user_id = $1::uuid AND bot_id = $2::uuid AND seq >= $3 AND seq <= $4
			  AND role <> 'system_event'
			  AND status NOT IN ('superseded', 'failed')
			ORDER BY seq ASC`, userID, botID, startSeq, endSeq)
	} else {
		rows, err = s.db.Query(ctx, `
			SELECT `+messageSelectCols+` FROM messages
			WHERE user_id = $1::uuid AND bot_id = $2::uuid AND seq >= $3
			  AND role <> 'system_event'
			  AND status NOT IN ('superseded', 'failed')
			ORDER BY seq ASC`, userID, botID, startSeq)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		msg, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListRecentMessagesInSegment(ctx context.Context, userID, botID, segmentID string, limit int) ([]Message, error) {
	if limit <= 0 {
		limit = 24
	}
	var (
		rows pgx.Rows
		err  error
	)
	if segmentID != "" {
		rows, err = s.db.Query(ctx, `
			SELECT `+messageSelectCols+` FROM messages
			WHERE user_id = $1::uuid AND bot_id = $2::uuid AND topic_segment_id = $3::uuid
			  AND role <> 'system_event'
			  AND status NOT IN ('superseded', 'failed')
			ORDER BY seq DESC LIMIT $4`, userID, botID, segmentID, limit)
	} else {
		rows, err = s.db.Query(ctx, `
			SELECT `+messageSelectCols+` FROM messages
			WHERE user_id = $1::uuid AND bot_id = $2::uuid
			  AND role <> 'system_event'
			  AND status NOT IN ('superseded', 'failed')
			ORDER BY seq DESC LIMIT $3`, userID, botID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		msg, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

func (s *PostgresStore) SearchMessages(ctx context.Context, userID string, botID *string, query string, limit int) ([]MessageSearchHit, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	qTokens := searchtok.TokenizeQuery(q)
	tsq := searchtok.BuildPostgresORQuery(q)
	scanLimit := pgLexicalScanLimit(limit, qTokens)
	sqlStr := `
		SELECT m.id::text, m.bot_id::text, m.user_id::text, m.seq, m.client_msg_id::text,
		       m.role, m.content, m.status, m.reply_to_message_id::text, m.parent_user_message_id::text,
		       m.topic_segment_id::text, m.run_id::text, m.bubble_index, m.is_carrier, m.turn_outcome,
		       m.recall_meta, m.memory_events, m.tool_traces, m.citations, m.token_count,
		       m.created_at, m.updated_at, b.name,
		       CASE
		           WHEN m.search_tsv IS NOT NULL AND $3 <> '' THEN
		               ts_rank_cd(m.search_tsv, to_tsquery('simple', NULLIF($3, '')), 32)
		           ELSE
		               GREATEST(ts_rank(to_tsvector('simple', m.content), plainto_tsquery('simple', $2)), similarity(m.content, $2))
		       END AS score
		FROM messages m
		JOIN bots b ON b.id = m.bot_id AND b.deleted_at IS NULL
		WHERE m.user_id = $1::uuid
		  AND m.role <> 'system_event'
		  AND m.status NOT IN ('superseded', 'failed')
		  AND (
		      (m.search_tsv IS NOT NULL AND $3 <> '' AND m.search_tsv @@ to_tsquery('simple', NULLIF($3, '')))
		      OR ((m.search_tsv IS NULL OR $3 = '') AND (
		          to_tsvector('simple', m.content) @@ plainto_tsquery('simple', $2)
		          OR m.content ILIKE '%' || $2 || '%'
		          OR m.content % $2
		      ))
		  )`
	args := []any{userID, q, tsq}
	if botID != nil && *botID != "" {
		sqlStr += ` AND m.bot_id = $4::uuid ORDER BY score DESC, m.created_at DESC LIMIT $5`
		args = append(args, *botID, scanLimit)
	} else {
		sqlStr += ` ORDER BY score DESC, m.created_at DESC LIMIT $4`
		args = append(args, scanLimit)
	}
	rows, err := s.db.Query(ctx, sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []MessageSearchHit
	for rows.Next() {
		var msg Message
		var role, status, botName string
		var recallRaw, memEventsRaw, toolTracesRaw, citationsRaw []byte
		var score float64
		if err := rows.Scan(
			&msg.ID, &msg.BotID, &msg.UserID, &msg.Seq, &msg.ClientMsgID,
			&role, &msg.Content, &status,
			&msg.ReplyToMessageID, &msg.ParentUserMessageID, &msg.TopicSegmentID,
			&msg.RunID, &msg.BubbleIndex, &msg.IsCarrier, &msg.TurnOutcome,
			&recallRaw, &memEventsRaw, &toolTracesRaw, &citationsRaw, &msg.TokenCount, &msg.CreatedAt, &msg.UpdatedAt,
			&botName, &score,
		); err != nil {
			return nil, err
		}
		msg.Role = protocol.MessageRole(role)
		msg.Status = protocol.MessageStatus(status)
		if len(recallRaw) > 0 && string(recallRaw) != "null" {
			var rm protocol.RecallMetaDTO
			if json.Unmarshal(recallRaw, &rm) == nil {
				msg.RecallMeta = &rm
			}
		}
		if len(memEventsRaw) > 0 && string(memEventsRaw) != "null" {
			var evts []protocol.MemoryEventDTO
			if json.Unmarshal(memEventsRaw, &evts) == nil {
				msg.MemoryEvents = evts
			}
		}
		if len(toolTracesRaw) > 0 && string(toolTracesRaw) != "null" {
			var traces []protocol.ToolTraceDTO
			if json.Unmarshal(toolTracesRaw, &traces) == nil && len(traces) > 0 {
				msg.ToolTraces = traces
			}
		}
		if len(citationsRaw) > 0 && string(citationsRaw) != "null" {
			var cits []protocol.CitationDTO
			if json.Unmarshal(citationsRaw, &cits) == nil && len(cits) > 0 {
				msg.Citations = cits
			}
		}
		if !pgRowMeetsMinCoverage(q, qTokens, msg.Content, searchtok.DefaultDocMaxRunes) {
			continue
		}
		hits = append(hits, MessageSearchHit{Message: msg, BotName: botName, Score: score})
		if len(hits) >= limit {
			break
		}
	}
	return hits, rows.Err()
}

const segmentSelectCols = `id::text, bot_id::text, user_id::text, start_seq, end_seq, summary, key_entities, embedding::text, loaded_tools, tool_outputs_cleared_through, compacted_through_seq, compaction_summary, compaction_state, compaction_count, pending_compaction_summary, pending_compacted_through_seq, pending_compaction_created_at, last_prompt_input_tokens, last_prompt_est_tokens, last_prompt_was_compacted, tool_clear_marks, procedural_snapshot, ended_at, last_user_interaction_at, preheated_summary, preheated_through_seq, preheated_at, carryover_summary, routing_meta, system_prompt_version, system_prompt_snapshot, system_prompt_hash, status, created_at, updated_at`

func scanTopicSegment(row pgx.Row) (TopicSegment, error) {
	var seg TopicSegment
	var vecStr *string
	var loadedRaw []byte
	var clearMarksRaw []byte
	var routingMetaRaw []byte
	var status string
	err := row.Scan(
		&seg.ID, &seg.BotID, &seg.UserID, &seg.StartSeq, &seg.EndSeq,
		&seg.Summary, &seg.KeyEntities, &vecStr, &loadedRaw, &seg.ToolOutputsClearedThrough,
		&seg.CompactedThroughSeq, &seg.CompactionSummary, &seg.CompactionState, &seg.CompactionCount,
		&seg.PendingCompactionSummary, &seg.PendingCompactedThroughSeq, &seg.PendingCompactionCreatedAt,
		&seg.LastPromptInputTokens, &seg.LastPromptEstTokens, &seg.LastPromptWasCompacted, &clearMarksRaw,
		&seg.ProceduralSnapshot, &seg.EndedAt, &seg.LastUserInteractionAt,
		&seg.PreheatedSummary, &seg.PreheatedThroughSeq, &seg.PreheatedAt,
		&seg.CarryoverSummary, &routingMetaRaw,
		&seg.SystemPromptVersion, &seg.SystemPromptSnapshot, &seg.SystemPromptHash,
		&status, &seg.CreatedAt, &seg.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return TopicSegment{}, ErrNotFound
	}
	if err != nil {
		return TopicSegment{}, err
	}
	seg.Embedding = ParseVectorLiteral(vecStr)
	if len(loadedRaw) > 0 && string(loadedRaw) != "null" {
		var loaded []string
		if json.Unmarshal(loadedRaw, &loaded) == nil && len(loaded) > 0 {
			seg.LoadedTools = loaded
		}
	}
	if len(clearMarksRaw) > 0 && string(clearMarksRaw) != "null" {
		var marks []ToolClearMark
		if json.Unmarshal(clearMarksRaw, &marks) == nil && len(marks) > 0 {
			seg.ToolClearMarks = marks
		}
	}
	if len(routingMetaRaw) > 0 && string(routingMetaRaw) != "null" {
		seg.RoutingMeta = append(json.RawMessage(nil), routingMetaRaw...)
	}
	if seg.CompactionState == "" {
		seg.CompactionState = CompactionStateNormal
	}
	seg.Status = TopicSegmentStatus(status)
	return seg, nil
}

func (s *PostgresStore) CreateTopicSegment(ctx context.Context, seg TopicSegment) (TopicSegment, error) {
	if seg.ID == "" {
		seg.ID = uuid.NewString()
	}
	if seg.Status == "" {
		seg.Status = TopicSegmentOpen
	}
	if seg.KeyEntities == nil {
		seg.KeyEntities = []string{}
	}
	if seg.CompactionState == "" {
		seg.CompactionState = CompactionStateNormal
	}
	if seg.Status == TopicSegmentClosed && seg.EndedAt == nil {
		now := time.Now().UTC()
		seg.EndedAt = &now
	}
	loadedJSON := "[]"
	if len(seg.LoadedTools) > 0 {
		if raw, err := json.Marshal(seg.LoadedTools); err == nil {
			loadedJSON = string(raw)
		}
	}
	marksJSON := "[]"
	if len(seg.ToolClearMarks) > 0 {
		if raw, err := json.Marshal(seg.ToolClearMarks); err == nil {
			marksJSON = string(raw)
		}
	}
	if seg.SystemPromptVersion < 0 {
		seg.SystemPromptVersion = 0
	}
	if seg.PendingCompactedThroughSeq < 0 {
		seg.PendingCompactedThroughSeq = 0
	}
	routingMetaJSON := string(normalizeRoutingMetaJSON(seg.RoutingMeta))
	searchTokens := topicSegmentSearchTokensSQL(seg.Summary, seg.KeyEntities)
	return scanTopicSegment(s.db.QueryRow(ctx, `
		INSERT INTO topic_segments (
			id, bot_id, user_id, start_seq, end_seq, summary, key_entities, embedding,
			loaded_tools, tool_outputs_cleared_through,
			compacted_through_seq, compaction_summary, compaction_state, compaction_count,
			pending_compaction_summary, pending_compacted_through_seq, pending_compaction_created_at,
			last_prompt_input_tokens, last_prompt_est_tokens, last_prompt_was_compacted, tool_clear_marks,
			procedural_snapshot, search_tsv,
			ended_at, last_user_interaction_at, preheated_summary, preheated_through_seq, preheated_at,
			carryover_summary, routing_meta,
			system_prompt_version, system_prompt_snapshot, system_prompt_hash, status
		)
		VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8::vector,
			$9::jsonb, $10,
			$11, $12, $13, $14,
			$15, $16, $17,
			$18, $19, $20, $21::jsonb,
			$22, to_tsvector('simple', $23::text),
			$24, $25, $26, $27, $28,
			$29, $30::jsonb,
			$31, $32, $33, $34
		)
		RETURNING `+segmentSelectCols,
		seg.ID, seg.BotID, seg.UserID, seg.StartSeq, seg.EndSeq,
		seg.Summary, seg.KeyEntities, FormatVectorLiteral(seg.Embedding),
		loadedJSON, seg.ToolOutputsClearedThrough,
		seg.CompactedThroughSeq, seg.CompactionSummary, seg.CompactionState, seg.CompactionCount,
		seg.PendingCompactionSummary, seg.PendingCompactedThroughSeq, seg.PendingCompactionCreatedAt,
		seg.LastPromptInputTokens, seg.LastPromptEstTokens, seg.LastPromptWasCompacted, marksJSON,
		seg.ProceduralSnapshot, searchTokens,
		seg.EndedAt, seg.LastUserInteractionAt, seg.PreheatedSummary, seg.PreheatedThroughSeq, seg.PreheatedAt,
		seg.CarryoverSummary, routingMetaJSON,
		seg.SystemPromptVersion, seg.SystemPromptSnapshot, seg.SystemPromptHash, string(seg.Status),
	))
}

func (s *PostgresStore) GetOpenTopicSegment(ctx context.Context, userID, botID string) (*TopicSegment, error) {
	seg, err := scanTopicSegment(s.db.QueryRow(ctx, `
		SELECT `+segmentSelectCols+` FROM topic_segments
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status = 'open'
		ORDER BY start_seq DESC, created_at DESC LIMIT 1`, userID, botID))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &seg, nil
}

func (s *PostgresStore) GetTopicSegmentByID(ctx context.Context, userID, segmentID string) (TopicSegment, error) {
	return scanTopicSegment(s.db.QueryRow(ctx, `
		SELECT `+segmentSelectCols+` FROM topic_segments
		WHERE user_id = $1::uuid AND id = $2::uuid`, userID, segmentID))
}

func (s *PostgresStore) UpdateTopicSegment(ctx context.Context, seg TopicSegment) (TopicSegment, error) {
	if seg.KeyEntities == nil {
		seg.KeyEntities = []string{}
	}
	if seg.CompactionState == "" {
		seg.CompactionState = CompactionStateNormal
	}
	loadedJSON := "[]"
	if len(seg.LoadedTools) > 0 {
		if raw, err := json.Marshal(seg.LoadedTools); err == nil {
			loadedJSON = string(raw)
		}
	}
	marksJSON := "[]"
	if len(seg.ToolClearMarks) > 0 {
		if raw, err := json.Marshal(seg.ToolClearMarks); err == nil {
			marksJSON = string(raw)
		}
	}
	routingMetaJSON := string(normalizeRoutingMetaJSON(seg.RoutingMeta))
	searchTokens := topicSegmentSearchTokensSQL(seg.Summary, seg.KeyEntities)
	return scanTopicSegment(s.db.QueryRow(ctx, `
		UPDATE topic_segments
		SET end_seq = $3,
		    summary = $4,
		    key_entities = $5,
		    embedding = $6::vector,
		    loaded_tools = $7::jsonb,
		    tool_outputs_cleared_through = $8,
		    compacted_through_seq = $9,
		    compaction_summary = $10,
		    compaction_state = $11,
		    compaction_count = $12,
		    last_prompt_input_tokens = $13,
		    last_prompt_est_tokens = $14,
		    last_prompt_was_compacted = $15,
		    tool_clear_marks = $16::jsonb,
		    procedural_snapshot = $17,
		    search_tsv = to_tsvector('simple', $18::text),
		    status = CASE
		        WHEN status = 'closed' AND $19 = 'open' THEN status
		        ELSE $19
		    END,
		    ended_at = CASE
		        WHEN status = 'closed' AND $19 = 'open' THEN ended_at
		        WHEN $20::timestamptz IS NOT NULL THEN $20::timestamptz
		        WHEN $19 = 'closed' THEN COALESCE(ended_at, now())
		        ELSE ended_at
		    END,
		    last_user_interaction_at = CASE
		        WHEN $21::timestamptz IS NOT NULL AND (last_user_interaction_at IS NULL OR $21::timestamptz > last_user_interaction_at)
		        THEN $21::timestamptz
		        ELSE last_user_interaction_at
		    END,
		    preheated_summary = CASE
		        WHEN $22 <> '' AND ($23 > preheated_through_seq OR (preheated_summary = '' AND $23 >= preheated_through_seq))
		        THEN $22
		        ELSE preheated_summary
		    END,
		    preheated_through_seq = CASE
		        WHEN $22 <> '' AND ($23 > preheated_through_seq OR (preheated_summary = '' AND $23 >= preheated_through_seq))
		        THEN $23
		        ELSE preheated_through_seq
		    END,
		    preheated_at = CASE
		        WHEN $22 <> '' AND ($23 > preheated_through_seq OR (preheated_summary = '' AND $23 >= preheated_through_seq))
		        THEN COALESCE($24::timestamptz, preheated_at)
		        ELSE preheated_at
		    END,
		    carryover_summary = CASE WHEN $25 <> '' THEN $25 ELSE carryover_summary END,
		    routing_meta = CASE WHEN $26::jsonb <> '{}'::jsonb THEN $26::jsonb ELSE routing_meta END,
		    pending_compaction_summary = CASE
		        WHEN status = 'closed' OR $19 = 'closed' THEN ''
		        ELSE pending_compaction_summary
		    END,
		    pending_compacted_through_seq = CASE
		        WHEN status = 'closed' OR $19 = 'closed' THEN 0
		        ELSE pending_compacted_through_seq
		    END,
		    pending_compaction_created_at = CASE
		        WHEN status = 'closed' OR $19 = 'closed' THEN NULL
		        ELSE pending_compaction_created_at
		    END,
		    system_prompt_version = CASE WHEN $27 > 0 OR $28 <> '' THEN $27 ELSE system_prompt_version END,
		    system_prompt_snapshot = CASE WHEN $27 > 0 OR $28 <> '' THEN $28 ELSE system_prompt_snapshot END,
		    system_prompt_hash = CASE WHEN $27 > 0 OR $28 <> '' THEN $29 ELSE system_prompt_hash END,
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid
		RETURNING `+segmentSelectCols,
		seg.ID, seg.UserID, seg.EndSeq, seg.Summary, seg.KeyEntities, FormatVectorLiteral(seg.Embedding),
		loadedJSON, seg.ToolOutputsClearedThrough,
		seg.CompactedThroughSeq, seg.CompactionSummary, seg.CompactionState, seg.CompactionCount,
		seg.LastPromptInputTokens, seg.LastPromptEstTokens, seg.LastPromptWasCompacted, marksJSON,
		seg.ProceduralSnapshot, searchTokens, string(seg.Status),
		seg.EndedAt, seg.LastUserInteractionAt, seg.PreheatedSummary, seg.PreheatedThroughSeq, seg.PreheatedAt,
		seg.CarryoverSummary, routingMetaJSON,
		seg.SystemPromptVersion, seg.SystemPromptSnapshot, seg.SystemPromptHash,
	))
}

func (s *PostgresStore) ListClosedTopicSegments(ctx context.Context, userID, botID string, limit int) ([]TopicSegment, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+segmentSelectCols+` FROM topic_segments
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status = 'closed'
		ORDER BY end_seq DESC LIMIT $3`, userID, botID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TopicSegment
	for rows.Next() {
		seg, err := scanTopicSegment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, seg)
	}
	return out, rows.Err()
}

func (s *PostgresStore) SearchTopicSegmentsHybrid(ctx context.Context, userID, botID, query string, queryVec []float32, topK int) ([]ScoredTopicSegment, error) {
	if topK <= 0 {
		topK = 15
	}
	candLimit := candidateLimitForTopK(topK)
	rrf := make(map[string]ScoredTopicSegment)

	if vecLit := FormatVectorLiteral(queryVec); vecLit != nil {
		rows, err := s.db.Query(ctx, `
			SELECT `+segmentSelectCols+` FROM topic_segments
			WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status = 'closed'
			  AND summary <> '' AND embedding IS NOT NULL
			  AND (embedding <=> $3::vector) < 0.8
			ORDER BY embedding <=> $3::vector ASC
			LIMIT $4`, userID, botID, *vecLit, candLimit)
		if err != nil {
			return nil, err
		}
		rank := 0
		for rows.Next() {
			seg, err := scanTopicSegment(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			rank++
			cur := rrf[seg.ID]
			cur.Segment = seg
			cur.Score += 1.0 / (rrfConstant + float64(rank))
			rrf[seg.ID] = cur
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	if q := strings.TrimSpace(query); q != "" {
		qTokens := searchtok.TokenizeQuery(q)
		tsq := searchtok.BuildPostgresORQuery(q)
		scanLimit := pgLexicalScanLimit(candLimit, qTokens)
		rows, err := s.db.Query(ctx, `
			SELECT `+segmentSelectCols+` FROM topic_segments
			WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status = 'closed' AND (summary <> '' OR COALESCE(cardinality(key_entities), 0) > 0)
			  AND (
			      (search_tsv IS NOT NULL AND $4 <> '' AND search_tsv @@ to_tsquery('simple', NULLIF($4, '')))
			      OR ((search_tsv IS NULL OR $4 = '') AND (
			          to_tsvector('simple', summary) @@ plainto_tsquery('simple', $3)
			          OR summary ILIKE '%' || $3 || '%'
			          OR summary % $3
			      ))
			  )
			ORDER BY CASE
			    WHEN search_tsv IS NOT NULL AND $4 <> '' THEN ts_rank_cd(search_tsv, to_tsquery('simple', NULLIF($4, '')), 32)
			    ELSE GREATEST(ts_rank(to_tsvector('simple', summary), plainto_tsquery('simple', $3)), similarity(summary, $3))
			END DESC, updated_at DESC
			LIMIT $5`, userID, botID, q, tsq, scanLimit)
		if err != nil {
			return nil, err
		}
		rank := 0
		for rows.Next() {
			seg, err := scanTopicSegment(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			docText := strings.TrimSpace(seg.Summary)
			if len(seg.KeyEntities) > 0 {
				docText = strings.TrimSpace(docText + " " + strings.Join(seg.KeyEntities, " "))
			}
			if !pgRowMeetsMinCoverage(q, qTokens, docText, searchtok.DefaultDocMaxRunes) {
				continue
			}
			rank++
			cur := rrf[seg.ID]
			cur.Segment = seg
			cur.Score += 1.0 / (rrfConstant + float64(rank))
			rrf[seg.ID] = cur
			if rank >= candLimit {
				break
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	now := time.Now().UTC()
	out := make([]ScoredTopicSegment, 0, len(rrf))
	for _, v := range rrf {
		v.Score = ComputeTopicSegmentScore(v.Score, v.Segment, now)
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Segment.ID < out[j].Segment.ID
	})
	if len(out) > topK {
		out = out[:topK]
	}
	return out, nil
}

func (s *PostgresStore) AcquireMemoryScopeLock(ctx context.Context, userID string, botID *string) error {
	_, err := s.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, scopeLockKey(userID, botID))
	return err
}

const memorySelectCols = `id::text, user_id::text, bot_id::text, tier, status, content, source, source_message_id::text, source_quote, is_pinned, expires_at, version, content_hash, token_estimate, embedding::text, archived_reason, merged_into_id::text, sleep_run_id::text, memory_kind, access_count, last_accessed_at, valid_from, valid_until, superseded_by::text, fact_group_id::text, created_at, updated_at`

func scanMemory(row pgx.Row) (Memory, error) {
	var mem Memory
	var tier, status, source, kind string
	var vecStr *string
	err := row.Scan(
		&mem.ID, &mem.UserID, &mem.BotID, &tier, &status, &mem.Content, &source,
		&mem.SourceMessageID, &mem.SourceQuote, &mem.IsPinned, &mem.ExpiresAt,
		&mem.Version, &mem.ContentHash, &mem.TokenEstimate, &vecStr,
		&mem.ArchivedReason, &mem.MergedIntoID, &mem.SleepRunID,
		&kind, &mem.AccessCount, &mem.LastAccessedAt, &mem.ValidFrom, &mem.ValidUntil,
		&mem.SupersededBy, &mem.FactGroupID,
		&mem.CreatedAt, &mem.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Memory{}, ErrNotFound
	}
	if err != nil {
		return Memory{}, err
	}
	mem.Tier = protocol.MemoryTier(tier)
	mem.Status = protocol.MemoryStatus(status)
	mem.Source = protocol.MemorySource(source)
	mem.MemoryKind = NormalizeMemoryKind(MemoryKind(kind), mem.ExpiresAt)
	mem.Embedding = ParseVectorLiteral(vecStr)
	if mem.FactGroupID == "" {
		mem.FactGroupID = mem.ID
	}
	return mem, nil
}

func (s *PostgresStore) CreateMemory(ctx context.Context, mem Memory) (Memory, error) {
	if mem.ID == "" {
		mem.ID = uuid.NewString()
	}
	if mem.Version <= 0 {
		mem.Version = 1
	}
	if mem.Tier == "" {
		mem.Tier = protocol.MemoryTierHot
	}
	if mem.Status == "" {
		mem.Status = protocol.MemoryStatusActive
	}
	mem.MemoryKind = NormalizeMemoryKind(mem.MemoryKind, mem.ExpiresAt)
	if mem.ValidFrom.IsZero() {
		mem.ValidFrom = time.Now().UTC()
	} else {
		mem.ValidFrom = mem.ValidFrom.UTC()
	}
	if strings.TrimSpace(mem.FactGroupID) == "" {
		mem.FactGroupID = mem.ID
	}
	var searchTokens *string
	if mem.SearchTokens != "" {
		v := mem.SearchTokens
		searchTokens = &v
	} else {
		searchTokens = memorySearchTokensSQL(mem.Content)
	}
	return scanMemory(s.db.QueryRow(ctx, `
		INSERT INTO memories (
			id, user_id, bot_id, tier, status, content, source,
			source_message_id, source_quote, is_pinned, expires_at,
			version, content_hash, token_estimate, embedding,
			archived_reason, merged_into_id, sleep_run_id,
			memory_kind, access_count, last_accessed_at, valid_from, valid_until,
			superseded_by, fact_group_id, search_tsv
		)
		VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7,
			$8::uuid, $9, $10, $11,
			$12, $13, $14, $15::vector,
			$16, $17::uuid, $18::uuid,
			$19, $20, $21, $22, $23,
			$24::uuid, $25::uuid, to_tsvector('simple', $26::text)
		)
		RETURNING `+memorySelectCols,
		mem.ID, mem.UserID, mem.BotID, string(mem.Tier), string(mem.Status), mem.Content, string(mem.Source),
		mem.SourceMessageID, mem.SourceQuote, mem.IsPinned, mem.ExpiresAt,
		mem.Version, mem.ContentHash, mem.TokenEstimate, FormatVectorLiteral(mem.Embedding),
		mem.ArchivedReason, normalizeOptionalUUIDPtr(mem.MergedIntoID), normalizeOptionalUUIDPtr(mem.SleepRunID),
		string(mem.MemoryKind), mem.AccessCount, mem.LastAccessedAt, mem.ValidFrom, mem.ValidUntil,
		normalizeOptionalUUIDPtr(mem.SupersededBy), mem.FactGroupID, searchTokens,
	))
}

func (s *PostgresStore) GetMemoryByID(ctx context.Context, userID, memoryID string) (Memory, error) {
	return scanMemory(s.db.QueryRow(ctx, `
		SELECT `+memorySelectCols+` FROM memories WHERE user_id = $1::uuid AND id = $2::uuid`, userID, memoryID))
}

func (s *PostgresStore) ListMemories(ctx context.Context, filter MemoryFilter) ([]Memory, error) {
	now := filter.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	clauses := []string{"user_id = $1::uuid"}
	args := []any{filter.UserID}
	idx := 2

	switch filter.Scope {
	case protocol.MemoryScopeGlobal:
		clauses = append(clauses, "bot_id IS NULL")
	case protocol.MemoryScopeBot:
		if filter.BotID == nil {
			return nil, nil
		}
		clauses = append(clauses, fmt.Sprintf("bot_id = $%d::uuid", idx))
		args = append(args, *filter.BotID)
		idx++
	default:
		if filter.BotID != nil {
			clauses = append(clauses, fmt.Sprintf("(bot_id IS NULL OR bot_id = $%d::uuid)", idx))
			args = append(args, *filter.BotID)
			idx++
		}
	}

	if filter.Tier != nil {
		clauses = append(clauses, fmt.Sprintf("tier = $%d", idx))
		args = append(args, string(*filter.Tier))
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
	}
	if len(filter.MemoryKinds) > 0 {
		ks := make([]string, len(filter.MemoryKinds))
		for i, k := range filter.MemoryKinds {
			ks[i] = string(k)
		}
		clauses = append(clauses, fmt.Sprintf("memory_kind = ANY($%d::text[])", idx))
		args = append(args, ks)
		idx++
	}
	if len(filter.ExcludeKinds) > 0 {
		ks := make([]string, len(filter.ExcludeKinds))
		for i, k := range filter.ExcludeKinds {
			ks[i] = string(k)
		}
		clauses = append(clauses, fmt.Sprintf("NOT (memory_kind = ANY($%d::text[]))", idx))
		args = append(args, ks)
		idx++
	}
	if !filter.IncludeHistory {
		if filter.IncludeExpired {
			clauses = append(clauses, "(valid_until IS NULL OR status = 'expired')")
		} else {
			clauses = append(clauses, "valid_until IS NULL")
		}
	}
	if !filter.IncludeExpired {
		clauses = append(clauses, fmt.Sprintf("(expires_at IS NULL OR expires_at > $%d)", idx))
		args = append(args, now.UTC())
		idx++
	}

	q := `SELECT ` + memorySelectCols + ` FROM memories WHERE ` + strings.Join(clauses, " AND ") + ` ORDER BY created_at ASC, id ASC`
	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		mem, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, mem)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateMemoryOptimistic(ctx context.Context, mem Memory, expectedVersion int) (Memory, error) {
	mem.MemoryKind = NormalizeMemoryKind(mem.MemoryKind, mem.ExpiresAt)
	searchTokens := memorySearchTokensSQL(mem.Content)
	updated, err := scanMemory(s.db.QueryRow(ctx, `
		UPDATE memories
		SET tier = $3, status = $4, content = $5, is_pinned = $6, expires_at = $7,
		    version = version + 1, content_hash = $8, token_estimate = $9,
		    embedding = COALESCE($10::vector, embedding),
		    archived_reason = $11, merged_into_id = $12::uuid, sleep_run_id = $13::uuid,
		    memory_kind = $14, valid_until = $15, superseded_by = $16::uuid,
		    search_tsv = to_tsvector('simple', $17::text),
		    updated_at = now()
		WHERE user_id = $2::uuid AND id = $1::uuid AND version = $18
		RETURNING `+memorySelectCols,
		mem.ID, mem.UserID, string(mem.Tier), string(mem.Status), mem.Content, mem.IsPinned, mem.ExpiresAt,
		mem.ContentHash, mem.TokenEstimate, FormatVectorLiteral(mem.Embedding),
		mem.ArchivedReason, normalizeOptionalUUIDPtr(mem.MergedIntoID), normalizeOptionalUUIDPtr(mem.SleepRunID),
		string(mem.MemoryKind), mem.ValidUntil, normalizeOptionalUUIDPtr(mem.SupersededBy),
		searchTokens, expectedVersion,
	))
	if errors.Is(err, ErrNotFound) {
		latest, getErr := s.GetMemoryByID(ctx, mem.UserID, mem.ID)
		if getErr != nil {
			return Memory{}, getErr
		}
		return latest, ErrConflict
	}
	return updated, err
}

func (s *PostgresStore) UpdateMemoryForce(ctx context.Context, mem Memory) (Memory, error) {
	mem.MemoryKind = NormalizeMemoryKind(mem.MemoryKind, mem.ExpiresAt)
	searchTokens := memorySearchTokensSQL(mem.Content)
	return scanMemory(s.db.QueryRow(ctx, `
		UPDATE memories
		SET tier = $3, status = $4, content = $5, is_pinned = $6, expires_at = $7,
		    version = version + 1, content_hash = $8, token_estimate = $9,
		    embedding = COALESCE($10::vector, embedding),
		    archived_reason = $11, merged_into_id = $12::uuid, sleep_run_id = $13::uuid,
		    memory_kind = $14, valid_until = $15, superseded_by = $16::uuid,
		    search_tsv = to_tsvector('simple', $17::text),
		    updated_at = now()
		WHERE user_id = $2::uuid AND id = $1::uuid
		RETURNING `+memorySelectCols,
		mem.ID, mem.UserID, string(mem.Tier), string(mem.Status), mem.Content, mem.IsPinned, mem.ExpiresAt,
		mem.ContentHash, mem.TokenEstimate, FormatVectorLiteral(mem.Embedding),
		mem.ArchivedReason, normalizeOptionalUUIDPtr(mem.MergedIntoID), normalizeOptionalUUIDPtr(mem.SleepRunID),
		string(mem.MemoryKind), mem.ValidUntil, normalizeOptionalUUIDPtr(mem.SupersededBy),
		searchTokens,
	))
}

func (s *PostgresStore) SearchColdMemoriesHybrid(ctx context.Context, userID string, botID *string, query string, queryVec []float32, now time.Time, topK int) ([]ScoredMemory, error) {
	scope := protocol.MemoryScopeGlobal
	if botID != nil && *botID != "" {
		scope = protocol.MemoryScopeAll
	}
	return s.SearchMemoriesHybridV28(ctx, MemorySearchOptions{
		UserID:         userID,
		BotID:          botID,
		Scope:          scope,
		Tiers:          []protocol.MemoryTier{protocol.MemoryTierCold},
		Query:          query,
		QueryVec:       queryVec,
		IncludeHistory: false,
		Now:            now,
		TopK:           topK,
	})
}

func (s *PostgresStore) SweepExpiredMemories(ctx context.Context, now time.Time) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	// Mark unpinned expired memories as expired without prematurely demoting tier='cold';
	// cold-archiving with temporary_grace_days + archived_reason='expired' + undo revisions
	// is owned strictly by Sleep Layer 1b.
	tag, err := s.db.Exec(ctx, `
		UPDATE memories
		SET status = 'expired', version = version + 1, updated_at = $1
		WHERE status = 'active'
		  AND is_pinned = false
		  AND expires_at IS NOT NULL
		  AND expires_at <= $1`, now.UTC())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

const revisionSelectCols = `id::text, memory_id::text, user_id::text, bot_id::text, action, before_snapshot, after_snapshot, blocklist_ids::text[], actor, trigger_message_id::text, reverted_by_revision_id::text, batch_id::text, created_at`

func scanMemoryRevision(row pgx.Row) (MemoryRevision, error) {
	var rev MemoryRevision
	var action, actor string
	var beforeRaw, afterRaw []byte
	err := row.Scan(
		&rev.ID, &rev.MemoryID, &rev.UserID, &rev.BotID, &action,
		&beforeRaw, &afterRaw, &rev.BlocklistIDs, &actor,
		&rev.TriggerMessageID, &rev.RevertedByRevisionID, &rev.BatchID, &rev.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return MemoryRevision{}, ErrNotFound
	}
	if err != nil {
		return MemoryRevision{}, err
	}
	rev.Action = protocol.MemoryRevisionAction(action)
	rev.Actor = protocol.MemoryRevisionActor(actor)
	rev.BeforeSnapshot = beforeRaw
	rev.AfterSnapshot = afterRaw
	return rev, nil
}

func (s *PostgresStore) CreateMemoryRevision(ctx context.Context, rev MemoryRevision) (MemoryRevision, error) {
	if rev.ID == "" {
		rev.ID = uuid.NewString()
	}
	if rev.BlocklistIDs == nil {
		rev.BlocklistIDs = []string{}
	}
	var beforeArg, afterArg any
	if len(rev.BeforeSnapshot) > 0 {
		beforeArg = string(rev.BeforeSnapshot)
	}
	if len(rev.AfterSnapshot) > 0 {
		afterArg = string(rev.AfterSnapshot)
	}
	return scanMemoryRevision(s.db.QueryRow(ctx, `
		INSERT INTO memory_revisions (
			id, memory_id, user_id, bot_id, action, before_snapshot, after_snapshot,
			blocklist_ids, actor, trigger_message_id, reverted_by_revision_id, batch_id
		)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5, $6::jsonb, $7::jsonb, $8::uuid[], $9, $10::uuid, $11::uuid, $12::uuid)
		RETURNING `+revisionSelectCols,
		rev.ID, rev.MemoryID, rev.UserID, rev.BotID, string(rev.Action),
		beforeArg, afterArg, rev.BlocklistIDs, string(rev.Actor),
		rev.TriggerMessageID, rev.RevertedByRevisionID, normalizeOptionalUUIDPtr(rev.BatchID),
	))
}

func (s *PostgresStore) GetMemoryRevisionByID(ctx context.Context, userID, revisionID string) (MemoryRevision, error) {
	return scanMemoryRevision(s.db.QueryRow(ctx, `
		SELECT `+revisionSelectCols+` FROM memory_revisions WHERE user_id = $1::uuid AND id = $2::uuid`, userID, revisionID))
}

func (s *PostgresStore) ListMemoryRevisions(ctx context.Context, userID string, botID *string, limit int) ([]MemoryRevision, error) {
	if limit <= 0 {
		limit = 50
	}
	var (
		rows pgx.Rows
		err  error
	)
	if botID != nil {
		if *botID == "" {
			rows, err = s.db.Query(ctx, `SELECT `+revisionSelectCols+` FROM memory_revisions WHERE user_id = $1::uuid AND bot_id IS NULL ORDER BY created_at DESC LIMIT $2`, userID, limit)
		} else {
			rows, err = s.db.Query(ctx, `SELECT `+revisionSelectCols+` FROM memory_revisions WHERE user_id = $1::uuid AND bot_id = $2::uuid ORDER BY created_at DESC LIMIT $3`, userID, *botID, limit)
		}
	} else {
		rows, err = s.db.Query(ctx, `SELECT `+revisionSelectCols+` FROM memory_revisions WHERE user_id = $1::uuid ORDER BY created_at DESC LIMIT $2`, userID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MemoryRevision
	for rows.Next() {
		rev, err := scanMemoryRevision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rev)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListMemoryRevisionsByTriggerMessage(ctx context.Context, userID, triggerMessageID string) ([]MemoryRevision, error) {
	rows, err := s.db.Query(ctx, `
		SELECT `+revisionSelectCols+` FROM memory_revisions
		WHERE user_id = $1::uuid AND trigger_message_id = $2::uuid
		ORDER BY created_at ASC`, userID, triggerMessageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MemoryRevision
	for rows.Next() {
		rev, err := scanMemoryRevision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rev)
	}
	return out, rows.Err()
}

func (s *PostgresStore) MarkRevisionReverted(ctx context.Context, userID, revisionID, revertedByRevisionID string) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE memory_revisions SET reverted_by_revision_id = $3::uuid
		WHERE user_id = $1::uuid AND id = $2::uuid`, userID, revisionID, revertedByRevisionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

const blocklistSelectCols = `id::text, user_id::text, bot_id::text, intent_text, normalized_keywords, embedding::text, source_message_id::text, is_active, created_at, updated_at`

func scanBlocklistItem(row pgx.Row) (MemoryBlocklistItem, error) {
	var item MemoryBlocklistItem
	var vecStr *string
	err := row.Scan(
		&item.ID, &item.UserID, &item.BotID, &item.IntentText,
		&item.NormalizedKeywords, &vecStr, &item.SourceMessageID,
		&item.IsActive, &item.CreatedAt, &item.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return MemoryBlocklistItem{}, ErrNotFound
	}
	if err != nil {
		return MemoryBlocklistItem{}, err
	}
	item.Embedding = ParseVectorLiteral(vecStr)
	return item, nil
}

func (s *PostgresStore) CreateBlocklistItem(ctx context.Context, item MemoryBlocklistItem) (MemoryBlocklistItem, error) {
	if item.ID == "" {
		item.ID = uuid.NewString()
	}
	if item.NormalizedKeywords == nil {
		item.NormalizedKeywords = []string{}
	}
	return scanBlocklistItem(s.db.QueryRow(ctx, `
		INSERT INTO memory_blocklist (id, user_id, bot_id, intent_text, normalized_keywords, embedding, source_message_id, is_active)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6::vector, $7::uuid, $8)
		RETURNING `+blocklistSelectCols,
		item.ID, item.UserID, item.BotID, item.IntentText, item.NormalizedKeywords,
		FormatVectorLiteral(item.Embedding), item.SourceMessageID, item.IsActive,
	))
}

func (s *PostgresStore) GetBlocklistItemByID(ctx context.Context, userID, itemID string) (MemoryBlocklistItem, error) {
	return scanBlocklistItem(s.db.QueryRow(ctx, `
		SELECT `+blocklistSelectCols+` FROM memory_blocklist WHERE user_id = $1::uuid AND id = $2::uuid`, userID, itemID))
}

func (s *PostgresStore) ListBlocklistItems(ctx context.Context, userID string, botID *string, activeOnly bool) ([]MemoryBlocklistItem, error) {
	clauses := []string{"user_id = $1::uuid"}
	args := []any{userID}
	idx := 2
	if activeOnly {
		clauses = append(clauses, "is_active = true")
	}
	if botID != nil {
		if *botID == "" {
			clauses = append(clauses, "bot_id IS NULL")
		} else {
			clauses = append(clauses, fmt.Sprintf("(bot_id IS NULL OR bot_id = $%d::uuid)", idx))
			args = append(args, *botID)
			idx++
		}
	}
	rows, err := s.db.Query(ctx, `SELECT `+blocklistSelectCols+` FROM memory_blocklist WHERE `+strings.Join(clauses, " AND ")+` ORDER BY created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MemoryBlocklistItem
	for rows.Next() {
		item, err := scanBlocklistItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListBlocklistItemsStrict(ctx context.Context, userID string, botID *string, activeOnly bool) ([]MemoryBlocklistItem, error) {
	clauses := []string{"user_id = $1::uuid"}
	args := []any{userID}
	idx := 2
	if activeOnly {
		clauses = append(clauses, "is_active = true")
	}
	if botID == nil || *botID == "" {
		clauses = append(clauses, "bot_id IS NULL")
	} else {
		clauses = append(clauses, fmt.Sprintf("bot_id = $%d::uuid", idx))
		args = append(args, *botID)
		idx++
	}
	rows, err := s.db.Query(ctx, `SELECT `+blocklistSelectCols+` FROM memory_blocklist WHERE `+strings.Join(clauses, " AND ")+` ORDER BY created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MemoryBlocklistItem
	for rows.Next() {
		item, err := scanBlocklistItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *PostgresStore) SetBlocklistItemActive(ctx context.Context, userID, itemID string, active bool) (MemoryBlocklistItem, error) {
	return scanBlocklistItem(s.db.QueryRow(ctx, `
		UPDATE memory_blocklist SET is_active = $3, updated_at = now()
		WHERE user_id = $1::uuid AND id = $2::uuid
		RETURNING `+blocklistSelectCols, userID, itemID, active))
}

func (s *PostgresStore) GetLatestSyncSeq(ctx context.Context, userID string) (int64, error) {
	var seq int64
	err := s.db.QueryRow(ctx, `SELECT COALESCE(MAX(change_seq), 0) FROM sync_events WHERE user_id = $1::uuid`, userID).Scan(&seq)
	return seq, err
}

func (s *PostgresStore) GetOldestSyncSeq(ctx context.Context, userID string) (int64, error) {
	var seq int64
	err := s.db.QueryRow(ctx, `SELECT COALESCE(MIN(change_seq), 0) FROM sync_events WHERE user_id = $1::uuid`, userID).Scan(&seq)
	return seq, err
}

func (s *PostgresStore) ListSyncEvents(ctx context.Context, userID string, sinceSeq int64, limit int) ([]SyncEvent, bool, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(ctx, `
		SELECT change_seq, user_id::text, entity_type, entity_id::text, op, payload, created_at
		FROM sync_events
		WHERE user_id = $1::uuid AND change_seq > $2
		ORDER BY change_seq ASC
		LIMIT $3`, userID, sinceSeq, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []SyncEvent
	for rows.Next() {
		var evt SyncEvent
		var et, op string
		if err := rows.Scan(&evt.ChangeSeq, &evt.UserID, &et, &evt.EntityID, &op, &evt.Payload, &evt.CreatedAt); err != nil {
			return nil, false, err
		}
		evt.EntityType = protocol.SyncEntityType(et)
		evt.Op = protocol.SyncOp(op)
		out = append(out, evt)
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	return out, hasMore, rows.Err()
}

const jobSelectCols = `id::text, kind, dedupe_key, payload, status, run_after, attempts, max_attempts, last_error, locked_at, created_at`

func scanBGJob(row pgx.Row) (BGJob, error) {
	var j BGJob
	var kind, status string
	err := row.Scan(&j.ID, &kind, &j.DedupeKey, &j.Payload, &status, &j.RunAfter, &j.Attempts, &j.MaxAttempts, &j.LastError, &j.LockedAt, &j.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return BGJob{}, ErrNotFound
	}
	if err != nil {
		return BGJob{}, err
	}
	j.Kind = BGJobKind(kind)
	j.Status = BGJobStatus(status)
	return j, nil
}

func (s *PostgresStore) EnqueueJob(ctx context.Context, job BGJob) (BGJob, error) {
	if job.ID == "" {
		job.ID = uuid.NewString()
	}
	if job.RunAfter.IsZero() {
		job.RunAfter = time.Now().UTC()
	}
	if job.MaxAttempts <= 0 {
		switch job.Kind {
		case JobKindMemoryExtract:
			job.MaxAttempts = 5
		case JobKindTopicPreheat, JobKindContextPrecompact:
			job.MaxAttempts = 2
		default:
			job.MaxAttempts = 3
		}
	}
	payload := job.Payload
	if len(payload) == 0 {
		payload = json.RawMessage("{}")
	}
	// Upsert against partial unique index (dedupe_key) WHERE status IN ('pending','running').
	// If already pending, update payload & run_after (debounce/early-trigger). If running, leave running row untouched.
	return scanBGJob(s.db.QueryRow(ctx, `
		INSERT INTO bg_jobs (id, kind, dedupe_key, payload, status, run_after, max_attempts)
		VALUES ($1::uuid, $2, $3, $4::jsonb, 'pending', $5, $6)
		ON CONFLICT (dedupe_key) WHERE status IN ('pending', 'running')
		DO UPDATE SET
			payload = CASE WHEN bg_jobs.status = 'pending' THEN EXCLUDED.payload ELSE bg_jobs.payload END,
			run_after = CASE WHEN bg_jobs.status = 'pending' THEN EXCLUDED.run_after ELSE bg_jobs.run_after END
		RETURNING `+jobSelectCols,
		job.ID, string(job.Kind), job.DedupeKey, string(payload), job.RunAfter.UTC(), job.MaxAttempts,
	))
}

func (s *PostgresStore) ClaimNextJob(ctx context.Context, now time.Time) (*BGJob, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	j, err := scanBGJob(s.db.QueryRow(ctx, `
		UPDATE bg_jobs
		SET status = 'running', attempts = attempts + 1, locked_at = $1
		WHERE id = (
			SELECT id FROM bg_jobs
			WHERE status = 'pending' AND run_after <= $1
			ORDER BY run_after ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		RETURNING `+jobSelectCols, now.UTC()))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func (s *PostgresStore) CompleteJob(ctx context.Context, jobID string) error {
	_, err := s.db.Exec(ctx, `UPDATE bg_jobs SET status = 'done' WHERE id = $1::uuid`, jobID)
	return err
}

func (s *PostgresStore) FailJob(ctx context.Context, jobID string, errMsg string, retryAfter *time.Time) error {
	if retryAfter != nil {
		_, err := s.db.Exec(ctx, `
			UPDATE bg_jobs
			SET last_error = $2,
			    status = CASE WHEN attempts < max_attempts THEN 'pending' ELSE 'failed' END,
			    run_after = CASE WHEN attempts < max_attempts THEN $3 ELSE run_after END,
			    locked_at = CASE WHEN attempts < max_attempts THEN NULL ELSE locked_at END
			WHERE id = $1::uuid`, jobID, errMsg, retryAfter.UTC())
		return err
	}
	_, err := s.db.Exec(ctx, `UPDATE bg_jobs SET status = 'failed', last_error = $2 WHERE id = $1::uuid`, jobID, errMsg)
	return err
}

func (s *PostgresStore) ListJobs(ctx context.Context, statusFilter BGJobStatus) ([]BGJob, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if statusFilter != "" {
		rows, err = s.db.Query(ctx, `SELECT `+jobSelectCols+` FROM bg_jobs WHERE status = $1 ORDER BY created_at ASC`, string(statusFilter))
	} else {
		rows, err = s.db.Query(ctx, `SELECT `+jobSelectCols+` FROM bg_jobs ORDER BY created_at ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BGJob
	for rows.Next() {
		j, err := scanBGJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}
