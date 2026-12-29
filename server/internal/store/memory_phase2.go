package store

import (
	"context"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/searchtok"
	"github.com/eloxt/fairy/shared/protocol"
)

func (m *MemoryStore) UpdateBotActiveRun(_ context.Context, userID, botID string, activeRunID *string) error {
	unlock := m.lock()
	defer unlock()
	b, ok := m.state.bots[botID]
	if !ok || b.UserID != userID || b.DeletedAt != nil {
		return ErrNotFound
	}
	b.ActiveRunID = activeRunID
	b.UpdatedAt = time.Now().UTC()
	m.state.bots[botID] = b
	return nil
}

func (m *MemoryStore) GetBotByActiveRunID(_ context.Context, runID string) (Bot, error) {
	unlock := m.lock()
	defer unlock()
	for _, b := range m.state.bots {
		if b.DeletedAt == nil && b.ActiveRunID != nil && *b.ActiveRunID == runID {
			return b, nil
		}
	}
	return Bot{}, ErrNotFound
}

func (m *MemoryStore) UpdateBotLastMessage(_ context.Context, userID, botID string, seq int64, at *time.Time, preview string) error {
	unlock := m.lock()
	defer unlock()
	b, ok := m.state.bots[botID]
	if !ok || b.UserID != userID || b.DeletedAt != nil {
		return ErrNotFound
	}
	if seq >= b.LastMessageSeq {
		b.LastMessageSeq = seq
		b.LastMessageAt = at
		b.LastMessagePreview = preview
	}
	b.UpdatedAt = time.Now().UTC()
	m.state.bots[botID] = b
	return nil
}

func (m *MemoryStore) UpdateBotExtractCursor(_ context.Context, userID, botID string, lastExtractedSeq int64) error {
	unlock := m.lock()
	defer unlock()
	b, ok := m.state.bots[botID]
	if !ok || b.UserID != userID || b.DeletedAt != nil {
		return ErrNotFound
	}
	if lastExtractedSeq > b.LastExtractedSeq {
		b.LastExtractedSeq = lastExtractedSeq
	}
	b.UpdatedAt = time.Now().UTC()
	m.state.bots[botID] = b
	return nil
}

func (m *MemoryStore) CreateMessage(_ context.Context, msg Message) (Message, error) {
	unlock := m.lock()
	defer unlock()
	if msg.ClientMsgID != nil && *msg.ClientMsgID != "" {
		for _, existing := range m.state.messages {
			if existing.BotID == msg.BotID && existing.UserID == msg.UserID && existing.ClientMsgID != nil && *existing.ClientMsgID == *msg.ClientMsgID {
				return existing, nil
			}
		}
	}
	now := time.Now().UTC()
	if msg.ID == "" {
		msg.ID = uuid.NewString()
	}
	if msg.Seq <= 0 {
		m.state.botNextSeq[msg.BotID]++
		msg.Seq = m.state.botNextSeq[msg.BotID]
	} else if msg.Seq > m.state.botNextSeq[msg.BotID] {
		m.state.botNextSeq[msg.BotID] = msg.Seq
	}
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = now
	}
	if msg.UpdatedAt.IsZero() {
		msg.UpdatedAt = now
	}
	if msg.Role == protocol.MessageRoleSystemEvent {
		msg.SearchTokens = ""
	} else if msg.SearchTokens == "" {
		if msg.Role == protocol.MessageRoleSystemEvent {
		msg.SearchTokens = ""
	} else {
		msg.SearchTokens = messageSearchTokensForMemoryStore(msg.Content, msg.Status)
	}
	}
	if msg.SystemEvent != nil {
		cp := *msg.SystemEvent
		msg.SystemEvent = &cp
	}
	if msg.BubbleIndex < 0 {
		msg.BubbleIndex = 0
	}
	if msg.RunID != nil {
		r := *msg.RunID
		msg.RunID = &r
	}
	m.state.messages[msg.ID] = msg
	return msg, nil
}

func (m *MemoryStore) GetMessageByClientID(_ context.Context, userID, botID, clientMsgID string) (Message, error) {
	unlock := m.lock()
	defer unlock()
	for _, msg := range m.state.messages {
		if msg.UserID == userID && msg.BotID == botID && msg.ClientMsgID != nil && *msg.ClientMsgID == clientMsgID {
			return msg, nil
		}
	}
	return Message{}, ErrNotFound
}

func (m *MemoryStore) GetMessageByID(_ context.Context, userID, botID, msgID string) (Message, error) {
	unlock := m.lock()
	defer unlock()
	msg, ok := m.state.messages[msgID]
	if !ok || msg.UserID != userID || msg.BotID != botID {
		return Message{}, ErrNotFound
	}
	return msg, nil
}

func (m *MemoryStore) GetMessageByIDForUser(_ context.Context, userID, msgID string) (Message, error) {
	unlock := m.lock()
	defer unlock()
	msg, ok := m.state.messages[msgID]
	if !ok || msg.UserID != userID {
		return Message{}, ErrNotFound
	}
	return msg, nil
}

