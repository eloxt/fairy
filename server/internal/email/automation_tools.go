package email

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	ToolNameEmailAutomationCreate = "email_automation_create"
	ToolNameEmailAutomationList   = "email_automation_list"
	ToolNameEmailAutomationUpdate = "email_automation_update"
	ToolNameEmailAutomationDelete = "email_automation_delete"
)

// FixedEmailAutomationToolDefinitions returns the 4 deterministic English-only email automation tool schemas.
func FixedEmailAutomationToolDefinitions() []llm.ToolDefinition {
	return []llm.ToolDefinition{
		{
			Name:        ToolNameEmailAutomationCreate,
			Description: "Create an email-arrival trigger automation for the current assistant. When matching new emails arrive in the user's connected mailbox, the assistant automatically runs the instruction.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"account_id": map[string]any{
						"type":        "string",
						"description": "Optional email account ID. Omit to use the user's default connected email account.",
					},
					"title": map[string]any{
						"type":        "string",
						"description": "Short human-friendly title for this email trigger rule.",
					},
					"folder": map[string]any{
						"type":        "string",
						"description": "IMAP folder to monitor (defaults to INBOX).",
					},
					"from_filters": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Optional sender email or domain filters (e.g. 'ceo@partner.io', '@vipclient.com', or 'stripe.com').",
					},
					"subject_contains": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Optional case-insensitive subject keywords; matches if any keyword appears in the subject.",
					},
					"condition_prompt": map[string]any{
						"type":        "string",
						"description": "Optional natural-language semantic condition evaluated by a lightweight gate before waking the assistant.",
					},
					"instruction": map[string]any{
						"type":        "string",
						"description": "What the assistant should do or report to the user when a matching email arrives.",
					},
					"silent_if_no_change": map[string]any{
						"type":        "boolean",
						"description": "When true, the assistant stays silent unless the email requires notifying the user.",
					},
				},
				"required": []string{"title", "instruction"},
			},
		},
		{
			Name:        ToolNameEmailAutomationList,
			Description: "List active and paused email-arrival automation rules for the current assistant or all assistants.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"scope": map[string]any{
						"type":        "string",
						"enum":        []string{"bot", "all"},
						"description": "Use 'bot' (default) for the current assistant, or 'all' for all assistants.",
					},
					"include_paused": map[string]any{
						"type":        "boolean",
						"description": "Whether to include paused rules (defaults to true).",
					},
				},
			},
		},
		{
			Name:        ToolNameEmailAutomationUpdate,
			Description: "Update an existing email-arrival automation rule's filters, condition, instruction, silent mode, or status (active/paused).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"automation_id": map[string]any{
						"type":        "string",
						"description": "ID of the email automation rule to update.",
					},
					"title": map[string]any{
						"type":        "string",
						"description": "Updated rule title.",
					},
					"folder": map[string]any{
						"type":        "string",
						"description": "Updated IMAP folder to monitor.",
					},
					"from_filters": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Updated sender email or domain filters.",
					},
					"subject_contains": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Updated subject keywords.",
					},
					"condition_prompt": map[string]any{
						"type":        "string",
						"description": "Updated natural-language semantic gate condition.",
					},
					"instruction": map[string]any{
						"type":        "string",
						"description": "Updated instruction for handling matching emails.",
					},
					"silent_if_no_change": map[string]any{
						"type":        "boolean",
						"description": "Updated silent monitoring toggle.",
					},
					"status": map[string]any{
						"type":        "string",
						"enum":        []string{"active", "paused"},
						"description": "Set to 'active' to resume or 'paused' to pause.",
					},
				},
				"required": []string{"automation_id"},
			},
		},
		{
			Name:        ToolNameEmailAutomationDelete,
			Description: "Delete an existing email-arrival automation rule belonging to the current user.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"automation_id": map[string]any{
						"type":        "string",
						"description": "ID of the email automation rule to delete.",
					},
				},
				"required": []string{"automation_id"},
			},
		},
	}
}

func inspectEmailAutomationTool(call llm.ToolCall) (agent.ToolCallInspection, bool) {
	switch call.Name {
	case ToolNameEmailAutomationCreate:
		return agent.ToolCallInspection{Found: true, SourceKey: SourceKeyBuiltinEmail, ServiceLabel: "Email", DisplayStatus: "正在创建邮件触发规则…", RequiresApproval: false}, true
	case ToolNameEmailAutomationList:
		return agent.ToolCallInspection{Found: true, SourceKey: SourceKeyBuiltinEmail, ServiceLabel: "Email", DisplayStatus: "正在查看邮件触发规则…", RequiresApproval: false}, true
	case ToolNameEmailAutomationUpdate:
		return agent.ToolCallInspection{Found: true, SourceKey: SourceKeyBuiltinEmail, ServiceLabel: "Email", DisplayStatus: "正在更新邮件触发规则…", RequiresApproval: false}, true
	case ToolNameEmailAutomationDelete:
		return agent.ToolCallInspection{Found: true, SourceKey: SourceKeyBuiltinEmail, ServiceLabel: "Email", DisplayStatus: "正在删除邮件触发规则…", RequiresApproval: false}, true
	default:
		return agent.ToolCallInspection{}, false
	}
}

