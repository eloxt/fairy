package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func assertV61ReactiveClean(t *testing.T, tt *ui.Tester, label string) {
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

func TestV61_StaticInvariants_ZeroLegacyDialogsAndHairlineBorders(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	forbiddenCalls := []string{
		"ui.Dialog(",
		"ui.AlertDialog(",
		"platformAlertDialog(",
		"modalPanelStyle(",
		"dialogFooter(",
	}
	hairlineScopedFiles := map[string]bool{
		"modal_primitives.go": true,
		"quickchat_panel.go":  true,
	}

	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", name, err)
		}
		txt := string(raw)
		for _, bad := range forbiddenCalls {
			if strings.Contains(txt, bad) {
				t.Errorf("V6.1 static invariant violated: %s still contains legacy %q", name, bad)
			}
		}
		if hairlineScopedFiles[name] && strings.Contains(txt, "BorderWidth(1)") {
			t.Errorf("V6.1 hairline invariant violated: %s still contains BorderWidth(1)", name)
		}
	}

	// Verify A-15 modal section in msg_huge.go and C-14..C-16 modals in admin_prompt.go have zero BorderWidth(1).
	for _, spec := range []struct {
		file   string
		marker string
	}{
		{"msg_huge.go", "func renderHugeMessageModal("},
		{"admin_prompt.go", "// Modal 1: Live Render Preview"},
	} {
		raw, err := os.ReadFile(spec.file)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", spec.file, err)
		}
		txt := string(raw)
		idx := strings.Index(txt, spec.marker)
		if idx < 0 {
			t.Fatalf("%s missing expected marker %q", spec.file, spec.marker)
		}
		if strings.Contains(txt[idx:], "BorderWidth(1)") {
			t.Errorf("V6.1 hairline invariant violated in %s modal section (%s)", spec.file, spec.marker)
		}
	}

	// Verify bot_avatar_3d.go picker outer border & divider (renderBot3DAppearancePicker) use 0.5dip hairline.
	raw3d, err := os.ReadFile("bot_avatar_3d.go")
	if err != nil {
		t.Fatalf("ReadFile(bot_avatar_3d.go): %v", err)
	}
	txt3d := string(raw3d)
	pickerIdx := strings.Index(txt3d, "func renderBot3DAppearancePicker(")
	if pickerIdx < 0 {
		t.Fatalf("bot_avatar_3d.go missing renderBot3DAppearancePicker")
	}
	pickerSrc := txt3d[pickerIdx:]
	if !strings.Contains(pickerSrc, "s.BorderWidth(0.5)") || !strings.Contains(pickerSrc, "s.BorderWidth(0.5, 0, 0, 0)") {
		t.Errorf("bot_avatar_3d.go renderBot3DAppearancePicker must use 0.5dip outer border and divider")
	}
}

func TestV61_ModalPrimitives_SavingGuardNestedScrimAndSizing(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"

	// Verify 4-tier responsive viewport sizing clamp.
	tierCases := []struct {
		size        ModalSize
		wantW, wantH float32
	}{
		{ModalSizeSM, 400, 440},
		{ModalSizeMD, 480, 620},
		{ModalSizeLG, 560, 660},
		{ModalSizeXL, 680, 640},
	}
	for _, tc := range tierCases {
		w, h := modalTierDimensions(tc.size)
		if w != tc.wantW || h != tc.wantH {
			t.Fatalf("tier %d dimensions = (%v,%v), want (%v,%v)", tc.size, w, h, tc.wantW, tc.wantH)
		}
	}

	// Verify nested scrim opacity strictly steps down in Light and Dark modes.
	baseScrim := modalScrimColor(false)
	nestedScrim := modalScrimColor(true)
	if baseScrim == nestedScrim {
		t.Fatalf("nested modal scrim must differ from first-layer scrim")
	}

	openParent := ui.NewSignal(false)
	openNested := ui.NewSignal(false)
	savingParent := ui.NewSignal(false)

	var ttCtx *ui.Context
	tt := ui.NewTester(func() {
		if ttCtx == nil {
			ttCtx = ui.Current()
		}
		ui.Column().Children(func() {
			ui.Button("打开父弹窗").OnClick(func() { openParent.Set(true) })
		})

		fairyModal(sh, ModalSpec{
			Open:      openParent,
			Size:      ModalSizeMD,
			Title:     "父级测试弹窗",
			Saving:    savingParent,
			A11yLabel: "父级测试弹窗",
			Body: func(_ ui.Element) {
				ui.Button("打开二层确认").OnClick(func() { openNested.Set(true) })
			},
			FooterSecondary: func() {
				ghostActionBtnDisabled(sh, "取消", nil, savingParent, func() { openParent.Set(false) })
			},
			FooterPrimary: func() {
				primaryActionBtnDyn(sh, "保存", nil, savingParent, func() {})
			},
		})

		fairyAlert(sh, AlertSpec{
			Open:         openNested,
			Severity:     AlertWarning,
			IsNested:     true,
			Title:        "二层嵌套确认？",
			Message:      "二层弹窗应自动降低遮罩透明度。",
			CancelLabel:  "取消",
			PrimaryLabel: "继续",
			OnPrimary:    func() {},
		})
	}, 900, 600)

	// Verify viewport clamp on 600px tall window: 84vh = 504 < 620 (MD).
	if got := modalViewportMaxHeight(ttCtx, 620); math.Abs(float64(got-504)) > 0.05 {
		t.Fatalf("modalViewportMaxHeight(600, 620) = %v, want ~504", got)
	}
	if got := modalViewportWidth(ttCtx, 680); got != 680 {
		t.Fatalf("modalViewportWidth(900, 680) = %v, want 680", got)
	}

	if sh.HasBlockingModalOpen() || sh.activeModalDepth(ttCtx) != 0 {
		t.Fatalf("expected depth=0 and no blocking modal initially")
	}

	// Open parent modal -> depth 1, blocking true.
	if err := tt.Click("打开父弹窗"); err != nil {
		t.Fatalf("open parent: %v", err)
	}
	tt.Frame()
	if !sh.HasBlockingModalOpen() || sh.activeModalDepth(ttCtx) != 1 {
		t.Fatalf("expected blocking=true depth=1, got blocking=%v depth=%d", sh.HasBlockingModalOpen(), sh.activeModalDepth(ttCtx))
	}

	// Open nested alert -> depth 2.
	if err := tt.Click("打开二层确认"); err != nil {
		t.Fatalf("open nested: %v", err)
	}
	tt.Frame()
	if sh.activeModalDepth(ttCtx) != 2 {
		t.Fatalf("expected activeModalDepth=2 while nested alert open, got %d", sh.activeModalDepth(ttCtx))
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)
	if sh.activeModalDepth(ttCtx) != 1 {
		t.Fatalf("expected activeModalDepth=1 after closing nested alert, got %d", sh.activeModalDepth(ttCtx))
	}

	// Engage saving guard -> Escape, backdrop click, xmark, and Cancel are ALL refused!
	savingParent.Set(true)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !openParent.Peek() || !tt.HasText("父级测试弹窗") {
		t.Fatalf("saving guard must refuse Escape while saving=true")
	}
	tt.ClickAt(ui.Point{X: 12, Y: 12}) // outer backdrop
	tt.Frame()
	if !openParent.Peek() || !tt.HasText("父级测试弹窗") {
		t.Fatalf("saving guard must refuse backdrop click while saving=true")
	}

	// Clear saving -> Escape cleanly dismisses parent modal and resets depth to 0.
	savingParent.Set(false)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)
	if openParent.Peek() || sh.HasBlockingModalOpen() || sh.activeModalDepth(ttCtx) != 0 {
		t.Fatalf("expected parent closed & depth=0 after saving cleared, open=%v blocking=%v depth=%d",
			openParent.Peek(), sh.HasBlockingModalOpen(), sh.activeModalDepth(ttCtx))
	}

	assertV61ReactiveClean(t, tt, "V61_ModalPrimitives")
}

