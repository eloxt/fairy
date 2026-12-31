package context

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/llm"
)

func makeBrowserMsg(callID, toolName, url, docVer string, scrollY float64, startLine, epoch int, tree string) llm.ChatMessage {
	payload := map[string]any{
		"ok":               true,
		"url":              url,
		"tab_id":           "tab_1",
		"document_version": docVer,
		"scroll_y":         scrollY,
		"start_line":       startLine,
		"session_epoch":    epoch,
		"tree":             tree,
	}
	raw, _ := json.Marshal(payload)
	content := fmt.Sprintf("<browser_result origin=\"https://example.com\" untrusted=\"true\">\n%s\n</browser_result>", string(raw))
	return llm.ChatMessage{
		Role: llm.RoleTool,
		ToolResult: &llm.ToolResult{
			CallID:  callID,
			Name:    toolName,
			Content: content,
		},
	}
}

func isTreePruned(msg llm.ChatMessage) bool {
	return msg.ToolResult != nil && strings.Contains(msg.ToolResult.Content, `"tree_pruned":true`)
}

func TestPruneBrowserSnapshots_Rule1AndRule2_FormInputsAndNonDestructive(t *testing.T) {
	msgs := []llm.ChatMessage{
		makeBrowserMsg("c1", "browser_type", "https://example.com/form", "v1", 0, 1, 0, "line1\nline2"),
		makeBrowserMsg("c2", "browser_select", "https://example.com/form", "v2", 0, 1, 0, "line1\nline2"),
		makeBrowserMsg("c3", "browser_press_key", "https://example.com/form", "v3", 0, 1, 0, "line1\nline2"),
		makeBrowserMsg("c4", "browser_snapshot", "https://example.com/form", "v4", 0, 1, 0, "latest tree"),
	}
	orig0 := msgs[0].ToolResult.Content

	pruned, count := PruneBrowserSnapshots(msgs, BrowserSnapshotPruneOptions{Force: true})
	if count != 3 {
		t.Fatalf("expected 3 intermediate form-input snapshots pruned, got %d", count)
	}
	for i := 0; i < 3; i++ {
		if !isTreePruned(pruned[i]) {
			t.Fatalf("expected msg %d to be pruned, got: %s", i, pruned[i].ToolResult.Content)
		}
		// Must preserve <browser_result> untrusted wrapper
		if !strings.HasPrefix(pruned[i].ToolResult.Content, "<browser_result ") || !strings.HasSuffix(pruned[i].ToolResult.Content, "</browser_result>") {
			t.Fatalf("expected <browser_result> wrapper preserved on msg %d", i)
		}
	}
	// Rule 1: latest full-tree snapshot MUST remain untouched.
	if isTreePruned(pruned[3]) || !strings.Contains(pruned[3].ToolResult.Content, "latest tree") {
		t.Fatalf("expected latest snapshot protected, got: %s", pruned[3].ToolResult.Content)
	}
	// Non-destructive invariant: original slice MUST NOT be mutated!
	if msgs[0].ToolResult.Content != orig0 {
		t.Fatalf("original input message was mutated!")
	}
}

func TestPruneBrowserSnapshots_Rule3_DocVersionAndViewKeyDedup(t *testing.T) {
	msgs := []llm.ChatMessage{
		// Same document_version "dv1" -> older one (c1) prunable
		makeBrowserMsg("c1", "browser_snapshot", "https://example.com/list", "dv1", 0, 1, 0, "t1"),
		makeBrowserMsg("c2", "browser_snapshot", "https://example.com/list", "dv1", 0, 1, 0, "t2"),
		// Same viewKey bucket (scrollY 10, 50 -> bucket 0; l=1) -> 3 live snapshots, oldest (c2) pruned so <= 2 remain
		makeBrowserMsg("c3", "browser_snapshot", "https://example.com/list", "dv2", 10, 1, 0, "t3"),
		makeBrowserMsg("c4", "browser_snapshot", "https://example.com/list", "dv3", 50, 1, 0, "t4"),
		// Different scroll bucket (scrollY 420 -> bucket 400) -> kept
		makeBrowserMsg("c5", "browser_snapshot", "https://example.com/list", "dv4", 420, 1, 0, "t5"),
	}

	pruned, count := PruneBrowserSnapshots(msgs, BrowserSnapshotPruneOptions{Force: true})
	if count != 2 {
		t.Fatalf("expected 2 pruned (c1 by docVer, c2 by viewKey cap 2), got %d", count)
	}
	if !isTreePruned(pruned[0]) || !isTreePruned(pruned[1]) {
		t.Fatalf("expected c1 and c2 pruned")
	}
	if isTreePruned(pruned[2]) || isTreePruned(pruned[3]) || isTreePruned(pruned[4]) {
		t.Fatalf("expected c3, c4, c5 preserved")
	}
}

func TestPruneBrowserSnapshots_Rule4_GlobalCapAndBatchEpochPrefixStability(t *testing.T) {
	// Create 10 distinct-URL snapshots -> with MaxLive=6, 4 are prunable.
	var msgs []llm.ChatMessage
	for i := 0; i < 10; i++ {
		msgs = append(msgs, makeBrowserMsg(
			fmt.Sprintf("c%d", i),
			"browser_navigate",
			fmt.Sprintf("https://example.com/page/%d", i),
			fmt.Sprintf("v%d", i),
			0, 1, 0,
			fmt.Sprintf("tree content %d", i),
		))
	}

	// With 9 snapshots (3 prunable < BatchSize 4): 0 folded to preserve KV prefix!
	pruned9, count9 := PruneBrowserSnapshots(msgs[:9], BrowserSnapshotPruneOptions{})
	if count9 != 0 {
		t.Fatalf("expected 0 folded when only 3 prunable (< batch 4), got %d", count9)
	}
	for i := range pruned9 {
		if isTreePruned(pruned9[i]) {
			t.Fatalf("msg %d should not be pruned before batch threshold", i)
		}
	}

	// With 10 snapshots (4 prunable == BatchSize 4): exactly 4 oldest folded!
	pruned10, count10 := PruneBrowserSnapshots(msgs, BrowserSnapshotPruneOptions{})
	if count10 != 4 {
		t.Fatalf("expected 4 folded at batch threshold, got %d", count10)
	}
	for i := 0; i < 4; i++ {
		if !isTreePruned(pruned10[i]) {
			t.Fatalf("expected msg %d pruned", i)
		}
	}
	for i := 4; i < 10; i++ {
		if isTreePruned(pruned10[i]) {
			t.Fatalf("expected msg %d kept live", i)
		}
	}

	// Add 1 more snapshot (total 11 -> 5 prunable): batch quantization keeps EXACTLY 4 folded
	// so prefix 0..9 stays byte-identical!
	msgs11 := append(append([]llm.ChatMessage(nil), msgs...), makeBrowserMsg(
		"c10", "browser_navigate", "https://example.com/page/10", "v10", 0, 1, 0, "tree content 10",
	))
	pruned11, count11 := PruneBrowserSnapshots(msgs11, BrowserSnapshotPruneOptions{})
	if count11 != 4 {
		t.Fatalf("expected batch quantization to still fold exactly 4 (prefix stable), got %d", count11)
	}
	for i := 0; i < 10; i++ {
		if pruned11[i].ToolResult.Content != pruned10[i].ToolResult.Content {
			t.Fatalf("KV cache prefix diverged at index %d!", i)
		}
	}
}
