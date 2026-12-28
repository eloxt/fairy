package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type stubAttachmentToolProvider struct {
	mu           sync.Mutex
	execCalls    int
	result       ToolExecutionResult
	includeSearch bool
}

func (p *stubAttachmentToolProvider) Name() string { return "builtin:attachment" }

func (p *stubAttachmentToolProvider) Definitions(_ context.Context, _ ExecutionContext) []llm.ToolDefinition {
	defs := []llm.ToolDefinition{
		{
			Name:        "attachment_read",
			Description: "Read an attachment by ID",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"attachment_id": map[string]any{"type": "string"},
				},
				"required": []string{"attachment_id"},
			},
		},
		{
			Name:        "attachment_search",
			Description: "Search inside an attachment by ID",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"attachment_id": map[string]any{"type": "string"},
					"query":         map[string]any{"type": "string"},
				},
				"required": []string{"attachment_id", "query"},
			},
		},
	}
	if p.includeSearch {
		defs = append(defs, llm.ToolDefinition{
			Name:        "tool_search",
			Description: "Search deferred tools",
			InputSchema: map[string]any{"type": "object"},
		})
	}
	return defs
}

func (p *stubAttachmentToolProvider) Execute(_ context.Context, _ ExecutionContext, _ llm.ToolCall) (ToolExecutionResult, error) {
	p.mu.Lock()
	p.execCalls++
	res := p.result
	p.mu.Unlock()
	if res.Content == "" {
		res.Content = "PDF content read via Track B tool"
	}
	return res, nil
}

func samplePDFMessages() []llm.ChatMessage {
	return []llm.ChatMessage{
		{
			Role:    llm.RoleUser,
			Content: "Please summarize this contract",
			Parts: []llm.ContentPart{
				{Type: llm.ContentPartText, Text: "Please summarize this contract"},
				{
					Type:         llm.ContentPartDocument,
					MIMEType:     protocol.AttachmentMIMEPDF,
					Filename:     "contract.pdf",
					Data:         []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n%%EOF\n"),
					AttachmentID: "att_contract_1",
					PageCount:    6,
					SizeBytes:    2048,
				},
			},
		},
	}
}

