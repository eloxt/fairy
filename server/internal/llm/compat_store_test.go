package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type recordingStateCache struct {
	*realtime.MemoryStateCache
	mu      sync.Mutex
	setKeys []string
	setTTLs []time.Duration
}

func newRecordingStateCache() *recordingStateCache {
	return &recordingStateCache{MemoryStateCache: realtime.NewMemoryStateCache()}
}

func (c *recordingStateCache) SetKV(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	c.mu.Lock()
	c.setKeys = append(c.setKeys, key)
	c.setTTLs = append(c.setTTLs, ttl)
	c.mu.Unlock()
	return c.MemoryStateCache.SetKV(ctx, key, value, ttl)
}

func TestProviderCompatStore_KeyNormalizationAndRedisPrefix(t *testing.T) {
	ctx := context.Background()
	cache := newRecordingStateCache()
	storeA := NewProviderCompatStore(cache)
	storeB := NewProviderCompatStore(cache)

	u1 := "HTTPS://Relay.Example.COM/v1/?api-version=2025-01#frag"
	u2 := "https://relay.example.com/v1"
	u3 := "https://user:secret@relay.example.com/v1///"

	m1 := store.Model{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "  GPT-4.1  ",
		BaseURL:         &u1,
		APIKeyRef:       "sk-key-one",
	}
	m2 := store.Model{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4.1",
		BaseURL:         &u2,
		APIKeyRef:       "sk-key-two",
	}
	m3 := store.Model{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4.1",
		BaseURL:         &u3,
		APIKeyRef:       "sk-key-three",
	}

	norm1 := NormalizeCompatBaseURL(m1.Provider, m1.BaseURL)
	norm2 := NormalizeCompatBaseURL(m2.Provider, m2.BaseURL)
	norm3 := NormalizeCompatBaseURL(m3.Provider, m3.BaseURL)
	if norm1 != "https://relay.example.com/v1" || norm1 != norm2 || norm2 != norm3 {
		t.Fatalf("normalized base URLs mismatch: %q vs %q vs %q", norm1, norm2, norm3)
	}
	if compatStoreKey(m1) != compatStoreKey(m2) || compatStoreKey(m2) != compatStoreKey(m3) {
		t.Fatalf("compat store keys should match across query/slash/userinfo/case/apikey differences")
	}

	storeA.MarkRefused(ctx, m1, ParamPromptCacheKey, ParamPromptCacheRetention)

	cache.mu.Lock()
	keys := append([]string(nil), cache.setKeys...)
	ttls := append([]time.Duration(nil), cache.setTTLs...)
	cache.mu.Unlock()
	if len(keys) != 1 {
		t.Fatalf("expected 1 SetKV call, got %d", len(keys))
	}
	if !strings.HasPrefix(keys[0], "fairy:llm_compat:") {
		t.Fatalf("expected Redis key prefix fairy:llm_compat:, got %q", keys[0])
	}
	if strings.Contains(keys[0], "sk-key") {
		t.Fatalf("compat key must never contain API key: %q", keys[0])
	}
	if ttls[0] != 24*time.Hour {
		t.Fatalf("expected 24h TTL, got %v", ttls[0])
	}

	// Cross-instance read through shared StateCache.
	if !storeB.IsRefused(ctx, m2, ParamPromptCacheKey) || !storeB.IsRefused(ctx, m2, ParamPromptCacheRetention) {
		t.Fatalf("expected storeB to load refused params from shared StateCache")
	}
	if storeB.IsRefused(ctx, m2, ParamStore) {
		t.Fatalf("did not expect ParamStore to be marked refused")
	}

	// Invalidate clears both local LRU and shared StateCache.
	storeA.Invalidate(ctx, m1)
	storeC := NewProviderCompatStore(cache)
	if storeA.IsRefused(ctx, m1, ParamPromptCacheKey) || storeC.IsRefused(ctx, m2, ParamPromptCacheKey) {
		t.Fatalf("expected Invalidate to clear both local and Redis entries")
	}
}

