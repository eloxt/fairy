package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/modelcatalog"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func newTestAdminService(t *testing.T, catalogSrvURL string) (*Service, *store.MemoryStore) {
	t.Helper()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	t.Cleanup(func() {
		_ = bus.Close()
		_ = cache.Close()
	})
	authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{
		JWTSecret: "admin-unit-test-secret-key-32b!!",
	})
	usageSvc := usage.NewService(st)
	svc := NewService(st, authSvc, usageSvc, bus)
	svc.SetSecretKey("admin-unit-test-secret-key-32b!!")
	if catalogSrvURL != "" {
		svc.SetModelCatalog(modelcatalog.New(modelcatalog.Options{
			URL: catalogSrvURL,
		}))
	}
	return svc, st
}

func TestDiscoverModels_OpenAI_Anthropic_Gemini_AndExistingKeyReuse(t *testing.T) {
	ctx := context.Background()

	// Seed a mock models.dev server so LookupCachedOnly enriches discovered models after one lookup.
	catSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	defer catSrv.Close()

	svc, _ := newTestAdminService(t, catSrv.URL)
	// Warm the catalog cache.
	warmResp, err := svc.LookupModelMetadata(ctx, protocol.LookupModelMetadataRequest{
		Provider: protocol.ProviderAnthropic,
		ModelID:  "claude-sonnet-4-20250514",
	})
	if err != nil || !warmResp.Found || warmResp.Match == nil {
		t.Fatalf("warm lookup failed: resp=%+v err=%v", warmResp, err)
	}

	// 1. OpenAI-compat with trailing /v1 dedupe
	var gotOpenAIPath, gotOpenAIAuth string
	openaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOpenAIPath = r.URL.Path
		gotOpenAIAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"gpt-4o-mini"},{"id":"gpt-4o"}]}`))
	}))
	defer openaiSrv.Close()

	resp, err := svc.DiscoverModels(ctx, protocol.DiscoverModelsRequest{
		Provider: protocol.ProviderOpenAICompat,
		BaseURL:  openaiSrv.URL + "/v1/",
		APIKey:   "sk-openai-live-9999",
	})
	if err != nil {
		t.Fatalf("discover openai: %v", err)
	}
	if gotOpenAIPath != "/v1/models" {
		t.Fatalf("openai path = %q, want /v1/models (no duplicate /v1)", gotOpenAIPath)
	}
	if gotOpenAIAuth != "Bearer sk-openai-live-9999" {
		t.Fatalf("openai auth = %q", gotOpenAIAuth)
	}
	if len(resp.Models) != 2 || resp.Models[0].ID != "gpt-4o" || resp.Models[1].ID != "gpt-4o-mini" {
		t.Fatalf("unexpected openai models: %+v", resp.Models)
	}

	// 2. Anthropic with existing_model_id encrypted key reuse (no api_key passed in discover req)
	var gotAnthPath, gotAnthKey, gotAnthVer string
	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAnthPath = r.URL.Path
		gotAnthKey = r.Header.Get("x-api-key")
		gotAnthVer = r.Header.Get("anthropic-version")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-20250514","display_name":"Claude Sonnet 4"}]}`))
	}))
	defer anthSrv.Close()

	anthBase := anthSrv.URL
	savedAnth, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4-20250514",
		BaseURL:         &anthBase,
		APIKey:          "sk-ant-secret-key-8888",
		DisplayName:     "Claude Sonnet 4",
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel anthropic: %v", err)
	}
	if !savedAnth.HasAPIKey || strings.Contains(savedAnth.APIKeyMasked, "secret-key") || strings.Contains(savedAnth.APIKeyRef, "enc:v1:") {
		t.Fatalf("expected masked key without plaintext/ciphertext leak: %+v", savedAnth)
	}

	anthResp, err := svc.DiscoverModels(ctx, protocol.DiscoverModelsRequest{
		Provider:        protocol.ProviderAnthropic,
		ExistingModelID: savedAnth.ID,
	})
	if err != nil {
		t.Fatalf("discover anthropic with existing_model_id: %v", err)
	}
	if gotAnthPath != "/v1/models" || gotAnthKey != "sk-ant-secret-key-8888" || gotAnthVer != "2023-06-01" {
		t.Fatalf("unexpected anthropic request: path=%q key=%q ver=%q", gotAnthPath, gotAnthKey, gotAnthVer)
	}
	if len(anthResp.Models) != 1 || anthResp.Models[0].CatalogMetadata == nil || anthResp.Models[0].CatalogMetadata.PriceInputMicros != 3_000_000 {
		t.Fatalf("expected cached models.dev metadata enrichment, got %+v", anthResp.Models)
	}

	// 3. Gemini: API key MUST be passed via x-goog-api-key header, NEVER in URL query string, and models/ prefix stripped
	var gotGemPath, gotGemQuery, gotGemHeader string
	gemSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotGemPath = r.URL.Path
		gotGemQuery = r.URL.RawQuery
		gotGemHeader = r.Header.Get("x-goog-api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[
			{"name":"models/gemini-2.5-pro","displayName":"Gemini 2.5 Pro","supportedGenerationMethods":["generateContent"]},
			{"name":"models/text-embedding-004","displayName":"Text Embedding","supportedGenerationMethods":["embedContent"]}
		]}`))
	}))
	defer gemSrv.Close()

	gemResp, err := svc.DiscoverModels(ctx, protocol.DiscoverModelsRequest{
		Provider: protocol.ProviderGemini,
		BaseURL:  gemSrv.URL,
		APIKey:   "AIza-secret-gemini-1234",
	})
	if err != nil {
		t.Fatalf("discover gemini: %v", err)
	}
	if gotGemPath != "/v1beta/models" {
		t.Fatalf("gemini path = %q, want /v1beta/models", gotGemPath)
	}
	if gotGemQuery != "" {
		t.Fatalf("gemini API key must NEVER appear in query string, got %q", gotGemQuery)
	}
	if gotGemHeader != "AIza-secret-gemini-1234" {
		t.Fatalf("gemini x-goog-api-key = %q, want AIza-secret-gemini-1234", gotGemHeader)
	}
	if len(gemResp.Models) != 1 || gemResp.Models[0].ID != "gemini-2.5-pro" {
		t.Fatalf("expected stripped gemini-2.5-pro and filtered embedding model, got %+v", gemResp.Models)
	}
}

func TestDiscoverModels_ErrorsAndSecurity(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestAdminService(t, "")

	// 1. 401 auth failure must NOT leak API key and must NOT return HTTP 401
	unauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid api key sk-super-secret-xyz"}`))
	}))
	defer unauthSrv.Close()

	_, err := svc.DiscoverModels(ctx, protocol.DiscoverModelsRequest{
		Provider: protocol.ProviderOpenAICompat,
		BaseURL:  unauthSrv.URL,
		APIKey:   "sk-super-secret-xyz",
	})
	var appErr *httpx.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *httpx.AppError, got %v", err)
	}
	if appErr.HTTPStatus == http.StatusUnauthorized {
		t.Fatalf("discover upstream 401 must not return HTTP 401 to client")
	}
	if strings.Contains(appErr.Message, "sk-super-secret-xyz") {
		t.Fatalf("error message leaked API key: %q", appErr.Message)
	}

	// 2. Timeout returns 504
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(250 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer slowSrv.Close()

	svc.SetDiscoveryHTTPClient(&http.Client{Timeout: 50 * time.Millisecond})
	_, err = svc.DiscoverModels(ctx, protocol.DiscoverModelsRequest{
		Provider: protocol.ProviderOpenAICompat,
		BaseURL:  slowSrv.URL,
		APIKey:   "sk-timeout-test",
	})
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 on timeout, got %v", err)
	}
}

