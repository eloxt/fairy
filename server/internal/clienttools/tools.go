package clienttools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	ClientToolSourceKey     = "client:local"
	ClientToolServiceLabel  = "本机工具"
	ClientOfflineToolError  = "桌面客户端当前离线，无法执行本地操作，请提示用户打开桌面端或改用云端方案"
	MaxClientImageBytes     = 512 << 10 // 512 KiB decoded image safety cap (PM-219)
	MaxClipboardWriteRunes  = 200000
	MaxOpenTargetRunes      = 2048
	ScreenCaptureTimeout    = 30 * time.Second
	ClipboardTimeout        = 15 * time.Second
	OpenResourceTimeout     = 15 * time.Second
)

type shellSessionOwner struct {
	userID     string
	botID      string
	instanceID string
	createdAt  time.Time
}

// ClientToolProvider exposes lightweight client-routed tools (screen_capture, clipboard_read,
// clipboard_write, open_resource) and executes approved client tools via Hub.
type ClientToolProvider struct {
	hub   *Hub
	store store.Store

	shellOwnersMu sync.Mutex
	shellOwners   map[string]shellSessionOwner
}

func NewClientToolProvider(hub *Hub, st store.Store) *ClientToolProvider {
	return &ClientToolProvider{
		hub:         hub,
		store:       st,
		shellOwners: make(map[string]shellSessionOwner),
	}
}

func (p *ClientToolProvider) registerShellSessionOwner(sessionID, userID, botID, instanceID string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	now := time.Now()
	p.shellOwnersMu.Lock()
	defer p.shellOwnersMu.Unlock()
	if p.shellOwners == nil {
		p.shellOwners = make(map[string]shellSessionOwner)
	}
	for k, v := range p.shellOwners {
		if now.Sub(v.createdAt) > 15*time.Minute {
			delete(p.shellOwners, k)
		}
	}
	p.shellOwners[sid] = shellSessionOwner{
		userID:     strings.TrimSpace(userID),
		botID:      strings.TrimSpace(botID),
		instanceID: strings.TrimSpace(instanceID),
		createdAt:  now,
	}
}

func (p *ClientToolProvider) verifyShellSessionOwner(sessionID, userID, botID, instanceID string) error {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	p.shellOwnersMu.Lock()
	owner, ok := p.shellOwners[sid]
	p.shellOwnersMu.Unlock()
	if !ok {
		// Session may have been started on another replica; desktop still enforces BotID ownership.
		return nil
	}
	if owner.userID != strings.TrimSpace(userID) ||
		owner.botID != strings.TrimSpace(botID) ||
		owner.instanceID != strings.TrimSpace(instanceID) {
		return errors.New("无权访问或终止其他用户、设备或助手创建的命令会话。")
	}
	return nil
}

func (p *ClientToolProvider) deleteShellSessionOwner(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	p.shellOwnersMu.Lock()
	delete(p.shellOwners, sid)
	p.shellOwnersMu.Unlock()
}

func (p *ClientToolProvider) Name() string {
	return "builtin_client_local"
}

func clientLocalConfigAllowed(execCtx agent.ExecutionContext) bool {
	return !execCtx.IsScheduled && !execCtx.Unattended && execCtx.AllowClientTools
}

func defaultStableClientCaps() *protocol.ClientCapabilitiesDTO {
	return &protocol.ClientCapabilitiesDTO{
		ScreenCapture:      true,
		ClipboardRead:      true,
		ClipboardWrite:     true,
		OpenResource:       true,
		FileRead:           true,
		FileWrite:          true,
		ShellExec:          true,
		AuthorizedDirCount: 1,
	}
}

func isKnownClientLocalTool(toolName string) bool {
	switch strings.TrimSpace(toolName) {
	case "screen_capture", "clipboard_read", "clipboard_write", "open_resource",
		"file_glob", "file_grep", "file_read", "file_write", "file_edit",
		"shell_exec", "shell_output", "shell_kill":
		return true
	default:
		return false
	}
}

func isClientToolEnabledByPresence(toolName string, caps *protocol.ClientCapabilitiesDTO) bool {
	if caps == nil {
		return false
	}
	switch strings.TrimSpace(toolName) {
	case "screen_capture":
		return caps.ScreenCapture
	case "clipboard_read":
		return caps.ClipboardRead
	case "clipboard_write":
		return caps.ClipboardWrite
	case "open_resource":
		return caps.OpenResource
	case "file_glob", "file_grep", "file_read":
		return caps.FileRead && caps.AuthorizedDirCount > 0
	case "file_write", "file_edit":
		return caps.FileWrite && caps.AuthorizedDirCount > 0
	case "shell_exec", "shell_output", "shell_kill":
		return caps.ShellExec && caps.AuthorizedDirCount > 0
	default:
		return false
	}
}

func (p *ClientToolProvider) liveCapabilities(ctx context.Context, userID, instanceID string, fallback *protocol.ClientCapabilitiesDTO) (*protocol.ClientCapabilitiesDTO, bool) {
	if p.hub != nil {
		if strings.TrimSpace(instanceID) == "" {
			return nil, false
		}
		rec, err := p.hub.GetPresence(ctx, userID, instanceID)
		if err != nil || rec == nil {
			return nil, false
		}
		cp := rec.Capabilities
		return &cp, true
	}
	if fallback == nil {
		return nil, false
	}
	cp := *fallback
	return &cp, true
}

func (p *ClientToolProvider) Definitions(ctx context.Context, execCtx agent.ExecutionContext) []llm.ToolDefinition {
	descs := p.Descriptors(ctx, execCtx)
	out := make([]llm.ToolDefinition, 0, len(descs))
	for _, d := range descs {
		out = append(out, d.Definition)
	}
	return out
}

