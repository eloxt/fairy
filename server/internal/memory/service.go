package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	DefaultHotMaxTokens    = 2500
	DefaultHotMaxCount     = 100
	DefaultSoftBufferRatio = 0.2
	SingleItemSoftRunes    = 400
	SingleItemHardRunes    = 1000
)

// ErrAutoExtractPaused is returned internally when background auto extraction is paused by hot/procedural budget limits.
var ErrAutoExtractPaused = errors.New("auto extract paused in soft buffer")

var errAutoExtractPaused = ErrAutoExtractPaused

type Service struct {
	store             store.Store
	bus               realtime.RealtimeBus
	embedder          *llm.Router
	sleepConsolidator *SleepConsolidator
	nowFn             func() time.Time
	touchSem          chan struct{}
}

func NewService(st store.Store, bus realtime.RealtimeBus, embedder *llm.Router) *Service {
	return &Service{
		store:    st,
		bus:      bus,
		embedder: embedder,
		nowFn:    time.Now,
		touchSem: make(chan struct{}, 16),
	}
}

func (s *Service) SetSleepConsolidator(sc *SleepConsolidator) {
	s.sleepConsolidator = sc
}

type ListMemoriesResponseV25 struct {
	Scope    protocol.MemoryScope    `json:"scope"`
	BotID    *string                 `json:"bot_id,omitempty"`
	Memories []store.MemoryDTOV25    `json:"memories"`
	Budget   protocol.MemoryBudgetDTO `json:"budget"`
}

type ListMemoryRevisionsResponseV25 struct {
	Revisions []store.MemoryRevisionDTOV25 `json:"revisions"`
}

type ListMemorySleepRunsResponse struct {
	Runs []store.MemorySleepRun `json:"runs"`
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// BudgetConfig loads hot memory budget config from system_settings or defaults (2,500 tokens / 100 items / +20% soft buffer).
func (s *Service) BudgetConfig(ctx context.Context) protocol.MemoryBudgetConfig {
	cfg := protocol.MemoryBudgetConfig{
		HotMaxTokens:    DefaultHotMaxTokens,
		HotMaxCount:     DefaultHotMaxCount,
		SoftBufferRatio: DefaultSoftBufferRatio,
	}
	if rec, ok, err := s.store.GetSetting(ctx, "memory_budget"); err == nil && ok {
		var parsed protocol.MemoryBudgetConfig
		if json.Unmarshal(rec.ValueJSON, &parsed) == nil && parsed.HotMaxTokens > 0 && parsed.HotMaxCount > 0 {
			cfg = parsed
		}
	}
	return cfg
}

// ProceduralBudget loads the independent procedural short-slot budget per scope
// (default 15 items / 600 tokens / +20% soft buffer), completely decoupled from regular hot memory budget.
func (s *Service) ProceduralBudget(ctx context.Context) ProceduralBudgetConfig {
	cfg := DefaultProceduralBudgetConfig()
	if s == nil || s.store == nil {
		return cfg
	}
	if rec, ok, err := s.store.GetSetting(ctx, "memory_v3_policy"); err == nil && ok && len(rec.ValueJSON) > 0 {
		var policy store.MemoryV3PolicyConfig
		if json.Unmarshal(rec.ValueJSON, &policy) == nil {
			if policy.ProceduralMaxCount > 0 {
				cfg.MaxCount = policy.ProceduralMaxCount
			}
			if policy.ProceduralMaxTokens > 0 {
				cfg.MaxTokens = policy.ProceduralMaxTokens
			}
		}
	}
	if rec, ok, err := s.store.GetSetting(ctx, "memory_budget"); err == nil && ok && len(rec.ValueJSON) > 0 {
		var override struct {
			ProceduralMaxCount  int `json:"procedural_max_count"`
			ProceduralMaxTokens int `json:"procedural_max_tokens"`
		}
		if json.Unmarshal(rec.ValueJSON, &override) == nil {
			if override.ProceduralMaxCount > 0 {
				cfg.MaxCount = override.ProceduralMaxCount
			}
			if override.ProceduralMaxTokens > 0 {
				cfg.MaxTokens = override.ProceduralMaxTokens
			}
		}
	}
	return cfg
}

// TouchMemoryAccessAsync increments access_count and last_accessed_at in a bounded background
// goroutine (context.WithoutCancel + 2s timeout), strictly without modifying updated_at or version.
func (s *Service) TouchMemoryAccessAsync(ctx context.Context, userID string, memoryIDs []string) {
	if s == nil || s.store == nil || strings.TrimSpace(userID) == "" || len(memoryIDs) == 0 {
		return
	}
	ids := append([]string(nil), memoryIDs...)
	accessedAt := s.now()
	bgCtx := context.WithoutCancel(ctx)
	run := func() {
		tctx, cancel := context.WithTimeout(bgCtx, 2*time.Second)
		defer cancel()
		_ = s.store.TouchMemoryAccess(tctx, userID, ids, accessedAt)
	}
	if s.touchSem == nil {
		go run()
		return
	}
	select {
	case s.touchSem <- struct{}{}:
		go func() {
			defer func() { <-s.touchSem }()
			run()
		}()
	default:
		// Best-effort telemetry: drop rather than spawning unbounded goroutines under extreme load.
	}
}

func computeBudgetDTO(hotMemories []store.Memory, cfg protocol.MemoryBudgetConfig) protocol.MemoryBudgetDTO {
	var usedTokens int
	for _, m := range hotMemories {
		usedTokens += m.TokenEstimate
	}
	usedCount := len(hotMemories)
	softMaxTokens := int(math.Round(float64(cfg.HotMaxTokens) * (1.0 + cfg.SoftBufferRatio)))
	softMaxCount := int(math.Round(float64(cfg.HotMaxCount) * (1.0 + cfg.SoftBufferRatio)))

	tokenRatio := float64(usedTokens) / float64(cfg.HotMaxTokens)
	countRatio := float64(usedCount) / float64(cfg.HotMaxCount)
	ratio := math.Max(tokenRatio, countRatio)

	inSoftBuffer := usedTokens > cfg.HotMaxTokens || usedCount > cfg.HotMaxCount
	autoPaused := usedTokens >= cfg.HotMaxTokens || usedCount >= cfg.HotMaxCount

	return protocol.MemoryBudgetDTO{
		UsedTokens:        usedTokens,
		MaxTokens:         cfg.HotMaxTokens,
		SoftMaxTokens:     softMaxTokens,
		UsedCount:         usedCount,
		MaxCount:          cfg.HotMaxCount,
		SoftMaxCount:      softMaxCount,
		UsageRatio:        ratio,
		Warning:           ratio >= 0.8,
		InSoftBuffer:      inSoftBuffer,
		AutoExtractPaused: autoPaused,
	}
}

func computeContentHash(content string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(content)))
	return hex.EncodeToString(sum[:])
}

func semanticKey(content string) string {
	kws := ExtractNormalizedKeywords(content)
	if len(kws) == 0 {
		return strings.ToLower(strings.TrimSpace(content))
	}
	sort.Strings(kws)
	if len(kws) > 4 {
		kws = kws[:4]
	}
	return strings.Join(kws, "|")
}

// ListMemories returns non-expired active memories for a scope along with its hot budget telemetry.
func (s *Service) ListMemories(ctx context.Context, userID string, scope protocol.MemoryScope, botID *string, tier *protocol.MemoryTier) (protocol.ListMemoriesResponse, error) {
	v25, err := s.ListMemoriesV25(ctx, userID, scope, botID, tier)
	if err != nil {
		return protocol.ListMemoriesResponse{}, err
	}
	dtos := make([]protocol.MemoryDTO, len(v25.Memories))
	for i, m := range v25.Memories {
		dtos[i] = m.MemoryDTO
	}
	return protocol.ListMemoriesResponse{
		Scope:    v25.Scope,
		BotID:    v25.BotID,
		Memories: dtos,
		Budget:   v25.Budget,
	}, nil
}

// ListMemoriesV25 returns memories including V2.5-A governance metadata (archived_reason, merged_into_id, sleep_run_id).
func (s *Service) ListMemoriesV25(ctx context.Context, userID string, scope protocol.MemoryScope, botID *string, tier *protocol.MemoryTier) (ListMemoriesResponseV25, error) {
	if scope == "" {
		if botID != nil && *botID != "" {
			scope = protocol.MemoryScopeBot
		} else {
			scope = protocol.MemoryScopeGlobal
		}
	}
	if scope == protocol.MemoryScopeBot && (botID == nil || strings.TrimSpace(*botID) == "") {
		return ListMemoriesResponseV25{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "bot_id is required for bot scope")
	}

	now := s.now()
	mems, err := s.store.ListMemories(ctx, store.MemoryFilter{
		UserID:   userID,
		Scope:    scope,
		BotID:    botID,
		Tier:     tier,
		Statuses: []protocol.MemoryStatus{protocol.MemoryStatusActive},
		Now:      now,
	})
	if err != nil {
		return ListMemoriesResponseV25{}, err
	}

	hotTier := protocol.MemoryTierHot
	// Regular hot budget excludes procedural memories (which own an independent 15-item / 600-token short slot).
	hotMems, err := s.store.ListMemories(ctx, store.MemoryFilter{
		UserID:       userID,
		Scope:        scope,
		BotID:        botID,
		Tier:         &hotTier,
		Statuses:     []protocol.MemoryStatus{protocol.MemoryStatusActive},
		ExcludeKinds: []store.MemoryKind{store.MemoryKindProcedural},
		Now:          now,
	})
	if err != nil {
		return ListMemoriesResponseV25{}, err
	}

	dtos := make([]store.MemoryDTOV25, 0, len(mems))
	for _, m := range mems {
		dtos = append(dtos, m.ToDTOV25())
	}
	return ListMemoriesResponseV25{
		Scope:    scope,
		BotID:    botID,
		Memories: dtos,
		Budget:   computeBudgetDTO(hotMems, s.BudgetConfig(ctx)),
	}, nil
}

// GetHotMemoriesForPrompt returns deterministically ordered (created_at ASC, id ASC) active non-expired
// regular hot memories (excluding procedural rules, which are anchored in SystemPrefix / <procedural_update>).
func (s *Service) GetHotMemoriesForPrompt(ctx context.Context, userID string, scope protocol.MemoryScope, botID *string) ([]store.Memory, error) {
	hot := protocol.MemoryTierHot
	return s.store.ListMemories(ctx, store.MemoryFilter{
		UserID:       userID,
		Scope:        scope,
		BotID:        botID,
		Tier:         &hot,
		Statuses:     []protocol.MemoryStatus{protocol.MemoryStatusActive},
		ExcludeKinds: []store.MemoryKind{store.MemoryKindProcedural},
		Now:          s.now(),
	})
}