func (p *ToolProvider) executeAutomationTool(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	// Strict security red line: prevent prompt-injection self-spawning or rule tampering
	// during unattended email-trigger or scheduled turns. Definitions() stays static to preserve KV Cache.
	if execCtx.Unattended || execCtx.IsScheduled {
		switch call.Name {
		case ToolNameEmailAutomationCreate, ToolNameEmailAutomationUpdate, ToolNameEmailAutomationDelete:
			msg := "Unattended turns cannot automatically create, modify, or delete email automation rules. Suggest the change in your reply so the user can confirm and apply it."
			return agent.ToolExecutionResult{Content: msg, IsError: true}, errors.New(msg)
		}
	}

	switch call.Name {
	case ToolNameEmailAutomationCreate:
		var args struct {
			AccountID        string   `json:"account_id"`
			Title            string   `json:"title"`
			Folder           string   `json:"folder"`
			FromFilters      []string `json:"from_filters"`
			SubjectContains  []string `json:"subject_contains"`
			ConditionPrompt  string   `json:"condition_prompt"`
			Instruction      string   `json:"instruction"`
			SilentIfNoChange bool     `json:"silent_if_no_change"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		dto, err := p.svc.CreateAutomation(ctx, execCtx.UserID, protocol.CreateEmailAutomationRequest{
			BotID:            execCtx.BotID,
			AccountID:        args.AccountID,
			Title:            args.Title,
			Folder:           args.Folder,
			FromFilters:      args.FromFilters,
			SubjectContains:  args.SubjectContains,
			ConditionPrompt:  args.ConditionPrompt,
			Instruction:      args.Instruction,
			SilentIfNoChange: args.SilentIfNoChange,
			CreatedBy:        "chat",
		})
		if err != nil {
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		raw, _ := json.Marshal(dto)
		return agent.ToolExecutionResult{Content: string(raw)}, nil

	case ToolNameEmailAutomationList:
		var args struct {
			Scope         string `json:"scope"`
			IncludePaused *bool  `json:"include_paused"`
		}
		if len(call.Arguments) > 0 {
			_ = json.Unmarshal(call.Arguments, &args)
		}
		botID := execCtx.BotID
		if strings.EqualFold(strings.TrimSpace(args.Scope), "all") {
			botID = ""
		}
		includePaused := true
		if args.IncludePaused != nil {
			includePaused = *args.IncludePaused
		}
		resp, err := p.svc.ListAutomations(ctx, execCtx.UserID, botID, includePaused)
		if err != nil {
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		raw, _ := json.Marshal(resp)
		return agent.ToolExecutionResult{Content: string(raw)}, nil

	case ToolNameEmailAutomationUpdate:
		var args struct {
			AutomationID     string                          `json:"automation_id"`
			Title            *string                         `json:"title"`
			Folder           *string                         `json:"folder"`
			FromFilters      *[]string                       `json:"from_filters"`
			SubjectContains  *[]string                       `json:"subject_contains"`
			ConditionPrompt  *string                         `json:"condition_prompt"`
			Instruction      *string                         `json:"instruction"`
			SilentIfNoChange *bool                           `json:"silent_if_no_change"`
			Status           *protocol.EmailAutomationStatus `json:"status"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		if strings.TrimSpace(args.AutomationID) == "" {
			err := errors.New("automation_id is required")
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		dto, err := p.svc.UpdateAutomation(ctx, execCtx.UserID, args.AutomationID, protocol.UpdateEmailAutomationRequest{
			Title:            args.Title,
			Folder:           args.Folder,
			FromFilters:      args.FromFilters,
			SubjectContains:  args.SubjectContains,
			ConditionPrompt:  args.ConditionPrompt,
			Instruction:      args.Instruction,
			SilentIfNoChange: args.SilentIfNoChange,
			Status:           args.Status,
		})
		if err != nil {
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		raw, _ := json.Marshal(dto)
		return agent.ToolExecutionResult{Content: string(raw)}, nil

	case ToolNameEmailAutomationDelete:
		var args struct {
			AutomationID string `json:"automation_id"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		if strings.TrimSpace(args.AutomationID) == "" {
			err := errors.New("automation_id is required")
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		if err := p.svc.DeleteAutomation(ctx, execCtx.UserID, args.AutomationID); err != nil {
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		raw, _ := json.Marshal(map[string]any{"deleted": true, "automation_id": strings.TrimSpace(args.AutomationID)})
		return agent.ToolExecutionResult{Content: string(raw)}, nil

	default:
		err := errors.New("unknown email automation tool")
		return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
	}
}
