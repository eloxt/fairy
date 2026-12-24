package modelcatalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

const sampleCatalogJSON = `{
  "anthropic": {
    "id": "anthropic",
    "name": "Anthropic",
    "models": {
      "claude-sonnet-4-20250514": {
        "id": "claude-sonnet-4-20250514",
        "name": "Claude Sonnet 4",
        "tool_call": true,
        "limit": { "context": 200000, "output": 64000 },
        "cost": { "input": 3, "output": 15, "cache_read": 0.3, "cache_write": 3.75 }
      },
      "claude-3-5-sonnet-20241022": {
        "id": "claude-3-5-sonnet-20241022",
        "name": "Claude 3.5 Sonnet",
        "tool_call": true,
        "limit": { "context": 200000, "output": 8192 },
        "cost": { "input": 3, "output": 15, "cache_read": 0.3, "cache_write": 3.75 }
      }
    }
  },
  "openai": {
    "id": "openai",
    "name": "OpenAI",
    "models": {
      "gpt-4o": {
        "id": "gpt-4o",
        "name": "GPT-4o",
        "tool_call": true,
        "limit": { "context": 128000, "output": 16384 },
        "cost": { "input": 2.5, "output": 10, "cache_read": 1.25 }
      },
      "gpt-4o-mini": {
        "id": "gpt-4o-mini",
        "name": "GPT-4o mini",
        "tool_call": true,
        "limit": { "context": 128000, "output": 16384 },
        "cost": { "input": 0.15, "output": 0.6, "cache_read": 0.075 }
      }
    }
  },
  "google": {
    "id": "google",
    "name": "Google",
    "models": {
      "gemini-2.5-pro": {
        "id": "gemini-2.5-pro",
        "name": "Gemini 2.5 Pro",
        "tool_call": true,
        "limit": { "context": 1048576, "output": 65536 },
        "cost": { "input": 1.25, "output": 10, "cache_read": 0.31 }
      }
    }
  },
  "deepseek": {
    "id": "deepseek",
    "name": "DeepSeek",
    "models": {
      "deepseek-chat": {
        "id": "deepseek-chat",
        "name": "DeepSeek Chat",
        "tool_call": true,
        "limit": { "context": 65536, "output": 8192 },
        "cost": { "input": 0.27, "output": 1.1, "cache_read": 0.07 }
      }
    }
  }
}`

func TestLookup_ExactNormalizedAndPriceConversion(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(sampleCatalogJSON))
	}))
	defer srv.Close()

	svc := New(Options{
		URL:        srv.URL,
		HTTPClient: srv.Client(),
		TTL:        time.Hour,
	})
	ctx := context.Background()

	// 1. Exact Anthropic match + 4D micro-USD price conversion
	res := svc.Lookup(ctx, protocol.ProviderAnthropic, "claude-sonnet-4-20250514")
	if !res.Found || res.Match == nil {
		t.Fatalf("expected match for claude-sonnet-4-20250514, got %+v", res)
	}
	if res.Match.ContextWindow != 200000 || res.Match.MaxOutputTokens != 64000 {
		t.Fatalf("unexpected limits: %+v", res.Match)
	}
	if res.Match.PriceInputMicros != 3_000_000 || res.Match.PriceCacheWriteMicros != 3_750_000 || res.Match.PriceCacheReadMicros != 300_000 || res.Match.PriceOutputMicros != 15_000_000 {
		t.Fatalf("unexpected 4D prices: %+v", res.Match)
	}
	if !res.Match.SupportsTools || !res.Match.SupportsCaching {
		t.Fatalf("expected tool & caching support: %+v", res.Match)
	}

	// 2. Prefix-stripped OpenAI + date-suffix fallback (openai/gpt-4o-2024-08-06 -> gpt-4o)
	res = svc.Lookup(ctx, protocol.ProviderOpenAICompat, "openai/gpt-4o-2024-08-06")
	if !res.Found || res.Match == nil || res.Match.CatalogModelID != "gpt-4o" {
		t.Fatalf("expected normalized match to gpt-4o, got %+v", res)
	}
	if res.Match.PriceInputMicros != 2_500_000 || res.Match.PriceCacheReadMicros != 1_250_000 || res.Match.PriceOutputMicros != 10_000_000 {
		t.Fatalf("unexpected gpt-4o prices: %+v", res.Match)
	}

	// 3. Gemini with models/ prefix + preview date suffix
	res = svc.Lookup(ctx, protocol.ProviderGemini, "models/gemini-2.5-pro-preview-05-06")
	if !res.Found || res.Match == nil || res.Match.CatalogModelID != "gemini-2.5-pro" || res.Match.CatalogProvider != "google" {
		t.Fatalf("expected gemini-2.5-pro match, got %+v", res)
	}
	if res.Match.ContextWindow != 1048576 || res.Match.PriceInputMicros != 1_250_000 {
		t.Fatalf("unexpected gemini metadata: %+v", res.Match)
	}

	// 4. Reverse date-suffix match (claude-sonnet-4 -> claude-sonnet-4-20250514)
	res = svc.Lookup(ctx, protocol.ProviderAnthropic, "claude-sonnet-4")
	if !res.Found || res.Match == nil || res.Match.CatalogModelID != "claude-sonnet-4-20250514" {
		t.Fatalf("expected reverse date match for claude-sonnet-4, got %+v", res)
	}

	// 5. Cross-compatible provider fallback (DeepSeek via openai_compat)
	res = svc.Lookup(ctx, protocol.ProviderOpenAICompat, "deepseek-ai/deepseek-chat:free")
	if !res.Found || res.Match == nil || res.Match.CatalogModelID != "deepseek-chat" || res.Match.PriceInputMicros != 270_000 {
		t.Fatalf("expected deepseek-chat cross-provider match, got %+v", res)
	}

	// 6. Unknown custom alias returns Found=false cleanly (never error)
	res = svc.Lookup(ctx, protocol.ProviderOpenAICompat, "my-private-finetune-v9")
	if res.Found || res.Match != nil || res.Source != "models.dev" || res.Message == "" {
		t.Fatalf("expected clean Found=false for unknown alias, got %+v", res)
	}

	// Verify only 1 upstream fetch happened across all lookups (cache hit!)
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 cached catalog fetch, got %d", got)
	}
}

