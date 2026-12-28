package admin

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestAdminService_SystemSettingsReturnsExtractHealthAndAutoResetsOnModelChanges(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{JWTSecret: "test-jwt-secret"})
	usageSvc := usage.NewService(st)
	adminSvc := NewService(st, authSvc, usageSvc, bus)
	adminSvc.SetSecretKey("test-admin-secret-key-32-bytes!!")
	adminSvc.SetStateCache(cache)
	tracker := memory.NewExtractHealthTracker(st, cache)
	adminSvc.SetExtractHealthTracker(tracker)

	m1, err := st.CreateModel(ctx, store.Model{
		ID:              "m-chat-1",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o",
		DisplayName:     "GPT-4o",
		IsDefault:       true,
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel m1: %v", err)
	}
	m2, err := st.CreateModel(ctx, store.Model{
		ID:              "m-extract-2",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-mini",
		DisplayName:     "GPT-4o Mini",
		IsDefault:       false,
		IsEnabled:       false,
	})
	if err != nil {
		t.Fatalf("CreateModel m2: %v", err)
	}

	// 1. Initial empty health surfaced on both GetSystemSettings and GetSystemSettingsV25.
	sysV25, err := adminSvc.GetSystemSettingsV25(ctx)
	if err != nil {
		t.Fatalf("GetSystemSettingsV25: %v", err)
	}
	if sysV25.MemoryExtractHealth == nil || sysV25.MemoryExtractHealth.Status != protocol.MemoryExtractHealthEmpty {
		t.Fatalf("expected initial memory_extract_health status=empty, got %+v", sysV25.MemoryExtractHealth)
	}

	// 2. Simulate 3 consecutive failures -> degraded health with sanitized Chinese summary.
	for i := 0; i < 3; i++ {
		if _, err := tracker.RecordFailure(ctx, errors.New("api error 401 Bearer sk-secret-leak-test")); err != nil {
			t.Fatalf("RecordFailure %d: %v", i, err)
		}
	}
	sysDTO, err := adminSvc.GetSystemSettings(ctx)
	if err != nil {
		t.Fatalf("GetSystemSettings: %v", err)
	}
	if sysDTO.MemoryExtractHealth == nil ||
		sysDTO.MemoryExtractHealth.Status != protocol.MemoryExtractHealthDegraded ||
		sysDTO.MemoryExtractHealth.ConsecutiveFailures != 3 ||
		!strings.Contains(sysDTO.MemoryExtractHealth.LastErrorSummary, "401") ||
		strings.Contains(sysDTO.MemoryExtractHealth.LastErrorSummary, "sk-secret") {
		t.Fatalf("unexpected degraded health DTO: %+v", sysDTO.MemoryExtractHealth)
	}

	// 3. Updating extract_model_id via UpdateSystemSettings auto-resets health!
	extID := m2.ID
	updatedSys, err := adminSvc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &extID,
	})
	if err != nil {
		t.Fatalf("UpdateSystemSettings(extract_model_id): %v", err)
	}
	if updatedSys.MemoryExtractHealth == nil || updatedSys.MemoryExtractHealth.ConsecutiveFailures != 0 || updatedSys.MemoryExtractHealth.Status == protocol.MemoryExtractHealthDegraded {
		t.Fatalf("expected extract health auto-reset on extract_model_id update, got %+v", updatedSys.MemoryExtractHealth)
	}

	// 4. Updating the configured extract model's API key via UpdateModel auto-resets health!
	for i := 0; i < 3; i++ {
		_, _ = tracker.RecordFailure(ctx, errors.New("api error 403 forbidden"))
	}
	newKey := "sk-new-valid-key"
	if _, err := adminSvc.UpdateModel(ctx, m2.ID, protocol.UpdateModelRequest{APIKey: &newKey}); err != nil {
		t.Fatalf("UpdateModel(m2): %v", err)
	}
	sysDTO, _ = adminSvc.GetSystemSettings(ctx)
	if sysDTO.MemoryExtractHealth == nil || sysDTO.MemoryExtractHealth.ConsecutiveFailures != 0 {
		t.Fatalf("expected extract health auto-reset on extract model APIKey update, got %+v", sysDTO.MemoryExtractHealth)
	}

	// 5. Updating an unrelated model (m1 while extract_model_id=m2) does NOT erroneously clear failures.
	for i := 0; i < 3; i++ {
		_, _ = tracker.RecordFailure(ctx, errors.New("api error 429 rate limited"))
	}
	otherURL := "https://api.example.com/v1"
	if _, err := adminSvc.UpdateModel(ctx, m1.ID, protocol.UpdateModelRequest{BaseURL: &otherURL}); err != nil {
		t.Fatalf("UpdateModel(m1): %v", err)
	}
	sysDTO, _ = adminSvc.GetSystemSettings(ctx)
	if sysDTO.MemoryExtractHealth == nil || sysDTO.MemoryExtractHealth.ConsecutiveFailures != 3 {
		t.Fatalf("expected unrelated model edit to preserve extract health failures, got %+v", sysDTO.MemoryExtractHealth)
	}

	// 6. When extract_model_id is cleared (follows default chat model), ActivateModel auto-resets health!
	empty := ""
	_, err = adminSvc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{ExtractModelID: &empty})
	if err != nil {
		t.Fatalf("clear extract_model_id: %v", err)
	}
	for i := 0; i < 3; i++ {
		_, _ = tracker.RecordFailure(ctx, errors.New("api error 503"))
	}
	if _, err := adminSvc.ActivateModel(ctx, m2.ID); err != nil {
		t.Fatalf("ActivateModel(m2): %v", err)
	}
	sysDTO, _ = adminSvc.GetSystemSettings(ctx)
	if sysDTO.MemoryExtractHealth == nil || sysDTO.MemoryExtractHealth.ConsecutiveFailures != 0 {
		t.Fatalf("expected extract health auto-reset when ActivateModel switches fallback default model, got %+v", sysDTO.MemoryExtractHealth)
	}
}
