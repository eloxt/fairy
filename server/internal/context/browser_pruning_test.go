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

func makeNestedNativeCDPBrowserMsg(callID, url, docVer string, scrollY float64, startLine, epoch int, tree string) llm.ChatMessage {
	// Matches real macOS NativeCDPDriver.swift payload shape: nested viewport.scroll_y & window.start_line.
	payload := map[string]any{
		"ok":               true,
		"url":              url,
		"tab_id":           "tab_native_1",
		"document_version": docVer,
		"session_epoch":    epoch,
		"viewport": map[string]any{
			"width":    1280,
			"height":   800,
			"scroll_y": scrollY,
		},
		"window": map[string]any{
			"start_line": startLine,
			"max_lines":  200,
		},
		"tree": tree,
	}
	raw, _ := json.Marshal(payload)
	content := fmt.Sprintf("<browser_result origin=\"https://example.com\" untrusted=\"true\">\n%s\n</browser_result>", string(raw))
	return llm.ChatMessage{
		Role: llm.RoleTool,
		ToolResult: &llm.ToolResult{
			CallID:  callID,
			Name:    "browser_snapshot",
			Content: content,
		},
	}
}

func TestPruneBrowserSnapshots_NestedViewportScrollYAndWindowStartLine(t *testing.T) {
	// Three distinct scroll buckets (0, 600, 1200) and a distinct window.start_line=201
	// on the same URL must NOT be erroneously collapsed into a single (y=0, l=0) bucket!
	msgs := []llm.ChatMessage{
		makeNestedNativeCDPBrowserMsg("n1", "https://example.com/article", "dv1", 0, 1, 1, "top"),
		makeNestedNativeCDPBrowserMsg("n2", "https://example.com/article", "dv2", 600, 1, 1, "middle"),
		makeNestedNativeCDPBrowserMsg("n3", "https://example.com/article", "dv3", 1200, 1, 1, "bottom"),
		makeNestedNativeCDPBrowserMsg("n4", "https://example.com/article", "dv4", 1200, 201, 1, "bottom page 2"),
	}
	pruned, count := PruneBrowserSnapshots(msgs, BrowserSnapshotPruneOptions{Force: true})
	if count != 0 {
		t.Fatalf("expected 0 pruned across distinct nested viewport.scroll_y / window.start_line buckets, got %d", count)
	}
	for i := range pruned {
		if isTreePruned(pruned[i]) {
			t.Fatalf("msg %d should remain live in distinct scroll/window bucket", i)
		}
	}

	// Now add 2 more snapshots at scroll_y=1210 (same 1200 bucket) and window.start_line=201 ->
	// total 3 in that viewKey bucket so oldest (n4) is pruned while n1/n2/n3 remain live!
	msgs2 := append(append([]llm.ChatMessage(nil), msgs...),
		makeNestedNativeCDPBrowserMsg("n5", "https://example.com/article", "dv5", 1210, 201, 1, "bottom page 2 v2"),
		makeNestedNativeCDPBrowserMsg("n6", "https://example.com/article", "dv6", 1220, 201, 1, "bottom page 2 v3"),
	)
	pruned2, count2 := PruneBrowserSnapshots(msgs2, BrowserSnapshotPruneOptions{Force: true})
	if count2 != 1 {
		t.Fatalf("expected exactly 1 pruned in overloaded nested viewKey bucket, got %d", count2)
	}
	if !isTreePruned(pruned2[3]) {
		t.Fatalf("expected n4 (index 3) to be pruned")
	}
	for _, keepIdx := range []int{0, 1, 2, 4, 5} {
		if isTreePruned(pruned2[keepIdx]) {
			t.Fatalf("expected index %d to stay live", keepIdx)
		}
	}
}

func TestPruneBrowserSnapshots_NonDestructiveScreenshotImagePruning(t *testing.T) {
	makeShot := func(callID, url string, imgByte byte) llm.ChatMessage {
		raw, _ := json.Marshal(map[string]any{
			"ok":         true,
			"url":        url,
			"media_type": "image/jpeg",
			"bytes":      4,
		})
		return llm.ChatMessage{
			Role: llm.RoleTool,
			ToolResult: &llm.ToolResult{
				CallID:  callID,
				Name:    "browser_screenshot",
				Content: fmt.Sprintf("<browser_result origin=\"https://example.com\" untrusted=\"true\">\n%s\n</browser_result>", string(raw)),
				Images: []llm.ContentPart{{
					Type:     llm.ContentPartImage,
					MIMEType: "image/jpeg",
					Data:     []byte{0xFF, 0xD8, 0xFF, imgByte},
				}},
			},
		}
	}

	msgs := []llm.ChatMessage{
		makeShot("s1", "https://example.com/1", 0x01),
		makeShot("s2", "https://example.com/2", 0x02),
		makeShot("s3", "https://example.com/3", 0x03),
	}
	origContent0 := msgs[0].ToolResult.Content

	pruned, folded := PruneBrowserSnapshots(msgs, BrowserSnapshotPruneOptions{})
	if folded != 2 {
		t.Fatalf("expected 2 older screenshots pruned even with 0 tree snapshots, got %d", folded)
	}
	for _, idx := range []int{0, 1} {
		if len(pruned[idx].ToolResult.Images) != 0 {
			t.Fatalf("expected older screenshot %d images stripped, got %d", idx, len(pruned[idx].ToolResult.Images))
		}
		if !strings.Contains(pruned[idx].ToolResult.Content, `"image_pruned":true`) {
			t.Fatalf("expected metadata placeholder on pruned screenshot %d, got: %s", idx, pruned[idx].ToolResult.Content)
		}
		if !strings.HasPrefix(pruned[idx].ToolResult.Content, "<browser_result ") || !strings.HasSuffix(pruned[idx].ToolResult.Content, "</browser_result>") {
			t.Fatalf("expected <browser_result> wrapper preserved on pruned screenshot %d", idx)
		}
	}
	// Latest screenshot MUST retain its inline image intact.
	if len(pruned[2].ToolResult.Images) != 1 || pruned[2].ToolResult.Images[0].Data[3] != 0x03 {
		t.Fatalf("expected latest screenshot image preserved, got %+v", pruned[2].ToolResult.Images)
	}
	// Non-destructive invariant: original slice & ToolResult structs MUST remain untouched!
	if len(msgs[0].ToolResult.Images) != 1 || msgs[0].ToolResult.Content != origContent0 {
		t.Fatalf("original screenshot message was mutated!")
	}
}
