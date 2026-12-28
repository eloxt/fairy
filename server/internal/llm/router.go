package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

// Router dispatches LLM streaming and embedding calls to the configured provider adapter
// and optionally records immutable 4-dimensional token usage snapshots into usage_ledger.
type Router struct {
	providers       map[protocol.ModelProvider]Provider
	customProviders map[protocol.ModelProvider]bool
	openaiResponses Provider
	openaiEmbedder  Embedder
	geminiEmbedder  Embedder
	customEmbedder  Embedder
	secretKey       string
	store           store.Store
	usageSvc        *usage.Service
	cacheCompat     *ProviderCompatStore
}

func NewRouter(st store.Store, usageSvc *usage.Service, httpClient *http.Client) *Router {
	return &Router{
		providers: map[protocol.ModelProvider]Provider{
			protocol.ProviderAnthropic:    NewAnthropicProvider(httpClient),
			protocol.ProviderOpenAICompat: NewOpenAICompatProvider(httpClient),
			protocol.ProviderGemini:       NewGeminiProvider(httpClient),
		},
		customProviders: make(map[protocol.ModelProvider]bool),
		openaiResponses: NewOpenAIResponsesProvider(httpClient),
		openaiEmbedder:  NewOpenAIEmbedder(httpClient),
		geminiEmbedder:  NewGeminiEmbedder(httpClient),
		store:           st,
		usageSvc:        usageSvc,
		cacheCompat:     NewProviderCompatStore(nil),
	}
}

func (r *Router) SetSecretKey(secretKey string) {
	r.secretKey = secretKey
}

func (r *Router) SetStateCache(cache realtime.StateCache) {
	r.cacheCompat = NewProviderCompatStore(cache)
}

func (r *Router) CompatStore() *ProviderCompatStore {
	if r == nil {
		return nil
	}
	return r.cacheCompat
}

func (r *Router) InvalidateCacheCompat(ctx context.Context, model store.Model) {
	if r != nil && r.cacheCompat != nil {
		r.cacheCompat.Invalidate(ctx, model)
	}
}

func (r *Router) RegisterProvider(kind protocol.ModelProvider, p Provider) {
	if r.providers == nil {
		r.providers = make(map[protocol.ModelProvider]Provider)
	}
	if r.customProviders == nil {
		r.customProviders = make(map[protocol.ModelProvider]bool)
	}
	r.providers[kind] = p
	r.customProviders[kind] = true
}

func (r *Router) RegisterOpenAIResponsesProvider(p Provider) {
	r.openaiResponses = p
}

func (r *Router) SetEmbedder(e Embedder) {
	r.customEmbedder = e
}

