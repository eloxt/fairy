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
	if len(out.Citations) != 1 || out.Citations[0].Domain != "go.dev" || !strings.Contains(out.Formatted, "[1] Go 1.24 Release Notes | go.dev") {
		t.Fatalf("unexpected tavily output: %+v", out)
	}
	testResp, err := svc.TestSearch(ctx, protocol.TestWebSearchRequest{Query: "test"})
	if err != nil || !testResp.OK || testResp.Count != 1 {
		t.Fatalf("expected TestSearch ok, got %+v err=%v", testResp, err)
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
	if err != nil || len(out.Citations) != 1 || out.Citations[0].Title != "Brave Result" {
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
	if err != nil || len(out.Citations) != 1 || out.Citations[0].Domain != "docs.example.com" {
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
	if err != nil || len(out.Citations) != 1 || out.Citations[0].Title != "SearXNG Self-Hosted Result" {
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
