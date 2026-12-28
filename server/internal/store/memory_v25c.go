package store

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func (m *MemoryStore) TryAcquireStartupRecoveryLock(_ context.Context) (func(context.Context), bool, error) {
	if m.recoveryLock == nil {
		return func(context.Context) {}, true, nil
	}
	if !m.recoveryLock.CompareAndSwap(false, true) {
		return nil, false, nil
	}
	var once sync.Once
	return func(context.Context) {
		once.Do(func() {
			m.recoveryLock.Store(false)
		})
	}, true, nil
}

func (m *MemoryStore) FailStaleExecutingToolApprovalsSince(_ context.Context, since, staleBefore time.Time, errMsg string, now time.Time, limit int) ([]ToolApproval, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	since = since.UTC()
	staleBefore = staleBefore.UTC()
	if limit <= 0 {
		limit = 100
	}

	candidates := make([]ToolApproval, 0)
	for _, a := range m.state.toolApprovals {
		if a.Status != protocol.ToolApprovalExecuting {
			continue
		}
		if a.UpdatedAt.Before(since) || a.UpdatedAt.After(staleBefore) {
			continue
		}
		candidates = append(candidates, a)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	out := make([]ToolApproval, 0, len(candidates))
	for _, a := range candidates {
		a.Status = protocol.ToolApprovalFailed
		a.ErrorMessage = errMsg
		a.UpdatedAt = now
		m.state.toolApprovals[a.ID] = a
		out = append(out, a)
	}
	return out, nil
}

func (m *MemoryStore) ListStaleStreamingMessages(_ context.Context, since, staleBefore time.Time, limit int) ([]Message, error) {
	unlock := m.lock()
	defer unlock()
	since = since.UTC()
	staleBefore = staleBefore.UTC()
	if limit <= 0 {
		limit = 200
	}

	out := make([]Message, 0)
	for _, msg := range m.state.messages {
		if msg.Status != protocol.MessageStatusStreaming {
			continue
		}
		if msg.UpdatedAt.Before(since) || msg.UpdatedAt.After(staleBefore) {
			continue
		}
		out = append(out, msg)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.Before(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) ListBotsWithActiveRunSince(_ context.Context, since, staleBefore time.Time, limit int) ([]Bot, error) {
	unlock := m.lock()
	defer unlock()
	since = since.UTC()
	staleBefore = staleBefore.UTC()
	if limit <= 0 {
		limit = 200
	}

	out := make([]Bot, 0)
	for _, b := range m.state.bots {
		if b.DeletedAt != nil || b.ActiveRunID == nil || *b.ActiveRunID == "" {
			continue
		}
		if b.UpdatedAt.Before(since) || b.UpdatedAt.After(staleBefore) {
			continue
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.Before(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) DeleteStreamingMessageIfEmpty(_ context.Context, userID, botID, msgID string) (bool, error) {
	unlock := m.lock()
	defer unlock()
	msg, ok := m.state.messages[msgID]
	if !ok || msg.UserID != userID || msg.BotID != botID {
		return false, nil
	}
	if msg.Status != protocol.MessageStatusStreaming || strings.TrimSpace(msg.Content) != "" {
		return false, nil
	}
	delete(m.state.messages, msgID)
	delete(m.state.messageTurnContexts, msgID)
	for id, step := range m.state.messageToolSteps {
		if step.AssistantMessageID == msgID {
			delete(m.state.messageToolSteps, id)
		}
	}
	return true, nil
}

func (m *MemoryStore) FailStreamingMessageIfStreaming(_ context.Context, userID, botID, msgID string, updatedAt time.Time) (Message, bool, error) {
	unlock := m.lock()
	defer unlock()
	msg, ok := m.state.messages[msgID]
	if !ok || msg.UserID != userID || msg.BotID != botID {
		return Message{}, false, nil
	}
	if msg.Status != protocol.MessageStatusStreaming {
		return Message{}, false, nil
	}
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	} else {
		updatedAt = updatedAt.UTC()
	}
	msg.Status = protocol.MessageStatusFailed
	msg.UpdatedAt = updatedAt
	m.state.messages[msgID] = msg
	return msg, true, nil
}

func (m *MemoryStore) ClearBotActiveRunIfMatch(_ context.Context, userID, botID, expectedRunID string, now time.Time) (bool, error) {
	unlock := m.lock()
	defer unlock()
	b, ok := m.state.bots[botID]
	if !ok || b.UserID != userID || b.DeletedAt != nil {
		return false, nil
	}
	if b.ActiveRunID == nil || *b.ActiveRunID != expectedRunID {
		return false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	b.ActiveRunID = nil
	b.UpdatedAt = now
	m.state.bots[botID] = b
	return true, nil
}
