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

const (
	conversationMessageSelectCols = `m.id::text, m.bot_id::text, m.user_id::text, m.seq, m.client_msg_id::text, m.role, m.content, m.status, m.reply_to_message_id::text, m.parent_user_message_id::text, m.topic_segment_id::text, m.sent_timezone, m.token_count, m.created_at, m.updated_at`
	conversationSegmentSelectCols = `ts.id::text, ts.bot_id::text, ts.user_id::text, ts.start_seq, ts.end_seq, ts.summary, ts.key_entities, ts.embedding::text, ts.loaded_tools, ts.tool_outputs_cleared_through, ts.compacted_through_seq, ts.compaction_summary, ts.compaction_state, ts.compaction_count, ts.last_prompt_input_tokens, ts.last_prompt_est_tokens, ts.last_prompt_was_compacted, ts.tool_clear_marks, ts.procedural_snapshot, ts.ended_at, ts.last_user_interaction_at, ts.preheated_summary, ts.preheated_through_seq, ts.preheated_at, ts.carryover_summary, ts.routing_meta, ts.status, ts.created_at, ts.updated_at`
)

func filterValidUUIDs(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, id := range raw {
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
		out = append(out, id)
	}
	return out
}

// buildValidConversationMessageClauses constructs the shared SQL validity predicates for all
// V2.13 conversation message queries (search, get-by-id, adjacent window, and segment sampling),
// including V2.11 carrier-shell exclusion (`NOT m.is_carrier`) and scheduled-turn run_id exclusion.
func buildValidConversationMessageClauses(startIdx int, excl ConversationMessageExclusion) ([]string, []any, int) {
	clauses := []string{
		"m.role <> 'system_event'",
		"m.status NOT IN ('superseded', 'failed', 'streaming')",
		"btrim(m.content) <> ''",
		"NOT m.is_carrier",
	}
	var args []any
	idx := startIdx

	if exclIDs := filterValidUUIDs(excl.ExcludeMessageIDs); len(exclIDs) > 0 {
		clauses = append(clauses, fmt.Sprintf("NOT (m.id = ANY($%d::uuid[]))", idx))
		args = append(args, exclIDs)
		idx++
	}
	if parentID := strings.TrimSpace(excl.ExcludeParentUserMessageID); parentID != "" {
		if _, err := uuid.Parse(parentID); err == nil {
			clauses = append(clauses, fmt.Sprintf("(m.parent_user_message_id IS NULL OR m.parent_user_message_id <> $%d::uuid)", idx))
			args = append(args, parentID)
			idx++
		}
	}
	if runID := strings.TrimSpace(excl.ExcludeRunID); runID != "" {
		if _, err := uuid.Parse(runID); err == nil {
			clauses = append(clauses, fmt.Sprintf("(m.run_id IS NULL OR m.run_id <> $%d::uuid)", idx))
			args = append(args, runID)
			idx++
		}
	}
	return clauses, args, idx
}

