package store

import (
	"bytes"
	"encoding/json"
	"math"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// V2.9 idle topic routing settings key, usage call type, and background job kind.
const (
	SettingKeyIdleTopicRoutingPolicy = "idle_topic_routing_policy"

	CallTypeTopicRouting = protocol.UsageCallType("topic_routing")

	JobKindTopicPreheat = BGJobKind("topic_preheat")
)

// IdleTopicRoutingPolicyConfig mirrors system_settings['idle_topic_routing_policy']
// seeded in migration 0017_v29_idle_topic_routing.sql and extended in 0022_v215_decision_api.sql.
type IdleTopicRoutingPolicyConfig struct {
	Enabled                  bool    `json:"enabled"`
	IdleMinutes              int     `json:"idle_minutes"`
	LongIdleHours            int     `json:"long_idle_hours"`
	MinTurns                 int     `json:"min_turns"`
	MinTokens                int     `json:"min_tokens"`
	TimeoutMs                int     `json:"timeout_ms"`
	CircuitFailures          int     `json:"circuit_failures"`
	CircuitCooldownMinutes   int     `json:"circuit_cooldown_minutes"`
	PreheatIdleMinutes       int     `json:"preheat_idle_minutes"`
	CarryoverMaxTokens       int     `json:"carryover_max_tokens"`
	DecisionRelatedThreshold float64 `json:"decision_related_threshold"`
}

// DefaultIdleTopicRoutingPolicy returns the canonical V2.9/V2.15 default policy.
func DefaultIdleTopicRoutingPolicy() IdleTopicRoutingPolicyConfig {
	return IdleTopicRoutingPolicyConfig{
		Enabled:                  true,
		IdleMinutes:              30,
		LongIdleHours:            24,
		MinTurns:                 4,
		MinTokens:                2000,
		TimeoutMs:                1000,
		CircuitFailures:          3,
		CircuitCooldownMinutes:   30,
		PreheatIdleMinutes:       10,
		CarryoverMaxTokens:       300,
		DecisionRelatedThreshold: 0.70,
	}
}

// ParseIdleTopicRoutingPolicy overlays raw JSON on top of DefaultIdleTopicRoutingPolicy
// so omitted fields preserve their defaults, then clamps every numeric field into its
// valid runtime bounds and enforces cross-field invariants:
//   - long_idle_hours * 60 > idle_minutes
//   - preheat_idle_minutes < idle_minutes
func ParseIdleTopicRoutingPolicy(raw json.RawMessage) IdleTopicRoutingPolicyConfig {
	cfg := DefaultIdleTopicRoutingPolicy()
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &cfg); err != nil {
			cfg = DefaultIdleTopicRoutingPolicy()
		}
	}
	return NormalizeIdleTopicRoutingPolicy(cfg)
}

// NormalizeIdleTopicRoutingPolicy clamps an IdleTopicRoutingPolicyConfig to its safe
// runtime bounds and enforces cross-field ordering constraints.
func NormalizeIdleTopicRoutingPolicy(cfg IdleTopicRoutingPolicyConfig) IdleTopicRoutingPolicyConfig {
	cfg.IdleMinutes = clampInt(cfg.IdleMinutes, 5, 1440)
	cfg.LongIdleHours = clampInt(cfg.LongIdleHours, 1, 720)
	if cfg.LongIdleHours*60 <= cfg.IdleMinutes {
		cfg.LongIdleHours = (cfg.IdleMinutes / 60) + 1
		if cfg.LongIdleHours > 720 {
			cfg.LongIdleHours = 720
		}
	}

	cfg.MinTurns = clampInt(cfg.MinTurns, 1, 100)
	cfg.MinTokens = clampInt(cfg.MinTokens, 200, 100000)
	cfg.TimeoutMs = clampInt(cfg.TimeoutMs, 300, 3000)
	cfg.CircuitFailures = clampInt(cfg.CircuitFailures, 1, 20)
	cfg.CircuitCooldownMinutes = clampInt(cfg.CircuitCooldownMinutes, 1, 240)

	cfg.PreheatIdleMinutes = clampInt(cfg.PreheatIdleMinutes, 3, 60)
	if cfg.PreheatIdleMinutes >= cfg.IdleMinutes {
		cfg.PreheatIdleMinutes = cfg.IdleMinutes - 1
	}

	cfg.CarryoverMaxTokens = clampInt(cfg.CarryoverMaxTokens, 100, 600)
	if math.IsNaN(cfg.DecisionRelatedThreshold) || math.IsInf(cfg.DecisionRelatedThreshold, 0) || cfg.DecisionRelatedThreshold <= 0 {
		cfg.DecisionRelatedThreshold = 0.70
	} else {
		cfg.DecisionRelatedThreshold = clampFloat64(cfg.DecisionRelatedThreshold, 0.10, 0.90)
	}
	return cfg
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampFloat64(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// SwitchTopicSegmentInput defines the atomic soft-switch transition that closes
// ExpectedOpenSegID and creates a fresh open topic segment in a single transaction.
type SwitchTopicSegmentInput struct {
	UserID             string
	BotID              string
	ExpectedOpenSegID  string
	ClosedEndSeq       int64
	NewSegmentID       string
	NewStartSeq        int64
	UserMessageID      string
	CarryoverSummary   string
	ProceduralSnapshot string
	RoutingMeta        json.RawMessage
	Now                time.Time
}

func normalizeRoutingMetaJSON(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`{}`)
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return json.RawMessage(`{}`)
	}
	out := make(json.RawMessage, len(trimmed))
	copy(out, trimmed)
	return out
}
