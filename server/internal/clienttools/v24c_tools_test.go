package clienttools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
	"github.com/eloxt/fairy/shared/shellrisk"
)

func TestV24C_CapabilityGatingAndCompanions(t *testing.T) {
	prov := NewClientToolProvider(nil, nil)

	baseExec := func(caps *protocol.ClientCapabilitiesDTO) agent.ExecutionContext {
		return agent.ExecutionContext{
			UserID:             "u1",
			BotID:              "b1",
			AllowClientTools:   true,
			ClientOnline:       true,
			ClientInstanceID:   "inst-1",
			ClientCapabilities: caps,
		}
	}

	hasTool := func(descs []agent.ToolDescriptor, id string) bool {
		for _, d := range descs {
			if d.ID == id {
				return true
			}
		}
		return false
	}

	// 1. V2.7 P1-4: Descriptors stay KV-cache-stable even when Local Actions are disabled
	// (FileRead/FileWrite/ShellExec == false), while InspectTool/Execute enforce runtime
	// permission gating with clear errors and zero WS dispatch.
	disabledCtx := baseExec(&protocol.ClientCapabilitiesDTO{
		FileRead:           false,
		FileWrite:          false,
		AuthorizedDirCount: 0,
		ShellExec:          false,
	})
	descs := prov.Descriptors(context.Background(), disabledCtx)
	for _, id := range []string{"file_glob", "file_grep", "file_read", "file_write", "file_edit", "shell_exec", "shell_output", "shell_kill"} {
		if !hasTool(descs, id) {
			t.Fatalf("V2.7 P1-4: expected %q stably exposed in Descriptors for KV cache prefix stability", id)
		}
		if insp := prov.InspectTool(context.Background(), disabledCtx, llm.ToolCall{ID: "c-" + id, Name: id, Arguments: json.RawMessage(`{}`)}); insp.Found || insp.RequiresApproval {
			t.Fatalf("expected InspectTool(%q) to block disabled tool without approval card, got %+v", id, insp)
		}
		res, err := prov.Execute(context.Background(), disabledCtx, llm.ToolCall{ID: "e-" + id, Name: id, Arguments: json.RawMessage(`{}`)})
		if err != nil || !res.IsError || !strings.Contains(res.Content, "disabled") {
			t.Fatalf("expected Execute(%q) clear disabled error, got res=%+v err=%v", id, res, err)
		}
	}

	// 1b. Abolishing authorizedDirs whitelist: AuthorizedDirCount == 0 does NOT block file/shell
	// tools when FileRead/FileWrite/ShellExec are enabled.
	zeroDirEnabledCtx := baseExec(&protocol.ClientCapabilitiesDTO{
		FileRead:           true,
		FileWrite:          true,
		ShellExec:          true,
		AuthorizedDirCount: 0,
	})
	for _, id := range []string{"file_glob", "file_grep", "file_read", "file_write", "file_edit", "shell_exec", "shell_output", "shell_kill"} {
		if insp := prov.InspectTool(context.Background(), zeroDirEnabledCtx, llm.ToolCall{ID: "ok0-" + id, Name: id, Arguments: json.RawMessage(`{"path":"~/a.txt","pattern":"*","query":"x","command":"pwd","session_id":"sh_1","content":"hi","old_text":"a","new_text":"b"}`)}); !insp.Found {
			t.Fatalf("expected %q enabled even when AuthorizedDirCount == 0, got %+v", id, insp)
		}
	}

	// 2. Partial caps (FileRead=true, FileWrite=false, ShellExec=false) keep Descriptors identical while
	// enabling read tools and runtime-blocking write/shell tools.
	partialCtx := baseExec(&protocol.ClientCapabilitiesDTO{
		FileRead:             true,
		FileWrite:            false,
		AuthorizedDirCount:   2,
		AuthorizedDirAliases: []string{"文档", "代码"},
	})
	descs = prov.Descriptors(context.Background(), partialCtx)
	for _, id := range []string{"file_glob", "file_grep", "file_read", "file_write", "file_edit", "shell_exec"} {
		if !hasTool(descs, id) {
			t.Fatalf("expected %q stably exposed in Descriptors", id)
		}
	}
	for _, id := range []string{"file_glob", "file_grep", "file_read"} {
		if insp := prov.InspectTool(context.Background(), partialCtx, llm.ToolCall{ID: "ok-" + id, Name: id, Arguments: json.RawMessage(`{"path":"文档/a.txt","pattern":"*","query":"x"}`)}); !insp.Found {
			t.Fatalf("expected enabled %q found in InspectTool", id)
		}
	}
	for _, id := range []string{"file_write", "file_edit", "shell_exec"} {
		if insp := prov.InspectTool(context.Background(), partialCtx, llm.ToolCall{ID: "blk-" + id, Name: id, Arguments: json.RawMessage(`{}`)}); insp.Found || insp.RequiresApproval {
			t.Fatalf("expected disabled %q blocked in InspectTool, got %+v", id, insp)
		}
	}

	// 3. FileWrite + ShellExec enabled exposes all V2.4-C tools with companions.
	descs = prov.Descriptors(context.Background(), baseExec(&protocol.ClientCapabilitiesDTO{
		FileRead:             true,
		FileWrite:            true,
		ShellExec:            true,
		ConfirmHighRiskShell: true,
		AuthorizedDirCount:   1,
		AuthorizedDirAliases: []string{"项目"},
	}))
	for _, id := range []string{"file_glob", "file_grep", "file_read", "file_write", "file_edit", "shell_exec", "shell_output", "shell_kill"} {
		if !hasTool(descs, id) {
			t.Fatalf("expected %q exposed", id)
		}
	}

	// 4. V2.7: Offline keeps local tool descriptors stable when AllowClientTools=true (KV cache stability)
	// while returning a clean offline error on Execute; scheduled / allow_client_tools=false still hide everything.
	offCtx := baseExec(&protocol.ClientCapabilitiesDTO{FileRead: true, FileWrite: true, ShellExec: true, AuthorizedDirCount: 1})
	offCtx.ClientOnline = false
	offDescs := prov.Descriptors(context.Background(), offCtx)
	if len(offDescs) == 0 {
		t.Fatal("V2.7: expected stable local tool descriptors even when ClientOnline=false")
	}
	offExecRes, offExecErr := prov.Execute(context.Background(), offCtx, llm.ToolCall{ID: "c-off", Name: "file_read", Arguments: json.RawMessage(`{"path":"a.txt"}`)})
	if offExecErr != nil || !offExecRes.IsError || offExecRes.Content != ClientOfflineToolError {
		t.Fatalf("expected clean ClientOfflineToolError when offline, got res=%+v err=%v", offExecRes, offExecErr)
	}
	schedCtx := baseExec(&protocol.ClientCapabilitiesDTO{FileRead: true, FileWrite: true, ShellExec: true, AuthorizedDirCount: 1})
	schedCtx.IsScheduled = true
	if len(prov.Descriptors(context.Background(), schedCtx)) != 0 {
		t.Fatal("expected 0 descriptors when IsScheduled=true")
	}
	// V2.16: Local client tools are always enabled in interactive turns (legacy AllowClientTools=false is ignored),
	// and strictly hidden when IsScheduled=true or Unattended=true.
	botLegacyOffCtx := baseExec(&protocol.ClientCapabilitiesDTO{FileRead: true, FileWrite: true, ShellExec: true, AuthorizedDirCount: 1})
	botLegacyOffCtx.AllowClientTools = false
	if len(prov.Descriptors(context.Background(), botLegacyOffCtx)) == 0 {
		t.Fatal("V2.16: expected local client descriptors always available in interactive turns even if legacy AllowClientTools=false")
	}
	unattendedCtx := baseExec(&protocol.ClientCapabilitiesDTO{FileRead: true, FileWrite: true, ShellExec: true, AuthorizedDirCount: 1})
	unattendedCtx.Unattended = true
	if len(prov.Descriptors(context.Background(), unattendedCtx)) != 0 {
		t.Fatal("expected 0 descriptors when Unattended=true")
	}
}

