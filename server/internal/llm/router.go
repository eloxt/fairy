package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
	providers      map[protocol.ModelProvider]Provider
	openaiEmbedder Embedder
	geminiEmbedder Embedder
	customEmbedder Embedder
	secretKey      string
	store          store.Store
	usageSvc       *usage.Service
	cacheCompat    *CacheCompatStore
}

func NewRouter(st store.Store, usageSvc *usage.Service, httpClient *http.Client) *Router {
	return &Router{
		providers: map[protocol.ModelProvider]Provider{
			protocol.ProviderAnthropic:    NewAnthropicProvider(httpClient),
			protocol.ProviderOpenAICompat: NewOpenAICompatProvider(httpClient),
			protocol.ProviderGemini:       NewGeminiProvider(httpClient),
		},
		openaiEmbedder: NewOpenAIEmbedder(httpClient),
		geminiEmbedder: NewGeminiEmbedder(httpClient),
		store:          st,
		usageSvc:       usageSvc,
		cacheCompat:    NewCacheCompatStore(nil),
	}
}

func (r *Router) SetSecretKey(secretKey string) {
	r.secretKey = secretKey
}

func (r *Router) SetStateCache(cache realtime.StateCache) {
	r.cacheCompat = NewCacheCompatStore(cache)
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
	r.providers[kind] = p
}

func (r *Router) SetEmbedder(e Embedder) {
	r.customEmbedder = e
}

func (r *Router) Stream(ctx context.Context, req StreamRequest) (<-chan StreamChunk, error) {
	p, ok := r.providers[req.Model.Provider]
	if !ok {
		return nil, fmt.Errorf("unsupported LLM provider %q", req.Model.Provider)
	}
	if strings.HasPrefix(strings.TrimSpace(req.Model.APIKeyRef), "enc:v1:") {
		plainKey, err := config.DecryptSecret(r.secretKey, strings.TrimSpace(req.Model.APIKeyRef))
		if err != nil {
			return nil, fmt.Errorf("decrypt model api key: %w", err)
		}
		req.Model.APIKeyRef = plainKey
	}

	if r.cacheCompat != nil && !req.DisableCacheControl && req.Model.SupportsCaching {
		if r.cacheCompat.IsDowngraded(ctx, req.Model) {
			req.DisableCacheControl = true
		}
	}

	hasImages := HasImageInput(req.Messages)
	ch, err := p.Stream(ctx, req)
	if err != nil {
		if !req.DisableCacheControl && req.Model.SupportsCaching && errors.Is(err, ErrCacheControlUnsupported) {
			if r.cacheCompat != nil {
				r.cacheCompat.MarkDowngraded(ctx, req.Model)
			}
			retryReq := req
			retryReq.DisableCacheControl = true
			return p.Stream(ctx, retryReq)
		}
		if hasImages && IsImageInputRejectionError(err) {
			slog.Warn("llm upstream rejected image input; retrying single request without images",
				"provider", req.Model.Provider,
				"model", req.Model.ProviderModelID,
			)
			retryReq := req
			retryReq.Messages = StripImagesFromMessages(req.Messages)
			return p.Stream(ctx, retryReq)
		}
		return nil, err
	}

	needFirstChunkProbe := (!req.DisableCacheControl && req.Model.SupportsCaching) || hasImages
	if !needFirstChunkProbe {
		return ch, nil
	}

	// Probe the very first SSE event before emitting any delta so HTTP 200 relays returning an
	// immediate cache_control or image-rejection error transparently downgrade and retry once.
	out := make(chan StreamChunk, 32)
	go func() {
		defer close(out)
		first, ok := <-ch
		if !ok {
			return
		}
		if first.Err != nil {
			var retryReq *StreamRequest
			if !req.DisableCacheControl && req.Model.SupportsCaching && errors.Is(first.Err, ErrCacheControlUnsupported) {
				if r.cacheCompat != nil {
					r.cacheCompat.MarkDowngraded(ctx, req.Model)
				}
				cp := req
				cp.DisableCacheControl = true
				retryReq = &cp
			} else if hasImages && IsImageInputRejectionError(first.Err) {
				slog.Warn("llm stream rejected image input; retrying single request without images",
					"provider", req.Model.Provider,
					"model", req.Model.ProviderModelID,
				)
				cp := req
				cp.Messages = StripImagesFromMessages(req.Messages)
				retryReq = &cp
			}
			if retryReq != nil {
				go func() {
					for range ch {
					}
				}()
				retryCh, retryErr := p.Stream(ctx, *retryReq)
				if retryErr != nil {
					select {
					case out <- StreamChunk{Err: retryErr}:
					case <-ctx.Done():
					}
					return
				}
				for c := range retryCh {
					select {
					case out <- c:
					case <-ctx.Done():
						return
					}
				}
				return
			}
		}
		select {
		case out <- first:
		case <-ctx.Done():
			return
		}
		for c := range ch {
			select {
			case out <- c:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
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
