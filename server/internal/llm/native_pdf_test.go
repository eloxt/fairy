package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestProviderSupportsNativePDF(t *testing.T) {
	supported := []string{
		string(protocol.ProviderAnthropic),
		string(protocol.ProviderGemini),
		string(protocol.ProviderOpenAICompat),
		"openai",
		"openai_responses",
		"openai_chat",
		"ANTHROPIC",
		" Gemini ",
	}
	for _, p := range supported {
		if !ProviderSupportsNativePDF(p) {
			t.Fatalf("expected ProviderSupportsNativePDF(%q) = true", p)
		}
	}
	unsupported := []string{"", "embedding", "custom", "ollama", "unknown"}
	for _, p := range unsupported {
		if ProviderSupportsNativePDF(p) {
			t.Fatalf("expected ProviderSupportsNativePDF(%q) = false", p)
		}
	}
}

func TestMergeAnthropicBetaHeader(t *testing.T) {
	if got := mergeAnthropicBetaHeader("", "pdfs-2024-09-25"); got != "pdfs-2024-09-25" {
		t.Fatalf("got %q", got)
	}
	if got := mergeAnthropicBetaHeader("prompt-caching-2024-07-31, interleaved-thinking-2025-05-14", "pdfs-2024-09-25"); got != "prompt-caching-2024-07-31,interleaved-thinking-2025-05-14,pdfs-2024-09-25" {
		t.Fatalf("got %q", got)
	}
	if got := mergeAnthropicBetaHeader("pdfs-2024-09-25, prompt-caching-2024-07-31", "pdfs-2024-09-25"); got != "pdfs-2024-09-25,prompt-caching-2024-07-31" {
		t.Fatalf("dedup failed: %q", got)
	}
}

