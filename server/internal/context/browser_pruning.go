package context

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"github.com/eloxt/fairy/server/internal/llm"
)

const (
	// BrowserSnapshotMaxLive caps live full-tree browser snapshots retained in the model view.
	BrowserSnapshotMaxLive = 6
	// BrowserSnapshotEpochFoldBatch is the KV-cache-friendly epoch batch size:
	// snapshots are pruned in exact multiples of 4 so historical prompt prefixes remain
	// byte-identical across turns and across PG message_tool_steps replays.
	BrowserSnapshotEpochFoldBatch = 4
	// BrowserSnapshotScrollBucketPx quantizes scrollY into 200px buckets for viewKey deduplication.
	BrowserSnapshotScrollBucketPx = 200
	// BrowserSnapshotMaxPerViewKey limits live snapshots sharing the same viewKey within one visit segment.
	BrowserSnapshotMaxPerViewKey = 2
)

// BrowserSnapshotPruneOptions configures view-only browser snapshot pruning.
type BrowserSnapshotPruneOptions struct {
	MaxLive   int
	BatchSize int
	Force     bool
}

var browserResultWrapperRe = regexp.MustCompile(`(?s)^\s*(<browser_result\b[^>]*>)\s*(.*?)\s*(</browser_result>)\s*$`)

type parsedBrowserSnapshot struct {
	msgIdx          int
	toolName        string
	prefixTag       string
	suffixTag       string
	payload         map[string]any
	hasTree         bool
	treeLineCount   int
	url             string
	tabID           string
	documentVersion string
	sessionEpoch    int
	scrollY         float64
	startLine       int
}

func isBrowserToolName(name string) bool {
	return strings.HasPrefix(strings.TrimSpace(name), "browser_")
}

func isBrowserFormInputTool(name string) bool {
	switch strings.TrimSpace(name) {
	case "browser_type", "browser_select", "browser_press_key":
		return true
	default:
		return false
	}
}

func parseBrowserSnapshotMessage(msgIdx int, tr *llm.ToolResult) (*parsedBrowserSnapshot, bool) {
	if tr == nil || !isBrowserToolName(tr.Name) || tr.IsError {
		return nil, false
	}
	if IsFoldedToolOutput(tr.Content) {
		return nil, false
	}
	raw := tr.Content
	var prefixTag, suffixTag, inner string
	if m := browserResultWrapperRe.FindStringSubmatch(raw); len(m) == 4 {
		prefixTag = m[1]
		inner = m[2]
		suffixTag = m[3]
	} else {
		inner = strings.TrimSpace(raw)
	}
	if !strings.HasPrefix(inner, "{") {
		return nil, false
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(inner), &payload); err != nil || payload == nil {
		return nil, false
	}
	if pruned, ok := payload["tree_pruned"].(bool); ok && pruned {
		return nil, false
	}
	treeStr, _ := payload["tree"].(string)
	hasTree := strings.TrimSpace(treeStr) != ""
	treeLines := 0
	if hasTree {
		treeLines = strings.Count(treeStr, "\n") + 1
	}

	snap := &parsedBrowserSnapshot{
		msgIdx:          msgIdx,
		toolName:        strings.TrimSpace(tr.Name),
		prefixTag:       prefixTag,
		suffixTag:       suffixTag,
		payload:         payload,
		hasTree:         hasTree,
		treeLineCount:   treeLines,
		url:             stringField(payload, "url"),
		tabID:           stringField(payload, "tab_id"),
		documentVersion: stringField(payload, "document_version"),
		sessionEpoch:    intField(payload, "session_epoch"),
		scrollY:         extractScrollY(payload),
		startLine:       extractStartLine(payload),
	}
	return snap, true
}

func extractScrollY(payload map[string]any) float64 {
	if _, ok := payload["scroll_y"]; ok {
		return floatField(payload, "scroll_y")
	}
	if vp, ok := payload["viewport"].(map[string]any); ok && vp != nil {
		if _, has := vp["scroll_y"]; has {
			return floatField(vp, "scroll_y")
		}
	}
	return 0
}

func extractStartLine(payload map[string]any) int {
	if _, ok := payload["start_line"]; ok {
		return intField(payload, "start_line")
	}
	if win, ok := payload["window"].(map[string]any); ok && win != nil {
		if _, has := win["start_line"]; has {
			return intField(win, "start_line")
		}
	}
	return 0
}

func stringField(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		if t == math.Trunc(t) {
			return fmt.Sprintf("%.0f", t)
		}
		return fmt.Sprintf("%g", t)
	default:
		return strings.TrimSpace(fmt.Sprint(t))
	}
}

func intField(m map[string]any, key string) int {
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch t := v.(type) {
	case float64:
		return int(math.Round(t))
	case int:
		return t
	default:
		return 0
	}
}

func floatField(m map[string]any, key string) float64 {
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	default:
		return 0
	}
}

func normalizeVisitURL(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '#'); idx >= 0 {
		s = s[:idx]
	}
	return s
}

