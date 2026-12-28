package summaryutil

import (
	"regexp"
	"strings"
)

const (
	MaxExtractedIdentifiers   = 200
	MaxAppendedSummaryHandles = 24

	TodoStatusCompleted = "completed"
)

// TodoItem is a minimal, zero-external-dependency representation of a tracked todo entry
// used for deterministic prompt formatting and summary preservation.
type TodoItem struct {
	Status string
	Title  string
}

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
// prior to topic compaction or carryover summarization so critical identifiers survive summarization.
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
// for injection into compaction or preheat prompts.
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
// in the summary are preserved verbatim in a compact <identifiers> tail.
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

// FormatActiveTodosBlock formats unfinished todo items (status != "completed")
// into an <active_todos> XML block for injection into compaction or preheat prompts.
func FormatActiveTodosBlock(todos []TodoItem) string {
	active := collectActiveTodos(todos)
	if len(active) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("<active_todos>\n")
	for _, item := range active {
		sb.WriteString("- [")
		sb.WriteString(item.Status)
		sb.WriteString("] ")
		sb.WriteString(strings.TrimSpace(item.Title))
		sb.WriteByte('\n')
	}
	sb.WriteString("</active_todos>")
	return sb.String()
}

// EnsureActiveTodosInSummary deterministically preserves unfinished todo items
// in a compact <active_todos> tail if the summary omitted them.
func EnsureActiveTodosInSummary(summary string, todos []TodoItem) string {
	summary = strings.TrimSpace(summary)
	active := collectActiveTodos(todos)
	if len(active) == 0 {
		return summary
	}
	missing := make([]string, 0, len(active))
	for _, item := range active {
		title := strings.TrimSpace(item.Title)
		if title == "" || strings.Contains(summary, title) {
			continue
		}
		missing = append(missing, "["+item.Status+"] "+title)
	}
	if len(missing) == 0 {
		return summary
	}
	tail := "<active_todos>" + strings.Join(missing, "; ") + "</active_todos>"
	if summary == "" {
		return tail
	}
	return summary + "\n" + tail
}

func collectActiveTodos(todos []TodoItem) []TodoItem {
	if len(todos) == 0 {
		return nil
	}
	out := make([]TodoItem, 0, len(todos))
	for _, item := range todos {
		if item.Status == TodoStatusCompleted {
			continue
		}
		if strings.TrimSpace(item.Title) == "" {
			continue
		}
		out = append(out, item)
	}
	return out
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
