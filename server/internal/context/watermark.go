package context

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
)

const (
	// Watermark batch micro-folding constants:
	// Fold old tool outputs in batches when approaching 70% soft threshold AND reclaimable tokens >= 2,000
	// (scaled to Fairy's 24K context budget), preserving at least the latest 3 tool outputs and a dynamic
	// protection window min(40000, hardBudgetTokens/4), skipping short outputs < 600 chars and image outputs.
	WatermarkSoftThresholdRatio = 0.70
	MinReclaimableToolTokens    = 2000
	KeepRecentToolOutputs       = 3
	MinFoldableToolOutputRunes  = 600
	MaxToolOutputProtectTokens  = 40000
)

var reOverflowRefID = regexp.MustCompile(`ref_id=(ovf_[a-fA-F0-9]+)`)

// WatermarkFoldOptions configures spill-before-fold archival and emergency force folding.
type WatermarkFoldOptions struct {
	// SpillOverflow persists a foldable output lacking an existing ovf_ ref_id into OverflowStore
	// before replacing it with a compact placeholder, guaranteeing zero data loss.
	SpillOverflow func(toolName, content string) string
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
		if strings.HasPrefix(strings.TrimSpace(tr.Content), "[旧工具输出已折叠：") {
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
			refPart = fmt.Sprintf(" · ref_id=%s，如需查看完整原文请调用 read_tool_overflow(ref_id=%q)", refID, refID)
		}
		replacement := fmt.Sprintf("[旧工具输出已折叠：%s · 原长 %d 字符%s]", tr.Name, runeCount, refPart)
		origToks := store.EstimateTokens(tr.Content)
		newToks := store.EstimateTokens(replacement)
		saved := origToks - newToks
		if saved <= 0 {
			return "", 0, false
		}
		return replacement, saved, true
	}

	// Phase 1: Deterministic replay of persisted watermark (seq <= currentWatermark),
	// ensuring resumed/subsequent turns keep byte-identical folded prefixes even below soft threshold.
	if currentWatermark > 0 && len(messageSeqs) > 0 {
		for i, m := range res.Messages {
			if i >= len(messageSeqs) || messageSeqs[i] <= 0 || messageSeqs[i] > currentWatermark {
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
		if fc.msgIdx < len(messageSeqs) && messageSeqs[fc.msgIdx] > res.NewWatermarkID {
			res.NewWatermarkID = messageSeqs[fc.msgIdx]
		}
	}
	return res
}
