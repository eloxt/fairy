package memory

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// ExtractionCandidate represents a single JSON memory fact or temporary-memory lifecycle transition
// produced by the async extraction model.
type ExtractionCandidate struct {
	Scope           protocol.MemoryScope `json:"scope"`
	Action          string               `json:"action"` // create | update | supersede | complete | cancel
	MemoryKind      store.MemoryKind     `json:"memory_kind,omitempty"`
	TargetMemoryID  *string              `json:"target_memory_id,omitempty"`
	Content         string               `json:"content"`
	SourceMessageID string               `json:"source_message_id"`
	SourceQuote     string               `json:"source_quote"`
	ExpiresAt       *string              `json:"expires_at,omitempty"`
}

type GroundingResult struct {
	Passed     bool
	QuoteRatio float64
	Reason     string
}

var (
	reEmail  = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	reURL    = regexp.MustCompile(`https?://[^\s,;)>"']+`)
	rePath   = regexp.MustCompile(`(?:~/|/)[A-Za-z0-9._/-]{2,}`)
	reDate   = regexp.MustCompile(`\b\d{4}[-/]\d{1,2}(?:[-/]\d{1,2})?\b`)
	reNumber = regexp.MustCompile(`\b\d+(?:\.\d+)?\b`)
)

// VerifyGrounding enforces anti-hallucination rules on asynchronously extracted memory candidates:
//  1. source_message_id must exist in batch and have role == user;
//  2. normalized source_quote must match the source message with similarity >= 0.85;
//  3. for complete/cancel actions, target_memory_id is required and empty content is permitted;
//  4. for create/update/supersede actions, content must be non-empty and key factual entities
//     (numbers, dates, file paths, URLs, emails) in candidate content must appear in the source message
//     or its deterministically frozen time_clues.
func VerifyGrounding(cand ExtractionCandidate, batchMessages []store.Message) GroundingResult {
	action := strings.ToLower(strings.TrimSpace(cand.Action))
	isCooldownAction := action == string(store.MemoryActionComplete) || action == string(store.MemoryActionCancel)

	if isCooldownAction {
		if cand.TargetMemoryID == nil || strings.TrimSpace(*cand.TargetMemoryID) == "" {
			return GroundingResult{Passed: false, Reason: "missing target_memory_id for complete/cancel action"}
		}
	} else if strings.TrimSpace(cand.Content) == "" {
		return GroundingResult{Passed: false, Reason: "empty candidate content"}
	}
	if strings.TrimSpace(cand.SourceMessageID) == "" || strings.TrimSpace(cand.SourceQuote) == "" {
		return GroundingResult{Passed: false, Reason: "missing source_message_id or source_quote"}
	}

	var srcMsg *store.Message
	for i := range batchMessages {
		if batchMessages[i].ID == cand.SourceMessageID {
			srcMsg = &batchMessages[i]
			break
		}
	}
	if srcMsg == nil {
		return GroundingResult{Passed: false, Reason: "source_message_id not in batch"}
	}
	if srcMsg.Role != protocol.MessageRoleUser {
		return GroundingResult{Passed: false, Reason: "source message is not a user message"}
	}

	ratio := normalizedQuoteMatchRatio(cand.SourceQuote, srcMsg.Content)
	if ratio < 0.85 {
		return GroundingResult{Passed: false, QuoteRatio: ratio, Reason: "source_quote match ratio below 0.85"}
	}

	if isCooldownAction {
		return GroundingResult{Passed: true, QuoteRatio: ratio}
	}

	// Verify key entities in candidate content trace back to the user's original message
	// or its deterministically frozen time_clues (V2.5-A).
	var corpusBuilder strings.Builder
	corpusBuilder.WriteString(strings.ToLower(srcMsg.Content))
	for _, clue := range srcMsg.TimeClues {
		if clue.Start != "" {
			corpusBuilder.WriteByte(' ')
			corpusBuilder.WriteString(strings.ToLower(clue.Start))
		}
		if clue.End != "" && clue.End != clue.Start {
			corpusBuilder.WriteByte(' ')
			corpusBuilder.WriteString(strings.ToLower(clue.End))
		}
		if clue.Time != "" {
			corpusBuilder.WriteByte(' ')
			corpusBuilder.WriteString(strings.ToLower(clue.Time))
		}
	}
	srcLower := corpusBuilder.String()
	for _, entity := range extractKeyEntities(cand.Content) {
		if !strings.Contains(srcLower, strings.ToLower(entity)) {
			return GroundingResult{Passed: false, QuoteRatio: ratio, Reason: "ungrounded key entity: " + entity}
		}
	}

	return GroundingResult{Passed: true, QuoteRatio: ratio}
}

func normalizeForQuoteMatch(s string) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || (r >= 0x4E00 && r <= 0x9FFF) {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func normalizedQuoteMatchRatio(quote, source string) float64 {
	nq := normalizeForQuoteMatch(quote)
	ns := normalizeForQuoteMatch(source)
	if nq == "" || ns == "" {
		return 0
	}
	if strings.Contains(ns, nq) {
		return 1.0
	}
	qr := []rune(nq)
	sr := []rune(ns)
	// Longest common subsequence length over quote runes gives robust fuzzy containment ratio.
	lcs := longestCommonSubsequenceLen(qr, sr)
	return float64(lcs) / float64(len(qr))
}

func longestCommonSubsequenceLen(a, b []rune) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	// Cap length to avoid pathological O(N*M) memory/CPU on huge messages.
	if len(a) > 512 {
		a = a[:512]
	}
	if len(b) > 2048 {
		b = b[:2048]
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			if a[i-1] == b[j-1] {
				curr[j] = prev[j-1] + 1
			} else if prev[j] >= curr[j-1] {
				curr[j] = prev[j]
			} else {
				curr[j] = curr[j-1]
			}
		}
		prev, curr = curr, prev
		for j := range curr {
			curr[j] = 0
		}
	}
	return prev[len(b)]
}

func extractKeyEntities(content string) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(list []string) {
		for _, item := range list {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			if _, ok := seen[item]; ok {
				continue
			}
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	add(reEmail.FindAllString(content, -1))
	add(reURL.FindAllString(content, -1))
	add(rePath.FindAllString(content, -1))
	add(reDate.FindAllString(content, -1))
	add(reNumber.FindAllString(content, -1))
	return out
}
