package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/rearview"
	"github.com/eloxt/fairy/shared/protocol"
)

func assertV25CZeroReactiveDiag(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("%s: unexpected OwnedWrites: %v", label, ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("%s: unexpected Untracked reads: %v", label, ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("%s: unexpected StaticEffects: %v", label, se)
	}
}

func assertV25CNoTechnicalJargon(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	banned := []string{"Ed25519", "SHA-256", "manifest", "pubkey", "Kodo", "Rearview", "VanishGuard", "1.0.0"}
	for _, txt := range tt.Texts() {
		low := strings.ToLower(txt)
		for _, bad := range banned {
			if strings.Contains(low, strings.ToLower(bad)) {
				t.Fatalf("%s: forbidden technical jargon %q leaked into UI text %q", label, bad, txt)
			}
		}
	}
}

func TestV25C_SettingsGeneralAndSidebarUpdateBadgeLightAndDark(t *testing.T) {
	for _, mode := range []string{"light", "dark"} {
		t.Run(mode, func(t *testing.T) {
			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			sh.App.Appearance.Set(mode)
			sh.App.Gate.Set(model.GateReady)
			sh.App.CurrentUser.Set(&protocol.UserDTO{
				ID:       "u-1",
				Email:    "user@fairy.local",
				Nickname: "小仙",
				Role:     protocol.RoleUser,
			})
			sh.App.Bots.Set([]protocol.BotDTO{
				{ID: "bot-1", Name: "Fairy", IsDefault: true},
			})
			sh.App.SelectedBotID.Set("bot-1")

			rvDir := t.TempDir()
			sh.Rearview = rearview.NewLedger(rvDir)
			sh.Rearview.RecordStandalone(rearview.WaypointUpdater, rearview.OutcomeOK)
			sh.Updater.SetRearview(sh.Rearview)

			exportedFile := filepath.Join(t.TempDir(), "fairy-diagnostics.txt")
			sh.SaveDiagnosticLogFile = func(_ string) (string, error) {
				return exportedFile, nil
			}
			sh.ActiveRoute.Set(RouteSettings)
			sh.SettingsTab.Set(SettingsTabGeneral)

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				}
				renderRootView(sh)
			}, 1360, 900)
			tt.Frame()
			assertV25CZeroReactiveDiag(t, tt, mode+"/initial")
			assertV25CNoTechnicalJargon(t, tt, mode+"/initial")

			// Verify all 4 Inset Groups + subtle bottom diagnostic export row exist.
			allText := strings.Join(tt.Texts(), "\n")
			for _, want := range []string{"外观", "通知", "快捷键", "关于与更新", "导出诊断日志", "检查更新"} {
				if !strings.Contains(allText, want) {
					t.Fatalf("%s: expected Settings -> General to contain %q, got:\n%s", mode, want, allText)
				}
			}

			// Verify Sidebar red dot is HIDDEN when unconfigured (HasUpdateBadge == false).
			sh.ActiveRoute.Set(RouteChat)
			tt.Frame()
			if _, ok := tt.Find("有新版本可用"); ok {
				t.Fatalf("%s: update badge must NOT show when update channel is unconfigured", mode)
			}

			// Switch back to Settings -> General and walk every UpdateManager UI state.
			sh.ActiveRoute.Set(RouteSettings)
			sh.SettingsTab.Set(SettingsTabGeneral)
			states := []struct {
				name     string
				snap     UpdateSnapshot
				mustHave string
			}{
				{
					name: "unconfigured",
					snap: UpdateSnapshot{
						Status:     UpdateStatusUnconfigured,
						Message:    msgUpdateUnconfigured,
						Configured: false,
					},
					mustHave: "暂未配置更新通道",
				},
				{
					name: "available",
					snap: UpdateSnapshot{
						Status:           UpdateStatusAvailable,
						AvailableVersion: "2.6.0",
						ReleasedAt:       "2026-12-26",
						ReleaseNotes:     []string{"全新自动更新体验", "修复稳定性问题"},
						HasUpdateBadge:   true,
						Configured:       true,
					},
					mustHave: "发现新版本 Fairy 2.6.0",
				},
				{
					name: "mandatory",
					snap: UpdateSnapshot{
						Status:           UpdateStatusMandatoryRequired,
						AvailableVersion: "2.6.0",
						Mandatory:        true,
						ReleaseNotes:     []string{"必要安全修复"},
						HasUpdateBadge:   true,
						Configured:       true,
					},
					mustHave: "当前版本需要更新后继续使用",
				},
				{
					name: "downloading",
					snap: UpdateSnapshot{
						Status:           UpdateStatusDownloading,
						Message:          "正在下载更新… 64%",
						AvailableVersion: "2.6.0",
						DownloadPercent:  64,
						HasUpdateBadge:   true,
						Configured:       true,
					},
					mustHave: "正在下载更新… 64%",
				},
				{
					name: "verifying",
					snap: UpdateSnapshot{
						Status:           UpdateStatusVerifying,
						AvailableVersion: "2.6.0",
						DownloadPercent:  100,
						HasUpdateBadge:   true,
						Configured:       true,
					},
					mustHave: "正在校验安装包…",
				},
				{
					name: "ready_to_relaunch",
					snap: UpdateSnapshot{
						Status:           UpdateStatusReadyToRelaunch,
						AvailableVersion: "2.6.0",
						HasUpdateBadge:   true,
						Configured:       true,
					},
					mustHave: "立即重启完成更新",
				},
				{
					name: "verify_failed",
					snap: UpdateSnapshot{
						Status:           UpdateStatusVerifyFailed,
						Message:          msgUpdateVerifyFailed,
						AvailableVersion: "2.6.0",
						HasUpdateBadge:   true,
						Configured:       true,
					},
					mustHave: "安装包校验未通过，请稍后重试",
				},
				{
					name: "fallback_folder_opened",
					snap: UpdateSnapshot{
						Status:           UpdateStatusFallbackFolderOpened,
						Message:          msgUpdateFallbackReadOnly,
						AvailableVersion: "2.6.0",
						FallbackPath:     "/tmp/Fairy-2.6.0.dmg",
						HasUpdateBadge:   true,
						Configured:       true,
					},
					mustHave: "打开安装包文件夹",
				},
			}

			for _, tc := range states {
				sh.Updater.State.Set(tc.snap)
				tt.Frame()
				assertV25CZeroReactiveDiag(t, tt, mode+"/"+tc.name)
				assertV25CNoTechnicalJargon(t, tt, mode+"/"+tc.name)
				joined := strings.Join(tt.Texts(), "\n")
				if !strings.Contains(joined, tc.mustHave) {
					t.Fatalf("%s/%s: expected UI to contain %q, got:\n%s", mode, tc.name, tc.mustHave, joined)
				}
			}

			// Click "导出…" diagnostic log export button and confirm sanitized file written.
			if _, ok := tt.Find("导出…"); !ok {
				t.Fatalf("%s: diagnostic export button not found", mode)
			}
			tt.Click("导出…")
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if fi, err := os.Stat(exportedFile); err == nil && fi.Size() > 0 && tt.HasText("诊断日志已导出") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			rawExport, err := os.ReadFile(exportedFile)
			if err != nil {
				t.Fatalf("%s: expected diagnostic log file to be exported: %v", mode, err)
			}
			if !strings.Contains(string(rawExport), "updater ✓") {
				t.Fatalf("%s: expected exported diagnostics to include 'updater ✓', got:\n%s", mode, string(rawExport))
			}

			// Verify Sidebar red dot IS shown (both expanded and compact rail) when HasUpdateBadge == true.
			sh.ActiveRoute.Set(RouteChat)
			sh.App.SidebarCompact.Set(false)
			tt.Frame()
			if _, ok := tt.Find("有新版本可用"); !ok {
				t.Fatalf("%s: expected 6px red update dot on expanded sidebar when HasUpdateBadge=true", mode)
			}
			sh.App.SidebarCompact.Set(true)
			tt.Frame()
			if _, ok := tt.Find("有新版本可用"); !ok {
				t.Fatalf("%s: expected 6px red update dot on compact rail when HasUpdateBadge=true", mode)
			}
			assertV25CZeroReactiveDiag(t, tt, mode+"/final")
		})
	}
}
