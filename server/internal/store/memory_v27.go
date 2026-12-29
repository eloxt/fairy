package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

func cloneTopicSegment(seg TopicSegment) TopicSegment {
	cp := seg
	if len(seg.KeyEntities) > 0 {
		cp.KeyEntities = append([]string(nil), seg.KeyEntities...)
	}
	if len(seg.Embedding) > 0 {
		cp.Embedding = append([]float32(nil), seg.Embedding...)
	}
	if len(seg.LoadedTools) > 0 {
		cp.LoadedTools = append([]string(nil), seg.LoadedTools...)
	}
	if len(seg.ToolClearMarks) > 0 {
		cp.ToolClearMarks = append([]ToolClearMark(nil), seg.ToolClearMarks...)
	}
	if seg.EndedAt != nil {
		t := *seg.EndedAt
		cp.EndedAt = &t
	}
	if seg.LastUserInteractionAt != nil {
		t := *seg.LastUserInteractionAt
		cp.LastUserInteractionAt = &t
	}
	if seg.PreheatedAt != nil {
		t := *seg.PreheatedAt
		cp.PreheatedAt = &t
	}
	if seg.PendingCompactionCreatedAt != nil {
		t := *seg.PendingCompactionCreatedAt
		cp.PendingCompactionCreatedAt = &t
	}
	if len(seg.RoutingMeta) > 0 {
		cp.RoutingMeta = append(json.RawMessage(nil), seg.RoutingMeta...)
	}
	return cp
}

func cloneMessageTurnContext(tc MessageTurnContext) MessageTurnContext {
	cp := tc
	if tc.SegmentID != nil {
		v := *tc.SegmentID
		cp.SegmentID = &v
	}
	if len(tc.OnceTags) > 0 {
		cp.OnceTags = append([]string(nil), tc.OnceTags...)
	}
	return cp
}

func cloneMessageToolStep(st MessageToolStep) MessageToolStep {
	cp := st
	if len(st.ToolCalls) > 0 {
		cp.ToolCalls = make([]PersistedToolCall, len(st.ToolCalls))
		for i, c := range st.ToolCalls {
			cCopy := c
			if len(c.Arguments) > 0 {
				cCopy.Arguments = append(json.RawMessage(nil), c.Arguments...)
			}
			cp.ToolCalls[i] = cCopy
		}
	}
	if len(st.ToolResults) > 0 {
		cp.ToolResults = append([]PersistedToolResult(nil), st.ToolResults...)
	}
	return cp
}

func (m *MemoryStore) SaveMessageTurnContextOnce(_ context.Context, tc MessageTurnContext) (MessageTurnContext, bool, error) {
	unlock := m.lock()
	defer unlock()

	msgID := strings.TrimSpace(tc.MessageID)
	userID := strings.TrimSpace(tc.UserID)
	botID := strings.TrimSpace(tc.BotID)
	if msgID == "" || userID == "" || botID == "" {
		return MessageTurnContext{}, false, ErrNotFound
	}
	msg, ok := m.state.messages[msgID]
	if !ok || msg.UserID != userID || msg.BotID != botID {
		return MessageTurnContext{}, false, ErrNotFound
	}
	if tc.SegmentID != nil && strings.TrimSpace(*tc.SegmentID) != "" {
		segID := strings.TrimSpace(*tc.SegmentID)
		seg, segOK := m.state.topicSegments[segID]
		if !segOK || seg.UserID != userID || seg.BotID != botID {
			return MessageTurnContext{}, false, ErrNotFound
		}
		tc.SegmentID = &segID
	} else {
		tc.SegmentID = nil
	}
	if existing, ok := m.state.messageTurnContexts[msgID]; ok {
		if existing.UserID != userID || existing.BotID != botID {
			return MessageTurnContext{}, false, ErrNotFound
		}
		return cloneMessageTurnContext(existing), false, nil
	}
	tc.MessageID = msgID
	tc.UserID = userID
	tc.BotID = botID
	if tc.CreatedAt.IsZero() {
		tc.CreatedAt = time.Now().UTC()
	} else {
		tc.CreatedAt = tc.CreatedAt.UTC()
	}
	stored := cloneMessageTurnContext(tc)
	m.state.messageTurnContexts[msgID] = stored
	return cloneMessageTurnContext(stored), true, nil
}

