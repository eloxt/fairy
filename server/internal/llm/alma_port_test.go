package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func countCacheControlMarkers(v any) int {
	switch x := v.(type) {
	case map[string]any:
		n := 0
		for k, val := range x {
			if k == "cache_control" {
				n++
			}
			n += countCacheControlMarkers(val)
		}
		return n
	case []any:
		n := 0
		for _, item := range x {
			n += countCacheControlMarkers(item)
		}
		return n
	default:
		return 0
	}
}

func TestAnthropic_DualSystemBlockAndCacheBreakpointBudget(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name         string
		msgCount     int
		withTools    bool
		disableCache bool
		wantMax      int
		wantExact    int
	}{
		{name: "0_msgs_no_tools", msgCount: 0, withTools: false, wantMax: 4, wantExact: 1},
		{name: "1_msg_with_tools", msgCount: 1, withTools: true, wantMax: 4, wantExact: 3},
		{name: "3_msgs_with_tools", msgCount: 3, withTools: true, wantMax: 4, wantExact: 4},
		{name: "10_msgs_with_tools", msgCount: 10, withTools: true, wantMax: 4, wantExact: 4},
		{name: "disable_cache_control", msgCount: 6, withTools: true, disableCache: true, wantMax: 0, wantExact: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&captured)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n")
			}))
			defer srv.Close()

			msgs := make([]ChatMessage, 0, tc.msgCount)
			for i := 0; i < tc.msgCount; i++ {
				role := RoleUser
				if i%2 == 1 {
					role = RoleAssistant
				}
				msgs = append(msgs, ChatMessage{Role: role, Content: fmt.Sprintf("msg-%d", i)})
			}
			var tools []ToolDefinition
			if tc.withTools {
				tools = []ToolDefinition{
					{Name: "tool_a", Description: "a", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
					{Name: "tool_b", Description: "b", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
				}
			}

			baseURL := srv.URL
			ap := NewAnthropicProvider(srv.Client())
			ch, err := ap.Stream(ctx, StreamRequest{
				Model: store.Model{
					Provider:        protocol.ProviderAnthropic,
					ProviderModelID: "claude-sonnet-4",
					BaseURL:         &baseURL,
					SupportsCaching: true,
					SupportsTools:   true,
				},
				SystemPrefix:        "stable cached prefix",
				SystemDynamic:       "[可用能力概览] dynamic block",
				Messages:            msgs,
				Tools:               tools,
				DisableCacheControl: tc.disableCache,
			})
			if err != nil {
				t.Fatalf("stream: %v", err)
			}
			for c := range ch {
				if c.Err != nil {
					t.Fatalf("chunk err: %v", c.Err)
				}
			}

			// Verify dual system blocks: system[0] cached (unless disabled), system[1] never cached.
			sysBlocks, ok := captured["system"].([]any)
			if !ok || len(sysBlocks) != 2 {
				t.Fatalf("expected 2 system blocks, got %#v", captured["system"])
			}
			b0, _ := sysBlocks[0].(map[string]any)
			b1, _ := sysBlocks[1].(map[string]any)
			if tc.disableCache {
				if _, has := b0["cache_control"]; has {
					t.Fatalf("expected no cache_control on system[0] when disabled")
				}
			} else {
				if _, has := b0["cache_control"]; !has {
					t.Fatalf("expected cache_control on system[0]")
				}
			}
			if _, has := b1["cache_control"]; has {
				t.Fatalf("system[1] (SystemDynamic) must NEVER carry cache_control")
			}

			totalMarkers := countCacheControlMarkers(captured)
			if totalMarkers > tc.wantMax || totalMarkers != tc.wantExact {
				t.Fatalf("cache_control count=%d, want exact=%d (max=%d)", totalMarkers, tc.wantExact, tc.wantMax)
			}
		})
	}
}

