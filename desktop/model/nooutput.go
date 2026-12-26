package model

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxNoOutputSentinelRunes = 48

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
	case '"', '\'', '“', '”', '‘', '’', '`', '*', '_', '(', ')', '（', '）', '[', ']', '【', '】', '「', '」', '『', '』', '~':
		return true
	}
	return false
}

func isNoOutputTrailingPunct(r rune) bool {
	switch r {
	case '.', '。', '!', '！', '?', '？', ';', '；':
		return true
	}
	return false
}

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

// CouldBecomeNoOutputSentinel reports whether buf could still turn into one of the silent no-output
// sentinel tokens (docs/arch/v2.5.md §3.3 & server/internal/agent/nooutput.go) as more streaming tokens arrive.
func CouldBecomeNoOutputSentinel(buf string) bool {
	if utf8.RuneCountInString(buf) > maxNoOutputSentinelRunes {
		return false
	}
	trimmed := strings.TrimSpace(buf)
	if trimmed == "" {
		return true
	}
	normPrefix := normalizeNoOutputPrefix(trimmed)
	if normPrefix == "" {
		return utf8.RuneCountInString(trimmed) <= 6
	}
	for _, sentinel := range canonicalNoOutputSentinels {
		if strings.HasPrefix(sentinel, normPrefix) {
			return true
		}
	}
	return IsWholeNoOutputSentinel(trimmed)
}

// IsWholeNoOutputSentinel reports whether the complete assistant output is a silent no-output sentinel.
func IsWholeNoOutputSentinel(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if utf8.RuneCountInString(trimmed) > maxNoOutputSentinelRunes {
		return false
	}
	if strings.EqualFold(trimmed, "<fairy_no_output/>") || strings.EqualFold(trimmed, "<fairy_no_output />") {
		return true
	}
	norm := normalizeNoOutputWhole(trimmed)
	if norm == "" {
		return false
	}
	for _, sentinel := range canonicalNoOutputSentinels {
		if norm == sentinel {
			return true
		}
	}
	return false
}

var (
	reMDLink            = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	reMDImage           = regexp.MustCompile(`!\[([^\]]*)\]\([^)]+\)`)
	reMDFence           = regexp.MustCompile("(?s)```[^\\n]*\\n(.*?)```")
	reMDHeading         = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+`)
	reMDBlockquote      = regexp.MustCompile(`(?m)^\s*>\s?`)
	reMDListMarker      = regexp.MustCompile(`(?m)^\s*([-*+]|\d+\.)\s+`)
	reMDInlineCode      = regexp.MustCompile("`([^`]+)`")
	reMDBoldItalic      = regexp.MustCompile(`(\*\*\*|___|\*\*|__|~~)`)
	reNotifFillerPrefix = regexp.MustCompile(`^(?:好的|好呀|没问题|当然|明白|收到)?[，,、。！!\s]*(?:我来看一下|我来帮你看一下|我来帮你|我帮你|以下是|为你整理如下|为你汇报)[：:，,、。\s]*`)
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
	s = strings.TrimSpace(reNotifFillerPrefix.ReplaceAllString(s, ""))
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
