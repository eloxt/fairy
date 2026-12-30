package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// extractPoisonThreshold is the D5 consecutive parse-failure limit for a single batch
	// before dead-lettering metadata and safely advancing the watermark.
	extractPoisonThreshold = 5

	// extractPoisonCacheKeyPrefix namespaces per-bot poison-batch counters in StateCache (strict fairy: prefix).
	extractPoisonCacheKeyPrefix = "fairy:mem_extract_poison:"

	// extractPoisonCacheTTL bounds poison-batch retry state so Valkey noeviction never leaks keys.
	extractPoisonCacheTTL = 24 * time.Hour

	// extractTempMemoriesMaxCount and extractTempMemoriesMaxTokens bound Top-15 active temporary/episodic
	// memory injection into the existing single memory_extract prompt (zero extra LLM calls).
	extractTempMemoriesMaxCount  = 15
	extractTempMemoriesMaxTokens = 600
)

type extractPoisonRecord struct {
	BatchKey string `json:"batch_key"`
	Attempts int    `json:"attempts"`
}

func extractPoisonCacheKey(botID string) string {
	return extractPoisonCacheKeyPrefix + botID
}

func (w *Worker) healthTracker() *memory.ExtractHealthTracker {
	w.poisonMu.Lock()
	defer w.poisonMu.Unlock()
	if w.extractHealth == nil {
		w.extractHealth = memory.NewExtractHealthTracker(w.store, w.cache)
		if w.nowFn != nil {
			w.extractHealth.SetNowFunc(w.nowFn)
		}
	}
	return w.extractHealth
}

// recordExtractParseAttempt tracks consecutive deterministic JSON parse failures anchored at the
// stalled watermark (bot_id, from_seq) using StateCache (fairy:mem_extract_poison:<bot_id>, TTL 24h)
// with an in-memory mirror for nil-cache deployments. Anchoring on from_seq prevents newly arriving
// messages (which advance to_seq) from resetting the poison counter before reaching threshold 5.
func (w *Worker) recordExtractParseAttempt(ctx context.Context, botID string, fromSeq int64) int {
	batchKey := fmt.Sprintf("%s:%d", botID, fromSeq)
	cacheKey := extractPoisonCacheKey(botID)

	w.poisonMu.Lock()
	defer w.poisonMu.Unlock()
	if w.poisonState == nil {
		w.poisonState = make(map[string]extractPoisonRecord)
	}

	var rec extractPoisonRecord
	loaded := false
	if w.cache != nil {
		if raw, ok, err := w.cache.GetKV(ctx, cacheKey); err == nil && ok {
			if json.Unmarshal(raw, &rec) == nil && rec.BatchKey != "" {
				loaded = true
			}
		}
	}
	if !loaded {
		if memRec, ok := w.poisonState[botID]; ok {
			rec = memRec
		}
	}

	if rec.BatchKey == batchKey {
		rec.Attempts++
	} else {
		rec = extractPoisonRecord{
			BatchKey: batchKey,
			Attempts: 1,
		}
	}

	if len(w.poisonState) > 10000 {
		w.poisonState = make(map[string]extractPoisonRecord)
	}
	w.poisonState[botID] = rec
	if w.cache != nil {
		if raw, err := json.Marshal(rec); err == nil {
			_ = w.cache.SetKV(ctx, cacheKey, raw, extractPoisonCacheTTL)
		}
	}
	return rec.Attempts
}

func (w *Worker) clearExtractPoisonState(ctx context.Context, botID string) {
	w.poisonMu.Lock()
	delete(w.poisonState, botID)
	w.poisonMu.Unlock()

	if w.cache != nil {
		_ = w.cache.DeleteKV(ctx, extractPoisonCacheKey(botID))
	}
}