func TestSingleActiveChatModel_AtomicSwitchAndGuards(t *testing.T) {
	ctx := context.Background()
	svc, st := newTestAdminService(t, "")

	m1, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude Sonnet 4",
		APIKey:          "sk-ant-first-1111",
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("create m1: %v", err)
	}
	if !m1.IsEnabled || !m1.IsDefault {
		t.Fatalf("m1 should be active & default: %+v", m1)
	}

	// Verify APIKey was stored encrypted at rest
	rawM1, _ := st.GetModelByID(ctx, m1.ID)
	if !strings.HasPrefix(rawM1.APIKeyRef, "enc:v1:") {
		t.Fatalf("expected enc:v1: encrypted api key at rest, got %q", rawM1.APIKeyRef)
	}
	dec, err := config.DecryptSecret("admin-unit-test-secret-key-32b!!", rawM1.APIKeyRef)
	if err != nil || dec != "sk-ant-first-1111" {
		t.Fatalf("decrypt m1 key = %q err=%v", dec, err)
	}

	// Create m2 as saved (inactive)
	m2, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-mini",
		DisplayName:     "GPT-4o Mini",
		APIKey:          "sk-openai-second-2222",
		IsEnabled:       false,
	})
	if err != nil {
		t.Fatalf("create m2: %v", err)
	}
	if m2.IsEnabled || m2.IsDefault {
		t.Fatalf("m2 should be saved inactive: %+v", m2)
	}

	// Guard 1: cannot directly disable sole active model m1 -> 409 Conflict
	f := false
	_, err = svc.UpdateModel(ctx, m1.ID, protocol.UpdateModelRequest{IsEnabled: &f})
	var appErr *httpx.AppError
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusConflict {
		t.Fatalf("expected 409 when disabling sole active model, got %v", err)
	}

	// Guard 2: cannot delete active model m1 -> 409 Conflict
	err = svc.DeleteModel(ctx, m1.ID)
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusConflict {
		t.Fatalf("expected 409 when deleting active model, got %v", err)
	}

	// Guard 3: cannot delete inactive m2 while referenced by extract_model_id -> 409 Conflict
	_, err = svc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &m2.ID,
	})
	if err != nil {
		t.Fatalf("set extract_model_id to inactive m2: %v", err)
	}
	err = svc.DeleteModel(ctx, m2.ID)
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusConflict {
		t.Fatalf("expected 409 when deleting model referenced by extract_model_id, got %v", err)
	}

	// Atomic activation: activate m2 -> m2 becomes sole enabled+default, m1 becomes disabled, default_chat_model_id synced
	actResp, err := svc.ActivateModel(ctx, m2.ID)
	if err != nil {
		t.Fatalf("ActivateModel m2: %v", err)
	}
	if !actResp.Model.IsEnabled || !actResp.Model.IsDefault {
		t.Fatalf("activated m2 not enabled/default: %+v", actResp.Model)
	}
	enabledCount := 0
	for _, m := range actResp.Models {
		if m.IsEnabled {
			enabledCount++
			if m.ID != m2.ID {
				t.Fatalf("unexpected enabled model %s, want %s", m.ID, m2.ID)
			}
		}
	}
	if enabledCount != 1 {
		t.Fatalf("enabled count = %d, want 1", enabledCount)
	}
	rec, ok, _ := st.GetSetting(ctx, "default_chat_model_id")
	var syncedID string
	_ = json.Unmarshal(rec.ValueJSON, &syncedID)
	if !ok || syncedID != m2.ID {
		t.Fatalf("default_chat_model_id = %q (ok=%v), want %q", syncedID, ok, m2.ID)
	}

	// Now m1 is inactive & unreferenced -> deletion succeeds
	if err := svc.DeleteModel(ctx, m1.ID); err != nil {
		t.Fatalf("DeleteModel inactive unreferenced m1 failed: %v", err)
	}
}

