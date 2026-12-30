package main

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func strPtr(s string) *string { return &s }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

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

	if !tt.HasText("登录 Fairy") || !tt.HasText("去注册") || !tt.HasText("使用重置口令") {
		t.Fatalf("expected V4.7 zero-tab standalone login view on initial GateLogin, texts=%v", tt.Texts())
	}

	// Switch to standalone open registration view -> MUST NOT have email/SMS verification code UI
	if err := tt.Click("去注册"); err != nil {
		t.Fatalf("click 去注册: %v", err)
	}
	if !tt.HasText("创建账号") || !tt.HasText("提交注册") || !tt.HasText("返回登录") {
		t.Fatalf("expected V4.7 standalone open registration form without email verification, texts=%v", tt.Texts())
	}
	if tt.HasText("获取验证码") || tt.HasText("短信验证码") || tt.HasText("邮箱验证码") {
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

	if !tt.HasText("等待管理员审核") || !tt.HasText("刷新状态") {
		t.Fatalf("expected pending approval gate UI, texts=%v", tt.Texts())
	}
	if tt.HasText("新建助手") || tt.HasText("管理后台") {
		t.Fatalf("pending user must not see main chat shell")
	}

	// Transition to GateDisabled
	sh.App.Gate.Set(model.GateDisabled)
	tt.Frame()
	if !tt.HasText("账号已停用") || !tt.HasText("返回登录") {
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
		{ID: "bot-1", UserID: "u-normal", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsPinned: true, IsDefault: true, UnreadCount: 3, LastMessagePreview: "上次聊到了东京行程", LastMessageAt: &now},
		{ID: "bot-2", UserID: "u-normal", Name: "Go 架构师", AvatarIcon: "terminal", AvatarColor: "sky", LastMessagePreview: "正在分析锁竞争", LastMessageAt: &now},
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
	if tt.HasText("管理后台") || tt.HasText("管理员后台") {
		t.Fatalf("normal user must NEVER see 管理后台 entry")
	}
	// V3 de-noising: zero decorative badges on header/memory
	if tt.HasText("自动记忆中") || tt.HasText("你的个人贴心助手") {
		t.Fatalf("V3 chat header must not render decorative auto-memory badge or bio subtitle")
	}

	// 2. V4.3 Completely Silent Timeline: NO recall tags, NO memory banners; Quote preview & Retry preserved
	for _, forbidden := range []string{"已召回 1 条冷记忆", "条上下文", "用户下个月去东京出差", "已记住「", "已遗忘「", "查看", "撤销"} {
		if tt.HasText(forbidden) {
			t.Fatalf("V4.3 silent timeline must NOT render %q, texts=%v", forbidden, tt.Texts())
		}
	}
	if !tt.HasText("引用 我 (#1)") {
		t.Fatalf("expected quote reply preview badge on m-u2")
	}
	if !tt.HasText("重试") {
		t.Fatalf("expected 重试 button on retryable user message m-u2")
	}
	if tt.HasText("重新生成") {
		t.Fatalf("V4.2 must NOT render 重新生成 button on assistant messages")
	}

	// 3. Clicking 引用 sets QuoteTarget and displays composer quote preview strip (with 180ms s.Collapse expand)
	if err := tt.Click("引用"); err != nil {
		t.Fatalf("click 引用: %v", err)
	}
	tt.Advance(220 * time.Millisecond)
	if !tt.HasText("正在引用") || !tt.HasText("取消引用") {
		t.Fatalf("expected quote preview strip in composer after clicking 引用, texts=%v", tt.Texts())
	}
	if err := tt.Click("取消引用"); err != nil {
		t.Fatalf("click 取消引用: %v", err)
	}
	if tt.HasText("取消引用") {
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
		{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true},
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

	sh.InspectorOpen.Set(true)
	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)

	// V2.16: Memory capacity bar & capacity warning banners are completely removed; memory item & 已置顶 remain.
	if tt.HasText("记忆已满") || tt.HasText("记忆快满了") || tt.HasText("记忆容量") || tt.HasText("tokens") || tt.HasText("2750 / 2500") || tt.HasText("软缓冲") {
		t.Fatalf("V2.16 must NOT show capacity bar/warning/tokens in Bot Inspector, texts=%v", tt.Texts())
	}
	if !tt.HasText("偏好使用简洁的 Go 代码风格") || !tt.HasText("已置顶") {
		t.Fatalf("expected bot memory item & 已置顶 rendered in Inspector, texts=%v", tt.Texts())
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
		"记忆内容有更新",
		"我精心编辑的新草稿内容",
		"当前最新内容",
		"手机端刚刚修改的 v4 版本",
		"放弃修改",
		"覆盖保存",
	} {
		if !tt.HasText(want) {
			t.Fatalf("409 conflict modal missing %q, texts=%v", want, tt.Texts())
		}
	}
	for _, forbidden := range []string{"409", "服务端", "基于 v"} {
		if tt.HasText(forbidden) {
			t.Fatalf("409 conflict modal must NOT expose %q, texts=%v", forbidden, tt.Texts())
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
		Today: protocol.UsagePeriodSummary{
			Total: protocol.TokenUsageSummary{RequestCount: 5, InputTokens: 2000, CacheReadTokens: 8000, OutputTokens: 1000, CacheHitRate: 0.8, CostUSDMicros: 250000},
		},
		ThisMonth: protocol.UsagePeriodSummary{
			Total:      protocol.TokenUsageSummary{RequestCount: 42, InputTokens: 20000, CacheReadTokens: 80000, OutputTokens: 10000, CacheHitRate: 0.8, CostUSDMicros: 1500000},
			ChatMain:   protocol.TokenUsageSummary{CostUSDMicros: 1200000},
			Background: protocol.TokenUsageSummary{CostUSDMicros: 300000},
			ByBot: []protocol.BotUsageSummary{
				{BotID: strPtr("bot-1"), BotName: "Fairy", Summary: protocol.TokenUsageSummary{RequestCount: 42, CostUSDMicros: 1500000, CacheHitRate: 0.8}},
			},
		},
		AllTime: protocol.UsagePeriodSummary{
			Total: protocol.TokenUsageSummary{RequestCount: 100, CostUSDMicros: 3000000},
		},
	})
	sh.App.AdminUsers.Set([]protocol.UserDTO{
		{ID: "u-p1", Email: "newfriend@fairy.test", Nickname: "NewFriend", SignupNote: "Hi I am Alice's friend", Role: protocol.RoleUser, Status: protocol.UserStatusPending},
	})
	sh.App.AdminModels.Set([]protocol.AdminModelDTO{
		{ModelDTO: protocol.ModelDTO{ID: "m1", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4", DisplayName: "Claude Sonnet 4", IsDefault: true, IsEnabled: true, PriceInputMicros: 3000000, PriceOutputMicros: 15000000}, APIKeyRef: "ANTHROPIC_API_KEY"},
	})
	sh.App.AdminUsage.Set(&protocol.AdminUsageResponse{
		Total: protocol.TokenUsageSummary{RequestCount: 120, CostUSDMicros: 4500000, CacheHitRate: 0.75},
		ByCallGroup: []protocol.AdminCallGroupUsageRow{
			{Group: protocol.CallGroupChat, Summary: protocol.TokenUsageSummary{CostUSDMicros: 3800000}},
			{Group: protocol.CallGroupBackgroundMemory, Summary: protocol.TokenUsageSummary{CostUSDMicros: 700000}},
		},
		ByUser:  []protocol.AdminUserUsageRow{{UserID: "u-owner", Nickname: "Owner", Email: "owner@fairy.test", Summary: protocol.TokenUsageSummary{RequestCount: 120, CostUSDMicros: 4500000}}},
		ByModel: []protocol.AdminModelUsageRow{{Provider: "anthropic", ModelName: "claude-sonnet-4", Summary: protocol.TokenUsageSummary{RequestCount: 120, CostUSDMicros: 4500000}}},
	})

	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)

	// Owner sees 管理后台 entry
	if !tt.HasText("管理后台") {
		t.Fatalf("owner must see 管理后台 entry")
	}

	// Open Settings -> Personal Usage tab (V4.3 de-technified: pure cost strip + 按助手分布 only)
	sh.SettingsTab.Set(SettingsTabUsage)
	sh.ActiveRoute.Set(RouteSettings)
	tt.Frame()
	if !tt.HasText("$1.50") || !tt.HasText("按助手分布") || !tt.HasText("今日") || !tt.HasText("本月") || !tt.HasText("累计") {
		t.Fatalf("expected personal usage cost strip and 按助手分布 table, texts=%v", tt.Texts())
	}
	for _, forbidden := range []string{"费用构成", "缓存命中", "4 维 Token 明细", "tokens", "记忆与检索"} {
		if tt.HasText(forbidden) {
			t.Fatalf("V4.3 personal usage must NOT render %q, texts=%v", forbidden, tt.Texts())
		}
	}

	// Open Admin Dashboard -> Users tab (AdminTabUsers = 1)
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabUsers)
	tt.Frame()
	if !tt.HasText("NewFriend") || !tt.HasText("通过") || !tt.HasText("Hi I am Alice's friend") {
		t.Fatalf("expected pending user approval controls in Admin view, texts=%v", tt.Texts())
	}

	// Switch Admin Dashboard -> Models tab (AdminTabModels = 0)
	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()
	if !tt.HasText("Claude Sonnet 4") || !tt.HasText("ANTHROPIC_API_KEY") {
		t.Fatalf("expected platform model pricing row in Admin view, texts=%v", tt.Texts())
	}

	// Switch Admin Dashboard -> Global Usage tab (AdminTabUsage = 3)
	sh.AdminTab.Set(AdminTabUsage)
	tt.Frame()
	if !tt.HasText("$4.50") || !tt.HasText("按调用分类") || !tt.HasText("按用户") || !tt.HasText("按模型") {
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

	sh.InspectorOpen.Set(true)
	// Mount BEFORE Bots load -> initially shows empty state
	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)
	if !tt.HasText("选择或新建一个助手开始对话") || !tt.HasText("未选择助手") {
		t.Fatalf("expected initial empty bot state before bootstrap, texts=%v", tt.Texts())
	}

	// Simulate first login bootstrap populating Fairy & Go 架构师 + selecting Fairy
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-fairy", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, LastMessageAt: &now},
		{ID: "bot-go", UserID: "u1", Name: "Go 架构师", AvatarIcon: "terminal", AvatarColor: "sky", LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-fairy")
	sh.App.BotMemory.Memories.Set([]protocol.MemoryDTO{
		{ID: "m-seed", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-fairy"), Tier: protocol.MemoryTierHot, Content: "偏好中文回复", Version: 1},
	})
	tt.Frame()

	if !tt.HasText("Fairy") || !tt.HasText("变更历史") || tt.HasText("新增记忆") {
		t.Fatalf("expected Fairy chat & inspector auto-mounted without manual 新增记忆, texts=%v", tt.Texts())
	}

	// Open "编辑" memory dialog in Inspector, then flood Bots with unread updates -> dialog MUST stay open!
	if err := tt.Click("编辑"); err != nil {
		t.Fatalf("click 编辑: %v", err)
	}
	if !tt.HasText("编辑记忆") {
		t.Fatalf("expected edit memory dialog open, texts=%v", tt.Texts())
	}
	for i := int64(1); i <= 5; i++ {
		sh.App.Bots.Set([]protocol.BotDTO{
			{ID: "bot-fairy", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, UnreadCount: i, LastMessageAt: &now},
			{ID: "bot-go", UserID: "u1", Name: "Go 架构师", AvatarIcon: "terminal", AvatarColor: "sky", UnreadCount: i * 2, LastMessageAt: &now},
		})
		tt.Frame()
	}
	if !tt.HasText("编辑记忆") {
		t.Fatalf("background Bots unread updates must NOT tear down open memory dialog, texts=%v", tt.Texts())
	}
	_ = tt.Click("取消")

	// Switch SelectedBotID to bot-go -> chat area & inspector switch reactively!
	sh.App.SelectedBotID.Set("bot-go")
	sh.InspectorTab.Set(InspectorTabConfig)
	tt.Frame()
	if !tt.HasText("Go 架构师") || !tt.HasText("删除助手") {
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
		{ID: "m2", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "今天会议确定了 V4.3 桌面端去技术化上线节奏。", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(time.Second)},
	})

	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)
	if !tt.HasText("复制") {
		t.Fatalf("expected explicit 复制 button on message bubbles, texts=%v", tt.Texts())
	}
	var copyBtns []ui.AccessInfo
	for _, ai := range tt.AccessAll() {
		if ai.Name == "复制" && ai.Bounds.W > 0 && ai.Bounds.H > 0 {
			copyBtns = append(copyBtns, ai)
		}
	}
	if len(copyBtns) < 2 {
		t.Fatalf("expected V2.4.1 复制 button on both user and assistant messages, got %d", len(copyBtns))
	}
	// Click user copy (first) -> copies user text
	tt.ClickAt(ui.Point{X: copyBtns[0].Bounds.X + copyBtns[0].Bounds.W/2, Y: copyBtns[0].Bounds.Y + copyBtns[0].Bounds.H/2})
	if got := tt.Clipboard(); got != "请帮我总结今天的会议纪要" {
		t.Fatalf("expected user clipboard text copied, got %q", got)
	}
	// Click assistant copy (second) -> copies assistant text & shows toast
	tt.ClickAt(ui.Point{X: copyBtns[1].Bounds.X + copyBtns[1].Bounds.W/2, Y: copyBtns[1].Bounds.Y + copyBtns[1].Bounds.H/2})
	if got := tt.Clipboard(); got != "今天会议确定了 V4.3 桌面端去技术化上线节奏。" {
		t.Fatalf("expected assistant clipboard text copied, got %q", got)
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
			createCalls.Add(1)
			if return422.Load() {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrMemoryBudgetExceeded, "hot memory full", nil))
				return
			}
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
	app.BotMemory.Memories.Set([]protocol.MemoryDTO{
		{ID: "mem-1", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Tier: protocol.MemoryTierHot, Content: "短记忆", Version: 1},
	})
	sh.InspectorOpen.Set(true)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	// 1. Test 422 budget exceeded inline error inside Edit Memory dialog (V2.20 removed manual create)
	return422.Store(true)
	if tt.HasText("新增记忆") {
		t.Fatalf("V2.20 must not render manual 新增记忆 button")
	}
	if err := tt.Click("编辑"); err != nil {
		t.Fatalf("click 编辑: %v", err)
	}
	if tt.HasText("/ 1,000") || tt.HasText("/ 1000") {
		t.Fatalf("V4.3 progressive char count must stay hidden below 350 runes, texts=%v", tt.Texts())
	}
	if err := tt.Click("记忆内容"); err != nil {
		t.Fatalf("focus 记忆内容: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)
	tt.Type("一条短记忆触发422")
	tt.Frame()
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 for 422: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("记忆已满，请先清理几条后再添加") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("记忆已满，请先清理几条后再添加") || !tt.HasText("编辑记忆") {
		t.Fatalf("expected de-technified inline 422 error inside open edit memory dialog, texts=%v", tt.Texts())
	}
	if tt.HasText("soft buffer") || tt.HasText("热记忆容量已满") {
		t.Fatalf("V4.3 must NOT expose technical 422 text, texts=%v", tt.Texts())
	}
	return422.Store(false)

	// 2. Progressive char reveal: 350..400 shows "N / 1,000"; >400 amber warning; >1000 red hard block + disabled save!
	beforeCalls := createCalls.Load()
	if err := tt.Click("记忆内容"); err != nil {
		t.Fatalf("focus 记忆内容: %v", err)
	}
	tt.Type(strings.Repeat("记", 350))
	tt.Frame()
	if !tt.HasText("/ 1,000") || tt.HasText("内容较长") {
		t.Fatalf("expected 350..400 neutral char count without soft warning, texts=%v", tt.Texts())
	}
	tt.Type(strings.Repeat("长", 60))
	tt.Frame()
	if !tt.HasText("内容较长，建议拆成几条") {
		t.Fatalf("expected >400 char amber soft suggestion, texts=%v", tt.Texts())
	}
	tt.Type(strings.Repeat("超", 600))
	tt.Frame()
	if !tt.HasText("超出字数限制（最多 1,000 字）") {
		t.Fatalf("expected >1000 char hard error, texts=%v", tt.Texts())
	}
	_ = tt.Click("保存")
	time.Sleep(40 * time.Millisecond)
	tt.Frame()
	if createCalls.Load() != beforeCalls {
		t.Fatalf("expected >1000 char submission blocked client-side (disabled button), got extra HTTP calls")
	}
	_ = tt.Click("取消")

	// 3. Test 409 Conflict Dialog editable TextArea merge & submission with latest version (v4)
	app.SetMemoryConflict(&model.MemoryConflictDraft{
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
	if err := tt.Click("合并后的记忆内容"); err != nil {
		t.Fatalf("focus editable conflict TextArea: %v", err)
	}
	tt.Type(" + 手动合并")
	tt.Frame()

	if err := tt.Click("覆盖保存"); err != nil {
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
				Total: protocol.TokenUsageSummary{RequestCount: 3, CostUSDMicros: 500000},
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
	}, 1360, 1680)
	if !tt.HasText("注册申请未通过") || !tt.HasText("如需开通请联系管理员处理") {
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
		Total: protocol.TokenUsageSummary{RequestCount: 10, CostUSDMicros: 1000000},
	})
	app.Gate.Set(model.GateReady)
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabUsers)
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

	// PM #5 & V2.18 Models tab -> 4 Inset Groups (Chat excludes ProviderEmbedding + has 编辑; Auxiliary models 2 slots; Decision & Embedding collapsed cards)
	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()
	if !tt.HasText("对话模型") || !tt.HasText("辅助模型") || !tt.HasText("决策模型") || !tt.HasText("向量模型") {
		t.Fatalf("expected distinct sections in Admin Models tab, texts=%v", tt.Texts())
	}
	if tt.HasText("Legacy Embedding Hidden") {
		t.Fatalf("chat models list MUST NOT display embedding models")
	}
	if !tt.HasText("编辑") || !tt.HasText("text-embedding-3-small") {
		t.Fatalf("expected 编辑 button on chat model and embedding summary model id, texts=%v", tt.Texts())
	}
	// Clicking 编辑 opens Unified Edit Model Dialog
	if err := tt.Click("编辑"); err != nil {
		t.Fatalf("click 编辑 model: %v", err)
	}
	if !tt.HasText("编辑模型") || !tt.HasText("保存") {
		t.Fatalf("expected edit chat model dialog, texts=%v", tt.Texts())
	}
	_ = tt.Click("取消")

	// Open Embedding edit modal, modify embedding model name -> live switch warning appears + confirmation dialog on save
	if err := tt.Click("编辑向量模型"); err != nil {
		t.Fatalf("click 编辑向量模型: %v", err)
	}
	tt.Frame()
	if err := tt.Click("向量模型名"); err != nil {
		t.Fatalf("focus 向量模型名: %v", err)
	}
	tt.Type("-v2")
	tt.Frame()
	if !tt.HasText("切换向量模型可能影响已有历史记忆与对话的向量检索匹配度") {
		t.Fatalf("expected embedding switch warning banner, texts=%v", tt.Texts())
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存: %v", err)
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
		if embPutCalled.Load() && tt.HasText("已保存") {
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

	// P1-11c & V4.6: System Settings tab mounts with real preloaded memory budget values (3200 / 120 / 0.25), ZERO exchange rate
	sh.AdminTab.Set(AdminTabSystem)
	tt.Frame()
	if !tt.HasText("3200") || !tt.HasText("120") || !tt.HasText("0.25") {
		t.Fatalf("expected Admin Settings hydrated on mount from AdminSettings.Peek(), texts=%v", tt.Texts())
	}
	if tt.HasText("全局向量检索模型") || tt.HasText("汇率") {
		t.Fatalf("Embedding config and exchange rate must NOT live in System Settings tab, texts=%v", tt.Texts())
	}

	// P2-6: Global Usage tab has from/to date range inputs & 查询 button
	sh.AdminTab.Set(AdminTabUsage)
	tt.Frame()
	if !tt.HasText("开始日期 (from)") || !tt.HasText("结束日期 (to)") || !tt.HasText("查询") {
		t.Fatalf("expected from/to date filter controls on Admin Usage tab, texts=%v", tt.Texts())
	}
	if err := tt.Click("开始日期 (from)"); err != nil {
		t.Fatalf("focus from input: %v", err)
	}
	tt.Type("2026-02-01")
	if err := tt.Click("结束日期 (to)"); err != nil {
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

func TestHeadlessV3FullWidthNavigationRBACAndNaming(t *testing.T) {
	sh := newTestShell(t)
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-normal",
		Email:    "user@fairy.test",
		Nickname: "NormalUser",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-normal", Name: "Fairy", IsDefault: true},
		{ID: "bot-2", UserID: "u-normal", Name: "专属科研助手"},
	})
	sh.App.SelectedBotID.Set("bot-1")
	sh.InspectorOpen.Set(true)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	// Chat route shows Bot list & unified V4.3 "不再记住" naming (zero "黑名单" or "遗忘屏蔽列表" anywhere)
	if !tt.HasText("专属科研助手") || !tt.HasText("不再记住") {
		t.Fatalf("expected 3-col chat layout with bot list and 不再记住, texts=%v", tt.Texts())
	}
	if tt.HasText("黑名单") || tt.HasText("遗忘屏蔽列表") {
		t.Fatalf("V4.3 must rename 黑名单/遗忘屏蔽列表 to 不再记住 everywhere, texts=%v", tt.Texts())
	}

	// Switch to RouteSettings via sidebar button -> full-width 2-column layout hides Bot list
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("click 设置: %v", err)
	}
	if sh.ActiveRoute.Peek() != RouteSettings {
		t.Fatalf("expected RouteSettings, got %v", sh.ActiveRoute.Peek())
	}
	if tt.HasText("专属科研助手") {
		t.Fatalf("V3 RouteSettings must hide Bot sidebar list for full-width 2-col layout")
	}
	if !tt.HasText("通用") || !tt.HasText("账号") || !tt.HasText("记忆") || !tt.HasText("用量") || !tt.HasText("权限") || !tt.HasText("返回") {
		t.Fatalf("expected full-width Settings nav items, texts=%v", tt.Texts())
	}

	// Clicking "返回" returns cleanly to RouteChat
	if err := tt.Click("返回"); err != nil {
		t.Fatalf("click 返回: %v", err)
	}
	if sh.ActiveRoute.Peek() != RouteChat || !tt.HasText("专属科研助手") {
		t.Fatalf("expected return to RouteChat with Bot list restored, texts=%v", tt.Texts())
	}

	// RBAC Double Guard: even if ActiveRoute is forcibly set to RouteAdmin for RoleUser, access is blocked
	sh.ActiveRoute.Set(RouteAdmin)
	tt.Frame()
	if !tt.HasText("无权限访问管理后台") {
		t.Fatalf("RBAC guard must block non-admin users on RouteAdmin, texts=%v", tt.Texts())
	}

	// Owner can enter RouteAdmin -> full-width 2-column layout hides Bot list & has ← 返回
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-owner",
		Email:    "owner@fairy.test",
		Nickname: "Owner",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	tt.Frame()
	if tt.HasText("专属科研助手") {
		t.Fatalf("V3 RouteAdmin must hide Bot sidebar list for full-width 2-col layout")
	}
	if !tt.HasText("模型") || !tt.HasText("用户") || !tt.HasText("系统") || !tt.HasText("全站用量") {
		t.Fatalf("expected full-width Admin nav items, texts=%v", tt.Texts())
	}
	if err := tt.Click("返回"); err != nil {
		t.Fatalf("click 返回 from Admin: %v", err)
	}
	if sh.ActiveRoute.Peek() != RouteChat {
		t.Fatalf("expected return to RouteChat from Admin")
	}
}

func TestHeadlessV4WindowsPureFlatSurfaceAndAppearanceToggle(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "windows"
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-win",
		Email:    "win@fairy.test",
		Nickname: "WinUser",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-win", Name: "Fairy", IsDefault: true},
	})
	sh.App.SelectedBotID.Set("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)
	tt.SetTitleBar(ui.TitleBar{Height: 36, Right: 138})
	tt.Frame()

	// Draggable integrated Win11 title bar region is present at top-left
	if !tt.DragRegionAt(ui.Point{X: 80, Y: 18}) {
		t.Fatalf("expected draggable Win11 titlebar region at (80, 18)")
	}
	// V4.1 pure flat surfaces are never transparent
	if c := sidebarSurfaceColor(); c == s.Transparent {
		t.Fatalf("V4.1 sidebar surface must be solid opaque neutral gray")
	}
	if c := inspectorSurfaceColor(); c == s.Transparent {
		t.Fatalf("V4.1 inspector surface must be solid opaque soft gray")
	}

	// Open Settings -> General and verify Appearance toggle + slimmed V4.7 General (no Ctrl+\ row, no server URL)
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabGeneral)
	tt.Frame()

	if !tt.HasText("外观") || !tt.HasText("自动") || !tt.HasText("浅色") || !tt.HasText("深色") || !tt.HasText("全局唤起 Fairy") {
		t.Fatalf("expected Appearance segmented control & 全局唤起 Fairy in Settings -> General, texts=%v", tt.Texts())
	}
	if tt.HasText("Ctrl+\\") || tt.HasText("切换左栏图标模式") || tt.HasText("服务器地址") {
		t.Fatalf("V4.7 Settings -> General must NOT show Ctrl+\\ / 切换左栏图标模式 / 服务器地址, texts=%v", tt.Texts())
	}
	if err := tt.Click("深色"); err != nil {
		t.Fatalf("click 深色: %v", err)
	}
	if got := sh.App.Appearance.Peek(); got != "dark" {
		t.Fatalf("expected Appearance='dark' after clicking 深色, got %q", got)
	}
	if err := tt.Click("浅色"); err != nil {
		t.Fatalf("click 浅色: %v", err)
	}
	if got := sh.App.Appearance.Peek(); got != "light" {
		t.Fatalf("expected Appearance='light' after clicking 浅色, got %q", got)
	}
	if err := tt.Click("自动"); err != nil {
		t.Fatalf("click 自动: %v", err)
	}
	if got := sh.App.Appearance.Peek(); got != "auto" {
		t.Fatalf("expected Appearance='auto' after clicking 自动, got %q", got)
	}
}

