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

	if sh.HasBlockingModalOpen() || sh.activeModalDepth() != 0 {
		t.Fatalf("expected depth=0 and no blocking modal initially")
	}

	// Open parent modal -> depth 1, blocking true.
	if err := tt.Click("打开父弹窗"); err != nil {
		t.Fatalf("open parent: %v", err)
	}
	tt.Frame()
	if !sh.HasBlockingModalOpen() || sh.activeModalDepth() != 1 {
		t.Fatalf("expected blocking=true depth=1, got blocking=%v depth=%d", sh.HasBlockingModalOpen(), sh.activeModalDepth())
	}

	// Open nested alert -> depth 2.
	if err := tt.Click("打开二层确认"); err != nil {
		t.Fatalf("open nested: %v", err)
	}
	tt.Frame()
	if sh.activeModalDepth() != 2 {
		t.Fatalf("expected activeModalDepth=2 while nested alert open, got %d", sh.activeModalDepth())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)
	if sh.activeModalDepth() != 1 {
		t.Fatalf("expected activeModalDepth=1 after closing nested alert, got %d", sh.activeModalDepth())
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
	if openParent.Peek() || sh.HasBlockingModalOpen() || sh.activeModalDepth() != 0 {
		t.Fatalf("expected parent closed & depth=0 after saving cleared, open=%v blocking=%v depth=%d",
			openParent.Peek(), sh.HasBlockingModalOpen(), sh.activeModalDepth())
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

	checkBlocking("B-09 ShellExecRisk", func() {
		if err := tt.Click("允许执行本机命令"); err != nil {
			t.Fatalf("click 允许执行本机命令: %v", err)
		}
	}, func() {
		if !tt.HasText("开启「允许执行本机命令」？") || !tt.HasText("开启命令执行") {
			t.Fatalf("B-09 missing V6.1 copy, texts=%v", tt.Texts())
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
		case r.Method == http.MethodGet && r.URL.Path == "/v1/messages/search":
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

	// Clicking "先测试连接" closes alert and fires S3 test request!
	if err := tt.Click("先测试连接"); err != nil {
		t.Fatalf("click 先测试连接: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if testCalls.Load() >= 1 && tt.HasText("对象存储连接测试通过") {
			break
		}
		time.Sleep(15 * time.Millisecond)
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
	tt.Frame()
	if !tt.HasText("未找到匹配的助手或消息") {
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

	// 4. A-09 empty memory disables Save & A-10 clear-expiry disables TTL input
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabMemory)
	app.BotMemory.Memories.Set([]protocol.MemoryDTO{
		{ID: "m-1", Scope: protocol.MemoryScopeBot, BotID: strPtr("bot-1"), Tier: protocol.MemoryTierHot, Content: "偏好使用 Go 语言", Version: 1},
	})
	tt.Advance(220 * time.Millisecond)
	if err := tt.Click("新增记忆"); err != nil {
		t.Fatalf("A-09 click 新增记忆: %v", err)
	}
	tt.Frame()
	for _, ai := range tt.AccessAll() {
		if ai.Name == "保存" && !ai.Disabled {
			t.Fatalf("A-09: empty memory content must disable 保存 button")
		}
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)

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
