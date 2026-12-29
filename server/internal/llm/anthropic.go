package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
)

const (
	defaultAnthropicBaseURL = "https://api.anthropic.com"
	anthropicPDFBetaHeader  = "pdfs-2024-09-25"
)

// mergeAnthropicBetaHeader merges one or more Anthropic beta feature tokens into an existing
// comma-separated anthropic-beta header value without duplicating or overwriting existing tokens.
func mergeAnthropicBetaHeader(existing string, tokens ...string) string {
	seen := make(map[string]struct{})
	out := make([]string, 0, len(tokens)+2)
	add := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			tok := strings.TrimSpace(part)
			if tok == "" {
				continue
			}
			if _, ok := seen[tok]; ok {
				continue
			}
			seen[tok] = struct{}{}
			out = append(out, tok)
		}
	}
	add(existing)
	for _, tok := range tokens {
		add(tok)
	}
	return strings.Join(out, ",")
}

type AnthropicProvider struct {
	Client *http.Client
}

func NewAnthropicProvider(client *http.Client) *AnthropicProvider {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	return &AnthropicProvider{Client: client}
}

func (p *AnthropicProvider) Stream(ctx context.Context, req StreamRequest) (<-chan StreamChunk, error) {
	baseURL := defaultAnthropicBaseURL
	if req.Model.BaseURL != nil && strings.TrimSpace(*req.Model.BaseURL) != "" {
		baseURL = strings.TrimRight(strings.TrimSpace(*req.Model.BaseURL), "/")
	}
	endpoint := baseURL + "/v1/messages"
	if strings.HasSuffix(strings.ToLower(baseURL), "/v1") {
		endpoint = baseURL + "/messages"
	}

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = req.Model.MaxOutputTokens
		if maxTokens <= 0 {
			maxTokens = 4096
		}
	}

	sentParams := make(map[CompatParam]bool)
	useCaching := req.effectiveSupportsCaching() && !req.isParamRefused(ParamCacheControl)
	const maxAnthropicCacheBreakpoints = 4

	var sysBlocks []map[string]any
	hasStaticSys := false
	if strings.TrimSpace(req.SystemPrefix) != "" {
		sysBlocks = append(sysBlocks, map[string]any{
			"type": "text",
			"text": req.SystemPrefix,
		})
		hasStaticSys = true
	}
	if strings.TrimSpace(req.SystemDynamic) != "" {
		// Dynamic block stays uncached so static system block Prompt Cache remains stable.
		sysBlocks = append(sysBlocks, map[string]any{
			"type": "text",
			"text": req.SystemDynamic,
		})
	}

	anthropicMsgs := buildAnthropicMessages(req.Messages)
	hasDoc := HasDocumentInput(req.Messages)

	var tools []map[string]any
	if req.Model.SupportsTools && len(req.Tools) > 0 {
		tools = make([]map[string]any, 0, len(req.Tools))
		for _, td := range req.Tools {
			tools = append(tools, map[string]any{
				"name":         td.Name,
				"description":  td.Description,
				"input_schema": td.InputSchema,
			})
		}
	}

	// Always clear any residual cache_control markers before refreshing the 4-breakpoint budget:
	// (1) last tool, (2) last static system block, (3-4) last 2 non-system messages' last block.
	StripAnthropicCacheControl(tools, sysBlocks, anthropicMsgs)
	if useCaching {
		usedBreakpoints := 0
		if len(tools) > 0 && usedBreakpoints < maxAnthropicCacheBreakpoints {
			tools[len(tools)-1]["cache_control"] = map[string]string{"type": "ephemeral"}
			usedBreakpoints++
		}
		if hasStaticSys && usedBreakpoints < maxAnthropicCacheBreakpoints {
			sysBlocks[0]["cache_control"] = map[string]string{"type": "ephemeral"}
			usedBreakpoints++
		}
		if usedBreakpoints < maxAnthropicCacheBreakpoints {
			msgBudget := maxAnthropicCacheBreakpoints - usedBreakpoints
			if msgBudget > 2 {
				msgBudget = 2
			}
			usedBreakpoints += applyAnthropicMessageCacheBreakpoints(anthropicMsgs, msgBudget)
		}
		if usedBreakpoints > 0 {
			sentParams[ParamCacheControl] = true
		}
	}

	payload := map[string]any{
		"model":      req.Model.ProviderModelID,
		"max_tokens": maxTokens,
		"stream":     true,
		"messages":   anthropicMsgs,
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.DisableThinking && strings.Contains(strings.ToLower(req.Model.ProviderModelID), "thinking") {
		payload["thinking"] = map[string]any{"type": "disabled"}
	}
	if len(sysBlocks) > 0 {
		payload["system"] = sysBlocks
	}
	if len(tools) > 0 {
		payload["tools"] = tools
		if strings.EqualFold(strings.TrimSpace(req.ToolChoice), "none") && !req.isParamRefused(ParamToolChoiceNone) {
			payload["tool_choice"] = map[string]any{"type": "none"}
			sentParams[ParamToolChoiceNone] = true
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic request: %w", err)
	}

	streamCtx, streamCancel := context.WithCancel(ctx)
	httpReq, err := http.NewRequestWithContext(streamCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		streamCancel()
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	if hasDoc {
		httpReq.Header.Set("anthropic-beta", mergeAnthropicBetaHeader(httpReq.Header.Get("anthropic-beta"), anthropicPDFBetaHeader))
	}
	if apiKey := ResolveAPIKey(req.Model.APIKeyRef); apiKey != "" {
		httpReq.Header.Set("x-api-key", apiKey)
	}

	resp, err := p.Client.Do(httpReq)
	if err != nil {
		streamCancel()
		return nil, err
	}
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		streamCancel()
		detail := strings.TrimSpace(string(errBody))
		if resp.StatusCode == http.StatusTooManyRequests {
			return nil, ParseRateLimitError("anthropic", resp.StatusCode, resp.Header, detail, time.Now().UTC())
		}
		if refused := DetectRefusedParams(resp.StatusCode, detail, sentParams); len(refused) > 0 {
			return nil, &ParamRefusedError{StatusCode: resp.StatusCode, Params: refused, Detail: detail}
		}
		if hasDoc && isNativePDFUnsupportedError(resp.StatusCode, detail) {
			return nil, newNativePDFUnsupportedError("anthropic", req.Model, resp.StatusCode)
		}
		return nil, fmt.Errorf("anthropic API error %d: %s", resp.StatusCode, detail)
	}

	out := make(chan StreamChunk, 32)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		defer streamCancel()
		parseAnthropicSSE(streamCtx, streamCancel, resp.Body, sentParams, hasDoc, req.Model, out)
	}()
	return out, nil
}

