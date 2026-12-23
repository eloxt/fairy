package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
