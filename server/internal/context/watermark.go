package context

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
)

const (
	// Watermark batch micro-folding constants:
	// Fold old tool outputs in batches when approaching 70% soft threshold AND reclaimable tokens >= 2,000,
	// preserving at least the latest 3 tool outputs and a dynamic protection window min(40000, hardBudgetTokens/4),
	// skipping short outputs < 600 chars and image outputs.
	WatermarkSoftThresholdRatio = 0.70
	MinReclaimableToolTokens    = 2000
	KeepRecentToolOutputs       = 3
	MinFoldableToolOutputRunes  = 600
	MaxToolOutputProtectTokens  = 40000

	FoldedToolOutputPrefix       = "[Folded earlier tool output:"
	LegacyFoldedToolOutputPrefix = "[旧工具输出已折叠："
)

// IsFoldedToolOutput reports whether content is already a folded tool output placeholder,
// recognizing both the current English prefix and legacy persisted Chinese placeholders
// so historical records are never double-folded.
func IsFoldedToolOutput(content string) bool {
	trimmed := strings.TrimSpace(content)
	return strings.HasPrefix(trimmed, FoldedToolOutputPrefix) ||
		strings.HasPrefix(trimmed, LegacyFoldedToolOutputPrefix)
}

var reOverflowRefID = regexp.MustCompile(`ref_id=(ovf_[a-fA-F0-9]+)`)

// WatermarkFoldOptions configures spill-before-fold archival, multi-mark replay, and emergency force folding.
type WatermarkFoldOptions struct {
	// SpillOverflow persists a foldable output lacking an existing ovf_ ref_id into OverflowStore
	// before replacing it with a compact placeholder, guaranteeing zero data loss.
	SpillOverflow func(toolName, content string) string
	// ClearMarks provides persisted PM-719 multi-mark cutoffs (anchored by tool_call_id)
	// for deterministic cross-turn replay even if earlier marks were compacted out.
	ClearMarks []store.ToolClearMark
	// Force bypasses the 70% soft threshold and MinReclaimableToolTokens (used for emergency token-limit recovery).
	Force bool
	// KeepRecentOverride overrides KeepRecentToolOutputs when > 0 (e.g., 1 during emergency token-limit recovery).
	KeepRecentOverride int
}

type WatermarkFoldResult struct {
	Messages       []llm.ChatMessage
	FoldedCount    int
	ReclaimedToks  int
	NewWatermarkID int64
	NewClearMark   *store.ToolClearMark
}

// ResolveActiveToolClearCutoff scans persisted marks from newest to oldest and returns the index
// of the first RoleTool message in msgs whose CallID matches a mark (Alma PM-719 compaction/toolclear.go).
// Returns -1 when no mark exists in the current active window.
func ResolveActiveToolClearCutoff(marks []store.ToolClearMark, msgs []llm.ChatMessage) int {
	if len(marks) == 0 || len(msgs) == 0 {
		return -1
	}
	callIDIndex := make(map[string]int, len(msgs))
	for i, m := range msgs {
		if m.Role == llm.RoleTool && m.ToolResult != nil && strings.TrimSpace(m.ToolResult.CallID) != "" {
			callIDIndex[strings.TrimSpace(m.ToolResult.CallID)] = i
		}
	}
	for i := len(marks) - 1; i >= 0; i-- {
		cid := strings.TrimSpace(marks[i].ToolCallID)
		if cid == "" {
			continue
		}
		if idx, ok := callIDIndex[cid]; ok {
			return idx
		}
	}
	return -1
}

// FormatFoldedToolOutput builds the deterministic folded placeholder for a tool result so live
// watermark folding and cross-turn message_tool_steps replay produce byte-identical strings.
func FormatFoldedToolOutput(toolName, content, refID string) (string, int, bool) {
	if IsFoldedToolOutput(content) {
		return "", 0, false
	}
	runeCount := utf8.RuneCountInString(content)
	if runeCount < MinFoldableToolOutputRunes {
		return "", 0, false
	}
	refPart := ""
	if strings.TrimSpace(refID) != "" {
		refID = strings.TrimSpace(refID)
		refPart = fmt.Sprintf(" · ref_id=%s (call read_tool_overflow(ref_id=%q) for full output)", refID, refID)
	}
	replacement := fmt.Sprintf("%s %s · original %d chars%s]", FoldedToolOutputPrefix, toolName, runeCount, refPart)
	origToks := store.EstimateTokens(content)
	newToks := store.EstimateTokens(replacement)
	saved := origToks - newToks
	if saved <= 0 {
		return "", 0, false
	}
	return replacement, saved, true
}