func scanConversationMessage(row pgx.Row, botName *string, score *float64) (Message, error) {
	var msg Message
	var role, status string
	dest := []any{
		&msg.ID, &msg.BotID, &msg.UserID, &msg.Seq, &msg.ClientMsgID,
		&role, &msg.Content, &status,
		&msg.ReplyToMessageID, &msg.ParentUserMessageID, &msg.TopicSegmentID,
		&msg.SentTimezone, &msg.TokenCount, &msg.CreatedAt, &msg.UpdatedAt,
	}
	if botName != nil {
		dest = append(dest, botName)
	}
	if score != nil {
		dest = append(dest, score)
	}
	err := row.Scan(dest...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	msg.Role = protocol.MessageRole(role)
	msg.Status = protocol.MessageStatus(status)
	return msg, nil
}

func scanConversationTopicSegment(row pgx.Row) (TopicSegment, string, error) {
	var seg TopicSegment
	var vecStr *string
	var loadedRaw []byte
	var clearMarksRaw []byte
	var routingMetaRaw []byte
	var status string
	var botName string
	err := row.Scan(
		&seg.ID, &seg.BotID, &seg.UserID, &seg.StartSeq, &seg.EndSeq,
		&seg.Summary, &seg.KeyEntities, &vecStr, &loadedRaw, &seg.ToolOutputsClearedThrough,
		&seg.CompactedThroughSeq, &seg.CompactionSummary, &seg.CompactionState, &seg.CompactionCount,
		&seg.LastPromptInputTokens, &seg.LastPromptEstTokens, &seg.LastPromptWasCompacted, &clearMarksRaw,
		&seg.ProceduralSnapshot, &seg.EndedAt, &seg.LastUserInteractionAt,
		&seg.PreheatedSummary, &seg.PreheatedThroughSeq, &seg.PreheatedAt,
		&seg.CarryoverSummary, &routingMetaRaw, &status, &seg.CreatedAt, &seg.UpdatedAt,
		&botName,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return TopicSegment{}, "", ErrNotFound
	}
	if err != nil {
		return TopicSegment{}, "", err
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
	return seg, botName, nil
}

// escapePGILikePattern escapes backslash, percent, and underscore in strict order
// so PostgreSQL `ILIKE $k ESCAPE '\'` matches the raw query literally without wildcard injection.
func escapePGILikePattern(raw string) string {
	escaped := strings.ReplaceAll(raw, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `%`, `\%`)
	escaped = strings.ReplaceAll(escaped, `_`, `\_`)
	return "%" + escaped + "%"
}

func buildSearchConversationMessagesSQL(filter ConversationMessageSearchFilter, rawQ, tsq string, scanLimit int) (string, []any, bool) {
	userID := strings.TrimSpace(filter.UserID)
	if _, err := uuid.Parse(userID); err != nil {
		return "", nil, false
	}
	var botID string
	if filter.BotID != nil && strings.TrimSpace(*filter.BotID) != "" {
		botID = strings.TrimSpace(*filter.BotID)
		if _, err := uuid.Parse(botID); err != nil {
			return "", nil, false
		}
	}

	// Security invariant: m.user_id = $1::uuid is ALWAYS the first WHERE predicate.
	clauses := []string{"m.user_id = $1::uuid"}
	args := []any{userID}
	idx := 2

	validClauses, validArgs, nextIdx := buildValidConversationMessageClauses(idx, filter.Exclude)
	clauses = append(clauses, validClauses...)
	args = append(args, validArgs...)
	idx = nextIdx

	if botID != "" {
		clauses = append(clauses, fmt.Sprintf("m.bot_id = $%d::uuid", idx))
		args = append(args, botID)
		idx++
	}
	if filter.From != nil && !filter.From.IsZero() {
		clauses = append(clauses, fmt.Sprintf("m.created_at >= $%d", idx))
		args = append(args, filter.From.UTC())
		idx++
	}
	if filter.To != nil && !filter.To.IsZero() {
		clauses = append(clauses, fmt.Sprintf("m.created_at < $%d", idx))
		args = append(args, filter.To.UTC())
		idx++
	}

	rawParam := idx
	ilikeParam := idx + 1
	ilikeEsc := escapePGILikePattern(rawQ)
	var (
		scoreExpr  string
		limitParam int
	)
	if tsq != "" {
		tsqParam := idx + 2
		limitParam = idx + 3
		args = append(args, rawQ, ilikeEsc, tsq, scanLimit)
		clauses = append(clauses, fmt.Sprintf(`(
			(m.search_tsv IS NOT NULL AND m.search_tsv @@ to_tsquery('simple', $%d))
			OR (m.search_tsv IS NULL AND (
				to_tsvector('simple', m.content) @@ plainto_tsquery('simple', $%d)
				OR m.content ILIKE $%d ESCAPE '\'
				OR m.content %% $%d
			))
		)`, tsqParam, rawParam, ilikeParam, rawParam))
		scoreExpr = fmt.Sprintf(`CASE
			WHEN m.search_tsv IS NOT NULL THEN
				ts_rank_cd(m.search_tsv, to_tsquery('simple', $%d), 32)
			ELSE
				GREATEST(
					ts_rank(to_tsvector('simple', m.content), plainto_tsquery('simple', $%d)),
					similarity(m.content, $%d)
				)
		END AS score`, tsqParam, rawParam, rawParam)
	} else {
		limitParam = idx + 2
		args = append(args, rawQ, ilikeEsc, scanLimit)
		clauses = append(clauses, fmt.Sprintf(`(
			to_tsvector('simple', m.content) @@ plainto_tsquery('simple', $%d)
			OR m.content ILIKE $%d ESCAPE '\'
			OR m.content %% $%d
		)`, rawParam, ilikeParam, rawParam))
		scoreExpr = fmt.Sprintf(`GREATEST(
			ts_rank(to_tsvector('simple', m.content), plainto_tsquery('simple', $%d)),
			similarity(m.content, $%d)
		) AS score`, rawParam, rawParam)
	}

	sqlStr := `SELECT ` + conversationMessageSelectCols + `, b.name,
		` + scoreExpr + `
	FROM messages m
	JOIN bots b ON b.id = m.bot_id AND b.user_id = $1::uuid AND b.deleted_at IS NULL
	WHERE ` + strings.Join(clauses, " AND ") +
		fmt.Sprintf(` ORDER BY score DESC, m.created_at DESC, m.id ASC LIMIT $%d`, limitParam)

	return sqlStr, args, true
}

func (s *PostgresStore) SearchConversationMessages(ctx context.Context, filter ConversationMessageSearchFilter) ([]MessageSearchHit, error) {
	q := strings.TrimSpace(filter.Query)
	if q == "" {
		return nil, nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 7
	}
	qTokens := searchtok.TokenizeQuery(q)
	tsq := searchtok.BuildPostgresORQuery(q)
	scanLimit := pgLexicalScanLimit(limit, qTokens)

	sqlStr, args, ok := buildSearchConversationMessagesSQL(filter, q, tsq, scanLimit)
	if !ok {
		return nil, nil
	}

	rows, err := s.db.Query(ctx, sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hits []MessageSearchHit
	qLower := strings.ToLower(q)
	for rows.Next() {
		var botName string
		var score float64
		msg, scanErr := scanConversationMessage(rows, &botName, &score)
		if scanErr != nil {
			return nil, scanErr
		}
		if tsq == "" {
			// When query yields no search tokens (pure symbols, wildcards like "%", "_", "5%", "\"),
			// enforce exact literal substring match symmetrically with MemoryStore so plainto_tsquery
			// stripping symbols (e.g. "5%" -> '5') never causes false positives.
			if !strings.Contains(strings.ToLower(msg.Content), qLower) {
				continue
			}
		} else if !pgRowMeetsMinCoverage(q, qTokens, msg.Content, searchtok.DefaultDocMaxRunes) {
			continue
		}
		hits = append(hits, MessageSearchHit{
			Message: msg,
			BotName: botName,
			Score:   score,
		})
		if len(hits) >= limit {
			break
		}
	}
	return hits, rows.Err()
}

func buildConversationSegmentBaseClauses(filter ConversationSegmentSearchFilter) ([]string, []any, int, bool) {
	userID := strings.TrimSpace(filter.UserID)
	if _, err := uuid.Parse(userID); err != nil {
		return nil, nil, 0, false
	}
	var botID string
	if filter.BotID != nil && strings.TrimSpace(*filter.BotID) != "" {
		botID = strings.TrimSpace(*filter.BotID)
		if _, err := uuid.Parse(botID); err != nil {
			return nil, nil, 0, false
		}
	}

	// Security invariant: ts.user_id = $1::uuid is ALWAYS the first WHERE predicate.
	clauses := []string{
		"ts.user_id = $1::uuid",
		"ts.status = 'closed'",
	}
	args := []any{userID}
	idx := 2

	if botID != "" {
		clauses = append(clauses, fmt.Sprintf("ts.bot_id = $%d::uuid", idx))
		args = append(args, botID)
		idx++
	}
	if filter.From != nil && !filter.From.IsZero() {
		clauses = append(clauses, fmt.Sprintf("COALESCE(ts.ended_at, ts.updated_at) >= $%d", idx))
		args = append(args, filter.From.UTC())
		idx++
	}
	if filter.To != nil && !filter.To.IsZero() {
		clauses = append(clauses, fmt.Sprintf("ts.created_at < $%d", idx))
		args = append(args, filter.To.UTC())
		idx++
	}

	return clauses, args, idx, true
}

func buildSearchConversationTopicSegmentsVectorSQL(filter ConversationSegmentSearchFilter, vecLit string, candLimit int) (string, []any, bool) {
	baseClauses, baseArgs, nextIdx, ok := buildConversationSegmentBaseClauses(filter)
	if !ok {
		return "", nil, false
	}
	clauses := append([]string(nil), baseClauses...)
	args := append([]any(nil), baseArgs...)
	vecParam := nextIdx
	limitParam := nextIdx + 1
	clauses = append(clauses,
		"ts.summary <> ''",
		"ts.embedding IS NOT NULL",
		fmt.Sprintf("(ts.embedding <=> $%d::vector) < 0.8", vecParam),
	)
	args = append(args, vecLit, candLimit)

	sqlStr := `SELECT ` + conversationSegmentSelectCols + `, b.name
	FROM topic_segments ts
	JOIN bots b ON b.id = ts.bot_id AND b.user_id = $1::uuid AND b.deleted_at IS NULL
	WHERE ` + strings.Join(clauses, " AND ") +
		fmt.Sprintf(` ORDER BY ts.embedding <=> $%d::vector ASC LIMIT $%d`, vecParam, limitParam)
	return sqlStr, args, true
}

func buildSearchConversationTopicSegmentsLexicalSQL(filter ConversationSegmentSearchFilter, rawQ, tsq string, scanLimit int) (string, []any, bool) {
	baseClauses, baseArgs, nextIdx, ok := buildConversationSegmentBaseClauses(filter)
	if !ok {
		return "", nil, false
	}
	clauses := append([]string(nil), baseClauses...)
	args := append([]any(nil), baseArgs...)
	rawParam := nextIdx
	ilikeParam := nextIdx + 1
	ilikeEsc := escapePGILikePattern(rawQ)

	clauses = append(clauses, "(ts.summary <> '' OR COALESCE(cardinality(ts.key_entities), 0) > 0)")

	var (
		orderScore string
		limitParam int
	)
	if tsq != "" {
		tsqParam := nextIdx + 2
		limitParam = nextIdx + 3
		args = append(args, rawQ, ilikeEsc, tsq, scanLimit)
		clauses = append(clauses, fmt.Sprintf(`(
			(ts.search_tsv IS NOT NULL AND ts.search_tsv @@ to_tsquery('simple', $%d))
			OR (ts.search_tsv IS NULL AND (
				to_tsvector('simple', ts.summary || ' ' || COALESCE(array_to_string(ts.key_entities, ' '), '')) @@ plainto_tsquery('simple', $%d)
				OR ts.summary ILIKE $%d ESCAPE '\'
				OR COALESCE(array_to_string(ts.key_entities, ' '), '') ILIKE $%d ESCAPE '\'
				OR ts.summary %% $%d
			))
		)`, tsqParam, rawParam, ilikeParam, ilikeParam, rawParam))
		orderScore = fmt.Sprintf(`CASE
			WHEN ts.search_tsv IS NOT NULL THEN ts_rank_cd(ts.search_tsv, to_tsquery('simple', $%d), 32)
			ELSE GREATEST(
				ts_rank(to_tsvector('simple', ts.summary || ' ' || COALESCE(array_to_string(ts.key_entities, ' '), '')), plainto_tsquery('simple', $%d)),
				similarity(ts.summary, $%d)
			)
		END`, tsqParam, rawParam, rawParam)
	} else {
		limitParam = nextIdx + 2
		args = append(args, rawQ, ilikeEsc, scanLimit)
		clauses = append(clauses, fmt.Sprintf(`(
			to_tsvector('simple', ts.summary || ' ' || COALESCE(array_to_string(ts.key_entities, ' '), '')) @@ plainto_tsquery('simple', $%d)
			OR ts.summary ILIKE $%d ESCAPE '\'
			OR COALESCE(array_to_string(ts.key_entities, ' '), '') ILIKE $%d ESCAPE '\'
			OR ts.summary %% $%d
		)`, rawParam, ilikeParam, ilikeParam, rawParam))
		orderScore = fmt.Sprintf(`GREATEST(
			ts_rank(to_tsvector('simple', ts.summary || ' ' || COALESCE(array_to_string(ts.key_entities, ' '), '')), plainto_tsquery('simple', $%d)),
			similarity(ts.summary, $%d)
		)`, rawParam, rawParam)
	}

	sqlStr := `SELECT ` + conversationSegmentSelectCols + `, b.name
	FROM topic_segments ts
	JOIN bots b ON b.id = ts.bot_id AND b.user_id = $1::uuid AND b.deleted_at IS NULL
	WHERE ` + strings.Join(clauses, " AND ") +
		fmt.Sprintf(` ORDER BY %s DESC, ts.updated_at DESC, ts.id ASC LIMIT $%d`, orderScore, limitParam)
	return sqlStr, args, true
}

func (s *PostgresStore) SearchConversationTopicSegments(ctx context.Context, filter ConversationSegmentSearchFilter) ([]ConversationTopicSegmentHit, error) {
	topK := filter.TopK
	if topK <= 0 {
		topK = 7
	}
	candLimit := candidateLimitForTopK(topK)
	rrf := make(map[string]ConversationTopicSegmentHit)

	// Branch 1: pgvector HNSW cosine recall (skipped cleanly when QueryVec is nil/empty).
	if vecLit := FormatVectorLiteral(filter.QueryVec); vecLit != nil {
		sqlStr, args, ok := buildSearchConversationTopicSegmentsVectorSQL(filter, *vecLit, candLimit)
		if !ok {
			return nil, nil
		}
		rows, err := s.db.Query(ctx, sqlStr, args...)
		if err != nil {
			return nil, err
		}
		rank := 0
		for rows.Next() {
			seg, botName, scanErr := scanConversationTopicSegment(rows)
			if scanErr != nil {
				rows.Close()
				return nil, scanErr
			}
			rank++
			cur := rrf[seg.ID]
			cur.Segment = seg
			cur.BotName = botName
			cur.Score += 1.0 / (rrfConstant + float64(rank))
			rrf[seg.ID] = cur
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	// Branch 2: search_tsv GIN lexical recall + unbackfilled fallback + MinCoverageGuard.
	if rawQ := strings.TrimSpace(filter.Query); rawQ != "" {
		qTokens := searchtok.TokenizeQuery(rawQ)
		tsq := searchtok.BuildPostgresORQuery(rawQ)
		scanLimit := pgLexicalScanLimit(candLimit, qTokens)
		sqlStr, args, ok := buildSearchConversationTopicSegmentsLexicalSQL(filter, rawQ, tsq, scanLimit)
		if !ok {
			return nil, nil
		}
		rows, err := s.db.Query(ctx, sqlStr, args...)
		if err != nil {
			return nil, err
		}
		rank := 0
		rawQLower := strings.ToLower(rawQ)
		for rows.Next() {
			seg, botName, scanErr := scanConversationTopicSegment(rows)
			if scanErr != nil {
				rows.Close()
				return nil, scanErr
			}
			docText := strings.TrimSpace(seg.Summary)
			if len(seg.KeyEntities) > 0 {
				docText = strings.TrimSpace(docText + " " + strings.Join(seg.KeyEntities, " "))
			}
			if tsq == "" {
				if !strings.Contains(strings.ToLower(docText), rawQLower) {
					continue
				}
			} else if !pgRowMeetsMinCoverage(rawQ, qTokens, docText, searchtok.DefaultDocMaxRunes) {
				continue
			}
			rank++
			cur := rrf[seg.ID]
			cur.Segment = seg
			cur.BotName = botName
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
	out := make([]ConversationTopicSegmentHit, 0, len(rrf))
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

func buildGetActiveMessageForConversationSearchSQL(userID, msgID string, excl ConversationMessageExclusion) (string, []any, bool) {
	userID = strings.TrimSpace(userID)
	msgID = strings.TrimSpace(msgID)
	if _, err := uuid.Parse(userID); err != nil {
		return "", nil, false
	}
	if _, err := uuid.Parse(msgID); err != nil {
		return "", nil, false
	}

	// Security invariant: m.user_id = $1::uuid is ALWAYS the first WHERE predicate.
	clauses := []string{
		"m.user_id = $1::uuid",
		"m.id = $2::uuid",
	}
	args := []any{userID, msgID}
	validClauses, validArgs, _ := buildValidConversationMessageClauses(3, excl)
	clauses = append(clauses, validClauses...)
	args = append(args, validArgs...)

	sqlStr := `SELECT ` + conversationMessageSelectCols + `, b.name
	FROM messages m
	JOIN bots b ON b.id = m.bot_id AND b.user_id = $1::uuid AND b.deleted_at IS NULL
	WHERE ` + strings.Join(clauses, " AND ")
	return sqlStr, args, true
}

func (s *PostgresStore) GetActiveMessageForConversationSearch(ctx context.Context, userID, msgID string, excl ConversationMessageExclusion) (Message, string, error) {
	sqlStr, args, ok := buildGetActiveMessageForConversationSearchSQL(userID, msgID, excl)
	if !ok {
		return Message{}, "", ErrNotFound
	}
	var botName string
	msg, err := scanConversationMessage(s.db.QueryRow(ctx, sqlStr, args...), &botName, nil)
	if err != nil {
		return Message{}, "", err
	}
	return msg, botName, nil
}

func buildGetClosedTopicSegmentForConversationSearchSQL(userID, segmentID string) (string, []any, bool) {
	userID = strings.TrimSpace(userID)
	segmentID = strings.TrimSpace(segmentID)
	if _, err := uuid.Parse(userID); err != nil {
		return "", nil, false
	}
	if _, err := uuid.Parse(segmentID); err != nil {
		return "", nil, false
	}

	// Security invariant: ts.user_id = $1::uuid is ALWAYS the first WHERE predicate.
	sqlStr := `SELECT ` + conversationSegmentSelectCols + `, b.name
	FROM topic_segments ts
	JOIN bots b ON b.id = ts.bot_id AND b.user_id = $1::uuid AND b.deleted_at IS NULL
	WHERE ts.user_id = $1::uuid AND ts.id = $2::uuid AND ts.status = 'closed'`
	return sqlStr, []any{userID, segmentID}, true
}

func (s *PostgresStore) GetClosedTopicSegmentForConversationSearch(ctx context.Context, userID, segmentID string) (TopicSegment, string, error) {
	sqlStr, args, ok := buildGetClosedTopicSegmentForConversationSearchSQL(userID, segmentID)
	if !ok {
		return TopicSegment{}, "", ErrNotFound
	}
	return scanConversationTopicSegment(s.db.QueryRow(ctx, sqlStr, args...))
}

func buildListAdjacentConversationMessagesSQL(req AdjacentConversationMessagesRequest, isBefore bool, limit int) (string, []any, bool) {
	userID := strings.TrimSpace(req.UserID)
	botID := strings.TrimSpace(req.BotID)
	if _, err := uuid.Parse(userID); err != nil {
		return "", nil, false
	}
	if _, err := uuid.Parse(botID); err != nil {
		return "", nil, false
	}
	if limit <= 0 {
		return "", nil, false
	}

	seqCmp := "m.seq > $3"
	orderDir := "ASC"
	if isBefore {
		seqCmp = "m.seq < $3"
		orderDir = "DESC"
	}

	// Security invariant: m.user_id = $1::uuid is ALWAYS the first WHERE predicate.
	clauses := []string{
		"m.user_id = $1::uuid",
		"m.bot_id = $2::uuid",
		seqCmp,
	}
	args := []any{userID, botID, req.AnchorSeq}
	validClauses, validArgs, nextIdx := buildValidConversationMessageClauses(4, req.Exclude)
	clauses = append(clauses, validClauses...)
	args = append(args, validArgs...)
	args = append(args, limit)

	sqlStr := `SELECT ` + conversationMessageSelectCols + `
	FROM messages m
	JOIN bots b ON b.id = m.bot_id AND b.user_id = $1::uuid AND b.deleted_at IS NULL
	WHERE ` + strings.Join(clauses, " AND ") +
		fmt.Sprintf(` ORDER BY m.seq %s LIMIT $%d`, orderDir, nextIdx)
	return sqlStr, args, true
}

func (s *PostgresStore) ListAdjacentConversationMessages(ctx context.Context, req AdjacentConversationMessagesRequest) (before []Message, after []Message, err error) {
	querySide := func(isBefore bool, limit int) ([]Message, error) {
		if limit <= 0 {
			return nil, nil
		}
		sqlStr, args, ok := buildListAdjacentConversationMessagesSQL(req, isBefore, limit)
		if !ok {
			return nil, nil
		}
		rows, qErr := s.db.Query(ctx, sqlStr, args...)
		if qErr != nil {
			return nil, qErr
		}
		defer rows.Close()
		var out []Message
		for rows.Next() {
			msg, scanErr := scanConversationMessage(rows, nil, nil)
			if scanErr != nil {
				return nil, scanErr
			}
			out = append(out, msg)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if isBefore {
			for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
				out[i], out[j] = out[j], out[i]
			}
		}
		return out, nil
	}

	if req.BeforeCount > 0 {
		before, err = querySide(true, req.BeforeCount)
		if err != nil {
			return nil, nil, err
		}
	}
	if req.AfterCount > 0 {
		after, err = querySide(false, req.AfterCount)
		if err != nil {
			return nil, nil, err
		}
	}
	return before, after, nil
}

func buildListConversationSegmentSampleMessagesSQL(userID, botID string, startSeq, endSeq int64, limit int, fromHead bool, excl ConversationMessageExclusion) (string, []any, bool) {
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	if _, err := uuid.Parse(userID); err != nil {
		return "", nil, false
	}
	if _, err := uuid.Parse(botID); err != nil {
		return "", nil, false
	}
	if limit <= 0 || (endSeq > 0 && startSeq > endSeq) {
		return "", nil, false
	}

	// Security invariant: m.user_id = $1::uuid is ALWAYS the first WHERE predicate.
	clauses := []string{
		"m.user_id = $1::uuid",
		"m.bot_id = $2::uuid",
		"m.seq >= $3",
	}
	args := []any{userID, botID, startSeq}
	idx := 4
	if endSeq > 0 {
		clauses = append(clauses, fmt.Sprintf("m.seq <= $%d", idx))
		args = append(args, endSeq)
		idx++
	}
	validClauses, validArgs, nextIdx := buildValidConversationMessageClauses(idx, excl)
	clauses = append(clauses, validClauses...)
	args = append(args, validArgs...)
	args = append(args, limit)

	orderDir := "ASC"
	if !fromHead {
		orderDir = "DESC"
	}
	sqlStr := `SELECT ` + conversationMessageSelectCols + `
	FROM messages m
	JOIN bots b ON b.id = m.bot_id AND b.user_id = $1::uuid AND b.deleted_at IS NULL
	WHERE ` + strings.Join(clauses, " AND ") +
		fmt.Sprintf(` ORDER BY m.seq %s LIMIT $%d`, orderDir, nextIdx)
	return sqlStr, args, true
}

func (s *PostgresStore) ListConversationSegmentSampleMessages(ctx context.Context, userID, botID string, startSeq, endSeq int64, headLimit, tailLimit int, excl ConversationMessageExclusion) ([]Message, error) {
	if (headLimit <= 0 && tailLimit <= 0) || (endSeq > 0 && startSeq > endSeq) {
		return nil, nil
	}
	queryEnd := func(limit int, fromHead bool) ([]Message, error) {
		if limit <= 0 {
			return nil, nil
		}
		sqlStr, args, ok := buildListConversationSegmentSampleMessagesSQL(userID, botID, startSeq, endSeq, limit, fromHead, excl)
		if !ok {
			return nil, nil
		}
		rows, err := s.db.Query(ctx, sqlStr, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []Message
		for rows.Next() {
			msg, scanErr := scanConversationMessage(rows, nil, nil)
			if scanErr != nil {
				return nil, scanErr
			}
			out = append(out, msg)
		}
		return out, rows.Err()
	}

	headMsgs, err := queryEnd(headLimit, true)
	if err != nil {
		return nil, err
	}
	tailMsgs, err := queryEnd(tailLimit, false)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(headMsgs)+len(tailMsgs))
	merged := make([]Message, 0, len(headMsgs)+len(tailMsgs))
	for _, m := range headMsgs {
		if _, dup := seen[m.ID]; dup {
			continue
		}
		seen[m.ID] = struct{}{}
		merged = append(merged, m)
	}
	for _, m := range tailMsgs {
		if _, dup := seen[m.ID]; dup {
			continue
		}
		seen[m.ID] = struct{}{}
		merged = append(merged, m)
	}
	sort.Slice(merged, func(i, j int) bool {
		if merged[i].Seq != merged[j].Seq {
			return merged[i].Seq < merged[j].Seq
		}
		return merged[i].ID < merged[j].ID
	})
	return merged, nil
}
