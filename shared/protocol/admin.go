package protocol

import (
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/prompttmpl"
)

type ModelProvider string

const (
	ProviderAnthropic    ModelProvider = "anthropic"
	ProviderOpenAICompat ModelProvider = "openai_compat"
	ProviderGemini       ModelProvider = "gemini"
	ProviderEmbedding    ModelProvider = "embedding"
)

type ModelAPIFormat string

const (
	ModelAPIFormatAuto            ModelAPIFormat = "auto"
	ModelAPIFormatOpenAIChat      ModelAPIFormat = "openai_chat"
	ModelAPIFormatOpenAIResponses ModelAPIFormat = "openai_responses"
)

func (f ModelAPIFormat) IsValid() bool {
	switch f {
	case ModelAPIFormatAuto, ModelAPIFormatOpenAIChat, ModelAPIFormatOpenAIResponses:
		return true
	default:
		return false
	}
}

// NormalizeModelAPIFormat trims/lowercases raw and maps empty string to "auto".
func NormalizeModelAPIFormat(raw string) ModelAPIFormat {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return ModelAPIFormatAuto
	}
	return ModelAPIFormat(v)
}

// BoolPtr returns a pointer to b for optional boolean protocol fields.
func BoolPtr(b bool) *bool {
	return &b
}

