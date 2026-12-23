package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func strPtr(s string) *string { return &s }

func newTestShell(t *testing.T) *ShellUI {
	t.Helper()
	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "ui_test.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	secrets := model.NewMemorySecretStore()
	client := model.NewClient("http://127.0.0.1:1", "dev-test", secrets, nil)
	app := model.NewAppState(st, client, secrets)
	t.Cleanup(func() { app.Shutdown() })
	return NewShellUI(app)
}

func TestHeadlessAuthLoginRegisterAndPendingGate(t *testing.T) {
	sh := newTestShell(t)
	tt := ui.NewTester(func() { renderRootView(sh) }, 1200, 800)

	if !tt.HasText("登录 Fairy") {
		t.Fatalf("expected login button on initial GateLogin, texts=%v", tt.Texts())
	}

	// Switch to open registration mode -> MUST NOT have email/SMS verification code UI
	if err := tt.Click("开放注册"); err != nil {
		t.Fatalf("click 开放注册: %v", err)
	}
	if !tt.HasText("提交注册申请") || !tt.HasText("无需邮箱验证码") {
		t.Fatalf("expected open registration form without email verification, texts=%v", tt.Texts())
	}
	if tt.HasText("获取验证码") || tt.HasText("短信验证码") {
		t.Fatalf("registration form must not contain email/SMS verification UI")
	}

	// Transition to GatePending -> blocks all chat/bot UI
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-pending",
		Email:    "pending@fairy.test",
		Nickname: "Waiter",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusPending,
	})
	sh.App.Gate.Set(model.GatePending)
	tt.Frame()

	if !tt.HasText("待管理员审核") || !tt.HasText("刷新审核状态") {
		t.Fatalf("expected pending approval gate UI, texts=%v", tt.Texts())
	}
	if tt.HasText("新建 Bot") || tt.HasText("设置与用量") {
		t.Fatalf("pending user must not see main chat shell")
	}

	// Transition to GateDisabled
	sh.App.Gate.Set(model.GateDisabled)
	tt.Frame()
	if !tt.HasText("账号已被停用") || !tt.HasText("返回登录") {
		t.Fatalf("expected disabled gate UI, texts=%v", tt.Texts())
	}
}

