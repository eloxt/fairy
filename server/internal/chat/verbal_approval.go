package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
	"github.com/eloxt/fairy/shared/shellrisk"
)

// HighRiskVerbalApprovalRefusal is the exact PM-2 refusal text required when a user tries
// to verbally approve a red high-risk (destructive / L3_EXEC) confirmation card.
const HighRiskVerbalApprovalRefusal = "This action is high-risk. For safety, please click the Confirm button on the card above directly."

// VerbalApprovalToolProvider exposes the always-loaded core approval_decide tool for interactive
// turns (V2.7: promoted to core slot 9 so tools[] stays byte-identical whether or not a pending
// confirmation card currently exists, preventing KV cache invalidation).
type VerbalApprovalToolProvider struct {
	svc *Service
}

func newVerbalApprovalToolProvider(svc *Service) *VerbalApprovalToolProvider {
	return &VerbalApprovalToolProvider{svc: svc}
}

func (p *VerbalApprovalToolProvider) Name() string { return "internal_verbal_approval" }

func verbalApprovalAllowed(execCtx agent.ExecutionContext) bool {
	return !execCtx.Unattended && !execCtx.IsScheduled
}

func (p *VerbalApprovalToolProvider) Definitions(_ context.Context, execCtx agent.ExecutionContext) []llm.ToolDefinition {
	if !verbalApprovalAllowed(execCtx) {
		return nil
	}
	return []llm.ToolDefinition{approvalDecideDef()}
}

func (p *VerbalApprovalToolProvider) Descriptors(_ context.Context, execCtx agent.ExecutionContext) []agent.ToolDescriptor {
	if !verbalApprovalAllowed(execCtx) {
		return nil
	}
	return []agent.ToolDescriptor{
		{
			ID:           "approval_decide",
			Source:       agent.ToolSourceBuiltinCloud,
			SourceKey:    "internal:approval_decide",
			Target:       agent.ExecutionTargetServer,
			RiskLevel:    agent.RiskL2Write,
			AlwaysLoaded: true,
			DynamicTail:  false,
			DisplayLabel: "handle pending approval",
			RunningLabel: "正在处理你的确认…",
			ActionLabel:  "处理了确认请求",
			CapsuleMode:  agent.CapsuleModeHidden,
			DomainGroup:  "Approval",
			Definition:   approvalDecideDef(),
		},
	}
}

func (p *VerbalApprovalToolProvider) InspectTool(_ context.Context, _ agent.ExecutionContext, call llm.ToolCall) agent.ToolCallInspection {
	if call.Name != "approval_decide" {
		return agent.ToolCallInspection{}
	}
	return agent.ToolCallInspection{
		Found:            true,
		SourceKey:        "internal:approval_decide",
		ServiceLabel:     "确认决策",
		DisplayStatus:    "正在处理你的确认…",
		CapsuleMode:      agent.CapsuleModeHidden,
		RequiresApproval: false,
	}
}

