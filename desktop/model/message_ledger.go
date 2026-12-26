package model

import (
	"sync"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// MessageLedger is the single authoritative per-bot message timeline state holder on desktop
// (docs/arch/v2.5.md §5.2.2).
//
// Invariants enforced:
//  1. Metadata patches (unread, pin, preview, bot_updated) never touch MessageLedger.
//  2. Authoritative HTTP snapshots (ListMessages) cannot delete locally observed live messages
//     without an explicit deletion/replacement voucher (tombstone or pendingReplacement); otherwise
//     VanishGuard preserves them and notifies the diagnostic callback.
//  3. While a message is actively streaming (streamingMsgID), HTTP snapshot refreshes may enrich
//     non-text fields (approvals, questions, UI blocks, todos) but never overwrite or truncate its
//     live streamed Content.
type MessageLedger struct {
	mu              sync.Mutex
	bots            map[string]*botLedger
	nowFn           func() time.Time
	onVanishGuarded func(botID string, preservedIDs []string)
}

type botLedger struct {
	messages           []protocol.MessageDTO
	lastLiveWriteAt    time.Time
	tombstones         map[string]time.Time
	pendingReplacement map[string]string
	streamingMsgID     string
}

func NewMessageLedger() *MessageLedger {
	return &MessageLedger{
		bots:  make(map[string]*botLedger),
		nowFn: time.Now,
	}
}

func (l *MessageLedger) SetNowFunc(fn func() time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	if fn == nil {
		l.nowFn = time.Now
	} else {
		l.nowFn = fn
	}
	l.mu.Unlock()
}

func (l *MessageLedger) SetOnVanishGuarded(fn func(botID string, preservedIDs []string)) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.onVanishGuarded = fn
	l.mu.Unlock()
}

func (l *MessageLedger) now() time.Time {
	if l.nowFn != nil {
		return l.nowFn()
	}
	return time.Now()
}

func (l *MessageLedger) ensureBotLocked(botID string) *botLedger {
	if l.bots == nil {
		l.bots = make(map[string]*botLedger)
	}
	b, ok := l.bots[botID]
	if !ok {
		b = &botLedger{
			tombstones:         make(map[string]time.Time),
			pendingReplacement: make(map[string]string),
		}
		l.bots[botID] = b
	}
	return b
}

// Snapshot returns a shallow copy of the current authoritative timeline for botID.
func (l *MessageLedger) Snapshot(botID string) []protocol.MessageDTO {
	if l == nil || botID == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.bots[botID]
	if !ok || len(b.messages) == 0 {
		return nil
	}
	return append([]protocol.MessageDTO(nil), b.messages...)
}

// ReplaceSnapshot replaces botID's stored message slice directly without touching live-write
// timestamps or deletion vouchers (used to keep legacy cachedBotMessages callers aligned).
func (l *MessageLedger) ReplaceSnapshot(botID string, msgs []protocol.MessageDTO) {
	if l == nil || botID == "" {
		return
	}
	l.mu.Lock()
	b := l.ensureBotLocked(botID)
	b.messages = append([]protocol.MessageDTO(nil), msgs...)
	l.mu.Unlock()
}

