package clienttools

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV27_ServerUITools_OfflineAndDisabledAllowClientTools(t *testing.T) {
	prov := NewUIToolProvider()

	// Interactive turn with ClientOnline=false AND AllowClientTools=false:
	// ask_user_question MUST stay exposed as ToolSourceBuiltinServer core tool,
	// while todo_write has been removed and MUST NOT be exposed.
	offlineDisabledCtx := agent.ExecutionContext{
		UserID:           "u1",
		BotID:            "b1",
		AllowClientTools: false,
		ClientOnline:     false,
		IsScheduled:      false,
		Unattended:       false,
		Model:            store.Model{SupportsTools: true},
	}
	descs := prov.Descriptors(context.Background(), offlineDisabledCtx)
	byID := make(map[string]agent.ToolDescriptor, len(descs))
	for _, d := range descs {
		byID[d.ID] = d
	}
	if _, forbidden := byID["todo_write"]; forbidden {
		t.Fatalf("todo_write has been removed and must NOT be exposed")
	}
	if d, ok := byID["ask_user_question"]; !ok {
		t.Fatalf("expected ask_user_question exposed when ClientOnline=false & AllowClientTools=false")
	} else if d.Source != agent.ToolSourceBuiltinServer || !d.AlwaysLoaded {
		t.Fatalf("expected ask_user_question Source=builtin_server AlwaysLoaded=true, got source=%q always=%v", d.Source, d.AlwaysLoaded)
	}
	// V2.16: Rich UI tools (ui_chart, ui_widget) are always available in interactive turns regardless of legacy AllowClientTools.
	for _, id := range []string{"ui_chart", "ui_widget"} {
		if _, ok := byID[id]; !ok {
			t.Fatalf("V2.16: expected %q exposed in interactive turn even with legacy AllowClientTools=false", id)
		}
	}

	// Executing removed todo_write must return an unknown-tool error.
	todoArgs, _ := json.Marshal(map[string]any{
		"items": []map[string]any{
			{"id": "t1", "title": "Ship V2.7", "status": "in_progress"},
		},
	})
	execRes, err := prov.Execute(context.Background(), offlineDisabledCtx, llm.ToolCall{
		ID:        "tc-todo",
		Name:      "todo_write",
		Arguments: todoArgs,
	})
	if err == nil || !execRes.IsError {
		t.Fatalf("expected removed todo_write to return error and IsError=true, got res=%+v err=%v", execRes, err)
	}

	// AllowClientTools=true & ClientOnline=false -> ui_chart & ui_widget ALSO exposed!
	offlineEnabledCtx := offlineDisabledCtx
	offlineEnabledCtx.AllowClientTools = true
	descsEnabled := prov.Descriptors(context.Background(), offlineEnabledCtx)
	enabledIDs := make(map[string]bool, len(descsEnabled))
	for _, d := range descsEnabled {
		enabledIDs[d.ID] = true
	}
	if enabledIDs["todo_write"] {
		t.Fatalf("todo_write must NOT be exposed when AllowClientTools=true")
	}
	for _, id := range []string{"ask_user_question", "ui_chart", "ui_widget"} {
		if !enabledIDs[id] {
			t.Fatalf("expected %q exposed when AllowClientTools=true & ClientOnline=false", id)
		}
	}

	// Scheduled / unattended -> ask_user_question hidden!
	schedCtx := offlineEnabledCtx
	schedCtx.IsScheduled = true
	if got := prov.Descriptors(context.Background(), schedCtx); len(got) != 0 {
		t.Fatalf("expected 0 UI tools on scheduled turn, got %d", len(got))
	}
	unattendedCtx := offlineEnabledCtx
	unattendedCtx.Unattended = true
	if got := prov.Descriptors(context.Background(), unattendedCtx); len(got) != 0 {
		t.Fatalf("expected 0 UI tools on unattended turn, got %d", len(got))
	}
}

