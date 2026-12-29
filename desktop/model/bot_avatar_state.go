package model

import (
	"strconv"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// BotFeedbackKind identifies a transient post-turn expression pulse on a 3D Bot avatar.
type BotFeedbackKind uint8

const (
	BotFeedbackNone      BotFeedbackKind = 0
	BotFeedbackCompleted BotFeedbackKind = 1
	BotFeedbackError     BotFeedbackKind = 2
)

const (
	// DefaultFeedbackCompletedDuration is the V5.10 duration of the happy smile-eye bounce (850ms).
	DefaultFeedbackCompletedDuration = 850 * time.Millisecond
	// DefaultFeedbackErrorDuration is the V5.10 duration of the gentle half-lid head-shake (1000ms).
	DefaultFeedbackErrorDuration = 1000 * time.Millisecond
	// ReduceMotionFeedbackDuration is the V5.10 §五 static feedback display window (600ms) under ReduceMotion.
	ReduceMotionFeedbackDuration = 600 * time.Millisecond
)

// BotFeedbackPulse carries a single transient feedback expression pulse for a Bot.
type BotFeedbackPulse struct {
	Kind      BotFeedbackKind
	StartedAt time.Time
	Until     time.Time
	Seq       uint64
}

// RecordToolStart marks a tool call active on this run stream for 3D Bot avatar Working state.
// Strictly isolated from V2.11 Shimmer: NEVER mutates StatusText or ToolStatus (V2.11 AC #13).
func (r *ActiveRunStream) RecordToolStart(callID string, dispatch func(func())) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.terminal {
		r.mu.Unlock()
		return
	}
	if r.activeToolCallIDs == nil {
		r.activeToolCallIDs = make(map[string]bool)
	}
	key := strings.TrimSpace(callID)
	if key == "" {
		r.anonToolSeq++
		key = "_anon_" + strconv.FormatUint(r.anonToolSeq, 10)
	}
	r.activeToolCallIDs[key] = true
	r.mu.Unlock()
	if dispatch != nil && r.ActiveToolCalls != nil {
		dispatch(func() {
			r.ActiveToolCalls.Set(r.ActiveToolCallCount())
		})
	}
}

// RecordToolEnd marks a tool call completed on this run stream for 3D Bot avatar Working state.
// Strictly isolated from V2.11 Shimmer: NEVER mutates StatusText or ToolStatus (V2.11 AC #13).
func (r *ActiveRunStream) RecordToolEnd(callID string, dispatch func(func())) {
	if r == nil {
		return
	}
	r.mu.Lock()
	key := strings.TrimSpace(callID)
	if key != "" && r.activeToolCallIDs != nil {
		delete(r.activeToolCallIDs, key)
	} else if len(r.activeToolCallIDs) > 0 {
		for k := range r.activeToolCallIDs {
			delete(r.activeToolCallIDs, k)
			break
		}
	}
	r.mu.Unlock()
	if dispatch != nil && r.ActiveToolCalls != nil {
		dispatch(func() {
			r.ActiveToolCalls.Set(r.ActiveToolCallCount())
		})
	}
}

// ClearActiveToolCalls resets all tracked tool calls when a run terminates.
func (r *ActiveRunStream) ClearActiveToolCalls(dispatch func(func())) {
	if r == nil {
		return
	}
	r.mu.Lock()
	had := len(r.activeToolCallIDs) > 0
	if had {
		clear(r.activeToolCallIDs)
	}
	r.mu.Unlock()
	if had && dispatch != nil && r.ActiveToolCalls != nil {
		dispatch(func() {
			r.ActiveToolCalls.Set(r.ActiveToolCallCount())
		})
	}
}

// ActiveToolCallCount returns the number of currently executing tool calls on this stream.
func (r *ActiveRunStream) ActiveToolCallCount() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	n := len(r.activeToolCallIDs)
	r.mu.RUnlock()
	return n
}

// HasPendingUserInteraction reports whether any message in msgs contains an unresolved
// write-approval card or ask_user_question card.
func HasPendingUserInteraction(msgs []protocol.MessageDTO) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Status == protocol.MessageStatusSuperseded {
			continue
		}
		for _, a := range m.Approvals {
			if a.Status == protocol.ToolApprovalPending {
				return true
			}
		}
		for _, q := range m.Questions {
			if q.Status == protocol.ToolQuestionPending {
				return true
			}
		}
	}
	return false
}

