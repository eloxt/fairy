package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// SwitchTopicSegmentAtomic mirrors PostgresStore.SwitchTopicSegmentAtomic in-memory with
// full mutex serialization, optimistic open-status verification, old-segment closure,
// new-segment creation, and optional atomic messages.topic_segment_id binding.
func (m *MemoryStore) SwitchTopicSegmentAtomic(
	_ context.Context,
	in SwitchTopicSegmentInput,
) (*TopicSegment, TopicSegment, bool, error) {
	unlock := m.lock()
	defer unlock()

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

	cur, ok := m.state.topicSegments[expectedID]
	if !ok || cur.UserID != userID || cur.BotID != botID {
		return nil, TopicSegment{}, false, ErrNotFound
	}

	if cur.Status != TopicSegmentOpen {
		var latestOpen *TopicSegment
		for _, seg := range m.state.topicSegments {
			if seg.UserID == userID && seg.BotID == botID && seg.Status == TopicSegmentOpen {
				if latestOpen == nil || seg.StartSeq > latestOpen.StartSeq ||
					(seg.StartSeq == latestOpen.StartSeq && seg.CreatedAt.After(latestOpen.CreatedAt)) {
					cp := cloneTopicSegment(seg)
					latestOpen = &cp
				}
			}
		}
		if latestOpen != nil {
			closedCopy := cloneTopicSegment(cur)
			return &closedCopy, *latestOpen, false, nil
		}
		// cur was already closed (e.g. concurrent manual CloseTopicSegment) and no open
		// segment exists: fall through to create a fresh open segment without mutating cur.
	}

	userMsgID := strings.TrimSpace(in.UserMessageID)
	if userMsgID != "" {
		msg, msgOK := m.state.messages[userMsgID]
		if !msgOK || msg.UserID != userID || msg.BotID != botID {
			return nil, TopicSegment{}, false, ErrNotFound
		}
	}

	now := in.Now.UTC()
	if in.Now.IsZero() {
		now = time.Now().UTC()
	}
	newSegID := strings.TrimSpace(in.NewSegmentID)
	if newSegID == "" {
		newSegID = uuid.NewString()
	}

	if cur.Status == TopicSegmentOpen {
		closedEndSeq := in.ClosedEndSeq
		if closedEndSeq <= 0 {
			closedEndSeq = cur.EndSeq
			if closedEndSeq >= in.NewStartSeq {
				closedEndSeq = in.NewStartSeq - 1
			}
		}
		endedAt := now
		cur.Status = TopicSegmentClosed
		cur.EndSeq = closedEndSeq
		cur.EndedAt = &endedAt
		cur.PendingCompactionSummary = ""
		cur.PendingCompactedThroughSeq = 0
		cur.PendingCompactionCreatedAt = nil
		cur.UpdatedAt = now
		m.state.topicSegments[cur.ID] = cloneTopicSegment(cur)
	}

	lastInter := now
	newSeg := TopicSegment{
		ID:                    newSegID,
		BotID:                 botID,
		UserID:                userID,
		StartSeq:              in.NewStartSeq,
		EndSeq:                in.NewStartSeq,
		KeyEntities:           []string{},
		CompactionState:       CompactionStateNormal,
		ProceduralSnapshot:    in.ProceduralSnapshot,
		LastUserInteractionAt: &lastInter,
		CarryoverSummary:      in.CarryoverSummary,
		RoutingMeta:           normalizeRoutingMetaJSON(in.RoutingMeta),
		Status:                TopicSegmentOpen,
		CreatedAt:             now,
		UpdatedAt:             now,
	}
	m.state.topicSegments[newSeg.ID] = cloneTopicSegment(newSeg)

	if userMsgID != "" {
		msg := m.state.messages[userMsgID]
		segIDCopy := newSeg.ID
		msg.TopicSegmentID = &segIDCopy
		msg.UpdatedAt = now
		m.state.messages[userMsgID] = msg
	}

	closedOut := cloneTopicSegment(cur)
	return &closedOut, cloneTopicSegment(newSeg), true, nil
}

// UpdateTopicSegmentLastUserInteraction monotonically advances last_user_interaction_at
// on an open topic segment owned by (userID, botID).
func (m *MemoryStore) UpdateTopicSegmentLastUserInteraction(
	_ context.Context,
	userID, botID, segmentID string,
	at time.Time,
) error {
	unlock := m.lock()
	defer unlock()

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

	seg, ok := m.state.topicSegments[segmentID]
	if !ok || seg.UserID != userID || seg.BotID != botID || seg.Status != TopicSegmentOpen {
		return nil
	}
	if seg.LastUserInteractionAt != nil && !seg.LastUserInteractionAt.Before(at) {
		return nil
	}
	t := at
	seg.LastUserInteractionAt = &t
	seg.UpdatedAt = time.Now().UTC()
	m.state.topicSegments[segmentID] = cloneTopicSegment(seg)
	return nil
}

// UpdateTopicSegmentPreheat conditionally writes a preheated rolling summary to an open
// topic segment only if throughSeq strictly advances preheated_through_seq.
func (m *MemoryStore) UpdateTopicSegmentPreheat(
	_ context.Context,
	userID, botID, segmentID, summary string,
	throughSeq int64,
	at time.Time,
) (bool, error) {
	unlock := m.lock()
	defer unlock()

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

	seg, ok := m.state.topicSegments[segmentID]
	if !ok || seg.UserID != userID || seg.BotID != botID || seg.Status != TopicSegmentOpen {
		return false, nil
	}
	if seg.PreheatedThroughSeq >= throughSeq {
		return false, nil
	}

	t := at
	seg.PreheatedSummary = summary
	seg.PreheatedThroughSeq = throughSeq
	seg.PreheatedAt = &t
	seg.UpdatedAt = time.Now().UTC()
	m.state.topicSegments[segmentID] = cloneTopicSegment(seg)
	return true, nil
}