func TestNativePDFWireProtocols_FourProviders(t *testing.T) {
	pdfBytes := []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n%%EOF\n")
	wantB64 := base64.StdEncoding.EncodeToString(pdfBytes)
	docPart := ContentPart{
		Type:         ContentPartDocument,
		MIMEType:     "application/pdf",
		Filename:     "report-q1", // missing .pdf suffix to verify normalization
		Data:         pdfBytes,
		AttachmentID: "att_secret_internal_123",
		PageCount:    7,
		SizeBytes:    int64(len(pdfBytes)),
	}
	docMsgs := []ChatMessage{
		{
			Role: RoleUser,
			Parts: []ContentPart{
				{Type: ContentPartText, Text: "Summarize this PDF"},
				docPart,
			},
		},
	}

	t.Run("Anthropic_WithAndWithoutDocument", func(t *testing.T) {
		var gotBeta []string
		var gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotBeta = append(gotBeta, r.Header.Get("anthropic-beta"))
			raw, _ := io.ReadAll(r.Body)
			gotBody = string(raw)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
		}))
		defer srv.Close()

		p := NewAnthropicProvider(srv.Client())
		baseURL := srv.URL
		model := store.Model{Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-3-7-sonnet", BaseURL: &baseURL}

		// 1. With document -> header present, exact document block, no internal metadata leaked.
		ch, err := p.Stream(context.Background(), StreamRequest{Model: model, Messages: docMsgs})
		if err != nil {
			t.Fatalf("anthropic stream with doc: %v", err)
		}
		for range ch {
		}
		if gotBeta[0] != "pdfs-2024-09-25" {
			t.Fatalf("expected anthropic-beta=pdfs-2024-09-25, got %q", gotBeta[0])
		}
		if strings.Contains(gotBody, "att_secret_internal_123") || strings.Contains(gotBody, "PageCount") || strings.Contains(gotBody, "SizeBytes") {
			t.Fatalf("internal metadata leaked into anthropic payload: %s", gotBody)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(gotBody), &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		msgs := payload["messages"].([]any)
		content := msgs[0].(map[string]any)["content"].([]any)
		docBlock := content[1].(map[string]any)
		if docBlock["type"] != "document" {
			t.Fatalf("expected document block, got %#v", docBlock)
		}
		src := docBlock["source"].(map[string]any)
		if src["type"] != "base64" || src["media_type"] != "application/pdf" || src["data"] != wantB64 {
			t.Fatalf("unexpected anthropic document source: %#v", src)
		}

		// 2. Without document -> NO anthropic-beta header.
		ch2, err := p.Stream(context.Background(), StreamRequest{
			Model:    model,
			Messages: []ChatMessage{{Role: RoleUser, Content: "plain text"}},
		})
		if err != nil {
			t.Fatalf("anthropic stream text only: %v", err)
		}
		for range ch2 {
		}
		if gotBeta[1] != "" {
			t.Fatalf("expected no anthropic-beta header without document, got %q", gotBeta[1])
		}
	})

	t.Run("Gemini_InlineData", func(t *testing.T) {
		var gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			gotBody = string(raw)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n")
		}))
		defer srv.Close()

		p := NewGeminiProvider(srv.Client())
		baseURL := srv.URL
		model := store.Model{Provider: protocol.ProviderGemini, ProviderModelID: "gemini-2.5-pro", BaseURL: &baseURL, APIKeyRef: "SECRET_GEMINI_KEY_XYZ"}
		ch, err := p.Stream(context.Background(), StreamRequest{Model: model, Messages: docMsgs})
		if err != nil {
			t.Fatalf("gemini stream: %v", err)
		}
		for range ch {
		}
		if strings.Contains(gotBody, "att_secret_internal_123") {
			t.Fatalf("internal metadata leaked into gemini payload: %s", gotBody)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(gotBody), &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		contents := payload["contents"].([]any)
		parts := contents[0].(map[string]any)["parts"].([]any)
		inlineData := parts[1].(map[string]any)["inline_data"].(map[string]any)
		if inlineData["mime_type"] != "application/pdf" || inlineData["data"] != wantB64 {
			t.Fatalf("unexpected gemini inline_data: %#v", inlineData)
		}
	})

	t.Run("OpenAIResponses_InputFile", func(t *testing.T) {
		var gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			gotBody = string(raw)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
		}))
		defer srv.Close()

		p := NewOpenAIResponsesProvider(srv.Client())
		baseURL := srv.URL
		model := store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-5", BaseURL: &baseURL}
		// Include a second document with empty filename to verify "document.pdf" fallback.
		msgs := []ChatMessage{
			{
				Role: RoleUser,
				Parts: []ContentPart{
					{Type: ContentPartText, Text: "Inspect"},
					docPart,
					{Type: ContentPartDocument, MIMEType: "application/pdf", Data: pdfBytes},
				},
			},
		}
		ch, err := p.Stream(context.Background(), StreamRequest{Model: model, Messages: msgs})
		if err != nil {
			t.Fatalf("openai responses stream: %v", err)
		}
		for range ch {
		}
		if strings.Contains(gotBody, "att_secret_internal_123") {
			t.Fatalf("internal metadata leaked into responses payload: %s", gotBody)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(gotBody), &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		input := payload["input"].([]any)
		parts := input[0].(map[string]any)["content"].([]any)
		f1 := parts[1].(map[string]any)
		if f1["type"] != "input_file" || f1["filename"] != "report-q1.pdf" || f1["file_data"] != "data:application/pdf;base64,"+wantB64 {
			t.Fatalf("unexpected responses input_file #1: %#v", f1)
		}
		f2 := parts[2].(map[string]any)
		if f2["type"] != "input_file" || f2["filename"] != "document.pdf" {
			t.Fatalf("unexpected responses input_file #2: %#v", f2)
		}
	})

	t.Run("OpenAIChat_FilePart", func(t *testing.T) {
		var gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			gotBody = string(raw)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		p := NewOpenAICompatProvider(srv.Client())
		baseURL := srv.URL
		model := store.Model{Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4o", BaseURL: &baseURL}
		ch, err := p.Stream(context.Background(), StreamRequest{Model: model, Messages: docMsgs})
		if err != nil {
			t.Fatalf("openai chat stream: %v", err)
		}
		for range ch {
		}
		if strings.Contains(gotBody, "att_secret_internal_123") {
			t.Fatalf("internal metadata leaked into chat payload: %s", gotBody)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(gotBody), &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		msgs := payload["messages"].([]any)
		parts := msgs[0].(map[string]any)["content"].([]any)
		filePart := parts[1].(map[string]any)
		if filePart["type"] != "file" {
			t.Fatalf("expected type=file, got %#v", filePart)
		}
		fileObj := filePart["file"].(map[string]any)
		if fileObj["filename"] != "report-q1.pdf" || fileObj["file_data"] != "data:application/pdf;base64,"+wantB64 {
			t.Fatalf("unexpected openai chat file payload: %#v", fileObj)
		}
	})
}

func TestIsNativePDFUnsupportedError_Matrix(t *testing.T) {
	positives := []struct {
		name   string
		status int
		body   string
	}{
		{"400_openai_type_file", 400, `{"error":{"message":"Invalid content type 'file' in messages[0].content[1]"}}`},
		{"400_openai_escaped_json_type_file", 400, `{"error":{"message":"Unsupported content block type \"file\""}}`},
		{"422_responses_input_file", 422, `{"error":{"message":"Unknown input item type input_file"}}`},
		{"415_application_pdf", 415, `{"error":{"message":"Unsupported media type application/pdf"}}`},
		{"400_anthropic_document_block", 400, `{"error":{"type":"invalid_request_error","message":"messages.0.content.1: document content block is not supported by this model"}}`},
		{"400_gemini_pdf_cannot_process", 400, `{"error":{"message":"Model cannot process PDF files"}}`},
		{"200_sse_first_frame", 200, `{"error":{"message":"Model does not accept file_data payload"}}`},
		{"400_unrecognized_pdf", 400, `{"error":{"message":"Unrecognized pdf attachment format"}}`},
	}
	for _, tc := range positives {
		t.Run("pos_"+tc.name, func(t *testing.T) {
			if !isNativePDFUnsupportedError(tc.status, tc.body) {
				t.Fatalf("expected true for status=%d body=%s", tc.status, tc.body)
			}
		})
	}

	negatives := []struct {
		name   string
		status int
		body   string
	}{
		{"401_unauthorized", 401, `{"error":{"message":"Invalid API key for pdf request"}}`},
		{"403_forbidden", 403, `{"error":{"message":"Unsupported document access forbidden"}}`},
		{"429_rate_limit", 429, `{"error":{"message":"Too many requests while processing pdf document"}}`},
		{"500_internal", 500, `{"error":{"message":"Cannot process pdf due to internal error"}}`},
		{"503_unavailable", 503, `{"error":{"message":"Service unavailable for document"}}`},
		{"400_quota_exceeded", 400, `{"error":{"message":"Insufficient quota to process pdf document"}}`},
		{"400_billing", 400, `{"error":{"message":"Billing account invalid for document processing"}}`},
		{"400_rate_limit_in_400", 400, `{"error":{"message":"Rate limit exceeded: cannot process pdf"}}`},
		{"400_context_length", 400, `{"error":{"message":"context_length_exceeded: invalid pdf document exceeds maximum context length"}}`},
		{"400_too_many_tokens", 400, `{"error":{"message":"Invalid request: too many tokens in document"}}`},
		{"400_timeout", 400, `{"error":{"message":"Request timeout: cannot process pdf"}}`},
		{"400_generic_invalid_no_pdf_cue", 400, `{"error":{"message":"Invalid temperature value"}}`},
		{"400_pdf_mentioned_no_rejection", 400, `{"error":{"message":"PDF upload succeeded"}}`},
		{"400_empty", 400, ""},
	}
	for _, tc := range negatives {
		t.Run("neg_"+tc.name, func(t *testing.T) {
			if isNativePDFUnsupportedError(tc.status, tc.body) {
				t.Fatalf("expected false for status=%d body=%s", tc.status, tc.body)
			}
		})
	}
}

func TestGeminiNativePDFError_ZeroKeyLeakage(t *testing.T) {
	secretKey := "AIzaSySUPER_SECRET_KEY_999"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, `{"error":{"message":"Unsupported application/pdf at https://generativelanguage.googleapis.com/v1beta/models/gemini:streamGenerateContent?alt=sse&key=%s"}}`, secretKey)
	}))
	defer srv.Close()

	baseURL := srv.URL
	model := store.Model{
		Provider:        protocol.ProviderGemini,
		ProviderModelID: "gemini-2.5-flash",
		BaseURL:         &baseURL,
		APIKeyRef:       secretKey,
	}
	p := NewGeminiProvider(srv.Client())
	_, err := p.Stream(context.Background(), StreamRequest{
		Model: model,
		Messages: []ChatMessage{{
			Role: RoleUser,
			Parts: []ContentPart{
				{Type: ContentPartDocument, MIMEType: "application/pdf", Filename: "a.pdf", Data: []byte("%PDF-1.4")},
			},
		}},
	})
	if err == nil {
		t.Fatal("expected error")
	}
	var pdfErr *NativePDFUnsupportedError
	if !errors.As(err, &pdfErr) {
		t.Fatalf("expected *NativePDFUnsupportedError, got %T: %v", err, err)
	}
	if strings.Contains(err.Error(), secretKey) || strings.Contains(pdfErr.Detail, secretKey) || strings.Contains(pdfErr.Detail, "generativelanguage.googleapis.com") {
		t.Fatalf("sensitive raw body or key leaked: %q / %q", err.Error(), pdfErr.Detail)
	}
}

