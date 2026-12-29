package llm

import (
	"encoding/json"
	"testing"
)

func TestSanitizeChatMessages_AllFourAdapters(t *testing.T) {
	rawHistory := []ChatMessage{
		{Role: RoleUser, Content: "帮我查两件事"},
		// Hollow assistant (PM-316) must be dropped.
		{Role: RoleAssistant, Content: "   "},
		// Orphan RoleTool (no matching preceding assistant tool call) must be dropped.
		{Role: RoleTool, ToolResult: &ToolResult{CallID: "orphan_call", Name: "web_search", Content: `{"stale":true}`}},
		// Consecutive multi-bubble assistant messages from a single V2.11 turn.
		{Role: RoleAssistant, Content: "好的，我先帮你查第一件。"},
		{Role: RoleAssistant, Content: "第一件查完了，现在查第二件。"},
		{
			Role: RoleAssistant,
			ToolCalls: []ToolCall{{
				ID:        "tc_valid",
				Name:      "web_search",
				Arguments: json.RawMessage(`{"query":"second"}`),
			}},
		},
		// Valid tool result paired with tc_valid.
		{Role: RoleTool, ToolResult: &ToolResult{CallID: "tc_valid", Name: "web_search", Content: `{"ok":true}`}},
		// Duplicate/orphan tool result after already consumed must be dropped.
		{Role: RoleTool, ToolResult: &ToolResult{CallID: "tc_valid", Name: "web_search", Content: `{"dup":true}`}},
		// Final two consecutive text bubbles.
		{Role: RoleAssistant, Content: "第二件也查好了。"},
		{Role: RoleAssistant, Content: ""}, // Hollow trailing bubble -> dropped.
		{Role: RoleAssistant, Content: "总结如下：一切正常。"},
	}

	t.Run("openai_chat", func(t *testing.T) {
		built := buildOpenAIMessages("sys", rawHistory)
		// Expected: system, user, merged assistant (text1+text2 + tc_valid), tool(tc_valid), merged assistant (text3+text4)
		if len(built) != 5 {
			t.Fatalf("expected 5 openai chat messages, got %d: %#v", len(built), built)
		}
		if built[0]["role"] != "system" || built[1]["role"] != "user" {
			t.Fatalf("unexpected prefix roles: %#v", built[:2])
		}
		if built[2]["role"] != "assistant" {
			t.Fatalf("expected merged assistant at index 2, got %#v", built[2])
		}
		if built[2]["content"] != "好的，我先帮你查第一件。\n\n第一件查完了，现在查第二件。" {
			t.Fatalf("unexpected merged assistant content: %#v", built[2]["content"])
		}
		if tcs, ok := built[2]["tool_calls"].([]map[string]any); !ok || len(tcs) != 1 || tcs[0]["id"] != "tc_valid" {
			t.Fatalf("expected merged tool_calls with tc_valid, got %#v", built[2]["tool_calls"])
		}
		if built[3]["role"] != "tool" || built[3]["tool_call_id"] != "tc_valid" {
			t.Fatalf("expected single valid tool result at index 3, got %#v", built[3])
		}
		if built[4]["role"] != "assistant" || built[4]["content"] != "第二件也查好了。\n\n总结如下：一切正常。" {
			t.Fatalf("expected merged final assistant at index 4, got %#v", built[4])
		}
	})

	t.Run("anthropic", func(t *testing.T) {
		built := buildAnthropicMessages(rawHistory)
		// Expected strictly alternating roles: user, assistant([text1, text2, tool_use]), user([tool_result]), assistant([text3, text4])
		if len(built) != 4 {
			t.Fatalf("expected 4 anthropic messages, got %d: %#v", len(built), built)
		}
		wantRoles := []string{"user", "assistant", "user", "assistant"}
		for i, want := range wantRoles {
			if built[i]["role"] != want {
				t.Fatalf("index %d: got role %v, want %s", i, built[i]["role"], want)
			}
		}
		a1Blocks, ok := built[1]["content"].([]map[string]any)
		if !ok || len(a1Blocks) != 3 {
			t.Fatalf("expected 3 blocks [text, text, tool_use] in first assistant turn, got %#v", built[1]["content"])
		}
		if a1Blocks[0]["type"] != "text" || a1Blocks[0]["text"] != "好的，我先帮你查第一件。" ||
			a1Blocks[1]["type"] != "text" || a1Blocks[1]["text"] != "第一件查完了，现在查第二件。" ||
			a1Blocks[2]["type"] != "tool_use" || a1Blocks[2]["id"] != "tc_valid" {
			t.Fatalf("unexpected first assistant blocks: %#v", a1Blocks)
		}
		u2Blocks, ok := built[2]["content"].([]map[string]any)
		if !ok || len(u2Blocks) != 1 || u2Blocks[0]["tool_use_id"] != "tc_valid" {
			t.Fatalf("expected single valid tool_result block, got %#v", built[2]["content"])
		}
		a2Blocks, ok := built[3]["content"].([]map[string]any)
		if !ok || len(a2Blocks) != 2 || a2Blocks[0]["text"] != "第二件也查好了。" || a2Blocks[1]["text"] != "总结如下：一切正常。" {
			t.Fatalf("expected 2 merged text blocks in final assistant turn, got %#v", built[3]["content"])
		}
	})

	t.Run("gemini", func(t *testing.T) {
		built := buildGeminiContents(rawHistory)
		// Expected alternating turns: user, model([text1, text2, functionCall]), user([functionResponse]), model([text3, text4])
		if len(built) != 4 {
			t.Fatalf("expected 4 gemini contents, got %d: %#v", len(built), built)
		}
		wantRoles := []string{"user", "model", "user", "model"}
		for i, want := range wantRoles {
			if built[i]["role"] != want {
				t.Fatalf("index %d: got role %v, want %s", i, built[i]["role"], want)
			}
		}
		m1Parts, ok := built[1]["parts"].([]map[string]any)
		if !ok || len(m1Parts) != 3 {
			t.Fatalf("expected 3 parts [text, text, functionCall] in first model turn, got %#v", built[1]["parts"])
		}
		if m1Parts[0]["text"] != "好的，我先帮你查第一件。" || m1Parts[1]["text"] != "第一件查完了，现在查第二件。" {
			t.Fatalf("unexpected merged model text parts: %#v", m1Parts[:2])
		}
		if _, ok := m1Parts[2]["functionCall"]; !ok {
			t.Fatalf("expected functionCall at part 2, got %#v", m1Parts[2])
		}
		u2Parts := built[2]["parts"].([]map[string]any)
		if len(u2Parts) != 1 {
			t.Fatalf("expected single functionResponse (orphan & dup dropped), got %#v", u2Parts)
		}
		m2Parts := built[3]["parts"].([]map[string]any)
		if len(m2Parts) != 2 || m2Parts[0]["text"] != "第二件也查好了。" || m2Parts[1]["text"] != "总结如下：一切正常。" {
			t.Fatalf("expected 2 merged text parts in final model turn, got %#v", m2Parts)
		}
	})

	t.Run("openai_responses", func(t *testing.T) {
		built := buildOpenAIResponsesInput(rawHistory)
		// Verify zero empty output_text items, zero orphan/duplicate function_call_output, and valid items retained.
		var (
			outputTexts []string
			fnCalls     []string
			fnOutputs   []string
		)
		for _, item := range built {
			switch item["type"] {
			case "message":
				if item["role"] == "assistant" {
					parts := item["content"].([]map[string]any)
					for _, p := range parts {
						txt, _ := p["text"].(string)
						if txt == "" {
							t.Fatalf("openai_responses emitted empty output_text item: %#v", item)
						}
						outputTexts = append(outputTexts, txt)
					}
				}
			case "function_call":
				fnCalls = append(fnCalls, item["call_id"].(string))
			case "function_call_output":
				fnOutputs = append(fnOutputs, item["call_id"].(string))
			}
		}
		if len(outputTexts) != 4 {
			t.Fatalf("expected 4 non-empty assistant output_text items, got %#v", outputTexts)
		}
		if len(fnCalls) != 1 || fnCalls[0] != "tc_valid" {
			t.Fatalf("expected 1 function_call tc_valid, got %#v", fnCalls)
		}
		if len(fnOutputs) != 1 || fnOutputs[0] != "tc_valid" {
			t.Fatalf("expected 1 function_call_output tc_valid (orphan & dup dropped), got %#v", fnOutputs)
		}
	})
}

func TestSanitizeChatMessages_DoesNotMutateInput(t *testing.T) {
	in := []ChatMessage{
		{Role: RoleUser, Content: "hi"},
		{Role: RoleAssistant, Content: "first"},
		{Role: RoleAssistant, Content: "second"},
	}
	_ = SanitizeChatMessages(in, SanitizeProfileAnthropic)
	if in[1].Content != "first" || len(in[1].Parts) != 0 || in[2].Content != "second" {
		t.Fatalf("input slice was mutated: %#v", in)
	}
}
