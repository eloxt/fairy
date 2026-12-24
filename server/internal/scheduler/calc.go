package scheduler

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// MinimumRecurrenceInterval enforces the anti-spam/cost-control floor: recurring schedules cannot fire more often than once per hour.
	MinimumRecurrenceInterval = time.Hour
)

// RecurrenceSpec defines a normalized zero-Cron schedule recurrence specification.
type RecurrenceSpec struct {
	Kind           protocol.ScheduleKind
	RunAt          *time.Time
	TimeOfDay      string
	Weekdays       []int // ISO 1=Mon..7=Sun, sorted & deduplicated
	DayOfMonth     *int  // 1..31 when !LastDayOfMonth
	LastDayOfMonth bool
	Timezone       string // Valid IANA timezone name (e.g., "Asia/Shanghai", "UTC")
}

// LoadTimezone validates an IANA timezone name strictly using embedded tzdata.
// Empty or "Local" or unknown names are rejected with HTTP 400 ERR_VALIDATION.
func LoadTimezone(tz string) (*time.Location, string, error) {
	trimmed := strings.TrimSpace(tz)
	if trimmed == "" {
		return nil, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "timezone is required and must be a valid IANA timezone")
	}
	if strings.EqualFold(trimmed, "local") {
		return nil, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid IANA timezone: Local is not allowed")
	}
	loc, err := time.LoadLocation(trimmed)
	if err != nil {
		return nil, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("invalid IANA timezone %q", trimmed))
	}
	return loc, trimmed, nil
}

// ResolveOptionalTimezone validates a requested timezone, falling back to headerTZ, then "UTC".
func ResolveOptionalTimezone(requestedTZ, headerTZ string) (*time.Location, string, error) {
	if strings.TrimSpace(requestedTZ) != "" {
		return LoadTimezone(requestedTZ)
	}
	if strings.TrimSpace(headerTZ) != "" {
		return LoadTimezone(headerTZ)
	}
	return time.UTC, "UTC", nil
}

// ParseTimeOfDay parses a strict 24-hour "HH:MM" wall clock time.
func ParseTimeOfDay(raw string) (hour, minute int, normalized string, err error) {
	s := strings.TrimSpace(raw)
	parts := strings.Split(s, ":")
	if len(parts) != 2 || len(parts[0]) == 0 || len(parts[1]) != 2 || len(parts[0]) > 2 {
		return 0, 0, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "time_of_day must be in HH:MM 24-hour format (e.g. 08:30)")
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "time_of_day must be between 00:00 and 23:59")
	}
	return h, m, fmt.Sprintf("%02d:%02d", h, m), nil
}

// ValidateMinimumInterval enforces that any recurring cadence is at least 1 hour.
func ValidateMinimumInterval(interval time.Duration) error {
	if interval < MinimumRecurrenceInterval {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "周期任务的触发间隔最短为 1 小时，不支持分钟级高频定时")
	}
	return nil
}

// NormalizeAndValidateSpec validates a zero-Cron RecurrenceSpec and normalizes its fields.
func NormalizeAndValidateSpec(spec RecurrenceSpec) (RecurrenceSpec, *time.Location, error) {
	if !spec.Kind.IsValid() {
		return RecurrenceSpec{}, nil, httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrValidation,
			"不支持的提醒频率类型，仅支持 once / daily / weekdays / weekly / monthly（不支持 Cron 或低于 1 小时的高频定时）",
		)
	}
	loc, tz, err := LoadTimezone(spec.Timezone)
	if err != nil {
		return RecurrenceSpec{}, nil, err
	}
	out := RecurrenceSpec{
		Kind:     spec.Kind,
		Timezone: tz,
	}

	switch spec.Kind {
	case protocol.ScheduleKindOnce:
		if spec.RunAt == nil || spec.RunAt.IsZero() {
			return RecurrenceSpec{}, nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "run_at is required for once schedules")
		}
		t := spec.RunAt.UTC()
		out.RunAt = &t
		return out, loc, nil

	case protocol.ScheduleKindDaily, protocol.ScheduleKindWeekdays:
		_, _, norm, err := ParseTimeOfDay(spec.TimeOfDay)
		if err != nil {
			return RecurrenceSpec{}, nil, err
		}
		out.TimeOfDay = norm
		return out, loc, nil

	case protocol.ScheduleKindWeekly:
		_, _, norm, err := ParseTimeOfDay(spec.TimeOfDay)
		if err != nil {
			return RecurrenceSpec{}, nil, err
		}
		if len(spec.Weekdays) == 0 {
			return RecurrenceSpec{}, nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "weekdays (1=Mon..7=Sun) is required for weekly schedules")
		}
		seen := make(map[int]struct{}, len(spec.Weekdays))
		days := make([]int, 0, len(spec.Weekdays))
		for _, d := range spec.Weekdays {
			if d < 1 || d > 7 {
				return RecurrenceSpec{}, nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "weekdays values must be between 1 (Monday) and 7 (Sunday)")
			}
			if _, dup := seen[d]; !dup {
				seen[d] = struct{}{}
				days = append(days, d)
			}
		}
		sort.Ints(days)
		out.TimeOfDay = norm
		out.Weekdays = days
		return out, loc, nil

	case protocol.ScheduleKindMonthly:
		_, _, norm, err := ParseTimeOfDay(spec.TimeOfDay)
		if err != nil {
			return RecurrenceSpec{}, nil, err
		}
		out.TimeOfDay = norm
		// Support day_of_month == -1 as explicit alias for last_day_of_month.
		if spec.LastDayOfMonth || (spec.DayOfMonth != nil && *spec.DayOfMonth == -1) {
			out.LastDayOfMonth = true
			out.DayOfMonth = nil
			return out, loc, nil
		}
		if spec.DayOfMonth == nil || *spec.DayOfMonth < 1 || *spec.DayOfMonth > 31 {
			return RecurrenceSpec{}, nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "day_of_month (1..31) or last_day_of_month=true is required for monthly schedules")
		}
		d := *spec.DayOfMonth
		out.DayOfMonth = &d
		return out, loc, nil

	default:
		return RecurrenceSpec{}, nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid schedule kind")
	}
}

