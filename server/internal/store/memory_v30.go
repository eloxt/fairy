package store

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func (m *MemoryStore) UpsertPushToken(_ context.Context, tok UserPushToken) (UserPushToken, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	if strings.TrimSpace(tok.Environment) == "" {
		tok.Environment = "production"
	}
	if strings.TrimSpace(tok.Timezone) == "" {
		tok.Timezone = "UTC"
	}
	tok.Locale = protocol.NormalizeLocale(tok.Locale)

	// Remove stale tokens previously bound to the same session (token rotation cleanup).
	for id, existing := range m.state.pushTokens {
		if existing.SessionID == tok.SessionID && !(existing.Platform == tok.Platform && existing.PushToken == tok.PushToken) {
			delete(m.state.pushTokens, id)
		}
	}

	// Upsert by unique (platform, push_token) so switching accounts on the same device
	// atomically transfers ownership away from the previous account.
	for id, existing := range m.state.pushTokens {
		if existing.Platform == tok.Platform && existing.PushToken == tok.PushToken {
			prevUserID := existing.UserID
			existing.UserID = tok.UserID
			existing.SessionID = tok.SessionID
			existing.DeviceID = tok.DeviceID
			existing.Environment = tok.Environment
			existing.BundleID = tok.BundleID
			existing.QuietHoursEnabled = tok.QuietHoursEnabled
			existing.QuietStartHour = tok.QuietStartHour
			existing.QuietEndHour = tok.QuietEndHour
			existing.Timezone = tok.Timezone
			if tok.Locale != "" {
				existing.Locale = tok.Locale
			} else if prevUserID != tok.UserID {
				existing.Locale = ""
			}
			existing.UpdatedAt = now
			m.state.pushTokens[id] = existing
			return existing, nil
		}
	}

	if strings.TrimSpace(tok.ID) == "" {
		tok.ID = uuid.NewString()
	}
	if tok.CreatedAt.IsZero() {
		tok.CreatedAt = now
	}
	tok.UpdatedAt = now
	m.state.pushTokens[tok.ID] = tok
	return tok, nil
}

func (m *MemoryStore) RebindPushTokensSession(_ context.Context, oldSessionID, newSessionID string) error {
	unlock := m.lock()
	defer unlock()
	oldID := strings.TrimSpace(oldSessionID)
	newID := strings.TrimSpace(newSessionID)
	if oldID == "" || newID == "" {
		return nil
	}
	now := time.Now().UTC()
	for id, tok := range m.state.pushTokens {
		if tok.SessionID == oldID {
			tok.SessionID = newID
			tok.UpdatedAt = now
			m.state.pushTokens[id] = tok
		}
	}
	return nil
}

func (m *MemoryStore) ListActivePushTokensByUserID(_ context.Context, userID string) ([]UserPushToken, error) {
	unlock := m.lock()
	defer unlock()
	user, ok := m.state.users[userID]
	if !ok || user.Status != protocol.UserStatusActive {
		return []UserPushToken{}, nil
	}
	now := time.Now().UTC()
	out := make([]UserPushToken, 0)
	for _, tok := range m.state.pushTokens {
		if tok.UserID != userID {
			continue
		}
		sess, sessOK := m.state.sessions[tok.SessionID]
		if !sessOK || sess.RevokedAt != nil || !sess.ExpiresAt.After(now) {
			continue
		}
		out = append(out, tok)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) DeletePushTokenForUser(_ context.Context, userID, platform, pushToken string) (int64, error) {
	unlock := m.lock()
	defer unlock()
	var deleted int64
	for id, tok := range m.state.pushTokens {
		if tok.UserID == userID && tok.Platform == platform && tok.PushToken == pushToken {
			delete(m.state.pushTokens, id)
			deleted++
		}
	}
	return deleted, nil
}

func (m *MemoryStore) DeletePushTokenByValue(_ context.Context, platform, pushToken string) (int64, error) {
	unlock := m.lock()
	defer unlock()
	var deleted int64
	for id, tok := range m.state.pushTokens {
		if tok.Platform == platform && tok.PushToken == pushToken {
			delete(m.state.pushTokens, id)
			deleted++
		}
	}
	return deleted, nil
}

func (m *MemoryStore) DeletePushTokensBySessionID(_ context.Context, sessionID string) (int64, error) {
	unlock := m.lock()
	defer unlock()
	var deleted int64
	for id, tok := range m.state.pushTokens {
		if tok.SessionID == sessionID {
			delete(m.state.pushTokens, id)
			deleted++
		}
	}
	return deleted, nil
}

func (m *MemoryStore) DeletePushTokensByUserID(_ context.Context, userID string) (int64, error) {
	unlock := m.lock()
	defer unlock()
	var deleted int64
	for id, tok := range m.state.pushTokens {
		if tok.UserID == userID {
			delete(m.state.pushTokens, id)
			deleted++
		}
	}
	return deleted, nil
}

func (m *MemoryStore) DeletePushTokensByUserExceptSession(_ context.Context, userID, keepSessionID string) (int64, error) {
	unlock := m.lock()
	defer unlock()
	keep := strings.TrimSpace(keepSessionID)
	var deleted int64
	for id, tok := range m.state.pushTokens {
		if tok.UserID == userID && (keep == "" || tok.SessionID != keep) {
			delete(m.state.pushTokens, id)
			deleted++
		}
	}
	return deleted, nil
}

func (m *MemoryStore) CountTotalUnreadByUser(_ context.Context, userID string) (int, error) {
	unlock := m.lock()
	defer unlock()
	total := 0
	for _, b := range m.state.bots {
		if b.UserID != userID {
			continue
		}
		unread := int(b.LastMessageSeq - b.LastReadSeq - b.UnreadSystemEventCount)
		if unread > 0 {
			total += unread
		}
	}
	return total, nil
}
