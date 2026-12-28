package llm

// OpenAIChatRawUsage captures usage fields across OpenAI Chat Completions, OpenRouter,
// DeepSeek (top-level prompt_cache_hit_tokens / prompt_cache_miss_tokens), and relays
// that pass through Claude top-level cache_read_input_tokens / cache_creation_input_tokens.
type OpenAIChatRawUsage struct {
	PromptTokens             int64  `json:"prompt_tokens"`
	InputTokens              int64  `json:"input_tokens"`
	CompletionTokens         int64  `json:"completion_tokens"`
	OutputTokens             int64  `json:"output_tokens"`
	PromptCacheHitTokens     *int64 `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens    *int64 `json:"prompt_cache_miss_tokens,omitempty"`
	CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
	CacheWriteTokens         int64  `json:"cache_write_tokens"`
	PromptTokensDetails      *struct {
		CachedTokens        int64 `json:"cached_tokens"`
		CacheWriteTokens    int64 `json:"cache_write_tokens"`
		CacheCreationTokens int64 `json:"cache_creation_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
}

// OpenAIResponsesRawUsage captures usage fields from OpenAI Responses API response.usage.
type OpenAIResponsesRawUsage struct {
	InputTokens        int64 `json:"input_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens     int64 `json:"cached_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"input_tokens_details,omitempty"`
}

