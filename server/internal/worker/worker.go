package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	DefaultPollInterval             = 500 * time.Millisecond
	DefaultTTLSweepInterval         = 1 * time.Hour
	DefaultAttachmentGCInterval     = 15 * time.Minute
	DefaultApprovalExpireInterval   = 60 * time.Second
	DefaultOverflowGCInterval       = 1 * time.Hour
	DefaultMemorySleepSweepInterval = 5 * time.Minute
	DefaultMemorySleepStaleTimeout  = 10 * time.Minute
	DefaultStaleScheduleRunTimeout  = 10 * time.Minute
)

// Worker executes asynchronous PostgreSQL SKIP LOCKED background jobs:
// memory_extract, topic_compact, topic_preheat, memory_embed, ttl_sweep, attachment_gc, approval_expire, overflow_gc,
// memory_sleep_sweep, memory_sleep_user, and search_tokens_backfill.
type Worker struct {
	store              store.Store
	router             *llm.Router
	memSvc             *memory.Service
	sleepConsolidator  *memory.SleepConsolidator
	usageSvc           *usage.Service
	cache              realtime.StateCache
	extractHealth      *memory.ExtractHealthTracker
	backfillBatchDelay time.Duration
	attachmentGC       func(context.Context, time.Time) error
	approvalExpire     func(context.Context, time.Time) error
	scheduleReclaim    func(context.Context, time.Time) error
	schedulerRun       func(context.Context)
	emailPollerRun     func(context.Context)
	logger             *slog.Logger
	pollInterval       time.Duration
	nowFn              func() time.Time

	poisonMu    sync.Mutex
	poisonState map[string]extractPoisonRecord

	overflowGCMu      sync.RWMutex
	lastOverflowGCAt  *time.Time
	lastOverflowDel   int64
	lastOverflowFreed int64
}

func New(st store.Store, router *llm.Router, memSvc *memory.Service, usageSvc *usage.Service, logger *slog.Logger) *Worker {
	if logger == nil {
		logger = slog.Default()
	}
	return &Worker{
		store:        st,
		router:       router,
		memSvc:       memSvc,
		usageSvc:     usageSvc,
		logger:       logger,
		pollInterval: DefaultPollInterval,
		nowFn:        time.Now,
	}
}

func (w *Worker) SetNowFunc(fn func() time.Time) {
	w.poisonMu.Lock()
	defer w.poisonMu.Unlock()
	w.nowFn = fn
	if w.extractHealth != nil {
		w.extractHealth.SetNowFunc(fn)
	}
}

func (w *Worker) SetAttachmentGC(fn func(context.Context, time.Time) error) {
	w.attachmentGC = fn
}

func (w *Worker) SetApprovalExpire(fn func(context.Context, time.Time) error) {
	w.approvalExpire = fn
}

func (w *Worker) SetScheduleReclaim(fn func(context.Context, time.Time) error) {
	w.scheduleReclaim = fn
}

func (w *Worker) SetScheduler(fn func(context.Context)) {
	w.schedulerRun = fn
}

func (w *Worker) SetEmailPoller(fn func(context.Context)) {
	w.emailPollerRun = fn
}

func (w *Worker) SetSleepConsolidator(sc *memory.SleepConsolidator) {
	w.sleepConsolidator = sc
}

// SetStateCache wires the shared StateCache (Valkey/Redis or MemoryStateCache) for
// extraction health OK-throttling, D5 poison-batch state, and search_tokens_backfill leases.
func (w *Worker) SetStateCache(cache realtime.StateCache) {
	w.poisonMu.Lock()
	defer w.poisonMu.Unlock()
	w.cache = cache
	if w.extractHealth == nil {
		w.extractHealth = memory.NewExtractHealthTracker(w.store, cache)
		if w.nowFn != nil {
			w.extractHealth.SetNowFunc(w.nowFn)
		}
	}
}

// SetExtractHealthTracker injects a shared ExtractHealthTracker (e.g. shared with admin.Service).
func (w *Worker) SetExtractHealthTracker(tracker *memory.ExtractHealthTracker) {
	w.poisonMu.Lock()
	defer w.poisonMu.Unlock()
	w.extractHealth = tracker
}

// ExtractHealthTracker returns the worker's ExtractHealthTracker, lazily creating one if needed.
func (w *Worker) ExtractHealthTracker() *memory.ExtractHealthTracker {
	return w.healthTracker()
}

// SetBackfillBatchDelay overrides the delay between consecutive search_tokens_backfill batches.
func (w *Worker) SetBackfillBatchDelay(d time.Duration) {
	if d > 0 {
		w.backfillBatchDelay = d
	}
}

// OverflowGCStats returns the latest overflow_gc run telemetry for admin status reporting (OPS-4).
func (w *Worker) OverflowGCStats() (lastAt *time.Time, deleted int64, freedBytes int64) {
	w.overflowGCMu.RLock()
	defer w.overflowGCMu.RUnlock()
	if w.lastOverflowGCAt != nil {
		cp := *w.lastOverflowGCAt
		lastAt = &cp
	}
	return lastAt, w.lastOverflowDel, w.lastOverflowFreed
}

