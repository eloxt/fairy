package llm

import (
	"net/http"
	"testing"
	"time"
)

func TestParseRateLimitError_HeadersAndBodyAndSafetyBuffer(t *testing.T) {
	now := time.Date(2026, 12, 26, 6, 55, 0, 0, time.UTC) // 14:55 +08:00

	// 1. Retry-After delta seconds -> adds +60s safety buffer.
	hDelta := http.Header{"Retry-After": []string{"120"}}
	rl := ParseRateLimitError("openai", http.StatusTooManyRequests, hDelta, `{"error":"too many requests"}`, now)
	if rl == nil || rl.RetryAfterAt == nil {
		t.Fatalf("expected RateLimitError with RetryAfterAt, got %+v", rl)
	}
	wantDelta := now.Add(120*time.Second + rateLimitSafetyBuffer)
	if !rl.RetryAfterAt.Equal(wantDelta) {
		t.Fatalf("expected %v, got %v", wantDelta, *rl.RetryAfterAt)
	}

	// 2. Retry-After HTTP-date -> adds +60s safety buffer.
	targetDate := now.Add(5 * time.Minute)
	hDate := http.Header{"Retry-After": []string{targetDate.Format(http.TimeFormat)}}
	rlDate := ParseRateLimitError("anthropic", http.StatusTooManyRequests, hDate, "", now)
	if rlDate == nil || rlDate.RetryAfterAt == nil {
		t.Fatalf("expected RetryAfterAt from HTTP-date, got %+v", rlDate)
	}
	wantDate := targetDate.Add(rateLimitSafetyBuffer)
	if !rlDate.RetryAfterAt.Equal(wantDate) {
		t.Fatalf("expected %v, got %v", wantDate, *rlDate.RetryAfterAt)
	}

	// 3. x-ratelimit-reset-requests duration string (e.g. "2m30s").
	hReset := http.Header{"X-Ratelimit-Reset-Requests": []string{"2m30s"}}
	rlReset := ParseRateLimitError("openai", http.StatusTooManyRequests, hReset, "", now)
	if rlReset == nil || rlReset.RetryAfterAt == nil {
		t.Fatalf("expected RetryAfterAt from reset header, got %+v", rlReset)
	}
	wantReset := now.Add(150*time.Second + rateLimitSafetyBuffer)
	if !rlReset.RetryAfterAt.Equal(wantReset) {
		t.Fatalf("expected %v, got %v", wantReset, *rlReset.RetryAfterAt)
	}

	// 4. Body phrase ("Please try again in 45s").
	rlBody := ParseRateLimitError("gemini", http.StatusTooManyRequests, http.Header{}, `{"error":{"message":"Rate limit reached. Please try again in 45s."}}`, now)
	if rlBody == nil || rlBody.RetryAfterAt == nil {
		t.Fatalf("expected RetryAfterAt from error body, got %+v", rlBody)
	}
	wantBody := now.Add(45*time.Second + rateLimitSafetyBuffer)
	if !rlBody.RetryAfterAt.Equal(wantBody) {
		t.Fatalf("expected %v, got %v", wantBody, *rlBody.RetryAfterAt)
	}

	// 5. 429 without any explicit reset time -> RateLimitError with RetryAfterAt == nil (client falls back to +10m).
	rlNoTime := ParseRateLimitError("openai", http.StatusTooManyRequests, http.Header{}, `{"error":"quota exceeded"}`, now)
	if rlNoTime == nil || rlNoTime.RetryAfterAt != nil {
		t.Fatalf("expected RateLimitError with nil RetryAfterAt, got %+v", rlNoTime)
	}
}
