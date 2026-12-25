package worker

import (
	"regexp"
	"strings"
)

const (
	MaxExtractedIdentifiers    = 200
	MaxAppendedSummaryHandles  = 24
)

var (
	reURL         = regexp.MustCompile(`https?://[^\s<>'"` + "`" + `)\]}，。；！？]+`)
	reUUID        = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
	reEmail       = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)
	reOverflowRef = regexp.MustCompile(`\bovf_[0-9a-fA-F]{8,24}\b`)
	reTicketRef   = regexp.MustCompile(`\b(?:PR|ISSUE|TASK|REQ|RUN|MSG|APPROVAL|BUG|JIRA)[-#][0-9A-Za-z_-]{1,32}\b`)
	reHashIssue   = regexp.MustCompile(`(?:^|[\s(（【])(#[0-9]{2,8})\b`)
	reAbsPath     = regexp.MustCompile(`(?:^|[\s(（'"` + "`" + `])(/[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)+)`)
	reRelPath     = regexp.MustCompile(`\b(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+\.[A-Za-z0-9]{1,10}\b`)
	reSemver      = regexp.MustCompile(`\bv\d+\.\d+\.\d+(?:[-+][A-Za-z0-9._-]+)?\b`)
	reHexHash     = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
)

// ExtractIdentifiers performs deterministic code-level extraction of opaque handles
// (URLs, file paths, UUIDs, overflow ref_ids, issue/PR IDs, semver tags, commit hashes, emails)
// prior to topic compaction so critical identifiers survive LLM summarization.
func ExtractIdentifiers(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	seen := make(map[string]struct{}, 32)
	out := make([]string, 0, 32)

	add := func(raw string) {
		if len(out) >= MaxExtractedIdentifiers {
			return
		}
		cleaned := cleanIdentifierToken(raw)
		if cleaned == "" {
			return
		}
		if _, dup := seen[cleaned]; dup {
			return
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
	}

	for _, m := range reURL.FindAllString(text, -1) {
		add(m)
	}
	for _, m := range reUUID.FindAllString(text, -1) {
		add(m)
	}
	for _, m := range reOverflowRef.FindAllString(text, -1) {
		add(m)
	}
	for _, m := range reEmail.FindAllString(text, -1) {
		add(m)
	}
	for _, m := range reTicketRef.FindAllString(text, -1) {
		add(m)
	}
	for _, sm := range reHashIssue.FindAllStringSubmatch(text, -1) {
		if len(sm) >= 2 {
			add(sm[1])
		}
	}
	for _, sm := range reAbsPath.FindAllStringSubmatch(text, -1) {
		if len(sm) >= 2 {
			add(sm[1])
		}
	}
	for _, m := range reRelPath.FindAllString(text, -1) {
		// Avoid duplicating paths that are already part of captured URLs.
		if strings.Contains(text, "://"+m) || strings.Contains(text, "/"+m) && containsSubstring(out, m) {
			continue
		}
		add(m)
	}
	for _, m := range reSemver.FindAllString(text, -1) {
		add(m)
	}
	for _, m := range reHexHash.FindAllString(text, -1) {
		if hasDigitAndHexLetter(m) && !containsSubstring(out, m) {
			add(m)
		}
	}
	return out
}

// FormatIdentifiersBlock formats extracted identifiers into a compact <identifiers> XML block
// for injection into the compaction prompt.
func FormatIdentifiersBlock(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("<identifiers>\n")
	for _, id := range ids {
		sb.WriteString("- ")
		sb.WriteString(id)
		sb.WriteByte('\n')
	}
	sb.WriteString("</identifiers>")
	return sb.String()
}

// EnsureIdentifiersInSummary guarantees that extracted opaque handles not already present
// in the LLM-generated summary are preserved verbatim in a compact <identifiers> tail.
func EnsureIdentifiersInSummary(summary string, ids []string) string {
	summary = strings.TrimSpace(summary)
	if len(ids) == 0 {
		return summary
	}
	missing := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" || strings.Contains(summary, id) {
			continue
		}
		missing = append(missing, id)
		if len(missing) >= MaxAppendedSummaryHandles {
			break
		}
	}
	if len(missing) == 0 {
		return summary
	}
	tail := "<identifiers>" + strings.Join(missing, ", ") + "</identifiers>"
	if summary == "" {
		return tail
	}
	return summary + "\n" + tail
}

func cleanIdentifierToken(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "\"'`()[]{}<>.,;:!?，。；！？")
	return strings.TrimSpace(s)
}

func containsSubstring(list []string, sub string) bool {
	for _, item := range list {
		if strings.Contains(item, sub) {
			return true
		}
	}
	return false
}

func hasDigitAndHexLetter(s string) bool {
	var hasDigit, hasLetter bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
		} else if c >= 'a' && c <= 'f' {
			hasLetter = true
		}
		if hasDigit && hasLetter {
			return true
		}
	}
	return false
}