func clientToolPermissionError(toolName string, caps *protocol.ClientCapabilitiesDTO) (content, summary string, blocked bool) {
	if caps == nil {
		return ClientOfflineToolError, "桌面客户端当前离线", true
	}
	name := strings.TrimSpace(toolName)
	switch name {
	case "screen_capture":
		if !caps.ScreenCapture {
			return "桌面端当前已关闭「截取屏幕（screen_capture）」权限开关，已拦截本次本机工具调用。请提示用户在桌面端设置中开启后再试。", "桌面端已关闭该工具权限", true
		}
	case "clipboard_read":
		if !caps.ClipboardRead {
			return "桌面端当前已关闭「读取剪贴板（clipboard_read）」权限开关，已拦截本次本机工具调用。请提示用户在桌面端设置中开启后再试。", "桌面端已关闭该工具权限", true
		}
	case "clipboard_write":
		if !caps.ClipboardWrite {
			return "桌面端当前已关闭「写入剪贴板（clipboard_write）」权限开关，已拦截本次本机工具调用。请提示用户在桌面端设置中开启后再试。", "桌面端已关闭该工具权限", true
		}
	case "open_resource":
		if !caps.OpenResource {
			return "桌面端当前已关闭「打开链接或本地资源（open_resource）」权限开关，已拦截本次本机工具调用。请提示用户在桌面端设置中开启后再试。", "桌面端已关闭该工具权限", true
		}
	case "file_glob", "file_grep", "file_read":
		if !caps.FileRead {
			return fmt.Sprintf("桌面端当前已关闭「读取本地文件（%s）」权限开关，已拦截本次本机工具调用。请提示用户在桌面端设置中开启后再试。", name), "桌面端已关闭该工具权限", true
		}
		if caps.AuthorizedDirCount <= 0 {
			return fmt.Sprintf("桌面端尚未授权任何本地目录，本地文件访问已关闭，无法执行「%s」。请提示用户在桌面端设置中添加至少一个授权目录后再试。", name), "桌面端尚未授权本地目录", true
		}
	case "file_write", "file_edit":
		if !caps.FileWrite {
			return fmt.Sprintf("桌面端当前已关闭「写入本地文件（%s）」权限开关，已拦截本次本机工具调用。请提示用户在桌面端设置中开启后再试。", name), "桌面端已关闭该工具权限", true
		}
		if caps.AuthorizedDirCount <= 0 {
			return fmt.Sprintf("桌面端尚未授权任何本地目录，本地文件访问已关闭，无法执行「%s」。请提示用户在桌面端设置中添加至少一个授权目录后再试。", name), "桌面端尚未授权本地目录", true
		}
	case "shell_exec", "shell_output", "shell_kill":
		if !caps.ShellExec {
			return fmt.Sprintf("桌面端当前已关闭「执行本机命令（%s）」权限开关，已拦截本次本机工具调用。请提示用户在桌面端设置中开启后再试。", name), "桌面端已关闭该工具权限", true
		}
		if caps.AuthorizedDirCount <= 0 {
			return fmt.Sprintf("桌面端尚未授权任何本地目录，本机命令执行已关闭，无法执行「%s」。请提示用户在桌面端设置中添加至少一个授权目录后再试。", name), "桌面端尚未授权本地目录", true
		}
	default:
		return fmt.Sprintf("桌面端当前不支持或已关闭「%s」权限开关，已拦截本次本机工具调用。", name), "桌面端已关闭该工具权限", true
	}
	return "", "", false
}