func TestLookup_SingleflightDeduplicationAndStaleFallback(t *testing.T) {
	var hits atomic.Int32
	var failUpstream atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(40 * time.Millisecond)
		if failUpstream.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(sampleCatalogJSON))
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	cachePath := filepath.Join(t.TempDir(), "models-dev-cache.json")
	svc := New(Options{
		URL:           srv.URL,
		HTTPClient:    srv.Client(),
		TTL:           time.Hour,
		CacheFilePath: cachePath,
		NowFn:         nowFn,
	})

	// 12 concurrent cold lookups must coalesce into 1 upstream HTTP call
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := svc.Lookup(context.Background(), protocol.ProviderOpenAICompat, "gpt-4o-mini")
			if !res.Found || res.Match == nil || res.Match.PriceInputMicros != 150_000 {
				t.Errorf("concurrent lookup failed: %+v", res)
			}
		}()
	}
	wg.Wait()
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected singleflight to coalesce 12 concurrent lookups into 1 fetch, got %d", got)
	}

	// Expire TTL and fail upstream -> must gracefully serve stale cache!
	nowMu.Lock()
	now = now.Add(2 * time.Hour)
	nowMu.Unlock()
	failUpstream.Store(true)

	res := svc.Lookup(context.Background(), protocol.ProviderOpenAICompat, "gpt-4o-mini")
	if !res.Found || !res.Stale || res.Match == nil || res.Match.PriceInputMicros != 150_000 {
		t.Fatalf("expected graceful stale cache fallback, got %+v", res)
	}

	// New service instance with same disk cache path should load disk cache even when upstream is down!
	svc2 := New(Options{
		URL:           srv.URL,
		HTTPClient:    srv.Client(),
		TTL:           time.Hour,
		CacheFilePath: cachePath,
		NowFn:         nowFn,
	})
	res2 := svc2.Lookup(context.Background(), protocol.ProviderGemini, "gemini-2.5-pro")
	if !res2.Found || !res2.Stale || res2.Match == nil {
		t.Fatalf("expected disk cache stale fallback on cold restart, got %+v", res2)
	}
}

func TestLookup_UpstreamDownWithoutCacheReturnsGracefulNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	svc := New(Options{
		URL:        srv.URL,
		HTTPClient: srv.Client(),
		TTL:        time.Hour,
	})
	res := svc.Lookup(context.Background(), protocol.ProviderAnthropic, "claude-sonnet-4")
	if res.Found || res.Source != "unavailable" || res.Message == "" {
		t.Fatalf("expected graceful unavailable response, got %+v", res)
	}
}