func (r *Router) Stream(ctx context.Context, req StreamRequest) (<-chan StreamChunk, error) {
	if _, ok := r.providers[req.Model.Provider]; !ok {
		return nil, fmt.Errorf("unsupported LLM provider %q", req.Model.Provider)
	}
	if strings.HasPrefix(strings.TrimSpace(req.Model.APIKeyRef), "enc:v1:") {
		plainKey, err := config.DecryptSecret(r.secretKey, strings.TrimSpace(req.Model.APIKeyRef))
		if err != nil {
			return nil, fmt.Errorf("decrypt model api key: %w", err)
		}
		req.Model.APIKeyRef = plainKey
	}

	curReq := req
	refused := make(map[CompatParam]bool)
	for p, v := range req.RefusedParams {
		if v && IsAllowedCompatParam(p) {
			refused[p] = true
		}
	}
	if r.cacheCompat != nil {
		for p, v := range r.cacheCompat.GetRefused(ctx, curReq.Model) {
			if v && IsAllowedCompatParam(p) {
				refused[p] = true
			}
		}
	}
	if refused[ParamCacheControl] {
		curReq.DisableCacheControl = true
	}
	curReq.RefusedParams = refused

	normBaseURL := NormalizeCompatBaseURL(curReq.Model.Provider, curReq.Model.BaseURL)
	responsesFallback := false
	paramRetries := 0
	imageRetried := false

	selectProvider := func() Provider {
		if curReq.Model.Provider == protocol.ProviderOpenAICompat &&
			!r.customProviders[protocol.ProviderOpenAICompat] &&
			r.openaiResponses != nil &&
			!responsesFallback &&
			shouldUseOpenAIResponses(curReq.Model, curReq.RefusedParams) {
			return r.openaiResponses
		}
		return r.providers[curReq.Model.Provider]
	}

	tryDowngrade := func(err error) bool {
		if err == nil {
			return false
		}

		var respErr *ResponsesUnsupportedError
		if errors.As(err, &respErr) && !responsesFallback && curReq.Model.Provider == protocol.ProviderOpenAICompat {
			responsesFallback = true
			curReq.RefusedParams[ParamResponsesUnsupported] = true
			if r.cacheCompat != nil {
				r.cacheCompat.MarkRefused(ctx, curReq.Model, ParamResponsesUnsupported)
			}
			slog.Warn("llm_param_refused_downgraded",
				"base_url", normBaseURL,
				"model", curReq.Model.ProviderModelID,
				"param", string(ParamResponsesUnsupported),
				"http_status", respErr.StatusCode,
			)
			return true
		}

		var paramErr *ParamRefusedError
		if errors.As(err, &paramErr) && paramRetries < maxParamRefusedRetries {
			var newlyRefused []CompatParam
			for _, p := range paramErr.Params {
				if IsAllowedCompatParam(p) && !curReq.RefusedParams[p] {
					newlyRefused = append(newlyRefused, p)
				}
			}
			if len(newlyRefused) > 0 {
				paramRetries++
				if r.cacheCompat != nil {
					r.cacheCompat.MarkRefused(ctx, curReq.Model, newlyRefused...)
				}
				for _, p := range newlyRefused {
					curReq.RefusedParams[p] = true
					if p == ParamCacheControl {
						curReq.DisableCacheControl = true
					}
					slog.Warn("llm_param_refused_downgraded",
						"base_url", normBaseURL,
						"model", curReq.Model.ProviderModelID,
						"param", string(p),
						"http_status", paramErr.StatusCode,
					)
				}
				return true
			}
		}

		// Legacy ErrCacheControlUnsupported compatibility (including mock providers in tests).
		if paramRetries < maxParamRefusedRetries && !curReq.DisableCacheControl && curReq.effectiveSupportsCaching() && errors.Is(err, ErrCacheControlUnsupported) {
			paramRetries++
			curReq.DisableCacheControl = true
			curReq.RefusedParams[ParamCacheControl] = true
			if r.cacheCompat != nil {
				r.cacheCompat.MarkRefused(ctx, curReq.Model, ParamCacheControl)
			}
			slog.Warn("llm_param_refused_downgraded",
				"base_url", normBaseURL,
				"model", curReq.Model.ProviderModelID,
				"param", string(ParamCacheControl),
			)
			return true
		}

		if !imageRetried && HasImageInput(curReq.Messages) && IsImageInputRejectionError(err) {
			imageRetried = true
			slog.Warn("llm upstream rejected image input; retrying single request without images",
				"provider", curReq.Model.Provider,
				"model", curReq.Model.ProviderModelID,
			)
			curReq.Messages = StripImagesFromMessages(curReq.Messages)
			return true
		}
		return false
	}

	var (
		ch  <-chan StreamChunk
		err error
	)
	for {
		ch, err = selectProvider().Stream(ctx, curReq)
		if err == nil {
			break
		}
		if !tryDowngrade(err) {
			return nil, err
		}
	}

	// Probe the very first SSE chunk before emitting any Delta or ToolCall so HTTP 200 relays
	// returning an immediate param-refusal, responses-mismatch, or image-rejection error
	// transparently downgrade and retry without leaking partial errors to callers.
	out := make(chan StreamChunk, 32)
	go func() {
		defer close(out)
		curCh := ch
		for {
			first, ok := <-curCh
			if !ok {
				return
			}
			if first.Err != nil && tryDowngrade(first.Err) {
				drainCh := curCh
				go func() {
					for range drainCh {
					}
				}()
				var retryErr error
				for {
					curCh, retryErr = selectProvider().Stream(ctx, curReq)
					if retryErr == nil {
						break
					}
					if !tryDowngrade(retryErr) {
						select {
						case out <- StreamChunk{Err: retryErr}:
						case <-ctx.Done():
						}
						return
					}
				}
				continue
			}
			select {
			case out <- first:
			case <-ctx.Done():
				return
			}
			for c := range curCh {
				select {
				case out <- c:
				case <-ctx.Done():
					return
				}
			}
			return
		}
	}()
	return out, nil
}

func shouldUseOpenAIResponses(model store.Model, refused map[CompatParam]bool) bool {
	apiFmt := protocol.NormalizeModelAPIFormat(model.APIFormat)
	if apiFmt == protocol.ModelAPIFormatOpenAIChat {
		return false
	}
	if refused != nil && refused[ParamResponsesUnsupported] {
		return false
	}
	if apiFmt == protocol.ModelAPIFormatOpenAIResponses {
		return true
	}
	// api_format == "auto": prefer /responses for official OpenAI endpoints or native Responses model families.
	return isOfficialOpenAIBaseURL(model.BaseURL) || isResponsesNativeModelFamily(model.ProviderModelID)
}

