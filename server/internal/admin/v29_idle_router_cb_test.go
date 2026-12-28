package admin

import (
	"context"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestAdminService_ClearsIdleTopicRouterCircuitOnExtractModelChanges(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{JWTSecret: "test-jwt-secret"})
	usageSvc := usage.NewService(st)
	adminSvc := NewService(st, authSvc, usageSvc, bus)
	adminSvc.SetSecretKey("test-admin-secret-key-32-bytes!!")
	adminSvc.SetStateCache(cache)

	mMain, err := st.CreateModel(ctx, store.Model{
		ID:              "m-main",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o",
		DisplayName:     "GPT-4o",
		IsDefault:       true,
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel mMain: %v", err)
	}
	mExt1, err := st.CreateModel(ctx, store.Model{
		ID:              "m-ext-1",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-mini",
		DisplayName:     "GPT-4o Mini",
		IsDefault:       false,
		IsEnabled:       false,
	})
	if err != nil {
		t.Fatalf("CreateModel mExt1: %v", err)
	}
	mExt2, err := st.CreateModel(ctx, store.Model{
		ID:              "m-ext-2",
		Provider:        protocol.ProviderGemini,
		ProviderModelID: "gemini-2.5-flash",
		DisplayName:     "Gemini 2.5 Flash",
		IsDefault:       false,
		IsEnabled:       false,
	})
	if err != nil {
		t.Fatalf("CreateModel mExt2: %v", err)
	}

	// Configure mExt1 as extract_model_id.
	ext1ID := mExt1.ID
	if _, err := adminSvc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &ext1ID,
	}); err != nil {
		t.Fatalf("UpdateSystemSettings mExt1: %v", err)
	}

	cbKey1 := idleTopicRouterCircuitKey(mExt1.ID)
	cbKey2 := idleTopicRouterCircuitKey(mExt2.ID)
	payload := []byte(`{"failures":3,"open_until":"2099-01-01T00:00:00Z"}`)

	// Seed open circuit breaker for mExt1.
	if err := cache.SetKV(ctx, cbKey1, payload, 30*time.Minute); err != nil {
		t.Fatalf("SetKV cbKey1: %v", err)
	}

	// 1. Updating an unrelated model (mMain) must NOT clear mExt1's circuit breaker.
	newMainKey := "sk-main-updated"
	if _, err := adminSvc.UpdateModel(ctx, mMain.ID, protocol.UpdateModelRequest{APIKey: &newMainKey}); err != nil {
		t.Fatalf("UpdateModel mMain: %v", err)
	}
	if _, ok, _ := cache.GetKV(ctx, cbKey1); !ok {
		t.Fatalf("expected cbKey1 to remain intact after unrelated model edit")
	}

	// 2. Updating mExt1's API key MUST clear mExt1's circuit breaker immediately.
	newExtKey := "sk-ext-fixed"
	if _, err := adminSvc.UpdateModel(ctx, mExt1.ID, protocol.UpdateModelRequest{APIKey: &newExtKey}); err != nil {
		t.Fatalf("UpdateModel mExt1: %v", err)
	}
	if _, ok, _ := cache.GetKV(ctx, cbKey1); ok {
		t.Fatalf("expected cbKey1 to be cleared after updating extract model credentials")
	}

	// 3. Switching extract_model_id from mExt1 -> mExt2 clears BOTH previous and new circuit keys.
	_ = cache.SetKV(ctx, cbKey1, payload, 30*time.Minute)
	_ = cache.SetKV(ctx, cbKey2, payload, 30*time.Minute)
	ext2ID := mExt2.ID
	if _, err := adminSvc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &ext2ID,
	}); err != nil {
		t.Fatalf("UpdateSystemSettings mExt2: %v", err)
	}
	if _, ok, _ := cache.GetKV(ctx, cbKey1); ok {
		t.Fatalf("expected previous cbKey1 to be cleared on extract_model_id switch")
	}
	if _, ok, _ := cache.GetKV(ctx, cbKey2); ok {
		t.Fatalf("expected new cbKey2 to be cleared on extract_model_id switch")
	}
}
