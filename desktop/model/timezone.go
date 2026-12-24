package model

import (
	"os"
	"strings"
	"time"
	_ "time/tzdata"
)

// windowsTZToIANA maps common Windows timezone identifiers (registry StandardName / TimeZoneKeyName)
// and short timezone abbreviations to standard IANA timezone names.
var windowsTZToIANA = map[string]string{
	"utc":                         "UTC",
	"gmt":                         "UTC",
	"coordinated universal time":  "UTC",
	"greenwich standard time":     "UTC",
	"china standard time":         "Asia/Shanghai",
	"cst":                         "Asia/Shanghai",
	"taipei standard time":        "Asia/Taipei",
	"singapore standard time":     "Asia/Singapore",
	"sgt":                         "Asia/Singapore",
	"hkt":                         "Asia/Hong_Kong",
	"tokyo standard time":         "Asia/Tokyo",
	"jst":                         "Asia/Tokyo",
	"korea standard time":         "Asia/Seoul",
	"kst":                         "Asia/Seoul",
	"india standard time":         "Asia/Kolkata",
	"ist":                         "Asia/Kolkata",
	"se asia standard time":       "Asia/Bangkok",
	"aus eastern standard time":   "Australia/Sydney",
	"aest":                        "Australia/Sydney",
	"new zealand standard time":   "Pacific/Auckland",
	"gmt standard time":           "Europe/London",
	"w. europe standard time":     "Europe/Berlin",
	"romance standard time":       "Europe/Paris",
	"central europe standard time": "Europe/Budapest",
	"eastern standard time":       "America/New_York",
	"est":                         "America/New_York",
	"edt":                         "America/New_York",
	"central standard time":       "America/Chicago",
	"cdt":                         "America/Chicago",
	"mountain standard time":      "America/Denver",
	"mst":                         "America/Denver",
	"mdt":                         "America/Denver",
	"pacific standard time":       "America/Los_Angeles",
	"pst":                         "America/Los_Angeles",
	"pdt":                         "America/Los_Angeles",
	"alaskan standard time":       "America/Anchorage",
	"hawaiian standard time":      "Pacific/Honolulu",
	"russian standard time":       "Europe/Moscow",
	"arabian standard time":       "Asia/Dubai",
	"e. south america standard time": "America/Sao_Paulo",
}

// NormalizeIANATimezone validates and normalizes a raw timezone string (IANA name, /etc/localtime
// zoneinfo path, or Windows timezone name) into a valid IANA timezone identifier.
func NormalizeIANATimezone(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	trimmed = strings.TrimPrefix(trimmed, ":")
	trimmed = strings.TrimSpace(trimmed)
	if trimmed == "" || strings.EqualFold(trimmed, "local") {
		return "", false
	}

	// Extract IANA suffix from Unix /etc/localtime symlink target paths such as:
	// - /var/db/timezone/zoneinfo/Asia/Shanghai (macOS)
	// - /usr/share/zoneinfo/America/New_York (Linux)
	// - ../usr/share/zoneinfo/posix/Europe/London
	normalizedSlashes := strings.ReplaceAll(trimmed, "\\", "/")
	if idx := strings.Index(normalizedSlashes, "zoneinfo/"); idx >= 0 {
		candidate := strings.TrimPrefix(normalizedSlashes[idx+len("zoneinfo/"):], "/")
		for _, prefix := range []string{"posix/", "right/"} {
			candidate = strings.TrimPrefix(candidate, prefix)
		}
		if candidate != "" && !strings.EqualFold(candidate, "local") {
			if _, err := time.LoadLocation(candidate); err == nil {
				return candidate, true
			}
		}
	}

	// Check Windows timezone names / common abbreviations first when no slash is present.
	if mapped, ok := windowsTZToIANA[strings.ToLower(trimmed)]; ok {
		if _, err := time.LoadLocation(mapped); err == nil {
			return mapped, true
		}
	}

	// Direct IANA timezone validation (using embedded time/tzdata).
	if strings.EqualFold(trimmed, "utc") {
		return "UTC", true
	}
	if _, err := time.LoadLocation(trimmed); err == nil {
		return trimmed, true
	}
	return "", false
}

// ResolveTimezoneFromSystem resolves the best IANA timezone from environment TZ,
// Unix /etc/localtime symlink target, and Go time.Local name.
// Returns "" if none yields a valid IANA timezone.
func ResolveTimezoneFromSystem(tzEnv, localtimeTarget, timeLocName string) string {
	for _, raw := range []string{tzEnv, localtimeTarget, timeLocName} {
		if tz, ok := NormalizeIANATimezone(raw); ok {
			return tz
		}
	}
	return ""
}

// fallbackTimezoneFromZoneOffset maps a Go time.Now().Zone() name/offset pair to a reasonable IANA fallback.
func fallbackTimezoneFromZoneOffset(zoneName string, offsetSec int) string {
	if tz, ok := NormalizeIANATimezone(zoneName); ok {
		return tz
	}
	switch offsetSec {
	case 8 * 3600:
		return "Asia/Shanghai"
	case 9 * 3600:
		return "Asia/Tokyo"
	case 0:
		return "UTC"
	case -5 * 3600:
		return "America/New_York"
	case -8 * 3600:
		return "America/Los_Angeles"
	case 1 * 3600:
		return "Europe/Berlin"
	default:
		return "UTC"
	}
}

func readLocaltimeSymlink() string {
	target, err := os.Readlink("/etc/localtime")
	if err != nil {
		return ""
	}
	return target
}

// DetectLocalTimezone returns the desktop machine's IANA timezone (e.g. "Asia/Shanghai"),
// checking TZ, /etc/localtime symlink, time.Local, and finally falling back cleanly to
// Asia/Shanghai (for +08:00) or UTC.
func DetectLocalTimezone() string {
	if tz := ResolveTimezoneFromSystem(os.Getenv("TZ"), readLocaltimeSymlink(), time.Local.String()); tz != "" {
		return tz
	}
	name, offset := time.Now().Zone()
	return fallbackTimezoneFromZoneOffset(name, offset)
}

// LoadLocationOrLocal loads an IANA timezone location, falling back to time.Local / UTC safely.
func LoadLocationOrLocal(tzName string) *time.Location {
	if norm, ok := NormalizeIANATimezone(tzName); ok {
		if loc, err := time.LoadLocation(norm); err == nil {
			return loc
		}
	}
	if detected := DetectLocalTimezone(); detected != "" {
		if loc, err := time.LoadLocation(detected); err == nil {
			return loc
		}
	}
	return time.UTC
}
