package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestOpenAIResponses_RequestPayload_StatelessFlattenedToolsMultimodal(t *testing.T) {
	var (
		gotPath string
		payload map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&payload)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":100,\"output_tokens\":10}}}\n\n"))
	}))
	defer srv.Close()

	baseURL := srv.URL + "/v1"
	p := NewOpenAIResponsesProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderOpenAICompat,
			ProviderModelID: "gpt-5",
			APIFormat:       string(protocol.ModelAPIFormatOpenAIResponses),
			BaseURL:         &baseURL,
			SupportsTools:   true,
			SupportsCaching: true,
		},
		SystemPrefix:  "Static instructions.",
		SystemDynamic: "Dynamic context.",
		CacheKey:      "fairy:v27:resp-key",
		ToolChoice:    "none",
		Tools: []ToolDefinition{{
			Name:        "fetch_page",
			Description: "Fetch a web page",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"url": map[string]any{"type": "string"}}},
		}},
		Messages: []ChatMessage{
			{
				Role: RoleUser,
				Parts: []ContentPart{
					{Type: ContentPartText, Text: "Inspect this screenshot"},
					{Type: ContentPartImage, MIMEType: "image/png", Data: []byte("png-bytes")},
				},
			},
			{
				Role:    RoleAssistant,
				Content: "Calling fetch_page",
				ReasoningItems: []ReasoningItem{{
					ID:               "rs_1",
					EncryptedContent: "enc_blob_abc",
				}},
				ToolCalls: []ToolCall{{
					ID:        "call_1",
					Name:      "fetch_page",
					Arguments: json.RawMessage(`{"url":"https://example.com"}`),
				}},
			},
			{
				Role: RoleTool,
				ToolResult: &ToolResult{
					CallID:  "call_1",
					Name:    "fetch_page",
					Content: "rendered ok",
					Images: []ContentPart{{
						Type:     ContentPartImage,
						MIMEType: "image/jpeg",
						Data:     []byte("jpg-bytes"),
					}},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("unexpected chunk err: %v", c.Err)
		}
	}

	if gotPath != "/v1/responses" {
		t.Fatalf("got path %q, want /v1/responses", gotPath)
	}
	if storeVal, ok := payload["store"].(bool); !ok || storeVal != false {
		t.Fatalf("expected store=false, got %#v", payload["store"])
	}
	inc, ok := payload["include"].([]any)
	if !ok || len(inc) != 1 || inc[0] != "reasoning.encrypted_content" {
		t.Fatalf("expected include=[reasoning.encrypted_content], got %#v", payload["include"])
	}
	if instr, _ := payload["instructions"].(string); !strings.Contains(instr, "Static instructions.") || !strings.Contains(instr, "Dynamic context.") {
		t.Fatalf("unexpected instructions: %q", instr)
	}
	if pk, _ := payload["prompt_cache_key"].(string); pk != "fairy:v27:resp-key" {
		t.Fatalf("expected prompt_cache_key, got %#v", payload["prompt_cache_key"])
	}
	if ret, _ := payload["prompt_cache_retention"].(string); ret != "24h" {
		t.Fatalf("expected prompt_cache_retention=24h for gpt-5, got %#v", payload["prompt_cache_retention"])
	}
	if tc, _ := payload["tool_choice"].(string); tc != "none" {
		t.Fatalf("expected tool_choice=none, got %#v", payload["tool_choice"])
	}

	// Flattened tools[] (no nested "function" object).
	tools := payload["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(tools))
	}
	tool0 := tools[0].(map[string]any)
	if tool0["type"] != "function" || tool0["name"] != "fetch_page" {
		t.Fatalf("unexpected flattened tool: %#v", tool0)
	}
	if _, nestedFn := tool0["function"]; nestedFn {
		t.Fatalf("Responses API tools[] must be flattened (no nested function key): %#v", tool0)
	}

	// Verify input[] items: user message (input_text + input_image), reasoning, assistant message, function_call, function_call_output (with image).
	inputItems := payload["input"].([]any)
	if len(inputItems) != 5 {
		t.Fatalf("expected 5 input items (user, reasoning, assistant, function_call, function_call_output), got %d: %#v", len(inputItems), inputItems)
	}
	userContent := inputItems[0].(map[string]any)["content"].([]any)
	if userContent[0].(map[string]any)["type"] != "input_text" || userContent[1].(map[string]any)["type"] != "input_image" {
		t.Fatalf("expected input_text + input_image in user message, got %#v", userContent)
	}
	reasoningItem := inputItems[1].(map[string]any)
	if reasoningItem["type"] != "reasoning" || reasoningItem["encrypted_content"] != "enc_blob_abc" {
		t.Fatalf("expected reasoning item passthrough, got %#v", reasoningItem)
	}
	fnCall := inputItems[3].(map[string]any)
	if fnCall["type"] != "function_call" || fnCall["call_id"] != "call_1" || fnCall["name"] != "fetch_page" {
		t.Fatalf("unexpected function_call item: %#v", fnCall)
	}
	fnOut := inputItems[4].(map[string]any)
	if fnOut["type"] != "function_call_output" || fnOut["call_id"] != "call_1" {
		t.Fatalf("unexpected function_call_output item: %#v", fnOut)
	}
	outParts, ok := fnOut["output"].([]any)
	if !ok || len(outParts) != 2 || outParts[1].(map[string]any)["type"] != "input_image" {
		t.Fatalf("expected multimodal function_call_output with input_image, got %#v", fnOut["output"])
	}
}

