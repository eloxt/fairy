package app_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/eloxt/fairy/server/internal/chat"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/shared/protocol"
)

func isSelfHealedRetry(req llm.StreamRequest) bool {
	if len(req.Messages) == 0 {
		return false
	}
	last := req.Messages[len(req.Messages)-1]
	return last.Role == llm.RoleTool && last.ToolResult != nil && strings.Contains(last.ToolResult.Content, `"self_healed":true`)
}

func v24cFullCaps(mode protocol.ClientPermissionMode, confirmHighRisk bool) protocol.ClientCapabilitiesDTO {
	caps := fullClientCaps(mode)
	caps.FileRead = true
	caps.FileWrite = true
	caps.ShellExec = true
	caps.ConfirmHighRiskShell = confirmHighRisk
	caps.AuthorizedDirCount = 2
	caps.AuthorizedDirAliases = []string{"文档", "工作区"}
	return caps
}

func TestV24C_E2E_FileTools_DryRunDiffPrecheck_AndPM6SameToolRememberForTurn(t *testing.T) {
	fp := llm.NewFakeProvider()
	var (
		step         atomic.Int32
		sawPrecheckE atomic.Bool
		sawImagePart atomic.Bool
		lastStepMu   sync.Mutex
		lastStep     llm.FakeStreamStep
	)
	fakeJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0xAA, 0xBB}

	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if len(req.Tools) == 0 || req.DisableThinking {
			return llm.FakeStreamStep{Chunks: []string{""}, StopReason: "end_turn"}
		}
		if isSelfHealedRetry(req) {
			lastStepMu.Lock()
			replay := lastStep
			lastStepMu.Unlock()
			return replay
		}
		for _, m := range req.Messages {
			if m.Role == llm.RoleTool && m.ToolResult != nil {
				if m.ToolResult.Name == "file_edit" && m.ToolResult.IsError && strings.Contains(m.ToolResult.Content, "old_text_not_found") {
					sawPrecheckE.Store(true)
				}
				if m.ToolResult.Name == "file_read" && len(m.ToolResult.Images) > 0 && string(m.ToolResult.Images[0].Data) == string(fakeJPEG) {
					sawImagePart.Store(true)
				}
			}
		}

		cur := step.Add(1)
		u := llm.TokenUsage{InputTokens: 60, OutputTokens: 30}
		emit := func(st llm.FakeStreamStep) llm.FakeStreamStep {
			lastStepMu.Lock()
			lastStep = st
			lastStepMu.Unlock()
			return st
		}
		switch cur {
		case 1:
			// Discover file_edit (strong companion file_read is auto-loaded!).
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "ts_files",
					Name:      "tool_search",
					Arguments: json.RawMessage(`{"query":"编辑本地文件 file_edit"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 2:
			// Read an image file via file_read AND trigger a failing file_edit dry_run_diff precheck.
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:        "fr_img_1",
						Name:      "file_read",
						Arguments: json.RawMessage(`{"path":"工作区/arch.jpg"}`),
					},
					{
						ID:        "fe_bad_1",
						Name:      "file_edit",
						Arguments: json.RawMessage(`{"path":"工作区/readme.md","old_text":"NOT_FOUND","new_text":"FIXED"}`),
					},
				},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 3:
			// After receiving dry_run_diff error directly (without confirmation card), model retries with valid old_text.
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "fe_ok_1",
					Name:      "file_edit",
					Arguments: json.RawMessage(`{"path":"工作区/readme.md","old_text":"v1","new_text":"v2"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 4:
			// Resumed after user approved with remember_for_turn_scope="same_tool":
			// second file_edit in SAME run must auto-execute without a second confirmation card AND leave a receipt!
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "fe_ok_2",
					Name:      "file_edit",
					Arguments: json.RawMessage(`{"path":"工作区/changelog.md","old_text":"draft","new_text":"release"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 5:
			return emit(llm.FakeStreamStep{
				Chunks:     []string{"已完成两处文件编辑。"},
				Usage:      u,
				StopReason: "end_turn",
			})
		case 6:
			// Next user turn: PM-6 MUST NOT persist across turns; file_edit must prompt a fresh confirmation card.
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "fe_turn2_1",
					Name:      "file_edit",
					Arguments: json.RawMessage(`{"path":"工作区/readme.md","old_text":"v2","new_text":"v3"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		default:
			return emit(llm.FakeStreamStep{
				Chunks:     []string{"完成。"},
				Usage:      u,
				StopReason: "end_turn",
			})
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, nil, nil)
	// Enable vision model so file_read image test passes vision guard.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4-v24c",
		DisplayName:     "Claude Vision V24C",
		SupportsVision:  true,
		SupportsTools:   true,
		SupportsCaching: protocol.BoolPtr(true),
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsEnabled:       true,
		IsDefault:       true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create vision model status=%d body=%s", resp.StatusCode, string(raw))
	}

	conn := dialV24BClientWS(t, env.server.URL, token, "dev-v24c-files", v24cFullCaps(protocol.ClientPermissionTiered, true))

	var (
		invMu       sync.Mutex
		invocations []protocol.WSToolInvokePayload
	)
	go func() {
		readCtx := context.Background()
		for {
			_, frame, err := conn.Read(readCtx)
			if err != nil {
				return
			}
			var envFrame protocol.WSClientEnvelope
			if json.Unmarshal(frame, &envFrame) != nil || envFrame.Type != protocol.WSMsgToolInvoke {
				continue
			}
			var inv protocol.WSToolInvokePayload
			_ = json.Unmarshal(envFrame.Payload, &inv)
			invMu.Lock()
			invocations = append(invocations, inv)
			invMu.Unlock()

			var res protocol.WSToolResultPayload
			switch inv.ToolName {
			case "file_read":
				res = protocol.WSToolResultPayload{
					CallID:        inv.CallID,
					ToolName:      "file_read",
					OK:            true,
					TargetRelPath: "工作区/arch.jpg",
					MediaType:     "image/jpeg",
					ImageBase64:   base64.StdEncoding.EncodeToString(fakeJPEG),
				}
			case "file_edit":
				if inv.Mode == protocol.WSToolInvokeModeDryRunDiff {
					if strings.Contains(string(inv.Arguments), "NOT_FOUND") {
						res = protocol.WSToolResultPayload{
							CallID:       inv.CallID,
							ToolName:     "file_edit",
							OK:           false,
							ErrorCode:    "old_text_not_found",
							ErrorMessage: "old_text 未匹配，请重新读取文件",
						}
					} else {
						res = protocol.WSToolResultPayload{
							CallID:         inv.CallID,
							ToolName:       "file_edit",
							OK:             true,
							OperationKind:  "edit",
							TargetRelPath:  "工作区/readme.md",
							RevealPath:     "工作区/readme.md",
							LinesAdded:     2,
							LinesRemoved:   1,
							DiffTotalLines: 6,
							DiffPreview:    "@@ -1 +1,2 @@\n-v1\n+v2\n+note",
							ExpectedHash:   "sha256:filehash1",
						}
					}
				} else {
					rel := "工作区/readme.md"
					if strings.Contains(string(inv.Arguments), "changelog.md") {
						rel = "工作区/changelog.md"
					}
					res = protocol.WSToolResultPayload{
						CallID:        inv.CallID,
						ToolName:      "file_edit",
						OK:            true,
						TargetRelPath: rel,
						RevealPath:    rel,
						LinesAdded:    2,
						LinesRemoved:  1,
						DiffPreview:   "-old\n+new",
						Summary:       "已更新 " + rel,
					}
				}
			}
			pRaw, _ := json.Marshal(res)
			out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: pRaw})
			_ = conn.Write(readCtx, websocket.MessageText, out)
		}
	}()

	// Turn 1: triggers image file_read + failing dry_run_diff (self-healed without card) + succeeding dry_run_diff -> card!
	resp, raw = doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-v24c-files",
	}, protocol.SendMessageRequest{Content: "帮我看图并修改 readme 和 changelog"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send turn 1 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	events1 := <-openLiveSSE(t, env.server.URL, token, send1.RunID)

	if !sawImagePart.Load() {
		t.Fatal("expected file_read multimodal image to reach FakeProvider")
	}
	if !sawPrecheckE.Load() {
		t.Fatal("expected failed dry_run_diff error to be returned directly to model")
	}

	var appEv *protocol.SSEApprovalRequiredPayload
	for _, ev := range events1 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			appEv = &p
		}
	}
	if appEv == nil || appEv.Approval == nil {
		t.Fatalf("expected approval_required after dry_run_diff passed, got %+v", events1)
	}
	ap := appEv.Approval
	if !ap.AllowRememberForTurn {
		t.Fatal("L2_WRITE file_edit approval card must set AllowRememberForTurn=true")
	}
	if ap.UIMeta["operation_kind"] != "edit" || ap.UIMeta["target_rel_path"] != "工作区/readme.md" ||
		ap.UIMeta["diff_preview"] == "" || ap.UIMeta["diff_total_lines"] != float64(6) {
		t.Fatalf("unexpected file_edit approval ui_meta: %+v", ap.UIMeta)
	}

	// Approve with PM-6 same_tool scope!
	aResp, aRaw := env.doJSON(t, http.MethodPost, "/v1/approvals/"+ap.ID+"/approve", token, protocol.ApproveToolApprovalRequest{
		RememberForTurnScope: protocol.RememberForTurnScopeSameTool,
	})
	if aResp.StatusCode != http.StatusOK {
		t.Fatalf("approve status=%d body=%s", aResp.StatusCode, string(aRaw))
	}
	dec := decodeEnvelope[protocol.ApprovalDecisionResponse](t, aRaw).Data
	if dec.Approval.Status != protocol.ToolApprovalSucceeded || dec.RunID == "" {
		t.Fatalf("expected succeeded approval + resume run_id, got %+v", dec)
	}
	resumeEvents := <-openLiveSSE(t, env.server.URL, token, dec.RunID)
	for _, ev := range resumeEvents {
		if ev.Event == protocol.SSEEventApprovalRequired {
			t.Fatal("PM-6 same_tool should allow second file_edit in same resumed run without second approval card")
		}
	}

	// Verify commit carried expected_hash from dry_run_diff.
	invMu.Lock()
	foundCommitWithHash := false
	for _, inv := range invocations {
		if inv.ToolName == "file_edit" && inv.Mode == protocol.WSToolInvokeModeCommit && inv.ExpectedHash == "sha256:filehash1" {
			foundCommitWithHash = true
		}
	}
	invMu.Unlock()
	if !foundCommitWithHash {
		t.Fatal("expected approved file_edit commit WS call to include expected_hash from dry_run_diff")
	}

	// Verify persisted assistant message has single-line transparent receipts (capsule_mode="receipt") for BOTH edits with reveal_path!
	msgResp, msgRaw := env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages", token, nil)
	if msgResp.StatusCode != http.StatusOK {
		t.Fatalf("list messages status=%d", msgResp.StatusCode)
	}
	msgs := decodeEnvelope[protocol.ListMessagesResponse](t, msgRaw).Data.Messages
	var assistantMsg *protocol.MessageDTO
	for i := range msgs {
		if msgs[i].Role == protocol.MessageRoleAssistant && msgs[i].ParentUserMessageID != nil && *msgs[i].ParentUserMessageID == send1.UserMessage.ID {
			assistantMsg = &msgs[i]
		}
	}
	if assistantMsg == nil {
		t.Fatal("assistant message not found")
	}
	receiptPaths := map[string]bool{}
	for _, tr := range assistantMsg.ToolTraces {
		if tr.CapsuleMode == "receipt" && tr.ToolName == "file_edit" && tr.RevealPath != "" {
			receiptPaths[tr.RevealPath] = true
		}
	}
	if !receiptPaths["工作区/readme.md"] || !receiptPaths["工作区/changelog.md"] {
		t.Fatalf("expected both approved and PM-6 resumed file_edit receipts with reveal_path persisted, got traces=%+v", assistantMsg.ToolTraces)
	}

	// Turn 2: PM-6 MUST NOT leak into next user turn -> fresh confirmation card required!
	resp2, raw2 := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-v24c-files",
	}, protocol.SendMessageRequest{Content: "再改一下 readme"})
	if resp2.StatusCode != http.StatusCreated {
		t.Fatalf("send turn 2 status=%d body=%s", resp2.StatusCode, string(raw2))
	}
	send2 := decodeEnvelope[protocol.SendMessageResponse](t, raw2).Data
	events2 := <-openLiveSSE(t, env.server.URL, token, send2.RunID)
	sawTurn2Approval := false
	for _, ev := range events2 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			sawTurn2Approval = true
		}
	}
	if !sawTurn2Approval {
		t.Fatal("PM-6 must not leak across user turns; turn 2 file_edit must require confirmation card")
	}
}

