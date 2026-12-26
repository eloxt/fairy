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
	"time"

	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestRunawayGuard_DetectsPeriods1To256AndAllowsNormalJSON(t *testing.T) {
	// Period 1 (>16 KiB strict cover)
	g1 := NewRunawayGuard()
	if !g1.Write(strings.Repeat("a", 17*1024)) {
		t.Fatalf("expected period-1 runaway detected")
	}
	if g1.DetectedPeriod() != 1 || g1.RepeatedSample() == "" {
		t.Fatalf("expected period=1 and non-empty sample, got period=%d sample=%q", g1.DetectedPeriod(), g1.RepeatedSample())
	}

	// Period 18 (>16 KiB strict cover)
	g17 := NewRunawayGuard()
	chunk := `{"k":"repeat123"},`
	triggered := false
	for i := 0; i < 1000; i++ {
		if g17.Write(chunk) {
			triggered = true
			break
		}
	}
	if !triggered {
		t.Fatalf("expected period-%d runaway detected", len(chunk))
	}

	// Period 200 (>16 KiB strict cover)
	g200 := NewRunawayGuard()
	pat200 := strings.Repeat("x", 190) + "0123456789"
	triggered200 := false
	for i := 0; i < 90; i++ {
		if g200.Write(pat200) {
			triggered200 = true
			break
		}
	}
	if !triggered200 {
		t.Fatalf("expected period-200 runaway detected")
	}

	// Period 380 (tests extended maxPeriod=512)
	g380 := NewRunawayGuard()
	pat380 := strings.Repeat("y", 370) + "abcdefghij"
	triggered380 := false
	for i := 0; i < 50; i++ {
		if g380.Write(pat380) {
			triggered380 = true
			break
		}
	}
	if !triggered380 || g380.DetectedPeriod() != 380 {
		t.Fatalf("expected period-380 runaway detected, got triggered=%v period=%d", triggered380, g380.DetectedPeriod())
	}

	// 2 KB Markdown table & 4 KB repetitive JSON array MUST NOT trigger false positive (PM-158 / 16 KiB guard).
	gTable := NewRunawayGuard()
	if gTable.Write(strings.Repeat("| col1 | col2 | col3 |\n", 100)) {
		t.Fatalf("unexpected false positive on 2.3 KB Markdown table")
	}
	gArr := NewRunawayGuard()
	if gArr.Write(strings.Repeat(`{"status":"ok","count":0},`, 160)) {
		t.Fatalf("unexpected false positive on 4 KB JSON array")
	}

	// Normal non-repetitive JSON arguments must NOT trigger false positive even beyond 20 KB.
	gn := NewRunawayGuard()
	for i := 0; i < 600; i++ {
		seg := fmt.Sprintf(`"item_%03d":"unique_payload_value_%d_%d",`, i, i*17, i*31+7)
		if gn.Write(seg) {
			t.Fatalf("unexpected false positive on normal JSON at step %d", i)
		}
	}
}

