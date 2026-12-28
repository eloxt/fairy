package llm

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func int64Ptr(v int64) *int64 { return &v }

func TestUsageNormalization_AllSevenProviders_NoDoubleBilling(t *testing.T) {
	type usageCase struct {
		name               string
		got                TokenUsage
		wantInput          int64
		wantCacheWrite     int64
		wantCacheRead      int64
		wantOutput         int64
		wantTotalInput     int64
		wantCacheHitRate   float64
		wantCostUSDMicros  int64
	}

	// Prices (micro-USD per 1M tokens):
	// input = $3.00 (3_000_000), cacheWrite = $3.75 (3_750_000), cacheRead = $0.30 (300_000), output = $15.00 (15_000_000)
	const (
		priceIn    int64 = 3_000_000
		priceWrite int64 = 3_750_000
		priceRead  int64 = 300_000
		priceOut   int64 = 15_000_000
	)

	cases := []usageCase{
		{
			name: "1_anthropic_native",
			got:  NormalizeAnthropicUsage(200_000, 100_000, 700_000, 50_000),
			// totalInput = 200k + 100k + 700k = 1_000_000
			// cost = 0.2*3 + 0.1*3.75 + 0.7*0.3 + 0.05*15 = 0.60 + 0.375 + 0.21 + 0.75 = $1.935 = 1_935_000 micros
			wantInput:         200_000,
			wantCacheWrite:    100_000,
			wantCacheRead:     700_000,
			wantOutput:        50_000,
			wantTotalInput:    1_000_000,
			wantCacheHitRate:  0.70,
			wantCostUSDMicros: 1_935_000,
		},
		{
			name: "2_openai_chat_completions",
			got: NormalizeOpenAIChatUsage(OpenAIChatRawUsage{
				PromptTokens:     1_000_000,
				CompletionTokens: 100_000,
				PromptTokensDetails: &struct {
					CachedTokens        int64 `json:"cached_tokens"`
					CacheWriteTokens    int64 `json:"cache_write_tokens"`
					CacheCreationTokens int64 `json:"cache_creation_tokens"`
				}{CachedTokens: 800_000},
			}),
			// nonCached=200k, cacheRead=800k, totalInput=1M
			// cost = 0.2*3 + 0.8*0.3 + 0.1*15 = 0.60 + 0.24 + 1.50 = $2.34 = 2_340_000 micros
			wantInput:         200_000,
			wantCacheWrite:    0,
			wantCacheRead:     800_000,
			wantOutput:        100_000,
			wantTotalInput:    1_000_000,
			wantCacheHitRate:  0.80,
			wantCostUSDMicros: 2_340_000,
		},
		{
			name: "3_openai_responses_api",
			got: NormalizeOpenAIResponsesUsage(OpenAIResponsesRawUsage{
				InputTokens:  1_000_000,
				OutputTokens: 100_000,
				InputTokensDetails: &struct {
					CachedTokens     int64 `json:"cached_tokens"`
					CacheWriteTokens int64 `json:"cache_write_tokens"`
				}{CachedTokens: 750_000},
			}),
			// nonCached=250k, cacheRead=750k, totalInput=1M
			// cost = 0.25*3 + 0.75*0.3 + 0.1*15 = 0.75 + 0.225 + 1.50 = $2.475 = 2_475_000 micros
			wantInput:         250_000,
			wantCacheWrite:    0,
			wantCacheRead:     750_000,
			wantOutput:        100_000,
			wantTotalInput:    1_000_000,
			wantCacheHitRate:  0.75,
			wantCostUSDMicros: 2_475_000,
		},
		{
			name: "4_openrouter_claude_with_write_and_read",
			got: NormalizeOpenAIChatUsage(OpenAIChatRawUsage{
				PromptTokens:     1_000_000,
				CompletionTokens: 50_000,
				PromptTokensDetails: &struct {
					CachedTokens        int64 `json:"cached_tokens"`
					CacheWriteTokens    int64 `json:"cache_write_tokens"`
					CacheCreationTokens int64 `json:"cache_creation_tokens"`
				}{CachedTokens: 600_000, CacheWriteTokens: 200_000},
			}),
			// nonCached=200k, cacheWrite=200k, cacheRead=600k, totalInput=1M
			// cost = 0.2*3 + 0.2*3.75 + 0.6*0.3 + 0.05*15 = 0.60 + 0.75 + 0.18 + 0.75 = $2.28 = 2_280_000 micros
			wantInput:         200_000,
			wantCacheWrite:    200_000,
			wantCacheRead:     600_000,
			wantOutput:        50_000,
			wantTotalInput:    1_000_000,
			wantCacheHitRate:  0.60,
			wantCostUSDMicros: 2_280_000,
		},
		{
			name: "5_deepseek_top_level_hit_and_miss",
			got: NormalizeOpenAIChatUsage(OpenAIChatRawUsage{
				PromptTokens:          1_000_000,
				CompletionTokens:      100_000,
				PromptCacheHitTokens:  int64Ptr(900_000),
				PromptCacheMissTokens: int64Ptr(100_000),
			}),
			// nonCached=100k, cacheRead=900k, totalInput=1M
			// cost = 0.1*3 + 0.9*0.3 + 0.1*15 = 0.30 + 0.27 + 1.50 = $2.07 = 2_070_000 micros
			wantInput:         100_000,
			wantCacheWrite:    0,
			wantCacheRead:     900_000,
			wantOutput:        100_000,
			wantTotalInput:    1_000_000,
			wantCacheHitRate:  0.90,
			wantCostUSDMicros: 2_070_000,
		},
		{
			name: "6a_relay_claude_inclusive_prompt_tokens",
			got: NormalizeOpenAIChatUsage(OpenAIChatRawUsage{
				PromptTokens:             1_000_000,
				CompletionTokens:         50_000,
				CacheReadInputTokens:     700_000,
				CacheCreationInputTokens: 100_000,
			}),
			// prompt_tokens >= read+write -> OpenAI-inclusive -> nonCached = 200k, totalInput = 1M
			wantInput:         200_000,
			wantCacheWrite:    100_000,
			wantCacheRead:     700_000,
			wantOutput:        50_000,
			wantTotalInput:    1_000_000,
			wantCacheHitRate:  0.70,
			wantCostUSDMicros: 1_935_000,
		},
		{
			name: "6b_relay_claude_exclusive_prompt_tokens",
			got: NormalizeOpenAIChatUsage(OpenAIChatRawUsage{
				PromptTokens:             200_000,
				CompletionTokens:         50_000,
				CacheReadInputTokens:     700_000,
				CacheCreationInputTokens: 100_000,
			}),
			// prompt_tokens < read+write -> Anthropic-exclusive -> nonCached = 200k, totalInput = 1M
			wantInput:         200_000,
			wantCacheWrite:    100_000,
			wantCacheRead:     700_000,
			wantOutput:        50_000,
			wantTotalInput:    1_000_000,
			wantCacheHitRate:  0.70,
			wantCostUSDMicros: 1_935_000,
		},
		{
			name: "6c_relay_claude_input_tokens_field_exclusive",
			got: NormalizeOpenAIChatUsage(OpenAIChatRawUsage{
				InputTokens:              500_000,
				OutputTokens:             100_000,
				CacheReadInputTokens:     300_000,
				CacheCreationInputTokens: 200_000,
			}),
			// input_tokens field signals Anthropic-exclusive -> nonCached=500k, totalInput=1M
			// cost = 0.5*3 + 0.2*3.75 + 0.3*0.3 + 0.1*15 = 1.50 + 0.75 + 0.09 + 1.50 = $3.84 = 3_840_000 micros
			wantInput:         500_000,
			wantCacheWrite:    200_000,
			wantCacheRead:     300_000,
			wantOutput:        100_000,
			wantTotalInput:    1_000_000,
			wantCacheHitRate:  0.30,
			wantCostUSDMicros: 3_840_000,
		},
		{
			name: "7_gemini_cached_content_token_count",
			got:  NormalizeGeminiUsage(1_000_000, 800_000, 100_000, 0),
			// nonCached=200k, cacheRead=800k, totalInput=1M
			wantInput:         200_000,
			wantCacheWrite:    0,
			wantCacheRead:     800_000,
			wantOutput:        100_000,
			wantTotalInput:    1_000_000,
			wantCacheHitRate:  0.80,
			wantCostUSDMicros: 2_340_000,
		},
		{
			name: "7b_gemini_with_thoughts_token_count",
			got:  NormalizeGeminiUsage(1_000_000, 800_000, 100_000, 250_000),
			// nonCached=200k, cacheRead=800k, output=100k+250k=350k
			// cost = 0.2*3 + 0.8*0.3 + 0.35*15 = 0.60 + 0.24 + 5.25 = $6.09 = 6_090_000 micros
			wantInput:         200_000,
			wantCacheWrite:    0,
			wantCacheRead:     800_000,
			wantOutput:        350_000,
			wantTotalInput:    1_000_000,
			wantCacheHitRate:  0.80,
			wantCostUSDMicros: 6_090_000,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got.InputTokens != tc.wantInput ||
				tc.got.CacheWriteTokens != tc.wantCacheWrite ||
				tc.got.CacheReadTokens != tc.wantCacheRead ||
				tc.got.OutputTokens != tc.wantOutput {
				t.Fatalf("got %+v, want {In:%d CW:%d CR:%d Out:%d}",
					tc.got, tc.wantInput, tc.wantCacheWrite, tc.wantCacheRead, tc.wantOutput)
			}
			totalIn := tc.got.InputTokens + tc.got.CacheWriteTokens + tc.got.CacheReadTokens
			if totalIn != tc.wantTotalInput {
				t.Fatalf("invariant broken: InputTokens(%d)+CacheWrite(%d)+CacheRead(%d)=%d != TotalInput(%d)",
					tc.got.InputTokens, tc.got.CacheWriteTokens, tc.got.CacheReadTokens, totalIn, tc.wantTotalInput)
			}
			hitRate := protocol.CalculateCacheHitRate(tc.got.InputTokens, tc.got.CacheWriteTokens, tc.got.CacheReadTokens)
			if math.Abs(hitRate-tc.wantCacheHitRate) > 1e-9 {
				t.Fatalf("CacheHitRate = %.4f, want %.4f", hitRate, tc.wantCacheHitRate)
			}
			cost := protocol.CalculateCostUSDMicros(
				tc.got.InputTokens, tc.got.CacheWriteTokens, tc.got.CacheReadTokens, tc.got.OutputTokens,
				priceIn, priceWrite, priceRead, priceOut,
			)
			if cost != tc.wantCostUSDMicros {
				t.Fatalf("CalculateCostUSDMicros = %d, want %d (possible double-billing)", cost, tc.wantCostUSDMicros)
			}
		})
	}
}

