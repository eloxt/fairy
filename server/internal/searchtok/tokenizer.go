// Package searchtok implements a pure-Go, zero-CGO Chinese/English hybrid tokenizer
// and query builder for native PostgreSQL tsvector/GIN and symmetric MemoryStore search.
package searchtok

import (
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultDocMaxRunes caps tokenization input for long messages.
	DefaultDocMaxRunes = 4000
	// MemoryDocMaxRunes caps tokenization input for individual memory records.
	MemoryDocMaxRunes = 1000
	// MaxDocTokens bounds the number of unique lexemes emitted per document.
	MaxDocTokens = 512
	// MaxQueryTokens bounds the number of unique OR-joined lexemes per query.
	MaxQueryTokens = 24
)

var (
	urlRE = regexp.MustCompile(`(?i)\bhttps?://[^\s<>"'()\[\]{}，。！？、；：（）【】]+`)
	// Matches dates like 2026-03-02, 2026/3/2, 2026.03.02
	dateRE = regexp.MustCompile(`\b((?:19|20)\d{2})[-/.](0?[1-9]|1[0-2])[-/.](0?[1-9]|[12]\d|3[01])\b`)
	// Matches dotted version numbers like v2.8.1, 2.8.1, v1.15-rc1
	versionRE = regexp.MustCompile(`\b([vV]?)(\d+(?:\.\d+){1,3})(?:-([a-zA-Z0-9]+))?\b`)
	// Matches compound identifiers joined by underscore or hyphen (e.g. ERR_CONN_RESET, order-gateway)
	compoundIdentRE = regexp.MustCompile(`\b[a-zA-Z0-9]+(?:[_-][a-zA-Z0-9]+)+\b`)
)

// enStopWords mirrors Alma words.go high-frequency English stop words.
var enStopWords = map[string]struct{}{
	"the": {}, "a": {}, "an": {}, "and": {}, "or": {}, "is": {}, "are": {},
	"was": {}, "were": {}, "be": {}, "been": {}, "being": {}, "to": {}, "of": {},
	"in": {}, "on": {}, "at": {}, "for": {}, "with": {}, "by": {}, "from": {},
	"as": {}, "it": {}, "its": {}, "this": {}, "that": {}, "these": {}, "those": {},
	"my": {}, "your": {}, "our": {}, "their": {}, "his": {}, "her": {}, "we": {},
	"you": {}, "they": {}, "he": {}, "she": {}, "me": {}, "him": {}, "us": {},
	"them": {}, "do": {}, "does": {}, "did": {}, "have": {}, "has": {}, "had": {},
	"will": {}, "would": {}, "can": {}, "could": {}, "should": {}, "may": {},
	"might": {}, "not": {}, "no": {}, "yes": {}, "ok": {}, "okay": {}, "please": {},
	"thanks": {}, "thank": {}, "user": {}, "users": {}, "about": {}, "into": {},
	"over": {}, "after": {}, "before": {}, "just": {}, "very": {}, "also": {},
	"some": {}, "any": {}, "all": {}, "more": {}, "most": {}, "other": {}, "such": {},
	"what": {}, "which": {}, "who": {}, "when": {}, "where": {}, "why": {}, "how": {},
	"if": {}, "then": {}, "else": {}, "but": {}, "so": {}, "than": {}, "too": {},
	"up": {}, "down": {}, "out": {}, "off": {}, "am": {}, "im": {},
}

// zhStopWords contains high-frequency Chinese function bigrams that add noise.
var zhStopWords = map[string]struct{}{
	"用户": {}, "什么": {}, "怎么": {}, "这个": {}, "那个": {}, "一个": {},
	"我们": {}, "你们": {}, "他们": {}, "她们": {}, "它们": {}, "可以": {},
	"没有": {}, "不是": {}, "就是": {}, "还是": {}, "但是": {}, "因为": {},
	"所以": {}, "如果": {}, "一下": {}, "知道": {}, "现在": {}, "时候": {},
	"已经": {}, "非常": {}, "比较": {}, "应该": {}, "需要": {}, "觉得": {},
	"感觉": {}, "然后": {}, "或者": {}, "以及": {}, "关于": {}, "请问": {},
	"帮我": {}, "告诉": {}, "这些": {}, "那些": {},
}

