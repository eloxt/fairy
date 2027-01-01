package webtools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestExaWebFetch_NormalContents_Focus_AndEndpointResolution(t *testing.T) {
	ctx := context.Background()

	var capturedPath, capturedMethod, capturedAPIKey, capturedContentType string
	var capturedBody map[string]any

	exaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedMethod = r.Method
		capturedAPIKey = r.Header.Get("x-api-key")
		capturedContentType = r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{{
				"id":            "https://go.dev/blog/release",
				"url":           "https://go.dev/blog/release",
				"title":         "Go 1.25 Release Notes",
				"author":        "Go Team",
				"publishedDate": "2026-08-15T00:00:00.000Z",
				"text":          strings.Repeat("Go 1.25 improves garbage collector throughput and reduces binary startup latency across all platforms. ", 250),
			}},
			"statuses": []map[string]any{{
				"id":     "https://go.dev/blog/release",
				"status": "success",
				"source": "cached",
			}},
		})
	}))
	defer exaSrv.Close()

	var focusCalled atomic.Bool
	st := store.NewMemoryStore()
	svc := NewService(
		st,
		"test-secret-key-32-bytes-minimum!",
		WithSearchHTTPClient(newMockExaClient(exaSrv)),
		WithFocusExtractor(func(_ context.Context, _ store.Model, focus, pageText string) (string, error) {
			focusCalled.Store(true)
			if focus != "gc improvements" || !strings.Contains(pageText, "garbage collector") {
				t.Errorf("unexpected focus inputs: focus=%q len=%d", focus, len(pageText))
			}
			return "Focused summary: GC throughput improved significantly in Go 1.25.", nil
		}),
	)

	// BaseURL configured with trailing /search must cleanly resolve /contents.
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:        true,
		Provider:       protocol.WebSearchProviderExa,
		BaseURL:        "https://exa.proxy.example.com/v1/search",
		APIKey:         "exa-contents-secret-key-42",
		TimeoutSeconds: 10,
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	// 1. Normal fetch without focus.
	out, err := svc.Fetch(ctx, "https://go.dev/blog/release", "", store.Model{})
	if err != nil {
		t.Fatalf("Fetch normal: %v", err)
	}
	if capturedMethod != http.MethodPost || capturedPath != "/v1/contents" {
		t.Fatalf("expected POST /v1/contents, got %s %s", capturedMethod, capturedPath)
	}
	if capturedAPIKey != "exa-contents-secret-key-42" || capturedContentType != "application/json" {
		t.Fatalf("unexpected headers: apiKey=%q contentType=%q", capturedAPIKey, capturedContentType)
	}
	if _, hasDeprecatedLivecrawl := capturedBody["livecrawl"]; hasDeprecatedLivecrawl {
		t.Fatalf("request body MUST NOT include deprecated livecrawl field: %#v", capturedBody)
	}
	if age, ok := capturedBody["maxAgeHours"].(float64); !ok || int(age) != DefaultFetchMaxAgeHours {
		t.Fatalf("expected top-level maxAgeHours=%d, got %#v", DefaultFetchMaxAgeHours, capturedBody["maxAgeHours"])
	}
	if textCfg, ok := capturedBody["text"].(map[string]any); !ok || int(textCfg["maxCharacters"].(float64)) != DefaultFetchExaMaxCharacters {
		t.Fatalf("expected text.maxCharacters=%d, got %#v", DefaultFetchExaMaxCharacters, capturedBody["text"])
	}
	if out.Title != "Go 1.25 Release Notes" || out.Author != "Go Team" || out.PublishedDate != "2026-08-15T00:00:00.000Z" {
		t.Fatalf("unexpected FetchOutput metadata: %+v", out)
	}
	if out.FinalURL != "https://go.dev/blog/release" || out.SPADetected {
		t.Fatalf("unexpected FinalURL/SPADetected: %+v", out)
	}
	for _, needle := range []string{`url="https://go.dev/blog/release"`, `title="Go 1.25 Release Notes"`, `published_date="2026-08-15T00:00:00.000Z"`, "garbage collector"} {
		if !strings.Contains(out.Content, needle) {
			t.Fatalf("expected formatted output to contain %q, got: %s", needle, out.Content)
		}
	}

	// 2. Fetch with focus triggers LLM focus extractor.
	outFocus, err := svc.Fetch(ctx, "https://go.dev/blog/release", "gc improvements", store.Model{ID: "m1"})
	if err != nil {
		t.Fatalf("Fetch with focus: %v", err)
	}
	if !focusCalled.Load() {
		t.Fatalf("expected focusExtractor to be invoked for long page")
	}
	if !strings.Contains(outFocus.Content, "Focused summary: GC throughput improved significantly") {
		t.Fatalf("expected focused summary in output, got: %s", outFocus.Content)
	}
}

