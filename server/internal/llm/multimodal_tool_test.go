package llm

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestToolResultImagesOmittedFromJSON(t *testing.T) {
	secretImg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x01, 0x02, 0x03, 0x04}
	msg := ChatMessage{
		Role: RoleTool,
		ToolResult: &ToolResult{
			CallID:  "call_1",
			Name:    "screen_capture",
			Content: `{"ok":true}`,
			Images: []ContentPart{{
				Type:     ContentPartImage,
				MIMEType: "image/jpeg",
				Data:     secretImg,
			}},
		},
	}

	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	encoded := base64.StdEncoding.EncodeToString(secretImg)
	if strings.Contains(string(raw), encoded) || strings.Contains(string(raw), "Images") || strings.Contains(string(raw), "image/jpeg") {
		t.Fatalf("raw image bytes must NEVER be serialized into JSON continuation state or logs: %s", string(raw))
	}
}

func TestBuildAnthropicMessagesWithToolImages(t *testing.T) {
	imgBytes := []byte("fake-jpeg-bytes")
	msgs := []ChatMessage{
		{Role: RoleUser, Content: "Look at my screen"},
		{
			Role: RoleAssistant,
			ToolCalls: []ToolCall{{
				ID:        "tc_1",
				Name:      "screen_capture",
				Arguments: json.RawMessage(`{"region":"full"}`),
			}},
		},
		{
			Role: RoleTool,
			ToolResult: &ToolResult{
				CallID:  "tc_1",
				Name:    "screen_capture",
				Content: `{"ok":true,"region_actual":"full"}`,
				Images: []ContentPart{{
					Type:     ContentPartImage,
					MIMEType: "image/jpeg",
					Data:     imgBytes,
				}},
			},
		},
	}

	built := buildAnthropicMessages(msgs)
	if len(built) != 3 {
		t.Fatalf("expected 3 anthropic messages, got %d", len(built))
	}
	userContent, ok := built[2]["content"].([]map[string]any)
	if !ok || len(userContent) != 1 {
		t.Fatalf("expected 1 tool_result block in user turn, got %#v", built[2]["content"])
	}
	tr := userContent[0]
	if tr["type"] != "tool_result" || tr["tool_use_id"] != "tc_1" {
		t.Fatalf("unexpected tool_result header: %#v", tr)
	}
	parts, ok := tr["content"].([]map[string]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("expected [text, image] content blocks in tool_result, got %#v", tr["content"])
	}
	if parts[0]["type"] != "text" || parts[1]["type"] != "image" {
		t.Fatalf("unexpected tool_result block types: %#v", parts)
	}
	src := parts[1]["source"].(map[string]any)
	if src["media_type"] != "image/jpeg" || src["data"] != base64.StdEncoding.EncodeToString(imgBytes) {
		t.Fatalf("unexpected image source: %#v", src)
	}
}

func TestBuildOpenAIMessagesWithParallelToolImages(t *testing.T) {
	imgBytes := []byte("fake-jpeg-bytes")
	msgs := []ChatMessage{
		{Role: RoleUser, Content: "Check screen and clipboard"},
		{
			Role: RoleAssistant,
			ToolCalls: []ToolCall{
				{ID: "tc_1", Name: "screen_capture", Arguments: json.RawMessage(`{"region":"full"}`)},
				{ID: "tc_2", Name: "clipboard_read", Arguments: json.RawMessage(`{}`)},
			},
		},
		{
			Role: RoleTool,
			ToolResult: &ToolResult{
				CallID:  "tc_1",
				Name:    "screen_capture",
				Content: `{"ok":true}`,
				Images: []ContentPart{{
					Type:     ContentPartImage,
					MIMEType: "image/jpeg",
					Data:     imgBytes,
				}},
			},
		},
		{
			Role: RoleTool,
			ToolResult: &ToolResult{
				CallID:  "tc_2",
				Name:    "clipboard_read",
				Content: `{"ok":true,"text":"hello"}`,
			},
		},
	}

	built := buildOpenAIMessages("sys", msgs)
	// Expected order: system, user, assistant, tool(tc_1), tool(tc_2), user(image_url)
	if len(built) != 6 {
		t.Fatalf("expected 6 openai messages, got %d: %#v", len(built), built)
	}
	if built[3]["role"] != "tool" || built[3]["tool_call_id"] != "tc_1" {
		t.Fatalf("expected tool tc_1 at index 3, got %#v", built[3])
	}
	if built[4]["role"] != "tool" || built[4]["tool_call_id"] != "tc_2" {
		t.Fatalf("expected consecutive tool tc_2 at index 4 before image user msg, got %#v", built[4])
	}
	if built[5]["role"] != "user" {
		t.Fatalf("expected follow-up multimodal user message at index 5, got %#v", built[5])
	}
	parts, ok := built[5]["content"].([]map[string]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("expected 2 multimodal parts, got %#v", built[5]["content"])
	}
	imgURL := parts[1]["image_url"].(map[string]any)["url"].(string)
	wantPrefix := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(imgBytes)
	if imgURL != wantPrefix {
		t.Fatalf("unexpected image_url: got %q, want %q", imgURL, wantPrefix)
	}
}

func TestBuildGeminiContentsWithToolImages(t *testing.T) {
	imgBytes := []byte("fake-jpeg-bytes")
	msgs := []ChatMessage{
		{Role: RoleUser, Content: "Look at my screen"},
		{
			Role: RoleAssistant,
			ToolCalls: []ToolCall{{
				ID:        "tc_1",
				Name:      "screen_capture",
				Arguments: json.RawMessage(`{"region":"full"}`),
			}},
		},
		{
			Role: RoleTool,
			ToolResult: &ToolResult{
				CallID:  "tc_1",
				Name:    "screen_capture",
				Content: `{"ok":true}`,
				Images: []ContentPart{{
					Type:     ContentPartImage,
					MIMEType: "image/jpeg",
					Data:     imgBytes,
				}},
			},
		},
	}

	built := buildGeminiContents(msgs)
	if len(built) != 3 {
		t.Fatalf("expected 3 gemini contents, got %d", len(built))
	}
	parts := built[2]["parts"].([]map[string]any)
	if len(parts) != 2 {
		t.Fatalf("expected [functionResponse, inline_data] in user parts, got %#v", parts)
	}
	if _, ok := parts[0]["functionResponse"]; !ok {
		t.Fatalf("expected functionResponse at index 0, got %#v", parts[0])
	}
	inline, ok := parts[1]["inline_data"].(map[string]any)
	if !ok {
		t.Fatalf("expected inline_data at index 1, got %#v", parts[1])
	}
	if inline["mime_type"] != "image/jpeg" || inline["data"] != base64.StdEncoding.EncodeToString(imgBytes) {
		t.Fatalf("unexpected inline_data: %#v", inline)
	}
}
