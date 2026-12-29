package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
)

const defaultGeminiBaseURL = "https://generativelanguage.googleapis.com"

var geminiSensitiveQueryRe = regexp.MustCompile(`(?i)([?&](?:key|api_key|apikey|token|access_token|secret)=)[^&\s"'<>]+`)

func sanitizeGeminiURL(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		if idx := strings.IndexByte(rawURL, '?'); idx >= 0 {
			return rawURL[:idx] + "?[REDACTED]"
		}
		return redactGeminiKeyInText(rawURL)
	}
	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			lower := strings.ToLower(k)
			if lower == "key" || strings.Contains(lower, "key") || strings.Contains(lower, "token") || strings.Contains(lower, "secret") {
				q.Del(k)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func redactGeminiKeyInText(s string) string {
	if s == "" {
		return ""
	}
	return geminiSensitiveQueryRe.ReplaceAllString(s, "${1}[REDACTED]")
}

func sanitizeGeminiTransportError(err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		inner := ue.Err
		if inner != nil {
			var nestedUE *url.Error
			if errors.As(inner, &nestedUE) {
				inner = sanitizeGeminiTransportError(inner)
			} else if geminiSensitiveQueryRe.MatchString(inner.Error()) {
				inner = errors.New(redactGeminiKeyInText(inner.Error()))
			}
		}
		return &url.Error{
			Op:  ue.Op,
			URL: sanitizeGeminiURL(ue.URL),
			Err: inner,
		}
	}
	if geminiSensitiveQueryRe.MatchString(err.Error()) {
		return errors.New(redactGeminiKeyInText(err.Error()))
	}
	return err
}

type GeminiProvider struct {
	Client *http.Client
}

func NewGeminiProvider(client *http.Client) *GeminiProvider {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	return &GeminiProvider{Client: client}
}

