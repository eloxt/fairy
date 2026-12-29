package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestHeadlessV261_AdminOutboundSSRFModes_LightAndDark(t *testing.T) {
	for _, themeMode := range []string{"light", "dark"} {
		t.Run("theme_"+themeMode, func(t *testing.T) {
			var (
				mu          sync.Mutex
				savedReqs   []protocol.UpdateSystemSettingsRequest
				rejectOnce  = true
				currentMode = protocol.OutboundSSRFModeStrict
				currentCIDR = protocol.DefaultOutboundSSRFFakeIPCIDRs
			)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/admin/settings" && (r.Method == http.MethodPatch || r.Method == http.MethodPut) {
					var req protocol.UpdateSystemSettingsRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					mu.Lock()
					savedReqs = append(savedReqs, req)
					shouldReject := rejectOnce
					if shouldReject {
						rejectOnce = false
						mu.Unlock()
						w.WriteHeader(http.StatusBadRequest)
						_ = json.NewEncoder(w).Encode(protocol.Fail(
							protocol.ErrValidation,
							"不允许配置全网通配网段 \"0.0.0.0/0\"（0.0.0.0/0 或 ::/0）",
							nil,
						))
						return
					}
					if req.OutboundSSRFMode != nil {
						currentMode = *req.OutboundSSRFMode
					}
					if req.OutboundSSRFFakeIPCIDRs != nil {
						currentCIDR = *req.OutboundSSRFFakeIPCIDRs
					}
					resp := protocol.SystemSettingsDTO{
						MemoryBudget: protocol.MemoryBudgetConfig{
							HotMaxTokens:    2500,
							HotMaxCount:     100,
							SoftBufferRatio: 0.2,
						},
						SchedulePolicy:          protocol.DefaultSchedulePolicy(),
						OutboundSSRFMode:        currentMode,
						OutboundSSRFFakeIPCIDRs: currentCIDR,
					}
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(resp))
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer srv.Close()

			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			_ = sh.App.SetAppearance(themeMode)
			sh.App.Client = model.NewClient(srv.URL, "dev-v261", model.NewMemorySecretStore(), srv.Client())
			sh.App.Client.SetTokens("admin-token", time.Now().Add(time.Hour), "")
			sh.App.SetCurrentUser(&protocol.UserDTO{
				ID:       "u-admin",
				Email:    "admin@fairy.test",
				Nickname: "Owner",
				Role:     protocol.RoleAdmin,
				Status:   protocol.UserStatusActive,
			})
			sh.App.SetGate(model.GateReady)
			sh.App.AdminSettings.Set(&protocol.SystemSettingsDTO{
				MemoryBudget: protocol.MemoryBudgetConfig{
					HotMaxTokens:    2500,
					HotMaxCount:     100,
					SoftBufferRatio: 0.2,
				},
				SchedulePolicy:          protocol.DefaultSchedulePolicy(),
				OutboundSSRFMode:        protocol.OutboundSSRFModeStrict,
				OutboundSSRFFakeIPCIDRs: protocol.DefaultOutboundSSRFFakeIPCIDRs,
			})
			sh.ActiveRoute.Set(RouteAdmin)
			sh.AdminTab.Set(AdminTabSystem)

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				}
				renderRootView(sh)
			}, 1280, 3200)
			tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
			tt.Frame()

			hasAccessName := func(name string) bool {
				for _, ai := range tt.AccessAll() {
					if ai.Name == name {
						return true
					}
				}
				return false
			}

			// 1. Strict mode default: all 3 options visible, CIDR input hidden!
			for _, want := range []string{"出站网络防护", "严格防护（默认）", "兼容透明代理（Fake-IP）", "基础防护"} {
				if !tt.HasText(want) {
					t.Fatalf("theme=%s missing expected text %q (texts=%v)", themeMode, want, tt.Texts())
				}
			}
			if hasAccessName("代理 Fake-IP 网段（CIDR）") {
				t.Fatalf("theme=%s: CIDR input must stay hidden while strict mode is selected", themeMode)
			}

			// 2. Click "兼容透明代理（Fake-IP）" -> CIDR input expands with default value!
			if err := tt.Click("出站网络防护：兼容透明代理（Fake-IP）"); err != nil {
				t.Fatalf("theme=%s click transparent_proxy: %v", themeMode, err)
			}
			tt.Frame()

			if !hasAccessName("代理 Fake-IP 网段（CIDR）") {
				t.Fatalf("theme=%s: expected CIDR input to expand after selecting transparent_proxy", themeMode)
			}

			// 3. First save triggers server 400 validation error -> Chinese error shown cleanly!
			if err := tt.Click("保存出站网络防护"); err != nil {
				t.Fatalf("theme=%s click save (1): %v", themeMode, err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if strings.Contains(strings.Join(tt.Texts(), "\n"), "不允许配置全网通配网段") {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !strings.Contains(strings.Join(tt.Texts(), "\n"), "不允许配置全网通配网段") {
				t.Fatalf("theme=%s: expected server validation error rendered, texts=%v", themeMode, tt.Texts())
			}

			// 4. Second save succeeds -> displays "已保存并生效" and persists transparent_proxy!
			if err := tt.Click("保存出站网络防护"); err != nil {
				t.Fatalf("theme=%s click save (2): %v", themeMode, err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("已保存并生效") {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !tt.HasText("已保存并生效") {
				t.Fatalf("theme=%s: expected saved confirmation '已保存并生效', texts=%v", themeMode, tt.Texts())
			}

			// 5. Switch to "基础防护" -> CIDR input collapses again!
			if err := tt.Click("出站网络防护：基础防护"); err != nil {
				t.Fatalf("theme=%s click basic: %v", themeMode, err)
			}
			tt.Frame()
			if hasAccessName("代理 Fake-IP 网段（CIDR）") {
				t.Fatalf("theme=%s: CIDR input must collapse when switching to basic mode", themeMode)
			}

			// 6. Verify reactive health: OwnedWrites=0, Untracked=0, StaticEffects=0!
			assertReactiveClean(t, tt, "V261_AdminOutboundSSRF_"+themeMode)

			mu.Lock()
			if len(savedReqs) < 2 || savedReqs[1].OutboundSSRFMode == nil || *savedReqs[1].OutboundSSRFMode != protocol.OutboundSSRFModeTransparentProxy {
				mu.Unlock()
				t.Fatalf("theme=%s: unexpected saved requests %+v", themeMode, savedReqs)
			}
			mu.Unlock()
		})
	}
}

func TestHeadlessV261_NormalUserZeroOutboundSSRFExposure(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID:       "u-member",
		Email:    "member@fairy.test",
		Nickname: "Member",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.SetGate(model.GateReady)
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabSystem)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1200, 900)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	joined := strings.Join(tt.Texts(), "\n")
	for _, forbidden := range []string{"出站网络防护", "Fake-IP", "CIDR", "sing-box"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("normal user view must never expose %q (texts=%v)", forbidden, tt.Texts())
		}
	}
	assertReactiveClean(t, tt, "V261_NormalUserZeroExposure")
}

func TestDesktopFakeIPAudit_StaticValidatorsDoNotFalseBlockPublicDomains(t *testing.T) {
	// Verify desktop static URL validators do not perform local DNS blocking under host sing-box/Clash Fake-IP.
	if err := model.ValidateOAuthAuthorizeURL("https://auth.example.com/oauth/authorize?client_id=abc", "https://fairy.example.com", false); err != nil {
		t.Fatalf("ValidateOAuthAuthorizeURL false-blocked public HTTPS domain: %v", err)
	}
	if msg := model.ValidateMCPEndpointInput("https://mcp.example.com/mcp", false); msg != "" {
		t.Fatalf("ValidateMCPEndpointInput false-blocked public HTTPS domain: %q", msg)
	}
	if err := validateUpdateURL("https://updates.example.com/beta/latest.json", false); err != nil {
		t.Fatalf("validateUpdateURL false-blocked public HTTPS update feed: %v", err)
	}
}