func clampNonNeg(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

// NormalizeAnthropicUsage normalizes native Anthropic Messages API usage.
// Native Anthropic input_tokens ALREADY excludes cache_read and cache_creation tokens,
// so input_tokens is never subtracted.
func NormalizeAnthropicUsage(inputTokens, cacheWriteTokens, cacheReadTokens, outputTokens int64) TokenUsage {
	return TokenUsage{
		InputTokens:      clampNonNeg(inputTokens),
		CacheWriteTokens: clampNonNeg(cacheWriteTokens),
		CacheReadTokens:  clampNonNeg(cacheReadTokens),
		OutputTokens:     clampNonNeg(outputTokens),
	}
}

// NormalizeOpenAIChatUsage normalizes usage across OpenAI Chat Completions, OpenRouter,
// DeepSeek, and third-party OpenAI-Compat relays forwarding Claude cache fields.
//
// Invariant: InputTokens (uncached) + CacheWriteTokens + CacheReadTokens == TotalInput
// with zero double-billing.
func NormalizeOpenAIChatUsage(raw OpenAIChatRawUsage) TokenUsage {
	out := raw.CompletionTokens
	if out == 0 && raw.OutputTokens > 0 {
		out = raw.OutputTokens
	}
	out = clampNonNeg(out)

	prompt := raw.PromptTokens
	usedInputField := false
	if prompt == 0 && raw.InputTokens > 0 {
		prompt = raw.InputTokens
		usedInputField = true
	}
	prompt = clampNonNeg(prompt)

	// Priority for cacheRead:
	//   prompt_tokens_details.cached_tokens > prompt_cache_hit_tokens > cache_read_input_tokens
	var (
		cacheRead           int64
		cacheReadFromDetail bool
		cacheReadFromClaude bool
	)
	switch {
	case raw.PromptTokensDetails != nil && raw.PromptTokensDetails.CachedTokens > 0:
		cacheRead = raw.PromptTokensDetails.CachedTokens
		cacheReadFromDetail = true
	case raw.PromptCacheHitTokens != nil && *raw.PromptCacheHitTokens > 0:
		cacheRead = *raw.PromptCacheHitTokens
	case raw.CacheReadInputTokens > 0:
		cacheRead = raw.CacheReadInputTokens
		cacheReadFromClaude = true
	}
	cacheRead = clampNonNeg(cacheRead)

	// Priority for cacheWrite:
	//   prompt_tokens_details.cache_write_tokens > cache_creation_input_tokens > cache_write_tokens
	var (
		cacheWrite           int64
		cacheWriteFromDetail bool
		cacheWriteFromClaude bool
	)
	switch {
	case raw.PromptTokensDetails != nil && raw.PromptTokensDetails.CacheWriteTokens > 0:
		cacheWrite = raw.PromptTokensDetails.CacheWriteTokens
		cacheWriteFromDetail = true
	case raw.PromptTokensDetails != nil && raw.PromptTokensDetails.CacheCreationTokens > 0:
		cacheWrite = raw.PromptTokensDetails.CacheCreationTokens
		cacheWriteFromDetail = true
	case raw.CacheCreationInputTokens > 0:
		cacheWrite = raw.CacheCreationInputTokens
		cacheWriteFromClaude = true
	case raw.CacheWriteTokens > 0:
		cacheWrite = raw.CacheWriteTokens
	}
	cacheWrite = clampNonNeg(cacheWrite)

	var nonCached int64
	switch {
	// DeepSeek explicit hit/miss split: prefer prompt_cache_miss_tokens when consistent with prompt_tokens.
	case raw.PromptCacheMissTokens != nil && !cacheReadFromDetail && !cacheWriteFromDetail && !cacheReadFromClaude && !cacheWriteFromClaude:
		miss := clampNonNeg(*raw.PromptCacheMissTokens)
		hit := int64(0)
		if raw.PromptCacheHitTokens != nil {
			hit = clampNonNeg(*raw.PromptCacheHitTokens)
		}
		if prompt == 0 || miss+hit == prompt {
			nonCached = miss
		} else {
			nonCached = clampNonNeg(prompt - cacheRead - cacheWrite)
		}

	// Relay passthrough of top-level Anthropic Claude fields:
	// Detect whether prompt_tokens includes cache or passes through Anthropic's exclusive semantics.
	case (cacheReadFromClaude || cacheWriteFromClaude) && !cacheReadFromDetail && !cacheWriteFromDetail:
		if usedInputField || prompt < cacheRead+cacheWrite {
			// Relay passed Anthropic exclusive semantics directly (input does not include cache).
			nonCached = prompt
		} else {
			// Relay reported OpenAI-inclusive prompt_tokens.
			nonCached = clampNonNeg(prompt - cacheRead - cacheWrite)
		}

	default:
		// Standard OpenAI / OpenRouter: prompt_tokens includes cached and cache-write tokens.
		nonCached = clampNonNeg(prompt - cacheRead - cacheWrite)
	}

	return TokenUsage{
		InputTokens:      nonCached,
		CacheWriteTokens: cacheWrite,
		CacheReadTokens:  cacheRead,
		OutputTokens:     out,
	}
}

// NormalizeOpenAIResponsesUsage normalizes usage from OpenAI Responses API where
// input_tokens includes cached_tokens (and optional cache_write_tokens).
func NormalizeOpenAIResponsesUsage(raw OpenAIResponsesRawUsage) TokenUsage {
	var cacheRead, cacheWrite int64
	if raw.InputTokensDetails != nil {
		cacheRead = clampNonNeg(raw.InputTokensDetails.CachedTokens)
		cacheWrite = clampNonNeg(raw.InputTokensDetails.CacheWriteTokens)
	}
	nonCached := clampNonNeg(clampNonNeg(raw.InputTokens) - cacheRead - cacheWrite)
	return TokenUsage{
		InputTokens:      nonCached,
		CacheWriteTokens: cacheWrite,
		CacheReadTokens:  cacheRead,
		OutputTokens:     clampNonNeg(raw.OutputTokens),
	}
}

// NormalizeGeminiUsage normalizes Gemini usageMetadata where promptTokenCount includes
// cachedContentTokenCount and reasoning models report billed thinking tokens separately in
// thoughtsTokenCount (not included in candidatesTokenCount).
func NormalizeGeminiUsage(promptTokenCount, cachedContentTokenCount, candidatesTokenCount, thoughtsTokenCount int64) TokenUsage {
	cacheRead := clampNonNeg(cachedContentTokenCount)
	nonCached := clampNonNeg(clampNonNeg(promptTokenCount) - cacheRead)
	return TokenUsage{
		InputTokens:      nonCached,
		CacheWriteTokens: 0,
		CacheReadTokens:  cacheRead,
		OutputTokens:     clampNonNeg(candidatesTokenCount) + clampNonNeg(thoughtsTokenCount),
	}
}