func applyAnthropicMessageCacheBreakpoints(msgs []map[string]any, maxBreakpoints int) int {
	if maxBreakpoints <= 0 || len(msgs) == 0 {
		return 0
	}
	placed := 0
	for i := len(msgs) - 1; i >= 0 && placed < maxBreakpoints; i-- {
		msg := msgs[i]
		switch c := msg["content"].(type) {
		case string:
			if strings.TrimSpace(c) == "" {
				continue
			}
			msg["content"] = []map[string]any{{
				"type":          "text",
				"text":          c,
				"cache_control": map[string]string{"type": "ephemeral"},
			}}
			placed++
		case []map[string]any:
			for j := len(c) - 1; j >= 0; j-- {
				blk := c[j]
				if blk == nil {
					continue
				}
				if t, _ := blk["type"].(string); t == "text" {
					if txt, _ := blk["text"].(string); strings.TrimSpace(txt) == "" {
						continue
					}
				}
				blk["cache_control"] = map[string]string{"type": "ephemeral"}
				placed++
				break
			}
		}
	}
	return placed
}

func buildAnthropicMessages(msgs []ChatMessage) []map[string]any {
	msgs = SanitizeChatMessages(msgs, SanitizeProfileAnthropic)
	out := make([]map[string]any, 0, len(msgs))
	appendUserBlock := func(block map[string]any) {
		if len(out) > 0 && out[len(out)-1]["role"] == "user" {
			last := out[len(out)-1]
			switch c := last["content"].(type) {
			case []map[string]any:
				last["content"] = append(c, block)
			case string:
				blocks := make([]map[string]any, 0, 2)
				if c != "" {
					blocks = append(blocks, map[string]any{"type": "text", "text": c})
				}
				blocks = append(blocks, block)
				last["content"] = blocks
			default:
				last["content"] = []map[string]any{block}
			}
			return
		}
		out = append(out, map[string]any{
			"role":    "user",
			"content": []map[string]any{block},
		})
	}
	for _, m := range msgs {
		switch m.Role {
		case RoleUser:
			if len(m.Parts) > 0 {
				blocks := make([]map[string]any, 0, len(m.Parts))
				for _, part := range m.Parts {
					switch part.Type {
					case ContentPartText:
						if part.Text != "" {
							blocks = append(blocks, map[string]any{"type": "text", "text": part.Text})
						}
					case ContentPartImage:
						if len(part.Data) == 0 {
							continue
						}
						mt := strings.TrimSpace(part.MIMEType)
						if mt == "" {
							mt = "image/jpeg"
						}
						blocks = append(blocks, map[string]any{
							"type": "image",
							"source": map[string]any{
								"type":       "base64",
								"media_type": mt,
								"data":       base64.StdEncoding.EncodeToString(part.Data),
							},
						})
					case ContentPartDocument:
						if len(part.Data) == 0 {
							continue
						}
						mt := strings.TrimSpace(part.MIMEType)
						if mt == "" {
							mt = "application/pdf"
						}
						blocks = append(blocks, map[string]any{
							"type": "document",
							"source": map[string]any{
								"type":       "base64",
								"media_type": mt,
								"data":       base64.StdEncoding.EncodeToString(part.Data),
							},
						})
					}
				}
				if len(blocks) == 0 && m.Content != "" {
					blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
				}
				if len(out) > 0 && out[len(out)-1]["role"] == "user" {
					for _, blk := range blocks {
						appendUserBlock(blk)
					}
				} else if len(blocks) > 0 {
					out = append(out, map[string]any{
						"role":    "user",
						"content": blocks,
					})
				}
				continue
			}
			if len(out) > 0 && out[len(out)-1]["role"] == "user" {
				if m.Content != "" {
					appendUserBlock(map[string]any{"type": "text", "text": m.Content})
				}
			} else {
				out = append(out, map[string]any{
					"role":    "user",
					"content": m.Content,
				})
			}
		case RoleAssistant:
			if len(m.ToolCalls) == 0 && len(m.Parts) == 0 {
				if strings.TrimSpace(m.Content) == "" {
					continue
				}
				out = append(out, map[string]any{
					"role":    "assistant",
					"content": m.Content,
				})
				continue
			}
			blocks := make([]map[string]any, 0, len(m.Parts)+len(m.ToolCalls)+1)
			if len(m.Parts) > 0 {
				for _, part := range m.Parts {
					if part.Type == ContentPartText && strings.TrimSpace(part.Text) != "" {
						blocks = append(blocks, map[string]any{"type": "text", "text": part.Text})
					}
				}
			} else if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
			}
			for _, tc := range m.ToolCalls {
				var inputObj any = map[string]any{}
				if len(tc.Arguments) > 0 {
					_ = json.Unmarshal(tc.Arguments, &inputObj)
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Name,
					"input": inputObj,
				})
			}
			if len(blocks) == 0 {
				continue
			}
			out = append(out, map[string]any{
				"role":    "assistant",
				"content": blocks,
			})
		case RoleTool:
			if m.ToolResult == nil {
				continue
			}
			var contentVal any = m.ToolResult.Content
			if len(m.ToolResult.Images) > 0 {
				blocks := make([]map[string]any, 0, len(m.ToolResult.Images)+1)
				if m.ToolResult.Content != "" {
					blocks = append(blocks, map[string]any{"type": "text", "text": m.ToolResult.Content})
				}
				for _, part := range m.ToolResult.Images {
					if part.Type != ContentPartImage || len(part.Data) == 0 {
						continue
					}
					mt := strings.TrimSpace(part.MIMEType)
					if mt == "" {
						mt = "image/jpeg"
					}
					blocks = append(blocks, map[string]any{
						"type": "image",
						"source": map[string]any{
							"type":       "base64",
							"media_type": mt,
							"data":       base64.StdEncoding.EncodeToString(part.Data),
						},
					})
				}
				if len(blocks) > 0 {
					contentVal = blocks
				}
			}
			appendUserBlock(map[string]any{
				"type":        "tool_result",
				"tool_use_id": m.ToolResult.CallID,
				"content":     contentVal,
				"is_error":    m.ToolResult.IsError,
			})
		}
	}
	return out
}

