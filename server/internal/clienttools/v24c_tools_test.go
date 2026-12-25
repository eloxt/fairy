package clienttools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/filesecurity"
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

	// 1. AuthorizedDirCount == 0 hides file_read/file_glob/file_grep/file_write/file_edit even when flags are true.
	descs := prov.Descriptors(context.Background(), baseExec(&protocol.ClientCapabilitiesDTO{
		FileRead:           true,
		FileWrite:          true,
		AuthorizedDirCount: 0,
		ShellExec:          false,
	}))
	for _, id := range []string{"file_glob", "file_grep", "file_read", "file_write", "file_edit", "shell_exec", "shell_output", "shell_kill"} {
		if hasTool(descs, id) {
			t.Fatalf("expected %q hidden when AuthorizedDirCount=0 and ShellExec=false", id)
		}
	}

	// 2. FileRead + AuthorizedDirCount > 0 exposes only L1 read file tools.
	descs = prov.Descriptors(context.Background(), baseExec(&protocol.ClientCapabilitiesDTO{
		FileRead:             true,
		FileWrite:            false,
		AuthorizedDirCount:   2,
		AuthorizedDirAliases: []string{"文档", "代码"},
	}))
	for _, id := range []string{"file_glob", "file_grep", "file_read"} {
		if !hasTool(descs, id) {
			t.Fatalf("expected %q exposed when FileRead=true and AuthorizedDirCount=2", id)
		}
	}
	for _, id := range []string{"file_write", "file_edit", "shell_exec"} {
		if hasTool(descs, id) {
			t.Fatalf("expected %q hidden", id)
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

	// 4. Offline / scheduled / allow_client_tools=false hides everything.
	offCtx := baseExec(&protocol.ClientCapabilitiesDTO{FileRead: true, FileWrite: true, ShellExec: true, AuthorizedDirCount: 1})
	offCtx.ClientOnline = false
	if len(prov.Descriptors(context.Background(), offCtx)) != 0 {
		t.Fatal("expected 0 descriptors when ClientOnline=false")
	}
	schedCtx := baseExec(&protocol.ClientCapabilitiesDTO{FileRead: true, FileWrite: true, ShellExec: true, AuthorizedDirCount: 1})
	schedCtx.IsScheduled = true
	if len(prov.Descriptors(context.Background(), schedCtx)) != 0 {
		t.Fatal("expected 0 descriptors when IsScheduled=true")
	}
	botOffCtx := baseExec(&protocol.ClientCapabilitiesDTO{FileRead: true, FileWrite: true, ShellExec: true, AuthorizedDirCount: 1})
	botOffCtx.AllowClientTools = false
	if len(prov.Descriptors(context.Background(), botOffCtx)) != 0 {
		t.Fatal("expected 0 descriptors when AllowClientTools=false")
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
	if !strings.Contains(inspSens.PrecheckError, filesecurity.SensitiveBlockUserMessage) {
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
	if err != nil || len(resNoVision.Images) != 0 || !strings.Contains(resNoVision.Content, "不支持视觉") {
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
	if err != nil || !highRes.IsError || !strings.Contains(highRes.Content, "确认执行") {
		t.Fatalf("expected direct high-risk shell_exec blocked server-side, got res=%+v err=%v", highRes, err)
	}

	// 2. Direct Execute of shell_exec in tiered mode MUST be rejected server-side.
	tieredCaps := caps
	tieredCaps.PermissionMode = protocol.ClientPermissionTiered
	tieredRes, err := prov.Execute(ctx, agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              "bot-1",
		AllowClientTools:   true,
		ClientOnline:       true,
		ClientInstanceID:   "dev-own",
		ClientCapabilities: &tieredCaps,
	}, llm.ToolCall{
		ID:        "sh-tiered-direct",
		Name:      "shell_exec",
		Arguments: json.RawMessage(`{"command":"pwd"}`),
	})
	if err != nil || !tieredRes.IsError || !strings.Contains(tieredRes.Content, "分层权限") {
		t.Fatalf("expected direct tiered shell_exec blocked server-side, got res=%+v err=%v", tieredRes, err)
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
	if err != nil || !crossOut.IsError || !strings.Contains(crossOut.Content, "无权访问") {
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
	if err != nil || !crossKill.IsError || !strings.Contains(crossKill.Content, "无权访问") {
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