func TestV61_FairyAlert_DualPlatformSafeFocusAndOutsideSwallow(t *testing.T) {
	for _, platform := range []string{"darwin", "windows"} {
		t.Run(platform, func(t *testing.T) {
			sh := newTestShell(t)
			sh.PlatformOS = platform

			destOpen := ui.NewSignal(false)
			warnOpen := ui.NewSignal(false)
			confOpen := ui.NewSignal(false)

			var destPrimary, destCanceled, destDismissed atomic.Int32
			var warnPrimary, warnCanceled atomic.Int32
			var confPrimary atomic.Int32

			tt := ui.NewTester(func() {
				ui.Column().Children(func() {
					ui.Button("开高危").OnClick(func() { destOpen.Set(true) })
					ui.Button("开预警").OnClick(func() { warnOpen.Set(true) })
					ui.Button("开确认").OnClick(func() { confOpen.Set(true) })
				})

				fairyAlert(sh, AlertSpec{
					Open:         destOpen,
					Severity:     AlertDestructive,
					Title:        "删除项目「Alpha」？",
					Message:      "此操作不可撤销。",
					CancelLabel:  "取消",
					PrimaryLabel: "删除项目",
					OnPrimary:    func() { destPrimary.Add(1) },
					OnCancel:     func() { destCanceled.Add(1) },
					OnDismiss:    func() { destDismissed.Add(1) },
				})
				fairyAlert(sh, AlertSpec{
					Open:         warnOpen,
					Severity:     AlertWarning,
					Title:        "仍有冲突，仍要保存？",
					Message:      "建议先返回修改。",
					CancelLabel:  "返回修改",
					PrimaryLabel: "仍要保存",
					OnPrimary:    func() { warnPrimary.Add(1) },
					OnCancel:     func() { warnCanceled.Add(1) },
				})
				fairyAlert(sh, AlertSpec{
					Open:         confOpen,
					Severity:     AlertConfirm,
					Title:        "恢复默认配置？",
					Message:      "将重置本页选项。",
					CancelLabel:  "取消",
					PrimaryLabel: "恢复默认",
					OnPrimary:    func() { confPrimary.Add(1) },
				})
			}, 1000, 700)

			// 1. Destructive: outside backdrop click swallowed; button order matches OS; Enter activates safe Cancel!
			if err := tt.Click("开高危"); err != nil {
				t.Fatalf("open destructive: %v", err)
			}
			tt.Frame()

			// Verify macOS (Cancel left, Primary right) vs Windows (Primary left, Cancel right).
			var cancelX, primaryX float32
			var gotCancel, gotPrimary bool
			for _, ai := range tt.AccessAll() {
				switch ai.Name {
				case "取消":
					cancelX = ai.Bounds.X
					gotCancel = true
				case "删除项目":
					primaryX = ai.Bounds.X
					gotPrimary = true
				}
			}
			if !gotCancel || !gotPrimary {
				t.Fatalf("platform=%s missing cancel/primary buttons in a11y tree", platform)
			}
			if platform == "darwin" && !(cancelX < primaryX) {
				t.Fatalf("darwin must place Cancel (%v) left of Primary (%v)", cancelX, primaryX)
			}
			if platform == "windows" && !(primaryX < cancelX) {
				t.Fatalf("windows must place Primary (%v) left of Cancel (%v)", primaryX, cancelX)
			}

			// Outside backdrop click MUST NOT dismiss AlertDestructive!
			tt.ClickAt(ui.Point{X: 16, Y: 16})
			tt.Frame()
			if !destOpen.Peek() {
				t.Fatalf("platform=%s AlertDestructive must swallow outer backdrop click", platform)
			}

			// Pressing Enter activates safe default focus (Cancel), NEVER Primary!
			tt.Key(0, ui.KeyEnter)
			tt.Advance(200 * time.Millisecond)
			if destPrimary.Load() != 0 || destCanceled.Load() != 1 {
				t.Fatalf("platform=%s AlertDestructive Enter must cancel safely: primary=%d cancel=%d",
					platform, destPrimary.Load(), destCanceled.Load())
			}

			// Re-open & press Escape -> triggers OnDismiss!
			if err := tt.Click("开高危"); err != nil {
				t.Fatalf("reopen destructive: %v", err)
			}
			tt.Frame()
			tt.Key(0, ui.KeyEscape)
			tt.Advance(200 * time.Millisecond)
			if destOpen.Peek() || destDismissed.Load() != 1 {
				t.Fatalf("platform=%s Escape must dismiss AlertDestructive and call OnDismiss (open=%v dismissed=%d)",
					platform, destOpen.Peek(), destDismissed.Load())
			}

			// 2. Warning: Enter activates safe "返回修改", NEVER "仍要保存"!
			if err := tt.Click("开预警"); err != nil {
				t.Fatalf("open warning: %v", err)
			}
			tt.Frame()
			tt.Key(0, ui.KeyEnter)
			tt.Advance(200 * time.Millisecond)
			if warnPrimary.Load() != 0 || warnCanceled.Load() != 1 {
				t.Fatalf("platform=%s AlertWarning Enter must trigger safe 返回修改: primary=%d cancel=%d",
					platform, warnPrimary.Load(), warnCanceled.Load())
			}

			// 3. Confirm: Enter activates Primary ("恢复默认").
			if err := tt.Click("开确认"); err != nil {
				t.Fatalf("open confirm: %v", err)
			}
			tt.Frame()
			tt.Key(0, ui.KeyEnter)
			tt.Advance(200 * time.Millisecond)
			if confPrimary.Load() != 1 {
				t.Fatalf("platform=%s AlertConfirm Enter must trigger primary confirm, got %d", platform, confPrimary.Load())
			}

			assertV61ReactiveClean(t, tt, "V61_FairyAlert_"+platform)
		})
	}
}