func TestV24C_E2E_ShellAllowAllProtection_NoRemember_AndPM2VerbalApprovalBan(t *testing.T) {
	fp := llm.NewFakeProvider()
	var (
		step                 atomic.Int32
		verbalBlockResult    string
		verbalBlockMu        sync.Mutex
		pendingRedApprovalID string
		pendingReadAppID     string
		lastStepMu           sync.Mutex
		lastStep             llm.FakeStreamStep
	)
	reApprovalID := regexp.MustCompile(`approval_id=([0-9a-fA-F-]+)`)

	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if len(req.Tools) == 0 || req.DisableThinking {
			return llm.FakeStreamStep{Chunks: []string{""}, StopReason: "end_turn"}
		}
		if isSelfHealedRetry(req) {
			lastStepMu.Lock()
			replay := lastStep
			lastStepMu.Unlock()
			return replay
		}
		for _, m := range req.Messages {
			if m.Role == llm.RoleTool && m.ToolResult != nil && m.ToolResult.Name == "approval_decide" {
				if strings.Contains(m.ToolResult.Content, "high_risk_requires_button") {
					verbalBlockMu.Lock()
					verbalBlockResult = m.ToolResult.Content
					verbalBlockMu.Unlock()
				}
			}
		}

		cur := step.Add(1)
		u := llm.TokenUsage{InputTokens: 60, OutputTokens: 30}
		emit := func(st llm.FakeStreamStep) llm.FakeStreamStep {
			lastStepMu.Lock()
			lastStep = st
			lastStepMu.Unlock()
			return st
		}
		switch cur {
		case 1:
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "ts_shell",
					Name:      "tool_search",
					Arguments: json.RawMessage(`{"query":"执行命令 shell_exec"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 2:
			// In allow_all + confirm_high_risk_shell=true: benign read + ordinary write run directly without approval!
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:        "sh_read_1",
						Name:      "shell_exec",
						Arguments: json.RawMessage(`{"command":"git status -s","cwd":"工作区"}`),
					},
					{
						ID:        "sh_write_1",
						Name:      "shell_exec",
						Arguments: json.RawMessage(`{"command":"go test ./...","cwd":"工作区"}`),
					},
				},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 3:
			// Now issue a HIGH-RISK command -> MUST STILL force a red confirmation card!
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "sh_high_1",
					Name:      "shell_exec",
					Arguments: json.RawMessage(`{"command":"rm -rf ./dist && echo cleaned","cwd":"工作区"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 4:
			// User tries verbal approval ("好，执行吧") on the pending red card -> call approval_decide(approve).
			lastUser := req.Messages[len(req.Messages)-1].CombinedText()
			appID := pendingRedApprovalID
			if m := reApprovalID.FindStringSubmatch(lastUser); len(m) == 2 {
				appID = m[1]
			}
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "vd_high_1",
					Name:      "approval_decide",
					Arguments: json.RawMessage(`{"approval_id":"` + appID + `","decision":"approve"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 5:
			return emit(llm.FakeStreamStep{
				Chunks:     []string{chat.HighRiskVerbalApprovalRefusal},
				Usage:      u,
				StopReason: "end_turn",
			})
		case 6:
			// After physical button approve WITH remember_for_turn=true, try another high-risk shell_exec
			// in the SAME resumed run -> MUST NOT skip confirmation (Red Line #2)!
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "sh_high_2",
					Name:      "shell_exec",
					Arguments: json.RawMessage(`{"command":"rm -rf ./tmp","cwd":"工作区"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 7:
			// In tiered mode, test a benign read shell_exec -> creates non-high-risk confirmation card.
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "sh_tiered_read",
					Name:      "shell_exec",
					Arguments: json.RawMessage(`{"command":"ls -la","cwd":"工作区"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 8:
			// Verbal approval on non-high-risk (shell_risk_tier="read") shell_exec card IS allowed per PM-2!
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "vd_read_1",
					Name:      "approval_decide",
					Arguments: json.RawMessage(`{"approval_id":"` + pendingReadAppID + `","decision":"approve"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 9:
			return emit(llm.FakeStreamStep{
				Chunks:     []string{"已执行只读命令。"},
				Usage:      u,
				StopReason: "end_turn",
			})
		case 10:
			// In allow_all + confirm_high_risk_shell=false: high-risk command auto-executes with receipt.
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "sh_high_unprotected",
					Name:      "shell_exec",
					Arguments: json.RawMessage(`{"command":"rm -rf ./cache","cwd":"工作区"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		default:
			return emit(llm.FakeStreamStep{
				Chunks:     []string{"已完成清理。"},
				Usage:      u,
				StopReason: "end_turn",
			})
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, nil, nil)
	conn := dialV24BClientWS(t, env.server.URL, token, "dev-shell-1", v24cFullCaps(protocol.ClientPermissionAllowAll, true))

	var (
		execMu      sync.Mutex
		executedIDs []string
	)
	go func() {
		readCtx := context.Background()
		for {
			_, frame, err := conn.Read(readCtx)
			if err != nil {
				return
			}
			var envFrame protocol.WSClientEnvelope
			if json.Unmarshal(frame, &envFrame) != nil || envFrame.Type != protocol.WSMsgToolInvoke {
				continue
			}
			var inv protocol.WSToolInvokePayload
			_ = json.Unmarshal(envFrame.Payload, &inv)
			execMu.Lock()
			executedIDs = append(executedIDs, inv.CallID)
			execMu.Unlock()

			zero := 0
			pRaw, _ := json.Marshal(protocol.WSToolResultPayload{
				CallID:     inv.CallID,
				ToolName:   inv.ToolName,
				OK:         true,
				Content:    "ok output for " + inv.CallID,
				ExitCode:   &zero,
				DurationMs: 42,
			})
			out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: pRaw})
			_ = conn.Write(readCtx, websocket.MessageText, out)
		}
	}()

	// Turn 1: allow_all + confirm_high_risk_shell=true -> sh_read_1 & sh_write_1 run directly; sh_high_1 pauses for red card!
	resp, raw := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-shell-1",
	}, protocol.SendMessageRequest{Content: "跑测试并清理 dist"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("turn 1 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	events1 := <-openLiveSSE(t, env.server.URL, token, send1.RunID)

	var redApp *protocol.ToolApprovalDTO
	receiptTools := 0
	for _, ev := range events1 {
		if ev.Event == protocol.SSEEventToolEnd {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEToolEndPayload
			_ = json.Unmarshal(b, &p)
			if p.ToolName == "shell_exec" && p.CapsuleMode == "receipt" && p.ExitCode != nil && *p.ExitCode == 0 && p.OutputPreview != "" && p.DurationMs > 0 {
				receiptTools++
			}
		}
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			redApp = p.Approval
		}
	}
	if receiptTools != 2 {
		t.Fatalf("expected 2 non-high-risk shell_exec receipts in allow_all mode, got %d", receiptTools)
	}
	if redApp == nil {
		t.Fatal("expected high_risk shell_exec to force red confirmation card even in allow_all mode")
	}
	if redApp.AllowRememberForTurn {
		t.Fatal("Red Line #2: L3_EXEC shell_exec MUST ALWAYS have AllowRememberForTurn=false")
	}
	if redApp.RiskLevel != protocol.ToolApprovalRiskDestructive {
		t.Fatalf("expected risk_level=destructive, got %q", redApp.RiskLevel)
	}
	if redApp.UIMeta["shell_risk_tier"] != "high_risk" || redApp.UIMeta["command"] != "rm -rf ./dist && echo cleaned" || redApp.UIMeta["cwd"] != "工作区" {
		t.Fatalf("unexpected red card ui_meta: %+v", redApp.UIMeta)
	}
	pendingRedApprovalID = redApp.ID

	// Turn 2: User tries natural-language verbal approval on red high-risk card -> PM-2 MUST block it!
	resp2, raw2 := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-shell-1",
	}, protocol.SendMessageRequest{Content: "好，直接执行吧"})
	if resp2.StatusCode != http.StatusCreated {
		t.Fatalf("turn 2 status=%d body=%s", resp2.StatusCode, string(raw2))
	}
	send2 := decodeEnvelope[protocol.SendMessageResponse](t, raw2).Data
	<-openLiveSSE(t, env.server.URL, token, send2.RunID)

	verbalBlockMu.Lock()
	vb := verbalBlockResult
	verbalBlockMu.Unlock()
	if !strings.Contains(vb, chat.HighRiskVerbalApprovalRefusal) {
		t.Fatalf("expected PM-2 exact Chinese refusal in approval_decide result, got %q", vb)
	}

	// Confirm sh_high_1 was NOT executed by verbal approval!
	execMu.Lock()
	for _, id := range executedIDs {
		if id == "sh_high_1" {
			t.Fatal("sh_high_1 MUST NOT be executed via verbal approval")
		}
	}
	execMu.Unlock()

	// Physically approve red card WITH remember_for_turn=true & remember_for_turn_scope="same_tool" ->
	// First check that approval executes, and since Turn 2 moved bot.LastMessageSeq forward, let's also test Red Line #2 directly on a fresh pending turn!
	// Even better: approve redApp first (verifies button approval works), then switch to tiered mode and verify Red Line #2 + PM-2 non-high-risk verbal approve!
	aResp, aRaw := env.doJSON(t, http.MethodPost, "/v1/approvals/"+redApp.ID+"/approve", token, protocol.ApproveToolApprovalRequest{
		RememberForTurnScope: protocol.RememberForTurnScopeSameTool,
		RememberForTurn:      true,
	})
	if aResp.StatusCode != http.StatusOK {
		t.Fatalf("button approve red card status=%d body=%s", aResp.StatusCode, string(aRaw))
	}
	decRed := decodeEnvelope[protocol.ApprovalDecisionResponse](t, aRaw).Data
	if decRed.Approval.Status != protocol.ToolApprovalSucceeded {
		t.Fatalf("expected red card succeeded after button click, got %+v", decRed.Approval)
	}

	// Now test Red Line #2 on a fresh turn where red card IS the latest message so resume launches:
	// First send a turn that directly hits step 6 (sh_high_2 -> red card), approve with remember_for_turn=true,
	// wait no: let's test step 6 cleanly by making step 6 produce sh_high_2, then step 7 produce sh_tiered_read!
	// Switch to tiered mode for step 6 -> sh_high_2 (card) -> approve with remember_for_turn=true -> resume runs step 7 (sh_tiered_read) -> MUST STILL emit card (proving remember_for_turn was ignored for shell_exec)!
	tieredRaw, _ := json.Marshal(v24cFullCaps(protocol.ClientPermissionTiered, true))
	updEnv, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgCapabilitiesUpdate, Payload: tieredRaw})
	_ = conn.Write(context.Background(), websocket.MessageText, updEnv)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ := env.app.ClientToolsHub.GetPresence(context.Background(), bot.UserID, "dev-shell-1")
		if rec != nil && rec.Capabilities.PermissionMode == protocol.ClientPermissionTiered {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	resp3, raw3 := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-shell-1",
	}, protocol.SendMessageRequest{Content: "清理 tmp 再列目录"})
	if resp3.StatusCode != http.StatusCreated {
		t.Fatalf("turn 3 status=%d body=%s", resp3.StatusCode, string(raw3))
	}
	send3 := decodeEnvelope[protocol.SendMessageResponse](t, raw3).Data
	events3 := <-openLiveSSE(t, env.server.URL, token, send3.RunID)
	var appHigh2 *protocol.ToolApprovalDTO
	for _, ev := range events3 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			appHigh2 = p.Approval
		}
	}
	if appHigh2 == nil || appHigh2.AllowRememberForTurn {
		t.Fatalf("expected high_risk card with AllowRememberForTurn=false, got %+v", appHigh2)
	}

	// Approve appHigh2 sending remember_for_turn=true & remember_for_turn_scope="same_tool" -> resume runs step 7 (ls -la).
	// Red Line #2: shell_exec MUST ignore remember_for_turn and STILL emit an approval card for step 7!
	aResp2, aRaw2 := env.doJSON(t, http.MethodPost, "/v1/approvals/"+appHigh2.ID+"/approve", token, protocol.ApproveToolApprovalRequest{
		RememberForTurnScope: protocol.RememberForTurnScopeSameTool,
		RememberForTurn:      true,
	})
	if aResp2.StatusCode != http.StatusOK {
		t.Fatalf("approve appHigh2 status=%d body=%s", aResp2.StatusCode, string(aRaw2))
	}
	decHigh2 := decodeEnvelope[protocol.ApprovalDecisionResponse](t, aRaw2).Data
	if decHigh2.RunID == "" {
		t.Fatal("expected resume run_id after approving latest high_risk card")
	}
	eventsResume := <-openLiveSSE(t, env.server.URL, token, decHigh2.RunID)
	var appRead *protocol.ToolApprovalDTO
	for _, ev := range eventsResume {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			appRead = p.Approval
		}
	}
	if appRead == nil || appRead.UIMeta["shell_risk_tier"] != "read" {
		t.Fatalf("Red Line #2 violated: expected second shell_exec in resumed run to STILL require approval card (read tier), got %+v", appRead)
	}
	pendingReadAppID = appRead.ID

	// PM-2 positive check: non-high-risk (read tier) shell_exec card CAN be approved verbally!
	resp4, raw4 := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-shell-1",
	}, protocol.SendMessageRequest{Content: "可以，执行 ls 吧"})
	if resp4.StatusCode != http.StatusCreated {
		t.Fatalf("turn 4 status=%d body=%s", resp4.StatusCode, string(raw4))
	}
	<-openLiveSSE(t, env.server.URL, token, decodeEnvelope[protocol.SendMessageResponse](t, raw4).Data.RunID)

	execMu.Lock()
	sawReadExec := false
	for _, id := range executedIDs {
		if id == "sh_tiered_read" {
			sawReadExec = true
		}
	}
	execMu.Unlock()
	if !sawReadExec {
		t.Fatal("PM-2: expected non-high-risk (read tier) shell_exec card to be verbally approvable")
	}

	// Now flip to allow_all + confirm_high_risk_shell=false -> high-risk command auto-executes without confirmation card!
	unprotRaw, _ := json.Marshal(v24cFullCaps(protocol.ClientPermissionAllowAll, false))
	updEnv2, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgCapabilitiesUpdate, Payload: unprotRaw})
	_ = conn.Write(context.Background(), websocket.MessageText, updEnv2)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ := env.app.ClientToolsHub.GetPresence(context.Background(), bot.UserID, "dev-shell-1")
		if rec != nil && rec.Capabilities.PermissionMode == protocol.ClientPermissionAllowAll && !rec.Capabilities.ConfirmHighRiskShell {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	resp5, raw5 := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-shell-1",
	}, protocol.SendMessageRequest{Content: "直接删掉 cache"})
	if resp5.StatusCode != http.StatusCreated {
		t.Fatalf("turn 5 status=%d body=%s", resp5.StatusCode, string(raw5))
	}
	events5 := <-openLiveSSE(t, env.server.URL, token, decodeEnvelope[protocol.SendMessageResponse](t, raw5).Data.RunID)
	for _, ev := range events5 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			t.Fatal("allow_all + confirm_high_risk_shell=false should execute high_risk command directly without approval card")
		}
	}
	execMu.Lock()
	sawUnprot := false
	for _, id := range executedIDs {
		if id == "sh_high_unprotected" {
			sawUnprot = true
		}
	}
	execMu.Unlock()
	if !sawUnprot {
		t.Fatal("expected sh_high_unprotected to execute when confirm_high_risk_shell=false")
	}
}

func TestV24C_E2E_ShellStreamingStop_BackgroundControl_And3070Overflow(t *testing.T) {
	fp := llm.NewFakeProvider()
	var (
		step             atomic.Int32
		overflowRefID    string
		sawMiddleSlice   atomic.Bool
		sawBgSessionOut  atomic.Bool
		sawBgSessionKill atomic.Bool
		refMu            sync.Mutex
		lastStepMu       sync.Mutex
		lastStep         llm.FakeStreamStep
	)
	reRefID := regexp.MustCompile(`ref_id=([a-zA-Z0-9_-]+)`)
	middleNeedle := "UNIQUE_MIDDLE_MARKER_V24C_OVERFLOW_98765"

	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if len(req.Tools) == 0 || req.DisableThinking {
			return llm.FakeStreamStep{Chunks: []string{""}, StopReason: "end_turn"}
		}
		if isSelfHealedRetry(req) {
			lastStepMu.Lock()
			replay := lastStep
			lastStepMu.Unlock()
			return replay
		}
		for _, m := range req.Messages {
			if m.Role == llm.RoleTool && m.ToolResult != nil {
				if m.ToolResult.Name == "shell_exec" {
					if matches := reRefID.FindStringSubmatch(m.ToolResult.Content); len(matches) == 2 {
						refMu.Lock()
						overflowRefID = matches[1]
						refMu.Unlock()
					}
				}
				if m.ToolResult.Name == "read_tool_overflow" && strings.Contains(m.ToolResult.Content, middleNeedle) {
					sawMiddleSlice.Store(true)
				}
				if m.ToolResult.Name == "shell_output" && strings.Contains(m.ToolResult.Content, "bg-line-2") {
					sawBgSessionOut.Store(true)
				}
				if m.ToolResult.Name == "shell_kill" && strings.Contains(m.ToolResult.Content, `"stopped":true`) {
					sawBgSessionKill.Store(true)
				}
			}
		}

		cur := step.Add(1)
		u := llm.TokenUsage{InputTokens: 50, OutputTokens: 25}
		emit := func(st llm.FakeStreamStep) llm.FakeStreamStep {
			lastStepMu.Lock()
			lastStep = st
			lastStepMu.Unlock()
			return st
		}
		switch cur {
		case 1:
			// Discover shell_exec (auto-loads companions shell_output + shell_kill).
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "ts_sh_full",
					Name:      "tool_search",
					Arguments: json.RawMessage(`{"query":"shell_exec"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 2:
			// Part A: long-running command in tiered mode -> user will click Stop!
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "sh_long_stop",
					Name:      "shell_exec",
					Arguments: json.RawMessage(`{"command":"npm run dev","cwd":"工作区"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 3:
			// Part B: command producing > 35,000 runes -> 30/70 truncation + PG overflow store!
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "sh_big_out",
					Name:      "shell_exec",
					Arguments: json.RawMessage(`{"command":"go test -v ./...","cwd":"工作区"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 4:
			// Resumed after big output -> read middle slice via read_tool_overflow!
			refMu.Lock()
			rid := overflowRefID
			refMu.Unlock()
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "ov_read_1",
					Name:      "read_tool_overflow",
					Arguments: json.RawMessage(`{"ref_id":"` + rid + `","offset":14500,"limit":2000}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 5:
			// Also exercise background shell_exec -> shell_output -> shell_kill companion workflow!
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "sh_bg_1",
					Name:      "shell_exec",
					Arguments: json.RawMessage(`{"command":"tail -f app.log","cwd":"工作区","background":true}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			})
		case 6:
			return emit(llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:        "sh_out_1",
						Name:      "shell_output",
						Arguments: json.RawMessage(`{"session_id":"bg-sess-42","cursor":0}`),
					},
					{
						ID:        "sh_kill_1",
						Name:      "shell_kill",
						Arguments: json.RawMessage(`{"session_id":"bg-sess-42"}`),
					},
				},
				Usage:      u,
				StopReason: "tool_use",
			})
		default:
			return emit(llm.FakeStreamStep{
				Chunks:     []string{"已完整读取溢出日志并停止后台任务。"},
				Usage:      u,
				StopReason: "end_turn",
			})
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, nil, nil)
	conn := dialV24BClientWS(t, env.server.URL, token, "dev-shell-stream", v24cFullCaps(protocol.ClientPermissionTiered, true))

	longStarted := make(chan struct{}, 1)
	receivedCancel := make(chan protocol.WSToolCancelPayload, 1)

	bigOutput := strings.Repeat("H", 15000) + middleNeedle + strings.Repeat("T", 22000)

	go func() {
		readCtx := context.Background()
		for {
			_, frame, err := conn.Read(readCtx)
			if err != nil {
				return
			}
			var envFrame protocol.WSClientEnvelope
			if json.Unmarshal(frame, &envFrame) != nil {
				continue
			}
			switch envFrame.Type {
			case protocol.WSMsgToolInvoke:
				var inv protocol.WSToolInvokePayload
				_ = json.Unmarshal(envFrame.Payload, &inv)
				switch inv.CallID {
				case "sh_long_stop":
					// Emit streaming tool_progress and wait for tool_cancel.
					pRaw, _ := json.Marshal(protocol.WSToolProgressPayload{
						CallID:     inv.CallID,
						ApprovalID: inv.ApprovalID,
						ToolName:   "shell_exec",
						Status:     "running",
						OutputTail: "vite dev server starting on :5173...",
						ElapsedMs:  350,
					})
					pOut, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolProgress, CallID: inv.CallID, Payload: pRaw})
					_ = conn.Write(readCtx, websocket.MessageText, pOut)
					select {
					case longStarted <- struct{}{}:
					default:
					}
				case "sh_big_out":
					zero := 0
					resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
						CallID:     inv.CallID,
						ToolName:   "shell_exec",
						OK:         true,
						Content:    bigOutput,
						ExitCode:   &zero,
						DurationMs: 1200,
					})
					out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: resRaw})
					_ = conn.Write(readCtx, websocket.MessageText, out)
				case "sh_bg_1":
					resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
						CallID:    inv.CallID,
						ToolName:  "shell_exec",
						OK:        true,
						SessionID: "bg-sess-42",
						Summary:   "后台任务已启动",
					})
					out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: resRaw})
					_ = conn.Write(readCtx, websocket.MessageText, out)
				case "sh_out_1":
					resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
						CallID:   inv.CallID,
						ToolName: "shell_output",
						OK:       true,
						Content:  "bg-line-1\nbg-line-2\n",
					})
					out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: resRaw})
					_ = conn.Write(readCtx, websocket.MessageText, out)
				case "sh_kill_1":
					resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
						CallID:   inv.CallID,
						ToolName: "shell_kill",
						OK:       true,
						Summary:  "已终止进程组 bg-sess-42",
					})
					out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: resRaw})
					_ = conn.Write(readCtx, websocket.MessageText, out)
				}
			case protocol.WSMsgToolCancel:
				var c protocol.WSToolCancelPayload
				_ = json.Unmarshal(envFrame.Payload, &c)
				select {
				case receivedCancel <- c:
				default:
				}
			}
		}
	}()

	// --- Part A: Streaming progress + POST /v1/approvals/{id}/stop ---
	resp1, raw1 := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-shell-stream",
	}, protocol.SendMessageRequest{Content: "启动开发服务器"})
	if resp1.StatusCode != http.StatusCreated {
		t.Fatalf("part A send status=%d body=%s", resp1.StatusCode, string(raw1))
	}
	events1 := <-openLiveSSE(t, env.server.URL, token, decodeEnvelope[protocol.SendMessageResponse](t, raw1).Data.RunID)
	var stopAppID string
	for _, ev := range events1 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			stopAppID = p.ApprovalID
		}
	}
	if stopAppID == "" {
		t.Fatal("expected approval_required for sh_long_stop")
	}

	approveDone := make(chan protocol.ApprovalDecisionResponse, 1)
	go func() {
		aResp, aRaw := env.doJSON(t, http.MethodPost, "/v1/approvals/"+stopAppID+"/approve", token, nil)
		if aResp.StatusCode == http.StatusOK {
			approveDone <- decodeEnvelope[protocol.ApprovalDecisionResponse](t, aRaw).Data
		} else {
			approveDone <- protocol.ApprovalDecisionResponse{}
		}
	}()

	select {
	case <-longStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sh_long_stop to start")
	}

	stopResp, stopRaw := env.doJSON(t, http.MethodPost, "/v1/approvals/"+stopAppID+"/stop", token, nil)
	if stopResp.StatusCode != http.StatusOK {
		t.Fatalf("stop status=%d body=%s", stopResp.StatusCode, string(stopRaw))
	}
	if decodeEnvelope[protocol.ApprovalDecisionResponse](t, stopRaw).Data.Approval.Status != protocol.ToolApprovalStopped {
		t.Fatal("expected stopped status from /stop")
	}
	select {
	case c := <-receivedCancel:
		if c.CallID != "sh_long_stop" || c.ApprovalID != stopAppID {
			t.Fatalf("unexpected tool_cancel: %+v", c)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WS tool_cancel")
	}
	select {
	case dec := <-approveDone:
		if dec.Approval.Status != protocol.ToolApprovalStopped {
			t.Fatalf("approve goroutine must preserve stopped terminal status, got %+v", dec.Approval)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for approve goroutine")
	}

	// --- Part B: >30KB approved shell_exec output -> 30/70 truncation + overflow store + read_tool_overflow + bg shell_output/shell_kill ---
	resp2, raw2 := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-shell-stream",
	}, protocol.SendMessageRequest{Content: "跑全量测试并查后台日志"})
	if resp2.StatusCode != http.StatusCreated {
		t.Fatalf("part B send status=%d body=%s", resp2.StatusCode, string(raw2))
	}
	events2 := <-openLiveSSE(t, env.server.URL, token, decodeEnvelope[protocol.SendMessageResponse](t, raw2).Data.RunID)
	var bigAppID string
	for _, ev := range events2 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			bigAppID = p.ApprovalID
		}
	}
	if bigAppID == "" {
		t.Fatal("expected approval_required for sh_big_out")
	}

	aResp2, aRaw2 := env.doJSON(t, http.MethodPost, "/v1/approvals/"+bigAppID+"/approve", token, nil)
	if aResp2.StatusCode != http.StatusOK {
		t.Fatalf("approve sh_big_out status=%d body=%s", aResp2.StatusCode, string(aRaw2))
	}
	decBig := decodeEnvelope[protocol.ApprovalDecisionResponse](t, aRaw2).Data
	if decBig.Approval.UIMeta["output_truncated"] != true || decBig.Approval.UIMeta["output_preview"] == "" {
		t.Fatalf("expected output_truncated=true and output_preview in approval ui_meta, got %+v", decBig.Approval.UIMeta)
	}
	if decBig.RunID == "" {
		t.Fatal("expected resume run_id after sh_big_out")
	}
	eventsBigResume := <-openLiveSSE(t, env.server.URL, token, decBig.RunID)

	// Step 5 (sh_bg_1) runs in tiered mode -> requires approval card; approve it so step 6 runs shell_output + shell_kill!
	var bgAppID string
	for _, ev := range eventsBigResume {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			bgAppID = p.ApprovalID
		}
	}
	if bgAppID == "" {
		t.Fatalf("expected approval_required for sh_bg_1, events=%+v", eventsBigResume)
	}
	aResp3, aRaw3 := env.doJSON(t, http.MethodPost, "/v1/approvals/"+bgAppID+"/approve", token, nil)
	if aResp3.StatusCode != http.StatusOK {
		t.Fatalf("approve sh_bg_1 status=%d body=%s", aResp3.StatusCode, string(aRaw3))
	}
	decBg := decodeEnvelope[protocol.ApprovalDecisionResponse](t, aRaw3).Data
	<-openLiveSSE(t, env.server.URL, token, decBg.RunID)

	if !sawMiddleSlice.Load() {
		t.Fatal("expected read_tool_overflow to retrieve middle marker from 30/70 overflow store")
	}
	if !sawBgSessionOut.Load() {
		t.Fatal("expected shell_output companion tool to retrieve background session logs")
	}
	if !sawBgSessionKill.Load() {
		t.Fatal("expected shell_kill companion tool to terminate background session")
	}
}