func (m *MemoryStore) UpdateMessage(_ context.Context, msg Message) (Message, error) {
	unlock := m.lock()
	defer unlock()
	existing, ok := m.state.messages[msg.ID]
	if !ok || existing.UserID != msg.UserID || existing.BotID != msg.BotID {
		return Message{}, ErrNotFound
	}
	if msg.Role == protocol.MessageRoleSystemEvent {
		msg.SearchTokens = ""
	} else {
		msg.SearchTokens = messageSearchTokensForMemoryStore(msg.Content, msg.Status)
	}
	msg.UpdatedAt = time.Now().UTC()
	if msg.BubbleIndex < 0 {
		msg.BubbleIndex = 0
	}
	if msg.RunID != nil {
		r := *msg.RunID
		msg.RunID = &r
	}
	m.state.messages[msg.ID] = msg
	return msg, nil
}

func (m *MemoryStore) DeleteMessage(_ context.Context, userID, botID, msgID string) error {
	unlock := m.lock()
	defer unlock()
	existing, ok := m.state.messages[msgID]
	if !ok || existing.UserID != userID || existing.BotID != botID {
		return ErrNotFound
	}
	delete(m.state.messages, msgID)
	delete(m.state.messageTurnContexts, msgID)
	for id, step := range m.state.messageToolSteps {
		if step.AssistantMessageID == msgID {
			delete(m.state.messageToolSteps, id)
		}
	}
	// Align with PostgresStore CreateMessage (`COALESCE(MAX(seq), 0) + 1`) so deleting
	// a silent-run placeholder never leaves a permanent seq gap that inflates unread_count.
	var maxSeq int64
	for _, msg := range m.state.messages {
		if msg.BotID == botID && msg.Seq > maxSeq {
			maxSeq = msg.Seq
		}
	}
	m.state.botNextSeq[botID] = maxSeq
	return nil
}

func (m *MemoryStore) GetLatestMessage(_ context.Context, userID, botID string) (Message, error) {
	unlock := m.lock()
	defer unlock()
	var latest *Message
	for _, msg := range m.state.messages {
		if msg.UserID != userID || msg.BotID != botID {
			continue
		}
		if msg.Status == protocol.MessageStatusSuperseded || msg.Role == protocol.MessageRoleSystemEvent {
			continue
		}
		if latest == nil || msg.Seq > latest.Seq {
			cp := msg
			latest = &cp
		}
	}
	if latest == nil {
		return Message{}, ErrNotFound
	}
	return *latest, nil
}

func (m *MemoryStore) ListMessages(_ context.Context, filter MessageListFilter) ([]Message, bool, bool, error) {
	unlock := m.lock()
	defer unlock()

	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	excluded := make(map[protocol.MessageStatus]struct{}, len(filter.ExcludeStatuses))
	for _, st := range filter.ExcludeStatuses {
		excluded[st] = struct{}{}
	}
	excludedRoles := make(map[protocol.MessageRole]struct{}, len(filter.ExcludeRoles))
	for _, r := range filter.ExcludeRoles {
		excludedRoles[r] = struct{}{}
	}

	all := make([]Message, 0)
	for _, msg := range m.state.messages {
		if msg.UserID != filter.UserID || msg.BotID != filter.BotID {
			continue
		}
		if _, skip := excluded[msg.Status]; skip {
			continue
		}
		if _, skip := excludedRoles[msg.Role]; skip {
			continue
		}
		all = append(all, msg)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })

	if filter.AroundSeq != nil {
		target := *filter.AroundSeq
		half := limit / 2
		var before, after []Message
		for _, msg := range all {
			if msg.Seq <= target {
				before = append(before, msg)
			} else {
				after = append(after, msg)
			}
		}
		hasMoreBefore := len(before) > half+1
		if hasMoreBefore {
			before = before[len(before)-(half+1):]
		}
		remain := limit - len(before)
		if remain < 0 {
			remain = 0
		}
		hasMoreAfter := len(after) > remain
		if hasMoreAfter {
			after = after[:remain]
		}
		out := append(before, after...)
		return out, hasMoreBefore, hasMoreAfter, nil
	}

	if filter.AfterSeq != nil {
		after := make([]Message, 0)
		for _, msg := range all {
			if msg.Seq > *filter.AfterSeq {
				after = append(after, msg)
			}
		}
		hasMoreAfter := len(after) > limit
		if hasMoreAfter {
			after = after[:limit]
		}
		hasMoreBefore := len(all) > 0 && len(after) > 0 && all[0].Seq < after[0].Seq
		return after, hasMoreBefore, hasMoreAfter, nil
	}

	if filter.BeforeSeq != nil {
		before := make([]Message, 0)
		for _, msg := range all {
			if msg.Seq < *filter.BeforeSeq {
				before = append(before, msg)
			}
		}
		hasMoreBefore := len(before) > limit
		if hasMoreBefore {
			before = before[len(before)-limit:]
		}
		hasMoreAfter := len(all) > 0 && len(before) > 0 && all[len(all)-1].Seq > before[len(before)-1].Seq
		return before, hasMoreBefore, hasMoreAfter, nil
	}

	// Default: latest `limit` messages in ascending seq order.
	hasMoreBefore := len(all) > limit
	if hasMoreBefore {
		all = all[len(all)-limit:]
	}
	return all, hasMoreBefore, false, nil
}

