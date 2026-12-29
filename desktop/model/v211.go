package model

import (
	"sort"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// DefaultPostBubbleDebounce is the V2.11 silence window after a message_bubble when
	// HasMoreToolWork is false before showing neutral "思考中…".
	DefaultPostBubbleDebounce = 250 * time.Millisecond

	// DefaultMinStatusDwell is the V2.11 minimum dwell duration for an explicit <fairy_status>
	// line before consecutive <fairy_status> updates replace it.
	DefaultMinStatusDwell = 800 * time.Millisecond
)

// TurnFailureKind distinguishes mid-turn failure vs mid-turn user stop after >=1 bubbles arrived.
type TurnFailureKind string

const (
	TurnFailureError   TurnFailureKind = "error"
	TurnFailureStopped TurnFailureKind = "stopped"
)

// TurnFailureInfo represents a single group-level error/stop state for a user turn that
// already delivered at least one visible assistant bubble before terminating.
type TurnFailureInfo struct {
	BotID                string
	UserMsgID            string
	RunID                string
	Kind                 TurnFailureKind
	Message              string
	PreservedBubbleCount int
	Retryable            bool
	RecordedAt           time.Time
}

// CloneTurnFailureMap creates a shallow copy of a userMsgID -> TurnFailureInfo map.
func CloneTurnFailureMap(src map[string]TurnFailureInfo) map[string]TurnFailureInfo {
	out := make(map[string]TurnFailureInfo, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// IsEmptyLazyCarrier reports whether msg is a V2.11 lazy carrier assistant message with no
// visible body text (used solely to host approval/question/UIBlock/todo cards).
func IsEmptyLazyCarrier(m protocol.MessageDTO) bool {
	return m.Role == protocol.MessageRoleAssistant && m.IsCarrier && !HasVisibleBodyText(m.Content)
}

// QuickChatTurnMessages returns all non-superseded assistant messages belonging to a QuickChat
// turn, ordered deterministically by (Seq, BubbleIndex, CreatedAt).
func QuickChatTurnMessages(msgs []protocol.MessageDTO, userMsgID, runID, legacyAsstID string) []protocol.MessageDTO {
	if len(msgs) == 0 {
		return nil
	}
	var out []protocol.MessageDTO
	for _, m := range msgs {
		if m.Role != protocol.MessageRoleAssistant || m.Status == protocol.MessageStatusSuperseded {
			continue
		}
		matched := false
		if runID != "" && m.RunID != nil && *m.RunID == runID {
			matched = true
		} else if userMsgID != "" && m.ParentUserMessageID != nil && *m.ParentUserMessageID == userMsgID {
			matched = true
		} else if legacyAsstID != "" && m.ID == legacyAsstID {
			matched = true
		}
		if matched {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		if out[i].BubbleIndex != out[j].BubbleIndex {
			return out[i].BubbleIndex < out[j].BubbleIndex
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// QuickChatTurnBubbles returns the ordered visible assistant text bubbles for a QuickChat turn
// (excluding empty lazy carriers and superseded messages).
func QuickChatTurnBubbles(msgs []protocol.MessageDTO, userMsgID, runID, legacyAsstID string) []protocol.MessageDTO {
	all := QuickChatTurnMessages(msgs, userMsgID, runID, legacyAsstID)
	if len(all) == 0 {
		return nil
	}
	out := make([]protocol.MessageDTO, 0, len(all))
	for _, m := range all {
		if IsEmptyLazyCarrier(m) {
			continue
		}
		if !HasVisibleBodyText(m.Content) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// QuickChatTurnCards aggregates pending/settled approvals and clarification questions across
// all assistant messages (including lazy carriers) belonging to a QuickChat turn.
func QuickChatTurnCards(msgs []protocol.MessageDTO, userMsgID, runID, legacyAsstID string) ([]protocol.ToolApprovalDTO, []protocol.ToolQuestionDTO) {
	all := QuickChatTurnMessages(msgs, userMsgID, runID, legacyAsstID)
	if len(all) == 0 {
		return nil, nil
	}
	var approvals []protocol.ToolApprovalDTO
	var questions []protocol.ToolQuestionDTO
	seenA := make(map[string]bool)
	seenQ := make(map[string]bool)
	for _, m := range all {
		for _, a := range m.Approvals {
			if a.ID != "" && !seenA[a.ID] {
				seenA[a.ID] = true
				approvals = append(approvals, a)
			}
		}
		for _, q := range m.Questions {
			if q.ID != "" && !seenQ[q.ID] {
				seenQ[q.ID] = true
				questions = append(questions, q)
			}
		}
	}
	return approvals, questions
}

// LatestVisibleBubbleContent returns the content of the last visible assistant bubble in bubbles.
func LatestVisibleBubbleContent(bubbles []protocol.MessageDTO) string {
	for i := len(bubbles) - 1; i >= 0; i-- {
		if IsEmptyLazyCarrier(bubbles[i]) {
			continue
		}
		if HasVisibleBodyText(bubbles[i].Content) {
			return strings.TrimSpace(StripHiddenProtocolTags(bubbles[i].Content))
		}
	}
	return ""
}
