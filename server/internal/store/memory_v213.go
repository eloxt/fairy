package store

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/searchtok"
	"github.com/eloxt/fairy/shared/protocol"
)

// isValidConversationMessage mirrors buildValidConversationMessageClauses symmetrically for MemoryStore,
// including V2.11 carrier-shell exclusion (`!msg.IsCarrier`) and scheduled-turn run_id exclusion.
func isValidConversationMessage(msg Message, bots map[string]Bot, userID string, excl ConversationMessageExclusion) (string, bool) {
	if msg.UserID != userID {
		return "", false
	}
	b, exists := bots[msg.BotID]
	if !exists || b.UserID != userID || b.DeletedAt != nil {
		return "", false
	}
	if msg.IsCarrier || msg.Role == protocol.MessageRoleSystemEvent {
		return "", false
	}
	if msg.Status == protocol.MessageStatusSuperseded ||
		msg.Status == protocol.MessageStatusFailed ||
		msg.Status == protocol.MessageStatusStreaming {
		return "", false
	}
	if strings.TrimSpace(msg.Content) == "" {
		return "", false
	}
	for _, exclID := range excl.ExcludeMessageIDs {
		if strings.TrimSpace(exclID) != "" && msg.ID == strings.TrimSpace(exclID) {
			return "", false
		}
	}
	if parentID := strings.TrimSpace(excl.ExcludeParentUserMessageID); parentID != "" {
		if msg.ParentUserMessageID != nil && *msg.ParentUserMessageID == parentID {
			return "", false
		}
	}
	if runID := strings.TrimSpace(excl.ExcludeRunID); runID != "" {
		if msg.RunID != nil && *msg.RunID == runID {
			return "", false
		}
	}
	return b.Name, true
}

