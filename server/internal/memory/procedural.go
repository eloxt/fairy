package memory

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
)

const (
	DefaultProceduralMaxCount        = 15
	DefaultProceduralMaxTokens       = 600
	DefaultProceduralSoftBufferRatio = 0.2
)

// ProceduralBudgetConfig configures the independent procedural short-slot budget per scope.
type ProceduralBudgetConfig struct {
	MaxCount        int
	MaxTokens       int
	SoftBufferRatio float64
}

func DefaultProceduralBudgetConfig() ProceduralBudgetConfig {
	return ProceduralBudgetConfig{
		MaxCount:        DefaultProceduralMaxCount,
		MaxTokens:       DefaultProceduralMaxTokens,
		SoftBufferRatio: DefaultProceduralSoftBufferRatio,
	}
}

// Ultra-conservative D4 whitelist prefixes for manual panel memory additions (no category picker).
// Strictly matches explicit persistent interaction/workflow rules and NEVER matches ordinary
// life/career statements like "我以后去上海工作" or "以后想去日本旅游".
var (
	cnProceduralWhitelistPrefixes = []string{
		"以后回复",
		"以后回答",
		"以后请用",
		"以后请按",
		"以后请先",
		"以后请不要",
		"以后请别",
		"以后都按",
		"以后都用",
		"以后都先",
		"请以后回复",
		"请以后回答",
		"请以后都",
		"回复风格",
		"回复格式",
		"回复要求",
		"回复规范",
		"回答风格",
		"回答格式",
		"回答要求",
		"输出格式",
		"输出风格",
		"输出要求",
		"写作风格",
		"沟通风格",
		"交流风格",
		"工作习惯",
		"编码规范",
		"代码规范",
		"代码风格",
		"写代码默认",
		"写代码时",
		"写go代码",
		"写 go 代码",
		"写python代码",
		"写 python 代码",
		"默认使用",
		"默认用",
		"不要在回复",
		"别在回复",
		"每次回复",
		"每次回答",
		"周报固定",
		"汇报格式",
	}

	enProceduralWhitelistPrefixes = []string{
		"always respond",
		"always reply",
		"always answer",
		"always format",
		"response style:",
		"response format:",
		"reply style:",
		"reply format:",
		"output format:",
		"output style:",
		"writing style:",
		"coding style:",
		"communication style:",
		"never use emoji",
		"prefer concise replies",
		"format replies",
	}
)

// InferManualMemoryKind implements D4 for ordinary user manual panel additions (without a kind picker):
//   - expiresAt != nil => episodic
//   - conservative whitelist prefix for explicit interaction/workflow rules => procedural
//   - everything else => semantic
func InferManualMemoryKind(content string, expiresAt *time.Time) store.MemoryKind {
	if expiresAt != nil {
		return store.MemoryKindEpisodic
	}
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return store.MemoryKindSemantic
	}
	lower := strings.ToLower(trimmed)
	for _, pfx := range cnProceduralWhitelistPrefixes {
		if strings.HasPrefix(lower, pfx) {
			return store.MemoryKindProcedural
		}
	}
	for _, pfx := range enProceduralWhitelistPrefixes {
		if strings.HasPrefix(lower, pfx) {
			return store.MemoryKindProcedural
		}
	}
	return store.MemoryKindSemantic
}

