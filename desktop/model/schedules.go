package model

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// --- V2.3 / V2.5-A Client Methods: Schedules, Scheduled Sends & System Settings ---

func (c *Client) ListSchedules(ctx context.Context, botID string, includeCompleted bool) (protocol.ListSchedulesResponse, error) {
	resp, _, err := c.ListSchedulesV25(ctx, botID, includeCompleted)
	return resp, err
}

func (c *Client) ListSchedulesV25(ctx context.Context, botID string, includeCompleted bool) (protocol.ListSchedulesResponse, map[string]ScheduleV25Meta, error) {
	q := url.Values{}
	if strings.TrimSpace(botID) != "" {
		q.Set("bot_id", strings.TrimSpace(botID))
	}
	if includeCompleted {
		q.Set("include_completed", "true")
	} else {
		q.Set("include_completed", "false")
	}
	path := "/v1/schedules"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var raw json.RawMessage
	err := c.doJSON(ctx, http.MethodGet, path, nil, true, &raw)
	if err != nil {
		return protocol.ListSchedulesResponse{}, nil, err
	}
	var out protocol.ListSchedulesResponse
	if len(raw) > 0 {
		if uErr := json.Unmarshal(raw, &out); uErr != nil {
			return protocol.ListSchedulesResponse{}, nil, fmt.Errorf("decode schedules: %w", uErr)
		}
	}
	meta := make(map[string]ScheduleV25Meta)
	var rawLists struct {
		Active    []json.RawMessage `json:"active"`
		Paused    []json.RawMessage `json:"paused"`
		Completed []json.RawMessage `json:"completed"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &rawLists) == nil {
		extract := func(items []json.RawMessage) {
			for _, item := range items {
				var idWrap struct {
					ID string `json:"id"`
				}
				var m ScheduleV25Meta
				if json.Unmarshal(item, &idWrap) == nil && idWrap.ID != "" && json.Unmarshal(item, &m) == nil {
					meta[idWrap.ID] = m
				}
			}
		}
		extract(rawLists.Active)
		extract(rawLists.Paused)
		extract(rawLists.Completed)
	}
	return normalizeSchedulesResponse(out), meta, nil
}

func (c *Client) CreateSchedule(ctx context.Context, req protocol.CreateScheduleRequest) (protocol.ScheduleDTO, error) {
	out, _, err := c.CreateScheduleV25(ctx, req, false)
	return out, err
}

func (c *Client) CreateScheduleV25(ctx context.Context, req protocol.CreateScheduleRequest, silentIfNoChange bool) (protocol.ScheduleDTO, ScheduleV25Meta, error) {
	if strings.TrimSpace(req.Timezone) == "" {
		req.Timezone = c.Timezone()
	}
	var payload any = req
	if silentIfNoChange {
		merged, mErr := mergeJSONFields(req, map[string]any{
			"silent_if_no_change": true,
		})
		if mErr != nil {
			return protocol.ScheduleDTO{}, ScheduleV25Meta{}, mErr
		}
		payload = merged
	}
	var raw json.RawMessage
	err := c.doJSON(ctx, http.MethodPost, "/v1/schedules", payload, true, &raw)
	if err != nil {
		return protocol.ScheduleDTO{}, ScheduleV25Meta{}, err
	}
	var out protocol.ScheduleDTO
	var meta ScheduleV25Meta
	if len(raw) > 0 {
		if uErr := json.Unmarshal(raw, &out); uErr != nil {
			return protocol.ScheduleDTO{}, ScheduleV25Meta{}, fmt.Errorf("decode created schedule: %w", uErr)
		}
		_ = json.Unmarshal(raw, &meta)
	}
	if silentIfNoChange && !meta.SilentIfNoChange {
		// Preserve requested flag if a mock/older server omits the field in echo.
		meta.SilentIfNoChange = true
	}
	return out, meta, nil
}

func (c *Client) UpdateSchedule(ctx context.Context, scheduleID string, req protocol.UpdateScheduleRequest) (protocol.ScheduleDTO, error) {
	out, _, err := c.UpdateScheduleV25(ctx, scheduleID, req, nil)
	return out, err
}

func (c *Client) UpdateScheduleV25(ctx context.Context, scheduleID string, req protocol.UpdateScheduleRequest, silentIfNoChange *bool) (protocol.ScheduleDTO, ScheduleV25Meta, error) {
	var payload any = req
	if silentIfNoChange != nil {
		merged, mErr := mergeJSONFields(req, map[string]any{
			"silent_if_no_change": *silentIfNoChange,
		})
		if mErr != nil {
			return protocol.ScheduleDTO{}, ScheduleV25Meta{}, mErr
		}
		payload = merged
	}
	var raw json.RawMessage
	path := "/v1/schedules/" + url.PathEscape(strings.TrimSpace(scheduleID))
	err := c.doJSON(ctx, http.MethodPatch, path, payload, true, &raw)
	if err != nil {
		return protocol.ScheduleDTO{}, ScheduleV25Meta{}, err
	}
	var out protocol.ScheduleDTO
	var meta ScheduleV25Meta
	if len(raw) > 0 {
		if uErr := json.Unmarshal(raw, &out); uErr != nil {
			return protocol.ScheduleDTO{}, ScheduleV25Meta{}, fmt.Errorf("decode updated schedule: %w", uErr)
		}
		_ = json.Unmarshal(raw, &meta)
	}
	return out, meta, nil
}

func (c *Client) DeleteSchedule(ctx context.Context, scheduleID string) error {
	path := "/v1/schedules/" + url.PathEscape(strings.TrimSpace(scheduleID))
	return c.doJSON(ctx, http.MethodDelete, path, nil, true, nil)
}

// --- V2.5-A Client Methods: Per-Bot One-Shot Scheduled Send ---

func (c *Client) GetScheduledSend(ctx context.Context, botID string) (*ScheduledSendDTO, error) {
	path := "/v1/bots/" + url.PathEscape(strings.TrimSpace(botID)) + "/scheduled-send"
	var out GetScheduledSendResponse
	if err := c.doJSON(ctx, http.MethodGet, path, nil, true, &out); err != nil {
		return nil, err
	}
	if out.ScheduledSend == nil || !out.ScheduledSend.IsActive() {
		return nil, nil
	}
	cp := CloneScheduledSendDTO(*out.ScheduledSend)
	return &cp, nil
}

func (c *Client) UpsertScheduledSend(ctx context.Context, botID string, req UpsertScheduledSendRequest) (ScheduledSendDTO, error) {
	path := "/v1/bots/" + url.PathEscape(strings.TrimSpace(botID)) + "/scheduled-send"
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodPut, path, req, true, &raw); err != nil {
		return ScheduledSendDTO{}, err
	}
	if len(raw) == 0 {
		return ScheduledSendDTO{}, nil
	}
	// Support both direct ScheduledSendDTO and {"scheduled_send": ScheduledSendDTO} envelope.
	var wrapped GetScheduledSendResponse
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.ScheduledSend != nil && wrapped.ScheduledSend.ID != "" {
		return CloneScheduledSendDTO(*wrapped.ScheduledSend), nil
	}
	var out ScheduledSendDTO
	if err := json.Unmarshal(raw, &out); err != nil {
		return ScheduledSendDTO{}, fmt.Errorf("decode scheduled send: %w", err)
	}
	return out, nil
}

func (c *Client) DeleteScheduledSend(ctx context.Context, botID string) error {
	path := "/v1/bots/" + url.PathEscape(strings.TrimSpace(botID)) + "/scheduled-send"
	return c.doJSON(ctx, http.MethodDelete, path, nil, true, nil)
}

func (c *Client) AdminGetSystemSettings(ctx context.Context) (protocol.SystemSettingsDTO, error) {
	var out protocol.SystemSettingsDTO
	err := c.doJSON(ctx, http.MethodGet, "/v1/admin/system-settings", nil, true, &out)
	return out, err
}

func (c *Client) AdminUpdateSystemSettings(ctx context.Context, req protocol.UpdateSystemSettingsRequest) (protocol.SystemSettingsDTO, error) {
	var out protocol.SystemSettingsDTO
	err := c.doJSON(ctx, http.MethodPut, "/v1/admin/system-settings", req, true, &out)
	return out, err
}

// --- Schedule State Helpers ---

func normalizeSchedulesResponse(resp protocol.ListSchedulesResponse) protocol.ListSchedulesResponse {
	out := protocol.ListSchedulesResponse{
		Active:    append([]protocol.ScheduleDTO{}, resp.Active...),
		Paused:    append([]protocol.ScheduleDTO{}, resp.Paused...),
		Completed: append([]protocol.ScheduleDTO{}, resp.Completed...),
	}
	sortSchedulesActivePaused(out.Active)
	sortSchedulesActivePaused(out.Paused)
	sortSchedulesCompleted(out.Completed)
	return out
}

func cloneScheduleDTO(sc protocol.ScheduleDTO) protocol.ScheduleDTO {
	cp := sc
	if sc.RunAt != nil {
		t := *sc.RunAt
		cp.RunAt = &t
	}
	if sc.NextRunAt != nil {
		t := *sc.NextRunAt
		cp.NextRunAt = &t
	}
	if sc.LastRunAt != nil {
		t := *sc.LastRunAt
		cp.LastRunAt = &t
	}
	if sc.DayOfMonth != nil {
		d := *sc.DayOfMonth
		cp.DayOfMonth = &d
	}
	if len(sc.Weekdays) > 0 {
		cp.Weekdays = append([]int(nil), sc.Weekdays...)
	}
	return cp
}

func cloneSchedulesResponse(resp protocol.ListSchedulesResponse) protocol.ListSchedulesResponse {
	out := protocol.ListSchedulesResponse{
		Active:    make([]protocol.ScheduleDTO, len(resp.Active)),
		Paused:    make([]protocol.ScheduleDTO, len(resp.Paused)),
		Completed: make([]protocol.ScheduleDTO, len(resp.Completed)),
	}
	for i, s := range resp.Active {
		out.Active[i] = cloneScheduleDTO(s)
	}
	for i, s := range resp.Paused {
		out.Paused[i] = cloneScheduleDTO(s)
	}
	for i, s := range resp.Completed {
		out.Completed[i] = cloneScheduleDTO(s)
	}
	return out
}

func sortSchedulesActivePaused(items []protocol.ScheduleDTO) {
	sort.SliceStable(items, func(i, j int) bool {
		ni, nj := items[i].NextRunAt, items[j].NextRunAt
		if ni != nil && nj != nil && !ni.Equal(*nj) {
			return ni.Before(*nj)
		}
		if (ni != nil) != (nj != nil) {
			return ni != nil
		}
		if !items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].CreatedAt.After(items[j].CreatedAt)
		}
		return items[i].ID < items[j].ID
	})
}

func sortSchedulesCompleted(items []protocol.ScheduleDTO) {
	sort.SliceStable(items, func(i, j int) bool {
		ti := items[i].UpdatedAt
		if items[i].LastRunAt != nil {
			ti = *items[i].LastRunAt
		}
		tj := items[j].UpdatedAt
		if items[j].LastRunAt != nil {
			tj = *items[j].LastRunAt
		}
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return items[i].ID < items[j].ID
	})
}

func (s *AppState) LocalTimezone() string {
	if s == nil {
		return DetectLocalTimezone()
	}
	if s.Client != nil {
		if tz := s.Client.Timezone(); tz != "" {
			return tz
		}
	}
	return DetectLocalTimezone()
}

func (s *AppState) SetLocalTimezone(tz string) {
	if s == nil || s.Client == nil {
		return
	}
	s.Client.SetTimezone(tz)
}

func (s *AppState) clearSchedulesCacheLocked() {
	s.cachedSchedules = protocol.ListSchedulesResponse{}
	s.cachedScheduleMeta = make(map[string]ScheduleV25Meta)
	s.cachedScheduledSends = make(map[string]ScheduledSendDTO)
	s.schedCacheGen++
}

func (s *AppState) currentSchedCacheGen() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.schedCacheGen
}

// IsReady reports whether the app is currently authenticated in GateReady (thread-safe, no off-UI signal reads).
func (s *AppState) IsReady() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	ready := s.cachedGate == GateReady && s.cachedUserID != ""
	s.mu.RUnlock()
	return ready
}

// HasCachedBot reports whether botID belongs to the active user's cached bots (thread-safe, no off-UI signal reads).
func (s *AppState) HasCachedBot(botID string) bool {
	if s == nil || strings.TrimSpace(botID) == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.deletedBots[botID] {
		return false
	}
	for _, b := range s.cachedBots {
		if b.ID == botID {
			return true
		}
	}
	return false
}

// CachedSchedules returns a safe copy of the user's cached schedules.
func (s *AppState) CachedSchedules() protocol.ListSchedulesResponse {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneSchedulesResponse(s.cachedSchedules)
}

// SetSchedules updates both the thread-safe schedules cache and reactive Schedules signal.
func (s *AppState) SetSchedules(resp protocol.ListSchedulesResponse) {
	s.mu.Lock()
	cp := cloneSchedulesResponse(resp)
	for i := range cp.Active {
		s.enrichScheduleBotMetaLocked(&cp.Active[i])
	}
	for i := range cp.Paused {
		s.enrichScheduleBotMetaLocked(&cp.Paused[i])
	}
	for i := range cp.Completed {
		s.enrichScheduleBotMetaLocked(&cp.Completed[i])
	}
	norm := normalizeSchedulesResponse(cp)
	s.cachedSchedules = cloneSchedulesResponse(norm)
	s.mu.Unlock()
	snap := cloneSchedulesResponse(norm)
	s.dispatch(func() {
		s.Schedules.Set(snap)
	})
}

// enrichScheduleBotMetaLocked fills BotName / BotAvatarIcon / BotAvatarColor from cachedBots when absent.
func (s *AppState) enrichScheduleBotMetaLocked(sc *protocol.ScheduleDTO) {
	if sc == nil || sc.BotID == "" {
		return
	}
	for _, b := range s.cachedBots {
		if b.ID == sc.BotID {
			if strings.TrimSpace(sc.BotName) == "" {
				sc.BotName = b.Name
			}
			if strings.TrimSpace(sc.BotAvatarIcon) == "" {
				sc.BotAvatarIcon = protocol.NormalizeBotAvatarIcon(b.AvatarIcon)
			}
			if strings.TrimSpace(sc.BotAvatarColor) == "" {
				sc.BotAvatarColor = protocol.NormalizeBotAvatarColor(b.AvatarColor)
			}
			return
		}
	}
}

func (s *AppState) isSchedGenCurrent(uid string, gen uint64) bool {
	s.mu.RLock()
	ok := s.schedCacheGen == gen && (uid == "" || s.cachedUserID == uid)
	s.mu.RUnlock()
	return ok
}

func (s *AppState) currentSchedGen() (string, uint64) {
	s.mu.RLock()
	uid := s.cachedUserID
	gen := s.schedCacheGen
	s.mu.RUnlock()
	return uid, gen
}

func (s *AppState) claimScheduledSendInFlight(botID string) (string, uint64, bool) {
	bid := strings.TrimSpace(botID)
	if bid == "" {
		return "", 0, false
	}
	s.mu.Lock()
	uid := s.cachedUserID
	gen := s.schedCacheGen
	if s.scheduledSendInFlight == nil {
		s.scheduledSendInFlight = make(map[string]bool)
	}
	if s.scheduledSendInFlight[bid] {
		s.mu.Unlock()
		return "", 0, false
	}
	s.scheduledSendInFlight[bid] = true
	busyCopy := copyBoolMap(s.scheduledSendInFlight)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isSchedGenCurrent(uid, gen) {
			return
		}
		if s.ScheduledSendBusyIDs != nil {
			s.ScheduledSendBusyIDs.Set(busyCopy)
		}
	})
	return uid, gen, true
}

func (s *AppState) releaseScheduledSendInFlight(uid string, gen uint64, botID string) {
	bid := strings.TrimSpace(botID)
	s.mu.Lock()
	if s.schedCacheGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return
	}
	delete(s.scheduledSendInFlight, bid)
	busyCopy := copyBoolMap(s.scheduledSendInFlight)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isSchedGenCurrent(uid, gen) {
			return
		}
		if s.ScheduledSendBusyIDs != nil {
			s.ScheduledSendBusyIDs.Set(busyCopy)
		}
	})
}

// LoadSchedules fetches all schedules (active, paused, completed) for the current user
// so switching between "当前助手" and "全部助手" in the Inspector is instantaneous (0ms).
func (s *AppState) LoadSchedules(ctx context.Context) (protocol.ListSchedulesResponse, error) {
	uid, gen := s.currentSchedGen()
	if uid == "" || s.Client == nil {
		return protocol.ListSchedulesResponse{}, nil
	}

	s.dispatch(func() {
		if !s.isSchedGenCurrent(uid, gen) {
			return
		}
		s.SchedulesLoading.Set(true)
	})
	resp, meta, err := s.Client.ListSchedulesV25(ctx, "", true)
	if err != nil {
		if s.isSchedGenCurrent(uid, gen) {
			s.dispatch(func() {
				if !s.isSchedGenCurrent(uid, gen) {
					return
				}
				s.SchedulesLoading.Set(false)
				s.SchedulesError.Set(err.Error())
			})
		}
		return protocol.ListSchedulesResponse{}, err
	}

	// Guard against stale response after logout / account switch.
	s.mu.Lock()
	if s.cachedUserID != uid || s.schedCacheGen != gen {
		s.mu.Unlock()
		return protocol.ListSchedulesResponse{}, nil
	}
	for i := range resp.Active {
		s.enrichScheduleBotMetaLocked(&resp.Active[i])
	}
	for i := range resp.Paused {
		s.enrichScheduleBotMetaLocked(&resp.Paused[i])
	}
	for i := range resp.Completed {
		s.enrichScheduleBotMetaLocked(&resp.Completed[i])
	}
	norm := normalizeSchedulesResponse(resp)
	s.cachedSchedules = cloneSchedulesResponse(norm)
	s.cachedScheduleMeta = CloneScheduleMetaMap(meta)
	metaSnap := CloneScheduleMetaMap(meta)
	s.mu.Unlock()

	if s.Store != nil && s.isSchedGenCurrent(uid, gen) {
		_ = s.Store.ReplaceSchedulesWithMeta(uid, norm, metaSnap)
	}
	snap := cloneSchedulesResponse(norm)
	s.dispatch(func() {
		if !s.isSchedGenCurrent(uid, gen) {
			return
		}
		s.Schedules.Set(snap)
		s.ScheduleMeta.Set(metaSnap)
		s.SchedulesLoading.Set(false)
		s.SchedulesError.Set("")
	})
	return snap, nil
}

func (s *AppState) CreateSchedule(ctx context.Context, req protocol.CreateScheduleRequest) (protocol.ScheduleDTO, error) {
	return s.CreateScheduleWithSilent(ctx, req, false)
}

func (s *AppState) CreateScheduleWithSilent(ctx context.Context, req protocol.CreateScheduleRequest, silentIfNoChange bool) (protocol.ScheduleDTO, error) {
	uid, gen := s.currentSchedGen()
	if strings.TrimSpace(req.Timezone) == "" {
		req.Timezone = s.LocalTimezone()
	}
	created, meta, err := s.Client.CreateScheduleV25(ctx, req, silentIfNoChange)
	if err != nil {
		return protocol.ScheduleDTO{}, err
	}
	if !s.isSchedGenCurrent(uid, gen) {
		return created, nil
	}
	s.upsertScheduleLocalWithMetaForGen(uid, gen, created, &meta)
	return created, nil
}

func (s *AppState) UpdateSchedule(ctx context.Context, scheduleID string, req protocol.UpdateScheduleRequest) (protocol.ScheduleDTO, error) {
	return s.UpdateScheduleWithSilent(ctx, scheduleID, req, nil)
}

func (s *AppState) UpdateScheduleWithSilent(ctx context.Context, scheduleID string, req protocol.UpdateScheduleRequest, silentIfNoChange *bool) (protocol.ScheduleDTO, error) {
	uid, gen := s.currentSchedGen()
	updated, meta, err := s.Client.UpdateScheduleV25(ctx, scheduleID, req, silentIfNoChange)
	if err != nil {
		return protocol.ScheduleDTO{}, err
	}
	if !s.isSchedGenCurrent(uid, gen) {
		return updated, nil
	}
	if silentIfNoChange != nil {
		meta.SilentIfNoChange = *silentIfNoChange
	} else {
		// Preserve prior cached silent_if_no_change when server payload omits V25 meta on partial update (e.g. status toggle).
		prev := s.ScheduleMetaFor(scheduleID)
		if !meta.SilentIfNoChange && prev.SilentIfNoChange {
			meta.SilentIfNoChange = prev.SilentIfNoChange
		}
		if meta.LastCheckStatus == "" && prev.LastCheckStatus != "" {
			meta.LastCheckStatus = prev.LastCheckStatus
		}
		if meta.LastCheckedAt == nil && prev.LastCheckedAt != nil {
			t := *prev.LastCheckedAt
			meta.LastCheckedAt = &t
		}
	}
	s.upsertScheduleLocalWithMetaForGen(uid, gen, updated, &meta)
	return updated, nil
}

func (s *AppState) ScheduleMetaFor(scheduleID string) ScheduleV25Meta {
	if s == nil || strings.TrimSpace(scheduleID) == "" {
		return ScheduleV25Meta{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cachedScheduleMeta == nil {
		return ScheduleV25Meta{}
	}
	return CloneScheduleV25Meta(s.cachedScheduleMeta[scheduleID])
}

func (s *AppState) ToggleScheduleEnabled(ctx context.Context, sc protocol.ScheduleDTO, enabled bool) (protocol.ScheduleDTO, error) {
	nextStatus := protocol.ScheduleStatusPaused
	if enabled {
		nextStatus = protocol.ScheduleStatusActive
	}
	return s.UpdateSchedule(ctx, sc.ID, protocol.UpdateScheduleRequest{
		Status: &nextStatus,
	})
}

func (s *AppState) DeleteSchedule(ctx context.Context, scheduleID string) error {
	uid, gen := s.currentSchedGen()
	if err := s.Client.DeleteSchedule(ctx, scheduleID); err != nil {
		return err
	}
	if !s.isSchedGenCurrent(uid, gen) {
		return nil
	}
	s.removeScheduleLocalForGen(uid, gen, scheduleID)
	return nil
}

// UpsertScheduleLocal merges a schedule create/update/SSE event into memory cache, SQLite, and reactive UI signal.
func (s *AppState) UpsertScheduleLocal(sc protocol.ScheduleDTO) {
	s.UpsertScheduleLocalWithMeta(sc, nil)
}

// UpsertScheduleLocalWithMeta merges a schedule and its optional V2.5-A metadata into cache, SQLite, and UI signals.
func (s *AppState) UpsertScheduleLocalWithMeta(sc protocol.ScheduleDTO, meta *ScheduleV25Meta) {
	uid, gen := s.currentSchedGen()
	s.upsertScheduleLocalWithMetaForGen(uid, gen, sc, meta)
}

func (s *AppState) upsertScheduleLocalWithMetaForGen(uid string, gen uint64, sc protocol.ScheduleDTO, meta *ScheduleV25Meta) {
	if strings.TrimSpace(sc.ID) == "" {
		return
	}
	if sc.Status == protocol.ScheduleStatusDeleted {
		s.removeScheduleLocalForGen(uid, gen, sc.ID)
		return
	}
	if uid != "" && sc.UserID != "" && sc.UserID != uid {
		return
	}

	s.mu.Lock()
	if s.schedCacheGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return
	}
	if s.deletedBots[sc.BotID] {
		s.mu.Unlock()
		return
	}
	cp := cloneScheduleDTO(sc)
	s.enrichScheduleBotMetaLocked(&cp)

	filterOut := func(list []protocol.ScheduleDTO, id string) []protocol.ScheduleDTO {
		out := make([]protocol.ScheduleDTO, 0, len(list))
		for _, item := range list {
			if item.ID != id {
				out = append(out, item)
			}
		}
		return out
	}

	next := protocol.ListSchedulesResponse{
		Active:    filterOut(s.cachedSchedules.Active, cp.ID),
		Paused:    filterOut(s.cachedSchedules.Paused, cp.ID),
		Completed: filterOut(s.cachedSchedules.Completed, cp.ID),
	}
	switch cp.Status {
	case protocol.ScheduleStatusActive:
		next.Active = append(next.Active, cp)
	case protocol.ScheduleStatusPaused:
		next.Paused = append(next.Paused, cp)
	case protocol.ScheduleStatusCompleted:
		next.Completed = append(next.Completed, cp)
	}
	next = normalizeSchedulesResponse(next)
	s.cachedSchedules = cloneSchedulesResponse(next)
	if s.cachedScheduleMeta == nil {
		s.cachedScheduleMeta = make(map[string]ScheduleV25Meta)
	}
	var resolvedMeta ScheduleV25Meta
	if meta != nil {
		resolvedMeta = CloneScheduleV25Meta(*meta)
		s.cachedScheduleMeta[cp.ID] = resolvedMeta
	} else {
		resolvedMeta = CloneScheduleV25Meta(s.cachedScheduleMeta[cp.ID])
	}
	metaSnap := CloneScheduleMetaMap(s.cachedScheduleMeta)
	s.mu.Unlock()

	if uid != "" && s.Store != nil && s.isSchedGenCurrent(uid, gen) {
		if meta != nil {
			_ = s.Store.UpsertScheduleWithMeta(uid, cp, resolvedMeta)
		} else {
			_ = s.Store.UpsertSchedule(uid, cp)
		}
	}
	snap := cloneSchedulesResponse(next)
	s.dispatch(func() {
		if !s.isSchedGenCurrent(uid, gen) {
			return
		}
		s.Schedules.Set(snap)
		s.ScheduleMeta.Set(metaSnap)
	})
}

// RemoveScheduleLocal deletes a schedule from memory cache, SQLite, and reactive UI signal.
func (s *AppState) RemoveScheduleLocal(scheduleID string) {
	uid, gen := s.currentSchedGen()
	s.removeScheduleLocalForGen(uid, gen, scheduleID)
}

func (s *AppState) removeScheduleLocalForGen(uid string, gen uint64, scheduleID string) {
	id := strings.TrimSpace(scheduleID)
	if id == "" {
		return
	}

	s.mu.Lock()
	if s.schedCacheGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return
	}
	filterOut := func(list []protocol.ScheduleDTO) []protocol.ScheduleDTO {
		out := make([]protocol.ScheduleDTO, 0, len(list))
		for _, item := range list {
			if item.ID != id {
				out = append(out, item)
			}
		}
		return out
	}
	next := protocol.ListSchedulesResponse{
		Active:    filterOut(s.cachedSchedules.Active),
		Paused:    filterOut(s.cachedSchedules.Paused),
		Completed: filterOut(s.cachedSchedules.Completed),
	}
	s.cachedSchedules = cloneSchedulesResponse(next)
	delete(s.cachedScheduleMeta, id)
	metaSnap := CloneScheduleMetaMap(s.cachedScheduleMeta)
	s.mu.Unlock()

	if uid != "" && s.Store != nil && s.isSchedGenCurrent(uid, gen) {
		_ = s.Store.DeleteSchedule(uid, id)
	}
	snap := cloneSchedulesResponse(next)
	s.dispatch(func() {
		if !s.isSchedGenCurrent(uid, gen) {
			return
		}
		s.Schedules.Set(snap)
		s.ScheduleMeta.Set(metaSnap)
	})
}

func (s *AppState) removeBotSchedulesLocked(botID string) protocol.ListSchedulesResponse {
	removedIDs := make(map[string]bool)
	filterOut := func(list []protocol.ScheduleDTO) []protocol.ScheduleDTO {
		out := make([]protocol.ScheduleDTO, 0, len(list))
		for _, item := range list {
			if item.BotID != botID {
				out = append(out, item)
			} else {
				removedIDs[item.ID] = true
			}
		}
		return out
	}
	next := protocol.ListSchedulesResponse{
		Active:    filterOut(s.cachedSchedules.Active),
		Paused:    filterOut(s.cachedSchedules.Paused),
		Completed: filterOut(s.cachedSchedules.Completed),
	}
	s.cachedSchedules = cloneSchedulesResponse(next)
	for id := range removedIDs {
		delete(s.cachedScheduleMeta, id)
	}
	delete(s.cachedScheduledSends, botID)
	return cloneSchedulesResponse(next)
}

// --- V2.5-A Per-Bot Scheduled Send State & Actions ---

func (s *AppState) ScheduledSendForBot(botID string) *ScheduledSendDTO {
	if s == nil || strings.TrimSpace(botID) == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if item, ok := s.cachedScheduledSends[botID]; ok && item.IsActive() {
		cp := CloneScheduledSendDTO(item)
		return &cp
	}
	return nil
}

func (s *AppState) ReplaceScheduledSendsLocal(items []ScheduledSendDTO) {
	uid := s.currentUserID()
	next := make(map[string]ScheduledSendDTO, len(items))
	for _, it := range items {
		if it.IsActive() {
			next[it.BotID] = CloneScheduledSendDTO(it)
		}
	}
	s.mu.Lock()
	s.cachedScheduledSends = CloneScheduledSendMap(next)
	s.mu.Unlock()
	if uid != "" && s.Store != nil {
		_ = s.Store.ReplaceScheduledSends(uid, items)
	}
	snap := CloneScheduledSendMap(next)
	s.dispatch(func() {
		s.BotScheduledSends.Set(snap)
	})
}

func (s *AppState) SetScheduledSendLocal(botID string, item *ScheduledSendDTO) {
	uid, gen := s.currentSchedGen()
	s.setScheduledSendLocalForGen(uid, gen, botID, item)
}

func (s *AppState) setScheduledSendLocalForGen(uid string, gen uint64, botID string, item *ScheduledSendDTO) {
	bid := strings.TrimSpace(botID)
	if bid == "" && item != nil {
		bid = strings.TrimSpace(item.BotID)
	}
	if bid == "" {
		return
	}
	s.mu.Lock()
	if s.schedCacheGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return
	}
	if s.cachedScheduledSends == nil {
		s.cachedScheduledSends = make(map[string]ScheduledSendDTO)
	}
	if item == nil || !item.IsActive() {
		delete(s.cachedScheduledSends, bid)
	} else {
		cp := CloneScheduledSendDTO(*item)
		if cp.BotID == "" {
			cp.BotID = bid
		}
		s.cachedScheduledSends[bid] = cp
	}
	snap := CloneScheduledSendMap(s.cachedScheduledSends)
	s.mu.Unlock()

	if uid != "" && s.Store != nil && s.isSchedGenCurrent(uid, gen) {
		if item == nil || !item.IsActive() {
			_ = s.Store.DeleteScheduledSend(uid, bid)
		} else {
			_ = s.Store.UpsertScheduledSend(uid, *item)
		}
	}
	s.dispatch(func() {
		if !s.isSchedGenCurrent(uid, gen) {
			return
		}
		s.BotScheduledSends.Set(snap)
	})
}

func (s *AppState) LoadScheduledSend(ctx context.Context, botID string) (*ScheduledSendDTO, error) {
	if s.Client == nil || strings.TrimSpace(botID) == "" {
		return nil, nil
	}
	uid, gen := s.currentSchedGen()
	item, err := s.Client.GetScheduledSend(ctx, botID)
	if err != nil {
		return nil, err
	}
	if !s.isSchedGenCurrent(uid, gen) {
		return nil, nil
	}
	s.setScheduledSendLocalForGen(uid, gen, botID, item)
	return item, nil
}

func (s *AppState) UpsertScheduledSend(ctx context.Context, botID string, req UpsertScheduledSendRequest) (ScheduledSendDTO, error) {
	if s.isOffline() {
		return ScheduledSendDTO{}, fmt.Errorf("%s", T("sched.autosend_offline"))
	}
	uid, gen, ok := s.claimScheduledSendInFlight(botID)
	if !ok {
		return ScheduledSendDTO{}, nil
	}
	defer s.releaseScheduledSendInFlight(uid, gen, botID)

	if strings.TrimSpace(req.Content) == "" {
		req.Content = T("sched.autosend_default_msg")
	}
	if strings.TrimSpace(req.Source) == "" {
		req.Source = "rate_limit_resume"
	}
	created, err := s.Client.UpsertScheduledSend(ctx, botID, req)
	if err != nil {
		if s.isSchedGenCurrent(uid, gen) {
			s.toast(T("sched.autosend_set_fail"), LocalizeError(s.ResolvedLang.Peek(), err), "error")
		}
		return ScheduledSendDTO{}, err
	}
	if !s.isSchedGenCurrent(uid, gen) {
		return created, nil
	}
	if created.BotID == "" {
		created.BotID = botID
	}
	if created.Status == "" {
		created.Status = ScheduledSendStatusPending
	}
	s.setScheduledSendLocalForGen(uid, gen, botID, &created)
	// Clear rate-limit resume pills for this bot now that a scheduled send is active.
	s.mu.Lock()
	if s.schedCacheGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return created, nil
	}
	rlChanged := false
	for msgID, info := range s.cachedRateLimitFails {
		if info.BotID == botID {
			delete(s.cachedRateLimitFails, msgID)
			rlChanged = true
		}
	}
	var rlSnap map[string]RateLimitFailureInfo
	if rlChanged {
		rlSnap = CloneRateLimitFailureMap(s.cachedRateLimitFails)
	}
	s.mu.Unlock()
	if rlChanged {
		s.dispatch(func() {
			if !s.isSchedGenCurrent(uid, gen) {
				return
			}
			s.RateLimitFailures.Set(rlSnap)
		})
	}
	if s.isSchedGenCurrent(uid, gen) {
		s.toast(T("sched.autosend_set_ok"), FormatScheduledSendStripText(created, LoadLocationOrLocal(s.LocalTimezone()), time.Now()), "info")
	}
	return created, nil
}

func (s *AppState) CancelScheduledSend(ctx context.Context, botID string) error {
	if s.isOffline() {
		return fmt.Errorf("%s", T("sched.autosend_cancel_offline"))
	}
	uid, gen, ok := s.claimScheduledSendInFlight(botID)
	if !ok {
		return nil
	}
	defer s.releaseScheduledSendInFlight(uid, gen, botID)

	if err := s.Client.DeleteScheduledSend(ctx, botID); err != nil {
		if s.isSchedGenCurrent(uid, gen) {
			s.toast(T("sched.autosend_cancel_fail"), LocalizeError(s.ResolvedLang.Peek(), err), "error")
		}
		return err
	}
	if !s.isSchedGenCurrent(uid, gen) {
		return nil
	}
	s.setScheduledSendLocalForGen(uid, gen, botID, nil)
	if s.isSchedGenCurrent(uid, gen) {
		s.toast(T("sched.autosend_cancel_ok"), "", "info")
	}
	return nil
}

// SetHighlightedApproval marks an approval card as the active notification-click target
// for both the main window and any standalone window viewing botID, and highlights its message seq if cached.
func (s *AppState) SetHighlightedApproval(botID, approvalID string) {
	bid := strings.TrimSpace(botID)
	aid := strings.TrimSpace(approvalID)
	if aid == "" {
		return
	}

	var matchedSeq int64
	s.mu.RLock()
	bs := s.botStates[bid]
	for _, m := range s.cachedBotMessages[bid] {
		for _, ap := range m.Approvals {
			if ap.ID == aid {
				matchedSeq = m.Seq
				break
			}
		}
		if matchedSeq > 0 {
			break
		}
	}
	if matchedSeq == 0 && s.cachedMessagesBotID == bid {
		for _, m := range s.cachedMessages {
			for _, ap := range m.Approvals {
				if ap.ID == aid {
					matchedSeq = m.Seq
					break
				}
			}
			if matchedSeq > 0 {
				break
			}
		}
	}
	s.mu.RUnlock()

	s.dispatch(func() {
		s.HighlightedApprovalID.Set(aid)
		if bs != nil && bs.HighlightedApprovalID != nil {
			bs.HighlightedApprovalID.Set(aid)
		}
		if matchedSeq > 0 {
			if bs != nil && bs.HighlightedSeq != nil {
				bs.HighlightedSeq.Set(matchedSeq)
			}
			if s.SelectedBotID.Peek() == bid {
				s.HighlightedSeq.Set(matchedSeq)
			}
		}
	})
}

// ClearHighlightedApproval clears the active approval highlight across windows.
func (s *AppState) ClearHighlightedApproval() {
	s.mu.RLock()
	states := make([]*BotChatState, 0, len(s.botStates))
	for _, bs := range s.botStates {
		states = append(states, bs)
	}
	s.mu.RUnlock()
	s.dispatch(func() {
		s.HighlightedApprovalID.Set("")
		for _, bs := range states {
			if bs != nil && bs.HighlightedApprovalID != nil {
				bs.HighlightedApprovalID.Set("")
			}
		}
	})
}

// --- Zero-Cron Human-Readable Schedule Formatting & Preview Helpers ---

func weekdayShortLabel(d int) string {
	switch d {
	case 1:
		return T("sched.weekday.1")
	case 2:
		return T("sched.weekday.2")
	case 3:
		return T("sched.weekday.3")
	case 4:
		return T("sched.weekday.4")
	case 5:
		return T("sched.weekday.5")
	case 6:
		return T("sched.weekday.6")
	case 7:
		return T("sched.weekday.7")
	default:
		return ""
	}
}

// ScheduleFrequencySummary formats a schedule's recurrence in localized natural language (ZERO Cron syntax).
func ScheduleFrequencySummary(sc protocol.ScheduleDTO) string {
	loc := LoadLocationOrLocal(sc.Timezone)
	hhmm := strings.TrimSpace(sc.TimeOfDay)

	switch sc.Kind {
	case protocol.ScheduleKindOnce:
		if sc.RunAt != nil && !sc.RunAt.IsZero() {
			local := sc.RunAt.In(loc)
			return Tf("sched.once_with_dt", local.Format("2006-01-02 15:04"))
		}
		if hhmm != "" {
			return Tf("sched.once_with_dt", hhmm)
		}
		return T("sched.once_label")
	case protocol.ScheduleKindDaily:
		return strings.TrimSpace(Tf("sched.daily", hhmm))
	case protocol.ScheduleKindWeekdays:
		return strings.TrimSpace(Tf("sched.weekdays", hhmm))
	case protocol.ScheduleKindWeekly:
		days := append([]int(nil), sc.Weekdays...)
		sort.Ints(days)
		labels := make([]string, 0, len(days))
		for _, d := range days {
			if l := weekdayShortLabel(d); l != "" {
				labels = append(labels, l)
			}
		}
		if len(labels) == 0 {
			return strings.TrimSpace(Tf("sched.weekly_plain", hhmm))
		}
		return strings.TrimSpace(Tf("sched.weekly_days", strings.Join(labels, T("sched.weekday_sep")), hhmm))
	case protocol.ScheduleKindMonthly:
		if sc.LastDayOfMonth {
			return strings.TrimSpace(Tf("sched.monthly_last_day", hhmm))
		}
		if sc.DayOfMonth != nil && *sc.DayOfMonth >= 1 && *sc.DayOfMonth <= 31 {
			return strings.TrimSpace(Tf("sched.monthly_day", *sc.DayOfMonth, hhmm))
		}
		return strings.TrimSpace(Tf("sched.monthly_plain", hhmm))
	default:
		return hhmm
	}
}

// FormatLocalTriggerTime formats a trigger timestamp relative to now in localized natural language.
func FormatLocalTriggerTime(t time.Time, loc *time.Location, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	if loc == nil {
		loc = time.Local
	}
	lt := t.In(loc)
	ln := now.In(loc)
	if lt.Year() == ln.Year() && lt.YearDay() == ln.YearDay() {
		return Tf("sched.today_time", lt.Format("15:04"))
	}
	tomorrow := ln.AddDate(0, 0, 1)
	if lt.Year() == tomorrow.Year() && lt.YearDay() == tomorrow.YearDay() {
		return Tf("sched.tomorrow_time", lt.Format("15:04"))
	}
	yesterday := ln.AddDate(0, 0, -1)
	if lt.Year() == yesterday.Year() && lt.YearDay() == yesterday.YearDay() {
		return Tf("sched.yesterday_time", lt.Format("15:04"))
	}
	if lt.Year() == ln.Year() {
		return lt.Format("01-02 15:04")
	}
	return lt.Format("2006-01-02 15:04")
}

// ParseHHMM validates a 24-hour "HH:MM" string.
func ParseHHMM(raw string) (hour, minute int, err error) {
	trimmed := strings.TrimSpace(raw)
	parts := strings.Split(trimmed, ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("%s", T("sched.err_time_format"))
	}
	h, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil || h < 0 || h > 23 {
		return 0, 0, fmt.Errorf("%s", T("sched.err_hour_range"))
	}
	m, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("%s", T("sched.err_minute_range"))
	}
	return h, m, nil
}

// ComputeScheduleNextRunPreview computes the first/next local trigger time for the UI create/edit modal preview.
func ComputeScheduleNextRunPreview(
	kind protocol.ScheduleKind,
	dateStr string,
	timeOfDay string,
	weekdays []int,
	dayOfMonth int,
	lastDayOfMonth bool,
	tzName string,
	now time.Time,
) (time.Time, error) {
	loc := LoadLocationOrLocal(tzName)
	nowLocal := now.In(loc)
	hour, minute, err := ParseHHMM(timeOfDay)
	if err != nil {
		return time.Time{}, err
	}

	switch kind {
	case protocol.ScheduleKindOnce:
		dStr := strings.TrimSpace(dateStr)
		parsedDate, err := time.ParseInLocation("2006-01-02", dStr, loc)
		if err != nil {
			return time.Time{}, fmt.Errorf("%s", T("sched.err_date_format"))
		}
		target := time.Date(parsedDate.Year(), parsedDate.Month(), parsedDate.Day(), hour, minute, 0, 0, loc)
		if !target.After(nowLocal) {
			return time.Time{}, fmt.Errorf("%s", T("sched.err_once_future"))
		}
		return target, nil

	case protocol.ScheduleKindDaily:
		cand := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), hour, minute, 0, 0, loc)
		if !cand.After(nowLocal) {
			cand = cand.AddDate(0, 0, 1)
		}
		return cand, nil

	case protocol.ScheduleKindWeekdays:
		for offset := 0; offset <= 7; offset++ {
			day := nowLocal.AddDate(0, 0, offset)
			wd := day.Weekday()
			if wd == time.Saturday || wd == time.Sunday {
				continue
			}
			cand := time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, loc)
			if cand.After(nowLocal) {
				return cand, nil
			}
		}
		return time.Time{}, fmt.Errorf("%s", T("sched.err_calc_weekdays"))

	case protocol.ScheduleKindWeekly:
		if len(weekdays) == 0 {
			return time.Time{}, fmt.Errorf("%s", T("sched.err_pick_weekday"))
		}
		allowed := make(map[int]bool, len(weekdays))
		for _, d := range weekdays {
			if d >= 1 && d <= 7 {
				allowed[d] = true
			}
		}
		if len(allowed) == 0 {
			return time.Time{}, fmt.Errorf("%s", T("sched.err_pick_weekday"))
		}
		for offset := 0; offset <= 7; offset++ {
			day := nowLocal.AddDate(0, 0, offset)
			iso := int(day.Weekday())
			if iso == 0 {
				iso = 7
			}
			if !allowed[iso] {
				continue
			}
			cand := time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, loc)
			if cand.After(nowLocal) {
				return cand, nil
			}
		}
		return time.Time{}, fmt.Errorf("%s", T("sched.err_calc_weekly"))

	case protocol.ScheduleKindMonthly:
		if !lastDayOfMonth && (dayOfMonth < 1 || dayOfMonth > 31) {
			return time.Time{}, fmt.Errorf("%s", T("sched.err_month_day_range"))
		}
		for monthOffset := 0; monthOffset <= 12; monthOffset++ {
			firstOfMonth := time.Date(nowLocal.Year(), nowLocal.Month()+time.Month(monthOffset), 1, 0, 0, 0, 0, loc)
			lastDay := firstOfMonth.AddDate(0, 1, -1).Day()
			targetDay := dayOfMonth
			if lastDayOfMonth || targetDay > lastDay {
				targetDay = lastDay
			}
			cand := time.Date(firstOfMonth.Year(), firstOfMonth.Month(), targetDay, hour, minute, 0, 0, loc)
			if cand.After(nowLocal) {
				return cand, nil
			}
		}
		return time.Time{}, fmt.Errorf("%s", T("sched.err_calc_monthly"))

	default:
		return time.Time{}, fmt.Errorf("%s", T("sched.err_unsupported_kind"))
	}
}

var scheduleInternalNoteKeys = map[string]string{
	"late_noticed_after_downtime":    "sched.reason.late_noticed",
	"missed_over_24h":                "sched.reason.missed_24h",
	"missed_catchup_window":          "sched.reason.missed_catchup",
	"interrupted_by_shutdown":        "sched.reason.shutdown",
	"recovered_orphan_once_schedule": "sched.reason.orphan_once",
	"bot busy, backing off":          "sched.reason.bot_busy",
	"schedule deleted":               "sched.reason.schedule_deleted",
	"user not active":                "sched.reason.user_inactive",
	"bot deleted":                    "sched.reason.bot_deleted",
}

// FormatScheduleNote converts internal schedule status/error codes into localized natural copy
// and guarantees raw underscore-delimited internal error codes are never exposed in the UI.
func FormatScheduleNote(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if key, ok := scheduleInternalNoteKeys[strings.ToLower(s)]; ok {
		return T(key)
	}
	// Detect raw ASCII internal snake_case / UPPER_SNAKE error codes (e.g., "foo_bar_baz", "ERR_INTERNAL").
	hasNonASCII := false
	hasUnderscore := false
	for _, r := range s {
		if r > 0x7f {
			hasNonASCII = true
			break
		}
		if r == '_' {
			hasUnderscore = true
		}
	}
	if !hasNonASCII && hasUnderscore {
		return T("sched.reason.default")
	}
	return s
}