func (m *MemoryStore) ListMessageTurnContextsByIDs(_ context.Context, userID string, messageIDs []string) (map[string]MessageTurnContext, error) {
	unlock := m.lock()
	defer unlock()

	out := make(map[string]MessageTurnContext)
	if len(messageIDs) == 0 {
		return out, nil
	}
	userID = strings.TrimSpace(userID)
	for _, id := range messageIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if tc, ok := m.state.messageTurnContexts[id]; ok && tc.UserID == userID {
			out[id] = cloneMessageTurnContext(tc)
		}
	}
	return out, nil
}

func (m *MemoryStore) UpdateTopicSegmentCompaction(_ context.Context, userID, segmentID string, patch TopicSegmentCompactionPatch) (TopicSegment, error) {
	unlock := m.lock()
	defer unlock()

	seg, ok := m.state.topicSegments[strings.TrimSpace(segmentID)]
	if !ok || seg.UserID != strings.TrimSpace(userID) {
		return TopicSegment{}, ErrNotFound
	}
	state := strings.TrimSpace(patch.CompactionState)
	if state != "" && !isValidCompactionState(state) {
		return TopicSegment{}, fmt.Errorf("invalid compaction_state %q", state)
	}
	if patch.CompactedThroughSeq > seg.CompactedThroughSeq {
		seg.CompactedThroughSeq = patch.CompactedThroughSeq
	}
	seg.CompactionSummary = patch.CompactionSummary
	if state != "" {
		seg.CompactionState = state
	} else if seg.CompactionState == "" {
		seg.CompactionState = CompactionStateNormal
	}
	if patch.IncrementCount {
		seg.CompactionCount++
	}
	seg.PendingCompactionSummary = ""
	seg.PendingCompactedThroughSeq = 0
	seg.PendingCompactionCreatedAt = nil
	seg.UpdatedAt = time.Now().UTC()
	m.state.topicSegments[seg.ID] = cloneTopicSegment(seg)
	return cloneTopicSegment(seg), nil
}

func (m *MemoryStore) UpdateTopicSegmentPromptTelemetry(_ context.Context, userID, segmentID string, measuredInput, estInput int64, wasCompacted bool, nextState string) error {
	unlock := m.lock()
	defer unlock()

	seg, ok := m.state.topicSegments[strings.TrimSpace(segmentID)]
	if !ok || seg.UserID != strings.TrimSpace(userID) {
		return ErrNotFound
	}
	state := strings.TrimSpace(nextState)
	if state != "" && !isValidCompactionState(state) {
		return fmt.Errorf("invalid compaction_state %q", state)
	}
	seg.LastPromptInputTokens = measuredInput
	seg.LastPromptEstTokens = estInput
	seg.LastPromptWasCompacted = wasCompacted
	if state != "" {
		seg.CompactionState = state
	} else if seg.CompactionState == "" {
		seg.CompactionState = CompactionStateNormal
	}
	seg.UpdatedAt = time.Now().UTC()
	m.state.topicSegments[seg.ID] = cloneTopicSegment(seg)
	return nil
}

func (m *MemoryStore) AppendTopicSegmentToolClearMark(_ context.Context, userID, segmentID string, mark ToolClearMark) error {
	unlock := m.lock()
	defer unlock()

	seg, ok := m.state.topicSegments[strings.TrimSpace(segmentID)]
	if !ok || seg.UserID != strings.TrimSpace(userID) {
		return ErrNotFound
	}
	now := time.Now().UTC()
	nextMarks, maxSeq := mergeToolClearMarks(seg.ToolClearMarks, mark, now)
	seg.ToolClearMarks = nextMarks
	if maxSeq > seg.ToolOutputsClearedThrough {
		seg.ToolOutputsClearedThrough = maxSeq
	}
	seg.UpdatedAt = now
	m.state.topicSegments[seg.ID] = cloneTopicSegment(seg)
	return nil
}

