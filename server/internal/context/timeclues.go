package context

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/store"
)

const (
	DefaultTimeClueTimezone = "Asia/Shanghai"
	MaxTimeCluesPerMessage  = 64
)

// ResolveTimezone returns the first valid IANA timezone from candidates, falling back to Asia/Shanghai.
func ResolveTimezone(candidates ...string) string {
	for _, c := range candidates {
		tz := strings.TrimSpace(c)
		if tz == "" {
			continue
		}
		if _, err := time.LoadLocation(tz); err == nil {
			return tz
		}
	}
	return DefaultTimeClueTimezone
}

func loadLocationOrDefault(tz string) (*time.Location, string) {
	resolved := ResolveTimezone(tz)
	loc, err := time.LoadLocation(resolved)
	if err != nil {
		return time.FixedZone("CST", 8*3600), DefaultTimeClueTimezone
	}
	return loc, resolved
}

type clueCandidate struct {
	startByte int
	endByte   int
	clue      store.TimeClueDTO
}

var (
	reISODate = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)

	// Optional Chinese time suffix (attached to relative days/weekdays/dates).
	cnTimeSuffixPattern = `(?:\s*(?:凌晨|早上|早晨|上午|中午|下午|傍晚|晚上|晚间)?\s*(?:\d{1,2}:\d{2}|(?:\d{1,2}|[零一二两三四五六七八九十]{1,3})[点时](?:半|(?:\d{1,2}|[零一二三四五六七八九十]{1,3})分?)?))?`

	reCNDateRange = regexp.MustCompile(`(?:(\d{4})年\s*)?(\d{1,2})月(\d{1,2})[日号]?\s*(?:至|到|—|-|~|～)\s*(?:(\d{4})年\s*)?(?:(\d{1,2})月)?(\d{1,2})[日号]`)
	reCNDate      = regexp.MustCompile(`(?:(\d{4})年\s*)?(\d{1,2})月(\d{1,2})[日号]` + cnTimeSuffixPattern)

	reCNRelWeekday = regexp.MustCompile(`(上上|下下|上|本|这|下)(?:个)?(?:周|星期|礼拜)([一二三四五六日天末])` + cnTimeSuffixPattern)
	reCNRelWeek    = regexp.MustCompile(`(上|本|这|下)(?:个)?(?:周|星期|礼拜)`)

	reCNRelDay = regexp.MustCompile(`(大前天|大后天|今天|今日|明天|明日|后天|昨天|昨日|前天)` + cnTimeSuffixPattern)

	reCNRelMonthYear = regexp.MustCompile(`(本月底|这个月底|本月初|这个月初|下个月底|下月底|下个月初|下月初|上个月底|上月底|上个月初|上月初|下个月|下月|上个月|上月|明年|去年)`)

	enTimeSuffixPattern = `(?:\s+(?:at\s+)?(?:\d{1,2}:\d{2}(?:\s*(?:am|pm))?|\d{1,2}\s*(?:am|pm)))?`
	reENRelWeekday      = regexp.MustCompile(`(?i)\b(next|this|last)\s+(monday|tuesday|wednesday|thursday|friday|saturday|sunday|mon|tue|wed|thu|fri|sat|sun)\b` + enTimeSuffixPattern)
	reENRelPeriod       = regexp.MustCompile(`(?i)\b(next|this|last)\s+(week|month)\b`)
	reENRelDay          = regexp.MustCompile(`(?i)\b(today|tomorrow|yesterday)\b` + enTimeSuffixPattern)

	reCNTimeExtract = regexp.MustCompile(`(凌晨|早上|早晨|上午|中午|下午|傍晚|晚上|晚间)?\s*(?:(\d{1,2}):(\d{2})|(\d{1,2}|[零一二两三四五六七八九十]{1,3})[点时](?:(半)|(\d{1,2}|[零一二三四五六七八九十]{1,3})分?)?)`)
	reENTimeExtract = regexp.MustCompile(`(?i)(?:at\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)?`)
)

