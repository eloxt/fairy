package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/eloxt/fairy/shared/protocol"
)

func seedSlotTestModels(t *testing.T, st *MemoryStore) (mMain, mDec, mExt, mCmp, mEmb Model) {
	t.Helper()
	ctx := context.Background()
	var err error
	mMain, err = st.CreateModel(ctx, Model{
		ID:              "m-main",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Main Claude",
		IsEnabled:       true,
		IsDefault:       true,
	})
	if err != nil {
		t.Fatalf("create main: %v", err)
	}
	mDec, err = st.CreateModel(ctx, Model{
		ID:              "m-dec",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-6-luna-decision",
		DisplayName:     "Decision Fast",
		IsEnabled:       false,
		IsDefault:       false,
	})
	if err != nil {
		t.Fatalf("create dec: %v", err)
	}
	mExt, err = st.CreateModel(ctx, Model{
		ID:              "m-ext",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-mini",
		DisplayName:     "Extract Mini",
		IsEnabled:       false,
		IsDefault:       false,
	})
	if err != nil {
		t.Fatalf("create ext: %v", err)
	}
	mCmp, err = st.CreateModel(ctx, Model{
		ID:              "m-cmp",
		Provider:        protocol.ProviderGemini,
		ProviderModelID: "gemini-2.5-flash",
		DisplayName:     "Compact Flash",
		IsEnabled:       false,
		IsDefault:       false,
	})
	if err != nil {
		t.Fatalf("create cmp: %v", err)
	}
	mEmb, err = st.CreateModel(ctx, Model{
		ID:              "m-emb",
		Provider:        protocol.ProviderEmbedding,
		ProviderModelID: "text-embedding-3-small",
		DisplayName:     "Embedding Small",
		IsEnabled:       true,
		IsDefault:       false,
	})
	if err != nil {
		t.Fatalf("create emb: %v", err)
	}
	return mMain, mDec, mExt, mCmp, mEmb
}

func TestModelSlots_CanonicalAuthorityPreventsLegacyResurrection(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	_, _, mExt, _, _ := seedSlotTestModels(t, st)

	// Only legacy key present (legacy object JSON format) -> readable.
	_, _ = st.SetSetting(ctx, SettingKeyLegacyExtractModel, json.RawMessage(`{"model_id":"`+mExt.ID+`"}`))
	id, ok := ReadSlotModelID(ctx, st, SettingKeyExtractModelID, SettingKeyLegacyExtractModel)
	if !ok || id != mExt.ID {
		t.Fatalf("expected legacy model id %q, got ok=%v id=%q", mExt.ID, ok, id)
	}

	// Explicitly clearing canonical key to "" MUST NOT resurrect stale legacy key!
	_, _ = st.SetSetting(ctx, SettingKeyExtractModelID, json.RawMessage(`""`))
	id2, ok2 := ReadSlotModelID(ctx, st, SettingKeyExtractModelID, SettingKeyLegacyExtractModel)
	if !ok2 || id2 != "" {
		t.Fatalf("canonical empty key must shadow legacy key, got ok=%v id=%q", ok2, id2)
	}
	all, _ := st.ListSettings(ctx)
	mapID, _, mapPresent := ReadSlotModelIDFromMap(all, SettingKeyExtractModelID, SettingKeyLegacyExtractModel)
	if !mapPresent || mapID != "" {
		t.Fatalf("ReadSlotModelIDFromMap must honor canonical empty key, got present=%v id=%q", mapPresent, mapID)
	}
	if _, found := ResolveDecisionModel(ctx, st); found {
		t.Fatalf("ResolveDecisionModel must NOT resurrect legacy extract key when canonical extract_model_id is cleared")
	}
}

