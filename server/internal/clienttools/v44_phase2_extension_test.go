package clienttools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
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
		msg, summary, errCode, blocked := clientToolPermissionError(toolName, disconnectedCaps)
		if !blocked {
			t.Fatalf("expected blocked=true for %s when user_extension is disconnected", toolName)
		}
		if errCode != BrowserExtensionNotConnectedErrorCode {
			t.Fatalf("expected errCode=%q for %s, got %q", BrowserExtensionNotConnectedErrorCode, toolName, errCode)
		}
		if !strings.Contains(msg, "extension is not connected") {
			t.Fatalf("expected clear extension pairing guidance error, got %q", msg)
		}
		if summary == "" {
			t.Fatalf("expected non-empty summary for disconnected user_extension")
		}
	}

	// 3. Execute returns structured pairing guidance error with extension_not_connected ErrorCode without attempting WS RPC.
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
	if !res.IsError || res.ErrorCode != BrowserExtensionNotConnectedErrorCode || !strings.Contains(res.Content, "extension is not connected") {
		t.Fatalf("expected structured extension_not_connected error, got IsError=%v ErrorCode=%q Content=%q", res.IsError, res.ErrorCode, res.Content)
	}
}

func TestV44Phase2R2_ExtensionNotConnectedErrorCodePropagation(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	defer bus.Close()
	defer cache.Close()

	authSvc, user, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)
	hub := NewHub(authSvc, bus, cache, HubOptions{})
	defer hub.Shutdown(ctx)

	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	bot, err := st.CreateBot(ctx, store.Bot{
		UserID:           user.ID,
		Name:             "ExtErrBot",
		AllowClientTools: true,
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	conn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"mac-ext-r2"},
		},
	})
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer conn.CloseNow()

	sendHelloAndReadAck(t, ctx, conn, protocol.ClientCapabilitiesDTO{
		Platform:          "macos",
		PermissionMode:    protocol.ClientPermissionTiered,
		BrowserAutomation: true,
		BrowserMode:       protocol.BrowserModeUserExtension,
		BrowserEngine:     protocol.BrowserEngineMV3Extension,
	})

	// Fake desktop disconnects extension mid-flight and returns extension_not_connected for all browser calls.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, raw, readErr := conn.Read(ctx)
			if readErr != nil {
				return
			}
			var env protocol.WSClientEnvelope
			if json.Unmarshal(raw, &env) != nil {
				continue
			}
			if env.Type != protocol.WSMsgToolInvoke {
				continue
			}
			var inv protocol.WSToolInvokePayload
			if json.Unmarshal(env.Payload, &inv) != nil {
				continue
			}
			resPayload, _ := json.Marshal(protocol.WSToolResultPayload{
				CallID:       inv.CallID,
				ToolName:     inv.ToolName,
				OK:           false,
				ErrorCode:    BrowserExtensionNotConnectedErrorCode,
				ErrorMessage: "Daily browser extension is not connected.",
			})
			resEnv, _ := json.Marshal(protocol.WSClientEnvelope{
				Type:    protocol.WSMsgToolResult,
				Payload: resPayload,
			})
			_ = conn.Write(ctx, websocket.MessageText, resEnv)
		}
	}()

	prov := NewClientToolProvider(hub, st)
	execCtx := agent.ExecutionContext{
		UserID:           user.ID,
		BotID:            bot.ID,
		RunID:            "run-ext-r2",
		ClientOnline:     true,
		ClientInstanceID: "mac-ext-r2",
		Model:            store.Model{SupportsVision: true},
	}

	cases := []struct {
		name string
		call llm.ToolCall
	}{
		{
			name: "generic_navigate",
			call: llm.ToolCall{ID: "tc_nav", Name: "browser_navigate", Arguments: json.RawMessage(`{"url":"https://example.com"}`)},
		},
		{
			name: "screenshot",
			call: llm.ToolCall{ID: "tc_shot", Name: "browser_screenshot", Arguments: json.RawMessage(`{}`)},
		},
		{
			name: "upload_file",
			call: llm.ToolCall{ID: "tc_up", Name: "browser_upload_file", Arguments: json.RawMessage(`{"ref":"e1","files":["Docs/a.pdf"],"site_origin":"https://example.com"}`)},
		},
	}

	for _, tc := range cases {
		res, execErr := prov.Execute(ctx, execCtx, tc.call)
		if execErr != nil {
			t.Fatalf("%s: unexpected hard error: %v", tc.name, execErr)
		}
		if !res.IsError {
			t.Fatalf("%s: expected IsError=true", tc.name)
		}
		if res.ErrorCode != BrowserExtensionNotConnectedErrorCode {
			t.Fatalf("%s: expected ErrorCode=%q, got %q", tc.name, BrowserExtensionNotConnectedErrorCode, res.ErrorCode)
		}
		if res.ErrorCode == BrowserReadOnlyErrorCode {
			t.Fatalf("%s: must never downgrade to BROWSER_READONLY_FALLBACK", tc.name)
		}
		if res.Summary != "日常浏览器扩展尚未连接" {
			t.Fatalf("%s: expected clean Chinese summary, got %q", tc.name, res.Summary)
		}
	}

	_ = conn.Close(websocket.StatusNormalClosure, "done")
	<-done
}
