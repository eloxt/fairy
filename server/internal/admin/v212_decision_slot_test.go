package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func seedV212AdminTestEnv(t *testing.T) (*Service, *store.MemoryStore, realtime.StateCache, store.Model, store.Model, store.Model, store.Model, store.Model) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()
	svc := NewService(st, nil, nil, nil)
	svc.SetStateCache(cache)

	mMain, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-main",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Main Model",
		IsEnabled:       true,
		IsDefault:       true,
	})
	mDec, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-dec",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "jev",
		DisplayName:     "Jev Decision",
		IsEnabled:       false,
		IsDefault:       false,
	})
	mExt, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-ext",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-mini",
		DisplayName:     "Extract Mini",
		IsEnabled:       false,
		IsDefault:       false,
	})
	mCmp, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-cmp",
		Provider:        protocol.ProviderGemini,
		ProviderModelID: "gemini-2.5-flash",
		DisplayName:     "Compact Flash",
		IsEnabled:       false,
		IsDefault:       false,
	})
	mEmb, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-emb",
		Provider:        protocol.ProviderEmbedding,
		ProviderModelID: "text-embedding-3-small",
		DisplayName:     "Embedding Model",
		IsEnabled:       true,
		IsDefault:       false,
	})
	return svc, st, cache, mMain, mDec, mExt, mCmp, mEmb
}

func TestV212_AdminSettingsDecisionSlotValidationHealthGuardAndLegacyCleanup(t *testing.T) {
	ctx := context.Background()
	svc, st, cache, _, mDec, mExt, mCmp, mEmb := seedV212AdminTestEnv(t)

	// 1. Validation on active 2 slots: missing ID -> 400 ERR_NOT_FOUND; embedding model -> 400 ERR_VALIDATION.
	missingID := "non-existent-id"
	if _, err := svc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{ExtractModelID: &missingID}); err == nil {
		t.Fatalf("expected error for missing extract_model_id")
	} else {
		var apiErr *httpx.AppError
		if !errors.As(err, &apiErr) || apiErr.HTTPStatus != http.StatusBadRequest || apiErr.Code != protocol.ErrNotFound {
			t.Fatalf("expected 400 ERR_NOT_FOUND, got %+v", err)
		}
	}
	if _, err := svc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{ExtractModelID: &mEmb.ID}); err == nil {
		t.Fatalf("expected error for embedding extract_model_id")
	} else {
		var apiErr *httpx.AppError
		if !errors.As(err, &apiErr) || apiErr.HTTPStatus != http.StatusBadRequest || apiErr.Code != protocol.ErrValidation {
			t.Fatalf("expected 400 ERR_VALIDATION, got %+v", err)
		}
	}

	// 2. V2.15 compatibility: deprecated decision_model_id on PATCH is silently ignored and never returned by GET.
	dto, err := svc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{
		DecisionModelID: &mDec.ID,
		ExtractModelID:  &mExt.ID,
	})
	if err != nil {
		t.Fatalf("UpdateSystemSettings bind failed: %v", err)
	}
	if dto.DecisionModelID != nil {
		t.Fatalf("V2.15 GetSystemSettings must NOT expose deprecated decision_model_id, got %v", *dto.DecisionModelID)
	}
	if dto.ExtractModelID == nil || *dto.ExtractModelID != mExt.ID {
		t.Fatalf("expected extract_model_id=%s, got %v", mExt.ID, dto.ExtractModelID)
	}

	// 3. Health reset guard: seed memory_extract_health failure; updating context_compact_model_id
	// or re-submitting unchanged extract_model_id MUST NOT reset memory_extract_health!
	tracker := memory.NewExtractHealthTracker(st, cache)
	svc.SetExtractHealthTracker(tracker)
	if _, err := tracker.RecordFailure(ctx, errors.New("upstream 502 bad gateway")); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	beforeHealth, _ := tracker.GetDTO(ctx)
	if beforeHealth.ConsecutiveFailures == 0 {
		t.Fatalf("expected non-zero extract health failure count before test")
	}

	if _, err := svc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{ContextCompactModelID: &mCmp.ID}); err != nil {
		t.Fatalf("update compact_model_id: %v", err)
	}
	afterCmpHealth, _ := tracker.GetDTO(ctx)
	if afterCmpHealth.ConsecutiveFailures != beforeHealth.ConsecutiveFailures {
		t.Fatalf("modifying context_compact_model_id MUST NOT reset memory_extract_health: before=%+v after=%+v", beforeHealth, afterCmpHealth)
	}

	// Re-submitting unchanged extract_model_id also MUST NOT reset memory_extract_health.
	if _, err := svc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &mExt.ID,
	}); err != nil {
		t.Fatalf("update unchanged extract_model_id: %v", err)
	}
	afterUnchangedExt, _ := tracker.GetDTO(ctx)
	if afterUnchangedExt.ConsecutiveFailures != beforeHealth.ConsecutiveFailures {
		t.Fatalf("re-submitting unchanged extract_model_id MUST NOT reset memory_extract_health: before=%+v after=%+v", beforeHealth, afterUnchangedExt)
	}

	// Actually changing extract_model_id -> MUST reset memory_extract_health AND clear stale legacy key.
	empty := ""
	_, _ = st.SetSetting(ctx, store.SettingKeyLegacyExtractModel, json.RawMessage(`"`+mExt.ID+`"`))
	if _, err := svc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{ExtractModelID: &empty}); err != nil {
		t.Fatalf("clear extract_model_id: %v", err)
	}
	afterClearedExt, _ := tracker.GetDTO(ctx)
	if afterClearedExt.ConsecutiveFailures != 0 {
		t.Fatalf("changing extract_model_id must reset memory_extract_health, got %+v", afterClearedExt)
	}
	gotSettings, _ := svc.GetSystemSettings(ctx)
	if gotSettings.ExtractModelID != nil {
		t.Fatalf("cleared extract_model_id must stay nil and NOT resurrect legacy key, got %v", *gotSettings.ExtractModelID)
	}
}

