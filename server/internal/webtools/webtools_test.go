package webtools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestWebSearchFourAdaptersAndAdminConfig(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	secretKey := "test-master-secret-key-for-webtools-32b"

	// Mock HTTP servers for all 4 providers.
	tavilySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/search" {
			t.Errorf("tavily unexpected %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["api_key"] != "tvly-secret-123" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{
					"title":          "Go 1.24 Release Notes",
					"url":            "https://go.dev/doc/go1.24",
					"content":        "Go 1.24 introduces generic type aliases and Swiss Tables.",
					"published_date": "2025-02-11",
				},
			},
		})
	}))
	defer tavilySrv.Close()

	braveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Subscription-Token") != "brv-key-456" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"web": map[string]any{
				"results": []map[string]any{
					{
						"title":       "Brave Result",
						"url":         "https://example.org/brave",
						"description": "Brave search snippet",
						"page_age":    "2026-01-01",
					},
				},
			},
		})
	}))
	defer braveSrv.Close()

	serperSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-KEY") != "srp-key-789" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"organic": []map[string]any{
				{
					"title":   "Serper Result",
					"link":    "https://docs.example.com/serper",
					"snippet": "Serper organic snippet",
					"date":    "2 days ago",
				},
			},
		})
	}))
	defer serperSrv.Close()

	searxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("format") != "json" {
			http.Error(w, "missing format=json", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{
					"title":         "SearXNG Self-Hosted Result",
					"url":           "https://wiki.example.net/searx",
					"content":       "Local container searxng snippet",
					"publishedDate": "2026-03-01",
				},
			},
		})
	}))
	defer searxSrv.Close()

	// 1. Default unconfigured state hides web_search.
	svc := NewService(st, secretKey, WithSearchHTTPClient(tavilySrv.Client()))
	if svc.IsConfigured(ctx) {
		t.Fatalf("expected unconfigured web_search by default")
	}
	if _, err := svc.Search(ctx, "hello", 5); !errors.Is(err, ErrWebSearchNotConfigured) {
		t.Fatalf("expected ErrWebSearchNotConfigured, got %v", err)
	}

	// 2. Tavily update + encrypted storage + masked DTO + Search + TestSearch.
	cfgDTO, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProviderTavily,
		BaseURL:  tavilySrv.URL,
		APIKey:   "tvly-secret-123",
	})
	if err != nil {
		t.Fatalf("update tavily config: %v", err)
	}
	if !cfgDTO.Enabled || !cfgDTO.HasAPIKey || cfgDTO.APIKeyMasked == "tvly-secret-123" {
		t.Fatalf("unexpected tavily dto: %+v", cfgDTO)
	}
	rec, ok, _ := st.GetSetting(ctx, SettingKeyWebSearchConfig)
	if !ok || !strings.Contains(string(rec.ValueJSON), `"enc:v1:`) || strings.Contains(string(rec.ValueJSON), "tvly-secret-123") {
		t.Fatalf("expected encrypted api key in system_settings, got %s", string(rec.ValueJSON))
	}
	if !svc.IsConfigured(ctx) {
		t.Fatalf("expected IsConfigured=true after tavily config")
	}
	out, err := svc.Search(ctx, "go 1.24", 5)
	if err != nil {
		t.Fatalf("tavily search: %v", err)
	}
	if len(out.Citations) != 0 {
		t.Fatalf("expected chat web_search SearchOutput.Citations to be empty, got %+v", out.Citations)
	}
	if len(out.Results) != 1 || out.Results[0].Domain != "go.dev" || out.Results[0].URL != "https://go.dev/doc/go1.24" {
		t.Fatalf("unexpected tavily results: %+v", out.Results)
	}
	if !strings.Contains(out.Formatted, "- Go 1.24 Release Notes | go.dev") || !strings.Contains(out.Formatted, "URL: https://go.dev/doc/go1.24") {
		t.Fatalf("expected clean non-numbered formatting with URL preserved, got:\n%s", out.Formatted)
	}
	if strings.Contains(out.Formatted, "[1] Go 1.24") || strings.Contains(out.Formatted, "Cite sources inline") {
		t.Fatalf("formatted search output must not contain numbered citation cues:\n%s", out.Formatted)
	}
	if !strings.Contains(out.Formatted, "Synthesize these search results naturally") {
		t.Fatalf("formatted search output missing natural synthesis guidance:\n%s", out.Formatted)
	}
	testResp, err := svc.TestSearch(ctx, protocol.TestWebSearchRequest{Query: "test"})
	if err != nil || !testResp.OK || testResp.Count != 1 || len(testResp.Citations) != 1 {
		t.Fatalf("expected TestSearch ok with connectivity citations preserved, got %+v err=%v", testResp, err)
	}

	// 3. Brave adapter.
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProviderBrave,
		BaseURL:  braveSrv.URL,
		APIKey:   "brv-key-456",
	}); err != nil {
		t.Fatalf("update brave: %v", err)
	}
	out, err = svc.Search(ctx, "brave query", 3)
	if err != nil || len(out.Citations) != 0 || len(out.Results) != 1 || out.Results[0].Title != "Brave Result" {
		t.Fatalf("unexpected brave search: %+v err=%v", out, err)
	}

	// 4. Serper adapter.
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProviderSerper,
		BaseURL:  serperSrv.URL,
		APIKey:   "srp-key-789",
	}); err != nil {
		t.Fatalf("update serper: %v", err)
	}
	out, err = svc.Search(ctx, "serper query", 3)
	if err != nil || len(out.Citations) != 0 || len(out.Results) != 1 || out.Results[0].Domain != "docs.example.com" {
		t.Fatalf("unexpected serper search: %+v err=%v", out, err)
	}

	// 5. SearXNG adapter WITHOUT custom searchHTTPClient: verifies PM-3 private/loopback allowlist works ONLY for SearXNG!
	realSvc := NewService(st, secretKey)
	if _, err := realSvc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:     true,
		Provider:    protocol.WebSearchProviderSearXNG,
		BaseURL:     searxSrv.URL, // 127.0.0.1 loopback test server
		ClearAPIKey: true,
	}); err != nil {
		t.Fatalf("update searxng: %v", err)
	}
	out, err = realSvc.Search(ctx, "searxng query", 5)
	if err != nil || len(out.Citations) != 0 || len(out.Results) != 1 || out.Results[0].Title != "SearXNG Self-Hosted Result" {
		t.Fatalf("expected PM-3 internal SearXNG to succeed, got %+v err=%v", out, err)
	}
	// Meanwhile web_fetch on the SAME local SearXNG server MUST still be blocked by SSRF!
	if _, err := realSvc.Fetch(ctx, searxSrv.URL, "", store.Model{}); !errors.Is(err, ssrfguard.ErrSSRFBlocked) {
		t.Fatalf("expected web_fetch to still block internal URL even when SearXNG is configured, got %v", err)
	}
}

