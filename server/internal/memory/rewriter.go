package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	RewriteCircuitRedisPrefix = "fairy:mem_rewrite_cb:"
	rewriteBreakerMaxEntries  = 256
	rewriteMaxOutputTokens    = 192
	rewriteMaxSubqueries      = 3
	rewriteMaxKeywords        = 5
)

var (
	// Fairy injected XML/system blocks that MUST be stripped before query rewriting,
	// history intent detection, or lexical/vector retrieval (prevents PM-720 / PM-723).
	fairyInjectedXMLTags = []string{
		"hot_memories",
		"memory_update",
		"procedural_update",
		"relevant_memories",
		"available_capabilities",
		"prev_topic_summary",
		"tools_to_load",
		"time_anchor",
		"approval_updates",
		"pending_approvals",
		"answered_questions",
		"retrieved_context",
		"ephemeral_context",
		"user_attachment",
		"context_summary",
		"tool_output",
		"tool_result",
	}

	reFencedCodeBlock = regexp.MustCompile("(?s)```[^`]*```")

	systemNoteLinePrefixes = []string{
		"[message sent-at:",
		"[sent on ",
		"[sent_date=",
		"[消息发送于",
		"[this message arrived while you were busy",
		"[scheduled routine trigger]",
		"[quoted message anchor]",
		"[tool output:",
		"[tool result:",
	}

	reHasURL      = regexp.MustCompile(`(?i)https?://\S+`)
	reHasFilePath = regexp.MustCompile(`(?:^|\s)(?:/[a-zA-Z0-9._-]+(?:/[a-zA-Z0-9._-]+)+|\./[a-zA-Z0-9._/-]+|[a-zA-Z0-9_-]+/[a-zA-Z0-9._-]+/[a-zA-Z0-9._/-]+)`)
	reHasStack    = regexp.MustCompile(`(?i)(?:\bpanic:|\btraceback\b|\bgoroutine\s+\d+\b|\bat\s+line\s+\d+\b)`)

	cnRewriteReferentialCues = []string{
		"那个", "那件", "那次", "上次", "之前说的", "前面提的", "刚才那个",
		"这套方案", "这个方案", "那家", "那个人", "那位", "这件事", "那个事",
	}
	cnRewritePronounCues = []string{
		"他", "她", "它", "他们", "她们",
	}
	cnRewriteVagueProfileCues = []string{
		"进展怎么样", "后来呢", "怎么定来着", "我叫什么", "介绍一下我",
		"你记得我什么", "我之前怎么说的", "关于我", "我是谁", "了解我", "记得我吗",
		"怎么样了", "结果呢", "后续呢",
	}

	reENRewriteReferential = regexp.MustCompile(`(?i)\b(?:that one|the one|last time|earlier|what we discussed|that thing|about it|about that|about them|this plan|that plan)\b`)
	reENRewritePronoun     = regexp.MustCompile(`(?i)\b(?:it|that|those|they|them|he|she|his|her)\b`)
	reENRewriteProfile     = regexp.MustCompile(`(?i)\b(?:what do you know about me|how did it go|what'?s my job|who am i|tell me about me|how is it going|any update)\b`)

	// Strict anchor patterns for PM-694 proper-noun / code / version / date preservation guard.
	reISODateAnchor   = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	reVersionAnchor   = regexp.MustCompile(`(?i)\bv?\d+\.\d+(?:\.\d+)?\b`)
	reErrorCodeAnchor = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,}(?:_[A-Z0-9]+)+\b`)
	reSnakeCodeAnchor = regexp.MustCompile(`\b[a-z][a-z0-9]*(?:_[a-z0-9]+)+\b`)
	reCamelCodeAnchor = regexp.MustCompile(`\b(?:[A-Z][a-z0-9]+){2,}\b`)
)

// ExtractPureUserText strips Fairy-injected XML context blocks, fenced code dumps,
// and system note headers while preserving user-written text, dates, time ranges,
// inline code identifiers, and bracketed user prefixes (e.g. "[紧急] 3月2日...").
func ExtractPureUserText(raw string) string {
	return extractPureUserText(raw, true)
}

// ExtractPureUserTextKeepCodeBlocks strips Fairy-injected XML context blocks and
// system note headers like ExtractPureUserText, while preserving Markdown fenced code
// blocks (```...```) so downstream classifiers (such as V2.14 Class B local transform
// detection) can inspect fenced payloads without re-introducing injected XML context.
func ExtractPureUserTextKeepCodeBlocks(raw string) string {
	return extractPureUserText(raw, false)
}

func extractPureUserText(raw string, stripCodeBlocks bool) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}

	// 1. Strip Fairy-injected XML blocks (including optional attributes).
	for _, tag := range fairyInjectedXMLTags {
		text = stripXMLTagBlocks(text, tag)
	}

	// 2. Optionally strip fenced code blocks so pasted tool outputs/code dumps never pollute retrieval queries.
	if stripCodeBlocks {
		text = reFencedCodeBlock.ReplaceAllString(text, "\n")
	}

	// 3. Filter out known system note lines while keeping user-written brackets intact.
	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	prevBlank := false
	inFence := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !stripCodeBlocks && strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			kept = append(kept, trimmed)
			prevBlank = false
			continue
		}
		if trimmed == "" {
			if len(kept) > 0 && !prevBlank {
				kept = append(kept, "")
				prevBlank = true
			}
			continue
		}
		if !inFence {
			lower := strings.ToLower(trimmed)
			if isSystemNoteLine(lower) {
				continue
			}
		}
		kept = append(kept, trimmed)
		prevBlank = false
	}

	for len(kept) > 0 && kept[len(kept)-1] == "" {
		kept = kept[:len(kept)-1]
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

func isSystemNoteLine(lowerTrimmed string) bool {
	for _, pfx := range systemNoteLinePrefixes {
		if strings.HasPrefix(lowerTrimmed, pfx) {
			return true
		}
	}
	return false
}

func stripXMLTagBlocks(text, tagName string) string {
	if text == "" || tagName == "" {
		return text
	}
	lowerText := strings.ToLower(text)
	openPrefix := "<" + strings.ToLower(tagName)
	closeTag := "</" + strings.ToLower(tagName) + ">"

	var sb strings.Builder
	sb.Grow(len(text))
	pos := 0
	for pos < len(text) {
		idx := strings.Index(lowerText[pos:], openPrefix)
		if idx < 0 {
			sb.WriteString(text[pos:])
			break
		}
		start := pos + idx
		afterName := start + len(openPrefix)
		if afterName >= len(text) {
			sb.WriteString(text[pos:])
			break
		}
		ch := text[afterName]
		if ch != '>' && ch != ' ' && ch != '\t' && ch != '\n' && ch != '\r' && ch != '/' {
			sb.WriteString(text[pos:afterName])
			pos = afterName
			continue
		}
		// Find end of opening tag.
		openEndRel := strings.IndexByte(text[afterName:], '>')
		if openEndRel < 0 {
			sb.WriteString(text[pos:])
			break
		}
		openEnd := afterName + openEndRel + 1
		// Self-closing tag <tag .../>
		if text[openEnd-2] == '/' {
			sb.WriteString(text[pos:start])
			sb.WriteByte('\n')
			pos = openEnd
			continue
		}
		closeIdx := strings.Index(lowerText[openEnd:], closeTag)
		if closeIdx < 0 {
			// Unclosed injected block: drop from opening tag to end to avoid leaking injected payload.
			sb.WriteString(text[pos:start])
			break
		}
		sb.WriteString(text[pos:start])
		sb.WriteByte('\n')
		pos = openEnd + closeIdx + len(closeTag)
	}
	return sb.String()
}

// NeedsQueryRewrite decides in <0.5ms whether a user query benefits from lightweight
// same-language query rewriting. Direct factual queries and queries with exact technical
// anchors (URLs, paths, stack traces, code blocks) skip rewriting at 0ms.
func NeedsQueryRewrite(pureQuery string, hasRecentHistory bool) bool {
	q := strings.TrimSpace(pureQuery)
	if q == "" {
		return false
	}
	runeLen := utf8.RuneCountInString(q)
	if runeLen < 2 {
		return false
	}
	// Exact high-specificity technical anchors -> skip at 0ms.
	if strings.Contains(q, "```") || reHasURL.MatchString(q) || reHasFilePath.MatchString(q) || reHasStack.MatchString(q) {
		return false
	}

	// 1. Explicit referential / anaphora cues.
	for _, cue := range cnRewriteReferentialCues {
		if strings.Contains(q, cue) {
			return true
		}
	}
	if reENRewriteReferential.MatchString(q) {
		return true
	}

	// 2. Short vague follow-ups or broad self-profile queries.
	if runeLen <= 20 {
		for _, cue := range cnRewriteVagueProfileCues {
			if strings.Contains(q, cue) {
				return true
			}
		}
	}
	if reENRewriteProfile.MatchString(q) {
		return true
	}

	// 3. Pronouns when recent conversation context exists.
	if hasRecentHistory {
		for _, p := range cnRewritePronounCues {
			if strings.Contains(q, p) {
				return true
			}
		}
		if reENRewritePronoun.MatchString(q) {
			return true
		}
	}

	// 4. Colloquial history/evolution recall queries without dense technical anchors.
	if DetectHistoryRecallIntent(q) && len(extractStrictAnchors(q)) == 0 {
		return true
	}

	// Direct short or complete factual queries skip at 0ms.
	return false
}