func (p *ClientToolProvider) Descriptors(_ context.Context, execCtx agent.ExecutionContext) []agent.ToolDescriptor {
	// V2.7: Decouple tools[] schema exposure strictly from transient ClientOnline, partial live
	// capability toggles, and AuthorizedDirCount so connecting/disconnecting or toggling desktop
	// permissions never mutates tools[] and never busts Prompt Cache. Per-capability and authorized
	// directory checks are enforced uniformly at execution time in InspectTool/Execute.
	if !clientLocalConfigAllowed(execCtx) {
		return nil
	}
	caps := defaultStableClientCaps()
	var out []agent.ToolDescriptor

	if caps.ScreenCapture {
		out = append(out, agent.ToolDescriptor{
			ID:           "screen_capture",
			Source:       agent.ToolSourceBuiltinClient,
			SourceKey:    ClientToolSourceKey,
			Target:       agent.ExecutionTargetClient,
			RiskLevel:    agent.RiskL1Read,
			AlwaysLoaded: false,
			DisplayLabel: "截取屏幕",
			RunningLabel: "正在查看当前屏幕",
			ActionLabel:  "查看屏幕",
			CapsuleMode:  agent.CapsuleModeReadGroup,
			DomainGroup:  "本机电脑工具",
			SearchKeywords: []string{
				"screen", "screenshot", "capture", "window", "截屏", "截图", "屏幕", "看屏幕", "当前窗口",
			},
			Definition: llm.ToolDefinition{
				Name:        "screen_capture",
				Description: "截取用户当前电脑屏幕并送入视觉理解（支持全屏 full 或前台窗口 window；Linux 下窗口截屏可能自动平滑降级为全屏）。仅当当前模型支持视觉能力时可用。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"region": map[string]any{
							"type":        "string",
							"enum":        []string{"full", "window"},
							"description": "截屏区域：full（全屏，默认）或 window（前台窗口）",
						},
					},
				},
			},
		})
	}

	if caps.ClipboardRead {
		out = append(out, agent.ToolDescriptor{
			ID:           "clipboard_read",
			Source:       agent.ToolSourceBuiltinClient,
			SourceKey:    ClientToolSourceKey,
			Target:       agent.ExecutionTargetClient,
			RiskLevel:    agent.RiskL1Read,
			AlwaysLoaded: false,
			DisplayLabel: "读取剪贴板",
			RunningLabel: "正在读取剪贴板",
			ActionLabel:  "读取剪贴板",
			CapsuleMode:  agent.CapsuleModeReadGroup,
			DomainGroup:  "本机电脑工具",
			SearchKeywords: []string{
				"clipboard", "paste", "read", "剪贴板", "粘贴板", "复制的内容",
			},
			Definition: llm.ToolDefinition{
				Name:        "clipboard_read",
				Description: "读取用户本机剪贴板中的文本或图片内容。",
				InputSchema: map[string]any{
					"type":       "object",
					"properties": map[string]any{},
				},
			},
		})
	}

	if caps.ClipboardWrite {
		out = append(out, agent.ToolDescriptor{
			ID:           "clipboard_write",
			Source:       agent.ToolSourceBuiltinClient,
			SourceKey:    ClientToolSourceKey,
			Target:       agent.ExecutionTargetClient,
			RiskLevel:    agent.RiskL2Write,
			AlwaysLoaded: false,
			DisplayLabel: "写入剪贴板",
			RunningLabel: "正在写入剪贴板",
			ActionLabel:  "写入剪贴板",
			CapsuleMode:  agent.CapsuleModeReceipt,
			DomainGroup:  "本机电脑工具",
			SearchKeywords: []string{
				"clipboard", "copy", "write", "剪贴板", "复制", "写入剪贴板",
			},
			Definition: llm.ToolDefinition{
				Name:        "clipboard_write",
				Description: "将整理好的文本写入用户本机剪贴板。在分级授权模式下会先弹出确认卡片；在全部允许模式下直接写入并留下透明回执。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"text": map[string]any{
							"type":        "string",
							"description": "要复制到用户剪贴板的文本内容",
						},
					},
					"required": []string{"text"},
				},
			},
		})
	}

	if caps.OpenResource {
		out = append(out, agent.ToolDescriptor{
			ID:           "open_resource",
			Source:       agent.ToolSourceBuiltinClient,
			SourceKey:    ClientToolSourceKey,
			Target:       agent.ExecutionTargetClient,
			RiskLevel:    agent.RiskL2Write,
			AlwaysLoaded: false,
			DisplayLabel: "打开链接或本地资源",
			RunningLabel: "正在打开资源",
			ActionLabel:  "打开资源",
			CapsuleMode:  agent.CapsuleModeReceipt,
			DomainGroup:  "本机电脑工具",
			SearchKeywords: []string{
				"open", "url", "browser", "file", "reveal", "finder", "app", "打开", "浏览器", "文件", "定位", "应用",
			},
			Definition: llm.ToolDefinition{
				Name:        "open_resource",
				Description: "在用户电脑上打开网页链接（仅限 http/https）、已授权目录内的本地文件、在访达/资源管理器中定位文件，或启动指定应用。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"action": map[string]any{
							"type":        "string",
							"enum":        []string{"url", "file", "reveal", "app"},
							"description": "操作类型：url（打开网页）、file（打开本地文件）、reveal（定位文件）、app（启动应用）",
						},
						"target": map[string]any{
							"type":        "string",
							"description": "目标 URL、文件路径或应用名称",
						},
					},
					"required": []string{"action", "target"},
				},
			},
		})
	}

	out = append(out, v24cDescriptors(caps)...)
	return out
}