// ListProceduralHotMemories returns deterministically ordered (created_at ASC, id ASC) active hot procedural memories.
func (s *Service) ListProceduralHotMemories(ctx context.Context, userID string, scope protocol.MemoryScope, botID *string) ([]store.Memory, error) {
	hot := protocol.MemoryTierHot
	return s.store.ListMemories(ctx, store.MemoryFilter{
		UserID:      userID,
		Scope:       scope,
		BotID:       botID,
		Tier:        &hot,
		Statuses:    []protocol.MemoryStatus{protocol.MemoryStatusActive},
		MemoryKinds: []store.MemoryKind{store.MemoryKindProcedural},
		Now:         s.now(),
	})
}

type SearchV28Input struct {
	UserID         string
	BotID          *string
	Scope          protocol.MemoryScope
	Tiers          []protocol.MemoryTier
	Query          string
	Subqueries     []string
	QueryVec       []float32
	IncludeHistory bool
	TopK           int
	TouchAccess    bool
}

type SearchV28Output struct {
	Hits            []store.ScoredMemory
	EvolutionChains map[string][]store.Memory
	HistoricalMode  bool
}

// SearchMemoriesV28 executes V2.8 multi-dimensional cognitive hybrid search (Mode A active-only or
// Mode B active+superseded with fact_group evolution chains) and optionally fires bounded async
// TouchMemoryAccess without mutating updated_at or version.
func (s *Service) SearchMemoriesV28(ctx context.Context, in SearchV28Input) (SearchV28Output, error) {
	now := s.now()
	topK := in.TopK
	if topK <= 0 {
		topK = 8
	}
	queries := make([]string, 0, len(in.Subqueries)+1)
	seenQ := make(map[string]struct{})
	addQ := func(q string) {
		q = strings.TrimSpace(q)
		if q == "" {
			return
		}
		if _, ok := seenQ[q]; ok {
			return
		}
		seenQ[q] = struct{}{}
		queries = append(queries, q)
	}
	addQ(in.Query)
	for _, sq := range in.Subqueries {
		if len(queries) >= rewriteMaxSubqueries {
			break
		}
		addQ(sq)
	}
	if len(queries) == 0 && len(in.QueryVec) == 0 {
		return SearchV28Output{HistoricalMode: in.IncludeHistory}, nil
	}
	if len(queries) == 0 {
		queries = []string{""}
	}

	merged := make(map[string]store.ScoredMemory)
	for i, q := range queries {
		var vec []float32
		if i == 0 {
			vec = in.QueryVec
		}
		hits, err := s.store.SearchMemoriesHybridV28(ctx, store.MemorySearchOptions{
			UserID:         in.UserID,
			BotID:          in.BotID,
			Scope:          in.Scope,
			Tiers:          in.Tiers,
			Query:          q,
			QueryVec:       vec,
			IncludeHistory: in.IncludeHistory,
			Now:            now,
			TopK:           topK,
		})
		if err != nil {
			return SearchV28Output{}, err
		}
		for _, h := range hits {
			if existing, ok := merged[h.Memory.ID]; !ok || h.Score > existing.Score {
				merged[h.Memory.ID] = h
			}
		}
	}

	hits := make([]store.ScoredMemory, 0, len(merged))
	for _, h := range merged {
		hits = append(hits, h)
	}
	store.SortScoredMemories(hits)
	if len(hits) > topK {
		hits = hits[:topK]
	}

	var chains map[string][]store.Memory
	if in.IncludeHistory && len(hits) > 0 {
		groupIDs := make([]string, 0, len(hits))
		seenG := make(map[string]struct{}, len(hits))
		for _, h := range hits {
			gid := strings.TrimSpace(h.Memory.FactGroupID)
			if gid == "" {
				gid = h.Memory.ID
			}
			if _, dup := seenG[gid]; dup {
				continue
			}
			seenG[gid] = struct{}{}
			groupIDs = append(groupIDs, gid)
		}
		if cMap, err := s.store.ListMemoryVersionChainsByFactGroups(ctx, in.UserID, groupIDs, 5); err == nil {
			chains = cMap
		}
	}

	if in.TouchAccess && len(hits) > 0 {
		ids := make([]string, 0, len(hits))
		for _, h := range hits {
			ids = append(ids, h.Memory.ID)
		}
		s.TouchMemoryAccessAsync(ctx, in.UserID, ids)
	}

	return SearchV28Output{
		Hits:            hits,
		EvolutionChains: chains,
		HistoricalMode:  in.IncludeHistory,
	}, nil
}

type UpsertInput struct {
	UserID           string
	Scope            protocol.MemoryScope
	BotID            *string
	Content          string
	MemoryKind       store.MemoryKind
	Source           protocol.MemorySource
	Actor            protocol.MemoryRevisionActor
	SourceMessageID  *string
	SourceQuote      string
	TriggerMessageID *string
	IsPinned         bool
	ExpiresAt        *time.Time
	Embedding        []float32
	TargetMemoryID   *string
}

type UpsertOutput struct {
	Memory           store.Memory
	Revision         store.MemoryRevision
	Event            protocol.MemoryEventDTO
	RedactedSecrets  bool
	SoftLengthWarn   bool
	SkippedByUndo    bool
	SkippedByBudget  bool
	BlockedByGate    bool
	ArchivedToCold   bool
	DeactivatedBlock []string
}

