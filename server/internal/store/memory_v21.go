package store

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func cloneAttachment(a Attachment) Attachment {
	if a.MessageID != nil {
		v := *a.MessageID
		a.MessageID = &v
	}
	if a.Width != nil {
		v := *a.Width
		a.Width = &v
	}
	if a.Height != nil {
		v := *a.Height
		a.Height = &v
	}
	if a.PageCount != nil {
		v := *a.PageCount
		a.PageCount = &v
	}
	if a.ThumbMIMEType != nil {
		v := *a.ThumbMIMEType
		a.ThumbMIMEType = &v
	}
	if a.ThumbData != nil {
		a.ThumbData = append([]byte(nil), a.ThumbData...)
	}
	if a.ScannedPageKeys != nil {
		a.ScannedPageKeys = append([]string(nil), a.ScannedPageKeys...)
	}
	if a.ExpiresAt != nil {
		t := *a.ExpiresAt
		a.ExpiresAt = &t
	}
	return a
}

func (m *MemoryStore) CreateAttachment(_ context.Context, att Attachment) (Attachment, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	if att.ID == "" {
		att.ID = uuid.NewString()
	}
	if att.Status == "" {
		att.Status = protocol.AttachmentStatusPending
	}
	if att.StorageDriver == "" {
		att.StorageDriver = "local"
	}
	if att.CreatedAt.IsZero() {
		att.CreatedAt = now
	}
	if att.UpdatedAt.IsZero() {
		att.UpdatedAt = now
	}
	saved := cloneAttachment(att)
	m.state.attachments[saved.ID] = saved
	return cloneAttachment(saved), nil
}

func (m *MemoryStore) GetAttachmentByID(_ context.Context, userID, attachmentID string) (Attachment, error) {
	unlock := m.lock()
	defer unlock()
	att, ok := m.state.attachments[strings.TrimSpace(attachmentID)]
	if !ok || att.UserID != userID {
		return Attachment{}, ErrNotFound
	}
	return cloneAttachment(att), nil
}

func (m *MemoryStore) ListAttachmentsByIDs(_ context.Context, userID string, ids []string) ([]Attachment, error) {
	unlock := m.lock()
	defer unlock()
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]Attachment, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if att, ok := m.state.attachments[id]; ok && att.UserID == userID {
			out = append(out, cloneAttachment(att))
		}
	}
	return out, nil
}

func (m *MemoryStore) ListAttachmentsByMessageIDs(_ context.Context, userID string, messageIDs []string) (map[string][]Attachment, error) {
	unlock := m.lock()
	defer unlock()
	result := make(map[string][]Attachment)
	if len(messageIDs) == 0 {
		return result, nil
	}
	target := make(map[string]struct{}, len(messageIDs))
	for _, id := range messageIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			target[trimmed] = struct{}{}
		}
	}
	for _, att := range m.state.attachments {
		if att.UserID != userID || att.MessageID == nil {
			continue
		}
		if _, ok := target[*att.MessageID]; !ok {
			continue
		}
		result[*att.MessageID] = append(result[*att.MessageID], cloneAttachment(att))
	}
	for msgID := range result {
		list := result[msgID]
		sort.Slice(list, func(i, j int) bool {
			if list[i].SortOrder != list[j].SortOrder {
				return list[i].SortOrder < list[j].SortOrder
			}
			if !list[i].CreatedAt.Equal(list[j].CreatedAt) {
				return list[i].CreatedAt.Before(list[j].CreatedAt)
			}
			return list[i].ID < list[j].ID
		})
		result[msgID] = list
	}
	return result, nil
}

func (m *MemoryStore) BindAttachmentsToMessage(_ context.Context, userID, botID, messageID string, attachmentIDs []string) ([]Attachment, error) {
	unlock := m.lock()
	defer unlock()
	if len(attachmentIDs) == 0 {
		return nil, nil
	}
	// First pass: validate all attachments exist, belong to (userID, botID), and are pending (or already bound to this messageID).
	seen := make(map[string]struct{}, len(attachmentIDs))
	orderedIDs := make([]string, 0, len(attachmentIDs))
	for _, rawID := range attachmentIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			return nil, ErrNotFound
		}
		if _, dup := seen[id]; dup {
			return nil, ErrConflict
		}
		seen[id] = struct{}{}
		att, ok := m.state.attachments[id]
		if !ok || att.UserID != userID || att.BotID != botID {
			return nil, ErrNotFound
		}
		switch att.Status {
		case protocol.AttachmentStatusPending:
			// ok
		case protocol.AttachmentStatusAttached:
			if att.MessageID == nil || *att.MessageID != messageID {
				return nil, ErrConflict
			}
		default:
			return nil, ErrConflict
		}
		orderedIDs = append(orderedIDs, id)
	}

	now := time.Now().UTC()
	out := make([]Attachment, 0, len(orderedIDs))
	for idx, id := range orderedIDs {
		att := m.state.attachments[id]
		msgCopy := messageID
		att.MessageID = &msgCopy
		att.SortOrder = idx
		att.Status = protocol.AttachmentStatusAttached
		att.ExpiresAt = nil
		att.UpdatedAt = now
		m.state.attachments[id] = att
		out = append(out, cloneAttachment(att))
	}
	return out, nil
}

