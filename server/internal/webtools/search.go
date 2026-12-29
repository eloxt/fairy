package webtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	DefaultSearchCount = 5
	MaxSearchCount     = 10
	maxSearchRespBytes = 2 << 20 // 2 MiB
)

var (
	ErrWebSearchNotConfigured = errors.New("web_search is not configured")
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

// Service manages admin web_search configuration and executes cloud web_search & web_fetch tools.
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
	Count          int
	Recency        string
	AllowedDomains []string
	BlockedDomains []string
}

type SearchResultItem struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	Domain      string `json:"domain"`
	Snippet     string `json:"snippet"`
	PublishedAt string `json:"published_at,omitempty"`
}

type SearchOutput struct {
	Query     string                 `json:"query"`
	Provider  string                 `json:"provider"`
	Results   []SearchResultItem     `json:"results"`
	Citations []protocol.CitationDTO `json:"citations"`
	Formatted string                 `json:"formatted"`
	LatencyMs int64                  `json:"latency_ms"`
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
	cur, _, err := loadStoredConfig(ctx, s.store)
	if err != nil {
		return protocol.WebSearchConfigDTO{}, err
	}

	cur.Enabled = req.Enabled
	if strings.TrimSpace(string(req.Provider)) != "" {
		p := normalizeProvider(req.Provider)
		if !p.IsValid() {
			return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "provider must be one of tavily, brave, serper, searxng")
		}
		cur.Provider = p
	}
	allowEmpty := cur.Provider != protocol.WebSearchProviderSearXNG || !cur.Enabled
	cleaned, err := validateBaseURL(req.BaseURL, allowEmpty)
	if err != nil {
		return protocol.WebSearchConfigDTO{}, err
	}
	cur.BaseURL = cleaned
	if req.TimeoutSeconds > 0 {
		cur.TimeoutSeconds = clampTimeoutSeconds(req.TimeoutSeconds)
	}
	if req.ClearAPIKey {
		cur.APIKeyEnc = ""
	} else if strings.TrimSpace(req.APIKey) != "" {
		enc, err := encryptAPIKeyIfPresent(s.secretKey, req.APIKey)
		if err != nil {
			return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusInternalServerError, protocol.ErrInternal, "failed to encrypt web_search api key")
		}
		cur.APIKeyEnc = enc
	}

	// Validate completeness if enabled.
	if cur.Enabled {
		if cur.Provider == protocol.WebSearchProviderSearXNG {
			if _, err := validateBaseURL(cur.BaseURL, false); err != nil {
				return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "searxng requires a valid base_url when enabled")
			}
		} else {
			if cur.decryptAPIKey(s.secretKey) == "" {
				return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("%s requires an api_key when enabled", cur.Provider))
			}
		}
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
	cfg, _, err := loadStoredConfig(ctx, s.store)
	if err != nil {
		return protocol.TestWebSearchResponse{}, err
	}
	if strings.TrimSpace(string(req.Provider)) != "" {
		p := normalizeProvider(req.Provider)
		if !p.IsValid() {
			return protocol.TestWebSearchResponse{OK: false, Message: "invalid provider"}, nil
		}
		cfg.Provider = p
	}
	if strings.TrimSpace(req.BaseURL) != "" {
		cleaned, vErr := validateBaseURL(req.BaseURL, true)
		if vErr != nil {
			return protocol.TestWebSearchResponse{OK: false, Provider: string(cfg.Provider), Message: vErr.Error()}, nil
		}
		cfg.BaseURL = cleaned
	}
	if req.TimeoutSeconds > 0 {
		cfg.TimeoutSeconds = clampTimeoutSeconds(req.TimeoutSeconds)
	}
	apiKey := cfg.decryptAPIKey(s.secretKey)
	if strings.TrimSpace(req.APIKey) != "" {
		apiKey = strings.TrimSpace(req.APIKey)
	}

	query := strings.TrimSpace(req.Query)
	if query == "" {
		query = "Go programming language"
	}

	start := time.Now()
	out, searchErr := s.executeSearchWithConfig(ctx, cfg, apiKey, query, SearchOptions{Count: 3})
	latency := time.Since(start).Milliseconds()
	if searchErr != nil {
		msg := searchErr.Error()
		if adminMsg := ssrfguard.AdminMessage(searchErr); adminMsg != "" {
			msg = adminMsg
		}
		return protocol.TestWebSearchResponse{
			OK:        false,
			Provider:  string(cfg.Provider),
			LatencyMs: latency,
			Message:   msg,
		}, nil
	}
	testCitations := make([]protocol.CitationDTO, 0, len(out.Results))
	for i, item := range out.Results {
		testCitations = append(testCitations, protocol.CitationDTO{
			Index:       i + 1,
			Title:       item.Title,
			URL:         item.URL,
			Domain:      item.Domain,
			PublishedAt: item.PublishedAt,
		})
	}
	return protocol.TestWebSearchResponse{
		OK:        true,
		Provider:  string(cfg.Provider),
		LatencyMs: latency,
		Count:     len(out.Results),
		Citations: testCitations,
	}, nil
}