func TestExaWebFetch_StatusErrorTags_EmptyResults_AndBrowserUpgradeMatrix(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name              string
		tag               string
		httpCode          int
		wantUpgradeOnline bool
	}{
		{"401_auth", "CRAWL_HTTP_401", 401, true},
		{"403_forbidden", "CRAWL_HTTP_403", 403, true},
		{"429_ratelimit", "CRAWL_HTTP_429", 429, true},
		{"503_unavailable", "CRAWL_HTTP_503", 503, true},
		{"timeout", "CRAWL_TIMEOUT", 0, true},
		{"404_not_found", "CRAWL_NOT_FOUND", 404, false},
	}

	onlineCtx := agent.ExecutionContext{
		AllowClientTools: true,
		ClientOnline:     true,
		ClientCapabilities: &protocol.ClientCapabilitiesDTO{
			BrowserAutomation: true,
		},
	}
	offlineCtx := agent.ExecutionContext{
		AllowClientTools: true,
		ClientOnline:     false,
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []any{},
					"statuses": []map[string]any{{
						"id":     "https://docs.example.com/item",
						"status": "error",
						"error": map[string]any{
							"tag":            tc.tag,
							"httpStatusCode": tc.httpCode,
						},
					}},
				})
			}))
			defer srv.Close()

			st := store.NewMemoryStore()
			svc := NewService(st, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(newMockExaClient(srv)))
			if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
				Enabled:  true,
				Provider: protocol.WebSearchProviderExa,
				APIKey:   "exa-status-key",
			}); err != nil {
				t.Fatalf("UpdateConfig: %v", err)
			}
			prov := svc.NewToolProvider()

			resOnline, errOnline := prov.Execute(ctx, onlineCtx, llm.ToolCall{
				ID:        "tc-online",
				Name:      "web_fetch",
				Arguments: json.RawMessage(`{"url":"https://docs.example.com/item"}`),
			})
			if errOnline == nil || !resOnline.IsError {
				t.Fatalf("expected error for %s, got err=%v res=%+v", tc.tag, errOnline, resOnline)
			}
			hasHintOnline := strings.Contains(resOnline.Content, "SPA_OR_AUTH_REQUIRED_USE_BROWSER")
			if hasHintOnline != tc.wantUpgradeOnline {
				t.Fatalf("%s online: hasHint=%v want=%v content=%q", tc.tag, hasHintOnline, tc.wantUpgradeOnline, resOnline.Content)
			}

			resOffline, _ := prov.Execute(ctx, offlineCtx, llm.ToolCall{
				ID:        "tc-offline",
				Name:      "web_fetch",
				Arguments: json.RawMessage(`{"url":"https://docs.example.com/item"}`),
			})
			if strings.Contains(resOffline.Content, "SPA_OR_AUTH_REQUIRED_USE_BROWSER") {
				t.Fatalf("%s offline: must never include browser hint, got %q", tc.tag, resOffline.Content)
			}
		})
	}

	// Empty results[] with no status error -> SPADetected=true and browser upgrade hint when online.
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[],"statuses":[]}`))
	}))
	defer emptySrv.Close()

	stEmpty := store.NewMemoryStore()
	svcEmpty := NewService(stEmpty, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(newMockExaClient(emptySrv)))
	_, _ = svcEmpty.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProviderExa,
		APIKey:   "exa-empty-key",
	})
	provEmpty := svcEmpty.NewToolProvider()
	resEmpty, errEmpty := provEmpty.Execute(ctx, onlineCtx, llm.ToolCall{
		ID:        "tc-empty",
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://empty.example.com/page"}`),
	})
	if errEmpty != nil || resEmpty.IsError {
		t.Fatalf("empty results should degrade cleanly with SPA notice, got err=%v res=%+v", errEmpty, resEmpty)
	}
	if !strings.Contains(resEmpty.Content, "SPA_OR_AUTH_REQUIRED_USE_BROWSER") {
		t.Fatalf("expected empty results with desktop browser online to include upgrade hint, got %q", resEmpty.Content)
	}
}