func (m *MemoryStore) SaveMessageToolSteps(_ context.Context, userID, botID, assistantMessageID string, steps []MessageToolStep) error {
	unlock := m.lock()
	defer unlock()

	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	assistantMessageID = strings.TrimSpace(assistantMessageID)

	msg, ok := m.state.messages[assistantMessageID]
	if !ok || msg.UserID != userID || msg.BotID != botID {
		return ErrNotFound
	}

	existingByIdx := make(map[int]string)
	for id, st := range m.state.messageToolSteps {
		if st.AssistantMessageID == assistantMessageID {
			existingByIdx[st.StepIndex] = id
		}
	}

	keepIdx := make(map[int]struct{}, len(steps))
	now := time.Now().UTC()
	for _, step := range steps {
		keepIdx[step.StepIndex] = struct{}{}
		stepID := existingByIdx[step.StepIndex]
		if stepID == "" {
			stepID = strings.TrimSpace(step.ID)
		}
		if stepID == "" {
			stepID = uuid.NewString()
		}
		createdAt := step.CreatedAt
		if existingID, existed := existingByIdx[step.StepIndex]; existed {
			createdAt = m.state.messageToolSteps[existingID].CreatedAt
		} else if createdAt.IsZero() {
			createdAt = now
		} else {
			createdAt = createdAt.UTC()
		}
		saved := cloneMessageToolStep(step)
		saved.ID = stepID
		saved.UserID = userID
		saved.BotID = botID
		saved.AssistantMessageID = assistantMessageID
		saved.CreatedAt = createdAt
		m.state.messageToolSteps[stepID] = saved
	}

	for idx, id := range existingByIdx {
		if _, keep := keepIdx[idx]; !keep {
			delete(m.state.messageToolSteps, id)
		}
	}
	return nil
}

func (m *MemoryStore) ListMessageToolStepsByAssistantIDs(_ context.Context, userID, botID string, assistantMessageIDs []string) (map[string][]MessageToolStep, error) {
	unlock := m.lock()
	defer unlock()

	out := make(map[string][]MessageToolStep)
	if len(assistantMessageIDs) == 0 {
		return out, nil
	}
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	want := make(map[string]struct{}, len(assistantMessageIDs))
	for _, id := range assistantMessageIDs {
		id = strings.TrimSpace(id)
		if id != "" {
			want[id] = struct{}{}
		}
	}
	for _, st := range m.state.messageToolSteps {
		if st.UserID != userID || st.BotID != botID {
			continue
		}
		if _, ok := want[st.AssistantMessageID]; !ok {
			continue
		}
		out[st.AssistantMessageID] = append(out[st.AssistantMessageID], cloneMessageToolStep(st))
	}
	for msgID := range out {
		sort.Slice(out[msgID], func(i, j int) bool {
			return out[msgID][i].StepIndex < out[msgID][j].StepIndex
		})
	}
	return out, nil
}

func (m *MemoryStore) PruneOldCompactedToolSteps(_ context.Context, olderThan time.Time, limit int) (int64, error) {
	unlock := m.lock()
	defer unlock()

	if limit <= 0 {
		limit = 500
	}
	cutoff := olderThan.UTC()
	var candidates []MessageToolStep
	for _, st := range m.state.messageToolSteps {
		if !st.CreatedAt.Before(cutoff) {
			continue
		}
		msg, ok := m.state.messages[st.AssistantMessageID]
		if !ok || msg.TopicSegmentID == nil || *msg.TopicSegmentID == "" {
			continue
		}
		seg, ok := m.state.topicSegments[*msg.TopicSegmentID]
		if !ok {
			continue
		}
		if seg.Status == TopicSegmentClosed || msg.Seq <= seg.CompactedThroughSeq {
			candidates = append(candidates, st)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].CreatedAt.Equal(candidates[j].CreatedAt) {
			return candidates[i].CreatedAt.Before(candidates[j].CreatedAt)
		}
		return candidates[i].ID < candidates[j].ID
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	for _, st := range candidates {
		delete(m.state.messageToolSteps, st.ID)
	}
	return int64(len(candidates)), nil
}