func (s *Service) Search(ctx context.Context, query string, count int) (SearchOutput, error) {
	return s.SearchWithOptions(ctx, query, SearchOptions{Count: count})
}

// SearchWithRecency executes a web search with optional recency filter ("day" | "week" | "month" | "year").
func (s *Service) SearchWithRecency(ctx context.Context, query string, count int, recency string) (SearchOutput, error) {
	return s.SearchWithOptions(ctx, query, SearchOptions{Count: count, Recency: recency})
}

// SearchWithOptions executes a web search with optional recency and domain allow/block filters.
func (s *Service) SearchWithOptions(ctx context.Context, query string, opts SearchOptions) (SearchOutput, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return SearchOutput{}, errors.New("query is required")
	}
	if opts.Count <= 0 {
		opts.Count = DefaultSearchCount
	}
	if opts.Count > MaxSearchCount {
		opts.Count = MaxSearchCount
	}
	cfg, _, err := loadStoredConfig(ctx, s.store)
	if err != nil {
		return SearchOutput{}, err
	}
	if !cfg.isReady(s.secretKey) {
		return SearchOutput{}, ErrWebSearchNotConfigured
	}
	return s.executeSearchWithConfig(ctx, cfg, cfg.decryptAPIKey(s.secretKey), query, opts)
}

func normalizeRecency(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "day", "d", "1d", "24h", "pd":
		return "day"
	case "week", "w", "7d", "pw":
		return "week"
	case "month", "m", "30d", "pm":
		return "month"
	case "year", "y", "365d", "py":
		return "year"
	default:
		return ""
	}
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
	// PM-3: ONLY admin-configured SearXNG base_url is allowed to target private/container networks.
	if cfg.Provider == protocol.WebSearchProviderSearXNG {
		return ssrfguard.NewSafeHTTPClient(ssrfguard.Options{
			AllowPrivate:      true,
			AllowInsecureHTTP: true,
			DisableProxy:      false,
			Timeout:           timeout,
		})
	}
	return ssrfguard.NewSafeHTTPClient(ssrfguard.Options{
		AllowPrivate:            false,
		AllowInsecureHTTP:       false,
		AllowFakeIPBenchmarkNet: s.ssrfAllowFakeIP,
		DisableProxy:            false,
		Timeout:                 timeout,
	})
}

