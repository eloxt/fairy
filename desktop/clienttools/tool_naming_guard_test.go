package clienttools

import (
	"context"
	"image"
	"regexp"
	"strings"
	"testing"

	"github.com/eloxt/fairy/shared/protocol"
)

var desktopBuiltinToolNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func isValidDesktopBuiltinToolName(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	if !desktopBuiltinToolNameRe.MatchString(name) {
		return false
	}
	if strings.HasSuffix(name, "_") || strings.Contains(name, "__") {
		return false
	}
	return true
}

type guardStubScreen struct{}

func (guardStubScreen) HasAccess() bool                                          { return false }
func (guardStubScreen) ListWindows(context.Context) ([]ScreenWindowInfo, error)  { return nil, nil }
func (guardStubScreen) CaptureFull(context.Context) (*image.RGBA, error)         { return nil, nil }
func (guardStubScreen) CaptureWindow(context.Context, uint64) (*image.RGBA, error) { return nil, nil }

type guardStubPermission struct{}

func (guardStubPermission) CheckScreenRecording() (bool, bool, error) { return false, true, nil }
func (guardStubPermission) OpenScreenRecordingSettings() error        { return nil }

type guardStubClipboard struct{}

func (guardStubClipboard) ReadText() string  { return "" }
func (guardStubClipboard) WriteText(string)  {}
func (guardStubClipboard) ReadImage() []byte { return nil }

type guardStubResource struct{}

func (guardStubResource) OpenExternal(string) error { return nil }
func (guardStubResource) OpenPath(string) error     { return nil }
func (guardStubResource) RevealItem(string) error   { return nil }
func (guardStubResource) LaunchApp(string) error    { return nil }

// TestToolNamingGuard_DesktopSupportedTools enforces Guard 3 from tool-naming-audit.md:
// SupportedToolNames() must be non-empty, duplicate-free, strictly snake_case, and 100% wired in
// Executor.Execute (never returning ErrorCode == "unsupported_tool").
func TestToolNamingGuard_DesktopSupportedTools(t *testing.T) {
	names := SupportedToolNames()
	if len(names) == 0 {
		t.Fatal("SupportedToolNames() must not be empty")
	}
	if len(names) != 12 {
		t.Fatalf("expected 12 local client tools, got %d: %v", len(names), names)
	}

	// Ensure returned slice is a defensive copy.
	namesCopy := SupportedToolNames()
	namesCopy[0] = "mutated_name"
	if SupportedToolNames()[0] == "mutated_name" {
		t.Fatal("SupportedToolNames() must return a read-only copy")
	}

	exec := NewExecutor(func() ConfigSnapshot {
		return ConfigSnapshot{
			PermissionMode:       protocol.ClientPermissionTiered,
			ConfirmHighRiskShell: true,
		}
	}, Dependencies{
		Platform:   "darwin",
		Screen:     guardStubScreen{},
		Permission: guardStubPermission{},
		Clipboard:  guardStubClipboard{},
		Resource:   guardStubResource{},
	})
	defer exec.Close()

	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, dup := seen[name]; dup {
			t.Errorf("duplicate tool name %q in SupportedToolNames()", name)
		}
		seen[name] = struct{}{}

		if !isValidDesktopBuiltinToolName(name) {
			t.Errorf("desktop client tool %q violates strict snake_case", name)
		}

		res := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
			CallID:   "guard-" + name,
			ToolName: name,
		}, nil)
		if res.ErrorCode == "unsupported_tool" {
			t.Errorf("SupportedToolNames() entry %q is not dispatched by Executor.Execute (got unsupported_tool)", name)
		}
	}

	// Negative check: unknown tool must still return unsupported_tool.
	unknown := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:   "guard-unknown",
		ToolName: "not_a_real_tool",
	}, nil)
	if unknown.ErrorCode != "unsupported_tool" {
		t.Fatalf("expected unsupported_tool for unknown tool, got %+v", unknown)
	}
}