func TestExaWebFetch_UnconfiguredHidden_SSRFBlock_AndExaHTTPErrors(t *testing.T) {
	ctx := context.Background()

	// 1. Unconfigured Exa: BOTH web_search and web_fetch are hidden from catalog, and Execute returns ErrWebFetchNotConfigured.
	stUnconf := store.NewMemoryStore()
	svcUnconf := NewService(stUnconf, "test-secret-key-32-bytes-minimum!")
	provUnconf := svcUnconf.NewToolProvider()

	if defs := provUnconf.Definitions(ctx, agent.ExecutionContext{}); len(defs) != 0 {
		t.Fatalf("expected 0 definitions when Exa unconfigured, got %+v", defs)
	}
	if descs := provUnconf.Descriptors(ctx, agent.ExecutionContext{}); len(descs) != 0 {
		t.Fatalf("expected 0 descriptors when Exa unconfigured, got %+v", descs)
	}
	resUnconf, errUnconf := provUnconf.Execute(ctx, agent.ExecutionContext{}, llm.ToolCall{
		ID:        "tc-unconf",
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://example.com/docs"}`),
	})
	if !errors.Is(errUnconf, ErrWebFetchNotConfigured) || !resUnconf.IsError {
		t.Fatalf("expected ErrWebFetchNotConfigured, got err=%v res=%+v", errUnconf, resUnconf)
	}

	// 2. SSRF private URL block happens BEFORE any Exa HTTP request is sent.
	var exaHits atomic.Int32
	neverHitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exaHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer neverHitSrv.Close()

	stSSRF := store.NewMemoryStore()
	svcSSRF := NewService(stSSRF, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(newMockExaClient(neverHitSrv)))
	_, _ = svcSSRF.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProviderExa,
		APIKey:   "exa-ssrf-test-key",
	})
	for _, target := range []string{"http://127.0.0.1:8080/secret", "http://10.0.0.1/admin", "http://169.254.169.254/latest/meta-data/"} {
		if _, err := svcSSRF.Fetch(ctx, target, "", store.Model{}); !errors.Is(err, ssrfguard.ErrSSRFBlocked) {
			t.Fatalf("expected ErrSSRFBlocked for %q, got %v", target, err)
		}
	}
	if exaHits.Load() != 0 {
		t.Fatalf("SSRF-blocked URLs must never trigger an Exa /contents request, got %d hits", exaHits.Load())
	}

	// 3. Exa API-level HTTP 401 / 429 / 500 errors (never leak API key).
	const secretKey = "exa-super-secret-api-key-999"
	for _, code := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte("upstream error echoing " + secretKey))
		}))
		stErr := store.NewMemoryStore()
		svcErr := NewService(stErr, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(newMockExaClient(errSrv)))
		_, _ = svcErr.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
			Enabled:  true,
			Provider: protocol.WebSearchProviderExa,
			APIKey:   secretKey,
		})
		_, err := svcErr.Fetch(ctx, "https://example.com/page", "", store.Model{})
		errSrv.Close()
		if err == nil {
			t.Fatalf("expected error for Exa HTTP %d", code)
		}
		if strings.Contains(err.Error(), secretKey) {
			t.Fatalf("Exa HTTP %d error leaked secret API key: %v", code, err)
		}
	}
}
