package webtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
)

const (
	MaxFetchBytes                = 5 << 20 // 5 MiB safety cap for Exa /contents response JSON
	MaxFetchExtractRunes         = 120000  // 120K rune cap before outer 30K 30/70 + OverflowStore pipeline
	DefaultFetchExaMaxCharacters = 100000  // Exa /contents text.maxCharacters budget aligned with overflow pipeline
	DefaultFetchMaxAgeHours      = 24
	DefaultFetchTimeout          = 15 * time.Second
	FocusThresholdRunes          = 15000
	minReadableFetchRunes        = 80
)

var (
	ErrWebFetchNotConfigured = errors.New("web_fetch is not configured: configure Exa API key in Web Search settings")
)

// HTTPStatusError wraps a crawl/HTTP status failure from web_fetch while preserving
// both the HTTP status code and any Exa /contents statuses[].error.tag.
type HTTPStatusError struct {
	StatusCode  int
	ExaErrorTag string
	Message     string
}

func (e *HTTPStatusError) Error() string {
	return e.Message
}

type FetchOutput struct {
	URL           string `json:"url"`
	FinalURL      string `json:"final_url"`
	Title         string `json:"title,omitempty"`
	Author        string `json:"author,omitempty"`
	PublishedDate string `json:"published_date,omitempty"`
	ContentType   string `json:"content_type"`
	Content       string `json:"content"`
	Truncated     bool   `json:"truncated,omitempty"`
	SPADetected   bool   `json:"spa_detected,omitempty"`
	BytesRead     int    `json:"bytes_read"`
	LatencyMs     int64  `json:"latency_ms"`
}

// Exa /contents wire structs using the latest top-level parameters
// (never sends deprecated livecrawl alongside maxAgeHours).
type exaContentsEndpointRequest struct {
	URLs        []string               `json:"urls"`
	Text        *exaContentsTextOption `json:"text,omitempty"`
	MaxAgeHours *int                   `json:"maxAgeHours,omitempty"`
}

type exaContentsTextOption struct {
	MaxCharacters int `json:"maxCharacters,omitempty"`
}

type exaContentsResponse struct {
	Results  []exaContentsResult `json:"results"`
	Statuses []exaContentsStatus `json:"statuses"`
}

type exaContentsResult struct {
	ID            string `json:"id"`
	URL           string `json:"url"`
	Title         string `json:"title"`
	Author        string `json:"author"`
	PublishedDate string `json:"publishedDate"`
	Text          string `json:"text"`
}

type exaContentsStatus struct {
	ID     string                `json:"id"`
	Status string                `json:"status"`
	Source string                `json:"source"`
	Error  *exaContentsStatusErr `json:"error,omitempty"`
}

type exaContentsStatusErr struct {
	Tag            string `json:"tag"`
	HTTPStatusCode int    `json:"httpStatusCode,omitempty"`
}

func (e *exaContentsStatusErr) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		var tag string
		if err := json.Unmarshal(trimmed, &tag); err != nil {
			return err
		}
		e.Tag = strings.TrimSpace(tag)
		return nil
	}
	type alias exaContentsStatusErr
	var obj alias
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	e.Tag = strings.TrimSpace(obj.Tag)
	e.HTTPStatusCode = obj.HTTPStatusCode
	return nil
}

func (s *Service) clientForFetch(cfg StoredWebSearchConfig) *http.Client {
	if s.fetchHTTPClient != nil {
		return s.fetchHTTPClient
	}
	if s.searchHTTPClient != nil {
		return s.searchHTTPClient
	}
	return s.clientForSearch(cfg)
}