func TestHeadlessMainWindowContinuousChatRecallMemoryAndQuote(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-normal",
		Email:    "alice@fairy.test",
		Nickname: "Alice",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Models.Set([]protocol.ModelDTO{
		{ID: "m1", DisplayName: "Claude Sonnet 4", IsDefault: true, IsEnabled: true},
	})
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-normal", Name: "Fairy", Bio: "你的个人贴心助手", ModelID: strPtr("m1"), AutoMemoryEnabled: true, IsPinned: true, IsDefault: true, UnreadCount: 3, LastMessagePreview: "上次聊到了东京行程", LastMessageAt: &now},
		{ID: "bot-2", UserID: "u-normal", Name: "Go 架构师", Bio: "专注高并发与纯 Go", ModelID: strPtr("m1"), AutoMemoryEnabled: true, LastMessagePreview: "正在分析锁竞争", LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-1")
	sh.App.StreamingBotIDs.Set(map[string]bool{"bot-2": true})
	sh.App.RetryableMsgIDs.Set(map[string]bool{"m-u2": true})
	sh.App.Messages.Set([]protocol.MessageDTO{
		{
			ID:        "m-u1",
			BotID:     "bot-1",
			Seq:       1,
			Role:      protocol.MessageRoleUser,
			Content:   "我下个月要去东京出差",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now.Add(-10 * time.Minute),
		},
		{
			ID:      "m-a1",
			BotID:   "bot-1",
			Seq:     2,
			Role:    protocol.MessageRoleAssistant,
			Content: "好的，已记住你下个月的东京出差计划。",
			Status:  protocol.MessageStatusCompleted,
			RecallMeta: &protocol.RecallMetaDTO{
				Summary:             "已召回 1 条冷记忆 · 1 段历史对话",
				ColdMemoryCount:     1,
				HistorySegmentCount: 1,
			},
			MemoryEvents: []protocol.MemoryEventDTO{
				{
					Action:     protocol.MemoryActionCreate,
					Scope:      protocol.MemoryScopeGlobal,
					MemoryID:   strPtr("mem-tokyo"),
					RevisionID: "rev-tokyo",
					Summary:    "用户下个月去东京出差",
					CanRevert:  true,
				},
			},
			CreatedAt: now.Add(-9 * time.Minute),
		},
		{
			ID:               "m-u2",
			BotID:            "bot-1",
			Seq:              3,
			Role:             protocol.MessageRoleUser,
			Content:          "帮我推荐品川附近的酒店",
			Status:           protocol.MessageStatusCompleted,
			ReplyToMessageID: strPtr("m-u1"),
			ReplyToPreview: &protocol.QuoteReplyPreviewDTO{
				MessageID: "m-u1",
				Seq:       1,
				Role:      protocol.MessageRoleUser,
				Snippet:   "我下个月要去东京出差",
			},
			CreatedAt: now.Add(-1 * time.Minute),
		},
	})

	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)

	// 1. Sidebar & continuous chat assertions
	if !tt.HasText("Fairy") || !tt.HasText("Go 架构师") {
		t.Fatalf("expected both bots in sidebar, texts=%v", tt.Texts())
	}
	if !tt.HasText("我下个月要去东京出差") || !tt.HasText("帮我推荐品川附近的酒店") {
		t.Fatalf("expected continuous timeline messages")
	}
	// Strictly NO "New Session / History Sessions" UI!
	for _, forbidden := range []string{"新建会话", "新会话", "历史会话", "切换会话"} {
		if tt.HasText(forbidden) {
			t.Fatalf("continuous chat must NEVER render session UI %q", forbidden)
		}
	}
	// Strictly NO Admin button for normal RoleUser!
	if tt.HasText("管理员后台") {
		t.Fatalf("normal user must NEVER see 管理员后台 entry")
	}

	// 2. Recall indicator, Memory light banner + One-Click Revert, Quote preview, Retry & Regenerate
	if !tt.HasText("已召回 1 条冷记忆") {
		t.Fatalf("expected collapsible recall_meta indicator")
	}
	if !tt.HasText("用户下个月去东京出差") || !tt.HasText("一键撤销") {
		t.Fatalf("expected memory_event light banner with 一键撤销")
	}
	if !tt.HasText("引用 我 (#1)") {
		t.Fatalf("expected quote reply preview badge on m-u2")
	}
	if !tt.HasText("重试") {
		t.Fatalf("expected 重试 button on retryable user message m-u2")
	}
	if !tt.HasText("重新生成") {
		t.Fatalf("expected 重新生成 button on latest assistant message m-a1")
	}

	// 3. Clicking 引用回复 sets QuoteTarget and displays composer quote preview strip
	if err := tt.Click("引用回复"); err != nil {
		t.Fatalf("click 引用回复: %v", err)
	}
	if !tt.HasText("正在引用") || !tt.HasText("取消引用") {
		t.Fatalf("expected quote preview strip in composer after clicking 引用回复, texts=%v", tt.Texts())
	}
	if err := tt.Click("取消引用"); err != nil {
		t.Fatalf("click 取消引用: %v", err)
	}
	if tt.HasText("正在引用") {
		t.Fatalf("expected quote preview strip dismissed after 取消引用")
	}
}

