package textutil

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	// Fenced code blocks (``` or ~~~), both closed and unclosed due to truncation.
	reFenceBacktickClosed   = regexp.MustCompile("(?s)```[^\\n]*\\n(.*?)\\n?[ \\t]*```")
	reFenceTildeClosed      = regexp.MustCompile("(?s)~~~[^\\n]*\\n(.*?)\\n?[ \\t]*~~~")
	reFenceBacktickUnclosed = regexp.MustCompile("(?s)```[^\\n]*\\n(.*)$")
	reFenceTildeUnclosed    = regexp.MustCompile("(?s)~~~[^\\n]*\\n(.*)$")
	reFenceBacktickInline   = regexp.MustCompile("`{3,}([^`]+)`{3,}")
	reFenceBacktickTail     = regexp.MustCompile("`{3,}[a-zA-Z0-9_+#.-]*(?:\\.{3}|…)?[ \\t]*$")
	reFenceTildeTail        = regexp.MustCompile("~{3,}[a-zA-Z0-9_+#.-]*(?:\\.{3}|…)?[ \\t]*$")
	reFenceBacktickFlat     = regexp.MustCompile("(^|\\s)`{3,}(?:[a-zA-Z][a-zA-Z0-9_+#.-]{0,15})?(?:\\s|$)")
	reFenceTildeFlat        = regexp.MustCompile("(^|\\s)~{3,}(?:[a-zA-Z][a-zA-Z0-9_+#.-]{0,15})?(?:\\s|$)")

	// Common inline and break HTML tags.
	reHTMLBreakTags  = regexp.MustCompile(`(?i)</?(?:br|p|div|hr|li|tr|td|th|pre)\b[^>]*>`)
	reHTMLInlineTags = regexp.MustCompile(`(?i)</?(?:b|strong|i|em|u|s|del|code|span|sub|sup|small|mark|a)\b[^>]*>`)

	// Markdown images and links (complete and truncated at tail).
	reMDImage          = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	reMDImageTruncated = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*$`)
	reMDLink           = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	reMDLinkTruncated  = regexp.MustCompile(`\[([^\]]+)\]\([^)]*$`)

	// Inline code spans.
	reMDInlineCode = regexp.MustCompile("`+([^`]+)`+")

	// Markdown tables and horizontal rules.
	reMDTableSepLine       = regexp.MustCompile(`(?m)^[ \t]*\|?(?:[ \t]*:?-{2,}:?[ \t]*\|)+[ \t]*:?-{2,}:?[ \t]*\|?[ \t]*$`)
	reMDTableSepSingleLine = regexp.MustCompile(`(?m)^[ \t]*\|?[ \t]*:?-{3,}:?[ \t]*\|?[ \t]*$`)
	reMDTableSepInline     = regexp.MustCompile(`\|[ \t]*:?-{2,}:?[ \t]*(?:\|[ \t]*:?-{2,}:?[ \t]*)+\|?`)
	reMDHorizontalRule     = regexp.MustCompile(`(?m)^[ \t]*(?:[-*_][ \t]*){3,}$`)

	// Line-start block markers (applied iteratively per line to handle nested quotes/lists/headings).
	reLineBlockquote = regexp.MustCompile(`^[ \t]*>[ \t]?`)
	reLineHeading    = regexp.MustCompile(`^[ \t]{0,3}#{1,6}(?:[ \t]+|$)`)
	reLineTaskList   = regexp.MustCompile(`^[ \t]*[-*+][ \t]+\[[ xX]\][ \t]+`)
	reLineUnordered  = regexp.MustCompile(`^[ \t]*[-*+][ \t]+`)
	reLineOrdered    = regexp.MustCompile(`^[ \t]*\d+[.)][ \t]+`)

	// Unambiguous multi-char emphasis / strikethrough markers (including truncated remnants).
	reMultiEmphasis = regexp.MustCompile(`(\*\*\*|\*\*|~~)`)
)

// StripMarkdownForPreview converts Markdown text into clean, single-line plain text
// suitable for sidebar bot previews, search snippets, and SSE preview payloads.
//
// It strips hidden Fairy protocol tags, fenced/inline code markers (including truncated tails),
// Markdown links/images (preserving visible text/alt), headings, blockquotes, lists, task lists,
// tables, horizontal rules, common inline HTML tags, and emphasis markers while preserving:
//   - business bracket prefixes such as "[图片]", "[文档] spec.pdf", and "[待回答]";
//   - underscores inside identifiers (e.g., "foo_bar_baz", "allow_shell_exec");
//   - normal conversational openings (no filler-prefix stripping).
func StripMarkdownForPreview(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}

	s := stripHiddenProtocolTags(raw)
	if strings.TrimSpace(s) == "" {
		return ""
	}

	// Normalize line endings so line-based rules behave identically across platforms.
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")

	// 1. Fenced code blocks (closed, unclosed multi-line, inline, and flattened legacy tails).
	s = reFenceBacktickClosed.ReplaceAllString(s, " $1 ")
	s = reFenceTildeClosed.ReplaceAllString(s, " $1 ")
	s = reFenceBacktickUnclosed.ReplaceAllString(s, " $1 ")
	s = reFenceTildeUnclosed.ReplaceAllString(s, " $1 ")
	s = reFenceBacktickInline.ReplaceAllString(s, " $1 ")
	s = reFenceBacktickTail.ReplaceAllString(s, "")
	s = reFenceTildeTail.ReplaceAllString(s, "")
	s = reFenceBacktickFlat.ReplaceAllString(s, " ")
	s = reFenceTildeFlat.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "```", " ")
	s = strings.ReplaceAll(s, "~~~", " ")

	// 2. Common HTML break and inline formatting tags.
	s = reHTMLBreakTags.ReplaceAllString(s, " ")
	s = reHTMLInlineTags.ReplaceAllString(s, "")

	// 3. Markdown images first, then links (so linked images unwrap cleanly); also handle truncated tails.
	s = reMDImage.ReplaceAllString(s, "$1")
	s = reMDImageTruncated.ReplaceAllString(s, "$1")
	s = reMDLink.ReplaceAllString(s, "$1")
	s = reMDLinkTruncated.ReplaceAllString(s, "$1")

	// 4. Inline code spans and any orphaned backticks from truncation.
	s = reMDInlineCode.ReplaceAllString(s, "$1")
	s = strings.ReplaceAll(s, "`", "")

	// 5. Table separator rows, horizontal rules, and table cell pipes.
	s = reMDTableSepLine.ReplaceAllString(s, "")
	s = reMDTableSepSingleLine.ReplaceAllString(s, "")
	s = reMDTableSepInline.ReplaceAllString(s, " ")
	s = reMDHorizontalRule.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "|", " ")

	// 6. Per-line block prefixes (headings, blockquotes, task lists, unordered/ordered lists).
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = stripLinePrefixes(line)
	}
	s = strings.Join(lines, "\n")

	// 7. Bold, strikethrough, double-underscore, paired italic *text*, and boundary _text_.
	s = reMultiEmphasis.ReplaceAllString(s, "")
	s = stripDoubleUnderscore(s)
	s = stripPairedStarItalic(s)
	s = stripBoundaryUnderscoreItalic(s)

	// 8. Collapse all whitespace/newlines into single spaces.
	return strings.Join(strings.Fields(s), " ")
}