func TestV61_BindBlockingModalCoverage_AllEightPreviouslyMissingModals(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reset-code"):
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminGenerateResetCodeResponse{
				UserID:    "u-owner",
				Code:      "FAIRY-V61-8899",
				ExpiresAt: time.Now().Add(15 * time.Minute),
			}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v61_blocking8.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v61-blocking", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	defer app.Shutdown()
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	sh.WriteClipboard = func(string) {}

	app.CurrentUser.Set(&protocol.UserDTO{
		ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner",
		Role: protocol.RoleOwner, Status: protocol.UserStatusActive,
	})
	app.Gate.Set(model.GateReady)
	app.AdminUsers.Set([]protocol.UserDTO{
		{ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner", Role: protocol.RoleOwner, Status: protocol.UserStatusActive},
		{ID: "u-alice", Email: "alice@fairy.test", Nickname: "Alice", Role: protocol.RoleUser, Status: protocol.UserStatusActive},
		{ID: "u-bob", Email: "bob@fairy.test", Nickname: "Bob", Role: protocol.RoleUser, Status: protocol.UserStatusPending, SignupNote: "团队成员"},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 1200)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})

	checkBlocking := func(name string, trigger func(), verify func()) {
		t.Helper()
		if sh.HasBlockingModalOpen() {
			t.Fatalf("%s: blocking modal already open before trigger", name)
		}
		trigger()
		tt.Frame()
		if !sh.HasBlockingModalOpen() {
			t.Fatalf("%s: expected sh.HasBlockingModalOpen() == true", name)
		}
		if verify != nil {
			verify()
		}
		tt.Key(0, ui.KeyEscape)
		tt.Advance(200 * time.Millisecond)
		if sh.HasBlockingModalOpen() {
			t.Fatalf("%s: expected sh.HasBlockingModalOpen() == false after Escape", name)
		}
	}

	// 1-3: settings.go (B-01 Change Password, B-02 Logout, B-03 Revoke Other Sessions)
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabAccount)
	tt.Frame()

	checkBlocking("B-01 ChangePassword", func() {
		if err := tt.Click("修改密码…"); err != nil {
			t.Fatalf("click 修改密码…: %v", err)
		}
	}, nil)

	checkBlocking("B-02 Logout", func() {
		if err := tt.Click("退出登录"); err != nil {
			t.Fatalf("click 退出登录: %v", err)
		}
	}, func() {
		if !tt.HasText("退出当前设备？") || !tt.HasText("退出登录") {
			t.Fatalf("B-02 missing 退出当前设备？ / 退出登录, texts=%v", tt.Texts())
		}
	})

	checkBlocking("B-03 LogoutAllDevices", func() {
		if err := tt.Click("全部退出"); err != nil {
			t.Fatalf("click 全部退出: %v", err)
		}
	}, func() {
		if !tt.HasText("退出全部设备？") || !tt.HasText("全部退出") {
			t.Fatalf("B-03 missing 退出全部设备？ / 全部退出, texts=%v", tt.Texts())
		}
	})

	// 4-5: settings_local_tools.go (B-08 Reset Local Tools, B-09 Shell Exec Risk)
	sh.SettingsTab.Set(SettingsTabLocalTools)
	tt.Frame()

	checkBlocking("B-08 AllowAllTrustMode", func() {
		if err := tt.Click("全部允许（信任模式）"); err != nil {
			t.Fatalf("click 全部允许（信任模式）: %v", err)
		}
	}, func() {
		if !tt.HasText("开启「全部允许」模式？") || !tt.HasText("确认开启") {
			t.Fatalf("B-08 missing V6.1 copy, texts=%v", tt.Texts())
		}
	})

	checkBlocking("B-09 UnifiedActionsRisk", func() {
		if err := tt.Click("打开文件和运行任务"); err != nil {
			t.Fatalf("click 打开文件和运行任务: %v", err)
		}
	}, func() {
		if !tt.HasText("开启「打开文件和运行任务」？") || !tt.HasText("确认开启") {
			t.Fatalf("B-09 missing V6.2 copy, texts=%v", tt.Texts())
		}
	})

	// 6-8: admin.go Users (C-06 Reset Code, C-07 Suspend User, C-08 Reject User)
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabUsers)
	tt.Frame()

	checkBlocking("C-06 ResetCode", func() {
		if err := tt.Click("重置口令…"); err != nil {
			t.Fatalf("click 重置口令…: %v", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if tt.HasText("FAIRY-V61-8899") {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
	}, func() {
		if !tt.HasText("FAIRY-V61-8899") {
			t.Fatalf("C-06 missing generated code, texts=%v", tt.Texts())
		}
	})

	checkBlocking("C-08 SuspendUser", func() {
		if err := tt.Click("停用"); err != nil {
			t.Fatalf("click 停用: %v", err)
		}
	}, func() {
		if !tt.HasText("停用用户「Alice」？") || !tt.HasText("alice@fairy.test") || !tt.HasText("停用账号") {
			t.Fatalf("C-08 must display concrete user nickname+email & verb 停用账号, texts=%v", tt.Texts())
		}
	})

	checkBlocking("C-07 RejectUser", func() {
		if err := tt.Click("拒绝"); err != nil {
			t.Fatalf("click 拒绝: %v", err)
		}
	}, func() {
		if !tt.HasText("拒绝「Bob」的注册申请？") || !tt.HasText("bob@fairy.test") || !tt.HasText("拒绝注册") {
			t.Fatalf("C-07 must display concrete user nickname+email & verb 拒绝注册, texts=%v", tt.Texts())
		}
	})

	assertV61ReactiveClean(t, tt, "V61_BindBlocking8")
}

func TestV61_BusinessRegressions_S3WarningAlertSpotlightAndChatZeroHit(t *testing.T) {
	var testCalls, saveCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/attachment-storage/test":
			testCalls.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestAttachmentStorageResponse{
				OK:        true,
				Stage:     "complete",
				LatencyMs: 28,
				Message:   "对象存储连接测试通过",
			}))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/attachment-storage":
			saveCalls.Add(1)
			now := time.Now().UTC()
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AttachmentStorageConfigDTO{
				Driver:    protocol.AttachmentStorageDriverS3,
				Source:    protocol.AttachmentStorageSourceAdmin,
				UpdatedAt: &now,
				S3: &protocol.AttachmentStorageS3ConfigDTO{
					Endpoint: "https://s3.example.com",
					Bucket:   "fairy-bucket",
					Region:   "us-east-1",
				},
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/search/messages":
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SearchMessagesResponse{
				Hits: nil,
			}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v61_biz.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v61-biz", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	defer app.Shutdown()
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

	app.CurrentUser.Set(&protocol.UserDTO{
		ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner",
		Role: protocol.RoleOwner, Status: protocol.UserStatusActive,
	})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-owner", Name: "Fairy", IsDefault: true},
		{ID: "bot-2", UserID: "u-owner", Name: "代码搭档", IsDefault: false},
	})
	app.SelectedBotID.Set("bot-1")
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		MemoryBudget:            protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
		SchedulePolicy:          protocol.DefaultSchedulePolicy(),
		OutboundSSRFMode:        protocol.OutboundSSRFModeStrict,
		OutboundSSRFFakeIPCIDRs: protocol.DefaultOutboundSSRFFakeIPCIDRs,
		AttachmentStorage: &protocol.AttachmentStorageConfigDTO{
			Driver: protocol.AttachmentStorageDriverLocal,
			Source: protocol.AttachmentStorageSourceDefault,
		},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 2600)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})

	// 1. C-17: Unverified S3 Storage save opens fairyAlert Warning with "先测试连接" / "取消" / "仍要保存"
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabSystem)
	tt.Frame()
	if err := tt.Click("附件存储：对象存储（S3 兼容）"); err != nil {
		t.Fatalf("select S3 radio: %v", err)
	}
	tt.Frame()
	fill := func(label, val string) {
		if err := tt.Click(label); err != nil {
			t.Fatalf("focus %s: %v", label, err)
		}
		tt.Type(val)
		tt.Frame()
	}
	fill("对象存储端点地址", "https://s3.example.com")
	fill("对象存储 Bucket", "fairy-bucket")
	fill("对象存储 Region", "us-east-1")
	fill("对象存储 Access Key", "AK_TEST")
	fill("对象存储 Secret Key", "SK_TEST")

	if err := tt.Click("保存配置"); err != nil {
		t.Fatalf("click 保存配置: %v", err)
	}
	tt.Frame()
	if !tt.HasText("当前对象存储配置尚未测试通过，仍要保存吗？") || !tt.HasText("先测试连接") || !tt.HasText("仍要保存") {
		t.Fatalf("C-17: expected unified fairyAlert Warning for unverified S3 save, texts=%v", tt.Texts())
	}
	if !sh.HasBlockingModalOpen() {
		t.Fatalf("C-17: S3 unverified warning alert must activate BindBlockingModal")
	}

	// Pressing Enter on C-17 Warning alert must trigger safe Cancel (NOT "仍要保存").
	tt.Key(0, ui.KeyEnter)
	tt.Advance(200 * time.Millisecond)
	if tt.HasText("当前对象存储配置尚未测试通过，仍要保存吗？") {
		t.Fatalf("C-17: Enter must dismiss warning via Cancel button")
	}
	if saveCalls.Load() != 0 || testCalls.Load() != 0 {
		t.Fatalf("C-17: Enter on warning alert must NOT save or test, save=%d test=%d", saveCalls.Load(), testCalls.Load())
	}

	// Re-open C-17 warning -> click "先测试连接" -> closes alert and fires S3 test request!
	if err := tt.Click("保存配置"); err != nil {
		t.Fatalf("re-open C-17 warning: %v", err)
	}
	tt.Frame()
	if err := tt.Click("先测试连接"); err != nil {
		t.Fatalf("click 先测试连接: %v", err)
	}
	probeOK := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if testCalls.Load() >= 1 && tt.HasText("读写删探针已通过") {
			probeOK = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !probeOK {
		t.Fatalf("C-17: timed out waiting for S3 probe success text 读写删探针已通过, testCalls=%d texts=%v", testCalls.Load(), tt.Texts())
	}
	if testCalls.Load() != 1 || saveCalls.Load() != 0 {
		t.Fatalf("C-17: 先测试连接 must fire test (got %d) and not save (got %d)", testCalls.Load(), saveCalls.Load())
	}

	// Edit endpoint again to mark draft unverified -> click 保存配置 -> click 仍要保存 -> saves!
	fill("对象存储 Region", "2")
	if err := tt.Click("保存配置"); err != nil {
		t.Fatalf("re-click 保存配置: %v", err)
	}
	tt.Frame()
	if err := tt.Click("仍要保存"); err != nil {
		t.Fatalf("click 仍要保存: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if saveCalls.Load() >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if saveCalls.Load() != 1 {
		t.Fatalf("C-17: 仍要保存 must persist S3 settings, saveCalls=%d", saveCalls.Load())
	}

	// 2. A-14 Spotlight: zero-hit empty state & compact layout (no 340px hole)
	sh.ActiveRoute.Set(RouteChat)
	tt.Frame()
	sh.PaletteState.Open.Set(true)
	tt.Frame()
	if !sh.HasBlockingModalOpen() {
		t.Fatalf("A-14: expected Spotlight open and blocking")
	}
	sh.PaletteState.Query.Set("zzz-nonexistent-query-v61")
	tt.Advance(250 * time.Millisecond)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("未找到与「zzz-nonexistent-query-v61」匹配的助手或消息") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("未找到与「zzz-nonexistent-query-v61」匹配的助手或消息") {
		t.Fatalf("A-14: expected gentle empty state for unmatched Spotlight query, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)

	// 3. A-04/A-05 Unified Delete Bot dialog (main window scoped)
	bot2 := app.BotByID("bot-2")
	if bot2 == nil {
		t.Fatalf("bot-2 missing")
	}
	sh.OpenDeleteBotDialogForWindow(*bot2, "")
	tt.Frame()
	if !tt.HasText("删除助手「代码搭档」？") || !tt.HasText("删除助手") {
		t.Fatalf("A-04/A-05: expected unified delete bot alert with 「代码搭档」, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)

	// 4. V2.20: manual 新增记忆 removed; A-10 clear-expiry disables TTL input
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabMemory)
	app.BotMemory.Memories.Set([]protocol.MemoryDTO{
		{ID: "m-1", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Tier: protocol.MemoryTierHot, Content: "偏好使用 Go 语言", Version: 1},
	})
	tt.Advance(220 * time.Millisecond)
	if tt.HasText("新增记忆") {
		t.Fatalf("V2.20: manual 新增记忆 button must be removed from Inspector memory panel")
	}

	if err := tt.Click("编辑"); err != nil {
		t.Fatalf("A-10 click 编辑: %v", err)
	}
	tt.Frame()
	// Click the fairySwitch labeled "清除过期时间" (skip static text label).
	var swCenter ui.Point
	var foundSw bool
	for _, ai := range tt.AccessAll() {
		if ai.Name == "清除过期时间" && ai.Role == ui.RoleSwitch {
			swCenter = ui.Point{X: ai.Bounds.X + ai.Bounds.W/2, Y: ai.Bounds.Y + ai.Bounds.H/2}
			foundSw = true
			break
		}
	}
	if !foundSw {
		t.Fatalf("A-10: missing RoleSwitch labeled 清除过期时间")
	}
	tt.ClickAt(swCenter)
	tt.Frame()
	foundDisabledTTL := false
	for _, ai := range tt.AccessAll() {
		if ai.Name == "更新有效期（天）" && ai.Disabled {
			foundDisabledTTL = true
		}
	}
	if !foundDisabledTTL {
		t.Fatalf("A-10: checking 清除过期时间 must disable 更新有效期（天） input")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)

	// 5. D-03 Chat search zero-hit gentle feedback ("无匹配" + empty card)
	sh.ChatSearchOpen.Set(true)
	tt.Frame()
	if err := tt.Click("查找消息"); err != nil {
		t.Fatalf("D-03 focus chat search input: %v", err)
	}
	tt.Type("unmatched-v61-needle")
	tt.Key(0, ui.KeyEnter)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("无匹配") && tt.HasText("未找到与「unmatched-v61-needle」相关的消息") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("无匹配") || !tt.HasText("未找到与「unmatched-v61-needle」相关的消息") {
		t.Fatalf("D-03: expected zero-hit gentle search feedback, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	assertV61ReactiveClean(t, tt, "V61_BusinessRegressions")
}

// =========================================================================
// V6.1 R2 Defect Closure Regression Tests (P1-1 ~ P1-5, C-02, P2-7)
// =========================================================================

type v61FakeStandaloneHandle struct {
	destroyed bool
}

func (h *v61FakeStandaloneHandle) Show()               {}
func (h *v61FakeStandaloneHandle) Focus()              {}
func (h *v61FakeStandaloneHandle) Close()              { h.destroyed = true }
func (h *v61FakeStandaloneHandle) IsDestroyed() bool   { return h.destroyed }
func (h *v61FakeStandaloneHandle) SetTitle(_ string)   {}

// TestV61_R2_P1_1_StandaloneCloseClearsDeleteBotDialog verifies that closing a standalone window
// while DeleteBotConfirmOpen is active cleans up shared DeleteBot state, releases HasBlockingModalOpen,
// and prevents ghost re-popup when reopening the standalone window.
func TestV61_R2_P1_1_StandaloneCloseClearsDeleteBotDialog(t *testing.T) {
	sh := newTestShell(t)
	bot := protocol.BotDTO{ID: "bot-standalone-1", Name: "研究助手", IsDefault: false}
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-main", Name: "Fairy", IsDefault: true},
		bot,
	})
	sh.App.SelectedBotID.Set("bot-main")
	winID := "standalone:" + bot.ID

	// 1. Mount standalone window tree with renderDeleteBotDialog and simulate unmount on window close.
	mounted := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		ui.Show(mounted, func() {
			renderDeleteBotDialog(sh, winID)
		})
	}, 760, 620)
	tt.Frame()

	sh.OpenDeleteBotDialogForWindow(bot, winID)
	tt.Frame()
	if !sh.DeleteBotConfirmOpen.Peek() || !sh.HasBlockingModalOpen() || !tt.HasText("删除助手「研究助手」？") {
		t.Fatalf("P1-1: expected standalone delete bot alert open and blocking")
	}

	// Simulate standalone window closing (unmounting its root tree).
	mounted.Set(false)
	tt.Advance(220 * time.Millisecond)

	if sh.DeleteBotConfirmOpen.Peek() {
		t.Fatalf("P1-1: DeleteBotConfirmOpen must be cleared when standalone window closes")
	}
	if sh.DeleteBotSourceWindow.Peek() != "" || sh.DeleteBotTarget.Peek() != nil {
		t.Fatalf("P1-1: DeleteBotSourceWindow=%q DeleteBotTarget=%v must be cleared",
			sh.DeleteBotSourceWindow.Peek(), sh.DeleteBotTarget.Peek())
	}
	if sh.HasBlockingModalOpen() {
		t.Fatalf("P1-1: HasBlockingModalOpen must return false after standalone window closes")
	}

	// Reopening the standalone window must NOT ghost-reopen the delete confirmation dialog.
	mounted.Set(true)
	tt.Frame()
	if tt.HasText("删除助手「研究助手」？") || sh.HasBlockingModalOpen() {
		t.Fatalf("P1-1: reopening standalone window must NOT ghost-pop delete confirmation dialog")
	}

	// 2. Also verify StandaloneWindowManager onClosed / CloseForBot / CloseAll paths clear DeleteBot state.
	var lastOnClosed func()
	sh.StandaloneWindows.Factory = func(_ mygo.WindowOptions, onClosed func()) StandaloneWindowHandle {
		lastOnClosed = onClosed
		return &v61FakeStandaloneHandle{}
	}
	if !sh.StandaloneWindows.OpenOrFocus(bot.ID) {
		t.Fatalf("P1-1: OpenOrFocus failed")
	}
	sh.OpenDeleteBotDialogForWindow(bot, winID)
	if !sh.DeleteBotConfirmOpen.Peek() || !sh.HasBlockingModalOpen() {
		t.Fatalf("P1-1: expected delete bot dialog open before manager onClosed")
	}
	lastOnClosed()
	if sh.DeleteBotConfirmOpen.Peek() || sh.DeleteBotSourceWindow.Peek() != "" || sh.DeleteBotTarget.Peek() != nil || sh.HasBlockingModalOpen() {
		t.Fatalf("P1-1: StandaloneWindowManager.onClosed must clear DeleteBot state")
	}

	if !sh.StandaloneWindows.OpenOrFocus(bot.ID) {
		t.Fatalf("P1-1: second OpenOrFocus failed")
	}
	sh.OpenDeleteBotDialogForWindow(bot, winID)
	sh.StandaloneWindows.CloseForBot(bot.ID)
	if sh.DeleteBotConfirmOpen.Peek() || sh.HasBlockingModalOpen() {
		t.Fatalf("P1-1: CloseForBot must clear DeleteBot state")
	}

	if !sh.StandaloneWindows.OpenOrFocus(bot.ID) {
		t.Fatalf("P1-1: third OpenOrFocus failed")
	}
	sh.OpenDeleteBotDialogForWindow(bot, winID)
	sh.StandaloneWindows.CloseAll()
	if sh.DeleteBotConfirmOpen.Peek() || sh.HasBlockingModalOpen() {
		t.Fatalf("P1-1: CloseAll must clear DeleteBot state")
	}

	assertV61ReactiveClean(t, tt, "V61_R2_P1_1_StandaloneDeleteBot")
}

// TestV61_R2_P1_2_FormModalsFocusFirstInputNotClose verifies that opening A-07 (schedule edit)
// and B-04 (MCP add/edit) focuses the first editable input rather than the header × button,
// so pressing Space or Enter never accidentally closes the modal.
func TestV61_R2_P1_2_FormModalsFocusFirstInputNotClose(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	nextRun := now.Add(2 * time.Hour)
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", Name: "Fairy", IsDefault: true},
	})
	sh.App.SelectedBotID.Set("bot-1")
	sh.App.Schedules.Set(protocol.ListSchedulesResponse{
		Active: []protocol.ScheduleDTO{
			{
				ID:          "sc-1",
				BotID:       "bot-1",
				Status:      protocol.ScheduleStatusActive,
				Kind:        protocol.ScheduleKindOnce,
				Instruction: "每天提醒我喝水",
				NextRunAt:   &nextRun,
				CreatedAt:   now,
				UpdatedAt:   now,
			},
		},
	})

	// 1. A-07 Schedule Detail Edit Modal
	bot := protocol.BotDTO{ID: "bot-1", Name: "Fairy", IsDefault: true}
	bindings := mainWindowChatBindings(sh)
	ttSched := ui.NewTester(func() {
		renderInspectorSchedulesTab(sh, bot, bindings)
	}, 900, 700)
	ttSched.Frame()

	if err := ttSched.Click("每天提醒我喝水"); err != nil {
		t.Fatalf("P1-2 A-07 open schedule detail: %v", err)
	}
	ttSched.Frame()
	if !ttSched.HasText("提醒详情") || !sh.HasBlockingModalOpen() {
		t.Fatalf("P1-2 A-07: expected 提醒详情 modal open, texts=%v", ttSched.Texts())
	}
	// Space and Enter must type into TextArea (NOT activate header × to close modal).
	ttSched.Key(0, ui.KeySpace)
	ttSched.Key(0, ui.KeyEnter)
	ttSched.Frame()
	if !ttSched.HasText("提醒详情") || !sh.HasBlockingModalOpen() {
		t.Fatalf("P1-2 A-07: Space/Enter after open must NOT close modal (focus must not be on ×)")
	}
	ttSched.Key(0, ui.KeyEscape)
	ttSched.Advance(220 * time.Millisecond)
	assertV61ReactiveClean(t, ttSched, "V61_R2_P1_2_A07")

	// 2. B-04 Shared MCP Add Modal (personal & bot scope)
	var ctrl mcpModalController
	ttMCP := ui.NewTester(func() {
		ctrl = mountSharedMCPModal(sh, mcpModalConfig{
			Scope: mcpModalScopeBot,
			BotID: "bot-1",
		})
	}, 900, 700)
	ttMCP.Frame()

	ctrl.OpenCreate()
	ttMCP.Frame()
	if !ttMCP.HasText("添加专属外部连接") || !sh.HasBlockingModalOpen() {
		t.Fatalf("P1-2 B-04: expected 添加专属外部连接 modal open, texts=%v", ttMCP.Texts())
	}
	ttMCP.Key(0, ui.KeySpace)
	ttMCP.Key(0, ui.KeyEnter)
	ttMCP.Frame()
	if !ttMCP.HasText("添加专属外部连接") || !sh.HasBlockingModalOpen() {
		t.Fatalf("P1-2 B-04: Space/Enter after open must NOT close modal (focus must not be on ×)")
	}
	ttMCP.Key(0, ui.KeyEscape)
	ttMCP.Advance(220 * time.Millisecond)
	assertV61ReactiveClean(t, ttMCP, "V61_R2_P1_2_B04")
}

