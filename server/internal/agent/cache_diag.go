package agent

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
)

const (
	DefaultPrefixDiagCacheCapacity = 2048
	AgentTokensPerImage            = 1600 // PM-212: fixed 1600 tokens/image

	// V2.11 planned KV cache re-anchor reasons (logged at Info, never anomalous Warn).
	ReanchorReasonAdminSystemPromptForced = "admin_system_prompt_forced"
	ReanchorReasonV211InitialPin          = "v211_initial_pin"
)

// IsPlannedReanchorReason reports whether reason is a recognized planned KV cache re-anchor
// (such as V2.11 admin_system_prompt_forced or v211_initial_pin) that must log at Info level.
func IsPlannedReanchorReason(reason string) bool {
	switch strings.TrimSpace(reason) {
	case ReanchorReasonAdminSystemPromptForced,
		ReanchorReasonV211InitialPin,
		"watermark_fold",
		"token_limit_recovery",
		"native_pdf_fallback",
		"checkpoint_compaction",
		"idle_topic_switch",
		"local_midnight_rollover",
		"procedural_deleted":
		return true
	default:
		return false
	}
}

// PrefixFingerprint captures deterministic SHA-256[:16] hashes of the exact LLM wire prefix
// (tools, system_prefix, and every message in messages[]) without storing any plaintext or secrets.
type PrefixFingerprint struct {
	ToolsHash       string
	SystemHash      string
	MessageHashes   []string
	MsgCount        int
	ImageCount      int
	EstimatedTokens int
}

func shortSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8]) // 16 hex chars
}

func hashContentPart(p llm.ContentPart) map[string]any {
	if p.Type == llm.ContentPartImage {
		return map[string]any{
			"type":     p.Type,
			"mime":     p.MIMEType,
			"data_sha": shortSHA256(p.Data),
			"len":      len(p.Data),
		}
	}
	return map[string]any{
		"type": p.Type,
		"text": p.Text,
	}
}

func hashChatMessage(m llm.ChatMessage) (hash string, imgCount int, estTokens int) {
	payload := map[string]any{
		"role":    m.Role,
		"content": m.Content,
	}
	if len(m.Parts) > 0 {
		parts := make([]map[string]any, 0, len(m.Parts))
		for _, p := range m.Parts {
			parts = append(parts, hashContentPart(p))
			switch p.Type {
			case llm.ContentPartText:
				estTokens += store.EstimateTokens(p.Text)
			case llm.ContentPartImage:
				if len(p.Data) > 0 {
					imgCount++
					estTokens += AgentTokensPerImage
				}
			}
		}
		payload["parts"] = parts
	} else {
		estTokens += store.EstimateTokens(m.Content)
	}

	if len(m.ToolCalls) > 0 {
		tcs := make([]map[string]any, 0, len(m.ToolCalls))
		for _, tc := range m.ToolCalls {
			tcs = append(tcs, map[string]any{
				"id":   tc.ID,
				"name": tc.Name,
				"args": string(tc.Arguments),
			})
			estTokens += store.EstimateTokens(tc.Name) + store.EstimateTokens(string(tc.Arguments))
		}
		payload["tool_calls"] = tcs
	}

	if m.ToolResult != nil {
		tr := map[string]any{
			"call_id":  m.ToolResult.CallID,
			"name":     m.ToolResult.Name,
			"content":  m.ToolResult.Content,
			"is_error": m.ToolResult.IsError,
		}
		estTokens += store.EstimateTokens(m.ToolResult.Name) + store.EstimateTokens(m.ToolResult.Content)
		if len(m.ToolResult.Images) > 0 {
			imgs := make([]map[string]any, 0, len(m.ToolResult.Images))
			for _, img := range m.ToolResult.Images {
				imgs = append(imgs, hashContentPart(img))
				if img.Type == llm.ContentPartImage && len(img.Data) > 0 {
					imgCount++
					estTokens += AgentTokensPerImage
				}
			}
			tr["images"] = imgs
		}
		payload["tool_result"] = tr
	}

	raw, _ := json.Marshal(payload)
	return shortSHA256(raw), imgCount, estTokens
}

// ComputePrefixFingerprint computes a deterministic, zero-plaintext fingerprint of the exact
// tools + systemPrefix + messages wire payload sent to the LLM provider.
func ComputePrefixFingerprint(tools []llm.ToolDefinition, systemPrefix string, messages []llm.ChatMessage) PrefixFingerprint {
	toolsRaw, _ := json.Marshal(tools)
	fp := PrefixFingerprint{
		ToolsHash:       shortSHA256(toolsRaw),
		SystemHash:      shortSHA256([]byte(systemPrefix)),
		MessageHashes:   make([]string, len(messages)),
		MsgCount:        len(messages),
		EstimatedTokens: store.EstimateTokens(systemPrefix) + store.EstimateTokens(string(toolsRaw)),
	}
	for i, m := range messages {
		h, imgs, toks := hashChatMessage(m)
		fp.MessageHashes[i] = h
		fp.ImageCount += imgs
		fp.EstimatedTokens += toks
	}
	return fp
}