func TestUsageNormalization_EndToEndSSE_DeepSeekAndGemini(t *testing.T) {
	t.Run("deepseek_sse", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5000,\"completion_tokens\":200,\"prompt_cache_hit_tokens\":4000,\"prompt_cache_miss_tokens\":1000}}\n\ndata: [DONE]\n\n"))
		}))
		defer srv.Close()

		baseURL := srv.URL
		p := NewOpenAICompatProvider(srv.Client())
		ch, err := p.Stream(context.Background(), StreamRequest{
			Model:    store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "deepseek-chat", BaseURL: &baseURL},
			Messages: []ChatMessage{{Role: RoleUser, Content: "hi"}},
		})
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		var u *TokenUsage
		for c := range ch {
			if c.Err != nil {
				t.Fatalf("err: %v", c.Err)
			}
			if c.Done {
				u = c.Usage
			}
		}
		if u == nil || u.InputTokens != 1000 || u.CacheReadTokens != 4000 || u.OutputTokens != 200 {
			t.Fatalf("unexpected DeepSeek SSE usage: %+v", u)
		}
	})

	t.Run("gemini_sse", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":6000,\"cachedContentTokenCount\":4500,\"candidatesTokenCount\":300,\"thoughtsTokenCount\":700}}\n\n"))
		}))
		defer srv.Close()

		baseURL := srv.URL
		p := NewGeminiProvider(srv.Client())
		ch, err := p.Stream(context.Background(), StreamRequest{
			Model:    store.Model{Provider: protocol.ProviderGemini, ProviderModelID: "gemini-2.5-flash", BaseURL: &baseURL},
			Messages: []ChatMessage{{Role: RoleUser, Content: "hi"}},
		})
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		var u *TokenUsage
		for c := range ch {
			if c.Err != nil {
				t.Fatalf("err: %v", c.Err)
			}
			if c.Done {
				u = c.Usage
			}
		}
		if u == nil || u.InputTokens != 1500 || u.CacheReadTokens != 4500 || u.OutputTokens != 1000 {
			t.Fatalf("unexpected Gemini SSE usage (expected OutputTokens=300+700=1000): %+v", u)
		}
	})
}