func TestAnthropicProvider_RunawayAbortCutoffAndDisableThinking(t *testing.T) {
	ctx := context.Background()

	// 1. Runaway tool args aborts stream immediately.
	runawaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"tool_use\",\"id\":\"call_1\",\"name\":\"web_search\",\"input\":{}}}\n\n")
		flusher.Flush()
		rep := `{\"q\":\"looping_text_123\"}`
		for i := 0; i < 900; i++ {
			select {
			case <-r.Context().Done():
				return
			default:
			}
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"%s\"}}\n\n", rep)
			flusher.Flush()
		}
	}))
	defer runawaySrv.Close()

	baseURL := runawaySrv.URL
	ap := NewAnthropicProvider(runawaySrv.Client())
	ch, err := ap.Stream(ctx, StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderAnthropic,
			ProviderModelID: "claude-sonnet-4-thinking",
			BaseURL:         &baseURL,
			SupportsTools:   true,
		},
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	var gotErr error
	for c := range ch {
		if c.Err != nil {
			gotErr = c.Err
		}
	}
	if !errors.Is(gotErr, ErrRunawayToolArgs) {
		t.Fatalf("expected ErrRunawayToolArgs, got %v", gotErr)
	}
	var runErr *RunawayToolArgsError
	if !errors.As(gotErr, &runErr) || runErr.ToolName != "web_search" || runErr.RepeatedSample == "" {
		t.Fatalf("expected structured RunawayToolArgsError with tool name and sample, got %#v", gotErr)
	}

	// 2. Cut-off tool call at max_tokens emits CutoffToolCallError.
	cutoffSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if th, ok := body["thinking"].(map[string]any); !ok || th["type"] != "disabled" {
			t.Errorf("expected thinking.type=disabled for thinking model with DisableThinking=true, got %#v", body["thinking"])
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w,
			"data: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"tool_use\",\"id\":\"call_cut\",\"name\":\"web_fetch\",\"input\":{}}}\n\n"+
				"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"url\\\":\\\"https://ex\"}}\n\n"+
				"data: {\"type\":\"content_block_stop\"}\n\n"+
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"}}\n\n"+
				"data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer cutoffSrv.Close()
	cutURL := cutoffSrv.URL
	ch2, err := ap.Stream(ctx, StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderAnthropic,
			ProviderModelID: "claude-3-7-sonnet-thinking",
			BaseURL:         &cutURL,
			SupportsTools:   true,
		},
		DisableThinking: true,
	})
	if err != nil {
		t.Fatalf("cutoff stream: %v", err)
	}
	var cutErr error
	for c := range ch2 {
		if c.Err != nil {
			cutErr = c.Err
		}
	}
	if !errors.Is(cutErr, ErrCutoffToolCall) {
		t.Fatalf("expected ErrCutoffToolCall, got %v", cutErr)
	}
}

