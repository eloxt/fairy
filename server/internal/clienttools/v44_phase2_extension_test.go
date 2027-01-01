package clienttools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV44Phase2_UserExtensionCapabilitiesAndToolGating(t *testing.T) {
	ctx := context.Background()
	prov := NewClientToolProvider(nil, nil)

	// 1. Connected MV3 extension: full 13 browser tools enabled, zero readonly degradation.
	connectedCaps := &protocol.ClientCapabilitiesDTO{
		InstanceID:        "macos-ext-1",
		Platform:          "macos",
		PermissionMode:    protocol.ClientPermissionTiered,
		BrowserAutomation: true,
		BrowserMode:       protocol.SanitizeBrowserMode(protocol.BrowserModeUserExtension),
		BrowserEngine:     protocol.SanitizeBrowserEngine(protocol.BrowserEngineMV3Extension),
	}
	if connectedCaps.BrowserMode != protocol.BrowserModeUserExtension {
		t.Fatalf("expected BrowserMode=%q, got %q", protocol.BrowserModeUserExtension, connectedCaps.BrowserMode)
	}
	if connectedCaps.BrowserEngine != protocol.BrowserEngineMV3Extension {
		t.Fatalf("expected BrowserEngine=%q, got %q", protocol.BrowserEngineMV3Extension, connectedCaps.BrowserEngine)
	}

	all13 := []string{
		"browser_navigate", "browser_snapshot", "browser_screenshot", "browser_scroll",
		"browser_click", "browser_type", "browser_press_key", "browser_select",
		"browser_wait_for", "browser_back", "browser_tabs",
		"browser_upload_file", "browser_request_human",
	}

	execCtxConnected := agent.ExecutionContext{
		UserID:             "u-ext-1",
		BotID:              "b-ext-1",
		ClientOnline:       true,
		ClientInstanceID:   "macos-ext-1",
		ClientCapabilities: connectedCaps,
	}

	for _, toolName := range all13 {
		if !isClientToolEnabledByPresence(toolName, connectedCaps) {
			t.Fatalf("expected %s enabled when user_extension is connected", toolName)
		}
		if agent.IsBrowserToolDisabledInReadOnlyMode(toolName, connectedCaps.BrowserMode) {
			t.Fatalf("expected %s NOT disabled as readonly in user_extension mode", toolName)
		}
		rawArgs := json.RawMessage(`{}`)
		if toolName == "browser_upload_file" {
			rawArgs = json.RawMessage(`{"ref":"e1","files":["Docs/report.pdf"],"site_origin":"https://example.com"}`)
		}
		insp := prov.InspectTool(ctx, execCtxConnected, llm.ToolCall{
			ID:        "tc_" + toolName,
			Name:      toolName,
			Arguments: rawArgs,
		})
		if !insp.Found {
			t.Fatalf("expected InspectTool(%s) Found=true in connected user_extension mode", toolName)
		}
		if toolName == "browser_upload_file" {
			if !insp.RequiresApproval || insp.RiskLevel != protocol.ToolApprovalRiskDestructive {
				t.Fatalf("browser_upload_file must still require destructive approval in user_extension mode")
			}
		}
	}

	// 2. Disconnected MV3 extension: user selected daily browser extension mode, but extension not yet paired.
	// Desktop reports browser_automation=false, browser_mode=user_extension, browser_engine=mv3_extension.
	disconnectedCaps := &protocol.ClientCapabilitiesDTO{
		InstanceID:        "macos-ext-1",
		Platform:          "macos",
		PermissionMode:    protocol.ClientPermissionTiered,
		BrowserAutomation: false,
		BrowserMode:       protocol.BrowserModeUserExtension,
		BrowserEngine:     protocol.BrowserEngineMV3Extension,
	}

	for _, toolName := range all13 {
		if isClientToolEnabledByPresence(toolName, disconnectedCaps) {
			t.Fatalf("expected %s disabled when user_extension is disconnected (browser_automation=false)", toolName)
		}
		msg, summary, blocked := clientToolPermissionError(toolName, disconnectedCaps)
		if !blocked {
			t.Fatalf("expected blocked=true for %s when user_extension is disconnected", toolName)
		}
		if !strings.Contains(msg, "extension is not connected") {
			t.Fatalf("expected clear extension pairing guidance error, got %q", msg)
		}
		if summary == "" {
			t.Fatalf("expected non-empty summary for disconnected user_extension")
		}
	}

	// 3. Execute returns structured pairing guidance error without attempting WS RPC.
	execCtxDisconnected := agent.ExecutionContext{
		UserID:             "u-ext-1",
		BotID:              "b-ext-1",
		ClientOnline:       true,
		ClientInstanceID:   "macos-ext-1",
		ClientCapabilities: disconnectedCaps,
	}
	res, err := prov.Execute(ctx, execCtxDisconnected, llm.ToolCall{
		ID:        "tc_nav_disconnected",
		Name:      "browser_navigate",
		Arguments: json.RawMessage(`{"url":"https://example.com"}`),
	})
	if err != nil {
		t.Fatalf("unexpected hard error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "extension is not connected") {
		t.Fatalf("expected structured extension pairing error, got IsError=%v Content=%q", res.IsError, res.Content)
	}
}