// DiffPrefixFingerprint compares the previous step/turn fingerprint with the current one and
// reports the earliest point of prefix divergence ("tools", "system", "msg[i]", "msg_shrunk"),
// or "none" when curr is a strictly append-only extension of prev.
func DiffPrefixFingerprint(prev, curr PrefixFingerprint) string {
	if prev.ToolsHash != curr.ToolsHash {
		return "tools"
	}
	if prev.SystemHash != curr.SystemHash {
		return "system"
	}
	minLen := len(prev.MessageHashes)
	if len(curr.MessageHashes) < minLen {
		minLen = len(curr.MessageHashes)
	}
	for i := 0; i < minLen; i++ {
		if prev.MessageHashes[i] != curr.MessageHashes[i] {
			return fmt.Sprintf("msg[%d]", i)
		}
	}
	if len(curr.MessageHashes) < len(prev.MessageHashes) {
		return "msg_shrunk"
	}
	return "none"
}

type prefixDiagEntry struct {
	key string
	fp  PrefixFingerprint
}

// PrefixDiagCache is a bounded thread-safe LRU cache holding the most recent PrefixFingerprint
// per (userID, botID) conversation to diagnose unexpected KV cache misses across turns and steps.
type PrefixDiagCache struct {
	mu       sync.Mutex
	capacity int
	ll       *list.List
	items    map[string]*list.Element
}

func NewPrefixDiagCache(capacity int) *PrefixDiagCache {
	if capacity <= 0 {
		capacity = DefaultPrefixDiagCacheCapacity
	}
	return &PrefixDiagCache{
		capacity: capacity,
		ll:       list.New(),
		items:    make(map[string]*list.Element, min(capacity, 256)),
	}
}

func prefixDiagKey(userID, botID string) string {
	return userID + ":" + botID
}

func (c *PrefixDiagCache) Get(userID, botID string) (PrefixFingerprint, bool) {
	if c == nil || userID == "" || botID == "" {
		return PrefixFingerprint{}, false
	}
	key := prefixDiagKey(userID, botID)
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return PrefixFingerprint{}, false
	}
	c.ll.MoveToFront(el)
	return el.Value.(prefixDiagEntry).fp, true
}

func (c *PrefixDiagCache) Set(userID, botID string, fp PrefixFingerprint) {
	if c == nil || userID == "" || botID == "" {
		return
	}
	key := prefixDiagKey(userID, botID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		el.Value = prefixDiagEntry{key: key, fp: fp}
		c.ll.MoveToFront(el)
		return
	}
	el := c.ll.PushFront(prefixDiagEntry{key: key, fp: fp})
	c.items[key] = el
	for c.ll.Len() > c.capacity {
		oldest := c.ll.Back()
		if oldest == nil {
			break
		}
		c.ll.Remove(oldest)
		delete(c.items, oldest.Value.(prefixDiagEntry).key)
	}
}

func (c *PrefixDiagCache) Delete(userID, botID string) {
	if c == nil || userID == "" || botID == "" {
		return
	}
	key := prefixDiagKey(userID, botID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.ll.Remove(el)
		delete(c.items, key)
	}
}

// LogStepKVCacheMetrics emits a strictly sanitized per-LLM-step KV cache diagnostic log.
// Unexpected prefix divergence (divergedAt != "none" && reanchorReason == "") logs at Warn level;
// normal hits and planned re-anchors log at Info level. Never logs plaintext, args, or secrets.
func LogStepKVCacheMetrics(
	userID, botID, runID string,
	step int,
	model store.Model,
	usage llm.TokenUsage,
	fp PrefixFingerprint,
	divergedAt string,
	reanchorReason string,
	compactionState string,
	toolFrozen bool,
) {
	totalPrompt := usage.InputTokens + usage.CacheWriteTokens + usage.CacheReadTokens
	hitRate := 0.0
	if totalPrompt > 0 {
		hitRate = float64(usage.CacheReadTokens) / float64(totalPrompt)
	}
	if divergedAt == "" {
		divergedAt = "none"
	}
	reanchorReason = strings.TrimSpace(reanchorReason)
	attrs := []any{
		"user_id", userID,
		"bot_id", botID,
		"run_id", runID,
		"step", step,
		"provider", string(model.Provider),
		"model", model.DisplayName,
		"input_tokens", usage.InputTokens,
		"cache_read_tokens", usage.CacheReadTokens,
		"cache_write_tokens", usage.CacheWriteTokens,
		"output_tokens", usage.OutputTokens,
		"cache_hit_rate", hitRate,
		"est_tokens", fp.EstimatedTokens,
		"msg_count", fp.MsgCount,
		"image_count", fp.ImageCount,
		"tools_hash", fp.ToolsHash,
		"system_hash", fp.SystemHash,
		"diverged_at", divergedAt,
		"reanchor_reason", reanchorReason,
		"compaction_state", compactionState,
		"tool_frozen", toolFrozen,
	}
	if divergedAt != "none" && reanchorReason == "" && !IsPlannedReanchorReason(reanchorReason) {
		slog.Warn("turn_step_kv_cache_metrics", attrs...)
		return
	}
	slog.Info("turn_step_kv_cache_metrics", attrs...)
}