// ComputeNextRun calculates the next UTC trigger time strictly after `after` (or equal for `once` when `run_at >= after`? No: for recurring strictly after `after`; for `once`, returns `run_at` if `!run_at.Before(after)` else error).
func ComputeNextRun(spec RecurrenceSpec, after time.Time) (time.Time, error) {
	norm, loc, err := NormalizeAndValidateSpec(spec)
	if err != nil {
		return time.Time{}, err
	}
	afterUTC := after.UTC()

	switch norm.Kind {
	case protocol.ScheduleKindOnce:
		if !norm.RunAt.After(afterUTC) {
			return time.Time{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "一次性提醒的触发时间必须在未来")
		}
		return norm.RunAt.UTC(), nil

	case protocol.ScheduleKindDaily:
		h, m, _, _ := ParseTimeOfDay(norm.TimeOfDay)
		next := nextDailyOrFiltered(afterUTC, loc, h, m, nil)
		if err := verifyRecurringMinInterval(norm, next); err != nil {
			return time.Time{}, err
		}
		return next.UTC(), nil

	case protocol.ScheduleKindWeekdays:
		h, m, _, _ := ParseTimeOfDay(norm.TimeOfDay)
		allowed := map[int]bool{1: true, 2: true, 3: true, 4: true, 5: true}
		next := nextDailyOrFiltered(afterUTC, loc, h, m, allowed)
		if err := verifyRecurringMinInterval(norm, next); err != nil {
			return time.Time{}, err
		}
		return next.UTC(), nil

	case protocol.ScheduleKindWeekly:
		h, m, _, _ := ParseTimeOfDay(norm.TimeOfDay)
		allowed := make(map[int]bool, len(norm.Weekdays))
		for _, d := range norm.Weekdays {
			allowed[d] = true
		}
		next := nextDailyOrFiltered(afterUTC, loc, h, m, allowed)
		if err := verifyRecurringMinInterval(norm, next); err != nil {
			return time.Time{}, err
		}
		return next.UTC(), nil

	case protocol.ScheduleKindMonthly:
		h, m, _, _ := ParseTimeOfDay(norm.TimeOfDay)
		next := nextMonthly(afterUTC, loc, h, m, norm.DayOfMonth, norm.LastDayOfMonth)
		if err := verifyRecurringMinInterval(norm, next); err != nil {
			return time.Time{}, err
		}
		return next.UTC(), nil

	default:
		return time.Time{}, errors.New("unsupported schedule kind")
	}
}

func verifyRecurringMinInterval(norm RecurrenceSpec, first time.Time) error {
	loc, _, err := LoadTimezone(norm.Timezone)
	if err != nil {
		return err
	}
	h, m, _, err := ParseTimeOfDay(norm.TimeOfDay)
	if err != nil {
		return err
	}
	var second time.Time
	switch norm.Kind {
	case protocol.ScheduleKindDaily:
		second = nextDailyOrFiltered(first, loc, h, m, nil)
	case protocol.ScheduleKindWeekdays:
		second = nextDailyOrFiltered(first, loc, h, m, map[int]bool{1: true, 2: true, 3: true, 4: true, 5: true})
	case protocol.ScheduleKindWeekly:
		allowed := make(map[int]bool, len(norm.Weekdays))
		for _, d := range norm.Weekdays {
			allowed[d] = true
		}
		second = nextDailyOrFiltered(first, loc, h, m, allowed)
	case protocol.ScheduleKindMonthly:
		second = nextMonthly(first, loc, h, m, norm.DayOfMonth, norm.LastDayOfMonth)
	default:
		return nil
	}
	return ValidateMinimumInterval(second.Sub(first))
}

func isoWeekday(w time.Weekday) int {
	if w == time.Sunday {
		return 7
	}
	return int(w)
}

