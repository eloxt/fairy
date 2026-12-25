package store

import (
	"context"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/shared/protocol"
)

func toolOverflowKey(userID, refID string) string {
	return userID + ":" + refID
}

func mergeMonotonicTools(existing, incoming []string) []string {
	seen := make(map[string]struct{}, len(existing)+len(incoming))
	out := make([]string, 0, len(existing)+len(incoming))
	for _, t := range existing {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	for _, t := range incoming {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out
}

func (m *MemoryStore) UpdateTopicSegmentToolState(_ context.Context, userID, segmentID string, loadedTools []string, clearedThrough *int64) (TopicSegment, error) {
	unlock := m.lock()
	defer unlock()
	seg, ok := m.state.topicSegments[segmentID]
	if !ok || seg.UserID != userID {
		return TopicSegment{}, ErrNotFound
	}
	if len(loadedTools) > 0 {
		seg.LoadedTools = mergeMonotonicTools(seg.LoadedTools, loadedTools)
	}
	if clearedThrough != nil && *clearedThrough > seg.ToolOutputsClearedThrough {
		seg.ToolOutputsClearedThrough = *clearedThrough
	}
	seg.UpdatedAt = time.Now().UTC()
	m.state.topicSegments[segmentID] = seg
	cp := seg
	cp.LoadedTools = append([]string(nil), seg.LoadedTools...)
	return cp, nil
}

func (m *MemoryStore) AppendMessageToolTraces(_ context.Context, userID, botID, msgID string, traces []protocol.ToolTraceDTO, citations []protocol.CitationDTO) (Message, error) {
	unlock := m.lock()
	defer unlock()
	msg, ok := m.state.messages[msgID]
	if !ok || msg.UserID != userID || msg.BotID != botID {
		return Message{}, ErrNotFound
	}
	if len(traces) > 0 {
		msg.ToolTraces = append(msg.ToolTraces, traces...)
	}
	if len(citations) > 0 {
		msg.Citations = mergeCitations(msg.Citations, citations)
	}
	msg.UpdatedAt = time.Now().UTC()
	m.state.messages[msgID] = msg
	cp := msg
	cp.ToolTraces = append([]protocol.ToolTraceDTO(nil), msg.ToolTraces...)
	cp.Citations = append([]protocol.CitationDTO(nil), msg.Citations...)
	return cp, nil
}

func mergeCitations(existing, incoming []protocol.CitationDTO) []protocol.CitationDTO {
	seenURL := make(map[string]struct{}, len(existing)+len(incoming))
	out := make([]protocol.CitationDTO, 0, len(existing)+len(incoming))
	for _, c := range existing {
		u := strings.TrimSpace(c.URL)
		if u != "" {
			seenURL[u] = struct{}{}
		}
		out = append(out, c)
	}
	for _, c := range incoming {
		u := strings.TrimSpace(c.URL)
		if u != "" {
			if _, ok := seenURL[u]; ok {
				continue
			}
			seenURL[u] = struct{}{}
		}
		if c.Index <= 0 {
			c.Index = len(out) + 1
		}
		out = append(out, c)
	}
	return out
}

func (m *MemoryStore) ClaimToolApprovalForExecutionWithAudit(_ context.Context, userID, approvalID string, audit ToolApprovalDecisionAudit, now time.Time) (ToolApproval, bool, error) {
	return m.transitionPendingApprovalMemory(userID, approvalID, protocol.ToolApprovalExecuting, audit, now)
}

func (m *MemoryStore) CancelToolApprovalWithAudit(_ context.Context, userID, approvalID string, audit ToolApprovalDecisionAudit, now time.Time) (ToolApproval, bool, error) {
	return m.transitionPendingApprovalMemory(userID, approvalID, protocol.ToolApprovalCanceled, audit, now)
}

func (m *MemoryStore) transitionPendingApprovalMemory(userID, approvalID string, targetStatus protocol.ToolApprovalStatus, audit ToolApprovalDecisionAudit, now time.Time) (ToolApproval, bool, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	a, ok := m.state.toolApprovals[strings.TrimSpace(approvalID)]
	if !ok || a.UserID != userID {
		return ToolApproval{}, false, ErrNotFound
	}
	if a.Status != protocol.ToolApprovalPending {
		return cloneToolApproval(a), false, nil
	}
	if !a.ExpiresAt.After(now) {
		a.Status = protocol.ToolApprovalExpired
		if a.DecidedVia == "" {
			a.DecidedVia = "timeout"
		}
		if a.CancelReason == "" {
			a.CancelReason = "expired"
		}
		a.UpdatedAt = now
		m.state.toolApprovals[a.ID] = a
		return cloneToolApproval(a), false, nil
	}
	a.Status = targetStatus
	if audit.SessionID != nil && strings.TrimSpace(*audit.SessionID) != "" {
		v := strings.TrimSpace(*audit.SessionID)
		a.DecidedBySessionID = &v
	}
	if audit.DecidedByMessageID != nil && strings.TrimSpace(*audit.DecidedByMessageID) != "" {
		v := strings.TrimSpace(*audit.DecidedByMessageID)
		a.DecidedByMessageID = &v
	}
	a.DecidedVia = strings.TrimSpace(audit.DecidedVia)
	if targetStatus == protocol.ToolApprovalCanceled {
		a.CancelReason = strings.TrimSpace(audit.CancelReason)
	} else {
		a.CancelReason = ""
	}
	t := now
	a.DecidedAt = &t
	a.UpdatedAt = now
	m.state.toolApprovals[a.ID] = a
	return cloneToolApproval(a), true, nil
}

func (m *MemoryStore) UpsertToolOverflow(_ context.Context, blob ToolOverflowBlob) (ToolOverflowBlob, error) {
	unlock := m.lock()
	defer unlock()

	now := blob.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	content, _ := TruncateUTF8Bytes(blob.Content, ToolOverflowMaxSingleBytes)
	blob.Content = content
	if strings.TrimSpace(blob.RefID) == "" {
		blob.RefID = ComputeOverflowRefID(blob.Content)
	}
	blob.CharCount = utf8.RuneCountInString(blob.Content)
	blob.ByteSize = len(blob.Content)
	blob.CreatedAt = now
	if blob.LastAccessedAt.IsZero() {
		blob.LastAccessedAt = now
	} else {
		blob.LastAccessedAt = blob.LastAccessedAt.UTC()
	}
	if blob.ExpiresAt.IsZero() {
		blob.ExpiresAt = now.Add(ToolOverflowDefaultTTL)
	} else {
		blob.ExpiresAt = blob.ExpiresAt.UTC()
	}

	key := toolOverflowKey(blob.UserID, blob.RefID)
	m.state.toolOverflowBlobs[key] = blob

	// Enforce per-user LRU quota: max 100 blobs and max 20 MiB total bytes (evict oldest last_accessed_at first).
	userBlobs := make([]ToolOverflowBlob, 0)
	var totalBytes int64
	for _, b := range m.state.toolOverflowBlobs {
		if b.UserID == blob.UserID {
			userBlobs = append(userBlobs, b)
			totalBytes += int64(b.ByteSize)
		}
	}
	if len(userBlobs) > ToolOverflowMaxUserCount || totalBytes > ToolOverflowMaxUserBytes {
		sort.Slice(userBlobs, func(i, j int) bool {
			// Never evict the just-inserted blob first unless it's the only one (already capped at 2 MiB < 20 MiB).
			if userBlobs[i].RefID == blob.RefID {
				return false
			}
			if userBlobs[j].RefID == blob.RefID {
				return true
			}
			if !userBlobs[i].LastAccessedAt.Equal(userBlobs[j].LastAccessedAt) {
				return userBlobs[i].LastAccessedAt.Before(userBlobs[j].LastAccessedAt)
			}
			return userBlobs[i].RefID < userBlobs[j].RefID
		})
		count := len(userBlobs)
		for _, cand := range userBlobs {
			if count <= ToolOverflowMaxUserCount && totalBytes <= ToolOverflowMaxUserBytes {
				break
			}
			if cand.RefID == blob.RefID {
				continue
			}
			delete(m.state.toolOverflowBlobs, toolOverflowKey(cand.UserID, cand.RefID))
			count--
			totalBytes -= int64(cand.ByteSize)
		}
	}

	return blob, nil
}

func (m *MemoryStore) GetToolOverflow(_ context.Context, userID, refID string, now time.Time) (ToolOverflowBlob, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	key := toolOverflowKey(userID, strings.TrimSpace(refID))
	blob, ok := m.state.toolOverflowBlobs[key]
	if !ok {
		return ToolOverflowBlob{}, ErrNotFound
	}
	if !blob.ExpiresAt.After(now) {
		delete(m.state.toolOverflowBlobs, key)
		return ToolOverflowBlob{}, ErrNotFound
	}
	blob.LastAccessedAt = now
	m.state.toolOverflowBlobs[key] = blob
	return blob, nil
}

func (m *MemoryStore) DeleteExpiredToolOverflows(_ context.Context, now time.Time, limit int) (int64, int64, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 {
		limit = 500
	}
	due := make([]ToolOverflowBlob, 0)
	for _, b := range m.state.toolOverflowBlobs {
		if !b.ExpiresAt.After(now) {
			due = append(due, b)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].ExpiresAt.Equal(due[j].ExpiresAt) {
			return due[i].ExpiresAt.Before(due[j].ExpiresAt)
		}
		return due[i].RefID < due[j].RefID
	})
	if len(due) > limit {
		due = due[:limit]
	}
	var deleted, freed int64
	for _, b := range due {
		delete(m.state.toolOverflowBlobs, toolOverflowKey(b.UserID, b.RefID))
		deleted++
		freed += int64(b.ByteSize)
	}
	return deleted, freed, nil
}

func (m *MemoryStore) GetToolOverflowStats(_ context.Context) (ToolOverflowStats, error) {
	unlock := m.lock()
	defer unlock()
	var st ToolOverflowStats
	for _, b := range m.state.toolOverflowBlobs {
		st.BlobCount++
		st.TotalBytes += int64(b.ByteSize)
	}
	return st, nil
}