func (p *ClientToolProvider) InspectTool(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) agent.ToolCallInspection {
	if !clientLocalConfigAllowed(execCtx) || !isKnownClientLocalTool(call.Name) {
		return agent.ToolCallInspection{}
	}
	if !execCtx.ClientOnline || strings.TrimSpace(execCtx.ClientInstanceID) == "" {
		// V2.7: Keep tool discoverable and bypass approval cards when offline so Execute returns
		// a clean structured Chinese offline error without creating dead confirmation cards.
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			CapsuleMode:      agent.CapsuleModeHidden,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
		}
	}
	caps, online := p.liveCapabilities(ctx, execCtx.UserID, execCtx.ClientInstanceID, execCtx.ClientCapabilities)
	if !online || caps == nil {
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			CapsuleMode:      agent.CapsuleModeHidden,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
		}
	}
	if !isClientToolEnabledByPresence(call.Name, caps) {
		// Bypass approval card generation when the desktop client disabled this capability
		// or has no authorized directories; Execute will return the clear Chinese permission error.
		return agent.ToolCallInspection{}
	}
	if insp, handled := p.inspectV24CTool(ctx, execCtx, caps, call); handled {
		return insp
	}
	allowAll := caps.PermissionMode.Normalize() == protocol.ClientPermissionAllowAll

	switch call.Name {
	case "screen_capture":
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			DisplayStatus:    "正在查看当前屏幕",
			RunningLabel:     "正在查看当前屏幕",
			ActionLabel:      "查看屏幕",
			CapsuleMode:      agent.CapsuleModeReadGroup,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
		}
	case "clipboard_read":
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			DisplayStatus:    "正在读取剪贴板",
			RunningLabel:     "正在读取剪贴板",
			ActionLabel:      "读取剪贴板",
			CapsuleMode:      agent.CapsuleModeReadGroup,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
		}
	case "clipboard_write":
		text, err := parseClipboardWriteArgs(call.Arguments)
		if err != nil {
			// Let Execute return the validation error directly to the model instead of prompting user.
			return agent.ToolCallInspection{
				Found:            true,
				SourceKey:        ClientToolSourceKey,
				ServiceLabel:     ClientToolServiceLabel,
				RunningLabel:     "正在写入剪贴板",
				ActionLabel:      "写入剪贴板",
				CapsuleMode:      agent.CapsuleModeReceipt,
				RequiresApproval: false,
				ExecutionTarget:  string(agent.ExecutionTargetClient),
				ClientInstanceID: execCtx.ClientInstanceID,
			}
		}
		runeCount := utf8.RuneCountInString(text)
		preview := truncateRunes(text, 200)
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			DisplayStatus:    "正在写入剪贴板",
			RunningLabel:     "正在写入剪贴板",
			ActionLabel:      "写入剪贴板",
			CapsuleMode:      agent.CapsuleModeReceipt,
			RequiresApproval: !allowAll,
			RiskLevel:        protocol.ToolApprovalRiskWrite,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
			HumanTitle:       "写入剪贴板",
			HumanFields: []protocol.ToolApprovalFieldDTO{
				{Label: "字数", Value: fmt.Sprintf("%d 字", runeCount)},
				{Label: "内容预览", Value: preview, Expandable: runeCount > 120},
			},
			UIMeta: map[string]any{
				"char_count": runeCount,
				"tool":       "clipboard_write",
			},
		}
	case "open_resource":
		action, target, err := ValidateOpenResourceArgs(call.Arguments)
		if err != nil {
			// Reject unsafe protocol/arguments directly in Execute without ever creating an approval card.
			return agent.ToolCallInspection{
				Found:            true,
				SourceKey:        ClientToolSourceKey,
				ServiceLabel:     ClientToolServiceLabel,
				RunningLabel:     "正在打开资源",
				ActionLabel:      "打开资源",
				CapsuleMode:      agent.CapsuleModeReceipt,
				RequiresApproval: false,
				ExecutionTarget:  string(agent.ExecutionTargetClient),
				ClientInstanceID: execCtx.ClientInstanceID,
			}
		}
		title, actionLabel := openResourceLabels(action)
		revealPath := ""
		if action == "file" || action == "reveal" {
			revealPath = target
		}
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			DisplayStatus:    "正在" + title,
			RunningLabel:     "正在" + title,
			ActionLabel:      actionLabel,
			CapsuleMode:      agent.CapsuleModeReceipt,
			RequiresApproval: !allowAll,
			RiskLevel:        protocol.ToolApprovalRiskWrite,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
			HumanTitle:       title,
			HumanFields: []protocol.ToolApprovalFieldDTO{
				{Label: "操作", Value: actionLabel},
				{Label: "目标", Value: target},
			},
			RevealPath: revealPath,
			UIMeta: map[string]any{
				"action": action,
				"target": target,
			},
		}
	default:
		return agent.ToolCallInspection{}
	}
}

// verifyBotAllowsClientTools performs a mandatory store double-check before every client tool execution.
func (p *ClientToolProvider) verifyBotAllowsClientTools(ctx context.Context, userID, botID string) error {
	if p.store == nil || strings.TrimSpace(userID) == "" || strings.TrimSpace(botID) == "" {
		return nil
	}
	b, err := p.store.GetBotByID(ctx, userID, botID)
	if err != nil {
		return fmt.Errorf("无法校验助手本机工具权限：%w", err)
	}
	if !b.AllowClientTools {
		return fmt.Errorf("当前助手已关闭「允许本机工具」开关，已拦截本次客户端工具调用。")
	}
	return nil
}

