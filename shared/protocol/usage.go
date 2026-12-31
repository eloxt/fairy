package protocol

import (
	"math/big"
	"time"
)

type UsageCallType string

const (
	CallTypeChatMain        UsageCallType = "chat_main"
	CallTypeMemoryExtract   UsageCallType = "memory_extract"
	CallTypeMemorySleep     UsageCallType = "memory_sleep"
	CallTypeMemoryRewrite   UsageCallType = "memory_rewrite"
	CallTypeTopicRouting    UsageCallType = "topic_routing"
	CallTypeContextCompact  UsageCallType = "context_compact"
	CallTypeMemoryEmbedding UsageCallType = "memory_embedding"
	CallTypeScheduledRun    UsageCallType = "scheduled_run"
	CallTypeToolSearch      UsageCallType = "tool_search"
	CallTypeEmailGate       UsageCallType = "email_gate"
	CallTypeEmailTrigger    UsageCallType = "email_trigger"
)

func (c UsageCallType) IsValid() bool {
	switch c {
	case CallTypeChatMain,
		CallTypeMemoryExtract,
		CallTypeMemorySleep,
		CallTypeMemoryRewrite,
		CallTypeTopicRouting,
		CallTypeContextCompact,
		CallTypeMemoryEmbedding,
		CallTypeScheduledRun,
		CallTypeToolSearch,
		CallTypeEmailGate,
		CallTypeEmailTrigger:
		return true
	default:
		return false
	}
}

type UsageCallGroup string

const (
	CallGroupChat             UsageCallGroup = "chat"
	CallGroupBackgroundMemory UsageCallGroup = "background_memory"
	CallGroupEmbedding        UsageCallGroup = "embedding"
	CallGroupScheduled        UsageCallGroup = "scheduled"
)

func CallTypeToGroup(c UsageCallType) UsageCallGroup {
	switch c {
	case CallTypeChatMain:
		return CallGroupChat
	case CallTypeMemoryExtract, CallTypeMemorySleep, CallTypeMemoryRewrite, CallTypeTopicRouting, CallTypeContextCompact, CallTypeToolSearch, CallTypeEmailGate:
		return CallGroupBackgroundMemory
	case CallTypeMemoryEmbedding:
		return CallGroupEmbedding
	case CallTypeScheduledRun, CallTypeEmailTrigger:
		return CallGroupScheduled
	default:
		return CallGroupBackgroundMemory
	}
}

// TokenUsageSummary aggregates 4-dimensional token usage, cache hit rate, and micro-USD cost.
type TokenUsageSummary struct {
	RequestCount     int64   `json:"request_count"`
	InputTokens      int64   `json:"input_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
	CostUSDMicros    int64   `json:"cost_usd_micros"`
}

type BotUsageSummary struct {
	BotID   *string           `json:"bot_id,omitempty"`
	BotName string            `json:"bot_name"`
	Summary TokenUsageSummary `json:"summary"`
}

type UsagePeriodSummary struct {
	Total      TokenUsageSummary `json:"total"`
	ChatMain   TokenUsageSummary `json:"chat_main"`
	Background TokenUsageSummary `json:"background"`
	ByBot      []BotUsageSummary `json:"by_bot"`
}

type UserUsageResponse struct {
	Today     UsagePeriodSummary `json:"today"`
	ThisMonth UsagePeriodSummary `json:"this_month"`
	AllTime   UsagePeriodSummary `json:"all_time"`
}

type AdminUserUsageRow struct {
	UserID   string            `json:"user_id"`
	Email    string            `json:"email"`
	Nickname string            `json:"nickname"`
	Summary  TokenUsageSummary `json:"summary"`
}

type AdminModelUsageRow struct {
	ModelID   *string           `json:"model_id,omitempty"`
	Provider  string            `json:"provider"`
	ModelName string            `json:"model_name"`
	Summary   TokenUsageSummary `json:"summary"`
}

type AdminCallTypeUsageRow struct {
	CallType UsageCallType     `json:"call_type"`
	Group    UsageCallGroup    `json:"group"`
	Summary  TokenUsageSummary `json:"summary"`
}

type AdminCallGroupUsageRow struct {
	Group   UsageCallGroup    `json:"group"`
	Summary TokenUsageSummary `json:"summary"`
}

type AdminUsageResponse struct {
	From        *time.Time               `json:"from,omitempty"`
	To          *time.Time               `json:"to,omitempty"`
	Total       TokenUsageSummary        `json:"total"`
	ByCallGroup []AdminCallGroupUsageRow `json:"by_call_group"`
	ByCallType  []AdminCallTypeUsageRow  `json:"by_call_type"`
	ByUser      []AdminUserUsageRow      `json:"by_user"`
	ByModel     []AdminModelUsageRow     `json:"by_model"`
}

const tokensPerMillion = 1_000_000

// CalculateCostUSDMicros computes exact integer micro-USD cost from 4-dimensional token counts
// and per-million-token micro-USD prices using arbitrary-precision integer arithmetic
// with half-up rounding, avoiding any floating-point precision drift or int64 overflow.
func CalculateCostUSDMicros(
	inputTokens, cacheWriteTokens, cacheReadTokens, outputTokens int64,
	priceInputMicros, priceCacheWriteMicros, priceCacheReadMicros, priceOutputMicros int64,
) int64 {
	if inputTokens < 0 {
		inputTokens = 0
	}
	if cacheWriteTokens < 0 {
		cacheWriteTokens = 0
	}
	if cacheReadTokens < 0 {
		cacheReadTokens = 0
	}
	if outputTokens < 0 {
		outputTokens = 0
	}

	total := new(big.Int)
	addTerm := func(tokens, price int64) {
		if tokens <= 0 || price <= 0 {
			return
		}
		prod := new(big.Int).Mul(big.NewInt(tokens), big.NewInt(price))
		total.Add(total, prod)
	}
	addTerm(inputTokens, priceInputMicros)
	addTerm(cacheWriteTokens, priceCacheWriteMicros)
	addTerm(cacheReadTokens, priceCacheReadMicros)
	addTerm(outputTokens, priceOutputMicros)

	if total.Sign() == 0 {
		return 0
	}
	// Half-up rounding: (total + 500_000) / 1_000_000
	total.Add(total, big.NewInt(tokensPerMillion/2))
	total.Div(total, big.NewInt(tokensPerMillion))
	return total.Int64()
}

// CalculateCacheHitRate computes cache_read / (input + cache_write + cache_read).
func CalculateCacheHitRate(inputTokens, cacheWriteTokens, cacheReadTokens int64) float64 {
	denom := inputTokens + cacheWriteTokens + cacheReadTokens
	if denom <= 0 || cacheReadTokens <= 0 {
		return 0
	}
	return float64(cacheReadTokens) / float64(denom)
}
