package agent

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	DefaultMaxToolOutputRunes = 30000 // ~30KB ASCII / 30,000 UTF-8 runes
	truncateNewlineSnapWindow = 200   // snap head/tail cut points to nearest newline within +/- 200 runes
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
		lineHint = fmt.Sprintf("约 %d 行 / ", omittedLines)
	}

	var marker string
	if refID != "" {
		marker = fmt.Sprintf(
			"\n\n... [输出过长，已安全截断中间 %s%d 字符（保留前 30%% + 后 70%%）；完整内容共 %d 字符已存入溢出仓 ref_id=%s，可用 read_tool_overflow(ref_id=%q, query=\"关键词\") 定向搜索或 read_tool_overflow(ref_id=%q, offset=%d, limit=12000) 分段读取] ...\n\n",
			lineHint, omittedChars, origRunes, refID, refID, refID, headEnd,
		)
	} else {
		marker = fmt.Sprintf(
			"\n\n... [输出过长，已安全截断中间 %s%d 字符（保留前 30%% + 后 70%%，原文共 %d 字符）] ...\n\n",
			lineHint, omittedChars, origRunes,
		)
	}

	out = string(runes[:headEnd]) + marker + string(runes[tailStart:])
	if HasFalseCompleteReceipt(content) {
		out += "\n\n[注意：上方输出已被截断，并非完整结果；若片段中包含 \"truncated\":false 或 \"complete\":true 等标记，均已失效，请勿将其视为完整结论。]"
	}
	return out, true, origRunes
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