// zhStopChars contains pure Chinese grammatical particles / pronouns that should
// not be emitted as standalone unigrams and can safely segment query phrases.
// Note: content-bearing directional/numeral characters like 上/下/一/中/大 are
// deliberately excluded so words like 上海/下周/一直 stay intact.
var zhStopChars = map[rune]struct{}{
	'的': {}, '了': {}, '是': {}, '在': {}, '我': {}, '你': {}, '他': {}, '她': {}, '它': {}, '们': {},
	'和': {}, '与': {}, '及': {}, '或': {}, '就': {}, '都': {}, '而': {}, '也': {}, '很': {}, '不': {},
	'有': {}, '这': {}, '那': {}, '个': {}, '吗': {}, '呢': {}, '吧': {}, '啊': {}, '呀': {}, '么': {},
	'什': {}, '怎': {}, '请': {}, '把': {}, '被': {}, '让': {}, '给': {}, '对': {}, '从': {}, '为': {},
	'以': {}, '之': {}, '于': {}, '得': {}, '地': {}, '着': {}, '过': {},
}

// foldFullWidth converts full-width ASCII and CJK/NBSP spaces to standard ASCII while
// preserving ASCII letter casing for downstream CamelCase splitting.
func foldFullWidth(text string, maxRunes int) string {
	if text == "" {
		return ""
	}
	var sb strings.Builder
	if maxRunes > 0 && len(text) > maxRunes*4 {
		sb.Grow(maxRunes * 3)
	} else {
		sb.Grow(len(text))
	}
	count := 0
	for _, r := range text {
		if maxRunes > 0 && count >= maxRunes {
			break
		}
		count++
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			sb.WriteRune(r - 0xFEE0)
		case r == 0x3000 || r == 0x00A0:
			sb.WriteByte(' ')
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func isCJKRune(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || // CJK Unified Ideographs
		(r >= 0x3400 && r <= 0x4DBF) || // CJK Extension A
		(r >= 0xF900 && r <= 0xFAFF) || // CJK Compatibility Ideographs
		(r >= 0x3040 && r <= 0x309F) || // Hiragana
		(r >= 0x30A0 && r <= 0x30FF) || // Katakana
		(r >= 0xAC00 && r <= 0xD7AF) // Hangul Syllables
}

func isASCIIAlphaNum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// IsSafePGToken returns true iff tok is guaranteed safe for PostgreSQL to_tsquery('simple', ...)
// without any operator injection, empty lexemes, or leading/trailing underscores.
func IsSafePGToken(tok string) bool {
	if tok == "" {
		return false
	}
	if tok[0] == '_' || tok[len(tok)-1] == '_' {
		return false
	}
	prevUnderscore := false
	hasNonUnderscore := false
	for _, r := range tok {
		if r == '_' {
			if prevUnderscore {
				return false
			}
			prevUnderscore = true
			continue
		}
		prevUnderscore = false
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || isCJKRune(r) {
			hasNonUnderscore = true
			continue
		}
		return false
	}
	return hasNonUnderscore
}

func normalizeSafeToken(raw string) string {
	var sb strings.Builder
	sb.Grow(len(raw))
	prevUnder := false
	for _, r := range strings.ToLower(raw) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || isCJKRune(r):
			sb.WriteRune(r)
			prevUnder = false
		case r == '_' || r == '-' || r == '.':
			if sb.Len() > 0 && !prevUnder {
				sb.WriteByte('_')
				prevUnder = true
			}
		}
	}
	out := strings.Trim(sb.String(), "_")
	if !IsSafePGToken(out) {
		return ""
	}
	return out
}

func singularizeEnglish(word string) string {
	if len(word) <= 3 || !strings.HasSuffix(word, "s") {
		return word
	}
	if strings.HasSuffix(word, "ss") || strings.HasSuffix(word, "us") || strings.HasSuffix(word, "is") {
		return word
	}
	return word[:len(word)-1]
}

