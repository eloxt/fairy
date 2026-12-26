package llm

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const rateLimitSafetyBuffer = 60 * time.Second

// RateLimitError represents an upstream HTTP 429 / rate-limit error with an optional
// computed retry-after timestamp (buffered by +60s for safe auto-resume).
type RateLimitError struct {
	Provider     string
	StatusCode   int
	Detail       string
	RetryAfterAt *time.Time
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("%s API rate limited (%d): %s", e.Provider, e.StatusCode, e.Detail)
}

var (
	reTryAgainDur = regexp.MustCompile(`(?i)(?:try\s+again\s+in|retry\s+(?:after|in)|wait)\s+(?:(\d+)\s*h(?:ours?|rs?)?\s*)?(?:(\d+)\s*m(?:in(?:ute)?s?)?\s*)?(?:(\d+(?:\.\d+)?)\s*s(?:ec(?:ond)?s?)?)?`)
	reRFC3339Time = regexp.MustCompile(`\b(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))\b`)
	reResetsAtHM  = regexp.MustCompile(`(?i)resets?\s+(?:at\s+)?(\d{1,2}):(\d{2})(?:\s*(UTC|GMT))?\b`)
)

// ParseRateLimitError builds a *RateLimitError from an upstream 429 response.
// It inspects standard Retry-After headers (delta-seconds or HTTP-date), x-ratelimit-reset-*
// headers, and common error body phrases, then adds a +60s safety buffer when a concrete
// reset time is found.
func ParseRateLimitError(provider string, statusCode int, hdr http.Header, detail string, now time.Time) *RateLimitError {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	retryAt := parseRetryAfterTime(hdr, detail, now)
	return &RateLimitError{
		Provider:     provider,
		StatusCode:   statusCode,
		Detail:       strings.TrimSpace(detail),
		RetryAfterAt: retryAt,
	}
}

func parseRetryAfterTime(hdr http.Header, detail string, now time.Time) *time.Time {
	// 1. Standard Retry-After header (delta-seconds or HTTP-date).
	if hdr != nil {
		if raw := strings.TrimSpace(hdr.Get("Retry-After")); raw != "" {
			if secs, err := strconv.ParseFloat(raw, 64); err == nil && secs >= 0 {
				t := now.Add(time.Duration(secs*float64(time.Second)) + rateLimitSafetyBuffer).UTC()
				return &t
			}
			if parsed, err := http.ParseTime(raw); err == nil {
				t := parsed.UTC().Add(rateLimitSafetyBuffer)
				if t.Before(now.Add(rateLimitSafetyBuffer)) {
					t = now.Add(rateLimitSafetyBuffer)
				}
				return &t
			}
		}
		// 2. Common provider reset headers (OpenAI / Anthropic).
		for _, key := range []string{"X-RateLimit-Reset-Requests", "X-RateLimit-Reset-Tokens", "Anthropic-Ratelimit-Requests-Reset", "Anthropic-Ratelimit-Tokens-Reset"} {
			raw := strings.TrimSpace(hdr.Get(key))
			if raw == "" {
				continue
			}
			if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
				t := parsed.UTC().Add(rateLimitSafetyBuffer)
				if !t.Before(now) {
					return &t
				}
			}
			if d, err := time.ParseDuration(raw); err == nil && d > 0 {
				t := now.Add(d + rateLimitSafetyBuffer).UTC()
				return &t
			}
		}
	}

	// 3. Explicit RFC3339 timestamp in error body.
	if m := reRFC3339Time.FindStringSubmatch(detail); len(m) == 2 {
		if parsed, err := time.Parse(time.RFC3339, m[1]); err == nil {
			t := parsed.UTC().Add(rateLimitSafetyBuffer)
			if !t.Before(now) {
				return &t
			}
		}
	}

	// 4. Relative duration in error body: "Please try again in 2m30s" / "retry in 45s".
	if m := reTryAgainDur.FindStringSubmatch(detail); len(m) == 4 && (m[1] != "" || m[2] != "" || m[3] != "") {
		var dur time.Duration
		if m[1] != "" {
			if v, err := strconv.Atoi(m[1]); err == nil {
				dur += time.Duration(v) * time.Hour
			}
		}
		if m[2] != "" {
			if v, err := strconv.Atoi(m[2]); err == nil {
				dur += time.Duration(v) * time.Minute
			}
		}
		if m[3] != "" {
			if v, err := strconv.ParseFloat(m[3], 64); err == nil {
				dur += time.Duration(v * float64(time.Second))
			}
		}
		if dur > 0 {
			t := now.Add(dur + rateLimitSafetyBuffer).UTC()
			return &t
		}
	}

	// 5. Clock reset time in error body: "resets at 15:00 UTC".
	if m := reResetsAtHM.FindStringSubmatch(detail); len(m) >= 3 {
		h, err1 := strconv.Atoi(m[1])
		min, err2 := strconv.Atoi(m[2])
		if err1 == nil && err2 == nil && h >= 0 && h <= 23 && min >= 0 && min <= 59 {
			cand := time.Date(now.Year(), now.Month(), now.Day(), h, min, 0, 0, time.UTC)
			if !cand.After(now) {
				cand = cand.Add(24 * time.Hour)
			}
			t := cand.Add(rateLimitSafetyBuffer).UTC()
			return &t
		}
	}

	return nil
}

// IsRateLimitText heuristically checks whether a non-429 error string describes an upstream rate limit.
func IsRateLimitText(detail string) bool {
	lower := strings.ToLower(detail)
	return strings.Contains(lower, "rate_limit") ||
		strings.Contains(lower, "rate limit") ||
		strings.Contains(lower, "too many requests") ||
		strings.Contains(lower, "resource_exhausted") ||
		strings.Contains(lower, "quota exceeded")
}