func TestWebFetchHTMLToMarkdownAnd5MiBCapAndSSRF(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()

	htmlPage := `<!doctype html>
<html>
<head><title>Fairy Architecture</title><style>body{color:red}</style></head>
<body>
<nav><a href="/home">Nav Noise</a></nav>
<main>
  <h1>Core Design</h1>
  <p>Hello <a href="/docs/v2">Fairy v2.4</a> world.</p>
  <script>alert('xss')</script>
  <ul><li>Item One</li><li>Item Two</li></ul>
  <pre><code>fmt.Println("hi")</code></pre>
</main>
<footer>Footer Copyright Noise</footer>
</body>
</html>`

	largeBody := strings.Repeat("A", MaxFetchBytes+2048)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/article":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(htmlPage))
		case "/huge":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(largeBody))
		case "/binary":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte{0x00, 0x01, 0x02})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	svc := NewService(st, "secret", WithFetchHTTPClient(srv.Client()))

	// 1. Clean HTML -> Markdown denoising.
	out, err := svc.Fetch(ctx, srv.URL+"/article", "", store.Model{})
	if err != nil {
		t.Fatalf("fetch article: %v", err)
	}
	if out.Title != "Fairy Architecture" {
		t.Fatalf("unexpected title: %q", out.Title)
	}
	if strings.Contains(out.Content, "Nav Noise") || strings.Contains(out.Content, "Footer Copyright Noise") || strings.Contains(out.Content, "alert('xss')") {
		t.Fatalf("expected nav/footer/script stripped, got:\n%s", out.Content)
	}
	if !strings.Contains(out.Content, "# Core Design") || !strings.Contains(out.Content, "[Fairy v2.4]("+srv.URL+"/docs/v2)") || !strings.Contains(out.Content, "- Item One") {
		t.Fatalf("expected clean markdown output, got:\n%s", out.Content)
	}

	// 2. 5 MiB hard cap truncation.
	hugeOut, err := svc.Fetch(ctx, srv.URL+"/huge", "", store.Model{})
	if err != nil {
		t.Fatalf("fetch huge: %v", err)
	}
	if !hugeOut.Truncated || hugeOut.BytesRead != MaxFetchBytes || !strings.Contains(hugeOut.Content, "超过 5 MiB 安全上限") {
		t.Fatalf("expected 5 MiB truncation, got truncated=%v bytes=%d", hugeOut.Truncated, hugeOut.BytesRead)
	}

	// 3. Binary content type rejected.
	if _, err := svc.Fetch(ctx, srv.URL+"/binary", "", store.Model{}); !errors.Is(err, ErrUnsupportedContentType) {
		t.Fatalf("expected ErrUnsupportedContentType, got %v", err)
	}

	// 4. Default real fetch client rejects loopback/metadata/198.18.0.1.
	strictSvc := NewService(st, "secret")
	for _, blocked := range []string{
		"http://127.0.0.1/secret",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/internal",
		"http://[::1]/local",
		"http://198.18.0.1/fakeip-literal",
		"file:///etc/passwd",
	} {
		if _, err := strictSvc.Fetch(ctx, blocked, "", store.Model{}); !errors.Is(err, ssrfguard.ErrSSRFBlocked) {
			t.Fatalf("expected SSRF block for %s, got %v", blocked, err)
		}
	}

	// 5. OPS-3 Fake-IP mode still blocks literal 198.18.x.x while allowing DNS-resolved 198.18.0.0/15.
	fakeIPSvc := NewService(st, "secret", WithSSRFAllowFakeIPBenchmarkNet(true))
	if _, err := fakeIPSvc.Fetch(ctx, "http://198.18.0.5/literal", "", store.Model{}); !errors.Is(err, ssrfguard.ErrSSRFBlocked) {
		t.Fatalf("expected literal 198.18.0.5 blocked even with FakeIP enabled, got %v", err)
	}
	// Verify ResolveAndCheckHost directly for DNS-resolved 198.18.0.12.
	ips, err := ssrfguard.ResolveAndCheckHost(ctx, "docs.example.com", ssrfguard.Options{
		AllowFakeIPBenchmarkNet: true,
		Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("198.18.0.12")}, nil
		},
	})
	if err != nil || len(ips) != 1 || ips[0].String() != "198.18.0.12" {
		t.Fatalf("expected DNS-resolved 198.18.0.12 allowed under OPS-3, got %v err=%v", ips, err)
	}
}

