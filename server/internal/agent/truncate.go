package agent

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	DefaultMaxToolOutputRunes = 30000 // ~30KB ASCII / 30,000 UTF-8 runes
	HardMaxToolOutputRunes    = 32000 // Absolute safety ceiling even for self-budgeted tools with skip3070=true
	truncateNewlineSnapWindow = 200   // snap head/tail cut points to nearest newline within +/- 200 runes
	maxPreservedFooterRunes   = 2000  // Cap preserved footer block so pathological outputs cannot bypass ceiling
)

// TruncateToolOutput3070 performs UTF-8 rune-safe 30% head / 70% tail truncation when content exceeds maxRunes.
// It snaps cut points to nearby newline boundaries when available, reports omitted lines and characters,
// and appends an explicit non-complete honesty notice when truncated JSON carries false-complete flags (PM-228).
func TruncateToolOutput3070(content string, maxRunes int, refID string) (out string, truncated bool, origRunes int) {
	if maxRunes <= 0 {
		maxRunes = DefaultMaxToolOutputRunes
	}
	origRunes = utf8.RuneCountInString(content)
	if origRunes <= maxRunes {
		return content, false, origRunes
	}

	runes := []rune(content)
	headEnd := maxRunes * 30 / 100
	if headEnd < 1 {
		headEnd = 1
	}
	tailLen := maxRunes - headEnd
	if tailLen < 1 {
		tailLen = 1
	}
	tailStart := origRunes - tailLen
	if headEnd >= tailStart {
		return content, false, origRunes
	}

	// Snap headEnd and tailStart to nearest newline within +/- 200 runes for cleaner line boundaries.
	headEnd = snapHeadToNewline(runes, headEnd, tailStart-1, truncateNewlineSnapWindow)
	tailStart = snapTailToNewline(runes, tailStart, headEnd+1, truncateNewlineSnapWindow)
	if headEnd >= tailStart {
		headEnd = maxRunes * 30 / 100
		tailStart = origRunes - (maxRunes - headEnd)
	}

	omittedChars := tailStart - headEnd
	omittedLines := countNewlines(runes[headEnd:tailStart])

	lineHint := ""
	if omittedLines > 0 {
		lineHint = fmt.Sprintf("~%d lines / ", omittedLines)
	}

	var marker string
	if refID != "" {
		marker = fmt.Sprintf(
			"\n\n... [Output truncated: omitted %s%d chars from middle (kept 30%% head + 70%% tail); full %d chars stored in overflow ref_id=%s. Use read_tool_overflow(ref_id=%q, query=\"keyword\") to search or read_tool_overflow(ref_id=%q, offset=%d, limit=12000) to paginate] ...\n\n",
			lineHint, omittedChars, origRunes, refID, refID, refID, headEnd,
		)
	} else {
		marker = fmt.Sprintf(
			"\n\n... [Output truncated: omitted %s%d chars from middle (kept 30%% head + 70%% tail; original %d chars)] ...\n\n",
			lineHint, omittedChars, origRunes,
		)
	}

	out = string(runes[:headEnd]) + marker + string(runes[tailStart:])
	if HasFalseCompleteReceipt(content) {
		out += "\n\n[Note: The output above was truncated and is NOT complete. Any \"truncated\":false or \"complete\":true flags inside the partial output are invalidated—do NOT treat this as a complete result.]"
	}
	return out, true, origRunes
}

