package webtools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"golang.org/x/net/html"
)

const (
	MaxFetchBytes         = 5 << 20 // 5 MiB hard cap
	MaxFetchExtractRunes  = 120000  // 120K rune cap before outer 30K 30/70 + OverflowStore pipeline
	DefaultFetchTimeout   = 15 * time.Second
	DefaultFetchRedirects = 5
	FocusThresholdRunes   = 15000
)

var (
	ErrUnsupportedContentType = errors.New("unsupported content type for web_fetch")
)

// HTTPStatusError wraps a non-2xx HTTP status from web_fetch while preserving the exact error text.
type HTTPStatusError struct {
	StatusCode int
	Message    string
}

func (e *HTTPStatusError) Error() string {
	return e.Message
}

type FetchOutput struct {
	URL         string `json:"url"`
	FinalURL    string `json:"final_url"`
	Title       string `json:"title,omitempty"`
	ContentType string `json:"content_type"`
	Content     string `json:"content"`
	Truncated   bool   `json:"truncated,omitempty"`
	SPADetected bool   `json:"spa_detected,omitempty"`
	BytesRead   int    `json:"bytes_read"`
	LatencyMs   int64  `json:"latency_ms"`
}

func (s *Service) clientForFetch() *http.Client {
	if s.fetchHTTPClient != nil {
		return s.fetchHTTPClient
	}
	return ssrfguard.NewRedirectSafeHTTPClient(ssrfguard.RedirectSafeOptions{
		Options: ssrfguard.Options{
			AllowPrivate:            false,
			AllowInsecureHTTP:       true,
			AllowFakeIPBenchmarkNet: s.ssrfAllowFakeIP,
			DisableProxy:            !s.webFetchUseProxy,
			Timeout:                 DefaultFetchTimeout,
		},
		MaxRedirects: DefaultFetchRedirects,
	})
}

