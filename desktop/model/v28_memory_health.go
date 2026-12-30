package model

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// MemoryExtractHealthAlertThreshold is the consecutive failure count at which
// the Admin System page surfaces the amber degraded warning state (D6).
const MemoryExtractHealthAlertThreshold = 3

// MemoryExtractHealthState is the normalized 3-state UI status for D6.
type MemoryExtractHealthState string

const (
	MemoryExtractHealthStateEmpty    MemoryExtractHealthState = "empty"
	MemoryExtractHealthStateOK       MemoryExtractHealthState = "ok"
	MemoryExtractHealthStateDegraded MemoryExtractHealthState = "degraded"
)

// MemoryExtractHealthPresentation holds all formatted strings and state needed
// to render the single-row Admin System "记忆提炼运行状态" indicator.
type MemoryExtractHealthPresentation struct {
	State               MemoryExtractHealthState
	StatusText          string
	Reason              string
	ConsecutiveFailures int
}

// CloneMemoryExtractHealth returns a deep copy of src (or nil when src is nil).
func CloneMemoryExtractHealth(src *protocol.MemoryExtractHealthDTO) *protocol.MemoryExtractHealthDTO {
	if src == nil {
		return nil
	}
	cp := *src
	if src.LastSuccessAt != nil {
		t := *src.LastSuccessAt
		cp.LastSuccessAt = &t
	}
	if src.LastFailureAt != nil {
		t := *src.LastFailureAt
		cp.LastFailureAt = &t
	}
	return &cp
}

// CloneSystemSettingsDTO returns a deep copy of src so nested pointer fields
// (including MemoryExtractHealth) cannot be mutated across signal updates.
func CloneSystemSettingsDTO(src protocol.SystemSettingsDTO) protocol.SystemSettingsDTO {
	cp := src
	if src.DefaultChatModelID != nil {
		v := *src.DefaultChatModelID
		cp.DefaultChatModelID = &v
	}
	if src.DecisionModelID != nil {
		v := *src.DecisionModelID
		cp.DecisionModelID = &v
	}
	if src.ExtractModelID != nil {
		v := *src.ExtractModelID
		cp.ExtractModelID = &v
	}
	if src.ContextCompactModelID != nil {
		v := *src.ContextCompactModelID
		cp.ContextCompactModelID = &v
	}
	if src.EmbeddingModel != nil {
		v := *src.EmbeddingModel
		cp.EmbeddingModel = &v
	}
	if src.WebSearch != nil {
		v := *src.WebSearch
		if src.WebSearch.UpdatedAt != nil {
			t := *src.WebSearch.UpdatedAt
			v.UpdatedAt = &t
		}
		cp.WebSearch = &v
	}
	if src.ToolOverflowStats != nil {
		v := *src.ToolOverflowStats
		if src.ToolOverflowStats.LastGCAt != nil {
			t := *src.ToolOverflowStats.LastGCAt
			v.LastGCAt = &t
		}
		cp.ToolOverflowStats = &v
	}
	cp.MemoryExtractHealth = CloneMemoryExtractHealth(src.MemoryExtractHealth)
	if src.UpdatedAt != nil {
		t := *src.UpdatedAt
		cp.UpdatedAt = &t
	}
	return cp
}

// ResolveMemoryExtractHealthState maps protocol.MemoryExtractHealthDTO into the
// D6 3-state model:
//   - degraded: consecutive_failures >= 3
//   - ok:       consecutive_failures < 3 && last_success_at != nil (non-zero)
//   - empty:    otherwise (including 1-2 transient failures before first success)
func ResolveMemoryExtractHealthState(h *protocol.MemoryExtractHealthDTO) MemoryExtractHealthState {
	if h == nil {
		return MemoryExtractHealthStateEmpty
	}
	if h.ConsecutiveFailures >= MemoryExtractHealthAlertThreshold {
		return MemoryExtractHealthStateDegraded
	}
	if h.LastSuccessAt != nil && !h.LastSuccessAt.IsZero() {
		return MemoryExtractHealthStateOK
	}
	return MemoryExtractHealthStateEmpty
}

// FormatMemoryExtractHealthTime converts t into loc and formats it as "HH:MM"
// when it falls on the same local calendar day as now, or "MM-DD HH:MM" otherwise.
func FormatMemoryExtractHealthTime(t time.Time, loc *time.Location, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	if loc == nil {
		loc = time.Local
	}
	lt := t.In(loc)
	ln := now.In(loc)
	if lt.Year() == ln.Year() && lt.Month() == ln.Month() && lt.Day() == ln.Day() {
		return lt.Format("15:04")
	}
	return lt.Format("01-02 15:04")
}

func normalizeHealthReason(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.ReplaceAll(trimmed, "\r\n", " ")
	trimmed = strings.ReplaceAll(trimmed, "\r", " ")
	trimmed = strings.ReplaceAll(trimmed, "\n", " ")
	return strings.TrimSpace(trimmed)
}