// UpsertMemory writes or updates a memory with secret redaction, blocklist gating (for auto) / blocklist release (for manual/explicit),
// retry idempotency by (trigger_message_id, scope, semantic_key), advisory lock, zero-overflow auto-archiving,
// and +20% soft buffer protection.
func (s *Service) UpsertMemory(ctx context.Context, in UpsertInput) (UpsertOutput, error) {
	content := strings.TrimSpace(in.Content)
	if content == "" {
		return UpsertOutput{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "memory content cannot be empty")
	}

	if in.Scope == "" {
		if in.BotID != nil && *in.BotID != "" {
			in.Scope = protocol.MemoryScopeBot
		} else {
			in.Scope = protocol.MemoryScopeGlobal
		}
	}
	var scopeBotID *string
	if in.Scope == protocol.MemoryScopeBot {
		if in.BotID == nil || strings.TrimSpace(*in.BotID) == "" {
			return UpsertOutput{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "bot_id is required for bot memory")
		}
		v := strings.TrimSpace(*in.BotID)
		scopeBotID = &v
	}

	// Secret redaction gate (all sources).
	redacted := RedactSecrets(content)
	content = strings.TrimSpace(redacted.Content)
	if in.Source == protocol.MemorySourceAuto && redacted.HadSecret {
		// Drop auto-extracted secrets if content collapses to placeholder/empty.
		stripped := strings.TrimSpace(strings.ReplaceAll(content, RedactedPlaceholder, ""))
		if len([]rune(stripped)) < 4 {
			return UpsertOutput{RedactedSecrets: true, BlockedByGate: true}, nil
		}
	}

	runeLen := utf8.RuneCountInString(content)
	if runeLen > SingleItemHardRunes {
		return UpsertOutput{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("memory exceeds hard length limit of %d characters", SingleItemHardRunes))
	}
	softWarn := runeLen > SingleItemSoftRunes

	// Compute embedding if not provided and embedder is available.
	vec := in.Embedding
	if len(vec) == 0 && s.embedder != nil {
		if vecs, err := s.embedder.EmbedAndBill(ctx, in.UserID, scopeBotID, nil, []string{content}); err == nil && len(vecs) == 1 {
			vec = vecs[0]
		}
	}

	// Blocklist dual gate for background async extraction.
	if in.Source == protocol.MemorySourceAuto {
		activeBlocklist, err := s.store.ListBlocklistItems(ctx, in.UserID, scopeBotID, true)
		if err != nil {
			return UpsertOutput{}, err
		}
		for _, item := range activeBlocklist {
			if blocked, _ := MatchesBlocklist(item, content, vec); blocked {
				return UpsertOutput{BlockedByGate: true}, nil
			}
		}
	}

	cfg := s.BudgetConfig(ctx)
	procCfg := s.ProceduralBudget(ctx)
	now := s.now()
	tokEst := store.EstimateTokens(content)
	contentHash := computeContentHash(content)

	// Four-kind cognitive stratification + D4 ultra-conservative manual heuristic.
	resolvedKind := store.NormalizeMemoryKind("", in.ExpiresAt)
	if in.MemoryKind.IsValid() {
		resolvedKind = in.MemoryKind
	} else if in.Source == protocol.MemorySourceManual {
		resolvedKind = InferManualMemoryKind(content, in.ExpiresAt)
	}

	var (
		result    UpsertOutput
		changeSeq int64
	)
	result.RedactedSecrets = redacted.HadSecret
	result.SoftLengthWarn = softWarn

	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if err := tx.AcquireMemoryScopeLock(ctx, in.UserID, scopeBotID); err != nil {
			return err
		}

		// Retry idempotency check when triggered synchronously by a user turn.
		var idempotentTarget *store.Memory
		if in.TriggerMessageID != nil && *in.TriggerMessageID != "" {
			prevRevs, err := tx.ListMemoryRevisionsByTriggerMessage(ctx, in.UserID, *in.TriggerMessageID)
			if err != nil {
				return err
			}
			candKey := semanticKey(content)
			for _, pr := range prevRevs {
				if pr.Action != protocol.MemoryActionCreate && pr.Action != protocol.MemoryActionUpdate && pr.Action != store.MemoryActionSupersede {
					continue
				}
				if !sameBotScope(pr.BotID, scopeBotID) {
					continue
				}
				var afterMem store.Memory
				if len(pr.AfterSnapshot) > 0 && json.Unmarshal(pr.AfterSnapshot, &afterMem) == nil {
					if semanticKey(afterMem.Content) == candKey || strings.EqualFold(strings.TrimSpace(afterMem.Content), content) {
						// If user manually reverted this memory earlier, NEVER force-restore on retry!
						if pr.RevertedByRevisionID != nil {
							result.SkippedByUndo = true
							return nil
						}
						if pr.MemoryID != nil {
							if cur, gErr := tx.GetMemoryByID(ctx, in.UserID, *pr.MemoryID); gErr == nil && cur.Status == protocol.MemoryStatusActive {
								idempotentTarget = &cur
							}
						}
					}
				}
			}
		}

		// Conflict fact evolution target (when TargetMemoryID is explicitly specified and NOT a same-turn retry).
		var supersedeTarget *store.Memory
		if idempotentTarget == nil && in.TargetMemoryID != nil && *in.TargetMemoryID != "" {
			if cur, gErr := tx.GetMemoryByID(ctx, in.UserID, *in.TargetMemoryID); gErr == nil &&
				cur.Status == protocol.MemoryStatusActive &&
				cur.ValidUntil == nil &&
				sameBotScope(cur.BotID, scopeBotID) {
				supersedeTarget = &cur
			}
		}

		// Explicit / manual writes automatically deactivate matching blocklist rules.
		if in.Source == protocol.MemorySourceManual || in.Source == protocol.MemorySourceExplicit {
			activeBL, err := tx.ListBlocklistItems(ctx, in.UserID, scopeBotID, true)
			if err != nil {
				return err
			}
			for _, item := range activeBL {
				if matched, _ := MatchesBlocklist(item, content, vec); matched {
					if _, err := tx.SetBlocklistItemActive(ctx, in.UserID, item.ID, false); err != nil {
						return err
					}
					result.DeactivatedBlock = append(result.DeactivatedBlock, item.ID)
				}
			}
		}

		enforceBudgetForKind := func(kind store.MemoryKind, excludeID string) (protocol.MemoryTier, error) {
			if kind == store.MemoryKindProcedural {
				return s.enforceProceduralBudgetInTx(ctx, tx, in.UserID, scopeBotID, tokEst, in.Source, procCfg, now, excludeID)
			}
			return s.enforceHotBudgetInTx(ctx, tx, in.UserID, scopeBotID, tokEst, in.Source, cfg, now, excludeID)
		}

		// Path 1: Same-turn retry idempotent in-place update (never creates a supersede chain).
		if idempotentTarget != nil {
			targetKind := idempotentTarget.MemoryKind
			if in.MemoryKind.IsValid() {
				targetKind = in.MemoryKind
			} else if !targetKind.IsValid() {
				targetKind = resolvedKind
			}
			if idempotentTarget.Tier == protocol.MemoryTierHot {
				if _, err := enforceBudgetForKind(targetKind, idempotentTarget.ID); err != nil {
					if errors.Is(err, errAutoExtractPaused) {
						result.BlockedByGate = true
						result.SkippedByBudget = true
						return nil
					}
					return err
				}
			}
			beforeRaw, _ := json.Marshal(idempotentTarget)
			updated := *idempotentTarget
			updated.Content = content
			updated.ContentHash = contentHash
			updated.TokenEstimate = tokEst
			updated.ExpiresAt = in.ExpiresAt
			updated.MemoryKind = targetKind
			if in.IsPinned {
				updated.IsPinned = true
			}
			if len(vec) > 0 {
				updated.Embedding = vec
			}
			saved, err := tx.UpdateMemoryOptimistic(ctx, updated, idempotentTarget.Version)
			if err != nil {
				if errors.Is(err, store.ErrConflict) {
					return httpx.NewErrorWithDetails(
						http.StatusConflict,
						protocol.ErrConflict,
						"memory was modified concurrently",
						protocol.MemoryConflictDetails{
							ExpectedVersion: idempotentTarget.Version,
							Latest:          saved.ToDTO(),
						},
					)
				}
				return err
			}
			afterRaw, _ := json.Marshal(saved)
			rev, err := tx.CreateMemoryRevision(ctx, store.MemoryRevision{
				MemoryID:         &saved.ID,
				UserID:           in.UserID,
				BotID:            scopeBotID,
				Action:           protocol.MemoryActionUpdate,
				BeforeSnapshot:   beforeRaw,
				AfterSnapshot:    afterRaw,
				Actor:            in.Actor,
				TriggerMessageID: in.TriggerMessageID,
			})
			if err != nil {
				return err
			}
			payload, _ := json.Marshal(saved.ToDTO())
			changeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     in.UserID,
				EntityType: protocol.SyncEntityMemory,
				EntityID:   saved.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    payload,
			})
			if err != nil {
				return err
			}
			result.Memory = saved
			result.Revision = rev
			result.Event = protocol.MemoryEventDTO{
				Action:     protocol.MemoryActionUpdate,
				Scope:      in.Scope,
				MemoryID:   &saved.ID,
				RevisionID: rev.ID,
				Summary:    "已更新 1 条记忆",
				CanRevert:  true,
			}
			return nil
		}

		// Path 2 (D3): Bi-temporal fact evolution via atomic SupersedeMemoryTx.
		// Budget check runs BEFORE superseding oldMem so auto-extract soft-buffer pause leaves oldMem untouched.
		if supersedeTarget != nil {
			finalKind := resolvedKind
			if !in.MemoryKind.IsValid() && supersedeTarget.MemoryKind.IsValid() {
				finalKind = supersedeTarget.MemoryKind
			}
			targetTier, err := enforceBudgetForKind(finalKind, supersedeTarget.ID)
			if err != nil {
				if errors.Is(err, errAutoExtractPaused) {
					result.BlockedByGate = true
					result.SkippedByBudget = true
					return nil
				}
				return err
			}
			if targetTier == protocol.MemoryTierCold {
				result.ArchivedToCold = true
			}

			supRes, err := tx.SupersedeMemoryTx(ctx, store.SupersedeMemoryInput{
				UserID:          in.UserID,
				TargetMemoryID:  supersedeTarget.ID,
				ExpectedVersion: supersedeTarget.Version,
				EffectiveAt:     now,
				NewMemory: store.Memory{
					UserID:          in.UserID,
					BotID:           scopeBotID,
					Tier:            targetTier,
					Status:          protocol.MemoryStatusActive,
					MemoryKind:      finalKind,
					Content:         content,
					Source:          in.Source,
					SourceMessageID: in.SourceMessageID,
					SourceQuote:     in.SourceQuote,
					IsPinned:        supersedeTarget.IsPinned || in.IsPinned,
					ExpiresAt:       in.ExpiresAt,
					Version:         1,
					ContentHash:     contentHash,
					TokenEstimate:   tokEst,
					Embedding:       vec,
				},
			})
			if err != nil {
				if errors.Is(err, store.ErrConflict) {
					return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "memory was modified concurrently")
				}
				return err
			}

			batchID := uuid.NewString()
			oldBeforeRaw, _ := json.Marshal(supRes.OldBefore)
			oldAfterRaw, _ := json.Marshal(supRes.OldAfter)
			newAfterRaw, _ := json.Marshal(supRes.NewMemory)

			if _, err := tx.CreateMemoryRevision(ctx, store.MemoryRevision{
				MemoryID:         &supRes.OldAfter.ID,
				UserID:           in.UserID,
				BotID:            scopeBotID,
				Action:           store.MemoryActionSupersede,
				BeforeSnapshot:   oldBeforeRaw,
				AfterSnapshot:    oldAfterRaw,
				Actor:            in.Actor,
				TriggerMessageID: in.TriggerMessageID,
				BatchID:          &batchID,
			}); err != nil {
				return err
			}
			revNew, err := tx.CreateMemoryRevision(ctx, store.MemoryRevision{
				MemoryID:         &supRes.NewMemory.ID,
				UserID:           in.UserID,
				BotID:            scopeBotID,
				Action:           store.MemoryActionSupersede,
				AfterSnapshot:    newAfterRaw,
				Actor:            in.Actor,
				TriggerMessageID: in.TriggerMessageID,
				BatchID:          &batchID,
			})
			if err != nil {
				return err
			}

			delPayload, _ := json.Marshal(map[string]any{"id": supRes.OldAfter.ID, "deleted": true})
			if _, err := tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     in.UserID,
				EntityType: protocol.SyncEntityMemory,
				EntityID:   supRes.OldAfter.ID,
				Op:         protocol.SyncOpDelete,
				Payload:    delPayload,
			}); err != nil {
				return err
			}
			upsertPayload, _ := json.Marshal(supRes.NewMemory.ToDTO())
			changeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     in.UserID,
				EntityType: protocol.SyncEntityMemory,
				EntityID:   supRes.NewMemory.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    upsertPayload,
			})
			if err != nil {
				return err
			}

			result.Memory = supRes.NewMemory
			result.Revision = revNew
			result.Event = protocol.MemoryEventDTO{
				Action:     store.MemoryActionSupersede,
				Scope:      in.Scope,
				MemoryID:   &supRes.NewMemory.ID,
				RevisionID: revNew.ID,
				Summary:    "已更新 1 条记忆",
				CanRevert:  true,
			}
			return nil
		}

		// Path 3: Create brand-new memory under its decoupled hot budget (procedural vs regular).
		targetTier, err := enforceBudgetForKind(resolvedKind, "")
		if err != nil {
			if errors.Is(err, errAutoExtractPaused) {
				result.BlockedByGate = true
				result.SkippedByBudget = true
				return nil
			}
			return err
		}
		if targetTier == protocol.MemoryTierCold {
			result.ArchivedToCold = true
		}

		created, err := tx.CreateMemory(ctx, store.Memory{
			UserID:          in.UserID,
			BotID:           scopeBotID,
			Tier:            targetTier,
			Status:          protocol.MemoryStatusActive,
			MemoryKind:      resolvedKind,
			ValidFrom:       now,
			Content:         content,
			Source:          in.Source,
			SourceMessageID: in.SourceMessageID,
			SourceQuote:     in.SourceQuote,
			IsPinned:        in.IsPinned,
			ExpiresAt:       in.ExpiresAt,
			Version:         1,
			ContentHash:     contentHash,
			TokenEstimate:   tokEst,
			Embedding:       vec,
		})
		if err != nil {
			return err
		}
		afterRaw, _ := json.Marshal(created)
		rev, err := tx.CreateMemoryRevision(ctx, store.MemoryRevision{
			MemoryID:         &created.ID,
			UserID:           in.UserID,
			BotID:            scopeBotID,
			Action:           protocol.MemoryActionCreate,
			AfterSnapshot:    afterRaw,
			Actor:            in.Actor,
			TriggerMessageID: in.TriggerMessageID,
		})
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(created.ToDTO())
		changeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     in.UserID,
			EntityType: protocol.SyncEntityMemory,
			EntityID:   created.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		if err != nil {
			return err
		}

		summary := "已记住 1 条记忆"
		if in.Scope == protocol.MemoryScopeGlobal {
			summary = "已记住 1 条全局偏好"
		}
		result.Memory = created
		result.Revision = rev
		result.Event = protocol.MemoryEventDTO{
			Action:     protocol.MemoryActionCreate,
			Scope:      in.Scope,
			MemoryID:   &created.ID,
			RevisionID: rev.ID,
			Summary:    summary,
			CanRevert:  true,
		}
		return nil
	})
	if err != nil {
		return UpsertOutput{}, err
	}
	if result.SkippedByUndo || result.SkippedByBudget {
		return result, nil
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMemoryChanged,
		UserID:    in.UserID,
		ChangeSeq: changeSeq,
		Data: protocol.MemoryChangedEventData{
			Scope:      in.Scope,
			BotID:      scopeBotID,
			Action:     result.Event.Action,
			MemoryID:   result.Event.MemoryID,
			RevisionID: result.Revision.ID,
		},
	})
	return result, nil
}

