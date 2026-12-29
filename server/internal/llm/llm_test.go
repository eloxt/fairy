package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestAnthropicProvider_CacheControlToolCallAnd4DUsage(t *testing.T) {
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `event: message_start`)
		fmt.Fprintln(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":120,"cache_creation_input_tokens":800,"cache_read_input_tokens":2400,"output_tokens":0}}}`)
		fmt.Fprintln(w, `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"Hello "}}`)
		fmt.Fprintln(w, `data: {"type":"content_block_start","content_block":{"type":"tool_use","id":"toolu_1","name":"memory_upsert","input":{}}}`)
		fmt.Fprintln(w, `data: {"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{\"scope\":\"global\",\"content\":\"likes Go\"}"}}`)
		fmt.Fprintln(w, `data: {"type":"content_block_stop"}`)
		fmt.Fprintln(w, `data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":45}}`)
		fmt.Fprintln(w, `data: {"type":"message_stop"}`)
	}))
	defer srv.Close()

	baseURL := srv.URL
	p := NewAnthropicProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderAnthropic,
			ProviderModelID: "claude-sonnet-4",
			BaseURL:         &baseURL,
			SupportsTools:   true,
			SupportsCaching: true,
			MaxOutputTokens: 1024,
		},
		SystemPrefix: "stable system prefix",
		Tools: []ToolDefinition{{
			Name:        "memory_upsert",
			Description: "save memory",
			InputSchema: map[string]any{"type": "object"},
		}},
		Messages: []ChatMessage{{Role: RoleUser, Content: "remember I like Go"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	var text strings.Builder
	var toolCalls []ToolCall
	var usage TokenUsage
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("chunk err: %v", c.Err)
		}
		text.WriteString(c.Delta)
		if c.ToolCall != nil {
			toolCalls = append(toolCalls, *c.ToolCall)
		}
		if c.Usage != nil {
			usage = *c.Usage
		}
	}

	// Verify cache_control ephemeral breakpoint on system prefix.
	sysList, ok := capturedBody["system"].([]any)
	if !ok || len(sysList) != 1 {
		t.Fatalf("expected 1 system block, got %+v", capturedBody["system"])
	}
	sysBlock := sysList[0].(map[string]any)
	cc, ok := sysBlock["cache_control"].(map[string]any)
	if !ok || cc["type"] != "ephemeral" {
		t.Fatalf("expected ephemeral cache_control on system prefix, got %+v", sysBlock)
	}

	if text.String() != "Hello " {
		t.Fatalf("text = %q, want %q", text.String(), "Hello ")
	}
	if len(toolCalls) != 1 || toolCalls[0].Name != "memory_upsert" {
		t.Fatalf("unexpected toolCalls: %+v", toolCalls)
	}
	if usage.InputTokens != 120 || usage.CacheWriteTokens != 800 || usage.CacheReadTokens != 2400 || usage.OutputTokens != 45 {
		t.Fatalf("unexpected 4D usage: %+v", usage)
	}
}

func TestOpenAICompatProvider_StreamUsageAndToolCall(t *testing.T) {
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Hi!"}}]}`)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"memory_forget","arguments":"{\"query\":"}}]}}]}`)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"coffee\"}"}}]}}]}`)
		fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":30,"prompt_tokens_details":{"cached_tokens":750}}}`)
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer srv.Close()

	baseURL := srv.URL
	p := NewOpenAICompatProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderOpenAICompat,
			ProviderModelID: "gpt-4o",
			BaseURL:         &baseURL,
			SupportsTools:   true,
		},
		SystemPrefix: "sys",
		Messages:     []ChatMessage{{Role: RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var gotText string
	var gotTools []ToolCall
	var usage TokenUsage
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("chunk err: %v", c.Err)
		}
		gotText += c.Delta
		if c.ToolCall != nil {
			gotTools = append(gotTools, *c.ToolCall)
		}
		if c.Usage != nil {
			usage = *c.Usage
		}
	}
	if opts, ok := capturedBody["stream_options"].(map[string]any); !ok || opts["include_usage"] != true {
		t.Fatalf("expected stream_options.include_usage=true, got %+v", capturedBody["stream_options"])
	}
	if gotText != "Hi!" || len(gotTools) != 1 || gotTools[0].Name != "memory_forget" {
		t.Fatalf("unexpected text=%q tools=%+v", gotText, gotTools)
	}
	if usage.InputTokens != 250 || usage.CacheReadTokens != 750 || usage.OutputTokens != 30 {
		t.Fatalf("unexpected usage: %+v", usage)
	}
}

