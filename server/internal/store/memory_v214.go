package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// UpdateTopicSegmentPendingCompaction mirrors PostgresStore.UpdateTopicSegmentPendingCompaction
// in-memory with strict (user_id, bot_id, id) isolation and monotonic CAS semantics.
func (m *MemoryStore) UpdateTopicSegmentPendingCompaction(
	_ context.Context,
	userID, botID, segmentID string,
	expectedCompactedThroughSeq, pendingThroughSeq int64,
	pendingSummary string,
	createdAt time.Time,
) (bool, error) {
	unlock := m.lock()
	defer unlock()

	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	segmentID = strings.TrimSpace(segmentID)
	pendingSummary = strings.TrimSpace(pendingSummary)
	if userID == "" || botID == "" || segmentID == "" {
		return false, ErrNotFound
	}
	if expectedCompactedThroughSeq < 0 || pendingThroughSeq <= 0 || pendingThroughSeq <= expectedCompactedThroughSeq || pendingSummary == "" {
		return false, nil
	}

	seg, ok := m.state.topicSegments[segmentID]
	if !ok || seg.UserID != userID || seg.BotID != botID {
		return false, nil
	}
	state := strings.TrimSpace(seg.CompactionState)
	if state == "" {
		state = CompactionStateNormal
	}
	if seg.Status != TopicSegmentOpen || state != CompactionStateNormal {
		return false, nil
	}
	if seg.CompactedThroughSeq != expectedCompactedThroughSeq {
		return false, nil
	}
	if seg.CompactedThroughSeq >= pendingThroughSeq || seg.PendingCompactedThroughSeq >= pendingThroughSeq {
		return false, nil
	}

	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	} else {
		createdAt = createdAt.UTC()
	}
	ts := createdAt
	seg.PendingCompactionSummary = pendingSummary
	seg.PendingCompactedThroughSeq = pendingThroughSeq
	seg.PendingCompactionCreatedAt = &ts
	seg.UpdatedAt = time.Now().UTC()
	m.state.topicSegments[segmentID] = cloneTopicSegment(seg)
	return true, nil
}

// PromotePendingCompactionAtomic mirrors PostgresStore.PromotePendingCompactionAtomic
// in-memory with atomic mutex-protected CAS promotion.
func (m *MemoryStore) PromotePendingCompactionAtomic(
	_ context.Context,
	userID, botID, segmentID string,
	expectedPendingThroughSeq int64,
	newState string,
) (TopicSegment, bool, error) {
	unlock := m.lock()
	defer unlock()

	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	segmentID = strings.TrimSpace(segmentID)
	if userID == "" || botID == "" || segmentID == "" {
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

	seg, ok := m.state.topicSegments[segmentID]
	if !ok || seg.UserID != userID || seg.BotID != botID {
		return TopicSegment{}, false, nil
	}
	curState := strings.TrimSpace(seg.CompactionState)
	if curState == "" {
		curState = CompactionStateNormal
	}
	if seg.Status != TopicSegmentOpen || curState != CompactionStateNormal {
		return TopicSegment{}, false, nil
	}
	if seg.PendingCompactedThroughSeq != expectedPendingThroughSeq ||
		seg.PendingCompactedThroughSeq <= seg.CompactedThroughSeq ||
		strings.TrimSpace(seg.PendingCompactionSummary) == "" {
		return TopicSegment{}, false, nil
	}

	seg.CompactedThroughSeq = seg.PendingCompactedThroughSeq
	seg.CompactionSummary = seg.PendingCompactionSummary
	seg.CompactionState = state
	seg.CompactionCount++
	seg.PendingCompactionSummary = ""
	seg.PendingCompactedThroughSeq = 0
	seg.PendingCompactionCreatedAt = nil
	seg.UpdatedAt = time.Now().UTC()
	m.state.topicSegments[segmentID] = cloneTopicSegment(seg)
	return cloneTopicSegment(seg), true, nil
}

// ClearPendingCompaction mirrors PostgresStore.ClearPendingCompaction in-memory.
func (m *MemoryStore) ClearPendingCompaction(
	_ context.Context,
	userID, botID, segmentID string,
	minAffectedSeq int64,
) error {
	unlock := m.lock()
	defer unlock()

	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	segmentID = strings.TrimSpace(segmentID)
	if userID == "" || botID == "" || segmentID == "" {
		return nil
	}
	seg, ok := m.state.topicSegments[segmentID]
	if !ok || seg.UserID != userID || seg.BotID != botID {
		return nil
	}
	if minAffectedSeq > 0 && seg.PendingCompactedThroughSeq < minAffectedSeq {
		return nil
	}
	if seg.PendingCompactedThroughSeq == 0 && seg.PendingCompactionSummary == "" && seg.PendingCompactionCreatedAt == nil {
		return nil
	}
	seg.PendingCompactionSummary = ""
	seg.PendingCompactedThroughSeq = 0
	seg.PendingCompactionCreatedAt = nil
	seg.UpdatedAt = time.Now().UTC()
	m.state.topicSegments[segmentID] = cloneTopicSegment(seg)
	return nil
}

// FilterOwnedMessageIDs mirrors PostgresStore.FilterOwnedMessageIDs in-memory with
// strict (userID, botID) isolation and active-message filtering (excluding superseded,
// failed, and empty carrier shells).
func (m *MemoryStore) FilterOwnedMessageIDs(
	_ context.Context,
	userID, botID string,
	ids []string,
) (map[string]struct{}, error) {
	unlock := m.lock()
	defer unlock()

	out := make(map[string]struct{})
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	if userID == "" || botID == "" || len(ids) == 0 {
		return out, nil
	}
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		msg, ok := m.state.messages[id]
		if !ok {
			if lower := strings.ToLower(id); lower != id {
				msg, ok = m.state.messages[lower]
			}
		}
		if !ok || msg.UserID != userID || msg.BotID != botID {
			continue
		}
		if msg.Role == protocol.MessageRoleSystemEvent {
			continue
		}
		if msg.Status == protocol.MessageStatusSuperseded || msg.Status == protocol.MessageStatusFailed {
			continue
		}
		if msg.IsCarrier && strings.TrimSpace(msg.Content) == "" {
			continue
		}
		out[msg.ID] = struct{}{}
	}
	return out, nil
}

// FilterOwnedAttachmentIDs mirrors PostgresStore.FilterOwnedAttachmentIDs in-memory
// with strict (userID, botID) isolation.
func (m *MemoryStore) FilterOwnedAttachmentIDs(
	_ context.Context,
	userID, botID string,
	ids []string,
) (map[string]struct{}, error) {
	unlock := m.lock()
	defer unlock()

	out := make(map[string]struct{})
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	if userID == "" || botID == "" || len(ids) == 0 {
		return out, nil
	}
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		att, ok := m.state.attachments[id]
		if !ok {
			if lower := strings.ToLower(id); lower != id {
				att, ok = m.state.attachments[lower]
			}
		}
		if !ok || att.UserID != userID || att.BotID != botID {
			continue
		}
		out[att.ID] = struct{}{}
	}
	return out, nil
}
