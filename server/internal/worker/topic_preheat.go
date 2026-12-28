package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/summaryutil"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// TopicPreheatLockKeyPrefix namespaces per-segment preheat leases in StateCache.
	// Strictly obeys fairy: prefix + finite TTL (Valkey noeviction safe).
	TopicPreheatLockKeyPrefix = "fairy:topic_preheat:lock:"

	// TopicPreheatLockTTL bounds the distributed lock duration for one preheat execution.
	TopicPreheatLockTTL = 2 * time.Minute

	// TopicPreheatLLMTimeout caps a single background preheat LLM call.
	TopicPreheatLLMTimeout = 15 * time.Second

	// TopicPreheatMaxTokens bounds output token generation for preheat summaries.
	TopicPreheatMaxTokens = 400

	// topicPreheatEarlierSummaryMaxTokens bounds <earlier_summary> context injected into preheat.
	topicPreheatEarlierSummaryMaxTokens = 600

	// topicPreheatTranscriptMaxTokens bounds recent conversation transcript tokens fed to preheat.
	topicPreheatTranscriptMaxTokens = 4000

	// topicCompactFallbackLineMaxRunes caps per-message excerpts in deterministic rule summaries.
	topicCompactFallbackLineMaxRunes = 160
)

const topicPreheatSystemPrompt = `You are Fairy's lightweight background conversation summarizer.
Summarize the active conversation segment into a concise handover brief (<= 250 tokens) in the same language as the conversation so a future fresh topic segment can retain essential context without loading full history.
Organize concisely when applicable:
- 当前诉求 / Goal
- 已完成 / Completed
- 未完成与下一步 / Pending & Next Steps (must retain all unfinished items from <active_todos>)
- 关键事实 / Key Facts & Decisions
Preserve all exact opaque identifiers from <identifiers> (URLs, file paths, UUIDs, issue/PR IDs, overflow ref_ids, commit hashes) verbatim when relevant.
Output ONLY the concise summary text (no markdown fences, no preamble).`

// TopicPreheatLockKey returns the canonical StateCache lock key for segmentID.
func TopicPreheatLockKey(segmentID string) string {
	return TopicPreheatLockKeyPrefix + strings.TrimSpace(segmentID)
}

func (w *Worker) loadIdleTopicRoutingPolicy(ctx context.Context) store.IdleTopicRoutingPolicyConfig {
	if w.store == nil {
		return store.DefaultIdleTopicRoutingPolicy()
	}
	rec, ok, err := w.store.GetSetting(ctx, store.SettingKeyIdleTopicRoutingPolicy)
	if err != nil || !ok {
		return store.DefaultIdleTopicRoutingPolicy()
	}
	return store.ParseIdleTopicRoutingPolicy(rec.ValueJSON)
}

// isRegularInteractiveMessage distinguishes interactive user/assistant dialogue from
// scheduled/system broadcasts (role=='assistant' && parent_user_message_id==nil) and
// superseded/failed messages.
func isRegularInteractiveMessage(m store.Message) bool {
	if m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed {
		return false
	}
	if m.Role == protocol.MessageRoleUser {
		return true
	}
	if m.Role == protocol.MessageRoleAssistant {
		return m.ParentUserMessageID != nil && strings.TrimSpace(*m.ParentUserMessageID) != ""
	}
	return false
}