func TestSanitizeSchemas_GeminiAndOpenAI_DeepCopyNoMutation(t *testing.T) {
	orig := map[string]any{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"$id":                  "https://example.com/tool.json",
		"additionalProperties": false,
		"type":                 "object",
		"properties": map[string]any{
			"mode": map[string]any{
				"const":       "strict",
				"default":     "strict",
				"description": "execution mode",
			},
			"nullable_tag": map[string]any{
				"type":    []any{"string", "null"},
				"pattern": "^[a-z]+$",
				"format":  "uri", // unsupported by Gemini
			},
			"created_at": map[string]any{
				"type":   "string",
				"format": "date-time", // supported by Gemini
			},
			"union_field": map[string]any{
				"anyOf": []any{
					map[string]any{"type": "null"},
					map[string]any{"type": "integer", "exclusiveMinimum": 0},
				},
			},
			"items_list": map[string]any{
				"type": "array",
				// intentionally missing items
			},
			"empty_obj": map[string]any{
				"type": "object",
				// intentionally missing properties
			},
		},
		"required": []any{"mode", "dangling_nonexistent"},
	}
	origSnapshot, _ := json.Marshal(orig)

	gem := SanitizeSchemaForGemini(orig)
	oai := SanitizeSchemaForOpenAI(orig)

	// Deep copy check: original schema must be completely untouched.
	afterSnapshot, _ := json.Marshal(orig)
	if string(origSnapshot) != string(afterSnapshot) {
		t.Fatalf("input schema was mutated!\nbefore=%s\nafter=%s", origSnapshot, afterSnapshot)
	}

	// Verify Gemini sanitization.
	for _, forbidden := range []string{"$schema", "$id", "additionalProperties"} {
		if _, exists := gem[forbidden]; exists {
			t.Fatalf("gemini schema should strip %q", forbidden)
		}
	}
	gProps := gem["properties"].(map[string]any)
	modeProp := gProps["mode"].(map[string]any)
	if _, hasConst := modeProp["const"]; hasConst {
		t.Fatalf("gemini schema should convert const to enum")
	}
	if enumVal, ok := modeProp["enum"].([]any); !ok || len(enumVal) != 1 || enumVal[0] != "strict" {
		t.Fatalf("expected single-element enum [strict], got %#v", modeProp["enum"])
	}
	nullTag := gProps["nullable_tag"].(map[string]any)
	if nullTag["type"] != "string" || nullTag["nullable"] != true {
		t.Fatalf("expected type=string nullable=true, got %#v", nullTag)
	}
	if _, hasFmt := nullTag["format"]; hasFmt {
		t.Fatalf("expected unsupported format=uri stripped for Gemini, got %#v", nullTag["format"])
	}
	if gProps["created_at"].(map[string]any)["format"] != "date-time" {
		t.Fatalf("expected whitelisted format=date-time preserved")
	}
	unionProp := gProps["union_field"].(map[string]any)
	if unionProp["type"] != "integer" || unionProp["nullable"] != true {
		t.Fatalf("expected collapsed anyOf integer+null, got %#v", unionProp)
	}
	if _, hasItems := gProps["items_list"].(map[string]any)["items"]; !hasItems {
		t.Fatalf("expected array items injected for Gemini")
	}
	if reqList, ok := gem["required"].([]string); !ok || len(reqList) != 1 || reqList[0] != "mode" {
		t.Fatalf("expected dangling required filtered out, got %#v", gem["required"])
	}

	// Verify OpenAI sanitization.
	if oai["type"] != "object" {
		t.Fatalf("expected OpenAI root type=object, got %#v", oai["type"])
	}
	if _, hasSchema := oai["$schema"]; hasSchema {
		t.Fatalf("expected $schema stripped for OpenAI")
	}
	oProps := oai["properties"].(map[string]any)
	if _, hasItems := oProps["items_list"].(map[string]any)["items"]; !hasItems {
		t.Fatalf("expected OpenAI array items filled")
	}
	if reqList, ok := oai["required"].([]string); !ok || len(reqList) != 1 || reqList[0] != "mode" {
		t.Fatalf("expected OpenAI dangling required filtered out, got %#v", oai["required"])
	}
}

func TestGeminiProvider_RunawayGuardAndMaxTokensCutoff(t *testing.T) {
	ctx := context.Background()

	// 1. Runaway FunctionCall args > 16 KiB emits RunawayToolArgsError.
	loopArgs := strings.Repeat(`"k":"loop_1234567890",`, 1000)
	runawaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		payload := map[string]any{
			"candidates": []any{
				map[string]any{
					"content": map[string]any{
						"parts": []any{
							map[string]any{
								"functionCall": map[string]any{
									"name": "web_search",
									"args": map[string]any{"query": loopArgs},
								},
							},
						},
					},
					"finishReason": "STOP",
				},
			},
		}
		raw, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
	}))
	defer runawaySrv.Close()

	gp := NewGeminiProvider(runawaySrv.Client())
	gURL := runawaySrv.URL
	ch, err := gp.Stream(ctx, StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderGemini,
			ProviderModelID: "gemini-2.5-pro",
			BaseURL:         &gURL,
			SupportsTools:   true,
		},
		Messages: []ChatMessage{{Role: RoleUser, Content: "search"}},
	})
	if err != nil {
		t.Fatalf("gemini stream: %v", err)
	}
	var gotErr error
	for c := range ch {
		if c.Err != nil {
			gotErr = c.Err
		}
	}
	var runErr *RunawayToolArgsError
	if !errors.Is(gotErr, ErrRunawayToolArgs) || !errors.As(gotErr, &runErr) || runErr.ToolName != "web_search" {
		t.Fatalf("expected Gemini RunawayToolArgsError(web_search), got %v", gotErr)
	}

	// 2. MAX_TOKENS / MALFORMED_FUNCTION_CALL cutoff emits CutoffToolCallError without emitting incomplete ToolCall.
	for _, reason := range []string{"MAX_TOKENS", "MALFORMED_FUNCTION_CALL"} {
		t.Run(reason, func(t *testing.T) {
			cutSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"functionCall\":{\"name\":\"web_fetch\",\"args\":{\"url\":\"https://ex\"}}}]},\"finishReason\":%q}]}\n\n", reason)
			}))
			defer cutSrv.Close()

			cURL := cutSrv.URL
			ch2, err := gp.Stream(ctx, StreamRequest{
				Model: store.Model{
					Provider:        protocol.ProviderGemini,
					ProviderModelID: "gemini-2.5-pro",
					BaseURL:         &cURL,
					SupportsTools:   true,
				},
				Messages: []ChatMessage{{Role: RoleUser, Content: "fetch"}},
			})
			if err != nil {
				t.Fatalf("gemini cutoff stream: %v", err)
			}
			var gotCut error
			var emittedCalls int
			for c := range ch2 {
				if c.ToolCall != nil {
					emittedCalls++
				}
				if c.Err != nil {
					gotCut = c.Err
				}
			}
			if emittedCalls != 0 {
				t.Fatalf("expected 0 emitted tool calls on %s cutoff, got %d", reason, emittedCalls)
			}
			if !errors.Is(gotCut, ErrCutoffToolCall) {
				t.Fatalf("expected ErrCutoffToolCall for %s, got %v", reason, gotCut)
			}
		})
	}
}

