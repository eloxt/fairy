package main

import (
	"path/filepath"
	"strings"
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
	if !tt.HasText("2750 / 2500 tokens") || !tt.HasText("已超出常规上限进入软缓冲区间") {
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