func parseAnthropicSSE(ctx context.Context, cancel context.CancelFunc, r io.Reader, sentParams map[CompatParam]bool, hasDoc bool, model store.Model, out chan<- StreamChunk) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var (
		usage           TokenUsage
		stopReason      string
		curToolID       string
		curTool         string
		toolArgs        strings.Builder
		inTool          bool
		emittedAny      bool
		sawMessageStop  bool
		pendingBadTool  *ToolCall
		runaway         = NewRunawayGuard()
	)

	send := func(c StreamChunk) bool {
		if c.Delta != "" || c.ToolCall != nil {
			emittedAny = true
		}
		select {
		case <-ctx.Done():
			return false
		case out <- c:
			return true
		}
	}

	sendErr := func(err error) {
		select {
		case out <- StreamChunk{Err: err}:
		default:
			select {
			case out <- StreamChunk{Err: err}:
			case <-time.After(2 * time.Second):
			}
		}
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		data := ""
		if strings.HasPrefix(line, "data:") {
			data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		} else if !emittedAny && strings.HasPrefix(line, "{") {
			// Some relays emit a raw JSON error payload under HTTP 200 without SSE "data:" framing.
			data = line
		} else {
			continue
		}
		if data == "" || data == "[DONE]" {
			continue
		}

		var evt struct {
			Type    string `json:"type"`
			Message *struct {
				Usage struct {
					InputTokens              int64 `json:"input_tokens"`
					CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
					CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
					OutputTokens             int64 `json:"output_tokens"`
				} `json:"usage"`
			} `json:"message"`
			ContentBlock *struct {
				Type  string          `json:"type"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content_block"`
			Delta *struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Usage *struct {
				OutputTokens int64 `json:"output_tokens"`
			} `json:"usage"`
			Error *struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &evt); err != nil {
			continue
		}
		if evt.Type == "" && evt.Error != nil {
			evt.Type = "error"
		}

		switch evt.Type {
		case "message_start":
			if evt.Message != nil {
				usage = NormalizeAnthropicUsage(
					evt.Message.Usage.InputTokens,
					evt.Message.Usage.CacheCreationInputTokens,
					evt.Message.Usage.CacheReadInputTokens,
					evt.Message.Usage.OutputTokens,
				)
			}
		case "content_block_start":
			if evt.ContentBlock != nil && evt.ContentBlock.Type == "tool_use" {
				inTool = true
				curToolID = evt.ContentBlock.ID
				curTool = evt.ContentBlock.Name
				toolArgs.Reset()
				runaway.Reset()
				if len(evt.ContentBlock.Input) > 0 && string(evt.ContentBlock.Input) != "{}" {
					s := string(evt.ContentBlock.Input)
					toolArgs.WriteString(s)
					if runaway.Write(s) {
						if cancel != nil {
							cancel()
						}
						sendErr(&RunawayToolArgsError{
							CallID:         curToolID,
							ToolName:       curTool,
							Period:         runaway.DetectedPeriod(),
							RepeatedSample: runaway.RepeatedSample(),
						})
						return
					}
				}
			}
		case "content_block_delta":
			if evt.Delta == nil {
				continue
			}
			switch evt.Delta.Type {
			case "text_delta":
				if evt.Delta.Text != "" && !send(StreamChunk{Delta: evt.Delta.Text}) {
					return
				}
			case "input_json_delta":
				if inTool {
					toolArgs.WriteString(evt.Delta.PartialJSON)
					if runaway.Write(evt.Delta.PartialJSON) {
						if cancel != nil {
							cancel()
						}
						sendErr(&RunawayToolArgsError{
							CallID:         curToolID,
							ToolName:       curTool,
							Period:         runaway.DetectedPeriod(),
							RepeatedSample: runaway.RepeatedSample(),
						})
						return
					}
				}
			}
		case "content_block_stop":
			if inTool {
				rawArgs := strings.TrimSpace(toolArgs.String())
				if rawArgs == "" {
					rawArgs = "{}"
				}
				tc := &ToolCall{
					ID:        curToolID,
					Name:      curTool,
					Arguments: json.RawMessage(rawArgs),
				}
				inTool = false
				if !json.Valid([]byte(rawArgs)) {
					// Hold invalid tool call until stop_reason arrives to distinguish max_tokens cutoff vs repairable JSON.
					pendingBadTool = tc
				} else if !send(StreamChunk{ToolCall: tc}) {
					return
				}
			}
		case "message_delta":
			if evt.Delta != nil && evt.Delta.StopReason != "" {
				stopReason = evt.Delta.StopReason
			}
			if evt.Usage != nil && evt.Usage.OutputTokens > 0 {
				usage.OutputTokens = evt.Usage.OutputTokens
			}
		case "message_stop":
			sawMessageStop = true
			if inTool {
				sendErr(&CutoffToolCallError{
					CallID:     curToolID,
					ToolName:   curTool,
					StopReason: stopReason,
					RawArgs:    toolArgs.String(),
				})
				return
			}
			if pendingBadTool != nil {
				if stopReason == "max_tokens" {
					sendErr(&CutoffToolCallError{
						CallID:     pendingBadTool.ID,
						ToolName:   pendingBadTool.Name,
						StopReason: stopReason,
						RawArgs:    string(pendingBadTool.Arguments),
					})
					return
				}
				if !send(StreamChunk{ToolCall: pendingBadTool}) {
					return
				}
				pendingBadTool = nil
			}
			u := usage
			send(StreamChunk{Usage: &u, StopReason: stopReason, Done: true})
			return
		case "error":
			msg := "anthropic stream error"
			if evt.Error != nil && evt.Error.Message != "" {
				msg = evt.Error.Message
			}
			if !emittedAny {
				if refused := DetectRefusedParams(200, data, sentParams); len(refused) > 0 {
					if cancel != nil {
						cancel()
					}
					sendErr(&ParamRefusedError{StatusCode: 200, Params: refused, Detail: msg})
					return
				}
				if hasDoc && isNativePDFUnsupportedError(http.StatusOK, data) {
					if cancel != nil {
						cancel()
					}
					sendErr(newNativePDFUnsupportedError("anthropic", model, http.StatusOK))
					return
				}
				if IsRateLimitText(msg) {
					if cancel != nil {
						cancel()
					}
					sendErr(ParseRateLimitError("anthropic", http.StatusTooManyRequests, nil, msg, time.Now().UTC()))
					return
				}
			}
			sendErr(fmt.Errorf("%s", msg))
			return
		}
	}

	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		sendErr(err)
		return
	}
	if inTool {
		sr := stopReason
		if sr == "" {
			sr = "eof"
		}
		sendErr(&CutoffToolCallError{
			CallID:     curToolID,
			ToolName:   curTool,
			StopReason: sr,
			RawArgs:    toolArgs.String(),
		})
		return
	}
	if pendingBadTool != nil {
		if !sawMessageStop || stopReason == "max_tokens" {
			sr := stopReason
			if sr == "" {
				sr = "eof"
			}
			sendErr(&CutoffToolCallError{
				CallID:     pendingBadTool.ID,
				ToolName:   pendingBadTool.Name,
				StopReason: sr,
				RawArgs:    string(pendingBadTool.Arguments),
			})
			return
		}
		if !send(StreamChunk{ToolCall: pendingBadTool}) {
			return
		}
	}
	u := usage
	send(StreamChunk{Usage: &u, StopReason: stopReason, Done: true})
}
