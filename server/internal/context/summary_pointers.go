package context

import (
	stdctx "context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/summaryutil"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// MaxCheckpointSummaryPointers caps verified [msg:...] / [att:...] pointers in 4-section checkpoint summaries.
	MaxCheckpointSummaryPointers = 12
	// MaxCompactSummaryPointers caps verified [msg:...] / [att:...] pointers in 4-line compact summaries (<=300 tokens).
	MaxCompactSummaryPointers = 4

	SectionHeaderGoal      = "## 当前目标"
	SectionHeaderDecisions = "## 已敲定结论与约束"
	SectionHeaderPending   = "## 未完成待办与待决问题"
	SectionHeaderEntities  = "## 关键实体与原文指针"
)

// CheckpointCompactionSystemPrompt instructs both 70% async pre-compaction and 80% sync compaction
// to emit the V2.14 4-section pointer-aware structured Markdown summary (<= 1,500 tokens).
const CheckpointCompactionSystemPrompt = `You are Fairy's conversation context compactor.
Merge <previous_summary> (if present) with <dropped_turns> into a concise, strictly factual rolling checkpoint summary (<= 1500 tokens) written in the same primary language as the conversation.

You MUST use these exact 4 Markdown section headings in order:
## 当前目标
- Summarize the core task, current stage, and background goal.

## 已敲定结论与约束
- [MANDATORY INHERITANCE] List all confirmed decisions, hard parameters, tech choices, ports, budgets, deadlines, and non-negotiable constraints.
- If <previous_summary> exists, you MUST preserve every confirmed conclusion and constraint from its "## 已敲定结论与约束" section unless explicitly overturned or revised in <dropped_turns> (when revised, note the update briefly). Never silently drop prior hard constraints.

## 未完成待办与待决问题
- List in-progress steps, ALL unfinished items from <active_todos>, and open questions awaiting user confirmation. Never claim truncated or unverified work is completed.

## 关键实体与原文指针
- List key proper nouns, file paths, URLs, versions, overflow ref_ids (ovf_*), dates, and exact numbers from <identifiers> and the turns.
- Include 8 to 12 high-value traceable pointers (at most 12) copied VERBATIM from the [msg:<id> | YYYY-MM-DD HH:MM] and [att:<id> | filename] annotations in <dropped_turns> or <previous_summary>, each followed by a brief factual takeaway:
  - [msg:<message_id> | YYYY-MM-DD HH:MM] concise factual note
  - [att:<attachment_id> | filename] concise factual note

STRICT RULES:
1. NEVER fabricate, shorten, modify, or guess any message_id or attachment_id. Only copy exact IDs present in the input.
2. Output plain Markdown text ONLY. Do NOT wrap in code fences and do NOT emit <analysis>, <thinking>, or <reasoning> blocks.`

// CompactFourLineSystemPrompt guides V2.9/V2.14 compact carryover/preheat summaries (<= 300 tokens).
const CompactFourLineSystemPrompt = `You are Fairy's lightweight background conversation summarizer.
Summarize the active conversation segment into a concise 4-line handover brief (<= 300 tokens) in the same primary language as the conversation.

You MUST use this exact 4-line structure:
目标：<core user goal and current task>
结论：<key confirmed decisions, hard constraints, or completed deliverables>
待办：<unfinished items and next steps; MUST retain all unfinished items from <active_todos>>
关键指针：<key opaque identifiers from <identifiers> plus 2 to 4 high-value verbatim pointers copied from [msg:<id> | YYYY-MM-DD HH:MM] or [att:<id> | filename] in the transcript>

STRICT RULES:
1. NEVER fabricate or modify any message_id or attachment_id. Only copy exact IDs present in the input.
2. Output ONLY the 4 lines of plain text (no markdown fences, no <analysis>/<thinking> blocks, no preamble).`

var (
	scratchpadTagNames = map[string]struct{}{
		"analysis":   {},
		"thinking":   {},
		"think":      {},
		"reasoning":  {},
		"thought":    {},
		"scratchpad": {},
	}
	reSummaryPointerTag     = regexp.MustCompile(`(?i)\[(msg|att):\s*([^\s\]\|]+)(?:\s*\|\s*([^\]]*))?\]`)
	reTrailingBrokenPointer = regexp.MustCompile(`(?i)\[(?:msg|att):[^\]]*$`)
	reMultiSpaces           = regexp.MustCompile(`[ \t]{2,}`)
)

// PointerSanitizeStats records telemetry counters for ValidateAndSanitizeSummaryPointers.
type PointerSanitizeStats struct {
	Kept                 int
	StrippedHallucinated int
	StrippedOverflow     int
	StrippedDuplicate    int
}

// StripReasoningScratchpad removes leaked <analysis>/<thinking>/<think>/<reasoning>/<thought>/<scratchpad>
// scratchpad blocks (Alma PM-249) and outer markdown code fences before persisting summaries.
// Uses a linear-time case-insensitive depth-tracking tag parser that handles case-mixed nested
// tags (<THINKING>...<thinking>...</thinking> tail</THINKING>), MaxTokens-truncated unclosed
// opening tags, self-closing tags, and orphan closing tags (</think>).
func StripReasoningScratchpad(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = stripScratchpadTags(s)
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		s = strings.TrimSpace(s)
		if strings.HasSuffix(s, "```") {
			s = strings.TrimSuffix(s, "```")
		}
	}
	return strings.TrimSpace(s)
}