// selectActiveTemporaryMemories selects up to 15 active, non-pinned temporary/episodic memories
// strictly scoped to (userID, global + botID) within extractTempMemoriesMaxTokens so the single
// extraction prompt can emit complete/cancel actions with zero extra LLM calls.
func (w *Worker) selectActiveTemporaryMemories(ctx context.Context, userID, botID string, now time.Time) ([]store.Memory, map[string]store.Memory) {
	if w.store == nil {
		return nil, nil
	}
	var pool []store.Memory
	seen := make(map[string]struct{})
	appendScope := func(scope protocol.MemoryScope, bID *string) {
		list, err := w.store.ListMemories(ctx, store.MemoryFilter{
			UserID:         userID,
			Scope:          scope,
			BotID:          bID,
			Statuses:       []protocol.MemoryStatus{protocol.MemoryStatusActive},
			IncludeExpired: false,
			IncludeHistory: false,
			Now:            now,
		})
		if err != nil {
			return
		}
		for _, m := range list {
			if m.UserID != userID || m.IsPinned || m.ValidUntil != nil || m.Status != protocol.MemoryStatusActive {
				continue
			}
			if m.ExpiresAt == nil && m.MemoryKind != store.MemoryKindEpisodic {
				continue
			}
			if _, dup := seen[m.ID]; dup {
				continue
			}
			seen[m.ID] = struct{}{}
			pool = append(pool, m)
		}
	}

	appendScope(protocol.MemoryScopeGlobal, nil)
	if botID != "" {
		b := botID
		appendScope(protocol.MemoryScopeBot, &b)
	}
	if len(pool) == 0 {
		return nil, nil
	}

	// Sort by COALESCE(expires_at, created_at) DESC, then UpdatedAt DESC, then ID ASC.
	sort.Slice(pool, func(i, j int) bool {
		ti := pool[i].CreatedAt
		if pool[i].ExpiresAt != nil {
			ti = *pool[i].ExpiresAt
		}
		tj := pool[j].CreatedAt
		if pool[j].ExpiresAt != nil {
			tj = *pool[j].ExpiresAt
		}
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		if !pool[i].UpdatedAt.Equal(pool[j].UpdatedAt) {
			return pool[i].UpdatedAt.After(pool[j].UpdatedAt)
		}
		return pool[i].ID < pool[j].ID
	})

	selected := make([]store.Memory, 0, minInt(len(pool), extractTempMemoriesMaxCount))
	byID := make(map[string]store.Memory, minInt(len(pool), extractTempMemoriesMaxCount))
	tokenSum := 0
	for _, m := range pool {
		if len(selected) >= extractTempMemoriesMaxCount {
			break
		}
		tok := m.TokenEstimate
		if tok <= 0 {
			tok = store.EstimateTokens(m.Content)
		}
		if len(selected) > 0 && tokenSum+tok > extractTempMemoriesMaxTokens {
			continue
		}
		selected = append(selected, m)
		byID[m.ID] = m
		tokenSum += tok
	}
	return selected, byID
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

const memoryExtractSystemPromptV28 = `You are Fairy's strict background memory extractor.
Extract ONLY durable, factual user preferences, standing behavioral rules, personal profile facts, or dated temporary plans explicitly stated by the user, and detect when the user completes or cancels an existing active temporary/episodic memory.
Return a strict JSON array of objects:
[{"scope":"global|bot","action":"create|update|supersede|complete|cancel","memory_kind":"profile|procedural|semantic|episodic","target_memory_id":"optional existing memory id","content":"...","source_message_id":"...","source_quote":"exact quote from user message","expires_at":"optional RFC3339"}]

Language rule:
- Write every memory's "content" in the same natural language the user uses, preserving proper nouns, code, file paths, and product names verbatim. Never translate non-English user facts into English.

Classification rules for memory_kind:
- "profile": stable identity, role, location, family, or long-term personal attributes (e.g., where the user lives or works, job role, family context).
- "procedural": standing cross-turn collaboration rules or formatting/workflow constraints explicitly meant to apply repeatedly (e.g., preferred programming language, reply conciseness, recurring formatting conventions). NEVER classify one-off task requests (e.g., translating a single passage or summarizing one message in another language) as "procedural".
- "semantic": general factual preferences, projects, tools, or non-expiring knowledge about the user.
- "episodic": dated plans, temporary errands, trips, deadlines, or time-bounded events (usually with expires_at).

Action rules:
- source_message_id MUST refer to a message with role=user.
- source_quote MUST be a verbatim substring from that user message.
- "create": store a brand-new durable fact or dated plan.
- "supersede" (or "update"): when a new user statement evolves or replaces an existing active memory listed above (e.g., moved cities, switched jobs, changed preference), set action="supersede" and target_memory_id to that existing memory's id.
- "complete": when the user explicitly confirms an item in "Active Temporary & Episodic Memories" is finished/done, set action="complete", target_memory_id to that memory's id, and content="".
- "cancel": when the user explicitly cancels or calls off an item in "Active Temporary & Episodic Memories", set action="cancel", target_memory_id to that memory's id, and content="".
- NEVER emit "complete" or "cancel" unless the user explicitly states completion or cancellation and target_memory_id comes verbatim from "Active Temporary & Episodic Memories".
- When a user message includes frozen time clues (e.g., [sent_date=..., resolved_time_refs: "next Friday"=2026-12-18]), ALWAYS write absolute YYYY-MM-DD dates in content instead of relative words, and for temporary dated plans/trips set expires_at to the end of that absolute end date (RFC3339).
- Never invent numbers, dates, URLs, emails, or file paths not present in the user message or its frozen time clues.
- If there are no facts or lifecycle transitions to extract, return [].`

func formatTempMemoryPromptLine(m store.Memory) string {
	scope := "global"
	if m.BotID != nil && *m.BotID != "" {
		scope = "bot"
	}
	kind := store.NormalizeMemoryKind(m.MemoryKind, m.ExpiresAt)
	exp := "none"
	if m.ExpiresAt != nil {
		exp = m.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("[id=%s scope=%s kind=%s expires_at=%s] %s\n", m.ID, scope, kind, exp, strings.TrimSpace(m.Content))
}
