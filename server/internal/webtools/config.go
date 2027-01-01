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
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	SettingKeyWebSearchConfig = "web_search_config"

	DefaultExaBaseURL = "https://api.exa.ai"

	DefaultSearchTimeoutSec = 15
	MinSearchTimeoutSec     = 3
	MaxSearchTimeoutSec     = 60

	DefaultSearchNumResults = 5
	MinSearchNumResults     = 1
	MaxSearchNumResults     = 20

	DefaultSearchMaxChars = 2000
	MinSearchMaxChars     = 500
	MaxSearchMaxChars     = 10000

	DefaultSearchMaxAgeHours = -1
	MaxSearchMaxAgeHours     = 8760
)

// StoredWebSearchConfig is persisted in system_settings['web_search_config'].
type StoredWebSearchConfig struct {
	Enabled        bool                       `json:"enabled"`
	Provider       protocol.WebSearchProvider `json:"provider"`
	BaseURL        string                     `json:"base_url"`
	APIKeyEnc      string                     `json:"api_key_enc"`
	SearchType     protocol.ExaSearchType     `json:"search_type"`
	ContentMode    protocol.ExaContentMode    `json:"content_mode"`
	NumResults     int                        `json:"num_results"`
	MaxCharacters  int                        `json:"max_characters"`
	MaxAgeHours    int                        `json:"max_age_hours"`
	TimeoutSeconds int                        `json:"timeout_seconds"`
}

func DefaultStoredWebSearchConfig() StoredWebSearchConfig {
	return StoredWebSearchConfig{
		Enabled:        false,
		Provider:       protocol.WebSearchProviderExa,
		BaseURL:        "",
		APIKeyEnc:      "",
		SearchType:     protocol.ExaSearchTypeAuto,
		ContentMode:    protocol.ExaContentModeHighlights,
		NumResults:     DefaultSearchNumResults,
		MaxCharacters:  DefaultSearchMaxChars,
		MaxAgeHours:    DefaultSearchMaxAgeHours,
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

func clampNumResults(n int) int {
	if n <= 0 {
		return DefaultSearchNumResults
	}
	if n < MinSearchNumResults {
		return MinSearchNumResults
	}
	if n > MaxSearchNumResults {
		return MaxSearchNumResults
	}
	return n
}

func clampMaxCharacters(n int) int {
	if n <= 0 {
		return DefaultSearchMaxChars
	}
	if n < MinSearchMaxChars {
		return MinSearchMaxChars
	}
	if n > MaxSearchMaxChars {
		return MaxSearchMaxChars
	}
	return n
}

func isValidMaxAgeHours(v int) bool {
	return v == -1 || (v >= 0 && v <= MaxSearchMaxAgeHours)
}

func normalizeStoredMaxAgeHours(v int) int {
	if !isValidMaxAgeHours(v) {
		return DefaultSearchMaxAgeHours
	}
	return v
}

func normalizeSearchType(t protocol.ExaSearchType) protocol.ExaSearchType {
	t = protocol.ExaSearchType(strings.ToLower(strings.TrimSpace(string(t))))
	if t == "" {
		return protocol.ExaSearchTypeAuto
	}
	return t
}

func normalizeContentMode(m protocol.ExaContentMode) protocol.ExaContentMode {
	m = protocol.ExaContentMode(strings.ToLower(strings.TrimSpace(string(m))))
	if m == "" {
		return protocol.ExaContentModeHighlights
	}
	return m
}

func normalizeProvider(p protocol.WebSearchProvider) protocol.WebSearchProvider {
	p = protocol.WebSearchProvider(strings.ToLower(strings.TrimSpace(string(p))))
	if p == "" {
		return protocol.WebSearchProviderExa
	}
	return p
}

func hasASCIIControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// normalizeExaTarget extracts a canonical scheme://host[:port]/basePath key for same-origin
// credential reuse comparison. Empty raw URL maps to DefaultExaBaseURL.
func normalizeExaTarget(raw string) (string, error) {
	if hasASCIIControlChar(raw) {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url 不能包含控制字符")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		trimmed = DefaultExaBaseURL
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url 不能包含空白字符")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || !strings.EqualFold(u.Scheme, "https") {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url 必须为合法的 https:// 地址")
	}
	if u.User != nil {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url 不能包含内嵌凭据")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(trimmed, "#") {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url 不能包含查询参数或片段标识")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	port := strings.TrimSpace(u.Port())
	if port == "443" {
		port = ""
	}
	hostPort := host
	if port != "" {
		hostPort = host + ":" + port
	}
	path := strings.TrimRight(strings.TrimSpace(u.Path), "/")
	lowerPath := strings.ToLower(path)
	if strings.HasSuffix(lowerPath, "/search") {
		path = strings.TrimRight(path[:len(path)-len("/search")], "/")
	} else if strings.HasSuffix(lowerPath, "/contents") {
		path = strings.TrimRight(path[:len(path)-len("/contents")], "/")
	}
	return "https://" + hostPort + path, nil
}

func sameSavedExaOrigin(savedBaseURL, draftBaseURL string) bool {
	a, err1 := normalizeExaTarget(savedBaseURL)
	b, err2 := normalizeExaTarget(draftBaseURL)
	if err1 != nil || err2 != nil {
		return false
	}
	return a == b
}

func validateExaBaseURL(raw string, allowFakeIP bool) (string, error) {
	if hasASCIIControlChar(raw) {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url 不能包含控制字符")
	}
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url 不能包含空白字符")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url 必须为合法的 https:// 地址")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url 仅允许使用 https:// 协议")
	}
	if u.User != nil {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url 不能包含内嵌凭据")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(trimmed, "#") {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "base_url 不能包含查询参数或片段标识")
	}
	if _, err := ssrfguard.ValidateURL(trimmed, ssrfguard.Options{
		AllowPrivate:            false,
		AllowInsecureHTTP:       false,
		AllowFakeIPBenchmarkNet: allowFakeIP,
	}); err != nil {
		msg := ssrfguard.AdminMessage(err)
		if msg == "" {
			msg = ssrfguard.MsgBlockedSecurity
		}
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, msg)
	}
	return trimmed, nil
}

