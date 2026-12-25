package main

import (
	"encoding/json"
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

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func assertV24BZeroReactiveDiag(t *testing.T, tt *ui.Tester, name string) {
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

func TestHeadlessV24B_SettingsSixTabsLocalToolsFiveSectionsAndModals(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID:       "u-lt",
		Email:    "zane@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.SetGate(model.GateReady)
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabAccount)

	var openedSettingsCount atomic.Int32
	sh.CheckScreenRecording = func() clienttools.ScreenRecordingStatus {
		return clienttools.ScreenRecordingStatus{Supported: true, Granted: false}
	}
	sh.OpenScreenRecordingSettings = func() error {
		openedSettingsCount.Add(1)
		return nil
	}

	homeDir, _ := os.UserHomeDir()
	pickedDir := filepath.Join(homeDir, "Projects", "FairyDemoV24B")
	sh.PickAuthorizedDirs = func() ([]string, error) {
		return []string{pickedDir}, nil
	}

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 1200)
	tt.Advance(80 * time.Millisecond)

	// 1. Settings left rail must expose all 6 tabs.
	for _, tab := range []string{"账号", "连接", "本机工具", "通用", "全局画像", "用量"} {
		if !tt.HasText(tab) {
			t.Fatalf("expected 6-tab settings rail item %q, texts=%v", tab, tt.Texts())
		}
	}

	// Switch to 本机工具 tab.
	if err := tt.Click("本机工具"); err != nil {
		t.Fatalf("click 本机工具 tab: %v", err)
	}
	tt.Advance(60 * time.Millisecond)

	// 2. All 5 sections must render.
	for _, sec := range []string{"授权模式", "屏幕与剪贴板", "本机文件", "快捷操作", "进阶能力"} {
		if !tt.HasText(sec) {
			t.Fatalf("expected local tools section %q, texts=%v", sec, tt.Texts())
		}
	}

	// 3. macOS Screen Recording status pill, button, and soft restart hint.
	for _, want := range []string{"未开启屏幕录制权限", "前往系统设置", clienttools.MacOSScreenPermissionRestartHint} {
		if !tt.HasText(want) {
			t.Fatalf("expected macOS screen recording guidance %q, texts=%v", want, tt.Texts())
		}
	}
	if err := tt.Click("前往系统设置"); err != nil {
		t.Fatalf("click 前往系统设置: %v", err)
	}
	tt.Advance(40 * time.Millisecond)
	if openedSettingsCount.Load() != 1 {
		t.Fatalf("expected OpenScreenRecordingSettings invoked once, got %d", openedSettingsCount.Load())
	}

	// 4. Switching to "全部允许（信任模式）" opens risk confirmation modal; confirming reveals conditional high-risk switch.
	if tt.HasText("高危删除或系统级命令仍需确认") {
		t.Fatalf("conditional high-risk switch must be hidden in tiered mode")
	}
	if err := tt.Click("全部允许（信任模式）"); err != nil {
		t.Fatalf("click 全部允许（信任模式）: %v", err)
	}
	tt.Advance(40 * time.Millisecond)
	if !tt.HasText("开启「全部允许」模式？") {
		t.Fatalf("expected allow_all risk confirmation modal, texts=%v", tt.Texts())
	}
	if err := tt.Click("确认开启"); err != nil {
		t.Fatalf("click 确认开启: %v", err)
	}
	tt.Advance(60 * time.Millisecond)
	if sh.App.LocalTools.Peek().PermissionMode != protocol.ClientPermissionAllowAll {
		t.Fatalf("expected PermissionMode=allow_all after confirmation, got %s", sh.App.LocalTools.Peek().PermissionMode)
	}
	if !tt.HasText("高危删除或系统级命令仍需确认") {
		t.Fatalf("expected conditional high-risk switch visible in allow_all mode, texts=%v", tt.Texts())
	}

	// 5. Add authorized directory -> renders ~/... -> remove directory.
	if err := tt.Click("+ 添加文件夹"); err != nil {
		t.Fatalf("click + 添加文件夹: %v", err)
	}
	wantDisplay := model.FormatLocalDirDisplay(pickedDir)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(30 * time.Millisecond)
		if tt.HasText(wantDisplay) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText(wantDisplay) {
		t.Fatalf("expected formatted authorized dir %q in list, texts=%v", wantDisplay, tt.Texts())
	}
	if err := tt.Click("移除"); err != nil {
		t.Fatalf("click 移除: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if len(sh.App.LocalTools.Peek().AuthorizedDirs) != 0 {
		t.Fatalf("expected authorized dir removed, got %v", sh.App.LocalTools.Peek().AuthorizedDirs)
	}

	// 6. Toggling "允许执行本机命令" opens risk confirmation modal; confirming enables AllowShellExec.
	if err := tt.Click("允许执行本机命令"); err != nil {
		t.Fatalf("click 允许执行本机命令 switch: %v", err)
	}
	tt.Advance(60 * time.Millisecond)
	if !tt.HasText("开启「允许执行本机命令」？") {
		t.Fatalf("expected shell_exec risk confirmation modal, texts=%v", tt.Texts())
	}
	if sh.App.LocalTools.Peek().AllowShellExec {
		t.Fatalf("AllowShellExec must stay false before modal confirmation")
	}
	if err := tt.Click("了解风险并开启"); err != nil {
		t.Fatalf("click 了解风险并开启: %v", err)
	}
	tt.Advance(60 * time.Millisecond)
	if !sh.App.LocalTools.Peek().AllowShellExec {
		t.Fatalf("expected AllowShellExec=true after confirming modal")
	}

	// Also verify Dark mode renders cleanly.
	tt.SetDark(true)
	tt.Advance(40 * time.Millisecond)
	tt.SetDark(false)
	tt.Advance(40 * time.Millisecond)

	assertV24BZeroReactiveDiag(t, tt, "SettingsLocalToolsMacOS")

	// 7. On Windows, macOS-specific Screen Recording status row must NOT appear.
	shWin := newTestShell(t)
	shWin.PlatformOS = "windows"
	shWin.App.SetCurrentUser(&protocol.UserDTO{ID: "u-win", Status: protocol.UserStatusActive})
	shWin.App.SetGate(model.GateReady)
	shWin.ActiveRoute.Set(RouteSettings)
	shWin.SettingsTab.Set(SettingsTabLocalTools)
	ttWin := ui.NewTester(func() { renderRootView(shWin) }, 1360, 1200)
	ttWin.Advance(60 * time.Millisecond)
	if ttWin.HasText("未开启屏幕录制权限") || ttWin.HasText("前往系统设置") {
		t.Fatalf("Windows must NOT display macOS Screen Recording TCC prompt, texts=%v", ttWin.Texts())
	}
	assertV24BZeroReactiveDiag(t, ttWin, "SettingsLocalToolsWindows")
}

func TestHeadlessV24B_InspectorPerBotAllowClientToolsToggle(t *testing.T) {
	sh := newTestShell(t)
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u-insp", Nickname: "Zane", Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{
		ID:               "bot-iso",
		UserID:           "u-insp",
		Name:             "测试助手",
		AvatarIcon:       "spark",
		AvatarColor:      "emerald",
		AllowClientTools: true,
	}})
	sh.App.SetSelectedBotID("bot-iso")
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabConfig)

	var (
		mu             sync.Mutex
		patchedAllow   *bool
		patchCallCount atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && r.URL.Path == "/v1/bots/bot-iso" {
			var req protocol.UpdateBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			patchedAllow = req.AllowClientTools
			mu.Unlock()
			patchCallCount.Add(1)
			allowVal := true
			if req.AllowClientTools != nil {
				allowVal = *req.AllowClientTools
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.BotDTO{
				ID:               "bot-iso",
				UserID:           "u-insp",
				Name:             "测试助手",
				AvatarIcon:       "spark",
				AvatarColor:      "emerald",
				AllowClientTools: allowVal,
			}))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	sh.App.Client = model.NewClient(srv.URL, "dev-insp", sh.App.Secrets, nil)
	_ = sh.App.Client.SetTokens("tok-insp", time.Now().Add(time.Hour), "ref-insp")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 1000)
	tt.Advance(80 * time.Millisecond)

	if !tt.HasText("允许本助手使用本机工具") || !tt.HasText("关闭后该助手将无法使用任何本机能力") {
		t.Fatalf("expected per-bot isolation switch in Inspector settings tab, texts=%v", tt.Texts())
	}

	if err := tt.Click("允许本助手使用本机工具"); err != nil {
		t.Fatalf("click 允许本助手使用本机工具 switch: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(30 * time.Millisecond)
		if patchCallCount.Load() >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	got := patchedAllow
	mu.Unlock()
	if patchCallCount.Load() < 1 || got == nil || *got {
		t.Fatalf("expected PATCH /v1/bots/bot-iso with allow_client_tools=false, calls=%d got=%v", patchCallCount.Load(), got)
	}
	botAfter := sh.App.BotByID("bot-iso")
	if botAfter == nil || botAfter.AllowClientTools {
		t.Fatalf("expected bot AllowClientTools=false after PATCH, got %+v", botAfter)
	}

	assertV24BZeroReactiveDiag(t, tt, "InspectorPerBotIsolation")
}

func TestHeadlessV24B_ChartsWidgetsLightDarkAndPromptInjectionDefense(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u-ui", Nickname: "Zane", Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-ui", UserID: "u-ui", Name: "Fairy", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-ui")

	var openedURLs []string
	sh.OpenExternalURL = func(raw string) error {
		openedURLs = append(openedURLs, raw)
		return nil
	}

	donutTrue := true
	inlinedBarBlock := protocol.UIBlockDTO{
		BlockID: "blk_bar_inlined",
		Type:    protocol.UIBlockTypeChart,
		Title:   "季度营收对比",
		Chart: &protocol.UIChartSpec{
			ChartType: protocol.UIChartTypeBar,
			Title:     "季度营收对比",
			Subtitle:  "单位：万元",
			Labels:    []string{"Q1", "Q2", "Q3"},
			Series: []protocol.UIChartSeries{
				{Name: "2025", Values: []float64{120, 160, 210}},
				{Name: "2026", Values: []float64{150, 220, 280}},
			},
			Unit: "万",
		},
	}
	lineBlock := protocol.UIBlockDTO{
		BlockID: "blk_line_area",
		Type:    protocol.UIBlockTypeChart,
		Title:   "日活趋势",
		Chart: &protocol.UIChartSpec{
			ChartType: protocol.UIChartTypeLine,
			Title:     "日活趋势",
			Labels:    []string{"周一", "周二", "周三"},
			Series:    []protocol.UIChartSeries{{Name: "DAU", Values: []float64{320, 410, 490}}},
			ShowArea:  true,
		},
	}
	donutBlock := protocol.UIBlockDTO{
		BlockID: "blk_donut",
		Type:    protocol.UIBlockTypeChart,
		Title:   "成本结构",
		Chart: &protocol.UIChartSpec{
			ChartType:   protocol.UIChartTypePie,
			Title:       "成本结构",
			Donut:       &donutTrue,
			CenterLabel: "总计",
			CenterValue: "$1,280",
			Labels:      []string{"计算", "存储"},
			Series:      []protocol.UIChartSeries{{Name: "占比", Values: []float64{780, 500}}},
		},
	}
	metricsBlock := protocol.UIBlockDTO{
		BlockID: "blk_metrics",
		Type:    protocol.UIBlockTypeWidget,
		Widget: &protocol.UIWidgetSpec{
			WidgetType: protocol.UIWidgetMetrics,
			Title:      "核心指标",
			Metrics: []protocol.UIMetricItem{
				{Label: "转化率", Value: "18.4%", Delta: "+2.1%", Trend: "up"},
				{Label: "错误率", Value: "0.3%", Delta: "-0.2%", Trend: "down"},
			},
		},
	}
	comparisonBlock := protocol.UIBlockDTO{
		BlockID: "blk_compare",
		Type:    protocol.UIBlockTypeWidget,
		Widget: &protocol.UIWidgetSpec{
			WidgetType: protocol.UIWidgetComparison,
			Title:      "部署方案对比",
			Comparison: &protocol.UIComparisonData{
				Dimensions: []string{"延迟", "成本"},
				Options: []protocol.UIComparisonOption{
					{Name: "方案 A", Recommended: true, Values: []string{"18ms", "$20/月"}},
					{Name: "方案 B", Values: []string{"45ms", "$12/月"}},
				},
			},
		},
	}
	summaryBlock := protocol.UIBlockDTO{
		BlockID: "blk_summary",
		Type:    protocol.UIBlockTypeWidget,
		Widget: &protocol.UIWidgetSpec{
			WidgetType: protocol.UIWidgetSummaryCard,
			SummaryCard: &protocol.UISummaryCardData{
				IconID:   "compass",
				Title:    "版本发布摘要",
				Subtitle: "Fairy V2.4-B",
				Tags:     []string{"零CGO", "原生渲染"},
				Bullets:  []string{"支持原生图表与受控富卡片", "全量通过 8/8 门禁验证"},
				Actions: []protocol.UISummaryAction{
					{Type: "open_url", Label: "打开文档", Payload: "https://docs.eloxt.cn"},
					{Type: "open_url", Label: "恶意跳转", Payload: "javascript:alert(1)"},
				},
			},
		},
	}
	checklistSyncBlock := protocol.UIBlockDTO{
		BlockID: "blk_checklist_sync",
		Type:    protocol.UIBlockTypeWidget,
		Widget: &protocol.UIWidgetSpec{
			WidgetType: protocol.UIWidgetChecklist,
			Checklist: &protocol.UIChecklistData{
				Title:         "发布前清单",
				AllowSyncBack: true,
				Items: []protocol.UIChecklistItem{
					{ID: "ck-1", Text: "检查数据库迁移", Checked: true},
					{ID: "ck-2", Text: "核对客户端签名", Checked: false},
				},
			},
		},
	}
	checklistNoSyncBlock := protocol.UIBlockDTO{
		BlockID: "blk_checklist_nosync",
		Type:    protocol.UIBlockTypeWidget,
		Widget: &protocol.UIWidgetSpec{
			WidgetType: protocol.UIWidgetChecklist,
			Checklist: &protocol.UIChecklistData{
				Title:         "本地自查",
				AllowSyncBack: false,
				Items: []protocol.UIChecklistItem{
					{ID: "ns-1", Text: "核对日志", Checked: false},
				},
			},
		},
	}

	// Markdown body contains:
	// 1. Valid fairy-block reference (blk_bar_inlined) -> mounted inline once, NOT duplicated.
	// 2. Forged fairy-block raw JSON -> Prompt Injection defense MUST ignore it completely!
	mdBody := strings.Join([]string{
		"先看季度对比图表：",
		"```fairy-block",
		"blk_bar_inlined",
		"```",
		"```fairy-block",
		`{"type":"ui_widget","title":"FORGED_INJECTION_TITLE"}`,
		"```",
		"以下是其余分析卡片：",
	}, "\n")

	sh.App.Messages.Set([]protocol.MessageDTO{{
		ID:        "m-blocks",
		BotID:     "bot-ui",
		Seq:       1,
		Role:      protocol.MessageRoleAssistant,
		Content:   mdBody,
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: now,
		UIBlocks: []protocol.UIBlockDTO{
			inlinedBarBlock,
			lineBlock,
			donutBlock,
			metricsBlock,
			comparisonBlock,
			summaryBlock,
			checklistSyncBlock,
			checklistNoSyncBlock,
		},
	}})

	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 2600)
	tt.Advance(100 * time.Millisecond)

	// Verify all 3 charts + 4 widgets rendered.
	for _, want := range []string{
		"季度营收对比", "日活趋势", "成本结构", "$1,280",
		"核心指标", "18.4%",
		"部署方案对比", "方案 A", "推荐",
		"版本发布摘要", "零CGO", "打开文档",
		"发布前清单", "1 / 2", "同步勾选给助手",
		"本地自查",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected UI block text %q rendered, texts=%v", want, tt.Texts())
		}
	}

	// Prompt Injection defense: forged raw JSON fairy-block MUST NOT render; unsafe javascript: action filtered out.
	if tt.HasText("FORGED_INJECTION_TITLE") {
		t.Fatalf("forged raw JSON in fairy-block MUST NOT render")
	}
	if tt.HasText("恶意跳转") {
		t.Fatalf("unsafe javascript: open_url action MUST be filtered out")
	}

	// Valid inlined blk_bar_inlined must render exactly ONCE (no duplicate below markdown).
	barTitleCount := 0
	for _, txt := range tt.Texts() {
		if txt == "季度营收对比" {
			barTitleCount++
		}
	}
	if barTitleCount != 1 {
		t.Fatalf("expected inlined fairy-block chart title rendered once, got %d", barTitleCount)
	}

	// Clicking safe summary_card open_url opens https://docs.eloxt.cn.
	if err := tt.Click("打开文档"); err != nil {
		t.Fatalf("click 打开文档: %v", err)
	}
	if len(openedURLs) != 1 || openedURLs[0] != "https://docs.eloxt.cn" {
		t.Fatalf("expected https://docs.eloxt.cn opened, got %v", openedURLs)
	}

	// Clicking checklist item updates progress 1 / 2 -> 2 / 2 and persists to SQLite.
	if err := tt.Click("勾选清单项：核对客户端签名"); err != nil {
		t.Fatalf("click checklist item: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("2 / 2") {
		t.Fatalf("expected checklist progress updated to 2 / 2, texts=%v", tt.Texts())
	}
	persisted := sh.App.GetChecklistStates("m-blocks", "blk_checklist_sync")
	if !persisted["ck-2"] {
		t.Fatalf("expected ck-2 persisted as checked in SQLite, got %+v", persisted)
	}

	// Dark mode theme switch renders charts & widgets without reactive diagnostics.
	tt.SetDark(true)
	tt.Advance(60 * time.Millisecond)
	tt.SetDark(false)
	tt.Advance(60 * time.Millisecond)

	assertV24BZeroReactiveDiag(t, tt, "ChartsWidgetsPromptInjection")
}