// FormatMemoryExtractHealth produces the exact D6 copy and state for Admin System UI.
func FormatMemoryExtractHealth(h *protocol.MemoryExtractHealthDTO, loc *time.Location, now time.Time) MemoryExtractHealthPresentation {
	state := ResolveMemoryExtractHealthState(h)
	switch state {
	case MemoryExtractHealthStateDegraded:
		return MemoryExtractHealthPresentation{
			State:               MemoryExtractHealthStateDegraded,
			StatusText:          TCount(h.ConsecutiveFailures, "admin.memory_health.consecutive_failures_one", "admin.memory_health.consecutive_failures", h.ConsecutiveFailures),
			Reason:              normalizeHealthReason(h.LastErrorSummary),
			ConsecutiveFailures: h.ConsecutiveFailures,
		}
	case MemoryExtractHealthStateOK:
		ts := FormatMemoryExtractHealthTime(*h.LastSuccessAt, loc, now)
		return MemoryExtractHealthPresentation{
			State:               MemoryExtractHealthStateOK,
			StatusText:          Tf("admin.memory_health.healthy_with_ts", ts),
			ConsecutiveFailures: h.ConsecutiveFailures,
		}
	default:
		fails := 0
		if h != nil && h.ConsecutiveFailures > 0 {
			fails = h.ConsecutiveFailures
		}
		return MemoryExtractHealthPresentation{
			State:               MemoryExtractHealthStateEmpty,
			StatusText:          T("admin.memory_health.no_runs"),
			ConsecutiveFailures: fails,
		}
	}
}

// AdminUpdateSettingsWithHealthRefresh patches /v1/admin/settings and ensures
// MemoryExtractHealth is refreshed when the extract model configuration changed
// (performing a best-effort GET /v1/admin/settings if the PATCH response omitted
// memory_extract_health).
func (c *Client) AdminUpdateSettingsWithHealthRefresh(ctx context.Context, req protocol.UpdateSystemSettingsRequest, memorySleep *MemorySleepPolicyConfig) (protocol.SystemSettingsDTO, SystemSettingsV25Meta, error) {
	updated, sleepMeta, err := c.AdminUpdateSettingsV25(ctx, req, memorySleep)
	if err != nil {
		return protocol.SystemSettingsDTO{}, SystemSettingsV25Meta{}, err
	}
	if req.ExtractModelID != nil && updated.MemoryExtractHealth == nil {
		if fresh, freshMeta, gErr := c.AdminGetSettingsV25(ctx); gErr == nil {
			if fresh.MemoryExtractHealth != nil {
				updated.MemoryExtractHealth = CloneMemoryExtractHealth(fresh.MemoryExtractHealth)
			}
			if sleepMeta.MemorySleep == nil && freshMeta.MemorySleep != nil {
				sleepMeta.MemorySleep = freshMeta.MemorySleep
			}
			if sleepMeta.MemorySleepStatus == nil && freshMeta.MemorySleepStatus != nil {
				sleepMeta.MemorySleepStatus = freshMeta.MemorySleepStatus
			}
		}
	}
	return CloneSystemSettingsDTO(updated), CloneSystemSettingsV25Meta(sleepMeta), nil
}

// LoadAdminSystemSettings reloads GET /v1/admin/settings (including V2.8 MemoryExtractHealth
// and V2.5 MemorySleep metadata) and syncs AppState on the UI thread.
func (s *AppState) LoadAdminSystemSettings(ctx context.Context) (protocol.SystemSettingsDTO, SystemSettingsV25Meta, error) {
	if s.Client == nil {
		return protocol.SystemSettingsDTO{}, SystemSettingsV25Meta{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	uid, connGen := s.currentConnGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.SystemSettingsDTO{}, SystemSettingsV25Meta{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	settings, sleepMeta, err := s.Client.AdminGetSettingsV25(reqCtx)
	if err != nil {
		return protocol.SystemSettingsDTO{}, SystemSettingsV25Meta{}, err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
		return settings, sleepMeta, nil
	}
	st := CloneSystemSettingsDTO(settings)
	sm := CloneSystemSettingsV25Meta(sleepMeta)
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
			return
		}
		s.AdminSettings.Set(&st)
		if sm.MemorySleep != nil || sm.MemorySleepStatus != nil {
			s.AdminMemorySleep.Set(&sm)
		}
	})
	return st, sm, nil
}

// UpdateAdminSystemSettings updates /v1/admin/settings (refreshing MemoryExtractHealth
// when extract_model_id is updated) and syncs AppState.AdminSettings on the UI thread.
func (s *AppState) UpdateAdminSystemSettings(ctx context.Context, req protocol.UpdateSystemSettingsRequest, memorySleep *MemorySleepPolicyConfig) (protocol.SystemSettingsDTO, SystemSettingsV25Meta, error) {
	if s.Client == nil {
		return protocol.SystemSettingsDTO{}, SystemSettingsV25Meta{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	uid, connGen := s.currentConnGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.SystemSettingsDTO{}, SystemSettingsV25Meta{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	updated, sleepMeta, err := s.Client.AdminUpdateSettingsWithHealthRefresh(reqCtx, req, memorySleep)
	if err != nil {
		return protocol.SystemSettingsDTO{}, SystemSettingsV25Meta{}, err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
		return updated, sleepMeta, nil
	}
	st := CloneSystemSettingsDTO(updated)
	sm := CloneSystemSettingsV25Meta(sleepMeta)
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
			return
		}
		s.AdminSettings.Set(&st)
		if sm.MemorySleep != nil || sm.MemorySleepStatus != nil {
			s.AdminMemorySleep.Set(&sm)
		}
	})
	return st, sm, nil
}