func TestGeminiProvider_StreamFunctionCallAndCachedTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"candidates":[{"content":{"parts":[{"text":"Gemini ok"},{"functionCall":{"name":"memory_upsert","args":{"scope":"bot","content":"test"}}}]}}]}`)
		fmt.Fprintln(w, `data: {"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":500,"cachedContentTokenCount":300,"candidatesTokenCount":40}}`)
	}))
	defer srv.Close()

	baseURL := srv.URL
	p := NewGeminiProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderGemini,
			ProviderModelID: "gemini-2.5-pro",
			BaseURL:         &baseURL,
			SupportsTools:   true,
		},
		SystemPrefix: "sys",
		Messages:     []ChatMessage{{Role: RoleUser, Content: "hello"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var gotText string
	var gotTools []ToolCall
	var usage TokenUsage
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("chunk err: %v", c.Err)
		}
		gotText += c.Delta
		if c.ToolCall != nil {
			gotTools = append(gotTools, *c.ToolCall)
		}
		if c.Usage != nil {
			usage = *c.Usage
		}
	}
	if gotText != "Gemini ok" || len(gotTools) != 1 || gotTools[0].Name != "memory_upsert" {
		t.Fatalf("unexpected gemini output: text=%q tools=%+v", gotText, gotTools)
	}
	if usage.InputTokens != 200 || usage.CacheReadTokens != 300 || usage.OutputTokens != 40 {
		t.Fatalf("unexpected gemini usage: %+v", usage)
	}
}

func TestAnthropicProvider_MultiToolCallsMergedIntoSingleUserTurn(t *testing.T) {
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":50,"output_tokens":0}}}`)
		fmt.Fprintln(w, `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"Merged OK"}}`)
		fmt.Fprintln(w, `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`)
		fmt.Fprintln(w, `data: {"type":"message_stop"}`)
	}))
	defer srv.Close()

	baseURL := srv.URL
	p := NewAnthropicProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderAnthropic,
			ProviderModelID: "claude-sonnet-4",
			BaseURL:         &baseURL,
			SupportsTools:   true,
			MaxOutputTokens: 1024,
		},
		SystemPrefix: "sys",
		Messages: []ChatMessage{
			{Role: RoleUser, Content: "save two preferences"},
			{
				Role: RoleAssistant,
				ToolCalls: []ToolCall{
					{ID: "toolu_a", Name: "memory_upsert", Arguments: json.RawMessage(`{"scope":"global","content":"likes tea"}`)},
					{ID: "toolu_b", Name: "memory_upsert", Arguments: json.RawMessage(`{"scope":"global","content":"likes Go"}`)},
				},
			},
			{Role: RoleTool, ToolResult: &ToolResult{CallID: "toolu_a", Name: "memory_upsert", Content: `{"ok":1}`}},
			{Role: RoleTool, ToolResult: &ToolResult{CallID: "toolu_b", Name: "memory_upsert", Content: `{"ok":2}`}},
		},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("chunk err: %v", c.Err)
		}
	}

	msgs, ok := capturedBody["messages"].([]any)
	if !ok {
		t.Fatalf("missing messages array: %+v", capturedBody)
	}
	// Expect exactly 3 messages: [user, assistant, user(2 tool_result blocks)]
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages (consecutive tool results merged into 1 user turn), got %d: %+v", len(msgs), msgs)
	}
	lastMsg, ok := msgs[2].(map[string]any)
	if !ok || lastMsg["role"] != "user" {
		t.Fatalf("expected 3rd message to have role=user, got %+v", msgs[2])
	}
	blocks, ok := lastMsg["content"].([]any)
	if !ok || len(blocks) != 2 {
		t.Fatalf("expected 2 merged tool_result blocks in single user turn, got %+v", lastMsg["content"])
	}
	b0 := blocks[0].(map[string]any)
	b1 := blocks[1].(map[string]any)
	if b0["type"] != "tool_result" || b0["tool_use_id"] != "toolu_a" || b1["type"] != "tool_result" || b1["tool_use_id"] != "toolu_b" {
		t.Fatalf("unexpected merged tool_result blocks: %+v", blocks)
	}
}