// enforceHotBudgetInTx archives eligible hot entries in strict priority order:
//  1. status == superseded
//  2. expired (expires_at <= now)
//  3. oldest auto-extracted non-pinned entries (source == auto && !is_pinned)
//
// Protected entries (manual, explicit, or pinned) are never auto-evicted.
// Once in red / soft-buffer state (>= 100%), background auto extraction is skipped (returns errAutoExtractPaused,
// never demoting new auto items to cold).
// Manual/explicit writes may use up to +20% soft buffer; exceeding soft buffer returns ERR_MEMORY_BUDGET_EXCEEDED.
func (s *Service) enforceHotBudgetInTx(
	ctx context.Context,
	tx store.Store,
	userID string,
	scopeBotID *string,
	incomingTokens int,
	incomingSource protocol.MemorySource,
	cfg protocol.MemoryBudgetConfig,
	now time.Time,
	excludeMemoryID string,
) (protocol.MemoryTier, error) {
	scope := protocol.MemoryScopeGlobal
	if scopeBotID != nil {
		scope = protocol.MemoryScopeBot
	}
	hotTier := protocol.MemoryTierHot
	// Fetch ALL regular hot entries (excluding procedural, which has its own independent short slot).
	allHot, err := tx.ListMemories(ctx, store.MemoryFilter{
		UserID:         userID,
		Scope:          scope,
		BotID:          scopeBotID,
		Tier:           &hotTier,
		Statuses:       []protocol.MemoryStatus{protocol.MemoryStatusActive, protocol.MemoryStatusSuperseded, protocol.MemoryStatusExpired},
		ExcludeKinds:   []store.MemoryKind{store.MemoryKindProcedural},
		IncludeExpired: true,
		IncludeHistory: true,
		Now:            now,
	})
	if err != nil {
		return protocol.MemoryTierHot, err
	}

	// Step 1: Always sweep superseded and expired hot items into cold tier first.
	var remaining []store.Memory
	for _, m := range allHot {
		if excludeMemoryID != "" && m.ID == excludeMemoryID {
			continue
		}
		if m.Status == protocol.MemoryStatusSuperseded {
			m.Tier = protocol.MemoryTierCold
			if _, err := tx.UpdateMemoryForce(ctx, m); err != nil {
				return protocol.MemoryTierHot, err
			}
			continue
		}
		if m.Status == protocol.MemoryStatusExpired || (m.ExpiresAt != nil && !m.ExpiresAt.After(now)) {
			m.Status = protocol.MemoryStatusExpired
			m.Tier = protocol.MemoryTierCold
			if _, err := tx.UpdateMemoryForce(ctx, m); err != nil {
				return protocol.MemoryTierHot, err
			}
			continue
		}
		remaining = append(remaining, m)
	}

	calcUsage := func(list []store.Memory) (tokens, count int) {
		for _, m := range list {
			tokens += m.TokenEstimate
		}
		return tokens, len(list)
	}

	usedTokens, usedCount := calcUsage(remaining)

	// Step 2: If adding incoming item exceeds hard budget, evict unprotected auto memories to cold
	// in four-kind cognitive priority order: episodic (0) -> semantic (1) -> profile (2), then oldest first.
	if usedTokens+incomingTokens > cfg.HotMaxTokens || usedCount+1 > cfg.HotMaxCount {
		evictable := make([]store.Memory, 0)
		protected := make([]store.Memory, 0)
		for _, m := range remaining {
			if m.Source == protocol.MemorySourceAuto && !m.IsPinned {
				evictable = append(evictable, m)
			} else {
				protected = append(protected, m)
			}
		}
		kindEvictPriority := func(m store.Memory) int {
			switch store.NormalizeMemoryKind(m.MemoryKind, m.ExpiresAt) {
			case store.MemoryKindEpisodic:
				return 0
			case store.MemoryKindSemantic:
				return 1
			case store.MemoryKindProfile:
				return 2
			default:
				return 1
			}
		}
		sort.Slice(evictable, func(i, j int) bool {
			pi, pj := kindEvictPriority(evictable[i]), kindEvictPriority(evictable[j])
			if pi != pj {
				return pi < pj
			}
			if !evictable[i].UpdatedAt.Equal(evictable[j].UpdatedAt) {
				return evictable[i].UpdatedAt.Before(evictable[j].UpdatedAt)
			}
			if !evictable[i].CreatedAt.Equal(evictable[j].CreatedAt) {
				return evictable[i].CreatedAt.Before(evictable[j].CreatedAt)
			}
			return evictable[i].ID < evictable[j].ID
		})

		kept := append([]store.Memory(nil), protected...)
		evictedCount := 0
		for _, cand := range evictable {
			curTok, curCnt := calcUsage(append(kept, evictable[evictedCount:]...))
			if curTok+incomingTokens <= cfg.HotMaxTokens && curCnt+1 <= cfg.HotMaxCount {
				break
			}
			cand.Tier = protocol.MemoryTierCold
			cand.ArchivedReason = store.MemoryArchivedReasonBudgetEvict
			if _, err := tx.UpdateMemoryForce(ctx, cand); err != nil {
				return protocol.MemoryTierHot, err
			}
			evictedCount++
		}
		remaining = append(kept, evictable[evictedCount:]...)
		usedTokens, usedCount = calcUsage(remaining)
	}

	// Step 3: Check hard budget vs +20% soft buffer.
	if usedTokens+incomingTokens <= cfg.HotMaxTokens && usedCount+1 <= cfg.HotMaxCount {
		return protocol.MemoryTierHot, nil
	}

	// In red/soft-buffer state: pause background auto extraction completely (do not write to hot or cold).
	if incomingSource == protocol.MemorySourceAuto {
		return "", errAutoExtractPaused
	}

	softMaxTokens := int(math.Round(float64(cfg.HotMaxTokens) * (1.0 + cfg.SoftBufferRatio)))
	softMaxCount := int(math.Round(float64(cfg.HotMaxCount) * (1.0 + cfg.SoftBufferRatio)))
	if usedTokens+incomingTokens <= softMaxTokens && usedCount+1 <= softMaxCount {
		return protocol.MemoryTierHot, nil
	}

	return "", httpx.NewError(
		http.StatusUnprocessableEntity,
		protocol.ErrMemoryBudgetExceeded,
		"hot memory soft buffer (+20%) is full; please trim or unpin existing memories before adding more",
	)
}

// enforceProceduralBudgetInTx enforces the independent procedural short-slot budget (default 15 items / 600 tokens per scope).
// Overflow demotes the oldest non-pinned procedural rule to tier='cold' with archived_reason='budget_evict' (never hard-deletes).
func (s *Service) enforceProceduralBudgetInTx(
	ctx context.Context,
	tx store.Store,
	userID string,
	scopeBotID *string,
	incomingTokens int,
	incomingSource protocol.MemorySource,
	cfg ProceduralBudgetConfig,
	now time.Time,
	excludeMemoryID string,
) (protocol.MemoryTier, error) {
	scope := protocol.MemoryScopeGlobal
	if scopeBotID != nil {
		scope = protocol.MemoryScopeBot
	}
	hotTier := protocol.MemoryTierHot
	allProc, err := tx.ListMemories(ctx, store.MemoryFilter{
		UserID:         userID,
		Scope:          scope,
		BotID:          scopeBotID,
		Tier:           &hotTier,
		Statuses:       []protocol.MemoryStatus{protocol.MemoryStatusActive, protocol.MemoryStatusSuperseded, protocol.MemoryStatusExpired},
		MemoryKinds:    []store.MemoryKind{store.MemoryKindProcedural},
		IncludeExpired: true,
		IncludeHistory: true,
		Now:            now,
	})
	if err != nil {
		return protocol.MemoryTierHot, err
	}

	var remaining []store.Memory
	for _, m := range allProc {
		if excludeMemoryID != "" && m.ID == excludeMemoryID {
			continue
		}
		if m.Status == protocol.MemoryStatusSuperseded {
			m.Tier = protocol.MemoryTierCold
			if _, err := tx.UpdateMemoryForce(ctx, m); err != nil {
				return protocol.MemoryTierHot, err
			}
			continue
		}
		if m.Status == protocol.MemoryStatusExpired || (m.ExpiresAt != nil && !m.ExpiresAt.After(now)) {
			m.Status = protocol.MemoryStatusExpired
			m.Tier = protocol.MemoryTierCold
			if _, err := tx.UpdateMemoryForce(ctx, m); err != nil {
				return protocol.MemoryTierHot, err
			}
			continue
		}
		remaining = append(remaining, m)
	}

	calcUsage := func(list []store.Memory) (tokens, count int) {
		for _, m := range list {
			tokens += m.TokenEstimate
		}
		return tokens, len(list)
	}
	usedTokens, usedCount := calcUsage(remaining)

	if usedTokens+incomingTokens > cfg.MaxTokens || usedCount+1 > cfg.MaxCount {
		evictable := make([]store.Memory, 0)
		protected := make([]store.Memory, 0)
		for _, m := range remaining {
			if !m.IsPinned {
				evictable = append(evictable, m)
			} else {
				protected = append(protected, m)
			}
		}
		sort.Slice(evictable, func(i, j int) bool {
			if !evictable[i].UpdatedAt.Equal(evictable[j].UpdatedAt) {
				return evictable[i].UpdatedAt.Before(evictable[j].UpdatedAt)
			}
			if !evictable[i].CreatedAt.Equal(evictable[j].CreatedAt) {
				return evictable[i].CreatedAt.Before(evictable[j].CreatedAt)
			}
			return evictable[i].ID < evictable[j].ID
		})

		kept := append([]store.Memory(nil), protected...)
		evictedCount := 0
		for _, cand := range evictable {
			curTok, curCnt := calcUsage(append(kept, evictable[evictedCount:]...))
			if curTok+incomingTokens <= cfg.MaxTokens && curCnt+1 <= cfg.MaxCount {
				break
			}
			cand.Tier = protocol.MemoryTierCold
			cand.ArchivedReason = store.MemoryArchivedReasonBudgetEvict
			if _, err := tx.UpdateMemoryForce(ctx, cand); err != nil {
				return protocol.MemoryTierHot, err
			}
			evictedCount++
		}
		remaining = append(kept, evictable[evictedCount:]...)
		usedTokens, usedCount = calcUsage(remaining)
	}

	if usedTokens+incomingTokens <= cfg.MaxTokens && usedCount+1 <= cfg.MaxCount {
		return protocol.MemoryTierHot, nil
	}
	if incomingSource == protocol.MemorySourceAuto {
		return "", errAutoExtractPaused
	}

	softMaxTokens := int(math.Round(float64(cfg.MaxTokens) * (1.0 + cfg.SoftBufferRatio)))
	softMaxCount := int(math.Round(float64(cfg.MaxCount) * (1.0 + cfg.SoftBufferRatio)))
	if usedTokens+incomingTokens <= softMaxTokens && usedCount+1 <= softMaxCount {
		return protocol.MemoryTierHot, nil
	}
	return "", httpx.NewError(
		http.StatusUnprocessableEntity,
		protocol.ErrMemoryBudgetExceeded,
		"procedural preference short slot soft buffer (+20%) is full; please trim or unpin existing rules before adding more",
	)
}

