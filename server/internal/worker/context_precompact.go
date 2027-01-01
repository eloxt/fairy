package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// ContextPrecompactLockKeyPrefix namespaces per-segment pre-compaction leases in StateCache.
	// Strictly obeys fairy: prefix + finite TTL (Valkey noeviction safe).
	ContextPrecompactLockKeyPrefix = "fairy:context_precompact:lock:"

	// ContextPrecompactLockTTL bounds the distributed lock duration for one pre-compaction run.
	ContextPrecompactLockTTL = 2 * time.Minute
)

// ContextPrecompactPayload is the JSON payload for bg_jobs kind = 'context_precompact'.
type ContextPrecompactPayload struct {
	UserID          string `json:"user_id"`
	BotID           string `json:"bot_id"`
	SegmentID       string `json:"segment_id"`
	ContextWindow   int    `json:"context_window,omitempty"`
	MaxOutputTokens int    `json:"max_output_tokens,omitempty"`
	Timezone        string `json:"timezone,omitempty"`
}

// ContextPrecompactLockKey returns the canonical StateCache lock key for segmentID.
func ContextPrecompactLockKey(segmentID string) string {
	return ContextPrecompactLockKeyPrefix + strings.TrimSpace(segmentID)
}

// handleContextPrecompact executes the V2.14 70% asynchronous background pre-compaction job:
//   - Strictly multi-tenant isolated by (user_id, bot_id, segment_id).
//   - Single-flight guarded via StateCache distributed lock (2m TTL).
//   - Strictly enforces V2.12 auxiliary model guardrail via ResolveBackgroundSummaryModel
//     (context_compact_model_id -> extract_model_id -> 0 LLM silent skip, NEVER main chat model).
//   - Uses the exact same PM-678 turn-boundary split and 4-section pointer-aware structured summary
//     as 80% sync compaction, with server-side anti-hallucination pointer verification.
//   - Persists ONLY to pending_compaction_* columns (zero KV Cache bust on 70%-80% hot turns).
//   - Never writes deterministic Go fallback into pending_* on LLM failure/empty.
func (w *Worker) handleContextPrecompact(ctx context.Context, job store.BGJob, now time.Time) error {
	var payload ContextPrecompactPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return fmt.Errorf("decode context_precompact payload: %w", err)
	}
	payload.UserID = strings.TrimSpace(payload.UserID)
	payload.BotID = strings.TrimSpace(payload.BotID)
	payload.SegmentID = strings.TrimSpace(payload.SegmentID)
	if payload.UserID == "" || payload.BotID == "" || payload.SegmentID == "" {
		return errors.New("context_precompact payload missing user_id, bot_id, or segment_id")
	}

	if now.IsZero() {
		now = w.now()
	} else {
		now = now.UTC()
	}

	// Distributed single-flight deduplication lease (strict fairy: prefix + 2m finite TTL).
	if w.cache != nil {
		lockKey := ContextPrecompactLockKey(payload.SegmentID)
		leaseToken := uuid.NewString()
		acquired, err := w.cache.AcquireLock(ctx, lockKey, leaseToken, ContextPrecompactLockTTL)
		if err != nil {
			sanitized := sanitizeWorkerError(err)
			w.logger.Warn("context_precompact lock acquisition failed",
				"user_id", payload.UserID,
				"bot_id", payload.BotID,
				"segment_id", payload.SegmentID,
				"error", sanitized,
			)
			return errors.New(sanitized)
		}
		if !acquired {
			w.logger.Info("context_precompact skipped: lock held by another instance",
				"user_id", payload.UserID,
				"bot_id", payload.BotID,
				"segment_id", payload.SegmentID,
			)
			return nil
		}
		defer func() {
			relCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = w.cache.ReleaseLock(relCtx, lockKey, leaseToken)
		}()
	}

	// Guardrail 1: segment must exist, match (user_id, bot_id), remain open, and be in normal compaction_state.
	seg, err := w.store.GetTopicSegmentByID(ctx, payload.UserID, payload.SegmentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	state := strings.TrimSpace(seg.CompactionState)
	if state == "" {
		state = store.CompactionStateNormal
	}
	if seg.UserID != payload.UserID || seg.BotID != payload.BotID || seg.Status != store.TopicSegmentOpen || state != store.CompactionStateNormal {
		return nil
	}

	// Guardrail 2 (V2.12 cost red line): context_compact_model_id -> extract_model_id -> 0 LLM silent skip.
	// NEVER falls back to default/main chat model.
	model, ok := store.ResolveBackgroundSummaryModel(ctx, w.store)
	if !ok {
		w.logger.Info("context_precompact skipped: no auxiliary model configured",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", payload.SegmentID,
		)
		return nil
	}
	if w.router == nil {
		w.logger.Info("context_precompact skipped: llm router not configured",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", payload.SegmentID,
		)
		return nil
	}

	// Load segment messages strictly after compacted_through_seq.
	startSeq := seg.StartSeq
	if seg.CompactedThroughSeq >= startSeq {
		startSeq = seg.CompactedThroughSeq + 1
	}
	rawMsgs, err := w.store.ListMessagesBySeqRange(ctx, payload.UserID, payload.BotID, startSeq, 0)
	if err != nil {
		return err
	}

	activeHistory := make([]store.Message, 0, len(rawMsgs))
	msgIDs := make([]string, 0, len(rawMsgs))
	assistantIDs := make([]string, 0, len(rawMsgs))
	for _, m := range rawMsgs {
		if m.Seq <= seg.CompactedThroughSeq {
			continue
		}
		if m.TopicSegmentID != nil && strings.TrimSpace(*m.TopicSegmentID) != "" && *m.TopicSegmentID != seg.ID {
			continue
		}
		if m.Role == protocol.MessageRoleSystemEvent {
			continue
		}
		if m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed || m.Status == protocol.MessageStatusStreaming {
			continue
		}
		if !isRegularInteractiveMessage(m) {
			continue
		}
		activeHistory = append(activeHistory, m)
		msgIDs = append(msgIDs, m.ID)
		if m.Role == protocol.MessageRoleAssistant {
			assistantIDs = append(assistantIDs, m.ID)
		}
	}
	if len(activeHistory) < 2 {
		return nil
	}

	attByMsgID, _ := w.store.ListAttachmentsByMessageIDs(ctx, payload.UserID, msgIDs)
	turnCtxByMsgID, _ := w.store.ListMessageTurnContextsByIDs(ctx, payload.UserID, msgIDs)
	toolStepsByMsgID := make(map[string][]store.MessageToolStep)
	if len(assistantIDs) > 0 {
		if stepsMap, sErr := w.store.ListMessageToolStepsByAssistantIDs(ctx, payload.UserID, payload.BotID, assistantIDs); sErr == nil {
			toolStepsByMsgID = stepsMap
		}
	}

	// Reconstruct lightweight ChatMessages per DB message matching Assembler token accounting
	// (including PM-212 fixed 1600 tok/image and PM-719/PM-756 ToolClearMarks replay).
	renderedByMsgID := buildPrecompactRenderedMap(activeHistory, attByMsgID, turnCtxByMsgID, toolStepsByMsgID, seg.ToolClearMarks)
	turns := chatctx.GroupHistoryTurns(activeHistory, renderedByMsgID)
	if len(turns) < 2 {
		return nil
	}

	ceiling := chatctx.ResolveCompactionCeiling(ctx, w.store)
	ctxWindow := payload.ContextWindow
	maxOut := payload.MaxOutputTokens
	if ctxWindow <= 0 {
		if bot, bErr := w.store.GetBotByID(ctx, payload.UserID, payload.BotID); bErr == nil && bot.ModelID != nil && strings.TrimSpace(*bot.ModelID) != "" {
			if bm, mErr := w.store.GetModelByID(ctx, strings.TrimSpace(*bot.ModelID)); mErr == nil {
				ctxWindow = bm.ContextWindow
				if maxOut <= 0 {
					maxOut = bm.MaxOutputTokens
				}
			}
		}
	}
	budgets := chatctx.ComputeCompactionBudgets(ctxWindow, maxOut, ceiling)

	// Guardrail 3: Confirm waterline >= 70% using measured input or calibrated local estimate.
	wireRatio := chatctx.ComputeWireToEstimateRatio(seg.LastPromptInputTokens, seg.LastPromptEstTokens)
	calibratedEst := int(float64(seg.LastPromptEstTokens) * wireRatio)
	if calibratedEst <= 0 {
		localEst := store.EstimateTokens(seg.CompactionSummary)
		for _, trn := range turns {
			localEst += trn.EstTokens
		}
		calibratedEst = int(float64(localEst) * wireRatio)
	}
	if seg.LastPromptInputTokens < int64(budgets.PrecompactTriggerTokens) && calibratedEst < budgets.PrecompactTriggerTokens {
		return nil
	}

	// Exact PM-678 turn-boundary split shared with 80% sync compaction.
	dropped, _, candidateSeq := chatctx.SelectCompactionSplit(turns, budgets.KeptBudgetTokens, chatctx.MinKeepCompactionTurns)
	if len(dropped) == 0 || candidateSeq <= seg.CompactedThroughSeq || candidateSeq <= seg.PendingCompactedThroughSeq {
		return nil
	}

	// Guardrail 4 (anti-token-burn refresh throttle): if a valid pending snapshot already exists,
	// enforce the 60s refresh cooldown and only refresh when delta turns or delta tokens since
	// pending_compacted_through_seq is significant.
	if seg.PendingCompactedThroughSeq > seg.CompactedThroughSeq && strings.TrimSpace(seg.PendingCompactionSummary) != "" {
		if seg.PendingCompactionCreatedAt != nil && now.Sub(*seg.PendingCompactionCreatedAt) < chatctx.PrecompactRefreshCooldown {
			return nil
		}
		deltaTurns := 0
		deltaTokens := 0
		for _, trn := range dropped {
			if trn.MaxSeq > seg.PendingCompactedThroughSeq {
				deltaTurns++
				deltaTokens += trn.EstTokens
			}
		}
		if deltaTurns < chatctx.PrecompactRefreshMinDeltaTurns && deltaTokens < chatctx.PrecompactRefreshMinDeltaTokens {
			return nil
		}
	}

	activeTZ := strings.TrimSpace(payload.Timezone)
	if activeTZ == "" {
		if user, uErr := w.store.GetUserByID(ctx, payload.UserID); uErr == nil {
			activeTZ = user.Timezone
		}
	}

	// P1-1: Verify any pointers embedded in seg.CompactionSummary against tenant-scoped store
	// ownership before building <previous_summary> or inheriting them into the pointer allowlist.
	sanitizedPrevSummary, prevStats := chatctx.SanitizePrevSummaryWithStore(
		ctx, w.store, payload.UserID, payload.BotID, seg.CompactionSummary, chatctx.MaxCheckpointSummaryPointers,
	)
	if prevStats.StrippedHallucinated > 0 {
		w.logger.Warn("summary_pointers_sanitized",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", payload.SegmentID,
			"source", "context_precompact_prev_summary",
			"kept", prevStats.Kept,
			"stripped_hallucinated", prevStats.StrippedHallucinated,
		)
	}

	built := chatctx.BuildStructuredCompactionTranscript(sanitizedPrevSummary, dropped, attByMsgID, activeTZ)
	if strings.TrimSpace(built.Transcript) == "" {
		return nil
	}

	startAt := time.Now()
	rawText, _, err := w.runPrecompactLLMAndBill(ctx, payload.UserID, payload.BotID, job.ID, model, built.Transcript)
	if err != nil {
		// Never write deterministic Go fallback into pending_*; let bg_jobs retry (MaxAttempts=2)
		// and rely on 80% sync compaction fallback if pre-compaction remains unavailable.
		sanitized := sanitizeWorkerError(err)
		w.logger.Warn("context_precompact llm call failed",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", payload.SegmentID,
			"model_id", model.ID,
			"error", sanitized,
		)
		return errors.New(sanitized)
	}

	cleaned := chatctx.StripReasoningScratchpad(rawText)
	if cleaned == "" {
		parseErr := fmt.Errorf("%w: empty context_precompact output", memory.ErrExtractParse)
		sanitized := sanitizeWorkerError(parseErr)
		w.logger.Warn("context_precompact empty model output",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", payload.SegmentID,
			"model_id", model.ID,
			"error", sanitized,
		)
		return errors.New(sanitized)
	}

	sanitizedSummary, ptrStats := chatctx.ValidateAndSanitizeSummaryPointers(
		cleaned,
		built.AllowedMsgIDs,
		built.AllowedAttIDs,
		chatctx.MaxCheckpointSummaryPointers,
	)
	if ptrStats.StrippedHallucinated > 0 {
		w.logger.Warn("summary_pointers_sanitized",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", payload.SegmentID,
			"source", "context_precompact",
			"kept", ptrStats.Kept,
			"stripped_hallucinated", ptrStats.StrippedHallucinated,
			"stripped_overflow", ptrStats.StrippedOverflow,
		)
	}
	finalSummary := chatctx.TruncateToTokens(strings.TrimSpace(sanitizedSummary), chatctx.CompactionSummaryMaxToks)
	if finalSummary == "" {
		return nil
	}

	updated, err := w.store.UpdateTopicSegmentPendingCompaction(
		ctx,
		payload.UserID,
		payload.BotID,
		seg.ID,
		seg.CompactedThroughSeq,
		candidateSeq,
		finalSummary,
		now,
	)
	if err != nil {
		return err
	}
	w.logger.Info("context_precompact completed",
		"user_id", payload.UserID,
		"bot_id", payload.BotID,
		"segment_id", payload.SegmentID,
		"pending_through_seq", candidateSeq,
		"updated", updated,
		"kept_pointers", ptrStats.Kept,
		"stripped_pointers", ptrStats.StrippedHallucinated,
		"summary_tokens", store.EstimateTokens(finalSummary),
		"model_id", model.ID,
		"duration_ms", time.Since(startAt).Milliseconds(),
	)
	return nil
}

