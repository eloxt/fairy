package store

import (
	"context"
	"sort"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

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

func (m *MemoryStore) ListStaleStreamingMessages(_ context.Context, since time.Time, limit int) ([]Message, error) {
	unlock := m.lock()
	defer unlock()
	since = since.UTC()
	if limit <= 0 {
		limit = 200
	}

	out := make([]Message, 0)
	for _, msg := range m.state.messages {
		if msg.Status != protocol.MessageStatusStreaming {
			continue
		}
		if msg.UpdatedAt.Before(since) {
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

func (m *MemoryStore) ListBotsWithActiveRunSince(_ context.Context, since time.Time, limit int) ([]Bot, error) {
	unlock := m.lock()
	defer unlock()
	since = since.UTC()
	if limit <= 0 {
		limit = 200
	}

	out := make([]Bot, 0)
	for _, b := range m.state.bots {
		if b.DeletedAt != nil || b.ActiveRunID == nil || *b.ActiveRunID == "" {
			continue
		}
		if b.UpdatedAt.Before(since) {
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