func TestP1_1_TruncateUTF8Bytes_5MiBWithInvalidByteFastAndSafe(t *testing.T) {
	// Payload > 5 MiB with an invalid UTF-8 byte (0xFF) near the head must NOT degrade to O(N^2)
	// and must NOT shrink down to 4 bytes!
	buf := make([]byte, MaxFetchBytes+4096)
	for i := range buf {
		buf[i] = 'a'
	}
	buf[4] = 0xFF
	buf[MaxFetchBytes-1] = 0xE4 // lead byte of a 3-byte UTF-8 rune split right across the 5 MiB boundary

	start := time.Now()
	out := truncateUTF8Bytes(buf[:MaxFetchBytes])
	elapsed := time.Since(start)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("P1-1: truncateUTF8Bytes took too long (%v), suspected O(N^2) regression", elapsed)
	}
	if len(out) != MaxFetchBytes-1 {
		t.Fatalf("P1-1: expected length %d (dropped only incomplete trailing rune), got %d", MaxFetchBytes-1, len(out))
	}

	// Valid multi-byte Chinese string cut mid-rune must produce valid UTF-8 without trailing garbage.
	zh := []byte("你好世界Fairy")
	cut := truncateUTF8Bytes(zh[:5]) // "你" (3 bytes) + 2 bytes of "好" -> should keep only "你" (3 bytes)
	if !utf8.Valid(cut) || string(cut) != "你" {
		t.Fatalf("expected clean UTF-8 boundary '你', got %q (valid=%v)", string(cut), utf8.Valid(cut))
	}
}