func stripScratchpadTags(s string) string {
	if !strings.Contains(s, "<") {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	stack := make([]string, 0, 4)

	n := len(s)
	i := 0
	for i < n {
		if s[i] == '<' {
			if tagName, isClose, isSelfClose, endIdx, ok := parseScratchpadTag(s, i); ok {
				if isClose {
					// Pop matching open tag (and any unclosed inner scratchpad tags);
					// orphan closing tags when stack is empty are simply dropped.
					for k := len(stack) - 1; k >= 0; k-- {
						if stack[k] == tagName {
							stack = stack[:k]
							break
						}
					}
				} else if !isSelfClose {
					stack = append(stack, tagName)
				}
				i = endIdx
				continue
			}
		}
		if len(stack) == 0 {
			out.WriteByte(s[i])
		}
		i++
	}
	return out.String()
}

func parseScratchpadTag(s string, start int) (name string, isClose bool, isSelfClose bool, endIdx int, ok bool) {
	n := len(s)
	if start >= n || s[start] != '<' {
		return "", false, false, start, false
	}
	j := start + 1
	if j < n && s[j] == '/' {
		isClose = true
		j++
	}
	nameStart := j
	for j < n {
		c := s[j]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			j++
			continue
		}
		break
	}
	if j == nameStart {
		return "", false, false, start, false
	}
	lowerName := strings.ToLower(s[nameStart:j])
	if _, valid := scratchpadTagNames[lowerName]; !valid {
		return "", false, false, start, false
	}
	// Require a clean tag boundary after tag name ('>', '/', or ASCII whitespace).
	if j >= n {
		return "", false, false, start, false
	}
	boundary := s[j]
	if boundary != '>' && boundary != '/' && boundary != ' ' && boundary != '\t' && boundary != '\n' && boundary != '\r' {
		return "", false, false, start, false
	}
	closeBracket := strings.IndexByte(s[j:], '>')
	if closeBracket < 0 {
		return "", false, false, start, false
	}
	endPos := j + closeBracket
	if !isClose {
		beforeGT := strings.TrimSpace(s[j:endPos])
		if strings.HasSuffix(beforeGT, "/") {
			isSelfClose = true
		}
	}
	return lowerName, isClose, isSelfClose, endPos + 1, true
}