func TestV24C_DryRunDiffPrecheck_SuccessFailureAndSensitiveBlock(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := newRecordingStateCache()
	authSvc, u, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)

	hub := NewHub(authSvc, bus, cache, HubOptions{NodeID: "node-v24c"})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"dev-file"},
		},
	})
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	caps := protocol.ClientCapabilitiesDTO{
		Platform:             "macos",
		PermissionMode:       protocol.ClientPermissionTiered,
		FileRead:             true,
		FileWrite:            true,
		AuthorizedDirCount:   1,
		AuthorizedDirAliases: []string{"工作区"},
	}
	sendHelloAndReadAck(t, ctx, conn, caps)

	var seenModes []string
	go func() {
		for {
			_, raw, rErr := conn.Read(ctx)
			if rErr != nil {
				return
			}
			var env protocol.WSClientEnvelope
			if json.Unmarshal(raw, &env) != nil || env.Type != protocol.WSMsgToolInvoke {
				continue
			}
			var inv protocol.WSToolInvokePayload
			_ = json.Unmarshal(env.Payload, &inv)
			seenModes = append(seenModes, inv.Mode)

			var res protocol.WSToolResultPayload
			if strings.Contains(string(inv.Arguments), "mismatch") {
				res = protocol.WSToolResultPayload{
					CallID:       inv.CallID,
					ToolName:     inv.ToolName,
					OK:           false,
					ErrorCode:    "old_text_not_found",
					ErrorMessage: "未能在目标文件中找到唯一匹配的 old_text，请先 file_read 确认上下文。",
				}
			} else {
				res = protocol.WSToolResultPayload{
					CallID:         inv.CallID,
					ToolName:       inv.ToolName,
					OK:             true,
					OperationKind:  "edit",
					TargetRelPath:  "工作区/notes.md",
					RevealPath:     "工作区/notes.md",
					LinesAdded:     3,
					LinesRemoved:   1,
					DiffTotalLines: 12,
					DiffPreview:    "@@ -1,2 +1,4 @@\n-old\n+new1\n+new2\n+new3",
					ExpectedHash:   "sha256:abc123",
				}
			}
			pRaw, _ := json.Marshal(res)
			out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: pRaw})
			_ = conn.Write(ctx, websocket.MessageText, out)
		}
	}()

	prov := NewClientToolProvider(hub, nil)
	execCtx := agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              "bot-1",
		RunID:              "run-1",
		AllowClientTools:   true,
		ClientOnline:       true,
		ClientInstanceID:   "dev-file",
		ClientCapabilities: &caps,
	}

	// 1. Sensitive path (.env) is blocked server-side before WS is even invoked.
	inspSens := prov.InspectTool(ctx, execCtx, llm.ToolCall{
		ID:        "c-sens",
		Name:      "file_write",
		Arguments: json.RawMessage(`{"path":"工作区/.env","content":"SECRET=1"}`),
	})
	if inspSens.RequiresApproval {
		t.Fatal("sensitive path MUST NOT require approval (must short-circuit via PrecheckError)")
	}
	if !strings.Contains(inspSens.PrecheckError, "sensitive file path is protected") {
		t.Fatalf("expected sensitive block message in PrecheckError, got %q", inspSens.PrecheckError)
	}

	// 2. Dry-run failure (old_text mismatch) returns PrecheckError and no approval card.
	inspFail := prov.InspectTool(ctx, execCtx, llm.ToolCall{
		ID:        "c-fail",
		Name:      "file_edit",
		Arguments: json.RawMessage(`{"path":"工作区/notes.md","old_text":"mismatch","new_text":"updated"}`),
	})
	if inspFail.RequiresApproval {
		t.Fatal("failed dry_run_diff MUST NOT generate confirmation card")
	}
	if !strings.Contains(inspFail.PrecheckError, "old_text_not_found") {
		t.Fatalf("expected old_text_not_found in PrecheckError, got %q", inspFail.PrecheckError)
	}

	// 3. Dry-run success populates full ui_meta and requires approval.
	inspOK := prov.InspectTool(ctx, execCtx, llm.ToolCall{
		ID:        "c-ok",
		Name:      "file_edit",
		Arguments: json.RawMessage(`{"path":"工作区/notes.md","old_text":"old","new_text":"new1\nnew2\nnew3"}`),
	})
	if inspOK.PrecheckError != "" {
		t.Fatalf("unexpected PrecheckError: %s", inspOK.PrecheckError)
	}
	if !inspOK.RequiresApproval || inspOK.RiskLevel != protocol.ToolApprovalRiskWrite {
		t.Fatalf("expected RequiresApproval=true write risk, got %+v", inspOK)
	}
	if inspOK.DiffPreview == "" || inspOK.RevealPath != "工作区/notes.md" {
		t.Fatalf("expected diff_preview and reveal_path populated, got %+v", inspOK)
	}
	if inspOK.UIMeta["operation_kind"] != "edit" || inspOK.UIMeta["target_rel_path"] != "工作区/notes.md" ||
		inspOK.UIMeta["lines_added"] != 3 || inspOK.UIMeta["lines_removed"] != 1 ||
		inspOK.UIMeta["diff_total_lines"] != 12 || inspOK.UIMeta["expected_hash"] != "sha256:abc123" {
		t.Fatalf("unexpected ui_meta: %+v", inspOK.UIMeta)
	}
	if len(seenModes) != 2 || seenModes[0] != protocol.WSToolInvokeModeDryRunDiff || seenModes[1] != protocol.WSToolInvokeModeDryRunDiff {
		t.Fatalf("expected 2 dry_run_diff WS calls (skipping .env), got %v", seenModes)
	}
}