func TestProviderCompatStore_BoundedLRUEviction(t *testing.T) {
	ctx := context.Background()
	s := NewProviderCompatStoreWithLimit(nil, 3)

	mkModel := func(i int) store.Model {
		u := fmt.Sprintf("https://relay-%d.example.com/v1", i)
		return store.Model{
			Provider:        protocol.ProviderOpenAICompat,
			ProviderModelID: fmt.Sprintf("model-%d", i),
			BaseURL:         &u,
		}
	}

	m1, m2, m3, m4 := mkModel(1), mkModel(2), mkModel(3), mkModel(4)
	s.MarkRefused(ctx, m1, ParamPromptCacheKey)
	s.MarkRefused(ctx, m2, ParamPromptCacheKey)
	s.MarkRefused(ctx, m3, ParamPromptCacheKey)
	if s.Len() != 3 {
		t.Fatalf("expected Len=3, got %d", s.Len())
	}

	// Touch m1 so m2 becomes the least-recently-used entry.
	if !s.IsRefused(ctx, m1, ParamPromptCacheKey) {
		t.Fatalf("expected m1 to be present")
	}
	s.MarkRefused(ctx, m4, ParamPromptCacheKey)
	if s.Len() != 3 {
		t.Fatalf("expected bounded Len=3 after eviction, got %d", s.Len())
	}
	if !s.IsRefused(ctx, m1, ParamPromptCacheKey) {
		t.Fatalf("expected recently touched m1 to remain in LRU")
	}
	if s.IsRefused(ctx, m2, ParamPromptCacheKey) {
		t.Fatalf("expected oldest untouched m2 to be evicted")
	}
	if !s.IsRefused(ctx, m3, ParamPromptCacheKey) || !s.IsRefused(ctx, m4, ParamPromptCacheKey) {
		t.Fatalf("expected m3 and m4 to remain in LRU")
	}

	// Verify default limit caps memory at 4096 entries (zero memory leak).
	bounded := NewProviderCompatStore(nil)
	for i := 0; i < 4500; i++ {
		bounded.MarkRefused(ctx, mkModel(i), ParamCacheControl)
	}
	if bounded.Len() != 4096 {
		t.Fatalf("expected default bounded LRU Len=4096, got %d", bounded.Len())
	}
}

func TestProviderCompatStore_WhitelistProtectsUserBusinessFields(t *testing.T) {
	ctx := context.Background()
	s := NewProviderCompatStore(nil)
	m := store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4.1"}

	// Non-whitelisted user business fields must be ignored.
	for _, forbidden := range []CompatParam{"temperature", "messages", "tools", "model", "max_tokens", "input"} {
		if IsAllowedCompatParam(forbidden) {
			t.Fatalf("user field %q must NOT be in compat whitelist", forbidden)
		}
		s.MarkRefused(ctx, m, forbidden)
	}
	if got := s.GetRefused(ctx, m); len(got) != 0 {
		t.Fatalf("expected no refused params recorded for non-whitelisted fields, got %v", got)
	}

	// All 9 documented system-optional params must be whitelisted.
	allAllowed := []CompatParam{
		ParamCacheControl,
		ParamPromptCacheKey,
		ParamPromptCacheRetention,
		ParamToolChoiceNone,
		ParamStreamOptions,
		ParamStore,
		ParamInclude,
		ParamContextManagement,
		ParamResponsesUnsupported,
	}
	for _, p := range allAllowed {
		if !IsAllowedCompatParam(p) {
			t.Fatalf("expected %q to be whitelisted", p)
		}
	}

	sentAll := map[CompatParam]bool{
		ParamCacheControl:         true,
		ParamPromptCacheKey:       true,
		ParamPromptCacheRetention: true,
		ParamToolChoiceNone:       true,
		ParamStreamOptions:        true,
		ParamStore:                true,
		ParamInclude:              true,
		ParamContextManagement:    true,
	}

	// User field errors MUST NOT trigger any downgrade.
	for _, detail := range []string{
		`{"error":{"message":"Unknown parameter: 'temperature'","param":"temperature"}}`,
		`{"error":{"message":"Invalid field: messages"}}`,
		`{"error":{"message":"Unsupported parameter: max_tokens"}}`,
		`{"error":{"message":"'tools' is not allowed"}}`,
	} {
		if got := DetectRefusedParams(400, detail, sentAll); len(got) != 0 {
			t.Fatalf("user field error %q unexpectedly triggered downgrade: %v", detail, got)
		}
	}

	// HTTP 500 must never trigger downgrade.
	if got := DetectRefusedParams(500, `unknown parameter: prompt_cache_key`, sentAll); len(got) != 0 {
		t.Fatalf("HTTP 500 should never trigger DetectRefusedParams, got %v", got)
	}

	// Verify detection across HTTP 400, 422, and 200 SSE payloads.
	cases := []struct {
		status int
		detail string
		want   CompatParam
	}{
		{400, `{"error":{"message":"Unrecognized request argument supplied: store"}}`, ParamStore},
		{400, `{"error":{"message":"The 'include' parameter is not supported"}}`, ParamInclude},
		{422, `{"detail":[{"type":"extra_forbidden","loc":["body","prompt_cache_retention"],"msg":"Extra inputs are not permitted"}]}`, ParamPromptCacheRetention},
		{400, `LiteLLM does not support parameters: ['prompt_cache_key', 'context_management']`, ParamPromptCacheKey},
		{200, `{"error":{"message":"unsupported parameter: stream_options"}}`, ParamStreamOptions},
		{400, `{"error":{"message":"Invalid JSON payload received. Unknown name \"toolConfig\": Cannot find field."}}`, ParamToolChoiceNone},
		{400, `{"error":{"message":"messages.0.content.0.cache_control: extra inputs are not permitted"}}`, ParamCacheControl},
	}
	for _, tc := range cases {
		got := DetectRefusedParams(tc.status, tc.detail, sentAll)
		found := false
		for _, p := range got {
			if p == tc.want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("DetectRefusedParams(%d, %q) = %v, want to include %q", tc.status, tc.detail, got, tc.want)
		}
	}
}