func scrollBucket(scrollY float64) int {
	if scrollY <= 0 {
		return 0
	}
	return int(math.Round(scrollY/float64(BrowserSnapshotScrollBucketPx))) * BrowserSnapshotScrollBucketPx
}

func formatPrunedBrowserSnapshot(snap *parsedBrowserSnapshot) (string, bool) {
	cloned := make(map[string]any, len(snap.payload)+1)
	for k, v := range snap.payload {
		cloned[k] = v
	}
	cloned["tree"] = fmt.Sprintf("[Pruned browser snapshot tree: %d lines; call browser_snapshot to refresh]", snap.treeLineCount)
	cloned["tree_pruned"] = true
	rawJSON, err := json.Marshal(cloned)
	if err != nil {
		return "", false
	}
	if snap.prefixTag != "" && snap.suffixTag != "" {
		return snap.prefixTag + "\n" + string(rawJSON) + "\n" + snap.suffixTag, true
	}
	return string(rawJSON), true
}

func formatPrunedBrowserScreenshotContent(raw string) string {
	const placeholder = "[Pruned older browser screenshot image; call browser_screenshot to recapture]"
	var prefixTag, suffixTag, inner string
	if m := browserResultWrapperRe.FindStringSubmatch(raw); len(m) == 4 {
		prefixTag = m[1]
		inner = m[2]
		suffixTag = m[3]
	} else {
		inner = strings.TrimSpace(raw)
	}
	if strings.HasPrefix(inner, "{") {
		var payload map[string]any
		if err := json.Unmarshal([]byte(inner), &payload); err == nil && payload != nil {
			cloned := make(map[string]any, len(payload)+2)
			for k, v := range payload {
				cloned[k] = v
			}
			cloned["image_pruned"] = true
			cloned["image_placeholder"] = placeholder
			if rawJSON, err := json.Marshal(cloned); err == nil {
				if prefixTag != "" && suffixTag != "" {
					return prefixTag + "\n" + string(rawJSON) + "\n" + suffixTag
				}
				return string(rawJSON)
			}
		}
	}
	if strings.Contains(raw, placeholder) {
		return raw
	}
	if strings.TrimSpace(raw) == "" {
		return placeholder
	}
	return raw + "\n" + placeholder
}

