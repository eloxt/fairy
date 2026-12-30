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

	// Common inline and break HTML tags (require valid key=value attributes so code comparisons
	// like "a<b && c>d" and generics like "Vec<A>" or "Map<K, V>" are never misclassified as HTML).
	htmlAttrPattern  = `(?:\s+[a-zA-Z_:][-a-zA-Z0-9_:.]*\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'=<>` + "`" + `&]+))`
	reHTMLBreakTags  = regexp.MustCompile(`(?i)<(?:/(?:br|p|div|hr|li|tr|td|th|pre)\s*|(?:br|p|div|hr|li|tr|td|th|pre)` + htmlAttrPattern + `*\s*/?)>`)
	reHTMLInlineTags = regexp.MustCompile(`(?i)<(?:/(?:b|strong|i|em|u|s|del|code|span|sub|sup|small|mark|a)\s*|a` + htmlAttrPattern + `+\s*/?|(?:b|strong|i|em|u|s|del|code|span|sub|sup|small|mark)` + htmlAttrPattern + `*\s*/?)>`)

	// Markdown images and links (complete and truncated at tail, supporting one level of balanced parens in URLs).
	reMDImage          = regexp.MustCompile(`!\[([^\]]*)\]\((?:\([^()\s]*\)|[^()\s])*(?:[ \t]+"[^"]*")?\)`)
	reMDImageTruncated = regexp.MustCompile(`!\[([^\]]*)\]\((?:\([^()\s]*\)|[^()\s])*\(?[^()\s]*$`)
	reMDLink           = regexp.MustCompile(`\[([^\]]+)\]\((?:\([^()\s]*\)|[^()\s])*(?:[ \t]+"[^"]*")?\)`)
	reMDLinkTruncated  = regexp.MustCompile(`\[([^\]]+)\]\((?:\([^()\s]*\)|[^()\s])*\(?[^()\s]*$`)

	// Inline code spans.
	reMDInlineCode = regexp.MustCompile("`+([^`]+)`+")

	// Markdown tables.
	reMDTableSepLine       = regexp.MustCompile(`(?m)^[ \t]*\|?(?:[ \t]*:?-{2,}:?[ \t]*\|)+[ \t]*:?-{2,}:?[ \t]*\|?[ \t]*$`)
	reMDTableSepSingleLine = regexp.MustCompile(`(?m)^[ \t]*\|?[ \t]*:?-{3,}:?[ \t]*\|?[ \t]*$`)
	reMDTableSepInline     = regexp.MustCompile(`\|[ \t]*:?-{2,}:?[ \t]*(?:\|[ \t]*:?-{2,}:?[ \t]*)+\|?`)

	// Line-start block markers (applied iteratively per line to handle nested quotes/lists/headings).
	reLineBlockquote = regexp.MustCompile(`^[ \t]*>[ \t]?`)
	reLineHeading    = regexp.MustCompile(`^[ \t]{0,3}#{1,6}(?:[ \t]+|$)`)
	reLineTaskList   = regexp.MustCompile(`^[ \t]*[-*+][ \t]+\[[ xX]\][ \t]+`)
	reLineUnordered  = regexp.MustCompile(`^[ \t]*[-*+][ \t]+`)
	reLineOrdered    = regexp.MustCompile(`^[ \t]*\d+[.)][ \t]+`)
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
	hasBacktickFence := strings.Contains(s, "```")
	hasTildeFence := strings.Contains(s, "~~~")
	if hasBacktickFence || hasTildeFence {
		if hasBacktickFence {
			s = reFenceBacktickClosed.ReplaceAllString(s, " $1 ")
		}
		if hasTildeFence {
			s = reFenceTildeClosed.ReplaceAllString(s, " $1 ")
		}
		if hasBacktickFence {
			s = reFenceBacktickUnclosed.ReplaceAllString(s, " $1 ")
		}
		if hasTildeFence {
			s = reFenceTildeUnclosed.ReplaceAllString(s, " $1 ")
		}
		if hasBacktickFence {
			s = reFenceBacktickInline.ReplaceAllString(s, " $1 ")
			s = reFenceBacktickTail.ReplaceAllString(s, "")
		}
		if hasTildeFence {
			s = reFenceTildeTail.ReplaceAllString(s, "")
		}
		if hasBacktickFence {
			s = reFenceBacktickFlat.ReplaceAllString(s, " ")
		}
		if hasTildeFence {
			s = reFenceTildeFlat.ReplaceAllString(s, " ")
		}
		if hasBacktickFence {
			s = strings.ReplaceAll(s, "```", " ")
		}
		if hasTildeFence {
			s = strings.ReplaceAll(s, "~~~", " ")
		}
	}

	// 2. Common HTML break and inline formatting tags.
	s = stripHTMLTags(s)

	// 3. Markdown images first, then links (so linked images unwrap cleanly); also handle truncated tails.
	if strings.Contains(s, "](") {
		s = reMDImage.ReplaceAllString(s, "$1")
		s = reMDImageTruncated.ReplaceAllString(s, "$1")
		s = reMDLink.ReplaceAllString(s, "$1")
		s = reMDLinkTruncated.ReplaceAllString(s, "$1")
	}

	// 4. Inline code spans and any orphaned backticks from truncation.
	if strings.ContainsRune(s, '`') {
		s = reMDInlineCode.ReplaceAllString(s, "$1")
		s = strings.ReplaceAll(s, "`", "")
	}

	// 5. Table separator rows and table cell pipes.
	if strings.ContainsRune(s, '|') {
		s = reMDTableSepLine.ReplaceAllString(s, "")
		if strings.Contains(s, "---") {
			s = reMDTableSepSingleLine.ReplaceAllString(s, "")
		}
		s = reMDTableSepInline.ReplaceAllString(s, " ")
		s = strings.ReplaceAll(s, "|", " ")
	} else if strings.Contains(s, "---") {
		s = reMDTableSepSingleLine.ReplaceAllString(s, "")
	}

	// 6. Per-line horizontal rules and block prefixes (headings, blockquotes, task lists, lists).
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if isHorizontalRuleLine(line) {
			lines[i] = ""
			continue
		}
		lines[i] = stripLinePrefixes(line)
	}
	s = strings.Join(lines, "\n")

	// 7. Bold, strikethrough, double-underscore, paired italic *text*, and boundary _text_.
	if strings.Contains(s, "**") {
		s = strings.ReplaceAll(s, "***", "")
		s = strings.ReplaceAll(s, "**", "")
	}
	if strings.Contains(s, "~~") {
		s = strings.ReplaceAll(s, "~~", "")
	}
	s = stripDoubleUnderscore(s)
	s = stripPairedStarItalic(s)
	s = stripBoundaryUnderscoreItalic(s)

	// 8. Collapse all whitespace/newlines into single spaces.
	return strings.Join(strings.Fields(s), " ")
}

