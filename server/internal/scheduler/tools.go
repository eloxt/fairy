package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/shared/protocol"
)

// FixedScheduleToolDefinitions returns the 4 deterministic Prompt-Cache-friendly schedule tool schemas.
func FixedScheduleToolDefinitions() []llm.ToolDefinition {
	return []llm.ToolDefinition{
		{
			Name:        "schedule_create",
			Description: "Create a proactive reminder or recurring scheduled routine for the current assistant. Never use Cron syntax; use structured kind (once, daily, weekdays, weekly, monthly).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title": map[string]any{
						"type":        "string",
						"description": "Short human-friendly title for the reminder or routine.",
					},
					"instruction": map[string]any{
						"type":        "string",
						"description": "What the assistant should remind the user about or compile when due.",
					},
					"kind": map[string]any{
						"type":        "string",
						"enum":        []string{"once", "daily", "weekdays", "weekly", "monthly"},
						"description": "Recurrence type: once, daily, weekdays (Mon-Fri), weekly, or monthly.",
					},
					"run_at": map[string]any{
						"type":        "string",
						"description": "RFC3339 timestamp required when kind is 'once'.",
					},
					"time_of_day": map[string]any{
						"type":        "string",
						"description": "24-hour local wall time 'HH:MM' required for daily, weekdays, weekly, and monthly.",
					},
					"weekdays": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "integer", "minimum": 1, "maximum": 7},
						"description": "ISO weekday numbers (1=Mon..7=Sun) required when kind is 'weekly'.",
					},
					"day_of_month": map[string]any{
						"type":        "integer",
						"description": "Day of month (1..31, or -1 for last day of month) when kind is 'monthly'.",
					},
					"last_day_of_month": map[string]any{
						"type":        "boolean",
						"description": "Set true to trigger on the last day of each month when kind is 'monthly'.",
					},
					"timezone": map[string]any{
						"type":        "string",
						"description": "Optional IANA timezone (e.g. 'Asia/Shanghai'). Defaults to the user's reported client timezone.",
					},
					"silent_if_no_change": map[string]any{
						"type":        "boolean",
						"description": "When true, turns this routine into silent monitoring: if nothing noteworthy or abnormal occurred, stay silent without bothering the user.",
					},
				},
				"required": []string{"title", "instruction", "kind"},
			},
		},
		{
			Name:        "schedule_delete",
			Description: "Delete an existing reminder or scheduled routine belonging to the current user.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"schedule_id": map[string]any{
						"type":        "string",
						"description": "ID of the schedule to delete.",
					},
				},
				"required": []string{"schedule_id"},
			},
		},
		{
			Name:        "schedule_list",
			Description: "List active and paused reminders or scheduled routines for the current assistant or all assistants.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"scope": map[string]any{
						"type":        "string",
						"enum":        []string{"bot", "all"},
						"description": "Use 'bot' (default) for the current assistant, or 'all' for all assistants.",
					},
				},
			},
		},
		{
			Name:        "schedule_update",
			Description: "Update an existing reminder or scheduled routine's content, recurrence, time, timezone, or status (active/paused).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"schedule_id": map[string]any{
						"type":        "string",
						"description": "ID of the schedule to update.",
					},
					"title": map[string]any{
						"type": "string",
					},
					"instruction": map[string]any{
						"type": "string",
					},
					"kind": map[string]any{
						"type": "string",
						"enum": []string{"once", "daily", "weekdays", "weekly", "monthly"},
					},
					"run_at": map[string]any{
						"type": "string",
					},
					"time_of_day": map[string]any{
						"type": "string",
					},
					"weekdays": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "integer", "minimum": 1, "maximum": 7},
					},
					"day_of_month": map[string]any{
						"type": "integer",
					},
					"last_day_of_month": map[string]any{
						"type": "boolean",
					},
					"timezone": map[string]any{
						"type": "string",
					},
					"status": map[string]any{
						"type": "string",
						"enum": []string{"active", "paused"},
					},
					"silent_if_no_change": map[string]any{
						"type":        "boolean",
						"description": "Enable or disable silent monitoring (no output when nothing noteworthy happened).",
					},
				},
				"required": []string{"schedule_id"},
			},
		},
	}
}