func (p *ClientToolProvider) Execute(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	if !clientLocalConfigAllowed(execCtx) {
		return agent.ToolExecutionResult{
			Content: "当前助手未启用本机工具或处于无人值守模式，无法执行该操作。",
			IsError: true,
		}, nil
	}
	if err := p.verifyBotAllowsClientTools(ctx, execCtx.UserID, execCtx.BotID); err != nil {
		return agent.ToolExecutionResult{
			Content: err.Error(),
			IsError: true,
		}, nil
	}
	if !execCtx.ClientOnline || strings.TrimSpace(execCtx.ClientInstanceID) == "" {
		return agent.ToolExecutionResult{
			Content: ClientOfflineToolError,
			Summary: "桌面客户端当前离线",
			IsError: true,
		}, nil
	}

	liveCaps, online := p.liveCapabilities(ctx, execCtx.UserID, execCtx.ClientInstanceID, execCtx.ClientCapabilities)
	if !online || liveCaps == nil {
		if execCtx.ClientCapabilities != nil {
			if msg, sum, blocked := clientToolPermissionError(call.Name, execCtx.ClientCapabilities); blocked {
				return agent.ToolExecutionResult{
					Content: msg,
					Summary: sum,
					IsError: true,
				}, nil
			}
		}
		// Model vision pre-guard does not depend on WS connectivity.
		if call.Name == "screen_capture" && !execCtx.Model.SupportsVision {
			return p.execScreenCapture(ctx, execCtx, call)
		}
		return agent.ToolExecutionResult{
			Content: ClientOfflineToolError,
			Summary: "桌面客户端当前离线",
			IsError: true,
		}, nil
	}
	if msg, sum, blocked := clientToolPermissionError(call.Name, liveCaps); blocked {
		return agent.ToolExecutionResult{
			Content: msg,
			Summary: sum,
			IsError: true,
		}, nil
	}
	if p.hub == nil {
		return agent.ToolExecutionResult{
			Content: ClientOfflineToolError,
			Summary: "桌面客户端当前离线",
			IsError: true,
		}, nil
	}

	var onProgress func(protocol.WSToolProgressPayload)
	if execCtx.OnToolProgress != nil {
		onProgress = func(p protocol.WSToolProgressPayload) {
			status := strings.TrimSpace(p.Status)
			if status == "" {
				status = "running"
			}
			execCtx.OnToolProgress(protocol.SSEToolProgressPayload{
				CallID:     firstNonEmpty(p.CallID, call.ID),
				ApprovalID: p.ApprovalID,
				ToolName:   firstNonEmpty(p.ToolName, call.Name),
				Status:     status,
				Message:    p.Message,
				OutputTail: p.OutputTail,
				ElapsedMs:  p.ElapsedMs,
				Percent:    p.Percent,
			})
		}
	}

	rememberedApprovalID := ""
	if !execCtx.IsScheduled && !execCtx.Unattended &&
		call.Name != "shell_exec" &&
		execCtx.AllowedTurnToolID == call.Name &&
		execCtx.RememberedApprovalIDs != nil {
		rememberedApprovalID = strings.TrimSpace(execCtx.RememberedApprovalIDs[call.Name])
	}

	if res, err, handled := p.executeV24CTool(ctx, execCtx, liveCaps, rememberedApprovalID, call, onProgress); handled {
		return res, err
	}

	switch call.Name {
	case "screen_capture":
		return p.execScreenCapture(ctx, execCtx, call)
	case "clipboard_read":
		return p.execClipboardRead(ctx, execCtx, call)
	case "clipboard_write":
		return p.execClipboardWrite(ctx, execCtx.UserID, execCtx.BotID, execCtx.RunID, execCtx.ClientInstanceID, rememberedApprovalID, call.ID, call.Arguments, liveCaps.PermissionMode, onProgress)
	case "open_resource":
		return p.execOpenResource(ctx, execCtx.UserID, execCtx.BotID, execCtx.RunID, execCtx.ClientInstanceID, rememberedApprovalID, call.ID, call.Arguments, liveCaps.PermissionMode, onProgress)
	default:
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("unknown client tool %q", call.Name),
			IsError: true,
		}, fmt.Errorf("unknown client tool %q", call.Name)
	}
}

// ExecuteApprovedClientTool executes an approved client-targeted write tool via Hub, supporting
// throttled progress relay and cancellation/stop signals.
func (p *ClientToolProvider) ExecuteApprovedClientTool(
	ctx context.Context,
	approval store.ToolApproval,
	rawArgs json.RawMessage,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	if err := p.verifyBotAllowsClientTools(ctx, approval.UserID, approval.BotID); err != nil {
		return agent.ToolExecutionResult{
			Content: err.Error(),
			Summary: "助手已关闭本机工具权限",
			IsError: true,
		}, nil
	}
	if p.hub == nil {
		return agent.ToolExecutionResult{
			Content: "客户端通道未初始化",
			IsError: true,
		}, fmt.Errorf("clienttools hub unavailable")
	}
	instanceID := strings.TrimSpace(approval.ClientInstanceID)
	if instanceID == "" {
		return agent.ToolExecutionResult{
			Content: "缺少绑定的桌面客户端实例 ID，无法执行本机工具。",
			IsError: true,
		}, ErrClientOffline
	}
	rec, err := p.hub.GetPresence(ctx, approval.UserID, instanceID)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("校验客户端在线状态失败：%v", err),
			Summary: "校验客户端状态失败",
			IsError: true,
		}, err
	}
	if rec == nil {
		return agent.ToolExecutionResult{
			Content: formatClientInvokeError(ErrClientOffline),
			Summary: formatClientInvokeError(ErrClientOffline),
			IsError: true,
		}, ErrClientOffline
	}
	if msg, sum, blocked := clientToolPermissionError(approval.ToolName, &rec.Capabilities); blocked {
		return agent.ToolExecutionResult{
			Content: msg,
			Summary: sum,
			IsError: true,
		}, nil
	}
	runID := ""
	if approval.RunID != nil {
		runID = *approval.RunID
	}
	callID := strings.TrimSpace(approval.ToolCallID)
	if callID == "" {
		callID = "appr_" + approval.OperationID
	}

	if res, err, handled := p.executeApprovedV24CTool(ctx, approval, runID, instanceID, callID, rawArgs, onProgress); handled {
		return res, err
	}

	switch approval.ToolName {
	case "clipboard_write":
		return p.execClipboardWrite(ctx, approval.UserID, approval.BotID, runID, instanceID, approval.ID, callID, rawArgs, protocol.ClientPermissionTiered, onProgress)
	case "open_resource":
		return p.execOpenResource(ctx, approval.UserID, approval.BotID, runID, instanceID, approval.ID, callID, rawArgs, protocol.ClientPermissionTiered, onProgress)
	default:
		// Generic client tool dispatch (supports future V2.4-C file_write / file_edit / shell_exec approvals).
		res, err := p.hub.InvokeTool(ctx, approval.UserID, instanceID, protocol.WSToolInvokePayload{
			CallID:         callID,
			ApprovalID:     approval.ID,
			BotID:          approval.BotID,
			RunID:          runID,
			ToolName:       approval.ToolName,
			Arguments:      rawArgs,
			TimeoutMs:      int(60 * time.Second / time.Millisecond),
			PermissionMode: protocol.ClientPermissionTiered,
		}, 60*time.Second, onProgress)
		if err != nil {
			return agent.ToolExecutionResult{
				Content: formatClientInvokeError(err),
				Summary: formatClientInvokeError(err),
				IsError: true,
			}, err
		}
		if !res.OK {
			msg := strings.TrimSpace(res.ErrorMessage)
			if msg == "" {
				msg = "本机工具执行失败"
			}
			return agent.ToolExecutionResult{
				Content:         msg,
				Summary:         firstNonEmpty(res.Summary, msg),
				IsError:         true,
				LinesAdded:      res.LinesAdded,
				LinesRemoved:    res.LinesRemoved,
				DiffPreview:     res.DiffPreview,
				OutputPreview:   res.OutputPreview,
				OutputTruncated: res.OutputTruncated,
				RevealPath:      res.RevealPath,
			}, nil
		}
		return agent.ToolExecutionResult{
			Content:         firstNonEmpty(res.Content, res.Summary, "执行成功"),
			Summary:         firstNonEmpty(res.Summary, "已完成本机操作"),
			CapsuleMode:     agent.CapsuleModeReceipt,
			LinesAdded:      res.LinesAdded,
			LinesRemoved:    res.LinesRemoved,
			DiffPreview:     res.DiffPreview,
			OutputPreview:   res.OutputPreview,
			OutputTruncated: res.OutputTruncated,
			RevealPath:      res.RevealPath,
		}, nil
	}
}