// UpdateMemory performs an optimistic-locked panel edit with hot-budget enforcement.
// Embedding I/O runs outside the database transaction; version conflicts return 409 ERR_CONFLICT + latest snapshot.
func (s *Service) UpdateMemory(ctx context.Context, userID, memoryID string, req protocol.UpdateMemoryRequest) (protocol.MemoryDTO, error) {
	if req.Version <= 0 {
		return protocol.MemoryDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "version is required for optimistic locking")
	}

	pre, err := s.store.GetMemoryByID(ctx, userID, memoryID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MemoryDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "memory not found")
		}
		return protocol.MemoryDTO{}, err
	}
	if pre.Status == protocol.MemoryStatusDeleted {
		return protocol.MemoryDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "memory not found")
	}
	if pre.Status != protocol.MemoryStatusActive || pre.ValidUntil != nil {
		return protocol.MemoryDTO{}, httpx.NewErrorWithDetails(
			http.StatusConflict,
			protocol.ErrConflict,
			"only active memories can be edited",
			protocol.MemoryConflictDetails{
				ExpectedVersion: req.Version,
				Latest:          pre.ToDTO(),
			},
		)
	}
	if pre.Version != req.Version {
		return protocol.MemoryDTO{}, httpx.NewErrorWithDetails(
			http.StatusConflict,
			protocol.ErrConflict,
			"memory was modified concurrently; please resolve conflict using latest snapshot",
			protocol.MemoryConflictDetails{
				ExpectedVersion: req.Version,
				Latest:          pre.ToDTO(),
			},
		)
	}

	var (
		newContent *string
		newVec     []float32
	)
	if req.Content != nil {
		red := RedactSecrets(strings.TrimSpace(*req.Content))
		trimmed := strings.TrimSpace(red.Content)
		if trimmed == "" {
			return protocol.MemoryDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "memory content cannot be empty")
		}
		if utf8.RuneCountInString(trimmed) > SingleItemHardRunes {
			return protocol.MemoryDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("memory exceeds hard length limit of %d characters", SingleItemHardRunes))
		}
		newContent = &trimmed
		if s.embedder != nil {
			if vecs, eErr := s.embedder.EmbedAndBill(ctx, userID, pre.BotID, nil, []string{trimmed}); eErr == nil && len(vecs) == 1 {
				newVec = vecs[0]
			}
		}
	}

	cfg := s.BudgetConfig(ctx)
	procCfg := s.ProceduralBudget(ctx)
	now := s.now()

	var (
		updated   store.Memory
		revID     string
		changeSeq int64
	)

	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		cur, err := tx.GetMemoryByID(ctx, userID, memoryID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "memory not found")
			}
			return err
		}

		if err := tx.AcquireMemoryScopeLock(ctx, userID, cur.BotID); err != nil {
			return err
		}

		// Re-read inside the scope lock before validating status and version to avoid TOCTOU races.
		cur, err = tx.GetMemoryByID(ctx, userID, memoryID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "memory not found")
			}
			return err
		}
		if cur.Status == protocol.MemoryStatusDeleted {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "memory not found")
		}
		if cur.Status != protocol.MemoryStatusActive || cur.ValidUntil != nil {
			return httpx.NewErrorWithDetails(
				http.StatusConflict,
				protocol.ErrConflict,
				"only active memories can be edited",
				protocol.MemoryConflictDetails{
					ExpectedVersion: req.Version,
					Latest:          cur.ToDTO(),
				},
			)
		}
		if cur.Version != req.Version {
			return httpx.NewErrorWithDetails(
				http.StatusConflict,
				protocol.ErrConflict,
				"memory was modified concurrently; please resolve conflict using latest snapshot",
				protocol.MemoryConflictDetails{
					ExpectedVersion: req.Version,
					Latest:          cur.ToDTO(),
				},
			)
		}

		beforeRaw, _ := json.Marshal(cur)
		next := cur

		if newContent != nil {
			next.Content = *newContent
			next.ContentHash = computeContentHash(*newContent)
			next.TokenEstimate = store.EstimateTokens(*newContent)
			if len(newVec) > 0 {
				next.Embedding = newVec
			}
		}
		if req.IsPinned != nil {
			next.IsPinned = *req.IsPinned
		}
		if req.ClearExpiry {
			next.ExpiresAt = nil
		} else if req.ExpiresAt != nil {
			next.ExpiresAt = req.ExpiresAt
		}
		if req.Tier != nil {
			next.Tier = *req.Tier
		}

		if next.Tier == protocol.MemoryTierHot && next.Status == protocol.MemoryStatusActive {
			if next.MemoryKind == store.MemoryKindProcedural {
				if _, err := s.enforceProceduralBudgetInTx(ctx, tx, userID, cur.BotID, next.TokenEstimate, protocol.MemorySourceManual, procCfg, now, cur.ID); err != nil {
					return err
				}
			} else {
				if _, err := s.enforceHotBudgetInTx(ctx, tx, userID, cur.BotID, next.TokenEstimate, protocol.MemorySourceManual, cfg, now, cur.ID); err != nil {
					return err
				}
			}
		}

		saved, err := tx.UpdateMemoryOptimistic(ctx, next, req.Version)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				return httpx.NewErrorWithDetails(
					http.StatusConflict,
					protocol.ErrConflict,
					"memory was modified concurrently; please resolve conflict using latest snapshot",
					protocol.MemoryConflictDetails{
						ExpectedVersion: req.Version,
						Latest:          saved.ToDTO(),
					},
				)
			}
			return err
		}
		updated = saved

		afterRaw, _ := json.Marshal(saved)
		rev, err := tx.CreateMemoryRevision(ctx, store.MemoryRevision{
			MemoryID:       &saved.ID,
			UserID:         userID,
			BotID:          saved.BotID,
			Action:         protocol.MemoryActionUpdate,
			BeforeSnapshot: beforeRaw,
			AfterSnapshot:  afterRaw,
			Actor:          protocol.MemoryActorUser,
		})
		if err != nil {
			return err
		}
		revID = rev.ID
		payload, _ := json.Marshal(saved.ToDTO())
		changeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityMemory,
			EntityID:   saved.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return err
	})
	if err != nil {
		return protocol.MemoryDTO{}, err
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMemoryChanged,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.MemoryChangedEventData{
			Scope:      updated.Scope(),
			BotID:      updated.BotID,
			Action:     protocol.MemoryActionUpdate,
			MemoryID:   &updated.ID,
			RevisionID: revID,
		},
	})
	return updated.ToDTO(), nil
}

// DeleteMemory soft-deletes a memory version (D3-safe: clears incoming superseded_by, never resurrects older versions),
// records a revision for one-click undo, and emits sync events.
func (s *Service) DeleteMemory(ctx context.Context, userID, memoryID string) (protocol.MemoryRevisionDTO, error) {
	var (
		rev       store.MemoryRevision
		target    store.Memory
		changeSeq int64
	)
	now := s.now()
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		cur, err := tx.GetMemoryByID(ctx, userID, memoryID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "memory not found")
			}
			return err
		}
		beforeRaw, _ := json.Marshal(cur)
		saved, err := tx.SoftDeleteMemoryVersion(ctx, userID, memoryID, now)
		if err != nil {
			return err
		}
		target = saved
		afterRaw, _ := json.Marshal(saved)
		rev, err = tx.CreateMemoryRevision(ctx, store.MemoryRevision{
			MemoryID:       &saved.ID,
			UserID:         userID,
			BotID:          saved.BotID,
			Action:         protocol.MemoryActionDelete,
			BeforeSnapshot: beforeRaw,
			AfterSnapshot:  afterRaw,
			Actor:          protocol.MemoryActorUser,
		})
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{"id": saved.ID, "deleted": true})
		changeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityMemory,
			EntityID:   saved.ID,
			Op:         protocol.SyncOpDelete,
			Payload:    payload,
		})
		return err
	})
	if err != nil {
		return protocol.MemoryRevisionDTO{}, err
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMemoryChanged,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.MemoryChangedEventData{
			Scope:      target.Scope(),
			BotID:      target.BotID,
			Action:     protocol.MemoryActionDelete,
			MemoryID:   &target.ID,
			RevisionID: rev.ID,
		},
	})
	return rev.ToDTO(), nil
}

type CompleteInput struct {
	UserID           string
	MemoryID         string
	Action           protocol.MemoryRevisionAction // store.MemoryActionComplete or store.MemoryActionCancel
	Actor            protocol.MemoryRevisionActor
	TriggerMessageID *string
}

type CompleteOutput struct {
	Memory   store.Memory
	Revision store.MemoryRevision
	Skipped  bool
}

