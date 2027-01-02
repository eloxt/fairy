package context

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// OpeningXMLTag returns the canonical opening tag "<name>" for an XML-wrapped block,
// or "" if the block does not start with a well-formed opening XML tag.
func OpeningXMLTag(block string) string {
	b := strings.TrimSpace(block)
	if !strings.HasPrefix(b, "<") || strings.HasPrefix(b, "</") {
		return ""
	}
	end := strings.IndexByte(b, '>')
	if end <= 1 {
		return ""
	}
	inner := strings.TrimSpace(b[1:end])
	if inner == "" || strings.HasSuffix(inner, "/") {
		return ""
	}
	// Strip optional attributes so `<tag attr="v">` normalizes to `<tag>`.
	if sp := strings.IndexAny(inner, " \t\r\n"); sp > 0 {
		inner = inner[:sp]
	}
	for _, r := range inner {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return ""
		}
	}
	return "<" + inner + ">"
}

func closingXMLTag(openTag string) string {
	if len(openTag) < 3 || openTag[0] != '<' || openTag[len(openTag)-1] != '>' {
		return ""
	}
	return "</" + openTag[1:]
}

// ExtractTaggedBlocks extracts all occurrences of `<tag>...</tag>` (or `<tag ...>...</tag>`)
// from text in chronological order.
func ExtractTaggedBlocks(text, openTag string) []string {
	closeTag := closingXMLTag(openTag)
	if closeTag == "" || text == "" {
		return nil
	}
	tagName := openTag[1 : len(openTag)-1]
	prefix := "<" + tagName
	var out []string
	pos := 0
	for pos < len(text) {
		idx := strings.Index(text[pos:], prefix)
		if idx < 0 {
			break
		}
		start := pos + idx
		afterName := start + len(prefix)
		if afterName >= len(text) {
			break
		}
		ch := text[afterName]
		if ch != '>' && ch != ' ' && ch != '\t' && ch != '\n' && ch != '\r' {
			pos = afterName
			continue
		}
		endIdx := strings.Index(text[afterName:], closeTag)
		if endIdx < 0 {
			break
		}
		end := afterName + endIdx + len(closeTag)
		out = append(out, strings.TrimSpace(text[start:end]))
		pos = end
	}
	return out
}

// FindLatestTaggedBlock scans earlier rendered user messages from newest to oldest
// and returns the most recent block matching openTag (e.g. "<available_capabilities>").
func FindLatestTaggedBlock(earlierRenderedUserMsgs []string, openTag string) (string, bool) {
	for i := len(earlierRenderedUserMsgs) - 1; i >= 0; i-- {
		blocks := ExtractTaggedBlocks(earlierRenderedUserMsgs[i], openTag)
		if len(blocks) > 0 {
			return blocks[len(blocks)-1], true
		}
	}
	return "", false
}

// NewOnceBlocks implements Alma's `turnprep/contexts.go:newOnceBlocks` semantics:
// keeps a candidate XML block only if its tag has never appeared in the active window
// OR the most recent occurrence in the active window differs byte-for-byte.
func NewOnceBlocks(candidates []string, earlierRenderedUserMsgs []string) (kept []string, keptTags []string) {
	for _, raw := range candidates {
		b := strings.TrimSpace(raw)
		tag := OpeningXMLTag(b)
		if tag == "" {
			continue
		}
		if last, found := FindLatestTaggedBlock(earlierRenderedUserMsgs, tag); found && last == b {
			continue
		}
		kept = append(kept, b)
		keptTags = append(keptTags, tag)
	}
	return kept, keptTags
}

// ClearingAvailableSkillsBlock is emitted once when skills were previously injected into the active
// window and have since all been disabled or deleted, overriding stale skill awareness.
const ClearingAvailableSkillsBlock = "<available_skills>\nNo active skills are enabled for this assistant.\n</available_skills>"

// ResolveAvailableSkillsOnceCandidate returns the <available_skills> candidate block for NewOnceBlocks:
//   - If skillsBlock is non-empty, returns it directly (NewOnceBlocks suppresses unchanged duplicates).
//   - If skillsBlock is empty and earlierRenderedUserMsgs previously injected <available_skills>
//     (other than ClearingAvailableSkillsBlock), emits ClearingAvailableSkillsBlock once.
//   - If skillsBlock is empty and <available_skills> was never injected (or was already cleared), returns "".
func ResolveAvailableSkillsOnceCandidate(skillsBlock string, earlierRenderedUserMsgs []string) string {
	trimmed := strings.TrimSpace(skillsBlock)
	if trimmed != "" {
		return trimmed
	}
	if last, found := FindLatestTaggedBlock(earlierRenderedUserMsgs, "<available_skills>"); found && last != ClearingAvailableSkillsBlock {
		return ClearingAvailableSkillsBlock
	}
	return ""
}

