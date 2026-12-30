package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/shared/protocol"
)

// --- Fairy V2.5-A Wire-Compatible Protocol Constants & Extension DTOs ---
// Defined standalone under desktop/model so desktop compiles cleanly against baseline
// shared/protocol while remaining 100% wire-compatible with docs/arch/v2.5.md §3.

type ScheduleCheckStatus string

const (
	ScheduleCheckStatusNone    ScheduleCheckStatus = ""
	ScheduleCheckStatusNormal  ScheduleCheckStatus = "normal"
	ScheduleCheckStatusAlerted ScheduleCheckStatus = "alerted"
	ScheduleCheckStatusFailed  ScheduleCheckStatus = "failed"
)

const (
	ScheduleRunStatusSilentNoOutput protocol.ScheduleRunStatus    = "silent_no_output"
	UserEventScheduledSendUpdated   protocol.UserEventType        = "scheduled_send_updated"
	SyncEntityScheduledSend         protocol.SyncEntityType       = "scheduled_send"
	MemoryActionSleepArchive        protocol.MemoryRevisionAction = "sleep_archive"
	MemoryActionSleepMerge          protocol.MemoryRevisionAction = "sleep_merge"
	MemoryActorSleepConsolidator    protocol.MemoryRevisionActor  = "sleep_consolidator"
)

// ScheduleV25Meta captures V2.5-A fields carried on ScheduleDTO wire payloads.
type ScheduleV25Meta struct {
	SilentIfNoChange bool                `json:"silent_if_no_change"`
	LastCheckStatus  ScheduleCheckStatus `json:"last_check_status,omitempty"`
	LastCheckedAt    *time.Time          `json:"last_checked_at,omitempty"`
}

func CloneScheduleV25Meta(m ScheduleV25Meta) ScheduleV25Meta {
	cp := m
	if m.LastCheckedAt != nil {
		t := *m.LastCheckedAt
		cp.LastCheckedAt = &t
	}
	return cp
}

func CloneScheduleMetaMap(src map[string]ScheduleV25Meta) map[string]ScheduleV25Meta {
	if len(src) == 0 {
		return map[string]ScheduleV25Meta{}
	}
	out := make(map[string]ScheduleV25Meta, len(src))
	for k, v := range src {
		out[k] = CloneScheduleV25Meta(v)
	}
	return out
}

// FormatScheduleLastCheckLine formats the V5.2 secondary line on silent-enabled schedule cards.
// Returns "" when silent_if_no_change is false or the schedule has not been checked yet.
func FormatScheduleLastCheckLine(meta ScheduleV25Meta, tzName string, now time.Time) string {
	if !meta.SilentIfNoChange || meta.LastCheckedAt == nil || meta.LastCheckedAt.IsZero() {
		return ""
	}
	loc := LoadLocationOrLocal(tzName)
	ts := FormatLocalTriggerTime(*meta.LastCheckedAt, loc, now)
	if ts == "" {
		return ""
	}
	var statusLabel string
	switch meta.LastCheckStatus {
	case ScheduleCheckStatusAlerted:
		statusLabel = T("sched.check_status.reminded")
	case ScheduleCheckStatusFailed:
		statusLabel = T("sched.check_status.error")
	default:
		statusLabel = T("sched.check_status.idle")
	}
	return Tf("sched.last_check", statusLabel, ts)
}

// ScheduledSendStatus mirrors docs/arch/v2.5.md §3.3 scheduled_sends lifecycle.
type ScheduledSendStatus string

const (
	ScheduledSendStatusPending  ScheduledSendStatus = "pending"
	ScheduledSendStatusHolding  ScheduledSendStatus = "holding"
	ScheduledSendStatusSent     ScheduledSendStatus = "sent"
	ScheduledSendStatusCanceled ScheduledSendStatus = "canceled"
	ScheduledSendStatusFailed   ScheduledSendStatus = "failed"
)

// ScheduledSendDTO matches GET/PUT /v1/bots/{id}/scheduled-send and sync payloads.
type ScheduledSendDTO struct {
	ID            string              `json:"id"`
	UserID        string              `json:"user_id"`
	BotID         string              `json:"bot_id"`
	Content       string              `json:"content"`
	SendAt        time.Time           `json:"send_at"`
	Status        ScheduledSendStatus `json:"status"`
	Source        string              `json:"source"`
	Attempts      int                 `json:"attempts"`
	NextRetryAt   *time.Time          `json:"next_retry_at,omitempty"`
	SentMessageID *string             `json:"sent_message_id,omitempty"`
	LastError     string              `json:"last_error,omitempty"`
	CreatedAt     time.Time           `json:"created_at"`
	UpdatedAt     time.Time           `json:"updated_at"`
}