// ReplayToolClearMarks deterministically folds all foldable RoleTool messages at or before the
// active multi-mark cutoff so replayed historical tool trajectories match live folded prefixes.
func ReplayToolClearMarks(messages []llm.ChatMessage, marks []store.ToolClearMark, refIDByCallID map[string]string) ([]llm.ChatMessage, int) {
	cutoffIdx := ResolveActiveToolClearCutoff(marks, messages)
	if cutoffIdx < 0 {
		return messages, 0
	}
	out := append([]llm.ChatMessage(nil), messages...)
	folded := 0
	for i := 0; i <= cutoffIdx && i < len(out); i++ {
		m := out[i]
		if m.Role != llm.RoleTool || m.ToolResult == nil || len(m.ToolResult.Images) > 0 {
			continue
		}
		refID := ""
		if match := reOverflowRefID.FindStringSubmatch(m.ToolResult.Content); len(match) == 2 {
			refID = match[1]
		} else if refIDByCallID != nil {
			refID = strings.TrimSpace(refIDByCallID[m.ToolResult.CallID])
		}
		if refID == "" && utf8.RuneCountInString(m.ToolResult.Content) >= MinFoldableToolOutputRunes {
			// OverflowManager.StoreOverflow uses content-addressed ovf_<sha256[:12]>, so computing
			// the deterministic ref_id matches what live SpillOverflow produced when folded.
			refID = store.ComputeOverflowRefID(m.ToolResult.Content)
		}
		if replacement, _, ok := FormatFoldedToolOutput(m.ToolResult.Name, m.ToolResult.Content, refID); ok {
			cp := *m.ToolResult
			cp.Content = replacement
			out[i].ToolResult = &cp
			folded++
		}
	}
	return out, folded
}

// FoldOldToolOutputs applies watermark-based batch micro-folding to llm.ChatMessage slices
// containing historical RoleTool results, protecting Prompt Cache prefix stability.
func FoldOldToolOutputs(
	messages []llm.ChatMessage,
	hardBudgetTokens int,
	currentWatermark int64,
	messageSeqs []int64, // optional parallel seq slice aligned with messages
) WatermarkFoldResult {
	return FoldOldToolOutputsWithOptions(messages, hardBudgetTokens, currentWatermark, messageSeqs, WatermarkFoldOptions{})
}