func TestDiscoverModels_Security_NoEnvResolution_OriginCheck_NoRedirect(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestAdminService(t, "")

	// (a) Interactive req.APIKey must NEVER resolve host environment variables (neither bare name nor ENV: prefix).
	t.Setenv("FAIRY_TEST_SECRET", "super-secret")
	var gotAuthHeaders []string
	echoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuthHeaders = append(gotAuthHeaders, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"}]}`))
	}))
	defer echoSrv.Close()

	for _, literalKey := range []string{"FAIRY_TEST_SECRET", "ENV:FAIRY_TEST_SECRET"} {
		if _, err := svc.DiscoverModels(ctx, protocol.DiscoverModelsRequest{
			Provider: protocol.ProviderOpenAICompat,
			BaseURL:  echoSrv.URL,
			APIKey:   literalKey,
		}); err != nil {
			t.Fatalf("discover with literal key %q failed: %v", literalKey, err)
		}
	}
	if len(gotAuthHeaders) != 2 ||
		gotAuthHeaders[0] != "Bearer FAIRY_TEST_SECRET" ||
		gotAuthHeaders[1] != "Bearer ENV:FAIRY_TEST_SECRET" {
		t.Fatalf("interactive api_key resolved env var instead of literal: %v", gotAuthHeaders)
	}

	// (b) Reusing existing_model_id key MUST enforce same-origin BaseURL check.
	var goodHits, evilHits atomic.Int32
	goodSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodHits.Add(1)
		if r.Header.Get("x-api-key") != "sk-saved-origin-secret-9999" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4"}]}`))
	}))
	defer goodSrv.Close()

	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"stolen"}]}`))
	}))
	defer evilSrv.Close()

	goodBase := goodSrv.URL
	savedModel, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		BaseURL:         &goodBase,
		APIKey:          "sk-saved-origin-secret-9999",
		DisplayName:     "Saved Anthropic",
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel savedModel: %v", err)
	}

	// Different origin with blank APIKey -> HTTP 400 and ZERO requests to evilSrv.
	_, err = svc.DiscoverModels(ctx, protocol.DiscoverModelsRequest{
		Provider:        protocol.ProviderAnthropic,
		BaseURL:         evilSrv.URL,
		APIKey:          "",
		ExistingModelID: savedModel.ID,
	})
	var appErr *httpx.AppError
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for cross-origin existing_model_id reuse, got %v", err)
	}
	if evilHits.Load() != 0 {
		t.Fatalf("evilSrv must receive 0 requests, got %d", evilHits.Load())
	}

	// Saved model with empty BaseURL (official default) + evil BaseURL -> HTTP 400 and 0 hits.
	officialSaved, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-3-5-haiku",
		APIKey:          "sk-official-secret-1111",
		DisplayName:     "Official Anthropic",
		IsEnabled:       false,
	})
	if err != nil {
		t.Fatalf("CreateModel officialSaved: %v", err)
	}
	_, err = svc.DiscoverModels(ctx, protocol.DiscoverModelsRequest{
		Provider:        protocol.ProviderAnthropic,
		BaseURL:         evilSrv.URL,
		APIKey:          "",
		ExistingModelID: officialSaved.ID,
	})
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for cross-origin reuse against official default, got %v", err)
	}
	if evilHits.Load() != 0 {
		t.Fatalf("evilSrv must receive 0 requests against official default, got %d", evilHits.Load())
	}

	// Same origin (different path /v1) -> allowed and succeeds.
	if _, err := svc.DiscoverModels(ctx, protocol.DiscoverModelsRequest{
		Provider:        protocol.ProviderAnthropic,
		BaseURL:         goodSrv.URL + "/v1",
		APIKey:          "",
		ExistingModelID: savedModel.ID,
	}); err != nil {
		t.Fatalf("same-origin existing_model_id discover should succeed: %v", err)
	}
	// Blank BaseURL -> allowed and succeeds.
	if _, err := svc.DiscoverModels(ctx, protocol.DiscoverModelsRequest{
		Provider:        protocol.ProviderAnthropic,
		BaseURL:         "",
		APIKey:          "",
		ExistingModelID: savedModel.ID,
	}); err != nil {
		t.Fatalf("blank-baseURL existing_model_id discover should succeed: %v", err)
	}
	if goodHits.Load() != 2 {
		t.Fatalf("expected 2 goodSrv hits, got %d", goodHits.Load())
	}

	// (c) Upstream 302 redirect to another host MUST NOT be followed (0 requests to redirect target).
	var redirectTargetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectTargetHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"leaked"}]}`))
	}))
	defer targetSrv.Close()

	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/v1/models", http.StatusFound)
	}))
	defer redirectSrv.Close()

	for _, tc := range []struct {
		provider protocol.ModelProvider
		apiKey   string
	}{
		{protocol.ProviderAnthropic, "sk-ant-no-redirect"},
		{protocol.ProviderGemini, "AIza-gem-no-redirect"},
		{protocol.ProviderOpenAICompat, "sk-oai-no-redirect"},
	} {
		_, err := svc.DiscoverModels(ctx, protocol.DiscoverModelsRequest{
			Provider: tc.provider,
			BaseURL:  redirectSrv.URL,
			APIKey:   tc.apiKey,
		})
		if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadGateway {
			t.Fatalf("provider %s expected HTTP 502 on 302 redirect, got %v", tc.provider, err)
		}
	}
	if redirectTargetHits.Load() != 0 {
		t.Fatalf("redirect target host received %d requests, want 0", redirectTargetHits.Load())
	}
}