func TestHeadlessMemoryPanelBudgetSoftBufferAnd409Conflict(t *testing.T) {
	sh := newTestShell(t)
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u1",
		Email:    "u1@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u1", Name: "Fairy", AutoMemoryEnabled: true, IsDefault: true},
	})
	sh.App.SelectedBotID.Set("bot-1")
	sh.App.BotMemory.Budget.Set(protocol.MemoryBudgetDTO{
		UsedTokens:        2750,
		MaxTokens:         2500,
		SoftMaxTokens:     3000,
		UsedCount:         105,
		MaxCount:          100,
		SoftMaxCount:      120,
		UsageRatio:        1.1,
		Warning:           true,
		InSoftBuffer:      true,
		AutoExtractPaused: true,
	})
	sh.App.BotMemory.Memories.Set([]protocol.MemoryDTO{
		{ID: "mem-1", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Tier: protocol.MemoryTierHot, Source: protocol.MemorySourceManual, Content: "偏好使用简洁的 Go 代码风格", IsPinned: true, Version: 2},
	})

	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)

	// Soft-buffer red banner + memory item rendered in Inspector
	if !tt.HasText("2750 / 2500 tokens") || !tt.HasText("热记忆已超预算，已暂停后台自动学习，请精简或取消部分置顶后恢复") {
		t.Fatalf("expected soft-buffer capacity warning in Bot Inspector, texts=%v", tt.Texts())
	}
	if !tt.HasText("偏好使用简洁的 Go 代码风格") {
		t.Fatalf("expected bot memory item rendered in Inspector")
	}

	// Trigger 409 Optimistic Lock Conflict -> preserves draft & displays side-by-side comparison
	sh.App.MemoryConflict.Set(&model.MemoryConflictDraft{
		MemoryID:     "mem-1",
		Scope:        protocol.MemoryScopeBot,
		BotID:        strPtr("bot-1"),
		DraftContent: "我精心编辑的新草稿内容",
		ServerLatest: protocol.MemoryDTO{
			ID:      "mem-1",
			Scope:   protocol.MemoryScopeBot,
			Content: "手机端刚刚修改的 v4 版本",
			Version: 4,
		},
	})
	tt.Frame()

	for _, want := range []string{
		"记忆保存冲突（409 版本冲突）",
		"我精心编辑的新草稿内容",
		"服务端最新版本 (v4)",
		"手机端刚刚修改的 v4 版本",
		"基于 v4 覆盖提交我的草稿",
	} {
		if !tt.HasText(want) {
			t.Fatalf("409 conflict modal missing %q, texts=%v", want, tt.Texts())
		}
	}
}

