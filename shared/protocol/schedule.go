package protocol

import "time"

const (
	// HeaderFairyTimezone is the IANA timezone name sent by clients (e.g. "Asia/Shanghai").
	HeaderFairyTimezone = "X-Fairy-Timezone"

	DefaultMaxActiveSchedulesPerUser = 20
	DefaultCatchupWindowMinutes      = 15
	DefaultOnceLateNoticeMaxHours    = 24
	DefaultMaxConsecutiveFailures    = 3
	MinSchedulePolicyMaxActive       = 1
	MaxSchedulePolicyMaxActive       = 200
)

type ScheduleKind string

const (
	ScheduleKindOnce     ScheduleKind = "once"
	ScheduleKindDaily    ScheduleKind = "daily"
	ScheduleKindWeekdays ScheduleKind = "weekdays"
	ScheduleKindWeekly   ScheduleKind = "weekly"
	ScheduleKindMonthly  ScheduleKind = "monthly"
)

func (k ScheduleKind) IsValid() bool {
	switch k {
	case ScheduleKindOnce, ScheduleKindDaily, ScheduleKindWeekdays, ScheduleKindWeekly, ScheduleKindMonthly:
		return true
	default:
		return false
	}
}

type ScheduleStatus string

const (
	ScheduleStatusActive    ScheduleStatus = "active"
	ScheduleStatusPaused    ScheduleStatus = "paused"
	ScheduleStatusCompleted ScheduleStatus = "completed"
	ScheduleStatusDeleted   ScheduleStatus = "deleted"
)

func (s ScheduleStatus) IsValid() bool {
	switch s {
	case ScheduleStatusActive, ScheduleStatusPaused, ScheduleStatusCompleted, ScheduleStatusDeleted:
		return true
	default:
		return false
	}
}

type ScheduleRunStatus string

const (
	ScheduleRunStatusPending          ScheduleRunStatus = "pending"
	ScheduleRunStatusQueued           ScheduleRunStatus = "queued"
	ScheduleRunStatusRunning          ScheduleRunStatus = "running"
	ScheduleRunStatusSucceeded        ScheduleRunStatus = "succeeded"
	ScheduleRunStatusAwaitingApproval ScheduleRunStatus = "awaiting_approval"
	ScheduleRunStatusFailed           ScheduleRunStatus = "failed"
	ScheduleRunStatusSkipped          ScheduleRunStatus = "skipped"
	ScheduleRunStatusSkippedMissed    ScheduleRunStatus = "skipped_missed"
	ScheduleRunStatusLateNoticed      ScheduleRunStatus = "late_noticed"
)

func (s ScheduleRunStatus) IsValid() bool {
	switch s {
	case ScheduleRunStatusPending,
		ScheduleRunStatusQueued,
		ScheduleRunStatusRunning,
		ScheduleRunStatusSucceeded,
		ScheduleRunStatusAwaitingApproval,
		ScheduleRunStatusFailed,
		ScheduleRunStatusSkipped,
		ScheduleRunStatusSkippedMissed,
		ScheduleRunStatusLateNoticed:
		return true
	default:
		return false
	}
}

type SchedulePolicyConfig struct {
	MaxActivePerUser       int `json:"max_active_per_user"`
	CatchupWindowMinutes   int `json:"catchup_window_minutes"`
	OnceLateNoticeMaxHours int `json:"once_late_notice_max_hours"`
	MaxConsecutiveFailures int `json:"max_consecutive_failures"`
}

func DefaultSchedulePolicy() SchedulePolicyConfig {
	return SchedulePolicyConfig{
		MaxActivePerUser:       DefaultMaxActiveSchedulesPerUser,
		CatchupWindowMinutes:   DefaultCatchupWindowMinutes,
		OnceLateNoticeMaxHours: DefaultOnceLateNoticeMaxHours,
		MaxConsecutiveFailures: DefaultMaxConsecutiveFailures,
	}
}

type ScheduleDTO struct {
	ID                  string         `json:"id"`
	UserID              string         `json:"user_id"`
	BotID               string         `json:"bot_id"`
	BotName             string         `json:"bot_name,omitempty"`
	BotAvatarIcon       string         `json:"bot_avatar_icon,omitempty"`
	BotAvatarColor      string         `json:"bot_avatar_color,omitempty"`
	Title               string         `json:"title"`
	Instruction         string         `json:"instruction"`
	Kind                ScheduleKind   `json:"kind"`
	RunAt               *time.Time     `json:"run_at,omitempty"`
	TimeOfDay           string         `json:"time_of_day,omitempty"`
	Weekdays            []int          `json:"weekdays,omitempty"`
	DayOfMonth          *int           `json:"day_of_month,omitempty"`
	LastDayOfMonth      bool           `json:"last_day_of_month,omitempty"`
	Timezone            string         `json:"timezone"`
	Status              ScheduleStatus `json:"status"`
	PauseReason         string         `json:"pause_reason,omitempty"`
	NextRunAt           *time.Time     `json:"next_run_at,omitempty"`
	LastRunAt           *time.Time     `json:"last_run_at,omitempty"`
	ConsecutiveFailures int            `json:"consecutive_failures"`
	LastError           string         `json:"last_error,omitempty"`
	CreatedBy           string         `json:"created_by"`
	CreatedAt           time.Time      `json:"created_at"`
	UpdatedAt           time.Time      `json:"updated_at"`
}

type CreateScheduleRequest struct {
	BotID          string       `json:"bot_id"`
	Title          string       `json:"title"`
	Instruction    string       `json:"instruction"`
	Kind           ScheduleKind `json:"kind"`
	RunAt          *time.Time   `json:"run_at,omitempty"`
	TimeOfDay      string       `json:"time_of_day,omitempty"`
	Weekdays       []int        `json:"weekdays,omitempty"`
	DayOfMonth     *int         `json:"day_of_month,omitempty"`
	LastDayOfMonth bool         `json:"last_day_of_month,omitempty"`
	Timezone       string       `json:"timezone,omitempty"`
}

type UpdateScheduleRequest struct {
	Title          *string         `json:"title,omitempty"`
	Instruction    *string         `json:"instruction,omitempty"`
	Kind           *ScheduleKind   `json:"kind,omitempty"`
	RunAt          *time.Time      `json:"run_at,omitempty"`
	TimeOfDay      *string         `json:"time_of_day,omitempty"`
	Weekdays       *[]int          `json:"weekdays,omitempty"`
	DayOfMonth     *int            `json:"day_of_month,omitempty"`
	LastDayOfMonth *bool           `json:"last_day_of_month,omitempty"`
	Timezone       *string         `json:"timezone,omitempty"`
	Status         *ScheduleStatus `json:"status,omitempty"`
}

type ListSchedulesResponse struct {
	Active    []ScheduleDTO `json:"active"`
	Paused    []ScheduleDTO `json:"paused"`
	Completed []ScheduleDTO `json:"completed"`
}