func TestP2_2_WebSearchCitationSanitizationRecencyAndSearXNGIMDSBlock(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	secretKey := "test-master-secret-key-for-webtools-32b"

	var (
		gotTavilyRange string
		gotBraveFresh  string
		gotSerperTbs   string
		gotSearxRange  string
	)

	tavilySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotTavilyRange, _ = body["time_range"].(string)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"title": "Good", "url": "https://go.dev/doc", "content": "valid"},
				{"title": "XSS", "url": "javascript:alert(1)", "content": "bad"},
				{"title": "File", "url": "file:///etc/passwd", "content": "bad"},
				{"title": "UserInfo", "url": "https://user:pass@evil.test/x", "content": "bad"},
			},
		})
	}))
	defer tavilySrv.Close()

	braveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBraveFresh = r.URL.Query().Get("freshness")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"web": map[string]any{"results": []map[string]any{{"title": "Brave", "url": "https://example.org/b", "description": "ok"}}},
		})
	}))
	defer braveSrv.Close()

	serperSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotSerperTbs, _ = body["tbs"].(string)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"organic": []map[string]any{{"title": "Serper", "link": "https://example.com/s", "snippet": "ok"}},
		})
	}))
	defer serperSrv.Close()

	searxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSearxRange = r.URL.Query().Get("time_range")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{{"title": "SearX", "url": "https://example.net/x", "content": "ok"}},
		})
	}))
	defer searxSrv.Close()

	svc := NewService(st, secretKey, WithSearchHTTPClient(tavilySrv.Client()))

	// 1. Tavily: unsafe URLs dropped + recency="week" mapped to time_range="week".
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled: true, Provider: protocol.WebSearchProviderTavily, BaseURL: tavilySrv.URL, APIKey: "k1",
	}); err != nil {
		t.Fatalf("update tavily: %v", err)
	}
	out, err := svc.SearchWithRecency(ctx, "go", 5, "week")
	if err != nil {
		t.Fatalf("tavily search: %v", err)
	}
	if len(out.Citations) != 0 {
		t.Fatalf("P2-2: expected chat web_search Citations empty, got %+v", out.Citations)
	}
	if len(out.Results) != 1 || out.Results[0].URL != "https://go.dev/doc" {
		t.Fatalf("P2-2: expected only safe https result preserved, got %+v", out.Results)
	}
	if strings.Contains(out.Formatted, "javascript:") || strings.Contains(out.Formatted, "file://") || !strings.Contains(out.Formatted, "URL: https://go.dev/doc") {
		t.Fatalf("P2-2: expected unsafe URLs stripped and safe URL preserved in Formatted:\n%s", out.Formatted)
	}
	if gotTavilyRange != "week" {
		t.Fatalf("P2-2: expected Tavily time_range=week, got %q", gotTavilyRange)
	}

	// 2. Brave: recency="day" -> freshness="pd".
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled: true, Provider: protocol.WebSearchProviderBrave, BaseURL: braveSrv.URL, APIKey: "k2",
	}); err != nil {
		t.Fatalf("update brave: %v", err)
	}
	if _, err := svc.SearchWithRecency(ctx, "go", 3, "day"); err != nil {
		t.Fatalf("brave search: %v", err)
	}
	if gotBraveFresh != "pd" {
		t.Fatalf("P2-2: expected Brave freshness=pd, got %q", gotBraveFresh)
	}

	// 3. Serper: recency="month" -> tbs="qdr:m".
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled: true, Provider: protocol.WebSearchProviderSerper, BaseURL: serperSrv.URL, APIKey: "k3",
	}); err != nil {
		t.Fatalf("update serper: %v", err)
	}
	if _, err := svc.SearchWithRecency(ctx, "go", 3, "month"); err != nil {
		t.Fatalf("serper search: %v", err)
	}
	if gotSerperTbs != "qdr:m" {
		t.Fatalf("P2-2: expected Serper tbs=qdr:m, got %q", gotSerperTbs)
	}

	// 4. SearXNG: recency="year" -> time_range="year".
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled: true, Provider: protocol.WebSearchProviderSearXNG, BaseURL: searxSrv.URL, ClearAPIKey: true,
	}); err != nil {
		t.Fatalf("update searxng: %v", err)
	}
	if _, err := svc.SearchWithRecency(ctx, "go", 3, "year"); err != nil {
		t.Fatalf("searxng search: %v", err)
	}
	if gotSearxRange != "year" {
		t.Fatalf("P2-2: expected SearXNG time_range=year, got %q", gotSearxRange)
	}

	// 5. SearXNG with real client (AllowPrivate=true) MUST STILL block cloud metadata IMDS endpoints!
	realSvc := NewService(st, secretKey)
	for _, imdsURL := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
	} {
		if _, err := realSvc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
			Enabled: true, Provider: protocol.WebSearchProviderSearXNG, BaseURL: imdsURL, ClearAPIKey: true,
		}); err != nil {
			t.Fatalf("update searxng imds url: %v", err)
		}
		if _, err := realSvc.Search(ctx, "test", 3); !errors.Is(err, ssrfguard.ErrSSRFBlocked) {
			t.Fatalf("P2-2: expected SearXNG IMDS target %q blocked with ErrSSRFBlocked, got %v", imdsURL, err)
		}
	}
}