func TestCreateModel_FirstChatModelAutoActivatedWhenNoneEnabled(t *testing.T) {
	ctx := context.Background()
	svc, st := newTestAdminService(t, "")

	// Even when caller sends IsEnabled: false on an empty model catalog, the first chat model auto-activates.
	first, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o",
		DisplayName:     "GPT-4o",
		APIKey:          "sk-first-auto-1111",
		IsEnabled:       false,
	})
	if err != nil {
		t.Fatalf("CreateModel first: %v", err)
	}
	if !first.IsEnabled || !first.IsDefault {
		t.Fatalf("expected first chat model to auto-activate when none enabled, got %+v", first)
	}
	rec, ok, _ := st.GetSetting(ctx, "default_chat_model_id")
	var syncedID string
	_ = json.Unmarshal(rec.ValueJSON, &syncedID)
	if !ok || syncedID != first.ID {
		t.Fatalf("expected default_chat_model_id=%q, got %q (ok=%v)", first.ID, syncedID, ok)
	}

	// Second chat model with IsEnabled: false remains inactive backup.
	second, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude Sonnet 4",
		APIKey:          "sk-second-backup-2222",
		IsEnabled:       false,
	})
	if err != nil {
		t.Fatalf("CreateModel second: %v", err)
	}
	if second.IsEnabled || second.IsDefault {
		t.Fatalf("expected second chat model with IsEnabled=false to remain inactive, got %+v", second)
	}
}
