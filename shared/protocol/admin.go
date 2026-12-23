package protocol

import "time"

type ModelProvider string

const (
	ProviderAnthropic    ModelProvider = "anthropic"
	ProviderOpenAICompat ModelProvider = "openai_compat"
	ProviderGemini       ModelProvider = "gemini"
	ProviderEmbedding    ModelProvider = "embedding"
)

func (p ModelProvider) IsValid() bool {
	switch p {
	case ProviderAnthropic, ProviderOpenAICompat, ProviderGemini, ProviderEmbedding:
		return true
	default:
		return false
	}
}

// IsChatProvider returns true only for conversational LLM providers permitted in the models table.
func (p ModelProvider) IsChatProvider() bool {
	switch p {
	case ProviderAnthropic, ProviderOpenAICompat, ProviderGemini:
		return true
	default:
		return false
	}
}

// IsEmbeddingProvider returns true for providers supported by the global embedding configuration.
func (p ModelProvider) IsEmbeddingProvider() bool {
	switch p {
	case ProviderOpenAICompat, ProviderGemini:
		return true
	default:
		return false
	}
}

// ModelDTO is the client-safe model descriptor (never exposes API keys or secret refs).
type ModelDTO struct {
	ID                    string        `json:"id"`
	Provider              ModelProvider `json:"provider"`
	ProviderModelID       string        `json:"provider_model_id"`
	DisplayName           string        `json:"display_name"`
	SupportsTools         bool          `json:"supports_tools"`
	SupportsCaching       bool          `json:"supports_caching"`
	ContextWindow         int           `json:"context_window"`
	MaxOutputTokens       int           `json:"max_output_tokens"`
	PriceInputMicros      int64         `json:"price_input_micros"`
	PriceCacheWriteMicros int64         `json:"price_cache_write_micros"`
	PriceCacheReadMicros  int64         `json:"price_cache_read_micros"`
	PriceOutputMicros     int64         `json:"price_output_micros"`
	IsDefault             bool          `json:"is_default"`
	IsEnabled             bool          `json:"is_enabled"`
	SortOrder             int           `json:"sort_order"`
	CreatedAt             time.Time     `json:"created_at"`
	UpdatedAt             time.Time     `json:"updated_at"`
}

// AdminModelDTO extends ModelDTO with admin-only provider endpoint & key reference fields.
type AdminModelDTO struct {
	ModelDTO
	BaseURL   *string `json:"base_url,omitempty"`
	APIKeyRef string  `json:"api_key_ref"`
}

type CreateModelRequest struct {
	Provider              ModelProvider `json:"provider"`
	ProviderModelID       string        `json:"provider_model_id"`
	BaseURL               *string       `json:"base_url,omitempty"`
	APIKeyRef             string        `json:"api_key_ref"`
	DisplayName           string        `json:"display_name"`
	SupportsTools         bool          `json:"supports_tools"`
	SupportsCaching       bool          `json:"supports_caching"`
	ContextWindow         int           `json:"context_window"`
	MaxOutputTokens       int           `json:"max_output_tokens"`
	PriceInputMicros      int64         `json:"price_input_micros"`
	PriceCacheWriteMicros int64         `json:"price_cache_write_micros"`
	PriceCacheReadMicros  int64         `json:"price_cache_read_micros"`
	PriceOutputMicros     int64         `json:"price_output_micros"`
	IsDefault             bool          `json:"is_default"`
	IsEnabled             bool          `json:"is_enabled"`
	SortOrder             int           `json:"sort_order"`
}

