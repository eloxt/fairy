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

	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
)

const defaultOpenAIBaseURL = "https://api.openai.com/v1"

type OpenAICompatProvider struct {
	Client *http.Client
}

func NewOpenAICompatProvider(client *http.Client) *OpenAICompatProvider {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	return &OpenAICompatProvider{Client: client}
}

func (p *OpenAICompatProvider) Stream(ctx context.Context, req StreamRequest) (<-chan StreamChunk, error) {
	baseURL := defaultOpenAIBaseURL
	if req.Model.BaseURL != nil && strings.TrimSpace(*req.Model.BaseURL) != "" {
		baseURL = strings.TrimRight(strings.TrimSpace(*req.Model.BaseURL), "/")
	}
	endpoint := baseURL + "/chat/completions"

	combinedSys := CombineSystemPrompt(req.SystemPrefix, req.SystemDynamic)
	msgs := buildOpenAIMessages(combinedSys, req.Messages)
	hasDoc := HasDocumentInput(req.Messages)

	sentParams := make(map[CompatParam]bool)
	useCaching := req.effectiveSupportsCaching()

	if ShouldInjectOpenAICacheControl(req) {
		if RefreshOpenAICacheMarkers(msgs) > 0 {
			sentParams[ParamCacheControl] = true
		}
	}

	payload := map[string]any{
		"model":    req.Model.ProviderModelID,
		"messages": msgs,
		"stream":   true,
	}
	if !req.isParamRefused(ParamStreamOptions) {
		payload["stream_options"] = map[string]any{"include_usage": true}
		sentParams[ParamStreamOptions] = true
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	} else if req.Model.MaxOutputTokens > 0 {
		payload["max_tokens"] = req.Model.MaxOutputTokens
	}
	if req.Temperature != nil && !isOpenAIReasoningModel(req.Model.ProviderModelID) {
		payload["temperature"] = *req.Temperature
	}
	if req.DisableThinking && isOpenAIReasoningModel(req.Model.ProviderModelID) {
		payload["reasoning_effort"] = "minimal"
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
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, td := range req.Tools {
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        td.Name,
					"description": td.Description,
					"parameters":  SanitizeSchemaForOpenAI(td.InputSchema),
				},
			})
		}
		payload["tools"] = tools
		if strings.EqualFold(strings.TrimSpace(req.ToolChoice), "none") && !req.isParamRefused(ParamToolChoiceNone) {
			payload["tool_choice"] = "none"
			sentParams[ParamToolChoiceNone] = true
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal openai request: %w", err)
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
			return nil, ParseRateLimitError("openai-compat", resp.StatusCode, resp.Header, detail, time.Now().UTC())
		}
		if refused := DetectRefusedParams(resp.StatusCode, detail, sentParams); len(refused) > 0 {
			return nil, &ParamRefusedError{StatusCode: resp.StatusCode, Params: refused, Detail: detail}
		}
		if hasDoc && isNativePDFUnsupportedError(resp.StatusCode, detail) {
			return nil, newNativePDFUnsupportedError("openai-compat", req.Model, resp.StatusCode)
		}
		return nil, fmt.Errorf("openai-compat API error %d: %s", resp.StatusCode, detail)
	}

	out := make(chan StreamChunk, 32)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		defer streamCancel()
		parseOpenAISSE(streamCtx, streamCancel, resp.Body, sentParams, hasDoc, req.Model, out)
	}()
	return out, nil
}