type captureLogHandler struct {
	mu      sync.Mutex
	records []capturedLog
}

type capturedLog struct {
	msg   string
	attrs map[string]any
}

func (h *captureLogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *captureLogHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]any)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, capturedLog{msg: r.Message, attrs: attrs})
	h.mu.Unlock()
	return nil
}
func (h *captureLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureLogHandler) WithGroup(string) slog.Handler      { return h }

func TestRouter_HTTP400_422_200SSE_MultiRetryDowngradeAndStructuredLog(t *testing.T) {
	handler := &captureLogHandler{}
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(handler))
	defer slog.SetDefault(prevLogger)

	var (
		mu       sync.Mutex
		attempts int
		payloads []map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		attempts++
		attempt := attempts
		payloads = append(payloads, body)
		mu.Unlock()

		switch attempt {
		case 1:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unknown parameter: 'prompt_cache_retention'","param":"prompt_cache_retention"}}`))
		case 2:
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"detail":[{"type":"extra_forbidden","loc":["body","prompt_cache_key"],"msg":"Extra inputs are not permitted"}]}`))
		case 3:
			// HTTP 200 SSE first-frame error before emitting any Delta/ToolCall.
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"Unsupported parameter: tool_choice\"}}\n\n"))
		case 4:
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"stream_options is not supported\"}}\n\n"))
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"downgraded-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
		}
	}))
	defer srv.Close()

	baseURL := srv.URL
	router := NewRouter(nil, nil, srv.Client())
	router.SetStateCache(realtime.NewMemoryStateCache())

	model := store.Model{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4.1",
		APIFormat:       string(protocol.ModelAPIFormatOpenAIChat),
		BaseURL:         &baseURL,
		APIKeyRef:       "sk-secret-do-not-log",
		SupportsTools:   true,
		SupportsCaching: true,
	}

	req := StreamRequest{
		Model:        model,
		SystemPrefix: "You are helpful.",
		Messages:     []ChatMessage{{Role: RoleUser, Content: "hello"}},
		Tools: []ToolDefinition{{
			Name:        "search",
			Description: "search docs",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}},
		}},
		ToolChoice: "none",
		CacheKey:   "fairy:v27:test",
	}

	ch, err := router.Stream(context.Background(), req)
	if err != nil {
		t.Fatalf("Stream failed: %v", err)
	}
	var text strings.Builder
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("unexpected stream error: %v", c.Err)
		}
		text.WriteString(c.Delta)
	}
	if text.String() != "downgraded-ok" {
		t.Fatalf("got text %q, want downgraded-ok", text.String())
	}

	mu.Lock()
	gotAttempts := attempts
	finalPayload := payloads[len(payloads)-1]
	mu.Unlock()
	if gotAttempts != 5 {
		t.Fatalf("expected 5 attempts (4 retries + final success), got %d", gotAttempts)
	}
	// Crucial invariant: stripping tool_choice MUST retain full tools[] to keep KV cache prefix intact.
	if _, hasTools := finalPayload["tools"]; !hasTools {
		t.Fatalf("expected final payload to retain tools[] after stripping tool_choice")
	}
	for _, stripped := range []string{"prompt_cache_retention", "prompt_cache_key", "tool_choice", "stream_options"} {
		if _, exists := finalPayload[stripped]; exists {
			t.Fatalf("expected %q to be stripped in final payload", stripped)
		}
	}

	// Verify structured slog.Warn("llm_param_refused_downgraded", ...) emitted for all 4 downgraded params.
	handler.mu.Lock()
	records := append([]capturedLog(nil), handler.records...)
	handler.mu.Unlock()
	loggedParams := map[string]bool{}
	for _, rec := range records {
		if rec.msg != "llm_param_refused_downgraded" {
			continue
		}
		if p, ok := rec.attrs["param"].(string); ok {
			loggedParams[p] = true
		}
		if bu, ok := rec.attrs["base_url"].(string); !ok || strings.Contains(bu, "sk-secret") {
			t.Fatalf("invalid or leaking base_url log attr: %v", rec.attrs["base_url"])
		}
	}
	for _, want := range []string{"prompt_cache_retention", "prompt_cache_key", "tool_choice_none", "stream_options"} {
		if !loggedParams[want] {
			t.Fatalf("expected llm_param_refused_downgraded log for %q, got %v", want, loggedParams)
		}
	}

	// Next call uses learned compat store and succeeds in a single HTTP request.
	ch2, err := router.Stream(context.Background(), req)
	if err != nil {
		t.Fatalf("second Stream failed: %v", err)
	}
	for c := range ch2 {
		if c.Err != nil {
			t.Fatalf("unexpected second stream error: %v", c.Err)
		}
	}
	mu.Lock()
	afterSecond := attempts
	mu.Unlock()
	if afterSecond != 6 {
		t.Fatalf("expected cached compat store to avoid retries on 2nd call (total 6 attempts), got %d", afterSecond)
	}
}

func TestAnthropicAndGemini_ToolChoiceNoneAndAutoDowngrade(t *testing.T) {
	t.Run("anthropic", func(t *testing.T) {
		var (
			mu       sync.Mutex
			payloads []map[string]any
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			payloads = append(payloads, body)
			call := len(payloads)
			mu.Unlock()
			if call == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"tool_choice is not supported by this proxy"}}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"anth-ok\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n"))
		}))
		defer srv.Close()

		baseURL := srv.URL
		router := NewRouter(nil, nil, srv.Client())
		model := store.Model{
			Provider:        protocol.ProviderAnthropic,
			ProviderModelID: "claude-sonnet-4-20250514",
			BaseURL:         &baseURL,
			SupportsTools:   true,
			SupportsCaching: true,
		}
		ch, err := router.Stream(context.Background(), StreamRequest{
			Model:        model,
			SystemPrefix: "sys",
			Messages:     []ChatMessage{{Role: RoleUser, Content: "summarize"}},
			Tools: []ToolDefinition{{
				Name:        "read_file",
				Description: "read",
				InputSchema: map[string]any{"type": "object"},
			}},
			ToolChoice: "none",
		})
		if err != nil {
			t.Fatalf("anthropic Stream: %v", err)
		}
		var out strings.Builder
		for c := range ch {
			if c.Err != nil {
				t.Fatalf("anthropic chunk err: %v", c.Err)
			}
			out.WriteString(c.Delta)
		}
		if out.String() != "anth-ok" {
			t.Fatalf("got %q, want anth-ok", out.String())
		}
		mu.Lock()
		defer mu.Unlock()
		if len(payloads) != 2 {
			t.Fatalf("expected 2 requests, got %d", len(payloads))
		}
		tc, ok := payloads[0]["tool_choice"].(map[string]any)
		if !ok || tc["type"] != "none" {
			t.Fatalf("expected attempt 1 tool_choice={type:none}, got %#v", payloads[0]["tool_choice"])
		}
		if _, has := payloads[1]["tool_choice"]; has {
			t.Fatalf("expected attempt 2 to omit tool_choice after refusal")
		}
		if _, hasTools := payloads[1]["tools"]; !hasTools {
			t.Fatalf("expected attempt 2 to preserve tools[]")
		}
	})

	t.Run("gemini", func(t *testing.T) {
		var (
			mu       sync.Mutex
			payloads []map[string]any
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			payloads = append(payloads, body)
			call := len(payloads)
			mu.Unlock()
			if call == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Unknown name \"toolConfig\": Cannot find field."}}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"gem-ok\"}]},\"finishReason\":\"STOP\"}]}\n\n"))
		}))
		defer srv.Close()

		baseURL := srv.URL
		router := NewRouter(nil, nil, srv.Client())
		model := store.Model{
			Provider:        protocol.ProviderGemini,
			ProviderModelID: "gemini-2.5-pro",
			BaseURL:         &baseURL,
			SupportsTools:   true,
			SupportsCaching: true,
		}
		ch, err := router.Stream(context.Background(), StreamRequest{
			Model:        model,
			SystemPrefix: "sys",
			Messages:     []ChatMessage{{Role: RoleUser, Content: "summarize"}},
			Tools: []ToolDefinition{{
				Name:        "read_file",
				Description: "read",
				InputSchema: map[string]any{"type": "object"},
			}},
			ToolChoice: "none",
		})
		if err != nil {
			t.Fatalf("gemini Stream: %v", err)
		}
		var out strings.Builder
		for c := range ch {
			if c.Err != nil {
				t.Fatalf("gemini chunk err: %v", c.Err)
			}
			out.WriteString(c.Delta)
		}
		if out.String() != "gem-ok" {
			t.Fatalf("got %q, want gem-ok", out.String())
		}
		mu.Lock()
		defer mu.Unlock()
		if len(payloads) != 2 {
			t.Fatalf("expected 2 requests, got %d", len(payloads))
		}
		tc, ok := payloads[0]["toolConfig"].(map[string]any)
		if !ok {
			t.Fatalf("expected attempt 1 toolConfig, got %#v", payloads[0]["toolConfig"])
		}
		fcc, ok := tc["functionCallingConfig"].(map[string]any)
		if !ok || fcc["mode"] != "NONE" {
			t.Fatalf("expected functionCallingConfig.mode=NONE, got %#v", tc)
		}
		if _, has := payloads[1]["toolConfig"]; has {
			t.Fatalf("expected attempt 2 to omit toolConfig after refusal")
		}
		if _, hasTools := payloads[1]["tools"]; !hasTools {
			t.Fatalf("expected attempt 2 to preserve tools[]")
		}
	})
}

func TestProviderCompatStore_IsolatesByProviderForSameBaseURLAndModelID(t *testing.T) {
	ctx := context.Background()
	cs := NewProviderCompatStore(realtime.NewMemoryStateCache())
	baseURL := "https://proxy.example.com/v1"

	anthModel := store.Model{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		BaseURL:         &baseURL,
	}
	oaiModel := store.Model{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "claude-sonnet-4",
		BaseURL:         &baseURL,
	}

	if compatStoreKey(anthModel) == compatStoreKey(oaiModel) {
		t.Fatalf("expected distinct compatStoreKey for different providers sharing baseURL+modelID")
	}

	cs.MarkRefused(ctx, anthModel, ParamCacheControl)
	if !cs.IsRefused(ctx, anthModel, ParamCacheControl) {
		t.Fatalf("expected ParamCacheControl refused for Anthropic model")
	}
	if cs.IsRefused(ctx, oaiModel, ParamCacheControl) {
		t.Fatalf("expected ParamCacheControl NOT leaked to OpenAICompat model sharing same baseURL+modelID")
	}
}