func TestRouter_CacheControlDowngradeHTTP4xxAndHTTP200SSE(t *testing.T) {
	ctx := context.Background()

	for _, mode := range []string{"http400", "http200_sse"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				raw, _ := json.Marshal(body)
				hasCacheControl := strings.Contains(string(raw), "cache_control")

				if hasCacheControl {
					if mode == "http400" {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"unknown field cache_control"}}`))
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprint(w, "data: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"cache_control is not supported by relay\"}}\n\n")
					return
				}

				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w,
					"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"ok_%d\"}}\n\n"+
						"data: {\"type\":\"message_stop\"}\n\n", n)
			}))
			defer srv.Close()

			cache := realtime.NewMemoryStateCache()
			router := NewRouter(nil, nil, srv.Client())
			router.SetStateCache(cache)

			baseURL := srv.URL
			model := store.Model{
				ID:              "m-" + mode,
				Provider:        protocol.ProviderAnthropic,
				ProviderModelID: "claude-sonnet-4",
				BaseURL:         &baseURL,
				SupportsCaching: true,
				SupportsTools:   true,
			}

			// First call hits cache_control error, transparently downgrades and retries once.
			ch, err := router.Stream(ctx, StreamRequest{
				Model:        model,
				SystemPrefix: "sys prompt",
				Messages:     []ChatMessage{{Role: RoleUser, Content: "hi"}},
			})
			if err != nil {
				t.Fatalf("first stream: %v", err)
			}
			var text strings.Builder
			for c := range ch {
				if c.Err != nil {
					t.Fatalf("unexpected chunk err: %v", c.Err)
				}
				text.WriteString(c.Delta)
			}
			if text.String() != "ok_2" {
				t.Fatalf("expected transparent retry output ok_2, got %q", text.String())
			}

			// Second call immediately skips cache_control (only 1 HTTP request, total calls=3).
			ch2, err := router.Stream(ctx, StreamRequest{
				Model:        model,
				SystemPrefix: "sys prompt",
				Messages:     []ChatMessage{{Role: RoleUser, Content: "hi2"}},
			})
			if err != nil {
				t.Fatalf("second stream: %v", err)
			}
			text.Reset()
			for c := range ch2 {
				if c.Err != nil {
					t.Fatalf("unexpected second chunk err: %v", c.Err)
				}
				text.WriteString(c.Delta)
			}
			if text.String() != "ok_3" || calls.Load() != 3 {
				t.Fatalf("expected cached downgrade to avoid probing again, got text=%q calls=%d", text.String(), calls.Load())
			}

			// Invalidate resets downgrade state.
			router.InvalidateCacheCompat(ctx, model)
			if router.cacheCompat.IsDowngraded(ctx, model) {
				t.Fatalf("expected cache compat invalidated")
			}
		})
	}
}

func TestDisableThinkingPayload_OpenAIAndGemini(t *testing.T) {
	ctx := context.Background()

	// OpenAI reasoning model gets reasoning_effort=minimal.
	var openAIBody map[string]any
	openAISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&openAIBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer openAISrv.Close()
	oURL := openAISrv.URL
	op := NewOpenAICompatProvider(openAISrv.Client())
	ch, err := op.Stream(ctx, StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderOpenAICompat,
			ProviderModelID: "o3-mini",
			BaseURL:         &oURL,
		},
		Messages:        []ChatMessage{{Role: RoleUser, Content: "hi"}},
		DisableThinking: true,
	})
	if err != nil {
		t.Fatalf("openai stream: %v", err)
	}
	for range ch {
	}
	if openAIBody["reasoning_effort"] != "minimal" {
		t.Fatalf("expected reasoning_effort=minimal for o3-mini, got %#v", openAIBody["reasoning_effort"])
	}

	// Gemini 2.5 Flash gets thinkingConfig.thinkingBudget=0.
	var geminiBody map[string]any
	geminiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&geminiBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n")
	}))
	defer geminiSrv.Close()
	gURL := geminiSrv.URL
	gp := NewGeminiProvider(geminiSrv.Client())
	gch, err := gp.Stream(ctx, StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderGemini,
			ProviderModelID: "gemini-2.5-flash",
			BaseURL:         &gURL,
		},
		Messages:        []ChatMessage{{Role: RoleUser, Content: "hi"}},
		DisableThinking: true,
	})
	if err != nil {
		t.Fatalf("gemini stream: %v", err)
	}
	for range gch {
	}
	genCfg, _ := geminiBody["generationConfig"].(map[string]any)
	tc, _ := genCfg["thinkingConfig"].(map[string]any)
	if tc == nil || tc["thinkingBudget"] != float64(0) {
		t.Fatalf("expected gemini thinkingBudget=0, got %#v", geminiBody["generationConfig"])
	}
	_ = time.Second
}

func TestP2_4_RunawayGuardThrottlesChecksAfter1024Bytes(t *testing.T) {
	g := NewRunawayGuard()
	// Stream 26 KB of normal non-repetitive text in tiny 8-byte deltas (3,328 Write calls).
	// Scans begin once the 16 KiB minimum cover window is filled, then throttle to 1 scan per 1024 bytes (~10 scans).
	const totalDeltas = 3328
	for i := 0; i < totalDeltas; i++ {
		delta := fmt.Sprintf("x%06d,", i) // 8 bytes each
		if g.Write(delta) {
			t.Fatalf("unexpected false positive at delta %d", i)
		}
	}
	if g.checkCount == 0 || g.checkCount > 20 {
		t.Fatalf("P2-4: expected RunawayGuard to throttle checks (~10 for 10KB past 16KiB cover), got checkCount=%d", g.checkCount)
	}

	// Verify genuine runaway repetition delivered in 8-byte deltas still aborts promptly once 16 KiB cover is met.
	gBad := NewRunawayGuard()
	tripped := false
	for i := 0; i < 2200; i++ {
		if gBad.Write("repeat12") {
			tripped = true
			break
		}
	}
	if !tripped {
		t.Fatalf("P2-4: expected throttled RunawayGuard to still detect real repetition")
	}
}
