package main

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/syntax"
)

const diffHighlightCacheMaxBytes = 16 * 1024 * 1024 // 16 MiB bounded LRU cache

type diffLineKind uint8

const (
	diffLineContext diffLineKind = iota
	diffLineAdded
	diffLineRemoved
	diffLineHunk
	diffLineMeta
)

type diffTokenSpan struct {
	text string
	kind syntax.TokenKind
}

type parsedDiffLine struct {
	kind   diffLineKind
	oldNum int // 0 means blank column
	newNum int // 0 means blank column
	prefix string
	body   string
	tokens []diffTokenSpan
}

type diffCacheEntry struct {
	key       string
	lines     []parsedDiffLine
	sizeBytes int
}

// diffHighlightLRU is a plain Go struct LRU cache (NEVER stored in ui.Signal so zero reactive write loops).
type diffHighlightLRU struct {
	mu         sync.Mutex
	maxBytes   int
	totalBytes int
	order      *list.List
	items      map[string]*list.Element
}

func newDiffHighlightLRU(maxBytes int) *diffHighlightLRU {
	if maxBytes <= 0 {
		maxBytes = diffHighlightCacheMaxBytes
	}
	return &diffHighlightLRU{
		maxBytes: maxBytes,
		order:    list.New(),
		items:    make(map[string]*list.Element),
	}
}

func (c *diffHighlightLRU) Get(key string) ([]parsedDiffLine, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		c.order.MoveToFront(elem)
		return elem.Value.(*diffCacheEntry).lines, true
	}
	return nil, false
}

func (c *diffHighlightLRU) Put(key string, lines []parsedDiffLine, sizeBytes int) {
	if sizeBytes <= 0 {
		sizeBytes = 64
	}
	if sizeBytes > c.maxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		ent := elem.Value.(*diffCacheEntry)
		c.totalBytes -= ent.sizeBytes
		ent.lines = lines
		ent.sizeBytes = sizeBytes
		c.totalBytes += sizeBytes
		c.order.MoveToFront(elem)
	} else {
		ent := &diffCacheEntry{key: key, lines: lines, sizeBytes: sizeBytes}
		elem := c.order.PushFront(ent)
		c.items[key] = elem
		c.totalBytes += sizeBytes
	}
	for c.totalBytes > c.maxBytes && c.order.Len() > 0 {
		back := c.order.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*diffCacheEntry)
		c.totalBytes -= ent.sizeBytes
		delete(c.items, ent.key)
		c.order.Remove(back)
	}
}

func (c *diffHighlightLRU) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

func (c *diffHighlightLRU) Bytes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.totalBytes
}

var globalDiffHighlightCache = newDiffHighlightLRU(diffHighlightCacheMaxBytes)

// parseUnifiedHunkHeader extracts (oldStart, newStart) from a unified diff header
// such as "@@ -12,6 +14,8 @@ func foo()".
func parseUnifiedHunkHeader(line string) (oldStart, newStart int, ok bool) {
	if !strings.HasPrefix(line, "@@") {
		return 0, 0, false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(line, "@@"))
	endIdx := strings.Index(rest, "@@")
	if endIdx > 0 {
		rest = strings.TrimSpace(rest[:endIdx])
	}
	fields := strings.Fields(rest)
	for _, f := range fields {
		if strings.HasPrefix(f, "-") && oldStart == 0 {
			numPart := strings.TrimPrefix(f, "-")
			if comma := strings.IndexByte(numPart, ','); comma >= 0 {
				numPart = numPart[:comma]
			}
			if v, err := strconv.Atoi(numPart); err == nil && v >= 0 {
				oldStart = v
			}
		} else if strings.HasPrefix(f, "+") && newStart == 0 {
			numPart := strings.TrimPrefix(f, "+")
			if comma := strings.IndexByte(numPart, ','); comma >= 0 {
				numPart = numPart[:comma]
			}
			if v, err := strconv.Atoi(numPart); err == nil && v >= 0 {
				newStart = v
			}
		}
	}
	return oldStart, newStart, oldStart > 0 || newStart > 0
}

func diffLanguageForPath(filePath string) *syntax.Language {
	p := strings.TrimSpace(filePath)
	if p == "" {
		return nil
	}
	if lang := syntax.LanguageFor(filepath.Base(p)); lang != nil {
		return lang
	}
	return syntax.LanguageFor(p)
}

