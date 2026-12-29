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

func TestHeadlessV210_AdminAttachmentStorage_LightAndDark(t *testing.T) {
	for _, themeMode := range []string{"light", "dark"} {
		t.Run("theme_"+themeMode, func(t *testing.T) {
			var (
				mu          sync.Mutex
				testCalls   int
				saveReqs    []protocol.UpdateAttachmentStorageRequest
				savedConfig = protocol.AttachmentStorageConfigDTO{
					Driver: protocol.AttachmentStorageDriverLocal,
					Source: protocol.AttachmentStorageSourceDefault,
				}
			)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/v1/admin/attachment-storage" && r.Method == http.MethodGet:
					mu.Lock()
					cfg := savedConfig
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(cfg))
				case r.URL.Path == "/v1/admin/attachment-storage/test" && r.Method == http.MethodPost:
					mu.Lock()
					testCalls++
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestAttachmentStorageResponse{
						OK:        true,
						Stage:     "complete",
						LatencyMs: 42,
						Message:   "连接正常（42 ms）：读写删探针已通过",
					}))
				case r.URL.Path == "/v1/admin/attachment-storage" && r.Method == http.MethodPut:
					var req protocol.UpdateAttachmentStorageRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					now := time.Now().UTC()
					mu.Lock()
					saveReqs = append(saveReqs, req)
					next := protocol.AttachmentStorageConfigDTO{
						Driver:    req.Driver,
						Source:    protocol.AttachmentStorageSourceAdmin,
						UpdatedAt: &now,
					}
					if req.S3 != nil {
						masked := "****8899"
						if len(req.S3.SecretAccessKey) >= 4 {
							masked = "****" + req.S3.SecretAccessKey[len(req.S3.SecretAccessKey)-4:]
						}
						next.S3 = &protocol.AttachmentStorageS3ConfigDTO{
							Endpoint:             req.S3.Endpoint,
							Region:               req.S3.Region,
							Bucket:               req.S3.Bucket,
							AccessKeyID:          req.S3.AccessKeyID,
							HasSecretKey:         true,
							SecretKeyMasked:      masked,
							KeyPrefix:            req.S3.KeyPrefix,
							PathStyle:            req.S3.PathStyle,
							AllowPrivateEndpoint: req.S3.AllowPrivateEndpoint,
						}
					} else if savedConfig.S3 != nil {
						cp := *savedConfig.S3
						next.S3 = &cp
					}
					savedConfig = next
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(next))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			_ = sh.App.SetAppearance(themeMode)
			sh.App.Client = model.NewClient(srv.URL, "dev-v210", model.NewMemorySecretStore(), srv.Client())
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
				AttachmentStorage: &protocol.AttachmentStorageConfigDTO{
					Driver: protocol.AttachmentStorageDriverLocal,
					Source: protocol.AttachmentStorageSourceDefault,
				},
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
			}, 1280, 2600)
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

			// 1. Local mode: section visible, V2.18 decluttered header (no status pill), "测试连接" button HIDDEN.
			for _, want := range []string{"附件存储", "本地磁盘", "对象存储（S3 兼容）"} {
				if !tt.HasText(want) {
					t.Fatalf("theme=%s missing expected text %q (texts=%v)", themeMode, want, tt.Texts())
				}
			}
			if tt.HasText("使用中 · 本地磁盘") {
				t.Fatalf("theme=%s: V2.18 must NOT render removed storage header pill", themeMode)
			}
			if hasAccessName("测试连接") {
				t.Fatalf("theme=%s: '测试连接' button MUST be hidden in local mode", themeMode)
			}

			// 2. Switch to S3 radio -> form expands + "测试连接" & "保存配置" shown side by side.
			if err := tt.Click("附件存储：对象存储（S3 兼容）"); err != nil {
				t.Fatalf("theme=%s click s3 radio: %v", themeMode, err)
			}
			tt.Frame()
			if !hasAccessName("测试连接") || !hasAccessName("保存配置") {
				t.Fatalf("theme=%s expected both 测试连接 and 保存配置 in s3 mode", themeMode)
			}

			// Fill S3 fields.
			fillInput := func(label, val string) {
				if err := tt.Click(label); err != nil {
					t.Fatalf("theme=%s focus %s: %v", themeMode, label, err)
				}
				tt.Type(val)
				tt.Frame()
			}
			fillInput("对象存储端点地址", "https://s3.cn-east-1.qiniucs.com")
			fillInput("对象存储 Bucket", "fairy-att")
			fillInput("对象存储 Region", "cn-east-1")
			fillInput("对象存储 Access Key", "AK_DEMO_123")
			fillInput("对象存储 Secret Key", "SK_DEMO_SECRET_8899")

			// 3. Unverified save (D5 Option A): clicking "保存配置" before test shows gentle confirmation!
			if err := tt.Click("保存配置"); err != nil {
				t.Fatalf("theme=%s click save before test: %v", themeMode, err)
			}
			tt.Frame()
			if !tt.HasText("当前对象存储配置尚未测试通过，仍要保存吗？") {
				t.Fatalf("theme=%s expected unverified save confirmation, texts=%v", themeMode, tt.Texts())
			}
			if !hasAccessName("先测试连接") || !hasAccessName("仍要保存") {
				t.Fatalf("theme=%s expected 先测试连接 and 仍要保存 buttons", themeMode)
			}

			// 4. Click "先测试连接" -> runs probe & shows green banner with tnum latency!
			if err := tt.Click("先测试连接"); err != nil {
				t.Fatalf("theme=%s click 先测试连接: %v", themeMode, err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("连接正常（42 ms）：读写删探针已通过") {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !tt.HasText("连接正常（42 ms）：读写删探针已通过") {
				t.Fatalf("theme=%s expected green probe pass banner, texts=%v", themeMode, tt.Texts())
			}

			// 5. Dirty reset: editing any S3 field (e.g. key prefix) immediately clears the green banner!
			fillInput("对象存储路径前缀", "fairy/prod")
			if tt.HasText("连接正常（42 ms）：读写删探针已通过") {
				t.Fatalf("theme=%s expected editing S3 field to immediately clear test-passed banner", themeMode)
			}

			// 6. Save directly via "仍要保存" (offline/pre-provisioning path)!
			if err := tt.Click("保存配置"); err != nil {
				t.Fatalf("theme=%s click save (unverified after edit): %v", themeMode, err)
			}
			tt.Frame()
			if !tt.HasText("当前对象存储配置尚未测试通过，仍要保存吗？") {
				t.Fatalf("theme=%s expected unverified confirmation after dirty edit", themeMode)
			}
			if err := tt.Click("仍要保存"); err != nil {
				t.Fatalf("theme=%s click 仍要保存: %v", themeMode, err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("附件存储配置已保存并生效") {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !tt.HasText("附件存储配置已保存并生效") {
				t.Fatalf("theme=%s expected saved confirmation after save, texts=%v", themeMode, tt.Texts())
			}
			if tt.HasText("使用中 · 对象存储") {
				t.Fatalf("theme=%s: V2.18 must NOT render removed s3 header pill", themeMode)
			}

			// 7. Masked secret placeholder shown once (inside input placeholder, zero duplicate helper text below), plaintext secret NEVER echoed!
			joinedAfterSave := strings.Join(tt.Texts(), "\n")
			if strings.Contains(joinedAfterSave, "SK_DEMO_SECRET_8899") {
				t.Fatalf("theme=%s plaintext secret leaked in UI texts!", themeMode)
			}
			if strings.Count(joinedAfterSave, "已保存 ****8899（留空保持不变）") > 1 {
				t.Fatalf("theme=%s duplicate secret placeholder rendered in UI, texts=%v", themeMode, tt.Texts())
			}

			// 8. Change Bucket while saved driver is s3 -> soft amber bucket-change notice appears!
			fillInput("对象存储 Bucket", "-v2")
			if !tt.HasText("更换存储位置仅影响此后新上传的附件，历史文件仍按原位置读取，请勿立即删除旧空间中的文件。") {
				t.Fatalf("theme=%s expected amber bucket-change notice, texts=%v", themeMode, tt.Texts())
			}

			// 9. Switch s3 -> local -> neutral fallback notice appears and "测试连接" hides again!
			if err := tt.Click("附件存储：本地磁盘"); err != nil {
				t.Fatalf("theme=%s switch back to local: %v", themeMode, err)
			}
			tt.Frame()
			if !tt.HasText("仅影响此后新上传的附件，历史已存储在对象存储中的文件仍可正常打开。") {
				t.Fatalf("theme=%s expected neutral s3->local notice, texts=%v", themeMode, tt.Texts())
			}
			if hasAccessName("测试连接") {
				t.Fatalf("theme=%s '测试连接' must be hidden after switching to local", themeMode)
			}

			// 10. Verify env_default source does NOT render removed "环境变量默认" header pill (V2.18 declutter)!
			sh.App.RunOnUI(func() {
				cur := model.CloneSystemSettingsDTO(*sh.App.AdminSettings.Peek())
				cur.AttachmentStorage = &protocol.AttachmentStorageConfigDTO{
					Driver: protocol.AttachmentStorageDriverS3,
					Source: protocol.AttachmentStorageSourceEnvDefault,
				}
				sh.App.AdminSettings.Set(&cur)
			})
			tt.Frame()
			if tt.HasText("环境变量默认") {
				t.Fatalf("theme=%s V2.18 must NOT render removed '环境变量默认' header pill, texts=%v", themeMode, tt.Texts())
			}

			// 11. Reactive health: OwnedWrites=0, Untracked=0, StaticEffects=0!
			assertReactiveClean(t, tt, "V210_AdminAttachmentStorage_"+themeMode)

			mu.Lock()
			if testCalls != 1 || len(saveReqs) != 1 {
				mu.Unlock()
				t.Fatalf("theme=%s unexpected calls: testCalls=%d saveReqs=%d", themeMode, testCalls, len(saveReqs))
			}
			mu.Unlock()
		})
	}
}

func TestHeadlessV210_NormalUserZeroAttachmentStorageExposure(t *testing.T) {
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
	for _, forbidden := range []string{"附件存储", "对象存储（S3 兼容）", "路径风格（Path-Style）", "测试连接"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("normal user view must never expose %q (texts=%v)", forbidden, tt.Texts())
		}
	}
	assertReactiveClean(t, tt, "V210_NormalUserZeroAttachmentStorageExposure")
}