// splitCamelCase splits identifiers like MemorySleepConsolidator or HTTPServer
// into lowercased subwords.
func splitCamelCase(ident string) []string {
	runes := []rune(ident)
	if len(runes) < 2 {
		return nil
	}
	hasUpper := false
	hasLower := false
	for _, r := range runes {
		if unicode.IsUpper(r) {
			hasUpper = true
		} else if unicode.IsLower(r) {
			hasLower = true
		}
	}
	if !hasUpper || !hasLower {
		return nil
	}

	var parts []string
	start := 0
	for i := 1; i < len(runes); i++ {
		prev := runes[i-1]
		cur := runes[i]
		split := false
		if unicode.IsLower(prev) && unicode.IsUpper(cur) {
			split = true
		} else if unicode.IsDigit(prev) != unicode.IsDigit(cur) {
			split = true
		} else if unicode.IsUpper(prev) && unicode.IsUpper(cur) && i+1 < len(runes) && unicode.IsLower(runes[i+1]) {
			split = true
		}
		if split {
			if i > start {
				parts = append(parts, strings.ToLower(string(runes[start:i])))
			}
			start = i
		}
	}
	if start < len(runes) {
		parts = append(parts, strings.ToLower(string(runes[start:])))
	}
	if len(parts) <= 1 {
		return nil
	}
	return parts
}

type tokenCollector struct {
	seen  map[string]struct{}
	list  []string
	limit int
}

func newTokenCollector(limit int) *tokenCollector {
	return &tokenCollector{
		seen:  make(map[string]struct{}, 32),
		list:  make([]string, 0, 32),
		limit: limit,
	}
}

func (c *tokenCollector) add(tok string) {
	if c.limit > 0 && len(c.list) >= c.limit {
		return
	}
	if !IsSafePGToken(tok) {
		return
	}
	if _, ok := c.seen[tok]; ok {
		return
	}
	c.seen[tok] = struct{}{}
	c.list = append(c.list, tok)
}

func (c *tokenCollector) addEnglishWord(raw string, isQuery bool) {
	w := strings.ToLower(raw)
	if len(w) < 2 {
		return
	}
	if _, stop := enStopWords[w]; stop {
		return
	}
	sing := singularizeEnglish(w)
	if isQuery {
		if _, stop := enStopWords[sing]; !stop && len(sing) >= 2 {
			c.add(sing)
		} else {
			c.add(w)
		}
		return
	}
	c.add(w)
	if sing != w && len(sing) >= 2 {
		if _, stop := enStopWords[sing]; !stop {
			c.add(sing)
		}
	}
}

func zeroPad2(s string) string {
	if len(s) == 1 {
		return "0" + s
	}
	return s
}