func (s *Service) Fetch(ctx context.Context, rawURL, focus string, model store.Model) (FetchOutput, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return FetchOutput{}, errors.New("url is required")
	}
	focus = strings.TrimSpace(focus)

	client := s.clientForFetch()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return FetchOutput{}, fmt.Errorf("invalid url: %w", err)
	}
	req.Header.Set("User-Agent", "FairyBot/2.4 (+https://fairy.local)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain,text/markdown,application/json;q=0.9,*/*;q=0.5")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return FetchOutput{}, fmt.Errorf("web_fetch request failed: %w", err)
	}
	defer drainAndClose(resp.Body)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return FetchOutput{}, &HTTPStatusError{
				StatusCode: resp.StatusCode,
				Message:    fmt.Sprintf("web_fetch returned HTTP %d (target site blocked automated fetching, enabled bot protection, or requires login; try web_search for other public sources or ask the user to share the page content)", resp.StatusCode),
			}
		case http.StatusTooManyRequests:
			return FetchOutput{}, &HTTPStatusError{
				StatusCode: resp.StatusCode,
				Message:    "web_fetch returned HTTP 429 (rate-limited by target site; retry later or use web_search for alternative public sources)",
			}
		case http.StatusServiceUnavailable:
			return FetchOutput{}, &HTTPStatusError{
				StatusCode: resp.StatusCode,
				Message:    "web_fetch returned HTTP 503 (target site is temporarily unavailable or behind a verification challenge; try web_search for alternative sources)",
			}
		default:
			return FetchOutput{}, &HTTPStatusError{
				StatusCode: resp.StatusCode,
				Message:    fmt.Sprintf("web_fetch returned HTTP %d", resp.StatusCode),
			}
		}
	}

	mediaType := parseMediaType(resp.Header.Get("Content-Type"))
	if !isAllowedFetchMediaType(mediaType) {
		return FetchOutput{}, fmt.Errorf("%w: %s", ErrUnsupportedContentType, mediaType)
	}

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, MaxFetchBytes+1))
	if err != nil {
		return FetchOutput{}, fmt.Errorf("web_fetch read failed: %w", err)
	}
	truncated := false
	if len(rawBody) > MaxFetchBytes {
		truncated = true
		rawBody = truncateUTF8Bytes(rawBody[:MaxFetchBytes])
	}

	finalURL := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	var title, text string
	spaDetected := false
	isHTML := mediaType == "" || mediaType == "text/html" || mediaType == "application/xhtml+xml"
	switch {
	case isHTML:
		title, text = ExtractHTMLToMarkdown(rawBody, finalURL)
		if len(rawBody) > 2048 && utf8.RuneCountInString(strings.TrimSpace(text)) < 80 {
			spaDetected = true
			spaNotice := "[Note: Very little readable text was extracted from this page; it may be a JavaScript-rendered SPA or require login. Consider using web_search for public alternatives or asking the user to paste the page content.]"
			if strings.TrimSpace(text) == "" {
				text = spaNotice
			} else {
				text = text + "\n\n" + spaNotice
			}
		}
	default:
		text = strings.TrimSpace(string(rawBody))
	}

	if focus != "" && s.focusExtractor != nil && len([]rune(text)) > FocusThresholdRunes {
		if extracted, fErr := s.focusExtractor(ctx, model, focus, text); fErr == nil && strings.TrimSpace(extracted) != "" {
			text = strings.TrimSpace(extracted)
		}
	}

	rawTruncated := truncated
	extractTruncated := false
	if runes := []rune(text); len(runes) > MaxFetchExtractRunes {
		text = string(runes[:MaxFetchExtractRunes])
		truncated = true
		extractTruncated = true
	}

	var wrapped strings.Builder
	wrapped.WriteString(fmt.Sprintf("<web_page url=%q", finalURL))
	if title != "" {
		wrapped.WriteString(fmt.Sprintf(" title=%q", title))
	}
	wrapped.WriteString(">\n")
	if title != "" {
		wrapped.WriteString("# " + title + "\n\n")
	}
	wrapped.WriteString(text)
	if rawTruncated {
		wrapped.WriteString("\n\n[Content truncated: raw response body exceeded the 5 MiB safety limit]")
	}
	if extractTruncated {
		wrapped.WriteString("\n\n[Content truncated: extracted text exceeded the 120,000-char safety limit]")
	}
	wrapped.WriteString("\n</web_page>")

	return FetchOutput{
		URL:         rawURL,
		FinalURL:    finalURL,
		Title:       title,
		ContentType: mediaType,
		Content:     wrapped.String(),
		Truncated:   truncated,
		SPADetected: spaDetected,
		BytesRead:   len(rawBody),
		LatencyMs:   time.Since(start).Milliseconds(),
	}, nil
}

func parseMediaType(headerVal string) string {
	headerVal = strings.TrimSpace(headerVal)
	if headerVal == "" {
		return ""
	}
	mt, _, err := mime.ParseMediaType(headerVal)
	if err != nil {
		parts := strings.Split(headerVal, ";")
		return strings.ToLower(strings.TrimSpace(parts[0]))
	}
	return strings.ToLower(strings.TrimSpace(mt))
}

func isAllowedFetchMediaType(mt string) bool {
	if mt == "" {
		return true
	}
	if strings.HasPrefix(mt, "text/") {
		return true
	}
	switch mt {
	case "application/xhtml+xml", "application/json", "application/xml", "application/rss+xml", "application/atom+xml":
		return true
	default:
		return false
	}
}

// truncateUTF8Bytes trims at most 3 trailing incomplete UTF-8 continuation bytes
// at the boundary of a byte-capped response in O(1) time without scanning the entire buffer.
func truncateUTF8Bytes(b []byte) []byte {
	n := len(b)
	if n == 0 {
		return b
	}
	i := n - 1
	for i > 0 && n-i <= 3 && !utf8.RuneStart(b[i]) {
		i--
	}
	if utf8.RuneStart(b[i]) && !utf8.FullRune(b[i:]) {
		return b[:i]
	}
	return b
}

const maxHTMLRenderDepth = 128

var skipHTMLTags = map[string]bool{
	"script":   true,
	"style":    true,
	"noscript": true,
	"svg":      true,
	"nav":      true,
	"footer":   true,
	"aside":    true,
	"iframe":   true,
	"template": true,
	"canvas":   true,
	"form":     true,
	"button":   true,
	"input":    true,
	"select":   true,
	"textarea": true,
	"head":     true,
}

