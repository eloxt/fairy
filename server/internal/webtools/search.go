package webtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	DefaultSearchCount = DefaultSearchNumResults
	MaxSearchCount     = MaxSearchNumResults
	maxSearchRespBytes = 2 << 20 // 2 MiB
	exaTestProbeQuery  = "Exa AI search"
)

var (
	ErrWebSearchNotConfigured = errors.New("web_search is not configured")
	validExaUserIDRe          = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	validExaDomainLabelRe     = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)
)

// FocusExtractorFunc runs an auxiliary non-thinking LLM extraction over long fetched pages when focus is set.
type FocusExtractorFunc func(ctx context.Context, model store.Model, focus, pageText string) (string, error)

// ServiceOption configures webtools.Service.
type ServiceOption func(*Service)

func WithSSRFAllowFakeIPBenchmarkNet(allow bool) ServiceOption {
	return func(s *Service) { s.ssrfAllowFakeIP = allow }
}

func WithWebFetchUseProxy(useProxy bool) ServiceOption {
	return func(s *Service) { s.webFetchUseProxy = useProxy }
}

func WithSearchHTTPClient(c *http.Client) ServiceOption {
	return func(s *Service) { s.searchHTTPClient = c }
}

func WithFetchHTTPClient(c *http.Client) ServiceOption {
	return func(s *Service) { s.fetchHTTPClient = c }
}

func WithFocusExtractor(fn FocusExtractorFunc) ServiceOption {
	return func(s *Service) { s.focusExtractor = fn }
}

// Service manages admin web_search configuration and executes cloud web_search (Exa) & web_fetch tools.
type Service struct {
	store            store.Store
	secretKey        string
	ssrfAllowFakeIP  bool
	webFetchUseProxy bool
	searchHTTPClient *http.Client
	fetchHTTPClient  *http.Client
	focusExtractor   FocusExtractorFunc
}

func NewService(st store.Store, secretKey string, opts ...ServiceOption) *Service {
	svc := &Service{
		store:     st,
		secretKey: secretKey,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	return svc
}

type SearchOptions struct {
	Objective      string
	Count          int
	Freshness      string // "", "default", "day", "hour", "live"
	AllowedDomains []string
	BlockedDomains []string
	UserID         string
}

type SearchResultItem struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	Domain      string `json:"domain"`
	Snippet     string `json:"snippet"`
	PublishedAt string `json:"published_at,omitempty"`
}

type SearchOutput struct {
	Query     string             `json:"query"`
	Provider  string             `json:"provider"`
	Results   []SearchResultItem `json:"results"`
	Notices   []string           `json:"notices,omitempty"`
	Formatted string             `json:"formatted"`
	LatencyMs int64              `json:"latency_ms"`
}

func (s *Service) GetConfig(ctx context.Context) (protocol.WebSearchConfigDTO, error) {
	cfg, updatedAt, err := loadStoredConfig(ctx, s.store)
	if err != nil {
		return protocol.WebSearchConfigDTO{}, err
	}
	return cfg.toDTO(s.secretKey, updatedAt), nil
}

func (s *Service) IsConfigured(ctx context.Context) bool {
	if s == nil {
		return false
	}
	cfg, _, err := loadStoredConfig(ctx, s.store)
	if err != nil {
		return false
	}
	return cfg.isReady(s.secretKey)
}