func TestRouter_NativePDFDelayedCacheWrite_AndCompatTTL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":{"message":"Unsupported content block type \"file\" for application/pdf"}}`)
	}))
	defer srv.Close()

	router := NewRouter(nil, nil, srv.Client())
	baseURL := srv.URL
	model := store.Model{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "relay-chat-only",
		APIFormat:       string(protocol.ModelAPIFormatOpenAIChat),
		BaseURL:         &baseURL,
	}

	_, err := router.Stream(context.Background(), StreamRequest{
		Model: model,
		Messages: []ChatMessage{{
			Role: RoleUser,
			Parts: []ContentPart{
				{Type: ContentPartDocument, MIMEType: "application/pdf", Filename: "doc.pdf", Data: []byte("%PDF-1.7")},
			},
		}},
	})
	var pdfErr *NativePDFUnsupportedError
	if !errors.As(err, &pdfErr) {
		t.Fatalf("expected *NativePDFUnsupportedError, got %T: %v", err, err)
	}
	if pdfErr.ModelKey == "" || !strings.HasPrefix(pdfErr.ModelKey, providerCompatKeyPrefix) {
		t.Fatalf("unexpected ModelKey: %q", pdfErr.ModelKey)
	}

	// PM D1: Router MUST NOT write ParamNativePDFUnsupported on initial failure (delayed cache write).
	if router.IsNativePDFUnsupported(context.Background(), model) {
		t.Fatal("Router.Stream must not eagerly write ParamNativePDFUnsupported before Track B retry confirms")
	}

	// Explicit delayed write by TurnExecutor after Track B succeeds:
	router.MarkNativePDFUnsupported(context.Background(), pdfErr.ModelKey)
	if !router.IsNativePDFUnsupported(context.Background(), model) {
		t.Fatal("expected IsNativePDFUnsupported=true after MarkNativePDFUnsupported")
	}

	// Verify 24h TTL expiry on CompatStore.
	now := time.Now().UTC()
	router.CompatStore().nowFn = func() time.Time { return now.Add(ProviderCompatTTL + time.Minute) }
	if router.IsNativePDFUnsupported(context.Background(), model) {
		t.Fatal("expected ParamNativePDFUnsupported to expire after 24h TTL")
	}

	// Re-mark and verify InvalidateCacheCompat clears it immediately.
	router.CompatStore().nowFn = func() time.Time { return now }
	router.MarkNativePDFUnsupported(context.Background(), pdfErr.ModelKey)
	if !router.IsNativePDFUnsupported(context.Background(), model) {
		t.Fatal("expected IsNativePDFUnsupported=true after re-mark")
	}
	router.InvalidateCacheCompat(context.Background(), model)
	if router.IsNativePDFUnsupported(context.Background(), model) {
		t.Fatal("expected InvalidateCacheCompat to clear ParamNativePDFUnsupported")
	}
}

func TestRoleToolMultimodalImages_FourProviders(t *testing.T) {
	imgBytes := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	imgB64 := base64.StdEncoding.EncodeToString(imgBytes)
	baseMsgs := []ChatMessage{
		{Role: RoleUser, Content: "Read scanned page 1"},
		{
			Role: RoleAssistant,
			ToolCalls: []ToolCall{{
				ID:        "call_scan_1",
				Name:      "attachment_read",
				Arguments: json.RawMessage(`{"attachment_id":"att-1","render_pages":true}`),
			}},
		},
		{
			Role: RoleTool,
			ToolResult: &ToolResult{
				CallID:  "call_scan_1",
				Name:    "attachment_read",
				Content: "Rendered page 1 of scan.pdf",
				Images: []ContentPart{{
					Type:     ContentPartImage,
					MIMEType: "image/jpeg",
					Data:     imgBytes,
				}},
			},
		},
	}

	// 1. Anthropic: tool_result content array with text + base64 image block.
	t.Run("anthropic", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n"))
			_, _ = w.Write([]byte("data: {\"type\":\"message_stop\"}\n\n"))
		}))
		defer srv.Close()

		p := NewAnthropicProvider(srv.Client())
		ch, err := p.Stream(context.Background(), StreamRequest{
			Model: store.Model{
				Provider:        protocol.ProviderAnthropic,
				ProviderModelID: "claude-3-7-sonnet",
				BaseURL:         &srv.URL,
				SupportsTools:   true,
				SupportsVision:  true,
			},
			Messages: baseMsgs,
		})
		if err != nil {
			t.Fatalf("anthropic Stream: %v", err)
		}
		for range ch {
		}
		rawJSON, _ := json.Marshal(body)
		s := string(rawJSON)
		if !strings.Contains(s, `"type":"tool_result"`) || !strings.Contains(s, `"type":"image"`) || !strings.Contains(s, imgB64) {
			t.Fatalf("anthropic tool_result missing multimodal image block: %s", s)
		}
	})

	// 2. Gemini: functionResponse + inline_data part.
	t.Run("gemini", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n"))
		}))
		defer srv.Close()

		p := NewGeminiProvider(srv.Client())
		ch, err := p.Stream(context.Background(), StreamRequest{
			Model: store.Model{
				Provider:        protocol.ProviderGemini,
				ProviderModelID: "gemini-2.5-pro",
				BaseURL:         &srv.URL,
				SupportsTools:   true,
				SupportsVision:  true,
			},
			Messages: baseMsgs,
		})
		if err != nil {
			t.Fatalf("gemini Stream: %v", err)
		}
		for range ch {
		}
		rawJSON, _ := json.Marshal(body)
		s := string(rawJSON)
		if !strings.Contains(s, `"functionResponse"`) || !strings.Contains(s, `"inline_data"`) || !strings.Contains(s, imgB64) {
			t.Fatalf("gemini tool result missing functionResponse+inline_data: %s", s)
		}
	})

	// 3. OpenAI Chat Completions: role=tool text + follow-up role=user image_url data URI.
	t.Run("openai_chat_completions", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer srv.Close()

		p := NewOpenAICompatProvider(srv.Client())
		ch, err := p.Stream(context.Background(), StreamRequest{
			Model: store.Model{
				Provider:        protocol.ProviderOpenAICompat,
				ProviderModelID: "gpt-4o",
				BaseURL:         &srv.URL,
				SupportsTools:   true,
				SupportsVision:  true,
			},
			Messages: baseMsgs,
		})
		if err != nil {
			t.Fatalf("openai Stream: %v", err)
		}
		for range ch {
		}
		rawJSON, _ := json.Marshal(body)
		s := string(rawJSON)
		if !strings.Contains(s, `"role":"tool"`) || !strings.Contains(s, `"type":"image_url"`) || !strings.Contains(s, "data:image/jpeg;base64,"+imgB64) {
			t.Fatalf("openai chat completions missing tool+user image_url payload: %s", s)
		}
	})

	// 4. OpenAI Responses API: function_call_output array with input_text + input_image data URI.
	t.Run("openai_responses", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n"))
			_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":2}}}\n\n"))
		}))
		defer srv.Close()

		p := NewOpenAIResponsesProvider(srv.Client())
		ch, err := p.Stream(context.Background(), StreamRequest{
			Model: store.Model{
				Provider:        protocol.ProviderOpenAICompat,
				ProviderModelID: "gpt-5",
				BaseURL:         &srv.URL,
				SupportsTools:   true,
				SupportsVision:  true,
			},
			Messages: baseMsgs,
		})
		if err != nil {
			t.Fatalf("openai responses Stream: %v", err)
		}
		for range ch {
		}
		rawJSON, _ := json.Marshal(body)
		s := string(rawJSON)
		if !strings.Contains(s, `"type":"function_call_output"`) || !strings.Contains(s, `"type":"input_image"`) || !strings.Contains(s, "data:image/jpeg;base64,"+imgB64) {
			t.Fatalf("openai responses missing function_call_output input_image payload: %s", s)
		}
	})
}