func (s *Service) executeSearchWithConfig(ctx context.Context, cfg StoredWebSearchConfig, apiKey, query string, opts SearchOptions) (SearchOutput, error) {
	count := opts.Count
	if count <= 0 {
		count = DefaultSearchCount
	}
	if count > MaxSearchCount {
		count = MaxSearchCount
	}
	recency := normalizeRecency(opts.Recency)
	allowedDomains := normalizeDomainFilterList(opts.AllowedDomains)
	blockedDomains := normalizeDomainFilterList(opts.BlockedDomains)

	fetchCount := count
	if len(allowedDomains) > 0 || len(blockedDomains) > 0 {
		if fetchCount < MaxSearchCount {
			fetchCount = MaxSearchCount
		}
	}

	client := s.clientForSearch(cfg)
	start := time.Now()

	var (
		items []SearchResultItem
		err   error
	)
	switch normalizeProvider(cfg.Provider) {
	case protocol.WebSearchProviderTavily:
		if apiKey == "" {
			return SearchOutput{}, errors.New("tavily api_key is required")
		}
		items, err = searchTavily(ctx, client, cfg.BaseURL, apiKey, query, fetchCount, recency, allowedDomains, blockedDomains)
	case protocol.WebSearchProviderBrave:
		if apiKey == "" {
			return SearchOutput{}, errors.New("brave api_key is required")
		}
		items, err = searchBrave(ctx, client, cfg.BaseURL, apiKey, applyQueryDomainOperators(query, allowedDomains, blockedDomains), fetchCount, recency)
	case protocol.WebSearchProviderSerper:
		if apiKey == "" {
			return SearchOutput{}, errors.New("serper api_key is required")
		}
		items, err = searchSerper(ctx, client, cfg.BaseURL, apiKey, applyQueryDomainOperators(query, allowedDomains, blockedDomains), fetchCount, recency)
	case protocol.WebSearchProviderSearXNG:
		if strings.TrimSpace(cfg.BaseURL) == "" {
			return SearchOutput{}, errors.New("searxng base_url is required")
		}
		items, err = searchSearXNG(ctx, client, cfg.BaseURL, apiKey, applyQueryDomainOperators(query, allowedDomains, blockedDomains), fetchCount, recency)
	default:
		return SearchOutput{}, fmt.Errorf("unsupported search provider %q", cfg.Provider)
	}
	if err != nil {
		return SearchOutput{}, err
	}

	// Sanitize citations before returning/persisting: allow only http/https without embedded credentials,
	// and deterministically enforce allowed_domains / blocked_domains across all providers.
	safeItems := make([]SearchResultItem, 0, len(items))
	for _, item := range items {
		item.URL = strings.TrimSpace(item.URL)
		if !isSafeCitationURL(item.URL) {
			continue
		}
		dom := extractDomain(item.URL)
		if len(allowedDomains) > 0 && !domainMatchesAny(dom, allowedDomains) {
			continue
		}
		if len(blockedDomains) > 0 && domainMatchesAny(dom, blockedDomains) {
			continue
		}
		safeItems = append(safeItems, item)
		if len(safeItems) >= count {
			break
		}
	}
	items = safeItems

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<web_search_results provider=%q query=%q>\n", cfg.Provider, query))
	if len(items) == 0 {
		sb.WriteString("No relevant search results found.\n")
	} else {
		sb.WriteString("Synthesize these search results naturally into your reply. Do NOT output [1]/[2] citation markers or append a reference websites list unless the user explicitly asks for links or sources. Use the URLs below only for web_fetch or when the user explicitly requests links.\n\n")
	}
	for i := range items {
		item := &items[i]
		item.Title = cleanSingleLine(item.Title)
		item.URL = strings.TrimSpace(item.URL)
		item.Snippet = cleanSnippet(item.Snippet, 420)
		item.PublishedAt = cleanSingleLine(item.PublishedAt)
		if item.Domain == "" {
			item.Domain = extractDomain(item.URL)
		}
		if item.Title == "" {
			item.Title = item.Domain
		}
		header := fmt.Sprintf("- %s | %s", item.Title, item.Domain)
		if item.PublishedAt != "" {
			header += " | " + item.PublishedAt
		}
		sb.WriteString(header + "\n")
		sb.WriteString("URL: " + item.URL + "\n")
		if item.Snippet != "" {
			sb.WriteString("Snippet: " + item.Snippet + "\n")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("</web_search_results>")

	return SearchOutput{
		Query:     query,
		Provider:  string(cfg.Provider),
		Results:   items,
		Citations: nil,
		Formatted: sb.String(),
		LatencyMs: time.Since(start).Milliseconds(),
	}, nil
}

func searchTavily(ctx context.Context, client *http.Client, baseURL, apiKey, query string, count int, recency string, allowedDomains, blockedDomains []string) ([]SearchResultItem, error) {
	endpoint := "https://api.tavily.com/search"
	if strings.TrimSpace(baseURL) != "" {
		b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
		if strings.HasSuffix(b, "/search") {
			endpoint = b
		} else {
			endpoint = b + "/search"
		}
	}
	bodyMap := map[string]any{
		"api_key":        apiKey,
		"query":          query,
		"max_results":    count,
		"search_depth":   "basic",
		"include_answer": false,
	}
	if recency != "" {
		bodyMap["time_range"] = recency
	}
	if len(allowedDomains) > 0 {
		bodyMap["include_domains"] = allowedDomains
	}
	if len(blockedDomains) > 0 {
		bodyMap["exclude_domains"] = blockedDomains
	}
	payload, _ := json.Marshal(bodyMap)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	body, err := doSearchRequest(client, req, "tavily")
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Results []struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			PublishedDate string `json:"published_date"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("tavily response parse error: %w", err)
	}
	out := make([]SearchResultItem, 0, len(parsed.Results))
	for _, r := range parsed.Results {
		if strings.TrimSpace(r.URL) == "" {
			continue
		}
		out = append(out, SearchResultItem{
			Title:       r.Title,
			URL:         r.URL,
			Domain:      extractDomain(r.URL),
			Snippet:     r.Content,
			PublishedAt: r.PublishedDate,
		})
	}
	return out, nil
}

func searchBrave(ctx context.Context, client *http.Client, baseURL, apiKey, query string, count int, recency string) ([]SearchResultItem, error) {
	endpoint := "https://api.search.brave.com/res/v1/web/search"
	if strings.TrimSpace(baseURL) != "" {
		b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
		if strings.HasSuffix(b, "/web/search") {
			endpoint = b
		} else {
			endpoint = b + "/res/v1/web/search"
		}
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("count", strconv.Itoa(count))
	switch recency {
	case "day":
		q.Set("freshness", "pd")
	case "week":
		q.Set("freshness", "pw")
	case "month":
		q.Set("freshness", "pm")
	case "year":
		q.Set("freshness", "py")
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", apiKey)

	body, err := doSearchRequest(client, req, "brave")
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
				PageAge     string `json:"page_age"`
				Age         string `json:"age"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("brave response parse error: %w", err)
	}
	out := make([]SearchResultItem, 0, len(parsed.Web.Results))
	for _, r := range parsed.Web.Results {
		if strings.TrimSpace(r.URL) == "" {
			continue
		}
		pub := strings.TrimSpace(r.PageAge)
		if pub == "" {
			pub = strings.TrimSpace(r.Age)
		}
		out = append(out, SearchResultItem{
			Title:       r.Title,
			URL:         r.URL,
			Domain:      extractDomain(r.URL),
			Snippet:     r.Description,
			PublishedAt: pub,
		})
	}
	return out, nil
}

func searchSerper(ctx context.Context, client *http.Client, baseURL, apiKey, query string, count int, recency string) ([]SearchResultItem, error) {
	endpoint := "https://google.serper.dev/search"
	if strings.TrimSpace(baseURL) != "" {
		b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
		if strings.HasSuffix(b, "/search") {
			endpoint = b
		} else {
			endpoint = b + "/search"
		}
	}
	bodyMap := map[string]any{
		"q":   query,
		"num": count,
	}
	switch recency {
	case "day":
		bodyMap["tbs"] = "qdr:d"
	case "week":
		bodyMap["tbs"] = "qdr:w"
	case "month":
		bodyMap["tbs"] = "qdr:m"
	case "year":
		bodyMap["tbs"] = "qdr:y"
	}
	payload, _ := json.Marshal(bodyMap)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-API-KEY", apiKey)

	body, err := doSearchRequest(client, req, "serper")
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Organic []struct {
			Title   string `json:"title"`
			Link    string `json:"link"`
			Snippet string `json:"snippet"`
			Date    string `json:"date"`
		} `json:"organic"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("serper response parse error: %w", err)
	}
	out := make([]SearchResultItem, 0, len(parsed.Organic))
	for _, r := range parsed.Organic {
		if strings.TrimSpace(r.Link) == "" {
			continue
		}
		out = append(out, SearchResultItem{
			Title:       r.Title,
			URL:         r.Link,
			Domain:      extractDomain(r.Link),
			Snippet:     r.Snippet,
			PublishedAt: r.Date,
		})
	}
	return out, nil
}

func searchSearXNG(ctx context.Context, client *http.Client, baseURL, apiKey, query string, count int, recency string) ([]SearchResultItem, error) {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	endpoint := b + "/search"
	if strings.HasSuffix(b, "/search") {
		endpoint = b
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("format", "json")
	q.Set("q", query)
	if recency != "" {
		q.Set("time_range", recency)
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	body, err := doSearchRequest(client, req, "searxng")
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Results []struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			PublishedDate string `json:"publishedDate"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("searxng response parse error: %w", err)
	}
	out := make([]SearchResultItem, 0, len(parsed.Results))
	for _, r := range parsed.Results {
		if strings.TrimSpace(r.URL) == "" {
			continue
		}
		out = append(out, SearchResultItem{
			Title:       r.Title,
			URL:         r.URL,
			Domain:      extractDomain(r.URL),
			Snippet:     r.Content,
			PublishedAt: r.PublishedDate,
		})
		if len(out) >= count {
			break
		}
	}
	return out, nil
}

