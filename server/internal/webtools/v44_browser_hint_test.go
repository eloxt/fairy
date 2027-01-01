package webtools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func newRedirectingTestHTTPClient(srv *httptest.Server) *http.Client {
	targetURL, _ := url.Parse(srv.URL)
	base := srv.Client().Transport
	if base == nil {
		base = http.DefaultTransport
	}
	return &http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			cloned := req.Clone(req.Context())
			cloned.URL.Scheme = targetURL.Scheme
			cloned.URL.Host = targetURL.Host
			return base.RoundTrip(cloned)
		}),
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestV44_WebFetch_BrowserUpgradeHint_SPA_And_HTTP403(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/contents" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var reqBody struct {
			URLs []string `json:"urls"`
		}
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		target := ""
		if len(reqBody.URLs) > 0 {
			target = reqBody.URLs[0]
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(target, "/spa"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{
					"id":    target,
					"url":   target,
					"title": "SPA App",
					"text":  "Loading...",
				}},
				"statuses": []map[string]any{{
					"id":     target,
					"status": "success",
					"source": "livecrawl",
				}},
			})
		case strings.HasSuffix(target, "/auth"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{},
				"statuses": []map[string]any{{
					"id":     target,
					"status": "error",
					"error": map[string]any{
						"tag":            "CRAWL_HTTP_403",
						"httpStatusCode": 403,
					},
				}},
			})
		case strings.HasSuffix(target, "/timeout"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{},
				"statuses": []map[string]any{{
					"id":     target,
					"status": "error",
					"error": map[string]any{
						"tag": "CRAWL_TIMEOUT",
					},
				}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{
					"id":    target,
					"url":   target,
					"title": "Static",
					"text":  strings.Repeat("Meaningful article paragraph content. ", 25),
				}},
				"statuses": []map[string]any{{
					"id":     target,
					"status": "success",
				}},
			})
		}
	}))
	defer srv.Close()

	st := store.NewMemoryStore()
	svc := NewService(st, "test-secret-key-32-bytes-minimum!", WithFetchHTTPClient(newRedirectingTestHTTPClient(srv)))
	if _, err := svc.UpdateConfig(context.Background(), protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProviderExa,
		APIKey:   "exa-v44-browser-hint-key",
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	prov := svc.NewToolProvider()

	onlineBrowserCtx := agent.ExecutionContext{
		AllowClientTools: true,
		ClientOnline:     true,
		ClientInstanceID: "mac-1",
		ClientCapabilities: &protocol.ClientCapabilitiesDTO{
			BrowserAutomation: true,
			BrowserMode:       protocol.BrowserModeSystemChromium,
		},
	}
	offlineCtx := agent.ExecutionContext{
		AllowClientTools: true,
		ClientOnline:     false,
	}

	// 1. SPA shell (very short text) + browser online -> appends SPA_OR_AUTH_REQUIRED_USE_BROWSER hint.
	resSPAOnline, err := prov.Execute(context.Background(), onlineBrowserCtx, llm.ToolCall{
		ID:        "wf_spa_1",
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://example.com/spa"}`),
	})
	if err != nil || resSPAOnline.IsError {
		t.Fatalf("expected SPA fetch to succeed with hint, got err=%v res=%+v", err, resSPAOnline)
	}
	if !strings.Contains(resSPAOnline.Content, "SPA_OR_AUTH_REQUIRED_USE_BROWSER") {
		t.Fatalf("expected SPA_OR_AUTH_REQUIRED_USE_BROWSER hint when browser online, got: %s", resSPAOnline.Content)
	}

	// 2. SPA shell + desktop offline -> MUST NOT append hint.
	resSPAOffline, err := prov.Execute(context.Background(), offlineCtx, llm.ToolCall{
		ID:        "wf_spa_2",
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://example.com/spa"}`),
	})
	if err != nil || resSPAOffline.IsError {
		t.Fatalf("expected offline SPA fetch to succeed, got err=%v res=%+v", err, resSPAOffline)
	}
	if strings.Contains(resSPAOffline.Content, "SPA_OR_AUTH_REQUIRED_USE_BROWSER") {
		t.Fatalf("expected NO browser hint when desktop offline, got: %s", resSPAOffline.Content)
	}

	// 3. CRAWL_HTTP_403 + browser online -> appends SPA_OR_AUTH_REQUIRED_USE_BROWSER hint.
	res403Online, _ := prov.Execute(context.Background(), onlineBrowserCtx, llm.ToolCall{
		ID:        "wf_403_1",
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://example.com/auth"}`),
	})
	if !res403Online.IsError || !strings.Contains(res403Online.Content, "SPA_OR_AUTH_REQUIRED_USE_BROWSER") {
		t.Fatalf("expected CRAWL_HTTP_403 with browser online to include SPA_OR_AUTH_REQUIRED_USE_BROWSER, got: %+v", res403Online)
	}

	// 4. CRAWL_HTTP_403 + desktop offline -> NO browser hint.
	res403Offline, _ := prov.Execute(context.Background(), offlineCtx, llm.ToolCall{
		ID:        "wf_403_2",
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://example.com/auth"}`),
	})
	if !res403Offline.IsError || strings.Contains(res403Offline.Content, "SPA_OR_AUTH_REQUIRED_USE_BROWSER") {
		t.Fatalf("expected CRAWL_HTTP_403 offline to NOT include browser hint, got: %+v", res403Offline)
	}

	// 5. CRAWL_TIMEOUT + browser online -> appends SPA_OR_AUTH_REQUIRED_USE_BROWSER hint.
	resTimeoutOnline, _ := prov.Execute(context.Background(), onlineBrowserCtx, llm.ToolCall{
		ID:        "wf_timeout_1",
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://example.com/timeout"}`),
	})
	if !resTimeoutOnline.IsError || !strings.Contains(resTimeoutOnline.Content, "SPA_OR_AUTH_REQUIRED_USE_BROWSER") {
		t.Fatalf("expected CRAWL_TIMEOUT with browser online to include SPA_OR_AUTH_REQUIRED_USE_BROWSER, got: %+v", resTimeoutOnline)
	}
}