func stripHiddenProtocolTags(raw string) string {
	if raw == "" || !strings.Contains(raw, "<fairy_") {
		return raw
	}
	s := raw
	for _, selfClosing := range []string{"<fairy_no_output/>", "<fairy_no_output />"} {
		s = strings.ReplaceAll(s, selfClosing, "")
	}
	for _, tag := range []string{"fairy_status", "fairy_internal", "fairy_notification"} {
		openTag := "<" + tag + ">"
		closeTag := "</" + tag + ">"
		for {
			start := strings.Index(s, openTag)
			if start < 0 {
				break
			}
			end := strings.Index(s[start+len(openTag):], closeTag)
			if end < 0 {
				s = s[:start]
				break
			}
			s = s[:start] + s[start+len(openTag)+end+len(closeTag):]
		}
	}
	// Strip partial opening or closing protocol tag at the tail (e.g. "<fairy_sta", "<fairy_no_o").
	if idx := strings.LastIndex(s, "<"); idx >= 0 {
		tail := s[idx:]
		for _, candidate := range []string{
			"<fairy_status>", "</fairy_status>",
			"<fairy_internal>", "</fairy_internal>",
			"<fairy_notification>", "</fairy_notification>",
			"<fairy_no_output/>", "<fairy_no_output />",
		} {
			if strings.HasPrefix(candidate, tail) {
				s = s[:idx]
				break
			}
		}
	}
	return s
}