func TestV212_AdminDualCircuitBreakerClearing(t *testing.T) {
	ctx := context.Background()
	svc, _, cache, mMain, _, mExt, _, _ := seedV212AdminTestEnv(t)

	if _, err := svc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &mExt.ID,
	}); err != nil {
		t.Fatalf("seed slots: %v", err)
	}

	seedBothCB := func(modelKey string) (idleKey, rewriteKey string) {
		idleKey = idleTopicRouterCircuitKey(modelKey)
		rewriteKey = memory.RewriteCircuitKey(modelKey)
		_ = cache.SetKV(ctx, idleKey, []byte(`{"failures":3}`), 30*time.Minute)
		_ = cache.SetKV(ctx, rewriteKey, []byte(`{"overruns":3}`), 30*time.Minute)
		return idleKey, rewriteKey
	}

	// 1. UpdateModel on unrelated main model MUST NOT clear mExt's circuit keys.
	extIdleKey, extRewriteKey := seedBothCB(mExt.ID)
	newKey := "sk-main-updated"
	if _, err := svc.UpdateModel(ctx, mMain.ID, protocol.UpdateModelRequest{APIKey: &newKey}); err != nil {
		t.Fatalf("UpdateModel main: %v", err)
	}
	if _, ok, _ := cache.GetKV(ctx, extIdleKey); !ok {
		t.Fatalf("updating unrelated main model must NOT clear extract idle circuit")
	}
	if _, ok, _ := cache.GetKV(ctx, extRewriteKey); !ok {
		t.Fatalf("updating unrelated main model must NOT clear extract rewrite circuit")
	}

	// 2. UpdateModel on mExt MUST clear BOTH idle_topic_router_cb and mem_rewrite_cb!
	extKey := "sk-ext-fixed"
	if _, err := svc.UpdateModel(ctx, mExt.ID, protocol.UpdateModelRequest{APIKey: &extKey}); err != nil {
		t.Fatalf("UpdateModel ext: %v", err)
	}
	if _, ok, _ := cache.GetKV(ctx, extIdleKey); ok {
		t.Fatalf("expected UpdateModel(mExt) to clear idle_topic_router_cb")
	}
	if _, ok, _ := cache.GetKV(ctx, extRewriteKey); ok {
		t.Fatalf("expected UpdateModel(mExt) to clear mem_rewrite_cb")
	}

	// 3. UpdateSystemSettings changing extract_model_id clears BOTH circuit keys.
	extIdleKey, extRewriteKey = seedBothCB(mExt.ID)
	empty := ""
	if _, err := svc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{ExtractModelID: &empty}); err != nil {
		t.Fatalf("clear extract_model_id: %v", err)
	}
	for _, k := range []string{extIdleKey, extRewriteKey} {
		if _, ok, _ := cache.GetKV(ctx, k); ok {
			t.Fatalf("expected UpdateSystemSettings change to clear circuit key %s", k)
		}
	}
}