func TestHeadlessSettingsUsageAndAdminRBAC(t *testing.T) {
	sh := newTestShell(t)
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-owner",
		Email:    "owner@fairy.test",
		Nickname: "Owner",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-owner", Name: "Fairy", IsDefault: true},
	})
	sh.App.SelectedBotID.Set("bot-1")
	sh.App.MyUsage.Set(&protocol.UserUsageResponse{
		USDToCNYRate: 7.2,
		Today: protocol.UsagePeriodSummary{
			Total: protocol.TokenUsageSummary{RequestCount: 5, InputTokens: 2000, CacheReadTokens: 8000, OutputTokens: 1000, CacheHitRate: 0.8, CostUSDMicros: 250000, CostCNYMicros: 1800000},
		},
		ThisMonth: protocol.UsagePeriodSummary{
			Total:      protocol.TokenUsageSummary{RequestCount: 42, InputTokens: 20000, CacheReadTokens: 80000, OutputTokens: 10000, CacheHitRate: 0.8, CostUSDMicros: 1500000, CostCNYMicros: 10800000},
			ChatMain:   protocol.TokenUsageSummary{CostUSDMicros: 1200000, CostCNYMicros: 8640000},
			Background: protocol.TokenUsageSummary{CostUSDMicros: 300000, CostCNYMicros: 2160000},
			ByBot: []protocol.BotUsageSummary{
				{BotID: strPtr("bot-1"), BotName: "Fairy", Summary: protocol.TokenUsageSummary{RequestCount: 42, CostUSDMicros: 1500000, CostCNYMicros: 10800000, CacheHitRate: 0.8}},
			},
		},
		AllTime: protocol.UsagePeriodSummary{
			Total: protocol.TokenUsageSummary{RequestCount: 100, CostUSDMicros: 3000000, CostCNYMicros: 21600000},
		},
	})
	sh.App.AdminUsers.Set([]protocol.UserDTO{
		{ID: "u-p1", Email: "newfriend@fairy.test", Nickname: "NewFriend", SignupNote: "Hi I am Alice's friend", Role: protocol.RoleUser, Status: protocol.UserStatusPending},
	})
	sh.App.AdminModels.Set([]protocol.AdminModelDTO{
		{ModelDTO: protocol.ModelDTO{ID: "m1", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4", DisplayName: "Claude Sonnet 4", IsDefault: true, IsEnabled: true, PriceInputMicros: 3000000, PriceOutputMicros: 15000000}, APIKeyRef: "ANTHROPIC_API_KEY"},
	})
	sh.App.AdminUsage.Set(&protocol.AdminUsageResponse{
		USDToCNYRate: 7.2,
		Total:        protocol.TokenUsageSummary{RequestCount: 120, CostUSDMicros: 4500000, CostCNYMicros: 32400000, CacheHitRate: 0.75},
		ByCallGroup: []protocol.AdminCallGroupUsageRow{
			{Group: protocol.CallGroupChat, Summary: protocol.TokenUsageSummary{CostUSDMicros: 3800000}},
			{Group: protocol.CallGroupBackgroundMemory, Summary: protocol.TokenUsageSummary{CostUSDMicros: 700000}},
		},
		ByUser:  []protocol.AdminUserUsageRow{{UserID: "u-owner", Nickname: "Owner", Email: "owner@fairy.test", Summary: protocol.TokenUsageSummary{RequestCount: 120, CostUSDMicros: 4500000, CostCNYMicros: 32400000}}},
		ByModel: []protocol.AdminModelUsageRow{{Provider: "anthropic", ModelName: "claude-sonnet-4", Summary: protocol.TokenUsageSummary{RequestCount: 120, CostUSDMicros: 4500000, CostCNYMicros: 32400000}}},
	})

	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)

	// Owner sees 管理员后台 entry
	if !tt.HasText("管理员后台") {
		t.Fatalf("owner must see 管理员后台 entry")
	}

	// Open Settings -> Personal Usage tab
	sh.SettingsTab.Set(2)
	sh.ActiveRoute.Set(RouteSettings)
	tt.Frame()
	if !tt.HasText("$1.50") || !tt.HasText("对话主费用 vs 后台记忆费用") || !tt.HasText("按 Bot 费用分布") {
		t.Fatalf("expected personal usage charts and USD/CNY summary, texts=%v", tt.Texts())
	}

	// Open Admin Dashboard -> Users tab
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(0)
	tt.Frame()
	if !tt.HasText("NewFriend") || !tt.HasText("通过审核") || !tt.HasText("Hi I am Alice's friend") {
		t.Fatalf("expected pending user approval controls in Admin view, texts=%v", tt.Texts())
	}

	// Switch Admin Dashboard -> Models tab
	sh.AdminTab.Set(1)
	tt.Frame()
	if !tt.HasText("Claude Sonnet 4") || !tt.HasText("ANTHROPIC_API_KEY") {
		t.Fatalf("expected platform model pricing row in Admin view, texts=%v", tt.Texts())
	}

	// Switch Admin Dashboard -> Global Usage tab
	sh.AdminTab.Set(3)
	tt.Frame()
	if !tt.HasText("$4.50") || !tt.HasText("按用户费用排行") || !tt.HasText("按模型费用分布") {
		t.Fatalf("expected admin global usage analytics, texts=%v", tt.Texts())
	}
	// Verify no webview / JS leakage
	for _, txt := range tt.Texts() {
		if strings.Contains(strings.ToLower(txt), "webview") {
			t.Fatalf("unexpected webview reference in UI: %q", txt)
		}
	}
}