func stripLinePrefixes(line string) string {
	cur := line
	for pass := 0; pass < 4; pass++ {
		next := cur
		next = reLineBlockquote.ReplaceAllString(next, "")
		next = reLineHeading.ReplaceAllString(next, "")
		next = reLineTaskList.ReplaceAllString(next, "")
		next = reLineUnordered.ReplaceAllString(next, "")
		next = reLineOrdered.ReplaceAllString(next, "")
		if next == cur {
			break
		}
		cur = next
	}
	return cur
}

func isASCIIWord(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// stripDoubleUnderscore removes "__" emphasis markers (including truncated remnants)
// unless strictly embedded between ASCII word characters on both sides (e.g., "foo__bar").
func stripDoubleUnderscore(s string) string {
	if !strings.Contains(s, "__") {
		return s
	}
	runes := []rune(s)
	n := len(runes)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < n; {
		if i+1 < n && runes[i] == '_' && runes[i+1] == '_' {
			prevWord := i > 0 && isASCIIWord(runes[i-1])
			nextWord := i+2 < n && isASCIIWord(runes[i+2])
			if prevWord && nextWord {
				b.WriteString("__")
			}
			i += 2
			continue
		}
		b.WriteRune(runes[i])
		i++
	}
	return b.String()
}

// stripPairedStarItalic strips paired *text* italic spans while preserving arithmetic
// expressions with spaces such as "2 * 3 = 6".
func stripPairedStarItalic(s string) string {
	if !strings.ContainsRune(s, '*') {
		return s
	}
	runes := []rune(s)
	n := len(runes)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < n; {
		if runes[i] == '*' && i+1 < n && !unicode.IsSpace(runes[i+1]) && runes[i+1] != '*' {
			closeIdx := -1
			for j := i + 1; j < n; j++ {
				if runes[j] == '\n' {
					break
				}
				if runes[j] == '*' && !unicode.IsSpace(runes[j-1]) && runes[j-1] != '*' {
					closeIdx = j
					break
				}
			}
			if closeIdx > i+1 {
				for k := i + 1; k < closeIdx; k++ {
					b.WriteRune(runes[k])
				}
				i = closeIdx + 1
				continue
			}
		}
		b.WriteRune(runes[i])
		i++
	}
	return b.String()
}

// stripBoundaryUnderscoreItalic strips paired _text_ italic spans only at non-ASCII-word
// boundaries so snake_case identifiers like "foo_bar_baz" and "allow_shell_exec" remain intact.
func stripBoundaryUnderscoreItalic(s string) string {
	if !strings.ContainsRune(s, '_') {
		return s
	}
	runes := []rune(s)
	n := len(runes)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < n; {
		if runes[i] == '_' {
			prevWord := i > 0 && isASCIIWord(runes[i-1])
			if !prevWord && i+1 < n && !unicode.IsSpace(runes[i+1]) && runes[i+1] != '_' {
				closeIdx := -1
				for j := i + 1; j < n; j++ {
					if runes[j] == '\n' {
						break
					}
					if runes[j] == '_' {
						nextWord := j+1 < n && isASCIIWord(runes[j+1])
						if !unicode.IsSpace(runes[j-1]) && runes[j-1] != '_' && !nextWord {
							closeIdx = j
							break
						}
					}
				}
				if closeIdx > i+1 {
					for k := i + 1; k < closeIdx; k++ {
						b.WriteRune(runes[k])
					}
					i = closeIdx + 1
					continue
				}
			}
		}
		b.WriteRune(runes[i])
		i++
	}
	return b.String()
}