func (p *GeminiProvider) Stream(ctx context.Context, req StreamRequest) (<-chan StreamChunk, error) {
	baseURL := defaultGeminiBaseURL
	if req.Model.BaseURL != nil && strings.TrimSpace(*req.Model.BaseURL) != "" {
		baseURL = strings.TrimRight(strings.TrimSpace(*req.Model.BaseURL), "/")
	}
	apiKey := ResolveAPIKey(req.Model.APIKeyRef)
	prefix := baseURL + "/v1beta"
	if strings.HasSuffix(strings.ToLower(baseURL), "/v1beta") || strings.HasSuffix(strings.ToLower(baseURL), "/v1") {
		prefix = baseURL
	}
	endpoint := fmt.Sprintf("%s/models/%s:streamGenerateContent?alt=sse", prefix, url.PathEscape(req.Model.ProviderModelID))
	if apiKey != "" {
		endpoint += "&key=" + url.QueryEscape(apiKey)
	}

	hasDoc := HasDocumentInput(req.Messages)
	payload := map[string]any{
		"contents": buildGeminiContents(req.Messages),
	}
	if combinedSys := CombineSystemPrompt(req.SystemPrefix, req.SystemDynamic); combinedSys != "" {
		payload["system_instruction"] = map[string]any{
			"parts": []map[string]any{{"text": combinedSys}},
		}
	}
	genCfg := map[string]any{}
	if req.MaxTokens > 0 {
		genCfg["maxOutputTokens"] = req.MaxTokens
	} else if req.Model.MaxOutputTokens > 0 {
		genCfg["maxOutputTokens"] = req.Model.MaxOutputTokens
	}
	if req.Temperature != nil {
		genCfg["temperature"] = *req.Temperature
	}
	if req.DisableThinking {
		if budget, ok := geminiMinimalThinkingBudget(req.Model.ProviderModelID); ok {
			genCfg["thinkingConfig"] = map[string]any{
				"thinkingBudget": budget,
			}
		}
	}
	if len(genCfg) > 0 {
		payload["generationConfig"] = genCfg
	}
	sentParams := make(map[CompatParam]bool)
	if req.Model.SupportsTools && len(req.Tools) > 0 {
		decls := make([]map[string]any, 0, len(req.Tools))
		for _, td := range req.Tools {
			decls = append(decls, map[string]any{
				"name":        td.Name,
				"description": td.Description,
				"parameters":  SanitizeSchemaForGemini(td.InputSchema),
			})
		}
		payload["tools"] = []map[string]any{{"function_declarations": decls}}
		if strings.EqualFold(strings.TrimSpace(req.ToolChoice), "none") && !req.isParamRefused(ParamToolChoiceNone) {
			payload["toolConfig"] = map[string]any{
				"functionCallingConfig": map[string]any{
					"mode": "NONE",
				},
			}
			sentParams[ParamToolChoiceNone] = true
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal gemini request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, sanitizeGeminiTransportError(err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := p.Client.Do(httpReq)
	if err != nil {
		return nil, sanitizeGeminiTransportError(err)
	}
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		detail := redactGeminiKeyInText(strings.TrimSpace(string(errBody)))
		if resp.StatusCode == http.StatusTooManyRequests {
			return nil, ParseRateLimitError("gemini", resp.StatusCode, resp.Header, detail, time.Now().UTC())
		}
		if refused := DetectRefusedParams(resp.StatusCode, detail, sentParams); len(refused) > 0 {
			return nil, &ParamRefusedError{StatusCode: resp.StatusCode, Params: refused, Detail: detail}
		}
		if hasDoc && isNativePDFUnsupportedError(resp.StatusCode, detail) {
			return nil, newNativePDFUnsupportedError("gemini", req.Model, resp.StatusCode)
		}
		return nil, fmt.Errorf("gemini API error %d: %s", resp.StatusCode, detail)
	}

	out := make(chan StreamChunk, 32)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		parseGeminiSSE(ctx, resp.Body, sentParams, hasDoc, req.Model, out)
	}()
	return out, nil
}

func buildGeminiContents(msgs []ChatMessage) []map[string]any {
	msgs = SanitizeChatMessages(msgs, SanitizeProfileGemini)
	out := make([]map[string]any, 0, len(msgs))
	appendUserPart := func(part map[string]any) {
		if len(out) > 0 && out[len(out)-1]["role"] == "user" {
			if parts, ok := out[len(out)-1]["parts"].([]map[string]any); ok {
				out[len(out)-1]["parts"] = append(parts, part)
				return
			}
		}
		out = append(out, map[string]any{
			"role":  "user",
			"parts": []map[string]any{part},
		})
	}
	for _, m := range msgs {
		switch m.Role {
		case RoleUser:
			if len(m.Parts) > 0 {
				added := false
				for _, part := range m.Parts {
					switch part.Type {
					case ContentPartText:
						if part.Text != "" {
							appendUserPart(map[string]any{"text": part.Text})
							added = true
						}
					case ContentPartImage:
						if len(part.Data) == 0 {
							continue
						}
						mt := strings.TrimSpace(part.MIMEType)
						if mt == "" {
							mt = "image/jpeg"
						}
						appendUserPart(map[string]any{
							"inline_data": map[string]any{
								"mime_type": mt,
								"data":      base64.StdEncoding.EncodeToString(part.Data),
							},
						})
						added = true
					case ContentPartDocument:
						if len(part.Data) == 0 {
							continue
						}
						mt := strings.TrimSpace(part.MIMEType)
						if mt == "" {
							mt = "application/pdf"
						}
						appendUserPart(map[string]any{
							"inline_data": map[string]any{
								"mime_type": mt,
								"data":      base64.StdEncoding.EncodeToString(part.Data),
							},
						})
						added = true
					}
				}
				if !added && m.Content != "" {
					appendUserPart(map[string]any{"text": m.Content})
				}
				continue
			}
			appendUserPart(map[string]any{"text": m.Content})
		case RoleAssistant:
			parts := make([]map[string]any, 0, len(m.Parts)+len(m.ToolCalls)+1)
			if len(m.Parts) > 0 {
				for _, part := range m.Parts {
					if part.Type == ContentPartText && part.Text != "" {
						parts = append(parts, map[string]any{"text": part.Text})
					}
				}
			} else if m.Content != "" {
				parts = append(parts, map[string]any{"text": m.Content})
			}
			for _, tc := range m.ToolCalls {
				var argsObj any = map[string]any{}
				if len(tc.Arguments) > 0 {
					_ = json.Unmarshal(tc.Arguments, &argsObj)
				}
				parts = append(parts, map[string]any{
					"functionCall": map[string]any{
						"name": tc.Name,
						"args": argsObj,
					},
				})
			}
			if len(parts) == 0 {
				continue
			}
			out = append(out, map[string]any{"role": "model", "parts": parts})
		case RoleTool:
			if m.ToolResult == nil {
				continue
			}
			appendUserPart(map[string]any{
				"functionResponse": map[string]any{
					"name":     m.ToolResult.Name,
					"response": map[string]any{"result": m.ToolResult.Content, "is_error": m.ToolResult.IsError},
				},
			})
			for _, part := range m.ToolResult.Images {
				if part.Type != ContentPartImage || len(part.Data) == 0 {
					continue
				}
				mt := strings.TrimSpace(part.MIMEType)
				if mt == "" {
					mt = "image/jpeg"
				}
				appendUserPart(map[string]any{
					"inline_data": map[string]any{
						"mime_type": mt,
						"data":      base64.StdEncoding.EncodeToString(part.Data),
					},
				})
			}
		}
	}
	return out
}

// GeminiEmbedder calls the Google Gemini batchEmbedContents endpoint.
type GeminiEmbedder struct {
	Client *http.Client
}

func NewGeminiEmbedder(client *http.Client) *GeminiEmbedder {
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	return &GeminiEmbedder{Client: client}
}

func (e *GeminiEmbedder) Embed(ctx context.Context, req EmbedRequest) (EmbedResponse, error) {
	if len(req.Texts) == 0 {
		return EmbedResponse{}, nil
	}
	baseURL := defaultGeminiBaseURL
	if strings.TrimSpace(req.Config.BaseURL) != "" {
		baseURL = strings.TrimRight(strings.TrimSpace(req.Config.BaseURL), "/")
	}
	modelID := strings.TrimSpace(req.Config.ProviderModelID)
	if modelID == "" {
		modelID = "text-embedding-004"
	}
	modelResource := modelID
	if !strings.HasPrefix(modelResource, "models/") {
		modelResource = "models/" + modelResource
	}
	apiKey := req.effectiveAPIKey()
	endpoint := fmt.Sprintf("%s/v1beta/models/%s:batchEmbedContents", baseURL, url.PathEscape(strings.TrimPrefix(modelResource, "models/")))
	if apiKey != "" {
		endpoint += "?key=" + url.QueryEscape(apiKey)
	}

	items := make([]map[string]any, 0, len(req.Texts))
	var estTokens int64
	for _, t := range req.Texts {
		estTokens += int64(store.EstimateTokens(t))
		entry := map[string]any{
			"model": modelResource,
			"content": map[string]any{
				"parts": []map[string]any{{"text": t}},
			},
		}
		if req.Config.Dimensions > 0 {
			entry["outputDimensionality"] = req.Config.Dimensions
		}
		items = append(items, entry)
	}

	bodyBytes, err := json.Marshal(map[string]any{"requests": items})
	if err != nil {
		return EmbedResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return EmbedResponse{}, sanitizeGeminiTransportError(err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := e.Client.Do(httpReq)
	if err != nil {
		return EmbedResponse{}, sanitizeGeminiTransportError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return EmbedResponse{}, fmt.Errorf("%w: HTTP %d", ssrfguard.ErrRedirectDisallowed, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return EmbedResponse{}, fmt.Errorf("gemini embedding API error %d: %s", resp.StatusCode, redactGeminiKeyInText(strings.TrimSpace(string(errBody))))
	}

	respBody, err := ssrfguard.ReadLimitedBody(resp.Body, maxEmbedRespBytes)
	if err != nil {
		return EmbedResponse{}, err
	}

	var parsed struct {
		Embeddings []struct {
			Values []float32 `json:"values"`
		} `json:"embeddings"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return EmbedResponse{}, err
	}
	vecs := make([][]float32, len(parsed.Embeddings))
	for i, emb := range parsed.Embeddings {
		vecs[i] = emb.Values
	}
	return EmbedResponse{
		Vectors:     vecs,
		InputTokens: estTokens,
		Provider:    "gemini",
		ModelName:   modelID,
	}, nil
}

func geminiMinimalThinkingBudget(modelID string) (int, bool) {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	lower = strings.TrimPrefix(lower, "models/")
	if !strings.HasPrefix(lower, "gemini-2.5") && !strings.HasPrefix(lower, "gemini-3") {
		return 0, false
	}
	if strings.Contains(lower, "pro") {
		return 128, true
	}
	return 0, true
}

func parseGeminiSSE(ctx context.Context, r io.Reader, sentParams map[CompatParam]bool, hasDoc bool, model store.Model, out chan<- StreamChunk) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var usage TokenUsage
	var stopReason string
	var pendingCalls []*ToolCall
	emittedAny := false
	callSeq := 0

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

	flushPendingCalls := func(reason string) bool {
		if len(pendingCalls) == 0 {
			return true
		}
		upperReason := strings.ToUpper(strings.TrimSpace(reason))
		if upperReason == "MAX_TOKENS" || upperReason == "MALFORMED_FUNCTION_CALL" {
			last := pendingCalls[len(pendingCalls)-1]
			send(StreamChunk{Err: &CutoffToolCallError{
				CallID:     last.ID,
				ToolName:   last.Name,
				StopReason: upperReason,
				RawArgs:    string(last.Arguments),
			}})
			pendingCalls = nil
			return false
		}
		for _, tc := range pendingCalls {
			if !send(StreamChunk{ToolCall: tc}) {
				return false
			}
		}
		pendingCalls = nil
		return true
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := strings.TrimSpace(scanner.Text())
		data := ""
		if strings.HasPrefix(line, "data:") {
			data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		} else if !emittedAny && strings.HasPrefix(line, "{") {
			data = line
		} else {
			continue
		}
		if data == "" || data == "[DONE]" {
			continue
		}
		var resp struct {
			Error *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
				Status  string `json:"status"`
			} `json:"error"`
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text         string `json:"text"`
						FunctionCall *struct {
							Name string          `json:"name"`
							Args json.RawMessage `json:"args"`
						} `json:"functionCall"`
					} `json:"parts"`
				} `json:"content"`
				FinishReason string `json:"finishReason"`
			} `json:"candidates"`
			UsageMetadata *struct {
				PromptTokenCount        int64 `json:"promptTokenCount"`
				CachedContentTokenCount int64 `json:"cachedContentTokenCount"`
				CandidatesTokenCount    int64 `json:"candidatesTokenCount"`
				ThoughtsTokenCount      int64 `json:"thoughtsTokenCount"`
			} `json:"usageMetadata"`
		}
		if err := json.Unmarshal([]byte(data), &resp); err != nil {
			continue
		}
		if resp.Error != nil && strings.TrimSpace(resp.Error.Message) != "" {
			msg := redactGeminiKeyInText(strings.TrimSpace(resp.Error.Message))
			safeData := redactGeminiKeyInText(data)
			if !emittedAny {
				if refused := DetectRefusedParams(200, safeData, sentParams); len(refused) > 0 {
					send(StreamChunk{Err: &ParamRefusedError{StatusCode: 200, Params: refused, Detail: msg}})
					return
				}
				if hasDoc && isNativePDFUnsupportedError(http.StatusOK, safeData) {
					send(StreamChunk{Err: newNativePDFUnsupportedError("gemini", model, http.StatusOK)})
					return
				}
				if resp.Error.Code == http.StatusTooManyRequests || IsRateLimitText(msg) {
					send(StreamChunk{Err: ParseRateLimitError("gemini", http.StatusTooManyRequests, nil, msg, time.Now().UTC())})
					return
				}
			}
			send(StreamChunk{Err: fmt.Errorf("gemini stream error: %s", msg)})
			return
		}
		if resp.UsageMetadata != nil {
			usage = NormalizeGeminiUsage(
				resp.UsageMetadata.PromptTokenCount,
				resp.UsageMetadata.CachedContentTokenCount,
				resp.UsageMetadata.CandidatesTokenCount,
				resp.UsageMetadata.ThoughtsTokenCount,
			)
		}
		for _, cand := range resp.Candidates {
			for _, part := range cand.Content.Parts {
				if part.Text != "" {
					if !send(StreamChunk{Delta: part.Text}) {
						return
					}
				}
				if part.FunctionCall != nil {
					callSeq++
					callID := fmt.Sprintf("gemini_call_%d", callSeq)
					rawArgs := part.FunctionCall.Args
					if len(rawArgs) == 0 {
						rawArgs = json.RawMessage("{}")
					}
					if period, sample, bad := detectGeminiArgsRunaway(rawArgs); bad {
						send(StreamChunk{Err: &RunawayToolArgsError{
							CallID:         callID,
							ToolName:       part.FunctionCall.Name,
							Period:         period,
							RepeatedSample: sample,
						}})
						return
					}
					pendingCalls = append(pendingCalls, &ToolCall{
						ID:        callID,
						Name:      part.FunctionCall.Name,
						Arguments: rawArgs,
					})
				}
			}
			if cand.FinishReason != "" {
				stopReason = cand.FinishReason
				if strings.EqualFold(stopReason, "MALFORMED_FUNCTION_CALL") && len(pendingCalls) == 0 {
					send(StreamChunk{Err: &CutoffToolCallError{
						StopReason: "MALFORMED_FUNCTION_CALL",
					}})
					return
				}
				if !flushPendingCalls(stopReason) {
					return
				}
			}
		}
	}

	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		send(StreamChunk{Err: err})
		return
	}
	if !flushPendingCalls(stopReason) {
		return
	}
	u := usage
	send(StreamChunk{Usage: &u, StopReason: stopReason, Done: true})
}

// detectGeminiArgsRunaway checks both the raw FunctionCall JSON bytes and any long decoded
// string fields inside it (since Gemini delivers complete JSON objects whose closing `"}`
// delimiters would otherwise break strict tail-periodic matching on raw JSON alone).
func detectGeminiArgsRunaway(rawArgs json.RawMessage) (int, string, bool) {
	if len(rawArgs) < runawayMinCoverBytes {
		return 0, "", false
	}
	guard := NewRunawayGuard()
	if guard.Write(string(rawArgs)) {
		return guard.DetectedPeriod(), guard.RepeatedSample(), true
	}
	var parsed any
	if err := json.Unmarshal(rawArgs, &parsed); err != nil {
		return 0, "", false
	}
	return scanJSONForRunawayStrings(parsed)
}

func scanJSONForRunawayStrings(v any) (int, string, bool) {
	switch x := v.(type) {
	case string:
		if len(x) >= runawayMinCoverBytes {
			g := NewRunawayGuard()
			if g.Write(x) {
				return g.DetectedPeriod(), g.RepeatedSample(), true
			}
		}
	case map[string]any:
		for _, val := range x {
			if p, s, ok := scanJSONForRunawayStrings(val); ok {
				return p, s, true
			}
		}
	case []any:
		for _, item := range x {
			if p, s, ok := scanJSONForRunawayStrings(item); ok {
				return p, s, true
			}
		}
	}
	return 0, "", false
}