var (
	reFallbackSkipBlocks = regexp.MustCompile(`(?is)<(script|style|noscript)\b[^>]*>.*?</(?:script|style|noscript)>`)
	reFallbackHTMLTags   = regexp.MustCompile(`(?s)<[^>]*>`)
)

func fallbackStripHTML(raw []byte) string {
	s := reFallbackSkipBlocks.ReplaceAllString(string(raw), " ")
	s = reFallbackHTMLTags.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	cleaned := normalizeMarkdownWhitespace(s)
	const notice = "(Note: page HTML structure was too complex and fell back to plain-text extraction.)"
	if cleaned == "" {
		return notice
	}
	return cleaned + "\n\n" + notice
}

// ExtractHTMLToMarkdown parses HTML using golang.org/x/net/html, removes boilerplate/scripts/nav/footer,
// and converts primary content into clean readable Markdown.
func ExtractHTMLToMarkdown(raw []byte, pageURL string) (string, string) {
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return "", fallbackStripHTML(raw)
	}

	baseURL, _ := url.Parse(pageURL)
	title := cleanSingleLine(findHTMLTitle(doc))

	// Prefer <article> or <main> when it holds meaningful text; otherwise fall back to <body> or doc.
	root := findPreferredContentRoot(doc)
	if root == nil {
		root = doc
	}

	var sb strings.Builder
	renderHTMLNode(&sb, root, baseURL, false, 0)
	cleaned := normalizeMarkdownWhitespace(sb.String())

	// If <article>/<main> yielded very little content, retry with full <body>.
	if len([]rune(cleaned)) < 120 {
		if body := findFirstElement(doc, "body"); body != nil && body != root {
			sb.Reset()
			renderHTMLNode(&sb, body, baseURL, false, 0)
			alt := normalizeMarkdownWhitespace(sb.String())
			if len([]rune(alt)) > len([]rune(cleaned)) {
				cleaned = alt
			}
		}
	}

	return title, cleaned
}

func findHTMLTitle(n *html.Node) string {
	return findHTMLTitleDepth(n, 0)
}

func findHTMLTitleDepth(n *html.Node, depth int) string {
	if n == nil || depth >= maxHTMLRenderDepth {
		return ""
	}
	if n.Type == html.ElementNode && strings.EqualFold(n.Data, "title") {
		return collectPlainTextDepth(n, depth)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if t := findHTMLTitleDepth(c, depth+1); t != "" {
			return t
		}
	}
	return ""
}

func findFirstElement(n *html.Node, tag string) *html.Node {
	return findFirstElementDepth(n, tag, 0)
}

func findFirstElementDepth(n *html.Node, tag string, depth int) *html.Node {
	if n == nil || depth >= maxHTMLRenderDepth {
		return nil
	}
	if n.Type == html.ElementNode && strings.EqualFold(n.Data, tag) {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findFirstElementDepth(c, tag, depth+1); found != nil {
			return found
		}
	}
	return nil
}

func findPreferredContentRoot(doc *html.Node) *html.Node {
	if art := findFirstElement(doc, "article"); art != nil {
		return art
	}
	if main := findFirstElement(doc, "main"); main != nil {
		return main
	}
	return findFirstElement(doc, "body")
}

func collectPlainText(n *html.Node) string {
	return collectPlainTextDepth(n, 0)
}

func collectPlainTextDepth(n *html.Node, depth int) string {
	if n == nil || depth >= maxHTMLRenderDepth {
		return ""
	}
	if n.Type == html.TextNode {
		return n.Data
	}
	if n.Type == html.ElementNode && skipHTMLTags[strings.ToLower(n.Data)] {
		return ""
	}
	var sb strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		sb.WriteString(collectPlainTextDepth(c, depth+1))
	}
	return sb.String()
}