func TestV27_LocalClientTools_StableSchemasOfflineAndCleanOfflineError(t *testing.T) {
	prov := NewClientToolProvider(nil, nil)
	caps := &protocol.ClientCapabilitiesDTO{
		Platform:             "macos",
		ScreenCapture:        true,
		ClipboardRead:        true,
		ClipboardWrite:       true,
		OpenResource:         true,
		FileRead:             true,
		FileWrite:            true,
		ShellExec:            true,
		AuthorizedDirCount:   2,
		AuthorizedDirAliases: []string{"SECRET_DYNAMIC_ALIAS_A", "SECRET_DYNAMIC_ALIAS_B"},
	}

	onlineCtx := agent.ExecutionContext{
		UserID:             "u1",
		BotID:              "b1",
		AllowClientTools:   true,
		ClientOnline:       true,
		ClientCapabilities: caps,
		Model:              store.Model{SupportsTools: true, SupportsVision: true},
	}
	offlineCtx := onlineCtx
	offlineCtx.ClientOnline = false
	offlineCtx.ClientCapabilities = nil // offline device has no live capabilities snapshot

	onlineDescs := prov.Descriptors(context.Background(), onlineCtx)
	offlineDescs := prov.Descriptors(context.Background(), offlineCtx)
	if len(onlineDescs) == 0 || len(offlineDescs) == 0 {
		t.Fatalf("expected non-empty descriptors online (%d) and offline (%d)", len(onlineDescs), len(offlineDescs))
	}

	// Verify dynamic AuthorizedDirAliases never leak into tool schema descriptions (would bust KV cache).
	for _, d := range onlineDescs {
		if strings.Contains(d.Definition.Description, "SECRET_DYNAMIC_ALIAS") {
			t.Fatalf("tool %q description leaked dynamic AuthorizedDirAliases: %q", d.ID, d.Definition.Description)
		}
	}

	// Verify schemas for overlapping tools are byte-identical online vs offline.
	offlineMap := make(map[string]llm.ToolDefinition, len(offlineDescs))
	for _, d := range offlineDescs {
		offlineMap[d.ID] = d.Definition
	}
	for _, d := range onlineDescs {
		offDef, ok := offlineMap[d.ID]
		if !ok {
			t.Fatalf("tool %q present online but missing offline (KV cache instability)", d.ID)
		}
		if !reflect.DeepEqual(d.Definition, offDef) {
			t.Fatalf("tool %q definition differed online vs offline!\nonline=%+v\noffline=%+v", d.ID, d.Definition, offDef)
		}
	}

	// Verify InspectTool does NOT create an approval card when ClientOnline=false, and Execute returns ClientOfflineToolError.
	insp := prov.InspectTool(context.Background(), offlineCtx, llm.ToolCall{
		ID:        "tc-shell-off",
		Name:      "shell_exec",
		Arguments: json.RawMessage(`{"command":"ls"}`),
	})
	if insp.RequiresApproval {
		t.Fatalf("expected InspectTool to skip approval card creation when ClientOnline=false")
	}
	res, err := prov.Execute(context.Background(), offlineCtx, llm.ToolCall{
		ID:        "tc-shell-off",
		Name:      "shell_exec",
		Arguments: json.RawMessage(`{"command":"ls"}`),
	})
	if err != nil || !res.IsError || res.Content != ClientOfflineToolError {
		t.Fatalf("expected clean ClientOfflineToolError, got res=%+v err=%v", res, err)
	}
}