func TestV24C_ShellExecInspect_HardRedLines(t *testing.T) {
	prov := NewClientToolProvider(nil, nil)

	longCmd := "rm -rf ./very-long-directory-name-0123456789-abcdefghijklmnopqrstuvwxyz-0123456789 && echo done"
	callHigh := llm.ToolCall{
		ID:        "sh-high",
		Name:      "shell_exec",
		Arguments: json.RawMessage(`{"command":"` + longCmd + `","cwd":"工作区"}`),
	}
	callRead := llm.ToolCall{
		ID:        "sh-read",
		Name:      "shell_exec",
		Arguments: json.RawMessage(`{"command":"git status -s","cwd":"工作区"}`),
	}
	callWrite := llm.ToolCall{
		ID:        "sh-write",
		Name:      "shell_exec",
		Arguments: json.RawMessage(`{"command":"go test ./...","cwd":"工作区"}`),
	}

	makeCtx := func(mode protocol.ClientPermissionMode, confirmHighRisk bool) agent.ExecutionContext {
		return agent.ExecutionContext{
			UserID:           "u1",
			BotID:            "b1",
			AllowClientTools: true,
			ClientOnline:     true,
			ClientInstanceID: "inst-shell",
			ClientCapabilities: &protocol.ClientCapabilitiesDTO{
				Platform:             "macos",
				PermissionMode:       mode,
				ShellExec:            true,
				AuthorizedDirCount:   1,
				AuthorizedDirAliases: []string{"工作区"},
				ConfirmHighRiskShell: confirmHighRisk,
			},
		}
	}

	// 1. Tiered mode: all 3 tiers require approval, all map to destructive risk, command is NEVER truncated.
	tieredCtx := makeCtx(protocol.ClientPermissionTiered, true)
	for _, tc := range []struct {
		call llm.ToolCall
		tier shellrisk.RiskTier
		cmd  string
	}{
		{callRead, shellrisk.TierRead, "git status -s"},
		{callWrite, shellrisk.TierWrite, "go test ./..."},
		{callHigh, shellrisk.TierHighRisk, longCmd},
	} {
		insp := prov.InspectTool(context.Background(), tieredCtx, tc.call)
		if !insp.RequiresApproval {
			t.Fatalf("tiered mode %q must require approval", tc.cmd)
		}
		if insp.RiskLevel != protocol.ToolApprovalRiskDestructive {
			t.Fatalf("shell_exec must always map to destructive risk, got %q", insp.RiskLevel)
		}
		if insp.UIMeta["shell_risk_tier"] != string(tc.tier) {
			t.Fatalf("expected shell_risk_tier=%q, got %v", tc.tier, insp.UIMeta["shell_risk_tier"])
		}
		if insp.UIMeta["command"] != tc.cmd {
			t.Fatalf("command must not be truncated: got %q, want %q", insp.UIMeta["command"], tc.cmd)
		}
		if insp.UIMeta["cwd"] != "工作区" {
			t.Fatalf("expected cwd preserved, got %v", insp.UIMeta["cwd"])
		}
	}

	// 2. Allow-all + confirm_high_risk_shell=true: read & write auto-run, high_risk STILL forces approval!
	allowAllProtected := makeCtx(protocol.ClientPermissionAllowAll, true)
	if prov.InspectTool(context.Background(), allowAllProtected, callRead).RequiresApproval {
		t.Fatal("allow_all read command should skip approval")
	}
	if prov.InspectTool(context.Background(), allowAllProtected, callWrite).RequiresApproval {
		t.Fatal("allow_all write command should skip approval")
	}
	if !prov.InspectTool(context.Background(), allowAllProtected, callHigh).RequiresApproval {
		t.Fatal("allow_all + confirm_high_risk_shell=true MUST STILL force approval for high_risk command")
	}

	// 3. Allow-all + confirm_high_risk_shell=false: high_risk skips approval.
	allowAllUnprotected := makeCtx(protocol.ClientPermissionAllowAll, false)
	if prov.InspectTool(context.Background(), allowAllUnprotected, callHigh).RequiresApproval {
		t.Fatal("allow_all + confirm_high_risk_shell=false should skip approval for high_risk command")
	}
}