func renderHTMLNode(sb *strings.Builder, n *html.Node, baseURL *url.URL, inPre bool, depth int) {
	if n == nil || depth >= maxHTMLRenderDepth {
		return
	}
	switch n.Type {
	case html.TextNode:
		if inPre {
			sb.WriteString(n.Data)
		} else {
			text := collapseInlineSpaces(n.Data)
			if text != "" {
				sb.WriteString(text)
			}
		}
		return
	case html.ElementNode:
		tag := strings.ToLower(n.Data)
		if skipHTMLTags[tag] {
			return
		}
		switch tag {
		case "h1", "h2", "h3", "h4", "h5", "h6":
			level := int(tag[1] - '0')
			sb.WriteString("\n\n" + strings.Repeat("#", level) + " ")
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				renderHTMLNode(sb, c, baseURL, false, depth+1)
			}
			sb.WriteString("\n\n")
			return
		case "p", "div", "section", "article", "header":
			sb.WriteString("\n\n")
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				renderHTMLNode(sb, c, baseURL, false, depth+1)
			}
			sb.WriteString("\n\n")
			return
		case "br":
			sb.WriteString("\n")
			return
		case "hr":
			sb.WriteString("\n\n---\n\n")
			return
		case "li":
			sb.WriteString("\n- ")
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				renderHTMLNode(sb, c, baseURL, false, depth+1)
			}
			return
		case "blockquote":
			inner := strings.TrimSpace(collectRendered(n, baseURL, false, depth+1))
			if inner != "" {
				sb.WriteString("\n\n")
				for _, line := range strings.Split(inner, "\n") {
					sb.WriteString("> " + line + "\n")
				}
				sb.WriteString("\n")
			}
			return
		case "pre":
			code := strings.Trim(collectPlainTextDepth(n, depth+1), "\r\n")
			if code != "" {
				sb.WriteString("\n\n```\n" + code + "\n```\n\n")
			}
			return
		case "code":
			if !inPre {
				text := cleanSingleLine(collectPlainTextDepth(n, depth+1))
				if text != "" {
					sb.WriteString("`" + text + "`")
				}
				return
			}
		case "a":
			href := getAttr(n, "href")
			label := cleanSingleLine(collectRendered(n, baseURL, false, depth+1))
			if label == "" {
				return
			}
			resolved := resolveLink(baseURL, href)
			if resolved != "" && resolved != label {
				sb.WriteString("[" + label + "](" + resolved + ")")
			} else {
				sb.WriteString(label)
			}
			return
		case "tr":
			var cells []string
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == html.ElementNode && (strings.EqualFold(c.Data, "td") || strings.EqualFold(c.Data, "th")) {
					cells = append(cells, cleanSingleLine(collectRendered(c, baseURL, false, depth+1)))
				}
			}
			if len(cells) > 0 {
				sb.WriteString("\n| " + strings.Join(cells, " | ") + " |")
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			renderHTMLNode(sb, c, baseURL, inPre, depth+1)
		}
	default:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			renderHTMLNode(sb, c, baseURL, inPre, depth+1)
		}
	}
}

func collectRendered(n *html.Node, baseURL *url.URL, inPre bool, depth int) string {
	if n == nil || depth >= maxHTMLRenderDepth {
		return ""
	}
	var sb strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		renderHTMLNode(&sb, c, baseURL, inPre, depth+1)
	}
	return sb.String()
}

func getAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return strings.TrimSpace(a.Val)
		}
	}
	return ""
}

func resolveLink(baseURL *url.URL, href string) string {
	href = strings.TrimSpace(href)
	if href == "" || strings.HasPrefix(href, "#") || strings.HasPrefix(strings.ToLower(href), "javascript:") {
		return ""
	}
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	if baseURL != nil {
		u = baseURL.ResolveReference(u)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	return u.String()
}

func collapseInlineSpaces(s string) string {
	if s == "" {
		return ""
	}
	var sb strings.Builder
	prevSpace := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			if !prevSpace {
				sb.WriteByte(' ')
				prevSpace = true
			}
		} else {
			sb.WriteRune(r)
			prevSpace = false
		}
	}
	return sb.String()
}

func normalizeMarkdownWhitespace(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blankRun := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			blankRun++
			if blankRun <= 1 && len(out) > 0 {
				out = append(out, "")
			}
			continue
		}
		blankRun = 0
		out = append(out, trimmed)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