// IsActive reports whether this scheduled send should be shown in the composer strip.
func (s ScheduledSendDTO) IsActive() bool {
	if strings.TrimSpace(s.ID) == "" || strings.TrimSpace(s.BotID) == "" {
		return false
	}
	switch s.Status {
	case "", ScheduledSendStatusPending, ScheduledSendStatusHolding:
		return true
	default:
		return false
	}
}

func CloneScheduledSendDTO(s ScheduledSendDTO) ScheduledSendDTO {
	cp := s
	if s.NextRetryAt != nil {
		t := *s.NextRetryAt
		cp.NextRetryAt = &t
	}
	if s.SentMessageID != nil {
		id := *s.SentMessageID
		cp.SentMessageID = &id
	}
	return cp
}

func CloneScheduledSendMap(src map[string]ScheduledSendDTO) map[string]ScheduledSendDTO {
	if len(src) == 0 {
		return map[string]ScheduledSendDTO{}
	}
	out := make(map[string]ScheduledSendDTO, len(src))
	for k, v := range src {
		out[k] = CloneScheduledSendDTO(v)
	}
	return out
}

// UpsertScheduledSendRequest matches PUT /v1/bots/{id}/scheduled-send.
type UpsertScheduledSendRequest struct {
	Content string    `json:"content"`
	SendAt  time.Time `json:"send_at"`
	Source  string    `json:"source,omitempty"`
}

// GetScheduledSendResponse matches GET /v1/bots/{id}/scheduled-send {"data": {"scheduled_send": ...}}.
type GetScheduledSendResponse struct {
	ScheduledSend *ScheduledSendDTO `json:"scheduled_send"`
}

// ScheduledSendUpdatedEventData matches SSE event "scheduled_send_updated".
type ScheduledSendUpdatedEventData struct {
	BotID         string            `json:"bot_id"`
	ScheduledSend *ScheduledSendDTO `json:"scheduled_send"`
}

// FormatScheduledSendStripText formats the V5.2 single-line strip copy above the composer.
func FormatScheduledSendStripText(ss ScheduledSendDTO, loc *time.Location, now time.Time) string {
	if loc == nil {
		loc = time.Local
	}
	var timeStr string
	if !ss.SendAt.IsZero() {
		lt := ss.SendAt.In(loc)
		ln := now.In(loc)
		if lt.Year() == ln.Year() && lt.YearDay() == ln.YearDay() {
			timeStr = lt.Format("15:04")
		} else {
			timeStr = FormatLocalTriggerTime(ss.SendAt, loc, now)
		}
	}
	preview := strings.Join(strings.Fields(strings.TrimSpace(ss.Content)), " ")
	if preview == "" {
		preview = T("sched.autosend_default_msg")
	}
	preview = truncateRunes(preview, 24)
	if timeStr == "" {
		return Tf("sched.autosend_soon", preview)
	}
	return Tf("sched.autosend_at", timeStr, preview)
}

// RateLimitFailureInfo tracks a rate-limited user message so the chat timeline can offer
// one-click auto-resume via PUT /v1/bots/{id}/scheduled-send.
type RateLimitFailureInfo struct {
	BotID        string
	UserMsgID    string
	RetryAfterAt *time.Time
	Message      string
	RecordedAt   time.Time
}

func CloneRateLimitFailureMap(src map[string]RateLimitFailureInfo) map[string]RateLimitFailureInfo {
	if len(src) == 0 {
		return map[string]RateLimitFailureInfo{}
	}
	out := make(map[string]RateLimitFailureInfo, len(src))
	for k, v := range src {
		cp := v
		if v.RetryAfterAt != nil {
			t := *v.RetryAfterAt
			cp.RetryAfterAt = &t
		}
		out[k] = cp
	}
	return out
}

// SSEErrorRateLimitMeta extracts V2.5-A rate-limit fields from SSEEventError data.
type SSEErrorRateLimitMeta struct {
	RateLimited  bool       `json:"rate_limited,omitempty"`
	RetryAfterAt *time.Time `json:"retry_after_at,omitempty"`
}