// ShouldRewriteQuery is a convenience alias for NeedsQueryRewrite.
func ShouldRewriteQuery(pureQuery string, hasRecentHistory bool) bool {
	return NeedsQueryRewrite(pureQuery, hasRecentHistory)
}

// RewriteTurn represents a single cleaned recent conversation turn provided for pronoun resolution.
type RewriteTurn struct {
	Role    string
	Content string
}

// RewriteInput configures a single on-demand same-language query rewrite call.
type RewriteInput struct {
	UserID            string
	BotID             *string
	RawUserText       string
	RecentTurns       []RewriteTurn // Raw recent turns; always cleaned via ExtractPureUserText.
	TimeClues         []store.TimeClueDTO
	FallbackMainModel *store.Model // Deprecated (V2.12): retained as a no-op field; QueryRewriter NEVER falls back to the main chat model.
}

// RewriteResult holds the sanitized primary query, 1-3 same-language subqueries, and 0-5 keywords.
type RewriteResult struct {
	PureUserText  string
	PrimaryQuery  string
	Subqueries    []string
	Keywords      []string
	Rewritten     bool
	SkippedReason string
}

type rewriteBreakerState struct {
	Overruns  int       `json:"overruns"`
	OpenUntil time.Time `json:"open_until,omitempty"`
}

