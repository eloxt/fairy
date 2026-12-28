package llm

import "strings"

func bareModelName(modelID string) string {
	s := strings.ToLower(strings.TrimSpace(modelID))
	s = strings.TrimPrefix(s, "models/")
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	if idx := strings.IndexByte(s, ':'); idx > 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

// isOpenAIGPTFamily reports whether modelID belongs to the OpenAI GPT or o-series reasoning family.
func isOpenAIGPTFamily(modelID string) bool {
	bare := bareModelName(modelID)
	if bare == "" {
		return false
	}
	if strings.HasPrefix(bare, "gpt-") || strings.HasPrefix(bare, "chatgpt-") {
		return true
	}
	for _, prefix := range []string{"o1", "o3", "o4"} {
		if bare == prefix || strings.HasPrefix(bare, prefix+"-") {
			return true
		}
	}
	return false
}

// isClaudeModel reports whether modelID targets an Anthropic Claude model (including OpenRouter/relay prefixes).
func isClaudeModel(modelID string) bool {
	bare := bareModelName(modelID)
	return strings.Contains(bare, "claude")
}

// supportsOpenAIPromptCacheRetention reports whether modelID supports OpenAI's extended
// prompt_cache_retention (e.g. "24h") parameter: GPT-4.1, GPT-5, o3, and o4 families.
func supportsOpenAIPromptCacheRetention(modelID string) bool {
	bare := bareModelName(modelID)
	if bare == "" {
		return false
	}
	for _, prefix := range []string{"gpt-4.1", "gpt-5"} {
		if strings.HasPrefix(bare, prefix) {
			return true
		}
	}
	for _, prefix := range []string{"o3", "o4"} {
		if bare == prefix || strings.HasPrefix(bare, prefix+"-") {
			return true
		}
	}
	return false
}

// ShouldInjectOpenAICacheControl determines whether explicit cache_control breakpoints should be
// injected into an OpenAI-Compat Chat Completions payload.
//
// Enforces the Alma golden guardrail: when tools are present and the model is in the OpenAI
// GPT/o-series family, explicit cache_control is ALWAYS skipped because OpenAI uses implicit
// prefix caching and moving cache_control markers rewrites message JSON, breaking KV cache hits.
func ShouldInjectOpenAICacheControl(req StreamRequest) bool {
	if !req.effectiveSupportsCaching() || req.isParamRefused(ParamCacheControl) {
		return false
	}
	if len(req.Tools) > 0 && isOpenAIGPTFamily(req.Model.ProviderModelID) {
		return false
	}
	return isClaudeModel(req.Model.ProviderModelID)
}

// StripCacheControlFromMessages removes all cache_control markers from OpenAI-Compat messages
// (message-level, content part blocks, and tool_calls entries). Returns true if any were stripped.
func StripCacheControlFromMessages(msgs []map[string]any) bool {
	removed := false
	for _, msg := range msgs {
		if msg == nil {
			continue
		}
		if _, ok := msg["cache_control"]; ok {
			delete(msg, "cache_control")
			removed = true
		}
		for _, field := range []string{"content", "tool_calls"} {
			switch items := msg[field].(type) {
			case []map[string]any:
				for _, blk := range items {
					if blk == nil {
						continue
					}
					if _, ok := blk["cache_control"]; ok {
						delete(blk, "cache_control")
						removed = true
					}
				}
			case []any:
				for _, raw := range items {
					if blk, ok := raw.(map[string]any); ok && blk != nil {
						if _, has := blk["cache_control"]; has {
							delete(blk, "cache_control")
							removed = true
						}
					}
				}
			}
		}
	}
	return removed
}

// RefreshOpenAICacheMarkers clears all stale cache_control markers from msgs and places at most
// 3 fresh ephemeral breakpoints:
//  1. system message (last non-empty block),
//  2. last 2 non-system messages (last non-empty block each).
//
// Returns the exact number of breakpoints placed (<= 3).
func RefreshOpenAICacheMarkers(msgs []map[string]any) int {
	if len(msgs) == 0 {
		return 0
	}
	StripCacheControlFromMessages(msgs)

	placed := 0
	// 1. Mark system message (at most 1 breakpoint).
	for _, msg := range msgs {
		if msg == nil {
			continue
		}
		if role, _ := msg["role"].(string); role != "system" {
			continue
		}
		if markOpenAIMessageBreakpoint(msg) {
			placed++
			break
		}
	}

	// 2. Mark up to the last 2 non-system messages.
	const maxNonSystemBreakpoints = 2
	nonSysPlaced := 0
	for i := len(msgs) - 1; i >= 0 && nonSysPlaced < maxNonSystemBreakpoints; i-- {
		msg := msgs[i]
		if msg == nil {
			continue
		}
		if role, _ := msg["role"].(string); role == "system" {
			continue
		}
		if markOpenAIMessageBreakpoint(msg) {
			nonSysPlaced++
			placed++
		}
	}
	return placed
}

func markOpenAIMessageBreakpoint(msg map[string]any) bool {
	if msg == nil {
		return false
	}
	switch c := msg["content"].(type) {
	case string:
		if strings.TrimSpace(c) == "" {
			return false
		}
		msg["content"] = []map[string]any{{
			"type":          "text",
			"text":          c,
			"cache_control": map[string]string{"type": "ephemeral"},
		}}
		return true
	case []map[string]any:
		for j := len(c) - 1; j >= 0; j-- {
			blk := c[j]
			if blk == nil {
				continue
			}
			if t, _ := blk["type"].(string); t == "text" {
				if txt, _ := blk["text"].(string); strings.TrimSpace(txt) == "" {
					continue
				}
			}
			blk["cache_control"] = map[string]string{"type": "ephemeral"}
			return true
		}
	case []any:
		for j := len(c) - 1; j >= 0; j-- {
			blk, ok := c[j].(map[string]any)
			if !ok || blk == nil {
				continue
			}
			if t, _ := blk["type"].(string); t == "text" {
				if txt, _ := blk["text"].(string); strings.TrimSpace(txt) == "" {
					continue
				}
			}
			blk["cache_control"] = map[string]string{"type": "ephemeral"}
			return true
		}
	}
	return false
}

// StripAnthropicCacheControl removes any stale cache_control fields from Anthropic tools,
// system blocks, and message content blocks before refreshing the 4-breakpoint budget.
func StripAnthropicCacheControl(tools, sysBlocks, msgs []map[string]any) bool {
	removed := false
	for _, t := range tools {
		if t != nil {
			if _, ok := t["cache_control"]; ok {
				delete(t, "cache_control")
				removed = true
			}
		}
	}
	for _, sb := range sysBlocks {
		if sb != nil {
			if _, ok := sb["cache_control"]; ok {
				delete(sb, "cache_control")
				removed = true
			}
		}
	}
	if StripCacheControlFromMessages(msgs) {
		removed = true
	}
	return removed
}
