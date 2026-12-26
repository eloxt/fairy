package store

import (
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// Server-local V2.5-A protocol constants (exact wire parity with docs/arch/v2.5.md §3.2
// without mutating shared/).
const (
	ScheduleRunStatusSilentNoOutput protocol.ScheduleRunStatus = "silent_no_output"

	CallTypeMemorySleep protocol.UsageCallType = "memory_sleep"

	SyncEntityScheduledSend protocol.SyncEntityType = "scheduled_send"

	UserEventScheduledSendUpdated protocol.UserEventType = "scheduled_send_updated"

	MemoryActionSleepArchive protocol.MemoryRevisionAction = "sleep_archive"
	MemoryActionSleepMerge   protocol.MemoryRevisionAction = "sleep_merge"

	MemoryActorSleepConsolidator protocol.MemoryRevisionActor = "sleep_consolidator"
)

// Archived reasons for cold-archived memories.
const (
	MemoryArchivedReasonExactDup        = "exact_dup"
	MemoryArchivedReasonExpired         = "expired"
	MemoryArchivedReasonSimilarityMerge = "similarity_merge"
	MemoryArchivedReasonLLMSynthesis    = "llm_synthesis"
	MemoryArchivedReasonBudgetEvict     = "budget_evict"
)

// Last check status values for proactive schedules.
const (
	ScheduleLastCheckNormal  = "normal"
	ScheduleLastCheckAlerted = "alerted"
	ScheduleLastCheckFailed  = "failed"
)

// TimeClueDTO captures a frozen relative/absolute time reference extracted from a user message.
type TimeClueDTO struct {
	Raw    string `json:"raw"`
	Start  string `json:"start"`
	End    string `json:"end"`
	Time   string `json:"time,omitempty"`
	Offset int    `json:"offset"`
}

// MemorySleepPolicyConfig configures nightly multi-tenant memory sleep consolidation.
type MemorySleepPolicyConfig struct {
	Enabled                  bool    `json:"enabled"`
	DailyTime                string  `json:"daily_time"`
	TemporaryGraceDays       int     `json:"temporary_grace_days"`
	SimilarityMergeThreshold float64 `json:"similarity_merge_threshold"`
	LLMMergeLow              float64 `json:"llm_merge_low"`
	LLMBatchSize             int     `json:"llm_batch_size"`
	MaxClusterSize           int     `json:"max_cluster_size"`
	MaxLLMCallsPerUserRun    int     `json:"max_llm_calls_per_user_run"`
	MaxUsersPerTick          int     `json:"max_users_per_tick"`
	ConsecutiveFailBackoff   int     `json:"consecutive_fail_backoff"`
}

func DefaultMemorySleepPolicy() MemorySleepPolicyConfig {
	return MemorySleepPolicyConfig{
		Enabled:                  true,
		DailyTime:                "03:00",
		TemporaryGraceDays:       7,
		SimilarityMergeThreshold: 0.95,
		LLMMergeLow:              0.75,
		LLMBatchSize:             20,
		MaxClusterSize:           50,
		MaxLLMCallsPerUserRun:    10,
		MaxUsersPerTick:          20,
		ConsecutiveFailBackoff:   3,
	}
}

// MemorySleepOverviewDTO summarizes recent memory sleep consolidation status for Admin UI.
type MemorySleepOverviewDTO struct {
	LastRunAt         *time.Time `json:"last_run_at,omitempty"`
	LastStatus        string     `json:"last_status"`
	CompletedUsers24h int        `json:"completed_users_24h"`
	FailedUsers24h    int        `json:"failed_users_24h"`
}

type MemorySleepRunTrigger string

const (
	MemorySleepTriggerScheduled MemorySleepRunTrigger = "scheduled"
	MemorySleepTriggerManual    MemorySleepRunTrigger = "manual"
)

type MemorySleepRunStatus string

const (
	MemorySleepStatusRunning   MemorySleepRunStatus = "running"
	MemorySleepStatusCompleted MemorySleepRunStatus = "completed"
	MemorySleepStatusFailed    MemorySleepRunStatus = "failed"
	MemorySleepStatusCancelled MemorySleepRunStatus = "cancelled"
)

type MemorySleepRun struct {
	ID                 string                `json:"id"`
	UserID             string                `json:"user_id"`
	RunDate            string                `json:"run_date"` // YYYY-MM-DD in user's local timezone
	Timezone           string                `json:"timezone"`
	Trigger            MemorySleepRunTrigger `json:"trigger"`
	Status             MemorySleepRunStatus  `json:"status"`
	ExaminedCount      int                   `json:"examined_count"`
	ArchivedExact      int                   `json:"archived_exact"`
	ArchivedExpired    int                   `json:"archived_expired"`
	ArchivedSimilarity int                   `json:"archived_similarity"`
	ArchivedLLM        int                   `json:"archived_llm"`
	SynthesizedCount   int                   `json:"synthesized_count"`
	LLMCalls           int                   `json:"llm_calls"`
	InputTokens        int                   `json:"input_tokens"`
	OutputTokens       int                   `json:"output_tokens"`
	CostUSDMicros      int64                 `json:"cost_usd_micros"`
	ErrorMessage       string                `json:"error_message,omitempty"`
	StartedAt          time.Time             `json:"started_at"`
	HeartbeatAt        time.Time             `json:"heartbeat_at"`
	FinishedAt         *time.Time            `json:"finished_at,omitempty"`
	CreatedAt          time.Time             `json:"created_at"`
}

type ScheduledSendStatus string

const (
	ScheduledSendStatusPending     ScheduledSendStatus = "pending"
	ScheduledSendStatusHolding     ScheduledSendStatus = "holding"
	ScheduledSendStatusDispatching ScheduledSendStatus = "dispatching"
	ScheduledSendStatusSent        ScheduledSendStatus = "sent"
	ScheduledSendStatusCanceled    ScheduledSendStatus = "canceled"
	ScheduledSendStatusFailed      ScheduledSendStatus = "failed"
)

type ScheduledSendSource string

const (
	ScheduledSendSourceManual          ScheduledSendSource = "manual"
	ScheduledSendSourceRateLimitResume ScheduledSendSource = "rate_limit_resume"
)

type BotScheduledSend struct {
	ID            string
	UserID        string
	BotID         string
	Content       string
	SendAt        time.Time
	Status        ScheduledSendStatus
	Source        ScheduledSendSource
	Attempts      int
	NextRetryAt   *time.Time
	SentMessageID *string
	LastError     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type ScheduledSendDTO struct {
	ID          string              `json:"id"`
	BotID       string              `json:"bot_id"`
	Content     string              `json:"content"`
	SendAt      time.Time           `json:"send_at"`
	Status      ScheduledSendStatus `json:"status"`
	Source      ScheduledSendSource `json:"source"`
	Attempts    int                 `json:"attempts"`
	NextRetryAt *time.Time          `json:"next_retry_at,omitempty"`
	LastError   string              `json:"last_error,omitempty"`
	CreatedAt   time.Time           `json:"created_at"`
	UpdatedAt   time.Time           `json:"updated_at"`
}

func (s BotScheduledSend) ToDTO() ScheduledSendDTO {
	var nextRetry *time.Time
	if s.NextRetryAt != nil {
		t := s.NextRetryAt.UTC()
		nextRetry = &t
	}
	return ScheduledSendDTO{
		ID:          s.ID,
		BotID:       s.BotID,
		Content:     s.Content,
		SendAt:      s.SendAt.UTC(),
		Status:      s.Status,
		Source:      s.Source,
		Attempts:    s.Attempts,
		NextRetryAt: nextRetry,
		LastError:   s.LastError,
		CreatedAt:   s.CreatedAt.UTC(),
		UpdatedAt:   s.UpdatedAt.UTC(),
	}
}

// V2.5-A Wire DTOs extending shared/protocol structs with additive JSON fields.

type ScheduleDTOV25 struct {
	protocol.ScheduleDTO
	SilentIfNoChange bool       `json:"silent_if_no_change"`
	LastCheckStatus  string     `json:"last_check_status,omitempty"`
	LastCheckedAt    *time.Time `json:"last_checked_at,omitempty"`
}

func (s Schedule) ToDTOV25() ScheduleDTOV25 {
	var lastChecked *time.Time
	if s.LastCheckedAt != nil {
		t := s.LastCheckedAt.UTC()
		lastChecked = &t
	}
	return ScheduleDTOV25{
		ScheduleDTO:      s.ToDTO(),
		SilentIfNoChange: s.SilentIfNoChange,
		LastCheckStatus:  s.LastCheckStatus,
		LastCheckedAt:    lastChecked,
	}
}

type ScheduleUpdatedEventDataV25 struct {
	Schedule ScheduleDTOV25 `json:"schedule"`
}

type RunFinishedEventDataV25 struct {
	protocol.RunFinishedEventData
	NotificationSummary string `json:"notification_summary,omitempty"`
}

type SSEErrorPayloadV25 struct {
	protocol.SSEErrorPayload
	RateLimited  bool       `json:"rate_limited,omitempty"`
	RetryAfterAt *time.Time `json:"retry_after_at,omitempty"`
}

type ScheduledSendUpdatedEventData struct {
	BotID         string            `json:"bot_id"`
	ScheduledSend *ScheduledSendDTO `json:"scheduled_send"`
}

type SyncBootstrapResponseV25 struct {
	protocol.SyncBootstrapResponse
	ScheduledSends []ScheduledSendDTO `json:"scheduled_sends"`
}

type SystemSettingsDTOV25 struct {
	protocol.SystemSettingsDTO
	MemorySleep       MemorySleepPolicyConfig `json:"memory_sleep"`
	MemorySleepStatus *MemorySleepOverviewDTO `json:"memory_sleep_status,omitempty"`
}

type MemoryDTOV25 struct {
	protocol.MemoryDTO
	ArchivedReason string  `json:"archived_reason,omitempty"`
	MergedIntoID   *string `json:"merged_into_id,omitempty"`
	SleepRunID     *string `json:"sleep_run_id,omitempty"`
}

func (m Memory) ToDTOV25() MemoryDTOV25 {
	return MemoryDTOV25{
		MemoryDTO:      m.ToDTO(),
		ArchivedReason: m.ArchivedReason,
		MergedIntoID:   m.MergedIntoID,
		SleepRunID:     m.SleepRunID,
	}
}

type MemoryRevisionDTOV25 struct {
	protocol.MemoryRevisionDTO
	BatchID *string `json:"batch_id,omitempty"`
}

func (r MemoryRevision) ToDTOV25() MemoryRevisionDTOV25 {
	return MemoryRevisionDTOV25{
		MemoryRevisionDTO: r.ToDTO(),
		BatchID:           r.BatchID,
	}
}