// QueryRewriter performs on-demand same-language query rewriting with:
//   - strict V2.15 routing (explicit extract_model_id / legacy memory_extract_model -> 0ms skip; NEVER falls back to main chat model),
//   - pure user text extraction (PM-720/PM-723),
//   - same-language & proper-noun/code preservation guard (PM-694),
//   - 1500ms hard timeout,
//   - 3 consecutive failures -> 30m circuit breaker (Redis fairy:mem_rewrite_cb:<model_key> + bounded in-memory fallback).
type QueryRewriter struct {
	store    store.Store
	router   *llm.Router
	usageSvc *usage.Service
	cache    realtime.StateCache
	nowFn    func() time.Time

	mu       sync.Mutex
	breakers map[string]*rewriteBreakerState
}

func NewQueryRewriter(st store.Store, router *llm.Router, usageSvc *usage.Service, cache realtime.StateCache) *QueryRewriter {
	return &QueryRewriter{
		store:    st,
		router:   router,
		usageSvc: usageSvc,
		cache:    cache,
		nowFn:    time.Now,
		breakers: make(map[string]*rewriteBreakerState),
	}
}

func (r *QueryRewriter) SetStateCache(cache realtime.StateCache) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.cache = cache
	r.mu.Unlock()
}

func (r *QueryRewriter) SetUsageService(usageSvc *usage.Service) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.usageSvc = usageSvc
	r.mu.Unlock()
}

func (r *QueryRewriter) SetNowFunc(fn func() time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.nowFn = fn
	r.mu.Unlock()
}

