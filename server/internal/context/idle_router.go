package context

import (
	stdctx "context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/summaryutil"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// IdleTopicRouterCircuitRedisPrefix is the strict fairy:-prefixed Redis/StateCache
	// namespace for the L2 idle topic router circuit breaker (always written with finite TTL).
	IdleTopicRouterCircuitRedisPrefix = "fairy:idle_topic_router_cb:"

	idleRouterBreakerMaxEntries  = 256
	idleRouterMaxOutputTokens    = 32
	idleRouterTurnMaxRunes       = 240
	idleRouterNewMsgMaxRunes     = 400
	idleRouterSummaryMaxTokens   = 300
	idleRouterUsageRecordTimeout = 3 * time.Second
)

const idleTopicRouterSystemPrompt = `You are a fast topic-continuity classifier for a personal AI assistant.
Determine whether <new_user_message> continues or relates to the active conversation context.
Rules:
1. Return {"related":true} if the new message continues the same topic/task, refers to prior entities/files/results, asks a follow-up, or whenever you are UNSURE.
2. Return {"related":false} ONLY when the new message clearly starts a new, unrelated topic or task.
3. Output strict JSON ONLY with no markdown fences or explanation: {"related":true} or {"related":false}.`

// IdleRouteInput provides all in-memory context required for L0/L1/L2 idle topic routing.
type IdleRouteInput struct {
	UserID                string
	BotID                 string
	OpenSegment           *store.TopicSegment
	ActiveHistory         []store.Message
	AttachmentsByMsgID    map[string][]store.Attachment
	UserMessage           store.Message
	CurrentAttachments    []store.Attachment
	HasEphemeralScreenshot bool
	HasPendingApprovals   bool
	ConvergedQuestions    []store.ToolQuestion
	IsRetry               bool
	Unattended            bool
	Now                   time.Time
}

// IdleRouteDecision captures the routing decision and non-PII telemetry.
type IdleRouteDecision struct {
	Switch          bool
	Reason          string
	IdleDuration    time.Duration
	ActiveTurns     int
	ActiveEstTokens int64
	ModelKey        string
	LatencyMs       int64
}

type idleRouterBreakerState struct {
	Failures  int       `json:"failures"`
	OpenUntil time.Time `json:"open_until,omitempty"`
}

// IdleTopicRouter implements the V2.9/V2.15 three-layer idle topic routing state machine:
//   - L0: 0ms time + volume gate (zero extra DB queries)
//   - L1: 0ms deterministic rule short-circuit matrix (PM-720/PM-737 pure text)
//   - L2: dedicated decision_config protocol (OpenAI Decisions / System One / Gemini Decisions)
//     when enabled, or explicit extract_model_id boolean classifier fallback when disabled;
//     1000ms hard timeout, 3-failure/30m circuit breaker, and strict never-fallback-to-main-model protection.
type IdleTopicRouter struct {
	store    store.Store
	router   *llm.Router
	usageSvc *usage.Service
	cache    realtime.StateCache
	nowFn    func() time.Time

	mu       sync.Mutex
	breakers map[string]*idleRouterBreakerState
}

func NewIdleTopicRouter(st store.Store, router *llm.Router, usageSvc *usage.Service, cache realtime.StateCache) *IdleTopicRouter {
	return &IdleTopicRouter{
		store:    st,
		router:   router,
		usageSvc: usageSvc,
		cache:    cache,
		nowFn:    time.Now,
		breakers: make(map[string]*idleRouterBreakerState),
	}
}

func (r *IdleTopicRouter) SetStateCache(cache realtime.StateCache) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.cache = cache
	r.mu.Unlock()
}

func (r *IdleTopicRouter) SetUsageService(usageSvc *usage.Service) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.usageSvc = usageSvc
	r.mu.Unlock()
}

func (r *IdleTopicRouter) SetNowFunc(fn func() time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.nowFn = fn
	r.mu.Unlock()
}

func (r *IdleTopicRouter) now(override time.Time) time.Time {
	if !override.IsZero() {
		return override.UTC()
	}
	if r != nil {
		r.mu.Lock()
		fn := r.nowFn
		r.mu.Unlock()
		if fn != nil {
			return fn().UTC()
		}
	}
	return time.Now().UTC()
}

// LoadPolicy hot-reads system_settings['idle_topic_routing_policy'] with safe defaults and clamping.
func (r *IdleTopicRouter) LoadPolicy(ctx stdctx.Context) store.IdleTopicRoutingPolicyConfig {
	if r == nil || r.store == nil {
		return store.DefaultIdleTopicRoutingPolicy()
	}
	rec, ok, err := r.store.GetSetting(ctx, store.SettingKeyIdleTopicRoutingPolicy)
	if err != nil || !ok || len(rec.ValueJSON) == 0 {
		return store.DefaultIdleTopicRoutingPolicy()
	}
	return store.ParseIdleTopicRoutingPolicy(rec.ValueJSON)
}

// IdleTopicRouterCircuitKey builds the sanitized fairy:-prefixed Redis/StateCache key
// for a given model identifier (guaranteed zero user PII).
func IdleTopicRouterCircuitKey(modelKey string) string {
	clean := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == ':' || r == '.' {
			return r
		}
		return '_'
	}, strings.TrimSpace(modelKey))
	if clean == "" {
		clean = "default"
	}
	return IdleTopicRouterCircuitRedisPrefix + clean
}

func idleRouterModelKey(m store.Model) string {
	if id := strings.TrimSpace(m.ID); id != "" {
		return id
	}
	return strings.TrimSpace(string(m.Provider)) + ":" + strings.TrimSpace(m.ProviderModelID)
}

// isRegularInteractiveMessage filters out superseded/failed messages and unattended
// scheduled/system broadcasts (role=assistant with nil ParentUserMessageID).
func isRegularInteractiveMessage(m store.Message) bool {
	if m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed {
		return false
	}
	if m.Role == protocol.MessageRoleUser {
		return true
	}
	if m.Role == protocol.MessageRoleAssistant && m.ParentUserMessageID != nil && strings.TrimSpace(*m.ParentUserMessageID) != "" {
		return true
	}
	return false
}