func TestV24C_FileReadMultimodalImageVisionGuard(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := newRecordingStateCache()
	authSvc, u, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)

	hub := NewHub(authSvc, bus, cache, HubOptions{NodeID: "node-img"})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"dev-img"},
		},
	})
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	caps := protocol.ClientCapabilitiesDTO{
		Platform:           "macos",
		FileRead:           true,
		AuthorizedDirCount: 1,
	}
	sendHelloAndReadAck(t, ctx, conn, caps)

	fakePNG := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	go func() {
		for {
			_, raw, rErr := conn.Read(ctx)
			if rErr != nil {
				return
			}
			var env protocol.WSClientEnvelope
			if json.Unmarshal(raw, &env) != nil || env.Type != protocol.WSMsgToolInvoke {
				continue
			}
			var inv protocol.WSToolInvokePayload
			_ = json.Unmarshal(env.Payload, &inv)
			pRaw, _ := json.Marshal(protocol.WSToolResultPayload{
				CallID:        inv.CallID,
				ToolName:      "file_read",
				OK:            true,
				TargetRelPath: "工作区/diagram.png",
				MediaType:     "image/png",
				ImageBase64:   base64.StdEncoding.EncodeToString(fakePNG),
			})
			out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: pRaw})
			_ = conn.Write(ctx, websocket.MessageText, out)
		}
	}()

	prov := NewClientToolProvider(hub, nil)

	// Vision-enabled model receives decoded image ContentPart.
	resVision, err := prov.Execute(ctx, agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              "b1",
		AllowClientTools:   true,
		ClientOnline:       true,
		ClientInstanceID:   "dev-img",
		ClientCapabilities: &caps,
		Model:              store.Model{SupportsVision: true},
	}, llm.ToolCall{
		ID:        "fr-img-1",
		Name:      "file_read",
		Arguments: json.RawMessage(`{"path":"工作区/diagram.png"}`),
	})
	if err != nil || resVision.IsError || len(resVision.Images) != 1 || string(resVision.Images[0].Data) != string(fakePNG) {
		t.Fatalf("expected multimodal image part from file_read, got res=%+v err=%v", resVision, err)
	}

	// Non-vision model degrades gracefully without attaching binary image parts.
	resNoVision, err := prov.Execute(ctx, agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              "b1",
		AllowClientTools:   true,
		ClientOnline:       true,
		ClientInstanceID:   "dev-img",
		ClientCapabilities: &caps,
		Model:              store.Model{SupportsVision: false},
	}, llm.ToolCall{
		ID:        "fr-img-2",
		Name:      "file_read",
		Arguments: json.RawMessage(`{"path":"工作区/diagram.png"}`),
	})
	if err != nil || len(resNoVision.Images) != 0 || !strings.Contains(resNoVision.Content, "does not support vision") {
		t.Fatalf("expected graceful non-vision degradation, got res=%+v err=%v", resNoVision, err)
	}
}