func parseAndHighlightDiff(filePath string, rawLines []string) []parsedDiffLine {
	if len(rawLines) == 0 {
		return nil
	}
	joined := strings.Join(rawLines, "\n")
	sum := sha256.Sum256([]byte(filepath.Base(strings.TrimSpace(filePath)) + "\x00" + joined))
	cacheKey := hex.EncodeToString(sum[:])
	if cached, ok := globalDiffHighlightCache.Get(cacheKey); ok {
		return cached
	}

	lang := diffLanguageForPath(filePath)
	var tok syntax.Tokenizer
	if lang != nil {
		tok = lang.Tokenizer
	}

	out := make([]parsedDiffLine, 0, len(rawLines))
	oldLine := 0
	newLine := 0
	hasHunk := false
	var oldState, newState uint64
	var tokBuf []syntax.Token

	const maxDiffHighlightLineBytes = 2048

	tokenizeBody := func(code string, state uint64) ([]diffTokenSpan, uint64) {
		if tok == nil || code == "" {
			return nil, state
		}
		if len(code) > maxDiffHighlightLineBytes {
			return []diffTokenSpan{{text: code, kind: syntax.TokenText}}, state
		}
		tokBuf = tokBuf[:0]
		toks, nextState := tok.Tokenize(code, state, tokBuf)
		tokBuf = toks
		if len(toks) == 0 {
			return nil, nextState
		}
		spans := make([]diffTokenSpan, 0, len(toks))
		pos := 0
		for _, t := range toks {
			end := t.End
			if end < pos {
				continue
			}
			if end > len(code) {
				end = len(code)
			}
			if end > pos {
				spans = append(spans, diffTokenSpan{
					text: code[pos:end],
					kind: t.Kind,
				})
				pos = end
			}
		}
		if pos < len(code) {
			spans = append(spans, diffTokenSpan{
				text: code[pos:],
				kind: syntax.TokenText,
			})
		}
		return spans, nextState
	}

	estBytes := 64
	for _, line := range rawLines {
		var pl parsedDiffLine
		switch {
		case strings.HasPrefix(line, "@@"):
			pl.kind = diffLineHunk
			pl.body = line
			if os, ns, ok := parseUnifiedHunkHeader(line); ok {
				oldLine = os
				newLine = ns
				hasHunk = true
			}
			oldState = 0
			newState = 0
		case strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ "):
			pl.kind = diffLineMeta
			pl.body = line
		case strings.HasPrefix(line, "+"):
			pl.kind = diffLineAdded
			pl.prefix = "+"
			pl.body = line[1:]
			if hasHunk {
				pl.newNum = newLine
				newLine++
			}
			pl.tokens, newState = tokenizeBody(pl.body, newState)
		case strings.HasPrefix(line, "-"):
			pl.kind = diffLineRemoved
			pl.prefix = "-"
			pl.body = line[1:]
			if hasHunk {
				pl.oldNum = oldLine
				oldLine++
			}
			pl.tokens, oldState = tokenizeBody(pl.body, oldState)
		default:
			pl.kind = diffLineContext
			if strings.HasPrefix(line, " ") {
				pl.prefix = " "
				pl.body = line[1:]
			} else {
				pl.prefix = ""
				pl.body = line
			}
			if hasHunk {
				pl.oldNum = oldLine
				pl.newNum = newLine
				oldLine++
				newLine++
			}
			pl.tokens, newState = tokenizeBody(pl.body, newState)
			oldState = newState
		}
		estBytes += len(line) + 64 + len(pl.tokens)*24
		out = append(out, pl)
	}

	globalDiffHighlightCache.Put(cacheKey, out, estBytes)
	return out
}

func syntaxTokenColor(kind syntax.TokenKind, fallback s.Color) s.Color {
	switch kind {
	case syntax.TokenKeyword, syntax.TokenTag, syntax.TokenMeta:
		return s.LightDark(s.Hex("#7C3AED"), s.Hex("#C4B5FD"))
	case syntax.TokenFunction:
		return s.LightDark(s.Hex("#1D4ED8"), s.Hex("#93C5FD"))
	case syntax.TokenType:
		return s.LightDark(s.Hex("#0F766E"), s.Hex("#5EEAD4"))
	case syntax.TokenString, syntax.TokenEscape, syntax.TokenRegexp:
		return s.LightDark(s.Hex("#15803D"), s.Hex("#86EFAC"))
	case syntax.TokenNumber, syntax.TokenConstant:
		return s.LightDark(s.Hex("#B45309"), s.Hex("#FCD34D"))
	case syntax.TokenComment:
		return s.LightDark(s.Hex("#6B7280"), s.Hex("#9CA3AF"))
	case syntax.TokenAttribute, syntax.TokenProperty:
		return s.LightDark(s.Hex("#0369A1"), s.Hex("#7DD3FC"))
	default:
		return fallback
	}
}

