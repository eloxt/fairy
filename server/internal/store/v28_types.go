package store

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// MemoryKind represents the internal four-kind cognitive stratification introduced in V2.8.
// It is strictly internal to the server and NEVER exposed in ordinary user MemoryDTOs.
type MemoryKind string

const (
	MemoryKindProfile    MemoryKind = "profile"
	MemoryKindProcedural MemoryKind = "procedural"
	MemoryKindSemantic   MemoryKind = "semantic"
	MemoryKindEpisodic   MemoryKind = "episodic"
)

func (k MemoryKind) IsValid() bool {
	switch k {
	case MemoryKindProfile, MemoryKindProcedural, MemoryKindSemantic, MemoryKindEpisodic:
		return true
	default:
		return false
	}
}

// NormalizeMemoryKind coerces raw kind strings to a valid MemoryKind, falling back
// to episodic when expiresAt != nil and semantic otherwise.
func NormalizeMemoryKind(raw MemoryKind, expiresAt *time.Time) MemoryKind {
	trimmed := MemoryKind(strings.ToLower(strings.TrimSpace(string(raw))))
	if trimmed.IsValid() {
		return trimmed
	}
	if expiresAt != nil {
		return MemoryKindEpisodic
	}
	return MemoryKindSemantic
}

// V2.8 Memory v3 action, archived_reason, usage call type, and bg_job constants.
const (
	MemoryActionSupersede protocol.MemoryRevisionAction = "supersede"
	MemoryActionComplete  protocol.MemoryRevisionAction = "complete"
	MemoryActionCancel    protocol.MemoryRevisionAction = "cancel"

	MemoryArchivedReasonCompleted  = "completed"
	MemoryArchivedReasonCanceled   = "canceled"
	MemoryArchivedReasonSuperseded = "superseded"

	CallTypeMemoryRewrite protocol.UsageCallType = "memory_rewrite"

	JobKindSearchTokensBackfill BGJobKind = "search_tokens_backfill"
)

// MemoryV3PolicyConfig mirrors system_settings['memory_v3_policy'] seeded in migration 0016
// and extended with recall_light_gate_enabled in migration 0021 (V2.14).
type MemoryV3PolicyConfig struct {
	ProceduralMaxCount         int  `json:"procedural_max_count"`
	ProceduralMaxTokens        int  `json:"procedural_max_tokens"`
	QueryRewriteEnabled        bool `json:"query_rewrite_enabled"`
	QueryRewriteTimeoutMs      int  `json:"query_rewrite_timeout_ms"`
	QueryRewriteCBThreshold    int  `json:"query_rewrite_cb_threshold"`
	QueryRewriteCBCooldownMins int  `json:"query_rewrite_cb_cooldown_minutes"`
	QueryRewriteFallbackToMain bool `json:"query_rewrite_fallback_to_main"`
	BackfillBatchSize          int  `json:"backfill_batch_size"`
	RecallLightGateEnabled     bool `json:"recall_light_gate_enabled"`
}

func DefaultMemoryV3Policy() MemoryV3PolicyConfig {
	return MemoryV3PolicyConfig{
		ProceduralMaxCount:         15,
		ProceduralMaxTokens:        600,
		QueryRewriteEnabled:        true,
		QueryRewriteTimeoutMs:      1500,
		QueryRewriteCBThreshold:    3,
		QueryRewriteCBCooldownMins: 30,
		QueryRewriteFallbackToMain: false,
		BackfillBatchSize:          200,
		RecallLightGateEnabled:     true,
	}
}

