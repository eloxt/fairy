package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV28_FormatMemoryExtractHealth_ThreeStatesAndTimeFormatting(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	now := time.Date(2026, 3, 15, 16, 30, 0, 0, shanghai)

	t.Run("nil_is_empty", func(t *testing.T) {
		p := FormatMemoryExtractHealth(nil, shanghai, now)
		if p.State != MemoryExtractHealthStateEmpty || p.StatusText != "尚无提炼记录" || p.Reason != "" {
			t.Fatalf("unexpected presentation: %+v", p)
		}
	})

	t.Run("zero_success_and_1_to_2_transient_failures_remain_empty", func(t *testing.T) {
		for _, fails := range []int{0, 1, 2} {
			p := FormatMemoryExtractHealth(&protocol.MemoryExtractHealthDTO{
				Status:              protocol.MemoryExtractHealthEmpty,
				ConsecutiveFailures: fails,
				LastErrorSummary:    "偶发网络超时",
			}, shanghai, now)
			if p.State != MemoryExtractHealthStateEmpty {
				t.Fatalf("fails=%d: expected empty state, got %+v", fails, p)
			}
			if p.StatusText != "尚无提炼记录" {
				t.Fatalf("fails=%d: expected 尚无提炼记录, got %q", fails, p.StatusText)
			}
			if p.Reason != "" {
				t.Fatalf("fails=%d: expected empty reason before alert threshold, got %q", fails, p.Reason)
			}
		}
	})

	t.Run("ok_same_day_local_timezone_HH_MM", func(t *testing.T) {
		// 2026-03-15 01:05:00 UTC == 2026-03-15 09:05:00 Asia/Shanghai (same day as now)
		utcSuccess := time.Date(2026, 3, 15, 1, 5, 0, 0, time.UTC)
		p := FormatMemoryExtractHealth(&protocol.MemoryExtractHealthDTO{
			Status:              protocol.MemoryExtractHealthOK,
			ConsecutiveFailures: 0,
			LastSuccessAt:       &utcSuccess,
		}, shanghai, now)
		if p.State != MemoryExtractHealthStateOK {
			t.Fatalf("expected ok state, got %+v", p)
		}
		if p.StatusText != "运行正常（最近成功 09:05）" {
			t.Fatalf("expected 运行正常（最近成功 09:05）, got %q", p.StatusText)
		}
		if p.Reason != "" {
			t.Fatalf("expected empty reason in ok state, got %q", p.Reason)
		}
	})

	t.Run("ok_cross_day_local_timezone_MM_DD_HH_MM", func(t *testing.T) {
		// 2026-03-14 15:45:00 UTC == 2026-03-14 23:45:00 Asia/Shanghai (previous day)
		utcSuccess := time.Date(2026, 3, 14, 15, 45, 0, 0, time.UTC)
		p := FormatMemoryExtractHealth(&protocol.MemoryExtractHealthDTO{
			Status:              protocol.MemoryExtractHealthOK,
			ConsecutiveFailures: 2, // < 3 transient failures after prior success stay ok
			LastSuccessAt:       &utcSuccess,
			LastErrorSummary:    "临时 429",
		}, shanghai, now)
		if p.State != MemoryExtractHealthStateOK {
			t.Fatalf("expected ok state for <3 failures with prior success, got %+v", p)
		}
		if p.StatusText != "运行正常（最近成功 03-14 23:45）" {
			t.Fatalf("expected 运行正常（最近成功 03-14 23:45）, got %q", p.StatusText)
		}
		if p.Reason != "" {
			t.Fatalf("expected no reason surfaced below threshold, got %q", p.Reason)
		}
	})

	t.Run("degraded_with_reason_and_newline_normalization", func(t *testing.T) {
		utcSuccess := time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)
		p := FormatMemoryExtractHealth(&protocol.MemoryExtractHealthDTO{
			Status:              protocol.MemoryExtractHealthDegraded,
			ConsecutiveFailures: 4,
			LastSuccessAt:       &utcSuccess,
			LastErrorSummary:    " 记忆模型鉴权失败（403）\n请检查模型配置或 API Key ",
		}, shanghai, now)
		if p.State != MemoryExtractHealthStateDegraded {
			t.Fatalf("expected degraded state, got %+v", p)
		}
		if p.StatusText != "连续失败 4 次" {
			t.Fatalf("expected 连续失败 4 次, got %q", p.StatusText)
		}
		if p.Reason != "记忆模型鉴权失败（403） 请检查模型配置或 API Key" {
			t.Fatalf("unexpected normalized reason: %q", p.Reason)
		}
	})

	t.Run("degraded_without_reason", func(t *testing.T) {
		p := FormatMemoryExtractHealth(&protocol.MemoryExtractHealthDTO{
			Status:              protocol.MemoryExtractHealthDegraded,
			ConsecutiveFailures: 3,
			LastErrorSummary:    "   ",
		}, shanghai, now)
		if p.State != MemoryExtractHealthStateDegraded || p.StatusText != "连续失败 3 次" || p.Reason != "" {
			t.Fatalf("unexpected degraded-no-reason presentation: %+v", p)
		}
	})
}

