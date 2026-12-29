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
	"sort"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
)

// OpenAIResponsesProvider streams completions via the stateless OpenAI Responses API
// (POST {baseURL}/responses with store=false and include=["reasoning.encrypted_content"]).
type OpenAIResponsesProvider struct {
	Client *http.Client
}

func NewOpenAIResponsesProvider(client *http.Client) *OpenAIResponsesProvider {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	return &OpenAIResponsesProvider{Client: client}
}

func (p *OpenAIResponsesProvider) Stream(ctx context.Context, req StreamRequest) (<-chan StreamChunk, error) {
	baseURL := defaultOpenAIBaseURL
	if req.Model.BaseURL != nil && strings.TrimSpace(*req.Model.BaseURL) != "" {
		baseURL = strings.TrimRight(strings.TrimSpace(*req.Model.BaseURL), "/")
	}
	endpoint := baseURL + "/responses"
	if strings.HasSuffix(strings.ToLower(baseURL), "/responses") {
		endpoint = baseURL
	}

	sentParams := make(map[CompatParam]bool)
	useCaching := req.effectiveSupportsCaching()
	hasDoc := HasDocumentInput(req.Messages)

	payload := map[string]any{
		"model":  req.Model.ProviderModelID,
		"stream": true,
		"input":  buildOpenAIResponsesInput(req.Messages),
	}

	if combinedSys := CombineSystemPrompt(req.SystemPrefix, req.SystemDynamic); combinedSys != "" {
		payload["instructions"] = combinedSys
	}
	if !req.isParamRefused(ParamStore) {
		payload["store"] = false
		sentParams[ParamStore] = true
	}
	if !req.isParamRefused(ParamInclude) {
		payload["include"] = []string{"reasoning.encrypted_content"}
		sentParams[ParamInclude] = true
	}
	if req.MaxTokens > 0 {
		payload["max_output_tokens"] = req.MaxTokens
	} else if req.Model.MaxOutputTokens > 0 {
		payload["max_output_tokens"] = req.Model.MaxOutputTokens
	}
	if req.Temperature != nil && !isOpenAIReasoningModel(req.Model.ProviderModelID) {
		payload["temperature"] = *req.Temperature
	}
	if req.DisableThinking && isOpenAIReasoningModel(req.Model.ProviderModelID) {
		effort := "low"
		bare := bareModelName(req.Model.ProviderModelID)
		if strings.HasPrefix(bare, "gpt-5") || strings.HasPrefix(bare, "gpt-6") {
			effort = "minimal"
		}
		payload["reasoning"] = map[string]any{"effort": effort}
	}
	if useCaching && strings.TrimSpace(req.CacheKey) != "" && !req.isParamRefused(ParamPromptCacheKey) {
		payload["prompt_cache_key"] = strings.TrimSpace(req.CacheKey)
		sentParams[ParamPromptCacheKey] = true
	}
	if useCaching && !req.isParamRefused(ParamPromptCacheRetention) {
		retention := strings.TrimSpace(req.PromptCacheRetention)
		if retention == "" && supportsOpenAIPromptCacheRetention(req.Model.ProviderModelID) {
			retention = "24h"
		}
		if retention != "" {
			payload["prompt_cache_retention"] = retention
			sentParams[ParamPromptCacheRetention] = true
		}
	}

	if req.Model.SupportsTools && len(req.Tools) > 0 {
		// Responses API uses flattened tool definitions (no nested "function" wrapper).
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, td := range req.Tools {
			tools = append(tools, map[string]any{
				"type":        "function",
				"name":        td.Name,
				"description": td.Description,
				"parameters":  SanitizeSchemaForOpenAI(td.InputSchema),
				"strict":      false,
			})
		}
		payload["tools"] = tools
		switch strings.ToLower(strings.TrimSpace(req.ToolChoice)) {
		case "none":
			if !req.isParamRefused(ParamToolChoiceNone) {
				payload["tool_choice"] = "none"
				sentParams[ParamToolChoiceNone] = true
			}
		case "auto":
			payload["tool_choice"] = "auto"
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal openai responses request: %w", err)
	}

	streamCtx, streamCancel := context.WithCancel(ctx)
	httpReq, err := http.NewRequestWithContext(streamCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		streamCancel()
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiKey := ResolveAPIKey(req.Model.APIKeyRef); apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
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
			return nil, ParseRateLimitError("openai-responses", resp.StatusCode, resp.Header, detail, time.Now().UTC())
		}
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
			return nil, &ResponsesUnsupportedError{StatusCode: resp.StatusCode, Detail: detail}
		}
		if refused := DetectRefusedParams(resp.StatusCode, detail, sentParams); len(refused) > 0 {
			return nil, &ParamRefusedError{StatusCode: resp.StatusCode, Params: refused, Detail: detail}
		}
		if hasDoc && isNativePDFUnsupportedError(resp.StatusCode, detail) {
			return nil, newNativePDFUnsupportedError("openai-responses", req.Model, resp.StatusCode)
		}
		if (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) && isResponsesUnsupportedMessage(detail) {
			return nil, &ResponsesUnsupportedError{StatusCode: resp.StatusCode, Detail: detail}
		}
		return nil, fmt.Errorf("openai-responses API error %d: %s", resp.StatusCode, detail)
	}
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.Contains(ct, "text/html") {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		streamCancel()
		return nil, &ResponsesUnsupportedError{
			StatusCode: resp.StatusCode,
			Detail:     "received text/html response from /responses endpoint",
		}
	}

	out := make(chan StreamChunk, 32)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		defer streamCancel()
		parseOpenAIResponsesSSE(streamCtx, streamCancel, resp.Body, sentParams, hasDoc, req.Model, out)
	}()
	return out, nil
}