func (p *ClientToolProvider) execScreenCapture(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	// Pre-guard BEFORE WS RPC: vision capability check!
	if !execCtx.Model.SupportsVision {
		return agent.ToolExecutionResult{
			Content: "当前对话模型不支持视觉识别（supports_vision=false），无法查看屏幕截图。请温和提示用户当前模型不支持看图，可联系管理员切换到支持视觉的模型后再试。",
			Summary: "当前模型不支持视觉识别",
			IsError: true,
		}, nil
	}

	var args struct {
		Region string `json:"region"`
	}
	if len(bytes.TrimSpace(call.Arguments)) > 0 {
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{
				Content: fmt.Sprintf("screen_capture 参数 JSON 无效：%v。可选参数：region（\"full\" 或 \"window\"）。", err),
				IsError: true,
			}, nil
		}
	}
	region := strings.ToLower(strings.TrimSpace(args.Region))
	if region == "" {
		region = "full"
	}
	if region != "full" && region != "window" {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("screen_capture 参数 region 仅支持 full 或 window，收到 %q", args.Region),
			IsError: true,
		}, nil
	}
	normArgs, _ := json.Marshal(map[string]string{"region": region})

	wsCallID := call.ID
	if wsCallID == "" {
		wsCallID = "sc_" + uuid.NewString()
	}
	res, err := p.hub.InvokeTool(ctx, execCtx.UserID, execCtx.ClientInstanceID, protocol.WSToolInvokePayload{
		CallID:    wsCallID,
		BotID:     execCtx.BotID,
		RunID:     execCtx.RunID,
		ToolName:  "screen_capture",
		Arguments: normArgs,
		TimeoutMs: int(ScreenCaptureTimeout.Milliseconds()),
	}, ScreenCaptureTimeout, nil)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: formatClientInvokeError(err),
			Summary: "截屏未完成",
			IsError: true,
		}, nil
	}
	if !res.OK {
		if res.ErrorCode == "permission_required" {
			return agent.ToolExecutionResult{
				Content: "桌面端尚未获得系统的「屏幕录制」权限，无法截取屏幕。请提示用户在系统设置（如 macOS 系统设置 -> 隐私与安全性 -> 屏幕录制）中勾选 Fairy 并重启后再试。",
				Summary: "需要开启屏幕录制权限",
				IsError: true,
			}, nil
		}
		return agent.ToolExecutionResult{
			Content: firstNonEmpty(res.ErrorMessage, "截屏失败"),
			Summary: "截屏失败",
			IsError: true,
		}, nil
	}

	imgBytes, mimeType, err := decodeClientImage(res.ImageBase64, res.MediaType)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("桌面端返回的截图数据无效：%v", err),
			IsError: true,
		}, nil
	}

	regionActual := strings.ToLower(strings.TrimSpace(res.RegionActual))
	if regionActual == "" {
		regionActual = region
	}
	fallbackNote := strings.TrimSpace(res.FallbackNote)
	downgraded := region == "window" && regionActual == "full"
	if downgraded && fallbackNote == "" {
		fallbackNote = "当前 Linux 桌面环境不支持单窗口精确截屏，已自动平滑降级为全屏截图。"
	}

	summary := "已截取当前屏幕"
	if downgraded {
		summary = "已截取全屏（窗口截屏已降级为全屏）"
	} else if regionActual == "window" {
		summary = "已截取当前窗口"
	}

	meta := map[string]any{
		"ok":               true,
		"region_requested": region,
		"region_actual":    regionActual,
		"bytes":            len(imgBytes),
		"media_type":       mimeType,
	}
	if fallbackNote != "" {
		meta["fallback_note"] = fallbackNote
	}
	metaJSON, _ := json.Marshal(meta)

	return agent.ToolExecutionResult{
		Content: string(metaJSON),
		Summary: summary,
		Images: []llm.ContentPart{{
			Type:     llm.ContentPartImage,
			MIMEType: mimeType,
			Data:     imgBytes,
		}},
		CapsuleMode: agent.CapsuleModeReadGroup,
	}, nil
}