// FoldOldToolOutputsWithOptions performs:
//  1. Deterministic replay of all foldable tool outputs with seq <= currentWatermark (preserving Prompt Cache prefix);
//  2. Batch micro-folding when above 70% soft threshold with >= MinReclaimableToolTokens reclaimable;
//  3. Spill-to-OverflowStore before folding outputs >= 600 chars lacking a ref_id;
//  4. Media exemption for tool results carrying inline images.
func FoldOldToolOutputsWithOptions(
	messages []llm.ChatMessage,
	hardBudgetTokens int,
	currentWatermark int64,
	messageSeqs []int64,
	opts WatermarkFoldOptions,
) WatermarkFoldResult {
	res := WatermarkFoldResult{
		Messages:       append([]llm.ChatMessage(nil), messages...),
		NewWatermarkID: currentWatermark,
	}
	if len(messages) == 0 {
		return res
	}
	if hardBudgetTokens <= 0 {
		hardBudgetTokens = MaxTotalContextTokens
	}

	keepRecent := KeepRecentToolOutputs
	if opts.KeepRecentOverride > 0 {
		keepRecent = opts.KeepRecentOverride
	}

	buildReplacement := func(tr *llm.ToolResult, allowSpill bool) (string, int, bool) {
		if tr == nil || len(tr.Images) > 0 {
			return "", 0, false
		}
		if IsFoldedToolOutput(tr.Content) {
			return "", 0, false
		}
		runeCount := utf8.RuneCountInString(tr.Content)
		if runeCount < MinFoldableToolOutputRunes {
			return "", 0, false
		}
		refID := ""
		if m := reOverflowRefID.FindStringSubmatch(tr.Content); len(m) == 2 {
			refID = m[1]
		} else if allowSpill && opts.SpillOverflow != nil {
			refID = strings.TrimSpace(opts.SpillOverflow(tr.Name, tr.Content))
			if refID == "" && !opts.Force {
				// Spill failed during non-emergency folding: preserve original output rather than
				// silently dropping content without a recoverable overflow ref_id.
				return "", 0, false
			}
		}
		refPart := ""
		if refID != "" {
			refPart = fmt.Sprintf(" · ref_id=%s (call read_tool_overflow(ref_id=%q) for full output)", refID, refID)
		}
		replacement := fmt.Sprintf("%s %s · original %d chars%s]", FoldedToolOutputPrefix, tr.Name, runeCount, refPart)
		origToks := store.EstimateTokens(tr.Content)
		newToks := store.EstimateTokens(replacement)
		saved := origToks - newToks
		if saved <= 0 {
			return "", 0, false
		}
		return replacement, saved, true
	}

	// Phase 1: Deterministic replay of persisted PM-719 ClearMarks (tool_call_id cutoff).
	// Legacy seq <= currentWatermark replay is ONLY active for pre-V2.7 segments with zero ClearMarks;
	// once ClearMarks exist, legacy watermark replay is disabled so post-compaction replayed tool outputs
	// can never collide with an older segment watermark.
	clearCutoffIdx := ResolveActiveToolClearCutoff(opts.ClearMarks, res.Messages)
	useLegacyWM := len(opts.ClearMarks) == 0 && currentWatermark > 0 && len(messageSeqs) > 0
	if clearCutoffIdx >= 0 || useLegacyWM {
		for i, m := range res.Messages {
			inClearMark := clearCutoffIdx >= 0 && i <= clearCutoffIdx
			inLegacyWM := useLegacyWM && i < len(messageSeqs) && messageSeqs[i] > 0 && messageSeqs[i] <= currentWatermark
			if !inClearMark && !inLegacyWM {
				continue
			}
			if m.Role != llm.RoleTool || m.ToolResult == nil {
				continue
			}
			if replacement, saved, ok := buildReplacement(m.ToolResult, true); ok {
				cp := *m.ToolResult
				cp.Content = replacement
				res.Messages[i].ToolResult = &cp
				res.FoldedCount++
				res.ReclaimedToks += saved
			}
		}
	}

	totalTokens := 0
	var toolIndices []int
	for i, m := range res.Messages {
		totalTokens += estimateChatMessageTokens(m)
		if m.Role == llm.RoleTool && m.ToolResult != nil {
			toolIndices = append(toolIndices, i)
		}
	}

	// Never fold if fewer than keepRecent+1 tool results exist.
	if len(toolIndices) <= keepRecent {
		return res
	}

	// Only trigger new watermark advancement when total tokens >= 70% soft threshold (unless Force).
	softLimit := int(float64(hardBudgetTokens) * WatermarkSoftThresholdRatio)
	if !opts.Force && totalTokens < softLimit {
		return res
	}

	// Dynamic protection window: always protect the latest keepRecent tool results,
	// plus any additional adjacent recent tool results that fit within min(40000, hardBudget/4)
	// (bypassed during emergency Force folding).
	protectBudget := hardBudgetTokens / 4
	if protectBudget > MaxToolOutputProtectTokens {
		protectBudget = MaxToolOutputProtectTokens
	}
	protectedCount := 0
	protectedTokens := 0
	for i := len(toolIndices) - 1; i >= 0; i-- {
		idx := toolIndices[i]
		tok := estimateChatMessageTokens(res.Messages[idx])
		if protectedCount < keepRecent {
			protectedCount++
			protectedTokens += tok
			continue
		}
		if !opts.Force && protectedTokens+tok <= protectBudget {
			protectedCount++
			protectedTokens += tok
			continue
		}
		break
	}
	if protectedCount >= len(toolIndices) {
		return res
	}
	candidates := toolIndices[:len(toolIndices)-protectedCount]

	type foldCandidate struct {
		msgIdx    int
		origToks  int
		savedToks int
	}
	var toFold []foldCandidate
	reclaimable := 0

	// First pass: estimate savings without spilling yet so below-threshold batches don't write orphan overflow rows.
	for _, idx := range candidates {
		tr := res.Messages[idx].ToolResult
		if _, saved, ok := buildReplacement(tr, false); ok {
			reclaimable += saved
			toFold = append(toFold, foldCandidate{
				msgIdx:    idx,
				origToks:  store.EstimateTokens(tr.Content),
				savedToks: saved,
			})
		}
	}

	if (!opts.Force && reclaimable < MinReclaimableToolTokens) || len(toFold) == 0 {
		return res
	}

	// Second pass: commit fold with spill-to-OverflowStore so 600..30K outputs remain recoverable.
	var (
		lastFoldedCallID string
		lastFoldedSeq    int64
	)
	for _, fc := range toFold {
		tr := res.Messages[fc.msgIdx].ToolResult
		replacement, saved, ok := buildReplacement(tr, true)
		if !ok {
			continue
		}
		cp := *tr
		cp.Content = replacement
		res.Messages[fc.msgIdx].ToolResult = &cp
		res.FoldedCount++
		res.ReclaimedToks += saved
		if cid := strings.TrimSpace(tr.CallID); cid != "" {
			lastFoldedCallID = cid
			if fc.msgIdx < len(messageSeqs) && messageSeqs[fc.msgIdx] > 0 {
				lastFoldedSeq = messageSeqs[fc.msgIdx]
			}
		}
		if fc.msgIdx < len(messageSeqs) && messageSeqs[fc.msgIdx] > res.NewWatermarkID {
			res.NewWatermarkID = messageSeqs[fc.msgIdx]
		}
	}
	if lastFoldedCallID != "" {
		res.NewClearMark = &store.ToolClearMark{
			ToolCallID: lastFoldedCallID,
			ToolSeq:    lastFoldedSeq,
			ClearedAt:  time.Now().UTC(),
		}
	}
	return res
}