func isResponsesUnsupportedMessage(detail string) bool {
	lower := strings.ToLower(strings.TrimSpace(detail))
	if lower == "" {
		return false
	}
	for _, needle := range []string{
		"not implemented",
		"unsupported endpoint",
		"unknown path",
		"invalid url",
		"no route matched",
		"does not support responses",
		"responses api is not supported",
		"/responses is not supported",
		"chat.completion.chunk",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func buildOpenAIResponsesInput(reqMsgs []ChatMessage) []map[string]any {
	reqMsgs = SanitizeChatMessages(reqMsgs, SanitizeProfileOpenAIResponses)
	items := make([]map[string]any, 0, len(reqMsgs))
	for _, m := range reqMsgs {
		switch m.Role {
		case RoleUser:
			parts := make([]map[string]any, 0, max(1, len(m.Parts)))
			if len(m.Parts) > 0 {
				for _, part := range m.Parts {
					switch part.Type {
					case ContentPartText:
						if part.Text != "" {
							parts = append(parts, map[string]any{
								"type": "input_text",
								"text": part.Text,
							})
						}
					case ContentPartImage:
						if len(part.Data) == 0 {
							continue
						}
						mt := strings.TrimSpace(part.MIMEType)
						if mt == "" {
							mt = "image/jpeg"
						}
						dataURI := fmt.Sprintf("data:%s;base64,%s", mt, base64.StdEncoding.EncodeToString(part.Data))
						parts = append(parts, map[string]any{
							"type":      "input_image",
							"image_url": dataURI,
						})
					case ContentPartDocument:
						if len(part.Data) == 0 {
							continue
						}
						mt := strings.TrimSpace(part.MIMEType)
						if mt == "" {
							mt = "application/pdf"
						}
						dataURI := fmt.Sprintf("data:%s;base64,%s", mt, base64.StdEncoding.EncodeToString(part.Data))
						parts = append(parts, map[string]any{
							"type":      "input_file",
							"filename":  normalizePDFFilename(part.Filename),
							"file_data": dataURI,
						})
					}
				}
			}
			if len(parts) == 0 {
				parts = append(parts, map[string]any{
					"type": "input_text",
					"text": m.CombinedText(),
				})
			}
			items = append(items, map[string]any{
				"type":    "message",
				"role":    "user",
				"content": parts,
			})

		case RoleAssistant:
			for _, ri := range m.ReasoningItems {
				if strings.TrimSpace(ri.EncryptedContent) == "" {
					continue
				}
				rItem := map[string]any{
					"type":              "reasoning",
					"summary":           []any{},
					"encrypted_content": ri.EncryptedContent,
				}
				if strings.TrimSpace(ri.ID) != "" {
					rItem["id"] = ri.ID
				}
				items = append(items, rItem)
			}
			if text := m.CombinedText(); strings.TrimSpace(text) != "" {
				items = append(items, map[string]any{
					"type": "message",
					"role": "assistant",
					"content": []map[string]any{{
						"type": "output_text",
						"text": text,
					}},
				})
			}
			for _, tc := range m.ToolCalls {
				argsStr := strings.TrimSpace(string(tc.Arguments))
				if argsStr == "" {
					argsStr = "{}"
				}
				items = append(items, map[string]any{
					"type":      "function_call",
					"call_id":   tc.ID,
					"name":      tc.Name,
					"arguments": argsStr,
				})
			}

		case RoleTool:
			if m.ToolResult == nil {
				continue
			}
			var outputVal any = m.ToolResult.Content
			if len(m.ToolResult.Images) > 0 {
				parts := make([]map[string]any, 0, len(m.ToolResult.Images)+1)
				if m.ToolResult.Content != "" {
					parts = append(parts, map[string]any{
						"type": "input_text",
						"text": m.ToolResult.Content,
					})
				}
				for _, part := range m.ToolResult.Images {
					if part.Type != ContentPartImage || len(part.Data) == 0 {
						continue
					}
					mt := strings.TrimSpace(part.MIMEType)
					if mt == "" {
						mt = "image/jpeg"
					}
					dataURI := fmt.Sprintf("data:%s;base64,%s", mt, base64.StdEncoding.EncodeToString(part.Data))
					parts = append(parts, map[string]any{
						"type":      "input_image",
						"image_url": dataURI,
					})
				}
				if len(parts) > 0 {
					outputVal = parts
				}
			}
			items = append(items, map[string]any{
				"type":    "function_call_output",
				"call_id": m.ToolResult.CallID,
				"output":  outputVal,
			})
		}
	}
	return items
}

func parseOpenAIResponsesSSE(ctx context.Context, cancel context.CancelFunc, r io.Reader, sentParams map[CompatParam]bool, hasDoc bool, model store.Model, out chan<- StreamChunk) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	type respToolAcc struct {
		outputIndex int
		itemID      string
		callID      string
		name        string
		args        strings.Builder
		runaway     *RunawayGuard
		argsDone    bool
		emitted     bool
	}

	toolsByIndex := make(map[int]*respToolAcc)
	toolsByItemID := make(map[string]*respToolAcc)

	var (
		usage           TokenUsage
		stopReason      string
		emittedAny      bool
		hasToolCall     bool
		sawCompleted    bool
		currentEvent    string
		pendingBadTool  *ToolCall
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

	lookupTool := func(outputIdx *int, itemID string) *respToolAcc {
		if outputIdx != nil {
			if acc, ok := toolsByIndex[*outputIdx]; ok {
				return acc
			}
		}
		if itemID != "" {
			if acc, ok := toolsByItemID[itemID]; ok {
				return acc
			}
		}
		return nil
	}

	firstUnemittedTool := func() *respToolAcc {
		if len(toolsByIndex) == 0 {
			return nil
		}
		idxs := make([]int, 0, len(toolsByIndex))
		for idx := range toolsByIndex {
			idxs = append(idxs, idx)
		}
		sort.Ints(idxs)
		for _, idx := range idxs {
			if acc := toolsByIndex[idx]; acc != nil && !acc.emitted {
				return acc
			}
		}
		return nil
	}

	flushRemainingTools := func(reachedCleanEnd bool) bool {
		if len(toolsByIndex) == 0 {
			return true
		}
		idxs := make([]int, 0, len(toolsByIndex))
		for idx := range toolsByIndex {
			idxs = append(idxs, idx)
		}
		sort.Ints(idxs)
		for _, idx := range idxs {
			acc := toolsByIndex[idx]
			if acc == nil || acc.emitted {
				continue
			}
			rawArgs := strings.TrimSpace(acc.args.String())
			if rawArgs == "" {
				rawArgs = "{}"
			}
			if !json.Valid([]byte(rawArgs)) || (!reachedCleanEnd && !acc.argsDone) {
				sr := stopReason
				if sr == "" {
					sr = "eof"
				}
				sendErr(&CutoffToolCallError{
					CallID:     acc.callID,
					ToolName:   acc.name,
					StopReason: sr,
					RawArgs:    rawArgs,
				})
				return false
			}
			acc.emitted = true
			hasToolCall = true
			if !send(StreamChunk{ToolCall: &ToolCall{
				ID:        acc.callID,
				Name:      acc.name,
				Arguments: json.RawMessage(rawArgs),
			}}) {
				return false
			}
		}
		return true
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			currentEvent = ""
			continue
		}
		if strings.HasPrefix(line, "event:") {
			currentEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if !emittedAny {
			lowerLine := strings.ToLower(line)
			if strings.HasPrefix(lowerLine, "<!doctype") || strings.HasPrefix(lowerLine, "<html") {
				if cancel != nil {
					cancel()
				}
				sendErr(&ResponsesUnsupportedError{
					StatusCode: 200,
					Detail:     "received HTML body from /responses endpoint",
				})
				return
			}
		}
		data := ""
		if strings.HasPrefix(line, "data:") {
			data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		} else if !emittedAny && strings.HasPrefix(line, "{") {
			data = line
		} else {
			continue
		}
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			break
		}

		var evt struct {
			Type        string          `json:"type"`
			Object      string          `json:"object"`
			Choices     json.RawMessage `json:"choices"`
			Delta       string          `json:"delta"`
			Arguments   string          `json:"arguments"`
			ItemID      string          `json:"item_id"`
			OutputIndex *int            `json:"output_index"`
			Item        *struct {
				Type             string `json:"type"`
				ID               string `json:"id"`
				CallID           string `json:"call_id"`
				Name             string `json:"name"`
				Arguments        string `json:"arguments"`
				Status           string `json:"status"`
				EncryptedContent string `json:"encrypted_content"`
			} `json:"item"`
			Response *struct {
				ID                string                   `json:"id"`
				Status            string                   `json:"status"`
				Usage             *OpenAIResponsesRawUsage `json:"usage"`
				IncompleteDetails *struct {
					Reason string `json:"reason"`
				} `json:"incomplete_details"`
				Error *struct {
					Code    any    `json:"code"`
					Message string `json:"message"`
					Param   string `json:"param"`
					Type    string `json:"type"`
				} `json:"error"`
			} `json:"response"`
			Error *struct {
				Code    any    `json:"code"`
				Message string `json:"message"`
				Param   string `json:"param"`
				Type    string `json:"type"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &evt); err != nil {
			continue
		}

		evtType := strings.TrimSpace(evt.Type)
		if evtType == "" {
			evtType = currentEvent
		}

		// Misconfigured relay detection: /responses returned a Chat Completions chunk.
		if !emittedAny && (strings.EqualFold(evt.Object, "chat.completion.chunk") || (len(evt.Choices) > 0 && evtType == "")) {
			if cancel != nil {
				cancel()
			}
			sendErr(&ResponsesUnsupportedError{
				StatusCode: 200,
				Detail:     "received chat.completion.chunk from /responses endpoint",
			})
			return
		}

		if evtType == "" && evt.Error != nil {
			evtType = "error"
		}

		switch evtType {
		case "response.output_text.delta":
			if evt.Delta != "" {
				if !send(StreamChunk{Delta: evt.Delta}) {
					return
				}
			}

		case "response.output_item.added":
			if evt.Item == nil {
				continue
			}
			switch evt.Item.Type {
			case "function_call":
				idx := 0
				if evt.OutputIndex != nil {
					idx = *evt.OutputIndex
				} else {
					idx = len(toolsByIndex)
				}
				acc := &respToolAcc{
					outputIndex: idx,
					itemID:      evt.Item.ID,
					callID:      evt.Item.CallID,
					name:        evt.Item.Name,
					runaway:     NewRunawayGuard(),
				}
				if acc.callID == "" {
					acc.callID = evt.Item.ID
				}
				if evt.Item.Arguments != "" {
					acc.args.WriteString(evt.Item.Arguments)
					if acc.runaway.Write(evt.Item.Arguments) {
						if cancel != nil {
							cancel()
						}
						sendErr(&RunawayToolArgsError{
							CallID:         acc.callID,
							ToolName:       acc.name,
							Period:         acc.runaway.DetectedPeriod(),
							RepeatedSample: acc.runaway.RepeatedSample(),
						})
						return
					}
				}
				toolsByIndex[idx] = acc
				if acc.itemID != "" {
					toolsByItemID[acc.itemID] = acc
				}
			}

		case "response.function_call_arguments.delta":
			acc := lookupTool(evt.OutputIndex, evt.ItemID)
			if acc == nil {
				idx := len(toolsByIndex)
				if evt.OutputIndex != nil {
					idx = *evt.OutputIndex
				} else {
					for _, exists := toolsByIndex[idx]; exists; _, exists = toolsByIndex[idx] {
						idx++
					}
				}
				acc = &respToolAcc{
					outputIndex: idx,
					itemID:      evt.ItemID,
					callID:      evt.ItemID,
					runaway:     NewRunawayGuard(),
				}
				toolsByIndex[idx] = acc
				if evt.ItemID != "" {
					toolsByItemID[evt.ItemID] = acc
				}
			}
			if evt.Delta != "" {
				acc.args.WriteString(evt.Delta)
				if acc.runaway.Write(evt.Delta) {
					if cancel != nil {
						cancel()
					}
					sendErr(&RunawayToolArgsError{
						CallID:         acc.callID,
						ToolName:       acc.name,
						Period:         acc.runaway.DetectedPeriod(),
						RepeatedSample: acc.runaway.RepeatedSample(),
					})
					return
				}
			}

		case "response.function_call_arguments.done":
			acc := lookupTool(evt.OutputIndex, evt.ItemID)
			if acc != nil {
				if evt.Arguments != "" {
					if acc.args.Len() == 0 && acc.runaway.Write(evt.Arguments) {
						if cancel != nil {
							cancel()
						}
						sendErr(&RunawayToolArgsError{
							CallID:         acc.callID,
							ToolName:       acc.name,
							Period:         acc.runaway.DetectedPeriod(),
							RepeatedSample: acc.runaway.RepeatedSample(),
						})
						return
					}
					acc.args.Reset()
					acc.args.WriteString(evt.Arguments)
				}
				acc.argsDone = true
			}

		case "response.output_item.done":
			if evt.Item == nil {
				continue
			}
			switch evt.Item.Type {
			case "function_call":
				acc := lookupTool(evt.OutputIndex, evt.Item.ID)
				if acc == nil {
					idx := len(toolsByIndex)
					if evt.OutputIndex != nil {
						idx = *evt.OutputIndex
					}
					acc = &respToolAcc{
						outputIndex: idx,
						itemID:      evt.Item.ID,
						callID:      evt.Item.CallID,
						name:        evt.Item.Name,
						runaway:     NewRunawayGuard(),
					}
					toolsByIndex[idx] = acc
					if acc.itemID != "" {
						toolsByItemID[acc.itemID] = acc
					}
				}
				if evt.Item.CallID != "" {
					acc.callID = evt.Item.CallID
				}
				if acc.callID == "" {
					acc.callID = evt.Item.ID
				}
				if evt.Item.Name != "" {
					acc.name = evt.Item.Name
				}
				rawArgs := strings.TrimSpace(evt.Item.Arguments)
				if rawArgs == "" {
					rawArgs = strings.TrimSpace(acc.args.String())
				}
				if rawArgs == "" {
					rawArgs = "{}"
				}
				if acc.args.Len() == 0 && acc.runaway.Write(rawArgs) {
					if cancel != nil {
						cancel()
					}
					sendErr(&RunawayToolArgsError{
						CallID:         acc.callID,
						ToolName:       acc.name,
						Period:         acc.runaway.DetectedPeriod(),
						RepeatedSample: acc.runaway.RepeatedSample(),
					})
					return
				}
				if strings.EqualFold(evt.Item.Status, "incomplete") || !json.Valid([]byte(rawArgs)) {
					acc.emitted = true
					pendingBadTool = &ToolCall{
						ID:        acc.callID,
						Name:      acc.name,
						Arguments: json.RawMessage(rawArgs),
					}
					continue
				}
				if !acc.emitted {
					acc.emitted = true
					hasToolCall = true
					if !send(StreamChunk{ToolCall: &ToolCall{
						ID:        acc.callID,
						Name:      acc.name,
						Arguments: json.RawMessage(rawArgs),
					}}) {
						return
					}
				}

			case "reasoning":
				if strings.TrimSpace(evt.Item.EncryptedContent) != "" {
					if !send(StreamChunk{ReasoningItem: &ReasoningItem{
						ID:               evt.Item.ID,
						EncryptedContent: evt.Item.EncryptedContent,
					}}) {
						return
					}
				}
			}

		case "response.completed":
			sawCompleted = true
			if evt.Response != nil && evt.Response.Usage != nil {
				usage = NormalizeOpenAIResponsesUsage(*evt.Response.Usage)
			}
			if pendingBadTool != nil {
				sendErr(&CutoffToolCallError{
					CallID:     pendingBadTool.ID,
					ToolName:   pendingBadTool.Name,
					StopReason: "incomplete_tool_call",
					RawArgs:    string(pendingBadTool.Arguments),
				})
				return
			}
			if !flushRemainingTools(true) {
				return
			}
			stopReason = "stop"
			if hasToolCall {
				stopReason = "tool_calls"
			}
			u := usage
			send(StreamChunk{Usage: &u, StopReason: stopReason, Done: true})
			return

		case "response.incomplete":
			sawCompleted = true
			if evt.Response != nil && evt.Response.Usage != nil {
				usage = NormalizeOpenAIResponsesUsage(*evt.Response.Usage)
			}
			reason := "incomplete"
			if evt.Response != nil && evt.Response.IncompleteDetails != nil && strings.TrimSpace(evt.Response.IncompleteDetails.Reason) != "" {
				reason = strings.TrimSpace(evt.Response.IncompleteDetails.Reason)
			}
			stopReason = reason
			if pendingBadTool != nil {
				sendErr(&CutoffToolCallError{
					CallID:     pendingBadTool.ID,
					ToolName:   pendingBadTool.Name,
					StopReason: reason,
					RawArgs:    string(pendingBadTool.Arguments),
				})
				return
			}
			if unemitted := firstUnemittedTool(); unemitted != nil {
				sendErr(&CutoffToolCallError{
					CallID:     unemitted.callID,
					ToolName:   unemitted.name,
					StopReason: reason,
					RawArgs:    unemitted.args.String(),
				})
				return
			}
			u := usage
			send(StreamChunk{Usage: &u, StopReason: stopReason, Done: true})
			return

		case "response.failed", "error":
			msg := "openai-responses stream error"
			if evt.Error != nil && strings.TrimSpace(evt.Error.Message) != "" {
				msg = strings.TrimSpace(evt.Error.Message)
			} else if evt.Response != nil && evt.Response.Error != nil && strings.TrimSpace(evt.Response.Error.Message) != "" {
				msg = strings.TrimSpace(evt.Response.Error.Message)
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
					sendErr(newNativePDFUnsupportedError("openai-responses", model, http.StatusOK))
					return
				}
				if isResponsesUnsupportedMessage(msg) {
					if cancel != nil {
						cancel()
					}
					sendErr(&ResponsesUnsupportedError{StatusCode: 200, Detail: msg})
					return
				}
				if IsRateLimitText(msg) {
					if cancel != nil {
						cancel()
					}
					sendErr(ParseRateLimitError("openai-responses", http.StatusTooManyRequests, nil, msg, time.Now().UTC()))
					return
				}
			}
			sendErr(fmt.Errorf("openai-responses stream error: %s", msg))
			return
		}
	}

	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		sendErr(err)
		return
	}
	if pendingBadTool != nil {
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
	if !flushRemainingTools(sawCompleted) {
		return
	}
	if stopReason == "" {
		if hasToolCall {
			stopReason = "tool_calls"
		} else {
			stopReason = "stop"
		}
	}
	u := usage
	send(StreamChunk{Usage: &u, StopReason: stopReason, Done: true})
}
