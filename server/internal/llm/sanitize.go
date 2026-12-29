package llm

import "strings"

// SanitizeProfile identifies the upstream LLM wire-format dialect for pre-flight
// message sanitization (hollow-assistant dropping, orphan tool-result dropping,
// and consecutive-assistant bubble merging).
type SanitizeProfile string

const (
	SanitizeProfileOpenAIChat      SanitizeProfile = "openai_chat"
	SanitizeProfileOpenAIResponses SanitizeProfile = "openai_responses"
	SanitizeProfileAnthropic       SanitizeProfile = "anthropic"
	SanitizeProfileGemini          SanitizeProfile = "gemini"
)

func hasNonEmptyContentParts(parts []ContentPart) bool {
	for _, p := range parts {
		switch p.Type {
		case ContentPartText:
			if strings.TrimSpace(p.Text) != "" {
				return true
			}
		case ContentPartImage, ContentPartDocument:
			if len(p.Data) > 0 {
				return true
			}
		}
	}
	return false
}

func isHollowAssistantMessage(m ChatMessage, profile SanitizeProfile) bool {
	if m.Role != RoleAssistant {
		return false
	}
	if strings.TrimSpace(m.Content) != "" || len(m.ToolCalls) > 0 || hasNonEmptyContentParts(m.Parts) {
		return false
	}
	if profile == SanitizeProfileOpenAIResponses && len(m.ReasoningItems) > 0 {
		for _, ri := range m.ReasoningItems {
			if strings.TrimSpace(ri.EncryptedContent) != "" {
				return false
			}
		}
	}
	return true
}

func cloneChatMessage(m ChatMessage) ChatMessage {
	cp := m
	if len(m.Parts) > 0 {
		cp.Parts = append([]ContentPart(nil), m.Parts...)
	}
	if len(m.ToolCalls) > 0 {
		cp.ToolCalls = append([]ToolCall(nil), m.ToolCalls...)
	}
	if len(m.ReasoningItems) > 0 {
		cp.ReasoningItems = append([]ReasoningItem(nil), m.ReasoningItems...)
	}
	if m.ToolResult != nil {
		tr := *m.ToolResult
		if len(tr.Images) > 0 {
			tr.Images = append([]ContentPart(nil), tr.Images...)
		}
		cp.ToolResult = &tr
	}
	return cp
}

func joinNonEmptyAssistantText(a, b string) string {
	ta := strings.TrimSpace(a)
	tb := strings.TrimSpace(b)
	switch {
	case ta == "":
		return b
	case tb == "":
		return a
	default:
		return a + "\n\n" + b
	}
}

