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
					"include_history": map[string]any{
						"type":        "boolean",
						"description": "Set true to include historical superseded fact versions and evolution timelines (default false).",
						"default":     false,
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
					"kind": map[string]any{
						"type":        "string",
						"enum":        []string{"profile", "procedural", "semantic", "episodic"},
						"description": "Optional cognitive memory category: 'profile' (stable user identity), 'procedural' (persistent reply/workflow preferences), 'semantic' (facts/knowledge), or 'episodic' (temporary events).",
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
			DomainGroup:  "Memory",
			Definition:   d,
		}
		switch d.Name {
		case "memory_search":
			desc.DisplayLabel = "search memories"
			desc.RunningLabel = "正在检索历史记忆…"
			desc.ActionLabel = "查阅了历史记忆"
			desc.CapsuleMode = agent.CapsuleModeHidden
		case "memory_upsert":
			// PM-1: memory_upsert & memory_forget stay strictly silent (hidden from chat capsule/toast).
			desc.DisplayLabel = "save memory"
			desc.CapsuleMode = agent.CapsuleModeHidden
		case "memory_forget":
			desc.DisplayLabel = "forget memory"
			desc.CapsuleMode = agent.CapsuleModeHidden
		default:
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
			Query          string `json:"query"`
			Scope          string `json:"scope"`
			Limit          int    `json:"limit"`
			IncludeHistory bool   `json:"include_history"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		query := strings.TrimSpace(ExtractPureUserText(args.Query))
		if query == "" {
			query = strings.TrimSpace(args.Query)
		}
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
			Source         string                `json:"source"`
			Scope          string                `json:"scope,omitempty"`
			Content        string                `json:"content"`
			EvolutionChain []EvolutionChainEntry `json:"evolution_chain,omitempty"`
		}
		var hits []hitItem
		seen := make(map[string]struct{})
		seenFactGroups := make(map[string]struct{})
		touchedMemIDs := make([]string, 0, limit)
		addHit := func(src, scope, content string, chain []EvolutionChainEntry) {
			c := strings.TrimSpace(content)
			if c == "" {
				return
			}
			key := src + "|" + c
			if _, ok := seen[key]; ok {
				return
			}
			seen[key] = struct{}{}
			hits = append(hits, hitItem{
				Source:         src,
				Scope:          scope,
				Content:        c,
				EvolutionChain: chain,
			})
		}

		searchScope := protocol.MemoryScopeAll
		switch strings.ToLower(strings.TrimSpace(args.Scope)) {
		case string(protocol.MemoryScopeGlobal):
			searchScope = protocol.MemoryScopeGlobal
		case string(protocol.MemoryScopeBot):
			searchScope = protocol.MemoryScopeBot
		}

		// 1. V2.8 multi-dimensional cognitive hybrid search across hot + cold memories
		//    (Mode A: valid_until IS NULL; Mode B when include_history=true: active + superseded + evolution_chain).
		if v28Res, err := p.svc.SearchMemoriesV28(ctx, SearchV28Input{
			UserID:         execCtx.UserID,
			BotID:          botPtr,
			Scope:          searchScope,
			Tiers:          []protocol.MemoryTier{protocol.MemoryTierHot, protocol.MemoryTierCold},
			Query:          query,
			QueryVec:       queryVec,
			IncludeHistory: args.IncludeHistory,
			TopK:           limit,
			TouchAccess:    false, // touch strictly the final capped memory IDs below
		}); err == nil {
			for _, h := range v28Res.Hits {
				src := "cold_memory"
				if h.Memory.Tier == protocol.MemoryTierHot {
					src = "hot_memory"
				}
				var chainDTO []EvolutionChainEntry
				if args.IncludeHistory {
					gid := strings.TrimSpace(h.Memory.FactGroupID)
					if gid == "" {
						gid = h.Memory.ID
					}
					if _, dupG := seenFactGroups[gid]; dupG {
						continue
					}
					seenFactGroups[gid] = struct{}{}
					if rawChain := v28Res.EvolutionChains[gid]; len(rawChain) >= 2 || h.Memory.Status == protocol.MemoryStatusSuperseded {
						chainDTO = BuildEvolutionChainDTO(rawChain)
					}
				}
				addHit(src, string(h.Memory.Scope()), h.Memory.Content, chainDTO)
				if len(hits) <= limit {
					touchedMemIDs = append(touchedMemIDs, h.Memory.ID)
				}
			}
		}

		// 2. Hybrid search across closed topic segments (current bot).
		if botPtr != nil && args.Scope != string(protocol.MemoryScopeGlobal) {
			if segHits, err := p.svc.store.SearchTopicSegmentsHybrid(ctx, execCtx.UserID, *botPtr, query, queryVec, limit); err == nil {
				for _, h := range segHits {
					addHit("topic_segment", "bot", h.Segment.Summary, nil)
				}
			}
		}

		if len(hits) > limit {
			hits = hits[:limit]
		}
		if len(touchedMemIDs) > 0 {
			p.svc.TouchMemoryAccessAsync(ctx, execCtx.UserID, touchedMemIDs)
		}

		payload, _ := json.Marshal(map[string]any{
			"query":           query,
			"include_history": args.IncludeHistory,
			"count":           len(hits),
			"results":         hits,
		})
		return agent.ToolExecutionResult{
			Content:      string(payload),
			Summary:      fmt.Sprintf("已检索历史记忆，命中 %d 条相关记录", len(hits)),
			CapsuleMode:  agent.CapsuleModeHidden,
			RunningLabel: "正在检索历史记忆…",
			ActionLabel:  "查阅了历史记忆",
		}, nil

	case "memory_upsert":
		var args struct {
			Scope          protocol.MemoryScope `json:"scope"`
			Content        string               `json:"content"`
			Kind           string               `json:"kind"`
			ExpiresAt      string               `json:"expires_at"`
			Pin            bool                 `json:"pin"`
			TargetMemoryID string               `json:"target_memory_id"`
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
		var targetID *string
		if tid := strings.TrimSpace(args.TargetMemoryID); tid != "" {
			targetID = &tid
		}
		memKind := store.MemoryKind(strings.ToLower(strings.TrimSpace(args.Kind)))
		if !memKind.IsValid() {
			memKind = ""
		}
		out, err := p.svc.UpsertMemory(ctx, UpsertInput{
			UserID:           execCtx.UserID,
			Scope:            args.Scope,
			BotID:            botID,
			Content:          args.Content,
			MemoryKind:       memKind,
			Source:           protocol.MemorySourceExplicit,
			Actor:            protocol.MemoryActorAssistantTool,
			SourceMessageID:  triggerID,
			TriggerMessageID: triggerID,
			IsPinned:         args.Pin,
			ExpiresAt:        expiresAt,
			TargetMemoryID:   targetID,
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
