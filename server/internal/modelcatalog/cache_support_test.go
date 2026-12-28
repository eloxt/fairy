package modelcatalog

import (
	"testing"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestInferDefaultSupportsCaching_Matrix(t *testing.T) {
	cases := []struct {
		provider protocol.ModelProvider
		modelID  string
		want     bool
	}{
		// Anthropic native & gateway prefixes
		{protocol.ProviderAnthropic, "claude-3-5-sonnet-20241022", true},
		{protocol.ProviderAnthropic, "claude-3.7-sonnet", true},
		{protocol.ProviderAnthropic, "claude-sonnet-4-20250514", true},
		{protocol.ProviderAnthropic, "claude-opus-4-1", true},
		{protocol.ProviderAnthropic, "claude-haiku-4-5", true},
		{protocol.ProviderAnthropic, "claude-4-sonnet", true},
		{protocol.ProviderAnthropic, "claude-2.1", false},
		{protocol.ProviderAnthropic, "gpt-5", false},

		// Gemini native & models/ prefix
		{protocol.ProviderGemini, "gemini-2.0-flash", true},
		{protocol.ProviderGemini, "gemini-2.5-pro", true},
		{protocol.ProviderGemini, "models/gemini-2.5-flash", true},
		{protocol.ProviderGemini, "gemini-3-pro-preview", true},
		{protocol.ProviderGemini, "gemini-1.5-pro", false},

		// OpenAI-Compat (OpenAI, DeepSeek, OpenRouter Claude/Gemini)
		{protocol.ProviderOpenAICompat, "gpt-4o", true},
		{protocol.ProviderOpenAICompat, "gpt-4o-mini", true},
		{protocol.ProviderOpenAICompat, "gpt-4.1", true},
		{protocol.ProviderOpenAICompat, "openai/gpt-5", true},
		{protocol.ProviderOpenAICompat, "gpt-5-mini:free", true},
		{protocol.ProviderOpenAICompat, "o3", true},
		{protocol.ProviderOpenAICompat, "o3-mini", true},
		{protocol.ProviderOpenAICompat, "o4-mini", true},
		{protocol.ProviderOpenAICompat, "deepseek-chat", true},
		{protocol.ProviderOpenAICompat, "deepseek/deepseek-reasoner", true},
		{protocol.ProviderOpenAICompat, "anthropic/claude-sonnet-4", true},
		{protocol.ProviderOpenAICompat, "google/gemini-2.5-pro:thinking", true},

		// Unknown / legacy models and o3/o4 non-boundary names default to false
		{protocol.ProviderOpenAICompat, "gpt-3.5-turbo", false},
		{protocol.ProviderOpenAICompat, "meta-llama/llama-3.3-70b-instruct", false},
		{protocol.ProviderOpenAICompat, "custom-internal-model", false},
		{protocol.ProviderOpenAICompat, "o300", false},
		{protocol.ProviderOpenAICompat, "o3_custom", false},
		{protocol.ProviderOpenAICompat, "o4k", false},
		{protocol.ProviderOpenAICompat, "o3.1", true},
		{protocol.ProviderOpenAICompat, "", false},
		{"", "claude-sonnet-4", true},
		{"", "o300", false},
		{protocol.ProviderEmbedding, "o3-mini", false},
	}

	for _, tc := range cases {
		got := InferDefaultSupportsCaching(tc.provider, tc.modelID)
		protoGot := protocol.InferDefaultSupportsCaching(tc.provider, tc.modelID)
		if got != tc.want {
			t.Errorf("InferDefaultSupportsCaching(%q, %q) = %v, want %v", tc.provider, tc.modelID, got, tc.want)
		}
		if got != protoGot {
			t.Errorf("parity mismatch for (%q, %q): modelcatalog=%v protocol=%v", tc.provider, tc.modelID, got, protoGot)
		}
	}
}

func TestCatalogEntryToMatch_InfersDefaultSupportsCaching(t *testing.T) {
	// Even when models.dev lacks cache_read/cache_write prices, known cache-capable families infer true.
	knownEntry := catalogEntry{
		ProviderID: "deepseek",
		ModelID:    "deepseek-chat",
		Model: rawModel{
			ID:   "deepseek-chat",
			Name: "DeepSeek Chat",
			Cost: &rawCost{Input: 0.27, Output: 1.10},
		},
	}
	match := entryToMatch(knownEntry, protocol.ProviderOpenAICompat, "deepseek-chat")
	if !match.SupportsCaching {
		t.Fatalf("expected SupportsCaching=true for deepseek-chat even without cache_read price")
	}

	// Unknown model without cache_read/cache_write prices stays false.
	unknownEntry := catalogEntry{
		ProviderID: "custom",
		ModelID:    "custom-llm-7b",
		Model: rawModel{
			ID:   "custom-llm-7b",
			Name: "Custom 7B",
			Cost: &rawCost{Input: 0.1, Output: 0.2},
		},
	}
	unknownMatch := entryToMatch(unknownEntry, protocol.ProviderOpenAICompat, "custom-llm-7b")
	if unknownMatch.SupportsCaching {
		t.Fatalf("expected SupportsCaching=false for unknown custom model without cache prices")
	}
}