// StripAllSummaryPointers removes every [msg:...] and [att:...] tag from raw untrusted text
// (e.g. user/assistant/tool prose) while preserving surrounding natural language and newlines.
func StripAllSummaryPointers(text string) string {
	if !strings.Contains(text, "[") {
		return text
	}
	cleaned := reSummaryPointerTag.ReplaceAllString(text, "")
	if cleaned == text {
		return text
	}
	lines := strings.Split(cleaned, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(reMultiSpaces.ReplaceAllString(line, " "))
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// clipPrefixBeforePartialPointer pulls cutByte back before the opening '[' whenever a
// truncation boundary lands inside a [msg:...] or [att:...] pointer tag (preventing
// half-UUID / broken-bracket pointer leakage). Also strips any trailing unclosed
// [msg:... / [att:... fragment as defense-in-depth.
func clipPrefixBeforePartialPointer(s string, cutByte int) string {
	if cutByte <= 0 {
		return ""
	}
	if cutByte > len(s) {
		cutByte = len(s)
	}
	if strings.Contains(s, "[") {
		for _, loc := range reSummaryPointerTag.FindAllStringIndex(s, -1) {
			if loc[0] < cutByte && cutByte < loc[1] {
				cutByte = loc[0]
				break
			}
		}
	}
	prefix := strings.TrimSpace(s[:cutByte])
	if prefix == "" {
		return ""
	}
	if loc := reTrailingBrokenPointer.FindStringIndex(prefix); loc != nil {
		prefix = strings.TrimSpace(prefix[:loc[0]])
	}
	return prefix
}

// ExtractValidatedPointerIDs extracts existing [msg:<id>...] and [att:<id>...] IDs from a
// previously server-validated summary so multi-roll compaction can inherit prior pointers.
func ExtractValidatedPointerIDs(summary string) (msgIDs map[string]struct{}, attIDs map[string]struct{}) {
	msgIDs = make(map[string]struct{})
	attIDs = make(map[string]struct{})
	if strings.TrimSpace(summary) == "" {
		return msgIDs, attIDs
	}
	matches := reSummaryPointerTag.FindAllStringSubmatch(summary, -1)
	for _, m := range matches {
		if len(m) < 3 {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(m[1]))
		id := strings.TrimSpace(m[2])
		if id == "" {
			continue
		}
		if kind == "msg" {
			msgIDs[id] = struct{}{}
		} else if kind == "att" {
			attIDs[id] = struct{}{}
		}
	}
	return msgIDs, attIDs
}

// SanitizePrevSummaryWithStore verifies every [msg:...] and [att:...] pointer already embedded
// in prevSummary against tenant-scoped store ownership tables for (userID, botID). Any forged,
// deleted, superseded, empty-carrier, or cross-tenant/cross-bot pointer is stripped while
// preserving surrounding natural-language takeaways. Fails closed if st is nil or a query errors.
func SanitizePrevSummaryWithStore(
	ctx stdctx.Context,
	st store.Store,
	userID, botID, prevSummary string,
	maxPointers int,
) (string, PointerSanitizeStats) {
	trimmed := strings.TrimSpace(prevSummary)
	if trimmed == "" || !ContainsAnySummaryPointer(trimmed) {
		return trimmed, PointerSanitizeStats{}
	}
	candMsgMap, candAttMap := ExtractValidatedPointerIDs(trimmed)
	var allowedMsg, allowedAtt map[string]struct{}
	if st != nil {
		if len(candMsgMap) > 0 {
			candMsgs := make([]string, 0, len(candMsgMap))
			for id := range candMsgMap {
				candMsgs = append(candMsgs, id)
			}
			if owned, err := st.FilterOwnedMessageIDs(ctx, userID, botID, candMsgs); err == nil {
				allowedMsg = owned
			}
		}
		if len(candAttMap) > 0 {
			candAtts := make([]string, 0, len(candAttMap))
			for id := range candAttMap {
				candAtts = append(candAtts, id)
			}
			if owned, err := st.FilterOwnedAttachmentIDs(ctx, userID, botID, candAtts); err == nil {
				allowedAtt = owned
			}
		}
	}
	if maxPointers <= 0 {
		maxPointers = MaxCheckpointSummaryPointers
	}
	return ValidateAndSanitizeSummaryPointers(trimmed, allowedMsg, allowedAtt, maxPointers)
}

// ContainsAttachmentPointer returns true when text contains at least one concrete [att:<id>...] pointer
// (case-insensitive, tolerant of optional whitespace after the colon, ignoring instructional template
// placeholders like [att:<id>] or [att:<attachment_id>]).
// Used by Assembler to keep attachment_read/attachment_search tools activated after older
// attachment-bearing turns have been compacted into compaction_summary or prev_topic_summary.
func ContainsAttachmentPointer(text string) bool {
	if !strings.Contains(text, "[") {
		return false
	}
	matches := reSummaryPointerTag.FindAllStringSubmatch(text, -1)
	for _, m := range matches {
		if len(m) < 3 {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(m[1]), "att") {
			continue
		}
		id := strings.TrimSpace(m[2])
		if id == "" || isTemplatePointerPlaceholder(id) {
			continue
		}
		return true
	}
	return false
}

// ContainsAnySummaryPointer reports whether text contains any concrete [msg:...] or [att:...] pointer tag.
func ContainsAnySummaryPointer(text string) bool {
	if !strings.Contains(text, "[") {
		return false
	}
	matches := reSummaryPointerTag.FindAllStringSubmatch(text, -1)
	for _, m := range matches {
		if len(m) < 3 {
			continue
		}
		id := strings.TrimSpace(m[2])
		if id != "" && !isTemplatePointerPlaceholder(id) {
			return true
		}
	}
	return false
}

func isTemplatePointerPlaceholder(id string) bool {
	return strings.HasPrefix(id, "<") && strings.HasSuffix(id, ">")
}

func isAllowedPointerID(allowed map[string]struct{}, id string) bool {
	if len(allowed) == 0 || id == "" {
		return false
	}
	if _, ok := allowed[id]; ok {
		return true
	}
	if lower := strings.ToLower(id); lower != id {
		if _, ok := allowed[lower]; ok {
			return true
		}
	}
	return false
}

// ValidateAndSanitizeSummaryPointers deterministically enforces server-side anti-hallucination
// verification on summary pointer tags:
//   - Only [msg:<id>...] whose <id> is in allowedMsgIDs and [att:<id>...] whose <id> is in
//     allowedAttIDs are preserved.
//   - Duplicate tags referencing the same kind:id and tags exceeding maxPointers are stripped.
//   - Stripping removes ONLY the invalid [msg:...]/[att:...] tag while preserving 100% of the
//     surrounding natural-language takeaway text.
func ValidateAndSanitizeSummaryPointers(
	summary string,
	allowedMsgIDs map[string]struct{},
	allowedAttIDs map[string]struct{},
	maxPointers int,
) (string, PointerSanitizeStats) {
	var stats PointerSanitizeStats
	if strings.TrimSpace(summary) == "" {
		return "", stats
	}
	if maxPointers <= 0 {
		maxPointers = MaxCheckpointSummaryPointers
	}

	seen := make(map[string]struct{}, maxPointers)
	var out strings.Builder
	out.Grow(len(summary))

	locs := reSummaryPointerTag.FindAllStringSubmatchIndex(summary, -1)
	lastIdx := 0
	for _, loc := range locs {
		if len(loc) < 6 {
			continue
		}
		out.WriteString(summary[lastIdx:loc[0]])
		fullMatch := summary[loc[0]:loc[1]]
		rawKind := summary[loc[2]:loc[3]]
		kind := strings.ToLower(strings.TrimSpace(rawKind))
		id := strings.TrimSpace(summary[loc[4]:loc[5]])

		allowed := false
		switch kind {
		case "msg":
			allowed = isAllowedPointerID(allowedMsgIDs, id)
		case "att":
			allowed = isAllowedPointerID(allowedAttIDs, id)
		}

		if !allowed {
			stats.StrippedHallucinated++
			lastIdx = loc[1]
			continue
		}

		dedupeKey := kind + ":" + strings.ToLower(id)
		if _, dup := seen[dedupeKey]; dup {
			stats.StrippedDuplicate++
			lastIdx = loc[1]
			continue
		}
		if stats.Kept >= maxPointers {
			stats.StrippedOverflow++
			lastIdx = loc[1]
			continue
		}

		seen[dedupeKey] = struct{}{}
		stats.Kept++
		if rawKind != kind || strings.HasPrefix(summary[loc[3]+1:loc[4]], " ") || strings.HasPrefix(summary[loc[3]+1:loc[4]], "\t") {
			if len(loc) >= 8 && loc[6] >= 0 && loc[7] >= 0 {
				label := strings.TrimSpace(summary[loc[6]:loc[7]])
				if label != "" {
					out.WriteString(fmt.Sprintf("[%s:%s | %s]", kind, id, label))
				} else {
					out.WriteString(fmt.Sprintf("[%s:%s]", kind, id))
				}
			} else {
				out.WriteString(fmt.Sprintf("[%s:%s]", kind, id))
			}
		} else {
			out.WriteString(fullMatch)
		}
		lastIdx = loc[1]
	}
	out.WriteString(summary[lastIdx:])

	// Normalize intra-line spacing left behind by stripped tags without altering line structure.
	lines := strings.Split(out.String(), "\n")
	cleanedLines := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmedRight := strings.TrimRight(line, " \t")
		if trimmedRight == "" {
			cleanedLines = append(cleanedLines, "")
			continue
		}
		leading := len(trimmedRight) - len(strings.TrimLeft(trimmedRight, " \t"))
		prefix := trimmedRight[:leading]
		body := reMultiSpaces.ReplaceAllString(strings.TrimSpace(trimmedRight[leading:]), " ")
		// Clean bare bullet artifacts like "- " with nothing after if an entire line was just a fake tag.
		if body == "-" || body == "*" || body == "•" {
			continue
		}
		body = strings.ReplaceAll(body, "- ,", "-")
		body = strings.ReplaceAll(body, "- ;", "-")
		body = strings.ReplaceAll(body, "- ；", "-")
		cleanedLines = append(cleanedLines, prefix+body)
	}
	return strings.TrimSpace(strings.Join(cleanedLines, "\n")), stats
}

// FormatMessagePointer formats a verified message pointer tag in user-local YYYY-MM-DD HH:MM.
func FormatMessagePointer(msgID string, createdAt time.Time, loc *time.Location) string {
	id := strings.TrimSpace(msgID)
	if id == "" {
		return ""
	}
	if createdAt.IsZero() {
		return fmt.Sprintf("[msg:%s]", id)
	}
	if loc == nil {
		loc = time.UTC
	}
	return fmt.Sprintf("[msg:%s | %s]", id, createdAt.In(loc).Format("2006-01-02 15:04"))
}

// FormatAttachmentPointer formats a verified attachment pointer tag with sanitized filename.
func FormatAttachmentPointer(attID, filename string) string {
	id := strings.TrimSpace(attID)
	if id == "" {
		return ""
	}
	cleanName := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(filename, "]", ""), "\n", " "))
	if cleanName == "" {
		cleanName = "attachment"
	}
	cleanName = truncateRunes(cleanName, 64)
	return fmt.Sprintf("[att:%s | %s]", id, cleanName)
}

