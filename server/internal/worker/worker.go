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
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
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
// memory_extract, topic_compact, memory_embed, ttl_sweep, attachment_gc, approval_expire, overflow_gc,
// memory_sleep_sweep, and memory_sleep_user.
type Worker struct {
	store             store.Store
	router            *llm.Router
	memSvc            *memory.Service
	sleepConsolidator *memory.SleepConsolidator
	usageSvc          *usage.Service
	attachmentGC      func(context.Context, time.Time) error
	approvalExpire    func(context.Context, time.Time) error
	scheduleReclaim   func(context.Context, time.Time) error
	schedulerRun      func(context.Context)
	logger            *slog.Logger
	pollInterval      time.Duration
	nowFn             func() time.Time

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
	w.nowFn = fn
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

func (w *Worker) SetSleepConsolidator(sc *memory.SleepConsolidator) {
	w.sleepConsolidator = sc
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
					w.logger.Warn("worker job execution failed", "error", err)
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

	var execErr error
	switch job.Kind {
	case store.JobKindMemoryExtract:
		execErr = w.handleMemoryExtract(ctx, *job, now)
	case store.JobKindTopicCompact:
		execErr = w.handleTopicCompact(ctx, *job, now)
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
	default:
		execErr = fmt.Errorf("unknown bg_job kind: %s", job.Kind)
	}

	if execErr != nil {
		var retryAfter *time.Time
		if job.Attempts < job.MaxAttempts {
			backoff := 30 * time.Second * time.Duration(1<<(job.Attempts-1))
			t := now.Add(backoff)
			retryAfter = &t
		}
		_ = w.store.FailJob(ctx, job.ID, execErr.Error(), retryAfter)
		return true, execErr
	}
	if err := w.store.CompleteJob(ctx, job.ID); err != nil {
		return true, err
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

	// PRD v1.5 / V4.4: background auto memory extraction is always enabled for all bots;
	// check global & bot hot budgets independently and skip LLM completely if both are paused (+20% soft buffer guard).
	var (
		globalPaused   bool
		botPaused      bool
		existingGlobal []protocol.MemoryDTO
		existingBot    []protocol.MemoryDTO
	)
	if w.memSvc != nil {
		botID := bot.ID
		gList, gErr := w.memSvc.ListMemories(ctx, payload.UserID, protocol.MemoryScopeGlobal, nil, nil)
		bList, bErr := w.memSvc.ListMemories(ctx, payload.UserID, protocol.MemoryScopeBot, &botID, nil)
		if gErr == nil {
			globalPaused = gList.Budget.AutoExtractPaused
			existingGlobal = gList.Memories
		}
		if bErr == nil {
			botPaused = bList.Budget.AutoExtractPaused
			existingBot = bList.Memories
		}
		if globalPaused && botPaused {
			return nil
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

	hasUserMsg := false
	var maxSeq int64
	var userPrompt strings.Builder
	if len(existingGlobal) > 0 || len(existingBot) > 0 {
		userPrompt.WriteString("## Existing Active Memories\n")
		for _, m := range existingGlobal {
			userPrompt.WriteString(fmt.Sprintf("[id=%s scope=global] %s\n", m.ID, m.Content))
		}
		for _, m := range existingBot {
			userPrompt.WriteString(fmt.Sprintf("[id=%s scope=bot] %s\n", m.ID, m.Content))
		}
		userPrompt.WriteString("\n")
	}
	userPrompt.WriteString("## Conversation Transcript\n")
	for _, m := range msgs {
		if m.Seq > maxSeq {
			maxSeq = m.Seq
		}
		if m.Role == protocol.MessageRoleUser {
			hasUserMsg = true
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

	model, err := w.resolveTaskModel(ctx, "extract_model_id", "memory_extract_model")
	if err != nil {
		return err
	}
	if w.router == nil {
		return errors.New("llm router not configured")
	}

	sysPrompt := `You are Fairy's strict background memory extractor.
Extract ONLY durable, factual user preferences or personal profile statements explicitly stated by the user.
Return a strict JSON array of objects:
[{"scope":"global|bot","action":"create|update","target_memory_id":"optional existing memory id when updating","content":"...","source_message_id":"...","source_quote":"exact quote from user message","expires_at":"optional RFC3339"}]
Rules:
- source_message_id MUST refer to a message with role=user.
- source_quote MUST be a verbatim substring from that user message.
- If a new statement updates or contradicts an existing active memory listed above, set action="update" and target_memory_id to that memory's id.
- When a user message includes frozen time_clues (e.g. [sent_date=..., time_clues: “下周五”=2026-12-18]), ALWAYS write absolute YYYY-MM-DD dates in content instead of relative words, and for temporary dated plans/trips set expires_at to the end of that absolute end date (RFC3339).
- Never invent numbers, dates, URLs, emails, or file paths not present in the user message or its frozen time_clues.
- If there are no durable facts to extract, return [].`

	botID := payload.BotID
	jobID := job.ID
	rawText, _, err := w.runLLMAndBill(ctx, payload.UserID, &botID, &jobID, protocol.CallTypeMemoryExtract, model, sysPrompt, userPrompt.String())
	if err != nil {
		return err
	}

	candidates, err := parseExtractionCandidates(rawText)
	if err != nil {
		return fmt.Errorf("parse memory extraction JSON: %w", err)
	}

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

		scope := cand.Scope
		if scope != protocol.MemoryScopeGlobal && scope != protocol.MemoryScopeBot {
			scope = protocol.MemoryScopeBot
		}
		if (scope == protocol.MemoryScopeGlobal && globalPaused) || (scope == protocol.MemoryScopeBot && botPaused) {
			continue
		}
		var targetBotID *string
		if scope == protocol.MemoryScopeBot {
			b := payload.BotID
			targetBotID = &b
		}
		var expiresAt *time.Time
		if cand.ExpiresAt != nil && strings.TrimSpace(*cand.ExpiresAt) != "" {
			if t, err := time.Parse(time.RFC3339, strings.TrimSpace(*cand.ExpiresAt)); err == nil {
				utc := t.UTC()
				expiresAt = &utc
			}
		}
		var targetMemID *string
		if strings.EqualFold(strings.TrimSpace(cand.Action), "update") && cand.TargetMemoryID != nil && strings.TrimSpace(*cand.TargetMemoryID) != "" {
			tid := strings.TrimSpace(*cand.TargetMemoryID)
			targetMemID = &tid
		}
		srcID := cand.SourceMessageID

		_, err := w.memSvc.UpsertMemory(ctx, memory.UpsertInput{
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
		})
		if err != nil {
			w.logger.Info("skipped auto-memory upsert", "reason", err.Error())
			continue
		}
	}

	if maxSeq > bot.LastExtractedSeq {
		_ = w.store.UpdateBotExtractCursor(ctx, payload.UserID, payload.BotID, maxSeq)
	}
	_ = now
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
	seg, err := w.store.GetTopicSegmentByID(ctx, payload.UserID, payload.SegmentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}

	msgs, err := w.store.ListMessagesBySeqRange(ctx, payload.UserID, payload.BotID, seg.StartSeq, seg.EndSeq)
	if err != nil {
		return err
	}
	if len(msgs) == 0 {
		return nil
	}

	msgIDs := make([]string, 0, len(msgs))
	for _, m := range msgs {
		if m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed {
			continue
		}
		msgIDs = append(msgIDs, m.ID)
	}
	attMap, _ := w.store.ListAttachmentsByMessageIDs(ctx, payload.UserID, msgIDs)

	var transcript strings.Builder
	var latestTodos []protocol.TodoItemDTO
	for _, m := range msgs {
		if m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed {
			continue
		}
		if len(m.TodoItems) > 0 {
			latestTodos = m.TodoItems
		}
		lineContent := strings.TrimSpace(m.Content)
		if atts := attMap[m.ID]; len(atts) > 0 {
			placeholders := make([]string, 0, len(atts))
			for _, att := range atts {
				if ph := strings.TrimSpace(att.SummaryPlaceholder); ph != "" {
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
		transcript.WriteString(fmt.Sprintf("%s: %s\n", m.Role, lineContent))
	}
	if strings.TrimSpace(transcript.String()) == "" {
		return nil
	}

	model, err := w.resolveTaskModel(ctx, "context_compact_model_id", "context_compact_model")
	if err != nil {
		return err
	}

	identifiers := ExtractIdentifiers(transcript.String())
	userPrompt := transcript.String()
	if todoBlock := FormatActiveTodosBlock(latestTodos); todoBlock != "" {
		userPrompt = userPrompt + "\n" + todoBlock
	}
	if idBlock := FormatIdentifiersBlock(identifiers); idBlock != "" {
		userPrompt = userPrompt + "\n" + idBlock
	}

	sysPrompt := `Summarize this closed conversation segment concisely (<= 250 tokens) for future context recall.
Organize the summary using this compact structure when applicable:
- 当前诉求 / Goal
- 已完成 / Completed
- 未完成与下一步 / Pending & Next Steps (must retain all unfinished items from <active_todos>)
- 关键事实 / Key Facts & Decisions
Preserve all exact opaque identifiers from <identifiers> (URLs, file paths, UUIDs, issue/PR IDs, overflow ref_ids, commit hashes) verbatim when relevant.
Return strict JSON: {"summary":"concise summary","key_entities":["entity1","entity2"]}.`

	botID := payload.BotID
	jobID := job.ID
	rawText, _, err := w.runLLMAndBill(ctx, payload.UserID, &botID, &jobID, protocol.CallTypeContextCompact, model, sysPrompt, userPrompt)
	if err != nil {
		return err
	}

	summary, entities := parseTopicCompactResponse(rawText)
	if summary == "" {
		summary = strings.TrimSpace(rawText)
	}
	summary = EnsureActiveTodosInSummary(summary, latestTodos)
	summary = EnsureIdentifiersInSummary(summary, identifiers)
	if len(identifiers) > 0 {
		seenEnt := make(map[string]struct{}, len(entities)+len(identifiers))
		merged := make([]string, 0, len(entities)+len(identifiers))
		for _, e := range entities {
			e = strings.TrimSpace(e)
			if e == "" {
				continue
			}
			if _, dup := seenEnt[e]; !dup {
				seenEnt[e] = struct{}{}
				merged = append(merged, e)
			}
		}
		for _, id := range identifiers {
			if len(merged) >= 40 {
				break
			}
			if _, dup := seenEnt[id]; !dup {
				seenEnt[id] = struct{}{}
				merged = append(merged, id)
			}
		}
		entities = merged
	}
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

func (w *Worker) resolveTaskModel(ctx context.Context, settingKeys ...string) (store.Model, error) {
	for _, settingKey := range settingKeys {
		rec, ok, err := w.store.GetSetting(ctx, settingKey)
		if err != nil || !ok {
			continue
		}
		var modelID string
		var rawStr string
		if json.Unmarshal(rec.ValueJSON, &rawStr) == nil && strings.TrimSpace(rawStr) != "" {
			modelID = strings.TrimSpace(rawStr)
		} else {
			var cfg struct {
				ModelID string `json:"model_id"`
			}
			if json.Unmarshal(rec.ValueJSON, &cfg) == nil && strings.TrimSpace(cfg.ModelID) != "" {
				modelID = strings.TrimSpace(cfg.ModelID)
			}
		}
		if modelID != "" {
			if mod, err := w.store.GetModelByID(ctx, modelID); err == nil && mod.Provider.IsChatProvider() {
				return mod, nil
			}
		}
	}
	def, err := w.store.GetDefaultModel(ctx)
	if err != nil {
		return store.Model{}, err
	}
	if def == nil || !def.IsEnabled {
		return store.Model{}, errors.New("no enabled model configured for background worker")
	}
	return *def, nil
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

func parseExtractionCandidates(raw string) ([]memory.ExtractionCandidate, error) {
	cleaned := stripCodeFence(raw)
	if cleaned == "" {
		return nil, nil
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
	return nil, fmt.Errorf("invalid extraction JSON: %s", cleaned)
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