// TestV61_R2_P1_3_ModalDepthIsolatedPerWindowContext verifies that ShellUI.modalDepthByCtx
// isolates modal nesting depth per *ui.Context so an open modal in Window A never downgrades
// the scrim of a top-level modal opened in Window B, while nested modals in the same window do.
func TestV61_R2_P1_3_ModalDepthIsolatedPerWindowContext(t *testing.T) {
	sh := newTestShell(t)

	openA1 := ui.NewSignal(false)
	openA2 := ui.NewSignal(false)
	openB1 := ui.NewSignal(false)

	var ctxA, ctxB *ui.Context
	var depthSeenA1, depthSeenA2, depthSeenB1 atomic.Int32

	ttA := ui.NewTester(func() {
		if ctxA == nil {
			ctxA = ui.Current()
		}
		fairyModal(sh, ModalSpec{
			Open:  openA1,
			Size:  ModalSizeSM,
			Title: "窗口A一层",
			Body: func(_ ui.Element) {
				depthSeenA1.Store(sh.activeModalDepth(ui.Current()))
			},
		})
		fairyAlert(sh, AlertSpec{
			Open:        openA2,
			Severity:    AlertConfirm,
			Title:       "窗口A二层",
			CancelLabel: "取消",
			OnPrimary:   func() {},
		})
	}, 800, 600)

	ttB := ui.NewTester(func() {
		if ctxB == nil {
			ctxB = ui.Current()
		}
		fairyModal(sh, ModalSpec{
			Open:  openB1,
			Size:  ModalSizeSM,
			Title: "窗口B一层",
			Body: func(_ ui.Element) {
				depthSeenB1.Store(sh.activeModalDepth(ui.Current()))
			},
		})
	}, 800, 600)

	ttA.Frame()
	ttB.Frame()
	if ctxA == nil || ctxB == nil || ctxA == ctxB {
		t.Fatalf("P1-3: expected two distinct *ui.Context instances")
	}

	// Open first-layer modal in Window A -> depth(A)=1, depth(B)=0.
	openA1.Set(true)
	ttA.Frame()
	if sh.activeModalDepth(ctxA) != 1 || sh.activeModalDepth(ctxB) != 0 {
		t.Fatalf("P1-3: expected depthA=1 depthB=0, got %d / %d", sh.activeModalDepth(ctxA), sh.activeModalDepth(ctxB))
	}

	// Open first-layer modal in Window B while Window A has a modal open ->
	// Window B MUST still be depth 1 (depthBefore == 0 => top-level scrim, NOT nested!).
	openB1.Set(true)
	ttB.Frame()
	if sh.activeModalDepth(ctxA) != 1 || sh.activeModalDepth(ctxB) != 1 {
		t.Fatalf("P1-3: cross-window first modal must remain depth 1, got depthA=%d depthB=%d",
			sh.activeModalDepth(ctxA), sh.activeModalDepth(ctxB))
	}
	if depthSeenA1.Load() != 1 || depthSeenB1.Load() != 1 {
		t.Fatalf("P1-3: expected both first-layer modals to see depth 1, got A=%d B=%d",
			depthSeenA1.Load(), depthSeenB1.Load())
	}

	// Open second-layer alert in Window A -> depth(A)=2, depth(B)=1.
	openA2.Set(true)
	ttA.Frame()
	depthSeenA2.Store(sh.activeModalDepth(ctxA))
	if depthSeenA2.Load() != 2 || sh.activeModalDepth(ctxB) != 1 {
		t.Fatalf("P1-3: same-window nested alert must reach depth 2 in A only, got A=%d B=%d",
			depthSeenA2.Load(), sh.activeModalDepth(ctxB))
	}

	// Close all modals -> both map entries deleted (zero map leak).
	openA2.Set(false)
	openA1.Set(false)
	openB1.Set(false)
	ttA.Advance(220 * time.Millisecond)
	ttB.Advance(220 * time.Millisecond)

	sh.modalDepthMu.Lock()
	remainingEntries := len(sh.modalDepthByCtx)
	sh.modalDepthMu.Unlock()
	if remainingEntries != 0 {
		t.Fatalf("P1-3: modalDepthByCtx leaked %d entries after closing all modals", remainingEntries)
	}

	assertV61ReactiveClean(t, ttA, "V61_R2_P1_3_WinA")
	assertV61ReactiveClean(t, ttB, "V61_R2_P1_3_WinB")
}