func shortMemID(id string) string {
	trimmed := strings.TrimSpace(id)
	if len(trimmed) > 8 {
		return trimmed[:8]
	}
	return trimmed
}

type normalizedHotMemory struct {
	shortID string
	scope   string
	id      string
	line    string
}

func normalizeHotMemories(globalHot, botHot []store.Memory) []normalizedHotMemory {
	out := make([]normalizedHotMemory, 0, len(globalHot)+len(botHot))
	add := func(scope string, mems []store.Memory) {
		for _, m := range mems {
			content := strings.TrimSpace(m.Content)
			if content == "" {
				continue
			}
			// Collapse embedded newlines so each memory is strictly one deterministic line.
			content = strings.Join(strings.Fields(content), " ")
			sid := shortMemID(m.ID)
			pinPrefix := ""
			if m.IsPinned {
				pinPrefix = "[pinned] "
			}
			line := fmt.Sprintf("[m:%s] (%s) %s%s", sid, scope, pinPrefix, content)
			out = append(out, normalizedHotMemory{
				shortID: sid,
				scope:   scope,
				id:      m.ID,
				line:    line,
			})
		}
	}
	add("global", globalHot)
	add("bot", botHot)

	// Deterministic sort by (scope ASC, id ASC). Note: "bot" < "global" alphabetically,
	// or global before bot? Keep canonical global first, then bot, then id ASC.
	sort.Slice(out, func(i, j int) bool {
		if out[i].scope != out[j].scope {
			if out[i].scope == "global" {
				return true
			}
			if out[j].scope == "global" {
				return false
			}
			return out[i].scope < out[j].scope
		}
		return out[i].id < out[j].id
	})
	return out
}

// RenderHotMemoriesBlock formats the complete hot-memory snapshot in deterministic order.
// Returns "" when there are no active hot memories.
func RenderHotMemoriesBlock(globalHot, botHot []store.Memory) string {
	items := normalizeHotMemories(globalHot, botHot)
	if len(items) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("<hot_memories>\n")
	for _, it := range items {
		sb.WriteString(it.line)
		sb.WriteByte('\n')
	}
	sb.WriteString("</hot_memories>")
	return sb.String()
}

func parseShortMemIDFromLine(line string) string {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "[m:") {
		return ""
	}
	end := strings.IndexByte(trimmed, ']')
	if end <= 3 {
		return ""
	}
	return strings.TrimSpace(trimmed[3:end])
}

// ComputeHotMemoryBlockForTurn determines the immutable memory_block to freeze into U_N:
//   - If the active window has not yet received a `<hot_memories>` snapshot (first turn or first turn
//     after Checkpoint Compaction), returns the full `<hot_memories>` block.
//   - Otherwise reconstructs the exact hot-memory state already delivered to the model from earlier
//     `<hot_memories>` and `<memory_update>` blocks in the active window, and emits ONLY the diff
//     inside `<memory_update>` (or "" if nothing changed -> 0 extra tokens, 0 KV cache churn).
func ComputeHotMemoryBlockForTurn(earlierMemoryBlocks []string, globalHot, botHot []store.Memory) (block string, tag string) {
	currItems := normalizeHotMemories(globalHot, botHot)

	hasInitial := false
	sentState := make(map[string]string) // shortID -> full line
	for _, mb := range earlierMemoryBlocks {
		for _, fullBlk := range ExtractTaggedBlocks(mb, "<hot_memories>") {
			hasInitial = true
			sentState = make(map[string]string)
			for _, line := range strings.Split(fullBlk, "\n") {
				trimmed := strings.TrimSpace(line)
				if sid := parseShortMemIDFromLine(trimmed); sid != "" {
					sentState[sid] = trimmed
				}
			}
		}
		for _, updBlk := range ExtractTaggedBlocks(mb, "<memory_update>") {
			for _, line := range strings.Split(updBlk, "\n") {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "+ ") {
					body := strings.TrimSpace(strings.TrimPrefix(trimmed, "+ "))
					if sid := parseShortMemIDFromLine(body); sid != "" {
						sentState[sid] = body
					}
				} else if strings.HasPrefix(trimmed, "- ") {
					body := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
					if sid := parseShortMemIDFromLine(body); sid != "" {
						delete(sentState, sid)
					}
				}
			}
		}
	}

	if !hasInitial {
		if len(currItems) == 0 {
			return "", ""
		}
		return RenderHotMemoriesBlock(globalHot, botHot), "<hot_memories>"
	}

	currByID := make(map[string]string, len(currItems))
	var diffLines []string
	for _, it := range currItems {
		currByID[it.shortID] = it.line
		if prevLine, ok := sentState[it.shortID]; !ok || prevLine != it.line {
			diffLines = append(diffLines, "+ "+it.line)
		}
	}

	var removedIDs []string
	for sid := range sentState {
		if _, ok := currByID[sid]; !ok {
			removedIDs = append(removedIDs, sid)
		}
	}
	sort.Strings(removedIDs)
	for _, sid := range removedIDs {
		diffLines = append(diffLines, fmt.Sprintf("- [m:%s] (removed/archived)", sid))
	}

	if len(diffLines) == 0 {
		return "", ""
	}
	return "<memory_update>\n" + strings.Join(diffLines, "\n") + "\n</memory_update>", "<memory_update>"
}