func TestTurnExecutor_NativePDFFallback_SuccessWritesCompat_AndSecondTurnUsesTrackB(t *testing.T) {
	var (
		mu       sync.Mutex
		reqCount int
		bodies   []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqCount++
		callNum := reqCount
		bodies = append(bodies, string(raw))
		mu.Unlock()

		// Call 1: relay rejects OpenAI Chat "file" block with HTTP 400.
		if callNum == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"message":"Unsupported content block type \"file\" for application/pdf"}}`)
			return
		}
		// Call 2: Track B fallback retry succeeds and calls attachment_read.
		if callNum == 2 {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_pdf_1\",\"function\":{\"name\":\"attachment_read\",\"arguments\":\"{\\\"attachment_id\\\":\\\"att_contract_1\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		// Call 3: Final answer after tool execution.
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Contract summarized via Track B.\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	router := llm.NewRouter(nil, nil, srv.Client())
	baseURL := srv.URL
	model := store.Model{
		ID:              "m-relay-pdf",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "relay-gpt",
		APIFormat:       string(protocol.ModelAPIFormatOpenAIChat),
		BaseURL:         &baseURL,
		SupportsTools:   true,
		SupportsVision:  true,
		MaxOutputTokens: 2048,
	}

	attProvider := &stubAttachmentToolProvider{includeSearch: true}
	reg := NewToolRegistry(attProvider)
	exec := NewTurnExecutor(router, reg, nil)

	var sseErrors int
	var loadedChanged []string
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx: ExecutionContext{
			UserID: "user-1",
			BotID:  "bot-1",
			Model:  model,
		},
		SystemPrefix:        "You are Fairy.",
		Messages:            samplePDFMessages(),
		FreezeToolExpansion: true, // Verify fallback explicitly bypasses FreezeToolExpansion
		OnLoadedToolsChanged: func(_ context.Context, tools []string) {
			loadedChanged = append([]string(nil), tools...)
		},
		OnEvent: func(evt AgentEvent) {
			if evt.Type == protocol.SSEEventError {
				sseErrors++
			}
		},
	})
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if res.Status != protocol.MessageStatusCompleted {
		t.Fatalf("expected completed status, got %s", res.Status)
	}
	if res.Content != "Contract summarized via Track B." {
		t.Fatalf("unexpected content: %q", res.Content)
	}
	if sseErrors != 0 {
		t.Fatalf("expected zero user-visible SSE error events, got %d", sseErrors)
	}
	if !router.IsNativePDFUnsupported(context.Background(), model) {
		t.Fatalf("expected CompatStore to record ParamNativePDFUnsupported after Track B retry succeeded")
	}

	// Verify attachment_read & attachment_search were monotonically activated even under FreezeToolExpansion.
	joinedLoaded := strings.Join(loadedChanged, ",")
	if !strings.Contains(joinedLoaded, "attachment_read") || !strings.Contains(joinedLoaded, "attachment_search") {
		t.Fatalf("expected attachment_read & attachment_search in loaded_tools, got %v", loadedChanged)
	}

	// Verify Call 2 payload contained <attached_file ... /> handle and tools, with zero binary file block.
	mu.Lock()
	b2 := bodies[1]
	mu.Unlock()
	var parsedCall2 struct {
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(b2), &parsedCall2); err != nil {
		t.Fatalf("unmarshal Call 2 body: %v", err)
	}
	foundHandle := false
	for _, m := range parsedCall2.Messages {
		if s, ok := m.Content.(string); ok && strings.Contains(s, `<attached_file id="att_contract_1" name="contract.pdf" type="pdf" size="2 KB" pages="6" />`) {
			foundHandle = true
		}
	}
	if !foundHandle {
		t.Fatalf("expected Track B retry payload to contain decoded attached_file handle, got:\n%s", b2)
	}
	if strings.Contains(b2, `"type":"file"`) {
		t.Fatalf("expected Track B retry payload to have no native file block, got:\n%s", b2)
	}
	if !strings.Contains(b2, `"attachment_read"`) || !strings.Contains(b2, `"attachment_search"`) {
		t.Fatalf("expected Track B retry payload to expose attachment tools, got:\n%s", b2)
	}

	// Turn 2: CompatStore now reports IsNativePDFUnsupported=true, so Assembler routes straight to Track B.
	if !router.IsNativePDFUnsupported(context.Background(), model) {
		t.Fatalf("Turn 2 expected router.IsNativePDFUnsupported=true after compat cache hit")
	}
	if !router.CompatStore().IsRefused(context.Background(), model, llm.ParamNativePDFUnsupported) {
		t.Fatalf("Turn 2 expected ParamNativePDFUnsupported in CompatStore")
	}
}

func TestTurnExecutor_NativePDFFallback_RetryFails4xx429_DoesNotPoisonCompatStore(t *testing.T) {
	for _, retryStatus := range []struct {
		name   string
		status int
		body   string
	}{
		{"retry_400_non_pdf", http.StatusBadRequest, `{"error":{"message":"invalid account state"}}`},
		{"retry_429_rate_limit", http.StatusTooManyRequests, `{"error":{"message":"rate limit exceeded"}}`},
	} {
		t.Run(retryStatus.name, func(t *testing.T) {
			var calls int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls == 1 {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = fmt.Fprint(w, `{"error":{"message":"Unsupported content block type \"file\" for application/pdf"}}`)
					return
				}
				w.WriteHeader(retryStatus.status)
				_, _ = fmt.Fprint(w, retryStatus.body)
			}))
			defer srv.Close()

			router := llm.NewRouter(nil, nil, srv.Client())
			baseURL := srv.URL
			model := store.Model{
				ID:              "m-poison-guard",
				Provider:        protocol.ProviderOpenAICompat,
				ProviderModelID: "relay-flaky",
				APIFormat:       string(protocol.ModelAPIFormatOpenAIChat),
				BaseURL:         &baseURL,
				SupportsTools:   true,
			}

			exec := NewTurnExecutor(router, NewToolRegistry(&stubAttachmentToolProvider{}), nil)
			res, err := exec.Execute(context.Background(), TurnRequest{
				ExecCtx:  ExecutionContext{UserID: "u1", BotID: "b1", Model: model},
				Messages: samplePDFMessages(),
			})
			if err == nil || res.Status != protocol.MessageStatusFailed {
				t.Fatalf("expected failure when Track B retry fails, got status=%s err=%v", res.Status, err)
			}
			if calls != 2 {
				t.Fatalf("expected exactly 2 upstream calls (1 Track A + 1 Track B retry), got %d", calls)
			}
			if router.IsNativePDFUnsupported(context.Background(), model) {
				t.Fatalf("PM D1 anti-poisoning violated: CompatStore MUST NOT be written when Track B retry fails")
			}
		})
	}
}

func TestTurnExecutor_NativePDFFallback_SupportsToolsFalse_ReturnsChineseNoticeWithoutCacheWrite(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":{"message":"Unsupported content block type \"file\" for application/pdf"}}`)
	}))
	defer srv.Close()

	router := llm.NewRouter(nil, nil, srv.Client())
	baseURL := srv.URL
	model := store.Model{
		ID:              "m-no-tools",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "no-tools-model",
		APIFormat:       string(protocol.ModelAPIFormatOpenAIChat),
		BaseURL:         &baseURL,
		SupportsTools:   false,
	}

	exec := NewTurnExecutor(router, nil, nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:  ExecutionContext{UserID: "u1", BotID: "b1", Model: model},
		Messages: samplePDFMessages(),
	})
	if err != nil {
		t.Fatalf("expected graceful completion, got err: %v", err)
	}
	if res.Status != protocol.MessageStatusCompleted {
		t.Fatalf("expected completed status, got %s", res.Status)
	}
	if res.Content != NativePDFUnsupportedNoToolsMessage {
		t.Fatalf("unexpected Chinese notice:\ngot:  %q\nwant: %q", res.Content, NativePDFUnsupportedNoToolsMessage)
	}
	if calls != 1 {
		t.Fatalf("expected no retry when SupportsTools=false, got %d calls", calls)
	}
	if router.IsNativePDFUnsupported(context.Background(), model) {
		t.Fatalf("expected CompatStore NOT written when SupportsTools=false")
	}
}