// CompleteMemory atomically demotes a completed or canceled non-pinned active temporary memory
// to tier='cold', status='expired', valid_until=now, with a revertible revision snapshot.
func (s *Service) CompleteMemory(ctx context.Context, in CompleteInput) (CompleteOutput, error) {
	action := in.Action
	archivedReason := store.MemoryArchivedReasonCompleted
	if action == store.MemoryActionCancel {
		archivedReason = store.MemoryArchivedReasonCanceled
	} else {
		action = store.MemoryActionComplete
	}
	now := s.now()
	var (
		out       CompleteOutput
		changeSeq int64
	)
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		cur, err := tx.GetMemoryByID(ctx, in.UserID, in.MemoryID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				out.Skipped = true
				return nil
			}
			return err
		}
		if err := tx.AcquireMemoryScopeLock(ctx, in.UserID, cur.BotID); err != nil {
			return err
		}
		cur, err = tx.GetMemoryByID(ctx, in.UserID, in.MemoryID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				out.Skipped = true
				return nil
			}
			return err
		}
		// Pinned or already non-active/superseded memories are strictly protected.
		if cur.IsPinned || cur.Status != protocol.MemoryStatusActive || cur.ValidUntil != nil {
			out.Skipped = true
			return nil
		}
		beforeRaw, _ := json.Marshal(cur)
		next := cur
		next.Tier = protocol.MemoryTierCold
		next.Status = protocol.MemoryStatusExpired
		vu := now
		next.ValidUntil = &vu
		next.ArchivedReason = archivedReason
		saved, err := tx.UpdateMemoryOptimistic(ctx, next, cur.Version)
		if err != nil {
			return err
		}
		afterRaw, _ := json.Marshal(saved)
		rev, err := tx.CreateMemoryRevision(ctx, store.MemoryRevision{
			MemoryID:         &saved.ID,
			UserID:           in.UserID,
			BotID:            saved.BotID,
			Action:           action,
			BeforeSnapshot:   beforeRaw,
			AfterSnapshot:    afterRaw,
			Actor:            in.Actor,
			TriggerMessageID: in.TriggerMessageID,
		})
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(saved.ToDTO())
		changeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     in.UserID,
			EntityType: protocol.SyncEntityMemory,
			EntityID:   saved.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		if err != nil {
			return err
		}
		out.Memory = saved
		out.Revision = rev
		return nil
	})
	if err != nil {
		return CompleteOutput{}, err
	}
	if out.Skipped {
		return out, nil
	}
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMemoryChanged,
		UserID:    in.UserID,
		ChangeSeq: changeSeq,
		Data: protocol.MemoryChangedEventData{
			Scope:      out.Memory.Scope(),
			BotID:      out.Memory.BotID,
			Action:     action,
			MemoryID:   &out.Memory.ID,
			RevisionID: out.Revision.ID,
		},
	})
	return out, nil
}

type ForgetInput struct {
	UserID           string
	Scope            protocol.MemoryScope
	BotID            *string
	Query            string
	Actor            protocol.MemoryRevisionActor
	SourceMessageID  *string
	TriggerMessageID *string
}

type ForgetOutput struct {
	RemovedMemories []store.Memory
	BlocklistItem   store.MemoryBlocklistItem
	Revision        store.MemoryRevision
	Event           protocol.MemoryEventDTO
	SkippedByUndo   bool
	CleanedSegments int
}

// ForgetMemories removes matching memories across hot & cold tiers, creates a blocklist entry with embedding
// for dual-gate suppression, and records a single atomic revision capturing both snapshots and blocklist_ids.
func (s *Service) ForgetMemories(ctx context.Context, in ForgetInput) (ForgetOutput, error) {
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return ForgetOutput{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "forget query cannot be empty")
	}
	if in.Scope == "" {
		in.Scope = protocol.MemoryScopeAll
	}
	var blockBotID *string
	if in.Scope == protocol.MemoryScopeBot && in.BotID != nil && *in.BotID != "" {
		v := *in.BotID
		blockBotID = &v
	}

	var queryVec []float32
	if s.embedder != nil {
		if vecs, err := s.embedder.EmbedAndBill(ctx, in.UserID, blockBotID, nil, []string{query}); err == nil && len(vecs) == 1 {
			queryVec = vecs[0]
		}
	}
	keywords := ExtractNormalizedKeywords(query)

	var (
		out       ForgetOutput
		changeSeq int64
	)
	var idempotentHit bool
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if err := tx.AcquireMemoryScopeLock(ctx, in.UserID, blockBotID); err != nil {
			return err
		}

		// Retry idempotency check by (trigger_message_id, scope, normalized intent).
		if in.TriggerMessageID != nil && *in.TriggerMessageID != "" {
			prevRevs, err := tx.ListMemoryRevisionsByTriggerMessage(ctx, in.UserID, *in.TriggerMessageID)
			if err != nil {
				return err
			}
			candKey := semanticKey(query)
			for _, pr := range prevRevs {
				if pr.Action != protocol.MemoryActionForget || !sameBotScope(pr.BotID, blockBotID) {
					continue
				}
				for _, blID := range pr.BlocklistIDs {
					bl, gErr := tx.GetBlocklistItemByID(ctx, in.UserID, blID)
					if gErr != nil {
						continue
					}
					if semanticKey(bl.IntentText) == candKey || strings.EqualFold(strings.TrimSpace(bl.IntentText), query) {
						if pr.RevertedByRevisionID != nil {
							out.SkippedByUndo = true
							idempotentHit = true
							return nil
						}
						out.BlocklistItem = bl
						out.Revision = pr
						out.Event = protocol.MemoryEventDTO{
							Action:       protocol.MemoryActionForget,
							Scope:        in.Scope,
							RevisionID:   pr.ID,
							Summary:      "已记录遗忘屏蔽规则",
							BlocklistIDs: pr.BlocklistIDs,
							CanRevert:    true,
						}
						idempotentHit = true
						return nil
					}
				}
			}
		}

		now := s.now()
		// D3 precision forget: scan active + superseded versions (including expired), match per-version,
		// and soft-delete matched versions via SoftDeleteMemoryVersion (never resurrects older versions,
		// safely clears incoming superseded_by pointers).
		candidates, err := tx.ListMemories(ctx, store.MemoryFilter{
			UserID:         in.UserID,
			Scope:          in.Scope,
			BotID:          in.BotID,
			Statuses:       []protocol.MemoryStatus{protocol.MemoryStatusActive, protocol.MemoryStatusSuperseded},
			IncludeExpired: true,
			IncludeHistory: true,
			Now:            now,
		})
		if err != nil {
			return err
		}

		// Create active blocklist entry first so we can test & attach its ID to revision.
		blItem, err := tx.CreateBlocklistItem(ctx, store.MemoryBlocklistItem{
			UserID:             in.UserID,
			BotID:              blockBotID,
			IntentText:         query,
			NormalizedKeywords: keywords,
			Embedding:          queryVec,
			SourceMessageID:    in.SourceMessageID,
			IsActive:           true,
		})
		if err != nil {
			return err
		}
		out.BlocklistItem = blItem

		blPayload, _ := json.Marshal(blItem.ToDTO())
		if _, err := tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     in.UserID,
			EntityType: protocol.SyncEntityBlocklist,
			EntityID:   blItem.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    blPayload,
		}); err != nil {
			return err
		}

		var removedSnapshots []store.Memory
		for _, m := range candidates {
			if matched, _ := MatchesBlocklist(blItem, m.Content, m.Embedding); matched {
				removedSnapshots = append(removedSnapshots, m)
				if _, err := tx.SoftDeleteMemoryVersion(ctx, in.UserID, m.ID, now); err != nil {
					return err
				}
				delPayload, _ := json.Marshal(map[string]any{"id": m.ID, "deleted": true})
				if seq, err := tx.AppendSyncEvent(ctx, store.SyncEvent{
					UserID:     in.UserID,
					EntityType: protocol.SyncEntityMemory,
					EntityID:   m.ID,
					Op:         protocol.SyncOpDelete,
					Payload:    delPayload,
				}); err == nil {
					changeSeq = seq
				}
			}
		}
		out.RemovedMemories = removedSnapshots

		// Clean matching closed topic_segments summaries so forgotten facts are not recalled from topic summaries.
		var targetBotIDs []string
		if blockBotID != nil {
			targetBotIDs = []string{*blockBotID}
		} else if bots, bErr := tx.ListBots(ctx, in.UserID, ""); bErr == nil {
			for _, b := range bots {
				targetBotIDs = append(targetBotIDs, b.ID)
			}
		}
		for _, bid := range targetBotIDs {
			segs, sErr := tx.ListClosedTopicSegments(ctx, in.UserID, bid, 200)
			if sErr != nil {
				continue
			}
			for _, seg := range segs {
				if strings.TrimSpace(seg.Summary) == "" && len(seg.KeyEntities) == 0 {
					continue
				}
				combined := seg.Summary + " " + strings.Join(seg.KeyEntities, " ")
				if matched, _ := MatchesBlocklist(blItem, combined, seg.Embedding); matched {
					seg.Summary = ""
					seg.KeyEntities = []string{}
					seg.Embedding = nil
					if _, uErr := tx.UpdateTopicSegment(ctx, seg); uErr == nil {
						out.CleanedSegments++
					}
				}
			}
		}

		beforeRaw, _ := json.Marshal(removedSnapshots)
		rev, err := tx.CreateMemoryRevision(ctx, store.MemoryRevision{
			UserID:           in.UserID,
			BotID:            blockBotID,
			Action:           protocol.MemoryActionForget,
			BeforeSnapshot:   beforeRaw,
			BlocklistIDs:     []string{blItem.ID},
			Actor:            in.Actor,
			TriggerMessageID: in.TriggerMessageID,
		})
		if err != nil {
			return err
		}
		out.Revision = rev

		summary := fmt.Sprintf("已忘掉 %d 条相关记忆并加入屏蔽列表", len(removedSnapshots))
		if len(removedSnapshots) == 0 {
			summary = "已记录遗忘屏蔽规则"
		}
		out.Event = protocol.MemoryEventDTO{
			Action:       protocol.MemoryActionForget,
			Scope:        in.Scope,
			RevisionID:   rev.ID,
			Summary:      summary,
			BlocklistIDs: []string{blItem.ID},
			CanRevert:    true,
		}
		return nil
	})
	if err != nil {
		return ForgetOutput{}, err
	}
	if idempotentHit {
		return out, nil
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMemoryChanged,
		UserID:    in.UserID,
		ChangeSeq: changeSeq,
		Data: protocol.MemoryChangedEventData{
			Scope:      in.Scope,
			BotID:      blockBotID,
			Action:     protocol.MemoryActionForget,
			RevisionID: out.Revision.ID,
		},
	})
	return out, nil
}