// SetHydratedCache seeds botID's timeline from local SQLite cache if no live messages are loaded yet.
func (l *MessageLedger) SetHydratedCache(botID string, cached []protocol.MessageDTO) []protocol.MessageDTO {
	if l == nil || botID == "" {
		return append([]protocol.MessageDTO(nil), cached...)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.ensureBotLocked(botID)
	if len(b.messages) == 0 {
		b.messages = mergeMessagesBySeq(nil, cached)
	} else {
		b.messages = mergeMessagesBySeq(b.messages, cached)
	}
	return append([]protocol.MessageDTO(nil), b.messages...)
}

// SetStreamingMessage records msgID as the active streaming assistant bubble for botID.
func (l *MessageLedger) SetStreamingMessage(botID, msgID string) {
	if l == nil || botID == "" || msgID == "" {
		return
	}
	l.mu.Lock()
	b := l.ensureBotLocked(botID)
	b.streamingMsgID = msgID
	l.mu.Unlock()
}

// ClearStreamingMessage clears streaming ownership when the run finishes or stops.
func (l *MessageLedger) ClearStreamingMessage(botID, msgID string) {
	if l == nil || botID == "" {
		return
	}
	l.mu.Lock()
	if b, ok := l.bots[botID]; ok {
		if msgID == "" || b.streamingMsgID == msgID {
			b.streamingMsgID = ""
		}
	}
	l.mu.Unlock()
}

// ApplyStreamDelta updates the streaming message content monotonically and advances lastLiveWriteAt.
func (l *MessageLedger) ApplyStreamDelta(botID, msgID, fullContent string) []protocol.MessageDTO {
	if l == nil || botID == "" || msgID == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.ensureBotLocked(botID)
	b.streamingMsgID = msgID
	b.lastLiveWriteAt = l.now()
	for i := range b.messages {
		if b.messages[i].ID == msgID {
			if len(fullContent) >= len(b.messages[i].Content) {
				b.messages[i].Content = fullContent
			}
			break
		}
	}
	return append([]protocol.MessageDTO(nil), b.messages...)
}

// ApplyLiveWrite merges real-time messages (send, retry, SSE message_created, done, sync upsert)
// and advances lastLiveWriteAt so stale HTTP snapshots cannot erase them.
func (l *MessageLedger) ApplyLiveWrite(botID string, incoming ...protocol.MessageDTO) []protocol.MessageDTO {
	if l == nil || botID == "" {
		return mergeMessagesBySeq(nil, incoming)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.ensureBotLocked(botID)
	now := l.now()
	if len(incoming) > 0 {
		b.lastLiveWriteAt = now
		localByID := make(map[string]protocol.MessageDTO, len(b.messages))
		for _, m := range b.messages {
			if m.ID != "" {
				localByID[m.ID] = m
			}
		}
		enriched := make([]protocol.MessageDTO, len(incoming))
		for i, inc := range incoming {
			if inc.ID != "" {
				delete(b.tombstones, inc.ID)
				if lm, ok := localByID[inc.ID]; ok {
					inc.Approvals = mergeApprovalSnapshots(inc.Approvals, lm.Approvals)
					inc.Questions = mergeQuestionSnapshots(inc.Questions, lm.Questions)
					inc.UIBlocks = mergeUIBlockSnapshots(inc.UIBlocks, lm.UIBlocks)
					if inc.Status == protocol.MessageStatusStreaming && len(lm.Content) > len(inc.Content) {
						inc.Content = lm.Content
					}
					if inc.Status == protocol.MessageStatusStreaming && len(lm.TodoItems) > len(inc.TodoItems) {
						inc.TodoItems = append([]protocol.TodoItemDTO(nil), lm.TodoItems...)
					}
				}
				if b.streamingMsgID == inc.ID && inc.Status != protocol.MessageStatusStreaming {
					b.streamingMsgID = ""
				}
			}
			enriched[i] = inc
		}
		b.messages = mergeMessagesBySeq(b.messages, enriched)
	}
	return append([]protocol.MessageDTO(nil), b.messages...)
}

// MarkTombstone records an explicit deletion voucher for msgID (e.g. empty-cancel, SyncOpDelete)
// and removes it from the bot's timeline.
func (l *MessageLedger) MarkTombstone(botID, msgID string) []protocol.MessageDTO {
	if l == nil || msgID == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if botID != "" {
		b := l.ensureBotLocked(botID)
		b.tombstones[msgID] = now
		b.lastLiveWriteAt = now
		if b.streamingMsgID == msgID {
			b.streamingMsgID = ""
		}
		b.messages = removeMessageByID(b.messages, msgID)
		return append([]protocol.MessageDTO(nil), b.messages...)
	}
	// Wildcard removal across all bots when botID is unknown (e.g. SyncEntityMessage delete).
	for _, b := range l.bots {
		b.tombstones[msgID] = now
		if b.streamingMsgID == msgID {
			b.streamingMsgID = ""
		}
		b.messages = removeMessageByID(b.messages, msgID)
	}
	return nil
}

// MarkPendingReplacement records a retry/supersede replacement voucher from oldMsgID -> newMsgID.
func (l *MessageLedger) MarkPendingReplacement(botID, oldMsgID, newMsgID string) {
	if l == nil || botID == "" || oldMsgID == "" || newMsgID == "" {
		return
	}
	l.mu.Lock()
	b := l.ensureBotLocked(botID)
	b.pendingReplacement[oldMsgID] = newMsgID
	l.mu.Unlock()
}

// PatchMessage mutates a message in-place (approvals, questions, UIBlocks, TodoItems, failed fallback)
// without removing or clobbering any other message in the ledger.
func (l *MessageLedger) PatchMessage(botID, msgID string, fn func(*protocol.MessageDTO) bool) ([]protocol.MessageDTO, *protocol.MessageDTO) {
	if l == nil || botID == "" || msgID == "" || fn == nil {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.bots[botID]
	if !ok || len(b.messages) == 0 {
		return nil, nil
	}
	idx := -1
	for i := range b.messages {
		if b.messages[i].ID == msgID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, nil
	}
	cp := b.messages[idx]
	if !fn(&cp) {
		return nil, nil
	}
	next := append([]protocol.MessageDTO(nil), b.messages...)
	next[idx] = cp
	b.messages = next
	patched := cp
	return append([]protocol.MessageDTO(nil), b.messages...), &patched
}

// ApplyOlderPage merges an older pagination slice into the ledger while keeping all live messages intact.
func (l *MessageLedger) ApplyOlderPage(botID string, older []protocol.MessageDTO) []protocol.MessageDTO {
	if l == nil || botID == "" {
		return mergeMessagesBySeq(older, nil)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.ensureBotLocked(botID)
	filtered := make([]protocol.MessageDTO, 0, len(older))
	for _, m := range older {
		if _, tomb := b.tombstones[m.ID]; tomb {
			continue
		}
		filtered = append(filtered, m)
	}
	b.messages = mergeMessagesBySeq(filtered, b.messages)
	return append([]protocol.MessageDTO(nil), b.messages...)
}

// ApplyAuthoritativeFetch reconciles an HTTP ListMessages snapshot fetched starting at fetchStartedAt.
//   - Protects streaming message Content from being overwritten or truncated by stale snapshots while
//     still merging server non-text metadata (Approvals, Questions, UIBlocks, TodoItems).
//   - Drops messages tombstoned after fetchStartedAt so deleted placeholders never resurrect.
//   - Runs VanishGuard: any locally known message missing from serverMsgs without an explicit
//     voucher (tombstone, pendingReplacement, or natural pagination before serverMsgs's oldest seq)
//     when a live write occurred at/after fetchStartedAt or belongs to an active run is preserved,
//     and onVanishGuarded is invoked so Rearview records ledger!.
func (l *MessageLedger) ApplyAuthoritativeFetch(
	botID string,
	serverMsgs []protocol.MessageDTO,
	fetchStartedAt time.Time,
	activeUserID, activeAsstID, liveStreamText string,
) ([]protocol.MessageDTO, []string) {
	if l == nil || botID == "" {
		return append([]protocol.MessageDTO(nil), serverMsgs...), nil
	}

	l.mu.Lock()
	b := l.ensureBotLocked(botID)
	localMsgs := append([]protocol.MessageDTO(nil), b.messages...)
	streamID := b.streamingMsgID
	if activeAsstID != "" {
		streamID = activeAsstID
	}

	localByID := make(map[string]protocol.MessageDTO, len(localMsgs))
	for _, m := range localMsgs {
		if m.ID != "" {
			localByID[m.ID] = m
		}
	}

	// Build filtered server snapshot with streaming-content protection & metadata preservation.
	merged := make([]protocol.MessageDTO, 0, len(serverMsgs))
	serverHasID := make(map[string]bool, len(serverMsgs))
	var minServerSeq int64
	hasServerSeq := false

	for _, sm := range serverMsgs {
		if sm.ID != "" {
			if tombAt, isTomb := b.tombstones[sm.ID]; isTomb {
				if fetchStartedAt.IsZero() || !fetchStartedAt.After(tombAt) {
					continue
				}
			}
			serverHasID[sm.ID] = true
		}
		if sm.Seq > 0 && (!hasServerSeq || sm.Seq < minServerSeq) {
			minServerSeq = sm.Seq
			hasServerSeq = true
		}
		if lm, ok := localByID[sm.ID]; ok {
			sm.Approvals = mergeApprovalSnapshots(sm.Approvals, lm.Approvals)
			sm.Questions = mergeQuestionSnapshots(sm.Questions, lm.Questions)
			sm.UIBlocks = mergeUIBlockSnapshots(sm.UIBlocks, lm.UIBlocks)

			isStreamingTarget := sm.Status == protocol.MessageStatusStreaming ||
				(streamID != "" && sm.ID == streamID && lm.Status == protocol.MessageStatusStreaming)
			if isStreamingTarget {
				if len(lm.TodoItems) > len(sm.TodoItems) || (len(sm.TodoItems) == 0 && len(lm.TodoItems) > 0) {
					sm.TodoItems = append([]protocol.TodoItemDTO(nil), lm.TodoItems...)
				}
				// Streaming message Content is owned by SSE deltas; never let an older snapshot clobber it.
				if len(lm.Content) > len(sm.Content) {
					sm.Content = lm.Content
				}
				if streamID != "" && sm.ID == streamID && len(liveStreamText) > len(sm.Content) {
					sm.Content = liveStreamText
				}
			}
		}
		merged = append(merged, sm)
	}

	// VanishGuard: check every locally held message absent from serverMsgs.
	var preserved []protocol.MessageDTO
	var vanishedIDs []string
	liveWriteRaced := !b.lastLiveWriteAt.IsZero() && (fetchStartedAt.IsZero() || !fetchStartedAt.After(b.lastLiveWriteAt))

	for _, lm := range localMsgs {
		if lm.ID == "" || serverHasID[lm.ID] {
			continue
		}
		// Voucher 1: explicit tombstone.
		if _, isTomb := b.tombstones[lm.ID]; isTomb {
			continue
		}
		// Voucher 2: superseded/replaced by a retry message already present on server.
		if replID, hasRepl := b.pendingReplacement[lm.ID]; hasRepl && serverHasID[replID] {
			continue
		}
		// Voucher 3: strictly older than the fetched page window (normal scroll/jump windowing).
		isActive := (activeUserID != "" && lm.ID == activeUserID) ||
			(activeAsstID != "" && lm.ID == activeAsstID) ||
			(streamID != "" && lm.ID == streamID)
		if !isActive && hasServerSeq && lm.Seq > 0 && lm.Seq < minServerSeq {
			continue
		}
		// Otherwise: either an active run message, or a live write raced with fetchStartedAt,
		// or an unvouched disappearance at/above the current window -> VanishGuard preserves it!
		if isActive || liveWriteRaced || (!hasServerSeq && !b.lastLiveWriteAt.IsZero()) || (hasServerSeq && lm.Seq >= minServerSeq) {
			cp := lm
			if streamID != "" && cp.ID == streamID && len(liveStreamText) > len(cp.Content) {
				cp.Content = liveStreamText
			}
			preserved = append(preserved, cp)
			vanishedIDs = append(vanishedIDs, cp.ID)
		}
	}

	if len(preserved) > 0 {
		merged = mergeMessagesBySeq(merged, preserved)
	}
	b.messages = merged
	cb := l.onVanishGuarded
	out := append([]protocol.MessageDTO(nil), b.messages...)
	l.mu.Unlock()

	if len(vanishedIDs) > 0 && cb != nil {
		cb(botID, vanishedIDs)
	}
	return out, vanishedIDs
}

// ResetBot clears the ledger for a single bot (e.g. bot deleted).
func (l *MessageLedger) ResetBot(botID string) {
	if l == nil || botID == "" {
		return
	}
	l.mu.Lock()
	delete(l.bots, botID)
	l.mu.Unlock()
}

// ResetAll clears all per-bot timelines (e.g. logout / account switch).
func (l *MessageLedger) ResetAll() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.bots = make(map[string]*botLedger)
	l.mu.Unlock()
}