type UpdateModelRequest struct {
	Provider              *ModelProvider `json:"provider,omitempty"`
	ProviderModelID       *string        `json:"provider_model_id,omitempty"`
	BaseURL               *string        `json:"base_url,omitempty"`
	APIKeyRef             *string        `json:"api_key_ref,omitempty"`
	DisplayName           *string        `json:"display_name,omitempty"`
	SupportsTools         *bool          `json:"supports_tools,omitempty"`
	SupportsCaching       *bool          `json:"supports_caching,omitempty"`
	ContextWindow         *int           `json:"context_window,omitempty"`
	MaxOutputTokens       *int           `json:"max_output_tokens,omitempty"`
	PriceInputMicros      *int64         `json:"price_input_micros,omitempty"`
	PriceCacheWriteMicros *int64         `json:"price_cache_write_micros,omitempty"`
	PriceCacheReadMicros  *int64         `json:"price_cache_read_micros,omitempty"`
	PriceOutputMicros     *int64         `json:"price_output_micros,omitempty"`
	IsDefault             *bool          `json:"is_default,omitempty"`
	IsEnabled             *bool          `json:"is_enabled,omitempty"`
	SortOrder             *int           `json:"sort_order,omitempty"`
}

type ListModelsResponse struct {
	Models []ModelDTO `json:"models"`
}

type AdminListModelsResponse struct {
	Models []AdminModelDTO `json:"models"`
}

type AdminListUsersResponse struct {
	Users []UserDTO `json:"users"`
}

type AdminApproveUserResponse struct {
	User       UserDTO `json:"user"`
	DefaultBot *BotDTO `json:"default_bot,omitempty"`
}

type AdminGenerateResetCodeResponse struct {
	UserID    string    `json:"user_id"`
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

type EmbeddingModelConfig struct {
	Provider         ModelProvider `json:"provider,omitempty"`
	ProviderModelID  string        `json:"provider_model_id,omitempty"`
	BaseURL          string        `json:"base_url,omitempty"`
	APIKeyRef        string        `json:"api_key_ref,omitempty"`
	Dimensions       int           `json:"dimensions,omitempty"`
	PriceInputMicros int64         `json:"price_input_micros,omitempty"`
}

type MemoryBudgetConfig struct {
	HotMaxTokens    int     `json:"hot_max_tokens"`
	HotMaxCount     int     `json:"hot_max_count"`
	SoftBufferRatio float64 `json:"soft_buffer_ratio"`
}

type EmbeddingConfigDTO struct {
	Provider         ModelProvider `json:"provider"`
	BaseURL          string        `json:"base_url"`
	ProviderModelID  string        `json:"provider_model_id"`
	DisplayName      string        `json:"display_name"`
	APIKeyMasked     string        `json:"api_key_masked"`
	HasAPIKey        bool          `json:"has_api_key"`
	Dimensions       int           `json:"dimensions"`
	PriceInputMicros int64         `json:"price_input_micros"`
	Enabled          bool          `json:"enabled"`
}

type UpdateEmbeddingConfigRequest struct {
	Provider         ModelProvider `json:"provider"`
	BaseURL          string        `json:"base_url"`
	ProviderModelID  string        `json:"provider_model_id"`
	DisplayName      string        `json:"display_name"`
	APIKey           string        `json:"api_key,omitempty"`
	Dimensions       int           `json:"dimensions"`
	PriceInputMicros int64         `json:"price_input_micros"`
	Enabled          bool          `json:"enabled"`
}

type SystemSettingsDTO struct {
	USDToCNYRate          float64               `json:"usd_to_cny_rate"`
	ExtractModelID        *string               `json:"extract_model_id,omitempty"`
	ContextCompactModelID *string               `json:"context_compact_model_id,omitempty"`
	EmbeddingModel        *EmbeddingModelConfig `json:"embedding_model,omitempty"`
	MemoryBudget          MemoryBudgetConfig    `json:"memory_budget"`
	UpdatedAt             *time.Time            `json:"updated_at,omitempty"`
}

type UpdateSystemSettingsRequest struct {
	USDToCNYRate          *float64              `json:"usd_to_cny_rate,omitempty"`
	ExtractModelID        *string               `json:"extract_model_id,omitempty"`
	ContextCompactModelID *string               `json:"context_compact_model_id,omitempty"`
	EmbeddingModel        *EmbeddingModelConfig `json:"embedding_model,omitempty"`
	MemoryBudget          *MemoryBudgetConfig   `json:"memory_budget,omitempty"`
}
