package store

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/searchtok"
	"github.com/eloxt/fairy/shared/protocol"
)

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneMemory(mem Memory) Memory {
	cp := mem
	cp.BotID = cloneStringPtr(mem.BotID)
	cp.SourceMessageID = cloneStringPtr(mem.SourceMessageID)
	cp.ExpiresAt = cloneTimePtr(mem.ExpiresAt)
	cp.MergedIntoID = cloneStringPtr(mem.MergedIntoID)
	cp.SleepRunID = cloneStringPtr(mem.SleepRunID)
	cp.LastAccessedAt = cloneTimePtr(mem.LastAccessedAt)
	cp.ValidUntil = cloneTimePtr(mem.ValidUntil)
	cp.SupersededBy = cloneStringPtr(mem.SupersededBy)
	if len(mem.Embedding) > 0 {
		cp.Embedding = append([]float32(nil), mem.Embedding...)
	}
	return cp
}

func (m *MemoryStore) SearchMemoriesHybridV28(_ context.Context, opts MemorySearchOptions) ([]ScoredMemory, error) {
	unlock := m.lock()
	defer unlock()

	userID := strings.TrimSpace(opts.UserID)
	if userID == "" {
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

	tierSet := make(map[protocol.MemoryTier]struct{})
	for _, t := range normalizeSearchTiers(opts.Tiers) {
		tierSet[protocol.MemoryTier(t)] = struct{}{}
	}

	rawQ := strings.TrimSpace(opts.Query)
	qTokens := searchtok.TokenizeQuery(rawQ)

	cands := make([]Memory, 0)
	docs := make([]map[string]float64, 0)
	docFreqByID := make(map[string]map[string]float64)

	for _, mem := range m.state.memories {
		// Security invariant: strict user_id isolation first.
		if mem.UserID != userID {
			continue
		}
		if _, ok := tierSet[mem.Tier]; !ok {
			continue
		}
		if opts.IncludeHistory {
			if mem.Status != protocol.MemoryStatusActive && mem.Status != protocol.MemoryStatusSuperseded {
				continue
			}
		} else {
			if mem.Status != protocol.MemoryStatusActive || mem.ValidUntil != nil {
				continue
			}
			if mem.ExpiresAt != nil && !mem.ExpiresAt.After(now) {
				continue
			}
		}

		switch opts.Scope {
		case protocol.MemoryScopeGlobal:
			if mem.BotID != nil {
				continue
			}
		case protocol.MemoryScopeBot:
			if opts.BotID == nil || strings.TrimSpace(*opts.BotID) == "" {
				return nil, nil
			}
			if mem.BotID == nil || *mem.BotID != strings.TrimSpace(*opts.BotID) {
				continue
			}
		default:
			if opts.BotID != nil && strings.TrimSpace(*opts.BotID) != "" {
				if mem.BotID != nil && *mem.BotID != strings.TrimSpace(*opts.BotID) {
					continue
				}
			}
		}

		cands = append(cands, mem)
		if strings.TrimSpace(mem.SearchTokens) != "" {
			if freq := searchtok.BuildTokenFreq(mem.SearchTokens); len(freq) > 0 {
				docFreqByID[mem.ID] = freq
				docs = append(docs, freq)
			}
		}
	}

	idf := searchtok.BuildIDF(docs)

	type ranked struct {
		mem   Memory
		score float64
	}
	var vecRank, lexRank []ranked

	for _, mem := range cands {
		if len(opts.QueryVec) > 0 && len(mem.Embedding) > 0 {
			if sim := CosineSimilarity(opts.QueryVec, mem.Embedding); sim > 0.2 {
				vecRank = append(vecRank, ranked{mem: mem, score: sim})
			}
		}
		if rawQ != "" {
			var ls float64
			if freq, ok := docFreqByID[mem.ID]; ok && len(qTokens) > 0 {
				ls = searchtok.ScoreLexicalMemoryStore(qTokens, freq, idf)
			} else if mem.SearchTokens == "" || len(qTokens) == 0 {
				// Zero-gap fallback for unbackfilled rows or punctuation-only queries.
				ls = lexicalScore(mem.Content, rawQ)
			}
			if ls > 0 {
				lexRank = append(lexRank, ranked{mem: mem, score: ls})
			}
		}
	}

	sort.Slice(vecRank, func(i, j int) bool {
		if vecRank[i].score != vecRank[j].score {
			return vecRank[i].score > vecRank[j].score
		}
		return vecRank[i].mem.ID < vecRank[j].mem.ID
	})
	sort.Slice(lexRank, func(i, j int) bool {
		if lexRank[i].score != lexRank[j].score {
			return lexRank[i].score > lexRank[j].score
		}
		if !lexRank[i].mem.UpdatedAt.Equal(lexRank[j].mem.UpdatedAt) {
			return lexRank[i].mem.UpdatedAt.After(lexRank[j].mem.UpdatedAt)
		}
		return lexRank[i].mem.ID < lexRank[j].mem.ID
	})

	if len(vecRank) > candLimit {
		vecRank = vecRank[:candLimit]
	}
	if len(lexRank) > candLimit {
		lexRank = lexRank[:candLimit]
	}

	rrf := make(map[string]ScoredMemory)
	for idx, it := range vecRank {
		cur := rrf[it.mem.ID]
		cur.Memory = cloneMemory(it.mem)
		cur.Score += 1.0 / (rrfConstant + float64(idx+1))
		rrf[it.mem.ID] = cur
	}
	for idx, it := range lexRank {
		cur := rrf[it.mem.ID]
		cur.Memory = cloneMemory(it.mem)
		cur.Score += 1.0 / (rrfConstant + float64(idx+1))
		rrf[it.mem.ID] = cur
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

func (m *MemoryStore) ListMemoryVersionChainsByFactGroups(_ context.Context, userID string, factGroupIDs []string, maxPerGroup int) (map[string][]Memory, error) {
	unlock := m.lock()
	defer unlock()

	out := make(map[string][]Memory)
	userID = strings.TrimSpace(userID)
	if userID == "" || len(factGroupIDs) == 0 {
		return out, nil
	}
	if maxPerGroup <= 0 {
		maxPerGroup = 5
	}
	want := make(map[string]struct{}, len(factGroupIDs))
	for _, gid := range factGroupIDs {
		gid = strings.TrimSpace(gid)
		if gid != "" {
			want[gid] = struct{}{}
		}
	}
	if len(want) == 0 {
		return out, nil
	}

	for _, mem := range m.state.memories {
		if mem.UserID != userID {
			continue
		}
		if mem.Status != protocol.MemoryStatusActive && mem.Status != protocol.MemoryStatusSuperseded {
			continue
		}
		gid := mem.FactGroupID
		if gid == "" {
			gid = mem.ID
		}
		if _, ok := want[gid]; !ok {
			continue
		}
		cp := cloneMemory(mem)
		cp.FactGroupID = gid
		out[gid] = append(out[gid], cp)
	}

	for gid, chain := range out {
		sort.Slice(chain, func(i, j int) bool {
			if !chain[i].ValidFrom.Equal(chain[j].ValidFrom) {
				return chain[i].ValidFrom.Before(chain[j].ValidFrom)
			}
			if !chain[i].CreatedAt.Equal(chain[j].CreatedAt) {
				return chain[i].CreatedAt.Before(chain[j].CreatedAt)
			}
			return chain[i].ID < chain[j].ID
		})
		if len(chain) > maxPerGroup {
			chain = chain[len(chain)-maxPerGroup:]
		}
		out[gid] = chain
	}
	return out, nil
}

// TouchMemoryAccess increments access_count and updates last_accessed_at strictly
// WITHOUT modifying updated_at or version.
func (m *MemoryStore) TouchMemoryAccess(_ context.Context, userID string, memoryIDs []string, accessedAt time.Time) error {
	unlock := m.lock()
	defer unlock()

	userID = strings.TrimSpace(userID)
	if userID == "" || len(memoryIDs) == 0 {
		return nil
	}
	if accessedAt.IsZero() {
		accessedAt = time.Now().UTC()
	} else {
		accessedAt = accessedAt.UTC()
	}

	seen := make(map[string]struct{}, len(memoryIDs))
	for _, id := range memoryIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		mem, ok := m.state.memories[id]
		if !ok || mem.UserID != userID {
			continue
		}
		if mem.Status != protocol.MemoryStatusActive && mem.Status != protocol.MemoryStatusSuperseded {
			continue
		}
		mem.AccessCount++
		t := accessedAt
		mem.LastAccessedAt = &t
		// INVARIANT: Do NOT modify mem.UpdatedAt or mem.Version.
		m.state.memories[id] = mem
	}
	return nil
}

func (m *MemoryStore) UpdateTopicSegmentProceduralSnapshot(_ context.Context, userID, segmentID, snapshot string) error {
	unlock := m.lock()
	defer unlock()

	seg, ok := m.state.topicSegments[strings.TrimSpace(segmentID)]
	if !ok || seg.UserID != strings.TrimSpace(userID) {
		return ErrNotFound
	}
	seg.ProceduralSnapshot = snapshot
	seg.UpdatedAt = time.Now().UTC()
	m.state.topicSegments[seg.ID] = cloneTopicSegment(seg)
	return nil
}

func (m *MemoryStore) SupersedeMemoryTx(ctx context.Context, in SupersedeMemoryInput) (SupersedeMemoryResult, error) {
	userID := strings.TrimSpace(in.UserID)
	targetID := strings.TrimSpace(in.TargetMemoryID)
	if userID == "" || targetID == "" {
		return SupersedeMemoryResult{}, ErrNotFound
	}
	effectiveAt := in.EffectiveAt
	if effectiveAt.IsZero() {
		effectiveAt = time.Now().UTC()
	} else {
		effectiveAt = effectiveAt.UTC()
	}

	var res SupersedeMemoryResult
	err := m.InTx(ctx, func(ctx context.Context, tx Store) error {
		oldMem, err := tx.GetMemoryByID(ctx, userID, targetID)
		if err != nil {
			return err
		}
		if oldMem.Status != protocol.MemoryStatusActive || oldMem.ValidUntil != nil {
			return ErrConflict
		}
		if in.ExpectedVersion > 0 && oldMem.Version != in.ExpectedVersion {
			return ErrConflict
		}

		res.OldBefore = cloneMemory(oldMem)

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
			newMem.SearchTokens = memorySearchTokensForMemoryStore(newMem.Content)
		}

		createdNew, err := tx.CreateMemory(ctx, newMem)
		if err != nil {
			return err
		}

		oldUpdate := cloneMemory(oldMem)
		oldUpdate.Status = protocol.MemoryStatusSuperseded
		oldUpdate.Tier = protocol.MemoryTierCold
		oldUpdate.IsPinned = false
		oldUpdate.ArchivedReason = MemoryArchivedReasonSuperseded
		vu := effectiveAt
		oldUpdate.ValidUntil = &vu
		newIDCopy := createdNew.ID
		oldUpdate.SupersededBy = &newIDCopy

		expectedVer := oldMem.Version
		if in.ExpectedVersion > 0 {
			expectedVer = in.ExpectedVersion
		}
		updatedOld, err := tx.UpdateMemoryOptimistic(ctx, oldUpdate, expectedVer)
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

// SoftDeleteMemoryVersion implements D3-safe per-version soft deletion:
//   - marks target deleted (setting valid_until if nil),
//   - clears any incoming superseded_by pointer pointing to target,
//   - NEVER resurrects any earlier superseded version.
func (m *MemoryStore) SoftDeleteMemoryVersion(_ context.Context, userID, memoryID string, now time.Time) (Memory, error) {
	unlock := m.lock()
	defer unlock()

	userID = strings.TrimSpace(userID)
	memoryID = strings.TrimSpace(memoryID)
	mem, ok := m.state.memories[memoryID]
	if !ok || mem.UserID != userID {
		return Memory{}, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	mem.Status = protocol.MemoryStatusDeleted
	mem.IsPinned = false
	if mem.ValidUntil == nil {
		vu := now
		mem.ValidUntil = &vu
	}
	mem.Version++
	mem.UpdatedAt = now
	m.state.memories[memoryID] = cloneMemory(mem)

	// Clear any incoming superseded_by pointer without resurrecting or altering status/valid_until.
	for id, other := range m.state.memories {
		if other.UserID == userID && other.SupersededBy != nil && *other.SupersededBy == memoryID {
			other.SupersededBy = nil
			m.state.memories[id] = other
		}
	}

	return cloneMemory(mem), nil
}

func (m *MemoryStore) BackfillMemorySearchTokensBatch(_ context.Context, limit int, tokenize func(string) string) (int, error) {
	unlock := m.lock()
	defer unlock()

	if limit <= 0 {
		limit = 200
	}
	if tokenize == nil {
		tokenize = func(text string) string {
			return searchtok.TokenizeDocument(text, searchtok.MemoryDocMaxRunes)
		}
	}
	var pending []Memory
	for _, mem := range m.state.memories {
		if mem.SearchTokens == "" && mem.Content != "" {
			pending = append(pending, mem)
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		if !pending[i].CreatedAt.Equal(pending[j].CreatedAt) {
			return pending[i].CreatedAt.After(pending[j].CreatedAt)
		}
		return pending[i].ID < pending[j].ID
	})
	if len(pending) > limit {
		pending = pending[:limit]
	}
	for _, mem := range pending {
		toks := tokenize(mem.Content)
		if toks == "" {
			// Sentinel non-empty whitespace mirrors PG empty non-NULL tsvector so backfill converges.
			toks = " "
		}
		cur := m.state.memories[mem.ID]
		cur.SearchTokens = toks
		// INVARIANT: Do NOT modify UpdatedAt or Version.
		m.state.memories[mem.ID] = cur
	}
	return len(pending), nil
}

func (m *MemoryStore) BackfillTopicSegmentSearchTokensBatch(_ context.Context, limit int, tokenize func(string) string) (int, error) {
	unlock := m.lock()
	defer unlock()

	if limit <= 0 {
		limit = 200
	}
	if tokenize == nil {
		tokenize = func(text string) string {
			return searchtok.TokenizeDocument(text, searchtok.DefaultDocMaxRunes)
		}
	}
	var pending []TopicSegment
	for _, seg := range m.state.topicSegments {
		if seg.SearchTokens == "" && (seg.Summary != "" || len(seg.KeyEntities) > 0) {
			pending = append(pending, seg)
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		if !pending[i].CreatedAt.Equal(pending[j].CreatedAt) {
			return pending[i].CreatedAt.After(pending[j].CreatedAt)
		}
		return pending[i].ID < pending[j].ID
	})
	if len(pending) > limit {
		pending = pending[:limit]
	}
	for _, seg := range pending {
		raw := strings.TrimSpace(seg.Summary)
		if len(seg.KeyEntities) > 0 {
			raw = strings.TrimSpace(raw + " " + strings.Join(seg.KeyEntities, " "))
		}
		toks := tokenize(raw)
		if toks == "" {
			toks = " "
		}
		cur := m.state.topicSegments[seg.ID]
		cur.SearchTokens = toks
		// INVARIANT: Do NOT modify UpdatedAt.
		m.state.topicSegments[seg.ID] = cur
	}
	return len(pending), nil
}

func (m *MemoryStore) BackfillMessageSearchTokensBatch(_ context.Context, limit int, tokenize func(string) string) (int, error) {
	unlock := m.lock()
	defer unlock()

	if limit <= 0 {
		limit = 200
	}
	if tokenize == nil {
		tokenize = func(text string) string {
			return searchtok.TokenizeDocument(text, searchtok.DefaultDocMaxRunes)
		}
	}
	var pending []Message
	for _, msg := range m.state.messages {
		if msg.SearchTokens == "" && msg.Content != "" && msg.Status != protocol.MessageStatusSuperseded && msg.Status != protocol.MessageStatusFailed {
			pending = append(pending, msg)
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		if !pending[i].CreatedAt.Equal(pending[j].CreatedAt) {
			return pending[i].CreatedAt.After(pending[j].CreatedAt)
		}
		return pending[i].ID < pending[j].ID
	})
	if len(pending) > limit {
		pending = pending[:limit]
	}
	for _, msg := range pending {
		toks := tokenize(msg.Content)
		if toks == "" {
			toks = " "
		}
		cur := m.state.messages[msg.ID]
		cur.SearchTokens = toks
		// INVARIANT: Do NOT modify UpdatedAt.
		m.state.messages[msg.ID] = cur
	}
	return len(pending), nil
}