// InternalToolProvider implements agent.ToolProvider & agent.ToolInspector for the 4 built-in schedule tools.
// These operate strictly on the user's own Fairy schedules and never require external write approval cards.
type InternalToolProvider struct {
	svc *Service
}

func (s *Service) NewToolProvider() *InternalToolProvider {
	return &InternalToolProvider{svc: s}
}

func (p *InternalToolProvider) Name() string { return "internal_schedule" }

func (p *InternalToolProvider) Definitions(_ context.Context, _ agent.ExecutionContext) []llm.ToolDefinition {
	return FixedScheduleToolDefinitions()
}

func (p *InternalToolProvider) InspectTool(_ context.Context, _ agent.ExecutionContext, call llm.ToolCall) agent.ToolCallInspection {
	switch call.Name {
	case "schedule_create":
		return agent.ToolCallInspection{Found: true, SourceKey: "internal:schedule", ServiceLabel: "提醒", DisplayStatus: "正在创建定时提醒…", RequiresApproval: false}
	case "schedule_update":
		return agent.ToolCallInspection{Found: true, SourceKey: "internal:schedule", ServiceLabel: "提醒", DisplayStatus: "正在更新定时提醒…", RequiresApproval: false}
	case "schedule_delete":
		return agent.ToolCallInspection{Found: true, SourceKey: "internal:schedule", ServiceLabel: "提醒", DisplayStatus: "正在删除定时提醒…", RequiresApproval: false}
	case "schedule_list":
		return agent.ToolCallInspection{Found: true, SourceKey: "internal:schedule", ServiceLabel: "提醒", DisplayStatus: "正在查看定时提醒…", RequiresApproval: false}
	default:
		return agent.ToolCallInspection{}
	}
}

