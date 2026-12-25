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
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// FixedMemoryToolDefinitions returns the deterministic, Prompt-Cache-friendly memory tool schemas:
// memory_search (read-only capsule), memory_upsert (silent), and memory_forget (silent).
func FixedMemoryToolDefinitions() []llm.ToolDefinition {
	return []llm.ToolDefinition{
		{
			Name:        "memory_search",
			Description: "Search the user's long-term memories (hot profile, archived cold memories, and past topic segments) by query when you need to recall past context or preferences.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "Keywords or question describing what to recall from long-term memory.",
					},
					"scope": map[string]any{
						"type":        "string",
						"enum":        []string{"all", "global", "bot"},
						"description": "Scope to search: 'all' (default), 'global', or 'bot'.",
						"default":     "all",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum number of results to return (default 6, max 15).",
						"default":     6,
					},
				},
				"required": []string{"query"},
			},
		},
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

func (p *InternalToolProvider) Descriptors(_ context.Context, _ agent.ExecutionContext) []agent.ToolDescriptor {
	defs := FixedMemoryToolDefinitions()
	out := make([]agent.ToolDescriptor, 0, len(defs))
	for _, d := range defs {
		desc := agent.ToolDescriptor{
			ID:           d.Name,
			Source:       agent.ToolSourceBuiltinCloud,
			SourceKey:    "internal:memory",
			Target:       agent.ExecutionTargetServer,
			RiskLevel:    agent.RiskL1Read,
			AlwaysLoaded: true,
			DomainGroup:  "记忆",
			Definition:   d,
		}
		switch d.Name {
		case "memory_search":
			desc.DisplayLabel = "检索历史记忆"
			desc.RunningLabel = "正在检索历史记忆…"
			desc.ActionLabel = "查阅了历史记忆"
			desc.CapsuleMode = agent.CapsuleModeReadGroup
		default:
			// PM-1: memory_upsert & memory_forget stay strictly silent (hidden from chat capsule/toast).
			desc.DisplayLabel = d.Name
			desc.CapsuleMode = agent.CapsuleModeHidden
		}
		out = append(out, desc)
	}
	return out
}

func (p *InternalToolProvider) InspectTool(_ context.Context, _ agent.ExecutionContext, call llm.ToolCall) agent.ToolCallInspection {
	switch call.Name {
	case "memory_search":
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        "internal:memory",
			ServiceLabel:     "历史记忆",
			DisplayStatus:    "正在检索历史记忆…",
			RequiresApproval: false,
		}
	case "memory_upsert", "memory_forget":
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        "internal:memory",
			ServiceLabel:     "记忆",
			DisplayStatus:    "",
			RequiresApproval: false,
		}
	default:
		return agent.ToolCallInspection{}
	}
}

