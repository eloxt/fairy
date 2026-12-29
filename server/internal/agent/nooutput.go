package agent

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	NoOutputSentinelTag  = "<fairy_no_output/>"
	MaxNoOutputHoldRunes = 48
	MaxNotifTagRunes     = 160
	MaxNotifTagBytes     = 512
	MaxNotifSummaryRunes = 60
)

var canonicalNoOutputSentinels = []string{
	"<fairy_no_output/>",
	"<fairy_no_output />",
	"no output",
	"no_output",
	"no-output",
	"无输出",
	"没有输出",
	"无新输出",
	"暂无输出",
	"nothing to report",
	"nothing_to_report",
	"no updates",
	"no changes",
	"heartbeat_ok",
	"heartbeat ok",
}

func isNoOutputWrapperRune(r rune) bool {
	switch r {
	case '"', '\'', '“', '”', '‘', '’', '`', '*', '_', '(', ')', '（', '）', '[', ']', '【', '】', '~':
		return true
	}
	return false
}

func isNoOutputTrailingPunct(r rune) bool {
	switch r {
	case '.', '。', '!', '！', ';', '；':
		return true
	}
	return false
}

func matchingClosingWrapperRune(r rune) rune {
	switch r {
	case '(':
		return ')'
	case '（':
		return '）'
	case '[':
		return ']'
	case '【':
		return '】'
	case '“':
		return '”'
	case '‘':
		return '’'
	default:
		return r
	}
}

// extractSilentNoOutputTagPrefix checks whether s consists solely of leading whitespace/wrapper runes
// followed by <fairy_no_output/> (or <fairy_no_output />), returning the expected closing wrapper sequence.
func extractSilentNoOutputTagPrefix(s string) ([]rune, bool) {
	lt := strings.IndexByte(s, '<')
	if lt < 0 {
		return nil, false
	}
	prefix := s[:lt]
	tag := s[lt:]
	if !strings.EqualFold(tag, noOutputOpenTag) && !strings.EqualFold(tag, noOutputOpenTagSpaced) {
		return nil, false
	}
	var wrappers []rune
	for _, r := range prefix {
		if unicode.IsSpace(r) {
			continue
		}
		if !isNoOutputWrapperRune(r) {
			return nil, false
		}
		wrappers = append(wrappers, r)
	}
	closing := make([]rune, len(wrappers))
	for i := range wrappers {
		closing[len(wrappers)-1-i] = matchingClosingWrapperRune(wrappers[i])
	}
	return closing, true
}

// normalizeNoOutputPrefix strips leading whitespace and outer wrapper runes,
// collapses internal whitespace to single spaces, and lowercases ASCII.
func normalizeNoOutputPrefix(s string) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	start := 0
	for start < len(runes) && (unicode.IsSpace(runes[start]) || isNoOutputWrapperRune(runes[start])) {
		start++
	}
	runes = runes[start:]
	var b strings.Builder
	prevSpace := false
	for _, r := range runes {
		if unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(unicode.ToLower(r))
		prevSpace = false
	}
	return b.String()
}

// normalizeNoOutputWhole strips both leading and trailing whitespace, wrapper runes,
// and trailing sentence punctuation.
func normalizeNoOutputWhole(s string) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	start := 0
	for start < len(runes) && (unicode.IsSpace(runes[start]) || isNoOutputWrapperRune(runes[start])) {
		start++
	}
	end := len(runes)
	for end > start && (unicode.IsSpace(runes[end-1]) || isNoOutputWrapperRune(runes[end-1]) || isNoOutputTrailingPunct(runes[end-1])) {
		end--
	}
	var b strings.Builder
	prevSpace := false
	for _, r := range runes[start:end] {
		if unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(unicode.ToLower(r))
		prevSpace = false
	}
	return b.String()
}

// CouldBecomeNoOutputSentinel returns true if buf is still a viable prefix of a known
// silent no-output sentinel (bounded to MaxNoOutputHoldRunes to prevent adversarial stalling).
func CouldBecomeNoOutputSentinel(buf string) bool {
	if utf8.RuneCountInString(buf) > MaxNoOutputHoldRunes {
		return false
	}
	trimmed := strings.TrimSpace(buf)
	if trimmed == "" {
		return true
	}
	normPrefix := normalizeNoOutputPrefix(trimmed)
	if normPrefix == "" {
		// Only wrapper characters seen so far (e.g., "(", "**", "（").
		return utf8.RuneCountInString(trimmed) <= 6
	}
	for _, cand := range canonicalNoOutputSentinels {
		if strings.HasPrefix(cand, normPrefix) {
			return true
		}
	}
	// If we already passed the full sentinel and are receiving closing wrappers/punctuation
	// (e.g., "(no output)" or "**HEARTBEAT_OK**."), allow it while it still normalizes to a whole sentinel.
	return IsWholeNoOutputSentinel(trimmed)
}

// IsWholeNoOutputSentinel reports whether the complete text represents a silent no-output sentinel.
func IsWholeNoOutputSentinel(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	if utf8.RuneCountInString(trimmed) > MaxNoOutputHoldRunes {
		return false
	}
	if strings.EqualFold(trimmed, "<fairy_no_output/>") || strings.EqualFold(trimmed, "<fairy_no_output />") {
		return true
	}
	norm := normalizeNoOutputWhole(trimmed)
	if norm == "" {
		return false
	}
	for _, cand := range canonicalNoOutputSentinels {
		if norm == cand {
			return true
		}
	}
	return false
}

var (
	reNotifMarkdownLink = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	reNotifMarkdownCode = regexp.MustCompile("`+")
	reNotifMarkdownSym  = regexp.MustCompile(`[*_~#>]+`)
	reNotifFillerPrefix = regexp.MustCompile(`^(?:好的|好呀|没问题|当然|明白|收到)?[，,、。！!\s]*(?:我来看一下|我来帮你看一下|我来帮你|我帮你|以下是|为你整理如下|为你汇报)[：:，,、。\s]*`)
)

// SanitizeNotificationSummary strips Markdown and bare HTTP(S) URLs, collapses whitespace,
// drops generic filler openings, rejects leaked secrets/query fragments, and bounds the
// desktop notification briefing to <= 60 runes.
func SanitizeNotificationSummary(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if reStatusSensitive.MatchString(s) {
		return ""
	}
	s = reNotifMarkdownLink.ReplaceAllString(s, "$1")
	s = reStatusURL.ReplaceAllString(s, "")
	s = reNotifMarkdownCode.ReplaceAllString(s, "")
	s = reNotifMarkdownSym.ReplaceAllString(s, "")
	s = normalizeStatusWhitespace(s)
	s = strings.TrimSpace(reNotifFillerPrefix.ReplaceAllString(s, ""))
	if s == "" {
		return ""
	}
	if reStatusQueryURL.MatchString(s) || reStatusSensitive.MatchString(s) {
		return ""
	}
	return truncateStatusRunes(s, MaxNotifSummaryRunes)
}