func TestV212_AdminDeleteModel409ProtectionAllThreeSlots(t *testing.T) {
	ctx := context.Background()
	svc, st, _, _, mDec, mExt, _, _ := seedV212AdminTestEnv(t)

	// 1. V2.15 AC-11: Residual legacy decision_model_id in DB MUST NOT block DeleteModel!
	_, _ = st.SetSetting(ctx, store.SettingKeyDecisionModelID, json.RawMessage(`"`+mDec.ID+`"`))
	if err := svc.DeleteModel(ctx, mDec.ID); err != nil {
		t.Fatalf("residual decision_model_id must NOT trigger 409 on DeleteModel, got %v", err)
	}

	// 2. Single slot (记忆提取模型) -> 409
	_, err := svc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{ExtractModelID: &mExt.ID})
	if err != nil {
		t.Fatalf("bind extract: %v", err)
	}
	err = svc.DeleteModel(ctx, mExt.ID)
	var apiErr *httpx.AppError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus != http.StatusConflict || apiErr.Code != protocol.ErrConflict {
		t.Fatalf("expected 409 ERR_CONFLICT, got %v", err)
	}
	wantSingle := "该模型正被辅助模型（记忆提取模型）引用，请先在模型页调整后再删除"
	if apiErr.Message != wantSingle {
		t.Fatalf("409 message mismatch:\nwant: %q\ngot:  %q", wantSingle, apiErr.Message)
	}

	// 3. Both remaining slots simultaneously (fixed order: 记忆提取模型、上下文压缩模型)
	_, err = svc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{
		ExtractModelID:        &mExt.ID,
		ContextCompactModelID: &mExt.ID,
	})
	if err != nil {
		t.Fatalf("bind both: %v", err)
	}
	err = svc.DeleteModel(ctx, mExt.ID)
	apiErr = nil
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus != http.StatusConflict {
		t.Fatalf("expected 409 for 2-slot ref, got %v", err)
	}
	wantAll := "该模型正被辅助模型（记忆提取模型、上下文压缩模型）引用，请先在模型页调整后再删除"
	if apiErr.Message != wantAll {
		t.Fatalf("2-slot 409 message mismatch:\nwant: %q\ngot:  %q", wantAll, apiErr.Message)
	}

	// 4. Unbind both slots -> delete succeeds!
	empty := ""
	_, err = svc.UpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{
		ExtractModelID:        &empty,
		ContextCompactModelID: &empty,
	})
	if err != nil {
		t.Fatalf("unbind both: %v", err)
	}
	if err := svc.DeleteModel(ctx, mExt.ID); err != nil {
		t.Fatalf("expected DeleteModel to succeed after unbinding, got %v", err)
	}

	// 5. Legacy key only (no canonical extract_model_id in fresh store) -> still blocked with 409!
	st2 := store.NewMemoryStore()
	svc2 := NewService(st2, nil, nil, nil)
	legMod, _ := st2.CreateModel(ctx, store.Model{
		ID:              "m-leg",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-mini",
		DisplayName:     "Legacy Extract",
		IsEnabled:       false,
	})
	_, _ = st2.SetSetting(ctx, store.SettingKeyLegacyExtractModel, json.RawMessage(`{"model_id":"`+legMod.ID+`"}`))
	err = svc2.DeleteModel(ctx, legMod.ID)
	apiErr = nil
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus != http.StatusConflict {
		t.Fatalf("expected 409 for legacy key ref, got %v", err)
	}
	wantLeg := "该模型正被辅助模型（记忆提取模型）引用，请先在模型页调整后再删除"
	if apiErr.Message != wantLeg {
		t.Fatalf("legacy 409 message mismatch:\nwant: %q\ngot:  %q", wantLeg, apiErr.Message)
	}
}