func (s *Service) UpdateConfig(ctx context.Context, req protocol.UpdateWebSearchConfigRequest) (protocol.WebSearchConfigDTO, error) {
	if s.store == nil {
		return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusInternalServerError, protocol.ErrInternal, "store unavailable")
	}
	prev, _, err := loadStoredConfig(ctx, s.store)
	if err != nil {
		return protocol.WebSearchConfigDTO{}, err
	}
	cur := prev
	cur.Enabled = req.Enabled

	if strings.TrimSpace(string(req.Provider)) != "" {
		p := normalizeProvider(req.Provider)
		if !p.IsValid() {
			return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "only exa web search provider is supported")
		}
	}
	cur.Provider = protocol.WebSearchProviderExa

	cleanedBaseURL, err := validateExaBaseURL(req.BaseURL, s.ssrfAllowFakeIP)
	if err != nil {
		return protocol.WebSearchConfigDTO{}, err
	}

	if strings.TrimSpace(string(req.SearchType)) != "" {
		stType := normalizeSearchType(req.SearchType)
		if !stType.IsValid() {
			return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "search_type 必须为 auto、lite、deep-lite 或 deep")
		}
		cur.SearchType = stType
	} else if !cur.SearchType.IsValid() {
		cur.SearchType = protocol.ExaSearchTypeAuto
	}

	if strings.TrimSpace(string(req.ContentMode)) != "" {
		cm := normalizeContentMode(req.ContentMode)
		if !cm.IsValid() {
			return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "content_mode 必须为 highlights 或 text")
		}
		cur.ContentMode = cm
	} else if !cur.ContentMode.IsValid() {
		cur.ContentMode = protocol.ExaContentModeHighlights
	}

	if req.NumResults != 0 {
		if req.NumResults < MinSearchNumResults || req.NumResults > MaxSearchNumResults {
			return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "默认结果条数需为 1 到 20 之间的整数")
		}
		cur.NumResults = req.NumResults
	} else if cur.NumResults <= 0 {
		cur.NumResults = DefaultSearchNumResults
	}

	if req.MaxCharacters != 0 {
		if req.MaxCharacters < MinSearchMaxChars || req.MaxCharacters > MaxSearchMaxChars {
			return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "单页最大字符需为 500 到 10000 之间的整数")
		}
		cur.MaxCharacters = req.MaxCharacters
	} else if cur.MaxCharacters <= 0 {
		cur.MaxCharacters = DefaultSearchMaxChars
	}

	if req.MaxAgeHours != nil {
		if !isValidMaxAgeHours(*req.MaxAgeHours) {
			return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "max_age_hours 必须为 -1、0 或 1 到 8760 之间的整数")
		}
		cur.MaxAgeHours = *req.MaxAgeHours
	} else if !isValidMaxAgeHours(cur.MaxAgeHours) {
		cur.MaxAgeHours = DefaultSearchMaxAgeHours
	}

	if req.TimeoutSeconds != 0 {
		if req.TimeoutSeconds < MinSearchTimeoutSec || req.TimeoutSeconds > MaxSearchTimeoutSec {
			return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请求超时需为 3 到 60 之间的整数（秒）")
		}
		cur.TimeoutSeconds = req.TimeoutSeconds
	} else if cur.TimeoutSeconds <= 0 {
		cur.TimeoutSeconds = DefaultSearchTimeoutSec
	}

	// Same-origin credential reuse guard: changing BaseURL origin without providing a new API key is rejected.
	if req.ClearAPIKey {
		cur.APIKeyEnc = ""
	} else if strings.TrimSpace(req.APIKey) != "" {
		enc, err := encryptAPIKeyIfPresent(s.secretKey, req.APIKey)
		if err != nil {
			return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusInternalServerError, protocol.ErrInternal, "failed to encrypt web_search api key")
		}
		cur.APIKeyEnc = enc
	} else if strings.TrimSpace(prev.APIKeyEnc) != "" && !sameSavedExaOrigin(prev.BaseURL, cleanedBaseURL) {
		return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "修改 Base URL 后，出于安全原因请重新填写 API Key")
	}

	cur.BaseURL = cleanedBaseURL

	if cur.Enabled && cur.decryptAPIKey(s.secretKey) == "" {
		return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请先填写 Exa API Key 后再启用联网搜索")
	}

	raw, err := json.Marshal(cur)
	if err != nil {
		return protocol.WebSearchConfigDTO{}, err
	}
	rec, err := s.store.SetSetting(ctx, SettingKeyWebSearchConfig, raw)
	if err != nil {
		return protocol.WebSearchConfigDTO{}, err
	}
	ts := rec.UpdatedAt
	return cur.toDTO(s.secretKey, &ts), nil
}