// RevertRevision atomically undoes a memory revision.
// For `forget`, it restores all deleted memories from before_snapshot AND deactivates all associated blocklist_ids.
func (s *Service) RevertRevision(ctx context.Context, userID, revisionID string) (protocol.RevertMemoryRevisionResponse, error) {
	var (
		resp      protocol.RevertMemoryRevisionResponse
		changeSeq int64
		scope     protocol.MemoryScope = protocol.MemoryScopeGlobal
		botID     *string
	)

	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		rev, err := tx.GetMemoryRevisionByID(ctx, userID, revisionID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "memory revision not found")
			}
			return err
		}
		if err := tx.AcquireMemoryScopeLock(ctx, userID, rev.BotID); err != nil {
			return err
		}
		// Re-fetch inside scope lock to serialize concurrent reverts and manual edits.
		rev, err = tx.GetMemoryRevisionByID(ctx, userID, revisionID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "memory revision not found")
			}
			return err
		}
		if rev.RevertedByRevisionID != nil {
			return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "revision has already been reverted")
		}
		botID = rev.BotID
		if botID != nil {
			scope = protocol.MemoryScopeBot
		}

		var restoredIDs []string
		var deactivatedBL []string
		revisionsToMark := []string{rev.ID}

		switch rev.Action {
		case protocol.MemoryActionCreate:
			if rev.MemoryID != nil {
				cur, gErr := tx.GetMemoryByID(ctx, userID, *rev.MemoryID)
				if errors.Is(gErr, store.ErrNotFound) {
					return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "该记忆已被删除或不存在，无法撤销")
				}
				if gErr != nil {
					return gErr
				}
				if cur.Status != protocol.MemoryStatusActive || cur.ValidUntil != nil {
					return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "该记忆已被修改、演进或删除，为避免覆盖变更，已取消自动撤销")
				}
				if len(rev.AfterSnapshot) > 0 {
					var afterSnap store.Memory
					if uErr := json.Unmarshal(rev.AfterSnapshot, &afterSnap); uErr == nil && afterSnap.ID != "" {
						if (afterSnap.Version > 0 && cur.Version != afterSnap.Version) ||
							cur.Content != afterSnap.Content ||
							cur.IsPinned != afterSnap.IsPinned {
							return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "该记忆已被手动编辑、置顶或变更，为避免覆盖你的修改，已取消自动撤销")
						}
					}
				}
				if _, err := tx.SoftDeleteMemoryVersion(ctx, userID, cur.ID, s.now()); err != nil {
					return err
				}
				payload, _ := json.Marshal(map[string]any{"id": cur.ID, "deleted": true})
				changeSeq, _ = tx.AppendSyncEvent(ctx, store.SyncEvent{
					UserID:     userID,
					EntityType: protocol.SyncEntityMemory,
					EntityID:   cur.ID,
					Op:         protocol.SyncOpDelete,
					Payload:    payload,
				})
			}

		case protocol.MemoryActionUpdate, protocol.MemoryActionDelete, protocol.MemoryActionArchive, protocol.MemoryActionRestore, store.MemoryActionComplete, store.MemoryActionCancel:
			if len(rev.BeforeSnapshot) > 0 {
				var prev store.Memory
				if err := json.Unmarshal(rev.BeforeSnapshot, &prev); err == nil && prev.ID != "" {
					if rev.Action == store.MemoryActionComplete || rev.Action == store.MemoryActionCancel {
						if cur, gErr := tx.GetMemoryByID(ctx, userID, prev.ID); gErr == nil && cur.Status == protocol.MemoryStatusDeleted {
							return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "该记忆已被遗忘或删除，为避免复活已遗忘记忆，已取消自动撤销")
						}
					}
					saved, err := tx.UpdateMemoryForce(ctx, prev)
					if err != nil {
						return err
					}
					restoredIDs = append(restoredIDs, saved.ID)
					payload, _ := json.Marshal(saved.ToDTO())
					changeSeq, _ = tx.AppendSyncEvent(ctx, store.SyncEvent{
						UserID:     userID,
						EntityType: protocol.SyncEntityMemory,
						EntityID:   saved.ID,
						Op:         protocol.SyncOpUpsert,
						Payload:    payload,
					})
				}
			}

		case store.MemoryActionSupersede:
			// V2.8 D3 atomic batch supersede revert:
			// Pre-validate that the new version was not manually edited/pinned/deleted AND the old version
			// was not forgotten/deleted, then atomically soft-delete the new version and restore the old version.
			batchRevs := []store.MemoryRevision{rev}
			if rev.BatchID != nil && strings.TrimSpace(*rev.BatchID) != "" {
				if listed, bErr := tx.ListMemoryRevisionsByBatch(ctx, userID, strings.TrimSpace(*rev.BatchID)); bErr == nil && len(listed) > 0 {
					batchRevs = listed
				}
			}
			pendingRevs := make([]store.MemoryRevision, 0, len(batchRevs))
			for _, br := range batchRevs {
				if br.RevertedByRevisionID != nil || br.Action != store.MemoryActionSupersede {
					continue
				}
				pendingRevs = append(pendingRevs, br)
			}
			if len(pendingRevs) == 0 {
				return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "该演进记录已被撤销")
			}

			for _, br := range pendingRevs {
				if len(br.BeforeSnapshot) == 0 && len(br.AfterSnapshot) > 0 {
					var afterSnap store.Memory
					if uErr := json.Unmarshal(br.AfterSnapshot, &afterSnap); uErr == nil && afterSnap.ID != "" {
						cur, gErr := tx.GetMemoryByID(ctx, userID, afterSnap.ID)
						if errors.Is(gErr, store.ErrNotFound) {
							return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "新版本记忆已被删除或变更，无法安全撤销")
						}
						if gErr != nil {
							return gErr
						}
						if cur.Version != afterSnap.Version ||
							cur.Status != afterSnap.Status ||
							cur.IsPinned != afterSnap.IsPinned ||
							cur.Content != afterSnap.Content {
							return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "新版本记忆已被手动编辑、置顶或删除，为避免覆盖你的修改，已取消自动撤销")
						}
					}
				} else if len(br.BeforeSnapshot) > 0 {
					var prev store.Memory
					if uErr := json.Unmarshal(br.BeforeSnapshot, &prev); uErr == nil && prev.ID != "" {
						cur, gErr := tx.GetMemoryByID(ctx, userID, prev.ID)
						if errors.Is(gErr, store.ErrNotFound) || (gErr == nil && cur.Status == protocol.MemoryStatusDeleted) {
							return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "原版本记忆已被遗忘或删除，为避免复活已遗忘记忆，已取消自动撤销")
						}
						if gErr != nil {
							return gErr
						}
					}
				}
			}

			revisionsToMark = make([]string, 0, len(pendingRevs))
			now := s.now()
			for _, br := range pendingRevs {
				revisionsToMark = append(revisionsToMark, br.ID)
				if len(br.BeforeSnapshot) == 0 && br.MemoryID != nil {
					if _, sErr := tx.SoftDeleteMemoryVersion(ctx, userID, *br.MemoryID, now); sErr != nil && !errors.Is(sErr, store.ErrNotFound) {
						return sErr
					}
					delPayload, _ := json.Marshal(map[string]any{"id": *br.MemoryID, "deleted": true})
					if seq, seqErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
						UserID:     userID,
						EntityType: protocol.SyncEntityMemory,
						EntityID:   *br.MemoryID,
						Op:         protocol.SyncOpDelete,
						Payload:    delPayload,
					}); seqErr == nil {
						changeSeq = seq
					}
				}
			}
			for _, br := range pendingRevs {
				if len(br.BeforeSnapshot) > 0 {
					var prev store.Memory
					if uErr := json.Unmarshal(br.BeforeSnapshot, &prev); uErr == nil && prev.ID != "" {
						saved, sErr := tx.UpdateMemoryForce(ctx, prev)
						if sErr != nil {
							return sErr
						}
						restoredIDs = append(restoredIDs, saved.ID)
						payload, _ := json.Marshal(saved.ToDTO())
						if seq, seqErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
							UserID:     userID,
							EntityType: protocol.SyncEntityMemory,
							EntityID:   saved.ID,
							Op:         protocol.SyncOpUpsert,
							Payload:    payload,
						}); seqErr == nil {
							changeSeq = seq
						}
					}
				}
			}

		case store.MemoryActionSleepArchive, store.MemoryActionSleepMerge:
			// V2.5-A: If batch_id is set, atomically roll back the entire sleep consolidation batch
			// (soft-delete synthesized hot memory AND restore all archived source memories from before_snapshot).
			// Pre-validate every affected memory before mutating anything so user edits/pins/forgets are
			// never silently overwritten or resurrected (returns 409 Conflict atomically).
			batchRevs := []store.MemoryRevision{rev}
			if rev.BatchID != nil && strings.TrimSpace(*rev.BatchID) != "" {
				if listed, bErr := tx.ListMemoryRevisionsByBatch(ctx, userID, strings.TrimSpace(*rev.BatchID)); bErr == nil && len(listed) > 0 {
					batchRevs = listed
				}
			}
			pendingRevs := make([]store.MemoryRevision, 0, len(batchRevs))
			for _, br := range batchRevs {
				if br.RevertedByRevisionID != nil {
					continue
				}
				if br.Action != store.MemoryActionSleepArchive && br.Action != store.MemoryActionSleepMerge {
					continue
				}
				pendingRevs = append(pendingRevs, br)
			}
			if len(pendingRevs) == 0 {
				return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "该整理批次已被撤销")
			}
			for _, br := range pendingRevs {
				if len(br.AfterSnapshot) > 0 {
					var afterSnap store.Memory
					if uErr := json.Unmarshal(br.AfterSnapshot, &afterSnap); uErr == nil && afterSnap.ID != "" {
						cur, gErr := tx.GetMemoryByID(ctx, userID, afterSnap.ID)
						if errors.Is(gErr, store.ErrNotFound) {
							return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "该整理批次涉及的记忆已被删除或变更，无法安全撤销")
						}
						if gErr != nil {
							return gErr
						}
						if cur.Version != afterSnap.Version ||
							cur.Status != afterSnap.Status ||
							cur.Tier != afterSnap.Tier ||
							cur.IsPinned != afterSnap.IsPinned ||
							cur.Content != afterSnap.Content {
							return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "该整理批次中的记忆在整理后已被手动编辑、置顶或删除，为避免覆盖你的修改，已取消自动撤销")
						}
					}
				} else if len(br.BeforeSnapshot) > 0 {
					var prev store.Memory
					if uErr := json.Unmarshal(br.BeforeSnapshot, &prev); uErr == nil && prev.ID != "" {
						cur, gErr := tx.GetMemoryByID(ctx, userID, prev.ID)
						if errors.Is(gErr, store.ErrNotFound) || (gErr == nil && cur.Status == protocol.MemoryStatusDeleted) {
							return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "该整理批次涉及的记忆已被遗忘或删除，为避免复活已遗忘记忆，已取消自动撤销")
						}
						if gErr != nil {
							return gErr
						}
					}
				} else if br.MemoryID != nil {
					cur, gErr := tx.GetMemoryByID(ctx, userID, *br.MemoryID)
					if errors.Is(gErr, store.ErrNotFound) || (gErr == nil && (cur.IsPinned || cur.Version > 1 || cur.Status == protocol.MemoryStatusDeleted)) {
						return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "该整理批次生成的记忆已被手动修改或删除，无法安全撤销")
					}
					if gErr != nil {
						return gErr
					}
				}
			}

			revisionsToMark = make([]string, 0, len(pendingRevs))
			for _, br := range pendingRevs {
				revisionsToMark = append(revisionsToMark, br.ID)
				if len(br.BeforeSnapshot) > 0 {
					var prev store.Memory
					if uErr := json.Unmarshal(br.BeforeSnapshot, &prev); uErr == nil && prev.ID != "" {
						saved, sErr := tx.UpdateMemoryForce(ctx, prev)
						if sErr != nil {
							return sErr
						}
						restoredIDs = append(restoredIDs, saved.ID)
						payload, _ := json.Marshal(saved.ToDTOV25())
						if seq, seqErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
							UserID:     userID,
							EntityType: protocol.SyncEntityMemory,
							EntityID:   saved.ID,
							Op:         protocol.SyncOpUpsert,
							Payload:    payload,
						}); seqErr == nil {
							changeSeq = seq
						}
					}
				} else if br.MemoryID != nil {
					// Newly synthesized memory created by sleep_merge -> soft-delete it.
					if cur, gErr := tx.GetMemoryByID(ctx, userID, *br.MemoryID); gErr == nil {
						cur.Status = protocol.MemoryStatusDeleted
						if _, sErr := tx.UpdateMemoryForce(ctx, cur); sErr != nil {
							return sErr
						}
						delPayload, _ := json.Marshal(map[string]any{"id": cur.ID, "deleted": true})
						if seq, seqErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
							UserID:     userID,
							EntityType: protocol.SyncEntityMemory,
							EntityID:   cur.ID,
							Op:         protocol.SyncOpDelete,
							Payload:    delPayload,
						}); seqErr == nil {
							changeSeq = seq
						}
					}
				}
			}

		case protocol.MemoryActionForget:
			// Atomically restore removed memories AND deactivate associated blocklist rules.
			if len(rev.BeforeSnapshot) > 0 {
				var removed []store.Memory
				if err := json.Unmarshal(rev.BeforeSnapshot, &removed); err == nil {
					for _, prev := range removed {
						if prev.ID == "" {
							continue
						}
						saved, err := tx.UpdateMemoryForce(ctx, prev)
						if err != nil {
							return err
						}
						restoredIDs = append(restoredIDs, saved.ID)
						payload, _ := json.Marshal(saved.ToDTO())
						if seq, err := tx.AppendSyncEvent(ctx, store.SyncEvent{
							UserID:     userID,
							EntityType: protocol.SyncEntityMemory,
							EntityID:   saved.ID,
							Op:         protocol.SyncOpUpsert,
							Payload:    payload,
						}); err == nil {
							changeSeq = seq
						}
					}
				}
			}
			for _, blID := range rev.BlocklistIDs {
				updatedBL, err := tx.SetBlocklistItemActive(ctx, userID, blID, false)
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					return err
				}
				if err == nil {
					deactivatedBL = append(deactivatedBL, blID)
					blPayload, _ := json.Marshal(updatedBL.ToDTO())
					if seq, err := tx.AppendSyncEvent(ctx, store.SyncEvent{
						UserID:     userID,
						EntityType: protocol.SyncEntityBlocklist,
						EntityID:   blID,
						Op:         protocol.SyncOpDelete,
						Payload:    blPayload,
					}); err == nil {
						changeSeq = seq
					}
				}
			}
		}

		revertRev, err := tx.CreateMemoryRevision(ctx, store.MemoryRevision{
			ID:           uuid.NewString(),
			MemoryID:     rev.MemoryID,
			UserID:       userID,
			BotID:        rev.BotID,
			Action:       protocol.MemoryActionRevert,
			BlocklistIDs: deactivatedBL,
			Actor:        protocol.MemoryActorUser,
			BatchID:      nil,
		})
		if err != nil {
			return err
		}
		for _, rid := range revisionsToMark {
			if err := tx.MarkRevisionReverted(ctx, userID, rid, revertRev.ID); err != nil {
				return err
			}
		}

		resp = protocol.RevertMemoryRevisionResponse{
			RevertRevision:       revertRev.ToDTO(),
			RestoredMemoryIDs:    restoredIDs,
			DeactivatedBlocklist: deactivatedBL,
		}
		return nil
	})
	if err != nil {
		return protocol.RevertMemoryRevisionResponse{}, err
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMemoryChanged,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.MemoryChangedEventData{
			Scope:      scope,
			BotID:      botID,
			Action:     protocol.MemoryActionRevert,
			RevisionID: resp.RevertRevision.ID,
		},
	})
	return resp, nil
}