// StructuredCompactionInput carries the sanitized prompt transcript, tenant-scoped pointer
// allowlists, unfinished todos, and extracted opaque identifiers for compaction.
type StructuredCompactionInput struct {
	Transcript    string
	AllowedMsgIDs map[string]struct{}
	AllowedAttIDs map[string]struct{}
	ActiveTodos   []protocol.TodoItemDTO
	Identifiers   []string
}

// IsEmptyCarrierMessage returns true for V2.11 lazy artifact carrier rows that carry no visible
// text content. Such hollow carriers must never enter [msg:<id>] pointer allowlists or prose transcripts,
// while their seq / todos / tool steps remain accounted for on the enclosing turn.
func IsEmptyCarrierMessage(m store.Message) bool {
	return m.IsCarrier && strings.TrimSpace(m.Content) == ""
}

// BuildStructuredCompactionTranscript builds the shared prompt payload for both 70% async
// pre-compaction and 80% sync checkpoint compaction, injecting real [msg:...] and [att:...]
// tags while stripping system headers/XML (PM-720/PM-737) and omitting raw binary/full doc text.
func BuildStructuredCompactionTranscript(
	prevSummary string,
	dropped []CompactionTurn,
	attByMsgID map[string][]store.Attachment,
	activeTZ string,
) StructuredCompactionInput {
	loc, _ := loadLocationOrDefault(activeTZ)
	allowedMsgIDs, allowedAttIDs := ExtractValidatedPointerIDs(prevSummary)

	var (
		sb           strings.Builder
		anchorCorpus strings.Builder
		latestTodos  []protocol.TodoItemDTO
	)

	if prev := strings.TrimSpace(prevSummary); prev != "" {
		sb.WriteString("<previous_summary>\n")
		sb.WriteString(prev)
		sb.WriteString("\n</previous_summary>\n\n")
		anchorCorpus.WriteString(prev)
		anchorCorpus.WriteByte('\n')
	}

	sb.WriteString("<dropped_turns>\n")
	for _, trn := range dropped {
		for _, m := range trn.Messages {
			if m.Role == protocol.MessageRoleSystemEvent || m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed {
				continue
			}
			if len(m.TodoItems) > 0 {
				latestTodos = m.TodoItems
			}
			if IsEmptyCarrierMessage(m) {
				continue
			}
			if m.ID != "" {
				allowedMsgIDs[m.ID] = struct{}{}
			}

			msgPtr := FormatMessagePointer(m.ID, m.CreatedAt, loc)
			pureText := strings.TrimSpace(StripAllSummaryPointers(memory.ExtractPureUserText(m.Content)))
			if pureText != "" {
				truncated := truncateRunes(pureText, 1200)
				if msgPtr != "" {
					sb.WriteString(fmt.Sprintf("%s %s: %s\n", msgPtr, m.Role, truncated))
				} else {
					sb.WriteString(fmt.Sprintf("%s: %s\n", m.Role, truncated))
				}
				anchorCorpus.WriteString(truncated)
				anchorCorpus.WriteByte('\n')
			}

			for _, att := range attByMsgID[m.ID] {
				if att.ID != "" {
					allowedAttIDs[att.ID] = struct{}{}
				}
				attPtr := FormatAttachmentPointer(att.ID, att.Filename)
				ph := strings.TrimSpace(StripAllSummaryPointers(att.SummaryPlaceholder))
				if ph == "" {
					ph = fmt.Sprintf("[Attachment: %s]", strings.TrimSpace(att.Filename))
				}
				ph = truncateRunes(ph, 120)
				if attPtr != "" {
					sb.WriteString(fmt.Sprintf("%s %s\n", attPtr, ph))
				} else {
					sb.WriteString(ph + "\n")
				}
				anchorCorpus.WriteString(ph)
				anchorCorpus.WriteByte('\n')
			}
		}

		// Also include compact tool call/result summaries from rendered ChatMessages (which already
		// reflect PM-719/PM-756 ToolClearMarks replay), without duplicating user/assistant prose.
		for _, cm := range trn.ChatMessages {
			switch cm.Role {
			case llm.RoleAssistant:
				for _, tc := range cm.ToolCalls {
					line := fmt.Sprintf("assistant_tool_call: %s(%s)", tc.Name, truncateRunes(StripAllSummaryPointers(string(tc.Arguments)), 200))
					sb.WriteString(line + "\n")
					anchorCorpus.WriteString(line + "\n")
				}
			case llm.RoleTool:
				if cm.ToolResult != nil {
					line := fmt.Sprintf("tool_result(%s): %s", cm.ToolResult.Name, truncateRunes(StripAllSummaryPointers(cm.ToolResult.Content), 400))
					sb.WriteString(line + "\n")
					anchorCorpus.WriteString(line + "\n")
				}
			}
		}
	}
	sb.WriteString("</dropped_turns>")

	var utilTodos []summaryutil.TodoItem
	for _, td := range latestTodos {
		utilTodos = append(utilTodos, summaryutil.TodoItem{Status: string(td.Status), Title: td.Title})
	}
	if todoBlock := summaryutil.FormatActiveTodosBlock(utilTodos); todoBlock != "" {
		sb.WriteString("\n\n")
		sb.WriteString(todoBlock)
	}

	identifiers := summaryutil.ExtractIdentifiers(anchorCorpus.String())
	if idBlock := summaryutil.FormatIdentifiersBlock(identifiers); idBlock != "" {
		sb.WriteString("\n\n")
		sb.WriteString(idBlock)
	}

	return StructuredCompactionInput{
		Transcript:    sb.String(),
		AllowedMsgIDs: allowedMsgIDs,
		AllowedAttIDs: allowedAttIDs,
		ActiveTodos:   latestTodos,
		Identifiers:   identifiers,
	}
}

