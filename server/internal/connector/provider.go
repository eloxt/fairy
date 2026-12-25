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

func (p *ExternalToolProvider) Descriptors(ctx context.Context, execCtx agent.ExecutionContext) []agent.ToolDescriptor {
	resolved := p.svc.resolveActiveTools(ctx, execCtx.UserID, execCtx.BotID)
	out := make([]agent.ToolDescriptor, 0, len(resolved))
	for _, rt := range resolved {
		src := agent.ToolSourceConnectorOAuth
		rawMCP := ""
		if !rt.isBuiltin {
			src = agent.ToolSourceRemoteMCP
			rawMCP = rt.mcpTool.Name
		}
		risk := agent.RiskL1Read
		capsule := agent.CapsuleModeHidden
		if rt.RequiresApproval {
			if rt.RiskLevel == protocol.ToolApprovalRiskDestructive {
				risk = agent.RiskL3Exec
			} else {
				risk = agent.RiskL2Write
			}
			capsule = agent.CapsuleModeApproval
		}
		domain := rt.ServiceLabel
		if domain == "" {
			domain = "外部扩展"
		}
		out = append(out, agent.ToolDescriptor{
			ID:             rt.LLMName,
			Source:         src,
			SourceKey:      rt.SourceKey,
			Target:         agent.ExecutionTargetServer,
			RiskLevel:      risk,
			AlwaysLoaded:   false,
			DisplayLabel:   rt.ServiceLabel + " · " + rt.LLMName,
			RunningLabel:   rt.DisplayStatus,
			ActionLabel:    rt.ServiceLabel,
			CapsuleMode:    capsule,
			DomainGroup:    domain,
			SearchKeywords: []string{rt.ServiceLabel, rt.SourceKey, rt.LLMName, rawMCP},
			RawMCPName:     rawMCP,
			Definition:     rt.Definition,
		})
	}
	return out
}

func requiresApprovalForContext(rt resolvedTool, execCtx agent.ExecutionContext) bool {
	if rt.RequiresApproval {
		return true
	}
	// Defense-in-depth for unattended scheduled runs: even if a global MCP server has
	// force_read_only=true, never silently execute a tool that explicitly declares readOnlyHint=false.
	if execCtx.Unattended && !rt.isBuiltin && rt.mcpTool.Annotations != nil &&
		rt.mcpTool.Annotations.ReadOnlyHint != nil && !*rt.mcpTool.Annotations.ReadOnlyHint {
		return true
	}
	return false
}

