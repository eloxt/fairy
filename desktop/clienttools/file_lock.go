package clienttools

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

type pathLockEntry struct {
	mu   sync.Mutex
	refs int
}

// pathLockTable serializes concurrent write/edit operations targeting the same canonical file path
// while freeing idle entries so long-running desktop sessions never leak mutexes.
type pathLockTable struct {
	mu      sync.Mutex
	entries map[string]*pathLockEntry
}

func newPathLockTable() *pathLockTable {
	return &pathLockTable{
		entries: make(map[string]*pathLockEntry),
	}
}

func normalizeLockPath(realPath string) string {
	clean := filepath.Clean(strings.TrimSpace(realPath))
	if clean == "" || clean == "." {
		return clean
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
		clean = filepath.Clean(resolved)
	} else {
		dir := filepath.Dir(clean)
		base := filepath.Base(clean)
		if resolvedDir, dErr := filepath.EvalSymlinks(dir); dErr == nil && resolvedDir != "" {
			clean = filepath.Clean(filepath.Join(resolvedDir, base))
		}
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		clean = strings.ToLower(clean)
	}
	return clean
}

// Lock acquires an exclusive lock for the normalized file path and returns an idempotent unlock function.
func (t *pathLockTable) Lock(realPath string) func() {
	if t == nil {
		return func() {}
	}
	key := normalizeLockPath(realPath)
	t.mu.Lock()
	if t.entries == nil {
		t.entries = make(map[string]*pathLockEntry)
	}
	ent := t.entries[key]
	if ent == nil {
		ent = &pathLockEntry{}
		t.entries[key] = ent
	}
	ent.refs++
	t.mu.Unlock()

	ent.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			ent.mu.Unlock()
			t.mu.Lock()
			ent.refs--
			if ent.refs <= 0 && t.entries[key] == ent {
				delete(t.entries, key)
			}
			t.mu.Unlock()
		})
	}
}

type fileEditSpan struct {
	startByte int
	endByte   int
	lineNo    int // 1-based start line
}