func (p *InternalToolProvider) Execute(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	switch call.Name {
	case "memory_search":
		var args struct {
			Query string `json:"query"`
			Scope string `json:"scope"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		query := strings.TrimSpace(args.Query)
		if query == "" {
			return agent.ToolExecutionResult{Content: "query is required", IsError: true}, fmt.Errorf("query is required")
		}
		limit := args.Limit
		if limit <= 0 {
			limit = 6
		}
		if limit > 15 {
			limit = 15
		}
		now := p.svc.now()
		var botPtr *string
		if execCtx.BotID != "" && args.Scope != string(protocol.MemoryScopeGlobal) {
			b := execCtx.BotID
			botPtr = &b
		}
		var queryVec []float32
		if p.svc.embedder != nil {
			if vecs, err := p.svc.embedder.EmbedAndBill(ctx, execCtx.UserID, botPtr, nil, []string{query}); err == nil && len(vecs) > 0 {
				queryVec = vecs[0]
			}
		}

		type hitItem struct {
			Source  string  `json:"source"`
			Scope   string  `json:"scope,omitempty"`
			Content string  `json:"content"`
			Score   float64 `json:"score,omitempty"`
		}
		var hits []hitItem
		seen := make(map[string]struct{})
		addHit := func(src, scope, content string, score float64) {
			c := strings.TrimSpace(content)
			if c == "" {
				return
			}
			key := src + "|" + c
			if _, ok := seen[key]; ok {
				return
			}
			seen[key] = struct{}{}
			hits = append(hits, hitItem{Source: src, Scope: scope, Content: c, Score: score})
		}

		// 1. Search active hot memories matching query tokens.
		qLower := strings.ToLower(query)
		qTerms := strings.Fields(qLower)
		hotTier := protocol.MemoryTierHot
		if args.Scope != string(protocol.MemoryScopeBot) {
			if gHot, err := p.svc.store.ListMemories(ctx, store.MemoryFilter{
				UserID:   execCtx.UserID,
				Scope:    protocol.MemoryScopeGlobal,
				Tier:     &hotTier,
				Statuses: []protocol.MemoryStatus{protocol.MemoryStatusActive},
				Now:      now,
			}); err == nil {
				for _, m := range gHot {
					if matchesMemoryQuery(m.Content, qLower, qTerms) {
						addHit("hot_memory", "global", m.Content, 1.0)
					}
				}
			}
		}
		if botPtr != nil && args.Scope != string(protocol.MemoryScopeGlobal) {
			if bHot, err := p.svc.store.ListMemories(ctx, store.MemoryFilter{
				UserID:   execCtx.UserID,
				Scope:    protocol.MemoryScopeBot,
				BotID:    botPtr,
				Tier:     &hotTier,
				Statuses: []protocol.MemoryStatus{protocol.MemoryStatusActive},
				Now:      now,
			}); err == nil {
				for _, m := range bHot {
					if matchesMemoryQuery(m.Content, qLower, qTerms) {
						addHit("hot_memory", "bot", m.Content, 1.0)
					}
				}
			}
		}

		// 2. Hybrid search across archived cold memories.
		if coldHits, err := p.svc.store.SearchColdMemoriesHybrid(ctx, execCtx.UserID, botPtr, query, queryVec, now, limit); err == nil {
			for _, h := range coldHits {
				if args.Scope == string(protocol.MemoryScopeGlobal) && h.Memory.Scope() != protocol.MemoryScopeGlobal {
					continue
				}
				if args.Scope == string(protocol.MemoryScopeBot) && h.Memory.Scope() != protocol.MemoryScopeBot {
					continue
				}
				addHit("cold_memory", string(h.Memory.Scope()), h.Memory.Content, h.Score)
			}
		}

		// 3. Hybrid search across closed topic segments (current bot).
		if botPtr != nil && args.Scope != string(protocol.MemoryScopeGlobal) {
			if segHits, err := p.svc.store.SearchTopicSegmentsHybrid(ctx, execCtx.UserID, *botPtr, query, queryVec, limit); err == nil {
				for _, h := range segHits {
					addHit("topic_segment", "bot", h.Segment.Summary, h.Score)
				}
			}
		}

		if len(hits) > limit {
			hits = hits[:limit]
		}
		payload, _ := json.Marshal(map[string]any{
			"query":   query,
			"count":   len(hits),
			"results": hits,
		})
		return agent.ToolExecutionResult{
			Content:      string(payload),
			Summary:      fmt.Sprintf("已检索历史记忆，命中 %d 条相关记录", len(hits)),
			CapsuleMode:  agent.CapsuleModeReadGroup,
			RunningLabel: "正在检索历史记忆…",
			ActionLabel:  "查阅了历史记忆",
		}, nil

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
			CapsuleMode:  agent.CapsuleModeHidden,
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
			CapsuleMode:  agent.CapsuleModeHidden,
		}, nil

	default:
		return agent.ToolExecutionResult{Content: fmt.Sprintf("unsupported tool %q", call.Name), IsError: true}, fmt.Errorf("unsupported tool %q", call.Name)
	}
}

func matchesMemoryQuery(content, qLower string, qTerms []string) bool {
	cLower := strings.ToLower(content)
	if strings.Contains(cLower, qLower) {
		return true
	}
	for _, t := range qTerms {
		if len(t) >= 2 && strings.Contains(cLower, t) {
			return true
		}
	}
	return false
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
