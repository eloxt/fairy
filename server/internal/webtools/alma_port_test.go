package webtools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestWebSearch_AllowedAndBlockedDomains(t *testing.T) {
	ctx := context.Background()

	// 1. Tavily native include_domains / exclude_domains + deterministic post-filtering.
	var tavilyBody map[string]any
	tavilySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&tavilyBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"results": [
				{"title":"Go Docs","url":"https://pkg.go.dev/net/http","content":"http package"},
				{"title":"Spam Mirror","url":"https://spam.example.com/go","content":"spam"},
				{"title":"Blocked Subdomain","url":"https://ads.go.dev/promo","content":"promo"}
			]
		}`))
	}))
	defer tavilySrv.Close()

	st := store.NewMemoryStore()
	svc := NewService(st, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(tavilySrv.Client()))
	_, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProviderTavily,
		BaseURL:  tavilySrv.URL,
		APIKey:   "tvly-test",
	})
	if err != nil {
		t.Fatalf("update config: %v", err)
	}

	out, err := svc.SearchWithOptions(ctx, "golang http", SearchOptions{
		Count:          5,
		AllowedDomains: []string{"https://www.go.dev/docs"},
		BlockedDomains: []string{"ads.go.dev"},
	})
	if err != nil {
		t.Fatalf("search tavily: %v", err)
	}
	inc, _ := tavilyBody["include_domains"].([]any)
	exc, _ := tavilyBody["exclude_domains"].([]any)
	if len(inc) != 1 || inc[0] != "go.dev" || len(exc) != 1 || exc[0] != "ads.go.dev" {
		t.Fatalf("expected normalized Tavily domain params, got inc=%#v exc=%#v", inc, exc)
	}
	if len(out.Results) != 1 || out.Results[0].URL != "https://pkg.go.dev/net/http" {
		t.Fatalf("expected deterministic subdomain allow + blocked exclusion, got %+v", out.Results)
	}

	// 2. Brave query operators + deterministic post-filtering.
	var braveQuery string
	braveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		braveQuery = r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"web": {
				"results": [
					{"title":"GitHub Repo","url":"https://github.com/golang/go","description":"go repo"},
					{"title":"Other Site","url":"https://other.org/go","description":"other"}
				]
			}
		}`))
	}))
	defer braveSrv.Close()

	svcBrave := NewService(st, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(braveSrv.Client()))
	_, err = svcBrave.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProviderBrave,
		BaseURL:  braveSrv.URL,
		APIKey:   "brave-test",
	})
	if err != nil {
		t.Fatalf("update brave config: %v", err)
	}

	outBrave, err := svcBrave.SearchWithOptions(ctx, "golang", SearchOptions{
		Count:          5,
		AllowedDomains: []string{"github.com"},
		BlockedDomains: []string{"other.org"},
	})
	if err != nil {
		t.Fatalf("search brave: %v", err)
	}
	if !strings.Contains(braveQuery, "site:github.com") || !strings.Contains(braveQuery, "-site:other.org") {
		t.Fatalf("expected site:/-site: operators in Brave query, got %q", braveQuery)
	}
	if len(outBrave.Results) != 1 || outBrave.Results[0].Domain != "github.com" {
		t.Fatalf("expected only github.com after deterministic filter, got %+v", outBrave.Results)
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
	if !strings.Contains(spaOut.Content, "JavaScript 动态渲染") {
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
	if !bigOut.Truncated || !strings.Contains(bigOut.Content, "120,000 字符") {
		t.Fatalf("expected 120K rune cap notice, truncated=%v", bigOut.Truncated)
	}
}
