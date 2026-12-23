package memory

import (
	"strings"
	"unicode"

	"github.com/eloxt/fairy/server/internal/store"
)

// BlocklistCosineThreshold is the strict cosine similarity threshold (0.88) for blocking auto-extracted memories.
const BlocklistCosineThreshold = 0.88

var blocklistStopwords = map[string]struct{}{
	"the": {}, "a": {}, "an": {}, "is": {}, "are": {}, "was": {}, "were": {},
	"i": {}, "me": {}, "my": {}, "you": {}, "your": {}, "we": {}, "they": {},
	"to": {}, "of": {}, "in": {}, "on": {}, "at": {}, "for": {}, "with": {}, "about": {},
	"that": {}, "this": {}, "it": {}, "and": {}, "or": {}, "not": {},
	"forget": {}, "remember": {}, "please": {}, "user": {},
}

// ExtractNormalizedKeywords extracts stable lowercase keywords for English words and CJK phrases.
func ExtractNormalizedKeywords(text string) []string {
	cleaned := strings.ToLower(strings.TrimSpace(text))
	// Strip common Chinese forget/remember filler prefixes.
	for _, prefix := range []string{"忘掉我之前说的", "忘记我之前说的", "忘掉", "忘记", "不要记住", "别记住", "记住：", "记住:", "记住"} {
		cleaned = strings.ReplaceAll(cleaned, prefix, " ")
	}

	seen := make(map[string]struct{})
	var out []string
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return
		}
		if _, stop := blocklistStopwords[tok]; stop {
			return
		}
		if _, ok := seen[tok]; ok {
			return
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
	}

	var asciiBuf []rune
	var cjkBuf []rune
	flushASCII := func() {
		if len(asciiBuf) >= 2 {
			add(string(asciiBuf))
		}
		asciiBuf = asciiBuf[:0]
	}
	flushCJK := func() {
		if len(cjkBuf) == 0 {
			return
		}
		// Keep full CJK run and bi-grams for resilient matching.
		if len(cjkBuf) >= 2 {
			add(string(cjkBuf))
			for i := 0; i < len(cjkBuf)-1; i++ {
				add(string(cjkBuf[i : i+2]))
			}
		} else {
			add(string(cjkBuf))
		}
		cjkBuf = cjkBuf[:0]
	}

	for _, r := range cleaned {
		if r >= 0x4E00 && r <= 0x9FFF {
			flushASCII()
			cjkBuf = append(cjkBuf, r)
		} else if unicode.IsLetter(r) || unicode.IsDigit(r) {
			flushCJK()
			asciiBuf = append(asciiBuf, r)
		} else {
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return out
}

// MatchesBlocklist checks the dual-gate rule against a single active blocklist item:
//  1. Keyword gate: exact normalized intent containment OR normalized keyword overlap >= 0.6; OR
//  2. Vector gate: cosine similarity >= 0.88 (strict threshold to prevent false positives).
func MatchesBlocklist(item store.MemoryBlocklistItem, candidateText string, candidateVec []float32) (bool, string) {
	if !item.IsActive {
		return false, ""
	}
	// Gate 1: Keyword / exact intent match.
	candLower := strings.ToLower(strings.TrimSpace(candidateText))
	intentClean := strings.ToLower(strings.TrimSpace(item.IntentText))
	for _, prefix := range []string{"忘掉我之前说的", "忘记我之前说的", "忘掉", "忘记", "forget about", "forget"} {
		intentClean = strings.TrimSpace(strings.TrimPrefix(intentClean, prefix))
	}
	if len([]rune(intentClean)) >= 2 && strings.Contains(candLower, intentClean) {
		return true, "keyword_intent"
	}

	if len(item.NormalizedKeywords) > 0 {
		matched := 0
		for _, kw := range item.NormalizedKeywords {
			if kw != "" && strings.Contains(candLower, kw) {
				matched++
			}
		}
		if matched > 0 {
			ratio := float64(matched) / float64(len(item.NormalizedKeywords))
			if ratio >= 0.6 {
				return true, "keyword_overlap"
			}
		}
	}

	// Gate 2: Strict vector cosine similarity >= 0.88.
	if len(candidateVec) > 0 && len(item.Embedding) > 0 {
		sim := store.CosineSimilarity(candidateVec, item.Embedding)
		if sim >= BlocklistCosineThreshold {
			return true, "vector_cosine"
		}
	}

	return false, ""
}