func TestLookup_SingleflightSurvivesInitiatorContextCancel(t *testing.T) {
	var hits atomic.Int32
	upstreamEntered := make(chan struct{}, 1)
	releaseGate := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case upstreamEntered <- struct{}{}:
		default:
		}
		select {
		case <-releaseGate:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(sampleCatalogJSON))
	}))
	defer srv.Close()

	svc := New(Options{
		URL:        srv.URL,
		HTTPClient: &http.Client{Timeout: 5 * time.Second},
		TTL:        time.Hour,
	})

	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()

	type snapResult struct {
		snap  *catalogSnapshot
		stale bool
		err   error
	}
	resACh := make(chan snapResult, 1)
	go func() {
		snap, stale, err := svc.getSnapshot(ctxA)
		resACh <- snapResult{snap: snap, stale: stale, err: err}
	}()

	// Wait until Caller A's singleflight request reaches the upstream server.
	select {
	case <-upstreamEntered:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for initiator singleflight fetch")
	}

	// Launch Caller B concurrently so it joins the same in-flight fetch.
	resBCh := make(chan snapResult, 1)
	go func() {
		snap, stale, err := svc.getSnapshot(context.Background())
		resBCh <- snapResult{snap: snap, stale: stale, err: err}
	}()
	time.Sleep(25 * time.Millisecond)

	// Cancel Caller A while upstream is still blocked.
	cancelA()
	select {
	case resA := <-resACh:
		if !errors.Is(resA.err, context.Canceled) || resA.snap != nil {
			t.Fatalf("expected Caller A to return context.Canceled, got snap=%v stale=%v err=%v", resA.snap, resA.stale, resA.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for Caller A cancellation")
	}

	// Release upstream -> Caller B must receive the fresh complete snapshot from the same single request.
	close(releaseGate)
	select {
	case resB := <-resBCh:
		if resB.err != nil || resB.stale || resB.snap == nil {
			t.Fatalf("expected Caller B to receive fresh snapshot, got snap=%v stale=%v err=%v", resB.snap, resB.stale, resB.err)
		}
		match := matchCatalog(resB.snap, protocol.ProviderAnthropic, "claude-sonnet-4-20250514")
		if match == nil || match.ContextWindow != 200000 || match.PriceInputMicros != 3_000_000 {
			t.Fatalf("Caller B snapshot missing expected catalog data: %+v", match)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for Caller B result")
	}

	if got := hits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 upstream request, got %d", got)
	}

	// Subsequent lookup must hit the populated cache without extra upstream requests.
	cached := svc.Lookup(context.Background(), protocol.ProviderOpenAICompat, "gpt-4o")
	if !cached.Found || cached.Stale || cached.Match == nil {
		t.Fatalf("expected fresh cached lookup after singleflight completion, got %+v", cached)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected still 1 upstream request after cached lookup, got %d", got)
	}
}

func TestLookup_SupportsVisionDerivation(t *testing.T) {
	const visionCatalogJSON = `{
	  "anthropic": {
	    "id": "anthropic",
	    "name": "Anthropic",
	    "models": {
	      "claude-vision": {
	        "id": "claude-vision",
	        "name": "Claude Vision",
	        "tool_call": true,
	        "attachment": false,
	        "modalities": { "input": ["text", "image", "pdf"], "output": ["text"] },
	        "limit": { "context": 200000, "output": 8192 }
	      },
	      "claude-text-only": {
	        "id": "claude-text-only",
	        "name": "Claude Text Only",
	        "tool_call": true,
	        "attachment": true,
	        "modalities": { "input": ["text"], "output": ["text"] },
	        "limit": { "context": 200000, "output": 8192 }
	      },
	      "claude-legacy-attachment": {
	        "id": "claude-legacy-attachment",
	        "name": "Claude Legacy Attachment",
	        "tool_call": true,
	        "attachment": true,
	        "limit": { "context": 200000, "output": 8192 }
	      },
	      "claude-legacy-none": {
	        "id": "claude-legacy-none",
	        "name": "Claude Legacy None",
	        "tool_call": true,
	        "limit": { "context": 200000, "output": 8192 }
	      }
	    }
	  }
	}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(visionCatalogJSON))
	}))
	defer srv.Close()

	svc := New(Options{URL: srv.URL, HTTPClient: srv.Client(), TTL: time.Hour})
	ctx := context.Background()

	cases := []struct {
		modelID string
		want    bool
	}{
		{"claude-vision", true},
		{"claude-text-only", false},
		{"claude-legacy-attachment", true},
		{"claude-legacy-none", false},
	}
	for _, tc := range cases {
		res := svc.Lookup(ctx, protocol.ProviderAnthropic, tc.modelID)
		if !res.Found || res.Match == nil {
			t.Fatalf("model %s not found: %+v", tc.modelID, res)
		}
		if res.Match.SupportsVision != tc.want {
			t.Fatalf("model %s SupportsVision = %v, want %v", tc.modelID, res.Match.SupportsVision, tc.want)
		}
	}
}