func TestOpenAIResponses_SSEStateMachine_TextToolCallsReasoningAndUsage(t *testing.T) {
	sse := strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1","encrypted_content":"enc_xyz"}}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"Hello "}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"world"}`,
		``,
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_42","name":"get_weather","arguments":""}}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_1","delta":"{\"city\":"}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_1","delta":"\"Tokyo\"}"}`,
		``,
		`event: response.function_call_arguments.done`,
		`data: {"type":"response.function_call_arguments.done","output_index":1,"item_id":"fc_1","arguments":"{\"city\":\"Tokyo\"}"}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_42","name":"get_weather","arguments":"{\"city\":\"Tokyo\"}","status":"completed"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":1000,"output_tokens":150,"input_tokens_details":{"cached_tokens":700}}}}`,
		``,
	}, "\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(sse))
	}))
	defer srv.Close()

	baseURL := srv.URL
	p := NewOpenAIResponsesProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model:    store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-5", BaseURL: &baseURL},
		Messages: []ChatMessage{{Role: RoleUser, Content: "weather?"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	var (
		text       strings.Builder
		toolCalls  []*ToolCall
		reasonings []*ReasoningItem
		finalUsage *TokenUsage
		stopReason string
	)
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("unexpected err: %v", c.Err)
		}
		text.WriteString(c.Delta)
		if c.ToolCall != nil {
			toolCalls = append(toolCalls, c.ToolCall)
		}
		if c.ReasoningItem != nil {
			reasonings = append(reasonings, c.ReasoningItem)
		}
		if c.Done {
			finalUsage = c.Usage
			stopReason = c.StopReason
		}
	}

	if text.String() != "Hello world" {
		t.Fatalf("text = %q, want Hello world", text.String())
	}
	if len(reasonings) != 1 || reasonings[0].EncryptedContent != "enc_xyz" {
		t.Fatalf("unexpected reasoning items: %#v", reasonings)
	}
	if len(toolCalls) != 1 || toolCalls[0].ID != "call_42" || toolCalls[0].Name != "get_weather" || string(toolCalls[0].Arguments) != `{"city":"Tokyo"}` {
		t.Fatalf("unexpected tool calls: %#v", toolCalls)
	}
	if stopReason != "tool_calls" {
		t.Fatalf("stopReason = %q, want tool_calls", stopReason)
	}
	if finalUsage == nil || finalUsage.InputTokens != 300 || finalUsage.CacheReadTokens != 700 || finalUsage.OutputTokens != 150 {
		t.Fatalf("unexpected normalized usage: %+v", finalUsage)
	}
}