func (w *Worker) now() time.Time {
	if w.nowFn != nil {
		return w.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Run polls and executes background jobs until ctx is canceled.
func (w *Worker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	if w.schedulerRun != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.schedulerRun(ctx)
		}()
	}
	if w.emailPollerRun != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.emailPollerRun(ctx)
		}()
	}
	defer wg.Wait()

	pollTicker := time.NewTicker(w.pollInterval)
	defer pollTicker.Stop()

	ttlTicker := time.NewTicker(DefaultTTLSweepInterval)
	defer ttlTicker.Stop()

	attGCTicker := time.NewTicker(DefaultAttachmentGCInterval)
	defer attGCTicker.Stop()

	approvalExpireTicker := time.NewTicker(DefaultApprovalExpireInterval)
	defer approvalExpireTicker.Stop()

	overflowGCTicker := time.NewTicker(DefaultOverflowGCInterval)
	defer overflowGCTicker.Stop()

	memorySleepSweepTicker := time.NewTicker(DefaultMemorySleepSweepInterval)
	defer memorySleepSweepTicker.Stop()

	_, _ = w.store.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindTTLSweep,
		DedupeKey: "ttl_sweep",
		Payload:   json.RawMessage(`{}`),
		RunAfter:  w.now(),
	})
	_, _ = w.store.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindAttachmentGC,
		DedupeKey: "attachment_gc",
		Payload:   json.RawMessage(`{}`),
		RunAfter:  w.now(),
	})
	_, _ = w.store.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindApprovalExpire,
		DedupeKey: "approval_expire",
		Payload:   json.RawMessage(`{}`),
		RunAfter:  w.now(),
	})
	_, _ = w.store.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindOverflowGC,
		DedupeKey: "overflow_gc",
		Payload:   json.RawMessage(`{}`),
		RunAfter:  w.now(),
	})
	_, _ = w.store.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemorySleepSweep,
		DedupeKey: "memory_sleep_sweep",
		Payload:   json.RawMessage(`{}`),
		RunAfter:  w.now(),
	})
	_ = w.EnqueueSearchTokensBackfill(ctx, w.now())

	for {
		select {
		case <-ctx.Done():
			return
		case <-ttlTicker.C:
			_, _ = w.store.EnqueueJob(ctx, store.BGJob{
				Kind:      store.JobKindTTLSweep,
				DedupeKey: "ttl_sweep",
				Payload:   json.RawMessage(`{}`),
				RunAfter:  w.now(),
			})
		case <-attGCTicker.C:
			_, _ = w.store.EnqueueJob(ctx, store.BGJob{
				Kind:      store.JobKindAttachmentGC,
				DedupeKey: "attachment_gc",
				Payload:   json.RawMessage(`{}`),
				RunAfter:  w.now(),
			})
		case <-approvalExpireTicker.C:
			_, _ = w.store.EnqueueJob(ctx, store.BGJob{
				Kind:      store.JobKindApprovalExpire,
				DedupeKey: "approval_expire",
				Payload:   json.RawMessage(`{}`),
				RunAfter:  w.now(),
			})
		case <-overflowGCTicker.C:
			_, _ = w.store.EnqueueJob(ctx, store.BGJob{
				Kind:      store.JobKindOverflowGC,
				DedupeKey: "overflow_gc",
				Payload:   json.RawMessage(`{}`),
				RunAfter:  w.now(),
			})
		case <-memorySleepSweepTicker.C:
			_, _ = w.store.EnqueueJob(ctx, store.BGJob{
				Kind:      store.JobKindMemorySleepSweep,
				DedupeKey: "memory_sleep_sweep",
				Payload:   json.RawMessage(`{}`),
				RunAfter:  w.now(),
			})
		case <-pollTicker.C:
			for {
				if ctx.Err() != nil {
					return
				}
				processed, err := w.ProcessOne(ctx, w.now())
				if err != nil {
					w.logger.Warn("worker job execution failed", "error", sanitizeWorkerError(err))
				}
				if !processed {
					break
				}
			}
		}
	}
}

// ProcessOne claims and executes at most one due job. Returns (true, err) if a job was claimed.
func (w *Worker) ProcessOne(ctx context.Context, now time.Time) (bool, error) {
	if now.IsZero() {
		now = w.now()
	}
	job, err := w.store.ClaimNextJob(ctx, now)
	if err != nil {
		return false, err
	}
	if job == nil {
		return false, nil
	}

	var (
		execErr          error
		backfillMoreWork bool
	)
	switch job.Kind {
	case store.JobKindMemoryExtract:
		execErr = w.handleMemoryExtract(ctx, *job, now)
	case store.JobKindTopicCompact:
		execErr = w.handleTopicCompact(ctx, *job, now)
	case store.JobKindTopicPreheat:
		execErr = w.handleTopicPreheat(ctx, *job, now)
	case store.JobKindContextPrecompact:
		execErr = w.handleContextPrecompact(ctx, *job, now)
	case store.JobKindMemoryEmbed:
		execErr = w.handleMemoryEmbed(ctx, *job)
	case store.JobKindTTLSweep:
		_, execErr = w.store.SweepExpiredMemories(ctx, now)
		if execErr == nil {
			_, _ = w.store.DeleteExpiredOAuthStates(ctx, now)
		}
	case store.JobKindAttachmentGC:
		if w.attachmentGC != nil {
			execErr = w.attachmentGC(ctx, now)
		}
	case store.JobKindApprovalExpire:
		if w.approvalExpire != nil {
			execErr = w.approvalExpire(ctx, now)
		} else {
			_, execErr = w.store.ExpirePendingToolApprovals(ctx, now, 200)
			if execErr == nil {
				_, execErr = w.store.FailStaleExecutingToolApprovals(ctx, now.Add(-5*time.Minute), "执行超时或服务中断，请先核对目标服务状态后再决定是否重试", now, 200)
			}
		}
		if execErr == nil {
			if w.scheduleReclaim != nil {
				execErr = w.scheduleReclaim(ctx, now)
			} else {
				staleBefore := now.Add(-DefaultStaleScheduleRunTimeout)
				_, execErr = w.store.ReclaimStaleRunningScheduleRuns(ctx, staleBefore, "执行超时或服务中断，本次定时任务未能完成", now, 100)
				if execErr == nil {
					_, execErr = w.store.ConvergeOrphanOnceSchedules(ctx, staleBefore, now, 100)
				}
			}
		}
	case store.JobKindOverflowGC:
		start := time.Now()
		var totalDeleted, totalFreed int64
		const batchLimit = 500
		for {
			deleted, freedBytes, gcErr := w.store.DeleteExpiredToolOverflows(ctx, now, batchLimit)
			if gcErr != nil {
				execErr = gcErr
				break
			}
			totalDeleted += deleted
			totalFreed += freedBytes
			if deleted < batchLimit {
				break
			}
		}
		if execErr == nil {
			ranAt := now.UTC()
			w.overflowGCMu.Lock()
			w.lastOverflowGCAt = &ranAt
			w.lastOverflowDel = totalDeleted
			w.lastOverflowFreed = totalFreed
			w.overflowGCMu.Unlock()
			w.logger.Info("tool_overflow_blobs gc completed",
				"deleted", totalDeleted,
				"freed_bytes", totalFreed,
				"duration_ms", time.Since(start).Milliseconds(),
			)

			// V2.7: Prune compacted message_tool_steps older than 90 days in bounded batches.
			cutoff := now.Add(-90 * 24 * time.Hour)
			var totalPrunedSteps int64
			for {
				pruned, pErr := w.store.PruneOldCompactedToolSteps(ctx, cutoff, batchLimit)
				if pErr != nil {
					w.logger.Warn("message_tool_steps gc failed", "error", pErr)
					break
				}
				totalPrunedSteps += pruned
				if pruned < batchLimit {
					break
				}
			}
			if totalPrunedSteps > 0 {
				w.logger.Info("message_tool_steps gc completed",
					"pruned", totalPrunedSteps,
					"cutoff", cutoff.UTC().Format(time.RFC3339),
				)
			}
		}
	case store.JobKindMemorySleepSweep:
		execErr = w.handleMemorySleepSweep(ctx, now)
	case store.JobKindMemorySleepUser:
		execErr = w.handleMemorySleepUser(ctx, *job, now)
	case store.JobKindSearchTokensBackfill:
		backfillMoreWork, execErr = w.handleSearchTokensBackfill(ctx, now)
	default:
		execErr = fmt.Errorf("unknown bg_job kind: %s", job.Kind)
	}

	if execErr != nil {
		sanitizedErr := sanitizeWorkerJobError(job.Kind, execErr)
		var retryAfter *time.Time
		if job.Attempts < job.MaxAttempts {
			backoff := 30 * time.Second * time.Duration(1<<(job.Attempts-1))
			t := now.Add(backoff)
			retryAfter = &t
		}
		_ = w.store.FailJob(ctx, job.ID, sanitizedErr, retryAfter)
		if isProviderBackedJobKind(job.Kind) {
			if errors.Is(execErr, memory.ErrExtractParse) {
				return true, fmt.Errorf("%w: %s", memory.ErrExtractParse, sanitizedErr)
			}
			if errors.Is(execErr, memory.ErrExtractNoModel) {
				return true, fmt.Errorf("%w: %s", memory.ErrExtractNoModel, sanitizedErr)
			}
			return true, errors.New(sanitizedErr)
		}
		return true, execErr
	}
	if err := w.store.CompleteJob(ctx, job.ID); err != nil {
		return true, err
	}
	// Re-enqueue the next search_tokens_backfill batch strictly AFTER CompleteJob marks the
	// current singleton job done so EnqueueJob's dedupe_key check admits the next batch.
	if backfillMoreWork && ctx.Err() == nil {
		_ = w.EnqueueSearchTokensBackfill(ctx, now.Add(w.backfillDelay()))
	}
	return true, nil
}

