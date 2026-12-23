package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/shared/protocol"
)

// FixedMemoryToolDefinitions returns the deterministic, Prompt-Cache-friendly tool schemas for V1.
func FixedMemoryToolDefinitions() []llm.ToolDefinition {
	return []llm.ToolDefinition{
		{
			Name:        "memory_upsert",
			Description: "Save or update a user preference or long-term fact into global user profile or current bot memory.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"scope": map[string]any{
						"type":        "string",
						"enum":        []string{"global", "bot"},
						"description": "Use 'global' for cross-bot personal profile/preferences; use 'bot' for bot-specific facts.",
					},
					"content": map[string]any{
						"type":        "string",
						"description": "Concise factual memory statement (ideally <= 400 characters).",
					},
					"expires_at": map[string]any{
						"type":        "string",
						"description": "Optional RFC3339 UTC expiration timestamp for temporary facts.",
					},
					"pin": map[string]any{
						"type":        "boolean",
						"description": "Set true to protect key user preference from auto-archiving.",
					},
				},
				"required": []string{"scope", "content"},
			},
		},
		{
			Name:        "memory_forget",
			Description: "Forget and suppress previously stored memories matching the user's forget intent.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"scope": map[string]any{
						"type":        "string",
						"enum":        []string{"all", "global", "bot"},
						"description": "Scope to forget from.",
					},
					"query": map[string]any{
						"type":        "string",
						"description": "Topic or fact the user asked to forget.",
					},
				},
				"required": []string{"scope", "query"},
			},
		},
	}
}

// InternalToolProvider implements agent.ToolProvider for V1 synchronous memory control.
type InternalToolProvider struct {
	svc *Service
}

func NewInternalToolProvider(svc *Service) *InternalToolProvider {
	return &InternalToolProvider{svc: svc}
}

func (p *InternalToolProvider) Name() string { return "internal_memory" }

func (p *InternalToolProvider) Definitions(_ context.Context, _ agent.ExecutionContext) []llm.ToolDefinition {
	return FixedMemoryToolDefinitions()
}

