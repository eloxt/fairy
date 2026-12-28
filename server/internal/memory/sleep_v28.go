package memory

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/searchtok"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

var (
	reTemporalISODate    = regexp.MustCompile(`\b\d{4}[-/.]\d{1,2}(?:[-/.]\d{1,2})?\b`)
	reTemporalCNDate     = regexp.MustCompile(`(?:\d{4}\s*年(?:\s*\d{1,2}\s*月)?|\d{1,2}\s*月\s*\d{1,2}\s*[日号]|(?:周|星期)[一二三四五六日天])`)
	reTemporalENMonthDay = regexp.MustCompile(`(?i)\b(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|jun(?:e)?|jul(?:y)?|aug(?:ust)?|sep(?:t(?:ember)?)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)\s+\d{1,2}(?:st|nd|rd|th)?\b`)
	reTemporalClock      = regexp.MustCompile(`(?:\b\d{1,2}:\d{2}\b|(?:上午|下午|晚上|凌晨|中午)\s*\d{1,2}\s*[点时])`)
	reTemporalRelative   = regexp.MustCompile(`(?:今天|明天|后天|昨天|前天|本周|下周|上周|本月|下月|上月|今年|明年|去年|今日|明日|昨日|\b(?i:today|tomorrow|yesterday|next\s+week|last\s+week|this\s+week|next\s+month|last\s+month|this\s+month)\b)`)
	reEvolutionCue       = regexp.MustCompile(`(?:搬到|搬家|搬去|换工作|离职|入职|转行|改用|改为|换成|变更|不再|以前|曾经|原来|目前住在|现在住在|现居|\b(?i:moved\s+to|relocated\s+to|switched\s+to|changed\s+to|no\s+longer|used\s+to|previously|now\s+lives\s+in|now\s+works\s+at)\b)`)
)

// RequiresTemporalMediation returns true when a high-similarity Layer 2 group must NOT be
// blindly auto-merged because it contains episodic/expiring memories, explicit dates/times/
// relative temporal anchors, or temporal state-evolution cues that require Layer 3 LLM mediation.
func RequiresTemporalMediation(group []store.Memory) bool {
	for _, m := range group {
		if m.MemoryKind == store.MemoryKindEpisodic || m.ExpiresAt != nil {
			return true
		}
		if containsTemporalExpression(m.Content) || containsEvolutionCue(m.Content) {
			return true
		}
	}
	return false
}

func containsTemporalExpression(content string) bool {
	s := strings.TrimSpace(content)
	if s == "" {
		return false
	}
	return reTemporalISODate.MatchString(s) ||
		reTemporalCNDate.MatchString(s) ||
		reTemporalENMonthDay.MatchString(s) ||
		reTemporalClock.MatchString(s) ||
		reTemporalRelative.MatchString(s)
}

func containsEvolutionCue(content string) bool {
	s := strings.TrimSpace(content)
	if s == "" {
		return false
	}
	return reEvolutionCue.MatchString(s)
}

func hasAnyEmbedding(sources []store.Memory) bool {
	for _, src := range sources {
		if len(src.Embedding) > 0 {
			return true
		}
	}
	return false
}

func resolveMergedMemoryKind(sources []store.Memory, expiresAt *time.Time) store.MemoryKind {
	if len(sources) > 0 {
		allProcedural := true
		var common store.MemoryKind
		allSame := true
		for i, src := range sources {
			k := store.NormalizeMemoryKind(src.MemoryKind, src.ExpiresAt)
			if k != store.MemoryKindProcedural {
				allProcedural = false
			}
			if i == 0 {
				common = k
			} else if k != common {
				allSame = false
			}
		}
		if allProcedural {
			return store.MemoryKindProcedural
		}
		if expiresAt != nil {
			return store.MemoryKindEpisodic
		}
		if allSame && common.IsValid() {
			return common
		}
	}
	return store.NormalizeMemoryKind("", expiresAt)
}