func extractTechnicalTokens(folded string, tech *tokenCollector, isQuery bool) string {
	// 1. URLs: strip ?query and #fragment completely so secrets in query params are never indexed.
	cleaned := urlRE.ReplaceAllStringFunc(folded, func(rawURL string) string {
		u := rawURL
		if idx := strings.IndexAny(u, "?#"); idx >= 0 {
			u = u[:idx]
		}
		lower := strings.ToLower(u)
		rest := lower
		if idx := strings.Index(rest, "://"); idx >= 0 {
			rest = rest[idx+3:]
		}
		hostPath := strings.SplitN(rest, "/", 2)
		host := hostPath[0]
		if colon := strings.IndexByte(host, ':'); colon >= 0 {
			host = host[:colon]
		}
		if fullHost := normalizeSafeToken(host); len(fullHost) >= 3 {
			tech.add(fullHost)
		}
		for _, seg := range strings.Split(host, ".") {
			if seg == "www" || len(seg) < 2 {
				continue
			}
			tech.add(normalizeSafeToken(seg))
		}
		if len(hostPath) == 2 {
			pathPart := hostPath[1]
			// Preserve original casing from rawURL path (before ?/#) for camelCase segments.
			rawTrimmed := rawURL
			if idx := strings.IndexAny(rawTrimmed, "?#"); idx >= 0 {
				rawTrimmed = rawTrimmed[:idx]
			}
			if schemeIdx := strings.Index(rawTrimmed, "://"); schemeIdx >= 0 {
				rawRest := rawTrimmed[schemeIdx+3:]
				if slashIdx := strings.IndexByte(rawRest, '/'); slashIdx >= 0 {
					pathPart = rawRest[slashIdx+1:]
				}
			}
			for _, seg := range strings.Split(pathPart, "/") {
				seg = strings.TrimSpace(seg)
				if seg == "" {
					continue
				}
				if strings.ContainsAny(seg, "_-.") {
					if full := normalizeSafeToken(seg); len(full) >= 2 {
						tech.add(full)
					}
				}
				for _, part := range strings.FieldsFunc(seg, func(r rune) bool {
					return !isASCIIAlphaNum(r)
				}) {
					for _, cp := range splitCamelCase(part) {
						tech.addEnglishWord(cp, isQuery)
					}
					tech.addEnglishWord(part, isQuery)
				}
			}
		}
		return " "
	})

	// 2. Dates (YYYY-MM-DD / YYYY/M/D / YYYY.MM.DD) -> canonical YYYY_MM_DD + YYYYMMDD + YYYY.
	cleaned = dateRE.ReplaceAllStringFunc(cleaned, func(match string) string {
		sub := dateRE.FindStringSubmatch(match)
		if len(sub) == 4 {
			y, mo, d := sub[1], zeroPad2(sub[2]), zeroPad2(sub[3])
			tech.add(y + "_" + mo + "_" + d)
			tech.add(y + mo + d)
			tech.add(y)
		}
		return " "
	})

	// 3. Dotted versions (v2.8.1, 2.8.1, v1.15-rc1) -> canonical v2_8_1 and 2_8_1.
	cleaned = versionRE.ReplaceAllStringFunc(cleaned, func(match string) string {
		sub := versionRE.FindStringSubmatch(match)
		if len(sub) == 4 {
			prefix := strings.ToLower(sub[1])
			ver := strings.ReplaceAll(sub[2], ".", "_")
			suffix := strings.ToLower(sub[3])
			base := ver
			if suffix != "" {
				base = ver + "_" + suffix
			}
			if prefix != "" {
				tech.add(prefix + base)
			}
			tech.add(base)
		}
		return " "
	})

	// 4. Compound identifiers (ERR_CONN_RESET, order-gateway, pg_trgm).
	cleaned = compoundIdentRE.ReplaceAllStringFunc(cleaned, func(match string) string {
		if full := normalizeSafeToken(match); len(full) >= 2 {
			tech.add(full)
		}
		parts := strings.FieldsFunc(match, func(r rune) bool {
			return r == '_' || r == '-'
		})
		for _, p := range parts {
			for _, cp := range splitCamelCase(p) {
				tech.addEnglishWord(cp, isQuery)
			}
			tech.addEnglishWord(p, isQuery)
		}
		return " "
	})

	return cleaned
}

func emitCJKDocTokens(run []rune, out *tokenCollector, unigrams *tokenCollector) {
	n := len(run)
	if n == 0 {
		return
	}
	if n >= 2 {
		for i := 0; i < n-1; i++ {
			r1, r2 := run[i], run[i+1]
			_, s1 := zhStopChars[r1]
			_, s2 := zhStopChars[r2]
			if s1 && s2 {
				continue
			}
			bg := string([]rune{r1, r2})
			if _, stop := zhStopWords[bg]; stop {
				continue
			}
			out.add(bg)
		}
	}
	for _, r := range run {
		if _, stop := zhStopChars[r]; stop {
			continue
		}
		unigrams.add("u_" + string(r))
	}
}