type sseFirstFramePDFProvider struct {
	calls  int
	marked []string
}

func (p *sseFirstFramePDFProvider) Stream(ctx context.Context, req llm.StreamRequest) (<-chan llm.StreamChunk, error) {
	p.calls++
	ch := make(chan llm.StreamChunk, 4)
	if ctx.Err() != nil {
		close(ch)
		return nil, ctx.Err()
	}
	if p.calls == 1 {
		ch <- llm.StreamChunk{Err: &llm.NativePDFUnsupportedError{
			ModelKey:   llm.CompatModelKey(req.Model),
			Provider:   string(req.Model.Provider),
			StatusCode: http.StatusOK,
			Detail:     "upstream rejected native PDF document input",
		}}
		close(ch)
		return ch, nil
	}
	ch <- llm.StreamChunk{Delta: "Recovered from SSE first-frame error.", Done: true}
	close(ch)
	return ch, nil
}

func (p *sseFirstFramePDFProvider) MarkNativePDFUnsupported(_ context.Context, modelKey string) {
	p.marked = append(p.marked, modelKey)
}

func TestTurnExecutor_NativePDFFallback_SSEFirstFrame_AndCancellationGuard(t *testing.T) {
	model := store.Model{
		ID:              "m-sse",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-relay",
		SupportsTools:   true,
	}

	// 1. HTTP 200 SSE first-frame error triggers same-turn fallback and writes compat key on success.
	prov := &sseFirstFramePDFProvider{}
	exec := NewTurnExecutor(prov, NewToolRegistry(&stubAttachmentToolProvider{}), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:  ExecutionContext{UserID: "u1", BotID: "b1", Model: model},
		Messages: samplePDFMessages(),
	})
	if err != nil {
		t.Fatalf("SSE fallback failed: %v", err)
	}
	if res.Content != "Recovered from SSE first-frame error." {
		t.Fatalf("unexpected content: %q", res.Content)
	}
	if len(prov.marked) != 1 {
		t.Fatalf("expected 1 compat mark after SSE fallback success, got %v", prov.marked)
	}

	// 2. Canceled context MUST NOT trigger PDF fallback or write compat store.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	prov2 := &sseFirstFramePDFProvider{}
	exec2 := NewTurnExecutor(prov2, NewToolRegistry(&stubAttachmentToolProvider{}), nil)
	res2, err2 := exec2.Execute(cancelCtx, TurnRequest{
		ExecCtx:  ExecutionContext{UserID: "u1", BotID: "b1", Model: model},
		Messages: samplePDFMessages(),
	})
	if err2 != nil {
		t.Fatalf("canceled turn returned unexpected err: %v", err2)
	}
	if res2.Status != protocol.MessageStatusStopped {
		t.Fatalf("expected stopped status on cancel, got %s", res2.Status)
	}
	if len(prov2.marked) != 0 {
		t.Fatalf("canceled turn must never mark compat store, got %v", prov2.marked)
	}
}

type capturingToolResultProvider struct {
	mu       sync.Mutex
	calls    int
	seenMsgs []llm.ChatMessage
}