func TestHeadlessV3InspectorAutoCollapseAndAdminSystemModelSelects(t *testing.T) {
	var mu sync.Mutex
	var putReq protocol.UpdateSystemSettingsRequest
	var putCalled atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && r.URL.Path == "/v1/admin/settings" {
			var req protocol.UpdateSystemSettingsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			putReq = req
			mu.Unlock()
			putCalled.Store(true)
			w.WriteHeader(http.StatusOK)
			resp := protocol.SystemSettingsDTO{
				ExtractModelID:        req.ExtractModelID,
				ContextCompactModelID: req.ContextCompactModelID,
			}
			if req.MemoryBudget != nil {
				resp.MemoryBudget = *req.MemoryBudget
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(resp))
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v3_sys.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-test", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.CurrentUser.Set(&protocol.UserDTO{ID: "u-owner", Email: "o@fairy.test", Nickname: "Owner", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{{ID: "bot-1", UserID: "u-owner", Name: "Fairy", IsDefault: true}})
	app.SelectedBotID.Set("bot-1")
	app.AdminModels.Set([]protocol.AdminModelDTO{
		{ModelDTO: protocol.ModelDTO{ID: "m-fast", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4o-mini", DisplayName: "GPT-4o Mini", IsEnabled: true}},
		{ModelDTO: protocol.ModelDTO{ID: "m-pro", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4", DisplayName: "Claude Sonnet 4", IsEnabled: true}},
	})
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		MemoryBudget:          protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
		ExtractModelID:        strPtr("m-fast"),
		ContextCompactModelID: strPtr("m-pro"),
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	// 1. V4.7: Inspector starts collapsed by default; once opened at 1360px, auto-collapses when resized below 1080px
	if sh.InspectorOpen.Peek() {
		t.Fatalf("expected Inspector collapsed by default on first open in V4.7")
	}
	sh.InspectorOpen.Set(true)
	tt.Frame()
	if !sh.InspectorOpen.Peek() {
		t.Fatalf("expected Inspector open at 1360px after user opens it")
	}
	tt.Resize(1000, 860)
	tt.Frame()
	if sh.InspectorOpen.Peek() {
		t.Fatalf("expected Inspector auto-collapsed when window width < 1080px")
	}

	// 2. V5.7: Auxiliary models (3 slots) live in Admin Models tab; System Settings submits pure MemoryBudget
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()
	if !tt.HasText("辅助模型") || !tt.HasText("决策模型") || !tt.HasText("记忆提取") || !tt.HasText("上下文压缩") || !tt.HasText("GPT-4o Mini") || !tt.HasText("Claude Sonnet 4") {
		t.Fatalf("expected Admin Models tab hydrated with decision/extract/compact model selects, texts=%v", tt.Texts())
	}

	tt.Resize(1280, 2600)
	sh.AdminTab.Set(AdminTabSystem)
	tt.Frame()
	if err := tt.Click("保存系统设置"); err != nil {
		t.Fatalf("click 保存设置: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if putCalled.Load() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !putCalled.Load() {
		t.Fatalf("expected PATCH /v1/admin/settings called")
	}
	mu.Lock()
	gotReq := putReq
	mu.Unlock()
	if gotReq.MemoryBudget == nil || gotReq.MemoryBudget.HotMaxTokens != 2500 || gotReq.MemoryBudget.HotMaxCount != 100 {
		t.Fatalf("expected MemoryBudget submitted cleanly, got %+v", gotReq)
	}
}

func TestHeadlessV3P1_ReactiveMessageRowRetryHighlightAndStreaming(t *testing.T) {
	now := time.Now().UTC()
	deltaReady := make(chan struct{})
	releaseStream := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-dyn-1/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			payload, _ := json.Marshal(protocol.SSEEnvelope{
				ID:        "1",
				Event:     protocol.SSEEventDelta,
				RunID:     "run-dyn-1",
				Timestamp: time.Now().UTC(),
				Data:      protocol.SSEDeltaPayload{Text: "流式动态增量输出"},
			})
			_, _ = fmt.Fprintf(w, "id: 1\nevent: %s\ndata: %s\n\n", protocol.SSEEventDelta, payload)
			flusher.Flush()
			close(deltaReady)
			select {
			case <-releaseStream:
			case <-r.Context().Done():
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()
	defer close(releaseStream)

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "p1_reactive.db"))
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
	app.Messages.Set([]protocol.MessageDTO{
		{ID: "m-u1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "帮我检查响应性", Status: protocol.MessageStatusCompleted, CreatedAt: now},
		{ID: "m-a1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "", Status: protocol.MessageStatusStreaming, CreatedAt: now},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	// Initially RetryableMsgIDs is empty -> "重试" must NOT appear
	if tt.HasText("重试") {
		t.Fatalf("did not expect 重试 button before RetryableMsgIDs is set")
	}

	// Dynamically populate RetryableMsgIDs AFTER mount -> "重试" must appear reactively!
	app.RetryableMsgIDs.Set(map[string]bool{"m-u1": true})
	tt.Frame()
	if !tt.HasText("重试") {
		t.Fatalf("expected 重试 button to appear reactively on mounted row, texts=%v", tt.Texts())
	}

	// Dynamically toggle HighlightedSeq AFTER mount -> reactive style update without crashing or losing rows
	app.HighlightedSeq.Set(1)
	tt.Frame()
	app.HighlightedSeq.Set(2)
	tt.Frame()
	if !tt.HasText("帮我检查响应性") {
		t.Fatalf("expected message preserved across dynamic HighlightedSeq updates")
	}

	// Dynamically attach live run AFTER mount -> assistant row switches to markdown.Stream via ActiveRunVersion!
	app.AttachRunStream("bot-1", "run-dyn-1", "m-u1", "m-a1")
	select {
	case <-deltaReady:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE delta")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("流式动态增量输出") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("流式动态增量输出") {
		t.Fatalf("expected assistant row to reactively switch to markdown.Stream on ActiveRunVersion, texts=%v", tt.Texts())
	}

	// P2-5: ChatSearchOpen closes on Escape key
	sh.ChatSearchOpen.Set(true)
	tt.Frame()
	if !tt.HasText("关闭查找") {
		t.Fatalf("expected in-chat search open")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if sh.ChatSearchOpen.Peek() {
		t.Fatalf("expected Escape key to close ChatSearchOpen")
	}
}

func TestHeadlessV3P1_AdminSystemResetModelsToDefaultAndValidation(t *testing.T) {
	var mu sync.Mutex
	var patchReqs []protocol.UpdateSystemSettingsRequest
	curExt := "uuid-deleted-model-999"
	curCmp := "m-pro"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && r.URL.Path == "/v1/admin/settings" {
			var req protocol.UpdateSystemSettingsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			patchReqs = append(patchReqs, req)
			if req.ExtractModelID != nil {
				curExt = strings.TrimSpace(*req.ExtractModelID)
			}
			if req.ContextCompactModelID != nil {
				curCmp = strings.TrimSpace(*req.ContextCompactModelID)
			}
			e, c := curExt, curCmp
			mu.Unlock()
			resp := protocol.SystemSettingsDTO{}
			if e != "" {
				resp.ExtractModelID = &e
			}
			if c != "" {
				resp.ContextCompactModelID = &c
			}
			if req.MemoryBudget != nil {
				resp.MemoryBudget = *req.MemoryBudget
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(resp))
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "p1_sys_reset.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-test", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.CurrentUser.Set(&protocol.UserDTO{ID: "u-owner", Email: "o@fairy.test", Nickname: "Owner", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{{ID: "bot-1", UserID: "u-owner", Name: "Fairy", IsDefault: true}})
	app.SelectedBotID.Set("bot-1")
	app.AdminModels.Set([]protocol.AdminModelDTO{
		{ModelDTO: protocol.ModelDTO{ID: "m-fast", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4o-mini", DisplayName: "GPT-4o Mini", IsEnabled: true}},
		{ModelDTO: protocol.ModelDTO{ID: "m-pro", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4", DisplayName: "Claude Sonnet 4", IsEnabled: true}},
	})
	// Initially configured to an unlisted/deleted UUID to also verify friendly label ("已移除模型", NOT raw UUID!)
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		MemoryBudget:          protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
		ExtractModelID:        strPtr("uuid-deleted-model-999"),
		ContextCompactModelID: strPtr("m-pro"),
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()

	// V4.6: Unlisted model ID displays friendly label instead of raw UUID
	if tt.HasText("uuid-deleted-model-999") || !tt.HasText("已移除模型") {
		t.Fatalf("expected friendly removed label instead of raw UUID, texts=%v", tt.Texts())
	}

	// Switch both selects back to defaults via dropdown click (auto-persists immediately)
	if err := tt.Click("记忆提取"); err != nil {
		t.Fatalf("open extract model select: %v", err)
	}
	if err := tt.Click("跟随主对话模型"); err != nil {
		t.Fatalf("pick default extract model: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		n := len(patchReqs)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err := tt.Click("上下文压缩"); err != nil {
		t.Fatalf("open compact model select: %v", err)
	}
	if err := tt.Click("未单独指定"); err != nil {
		t.Fatalf("pick default compact model: %v", err)
	}

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		n := len(patchReqs)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	reqs := append([]protocol.UpdateSystemSettingsRequest(nil), patchReqs...)
	mu.Unlock()
	if len(reqs) < 2 {
		t.Fatalf("expected 2 sparse PATCH /v1/admin/settings requests, got %d", len(reqs))
	}
	// V5.7 sparse PATCH: 1st PATCH clears ExtractModelID only; 2nd PATCH clears ContextCompactModelID only.
	first := reqs[0]
	if first.ExtractModelID == nil || *first.ExtractModelID != "" || first.ContextCompactModelID != nil || first.DecisionModelID != nil {
		t.Fatalf("V5.7 sparse PATCH #1: expected only empty ExtractModelID, got %+v", first)
	}
	second := reqs[1]
	if second.ContextCompactModelID == nil || *second.ContextCompactModelID != "" || second.ExtractModelID != nil || second.DecisionModelID != nil {
		t.Fatalf("V5.7 sparse PATCH #2: expected only empty ContextCompactModelID, got %+v", second)
	}

	// Switch to System tab: Invalid hot memory token input shows explicit Chinese error and does NOT send PATCH
	tt.Resize(1280, 2600)
	sh.AdminTab.Set(AdminTabSystem)
	tt.Frame()
	var tokBounds ui.Rect
	foundTok := false
	for _, ai := range tt.AccessAll() {
		if ai.Focusable && ai.Name == "Token 上限" {
			tokBounds = ai.Bounds
			foundTok = true
			break
		}
	}
	if !foundTok {
		t.Fatalf("could not find focusable Token 上限 input")
	}
	beforeCount := len(reqs)
	tt.ClickAt(ui.Point{X: tokBounds.X + tokBounds.W/2, Y: tokBounds.Y + tokBounds.H/2})
	tt.Type("abc")
	if err := tt.Click("保存系统设置"); err != nil {
		t.Fatalf("click save with invalid tokens: %v", err)
	}
	tt.Frame()
	if !tt.HasText("请输入有效的热记忆 Token 上限（正整数）") {
		t.Fatalf("expected explicit Chinese hot tokens validation error, texts=%v", tt.Texts())
	}
	mu.Lock()
	afterCount := len(patchReqs)
	mu.Unlock()
	if afterCount != beforeCount {
		t.Fatalf("invalid hot tokens input must not send PATCH, got %d requests (before %d)", afterCount, beforeCount)
	}
}

func TestHeadlessV3P1_ConflictDismissedClearsStateAndNext422ShowsInlineError(t *testing.T) {
	var patchCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && r.URL.Path == "/v1/memories/mem-1" {
			n := patchCount.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrConflict, "version conflict", map[string]any{
					"latest": protocol.MemoryDTO{
						ID:      "mem-1",
						Scope:   protocol.MemoryScopeBot,
						BotID:   strPtr("bot-1"),
						Content: "服务端 v2 新内容",
						Version: 2,
					},
				}))
				return
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrMemoryBudgetExceeded, "hot memory full", nil))
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "p1_conflict_esc.db"))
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
	app.BotMemory.Memories.Set([]protocol.MemoryDTO{
		{ID: "mem-1", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Tier: protocol.MemoryTierHot, Content: "旧记忆内容", Version: 1},
	})
	sh.InspectorOpen.Set(true)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	// 1. Open Edit Memory dialog and trigger 409 conflict
	if err := tt.Click("编辑"); err != nil {
		t.Fatalf("click 编辑: %v", err)
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 (409): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("记忆内容有更新") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("记忆内容有更新") {
		t.Fatalf("expected 409 conflict dialog open, texts=%v", tt.Texts())
	}

	// 2. Dismiss 409 conflict dialog via Escape -> MemoryConflict MUST be cleared to nil!
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if app.MemoryConflict.Peek() != nil {
		t.Fatalf("V3-P1-4: dismissing 409 conflict dialog via Escape must clear MemoryConflict")
	}

	// 3. Re-open Edit Memory dialog and save -> 2nd PATCH returns 422 -> dialog MUST stay open & show inline error!
	if err := tt.Click("编辑"); err != nil {
		t.Fatalf("re-open 编辑: %v", err)
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 (422): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("记忆已满，请先清理几条后再添加") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("编辑记忆") || !tt.HasText("记忆已满，请先清理几条后再添加") {
		t.Fatalf("V3-P1-4: edit dialog must stay open with de-technified inline 422 error, texts=%v", tt.Texts())
	}
}

func TestHeadlessV3P2_SettingsMountNoCallbackAndGateLeaveResetsOverlays(t *testing.T) {
	sh := newTestShell(t)
	var autoUpdateCallbacks atomic.Int32
	sh.OnAutoUpdateSet = func(bool) {
		autoUpdateCallbacks.Add(1)
	}

	sh.App.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.AutoUpdate.Set(true)
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	sh.App.SelectedBotID.Set("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	// P2-4: Mounting Settings -> General with AutoUpdate=true MUST NOT fire OnAutoUpdateSet!
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabGeneral)
	tt.Frame()
	if got := autoUpdateCallbacks.Load(); got != 0 {
		t.Fatalf("P2-4: opening Settings -> General must not invoke OnAutoUpdateSet, got %d calls", got)
	}

	// P2-1: Leaving GateReady (logout / account_revoked) resets ActiveRoute & closes transient overlays
	sh.PaletteState.Open.Set(true)
	sh.NewBotDialogOpen.Set(true)
	sh.ChatSearchOpen.Set(true)
	tt.Frame()

	sh.App.Gate.Set(model.GateLogin)
	tt.Frame()
	if sh.ActiveRoute.Peek() != RouteChat {
		t.Fatalf("P2-1: expected ActiveRoute reset to RouteChat on leaving GateReady, got %v", sh.ActiveRoute.Peek())
	}
	if sh.PaletteState.Open.Peek() || sh.NewBotDialogOpen.Peek() || sh.ChatSearchOpen.Peek() {
		t.Fatalf("P2-1: expected all transient overlays closed on leaving GateReady")
	}
}

func TestHeadlessV4MacOSPureFlatThreeColumnAvatarComposerAndZeroGlass(t *testing.T) {
	// 0. V6.0 OS-native vibrancy mapping check (macOS Sidebar, Windows Mica, Linux None)
	if got := platformMainWindowVibrancy("darwin"); got != mygo.VibrancySidebar {
		t.Fatalf("darwin vibrancy = %v, want VibrancySidebar", got)
	}
	if got := platformMainWindowVibrancy("windows"); got != mygo.VibrancyMica {
		t.Fatalf("windows vibrancy = %v, want VibrancyMica", got)
	}
	if got := platformMainWindowVibrancy("linux"); got != mygo.VibrancyNone {
		t.Fatalf("linux vibrancy = %v, want VibrancyNone", got)
	}

	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-owner",
		Email:    "owner@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Models.Set([]protocol.ModelDTO{
		{ID: "m1", DisplayName: "Claude Sonnet 4", IsDefault: true, IsEnabled: true},
	})
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-fairy", UserID: "u-owner", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, LastMessagePreview: "上次聊到了 V6.0 原生桌面质感升级", LastMessageAt: &now},
		{ID: "bot-custom", UserID: "u-owner", Name: "Architect", AvatarIcon: "custom.unknown.symbol", AvatarColor: "invalid-color", LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-fairy")
	sh.App.Messages.Set([]protocol.MessageDTO{
		{ID: "m1", BotID: "bot-fairy", Seq: 1, Role: protocol.MessageRoleUser, Content: "测试 V6.0 四层原生深度三栏层次", Status: protocol.MessageStatusCompleted, CreatedAt: now},
	})

	// 1. Auth Login Gate on macOS: opaque #FFFFFF backdrop (A=255), zero transparency bleed
	sh.App.Gate.Set(model.GateLogin)
	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	if uiCtx != nil {
		uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	}
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	loginImg := tt.Image()
	if px := loginImg.RGBAAt(20, 400); px.A != 255 || px.R != 0xFF || px.G != 0xFF || px.B != 0xFF {
		t.Fatalf("macOS GateLogin backdrop must be solid #FFFFFF, got RGBA=%v", px)
	}

	// 2. Main Ready Shell (Light, fallback opaque mode): distinct 3-column V6.0 surfaces (#F3F3F5 | #FFFFFF | #F5F5F7)
	sh.InspectorOpen.Set(true)
	sh.App.Gate.Set(model.GateReady)
	tt.Advance(300 * time.Millisecond)

	img := tt.Image()
	// Top-left corner must be opaque #F3F3F5 when vibrancy is inactive
	if px := img.RGBAAt(2, 2); px.A != 255 {
		t.Fatalf("macOS V6.0 fallback root top-left corner must be opaque (A=255), got RGBA=%v", px)
	}
	sidebarPx := img.RGBAAt(20, 420)
	if sidebarPx.A != 255 || sidebarPx.R != 0xF3 || sidebarPx.G != 0xF3 || sidebarPx.B != 0xF5 {
		t.Fatalf("Light left sidebar fallback must be #F3F3F5, got RGBA=%v", sidebarPx)
	}
	canvasPx := img.RGBAAt(620, 360)
	if canvasPx.A != 255 || canvasPx.R != 0xFF || canvasPx.G != 0xFF || canvasPx.B != 0xFF {
		t.Fatalf("Light center chat canvas must be pure #FFFFFF, got RGBA=%v", canvasPx)
	}
	inspectorPx := img.RGBAAt(1260, 760)
	if inspectorPx.A != 255 || inspectorPx.R != 0xF5 || inspectorPx.G != 0xF5 || inspectorPx.B != 0xF7 {
		t.Fatalf("Light right Inspector must be #F5F5F7, got RGBA=%v", inspectorPx)
	}

	// 3. All 16 embedded flat scene-symbol SVGs parse with zero unsupported features & all 14 3D Bot shapes exist
	if len(sceneSymbolPresets) != 16 {
		t.Fatalf("expected 16 flat scene-symbol presets, got %d", len(sceneSymbolPresets))
	}
	for _, preset := range sceneSymbolPresets {
		svg := sceneSymbolSVG(preset.ID)
		if svg == nil {
			t.Fatalf("sceneSymbolSVG(%q) returned nil", preset.ID)
		}
		if u := svg.Unsupported(); len(u) > 0 {
			t.Fatalf("sceneSymbolSVG(%q) has unsupported SVG features: %v", preset.ID, u)
		}
	}
	if len(bot3DShapePresets) != 14 {
		t.Fatalf("expected 14 V2.17 3D Bot shape presets, got %d", len(bot3DShapePresets))
	}
	if tt.HasExactText("s") {
		t.Fatalf("bot with AvatarIcon='spark' must render scene-symbol SVG, not lowercase 's', texts=%v", tt.Texts())
	}

	// 4. Owner sidebar footer has both account settings trigger ("设置") and admin button ("管理后台")
	if _, ok := tt.Find("设置"); !ok {
		t.Fatalf("expected account settings trigger 设置 in sidebar footer")
	}
	if _, ok := tt.Find("管理后台"); !ok {
		t.Fatalf("expected admin button 管理后台 in owner sidebar footer")
	}

	// 5. Floating composer TextArea starts compact (< 60px)
	var composerBounds ui.Rect
	foundComposer := false
	for _, ai := range tt.AccessAll() {
		if ai.Focusable && strings.Contains(ai.Name, "给 Fairy 发消息") {
			composerBounds = ai.Bounds
			foundComposer = true
			break
		}
	}
	if !foundComposer {
		t.Fatalf("expected focusable composer textarea for Fairy")
	}
	if composerBounds.H >= 60 {
		t.Fatalf("empty floating composer textarea should start compact (<60px), got H=%.1f", composerBounds.H)
	}

	// 6. Dark theme: distinct 3-column V6.0 surfaces (#0F0F10 | #141414 | #161617)
	uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
	tt.SetDark(true)
	tt.Advance(300 * time.Millisecond)
	darkImg := tt.Image()
	if px := darkImg.RGBAAt(20, 420); px.A != 255 || px.R != 0x0F || px.G != 0x0F || px.B != 0x10 {
		t.Fatalf("Dark left sidebar fallback must be #0F0F10, got RGBA=%v", px)
	}
	if px := darkImg.RGBAAt(620, 360); px.A != 255 || px.R != 0x14 || px.G != 0x14 || px.B != 0x14 {
		t.Fatalf("Dark center chat canvas must be #141414, got RGBA=%v", px)
	}
	if px := darkImg.RGBAAt(1260, 760); px.A != 255 || px.R != 0x16 || px.G != 0x16 || px.B != 0x17 {
		t.Fatalf("Dark right Inspector must be #161617, got RGBA=%v", px)
	}

	// 7. Verify zero owned-write / untracked / static-effect warnings across Ready + Settings + Admin
	sh.ActiveRoute.Set(RouteSettings)
	tt.Frame()
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()
	sh.AdminTab.Set(AdminTabSystem)
	tt.Frame()
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected signal writes during component render: %v", ow)
	}
}

func TestHeadlessV4SidebarResizeCollapseSearchBotSwatchesAndInspectorTabs(t *testing.T) {
	now := time.Now().UTC()
	patchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/v1/bots/") {
			id := strings.TrimPrefix(r.URL.Path, "/v1/bots/")
			var req protocol.UpdateBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			b := protocol.BotDTO{
				ID: id, UserID: "u-v41", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: id == "bot-1", LastMessageAt: &now,
			}
			if req.Name != nil {
				b.Name = *req.Name
			}
			if req.AvatarIcon != nil {
				b.AvatarIcon = protocol.NormalizeBotAvatarIcon(*req.AvatarIcon)
			}
			if req.AvatarColor != nil {
				b.AvatarColor = protocol.NormalizeBotAvatarColor(*req.AvatarColor)
			}
			if req.IsPinned != nil {
				b.IsPinned = *req.IsPinned
			}
			writeJSON(w, http.StatusOK, protocol.OK(b))
			return
		}
		writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
	}))
	defer patchSrv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v41_swatches.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := model.NewMemorySecretStore()
	client := model.NewClient(patchSrv.URL, "dev-v41", sec, patchSrv.Client())
	app := model.NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID:       "u-v41",
		Email:    "v41@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-v41", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, LastMessageAt: &now},
		{ID: "bot-2", UserID: "u-v41", Name: "Architect", AvatarIcon: "terminal", AvatarColor: "sky", LastMessageAt: &now},
	})
	sh.App.SetSelectedBotID("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// 1. Drag sidebar resizer handle from 260px -> 320px, verify clamped update & persistence
	resizerRect, ok := tt.Find("调整侧边栏宽度")
	if !ok {
		t.Fatalf("expected sidebar resizer handle 调整左侧栏宽度")
	}
	startPt := ui.Point{X: resizerRect.X + resizerRect.W/2, Y: 300}
	tt.Drag(startPt, ui.Point{X: startPt.X + 60, Y: 300})
	tt.Frame()

	if w := sh.App.SidebarWidth.Peek(); w < 315 || w > 325 {
		t.Fatalf("expected SidebarWidth ~320 after +60px drag, got %.1f", w)
	}

	// Double-click resizer smoothly resets width back to 260px
	resizerRect2, ok := tt.Find("调整侧边栏宽度")
	if !ok {
		t.Fatalf("expected sidebar resizer handle after drag")
	}
	dblPt := ui.Point{X: resizerRect2.X + resizerRect2.W/2, Y: 300}
	tt.PressButton(dblPt, 0, 2)
	tt.ReleaseButton(dblPt, 0)
	tt.Frame()
	if w := sh.App.SidebarWidth.Peek(); w != model.DefaultSidebarWidth {
		t.Fatalf("expected SidebarWidth reset to %.1f after double-click, got %.1f", model.DefaultSidebarWidth, w)
	}

	// 2. V5.9: No collapse/expand-sidebar buttons; drag <156px snaps to 92px icon-only rail, drag >138px restores expanded, Cmd+\ toggles rail
	if _, ok := tt.Find("收起左侧栏"); ok {
		t.Fatalf("V4.2 must NOT render 收起左侧栏 button")
	}
	if _, ok := tt.Find("展开左侧栏"); ok {
		t.Fatalf("V4.2 must NOT render floating 展开左侧栏 button")
	}

	// Drag left below 156px threshold -> snaps to 92px compact rail
	resizerRect3, ok := tt.Find("调整侧边栏宽度")
	if !ok {
		t.Fatalf("expected sidebar resizer handle before compact drag")
	}
	dragCompactStart := ui.Point{X: resizerRect3.X + resizerRect3.W/2, Y: 300}
	tt.Drag(dragCompactStart, ui.Point{X: 110, Y: 300})
	tt.Advance(300 * time.Millisecond)
	if !sh.App.SidebarCompact.Peek() {
		t.Fatalf("expected SidebarCompact=true after dragging left past <156px threshold")
	}
	if sidebarRect, ok := tt.Find("左侧边栏"); !ok || sidebarRect.W < 90 || sidebarRect.W > 94 {
		t.Fatalf("expected 92px compact rail width, got ok=%v rect=%+v", ok, sidebarRect)
	}

	// Drag right past >138px threshold -> restores expanded sidebar
	resizerRect4, ok := tt.Find("调整侧边栏宽度")
	if !ok {
		t.Fatalf("expected sidebar resizer handle in compact rail mode")
	}
	dragExpandStart := ui.Point{X: resizerRect4.X + resizerRect4.W/2, Y: 300}
	tt.Drag(dragExpandStart, ui.Point{X: 210, Y: 300})
	tt.Advance(300 * time.Millisecond)
	if sh.App.SidebarCompact.Peek() {
		t.Fatalf("expected SidebarCompact=false after dragging right past >138px threshold")
	}

	// Cmd+\ shortcut toggles left sidebar compact rail and back
	tt.Key(ui.Cmd, ui.KeyBackslash)
	tt.Advance(300 * time.Millisecond)
	if !sh.App.SidebarCompact.Peek() {
		t.Fatalf("expected Cmd+\\ to enter 92px compact rail")
	}
	tt.Key(ui.Cmd, ui.KeyBackslash)
	tt.Advance(300 * time.Millisecond)
	if sh.App.SidebarCompact.Peek() {
		t.Fatalf("expected second Cmd+\\ to restore expanded sidebar")
	}

	// 3. Independent Search modal opens on 🔍 click, filters bots, and closes on Escape
	if err := tt.Click("搜索"); err != nil {
		t.Fatalf("click 搜索: %v", err)
	}
	tt.Frame()
	if !sh.PaletteState.Open.Peek() {
		t.Fatalf("expected PaletteState.Open=true")
	}
	sh.PaletteState.Query.Set("Architect")
	tt.Frame()
	if !tt.HasText("Architect") {
		t.Fatalf("expected Architect visible when filtering by Architect")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if sh.PaletteState.Open.Peek() || sh.PaletteState.Query.Peek() != "" {
		t.Fatalf("expected Escape to close Search modal and clear query")
	}

	// 4. Inspector borderless sliding pill tabs & V5.9 Hero Avatar Popover 11-color picker
	sh.InspectorOpen.Set(true)
	tt.Advance(260 * time.Millisecond)
	if err := tt.Click("助手设置"); err != nil {
		t.Fatalf("click 助手设置 tab: %v", err)
	}
	tt.Frame()
	if sh.InspectorTab.Peek() != InspectorTabConfig {
		t.Fatalf("expected InspectorTabConfig after clicking 助手设置")
	}
	if err := tt.Click("更换头像与颜色"); err != nil {
		t.Fatalf("click 更换头像与颜色: %v", err)
	}
	tt.Frame()
	if err := tt.Click("颜色 星云紫"); err != nil {
		t.Fatalf("click 颜色 星云紫: %v", err)
	}
	tt.Frame()
	gotColor := ""
	for _, b := range sh.App.Bots.Peek() {
		if b.ID == "bot-1" {
			gotColor = b.AvatarColor
		}
	}
	if gotColor != "violet" {
		t.Fatalf("expected bot-1 synced AvatarColor='violet', got %q", gotColor)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if err := tt.Click("助手记忆"); err != nil {
		t.Fatalf("click 助手记忆 tab: %v", err)
	}
	tt.Frame()
	if sh.InspectorTab.Peek() != InspectorTabMemory {
		t.Fatalf("expected InspectorTabMemory after clicking 助手记忆")
	}

	// 5. Verify zero reactive hygiene violations across all V4.1 interactive motions
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked reads: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestHeadlessV41P1_TimelineZeroRebuildOnStreamFinishAndAppend(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-p11",
		Email:    "p11@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-p11", Name: "Fairy", IsDefault: true, LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-1")
	sh.App.Messages.Set([]protocol.MessageDTO{
		{ID: "m-u1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "第一轮提问", Status: protocol.MessageStatusCompleted, CreatedAt: now},
		{ID: "m-a1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "正在生成中…", Status: protocol.MessageStatusStreaming, CreatedAt: now.Add(time.Second)},
	})
	sh.App.StreamingBotIDs.Set(map[string]bool{"bot-1": true})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.Advance(300 * time.Millisecond)

	// 1. Stream finishes: m-a1 updates Content, Status, RecallMeta, MemoryEvents -> ZERO ui.List row remakes!
	beforeFinish := len(tt.Remakes())
	sh.App.Messages.Set([]protocol.MessageDTO{
		{ID: "m-u1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "第一轮提问", Status: protocol.MessageStatusCompleted, CreatedAt: now},
		{
			ID:      "m-a1",
			BotID:   "bot-1",
			Seq:     2,
			Role:    protocol.MessageRoleAssistant,
			Content: "第一轮完整回答内容",
			Status:  protocol.MessageStatusCompleted,
			RecallMeta: &protocol.RecallMetaDTO{
				ColdMemoryCount: 1,
				Summary:         "已召回 1 条冷记忆",
			},
			MemoryEvents: []protocol.MemoryEventDTO{
				{Action: protocol.MemoryActionCreate, Scope: protocol.MemoryScopeBot, Summary: "偏好简洁结论", CanRevert: true, RevisionID: "rev-1"},
			},
			CreatedAt: now.Add(time.Second),
		},
	})
	sh.App.StreamingBotIDs.Set(map[string]bool{})
	sh.App.ActiveRunVersion.Set(sh.App.ActiveRunVersion.Peek() + 1)
	tt.Frame()

	if !tt.HasText("第一轮完整回答内容") {
		t.Fatalf("expected finalized assistant message content, texts=%v", tt.Texts())
	}
	if tt.HasText("已召回 1 条冷记忆") || tt.HasText("偏好简洁结论") {
		t.Fatalf("V4.3 silent timeline must NOT render recall or memory whisper on stream finish, texts=%v", tt.Texts())
	}
	if tt.HasText("重新生成") {
		t.Fatalf("V4.2 must NOT render 重新生成 button")
	}
	for _, r := range tt.Remakes()[beforeFinish:] {
		if r.Remade() && (strings.Contains(r.At, "renderChatTimeline") || strings.Contains(r.At, "list.go") || strings.Contains(r.At, "virtual.go")) {
			t.Fatalf("existing timeline row was rebuilt on stream finish: %+v", r)
		}
	}

	// 2. Append a new turn (m-u2, m-a2) -> existing m-u1 & m-a1 rows MUST NOT be rebuilt!
	beforeAppend := len(tt.Remakes())
	sh.App.Messages.Set([]protocol.MessageDTO{
		{ID: "m-u1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "第一轮提问", Status: protocol.MessageStatusCompleted, CreatedAt: now},
		{
			ID:      "m-a1",
			BotID:   "bot-1",
			Seq:     2,
			Role:    protocol.MessageRoleAssistant,
			Content: "第一轮完整回答内容",
			Status:  protocol.MessageStatusCompleted,
			RecallMeta: &protocol.RecallMetaDTO{
				ColdMemoryCount: 1,
				Summary:         "已召回 1 条冷记忆",
			},
			MemoryEvents: []protocol.MemoryEventDTO{
				{Action: protocol.MemoryActionCreate, Scope: protocol.MemoryScopeBot, Summary: "偏好简洁结论", CanRevert: true, RevisionID: "rev-1"},
			},
			CreatedAt: now.Add(time.Second),
		},
		{ID: "m-u2", BotID: "bot-1", Seq: 3, Role: protocol.MessageRoleUser, Content: "第二轮追问", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(2 * time.Second)},
		{ID: "m-a2", BotID: "bot-1", Seq: 4, Role: protocol.MessageRoleAssistant, Content: "第二轮回复", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(3 * time.Second)},
	})
	tt.Advance(260 * time.Millisecond)

	if !tt.HasText("第一轮完整回答内容") || !tt.HasText("第二轮追问") || !tt.HasText("第二轮回复") {
		t.Fatalf("expected all 4 messages rendered after append, texts=%v", tt.Texts())
	}
	for _, r := range tt.Remakes()[beforeAppend:] {
		if r.Remade() && (strings.Contains(r.At, "renderChatTimeline") || strings.Contains(r.At, "list.go") || strings.Contains(r.At, "virtual.go")) {
			t.Fatalf("existing timeline rows were remade when appending new messages: %+v", r)
		}
	}
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked reads: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestHeadlessV41P1_InspectorHeroReactiveUpdatePreservesSettingsForm(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-p12",
		Email:    "p12@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-c1", UserID: "u-p12", Name: "旧助手名", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: false, LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-c1")
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabConfig)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.Advance(300 * time.Millisecond)

	// V5.9: Click Hero name to enter inline rename -> live preview updates sidebar/chat & keeps draft alive
	if err := tt.Click("编辑助手名称"); err != nil {
		t.Fatalf("click 编辑助手名称: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyRight)
	tt.Type("-草稿中")
	tt.Frame()
	if !tt.HasText("旧助手名-草稿中") {
		t.Fatalf("expected live preview draft in Hero inline rename, texts=%v", tt.Texts())
	}

	// Simulate background unread update on App.Bots -> sidebar updates reactively AND Hero inline draft stays preserved
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-c1", UserID: "u-p12", Name: "新助手名", AvatarIcon: "compass", AvatarColor: "sky", UnreadCount: 4, IsDefault: false, LastMessageAt: &now},
	})
	tt.Frame()

	if !tt.HasText("新助手名") {
		t.Fatalf("expected sidebar/chat to reactively display 新助手名, texts=%v", tt.Texts())
	}
	if !tt.HasText("旧助手名-草稿中") {
		t.Fatalf("expected Hero inline rename draft preserved across background unread update, texts=%v", tt.Texts())
	}

	// Open delete confirmation dialog: clicking blurs Hero inline input, PATCH fails against offline test URL,
	// so rollback restores lastSaved "旧助手名" in Hero & delete dialog!
	if err := tt.Click("删除助手"); err != nil {
		t.Fatalf("click 删除助手: %v", err)
	}
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("删除助手「旧助手名」？") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("删除助手「旧助手名」？") {
		t.Fatalf("expected delete dialog title rolled back to 旧助手名 after failed PATCH, texts=%v", tt.Texts())
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("click 取消: %v", err)
	}
	tt.Frame()

	// Now with inline rename closed, simulate remote rename -> delete dialog reactively reflects 新助手名
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-c1", UserID: "u-p12", Name: "新助手名", AvatarIcon: "compass", AvatarColor: "sky", UnreadCount: 5, IsDefault: false, LastMessageAt: &now},
	})
	tt.Frame()
	if err := tt.Click("删除助手"); err != nil {
		t.Fatalf("click 删除助手 after remote rename: %v", err)
	}
	tt.Frame()
	if !tt.HasText("删除助手「新助手名」？") {
		t.Fatalf("expected delete dialog title to reflect renamed bot 新助手名, texts=%v", tt.Texts())
	}
}

func TestHeadlessV41P1_SidebarBotListZeroRebuildOnBotSwitch(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-p13",
		Email:    "p13@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-p13", Name: "Fairy", IsDefault: true, IsPinned: true, LastMessagePreview: "置顶会话", LastMessageAt: &now},
		{ID: "bot-2", UserID: "u-p13", Name: "Architect", LastMessagePreview: "架构评审", LastMessageAt: &now},
		{ID: "bot-3", UserID: "u-p13", Name: "Writer", LastMessagePreview: "写作润色", LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	if uiCtx != nil {
		uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	}
	tt.Advance(300 * time.Millisecond)

	// Switch selected bot from bot-1 -> bot-2: sidebar rows MUST NOT be remade!
	beforeSwitch := len(tt.Remakes())
	sh.App.SelectedBotID.Set("bot-2")
	tt.Advance(250 * time.Millisecond)

	for _, r := range tt.Remakes()[beforeSwitch:] {
		if r.Remade() && strings.Contains(r.At, "sidebar.go") {
			t.Fatalf("sidebar bot list rebuilt on SelectedBotID switch (breaks #3 180ms transition): %+v", r)
		}
	}

	// Verify V6.0 borderless soft-mist selected highlight visually moved to bot-2 and left bot-1
	img := tt.Image()
	bot1Rect, ok1 := tt.Find("Fairy")
	bot2Rect, ok2 := tt.Find("Architect")
	if !ok1 || !ok2 {
		t.Fatalf("expected Fairy and Architect rows in sidebar, ok1=%v ok2=%v", ok1, ok2)
	}
	// Sample inside left edge of bot-2's row (#F3F3F5 blended with RGBA(0,0,0,0.075) -> ~{225,225,227})
	px2 := img.RGBAAt(14, int(bot2Rect.Y+bot2Rect.H/2))
	if absDiffU8(px2.R, 225) > 3 || absDiffU8(px2.G, 225) > 3 || absDiffU8(px2.B, 227) > 3 {
		t.Fatalf("expected selected bot-2 soft-mist highlight ~{225 225 227} in Light theme, got RGBA=%v", px2)
	}
	// Unselected bot-1 row should sit on V6.0 sidebar #F3F3F5
	px1 := img.RGBAAt(14, int(bot1Rect.Y+bot1Rect.H/2))
	if px1.R != 0xF3 || px1.G != 0xF3 || px1.B != 0xF5 {
		t.Fatalf("expected unselected bot-1 row background #F3F3F5 in Light theme, got RGBA=%v", px1)
	}

	// Updating unread count & preview on bot-3 must also update text with ZERO sidebar row rebuilds
	beforeUpdate := len(tt.Remakes())
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-p13", Name: "Fairy", IsDefault: true, IsPinned: true, LastMessagePreview: "置顶会话", LastMessageAt: &now},
		{ID: "bot-2", UserID: "u-p13", Name: "Architect", LastMessagePreview: "架构评审", LastMessageAt: &now},
		{ID: "bot-3", UserID: "u-p13", Name: "Writer", UnreadCount: 2, LastMessagePreview: "最新润色稿", LastMessageAt: &now},
	})
	tt.Frame()
	if !tt.HasText("最新润色稿") {
		t.Fatalf("expected updated bot-3 preview 最新润色稿, texts=%v", tt.Texts())
	}
	for _, r := range tt.Remakes()[beforeUpdate:] {
		if r.Remade() && strings.Contains(r.At, "sidebar.go") {
			t.Fatalf("sidebar row rebuilt on unread/preview update: %+v", r)
		}
	}
}

func TestHeadlessV41P1_MemoryCapacityBarZeroRebuildAndReactiveText(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-p14",
		Email:    "p14@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-p14", Name: "Fairy", IsDefault: true, LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-1")
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabMemory)
	sh.App.BotMemory.Budget.Set(protocol.MemoryBudgetDTO{
		UsedTokens: 500,
		MaxTokens:  2500,
		UsedCount:  4,
		UsageRatio: 0.20,
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.Advance(300 * time.Millisecond)

	// V2.16: Memory capacity progress bar & warning banners are completely removed across all budget states with ZERO remakes.
	if tt.HasText("tokens") || tt.HasText("500 / 2500") || tt.HasText("记忆快满了") || tt.HasText("记忆已满") || tt.HasText("记忆容量") {
		t.Fatalf("V2.16 must NOT render memory capacity UI below 80%%, texts=%v", tt.Texts())
	}
	if _, ok := tt.Find("记忆容量进度"); ok {
		t.Fatalf("V2.16 must NOT render capacity bar fill node 记忆容量进度")
	}

	// Update budget -> 84% -> still ZERO capacity bar/warning text & ZERO remakes in sheet_memory.go!
	beforeWarn := len(tt.Remakes())
	sh.App.BotMemory.Budget.Set(protocol.MemoryBudgetDTO{
		UsedTokens: 2100,
		MaxTokens:  2500,
		UsedCount:  18,
		MaxCount:   100,
		UsageRatio: 0.84,
		Warning:    true,
	})
	tt.Advance(300 * time.Millisecond)

	if tt.HasText("记忆快满了") || tt.HasText("tokens") || tt.HasText("80%") {
		t.Fatalf("V2.16 must NOT render 80-99%% warning text, texts=%v", tt.Texts())
	}
	if _, ok := tt.Find("记忆容量进度"); ok {
		t.Fatalf("V2.16 must NOT render 记忆容量进度 at 84%%")
	}
	for _, r := range tt.Remakes()[beforeWarn:] {
		if r.Remade() && strings.Contains(r.At, "sheet_memory.go") {
			t.Fatalf("memory panel rebuilt on Budget update: %+v", r)
		}
	}

	// Update budget -> 106% -> still ZERO capacity bar/warning text & ZERO remakes!
	beforeFull := len(tt.Remakes())
	sh.App.BotMemory.Budget.Set(protocol.MemoryBudgetDTO{
		UsedTokens:   2650,
		MaxTokens:    2500,
		UsedCount:    24,
		MaxCount:     100,
		UsageRatio:   1.06,
		InSoftBuffer: true,
	})
	tt.Advance(300 * time.Millisecond)

	if tt.HasText("记忆已满") || tt.HasText("tokens") {
		t.Fatalf("V2.16 must NOT render full capacity banner, texts=%v", tt.Texts())
	}
	for _, r := range tt.Remakes()[beforeFull:] {
		if r.Remade() && strings.Contains(r.At, "sheet_memory.go") {
			t.Fatalf("memory panel rebuilt on soft-buffer transition: %+v", r)
		}
	}
}

func TestHeadlessV41P2_ResizerCleanupNarrowHeaderNoOverlapAndPaletteGuard(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-p2",
		Email:    "p2@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Models.Set([]protocol.ModelDTO{
		{ID: "m-long", DisplayName: "Claude Sonnet 4 Extended Thinking", IsDefault: true, IsEnabled: true},
	})
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-p2", Name: "超级无敌长的架构评审与代码诊断助手", AvatarIcon: "terminal", AvatarColor: "sky", IsDefault: true, LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Advance(300 * time.Millisecond)

	// --- P2-1: Mid-drag Cmd+\ toggle and route change must clean up SidebarDragging & persist width ---
	resizerRect, ok := tt.Find("调整侧边栏宽度")
	if !ok {
		t.Fatalf("expected sidebar resizer handle")
	}
	startPt := ui.Point{X: resizerRect.X + resizerRect.W/2, Y: 300}
	tt.PressButton(startPt, 0, 1)
	tt.MoveTo(ui.Point{X: startPt.X + 50, Y: 300})
	if !sh.SidebarDragging.Peek() {
		t.Fatalf("expected SidebarDragging=true during active drag")
	}
	// Toggle compact rail via Cmd+\ WITHOUT releasing mouse button
	tt.Key(ui.Cmd, ui.KeyBackslash)
	tt.Advance(300 * time.Millisecond)
	if sh.SidebarDragging.Peek() {
		t.Fatalf("expected ToggleSidebar to clear SidebarDragging when toggling compact rail mid-drag")
	}
	if !sh.App.SidebarCompact.Peek() {
		t.Fatalf("expected SidebarCompact=true after Cmd+\\")
	}
	prefs, err := sh.App.Store.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs after mid-drag toggle: %v", err)
	}
	if prefs.SidebarWidth < 305 || prefs.SidebarWidth > 315 {
		t.Fatalf("expected mid-drag clamped width (~310) persisted on toggle, got %.1f", prefs.SidebarWidth)
	}
	tt.ReleaseButton(ui.Point{X: startPt.X + 50, Y: 300}, 0)

	// Re-expand, start drag again, and switch route to RouteSettings mid-drag -> OnCleanup must clear SidebarDragging
	tt.Key(ui.Cmd, ui.KeyBackslash)
	tt.Advance(300 * time.Millisecond)
	resizerRect2, ok := tt.Find("调整侧边栏宽度")
	if !ok {
		t.Fatalf("expected sidebar resizer handle after re-expand")
	}
	startPt2 := ui.Point{X: resizerRect2.X + resizerRect2.W/2, Y: 300}
	tt.PressButton(startPt2, 0, 1)
	tt.MoveTo(ui.Point{X: startPt2.X + 10, Y: 300})
	if !sh.SidebarDragging.Peek() {
		t.Fatalf("expected SidebarDragging=true before route switch")
	}
	sh.ActiveRoute.Set(RouteSettings)
	tt.Frame()
	if sh.SidebarDragging.Peek() {
		t.Fatalf("expected OnCleanup to clear SidebarDragging when leaving RouteChat mid-drag")
	}
	// Release pointer cleanly
	tt.ReleaseButton(ui.Point{X: startPt2.X + 10, Y: 300}, 0)

	// --- P2-3: Command Palette toggle_sidebar / toggle_inspector guarded outside RouteChat ---
	compactBefore := sh.App.SidebarCompact.Peek()
	inspectorBefore := sh.InspectorOpen.Peek()
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Frame()
	if err := tt.Click("切换左栏图标模式"); err != nil {
		t.Fatalf("click palette 切换左栏图标模式 in RouteSettings: %v", err)
	}
	tt.Frame()
	if sh.App.SidebarCompact.Peek() != compactBefore {
		t.Fatalf("palette action:toggle_sidebar must be a no-op outside RouteChat")
	}
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Frame()
	if err := tt.Click("切换右侧栏"); err != nil {
		t.Fatalf("click palette 切换右侧栏 in RouteSettings: %v", err)
	}
	tt.Frame()
	if sh.InspectorOpen.Peek() != inspectorBefore {
		t.Fatalf("palette action:toggle_inspector must be a no-op outside RouteChat")
	}

	// Return to RouteChat: palette action:toggle_sidebar works normally
	sh.ActiveRoute.Set(RouteChat)
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Frame()
	if err := tt.Click("切换左栏图标模式"); err != nil {
		t.Fatalf("click palette 切换左栏图标模式 in RouteChat: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	if sh.App.SidebarCompact.Peek() == compactBefore {
		t.Fatalf("expected palette action:toggle_sidebar to toggle compact rail in RouteChat")
	}

	// --- P2-2: 920px narrow window + 360px sidebar + open Inspector -> Bot pill stays cleanly inside chat column ---
	_ = sh.App.SetSidebarState(model.MaxSidebarWidth, false) // 360px expanded
	tt.Resize(920, 760)
	sh.InspectorOpen.Set(true)
	tt.Advance(300 * time.Millisecond)

	pillRect, okPill := tt.Find("切换右侧详情")
	_, okClose := tt.Find("收起右侧栏")
	if !okPill || !okClose {
		t.Fatalf("expected floating bot pill & inspector close button at 920px, okPill=%v okClose=%v", okPill, okClose)
	}
	if _, ok := tt.Find("查找"); ok {
		t.Fatalf("V4.2 must NOT render top-right floating 查找 button")
	}
	if _, ok := tt.Find("展开右侧栏"); ok {
		t.Fatalf("V4.2 must NOT render top-right floating 展开右侧栏 button")
	}
	inspRect, okInsp := tt.Find("右侧详情栏")
	if !okInsp {
		t.Fatalf("expected 右侧详情栏 rect at 920px")
	}
	if pillRect.X < model.MaxSidebarWidth || pillRect.X+pillRect.W > inspRect.X+0.5 {
		t.Fatalf("narrow header overflow: bot pill %+v exceeds center chat bounds [%.0f, %.0f]", pillRect, model.MaxSidebarWidth, inspRect.X)
	}

	// Also verify compact rail (92px) at 920px keeps Bot pill cleanly inside [92, inspRect2.X]
	_ = sh.App.SetSidebarCompact(true)
	tt.Advance(300 * time.Millisecond)
	pillRect2, okPill2 := tt.Find("切换右侧详情")
	inspRect2, okInsp2 := tt.Find("右侧详情栏")
	if !okPill2 || !okInsp2 {
		t.Fatalf("expected bot pill & inspector at 920px compact rail")
	}
	if pillRect2.X < model.CompactSidebarWidth || pillRect2.X+pillRect2.W > inspRect2.X+0.5 {
		t.Fatalf("narrow compact header overflow: bot pill %+v exceeds center chat bounds [%.0f, %.0f]", pillRect2, model.CompactSidebarWidth, inspRect2.X)
	}

	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites in P2 test: %v", ow)
	}
}

func TestHeadlessV42_AllTenChangesAndCompactRailCalibration(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-v42",
		Email:    "v42@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Models.Set([]protocol.ModelDTO{
		{ID: "m-sonnet", DisplayName: "Claude Sonnet 4", IsDefault: true, IsEnabled: true},
	})
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-v42", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, IsPinned: true, LastMessageAt: &now},
		{ID: "bot-2", UserID: "u-v42", Name: "Architect", AvatarIcon: "terminal", AvatarColor: "sky", UnreadCount: 2, LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-1")
	sh.App.Messages.Set([]protocol.MessageDTO{
		{ID: "m-u1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "你好", Status: protocol.MessageStatusFailed, CreatedAt: now},
		{ID: "m-a1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "欢迎体验 V4.2", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(time.Second)},
	})
	sh.App.RetryableMsgIDs.Set(map[string]bool{"m-u1": true})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	if uiCtx != nil {
		uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	}
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// Item #1: Instant 0ms view switch Chat <-> Settings <-> Admin (no fade-in delay on immediate Frame)
	sh.ActiveRoute.Set(RouteSettings)
	tt.Frame()
	if !tt.HasText("记忆") || !tt.HasText("通用") {
		t.Fatalf("expected Settings view rendered immediately (0ms) on RouteSettings switch, texts=%v", tt.Texts())
	}
	sh.ActiveRoute.Set(RouteAdmin)
	tt.Frame()
	if !tt.HasText("模型") || !tt.HasText("用户") {
		t.Fatalf("expected Admin view rendered immediately (0ms) on RouteAdmin switch")
	}
	sh.ActiveRoute.Set(RouteChat)
	tt.Frame()
	if !tt.HasText("欢迎体验 V4.2") {
		t.Fatalf("expected Chat view rendered immediately (0ms) on RouteChat switch")
	}

	// Item #2: NO 1px top divider border above sidebar bottom footer (expanded mode)
	settingsBtnRect, ok := tt.Find("设置")
	if !ok {
		t.Fatalf("expected expanded sidebar footer 设置 button")
	}
	imgExp := tt.Image()
	// Scan 20px band directly above footer container (footer has 8px top padding above button)
	// Every pixel along x=120 above the footer must be sidebar bg (#F4F4F4), never border gray (#E5E5E5).
	for y := int(settingsBtnRect.Y) - 16; y <= int(settingsBtnRect.Y)-6; y++ {
		if y <= 0 {
			continue
		}
		px := imgExp.RGBAAt(120, y)
		if px.R == 0xE5 && px.G == 0xE5 && px.B == 0xE5 {
			t.Fatalf("unexpected 1px sidebar footer divider border detected at (120,%d) in expanded mode: RGBA=%v", y, px)
		}
	}

	// Item #3: NO Fairy brand centerpiece above bot list (pinned card starts immediately below 52px top bar;
	// in V6.2 its 58px big icon sits above the "Fairy" label, so label Y sits around ~130-140px, never below a brand header).
	firstBotRect, ok := tt.Find("Fairy")
	if !ok {
		t.Fatalf("expected Fairy bot item in expanded sidebar")
	}
	if firstBotRect.Y > 145 {
		t.Fatalf("expected first bot label immediately below 52px top bar + 58px pinned icon (no brand centerpiece), got Y=%.1f", firstBotRect.Y)
	}

	// Item #7: Open Inspector and verify top bar has ONLY 收起右侧栏 (×), NO top-left gear button
	sh.InspectorOpen.Set(true)
	tt.Advance(260 * time.Millisecond)
	closeInspRect, ok := tt.Find("收起右侧栏")
	if !ok {
		t.Fatalf("expected Inspector 收起右侧栏 (×) button")
	}
	if closeInspRect.X < 1200 {
		t.Fatalf("expected 收起右侧栏 right-aligned in Inspector top bar, got %+v", closeInspRect)
	}
	if _, ok := tt.Find("快捷设置"); ok {
		t.Fatalf("V4.2 Inspector top bar must NOT have a gear icon button")
	}

	// Item #5 & #6: Centered Bot pill shows ONLY Bot icon + Bot name (no model name) and toggles Inspector on click;
	// NO top-right 查找 or 展开右侧栏 circle buttons; ⌘F still opens in-chat search!
	if _, ok := tt.Find("查找"); ok {
		t.Fatalf("V4.2 must NOT render top-right floating 查找 button")
	}
	if _, ok := tt.Find("展开右侧栏"); ok {
		t.Fatalf("V4.2 must NOT render top-right floating 展开右侧栏 button")
	}
	if err := tt.Click("切换右侧详情"); err != nil {
		t.Fatalf("click centered Bot pill to close Inspector: %v", err)
	}
	tt.Advance(260 * time.Millisecond)
	if sh.InspectorOpen.Peek() {
		t.Fatalf("expected Inspector closed after clicking centered Bot pill")
	}
	// With Inspector closed, model display name must NOT appear anywhere in chat header/canvas!
	if tt.HasText("Claude Sonnet 4") {
		t.Fatalf("V4.2 centered Bot pill must NOT display model name, texts=%v", tt.Texts())
	}
	// Even when Inspector is closed, top-right 展开右侧栏 must remain absent
	if _, ok := tt.Find("展开右侧栏"); ok {
		t.Fatalf("V4.2 must NOT render 展开右侧栏 even when Inspector is closed")
	}
	// Clicking Bot pill again reopens Inspector
	if err := tt.Click("切换右侧详情"); err != nil {
		t.Fatalf("click centered Bot pill to reopen Inspector: %v", err)
	}
	tt.Advance(260 * time.Millisecond)
	if !sh.InspectorOpen.Peek() {
		t.Fatalf("expected Inspector reopened after second click on centered Bot pill")
	}
	// Cmd+F still opens in-chat search capsule cleanly
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Advance(220 * time.Millisecond)
	if !sh.ChatSearchOpen.Peek() || !tt.HasText("关闭查找") {
		t.Fatalf("expected Cmd+F to still open in-chat search capsule")
	}
	_ = tt.Click("关闭查找")
	tt.Frame()

	// Item #10: NO 重新生成 anywhere; 重试 on failed user message preserved
	if tt.HasText("重新生成") {
		t.Fatalf("V4.2 must NOT render 重新生成 button")
	}
	if !tt.HasText("重试") {
		t.Fatalf("V4.2 must preserve 重试 button on failed user message")
	}

	// Item #4 + Latest 88px Compact Rail Calibration (macOS):
	// Enter compact rail -> top has ZERO buttons (46px safe area only); bottom stacks + -> 🔍 -> ⊞ -> 32px user avatar with NO divider!
	sh.ToggleSidebar()
	tt.Advance(300 * time.Millisecond)

	railRect, ok := tt.Find("左侧边栏")
	if !ok || railRect.W < 90 || railRect.W > 94 {
		t.Fatalf("expected 92px compact rail width, got ok=%v rect=%+v", ok, railRect)
	}
	plusRect, okPlus := tt.Find("新建助手")
	searchRect, okSearch := tt.Find("搜索")
	connRect, okConn := tt.Find("连接")
	adminRect, okAdmin := tt.Find("管理后台")
	avatarRect, okAvatar := tt.Find("设置")
	if !okPlus || !okSearch || !okConn || !okAdmin || !okAvatar {
		t.Fatalf("expected compact rail footer buttons (+, 🔍, ⊞, 🛡, avatar), got plus=%v search=%v conn=%v admin=%v avatar=%v",
			okPlus, okSearch, okConn, okAdmin, okAvatar)
	}
	// Top of 92px rail must NOT contain + or 🔍 (both moved to bottom footer!)
	if plusRect.Y < 500 || searchRect.Y < 500 {
		t.Fatalf("expected + and 🔍 at bottom footer of 92px rail (Y>=500), got plus=%+v search=%+v", plusRect, searchRect)
	}
	// Exact vertical order in bottom footer: + < 🔍 < ⊞ 连接 < 🛡 管理后台 < user avatar
	if !(plusRect.Y < searchRect.Y && searchRect.Y < connRect.Y && connRect.Y < adminRect.Y && adminRect.Y < avatarRect.Y) {
		t.Fatalf("expected exact compact rail footer vertical order (+ < 🔍 < ⊞ < 🛡 < avatar), got Y=%.1f, %.1f, %.1f, %.1f, %.1f",
			plusRect.Y, searchRect.Y, connRect.Y, adminRect.Y, avatarRect.Y)
	}
	// Centered horizontally inside 92px rail (center ≈ 46px)
	for name, r := range map[string]ui.Rect{"+": plusRect, "🔍": searchRect, "⊞": connRect, "🛡": adminRect, "avatar": avatarRect} {
		cx := r.X + r.W/2
		if cx < 42 || cx > 50 {
			t.Fatalf("expected compact rail button %s centered near x=46, got cx=%.1f (%+v)", name, cx, r)
		}
	}
	// No 1px footer top border in compact rail mode either
	imgRail := tt.Image()
	for y := int(plusRect.Y) - 14; y <= int(plusRect.Y)-3; y++ {
		px := imgRail.RGBAAt(46, y)
		if px.R == 0xE5 && px.G == 0xE5 && px.B == 0xE5 {
			t.Fatalf("unexpected footer divider border at (46,%d) in 92px compact rail: RGBA=%v", y, px)
		}
	}

	// RBAC check in 92px compact rail: normal RoleUser sees 连接 but must NOT see 管理后台 (🛡)
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-normal",
		Email:    "user@fairy.test",
		Nickname: "Normal",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	tt.Frame()
	if _, ok := tt.Find("管理后台"); ok {
		t.Fatalf("normal RoleUser must NOT see 管理后台 icon in 92px compact rail")
	}
	if _, ok := tt.Find("连接"); !ok {
		t.Fatalf("normal RoleUser must see 连接 icon in 92px compact rail")
	}

	// Clicking 🔍 in 92px compact rail opens independent Search modal WITHOUT expanding sidebar!
	if err := tt.Click("搜索"); err != nil {
		t.Fatalf("click 搜索 in 92px compact rail: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	if !sh.App.SidebarCompact.Peek() {
		t.Fatalf("expected clicking 🔍 in compact rail to keep SidebarCompact=true")
	}
	if !sh.PaletteState.Open.Peek() {
		t.Fatalf("expected clicking 🔍 in compact rail to open independent Search modal")
	}
	sh.PaletteState.Open.Set(false)
	tt.Frame()

	// Verify Windows 92px compact rail calibration too: 14px top breathing space, zero top buttons, bottom vertical stack
	shWin := newTestShell(t)
	shWin.PlatformOS = "windows"
	shWin.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-win",
		Email:    "win@fairy.test",
		Nickname: "WinOwner",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	shWin.App.Gate.Set(model.GateReady)
	shWin.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-win", Name: "Fairy", IsDefault: true, LastMessageAt: &now},
	})
	shWin.App.SelectedBotID.Set("bot-1")
	_ = shWin.App.SetSidebarCompact(true)
	ttWin := ui.NewTester(func() { renderRootView(shWin) }, 1280, 820)
	ttWin.Frame()
	winPlus, okWP := ttWin.Find("新建助手")
	winSearch, okWS := ttWin.Find("搜索")
	winConn, okWC := ttWin.Find("连接")
	winAdmin, okWA := ttWin.Find("管理后台")
	winAvatar, okWV := ttWin.Find("设置")
	if !okWP || !okWS || !okWC || !okWA || !okWV {
		t.Fatalf("expected Windows 92px rail footer stack (+, 🔍, ⊞, 🛡, avatar), got %v/%v/%v/%v/%v", okWP, okWS, okWC, okWA, okWV)
	}
	if winPlus.Y < 500 || !(winPlus.Y < winSearch.Y && winSearch.Y < winConn.Y && winConn.Y < winAdmin.Y && winAdmin.Y < winAvatar.Y) {
		t.Fatalf("unexpected Windows 92px rail footer order: Y=%.1f, %.1f, %.1f, %.1f, %.1f", winPlus.Y, winSearch.Y, winConn.Y, winAdmin.Y, winAvatar.Y)
	}

	// Verify zero reactive hygiene issues
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked reads: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestHeadlessV42_ComposerNoFocusRingAndVerticalCentering(t *testing.T) {
	for _, tc := range []struct {
		name          string
		theme         *ui.Theme
		bgR, bgG, bgB uint8
	}{
		{"Light", buildMacLightTheme(ui.Preferences{}), 0xFF, 0xFF, 0xFF},
		{"Dark", buildMacDarkTheme(ui.Preferences{}), 0x1F, 0x1F, 0x1F},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			now := time.Now().UTC()

			sh.App.CurrentUser.Set(&protocol.UserDTO{
				ID:       "u-comp",
				Email:    "comp@fairy.test",
				Nickname: "Zane",
				Role:     protocol.RoleUser,
				Status:   protocol.UserStatusActive,
			})
			sh.App.Gate.Set(model.GateReady)
			sh.App.Bots.Set([]protocol.BotDTO{
				{ID: "bot-1", UserID: "u-comp", Name: "Fairy", IsDefault: true, LastMessageAt: &now},
			})
			sh.App.SelectedBotID.Set("bot-1")

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				}
				renderRootView(sh)
			}, 1280, 820)
			if uiCtx != nil {
				uiCtx.SetTheme(tc.theme)
			}
			tt.Advance(300 * time.Millisecond)

			capsuleRect, okCap := tt.Find("消息输入框容器")
			sendRect, okSend := tt.Find("发送")
			if !okCap || !okSend {
				t.Fatalf("expected composer capsule and send button, okCap=%v okSend=%v", okCap, okSend)
			}

			// Helper: measure pixel vertical bounding box of non-background glyphs inside the text area region
			measureTextCenterY := func(img *image.RGBA) (minY, maxY int, centerY float64, count int) {
				minY = 999999
				maxY = -1
				// Scan strictly inside the flat horizontal text region (past Radius=24 left curve, left of Send button)
				x0 := int(capsuleRect.X) + 28
				x1 := int(sendRect.X) - 10
				y0 := int(capsuleRect.Y) + 4
				y1 := int(capsuleRect.Y+capsuleRect.H) - 4
				for y := y0; y <= y1; y++ {
					for x := x0; x <= x1; x++ {
						px := img.RGBAAt(x, y)
						dr := int(px.R) - int(tc.bgR)
						dg := int(px.G) - int(tc.bgG)
						db := int(px.B) - int(tc.bgB)
						if dr < 0 {
							dr = -dr
						}
						if dg < 0 {
							dg = -dg
						}
						if db < 0 {
							db = -db
						}
						if dr+dg+db > 36 {
							count++
							if y < minY {
								minY = y
							}
							if y > maxY {
								maxY = y
							}
						}
					}
				}
				if count > 0 {
					centerY = float64(minY+maxY) / 2.0
				}
				return
			}

			// Item #8: Capture border pixels BEFORE focusing the composer input
			beforeImg := tt.Image()
			capCenterX := int(capsuleRect.X + capsuleRect.W/2)
			topBorderBefore := beforeImg.RGBAAt(capCenterX, int(capsuleRect.Y))
			botBorderBefore := beforeImg.RGBAAt(capCenterX, int(capsuleRect.Y+capsuleRect.H)-1)
			outerTopBefore := beforeImg.RGBAAt(capCenterX, int(capsuleRect.Y)-2)

			// Item #9 (Placeholder): Verify placeholder text is vertically centered with Send button & capsule
			pMinY, pMaxY, pCenterY, pCount := measureTextCenterY(beforeImg)
			sendCenterY := float64(sendRect.Y) + float64(sendRect.H)/2.0
			capCenterY := float64(capsuleRect.Y) + float64(capsuleRect.H)/2.0
			t.Logf("[%s] placeholder glyphY=[%d..%d] center=%.2f sendCenter=%.2f capCenter=%.2f diff=%.2f",
				tc.name, pMinY, pMaxY, pCenterY, sendCenterY, capCenterY, pCenterY-sendCenterY)
			if pCount < 10 {
				t.Fatalf("expected rendered placeholder pixels in composer, got count=%d", pCount)
			}
			if diff := pCenterY - sendCenterY; diff < -2.0 || diff > 2.0 {
				t.Fatalf("placeholder text NOT vertically centered: glyphY=[%d..%d] center=%.2f vs sendCenter=%.2f (capCenter=%.2f, diff=%.2f)",
					pMinY, pMaxY, pCenterY, sendCenterY, capCenterY, diff)
			}

			// Focus the composer by clicking inside the text area
			clickPt := ui.Point{X: capsuleRect.X + 40, Y: capsuleRect.Y + capsuleRect.H/2}
			tt.PressButton(clickPt, 0, 1)
			tt.ReleaseButton(clickPt, 0)
			tt.Advance(220 * time.Millisecond)

			afterFocusImg := tt.Image()
			topBorderAfter := afterFocusImg.RGBAAt(capCenterX, int(capsuleRect.Y))
			botBorderAfter := afterFocusImg.RGBAAt(capCenterX, int(capsuleRect.Y+capsuleRect.H)-1)
			outerTopAfter := afterFocusImg.RGBAAt(capCenterX, int(capsuleRect.Y)-2)

			if topBorderBefore != topBorderAfter || botBorderBefore != botBorderAfter || outerTopBefore != outerTopAfter {
				t.Fatalf("Item #8 violation: composer border/outer ring changed on focus! before=(top:%v bot:%v out:%v) after=(top:%v bot:%v out:%v)",
					topBorderBefore, botBorderBefore, outerTopBefore, topBorderAfter, botBorderAfter, outerTopAfter)
			}

			// Item #9 (Typed single-line text): Type mixed CJK + Latin text and verify vertical centering
			sh.App.ComposerText.Set("你好 Fairy 123")
			tt.Frame()
			typedImg := tt.Image()
			tMinY, tMaxY, tCenterY, tCount := measureTextCenterY(typedImg)
			t.Logf("[%s] typed glyphY=[%d..%d] center=%.2f sendCenter=%.2f capCenter=%.2f diff=%.2f",
				tc.name, tMinY, tMaxY, tCenterY, sendCenterY, capCenterY, tCenterY-sendCenterY)
			if tCount < 10 {
				t.Fatalf("expected rendered typed text pixels in composer, got count=%d", tCount)
			}
			if diff := tCenterY - sendCenterY; diff < -2.0 || diff > 2.0 {
				t.Fatalf("typed text NOT vertically centered: glyphY=[%d..%d] center=%.2f vs sendCenter=%.2f (capCenter=%.2f, diff=%.2f)",
					tMinY, tMaxY, tCenterY, sendCenterY, capCenterY, diff)
			}

			// Item #9 (Multi-line expansion): Verify 3 lines expand smoothly without clipping and Send button stays bottom-aligned
			singleH := capsuleRect.H
			sh.App.ComposerText.Set("第一行内容\n第二行内容\n第三行内容")
			tt.Frame()
			multiCap, okMulti := tt.Find("消息输入框容器")
			multiSend, okMultiSend := tt.Find("发送")
			if !okMulti || !okMultiSend {
				t.Fatalf("expected multi-line composer capsule and send button")
			}
			if multiCap.H < singleH+32 {
				t.Fatalf("expected multi-line composer height to expand by >=32px from %.1f, got %.1f", singleH, multiCap.H)
			}
			// Send button should remain near bottom edge of capsule (7px bottom inset = 1px border + 6px padding)
			bottomGap := (multiCap.Y + multiCap.H) - (multiSend.Y + multiSend.H)
			if bottomGap < 5 || bottomGap > 9 {
				t.Fatalf("expected Send button bottom-aligned inside multi-line capsule (gap ~7px), got %.1f", bottomGap)
			}
		})
	}
}

func TestHeadlessV42_P1_SidebarDragNoOscillationAcrossHysteresisBand(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-drag",
		Email:    "drag@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-drag", Name: "Fairy", IsDefault: true, LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// Direction 1: Start from expanded (240px), drag smoothly left pixel-by-pixel across 148..120 -> MUST flip ONCE at 147px with ZERO rebounds!
	resizerRect, ok := tt.Find("调整侧边栏宽度")
	if !ok {
		t.Fatalf("expected sidebar resizer handle")
	}
	startX := resizerRect.X + resizerRect.W/2
	tt.PressButton(ui.Point{X: startX, Y: 300}, 0, 1)

	prevCompact := sh.App.SidebarCompact.Peek()
	transitions := 0
	for targetW := 165; targetW >= 115; targetW-- {
		x := startX + (float32(targetW) - model.DefaultSidebarWidth)
		tt.MoveTo(ui.Point{X: x, Y: 300})
		tt.Frame()
		cur := sh.App.SidebarCompact.Peek()
		if cur != prevCompact {
			transitions++
			if targetW != 155 || !cur {
				t.Fatalf("unexpected collapse transition at targetW=%d: prev=%v cur=%v transitions=%d", targetW, prevCompact, cur, transitions)
			}
			prevCompact = cur
		}
	}
	tt.ReleaseButton(ui.Point{X: startX + (115 - model.DefaultSidebarWidth), Y: 300}, 0)
	tt.Advance(300 * time.Millisecond)

	if transitions != 1 || !sh.App.SidebarCompact.Peek() {
		t.Fatalf("expected exactly 1 collapse transition and final SidebarCompact=true, got transitions=%d compact=%v", transitions, sh.App.SidebarCompact.Peek())
	}

	// Direction 2: Start from 92px compact rail, drag smoothly right pixel-by-pixel across 115..210 -> MUST flip ONCE at 139px (V5.9 >138px threshold) with ZERO rebounds!
	resizerRect2, ok := tt.Find("调整侧边栏宽度")
	if !ok {
		t.Fatalf("expected sidebar resizer handle in compact rail")
	}
	startX2 := resizerRect2.X + resizerRect2.W/2
	tt.PressButton(ui.Point{X: startX2, Y: 300}, 0, 1)

	prevCompact = sh.App.SidebarCompact.Peek()
	transitions = 0
	for targetW := 115; targetW <= 210; targetW++ {
		x := startX2 + (float32(targetW) - model.CompactSidebarWidth)
		tt.MoveTo(ui.Point{X: x, Y: 300})
		tt.Frame()
		cur := sh.App.SidebarCompact.Peek()
		if cur != prevCompact {
			transitions++
			if targetW != 139 || cur {
				t.Fatalf("unexpected expand transition at targetW=%d: prev=%v cur=%v transitions=%d", targetW, prevCompact, cur, transitions)
			}
			prevCompact = cur
		}
	}
	tt.ReleaseButton(ui.Point{X: startX2 + (210 - model.CompactSidebarWidth), Y: 300}, 0)
	tt.Advance(300 * time.Millisecond)

	if transitions != 1 || sh.App.SidebarCompact.Peek() {
		t.Fatalf("expected exactly 1 expand transition and final SidebarCompact=false, got transitions=%d compact=%v", transitions, sh.App.SidebarCompact.Peek())
	}
	if w := sh.App.SidebarWidth.Peek(); w < 205 || w > 215 {
		t.Fatalf("expected final restored width ~210px, got %.1f", w)
	}
}

func TestHeadlessV42_P1_WindowsExpandedSidebarNoDuplicateBrand(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "windows"
	now := time.Now().UTC()

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-win-p12",
		Email:    "win@fairy.test",
		Nickname: "WinUser",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	// Use a non-"Fairy" bot name so any "Fairy" text inside sidebar bounds would be a duplicate brand bug!
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-win-p12", Name: "Architect", IsDefault: true, LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-1")

	tt := ui.NewTester(func() { renderRootView(sh) }, 1280, 820)
	tt.Frame()

	// Windows top title bar keeps the single app title "Fairy" at Y < 36, while sidebar below Y >= 36 has NO duplicate "Fairy" brand text!
	if rect, ok := tt.Find("Fairy"); ok && rect.Y >= 36 {
		t.Fatalf("Windows expanded sidebar must NOT render duplicate Fairy brand text below 36px titlebar, got rect=%+v", rect)
	}
	searchRect, okS := tt.Find("搜索")
	newBotRect, okN := tt.Find("新建助手")
	if !okS || !okN {
		t.Fatalf("expected Windows expanded sidebar top actions 搜索 & 新建助手, ok=%v/%v", okS, okN)
	}
	if searchRect.X < 140 || newBotRect.X < 170 {
		t.Fatalf("expected Windows sidebar top actions right-aligned, got search=%+v newBot=%+v", searchRect, newBotRect)
	}
}

func TestHeadlessV42_P2_CompactRailSearchAndInChatSearchAutoFocus(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	now := time.Now().UTC()

	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-focus",
		Email:    "focus@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-focus", Name: "Fairy", IsDefault: true, LastMessageAt: &now},
		{ID: "bot-2", UserID: "u-focus", Name: "Architect", LastMessageAt: &now},
	})
	sh.App.SelectedBotID.Set("bot-1")
	_ = sh.App.SetSidebarCompact(true)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// 1. Clicking 🔍 in 92px compact rail opens independent Search modal WITHOUT expanding sidebar AND auto-focuses input!
	if err := tt.Click("搜索"); err != nil {
		t.Fatalf("click 搜索 in 92px compact rail: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	if !sh.App.SidebarCompact.Peek() || !sh.PaletteState.Open.Peek() {
		t.Fatalf("expected compact rail 🔍 to keep SidebarCompact=true and open Search modal, compact=%v searchOpen=%v",
			sh.App.SidebarCompact.Peek(), sh.PaletteState.Open.Peek())
	}
	tt.Type("Arch")
	tt.Frame()
	if got := sh.PaletteState.Query.Peek(); got != "Arch" {
		t.Fatalf("expected Search modal input to receive keyboard focus immediately after clicking compact rail 🔍, got Query=%q", got)
	}
	if !tt.HasText("Architect") {
		t.Fatalf("expected Architect visible after typing Arch into auto-focused Search modal")
	}

	// Dismiss Search modal via Escape
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// 2. Pressing Cmd+F opens in-chat search capsule AND auto-focuses SearchField so typing works immediately!
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Advance(240 * time.Millisecond)
	if !sh.ChatSearchOpen.Peek() {
		t.Fatalf("expected ChatSearchOpen=true after Cmd+F")
	}
	tt.Type("hello-search")
	tt.Frame()
	if !tt.HasText("hello-search") {
		t.Fatalf("expected in-chat search field to auto-focus on Cmd+F and accept typing immediately, texts=%v", tt.Texts())
	}

	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked reads: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestHeadlessV43_NormalUserDeTechnificationAndAdminRetainsMetrics(t *testing.T) {
	var mu sync.Mutex
	var revertedID string
	var promotedTier *protocol.MemoryTier
	var promotedPinned *bool
	var restoredBlocklistID string
	var createCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/memories/revisions/") && strings.HasSuffix(r.URL.Path, "/revert"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/memories/revisions/"), "/revert")
			mu.Lock()
			revertedID = id
			mu.Unlock()
			writeJSON(w, http.StatusOK, protocol.OK(protocol.RevertMemoryRevisionResponse{}))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/memories/mem-cold-1":
			var req protocol.UpdateMemoryRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			promotedTier = req.Tier
			promotedPinned = req.IsPinned
			mu.Unlock()
			writeJSON(w, http.StatusOK, protocol.OK(protocol.MemoryDTO{
				ID: "mem-cold-1", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"),
				Tier: protocol.MemoryTierHot, IsPinned: true, Content: "去年秋季箱根温泉旅馆清单", Version: 2,
			}))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/memories/blocklist/bl-1":
			mu.Lock()
			restoredBlocklistID = "bl-1"
			mu.Unlock()
			writeJSON(w, http.StatusOK, protocol.OK(map[string]any{"ok": true}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
			createCalls.Add(1)
			var req protocol.CreateMemoryRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if strings.Contains(req.Content, "TRIGGER_FULL") {
				writeJSON(w, http.StatusUnprocessableEntity, protocol.Fail(protocol.ErrMemoryBudgetExceeded, "hot memory soft buffer token limit exceeded", nil))
				return
			}
			writeJSON(w, http.StatusCreated, protocol.OK(model.CreateMemoryResponse{
				Memory:          protocol.MemoryDTO{ID: "mem-created", Scope: req.Scope, BotID: req.BotID, Tier: protocol.MemoryTierHot, Content: "已隐藏敏感信息 [REDACTED]", Version: 1},
				RedactedSecrets: strings.Contains(req.Content, "sk-"),
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoriesResponse{Scope: protocol.MemoryScopeBot}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/revisions":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoryRevisionsResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/blocklist":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoryBlocklistResponse{}))
		default:
			writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v43_detech.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v43", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

	now := time.Now().UTC()
	exp12 := now.Add(12*24*time.Hour - time.Hour)
	app.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-v43",
		Email:    "owner@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	app.Gate.Set(model.GateReady)
	app.Models.Set([]protocol.ModelDTO{
		{ID: "m-chat", Provider: protocol.ProviderAnthropic, DisplayName: "Claude Sonnet 4", IsEnabled: true, IsDefault: true},
		{ID: "m-mini", Provider: protocol.ProviderOpenAICompat, DisplayName: "GPT-4o Mini", IsEnabled: true},
	})
	app.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-v43", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, LastMessageAt: &now},
		{ID: "bot-2", UserID: "u-v43", Name: "Travel", AvatarIcon: "plane", AvatarColor: "sky", LastMessageAt: &now},
	})
	app.SelectedBotID.Set("bot-1")
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabMemory)

	// 1. Messages carry RecallMeta + MemoryEvents -> chat timeline MUST remain 100% silent
	app.Messages.Set([]protocol.MessageDTO{
		{ID: "m-u1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "以后出差清单默认带降噪耳机", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-2 * time.Minute)},
		{
			ID:      "m-a1",
			BotID:   "bot-1",
			Seq:     2,
			Role:    protocol.MessageRoleAssistant,
			Content: "记下了，以后整理行程都会自动带上降噪耳机。",
			Status:  protocol.MessageStatusCompleted,
			RecallMeta: &protocol.RecallMetaDTO{
				Summary:             "已召回 2 条冷记忆 · 1 段历史对话",
				ColdMemoryCount:     2,
				HistorySegmentCount: 1,
				Items:               []protocol.RecallItemDTO{{SourceType: "cold_memory", Snippet: "轻装出行偏好"}},
			},
			MemoryEvents: []protocol.MemoryEventDTO{
				{Action: protocol.MemoryActionCreate, Scope: protocol.MemoryScopeBot, Summary: "出差默认携带降噪耳机", CanRevert: true, RevisionID: "rev-1"},
			},
			CreatedAt: now.Add(-1 * time.Minute),
		},
	})

	// Initial empty memory state -> verify Bot empty copy & NO "0 条记忆"
	app.BotMemory.Budget.Set(protocol.MemoryBudgetDTO{UsedTokens: 0, MaxTokens: 2500, UsedCount: 0, MaxCount: 100})
	app.BotMemory.Memories.Set(nil)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)
	tt.Advance(260 * time.Millisecond)

	// Assert silent chat timeline (NO recall bar, NO memory whisper)
	if !tt.HasText("记下了，以后整理行程都会自动带上降噪耳机。") {
		t.Fatalf("expected assistant reply visible, texts=%v", tt.Texts())
	}
	for _, forbidden := range []string{
		"已召回 2 条冷记忆", "条上下文", "轻装出行偏好", "出差默认携带降噪耳机",
		"已记住「", "已遗忘「", "重新生成",
		"全部", "记忆层级筛选", "tokens", "软缓冲", "自动提炼", "遗忘屏蔽列表", "冷归档", "0 条记忆",
	} {
		if tt.HasText(forbidden) {
			t.Fatalf("V4.3 chat/memory must NOT render %q, texts=%v", forbidden, tt.Texts())
		}
	}
	if !tt.HasText("在对话中告诉当前助手相关背景或偏好，会自动沉淀在这里") {
		t.Fatalf("expected Bot Inspector empty state copy, texts=%v", tt.Texts())
	}

	// 2. Populate hot + cold memories, revisions, blocklist, and test all 3 capacity thresholds
	app.BotMemory.Budget.Set(protocol.MemoryBudgetDTO{UsedTokens: 600, MaxTokens: 2500, UsedCount: 2, MaxCount: 100})
	app.BotMemory.Memories.Set([]protocol.MemoryDTO{
		{ID: "mem-hot-2", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Tier: protocol.MemoryTierHot, Source: protocol.MemorySourceAuto, Content: "偏好轻装出行与独立手冲咖啡馆", IsPinned: false, Version: 2},
		{ID: "mem-hot-1", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Tier: protocol.MemoryTierHot, Source: protocol.MemorySourceManual, Content: "出差清单默认包含降噪耳机", IsPinned: true, Version: 3},
		{ID: "mem-cold-1", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Tier: protocol.MemoryTierCold, Source: protocol.MemorySourceAuto, Content: "去年秋季箱根温泉旅馆清单", ExpiresAt: &exp12, Version: 1},
		{ID: "mem-cold-2", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Tier: protocol.MemoryTierCold, Source: protocol.MemorySourceAuto, Content: "旧款蓝牙键盘配对记录", Version: 1},
	})
	localNow := time.Now()
	yesterdayNoon := time.Date(localNow.Year(), localNow.Month(), localNow.Day()-1, 12, 0, 0, 0, localNow.Location())
	app.BotMemory.Revisions.Set([]protocol.MemoryRevisionDTO{
		{ID: "rev-1", Action: protocol.MemoryActionCreate, Actor: protocol.MemoryActorAssistantTool, AfterSnapshot: map[string]any{"content": "出差清单默认包含降噪耳机"}, CreatedAt: now.Add(-2 * time.Minute)},
		{ID: "rev-2", Action: protocol.MemoryActionUpdate, Actor: protocol.MemoryActorAsyncWorker, AfterSnapshot: map[string]any{"content": "偏好轻装出行与独立手冲咖啡馆"}, CreatedAt: yesterdayNoon},
		{ID: "rev-3", Action: protocol.MemoryActionForget, Actor: protocol.MemoryActorUser, BeforeSnapshot: map[string]any{"content": "临时测试账号"}, CreatedAt: now.Add(-3 * time.Minute), RevertedByRevisionID: strPtr("rev-4")},
	})
	app.BotMemory.Blocklist.Set([]protocol.MemoryBlocklistDTO{
		{ID: "bl-1", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), IntentText: "临时测试账号与本地端口配置", NormalizedKeywords: []string{"测试账号", "端口"}},
	})
	tt.Frame()

	// Normal <80%: count shows "2 条记忆", NO capacity text, pinned shows "已置顶", cold collapsed by default
	if !tt.HasText("2 条记忆") || !tt.HasText("出差清单默认包含降噪耳机") || !tt.HasText("已置顶") || !tt.HasText("更多较早记忆（2 条）") {
		t.Fatalf("expected unified list + 2 条记忆 + collapsed older fold, texts=%v", tt.Texts())
	}
	if tt.HasText("去年秋季箱根温泉旅馆清单") {
		t.Fatalf("older memories must be collapsed by default")
	}
	for _, forbidden := range []string{"记忆快满了", "记忆已满", "tokens", "热记忆", "冷归档", "自动提炼", "v2", "v3"} {
		if tt.HasText(forbidden) {
			t.Fatalf("V4.3 normal state must NOT render %q, texts=%v", forbidden, tt.Texts())
		}
	}
	for _, txt := range tt.Texts() {
		if txt == "手动" || txt == "自动" || txt == "热" || txt == "冷" {
			t.Fatalf("V4.3 normal state must NOT render technical badge %q, texts=%v", txt, tt.Texts())
		}
	}

	// Expand "更多较早记忆（2 条）" -> reveals cold items with "12 天后清理" and ZERO "冷归档"/"cold"
	if err := tt.Click("更多较早记忆（2 条）"); err != nil {
		t.Fatalf("click 更多较早记忆（2 条）: %v", err)
	}
	tt.Frame()
	if !tt.HasText("去年秋季箱根温泉旅馆清单") || !tt.HasText("12 天后清理") {
		t.Fatalf("expected expanded older memories with expiry label, texts=%v", tt.Texts())
	}
	if tt.HasText("冷归档") || tt.HasText("cold") {
		t.Fatalf("expanded older memories must NEVER show 冷归档 or cold, texts=%v", tt.Texts())
	}

	// Pinning an older memory promotes Tier -> hot via PATCH
	if _, err := app.UpdateMemory(context.Background(), app.BotMemory.Memories.Peek()[2], "去年秋季箱根温泉旅馆清单", true, &exp12, false); err != nil {
		t.Fatalf("UpdateMemory cold pin: %v", err)
	}
	tt.Frame()
	mu.Lock()
	gotTier, gotPin := promotedTier, promotedPinned
	mu.Unlock()
	if gotTier == nil || *gotTier != protocol.MemoryTierHot || gotPin == nil || !*gotPin {
		t.Fatalf("pinning older memory must promote to hot tier, got tier=%v pin=%v", gotTier, gotPin)
	}

	// V2.16: Ordinary-user capacity bar & warning copy are completely removed across 85% and 100% budgets.
	app.BotMemory.Budget.Set(protocol.MemoryBudgetDTO{UsedTokens: 300, MaxTokens: 2500, UsedCount: 85, MaxCount: 100})
	tt.Frame()
	if tt.HasText("记忆快满了") || tt.HasText("记忆已满") || tt.HasText("记忆容量") {
		t.Fatalf("V2.16 must NOT show capacity copy at 85%% ratio, texts=%v", tt.Texts())
	}

	app.BotMemory.Budget.Set(protocol.MemoryBudgetDTO{UsedTokens: 2550, MaxTokens: 2500, UsedCount: 100, MaxCount: 100, InSoftBuffer: true})
	tt.Frame()
	if tt.HasText("记忆已满") || tt.HasText("记忆快满了") {
		t.Fatalf("V2.16 must NOT show full capacity copy at >=100%%, texts=%v", tt.Texts())
	}

	// Restore mock revisions & blocklist after LoadMemoryScope refreshed them
	app.BotMemory.Revisions.Set([]protocol.MemoryRevisionDTO{
		{ID: "rev-1", Action: protocol.MemoryActionCreate, Actor: protocol.MemoryActorAssistantTool, AfterSnapshot: map[string]any{"content": "出差清单默认包含降噪耳机"}, CreatedAt: now.Add(-2 * time.Minute)},
		{ID: "rev-2", Action: protocol.MemoryActionUpdate, Actor: protocol.MemoryActorAsyncWorker, AfterSnapshot: map[string]any{"content": "偏好轻装出行与独立手冲咖啡馆"}, CreatedAt: yesterdayNoon},
		{ID: "rev-3", Action: protocol.MemoryActionForget, Actor: protocol.MemoryActorUser, BeforeSnapshot: map[string]any{"content": "临时测试账号"}, CreatedAt: now.Add(-3 * time.Minute), RevertedByRevisionID: strPtr("rev-4")},
	})
	app.BotMemory.Blocklist.Set([]protocol.MemoryBlocklistDTO{
		{ID: "bl-1", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), IntentText: "临时测试账号与本地端口配置", NormalizedKeywords: []string{"测试账号", "端口"}},
	})
	tt.Frame()

	// 3. Open Change History ("变更历史") -> daily Chinese actions + summary + revert, ZERO manual/auto/rollback/v2/hot/cold
	if err := tt.Click("变更历史"); err != nil {
		t.Fatalf("click 变更历史: %v", err)
	}
	tt.Frame()
	for _, want := range []string{"新增", "修改", "昨天", "已撤销", "出差清单默认包含降噪耳机", "撤销"} {
		if !tt.HasText(want) {
			t.Fatalf("change history missing %q, texts=%v", want, tt.Texts())
		}
	}
	for _, forbidden := range []string{"manual", "auto", "rollback", "v2", "hot", "cold", "手动", "自动提炼", "修订历史"} {
		if tt.HasText(forbidden) {
			t.Fatalf("change history must NOT leak %q, texts=%v", forbidden, tt.Texts())
		}
	}
	if err := tt.Click("撤销"); err != nil {
		t.Fatalf("click 撤销 in change history: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		rid := revertedID
		mu.Unlock()
		if rid != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	gotRev := revertedID
	mu.Unlock()
	if gotRev != "rev-1" {
		t.Fatalf("expected revert call for rev-1, got %q", gotRev)
	}
	// Let LoadMemoryScope settle then re-seed blocklist for step 4
	time.Sleep(40 * time.Millisecond)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	app.BotMemory.Blocklist.Set([]protocol.MemoryBlocklistDTO{
		{ID: "bl-1", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), IntentText: "临时测试账号与本地端口配置", NormalizedKeywords: []string{"测试账号", "端口"}},
	})
	tt.Frame()

	// 4. Open "不再记住" -> item + "恢复允许记录", and empty copy when cleared
	if err := tt.Click("不再记住"); err != nil {
		t.Fatalf("click 不再记住: %v", err)
	}
	tt.Frame()
	if !tt.HasText("临时测试账号与本地端口配置") || !tt.HasText("恢复允许记录") {
		t.Fatalf("expected 不再记住 item and 恢复允许记录 action, texts=%v", tt.Texts())
	}
	if tt.HasText("遗忘屏蔽列表") || tt.HasText("关键词：") {
		t.Fatalf("不再记住 dialog must NOT render 遗忘屏蔽列表 or 关键词, texts=%v", tt.Texts())
	}
	if err := tt.Click("恢复允许记录"); err != nil {
		t.Fatalf("click 恢复允许记录: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		bid := restoredBlocklistID
		mu.Unlock()
		if bid != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	app.BotMemory.Blocklist.Set(nil)
	tt.Frame()
	if !tt.HasText("暂无「不再记住」的内容") {
		t.Fatalf("expected empty 不再记住 copy, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// 5. V2.20: manual 新增记忆 removed; Edit Memory modal retains progressive char reveal (<350 hidden, 350-400 count, 401-1000 warn, >1000 red & disabled)
	app.BotMemory.Memories.Set([]protocol.MemoryDTO{
		{ID: "m-edit-de", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Tier: protocol.MemoryTierHot, Content: "x", Version: 1},
	})
	tt.Frame()
	if tt.HasText("新增记忆") {
		t.Fatalf("V2.20 must not render manual 新增记忆 button")
	}
	if err := tt.Click("编辑"); err != nil {
		t.Fatalf("click 编辑: %v", err)
	}
	tt.Frame()
	if tt.HasText("/ 1,000") {
		t.Fatalf("char counter must be hidden at 1 char, texts=%v", tt.Texts())
	}
	if err := tt.Click("记忆内容"); err != nil {
		t.Fatalf("focus 记忆内容: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)
	tt.Type(strings.Repeat("a", 349))
	tt.Frame()
	if tt.HasText("/ 1,000") {
		t.Fatalf("char counter must stay hidden at 349 chars, texts=%v", tt.Texts())
	}
	tt.Type("b") // 350
	tt.Frame()
	if !tt.HasText("350 / 1,000") || tt.HasText("内容较长") {
		t.Fatalf("expected 350 / 1,000 without soft warning at 350 chars, texts=%v", tt.Texts())
	}
	tt.Type(strings.Repeat("c", 51)) // 401
	tt.Frame()
	if !tt.HasText("内容较长，建议拆成几条（401 / 1,000）") {
		t.Fatalf("expected amber warning at 401 chars, texts=%v", tt.Texts())
	}
	tt.Type(strings.Repeat("d", 600)) // 1001
	tt.Frame()
	if !tt.HasText("超出字数限制（最多 1,000 字）") {
		t.Fatalf("expected red limit text at 1001 chars, texts=%v", tt.Texts())
	}
	callsBefore := createCalls.Load()
	_ = tt.Click("保存")
	time.Sleep(40 * time.Millisecond)
	tt.Frame()
	if createCalls.Load() != callsBefore {
		t.Fatalf("Save button must be disabled above 1,000 chars (0 HTTP calls)")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// Redacted secrets warning copy
	if _, err := app.CreateMemory(context.Background(), protocol.CreateMemoryRequest{
		Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Content: "my token sk-1234567890",
	}); err != nil {
		t.Fatalf("CreateMemory secret test: %v", err)
	}
	tt.Frame()
	if !tt.HasText("已自动隐藏疑似密码或密钥内容") || tt.HasText("脱敏") {
		t.Fatalf("expected de-technified secret redaction notice without 脱敏, texts=%v", tt.Texts())
	}

	// Hard limit 422 error copy
	_, _ = app.CreateMemory(context.Background(), protocol.CreateMemoryRequest{
		Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Content: "TRIGGER_FULL",
	})
	tt.Frame()
	if !tt.HasText("记忆已满，请先清理几条后再添加") || tt.HasText("soft buffer") || tt.HasText("token limit") {
		t.Fatalf("expected de-technified 422 error with zero English tech jargon, texts=%v", tt.Texts())
	}

	// 6. V5.9 Ultra-minimal Bot Settings tab: strictly 专属外部连接 only (ZERO legacy tech fields or 侧栏置顶)
	sh.InspectorTab.Set(InspectorTabConfig)
	tt.Frame()
	if !tt.HasText("专属外部连接") {
		t.Fatalf("expected V5.9 minimal Bot settings 专属外部连接, texts=%v", tt.Texts())
	}
	for _, forbidden := range []string{"侧栏置顶", "自动记住重要信息", "自动记忆", "系统提示词", "System Prompt", "简介", "对话模型"} {
		if tt.HasText(forbidden) {
			t.Fatalf("V5.9 Bot settings must NOT render legacy field %q, texts=%v", forbidden, tt.Texts())
		}
	}

	// 7. Settings -> Memory empty state + de-technified toolbar (V2.20 updated natural copy)
	app.GlobalMemory.Memories.Set(nil)
	sh.SettingsTab.Set(SettingsTabProfile)
	sh.ActiveRoute.Set(RouteSettings)
	tt.Frame()
	if !tt.HasText("在对话中告诉助手你的偏好与习惯，会自动记录在这里") || !tt.HasText("变更历史") || !tt.HasText("不再记住") {
		t.Fatalf("expected Global Profile de-technified empty state & toolbar, texts=%v", tt.Texts())
	}
	for _, forbidden := range []string{"全部", "热", "冷", "tokens", "遗忘屏蔽列表", "修订历史"} {
		if tt.HasText(forbidden) {
			t.Fatalf("Global Profile must NOT render %q, texts=%v", forbidden, tt.Texts())
		}
	}

	// 8. Settings -> Ordinary User Usage: ONLY 今日/本月/累计 + 按助手分布 (or 暂无用量记录), pure USD, ZERO tokens/cache/4D/CNY
	app.MyUsage.Set(&protocol.UserUsageResponse{
		Today: protocol.UsagePeriodSummary{Total: protocol.TokenUsageSummary{CostUSDMicros: 200000}},
		ThisMonth: protocol.UsagePeriodSummary{
			Total: protocol.TokenUsageSummary{InputTokens: 50000, CacheReadTokens: 40000, CacheHitRate: 0.65, CostUSDMicros: 2000000},
			ByBot: []protocol.BotUsageSummary{
				{BotID: strPtr("bot-1"), BotName: "Fairy", Summary: protocol.TokenUsageSummary{RequestCount: 15, CacheHitRate: 0.72, CostUSDMicros: 1400000}},
				{BotID: strPtr("bot-2"), BotName: "Travel", Summary: protocol.TokenUsageSummary{RequestCount: 8, CacheHitRate: 0.50, CostUSDMicros: 600000}},
			},
		},
		AllTime: protocol.UsagePeriodSummary{Total: protocol.TokenUsageSummary{CostUSDMicros: 8500000}},
	})
	sh.SettingsTab.Set(SettingsTabUsage)
	tt.Frame()
	for _, want := range []string{"今日", "本月", "累计", "$2.00", "按助手分布", "Fairy", "Travel", "70%", "$1.40", "30%", "$0.60"} {
		if !tt.HasText(want) {
			t.Fatalf("ordinary user usage missing %q, texts=%v", want, tt.Texts())
		}
	}
	for _, forbidden := range []string{"4 维 Token 明细", "缓存命中", "tokens", "费用构成", "记忆与检索", "输入", "缓存写入", "缓存读取", "输出", "请求", "¥", "汇率"} {
		if tt.HasText(forbidden) {
			t.Fatalf("ordinary user usage must NOT render %q, texts=%v", forbidden, tt.Texts())
		}
	}
	// Empty period shows "暂无用量记录"
	if err := tt.Click("今日"); err != nil {
		t.Fatalf("click 今日 period: %v", err)
	}
	tt.Frame()
	if !tt.HasText("暂无用量记录") {
		t.Fatalf("expected 暂无用量记录 when selected period has no bot rows, texts=%v", tt.Texts())
	}

	// 9. Admin Console RETAINS 100% of technical views (Models/Bg/Embedding, System budget, Global Usage tokens/cache/groups) in pure USD
	app.AdminEmbeddingConfig.Set(&model.AdminEmbeddingConfigDTO{
		Provider: "openai_compat", ProviderModelID: "text-embedding-3-small", DisplayName: "OpenAI Embedding", BaseURL: "https://api.openai.com/v1", HasAPIKey: true, APIKeyMasked: "sk-****abcd", Dimensions: 1536, PriceInputMicros: 20000, Enabled: true,
	})
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		ExtractModelID: strPtr("m-mini"), ContextCompactModelID: strPtr("m-chat"),
		MemoryBudget: protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
	})
	app.AdminUsage.Set(&protocol.AdminUsageResponse{
		Total: protocol.TokenUsageSummary{
			RequestCount: 320, InputTokens: 1200000, CacheWriteTokens: 92000, CacheReadTokens: 780000, OutputTokens: 410000,
			CacheHitRate: 0.642, CostUSDMicros: 12640000,
		},
		ByCallGroup: []protocol.AdminCallGroupUsageRow{
			{Group: protocol.CallGroupChat, Summary: protocol.TokenUsageSummary{CostUSDMicros: 10810000}},
			{Group: protocol.CallGroupBackgroundMemory, Summary: protocol.TokenUsageSummary{CostUSDMicros: 1480000}},
			{Group: protocol.CallGroupEmbedding, Summary: protocol.TokenUsageSummary{CostUSDMicros: 350000}},
		},
		ByUser:  []protocol.AdminUserUsageRow{{UserID: "u-v43", Nickname: "Zane", Email: "owner@fairy.test", Summary: protocol.TokenUsageSummary{RequestCount: 320, CacheHitRate: 0.642, CostUSDMicros: 12640000}}},
		ByModel: []protocol.AdminModelUsageRow{{Provider: "anthropic", ModelName: "claude-sonnet-4", Summary: protocol.TokenUsageSummary{RequestCount: 320, CostUSDMicros: 12640000}}},
	})

	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabUsage)
	tt.Frame()
	for _, want := range []string{"总费用", "$12.64", "缓存命中率", "64.2%", "读取 780.0K", "按调用分类", "对话", "后台记忆", "向量检索", "按用户", "按模型"} {
		if !tt.HasText(want) {
			t.Fatalf("Admin Global Usage must retain technical metric %q, texts=%v", want, tt.Texts())
		}
	}

	sh.AdminTab.Set(AdminTabSystem)
	tt.Frame()
	for _, want := range []string{"Token 上限", "条数上限", "弹性缓冲比例"} {
		if !tt.HasText(want) {
			t.Fatalf("Admin System tab must retain technical setting %q, texts=%v", want, tt.Texts())
		}
	}

	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()
	for _, want := range []string{"记忆提取", "上下文压缩", "向量模型", "text-embedding-3-small"} {
		if !tt.HasText(want) {
			t.Fatalf("Admin Models tab must retain unified model sections %q, texts=%v", want, tt.Texts())
		}
	}

	// Reactive hygiene audit
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked reads: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestExtractSnapshotTextPascalCaseAndFormatRuneCount(t *testing.T) {
	cases := []struct {
		name string
		snap any
		want string
	}{
		{
			name: "PascalCase single object Content",
			snap: map[string]any{"ID": "m1", "Content": "喜欢简短回复"},
			want: "喜欢简短回复",
		},
		{
			name: "PascalCase forget array",
			snap: []any{map[string]any{"ID": "m2", "Content": "已忘掉偏好"}},
			want: "已忘掉偏好",
		},
		{
			name: "PascalCase IntentText",
			snap: map[string]any{"IntentText": "不要记住临时测试账号"},
			want: "不要记住临时测试账号",
		},
		{
			name: "PascalCase nested Memories skipping blank first item",
			snap: map[string]any{"Memories": []any{map[string]any{"Content": "   "}, map[string]any{"Content": "周报用要点列表"}}},
			want: "周报用要点列表",
		},
		{
			name: "lowercase backward compat",
			snap: map[string]any{"content": "偏好 Go 简洁风格"},
			want: "偏好 Go 简洁风格",
		},
	}
	for _, tc := range cases {
		if got := extractSnapshotText(tc.snap); got != tc.want {
			t.Fatalf("%s: extractSnapshotText=%q, want %q", tc.name, got, tc.want)
		}
	}

	revSingle := protocol.MemoryRevisionDTO{AfterSnapshot: map[string]any{"Content": "喜欢简短回复"}}
	if got := extractRevisionSummary(revSingle); got != "喜欢简短回复" {
		t.Fatalf("extractRevisionSummary single PascalCase=%q, want 喜欢简短回复", got)
	}
	revForget := protocol.MemoryRevisionDTO{BeforeSnapshot: []any{map[string]any{"Content": "已忘掉偏好"}}}
	if got := extractRevisionSummary(revForget); got != "已忘掉偏好" {
		t.Fatalf("extractRevisionSummary forget array=%q, want 已忘掉偏好", got)
	}

	for n, want := range map[int]string{
		350:   "350",
		401:   "401",
		1000:  "1,000",
		10000: "10,000",
	} {
		if got := formatRuneCount(n); got != want {
			t.Fatalf("formatRuneCount(%d)=%q, want %q", n, got, want)
		}
	}
}

func TestHeadlessV43_Round2DeTechRegressions(t *testing.T) {
	now := time.Now().UTC()
	var createCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
			createCalls.Add(1)
			var req protocol.CreateMemoryRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			writeJSON(w, http.StatusCreated, protocol.OK(model.CreateMemoryResponse{
				Memory: protocol.MemoryDTO{
					ID:        "mem-cjk-1000",
					Scope:     req.Scope,
					BotID:     req.BotID,
					Tier:      protocol.MemoryTierHot,
					Status:    protocol.MemoryStatusActive,
					Content:   req.Content,
					Version:   1,
					CreatedAt: now,
					UpdatedAt: now,
				},
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoriesResponse{
				Memories: []protocol.MemoryDTO{},
				Budget:   protocol.MemoryBudgetDTO{MaxTokens: 2500, MaxCount: 100},
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/revisions":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoryRevisionsResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/blocklist":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoryBlocklistResponse{}))
		default:
			writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v43_r2.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v43-r2", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()

	sh := NewShellUI(app)
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u-r2", Email: "u@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{{ID: "bot-1", UserID: "u-r2", Name: "Fairy", IsDefault: true}})
	app.SelectedBotID.Set("bot-1")
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabMemory)

	// Seed PascalCase single object & forget array revisions (mirroring untagged store.Memory JSON)
	app.BotMemory.Revisions.Set([]protocol.MemoryRevisionDTO{
		{
			ID:            "rev-pascal-1",
			BotID:         strPtr("bot-1"),
			Action:        protocol.MemoryActionCreate,
			Actor:         protocol.MemoryActorAssistantTool,
			AfterSnapshot: map[string]any{"ID": "m1", "Content": "喜欢简短回复"},
			CreatedAt:     now.Add(-20 * time.Minute),
		},
		{
			ID:             "rev-pascal-2",
			BotID:          strPtr("bot-1"),
			Action:         protocol.MemoryActionForget,
			Actor:          protocol.MemoryActorAssistantTool,
			BeforeSnapshot: []any{map[string]any{"ID": "m2", "Content": "已忘掉偏好"}},
			CreatedAt:      now.Add(-2 * time.Hour),
		},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	// 1. P1-3: PascalCase & array snapshots render non-empty summaries in 变更历史
	if err := tt.Click("变更历史"); err != nil {
		t.Fatalf("click 变更历史: %v", err)
	}
	tt.Frame()
	if !tt.HasText("喜欢简短回复") || !tt.HasText("已忘掉偏好") {
		t.Fatalf("P1-3: expected PascalCase object & forget array summaries in 变更历史, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// 2. P1-2: Conflict dialog de-technified copy & negative assertions (no 409, 服务端, v2, v4)
	app.MemoryConflict.Set(&model.MemoryConflictDraft{
		MemoryID:     "mem-c1",
		Scope:        protocol.MemoryScopeBot,
		BotID:        strPtr("bot-1"),
		DraftContent: "本地编辑的内容",
		ServerLatest: protocol.MemoryDTO{
			ID:      "mem-c1",
			Scope:   protocol.MemoryScopeBot,
			Content: "其他设备刚刚更新的内容",
			Version: 2,
		},
	})
	tt.Frame()
	for _, want := range []string{"记忆内容有更新", "当前最新内容", "放弃修改", "覆盖保存"} {
		if !tt.HasText(want) {
			t.Fatalf("P1-2: conflict dialog missing %q, texts=%v", want, tt.Texts())
		}
	}
	for _, forbidden := range []string{"409", "服务端", "v2", "v4"} {
		if tt.HasText(forbidden) {
			t.Fatalf("P1-2: conflict dialog must NOT contain %q, texts=%v", forbidden, tt.Texts())
		}
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// 3. P2-2 & P2-5: Chinese multi-byte rune boundaries (349/350/400/401/1000/1001) + comma formatting at 1,000 via Edit modal
	app.BotMemory.Memories.Set([]protocol.MemoryDTO{
		{ID: "m-r2", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Tier: protocol.MemoryTierHot, Content: "x", Version: 1},
	})
	tt.Frame()
	if tt.HasText("新增记忆") {
		t.Fatalf("V2.20 must remove manual 新增记忆 button")
	}
	if err := tt.Click("编辑"); err != nil {
		t.Fatalf("click 编辑: %v", err)
	}
	tt.Frame()
	if err := tt.Click("记忆内容"); err != nil {
		t.Fatalf("focus 记忆内容: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)
	tt.Type(strings.Repeat("记", 349))
	tt.Frame()
	if tt.HasText("/ 1,000") {
		t.Fatalf("P2-5: 349 Chinese runes must keep counter hidden, texts=%v", tt.Texts())
	}
	tt.Type("忆") // 350 runes
	tt.Frame()
	if !tt.HasText("350 / 1,000") || tt.HasText("内容较长") {
		t.Fatalf("P2-5: 350 Chinese runes must show 350 / 1,000 without soft warning, texts=%v", tt.Texts())
	}
	tt.Type(strings.Repeat("偏", 50)) // 400 runes
	tt.Frame()
	if !tt.HasText("400 / 1,000") || tt.HasText("内容较长") {
		t.Fatalf("P2-5: 400 Chinese runes must show 400 / 1,000 without soft warning, texts=%v", tt.Texts())
	}
	tt.Type("好") // 401 runes
	tt.Frame()
	if !tt.HasText("内容较长，建议拆成几条（401 / 1,000）") {
		t.Fatalf("P2-5: 401 Chinese runes must show amber soft warning, texts=%v", tt.Texts())
	}
	tt.Type(strings.Repeat("长", 599)) // 1000 runes exact
	tt.Frame()
	if !tt.HasText("内容较长，建议拆成几条（1,000 / 1,000）") || tt.HasText("1000 / 1,000") {
		t.Fatalf("P2-2/P2-5: 1000 Chinese runes must format as 1,000 / 1,000, texts=%v", tt.Texts())
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("P2-5: Save button must be enabled at exactly 1,000 Chinese runes: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(25 * time.Millisecond)
		if !tt.HasText("编辑记忆") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if tt.HasText("编辑记忆") {
		t.Fatalf("P2-5: expected Save at 1,000 Chinese runes to close edit modal")
	}

	// Re-open Edit and test 1001 Chinese runes -> red hard limit & disabled Save
	app.BotMemory.Memories.Set([]protocol.MemoryDTO{
		{ID: "m-r2", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Tier: protocol.MemoryTierHot, Content: "x", Version: 2},
	})
	tt.Frame()
	if err := tt.Click("编辑"); err != nil {
		t.Fatalf("re-open 编辑: %v", err)
	}
	tt.Frame()
	if err := tt.Click("记忆内容"); err != nil {
		t.Fatalf("focus 记忆内容 for 1001 runes: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)
	tt.Type(strings.Repeat("超", 1001))
	tt.Frame()
	if !tt.HasText("超出字数限制（最多 1,000 字）") {
		t.Fatalf("P2-5: 1001 Chinese runes must show red hard limit, texts=%v", tt.Texts())
	}
	_ = tt.Click("保存")
	time.Sleep(40 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("编辑记忆") {
		t.Fatalf("P2-5: Save button must stay disabled at 1001 Chinese runes")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// 4. P2-4 & V4.7: Settings -> 账号 -> Logout All dialog says 重新登录, NOT 会话令牌
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabAccount)
	tt.Frame()
	if err := tt.Click("全部退出"); err != nil {
		t.Fatalf("click 全部退出: %v", err)
	}
	tt.Frame()
	if !tt.HasText("将退出当前设备及其他全部已登录设备") || tt.HasText("会话令牌") {
		t.Fatalf("P2-4/V4.7: logout-all alert must use plain Chinese copy and NOT 会话令牌, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked reads: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestHeadlessSidebarDragNoBlackPill(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-drag",
		Email:    "drag@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-drag", Name: "Fairy", IsDefault: true},
	})
	sh.App.SelectedBotID.Set("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	if uiCtx != nil {
		uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	}
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Advance(300 * time.Millisecond)

	resizerRect, ok := tt.Find("调整侧边栏宽度")
	if !ok {
		t.Fatalf("expected sidebar resizer handle")
	}

	assertNoDarkPillRightOfResizer := func(phase string) {
		t.Helper()
		if tt.HasText("px") || tt.HasText("仅图标") {
			t.Fatalf("%s: sidebar drag must NOT render width badge pill text, texts=%v", phase, tt.Texts())
		}
		curRect, ok := tt.Find("调整侧边栏宽度")
		if !ok {
			t.Fatalf("%s: resizer handle disappeared", phase)
		}
		img := tt.Image()
		// Check 2px accent highlight exists on the resizer hairline
		centerX := int(curRect.X + curRect.W/2)
		linePx := img.RGBAAt(centerX, 410)
		if linePx.R == 0xFF && linePx.G == 0xFF && linePx.B == 0xFF {
			t.Fatalf("%s: expected 2px accent highlight on resizer at x=%d, got pure white %v", phase, centerX, linePx)
		}
		// Scan band to the right of the resizer around vertical center (where the old Top(48%) Left(10) black pill lived)
		startX := int(curRect.X+curRect.W) + 2
		endX := startX + 26
		for x := startX; x <= endX; x++ {
			for y := 350; y <= 460; y++ {
				px := img.RGBAAt(x, y)
				if px.R < 245 || px.G < 245 || px.B < 245 {
					t.Fatalf("%s: unexpected dark artifact/pill pixel at (%d,%d) right of resizer (x=%.1f..%.1f): RGBA=%v",
						phase, x, y, curRect.X, curRect.X+curRect.W, px)
				}
			}
		}
	}

	// 1. Active drag while expanding sidebar
	startPt := ui.Point{X: resizerRect.X + resizerRect.W/2, Y: 300}
	tt.PressButton(startPt, 0, 1)
	tt.MoveTo(ui.Point{X: startPt.X + 40, Y: 300})
	tt.Advance(200 * time.Millisecond)
	if !sh.SidebarDragging.Peek() {
		t.Fatalf("expected SidebarDragging=true during expanded drag")
	}
	assertNoDarkPillRightOfResizer("expanded-drag")

	// 2. Active drag while snapping into 88px compact icon rail
	tt.MoveTo(ui.Point{X: startPt.X - 140, Y: 300})
	tt.Advance(200 * time.Millisecond)
	if !sh.SidebarDragging.Peek() || !sh.App.SidebarCompact.Peek() {
		t.Fatalf("expected SidebarDragging=true and SidebarCompact=true after left snap")
	}
	if railRect, ok := tt.Find("左侧边栏"); !ok || railRect.W < 90 || railRect.W > 94 {
		t.Fatalf("expected 92px compact rail width during snap drag, got ok=%v rect=%+v", ok, railRect)
	}
	assertNoDarkPillRightOfResizer("compact-rail-drag")

	tt.ReleaseButton(ui.Point{X: startPt.X - 140, Y: 300}, 0)
	tt.Frame()
	if sh.SidebarDragging.Peek() {
		t.Fatalf("expected SidebarDragging=false after pointer release")
	}
}

func TestHeadlessV44_MinimalBotCreation16Icons11ColorsAndSettingsSync(t *testing.T) {
	// 1. Verify all 14 V2.17 3D Bot shape presets & 16 flat scene-symbol SVGs & protocol parity
	if len(bot3DShapePresets) != 14 || len(protocol.ValidBotAvatarIcons) != 14 {
		t.Fatalf("expected 14 3D bot avatar shapes, got presets=%d protocol=%d", len(bot3DShapePresets), len(protocol.ValidBotAvatarIcons))
	}
	for i, wantID := range protocol.ValidBotAvatarIcons {
		if bot3DShapePresets[i].ID != wantID {
			t.Fatalf("3D shape preset[%d] mismatch: got %q want %q", i, bot3DShapePresets[i].ID, wantID)
		}
	}
	if len(sceneSymbolPresets) != 16 || len(protocol.ValidSceneIcons) != 16 {
		t.Fatalf("expected 16 flat scene icons, got presets=%d protocol=%d", len(sceneSymbolPresets), len(protocol.ValidSceneIcons))
	}
	for i, wantID := range protocol.ValidSceneIcons {
		if sceneSymbolPresets[i].ID != wantID {
			t.Fatalf("scene preset[%d] mismatch: got %q want %q", i, sceneSymbolPresets[i].ID, wantID)
		}
		svg := sceneSymbolSVG(wantID)
		if svg == nil {
			t.Fatalf("sceneSymbolSVG(%q) returned nil", wantID)
		}
		if u := svg.Unsupported(); len(u) > 0 {
			t.Fatalf("sceneSymbolSVG(%q) has unsupported SVG features: %v", wantID, u)
		}
	}
	if sceneSymbolSVG("nonexistent-legacy-emoji") != sceneSymbolSVG(protocol.DefaultSceneIcon) {
		t.Fatalf("invalid scene icon ID must fall back to default spark SVG")
	}

	// 2. Verify all 11 calibrated Light/Dark colors & protocol parity
	if len(botColorPresets) != 11 || len(protocol.ValidBotAvatarColors) != 11 {
		t.Fatalf("expected 11 bot colors, got presets=%d protocol=%d", len(botColorPresets), len(protocol.ValidBotAvatarColors))
	}
	for i, wantColor := range protocol.ValidBotAvatarColors {
		if botColorPresets[i].ID != wantColor {
			t.Fatalf("color preset[%d] mismatch: got %q want %q", i, botColorPresets[i].ID, wantColor)
		}
	}
	graphite := lookupBotColorPreset("graphite")
	if graphite.LightHex != "#171717" || graphite.DarkIconHex != "#E5E5E5" || graphite.DarkBubbleHex != "#303030" || graphite.DarkBubbleFg != "#F2F2F2" {
		t.Fatalf("unexpected graphite calibration: %+v", graphite)
	}
	slate := lookupBotColorPreset("slate")
	if slate.LightHex != "#737373" || slate.DarkIconHex != "#A3A3A3" || slate.DarkBubbleHex != "#525252" || slate.DarkBubbleFg != "#FFFFFF" {
		t.Fatalf("unexpected slate calibration: %+v", slate)
	}
	if fallback := lookupBotColorPreset("unknown-hex"); fallback.ID != "graphite" {
		t.Fatalf("invalid color ID must fall back to graphite, got %+v", fallback)
	}

	// 3. Mock backend capturing POST /v1/bots and PATCH /v1/bots/{id}
	var mu sync.Mutex
	var createPayloads []map[string]any
	var patchPayloads []map[string]any
	var createCalls atomic.Int32
	var patchCalls atomic.Int32
	now := time.Now().UTC()

	botStore := map[string]protocol.BotDTO{
		"bot-fairy": {
			ID:          "bot-fairy",
			UserID:      "u-v44",
			Name:        "Fairy",
			AvatarIcon:  "spark",
			AvatarColor: "emerald",
			IsDefault:   true,
			CreatedAt:   now,
			UpdatedAt:   now,
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots":
			createCalls.Add(1)
			var raw map[string]any
			_ = json.NewDecoder(r.Body).Decode(&raw)
			mu.Lock()
			createPayloads = append(createPayloads, raw)
			created := protocol.BotDTO{
				ID:          "bot-created",
				UserID:      "u-v44",
				Name:        fmt.Sprint(raw["name"]),
				AvatarIcon:  protocol.NormalizeBotAvatarIcon(fmt.Sprint(raw["avatar_icon"])),
				AvatarColor: protocol.NormalizeBotAvatarColor(fmt.Sprint(raw["avatar_color"])),
				IsDefault:   false,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			botStore[created.ID] = created
			mu.Unlock()
			writeJSON(w, http.StatusCreated, protocol.OK(created))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/bots/") && strings.HasSuffix(r.URL.Path, "/organize"):
			patchCalls.Add(1)
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/bots/"), "/organize")
			var req protocol.OrganizeBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			b := botStore[id]
			if req.IsPinned != nil {
				b.IsPinned = *req.IsPinned
			}
			if req.SectionID != nil {
				sid := *req.SectionID
				b.SectionID = &sid
			} else if req.ClearSection != nil && *req.ClearSection {
				b.SectionID = nil
			}
			b.UpdatedAt = time.Now().UTC()
			botStore[id] = b
			list := make([]protocol.BotDTO, 0, len(botStore))
			for _, item := range botStore {
				list = append(list, item)
			}
			mu.Unlock()
			writeJSON(w, http.StatusOK, protocol.OK(protocol.OrganizeBotResponse{Bot: b, Bots: list}))
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/v1/bots/"):
			patchCalls.Add(1)
			id := strings.TrimPrefix(r.URL.Path, "/v1/bots/")
			var raw map[string]any
			_ = json.NewDecoder(r.Body).Decode(&raw)
			mu.Lock()
			patchPayloads = append(patchPayloads, raw)
			b := botStore[id]
			if v, ok := raw["name"].(string); ok {
				b.Name = v
			}
			if v, ok := raw["avatar_icon"].(string); ok {
				b.AvatarIcon = protocol.NormalizeBotAvatarIcon(v)
			}
			if v, ok := raw["avatar_color"].(string); ok {
				b.AvatarColor = protocol.NormalizeBotAvatarColor(v)
			}
			if v, ok := raw["is_pinned"].(bool); ok {
				b.IsPinned = v
			}
			b.UpdatedAt = time.Now().UTC()
			botStore[id] = b
			mu.Unlock()
			writeJSON(w, http.StatusOK, protocol.OK(b))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/messages"):
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMessagesResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoriesResponse{Scope: protocol.MemoryScopeBot}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/revisions":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoryRevisionsResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/blocklist":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoryBlocklistResponse{}))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/read"):
			w.WriteHeader(http.StatusNoContent)
		default:
			writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v44_ui.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v44", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

	app.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-v44",
		Email:    "v44@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{botStore["bot-fairy"]})
	app.SelectedBotID.Set("bot-fairy")
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabConfig)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Advance(240 * time.Millisecond)

	// 4. Default Fairy Inspector Settings: strictly minimal & hides "删除助手"
	if tt.HasText("删除助手") {
		t.Fatalf("default Fairy bot MUST hide 删除助手 button, texts=%v", tt.Texts())
	}
	for _, forbidden := range []string{"简介", "对话模型", "系统提示词", "System Prompt", "自动记住重要信息", "自动记忆", "头像字符"} {
		if tt.HasText(forbidden) {
			t.Fatalf("V4.4 Inspector Settings must NOT render %q, texts=%v", forbidden, tt.Texts())
		}
	}

	// 5. Switch Inspector to Memory tab so modal labels are unambiguous, then open Ultra-Minimal New Bot Dialog
	sh.InspectorTab.Set(InspectorTabMemory)
	tt.Frame()
	if err := tt.Click("新建助手"); err != nil {
		t.Fatalf("click 新建助手: %v", err)
	}
	tt.Frame()
	for _, forbidden := range []string{"简介", "模型", "系统提示词", "System Prompt", "自动记忆", "自动记住重要信息", "头像字符"} {
		if tt.HasText(forbidden) {
			t.Fatalf("V4.4 New Bot modal must NOT render %q, texts=%v", forbidden, tt.Texts())
		}
	}
	// Empty name keeps 创建 disabled (0 HTTP requests)
	_ = tt.Click("创建")
	time.Sleep(40 * time.Millisecond)
	tt.Frame()
	if createCalls.Load() != 0 {
		t.Fatalf("empty bot name must keep 创建 disabled (expected 0 HTTP calls, got %d)", createCalls.Load())
	}

	// Select color 晴空蓝 (sky) and 3D shape 方块 (square), type name 代码助手, and create
	if err := tt.Click("名称"); err != nil {
		t.Fatalf("focus New Bot 名称: %v", err)
	}
	tt.Type("代码助手")
	if err := tt.Click("颜色 晴空蓝"); err != nil {
		t.Fatalf("click 颜色 晴空蓝: %v", err)
	}
	if err := tt.Click("头像 方块"); err != nil {
		t.Fatalf("click 头像 方块: %v", err)
	}
	tt.Frame()
	if err := tt.Click("创建"); err != nil {
		t.Fatalf("click 创建: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if createCalls.Load() >= 1 && app.SelectedBotID.Peek() == "bot-created" {
			break
		}
		time.Sleep(20 * time.Millisecond)
		tt.Frame()
	}
	tt.Frame()
	if createCalls.Load() != 1 {
		t.Fatalf("expected 1 POST /v1/bots call, got %d", createCalls.Load())
	}
	mu.Lock()
	cPayload := createPayloads[0]
	mu.Unlock()
	if cPayload["name"] != "代码助手" || cPayload["avatar_icon"] != "square" || cPayload["avatar_color"] != "sky" {
		t.Fatalf("unexpected POST /v1/bots payload: %+v", cPayload)
	}
	for _, legacyKey := range []string{"avatar", "bio", "system_prompt", "model_id", "auto_memory_enabled"} {
		if _, exists := cPayload[legacyKey]; exists {
			t.Fatalf("V4.4 POST /v1/bots must NOT send legacy key %q: %+v", legacyKey, cPayload)
		}
	}

	// 6. Custom Bot Inspector Settings: shows 删除助手; Hero Avatar Popover live-updates color/icon and PATCHes server
	sh.InspectorTab.Set(InspectorTabConfig)
	tt.Frame()
	if !tt.HasText("删除助手") {
		t.Fatalf("custom bot MUST display 删除助手 in Inspector Settings, texts=%v", tt.Texts())
	}
	if err := tt.Click("更换头像与颜色"); err != nil {
		t.Fatalf("click Inspector 更换头像与颜色: %v", err)
	}
	tt.Frame()
	if err := tt.Click("颜色 珊瑚红"); err != nil {
		t.Fatalf("click Inspector 颜色 珊瑚红: %v", err)
	}
	if err := tt.Click("头像 闪星"); err != nil {
		t.Fatalf("click Inspector 头像 闪星: %v", err)
	}
	tt.Frame()

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if patchCalls.Load() >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
		tt.Frame()
	}
	tt.Frame()
	if patchCalls.Load() < 2 {
		t.Fatalf("expected >=2 PATCH /v1/bots/bot-created calls (color, icon), got %d", patchCalls.Load())
	}
	var updatedBot protocol.BotDTO
	for _, b := range app.Bots.Peek() {
		if b.ID == "bot-created" {
			updatedBot = b
		}
	}
	if updatedBot.AvatarColor != "coral" || updatedBot.AvatarIcon != "sparkle" {
		t.Fatalf("expected live-synced coral/sparkle custom bot, got %+v", updatedBot)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// 7. Command Palette (Cmd+K) displays bot items with V4.4 custom rows and switches cleanly
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Frame()
	if !tt.HasText("Fairy") || !tt.HasText("代码助手") {
		t.Fatalf("expected Command Palette to list Fairy and 代码助手, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// 8. Verify zero reactive hygiene violations
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites in V4.4 test: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked reads in V4.4 test: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects in V4.4 test: %v", se)
	}
}

func TestHeadlessV44Round2_InspectorP1RollbackRetryAndCleanup(t *testing.T) {
	now := time.Now().UTC()
	var failServer atomic.Bool
	var patchCalls atomic.Int32
	var mu sync.Mutex
	serverBot := protocol.BotDTO{
		ID:          "bot-p1",
		UserID:      "u-p1",
		Name:        "初始助手",
		AvatarIcon:  "spark",
		AvatarColor: "emerald",
		IsPinned:    false,
		IsDefault:   false,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && r.URL.Path == "/v1/bots/bot-p1" {
			patchCalls.Add(1)
			if failServer.Load() {
				writeJSON(w, http.StatusInternalServerError, protocol.Fail("ERR_INTERNAL", "server boom", nil))
				return
			}
			var req protocol.UpdateBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if req.Name != nil {
				serverBot.Name = *req.Name
			}
			if req.AvatarIcon != nil {
				serverBot.AvatarIcon = protocol.NormalizeBotAvatarIcon(*req.AvatarIcon)
			}
			if req.AvatarColor != nil {
				serverBot.AvatarColor = protocol.NormalizeBotAvatarColor(*req.AvatarColor)
			}
			if req.IsPinned != nil {
				serverBot.IsPinned = *req.IsPinned
			}
			serverBot.UpdatedAt = time.Now().UTC()
			resp := serverBot
			mu.Unlock()
			writeJSON(w, http.StatusOK, protocol.OK(resp))
			return
		}
		writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v44_p1.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.UpsertBot("u-p1", serverBot); err != nil {
		t.Fatalf("seed SQLite bot: %v", err)
	}
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-p1", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

	app.SetCurrentUser(&protocol.UserDTO{ID: "u-p1", Email: "p1@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{serverBot})
	app.SetSelectedBotID("bot-p1")
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabConfig)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Advance(240 * time.Millisecond)

	getBot := func() protocol.BotDTO {
		for _, b := range app.Bots.Peek() {
			if b.ID == "bot-p1" {
				return b
			}
		}
		return protocol.BotDTO{}
	}
	getDBBot := func() protocol.BotDTO {
		t.Helper()
		list, err := st.ListBots("u-p1")
		if err != nil || len(list) != 1 {
			t.Fatalf("ListBots unexpected: err=%v list=%+v", err, list)
		}
		return list[0]
	}

	// 1. Offline mode: clicking Hero avatar shows offline notice & NEVER pollutes SQLite or sends HTTP
	app.SetOfflineMode(true)
	tt.Frame()
	if err := tt.Click("更换头像与颜色"); err != nil {
		t.Fatalf("offline click avatar: %v", err)
	}
	tt.Frame()
	if !tt.HasText("当前处于离线只读模式") {
		t.Fatalf("expected offline error notice, texts=%v", tt.Texts())
	}
	if b := getBot(); b.AvatarColor != "emerald" {
		t.Fatalf("offline edit must keep App.Bots color emerald, got %q", b.AvatarColor)
	}
	if db := getDBBot(); db.AvatarColor != "emerald" {
		t.Fatalf("offline edit must NEVER pollute SQLite cached_bots, got %q", db.AvatarColor)
	}
	if patchCalls.Load() != 0 {
		t.Fatalf("offline edit must NOT call PATCH, got %d calls", patchCalls.Load())
	}

	// 2. Online + Server 500: edit Color & Name -> SQLite untouched, App.Bots rolled back, retry NOT locked!
	app.SetOfflineMode(false)
	failServer.Store(true)
	tt.Frame()

	if err := tt.Click("更换头像与颜色"); err != nil {
		t.Fatalf("open avatar popover: %v", err)
	}
	tt.Frame()
	if err := tt.Click("颜色 晴空蓝"); err != nil {
		t.Fatalf("500 click color: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if patchCalls.Load() >= 1 && strings.Contains(strings.Join(tt.Texts(), " "), "保存失败") && getBot().AvatarColor == "emerald" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	if b := getBot(); b.AvatarColor != "emerald" {
		t.Fatalf("500 PATCH must roll back App.Bots color to emerald, got %q", b.AvatarColor)
	}
	if db := getDBBot(); db.AvatarColor != "emerald" {
		t.Fatalf("500 PATCH must leave SQLite untouched (emerald), got %q", db.AvatarColor)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// Edit Name to "初始助手-新名" via Hero inline rename and press Enter while server returns 500
	if err := tt.Click("编辑助手名称"); err != nil {
		t.Fatalf("focus 编辑助手名称: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyRight)
	tt.Type("-新名")
	tt.Frame()
	// Live preview does NOT pollute SQLite!
	if db := getDBBot(); db.Name != "初始助手" {
		t.Fatalf("ApplyBotLocalPreview must NOT write to SQLite before PATCH succeeds, got %q", db.Name)
	}
	callsBeforeName500 := patchCalls.Load()
	tt.Key(0, ui.KeyEnter)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if patchCalls.Load() > callsBeforeName500 && getBot().Name == "初始助手" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	if b := getBot(); b.Name != "初始助手" {
		t.Fatalf("500 name PATCH must roll back App.Bots to 初始助手, got %q", b.Name)
	}
	if db := getDBBot(); db.Name != "初始助手" {
		t.Fatalf("500 name PATCH must keep SQLite 初始助手, got %q", db.Name)
	}

	// 3. Server recovers to 200 -> editing to the EXACT SAME name MUST retry & succeed!
	failServer.Store(false)
	callsBeforeRetry := patchCalls.Load()
	if err := tt.Click("编辑助手名称"); err != nil {
		t.Fatalf("reopen 编辑助手名称 for retry: %v", err)
	}
	tt.Frame()
	tt.Type("初始助手-新名")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if patchCalls.Load() > callsBeforeRetry && getBot().Name == "初始助手-新名" && getDBBot().Name == "初始助手-新名" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	if patchCalls.Load() <= callsBeforeRetry {
		t.Fatalf("retrying exact same name after 500 was permanently locked out (no PATCH sent)")
	}
	if b := getBot(); b.Name != "初始助手-新名" {
		t.Fatalf("expected retried name 初始助手-新名 saved to App.Bots, got %q", b.Name)
	}
	if db := getDBBot(); db.Name != "初始助手-新名" {
		t.Fatalf("expected retried name 初始助手-新名 persisted to SQLite, got %q", db.Name)
	}

	// 4. OnCleanup: uncommitted Name while offline rolls back cleanly when closing Inspector;
	//    uncommitted valid Name while online auto-commits when closing Inspector.
	if err := tt.Click("编辑助手名称"); err != nil {
		t.Fatalf("open inline rename before offline cleanup: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyRight)
	app.SetOfflineMode(true)
	tt.Frame()
	tt.Type("-离线脏草稿")
	tt.Frame()
	if getBot().Name != "初始助手-新名-离线脏草稿" {
		t.Fatalf("expected live preview before cleanup, got %q", getBot().Name)
	}
	sh.InspectorOpen.Set(false)
	tt.Advance(240 * time.Millisecond)
	if getBot().Name != "初始助手-新名" {
		t.Fatalf("OnCleanup while offline must roll back dirty preview to 初始助手-新名, got %q", getBot().Name)
	}

	// Reopen Inspector online, type "-自动保存", and close Inspector -> OnCleanup auto-submits PATCH!
	app.SetOfflineMode(false)
	sh.InspectorOpen.Set(true)
	tt.Advance(240 * time.Millisecond)
	if err := tt.Click("编辑助手名称"); err != nil {
		t.Fatalf("refocus 编辑助手名称: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyRight)
	tt.Type("-自动保存")
	tt.Frame()
	callsBeforeClose := patchCalls.Load()
	sh.InspectorOpen.Set(false)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if patchCalls.Load() > callsBeforeClose && getDBBot().Name == "初始助手-新名-自动保存" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if db := getDBBot(); db.Name != "初始助手-新名-自动保存" {
		t.Fatalf("OnCleanup while online must auto-commit valid unsaved name, got SQLite=%q", db.Name)
	}
}

func TestHeadlessV44Round2_P2ModalResetOutOfOrderComposerRenameAndExternalSync(t *testing.T) {
	now := time.Now().UTC()
	var patchCount atomic.Int32
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	firstPatchHit := make(chan struct{})
	releaseFirstPatch := make(chan struct{})
	var mu sync.Mutex
	var patchOrder []string
	curBot := protocol.BotDTO{
		ID:          "bot-p2",
		UserID:      "u-p2",
		Name:        "初始名",
		AvatarIcon:  "spark",
		AvatarColor: "emerald",
		IsPinned:    false,
		IsDefault:   false,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && r.URL.Path == "/v1/bots/bot-p2" {
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			var req protocol.UpdateBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			n := patchCount.Add(1)
			if n == 1 {
				// Hold 1st PATCH until subsequent rapid clicks are enqueued;
				// strict per-bot FIFO queue MUST NOT send PATCH #2/#3 concurrently!
				close(firstPatchHit)
				<-releaseFirstPatch
			}
			mu.Lock()
			if req.Name != nil {
				curBot.Name = *req.Name
			}
			if req.AvatarIcon != nil {
				curBot.AvatarIcon = protocol.NormalizeBotAvatarIcon(*req.AvatarIcon)
			}
			if req.AvatarColor != nil {
				curBot.AvatarColor = protocol.NormalizeBotAvatarColor(*req.AvatarColor)
			}
			if req.IsPinned != nil {
				curBot.IsPinned = *req.IsPinned
			}
			curBot.UpdatedAt = time.Now().UTC()
			patchOrder = append(patchOrder, curBot.AvatarColor+"/"+curBot.AvatarIcon)
			resp := curBot
			mu.Unlock()
			writeJSON(w, http.StatusOK, protocol.OK(resp))
			return
		}
		writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v44_p2.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	_ = st.UpsertBot("u-p2", curBot)
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-p2", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

	app.SetCurrentUser(&protocol.UserDTO{ID: "u-p2", Email: "p2@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{curBot})
	app.SetSelectedBotID("bot-p2")
	quotedMsg := protocol.MessageDTO{
		ID:        "m-asst-1",
		BotID:     "bot-p2",
		Seq:       1,
		Role:      protocol.MessageRoleAssistant,
		Content:   "这是旧助手的一条回复",
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: now,
	}
	app.Messages.Set([]protocol.MessageDTO{
		quotedMsg,
		{
			ID:        "m-user-2",
			BotID:     "bot-p2",
			Seq:       2,
			Role:      protocol.MessageRoleUser,
			Content:   "追问一下",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now.Add(time.Second),
			ReplyToPreview: &protocol.QuoteReplyPreviewDTO{
				MessageID: "m-asst-1",
				Seq:       1,
				Role:      protocol.MessageRoleAssistant,
				Snippet:   "这是旧助手的一条回复",
			},
		},
	})
	app.QuoteTarget.Set(&quotedMsg)
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabMemory)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Advance(240 * time.Millisecond)

	// --- P2-1: New Bot modal resets name/color/icon/err on Cancel and Escape ---
	if err := tt.Click("新建助手"); err != nil {
		t.Fatalf("open New Bot dialog: %v", err)
	}
	tt.Frame()
	if err := tt.Click("名称"); err != nil {
		t.Fatalf("focus New Bot name: %v", err)
	}
	tt.Type("未保存草稿")
	_ = tt.Click("颜色 珊瑚红")
	_ = tt.Click("头像 方块")
	tt.Frame()
	if !tt.HasText("未保存草稿") {
		t.Fatalf("expected typed draft in New Bot dialog")
	}
	// Close via Escape
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	// Reopen -> draft must be completely cleared!
	if err := tt.Click("新建助手"); err != nil {
		t.Fatalf("reopen New Bot dialog: %v", err)
	}
	tt.Frame()
	if tt.HasText("未保存草稿") {
		t.Fatalf("P2-1: New Bot dialog leaked previous draft after Escape reopen, texts=%v", tt.Texts())
	}
	// Type again and close via Cancel button
	if err := tt.Click("名称"); err != nil {
		t.Fatalf("focus New Bot name 2: %v", err)
	}
	tt.Type("取消草稿")
	tt.Frame()
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("click Cancel: %v", err)
	}
	tt.Frame()
	if err := tt.Click("新建助手"); err != nil {
		t.Fatalf("reopen New Bot dialog after Cancel: %v", err)
	}
	tt.Frame()
	if tt.HasText("取消草稿") {
		t.Fatalf("P2-1: New Bot dialog leaked previous draft after Cancel reopen, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// --- P2-2 + R2-P1-1: Rapid color + icon clicks in Hero Popover serialize strictly FIFO (never concurrent on wire) ---
	sh.InspectorTab.Set(InspectorTabConfig)
	tt.Frame()
	if err := tt.Click("更换头像与颜色"); err != nil {
		t.Fatalf("open Hero avatar popover: %v", err)
	}
	tt.Frame()
	if err := tt.Click("颜色 晴空蓝"); err != nil {
		t.Fatalf("click color sky: %v", err)
	}
	<-firstPatchHit
	if err := tt.Click("头像 闪星"); err != nil {
		t.Fatalf("click icon sparkle: %v", err)
	}
	tt.Frame()
	// Give queue a moment while PATCH #1 is blocked: PATCH #2 MUST remain queued (count still 1).
	time.Sleep(35 * time.Millisecond)
	if got := patchCount.Load(); got != 1 {
		t.Fatalf("R2-P1-1: expected strict per-bot FIFO serialization (patchCount=1 while #1 in-flight), got %d", got)
	}
	close(releaseFirstPatch)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if patchCount.Load() >= 2 {
			list, _ := st.ListBots("u-p2")
			if len(list) == 1 && list[0].AvatarColor == "sky" && list[0].AvatarIcon == "sparkle" {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	if maxInFlight.Load() != 1 {
		t.Fatalf("R2-P1-1: expected max concurrent in-flight PATCHes = 1, got %d", maxInFlight.Load())
	}
	mu.Lock()
	gotOrder := append([]string(nil), patchOrder...)
	mu.Unlock()
	if len(gotOrder) != 2 || gotOrder[0] != "sky/clover" || gotOrder[1] != "sky/sparkle" {
		t.Fatalf("R2-P1-1: expected strict FIFO server arrival [sky/clover sky/sparkle], got %v", gotOrder)
	}

	var botAfterOutOfOrder protocol.BotDTO
	for _, b := range app.Bots.Peek() {
		if b.ID == "bot-p2" {
			botAfterOutOfOrder = b
		}
	}
	if botAfterOutOfOrder.AvatarColor != "sky" || botAfterOutOfOrder.AvatarIcon != "sparkle" {
		t.Fatalf("P2-2: serialized PATCH did not converge UI state: %+v", botAfterOutOfOrder)
	}
	dbList, _ := st.ListBots("u-p2")
	if len(dbList) != 1 || dbList[0].AvatarColor != "sky" || dbList[0].AvatarIcon != "sparkle" {
		t.Fatalf("P2-2: serialized PATCH did not converge SQLite state: %+v", dbList)
	}

	// --- P2-3: Renaming bot via Hero inline rename reactively updates composer placeholder, quote strip, and inline quote preview ---
	if err := tt.Click("编辑助手名称"); err != nil {
		t.Fatalf("focus Inspector 编辑助手名称: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyRight)
	tt.Type("-改名后")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		dbNow, _ := st.ListBots("u-p2")
		if patchCount.Load() >= 3 && len(dbNow) == 1 && dbNow[0].Name == "初始名-改名后" &&
			tt.HasText("正在引用 初始名-改名后 (#1)：这是旧助手的一条回复") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	if !tt.HasText("正在引用 初始名-改名后 (#1)：这是旧助手的一条回复") {
		t.Fatalf("P2-3: composer quote strip did not reactively update bot name, texts=%v", tt.Texts())
	}
	if !tt.HasText("引用 初始名-改名后 (#1)：这是旧助手的一条回复") {
		t.Fatalf("P2-3: inline quote preview did not reactively update bot name, texts=%v", tt.Texts())
	}
	foundUpdatedPlaceholder := false
	for _, ai := range tt.AccessAll() {
		if ai.Focusable && strings.Contains(ai.Name, "给 初始名-改名后 发消息") {
			foundUpdatedPlaceholder = true
			break
		}
	}
	if !foundUpdatedPlaceholder {
		t.Fatalf("P2-3: composer placeholder did not reactively update to 给 初始名-改名后 发消息")
	}

	// --- P2-4: External Bot update (sidebar pin / SSE bot_updated) syncs open Inspector without duplicate PATCH ---
	// Blur 名称 first by clicking Inspector Memory -> back to Config (or clicking non-input)
	sh.InspectorTab.Set(InspectorTabMemory)
	tt.Frame()
	sh.InspectorTab.Set(InspectorTabConfig)
	tt.Frame()

	callsBeforeExt := patchCount.Load()
	extBot := botAfterOutOfOrder
	extBot.Name = "远端同步名"
	extBot.AvatarColor = "amber"
	extBot.AvatarIcon = "coffee"
	extBot.IsPinned = true
	app.SetBots([]protocol.BotDTO{extBot})
	tt.Frame()
	time.Sleep(50 * time.Millisecond)
	tt.Frame()

	if !tt.HasText("远端同步名") {
		t.Fatalf("P2-4: open Inspector did not reflect external rename 远端同步名, texts=%v", tt.Texts())
	}
	if patchCount.Load() != callsBeforeExt {
		t.Fatalf("P2-4: external sync triggered unexpected duplicate PATCH (%d -> %d)", callsBeforeExt, patchCount.Load())
	}

	// Reactive hygiene audit
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites in V4.4 Round 2 test: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked reads in V4.4 Round 2 test: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects in V4.4 Round 2 test: %v", se)
	}
}

func TestHeadlessV44Round3_FIFOSerializationErrorRecoveryAndNameBackspaceRestore(t *testing.T) {
	now := time.Now().UTC()
	var patchCount atomic.Int32
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	firstPatchHit := make(chan struct{})
	releaseFirstPatch := make(chan struct{})
	var mu sync.Mutex
	curBot := protocol.BotDTO{
		ID:          "bot-r3",
		UserID:      "u-r3",
		Name:        "原名",
		AvatarIcon:  "spark",
		AvatarColor: "emerald",
		IsPinned:    false,
		IsDefault:   false,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && r.URL.Path == "/v1/bots/bot-r3" {
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			var req protocol.UpdateBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			n := patchCount.Add(1)
			if n == 1 {
				// First PATCH blocks until second click is queued, then fails 500!
				close(firstPatchHit)
				<-releaseFirstPatch
				writeJSON(w, http.StatusInternalServerError, protocol.Fail(protocol.ErrInternal, "transient failure", nil))
				return
			}
			mu.Lock()
			if req.Name != nil {
				curBot.Name = *req.Name
			}
			if req.AvatarIcon != nil {
				curBot.AvatarIcon = protocol.NormalizeBotAvatarIcon(*req.AvatarIcon)
			}
			if req.AvatarColor != nil {
				curBot.AvatarColor = protocol.NormalizeBotAvatarColor(*req.AvatarColor)
			}
			if req.IsPinned != nil {
				curBot.IsPinned = *req.IsPinned
			}
			curBot.UpdatedAt = time.Now().UTC()
			resp := curBot
			mu.Unlock()
			writeJSON(w, http.StatusOK, protocol.OK(resp))
			return
		}
		writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v44_r3.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	_ = st.UpsertBot("u-r3", curBot)
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-r3", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

	app.SetCurrentUser(&protocol.UserDTO{ID: "u-r3", Email: "r3@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{curBot})
	app.SetSelectedBotID("bot-r3")
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabConfig)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Advance(240 * time.Millisecond)

	getBot := func() protocol.BotDTO {
		for _, b := range app.Bots.Peek() {
			if b.ID == "bot-r3" {
				return b
			}
		}
		return protocol.BotDTO{}
	}

	// 1. R2-P2-3: Type live preview into Hero inline rename, then backspace back to lastSaved.Name -> Hero/sidebar MUST restore immediately!
	if err := tt.Click("编辑助手名称"); err != nil {
		t.Fatalf("focus 编辑助手名称: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyRight)
	tt.Type("-预览")
	tt.Frame()
	if got := getBot().Name; got != "原名-预览" {
		t.Fatalf("expected live preview 原名-预览, got %q", got)
	}
	for i := 0; i < 3; i++ {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Frame()
	if got := getBot().Name; got != "原名" {
		t.Fatalf("R2-P2-3: backspacing back to lastSaved.Name must restore Hero/sidebar preview to 原名, got %q", got)
	}
	if patchCount.Load() != 0 {
		t.Fatalf("R2-P2-3: backspacing back to lastSaved.Name must not send spurious PATCH, got %d", patchCount.Load())
	}

	// Type >50 chars (shows length notice), then backspace back to 原名 -> clears error & restores preview.
	longSuffix := strings.Repeat("字", 50)
	tt.Type(longSuffix)
	tt.Frame()
	if !tt.HasText("助手名称不能超过 50 个字符") {
		t.Fatalf("expected >50 char error notice, texts=%v", tt.Texts())
	}
	for i := 0; i < 50; i++ {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Frame()
	if tt.HasText("助手名称不能超过 50 个字符") {
		t.Fatalf("R2-P2-3: backspacing back to lastSaved.Name must clear length error notice")
	}
	if got := getBot().Name; got != "原名" {
		t.Fatalf("R2-P2-3: backspacing from >50 chars back to lastSaved.Name must restore 原名, got %q", got)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// 2. R2-P1-1: Earlier queued PATCH fails 500 while newer PATCH is queued -> newer PATCH runs serially & succeeds without rollback!
	if err := tt.Click("更换头像与颜色"); err != nil {
		t.Fatalf("open Hero avatar popover: %v", err)
	}
	tt.Frame()
	if err := tt.Click("颜色 珊瑚红"); err != nil {
		t.Fatalf("click color coral: %v", err)
	}
	<-firstPatchHit
	if err := tt.Click("头像 闪星"); err != nil {
		t.Fatalf("click icon sparkle: %v", err)
	}
	tt.Frame()
	close(releaseFirstPatch)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		dbList, _ := st.ListBots("u-r3")
		if patchCount.Load() >= 2 && len(dbList) == 1 && dbList[0].AvatarColor == "coral" && dbList[0].AvatarIcon == "sparkle" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()

	if maxInFlight.Load() != 1 {
		t.Fatalf("R2-P1-1: expected max concurrent in-flight PATCHes = 1, got %d", maxInFlight.Load())
	}
	if b := getBot(); b.AvatarColor != "coral" || b.AvatarIcon != "sparkle" {
		t.Fatalf("R2-P1-1: earlier 500 must NOT roll back newer queued click, got %+v", b)
	}
	if strings.Contains(strings.Join(tt.Texts(), " "), "保存失败") {
		t.Fatalf("R2-P1-1: earlier 500 must NOT leave stale 保存失败 notice after newer PATCH succeeded, texts=%v", tt.Texts())
	}
	dbList, _ := st.ListBots("u-r3")
	if len(dbList) != 1 || dbList[0].AvatarColor != "coral" || dbList[0].AvatarIcon != "sparkle" {
		t.Fatalf("R2-P1-1: expected SQLite {coral, sparkle}, got %+v", dbList)
	}

	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites in V4.4 Round 3 test: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked reads in V4.4 Round 3 test: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects in V4.4 Round 3 test: %v", se)
	}
}