func (r *QueryRewriter) now() time.Time {
	r.mu.Lock()
	fn := r.nowFn
	r.mu.Unlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

// LoadPolicy loads system_settings['memory_v3_policy'] with safe defaults.
func (r *QueryRewriter) LoadPolicy(ctx context.Context) store.MemoryV3PolicyConfig {
	if r == nil || r.store == nil {
		return store.DefaultMemoryV3Policy()
	}
	rec, ok, err := r.store.GetSetting(ctx, "memory_v3_policy")
	if err != nil || !ok || len(rec.ValueJSON) == 0 {
		return store.DefaultMemoryV3Policy()
	}
	return store.ParseMemoryV3Policy(rec.ValueJSON)
}

// Rewrite executes the gated, same-language query rewrite pipeline.
// Never returns an error to callers: any skip, timeout, circuit-open, or drift guard
// falls back seamlessly to the cleaned pure user text.
func (r *QueryRewriter) Rewrite(ctx context.Context, in RewriteInput) RewriteResult {
	pure := ExtractPureUserText(in.RawUserText)
	base := RewriteResult{
		PureUserText: pure,
		PrimaryQuery: pure,
	}
	if pure != "" {
		base.Subqueries = []string{pure}
	}
	if r == nil || r.router == nil || pure == "" {
		base.SkippedReason = "unavailable"
		return base
	}

	policy := r.LoadPolicy(ctx)
	if !policy.QueryRewriteEnabled {
		base.SkippedReason = "disabled"
		return base
	}

	// Clean recent turns (max 2) before checking trigger gate so injected blocks never pollute history.
	cleanedTurns := make([]RewriteTurn, 0, 2)
	for i := len(in.RecentTurns) - 1; i >= 0 && len(cleanedTurns) < 2; i-- {
		ct := ExtractPureUserText(in.RecentTurns[i].Content)
		if ct == "" {
			continue
		}
		cleanedTurns = append(cleanedTurns, RewriteTurn{
			Role:    in.RecentTurns[i].Role,
			Content: truncateRewriteRunes(ct, 240),
		})
	}
	// Restore chronological order.
	for i, j := 0, len(cleanedTurns)-1; i < j; i, j = i+1, j-1 {
		cleanedTurns[i], cleanedTurns[j] = cleanedTurns[j], cleanedTurns[i]
	}

	// Gate 1: Skip direct/short/exact-anchor queries at 0ms.
	if !NeedsQueryRewrite(pure, len(cleanedTurns) > 0) {
		base.SkippedReason = "direct_query"
		return base
	}

	// Gate 2 (V2.15): Resolve explicit extract_model_id (compat: memory_extract_model).
	// If unconfigured, skip at 0ms — NEVER fall back to the main chat model.
	model, ok := r.resolveRewriteModel(ctx)
	if !ok {
		base.SkippedReason = "no_decision_model"
		return base
	}

	modelKey := rewriteModelKey(model)
	now := r.now()
	if r.isCircuitOpen(ctx, modelKey, now) {
		base.SkippedReason = "circuit_open"
		return base
	}

	timeout := time.Duration(policy.QueryRewriteTimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	threshold := policy.QueryRewriteCBThreshold
	if threshold <= 0 {
		threshold = 3
	}
	cooldown := time.Duration(policy.QueryRewriteCBCooldownMins) * time.Minute
	if cooldown <= 0 {
		cooldown = 30 * time.Minute
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	userPrompt := buildRewriteUserPrompt(pure, cleanedTurns, in.TimeClues)
	stream, err := r.router.Stream(callCtx, llm.StreamRequest{
		Model:           model,
		SystemPrefix:    queryRewriteSystemPrompt,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: userPrompt}},
		MaxTokens:       rewriteMaxOutputTokens,
		DisableThinking: true,
	})
	if err != nil {
		if ctx.Err() == nil {
			r.recordOutcome(ctx, modelKey, true, r.now(), threshold, cooldown)
		}
		if errors.Is(err, context.DeadlineExceeded) || callCtx.Err() == context.DeadlineExceeded {
			base.SkippedReason = "timeout"
		} else {
			base.SkippedReason = "error"
		}
		return base
	}

	var sb strings.Builder
	var u llm.TokenUsage
readLoop:
	for {
		select {
		case <-callCtx.Done():
			if ctx.Err() == nil {
				r.recordOutcome(ctx, modelKey, true, r.now(), threshold, cooldown)
			}
			// Drain stream asynchronously so provider goroutines do not block.
			go func(ch <-chan llm.StreamChunk) {
				for range ch {
				}
			}(stream)
			base.SkippedReason = "timeout"
			return base
		case chunk, ok := <-stream:
			if !ok {
				break readLoop
			}
			if chunk.Err != nil {
				if ctx.Err() == nil {
					r.recordOutcome(ctx, modelKey, true, r.now(), threshold, cooldown)
				}
				if errors.Is(chunk.Err, context.DeadlineExceeded) || callCtx.Err() == context.DeadlineExceeded {
					base.SkippedReason = "timeout"
				} else {
					base.SkippedReason = "error"
				}
				return base
			}
			sb.WriteString(chunk.Delta)
			if chunk.Usage != nil {
				u = *chunk.Usage
			}
		}
	}

	if ctx.Err() != nil {
		base.SkippedReason = "canceled"
		return base
	}
	if callCtx.Err() == context.DeadlineExceeded {
		if ctx.Err() == nil {
			r.recordOutcome(ctx, modelKey, true, r.now(), threshold, cooldown)
		}
		base.SkippedReason = "timeout"
		return base
	}

	// Model answered within budget -> clear circuit breaker streak.
	r.recordOutcome(ctx, modelKey, false, r.now(), threshold, cooldown)

	// Record memory_rewrite usage asynchronously without delaying retrieval.
	r.recordUsageAsync(ctx, in.UserID, in.BotID, model, u)

	subqueries, keywords := parseRewriteOutput(sb.String())
	if len(subqueries) == 0 {
		base.SkippedReason = "empty_output"
		return base
	}

	// Post-Rewrite Anti-Drift Guard (PM-694): enforce same language, bounded length, and anchor preservation.
	validSubs := make([]string, 0, len(subqueries))
	for _, sq := range subqueries {
		if passesAntiDriftGuard(pure, sq) {
			validSubs = append(validSubs, sq)
		}
	}
	if len(validSubs) == 0 {
		base.SkippedReason = "drift_guard"
		return base
	}

	// Build a lowercase reference corpus of pure query + cleaned turns so verbatim
	// proper-noun/code keywords (e.g. "Fairy", "PostgreSQL", "ERR_CONN_RESET") in a
	// Chinese query are preserved while still blocking unsolicited language translation.
	var refBuilder strings.Builder
	refBuilder.WriteString(strings.ToLower(pure))
	for _, t := range cleanedTurns {
		refBuilder.WriteByte(' ')
		refBuilder.WriteString(strings.ToLower(t.Content))
	}
	refCorpus := refBuilder.String()

	validKWs := make([]string, 0, len(keywords))
	for _, kw := range keywords {
		kw = strings.TrimSpace(kw)
		if kw == "" || utf8.RuneCountInString(kw) > 48 {
			continue
		}
		if !passesLanguageGuard(pure, kw) && !strings.Contains(refCorpus, strings.ToLower(kw)) {
			continue
		}
		validKWs = append(validKWs, kw)
		if len(validKWs) >= rewriteMaxKeywords {
			break
		}
	}

	return RewriteResult{
		PureUserText: pure,
		PrimaryQuery: validSubs[0],
		Subqueries:   validSubs,
		Keywords:     validKWs,
		Rewritten:    true,
	}
}

const queryRewriteSystemPrompt = `You are a query optimizer for personal memory retrieval. Rewrite the user's latest message into concise same-language search subqueries and keywords matching how stored memories are written.

STRICT RULES:
1. ALWAYS write in the EXACT SAME LANGUAGE as the user's latest message. NEVER translate Chinese into English or English into Chinese.
2. Resolve pronouns ("那个", "上次", "it", "that") ONLY using the provided 1-2 recent pure turns when clearly referential.
3. Copy ALL person names, project names, file names, code identifiers, versions, error codes, numbers, and absolute dates VERBATIM.
4. If frozen <time_clues> are provided, substitute relative dates with their exact YYYY-MM-DD dates; NEVER invent dates or time ranges not stated by the user.
5. Only for broad self-profile questions (e.g., "介绍一下我", "what do you know about me"), expand into profile attributes; for all other questions keep the exact subject without narrowing or drifting.
6. Output compact JSON ONLY (no markdown fences, no commentary):
{"subqueries":["1 to 3 concise same-language queries"],"keywords":["2 to 5 core keywords"]}`

func buildRewriteUserPrompt(pureQuery string, recentTurns []RewriteTurn, clues []store.TimeClueDTO) string {
	var sb strings.Builder
	if len(recentTurns) > 0 {
		sb.WriteString("<recent_turns>\n")
		for _, t := range recentTurns {
			sb.WriteString(t.Role)
			sb.WriteString(": ")
			sb.WriteString(t.Content)
			sb.WriteByte('\n')
		}
		sb.WriteString("</recent_turns>\n\n")
	}
	if len(clues) > 0 {
		sb.WriteString("<time_clues>\n")
		for _, c := range clues {
			raw := strings.TrimSpace(c.Raw)
			start := strings.TrimSpace(c.Start)
			end := strings.TrimSpace(c.End)
			if raw != "" && start != "" {
				resolved := start
				if end != "" && end != start {
					resolved = start + ".." + end
				}
				if strings.TrimSpace(c.Time) != "" {
					resolved += " " + strings.TrimSpace(c.Time)
				}
				sb.WriteString(fmt.Sprintf("- %s => %s\n", raw, resolved))
			}
		}
		sb.WriteString("</time_clues>\n\n")
	}
	sb.WriteString("<latest_user_message>\n")
	sb.WriteString(pureQuery)
	sb.WriteString("\n</latest_user_message>")
	return sb.String()
}

func (r *QueryRewriter) resolveRewriteModel(ctx context.Context) (store.Model, bool) {
	if r == nil || r.store == nil {
		return store.Model{}, false
	}
	// V2.15 strict red line: explicit extract_model_id (compat: memory_extract_model) -> 0ms skip;
	// NEVER calls dedicated decision_config and NEVER falls back to the main chat model.
	return store.ResolveExplicitExtractModel(ctx, r.store)
}

func rewriteModelKey(m store.Model) string {
	if id := strings.TrimSpace(m.ID); id != "" {
		return id
	}
	return strings.TrimSpace(string(m.Provider)) + ":" + strings.TrimSpace(m.ProviderModelID)
}

// RewriteCircuitKey returns the shared StateCache key for a query-rewrite model circuit breaker.
func RewriteCircuitKey(modelKey string) string {
	clean := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == ':' || r == '.' {
			return r
		}
		return '_'
	}, strings.TrimSpace(modelKey))
	if clean == "" {
		clean = "default"
	}
	return RewriteCircuitRedisPrefix + clean
}