func (w *Worker) handleMemoryExtract(ctx context.Context, job store.BGJob, now time.Time) error {
	var payload struct {
		UserID string `json:"user_id"`
		BotID  string `json:"bot_id"`
	}
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return fmt.Errorf("decode memory_extract payload: %w", err)
	}
	if payload.UserID == "" || payload.BotID == "" {
		return errors.New("memory_extract payload missing user_id or bot_id")
	}

	bot, err := w.store.GetBotByID(ctx, payload.UserID, payload.BotID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}

	// V2.8: Fetch active regular memories for prompt grounding/evolution context.
	// Do NOT short-circuit handleMemoryExtract when regular hot budgets are paused:
	// independent procedural rules (15-item/600-token short slot) and Top-15 temporary
	// memory complete/cancel cooldown MUST still execute, while each write action enforces
	// its own transactional budget check.
	var (
		existingGlobal []protocol.MemoryDTO
		existingBot    []protocol.MemoryDTO
	)
	if w.memSvc != nil {
		botID := bot.ID
		if gList, gErr := w.memSvc.ListMemories(ctx, payload.UserID, protocol.MemoryScopeGlobal, nil, nil); gErr == nil {
			existingGlobal = gList.Memories
		}
		if bList, bErr := w.memSvc.ListMemories(ctx, payload.UserID, protocol.MemoryScopeBot, &botID, nil); bErr == nil {
			existingBot = bList.Memories
		}
	}

	afterSeq := bot.LastExtractedSeq
	var afterPtr *int64
	if afterSeq > 0 {
		v := afterSeq
		afterPtr = &v
	}
	msgs, _, _, err := w.store.ListMessages(ctx, store.MessageListFilter{
		UserID:          payload.UserID,
		BotID:           payload.BotID,
		AfterSeq:        afterPtr,
		Limit:           24,
		ExcludeStatuses: []protocol.MessageStatus{protocol.MessageStatusSuperseded, protocol.MessageStatusFailed},
		ExcludeRoles:    []protocol.MessageRole{protocol.MessageRoleSystemEvent},
	})
	if err != nil {
		return err
	}
	if len(msgs) == 0 {
		return nil
	}

	msgIDs := make([]string, 0, len(msgs))
	for _, m := range msgs {
		msgIDs = append(msgIDs, m.ID)
	}
	attMap, _ := w.store.ListAttachmentsByMessageIDs(ctx, payload.UserID, msgIDs)
	userTZ := chatctx.DefaultTimeClueTimezone
	if u, uErr := w.store.GetUserByID(ctx, payload.UserID); uErr == nil {
		userTZ = chatctx.ResolveTimezone(u.Timezone)
	}

	// V2.8: Inject Top-15 active temporary/episodic memories (user_id isolated, token-bounded)
	// into the single extraction call for zero-extra-LLM-call complete/cancel cooldown.
	tempMemories, tempMemByID := w.selectActiveTemporaryMemories(ctx, payload.UserID, payload.BotID, now)

	hasUserMsg := false
	var maxSeq int64
	var userTexts []string
	var existingContents []string
	var userPrompt strings.Builder
	if len(existingGlobal) > 0 || len(existingBot) > 0 {
		var regularBuilder strings.Builder
		for _, m := range existingGlobal {
			existingContents = append(existingContents, m.Content)
			if _, inTemp := tempMemByID[m.ID]; inTemp {
				continue
			}
			regularBuilder.WriteString(fmt.Sprintf("[id=%s scope=global] %s\n", m.ID, m.Content))
		}
		for _, m := range existingBot {
			existingContents = append(existingContents, m.Content)
			if _, inTemp := tempMemByID[m.ID]; inTemp {
				continue
			}
			regularBuilder.WriteString(fmt.Sprintf("[id=%s scope=bot] %s\n", m.ID, m.Content))
		}
		if regularBuilder.Len() > 0 {
			userPrompt.WriteString("## Existing Active Memories\n")
			userPrompt.WriteString(regularBuilder.String())
			userPrompt.WriteString("\n")
		}
	}
	if len(tempMemories) > 0 {
		userPrompt.WriteString("## Active Temporary & Episodic Memories (eligible for complete/cancel)\n")
		for _, m := range tempMemories {
			existingContents = append(existingContents, m.Content)
			userPrompt.WriteString(formatTempMemoryPromptLine(m))
		}
		userPrompt.WriteString("\n")
	}
	userPrompt.WriteString("## Conversation Transcript\n")
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleSystemEvent {
			continue
		}
		if m.Seq > maxSeq {
			maxSeq = m.Seq
		}
		if m.Role == protocol.MessageRoleUser {
			hasUserMsg = true
			if pure := strings.TrimSpace(memory.ExtractPureUserText(m.Content)); pure != "" {
				userTexts = append(userTexts, pure)
			} else if trimmed := strings.TrimSpace(m.Content); trimmed != "" {
				userTexts = append(userTexts, trimmed)
			}
		}
		// Security/cost boundary: only pass message text + concise summary_placeholder to memory extractor,
		// never raw image bytes or full extracted document text.
		lineContent := strings.TrimSpace(m.Content)
		if atts := attMap[m.ID]; len(atts) > 0 {
			placeholders := make([]string, 0, len(atts))
			for _, att := range atts {
				if strings.TrimSpace(att.SummaryPlaceholder) != "" {
					placeholders = append(placeholders, att.SummaryPlaceholder)
				}
			}
			if len(placeholders) > 0 {
				if lineContent != "" {
					lineContent += " " + strings.Join(placeholders, " ")
				} else {
					lineContent = strings.Join(placeholders, " ")
				}
			}
		}
		if m.Role == protocol.MessageRoleUser && len(m.TimeClues) > 0 {
			if clueNote := chatctx.FormatTimeCluesForExtraction(m, userTZ); clueNote != "" {
				lineContent = lineContent + " " + clueNote
			}
		}
		userPrompt.WriteString(fmt.Sprintf("[id=%s role=%s] %s\n", m.ID, m.Role, lineContent))
	}
	if !hasUserMsg {
		return nil
	}
	if lang := memory.DetectPrimaryMemoryLanguage(strings.Join(userTexts, "\n")); lang != "" {
		userPrompt.WriteString("\n")
		userPrompt.WriteString(memory.MemoryExtractionLanguageDirective(lang))
		userPrompt.WriteString("\n")
	} else if fallbackLang := memory.DetectMemoriesMajorityLanguage(existingContents); fallbackLang != "" {
		userPrompt.WriteString("\n")
		userPrompt.WriteString(memory.MemoryExtractionLanguageDirective(fallbackLang))
		userPrompt.WriteString("\n")
	}

	health := w.healthTracker()
	model, err := store.ResolveExtractModel(ctx, w.store)
	if err != nil {
		wrapped := fmt.Errorf("%w: %v", memory.ErrExtractNoModel, err)
		_, _ = health.RecordFailure(ctx, wrapped)
		// Watermark protection: never advance last_extracted_seq on model/config error.
		return errors.New(sanitizeWorkerError(wrapped))
	}
	if w.router == nil {
		wrapped := fmt.Errorf("%w: llm router not configured", memory.ErrExtractNoModel)
		_, _ = health.RecordFailure(ctx, wrapped)
		return errors.New(sanitizeWorkerError(wrapped))
	}

	botID := payload.BotID
	jobID := job.ID
	rawText, _, err := w.runLLMAndBill(ctx, payload.UserID, &botID, &jobID, protocol.CallTypeMemoryExtract, model, memoryExtractSystemPromptV28, userPrompt.String())
	if err != nil {
		_, _ = health.RecordFailure(ctx, err)
		// Watermark protection: never advance last_extracted_seq on provider_error (auth/429/network/5xx/timeout).
		// Return strictly sanitized summary so bg_jobs.last_error and logs never leak provider URLs or keys.
		return errors.New(sanitizeWorkerError(err))
	}

	candidates, err := parseExtractionCandidates(rawText)
	if err != nil {
		parseErr := fmt.Errorf("%w: invalid extraction JSON output", memory.ErrExtractParse)
		attempts := w.recordExtractParseAttempt(ctx, payload.BotID, afterSeq)
		if attempts >= extractPoisonThreshold {
			// D5 poison-batch guard: structured dead-letter metadata ONLY (ZERO conversation plaintext!),
			// record sanitized health failure, and safely advance watermark past the poison batch.
			w.logger.Error("memory_extract_poison_batch_skipped",
				"bot_id", payload.BotID,
				"user_id", payload.UserID,
				"from_seq", afterSeq,
				"to_seq", maxSeq,
				"attempt", attempts,
				"error_kind", string(memory.ExtractErrorKindParse),
			)
			_, _ = health.RecordFailure(ctx, memory.ErrExtractParsePoison)
			if maxSeq > bot.LastExtractedSeq {
				if uErr := w.store.UpdateBotExtractCursor(ctx, payload.UserID, payload.BotID, maxSeq); uErr != nil {
					return uErr
				}
			}
			w.clearExtractPoisonState(ctx, payload.BotID)
			return nil
		}
		_, _ = health.RecordFailure(ctx, parseErr)
		// Below D5 threshold: do NOT advance watermark yet so retry can recover.
		return parseErr
	}

	w.clearExtractPoisonState(ctx, payload.BotID)

	for _, cand := range candidates {
		ver := memory.VerifyGrounding(cand, msgs)
		if !ver.Passed {
			w.logger.Info("rejected ungrounded auto-memory candidate",
				"user_id", payload.UserID,
				"bot_id", payload.BotID,
				"reason", ver.Reason,
			)
			continue
		}

		action := strings.ToLower(strings.TrimSpace(cand.Action))
		srcID := cand.SourceMessageID

		// V2.8 zero-extra-LLM-call temporary memory cooldown (complete | cancel).
		if action == string(store.MemoryActionComplete) || action == string(store.MemoryActionCancel) {
			if w.memSvc == nil || cand.TargetMemoryID == nil {
				continue
			}
			tid := strings.TrimSpace(*cand.TargetMemoryID)
			if _, allowed := tempMemByID[tid]; !allowed {
				w.logger.Info("skipped complete/cancel for non-temporary or unknown memory",
					"user_id", payload.UserID,
					"bot_id", payload.BotID,
					"target_memory_id", tid,
				)
				continue
			}
			revAction := store.MemoryActionComplete
			if action == string(store.MemoryActionCancel) {
				revAction = store.MemoryActionCancel
			}
			if _, cErr := w.memSvc.CompleteOrCancelMemory(ctx, memory.CompleteOrCancelInput{
				UserID:           payload.UserID,
				TargetMemoryID:   tid,
				Action:           revAction,
				Actor:            protocol.MemoryActorAsyncWorker,
				SourceMessageID:  &srcID,
				TriggerMessageID: &srcID,
			}); cErr != nil {
				if !isBenignMemoryWriteSkip(cErr) {
					return cErr
				}
				w.logger.Info("skipped auto-memory complete/cancel", "reason", benignSkipReason(cErr))
			}
			continue
		}

		scope := cand.Scope
		if scope != protocol.MemoryScopeGlobal && scope != protocol.MemoryScopeBot {
			scope = protocol.MemoryScopeBot
		}
		var targetBotID *string
		if scope == protocol.MemoryScopeBot {
			b := payload.BotID
			targetBotID = &b
		}
		var expiresAt *time.Time
		if cand.ExpiresAt != nil && strings.TrimSpace(*cand.ExpiresAt) != "" {
			if t, pErr := time.Parse(time.RFC3339, strings.TrimSpace(*cand.ExpiresAt)); pErr == nil {
				utc := t.UTC()
				expiresAt = &utc
			}
		}

		memKind := store.NormalizeMemoryKind(cand.MemoryKind, expiresAt)

		// V2.8 bi-temporal fact evolution for explicit supersede action.
		if action == string(store.MemoryActionSupersede) &&
			cand.TargetMemoryID != nil && strings.TrimSpace(*cand.TargetMemoryID) != "" {
			tid := strings.TrimSpace(*cand.TargetMemoryID)
			if _, sErr := w.memSvc.SupersedeExtractedMemory(ctx, memory.ExtractSupersedeInput{
				UserID:           payload.UserID,
				Scope:            scope,
				BotID:            targetBotID,
				TargetMemoryID:   tid,
				Content:          cand.Content,
				MemoryKind:       memKind,
				Source:           protocol.MemorySourceAuto,
				Actor:            protocol.MemoryActorAsyncWorker,
				SourceMessageID:  &srcID,
				SourceQuote:      cand.SourceQuote,
				TriggerMessageID: &srcID,
				ExpiresAt:        expiresAt,
			}); sErr != nil {
				if !isBenignMemoryWriteSkip(sErr) {
					return sErr
				}
				w.logger.Info("skipped auto-memory supersede", "reason", benignSkipReason(sErr))
			}
			continue
		}

		var targetMemID *string
		if action == "update" && cand.TargetMemoryID != nil && strings.TrimSpace(*cand.TargetMemoryID) != "" {
			tid := strings.TrimSpace(*cand.TargetMemoryID)
			targetMemID = &tid
		}

		_, err := w.memSvc.CreateExtractedMemory(ctx, memory.ExtractCreateInput{
			UpsertInput: memory.UpsertInput{
				UserID:          payload.UserID,
				Scope:           scope,
				BotID:           targetBotID,
				Content:         cand.Content,
				Source:          protocol.MemorySourceAuto,
				Actor:           protocol.MemoryActorAsyncWorker,
				SourceMessageID: &srcID,
				SourceQuote:     cand.SourceQuote,
				ExpiresAt:       expiresAt,
				TargetMemoryID:  targetMemID,
			},
			MemoryKind: memKind,
		})
		if err != nil {
			if !isBenignMemoryWriteSkip(err) {
				return err
			}
			w.logger.Info("skipped auto-memory upsert", "reason", benignSkipReason(err))
			continue
		}
	}

	if maxSeq > bot.LastExtractedSeq {
		if err := w.store.UpdateBotExtractCursor(ctx, payload.UserID, payload.BotID, maxSeq); err != nil {
			return err
		}
	}
	_, _ = health.RecordSuccess(ctx)
	return nil
}