func (s *Service) TestSearch(ctx context.Context, req protocol.TestWebSearchRequest) (protocol.TestWebSearchResponse, error) {
	prev, _, err := loadStoredConfig(ctx, s.store)
	if err != nil {
		return protocol.TestWebSearchResponse{}, err
	}
	cfg := prev
	cfg.Provider = protocol.WebSearchProviderExa

	// Distinguish an empty-body probe (reuse saved BaseURL) from an explicit draft BaseURL.
	isBlankProbe := strings.TrimSpace(req.BaseURL) == "" &&
		strings.TrimSpace(req.APIKey) == "" &&
		strings.TrimSpace(string(req.SearchType)) == "" &&
		strings.TrimSpace(string(req.ContentMode)) == "" &&
		req.MaxCharacters == 0 &&
		req.MaxAgeHours == nil &&
		req.TimeoutSeconds == 0

	draftBaseURL := prev.BaseURL
	if !isBlankProbe {
		cleaned, vErr := validateExaBaseURL(req.BaseURL, s.ssrfAllowFakeIP)
		if vErr != nil {
			return protocol.TestWebSearchResponse{}, vErr
		}
		draftBaseURL = cleaned
	} else if draftBaseURL != "" {
		cleaned, vErr := validateExaBaseURL(draftBaseURL, s.ssrfAllowFakeIP)
		if vErr != nil {
			return protocol.TestWebSearchResponse{}, vErr
		}
		draftBaseURL = cleaned
	}

	if strings.TrimSpace(string(req.SearchType)) != "" {
		stType := normalizeSearchType(req.SearchType)
		if !stType.IsValid() {
			return protocol.TestWebSearchResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "search_type 必须为 auto、lite、deep-lite 或 deep")
		}
		cfg.SearchType = stType
	}
	if strings.TrimSpace(string(req.ContentMode)) != "" {
		cm := normalizeContentMode(req.ContentMode)
		if !cm.IsValid() {
			return protocol.TestWebSearchResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "content_mode 必须为 highlights 或 text")
		}
		cfg.ContentMode = cm
	}
	if req.MaxCharacters != 0 {
		if req.MaxCharacters < MinSearchMaxChars || req.MaxCharacters > MaxSearchMaxChars {
			return protocol.TestWebSearchResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "单页最大字符需为 500 到 10000 之间的整数")
		}
		cfg.MaxCharacters = req.MaxCharacters
	}
	if req.MaxAgeHours != nil {
		if !isValidMaxAgeHours(*req.MaxAgeHours) {
			return protocol.TestWebSearchResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "max_age_hours 必须为 -1、0 或 1 到 8760 之间的整数")
		}
		cfg.MaxAgeHours = *req.MaxAgeHours
	}
	if req.TimeoutSeconds != 0 {
		if req.TimeoutSeconds < MinSearchTimeoutSec || req.TimeoutSeconds > MaxSearchTimeoutSec {
			return protocol.TestWebSearchResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请求超时需为 3 到 60 之间的整数（秒）")
		}
		cfg.TimeoutSeconds = req.TimeoutSeconds
	}

	apiKey := strings.TrimSpace(req.APIKey)
	if apiKey == "" {
		if strings.TrimSpace(prev.APIKeyEnc) != "" && !sameSavedExaOrigin(prev.BaseURL, draftBaseURL) {
			return protocol.TestWebSearchResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "修改 Base URL 后，出于安全原因请重新填写 API Key")
		}
		apiKey = prev.decryptAPIKey(s.secretKey)
	}
	if apiKey == "" {
		return protocol.TestWebSearchResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请先填写 Exa API Key")
	}
	cfg.BaseURL = draftBaseURL

	start := time.Now()
	// Admin probe uses fixed lightweight query, numResults=1, and NEVER sends userIdentifier.
	out, searchErr := s.executeSearchWithConfig(ctx, cfg, apiKey, exaTestProbeQuery, SearchOptions{Count: 1}, true)
	latency := time.Since(start).Milliseconds()
	if searchErr != nil {
		if errors.Is(searchErr, ssrfguard.ErrSSRFBlocked) {
			msg := ssrfguard.AdminMessage(searchErr)
			if msg == "" {
				msg = ssrfguard.MsgBlockedSecurity
			}
			return protocol.TestWebSearchResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, msg)
		}
		return protocol.TestWebSearchResponse{
			OK:        false,
			Provider:  string(protocol.WebSearchProviderExa),
			LatencyMs: latency,
			Message:   formatExaTestError(searchErr, apiKey),
		}, nil
	}
	return protocol.TestWebSearchResponse{
		OK:        true,
		Provider:  string(protocol.WebSearchProviderExa),
		LatencyMs: latency,
		Count:     len(out.Results),
		Message:   fmt.Sprintf("连接正常（%d ms）", latency),
	}, nil
}