func TestP2_6_ExtractHTMLToMarkdown_DeepNestingBounded(t *testing.T) {
	depth := 300
	rawHTML := "<html><head><title>Deep</title></head><body>" +
		strings.Repeat("<div>", depth) +
		"<p>Deep Leaf Text</p>" +
		strings.Repeat("</div>", depth) +
		"<p>Shallow Visible</p></body></html>"

	title, md := ExtractHTMLToMarkdown([]byte(rawHTML), "https://example.com/deep")
	if title != "Deep" {
		t.Fatalf("expected title Deep, got %q", title)
	}
	if !strings.Contains(md, "Shallow Visible") {
		t.Fatalf("expected shallow content preserved, got %q", md)
	}
	if strings.Contains(md, "Deep Leaf Text") {
		t.Fatalf("P2-6: expected recursion beyond maxHTMLRenderDepth (%d) to stop cleanly, got %q", maxHTMLRenderDepth, md)
	}
}

func TestP2_FindHTMLTitleAndFirstElement_DepthGuarded(t *testing.T) {
	depth := 300
	deepHTML := "<html><body>" +
		strings.Repeat("<div>", depth) +
		"<title>Buried Title</title><article><p>Buried Article</p></article>" +
		strings.Repeat("</div>", depth) +
		"<p>Top Visible</p></body></html>"

	title, md := ExtractHTMLToMarkdown([]byte(deepHTML), "https://example.com/deep-meta")
	if title != "" {
		t.Fatalf("expected buried <title> past maxHTMLRenderDepth (%d) to be skipped cleanly, got %q", maxHTMLRenderDepth, title)
	}
	if strings.Contains(md, "Buried Article") {
		t.Fatalf("expected buried <article> past maxHTMLRenderDepth (%d) to be skipped cleanly, got %q", maxHTMLRenderDepth, md)
	}
	if !strings.Contains(md, "Top Visible") {
		t.Fatalf("expected shallow body text preserved, got %q", md)
	}
}