func doSearchRequest(client *http.Client, req *http.Request, provider string) ([]byte, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s search request failed: %w", provider, err)
	}
	defer resp.Body.Close()

	body, err := ssrfguard.ReadLimitedBody(resp.Body, maxSearchRespBytes)
	if err != nil {
		return nil, fmt.Errorf("%s search read body: %w", provider, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 240 {
			msg = msg[:240]
		}
		return nil, fmt.Errorf("%s search returned HTTP %d: %s", provider, resp.StatusCode, msg)
	}
	return body, nil
}

func extractDomain(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return strings.TrimPrefix(host, "www.")
}

func normalizeDomainFilterList(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		d := normalizeDomainFilterEntry(entry)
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

func normalizeDomainFilterEntry(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && strings.TrimSpace(u.Hostname()) != "" {
			s = strings.ToLower(strings.TrimSpace(u.Hostname()))
		}
	}
	if idx := strings.IndexAny(s, "/?#"); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.IndexByte(s, ':'); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimPrefix(s, "*.")
	s = strings.TrimPrefix(s, ".")
	s = strings.TrimPrefix(s, "www.")
	s = strings.TrimSuffix(s, ".")
	if s == "" || !strings.Contains(s, ".") || strings.ContainsAny(s, " \t\r\n") {
		return ""
	}
	return s
}