func (w *Worker) handleTopicCompact(ctx context.Context, job store.BGJob, _ time.Time) error {
	var payload struct {
		UserID    string `json:"user_id"`
		BotID     string `json:"bot_id"`
		SegmentID string `json:"segment_id"`
	}
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return fmt.Errorf("decode topic_compact payload: %w", err)
	}
	payload.UserID = strings.TrimSpace(payload.UserID)
	payload.BotID = strings.TrimSpace(payload.BotID)
	payload.SegmentID = strings.TrimSpace(payload.SegmentID)
	if payload.UserID == "" || payload.BotID == "" || payload.SegmentID == "" {
		return errors.New("topic_compact payload missing user_id, bot_id, or segment_id")
	}

	seg, err := w.store.GetTopicSegmentByID(ctx, payload.UserID, payload.SegmentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	if seg.UserID != payload.UserID || seg.BotID != payload.BotID {
		return nil
	}

	msgs, err := w.store.ListMessagesBySeqRange(ctx, payload.UserID, payload.BotID, seg.StartSeq, seg.EndSeq)
	if err != nil {
		return err
	}

	msgIDs := make([]string, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleSystemEvent || m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed {
			continue
		}
		msgIDs = append(msgIDs, m.ID)
	}
	var attMap map[string][]store.Attachment
	if len(msgIDs) > 0 {
		attMap, _ = w.store.ListAttachmentsByMessageIDs(ctx, payload.UserID, msgIDs)
	}

	// P1-1: Verify any pointers embedded in seg.CompactionSummary / seg.PreheatedSummary
	// against tenant-scoped store ownership before reusing or inheriting them.
	sanitizedCompaction, compStats := chatctx.SanitizePrevSummaryWithStore(
		ctx, w.store, payload.UserID, payload.BotID, seg.CompactionSummary, chatctx.MaxCheckpointSummaryPointers,
	)
	if compStats.StrippedHallucinated > 0 {
		w.logger.Warn("summary_pointers_sanitized",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", seg.ID,
			"source", "topic_compact_prev_compaction",
			"kept", compStats.Kept,
			"stripped_hallucinated", compStats.StrippedHallucinated,
		)
	}
	sanitizedPreheated, preStats := chatctx.SanitizePrevSummaryWithStore(
		ctx, w.store, payload.UserID, payload.BotID, seg.PreheatedSummary, chatctx.MaxCompactSummaryPointers,
	)
	if preStats.StrippedHallucinated > 0 {
		w.logger.Warn("summary_pointers_sanitized",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", seg.ID,
			"source", "topic_compact_prev_preheated",
			"kept", preStats.Kept,
			"stripped_hallucinated", preStats.StrippedHallucinated,
		)
	}

	activeTZ := ""
	if user, uErr := w.store.GetUserByID(ctx, payload.UserID); uErr == nil {
		activeTZ = user.Timezone
	}
	var transcript strings.Builder
	var pureCorpus strings.Builder
	var latestTodos []protocol.TodoItemDTO
	var maxRegularSeq int64
	allowedMsgIDs, allowedAttIDs := chatctx.ExtractValidatedPointerIDs(sanitizedCompaction)
	loc, _ := chatctx.LoadLocationOrDefault(activeTZ)
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleSystemEvent || m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed {
			continue
		}
		if isRegularInteractiveMessage(m) {
			if m.Seq > maxRegularSeq {
				maxRegularSeq = m.Seq
			}
			if len(m.TodoItems) > 0 {
				latestTodos = m.TodoItems
			}
		}
		if chatctx.IsEmptyCarrierMessage(m) {
			continue
		}
		if m.ID != "" {
			allowedMsgIDs[m.ID] = struct{}{}
		}
		pureContent := strings.TrimSpace(chatctx.StripAllSummaryPointers(memory.ExtractPureUserText(m.Content)))
		lineContent := pureContent
		if pureContent != "" {
			pureCorpus.WriteString(pureContent)
			pureCorpus.WriteByte('\n')
		}
		if atts := attMap[m.ID]; len(atts) > 0 {
			placeholders := make([]string, 0, len(atts))
			for _, att := range atts {
				if att.ID != "" {
					allowedAttIDs[att.ID] = struct{}{}
				}
				attPtr := chatctx.FormatAttachmentPointer(att.ID, att.Filename)
				ph := strings.TrimSpace(chatctx.StripAllSummaryPointers(att.SummaryPlaceholder))
				if ph != "" {
					pureCorpus.WriteString(ph)
					pureCorpus.WriteByte('\n')
				}
				switch {
				case attPtr != "" && ph != "":
					placeholders = append(placeholders, attPtr+" "+ph)
				case attPtr != "":
					placeholders = append(placeholders, attPtr)
				case ph != "":
					placeholders = append(placeholders, ph)
				}
			}
			if len(placeholders) > 0 {
				if lineContent != "" {
					lineContent += " " + strings.Join(placeholders, " ")
				} else {
					lineContent = strings.Join(placeholders, " ")
				}
			}
		}
		if lineContent == "" {
			continue
		}
		msgPtr := chatctx.FormatMessagePointer(m.ID, m.CreatedAt, loc)
		if msgPtr != "" {
			transcript.WriteString(fmt.Sprintf("%s %s: %s\n", msgPtr, m.Role, lineContent))
		} else {
			transcript.WriteString(fmt.Sprintf("%s: %s\n", m.Role, lineContent))
		}
	}

	botID := payload.BotID
	jobID := job.ID
	policy := w.loadIdleTopicRoutingPolicy(ctx)
	identifiers := ExtractIdentifiers(pureCorpus.String())

	// V2.9 zero-cost preheat reuse: when preheated_summary already covers through all regular
	// interactive messages in the segment (ignoring trailing unattended scheduled broadcasts),
	// directly reuse it as seg.Summary, enrich key_entities purely in Go, skip LLM summarization,
	// and only backfill embedding + search_tsv via UpdateTopicSegment.
	effectiveEndSeq := seg.EndSeq
	if maxRegularSeq > 0 {
		effectiveEndSeq = maxRegularSeq
	}
	if pre := strings.TrimSpace(sanitizedPreheated); pre != "" && seg.EndSeq > 0 && seg.PreheatedThroughSeq >= effectiveEndSeq {
		seg.PreheatedSummary = pre
		seg.Summary = pre
		seg.KeyEntities = mergeCompactEntities(seg.KeyEntities, ExtractIdentifiers(pre+"\n"+pureCorpus.String()))
		seg.Status = store.TopicSegmentClosed
		if w.router != nil && seg.Summary != "" {
			if vecs, embErr := w.router.EmbedAndBill(ctx, payload.UserID, &botID, &jobID, []string{seg.Summary}); embErr == nil && len(vecs) > 0 {
				seg.Embedding = vecs[0]
			}
		}
		_, err = w.store.UpdateTopicSegment(ctx, seg)
		return err
	}

	persistFallback := func(reason string, cause error) error {
		if cause != nil {
			w.logger.Warn("topic_compact using deterministic fallback summary",
				"user_id", payload.UserID,
				"bot_id", payload.BotID,
				"segment_id", seg.ID,
				"reason", reason,
				"error", sanitizeWorkerError(cause),
			)
		} else {
			w.logger.Info("topic_compact using deterministic fallback summary",
				"user_id", payload.UserID,
				"bot_id", payload.BotID,
				"segment_id", seg.ID,
				"reason", reason,
			)
		}
		if strings.TrimSpace(seg.Summary) != "" {
			return nil
		}
		safeSeg := seg
		safeSeg.CompactionSummary = sanitizedCompaction
		safeSeg.PreheatedSummary = sanitizedPreheated
		fallback := buildDeterministicCompactSummary(safeSeg, msgs, attMap, activeTZ, latestTodos, identifiers, policy.CarryoverMaxTokens)
		if fallback == "" {
			return nil
		}
		seg.Summary = fallback
		seg.KeyEntities = mergeCompactEntities(seg.KeyEntities, ExtractIdentifiers(fallback+"\n"+pureCorpus.String()))
		seg.Status = store.TopicSegmentClosed
		if w.router != nil && seg.Summary != "" {
			if vecs, embErr := w.router.EmbedAndBill(ctx, payload.UserID, &botID, &jobID, []string{seg.Summary}); embErr == nil && len(vecs) > 0 {
				seg.Embedding = vecs[0]
			}
		}
		_, uErr := w.store.UpdateTopicSegment(ctx, seg)
		return uErr
	}

	if len(msgs) == 0 || strings.TrimSpace(transcript.String()) == "" {
		if strings.TrimSpace(seg.Summary) == "" && (strings.TrimSpace(seg.PreheatedSummary) != "" || strings.TrimSpace(seg.CompactionSummary) != "") {
			return persistFallback("empty_transcript", nil)
		}
		return nil
	}

	// V2.12: context_compact_model_id -> extract_model_id -> deterministic Go fallback (NEVER main model).
	model, ok := store.ResolveBackgroundSummaryModel(ctx, w.store)
	if !ok {
		return persistFallback("no_auxiliary_model", nil)
	}
	if w.router == nil {
		return persistFallback("no_router", nil)
	}

	userPrompt := transcript.String()
	if todoBlock := FormatActiveTodosBlock(latestTodos); todoBlock != "" {
		userPrompt = userPrompt + "\n" + todoBlock
	}
	if idBlock := FormatIdentifiersBlock(identifiers); idBlock != "" {
		userPrompt = userPrompt + "\n" + idBlock
	}

	sysPrompt := chatctx.AdaptiveTopicBriefSystemPrompt + "\n\nReturn strict JSON: {\"summary\":\"...\",\"key_entities\":[\"entity1\",\"entity2\"]}."

	rawText, _, err := w.runLLMAndBill(ctx, payload.UserID, &botID, &jobID, protocol.CallTypeContextCompact, model, sysPrompt, userPrompt)
	if err != nil {
		return persistFallback("llm_error", err)
	}

	cleanedRaw := chatctx.StripReasoningScratchpad(rawText)
	summary, entities := parseTopicCompactResponse(cleanedRaw)
	if summary == "" {
		summary = strings.TrimSpace(cleanedRaw)
	}
	if summary == "" {
		return persistFallback("empty_output", nil)
	}
	summary, ptrStats := chatctx.ValidateAndSanitizeSummaryPointers(summary, allowedMsgIDs, allowedAttIDs, chatctx.MaxCompactSummaryPointers)
	if ptrStats.StrippedHallucinated > 0 {
		w.logger.Warn("summary_pointers_sanitized",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", seg.ID,
			"source", "topic_compact",
			"kept", ptrStats.Kept,
			"stripped_hallucinated", ptrStats.StrippedHallucinated,
		)
	}
	summary = fitSummaryWithinTokenBudget(summary, latestTodos, identifiers, policy.CarryoverMaxTokens)
	entities = mergeCompactEntities(entities, identifiers)

	seg.Summary = summary
	seg.KeyEntities = entities
	seg.Status = store.TopicSegmentClosed

	if w.router != nil && summary != "" {
		if vecs, err := w.router.EmbedAndBill(ctx, payload.UserID, &botID, &jobID, []string{summary}); err == nil && len(vecs) > 0 {
			seg.Embedding = vecs[0]
		}
	}

	_, err = w.store.UpdateTopicSegment(ctx, seg)
	return err
}