func TestModelSlots_DecisionExtractCompactAndBackgroundMatrix(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	mMain, mDec, mExt, mCmp, mEmb := seedSlotTestModels(t, st)

	setStr := func(k, v string) {
		raw, _ := json.Marshal(v)
		_, _ = st.SetSetting(ctx, k, raw)
	}

	// 1. All slots unset:
	// - Decision: 0ms skip (NEVER main)
	// - Extract: falls back to main
	// - Compact (sync): falls back to activeModel
	// - BackgroundSummary: 0 LLM skip (NEVER main)
	if _, ok := ResolveDecisionModel(ctx, st); ok {
		t.Fatalf("expected ResolveDecisionModel=false when unset")
	}
	if mod, err := ResolveExtractModel(ctx, st); err != nil || mod.ID != mMain.ID {
		t.Fatalf("expected ResolveExtractModel fallback to main, got mod=%s err=%v", mod.ID, err)
	}
	if mod := ResolveCompactModel(ctx, st, mMain); mod.ID != mMain.ID {
		t.Fatalf("expected ResolveCompactModel fallback to activeModel, got %s", mod.ID)
	}
	if _, ok := ResolveBackgroundSummaryModel(ctx, st); ok {
		t.Fatalf("expected ResolveBackgroundSummaryModel=false when unset")
	}

	// 2. Only compact configured: Decision STILL skips (never borrows compact or main); BackgroundSummary uses compact.
	setStr(SettingKeyCompactModelID, mCmp.ID)
	if _, ok := ResolveDecisionModel(ctx, st); ok {
		t.Fatalf("Decision must NEVER borrow context_compact_model_id or main")
	}
	if mod, ok := ResolveBackgroundSummaryModel(ctx, st); !ok || mod.ID != mCmp.ID {
		t.Fatalf("expected BackgroundSummary=%s, got ok=%v id=%s", mCmp.ID, ok, mod.ID)
	}
	if mod := ResolveCompactModel(ctx, st, mMain); mod.ID != mCmp.ID {
		t.Fatalf("expected ResolveCompactModel=%s, got %s", mCmp.ID, mod.ID)
	}

	// 3. Extract configured, decision unset, compact cleared:
	// - Decision borrows inactive mExt
	// - Extract uses inactive mExt
	// - BackgroundSummary borrows inactive mExt
	setStr(SettingKeyCompactModelID, "")
	setStr(SettingKeyExtractModelID, mExt.ID)
	if mod, ok := ResolveDecisionModel(ctx, st); !ok || mod.ID != mExt.ID {
		t.Fatalf("expected Decision to borrow extract %s, got ok=%v id=%s", mExt.ID, ok, mod.ID)
	}
	if mod, err := ResolveExtractModel(ctx, st); err != nil || mod.ID != mExt.ID {
		t.Fatalf("expected Extract=%s, got id=%s err=%v", mExt.ID, mod.ID, err)
	}
	if mod, ok := ResolveBackgroundSummaryModel(ctx, st); !ok || mod.ID != mExt.ID {
		t.Fatalf("expected BackgroundSummary to borrow extract %s, got ok=%v id=%s", mExt.ID, ok, mod.ID)
	}

	// 4. All 3 configured (4 distinct models): exact isolation.
	setStr(SettingKeyDecisionModelID, mDec.ID)
	setStr(SettingKeyCompactModelID, mCmp.ID)
	if mod, ok := ResolveDecisionModel(ctx, st); !ok || mod.ID != mDec.ID {
		t.Fatalf("expected Decision=%s, got ok=%v id=%s", mDec.ID, ok, mod.ID)
	}
	if mod, err := ResolveExtractModel(ctx, st); err != nil || mod.ID != mExt.ID {
		t.Fatalf("expected Extract=%s, got id=%s err=%v", mExt.ID, mod.ID, err)
	}
	if mod, ok := ResolveBackgroundSummaryModel(ctx, st); !ok || mod.ID != mCmp.ID {
		t.Fatalf("expected BackgroundSummary=%s (priority over extract), got ok=%v id=%s", mCmp.ID, ok, mod.ID)
	}

	// 5. Dirty references (deleted ID & non-chat embedding model ID): safe degradation without panic.
	setStr(SettingKeyDecisionModelID, "deleted-uuid-404")
	if mod, ok := ResolveDecisionModel(ctx, st); !ok || mod.ID != mExt.ID {
		t.Fatalf("dirty decision ID must gracefully degrade to extract %s, got ok=%v id=%s", mExt.ID, ok, mod.ID)
	}
	setStr(SettingKeyDecisionModelID, mEmb.ID)
	setStr(SettingKeyExtractModelID, "deleted-ext-404")
	if _, ok := ResolveDecisionModel(ctx, st); ok {
		t.Fatalf("when both decision (embedding) and extract (missing) are invalid, Decision must 0ms skip and NEVER fall back to main")
	}
	setStr(SettingKeyCompactModelID, mEmb.ID)
	if _, ok := ResolveBackgroundSummaryModel(ctx, st); ok {
		t.Fatalf("when compact (embedding) and extract (missing) are invalid, BackgroundSummary must 0-LLM skip and NEVER fall back to main")
	}
	if mod := ResolveCompactModel(ctx, st, mMain); mod.ID != mMain.ID {
		t.Fatalf("sync ResolveCompactModel with dirty compact ref must keep-alive fallback to activeModel, got %s", mod.ID)
	}
}

type failingCanonicalSettingStore struct {
	Store
	failKey      string
	failErr      error
	legacyCalled int
}

func (f *failingCanonicalSettingStore) GetSetting(ctx context.Context, key string) (SettingRecord, bool, error) {
	if key == f.failKey {
		return SettingRecord{}, false, f.failErr
	}
	if key == SettingKeyLegacyExtractModel {
		f.legacyCalled++
	}
	return f.Store.GetSetting(ctx, key)
}

func TestModelSlots_ReadSlotModelIDReturnsEarlyOnDBError(t *testing.T) {
	ctx := context.Background()
	base := NewMemoryStore()
	_, _, mExt, _, _ := seedSlotTestModels(t, base)
	_, _ = base.SetSetting(ctx, SettingKeyLegacyExtractModel, json.RawMessage(`"`+mExt.ID+`"`))

	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "db_error", err: errors.New("connection reset by peer")},
		{name: "ctx_canceled", err: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrapped := &failingCanonicalSettingStore{
				Store:   base,
				failKey: SettingKeyExtractModelID,
				failErr: tc.err,
			}
			id, ok := ReadSlotModelID(ctx, wrapped, SettingKeyExtractModelID, SettingKeyLegacyExtractModel)
			if ok || id != "" {
				t.Fatalf("expected early empty return on canonical %s, got ok=%v id=%q", tc.name, ok, id)
			}
			if wrapped.legacyCalled != 0 {
				t.Fatalf("must NOT consult legacy key when canonical GetSetting errored, legacyCalled=%d", wrapped.legacyCalled)
			}
		})
	}
}
