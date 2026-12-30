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
	// MaxCheckpointSummaryPointers caps verified [msg:...] / [att:...] pointers in checkpoint summaries.
	MaxCheckpointSummaryPointers = 12
	// MaxCompactSummaryPointers caps verified [msg:...] / [att:...] pointers in adaptive topic briefs (<=300 tokens).
	MaxCompactSummaryPointers = 4

	SectionHeaderRecap     = "## Conversation Recap"
	SectionHeaderGoal      = SectionHeaderRecap
	SectionHeaderDecisions = "## Key Facts, Decisions & Constraints"
	SectionHeaderPending   = "## Open Threads"
	SectionHeaderEntities  = "## Reference Pointers"

	// Legacy V2.14 Chinese section headings kept for lossless rolling inheritance and projection
	// of persisted historical summaries (zero DB migration).
	LegacySectionHeaderGoal      = "## 当前目标"
	LegacySectionHeaderDecisions = "## 已敲定结论与约束"
	LegacySectionHeaderPending   = "## 未完成待办与待决问题"
	LegacySectionHeaderEntities  = "## 关键实体与原文指针"
)

// CheckpointCompactionSystemPrompt instructs both 70% async pre-compaction and 80% sync compaction
// to emit the V2.21 elastic English pointer-aware Markdown summary (<= 1,500 tokens).
const CheckpointCompactionSystemPrompt = `You are Fairy's conversation context compactor.
Merge <previous_summary> (if present) with <dropped_turns> into a concise, strictly factual rolling checkpoint summary (<= 1500 tokens) written in clear, natural English.
Preserve proper nouns, person/place/product names, filenames, file paths, code identifiers, URLs, exact numbers, and specific non-English terms verbatim (do NOT translate proper names or domain terms).

Use these Markdown section headings in order (omit optional sections when not applicable):
## Conversation Recap
- Natural, coherent English narrative recapping how the conversation progressed, its tone/topic, and current state.

## Key Facts, Decisions & Constraints
- [MANDATORY INHERITANCE on rolling compaction] Confirmed facts, user preferences/requirements, technical choices, ports, budgets, deadlines, and non-negotiable constraints.
- If <previous_summary> exists, you MUST preserve all prior confirmed items from its "## Key Facts, Decisions & Constraints" (or legacy "## 已敲定结论与约束") section unless explicitly overturned or revised in <dropped_turns> (briefly note revisions). Never silently drop prior hard constraints.
- Omit this section if the conversation was pure casual chat with no durable facts or constraints.

## Open Threads
- Strictly on-demand: include ONLY genuine unfinished steps, ALL unfinished items from <active_todos>, or unresolved questions awaiting user input. Never claim truncated or unverified work is completed.
- Omit this entire section for casual chat or concluded topics—NEVER fabricate todos or write "None".

## Reference Pointers
- On-demand key identifiers (paths, URLs, versions, ovf_* ref_ids, exact numbers from <identifiers> and turns) and 8 to 12 high-value verified verbatim pointers (max 12) copied from the [msg:<id> | YYYY-MM-DD HH:MM] and [att:<id> | filename] annotations in <dropped_turns> or <previous_summary>:
  - [msg:<message_id> | YYYY-MM-DD HH:MM] concise factual note
  - [att:<attachment_id> | filename] concise factual note

STRICT RULES:
1. NEVER fabricate, shorten, modify, or guess any message_id or attachment_id. Only copy exact IDs present in the input.
2. Output plain Markdown text ONLY. Do NOT wrap in code fences and do NOT emit <analysis>, <thinking>, or <reasoning> blocks.`