func (w *Worker) handleMemoryEmbed(ctx context.Context, job store.BGJob) error {
	var payload struct {
		UserID   string `json:"user_id"`
		MemoryID string `json:"memory_id"`
	}
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return fmt.Errorf("decode memory_embed payload: %w", err)
	}
	mem, err := w.store.GetMemoryByID(ctx, payload.UserID, payload.MemoryID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	if w.router == nil {
		return errors.New("llm router not configured")
	}
	jobID := job.ID
	vecs, err := w.router.EmbedAndBill(ctx, payload.UserID, mem.BotID, &jobID, []string{mem.Content})
	if err != nil {
		return err
	}
	if len(vecs) > 0 {
		mem.Embedding = vecs[0]
		_, err = w.store.UpdateMemoryForce(ctx, mem)
		return err
	}
	return nil
}

func (w *Worker) runLLMAndBill(
	ctx context.Context,
	userID string,
	botID *string,
	jobID *string,
	callType protocol.UsageCallType,
	model store.Model,
	systemPrompt string,
	userPrompt string,
) (string, llm.TokenUsage, error) {
	stream, err := w.router.Stream(ctx, llm.StreamRequest{
		Model:           model,
		SystemPrefix:    systemPrompt,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: userPrompt}},
		MaxTokens:       1024,
		DisableThinking: true,
	})
	if err != nil {
		return "", llm.TokenUsage{}, err
	}
	var sb strings.Builder
	var u llm.TokenUsage
	for chunk := range stream {
		if chunk.Err != nil {
			return "", u, chunk.Err
		}
		sb.WriteString(chunk.Delta)
		if chunk.Usage != nil {
			u = *chunk.Usage
		}
	}
	if w.usageSvc != nil && !u.IsZero() {
		modID := model.ID
		_, _ = w.usageSvc.RecordUsage(context.Background(), usage.RecordInput{
			UserID:           userID,
			BotID:            botID,
			JobID:            jobID,
			CallType:         callType,
			ModelID:          &modID,
			Provider:         string(model.Provider),
			ModelName:        model.DisplayName,
			InputTokens:      u.InputTokens,
			CacheWriteTokens: u.CacheWriteTokens,
			CacheReadTokens:  u.CacheReadTokens,
			OutputTokens:     u.OutputTokens,
			PriceSnapshot: &usage.PriceSnapshot{
				InputMicros:      model.PriceInputMicros,
				CacheWriteMicros: model.PriceCacheWriteMicros,
				CacheReadMicros:  model.PriceCacheReadMicros,
				OutputMicros:     model.PriceOutputMicros,
			},
		})
	}
	return strings.TrimSpace(sb.String()), u, nil
}

func stripCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	return strings.TrimSpace(s)
}

func isBenignMemoryWriteSkip(err error) bool {
	if err == nil {
		return true
	}
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) || errors.Is(err, memory.ErrAutoExtractPaused) {
		return true
	}
	var apiErr *httpx.AppError
	if errors.As(err, &apiErr) && apiErr.HTTPStatus >= 400 && apiErr.HTTPStatus < 500 {
		return true
	}
	return false
}

func benignSkipReason(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, store.ErrNotFound) {
		return "not_found"
	}
	if errors.Is(err, store.ErrConflict) {
		return "conflict"
	}
	if errors.Is(err, memory.ErrAutoExtractPaused) {
		return "auto_extract_paused"
	}
	var apiErr *httpx.AppError
	if errors.As(err, &apiErr) {
		return string(apiErr.Code)
	}
	return "skipped"
}

func isProviderBackedJobKind(kind store.BGJobKind) bool {
	switch kind {
	case store.JobKindMemoryExtract,
		store.JobKindTopicCompact,
		store.JobKindTopicPreheat,
		store.JobKindContextPrecompact,
		store.JobKindMemoryEmbed,
		store.JobKindMemorySleepSweep,
		store.JobKindMemorySleepUser:
		return true
	default:
		return false
	}
}