// ExtractTimeClues freezes relative and partial calendar references in a user message
// against createdAt in tz (pure Go, zero LLM calls, <1ms).
func ExtractTimeClues(content string, createdAt time.Time, tz string) []store.TimeClueDTO {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	loc, _ := loadLocationOrDefault(tz)
	anchor := createdAt.In(loc)
	anchorDate := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, loc)

	// Mask existing explicit ISO YYYY-MM-DD spans with ASCII spaces of identical byte length
	// so offsets remain exact and explicit ISO dates are never double-parsed.
	masked := maskISODates(content)

	var candidates []clueCandidate

	// 1. Chinese date ranges: e.g. "10月12日至14日", "2026年12月28日-1月3日".
	for _, locIdx := range reCNDateRange.FindAllStringSubmatchIndex(masked, -1) {
		fullStart, fullEnd := locIdx[0], locIdx[1]
		y1 := submatchText(masked, locIdx, 1)
		m1 := submatchText(masked, locIdx, 2)
		d1 := submatchText(masked, locIdx, 3)
		y2 := submatchText(masked, locIdx, 4)
		m2 := submatchText(masked, locIdx, 5)
		d2 := submatchText(masked, locIdx, 6)

		startDate, ok1 := resolveCNDate(anchorDate.Year(), y1, m1, d1, loc)
		if !ok1 {
			continue
		}
		endYear := startDate.Year()
		if y2 != "" {
			if parsedY, err := strconv.Atoi(y2); err == nil {
				endYear = parsedY
			}
		}
		endMonth := int(startDate.Month())
		if m2 != "" {
			if parsedM, err := strconv.Atoi(m2); err == nil {
				endMonth = parsedM
			}
		}
		endDay, err := strconv.Atoi(d2)
		if err != nil {
			continue
		}
		if y2 == "" && (endMonth < int(startDate.Month()) || (endMonth == int(startDate.Month()) && endDay < startDate.Day())) {
			endYear++
		}
		endDate, ok2 := validDate(endYear, endMonth, endDay, loc)
		if !ok2 || endDate.Before(startDate) {
			continue
		}
		candidates = append(candidates, clueCandidate{
			startByte: fullStart,
			endByte:   fullEnd,
			clue: store.TimeClueDTO{
				Raw:    content[fullStart:fullEnd],
				Start:  startDate.Format("2006-01-02"),
				End:    endDate.Format("2006-01-02"),
				Offset: fullStart,
			},
		})
	}

	// 2. Chinese single dates: e.g. "10月12日下午三点", "2027年3月5号".
	for _, locIdx := range reCNDate.FindAllStringSubmatchIndex(masked, -1) {
		fullStart, fullEnd := locIdx[0], locIdx[1]
		y1 := submatchText(masked, locIdx, 1)
		m1 := submatchText(masked, locIdx, 2)
		d1 := submatchText(masked, locIdx, 3)
		dt, ok := resolveCNDate(anchorDate.Year(), y1, m1, d1, loc)
		if !ok {
			continue
		}
		raw := content[fullStart:fullEnd]
		suffixStart := locIdx[7] // end of day group; find after 日/号
		if suffixStart < fullEnd {
			// Re-slice after the day marker so digits in date aren't parsed as time.
			suffix := trimDateMarkerPrefix(masked[suffixStart:fullEnd])
			tm := parseCNTime(suffix)
			candidates = append(candidates, clueCandidate{
				startByte: fullStart,
				endByte:   fullEnd,
				clue: store.TimeClueDTO{
					Raw:    raw,
					Start:  dt.Format("2006-01-02"),
					End:    dt.Format("2006-01-02"),
					Time:   tm,
					Offset: fullStart,
				},
			})
		}
	}

	// 3. Chinese relative weekdays: e.g. "下周五下午三点", "本周一", "上周末".
	anchorMonday := isoWeekMonday(anchorDate)
	for _, locIdx := range reCNRelWeekday.FindAllStringSubmatchIndex(masked, -1) {
		fullStart, fullEnd := locIdx[0], locIdx[1]
		prefix := submatchText(masked, locIdx, 1)
		dayChar := submatchText(masked, locIdx, 2)
		weekDelta := cnWeekOffset(prefix)
		targetMonday := anchorMonday.AddDate(0, 0, weekDelta*7)
		var startDate, endDate time.Time
		if dayChar == "末" {
			startDate = targetMonday.AddDate(0, 0, 5)
			endDate = targetMonday.AddDate(0, 0, 6)
		} else {
			wd := cnWeekdayNumber(dayChar)
			if wd < 1 || wd > 7 {
				continue
			}
			startDate = targetMonday.AddDate(0, 0, wd-1)
			endDate = startDate
		}
		suffix := ""
		if locIdx[5] < fullEnd {
			suffix = masked[locIdx[5]:fullEnd]
		}
		tm := parseCNTime(suffix)
		candidates = append(candidates, clueCandidate{
			startByte: fullStart,
			endByte:   fullEnd,
			clue: store.TimeClueDTO{
				Raw:    content[fullStart:fullEnd],
				Start:  startDate.Format("2006-01-02"),
				End:    endDate.Format("2006-01-02"),
				Time:   tm,
				Offset: fullStart,
			},
		})
	}

	// 4. Chinese whole relative weeks: e.g. "下周", "本周", "上星期" (excluding "周期", "周年", "周围", "周边").
	for _, locIdx := range reCNRelWeek.FindAllStringSubmatchIndex(masked, -1) {
		fullStart, fullEnd := locIdx[0], locIdx[1]
		if isExcludedCNWeekFollowing(masked[fullEnd:]) {
			continue
		}
		prefix := submatchText(masked, locIdx, 1)
		weekDelta := cnWeekOffset(prefix)
		startDate := anchorMonday.AddDate(0, 0, weekDelta*7)
		endDate := startDate.AddDate(0, 0, 6)
		candidates = append(candidates, clueCandidate{
			startByte: fullStart,
			endByte:   fullEnd,
			clue: store.TimeClueDTO{
				Raw:    content[fullStart:fullEnd],
				Start:  startDate.Format("2006-01-02"),
				End:    endDate.Format("2006-01-02"),
				Offset: fullStart,
			},
		})
	}

	// 5. Chinese relative days: 今天/明天/后天/大后天/昨天/前天/大前天 + optional time.
	for _, locIdx := range reCNRelDay.FindAllStringSubmatchIndex(masked, -1) {
		fullStart, fullEnd := locIdx[0], locIdx[1]
		word := submatchText(masked, locIdx, 1)
		delta, ok := cnDayDelta(word)
		if !ok {
			continue
		}
		dt := anchorDate.AddDate(0, 0, delta)
		suffix := ""
		if locIdx[3] < fullEnd {
			suffix = masked[locIdx[3]:fullEnd]
		}
		tm := parseCNTime(suffix)
		candidates = append(candidates, clueCandidate{
			startByte: fullStart,
			endByte:   fullEnd,
			clue: store.TimeClueDTO{
				Raw:    content[fullStart:fullEnd],
				Start:  dt.Format("2006-01-02"),
				End:    dt.Format("2006-01-02"),
				Time:   tm,
				Offset: fullStart,
			},
		})
	}

	// 6. Chinese relative month / year.
	for _, locIdx := range reCNRelMonthYear.FindAllStringSubmatchIndex(masked, -1) {
		fullStart, fullEnd := locIdx[0], locIdx[1]
		word := submatchText(masked, locIdx, 1)
		startDate, endDate, ok := resolveCNMonthYear(anchorDate, word, loc)
		if !ok {
			continue
		}
		candidates = append(candidates, clueCandidate{
			startByte: fullStart,
			endByte:   fullEnd,
			clue: store.TimeClueDTO{
				Raw:    content[fullStart:fullEnd],
				Start:  startDate.Format("2006-01-02"),
				End:    endDate.Format("2006-01-02"),
				Offset: fullStart,
			},
		})
	}

	// 7. English relative weekdays: next/this/last Monday..Sunday.
	for _, locIdx := range reENRelWeekday.FindAllStringSubmatchIndex(masked, -1) {
		fullStart, fullEnd := locIdx[0], locIdx[1]
		rel := strings.ToLower(submatchText(masked, locIdx, 1))
		wdWord := strings.ToLower(submatchText(masked, locIdx, 2))
		wd := enWeekdayNumber(wdWord)
		if wd < 1 || wd > 7 {
			continue
		}
		weekDelta := enRelOffset(rel)
		target := anchorMonday.AddDate(0, 0, weekDelta*7+(wd-1))
		suffix := ""
		if locIdx[5] < fullEnd {
			suffix = masked[locIdx[5]:fullEnd]
		}
		tm := parseENTime(suffix)
		candidates = append(candidates, clueCandidate{
			startByte: fullStart,
			endByte:   fullEnd,
			clue: store.TimeClueDTO{
				Raw:    content[fullStart:fullEnd],
				Start:  target.Format("2006-01-02"),
				End:    target.Format("2006-01-02"),
				Time:   tm,
				Offset: fullStart,
			},
		})
	}

	// 8. English relative week / month.
	for _, locIdx := range reENRelPeriod.FindAllStringSubmatchIndex(masked, -1) {
		fullStart, fullEnd := locIdx[0], locIdx[1]
		rel := strings.ToLower(submatchText(masked, locIdx, 1))
		unit := strings.ToLower(submatchText(masked, locIdx, 2))
		delta := enRelOffset(rel)
		var startDate, endDate time.Time
		if unit == "week" {
			startDate = anchorMonday.AddDate(0, 0, delta*7)
			endDate = startDate.AddDate(0, 0, 6)
		} else {
			first := time.Date(anchorDate.Year(), anchorDate.Month(), 1, 0, 0, 0, 0, loc).AddDate(0, delta, 0)
			startDate = first
			endDate = first.AddDate(0, 1, -1)
		}
		candidates = append(candidates, clueCandidate{
			startByte: fullStart,
			endByte:   fullEnd,
			clue: store.TimeClueDTO{
				Raw:    content[fullStart:fullEnd],
				Start:  startDate.Format("2006-01-02"),
				End:    endDate.Format("2006-01-02"),
				Offset: fullStart,
			},
		})
	}

	// 9. English relative days: today/tomorrow/yesterday.
	for _, locIdx := range reENRelDay.FindAllStringSubmatchIndex(masked, -1) {
		fullStart, fullEnd := locIdx[0], locIdx[1]
		word := strings.ToLower(submatchText(masked, locIdx, 1))
		delta := 0
		switch word {
		case "yesterday":
			delta = -1
		case "today":
			delta = 0
		case "tomorrow":
			delta = 1
		}
		dt := anchorDate.AddDate(0, 0, delta)
		suffix := ""
		if locIdx[3] < fullEnd {
			suffix = masked[locIdx[3]:fullEnd]
		}
		tm := parseENTime(suffix)
		candidates = append(candidates, clueCandidate{
			startByte: fullStart,
			endByte:   fullEnd,
			clue: store.TimeClueDTO{
				Raw:    content[fullStart:fullEnd],
				Start:  dt.Format("2006-01-02"),
				End:    dt.Format("2006-01-02"),
				Time:   tm,
				Offset: fullStart,
			},
		})
	}

	if len(candidates) == 0 {
		return nil
	}

	// Longest-match priority, breaking ties by earlier start byte.
	sort.Slice(candidates, func(i, j int) bool {
		li := candidates[i].endByte - candidates[i].startByte
		lj := candidates[j].endByte - candidates[j].startByte
		if li != lj {
			return li > lj
		}
		return candidates[i].startByte < candidates[j].startByte
	})

	selected := make([]clueCandidate, 0, min(len(candidates), MaxTimeCluesPerMessage))
	for _, cand := range candidates {
		overlaps := false
		for _, kept := range selected {
			if cand.startByte < kept.endByte && cand.endByte > kept.startByte {
				overlaps = true
				break
			}
		}
		if overlaps {
			continue
		}
		selected = append(selected, cand)
		if len(selected) >= MaxTimeCluesPerMessage {
			break
		}
	}

	// Return in document order.
	sort.Slice(selected, func(i, j int) bool {
		return selected[i].startByte < selected[j].startByte
	})

	out := make([]store.TimeClueDTO, len(selected))
	for i, s := range selected {
		out[i] = s.clue
	}
	return out
}