// SanitizeChatMessages prepares a conversation message list for upstream LLM submission:
//  1. Drops hollow RoleAssistant messages (empty text, no parts, no tool calls) to prevent PM-316 400s.
//  2. Drops orphan RoleTool messages whose CallID does not match an active preceding RoleAssistant tool call.
//  3. Merges consecutive RoleAssistant bubbles according to the target provider profile:
//     - Anthropic & Gemini: merges consecutive assistant messages into one turn preserving each bubble's text block + tool calls.
//     - OpenAI Chat: merges consecutive text-only assistant bubbles with "\n\n" and folds preceding text into a following tool_calls assistant message.
//     - OpenAI Responses: keeps distinct non-empty assistant items while relying on buildOpenAIResponsesInput to omit empty output_text.
func SanitizeChatMessages(msgs []ChatMessage, profile SanitizeProfile) []ChatMessage {
	if len(msgs) == 0 {
		return nil
	}

	// Pass 1: Remove hollow assistant messages, orphan RoleTool messages, and back-prune
	// dangling assistant tool_calls that have no matching RoleTool result in the immediate tool block.
	cleaned := make([]ChatMessage, 0, len(msgs))
	var openToolCallIDs map[string]bool
	var matchedToolCallIDs map[string]bool
	openAssistantIdx := -1

	finalizeOpenAssistant := func() {
		if openAssistantIdx < 0 || openAssistantIdx >= len(cleaned) {
			openAssistantIdx = -1
			openToolCallIDs = nil
			matchedToolCallIDs = nil
			return
		}
		asst := &cleaned[openAssistantIdx]
		if len(asst.ToolCalls) > 0 && (len(openToolCallIDs) > 0 || len(matchedToolCallIDs) != len(asst.ToolCalls)) {
			kept := make([]ToolCall, 0, len(asst.ToolCalls))
			seenKept := make(map[string]bool, len(matchedToolCallIDs))
			for _, tc := range asst.ToolCalls {
				id := strings.TrimSpace(tc.ID)
				if id != "" && matchedToolCallIDs[id] && !seenKept[id] {
					seenKept[id] = true
					kept = append(kept, tc)
				}
			}
			asst.ToolCalls = kept
			if isHollowAssistantMessage(*asst, profile) {
				cleaned = append(cleaned[:openAssistantIdx], cleaned[openAssistantIdx+1:]...)
			}
		}
		openAssistantIdx = -1
		openToolCallIDs = nil
		matchedToolCallIDs = nil
	}

	for _, raw := range msgs {
		switch raw.Role {
		case RoleAssistant:
			if isHollowAssistantMessage(raw, profile) {
				continue
			}
			finalizeOpenAssistant()
			m := cloneChatMessage(raw)
			if len(m.ToolCalls) > 0 {
				openToolCallIDs = make(map[string]bool, len(m.ToolCalls))
				matchedToolCallIDs = make(map[string]bool, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					if id := strings.TrimSpace(tc.ID); id != "" {
						openToolCallIDs[id] = true
					}
				}
				openAssistantIdx = len(cleaned)
			}
			cleaned = append(cleaned, m)

		case RoleTool:
			if raw.ToolResult == nil {
				continue
			}
			callID := strings.TrimSpace(raw.ToolResult.CallID)
			if callID == "" || !openToolCallIDs[callID] {
				continue
			}
			delete(openToolCallIDs, callID)
			if matchedToolCallIDs == nil {
				matchedToolCallIDs = make(map[string]bool)
			}
			matchedToolCallIDs[callID] = true
			cleaned = append(cleaned, cloneChatMessage(raw))

		default:
			finalizeOpenAssistant()
			cleaned = append(cleaned, cloneChatMessage(raw))
		}
	}
	finalizeOpenAssistant()

	if profile == SanitizeProfileOpenAIResponses || len(cleaned) <= 1 {
		return cleaned
	}

	// Pass 2: Merge consecutive RoleAssistant messages for OpenAI Chat, Anthropic, and Gemini.
	out := make([]ChatMessage, 0, len(cleaned))
	for _, m := range cleaned {
		if m.Role == RoleAssistant && len(out) > 0 && out[len(out)-1].Role == RoleAssistant {
			prev := &out[len(out)-1]
			switch profile {
			case SanitizeProfileAnthropic, SanitizeProfileGemini:
				if len(prev.Parts) == 0 && strings.TrimSpace(prev.Content) != "" {
					prev.Parts = []ContentPart{{Type: ContentPartText, Text: prev.Content}}
				}
				if len(m.Parts) > 0 {
					for _, p := range m.Parts {
						if p.Type == ContentPartText && strings.TrimSpace(p.Text) == "" {
							continue
						}
						prev.Parts = append(prev.Parts, p)
					}
				} else if strings.TrimSpace(m.Content) != "" {
					prev.Parts = append(prev.Parts, ContentPart{Type: ContentPartText, Text: m.Content})
				}
				prev.Content = joinNonEmptyAssistantText(prev.Content, m.CombinedText())
				if len(m.ToolCalls) > 0 {
					prev.ToolCalls = append(prev.ToolCalls, m.ToolCalls...)
				}
				if len(m.ReasoningItems) > 0 {
					prev.ReasoningItems = append(prev.ReasoningItems, m.ReasoningItems...)
				}
			case SanitizeProfileOpenAIChat:
				prev.Content = joinNonEmptyAssistantText(prev.CombinedText(), m.CombinedText())
				prev.Parts = nil
				if len(m.ToolCalls) > 0 {
					prev.ToolCalls = append(prev.ToolCalls, m.ToolCalls...)
				}
				if len(m.ReasoningItems) > 0 {
					prev.ReasoningItems = append(prev.ReasoningItems, m.ReasoningItems...)
				}
			}
			continue
		}
		out = append(out, m)
	}
	return out
}