// ProceduralRuleKey returns the stable short rule identifier for a procedural memory.
// Using FactGroupID (falling back to ID when empty) ensures that:
//   - newly created rules have key == id[:8] (since fact_group_id == id),
//   - both in-place edits AND bi-temporal supersedes preserve the anchored [p:<key>] ID
//     so mid-Epoch modifications emit explicit [p:xxxx] (override) with 0 KV cache bust,
//   - deleting/forgetting removes the key completely so controlled re-anchor fires immediately.
func ProceduralRuleKey(m store.Memory) string {
	id := strings.TrimSpace(m.FactGroupID)
	if id == "" {
		id = strings.TrimSpace(m.ID)
	}
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// NormalizedProceduralRule is a single deterministic procedural rule line.
type NormalizedProceduralRule struct {
	Key       string
	Scope     string
	ID        string
	Content   string
	Line      string
	CreatedAt time.Time
	Tokens    int
}

// BuildNormalizedProceduralRule formats a single active procedural memory into its canonical
// `[p:<key>] (<scope>) <single_line_content>` representation.
func BuildNormalizedProceduralRule(scope string, m store.Memory) (NormalizedProceduralRule, bool) {
	singleLine := strings.TrimSpace(strings.Join(strings.Fields(m.Content), " "))
	if singleLine == "" {
		return NormalizedProceduralRule{}, false
	}
	toks := m.TokenEstimate
	if toks <= 0 {
		toks = store.EstimateTokens(singleLine)
	}
	key := ProceduralRuleKey(m)
	return NormalizedProceduralRule{
		Key:       key,
		Scope:     scope,
		ID:        m.ID,
		Content:   singleLine,
		Line:      fmt.Sprintf("[p:%s] (%s) %s", key, scope, singleLine),
		CreatedAt: m.CreatedAt,
		Tokens:    toks,
	}, true
}

// NormalizeProceduralRules deterministically orders and caps global + bot procedural memories:
//   - Each scope (global, bot) is independently capped at maxCountPerScope items and maxTokensPerScope tokens.
//   - Strictly ordered (scope_rank ASC [global=0, bot=1], created_at ASC, id ASC).
//   - Rendered as `[p:<key>] (<scope>) <single_line_content>`.
func NormalizeProceduralRules(globalProc, botProc []store.Memory, maxCountPerScope, maxTokensPerScope int) []NormalizedProceduralRule {
	if maxCountPerScope <= 0 {
		maxCountPerScope = DefaultProceduralMaxCount
	}
	if maxTokensPerScope <= 0 {
		maxTokensPerScope = DefaultProceduralMaxTokens
	}

	selectScope := func(scope string, mems []store.Memory) []NormalizedProceduralRule {
		sorted := append([]store.Memory(nil), mems...)
		sort.Slice(sorted, func(i, j int) bool {
			if !sorted[i].CreatedAt.Equal(sorted[j].CreatedAt) {
				return sorted[i].CreatedAt.Before(sorted[j].CreatedAt)
			}
			return sorted[i].ID < sorted[j].ID
		})
		out := make([]NormalizedProceduralRule, 0, min(len(sorted), maxCountPerScope))
		usedTokens := 0
		for _, m := range sorted {
			if len(out) >= maxCountPerScope {
				break
			}
			rule, ok := BuildNormalizedProceduralRule(scope, m)
			if !ok {
				continue
			}
			if len(out) > 0 && usedTokens+rule.Tokens > maxTokensPerScope {
				continue
			}
			if len(out) == 0 && rule.Tokens > maxTokensPerScope {
				// Still skip if a single pathological rule exceeds the entire scope cap.
				continue
			}
			out = append(out, rule)
			usedTokens += rule.Tokens
		}
		return out
	}

	gRules := selectScope("global", globalProc)
	bRules := selectScope("bot", botProc)
	res := make([]NormalizedProceduralRule, 0, len(gRules)+len(bRules))
	res = append(res, gRules...)
	res = append(res, bRules...)
	return res
}

// FormatProceduralSnapshot renders the deterministic Epoch-pinned procedural short slot text
// persisted to topic_segments.procedural_snapshot and appended to SystemPrefix.
func FormatProceduralSnapshot(globalProc, botProc []store.Memory, maxCountPerScope, maxTokensPerScope int) string {
	rules := NormalizeProceduralRules(globalProc, botProc, maxCountPerScope, maxTokensPerScope)
	if len(rules) == 0 {
		return ""
	}
	lines := make([]string, 0, len(rules))
	for _, r := range rules {
		lines = append(lines, r.Line)
	}
	return strings.Join(lines, "\n")
}

// ParseProceduralRuleLine parses a canonical `[p:<key>] (<scope>) <content>` or
// `[p:<key>] (override) (<scope>) <content>` line and returns (key, canonicalLine).
func ParseProceduralRuleLine(line string) (key string, canonicalLine string) {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "+ ") {
		trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "+ "))
	} else if strings.HasPrefix(trimmed, "- ") {
		trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
	}
	if !strings.HasPrefix(trimmed, "[p:") {
		return "", ""
	}
	end := strings.IndexByte(trimmed, ']')
	if end <= 3 {
		return "", ""
	}
	key = strings.TrimSpace(trimmed[3:end])
	if key == "" {
		return "", ""
	}
	rest := strings.TrimSpace(trimmed[end+1:])
	rest = strings.TrimSpace(strings.TrimPrefix(rest, "(override)"))
	if rest == "" {
		return key, ""
	}
	return key, fmt.Sprintf("[p:%s] %s", key, rest)
}

// ParseProceduralSnapshot parses an anchored procedural_snapshot string into key -> canonicalLine.
func ParseProceduralSnapshot(snapshot string) map[string]string {
	out := make(map[string]string)
	if strings.TrimSpace(snapshot) == "" {
		return out
	}
	for _, line := range strings.Split(snapshot, "\n") {
		if k, canon := ParseProceduralRuleLine(line); k != "" && canon != "" {
			out[k] = canon
		}
	}
	return out
}

// HasDeletedAnchoredProcedural returns true when any rule key anchored in `anchoredSnapshot`
// is no longer present in the current active procedural set (e.g. user deleted or forgot it).
func HasDeletedAnchoredProcedural(anchoredSnapshot string, globalProc, botProc []store.Memory) bool {
	anchored := ParseProceduralSnapshot(anchoredSnapshot)
	if len(anchored) == 0 {
		return false
	}
	activeKeys := make(map[string]struct{}, len(globalProc)+len(botProc))
	for _, m := range globalProc {
		activeKeys[ProceduralRuleKey(m)] = struct{}{}
	}
	for _, m := range botProc {
		activeKeys[ProceduralRuleKey(m)] = struct{}{}
	}
	for k := range anchored {
		if _, ok := activeKeys[k]; !ok {
			return true
		}
	}
	return false
}