func sanitizeWorkerError(err error) string {
	if err == nil {
		return ""
	}
	kind, cat, summary := memory.ClassifyExtractError(err)
	return fmt.Sprintf("%s (%s): %s", kind, cat, summary)
}

func sanitizeWorkerJobError(kind store.BGJobKind, err error) string {
	if err == nil {
		return ""
	}
	if isProviderBackedJobKind(kind) {
		return sanitizeWorkerError(err)
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "key=") || strings.Contains(lower, "token=") || strings.Contains(lower, "bearer ") || strings.Contains(lower, "http://") || strings.Contains(lower, "https://") {
		return sanitizeWorkerError(err)
	}
	return err.Error()
}

func parseExtractionCandidates(raw string) ([]memory.ExtractionCandidate, error) {
	cleaned := stripCodeFence(raw)
	if cleaned == "" {
		return nil, fmt.Errorf("%w: empty extraction output", memory.ErrExtractParse)
	}
	var list []memory.ExtractionCandidate
	if err := json.Unmarshal([]byte(cleaned), &list); err == nil {
		return list, nil
	}
	var wrapper struct {
		Candidates []memory.ExtractionCandidate `json:"candidates"`
		Memories   []memory.ExtractionCandidate `json:"memories"`
	}
	if err := json.Unmarshal([]byte(cleaned), &wrapper); err == nil {
		if len(wrapper.Candidates) > 0 {
			return wrapper.Candidates, nil
		}
		return wrapper.Memories, nil
	}
	return nil, fmt.Errorf("%w: invalid extraction JSON", memory.ErrExtractParse)
}

