package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

// Router dispatches LLM streaming and embedding calls to the configured provider adapter
// and optionally records immutable 4-dimensional token usage snapshots into usage_ledger.
type Router struct {
	providers map[protocol.ModelProvider]Provider
	embedder  Embedder
	store     store.Store
	usageSvc  *usage.Service
}

func NewRouter(st store.Store, usageSvc *usage.Service, httpClient *http.Client) *Router {
	return &Router{
		providers: map[protocol.ModelProvider]Provider{
			protocol.ProviderAnthropic:    NewAnthropicProvider(httpClient),
			protocol.ProviderOpenAICompat: NewOpenAICompatProvider(httpClient),
			protocol.ProviderGemini:       NewGeminiProvider(httpClient),
		},
		embedder: NewOpenAIEmbedder(httpClient),
		store:    st,
		usageSvc: usageSvc,
	}
}

func (r *Router) RegisterProvider(kind protocol.ModelProvider, p Provider) {
	if r.providers == nil {
		r.providers = make(map[protocol.ModelProvider]Provider)
	}
	r.providers[kind] = p
}

func (r *Router) SetEmbedder(e Embedder) {
	r.embedder = e
}

func (r *Router) Stream(ctx context.Context, req StreamRequest) (<-chan StreamChunk, error) {
	p, ok := r.providers[req.Model.Provider]
	if !ok {
		return nil, fmt.Errorf("unsupported LLM provider %q", req.Model.Provider)
	}
	return p.Stream(ctx, req)
}

func (r *Router) Embed(ctx context.Context, req EmbedRequest) (EmbedResponse, error) {
	if r.embedder == nil {
		return EmbedResponse{}, fmt.Errorf("embedder not configured")
	}
	return r.embedder.Embed(ctx, req)
}

// EmbedAndBill loads the active embedding_model from system_settings, computes embeddings,
// and records memory_embedding usage into usage_ledger.
func (r *Router) EmbedAndBill(ctx context.Context, userID string, botID *string, jobID *string, texts []string) ([][]float32, error) {
	if len(texts) == 0 || r.embedder == nil {
		return nil, nil
	}
	var cfg protocol.EmbeddingModelConfig
	if r.store != nil {
		if rec, ok, err := r.store.GetSetting(ctx, "embedding_model"); err == nil && ok {
			_ = json.Unmarshal(rec.ValueJSON, &cfg)
		}
	}
	resp, err := r.embedder.Embed(ctx, EmbedRequest{Texts: texts, Config: cfg})
	if err != nil {
		return nil, err
	}
	if r.usageSvc != nil && resp.InputTokens > 0 && userID != "" {
		provider := resp.Provider
		if provider == "" {
			provider = string(cfg.Provider)
		}
		modelName := resp.ModelName
		if modelName == "" {
			modelName = cfg.ProviderModelID
		}
		_, _ = r.usageSvc.RecordUsage(ctx, usage.RecordInput{
			UserID:      userID,
			BotID:       botID,
			JobID:       jobID,
			CallType:    protocol.CallTypeMemoryEmbedding,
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
