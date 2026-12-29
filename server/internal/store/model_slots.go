package store

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"
)

const (
	SettingKeyDecisionModelID    = "decision_model_id"
	SettingKeyExtractModelID     = "extract_model_id"
	SettingKeyLegacyExtractModel = "memory_extract_model"
	SettingKeyCompactModelID     = "context_compact_model_id"
	SettingKeyLegacyCompactModel = "context_compact_model"
)

// ParseSettingModelID extracts a trimmed model ID from a system_settings JSON value.
// Supports both canonical JSON strings ("<id>") and legacy objects ({"model_id":"<id>"}).
func ParseSettingModelID(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var rawStr string
	if json.Unmarshal(raw, &rawStr) == nil {
		return strings.TrimSpace(rawStr)
	}
	var legacy struct {
		ModelID string `json:"model_id"`
	}
	if json.Unmarshal(raw, &legacy) == nil {
		return strings.TrimSpace(legacy.ModelID)
	}
	return ""
}

// ReadSlotModelIDFromMap returns (modelID, updatedAt, present) using strict canonical-key authority:
// if canonicalKey exists in the settings map (even when explicitly cleared to ""), its value is
// authoritative and NEVER falls back to legacyKey. Only when canonicalKey is absent does it inspect legacyKey.
func ReadSlotModelIDFromMap(all map[string]SettingRecord, canonicalKey, legacyKey string) (string, time.Time, bool) {
	if rec, ok := all[canonicalKey]; ok {
		return ParseSettingModelID(rec.ValueJSON), rec.UpdatedAt, true
	}
	if legacyKey != "" {
		if rec, ok := all[legacyKey]; ok {
			return ParseSettingModelID(rec.ValueJSON), rec.UpdatedAt, true
		}
	}
	return "", time.Time{}, false
}

// ReadSlotModelID queries canonicalKey first; if present (including explicit ""), its value is authoritative
// and legacyKey is NOT consulted, preventing cleared slots from resurrecting stale legacy keys.
// On transient store/context errors while reading canonicalKey, it returns immediately without falling back to legacyKey.
func ReadSlotModelID(ctx context.Context, st Store, canonicalKey, legacyKey string) (string, bool) {
	if st == nil {
		return "", false
	}
	rec, ok, err := st.GetSetting(ctx, canonicalKey)
	if err != nil {
		return "", false
	}
	if ok {
		return ParseSettingModelID(rec.ValueJSON), true
	}
	if legacyKey != "" {
		if rec, ok, err := st.GetSetting(ctx, legacyKey); err == nil && ok {
			return ParseSettingModelID(rec.ValueJSON), true
		}
	}
	return "", false
}

// resolveExplicitSlotModel resolves an explicitly configured auxiliary chat model.
// Under Fairy's single-active-main-model design, saved auxiliary chat models typically have
// IsEnabled == false, so we intentionally do NOT require mod.IsEnabled.
// Dirty references (missing ID or non-chat provider) log a sanitized warning and safely fall through.
func resolveExplicitSlotModel(ctx context.Context, st Store, slot, canonicalKey, legacyKey string) (Model, bool) {
	if st == nil {
		return Model{}, false
	}
	modelID, _ := ReadSlotModelID(ctx, st, canonicalKey, legacyKey)
	if modelID == "" {
		return Model{}, false
	}
	mod, err := st.GetModelByID(ctx, modelID)
	if err != nil {
		reason := "store_error"
		if errors.Is(err, ErrNotFound) {
			reason = "not_found"
		}
		slog.Warn("auxiliary_model_slot_invalid_fallback",
			"slot", slot,
			"model_id", modelID,
			"reason", reason,
		)
		return Model{}, false
	}
	if !mod.Provider.IsChatProvider() {
		slog.Warn("auxiliary_model_slot_invalid_fallback",
			"slot", slot,
			"model_id", modelID,
			"reason", "non_chat_provider",
		)
		return Model{}, false
	}
	return mod, true
}

// ResolveDecisionModel resolves the main-path fast decision model (idle topic routing, query rewrite):
//  1. decision_model_id
//  2. extract_model_id (compat: memory_extract_model)
//  3. (Model{}, false) — 0ms skip; NEVER falls back to the active/default main chat model.
func ResolveDecisionModel(ctx context.Context, st Store) (Model, bool) {
	if st == nil {
		return Model{}, false
	}
	if mod, ok := resolveExplicitSlotModel(ctx, st, SettingKeyDecisionModelID, SettingKeyDecisionModelID, ""); ok {
		return mod, true
	}
	if mod, ok := resolveExplicitSlotModel(ctx, st, SettingKeyExtractModelID, SettingKeyExtractModelID, SettingKeyLegacyExtractModel); ok {
		return mod, true
	}
	return Model{}, false
}

// ResolveExtractModel resolves the background memory extraction / sleep Layer 3 model:
//  1. extract_model_id (compat: memory_extract_model)
//  2. active default main chat model (GetDefaultModel)
func ResolveExtractModel(ctx context.Context, st Store) (Model, error) {
	if st == nil {
		return Model{}, errors.New("store is nil")
	}
	if mod, ok := resolveExplicitSlotModel(ctx, st, SettingKeyExtractModelID, SettingKeyExtractModelID, SettingKeyLegacyExtractModel); ok {
		return mod, nil
	}
	def, err := st.GetDefaultModel(ctx)
	if err != nil {
		return Model{}, err
	}
	if def == nil || !def.IsEnabled {
		return Model{}, errors.New("no enabled model configured for memory extraction")
	}
	if !def.Provider.IsChatProvider() {
		return Model{}, errors.New("default model is not a chat provider")
	}
	return *def, nil
}

// ResolveCompactModel resolves the synchronous active-segment Checkpoint compaction model:
//  1. context_compact_model_id (compat: context_compact_model)
//  2. activeModel (keep-alive fallback to prevent context window overflow)
func ResolveCompactModel(ctx context.Context, st Store, activeModel Model) Model {
	if st != nil {
		if mod, ok := resolveExplicitSlotModel(ctx, st, SettingKeyCompactModelID, SettingKeyCompactModelID, SettingKeyLegacyCompactModel); ok {
			return mod
		}
	}
	return activeModel
}

// ResolveBackgroundSummaryModel resolves the background topic summary model (topic_preheat & topic_compact):
//  1. context_compact_model_id (compat: context_compact_model)
//  2. extract_model_id (compat: memory_extract_model)
//  3. (Model{}, false) — 0-LLM fallback; NEVER falls back to the active/default main chat model.
func ResolveBackgroundSummaryModel(ctx context.Context, st Store) (Model, bool) {
	if st == nil {
		return Model{}, false
	}
	if mod, ok := resolveExplicitSlotModel(ctx, st, SettingKeyCompactModelID, SettingKeyCompactModelID, SettingKeyLegacyCompactModel); ok {
		return mod, true
	}
	if mod, ok := resolveExplicitSlotModel(ctx, st, SettingKeyExtractModelID, SettingKeyExtractModelID, SettingKeyLegacyExtractModel); ok {
		return mod, true
	}
	return Model{}, false
}