const proceduralOverrideNotice = "Note: The following updated preferences marked (override) supersede any earlier rules with the same [p:xxxx] ID above until the next context refresh."

// ComputeProceduralUpdateBlockForTurn computes the mid-Epoch `<procedural_update>` tail delta
// against the Epoch-anchored `topic_segments.procedural_snapshot` (in SystemPrefix) and any prior
// `<procedural_update>` blocks in the active window (D1 Option A + PM override safeguard):
//   - Unchanged rules emit "" (0 extra tokens, 0 KV cache bust).
//   - Newly added mid-Epoch rules emit `+ [p:<key>] (<scope>) <content>`.
//   - Modified rules (already anchored in SystemPrefix or delivered in an earlier turn) emit
//     `+ [p:<key>] (override) (<scope>) <content>` together with an explicit override directive so
//     the model unambiguously applies the updated rule instead of the earlier anchored one.
//   - Mid-Epoch-only removals (rules NOT anchored in SystemPrefix) emit `- [p:<key>] (已移除/归档)`.
//     (Deletions of anchored rules are handled by Assembler via controlled re-anchor `procedural_deleted`.)
func ComputeProceduralUpdateBlockForTurn(
	anchoredSnapshot string,
	earlierMemoryBlocks []string,
	globalProc, botProc []store.Memory,
	maxCountPerScope, maxTokensPerScope int,
) string {
	anchoredMap := memory.ParseProceduralSnapshot(anchoredSnapshot)
	deliveredMap := make(map[string]string, len(anchoredMap))
	for k, v := range anchoredMap {
		deliveredMap[k] = v
	}

	for _, mb := range earlierMemoryBlocks {
		for _, updBlk := range ExtractTaggedBlocks(mb, "<procedural_update>") {
			for _, line := range strings.Split(updBlk, "\n") {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "+ ") {
					if k, canon := memory.ParseProceduralRuleLine(trimmed); k != "" && canon != "" {
						deliveredMap[k] = canon
					}
				} else if strings.HasPrefix(trimmed, "- ") {
					if k, _ := memory.ParseProceduralRuleLine(trimmed); k != "" {
						delete(deliveredMap, k)
					}
				}
			}
		}
	}

	currRules := memory.NormalizeProceduralRules(globalProc, botProc, maxCountPerScope, maxTokensPerScope)
	currByKey := make(map[string]memory.NormalizedProceduralRule, len(currRules))
	for _, r := range currRules {
		currByKey[r.Key] = r
	}

	// P2-6: When >maxCountPerScope procedural rules exist (e.g. +20% soft buffer with pinned rules),
	// superseding an anchored rule creates a new active version with CreatedAt=now that can sort past
	// position 15. Always scan ALL active procedural memories for keys already present in anchoredMap
	// or deliveredMap so evolved anchored rules NEVER miss `[p:xxxx] (override)`.
	type scopedMem struct {
		scope string
		mem   store.Memory
	}
	extraByKey := make(map[string]scopedMem)
	considerExtra := func(scope string, mems []store.Memory) {
		for _, m := range mems {
			k := memory.ProceduralRuleKey(m)
			if k == "" {
				continue
			}
			if _, inTop := currByKey[k]; inTop {
				continue
			}
			_, inAnchored := anchoredMap[k]
			_, inDelivered := deliveredMap[k]
			if !inAnchored && !inDelivered {
				continue
			}
			if prev, exists := extraByKey[k]; exists {
				if m.CreatedAt.Before(prev.mem.CreatedAt) {
					continue
				}
				if m.CreatedAt.Equal(prev.mem.CreatedAt) && m.ID < prev.mem.ID {
					continue
				}
			}
			extraByKey[k] = scopedMem{scope: scope, mem: m}
		}
	}
	considerExtra("global", globalProc)
	considerExtra("bot", botProc)
	if len(extraByKey) > 0 {
		extraKeys := make([]string, 0, len(extraByKey))
		for k := range extraByKey {
			extraKeys = append(extraKeys, k)
		}
		sort.Strings(extraKeys)
		for _, k := range extraKeys {
			sm := extraByKey[k]
			if rule, ok := memory.BuildNormalizedProceduralRule(sm.scope, sm.mem); ok {
				currRules = append(currRules, rule)
				currByKey[rule.Key] = rule
			}
		}
	}

	var (
		diffLines   []string
		hasOverride bool
	)
	for _, r := range currRules {
		prevLine, wasDelivered := deliveredMap[r.Key]
		if wasDelivered && prevLine == r.Line {
			continue
		}
		_, wasAnchored := anchoredMap[r.Key]
		if wasAnchored || wasDelivered {
			hasOverride = true
			diffLines = append(diffLines, fmt.Sprintf("+ [p:%s] (override) (%s) %s", r.Key, r.Scope, r.Content))
		} else {
			diffLines = append(diffLines, "+ "+r.Line)
		}
	}

	var removedMidEpoch []string
	for k := range deliveredMap {
		if _, inCurr := currByKey[k]; inCurr {
			continue
		}
		if _, inAnchored := anchoredMap[k]; inAnchored {
			// Anchored rule deletion is handled via controlled re-anchor (procedural_deleted).
			continue
		}
		removedMidEpoch = append(removedMidEpoch, k)
	}
	sort.Strings(removedMidEpoch)
	for _, k := range removedMidEpoch {
		diffLines = append(diffLines, fmt.Sprintf("- [p:%s] (removed/archived)", k))
	}

	if len(diffLines) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("<procedural_update>\n")
	if hasOverride {
		sb.WriteString(proceduralOverrideNotice)
		sb.WriteByte('\n')
	}
	sb.WriteString(strings.Join(diffLines, "\n"))
	sb.WriteString("\n</procedural_update>")
	return sb.String()
}

