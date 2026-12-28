package context

import (
	"strings"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
)

// RenderUserMessageWithTurnContext deterministically renders a user message combined with
// its immutable persisted MessageTurnContext snapshot.
// When all three context blocks are empty, rawContent is returned untouched.
func RenderUserMessageWithTurnContext(rawContent string, tc store.MessageTurnContext) string {
	mem := strings.TrimSpace(tc.MemoryBlock)
	dyn := strings.TrimSpace(tc.DynamicBlock)
	att := strings.TrimSpace(tc.AttachmentBlock)
	if mem == "" && dyn == "" && att == "" {
		return rawContent
	}
	parts := make([]string, 0, 4)
	if mem != "" {
		parts = append(parts, mem)
	}
	if dyn != "" {
		parts = append(parts, dyn)
	}
	if att != "" {
		parts = append(parts, att)
	}
	if trimmedRaw := strings.TrimSpace(rawContent); trimmedRaw != "" {
		parts = append(parts, trimmedRaw)
	}
	return strings.Join(parts, "\n\n")
}

// buildTurnContextPrefix returns the joined immutable prefix blocks (memory, dynamic, attachment)
// without the raw user message content.
func buildTurnContextPrefix(tc store.MessageTurnContext) string {
	parts := make([]string, 0, 3)
	if s := strings.TrimSpace(tc.MemoryBlock); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(tc.DynamicBlock); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(tc.AttachmentBlock); s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, "\n\n")
}

// ApplyTurnContextToChatMessage prepends the immutable turn context blocks (and optional single-turn
// ephemeral block, which is never persisted) onto a user ChatMessage while preserving any image Parts.
func ApplyTurnContextToChatMessage(msg llm.ChatMessage, tc store.MessageTurnContext, ephemeralBlock string) llm.ChatMessage {
	prefixParts := make([]string, 0, 4)
	if p := buildTurnContextPrefix(tc); p != "" {
		prefixParts = append(prefixParts, p)
	}
	if eph := strings.TrimSpace(ephemeralBlock); eph != "" {
		prefixParts = append(prefixParts, eph)
	}
	if len(prefixParts) == 0 {
		return msg
	}
	combinedPrefix := strings.Join(prefixParts, "\n\n")

	out := msg
	if len(out.Parts) == 0 {
		if trimmed := strings.TrimSpace(out.Content); trimmed != "" {
			out.Content = combinedPrefix + "\n\n" + trimmed
		} else {
			out.Content = combinedPrefix
		}
		return out
	}

	updatedParts := make([]llm.ContentPart, 0, len(out.Parts)+1)
	if out.Parts[0].Type == llm.ContentPartText {
		merged := combinedPrefix
		if trimmed := strings.TrimSpace(out.Parts[0].Text); trimmed != "" {
			merged = combinedPrefix + "\n\n" + trimmed
		}
		updatedParts = append(updatedParts, llm.ContentPart{Type: llm.ContentPartText, Text: merged})
		updatedParts = append(updatedParts, out.Parts[1:]...)
		out.Content = merged
	} else {
		updatedParts = append(updatedParts, llm.ContentPart{Type: llm.ContentPartText, Text: combinedPrefix})
		updatedParts = append(updatedParts, out.Parts...)
		if trimmed := strings.TrimSpace(out.Content); trimmed != "" {
			out.Content = combinedPrefix + "\n\n" + trimmed
		} else {
			out.Content = combinedPrefix
		}
	}
	out.Parts = updatedParts
	return out
}
