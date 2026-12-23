package memory

import (
	"math"
	"regexp"
	"strings"
	"unicode"
)

const RedactedPlaceholder = "[REDACTED]"

var (
	rePEMBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reJWT      = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	reBearer   = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{12,}\b`)
	rePrefix   = regexp.MustCompile(`\b(?:sk-(?:ant-|proj-)?[A-Za-z0-9_-]{12,}|ghp_[A-Za-z0-9]{20,}|gho_[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,}|xoxb-[0-9A-Za-z-]{12,}|xoxp-[0-9A-Za-z-]{12,}|glpat-[0-9A-Za-z_-]{16,})\b`)
	reKVSecret = regexp.MustCompile(`(?i)\b(password|passwd|secret|api[_-]?key|access[_-]?token|auth[_-]?token|token)\s*([:=])\s*([^\s,;'"` + "`" + `]{4,})`)
	reWordTok  = regexp.MustCompile(`[A-Za-z0-9_/+=-]{24,}`)
)

type RedactResult struct {
	Content   string
	HadSecret bool
	Reasons   []string
}

// RedactSecrets detects and redacts API keys, PEM private keys, JWTs, Bearer tokens,
// password/secret/token key-value pairs, and high-entropy secret-like strings.
func RedactSecrets(input string) RedactResult {
	out := input
	var reasons []string
	mark := func(reason string) {
		for _, r := range reasons {
			if r == reason {
				return
			}
		}
		reasons = append(reasons, reason)
	}

	if rePEMBlock.MatchString(out) {
		out = rePEMBlock.ReplaceAllString(out, RedactedPlaceholder)
		mark("pem_private_key")
	}
	if reJWT.MatchString(out) {
		out = reJWT.ReplaceAllString(out, RedactedPlaceholder)
		mark("jwt")
	}
	if reBearer.MatchString(out) {
		out = reBearer.ReplaceAllString(out, "Bearer "+RedactedPlaceholder)
		mark("bearer_token")
	}
	if rePrefix.MatchString(out) {
		out = rePrefix.ReplaceAllString(out, RedactedPlaceholder)
		mark("known_key_prefix")
	}
	if reKVSecret.MatchString(out) {
		out = reKVSecret.ReplaceAllStringFunc(out, func(m string) string {
			sub := reKVSecret.FindStringSubmatch(m)
			if len(sub) < 4 {
				return RedactedPlaceholder
			}
			val := sub[3]
			if strings.EqualFold(val, RedactedPlaceholder) {
				return m
			}
			mark("kv_secret")
			return sub[1] + sub[2] + RedactedPlaceholder
		})
	}

	// High Shannon entropy token check (avoid flagging normal URLs/paths or already-redacted text).
	out = reWordTok.ReplaceAllStringFunc(out, func(tok string) string {
		if tok == RedactedPlaceholder || strings.HasPrefix(tok, "http") {
			return tok
		}
		if looksLikeHighEntropySecret(tok) {
			mark("high_entropy_secret")
			return RedactedPlaceholder
		}
		return tok
	})

	return RedactResult{
		Content:   out,
		HadSecret: len(reasons) > 0,
		Reasons:   reasons,
	}
}

func looksLikeHighEntropySecret(tok string) bool {
	if len(tok) < 24 {
		return false
	}
	var hasLower, hasUpper, hasDigit bool
	for _, r := range tok {
		switch {
		case unicode.IsLower(r):
			hasLower = true
		case unicode.IsUpper(r):
			hasUpper = true
		case unicode.IsDigit(r):
			hasDigit = true
		}
	}
	classes := 0
	if hasLower {
		classes++
	}
	if hasUpper {
		classes++
	}
	if hasDigit {
		classes++
	}
	if classes < 2 {
		return false
	}
	return shannonEntropy(tok) >= 4.0
}

func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	freq := make(map[rune]int)
	total := 0
	for _, r := range s {
		freq[r]++
		total++
	}
	var ent float64
	for _, c := range freq {
		p := float64(c) / float64(total)
		ent -= p * math.Log2(p)
	}
	return ent
}
