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
	ClientOfflineToolError  = "Desktop client is currently offline and cannot run local tools. Ask the user to open the desktop app or use a cloud alternative."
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
		return errors.New("permission denied: cannot access or terminate a shell session created by another user, device, or assistant")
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
	return !execCtx.IsScheduled && !execCtx.Unattended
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
		BrowserAutomation:  true,
		AuthorizedDirCount: 1,
	}
}

func isKnownClientLocalTool(toolName string) bool {
	if IsBrowserTool(toolName) {
		return true
	}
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
	if IsBrowserTool(toolName) {
		return caps.BrowserAutomation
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

func clientToolPermissionError(toolName string, caps *protocol.ClientCapabilitiesDTO) (content, summary, errCode string, blocked bool) {
	if caps == nil {
		return ClientOfflineToolError, "桌面客户端当前离线", "", true
	}
	name := strings.TrimSpace(toolName)
	if IsBrowserTool(name) {
		if !caps.BrowserAutomation {
			if caps.BrowserMode == protocol.BrowserModeUserExtension {
				return fmt.Sprintf("Desktop client is set to daily browser extension mode, but the browser extension is not connected (%s). Ask the user to pair the Fairy browser extension in FairyMac Settings -> Permissions -> Browser control before retrying.", name), "日常浏览器扩展尚未连接", BrowserExtensionNotConnectedErrorCode, true
			}
			return fmt.Sprintf("Desktop client has disabled browser automation permission (%s). Ask the user to enable Browser Automation in desktop settings before retrying.", name), "桌面端已关闭浏览器自动化权限", "", true
		}
		return "", "", "", false
	}
	switch name {
	case "screen_capture":
		if !caps.ScreenCapture {
			return "Desktop client has disabled the screen_capture permission switch. Ask the user to enable it in desktop settings before retrying.", "桌面端已关闭该工具权限", "", true
		}
	case "clipboard_read":
		if !caps.ClipboardRead {
			return "Desktop client has disabled the clipboard_read permission switch. Ask the user to enable it in desktop settings before retrying.", "桌面端已关闭该工具权限", "", true
		}
	case "clipboard_write":
		if !caps.ClipboardWrite {
			return "Desktop client has disabled the clipboard_write permission switch. Ask the user to enable it in desktop settings before retrying.", "桌面端已关闭该工具权限", "", true
		}
	case "open_resource":
		if !caps.OpenResource {
			return "Desktop client has disabled the open_resource permission switch. Ask the user to enable it in desktop settings before retrying.", "桌面端已关闭该工具权限", "", true
		}
	case "file_glob", "file_grep", "file_read":
		if !caps.FileRead {
			return fmt.Sprintf("Desktop client has disabled local file read permission (%s). Ask the user to enable it in desktop settings before retrying.", name), "桌面端已关闭该工具权限", "", true
		}
		if caps.AuthorizedDirCount <= 0 {
			return fmt.Sprintf("Desktop client has no authorized local directories configured, so %s is unavailable. Ask the user to authorize at least one folder in desktop settings before retrying.", name), "桌面端尚未授权本地目录", "", true
		}
	case "file_write", "file_edit":
		if !caps.FileWrite {
			return fmt.Sprintf("Desktop client has disabled local file write permission (%s). Ask the user to enable it in desktop settings before retrying.", name), "桌面端已关闭该工具权限", "", true
		}
		if caps.AuthorizedDirCount <= 0 {
			return fmt.Sprintf("Desktop client has no authorized local directories configured, so %s is unavailable. Ask the user to authorize at least one folder in desktop settings before retrying.", name), "桌面端尚未授权本地目录", "", true
		}
	case "shell_exec", "shell_output", "shell_kill":
		if !caps.ShellExec {
			return fmt.Sprintf("Desktop client has disabled local shell execution permission (%s). Ask the user to enable it in desktop settings before retrying.", name), "桌面端已关闭该工具权限", "", true
		}
		if caps.AuthorizedDirCount <= 0 {
			return fmt.Sprintf("Desktop client has no authorized local directories configured, so %s is unavailable. Ask the user to authorize at least one folder in desktop settings before retrying.", name), "桌面端尚未授权本地目录", "", true
		}
	default:
		return fmt.Sprintf("Desktop client does not support or has disabled permission for %s.", name), "桌面端已关闭该工具权限", "", true
	}
	return "", "", "", false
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
			DisplayLabel: "capture screen",
			RunningLabel: "正在查看当前屏幕",
			ActionLabel:  "查看屏幕",
			CapsuleMode:  agent.CapsuleModeReadGroup,
			DomainGroup:  "Desktop Local Tools",
			SearchKeywords: []string{
				"screen", "screenshot", "capture", "window", "截屏", "截图", "屏幕", "看屏幕", "当前窗口",
			},
			Definition: llm.ToolDefinition{
				Name:        "screen_capture",
				Description: "Capture the user's current computer screen for visual inspection (supports full screen 'full' or active window 'window'; Linux may fall back from window to full screen). Available only when the current model supports vision.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"region": map[string]any{
							"type":        "string",
							"enum":        []string{"full", "window"},
							"description": "Capture region: 'full' (entire screen, default) or 'window' (active foreground window).",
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
			DisplayLabel: "read clipboard",
			RunningLabel: "正在读取剪贴板",
			ActionLabel:  "读取剪贴板",
			CapsuleMode:  agent.CapsuleModeReadGroup,
			DomainGroup:  "Desktop Local Tools",
			SearchKeywords: []string{
				"clipboard", "paste", "read", "剪贴板", "粘贴板", "复制的内容",
			},
			Definition: llm.ToolDefinition{
				Name:        "clipboard_read",
				Description: "Read the current text or image content from the user's local clipboard.",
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
			DisplayLabel: "write clipboard",
			RunningLabel: "正在写入剪贴板",
			ActionLabel:  "写入剪贴板",
			CapsuleMode:  agent.CapsuleModeReceipt,
			DomainGroup:  "Desktop Local Tools",
			SearchKeywords: []string{
				"clipboard", "copy", "write", "剪贴板", "复制", "写入剪贴板",
			},
			Definition: llm.ToolDefinition{
				Name:        "clipboard_write",
				Description: "Write prepared text to the user's local clipboard. Prompts for confirmation in tiered permission mode, or writes directly with a receipt in allow-all mode.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"text": map[string]any{
							"type":        "string",
							"description": "Text content to copy to the user's clipboard.",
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
			DisplayLabel: "open resource",
			RunningLabel: "正在打开资源",
			ActionLabel:  "打开资源",
			CapsuleMode:  agent.CapsuleModeReceipt,
			DomainGroup:  "Desktop Local Tools",
			SearchKeywords: []string{
				"open", "url", "browser", "file", "reveal", "finder", "app", "打开", "浏览器", "文件", "定位", "应用",
			},
			Definition: llm.ToolDefinition{
				Name:        "open_resource",
				Description: "Open an http/https webpage URL, open a local file inside an authorized directory, reveal a file in Finder/Explorer, or launch an application on the user's computer.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"action": map[string]any{
							"type":        "string",
							"enum":        []string{"url", "file", "reveal", "app"},
							"description": "Action type: 'url' (open webpage), 'file' (open local file), 'reveal' (show file in file manager), or 'app' (launch application).",
						},
						"target": map[string]any{
							"type":        "string",
							"description": "Target URL, local file path, or application name.",
						},
					},
					"required": []string{"action", "target"},
				},
			},
		})
	}

	out = append(out, v24cDescriptors(caps)...)
	out = append(out, browserToolsDescriptors()...)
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
	if insp, handled := p.inspectBrowserTool(ctx, execCtx, caps, call); handled {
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

// verifyBotAllowsClientTools verifies the bot exists and belongs to the user before client tool execution.
func (p *ClientToolProvider) verifyBotAllowsClientTools(ctx context.Context, userID, botID string) error {
	if p.store == nil || strings.TrimSpace(userID) == "" || strings.TrimSpace(botID) == "" {
		return nil
	}
	if _, err := p.store.GetBotByID(ctx, userID, botID); err != nil {
		return fmt.Errorf("failed to verify assistant client tool permissions: %w", err)
	}
	return nil
}

func (p *ClientToolProvider) Execute(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	if !clientLocalConfigAllowed(execCtx) {
		return agent.ToolExecutionResult{
			Content: "Local desktop tools are unavailable in this assistant configuration or unattended mode.",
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
			if msg, sum, errCode, blocked := clientToolPermissionError(call.Name, execCtx.ClientCapabilities); blocked {
				return agent.ToolExecutionResult{
					Content:   msg,
					Summary:   sum,
					ErrorCode: errCode,
					IsError:   true,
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
	if msg, sum, errCode, blocked := clientToolPermissionError(call.Name, liveCaps); blocked {
		return agent.ToolExecutionResult{
			Content:   msg,
			Summary:   sum,
			ErrorCode: errCode,
			IsError:   true,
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
	if res, err, handled := p.executeBrowserTool(ctx, execCtx, liveCaps, call, onProgress); handled {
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
			Content: "client tool hub is not initialized",
			IsError: true,
		}, fmt.Errorf("clienttools hub unavailable")
	}
	instanceID := strings.TrimSpace(approval.ClientInstanceID)
	if instanceID == "" {
		return agent.ToolExecutionResult{
			Content: "missing bound desktop client instance ID; cannot run local tool",
			IsError: true,
		}, ErrClientOffline
	}
	rec, err := p.hub.GetPresence(ctx, approval.UserID, instanceID)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("failed to verify desktop client online status: %v", err),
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
	if msg, sum, errCode, blocked := clientToolPermissionError(approval.ToolName, &rec.Capabilities); blocked {
		return agent.ToolExecutionResult{
			Content:   msg,
			Summary:   sum,
			ErrorCode: errCode,
			IsError:   true,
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
	if res, err, handled := p.executeApprovedBrowserTool(ctx, approval, &rec.Capabilities, runID, instanceID, callID, rawArgs, onProgress); handled {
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
				msg = "local tool execution failed"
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
			Content:         firstNonEmpty(res.Content, res.Summary, "ok"),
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
			Content: "The active model does not support vision (supports_vision=false), so screenshots cannot be inspected. Let the user know politely that this model cannot view images and suggest switching to a vision-capable model.",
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
				Content: fmt.Sprintf("screen_capture invalid JSON arguments: %v (optional parameter: region='full' or 'window')", err),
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
			Content: fmt.Sprintf("screen_capture region must be 'full' or 'window', got %q", args.Region),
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
				Content: "Desktop client lacks OS Screen Recording permission. Ask the user to grant Screen Recording permission to Fairy in system settings (e.g., macOS System Settings -> Privacy & Security -> Screen Recording) and restart the app.",
				Summary: "需要开启屏幕录制权限",
				IsError: true,
			}, nil
		}
		return agent.ToolExecutionResult{
			Content: firstNonEmpty(res.ErrorMessage, "screen capture failed"),
			Summary: "截屏失败",
			IsError: true,
		}, nil
	}

	imgBytes, mimeType, err := decodeClientImage(res.ImageBase64, res.MediaType)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("invalid screenshot payload from desktop client: %v", err),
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
		fallbackNote = "Window-only capture is unsupported in this Linux desktop environment; fell back to full screen capture."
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
			Content: firstNonEmpty(res.ErrorMessage, "failed to read clipboard"),
			Summary: "读取剪贴板失败",
			IsError: true,
		}, nil
	}

	if strings.TrimSpace(res.ImageBase64) != "" {
		if !execCtx.Model.SupportsVision {
			return agent.ToolExecutionResult{
				Content: "Clipboard currently holds an image, but the active model does not support vision (supports_vision=false).",
				Summary: "剪贴板为图片（当前模型不支持看图）",
				IsError: false,
			}, nil
		}
		imgBytes, mimeType, err := decodeClientImage(res.ImageBase64, res.MediaType)
		if err != nil {
			return agent.ToolExecutionResult{
				Content: fmt.Sprintf("failed to decode clipboard image: %v", err),
				IsError: true,
			}, nil
		}
		return agent.ToolExecutionResult{
			Content: `{"ok":true,"kind":"image","note":"Clipboard image attached; inspect it directly to answer."}`,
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
		content = "(clipboard is empty)"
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
			Content: fmt.Sprintf("clipboard_write invalid arguments: %v", err),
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
		msg := firstNonEmpty(res.ErrorMessage, "failed to write clipboard")
		return agent.ToolExecutionResult{
			Content: msg,
			Summary: firstNonEmpty(res.ErrorMessage, "写入剪贴板失败"),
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
			Content: fmt.Sprintf("open_resource validation failed: %v", err),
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
		msg := firstNonEmpty(res.ErrorMessage, "failed to open resource")
		return agent.ToolExecutionResult{
			Content: msg,
			Summary: firstNonEmpty(res.ErrorMessage, "打开资源失败"),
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
		return "Desktop client disconnected; the local tool execution was interrupted."
	case errors.Is(err, ErrClientTimeout):
		return "Desktop client timed out before completing the local tool action."
	case errors.Is(err, ErrClientCanceled):
		return "Local tool execution was stopped by the user."
	default:
		return fmt.Sprintf("local tool invocation failed: %v", err)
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