// ExtractSectionLines extracts non-empty content lines under a specific "## ..." heading from a
// 4-section checkpoint summary. Returns nil when the heading is absent (e.g. legacy free-text).
func ExtractSectionLines(summary, heading string) []string {
	if strings.TrimSpace(summary) == "" {
		return nil
	}
	lines := strings.Split(summary, "\n")
	inSection := false
	var out []string
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "## ") {
			if trimmed == heading {
				inSection = true
				continue
			}
			if inSection {
				break
			}
		}
		if inSection && trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// BuildDeterministicCheckpointSummaryWithMeta produces a 4-section pointer-aware checkpoint
// summary purely in Go (0 LLM) with exact structural parity to the LLM path, mandatory
// inheritance of prior "## 已敲定结论与约束", unfinished active_todos, opaque identifiers,
// and up to 12 real [msg:...] / [att:...] pointers bounded within maxTokens.
func BuildDeterministicCheckpointSummaryWithMeta(
	prevSummary string,
	dropped []CompactionTurn,
	attByMsgID map[string][]store.Attachment,
	activeTZ string,
	activeTodos []protocol.TodoItemDTO,
	maxTokens int,
) string {
	if maxTokens <= 0 {
		maxTokens = CompactionSummaryMaxToks
	}
	loc, _ := loadLocationOrDefault(activeTZ)
	allowedMsgIDs, allowedAttIDs := ExtractValidatedPointerIDs(prevSummary)

	// 1. Goal section: inherit from prevSummary or derive from earliest/latest dropped user turn.
	goalLines := ExtractSectionLines(prevSummary, SectionHeaderGoal)
	if len(goalLines) == 0 {
		for _, trn := range dropped {
			for _, m := range trn.Messages {
				if m.Role == protocol.MessageRoleUser {
					if txt := strings.TrimSpace(StripAllSummaryPointers(memory.ExtractPureUserText(m.Content))); txt != "" {
						goalLines = append(goalLines, "- "+truncateRunes(strings.Join(strings.Fields(txt), " "), 180))
						break
					}
				}
			}
			if len(goalLines) > 0 {
				break
			}
		}
	}
	if len(goalLines) == 0 {
		goalLines = []string{"- 延续当前会话上下文与既定任务。"}
	}

	// 2. Confirmed Decisions & Constraints (MANDATORY INHERITANCE across rolling compactions).
	decisionLines := ExtractSectionLines(prevSummary, SectionHeaderDecisions)
	if len(decisionLines) == 0 && strings.TrimSpace(prevSummary) != "" && !strings.Contains(prevSummary, SectionHeaderGoal) {
		// Backward compatibility: legacy free-text previous summary becomes inherited baseline.
		decisionLines = append(decisionLines, "- "+truncateToTokens(strings.TrimSpace(prevSummary), maxTokens/4))
	}
	// Supplement with concise takeaways from dropped assistant/user decisions if still sparse.
	seenDec := make(map[string]struct{}, len(decisionLines))
	for _, dl := range decisionLines {
		seenDec[dl] = struct{}{}
	}
	for _, trn := range dropped {
		for _, m := range trn.Messages {
			if m.Role == protocol.MessageRoleSystemEvent || m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed || IsEmptyCarrierMessage(m) {
				continue
			}
			txt := strings.TrimSpace(StripAllSummaryPointers(memory.ExtractPureUserText(m.Content)))
			if txt == "" {
				continue
			}
			single := strings.Join(strings.Fields(txt), " ")
			if len(decisionLines) < 6 && (m.Role == protocol.MessageRoleAssistant || containsDecisionKeyword(single)) {
				entry := "- " + truncateRunes(single, 160)
				if _, dup := seenDec[entry]; !dup {
					seenDec[entry] = struct{}{}
					decisionLines = append(decisionLines, entry)
				}
			}
		}
	}
	if len(decisionLines) == 0 {
		decisionLines = []string{"- 暂无新增已敲定结论，细节见下方原文指针。"}
	}

	// 3. Pending todos & open questions.
	var pendingLines []string
	var latestTodos []protocol.TodoItemDTO
	if len(activeTodos) > 0 {
		latestTodos = activeTodos
	} else {
		for i := len(dropped) - 1; i >= 0; i-- {
			for j := len(dropped[i].Messages) - 1; j >= 0; j-- {
				if len(dropped[i].Messages[j].TodoItems) > 0 {
					latestTodos = dropped[i].Messages[j].TodoItems
					break
				}
			}
			if len(latestTodos) > 0 {
				break
			}
		}
	}
	for _, td := range latestTodos {
		st := strings.ToLower(strings.TrimSpace(string(td.Status)))
		if st == "done" || st == "completed" || st == "canceled" || st == "cancelled" {
			continue
		}
		if title := strings.TrimSpace(td.Title); title != "" {
			pendingLines = append(pendingLines, fmt.Sprintf("- [%s] %s", st, truncateRunes(title, 120)))
		}
	}
	if len(pendingLines) == 0 {
		prevPending := ExtractSectionLines(prevSummary, SectionHeaderPending)
		if len(prevPending) > 0 {
			pendingLines = append(pendingLines, prevPending...)
		} else {
			pendingLines = []string{"- 暂无未完成待办。"}
		}
	}

	// 4. Key entities & verified [msg:...] / [att:...] pointers (max 12).
	var entityLines []string
	var corpus strings.Builder
	corpus.WriteString(prevSummary)
	corpus.WriteByte('\n')

	// Collect candidate pointers (prioritize attachment-bearing & key messages, keeping balance).
	type ptrCandidate struct {
		line string
	}
	var attPtrs []ptrCandidate
	var msgPtrs []ptrCandidate
	seenPtr := make(map[string]struct{})

	// Inherit up to 4 existing pointers from prevSummary's entities section first.
	for _, line := range ExtractSectionLines(prevSummary, SectionHeaderEntities) {
		if ContainsAnySummaryPointer(line) && len(msgPtrs) < 4 {
			msgPtrs = append(msgPtrs, ptrCandidate{line: ensureBullet(line)})
		}
	}

	for _, trn := range dropped {
		for _, m := range trn.Messages {
			if m.Role == protocol.MessageRoleSystemEvent || m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed || IsEmptyCarrierMessage(m) {
				continue
			}
			if m.ID != "" {
				allowedMsgIDs[m.ID] = struct{}{}
			}
			pure := strings.TrimSpace(StripAllSummaryPointers(memory.ExtractPureUserText(m.Content)))
			if pure != "" {
				corpus.WriteString(pure)
				corpus.WriteByte('\n')
			}
			for _, att := range attByMsgID[m.ID] {
				if att.ID == "" {
					continue
				}
				allowedAttIDs[att.ID] = struct{}{}
				key := "att:" + att.ID
				if _, dup := seenPtr[key]; dup {
					continue
				}
				seenPtr[key] = struct{}{}
				ph := strings.TrimSpace(StripAllSummaryPointers(att.SummaryPlaceholder))
				if ph == "" {
					ph = strings.TrimSpace(att.Filename)
				}
				attPtrs = append(attPtrs, ptrCandidate{
					line: fmt.Sprintf("- %s %s", FormatAttachmentPointer(att.ID, att.Filename), truncateRunes(ph, 100)),
				})
			}
			if m.ID != "" && pure != "" {
				key := "msg:" + m.ID
				if _, dup := seenPtr[key]; !dup {
					seenPtr[key] = struct{}{}
					single := strings.Join(strings.Fields(pure), " ")
					msgPtrs = append(msgPtrs, ptrCandidate{
						line: fmt.Sprintf("- %s %s: %s", FormatMessagePointer(m.ID, m.CreatedAt, loc), m.Role, truncateRunes(single, 140)),
					})
				}
			}
		}
	}

	ids := summaryutil.ExtractIdentifiers(corpus.String())
	if len(ids) > 0 {
		entityLines = append(entityLines, "- 关键标识："+strings.Join(ids, ", "))
	}

	// Select up to MaxCheckpointSummaryPointers (12): attachments first, then balanced head/tail messages.
	budgetPtrs := MaxCheckpointSummaryPointers
	for _, ap := range attPtrs {
		if budgetPtrs <= 0 {
			break
		}
		entityLines = append(entityLines, ap.line)
		budgetPtrs--
	}
	if len(msgPtrs) > budgetPtrs && budgetPtrs > 0 {
		// Keep half from oldest (goals/constraints) and half from newest (latest progress).
		head := budgetPtrs / 2
		tail := budgetPtrs - head
		picked := make([]ptrCandidate, 0, budgetPtrs)
		picked = append(picked, msgPtrs[:head]...)
		picked = append(picked, msgPtrs[len(msgPtrs)-tail:]...)
		msgPtrs = picked
	}
	for _, mp := range msgPtrs {
		if budgetPtrs <= 0 {
			break
		}
		entityLines = append(entityLines, mp.line)
		budgetPtrs--
	}
	if len(entityLines) == 0 {
		entityLines = []string{"- 暂无额外实体指针。"}
	}

	var sb strings.Builder
	sb.WriteString(SectionHeaderGoal + "\n")
	sb.WriteString(strings.Join(goalLines, "\n") + "\n\n")
	sb.WriteString(SectionHeaderDecisions + "\n")
	sb.WriteString(strings.Join(decisionLines, "\n") + "\n\n")
	sb.WriteString(SectionHeaderPending + "\n")
	sb.WriteString(strings.Join(pendingLines, "\n") + "\n\n")
	sb.WriteString(SectionHeaderEntities + "\n")
	sb.WriteString(strings.Join(entityLines, "\n"))

	sanitized, _ := ValidateAndSanitizeSummaryPointers(
		strings.TrimSpace(sb.String()),
		allowedMsgIDs,
		allowedAttIDs,
		MaxCheckpointSummaryPointers,
	)
	return truncateToTokens(sanitized, maxTokens)
}