func cloneBotFeedbackMap(src map[string]BotFeedbackPulse) map[string]BotFeedbackPulse {
	out := make(map[string]BotFeedbackPulse, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// SetBotWaitingUser sets whether botID currently has a pending approval or question card.
func (s *AppState) SetBotWaitingUser(botID string, waiting bool) {
	if s == nil || botID == "" {
		return
	}
	s.mu.Lock()
	if s.waitingUserBots == nil {
		s.waitingUserBots = make(map[string]bool)
	}
	prev := s.waitingUserBots[botID]
	if prev == waiting {
		s.mu.Unlock()
		return
	}
	if waiting {
		s.waitingUserBots[botID] = true
	} else {
		delete(s.waitingUserBots, botID)
	}
	snap := copyBoolMap(s.waitingUserBots)
	s.mu.Unlock()
	s.dispatch(func() {
		if s.BotWaitingUserIDs != nil {
			s.BotWaitingUserIDs.Set(snap)
		}
	})
}

// SyncBotWaitingUserFromMessages recomputes botID's waiting-user status from its message slice.
func (s *AppState) SyncBotWaitingUserFromMessages(botID string, msgs []protocol.MessageDTO) {
	if s == nil || botID == "" {
		return
	}
	s.SetBotWaitingUser(botID, HasPendingUserInteraction(msgs))
}

// TriggerBotFeedback publishes a transient Completed (850ms) or Error (1000ms) expression pulse for botID.
// User-initiated stops (SSEEventStopped) must NOT call this with BotFeedbackError.
func (s *AppState) TriggerBotFeedback(botID string, kind BotFeedbackKind) {
	if s == nil || botID == "" || kind == BotFeedbackNone {
		return
	}
	now := time.Now()
	dur := DefaultFeedbackCompletedDuration
	if kind == BotFeedbackError {
		dur = DefaultFeedbackErrorDuration
	}
	s.mu.Lock()
	if s.botFeedbackPulses == nil {
		s.botFeedbackPulses = make(map[string]BotFeedbackPulse)
	}
	s.botFeedbackSeq++
	s.botFeedbackPulses[botID] = BotFeedbackPulse{
		Kind:      kind,
		StartedAt: now,
		Until:     now.Add(dur),
		Seq:       s.botFeedbackSeq,
	}
	snap := cloneBotFeedbackMap(s.botFeedbackPulses)
	s.mu.Unlock()
	s.dispatch(func() {
		if s.BotFeedback != nil {
			s.BotFeedback.Set(snap)
		}
	})
}

// ClearBotFeedback clears any active transient feedback pulse for botID (e.g., when a new run starts or stops).
func (s *AppState) ClearBotFeedback(botID string) {
	if s == nil || botID == "" {
		return
	}
	s.mu.Lock()
	if _, ok := s.botFeedbackPulses[botID]; !ok {
		s.mu.Unlock()
		return
	}
	delete(s.botFeedbackPulses, botID)
	snap := cloneBotFeedbackMap(s.botFeedbackPulses)
	s.mu.Unlock()
	s.dispatch(func() {
		if s.BotFeedback != nil {
			s.BotFeedback.Set(snap)
		}
	})
}

// ClearBotAvatarState removes waiting-user and transient feedback state for a single deleted bot.
func (s *AppState) ClearBotAvatarState(botID string) {
	if s == nil || botID == "" {
		return
	}
	s.mu.Lock()
	_, hadWait := s.waitingUserBots[botID]
	_, hadFB := s.botFeedbackPulses[botID]
	if hadWait {
		delete(s.waitingUserBots, botID)
	}
	if hadFB {
		delete(s.botFeedbackPulses, botID)
	}
	var waitSnap map[string]bool
	var fbSnap map[string]BotFeedbackPulse
	if hadWait {
		waitSnap = copyBoolMap(s.waitingUserBots)
	}
	if hadFB {
		fbSnap = cloneBotFeedbackMap(s.botFeedbackPulses)
	}
	s.mu.Unlock()
	if hadWait || hadFB {
		s.dispatch(func() {
			if hadWait && s.BotWaitingUserIDs != nil {
				s.BotWaitingUserIDs.Set(waitSnap)
			}
			if hadFB && s.BotFeedback != nil {
				s.BotFeedback.Set(fbSnap)
			}
		})
	}
}

// ClearAllBotAvatarStates resets waiting-user and feedback maps on logout / account switch.
func (s *AppState) ClearAllBotAvatarStates() {
	if s == nil {
		return
	}
	s.mu.Lock()
	hadWait := len(s.waitingUserBots) > 0
	hadFB := len(s.botFeedbackPulses) > 0
	s.waitingUserBots = make(map[string]bool)
	s.botFeedbackPulses = make(map[string]BotFeedbackPulse)
	s.mu.Unlock()
	if hadWait || hadFB {
		s.dispatch(func() {
			if s.BotWaitingUserIDs != nil {
				s.BotWaitingUserIDs.Set(map[string]bool{})
			}
			if s.BotFeedback != nil {
				s.BotFeedback.Set(map[string]BotFeedbackPulse{})
			}
		})
	}
}