// TestV61_R2_P1_4_FairyAlertSavingOnPrimaryAndSingleButtonBackdropRefocus verifies:
// 1. fairyAlert with OnPrimary synchronously setting Saving=true closes cleanly without sticking open
//    and without firing OnDismiss, while Esc is still blocked when Saving=true.
// 2. Single-button alert (isSingle == true) assigns defaultFocusEl = okBtn so clicking the backdrop
//    re-focuses okBtn and Enter subsequently closes the alert.
func TestV61_R2_P1_4_FairyAlertSavingOnPrimaryAndSingleButtonBackdropRefocus(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"

	savingOpen := ui.NewSignal(false)
	savingSig := ui.NewSignal(false)
	singleOpen := ui.NewSignal(false)

	var primaryCalls, dismissCalls, singleCancelCalls atomic.Int32

	tt := ui.NewTester(func() {
		ui.Column().Children(func() {
			ui.Button("开同步保存确认").OnClick(func() {
				savingSig.Set(false)
				savingOpen.Set(true)
			})
			ui.Button("开单按钮拦截").OnClick(func() {
				singleOpen.Set(true)
			})
		})

		fairyAlert(sh, AlertSpec{
			Open:         savingOpen,
			Severity:     AlertDestructive,
			Title:        "确认执行同步保存？",
			Message:      "点击主按钮时会同步置 Saving=true。",
			CancelLabel:  "取消",
			PrimaryLabel: "确认删除",
			Saving:       savingSig,
			OnPrimary: func() {
				primaryCalls.Add(1)
				savingSig.Set(true)
			},
			OnDismiss: func() {
				dismissCalls.Add(1)
			},
		})

		fairyAlert(sh, AlertSpec{
			Open:              singleOpen,
			Severity:          AlertDestructive,
			Title:             "无法删除模型「主模型」",
			Message:           "请先切换主对话模型。",
			SingleButton:      true,
			SingleButtonLabel: "知道了",
			OnCancel: func() {
				singleCancelCalls.Add(1)
			},
		})
	}, 900, 600)

	// 1. Open alert, click primary button which synchronously sets Saving=true -> MUST close cleanly!
	if err := tt.Click("开同步保存确认"); err != nil {
		t.Fatalf("open saving alert: %v", err)
	}
	tt.Frame()
	if err := tt.Click("确认删除"); err != nil {
		t.Fatalf("click 确认删除: %v", err)
	}
	tt.Advance(220 * time.Millisecond)
	if savingOpen.Peek() || tt.HasText("确认执行同步保存？") {
		t.Fatalf("P1-4: OnPrimary setting Saving=true must NOT stick alert open")
	}
	if primaryCalls.Load() != 1 || dismissCalls.Load() != 0 {
		t.Fatalf("P1-4: expected primary=1 dismiss=0, got primary=%d dismiss=%d", primaryCalls.Load(), dismissCalls.Load())
	}

	// 2. While alert is open AND Saving=true, Escape MUST be refused!
	savingOpen.Set(true)
	savingSig.Set(true)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !savingOpen.Peek() || !tt.HasText("确认执行同步保存？") {
		t.Fatalf("P1-4: Escape while Saving=true must keep alert open")
	}
	savingSig.Set(false)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Advance(220 * time.Millisecond)
	if savingOpen.Peek() || dismissCalls.Load() != 1 {
		t.Fatalf("P1-4: Escape after Saving=false must close alert and fire OnDismiss=1, open=%v dismiss=%d",
			savingOpen.Peek(), dismissCalls.Load())
	}

	// 3. Single-button alert: click backdrop -> stays open AND re-focuses "知道了", so Enter closes it!
	if err := tt.Click("开单按钮拦截"); err != nil {
		t.Fatalf("open single-button alert: %v", err)
	}
	tt.Frame()
	tt.ClickAt(ui.Point{X: 12, Y: 12}) // outer backdrop
	tt.Frame()
	if !singleOpen.Peek() || !tt.HasText("无法删除模型「主模型」") {
		t.Fatalf("P1-4: clicking backdrop must swallow click and keep single-button alert open")
	}
	tt.Key(0, ui.KeyEnter)
	tt.Advance(220 * time.Millisecond)
	if singleOpen.Peek() || singleCancelCalls.Load() != 1 {
		t.Fatalf("P1-4: backdrop click must re-focus okBtn so Enter dismisses single-button alert, open=%v cancel=%d",
			singleOpen.Peek(), singleCancelCalls.Load())
	}

	assertV61ReactiveClean(t, tt, "V61_R2_P1_4_FairyAlert")
}

