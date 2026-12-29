package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func assertV28CleanReactive(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("%s: unexpected OwnedWrites: %v", label, ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("%s: unexpected Untracked: %v", label, ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("%s: unexpected StaticEffects: %v", label, se)
	}
}

// TestV28_MemoryExtractHealthFormattingAndStates verifies D6 three-state resolution,
// same-day HH:MM vs cross-day MM-DD HH:MM formatting in local timezone, and degraded
// reason handling (with and without sanitized error text).
func TestV28_MemoryExtractHealthFormattingAndStates(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	now := time.Date(2026, 4, 20, 18, 0, 0, 0, loc)

	// 1. Empty state (nil)
	p := model.FormatMemoryExtractHealth(nil, loc, now)
	if p.State != model.MemoryExtractHealthStateEmpty || p.StatusText != "尚无提炼记录" || p.Reason != "" {
		t.Fatalf("nil health: got %+v", p)
	}

	// 2. 1-2 transient failures before first success stay Empty (no premature alert)
	for _, fails := range []int{1, 2} {
		p = model.FormatMemoryExtractHealth(&protocol.MemoryExtractHealthDTO{
			Status:              protocol.MemoryExtractHealthEmpty,
			ConsecutiveFailures: fails,
			LastErrorSummary:    "临时网络波动",
		}, loc, now)
		if p.State != model.MemoryExtractHealthStateEmpty || p.StatusText != "尚无提炼记录" || p.Reason != "" {
			t.Fatalf("pre-success fails=%d: got %+v", fails, p)
		}
	}

	// 3. Normal state: same-day HH:MM in local timezone
	sameDayUTC := time.Date(2026, 4, 20, 6, 8, 0, 0, time.UTC) // 14:08 Asia/Shanghai
	p = model.FormatMemoryExtractHealth(&protocol.MemoryExtractHealthDTO{
		Status:              protocol.MemoryExtractHealthOK,
		ConsecutiveFailures: 0,
		LastSuccessAt:       &sameDayUTC,
	}, loc, now)
	if p.State != model.MemoryExtractHealthStateOK || p.StatusText != "运行正常（最近成功 14:08）" || p.Reason != "" {
		t.Fatalf("same-day ok: got %+v", p)
	}

	// 4. Normal state: cross-day MM-DD HH:MM in local timezone
	crossDayUTC := time.Date(2026, 4, 18, 23, 30, 0, 0, time.UTC) // 2026-04-19 07:30 Asia/Shanghai
	p = model.FormatMemoryExtractHealth(&protocol.MemoryExtractHealthDTO{
		Status:              protocol.MemoryExtractHealthOK,
		ConsecutiveFailures: 1,
		LastSuccessAt:       &crossDayUTC,
	}, loc, now)
	if p.State != model.MemoryExtractHealthStateOK || p.StatusText != "运行正常（最近成功 04-19 07:30）" || p.Reason != "" {
		t.Fatalf("cross-day ok: got %+v", p)
	}

	// 5. Degraded state (>=3) with sanitized reason
	p = model.FormatMemoryExtractHealth(&protocol.MemoryExtractHealthDTO{
		Status:              protocol.MemoryExtractHealthDegraded,
		ConsecutiveFailures: 3,
		LastSuccessAt:       &sameDayUTC,
		LastErrorSummary:    "记忆模型鉴权失败（403），请检查模型配置或 API Key",
	}, loc, now)
	if p.State != model.MemoryExtractHealthStateDegraded ||
		p.StatusText != "连续失败 3 次" ||
		p.Reason != "记忆模型鉴权失败（403），请检查模型配置或 API Key" {
		t.Fatalf("degraded with reason: got %+v", p)
	}

	// 6. Degraded state (>=3) without reason
	p = model.FormatMemoryExtractHealth(&protocol.MemoryExtractHealthDTO{
		Status:              protocol.MemoryExtractHealthDegraded,
		ConsecutiveFailures: 5,
		LastErrorSummary:    "",
	}, loc, now)
	if p.State != model.MemoryExtractHealthStateDegraded || p.StatusText != "连续失败 5 次" || p.Reason != "" {
		t.Fatalf("degraded without reason: got %+v", p)
	}
}

// TestHeadlessV28_AdminMemoryExtractHealthRow_LightDark verifies Light & Dark rendering of
// Admin -> 系统 -> 记忆长期治理 -> 记忆提炼运行状态 across:
//   - Empty state (including 1-2 pre-success transient failures)
//   - Normal state (same-day HH:MM and cross-day MM-DD HH:MM)
//   - Degraded state (>=3 failures, long sanitized reason with 2-line wrap + hover Tooltip, and no-reason variant)
//   - Auto-recovery after saving extract model config in Admin -> 模型
//   - Reactive contract: OwnedWrites == 0, Untracked == 0, StaticEffects == 0
//   - Ordinary user memory panel (sheet_memory.go) exposes zero extract health or technical terms
func TestHeadlessV28_AdminMemoryExtractHealthRow_LightDark(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}

	for _, themeMode := range []string{"light", "dark"} {
		t.Run("theme_"+themeMode, func(t *testing.T) {
			var (
				mu         sync.Mutex
				patchCount int
				healthNow  = &protocol.MemoryExtractHealthDTO{
					Status:              protocol.MemoryExtractHealthDegraded,
					ConsecutiveFailures: 4,
					LastErrorSummary:    "记忆模型鉴权失败（403），请检查后台提炼模型的 API Key、基础地址及额度配置，保存有效模型后将自动恢复提炼任务",
				}
			)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPatch && r.URL.Path == "/v1/admin/settings":
					var req protocol.UpdateSystemSettingsRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					mu.Lock()
					patchCount++
					// Saving extract model resets health on server (D6 auto-recovery)
					resetHealth := &protocol.MemoryExtractHealthDTO{
						Status:              protocol.MemoryExtractHealthEmpty,
						ConsecutiveFailures: 0,
					}
					healthNow = resetHealth
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SystemSettingsDTO{
						ExtractModelID:        req.ExtractModelID,
						ContextCompactModelID: req.ContextCompactModelID,
						MemoryBudget:          protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
						MemoryExtractHealth:   resetHealth,
					}))
				case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/settings":
					mu.Lock()
					h := model.CloneMemoryExtractHealth(healthNow)
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SystemSettingsDTO{
						MemoryBudget:        protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
						MemoryExtractHealth: h,
					}))
				default:
					_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
				}
			}))
			defer srv.Close()

			st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v28_render_"+themeMode+".db"))
			if err != nil {
				t.Fatalf("OpenLocalStore: %v", err)
			}
			defer st.Close()
			secrets := model.NewMemorySecretStore()
			client := model.NewClient(srv.URL, "dev-v28-"+themeMode, secrets, srv.Client())
			client.SetTimezone("Asia/Shanghai")
			app := model.NewAppState(st, client, secrets)
			defer app.Shutdown()
			sh := NewShellUI(app)

			app.SetCurrentUser(&protocol.UserDTO{ID: "u-admin", Nickname: "Admin", Role: protocol.RoleAdmin, Status: protocol.UserStatusActive})
			app.SetGate(model.GateReady)
			app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u-admin", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true}})
			app.SetSelectedBotID("bot-1")
			app.AdminModels.Set([]protocol.AdminModelDTO{
				{ModelDTO: protocol.ModelDTO{ID: "m-main", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4o", DisplayName: "GPT-4o", IsDefault: true, IsEnabled: true}},
				{ModelDTO: protocol.ModelDTO{ID: "m-extract", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-haiku-4", DisplayName: "Claude Haiku 4", IsEnabled: true}},
			})

			sleepCfg := model.DefaultMemorySleepPolicy()
			nowLocal := time.Now().In(loc)
			app.AdminMemorySleep.Set(&model.SystemSettingsV25Meta{
				MemorySleep: &sleepCfg,
				MemorySleepStatus: &model.MemorySleepOverviewDTO{
					LastRunAt:  &nowLocal,
					LastStatus: "healthy",
				},
			})

			// Start with Empty state (nil MemoryExtractHealth)
			app.AdminSettings.Set(&protocol.SystemSettingsDTO{
				ExtractModelID: strPtr("m-main"),
				MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
			})

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
					if themeMode == "dark" {
						uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
					} else {
						uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
					}
				}
				renderRootView(sh)
			}, 1360, 3200)

			sh.ActiveRoute.Set(RouteAdmin)
			sh.AdminTab.Set(AdminTabSystem)
			tt.Frame()

			// 1. Empty state
			if !tt.HasText("记忆整理") || !tt.HasText("夜间自动整理") || !tt.HasText("提炼状态") {
				t.Fatalf("theme=%s: missing governance rows, texts=%v", themeMode, tt.Texts())
			}
			if !tt.HasText("尚无提炼记录") {
				t.Fatalf("theme=%s: expected empty state copy 尚无提炼记录, texts=%v", themeMode, tt.Texts())
			}
			if tt.HasText("重置") || tt.HasText("手动重置") {
				t.Fatalf("theme=%s: must not render manual reset button", themeMode)
			}
			assertV28CleanReactive(t, tt, themeMode+"/empty")

			// 1b. Pre-success 2 transient failures still Empty (no premature alert)
			app.AdminSettings.Set(&protocol.SystemSettingsDTO{
				ExtractModelID: strPtr("m-main"),
				MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
				MemoryExtractHealth: &protocol.MemoryExtractHealthDTO{
					Status:              protocol.MemoryExtractHealthEmpty,
					ConsecutiveFailures: 2,
					LastErrorSummary:    "偶发抖动不应提前告警",
				},
			})
			tt.Frame()
			if !tt.HasText("尚无提炼记录") || tt.HasText("连续失败") || tt.HasText("偶发抖动不应提前告警") {
				t.Fatalf("theme=%s: expected 2 pre-success failures to remain empty without alert, texts=%v", themeMode, tt.Texts())
			}
			assertV28CleanReactive(t, tt, themeMode+"/pre-success-transient")

			// 2. Normal state — same local day (HH:MM)
			sameDayLocal := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 5, 0, 0, loc)
			sameDayUTC := sameDayLocal.UTC()
			expectedSameDay := "运行正常（最近成功 " + sameDayLocal.Format("15:04") + "）"
			app.AdminSettings.Set(&protocol.SystemSettingsDTO{
				ExtractModelID: strPtr("m-main"),
				MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
				MemoryExtractHealth: &protocol.MemoryExtractHealthDTO{
					Status:              protocol.MemoryExtractHealthOK,
					ConsecutiveFailures: 0,
					LastSuccessAt:       &sameDayUTC,
				},
			})
			tt.Frame()
			if !tt.HasText(expectedSameDay) {
				t.Fatalf("theme=%s: expected same-day ok text %q, texts=%v", themeMode, expectedSameDay, tt.Texts())
			}
			assertV28CleanReactive(t, tt, themeMode+"/ok-same-day")

			// 2b. Normal state — cross day (MM-DD HH:MM)
			crossDayLocal := nowLocal.AddDate(0, 0, -2)
			crossDayUTC := crossDayLocal.UTC()
			expectedCrossDay := "运行正常（最近成功 " + crossDayLocal.Format("01-02 15:04") + "）"
			app.AdminSettings.Set(&protocol.SystemSettingsDTO{
				ExtractModelID: strPtr("m-main"),
				MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
				MemoryExtractHealth: &protocol.MemoryExtractHealthDTO{
					Status:              protocol.MemoryExtractHealthOK,
					ConsecutiveFailures: 0,
					LastSuccessAt:       &crossDayUTC,
				},
			})
			tt.Frame()
			if !tt.HasText(expectedCrossDay) {
				t.Fatalf("theme=%s: expected cross-day ok text %q, texts=%v", themeMode, expectedCrossDay, tt.Texts())
			}
			assertV28CleanReactive(t, tt, themeMode+"/ok-cross-day")

			// 3. Degraded state (>=3 failures) with long sanitized reason + 2-line wrap + hover Tooltip
			longReason := "记忆模型鉴权失败（403），请检查后台提炼模型的 API Key、基础地址及额度配置，保存有效模型后将自动恢复提炼任务"
			app.AdminSettings.Set(&protocol.SystemSettingsDTO{
				ExtractModelID: strPtr("m-main"),
				MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
				MemoryExtractHealth: &protocol.MemoryExtractHealthDTO{
					Status:              protocol.MemoryExtractHealthDegraded,
					ConsecutiveFailures: 4,
					LastSuccessAt:       &sameDayUTC,
					LastErrorSummary:    longReason,
				},
			})
			tt.Frame()
			if !tt.HasText("连续失败 4 次") {
				t.Fatalf("theme=%s: expected degraded status 连续失败 4 次, texts=%v", themeMode, tt.Texts())
			}
			if !tt.HasText(longReason) {
				t.Fatalf("theme=%s: expected sanitized failure reason beneath title, texts=%v", themeMode, tt.Texts())
			}

			// Verify hovering the warning reason shows the full Tooltip (no truncation loss)
			var reasonBounds ui.Rect
			foundReason := false
			for _, ai := range tt.AccessAll() {
				if ai.Name == "记忆提炼失败原因" && ai.Bounds.W > 0 && ai.Bounds.H > 0 {
					reasonBounds = ai.Bounds
					foundReason = true
					break
				}
			}
			if !foundReason {
				t.Fatalf("theme=%s: expected accessible element 记忆提炼失败原因 for Tooltip target", themeMode)
			}
			tt.MoveTo(ui.Point{X: reasonBounds.X + reasonBounds.W/2, Y: reasonBounds.Y + reasonBounds.H/2})
			tt.Advance(700 * time.Millisecond)
			tt.Frame()
			occurrences := 0
			for _, txt := range tt.Texts() {
				if txt == longReason {
					occurrences++
				}
			}
			if occurrences < 2 {
				t.Fatalf("theme=%s: expected hovered Tooltip to display full reason alongside inline text (occurrences=%d)", themeMode, occurrences)
			}
			assertV28CleanReactive(t, tt, themeMode+"/degraded-with-tooltip")

			// 3b. Degraded state without reason hides reason sub-line
			app.AdminSettings.Set(&protocol.SystemSettingsDTO{
				ExtractModelID: strPtr("m-main"),
				MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
				MemoryExtractHealth: &protocol.MemoryExtractHealthDTO{
					Status:              protocol.MemoryExtractHealthDegraded,
					ConsecutiveFailures: 3,
					LastErrorSummary:    "",
				},
			})
			tt.Frame()
			if !tt.HasText("连续失败 3 次") || tt.HasText(longReason) {
				t.Fatalf("theme=%s: expected degraded without reason to hide previous reason, texts=%v", themeMode, tt.Texts())
			}
			assertV28CleanReactive(t, tt, themeMode+"/degraded-no-reason")

			// 4. Auto-recovery: edit extract model in Admin -> 模型 -> PATCH resets MemoryExtractHealth -> System tab reflects fresh state
			sh.AdminTab.Set(AdminTabModels)
			tt.Frame()
			if err := tt.Click("记忆提取"); err != nil {
				t.Fatalf("theme=%s: open 记忆提取 select: %v", themeMode, err)
			}
			if err := tt.Click("Claude Haiku 4 · Anthropic"); err != nil {
				t.Fatalf("theme=%s: pick Claude Haiku 4: %v", themeMode, err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				mu.Lock()
				n := patchCount
				mu.Unlock()
				cfg := app.AdminSettings.Peek()
				if n >= 1 && cfg != nil && cfg.ExtractModelID != nil && *cfg.ExtractModelID == "m-extract" {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			sh.AdminTab.Set(AdminTabSystem)
			tt.Frame()
			if !tt.HasText("尚无提炼记录") || tt.HasText("连续失败") {
				t.Fatalf("theme=%s: expected auto-refreshed health after saving extract model, texts=%v", themeMode, tt.Texts())
			}
			assertV28CleanReactive(t, tt, themeMode+"/auto-recovery")

			// 5. Ordinary user memory panel must never surface extract health or technical terms
			app.GlobalMemory.Memories.Set([]protocol.MemoryDTO{{
				ID:        "mem-u-1",
				UserID:    "u-admin",
				Scope:     protocol.MemoryScopeGlobal,
				Tier:      protocol.MemoryTierHot,
				Status:    protocol.MemoryStatusActive,
				Content:   "喜欢喝美式咖啡",
				CreatedAt: nowLocal,
				UpdatedAt: nowLocal,
			}})
			app.GlobalMemory.Budget.Set(protocol.MemoryBudgetDTO{UsedTokens: 20, MaxTokens: 2500, UsedCount: 1, MaxCount: 100})
			sh.ActiveRoute.Set(RouteSettings)
			sh.SettingsTab.Set(SettingsTabProfile)
			tt.Frame()
			if tt.HasText("提炼状态") || tt.HasText("记忆提炼运行状态") || tt.HasText("尚无提炼记录") || tt.HasText("连续失败") {
				t.Fatalf("theme=%s: ordinary user memory panel must not expose extraction health, texts=%v", themeMode, tt.Texts())
			}
			assertV28CleanReactive(t, tt, themeMode+"/user-memory-clean")
		})
	}
}

// TestV28_SheetMemoryZeroHealthReference verifies that desktop/sheet_memory.go has
// zero references to MemoryExtractHealth or admin extraction health copy (D6 redline).
func TestV28_SheetMemoryZeroHealthReference(t *testing.T) {
	raw, err := os.ReadFile("sheet_memory.go")
	if err != nil {
		t.Fatalf("read sheet_memory.go: %v", err)
	}
	src := string(raw)
	for _, forbidden := range []string{
		"MemoryExtractHealth",
		"memory_extract_health",
		"记忆提炼运行状态",
		"尚无提炼记录",
		"连续失败",
	} {
		if strings.Contains(src, forbidden) {
			t.Fatalf("sheet_memory.go must not reference %q", forbidden)
		}
	}
}