// BuildDeterministicFourLineSummary produces the compact 4-line summary format (<= 300 tokens,
// 2-4 verified pointers) shared by topic_preheat, carryover_summary, and topic_compact fallbacks.
func BuildDeterministicFourLineSummary(
	msgs []store.Message,
	attByMsgID map[string][]store.Attachment,
	activeTZ string,
	latestTodos []protocol.TodoItemDTO,
	identifiers []string,
	maxTokens int,
) string {
	if maxTokens <= 0 {
		maxTokens = PrevSummaryMaxTokens
	}
	loc, _ := loadLocationOrDefault(activeTZ)

	var (
		goalPart       string
		conclusionPart string
		corpus         strings.Builder
		attPtrs        []string
		msgPtrs        []string
		seenPtr        = make(map[string]struct{})
		allowedMsgIDs  = make(map[string]struct{})
		allowedAttIDs  = make(map[string]struct{})
	)

	for _, m := range msgs {
		if m.Role == protocol.MessageRoleSystemEvent || m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed || IsEmptyCarrierMessage(m) {
			continue
		}
		if m.ID != "" {
			allowedMsgIDs[m.ID] = struct{}{}
		}
		pure := strings.TrimSpace(StripAllSummaryPointers(memory.ExtractPureUserText(m.Content)))
		if pure != "" {
			single := strings.Join(strings.Fields(pure), " ")
			corpus.WriteString(single)
			corpus.WriteByte('\n')
			if m.Role == protocol.MessageRoleUser {
				goalPart = truncateRunes(single, 90)
			}
			if m.Role == protocol.MessageRoleAssistant {
				conclusionPart = truncateRunes(single, 90)
			}
			if m.ID != "" {
				key := "msg:" + m.ID
				if _, dup := seenPtr[key]; !dup {
					seenPtr[key] = struct{}{}
					msgPtrs = append(msgPtrs, fmt.Sprintf("%s %s", FormatMessagePointer(m.ID, m.CreatedAt, loc), truncateRunes(single, 60)))
				}
			}
		}
		for _, att := range attByMsgID[m.ID] {
			if att.ID == "" {
				continue
			}
			allowedAttIDs[att.ID] = struct{}{}
			key := "att:" + att.ID
			if _, dup := seenPtr[key]; dup {
				continue
			}
			seenPtr[key] = struct{}{}
			entry := FormatAttachmentPointer(att.ID, att.Filename)
			if ph := strings.TrimSpace(StripAllSummaryPointers(att.SummaryPlaceholder)); ph != "" {
				entry += " " + truncateRunes(ph, 60)
			}
			attPtrs = append(attPtrs, entry)
		}
	}

	if goalPart == "" && conclusionPart == "" && len(latestTodos) == 0 && len(identifiers) == 0 && len(attPtrs) == 0 {
		return ""
	}
	if goalPart == "" {
		goalPart = "延续先前对话主题"
	}
	if conclusionPart == "" {
		conclusionPart = "详见关键原文指针"
	}

	var unfinished []string
	for _, td := range latestTodos {
		st := strings.ToLower(strings.TrimSpace(string(td.Status)))
		if st == "done" || st == "completed" || st == "canceled" || st == "cancelled" {
			continue
		}
		if title := strings.TrimSpace(td.Title); title != "" {
			unfinished = append(unfinished, truncateRunes(title, 50))
		}
	}
	todoPart := "无"
	if len(unfinished) > 0 {
		todoPart = strings.Join(unfinished, "；")
	}

	mergedIDs := identifiers
	if len(mergedIDs) == 0 {
		mergedIDs = summaryutil.ExtractIdentifiers(corpus.String())
	}

	// Assemble up to MaxCompactSummaryPointers (4) pointers: attachments first, then newest messages.
	var ptrParts []string
	if len(mergedIDs) > 0 {
		limitIDs := mergedIDs
		if len(limitIDs) > 4 {
			limitIDs = limitIDs[:4]
		}
		ptrParts = append(ptrParts, strings.Join(limitIDs, ", "))
	}
	rem := MaxCompactSummaryPointers
	for _, ap := range attPtrs {
		if rem <= 0 {
			break
		}
		ptrParts = append(ptrParts, ap)
		rem--
	}
	if len(msgPtrs) > rem && rem > 0 {
		msgPtrs = msgPtrs[len(msgPtrs)-rem:]
	}
	for _, mp := range msgPtrs {
		if rem <= 0 {
			break
		}
		ptrParts = append(ptrParts, mp)
		rem--
	}
	pointerPart := "无"
	if len(ptrParts) > 0 {
		pointerPart = strings.Join(ptrParts, "；")
	}

	// Compose compact 4-line summary, enforce pointer allowlist, and strictly fit within maxTokens.
	lines := []string{
		"目标：" + goalPart,
		"结论：" + conclusionPart,
		"待办：" + todoPart,
		"关键指针：" + pointerPart,
	}
	res, _ := ValidateAndSanitizeSummaryPointers(strings.Join(lines, "\n"), allowedMsgIDs, allowedAttIDs, MaxCompactSummaryPointers)
	if store.EstimateTokens(res) <= maxTokens {
		return res
	}
	// Shrink body segments proportionally while keeping all 4 labels and active todos/pointers intact.
	lines[0] = "目标：" + truncateRunes(goalPart, 48)
	lines[1] = "结论：" + truncateRunes(conclusionPart, 56)
	lines[2] = "待办：" + truncateRunes(todoPart, 64)
	lines[3] = "关键指针：" + truncateRunes(pointerPart, 120)
	res, _ = ValidateAndSanitizeSummaryPointers(strings.Join(lines, "\n"), allowedMsgIDs, allowedAttIDs, MaxCompactSummaryPointers)
	return truncateToTokens(res, maxTokens)
}

