package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/searchtok"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// CompleteOrCancelInput configures an atomic cooldown transition for a finished or canceled temporary memory.
type CompleteOrCancelInput struct {
	UserID           string
	TargetMemoryID   string
	Action           protocol.MemoryRevisionAction // store.MemoryActionComplete | store.MemoryActionCancel
	Actor            protocol.MemoryRevisionActor
	SourceMessageID  *string
	TriggerMessageID *string
}

// CompleteOrCancelOutput reports the outcome of CompleteOrCancelMemory.
type CompleteOrCancelOutput struct {
	Memory   store.Memory
	Revision store.MemoryRevision
	Skipped  bool
	Reason   string
}

// CompleteOrCancelMemory validates strict user_id ownership, exempts pinned memories,
// cools down the target temporary/episodic memory into cold+expired with valid_until=now,
// and records a full before/after memory_revisions snapshot for one-click undo.
func (s *Service) CompleteOrCancelMemory(ctx context.Context, in CompleteOrCancelInput) (CompleteOrCancelOutput, error) {
	userID := strings.TrimSpace(in.UserID)
	targetID := strings.TrimSpace(in.TargetMemoryID)
	if userID == "" || targetID == "" {
		return CompleteOrCancelOutput{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "user_id and target_memory_id are required")
	}

	action := in.Action
	var archivedReason string
	switch action {
	case store.MemoryActionComplete:
		archivedReason = store.MemoryArchivedReasonCompleted
	case store.MemoryActionCancel:
		archivedReason = store.MemoryArchivedReasonCanceled
	default:
		return CompleteOrCancelOutput{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "action must be complete or cancel")
	}

	actor := in.Actor
	if actor == "" {
		actor = protocol.MemoryActorAsyncWorker
	}
	now := s.now()

	var (
		out       CompleteOrCancelOutput
		changeSeq int64
		scope     protocol.MemoryScope = protocol.MemoryScopeGlobal
		botID     *string
	)

	err := s.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		cur, gErr := tx.GetMemoryByID(txCtx, userID, targetID)
		if gErr != nil {
			if errors.Is(gErr, store.ErrNotFound) {
				return store.ErrNotFound
			}
			return gErr
		}
		if err := tx.AcquireMemoryScopeLock(txCtx, userID, cur.BotID); err != nil {
			return err
		}
		// Re-fetch under lock to avoid TOCTOU races with concurrent edits or pins.
		cur, gErr = tx.GetMemoryByID(txCtx, userID, targetID)
		if gErr != nil {
			if errors.Is(gErr, store.ErrNotFound) {
				return store.ErrNotFound
			}
			return gErr
		}
		if cur.UserID != userID {
			return store.ErrNotFound
		}
		if cur.IsPinned {
			out.Skipped = true
			out.Reason = "pinned_exempt"
			out.Memory = cur
			return nil
		}
		if cur.Status != protocol.MemoryStatusActive || cur.ValidUntil != nil {
			out.Skipped = true
			out.Reason = "not_active"
			out.Memory = cur
			return nil
		}

		beforeRaw, _ := json.Marshal(cur)
		updated := cur
		updated.Tier = protocol.MemoryTierCold
		updated.Status = protocol.MemoryStatusExpired
		vu := now
		updated.ValidUntil = &vu
		updated.ArchivedReason = archivedReason

		saved, uErr := tx.UpdateMemoryOptimistic(txCtx, updated, cur.Version)
		if uErr != nil {
			return uErr
		}
		afterRaw, _ := json.Marshal(saved)
		rev, rErr := tx.CreateMemoryRevision(txCtx, store.MemoryRevision{
			MemoryID:         &saved.ID,
			UserID:           userID,
			BotID:            saved.BotID,
			Action:           action,
			BeforeSnapshot:   beforeRaw,
			AfterSnapshot:    afterRaw,
			Actor:            actor,
			TriggerMessageID: in.TriggerMessageID,
		})
		if rErr != nil {
			return rErr
		}

		payload, _ := json.Marshal(saved.ToDTOV25())
		seq, sErr := tx.AppendSyncEvent(txCtx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityMemory,
			EntityID:   saved.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		if sErr != nil {
			return sErr
		}
		changeSeq = seq
		scope = saved.Scope()
		botID = saved.BotID
		out.Memory = saved
		out.Revision = rev
		return nil
	})
	if err != nil {
		return CompleteOrCancelOutput{}, err
	}
	if out.Skipped {
		return out, nil
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMemoryChanged,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.MemoryChangedEventData{
			Scope:      scope,
			BotID:      botID,
			Action:     action,
			MemoryID:   &out.Memory.ID,
			RevisionID: out.Revision.ID,
		},
	})
	return out, nil
}