func (s *Service) Search(ctx context.Context, query string, count int) (SearchOutput, error) {
	return s.SearchWithOptions(ctx, query, SearchOptions{Count: count})
}

// SearchWithOptions executes an Exa web search with optional objective, freshness, domain filters, and userIdentifier.
func (s *Service) SearchWithOptions(ctx context.Context, query string, opts SearchOptions) (SearchOutput, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return SearchOutput{}, errors.New("query is required")
	}
	cfg, _, err := loadStoredConfig(ctx, s.store)
	if err != nil {
		return SearchOutput{}, err
	}
	if !cfg.isReady(s.secretKey) {
		return SearchOutput{}, ErrWebSearchNotConfigured
	}
	return s.executeSearchWithConfig(ctx, cfg, cfg.decryptAPIKey(s.secretKey), query, opts, false)
}

func isSafeCitationURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.User != nil || strings.TrimSpace(u.Hostname()) == "" {
		return false
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	return scheme == "http" || scheme == "https"
}

func (s *Service) clientForSearch(cfg StoredWebSearchConfig) *http.Client {
	if s.searchHTTPClient != nil {
		return s.searchHTTPClient
	}
	timeout := time.Duration(clampTimeoutSeconds(cfg.TimeoutSeconds)) * time.Second
	return ssrfguard.NewSafeHTTPClient(ssrfguard.Options{
		AllowPrivate:            false,
		AllowInsecureHTTP:       false,
		AllowFakeIPBenchmarkNet: s.ssrfAllowFakeIP,
		DisableProxy:            false,
		Timeout:                 timeout,
	})
}

// Exa 2026 OpenAPI wire structs. Intentionally excludes all deprecated fields
// (useAutoprompt, category, livecrawl, numSentences, highlightsPerUrl, context,
// startCrawlDate, endCrawlDate, includeText, excludeText, livecrawlTimeout, outputSchema).
type exaSearchRequest struct {
	Query          string             `json:"query"`
	Objective      string             `json:"objective,omitempty"`
	Type           string             `json:"type"`
	NumResults     int                `json:"numResults"`
	IncludeDomains []string           `json:"includeDomains,omitempty"`
	ExcludeDomains []string           `json:"excludeDomains,omitempty"`
	UserIdentifier string             `json:"userIdentifier,omitempty"`
	Contents       exaContentsRequest `json:"contents"`
}

type exaContentsRequest struct {
	Highlights  *exaHighlightsRequest `json:"highlights,omitempty"`
	Text        *exaTextRequest       `json:"text,omitempty"`
	MaxAgeHours *int                  `json:"maxAgeHours,omitempty"`
}

type exaHighlightsRequest struct {
	MaxCharacters int `json:"maxCharacters"`
}

type exaTextRequest struct {
	MaxCharacters int    `json:"maxCharacters"`
	Verbosity     string `json:"verbosity"`
}

type exaDiagnostic struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (d *exaDiagnostic) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		d.Message = s
		return nil
	}
	type alias exaDiagnostic
	var obj alias
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	d.Code = obj.Code
	d.Message = obj.Message
	return nil
}