// InferDefaultSupportsCaching returns true for known prompt-cache-capable chat model families
// (Claude 3.5+/4, Gemini 2.0/2.5/3, GPT-4o/4.1/5, o3/o4, DeepSeek), stripping common gateway prefixes
// and optional colon tags (e.g. ":free", ":thinking"). An empty provider acts as a wildcard across
// all supported chat model families; non-chat providers (e.g. embedding) always return false.
func InferDefaultSupportsCaching(provider ModelProvider, providerModelID string) bool {
	if provider != "" && !provider.IsChatProvider() {
		return false
	}
	id := strings.ToLower(strings.TrimSpace(providerModelID))
	id = strings.TrimPrefix(id, "models/")
	if idx := strings.LastIndex(id, "/"); idx >= 0 {
		id = id[idx+1:]
	}
	if idx := strings.IndexByte(id, ':'); idx > 0 {
		id = id[:idx]
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	isClaude := strings.HasPrefix(id, "claude-4")
	if !isClaude {
		for _, tok := range []string{
			"claude-3-5", "claude-3.5",
			"claude-3-7", "claude-3.7",
			"claude-sonnet-4", "claude-opus-4", "claude-haiku-4",
		} {
			if strings.Contains(id, tok) {
				isClaude = true
				break
			}
		}
	}
	isGemini := strings.HasPrefix(id, "gemini-2.0") ||
		strings.HasPrefix(id, "gemini-2.5") ||
		strings.HasPrefix(id, "gemini-3")
	isOpenAIOrDeepSeek := strings.HasPrefix(id, "gpt-4o") ||
		strings.HasPrefix(id, "gpt-4.1") ||
		strings.HasPrefix(id, "gpt-5") ||
		strings.HasPrefix(id, "deepseek-") ||
		id == "o3" || strings.HasPrefix(id, "o3-") || strings.HasPrefix(id, "o3.") ||
		id == "o4" || strings.HasPrefix(id, "o4-") || strings.HasPrefix(id, "o4.")

	switch provider {
	case ProviderAnthropic:
		return isClaude
	case ProviderGemini:
		return isGemini
	case ProviderOpenAICompat:
		return isOpenAIOrDeepSeek || isClaude || isGemini
	case "":
		return isClaude || isGemini || isOpenAIOrDeepSeek
	default:
		return false
	}
}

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
	APIFormat             string        `json:"api_format,omitempty"`
	DisplayName           string        `json:"display_name"`
	SupportsTools         bool          `json:"supports_tools"`
	SupportsCaching       bool          `json:"supports_caching"`
	SupportsVision        bool          `json:"supports_vision"`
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

// AdminModelDTO extends ModelDTO with admin-only provider endpoint & masked key status fields.
// Plaintext API keys and raw ciphertexts are never returned to clients.
type AdminModelDTO struct {
	ModelDTO
	BaseURL      *string `json:"base_url,omitempty"`
	APIKeyRef    string  `json:"api_key_ref,omitempty"`
	APIKeyMasked string  `json:"api_key_masked"`
	HasAPIKey    bool    `json:"has_api_key"`
}

type CreateModelRequest struct {
	Provider              ModelProvider `json:"provider"`
	ProviderModelID       string        `json:"provider_model_id"`
	APIFormat             string        `json:"api_format,omitempty"`
	BaseURL               *string       `json:"base_url,omitempty"`
	APIKey                string        `json:"api_key,omitempty"`
	APIKeyRef             string        `json:"api_key_ref,omitempty"`
	DisplayName           string        `json:"display_name"`
	SupportsTools         bool          `json:"supports_tools"`
	SupportsCaching       *bool         `json:"supports_caching,omitempty"`
	SupportsVision        bool          `json:"supports_vision"`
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
	APIFormat             *string        `json:"api_format,omitempty"`
	BaseURL               *string        `json:"base_url,omitempty"`
	APIKey                *string        `json:"api_key,omitempty"`
	APIKeyRef             *string        `json:"api_key_ref,omitempty"`
	DisplayName           *string        `json:"display_name,omitempty"`
	SupportsTools         *bool          `json:"supports_tools,omitempty"`
	SupportsCaching       *bool          `json:"supports_caching,omitempty"`
	SupportsVision        *bool          `json:"supports_vision,omitempty"`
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

type ActivateModelResponse struct {
	Model  AdminModelDTO   `json:"model"`
	Models []AdminModelDTO `json:"models"`
}

type DiscoverModelsRequest struct {
	Provider        ModelProvider `json:"provider"`
	BaseURL         string        `json:"base_url,omitempty"`
	APIKey          string        `json:"api_key,omitempty"`
	ExistingModelID string        `json:"existing_model_id,omitempty"`
}

type DiscoveredModelDTO struct {
	ID              string                   `json:"id"`
	DisplayName     string                   `json:"display_name,omitempty"`
	CatalogMetadata *ModelCatalogLookupMatch `json:"catalog_metadata,omitempty"`
}

type DiscoverModelsResponse struct {
	Provider ModelProvider        `json:"provider"`
	BaseURL  string               `json:"base_url"`
	Models   []DiscoveredModelDTO `json:"models"`
}

type LookupModelMetadataRequest struct {
	Provider ModelProvider `json:"provider"`
	ModelID  string        `json:"model_id"`
}

type ModelCatalogLookupMatch struct {
	CatalogProvider       string `json:"catalog_provider"`
	CatalogModelID        string `json:"catalog_model_id"`
	DisplayName           string `json:"display_name,omitempty"`
	ContextWindow         int    `json:"context_window"`
	MaxOutputTokens       int    `json:"max_output_tokens"`
	PriceInputMicros      int64  `json:"price_input_micros"`
	PriceCacheWriteMicros int64  `json:"price_cache_write_micros"`
	PriceCacheReadMicros  int64  `json:"price_cache_read_micros"`
	PriceOutputMicros     int64  `json:"price_output_micros"`
	SupportsTools         bool   `json:"supports_tools"`
	SupportsCaching       bool   `json:"supports_caching"`
	SupportsVision        bool   `json:"supports_vision"`
}

type LookupModelMetadataResponse struct {
	Found   bool                     `json:"found"`
	Source  string                   `json:"source"`
	Stale   bool                     `json:"stale,omitempty"`
	Message string                   `json:"message,omitempty"`
	Match   *ModelCatalogLookupMatch `json:"match,omitempty"`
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

type TestEmbeddingConfigRequest struct {
	Provider        ModelProvider `json:"provider"`
	BaseURL         string        `json:"base_url,omitempty"`
	ProviderModelID string        `json:"provider_model_id"`
	APIKey          string        `json:"api_key,omitempty"`
	Dimensions      int           `json:"dimensions,omitempty"`
}

type TestEmbeddingConfigResponse struct {
	OK         bool          `json:"ok"`
	Provider   ModelProvider `json:"provider"`
	ModelID    string        `json:"model_id"`
	Dimensions int           `json:"dimensions"`
	LatencyMs  int64         `json:"latency_ms"`
	Message    string        `json:"message,omitempty"`
}

type WebSearchProvider string

const (
	WebSearchProviderExa WebSearchProvider = "exa"
)

func (p WebSearchProvider) IsValid() bool {
	return p == WebSearchProviderExa
}

type ExaSearchType string

const (
	ExaSearchTypeAuto     ExaSearchType = "auto"
	ExaSearchTypeLite     ExaSearchType = "lite"
	ExaSearchTypeDeepLite ExaSearchType = "deep-lite"
	ExaSearchTypeDeep     ExaSearchType = "deep"
)

func (t ExaSearchType) IsValid() bool {
	switch t {
	case ExaSearchTypeAuto, ExaSearchTypeLite, ExaSearchTypeDeepLite, ExaSearchTypeDeep:
		return true
	default:
		return false
	}
}

type ExaContentMode string

const (
	ExaContentModeHighlights ExaContentMode = "highlights"
	ExaContentModeText       ExaContentMode = "text"
)

func (m ExaContentMode) IsValid() bool {
	switch m {
	case ExaContentModeHighlights, ExaContentModeText:
		return true
	default:
		return false
	}
}

type WebSearchConfigDTO struct {
	Enabled        bool              `json:"enabled"`
	Provider       WebSearchProvider `json:"provider"`
	BaseURL        string            `json:"base_url,omitempty"`
	HasAPIKey      bool              `json:"has_api_key"`
	APIKeyMasked   string            `json:"api_key_masked,omitempty"`
	SearchType     ExaSearchType     `json:"search_type"`
	ContentMode    ExaContentMode    `json:"content_mode"`
	NumResults     int               `json:"num_results"`
	MaxCharacters  int               `json:"max_characters"`
	MaxAgeHours    int               `json:"max_age_hours"`
	TimeoutSeconds int               `json:"timeout_seconds"`
	UpdatedAt      *time.Time        `json:"updated_at,omitempty"`
}

type UpdateWebSearchConfigRequest struct {
	Enabled        bool              `json:"enabled"`
	Provider       WebSearchProvider `json:"provider,omitempty"`
	BaseURL        string            `json:"base_url,omitempty"`
	APIKey         string            `json:"api_key,omitempty"`
	ClearAPIKey    bool              `json:"clear_api_key,omitempty"`
	SearchType     ExaSearchType     `json:"search_type,omitempty"`
	ContentMode    ExaContentMode    `json:"content_mode,omitempty"`
	NumResults     int               `json:"num_results,omitempty"`
	MaxCharacters  int               `json:"max_characters,omitempty"`
	MaxAgeHours    *int              `json:"max_age_hours,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
}

type TestWebSearchRequest struct {
	BaseURL        string         `json:"base_url,omitempty"`
	APIKey         string         `json:"api_key,omitempty"`
	SearchType     ExaSearchType  `json:"search_type,omitempty"`
	ContentMode    ExaContentMode `json:"content_mode,omitempty"`
	MaxCharacters  int            `json:"max_characters,omitempty"`
	MaxAgeHours    *int           `json:"max_age_hours,omitempty"`
	TimeoutSeconds int            `json:"timeout_seconds,omitempty"`
}

type TestWebSearchResponse struct {
	OK        bool   `json:"ok"`
	Provider  string `json:"provider"`
	LatencyMs int64  `json:"latency_ms"`
	Count     int    `json:"count"`
	Message   string `json:"message,omitempty"`
}

type OutboundSSRFMode string

const (
	OutboundSSRFModeStrict           OutboundSSRFMode = "strict"
	OutboundSSRFModeTransparentProxy OutboundSSRFMode = "transparent_proxy"
	OutboundSSRFModeBasic            OutboundSSRFMode = "basic"

	DefaultOutboundSSRFFakeIPCIDRs = "198.18.0.0/15, fc00::/18"
)

func (m OutboundSSRFMode) IsValid() bool {
	switch m {
	case OutboundSSRFModeStrict, OutboundSSRFModeTransparentProxy, OutboundSSRFModeBasic:
		return true
	default:
		return false
	}
}

type ToolOverflowStatsDTO struct {
	BlobCount       int64      `json:"blob_count"`
	TotalBytes      int64      `json:"total_bytes"`
	LastGCAt        *time.Time `json:"last_gc_at,omitempty"`
	LastGCDeleted   int64      `json:"last_gc_deleted"`
	LastGCFreedByte int64      `json:"last_gc_freed_bytes"`
}

// MemoryExtractHealthStatus represents the coarse runtime health of background memory extraction
// surfaced strictly in the Admin System settings page (never exposed to ordinary users).
type MemoryExtractHealthStatus string

const (
	MemoryExtractHealthOK       MemoryExtractHealthStatus = "ok"
	MemoryExtractHealthEmpty    MemoryExtractHealthStatus = "empty"
	MemoryExtractHealthDegraded MemoryExtractHealthStatus = "degraded"
)

func (s MemoryExtractHealthStatus) IsValid() bool {
	switch s {
	case MemoryExtractHealthOK, MemoryExtractHealthEmpty, MemoryExtractHealthDegraded:
		return true
	default:
		return false
	}
}

// MemoryExtractHealthDTO carries sanitized admin-only extraction health metadata.
// LastErrorSummary MUST contain only sanitized single-line Chinese admin reason (zero keys/stacks).
type MemoryExtractHealthDTO struct {
	Status              MemoryExtractHealthStatus `json:"status"`
	ConsecutiveFailures int                       `json:"consecutive_failures"`
	LastSuccessAt       *time.Time                `json:"last_success_at,omitempty"`
	LastFailureAt       *time.Time                `json:"last_failure_at,omitempty"`
	LastErrorSummary    string                    `json:"last_error_summary,omitempty"`
}

type AttachmentStorageDriver string

const (
	AttachmentStorageDriverLocal AttachmentStorageDriver = "local"
	AttachmentStorageDriverS3    AttachmentStorageDriver = "s3"
)

func (d AttachmentStorageDriver) IsValid() bool {
	switch d {
	case AttachmentStorageDriverLocal, AttachmentStorageDriverS3:
		return true
	default:
		return false
	}
}

type AttachmentStorageSource string

const (
	AttachmentStorageSourceAdmin      AttachmentStorageSource = "admin_setting"
	AttachmentStorageSourceEnvDefault AttachmentStorageSource = "env_default"
	AttachmentStorageSourceDefault    AttachmentStorageSource = "default"
)

// AttachmentStorageS3ConfigDTO is the admin-safe S3 view (never includes plaintext SecretAccessKey).
type AttachmentStorageS3ConfigDTO struct {
	Endpoint             string `json:"endpoint"`
	Region               string `json:"region"`
	Bucket               string `json:"bucket"`
	AccessKeyID          string `json:"access_key_id"`
	HasSecretKey         bool   `json:"has_secret_key"`
	SecretKeyMasked      string `json:"secret_key_masked,omitempty"`
	KeyPrefix            string `json:"key_prefix,omitempty"`
	PathStyle            bool   `json:"path_style"`
	AllowPrivateEndpoint bool   `json:"allow_private_endpoint"`
}

// AttachmentStorageConfigDTO is returned only by admin endpoints (ordinary users receive 403).
type AttachmentStorageConfigDTO struct {
	Driver    AttachmentStorageDriver       `json:"driver"`
	Source    AttachmentStorageSource       `json:"source"`
	S3        *AttachmentStorageS3ConfigDTO `json:"s3,omitempty"`
	UpdatedAt *time.Time                    `json:"updated_at,omitempty"`
}

type UpdateAttachmentStorageS3Request struct {
	Endpoint             string `json:"endpoint"`
	Region               string `json:"region"`
	Bucket               string `json:"bucket"`
	AccessKeyID          string `json:"access_key_id"`
	SecretAccessKey      string `json:"secret_access_key,omitempty"`
	KeyPrefix            string `json:"key_prefix,omitempty"`
	PathStyle            bool   `json:"path_style"`
	AllowPrivateEndpoint bool   `json:"allow_private_endpoint"`
}

type UpdateAttachmentStorageRequest struct {
	Driver AttachmentStorageDriver           `json:"driver"`
	S3     *UpdateAttachmentStorageS3Request `json:"s3,omitempty"`
}

type TestAttachmentStorageRequest struct {
	S3 *UpdateAttachmentStorageS3Request `json:"s3,omitempty"`
}

type TestAttachmentStorageResponse struct {
	OK        bool   `json:"ok"`
	Stage     string `json:"stage"`
	LatencyMs int64  `json:"latency_ms"`
	Message   string `json:"message"`
}

// V2.15: Dedicated Decision API protocol & admin configuration contracts.

type DecisionProtocol string

const (
	DecisionProtocolOpenAI    DecisionProtocol = "openai_decisions"
	DecisionProtocolSystemOne DecisionProtocol = "systemone"
	DecisionProtocolGemini    DecisionProtocol = "gemini_decisions"
)

func (p DecisionProtocol) IsValid() bool {
	switch p {
	case DecisionProtocolOpenAI, DecisionProtocolSystemOne, DecisionProtocolGemini:
		return true
	default:
		return false
	}
}

type DecisionConfigDTO struct {
	Enabled          bool             `json:"enabled"`
	Protocol         DecisionProtocol `json:"protocol"`
	BaseURL          string           `json:"base_url"`
	HasAPIKey        bool             `json:"has_api_key"`
	APIKeyMasked     string           `json:"api_key_masked"`
	ModelID          string           `json:"model_id"`
	DisplayName      string           `json:"display_name"`
	PriceInputMicros int64            `json:"price_input_micros"`
	AllowPrivateIP   bool             `json:"allow_private_ip"`
	UpdatedAt        *time.Time       `json:"updated_at,omitempty"`
}

type UpdateDecisionConfigRequest struct {
	Enabled          bool             `json:"enabled"`
	Protocol         DecisionProtocol `json:"protocol"`
	BaseURL          string           `json:"base_url"`
	APIKey           string           `json:"api_key,omitempty"`
	ModelID          string           `json:"model_id"`
	DisplayName      string           `json:"display_name,omitempty"`
	PriceInputMicros *int64           `json:"price_input_micros,omitempty"`
	AllowPrivateIP   bool             `json:"allow_private_ip"`
}

type TestDecisionConfigRequest struct {
	Protocol       DecisionProtocol `json:"protocol,omitempty"`
	BaseURL        string           `json:"base_url,omitempty"`
	APIKey         string           `json:"api_key,omitempty"`
	ModelID        string           `json:"model_id,omitempty"`
	AllowPrivateIP *bool            `json:"allow_private_ip,omitempty"`
}

type TestDecisionConfigResponse struct {
	OK          bool    `json:"ok"`
	Protocol    string  `json:"protocol"`
	ModelID     string  `json:"model_id"`
	LatencyMs   int64   `json:"latency_ms"`
	Probability float64 `json:"probability,omitempty"`
	Message     string  `json:"message"`
}

type SystemSettingsDTO struct {
	DefaultChatModelID      *string `json:"default_chat_model_id,omitempty"`
	// Deprecated (V2.15): decision_model_id is retired and replaced by dedicated decision_config.
	DecisionModelID         *string                     `json:"decision_model_id,omitempty"`
	ExtractModelID          *string                     `json:"extract_model_id,omitempty"`
	ContextCompactModelID   *string                     `json:"context_compact_model_id,omitempty"`
	EmbeddingModel          *EmbeddingModelConfig       `json:"embedding_model,omitempty"`
	MemoryBudget            MemoryBudgetConfig          `json:"memory_budget"`
	SchedulePolicy          SchedulePolicyConfig        `json:"schedule_policy"`
	WebSearch               *WebSearchConfigDTO         `json:"web_search,omitempty"`
	ToolOverflowStats       *ToolOverflowStatsDTO       `json:"tool_overflow_stats,omitempty"`
	MemoryExtractHealth     *MemoryExtractHealthDTO     `json:"memory_extract_health,omitempty"`
	AttachmentStorage       *AttachmentStorageConfigDTO `json:"attachment_storage,omitempty"`
	OutboundSSRFMode        OutboundSSRFMode            `json:"outbound_ssrf_mode"`
	OutboundSSRFFakeIPCIDRs string                      `json:"outbound_ssrf_fakeip_cidrs"`
	UpdatedAt               *time.Time                  `json:"updated_at,omitempty"`
}

type UpdateSystemSettingsRequest struct {
	// Deprecated (V2.15): kept for rolling-upgrade compatibility with httpx DisallowUnknownFields; silently ignored.
	DecisionModelID         *string               `json:"decision_model_id,omitempty"`
	ExtractModelID          *string               `json:"extract_model_id,omitempty"`
	ContextCompactModelID   *string               `json:"context_compact_model_id,omitempty"`
	EmbeddingModel          *EmbeddingModelConfig `json:"embedding_model,omitempty"`
	MemoryBudget            *MemoryBudgetConfig   `json:"memory_budget,omitempty"`
	SchedulePolicy          *SchedulePolicyConfig `json:"schedule_policy,omitempty"`
	OutboundSSRFMode        *OutboundSSRFMode     `json:"outbound_ssrf_mode,omitempty"`
	OutboundSSRFFakeIPCIDRs *string               `json:"outbound_ssrf_fakeip_cidrs,omitempty"`
}

// V2.11: Admin-editable global system prompt template contracts.

type AdminSystemPromptDTO struct {
	Template              string                       `json:"template"`
	DefaultTemplate       string                       `json:"default_template"`
	IsDefault             bool                         `json:"is_default"`
	Version               int64                        `json:"version"`
	ForceEffectiveVersion int64                        `json:"force_effective_version"`
	UpdatedBy             string                       `json:"updated_by,omitempty"`
	UpdatedByName         string                       `json:"updated_by_name,omitempty"`
	UpdatedAt             *time.Time                   `json:"updated_at,omitempty"`
	SHA256Prefix          string                       `json:"sha256_prefix"`
	Placeholders          []prompttmpl.PlaceholderSpec `json:"placeholders"`
	Validation            prompttmpl.ValidationResult  `json:"validation"`
}

type UpdateAdminSystemPromptRequest struct {
	Template         string `json:"template"`
	ApplyImmediately bool   `json:"apply_immediately"`
	ExpectedVersion  *int64 `json:"expected_version,omitempty"`
}

type ResetAdminSystemPromptRequest struct {
	ApplyImmediately bool `json:"apply_immediately"`
}

type PreviewAdminSystemPromptRequest struct {
	Template        string `json:"template"`
	BotName         string `json:"bot_name,omitempty"`
	Timezone        string `json:"timezone,omitempty"`
	EmptyProcedural bool   `json:"empty_procedural,omitempty"`
}

type PreviewAdminSystemPromptResponse struct {
	Rendered   string                      `json:"rendered"`
	RuneCount  int                         `json:"rune_count"`
	EstTokens  int                         `json:"est_tokens"`
	SampleVars prompttmpl.RenderVars       `json:"sample_vars"`
	Validation prompttmpl.ValidationResult `json:"validation"`
}