func isOfficialOpenAIBaseURL(baseURL *string) bool {
	if baseURL == nil || strings.TrimSpace(*baseURL) == "" {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(*baseURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "api.openai.com" || strings.HasSuffix(host, ".openai.com")
}

func isResponsesNativeModelFamily(modelID string) bool {
	bare := bareModelName(modelID)
	if bare == "" {
		return false
	}
	for _, prefix := range []string{"gpt-5", "gpt-4.1"} {
		if strings.HasPrefix(bare, prefix) {
			return true
		}
	}
	for _, prefix := range []string{"o3", "o4"} {
		if bare == prefix || strings.HasPrefix(bare, prefix+"-") {
			return true
		}
	}
	return false
}

func (r *Router) Embed(ctx context.Context, req EmbedRequest) (EmbedResponse, error) {
	if r.customEmbedder != nil {
		return r.customEmbedder.Embed(ctx, req)
	}
	switch req.Config.Provider {
	case protocol.ProviderGemini:
		if r.geminiEmbedder == nil {
			return EmbedResponse{}, fmt.Errorf("gemini embedder not configured")
		}
		return r.geminiEmbedder.Embed(ctx, req)
	default:
		if r.openaiEmbedder == nil {
			return EmbedResponse{}, fmt.Errorf("openai embedder not configured")
		}
		return r.openaiEmbedder.Embed(ctx, req)
	}
}

// EmbedAndBill loads the active embedding_config (or legacy embedding_model) from system_settings,
// computes embeddings, and records memory_embedding usage into usage_ledger with model_id=NULL.
func (r *Router) EmbedAndBill(ctx context.Context, userID string, botID *string, jobID *string, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	var (
		cfg         protocol.EmbeddingModelConfig
		displayName string
		configured  bool
	)
	if r.store != nil {
		if rec, ok, err := r.store.GetSetting(ctx, "embedding_config"); err == nil && ok {
			var stored config.StoredEmbeddingConfig
			if json.Unmarshal(rec.ValueJSON, &stored) == nil {
				if !stored.Enabled || strings.TrimSpace(stored.ProviderModelID) == "" {
					return nil, nil
				}
				plainKey, decErr := config.DecryptSecret(r.secretKey, stored.APIKeyCiphertext)
				if decErr != nil {
					return nil, fmt.Errorf("decrypt embedding api key: %w", decErr)
				}
				cfg = protocol.EmbeddingModelConfig{
					Provider:         protocol.ModelProvider(strings.TrimSpace(stored.Provider)),
					ProviderModelID:  strings.TrimSpace(stored.ProviderModelID),
					BaseURL:          strings.TrimSpace(stored.BaseURL),
					APIKeyRef:        plainKey,
					Dimensions:       stored.Dimensions,
					PriceInputMicros: stored.PriceInputMicros,
				}
				displayName = strings.TrimSpace(stored.DisplayName)
				configured = true
			}
		} else if rec, ok, err := r.store.GetSetting(ctx, "embedding_model"); err == nil && ok {
			if json.Unmarshal(rec.ValueJSON, &cfg) == nil && strings.TrimSpace(cfg.ProviderModelID) != "" {
				configured = true
			}
		}
	}

	// Never send outbound embedding HTTP requests with an unconfigured zero-value config.
	if r.customEmbedder == nil && !configured {
		return nil, nil
	}

	resp, err := r.Embed(ctx, EmbedRequest{Texts: texts, Config: cfg})
	if err != nil {
		return nil, err
	}
	if r.usageSvc != nil && resp.InputTokens > 0 && userID != "" {
		provider := string(cfg.Provider)
		if provider == "" {
			provider = resp.Provider
		}
		modelName := displayName
		if modelName == "" {
			modelName = cfg.ProviderModelID
		}
		if modelName == "" {
			modelName = resp.ModelName
		}
		_, _ = r.usageSvc.RecordUsage(ctx, usage.RecordInput{
			UserID:      userID,
			BotID:       botID,
			JobID:       jobID,
			CallType:    protocol.CallTypeMemoryEmbedding,
			ModelID:     nil,
			Provider:    provider,
			ModelName:   modelName,
			InputTokens: resp.InputTokens,
			PriceSnapshot: &usage.PriceSnapshot{
				InputMicros: cfg.PriceInputMicros,
			},
		})
	}
	return resp.Vectors, nil
}
