package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func countCacheControlNodes(v any) int {
	switch x := v.(type) {
	case map[string]any:
		n := 0
		if _, ok := x["cache_control"]; ok {
			n++
		}
		for _, val := range x {
			n += countCacheControlNodes(val)
		}
		return n
	case []any:
		n := 0
		for _, item := range x {
			n += countCacheControlNodes(item)
		}
		return n
	case []map[string]any:
		n := 0
		for _, item := range x {
			n += countCacheControlNodes(item)
		}
		return n
	default:
		return 0
	}
}

func TestOpenAI_PromptCacheKey_NoDomainAllowlist_AndRetention(t *testing.T) {
	cases := []struct {
		modelID       string
		wantRetention string
	}{
		{"gpt-4.1", "24h"},
		{"gpt-5", "24h"},
		{"openai/o3-mini", "24h"},
		{"o4-mini", "24h"},
		{"gpt-4o", ""},
		{"deepseek-chat", ""},
	}

	for _, tc := range cases {
		t.Run(tc.modelID, func(t *testing.T) {
			var captured map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&captured)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
			}))
			defer srv.Close()

			baseURL := srv.URL // Non-api.openai.com custom relay
			p := NewOpenAICompatProvider(srv.Client())
			ch, err := p.Stream(context.Background(), StreamRequest{
				Model: store.Model{
					Provider:        protocol.ProviderOpenAICompat,
					ProviderModelID: tc.modelID,
					BaseURL:         &baseURL,
					SupportsCaching: true,
				},
				SystemPrefix: "sys",
				Messages:     []ChatMessage{{Role: RoleUser, Content: "hi"}},
				CacheKey:     "fairy:v27:custom-relay",
			})
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			for range ch {
			}

			if gotKey, _ := captured["prompt_cache_key"].(string); gotKey != "fairy:v27:custom-relay" {
				t.Fatalf("expected prompt_cache_key on non-official relay, got %#v", captured["prompt_cache_key"])
			}
			gotRet, _ := captured["prompt_cache_retention"].(string)
			if gotRet != tc.wantRetention {
				t.Fatalf("model=%s prompt_cache_retention=%q, want %q", tc.modelID, gotRet, tc.wantRetention)
			}
		})
	}
}

func TestOpenAI_CacheControl_OpenRouterClaude_Max3BreakpointsAndStripStale(t *testing.T) {
	// Direct unit check on stale marker stripping and <= 3 breakpoint placement.
	msgs := []map[string]any{
		{
			"role": "system",
			"content": []map[string]any{
				{"type": "text", "text": "system prompt", "cache_control": map[string]string{"type": "ephemeral"}},
			},
		},
		{
			"role":          "user",
			"cache_control": map[string]string{"type": "ephemeral"},
			"content":       "turn 1 user",
		},
		{
			"role": "assistant",
			"content": []map[string]any{
				{"type": "text", "text": "turn 1 assistant", "cache_control": map[string]string{"type": "ephemeral"}},
			},
		},
		{"role": "user", "content": "turn 2 user"},
		{"role": "assistant", "content": "turn 2 assistant"},
		{"role": "user", "content": "turn 3 user"},
	}

	placed := RefreshOpenAICacheMarkers(msgs)
	if placed != 3 {
		t.Fatalf("expected 3 breakpoints placed, got %d", placed)
	}
	if total := countCacheControlNodes(msgs); total != 3 {
		t.Fatalf("expected exactly 3 total cache_control markers after stripping stale ones, got %d", total)
	}
	// Messages 1, 2, 3 must NOT have stale markers.
	for _, idx := range []int{1, 2, 3} {
		if n := countCacheControlNodes(msgs[idx]); n != 0 {
			t.Fatalf("expected stale marker stripped on msg[%d], found %d", idx, n)
		}
	}
	// System (0) + last 2 non-system (4, 5) must each have 1 marker.
	for _, idx := range []int{0, 4, 5} {
		if n := countCacheControlNodes(msgs[idx]); n != 1 {
			t.Fatalf("expected 1 marker on msg[%d], got %d", idx, n)
		}
	}

	// End-to-end via OpenAICompatProvider targeting OpenRouter Claude model.
	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	baseURL := srv.URL
	p := NewOpenAICompatProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderOpenAICompat,
			ProviderModelID: "anthropic/claude-sonnet-4",
			BaseURL:         &baseURL,
			SupportsTools:   true,
			SupportsCaching: true,
		},
		SystemPrefix: "static instructions",
		Messages: []ChatMessage{
			{Role: RoleUser, Content: "m1"},
			{Role: RoleAssistant, Content: "m2"},
			{Role: RoleUser, Content: "m3"},
			{Role: RoleAssistant, Content: "m4"},
			{Role: RoleUser, Content: "m5"},
		},
		Tools: []ToolDefinition{{
			Name:        "ls",
			Description: "list files",
			InputSchema: map[string]any{"type": "object"},
		}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for range ch {
	}

	if got := countCacheControlNodes(captured); got != 3 {
		t.Fatalf("expected 3 cache_control breakpoints for OpenRouter Claude, got %d", got)
	}
}