func emitCJKQueryTokens(run []rune, bigrams *tokenCollector, unigrams *tokenCollector) {
	if len(run) == 0 {
		return
	}
	// Segment query CJK sequence on pure grammatical particles so phrases like "我的猫"
	// isolate the single content character "猫" -> "u_猫", while multi-char content runs
	// like "出差报销" emit only bigrams ("出差", "差报", "报销") without noisy unigrams.
	var sub []rune
	beforeBigrams := len(bigrams.list)
	beforeUnigrams := len(unigrams.list)

	flushSub := func() {
		if len(sub) == 0 {
			return
		}
		if len(sub) == 1 {
			unigrams.add("u_" + string(sub[0]))
		} else {
			for i := 0; i < len(sub)-1; i++ {
				bg := string([]rune{sub[i], sub[i+1]})
				if _, stop := zhStopWords[bg]; stop {
					continue
				}
				bigrams.add(bg)
			}
		}
		sub = sub[:0]
	}

	for _, r := range run {
		if _, stop := zhStopChars[r]; stop {
			flushSub()
			continue
		}
		sub = append(sub, r)
	}
	flushSub()

	// Fallback if the query run consisted exclusively of stop words/chars.
	if len(bigrams.list) == beforeBigrams && len(unigrams.list) == beforeUnigrams {
		if len(run) == 1 {
			unigrams.add("u_" + string(run[0]))
		} else {
			for i := 0; i < len(run)-1; i++ {
				bigrams.add(string([]rune{run[i], run[i+1]}))
			}
		}
	}
}

