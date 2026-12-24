package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/mcpclient"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type resolvedTool struct {
	SourceKey        string
	ServiceLabel     string
	LLMName          string
	Definition       llm.ToolDefinition
	DisplayStatus    string
	RequiresApproval bool
	RiskLevel        protocol.ToolApprovalRiskLevel

	isBuiltin  bool
	builtin    BuiltinToolSpec
	mcpServer  store.MCPServer
	mcpTool    protocol.MCPToolMeta
	mcpDestr   bool
}

// ExternalToolProvider bridges curated OAuth connectors and remote MCP servers into agent.TurnExecutor.
type ExternalToolProvider struct {
	svc *Service
}

func (s *Service) NewToolProvider() *ExternalToolProvider {
	return &ExternalToolProvider{svc: s}
}

func (p *ExternalToolProvider) Name() string {
	return "external_connectors"
}

func (p *ExternalToolProvider) Definitions(ctx context.Context, execCtx agent.ExecutionContext) []llm.ToolDefinition {
	resolved := p.svc.resolveActiveTools(ctx, execCtx.UserID, execCtx.BotID)
	out := make([]llm.ToolDefinition, 0, len(resolved))
	for _, rt := range resolved {
		out = append(out, rt.Definition)
	}
	return out
}

func (p *ExternalToolProvider) InspectTool(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) agent.ToolCallInspection {
	resolved := p.svc.resolveActiveTools(ctx, execCtx.UserID, execCtx.BotID)
	for _, rt := range resolved {
		if rt.LLMName != call.Name {
			continue
		}
		insp := agent.ToolCallInspection{
			Found:            true,
			SourceKey:        rt.SourceKey,
			ServiceLabel:     rt.ServiceLabel,
			DisplayStatus:    rt.DisplayStatus,
			RequiresApproval: rt.RequiresApproval,
			RiskLevel:        rt.RiskLevel,
		}
		if rt.RequiresApproval {
			if rt.isBuiltin {
				title, fields, risk := HumanizeBuiltinApproval(rt.builtin, call.Arguments)
				insp.HumanTitle = title
				insp.HumanFields = fields
				insp.RiskLevel = risk
			} else {
				title, fields, risk := HumanizeMCPApproval(rt.mcpServer.Name, rt.mcpTool, rt.mcpDestr, call.Arguments)
				insp.HumanTitle = title
				insp.HumanFields = fields
				insp.RiskLevel = risk
			}
		}
		return insp
	}
	return agent.ToolCallInspection{}
}

