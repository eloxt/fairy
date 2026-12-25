package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func assertV24CZeroReactiveDiag(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("%s: unexpected OwnedWrites: %v", name, ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("%s: unexpected Untracked reads: %v", name, ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("%s: unexpected StaticEffects: %v", name, se)
	}
}

func TestHeadlessV24C_FileDiffCardExpandRevealAndReceipts(t *testing.T) {
	authDir := filepath.Join(t.TempDir(), "notes")
	if err := os.MkdirAll(authDir, 0o755); err != nil {
		t.Fatal(err)
	}
	targetFile := filepath.Join(authDir, "plan.md")
	if err := os.WriteFile(targetFile, []byte("# Plan\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Build a 16-line diff preview so default 10-line collapse + expand toggle activates.
	var diffLines []string
	diffLines = append(diffLines, "--- a/notes/plan.md", "+++ b/notes/plan.md", "@@ -1,2 +1,14 @@")
	for i := 1; i <= 13; i++ {
		diffLines = append(diffLines, fmt.Sprintf("+added-diff-line-%02d", i))
	}
	diffStr := strings.Join(diffLines, "\n")

	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u-diff", Nickname: "Zane", Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	if err := sh.App.AddAuthorizedDirs([]string{authDir}); err != nil {
		t.Fatal(err)
	}

	var (
		mu          sync.Mutex
		revealed    []string
		revealCount atomic.Int32
	)
	sh.RevealLocalPath = func(p string) error {
		mu.Lock()
		revealed = append(revealed, p)
		mu.Unlock()
		revealCount.Add(1)
		return nil
	}

	now := time.Now()
	approvalsSig := ui.NewSignalFunc([]protocol.ToolApprovalDTO{
		{
			ID:                   "appr-diff-pending",
			BotID:                "bot-1",
			MessageID:            "msg-1",
			ToolName:             "file_edit",
			HumanTitle:           "编辑本地文件",
			RiskLevel:            protocol.ToolApprovalRiskWrite,
			AllowRememberForTurn: true,
			Status:               protocol.ToolApprovalPending,
			DiffPreview:          diffStr,
			RevealPath:           "notes/plan.md",
			UIMeta: map[string]any{
				"operation_kind":   "edit",
				"target_rel_path":  "notes/plan.md",
				"lines_added":      13,
				"lines_removed":    1,
				"diff_total_lines": len(diffLines),
			},
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:            "appr-diff-done",
			BotID:         "bot-1",
			MessageID:     "msg-1",
			ToolName:      "file_write",
			HumanTitle:    "新建本地文件",
			RiskLevel:     protocol.ToolApprovalRiskWrite,
			Status:        protocol.ToolApprovalSucceeded,
			ResultSummary: "已创建 notes/plan.md",
			RevealPath:    "notes/plan.md",
			UIMeta: map[string]any{
				"operation_kind":   "create",
				"target_rel_path":  "notes/plan.md",
				"lines_added":      2,
				"lines_removed":    0,
				"diff_total_lines": 2,
			},
			CreatedAt: now,
			UpdatedAt: now,
		},
	}, nil)
	tracesSig := ui.NewSignalFunc([]protocol.ToolTraceDTO{
		{
			CallID:       "tr-file-1",
			ToolName:     "file_write",
			CapsuleMode:  "receipt",
			ActionLabel:  "写入本地文件",
			Succeeded:    true,
			Summary:      "已更新 notes/plan.md",
			LinesAdded:   4,
			LinesRemoved: 1,
			DiffPreview:  "+receipt-line-alpha\n-receipt-line-beta",
			RevealPath:   "notes/plan.md",
		},
		{
			CallID:          "tr-sh-1",
			ToolName:        "shell_exec",
			CapsuleMode:     "receipt",
			ActionLabel:     "执行本机命令",
			Succeeded:       true,
			Summary:         "已执行本机命令（退出码 0）",
			OutputPreview:   "go test passed all 12 cases",
			OutputTruncated: true,
		},
	}, nil)
	highlightSig := ui.NewSignal("")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		approvalsMemo := ui.NewMemoFunc(func() []protocol.ToolApprovalDTO { return approvalsSig.Get() }, nil)
		tracesMemo := ui.NewMemoFunc(func() []protocol.ToolTraceDTO { return tracesSig.Get() }, nil)
		ui.Column().Children(func() {
			renderToolApprovalsList(sh, approvalsMemo, highlightSig)
			renderWriteToolReceiptsList(sh, tracesMemo)
		})
	}, 900, 1200)
	tt.Advance(60 * time.Millisecond)

	// 1. File diff card renders header pills, path, stats, L2 remember checkbox, and collapsed 8-line preview.
	for _, want := range []string{
		"编辑本地文件",
		"修改",
		"notes/plan.md",
		"+13",
		"-1 行",
		"+added-diff-line-05",
		fmt.Sprintf("展开完整变更（共 %d 行）", len(diffLines)),
		"本轮同类不再询问",
		"新建本地文件",
		"新建",
		"在访达中查看",
		"已更新 notes/plan.md",
		"已执行本机命令（退出码 0）",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected text %q in File Diff card / receipts, texts=%v", want, tt.Texts())
		}
	}
	if tt.HasText("+added-diff-line-06") || tt.HasText("+added-diff-line-13") {
		t.Fatalf("diff lines 6..13 must be hidden while collapsed to 8 lines")
	}

	// 2. Click expand link -> line 13 becomes visible and toggle turns into "收起".
	if err := tt.Click(fmt.Sprintf("展开完整变更（共 %d 行）", len(diffLines))); err != nil {
		t.Fatalf("click expand diff: %v", err)
	}
	tt.Advance(40 * time.Millisecond)
	if !tt.HasText("+added-diff-line-13") || !tt.HasText("收起") {
		t.Fatalf("expected expanded diff line 13 and 收起 link, texts=%v", tt.Texts())
	}

	// 3. Click "在访达中查看" -> validates authorized path and calls RevealLocalPath with resolved absolute path.
	if err := tt.Click("在访达中查看"); err != nil {
		t.Fatalf("click 在访达中查看: %v", err)
	}
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && revealCount.Load() == 0 {
		tt.Advance(20 * time.Millisecond)
		time.Sleep(15 * time.Millisecond)
	}
	if revealCount.Load() != 1 {
		t.Fatalf("expected RevealLocalPath called once, got %d", revealCount.Load())
	}
	mu.Lock()
	gotRevealed := revealed[0]
	mu.Unlock()
	realTarget, _ := filepath.EvalSymlinks(targetFile)
	if gotRevealed != realTarget {
		t.Fatalf("expected revealed real path %q, got %q", realTarget, gotRevealed)
	}

	// 4. Expanding shell receipt shows output preview + truncation hint.
	if err := tt.Click("查看输出"); err != nil {
		t.Fatalf("click 查看输出 on receipt: %v", err)
	}
	tt.Advance(40 * time.Millisecond)
	if !tt.HasText("go test passed all 12 cases") || !tt.HasText("输出较长，已保留首尾关键内容") {
		t.Fatalf("expected shell receipt output preview & truncation hint, texts=%v", tt.Texts())
	}

	// 5. Dark mode + Light mode zero reactive diagnostics.
	tt.SetDark(true)
	tt.Advance(40 * time.Millisecond)
	tt.SetDark(false)
	tt.Advance(40 * time.Millisecond)
	assertV24CZeroReactiveDiag(t, tt, "FileDiffAndReceipts")

	// 6. On Windows, reveal label uses "在文件夹中查看".
	shWin := newTestShell(t)
	shWin.PlatformOS = "windows"
	shWin.App.SetCurrentUser(&protocol.UserDTO{ID: "u-win", Status: protocol.UserStatusActive})
	shWin.App.SetGate(model.GateReady)
	ttWin := ui.NewTester(func() {
		m := ui.NewMemoFunc(func() []protocol.ToolApprovalDTO { return approvalsSig.Get() }, nil)
		renderToolApprovalsList(shWin, m, highlightSig)
	}, 900, 1200)
	ttWin.Advance(40 * time.Millisecond)
	if !ttWin.HasText("在文件夹中查看") {
		t.Fatalf("expected Windows reveal label 在文件夹中查看, texts=%v", ttWin.Texts())
	}
	assertV24CZeroReactiveDiag(t, ttWin, "FileDiffWindows")
}