// FormatCrossDayTimeClueHeader returns a compact header annotation when a historical user message
// carries frozen time clues AND was sent on an earlier calendar day than now in the active timezone.
// It never mutates the persisted message content.
func FormatCrossDayTimeClueHeader(msg store.Message, now time.Time, currentTZ string) string {
	if len(msg.TimeClues) == 0 {
		return ""
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	msgTZ := strings.TrimSpace(msg.SentTimezone)
	if msgTZ == "" {
		msgTZ = currentTZ
	}
	msgLoc, _ := loadLocationOrDefault(msgTZ)
	nowLoc, _ := loadLocationOrDefault(currentTZ)

	msgDate := msg.CreatedAt.In(msgLoc).Format("2006-01-02")
	nowDate := now.In(nowLoc).Format("2006-01-02")
	if msgDate >= nowDate {
		return ""
	}
	return fmt.Sprintf("[Sent on %s; resolved time references: %s]", msgDate, formatClueMappings(msg.TimeClues))
}

// FormatTimeCluesForExtraction formats frozen time clues for background memory extraction prompts
// regardless of whether the message is same-day or cross-day.
func FormatTimeCluesForExtraction(msg store.Message, fallbackTZ string) string {
	if len(msg.TimeClues) == 0 {
		return ""
	}
	msgTZ := strings.TrimSpace(msg.SentTimezone)
	if msgTZ == "" {
		msgTZ = fallbackTZ
	}
	msgLoc, _ := loadLocationOrDefault(msgTZ)
	msgDate := msg.CreatedAt.In(msgLoc).Format("2006-01-02")
	return fmt.Sprintf("[sent_date=%s; resolved_time_refs: %s]", msgDate, formatClueMappings(msg.TimeClues))
}

func formatClueMappings(clues []store.TimeClueDTO) string {
	parts := make([]string, 0, len(clues))
	for _, c := range clues {
		val := c.Start
		if c.End != "" && c.End != c.Start {
			val = c.Start + "~" + c.End
		}
		if c.Time != "" {
			val += " " + c.Time
		}
		parts = append(parts, fmt.Sprintf("%q=%s", c.Raw, val))
	}
	return strings.Join(parts, ", ")
}

func maskISODates(s string) string {
	locs := reISODate.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	b := []byte(s)
	for _, loc := range locs {
		for i := loc[0]; i < loc[1]; i++ {
			b[i] = ' '
		}
	}
	return string(b)
}

func submatchText(s string, loc []int, group int) string {
	startIdx := group * 2
	if startIdx+1 >= len(loc) || loc[startIdx] < 0 || loc[startIdx+1] < 0 {
		return ""
	}
	return s[loc[startIdx]:loc[startIdx+1]]
}

func trimDateMarkerPrefix(s string) string {
	s = strings.TrimPrefix(s, "日")
	s = strings.TrimPrefix(s, "号")
	return s
}

func isExcludedCNWeekFollowing(rest string) bool {
	if rest == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(rest)
	switch r {
	case '期', '年', '围', '边', '一', '二', '三', '四', '五', '六', '日', '天', '末':
		return true
	}
	return false
}

func isoWeekMonday(d time.Time) time.Time {
	wd := int(d.Weekday())
	if wd == 0 {
		wd = 7
	}
	return d.AddDate(0, 0, -(wd - 1))
}

func cnWeekOffset(prefix string) int {
	switch prefix {
	case "上上":
		return -2
	case "上":
		return -1
	case "本", "这":
		return 0
	case "下":
		return 1
	case "下下":
		return 2
	default:
		return 0
	}
}

func cnWeekdayNumber(ch string) int {
	switch ch {
	case "一":
		return 1
	case "二":
		return 2
	case "三":
		return 3
	case "四":
		return 4
	case "五":
		return 5
	case "六":
		return 6
	case "日", "天":
		return 7
	default:
		return 0
	}
}

func cnDayDelta(word string) (int, bool) {
	switch word {
	case "大前天":
		return -3, true
	case "前天":
		return -2, true
	case "昨天", "昨日":
		return -1, true
	case "今天", "今日":
		return 0, true
	case "明天", "明日":
		return 1, true
	case "后天":
		return 2, true
	case "大后天":
		return 3, true
	default:
		return 0, false
	}
}

func resolveCNMonthYear(anchorDate time.Time, word string, loc *time.Location) (time.Time, time.Time, bool) {
	curFirst := time.Date(anchorDate.Year(), anchorDate.Month(), 1, 0, 0, 0, 0, loc)
	switch word {
	case "本月初", "这个月初":
		return curFirst, curFirst, true
	case "本月底", "这个月底":
		last := curFirst.AddDate(0, 1, -1)
		return last, last, true
	case "下月初", "下个月初":
		nextFirst := curFirst.AddDate(0, 1, 0)
		return nextFirst, nextFirst, true
	case "下月底", "下个月底":
		nextLast := curFirst.AddDate(0, 2, -1)
		return nextLast, nextLast, true
	case "上月初", "上个月初":
		prevFirst := curFirst.AddDate(0, -1, 0)
		return prevFirst, prevFirst, true
	case "上月底", "上个月底":
		prevLast := curFirst.AddDate(0, 0, -1)
		return prevLast, prevLast, true
	case "下个月", "下月":
		nextFirst := curFirst.AddDate(0, 1, 0)
		return nextFirst, nextFirst.AddDate(0, 1, -1), true
	case "上个月", "上月":
		prevFirst := curFirst.AddDate(0, -1, 0)
		return prevFirst, curFirst.AddDate(0, 0, -1), true
	case "明年":
		y := anchorDate.Year() + 1
		return time.Date(y, 1, 1, 0, 0, 0, 0, loc), time.Date(y, 12, 31, 0, 0, 0, 0, loc), true
	case "去年":
		y := anchorDate.Year() - 1
		return time.Date(y, 1, 1, 0, 0, 0, 0, loc), time.Date(y, 12, 31, 0, 0, 0, 0, loc), true
	default:
		return time.Time{}, time.Time{}, false
	}
}

func resolveCNDate(defaultYear int, yearStr, monthStr, dayStr string, loc *time.Location) (time.Time, bool) {
	year := defaultYear
	if yearStr != "" {
		parsed, err := strconv.Atoi(yearStr)
		if err != nil || parsed < 1900 || parsed > 2200 {
			return time.Time{}, false
		}
		year = parsed
	}
	month, err := strconv.Atoi(monthStr)
	if err != nil {
		return time.Time{}, false
	}
	day, err := strconv.Atoi(dayStr)
	if err != nil {
		return time.Time{}, false
	}
	return validDate(year, month, day, loc)
}

func validDate(year, month, day int, loc *time.Location) (time.Time, bool) {
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return time.Time{}, false
	}
	dt := time.Date(year, time.Month(month), day, 0, 0, 0, 0, loc)
	if dt.Year() != year || int(dt.Month()) != month || dt.Day() != day {
		return time.Time{}, false
	}
	return dt, true
}