func TestOpenAI_CacheControl_AlmaGoldenGuardrail_GPTWithTools(t *testing.T) {
	gptModels := []string{
		"gpt-4o",
		"gpt-4.1",
		"gpt-5",
		"openai/gpt-5",
		"o3-mini",
		"o4-mini",
		"o1",
	}
	tools := []ToolDefinition{{
		Name:        "search",
		Description: "search",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}},
	}}

	for _, modelID := range gptModels {
		t.Run(modelID, func(t *testing.T) {
			req := StreamRequest{
				Model: store.Model{
					Provider:        protocol.ProviderOpenAICompat,
					ProviderModelID: modelID,
					SupportsTools:   true,
					SupportsCaching: true,
				},
				SystemPrefix: "static system",
				Messages: []ChatMessage{
					{Role: RoleUser, Content: "hello"},
					{Role: RoleAssistant, Content: "hi"},
					{Role: RoleUser, Content: "run search"},
				},
				Tools: tools,
			}
			if ShouldInjectOpenAICacheControl(req) {
				t.Fatalf("Alma guardrail violated: ShouldInjectOpenAICacheControl(%s + tools) returned true", modelID)
			}

			var rawBody string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var m map[string]any
				_ = json.NewDecoder(r.Body).Decode(&m)
				b, _ := json.Marshal(m)
				rawBody = string(b)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
			}))
			defer srv.Close()

			baseURL := srv.URL
			req.Model.BaseURL = &baseURL
			p := NewOpenAICompatProvider(srv.Client())
			ch, err := p.Stream(context.Background(), req)
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			for range ch {
			}

			if strings.Contains(rawBody, "cache_control") {
				t.Fatalf("Alma guardrail violated: payload for %s with tools contained cache_control: %s", modelID, rawBody)
			}
		})
	}
}

func TestAnthropic_FourBreakpointRefreshAndStaleCleanup(t *testing.T) {
	// Direct test of StripAnthropicCacheControl clearing residual markers.
	tools := []map[string]any{
		{"name": "t1", "cache_control": map[string]string{"type": "ephemeral"}},
		{"name": "t2"},
	}
	sys := []map[string]any{
		{"type": "text", "text": "s1", "cache_control": map[string]string{"type": "ephemeral"}},
		{"type": "text", "text": "s2", "cache_control": map[string]string{"type": "ephemeral"}},
	}
	msgs := []map[string]any{
		{"role": "user", "content": []map[string]any{{"type": "text", "text": "u1", "cache_control": map[string]string{"type": "ephemeral"}}}},
	}
	if !StripAnthropicCacheControl(tools, sys, msgs) {
		t.Fatalf("expected StripAnthropicCacheControl to report removed=true")
	}
	if countCacheControlNodes(tools)+countCacheControlNodes(sys)+countCacheControlNodes(msgs) != 0 {
		t.Fatalf("expected 0 remaining cache_control markers after strip")
	}

	// End-to-end AnthropicProvider 4-breakpoint budget check.
	var (
		mu       sync.Mutex
		captured map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		captured = body
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"type\":\"message_stop\"}\n\n"))
	}))
	defer srv.Close()

	baseURL := srv.URL
	p := NewAnthropicProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderAnthropic,
			ProviderModelID: "claude-sonnet-4-20250514",
			BaseURL:         &baseURL,
			SupportsTools:   true,
			SupportsCaching: true,
		},
		SystemPrefix:  "static system prefix",
		SystemDynamic: "dynamic timestamp",
		Tools: []ToolDefinition{
			{Name: "tool_a", Description: "a", InputSchema: map[string]any{"type": "object"}},
			{Name: "tool_b", Description: "b", InputSchema: map[string]any{"type": "object"}},
		},
		Messages: []ChatMessage{
			{Role: RoleUser, Content: "u1"},
			{Role: RoleAssistant, Content: "a1"},
			{Role: RoleUser, Content: "u2"},
			{Role: RoleAssistant, Content: "a2"},
			{Role: RoleUser, Content: "u3"},
		},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for range ch {
	}

	mu.Lock()
	defer mu.Unlock()
	if total := countCacheControlNodes(captured); total != 4 {
		t.Fatalf("expected exactly 4 Anthropic cache breakpoints, got %d", total)
	}
	// Check last tool has breakpoint, first tool does not.
	gotTools := captured["tools"].([]any)
	if countCacheControlNodes(gotTools[0]) != 0 || countCacheControlNodes(gotTools[1]) != 1 {
		t.Fatalf("expected breakpoint only on last tool, got tools=%#v", gotTools)
	}
	// Check static system[0] has breakpoint, dynamic system[1] does NOT.
	gotSys := captured["system"].([]any)
	if countCacheControlNodes(gotSys[0]) != 1 || countCacheControlNodes(gotSys[1]) != 0 {
		t.Fatalf("expected breakpoint on static system[0] and none on dynamic system[1], got sys=%#v", gotSys)
	}
	// Check only last 2 messages have breakpoints.
	gotMsgs := captured["messages"].([]any)
	for i := 0; i < len(gotMsgs)-2; i++ {
		if countCacheControlNodes(gotMsgs[i]) != 0 {
			t.Fatalf("expected no breakpoint on earlier message[%d]", i)
		}
	}
	for i := len(gotMsgs) - 2; i < len(gotMsgs); i++ {
		if countCacheControlNodes(gotMsgs[i]) != 1 {
			t.Fatalf("expected 1 breakpoint on trailing message[%d]", i)
		}
	}
}