// FormatRateLimitResumeButtonLabel computes the V5.2 auto-resume pill copy and target send time.
func FormatRateLimitResumeButtonLabel(info RateLimitFailureInfo, loc *time.Location, now time.Time) (label string, targetTime time.Time) {
	if loc == nil {
		loc = time.Local
	}
	if info.RetryAfterAt != nil && !info.RetryAfterAt.IsZero() && info.RetryAfterAt.After(now) {
		target := info.RetryAfterAt.UTC()
		lt := target.In(loc)
		ln := now.In(loc)
		if lt.Year() == ln.Year() && lt.YearDay() == ln.YearDay() {
			return Tf("sched.autosend_chip_time", lt.Format("15:04")), target
		}
		return Tf("sched.autosend_chip_time", FormatLocalTriggerTime(target, loc, now)), target
	}
	return T("sched.autosend_chip_10m"), now.Add(10 * time.Minute).UTC()
}

// RunFinishedV25Meta extracts V2.5-A notification_summary from SSE UserEventRunFinished.
type RunFinishedV25Meta struct {
	NotificationSummary string `json:"notification_summary,omitempty"`
}

// MemoryV25Meta captures V2.5-A sleep consolidation metadata on MemoryDTO wire payloads.
type MemoryV25Meta struct {
	ArchivedReason string  `json:"archived_reason,omitempty"`
	MergedIntoID   *string `json:"merged_into_id,omitempty"`
	SleepRunID     *string `json:"sleep_run_id,omitempty"`
}

func CloneMemoryV25Meta(m MemoryV25Meta) MemoryV25Meta {
	cp := m
	if m.MergedIntoID != nil {
		id := *m.MergedIntoID
		cp.MergedIntoID = &id
	}
	if m.SleepRunID != nil {
		id := *m.SleepRunID
		cp.SleepRunID = &id
	}
	return cp
}

// FormatArchivedReasonLabel converts internal archive reason codes into natural Chinese.
func FormatArchivedReasonLabel(reason string) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "":
		return ""
	case "exact_dup":
		return T("mem.archived.deduped")
	case "expired", "ttl_expired", "sleep_expired":
		return T("mem.archived.expired")
	case "similarity_merge", "llm_synthesis", "sleep_merge", "sleep_merged", "merged", "deduplicated":
		return T("mem.archived.merged")
	case "sleep_archive", "sleep_archived", "stale", "sleep_stale", "inactive":
		return T("mem.archived.nightly")
	case "budget_evict", "budget_evicted", "capacity", "overflow":
		return T("mem.archived.evicted")
	default:
		// Never surface raw ASCII internal reason codes (single-word or snake_case).
		hasNonASCII := false
		for _, r := range reason {
			if r > 0x7f {
				hasNonASCII = true
				break
			}
		}
		if !hasNonASCII {
			return T("mem.archived.default")
		}
		return strings.TrimSpace(reason)
	}
}

// MemoryRevisionV25Meta captures V2.5-A batch_id metadata on MemoryRevisionDTO wire payloads.
type MemoryRevisionV25Meta struct {
	BatchID *string `json:"batch_id,omitempty"`
}

// MemorySleepPolicyConfig mirrors docs/arch/v2.5.md §3.1 & server/internal/store/v25a_types.go.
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

