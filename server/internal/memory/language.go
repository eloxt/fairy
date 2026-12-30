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
	if strings.Contains(tok, "://") || strings.Contains(tok, "()") {
		return true
	}
	// Strip outer natural-language punctuation (preserving leading '.' so dotfiles like
	// ".env" / "./run.sh" remain codeish, and preserving brackets so "[msg:id]" remains codeish).
	trimmed := strings.TrimLeft(tok, "\"'(“‘（")
	trimmed = strings.TrimRight(trimmed, ".,!?:;\"')”’。，！？：；）")
	if trimmed == "" {
		return false
	}
	if strings.ContainsAny(trimmed, `/\._`+"`"+`~=$@{}<>[]|#()`) {
		return true
	}
	// Detect unbackticked camelCase / PascalCase identifiers via an internal ASCII
	// lowercase -> uppercase transition in O(n) time.
	prevLower := false
	for i := 0; i < len(trimmed); i++ {
		b := trimmed[i]
		if b >= 'A' && b <= 'Z' {
			if prevLower {
				return true
			}
			prevLower = false
		} else if b >= 'a' && b <= 'z' {
			prevLower = true
		} else {
			prevLower = false
		}
	}
	return false
}

// DetectMemoriesMajorityLanguage determines the dominant CJK language across a slice
// of memory or message texts. A CJK language wins by vote only when it accounts for a
// strict majority of all non-empty items (so a single CJK note cannot hijack an English
// cluster); otherwise it falls back to pooling all items by total natural-language ratio.
func DetectMemoriesMajorityLanguage(contents []string) string {
	counts := make(map[string]int, 3)
	totalNonEmpty := 0
	var pooled strings.Builder
	for _, c := range contents {
		trimmed := strings.TrimSpace(c)
		if trimmed == "" {
			continue
		}
		totalNonEmpty++
		if pooled.Len() > 0 {
			pooled.WriteByte('\n')
		}
		pooled.WriteString(trimmed)
		if lang := DetectPrimaryMemoryLanguage(trimmed); lang != "" {
			counts[lang]++
		}
	}
	if totalNonEmpty == 0 {
		return ""
	}
	bestLang := ""
	bestCount := 0
	for _, candidate := range []string{"Chinese", "Japanese", "Korean"} {
		if counts[candidate] > bestCount {
			bestLang = candidate
			bestCount = counts[candidate]
		}
	}
	if bestCount*2 > totalNonEmpty {
		return bestLang
	}
	return DetectPrimaryMemoryLanguage(pooled.String())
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
