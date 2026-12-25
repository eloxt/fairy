package clienttools

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	MaxDiffPreviewLines     = 80
	MaxDiffPreviewLineRunes = 512
	MaxDiffPreviewBytes     = 32 * 1024
	MaxLocalOutputRunes     = 30000
	MaxLocalRawOutputRunes  = 160000
	LocalTruncHeadPercent   = 30
)

// UnifiedDiffResult holds structured diff statistics and compact preview text.
type UnifiedDiffResult struct {
	LinesAdded     int
	LinesRemoved   int
	DiffTotalLines int
	DiffPreview    string
}

type diffOpKind uint8

const (
	diffOpEqual diffOpKind = iota
	diffOpDelete
	diffOpInsert
)

type diffOp struct {
	kind diffOpKind
	line string
}

// ComputeUnifiedDiff produces a compact unified diff with context lines, accurate
// +added/-removed line counts, total diff lines, and a preview capped at MaxDiffPreviewLines.
func ComputeUnifiedDiff(relPath, oldText, newText string) UnifiedDiffResult {
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)

	if len(oldLines) == 0 && len(newLines) == 0 {
		return UnifiedDiffResult{}
	}

	ops := diffLines(oldLines, newLines)

	var added, removed int
	for _, op := range ops {
		switch op.kind {
		case diffOpInsert:
			added++
		case diffOpDelete:
			removed++
		}
	}

	if added == 0 && removed == 0 {
		return UnifiedDiffResult{}
	}

	const contextRadius = 3
	// Mark indices in ops that are within contextRadius of any edit.
	keep := make([]bool, len(ops))
	for i, op := range ops {
		if op.kind == diffOpEqual {
			continue
		}
		lo := i - contextRadius
		if lo < 0 {
			lo = 0
		}
		hi := i + contextRadius
		if hi >= len(ops) {
			hi = len(ops) - 1
		}
		for j := lo; j <= hi; j++ {
			keep[j] = true
		}
	}

	var outLines []string
	if relPath != "" {
		outLines = append(outLines, "--- a/"+relPath, "+++ b/"+relPath)
	}

	oldLineNo := 1
	newLineNo := 1
	i := 0
	for i < len(ops) {
		if !keep[i] {
			if ops[i].kind == diffOpEqual || ops[i].kind == diffOpDelete {
				oldLineNo++
			}
			if ops[i].kind == diffOpEqual || ops[i].kind == diffOpInsert {
				newLineNo++
			}
			i++
			continue
		}

		// Start of a hunk
		hunkOldStart := oldLineNo
		hunkNewStart := newLineNo
		hunkOldCount := 0
		hunkNewCount := 0
		var hunkBody []string

		for i < len(ops) && keep[i] {
			op := ops[i]
			switch op.kind {
			case diffOpEqual:
				hunkBody = append(hunkBody, " "+op.line)
				oldLineNo++
				newLineNo++
				hunkOldCount++
				hunkNewCount++
			case diffOpDelete:
				hunkBody = append(hunkBody, "-"+op.line)
				oldLineNo++
				hunkOldCount++
			case diffOpInsert:
				hunkBody = append(hunkBody, "+"+op.line)
				newLineNo++
				hunkNewCount++
			}
			i++
		}

		header := fmt.Sprintf("@@ -%d,%d +%d,%d @@", hunkOldStart, hunkOldCount, hunkNewStart, hunkNewCount)
		outLines = append(outLines, header)
		outLines = append(outLines, hunkBody...)
	}

	totalLines := len(outLines)
	previewLines := outLines
	lineCountTruncated := false
	if len(previewLines) > MaxDiffPreviewLines {
		previewLines = previewLines[:MaxDiffPreviewLines]
		lineCountTruncated = true
	}

	preview := buildBoundedDiffPreview(previewLines, lineCountTruncated)

	return UnifiedDiffResult{
		LinesAdded:     added,
		LinesRemoved:   removed,
		DiffTotalLines: totalLines,
		DiffPreview:    preview,
	}
}