// CompressCheckpointToCompactFourLines converts a 4-section checkpoint summary into the compact
// 4-line format (<= maxTokens, <= 4 pointers) while gracefully preserving legacy free-text summaries.
func CompressCheckpointToCompactFourLines(checkpointSummary string, maxTokens int) string {
	trimmed := strings.TrimSpace(checkpointSummary)
	if trimmed == "" {
		return ""
	}
	if maxTokens <= 0 {
		maxTokens = PrevSummaryMaxTokens
	}
	// If already in 4-line format or legacy free-text without 4-section headers, truncate cleanly.
	if !strings.Contains(trimmed, SectionHeaderGoal) && !strings.Contains(trimmed, SectionHeaderDecisions) {
		return truncateToTokens(trimmed, maxTokens)
	}

	joinClean := func(lines []string, maxRunes int, fallback string) string {
		var parts []string
		for _, l := range lines {
			c := strings.TrimSpace(strings.TrimLeft(l, "-*• "))
			if c != "" {
				parts = append(parts, c)
			}
		}
		if len(parts) == 0 {
			return fallback
		}
		return truncateRunes(strings.Join(parts, "；"), maxRunes)
	}

	goal := joinClean(ExtractSectionLines(trimmed, SectionHeaderGoal), 70, "延续先前对话")
	decisions := joinClean(ExtractSectionLines(trimmed, SectionHeaderDecisions), 100, "详见原文指针")
	pending := joinClean(ExtractSectionLines(trimmed, SectionHeaderPending), 80, "无")

	// Extract up to MaxCompactSummaryPointers (4) verified pointer lines from entities section.
	var ptrLines []string
	var otherEnts []string
	for _, l := range ExtractSectionLines(trimmed, SectionHeaderEntities) {
		c := strings.TrimSpace(strings.TrimLeft(l, "-*• "))
		if c == "" {
			continue
		}
		if ContainsAnySummaryPointer(c) {
			if len(ptrLines) < MaxCompactSummaryPointers {
				ptrLines = append(ptrLines, truncateRunes(c, 80))
			}
		} else if len(otherEnts) < 2 {
			otherEnts = append(otherEnts, truncateRunes(c, 50))
		}
	}
	var allPtr []string
	allPtr = append(allPtr, ptrLines...)
	if len(allPtr) == 0 {
		allPtr = append(allPtr, otherEnts...)
	}
	pointers := "无"
	if len(allPtr) > 0 {
		pointers = strings.Join(allPtr, "；")
	}

	out := strings.Join([]string{
		"目标：" + goal,
		"结论：" + decisions,
		"待办：" + pending,
		"关键指针：" + pointers,
	}, "\n")
	if store.EstimateTokens(out) <= maxTokens {
		return out
	}
	return truncateToTokens(out, maxTokens)
}

func ensureBullet(line string) string {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
		return trimmed
	}
	return "- " + trimmed
}

func containsDecisionKeyword(s string) bool {
	lower := strings.ToLower(s)
	for _, kw := range []string{
		"确定", "决定", "拍板", "约定", "必须", "禁止", "不要", "端口", "预算", "采用", "使用", "改为", "方案", "截止",
		"decided", "confirm", "must", "budget", "port", "deadline", "constraint", "use ",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// TruncateToTokens exports token-bounded truncation for cross-package worker reuse.
func TruncateToTokens(text string, maxTokens int) string {
	return truncateToTokens(text, maxTokens)
}

// LoadLocationOrDefault exports timezone loading for cross-package worker reuse.
func LoadLocationOrDefault(tz string) (*time.Location, string) {
	return loadLocationOrDefault(tz)
}

// Ensure utf8 is used cleanly if referenced in helpers.
var _ = utf8.RuneCountInString