func (r *QueryRewriter) isCircuitOpen(ctx context.Context, modelKey string, now time.Time) bool {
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
		raw, ok, err := cache.GetKV(ctx, RewriteCircuitKey(modelKey))
		if err == nil {
			if !ok || len(raw) == 0 {
				// Absent/expired/admin-cleared in shared StateCache -> clear local mirror.
				r.mu.Lock()
				delete(r.breakers, modelKey)
				r.mu.Unlock()
				return false
			}
			var remote rewriteBreakerState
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

func (r *QueryRewriter) recordOutcome(ctx context.Context, modelKey string, failed bool, now time.Time, threshold int, cooldown time.Duration) {
	r.mu.Lock()
	cache := r.cache
	if !failed {
		delete(r.breakers, modelKey)
		r.mu.Unlock()
		if cache != nil {
			_ = cache.DeleteKV(context.WithoutCancel(ctx), RewriteCircuitKey(modelKey))
		}
		return
	}

	st := r.breakers[modelKey]
	if st != nil && !st.OpenUntil.IsZero() && !now.Before(st.OpenUntil) {
		// Previous cooldown has expired; start a fresh failure streak from 0.
		st.Overruns = 0
		st.OpenUntil = time.Time{}
	}
	if st == nil {
		st = &rewriteBreakerState{}
		r.putBreakerLocked(modelKey, st)
	}
	st.Overruns++
	openedNow := false
	if st.Overruns >= threshold {
		st.OpenUntil = now.Add(cooldown)
		openedNow = true
	}
	snap := *st
	r.mu.Unlock()

	if cache != nil {
		if raw, err := json.Marshal(snap); err == nil {
			_ = cache.SetKV(context.WithoutCancel(ctx), RewriteCircuitKey(modelKey), raw, cooldown)
		}
	}
	if openedNow {
		// Security invariant: NEVER log plaintext user messages or secrets.
		slog.Warn("memory_query_rewrite_circuit_open",
			"model_key", modelKey,
			"overruns", snap.Overruns,
			"cooldown_minutes", int(cooldown.Minutes()),
		)
	}
}

func (r *QueryRewriter) putBreakerLocked(modelKey string, st *rewriteBreakerState) {
	if r.breakers == nil {
		r.breakers = make(map[string]*rewriteBreakerState)
	}
	if len(r.breakers) >= rewriteBreakerMaxEntries {
		// Evict one expired or arbitrary entry to keep memory strictly bounded.
		now := time.Now().UTC()
		evicted := ""
		for k, v := range r.breakers {
			if evicted == "" || (v != nil && !now.Before(v.OpenUntil)) {
				evicted = k
				if v != nil && !now.Before(v.OpenUntil) {
					break
				}
			}
		}
		if evicted != "" {
			delete(r.breakers, evicted)
		}
	}
	r.breakers[modelKey] = st
}

func (r *QueryRewriter) recordUsageAsync(ctx context.Context, userID string, botID *string, model store.Model, u llm.TokenUsage) {
	r.mu.Lock()
	usageSvc := r.usageSvc
	r.mu.Unlock()
	if usageSvc == nil || userID == "" || u.IsZero() {
		return
	}
	var modelIDPtr *string
	if strings.TrimSpace(model.ID) != "" {
		mid := strings.TrimSpace(model.ID)
		modelIDPtr = &mid
	}
	bgCtx := context.WithoutCancel(ctx)
	createdAt := r.now()
	go func() {
		tctx, cancel := context.WithTimeout(bgCtx, 2*time.Second)
		defer cancel()
		_, err := usageSvc.RecordUsage(tctx, usage.RecordInput{
			UserID:           userID,
			BotID:            botID,
			CallType:         store.CallTypeMemoryRewrite,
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
			CreatedAt: createdAt,
		})
		if err != nil && r.store != nil {
			// Fallback if usage.Service has not yet whitelisted store.CallTypeMemoryRewrite.
			cost := protocol.CalculateCostUSDMicros(
				u.InputTokens, u.CacheWriteTokens, u.CacheReadTokens, u.OutputTokens,
				model.PriceInputMicros, model.PriceCacheWriteMicros, model.PriceCacheReadMicros, model.PriceOutputMicros,
			)
			_, _ = r.store.InsertUsageEntry(tctx, store.UsageEntry{
				UserID:           userID,
				BotID:            botID,
				CallType:         store.CallTypeMemoryRewrite,
				ModelID:          modelIDPtr,
				Provider:         string(model.Provider),
				ModelName:        model.DisplayName,
				InputTokens:      u.InputTokens,
				CacheWriteTokens: u.CacheWriteTokens,
				CacheReadTokens:  u.CacheReadTokens,
				OutputTokens:     u.OutputTokens,
				CostUSDMicros:    cost,
				CreatedAt:        createdAt,
			})
		}
	}()
}

func parseRewriteOutput(raw string) (subqueries []string, keywords []string) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return nil, nil
	}
	// Strip accidental markdown JSON fences.
	if strings.HasPrefix(cleaned, "```") {
		if nl := strings.IndexByte(cleaned, '\n'); nl >= 0 {
			cleaned = cleaned[nl+1:]
		}
		cleaned = strings.TrimSuffix(strings.TrimSpace(cleaned), "```")
		cleaned = strings.TrimSpace(cleaned)
	}

	var parsed struct {
		Subqueries []string `json:"subqueries"`
		Keywords   []string `json:"keywords"`
		Query      string   `json:"query"`
	}
	if start := strings.IndexByte(cleaned, '{'); start >= 0 {
		if end := strings.LastIndexByte(cleaned, '}'); end > start {
			if err := json.Unmarshal([]byte(cleaned[start:end+1]), &parsed); err == nil {
				seenSub := make(map[string]struct{})
				addSub := func(s string) {
					s = sanitizeSingleLine(s)
					if s == "" {
						return
					}
					if _, dup := seenSub[s]; dup {
						return
					}
					seenSub[s] = struct{}{}
					subqueries = append(subqueries, s)
				}
				for _, sq := range parsed.Subqueries {
					addSub(sq)
					if len(subqueries) >= rewriteMaxSubqueries {
						break
					}
				}
				if len(subqueries) == 0 && parsed.Query != "" {
					addSub(parsed.Query)
				}
				seenKW := make(map[string]struct{})
				for _, kw := range parsed.Keywords {
					kw = sanitizeSingleLine(kw)
					if kw == "" {
						continue
					}
					if _, dup := seenKW[kw]; dup {
						continue
					}
					seenKW[kw] = struct{}{}
					keywords = append(keywords, kw)
					if len(keywords) >= rewriteMaxKeywords {
						break
					}
				}
				if len(subqueries) > 0 {
					return subqueries, keywords
				}
			}
		}
	}

	// Plain single-line fallback (compatible with concise plain-line rewriters).
	for _, line := range strings.Split(cleaned, "\n") {
		s := sanitizeSingleLine(line)
		s = strings.Trim(s, `"'`+"`")
		s = strings.TrimSpace(s)
		if s != "" {
			return []string{s}, nil
		}
	}
	return nil, nil
}

