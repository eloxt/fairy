package store

import (
	"math"
	"sort"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

const (
	rrfConstant = 60.0

	authorityPinned = 1.35
	authorityManual = 1.20
	authorityAuto   = 1.00

	actrAlpha = 0.08
	actrCap   = 1.30
)

// AuthorityWeight implements W_auth(m): Pinned (1.35) > Manual/Explicit (1.20) > Auto (1.00).
func AuthorityWeight(m Memory) float64 {
	if m.IsPinned {
		return authorityPinned
	}
	if m.Source == protocol.MemorySourceManual || m.Source == protocol.MemorySourceExplicit {
		return authorityManual
	}
	return authorityAuto
}

// RecencyDecayWeight implements four-kind differentiated exponential decay:
//
//	W_recency(m) = max(f_min, 2^(-deltaDays / H))
//
// where t_ref = max(ValidFrom, UpdatedAt) (fallback CreatedAt).
func RecencyDecayWeight(m Memory, now time.Time, historicalMode bool) float64 {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tRef := m.ValidFrom
	if m.UpdatedAt.After(tRef) {
		tRef = m.UpdatedAt
	}
	if tRef.IsZero() {
		tRef = m.CreatedAt
	}
	deltaDays := 0.0
	if !tRef.IsZero() && now.After(tRef) {
		deltaDays = now.Sub(tRef).Hours() / 24.0
	}

	var halfLife, floor float64
	if historicalMode && m.Status == protocol.MemoryStatusSuperseded {
		halfLife, floor = 365.0, 0.70
	} else {
		kind := NormalizeMemoryKind(m.MemoryKind, m.ExpiresAt)
		switch {
		case kind == MemoryKindProfile || kind == MemoryKindProcedural:
			halfLife, floor = 730.0, 0.90
		case kind == MemoryKindEpisodic || m.ExpiresAt != nil:
			halfLife, floor = 30.0, 0.45
		default:
			halfLife, floor = 180.0, 0.65
		}
	}

	decayed := math.Pow(2.0, -deltaDays/halfLife)
	if decayed < floor {
		return floor
	}
	return decayed
}

// AccessFrequencyWeight implements bounded ACT-R heuristic reinforcement:
//
//	W_freq(m) = min(1.30, 1.0 + 0.08 * ln(1 + max(0, access_count)))
func AccessFrequencyWeight(accessCount int) float64 {
	if accessCount <= 0 {
		return 1.0
	}
	w := 1.0 + actrAlpha*math.Log(1.0+float64(accessCount))
	if w > actrCap {
		return actrCap
	}
	return w
}

// ComputeCognitiveMemoryScore computes the unified V2.8 cognitive reranking score:
//
//	Score(m) = RRF(m) * W_auth(m) * W_recency(m) * W_freq(m)
func ComputeCognitiveMemoryScore(rrf float64, m Memory, now time.Time, historicalMode bool) float64 {
	if rrf <= 0 {
		return 0
	}
	return rrf * AuthorityWeight(m) * RecencyDecayWeight(m, now, historicalMode) * AccessFrequencyWeight(m.AccessCount)
}

// ComputeTopicSegmentScore applies mild recency decay (H=180d, floor=0.70) to topic segment RRF scores.
func ComputeTopicSegmentScore(rrf float64, seg TopicSegment, now time.Time) float64 {
	if rrf <= 0 {
		return 0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tRef := seg.UpdatedAt
	if tRef.IsZero() {
		tRef = seg.CreatedAt
	}
	deltaDays := 0.0
	if !tRef.IsZero() && now.After(tRef) {
		deltaDays = now.Sub(tRef).Hours() / 24.0
	}
	w := math.Pow(2.0, -deltaDays/180.0)
	if w < 0.70 {
		w = 0.70
	}
	return rrf * w
}

// SortScoredMemories orders scored memories deterministically by Score DESC,
// breaking ties (< 1e-12) by UpdatedAt DESC then ID ASC.
func SortScoredMemories(items []ScoredMemory) {
	sort.Slice(items, func(i, j int) bool {
		diff := items[i].Score - items[j].Score
		if math.Abs(diff) > 1e-12 {
			return diff > 0
		}
		if !items[i].Memory.UpdatedAt.Equal(items[j].Memory.UpdatedAt) {
			return items[i].Memory.UpdatedAt.After(items[j].Memory.UpdatedAt)
		}
		return items[i].Memory.ID < items[j].Memory.ID
	})
}

func candidateLimitForTopK(topK int) int {
	cand := topK * 4
	if cand < 24 {
		cand = 24
	}
	if cand > 120 {
		cand = 120
	}
	return cand
}