func (w *Worker) runPrecompactLLMAndBill(
	ctx context.Context,
	userID string,
	botID string,
	jobID string,
	model store.Model,
	userPrompt string,
) (string, llm.TokenUsage, error) {
	callCtx, cancel := context.WithTimeout(ctx, chatctx.CompactionLLMTimeout)
	defer cancel()

	temp := 0.0
	stream, err := w.router.Stream(callCtx, llm.StreamRequest{
		Model:           model,
		SystemPrefix:    chatctx.CheckpointCompactionSystemPrompt,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: userPrompt}},
		MaxTokens:       chatctx.CompactionSummaryMaxToks,
		Temperature:     &temp,
		DisableThinking: true,
	})
	if err != nil {
		return "", llm.TokenUsage{}, err
	}

	var (
		sb        strings.Builder
		u         llm.TokenUsage
		streamErr error
	)
readLoop:
	for {
		select {
		case <-callCtx.Done():
			streamErr = callCtx.Err()
			go drainLLMStream(stream)
			break readLoop
		case chunk, ok := <-stream:
			if !ok {
				break readLoop
			}
			if chunk.Err != nil {
				streamErr = chunk.Err
				go drainLLMStream(stream)
				break readLoop
			}
			sb.WriteString(chunk.Delta)
			if chunk.Usage != nil {
				u = *chunk.Usage
			}
		}
	}
	if streamErr != nil {
		return "", u, streamErr
	}

	if w.usageSvc != nil && !u.IsZero() {
		modID := model.ID
		bID := botID
		jID := jobID
		billCtx, billCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_, _ = w.usageSvc.RecordUsage(billCtx, usage.RecordInput{
			UserID:           userID,
			BotID:            &bID,
			JobID:            &jID,
			CallType:         protocol.CallTypeContextCompact,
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
		billCancel()
	}

	return strings.TrimSpace(sb.String()), u, nil
}

// buildPrecompactRenderedMap reconstructs per-message ChatMessages for token accounting and
// tool trajectory replay (including PM-719/PM-756 ToolClearMarks) without loading raw binary bytes.
func buildPrecompactRenderedMap(
	history []store.Message,
	attByMsgID map[string][]store.Attachment,
	turnCtxByMsgID map[string]store.MessageTurnContext,
	toolStepsByMsgID map[string][]store.MessageToolStep,
	clearMarks []store.ToolClearMark,
) map[string][]llm.ChatMessage {
	rendered := make(map[string][]llm.ChatMessage, len(history))
	refIDByCallID := make(map[string]string)

	for _, m := range history {
		switch m.Role {
		case protocol.MessageRoleUser:
			tc := turnCtxByMsgID[m.ID]
			base := llm.ChatMessage{Role: llm.RoleUser, Content: m.Content}
			// Represent image attachments with non-empty lightweight marker part so
			// estimateChatMessageTokens prices them at fixed TokensPerImageCompaction (1600, PM-212).
			for _, att := range attByMsgID[m.ID] {
				if att.Kind == protocol.AttachmentKindImage {
					base.Parts = append(base.Parts, llm.ContentPart{
						Type: llm.ContentPartImage,
						Data: []byte{1},
					})
				}
			}
			msg := chatctx.ApplyTurnContextToChatMessage(base, tc, "")
			rendered[m.ID] = []llm.ChatMessage{msg}

		case protocol.MessageRoleAssistant:
			steps := toolStepsByMsgID[m.ID]
			expanded := make([]llm.ChatMessage, 0, len(steps)*2+1)
			remaining := m.Content
			for _, st := range steps {
				resByID := make(map[string]store.PersistedToolResult, len(st.ToolResults))
				for _, tr := range st.ToolResults {
					if tr.ToolCallID != "" {
						resByID[tr.ToolCallID] = tr
					}
				}
				var llmCalls []llm.ToolCall
				var paired []store.PersistedToolResult
				for _, tc := range st.ToolCalls {
					if strings.EqualFold(strings.TrimSpace(tc.Name), "todo_write") {
						continue
					}
					tr, hasRes := resByID[tc.ID]
					if !hasRes {
						continue
					}
					llmCalls = append(llmCalls, llm.ToolCall{ID: tc.ID, Name: tc.Name, Arguments: tc.Arguments})
					paired = append(paired, tr)
				}
				if len(llmCalls) == 0 {
					continue
				}
				expanded = append(expanded, llm.ChatMessage{
					Role:      llm.RoleAssistant,
					Content:   st.AssistantText,
					ToolCalls: llmCalls,
				})
				if st.AssistantText != "" && strings.HasPrefix(remaining, st.AssistantText) {
					remaining = strings.TrimPrefix(remaining, st.AssistantText)
				}
				for _, tr := range paired {
					expanded = append(expanded, llm.ChatMessage{
						Role: llm.RoleTool,
						ToolResult: &llm.ToolResult{
							CallID:  tr.ToolCallID,
							Name:    tr.ToolName,
							Content: tr.Content,
							IsError: tr.IsError,
						},
					})
					if tr.OverflowRefID != "" && tr.ToolCallID != "" {
						refIDByCallID[tr.ToolCallID] = tr.OverflowRefID
					}
				}
			}
			if strings.TrimSpace(remaining) != "" {
				expanded = append(expanded, llm.ChatMessage{Role: llm.RoleAssistant, Content: remaining})
			}
			if len(expanded) == 0 {
				// PM-316 / V2.11: Never emit a hollow assistant message for empty is_carrier rows
				// or abandoned unpaired tool steps.
				continue
			}
			if len(clearMarks) > 0 && len(expanded) > 0 {
				expanded, _ = chatctx.ReplayToolClearMarks(expanded, clearMarks, refIDByCallID)
			}
			rendered[m.ID] = expanded
		}
	}
	return rendered
}