func (m *MemoryStore) DeletePendingAttachment(_ context.Context, userID, attachmentID string) (Attachment, error) {
	unlock := m.lock()
	defer unlock()
	id := strings.TrimSpace(attachmentID)
	att, ok := m.state.attachments[id]
	if !ok || att.UserID != userID {
		return Attachment{}, ErrNotFound
	}
	if att.Status != protocol.AttachmentStatusPending {
		return Attachment{}, ErrConflict
	}
	now := time.Now().UTC()
	for _, key := range att.AllStorageKeys() {
		gcID := uuid.NewString()
		m.state.blobGC[gcID] = AttachmentBlobGC{
			ID:            gcID,
			StorageDriver: att.StorageDriver,
			StorageBucket: att.StorageBucket,
			StorageKey:    key,
			DeleteAfter:   now,
			Attempts:      0,
			CreatedAt:     now,
		}
	}
	delete(m.state.attachments, id)
	return cloneAttachment(att), nil
}

func (m *MemoryStore) SweepExpiredPendingAttachments(_ context.Context, now time.Time, limit int) (int, error) {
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
	expired := make([]Attachment, 0)
	for _, att := range m.state.attachments {
		if (att.Status == protocol.AttachmentStatusPending || att.Status == protocol.AttachmentStatusDeleting) &&
			att.ExpiresAt != nil && !att.ExpiresAt.After(now) {
			expired = append(expired, att)
		}
	}
	sort.Slice(expired, func(i, j int) bool {
		if !expired[i].ExpiresAt.Equal(*expired[j].ExpiresAt) {
			return expired[i].ExpiresAt.Before(*expired[j].ExpiresAt)
		}
		return expired[i].ID < expired[j].ID
	})
	if len(expired) > limit {
		expired = expired[:limit]
	}
	for _, att := range expired {
		for _, key := range att.AllStorageKeys() {
			gcID := uuid.NewString()
			m.state.blobGC[gcID] = AttachmentBlobGC{
				ID:            gcID,
				StorageDriver: att.StorageDriver,
				StorageBucket: att.StorageBucket,
				StorageKey:    key,
				DeleteAfter:   now,
				Attempts:      0,
				CreatedAt:     now,
			}
		}
		delete(m.state.attachments, att.ID)
	}
	return len(expired), nil
}

func (m *MemoryStore) EnqueueAttachmentBlobGC(_ context.Context, items []AttachmentBlobGC) error {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	for _, it := range items {
		if strings.TrimSpace(it.StorageKey) == "" {
			continue
		}
		if it.ID == "" {
			it.ID = uuid.NewString()
		}
		if it.StorageDriver == "" {
			it.StorageDriver = "local"
		}
		if it.DeleteAfter.IsZero() {
			it.DeleteAfter = now
		}
		if it.CreatedAt.IsZero() {
			it.CreatedAt = now
		}
		m.state.blobGC[it.ID] = it
	}
	return nil
}

func (m *MemoryStore) ListDueAttachmentBlobGC(_ context.Context, now time.Time, limit int) ([]AttachmentBlobGC, error) {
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
	out := make([]AttachmentBlobGC, 0)
	for _, it := range m.state.blobGC {
		if !it.DeleteAfter.After(now) {
			out = append(out, it)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].DeleteAfter.Equal(out[j].DeleteAfter) {
			return out[i].DeleteAfter.Before(out[j].DeleteAfter)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) DeleteAttachmentBlobGC(_ context.Context, id string) error {
	unlock := m.lock()
	defer unlock()
	delete(m.state.blobGC, id)
	return nil
}

func (m *MemoryStore) MarkAttachmentBlobGCAttempt(_ context.Context, id string, nextDeleteAfter time.Time) error {
	unlock := m.lock()
	defer unlock()
	it, ok := m.state.blobGC[id]
	if !ok {
		return nil
	}
	it.Attempts++
	it.DeleteAfter = nextDeleteAfter.UTC()
	m.state.blobGC[id] = it
	return nil
}