func TestOpenAI_PromptCacheKeyAndAutoDowngrade(t *testing.T) {
	ctx := context.Background()

	var calls atomic.Int32
	var sawKeyOnFirst atomic.Bool
	var sawKeyOnSecond atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, hasKey := body["prompt_cache_key"]
		if n == 1 {
			sawKeyOnFirst.Store(hasKey)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unknown parameter: prompt_cache_key"}}`))
			return
		}
		sawKeyOnSecond.Store(hasKey)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	router := NewRouter(nil, nil, srv.Client())
	router.SetStateCache(realtime.NewMemoryStateCache())
	baseURL := srv.URL
	model := store.Model{
		ID:              "oai-cache-1",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4.1",
		BaseURL:         &baseURL,
		SupportsCaching: true,
	}

	ch, err := router.Stream(ctx, StreamRequest{
		Model:        model,
		SystemPrefix: "sys",
		CacheKey:     "anon-cache-key-123456",
		Messages:     []ChatMessage{{Role: RoleUser, Content: "hello"}},
	})
	if err != nil {
		t.Fatalf("router stream: %v", err)
	}
	var out strings.Builder
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("unexpected err: %v", c.Err)
		}
		out.WriteString(c.Delta)
	}
	if !sawKeyOnFirst.Load() || sawKeyOnSecond.Load() {
		t.Fatalf("expected prompt_cache_key on first request and omitted after downgrade, first=%v second=%v", sawKeyOnFirst.Load(), sawKeyOnSecond.Load())
	}
	if out.String() != "recovered" {
		t.Fatalf("expected recovered output, got %q", out.String())
	}
	if !isOpenAIPromptCacheKeyEndpoint("https://api.openai.com/v1") || isOpenAIPromptCacheKeyEndpoint("https://custom-relay.example.org/v1") {
		t.Fatalf("unexpected allowlist decision for prompt_cache_key endpoint")
	}
}

func TestRouter_ImageInputRejectionFallbackRetry(t *testing.T) {
	ctx := context.Background()

	var calls atomic.Int32
	var sawImageOnRetry atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		hasImage := strings.Contains(string(raw), "image_url")
		if n == 1 {
			if !hasImage {
				t.Errorf("expected image_url in first request")
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"This model does not support image input (image_url)"}}`))
			return
		}
		sawImageOnRetry.Store(hasImage)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"fallback_text_ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	router := NewRouter(nil, nil, srv.Client())
	baseURL := srv.URL
	model := store.Model{
		ID:              "oai-vision-mismatch",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "text-only-model",
		BaseURL:         &baseURL,
		SupportsVision:  true,
	}

	ch, err := router.Stream(ctx, StreamRequest{
		Model:        model,
		SystemPrefix: "sys",
		Messages: []ChatMessage{{
			Role: RoleUser,
			Parts: []ContentPart{
				{Type: ContentPartText, Text: "describe this"},
				{Type: ContentPartImage, MIMEType: "image/png", Data: []byte{0x89, 0x50, 0x4E, 0x47}},
			},
		}},
	})
	if err != nil {
		t.Fatalf("router stream: %v", err)
	}
	var out strings.Builder
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("unexpected chunk err: %v", c.Err)
		}
		out.WriteString(c.Delta)
	}
	if calls.Load() != 2 || sawImageOnRetry.Load() {
		t.Fatalf("expected exactly 2 calls with image stripped on retry, calls=%d sawImageOnRetry=%v", calls.Load(), sawImageOnRetry.Load())
	}
	if out.String() != "fallback_text_ok" {
		t.Fatalf("expected fallback_text_ok, got %q", out.String())
	}
	if !model.SupportsVision {
		t.Fatalf("global model metadata must not be mutated")
	}
}