func parseTopicCompactResponse(raw string) (string, []string) {
	cleaned := stripCodeFence(raw)
	var parsed struct {
		Summary     string   `json:"summary"`
		KeyEntities []string `json:"key_entities"`
	}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err == nil && strings.TrimSpace(parsed.Summary) != "" {
		return strings.TrimSpace(parsed.Summary), parsed.KeyEntities
	}
	return strings.TrimSpace(cleaned), nil
}

func (w *Worker) handleMemorySleepSweep(ctx context.Context, now time.Time) error {
	pol := memory.LoadSleepPolicy(ctx, w.store)
	if !pol.Enabled {
		return nil
	}
	if now.IsZero() {
		now = w.now()
	}

	// Step 1: Heal any stale/interrupted running sleep runs (heartbeat older than 10m).
	staleBefore := now.Add(-DefaultMemorySleepStaleTimeout)
	if healed, err := w.store.HealInterruptedSleepRuns(ctx, staleBefore, now); err != nil {
		w.logger.Warn("heal interrupted memory sleep runs failed", "error", err)
	} else if healed > 0 {
		w.logger.Info("healed interrupted memory sleep runs", "count", healed)
	}

	// Step 2: Fairly select up to max_users_per_tick active users past their local daily_time.
	dueUsers, err := w.store.ListMemorySleepDueUsers(ctx, now, pol.DailyTime, pol.ConsecutiveFailBackoff, pol.MaxUsersPerTick)
	if err != nil {
		return err
	}
	for _, u := range dueUsers {
		tz := chatctx.ResolveTimezone(u.Timezone)
		loc, lErr := time.LoadLocation(tz)
		if lErr != nil {
			loc = time.FixedZone("CST", 8*3600)
		}
		runDate := now.In(loc).Format("2006-01-02")
		payload, _ := json.Marshal(map[string]string{"user_id": u.ID})
		_, _ = w.store.EnqueueJob(ctx, store.BGJob{
			Kind:      store.JobKindMemorySleepUser,
			DedupeKey: fmt.Sprintf("sleep:%s:%s", u.ID, runDate),
			Payload:   payload,
			RunAfter:  now,
		})
	}
	return nil
}

func (w *Worker) handleMemorySleepUser(ctx context.Context, job store.BGJob, now time.Time) error {
	if w.sleepConsolidator == nil {
		return nil
	}
	var payload struct {
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return fmt.Errorf("decode memory_sleep_user payload: %w", err)
	}
	if strings.TrimSpace(payload.UserID) == "" {
		return errors.New("memory_sleep_user payload missing user_id")
	}
	_, err := w.sleepConsolidator.RunForUser(ctx, strings.TrimSpace(payload.UserID), store.MemorySleepTriggerScheduled, now)
	return err
}
