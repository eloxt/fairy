package modelcatalog

import (
	"strings"

	"github.com/eloxt/fairy/shared/protocol"
)

// InferDefaultSupportsCaching returns true for mainstream model families with native
// prompt caching support (Claude 3.5+/4, Gemini 2.0/2.5/3, GPT-4o/4.1/5, o3/o4, DeepSeek),
// stripping common gateway prefixes (e.g. "anthropic/", "openai/", "google/", "deepseek/", "models/")
// and optional colon tags (e.g. ":free", ":thinking").
func InferDefaultSupportsCaching(provider protocol.ModelProvider, providerModelID string) bool {
	if provider != "" && !provider.IsChatProvider() {
		return false
	}
	id := normalizeCacheModelID(providerModelID)
	if id == "" {
		return false
	}

	isClaude := isCacheCapableClaude(id)
	isGemini := isCacheCapableGemini(id)
	isOpenAIOrDeepSeek := isCacheCapableOpenAIOrDeepSeek(id)

	switch provider {
	case protocol.ProviderAnthropic:
		return isClaude
	case protocol.ProviderGemini:
		return isGemini
	case protocol.ProviderOpenAICompat:
		return isOpenAIOrDeepSeek || isClaude || isGemini
	case "":
		return isClaude || isGemini || isOpenAIOrDeepSeek
	default:
		return false
	}
}

func normalizeCacheModelID(raw string) string {
	id := strings.ToLower(strings.TrimSpace(raw))
	id = strings.TrimPrefix(id, "models/")
	if idx := strings.LastIndex(id, "/"); idx >= 0 {
		id = id[idx+1:]
	}
	if idx := strings.IndexByte(id, ':'); idx > 0 {
		id = id[:idx]
	}
	return strings.TrimSpace(id)
}

func isCacheCapableClaude(id string) bool {
	if strings.HasPrefix(id, "claude-4") {
		return true
	}
	for _, token := range []string{
		"claude-3-5",
		"claude-3.5",
		"claude-3-7",
		"claude-3.7",
		"claude-sonnet-4",
		"claude-opus-4",
		"claude-haiku-4",
	} {
		if strings.Contains(id, token) {
			return true
		}
	}
	return false
}

func isCacheCapableGemini(id string) bool {
	return strings.HasPrefix(id, "gemini-2.0") ||
		strings.HasPrefix(id, "gemini-2.5") ||
		strings.HasPrefix(id, "gemini-3")
}

func isCacheCapableOpenAIOrDeepSeek(id string) bool {
	if strings.HasPrefix(id, "gpt-4o") ||
		strings.HasPrefix(id, "gpt-4.1") ||
		strings.HasPrefix(id, "gpt-5") ||
		strings.HasPrefix(id, "deepseek-") {
		return true
	}
	if id == "o3" || strings.HasPrefix(id, "o3-") || id == "o4" || strings.HasPrefix(id, "o4-") {
		return true
	}
	return false
}

func catalogProviderToModelProvider(catalogProvider string) protocol.ModelProvider {
	switch strings.ToLower(strings.TrimSpace(catalogProvider)) {
	case "anthropic":
		return protocol.ProviderAnthropic
	case "google", "google-vertex":
		return protocol.ProviderGemini
	default:
		return protocol.ProviderOpenAICompat
	}
}