func enRelOffset(rel string) int {
	switch rel {
	case "last":
		return -1
	case "next":
		return 1
	default:
		return 0
	}
}

func enWeekdayNumber(word string) int {
	switch word {
	case "monday", "mon":
		return 1
	case "tuesday", "tue":
		return 2
	case "wednesday", "wed":
		return 3
	case "thursday", "thu":
		return 4
	case "friday", "fri":
		return 5
	case "saturday", "sat":
		return 6
	case "sunday", "sun":
		return 7
	default:
		return 0
	}
}

func parseCNTime(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	m := reCNTimeExtract.FindStringSubmatch(s)
	if len(m) == 0 {
		return ""
	}
	period := m[1]
	var hour, minute int
	if m[2] != "" {
		h, err1 := strconv.Atoi(m[2])
		mn, err2 := strconv.Atoi(m[3])
		if err1 != nil || err2 != nil {
			return ""
		}
		hour, minute = h, mn
	} else if m[4] != "" {
		h, ok := parseCNOrArabicInt(m[4])
		if !ok {
			return ""
		}
		hour = h
		if m[5] == "半" {
			minute = 30
		} else if m[6] != "" {
			mn, ok := parseCNOrArabicInt(m[6])
			if !ok {
				return ""
			}
			minute = mn
		}
	} else {
		return ""
	}

	switch period {
	case "下午", "傍晚", "晚上", "晚间":
		if hour >= 1 && hour <= 11 {
			hour += 12
		} else if hour == 12 && (period == "晚上" || period == "晚间") {
			hour = 0
		}
	case "中午":
		if hour >= 1 && hour <= 5 {
			hour += 12
		}
	case "凌晨":
		if hour == 12 {
			hour = 0
		}
	}
	if hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return ""
	}
	return fmt.Sprintf("%02d:%02d", hour, minute)
}