func detectFileEOL(content string) string {
	if strings.Contains(content, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

// applyFileEOL normalizes line endings in s to eol without ever creating "\r\r\n".
func applyFileEOL(s, eol string) string {
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	if eol == "\r\n" {
		return strings.ReplaceAll(norm, "\n", "\r\n")
	}
	return norm
}

type rawLineSpan struct {
	text       string // line text without trailing \r or \n
	startByte  int
	endText    int // byte offset right after line text (before EOL)
	endWithEOL int // byte offset right after EOL
}

func splitLinesWithOffsets(content string) []rawLineSpan {
	if content == "" {
		return nil
	}
	var lines []rawLineSpan
	start := 0
	for i := 0; i < len(content); i++ {
		if content[i] == '\n' {
			endText := i
			if endText > start && content[endText-1] == '\r' {
				endText--
			}
			lines = append(lines, rawLineSpan{
				text:       content[start:endText],
				startByte:  start,
				endText:    endText,
				endWithEOL: i + 1,
			})
			start = i + 1
		}
	}
	if start < len(content) {
		endText := len(content)
		if endText > start && content[endText-1] == '\r' {
			endText--
		}
		lines = append(lines, rawLineSpan{
			text:       content[start:endText],
			startByte:  start,
			endText:    endText,
			endWithEOL: len(content),
		})
	}
	return lines
}

func lineNumberAtByte(content string, byteOffset int) int {
	if byteOffset <= 0 {
		return 1
	}
	if byteOffset > len(content) {
		byteOffset = len(content)
	}
	return 1 + strings.Count(content[:byteOffset], "\n")
}

func formatLineNumbers(spans []fileEditSpan) string {
	parts := make([]string, 0, len(spans))
	for _, sp := range spans {
		parts = append(parts, strconv.Itoa(sp.lineNo))
	}
	return strings.Join(parts, ", ")
}

func findExactSpans(content, needle string) []fileEditSpan {
	if needle == "" {
		return nil
	}
	var spans []fileEditSpan
	offset := 0
	for {
		idx := strings.Index(content[offset:], needle)
		if idx < 0 {
			break
		}
		start := offset + idx
		end := start + len(needle)
		spans = append(spans, fileEditSpan{
			startByte: start,
			endByte:   end,
			lineNo:    lineNumberAtByte(content, start),
		})
		offset = end
	}
	return spans
}

// buildNormalizedWithByteMap converts \r\n and standalone \r in content to \n while recording
// the exact original byte index for every byte position in the normalized string (len(norm)+1 entries).
func buildNormalizedWithByteMap(content string) (string, []int) {
	var sb strings.Builder
	sb.Grow(len(content))
	origMap := make([]int, 0, len(content)+1)
	for i := 0; i < len(content); i++ {
		if content[i] == '\r' {
			if i+1 < len(content) && content[i+1] == '\n' {
				origMap = append(origMap, i)
				sb.WriteByte('\n')
				i++
				continue
			}
			origMap = append(origMap, i)
			sb.WriteByte('\n')
			continue
		}
		origMap = append(origMap, i)
		sb.WriteByte(content[i])
	}
	origMap = append(origMap, len(content))
	return sb.String(), origMap
}

func findEOLNormalizedSpans(content, needle string) []fileEditSpan {
	normContent, origMap := buildNormalizedWithByteMap(content)
	normNeedle := applyFileEOL(needle, "\n")
	if normNeedle == "" {
		return nil
	}
	var spans []fileEditSpan
	offset := 0
	for {
		idx := strings.Index(normContent[offset:], normNeedle)
		if idx < 0 {
			break
		}
		nStart := offset + idx
		nEnd := nStart + len(normNeedle)
		origStart := origMap[nStart]
		origEnd := origMap[nEnd]
		spans = append(spans, fileEditSpan{
			startByte: origStart,
			endByte:   origEnd,
			lineNo:    lineNumberAtByte(content, origStart),
		})
		offset = nEnd
	}
	return spans
}

func findTrimmedTrailingSpaceSpans(content, needle string) []fileEditSpan {
	normNeedle := applyFileEOL(needle, "\n")
	hasTrailingLF := strings.HasSuffix(normNeedle, "\n")
	needleBody := normNeedle
	if hasTrailingLF {
		needleBody = strings.TrimSuffix(needleBody, "\n")
	}
	needleLines := strings.Split(needleBody, "\n")
	if len(needleLines) == 0 {
		return nil
	}
	trimmedNeedle := make([]string, len(needleLines))
	for i, l := range needleLines {
		trimmedNeedle[i] = strings.TrimRight(l, " \t")
	}

	rawLines := splitLinesWithOffsets(content)
	if len(rawLines) < len(trimmedNeedle) {
		return nil
	}

	var spans []fileEditSpan
	for i := 0; i <= len(rawLines)-len(trimmedNeedle); i++ {
		matched := true
		for j := 0; j < len(trimmedNeedle); j++ {
			if strings.TrimRight(rawLines[i+j].text, " \t") != trimmedNeedle[j] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		startByte := rawLines[i].startByte
		lastLine := rawLines[i+len(trimmedNeedle)-1]
		endByte := lastLine.endText
		if hasTrailingLF {
			endByte = lastLine.endWithEOL
		}
		spans = append(spans, fileEditSpan{
			startByte: startByte,
			endByte:   endByte,
			lineNo:    i + 1,
		})
		i += len(trimmedNeedle) - 1
	}
	return spans
}

type editCandidateLine struct {
	lineNo  int
	snippet string
	score   float64
}

func findClosestEditCandidates(content, needle string, maxCandidates int) []editCandidateLine {
	if maxCandidates <= 0 {
		maxCandidates = 3
	}
	normNeedle := applyFileEOL(needle, "\n")
	anchor := ""
	for _, l := range strings.Split(normNeedle, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			anchor = t
			break
		}
	}
	if anchor == "" {
		return nil
	}
	anchorLower := strings.ToLower(anchor)
	anchorTokens := tokenizeEditLine(anchorLower)

	rawLines := splitLinesWithOffsets(content)
	var cands []editCandidateLine
	for i, rl := range rawLines {
		trimmed := strings.TrimSpace(rl.text)
		if trimmed == "" {
			continue
		}
		score := scoreLineSimilarity(anchorLower, anchorTokens, strings.ToLower(trimmed))
		if score <= 0.15 {
			continue
		}
		snippet := rl.text
		r := []rune(snippet)
		if len(r) > 120 {
			snippet = string(r[:120]) + "…"
		}
		cands = append(cands, editCandidateLine{
			lineNo:  i + 1,
			snippet: snippet,
			score:   score,
		})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].lineNo < cands[j].lineNo
	})
	if len(cands) > maxCandidates {
		cands = cands[:maxCandidates]
	}
	return cands
}