// WrapXMLBlock wraps trimmed body text inside `<tag>\nbody\n</tag>`, returning "" when body is empty.
func WrapXMLBlock(tagName, body string) string {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" || strings.TrimSpace(tagName) == "" {
		return ""
	}
	return fmt.Sprintf("<%s>\n%s\n</%s>", tagName, trimmed, tagName)
}

// FormatToolsToLoadBlock builds the `<tools_to_load>` once-block hint used during 32K tool freeze.
func FormatToolsToLoadBlock(toolNames []string) string {
	if len(toolNames) == 0 {
		return ""
	}
	clean := make([]string, 0, min(len(toolNames), MaxToolsToLoadHint))
	seen := make(map[string]struct{}, len(toolNames))
	for _, n := range toolNames {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		clean = append(clean, n)
		if len(clean) >= MaxToolsToLoadHint {
			break
		}
	}
	if len(clean) == 0 {
		return ""
	}
	sort.Strings(clean)
	body := "Long conversation cache freeze is active, so the following tools were not auto-injected. Call tool_search to load any of them if needed this turn:\n" + strings.Join(clean, ", ")
	return WrapXMLBlock("tools_to_load", body)
}

func shortApprovalID(id string) string {
	trimmed := strings.TrimSpace(id)
	if len(trimmed) > 8 {
		return trimmed[:8]
	}
	return trimmed
}

// ExtractSentApprovalKeys scans earlier `<approval_updates>` blocks in the active window
// and returns a set of `"<shortID>:<status>"` keys already delivered to the model.
func ExtractSentApprovalKeys(earlierDynamicBlocks []string) map[string]bool {
	sent := make(map[string]bool)
	for _, db := range earlierDynamicBlocks {
		for _, blk := range ExtractTaggedBlocks(db, "<approval_updates>") {
			for _, line := range strings.Split(blk, "\n") {
				trimmed := strings.TrimSpace(line)
				const prefix = "- [approval:"
				if !strings.HasPrefix(trimmed, prefix) {
					continue
				}
				rest := trimmed[len(prefix):]
				closeIdx := strings.IndexByte(rest, ']')
				if closeIdx <= 0 {
					continue
				}
				sid := strings.TrimSpace(rest[:closeIdx])
				arrowIdx := strings.Index(rest[closeIdx+1:], "->")
				if arrowIdx < 0 {
					continue
				}
				afterArrow := strings.TrimSpace(rest[closeIdx+1+arrowIdx+2:])
				status := afterArrow
				if colon := strings.IndexByte(afterArrow, ':'); colon >= 0 {
					status = strings.TrimSpace(afterArrow[:colon])
				}
				if sid != "" && status != "" {
					sent[sid+":"+status] = true
				}
			}
		}
	}
	return sent
}