func TestHeadlessBotSelectionReactivityAndUnreadNoRebuild(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u1",
		Email:    "u1@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)

	// Mount BEFORE Bots load -> initially shows empty state
	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)
	if !tt.HasText("选择或新建一个 Bot 开始对话") || !tt.HasText("未选择 Bot") {
		t.Fatalf("expected initial empty bot state before bootstrap, texts=%v", tt.Texts())
	}

	// Simulate first login bootstrap populating Fairy & Go 架构师 + selecting Fairy
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-fairy", UserID: "u1", Name: "Fairy", Bio: "默认贴心助手", AutoMemoryEnabled: true, IsDefault: true, LastMessageAt: &now},
		{ID: "bot-go", UserID: "u1", Name: "Go 架构师", Bio: "专注高并发", AutoMemoryEnabled: true, LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-fairy")
	tt.Frame()

	if !tt.HasText("与 Fairy 的连续对话") || !tt.HasText("Bot 专属记忆") {
		t.Fatalf("expected Fairy chat & inspector auto-mounted after first login, texts=%v", tt.Texts())
	}

	// Open "+ 新增" memory dialog in Inspector, then flood Bots with unread updates -> dialog MUST stay open!
	if err := tt.Click("+ 新增"); err != nil {
		t.Fatalf("click + 新增: %v", err)
	}
	if !tt.HasText("新增记忆 · Bot 专属记忆") {
		t.Fatalf("expected create memory dialog open, texts=%v", tt.Texts())
	}
	for i := int64(1); i <= 5; i++ {
		sh.App.Bots.Set([]protocol.BotDTO{
			{ID: "bot-fairy", UserID: "u1", Name: "Fairy", Bio: "默认贴心助手", AutoMemoryEnabled: true, IsDefault: true, UnreadCount: i, LastMessageAt: &now},
			{ID: "bot-go", UserID: "u1", Name: "Go 架构师", Bio: "专注高并发", AutoMemoryEnabled: true, UnreadCount: i * 2, LastMessageAt: &now},
		})
		tt.Frame()
	}
	if !tt.HasText("新增记忆 · Bot 专属记忆") {
		t.Fatalf("background Bots unread updates must NOT tear down open memory dialog, texts=%v", tt.Texts())
	}
	_ = tt.Click("取消")

	// Switch SelectedBotID to bot-go -> chat area & inspector switch reactively!
	sh.App.SelectedBotID.Set("bot-go")
	tt.Frame()
	if !tt.HasText("与 Go 架构师 的连续对话") || !tt.HasText("专注高并发") {
		t.Fatalf("expected chat & inspector switched to Go 架构师, texts=%v", tt.Texts())
	}
}

func TestHeadlessMessageCopyButtonAndToast(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	sh.App.SelectedBotID.Set("bot-1")
	sh.App.Messages.Set([]protocol.MessageDTO{
		{ID: "m1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "请帮我总结今天的会议纪要", Status: protocol.MessageStatusCompleted, CreatedAt: now},
	})

	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)
	if !tt.HasText("复制") {
		t.Fatalf("expected explicit 复制 button on message bubble, texts=%v", tt.Texts())
	}
	if err := tt.Click("复制"); err != nil {
		t.Fatalf("click 复制: %v", err)
	}
	if got := tt.Clipboard(); got != "请帮我总结今天的会议纪要" {
		t.Fatalf("expected clipboard text copied, got %q", got)
	}
	if !tt.HasText("已复制") {
		t.Fatalf("expected copy confirmation toast, texts=%v", tt.Texts())
	}
}

