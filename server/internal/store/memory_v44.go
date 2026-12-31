package store

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func cloneBrowserHandoff(h BrowserHandoff) BrowserHandoff {
	if h.RunID != nil {
		v := *h.RunID
		h.RunID = &v
	}
	if h.ResumeRunID != nil {
		v := *h.ResumeRunID
		h.ResumeRunID = &v
	}
	if h.ResumedAt != nil {
		t := *h.ResumedAt
		h.ResumedAt = &t
	}
	return h
}

func (m *MemoryStore) CreateBrowserHandoff(_ context.Context, h BrowserHandoff) (BrowserHandoff, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	if strings.TrimSpace(h.ID) == "" {
		h.ID = uuid.NewString()
	}
	if h.Status == "" {
		h.Status = protocol.BrowserHandoffWaitingHuman
	}
	if !h.Kind.IsValid() {
		h.Kind = protocol.BrowserHandoffKindOther
	}
	if h.SessionEpoch < 0 {
		h.SessionEpoch = 0
	}
	if h.CreatedAt.IsZero() {
		h.CreatedAt = now
	}
	if h.UpdatedAt.IsZero() {
		h.UpdatedAt = now
	}
	saved := cloneBrowserHandoff(h)
	m.state.browserHandoffs[saved.ID] = saved
	return cloneBrowserHandoff(saved), nil
}

func (m *MemoryStore) GetBrowserHandoffByID(_ context.Context, userID, handoffID string) (BrowserHandoff, error) {
	unlock := m.lock()
	defer unlock()
	h, ok := m.state.browserHandoffs[strings.TrimSpace(handoffID)]
	if !ok || h.UserID != userID {
		return BrowserHandoff{}, ErrNotFound
	}
	return cloneBrowserHandoff(h), nil
}

func (m *MemoryStore) ListBrowserHandoffsByMessageIDs(_ context.Context, userID string, messageIDs []string) (map[string][]BrowserHandoff, error) {
	unlock := m.lock()
	defer unlock()
	res := make(map[string][]BrowserHandoff)
	if len(messageIDs) == 0 {
		return res, nil
	}
	targets := make(map[string]struct{}, len(messageIDs))
	for _, id := range messageIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			targets[trimmed] = struct{}{}
		}
	}
	for _, h := range m.state.browserHandoffs {
		if h.UserID != userID {
			continue
		}
		if _, ok := targets[h.MessageID]; !ok {
			continue
		}
		res[h.MessageID] = append(res[h.MessageID], cloneBrowserHandoff(h))
	}
	for msgID := range res {
		list := res[msgID]
		sort.Slice(list, func(i, j int) bool {
			if !list[i].CreatedAt.Equal(list[j].CreatedAt) {
				return list[i].CreatedAt.Before(list[j].CreatedAt)
			}
			return list[i].ID < list[j].ID
		})
		res[msgID] = list
	}
	return res, nil
}