type exaSearchResult struct {
	Title         string   `json:"title"`
	URL           string   `json:"url"`
	PublishedDate string   `json:"publishedDate"`
	Text          string   `json:"text"`
	Highlights    []string `json:"highlights"`
}

type exaSearchResponse struct {
	Results  []exaSearchResult `json:"results"`
	Warnings []exaDiagnostic   `json:"warnings"`
	Notices  []exaDiagnostic   `json:"notices"`
}

func resolveEffectiveMaxAgeHours(configMaxAge int, freshness string) int {
	switch strings.ToLower(strings.TrimSpace(freshness)) {
	case "live":
		return 0
	case "hour":
		return 1
	case "day":
		return 24
	case "", "default":
		return normalizeStoredMaxAgeHours(configMaxAge)
	default:
		return normalizeStoredMaxAgeHours(configMaxAge)
	}
}

func buildExaSearchPayload(cfg StoredWebSearchConfig, query string, opts SearchOptions, isAdminProbe bool) exaSearchRequest {
	searchType := normalizeSearchType(cfg.SearchType)
	if !searchType.IsValid() {
		searchType = protocol.ExaSearchTypeAuto
	}
	contentMode := normalizeContentMode(cfg.ContentMode)
	if !contentMode.IsValid() {
		contentMode = protocol.ExaContentModeHighlights
	}
	count := opts.Count
	if count <= 0 {
		count = clampNumResults(cfg.NumResults)
	} else {
		count = clampNumResults(count)
	}
	maxChars := clampMaxCharacters(cfg.MaxCharacters)

	contents := exaContentsRequest{}
	switch contentMode {
	case protocol.ExaContentModeText:
		contents.Text = &exaTextRequest{
			MaxCharacters: maxChars,
			Verbosity:     "compact",
		}
	default:
		contents.Highlights = &exaHighlightsRequest{
			MaxCharacters: maxChars,
		}
	}

	// Hard Guard: Exa returns HTTP 400 if type=="lite" carries contents.maxAgeHours.
	if searchType != protocol.ExaSearchTypeLite {
		age := resolveEffectiveMaxAgeHours(cfg.MaxAgeHours, opts.Freshness)
		if age >= 0 {
			v := age
			contents.MaxAgeHours = &v
		}
	}

	payload := exaSearchRequest{
		Query:          strings.TrimSpace(query),
		Type:           string(searchType),
		NumResults:     count,
		IncludeDomains: normalizeExaDomainFilterList(opts.AllowedDomains),
		ExcludeDomains: normalizeExaDomainFilterList(opts.BlockedDomains),
		Contents:       contents,
	}

	if !isAdminProbe {
		if obj := strings.TrimSpace(opts.Objective); obj != "" {
			payload.Objective = obj
		}
		if uid := strings.TrimSpace(opts.UserID); validExaUserIDRe.MatchString(uid) {
			payload.UserIdentifier = uid
		}
	}

	return payload
}

type exaHTTPError struct {
	Op         string
	StatusCode int
	Detail     string
}

func (e *exaHTTPError) Error() string {
	op := strings.TrimSpace(e.Op)
	if op == "" {
		op = "exa search"
	}
	if e.Detail != "" {
		return fmt.Sprintf("%s returned HTTP %d: %s", op, e.StatusCode, e.Detail)
	}
	return fmt.Sprintf("%s returned HTTP %d", op, e.StatusCode)
}

