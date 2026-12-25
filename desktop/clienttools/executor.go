package clienttools

import (
	"context"
	"fmt"
	"image"
	"runtime"
	"strings"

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
	Platform   string // "darwin" | "windows" | "linux"; defaults to runtime.GOOS
	Screen     ScreenCapturer
	Permission PermissionChecker
	Clipboard  ClipboardProvider
	Resource   ResourceOpener
}

// Executor runs lightweight V2.4-B native client tools with local defense-in-depth checks.
type Executor struct {
	getConfig func() ConfigSnapshot
	deps      Dependencies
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
		getConfig: getConfig,
		deps:      deps,
	}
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

// Execute implements ToolInvokeHandler for WSClient.
func (e *Executor) Execute(ctx context.Context, req protocol.WSToolInvokePayload, _ func(protocol.WSToolProgressPayload)) protocol.WSToolResultPayload {
	if ctx.Err() != nil {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     req.ToolName,
			OK:           false,
			ErrorCode:    "canceled",
			ErrorMessage: "本机工具执行已取消。",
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
	default:
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     req.ToolName,
			OK:           false,
			ErrorCode:    "unsupported_tool",
			ErrorMessage: fmt.Sprintf("当前版本桌面端暂不支持本机工具：%s", req.ToolName),
		}
	}
}
