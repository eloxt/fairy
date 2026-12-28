package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/searchtok"
	"github.com/eloxt/fairy/shared/protocol"
)

func memorySearchTokens(content string) string {
	if strings.TrimSpace(content) == "" {
		return ""
	}
	return searchtok.TokenizeDocument(content, searchtok.MemoryDocMaxRunes)
}

func memoryHasSearchSource(content string) bool {
	return content != ""
}

func memorySearchTokensSQL(content string) *string {
	if !memoryHasSearchSource(content) {
		return nil
	}
	toks := memorySearchTokens(content)
	return &toks
}

func memorySearchTokensForMemoryStore(content string) string {
	if !memoryHasSearchSource(content) {
		return ""
	}
	toks := memorySearchTokens(content)
	if toks == "" {
		return " "
	}
	return toks
}

func topicSegmentSearchTokens(summary string, keyEntities []string) string {
	raw := strings.TrimSpace(summary)
	if len(keyEntities) > 0 {
		raw = strings.TrimSpace(raw + " " + strings.Join(keyEntities, " "))
	}
	if raw == "" {
		return ""
	}
	return searchtok.TokenizeDocument(raw, searchtok.DefaultDocMaxRunes)
}

func topicSegmentHasSearchSource(summary string, keyEntities []string) bool {
	return summary != "" || len(keyEntities) > 0
}

func topicSegmentSearchTokensSQL(summary string, keyEntities []string) *string {
	if !topicSegmentHasSearchSource(summary, keyEntities) {
		return nil
	}
	toks := topicSegmentSearchTokens(summary, keyEntities)
	return &toks
}

func topicSegmentSearchTokensForMemoryStore(summary string, keyEntities []string) string {
	if !topicSegmentHasSearchSource(summary, keyEntities) {
		return ""
	}
	toks := topicSegmentSearchTokens(summary, keyEntities)
	if toks == "" {
		return " "
	}
	return toks
}

func messageSearchTokens(content string, status protocol.MessageStatus) string {
	if status == protocol.MessageStatusSuperseded || status == protocol.MessageStatusFailed {
		return ""
	}
	if strings.TrimSpace(content) == "" {
		return ""
	}
	return searchtok.TokenizeDocument(content, searchtok.DefaultDocMaxRunes)
}

func messageHasSearchSource(content string, status protocol.MessageStatus) bool {
	if status == protocol.MessageStatusSuperseded || status == protocol.MessageStatusFailed {
		return false
	}
	return content != ""
}

func messageSearchTokensSQL(content string, status protocol.MessageStatus) *string {
	if !messageHasSearchSource(content, status) {
		return nil
	}
	toks := messageSearchTokens(content, status)
	return &toks
}

func messageSearchTokensForMemoryStore(content string, status protocol.MessageStatus) string {
	if !messageHasSearchSource(content, status) {
		return ""
	}
	toks := messageSearchTokens(content, status)
	if toks == "" {
		return " "
	}
	return toks
}

// pgLexicalScanLimit expands the SQL scan limit when queryTokens triggers MinCoverageGuard (>= 4 tokens)
// so rows filtered out for insufficient token coverage do not starve genuine multi-token matches.
func pgLexicalScanLimit(targetLimit int, queryTokens []string) int {
	if targetLimit <= 0 {
		targetLimit = 20
	}
	if searchtok.MinCoverageHits(len(queryTokens)) <= 1 {
		return targetLimit
	}
	expanded := targetLimit * 4
	if expanded < 200 {
		expanded = 200
	}
	if expanded > 500 {
		expanded = 500
	}
	return expanded
}

// pgRowMeetsMinCoverage enforces MinCoverageGuard symmetrically with MemoryStore for PostgreSQL
// OR to_tsquery recall on long queries (>= 4 query tokens), while preserving exact substring matches.
func pgRowMeetsMinCoverage(rawQuery string, queryTokens []string, docText string, docMaxRunes int) bool {
	if searchtok.MinCoverageHits(len(queryTokens)) <= 1 {
		return true
	}
	rawTrim := strings.TrimSpace(rawQuery)
	if rawTrim != "" && strings.Contains(strings.ToLower(docText), strings.ToLower(rawTrim)) {
		return true
	}
	docTokens := searchtok.TokenizeDocument(docText, docMaxRunes)
	if docTokens == "" {
		return false
	}
	freq := searchtok.BuildTokenFreq(docTokens)
	matched := make([]string, 0, len(queryTokens))
	for _, tok := range queryTokens {
		if freq[tok] > 0 {
			matched = append(matched, tok)
		}
	}
	return searchtok.MeetsMinCoverage(queryTokens, matched)
}