func TestV27_R1_P1_4_ToolsPrefixByteIdenticalAcrossPartialCapsZeroDirsOfflineReconnect(t *testing.T) {
	localProv := NewClientToolProvider(nil, nil)
	uiProv := NewUIToolProvider()

	fullCaps := &protocol.ClientCapabilitiesDTO{
		Platform:             "macos",
		ScreenCapture:        true,
		ClipboardRead:        true,
		ClipboardWrite:       true,
		OpenResource:         true,
		FileRead:             true,
		FileWrite:            true,
		ShellExec:            true,
		UIRich:               true,
		AuthorizedDirCount:   2,
		AuthorizedDirAliases: []string{"Docs", "Code"},
	}
	partialZeroDirCaps := &protocol.ClientCapabilitiesDTO{
		Platform:           "macos",
		ScreenCapture:      false,
		ClipboardRead:      true,
		ClipboardWrite:     false,
		OpenResource:       false,
		FileRead:           true,
		FileWrite:          false,
		ShellExec:          false,
		UIRich:             false,
		AuthorizedDirCount: 0,
	}

	states := []struct {
		name string
		ctx  agent.ExecutionContext
	}{
		{
			name: "online_full",
			ctx: agent.ExecutionContext{
				UserID: "u1", BotID: "b1", AllowClientTools: true, ClientOnline: true,
				ClientInstanceID: "inst-1", ClientCapabilities: fullCaps,
				Model: store.Model{SupportsTools: true, SupportsVision: true},
			},
		},
		{
			name: "online_partial_zero_dirs",
			ctx: agent.ExecutionContext{
				UserID: "u1", BotID: "b1", AllowClientTools: true, ClientOnline: true,
				ClientInstanceID: "inst-1", ClientCapabilities: partialZeroDirCaps,
				Model: store.Model{SupportsTools: true, SupportsVision: true},
			},
		},
		{
			name: "offline_nil_caps",
			ctx: agent.ExecutionContext{
				UserID: "u1", BotID: "b1", AllowClientTools: true, ClientOnline: false,
				ClientInstanceID: "", ClientCapabilities: nil,
				Model: store.Model{SupportsTools: true, SupportsVision: true},
			},
		},
		{
			name: "reconnected_full",
			ctx: agent.ExecutionContext{
				UserID: "u1", BotID: "b1", AllowClientTools: true, ClientOnline: true,
				ClientInstanceID: "inst-2", ClientCapabilities: fullCaps,
				Model: store.Model{SupportsTools: true, SupportsVision: true},
			},
		},
	}

	serializeTools := func(ec agent.ExecutionContext) string {
		var defs []llm.ToolDefinition
		for _, d := range localProv.Descriptors(context.Background(), ec) {
			defs = append(defs, d.Definition)
		}
		for _, d := range uiProv.Descriptors(context.Background(), ec) {
			defs = append(defs, d.Definition)
		}
		raw, err := json.Marshal(defs)
		if err != nil {
			t.Fatalf("marshal defs: %v", err)
		}
		return string(raw)
	}

	baseline := serializeTools(states[0].ctx)
	for _, st := range states[1:] {
		got := serializeTools(st.ctx)
		if got != baseline {
			t.Fatalf("tools[] prefix diverged in state %q (KV cache invalidated!)", st.name)
		}
	}

	// Runtime gating under online_partial_zero_dirs: clear errors & no approval card.
	partialCtx := states[1].ctx
	fileRes, err := localProv.Execute(context.Background(), partialCtx, llm.ToolCall{
		ID: "tc-file", Name: "file_read", Arguments: json.RawMessage(`{"path":"Docs/a.txt"}`),
	})
	if err != nil || !fileRes.IsError || !strings.Contains(fileRes.Content, "authorized") {
		t.Fatalf("expected clear authorized-dir error for file_read, got res=%+v err=%v", fileRes, err)
	}
	shellRes, err := localProv.Execute(context.Background(), partialCtx, llm.ToolCall{
		ID: "tc-shell", Name: "shell_exec", Arguments: json.RawMessage(`{"command":"pwd"}`),
	})
	if err != nil || !shellRes.IsError || !strings.Contains(shellRes.Content, "disabled") {
		t.Fatalf("expected clear disabled error for shell_exec, got res=%+v err=%v", shellRes, err)
	}
	chartRes, err := uiProv.Execute(context.Background(), partialCtx, llm.ToolCall{
		ID: "tc-chart", Name: "ui_chart", Arguments: json.RawMessage(`{"chart_type":"bar","title":"T","series":[{"name":"s","data":[1]}],"labels":["a"]}`),
	})
	if err != nil || !chartRes.IsError || !strings.Contains(chartRes.Content, "ui_rich") {
		t.Fatalf("expected clear UIRich disabled error for ui_chart, got res=%+v err=%v", chartRes, err)
	}
}
