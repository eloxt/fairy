package context

import (
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/llm"
)

func TestFoldOldToolOutputs_WatermarkBatchBehavior(t *testing.T) {
	// Build 6 tool outputs:
	// - 0: large (10,000 chars ~ 3,333 tokens) with ref_id -> foldable
	// - 1: short (200 chars < 600) -> MUST be skipped
	// - 2: huge (20,000 chars ~ 6,666 tokens) -> foldable (together with 0 >= 8,000 tokens!)
	// - 3, 4, 5: latest 3 tool outputs -> MUST be protected!
	msgs := []llm.ChatMessage{
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c0", Name: "web_fetch", Content: strings.Repeat("A", 10000) + " ref_id=ovf_112233445566"}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c1", Name: "memory_search", Content: strings.Repeat("S", 200)}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c2", Name: "web_search", Content: strings.Repeat("B", 26000)}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c3", Name: "web_fetch", Content: strings.Repeat("C", 4000)}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c4", Name: "web_fetch", Content: strings.Repeat("D", 4000)}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c5", Name: "web_fetch", Content: strings.Repeat("E", 4000)}},
	}
	seqs := []int64{10, 11, 12, 13, 14, 15}

	// Below 70% soft threshold -> should NOT fold!
	resNoFold := FoldOldToolOutputs(msgs, 50000, 0, seqs)
	if resNoFold.FoldedCount != 0 {
		t.Fatalf("expected 0 folded below 70%% soft threshold, got %d", resNoFold.FoldedCount)
	}

	// Above 70% soft threshold with >= 8,000 reclaimable tokens -> folds c0 and c2 ONLY!
	res := FoldOldToolOutputs(msgs, 16000, 0, seqs)
	if res.FoldedCount != 2 || res.ReclaimedToks < MinReclaimableToolTokens || res.NewWatermarkID != 12 {
		t.Fatalf("unexpected fold result: folded=%d reclaimed=%d watermark=%d", res.FoldedCount, res.ReclaimedToks, res.NewWatermarkID)
	}
	if !strings.Contains(res.Messages[0].ToolResult.Content, "[Folded earlier tool output: web_fetch") ||
		!strings.Contains(res.Messages[0].ToolResult.Content, "ref_id=ovf_112233445566") {
		t.Fatalf("expected c0 folded with ref_id preserved, got %q", res.Messages[0].ToolResult.Content)
	}
	if len(res.Messages[1].ToolResult.Content) != 200 {
		t.Fatalf("expected short output c1 (<600 chars) untouched")
	}
	if !strings.HasPrefix(res.Messages[2].ToolResult.Content, "[Folded earlier tool output: web_search") {
		t.Fatalf("expected c2 folded, got %q", res.Messages[2].ToolResult.Content)
	}
	for _, keepIdx := range []int{3, 4, 5} {
		if strings.HasPrefix(res.Messages[keepIdx].ToolResult.Content, "[Folded earlier tool output:") {
			t.Fatalf("expected latest 3 tool outputs (idx=%d) preserved untouched", keepIdx)
		}
	}
}