func nextDailyOrFiltered(afterUTC time.Time, loc *time.Location, hour, minute int, allowedWeekdays map[int]bool) time.Time {
	localAfter := afterUTC.In(loc)
	y, mo, d := localAfter.Date()

	// Check up to 14 calendar days ahead (always finds any weekly/weekday slot).
	for offset := 0; offset <= 14; offset++ {
		baseDay := time.Date(y, mo, d+offset, 12, 0, 0, 0, loc)
		cy, cmo, cd := baseDay.Date()
		if allowedWeekdays != nil && !allowedWeekdays[isoWeekday(baseDay.Weekday())] {
			continue
		}
		cand := resolveLocalWallTime(cy, cmo, cd, hour, minute, loc)
		if cand.After(afterUTC) {
			return cand.UTC()
		}
	}
	// Fallback (unreachable for valid non-empty weekday filter).
	return resolveLocalWallTime(y, mo, d+1, hour, minute, loc).UTC()
}

func nextMonthly(afterUTC time.Time, loc *time.Location, hour, minute int, dayOfMonth *int, lastDay bool) time.Time {
	localAfter := afterUTC.In(loc)
	y := localAfter.Year()
	mo := int(localAfter.Month())

	// Check current month and up to 24 months ahead.
	for step := 0; step <= 24; step++ {
		curYear := y + (mo-1+step)/12
		curMonth := time.Month((mo-1+step)%12 + 1)
		dim := daysInMonth(curYear, curMonth)
		targetDay := dim
		if !lastDay && dayOfMonth != nil && *dayOfMonth < dim {
			targetDay = *dayOfMonth
		}
		cand := resolveLocalWallTime(curYear, curMonth, targetDay, hour, minute, loc)
		if cand.After(afterUTC) {
			return cand.UTC()
		}
	}
	return afterUTC.Add(24 * time.Hour)
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// resolveLocalWallTime resolves a local (year, month, day, hour, minute) in loc with strict DST semantics:
//   - Spring-forward nonexistent gap (e.g. 02:30 on US spring-forward day): advances forward to the
//     first valid local instant after the gap (e.g. 03:00 EDT).
//   - Fall-back repeated hour (e.g. 01:30 occurring twice): always selects the FIRST occurrence (earlier UTC).
func resolveLocalWallTime(year int, month time.Month, day, hour, minute int, loc *time.Location) time.Time {
	t0 := time.Date(year, month, day, hour, minute, 0, 0, loc)
	if wallMatches(t0, year, month, day, hour, minute) {
		// Handle fall-back repeated local time: pick the earlier (first) occurrence.
		for _, shift := range []time.Duration{time.Hour, 30 * time.Minute} {
			earlier := t0.Add(-shift).In(loc)
			if wallMatches(earlier, year, month, day, hour, minute) {
				t0 = earlier
			}
		}
		return t0
	}

	// Nonexistent wall time (spring-forward DST gap): scan forward in 1-minute steps
	// from 2 hours before t0 to find the very first instant whose local wall clock is >= target.
	start := t0.UTC().Add(-2 * time.Hour).Truncate(time.Minute)
	end := t0.UTC().Add(3 * time.Hour)
	for cur := start; !cur.After(end); cur = cur.Add(time.Minute) {
		lt := cur.In(loc)
		if wallAtOrAfter(lt, year, month, day, hour, minute) {
			return lt
		}
	}
	return t0
}

func wallMatches(t time.Time, year int, month time.Month, day, hour, minute int) bool {
	y, mo, d := t.Date()
	return y == year && mo == month && d == day && t.Hour() == hour && t.Minute() == minute
}

func wallAtOrAfter(t time.Time, year int, month time.Month, day, hour, minute int) bool {
	y, mo, d := t.Date()
	if y != year {
		return y > year
	}
	if mo != month {
		return mo > month
	}
	if d != day {
		return d > day
	}
	if t.Hour() != hour {
		return t.Hour() > hour
	}
	return t.Minute() >= minute
}

// WindowKey builds the deterministic idempotency key for (schedule_id, window_key).
// Format: "YYYY-MM-DDTHH:MM@<IANA>" (for recurring schedules, guarantees fall-back DST repeated hours share a single slot key).
func WindowKey(kind protocol.ScheduleKind, scheduledFor time.Time, timezone string) string {
	loc, tz, err := LoadTimezone(timezone)
	if err != nil {
		loc = time.UTC
		tz = "UTC"
	}
	local := scheduledFor.In(loc)
	if kind == protocol.ScheduleKindOnce {
		return local.Format("2006-01-02T15:04:05") + "@" + tz
	}
	return local.Format("2006-01-02T15:04") + "@" + tz
}

// FormatLocalHHMM formats a UTC time as "HH:MM" in the given IANA timezone for human-facing notices.
func FormatLocalHHMM(t time.Time, timezone string) string {
	loc, _, err := LoadTimezone(timezone)
	if err != nil {
		loc = time.UTC
	}
	return t.In(loc).Format("15:04")
}