func TestHeadlessV24C_ShellExecThreeTiersZeroTruncationStreamingAndStop(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u-sh", Nickname: "Zane", Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)

	var stopHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/approvals/appr-sh-run/stop" {
			stopHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ApprovalDecisionResponse{
				Approval: protocol.ToolApprovalDTO{
					ID:            "appr-sh-run",
					BotID:         "bot-sh",
					MessageID:     "msg-sh",
					ToolName:      "shell_exec",
					HumanTitle:    "执行本机命令",
					RiskLevel:     protocol.ToolApprovalRiskDestructive,
					Status:        protocol.ToolApprovalStopped,
					ResultSummary: "已手动停止",
					UIMeta: map[string]any{
						"shell_risk_tier": "read",
						"command":         "tail -f app.log",
						"cwd":             "proj",
						"output_preview":  "partial live line 1",
					},
				},
			}))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	sh.App.Client = model.NewClient(srv.URL, "dev-sh", sh.App.Secrets, nil)
	_ = sh.App.Client.SetTokens("tok-sh", time.Now().Add(time.Hour), "ref-sh")
	sh.App.SetSelectedBotID("bot-sh")

	longHighRiskCmd := "rm -rf ./dist/build-cache && " + strings.Repeat("--flag=keep-full-visibility ", 8) + "FINAL_END_TOKEN_ZERO_TRUNC"
	now := time.Now()
	initMsg := protocol.MessageDTO{
		ID:     "msg-sh",
		BotID:  "bot-sh",
		Role:   protocol.MessageRoleAssistant,
		Status: protocol.MessageStatusAwaitingApproval,
		Approvals: []protocol.ToolApprovalDTO{
			{
				ID:                   "appr-sh-high",
				BotID:                "bot-sh",
				MessageID:            "msg-sh",
				ToolName:             "shell_exec",
				HumanTitle:           "执行高危本机命令",
				RiskLevel:            protocol.ToolApprovalRiskDestructive,
				AllowRememberForTurn: true, // Even if true, shell_exec MUST NEVER render remember checkbox!
				Status:               protocol.ToolApprovalPending,
				UIMeta: map[string]any{
					"shell_risk_tier": "high_risk",
					"command":         longHighRiskCmd,
					"cwd":             "proj/app",
				},
				CreatedAt: now,
				UpdatedAt: now,
			},
			{
				ID:         "appr-sh-write",
				BotID:      "bot-sh",
				MessageID:  "msg-sh",
				ToolName:   "shell_exec",
				HumanTitle: "执行本机命令（可能修改文件）",
				RiskLevel:  protocol.ToolApprovalRiskDestructive,
				Status:     protocol.ToolApprovalPending,
				UIMeta: map[string]any{
					"shell_risk_tier": "write",
					"command":         "go fmt ./...",
					"cwd":             "proj",
				},
				CreatedAt: now,
				UpdatedAt: now,
			},
			{
				ID:         "appr-sh-run",
				BotID:      "bot-sh",
				MessageID:  "msg-sh",
				ToolName:   "shell_exec",
				HumanTitle: "执行只读本机命令",
				RiskLevel:  protocol.ToolApprovalRiskDestructive,
				Status:     protocol.ToolApprovalExecuting,
				UIMeta: map[string]any{
					"shell_risk_tier": "read",
					"command":         "tail -f app.log",
					"cwd":             "proj",
				},
				CreatedAt: now,
				UpdatedAt: now,
			},
			{
				ID:            "appr-sh-done",
				BotID:         "bot-sh",
				MessageID:     "msg-sh",
				ToolName:      "shell_exec",
				HumanTitle:    "执行只读本机命令",
				RiskLevel:     protocol.ToolApprovalRiskDestructive,
				Status:        protocol.ToolApprovalSucceeded,
				ResultSummary: "命令执行成功（退出码 0，耗时 120ms）",
				UIMeta: map[string]any{
					"shell_risk_tier":  "read",
					"command":          "git status -sb",
					"cwd":              "proj",
					"output_preview":   "## main...origin/main\nM README.md",
					"output_truncated": true,
					"exit_code":        0,
					"duration_ms":      120,
				},
				CreatedAt: now,
				UpdatedAt: now,
			},
		},
	}
	sh.App.Messages.Set([]protocol.MessageDTO{initMsg})
	sh.App.SetApprovalProgressLocal(protocol.ApprovalProgressEventData{
		ApprovalID: "appr-sh-run",
		ToolName:   "shell_exec",
		Status:     "running",
		OutputTail: "STREAMING_TAIL_LINE_42",
		ElapsedMs:  1500,
	})

	highlightSig := ui.NewSignal("")
	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		approvalsMemo := ui.NewMemoFunc(func() []protocol.ToolApprovalDTO {
			msgs := sh.App.Messages.Get()
			if len(msgs) == 0 {
				return nil
			}
			return msgs[0].Approvals
		}, nil)
		renderToolApprovalsList(sh, approvalsMemo, highlightSig)
	}, 900, 1600)
	tt.Advance(60 * time.Millisecond)

	// 1. All 3 risk tier labels, zero-truncation full command, red warning banner, buttons, and live tail.
	for _, want := range []string{
		"高危命令",
		"写文件命令",
		"普通只读命令",
		longHighRiskCmd,
		"包含删除或系统级高危操作，执行后可能无法撤销，请仔细核对",
		"确认执行",
		"允许执行",
		"STREAMING_TAIL_LINE_42",
		"立即停止",
		"查看输出 ⌄",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in shell_exec cards, texts=%v", want, tt.Texts())
		}
	}

	// 2. Hard Red Line #2: shell_exec MUST NEVER show "本轮同类不再询问"!
	if tt.HasText("本轮同类不再询问") {
		t.Fatalf("shell_exec card MUST NEVER render 本轮同类不再询问 checkbox!")
	}

	// 3. Click "立即停止" -> calls server /stop and updates card to "已停止" + "已手动停止".
	if err := tt.Click("立即停止"); err != nil {
		t.Fatalf("click 立即停止: %v", err)
	}
	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		tt.Advance(30 * time.Millisecond)
		if stopHits.Load() == 1 && tt.HasText("已手动停止") && tt.HasText("已停止") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if stopHits.Load() != 1 || !tt.HasText("已手动停止") || !tt.HasText("已停止") {
		t.Fatalf("expected StopToolApproval transition to stopped/已手动停止, stopHits=%d texts=%v", stopHits.Load(), tt.Texts())
	}

	// 3b. P2-4: Late-arriving UserEventApprovalProgress after stopped MUST NOT overwrite or re-populate stopped state.
	sh.App.SetApprovalProgressLocal(protocol.ApprovalProgressEventData{
		BotID:      "bot-sh",
		MessageID:  "msg-sh",
		ApprovalID: "appr-sh-run",
		ToolName:   "shell_exec",
		Status:     "running",
		OutputTail: "STALE_LATE_OUTPUT_AFTER_STOP",
		ElapsedMs:  4200,
	})
	tt.Advance(40 * time.Millisecond)
	if tt.HasText("STALE_LATE_OUTPUT_AFTER_STOP") || !tt.HasText("已停止") || !tt.HasText("已手动停止") {
		t.Fatalf("P2-4 violation: late progress overwrote stopped shell card, texts=%v", tt.Texts())
	}
	if _, exists := sh.App.ApprovalProgressFor("appr-sh-run"); exists {
		t.Fatalf("P2-4 violation: ApprovalProgress map should stay empty for stopped approval")
	}

	// 4. Expand completed shell output -> shows output preview + truncation hint.
	if err := tt.Click("查看输出"); err != nil {
		t.Fatalf("click 查看输出 on shell card: %v", err)
	}
	tt.Advance(40 * time.Millisecond)
	if !tt.HasText("## main...origin/main\nM README.md") && !tt.HasText("partial live line 1") {
		t.Fatalf("expected shell output preview after expanding, texts=%v", tt.Texts())
	}

	// 5. Dark + Light theme zero reactive diagnostics.
	tt.SetDark(true)
	tt.Advance(40 * time.Millisecond)
	tt.SetDark(false)
	tt.Advance(40 * time.Millisecond)
	assertV24CZeroReactiveDiag(t, tt, "ShellExecCards")
}