func resolveLastInteractiveAt(openSeg *store.TopicSegment, activeHistory []store.Message) (time.Time, bool) {
	if openSeg != nil && openSeg.LastUserInteractionAt != nil && !openSeg.LastUserInteractionAt.IsZero() {
		return openSeg.LastUserInteractionAt.UTC(), true
	}
	for i := len(activeHistory) - 1; i >= 0; i-- {
		m := activeHistory[i]
		if !isRegularInteractiveMessage(m) || m.CreatedAt.IsZero() {
			continue
		}
		return m.CreatedAt.UTC(), true
	}
	return time.Time{}, false
}

func computeActiveVolume(openSeg *store.TopicSegment, activeHistory []store.Message, attByMsgID map[string][]store.Attachment) (regularTurns int, regularEstTokens int64) {
	for _, m := range activeHistory {
		if !isRegularInteractiveMessage(m) {
			continue
		}
		if m.Role == protocol.MessageRoleUser {
			regularTurns++
		}
		tok := m.TokenCount
		if tok <= 0 {
			tok = store.EstimateTokens(m.Content)
		}
		regularEstTokens += int64(tok)
		for _, att := range attByMsgID[m.ID] {
			if ph := strings.TrimSpace(att.SummaryPlaceholder); ph != "" {
				regularEstTokens += int64(store.EstimateTokens(ph))
			}
		}
	}
	if openSeg != nil && strings.TrimSpace(openSeg.CompactionSummary) != "" {
		regularEstTokens += int64(store.EstimateTokens(openSeg.CompactionSummary))
	}
	return regularTurns, regularEstTokens
}

// Evaluate runs the three-layer L0 -> L1 -> L2 idle topic routing decision.
func (r *IdleTopicRouter) Evaluate(ctx stdctx.Context, in IdleRouteInput) (IdleRouteDecision, store.IdleTopicRoutingPolicyConfig) {
	policy := r.LoadPolicy(ctx)
	if !policy.Enabled {
		return IdleRouteDecision{Switch: false, Reason: "disabled"}, policy
	}
	if in.IsRetry {
		return IdleRouteDecision{Switch: false, Reason: "retry_skip"}, policy
	}
	if in.Unattended {
		return IdleRouteDecision{Switch: false, Reason: "l1_workflow_resume"}, policy
	}
	if in.OpenSegment == nil || len(in.ActiveHistory) == 0 {
		return IdleRouteDecision{Switch: false, Reason: "no_active_history"}, policy
	}

	now := r.now(in.Now)
	lastInteractiveAt, ok := resolveLastInteractiveAt(in.OpenSegment, in.ActiveHistory)
	if !ok {
		return IdleRouteDecision{Switch: false, Reason: "no_regular_interaction"}, policy
	}
	idleDuration := now.Sub(lastInteractiveAt)
	if idleDuration < 0 {
		idleDuration = 0
	}

	regularTurns, effectiveEstTokens := computeActiveVolume(in.OpenSegment, in.ActiveHistory, in.AttachmentsByMsgID)
	volumeQualified := in.OpenSegment.CompactedThroughSeq > 0 ||
		regularTurns >= policy.MinTurns ||
		effectiveEstTokens >= int64(policy.MinTokens)

	base := IdleRouteDecision{
		IdleDuration:    idleDuration,
		ActiveTurns:     regularTurns,
		ActiveEstTokens: effectiveEstTokens,
	}

	// --- L0: Time + Volume Gate (0ms, zero extra DB queries) ---
	minIdle := time.Duration(policy.IdleMinutes) * time.Minute
	if idleDuration < minIdle || !volumeQualified {
		base.Switch = false
		base.Reason = "l0_below_threshold"
		return base, policy
	}

	// --- L1: 0ms Deterministic Rule Short-Circuit Matrix ---
	// P1: Workflow / approval / ask_user_question / unattended resume state -> never split.
	if len(in.ConvergedQuestions) > 0 || in.HasPendingApprovals || in.Unattended {
		base.Switch = false
		base.Reason = "l1_workflow_resume"
		return base, policy
	}

	// P2: Explicit quote reply targeting a message inside the current open segment -> keep.
	if r.isQuoteInActiveSegment(ctx, in) {
		base.Switch = false
		base.Reason = "l1_quote_active_segment"
		return base, policy
	}

	// Strictly strip injected XML blocks & system note headers before L1/L2 (PM-720 / PM-737).
	pureText := memory.ExtractPureUserText(in.UserMessage.Content)
	isLongIdle := idleDuration >= time.Duration(policy.LongIdleHours)*time.Hour

	// P3: Pure attachment supplement (attachment/screenshot with empty text or brief attachment note).
	hasAttachment := len(in.CurrentAttachments) > 0 || in.HasEphemeralScreenshot
	isPureAttachment := hasAttachment && (pureText == "" || isAttachmentSupplementNote(pureText))
	if isPureAttachment {
		if !isLongIdle {
			base.Switch = false
			base.Reason = "l1_attachment_supplement"
			return base, policy
		}
		if pureText == "" {
			base.Switch = false
			base.Reason = "l1_attachment_supplement"
			return base, policy
		}
		// >= 24h with brief note -> ask L2 to confirm (conservative KEEP if no model/circuit/timeout).
		return r.evaluateL2(ctx, in, policy, pureText, base), policy
	}

	// P4: Clear referential / continuation / short follow-up signal.
	if hasReferentialOrContinuationSignal(pureText) {
		if !isLongIdle {
			base.Switch = false
			base.Reason = "l1_referential_continuation"
			return base, policy
		}
		// >= 24h with referential/continuation cue -> ask L2 to confirm (conservative KEEP on fallback).
		return r.evaluateL2(ctx, in, policy, pureText, base), policy
	}

	// P5: >= long_idle_hours (default 24h) without P1-P4 signals -> 0ms deterministic soft switch
	// (works even when dedicated decision_config and extract_model_id are both unconfigured).
	if isLongIdle {
		base.Switch = true
		base.Reason = "l1_long_idle_switch"
		r.logDecision(in, base, "")
		return base, policy
	}

	// P6: 30m–24h without P1-P4 signals -> L2 lightweight decision model.
	return r.evaluateL2(ctx, in, policy, pureText, base), policy
}