func TestGeminiProvider_MultiToolCallsMergedIntoSingleUserTurn(t *testing.T) {
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"candidates":[{"content":{"parts":[{"text":"Merged Gemini OK"}]}}]}`)
		fmt.Fprintln(w, `data: {"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":5}}`)
	}))
	defer srv.Close()

	baseURL := srv.URL
	p := NewGeminiProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderGemini,
			ProviderModelID: "gemini-2.5-pro",
			BaseURL:         &baseURL,
			SupportsTools:   true,
		},
		SystemPrefix: "sys",
		Messages: []ChatMessage{
			{Role: RoleUser, Content: "save two preferences"},
			{
				Role: RoleAssistant,
				ToolCalls: []ToolCall{
					{ID: "gc_1", Name: "memory_upsert", Arguments: json.RawMessage(`{"content":"A"}`)},
					{ID: "gc_2", Name: "memory_upsert", Arguments: json.RawMessage(`{"content":"B"}`)},
				},
			},
			{Role: RoleTool, ToolResult: &ToolResult{CallID: "gc_1", Name: "memory_upsert", Content: `{"ok":1}`}},
			{Role: RoleTool, ToolResult: &ToolResult{CallID: "gc_2", Name: "memory_upsert", Content: `{"ok":2}`}},
		},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("chunk err: %v", c.Err)
		}
	}

	contents, ok := capturedBody["contents"].([]any)
	if !ok {
		t.Fatalf("missing contents array: %+v", capturedBody)
	}
	// Expect exactly 3 entries: [user, model, user(2 functionResponse parts)]
	if len(contents) != 3 {
		t.Fatalf("expected 3 content turns (consecutive tool results merged into 1 user turn), got %d: %+v", len(contents), contents)
	}
	lastTurn, ok := contents[2].(map[string]any)
	if !ok || lastTurn["role"] != "user" {
		t.Fatalf("expected 3rd turn role=user, got %+v", contents[2])
	}
	parts, ok := lastTurn["parts"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("expected 2 merged functionResponse parts, got %+v", lastTurn["parts"])
	}
	for i, rawPart := range parts {
		part := rawPart.(map[string]any)
		fr, ok := part["functionResponse"].(map[string]any)
		if !ok || fr["name"] != "memory_upsert" {
			t.Fatalf("part %d missing functionResponse: %+v", i, part)
		}
	}
}

func TestGeminiEmbedder_BatchEmbedContents(t *testing.T) {
	var capturedPath string
	var capturedQuery string
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedQuery = r.URL.RawQuery
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"embeddings":[{"values":[0.1,0.2,0.3]},{"values":[0.4,0.5,0.6]}]}`))
	}))
	defer srv.Close()

	emb := NewGeminiEmbedder(srv.Client())
	res, err := emb.Embed(context.Background(), EmbedRequest{
		Config: protocol.EmbeddingModelConfig{
			Provider:        "gemini",
			BaseURL:         srv.URL,
			ProviderModelID: "text-embedding-004",
			APIKeyRef:       "literal-gemini-key",
			Dimensions:      3,
		},
		Texts: []string{"hello world", "second text"},
	})
	if err != nil {
		t.Fatalf("GeminiEmbedder.Embed: %v", err)
	}
	if capturedPath != "/v1beta/models/text-embedding-004:batchEmbedContents" {
		t.Fatalf("unexpected path: %s", capturedPath)
	}
	if !strings.Contains(capturedQuery, "key=literal-gemini-key") {
		t.Fatalf("expected api key query param, got %q", capturedQuery)
	}
	reqs, ok := capturedBody["requests"].([]any)
	if !ok || len(reqs) != 2 {
		t.Fatalf("expected 2 batch requests, got %+v", capturedBody)
	}
	firstReq := reqs[0].(map[string]any)
	if firstReq["outputDimensionality"] != float64(3) {
		t.Fatalf("expected outputDimensionality=3, got %+v", firstReq["outputDimensionality"])
	}
	if len(res.Vectors) != 2 || len(res.Vectors[0]) != 3 || res.Vectors[1][2] != 0.6 {
		t.Fatalf("unexpected vectors: %+v", res.Vectors)
	}
	if res.InputTokens <= 0 {
		t.Fatalf("expected positive InputTokens, got %d", res.InputTokens)
	}
}