func (p *InternalToolProvider) Execute(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	// P1-2: Guard against prompt-injection self-spawning or schedule tampering during unattended/scheduled turns.
	// Definitions() stays static to preserve Prompt Caching hit rate; write schedule tools are rejected at runtime.
	if execCtx.Unattended || execCtx.IsScheduled {
		switch call.Name {
		case "schedule_create", "schedule_update", "schedule_delete":
			msg := "Unattended scheduled turns cannot automatically create, modify, or delete reminders. Describe the suggested change in your reply so the user can confirm and apply it."
			return agent.ToolExecutionResult{Content: msg, IsError: true}, errors.New(msg)
		}
	}

	defaultTZ := strings.TrimSpace(execCtx.Timezone)
	if defaultTZ == "" && execCtx.Metadata != nil {
		if raw, ok := execCtx.Metadata["timezone"].(string); ok {
			defaultTZ = strings.TrimSpace(raw)
		}
	}

	switch call.Name {
	case "schedule_create":
		var args struct {
			Title            string                `json:"title"`
			Instruction      string                `json:"instruction"`
			Kind             protocol.ScheduleKind `json:"kind"`
			RunAt            string                `json:"run_at"`
			TimeOfDay        string                `json:"time_of_day"`
			Weekdays         []int                 `json:"weekdays"`
			DayOfMonth       *int                  `json:"day_of_month"`
			LastDayOfMonth   bool                  `json:"last_day_of_month"`
			Timezone         string                `json:"timezone"`
			SilentIfNoChange *bool                 `json:"silent_if_no_change"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		var runAtPtr *time.Time
		if strings.TrimSpace(args.RunAt) != "" {
			parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(args.RunAt))
			if err != nil {
				return agent.ToolExecutionResult{Content: "invalid run_at RFC3339 timestamp: " + err.Error(), IsError: true}, err
			}
			u := parsed.UTC()
			runAtPtr = &u
		}
		dto, err := p.svc.CreateScheduleV25(ctx, execCtx.UserID, CreateScheduleRequestV25{
			CreateScheduleRequest: protocol.CreateScheduleRequest{
				BotID:          execCtx.BotID,
				Title:          args.Title,
				Instruction:    args.Instruction,
				Kind:           args.Kind,
				RunAt:          runAtPtr,
				TimeOfDay:      args.TimeOfDay,
				Weekdays:       args.Weekdays,
				DayOfMonth:     args.DayOfMonth,
				LastDayOfMonth: args.LastDayOfMonth,
				Timezone:       args.Timezone,
			},
			SilentIfNoChange: args.SilentIfNoChange,
		}, "chat", defaultTZ)
		if err != nil {
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		raw, _ := json.Marshal(map[string]any{"ok": true, "schedule": dto})
		return agent.ToolExecutionResult{
			Content: string(raw),
			Summary: fmt.Sprintf("已创建提醒「%s」", dto.Title),
		}, nil

	case "schedule_update":
		var args struct {
			ScheduleID       string                   `json:"schedule_id"`
			Title            *string                  `json:"title"`
			Instruction      *string                  `json:"instruction"`
			Kind             *protocol.ScheduleKind   `json:"kind"`
			RunAt            *string                  `json:"run_at"`
			TimeOfDay        *string                  `json:"time_of_day"`
			Weekdays         *[]int                   `json:"weekdays"`
			DayOfMonth       *int                     `json:"day_of_month"`
			LastDayOfMonth   *bool                    `json:"last_day_of_month"`
			Timezone         *string                  `json:"timezone"`
			Status           *protocol.ScheduleStatus `json:"status"`
			SilentIfNoChange *bool                    `json:"silent_if_no_change"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		if strings.TrimSpace(args.ScheduleID) == "" {
			err := fmt.Errorf("schedule_id is required")
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		var runAtPtr *time.Time
		if args.RunAt != nil && strings.TrimSpace(*args.RunAt) != "" {
			parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(*args.RunAt))
			if err != nil {
				return agent.ToolExecutionResult{Content: "invalid run_at RFC3339 timestamp: " + err.Error(), IsError: true}, err
			}
			u := parsed.UTC()
			runAtPtr = &u
		}
		dto, err := p.svc.UpdateScheduleV25(ctx, execCtx.UserID, strings.TrimSpace(args.ScheduleID), UpdateScheduleRequestV25{
			UpdateScheduleRequest: protocol.UpdateScheduleRequest{
				Title:          args.Title,
				Instruction:    args.Instruction,
				Kind:           args.Kind,
				RunAt:          runAtPtr,
				TimeOfDay:      args.TimeOfDay,
				Weekdays:       args.Weekdays,
				DayOfMonth:     args.DayOfMonth,
				LastDayOfMonth: args.LastDayOfMonth,
				Timezone:       args.Timezone,
				Status:         args.Status,
			},
			SilentIfNoChange: args.SilentIfNoChange,
		})
		if err != nil {
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		raw, _ := json.Marshal(map[string]any{"ok": true, "schedule": dto})
		return agent.ToolExecutionResult{
			Content: string(raw),
			Summary: fmt.Sprintf("已更新提醒「%s」", dto.Title),
		}, nil

	case "schedule_delete":
		var args struct {
			ScheduleID string `json:"schedule_id"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		if strings.TrimSpace(args.ScheduleID) == "" {
			err := fmt.Errorf("schedule_id is required")
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		deleted, err := p.svc.DeleteScheduleReturning(ctx, execCtx.UserID, strings.TrimSpace(args.ScheduleID))
		if err != nil {
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		title := effectiveScheduleEventTitle(deleted.Title, deleted.Instruction)
		raw, _ := json.Marshal(map[string]any{"ok": true, "deleted_id": deleted.ID, "title": title})
		return agent.ToolExecutionResult{
			Content: string(raw),
			Summary: fmt.Sprintf("已删除提醒「%s」", title),
		}, nil

	case "schedule_list":
		var args struct {
			Scope string `json:"scope"`
		}
		if len(call.Arguments) > 0 {
			_ = json.Unmarshal(call.Arguments, &args)
		}
		var botIDPtr *string
		if !strings.EqualFold(strings.TrimSpace(args.Scope), "all") && execCtx.BotID != "" {
			b := execCtx.BotID
			botIDPtr = &b
		}
		list, err := p.svc.ListSchedulesV25(ctx, execCtx.UserID, botIDPtr, false)
		if err != nil {
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		raw, _ := json.Marshal(map[string]any{
			"ok":     true,
			"active": list.Active,
			"paused": list.Paused,
		})
		return agent.ToolExecutionResult{
			Content: string(raw),
			Summary: fmt.Sprintf("共找到 %d 条活跃提醒、%d 条已暂停提醒", len(list.Active), len(list.Paused)),
		}, nil

	default:
		err := fmt.Errorf("unsupported schedule tool %q", call.Name)
		return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
	}
}
