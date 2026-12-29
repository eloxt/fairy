package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV212_IsOpenAIReasoningModelAndDisableThinkingPayload(t *testing.T) {
	reasoningCases := []string{
		"o1-mini",
		"o3",
		"openai/o4-mini",
		"gpt-5",
		"gpt-5-mini",
		"gpt-6",
		"gpt-6-luna-decision",
		"openai/gpt-6-nano",
		"deepseek-reasoner",
		"qwq-32b",
	}
	for _, id := range reasoningCases {
		if !isOpenAIReasoningModel(id) {
			t.Errorf("expected isOpenAIReasoningModel(%q) == true", id)
		}
	}

	nonReasoningCases := []string{
		"gpt-4o-mini",
		"gpt-5-chat",
		"gpt-5-chat-latest",
		"gpt-6-chat",
		"openai/gpt-6-chat-latest",
		"jev",
		"gemini-decision",
		"qwen-turbo",
	}
	for _, id := range nonReasoningCases {
		if isOpenAIReasoningModel(id) {
			t.Errorf("expected isOpenAIReasoningModel(%q) == false (must not blindly inject reasoning params)", id)
		}
	}

	// Verify OpenAI Chat & Responses wire payloads for gpt-6-luna-decision vs jev.
	var lastPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		lastPayload = nil
		_ = json.Unmarshal(raw, &lastPayload)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	baseURL := srv.URL
	zeroTemp := 0.0
	chatP := NewOpenAICompatProvider(srv.Client())
	for _, tc := range []struct {
		modelID    string
		wantEffort string
		wantTemp   bool
	}{
		{modelID: "gpt-6-luna-decision", wantEffort: "minimal", wantTemp: false},
		{modelID: "o3-mini", wantEffort: "minimal", wantTemp: false},
		{modelID: "gpt-5-mini", wantEffort: "minimal", wantTemp: false},
		{modelID: "jev", wantEffort: "", wantTemp: true},
		{modelID: "gpt-6-chat", wantEffort: "", wantTemp: true},
	} {
		ch, err := chatP.Stream(context.Background(), StreamRequest{
			Model: store.Model{
				Provider:        protocol.ProviderOpenAICompat,
				ProviderModelID: tc.modelID,
				BaseURL:         &baseURL,
			},
			Messages:        []ChatMessage{{Role: RoleUser, Content: "ping"}},
			Temperature:     &zeroTemp,
			DisableThinking: true,
		})
		if err != nil {
			t.Fatalf("chat stream %s: %v", tc.modelID, err)
		}
		for range ch {
		}
		got, exists := lastPayload["reasoning_effort"]
		if tc.wantEffort == "" && exists {
			t.Fatalf("chat %s: expected no reasoning_effort injected, got %v", tc.modelID, got)
		}
		if tc.wantEffort != "" && got != tc.wantEffort {
			t.Fatalf("chat %s: expected reasoning_effort=%q, got %v", tc.modelID, tc.wantEffort, got)
		}
		gotTemp, hasTemp := lastPayload["temperature"]
		if tc.wantTemp && !hasTemp {
			t.Fatalf("chat %s: expected temperature to be sent for non-reasoning model", tc.modelID)
		}
		if !tc.wantTemp && hasTemp {
			t.Fatalf("chat %s: expected temperature to be omitted for reasoning model, got %v", tc.modelID, gotTemp)
		}
	}

	respP := NewOpenAIResponsesProvider(srv.Client())
	for _, tc := range []struct {
		modelID    string
		wantEffort string
	}{
		{modelID: "gpt-6-luna-decision", wantEffort: "minimal"},
		{modelID: "jev", wantEffort: ""},
	} {
		ch, err := respP.Stream(context.Background(), StreamRequest{
			Model: store.Model{
				Provider:        protocol.ProviderOpenAICompat,
				APIFormat:       string(protocol.ModelAPIFormatOpenAIResponses),
				ProviderModelID: tc.modelID,
				BaseURL:         &baseURL,
			},
			Messages:        []ChatMessage{{Role: RoleUser, Content: "ping"}},
			DisableThinking: true,
		})
		if err != nil {
			t.Fatalf("responses stream %s: %v", tc.modelID, err)
		}
		for range ch {
		}
		got, exists := lastPayload["reasoning"]
		if tc.wantEffort == "" && exists {
			t.Fatalf("responses %s: expected no reasoning injected, got %v", tc.modelID, got)
		}
		if tc.wantEffort != "" {
			rm, ok := got.(map[string]any)
			if !ok || rm["effort"] != tc.wantEffort {
				t.Fatalf("responses %s: expected reasoning.effort=%q, got %v", tc.modelID, tc.wantEffort, got)
			}
		}
	}
}