// TruncateToolOutputPreservingFooter protects self-budgeted tool outputs (such as attachment_read
// and attachment_search) from having their continuation footers destroyed by outer 30/70 truncation:
//   - When skip3070 == true and rune count <= HardMaxToolOutputRunes (32,000), returns content verbatim.
//   - When skip3070 == true and rune count > HardMaxToolOutputRunes, preserves the trailing footer block
//     (delimited by "\n---\n" or the final line) and truncates only the middle section so the output
//     stays within HardMaxToolOutputRunes.
//   - When skip3070 == false, applies TruncateToolOutput3070 using maxRunes.
func TruncateToolOutputPreservingFooter(content string, maxRunes int, skip3070 bool) string {
	if maxRunes <= 0 {
		maxRunes = DefaultMaxToolOutputRunes
	}
	origRunes := utf8.RuneCountInString(content)
	if !skip3070 {
		if origRunes <= maxRunes {
			return content
		}
		out, _, _ := TruncateToolOutput3070(content, maxRunes, "")
		return out
	}
	if origRunes <= HardMaxToolOutputRunes {
		return content
	}

	footer, bodyPart := splitPreservedFooter(content)
	footerRunes := utf8.RuneCountInString(footer)
	bodyRunes := []rune(bodyPart)

	// Reserve generous marker width first so final output never exceeds HardMaxToolOutputRunes.
	probeMarker := fmt.Sprintf(
		"\n\n... [Output exceeded %d-char hard safety limit; omitted %d chars from middle while preserving continuation footer] ...\n\n",
		HardMaxToolOutputRunes, origRunes,
	)
	markerBudget := utf8.RuneCountInString(probeMarker)
	headBudget := HardMaxToolOutputRunes - footerRunes - markerBudget
	if headBudget < 0 {
		headBudget = 0
	}
	if headBudget > len(bodyRunes) {
		headBudget = len(bodyRunes)
	}
	if headBudget > 1 {
		headBudget = snapHeadToNewline(bodyRunes, headBudget, headBudget, min(truncateNewlineSnapWindow, headBudget-1))
	}

	omitted := len(bodyRunes) - headBudget
	if omitted < 0 {
		omitted = 0
	}
	marker := fmt.Sprintf(
		"\n\n... [Output exceeded %d-char hard safety limit; omitted %d chars from middle while preserving continuation footer] ...\n\n",
		HardMaxToolOutputRunes, omitted,
	)
	out := string(bodyRunes[:headBudget]) + marker + footer
	// Final defensive clamp in case marker expanded unexpectedly.
	if utf8.RuneCountInString(out) > HardMaxToolOutputRunes {
		excess := utf8.RuneCountInString(out) - HardMaxToolOutputRunes
		trimHead := headBudget - excess
		if trimHead < 0 {
			trimHead = 0
		}
		out = string(bodyRunes[:trimHead]) + marker + footer
	}
	return out
}

func splitPreservedFooter(content string) (footer string, body string) {
	trimmedRight := strings.TrimRight(content, "\r\n")
	if idx := strings.LastIndex(trimmedRight, "\n---\n"); idx >= 0 {
		candidate := content[idx:]
		if utf8.RuneCountInString(candidate) <= maxPreservedFooterRunes {
			return candidate, content[:idx]
		}
	}
	if idx := strings.LastIndexByte(trimmedRight, '\n'); idx >= 0 {
		candidate := content[idx:]
		if utf8.RuneCountInString(candidate) <= maxPreservedFooterRunes {
			return candidate, content[:idx]
		}
	}
	runes := []rune(content)
	keep := min(len(runes), maxPreservedFooterRunes)
	return string(runes[len(runes)-keep:]), string(runes[:len(runes)-keep])
}

// HasFalseCompleteReceipt detects JSON completeness flags that would become misleading after outer truncation (PM-228).
func HasFalseCompleteReceipt(s string) bool {
	lower := strings.ToLower(s)
	flags := []string{
		`"truncated":false`,
		`"truncated": false`,
		`"complete":true`,
		`"complete": true`,
		`"stdoutcomplete":true`,
		`"stdoutcomplete": true`,
		`"stderrcomplete":true`,
		`"stderrcomplete": true`,
	}
	for _, f := range flags {
		if strings.Contains(lower, f) {
			return true
		}
	}
	return false
}

func snapHeadToNewline(runes []rune, target, maxPos, window int) int {
	best := target
	bestDist := window + 1
	lo := target - window
	if lo < 1 {
		lo = 1
	}
	hi := target + window
	if hi > maxPos {
		hi = maxPos
	}
	for i := lo; i <= hi; i++ {
		if runes[i-1] == '\n' {
			dist := i - target
			if dist < 0 {
				dist = -dist
			}
			if dist < bestDist {
				bestDist = dist
				best = i
			}
		}
	}
	return best
}

func snapTailToNewline(runes []rune, target, minPos, window int) int {
	best := target
	bestDist := window + 1
	lo := target - window
	if lo < minPos {
		lo = minPos
	}
	hi := target + window
	if hi > len(runes)-1 {
		hi = len(runes) - 1
	}
	for i := lo; i <= hi; i++ {
		if i > 0 && runes[i-1] == '\n' {
			dist := i - target
			if dist < 0 {
				dist = -dist
			}
			if dist < bestDist {
				bestDist = dist
				best = i
			}
		}
	}
	return best
}

func countNewlines(runes []rune) int {
	n := 0
	for _, r := range runes {
		if r == '\n' {
			n++
		}
	}
	return n
}