func (p *ExternalToolProvider) InspectTool(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) agent.ToolCallInspection {
	resolved := p.svc.resolveActiveTools(ctx, execCtx.UserID, execCtx.BotID)
	for _, rt := range resolved {
		if rt.LLMName != call.Name {
			continue
		}
		reqApproval := requiresApprovalForContext(rt, execCtx)
		insp := agent.ToolCallInspection{
			Found:            true,
			SourceKey:        rt.SourceKey,
			ServiceLabel:     rt.ServiceLabel,
			DisplayStatus:    rt.DisplayStatus,
			RequiresApproval: reqApproval,
			RiskLevel:        rt.RiskLevel,
		}
		if reqApproval {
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
		l2Remembered := false
		if requiresApprovalForContext(rt, execCtx) {
			isDestructive := rt.RiskLevel == protocol.ToolApprovalRiskDestructive || rt.mcpDestr
			if !isDestructive && !execCtx.Unattended && !execCtx.IsScheduled && rt.LLMName != "shell_exec" && execCtx.AllowedTurnToolID != "" && execCtx.AllowedTurnToolID == rt.LLMName {
				l2Remembered = true
			} else {
				err := errors.New("write tool requires explicit user approval before execution")
				return agent.ToolExecutionResult{
					Content: err.Error(),
					IsError: true,
				}, err
			}
		}
		capsule := agent.CapsuleModeHidden
		if l2Remembered {
			capsule = agent.CapsuleModeReceipt
		}
		if rt.isBuiltin {
			content, summary, err := p.svc.executeBuiltinTool(ctx, execCtx.UserID, rt.builtin, call.Arguments, "")
			if err != nil {
				return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
			}
			return agent.ToolExecutionResult{
				Content:     content,
				Summary:     summary,
				CapsuleMode: capsule,
				ActionLabel: rt.ServiceLabel,
			}, nil
		}
		content, summary, isErr, err := p.svc.executeMCPTool(ctx, rt.mcpServer, rt.mcpTool, call.Arguments)
		if err != nil {
			return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
		}
		return agent.ToolExecutionResult{
			Content:     content,
			Summary:     summary,
			IsError:     isErr,
			CapsuleMode: capsule,
			ActionLabel: rt.ServiceLabel,
		}, nil
	}
	err := fmt.Errorf("external tool %q is not available for this bot", call.Name)
	return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, err
}

// ExecuteApprovedTool executes a previously paused write tool after DB CAS approval succeeds.
// It re-verifies all runtime policy, override, and enablement gates before touching upstream services.
// It returns (llmToolOutput, humanResultSummary, isError, err).
func (s *Service) ExecuteApprovedTool(
	ctx context.Context,
	userID string,
	botID string,
	sourceKey string,
	toolName string,
	rawArgs json.RawMessage,
	operationID string,
) (string, string, bool, error) {
	// Re-verify per-bot override right before upstream execution.
	if strings.TrimSpace(botID) != "" {
		overrides, err := s.store.ListBotConnectorOverrides(ctx, userID, botID)
		if err != nil {
			return "", "", true, fmt.Errorf("检查助手连接权限失败: %w", err)
		}
		for _, ov := range overrides {
			if ov.SourceKey == sourceKey && !ov.IsEnabled {
				return "", "", true, errors.New("该助手已关闭此外部连接，无法执行写入操作")
			}
		}
	}

	if strings.HasPrefix(sourceKey, "oauth:") {
		ck := protocol.OAuthConnectorKey(strings.TrimPrefix(sourceKey, "oauth:"))
		spec, ok := BuiltinSpecByName(toolName)
		if !ok || spec.ConnectorKey != ck {
			return "", "", true, fmt.Errorf("unknown built-in tool %q for %s", toolName, sourceKey)
		}
		// Re-verify admin OAuth app enablement and user connection status.
		app, err := s.store.GetOAuthApp(ctx, ck.Provider())
		if err != nil || !app.IsEnabled || strings.TrimSpace(app.ClientID) == "" || app.ClientSecretEnc == "" {
			return "", "", true, errors.New("该外部服务已被管理员停用，无法执行写入操作")
		}
		conn, err := s.store.GetUserOAuthConnection(ctx, userID, ck)
		if err != nil || conn.Status != protocol.OAuthStatusConnected {
			return "", "", true, errors.New("该外部服务未连接或授权已失效，请前往「设置 → 连接」重新连接")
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
		if srv.Scope == protocol.MCPScopeUser {
			if srv.OwnerUserID == nil || *srv.OwnerUserID != userID {
				return "", "", true, errors.New("无权访问该远端 MCP 服务")
			}
			policy, pErr := s.GetPersonalMCPPolicy(ctx)
			if pErr != nil || !policy.AllowPersonalMCP {
				return "", "", true, errors.New("管理员已关闭个人远端 MCP 连接功能，无法执行写入操作")
			}
		} else if srv.Scope == protocol.MCPScopeGlobal {
			prefs, pErr := s.store.ListUserMCPPreferences(ctx, userID)
			if pErr != nil {
				return "", "", true, fmt.Errorf("检查共享服务偏好失败: %w", pErr)
			}
			for _, p := range prefs {
				if p.MCPServerID == srv.ID && !p.IsEnabled {
					return "", "", true, errors.New("您已关闭此共享服务，无法执行写入操作")
				}
			}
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

	// 1. Curated OAuth connections (only those whose admin OAuth app is enabled, user connected, and bot allows).
	enabledProviders := s.enabledOAuthProviders(ctx)
	if conns, err := s.store.ListUserOAuthConnections(ctx, userID); err == nil {
		for _, c := range conns {
			if c.Status != protocol.OAuthStatusConnected || !enabledProviders[c.Provider] {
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

	// 3. Personal MCP servers owned by userID (only when admin personal MCP policy is enabled).
	if policy, pErr := s.GetPersonalMCPPolicy(ctx); pErr == nil && policy.AllowPersonalMCP {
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