func parseENTime(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	m := reENTimeExtract.FindStringSubmatch(s)
	if len(m) == 0 {
		return ""
	}
	hour, err := strconv.Atoi(m[1])
	if err != nil {
		return ""
	}
	minute := 0
	if m[2] != "" {
		mn, err := strconv.Atoi(m[2])
		if err != nil {
			return ""
		}
		minute = mn
	}
	ampm := strings.ToLower(m[3])
	if ampm == "" && m[2] == "" {
		return ""
	}
	if ampm == "pm" && hour >= 1 && hour <= 11 {
		hour += 12
	} else if ampm == "am" && hour == 12 {
		hour = 0
	}
	if hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return ""
	}
	return fmt.Sprintf("%02d:%02d", hour, minute)
}

func parseCNOrArabicInt(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	allDigits := true
	for _, r := range s {
		if !unicode.IsDigit(r) {
			allDigits = false
			break
		}
	}
	if allDigits {
		v, err := strconv.Atoi(s)
		return v, err == nil
	}
	digitMap := map[rune]int{
		'零': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
		'五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
	}
	runes := []rune(s)
	if len(runes) == 1 {
		if runes[0] == '十' {
			return 10, true
		}
		v, ok := digitMap[runes[0]]
		return v, ok
	}
	if len(runes) == 2 {
		if runes[0] == '十' {
			v, ok := digitMap[runes[1]]
			return 10 + v, ok
		}
		if runes[1] == '十' {
			v, ok := digitMap[runes[0]]
			return v * 10, ok
		}
		if runes[0] == '零' {
			v, ok := digitMap[runes[1]]
			return v, ok
		}
	}
	if len(runes) == 3 && runes[1] == '十' {
		v1, ok1 := digitMap[runes[0]]
		v2, ok2 := digitMap[runes[2]]
		if ok1 && ok2 {
			return v1*10 + v2, true
		}
	}
	return 0, false
}