// PruneBrowserSnapshots applies the 4-rule non-destructive view-only browser snapshot pruner
// plus same-turn browser_screenshot image pruning (retaining Images on the latest screenshot only).
// It NEVER mutates the input slice or any underlying ToolResult struct (preserving durable PG message_tool_steps).
//
// Rules:
//  1. Always protect the latest browser snapshot containing a full accessibility tree.
//  2. Mark tree payloads on intermediate form-input tools (browser_type, browser_select, browser_press_key)
//     prunable once any newer browser result appears.
//  3. Within the same visit segment (same tab_id + URL + session_epoch):
//     - Deduplicate by document_version (keep newest only);
//     - Cap at 2 live snapshots per viewKey = url|y=round(scrollY/200)*200|l=startLine.
//  4. Cap global live full-tree snapshots at MaxLive (default 6), folding prunable snapshots in exact
//     multiples of BatchSize (default 4) unless Force=true so KV Prompt Cache prefixes remain byte-stable.
//  5. For browser_screenshot tool results carrying inline Images, retain Images only on the latest
//     browser_screenshot and strip Images from older screenshots in the view projection.
func PruneBrowserSnapshots(messages []llm.ChatMessage, opts BrowserSnapshotPruneOptions) ([]llm.ChatMessage, int) {
	if len(messages) == 0 {
		return messages, 0
	}
	maxLive := opts.MaxLive
	if maxLive <= 0 {
		maxLive = BrowserSnapshotMaxLive
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = BrowserSnapshotEpochFoldBatch
	}

	var allBrowser []*parsedBrowserSnapshot
	var treeSnaps []*parsedBrowserSnapshot
	var screenshotImgIndices []int
	for i, m := range messages {
		if m.Role != llm.RoleTool || m.ToolResult == nil {
			continue
		}
		if strings.TrimSpace(m.ToolResult.Name) == "browser_screenshot" && !m.ToolResult.IsError && len(m.ToolResult.Images) > 0 {
			screenshotImgIndices = append(screenshotImgIndices, i)
		}
		snap, ok := parseBrowserSnapshotMessage(i, m.ToolResult)
		if !ok {
			continue
		}
		allBrowser = append(allBrowser, snap)
		if snap.hasTree {
			treeSnaps = append(treeSnaps, snap)
		}
	}

	var orderedPrunable []int
	var snapByMsgIdx map[int]*parsedBrowserSnapshot
	if len(treeSnaps) > 1 {
		// Rule 1: Latest full-tree snapshot is unconditionally protected.
		latestTreeMsgIdx := treeSnaps[len(treeSnaps)-1].msgIdx
		latestBrowserMsgIdx := allBrowser[len(allBrowser)-1].msgIdx

		prunable := make(map[int]bool)

		// Rule 2: Fold intermediate form-input snapshots once any newer browser result exists.
		for _, s := range treeSnaps {
			if s.msgIdx == latestTreeMsgIdx {
				continue
			}
			if isBrowserFormInputTool(s.toolName) && s.msgIdx < latestBrowserMsgIdx {
				prunable[s.msgIdx] = true
			}
		}

		// Rule 3: Within the same visit segment, deduplicate by document_version and cap viewKey at 2.
		visitSegID := 0
		prevVisitSig := ""
		segByMsgIdx := make(map[int]int, len(allBrowser))
		for _, s := range allBrowser {
			sig := fmt.Sprintf("%s|%s|%d", s.tabID, normalizeVisitURL(s.url), s.sessionEpoch)
			if prevVisitSig != "" && sig != prevVisitSig {
				visitSegID++
			}
			prevVisitSig = sig
			segByMsgIdx[s.msgIdx] = visitSegID
		}

		// 3a: Deduplicate by (visitSeg, document_version) — keep only the newest snapshot per document_version.
		newestByDocVer := make(map[string]int)
		for _, s := range treeSnaps {
			if prunable[s.msgIdx] || s.documentVersion == "" {
				continue
			}
			key := fmt.Sprintf("%d|%s", segByMsgIdx[s.msgIdx], s.documentVersion)
			if prevIdx, exists := newestByDocVer[key]; exists && prevIdx != latestTreeMsgIdx {
				prunable[prevIdx] = true
			}
			newestByDocVer[key] = s.msgIdx
		}

		// 3b: Cap at BrowserSnapshotMaxPerViewKey (2) per (visitSeg, viewKey).
		byViewKey := make(map[string][]int)
		for _, s := range treeSnaps {
			if prunable[s.msgIdx] {
				continue
			}
			vk := fmt.Sprintf("%d|%s|y=%d|l=%d", segByMsgIdx[s.msgIdx], normalizeVisitURL(s.url), scrollBucket(s.scrollY), s.startLine)
			byViewKey[vk] = append(byViewKey[vk], s.msgIdx)
		}
		for _, indices := range byViewKey {
			if len(indices) <= BrowserSnapshotMaxPerViewKey {
				continue
			}
			excess := len(indices) - BrowserSnapshotMaxPerViewKey
			for i := 0; i < excess; i++ {
				if indices[i] != latestTreeMsgIdx {
					prunable[indices[i]] = true
				}
			}
		}

		// Rule 4: Cap global live full-tree snapshots at maxLive (keeping newest).
		var liveIndices []int
		for _, s := range treeSnaps {
			if !prunable[s.msgIdx] {
				liveIndices = append(liveIndices, s.msgIdx)
			}
		}
		if len(liveIndices) > maxLive {
			excess := len(liveIndices) - maxLive
			for i := 0; i < excess; i++ {
				if liveIndices[i] != latestTreeMsgIdx {
					prunable[liveIndices[i]] = true
				}
			}
		}

		if len(prunable) > 0 {
			// Collect prunable indices in deterministic chronological order.
			orderedPrunable = make([]int, 0, len(prunable))
			for idx := range prunable {
				orderedPrunable = append(orderedPrunable, idx)
			}
			sort.Ints(orderedPrunable)

			// Epoch batch quantization for Prompt Cache prefix stability:
			// unless Force=true, fold in exact multiples of batchSize so prefix stays byte-stable between batches.
			foldCountTarget := len(orderedPrunable)
			if !opts.Force && batchSize > 1 {
				foldCountTarget = (len(orderedPrunable) / batchSize) * batchSize
			}
			if foldCountTarget > 0 {
				orderedPrunable = orderedPrunable[:foldCountTarget]
				snapByMsgIdx = make(map[int]*parsedBrowserSnapshot, len(treeSnaps))
				for _, s := range treeSnaps {
					snapByMsgIdx[s.msgIdx] = s
				}
			} else {
				orderedPrunable = nil
			}
		}
	}

	var pruneScreenshotIndices []int
	if len(screenshotImgIndices) > 1 {
		pruneScreenshotIndices = screenshotImgIndices[:len(screenshotImgIndices)-1]
	}

	if len(orderedPrunable) == 0 && len(pruneScreenshotIndices) == 0 {
		return messages, 0
	}

	// Clone message slice non-destructively before applying view-only folding / image stripping.
	out := append([]llm.ChatMessage(nil), messages...)
	folded := 0
	for _, msgIdx := range orderedPrunable {
		snap := snapByMsgIdx[msgIdx]
		if snap == nil {
			continue
		}
		replaced, ok := formatPrunedBrowserSnapshot(snap)
		if !ok {
			continue
		}
		cp := *out[msgIdx].ToolResult
		cp.Content = replaced
		out[msgIdx].ToolResult = &cp
		folded++
	}
	for _, msgIdx := range pruneScreenshotIndices {
		cp := *out[msgIdx].ToolResult
		cp.Images = nil
		cp.Content = formatPrunedBrowserScreenshotContent(cp.Content)
		out[msgIdx].ToolResult = &cp
		folded++
	}
	return out, folded
}
