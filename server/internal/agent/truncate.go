package agent

import (
	"fmt"
	"unicode/utf8"
)

const (
	DefaultMaxToolOutputRunes = 30000 // ~30KB ASCII / 30,000 UTF-8 runes
)

// TruncateToolOutput3070 performs UTF-8 rune-safe 30% head / 70% tail truncation when content exceeds maxRunes.
// It never splits multi-byte CJK or emoji runes.
func TruncateToolOutput3070(content string, maxRunes int, refID string) (out string, truncated bool, origRunes int) {
	if maxRunes <= 0 {
		maxRunes = DefaultMaxToolOutputRunes
	}
	origRunes = utf8.RuneCountInString(content)
	if origRunes <= maxRunes {
		return content, false, origRunes
	}

	runes := []rune(content)
	headLen := maxRunes * 30 / 100
	if headLen < 1 {
		headLen = 1
	}
	tailLen := maxRunes - headLen
	if tailLen < 1 {
		tailLen = 1
	}
	if headLen+tailLen > origRunes {
		return content, false, origRunes
	}

	omitted := origRunes - headLen - tailLen
	var marker string
	if refID != "" {
		marker = fmt.Sprintf(
			"\n\n... [输出过长，已安全截断中间 %d 字符（保留前 30%% + 后 70%%）；完整内容共 %d 字符已存入溢出仓 ref_id=%s，如需查看中间细节请调用 read_tool_overflow(ref_id=%q, offset=%d, limit=12000)] ...\n\n",
			omitted, origRunes, refID, refID, headLen,
		)
	} else {
		marker = fmt.Sprintf(
			"\n\n... [输出过长，已安全截断中间 %d 字符（保留前 30%% + 后 70%%，原文共 %d 字符）] ...\n\n",
			omitted, origRunes,
		)
	}

	return string(runes[:headLen]) + marker + string(runes[origRunes-tailLen:]), true, origRunes
}