func (p *capturingToolResultProvider) Stream(_ context.Context, req llm.StreamRequest) (<-chan llm.StreamChunk, error) {
	p.mu.Lock()
	p.calls++
	callNum := p.calls
	p.seenMsgs = append([]llm.ChatMessage(nil), req.Messages...)
	p.mu.Unlock()

	ch := make(chan llm.StreamChunk, 4)
	if callNum == 1 {
		ch <- llm.StreamChunk{ToolCall: &llm.ToolCall{
			ID:        "tc_1",
			Name:      "attachment_read",
			Arguments: json.RawMessage(`{"attachment_id":"att_1"}`),
		}}
		ch <- llm.StreamChunk{Done: true}
		close(ch)
		return ch, nil
	}
	ch <- llm.StreamChunk{Delta: "Done", Done: true}
	close(ch)
	return ch, nil
}

func TestTurnExecutor_Skip3070Truncate_HardCap32K_AndImagesUntouched(t *testing.T) {
	model := store.Model{
		ID:              "m-trunc",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-3-7-sonnet",
		SupportsTools:   true,
	}
	imgBytes := []byte("fake-jpeg-page-bytes")

	// Case A: 31,000 runes with Skip3070Truncate=true (> 30,000 default 30/70 threshold, <= 32,000 hard cap)
	// MUST pass through intact (footer preserved!) and keep Images untouched.
	footer := "\n[进度：已展示第 1–5 页 / 共 20 页，如需继续请调用 attachment_read]"
	body31k := strings.Repeat("中", 31000-utf8.RuneCountInString(footer)) + footer
	attProvA := &stubAttachmentToolProvider{
		result: ToolExecutionResult{
			Content:          body31k,
			Skip3070Truncate: true,
			Images: []llm.ContentPart{
				{Type: llm.ContentPartImage, MIMEType: "image/jpeg", Data: imgBytes},
			},
		},
	}
	llmProvA := &capturingToolResultProvider{}
	execA := NewTurnExecutor(llmProvA, NewToolRegistry(attProvA), nil)
	_, err := execA.Execute(context.Background(), TurnRequest{
		ExecCtx:  ExecutionContext{UserID: "u1", BotID: "b1", Model: model},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "read"}},
	})
	if err != nil {
		t.Fatalf("Case A Execute: %v", err)
	}
	var toolResA *llm.ToolResult
	for _, m := range llmProvA.seenMsgs {
		if m.Role == llm.RoleTool && m.ToolResult != nil {
			toolResA = m.ToolResult
		}
	}
	if toolResA == nil {
		t.Fatalf("Case A missing tool result")
	}
	if toolResA.Content != body31k {
		t.Fatalf("Case A expected Skip3070Truncate to preserve 31K content & footer intact; got len=%d runes", utf8.RuneCountInString(toolResA.Content))
	}
	if len(toolResA.Images) != 1 || string(toolResA.Images[0].Data) != string(imgBytes) {
		t.Fatalf("Case A expected Images channel untouched, got %#v", toolResA.Images)
	}

	// Case B: 35,000 runes with Skip3070Truncate=true MUST be capped at AbsoluteMaxToolOutputRunes (32,000)
	// with valid UTF-8 and Images still untouched.
	body35k := strings.Repeat("汉", 35000)
	attProvB := &stubAttachmentToolProvider{
		result: ToolExecutionResult{
			Content:          body35k,
			Skip3070Truncate: true,
			Images: []llm.ContentPart{
				{Type: llm.ContentPartImage, MIMEType: "image/jpeg", Data: imgBytes},
			},
		},
	}
	llmProvB := &capturingToolResultProvider{}
	execB := NewTurnExecutor(llmProvB, NewToolRegistry(attProvB), nil)
	_, err = execB.Execute(context.Background(), TurnRequest{
		ExecCtx:  ExecutionContext{UserID: "u1", BotID: "b1", Model: model},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "read"}},
	})
	if err != nil {
		t.Fatalf("Case B Execute: %v", err)
	}
	var toolResB *llm.ToolResult
	for _, m := range llmProvB.seenMsgs {
		if m.Role == llm.RoleTool && m.ToolResult != nil {
			toolResB = m.ToolResult
		}
	}
	if toolResB == nil {
		t.Fatalf("Case B missing tool result")
	}
	if rc := utf8.RuneCountInString(toolResB.Content); rc > AbsoluteMaxToolOutputRunes {
		t.Fatalf("Case B exceeded 32K hard cap: got %d runes", rc)
	}
	if !utf8.ValidString(toolResB.Content) {
		t.Fatalf("Case B produced invalid UTF-8")
	}
	if len(toolResB.Images) != 1 || string(toolResB.Images[0].Data) != string(imgBytes) {
		t.Fatalf("Case B expected Images channel untouched, got %#v", toolResB.Images)
	}
}