func scanRemainingTokens(cleaned string, mainOut *tokenCollector, unigrams *tokenCollector, isQuery bool) {
	var asciiRun []rune
	var cjkRun []rune

	flushASCII := func() {
		if len(asciiRun) == 0 {
			return
		}
		word := string(asciiRun)
		asciiRun = asciiRun[:0]
		for _, cp := range splitCamelCase(word) {
			mainOut.addEnglishWord(cp, isQuery)
		}
		mainOut.addEnglishWord(word, isQuery)
	}

	flushCJK := func() {
		if len(cjkRun) == 0 {
			return
		}
		if isQuery {
			emitCJKQueryTokens(cjkRun, mainOut, unigrams)
		} else {
			emitCJKDocTokens(cjkRun, mainOut, unigrams)
		}
		cjkRun = cjkRun[:0]
	}

	for _, r := range cleaned {
		switch {
		case isCJKRune(r):
			flushASCII()
			cjkRun = append(cjkRun, r)
		case isASCIIAlphaNum(r):
			flushCJK()
			asciiRun = append(asciiRun, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
}

// TokenizeDocument converts arbitrary mixed CJK/English/technical text into a
// space-separated canonical token string suitable for PostgreSQL to_tsvector('simple', $tokens).
// Deterministic, pure-Go, zero-CGO, bounded to MaxDocTokens unique tokens.
func TokenizeDocument(text string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = DefaultDocMaxRunes
	}
	folded := foldFullWidth(text, maxRunes)
	if strings.TrimSpace(folded) == "" {
		return ""
	}

	tech := newTokenCollector(MaxDocTokens)
	mainOut := newTokenCollector(MaxDocTokens)
	unigrams := newTokenCollector(MaxDocTokens)

	cleaned := extractTechnicalTokens(folded, tech, false)
	scanRemainingTokens(cleaned, mainOut, unigrams, false)

	// Priority order: technical identifiers -> CJK bigrams & English words -> CJK unigrams.
	merged := newTokenCollector(MaxDocTokens)
	for _, t := range tech.list {
		merged.add(t)
	}
	for _, t := range mainOut.list {
		merged.add(t)
	}
	for _, t := range unigrams.list {
		merged.add(t)
	}
	return strings.Join(merged.list, " ")
}

// TokenizeQuery splits a search query into deduplicated, stop-word-filtered canonical
// search tokens in priority order, capped at MaxQueryTokens (24).
func TokenizeQuery(query string) []string {
	folded := foldFullWidth(query, 512)
	if strings.TrimSpace(folded) == "" {
		return nil
	}

	tech := newTokenCollector(MaxQueryTokens)
	mainOut := newTokenCollector(MaxQueryTokens)
	unigrams := newTokenCollector(MaxQueryTokens)

	cleaned := extractTechnicalTokens(folded, tech, true)
	scanRemainingTokens(cleaned, mainOut, unigrams, true)

	merged := newTokenCollector(MaxQueryTokens)
	for _, t := range tech.list {
		merged.add(t)
	}
	for _, t := range mainOut.list {
		merged.add(t)
	}
	for _, t := range unigrams.list {
		merged.add(t)
	}
	if len(merged.list) == 0 {
		return nil
	}
	return merged.list
}

// BuildPostgresORQuery builds a syntax-injection-safe PostgreSQL to_tsquery('simple', ...)
// OR expression joining TokenizeQuery(query) with " | ".
func BuildPostgresORQuery(query string) string {
	tokens := TokenizeQuery(query)
	if len(tokens) == 0 {
		return ""
	}
	safe := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if IsSafePGToken(tok) {
			safe = append(safe, tok)
		}
	}
	if len(safe) == 0 {
		return ""
	}
	return strings.Join(safe, " | ")
}

// BuildTokenFreq converts a space-separated tokenized document string into a term-frequency map
// for MemoryStore lexical scoring.
func BuildTokenFreq(tokenizedDoc string) map[string]float64 {
	if strings.TrimSpace(tokenizedDoc) == "" {
		return nil
	}
	fields := strings.Fields(tokenizedDoc)
	if len(fields) == 0 {
		return nil
	}
	freq := make(map[string]float64, len(fields))
	for _, f := range fields {
		freq[f]++
	}
	return freq
}

// BuildIDF computes smooth inverse document frequency weights across a corpus of tokenized documents.
func BuildIDF(docs []map[string]float64) map[string]float64 {
	n := float64(len(docs))
	if n == 0 {
		return nil
	}
	df := make(map[string]int)
	for _, doc := range docs {
		for tok := range doc {
			df[tok]++
		}
	}
	idf := make(map[string]float64, len(df))
	for tok, count := range df {
		idf[tok] = math.Log((n+1.0)/(float64(count)+1.0)) + 1.0
	}
	return idf
}

// MinCoverageHits returns the minimum matched token count required to avoid noisy
// single-token false positives on longer queries.
func MinCoverageHits(queryTokenCount int) int {
	switch {
	case queryTokenCount <= 0:
		return 0
	case queryTokenCount >= 4:
		return 2
	default:
		return 1
	}
}

// isHighSpecificityToken returns true for compound technical codes, versions, dates,
// or longer ASCII identifiers that carry enough precision to justify a single-token match
// even inside a longer query.
func isHighSpecificityToken(tok string) bool {
	if strings.HasPrefix(tok, "u_") {
		return false
	}
	if strings.ContainsRune(tok, '_') {
		return true
	}
	if utf8.RuneCountInString(tok) >= 6 {
		allASCII := true
		for _, r := range tok {
			if r > unicode.MaxASCII {
				allASCII = false
				break
			}
		}
		if allASCII {
			return true
		}
	}
	return false
}

// MeetsMinCoverage checks whether matchedTokens satisfies the minimum coverage guard
// for queryTokens.
func MeetsMinCoverage(queryTokens []string, matchedTokens []string) bool {
	minHits := MinCoverageHits(len(queryTokens))
	if minHits == 0 {
		return false
	}
	if len(matchedTokens) >= minHits {
		return true
	}
	for _, tok := range matchedTokens {
		if isHighSpecificityToken(tok) {
			return true
		}
	}
	return false
}

// ScoreLexicalMemoryStore computes a pure-Go lexical relevance score symmetric with
// PostgreSQL search_tsv + ts_rank_cd, including IDF weighting, gentle document-length
// normalization, and the minimum coverage guard for long queries.
func ScoreLexicalMemoryStore(queryTokens []string, docTokens map[string]float64, idf map[string]float64) float64 {
	if len(queryTokens) == 0 || len(docTokens) == 0 {
		return 0
	}
	var (
		matchedWeight float64
		totalWeight   float64
		matched       []string
	)
	for _, tok := range queryTokens {
		w := 1.0
		if idf != nil {
			if v, ok := idf[tok]; ok && v > 0 {
				w = v
			}
		}
		totalWeight += w
		if tf, ok := docTokens[tok]; ok && tf > 0 {
			matched = append(matched, tok)
			tfBoost := 1.0 + math.Log(tf)
			matchedWeight += w * tfBoost
		}
	}
	if len(matched) == 0 || totalWeight <= 0 {
		return 0
	}
	if !MeetsMinCoverage(queryTokens, matched) {
		return 0
	}
	docLenNorm := 1.0 + 0.05*math.Log(1.0+float64(len(docTokens)))
	return (matchedWeight / totalWeight) / docLenNorm
}