func domainMatchesAny(domain string, patterns []string) bool {
	dom := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), "www.")
	if dom == "" {
		return false
	}
	for _, p := range patterns {
		if dom == p || strings.HasSuffix(dom, "."+p) {
			return true
		}
	}
	return false
}

func applyQueryDomainOperators(query string, allowed, blocked []string) string {
	q := strings.TrimSpace(query)
	if len(allowed) > 0 && !strings.Contains(strings.ToLower(q), "site:") {
		if len(allowed) == 1 {
			q += " site:" + allowed[0]
		} else {
			limit := len(allowed)
			if limit > 5 {
				limit = 5
			}
			parts := make([]string, 0, limit)
			for _, d := range allowed[:limit] {
				parts = append(parts, "site:"+d)
			}
			q += " (" + strings.Join(parts, " OR ") + ")"
		}
	}
	if len(blocked) > 0 {
		limit := len(blocked)
		if limit > 5 {
			limit = 5
		}
		for _, d := range blocked[:limit] {
			q += " -site:" + d
		}
	}
	return q
}

func cleanSingleLine(s string) string {
	fields := strings.Fields(s)
	return strings.Join(fields, " ")
}

func cleanSnippet(s string, maxRunes int) string {
	s = cleanSingleLine(s)
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

// DrainAndClose is a small helper to discard remaining unread body bytes cleanly.
func drainAndClose(rc io.ReadCloser) {
	if rc == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(rc, 4096))
	_ = rc.Close()
}