type countingRoundTripper struct {
	calls atomic.Int32
}

func (rt *countingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.calls.Add(1)
	return nil, fmt.Errorf("unexpected outbound HTTP call to %s", req.URL.String())
}

func TestRouterEmbedAndBill_UnconfiguredShortCircuitsZeroOutboundHTTP(t *testing.T) {
	ctx := context.Background()

	t.Run("empty_system_settings", func(t *testing.T) {
		st := store.NewMemoryStore()
		rt := &countingRoundTripper{}
		router := NewRouter(st, nil, &http.Client{Transport: rt})

		vecs, err := router.EmbedAndBill(ctx, "u1", nil, nil, []string{"hello world"})
		if err != nil {
			t.Fatalf("expected nil err when unconfigured, got %v", err)
		}
		if vecs != nil {
			t.Fatalf("expected nil vectors when unconfigured, got %+v", vecs)
		}
		if rt.calls.Load() != 0 {
			t.Fatalf("expected 0 outbound HTTP calls, got %d", rt.calls.Load())
		}
	})

	t.Run("embedding_config_disabled", func(t *testing.T) {
		st := store.NewMemoryStore()
		raw, _ := json.Marshal(config.StoredEmbeddingConfig{
			Provider:        "openai_compat",
			BaseURL:         "https://api.openai.com/v1",
			ProviderModelID: "text-embedding-3-small",
			Enabled:         false,
		})
		_, _ = st.SetSetting(ctx, "embedding_config", raw)
		rt := &countingRoundTripper{}
		router := NewRouter(st, nil, &http.Client{Transport: rt})

		vecs, err := router.EmbedAndBill(ctx, "u1", nil, nil, []string{"hello world"})
		if err != nil || vecs != nil || rt.calls.Load() != 0 {
			t.Fatalf("expected nil,nil and 0 HTTP calls when disabled; got vecs=%v err=%v calls=%d", vecs, err, rt.calls.Load())
		}
	})

	t.Run("legacy_embedding_model_empty_provider_model_id", func(t *testing.T) {
		st := store.NewMemoryStore()
		raw, _ := json.Marshal(protocol.EmbeddingModelConfig{
			Provider:        "openai_compat",
			BaseURL:         "https://api.openai.com/v1",
			ProviderModelID: "",
		})
		_, _ = st.SetSetting(ctx, "embedding_model", raw)
		rt := &countingRoundTripper{}
		router := NewRouter(st, nil, &http.Client{Transport: rt})

		vecs, err := router.EmbedAndBill(ctx, "u1", nil, nil, []string{"hello world"})
		if err != nil || vecs != nil || rt.calls.Load() != 0 {
			t.Fatalf("expected nil,nil and 0 HTTP calls when provider_model_id empty; got vecs=%v err=%v calls=%d", vecs, err, rt.calls.Load())
		}
	})

	t.Run("embedding_config_db_key_literal_never_resolves_host_env", func(t *testing.T) {
		const (
			envName    = "FAIRY_TEST_HOST_SECRET"
			hostSecret = "top-secret-host-token-999"
			literalRef = "ENV:FAIRY_TEST_HOST_SECRET"
		)
		t.Setenv(envName, hostSecret)
		secretKey := "test-router-secret-32-bytes-min!"
		enc, err := config.EncryptSecret(secretKey, literalRef)
		if err != nil {
			t.Fatalf("encrypt secret: %v", err)
		}

		for _, prov := range []protocol.ModelProvider{protocol.ProviderOpenAICompat, protocol.ProviderGemini} {
			var gotAuth, gotQueryKey string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth = r.Header.Get("Authorization")
				gotQueryKey = r.URL.Query().Get("key")
				w.Header().Set("Content-Type", "application/json")
				if prov == protocol.ProviderGemini {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"embeddings": []map[string]any{{"values": []float32{0.5, 0.5}}},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data":  []map[string]any{{"index": 0, "embedding": []float32{0.5, 0.5}}},
					"usage": map[string]any{"prompt_tokens": 1},
				})
			}))
			st := store.NewMemoryStore()
			raw, _ := json.Marshal(config.StoredEmbeddingConfig{
				Provider:         string(prov),
				BaseURL:          srv.URL,
				ProviderModelID:  "embed-model",
				APIKeyCiphertext: enc,
				Dimensions:       2,
				Enabled:          true,
			})
			_, _ = st.SetSetting(ctx, "embedding_config", raw)
			router := NewRouter(st, nil, srv.Client())
			router.SetSecretKey(secretKey)

			vecs, err := router.EmbedAndBill(ctx, "u1", nil, nil, []string{"hello"})
			srv.Close()
			if err != nil || len(vecs) != 1 {
				t.Fatalf("provider=%s EmbedAndBill failed: vecs=%v err=%v", prov, vecs, err)
			}
			if strings.Contains(gotAuth, hostSecret) || strings.Contains(gotQueryKey, hostSecret) {
				t.Fatalf("provider=%s leaked host env secret! auth=%q key=%q", prov, gotAuth, gotQueryKey)
			}
			if prov == protocol.ProviderGemini {
				if gotQueryKey != literalRef {
					t.Fatalf("gemini expected literal query key %q, got %q", literalRef, gotQueryKey)
				}
			} else if gotAuth != "Bearer "+literalRef {
				t.Fatalf("openai expected literal auth %q, got %q", "Bearer "+literalRef, gotAuth)
			}
		}
	})
}

