package memory

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

var (
	cnHistoryIntentSignals = []string{
		"以前", "之前", "曾经", "原来住", "原先", "最早",
		"去年", "前年", "搬家前", "换工作前", "离职前", "改之前",
		"怎么变的", "演变", "变化过程", "历史记录", "之前是怎么定的",
		"最早是怎么", "过去", "早先", "最初", "历次", "变更历史",
		"改过", "换过", "搬过", "以前住", "之前住", "以前在", "之前在",
		"原来在", "原先在", "历史版本",
		"上次", "上回", "前几天", "那次", "记不记得", "还记得吗", "还记得",
	}

	reENHistoryIntentSignals = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bused to\b`),
		regexp.MustCompile(`(?i)\bpreviously\b`),
		regexp.MustCompile(`(?i)\bformerly\b`),
		regexp.MustCompile(`(?i)\bbefore i moved\b`),
		regexp.MustCompile(`(?i)\bbefore we\b`),
		regexp.MustCompile(`(?i)\bbefore i changed\b`),
		regexp.MustCompile(`(?i)\blast year\b`),
		regexp.MustCompile(`(?i)\blast time\b`),
		regexp.MustCompile(`(?i)\bin the past\b`),
		regexp.MustCompile(`(?i)\bhistory of\b`),
		regexp.MustCompile(`(?i)\bhow did .{1,40} change\b`),
		regexp.MustCompile(`(?i)\boriginally\b`),
		regexp.MustCompile(`(?i)\bprevious (?:address|city|job|company|role|plan|preference|version)\b`),
		regexp.MustCompile(`(?i)\bearlier version\b`),
		regexp.MustCompile(`(?i)\bevolution of\b`),
		regexp.MustCompile(`(?i)\bwhat changed\b`),
		regexp.MustCompile(`(?i)\bdo you remember\b`),
		regexp.MustCompile(`(?i)\bremember when\b`),
		regexp.MustCompile(`(?i)\bearlier today\b`),
		regexp.MustCompile(`(?i)\bthe other day\b`),
	}
)

// DetectHistoryRecallIntent detects CN/EN historical or fact-evolution recall intent
// using lightweight pure-Go rules/lexicons (0 LLM calls, <0.2ms).
func DetectHistoryRecallIntent(pureUserText string) bool {
	cleaned := strings.TrimSpace(ExtractPureUserText(pureUserText))
	if cleaned == "" {
		return false
	}
	for _, sig := range cnHistoryIntentSignals {
		if strings.Contains(cleaned, sig) {
			return true
		}
	}
	for _, re := range reENHistoryIntentSignals {
		if re.MatchString(cleaned) {
			return true
		}
	}
	return false
}

// EvolutionChainEntry is the structured evolution timeline entry returned by memory_search(include_history=true).
type EvolutionChainEntry struct {
	ValidFrom  string  `json:"valid_from"`
	ValidUntil *string `json:"valid_until,omitempty"`
	IsCurrent  bool    `json:"is_current"`
	Content    string  `json:"content"`
}

func sortEvolutionChain(chain []store.Memory) []store.Memory {
	sorted := append([]store.Memory(nil), chain...)
	sort.Slice(sorted, func(i, j int) bool {
		ti := effectiveValidFrom(sorted[i])
		tj := effectiveValidFrom(sorted[j])
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		if !sorted[i].CreatedAt.Equal(sorted[j].CreatedAt) {
			return sorted[i].CreatedAt.Before(sorted[j].CreatedAt)
		}
		return sorted[i].ID < sorted[j].ID
	})
	return sorted
}

func effectiveValidFrom(m store.Memory) time.Time {
	if !m.ValidFrom.IsZero() {
		return m.ValidFrom.UTC()
	}
	if !m.CreatedAt.IsZero() {
		return m.CreatedAt.UTC()
	}
	return m.UpdatedAt.UTC()
}

func formatDateYMD(t time.Time) string {
	if t.IsZero() {
		return "unknown date"
	}
	return t.UTC().Format("2006-01-02")
}

// FormatEvolutionChainBlock formats a bi-temporal fact_group version chain cleanly for
// injection into `<retrieved_context>`. It sorts strictly by (valid_from ASC, created_at ASC, id ASC)
// without dereferencing superseded_by pointers, ensuring D3 fault tolerance if any intermediate
// superseded node was deleted.
func FormatEvolutionChainBlock(scope protocol.MemoryScope, chain []store.Memory) string {
	if len(chain) == 0 {
		return ""
	}
	sorted := sortEvolutionChain(chain)
	scopeLabel := "global"
	if scope == protocol.MemoryScopeBot {
		scopeLabel = "bot"
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("[Memory Evolution Chain (%s)]\n", scopeLabel))
	for _, m := range sorted {
		content := strings.TrimSpace(strings.Join(strings.Fields(m.Content), " "))
		if content == "" {
			continue
		}
		fromStr := formatDateYMD(effectiveValidFrom(m))
		if m.Status == protocol.MemoryStatusActive && m.ValidUntil == nil {
			sb.WriteString(fmt.Sprintf("- [since %s (current)] %s\n", fromStr, content))
		} else {
			until := m.UpdatedAt
			if m.ValidUntil != nil && !m.ValidUntil.IsZero() {
				until = *m.ValidUntil
			}
			sb.WriteString(fmt.Sprintf("- [%s -> %s (superseded)] %s\n", fromStr, formatDateYMD(until), content))
		}
	}
	return strings.TrimSpace(sb.String())
}

// BuildEvolutionChainDTO builds structured timeline entries (up to 5) for tool output.
func BuildEvolutionChainDTO(chain []store.Memory) []EvolutionChainEntry {
	if len(chain) == 0 {
		return nil
	}
	sorted := sortEvolutionChain(chain)
	if len(sorted) > 5 {
		sorted = sorted[len(sorted)-5:]
	}
	out := make([]EvolutionChainEntry, 0, len(sorted))
	for _, m := range sorted {
		content := strings.TrimSpace(m.Content)
		if content == "" {
			continue
		}
		entry := EvolutionChainEntry{
			ValidFrom: formatDateYMD(effectiveValidFrom(m)),
			IsCurrent: m.Status == protocol.MemoryStatusActive && m.ValidUntil == nil,
			Content:   content,
		}
		if !entry.IsCurrent {
			until := m.UpdatedAt
			if m.ValidUntil != nil && !m.ValidUntil.IsZero() {
				until = *m.ValidUntil
			}
			uStr := formatDateYMD(until)
			entry.ValidUntil = &uStr
		}
		out = append(out, entry)
	}
	return out
}