func sanitizeSingleLine(s string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

// passesAntiDriftGuard implements PM-694 protection:
//  1. Reject empty or runaway-length outputs.
//  2. Enforce same-language invariant (Chinese stays Chinese; pure English stays non-Chinese).
//  3. Preserve strict proper-noun/code/version/error-code/ISO-date anchors from the user's message.
func passesAntiDriftGuard(orig, rewritten string) bool {
	rewritten = strings.TrimSpace(rewritten)
	if rewritten == "" {
		return false
	}
	origRunes := utf8.RuneCountInString(orig)
	rewRunes := utf8.RuneCountInString(rewritten)
	maxAllowed := origRunes * 4
	if maxAllowed < 240 {
		maxAllowed = 240
	}
	if rewRunes > maxAllowed {
		return false
	}
	if !passesLanguageGuard(orig, rewritten) {
		return false
	}

	anchors := extractStrictAnchors(orig)
	if len(anchors) > 0 {
		rewLower := strings.ToLower(rewritten)
		preserved := 0
		for _, a := range anchors {
			if strings.Contains(rewLower, strings.ToLower(a)) {
				preserved++
			}
		}
		if preserved*2 < len(anchors) {
			return false
		}
	}
	return true
}

func passesLanguageGuard(orig, candidate string) bool {
	origHan, origLatin := countHanAndLatin(orig)
	candHan, _ := countHanAndLatin(candidate)
	if origHan >= 2 && candHan == 0 {
		// Prevent PM-694: Chinese question translated into English.
		return false
	}
	if origHan == 0 && origLatin >= 4 && candHan >= 2 {
		// Prevent reverse language drift: English question translated into Chinese.
		return false
	}
	return true
}

func countHanAndLatin(s string) (han int, latin int) {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			han++
		} else if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			latin++
		}
	}
	return han, latin
}

func extractStrictAnchors(s string) []string {
	seen := make(map[string]struct{})
	var out []string
	addAll := func(re *regexp.Regexp) {
		for _, m := range re.FindAllString(s, -1) {
			key := strings.ToLower(m)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, m)
		}
	}
	addAll(reISODateAnchor)
	addAll(reVersionAnchor)
	addAll(reErrorCodeAnchor)
	addAll(reSnakeCodeAnchor)
	addAll(reCamelCodeAnchor)
	return out
}

func truncateRewriteRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "..."
}

// BuildSearchQueries returns deduplicated search queries to execute (primary + subqueries),
// preserving order and capping at rewriteMaxSubqueries.
func (res RewriteResult) BuildSearchQueries() []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(q string) {
		q = strings.TrimSpace(q)
		if q == "" {
			return
		}
		if _, dup := seen[q]; dup {
			return
		}
		seen[q] = struct{}{}
		out = append(out, q)
	}
	add(res.PrimaryQuery)
	for _, sq := range res.Subqueries {
		if len(out) >= rewriteMaxSubqueries {
			break
		}
		add(sq)
	}
	if len(out) == 0 && strings.TrimSpace(res.PureUserText) != "" {
		add(res.PureUserText)
	}
	return out
}