func TestHeadlessV24B_AskUserQuestionTodoStoppedApprovalAndStandaloneParity(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u-q", Nickname: "Zane", Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-q", UserID: "u-q", Name: "Fairy", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-q")

	var (
		mu             sync.Mutex
		gotAnswerReq   protocol.AnswerToolQuestionRequest
		answerCalls    atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/questions/q-multi/answer" {
			_ = json.NewDecoder(r.Body).Decode(&gotAnswerReq)
			answerCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.QuestionDecisionResponse{
				Question: protocol.ToolQuestionDTO{
					ID:        "q-multi",
					BotID:     "bot-q",
					MessageID: "m-q",
					Status:    protocol.ToolQuestionAnswered,
					Questions: []protocol.ToolQuestionItemDTO{
						{ID: "q1", Prompt: "目标平台？", Options: []protocol.ToolQuestionOptionDTO{{ID: "mac", Label: "macOS"}}},
					},
					Answers: gotAnswerReq.Answers,
				},
			}))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	sh.App.Client = model.NewClient(srv.URL, "dev-q", sh.App.Secrets, nil)
	_ = sh.App.Client.SetTokens("tok-q", time.Now().Add(time.Hour), "ref-q")

	initialMsg := protocol.MessageDTO{
		ID:        "m-q",
		BotID:     "bot-q",
		Seq:       1,
		Role:      protocol.MessageRoleAssistant,
		Content:   "需要你确认以下细节后继续：",
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: now,
		TodoItems: []protocol.TodoItemDTO{
			{ID: "t1", Title: "扫描项目结构", Status: protocol.TodoStatusCompleted},
			{ID: "t2", Title: "整理配置项", Status: protocol.TodoStatusCompleted},
			{ID: "t3", Title: "等待用户确认", ActiveForm: "正在等待确认", Status: protocol.TodoStatusInProgress},
			{ID: "t4", Title: "生成报告", Status: protocol.TodoStatusPending},
		},
		Approvals: []protocol.ToolApprovalDTO{
			{
				ID:         "ap-stopped",
				BotID:      "bot-q",
				MessageID:  "m-q",
				ToolName:   "shell_exec",
				HumanTitle: "运行长时间脚本",
				RiskLevel:  protocol.ToolApprovalRiskWrite,
				Status:     protocol.ToolApprovalStopped,
				CreatedAt:  now,
				ExpiresAt:  now.Add(10 * time.Minute),
			},
		},
		Questions: []protocol.ToolQuestionDTO{
			{
				ID:        "q-multi",
				BotID:     "bot-q",
				MessageID: "m-q",
				Status:    protocol.ToolQuestionPending,
				Questions: []protocol.ToolQuestionItemDTO{
					{
						ID:     "q1",
						Prompt: "目标平台？",
						Options: []protocol.ToolQuestionOptionDTO{
							{ID: "mac", Label: "macOS", Description: "Apple Silicon 原生构建", Recommended: true},
							{ID: "win", Label: "Windows"},
						},
					},
					{
						ID:          "q2",
						Prompt:      "需要附带哪些内容？",
						MultiSelect: true,
						Options: []protocol.ToolQuestionOptionDTO{
							{ID: "chart", Label: "趋势图表"},
							{ID: "check", Label: "检查清单"},
						},
					},
					{
						ID:     "q3",
						Prompt: "输出语言？",
						Options: []protocol.ToolQuestionOptionDTO{
							{ID: "zh", Label: "中文", Recommended: true},
						},
					},
				},
			},
		},
	}
	sh.App.Messages.Set([]protocol.MessageDTO{initialMsg})
	sh.App.BotState("bot-q").Messages.Set([]protocol.MessageDTO{initialMsg})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 1200)
	tt.Advance(100 * time.Millisecond)

	// 1. Todo progress card (2 / 4), stopped approval ("已停止"), and paginated ask_user_question ("问题 1 / 3").
	for _, want := range []string{"任务进度", "2 / 4", "正在等待确认", "已停止", "问题 1 / 3", "目标平台？", "推荐", "其他（自定义输入）"} {
		if !tt.HasText(want) {
			t.Fatalf("expected V2.4-B chat component text %q, texts=%v", want, tt.Texts())
		}
	}

	// Composer must remain unlocked with pending-question placeholder "可直接回复提问内容…".
	foundQuestionComposer := false
	for _, ai := range tt.AccessAll() {
		if ai.Focusable && !ai.Disabled && strings.Contains(ai.Name, "可直接回复提问内容") {
			foundQuestionComposer = true
			break
		}
	}
	if !foundQuestionComposer {
		t.Fatalf("expected unlocked composer with question reply placeholder")
	}

	// Verify Standalone Single-Bot window shares identical native components with zero diagnostics.
	soloInspOpen := ui.NewSignal(false)
	soloInspTab := ui.NewSignal(InspectorTabMemory)
	soloSearchOpen := ui.NewSignal(false)
	ttSolo := ui.NewTester(func() {
		renderStandaloneBotView(sh, "bot-q", soloInspOpen, soloInspTab, soloSearchOpen, nil)
	}, 860, 1100)
	ttSolo.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	ttSolo.Advance(80 * time.Millisecond)
	for _, want := range []string{"任务进度", "问题 1 / 3", "目标平台？"} {
		if !ttSolo.HasText(want) {
			t.Fatalf("expected standalone window to render %q, texts=%v", want, ttSolo.Texts())
		}
	}
	assertV24BZeroReactiveDiag(t, ttSolo, "StandaloneWindowV24B")

	// 2. Select option on Q1, navigate to Q2, then submit -> converges to "已回答".
	if err := tt.Click("macOS"); err != nil {
		t.Fatalf("click macOS option: %v", err)
	}
	tt.Frame()
	if err := tt.Click("下一题"); err != nil {
		t.Fatalf("click 下一题: %v", err)
	}
	tt.Frame()
	if !tt.HasText("问题 2 / 3") || !tt.HasText("需要附带哪些内容？") {
		t.Fatalf("expected pagination to Q2, texts=%v", tt.Texts())
	}
	if err := tt.Click("提交回答"); err != nil {
		t.Fatalf("click 提交回答: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(30 * time.Millisecond)
		if answerCalls.Load() == 1 && tt.HasText("已回答") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if answerCalls.Load() != 1 || !tt.HasText("已回答") {
		t.Fatalf("expected question submitted and collapsed to 已回答, calls=%d texts=%v", answerCalls.Load(), tt.Texts())
	}
	mu.Lock()
	ansLen := len(gotAnswerReq.Answers)
	mu.Unlock()
	if ansLen != 1 {
		t.Fatalf("expected 1 submitted answer, got %d", ansLen)
	}

	// 3. Completing all 4 todo items auto-collapses to "已完成全部 4 个步骤 ⌄", and clicking expands back.
	sh.App.UpdateTodoItemsLocal("bot-q", "m-q", []protocol.TodoItemDTO{
		{ID: "t1", Title: "扫描项目结构", Status: protocol.TodoStatusCompleted},
		{ID: "t2", Title: "整理配置项", Status: protocol.TodoStatusCompleted},
		{ID: "t3", Title: "等待用户确认", Status: protocol.TodoStatusCompleted},
		{ID: "t4", Title: "生成报告", Status: protocol.TodoStatusCompleted},
	})
	tt.Advance(60 * time.Millisecond)
	if !tt.HasText("已完成全部 4 个步骤 ⌄") {
		t.Fatalf("expected auto-collapsed completed todo pill, texts=%v", tt.Texts())
	}
	if err := tt.Click("展开已完成任务步骤"); err != nil {
		t.Fatalf("click to expand completed todo: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("4 / 4") || !tt.HasText("收起 ⌃") {
		t.Fatalf("expected expanded completed todo list with 4 / 4 and 收起 ⌃, texts=%v", tt.Texts())
	}

	assertV24BZeroReactiveDiag(t, tt, "AskUserQuestionTodoAndStopped")
}

func TestHeadlessV24B_ExecutingApprovalLiveProgressRender(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u-prog", Nickname: "Zane", Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-prog", UserID: "u-prog", Name: "Fairy", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-prog")

	msg := protocol.MessageDTO{
		ID:        "m-prog",
		BotID:     "bot-prog",
		Seq:       1,
		Role:      protocol.MessageRoleAssistant,
		Content:   "正在执行本机操作",
		Status:    protocol.MessageStatusAwaitingApproval,
		CreatedAt: now,
		Approvals: []protocol.ToolApprovalDTO{{
			ID:         "ap-exec-1",
			BotID:      "bot-prog",
			MessageID:  "m-prog",
			SourceKey:  "client:local",
			ToolName:   "open_resource",
			HumanTitle: "打开本地文件",
			RiskLevel:  protocol.ToolApprovalRiskWrite,
			Status:     protocol.ToolApprovalExecuting,
			CreatedAt:  now,
			ExpiresAt:  now.Add(10 * time.Minute),
		}},
	}
	sh.App.Messages.Set([]protocol.MessageDTO{msg})
	sh.App.BotState("bot-prog").Messages.Set([]protocol.MessageDTO{msg})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1200, 900)
	tt.Advance(60 * time.Millisecond)

	if !tt.HasText("正在执行…") {
		t.Fatalf("expected default executing text before progress arrives, texts=%v", tt.Texts())
	}

	sh.App.SetApprovalProgressLocal(protocol.ApprovalProgressEventData{
		BotID:      "bot-prog",
		MessageID:  "m-prog",
		ApprovalID: "ap-exec-1",
		Status:     "running",
		Message:    "正在打开目标文档…",
		OutputTail: "resolving Projects (2)/report.txt",
	})
	tt.Advance(60 * time.Millisecond)

	if !tt.HasText("正在打开目标文档…") || !tt.HasText("resolving Projects (2)/report.txt") {
		t.Fatalf("expected live executing approval progress & output tail rendered, texts=%v", tt.Texts())
	}
	assertV24BZeroReactiveDiag(t, tt, "ExecutingApprovalLiveProgress")
}
