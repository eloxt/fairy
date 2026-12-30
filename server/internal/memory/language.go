package memory

import (
	"fmt"
	"strings"
	"unicode"
)

// DetectPrimaryMemoryLanguage deterministically detects whether natural-language text
// is primarily written in a CJK language ("Chinese", "Japanese", or "Korean") while
// ignoring ASCII Latin tokens inside Markdown fenced code blocks, inline code, URLs,
// file paths, and code identifiers. Returns "" when no CJK primary language is detected
// (e.g. English or other Latin-script conversations, where the general language-matching
// instruction applies).
func DetectPrimaryMemoryLanguage(text string) string {
	var han, kana, hangul, latin int
	// Split on fenced code markers so ASCII letters inside ```...``` do not bias
	// mixed-language technical chats toward English, while still counting CJK comments.
	segments := strings.Split(text, "```")
	for i, seg := range segments {
		inFence := i%2 == 1
		if inFence {
			for _, r := range seg {
				switch {
				case unicode.Is(unicode.Han, r):
					han++
				case unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
					kana++
				case unicode.Is(unicode.Hangul, r):
					hangul++
				}
			}
			continue
		}

		// Also handle inline backtick spans `...` so multi-word inline code snippets
		// do not inflate the natural-language Latin count.
		inlineParts := strings.Split(seg, "`")
		hasPairedBackticks := len(inlineParts) >= 3
		for j, part := range inlineParts {
			inInlineCode := hasPairedBackticks && j%2 == 1
			if inInlineCode {
				for _, r := range part {
					switch {
					case unicode.Is(unicode.Han, r):
						han++
					case unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
						kana++
					case unicode.Is(unicode.Hangul, r):
						hangul++
					}
				}
				continue
			}

			for _, tok := range strings.Fields(part) {
				codeish := isCodeishToken(tok)
				for _, r := range tok {
					switch {
					case unicode.Is(unicode.Han, r):
						han++
					case unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
						kana++
					case unicode.Is(unicode.Hangul, r):
						hangul++
					case !codeish && ((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')):
						latin++
					}
				}
			}
		}
	}

	cjk := han + kana + hangul
	if cjk < 4 || cjk*4 < latin {
		return ""
	}
	if kana >= 2 {
		return "Japanese"
	}
	if hangul > han {
		return "Korean"
	}
	return "Chinese"
}

func isCodeishToken(tok string) bool {
	if strings.Contains(tok, "://") {
		return true
	}
	return strings.ContainsAny(tok, `/\._`+"`"+`~=$@{}<>[]|#`)
}

// DetectMemoriesMajorityLanguage determines the dominant CJK language across a slice
// of memory or message texts. It counts per-item detections first and falls back to
// pooling all texts together so multiple short CJK items still trigger the lock.
func DetectMemoriesMajorityLanguage(contents []string) string {
	counts := make(map[string]int, 3)
	var pooled strings.Builder
	for _, c := range contents {
		trimmed := strings.TrimSpace(c)
		if trimmed == "" {
			continue
		}
		if pooled.Len() > 0 {
			pooled.WriteByte('\n')
		}
		pooled.WriteString(trimmed)
		if lang := DetectPrimaryMemoryLanguage(trimmed); lang != "" {
			counts[lang]++
		}
	}
	if len(counts) == 0 {
		if pooled.Len() == 0 {
			return ""
		}
		return DetectPrimaryMemoryLanguage(pooled.String())
	}
	bestLang := ""
	bestCount := 0
	for _, candidate := range []string{"Chinese", "Japanese", "Korean"} {
		if counts[candidate] > bestCount {
			bestLang = candidate
			bestCount = counts[candidate]
		}
	}
	return bestLang
}

// MemoryExtractionLanguageDirective returns an explicit LANGUAGE: constraint line to
// append to the memory extraction user prompt when a primary CJK language is detected.
func MemoryExtractionLanguageDirective(lang string) string {
	lang = strings.TrimSpace(lang)
	if lang == "" {
		return ""
	}
	return fmt.Sprintf("LANGUAGE: The user writes in %s. Write every memory's \"content\" in %s, NOT English, keeping proper nouns, code, file paths, and product names as they are.", lang, lang)
}

// SleepSynthesisLanguageDirective returns an explicit LANGUAGE: constraint line to
// append to the nightly sleep consolidation user prompt when source memories are in a CJK language.
func SleepSynthesisLanguageDirective(lang string) string {
	lang = strings.TrimSpace(lang)
	if lang == "" {
		return ""
	}
	return fmt.Sprintf("LANGUAGE: The source memories are written in %s. Write every synthesized memory's \"content\" in %s, NOT English, keeping proper nouns, code, file paths, and product names as they are.", lang, lang)
}