func resolveExaSearchEndpoint(baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = DefaultExaBaseURL
	}
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, "/search") {
		base = strings.TrimRight(base[:len(base)-len("/search")], "/")
	} else if strings.HasSuffix(lower, "/contents") {
		base = strings.TrimRight(base[:len(base)-len("/contents")], "/")
	}
	return base + "/search"
}

func resolveExaContentsEndpoint(baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = DefaultExaBaseURL
	}
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, "/contents") {
		base = strings.TrimRight(base[:len(base)-len("/contents")], "/")
	} else if strings.HasSuffix(lower, "/search") {
		base = strings.TrimRight(base[:len(base)-len("/search")], "/")
	}
	return base + "/contents"
}

// rawStoredWebSearchConfig uses a *int for MaxAgeHours so a missing field defaults to -1
// rather than Go's zero value 0 (live crawl).
type rawStoredWebSearchConfig struct {
	Enabled        bool                       `json:"enabled"`
	Provider       protocol.WebSearchProvider `json:"provider"`
	BaseURL        string                     `json:"base_url"`
	APIKeyEnc      string                     `json:"api_key_enc"`
	SearchType     protocol.ExaSearchType     `json:"search_type"`
	ContentMode    protocol.ExaContentMode    `json:"content_mode"`
	NumResults     int                        `json:"num_results"`
	MaxCharacters  int                        `json:"max_characters"`
	MaxAgeHours    *int                       `json:"max_age_hours"`
	TimeoutSeconds int                        `json:"timeout_seconds"`
}

func loadStoredConfig(ctx context.Context, st store.Store) (StoredWebSearchConfig, *time.Time, error) {
	def := DefaultStoredWebSearchConfig()
	if st == nil {
		return def, nil, nil
	}
	rec, ok, err := st.GetSetting(ctx, SettingKeyWebSearchConfig)
	if err != nil {
		return def, nil, err
	}
	if !ok || len(rec.ValueJSON) == 0 {
		return def, nil, nil
	}
	var raw rawStoredWebSearchConfig
	if err := json.Unmarshal(rec.ValueJSON, &raw); err != nil {
		return def, nil, nil
	}
	// Defensive fallback: any legacy non-Exa record (even if migration 0025 hasn't run)
	// degrades cleanly to a disabled empty Exa config so old provider keys never hit api.exa.ai.
	prov := protocol.WebSearchProvider(strings.ToLower(strings.TrimSpace(string(raw.Provider))))
	if prov != protocol.WebSearchProviderExa {
		return def, nil, nil
	}

	cfg := DefaultStoredWebSearchConfig()
	cfg.Enabled = raw.Enabled
	cfg.Provider = protocol.WebSearchProviderExa
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(raw.BaseURL), "/")
	cfg.APIKeyEnc = strings.TrimSpace(raw.APIKeyEnc)

	stType := normalizeSearchType(raw.SearchType)
	if stType.IsValid() {
		cfg.SearchType = stType
	}
	cm := normalizeContentMode(raw.ContentMode)
	if cm.IsValid() {
		cfg.ContentMode = cm
	}
	cfg.NumResults = clampNumResults(raw.NumResults)
	cfg.MaxCharacters = clampMaxCharacters(raw.MaxCharacters)
	if raw.MaxAgeHours != nil {
		cfg.MaxAgeHours = normalizeStoredMaxAgeHours(*raw.MaxAgeHours)
	}
	cfg.TimeoutSeconds = clampTimeoutSeconds(raw.TimeoutSeconds)

	var ts *time.Time
	if !rec.UpdatedAt.IsZero() {
		cp := rec.UpdatedAt
		ts = &cp
	}
	return cfg, ts, nil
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
	if !c.Enabled || c.Provider != protocol.WebSearchProviderExa {
		return false
	}
	return c.decryptAPIKey(secretKey) != ""
}

func (c StoredWebSearchConfig) toDTO(secretKey string, updatedAt *time.Time) protocol.WebSearchConfigDTO {
	stType := normalizeSearchType(c.SearchType)
	if !stType.IsValid() {
		stType = protocol.ExaSearchTypeAuto
	}
	cm := normalizeContentMode(c.ContentMode)
	if !cm.IsValid() {
		cm = protocol.ExaContentModeHighlights
	}
	dto := protocol.WebSearchConfigDTO{
		Enabled:        c.Enabled,
		Provider:       protocol.WebSearchProviderExa,
		BaseURL:        strings.TrimSpace(c.BaseURL),
		SearchType:     stType,
		ContentMode:    cm,
		NumResults:     clampNumResults(c.NumResults),
		MaxCharacters:  clampMaxCharacters(c.MaxCharacters),
		MaxAgeHours:    normalizeStoredMaxAgeHours(c.MaxAgeHours),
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
