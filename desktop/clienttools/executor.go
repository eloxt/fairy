package clienttools

import (
	"context"
	"image"
	"runtime"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// ConfigSnapshot is the read-only local permission & allowlist snapshot used by Executor
// for defense-in-depth enforcement on every tool_invoke frame.
type ConfigSnapshot struct {
	PermissionMode       protocol.ClientPermissionMode
	ConfirmHighRiskShell bool
	AllowScreenCapture   bool
	AllowClipboard       bool
	AuthorizedDirs       []string
	AllowFileWrite       bool
	AllowOpenResource    bool
	AllowShellExec       bool
}

// ScreenWindowInfo describes a capturable OS window.
type ScreenWindowInfo struct {
	ID    uint64
	Title string
	App   string
}

// ScreenCapturer abstracts mygo/plugins/screencapture for zero-CGO execution & deterministic testing.
type ScreenCapturer interface {
	HasAccess() bool
	ListWindows(ctx context.Context) ([]ScreenWindowInfo, error)
	CaptureFull(ctx context.Context) (*image.RGBA, error)
	CaptureWindow(ctx context.Context, windowID uint64) (*image.RGBA, error)
}

// PermissionChecker abstracts mygo/plugins/permissionflow for macOS TCC Screen Recording checks.
type PermissionChecker interface {
	CheckScreenRecording() (granted bool, supported bool, err error)
	OpenScreenRecordingSettings() error
}

// ClipboardProvider abstracts mygo.Clipboard for text & PNG image reading/writing.
type ClipboardProvider interface {
	ReadText() string
	WriteText(text string)
	ReadImage() []byte
}

// ResourceOpener abstracts mygo.Shell & safe non-shell app launch.
type ResourceOpener interface {
	OpenExternal(rawURL string) error
	OpenPath(absPath string) error
	RevealItem(absPath string) error
	LaunchApp(appName string) error
}

// Dependencies holds injectable OS capability adapters (defaults to native MyGo implementations).
type Dependencies struct {
	Platform              string // "darwin" | "windows" | "linux"; defaults to runtime.GOOS
	Screen                ScreenCapturer
	Permission            PermissionChecker
	Clipboard             ClipboardProvider
	Resource              ResourceOpener
	ShellProgressInterval        time.Duration // optional; defaults to 250ms
	ShellSilentHeartbeatInterval time.Duration // optional; defaults to 1s
}

// Executor runs V2.4-B/V2.4-C native client tools with local defense-in-depth checks.
type Executor struct {
	getConfig                    func() ConfigSnapshot
	deps                         Dependencies
	shells                       *ShellSessionManager
	fileLocks                    *pathLockTable
	shellProgressInterval        time.Duration
	shellSilentHeartbeatInterval time.Duration
}

func NewExecutor(getConfig func() ConfigSnapshot, deps Dependencies) *Executor {
	if strings.TrimSpace(deps.Platform) == "" {
		deps.Platform = runtime.GOOS
	}
	if deps.Screen == nil {
		deps.Screen = nativeScreenCapturer{}
	}
	if deps.Permission == nil {
		deps.Permission = nativePermissionChecker{}
	}
	if deps.Clipboard == nil {
		deps.Clipboard = nativeClipboardProvider{}
	}
	if deps.Resource == nil {
		deps.Resource = nativeResourceOpener{}
	}
	return &Executor{
		getConfig:                    getConfig,
		deps:                         deps,
		shells:                       NewShellSessionManager(),
		fileLocks:                    newPathLockTable(),
		shellProgressInterval:        deps.ShellProgressInterval,
		shellSilentHeartbeatInterval: deps.ShellSilentHeartbeatInterval,
	}
}

// Close immediately terminates all active shell sessions and process trees.
func (e *Executor) Close() {
	if e != nil && e.shells != nil {
		e.shells.CloseAll()
	}
}

// KillApproval terminates any active shell process tree associated with approvalID.
func (e *Executor) KillApproval(approvalID string) bool {
	if e == nil || e.shells == nil {
		return false
	}
	return e.shells.KillByApprovalID(approvalID)
}

// KillCall terminates any active shell process tree associated with callID.
func (e *Executor) KillCall(callID string) bool {
	if e == nil || e.shells == nil {
		return false
	}
	return e.shells.KillByCallID(callID)
}

// ActiveShellCount returns the number of currently running shell sessions.
func (e *Executor) ActiveShellCount() int {
	if e == nil || e.shells == nil {
		return 0
	}
	return e.shells.ActiveCount()
}

func (e *Executor) config() ConfigSnapshot {
	if e != nil && e.getConfig != nil {
		return e.getConfig()
	}
	return ConfigSnapshot{
		PermissionMode:       protocol.ClientPermissionTiered,
		ConfirmHighRiskShell: true,
	}
}

func (e *Executor) platform() string {
	if e != nil && strings.TrimSpace(e.deps.Platform) != "" {
		return strings.ToLower(strings.TrimSpace(e.deps.Platform))
	}
	return runtime.GOOS
}

func failResult(req protocol.WSToolInvokePayload, code, msg string) protocol.WSToolResultPayload {
	return protocol.WSToolResultPayload{
		CallID:       req.CallID,
		ApprovalID:   req.ApprovalID,
		ToolName:     req.ToolName,
		OK:           false,
		ErrorCode:    code,
		ErrorMessage: msg,
	}
}

var supportedToolNames = []string{
	"screen_capture",
	"clipboard_read",
	"clipboard_write",
	"open_resource",
	"file_glob",
	"file_grep",
	"file_read",
	"file_write",
	"file_edit",
	"shell_exec",
	"shell_output",
	"shell_kill",
}

// SupportedToolNames returns the authoritative read-only list of all local desktop client tool
// names handled by Executor.Execute.
func SupportedToolNames() []string {
	out := make([]string, len(supportedToolNames))
	copy(out, supportedToolNames)
	return out
}

// Execute implements ToolInvokeHandler for WSClient.
func (e *Executor) Execute(ctx context.Context, req protocol.WSToolInvokePayload, onProgress func(protocol.WSToolProgressPayload)) protocol.WSToolResultPayload {
	if ctx.Err() != nil {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     req.ToolName,
			OK:           false,
			ErrorCode:    "canceled",
			ErrorMessage: ctT("ct.exec.canceled"),
		}
	}

	cfg := e.config()
	switch strings.TrimSpace(req.ToolName) {
	case "screen_capture":
		return e.execScreenCapture(ctx, cfg, req)
	case "clipboard_read":
		return e.execClipboardRead(ctx, cfg, req)
	case "clipboard_write":
		return e.execClipboardWrite(ctx, cfg, req)
	case "open_resource":
		return e.execOpenResource(ctx, cfg, req)
	case "file_glob":
		return e.execFileGlob(ctx, cfg, req)
	case "file_grep":
		return e.execFileGrep(ctx, cfg, req)
	case "file_read":
		return e.execFileRead(ctx, cfg, req)
	case "file_write":
		return e.execFileWrite(ctx, cfg, req)
	case "file_edit":
		return e.execFileEdit(ctx, cfg, req)
	case "shell_exec":
		return e.execShellExec(ctx, cfg, req, onProgress)
	case "shell_output":
		return e.execShellOutput(ctx, cfg, req)
	case "shell_kill":
		return e.execShellKill(ctx, cfg, req)
	default:
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     req.ToolName,
			OK:           false,
			ErrorCode:    "unsupported_tool",
			ErrorMessage: ctTf("ct.exec.unsupported_tool", req.ToolName),
		}
	}
}