func (m *MemoryStore) ListWaitingBrowserHandoffsByBot(_ context.Context, userID, botID string) ([]BrowserHandoff, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]BrowserHandoff, 0)
	for _, h := range m.state.browserHandoffs {
		if h.UserID == userID && h.BotID == botID && h.Status == protocol.BrowserHandoffWaitingHuman {
			out = append(out, cloneBrowserHandoff(h))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) ResumeBrowserHandoff(_ context.Context, userID, handoffID string, expectedEpoch *int, resumeRunID *string, now time.Time) (BrowserHandoff, bool, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	id := strings.TrimSpace(handoffID)
	h, ok := m.state.browserHandoffs[id]
	if !ok || h.UserID != userID {
		return BrowserHandoff{}, false, ErrNotFound
	}
	if h.Status != protocol.BrowserHandoffWaitingHuman {
		return cloneBrowserHandoff(h), false, nil
	}
	if !h.ExpiresAt.After(now) {
		h.Status = protocol.BrowserHandoffExpired
		h.UpdatedAt = now
		m.state.browserHandoffs[id] = h
		return cloneBrowserHandoff(h), false, nil
	}
	if expectedEpoch == nil {
		if h.SessionEpoch > 0 {
			return cloneBrowserHandoff(h), false, ErrConflict
		}
	} else if h.SessionEpoch != *expectedEpoch {
		return cloneBrowserHandoff(h), false, ErrConflict
	}
	h.Status = protocol.BrowserHandoffResumed
	h.SessionEpoch = h.SessionEpoch + 1
	if resumeRunID != nil {
		if trimmed := strings.TrimSpace(*resumeRunID); trimmed != "" {
			v := trimmed
			h.ResumeRunID = &v
		}
	}
	t := now
	h.ResumedAt = &t
	h.UpdatedAt = now
	m.state.browserHandoffs[id] = h
	return cloneBrowserHandoff(h), true, nil
}

func (m *MemoryStore) BumpBrowserHandoffEpoch(_ context.Context, userID, handoffID string, sessionEpoch int, now time.Time) (BrowserHandoff, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	id := strings.TrimSpace(handoffID)
	h, ok := m.state.browserHandoffs[id]
	if !ok || h.UserID != userID || h.Status != protocol.BrowserHandoffWaitingHuman {
		return BrowserHandoff{}, ErrNotFound
	}
	if sessionEpoch > h.SessionEpoch {
		h.SessionEpoch = sessionEpoch
	}
	h.UpdatedAt = now
	m.state.browserHandoffs[id] = h
	return cloneBrowserHandoff(h), nil
}

func (m *MemoryStore) BumpWaitingBrowserHandoffsEpoch(_ context.Context, userID, clientInstanceID string, sessionEpoch int, now time.Time) ([]BrowserHandoff, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	inst := strings.TrimSpace(clientInstanceID)
	if strings.TrimSpace(userID) == "" || inst == "" {
		return []BrowserHandoff{}, nil
	}
	out := make([]BrowserHandoff, 0)
	for id, h := range m.state.browserHandoffs {
		if h.UserID == userID && h.ClientInstanceID == inst && h.Status == protocol.BrowserHandoffWaitingHuman {
			if sessionEpoch > h.SessionEpoch {
				h.SessionEpoch = sessionEpoch
			}
			h.UpdatedAt = now
			m.state.browserHandoffs[id] = h
			out = append(out, cloneBrowserHandoff(h))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *MemoryStore) CancelBrowserHandoff(_ context.Context, userID, handoffID string, now time.Time) (BrowserHandoff, bool, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	id := strings.TrimSpace(handoffID)
	h, ok := m.state.browserHandoffs[id]
	if !ok || h.UserID != userID {
		return BrowserHandoff{}, false, ErrNotFound
	}
	if h.Status != protocol.BrowserHandoffWaitingHuman {
		return cloneBrowserHandoff(h), false, nil
	}
	if !h.ExpiresAt.After(now) {
		h.Status = protocol.BrowserHandoffExpired
		h.UpdatedAt = now
		m.state.browserHandoffs[id] = h
		return cloneBrowserHandoff(h), false, nil
	}
	h.Status = protocol.BrowserHandoffCancelled
	h.UpdatedAt = now
	m.state.browserHandoffs[id] = h
	return cloneBrowserHandoff(h), true, nil
}

func (m *MemoryStore) ExpireOverdueBrowserHandoffs(_ context.Context, now time.Time, limit int) ([]BrowserHandoff, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 {
		limit = 100
	}
	due := make([]BrowserHandoff, 0)
	for _, h := range m.state.browserHandoffs {
		if h.Status == protocol.BrowserHandoffWaitingHuman && !h.ExpiresAt.After(now) {
			due = append(due, h)
		}
	}
	sort.Slice(due, func(i, j int) bool { return due[i].ID < due[j].ID })
	if len(due) > limit {
		due = due[:limit]
	}
	out := make([]BrowserHandoff, 0, len(due))
	for _, h := range due {
		h.Status = protocol.BrowserHandoffExpired
		h.UpdatedAt = now
		m.state.browserHandoffs[h.ID] = h
		out = append(out, cloneBrowserHandoff(h))
	}
	return out, nil
}