func (p *VerbalApprovalToolProvider) Execute(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	if call.Name != "approval_decide" {
		return agent.ToolExecutionResult{Content: fmt.Sprintf("unsupported tool %q", call.Name), IsError: true}, fmt.Errorf("unsupported tool %q", call.Name)
	}
	if execCtx.Unattended || execCtx.IsScheduled {
		return agent.ToolExecutionResult{
			Content:     `{"ok":false,"error":"verbal approval is forbidden during unattended/scheduled turns"}`,
			IsError:     true,
			CapsuleMode: agent.CapsuleModeHidden,
		}, errors.New("verbal approval is forbidden during unattended turns")
	}

	var args struct {
		ApprovalID string `json:"approval_id"`
		Decision   string `json:"decision"`
		Reason     string `json:"reason"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return agent.ToolExecutionResult{
			Content:     "invalid arguments: " + err.Error(),
			IsError:     true,
			CapsuleMode: agent.CapsuleModeHidden,
		}, err
	}
	approvalID := strings.TrimSpace(args.ApprovalID)
	decision := strings.ToLower(strings.TrimSpace(args.Decision))
	if approvalID == "" {
		return agent.ToolExecutionResult{
			Content:     `{"ok":false,"error":"no pending external action requires confirmation"}`,
			IsError:     true,
			CapsuleMode: agent.CapsuleModeHidden,
		}, errors.New("approval_id is required")
	}

	row, err := p.svc.store.GetToolApprovalByID(ctx, execCtx.UserID, approvalID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return agent.ToolExecutionResult{
				Content:     `{"ok":false,"error":"no pending external action requires confirmation"}`,
				IsError:     true,
				CapsuleMode: agent.CapsuleModeHidden,
			}, err
		}
		return agent.ToolExecutionResult{
			Content:     fmt.Sprintf(`{"ok":false,"error":"approval %s not found"}`, approvalID),
			IsError:     true,
			CapsuleMode: agent.CapsuleModeHidden,
		}, err
	}
	if row.BotID != execCtx.BotID {
		return agent.ToolExecutionResult{
			Content:     `{"ok":false,"error":"approval does not belong to current bot"}`,
			IsError:     true,
			CapsuleMode: agent.CapsuleModeHidden,
		}, errors.New("approval does not belong to current bot")
	}
	if row.Status != protocol.ToolApprovalPending || !row.ExpiresAt.After(p.svc.now()) {
		raw, _ := json.Marshal(map[string]any{
			"ok":          false,
			"approval_id": row.ID,
			"status":      row.Status,
			"error":       "this confirmation card has expired or was already handled; do not retry",
		})
		return agent.ToolExecutionResult{
			Content:     string(raw),
			IsError:     true,
			CapsuleMode: agent.CapsuleModeHidden,
		}, fmt.Errorf("approval %s is no longer pending (status=%s)", row.ID, row.Status)
	}

	switch decision {
	case "approve":
		// PM-2 hard red line:
		// - Red high-risk shell_exec (shell_risk_tier == "high_risk", or missing/unrecognized -> fail-closed)
		//   MUST NEVER be approved verbally; user must physically click the button.
		// - Non-high-risk shell_exec (shell_risk_tier == "read" or "write") MAY be approved verbally per PM-2.
		// - Non-shell destructive cards remain strictly blocked from verbal approval.
		blockVerbalApprove := false
		shellRiskTier := ""
		if row.UIMeta != nil {
			if v, ok := row.UIMeta["shell_risk_tier"].(string); ok {
				shellRiskTier = strings.TrimSpace(v)
			}
		}
		if row.ToolName == "shell_exec" {
			if shellRiskTier != "read" && shellRiskTier != "write" {
				blockVerbalApprove = true
			} else if row.UIMeta != nil {
				if rawCmd, ok := row.UIMeta["command"].(string); ok && strings.TrimSpace(rawCmd) != "" {
					if shellrisk.IsHighRisk(rawCmd) {
						blockVerbalApprove = true
					}
				}
			}
		} else if row.RiskLevel == protocol.ToolApprovalRiskDestructive || protocol.ToolDisallowsRememberForTurn(row.ToolName) {
			blockVerbalApprove = true
		}
		// V4.4 Taint Guard: Any approval card tainted by untrusted web content MUST be physically clicked.
		if row.UIMeta != nil {
			if tainted, ok := row.UIMeta["tainted_by_web"].(bool); ok && tainted {
				blockVerbalApprove = true
			}
		}

		if blockVerbalApprove {
			raw, _ := json.Marshal(map[string]any{
				"ok":              false,
				"blocked":         true,
				"approval_id":     row.ID,
				"risk_level":      row.RiskLevel,
				"shell_risk_tier": shellRiskTier,
				"reason":          "high_risk_requires_button",
				"required_reply":  HighRiskVerbalApprovalRefusal,
				"instruction":     "Do NOT execute or cancel this card. Reply to the user verbatim with required_reply.",
			})
			return agent.ToolExecutionResult{
				Content:     string(raw),
				IsError:     false,
				CapsuleMode: agent.CapsuleModeHidden,
			}, nil
		}

		resp, appErr := p.svc.ApproveToolApprovalWithOptions(ctx, execCtx.UserID, "", approvalID, ApproveOptions{
			DecidedVia:         "verbal",
			DecidedByMessageID: execCtx.UserMessageID,
			SuppressResume:     true,
		})
		if appErr != nil {
			raw, _ := json.Marshal(map[string]any{
				"ok":          false,
				"approval_id": approvalID,
				"error":       appErr.Error(),
			})
			return agent.ToolExecutionResult{
				Content:     string(raw),
				IsError:     true,
				CapsuleMode: agent.CapsuleModeHidden,
			}, appErr
		}
		p.svc.finalizeAwaitingMessageIfNoPending(ctx, execCtx.UserID, row.BotID, row.MessageID)

		raw, _ := json.Marshal(map[string]any{
			"ok":             resp.Approval.Status == protocol.ToolApprovalSucceeded,
			"approval_id":    resp.Approval.ID,
			"status":         resp.Approval.Status,
			"decided_via":    resp.Approval.DecidedVia,
			"result_summary": resp.Approval.ResultSummary,
			"error_message":  resp.Approval.ErrorMessage,
		})
		return agent.ToolExecutionResult{
			Content:     string(raw),
			IsError:     resp.Approval.Status != protocol.ToolApprovalSucceeded,
			CapsuleMode: agent.CapsuleModeHidden,
		}, nil

	case "cancel":
		resp, cancelErr := p.svc.CancelToolApprovalWithOptions(ctx, execCtx.UserID, "", approvalID, CancelOptions{
			DecidedVia:         "verbal",
			DecidedByMessageID: execCtx.UserMessageID,
			CancelReason:       "user_canceled",
			SuppressResume:     true,
		})
		if cancelErr != nil {
			raw, _ := json.Marshal(map[string]any{
				"ok":          false,
				"approval_id": approvalID,
				"error":       cancelErr.Error(),
			})
			return agent.ToolExecutionResult{
				Content:     string(raw),
				IsError:     true,
				CapsuleMode: agent.CapsuleModeHidden,
			}, cancelErr
		}
		p.svc.finalizeAwaitingMessageIfNoPending(ctx, execCtx.UserID, row.BotID, row.MessageID)

		raw, _ := json.Marshal(map[string]any{
			"ok":            true,
			"approval_id":   resp.Approval.ID,
			"status":        resp.Approval.Status,
			"decided_via":   resp.Approval.DecidedVia,
			"cancel_reason": resp.Approval.CancelReason,
		})
		return agent.ToolExecutionResult{
			Content:     string(raw),
			IsError:     false,
			CapsuleMode: agent.CapsuleModeHidden,
		}, nil

	case "edit":
		resp, cancelErr := p.svc.CancelToolApprovalWithOptions(ctx, execCtx.UserID, "", approvalID, CancelOptions{
			DecidedVia:         "verbal",
			DecidedByMessageID: execCtx.UserMessageID,
			CancelReason:       "superseded_by_verbal_edit",
			SuppressResume:     true,
		})
		if cancelErr != nil {
			raw, _ := json.Marshal(map[string]any{
				"ok":          false,
				"approval_id": approvalID,
				"error":       cancelErr.Error(),
			})
			return agent.ToolExecutionResult{
				Content:     string(raw),
				IsError:     true,
				CapsuleMode: agent.CapsuleModeHidden,
			}, cancelErr
		}
		p.svc.finalizeAwaitingMessageIfNoPending(ctx, execCtx.UserID, row.BotID, row.MessageID)

		raw, _ := json.Marshal(map[string]any{
			"ok":            true,
			"approval_id":   resp.Approval.ID,
			"status":        resp.Approval.Status,
			"decided_via":   resp.Approval.DecidedVia,
			"cancel_reason": resp.Approval.CancelReason,
			"next_action":   "Previous approval card was superseded. Call the target write tool now with the user's revised arguments to generate a new confirmation card.",
		})
		return agent.ToolExecutionResult{
			Content:          string(raw),
			IsError:          false,
			ActivatedToolIDs: []string{row.ToolName},
			CapsuleMode:      agent.CapsuleModeHidden,
		}, nil

	default:
		return agent.ToolExecutionResult{
			Content:     fmt.Sprintf(`{"ok":false,"error":"invalid decision %q; must be approve, cancel, or edit"}`, args.Decision),
			IsError:     true,
			CapsuleMode: agent.CapsuleModeHidden,
		}, fmt.Errorf("invalid decision %q", args.Decision)
	}
}

func approvalDecideDef() llm.ToolDefinition {
	return llm.ToolDefinition{
		Name:        "approval_decide",
		Description: "Act on an unexpired pending confirmation card listed in <pending_approvals> when the user explicitly confirms ('approve'), cancels ('cancel'), or requests modifying parameters ('edit') in natural language. Never use 'approve' for destructive/high-risk cards (the user must click the confirmation button).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"approval_id": map[string]any{
					"type":        "string",
					"description": "Exact ID of the pending approval card from <pending_approvals>.",
				},
				"decision": map[string]any{
					"type":        "string",
					"enum":        []string{"approve", "cancel", "edit"},
					"description": "User's explicit decision: approve (execute pending L2 write), cancel (discard pending action), or edit (supersede old card before re-issuing with revised arguments).",
				},
				"reason": map[string]any{
					"type":        "string",
					"description": "Optional brief summary of the user's stated intent.",
				},
			},
			"required": []string{"approval_id", "decision"},
		},
	}
}

var _ agent.ToolProvider = (*VerbalApprovalToolProvider)(nil)
var _ agent.ToolCatalogProvider = (*VerbalApprovalToolProvider)(nil)
var _ agent.ToolInspector = (*VerbalApprovalToolProvider)(nil)
var _ = store.ErrNotFound