// applyLLMSupersedeTx executes a Layer 3 bi-temporal fact evolution using WS-1's atomic
// SupersedeMemoryTx (Write-Before-Archive: creates the evolved version first, transitions the
// older version to status='superseded', valid_until=now, superseded_by=newID, tier='cold',
// and records paired batch_id revisions for atomic undo).
func (c *SleepConsolidator) applyLLMSupersedeTx(
	ctx context.Context,
	run *store.MemorySleepRun,
	bucket sleepScopeBucket,
	sources []store.Memory,
	content string,
	vec []float32,
	expiresAt *time.Time,
) (int64, bool, error) {
	var (
		lastSeq int64
		applied bool
	)
	batchID := uuid.NewString()
	runID := run.ID
	effectiveAt := c.now(time.Time{})

	err := c.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		if err := tx.AcquireMemoryScopeLock(txCtx, run.UserID, bucket.botID); err != nil {
			return err
		}

		freshSources := make([]store.Memory, 0, len(sources))
		for _, snap := range sources {
			cur, gErr := tx.GetMemoryByID(txCtx, run.UserID, snap.ID)
			if gErr != nil {
				return nil
			}
			if cur.Version != snap.Version ||
				cur.Status != protocol.MemoryStatusActive ||
				cur.ValidUntil != nil ||
				cur.Tier != protocol.MemoryTierHot ||
				cur.IsPinned ||
				!sameBotScope(cur.BotID, bucket.botID) {
				return nil
			}
			freshSources = append(freshSources, cur)
		}
		if len(freshSources) == 0 {
			return nil
		}

		// Pick the earliest fact as the primary version-chain anchor so the bi-temporal chain
		// flows chronologically from old -> new.
		sort.Slice(freshSources, func(i, j int) bool {
			ti := freshSources[i].ValidFrom
			if ti.IsZero() {
				ti = freshSources[i].CreatedAt
			}
			tj := freshSources[j].ValidFrom
			if tj.IsZero() {
				tj = freshSources[j].CreatedAt
			}
			if !ti.Equal(tj) {
				return ti.Before(tj)
			}
			return freshSources[i].ID < freshSources[j].ID
		})
		primaryOld := freshSources[0]
		extraSources := freshSources[1:]

		targetKind := resolveMergedMemoryKind(freshSources, expiresAt)
		supRes, sErr := tx.SupersedeMemoryTx(txCtx, store.SupersedeMemoryInput{
			UserID:          run.UserID,
			TargetMemoryID:  primaryOld.ID,
			ExpectedVersion: primaryOld.Version,
			EffectiveAt:     effectiveAt,
			NewMemory: store.Memory{
				UserID:        run.UserID,
				BotID:         bucket.botID,
				Tier:          protocol.MemoryTierHot,
				Status:        protocol.MemoryStatusActive,
				Content:       content,
				Source:        protocol.MemorySourceAuto,
				ExpiresAt:     expiresAt,
				Version:       1,
				ContentHash:   computeContentHash(content),
				TokenEstimate: store.EstimateTokens(content),
				Embedding:     vec,
				SleepRunID:    &runID,
				MemoryKind:    targetKind,
				SearchTokens:  searchtok.TokenizeDocument(content, searchtok.MemoryDocMaxRunes),
			},
		})
		if sErr != nil {
			return sErr
		}

		oldBeforeRaw, _ := json.Marshal(supRes.OldBefore)
		oldAfterRaw, _ := json.Marshal(supRes.OldAfter)
		if _, rErr := tx.CreateMemoryRevision(txCtx, store.MemoryRevision{
			MemoryID:       &supRes.OldAfter.ID,
			UserID:         run.UserID,
			BotID:          bucket.botID,
			Action:         store.MemoryActionSupersede,
			BeforeSnapshot: oldBeforeRaw,
			AfterSnapshot:  oldAfterRaw,
			Actor:          store.MemoryActorSleepConsolidator,
			BatchID:        &batchID,
		}); rErr != nil {
			return rErr
		}

		newAfterRaw, _ := json.Marshal(supRes.NewMemory)
		if _, rErr := tx.CreateMemoryRevision(txCtx, store.MemoryRevision{
			MemoryID:      &supRes.NewMemory.ID,
			UserID:        run.UserID,
			BotID:         bucket.botID,
			Action:        store.MemoryActionSupersede,
			AfterSnapshot: newAfterRaw,
			Actor:         store.MemoryActorSleepConsolidator,
			BatchID:       &batchID,
		}); rErr != nil {
			return rErr
		}

		delOldPayload, _ := json.Marshal(map[string]any{"id": supRes.OldAfter.ID, "superseded": true})
		if _, aErr := tx.AppendSyncEvent(txCtx, store.SyncEvent{
			UserID:     run.UserID,
			EntityType: protocol.SyncEntityMemory,
			EntityID:   supRes.OldAfter.ID,
			Op:         protocol.SyncOpDelete,
			Payload:    delOldPayload,
		}); aErr != nil {
			return aErr
		}

		newPayload, _ := json.Marshal(supRes.NewMemory.ToDTOV25())
		seq, aErr := tx.AppendSyncEvent(txCtx, store.SyncEvent{
			UserID:     run.UserID,
			EntityType: protocol.SyncEntityMemory,
			EntityID:   supRes.NewMemory.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    newPayload,
		})
		if aErr != nil {
			return aErr
		}
		lastSeq = seq

		for _, extra := range extraSources {
			beforeRaw, _ := json.Marshal(extra)
			updated := extra
			updated.Tier = protocol.MemoryTierCold
			updated.ArchivedReason = store.MemoryArchivedReasonLLMSynthesis
			mergedID := supRes.NewMemory.ID
			updated.MergedIntoID = &mergedID
			updated.SleepRunID = &runID

			saved, uErr := tx.UpdateMemoryOptimistic(txCtx, updated, extra.Version)
			if uErr != nil {
				return uErr
			}
			afterRaw, _ := json.Marshal(saved)
			if _, rErr := tx.CreateMemoryRevision(txCtx, store.MemoryRevision{
				MemoryID:       &saved.ID,
				UserID:         run.UserID,
				BotID:          bucket.botID,
				Action:         store.MemoryActionSupersede,
				BeforeSnapshot: beforeRaw,
				AfterSnapshot:  afterRaw,
				Actor:          store.MemoryActorSleepConsolidator,
				BatchID:        &batchID,
			}); rErr != nil {
				return rErr
			}
			srcPayload, _ := json.Marshal(saved.ToDTOV25())
			srcSeq, sErr := tx.AppendSyncEvent(txCtx, store.SyncEvent{
				UserID:     run.UserID,
				EntityType: protocol.SyncEntityMemory,
				EntityID:   saved.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    srcPayload,
			})
			if sErr != nil {
				return sErr
			}
			lastSeq = srcSeq
		}

		applied = true
		return nil
	})
	return lastSeq, applied, err
}