func (p *ClientToolProvider) execClipboardRead(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	wsCallID := call.ID
	if wsCallID == "" {
		wsCallID = "cbr_" + uuid.NewString()
	}
	res, err := p.hub.InvokeTool(ctx, execCtx.UserID, execCtx.ClientInstanceID, protocol.WSToolInvokePayload{
		CallID:    wsCallID,
		BotID:     execCtx.BotID,
		RunID:     execCtx.RunID,
		ToolName:  "clipboard_read",
		Arguments: json.RawMessage(`{}`),
		TimeoutMs: int(ClipboardTimeout.Milliseconds()),
	}, ClipboardTimeout, nil)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: formatClientInvokeError(err),
			Summary: "读取剪贴板失败",
			IsError: true,
		}, nil
	}
	if !res.OK {
		return agent.ToolExecutionResult{
			Content: firstNonEmpty(res.ErrorMessage, "读取剪贴板失败"),
			Summary: "读取剪贴板失败",
			IsError: true,
		}, nil
	}

	if strings.TrimSpace(res.ImageBase64) != "" {
		if !execCtx.Model.SupportsVision {
			return agent.ToolExecutionResult{
				Content: "剪贴板中当前为图片内容，但当前对话模型不支持视觉识别（supports_vision=false），无法直接查看图片。",
				Summary: "剪贴板为图片（当前模型不支持看图）",
				IsError: false,
			}, nil
		}
		imgBytes, mimeType, err := decodeClientImage(res.ImageBase64, res.MediaType)
		if err != nil {
			return agent.ToolExecutionResult{
				Content: fmt.Sprintf("剪贴板图片解析失败：%v", err),
				IsError: true,
			}, nil
		}
		return agent.ToolExecutionResult{
			Content: `{"ok":true,"kind":"image","note":"剪贴板图片已附带，请直接结合视觉内容回答。"}`,
			Summary: "已读取剪贴板图片",
			Images: []llm.ContentPart{{
				Type:     llm.ContentPartImage,
				MIMEType: mimeType,
				Data:     imgBytes,
			}},
			CapsuleMode: agent.CapsuleModeReadGroup,
		}, nil
	}

	content := res.Content
	if strings.TrimSpace(content) == "" {
		content = "(剪贴板为空)"
	}
	return agent.ToolExecutionResult{
		Content:     content,
		Summary:     firstNonEmpty(res.Summary, "已读取剪贴板"),
		CapsuleMode: agent.CapsuleModeReadGroup,
	}, nil
}

func (p *ClientToolProvider) execClipboardWrite(
	ctx context.Context,
	userID, botID, runID, instanceID, approvalID, callID string,
	rawArgs json.RawMessage,
	permMode protocol.ClientPermissionMode,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	text, err := parseClipboardWriteArgs(rawArgs)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("clipboard_write 参数无效：%v", err),
			IsError: true,
		}, nil
	}
	if callID == "" {
		callID = "cbw_" + uuid.NewString()
	}
	normArgs, _ := json.Marshal(map[string]string{"text": text})
	res, err := p.hub.InvokeTool(ctx, userID, instanceID, protocol.WSToolInvokePayload{
		CallID:         callID,
		ApprovalID:     approvalID,
		BotID:          botID,
		RunID:          runID,
		ToolName:       "clipboard_write",
		Arguments:      normArgs,
		TimeoutMs:      int(ClipboardTimeout.Milliseconds()),
		PermissionMode: permMode.Normalize(),
	}, ClipboardTimeout, onProgress)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: formatClientInvokeError(err),
			Summary: "写入剪贴板失败",
			IsError: true,
		}, err
	}
	if !res.OK {
		msg := firstNonEmpty(res.ErrorMessage, "写入剪贴板失败")
		return agent.ToolExecutionResult{
			Content: msg,
			Summary: msg,
			IsError: true,
		}, nil
	}
	runeCount := utf8.RuneCountInString(text)
	summary := firstNonEmpty(res.Summary, fmt.Sprintf("已复制到剪贴板（%d 字）", runeCount))
	return agent.ToolExecutionResult{
		Content:     fmt.Sprintf(`{"ok":true,"char_count":%d,"summary":%q}`, runeCount, summary),
		Summary:     summary,
		CapsuleMode: agent.CapsuleModeReceipt,
		ActionLabel: "写入剪贴板",
	}, nil
}

func (p *ClientToolProvider) execOpenResource(
	ctx context.Context,
	userID, botID, runID, instanceID, approvalID, callID string,
	rawArgs json.RawMessage,
	permMode protocol.ClientPermissionMode,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	action, target, err := ValidateOpenResourceArgs(rawArgs)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("open_resource 参数安全校验失败：%v", err),
			IsError: true,
		}, nil
	}
	if callID == "" {
		callID = "open_" + uuid.NewString()
	}
	normArgs, _ := json.Marshal(map[string]string{
		"action": action,
		"target": target,
	})
	res, err := p.hub.InvokeTool(ctx, userID, instanceID, protocol.WSToolInvokePayload{
		CallID:         callID,
		ApprovalID:     approvalID,
		BotID:          botID,
		RunID:          runID,
		ToolName:       "open_resource",
		Arguments:      normArgs,
		TimeoutMs:      int(OpenResourceTimeout.Milliseconds()),
		PermissionMode: permMode.Normalize(),
	}, OpenResourceTimeout, onProgress)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: formatClientInvokeError(err),
			Summary: "打开资源失败",
			IsError: true,
		}, err
	}
	if !res.OK {
		msg := firstNonEmpty(res.ErrorMessage, "打开资源失败")
		return agent.ToolExecutionResult{
			Content: msg,
			Summary: msg,
			IsError: true,
		}, nil
	}
	title, actionLabel := openResourceLabels(action)
	summary := firstNonEmpty(res.Summary, fmt.Sprintf("已%s：%s", title, truncateRunes(target, 60)))
	revealPath := res.RevealPath
	if revealPath == "" && (action == "file" || action == "reveal") {
		revealPath = target
	}
	return agent.ToolExecutionResult{
		Content:     fmt.Sprintf(`{"ok":true,"action":%q,"target":%q,"summary":%q}`, action, target, summary),
		Summary:     summary,
		CapsuleMode: agent.CapsuleModeReceipt,
		ActionLabel: actionLabel,
		RevealPath:  revealPath,
	}, nil
}