func stripHTMLTags(s string) string {
	if !strings.ContainsRune(s, '<') {
		return s
	}
	s = replaceHTMLTags(s, reHTMLBreakTags, " ")
	s = replaceHTMLTags(s, reHTMLInlineTags, "")
	return s
}

func replaceHTMLTags(s string, re *regexp.Regexp, repl string) string {
	matches := re.FindAllStringIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var lower string
	var lastClose [26]int
	for i := range lastClose {
		lastClose[i] = -2
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		// Protect generic type parameters and code comparisons (e.g., Box<B>, Pin<P>, a<b>c):
		// a bare single-letter opening tag immediately after an ASCII word char is only stripped
		// when it is lowercase and has a matching closing tag later in the string.
		if end-start == 3 && start > 0 && isASCIIWord(rune(s[start-1])) && s[start+1] != '/' {
			ch := s[start+1]
			if ch >= 'A' && ch <= 'Z' {
				continue
			}
			if ch >= 'a' && ch <= 'z' {
				idx := int(ch - 'a')
				if lastClose[idx] == -2 {
					if lower == "" {
						lower = strings.ToLower(s)
					}
					lastClose[idx] = strings.LastIndex(lower, "</"+string(ch)+">")
				}
				if lastClose[idx] < end {
					continue
				}
			}
		}
		b.WriteString(s[last:start])
		b.WriteString(repl)
		last = end
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func stripHiddenProtocolTags(raw string) string {
	if raw == "" || !strings.ContainsRune(raw, '<') {
		return raw
	}
	s := raw
	if strings.Contains(s, "<fairy_") {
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
	}
	if strings.Contains(s, "</fairy_") {
		for _, closeTag := range []string{"</fairy_status>", "</fairy_internal>", "</fairy_notification>"} {
			s = strings.ReplaceAll(s, closeTag, "")
		}
	}
	// Strip partial opening or closing protocol tag at the tail (e.g. "<fai", "<fairy_sta", "</fairy_sta").
	// Require at least 3 chars ("<fa" / "</f" or longer) so normal "<" text such as "x < 10" or "a <" is untouched.
	if idx := strings.LastIndex(s, "<"); idx >= 0 {
		tail := s[idx:]
		if len(tail) >= 3 {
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
	}
	return s
}

func isHorizontalRuleLine(line string) bool {
	count := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ', '\t':
		case '-', '*', '_':
			count++
		default:
			return false
		}
	}
	return count >= 3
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
// expressions with spaces such as "2 * 3 = 6". Runs in strict O(n) time: if a scan to
// lineEnd finds no valid closer, no later opener on that line can find one either.
func stripPairedStarItalic(s string) string {
	if !strings.ContainsRune(s, '*') {
		return s
	}
	runes := []rune(s)
	n := len(runes)
	var b strings.Builder
	b.Grow(len(s))
	noCloserUntil := -1
	for i := 0; i < n; {
		if i >= noCloserUntil && runes[i] == '*' && i+1 < n && !unicode.IsSpace(runes[i+1]) && runes[i+1] != '*' {
			closeIdx := -1
			lineEnd := n
			for j := i + 1; j < n; j++ {
				if runes[j] == '\n' {
					lineEnd = j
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
			noCloserUntil = lineEnd
		}
		b.WriteRune(runes[i])
		i++
	}
	return b.String()
}

// stripBoundaryUnderscoreItalic strips paired _text_ italic spans only at non-ASCII-word
// boundaries so snake_case identifiers like "foo_bar_baz" and "allow_shell_exec" remain intact.
// Runs in strict O(n) time via per-line noCloserUntil tracking.
func stripBoundaryUnderscoreItalic(s string) string {
	if !strings.ContainsRune(s, '_') {
		return s
	}
	runes := []rune(s)
	n := len(runes)
	var b strings.Builder
	b.Grow(len(s))
	noCloserUntil := -1
	for i := 0; i < n; {
		if i >= noCloserUntil && runes[i] == '_' {
			prevWord := i > 0 && isASCIIWord(runes[i-1])
			if !prevWord && i+1 < n && !unicode.IsSpace(runes[i+1]) && runes[i+1] != '_' {
				closeIdx := -1
				lineEnd := n
				for j := i + 1; j < n; j++ {
					if runes[j] == '\n' {
						lineEnd = j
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
				noCloserUntil = lineEnd
			}
		}
		b.WriteRune(runes[i])
		i++
	}
	return b.String()
}