// AdaptiveTopicBriefSystemPrompt is the single authoritative prompt for V2.21 prev_topic_summary
// (shared by topic_preheat and handleTopicCompact, <= 300 tokens).
const AdaptiveTopicBriefSystemPrompt = `You are Fairy's lightweight background conversation summarizer.
Summarize the conversation segment into a concise, natural English handover brief (<= 300 tokens).
Preserve proper nouns, person/place/product names, filenames, file paths, code identifiers, URLs, exact numbers, and specific non-English terms verbatim.

Output format:
- Start with 1 to 3 sentences of plain, unlabeled English narrative prose capturing what the conversation was actually about (its tone, topic, progress, or outcome). For casual chat, emotional venting, or concluded quick Q&A, simply recap naturally—NEVER invent a "Goal" or "Conclusion".
- ONLY if there are genuine unfinished tasks, unresolved questions awaiting user input, unfulfilled commitments, or unfinished items in <active_todos>, add a new line starting with:
  Open: <concise unfinished items>
  If the topic is casual chat or concluded, OMIT the "Open:" line completely—NEVER write "Open: None" or "Open: N/A".
- ONLY if there are high-value key identifiers from <identifiers> or worthwhile verbatim reference pointers from the transcript (at most 4), add a new line starting with:
  Refs: [msg:<id> | YYYY-MM-DD HH:MM], [att:<id> | filename]
  If it was casual chat with no high-value reference anchors, OMIT the "Refs:" line completely.

STRICT RULES:
1. NEVER fabricate, shorten, modify, or guess any message_id or attachment_id. Only copy exact IDs present in the input.
2. NEVER use rigid ticket labels like "Goal:", "Conclusion:", "Todos:", or "Key pointers:" (in any language).
3. Output ONLY plain text (no markdown fences, no <analysis>/<thinking> blocks, no preamble).`

// CompactFourLineSystemPrompt aliases AdaptiveTopicBriefSystemPrompt for backward compatibility.
const CompactFourLineSystemPrompt = AdaptiveTopicBriefSystemPrompt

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
		// Clean dangling separators on "Refs:" lines after stripping hallucinated pointers,
		// and drop the entire line if no valid references remain.
		if len(body) >= 5 && strings.EqualFold(body[:5], "Refs:") {
			cleanedRefs := cleanRefsLineBody(body[5:])
			if cleanedRefs == "" {
				continue
			}
			body = cleanedRefs
		}
		body = strings.ReplaceAll(body, "- ,", "-")
		body = strings.ReplaceAll(body, "- ;", "-")
		body = strings.ReplaceAll(body, "- ；", "-")
		cleanedLines = append(cleanedLines, prefix+body)
	}
	return strings.TrimSpace(strings.Join(cleanedLines, "\n")), stats
}

func cleanRefsLineBody(rest string) string {
	var parts []string
	var cur strings.Builder
	depth := 0
	for _, r := range rest {
		switch r {
		case '[':
			depth++
			cur.WriteRune(r)
		case ']':
			if depth > 0 {
				depth--
			}
			cur.WriteRune(r)
		case ',', ';', '，', '；':
			if depth == 0 {
				if p := strings.TrimSpace(cur.String()); p != "" {
					parts = append(parts, p)
				}
				cur.Reset()
				continue
			}
			cur.WriteRune(r)
		default:
			cur.WriteRune(r)
		}
	}
	if p := strings.TrimSpace(cur.String()); p != "" {
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return ""
	}
	return "Refs: " + strings.Join(parts, ", ")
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

func sectionHeadingMatches(candidate, target string) bool {
	if candidate == target {
		return true
	}
	groups := [][]string{
		{SectionHeaderRecap, LegacySectionHeaderGoal, "## 核心目标与当前进展"},
		{SectionHeaderDecisions, LegacySectionHeaderDecisions},
		{SectionHeaderPending, LegacySectionHeaderPending, "## 待办与下一步"},
		{SectionHeaderEntities, LegacySectionHeaderEntities},
	}
	for _, g := range groups {
		hasTarget := false
		hasCandidate := false
		for _, h := range g {
			if h == target {
				hasTarget = true
			}
			if h == candidate {
				hasCandidate = true
			}
		}
		if hasTarget && hasCandidate {
			return true
		}
	}
	return false
}

func hasStructuredCheckpointHeaders(summary string) bool {
	for _, h := range []string{
		SectionHeaderRecap,
		SectionHeaderDecisions,
		SectionHeaderPending,
		SectionHeaderEntities,
		LegacySectionHeaderGoal,
		LegacySectionHeaderDecisions,
		LegacySectionHeaderPending,
		LegacySectionHeaderEntities,
		"## 核心目标与当前进展",
		"## 待办与下一步",
	} {
		if strings.Contains(summary, h) {
			return true
		}
	}
	return false
}

func isEmptyPlaceholderLine(line string) bool {
	c := strings.ToLower(strings.TrimSpace(strings.TrimLeft(line, "-*• ")))
	c = strings.TrimRight(c, ".。!！;；")
	switch c {
	case "", "none", "n/a", "nil", "no open threads", "no unfinished items", "no pending items",
		"无", "暂无", "暂无未完成待办", "暂无待办", "暂无新增已敲定结论", "暂无额外实体指针":
		return true
	default:
		return false
	}
}

// ExtractSectionLines extracts non-empty content lines under a specific "## ..." heading from a
// structured checkpoint summary, transparently matching both V2.21 English headings and legacy
// V2.14 Chinese headings for zero-migration backward compatibility.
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
			if sectionHeadingMatches(trimmed, heading) {
				inSection = true
				continue
			}
			if inSection {
				inSection = false
			}
			continue
		}
		if inSection && trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// BuildDeterministicCheckpointSummaryWithMeta produces an elastic English pointer-aware checkpoint
