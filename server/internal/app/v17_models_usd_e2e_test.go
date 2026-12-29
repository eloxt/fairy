package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/modelcatalog"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV17_E2E_Discover_Lookup_SingleActiveModel_BackgroundDecoupling_AndPureUSD(t *testing.T) {
	ctx := context.Background()

	// 1. Mock models.dev upstream with controllable failure flag for stale fallback testing.
	var catalogFail atomic.Bool
	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if catalogFail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"anthropic": {
				"id": "anthropic",
				"name": "Anthropic",
				"models": {
					"claude-sonnet-4-20250514": {
						"id": "claude-sonnet-4-20250514",
						"name": "Claude Sonnet 4",
						"tool_call": true,
						"limit": {"context": 200000, "output": 64000},
						"cost": {"input": 3.0, "output": 15.0, "cache_write": 3.75, "cache_read": 0.3}
					}
				}
			},
			"openai": {
				"id": "openai",
				"name": "OpenAI",
				"models": {
					"gpt-4o-mini": {
						"id": "gpt-4o-mini",
						"name": "GPT-4o mini",
						"tool_call": true,
						"limit": {"context": 128000, "output": 16384},
						"cost": {"input": 0.15, "output": 0.6, "cache_read": 0.075}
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
						"limit": {"context": 1048576, "output": 65536},
						"cost": {"input": 1.25, "output": 10.0, "cache_read": 0.3125}
					}
				}
			}
		}`))
	}))
	defer catalogSrv.Close()

	// 2. Mock provider discovery endpoints (OpenAI-compat, Anthropic, Gemini).
	var gotOpenAIPath, gotOpenAIAuth string
	openaiDiscoverSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOpenAIPath = r.URL.Path
		gotOpenAIAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini"},{"id":"gpt-4o"}]}`))
	}))
	defer openaiDiscoverSrv.Close()

	var gotAnthKey, gotAnthPath string
	anthDiscoverSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAnthPath = r.URL.Path
		gotAnthKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-20250514","display_name":"Claude Sonnet 4"}]}`))
	}))
	defer anthDiscoverSrv.Close()

	var gotGemPath, gotGemQuery, gotGemHeader string
	gemDiscoverSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotGemPath = r.URL.Path
		gotGemQuery = r.URL.RawQuery
		gotGemHeader = r.Header.Get("x-goog-api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-pro","displayName":"Gemini 2.5 Pro","supportedGenerationMethods":["generateContent"]}]}`))
	}))
	defer gemDiscoverSrv.Close()

	// 3. Wire app with FakeProvider (capturing decrypted API keys & model IDs) + mock catalog.
	fp := llm.NewFakeProvider(
		// Step 1: memory_extract using inactive saved OpenAI model
		llm.FakeStreamStep{
			Chunks: []string{`[]`},
			Usage:  llm.TokenUsage{InputTokens: 1_000_000, OutputTokens: 500_000},
		},
		// Step 2: topic_compact using inactive saved Gemini model
		llm.FakeStreamStep{
			Chunks: []string{`{"summary":"Compact summary via saved inactive Gemini.","key_entities":["Fairy"]}`},
			Usage:  llm.TokenUsage{InputTokens: 1_000_000, OutputTokens: 100_000},
		},
		// Step 3: topic_compact after clearing context_compact_model_id -> borrows configured extract_model_id (V2.12)
		llm.FakeStreamStep{
			Chunks: []string{`{"summary":"Compact summary via borrowed extract model.","key_entities":["Extract"]}`},
			Usage:  llm.TokenUsage{InputTokens: 100_000, OutputTokens: 50_000},
		},
	)

	nowTime := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	catSvc := modelcatalog.New(modelcatalog.Options{
		URL:   catalogSrv.URL,
		TTL:   time.Hour,
		NowFn: func() time.Time { return nowTime },
	})

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "v17-e2e-jwt-secret-key-32-bytes!!",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        24 * time.Hour,
		LoginRateLimitMax:      100,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		BootstrapAdminNickname: "FairyOwner",
		AllowOrigin:            "*",
	}
	memStore := store.NewMemoryStore()
	memBus := realtime.NewMemoryBus()
	memCache := realtime.NewMemoryStateCache()
	usageSvc := usage.NewService(memStore)
	router := llm.NewRouter(memStore, usageSvc, nil)
	wrappedFP := wrapLegacySendMessageProvider(fp)
	router.RegisterProvider(protocol.ProviderAnthropic, wrappedFP)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrappedFP)
	router.RegisterProvider(protocol.ProviderGemini, wrappedFP)
	router.SetEmbedder(llm.NewFakeEmbedder(16))

	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, app.Options{
		LLMRouter:    router,
		ModelCatalog: catSvc,
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	if err := application.Bootstrap(ctx); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	ts := httptest.NewServer(application.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = memBus.Close()
		_ = memCache.Close()
	})
	env := &testEnv{app: application, store: memStore, bus: memBus, cache: memCache, server: ts}
	ownerToken := env.loginOwner(t).AccessToken

	// --- A. POST /v1/admin/models/lookup (exact + normalized + micro-USD conversion + miss + stale fallback) ---
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models/lookup", ownerToken, protocol.LookupModelMetadataRequest{
		Provider: protocol.ProviderAnthropic,
		ModelID:  "anthropic/claude-sonnet-4-20250514",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("lookup exact status=%d body=%s", resp.StatusCode, raw)
	}
	lk := decodeEnvelope[protocol.LookupModelMetadataResponse](t, raw).Data
	if !lk.Found || lk.Match == nil {
		t.Fatalf("expected lookup hit, got %+v", lk)
	}
	if lk.Match.ContextWindow != 200000 || lk.Match.MaxOutputTokens != 64000 ||
		lk.Match.PriceInputMicros != 3_000_000 || lk.Match.PriceOutputMicros != 15_000_000 ||
		lk.Match.PriceCacheWriteMicros != 3_750_000 || lk.Match.PriceCacheReadMicros != 300_000 ||
		!lk.Match.SupportsTools || !lk.Match.SupportsCaching {
		t.Fatalf("unexpected lookup metadata / micro-USD conversion: %+v", lk.Match)
	}

	// Unknown alias returns HTTP 200 with found=false (non-blocking)
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models/lookup", ownerToken, protocol.LookupModelMetadataRequest{
		Provider: protocol.ProviderOpenAICompat,
		ModelID:  "my-private-custom-alias-v9",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("lookup miss status=%d body=%s", resp.StatusCode, raw)
	}
	lkMiss := decodeEnvelope[protocol.LookupModelMetadataResponse](t, raw).Data
	if lkMiss.Found || lkMiss.Match != nil {
		t.Fatalf("expected Found=false for unknown alias, got %+v", lkMiss)
	}

	// Advance clock past TTL and fail upstream -> stale cache fallback still succeeds with HTTP 200 & stale=true
	nowTime = nowTime.Add(2 * time.Hour)
	catalogFail.Store(true)
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models/lookup", ownerToken, protocol.LookupModelMetadataRequest{
		Provider: protocol.ProviderOpenAICompat,
		ModelID:  "gpt-4o-mini",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stale lookup status=%d body=%s", resp.StatusCode, raw)
	}
	lkStale := decodeEnvelope[protocol.LookupModelMetadataResponse](t, raw).Data
	if !lkStale.Found || !lkStale.Stale || lkStale.Match == nil || lkStale.Match.PriceInputMicros != 150_000 {
		t.Fatalf("expected stale cache hit, got %+v", lkStale)
	}
	catalogFail.Store(false)

	// --- B. POST /v1/admin/models/discover across OpenAI, Gemini, and Anthropic (edit-mode key reuse) ---
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models/discover", ownerToken, protocol.DiscoverModelsRequest{
		Provider: protocol.ProviderOpenAICompat,
		BaseURL:  openaiDiscoverSrv.URL + "/v1",
		APIKey:   "sk-openai-discover-1111",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("discover openai status=%d body=%s", resp.StatusCode, raw)
	}
	if gotOpenAIPath != "/v1/models" || gotOpenAIAuth != "Bearer sk-openai-discover-1111" {
		t.Fatalf("openai discover req mismatch: path=%q auth=%q", gotOpenAIPath, gotOpenAIAuth)
	}
	discOAI := decodeEnvelope[protocol.DiscoverModelsResponse](t, raw).Data
	if len(discOAI.Models) != 2 {
		t.Fatalf("expected 2 openai models, got %+v", discOAI.Models)
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models/discover", ownerToken, protocol.DiscoverModelsRequest{
		Provider: protocol.ProviderGemini,
		BaseURL:  gemDiscoverSrv.URL,
		APIKey:   "AIza-gemini-discover-2222",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("discover gemini status=%d body=%s", resp.StatusCode, raw)
	}
	if gotGemPath != "/v1beta/models" || gotGemQuery != "" || gotGemHeader != "AIza-gemini-discover-2222" {
		t.Fatalf("gemini discover req mismatch: path=%q query=%q header=%q", gotGemPath, gotGemQuery, gotGemHeader)
	}
	discGem := decodeEnvelope[protocol.DiscoverModelsResponse](t, raw).Data
	if len(discGem.Models) != 1 || discGem.Models[0].ID != "gemini-2.5-pro" {
		t.Fatalf("unexpected gemini models: %+v", discGem.Models)
	}

	// --- C. Create 3 chat models: 1 active main (Anthropic) + 2 saved inactive (OpenAI mini, Gemini Pro) ---
	anthBase := anthDiscoverSrv.URL
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models", ownerToken, protocol.CreateModelRequest{
		Provider:              protocol.ProviderAnthropic,
		ProviderModelID:       "claude-sonnet-4-20250514",
		BaseURL:               &anthBase,
		APIKey:                "sk-ant-main-3333",
		DisplayName:           "Claude Sonnet 4",
		SupportsTools:         true,
		SupportsCaching:       protocol.BoolPtr(true),
		ContextWindow:         200000,
		MaxOutputTokens:       64000,
		PriceInputMicros:      3_000_000,
		PriceCacheWriteMicros: 3_750_000,
		PriceCacheReadMicros:  300_000,
		PriceOutputMicros:     15_000_000,
		IsEnabled:             true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create main model status=%d body=%s", resp.StatusCode, raw)
	}
	mainModel := decodeEnvelope[protocol.AdminModelDTO](t, raw).Data
	if strings.Contains(string(raw), "sk-ant-main-3333") || strings.Contains(string(raw), "enc:v1:") {
		t.Fatalf("create model response leaked secret/ciphertext: %s", string(raw))
	}

	// Edit-mode discover reusing existing_model_id encrypted key
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models/discover", ownerToken, protocol.DiscoverModelsRequest{
		Provider:        protocol.ProviderAnthropic,
		ExistingModelID: mainModel.ID,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("discover existing_model_id status=%d body=%s", resp.StatusCode, raw)
	}
	if gotAnthPath != "/v1/models" || gotAnthKey != "sk-ant-main-3333" {
		t.Fatalf("anthropic discover key reuse failed: path=%q key=%q", gotAnthPath, gotAnthKey)
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models", ownerToken, protocol.CreateModelRequest{
		Provider:          protocol.ProviderOpenAICompat,
		ProviderModelID:   "gpt-4o-mini",
		APIKey:            "sk-openai-extract-4444",
		DisplayName:       "GPT-4o Mini",
		ContextWindow:     128000,
		MaxOutputTokens:   16384,
		PriceInputMicros:  150_000, // $0.15 / 1M
		PriceOutputMicros: 600_000, // $0.60 / 1M
		IsEnabled:         false,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create extract model status=%d body=%s", resp.StatusCode, raw)
	}
	extractModel := decodeEnvelope[protocol.AdminModelDTO](t, raw).Data

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models", ownerToken, protocol.CreateModelRequest{
		Provider:          protocol.ProviderGemini,
		ProviderModelID:   "gemini-2.5-pro",
		APIKey:            "AIza-gemini-compact-5555",
		DisplayName:       "Gemini 2.5 Pro",
		ContextWindow:     1048576,
		MaxOutputTokens:   65536,
		PriceInputMicros:  1_250_000, // $1.25 / 1M
		PriceOutputMicros: 10_000_000, // $10.00 / 1M
		IsEnabled:         false,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create compact model status=%d body=%s", resp.StatusCode, raw)
	}
	compactModel := decodeEnvelope[protocol.AdminModelDTO](t, raw).Data

	// --- D. Assign inactive saved models to extract & compact + verify 409 guards ---
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/admin/settings", ownerToken, protocol.UpdateSystemSettingsRequest{
		ExtractModelID:        &extractModel.ID,
		ContextCompactModelID: &compactModel.ID,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch settings status=%d body=%s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "usd_to_cny") {
		t.Fatalf("settings response must not contain usd_to_cny: %s", string(raw))
	}
	settingsDTO := decodeEnvelope[protocol.SystemSettingsDTO](t, raw).Data
	if settingsDTO.DefaultChatModelID == nil || *settingsDTO.DefaultChatModelID != mainModel.ID {
		t.Fatalf("expected default_chat_model_id=%s, got %+v", mainModel.ID, settingsDTO.DefaultChatModelID)
	}

	// Cannot disable sole active main model
	f := false
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/admin/models/"+mainModel.ID, ownerToken, protocol.UpdateModelRequest{
		IsEnabled: &f,
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 disabling active model, got %d %s", resp.StatusCode, raw)
	}

	// Cannot delete active main model
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/admin/models/"+mainModel.ID, ownerToken, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 deleting active model, got %d %s", resp.StatusCode, raw)
	}

	// Cannot delete inactive model referenced by extract_model_id / context_compact_model_id
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/admin/models/"+extractModel.ID, ownerToken, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 deleting extract-referenced model, got %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/admin/models/"+compactModel.ID, ownerToken, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 deleting compact-referenced model, got %d %s", resp.StatusCode, raw)
	}

	// --- E. Background worker runs inactive saved models with decrypted API keys & accurate USD billing ---
	owner, _ := memStore.GetUserByEmail(ctx, "owner@fairy.test")
	bots, _ := memStore.ListBots(ctx, owner.ID, "")
	bot := bots[0]

	seg1, _ := memStore.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       uuid.NewString(),
		BotID:    bot.ID,
		UserID:   owner.ID,
		StartSeq: 1,
		EndSeq:   2,
		Status:   store.TopicSegmentClosed,
	})
	_, _ = memStore.CreateMessage(ctx, store.Message{
		ID:      uuid.NewString(),
		BotID:   bot.ID,
		UserID:  owner.ID,
		Role:    protocol.MessageRoleUser,
		Content: "Let's test inactive saved background models.",
		Status:  protocol.MessageStatusCompleted,
	})
	_, _ = memStore.CreateMessage(ctx, store.Message{
		ID:      uuid.NewString(),
		BotID:   bot.ID,
		UserID:  owner.ID,
		Role:    protocol.MessageRoleAssistant,
		Content: "Sure thing!",
		Status:  protocol.MessageStatusCompleted,
	})

	now := time.Now().UTC()
	extractPayload, _ := json.Marshal(map[string]any{"user_id": owner.ID, "bot_id": bot.ID})
	_, _ = memStore.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "v17-extract-1",
		Payload:   extractPayload,
		RunAfter:  now,
	})
	compactPayload1, _ := json.Marshal(map[string]any{"user_id": owner.ID, "bot_id": bot.ID, "segment_id": seg1.ID})
	_, _ = memStore.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindTopicCompact,
		DedupeKey: "v17-compact-1",
		Payload:   compactPayload1,
		RunAfter:  now.Add(time.Millisecond),
	})

	for i := 0; i < 2; i++ {
		if processed, err := application.Worker.ProcessOne(ctx, now.Add(time.Second)); err != nil || !processed {
			t.Fatalf("worker ProcessOne %d: processed=%v err=%v", i, processed, err)
		}
	}

	reqs := fp.CapturedRequests()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 worker LLM requests, got %d", len(reqs))
	}
	if reqs[0].Model.ProviderModelID != "gpt-4o-mini" || reqs[0].Model.APIKeyRef != "sk-openai-extract-4444" {
		t.Fatalf("extract worker call expected inactive gpt-4o-mini with decrypted key, got model=%q key=%q",
			reqs[0].Model.ProviderModelID, reqs[0].Model.APIKeyRef)
	}
	if reqs[1].Model.ProviderModelID != "gemini-2.5-pro" || reqs[1].Model.APIKeyRef != "AIza-gemini-compact-5555" {
		t.Fatalf("compact worker call expected inactive gemini-2.5-pro with decrypted key, got model=%q key=%q",
			reqs[1].Model.ProviderModelID, reqs[1].Model.APIKeyRef)
	}

	// --- F. Activate another model atomically (POST /v1/admin/models/{id}/activate), clear compact_model_id -> follows new active model ---
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models/"+extractModel.ID+"/activate", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("activate model status=%d body=%s", resp.StatusCode, raw)
	}
	actResp := decodeEnvelope[protocol.ActivateModelResponse](t, raw).Data
	if actResp.Model.ID != extractModel.ID || !actResp.Model.IsEnabled || !actResp.Model.IsDefault {
		t.Fatalf("unexpected activate response: %+v", actResp.Model)
	}
	// GET /v1/models (user-facing enabled list) must return ONLY the 1 active model!
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/models", ownerToken, nil)
	userModels := decodeEnvelope[protocol.ListModelsResponse](t, raw).Data.Models
	if len(userModels) != 1 || userModels[0].ID != extractModel.ID {
		t.Fatalf("expected exactly 1 enabled model (%s) in /v1/models, got %+v", extractModel.ID, userModels)
	}

	// Clear context_compact_model_id -> "" (V2.12: topic_compact borrows configured extract_model_id = extractModel)
	empty := ""
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/admin/settings", ownerToken, protocol.UpdateSystemSettingsRequest{
		ContextCompactModelID: &empty,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear context_compact_model_id status=%d body=%s", resp.StatusCode, raw)
	}

	// Now compactModel is inactive and unreferenced -> DELETE succeeds!
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/admin/models/"+compactModel.ID, ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete unreferenced inactive compactModel status=%d body=%s", resp.StatusCode, raw)
	}

	// Run a 3rd background topic_compact job -> must borrow configured extract_model_id (gpt-4o-mini)!
	seg2, _ := memStore.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       uuid.NewString(),
		BotID:    bot.ID,
		UserID:   owner.ID,
		StartSeq: 1,
		EndSeq:   2,
		Status:   store.TopicSegmentClosed,
	})
	compactPayload2, _ := json.Marshal(map[string]any{"user_id": owner.ID, "bot_id": bot.ID, "segment_id": seg2.ID})
	_, _ = memStore.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindTopicCompact,
		DedupeKey: "v17-compact-2",
		Payload:   compactPayload2,
		RunAfter:  now,
	})
	if processed, err := application.Worker.ProcessOne(ctx, now.Add(time.Second)); err != nil || !processed {
		t.Fatalf("worker ProcessOne 3: processed=%v err=%v", processed, err)
	}
	reqs = fp.CapturedRequests()
	if len(reqs) != 3 || reqs[2].Model.ProviderModelID != "gpt-4o-mini" {
		t.Fatalf("expected 3rd compact call to follow active gpt-4o-mini, got %+v", reqs)
	}

	// --- G. Pure USD verification on /v1/usage/me and /v1/admin/usage ---
	// Job 1 (gpt-4o-mini): 1M in @ $0.15 + 0.5M out @ $0.60 = 150_000 + 300_000 = 450_000 micro-USD
	// Job 2 (gemini-2.5-pro): 1M in @ $1.25 + 0.1M out @ $10.00 = 1_250_000 + 1_000_000 = 2_250_000 micro-USD
	// Job 3 (gpt-4o-mini): 0.1M in @ $0.15 + 0.05M out @ $0.60 = 15_000 + 30_000 = 45_000 micro-USD
	// Total = 2_745_000 micro-USD ($2.745)
	const wantTotalMicros int64 = 2_745_000

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/usage/me", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/usage/me status=%d body=%s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "usd_to_cny_rate") || strings.Contains(string(raw), "cost_cny_micros") {
		t.Fatalf("/v1/usage/me leaked currency fields: %s", raw)
	}
	meUsage := decodeEnvelope[protocol.UserUsageResponse](t, raw).Data
	if meUsage.AllTime.Total.CostUSDMicros != wantTotalMicros {
		t.Fatalf("/v1/usage/me total = %d, want %d", meUsage.AllTime.Total.CostUSDMicros, wantTotalMicros)
	}

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/admin/usage", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/admin/usage status=%d body=%s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "usd_to_cny_rate") || strings.Contains(string(raw), "cost_cny_micros") {
		t.Fatalf("/v1/admin/usage leaked currency fields: %s", raw)
	}
	admUsage := decodeEnvelope[protocol.AdminUsageResponse](t, raw).Data
	if admUsage.Total.CostUSDMicros != wantTotalMicros {
		t.Fatalf("/v1/admin/usage total = %d, want %d", admUsage.Total.CostUSDMicros, wantTotalMicros)
	}

	// --- H. RBAC guard: non-admin regular user MUST receive 403 on V1.7 admin model endpoints ---
	memberResp, memberRaw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "member-v17@fairy.test",
		Password: "MemberPassword123!",
		Nickname: "RegularMember",
	})
	if memberResp.StatusCode != http.StatusCreated {
		t.Fatalf("register member status=%d body=%s", memberResp.StatusCode, memberRaw)
	}
	memberID := decodeEnvelope[protocol.RegisterResponse](t, memberRaw).Data.User.ID
	approveResp, approveRaw := env.doJSON(t, http.MethodPost, "/v1/admin/users/"+memberID+"/approve", ownerToken, nil)
	if approveResp.StatusCode != http.StatusOK {
		t.Fatalf("approve member status=%d body=%s", approveResp.StatusCode, approveRaw)
	}
	loginResp, loginRaw := env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "member-v17@fairy.test",
		Password: "MemberPassword123!",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login member status=%d body=%s", loginResp.StatusCode, loginRaw)
	}
	memberToken := decodeEnvelope[protocol.AuthTokenResponse](t, loginRaw).Data.AccessToken

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models/discover", memberToken, protocol.DiscoverModelsRequest{
		Provider: protocol.ProviderOpenAICompat,
		BaseURL:  openaiDiscoverSrv.URL,
		APIKey:   "sk-member-forbidden",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin /v1/admin/models/discover status=%d, want 403 (body=%s)", resp.StatusCode, raw)
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models/lookup", memberToken, protocol.LookupModelMetadataRequest{
		Provider: protocol.ProviderAnthropic,
		ModelID:  "claude-sonnet-4-20250514",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin /v1/admin/models/lookup status=%d, want 403 (body=%s)", resp.StatusCode, raw)
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models/"+mainModel.ID+"/activate", memberToken, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin /v1/admin/models/{id}/activate status=%d, want 403 (body=%s)", resp.StatusCode, raw)
	}
}
