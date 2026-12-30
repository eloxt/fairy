package protocol

import (
	"sort"
	"strings"
)

const (
	// LocaleZhCN is the canonical Simplified Chinese locale tag supported by Fairy.
	LocaleZhCN = "zh-CN"
	// LocaleEn is the canonical English locale tag supported by Fairy.
	LocaleEn = "en"
	// DefaultLocale preserves backward compatibility with legacy Chinese clients that omit locale.
	DefaultLocale = LocaleZhCN

	// HeaderAcceptLanguage is the standard HTTP request header used to negotiate response language.
	HeaderAcceptLanguage = "Accept-Language"
)

// NormalizeLocale normalizes a single BCP 47 / POSIX locale tag into one of the two supported
// canonical values ("zh-CN" or "en"), or returns "" when raw is empty, wildcard ("*"),
// unresolved ("system"/"auto"), or not a valid language tag.
//
// Rules:
//   - Any zh* primary subtag (zh, zh-CN, zh-Hans, zh-Hans-CN, zh-SG, zh-TW, zh-HK, zh_CN.UTF-8, ...) -> "zh-CN"
//   - Any other valid explicit language tag (en, en-US, en-GB, fr-FR, ja-JP, ...) -> "en"
//   - Empty / wildcard / invalid -> ""
func NormalizeLocale(raw string) string {
	primary, ok := parsePrimaryLanguageSubtag(raw)
	if !ok {
		return ""
	}
	if primary == "zh" {
		return LocaleZhCN
	}
	return LocaleEn
}

// ResolveLocale normalizes raw to "zh-CN" or "en", falling back to DefaultLocale ("zh-CN")
// when raw is empty or unspecified (e.g., legacy push tokens with empty locale column).
func ResolveLocale(raw string) string {
	if norm := NormalizeLocale(raw); norm != "" {
		return norm
	}
	return DefaultLocale
}

// IsEnglishLocale reports whether raw resolves to English ("en").
func IsEnglishLocale(raw string) bool {
	return ResolveLocale(raw) == LocaleEn
}

type acceptLangEntry struct {
	primary string
	locale  string
	qMilli  int
	order   int
}

// ParseAcceptLanguageOptional parses an RFC 9110 Accept-Language header and returns the preferred
// canonical locale ("zh-CN" or "en"), or "" when the header is empty, wildcard-only, or contains
// no usable language ranges with q > 0.
func ParseAcceptLanguageOptional(header string) string {
	header = strings.TrimSpace(header)
	if header == "" {
		return ""
	}
	rawParts := strings.Split(header, ",")
	entries := make([]acceptLangEntry, 0, len(rawParts))
	for idx, part := range rawParts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		segments := strings.Split(part, ";")
		langRange := strings.TrimSpace(segments[0])
		if langRange == "" || langRange == "*" {
			continue
		}

		qMilli := 1000
		validQ := true
		for _, param := range segments[1:] {
			param = strings.TrimSpace(param)
			if param == "" {
				continue
			}
			eq := strings.IndexByte(param, '=')
			if eq <= 0 {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(param[:eq]))
			if key != "q" {
				continue
			}
			valStr := strings.TrimSpace(param[eq+1:])
			parsed, ok := parseRFC9110QValue(valStr)
			if !ok {
				validQ = false
				break
			}
			qMilli = parsed
		}
		if !validQ || qMilli == 0 {
			continue
		}

		primary, ok := parsePrimaryLanguageSubtag(langRange)
		if !ok {
			continue
		}
		loc := LocaleEn
		if primary == "zh" {
			loc = LocaleZhCN
		}
		entries = append(entries, acceptLangEntry{
			primary: primary,
			locale:  loc,
			qMilli:  qMilli,
			order:   idx,
		})
	}
	if len(entries) == 0 {
		return ""
	}

	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].qMilli != entries[j].qMilli {
			return entries[i].qMilli > entries[j].qMilli
		}
		return entries[i].order < entries[j].order
	})

	// Pass 1: prefer the highest-weighted explicitly supported language (zh* or en*).
	for _, e := range entries {
		if e.primary == "zh" || e.primary == "en" {
			return e.locale
		}
	}
	// Pass 2: if no supported language was listed, any explicit non-Chinese tag resolves to English.
	return entries[0].locale
}

// parseRFC9110QValue strictly parses an RFC 9110 Section 12.4.2 quality value:
//
//	qvalue = ( "0" [ "." 0*3DIGIT ] ) / ( "1" [ "." 0*3("0") ] )
//
// It returns the quality scaled to thousandths in [0, 1000].
func parseRFC9110QValue(s string) (int, bool) {
	if len(s) == 0 || len(s) > 5 {
		return 0, false
	}
	switch s[0] {
	case '0':
		if len(s) == 1 {
			return 0, true
		}
		if s[1] != '.' {
			return 0, false
		}
		q := 0
		mul := 100
		for i := 2; i < len(s); i++ {
			c := s[i]
			if c < '0' || c > '9' {
				return 0, false
			}
			q += int(c-'0') * mul
			mul /= 10
		}
		return q, true
	case '1':
		if len(s) == 1 {
			return 1000, true
		}
		if s[1] != '.' {
			return 0, false
		}
		for i := 2; i < len(s); i++ {
			if s[i] != '0' {
				return 0, false
			}
		}
		return 1000, true
	default:
		return 0, false
	}
}

// ParseAcceptLanguage parses an RFC 9110 Accept-Language header into "zh-CN" or "en",
// falling back to DefaultLocale ("zh-CN") when the header is missing or has no usable entries.
func ParseAcceptLanguage(header string) string {
	if loc := ParseAcceptLanguageOptional(header); loc != "" {
		return loc
	}
	return DefaultLocale
}

func parsePrimaryLanguageSubtag(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 64 {
		return "", false
	}
	// Strip optional POSIX encoding/modifier suffixes such as ".UTF-8" or "@euro".
	if idx := strings.IndexAny(s, ".@"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if s == "" || s == "*" {
		return "", false
	}
	s = strings.ToLower(strings.ReplaceAll(s, "_", "-"))
	parts := strings.Split(s, "-")
	primary := parts[0]
	// BCP 47 ISO 639 primary language subtags are 2-3 ASCII letters (excludes "system", "auto", etc.).
	if len(primary) < 2 || len(primary) > 3 {
		return "", false
	}
	for i := 0; i < len(primary); i++ {
		if primary[i] < 'a' || primary[i] > 'z' {
			return "", false
		}
	}
	for _, sub := range parts[1:] {
		if len(sub) == 0 || len(sub) > 8 {
			return "", false
		}
		for i := 0; i < len(sub); i++ {
			c := sub[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
				return "", false
			}
		}
	}
	return primary, true
}