func TestV28_AdminSettingsHealthSyncAndFallbackRefresh(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var getCount atomic.Int32
	var patchCount atomic.Int32
	var omitHealthOnPatch atomic.Bool

	extractModel := "m-fast"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/settings":
			getCount.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SystemSettingsDTO{
				ExtractModelID: &extractModel,
				MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
				MemoryExtractHealth: &protocol.MemoryExtractHealthDTO{
					Status:              protocol.MemoryExtractHealthOK,
					ConsecutiveFailures: 0,
					LastSuccessAt:       &now,
				},
			}))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/admin/settings":
			patchCount.Add(1)
			var req protocol.UpdateSystemSettingsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.ExtractModelID != nil {
				extractModel = *req.ExtractModelID
			}
			resp := protocol.SystemSettingsDTO{
				ExtractModelID: &extractModel,
				MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
			}
			if !omitHealthOnPatch.Load() {
				resp.MemoryExtractHealth = &protocol.MemoryExtractHealthDTO{
					Status:              protocol.MemoryExtractHealthEmpty,
					ConsecutiveFailures: 0,
				}
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(resp))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v28_health.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v28-health", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()
	app.SetDispatch(func(fn func()) { fn() })
	app.SetCurrentUser(&protocol.UserDTO{ID: "u-admin", Role: protocol.RoleAdmin, Status: protocol.UserStatusActive})

	// 1. LoadAdminSystemSettings populates MemoryExtractHealth in AppState.AdminSettings
	got, _, err := app.LoadAdminSystemSettings(context.Background())
	if err != nil {
		t.Fatalf("LoadAdminSystemSettings: %v", err)
	}
	if got.MemoryExtractHealth == nil || got.MemoryExtractHealth.Status != protocol.MemoryExtractHealthOK {
		t.Fatalf("expected OK health from GET, got %+v", got.MemoryExtractHealth)
	}
	if cur := app.AdminSettings.Peek(); cur == nil || cur.MemoryExtractHealth == nil || cur.MemoryExtractHealth.LastSuccessAt == nil {
		t.Fatalf("expected AdminSettings synced with health, got %+v", cur)
	}

	// 2. PATCH returning MemoryExtractHealth directly updates AdminSettings without extra GET
	getBefore := getCount.Load()
	nextModel := "m-new-extract"
	updated, _, err := app.UpdateAdminSystemSettings(context.Background(), protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &nextModel,
	}, nil)
	if err != nil {
		t.Fatalf("UpdateAdminSystemSettings (inline health): %v", err)
	}
	if getCount.Load() != getBefore {
		t.Fatalf("expected no redundant GET when PATCH already returns health")
	}
	if updated.MemoryExtractHealth == nil || updated.MemoryExtractHealth.ConsecutiveFailures != 0 {
		t.Fatalf("expected reset health from PATCH, got %+v", updated.MemoryExtractHealth)
	}

	// 3. PATCH omitting MemoryExtractHealth triggers best-effort GET refresh
	omitHealthOnPatch.Store(true)
	nextModel2 := "m-fallback-extract"
	updated2, _, err := app.UpdateAdminSystemSettings(context.Background(), protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &nextModel2,
	}, nil)
	if err != nil {
		t.Fatalf("UpdateAdminSystemSettings (fallback GET): %v", err)
	}
	if getCount.Load() != getBefore+1 {
		t.Fatalf("expected 1 fallback GET when PATCH omits health, got delta=%d", getCount.Load()-getBefore)
	}
	if updated2.MemoryExtractHealth == nil || updated2.MemoryExtractHealth.Status != protocol.MemoryExtractHealthOK {
		t.Fatalf("expected health populated via fallback GET, got %+v", updated2.MemoryExtractHealth)
	}
	if cur := app.AdminSettings.Peek(); cur == nil || cur.MemoryExtractHealth == nil || cur.MemoryExtractHealth.Status != protocol.MemoryExtractHealthOK {
		t.Fatalf("expected AdminSettings synced with refreshed health, got %+v", cur)
	}
	if patchCount.Load() != 2 {
		t.Fatalf("expected 2 PATCH calls, got %d", patchCount.Load())
	}
}