func normalizeSearchTiers(tiers []protocol.MemoryTier) []string {
	if len(tiers) == 0 {
		return []string{string(protocol.MemoryTierCold)}
	}
	out := make([]string, 0, len(tiers))
	seen := make(map[string]struct{}, len(tiers))
	for _, t := range tiers {
		s := strings.TrimSpace(string(t))
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	if len(out) == 0 {
		return []string{string(protocol.MemoryTierCold)}
	}
	return out
}

func buildMemorySearchBaseClauses(opts MemorySearchOptions, now time.Time) ([]string, []any, int, bool) {
	// Security invariant: user_id is ALWAYS the first WHERE predicate.
	clauses := []string{"user_id = $1::uuid"}
	args := []any{strings.TrimSpace(opts.UserID)}
	idx := 2

	tiers := normalizeSearchTiers(opts.Tiers)
	clauses = append(clauses, fmt.Sprintf("tier = ANY($%d::text[])", idx))
	args = append(args, tiers)
	idx++

	if opts.IncludeHistory {
		clauses = append(clauses, "status IN ('active', 'superseded')")
	} else {
		clauses = append(clauses, "status = 'active'")
		clauses = append(clauses, "valid_until IS NULL")
		clauses = append(clauses, fmt.Sprintf("(expires_at IS NULL OR expires_at > $%d)", idx))
		args = append(args, now.UTC())
		idx++
	}

	switch opts.Scope {
	case protocol.MemoryScopeGlobal:
		clauses = append(clauses, "bot_id IS NULL")
	case protocol.MemoryScopeBot:
		if opts.BotID == nil || strings.TrimSpace(*opts.BotID) == "" {
			return nil, nil, 0, false
		}
		clauses = append(clauses, fmt.Sprintf("bot_id = $%d::uuid", idx))
		args = append(args, strings.TrimSpace(*opts.BotID))
		idx++
	default:
		if opts.BotID != nil && strings.TrimSpace(*opts.BotID) != "" {
			clauses = append(clauses, fmt.Sprintf("(bot_id IS NULL OR bot_id = $%d::uuid)", idx))
			args = append(args, strings.TrimSpace(*opts.BotID))
			idx++
		}
	}

	return clauses, args, idx, true
}

func (s *PostgresStore) SearchMemoriesHybridV28(ctx context.Context, opts MemorySearchOptions) ([]ScoredMemory, error) {
	if _, err := uuid.Parse(strings.TrimSpace(opts.UserID)); err != nil {
		return nil, nil
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	topK := opts.TopK
	if topK <= 0 {
		topK = 15
	}
	candLimit := candidateLimitForTopK(topK)

	baseClauses, baseArgs, nextIdx, ok := buildMemorySearchBaseClauses(opts, now)
	if !ok {
		return nil, nil
	}

	rrf := make(map[string]ScoredMemory)

	// Branch 1: pgvector cosine recall (skipped cleanly when QueryVec is nil/empty).
	if vecLit := FormatVectorLiteral(opts.QueryVec); vecLit != nil {
		vecClauses := append([]string(nil), baseClauses...)
		vecArgs := append([]any(nil), baseArgs...)
		vecParam := nextIdx
		limitParam := nextIdx + 1
		vecClauses = append(vecClauses,
			"embedding IS NOT NULL",
			fmt.Sprintf("(embedding <=> $%d::vector) < 0.8", vecParam),
		)
		vecArgs = append(vecArgs, *vecLit, candLimit)

		q := `SELECT ` + memorySelectCols + ` FROM memories WHERE ` + strings.Join(vecClauses, " AND ") +
			fmt.Sprintf(` ORDER BY embedding <=> $%d::vector ASC LIMIT $%d`, vecParam, limitParam)
		rows, err := s.db.Query(ctx, q, vecArgs...)
		if err != nil {
			return nil, err
		}
		rank := 0
		for rows.Next() {
			mem, scanErr := scanMemory(rows)
			if scanErr != nil {
				rows.Close()
				return nil, scanErr
			}
			rank++
			cur := rrf[mem.ID]
			cur.Memory = mem
			cur.Score += 1.0 / (rrfConstant + float64(rank))
			rrf[mem.ID] = cur
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	// Branch 2: Zero-extension pure-Go tokenized search_tsv GIN + unbackfilled fallback.
	if rawQ := strings.TrimSpace(opts.Query); rawQ != "" {
		qTokens := searchtok.TokenizeQuery(rawQ)
		tsq := searchtok.BuildPostgresORQuery(rawQ)
		scanLimit := pgLexicalScanLimit(candLimit, qTokens)
		lexClauses := append([]string(nil), baseClauses...)
		lexArgs := append([]any(nil), baseArgs...)
		rawParam := nextIdx
		tsqParam := nextIdx + 1
		limitParam := nextIdx + 2
		lexClauses = append(lexClauses, fmt.Sprintf(`(
			(search_tsv IS NOT NULL AND $%d <> '' AND search_tsv @@ to_tsquery('simple', NULLIF($%d, '')))
			OR ((search_tsv IS NULL OR $%d = '') AND (
				to_tsvector('simple', content) @@ plainto_tsquery('simple', $%d)
				OR content ILIKE '%%' || $%d || '%%'
				OR content %% $%d
			))
		)`, tsqParam, tsqParam, tsqParam, rawParam, rawParam, rawParam))
		lexArgs = append(lexArgs, rawQ, tsq, scanLimit)

		q := `SELECT ` + memorySelectCols + ` FROM memories WHERE ` + strings.Join(lexClauses, " AND ") +
			fmt.Sprintf(` ORDER BY CASE
				WHEN search_tsv IS NOT NULL AND $%d <> '' THEN ts_rank_cd(search_tsv, to_tsquery('simple', NULLIF($%d, '')), 32)
				ELSE GREATEST(ts_rank(to_tsvector('simple', content), plainto_tsquery('simple', $%d)), similarity(content, $%d))
			END DESC, updated_at DESC LIMIT $%d`, tsqParam, tsqParam, rawParam, rawParam, limitParam)
		rows, err := s.db.Query(ctx, q, lexArgs...)
		if err != nil {
			return nil, err
		}
		rank := 0
		for rows.Next() {
			mem, scanErr := scanMemory(rows)
			if scanErr != nil {
				rows.Close()
				return nil, scanErr
			}
			if !pgRowMeetsMinCoverage(rawQ, qTokens, mem.Content, searchtok.MemoryDocMaxRunes) {
				continue
			}
			rank++
			cur := rrf[mem.ID]
			cur.Memory = mem
			cur.Score += 1.0 / (rrfConstant + float64(rank))
			rrf[mem.ID] = cur
			if rank >= candLimit {
				break
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	out := make([]ScoredMemory, 0, len(rrf))
	for _, item := range rrf {
		item.Score = ComputeCognitiveMemoryScore(item.Score, item.Memory, now, opts.IncludeHistory)
		out = append(out, item)
	}
	SortScoredMemories(out)
	if len(out) > topK {
		out = out[:topK]
	}
	return out, nil
}

func (s *PostgresStore) ListMemoryVersionChainsByFactGroups(ctx context.Context, userID string, factGroupIDs []string, maxPerGroup int) (map[string][]Memory, error) {
	out := make(map[string][]Memory)
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return out, nil
	}
	if maxPerGroup <= 0 {
		maxPerGroup = 5
	}
	validGroups := make([]string, 0, len(factGroupIDs))
	seen := make(map[string]struct{}, len(factGroupIDs))
	for _, gid := range factGroupIDs {
		gid = strings.TrimSpace(gid)
		if gid == "" {
			continue
		}
		if _, err := uuid.Parse(gid); err != nil {
			continue
		}
		if _, dup := seen[gid]; dup {
			continue
		}
		seen[gid] = struct{}{}
		validGroups = append(validGroups, gid)
	}
	if len(validGroups) == 0 {
		return out, nil
	}

	// D3 fault-tolerant timeline query: group strictly by fact_group_id and order by
	// (valid_from ASC, created_at ASC, id ASC) without traversing superseded_by pointers,
	// so deleting any intermediate or older superseded node never causes dangling errors.
	rows, err := s.db.Query(ctx, `
		SELECT `+memorySelectCols+`
		FROM memories
		WHERE user_id = $1::uuid
		  AND fact_group_id = ANY($2::uuid[])
		  AND status IN ('active', 'superseded')
		ORDER BY fact_group_id ASC, valid_from ASC, created_at ASC, id ASC`,
		strings.TrimSpace(userID), validGroups,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		mem, scanErr := scanMemory(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out[mem.FactGroupID] = append(out[mem.FactGroupID], mem)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for gid, chain := range out {
		if len(chain) > maxPerGroup {
			out[gid] = chain[len(chain)-maxPerGroup:]
		}
	}
	return out, nil
}

// TouchMemoryAccess increments ACT-R access_count and updates last_accessed_at.
// INVARIANT: MUST NEVER modify updated_at or version.
func (s *PostgresStore) TouchMemoryAccess(ctx context.Context, userID string, memoryIDs []string, accessedAt time.Time) error {
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return nil
	}
	validIDs := make([]string, 0, len(memoryIDs))
	seen := make(map[string]struct{}, len(memoryIDs))
	for _, id := range memoryIDs {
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
		return nil
	}
	if accessedAt.IsZero() {
		accessedAt = time.Now().UTC()
	} else {
		accessedAt = accessedAt.UTC()
	}
	_, err := s.db.Exec(ctx, `
		UPDATE memories
		SET access_count = access_count + 1,
		    last_accessed_at = $3
		WHERE user_id = $1::uuid
		  AND id = ANY($2::uuid[])
		  AND status IN ('active', 'superseded')`,
		strings.TrimSpace(userID), validIDs, accessedAt,
	)
	return err
}

func (s *PostgresStore) UpdateTopicSegmentProceduralSnapshot(ctx context.Context, userID, segmentID, snapshot string) error {
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return ErrNotFound
	}
	if _, err := uuid.Parse(strings.TrimSpace(segmentID)); err != nil {
		return ErrNotFound
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE topic_segments
		SET procedural_snapshot = $3,
		    updated_at = now()
		WHERE user_id = $1::uuid AND id = $2::uuid`,
		strings.TrimSpace(userID), strings.TrimSpace(segmentID), snapshot,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) SupersedeMemoryTx(ctx context.Context, in SupersedeMemoryInput) (SupersedeMemoryResult, error) {
	userID := strings.TrimSpace(in.UserID)
	targetID := strings.TrimSpace(in.TargetMemoryID)
	if _, err := uuid.Parse(userID); err != nil {
		return SupersedeMemoryResult{}, ErrNotFound
	}
	if _, err := uuid.Parse(targetID); err != nil {
		return SupersedeMemoryResult{}, ErrNotFound
	}
	effectiveAt := in.EffectiveAt
	if effectiveAt.IsZero() {
		effectiveAt = time.Now().UTC()
	} else {
		effectiveAt = effectiveAt.UTC()
	}

	var res SupersedeMemoryResult
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		pgTx := tx.(*PostgresStore)
		oldMem, err := pgTx.GetMemoryByID(ctx, userID, targetID)
		if err != nil {
			return err
		}
		if oldMem.Status != protocol.MemoryStatusActive || oldMem.ValidUntil != nil {
			return ErrConflict
		}
		if in.ExpectedVersion > 0 && oldMem.Version != in.ExpectedVersion {
			return ErrConflict
		}

		res.OldBefore = oldMem

		newMem := in.NewMemory
		if strings.TrimSpace(newMem.ID) == "" {
			newMem.ID = uuid.NewString()
		}
		newMem.UserID = userID
		if newMem.BotID == nil && oldMem.BotID != nil {
			b := *oldMem.BotID
			newMem.BotID = &b
		}
		if newMem.Tier == "" {
			newMem.Tier = oldMem.Tier
		}
		newMem.Status = protocol.MemoryStatusActive
		newMem.IsPinned = oldMem.IsPinned || newMem.IsPinned
		if !newMem.MemoryKind.IsValid() {
			if oldMem.MemoryKind.IsValid() {
				newMem.MemoryKind = oldMem.MemoryKind
			} else {
				newMem.MemoryKind = NormalizeMemoryKind("", newMem.ExpiresAt)
			}
		}
		newMem.ValidFrom = effectiveAt
		newMem.ValidUntil = nil
		newMem.SupersededBy = nil
		factGroupID := oldMem.FactGroupID
		if factGroupID == "" {
			factGroupID = oldMem.ID
		}
		newMem.FactGroupID = factGroupID
		if newMem.SearchTokens == "" {
			newMem.SearchTokens = memorySearchTokens(newMem.Content)
		}

		// Create new active version first so the FK memories(superseded_by) -> memories(id) is satisfied.
		createdNew, err := pgTx.CreateMemory(ctx, newMem)
		if err != nil {
			return err
		}

		oldUpdate := oldMem
		oldUpdate.Status = protocol.MemoryStatusSuperseded
		oldUpdate.Tier = protocol.MemoryTierCold
		oldUpdate.IsPinned = false
		oldUpdate.ArchivedReason = MemoryArchivedReasonSuperseded
		vu := effectiveAt
		oldUpdate.ValidUntil = &vu
		newIDCopy := createdNew.ID
		oldUpdate.SupersededBy = &newIDCopy

		var updatedOld Memory
		if in.ExpectedVersion > 0 {
			updatedOld, err = pgTx.UpdateMemoryOptimistic(ctx, oldUpdate, in.ExpectedVersion)
		} else {
			updatedOld, err = pgTx.UpdateMemoryOptimistic(ctx, oldUpdate, oldMem.Version)
		}
		if err != nil {
			return err
		}

		res.OldAfter = updatedOld
		res.NewMemory = createdNew
		return nil
	})
	if err != nil {
		return SupersedeMemoryResult{}, err
	}
	return res, nil
}

// SoftDeleteMemoryVersion implements D3-safe per-version deletion:
//  1. Marks the target version status='deleted', is_pinned=false, valid_until=COALESCE(valid_until, now).
//  2. Clears any incoming superseded_by pointer pointing to this version (zero dangling pointers).
//  3. NEVER resurrects any earlier superseded version in the same fact_group_id.
func (s *PostgresStore) SoftDeleteMemoryVersion(ctx context.Context, userID, memoryID string, now time.Time) (Memory, error) {
	userID = strings.TrimSpace(userID)
	memoryID = strings.TrimSpace(memoryID)
	if _, err := uuid.Parse(userID); err != nil {
		return Memory{}, ErrNotFound
	}
	if _, err := uuid.Parse(memoryID); err != nil {
		return Memory{}, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	var deleted Memory
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		pgTx := tx.(*PostgresStore)
		updated, err := scanMemory(pgTx.db.QueryRow(ctx, `
			UPDATE memories
			SET status = 'deleted',
			    is_pinned = false,
			    valid_until = COALESCE(valid_until, $3),
			    version = version + 1,
			    updated_at = $3
			WHERE user_id = $1::uuid AND id = $2::uuid
			RETURNING `+memorySelectCols,
			userID, memoryID, now,
		))
		if err != nil {
			return err
		}
		if _, err := pgTx.db.Exec(ctx, `
			UPDATE memories
			SET superseded_by = NULL
			WHERE user_id = $1::uuid AND superseded_by = $2::uuid`,
			userID, memoryID,
		); err != nil {
			return err
		}
		deleted = updated
		return nil
	})
	if err != nil {
		return Memory{}, err
	}
	return deleted, nil
}

// BackfillMemorySearchTokensBatch populates search_tsv for up to limit unbackfilled memories
// WITHOUT modifying updated_at or version.
func (s *PostgresStore) BackfillMemorySearchTokensBatch(ctx context.Context, limit int, tokenize func(string) string) (int, error) {
	if limit <= 0 {
		limit = 200
	}
	if tokenize == nil {
		tokenize = func(text string) string {
			return searchtok.TokenizeDocument(text, searchtok.MemoryDocMaxRunes)
		}
	}
	rows, err := s.db.Query(ctx, `
		SELECT id::text, content
		FROM memories
		WHERE search_tsv IS NULL AND content <> ''
		ORDER BY created_at DESC, id
		LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	var ids, tokens []string
	for rows.Next() {
		var id, content string
		if scanErr := rows.Scan(&id, &content); scanErr != nil {
			rows.Close()
			return 0, scanErr
		}
		ids = append(ids, id)
		tokens = append(tokens, tokenize(content))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE memories AS m
		SET search_tsv = to_tsvector('simple', batch.tokens)
		FROM (
			SELECT unnest($1::uuid[]) AS id, unnest($2::text[]) AS tokens
		) AS batch
		WHERE m.id = batch.id
		  AND m.search_tsv IS NULL`,
		ids, tokens,
	)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// BackfillTopicSegmentSearchTokensBatch populates search_tsv for up to limit unbackfilled topic_segments
// WITHOUT modifying updated_at.
func (s *PostgresStore) BackfillTopicSegmentSearchTokensBatch(ctx context.Context, limit int, tokenize func(string) string) (int, error) {
	if limit <= 0 {
		limit = 200
	}
	if tokenize == nil {
		tokenize = func(text string) string {
			return searchtok.TokenizeDocument(text, searchtok.DefaultDocMaxRunes)
		}
	}
	rows, err := s.db.Query(ctx, `
		SELECT id::text, summary, key_entities
		FROM topic_segments
		WHERE search_tsv IS NULL AND (summary <> '' OR COALESCE(cardinality(key_entities), 0) > 0)
		ORDER BY created_at DESC, id
		LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	var ids, tokens []string
	for rows.Next() {
		var id, summary string
		var entities []string
		if scanErr := rows.Scan(&id, &summary, &entities); scanErr != nil {
			rows.Close()
			return 0, scanErr
		}
		raw := strings.TrimSpace(summary)
		if len(entities) > 0 {
			raw = strings.TrimSpace(raw + " " + strings.Join(entities, " "))
		}
		ids = append(ids, id)
		tokens = append(tokens, tokenize(raw))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE topic_segments AS ts
		SET search_tsv = to_tsvector('simple', batch.tokens)
		FROM (
			SELECT unnest($1::uuid[]) AS id, unnest($2::text[]) AS tokens
		) AS batch
		WHERE ts.id = batch.id
		  AND ts.search_tsv IS NULL`,
		ids, tokens,
	)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// BackfillMessageSearchTokensBatch populates search_tsv for up to limit unbackfilled messages
// WITHOUT modifying updated_at.
func (s *PostgresStore) BackfillMessageSearchTokensBatch(ctx context.Context, limit int, tokenize func(string) string) (int, error) {
	if limit <= 0 {
		limit = 200
	}
	if tokenize == nil {
		tokenize = func(text string) string {
			return searchtok.TokenizeDocument(text, searchtok.DefaultDocMaxRunes)
		}
	}
	rows, err := s.db.Query(ctx, `
		SELECT id::text, content
		FROM messages
		WHERE search_tsv IS NULL AND content <> '' AND status NOT IN ('superseded', 'failed')
		ORDER BY created_at DESC, id
		LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	var ids, tokens []string
	for rows.Next() {
		var id, content string
		if scanErr := rows.Scan(&id, &content); scanErr != nil {
			rows.Close()
			return 0, scanErr
		}
		ids = append(ids, id)
		tokens = append(tokens, tokenize(content))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE messages AS m
		SET search_tsv = to_tsvector('simple', batch.tokens)
		FROM (
			SELECT unnest($1::uuid[]) AS id, unnest($2::text[]) AS tokens
		) AS batch
		WHERE m.id = batch.id
		  AND m.search_tsv IS NULL`,
		ids, tokens,
	)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}