func formatDiffLineNum(n int) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// renderHighlightedDiffLines renders parsed unified diff lines with zero-CGO MyGo syntax
// highlighting and dual tabular-numeral (tnum) old/new line number gutters.
func renderHighlightedDiffLines(filePath string, lines []string, desaturated bool) {
	parsed := parseAndHighlightDiff(filePath, lines)
	hasAnyLineNums := false
	for _, pl := range parsed {
		if pl.oldNum > 0 || pl.newNum > 0 {
			hasAnyLineNums = true
			break
		}
	}

	for _, pl := range parsed {
		lineBg := s.Transparent
		baseTextCol := s.Palette.Text
		if desaturated {
			baseTextCol = s.Palette.TextMuted
		}
		prefixCol := s.Palette.TextMuted

		switch pl.kind {
		case diffLineAdded:
			lineBg = s.LightDark(s.RGBA(22, 154, 86, 0.10), s.RGBA(52, 211, 153, 0.14))
			prefixCol = s.LightDark(s.Hex("#15803D"), s.Hex("#6EE7B7"))
			if len(pl.tokens) == 0 {
				baseTextCol = prefixCol
			}
		case diffLineRemoved:
			lineBg = s.LightDark(s.RGBA(220, 38, 38, 0.09), s.RGBA(248, 113, 113, 0.14))
			prefixCol = s.LightDark(s.Hex("#B91C1C"), s.Hex("#FCA5A5"))
			if len(pl.tokens) == 0 {
				baseTextCol = prefixCol
			}
		case diffLineHunk:
			lineBg = cobaltBadgeBgColor()
			baseTextCol = cobaltBadgeTextColor()
		case diffLineMeta:
			baseTextCol = s.Palette.TextMuted
		}

		ui.Row().Style(
			s.Width(s.Fill),
			s.Background(lineBg),
			s.Padding(1, 4),
			s.Radius(3),
			s.Align(s.Start),
			s.Gap(4),
		).Children(func() {
			if pl.kind == diffLineHunk || pl.kind == diffLineMeta {
				ui.Text(pl.body).Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Font("monospace"),
					s.FontSize(11.5),
					s.TextColor(baseTextCol),
					s.LineHeight(1.5),
					s.BreakAll(true),
				)
				return
			}

			if hasAnyLineNums {
				ui.Text(formatDiffLineNum(pl.oldNum)).Style(
					s.Width(28),
					s.NoShrink(true),
					s.Font("monospace"),
					s.FontSize(11),
					s.TextAlign(s.End),
					s.TextColor(textTertiaryColor()),
					s.LineHeight(1.55),
					tnumAttr(),
				)
				ui.Text(formatDiffLineNum(pl.newNum)).Style(
					s.Width(28),
					s.NoShrink(true),
					s.Font("monospace"),
					s.FontSize(11),
					s.TextAlign(s.End),
					s.TextColor(textTertiaryColor()),
					s.LineHeight(1.55),
					tnumAttr(),
				)
			}

			if len(pl.tokens) > 0 && !desaturated {
				spans := make([]ui.Span, 0, len(pl.tokens)+1)
				if pl.prefix != "" {
					spans = append(spans, ui.Span{
						Text:  pl.prefix,
						Style: s.Of(s.TextColor(prefixCol), s.FontWeight(s.Medium)),
					})
				}
				for _, tk := range pl.tokens {
					spans = append(spans, ui.Span{
						Text:  tk.text,
						Style: s.TextColor(syntaxTokenColor(tk.kind, baseTextCol)),
					})
				}
				ui.Spans(spans).Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Font("monospace"),
					s.FontSize(12),
					s.LineHeight(1.55),
					s.BreakAll(true),
				)
			} else {
				ui.Text(pl.prefix + pl.body).Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Font("monospace"),
					s.FontSize(12),
					s.TextColor(baseTextCol),
					s.LineHeight(1.55),
					s.BreakAll(true),
				)
			}
		})
	}
}

// formatDiffStatsSummary returns a compact "+added / -removed" string for aria/tests.
func formatDiffStatsSummary(added, removed int) string {
	return fmt.Sprintf("+%d / -%d", added, removed)
}