func (s *Service) Fetch(ctx context.Context, rawURL, focus string, model store.Model) (FetchOutput, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return FetchOutput{}, errors.New("url is required")
	}
	focus = strings.TrimSpace(focus)

	// Unconditional SSRF pre-check: strictly require public http/https target URL before calling Exa.
	if _, err := ssrfguard.ValidateURL(rawURL, ssrfguard.Options{
		AllowPrivate:            false,
		AllowInsecureHTTP:       true,
		AllowFakeIPBenchmarkNet: s.ssrfAllowFakeIP,
	}); err != nil {
		return FetchOutput{}, err
	}

	cfg, _, err := loadStoredConfig(ctx, s.store)
	if err != nil {
		return FetchOutput{}, err
	}
	if !cfg.isReady(s.secretKey) {
		return FetchOutput{}, ErrWebFetchNotConfigured
	}
	apiKey := strings.TrimSpace(cfg.decryptAPIKey(s.secretKey))
	if apiKey == "" {
		return FetchOutput{}, ErrWebFetchNotConfigured
	}

	endpoint := resolveExaContentsEndpoint(cfg.BaseURL)
	if _, err := ssrfguard.ValidateURL(endpoint, ssrfguard.Options{
		AllowPrivate:            false,
		AllowInsecureHTTP:       false,
		AllowFakeIPBenchmarkNet: s.ssrfAllowFakeIP,
	}); err != nil {
		return FetchOutput{}, err
	}

	maxAgeHours := DefaultFetchMaxAgeHours
	if cfg.MaxAgeHours >= 0 {
		maxAgeHours = cfg.MaxAgeHours
	}
	payload := exaContentsEndpointRequest{
		URLs: []string{rawURL},
		Text: &exaContentsTextOption{
			MaxCharacters: DefaultFetchExaMaxCharacters,
		},
		MaxAgeHours: &maxAgeHours,
	}

	timeout := time.Duration(clampTimeoutSeconds(cfg.TimeoutSeconds)) * time.Second
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	rawReq, err := json.Marshal(payload)
	if err != nil {
		return FetchOutput{}, err
	}

	httpReq, err := http.NewRequestWithContext(runCtx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return FetchOutput{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("x-api-key", apiKey)

	start := time.Now()
	client := s.clientForFetch(cfg)
	body, err := doExaRequestWithLimit(client, httpReq, apiKey, MaxFetchBytes, "exa contents")
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return FetchOutput{}, formatExaContentsRequestError(err)
	}

	var parsed exaContentsResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return FetchOutput{}, fmt.Errorf("exa contents response parse error: %w", err)
	}

	errStatus := findExaContentsErrorStatus(parsed.Statuses)

	if len(parsed.Results) == 0 {
		if errStatus != nil {
			return FetchOutput{}, mapExaCrawlStatusError(*errStatus)
		}
		spaNotice := "[Note: Very little readable text was extracted from this page; it may be a JavaScript-rendered SPA or require login. Consider using web_search for public alternatives or asking the user to paste the page content.]"
		wrapped := formatWebPageOutput(rawURL, "", "", "", spaNotice, false)
		return FetchOutput{
			URL:         rawURL,
			FinalURL:    rawURL,
			ContentType: "text/markdown",
			Content:     wrapped,
			SPADetected: true,
			BytesRead:   len(body),
			LatencyMs:   latency,
		}, nil
	}

	item := parsed.Results[0]
	text := strings.TrimSpace(item.Text)
	if text == "" && errStatus != nil {
		return FetchOutput{}, mapExaCrawlStatusError(*errStatus)
	}

	finalURL := rawURL
	if cand := strings.TrimSpace(item.URL); isSafeCitationURL(cand) {
		finalURL = cand
	}
	title := cleanSingleLine(item.Title)
	author := cleanSingleLine(item.Author)
	publishedDate := strings.TrimSpace(item.PublishedDate)

	spaDetected := false
	if utf8.RuneCountInString(text) < minReadableFetchRunes {
		spaDetected = true
		spaNotice := "[Note: Very little readable text was extracted from this page; it may be a JavaScript-rendered SPA or require login. Consider using web_search for public alternatives or asking the user to paste the page content.]"
		if text == "" {
			text = spaNotice
		} else {
			text = text + "\n\n" + spaNotice
		}
	}

	if focus != "" && s.focusExtractor != nil && len([]rune(text)) > FocusThresholdRunes {
		if extracted, fErr := s.focusExtractor(ctx, model, focus, text); fErr == nil && strings.TrimSpace(extracted) != "" {
			text = strings.TrimSpace(extracted)
		}
	}

	truncated := false
	if runes := []rune(text); len(runes) > MaxFetchExtractRunes {
		text = string(runes[:MaxFetchExtractRunes])
		truncated = true
	}

	wrapped := formatWebPageOutput(finalURL, title, publishedDate, author, text, truncated)

	return FetchOutput{
		URL:           rawURL,
		FinalURL:      finalURL,
		Title:         title,
		Author:        author,
		PublishedDate: publishedDate,
		ContentType:   "text/markdown",
		Content:       wrapped,
		Truncated:     truncated,
		SPADetected:   spaDetected,
		BytesRead:     len(body),
		LatencyMs:     latency,
	}, nil
}

func formatWebPageOutput(finalURL, title, publishedDate, author, text string, extractTruncated bool) string {
	var wrapped strings.Builder
	wrapped.WriteString(fmt.Sprintf("<web_page url=%q", finalURL))
	if title != "" {
		wrapped.WriteString(fmt.Sprintf(" title=%q", title))
	}
	if publishedDate != "" {
		wrapped.WriteString(fmt.Sprintf(" published_date=%q", publishedDate))
	}
	if author != "" {
		wrapped.WriteString(fmt.Sprintf(" author=%q", author))
	}
	wrapped.WriteString(">\n")
	if title != "" {
		wrapped.WriteString("# " + title + "\n\n")
	}
	wrapped.WriteString(text)
	if extractTruncated {
		wrapped.WriteString("\n\n[Content truncated: extracted text exceeded the 120,000-char safety limit]")
	}
	wrapped.WriteString("\n</web_page>")
	return wrapped.String()
}