func (r *IdleTopicRouter) isQuoteInActiveSegment(ctx stdctx.Context, in IdleRouteInput) bool {
	if in.OpenSegment == nil || in.UserMessage.ReplyToMessageID == nil {
		return false
	}
	replyID := strings.TrimSpace(*in.UserMessage.ReplyToMessageID)
	if replyID == "" {
		return false
	}

	// Fast O(N) check against already-loaded activeHistory first.
	for _, m := range in.ActiveHistory {
		if m.ID == replyID {
			return true
		}
	}
	if r == nil || r.store == nil {
		return false
	}
	quoted, err := r.store.GetMessageByID(ctx, in.UserID, in.BotID, replyID)
	if err != nil {
		return false
	}
	if quoted.TopicSegmentID != nil && strings.TrimSpace(*quoted.TopicSegmentID) != "" {
		return strings.TrimSpace(*quoted.TopicSegmentID) == in.OpenSegment.ID
	}
	if quoted.Seq >= in.OpenSegment.StartSeq && (in.OpenSegment.EndSeq <= 0 || quoted.Seq <= in.OpenSegment.EndSeq) {
		return true
	}
	return false
}

func (r *IdleTopicRouter) evaluateL2(
	ctx stdctx.Context,
	in IdleRouteInput,
	policy store.IdleTopicRoutingPolicyConfig,
	pureText string,
	base IdleRouteDecision,
) IdleRouteDecision {
	if r == nil || r.router == nil {
		base.Switch = false
		base.Reason = "l2_unavailable"
		return base
	}

	// V2.15 Primary Path: dedicated decision_config (OpenAI Decisions / System One / Gemini Decisions).
	if decCfg, enabled, cfgErr := r.router.LoadDecisionConfig(ctx); enabled {
		return r.evaluateL2DedicatedDecision(ctx, in, policy, pureText, base, decCfg, cfgErr)
	}

	// V2.15 Fallback Path (ONLY when decision_config is disabled or incomplete):
	// explicit extract_model_id chat JSON classifier; NEVER falls back to main chat model.
	model, ok := r.resolveRoutingModel(ctx)
	if !ok {
		base.Switch = false
		base.Reason = "l2_no_decision_model"
		return base
	}

	modelKey := idleRouterModelKey(model)
	base.ModelKey = modelKey
	now := r.now(in.Now)
	if r.isCircuitOpen(ctx, modelKey, now) {
		base.Switch = false
		base.Reason = "l2_circuit_open"
		r.logDecision(in, base, "")
		return base
	}

	timeout := time.Duration(policy.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 1000 * time.Millisecond
	}
	threshold := policy.CircuitFailures
	if threshold <= 0 {
		threshold = 3
	}
	cooldown := time.Duration(policy.CircuitCooldownMinutes) * time.Minute
	if cooldown <= 0 {
		cooldown = 30 * time.Minute
	}

	if ctx.Err() != nil {
		base.Switch = false
		base.Reason = "l2_canceled"
		return base
	}

	userPrompt := buildIdleRouterUserPrompt(in.OpenSegment, in.ActiveHistory, in.AttachmentsByMsgID, pureText, in.CurrentAttachments, in.HasEphemeralScreenshot)
	zeroTemp := 0.0
	startAt := time.Now()
	callCtx, cancel := stdctx.WithTimeout(ctx, timeout)
	defer cancel()

	stream, err := r.router.Stream(callCtx, llm.StreamRequest{
		Model:           model,
		SystemPrefix:    idleTopicRouterSystemPrompt,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: userPrompt}},
		MaxTokens:       idleRouterMaxOutputTokens,
		Temperature:     &zeroTemp,
		DisableThinking: true,
	})
	if err != nil {
		base.LatencyMs = time.Since(startAt).Milliseconds()
		if ctx.Err() != nil {
			base.Switch = false
			base.Reason = "l2_canceled"
			return base
		}
		r.recordOutcome(ctx, modelKey, true, now, threshold, cooldown)
		_, category, _ := memory.ClassifyExtractError(err)
		if errors.Is(err, stdctx.DeadlineExceeded) || callCtx.Err() == stdctx.DeadlineExceeded {
			base.Reason = "l2_timeout"
		} else {
			base.Reason = "l2_error"
		}
		base.Switch = false
		r.logDecision(in, base, category)
		return base
	}

	var sb strings.Builder
	var u llm.TokenUsage
readLoop:
	for {
		select {
		case <-callCtx.Done():
			base.LatencyMs = time.Since(startAt).Milliseconds()
			go func(ch <-chan llm.StreamChunk) {
				for range ch {
				}
			}(stream)
			if ctx.Err() != nil {
				base.Switch = false
				base.Reason = "l2_canceled"
				return base
			}
			r.recordOutcome(ctx, modelKey, true, now, threshold, cooldown)
			base.Switch = false
			base.Reason = "l2_timeout"
			r.logDecision(in, base, "timeout")
			return base
		case chunk, ok := <-stream:
			if !ok {
				break readLoop
			}
			if chunk.Err != nil {
				base.LatencyMs = time.Since(startAt).Milliseconds()
				go func(ch <-chan llm.StreamChunk) {
					for range ch {
					}
				}(stream)
				if ctx.Err() != nil {
					base.Switch = false
					base.Reason = "l2_canceled"
					return base
				}
				r.recordOutcome(ctx, modelKey, true, now, threshold, cooldown)
				_, category, _ := memory.ClassifyExtractError(chunk.Err)
				if errors.Is(chunk.Err, stdctx.DeadlineExceeded) || callCtx.Err() == stdctx.DeadlineExceeded {
					base.Reason = "l2_timeout"
				} else {
					base.Reason = "l2_error"
				}
				base.Switch = false
				r.logDecision(in, base, category)
				return base
			}
			sb.WriteString(chunk.Delta)
			if chunk.Usage != nil {
				u = *chunk.Usage
			}
		}
	}

	base.LatencyMs = time.Since(startAt).Milliseconds()
	// Prioritize parent context cancellation over stream-close/parse-fallback/timeout so
	// select races on canceled requests never pollute the 30m circuit breaker.
	if ctx.Err() != nil {
		base.Switch = false
		base.Reason = "l2_canceled"
		return base
	}
	if callCtx.Err() == stdctx.DeadlineExceeded {
		r.recordOutcome(ctx, modelKey, true, now, threshold, cooldown)
		base.Switch = false
		base.Reason = "l2_timeout"
		r.logDecision(in, base, "timeout")
		return base
	}

	// Record usage asynchronously once the model responded (even if JSON parse fails).
	r.recordUsageAsync(ctx, in.UserID, in.BotID, in.UserMessage.ID, model, u)

	related, valid := parseIdleRouteResponse(sb.String())
	if !valid {
		r.recordOutcome(ctx, modelKey, true, now, threshold, cooldown)
		base.Switch = false
		base.Reason = "l2_parse_fallback"
		r.logDecision(in, base, "parse")
		return base
	}

	// Valid JSON returned within timeout -> clear circuit breaker streak immediately.
	r.recordOutcome(ctx, modelKey, false, now, threshold, cooldown)

	if !related {
		base.Switch = true
		base.Reason = "l2_unrelated"
	} else {
		base.Switch = false
		base.Reason = "l2_related"
	}
	r.logDecision(in, base, "")
	return base
}