// MemorySleepRunDTO matches GET /v1/memories/sleep/runs and POST /v1/memories/sleep/run.
type MemorySleepRunDTO struct {
	ID                 string                `json:"id"`
	UserID             string                `json:"user_id"`
	RunDate            string                `json:"run_date"`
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

// ListMemorySleepRunsResponse matches GET /v1/memories/sleep/runs {"data": {"runs": [...]}}.
type ListMemorySleepRunsResponse struct {
	Runs []MemorySleepRunDTO `json:"runs"`
}

// MemorySleepOverviewDTO mirrors docs/arch/v2.5.md §3.6 memory_sleep_status overview.
type MemorySleepOverviewDTO struct {
	LastRunAt         *time.Time `json:"last_run_at,omitempty"`
	LastStatus        string     `json:"last_status"` // "healthy" | "degraded" | "idle"
	CompletedUsers24h int        `json:"completed_users_24h"`
	FailedUsers24h    int        `json:"failed_users_24h"`
}

// SystemSettingsV25Meta captures V2.5-A memory sleep fields on GET/PATCH /v1/admin/settings.
type SystemSettingsV25Meta struct {
	MemorySleep       *MemorySleepPolicyConfig `json:"memory_sleep,omitempty"`
	MemorySleepStatus *MemorySleepOverviewDTO  `json:"memory_sleep_status,omitempty"`
}

func CloneSystemSettingsV25Meta(src SystemSettingsV25Meta) SystemSettingsV25Meta {
	out := SystemSettingsV25Meta{}
	if src.MemorySleep != nil {
		cp := *src.MemorySleep
		out.MemorySleep = &cp
	}
	if src.MemorySleepStatus != nil {
		cp := *src.MemorySleepStatus
		if src.MemorySleepStatus.LastRunAt != nil {
			t := *src.MemorySleepStatus.LastRunAt
			cp.LastRunAt = &t
		}
		out.MemorySleepStatus = &cp
	}
	return out
}

// FormatMemorySleepOverview formats the V5.2 admin status line (e.g. "最近运行：今天 03:00 · 正常").
func FormatMemorySleepOverview(ov *MemorySleepOverviewDTO, loc *time.Location, now time.Time) string {
	if ov == nil || ov.LastRunAt == nil || ov.LastRunAt.IsZero() {
		return T("admin.maintenance.never_run")
	}
	if loc == nil {
		loc = time.Local
	}
	ts := FormatLocalTriggerTime(*ov.LastRunAt, loc, now)
	statusLabel := T("admin.maintenance.status_ok")
	switch strings.ToLower(strings.TrimSpace(ov.LastStatus)) {
	case "degraded":
		statusLabel = T("admin.maintenance.status_partial")
	case "idle":
		statusLabel = T("admin.maintenance.status_idle")
	case "healthy", "":
		statusLabel = T("admin.maintenance.status_ok")
	default:
		statusLabel = T("admin.maintenance.status_ok")
	}
	return Tf("admin.maintenance.last_run", ts, statusLabel)
}

// --- Local Quiet Hours (PM Locked Option A: Local SQLite) ---

const (
	DefaultQuietHoursStart = 23
	DefaultQuietHoursEnd   = 8
)

// NormalizeQuietHour clamps/normalizes a quiet-hour boundary into [0, 23].
func NormalizeQuietHour(hour, fallback int) int {
	if hour < 0 || hour > 23 {
		if fallback >= 0 && fallback <= 23 {
			return fallback
		}
		return 0
	}
	return hour
}

// IsWithinQuietHours reports whether local time now falls within the configured quiet hours window
// [startHour:00, endHour:00). Supports both daytime windows (e.g. 13:00–15:00) and cross-midnight
// windows (e.g. 22:00–08:00 or 23:00–08:00). Start is inclusive and end is exclusive to the minute.
func IsWithinQuietHours(now time.Time, enabled bool, startHour, endHour int) bool {
	if !enabled {
		return false
	}
	start := NormalizeQuietHour(startHour, DefaultQuietHoursStart)
	end := NormalizeQuietHour(endHour, DefaultQuietHoursEnd)
	if start == end {
		return true
	}
	nowMin := now.Hour()*60 + now.Minute()
	startMin := start * 60
	endMin := end * 60
	if startMin < endMin {
		return nowMin >= startMin && nowMin < endMin
	}
	return nowMin >= startMin || nowMin < endMin
}

// QuietHoursCrossesMidnight reports whether endHour falls on the next calendar day relative to startHour.
func QuietHoursCrossesMidnight(startHour, endHour int) bool {
	return NormalizeQuietHour(endHour, DefaultQuietHoursEnd) <= NormalizeQuietHour(startHour, DefaultQuietHoursStart)
}

// FormatQuietHourOption formats an integer hour (0..23) as "HH:00".
func FormatQuietHourOption(hour int) string {
	return fmt.Sprintf("%02d:00", NormalizeQuietHour(hour, 0))
}

// mergeJSONFields marshals base as a JSON object and injects extra keys without altering shared DTO definitions.
func mergeJSONFields(base any, extra map[string]any) (json.RawMessage, error) {
	raw, err := json.Marshal(base)
	if err != nil {
		return nil, err
	}
	obj := make(map[string]any)
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, err
		}
	}
	for k, v := range extra {
		obj[k] = v
	}
	merged, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(merged), nil
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	b.WriteString("…")
	return b.String()
}
