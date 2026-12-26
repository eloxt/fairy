package model

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const maxNoOutputSentinelRunes = 48

var canonicalNoOutputSentinels = []string{
	"<fairy_no_output/>",
	"<fairy_no_output />",
	"(no output)",
	"（无输出）",
	"没有输出",
	"无输出",
	"nothing to report",
	"heartbeat_ok",
}

func normalizeSentinelCandidate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip outer decorative quotes/markdown markers if present while preserving angle brackets / parens.
	for len(s) > 0 {
		trimmed := strings.Trim(s, "*_`\"'“”‘’「」『』 ")
		if trimmed == s {
			break
		}
		s = trimmed
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// CouldBecomeNoOutputSentinel reports whether buf could still turn into one of the silent no-output
// sentinel tokens (docs/arch/v2.5.md §2.1 & §3.2) as more streaming tokens arrive.
// Used to hold back the very first few tokens on silent-capable runs so sentinel text never flickers.
func CouldBecomeNoOutputSentinel(buf string) bool {
	if strings.TrimSpace(buf) == "" {
		return true
	}
	if utf8.RuneCountInString(buf) > maxNoOutputSentinelRunes {
		return false
	}
	norm := normalizeSentinelCandidate(buf)
	if norm == "" {
		return true
	}
	for _, sentinel := range canonicalNoOutputSentinels {
		if strings.HasPrefix(sentinel, norm) {
			return true
		}
	}
	return false
}

// IsWholeNoOutputSentinel reports whether the complete assistant output is a silent no-output sentinel.
func IsWholeNoOutputSentinel(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	if utf8.RuneCountInString(raw) > maxNoOutputSentinelRunes {
		return false
	}
	norm := normalizeSentinelCandidate(raw)
	normNoPunct := strings.TrimRight(norm, ".。!！?？")
	for _, sentinel := range canonicalNoOutputSentinels {
		if norm == sentinel || normNoPunct == sentinel {
			return true
		}
	}
	return false
}

var (
	reMDLink       = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	reMDImage      = regexp.MustCompile(`!\[([^\]]*)\]\([^)]+\)`)
	reMDFence      = regexp.MustCompile("(?s)```[^\\n]*\\n(.*?)```")
	reMDHeading    = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+`)
	reMDBlockquote = regexp.MustCompile(`(?m)^\s*>\s?`)
	reMDListMarker = regexp.MustCompile(`(?m)^\s*([-*+]|\d+\.)\s+`)
	reMDInlineCode = regexp.MustCompile("`([^`]+)`")
	reMDBoldItalic = regexp.MustCompile(`(\*\*\*|___|\*\*|__|~~)`)
)

// StripMarkdownForNotification converts markdown text into clean plain text suitable for
// native OS notifications (zero protocol tags, zero raw markdown tokens, <= 60 runes).
func StripMarkdownForNotification(raw string) string {
	s := StripHiddenProtocolTags(raw)
	if strings.TrimSpace(s) == "" {
		return ""
	}
	s = reMDFence.ReplaceAllString(s, " $1 ")
	s = reMDImage.ReplaceAllString(s, "$1")
	s = reMDLink.ReplaceAllString(s, "$1")
	s = reMDInlineCode.ReplaceAllString(s, "$1")
	s = reMDHeading.ReplaceAllString(s, "")
	s = reMDBlockquote.ReplaceAllString(s, "")
	s = reMDListMarker.ReplaceAllString(s, "")
	s = reMDBoldItalic.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "*", "")
	s = strings.Join(strings.Fields(s), " ")
	return truncateRunes(strings.TrimSpace(s), 60)
}

// SanitizeNotificationSummary prefers server-provided notification_summary and falls back to
// markdown-stripped preview text, ensuring hidden protocol tags and raw markdown never leak into OS banners.
func SanitizeNotificationSummary(summary, fallbackPreview string) string {
	if clean := StripMarkdownForNotification(summary); clean != "" {
		return clean
	}
	return StripMarkdownForNotification(fallbackPreview)
}