// ParseMemoryV3Policy unmarshals raw JSON onto DefaultMemoryV3Policy() so that omitted
// boolean keys (such as recall_light_gate_enabled on legacy rows) preserve their safe
// default (true), while an explicit JSON false override is honored faithfully.
func ParseMemoryV3Policy(raw []byte) MemoryV3PolicyConfig {
	cfg := DefaultMemoryV3Policy()
	if len(raw) == 0 {
		return cfg
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return DefaultMemoryV3Policy()
	}
	if cfg.ProceduralMaxCount <= 0 {
		cfg.ProceduralMaxCount = 15
	}
	if cfg.ProceduralMaxTokens <= 0 {
		cfg.ProceduralMaxTokens = 600
	}
	if cfg.QueryRewriteTimeoutMs <= 0 {
		cfg.QueryRewriteTimeoutMs = 1500
	}
	if cfg.QueryRewriteCBThreshold <= 0 {
		cfg.QueryRewriteCBThreshold = 3
	}
	if cfg.QueryRewriteCBCooldownMins <= 0 {
		cfg.QueryRewriteCBCooldownMins = 30
	}
	if cfg.BackfillBatchSize <= 0 {
		cfg.BackfillBatchSize = 200
	}
	return cfg
}

// MemoryExtractHealthRecord is persisted in system_settings['memory_extract_health']
// so multi-replica deployments share a consistent sanitized view of memory extraction health.
type MemoryExtractHealthRecord struct {
	ConsecutiveFailures int        `json:"consecutive_failures"`
	LastErrorCategory   string     `json:"last_error_category,omitempty"`
	LastErrorSummary    string     `json:"last_error_summary,omitempty"`
	LastSuccessAt       *time.Time `json:"last_success_at,omitempty"`
	LastFailureAt       *time.Time `json:"last_failure_at,omitempty"`
}

// ToDTO converts the persisted record to the Admin System UI contract locked by D6:
//   - consecutive_failures >= 3 -> "degraded"
//   - else if last_success_at != nil -> "ok"
//   - else -> "empty" (including 0 runs or 1-2 transient failures before any success)
func (r MemoryExtractHealthRecord) ToDTO() protocol.MemoryExtractHealthDTO {
	var lastSuccess, lastFailure *time.Time
	if r.LastSuccessAt != nil && !r.LastSuccessAt.IsZero() {
		t := r.LastSuccessAt.UTC()
		lastSuccess = &t
	}
	if r.LastFailureAt != nil && !r.LastFailureAt.IsZero() {
		t := r.LastFailureAt.UTC()
		lastFailure = &t
	}

	status := protocol.MemoryExtractHealthEmpty
	if r.ConsecutiveFailures >= 3 {
		status = protocol.MemoryExtractHealthDegraded
	} else if lastSuccess != nil {
		status = protocol.MemoryExtractHealthOK
	}

	summary := ""
	if status == protocol.MemoryExtractHealthDegraded {
		summary = strings.TrimSpace(r.LastErrorSummary)
	}

	return protocol.MemoryExtractHealthDTO{
		Status:              status,
		ConsecutiveFailures: r.ConsecutiveFailures,
		LastSuccessAt:       lastSuccess,
		LastFailureAt:       lastFailure,
		LastErrorSummary:    summary,
	}
}

// MemorySearchOptions configures V2.8 hybrid cognitive memory retrieval across both stores.
type MemorySearchOptions struct {
	UserID         string
	BotID          *string
	Scope          protocol.MemoryScope  // all | global | bot
	Tiers          []protocol.MemoryTier // empty => defaults to [MemoryTierCold]
	Query          string
	QueryVec       []float32
	IncludeHistory bool // false = Mode A (active & valid_until IS NULL); true = Mode B (active + superseded)
	Now            time.Time
	TopK           int
}

// SupersedeMemoryInput defines an atomic bi-temporal fact evolution transition.
type SupersedeMemoryInput struct {
	UserID          string
	TargetMemoryID  string
	ExpectedVersion int // <= 0 skips optimistic version guard
	NewMemory       Memory
	EffectiveAt     time.Time
}

// SupersedeMemoryResult returns before/after snapshots of the superseded memory and the newly created version.
type SupersedeMemoryResult struct {
	OldBefore Memory
	OldAfter  Memory
	NewMemory Memory
}