func TestOpenAIResponses_RunawayToolArgsDetector(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"id\":\"fc_run\",\"call_id\":\"call_run\",\"name\":\"write_file\",\"arguments\":\"\"}}\n\n"))
		chunk := strings.Repeat("repeat_pattern_12345_", 10)
		for i := 0; i < 100; i++ {
			deltaJSON, _ := json.Marshal(chunk)
			_, _ = fmt.Fprintf(w, "event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"item_id\":\"fc_run\",\"delta\":%s}\n\n", deltaJSON)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	baseURL := srv.URL
	p := NewOpenAIResponsesProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model:    store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-5", BaseURL: &baseURL},
		Messages: []ChatMessage{{Role: RoleUser, Content: "write"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	var gotErr error
	for c := range ch {
		if c.Err != nil {
			gotErr = c.Err
			break
		}
	}
	var runawayErr *RunawayToolArgsError
	if !errors.As(gotErr, &runawayErr) {
		t.Fatalf("expected RunawayToolArgsError, got %v", gotErr)
	}
	if runawayErr.ToolName != "write_file" {
		t.Fatalf("expected ToolName=write_file, got %q", runawayErr.ToolName)
	}
}

func TestOpenAIResponses_IncompleteCutoffToolCallError(t *testing.T) {
	sse := strings.Join([]string{
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_cut","call_id":"call_cut","name":"edit_file","arguments":""}}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_cut","delta":"{\"path\":\"a.go\",\"content\":\"trun"}`,
		``,
		`event: response.incomplete`,
		`data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`,
		``,
	}, "\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(sse))
	}))
	defer srv.Close()

	baseURL := srv.URL
	p := NewOpenAIResponsesProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model:    store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-5", BaseURL: &baseURL},
		Messages: []ChatMessage{{Role: RoleUser, Content: "edit"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var gotErr error
	for c := range ch {
		if c.Err != nil {
			gotErr = c.Err
			break
		}
	}
	var cutoffErr *CutoffToolCallError
	if !errors.As(gotErr, &cutoffErr) {
		t.Fatalf("expected CutoffToolCallError, got %v", gotErr)
	}
	if cutoffErr.StopReason != "max_output_tokens" || cutoffErr.ToolName != "edit_file" {
		t.Fatalf("unexpected CutoffToolCallError: %+v", cutoffErr)
	}
}

func TestOpenAIResponses_SSEFailedParamRefusedRetry(t *testing.T) {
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

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if call == 1 {
			_, _ = w.Write([]byte("event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"message\":\"Unsupported parameter: include\",\"param\":\"include\"}}}\n\n"))
			return
		}
		_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"retried-ok\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"))
	}))
	defer srv.Close()

	baseURL := srv.URL
	router := NewRouter(nil, nil, srv.Client())
	router.SetStateCache(realtime.NewMemoryStateCache())
	model := store.Model{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-5",
		APIFormat:       string(protocol.ModelAPIFormatOpenAIResponses),
		BaseURL:         &baseURL,
		SupportsCaching: true,
	}

	ch, err := router.Stream(context.Background(), StreamRequest{
		Model:    model,
		Messages: []ChatMessage{{Role: RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var text strings.Builder
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("unexpected err: %v", c.Err)
		}
		text.WriteString(c.Delta)
	}
	if text.String() != "retried-ok" {
		t.Fatalf("text = %q, want retried-ok", text.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(payloads) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(payloads))
	}
	if _, hasInc := payloads[0]["include"]; !hasInc {
		t.Fatalf("expected attempt 1 to include 'include'")
	}
	if _, hasInc := payloads[1]["include"]; hasInc {
		t.Fatalf("expected attempt 2 to strip 'include'")
	}
	if !router.CompatStore().IsRefused(context.Background(), model, ParamInclude) {
		t.Fatalf("expected ParamInclude to be recorded in CompatStore")
	}
}

func TestOpenAIResponses_MisconfiguredRelayFallback(t *testing.T) {
	modes := []struct {
		name   string
		status int
		body   string
	}{
		{"http_404", http.StatusNotFound, `{"error":{"message":"404 not found"}}`},
		{"http_405", http.StatusMethodNotAllowed, `method not allowed`},
		{"http_501", http.StatusNotImplemented, `not implemented`},
		{"http_200_chat_completion_chunk", http.StatusOK, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"delta\":{\"content\":\"wrong\"}}]}\n\n"},
	}

	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu             sync.Mutex
				responsesHits  int
				completionsHit int
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				switch r.URL.Path {
				case "/v1/responses":
					responsesHits++
				case "/v1/chat/completions":
					completionsHit++
				}
				mu.Unlock()

				if r.URL.Path == "/v1/responses" {
					if tc.status == http.StatusOK {
						w.Header().Set("Content-Type", "text/event-stream")
					}
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"fallback-chat-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
			}))
			defer srv.Close()

			baseURL := srv.URL + "/v1"
			router := NewRouter(nil, nil, srv.Client())
			router.SetStateCache(realtime.NewMemoryStateCache())
			model := store.Model{
				Provider:        protocol.ProviderOpenAICompat,
				ProviderModelID: "gpt-5",
				APIFormat:       string(protocol.ModelAPIFormatAuto),
				BaseURL:         &baseURL,
				SupportsCaching: true,
			}

			// First call hits /responses, detects unsupported/mismatch, transparently falls back to /chat/completions.
			ch, err := router.Stream(context.Background(), StreamRequest{
				Model:    model,
				Messages: []ChatMessage{{Role: RoleUser, Content: "hi"}},
			})
			if err != nil {
				t.Fatalf("first Stream: %v", err)
			}
			var out strings.Builder
			for c := range ch {
				if c.Err != nil {
					t.Fatalf("first Stream chunk err: %v", c.Err)
				}
				out.WriteString(c.Delta)
			}
			if out.String() != "fallback-chat-ok" {
				t.Fatalf("got %q, want fallback-chat-ok", out.String())
			}
			if !router.CompatStore().IsRefused(context.Background(), model, ParamResponsesUnsupported) {
				t.Fatalf("expected ParamResponsesUnsupported recorded in CompatStore")
			}

			// Second call must bypass /responses completely and go directly to /chat/completions.
			ch2, err := router.Stream(context.Background(), StreamRequest{
				Model:    model,
				Messages: []ChatMessage{{Role: RoleUser, Content: "hi again"}},
			})
			if err != nil {
				t.Fatalf("second Stream: %v", err)
			}
			for c := range ch2 {
				if c.Err != nil {
					t.Fatalf("second Stream chunk err: %v", c.Err)
				}
			}

			mu.Lock()
			defer mu.Unlock()
			if responsesHits != 1 {
				t.Fatalf("expected /responses to be hit only once before caching fallback, got %d", responsesHits)
			}
			if completionsHit != 2 {
				t.Fatalf("expected /chat/completions to be hit twice, got %d", completionsHit)
			}
		})
	}
}

func TestRouter_APIFormatRoutingMatrix(t *testing.T) {
	officialURL := "https://api.openai.com/v1"
	relayURL := "https://relay.example.com/v1"

	cases := []struct {
		name      string
		model     store.Model
		refused   map[CompatParam]bool
		wantResps bool
	}{
		{
			name:      "explicit openai_chat overrides gpt-5",
			model:     store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-5", APIFormat: string(protocol.ModelAPIFormatOpenAIChat), BaseURL: &officialURL},
			wantResps: false,
		},
		{
			name:      "explicit openai_responses forces responses for custom model",
			model:     store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "my-custom-model", APIFormat: string(protocol.ModelAPIFormatOpenAIResponses), BaseURL: &relayURL},
			wantResps: true,
		},
		{
			name:      "auto official openai uses responses",
			model:     store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4o", APIFormat: string(protocol.ModelAPIFormatAuto), BaseURL: &officialURL},
			wantResps: true,
		},
		{
			name:      "auto gpt-5 on relay prefers responses",
			model:     store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "openai/gpt-5", APIFormat: "", BaseURL: &relayURL},
			wantResps: true,
		},
		{
			name:      "auto o3-mini on relay prefers responses",
			model:     store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "o3-mini", APIFormat: "auto", BaseURL: &relayURL},
			wantResps: true,
		},
		{
			name:      "auto gpt-4.1 on relay prefers responses",
			model:     store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4.1-mini", APIFormat: "auto", BaseURL: &relayURL},
			wantResps: true,
		},
		{
			name:      "auto deepseek on relay uses chat completions",
			model:     store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "deepseek-chat", APIFormat: "auto", BaseURL: &relayURL},
			wantResps: false,
		},
		{
			name:      "auto claude on openrouter uses chat completions",
			model:     store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "anthropic/claude-sonnet-4", APIFormat: "auto", BaseURL: &relayURL},
			wantResps: false,
		},
		{
			name:      "responses_unsupported forces chat completions even for gpt-5",
			model:     store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-5", APIFormat: "auto", BaseURL: &relayURL},
			refused:   map[CompatParam]bool{ParamResponsesUnsupported: true},
			wantResps: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldUseOpenAIResponses(tc.model, tc.refused); got != tc.wantResps {
				t.Fatalf("shouldUseOpenAIResponses() = %v, want %v", got, tc.wantResps)
			}
		})
	}
}

func TestOpenAIResponses_HTTP200HTMLTriggersFallbackToChatCompletions(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        string
	}{
		{
			name:        "text_html_content_type",
			contentType: "text/html; charset=utf-8",
			body:        "<html><body>Nginx SPA Fallback</body></html>",
		},
		{
			name:        "sse_content_type_with_doctype_html_body",
			contentType: "text/event-stream",
			body:        "<!DOCTYPE html>\n<html><body>Not Found</body></html>\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu             sync.Mutex
				responsesHits  int
				completionsHit int
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				switch r.URL.Path {
				case "/v1/responses":
					responsesHits++
					mu.Unlock()
					w.Header().Set("Content-Type", tc.contentType)
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(tc.body))
				case "/v1/chat/completions":
					completionsHit++
					mu.Unlock()
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"html-fallback-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
				default:
					mu.Unlock()
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			baseURL := srv.URL + "/v1"
			router := NewRouter(nil, nil, srv.Client())
			router.SetStateCache(realtime.NewMemoryStateCache())
			model := store.Model{
				Provider:        protocol.ProviderOpenAICompat,
				ProviderModelID: "gpt-5",
				APIFormat:       string(protocol.ModelAPIFormatAuto),
				BaseURL:         &baseURL,
				SupportsCaching: true,
			}

			ch, err := router.Stream(context.Background(), StreamRequest{
				Model:    model,
				Messages: []ChatMessage{{Role: RoleUser, Content: "hi"}},
			})
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			var out strings.Builder
			for c := range ch {
				if c.Err != nil {
					t.Fatalf("chunk err: %v", c.Err)
				}
				out.WriteString(c.Delta)
			}
			if out.String() != "html-fallback-ok" {
				t.Fatalf("got %q, want html-fallback-ok", out.String())
			}
			if !router.CompatStore().IsRefused(context.Background(), model, ParamResponsesUnsupported) {
				t.Fatalf("expected ParamResponsesUnsupported cached after HTTP 200 HTML")
			}
			mu.Lock()
			defer mu.Unlock()
			if responsesHits != 1 || completionsHit != 1 {
				t.Fatalf("expected responsesHits=1 completionsHit=1, got %d / %d", responsesHits, completionsHit)
			}
		})
	}
}

func TestOpenAIResponses_FunctionCallArgsDeltaNilOutputIndexNoCollision(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		sse := strings.Join([]string{
			`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_a","arguments":""}}`,
			``,
			`data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":"{\"a\":1}"}`,
			``,
			// Second tool arrives via delta WITHOUT output_index and with distinct item_id -> must NOT overwrite toolsByIndex[0]!
			`data: {"type":"response.function_call_arguments.delta","item_id":"fc_2","delta":"{\"b\":2}"}`,
			``,
			`data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_a","arguments":"{\"a\":1}"}}`,
			``,
			`data: {"type":"response.output_item.done","item":{"type":"function_call","id":"fc_2","call_id":"call_2","name":"tool_b","arguments":"{\"b\":2}"}}`,
			``,
			`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`,
			``,
		}, "\n")
		_, _ = w.Write([]byte(sse))
	}))
	defer srv.Close()

	baseURL := srv.URL
	p := NewOpenAIResponsesProvider(srv.Client())
	ch, err := p.Stream(context.Background(), StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderOpenAICompat,
			ProviderModelID: "gpt-5",
			BaseURL:         &baseURL,
			SupportsTools:   true,
		},
		Messages: []ChatMessage{{Role: RoleUser, Content: "run two tools"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var calls []ToolCall
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("chunk err: %v", c.Err)
		}
		if c.ToolCall != nil {
			calls = append(calls, *c.ToolCall)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 distinct tool calls, got %d: %+v", len(calls), calls)
	}
	if calls[0].ID != "call_1" || calls[0].Name != "tool_a" || string(calls[0].Arguments) != `{"a":1}` {
		t.Fatalf("tool 0 corrupted: %+v", calls[0])
	}
	if calls[1].ID != "call_2" || calls[1].Name != "tool_b" || string(calls[1].Arguments) != `{"b":2}` {
		t.Fatalf("tool 1 corrupted: %+v", calls[1])
	}
}