func (p *InternalToolProvider) Execute(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	switch call.Name {
	case "memory_upsert":
		var args struct {
			Scope     protocol.MemoryScope `json:"scope"`
			Content   string               `json:"content"`
			ExpiresAt string               `json:"expires_at"`
			Pin       bool                 `json:"pin"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		var expiresAt *time.Time
		if strings.TrimSpace(args.ExpiresAt) != "" {
			if t, err := time.Parse(time.RFC3339, strings.TrimSpace(args.ExpiresAt)); err == nil {
				utc := t.UTC()
				expiresAt = &utc
			}
		}
		var botID *string
		if args.Scope == protocol.MemoryScopeBot && execCtx.BotID != "" {
			b := execCtx.BotID
			botID = &b
		}
		var triggerID *string
		if execCtx.UserMessageID != "" {
			id := execCtx.UserMessageID
			triggerID = &id
		}
		out, err := p.svc.UpsertMemory(ctx, UpsertInput{
			UserID:           execCtx.UserID,
			Scope:            args.Scope,
			BotID:            botID,
			Content:          args.Content,
			Source:           protocol.MemorySourceExplicit,
			Actor:            protocol.MemoryActorAssistantTool,
			SourceMessageID:  triggerID,
			TriggerMessageID: triggerID,
			IsPinned:         args.Pin,
			ExpiresAt:        expiresAt,
		})
		if err != nil {
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		if out.SkippedByUndo {
			return agent.ToolExecutionResult{
				Content: `{"ok":true,"skipped_by_prior_undo":true}`,
				Summary: "用户此前已撤销该记忆，未重复恢复",
			}, nil
		}
		payload, _ := json.Marshal(map[string]any{
			"ok":               true,
			"memory_id":        out.Memory.ID,
			"revision_id":      out.Revision.ID,
			"redacted_secrets": out.RedactedSecrets,
		})
		return agent.ToolExecutionResult{
			Content:      string(payload),
			Summary:      out.Event.Summary,
			MemoryEvents: []protocol.MemoryEventDTO{out.Event},
		}, nil

	case "memory_forget":
		var args struct {
			Scope protocol.MemoryScope `json:"scope"`
			Query string               `json:"query"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		var botID *string
		if execCtx.BotID != "" {
			b := execCtx.BotID
			botID = &b
		}
		var triggerID *string
		if execCtx.UserMessageID != "" {
			id := execCtx.UserMessageID
			triggerID = &id
		}
		out, err := p.svc.ForgetMemories(ctx, ForgetInput{
			UserID:           execCtx.UserID,
			Scope:            args.Scope,
			BotID:            botID,
			Query:            args.Query,
			Actor:            protocol.MemoryActorAssistantTool,
			SourceMessageID:  triggerID,
			TriggerMessageID: triggerID,
		})
		if err != nil {
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		payload, _ := json.Marshal(map[string]any{
			"ok":            true,
			"removed_count": len(out.RemovedMemories),
			"blocklist_id":  out.BlocklistItem.ID,
			"revision_id":   out.Revision.ID,
		})
		return agent.ToolExecutionResult{
			Content:      string(payload),
			Summary:      out.Event.Summary,
			MemoryEvents: []protocol.MemoryEventDTO{out.Event},
		}, nil

	default:
		return agent.ToolExecutionResult{Content: fmt.Sprintf("unsupported tool %q", call.Name), IsError: true}, fmt.Errorf("unsupported tool %q", call.Name)
	}
}

var (
	reExplicitGlobalPrefer = regexp.MustCompile(`(?i)^\s*(?:以后所有\s*bot\s*都|以后所有助理都|所有\s*bot\s*都|全局偏好[：:])\s*(.+)$`)
	reExplicitRemember     = regexp.MustCompile(`(?i)^\s*(?:请)?(?:记住|记一下|remember)\s*[：:]?\s*(.+)$`)
	reExplicitForget       = regexp.MustCompile(`(?i)^\s*(?:请)?(?:忘掉|忘记|删除关于|forget(?:\s+about)?)\s*[：:]?\s*(.+)$`)
)

// ApplyExplicitFallback handles synchronous memory commands for models where supports_tools=false.
func (s *Service) ApplyExplicitFallback(ctx context.Context, userID, botID, userMsgID, text string) ([]protocol.MemoryEventDTO, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, nil
	}

	if m := reExplicitForget.FindStringSubmatch(trimmed); len(m) == 2 {
		query := strings.TrimSpace(m[1])
		if query == "" {
			return nil, nil
		}
		out, err := s.ForgetMemories(ctx, ForgetInput{
			UserID:           userID,
			Scope:            protocol.MemoryScopeAll,
			BotID:            &botID,
			Query:            query,
			Actor:            protocol.MemoryActorUser,
			SourceMessageID:  &userMsgID,
			TriggerMessageID: &userMsgID,
		})
		if err != nil {
			return nil, err
		}
		return []protocol.MemoryEventDTO{out.Event}, nil
	}

	if m := reExplicitGlobalPrefer.FindStringSubmatch(trimmed); len(m) == 2 {
		fact := strings.TrimSpace(m[1])
		if fact == "" {
			return nil, nil
		}
		out, err := s.UpsertMemory(ctx, UpsertInput{
			UserID:           userID,
			Scope:            protocol.MemoryScopeGlobal,
			Content:          fact,
			Source:           protocol.MemorySourceExplicit,
			Actor:            protocol.MemoryActorUser,
			SourceMessageID:  &userMsgID,
			TriggerMessageID: &userMsgID,
		})
		if err != nil {
			return nil, err
		}
		if out.SkippedByUndo {
			return nil, nil
		}
		return []protocol.MemoryEventDTO{out.Event}, nil
	}

	if m := reExplicitRemember.FindStringSubmatch(trimmed); len(m) == 2 {
		fact := strings.TrimSpace(m[1])
		if fact == "" {
			return nil, nil
		}
		scope := protocol.MemoryScopeBot
		var bPtr *string = &botID
		lower := strings.ToLower(fact)
		if strings.Contains(lower, "所有bot") || strings.Contains(lower, "所有 bot") || strings.Contains(lower, "全局") {
			scope = protocol.MemoryScopeGlobal
			bPtr = nil
		}
		out, err := s.UpsertMemory(ctx, UpsertInput{
			UserID:           userID,
			Scope:            scope,
			BotID:            bPtr,
			Content:          fact,
			Source:           protocol.MemorySourceExplicit,
			Actor:            protocol.MemoryActorUser,
			SourceMessageID:  &userMsgID,
			TriggerMessageID: &userMsgID,
		})
		if err != nil {
			return nil, err
		}
		if out.SkippedByUndo {
			return nil, nil
		}
		return []protocol.MemoryEventDTO{out.Event}, nil
	}

	return nil, nil
}