// ExtractSupersedeInput configures a bi-temporal fact evolution triggered by async extraction.
type ExtractSupersedeInput struct {
	UserID           string
	Scope            protocol.MemoryScope
	BotID            *string
	TargetMemoryID   string
	Content          string
	MemoryKind       store.MemoryKind
	Source           protocol.MemorySource
	Actor            protocol.MemoryRevisionActor
	SourceMessageID  *string
	SourceQuote      string
	TriggerMessageID *string
	ExpiresAt        *time.Time
	Embedding        []float32
}

// SupersedeExtractedMemory applies a bi-temporal supersede via WS-1's atomic SupersedeMemoryTx,
// writing paired batch_id memory_revisions and sync events while preserving secret redaction
// and blocklist dual-gating.
func (s *Service) SupersedeExtractedMemory(ctx context.Context, in ExtractSupersedeInput) (UpsertOutput, error) {
	userID := strings.TrimSpace(in.UserID)
	targetID := strings.TrimSpace(in.TargetMemoryID)
	content := strings.TrimSpace(in.Content)
	if userID == "" || targetID == "" || content == "" {
		return UpsertOutput{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "user_id, target_memory_id, and content are required")
	}

	var scopeBotID *string
	if in.Scope == protocol.MemoryScopeBot && in.BotID != nil && strings.TrimSpace(*in.BotID) != "" {
		v := strings.TrimSpace(*in.BotID)
		scopeBotID = &v
	}

	redacted := RedactSecrets(content)
	content = strings.TrimSpace(redacted.Content)
	if in.Source == protocol.MemorySourceAuto && redacted.HadSecret {
		stripped := strings.TrimSpace(strings.ReplaceAll(content, RedactedPlaceholder, ""))
		if len([]rune(stripped)) < 4 {
			return UpsertOutput{RedactedSecrets: true, BlockedByGate: true}, nil
		}
	}

	runeLen := utf8.RuneCountInString(content)
	if runeLen > SingleItemHardRunes {
		return UpsertOutput{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("memory exceeds hard length limit of %d characters", SingleItemHardRunes))
	}

	vec := in.Embedding
	if len(vec) == 0 && s.embedder != nil {
		if vecs, err := s.embedder.EmbedAndBill(ctx, userID, scopeBotID, nil, []string{content}); err == nil && len(vecs) == 1 {
			vec = vecs[0]
		}
	}

	if in.Source == protocol.MemorySourceAuto {
		activeBL, err := s.store.ListBlocklistItems(ctx, userID, scopeBotID, true)
		if err != nil {
			return UpsertOutput{}, err
		}
		for _, item := range activeBL {
			if blocked, _ := MatchesBlocklist(item, content, vec); blocked {
				return UpsertOutput{BlockedByGate: true}, nil
			}
		}
	}

	cfg := s.BudgetConfig(ctx)
	procCfg := s.ProceduralBudget(ctx)
	now := s.now()
	actor := in.Actor
	if actor == "" {
		actor = protocol.MemoryActorAsyncWorker
	}
	source := in.Source
	if source == "" {
		source = protocol.MemorySourceAuto
	}

	var (
		result    UpsertOutput
		changeSeq int64
		resScope  protocol.MemoryScope = protocol.MemoryScopeGlobal
		resBotID  *string
	)
	result.RedactedSecrets = redacted.HadSecret
	result.SoftLengthWarn = runeLen > SingleItemSoftRunes

	err := s.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		cur, gErr := tx.GetMemoryByID(txCtx, userID, targetID)
		if gErr != nil {
			return gErr
		}
		if cur.UserID != userID {
			return store.ErrNotFound
		}
		if in.Scope != "" && !sameBotScope(cur.BotID, scopeBotID) {
			return store.ErrNotFound
		}
		if err := tx.AcquireMemoryScopeLock(txCtx, userID, cur.BotID); err != nil {
			return err
		}
		cur, gErr = tx.GetMemoryByID(txCtx, userID, targetID)
		if gErr != nil {
			return gErr
		}
		if cur.Status != protocol.MemoryStatusActive || cur.ValidUntil != nil {
			return store.ErrConflict
		}

		kind := in.MemoryKind
		if !kind.IsValid() {
			if cur.MemoryKind.IsValid() {
				kind = cur.MemoryKind
			} else {
				kind = store.NormalizeMemoryKind("", in.ExpiresAt)
			}
		}

		tokEst := store.EstimateTokens(content)
		targetTier := cur.Tier
		if targetTier == "" {
			targetTier = protocol.MemoryTierHot
		}
		if targetTier == protocol.MemoryTierHot {
			if kind == store.MemoryKindProcedural {
				t, bErr := s.enforceProceduralBudgetInTx(txCtx, tx, userID, cur.BotID, tokEst, source, procCfg, now, cur.ID)
				if bErr != nil {
					return bErr
				}
				targetTier = t
			} else {
				t, bErr := s.enforceHotBudgetInTx(txCtx, tx, userID, cur.BotID, tokEst, source, cfg, now, cur.ID)
				if bErr != nil {
					return bErr
				}
				targetTier = t
			}
		}

		supRes, supErr := tx.SupersedeMemoryTx(txCtx, store.SupersedeMemoryInput{
			UserID:          userID,
			TargetMemoryID:  targetID,
			ExpectedVersion: cur.Version,
			EffectiveAt:     now,
			NewMemory: store.Memory{
				UserID:          userID,
				BotID:           cur.BotID,
				Tier:            targetTier,
				Status:          protocol.MemoryStatusActive,
				Content:         content,
				Source:          source,
				SourceMessageID: in.SourceMessageID,
				SourceQuote:     in.SourceQuote,
				IsPinned:        cur.IsPinned,
				ExpiresAt:       in.ExpiresAt,
				Version:         1,
				ContentHash:     computeContentHash(content),
				TokenEstimate:   tokEst,
				Embedding:       vec,
				MemoryKind:      kind,
				SearchTokens:    searchtok.TokenizeDocument(content, searchtok.MemoryDocMaxRunes),
			},
		})
		if supErr != nil {
			return supErr
		}

		batchID := uuid.NewString()
		oldBeforeRaw, _ := json.Marshal(supRes.OldBefore)
		oldAfterRaw, _ := json.Marshal(supRes.OldAfter)
		if _, err := tx.CreateMemoryRevision(txCtx, store.MemoryRevision{
			MemoryID:         &supRes.OldAfter.ID,
			UserID:           userID,
			BotID:            supRes.OldAfter.BotID,
			Action:           store.MemoryActionSupersede,
			BeforeSnapshot:   oldBeforeRaw,
			AfterSnapshot:    oldAfterRaw,
			Actor:            actor,
			TriggerMessageID: in.TriggerMessageID,
			BatchID:          &batchID,
		}); err != nil {
			return err
		}

		newAfterRaw, _ := json.Marshal(supRes.NewMemory)
		newRev, err := tx.CreateMemoryRevision(txCtx, store.MemoryRevision{
			MemoryID:         &supRes.NewMemory.ID,
			UserID:           userID,
			BotID:            supRes.NewMemory.BotID,
			Action:           store.MemoryActionSupersede,
			AfterSnapshot:    newAfterRaw,
			Actor:            actor,
			TriggerMessageID: in.TriggerMessageID,
			BatchID:          &batchID,
		})
		if err != nil {
			return err
		}

		delOldPayload, _ := json.Marshal(map[string]any{"id": supRes.OldAfter.ID, "superseded": true})
		if _, err := tx.AppendSyncEvent(txCtx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityMemory,
			EntityID:   supRes.OldAfter.ID,
			Op:         protocol.SyncOpDelete,
			Payload:    delOldPayload,
		}); err != nil {
			return err
		}

		upsertNewPayload, _ := json.Marshal(supRes.NewMemory.ToDTO())
		seq, err := tx.AppendSyncEvent(txCtx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityMemory,
			EntityID:   supRes.NewMemory.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    upsertNewPayload,
		})
		if err != nil {
			return err
		}

		changeSeq = seq
		resScope = supRes.NewMemory.Scope()
		resBotID = supRes.NewMemory.BotID
		result.Memory = supRes.NewMemory
		result.Revision = newRev
		result.Event = protocol.MemoryEventDTO{
			Action:     store.MemoryActionSupersede,
			Scope:      resScope,
			MemoryID:   &supRes.NewMemory.ID,
			RevisionID: newRev.ID,
			Summary:    "已更新 1 条记忆",
			CanRevert:  true,
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, errAutoExtractPaused) {
			result.BlockedByGate = true
			result.SkippedByBudget = true
			return result, nil
		}
		var apiErr *httpx.AppError
		if errors.As(err, &apiErr) && apiErr.Code == protocol.ErrMemoryBudgetExceeded {
			result.BlockedByGate = true
			result.SkippedByBudget = true
			return result, nil
		}
		return UpsertOutput{}, err
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMemoryChanged,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.MemoryChangedEventData{
			Scope:      resScope,
			BotID:      resBotID,
			Action:     store.MemoryActionSupersede,
			MemoryID:   result.Event.MemoryID,
			RevisionID: result.Revision.ID,
		},
	})
	return result, nil
}

// ExtractCreateInput wraps UpsertInput with V2.8 four-kind MemoryKind classification.
type ExtractCreateInput struct {
	UpsertInput
	MemoryKind store.MemoryKind
}

// CreateExtractedMemory runs UpsertMemory (preserving redaction, blocklist, budget, and sync events)
// with the validated V2.8 MemoryKind so procedural memories use the decoupled short-slot budget.
func (s *Service) CreateExtractedMemory(ctx context.Context, in ExtractCreateInput) (UpsertOutput, error) {
	kind := store.NormalizeMemoryKind(in.MemoryKind, in.ExpiresAt)
	up := in.UpsertInput
	if !up.MemoryKind.IsValid() {
		up.MemoryKind = kind
	}
	return s.UpsertMemory(ctx, up)
}
