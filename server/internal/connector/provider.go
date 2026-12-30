package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/mcpclient"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type resolvedTool struct {
	SourceKey        string
	ServiceLabel     string
	Icon             string
	Color            string
	IconURL          string
	AppID            string
	LLMName          string
	Definition       llm.ToolDefinition
	DisplayStatus    string
	RequiresApproval bool
	RiskLevel        protocol.ToolApprovalRiskLevel

	isOAuth   bool
	oauthApp  store.OAuthConnectorApp
	mcpServer store.MCPServer
	mcpTool   protocol.MCPToolMeta
	mcpDestr  bool
}

// ExternalToolProvider bridges dynamic OAuth 2.1 MCP connectors and remote MCP servers into agent.TurnExecutor.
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
		src := agent.ToolSourceRemoteMCP
		if rt.isOAuth {
			src = agent.ToolSourceConnectorOAuth
		}
		rawMCP := rt.mcpTool.Name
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
			// DomainGroup feeds the LLM-facing <available_capabilities> block and tools_hash,
			// so keep it stable pure English regardless of client Accept-Language (V2.21 + V3.2).
			domain = "External Connectors"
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
	// Defense-in-depth for unattended scheduled runs: even if an admin global MCP server or
	// dynamic OAuth connector app has force_read_only=true, never silently execute a tool
	// that explicitly declares readOnlyHint=false.
	if execCtx.Unattended && rt.mcpTool.Annotations != nil &&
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
		if rt.Icon != "" || rt.Color != "" || rt.IconURL != "" || rt.AppID != "" {
			meta := map[string]any{
				"connector_icon":  rt.Icon,
				"connector_color": rt.Color,
			}
			if rt.IconURL != "" {
				meta["connector_icon_url"] = rt.IconURL
			}
			if rt.AppID != "" {
				meta["connector_app_id"] = rt.AppID
			}
			insp.UIMeta = meta
		}
		if reqApproval {
			title, fields, risk := HumanizeMCPApprovalForLocale(rt.ServiceLabel, rt.mcpTool, rt.mcpDestr, call.Arguments, httpx.LocaleFromContext(ctx))
			insp.HumanTitle = title
			insp.HumanFields = fields
			insp.RiskLevel = risk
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
		if rt.isOAuth {
			content, summary, isErr, err := p.svc.callUserOAuthMCPTool(ctx, execCtx.UserID, rt.oauthApp, rt.mcpTool.Name, call.Arguments)
			if err != nil {
				return agent.ToolExecutionResult{Content: content, IsError: true}, err
			}
			return agent.ToolExecutionResult{
				Content:     content,
				Summary:     summary,
				IsError:     isErr,
				CapsuleMode: capsule,
				ActionLabel: rt.ServiceLabel,
			}, nil
		}
		content, summary, isErr, err := p.svc.executeMCPTool(ctx, rt.mcpServer, rt.mcpTool, call.Arguments)
		if err != nil {
			return agent.ToolExecutionResult{Content: content, IsError: true}, err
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

// isMCPServerAllowedForBot verifies tenant ownership, bot-scope isolation, global preference,
// and personal MCP policy for a single MCP server before exposing tools or executing approved writes.
func isMCPServerAllowedForBot(
	srv store.MCPServer,
	userID string,
	botID string,
	policy protocol.PersonalMCPPolicyDTO,
	sharedPrefs map[string]bool,
) error {
	return isMCPServerAllowedForBotCtx(context.Background(), srv, userID, botID, policy, sharedPrefs)
}

func isMCPServerAllowedForBotCtx(
	ctx context.Context,
	srv store.MCPServer,
	userID string,
	botID string,
	policy protocol.PersonalMCPPolicyDTO,
	sharedPrefs map[string]bool,
) error {
	if !srv.IsEnabled {
		return errors.New(httpx.LocaleText(ctx, "该远端 MCP 服务已被停用", "This remote MCP server is disabled"))
	}
	switch srv.Scope {
	case protocol.MCPScopeGlobal:
		if pref, ok := sharedPrefs[srv.ID]; ok && !pref {
			return errors.New(httpx.LocaleText(ctx, "您已关闭此共享服务，无法执行写入操作", "You have disabled this shared service and cannot run write actions"))
		}
		return nil
	case protocol.MCPScopeUser:
		if srv.OwnerUserID == nil || *srv.OwnerUserID != userID {
			return errors.New(httpx.LocaleText(ctx, "无权访问该远端 MCP 服务", "You do not have access to this remote MCP server"))
		}
		if !policy.AllowPersonalMCP {
			return errors.New(httpx.LocaleText(ctx, "管理员已关闭个人远端 MCP 连接功能，无法执行写入操作", "Personal remote MCP connections are disabled by the administrator"))
		}
		return nil
	case protocol.MCPScopeBot:
		if srv.OwnerUserID == nil || *srv.OwnerUserID != userID || srv.BotID == nil || *srv.BotID != botID {
			return errors.New(httpx.LocaleText(ctx, "无权访问该助手专属外部连接", "You do not have access to this assistant-exclusive external connection"))
		}
		if !policy.AllowPersonalMCP {
			return errors.New(httpx.LocaleText(ctx, "管理员已关闭个人远端 MCP 连接功能，无法执行写入操作", "Personal remote MCP connections are disabled by the administrator"))
		}
		return nil
	default:
		return errors.New(httpx.LocaleText(ctx, "不支持的服务作用域", "Unsupported service scope"))
	}
}

// ExecuteApprovedTool executes a previously paused write tool after DB CAS approval succeeds.
// It re-verifies all runtime policy, scope isolation, and enablement gates before touching upstream services.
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
	if strings.HasPrefix(sourceKey, "oauth:") {
		appID := strings.TrimSpace(strings.TrimPrefix(sourceKey, "oauth:"))
		app, err := s.store.GetOAuthConnectorAppByID(ctx, appID)
		if err != nil || !app.IsEnabled {
			return "", "", true, errors.New(httpx.LocaleText(ctx, "该外部服务已被管理员停用，无法执行写入操作", "This external service has been disabled by the administrator"))
		}
		conn, err := s.store.GetUserOAuthConnection(ctx, userID, app.ID)
		if err != nil || conn.Status != protocol.OAuthStatusConnected {
			return "", "", true, errors.New(httpx.LocaleText(ctx, "该外部服务未连接或授权已失效，请前往「设置 → 连接」重新连接", "This external service is disconnected or its authorization expired; please reconnect in Settings → Connections"))
		}
		var targetTool *protocol.MCPToolMeta
		for i := range conn.DiscoveredTools {
			t := conn.DiscoveredTools[i]
			if mcpclient.SafeOAuthToolName(app.ID, t.Name) == toolName || t.Name == toolName {
				cp := t
				targetTool = &cp
				break
			}
		}
		if targetTool == nil {
			return "", "", true, fmt.Errorf("OAuth connector tool %q not found on %s", toolName, app.Name)
		}
		return s.callUserOAuthMCPTool(ctx, userID, app, targetTool.Name, rawArgs)
	}

	if strings.HasPrefix(sourceKey, "mcp:") {
		serverID := strings.TrimPrefix(sourceKey, "mcp:")
		srv, err := s.store.GetMCPServerByID(ctx, serverID)
		if err != nil {
			return "", "", true, fmt.Errorf("remote MCP server not found: %w", err)
		}
		var (
			policy      protocol.PersonalMCPPolicyDTO
			sharedPrefs map[string]bool
		)
		if srv.Scope == protocol.MCPScopeUser || srv.Scope == protocol.MCPScopeBot {
			p, pErr := s.GetPersonalMCPPolicy(ctx)
			if pErr != nil {
				return "", "", true, errors.New(httpx.LocaleText(ctx, "管理员已关闭个人远端 MCP 连接功能，无法执行写入操作", "Personal remote MCP connections are disabled by the administrator"))
			}
			policy = p
		} else if srv.Scope == protocol.MCPScopeGlobal {
			prefs, pErr := s.store.ListUserMCPPreferences(ctx, userID)
			if pErr != nil {
				return "", "", true, fmt.Errorf("check shared service preferences: %w", pErr)
			}
			sharedPrefs = make(map[string]bool, len(prefs))
			for _, p := range prefs {
				sharedPrefs[p.MCPServerID] = p.IsEnabled
			}
		}
		if err := isMCPServerAllowedForBotCtx(ctx, srv, userID, botID, policy, sharedPrefs); err != nil {
			return "", "", true, err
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
		msg := formatOutboundErrorCtx(ctx, err)
		return msg, "", true, errors.New(msg)
	}
	text, isErr, err := client.CallTool(ctx, tool.Name, rawArgs)
	if err != nil {
		msg := formatOutboundErrorCtx(ctx, err)
		return msg, "", true, errors.New(msg)
	}
	summary := truncateRunes(strings.TrimSpace(text), 140)
	if summary == "" {
		if isErr {
			summary = fmt.Sprintf(httpx.LocaleText(ctx, "%s 返回错误", "%s returned an error"), srv.Name)
		} else {
			summary = fmt.Sprintf(httpx.LocaleText(ctx, "已在 %s 完成操作", "Completed action in %s"), srv.Name)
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

	var out []resolvedTool
	isEn := httpx.IsEnglish(ctx)

	// 1. Dynamic OAuth 2.1 MCP apps (admin enabled + user connected + per-user tools discovered; always on for all bots).
	if apps, err := s.store.ListOAuthConnectorApps(ctx, true); err == nil && len(apps) > 0 {
		if conns, cErr := s.store.ListUserOAuthConnections(ctx, userID); cErr == nil && len(conns) > 0 {
			connByApp := make(map[string]store.UserOAuthConnection, len(conns))
			for _, c := range conns {
				if c.Status == protocol.OAuthStatusConnected && len(c.DiscoveredTools) > 0 {
					connByApp[c.AppID] = c
				}
			}
			for _, app := range apps {
				conn, ok := connByApp[app.ID]
				if !ok {
					continue
				}
				sk := protocol.OAuthAppSourceKey(app.ID)
				out = append(out, buildResolvedOAuthMCPTools(app, conn.DiscoveredTools, sk, isEn)...)
			}
		}
	}

	// 2. Global shared MCP servers (admin enabled + user preference not false; always on for all bots).
	prefs, _ := s.store.ListUserMCPPreferences(ctx, userID)
	prefMap := make(map[string]bool, len(prefs))
	for _, p := range prefs {
		prefMap[p.MCPServerID] = p.IsEnabled
	}
	if globalServers, err := s.store.ListMCPServers(ctx, protocol.MCPScopeGlobal, nil); err == nil {
		for _, srv := range globalServers {
			if len(srv.DiscoveredTools) == 0 {
				continue
			}
			if isMCPServerAllowedForBot(srv, userID, botID, protocol.PersonalMCPPolicyDTO{}, prefMap) != nil {
				continue
			}
			sk := protocol.MCPSourceKey(srv.ID)
			out = append(out, buildResolvedMCPTools(srv, sk, isEn)...)
		}
	}

	// 3 & 4. Personal (scope='user') and Bot-exclusive (scope='bot') MCP servers when admin policy allows.
	if policy, pErr := s.GetPersonalMCPPolicy(ctx); pErr == nil && policy.AllowPersonalMCP {
		uid := userID
		if personalServers, err := s.store.ListMCPServers(ctx, protocol.MCPScopeUser, &uid); err == nil {
			for _, srv := range personalServers {
				if len(srv.DiscoveredTools) == 0 {
					continue
				}
				if isMCPServerAllowedForBot(srv, userID, botID, policy, nil) != nil {
					continue
				}
				sk := protocol.MCPSourceKey(srv.ID)
				out = append(out, buildResolvedMCPTools(srv, sk, isEn)...)
			}
		}
		if botServers, err := s.store.ListBotMCPServers(ctx, userID, botID); err == nil {
			for _, srv := range botServers {
				if len(srv.DiscoveredTools) == 0 {
					continue
				}
				if isMCPServerAllowedForBot(srv, userID, botID, policy, nil) != nil {
					continue
				}
				sk := protocol.MCPSourceKey(srv.ID)
				out = append(out, buildResolvedMCPTools(srv, sk, isEn)...)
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

func buildResolvedOAuthMCPTools(app store.OAuthConnectorApp, tools []protocol.MCPToolMeta, sourceKey string, isEn bool) []resolvedTool {
	out := make([]resolvedTool, 0, len(tools))
	icon := protocol.NormalizeSceneIcon(app.Icon)
	color := protocol.NormalizeBotAvatarColor(app.Color)
	iconURL := protocol.OAuthAppIconURL(app.ID, app.IconUpdatedAt)
	displayStatus := fmt.Sprintf("正在使用 %s…", app.Name)
	if isEn {
		displayStatus = fmt.Sprintf("Using %s…", app.Name)
	}
	for _, tool := range tools {
		safeName := mcpclient.SafeOAuthToolName(app.ID, tool.Name)
		reqApproval, isDestr := mcpclient.ClassifyMCPToolWriteFlags(true, app.ForceReadOnly, tool)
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
			desc = fmt.Sprintf("Tool %s from %s", tool.Name, app.Name)
		}
		out = append(out, resolvedTool{
			SourceKey:    sourceKey,
			ServiceLabel: app.Name,
			Icon:         icon,
			Color:        color,
			IconURL:      iconURL,
			AppID:        app.ID,
			LLMName:      safeName,
			Definition: llm.ToolDefinition{
				Name:        safeName,
				Description: desc,
				InputSchema: params,
			},
			DisplayStatus:    displayStatus,
			RequiresApproval: reqApproval,
			RiskLevel:        risk,
			isOAuth:          true,
			oauthApp:         app,
			mcpTool:          tool,
			mcpDestr:         isDestr,
		})
	}
	return out
}

func buildResolvedMCPTools(srv store.MCPServer, sourceKey string, isEn bool) []resolvedTool {
	out := make([]resolvedTool, 0, len(srv.DiscoveredTools))
	displayStatus := fmt.Sprintf("正在使用 %s…", srv.Name)
	if isEn {
		displayStatus = fmt.Sprintf("Using %s…", srv.Name)
	}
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
			DisplayStatus:    displayStatus,
			RequiresApproval: reqApproval,
			RiskLevel:        risk,
			isOAuth:          false,
			mcpServer:        srv,
			mcpTool:          tool,
			mcpDestr:         isDestr,
		})
	}
	return out
}