func TestHeadlessMemoryLimitsInlineErrorsAndEditable409Merge(t *testing.T) {
	var createCalls atomic.Int32
	var mu sync.Mutex
	var patchVersion int
	var patchContent string
	var return422 atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
			createCalls.Add(1)
			if return422.Load() {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrMemoryBudgetExceeded, "hot memory full", nil))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(protocol.OK(model.CreateMemoryResponse{
				Memory: protocol.MemoryDTO{ID: "m-ok", Scope: protocol.MemoryScopeBot, Content: "ok", Version: 1},
			}))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/memories/mem-1":
			var req protocol.UpdateMemoryRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			patchVersion = req.Version
			if req.Content != nil {
				patchContent = *req.Content
			}
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.MemoryDTO{
				ID: "mem-1", Scope: protocol.MemoryScopeBot, Content: patchContent, Version: req.Version + 1,
			}))
		default:
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "mem_ui.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-test", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	app.SelectedBotID.Set("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	// 1. Test 422 budget exceeded inline error inside Create Memory dialog (visible, NOT blocked by backdrop!)
	return422.Store(true)
	if err := tt.Click("+ 新增"); err != nil {
		t.Fatalf("click + 新增: %v", err)
	}
	if !tt.HasText("0 / 1000") {
		t.Fatalf("expected live char counter 0 / 1000, texts=%v", tt.Texts())
	}
	if err := tt.Focus("记忆内容"); err != nil {
		t.Fatalf("focus 记忆内容: %v", err)
	}
	tt.Type("一条短记忆触发422")
	tt.Frame()
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 for 422: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("热记忆容量已满") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("热记忆容量已满") || !tt.HasText("新增记忆 · Bot 专属记忆") {
		t.Fatalf("expected inline 422 error inside open create memory dialog, texts=%v", tt.Texts())
	}

	// 2. Type >400 chars -> live soft warning appears; then >1000 chars -> hard interception with 0 extra HTTP calls!
	beforeCalls := createCalls.Load()
	if err := tt.Focus("记忆内容"); err != nil {
		t.Fatalf("focus 记忆内容: %v", err)
	}
	tt.Type(strings.Repeat("记", 405))
	tt.Frame()
	if !tt.HasText("当前内容已超过 400 字") {
		t.Fatalf("expected >400 char soft warning, texts=%v", tt.Texts())
	}
	tt.Type(strings.Repeat("超", 600))
	tt.Frame()
	if !tt.HasText("已超出 1,000 字符上限") {
		t.Fatalf("expected >1000 char hard error, texts=%v", tt.Texts())
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存: %v", err)
	}
	time.Sleep(40 * time.Millisecond)
	tt.Frame()
	if createCalls.Load() != beforeCalls {
		t.Fatalf("expected >1000 char submission intercepted client-side, got extra HTTP calls")
	}
	if !tt.HasText("单条记忆不能超过 1,000 字符") {
		t.Fatalf("expected inline >1000 error inside dialog, texts=%v", tt.Texts())
	}
	_ = tt.Click("取消")

	// 3. Test 409 Conflict Dialog editable TextArea merge & submission with latest version (v4)
	app.MemoryConflict.Set(&model.MemoryConflictDraft{
		MemoryID:     "mem-1",
		Scope:        protocol.MemoryScopeBot,
		BotID:        strPtr("bot-1"),
		DraftContent: "本地草稿",
		ServerLatest: protocol.MemoryDTO{
			ID:      "mem-1",
			Scope:   protocol.MemoryScopeBot,
			BotID:   strPtr("bot-1"),
			Content: "服务端补充",
			Version: 4,
		},
	})
	tt.Frame()

	if err := tt.Click("追加到草稿"); err != nil {
		t.Fatalf("click 追加到草稿: %v", err)
	}
	if err := tt.Focus("合并后的记忆内容"); err != nil {
		t.Fatalf("focus editable conflict TextArea: %v", err)
	}
	tt.Type(" + 手动合并")
	tt.Frame()

	if err := tt.Click("基于 v4 覆盖提交我的草稿"); err != nil {
		t.Fatalf("click submit merged conflict: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		v := patchVersion
		mu.Unlock()
		if v == 4 && app.MemoryConflict.Peek() == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	gotV, gotC := patchVersion, patchContent
	mu.Unlock()
	if gotV != 4 || !strings.Contains(gotC, "本地草稿") || !strings.Contains(gotC, "服务端补充") || !strings.Contains(gotC, "手动合并") {
		t.Fatalf("expected editable 409 merged submission with v4, got v=%d content=%q", gotV, gotC)
	}
}

func TestHeadlessAdminEmbeddingSectionModelEditSettingsHydrationRejectedAndUsageFilter(t *testing.T) {
	var mu sync.Mutex
	var restoredUserID string
	var embPutReq model.UpdateAdminEmbeddingConfigRequest
	var embPutCalled atomic.Bool
	var usageQuery string

	seededModels := []protocol.AdminModelDTO{
		{ModelDTO: protocol.ModelDTO{ID: "m-chat", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4", DisplayName: "Claude Sonnet 4", IsDefault: true, IsEnabled: true, PriceInputMicros: 3000000}, APIKeyRef: "ANTHROPIC_API_KEY"},
		{ModelDTO: protocol.ModelDTO{ID: "m-emb-legacy", Provider: protocol.ProviderEmbedding, ProviderModelID: "text-embedding-3-small", DisplayName: "Legacy Embedding Hidden", IsEnabled: true}},
	}
	seededEmb := model.AdminEmbeddingConfigDTO{
		Provider:         "openai_compat",
		BaseURL:          "https://api.openai.com/v1",
		ProviderModelID:  "text-embedding-3-small",
		DisplayName:      "OpenAI Embedding",
		APIKeyMasked:     "sk-****abcd",
		HasAPIKey:        true,
		Dimensions:       1536,
		PriceInputMicros: 130000,
		Enabled:          true,
	}
	seededSettings := protocol.SystemSettingsDTO{
		USDToCNYRate: 7.35,
		MemoryBudget: protocol.MemoryBudgetConfig{HotMaxTokens: 3200, HotMaxCount: 120, SoftBufferRatio: 0.25},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/users":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminListUsersResponse{
				Users: []protocol.UserDTO{{ID: "u-rej", Email: "rej@fairy.test", Nickname: "RejectedGuy", Role: protocol.RoleUser, Status: protocol.UserStatusActive}},
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/users/u-rej/restore":
			mu.Lock()
			restoredUserID = "u-rej"
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.UserDTO{ID: "u-rej", Status: protocol.UserStatusActive}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/models":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminListModelsResponse{Models: seededModels}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/settings":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(seededSettings))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/embedding-config":
			mu.Lock()
			cfg := seededEmb
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(cfg))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/embedding-config":
			var req model.UpdateAdminEmbeddingConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			embPutReq = req
			seededEmb.Provider = req.Provider
			seededEmb.BaseURL = req.BaseURL
			seededEmb.ProviderModelID = req.ProviderModelID
			seededEmb.DisplayName = req.DisplayName
			seededEmb.Dimensions = req.Dimensions
			seededEmb.PriceInputMicros = req.PriceInputMicros
			seededEmb.Enabled = req.Enabled
			cfg := seededEmb
			mu.Unlock()
			embPutCalled.Store(true)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(cfg))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/usage":
			mu.Lock()
			if r.URL.RawQuery != "" {
				usageQuery = r.URL.RawQuery
			}
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminUsageResponse{
				USDToCNYRate: 7.35,
				Total:        protocol.TokenUsageSummary{RequestCount: 3, CostUSDMicros: 500000, CostCNYMicros: 3675000},
			}))
		default:
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "admin_ui.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-test", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	// First check GateRejected clear copy (PM #1)
	app.Gate.Set(model.GateRejected)
	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 960)
	if !tt.HasText("注册申请未通过") || !tt.HasText("如需开通，请联系管理员") {
		t.Fatalf("expected clear GateRejected copy, texts=%v", tt.Texts())
	}

	// Switch to Owner in Admin Dashboard
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	app.AdminUsers.Set([]protocol.UserDTO{
		{ID: "u-rej", Email: "rej@fairy.test", Nickname: "RejectedGuy", Role: protocol.RoleUser, Status: protocol.UserStatusRejected},
	})
	app.AdminModels.Set(seededModels)
	embCopy := seededEmb
	app.AdminEmbeddingConfig.Set(&embCopy)
	stCopy := seededSettings
	app.AdminSettings.Set(&stCopy)
	app.AdminUsage.Set(&protocol.AdminUsageResponse{
		USDToCNYRate: 7.35,
		Total:        protocol.TokenUsageSummary{RequestCount: 10, CostUSDMicros: 1000000, CostCNYMicros: 7350000},
	})
	app.Gate.Set(model.GateReady)
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(0)
	tt.Frame()

	// PM #1: rejected user shows "恢复通过" button calling restore API
	if !tt.HasText("RejectedGuy") || !tt.HasText("恢复通过") {
		t.Fatalf("expected 恢复通过 button for rejected user, texts=%v", tt.Texts())
	}
	if err := tt.Click("恢复通过"); err != nil {
		t.Fatalf("click 恢复通过: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		rid := restoredUserID
		mu.Unlock()
		if rid == "u-rej" && len(app.AdminUsers.Peek()) == 1 && app.AdminUsers.Peek()[0].Status == protocol.UserStatusActive {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	rid := restoredUserID
	mu.Unlock()
	if rid != "u-rej" {
		t.Fatalf("expected restore API called for u-rej, got %q", rid)
	}

	// PM #5 & P1-11b: Models tab -> 2 sections (Chat excludes ProviderEmbedding + has 编辑; Embedding section with switch warning)
	sh.AdminTab.Set(1)
	tt.Frame()
	if !tt.HasText("① 对话模型列表") || !tt.HasText("② 全局向量检索模型（Embedding）") {
		t.Fatalf("expected two distinct sections in Admin Models tab, texts=%v", tt.Texts())
	}
	if tt.HasText("Legacy Embedding Hidden") {
		t.Fatalf("chat models list MUST NOT display embedding models")
	}
	if !tt.HasText("编辑") || !tt.HasText("sk-****abcd") {
		t.Fatalf("expected 编辑 button on chat model and masked embedding key, texts=%v", tt.Texts())
	}
	// Clicking 编辑 opens Edit Model Dialog
	if err := tt.Click("编辑"); err != nil {
		t.Fatalf("click 编辑 model: %v", err)
	}
	if !tt.HasText("编辑对话模型") || !tt.HasText("保存模型修改") {
		t.Fatalf("expected edit chat model dialog, texts=%v", tt.Texts())
	}
	_ = tt.Click("取消")

	// Modify embedding model name -> live switch warning appears + confirmation dialog on save
	if err := tt.Focus("向量模型名"); err != nil {
		t.Fatalf("focus 向量模型名: %v", err)
	}
	tt.Type("-v2")
	tt.Frame()
	if !tt.HasText("切换向量模型可能影响已有历史记忆与对话的向量检索匹配度") {
		t.Fatalf("expected embedding switch warning banner, texts=%v", tt.Texts())
	}
	if err := tt.Click("保存向量模型配置"); err != nil {
		t.Fatalf("click 保存向量模型配置: %v", err)
	}
	if !tt.HasText("确认切换全局向量检索模型？") {
		t.Fatalf("expected embedding switch confirmation dialog, texts=%v", tt.Texts())
	}
	if err := tt.Click("确认保存"); err != nil {
		t.Fatalf("click 确认保存: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if embPutCalled.Load() && tt.HasText("向量检索模型配置已更新") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !embPutCalled.Load() {
		t.Fatalf("expected PUT /v1/admin/embedding-config to be called")
	}
	mu.Lock()
	gotEmb := embPutReq
	mu.Unlock()
	if !strings.HasSuffix(gotEmb.ProviderModelID, "-v2") || gotEmb.APIKey != "" {
		t.Fatalf("unexpected embedding PUT payload: %+v", gotEmb)
	}

	// P1-11c: System Settings tab mounts with real preloaded values (7.3500 / 3200), NOT hardcoded 7.2
	sh.AdminTab.Set(2)
	tt.Frame()
	if !tt.HasText("7.3500") || !tt.HasText("3200") {
		t.Fatalf("expected Admin Settings hydrated on mount from AdminSettings.Peek(), texts=%v", tt.Texts())
	}
	if tt.HasText("全局向量检索模型") {
		t.Fatalf("Embedding config must live in Models tab, NOT System Settings tab")
	}

	// P2-6: Global Usage tab has from/to date range inputs & 查询 button
	sh.AdminTab.Set(3)
	tt.Frame()
	if !tt.HasText("开始日期 (from)") || !tt.HasText("结束日期 (to)") || !tt.HasText("查询") {
		t.Fatalf("expected from/to date filter controls on Admin Usage tab, texts=%v", tt.Texts())
	}
	if err := tt.Focus("开始日期 (from)"); err != nil {
		t.Fatalf("focus from input: %v", err)
	}
	tt.Type("2026-02-01")
	if err := tt.Focus("结束日期 (to)"); err != nil {
		t.Fatalf("focus to input: %v", err)
	}
	tt.Type("2026-02-28")
	if err := tt.Click("查询"); err != nil {
		t.Fatalf("click 查询: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		q := usageQuery
		mu.Unlock()
		if q != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	gotQ := usageQuery
	mu.Unlock()
	if !strings.Contains(gotQ, "from=2026-02-01") || !strings.Contains(gotQ, "to=2026-02-28") {
		t.Fatalf("expected /v1/admin/usage queried with from/to range, got %q", gotQ)
	}
}