func parseClipboardWriteArgs(raw json.RawMessage) (string, error) {
	var args struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("invalid json: %w", err)
	}
	if args.Text == "" {
		return "", fmt.Errorf("text is required")
	}
	if utf8.RuneCountInString(args.Text) > MaxClipboardWriteRunes {
		return "", fmt.Errorf("text exceeds max %d characters", MaxClipboardWriteRunes)
	}
	return args.Text, nil
}

// ValidateOpenResourceArgs enforces strict protocol allowlisting (http/https only for url)
// and rejects unsafe characters for app/file/reveal actions.
func ValidateOpenResourceArgs(raw json.RawMessage) (action string, target string, err error) {
	var args struct {
		Action string `json:"action"`
		Target string `json:"target"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", "", fmt.Errorf("invalid json: %w", err)
	}
	action = strings.ToLower(strings.TrimSpace(args.Action))
	target = strings.TrimSpace(args.Target)
	if target == "" || utf8.RuneCountInString(target) > MaxOpenTargetRunes {
		return "", "", fmt.Errorf("target must be 1..%d chars", MaxOpenTargetRunes)
	}
	for _, r := range target {
		if r < 32 || r == 127 {
			return "", "", fmt.Errorf("target contains control characters")
		}
	}

	switch action {
	case "url":
		if err := ValidateHTTPURL(target); err != nil {
			return "", "", err
		}
		return action, target, nil
	case "app":
		if utf8.RuneCountInString(target) > 128 {
			return "", "", fmt.Errorf("app name exceeds 128 characters")
		}
		if strings.HasPrefix(target, "-") {
			return "", "", fmt.Errorf("app name cannot start with '-'")
		}
		if strings.ContainsAny(target, `/\;|&$<>`+"`") || strings.Contains(target, "..") {
			return "", "", fmt.Errorf("app name contains forbidden path or shell characters")
		}
		return action, target, nil
	case "file", "reveal":
		return action, target, nil
	default:
		return "", "", fmt.Errorf("action must be url, file, reveal, or app")
	}
}

func openResourceLabels(action string) (title, label string) {
	switch action {
	case "url":
		return "打开网页链接", "打开网页"
	case "file":
		return "打开本地文件", "打开文件"
	case "reveal":
		return "定位本地文件", "定位文件"
	case "app":
		return "启动本地应用", "启动应用"
	default:
		return "打开资源", "打开资源"
	}
}

func decodeClientImage(b64, mediaType string) ([]byte, string, error) {
	trimmed := strings.TrimSpace(b64)
	if trimmed == "" {
		return nil, "", fmt.Errorf("empty image payload")
	}
	// Strip optional data URI prefix safely.
	if idx := strings.Index(trimmed, ","); strings.HasPrefix(trimmed, "data:") && idx > 0 {
		trimmed = strings.TrimSpace(trimmed[idx+1:])
	}
	// Pre-check decoded length upper bound BEFORE allocating decoded byte slice.
	// Standard base64 ignores \r and \n; reject absurdly large strings before scanning.
	maxB64Len := base64.StdEncoding.EncodedLen(MaxClientImageBytes)
	if len(trimmed) > maxB64Len*2 {
		return nil, "", fmt.Errorf("image payload exceeds %d bytes (512 KiB) limit; please compress or capture a smaller region", MaxClientImageBytes)
	}
	nonWSLen := 0
	padLen := 0
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c == '\r' || c == '\n' {
			continue
		}
		nonWSLen++
		if c == '=' {
			padLen++
		}
	}
	if estDecoded := base64.StdEncoding.DecodedLen(nonWSLen) - padLen; estDecoded > MaxClientImageBytes {
		return nil, "", fmt.Errorf("image size %d bytes exceeds %d bytes (512 KiB) limit; please compress or capture a smaller region", estDecoded, MaxClientImageBytes)
	}
	decoded, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		return nil, "", fmt.Errorf("invalid base64 image")
	}
	if len(decoded) == 0 {
		return nil, "", fmt.Errorf("empty decoded image")
	}
	if len(decoded) > MaxClientImageBytes {
		return nil, "", fmt.Errorf("image size %d bytes exceeds %d bytes (512 KiB) limit; please compress or capture a smaller region", len(decoded), MaxClientImageBytes)
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	switch mt {
	case "", "image/jpg":
		mt = "image/jpeg"
	case "image/jpeg", "image/png", "image/webp":
	default:
		return nil, "", fmt.Errorf("unsupported media_type %q", mediaType)
	}
	return decoded, mt, nil
}

func formatClientInvokeError(err error) string {
	switch {
	case errors.Is(err, ErrClientOffline):
		return ClientOfflineToolError
	case errors.Is(err, ErrClientDisconnected):
		return "桌面客户端连接已断开，本次本机工具执行已中断。"
	case errors.Is(err, ErrClientTimeout):
		return "桌面客户端响应超时，未能完成本次本机操作。"
	case errors.Is(err, ErrClientCanceled):
		return "本次本机工具执行已被用户停止。"
	default:
		return fmt.Sprintf("本机工具调用失败：%v", err)
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