func TestV24C_ShellSessionOwnershipAndDirectExecRedLine(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := newRecordingStateCache()
	authSvc, u, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)

	hub := NewHub(authSvc, bus, cache, HubOptions{NodeID: "node-own"})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"dev-own"},
		},
	})
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	caps := protocol.ClientCapabilitiesDTO{
		Platform:             "macos",
		PermissionMode:       protocol.ClientPermissionAllowAll,
		ShellExec:            true,
		AuthorizedDirCount:   1,
		AuthorizedDirAliases: []string{"工作区"},
		ConfirmHighRiskShell: true,
	}
	sendHelloAndReadAck(t, ctx, conn, caps)

	go func() {
		for {
			_, raw, rErr := conn.Read(ctx)
			if rErr != nil {
				return
			}
			var env protocol.WSClientEnvelope
			if json.Unmarshal(raw, &env) != nil || env.Type != protocol.WSMsgToolInvoke {
				continue
			}
			var inv protocol.WSToolInvokePayload
			_ = json.Unmarshal(env.Payload, &inv)
			var res protocol.WSToolResultPayload
			switch inv.ToolName {
			case "shell_exec":
				res = protocol.WSToolResultPayload{
					CallID:    inv.CallID,
					ToolName:  "shell_exec",
					OK:        true,
					SessionID: "sh_owner_01",
					Content:   `{"ok":true,"session_id":"sh_owner_01"}`,
				}
			default:
				res = protocol.WSToolResultPayload{
					CallID:   inv.CallID,
					ToolName: inv.ToolName,
					OK:       true,
					Content:  `{"ok":true}`,
				}
			}
			pRaw, _ := json.Marshal(res)
			out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: pRaw})
			_ = conn.Write(ctx, websocket.MessageText, out)
		}
	}()

	prov := NewClientToolProvider(hub, nil)

	// 1. Direct Execute of high-risk shell_exec MUST be rejected server-side even in allow_all when ConfirmHighRiskShell=true.
	highRes, err := prov.Execute(ctx, agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              "bot-1",
		AllowClientTools:   true,
		ClientOnline:       true,
		ClientInstanceID:   "dev-own",
		ClientCapabilities: &caps,
	}, llm.ToolCall{
		ID:        "sh-high-direct",
		Name:      "shell_exec",
		Arguments: json.RawMessage(`{"command":"python3 -c 'print(1)'"}`),
	})
	if err != nil || !highRes.IsError || !strings.Contains(highRes.Content, "Confirm") {
		t.Fatalf("expected direct high-risk shell_exec blocked server-side, got res=%+v err=%v", highRes, err)
	}

	// 2. Direct Execute of shell_exec in tiered mode MUST be rejected server-side (using live Hub presence,
	// even when execCtx.ClientCapabilities still holds a stale allow_all snapshot).
	tieredCaps := caps
	tieredCaps.PermissionMode = protocol.ClientPermissionTiered
	updRaw, _ := json.Marshal(tieredCaps)
	updEnv, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgCapabilitiesUpdate, Payload: updRaw})
	if err := conn.Write(ctx, websocket.MessageText, updEnv); err != nil {
		t.Fatalf("write tiered capabilities_update: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if rec, _ := hub.GetPresence(ctx, u.ID, "dev-own"); rec != nil && rec.Capabilities.PermissionMode == protocol.ClientPermissionTiered {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tieredRes, err := prov.Execute(ctx, agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              "bot-1",
		AllowClientTools:   true,
		ClientOnline:       true,
		ClientInstanceID:   "dev-own",
		ClientCapabilities: &caps, // stale allow_all snapshot!
	}, llm.ToolCall{
		ID:        "sh-tiered-direct",
		Name:      "shell_exec",
		Arguments: json.RawMessage(`{"command":"pwd"}`),
	})
	if err != nil || !tieredRes.IsError || !strings.Contains(tieredRes.Content, "Tiered permission mode") {
		t.Fatalf("expected direct tiered shell_exec blocked server-side, got res=%+v err=%v", tieredRes, err)
	}

	// Restore allow_all live presence for step 3.
	restoreRaw, _ := json.Marshal(caps)
	restoreEnv, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgCapabilitiesUpdate, Payload: restoreRaw})
	if err := conn.Write(ctx, websocket.MessageText, restoreEnv); err != nil {
		t.Fatalf("write restore capabilities_update: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if rec, _ := hub.GetPresence(ctx, u.ID, "dev-own"); rec != nil && rec.Capabilities.PermissionMode == protocol.ClientPermissionAllowAll {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 3. Start background session under bot-1, then verify bot-2 cannot call shell_output or shell_kill on it.
	bgRes, err := prov.Execute(ctx, agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              "bot-1",
		AllowClientTools:   true,
		ClientOnline:       true,
		ClientInstanceID:   "dev-own",
		ClientCapabilities: &caps,
	}, llm.ToolCall{
		ID:        "sh-bg-1",
		Name:      "shell_exec",
		Arguments: json.RawMessage(`{"command":"pwd","background":true}`),
	})
	if err != nil || bgRes.IsError {
		t.Fatalf("expected benign bg shell_exec to succeed, got res=%+v err=%v", bgRes, err)
	}

	crossOut, err := prov.Execute(ctx, agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              "bot-2",
		AllowClientTools:   true,
		ClientOnline:       true,
		ClientInstanceID:   "dev-own",
		ClientCapabilities: &caps,
	}, llm.ToolCall{
		ID:        "sh-out-b2",
		Name:      "shell_output",
		Arguments: json.RawMessage(`{"session_id":"sh_owner_01"}`),
	})
	if err != nil || !crossOut.IsError || !strings.Contains(crossOut.Content, "permission denied") {
		t.Fatalf("expected cross-bot shell_output rejected server-side, got res=%+v err=%v", crossOut, err)
	}

	crossKill, err := prov.Execute(ctx, agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              "bot-2",
		AllowClientTools:   true,
		ClientOnline:       true,
		ClientInstanceID:   "dev-own",
		ClientCapabilities: &caps,
	}, llm.ToolCall{
		ID:        "sh-kill-b2",
		Name:      "shell_kill",
		Arguments: json.RawMessage(`{"session_id":"sh_owner_01"}`),
	})
	if err != nil || !crossKill.IsError || !strings.Contains(crossKill.Content, "permission denied") {
		t.Fatalf("expected cross-bot shell_kill rejected server-side, got res=%+v err=%v", crossKill, err)
	}

	// Owner bot-1 succeeds.
	ownKill, err := prov.Execute(ctx, agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              "bot-1",
		AllowClientTools:   true,
		ClientOnline:       true,
		ClientInstanceID:   "dev-own",
		ClientCapabilities: &caps,
	}, llm.ToolCall{
		ID:        "sh-kill-b1",
		Name:      "shell_kill",
		Arguments: json.RawMessage(`{"session_id":"sh_owner_01"}`),
	})
	if err != nil || ownKill.IsError {
		t.Fatalf("expected owner bot-1 shell_kill to succeed, got res=%+v err=%v", ownKill, err)
	}
}

