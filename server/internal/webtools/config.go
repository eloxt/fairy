package webtools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	SettingKeyWebSearchConfig = "web_search_config"
	DefaultSearchTimeoutSec   = 12
	MinSearchTimeoutSec       = 3
	MaxSearchTimeoutSec       = 30
)

// StoredWebSearchConfig is persisted in system_settings['web_search_config'].
type StoredWebSearchConfig struct {
	Enabled        bool                       `json:"enabled"`
	Provider       protocol.WebSearchProvider `json:"provider"`
	BaseURL        string                     `json:"base_url"`
	APIKeyEnc      string                     `json:"api_key_enc"`
	TimeoutSeconds int                        `json:"timeout_seconds"`
}

func DefaultStoredWebSearchConfig() StoredWebSearchConfig {
	return StoredWebSearchConfig{
		Enabled:        false,
		Provider:       protocol.WebSearchProviderTavily,
		BaseURL:        "",
		APIKeyEnc:      "",
		TimeoutSeconds: DefaultSearchTimeoutSec,
	}
}

func clampTimeoutSeconds(sec int) int {
	if sec <= 0 {
		return DefaultSearchTimeoutSec
	}
	if sec < MinSearchTimeoutSec {
		return MinSearchTimeoutSec
	}
	if sec > MaxSearchTimeoutSec {
		return MaxSearchTimeoutSec
	}
	return sec
}

func normalizeProvider(p protocol.WebSearchProvider) protocol.WebSearchProvider {
	p = protocol.WebSearchProvider(strings.ToLower(strings.TrimSpace(string(p))))
	if p == "" {
		return protocol.WebSearchProviderTavily
	}
	return p
}

func validateBaseURL(raw string, allowEmpty bool) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		if allowEmpty {
			return "", nil
		}
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url must be a valid http:// or https:// URL")
	}
	if u.User != nil {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url must not contain embedded credentials")
	}
	return trimmed, nil
}

func loadStoredConfig(ctx context.Context, st store.Store) (StoredWebSearchConfig, *time.Time, error) {
	cfg := DefaultStoredWebSearchConfig()
	if st == nil {
		return cfg, nil, nil
	}
	rec, ok, err := st.GetSetting(ctx, SettingKeyWebSearchConfig)
	if err != nil {
		return cfg, nil, err
	}
	if !ok || len(rec.ValueJSON) == 0 {
		return cfg, nil, nil
	}
	if err := json.Unmarshal(rec.ValueJSON, &cfg); err != nil {
		return DefaultStoredWebSearchConfig(), nil, nil
	}
	cfg.Provider = normalizeProvider(cfg.Provider)
	cfg.TimeoutSeconds = clampTimeoutSeconds(cfg.TimeoutSeconds)
	ts := rec.UpdatedAt
	return cfg, &ts, nil
}

func (c StoredWebSearchConfig) decryptAPIKey(secretKey string) string {
	enc := strings.TrimSpace(c.APIKeyEnc)
	if enc == "" {
		return ""
	}
	if !strings.HasPrefix(enc, "enc:v1:") {
		return enc
	}
	if strings.TrimSpace(secretKey) == "" {
		return ""
	}
	plain, err := config.DecryptSecret(secretKey, enc)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(plain)
}

func (c StoredWebSearchConfig) isReady(secretKey string) bool {
	if !c.Enabled || !c.Provider.IsValid() {
		return false
	}
	if c.Provider == protocol.WebSearchProviderSearXNG {
		return strings.TrimSpace(c.BaseURL) != ""
	}
	return c.decryptAPIKey(secretKey) != ""
}

func (c StoredWebSearchConfig) toDTO(secretKey string, updatedAt *time.Time) protocol.WebSearchConfigDTO {
	dto := protocol.WebSearchConfigDTO{
		Enabled:        c.Enabled,
		Provider:       normalizeProvider(c.Provider),
		BaseURL:        strings.TrimSpace(c.BaseURL),
		TimeoutSeconds: clampTimeoutSeconds(c.TimeoutSeconds),
		UpdatedAt:      updatedAt,
	}
	if plain := c.decryptAPIKey(secretKey); plain != "" {
		dto.HasAPIKey = true
		dto.APIKeyMasked = maskSecretValue(plain)
	} else if strings.TrimSpace(c.APIKeyEnc) != "" {
		dto.HasAPIKey = true
		dto.APIKeyMasked = "****"
	}
	return dto
}

func maskSecretValue(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 8 {
		return "****"
	}
	return s[:4] + "****" + s[len(s)-4:]
}

func encryptAPIKeyIfPresent(secretKey, plain string) (string, error) {
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return "", nil
	}
	if strings.TrimSpace(secretKey) == "" {
		return "", fmt.Errorf("missing secret encryption key")
	}
	return config.EncryptSecret(secretKey, plain)
}