// FormatApprovalUpdatesBlock formats terminal tool approvals not yet reported in the active window
// into an immutable `<approval_updates>` block for the current user turn U_N.
func FormatApprovalUpdatesBlock(approvals []store.ToolApproval, alreadySent map[string]bool) string {
	if len(approvals) == 0 {
		return ""
	}
	filtered := make([]store.ToolApproval, 0, len(approvals))
	for _, a := range approvals {
		switch a.Status {
		case protocol.ToolApprovalSucceeded, protocol.ToolApprovalFailed, protocol.ToolApprovalCanceled, protocol.ToolApprovalExpired, protocol.ToolApprovalStopped:
		default:
			continue
		}
		key := shortApprovalID(a.ID) + ":" + string(a.Status)
		if alreadySent[key] {
			continue
		}
		filtered = append(filtered, a)
	}
	if len(filtered) == 0 {
		return ""
	}
	sort.Slice(filtered, func(i, j int) bool {
		if !filtered[i].CreatedAt.Equal(filtered[j].CreatedAt) {
			return filtered[i].CreatedAt.Before(filtered[j].CreatedAt)
		}
		return filtered[i].ID < filtered[j].ID
	})

	lines := make([]string, 0, len(filtered))
	for _, a := range filtered {
		sid := shortApprovalID(a.ID)
		detail := strings.TrimSpace(a.ResultSummary)
		if detail == "" {
			detail = strings.TrimSpace(a.ErrorMessage)
		}
		switch a.Status {
		case protocol.ToolApprovalSucceeded:
			if detail != "" {
				lines = append(lines, fmt.Sprintf("- [approval:%s] %s -> succeeded: %s", sid, a.HumanTitle, detail))
			} else {
				lines = append(lines, fmt.Sprintf("- [approval:%s] %s -> succeeded", sid, a.HumanTitle))
			}
		case protocol.ToolApprovalFailed:
			if detail != "" {
				lines = append(lines, fmt.Sprintf("- [approval:%s] %s -> failed: %s", sid, a.HumanTitle, detail))
			} else {
				lines = append(lines, fmt.Sprintf("- [approval:%s] %s -> failed", sid, a.HumanTitle))
			}
		case protocol.ToolApprovalCanceled:
			lines = append(lines, fmt.Sprintf("- [approval:%s] %s -> canceled: canceled by user", sid, a.HumanTitle))
		case protocol.ToolApprovalStopped:
			lines = append(lines, fmt.Sprintf("- [approval:%s] %s -> stopped: stopped by user", sid, a.HumanTitle))
		case protocol.ToolApprovalExpired:
			lines = append(lines, fmt.Sprintf("- [approval:%s] %s -> expired: expired without execution", sid, a.HumanTitle))
		}
	}
	return WrapXMLBlock("approval_updates", strings.Join(lines, "\n"))
}

// FormatTimeAnchorBlock emits a frozen `<time_anchor>` block for the current user message U_N
// ONLY when U_N contains explicit frozen time clues OR crosses a local calendar day relative
// to the previous active message (replacing retro-mutation of historical messages).
func FormatTimeAnchorBlock(msg store.Message, now time.Time, activeTZ string, prevMsg *store.Message) string {
	loc, tzName := loadLocationOrDefault(activeTZ)
	msgTime := msg.CreatedAt
	if msgTime.IsZero() {
		msgTime = now
	}
	localMsgTime := msgTime.In(loc)
	msgDate := localMsgTime.Format("2006-01-02")

	crossedDay := false
	if prevMsg != nil && !prevMsg.CreatedAt.IsZero() {
		prevDate := prevMsg.CreatedAt.In(loc).Format("2006-01-02")
		if prevDate != msgDate {
			crossedDay = true
		}
	}

	if len(msg.TimeClues) == 0 && !crossedDay {
		return ""
	}

	var lines []string
	lines = append(lines, fmt.Sprintf("Sent date: %s (%s, %s)", msgDate, localMsgTime.Weekday().String(), tzName))
	if len(msg.TimeClues) > 0 {
		lines = append(lines, "Resolved time references: "+formatClueMappings(msg.TimeClues))
	}
	return WrapXMLBlock("time_anchor", strings.Join(lines, "\n"))
}