func TestV24C_Round2Alignment_LivePresenceGatingAll8Tools_AndPM6ApprovalID(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := newRecordingStateCache()
	authSvc, u, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)

	hub := NewHub(authSvc, bus, cache, HubOptions{NodeID: "node-r2-align"})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"dev-r2"},
		},
	})
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	allEnabled := protocol.ClientCapabilitiesDTO{
		Platform:             "macos",
		PermissionMode:       protocol.ClientPermissionTiered,
		ConfirmHighRiskShell: true,
		FileRead:             true,
		FileWrite:            true,
		ShellExec:            true,
		AuthorizedDirCount:   1,
		AuthorizedDirAliases: []string{"Workspace"},
	}
	sendHelloAndReadAck(t, ctx, conn, allEnabled)

	var wsInvokeCount atomic.Int32
	var mu sync.Mutex
	var recordedInvokes []protocol.WSToolInvokePayload

	go func() {
		for {
			_, raw, rErr := conn.Read(ctx)
			if rErr != nil {
				return
			}
			var env protocol.WSClientEnvelope
			if json.Unmarshal(raw, &env) != nil || env.Type != protocol.WSMsgToolInvoke {
				continue
			}
			var inv protocol.WSToolInvokePayload
			_ = json.Unmarshal(env.Payload, &inv)
			wsInvokeCount.Add(1)
			mu.Lock()
			recordedInvokes = append(recordedInvokes, inv)
			mu.Unlock()

			res := protocol.WSToolResultPayload{
				CallID:        inv.CallID,
				ApprovalID:    inv.ApprovalID,
				ToolName:      inv.ToolName,
				OK:            true,
				OperationKind: "edit",
				TargetRelPath: "Workspace/a.txt",
				DiffPreview:   "--- a\n+++ b\n-old\n+new\n",
				LinesAdded:    1,
				LinesRemoved:  1,
				Summary:       "ok",
				Content:       `{"ok":true}`,
			}
			pRaw, _ := json.Marshal(res)
			out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: pRaw})
			_ = conn.Write(ctx, websocket.MessageText, out)
		}
	}()

	pushCaps := func(caps protocol.ClientCapabilitiesDTO, check func(protocol.ClientCapabilitiesDTO) bool) {
		t.Helper()
		raw, _ := json.Marshal(caps)
		env, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgCapabilitiesUpdate, Payload: raw})
		if err := conn.Write(ctx, websocket.MessageText, env); err != nil {
			t.Fatalf("write capabilities_update: %v", err)
		}
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			if rec, _ := hub.GetPresence(ctx, u.ID, "dev-r2"); rec != nil && check(rec.Capabilities) {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for live capabilities_update")
	}

	prov := NewClientToolProvider(hub, nil)
	staleAllOnCtx := agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              "bot-r2",
		AllowClientTools:   true,
		ClientOnline:       true,
		ClientInstanceID:   "dev-r2",
		ClientCapabilities: &allEnabled, // deliberately stays stale all-true while live presence toggles off!
	}

	toolCalls := map[string]llm.ToolCall{
		"file_glob":    {ID: "c1", Name: "file_glob", Arguments: json.RawMessage(`{"pattern":"*.go"}`)},
		"file_grep":    {ID: "c2", Name: "file_grep", Arguments: json.RawMessage(`{"query":"hello"}`)},
		"file_read":    {ID: "c3", Name: "file_read", Arguments: json.RawMessage(`{"path":"Workspace/a.txt"}`)},
		"file_write":   {ID: "c4", Name: "file_write", Arguments: json.RawMessage(`{"path":"Workspace/a.txt","content":"hi"}`)},
		"file_edit":    {ID: "c5", Name: "file_edit", Arguments: json.RawMessage(`{"path":"Workspace/a.txt","old_text":"a","new_text":"b"}`)},
		"shell_exec":   {ID: "c6", Name: "shell_exec", Arguments: json.RawMessage(`{"command":"pwd"}`)},
		"shell_output": {ID: "c7", Name: "shell_output", Arguments: json.RawMessage(`{"session_id":"sh_1"}`)},
		"shell_kill":   {ID: "c8", Name: "shell_kill", Arguments: json.RawMessage(`{"session_id":"sh_1"}`)},
	}

	// 1. All 8 tools are discoverable via InspectTool when enabled.
	for name, tc := range toolCalls {
		insp := prov.InspectTool(ctx, staleAllOnCtx, tc)
		if !insp.Found {
			t.Fatalf("expected InspectTool(%s) Found=true when live capabilities enabled", name)
		}
	}
	wsInvokeCount.Store(0)

	// 2. P1-2: Disabling FileRead & FileWrite disables all 5 file tools,
	// returning Found=false in InspectTool and explicit disabled error with ZERO WS dispatches in Execute & ExecuteApprovedClientTool.
	noFile := allEnabled
	noFile.FileRead = false
	noFile.FileWrite = false
	pushCaps(noFile, func(c protocol.ClientCapabilitiesDTO) bool { return !c.FileRead && !c.FileWrite })

	for _, name := range []string{"file_glob", "file_grep", "file_read", "file_write", "file_edit"} {
		if insp := prov.InspectTool(ctx, staleAllOnCtx, toolCalls[name]); insp.Found {
			t.Fatalf("P1-2 violation: expected InspectTool(%s) Found=false when FileRead/FileWrite=false", name)
		}
		res, err := prov.Execute(ctx, staleAllOnCtx, toolCalls[name])
		if err != nil || !res.IsError || !strings.Contains(res.Content, "disabled") {
			t.Fatalf("P1-2 violation: expected Execute(%s) disabled error, got res=%+v err=%v", name, res, err)
		}
	}
	for _, name := range []string{"file_write", "file_edit"} {
		appr := store.ToolApproval{
			ID:               "appr-disabled-" + name,
			OperationID:      "op-" + name,
			UserID:           u.ID,
			BotID:            "bot-r2",
			ToolName:         name,
			ClientInstanceID: "dev-r2",
		}
		res, err := prov.ExecuteApprovedClientTool(ctx, appr, toolCalls[name].Arguments, nil)
		if err != nil || !res.IsError || !strings.Contains(res.Content, "disabled") {
			t.Fatalf("P1-2 violation: expected ExecuteApprovedClientTool(%s) disabled error, got res=%+v err=%v", name, res, err)
		}
	}
	if got := wsInvokeCount.Load(); got != 0 {
		t.Fatalf("P1-2 violation: expected 0 WS dispatches for disabled file tools, got %d", got)
	}

	// 3. P1-2: Turning off ShellExec disables shell_exec, shell_output, shell_kill with ZERO WS dispatches.
	noShell := allEnabled
	noShell.ShellExec = false
	pushCaps(noShell, func(c protocol.ClientCapabilitiesDTO) bool { return !c.ShellExec && c.AuthorizedDirCount == 1 })

	for _, name := range []string{"shell_exec", "shell_output", "shell_kill"} {
		if insp := prov.InspectTool(ctx, staleAllOnCtx, toolCalls[name]); insp.Found {
			t.Fatalf("P1-2 violation: expected InspectTool(%s) Found=false when ShellExec=false", name)
		}
		res, err := prov.Execute(ctx, staleAllOnCtx, toolCalls[name])
		if err != nil || !res.IsError || !strings.Contains(res.Content, "disabled") {
			t.Fatalf("P1-2 violation: expected Execute(%s) disabled error, got res=%+v err=%v", name, res, err)
		}
	}
	shAppr := store.ToolApproval{
		ID:               "appr-disabled-shell",
		OperationID:      "op-shell",
		UserID:           u.ID,
		BotID:            "bot-r2",
		ToolName:         "shell_exec",
		ClientInstanceID: "dev-r2",
	}
	shApprRes, shApprErr := prov.ExecuteApprovedClientTool(ctx, shAppr, toolCalls["shell_exec"].Arguments, nil)
	if shApprErr != nil || !shApprRes.IsError || !strings.Contains(shApprRes.Content, "disabled") {
		t.Fatalf("P1-2 violation: expected ExecuteApprovedClientTool(shell_exec) disabled error, got res=%+v err=%v", shApprRes, shApprErr)
	}
	if got := wsInvokeCount.Load(); got != 0 {
		t.Fatalf("P1-2 violation: expected 0 WS dispatches for disabled shell tools, got %d", got)
	}

	// 3b. Unified Local Actions without authorizedDirs whitelist: AuthorizedDirCount=0 with
	// FileRead/FileWrite/ShellExec=true keeps all 8 tools enabled and discoverable.
	noDirsAllOn := allEnabled
	noDirsAllOn.AuthorizedDirCount = 0
	noDirsAllOn.AuthorizedDirAliases = nil
	noDirsAllOn.FileRead = true
	noDirsAllOn.FileWrite = true
	noDirsAllOn.ShellExec = true
	pushCaps(noDirsAllOn, func(c protocol.ClientCapabilitiesDTO) bool { return c.ShellExec && c.FileRead && c.AuthorizedDirCount == 0 })

	foundShellDesc := 0
	for _, d := range prov.Descriptors(ctx, staleAllOnCtx) {
		if d.ID == "shell_exec" || d.ID == "shell_output" || d.ID == "shell_kill" {
			foundShellDesc++
		}
	}
	if foundShellDesc != 3 {
		t.Fatalf("V2.7 P1-4: expected all 3 shell descriptors stably present when AuthorizedDirCount=0, got %d", foundShellDesc)
	}
	for _, name := range []string{"file_glob", "file_grep", "file_read", "file_write", "file_edit", "shell_exec", "shell_output", "shell_kill"} {
		if insp := prov.InspectTool(ctx, staleAllOnCtx, toolCalls[name]); !insp.Found {
			t.Fatalf("expected InspectTool(%s) Found=true when capabilities enabled with AuthorizedDirCount=0", name)
		}
	}

	// 4. P1-1: Re-enable all tools in tiered mode -> PM-6 remember-for-turn forwards ApprovalID for file_write/file_edit,
	// while shell_exec and scheduled tasks unconditionally refuse PM-6 bypass.
	pushCaps(allEnabled, func(c protocol.ClientCapabilitiesDTO) bool { return c.ShellExec && c.FileWrite && c.AuthorizedDirCount == 1 })
	mu.Lock()
	recordedInvokes = nil
	mu.Unlock()
	wsInvokeCount.Store(0)

	for _, name := range []string{"file_write", "file_edit"} {
		remCtx := staleAllOnCtx
		remCtx.AllowedTurnToolID = name
		remCtx.RememberedApprovalIDs = map[string]string{name: "appr-pm6-" + name}
		res, err := prov.Execute(ctx, remCtx, toolCalls[name])
		if err != nil || res.IsError {
			t.Fatalf("expected PM-6 remembered %s to succeed, got res=%+v err=%v", name, res, err)
		}
	}
	mu.Lock()
	if len(recordedInvokes) != 2 ||
		recordedInvokes[0].ToolName != "file_write" || recordedInvokes[0].ApprovalID != "appr-pm6-file_write" ||
		recordedInvokes[1].ToolName != "file_edit" || recordedInvokes[1].ApprovalID != "appr-pm6-file_edit" {
		t.Fatalf("P1-1 violation: expected RememberedApprovalIDs forwarded in WS invoke for file_write/file_edit, got %+v", recordedInvokes)
	}
	mu.Unlock()

	// Spoofed PM-6 on shell_exec MUST still be rejected with 0 additional WS dispatches!
	beforeShell := wsInvokeCount.Load()
	spoofShellCtx := staleAllOnCtx
	spoofShellCtx.AllowedTurnToolID = "shell_exec"
	spoofShellCtx.RememberedApprovalIDs = map[string]string{"shell_exec": "appr-spoof-shell"}
	shRes, shErr := prov.Execute(ctx, spoofShellCtx, toolCalls["shell_exec"])
	if shErr != nil || !shRes.IsError {
		t.Fatalf("P1-1 violation: spoofed PM-6 on shell_exec MUST be rejected, got res=%+v err=%v", shRes, shErr)
	}
	if wsInvokeCount.Load() != beforeShell {
		t.Fatalf("P1-1 violation: spoofed PM-6 shell_exec MUST NOT dispatch over WS")
	}

	// Scheduled task with spoofed PM-6 MUST be rejected with 0 additional WS dispatches!
	schedCtx := staleAllOnCtx
	schedCtx.IsScheduled = true
	schedCtx.AllowedTurnToolID = "file_write"
	schedCtx.RememberedApprovalIDs = map[string]string{"file_write": "appr-spoof-sched"}
	if insp := prov.InspectTool(ctx, schedCtx, toolCalls["file_write"]); insp.Found {
		t.Fatalf("scheduled task must never discover client file_write")
	}
	schedRes, _ := prov.Execute(ctx, schedCtx, toolCalls["file_write"])
	if !schedRes.IsError || wsInvokeCount.Load() != beforeShell {
		t.Fatalf("scheduled task must never execute client file_write: res=%+v", schedRes)
	}
}
