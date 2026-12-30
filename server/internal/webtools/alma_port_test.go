package webtools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type rewriteRoundTripper struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt rewriteRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	clone.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

func newMockExaClient(srv *httptest.Server) *http.Client {
	u, _ := url.Parse(srv.URL)
	return &http.Client{
		Transport: rewriteRoundTripper{
			target: u,
			base:   srv.Client().Transport,
		},
	}
}

func TestWebSearch_AllowedAndBlockedDomains(t *testing.T) {
	ctx := context.Background()

	var exaBody map[string]any
	exaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&exaBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"results": [
				{"title":"Go Docs","url":"https://pkg.go.dev/net/http","highlights":["http package documentation"]},
				{"title":"Blocked Subdomain","url":"https://ads.go.dev/promo","highlights":["promo"]},
				{"title":"Blocked Path","url":"https://docs.example.com/private/secret","highlights":["secret"]}
			]
		}`))
	}))
	defer exaSrv.Close()

	st := store.NewMemoryStore()
	svc := NewService(st, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(newMockExaClient(exaSrv)))
	_, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProviderExa,
		APIKey:   "exa-test-domain-key-1234",
	})
	if err != nil {
		t.Fatalf("update config: %v", err)
	}

	out, err := svc.SearchWithOptions(ctx, "golang http", SearchOptions{
		Count:          5,
		AllowedDomains: []string{"https://go.dev/doc", "*.golang.org"},
		BlockedDomains: []string{"ads.go.dev", "docs.example.com/private"},
	})
	if err != nil {
		t.Fatalf("search exa: %v", err)
	}
	inc, _ := exaBody["includeDomains"].([]any)
	exc, _ := exaBody["excludeDomains"].([]any)
	if len(inc) != 2 || inc[0] != "go.dev/doc" || inc[1] != "*.golang.org" {
		t.Fatalf("expected Exa includeDomains preserving path prefix & wildcard subdomain, got %#v", inc)
	}
	if len(exc) != 2 || exc[0] != "ads.go.dev" || exc[1] != "docs.example.com/private" {
		t.Fatalf("expected Exa excludeDomains preserving path prefix, got %#v", exc)
	}
	if len(out.Results) != 1 || out.Results[0].URL != "https://pkg.go.dev/net/http" {
		t.Fatalf("expected blocked subdomain & blocked path filtered out, got %+v", out.Results)
	}
}

func TestWebFetch_AntiBotGuidanceSPADetectionAnd120KCap(t *testing.T) {
	ctx := context.Background()

	// 1. HTTP 403 / 429 actionable guidance.
	for _, code := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
		}))
		svc := NewService(nil, "", WithFetchHTTPClient(srv.Client()))
		_, err := svc.Fetch(ctx, srv.URL, "", store.Model{})
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), "web_search") {
			t.Fatalf("HTTP %d expected actionable web_search guidance, got err=%v", code, err)
		}
	}

	// 2. SPA empty shell (>2KB raw HTML, <80 extracted runes) includes actionable SPA notice.
	spaHTML := "<html><head><title>App</title><script>" + strings.Repeat("var x=1;", 500) + "</script></head><body><div id='root'></div></body></html>"
	spaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(spaHTML))
	}))
	defer spaSrv.Close()

	svcSPA := NewService(nil, "", WithFetchHTTPClient(spaSrv.Client()))
	spaOut, err := svcSPA.Fetch(ctx, spaSrv.URL, "", store.Model{})
	if err != nil {
		t.Fatalf("fetch SPA: %v", err)
	}
	if !strings.Contains(spaOut.Content, "JavaScript-rendered SPA") {
		t.Fatalf("expected SPA guidance notice in output, got %q", spaOut.Content)
	}

	// 3. > 120,000 runes extracted text is cleanly capped at MaxFetchExtractRunes.
	hugeText := strings.Repeat("字", MaxFetchExtractRunes+5000)
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(hugeText))
	}))
	defer bigSrv.Close()

	svcBig := NewService(nil, "", WithFetchHTTPClient(bigSrv.Client()))
	bigOut, err := svcBig.Fetch(ctx, bigSrv.URL, "", store.Model{})
	if err != nil {
		t.Fatalf("fetch huge text: %v", err)
	}
	if !bigOut.Truncated || !strings.Contains(bigOut.Content, "120,000-char") {
		t.Fatalf("expected 120K rune cap notice, truncated=%v", bigOut.Truncated)
	}
}
