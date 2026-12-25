package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

const DefaultLoopBreakThreshold = 3

// LoopBreaker detects consecutive identical (tool_name, canonical_args, normalized_result) tuples
// and breaks infinite retry loops after DefaultLoopBreakThreshold (3) consecutive hits.
type LoopBreaker struct {
	threshold int
	lastSig   string
	streak    int
}

func NewLoopBreaker(threshold int) *LoopBreaker {
	if threshold <= 0 {
		threshold = DefaultLoopBreakThreshold
	}
	return &LoopBreaker{threshold: threshold}
}

// Record logs one completed tool invocation and returns true when the streak reaches threshold.
func (b *LoopBreaker) Record(toolName string, args json.RawMessage, result string, isError bool) (tripped bool, streak int) {
	if b == nil {
		return false, 0
	}
	sig := computeLoopSignature(toolName, args, result, isError)
	if sig == b.lastSig {
		b.streak++
	} else {
		b.lastSig = sig
		b.streak = 1
	}
	return b.streak >= b.threshold, b.streak
}

func computeLoopSignature(toolName string, args json.RawMessage, result string, isError bool) string {
	canonArgs := canonicalizeJSON(args)
	normResult := normalizeResultSnippet(result)
	errFlag := "0"
	if isError {
		errFlag = "1"
	}
	h := sha256.New()
	_, _ = h.Write([]byte(strings.TrimSpace(toolName)))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(canonArgs))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(errFlag))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(normResult))
	return hex.EncodeToString(h.Sum(nil))[:24]
}

func canonicalizeJSON(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "{}"
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
		return trimmed
	}
	// Go's encoding/json deterministically sorts all map keys lexicographically.
	b, err := json.Marshal(v)
	if err != nil {
		return trimmed
	}
	return string(b)
}

func normalizeResultSnippet(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 1024 {
		s = s[:1024]
	}
	return strings.Join(strings.Fields(s), " ")
}