func (m *MemoryStore) ListMessagesBySeqRange(_ context.Context, userID, botID string, startSeq, endSeq int64) ([]Message, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]Message, 0)
	for _, msg := range m.state.messages {
		if msg.UserID != userID || msg.BotID != botID {
			continue
		}
		if msg.Role == protocol.MessageRoleSystemEvent {
			continue
		}
		if msg.Status == protocol.MessageStatusSuperseded || msg.Status == protocol.MessageStatusFailed {
			continue
		}
		if msg.Seq >= startSeq && (endSeq <= 0 || msg.Seq <= endSeq) {
			out = append(out, msg)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, nil
}

func (m *MemoryStore) ListRecentMessagesInSegment(_ context.Context, userID, botID, segmentID string, limit int) ([]Message, error) {
	unlock := m.lock()
	defer unlock()
	if limit <= 0 {
		limit = 24
	}
	out := make([]Message, 0)
	for _, msg := range m.state.messages {
		if msg.UserID != userID || msg.BotID != botID {
			continue
		}
		if msg.Role == protocol.MessageRoleSystemEvent {
			continue
		}
		if msg.Status == protocol.MessageStatusSuperseded || msg.Status == protocol.MessageStatusFailed {
			continue
		}
		if segmentID != "" && (msg.TopicSegmentID == nil || *msg.TopicSegmentID != segmentID) {
			continue
		}
		out = append(out, msg)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func (m *MemoryStore) SearchMessages(_ context.Context, userID string, botID *string, query string, limit int) ([]MessageSearchHit, error) {
	unlock := m.lock()
	defer unlock()
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	qTokens := searchtok.TokenizeQuery(q)
	type cand struct {
		msg     Message
		botName string
		docFreq map[string]float64
	}
	cands := make([]cand, 0)
	docs := make([]map[string]float64, 0)
	for _, msg := range m.state.messages {
		if msg.UserID != userID {
			continue
		}
		if botID != nil && *botID != "" && msg.BotID != *botID {
			continue
		}
		if msg.Role == protocol.MessageRoleSystemEvent {
			continue
		}
		if msg.Status == protocol.MessageStatusSuperseded || msg.Status == protocol.MessageStatusFailed {
			continue
		}
		botName := ""
		if b, ok := m.state.bots[msg.BotID]; ok {
			if b.DeletedAt != nil {
				continue
			}
			botName = b.Name
		}
		var freq map[string]float64
		if strings.TrimSpace(msg.SearchTokens) != "" {
			freq = searchtok.BuildTokenFreq(msg.SearchTokens)
			if len(freq) > 0 {
				docs = append(docs, freq)
			}
		}
		cands = append(cands, cand{msg: msg, botName: botName, docFreq: freq})
	}
	idf := searchtok.BuildIDF(docs)

	hits := make([]MessageSearchHit, 0)
	for _, c := range cands {
		var score float64
		if len(c.docFreq) > 0 && len(qTokens) > 0 {
			score = searchtok.ScoreLexicalMemoryStore(qTokens, c.docFreq, idf)
		} else {
			score = lexicalScore(c.msg.Content, q)
		}
		if score <= 0 {
			continue
		}
		hits = append(hits, MessageSearchHit{
			Message: c.msg,
			BotName: c.botName,
			Score:   score,
		})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Message.CreatedAt.After(hits[j].Message.CreatedAt)
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func (m *MemoryStore) CreateTopicSegment(_ context.Context, seg TopicSegment) (TopicSegment, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	if seg.ID == "" {
		seg.ID = uuid.NewString()
	}
	if seg.Status == "" {
		seg.Status = TopicSegmentOpen
	}
	if seg.CompactionState == "" {
		seg.CompactionState = CompactionStateNormal
	}
	if seg.Status == TopicSegmentClosed && seg.EndedAt == nil {
		t := now
		seg.EndedAt = &t
	}
	seg.RoutingMeta = normalizeRoutingMetaJSON(seg.RoutingMeta)
	if seg.CreatedAt.IsZero() {
		seg.CreatedAt = now
	}
	if seg.SearchTokens == "" {
		seg.SearchTokens = topicSegmentSearchTokensForMemoryStore(seg.Summary, seg.KeyEntities)
	}
	if seg.SystemPromptVersion < 0 {
		seg.SystemPromptVersion = 0
	}
	if seg.PendingCompactedThroughSeq < 0 {
		seg.PendingCompactedThroughSeq = 0
	}
	seg.UpdatedAt = now
	m.state.topicSegments[seg.ID] = cloneTopicSegment(seg)
	return cloneTopicSegment(seg), nil
}

func (m *MemoryStore) GetOpenTopicSegment(_ context.Context, userID, botID string) (*TopicSegment, error) {
	unlock := m.lock()
	defer unlock()
	var latest *TopicSegment
	for _, seg := range m.state.topicSegments {
		if seg.UserID == userID && seg.BotID == botID && seg.Status == TopicSegmentOpen {
			if latest == nil || seg.StartSeq > latest.StartSeq || (seg.StartSeq == latest.StartSeq && seg.CreatedAt.After(latest.CreatedAt)) {
				cp := cloneTopicSegment(seg)
				latest = &cp
			}
		}
	}
	return latest, nil
}

func (m *MemoryStore) GetTopicSegmentByID(_ context.Context, userID, segmentID string) (TopicSegment, error) {
	unlock := m.lock()
	defer unlock()
	seg, ok := m.state.topicSegments[segmentID]
	if !ok || seg.UserID != userID {
		return TopicSegment{}, ErrNotFound
	}
	return cloneTopicSegment(seg), nil
}

func (m *MemoryStore) UpdateTopicSegment(_ context.Context, seg TopicSegment) (TopicSegment, error) {
	unlock := m.lock()
	defer unlock()
	existing, ok := m.state.topicSegments[seg.ID]
	if !ok || existing.UserID != seg.UserID {
		return TopicSegment{}, ErrNotFound
	}
	now := time.Now().UTC()
	if seg.CompactionState == "" {
		seg.CompactionState = CompactionStateNormal
	}
	// Protect closed segments from being resurrected by stale open-segment snapshots.
	if existing.Status == TopicSegmentClosed && seg.Status == TopicSegmentOpen {
		seg.Status = TopicSegmentClosed
		seg.EndedAt = existing.EndedAt
	} else if seg.EndedAt == nil {
		if seg.Status == TopicSegmentClosed {
			if existing.EndedAt != nil {
				t := *existing.EndedAt
				seg.EndedAt = &t
			} else {
				t := now
				seg.EndedAt = &t
			}
		} else {
			seg.EndedAt = existing.EndedAt
		}
	}
	// Monotonic last_user_interaction_at: never regress to nil or an older timestamp.
	if seg.LastUserInteractionAt == nil || (existing.LastUserInteractionAt != nil && !seg.LastUserInteractionAt.After(*existing.LastUserInteractionAt)) {
		seg.LastUserInteractionAt = existing.LastUserInteractionAt
	}
	// Atomic watermark-guarded preheat triplet: never tear summary/seq/at on stale snapshot writes.
	shouldUpdatePreheat := seg.PreheatedSummary != "" &&
		(seg.PreheatedThroughSeq > existing.PreheatedThroughSeq ||
			(existing.PreheatedSummary == "" && seg.PreheatedThroughSeq >= existing.PreheatedThroughSeq))
	if shouldUpdatePreheat {
		if seg.PreheatedAt == nil {
			seg.PreheatedAt = existing.PreheatedAt
		}
	} else {
		seg.PreheatedSummary = existing.PreheatedSummary
		seg.PreheatedThroughSeq = existing.PreheatedThroughSeq
		seg.PreheatedAt = existing.PreheatedAt
	}
	if seg.CarryoverSummary == "" {
		seg.CarryoverSummary = existing.CarryoverSummary
	}
	normalizedMeta := normalizeRoutingMetaJSON(seg.RoutingMeta)
	if string(normalizedMeta) == "{}" && len(existing.RoutingMeta) > 0 {
		seg.RoutingMeta = existing.RoutingMeta
	} else {
		seg.RoutingMeta = normalizedMeta
	}
	if seg.Status == TopicSegmentClosed {
		seg.PendingCompactionSummary = ""
		seg.PendingCompactedThroughSeq = 0
		seg.PendingCompactionCreatedAt = nil
	} else {
		// Protect asynchronously written pending_compaction_* from stale open-segment snapshot writes
		// (e.g. routine end_seq advancement in Assembler.Assemble).
		seg.PendingCompactionSummary = existing.PendingCompactionSummary
		seg.PendingCompactedThroughSeq = existing.PendingCompactedThroughSeq
		seg.PendingCompactionCreatedAt = existing.PendingCompactionCreatedAt
	}
	if seg.SystemPromptVersion <= 0 && seg.SystemPromptSnapshot == "" {
		seg.SystemPromptVersion = existing.SystemPromptVersion
		seg.SystemPromptSnapshot = existing.SystemPromptSnapshot
		seg.SystemPromptHash = existing.SystemPromptHash
	}
	seg.SearchTokens = topicSegmentSearchTokensForMemoryStore(seg.Summary, seg.KeyEntities)
	seg.UpdatedAt = now
	m.state.topicSegments[seg.ID] = cloneTopicSegment(seg)
	return cloneTopicSegment(seg), nil
}

func (m *MemoryStore) ListClosedTopicSegments(_ context.Context, userID, botID string, limit int) ([]TopicSegment, error) {
	unlock := m.lock()
	defer unlock()
	if limit <= 0 {
		limit = 10
	}
	out := make([]TopicSegment, 0)
	for _, seg := range m.state.topicSegments {
		if seg.UserID == userID && seg.BotID == botID && seg.Status == TopicSegmentClosed {
			out = append(out, cloneTopicSegment(seg))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].EndSeq > out[j].EndSeq })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) SearchTopicSegmentsHybrid(_ context.Context, userID, botID, query string, queryVec []float32, topK int) ([]ScoredTopicSegment, error) {
	unlock := m.lock()
	defer unlock()
	if topK <= 0 {
		topK = 15
	}
	candLimit := candidateLimitForTopK(topK)
	type item struct {
		seg   TopicSegment
		score float64
	}
	q := strings.TrimSpace(query)
	qTokens := searchtok.TokenizeQuery(q)

	var cands []TopicSegment
	var docs []map[string]float64
	docFreqByID := make(map[string]map[string]float64)
	for _, seg := range m.state.topicSegments {
		if seg.UserID != userID || seg.BotID != botID || seg.Status != TopicSegmentClosed || (strings.TrimSpace(seg.Summary) == "" && len(seg.KeyEntities) == 0) {
			continue
		}
		cands = append(cands, seg)
		if strings.TrimSpace(seg.SearchTokens) != "" {
			if freq := searchtok.BuildTokenFreq(seg.SearchTokens); len(freq) > 0 {
				docFreqByID[seg.ID] = freq
				docs = append(docs, freq)
			}
		}
	}
	idf := searchtok.BuildIDF(docs)

	var vecRank, lexRank []item
	for _, seg := range cands {
		if len(queryVec) > 0 && len(seg.Embedding) > 0 {
			if sim := CosineSimilarity(queryVec, seg.Embedding); sim > 0.2 {
				vecRank = append(vecRank, item{seg: seg, score: sim})
			}
		}
		if q != "" {
			var ls float64
			if freq, ok := docFreqByID[seg.ID]; ok && len(qTokens) > 0 {
				ls = searchtok.ScoreLexicalMemoryStore(qTokens, freq, idf)
			} else {
				ls = lexicalScore(seg.Summary+" "+strings.Join(seg.KeyEntities, " "), q)
			}
			if ls > 0 {
				lexRank = append(lexRank, item{seg: seg, score: ls})
			}
		}
	}
	sort.Slice(vecRank, func(i, j int) bool { return vecRank[i].score > vecRank[j].score })
	sort.Slice(lexRank, func(i, j int) bool { return lexRank[i].score > lexRank[j].score })
	if len(vecRank) > candLimit {
		vecRank = vecRank[:candLimit]
	}
	if len(lexRank) > candLimit {
		lexRank = lexRank[:candLimit]
	}

	rrf := make(map[string]ScoredTopicSegment)
	for idx, it := range vecRank {
		cur := rrf[it.seg.ID]
		cur.Segment = cloneTopicSegment(it.seg)
		cur.Score += 1.0 / (rrfConstant + float64(idx+1))
		rrf[it.seg.ID] = cur
	}
	for idx, it := range lexRank {
		cur := rrf[it.seg.ID]
		cur.Segment = cloneTopicSegment(it.seg)
		cur.Score += 1.0 / (rrfConstant + float64(idx+1))
		rrf[it.seg.ID] = cur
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

func (m *MemoryStore) AcquireMemoryScopeLock(_ context.Context, _ string, _ *string) error {
	// MemoryStore.InTx already serializes transactions with m.mu.
	return nil
}

func (m *MemoryStore) CreateMemory(_ context.Context, mem Memory) (Memory, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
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
	if mem.CreatedAt.IsZero() {
		mem.CreatedAt = now
	}
	if mem.UpdatedAt.IsZero() {
		mem.UpdatedAt = now
	}
	if mem.ValidFrom.IsZero() {
		mem.ValidFrom = mem.CreatedAt
	} else {
		mem.ValidFrom = mem.ValidFrom.UTC()
	}
	if strings.TrimSpace(mem.FactGroupID) == "" {
		mem.FactGroupID = mem.ID
	}
	if mem.SearchTokens == "" {
		mem.SearchTokens = memorySearchTokensForMemoryStore(mem.Content)
	}
	stored := cloneMemory(mem)
	m.state.memories[mem.ID] = stored
	return cloneMemory(stored), nil
}

func (m *MemoryStore) GetMemoryByID(_ context.Context, userID, memoryID string) (Memory, error) {
	unlock := m.lock()
	defer unlock()
	mem, ok := m.state.memories[memoryID]
	if !ok || mem.UserID != userID {
		return Memory{}, ErrNotFound
	}
	return cloneMemory(mem), nil
}

func (m *MemoryStore) ListMemories(_ context.Context, filter MemoryFilter) ([]Memory, error) {
	unlock := m.lock()
	defer unlock()
	now := filter.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	statusSet := make(map[protocol.MemoryStatus]struct{}, len(filter.Statuses))
	for _, st := range filter.Statuses {
		statusSet[st] = struct{}{}
	}
	includeKindSet := make(map[MemoryKind]struct{}, len(filter.MemoryKinds))
	for _, k := range filter.MemoryKinds {
		includeKindSet[k] = struct{}{}
	}
	excludeKindSet := make(map[MemoryKind]struct{}, len(filter.ExcludeKinds))
	for _, k := range filter.ExcludeKinds {
		excludeKindSet[k] = struct{}{}
	}
	out := make([]Memory, 0)
	for _, mem := range m.state.memories {
		if mem.UserID != filter.UserID {
			continue
		}
		switch filter.Scope {
		case protocol.MemoryScopeGlobal:
			if mem.BotID != nil {
				continue
			}
		case protocol.MemoryScopeBot:
			if filter.BotID == nil || mem.BotID == nil || *mem.BotID != *filter.BotID {
				continue
			}
		case protocol.MemoryScopeAll, "":
			if filter.BotID != nil {
				if mem.BotID != nil && *mem.BotID != *filter.BotID {
					continue
				}
			}
		}
		if filter.Tier != nil && mem.Tier != *filter.Tier {
			continue
		}
		if len(statusSet) > 0 {
			if _, ok := statusSet[mem.Status]; !ok {
				continue
			}
		}
		kind := NormalizeMemoryKind(mem.MemoryKind, mem.ExpiresAt)
		if len(includeKindSet) > 0 {
			if _, ok := includeKindSet[kind]; !ok {
				continue
			}
		}
		if len(excludeKindSet) > 0 {
			if _, excluded := excludeKindSet[kind]; excluded {
				continue
			}
		}
		if !filter.IncludeHistory {
			if filter.IncludeExpired {
				if mem.ValidUntil != nil && mem.Status != protocol.MemoryStatusExpired {
					continue
				}
			} else if mem.ValidUntil != nil {
				continue
			}
		}
		if !filter.IncludeExpired && mem.ExpiresAt != nil && !mem.ExpiresAt.After(now) {
			continue
		}
		out = append(out, cloneMemory(mem))
	}
	// Deterministic order for Prompt Caching stability: created_at ASC, id ASC.
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) UpdateMemoryOptimistic(_ context.Context, mem Memory, expectedVersion int) (Memory, error) {
	unlock := m.lock()
	defer unlock()
	existing, ok := m.state.memories[mem.ID]
	if !ok || existing.UserID != mem.UserID {
		return Memory{}, ErrNotFound
	}
	if existing.Version != expectedVersion {
		return cloneMemory(existing), ErrConflict
	}
	mem.MemoryKind = NormalizeMemoryKind(mem.MemoryKind, mem.ExpiresAt)
	mem.AccessCount = existing.AccessCount
	mem.LastAccessedAt = existing.LastAccessedAt
	if mem.ValidFrom.IsZero() {
		mem.ValidFrom = existing.ValidFrom
	}
	if strings.TrimSpace(mem.FactGroupID) == "" {
		mem.FactGroupID = existing.FactGroupID
	}
	if len(mem.Embedding) == 0 && len(existing.Embedding) > 0 {
		mem.Embedding = existing.Embedding
	}
	mem.SearchTokens = memorySearchTokensForMemoryStore(mem.Content)
	mem.Version = existing.Version + 1
	mem.UpdatedAt = time.Now().UTC()
	stored := cloneMemory(mem)
	m.state.memories[mem.ID] = stored
	return cloneMemory(stored), nil
}

func (m *MemoryStore) UpdateMemoryForce(_ context.Context, mem Memory) (Memory, error) {
	unlock := m.lock()
	defer unlock()
	existing, ok := m.state.memories[mem.ID]
	if !ok || existing.UserID != mem.UserID {
		return Memory{}, ErrNotFound
	}
	mem.MemoryKind = NormalizeMemoryKind(mem.MemoryKind, mem.ExpiresAt)
	mem.AccessCount = existing.AccessCount
	mem.LastAccessedAt = existing.LastAccessedAt
	if mem.ValidFrom.IsZero() {
		mem.ValidFrom = existing.ValidFrom
	}
	if strings.TrimSpace(mem.FactGroupID) == "" {
		mem.FactGroupID = existing.FactGroupID
	}
	if len(mem.Embedding) == 0 && len(existing.Embedding) > 0 {
		mem.Embedding = existing.Embedding
	}
	mem.SearchTokens = memorySearchTokensForMemoryStore(mem.Content)
	if mem.Version <= existing.Version {
		mem.Version = existing.Version + 1
	}
	mem.UpdatedAt = time.Now().UTC()
	stored := cloneMemory(mem)
	m.state.memories[mem.ID] = stored
	return cloneMemory(stored), nil
}

func (m *MemoryStore) SearchColdMemoriesHybrid(ctx context.Context, userID string, botID *string, query string, queryVec []float32, now time.Time, topK int) ([]ScoredMemory, error) {
	scope := protocol.MemoryScopeGlobal
	if botID != nil && *botID != "" {
		scope = protocol.MemoryScopeAll
	}
	return m.SearchMemoriesHybridV28(ctx, MemorySearchOptions{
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

func (m *MemoryStore) SweepExpiredMemories(_ context.Context, now time.Time) (int64, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var count int64
	for id, mem := range m.state.memories {
		if mem.Status == protocol.MemoryStatusActive && !mem.IsPinned && mem.ExpiresAt != nil && !mem.ExpiresAt.After(now) {
			mem.Status = protocol.MemoryStatusExpired
			mem.Version++
			mem.UpdatedAt = now
			m.state.memories[id] = mem
			count++
		}
	}
	return count, nil
}

func (m *MemoryStore) CreateMemoryRevision(_ context.Context, rev MemoryRevision) (MemoryRevision, error) {
	unlock := m.lock()
	defer unlock()
	if rev.ID == "" {
		rev.ID = uuid.NewString()
	}
	if rev.CreatedAt.IsZero() {
		rev.CreatedAt = time.Now().UTC()
	}
	m.state.memoryRevisions[rev.ID] = rev
	return rev, nil
}

func (m *MemoryStore) GetMemoryRevisionByID(_ context.Context, userID, revisionID string) (MemoryRevision, error) {
	unlock := m.lock()
	defer unlock()
	rev, ok := m.state.memoryRevisions[revisionID]
	if !ok || rev.UserID != userID {
		return MemoryRevision{}, ErrNotFound
	}
	return rev, nil
}

func (m *MemoryStore) ListMemoryRevisions(_ context.Context, userID string, botID *string, limit int) ([]MemoryRevision, error) {
	unlock := m.lock()
	defer unlock()
	if limit <= 0 {
		limit = 50
	}
	out := make([]MemoryRevision, 0)
	for _, rev := range m.state.memoryRevisions {
		if rev.UserID != userID {
			continue
		}
		if botID != nil {
			if *botID == "" {
				if rev.BotID != nil {
					continue
				}
			} else if rev.BotID == nil || *rev.BotID != *botID {
				continue
			}
		}
		out = append(out, rev)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) ListMemoryRevisionsByTriggerMessage(_ context.Context, userID, triggerMessageID string) ([]MemoryRevision, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]MemoryRevision, 0)
	for _, rev := range m.state.memoryRevisions {
		if rev.UserID == userID && rev.TriggerMessageID != nil && *rev.TriggerMessageID == triggerMessageID {
			out = append(out, rev)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryStore) MarkRevisionReverted(_ context.Context, userID, revisionID, revertedByRevisionID string) error {
	unlock := m.lock()
	defer unlock()
	rev, ok := m.state.memoryRevisions[revisionID]
	if !ok || rev.UserID != userID {
		return ErrNotFound
	}
	rev.RevertedByRevisionID = &revertedByRevisionID
	m.state.memoryRevisions[revisionID] = rev
	return nil
}

func (m *MemoryStore) CreateBlocklistItem(_ context.Context, item MemoryBlocklistItem) (MemoryBlocklistItem, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	if item.ID == "" {
		item.ID = uuid.NewString()
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	item.UpdatedAt = now
	m.state.blocklist[item.ID] = item
	return item, nil
}

func (m *MemoryStore) GetBlocklistItemByID(_ context.Context, userID, itemID string) (MemoryBlocklistItem, error) {
	unlock := m.lock()
	defer unlock()
	item, ok := m.state.blocklist[itemID]
	if !ok || item.UserID != userID {
		return MemoryBlocklistItem{}, ErrNotFound
	}
	return item, nil
}

func (m *MemoryStore) ListBlocklistItems(_ context.Context, userID string, botID *string, activeOnly bool) ([]MemoryBlocklistItem, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]MemoryBlocklistItem, 0)
	for _, item := range m.state.blocklist {
		if item.UserID != userID {
			continue
		}
		if activeOnly && !item.IsActive {
			continue
		}
		if botID != nil {
			if *botID == "" {
				if item.BotID != nil {
					continue
				}
			} else if item.BotID != nil && *item.BotID != *botID {
				continue
			}
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryStore) ListBlocklistItemsStrict(_ context.Context, userID string, botID *string, activeOnly bool) ([]MemoryBlocklistItem, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]MemoryBlocklistItem, 0)
	for _, item := range m.state.blocklist {
		if item.UserID != userID {
			continue
		}
		if activeOnly && !item.IsActive {
			continue
		}
		if botID == nil || *botID == "" {
			if item.BotID != nil {
				continue
			}
		} else {
			if item.BotID == nil || *item.BotID != *botID {
				continue
			}
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryStore) SetBlocklistItemActive(_ context.Context, userID, itemID string, active bool) (MemoryBlocklistItem, error) {
	unlock := m.lock()
	defer unlock()
	item, ok := m.state.blocklist[itemID]
	if !ok || item.UserID != userID {
		return MemoryBlocklistItem{}, ErrNotFound
	}
	item.IsActive = active
	item.UpdatedAt = time.Now().UTC()
	m.state.blocklist[itemID] = item
	return item, nil
}

func (m *MemoryStore) GetLatestSyncSeq(_ context.Context, userID string) (int64, error) {
	unlock := m.lock()
	defer unlock()
	var latest int64
	for _, evt := range m.state.syncEvents {
		if evt.UserID == userID && evt.ChangeSeq > latest {
			latest = evt.ChangeSeq
		}
	}
	return latest, nil
}

func (m *MemoryStore) GetOldestSyncSeq(_ context.Context, userID string) (int64, error) {
	unlock := m.lock()
	defer unlock()
	var oldest int64
	for _, evt := range m.state.syncEvents {
		if evt.UserID == userID {
			if oldest == 0 || evt.ChangeSeq < oldest {
				oldest = evt.ChangeSeq
			}
		}
	}
	return oldest, nil
}

func (m *MemoryStore) ListSyncEvents(_ context.Context, userID string, sinceSeq int64, limit int) ([]SyncEvent, bool, error) {
	unlock := m.lock()
	defer unlock()
	if limit <= 0 {
		limit = 200
	}
	out := make([]SyncEvent, 0)
	for _, evt := range m.state.syncEvents {
		if evt.UserID == userID && evt.ChangeSeq > sinceSeq {
			out = append(out, evt)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ChangeSeq < out[j].ChangeSeq })
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	return out, hasMore, nil
}

func (m *MemoryStore) EnqueueJob(_ context.Context, job BGJob) (BGJob, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	if job.RunAfter.IsZero() {
		job.RunAfter = now
	} else {
		job.RunAfter = job.RunAfter.UTC()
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
	// Dedupe / debounce active jobs sharing dedupe_key.
	for id, existing := range m.state.jobs {
		if existing.DedupeKey == job.DedupeKey && (existing.Status == JobStatusPending || existing.Status == JobStatusRunning) {
			if existing.Status == JobStatusPending {
				existing.Payload = job.Payload
				existing.RunAfter = job.RunAfter
				m.state.jobs[id] = existing
			}
			return existing, nil
		}
	}
	if job.ID == "" {
		job.ID = uuid.NewString()
	}
	job.Status = JobStatusPending
	job.CreatedAt = now
	m.state.jobs[job.ID] = job
	return job, nil
}

func (m *MemoryStore) ClaimNextJob(_ context.Context, now time.Time) (*BGJob, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var chosen *BGJob
	for _, job := range m.state.jobs {
		if job.Status != JobStatusPending || job.RunAfter.After(now) {
			continue
		}
		if chosen == nil || job.RunAfter.Before(chosen.RunAfter) {
			cp := job
			chosen = &cp
		}
	}
	if chosen == nil {
		return nil, nil
	}
	chosen.Status = JobStatusRunning
	chosen.Attempts++
	locked := now
	chosen.LockedAt = &locked
	m.state.jobs[chosen.ID] = *chosen
	return chosen, nil
}

func (m *MemoryStore) CompleteJob(_ context.Context, jobID string) error {
	unlock := m.lock()
	defer unlock()
	job, ok := m.state.jobs[jobID]
	if !ok {
		return ErrNotFound
	}
	job.Status = JobStatusDone
	m.state.jobs[jobID] = job
	return nil
}

func (m *MemoryStore) FailJob(_ context.Context, jobID string, errMsg string, retryAfter *time.Time) error {
	unlock := m.lock()
	defer unlock()
	job, ok := m.state.jobs[jobID]
	if !ok {
		return ErrNotFound
	}
	job.LastError = errMsg
	if retryAfter != nil && job.Attempts < job.MaxAttempts {
		job.Status = JobStatusPending
		job.RunAfter = retryAfter.UTC()
		job.LockedAt = nil
	} else {
		job.Status = JobStatusFailed
	}
	m.state.jobs[jobID] = job
	return nil
}

func (m *MemoryStore) ListJobs(_ context.Context, statusFilter BGJobStatus) ([]BGJob, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]BGJob, 0, len(m.state.jobs))
	for _, job := range m.state.jobs {
		if statusFilter != "" && job.Status != statusFilter {
			continue
		}
		out = append(out, job)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func lexicalScore(text, query string) float64 {
	t := strings.ToLower(strings.TrimSpace(text))
	q := strings.ToLower(strings.TrimSpace(query))
	if t == "" || q == "" {
		return 0
	}
	if strings.Contains(t, q) {
		return 1.0
	}
	qTokens := tokenizeSearch(q)
	if len(qTokens) == 0 {
		return 0
	}
	matched := 0
	for _, tok := range qTokens {
		if strings.Contains(t, tok) {
			matched++
		}
	}
	if matched == 0 {
		return 0
	}
	return float64(matched) / float64(len(qTokens))
}

func tokenizeSearch(s string) []string {
	var tokens []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			tokens = append(tokens, string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range strings.ToLower(s) {
		if r >= 0x4E00 && r <= 0x9FFF {
			flush()
			tokens = append(tokens, string(r))
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	return tokens
}
