package store

import (
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

type Schedule struct {
	ID                  string
	UserID              string
	BotID               string
	Title               string
	Instruction         string
	Kind                protocol.ScheduleKind
	RunAt               *time.Time
	TimeOfDay           string
	Weekdays            []int
	DayOfMonth          *int
	LastDayOfMonth      bool
	Timezone            string
	Status              protocol.ScheduleStatus
	PauseReason         string
	NextRunAt           *time.Time
	LastRunAt           *time.Time
	ConsecutiveFailures int
	LastError           string
	SilentIfNoChange    bool
	LastCheckStatus     string
	LastCheckedAt       *time.Time
	CreatedBy           string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

func (s Schedule) ToDTO() protocol.ScheduleDTO {
	var weekdays []int
	if len(s.Weekdays) > 0 {
		weekdays = append([]int(nil), s.Weekdays...)
	}
	var dom *int
	if s.DayOfMonth != nil {
		v := *s.DayOfMonth
		dom = &v
	}
	var runAt *time.Time
	if s.RunAt != nil {
		t := s.RunAt.UTC()
		runAt = &t
	}
	var nextRunAt *time.Time
	if s.NextRunAt != nil {
		t := s.NextRunAt.UTC()
		nextRunAt = &t
	}
	var lastRunAt *time.Time
	if s.LastRunAt != nil {
		t := s.LastRunAt.UTC()
		lastRunAt = &t
	}
	return protocol.ScheduleDTO{
		ID:                  s.ID,
		UserID:              s.UserID,
		BotID:               s.BotID,
		Title:               s.Title,
		Instruction:         s.Instruction,
		Kind:                s.Kind,
		RunAt:               runAt,
		TimeOfDay:           s.TimeOfDay,
		Weekdays:            weekdays,
		DayOfMonth:          dom,
		LastDayOfMonth:      s.LastDayOfMonth,
		Timezone:            s.Timezone,
		Status:              s.Status,
		PauseReason:         s.PauseReason,
		NextRunAt:           nextRunAt,
		LastRunAt:           lastRunAt,
		ConsecutiveFailures: s.ConsecutiveFailures,
		LastError:           s.LastError,
		CreatedBy:           s.CreatedBy,
		CreatedAt:           s.CreatedAt,
		UpdatedAt:           s.UpdatedAt,
	}
}

type ScheduleFilter struct {
	UserID           string
	BotID            *string
	IncludeCompleted bool
	Statuses         []protocol.ScheduleStatus
}

type ScheduleRun struct {
	ID                 string
	ScheduleID         string
	UserID             string
	BotID              string
	WindowKey          string
	ScheduledFor       time.Time
	Status             protocol.ScheduleRunStatus
	RetryAfter         *time.Time
	BackoffAttempts    int
	AssistantMessageID *string
	ApprovalID         *string
	ErrorMessage       string
	StartedAt          *time.Time
	FinishedAt         *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
}