func (m *MemoryStore) SearchConversationMessages(_ context.Context, filter ConversationMessageSearchFilter) ([]MessageSearchHit, error) {
	unlock := m.lock()
	defer unlock()

	q := strings.TrimSpace(filter.Query)
	userID := strings.TrimSpace(filter.UserID)
	if q == "" || userID == "" {
		return nil, nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 7
	}
	var targetBotID string
	if filter.BotID != nil {
		targetBotID = strings.TrimSpace(*filter.BotID)
	}
	qTokens := searchtok.TokenizeQuery(q)
	qLower := strings.ToLower(q)

	type cand struct {
		msg     Message
		botName string
		docFreq map[string]float64
	}
	cands := make([]cand, 0)
	docs := make([]map[string]float64, 0)
	for _, msg := range m.state.messages {
		botName, ok := isValidConversationMessage(msg, m.state.bots, userID, filter.Exclude)
		if !ok {
			continue
		}
		if targetBotID != "" && msg.BotID != targetBotID {
			continue
		}
		if filter.From != nil && !filter.From.IsZero() && msg.CreatedAt.Before(filter.From.UTC()) {
			continue
		}
		if filter.To != nil && !filter.To.IsZero() && !msg.CreatedAt.Before(filter.To.UTC()) {
			continue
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
		if len(qTokens) == 0 {
			// Pure symbol / wildcard / single-char query: match exact literal substring only
			// (mirrors escaped Postgres `ILIKE $ilike ESCAPE '\'`).
			if strings.Contains(strings.ToLower(c.msg.Content), qLower) {
				score = 1.0
			}
		} else if len(c.docFreq) > 0 {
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
		if !hits[i].Message.CreatedAt.Equal(hits[j].Message.CreatedAt) {
			return hits[i].Message.CreatedAt.After(hits[j].Message.CreatedAt)
		}
		return hits[i].Message.ID < hits[j].Message.ID
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func (m *MemoryStore) SearchConversationTopicSegments(_ context.Context, filter ConversationSegmentSearchFilter) ([]ConversationTopicSegmentHit, error) {
	unlock := m.lock()
	defer unlock()

	userID := strings.TrimSpace(filter.UserID)
	if userID == "" {
		return nil, nil
	}
	topK := filter.TopK
	if topK <= 0 {
		topK = 7
	}
	candLimit := candidateLimitForTopK(topK)
	var targetBotID string
	if filter.BotID != nil {
		targetBotID = strings.TrimSpace(*filter.BotID)
	}
	q := strings.TrimSpace(filter.Query)
	qTokens := searchtok.TokenizeQuery(q)
	qLower := strings.ToLower(q)

	type segCand struct {
		seg     TopicSegment
		botName string
		docFreq map[string]float64
	}
	cands := make([]segCand, 0)
	docs := make([]map[string]float64, 0)
	for _, seg := range m.state.topicSegments {
		if seg.UserID != userID || seg.Status != TopicSegmentClosed {
			continue
		}
		if strings.TrimSpace(seg.Summary) == "" && len(seg.KeyEntities) == 0 {
			continue
		}
		b, exists := m.state.bots[seg.BotID]
		if !exists || b.UserID != userID || b.DeletedAt != nil {
			continue
		}
		if targetBotID != "" && seg.BotID != targetBotID {
			continue
		}
		segEnd := seg.UpdatedAt
		if seg.EndedAt != nil && !seg.EndedAt.IsZero() {
			segEnd = *seg.EndedAt
		}
		if filter.From != nil && !filter.From.IsZero() && segEnd.Before(filter.From.UTC()) {
			continue
		}
		if filter.To != nil && !filter.To.IsZero() && !seg.CreatedAt.Before(filter.To.UTC()) {
			continue
		}
		var freq map[string]float64
		if strings.TrimSpace(seg.SearchTokens) != "" {
			freq = searchtok.BuildTokenFreq(seg.SearchTokens)
			if len(freq) > 0 {
				docs = append(docs, freq)
			}
		}
		cands = append(cands, segCand{seg: seg, botName: b.Name, docFreq: freq})
	}
	idf := searchtok.BuildIDF(docs)

	type ranked struct {
		seg     TopicSegment
		botName string
		score   float64
	}
	var vecRank, lexRank []ranked
	for _, c := range cands {
		if len(filter.QueryVec) > 0 && strings.TrimSpace(c.seg.Summary) != "" && len(c.seg.Embedding) > 0 {
			if sim := CosineSimilarity(filter.QueryVec, c.seg.Embedding); sim > 0.2 {
				vecRank = append(vecRank, ranked{seg: c.seg, botName: c.botName, score: sim})
			}
		}
		if q != "" {
			var ls float64
			if len(qTokens) == 0 {
				combined := strings.ToLower(c.seg.Summary + " " + strings.Join(c.seg.KeyEntities, " "))
				if strings.Contains(combined, qLower) {
					ls = 1.0
				}
			} else if len(c.docFreq) > 0 {
				ls = searchtok.ScoreLexicalMemoryStore(qTokens, c.docFreq, idf)
			} else {
				ls = lexicalScore(c.seg.Summary+" "+strings.Join(c.seg.KeyEntities, " "), q)
			}
			if ls > 0 {
				lexRank = append(lexRank, ranked{seg: c.seg, botName: c.botName, score: ls})
			}
		}
	}

	sort.Slice(vecRank, func(i, j int) bool {
		if vecRank[i].score != vecRank[j].score {
			return vecRank[i].score > vecRank[j].score
		}
		return vecRank[i].seg.ID < vecRank[j].seg.ID
	})
	sort.Slice(lexRank, func(i, j int) bool {
		if lexRank[i].score != lexRank[j].score {
			return lexRank[i].score > lexRank[j].score
		}
		if !lexRank[i].seg.UpdatedAt.Equal(lexRank[j].seg.UpdatedAt) {
			return lexRank[i].seg.UpdatedAt.After(lexRank[j].seg.UpdatedAt)
		}
		return lexRank[i].seg.ID < lexRank[j].seg.ID
	})
	if len(vecRank) > candLimit {
		vecRank = vecRank[:candLimit]
	}
	if len(lexRank) > candLimit {
		lexRank = lexRank[:candLimit]
	}

	rrf := make(map[string]ConversationTopicSegmentHit)
	for idx, it := range vecRank {
		cur := rrf[it.seg.ID]
		cur.Segment = cloneTopicSegment(it.seg)
		cur.BotName = it.botName
		cur.Score += 1.0 / (rrfConstant + float64(idx+1))
		rrf[it.seg.ID] = cur
	}
	for idx, it := range lexRank {
		cur := rrf[it.seg.ID]
		cur.Segment = cloneTopicSegment(it.seg)
		cur.BotName = it.botName
		cur.Score += 1.0 / (rrfConstant + float64(idx+1))
		rrf[it.seg.ID] = cur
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

func (m *MemoryStore) GetActiveMessageForConversationSearch(_ context.Context, userID, msgID string, excl ConversationMessageExclusion) (Message, string, error) {
	unlock := m.lock()
	defer unlock()

	msg, exists := m.state.messages[strings.TrimSpace(msgID)]
	if !exists {
		return Message{}, "", ErrNotFound
	}
	botName, ok := isValidConversationMessage(msg, m.state.bots, strings.TrimSpace(userID), excl)
	if !ok {
		return Message{}, "", ErrNotFound
	}
	return msg, botName, nil
}

func (m *MemoryStore) GetClosedTopicSegmentForConversationSearch(_ context.Context, userID, segmentID string) (TopicSegment, string, error) {
	unlock := m.lock()
	defer unlock()

	userID = strings.TrimSpace(userID)
	seg, exists := m.state.topicSegments[strings.TrimSpace(segmentID)]
	if !exists || seg.UserID != userID || seg.Status != TopicSegmentClosed {
		return TopicSegment{}, "", ErrNotFound
	}
	b, botOK := m.state.bots[seg.BotID]
	if !botOK || b.UserID != userID || b.DeletedAt != nil {
		return TopicSegment{}, "", ErrNotFound
	}
	return cloneTopicSegment(seg), b.Name, nil
}

func (m *MemoryStore) ListAdjacentConversationMessages(_ context.Context, req AdjacentConversationMessagesRequest) (before []Message, after []Message, err error) {
	unlock := m.lock()
	defer unlock()

	userID := strings.TrimSpace(req.UserID)
	botID := strings.TrimSpace(req.BotID)
	if userID == "" || botID == "" {
		return nil, nil, nil
	}

	var beforeAll, afterAll []Message
	for _, msg := range m.state.messages {
		if msg.BotID != botID {
			continue
		}
		if _, ok := isValidConversationMessage(msg, m.state.bots, userID, req.Exclude); !ok {
			continue
		}
		if msg.Seq < req.AnchorSeq && req.BeforeCount > 0 {
			beforeAll = append(beforeAll, msg)
		} else if msg.Seq > req.AnchorSeq && req.AfterCount > 0 {
			afterAll = append(afterAll, msg)
		}
	}

	if req.BeforeCount > 0 && len(beforeAll) > 0 {
		sort.Slice(beforeAll, func(i, j int) bool { return beforeAll[i].Seq < beforeAll[j].Seq })
		if len(beforeAll) > req.BeforeCount {
			beforeAll = beforeAll[len(beforeAll)-req.BeforeCount:]
		}
		before = beforeAll
	}
	if req.AfterCount > 0 && len(afterAll) > 0 {
		sort.Slice(afterAll, func(i, j int) bool { return afterAll[i].Seq < afterAll[j].Seq })
		if len(afterAll) > req.AfterCount {
			afterAll = afterAll[:req.AfterCount]
		}
		after = afterAll
	}
	return before, after, nil
}

func (m *MemoryStore) ListConversationSegmentSampleMessages(_ context.Context, userID, botID string, startSeq, endSeq int64, headLimit, tailLimit int, excl ConversationMessageExclusion) ([]Message, error) {
	unlock := m.lock()
	defer unlock()

	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	if userID == "" || botID == "" || (headLimit <= 0 && tailLimit <= 0) || (endSeq > 0 && startSeq > endSeq) {
		return nil, nil
	}

	all := make([]Message, 0)
	for _, msg := range m.state.messages {
		if msg.BotID != botID {
			continue
		}
		if _, ok := isValidConversationMessage(msg, m.state.bots, userID, excl); !ok {
			continue
		}
		if msg.Seq < startSeq {
			continue
		}
		if endSeq > 0 && msg.Seq > endSeq {
			continue
		}
		all = append(all, msg)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Seq != all[j].Seq {
			return all[i].Seq < all[j].Seq
		}
		return all[i].ID < all[j].ID
	})

	seen := make(map[string]struct{}, headLimit+tailLimit)
	out := make([]Message, 0, headLimit+tailLimit)
	if headLimit > 0 {
		n := headLimit
		if n > len(all) {
			n = len(all)
		}
		for _, msg := range all[:n] {
			seen[msg.ID] = struct{}{}
			out = append(out, msg)
		}
	}
	if tailLimit > 0 {
		start := len(all) - tailLimit
		if start < 0 {
			start = 0
		}
		for _, msg := range all[start:] {
			if _, dup := seen[msg.ID]; dup {
				continue
			}
			seen[msg.ID] = struct{}{}
			out = append(out, msg)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