func TestP2_6_ExtractHTMLToMarkdown_ParseErrorOver512DepthFallback(t *testing.T) {
	depth := 550
	rawHTML := "<html><body><script>alert('xss')</script><style>.a{color:red}</style>" +
		strings.Repeat("<div>", depth) +
		"<p>Recovered &amp; Clean Text</p>" +
		strings.Repeat("</div>", depth) +
		"</body></html>"

	_, md := ExtractHTMLToMarkdown([]byte(rawHTML), "https://example.com/over512")
	if !strings.Contains(md, "Recovered & Clean Text") {
		t.Fatalf("expected unescaped fallback text preserved, got %q", md)
	}
	if !strings.Contains(md, "已降级为纯文本提取") {
		t.Fatalf("expected fallback notice in output, got %q", md)
	}
	if strings.Contains(md, "<div") || strings.Contains(md, "<script") || strings.Contains(md, "alert(") {
		t.Fatalf("expected raw HTML tags and script blocks stripped on fallback, got %q", md)
	}
}

func TestWebSearchToolProvider_NoCitationsAndNaturalSynthesisGuidance(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{
					"title":   "Fairy Docs",
					"url":     "https://docs.fairy.example/search",
					"content": "Natural synthesis without bracket citations.",
				},
			},
		})
	}))
	defer srv.Close()

	svc := NewService(st, "test-master-secret-key-for-webtools-32b", WithSearchHTTPClient(srv.Client()))
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProviderTavily,
		BaseURL:  srv.URL,
		APIKey:   "tvly-test-key",
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	tp := svc.NewToolProvider()
	defs := tp.Definitions(ctx, agent.ExecutionContext{})
	var wsDef *llm.ToolDefinition
	for i := range defs {
		if defs[i].Name == "web_search" {
			wsDef = &defs[i]
			break
		}
	}
	if wsDef == nil {
		t.Fatalf("expected web_search definition when configured")
	}
	if strings.Contains(wsDef.Description, "Cite sources inline") || strings.Contains(wsDef.Description, "[1], [2]") {
		t.Fatalf("web_search definition must not instruct inline [1], [2] citations: %q", wsDef.Description)
	}
	if !strings.Contains(wsDef.Description, "Synthesize the findings naturally") {
		t.Fatalf("web_search definition missing natural synthesis guidance: %q", wsDef.Description)
	}

	res, err := tp.Execute(ctx, agent.ExecutionContext{}, llm.ToolCall{
		ID:        "tc-ws-1",
		Name:      "web_search",
		Arguments: json.RawMessage(`{"query":"fairy docs"}`),
	})
	if err != nil {
		t.Fatalf("Execute web_search: %v", err)
	}
	if len(res.Citations) != 0 {
		t.Fatalf("expected web_search ToolExecutionResult.Citations to be empty, got %+v", res.Citations)
	}
	if !strings.Contains(res.Content, "URL: https://docs.fairy.example/search") {
		t.Fatalf("expected URL preserved in tool output for web_fetch/explicit user link requests, got:\n%s", res.Content)
	}
	if strings.Contains(res.Content, "[1] Fairy Docs") {
		t.Fatalf("expected non-numbered search items in tool output, got:\n%s", res.Content)
	}
	if !strings.Contains(res.Summary, "返回 1 条结果") {
		t.Fatalf("expected summary count from len(out.Results), got %q", res.Summary)
	}
}