func findExaContentsErrorStatus(statuses []exaContentsStatus) *exaContentsStatus {
	for i := range statuses {
		st := statuses[i]
		if strings.EqualFold(strings.TrimSpace(st.Status), "error") {
			return &st
		}
		if st.Error != nil && (strings.TrimSpace(st.Error.Tag) != "" || st.Error.HTTPStatusCode >= 400) {
			return &st
		}
	}
	return nil
}

func mapExaCrawlStatusError(st exaContentsStatus) error {
	var tag string
	var code int
	if st.Error != nil {
		tag = strings.ToUpper(strings.TrimSpace(st.Error.Tag))
		code = st.Error.HTTPStatusCode
	}
	switch tag {
	case "CRAWL_HTTP_401":
		if code == 0 {
			code = http.StatusUnauthorized
		}
		return &HTTPStatusError{
			StatusCode:  code,
			ExaErrorTag: tag,
			Message:     "web_fetch returned HTTP 401 (CRAWL_HTTP_401: target site requires authentication; try web_search for public sources or ask the user to share the page content)",
		}
	case "CRAWL_HTTP_403":
		if code == 0 {
			code = http.StatusForbidden
		}
		return &HTTPStatusError{
			StatusCode:  code,
			ExaErrorTag: tag,
			Message:     "web_fetch returned HTTP 403 (CRAWL_HTTP_403: target site blocked automated fetching, enabled bot protection, or requires login; try web_search for other public sources or ask the user to share the page content)",
		}
	case "CRAWL_HTTP_429":
		if code == 0 {
			code = http.StatusTooManyRequests
		}
		return &HTTPStatusError{
			StatusCode:  code,
			ExaErrorTag: tag,
			Message:     "web_fetch returned HTTP 429 (CRAWL_HTTP_429: rate-limited by target site; retry later or use web_search for alternative public sources)",
		}
	case "CRAWL_HTTP_503":
		if code == 0 {
			code = http.StatusServiceUnavailable
		}
		return &HTTPStatusError{
			StatusCode:  code,
			ExaErrorTag: tag,
			Message:     "web_fetch returned HTTP 503 (CRAWL_HTTP_503: target site is temporarily unavailable or behind a verification challenge; try web_search for alternative sources)",
		}
	case "CRAWL_TIMEOUT", "CRAWL_LIVECRAWL_TIMEOUT":
		if code == 0 {
			code = http.StatusGatewayTimeout
		}
		return &HTTPStatusError{
			StatusCode:  code,
			ExaErrorTag: tag,
			Message:     fmt.Sprintf("web_fetch timed out while crawling target page (%s; retry later or use web_search for alternative public sources)", tag),
		}
	case "CRAWL_NOT_FOUND", "CRAWL_HTTP_404":
		if code == 0 {
			code = http.StatusNotFound
		}
		return &HTTPStatusError{
			StatusCode:  code,
			ExaErrorTag: tag,
			Message:     fmt.Sprintf("web_fetch could not find the target page (%s, HTTP %d; check the URL or use web_search to locate the page)", tag, code),
		}
	default:
		if code == 0 {
			code = http.StatusBadGateway
		}
		if tag != "" {
			return &HTTPStatusError{
				StatusCode:  code,
				ExaErrorTag: tag,
				Message:     fmt.Sprintf("web_fetch crawl failed (%s, HTTP %d; try web_search for alternative public sources)", tag, code),
			}
		}
		return &HTTPStatusError{
			StatusCode: code,
			Message:    fmt.Sprintf("web_fetch crawl failed with status %q (HTTP %d; try web_search for alternative public sources)", strings.TrimSpace(st.Status), code),
		}
	}
}

func formatExaContentsRequestError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ssrfguard.ErrSSRFBlocked) || errors.Is(err, ssrfguard.ErrRedirectDisallowed) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var httpErr *exaHTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.StatusCode {
		case http.StatusUnauthorized:
			return fmt.Errorf("web_fetch Exa API authentication failed (HTTP 401): check Exa API key in Web Search settings")
		case http.StatusForbidden:
			return fmt.Errorf("web_fetch Exa API access denied (HTTP 403): check Exa API key permissions")
		case http.StatusTooManyRequests:
			return fmt.Errorf("web_fetch Exa API rate-limited or quota exceeded (HTTP 429): retry later")
		default:
			if httpErr.StatusCode >= 500 {
				return fmt.Errorf("web_fetch Exa upstream service error (HTTP %d): retry later", httpErr.StatusCode)
			}
			return fmt.Errorf("web_fetch Exa API returned HTTP %d", httpErr.StatusCode)
		}
	}
	return err
}