func (s *Service) executeSearchWithConfig(ctx context.Context, cfg StoredWebSearchConfig, apiKey, query string, opts SearchOptions, isAdminProbe bool) (SearchOutput, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return SearchOutput{}, errors.New("exa api key is missing")
	}

	endpoint := resolveExaSearchEndpoint(cfg.BaseURL)
	if _, err := ssrfguard.ValidateURL(endpoint, ssrfguard.Options{
		AllowPrivate:            false,
		AllowInsecureHTTP:       false,
		AllowFakeIPBenchmarkNet: s.ssrfAllowFakeIP,
	}); err != nil {
		return SearchOutput{}, err
	}

	payload := buildExaSearchPayload(cfg, query, opts, isAdminProbe)
	timeout := time.Duration(clampTimeoutSeconds(cfg.TimeoutSeconds)) * time.Second
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	rawReq, err := json.Marshal(payload)
	if err != nil {
		return SearchOutput{}, err
	}

	httpReq, err := http.NewRequestWithContext(runCtx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return SearchOutput{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("x-api-key", apiKey)

	start := time.Now()
	client := s.clientForSearch(cfg)
	body, err := doExaRequest(client, httpReq, apiKey)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return SearchOutput{}, err
	}

	var parsed exaSearchResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return SearchOutput{}, fmt.Errorf("exa response parse error: %w", err)
	}

	// Warnings are strictly logged (sanitized) and NEVER surfaced to LLM or end users.
	for _, w := range parsed.Warnings {
		code := sanitizeLogText(w.Code, 64)
		msg := sanitizeLogText(scrubSecret(w.Message, apiKey), 240)
		if code != "" || msg != "" {
			slog.Warn("exa web_search upstream warning", "code", code, "message", msg)
		}
	}

	// Notices (e.g. RESTRICTIONS_RELAXED) are deduplicated and attached to the <web_search_results> header.
	notices := extractExaNotices(parsed.Notices, apiKey)

	contentMode := normalizeContentMode(cfg.ContentMode)
	maxChars := clampMaxCharacters(cfg.MaxCharacters)
	blockedPatterns := normalizeExaDomainFilterList(opts.BlockedDomains)

	cleanItems := make([]SearchResultItem, 0, len(parsed.Results))
	for _, r := range parsed.Results {
		u := strings.TrimSpace(r.URL)
		if !isSafeCitationURL(u) {
			continue
		}
		if len(blockedPatterns) > 0 && exaDomainMatchesAnyURL(u, blockedPatterns) {
			continue
		}
		dom := extractDomain(u)
		if dom == "" {
			continue
		}
		title := cleanSingleLine(r.Title)
		if title == "" {
			title = dom
		}
		content := assembleExaResultContent(r, contentMode, maxChars)
		cleanItems = append(cleanItems, SearchResultItem{
			Title:       title,
			URL:         u,
			Domain:      dom,
			Snippet:     content,
			PublishedAt: strings.TrimSpace(r.PublishedDate),
		})
		if len(cleanItems) >= payload.NumResults {
			break
		}
	}

	formatted := formatExaSearchOutput(query, cleanItems, notices)
	return SearchOutput{
		Query:     query,
		Provider:  string(protocol.WebSearchProviderExa),
		Results:   cleanItems,
		Notices:   notices,
		Formatted: formatted,
		LatencyMs: latency,
	}, nil
}

func doExaRequest(client *http.Client, req *http.Request, apiKey string) ([]byte, error) {
	return doExaRequestWithLimit(client, req, apiKey, maxSearchRespBytes, "exa search")
}

func doExaRequestWithLimit(client *http.Client, req *http.Request, apiKey string, maxBytes int64, op string) ([]byte, error) {
	if strings.TrimSpace(op) == "" {
		op = "exa request"
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, ssrfguard.ErrSSRFBlocked) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, fmt.Errorf("%s request failed: %w", op, errors.New(scrubSecret(err.Error(), apiKey)))
	}
	defer resp.Body.Close()

	// Explicitly intercept 3xx redirects (NewSafeHTTPClient disables auto-follow via ErrUseLastResponse)
	// so x-api-key can never leak to third-party targets.
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		drainAndClose(resp.Body)
		return nil, fmt.Errorf("%w: upstream returned HTTP %d redirect", ssrfguard.ErrRedirectDisallowed, resp.StatusCode)
	}

	body, err := ssrfguard.ReadLimitedBody(resp.Body, maxBytes)
	if err != nil {
		return nil, fmt.Errorf("%s read body: %w", op, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := sanitizeLogText(scrubSecret(string(body), apiKey), 240)
		return nil, &exaHTTPError{Op: op, StatusCode: resp.StatusCode, Detail: detail}
	}
	return body, nil
}