func (p *ExternalToolProvider) Execute(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	resolved := p.svc.resolveActiveTools(ctx, execCtx.UserID, execCtx.BotID)
	for _, rt := range resolved {
		if rt.LLMName != call.Name {
			continue
		}
		if rt.RequiresApproval {
			err := errors.New("write tool requires explicit user approval before execution")
			return agent.ToolExecutionResult{
				Content: err.Error(),
				IsError: true,
			}, err
		}
		if rt.isBuiltin {
			content, summary, err := p.svc.executeBuiltinTool(ctx, execCtx.UserID, rt.builtin, call.Arguments, "")
			if err != nil {
				return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
			}
			return agent.ToolExecutionResult{Content: content, Summary: summary}, nil
		}
		content, summary, isErr, err := p.svc.executeMCPTool(ctx, rt.mcpServer, rt.mcpTool, call.Arguments)
		if err != nil {
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		return agent.ToolExecutionResult{Content: content, Summary: summary, IsError: isErr}, nil
	}
	err := fmt.Errorf("external tool %q is not available for this bot", call.Name)
	return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
}

// ExecuteApprovedTool executes a previously paused write tool after DB CAS approval succeeds.
// It returns (llmToolOutput, humanResultSummary, isError, err).
func (s *Service) ExecuteApprovedTool(
	ctx context.Context,
	userID string,
	sourceKey string,
	toolName string,
	rawArgs json.RawMessage,
	operationID string,
) (string, string, bool, error) {
	if strings.HasPrefix(sourceKey, "oauth:") {
		ck := protocol.OAuthConnectorKey(strings.TrimPrefix(sourceKey, "oauth:"))
		spec, ok := BuiltinSpecByName(toolName)
		if !ok || spec.ConnectorKey != ck {
			return "", "", true, fmt.Errorf("unknown built-in tool %q for %s", toolName, sourceKey)
		}
		content, summary, err := s.executeBuiltinTool(ctx, userID, spec, rawArgs, operationID)
		if err != nil {
			return err.Error(), "", true, err
		}
		return content, summary, false, nil
	}

	if strings.HasPrefix(sourceKey, "mcp:") {
		serverID := strings.TrimPrefix(sourceKey, "mcp:")
		srv, err := s.store.GetMCPServerByID(ctx, serverID)
		if err != nil {
			return "", "", true, fmt.Errorf("remote MCP server not found: %w", err)
		}
		if !srv.IsEnabled {
			return "", "", true, errors.New("该远端 MCP 服务已被停用")
		}
		if srv.Scope == protocol.MCPScopeUser && (srv.OwnerUserID == nil || *srv.OwnerUserID != userID) {
			return "", "", true, errors.New("无权访问该远端 MCP 服务")
		}
		var targetTool *protocol.MCPToolMeta
		for i := range srv.DiscoveredTools {
			t := srv.DiscoveredTools[i]
			if mcpclient.SafeToolName(srv.ID, t.Name) == toolName || t.Name == toolName {
				cp := t
				targetTool = &cp
				break
			}
		}
		if targetTool == nil {
			return "", "", true, fmt.Errorf("remote MCP tool %q not found on server %s", toolName, srv.Name)
		}
		return s.executeMCPTool(ctx, srv, *targetTool, rawArgs)
	}

	return "", "", true, fmt.Errorf("unsupported connector source_key %q", sourceKey)
}

func (s *Service) executeMCPTool(ctx context.Context, srv store.MCPServer, tool protocol.MCPToolMeta, rawArgs json.RawMessage) (string, string, bool, error) {
	client, err := s.newMCPClientForServer(srv)
	if err != nil {
		return err.Error(), "", true, err
	}
	text, isErr, err := client.CallTool(ctx, tool.Name, rawArgs)
	if err != nil {
		return err.Error(), "", true, err
	}
	summary := truncateRunes(strings.TrimSpace(text), 140)
	if summary == "" {
		if isErr {
			summary = fmt.Sprintf("%s 返回错误", srv.Name)
		} else {
			summary = fmt.Sprintf("已在 %s 完成操作", srv.Name)
		}
	}
	return text, summary, isErr, nil
}

// resolveActiveTools returns all tools enabled for (userID, botID) sorted deterministically
// by (source_key ASC, tool_name ASC) to protect LLM Prompt Caching prefixes.
func (s *Service) resolveActiveTools(ctx context.Context, userID, botID string) []resolvedTool {
	if userID == "" || botID == "" {
		return nil
	}
	overrides, err := s.store.ListBotConnectorOverrides(ctx, userID, botID)
	if err != nil {
		return nil
	}
	overrideMap := make(map[string]bool, len(overrides))
	for _, ov := range overrides {
		overrideMap[ov.SourceKey] = ov.IsEnabled
	}
	botAllows := func(sourceKey string) bool {
		if v, ok := overrideMap[sourceKey]; ok {
			return v
		}
		return true
	}

	var out []resolvedTool

	// 1. Curated OAuth connections (only those currently connected + enabled for this bot).
	if conns, err := s.store.ListUserOAuthConnections(ctx, userID); err == nil {
		for _, c := range conns {
			if c.Status != protocol.OAuthStatusConnected {
				continue
			}
			sk := c.ConnectorKey.SourceKey()
			if !botAllows(sk) {
				continue
			}
			for _, spec := range builtinCatalogByConnector[c.ConnectorKey] {
				out = append(out, resolvedTool{
					SourceKey:        sk,
					ServiceLabel:     spec.ServiceLabel,
					LLMName:          spec.Name,
					Definition:       spec.ToLLMDefinition(),
					DisplayStatus:    spec.DisplayStatus,
					RequiresApproval: spec.RequiresApproval,
					RiskLevel:        spec.RiskLevel,
					isBuiltin:        true,
					builtin:          spec,
				})
			}
		}
	}

	// 2. Global shared MCP servers (admin enabled + user preference not false + bot override not false).
	prefs, _ := s.store.ListUserMCPPreferences(ctx, userID)
	prefMap := make(map[string]bool, len(prefs))
	for _, p := range prefs {
		prefMap[p.MCPServerID] = p.IsEnabled
	}
	if globalServers, err := s.store.ListMCPServers(ctx, protocol.MCPScopeGlobal, nil); err == nil {
		for _, srv := range globalServers {
			if !srv.IsEnabled || len(srv.DiscoveredTools) == 0 {
				continue
			}
			if pref, ok := prefMap[srv.ID]; ok && !pref {
				continue
			}
			sk := protocol.MCPSourceKey(srv.ID)
			if !botAllows(sk) {
				continue
			}
			out = append(out, buildResolvedMCPTools(srv, sk)...)
		}
	}

	// 3. Personal MCP servers owned by userID (enabled + bot override not false).
	uid := userID
	if personalServers, err := s.store.ListMCPServers(ctx, protocol.MCPScopeUser, &uid); err == nil {
		for _, srv := range personalServers {
			if !srv.IsEnabled || len(srv.DiscoveredTools) == 0 {
				continue
			}
			sk := protocol.MCPSourceKey(srv.ID)
			if !botAllows(sk) {
				continue
			}
			out = append(out, buildResolvedMCPTools(srv, sk)...)
		}
	}

	// Strict deterministic sort: (source_key ASC, tool_name ASC).
	sort.Slice(out, func(i, j int) bool {
		if out[i].SourceKey != out[j].SourceKey {
			return out[i].SourceKey < out[j].SourceKey
		}
		return out[i].LLMName < out[j].LLMName
	})
	return out
}

func buildResolvedMCPTools(srv store.MCPServer, sourceKey string) []resolvedTool {
	out := make([]resolvedTool, 0, len(srv.DiscoveredTools))
	for _, tool := range srv.DiscoveredTools {
		safeName := mcpclient.SafeToolName(srv.ID, tool.Name)
		reqApproval, isDestr := mcpclient.ClassifyMCPToolWrite(srv, tool)
		risk := protocol.ToolApprovalRiskWrite
		if isDestr {
			risk = protocol.ToolApprovalRiskDestructive
		}
		params := tool.InputSchema
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		desc := strings.TrimSpace(tool.Description)
		if desc == "" {
			desc = fmt.Sprintf("Tool %s from %s", tool.Name, srv.Name)
		}
		out = append(out, resolvedTool{
			SourceKey:    sourceKey,
			ServiceLabel: srv.Name,
			LLMName:      safeName,
			Definition: llm.ToolDefinition{
				Name:        safeName,
				Description: desc,
				InputSchema: params,
			},
			DisplayStatus:    fmt.Sprintf("正在使用 %s…", srv.Name),
			RequiresApproval: reqApproval,
			RiskLevel:        risk,
			isBuiltin:        false,
			mcpServer:        srv,
			mcpTool:          tool,
			mcpDestr:         isDestr,
		})
	}
	return out
}