// summary purely in Go (0 LLM) with structural parity to the LLM path, mandatory inheritance of
// prior confirmed decisions/constraints (from both English and legacy Chinese summaries),
// on-demand Open Threads, opaque identifiers, and up to 12 real [msg:...] / [att:...] pointers
// bounded within maxTokens.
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

	// 1. Conversation Recap: inherit from prevSummary or derive from earliest dropped user turn.
	recapLines := ExtractSectionLines(prevSummary, SectionHeaderRecap)
	if len(recapLines) == 0 {
		for _, trn := range dropped {
			for _, m := range trn.Messages {
				if m.Role == protocol.MessageRoleUser {
					if txt := strings.TrimSpace(StripAllSummaryPointers(memory.ExtractPureUserText(m.Content))); txt != "" {
						recapLines = append(recapLines, "- "+truncateRunes(strings.Join(strings.Fields(txt), " "), 180))
						break
					}
				}
			}
			if len(recapLines) > 0 {
				break
			}
		}
	}
	if len(recapLines) == 0 {
		recapLines = []string{"- Continuing the earlier conversation context."}
	}

	// 2. Key Facts, Decisions & Constraints (MANDATORY INHERITANCE across rolling compactions).
	decisionLines := ExtractSectionLines(prevSummary, SectionHeaderDecisions)
	if len(decisionLines) == 0 && strings.TrimSpace(prevSummary) != "" && !hasStructuredCheckpointHeaders(prevSummary) {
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

	// 3. Open Threads (STRICTLY ON-DEMAND: omit section when no genuine unfinished items exist).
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
		for _, prevLine := range ExtractSectionLines(prevSummary, SectionHeaderPending) {
			if !isEmptyPlaceholderLine(prevLine) {
				pendingLines = append(pendingLines, prevLine)
			}
		}
	}

	// 4. Reference Pointers (verified [msg:...] / [att:...] pointers up to 12 + key identifiers).
	var entityLines []string
	var corpus strings.Builder
	corpus.WriteString(prevSummary)
	corpus.WriteByte('\n')

	type ptrCandidate struct {
		line string
	}
	var attPtrs []ptrCandidate
	var msgPtrs []ptrCandidate
	seenPtr := make(map[string]struct{})

	// Inherit up to 4 existing pointers from prevSummary's reference section first.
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
		entityLines = append(entityLines, "- Key identifiers: "+strings.Join(ids, ", "))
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

	var sections []string
	sections = append(sections, SectionHeaderRecap+"\n"+strings.Join(recapLines, "\n"))
	if len(decisionLines) > 0 {
		sections = append(sections, SectionHeaderDecisions+"\n"+strings.Join(decisionLines, "\n"))
	}
	if len(pendingLines) > 0 {
		sections = append(sections, SectionHeaderPending+"\n"+strings.Join(pendingLines, "\n"))
	}
	if len(entityLines) > 0 {
		sections = append(sections, SectionHeaderEntities+"\n"+strings.Join(entityLines, "\n"))
	}

	sanitized, _ := ValidateAndSanitizeSummaryPointers(
		strings.TrimSpace(strings.Join(sections, "\n\n")),
		allowedMsgIDs,
		allowedAttIDs,
		MaxCheckpointSummaryPointers,
	)
	return truncateToTokens(sanitized, maxTokens)
}