func formatExaTestError(err error, apiKey string) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.ToLower(err.Error()), "timeout") || strings.Contains(strings.ToLower(err.Error()), "deadline exceeded") {
		return "连接失败：请求超时"
	}
	if errors.Is(err, ssrfguard.ErrRedirectDisallowed) {
		return "出于安全限制，上游重定向请求已被拦截"
	}
	var httpErr *exaHTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.StatusCode {
		case http.StatusUnauthorized:
			return "连接失败：API Key 鉴权失败（401）"
		case http.StatusForbidden:
			return "连接失败：API Key 无访问权限（403）"
		case http.StatusTooManyRequests:
			return "连接失败：Exa 请求过于频繁或额度不足（429）"
		case http.StatusBadRequest:
			return "连接失败：Exa 请求参数错误（400）"
		default:
			return fmt.Sprintf("连接失败：Exa 上游返回 HTTP %d", httpErr.StatusCode)
		}
	}
	return "连接失败：" + sanitizeLogText(scrubSecret(err.Error(), apiKey), 160)
}

func formatExaSearchOutput(query string, items []SearchResultItem, notices []string) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<web_search_results provider=\"exa\" query=%q>\n", query))
	sb.WriteString("Synthesize these search results naturally into your reply. Do NOT output [1]/[2] citation markers or append a reference websites list unless the user explicitly asks for links or sources. Use the URLs below only for web_fetch or when the user explicitly requests links.\n")
	if len(notices) > 0 {
		sb.WriteString("[Notice: " + strings.Join(notices, "; ") + "]\n")
	}
	if len(items) == 0 {
		sb.WriteString("\nNo search results found.\n</web_search_results>")
		return sb.String()
	}
	sb.WriteString("\n")
	for _, it := range items {
		sb.WriteString(fmt.Sprintf("- %s | %s", it.Title, it.Domain))
		if it.PublishedAt != "" {
			sb.WriteString(" | " + it.PublishedAt)
		}
		sb.WriteString("\n")
		sb.WriteString("URL: " + it.URL + "\n")
		if it.Snippet != "" {
			sb.WriteString("Content:\n" + it.Snippet + "\n")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("</web_search_results>")
	return sb.String()
}

func assembleExaResultContent(item exaSearchResult, mode protocol.ExaContentMode, maxChars int) string {
	if maxChars <= 0 {
		maxChars = DefaultSearchMaxChars
	}
	if mode == protocol.ExaContentModeHighlights {
		parts := make([]string, 0, len(item.Highlights))
		for _, h := range item.Highlights {
			cleaned := cleanSearchContent(h, maxChars)
			if cleaned != "" {
				parts = append(parts, cleaned)
			}
		}
		if len(parts) > 0 {
			return truncateRunes(strings.Join(parts, "\n...\n"), maxChars)
		}
		// Graceful fallback to text when Exa returns empty highlights for a result.
		return cleanSearchContent(item.Text, maxChars)
	}
	return cleanSearchContent(item.Text, maxChars)
}

func cleanSearchContent(raw string, maxChars int) string {
	if raw == "" {
		return ""
	}
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	blankRun := 0
	for _, r := range s {
		if r == '\n' {
			blankRun++
			if blankRun <= 2 {
				b.WriteRune('\n')
			}
			continue
		}
		if r == '\t' {
			blankRun = 0
			b.WriteRune(' ')
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		blankRun = 0
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if maxChars > 0 {
		return truncateRunes(cleaned, maxChars)
	}
	return cleaned
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

func extractExaNotices(raw []exaDiagnostic, apiKey string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, n := range raw {
		msg := sanitizeLogText(scrubSecret(n.Message, apiKey), 200)
		if msg == "" {
			msg = sanitizeLogText(n.Code, 64)
		}
		if msg == "" {
			continue
		}
		if _, dup := seen[msg]; dup {
			continue
		}
		seen[msg] = struct{}{}
		out = append(out, msg)
	}
	return out
}

func scrubSecret(text, secret string) string {
	if text == "" || secret == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "[REDACTED]")
}

func sanitizeLogText(raw string, maxRunes int) string {
	var b strings.Builder
	for _, r := range raw {
		if r == '\n' || r == '\r' || r == '\t' {
			b.WriteRune(' ')
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.Join(strings.Fields(b.String()), " ")
	if maxRunes > 0 {
		return truncateRunes(cleaned, maxRunes)
	}
	return cleaned
}

func extractDomain(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return strings.TrimPrefix(host, "www.")
}

func normalizeExaDomainFilterList(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		d := normalizeExaDomainFilterEntry(entry)
		if d == "" {
			continue
		}
		if _, dup := seen[d]; dup {
			continue
		}
		seen[d] = struct{}{}
		out = append(out, d)
		if len(out) >= 20 {
			break
		}
	}
	return out
}

// normalizeExaDomainFilterEntry cleans domain filter entries while preserving Exa-native
// wildcard subdomains ("*.example.com") and path prefixes ("docs.example.com/api").
func normalizeExaDomainFilterEntry(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n@") {
		return ""
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return ""
		}
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "https://") {
		s = s[len("https://"):]
	} else if strings.HasPrefix(lower, "http://") {
		s = s[len("http://"):]
	} else if strings.Contains(s, "://") {
		return ""
	}
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	hostPart := s
	pathPart := ""
	if slash := strings.IndexByte(s, '/'); slash >= 0 {
		hostPart = s[:slash]
		pathPart = strings.TrimRight(s[slash:], "/")
	}
	hostPart = strings.ToLower(strings.TrimSpace(hostPart))
	if colon := strings.IndexByte(hostPart, ':'); colon >= 0 {
		hostPart = hostPart[:colon]
	}
	wildcard := false
	if strings.HasPrefix(hostPart, "*.") {
		wildcard = true
		hostPart = strings.TrimPrefix(hostPart, "*.")
	}
	hostPart = strings.TrimSuffix(hostPart, ".")
	if !validExaDomainLabelRe.MatchString(hostPart) {
		return ""
	}
	if wildcard {
		hostPart = "*." + hostPart
	}
	if pathPart != "" {
		return hostPart + pathPart
	}
	return hostPart
}

func exaDomainMatchesAnyURL(rawURL string, patterns []string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	uHost := strings.ToLower(strings.TrimSpace(u.Hostname()))
	uHostNoWWW := strings.TrimPrefix(uHost, "www.")
	uPath := strings.TrimRight(u.Path, "/")
	if uHost == "" {
		return false
	}
	for _, pat := range patterns {
		hostPat := pat
		pathPat := ""
		if slash := strings.IndexByte(pat, '/'); slash >= 0 {
			hostPat = pat[:slash]
			pathPat = strings.TrimRight(pat[slash:], "/")
		}
		hostMatch := false
		if strings.HasPrefix(hostPat, "*.") {
			suffix := hostPat[1:] // ".example.com"
			base := hostPat[2:]   // "example.com"
			hostMatch = (strings.HasSuffix(uHost, suffix) && len(uHost) > len(suffix)) || uHostNoWWW == base
		} else {
			hp := strings.TrimPrefix(hostPat, "www.")
			hostMatch = uHost == hostPat || uHostNoWWW == hp || strings.HasSuffix(uHostNoWWW, "."+hp)
		}
		if !hostMatch {
			continue
		}
		if pathPat == "" || uPath == pathPat || strings.HasPrefix(uPath, pathPat+"/") {
			return true
		}
	}
	return false
}

func cleanSingleLine(s string) string {
	fields := strings.Fields(s)
	return strings.Join(fields, " ")
}

// drainAndClose discards remaining unread body bytes cleanly.
func drainAndClose(rc io.ReadCloser) {
	if rc == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(rc, 4096))
	_ = rc.Close()
}