func truncateDiffPreviewLine(line string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(line) <= maxRunes {
		return line
	}
	runes := []rune(line)
	if maxRunes <= 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

func buildBoundedDiffPreview(lines []string, lineCountTruncated bool) string {
	const truncNotice = "\n...（变更预览内容较长，已截断）"
	maxBytes := MaxDiffPreviewBytes
	var sb strings.Builder
	byteTruncated := false

	for idx, rawLine := range lines {
		line := truncateDiffPreviewLine(rawLine, MaxDiffPreviewLineRunes)
		sepLen := 0
		if idx > 0 {
			sepLen = 1
		}
		// Reserve space for truncation notice if there are more lines or if this line overflows.
		reserve := 0
		if idx < len(lines)-1 || lineCountTruncated {
			reserve = len(truncNotice)
		}
		if sb.Len()+sepLen+len(line)+reserve > maxBytes {
			// Fit whatever UTF-8 prefix of this line fits if we haven't written anything yet.
			if sb.Len() == 0 {
				avail := maxBytes - len(truncNotice)
				if avail > 0 {
					sb.WriteString(truncateUTF8BytesDiff(line, avail))
				}
			}
			byteTruncated = true
			break
		}
		if idx > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(line)
	}

	if byteTruncated && sb.Len()+len(truncNotice) <= maxBytes {
		sb.WriteString(truncNotice)
	}
	return sb.String()
}

func truncateUTF8BytesDiff(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	b := []byte(s[:maxBytes])
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return string(b)
}

func splitDiffLines(text string) []string {
	if text == "" {
		return nil
	}
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// diffLines computes line-level edit operations using prefix/suffix trimming + LCS DP
// with a bounded-memory fallback for very large files.
func diffLines(a, b []string) []diffOp {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}

	midA := a[prefix : len(a)-suffix]
	midB := b[prefix : len(b)-suffix]

	ops := make([]diffOp, 0, len(a)+len(b))
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{kind: diffOpEqual, line: a[i]})
	}

	const maxDPCells = 2_000_000
	if len(midA) == 0 {
		for _, line := range midB {
			ops = append(ops, diffOp{kind: diffOpInsert, line: line})
		}
	} else if len(midB) == 0 {
		for _, line := range midA {
			ops = append(ops, diffOp{kind: diffOpDelete, line: line})
		}
	} else if len(midA)*len(midB) > maxDPCells {
		// Bounded fallback for gigantic diffs: emit all deletions then insertions.
		for _, line := range midA {
			ops = append(ops, diffOp{kind: diffOpDelete, line: line})
		}
		for _, line := range midB {
			ops = append(ops, diffOp{kind: diffOpInsert, line: line})
		}
	} else {
		ops = append(ops, lcsDiff(midA, midB)...)
	}

	for i := len(a) - suffix; i < len(a); i++ {
		ops = append(ops, diffOp{kind: diffOpEqual, line: a[i]})
	}
	return ops
}

func lcsDiff(a, b []string) []diffOp {
	n, m := len(a), len(b)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var ops []diffOp
	i, j := 0, 0
	for i < n && j < m {
		if a[i] == b[j] {
			ops = append(ops, diffOp{kind: diffOpEqual, line: a[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			ops = append(ops, diffOp{kind: diffOpDelete, line: a[i]})
			i++
		} else {
			ops = append(ops, diffOp{kind: diffOpInsert, line: b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, diffOp{kind: diffOpDelete, line: a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, diffOp{kind: diffOpInsert, line: b[j]})
	}
	return ops
}

// TruncateUTF83070 truncates s safely on UTF-8 rune boundaries using the 30% head + 70% tail
// policy mandated by Fairy V2.4 (30,000 runes default).
func TruncateUTF83070(s string, maxRunes int) (string, bool) {
	if maxRunes <= 0 {
		maxRunes = MaxLocalOutputRunes
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s, false
	}
	headLen := (maxRunes * LocalTruncHeadPercent) / 100
	if headLen < 1 {
		headLen = 1
	}
	tailLen := maxRunes - headLen
	if tailLen < 1 {
		tailLen = 1
	}
	omitted := len(runes) - headLen - tailLen
	marker := fmt.Sprintf("\n\n...[已省略中间 %d 字符，保留首 30%% 与尾 70%% 关键内容]...\n\n", omitted)
	return string(runes[:headLen]) + marker + string(runes[len(runes)-tailLen:]), true
}