// BuildDeterministicFourLineSummary produces the adaptive natural English handover brief (<= 300 tokens,
// optional Open: only when unfinished todos exist, optional Refs: with up to 4 verified pointers)
// shared by topic_preheat, carryover_summary, and topic_compact 0ms fallbacks.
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
		userPart      string
		assistantPart string
		corpus        strings.Builder
		attPtrs       []string
		msgPtrs       []string
		seenPtr       = make(map[string]struct{})
		allowedMsgIDs = make(map[string]struct{})
		allowedAttIDs = make(map[string]struct{})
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
				userPart = truncateRunes(single, 110)
			}
			if m.Role == protocol.MessageRoleAssistant {
				assistantPart = truncateRunes(single, 110)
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

	if userPart == "" && assistantPart == "" && len(latestTodos) == 0 && len(identifiers) == 0 && len(attPtrs) == 0 {
		return ""
	}

	buildProse := func(u, a string) string {
		switch {
		case u != "" && a != "":
			return fmt.Sprintf("Recent exchange covered: %s; assistant replied: %s.", u, a)
		case u != "":
			return fmt.Sprintf("Recent exchange covered: %s.", u)
		case a != "":
			return fmt.Sprintf("Recent exchange covered: %s.", a)
		default:
			return "Continued the previous conversation."
		}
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

	compose := func(u, a, todoStr, refStr string) string {
		lines := []string{buildProse(u, a)}
		if todoStr != "" {
			lines = append(lines, "Open: "+todoStr)
		}
		if refStr != "" {
			lines = append(lines, "Refs: "+refStr)
		}
		return strings.Join(lines, "\n")
	}

	todoStr := strings.Join(unfinished, "; ")
	refStr := strings.Join(ptrParts, "; ")

	res, _ := ValidateAndSanitizeSummaryPointers(compose(userPart, assistantPart, todoStr, refStr), allowedMsgIDs, allowedAttIDs, MaxCompactSummaryPointers)
	if store.EstimateTokens(res) <= maxTokens {
		return res
	}
	// Shrink body segments proportionally while keeping Open: todos and Refs: pointers intact.
	res, _ = ValidateAndSanitizeSummaryPointers(
		compose(truncateRunes(userPart, 52), truncateRunes(assistantPart, 52), truncateRunes(todoStr, 64), truncateRunes(refStr, 120)),
		allowedMsgIDs,
		allowedAttIDs,
		MaxCompactSummaryPointers,
	)
	return truncateToTokens(res, maxTokens)
}

// CompressCheckpointToCompactFourLines projects a structured checkpoint summary (supporting both
// V2.21 English headings and legacy V2.14 Chinese headings) into an adaptive natural English
// handover brief (<= maxTokens, <= 4 pointers, Open: strictly on-demand), while passing legacy
// unstructured summaries through cleanly.
func CompressCheckpointToCompactFourLines(checkpointSummary string, maxTokens int) string {
	trimmed := strings.TrimSpace(checkpointSummary)
	if trimmed == "" {
		return ""
	}
	if maxTokens <= 0 {
		maxTokens = PrevSummaryMaxTokens
	}
	// If already an adaptive brief or legacy free-text without structured ## headings, truncate cleanly.
	if !hasStructuredCheckpointHeaders(trimmed) {
		return truncateToTokens(trimmed, maxTokens)
	}

	joinClean := func(lines []string, maxRunes int, skipPlaceholders bool) string {
		var parts []string
		for _, l := range lines {
			if skipPlaceholders && isEmptyPlaceholderLine(l) {
				continue
			}
			c := strings.TrimSpace(strings.TrimLeft(l, "-*• "))
			if c != "" {
				parts = append(parts, c)
			}
		}
		if len(parts) == 0 {
			return ""
		}
		return truncateRunes(strings.Join(parts, "; "), maxRunes)
	}

	recap := joinClean(ExtractSectionLines(trimmed, SectionHeaderRecap), 90, true)
	decisions := joinClean(ExtractSectionLines(trimmed, SectionHeaderDecisions), 110, true)
	pending := joinClean(ExtractSectionLines(trimmed, SectionHeaderPending), 90, true)

	var proseParts []string
	if recap != "" {
		proseParts = append(proseParts, recap)
	}
	if decisions != "" {
		proseParts = append(proseParts, decisions)
	}
	prose := "Continued the previous conversation."
	if len(proseParts) > 0 {
		prose = strings.Join(proseParts, " ")
	}

	// Extract up to MaxCompactSummaryPointers (4) verified pointer lines from reference section.
	var ptrLines []string
	var otherEnts []string
	for _, l := range ExtractSectionLines(trimmed, SectionHeaderEntities) {
		if isEmptyPlaceholderLine(l) {
			continue
		}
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

	lines := []string{prose}
	if pending != "" {
		lines = append(lines, "Open: "+pending)
	}
	if len(allPtr) > 0 {
		lines = append(lines, "Refs: "+strings.Join(allPtr, "; "))
	}

	out := strings.Join(lines, "\n")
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