// resolveAuxiliaryModelNoDefault resolves an explicitly configured auxiliary chat model
// across settingKeys in priority order and NEVER falls back to the active default main model.
// Note: in Fairy's single-active-main-model design, saved auxiliary models typically have
// IsEnabled=false while still being valid chat providers bound to extract_model_id or
// context_compact_model_id; we verify existence and IsChatProvider() consistently with
// memory.QueryRewriter, worker.resolveTaskModel, and admin.UpdateSystemSettings.
func (w *Worker) resolveAuxiliaryModelNoDefault(ctx context.Context, settingKeys ...string) (store.Model, bool) {
	if w.store == nil {
		return store.Model{}, false
	}
	for _, settingKey := range settingKeys {
		rec, ok, err := w.store.GetSetting(ctx, settingKey)
		if err != nil || !ok || len(rec.ValueJSON) == 0 {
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
		if modelID == "" {
			continue
		}
		mod, err := w.store.GetModelByID(ctx, modelID)
		if err != nil {
			continue
		}
		if !mod.Provider.IsChatProvider() {
			continue
		}
		return mod, true
	}
	return store.Model{}, false
}

// handleTopicPreheat executes the V2.9 background idle preheat job for an open topic segment.
// It is strictly idempotent, multi-tenant isolated by (user_id, bot_id), excludes scheduled
// broadcasts, never falls back to the main chat model, and atomically writes preheated_summary
// only while status=='open' and preheated_through_seq < latestRegularSeq.
func (w *Worker) handleTopicPreheat(ctx context.Context, job store.BGJob, now time.Time) error {
	var payload struct {
		UserID    string `json:"user_id"`
		BotID     string `json:"bot_id"`
		SegmentID string `json:"segment_id"`
	}
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return fmt.Errorf("decode topic_preheat payload: %w", err)
	}
	payload.UserID = strings.TrimSpace(payload.UserID)
	payload.BotID = strings.TrimSpace(payload.BotID)
	payload.SegmentID = strings.TrimSpace(payload.SegmentID)
	if payload.UserID == "" || payload.BotID == "" || payload.SegmentID == "" {
		return errors.New("topic_preheat payload missing user_id, bot_id, or segment_id")
	}

	if now.IsZero() {
		now = w.now()
	} else {
		now = now.UTC()
	}

	policy := w.loadIdleTopicRoutingPolicy(ctx)
	if !policy.Enabled {
		return nil
	}

	// Distributed deduplication lease (strict fairy: prefix + 2m finite TTL).
	if w.cache != nil {
		lockKey := TopicPreheatLockKey(payload.SegmentID)
		leaseToken := uuid.NewString()
		acquired, err := w.cache.AcquireLock(ctx, lockKey, leaseToken, TopicPreheatLockTTL)
		if err != nil {
			sanitized := sanitizeWorkerError(err)
			w.logger.Warn("topic_preheat lock acquisition failed",
				"user_id", payload.UserID,
				"bot_id", payload.BotID,
				"segment_id", payload.SegmentID,
				"error", sanitized,
			)
			return errors.New(sanitized)
		}
		if !acquired {
			w.logger.Info("topic_preheat skipped: lock held by another instance",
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

	// Pre-condition guardrail 1: segment must exist, match (user_id, bot_id), and remain open.
	seg, err := w.store.GetTopicSegmentByID(ctx, payload.UserID, payload.SegmentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	if seg.UserID != payload.UserID || seg.BotID != payload.BotID || seg.Status != store.TopicSegmentOpen {
		return nil
	}

	// Pre-condition guardrail 2: bot must exist and not be actively streaming a run.
	bot, err := w.store.GetBotByID(ctx, payload.UserID, payload.BotID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	if bot.ActiveRunID != nil && strings.TrimSpace(*bot.ActiveRunID) != "" {
		return nil
	}

	// Pre-condition guardrail 3: idle duration must meet preheat_idle_minutes.
	preheatIdleDuration := time.Duration(policy.PreheatIdleMinutes) * time.Minute
	if seg.LastUserInteractionAt != nil && now.Sub(*seg.LastUserInteractionAt) < preheatIdleDuration {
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

	regularMsgs := make([]store.Message, 0, len(rawMsgs))
	var (
		latestRegularSeq int64
		turns            int
		estTokens        int64
	)
	for _, m := range rawMsgs {
		if m.Seq <= seg.CompactedThroughSeq {
			continue
		}
		if m.TopicSegmentID != nil && strings.TrimSpace(*m.TopicSegmentID) != "" && *m.TopicSegmentID != seg.ID {
			continue
		}
		if !isRegularInteractiveMessage(m) {
			continue
		}
		regularMsgs = append(regularMsgs, m)
		if m.Seq > latestRegularSeq {
			latestRegularSeq = m.Seq
		}
		if m.Role == protocol.MessageRoleUser {
			turns++
		}
		tok := m.TokenCount
		if tok <= 0 {
			tok = store.EstimateTokens(m.Content)
		}
		estTokens += int64(tok)
	}
	if strings.TrimSpace(seg.CompactionSummary) != "" {
		estTokens += int64(store.EstimateTokens(seg.CompactionSummary))
	}

	// Pre-condition guardrail 4: watermark idempotency.
	if latestRegularSeq == 0 || latestRegularSeq <= seg.PreheatedThroughSeq {
		return nil
	}

	msgIDs := make([]string, 0, len(regularMsgs))
	for _, m := range regularMsgs {
		msgIDs = append(msgIDs, m.ID)
	}
	attMap, _ := w.store.ListAttachmentsByMessageIDs(ctx, payload.UserID, msgIDs)
	for _, m := range regularMsgs {
		for _, att := range attMap[m.ID] {
			if ph := strings.TrimSpace(att.SummaryPlaceholder); ph != "" {
				estTokens += int64(store.EstimateTokens(ph))
			}
		}
	}

	// Pre-condition guardrail 5: volume threshold (bypassed when compacted_through_seq > 0).
	// Intentionally excludes seg.LastPromptInputTokens (which includes static SystemPrefix + tools[] baseline).
	if seg.CompactedThroughSeq == 0 && turns < policy.MinTurns && estTokens < int64(policy.MinTokens) {
		return nil
	}

	// Auxiliary model resolution: NEVER fall back to default/main chat model.
	model, ok := w.resolveAuxiliaryModelNoDefault(
		ctx,
		"extract_model_id",
		"memory_extract_model",
		"context_compact_model_id",
		"context_compact_model",
	)
	if !ok {
		w.logger.Info("topic_preheat skipped: no auxiliary model configured",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", payload.SegmentID,
		)
		return nil
	}
	if w.router == nil {
		w.logger.Info("topic_preheat skipped: llm router not configured",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", payload.SegmentID,
		)
		return nil
	}

	var (
		latestTodos []protocol.TodoItemDTO
		lines       = make([]string, 0, len(regularMsgs))
	)
	for _, m := range regularMsgs {
		if len(m.TodoItems) > 0 {
			latestTodos = m.TodoItems
		}
		lineContent := extractPureMessageLine(m, attMap[m.ID])
		if lineContent == "" {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: %s", m.Role, lineContent))
	}
	transcriptText := joinRecentLinesWithinTokens(lines, topicPreheatTranscriptMaxTokens)
	earlierSummary := truncateToTokens(strings.TrimSpace(seg.CompactionSummary), topicPreheatEarlierSummaryMaxTokens)
	if earlierSummary == "" && transcriptText == "" {
		return nil
	}

	var promptBuilder strings.Builder
	var anchorSource strings.Builder
	if earlierSummary != "" {
		promptBuilder.WriteString("<earlier_summary>\n")
		promptBuilder.WriteString(earlierSummary)
		promptBuilder.WriteString("\n</earlier_summary>\n\n")
		anchorSource.WriteString(earlierSummary)
		anchorSource.WriteByte('\n')
	}
	if transcriptText != "" {
		promptBuilder.WriteString(transcriptText)
		promptBuilder.WriteByte('\n')
		anchorSource.WriteString(transcriptText)
	}

	identifiers := summaryutil.ExtractIdentifiers(anchorSource.String())
	if todoBlock := FormatActiveTodosBlock(latestTodos); todoBlock != "" {
		promptBuilder.WriteByte('\n')
		promptBuilder.WriteString(todoBlock)
	}
	if idBlock := summaryutil.FormatIdentifiersBlock(identifiers); idBlock != "" {
		promptBuilder.WriteByte('\n')
		promptBuilder.WriteString(idBlock)
	}

	rawText, _, err := w.runPreheatLLMAndBill(ctx, payload.UserID, payload.BotID, job.ID, model, promptBuilder.String())
	if err != nil {
		sanitized := sanitizeWorkerError(err)
		w.logger.Warn("topic_preheat llm call failed",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", payload.SegmentID,
			"model_id", model.ID,
			"error", sanitized,
		)
		return errors.New(sanitized)
	}

	parsedSummary, _ := parseTopicCompactResponse(rawText)
	if strings.TrimSpace(parsedSummary) == "" {
		parsedSummary = strings.TrimSpace(stripCodeFence(rawText))
	}
	if strings.TrimSpace(parsedSummary) == "" {
		parseErr := fmt.Errorf("%w: empty topic_preheat output", memory.ErrExtractParse)
		sanitized := sanitizeWorkerError(parseErr)
		w.logger.Warn("topic_preheat empty model output",
			"user_id", payload.UserID,
			"bot_id", payload.BotID,
			"segment_id", payload.SegmentID,
			"model_id", model.ID,
			"error", sanitized,
		)
		return errors.New(sanitized)
	}

	finalSummary := fitSummaryWithinTokenBudget(parsedSummary, latestTodos, identifiers, policy.CarryoverMaxTokens)
	if finalSummary == "" {
		return nil
	}

	updated, err := w.store.UpdateTopicSegmentPreheat(
		ctx,
		payload.UserID,
		payload.BotID,
		payload.SegmentID,
		finalSummary,
		latestRegularSeq,
		now,
	)
	if err != nil {
		return err
	}
	w.logger.Info("topic_preheat completed",
		"user_id", payload.UserID,
		"bot_id", payload.BotID,
		"segment_id", payload.SegmentID,
		"through_seq", latestRegularSeq,
		"updated", updated,
		"summary_tokens", store.EstimateTokens(finalSummary),
		"model_id", model.ID,
	)
	return nil
}

func (w *Worker) runPreheatLLMAndBill(
	ctx context.Context,
	userID string,
	botID string,
	jobID string,
	model store.Model,
	userPrompt string,
) (string, llm.TokenUsage, error) {
	callCtx, cancel := context.WithTimeout(ctx, TopicPreheatLLMTimeout)
	defer cancel()

	temp := 0.0
	stream, err := w.router.Stream(callCtx, llm.StreamRequest{
		Model:           model,
		SystemPrefix:    topicPreheatSystemPrompt,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: userPrompt}},
		MaxTokens:       TopicPreheatMaxTokens,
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

func drainLLMStream(ch <-chan llm.StreamChunk) {
	for range ch {
	}
}

// extractPureMessageLine strips Fairy system headers/XML blocks via memory.ExtractPureUserText
// and appends ONLY attachment SummaryPlaceholder strings (never raw bytes or ExtractedText).
func extractPureMessageLine(m store.Message, atts []store.Attachment) string {
	lineContent := strings.TrimSpace(memory.ExtractPureUserText(m.Content))
	if len(atts) > 0 {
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
	return strings.TrimSpace(lineContent)
}

func joinRecentLinesWithinTokens(lines []string, maxTokens int) string {
	if len(lines) == 0 {
		return ""
	}
	if maxTokens <= 0 {
		return strings.Join(lines, "\n")
	}
	kept := make([]string, 0, len(lines))
	used := 0
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		tok := store.EstimateTokens(line)
		if len(kept) > 0 && used+tok > maxTokens {
			break
		}
		if len(kept) == 0 && tok > maxTokens {
			line = truncateToTokens(line, maxTokens)
			tok = store.EstimateTokens(line)
		}
		kept = append(kept, line)
		used += tok
	}
	// Reverse back to chronological order.
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	return strings.Join(kept, "\n")
}

// truncateToTokens deterministically trims text on rune boundaries so store.EstimateTokens(out) <= maxTokens.
func truncateToTokens(text string, maxTokens int) string {
	text = strings.TrimSpace(text)
	if text == "" || maxTokens <= 0 {
		return ""
	}
	if store.EstimateTokens(text) <= maxTokens {
		return text
	}
	budget := maxTokens - 1
	appendEllipsis := true
	if budget <= 0 {
		budget = maxTokens
		appendEllipsis = false
	}
	var cjk, nonCJK int
	cutByte := 0
	for i, r := range text {
		if isCJKTokenRune(r) {
			cjk++
		} else {
			nonCJK++
		}
		est := cjk + (nonCJK+3)/4
		if est > budget {
			break
		}
		cutByte = i + len(string(r))
	}
	trimmed := strings.TrimSpace(text[:cutByte])
	if trimmed == "" {
		return ""
	}
	if appendEllipsis {
		return trimmed + "…"
	}
	return trimmed
}

func isCJKTokenRune(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0x3000 && r <= 0x303F) ||
		(r >= 0xFF00 && r <= 0xFFEF)
}

func truncateRunes(text string, maxRunes int) string {
	text = strings.TrimSpace(text)
	if text == "" || maxRunes <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	if maxRunes == 1 {
		return string(runes[:1])
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

// fitSummaryWithinTokenBudget preserves unfinished <active_todos> and critical <identifiers>
// while strictly enforcing store.EstimateTokens(result) <= maxTokens.
func fitSummaryWithinTokenBudget(body string, todos []protocol.TodoItemDTO, identifiers []string, maxTokens int) string {
	if maxTokens <= 0 {
		maxTokens = store.DefaultIdleTopicRoutingPolicy().CarryoverMaxTokens
	}
	body = strings.TrimSpace(body)
	withAnchors := EnsureActiveTodosInSummary(body, todos)
	withAnchors = EnsureIdentifiersInSummary(withAnchors, identifiers)
	if store.EstimateTokens(withAnchors) <= maxTokens {
		return withAnchors
	}

	// Reserve budget for anchor tails so unfinished todos & key handles survive body trimming.
	tailOnly := strings.TrimSpace(strings.TrimPrefix(withAnchors, body))
	tailTokens := store.EstimateTokens(tailOnly)
	maxTailBudget := maxTokens / 2
	if tailTokens > maxTailBudget {
		tailTokens = maxTailBudget
	}
	bodyBudget := maxTokens - tailTokens - 4
	if bodyBudget < maxTokens/2 {
		bodyBudget = maxTokens / 2
	}

	trimmedBody := truncateToTokens(body, bodyBudget)
	rebuilt := EnsureActiveTodosInSummary(trimmedBody, todos)
	rebuilt = EnsureIdentifiersInSummary(rebuilt, identifiers)
	if store.EstimateTokens(rebuilt) <= maxTokens {
		return rebuilt
	}

	// If identifiers pushed over the hard cap, prioritize todos first and keep as many identifiers as fit.
	withTodos := EnsureActiveTodosInSummary(trimmedBody, todos)
	if store.EstimateTokens(withTodos) > maxTokens {
		return truncateToTokens(withTodos, maxTokens)
	}
	if len(identifiers) > 0 {
		keptIDs := make([]string, 0, len(identifiers))
		for _, id := range identifiers {
			if id == "" || strings.Contains(withTodos, id) {
				continue
			}
			candidate := EnsureIdentifiersInSummary(withTodos, append(keptIDs, id))
			if store.EstimateTokens(candidate) > maxTokens {
				break
			}
			keptIDs = append(keptIDs, id)
		}
		if len(keptIDs) > 0 {
			return EnsureIdentifiersInSummary(withTodos, keptIDs)
		}
	}
	return truncateToTokens(withTodos, maxTokens)
}

func mergeCompactEntities(base []string, identifiers []string) []string {
	seen := make(map[string]struct{}, len(base)+len(identifiers))
	merged := make([]string, 0, len(base)+len(identifiers))
	for _, e := range base {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if _, dup := seen[e]; !dup {
			seen[e] = struct{}{}
			merged = append(merged, e)
		}
	}
	for _, id := range identifiers {
		if len(merged) >= 40 {
			break
		}
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			merged = append(merged, id)
		}
	}
	return merged
}

// buildDeterministicCompactSummary constructs a zero-LLM retrieval fallback summary for
// handleTopicCompact following strict priority:
//  1. seg.PreheatedSummary
//  2. seg.CompactionSummary
//  3. Pure-Go rule summary from stripped recent regular turns + active_todos + identifiers
//
// The output is always bounded to <= maxTokens (default 300).
func buildDeterministicCompactSummary(
	seg store.TopicSegment,
	msgs []store.Message,
	attMap map[string][]store.Attachment,
	latestTodos []protocol.TodoItemDTO,
	identifiers []string,
	maxTokens int,
) string {
	if maxTokens <= 0 {
		maxTokens = store.DefaultIdleTopicRoutingPolicy().CarryoverMaxTokens
	}
	if pre := strings.TrimSpace(seg.PreheatedSummary); pre != "" {
		return fitSummaryWithinTokenBudget(pre, latestTodos, identifiers, maxTokens)
	}
	if comp := strings.TrimSpace(seg.CompactionSummary); comp != "" {
		return fitSummaryWithinTokenBudget(comp, latestTodos, identifiers, maxTokens)
	}

	candidates := make([]store.Message, 0, len(msgs))
	for _, m := range msgs {
		if isRegularInteractiveMessage(m) {
			candidates = append(candidates, m)
		}
	}
	if len(candidates) == 0 {
		for _, m := range msgs {
			if m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed {
				continue
			}
			candidates = append(candidates, m)
		}
	}
	if len(candidates) > 4 {
		candidates = candidates[len(candidates)-4:]
	}

	lines := make([]string, 0, len(candidates))
	var pureBuf strings.Builder
	for _, m := range candidates {
		line := extractPureMessageLine(m, attMap[m.ID])
		if line == "" {
			continue
		}
		pureBuf.WriteString(line)
		pureBuf.WriteByte('\n')
		lines = append(lines, fmt.Sprintf("%s: %s", m.Role, truncateRunes(line, topicCompactFallbackLineMaxRunes)))
	}
	if len(lines) == 0 && len(latestTodos) == 0 && len(identifiers) == 0 {
		return ""
	}
	mergedIDs := identifiers
	if len(mergedIDs) == 0 {
		mergedIDs = summaryutil.ExtractIdentifiers(pureBuf.String())
	}
	return fitSummaryWithinTokenBudget(strings.Join(lines, "\n"), latestTodos, mergedIDs, maxTokens)
}
