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
	// Watermark batch micro-folding constants (docs/arch/v2.4-tools.md §2.4.2):
	// Only fold old tool outputs when approaching 70% soft threshold AND reclaimable tokens >= 8,000,
	// preserving the latest 3 tool outputs and skipping short outputs < 600 chars.
	WatermarkSoftThresholdRatio = 0.70
	MinReclaimableToolTokens    = 8000
	KeepRecentToolOutputs       = 3
	MinFoldableToolOutputRunes  = 600
)

var reOverflowRefID = regexp.MustCompile(`ref_id=(ovf_[a-fA-F0-9]+)`)

type WatermarkFoldResult struct {
	Messages       []llm.ChatMessage
	FoldedCount    int
	ReclaimedToks  int
	NewWatermarkID int64
}

// FoldOldToolOutputs applies watermark-based batch micro-folding to llm.ChatMessage slices
// containing historical RoleTool results, protecting Prompt Cache prefix stability by firing
// in batches (>= 8,000 reclaimable tokens) rather than every turn.
func FoldOldToolOutputs(
	messages []llm.ChatMessage,
	hardBudgetTokens int,
	currentWatermark int64,
	messageSeqs []int64, // optional parallel seq slice aligned with messages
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

	totalTokens := 0
	var toolIndices []int
	for i, m := range messages {
		totalTokens += estimateChatMessageTokens(m)
		if m.Role == llm.RoleTool && m.ToolResult != nil {
			toolIndices = append(toolIndices, i)
		}
	}

	// Never fold if fewer than KeepRecentToolOutputs+1 tool results exist.
	if len(toolIndices) <= KeepRecentToolOutputs {
		return res
	}

	// Only trigger when total tokens >= 70% soft threshold.
	softLimit := int(float64(hardBudgetTokens) * WatermarkSoftThresholdRatio)
	if totalTokens < softLimit {
		return res
	}

	candidates := toolIndices[:len(toolIndices)-KeepRecentToolOutputs]
	type foldCandidate struct {
		msgIdx      int
		replacement string
		savedToks   int
	}
	var toFold []foldCandidate
	reclaimable := 0

	for _, idx := range candidates {
		tr := messages[idx].ToolResult
		if tr == nil {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(tr.Content), "[旧工具输出已折叠：") {
			continue
		}
		runeCount := utf8.RuneCountInString(tr.Content)
		if runeCount < MinFoldableToolOutputRunes {
			continue
		}
		refPart := ""
		if m := reOverflowRefID.FindStringSubmatch(tr.Content); len(m) == 2 {
			refPart = fmt.Sprintf(" · ref_id=%s", m[1])
		}
		replacement := fmt.Sprintf("[旧工具输出已折叠：%s · 原长 %d 字符%s]", tr.Name, runeCount, refPart)
		origToks := store.EstimateTokens(tr.Content)
		newToks := store.EstimateTokens(replacement)
		saved := origToks - newToks
		if saved <= 0 {
			continue
		}
		reclaimable += saved
		toFold = append(toFold, foldCandidate{
			msgIdx:      idx,
			replacement: replacement,
			savedToks:   saved,
		})
	}

	if reclaimable < MinReclaimableToolTokens || len(toFold) == 0 {
		return res
	}

	for _, fc := range toFold {
		cp := *res.Messages[fc.msgIdx].ToolResult
		cp.Content = fc.replacement
		res.Messages[fc.msgIdx].ToolResult = &cp
		res.FoldedCount++
		res.ReclaimedToks += fc.savedToks
		if fc.msgIdx < len(messageSeqs) && messageSeqs[fc.msgIdx] > res.NewWatermarkID {
			res.NewWatermarkID = messageSeqs[fc.msgIdx]
		}
	}
	return res
}