func (s *Service) ListRevisions(ctx context.Context, userID string, scope protocol.MemoryScope, botID *string, limit int) (protocol.ListMemoryRevisionsResponse, error) {
	v25, err := s.ListRevisionsV25(ctx, userID, scope, botID, limit)
	if err != nil {
		return protocol.ListMemoryRevisionsResponse{}, err
	}
	out := make([]protocol.MemoryRevisionDTO, len(v25.Revisions))
	for i, r := range v25.Revisions {
		out[i] = r.MemoryRevisionDTO
	}
	return protocol.ListMemoryRevisionsResponse{Revisions: out}, nil
}

func (s *Service) ListRevisionsV25(ctx context.Context, userID string, scope protocol.MemoryScope, botID *string, limit int) (ListMemoryRevisionsResponseV25, error) {
	var filterBotID *string
	if scope == protocol.MemoryScopeGlobal {
		empty := ""
		filterBotID = &empty
	} else if scope == protocol.MemoryScopeBot && botID != nil {
		filterBotID = botID
	}
	revs, err := s.store.ListMemoryRevisions(ctx, userID, filterBotID, limit)
	if err != nil {
		return ListMemoryRevisionsResponseV25{}, err
	}
	out := make([]store.MemoryRevisionDTOV25, 0, len(revs))
	for _, r := range revs {
		out = append(out, r.ToDTOV25())
	}
	return ListMemoryRevisionsResponseV25{Revisions: out}, nil
}

func (s *Service) ListSleepRuns(ctx context.Context, userID string, limit int) (ListMemorySleepRunsResponse, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	runs, err := s.store.ListMemorySleepRuns(ctx, userID, limit)
	if err != nil {
		return ListMemorySleepRunsResponse{}, err
	}
	return ListMemorySleepRunsResponse{Runs: runs}, nil
}

func (s *Service) TriggerSleepRun(ctx context.Context, userID string) (store.MemorySleepRun, error) {
	if s.sleepConsolidator == nil {
		return store.MemorySleepRun{}, httpx.NewError(http.StatusServiceUnavailable, protocol.ErrInternal, "memory sleep consolidator unavailable")
	}
	return s.sleepConsolidator.RunForUser(ctx, userID, store.MemorySleepTriggerManual, s.now())
}

func (s *Service) ListBlocklist(ctx context.Context, userID string, scope protocol.MemoryScope, botID *string) (protocol.ListMemoryBlocklistResponse, error) {
	if scope == "" {
		if botID != nil && strings.TrimSpace(*botID) != "" {
			scope = protocol.MemoryScopeBot
		} else {
			scope = protocol.MemoryScopeGlobal
		}
	}
	var (
		items []store.MemoryBlocklistItem
		err   error
	)
	switch scope {
	case protocol.MemoryScopeAll:
		items, err = s.store.ListBlocklistItems(ctx, userID, nil, true)
	case protocol.MemoryScopeBot:
		if botID == nil || strings.TrimSpace(*botID) == "" {
			return protocol.ListMemoryBlocklistResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "bot_id is required for bot blocklist scope")
		}
		bid := strings.TrimSpace(*botID)
		items, err = s.store.ListBlocklistItemsStrict(ctx, userID, &bid, true)
	default:
		// Global scope: strictly bot_id IS NULL.
		items, err = s.store.ListBlocklistItemsStrict(ctx, userID, nil, true)
	}
	if err != nil {
		return protocol.ListMemoryBlocklistResponse{}, err
	}
	out := make([]protocol.MemoryBlocklistDTO, 0, len(items))
	for _, it := range items {
		out = append(out, it.ToDTO())
	}
	return protocol.ListMemoryBlocklistResponse{Items: out}, nil
}

func (s *Service) DeleteBlocklistItem(ctx context.Context, userID, itemID string) error {
	var changeSeq int64
	var updated store.MemoryBlocklistItem
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var err error
		updated, err = tx.SetBlocklistItemActive(ctx, userID, itemID, false)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "blocklist item not found")
			}
			return err
		}
		payload, _ := json.Marshal(updated.ToDTO())
		changeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityBlocklist,
			EntityID:   updated.ID,
			Op:         protocol.SyncOpDelete,
			Payload:    payload,
		})
		return err
	})
	if err != nil {
		return err
	}
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMemoryChanged,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.MemoryChangedEventData{
			Scope:  updated.Scope(),
			BotID:  updated.BotID,
			Action: protocol.MemoryActionDelete,
		},
	})
	return nil
}

func sameBotScope(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}