type idleRouteJSONPayload struct {
	Related *bool `json:"related"`
}

func parseIdleRouteResponse(raw string) (related bool, valid bool) {
	cleaned := stripIdleRouteCodeFence(raw)
	if cleaned == "" {
		return true, false
	}
	var parsed idleRouteJSONPayload
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return true, false
	}
	if parsed.Related == nil {
		return true, false
	}
	return *parsed.Related, true
}

func stripIdleRouteCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}
	if start := strings.IndexByte(s, '{'); start >= 0 {
		if end := strings.LastIndexByte(s, '}'); end > start {
			return strings.TrimSpace(s[start : end+1])
		}
	}
	return s
}

func buildIdleRouterUserPrompt(
	openSeg *store.TopicSegment,
	activeHistory []store.Message,
	attByMsgID map[string][]store.Attachment,
	pureNewMsg string,
	currAtts []store.Attachment,
	hasEphemeralScreenshot bool,
) string {
	var sb strings.Builder

	// 1. Optional active segment summary (<= 300 tokens).
	if openSeg != nil {
		segSum := strings.TrimSpace(openSeg.PreheatedSummary)
		if segSum == "" {
			segSum = strings.TrimSpace(openSeg.CompactionSummary)
		}
		if segSum != "" {
			sb.WriteString("<active_segment_summary>\n")
			sb.WriteString(truncateToTokens(segSum, idleRouterSummaryMaxTokens))
			sb.WriteString("\n</active_segment_summary>\n\n")
		}
	}

	// 2. Last 2 regular interactive turns (up to 4 messages: max 2 user + 2 assistant), chronological.
	recent := collectRecentRegularMessages(activeHistory, 2, 4)
	if len(recent) > 0 {
		sb.WriteString("<recent_turns>\n")
		for _, m := range recent {
			line := formatSanitizedMessageForRouter(m, attByMsgID[m.ID], idleRouterTurnMaxRunes)
			if line == "" {
				continue
			}
			sb.WriteString(string(m.Role))
			sb.WriteString(": ")
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
		sb.WriteString("</recent_turns>\n\n")
	}

	// 3. New user message (pure text <= 400 runes + attachment placeholders only).
	sb.WriteString("<new_user_message>\n")
	newPart := truncateRunes(strings.TrimSpace(pureNewMsg), idleRouterNewMsgMaxRunes)
	attPH := formatAttachmentPlaceholders(currAtts, hasEphemeralScreenshot)
	switch {
	case newPart != "" && attPH != "":
		sb.WriteString(newPart)
		sb.WriteByte('\n')
		sb.WriteString(attPH)
	case newPart != "":
		sb.WriteString(newPart)
	case attPH != "":
		sb.WriteString(attPH)
	}
	sb.WriteString("\n</new_user_message>")
	return sb.String()
}

func collectRecentRegularMessages(history []store.Message, maxUserTurns, maxMsgs int) []store.Message {
	if len(history) == 0 || maxMsgs <= 0 {
		return nil
	}
	picked := make([]store.Message, 0, maxMsgs)
	userCount := 0
	for i := len(history) - 1; i >= 0 && len(picked) < maxMsgs; i-- {
		m := history[i]
		if !isRegularInteractiveMessage(m) {
			continue
		}
		if m.Role == protocol.MessageRoleUser {
			if userCount >= maxUserTurns {
				break
			}
			userCount++
		}
		picked = append(picked, m)
	}
	for i, j := 0, len(picked)-1; i < j; i, j = i+1, j-1 {
		picked[i], picked[j] = picked[j], picked[i]
	}
	return picked
}

func formatSanitizedMessageForRouter(m store.Message, atts []store.Attachment, maxRunes int) string {
	pure := memory.ExtractPureUserText(m.Content)
	if pure != "" {
		pure = truncateRunes(pure, maxRunes)
	}
	attPH := formatAttachmentPlaceholders(atts, false)
	if pure != "" && attPH != "" {
		return pure + " " + attPH
	}
	if pure != "" {
		return pure
	}
	return attPH
}

func formatAttachmentPlaceholders(atts []store.Attachment, hasEphemeralScreenshot bool) string {
	var parts []string
	for _, att := range atts {
		if ph := strings.TrimSpace(att.SummaryPlaceholder); ph != "" {
			parts = append(parts, ph)
		} else if name := strings.TrimSpace(att.Filename); name != "" {
			parts = append(parts, fmt.Sprintf("[Attachment: %s]", name))
		} else {
			parts = append(parts, "[Attachment]")
		}
	}
	if hasEphemeralScreenshot {
		parts = append(parts, "[Screenshot attached]")
	}
	return strings.Join(parts, " ")
}

func (r *IdleTopicRouter) evaluateL2DedicatedDecision(
	ctx stdctx.Context,
	in IdleRouteInput,
	policy store.IdleTopicRoutingPolicyConfig,
	pureText string,
	base IdleRouteDecision,
	decCfg llm.DecisionRuntimeConfig,
	cfgErr error,
) IdleRouteDecision {
	modelKey := llm.DecisionCircuitModelKey(decCfg.Protocol, decCfg.BaseURL, decCfg.ModelID)
	base.ModelKey = modelKey
	now := r.now(in.Now)

	// Strictly return 0ms conservative KEEP when circuit is open; NEVER fall back to extract_model_id or main model.
	if r.isCircuitOpen(ctx, modelKey, now) {
		base.Switch = false
		base.Reason = "l2_circuit_open"
		r.logDecision(in, base, "")
		return base
	}

	timeout := time.Duration(policy.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = llm.DefaultDecisionTimeout
	}
	threshold := policy.CircuitFailures
	if threshold <= 0 {
		threshold = 3
	}
	cooldown := time.Duration(policy.CircuitCooldownMinutes) * time.Minute
	if cooldown <= 0 {
		cooldown = 30 * time.Minute
	}

	if cfgErr != nil {
		r.recordOutcome(ctx, modelKey, true, now, threshold, cooldown)
		base.Switch = false
		base.Reason = "l2_error"
		r.logDecision(in, base, "config_decrypt")
		return base
	}

	if ctx.Err() != nil {
		base.Switch = false
		base.Reason = "l2_canceled"
		return base
	}

	userPrompt := buildIdleRouterUserPrompt(in.OpenSegment, in.ActiveHistory, in.AttachmentsByMsgID, pureText, in.CurrentAttachments, in.HasEphemeralScreenshot)
	structuredState := buildIdleRouterStructuredState(in.OpenSegment, in.ActiveHistory, in.AttachmentsByMsgID, pureText, in.CurrentAttachments, in.HasEphemeralScreenshot)

	startAt := time.Now()
	callCtx, cancel := stdctx.WithTimeout(ctx, timeout)
	defer cancel()

	resp, err := r.router.Decide(callCtx, llm.DecisionRequest{
		Config:         decCfg,
		InputText:      userPrompt,
		StructuredData: structuredState,
		Questions: []llm.DecisionQuestion{
			{
				Name:             "related",
				Type:             llm.DecisionQuestionBinary,
				Instructions:     "Determine whether the new user message continues or relates to the active conversation context.",
				TrueDescription:  "The new user message continues the same topic or task, refers to prior context/entities/attachments, asks a follow-up, or is ambiguous/uncertain.",
				FalseDescription: "The new user message clearly starts a completely new and unrelated topic or task.",
			},
		},
	})
	base.LatencyMs = time.Since(startAt).Milliseconds()
	if err != nil {
		if ctx.Err() != nil {
			base.Switch = false
			base.Reason = "l2_canceled"
			return base
		}
		// Intentionally count DecisionErrValidation alongside transport/upstream errors toward
		// the circuit breaker so a broken configuration stops failing on every turn until fixed.
		r.recordOutcome(ctx, modelKey, true, now, threshold, cooldown)
		var decErr *llm.DecisionError
		category := "error"
		if errors.As(err, &decErr) {
			category = string(decErr.Kind)
			switch decErr.Kind {
			case llm.DecisionErrTimeout:
				base.Reason = "l2_timeout"
			case llm.DecisionErrParse:
				base.Reason = "l2_parse_fallback"
			default:
				base.Reason = "l2_error"
			}
		} else if errors.Is(err, stdctx.DeadlineExceeded) || callCtx.Err() == stdctx.DeadlineExceeded {
			base.Reason = "l2_timeout"
			category = "timeout"
		} else {
			base.Reason = "l2_error"
		}
		base.Switch = false
		r.logDecision(in, base, category)
		return base
	}

	if ctx.Err() != nil {
		base.Switch = false
		base.Reason = "l2_canceled"
		return base
	}

	// Record input-only usage asynchronously (output_tokens = 0, cache_read deduplicated).
	r.recordDecisionUsageAsync(ctx, in.UserID, in.BotID, in.UserMessage.ID, decCfg, resp.Usage)

	ans, ok := resp.Answers["related"]
	if !ok {
		r.recordOutcome(ctx, modelKey, true, now, threshold, cooldown)
		base.Switch = false
		base.Reason = "l2_parse_fallback"
		r.logDecision(in, base, "parse")
		return base
	}

	// Guardrail G4: safety refusals / Gemini blocks MUST conservatively KEEP and MUST NEVER increment circuit breaker failures.
	if ans.RefusedOrBlocked {
		base.Switch = false
		base.Reason = "l2_decision_refused"
		r.logDecision(in, base, ans.RefusalReason)
		return base
	}

	// Valid finite probability returned -> clear any prior failure streak immediately.
	r.recordOutcome(ctx, modelKey, false, now, threshold, cooldown)

	relThreshold := policy.DecisionRelatedThreshold
	if relThreshold <= 0 {
		relThreshold = 0.50
	}
	if ans.TrueProbability >= relThreshold {
		base.Switch = false
		base.Reason = "l2_decision_related"
	} else {
		base.Switch = true
		base.Reason = "l2_decision_unrelated"
	}
	r.logDecision(in, base, "")
	return base
}

func buildIdleRouterStructuredState(
	openSeg *store.TopicSegment,
	activeHistory []store.Message,
	attByMsgID map[string][]store.Attachment,
	pureNewMsg string,
	currAtts []store.Attachment,
	hasEphemeralScreenshot bool,
) map[string]any {
	state := make(map[string]any, 3)
	if openSeg != nil {
		segSum := strings.TrimSpace(openSeg.PreheatedSummary)
		if segSum == "" {
			segSum = strings.TrimSpace(openSeg.CompactionSummary)
		}
		if segSum != "" {
			state["active_segment_summary"] = truncateToTokens(segSum, idleRouterSummaryMaxTokens)
		}
	}
	recent := collectRecentRegularMessages(activeHistory, 2, 4)
	if len(recent) > 0 {
		turns := make([]map[string]string, 0, len(recent))
		for _, m := range recent {
			line := formatSanitizedMessageForRouter(m, attByMsgID[m.ID], idleRouterTurnMaxRunes)
			if line == "" {
				continue
			}
			turns = append(turns, map[string]string{
				"role":    string(m.Role),
				"content": line,
			})
		}
		if len(turns) > 0 {
			state["recent_turns"] = turns
		}
	}
	newPart := truncateRunes(strings.TrimSpace(pureNewMsg), idleRouterNewMsgMaxRunes)
	attPH := formatAttachmentPlaceholders(currAtts, hasEphemeralScreenshot)
	newMsg := newPart
	if newPart != "" && attPH != "" {
		newMsg = newPart + "\n" + attPH
	} else if newMsg == "" {
		newMsg = attPH
	}
	state["new_user_message"] = newMsg
	return state
}

func (r *IdleTopicRouter) resolveRoutingModel(ctx stdctx.Context) (store.Model, bool) {
	if r == nil || r.store == nil {
		return store.Model{}, false
	}
	// V2.15 fallback when dedicated decision_config is disabled:
	// explicit extract_model_id (compat: memory_extract_model) -> 0ms skip, NEVER main model.
	return store.ResolveExplicitExtractModel(ctx, r.store)
}

func (r *IdleTopicRouter) isCircuitOpen(ctx stdctx.Context, modelKey string, now time.Time) bool {
	r.mu.Lock()
	cache := r.cache
	local := r.breakers[modelKey]
	var localOpen bool
	if local != nil {
		if !local.OpenUntil.IsZero() && !now.Before(local.OpenUntil) {
			// Cooldown expired: clear stale failure streak so post-cooldown recovery
			// requires a full threshold of consecutive failures (parity with Redis TTL).
			delete(r.breakers, modelKey)
		} else if now.Before(local.OpenUntil) {
			localOpen = true
		}
	}
	r.mu.Unlock()

	if cache != nil {
		raw, ok, err := cache.GetKV(ctx, IdleTopicRouterCircuitKey(modelKey))
		if err == nil {
			if !ok || len(raw) == 0 {
				// Absent/expired/admin-cleared in shared StateCache -> clear local mirror.
				r.mu.Lock()
				delete(r.breakers, modelKey)
				r.mu.Unlock()
				return false
			}
			var remote idleRouterBreakerState
			if json.Unmarshal(raw, &remote) == nil {
				if !remote.OpenUntil.IsZero() && !now.Before(remote.OpenUntil) {
					r.mu.Lock()
					delete(r.breakers, modelKey)
					r.mu.Unlock()
					return false
				}
				open := now.Before(remote.OpenUntil)
				cp := remote
				r.mu.Lock()
				r.putBreakerLocked(modelKey, &cp)
				r.mu.Unlock()
				return open
			}
		}
	}
	return localOpen
}

func (r *IdleTopicRouter) recordOutcome(ctx stdctx.Context, modelKey string, failed bool, now time.Time, threshold int, cooldown time.Duration) {
	r.mu.Lock()
	cache := r.cache
	if !failed {
		delete(r.breakers, modelKey)
		r.mu.Unlock()
		if cache != nil {
			_ = cache.DeleteKV(stdctx.WithoutCancel(ctx), IdleTopicRouterCircuitKey(modelKey))
		}
		return
	}

	st := r.breakers[modelKey]
	if st != nil && !st.OpenUntil.IsZero() && !now.Before(st.OpenUntil) {
		// Previous cooldown has expired; start a fresh failure streak from 0.
		st.Failures = 0
		st.OpenUntil = time.Time{}
	}
	if st == nil {
		st = &idleRouterBreakerState{}
		r.putBreakerLocked(modelKey, st)
	}
	st.Failures++
	openedNow := false
	if st.Failures >= threshold {
		st.OpenUntil = now.Add(cooldown)
		openedNow = true
	}
	snap := *st
	r.mu.Unlock()

	if cache != nil {
		if raw, err := json.Marshal(snap); err == nil {
			_ = cache.SetKV(stdctx.WithoutCancel(ctx), IdleTopicRouterCircuitKey(modelKey), raw, cooldown)
		}
	}
	if openedNow {
		slog.Warn("idle_topic_router_circuit_opened",
			"model_key", modelKey,
			"failures", snap.Failures,
			"cooldown_minutes", int(cooldown.Minutes()),
		)
	}
}

func (r *IdleTopicRouter) putBreakerLocked(key string, st *idleRouterBreakerState) {
	if _, exists := r.breakers[key]; !exists && len(r.breakers) >= idleRouterBreakerMaxEntries {
		for k := range r.breakers {
			delete(r.breakers, k)
			break
		}
	}
	r.breakers[key] = st
}

func (r *IdleTopicRouter) recordUsageAsync(ctx stdctx.Context, userID, botID, msgID string, model store.Model, u llm.TokenUsage) {
	r.mu.Lock()
	usageSvc := r.usageSvc
	r.mu.Unlock()
	if usageSvc == nil || strings.TrimSpace(userID) == "" {
		return
	}
	if u.InputTokens == 0 && u.OutputTokens == 0 && u.CacheReadTokens == 0 && u.CacheWriteTokens == 0 {
		return
	}
	var botIDPtr *string
	if strings.TrimSpace(botID) != "" {
		b := strings.TrimSpace(botID)
		botIDPtr = &b
	}
	var msgIDPtr *string
	if strings.TrimSpace(msgID) != "" {
		m := strings.TrimSpace(msgID)
		msgIDPtr = &m
	}
	var modelIDPtr *string
	if strings.TrimSpace(model.ID) != "" {
		mid := strings.TrimSpace(model.ID)
		modelIDPtr = &mid
	}
	bgCtx := stdctx.WithoutCancel(ctx)
	go func() {
		uCtx, cancel := stdctx.WithTimeout(bgCtx, idleRouterUsageRecordTimeout)
		defer cancel()
		_, _ = usageSvc.RecordUsage(uCtx, usage.RecordInput{
			UserID:           userID,
			BotID:            botIDPtr,
			MessageID:        msgIDPtr,
			CallType:         store.CallTypeTopicRouting,
			ModelID:          modelIDPtr,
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
	}()
}

func (r *IdleTopicRouter) recordDecisionUsageAsync(
	ctx stdctx.Context,
	userID, botID, msgID string,
	cfg llm.DecisionRuntimeConfig,
	u llm.DecisionUsage,
) {
	r.mu.Lock()
	usageSvc := r.usageSvc
	r.mu.Unlock()
	if usageSvc == nil || strings.TrimSpace(userID) == "" {
		return
	}
	totalIn := u.InputTokens
	if totalIn <= 0 {
		return
	}
	cacheRead := u.CachedInputTokens
	if cacheRead < 0 {
		cacheRead = 0
	}
	if cacheRead > totalIn {
		cacheRead = totalIn
	}
	nonCachedIn := totalIn - cacheRead

	var botIDPtr *string
	if strings.TrimSpace(botID) != "" {
		b := strings.TrimSpace(botID)
		botIDPtr = &b
	}
	var msgIDPtr *string
	if strings.TrimSpace(msgID) != "" {
		m := strings.TrimSpace(msgID)
		msgIDPtr = &m
	}
	modelName := strings.TrimSpace(cfg.DisplayName)
	if modelName == "" {
		modelName = strings.TrimSpace(cfg.ModelID)
	}
	priceIn := cfg.PriceInputMicros
	if priceIn < 0 {
		priceIn = 0
	}
	bgCtx := stdctx.WithoutCancel(ctx)
	go func() {
		uCtx, cancel := stdctx.WithTimeout(bgCtx, idleRouterUsageRecordTimeout)
		defer cancel()
		_, _ = usageSvc.RecordUsage(uCtx, usage.RecordInput{
			UserID:           userID,
			BotID:            botIDPtr,
			MessageID:        msgIDPtr,
			CallType:         store.CallTypeTopicRouting,
			ModelID:          nil,
			Provider:         string(cfg.Protocol),
			ModelName:        modelName,
			InputTokens:      nonCachedIn,
			CacheWriteTokens: 0,
			CacheReadTokens:  cacheRead,
			OutputTokens:     0,
			PriceSnapshot: &usage.PriceSnapshot{
				InputMicros:      priceIn,
				CacheWriteMicros: 0,
				CacheReadMicros:  priceIn,
				OutputMicros:     0,
			},
		})
	}()
}

// logDecision emits strictly sanitized metadata ONLY (zero user text, zero summary text,
// zero API keys, zero raw provider errors).
func (r *IdleTopicRouter) logDecision(in IdleRouteInput, d IdleRouteDecision, errorCategory string) {
	decisionLabel := "keep"
	if d.Switch {
		decisionLabel = "switch"
	}
	segID := ""
	if in.OpenSegment != nil {
		segID = in.OpenSegment.ID
	}
	attrs := []any{
		"user_id", in.UserID,
		"bot_id", in.BotID,
		"segment_id", segID,
		"decision", decisionLabel,
		"reason", d.Reason,
		"idle_seconds", int64(d.IdleDuration.Seconds()),
		"active_turns", d.ActiveTurns,
		"active_est_tokens", d.ActiveEstTokens,
		"latency_ms", d.LatencyMs,
		"model_key", d.ModelKey,
	}
	if errorCategory != "" {
		attrs = append(attrs, "error_category", errorCategory)
		slog.Warn("idle_topic_router_decision", attrs...)
		return
	}
	slog.Info("idle_topic_router_decision", attrs...)
}

// --- L1-P3 & L1-P4 Rule Dictionaries (low false-positive CN/EN cues) ---

var attachmentSupplementPhraseSet = map[string]struct{}{
	"看看这个":       {},
	"看下这个":       {},
	"看看":         {},
	"看下":         {},
	"图来了":        {},
	"图片来了":       {},
	"截图来了":       {},
	"附件在这":       {},
	"附件在这里":      {},
	"附件来了":       {},
	"补一张图":       {},
	"补张图":        {},
	"补个图":        {},
	"发你了":        {},
	"发给你了":       {},
	"你看这个":       {},
	"帮我看看":       {},
	"帮看看":        {},
	"请看":         {},
	"见附件":        {},
	"看图":         {},
	"see attached": {},
	"here it is":   {},
	"check this":   {},
	"look at this": {},
	"attached":     {},
	"screenshot":   {},
	"here you go":  {},
	"take a look":  {},
}

func isAttachmentSupplementNote(pureText string) bool {
	cleaned := strings.ToLower(strings.TrimSpace(pureText))
	cleaned = strings.TrimRight(cleaned, "?!.,。？！，…~、:：")
	if cleaned == "" {
		return true
	}
	if utf8.RuneCountInString(cleaned) > 12 {
		return false
	}
	if _, ok := attachmentSupplementPhraseSet[cleaned]; ok {
		return true
	}
	for phrase := range attachmentSupplementPhraseSet {
		if utf8.RuneCountInString(phrase) >= 2 && strings.HasPrefix(cleaned, phrase) {
			return true
		}
	}
	return false
}

// Group 1: Extended short follow-up whitelist (exact match, plus prefix + <=4 runes for multi-rune cues).
var idleShortFollowUpExactSet = map[string]struct{}{
	"好":  {},
	"行":  {},
	"可以": {},
	"确认": {},
	"算了": {},
	"不对": {},
}

var idleShortFollowUpPhraseSet = map[string]struct{}{
	"继续":          {},
	"接着":          {},
	"接着说":         {},
	"接着聊":         {},
	"展开":          {},
	"展开说说":        {},
	"展开讲讲":        {},
	"详细说说":        {},
	"详细讲讲":        {},
	"细说":          {},
	"为什么":         {},
	"为啥":          {},
	"怎么说":         {},
	"还有呢":         {},
	"然后呢":         {},
	"后来呢":         {},
	"具体一点":        {},
	"举个例子":        {},
	"再想想":         {},
	"换个思路":        {},
	"不对":          {},
	"不是这个":        {},
	"重来":          {},
	"再试一次":        {},
	"改一下":         {},
	"修一下":         {},
	"优化一下":        {},
	"简化一下":        {},
	"翻译一下":        {},
	"总结一下":        {},
	"好的":          {},
	"执行吧":         {},
	"不用了":         {},
	"continue":    {},
	"go on":       {},
	"keep going":  {},
	"why":         {},
	"more":        {},
	"tell me more": {},
	"elaborate":   {},
	"details":     {},
	"explain":     {},
	"example":     {},
	"try again":   {},
	"fix it":      {},
	"fix that":    {},
	"wrong":       {},
	"not quite":   {},
	"and then":    {},
	"what else":   {},
}

// Group 2A: High-confidence CN referential cues (any sentence length).
var cnStrongReferentialCues = []string{
	"上面那个", "上面的", "上文", "前面说的", "前面那个", "前面提的",
	"刚刚那个", "刚才那个", "刚才说的", "上次那个", "昨天那个", "之前那个", "之前说的",
	"刚才那", "上面那", "前面那",
	"这个方案", "这套方案", "那个方案", "那段代码", "那个报错", "那个问题", "那个文件", "那个文档",
	"这个报错", "这段代码",
}

// Group 2B: CN continuation/edit verbs (only at sentence start OR total runes <= 40).
var cnContinuationVerbs = []string{
	"接着", "继续", "顺着", "基于上面", "按刚才", "按之前",
	"改一下", "调整一下", "补充一下", "不对，", "不对,", "不是，", "不是,", "再帮我改",
}

// Group 3: High-confidence EN referential/continuation patterns with strict word boundaries.
var reENReferentialContinuation = regexp.MustCompile(
	`(?i)\b(?:above|earlier|previous(?:ly)?|last time|that one|the one we|what we discussed|same (?:topic|issue|file|plan|code)|as mentioned|follow(?:ing)? up|building on|continue (?:with|from)|fix (?:it|that|this)|change (?:it|that)|update (?:it|that)|about (?:it|that))\b`,
)

func hasReferentialOrContinuationSignal(pureText string) bool {
	trimmed := strings.TrimSpace(pureText)
	if trimmed == "" {
		return false
	}

	cleaned := strings.ToLower(strings.TrimRight(trimmed, "?!.,。？！，…~、:："))
	if cleaned == "" {
		return false
	}
	runeLen := utf8.RuneCountInString(cleaned)

	// Group 1: Short follow-up exact / bounded prefix match.
	if _, ok := idleShortFollowUpExactSet[cleaned]; ok {
		return true
	}
	if _, ok := idleShortFollowUpPhraseSet[cleaned]; ok {
		return true
	}
	for phrase := range idleShortFollowUpPhraseSet {
		pRunes := utf8.RuneCountInString(phrase)
		if !strings.HasPrefix(cleaned, phrase) || runeLen > pRunes+4 {
			continue
		}
		// For ASCII English phrases, require a word boundary after the prefix so
		// e.g. "moreover" or "explainable" doesn't falsely match "more"/"explain".
		if isASCIIOnly(phrase) && len(cleaned) > len(phrase) {
			next := cleaned[len(phrase)]
			if (next >= 'a' && next <= 'z') || (next >= '0' && next <= '9') {
				continue
			}
		}
		return true
	}

	// Group 2A: Strong CN referential cues (any length).
	for _, cue := range cnStrongReferentialCues {
		if strings.Contains(trimmed, cue) {
			return true
		}
	}

	// Group 2B: CN continuation/edit verbs (prefix OR short sentence <= 40 runes).
	origRunes := utf8.RuneCountInString(trimmed)
	for _, verb := range cnContinuationVerbs {
		if strings.HasPrefix(trimmed, verb) {
			return true
		}
		if origRunes <= 40 && strings.Contains(trimmed, verb) {
			return true
		}
	}

	// Group 3: High-confidence EN referential/continuation cues.
	if reENReferentialContinuation.MatchString(trimmed) {
		return true
	}

	return false
}

func isASCIIOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 128 {
			return false
		}
	}
	return true
}

// --- 0ms Carryover Summary Resolution (Strictly Zero LLM Calls) ---

// ResolveCarryoverSummary synchronously produces a <= maxTokens carryover summary
// in 0ms without invoking any LLM, following the 3-level V2.9 priority chain:
//   1. oldSeg.PreheatedSummary (+ optional 1-line deterministic tail if newer regular messages exist)
//   2. oldSeg.CompactionSummary
//   3. Pure-Go deterministic fallback (last 2 regular turns via ExtractPureUserText +
//      SummaryPlaceholder + summaryutil active todos & identifiers).
func ResolveCarryoverSummary(
	oldSeg *store.TopicSegment,
	activeHistory []store.Message,
	attByMsgID map[string][]store.Attachment,
	maxTokens int,
) (summary string, source string) {
	return ResolveCarryoverSummaryWithTimezone(oldSeg, activeHistory, attByMsgID, "", maxTokens)
}

// ResolveCarryoverSummaryWithTimezone behaves identically to ResolveCarryoverSummary while
// formatting deterministic fallback [msg:...] pointer timestamps in the user's configured IANA
// timezone activeTZ (defaulting to Asia/Shanghai when empty or invalid).
func ResolveCarryoverSummaryWithTimezone(
	oldSeg *store.TopicSegment,
	activeHistory []store.Message,
	attByMsgID map[string][]store.Attachment,
	activeTZ string,
	maxTokens int,
) (summary string, source string) {
	if maxTokens <= 0 {
		maxTokens = PrevSummaryMaxTokens
	}

	// Priority 1: Background preheated rolling summary.
	if oldSeg != nil && strings.TrimSpace(oldSeg.PreheatedSummary) != "" {
		base := truncateToTokens(strings.TrimSpace(oldSeg.PreheatedSummary), maxTokens)
		// If newer regular user messages arrived after preheated_through_seq and budget permits (>= 40 tokens),
		// append a concise 1-line deterministic note from the latest regular user turn.
		remaining := maxTokens - store.EstimateTokens(base)
		if remaining >= 40 {
			for i := len(activeHistory) - 1; i >= 0; i-- {
				m := activeHistory[i]
				if m.Role == protocol.MessageRoleUser && isRegularInteractiveMessage(m) && m.Seq > oldSeg.PreheatedThroughSeq {
					tail := formatSanitizedMessageForRouter(m, attByMsgID[m.ID], 120)
					if tail != "" {
						const prefix = "\nLatest user note: "
						avail := remaining - store.EstimateTokens(prefix)
						if avail >= 16 {
							note := truncateToTokens(tail, avail)
							if note != "" {
								base = truncateToTokens(base+prefix+note, maxTokens)
							}
						}
					}
					break
				}
			}
		}
		return base, "preheated"
	}

	// Priority 2: Existing V2.7/V2.14 Checkpoint Compaction summary (compressed to compact 4-line if structured).
	if oldSeg != nil && strings.TrimSpace(oldSeg.CompactionSummary) != "" {
		return CompressCheckpointToCompactFourLines(oldSeg.CompactionSummary, maxTokens), "checkpoint_compaction"
	}

	// Priority 3: Pure-Go deterministic compact 4-line fallback with real [msg:...]/[att:...] pointers.
	return buildDeterministicCarryoverSummary(activeHistory, attByMsgID, activeTZ, maxTokens), "deterministic_fallback"
}

func buildDeterministicCarryoverSummary(
	history []store.Message,
	attByMsgID map[string][]store.Attachment,
	activeTZ string,
	maxTokens int,
) string {
	if maxTokens <= 0 {
		maxTokens = PrevSummaryMaxTokens
	}
	recent := collectRecentRegularMessages(history, 2, 4)
	if len(recent) == 0 {
		return ""
	}

	var latestTodos []protocol.TodoItemDTO
	for i := len(history) - 1; i >= 0; i-- {
		if !isRegularInteractiveMessage(history[i]) {
			continue
		}
		if len(history[i].TodoItems) > 0 {
			latestTodos = history[i].TodoItems
			break
		}
	}

	var rawCorpus strings.Builder
	for _, m := range recent {
		if line := formatSanitizedMessageForRouter(m, attByMsgID[m.ID], 160); line != "" {
			rawCorpus.WriteString(StripAllSummaryPointers(line))
			rawCorpus.WriteByte('\n')
		}
	}
	ids := summaryutil.ExtractIdentifiers(rawCorpus.String())
	return BuildDeterministicFourLineSummary(recent, attByMsgID, activeTZ, latestTodos, ids, maxTokens)
}