func TestAnthropicProvider_ConsecutiveEmptyUserSkipped(t *testing.T) {
	msgs := buildAnthropicMessages([]ChatMessage{
		{Role: RoleUser, Content: "first"},
		{Role: RoleUser, Content: ""},
		{Role: RoleUser, Content: "second"},
	})
	if len(msgs) != 1 || msgs[0]["role"] != "user" {
		t.Fatalf("expected 1 merged user turn, got %+v", msgs)
	}
	blocks, ok := msgs[0]["content"].([]map[string]any)
	if !ok || len(blocks) != 2 {
		t.Fatalf("expected exactly 2 non-empty text blocks, got %+v", msgs[0]["content"])
	}
	if blocks[0]["text"] != "first" || blocks[1]["text"] != "second" {
		t.Fatalf("unexpected text blocks: %+v", blocks)
	}
}

func TestMultimodalProviders_AnthropicOpenAIGeminiEncodeImageParts(t *testing.T) {
	imgBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	multimodalMsg := ChatMessage{
		Role: RoleUser,
		Parts: []ContentPart{
			{Type: ContentPartText, Text: "Describe this screenshot"},
			{Type: ContentPartImage, MIMEType: "image/png", Data: imgBytes},
		},
	}

	// 1. Anthropic: base64 image source block alongside text block.
	anthMsgs := buildAnthropicMessages([]ChatMessage{multimodalMsg})
	if len(anthMsgs) != 1 || anthMsgs[0]["role"] != "user" {
		t.Fatalf("anthropic unexpected messages: %+v", anthMsgs)
	}
	anthBlocks, ok := anthMsgs[0]["content"].([]map[string]any)
	if !ok || len(anthBlocks) != 2 {
		t.Fatalf("anthropic expected 2 content blocks, got %+v", anthMsgs[0]["content"])
	}
	if anthBlocks[0]["type"] != "text" || anthBlocks[0]["text"] != "Describe this screenshot" {
		t.Fatalf("anthropic block[0] = %+v", anthBlocks[0])
	}
	if anthBlocks[1]["type"] != "image" {
		t.Fatalf("anthropic block[1] expected image, got %+v", anthBlocks[1])
	}
	src, _ := anthBlocks[1]["source"].(map[string]any)
	if src["type"] != "base64" || src["media_type"] != "image/png" || src["data"] == "" {
		t.Fatalf("anthropic image source invalid: %+v", src)
	}

	// 2. Gemini: inline_data part alongside text part.
	gemContents := buildGeminiContents([]ChatMessage{multimodalMsg})
	if len(gemContents) != 1 || gemContents[0]["role"] != "user" {
		t.Fatalf("gemini unexpected contents: %+v", gemContents)
	}
	gemParts, ok := gemContents[0]["parts"].([]map[string]any)
	if !ok || len(gemParts) != 2 {
		t.Fatalf("gemini expected 2 parts, got %+v", gemContents[0]["parts"])
	}
	if gemParts[0]["text"] != "Describe this screenshot" {
		t.Fatalf("gemini part[0] = %+v", gemParts[0])
	}
	inlineData, ok := gemParts[1]["inline_data"].(map[string]any)
	if !ok || inlineData["mime_type"] != "image/png" || inlineData["data"] == "" {
		t.Fatalf("gemini inline_data invalid: %+v", gemParts[1])
	}

	// 3. OpenAI-compat: sends array content with data URI image_url for multimodal, plain string for text-only.
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Looks good"}}]}`)
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer srv.Close()

	baseURL := srv.URL
	p := NewOpenAICompatProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderOpenAICompat,
			ProviderModelID: "gpt-4o",
			BaseURL:         &baseURL,
			SupportsVision:  true,
		},
		SystemPrefix: "sys",
		Messages: []ChatMessage{
			{Role: RoleUser, Content: "plain text turn"},
			{Role: RoleAssistant, Content: "ack"},
			multimodalMsg,
		},
	})
	if err != nil {
		t.Fatalf("OpenAI Stream: %v", err)
	}
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("OpenAI chunk err: %v", c.Err)
		}
	}
	oaMsgs, ok := capturedBody["messages"].([]any)
	if !ok || len(oaMsgs) != 4 { // system + 3 messages
		t.Fatalf("OpenAI expected 4 messages, got %+v", capturedBody["messages"])
	}
	// Plain text turn must remain plain string content.
	if _, isStr := oaMsgs[1].(map[string]any)["content"].(string); !isStr {
		t.Fatalf("OpenAI text-only turn must keep string content, got %T", oaMsgs[1].(map[string]any)["content"])
	}
	// Multimodal turn must be array content with text + image_url data URI.
	mmContent, ok := oaMsgs[3].(map[string]any)["content"].([]any)
	if !ok || len(mmContent) != 2 {
		t.Fatalf("OpenAI multimodal turn expected 2 parts, got %+v", oaMsgs[3])
	}
	imgPart := mmContent[1].(map[string]any)
	if imgPart["type"] != "image_url" {
		t.Fatalf("OpenAI img part type = %v", imgPart["type"])
	}
	imgURL := imgPart["image_url"].(map[string]any)["url"].(string)
	if !strings.HasPrefix(imgURL, "data:image/png;base64,") {
		t.Fatalf("OpenAI image_url missing data URI prefix: %q", imgURL)
	}
}