func tokenizeEditLine(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r >= 0x4e00)
	})
}

func scoreLineSimilarity(anchorLower string, anchorTokens []string, candLower string) float64 {
	if candLower == anchorLower {
		return 1.0
	}
	if strings.Contains(candLower, anchorLower) || strings.Contains(anchorLower, candLower) {
		minLen := len(anchorLower)
		maxLen := len(candLower)
		if maxLen < minLen {
			minLen, maxLen = maxLen, minLen
		}
		if maxLen > 0 {
			return 0.65 + 0.30*(float64(minLen)/float64(maxLen))
		}
	}
	if len(anchorTokens) == 0 {
		return 0
	}
	candTokens := tokenizeEditLine(candLower)
	if len(candTokens) == 0 {
		return 0
	}
	candSet := make(map[string]struct{}, len(candTokens))
	for _, tk := range candTokens {
		candSet[tk] = struct{}{}
	}
	hits := 0
	for _, tk := range anchorTokens {
		if _, ok := candSet[tk]; ok {
			hits++
		}
	}
	if hits == 0 {
		return 0
	}
	denom := len(anchorTokens)
	if len(candTokens) > denom {
		denom = len(candTokens)
	}
	return 0.6 * float64(hits) / float64(denom)
}

// matchAndReplaceFileEdit applies 3-level strictly unique matching:
//   - Level 1: exact substring match
//   - Level 2: LF/CRLF normalized match (preserving original file EOL without \r\r\n)
//   - Level 3: line-wise trailing space/tab trimmed match (preserving original file EOL)
//
// Multi-match errors report all matching 1-based line numbers; zero-match errors include
// 1-3 closest candidate line snippets to help callers self-correct quickly.
func matchAndReplaceFileEdit(oldContent, oldText, newText string) (string, string, string) {
	fileEOL := detectFileEOL(oldContent)
	buildReplacement := func(span fileEditSpan, exactLevel bool) string {
		repl := newText
		if !exactLevel || fileEOL == "\r\n" {
			repl = applyFileEOL(newText, fileEOL)
		}
		return oldContent[:span.startByte] + repl + oldContent[span.endByte:]
	}

	// Level 1: Exact substring match.
	if spans := findExactSpans(oldContent, oldText); len(spans) > 0 {
		if len(spans) > 1 {
			return "", "old_text_ambiguous", fmt.Sprintf(
				"old_text 在文件中命中了 %d 处（位于第 %s 行），请补充更多上下文确保唯一匹配。",
				len(spans), formatLineNumbers(spans),
			)
		}
		return buildReplacement(spans[0], true), "", ""
	}

	// Level 2: LF/CRLF normalized match.
	if spans := findEOLNormalizedSpans(oldContent, oldText); len(spans) > 0 {
		if len(spans) > 1 {
			return "", "old_text_ambiguous", fmt.Sprintf(
				"old_text（忽略换行符差异）在文件中命中了 %d 处（位于第 %s 行），请补充更多上下文确保唯一匹配。",
				len(spans), formatLineNumbers(spans),
			)
		}
		return buildReplacement(spans[0], false), "", ""
	}

	// Level 3: Line-wise trailing whitespace trimmed match.
	if spans := findTrimmedTrailingSpaceSpans(oldContent, oldText); len(spans) > 0 {
		if len(spans) > 1 {
			return "", "old_text_ambiguous", fmt.Sprintf(
				"old_text（忽略行尾空白）在文件中命中了 %d 处（位于第 %s 行），请补充更多上下文确保唯一匹配。",
				len(spans), formatLineNumbers(spans),
			)
		}
		return buildReplacement(spans[0], false), "", ""
	}

	// Zero matches: include 1-3 closest candidate line numbers & snippets.
	cands := findClosestEditCandidates(oldContent, oldText, 3)
	if len(cands) == 0 {
		return "", "old_text_not_found", "未在文件中找到匹配的 old_text，请重新读取文件并提供精确上下文。"
	}
	var sb strings.Builder
	sb.WriteString("未在文件中找到匹配的 old_text。最接近的候选行：")
	for _, c := range cands {
		fmt.Fprintf(&sb, "\n- L%d: %s", c.lineNo, c.snippet)
	}
	sb.WriteString("\n请对照上述上下文重试。")
	return "", "old_text_not_found", sb.String()
}