func buildOpenAIMessages(systemPrefix string, reqMsgs []ChatMessage) []map[string]any {
	reqMsgs = SanitizeChatMessages(reqMsgs, SanitizeProfileOpenAIChat)
	msgs := make([]map[string]any, 0, len(reqMsgs)+1)
	if strings.TrimSpace(systemPrefix) != "" {
		msgs = append(msgs, map[string]any{
			"role":    "system",
			"content": systemPrefix,
		})
	}
	var pendingToolImages []ContentPart
	flushPendingToolImages := func() {
		if len(pendingToolImages) == 0 {
			return
		}
		parts := make([]map[string]any, 0, len(pendingToolImages)+1)
		parts = append(parts, map[string]any{
			"type": "text",
			"text": "[Image(s) returned by the preceding tool call(s)]",
		})
		for _, part := range pendingToolImages {
			if part.Type != ContentPartImage || len(part.Data) == 0 {
				continue
			}
			mt := strings.TrimSpace(part.MIMEType)
			if mt == "" {
				mt = "image/jpeg"
			}
			dataURI := fmt.Sprintf("data:%s;base64,%s", mt, base64.StdEncoding.EncodeToString(part.Data))
			parts = append(parts, map[string]any{
				"type": "image_url",
				"image_url": map[string]any{
					"url":    dataURI,
					"detail": "auto",
				},
			})
		}
		if len(parts) > 1 {
			msgs = append(msgs, map[string]any{
				"role":    "user",
				"content": parts,
			})
		}
		pendingToolImages = nil
	}

	for _, m := range reqMsgs {
		if m.Role != RoleTool {
			flushPendingToolImages()
		}
		switch m.Role {
		case RoleUser:
			if m.HasImageParts() || m.HasDocumentParts() {
				parts := make([]map[string]any, 0, len(m.Parts))
				for _, part := range m.Parts {
					switch part.Type {
					case ContentPartText:
						if part.Text != "" {
							parts = append(parts, map[string]any{
								"type": "text",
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
							"type": "image_url",
							"image_url": map[string]any{
								"url":    dataURI,
								"detail": "auto",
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
						dataURI := fmt.Sprintf("data:%s;base64,%s", mt, base64.StdEncoding.EncodeToString(part.Data))
						parts = append(parts, map[string]any{
							"type": "file",
							"file": map[string]any{
								"filename":  normalizePDFFilename(part.Filename),
								"file_data": dataURI,
							},
						})
					}
				}
				msgs = append(msgs, map[string]any{"role": "user", "content": parts})
			} else {
				msgs = append(msgs, map[string]any{"role": "user", "content": m.CombinedText()})
			}
		case RoleAssistant:
			item := map[string]any{"role": "assistant", "content": m.CombinedText()}
			if len(m.ToolCalls) > 0 {
				tcs := make([]map[string]any, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					argsStr := strings.TrimSpace(string(tc.Arguments))
					if argsStr == "" {
						argsStr = "{}"
					}
					tcs = append(tcs, map[string]any{
						"id":   tc.ID,
						"type": "function",
						"function": map[string]any{
							"name":      tc.Name,
							"arguments": argsStr,
						},
					})
				}
				item["tool_calls"] = tcs
			}
			msgs = append(msgs, item)
		case RoleTool:
			if m.ToolResult == nil {
				continue
			}
			msgs = append(msgs, map[string]any{
				"role":         "tool",
				"tool_call_id": m.ToolResult.CallID,
				"content":      m.ToolResult.Content,
			})
			if len(m.ToolResult.Images) > 0 {
				pendingToolImages = append(pendingToolImages, m.ToolResult.Images...)
			}
		}
	}
	flushPendingToolImages()
	return msgs
}

func isOpenAIReasoningModel(modelID string) bool {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	// Strip provider prefix like "openai/o3-mini".
	if idx := strings.LastIndex(lower, "/"); idx >= 0 {
		lower = lower[idx+1:]
	}
	// Non-reasoning chat variants must NOT receive reasoning_effort.
	if strings.HasPrefix(lower, "gpt-5-chat") || strings.HasPrefix(lower, "gpt-6-chat") {
		return false
	}
	for _, prefix := range []string{"o1", "o3", "o4", "gpt-5", "gpt-6", "deepseek-reasoner", "qwq"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func parseOpenAISSE(ctx context.Context, cancel context.CancelFunc, r io.Reader, sentParams map[CompatParam]bool, hasDoc bool, model store.Model, out chan<- StreamChunk) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	type tcAcc struct {
		id      string
		name    string
		args    strings.Builder
		runaway *RunawayGuard
	}
	toolAccs := make(map[int]*tcAcc)
	var (
		usage      TokenUsage
		stopReason string
		emittedAny bool
		sawDone    bool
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

	flushTools := func(reachedCleanEnd bool) bool {
		if len(toolAccs) == 0 {
			return true
		}
		idxs := make([]int, 0, len(toolAccs))
		for idx := range toolAccs {
			idxs = append(idxs, idx)
		}
		sort.Ints(idxs)
		for _, idx := range idxs {
			acc := toolAccs[idx]
			rawArgs := strings.TrimSpace(acc.args.String())
			if rawArgs == "" {
				rawArgs = "{}"
			}
			if !json.Valid([]byte(rawArgs)) && (!reachedCleanEnd || stopReason == "length") {
				sr := stopReason
				if sr == "" {
					sr = "eof"
				}
				sendErr(&CutoffToolCallError{
					CallID:     acc.id,
					ToolName:   acc.name,
					StopReason: sr,
					RawArgs:    rawArgs,
				})
				return false
			}
			if !send(StreamChunk{ToolCall: &ToolCall{
				ID:        acc.id,
				Name:      acc.name,
				Arguments: json.RawMessage(rawArgs),
			}}) {
				return false
			}
		}
		toolAccs = make(map[int]*tcAcc)
		return true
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
			data = line
		} else {
			continue
		}
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			sawDone = true
			if !flushTools(true) {
				return
			}
			u := usage
			send(StreamChunk{Usage: &u, StopReason: stopReason, Done: true})
			return
		}

		var chunk struct {
			Error *struct {
				Message string `json:"message"`
				Type    string `json:"type"`
				Param   string `json:"param"`
				Code    any    `json:"code"`
			} `json:"error"`
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage *OpenAIChatRawUsage `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Error != nil && strings.TrimSpace(chunk.Error.Message) != "" {
			msg := strings.TrimSpace(chunk.Error.Message)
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
					sendErr(newNativePDFUnsupportedError("openai-compat", model, http.StatusOK))
					return
				}
				if IsRateLimitText(msg) {
					if cancel != nil {
						cancel()
					}
					sendErr(ParseRateLimitError("openai-compat", http.StatusTooManyRequests, nil, msg, time.Now().UTC()))
					return
				}
			}
			sendErr(fmt.Errorf("openai-compat stream error: %s", msg))
			return
		}

		if chunk.Usage != nil {
			usage = NormalizeOpenAIChatUsage(*chunk.Usage)
		}

		for _, ch := range chunk.Choices {
			if ch.Delta.Content != "" {
				if !send(StreamChunk{Delta: ch.Delta.Content}) {
					return
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				acc := toolAccs[tc.Index]
				if acc == nil {
					acc = &tcAcc{runaway: NewRunawayGuard()}
					toolAccs[tc.Index] = acc
				}
				if tc.ID != "" {
					acc.id = tc.ID
				}
				if tc.Function.Name != "" {
					acc.name = tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					acc.args.WriteString(tc.Function.Arguments)
					if acc.runaway.Write(tc.Function.Arguments) {
						if cancel != nil {
							cancel()
						}
						sendErr(&RunawayToolArgsError{
							CallID:         acc.id,
							ToolName:       acc.name,
							Period:         acc.runaway.DetectedPeriod(),
							RepeatedSample: acc.runaway.RepeatedSample(),
						})
						return
					}
				}
			}
			if ch.FinishReason != "" {
				stopReason = ch.FinishReason
			}
		}
	}

	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		sendErr(err)
		return
	}
	if !flushTools(sawDone || stopReason == "tool_calls" || stopReason == "stop") {
		return
	}
	u := usage
	send(StreamChunk{Usage: &u, StopReason: stopReason, Done: true})
}

// OpenAIEmbedder calls OpenAI-compatible /embeddings endpoint.
type OpenAIEmbedder struct {
	Client *http.Client
}

func NewOpenAIEmbedder(client *http.Client) *OpenAIEmbedder {
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	return &OpenAIEmbedder{Client: client}
}

func (e *OpenAIEmbedder) Embed(ctx context.Context, req EmbedRequest) (EmbedResponse, error) {
	if len(req.Texts) == 0 {
		return EmbedResponse{}, nil
	}
	baseURL := defaultOpenAIBaseURL
	if strings.TrimSpace(req.Config.BaseURL) != "" {
		baseURL = strings.TrimRight(strings.TrimSpace(req.Config.BaseURL), "/")
	}
	endpoint := baseURL + "/embeddings"

	payload := map[string]any{
		"model": req.Config.ProviderModelID,
		"input": req.Texts,
	}
	if req.Config.Dimensions > 0 {
		payload["dimensions"] = req.Config.Dimensions
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return EmbedResponse{}, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return EmbedResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiKey := req.effectiveAPIKey(); apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := e.Client.Do(httpReq)
	if err != nil {
		return EmbedResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return EmbedResponse{}, fmt.Errorf("%w: HTTP %d", ssrfguard.ErrRedirectDisallowed, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return EmbedResponse{}, fmt.Errorf("embedding API error %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	respBody, err := ssrfguard.ReadLimitedBody(resp.Body, maxEmbedRespBytes)
	if err != nil {
		return EmbedResponse{}, err
	}

	var parsed struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
		Usage struct {
			PromptTokens int64 `json:"prompt_tokens"`
			TotalTokens  int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return EmbedResponse{}, err
	}
	sort.Slice(parsed.Data, func(i, j int) bool { return parsed.Data[i].Index < parsed.Data[j].Index })
	vecs := make([][]float32, len(parsed.Data))
	for i, d := range parsed.Data {
		vecs[i] = d.Embedding
	}
	tokens := parsed.Usage.PromptTokens
	if tokens == 0 {
		tokens = parsed.Usage.TotalTokens
	}
	return EmbedResponse{
		Vectors:     vecs,
		InputTokens: tokens,
		Provider:    string(req.Config.Provider),
		ModelName:   req.Config.ProviderModelID,
	}, nil
}