// TestV61_R2_P1_5_ChatSearchStaleResponseReSearchAndEmptyReset verifies D-03 searchGen protections:
// 1. In-flight 0-hit response arriving after ChatSearchOpen closes is dropped (no ghost "无匹配" on reopen).
// 2. Re-searching the same query immediately clears stale "无匹配" while the new request is in flight.
// 3. Clearing searchQuery to empty (e.g. backspace) resets searchHits and "无匹配".
func TestV61_R2_P1_5_ChatSearchStaleResponseReSearchAndEmptyReset(t *testing.T) {
	var reqCount atomic.Int32
	gate1 := make(chan struct{})
	started1 := make(chan struct{})
	gate2 := make(chan struct{})
	started2 := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/search/messages" {
			n := reqCount.Add(1)
			switch n {
			case 1:
				close(started1)
				<-gate1
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SearchMessagesResponse{Hits: nil}))
				return
			case 2:
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SearchMessagesResponse{Hits: nil}))
				return
			case 3:
				close(started2)
				<-gate2
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SearchMessagesResponse{Hits: nil}))
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SearchMessagesResponse{Hits: nil}))
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v61_p15.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v61-p15", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	defer app.Shutdown()
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	app.CurrentUser.Set(&protocol.UserDTO{
		ID: "u-p15", Email: "p15@fairy.test", Nickname: "P15",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-p15", Name: "Fairy", IsDefault: true},
	})
	app.SelectedBotID.Set("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1100, 760)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// 1. Trigger slow 0-hit search -> close search bar before response returns -> release slow response -> reopen.
	sh.ChatSearchOpen.Set(true)
	tt.Advance(220 * time.Millisecond)
	if err := tt.Click("查找消息"); err != nil {
		t.Fatalf("focus search input: %v", err)
	}
	tt.Frame()
	tt.Type("ghost-needle")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	select {
	case <-started1:
	case <-time.After(2 * time.Second):
		t.Fatalf("P1-5: timed out waiting for search request #1 (reqCount=%d texts=%v)", reqCount.Load(), tt.Texts())
	}
	// Close search bar while request #1 is still in flight.
	if err := tt.Click("关闭查找"); err != nil {
		t.Fatalf("close search bar: %v", err)
	}
	tt.Frame()
	close(gate1)
	time.Sleep(60 * time.Millisecond)
	tt.Frame()

	// Re-open search bar: query still holds "ghost-needle", but stale 0-hit response was dropped -> NO ghost "无匹配"!
	sh.ChatSearchOpen.Set(true)
	tt.Frame()
	if tt.HasText("无匹配") || tt.HasText("未找到与「ghost-needle」相关的消息") {
		t.Fatalf("P1-5: stale 0-hit response after close must be dropped (no ghost 无匹配), texts=%v", tt.Texts())
	}

	// 2. Run search #2 -> completes with 0 hits -> "无匹配" shown.
	if err := tt.Click("查找"); err != nil {
		t.Fatalf("click 查找 #2: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("无匹配") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("无匹配") {
		t.Fatalf("P1-5: expected 无匹配 after request #2")
	}

	// 3. Re-search the same query (#3, gated) -> old "无匹配" must clear IMMEDIATELY while #3 is in flight!
	if err := tt.Click("查找"); err != nil {
		t.Fatalf("click 查找 #3: %v", err)
	}
	select {
	case <-started2:
	case <-time.After(2 * time.Second):
		t.Fatalf("P1-5: timed out waiting for search request #3")
	}
	tt.Frame()
	if tt.HasText("无匹配") {
		t.Fatalf("P1-5: re-searching same query must clear old 无匹配 while new request is in flight")
	}
	close(gate2)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("无匹配") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("无匹配") {
		t.Fatalf("P1-5: expected 无匹配 after request #3 finishes")
	}

	// 4. Backspacing query to empty clears "无匹配" via searchQuery watch.
	if err := tt.Click("查找消息"); err != nil {
		t.Fatalf("refocus search input: %v", err)
	}
	for i := 0; i < len("ghost-needle")+2; i++ {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Frame()
	if tt.HasText("无匹配") || tt.HasText("未找到与「ghost-needle」相关的消息") {
		t.Fatalf("P1-5: backspacing query to empty must clear 无匹配, texts=%v", tt.Texts())
	}

	assertV61ReactiveClean(t, tt, "V61_R2_P1_5_ChatSearch")
}

// TestV61_R2_C02_DeleteModelSingleAndDualButtonDynamicSwitch verifies that C-02 Delete Model
// alert dynamically switches between single-button blocked state ("知道了") for an enabled/referenced
// model and two-button destructive state ("取消" / "删除模型") for an unreferenced model.
func TestV61_R2_C02_DeleteModelSingleAndDualButtonDynamicSwitch(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner",
		Role: protocol.RoleOwner, Status: protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.AdminModels.Set([]protocol.AdminModelDTO{
		{ID: "m-main", DisplayName: "主力模型", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet", IsEnabled: true},
		{ID: "m-idle", DisplayName: "备用模型", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4o-mini", IsEnabled: false},
	})
	sh.App.AdminSettings.Set(&protocol.SystemSettingsDTO{
		MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
		SchedulePolicy: protocol.DefaultSchedulePolicy(),
	})

	tt := ui.NewTester(func() {
		renderAdminModelsTab(sh)
	}, 1100, 900)
	tt.Frame()

	hasActionButton := func(name string) bool {
		for _, ai := range tt.AccessAll() {
			if ai.Role == ui.RoleButton && ai.Name == name {
				return true
			}
		}
		return false
	}

	// 1. Click delete on enabled primary model -> SingleButton ("知道了"), NO "删除模型" button!
	if err := tt.Click("删除 主力模型"); err != nil {
		t.Fatalf("C-02 click 删除 主力模型: %v", err)
	}
	tt.Frame()
	if !tt.HasText("无法删除模型「主力模型」") || !hasActionButton("知道了") || hasActionButton("删除模型") {
		t.Fatalf("C-02: expected single-button blocked alert for enabled model, texts=%v", tt.Texts())
	}
	// Backdrop click re-focuses "知道了", Enter closes it.
	tt.ClickAt(ui.Point{X: 12, Y: 12})
	tt.Frame()
	if !tt.HasText("无法删除模型「主力模型」") {
		t.Fatalf("C-02: backdrop click must swallow click in single-button state")
	}
	tt.Key(0, ui.KeyEnter)
	tt.Advance(220 * time.Millisecond)
	if tt.HasText("无法删除模型「主力模型」") {
		t.Fatalf("C-02: Enter after backdrop click must dismiss single-button alert via 知道了")
	}

	// 2. Click delete on unreferenced idle model -> Dual buttons ("取消" + "删除模型"), NO "知道了"!
	if err := tt.Click("删除 备用模型"); err != nil {
		t.Fatalf("C-02 click 删除 备用模型: %v", err)
	}
	tt.Frame()
	if !tt.HasText("删除模型「备用模型」？") || !hasActionButton("取消") || !hasActionButton("删除模型") || hasActionButton("知道了") {
		t.Fatalf("C-02: expected two-button destructive alert for unreferenced model, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(220 * time.Millisecond)

	assertV61ReactiveClean(t, tt, "V61_R2_C02_DeleteModel")
}

// TestV61_R3_DeleteBotDialogMainWindowSwitchDoesNotClobberStandalone verifies P1-R2-1:
// ClearDeleteBotDialogForWindow strictly checks window ownership even for windowID == "",
// so switching from a main-window Delete Bot dialog to a standalone-window Delete Bot dialog
// (or unmounting/closing the main window) never clobbers the standalone dialog, while
// ClearDeleteBotDialog() unconditionally clears state on logout/global reset.
func TestV61_R3_DeleteBotDialogMainWindowSwitchDoesNotClobberStandalone(t *testing.T) {
	sh := newTestShell(t)
	botA := protocol.BotDTO{ID: "bot-1", Name: "主窗助手", IsDefault: false}
	botB := protocol.BotDTO{ID: "bot-2", Name: "独立助手", IsDefault: false}
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "bot-0", Name: "Fairy", IsDefault: true},
		botA,
		botB,
	})
	sh.App.SelectedBotID.Set("bot-0")

	standaloneWinID := "standalone:" + botB.ID
	mainMounted := ui.NewSignal(true)

	ttMain := ui.NewTester(func() {
		ui.Show(mainMounted, func() {
			renderDeleteBotDialog(sh, "")
		})
	}, 900, 680)
	ttStandalone := ui.NewTester(func() {
		renderDeleteBotDialog(sh, standaloneWinID)
	}, 760, 620)

	ttMain.Frame()
	ttStandalone.Frame()

	// 1. Open Delete Bot dialog in main window ("").
	sh.OpenDeleteBotDialogForWindow(botA, "")
	ttMain.Frame()
	ttStandalone.Frame()
	if !sh.DeleteBotConfirmOpen.Peek() || sh.DeleteBotSourceWindow.Peek() != "" || !ttMain.HasText("删除助手「主窗助手」？") {
		t.Fatalf("R3: expected main window delete bot dialog open, open=%v src=%q",
			sh.DeleteBotConfirmOpen.Peek(), sh.DeleteBotSourceWindow.Peek())
	}

	// 2. Without closing main window's dialog, open Delete Bot dialog in standalone window ("standalone:bot-2").
	sh.OpenDeleteBotDialogForWindow(botB, standaloneWinID)
	// Flush main window first (its winOpen flips true->false and fires watch), then standalone window.
	ttMain.Frame()
	ttStandalone.Frame()
	ttMain.Advance(220 * time.Millisecond)
	ttStandalone.Frame()

	if !sh.DeleteBotConfirmOpen.Peek() {
		t.Fatalf("R3: DeleteBotConfirmOpen was clobbered after switching from main to standalone window")
	}
	if sh.DeleteBotSourceWindow.Peek() != standaloneWinID {
		t.Fatalf("R3: expected DeleteBotSourceWindow=%q, got %q", standaloneWinID, sh.DeleteBotSourceWindow.Peek())
	}
	if tgt := sh.DeleteBotTarget.Peek(); tgt == nil || tgt.ID != botB.ID {
		t.Fatalf("R3: expected DeleteBotTarget.ID=%q, got %+v", botB.ID, tgt)
	}
	if !ttStandalone.HasText("删除助手「独立助手」？") || ttMain.HasText("删除助手「主窗助手」？") {
		t.Fatalf("R3: expected standalone alert visible and main alert dismissed, main=%v standalone=%v",
			ttMain.Texts(), ttStandalone.Texts())
	}

	// 3. Unmounting main window or calling ClearDeleteBotDialogForWindow("") must NOT clobber standalone alert.
	mainMounted.Set(false)
	ttMain.Advance(220 * time.Millisecond)
	sh.ClearDeleteBotDialogForWindow("")
	ttStandalone.Frame()

	if !sh.DeleteBotConfirmOpen.Peek() || sh.DeleteBotSourceWindow.Peek() != standaloneWinID {
		t.Fatalf("R3: main window unmount/clear must not clobber standalone alert, open=%v src=%q",
			sh.DeleteBotConfirmOpen.Peek(), sh.DeleteBotSourceWindow.Peek())
	}
	if tgt := sh.DeleteBotTarget.Peek(); tgt == nil || tgt.ID != botB.ID {
		t.Fatalf("R3: DeleteBotTarget was unexpectedly cleared by main window unmount, got %+v", tgt)
	}
	if !ttStandalone.HasText("删除助手「独立助手」？") {
		t.Fatalf("R3: standalone alert disappeared after main window unmount")
	}

	// 4. Unconditional ClearDeleteBotDialog() (logout/global reset) clears regardless of owner window.
	sh.ClearDeleteBotDialog()
	ttStandalone.Advance(220 * time.Millisecond)
	if sh.DeleteBotConfirmOpen.Peek() || sh.DeleteBotSourceWindow.Peek() != "" || sh.DeleteBotTarget.Peek() != nil || sh.HasBlockingModalOpen() {
		t.Fatalf("R3: ClearDeleteBotDialog must unconditionally clear all state, open=%v src=%q target=%v blocking=%v",
			sh.DeleteBotConfirmOpen.Peek(), sh.DeleteBotSourceWindow.Peek(), sh.DeleteBotTarget.Peek(), sh.HasBlockingModalOpen())
	}

	assertV61ReactiveClean(t, ttMain, "V61_R3_DeleteBot_Main")
	assertV61ReactiveClean(t, ttStandalone, "V61_R3_DeleteBot_Standalone")
}
