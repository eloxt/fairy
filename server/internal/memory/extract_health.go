package memory

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// SettingKeyMemoryExtractHealth is the system_settings key persisting sanitized extraction health.
	SettingKeyMemoryExtractHealth = "memory_extract_health"

	// ExtractHealthOKThrottleKey throttles healthy-state DB writes across replicas (strict fairy: prefix + finite TTL).
	ExtractHealthOKThrottleKey = "fairy:mem_extract_health:ok_throttle"

	// ExtractHealthOKThrottleTTL bounds healthy-state persistence to at most once per minute.
	ExtractHealthOKThrottleTTL = 60 * time.Second
)

// ExtractErrorKind distinguishes retryable/provider failures (never advance cursor)
// from deterministic JSON/schema parse failures (subject to D5 poison-batch guard).
type ExtractErrorKind string

const (
	ExtractErrorKindProvider ExtractErrorKind = "provider_error"
	ExtractErrorKindParse    ExtractErrorKind = "parse_error"
)

// Sentinel errors for deterministic extraction parse failures and D5 poison-batch isolation.
var (
	ErrExtractParse       = errors.New("memory extraction parse error")
	ErrExtractParsePoison = errors.New("memory extraction poison batch skipped")
	ErrExtractNoModel     = errors.New("memory extraction model not configured")
)

// Allowlisted sanitized Chinese admin summaries.
// Raw upstream errors, URLs, query parameters, API keys, Bearer tokens, and user text
// MUST NEVER appear in persisted or surfaced health summaries.
const (
	extractSummaryAuth401     = "提炼模型鉴权失败（401），请检查模型配置或密钥"
	extractSummaryAuth403     = "提炼模型鉴权失败（403），请检查模型配置或密钥"
	extractSummaryAuthGeneric = "提炼模型鉴权失败，请检查模型配置或密钥"
	extractSummaryQuota402    = "提炼模型额度不足（402），请检查账单或切换模型"
	extractSummaryRateLimit   = "提炼模型触发限流（429），已暂缓推进"
	extractSummaryTimeout     = "提炼模型请求超时，已暂缓推进"
	extractSummaryUpstream    = "提炼模型网络或上游服务异常，已暂缓推进"
	extractSummaryConfig      = "未配置可用的记忆提炼模型，请检查模型设置"
	extractSummaryParse       = "提炼模型输出格式解析失败，已暂缓推进"
	extractSummaryParsePoison = "提炼输出格式解析连续失败，已隔离异常批次"
	extractSummaryUnknown     = "提炼模型调用异常，请检查模型服务状态"
)

// ClassifyExtractError classifies an extraction error into coarse kind (provider_error | parse_error),
// fine-grained category, and a strictly allowlisted sanitized Chinese summary.
func ClassifyExtractError(err error) (kind ExtractErrorKind, category string, summary string) {
	if err == nil {
		return "", "", ""
	}
	if errors.Is(err, ErrExtractParsePoison) {
		return ExtractErrorKindParse, "parse", extractSummaryParsePoison
	}
	if errors.Is(err, ErrExtractParse) {
		return ExtractErrorKindParse, "parse", extractSummaryParse
	}
	if errors.Is(err, ErrExtractNoModel) {
		return ExtractErrorKindProvider, "config", extractSummaryConfig
	}

	var rlErr *llm.RateLimitError
	if errors.As(err, &rlErr) {
		return ExtractErrorKindProvider, "rate_limit", extractSummaryRateLimit
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return ExtractErrorKindProvider, "timeout", extractSummaryTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return ExtractErrorKindProvider, "timeout", extractSummaryTimeout
		}
		return ExtractErrorKindProvider, "upstream", extractSummaryUpstream
	}

	lower := strings.ToLower(err.Error())

	switch {
	case strings.Contains(lower, "api error 403") || strings.Contains(lower, "status 403") || strings.Contains(lower, "http 403") || strings.Contains(lower, "forbidden") || strings.Contains(lower, "permission_denied"):
		return ExtractErrorKindProvider, "auth", extractSummaryAuth403
	case strings.Contains(lower, "api error 401") || strings.Contains(lower, "status 401") || strings.Contains(lower, "http 401") || strings.Contains(lower, "unauthorized") || strings.Contains(lower, "invalid api key") || strings.Contains(lower, "invalid_api_key") || strings.Contains(lower, "authentication"):
		return ExtractErrorKindProvider, "auth", extractSummaryAuth401
	case strings.Contains(lower, "api error 402") || strings.Contains(lower, "status 402") || strings.Contains(lower, "payment required") || strings.Contains(lower, "insufficient_quota") || strings.Contains(lower, "insufficient balance"):
		return ExtractErrorKindProvider, "quota", extractSummaryQuota402
	case strings.Contains(lower, "api error 429") || strings.Contains(lower, "status 429") || llm.IsRateLimitText(lower):
		return ExtractErrorKindProvider, "rate_limit", extractSummaryRateLimit
	case strings.Contains(lower, "no enabled model") || strings.Contains(lower, "llm router not configured") || strings.Contains(lower, "unsupported llm provider") || strings.Contains(lower, "decrypt model api key") || strings.Contains(lower, "not configured"):
		return ExtractErrorKindProvider, "config", extractSummaryConfig
	case strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded") || strings.Contains(lower, "context deadline"):
		return ExtractErrorKindProvider, "timeout", extractSummaryTimeout
	case strings.Contains(lower, "api error 5") || strings.Contains(lower, "status 5") || strings.Contains(lower, "500") || strings.Contains(lower, "502") || strings.Contains(lower, "503") || strings.Contains(lower, "504") ||
		strings.Contains(lower, "connection refused") || strings.Contains(lower, "connection reset") || strings.Contains(lower, "no such host") || strings.Contains(lower, "eof") || strings.Contains(lower, "tls") || strings.Contains(lower, "dial tcp"):
		return ExtractErrorKindProvider, "upstream", extractSummaryUpstream
	case strings.Contains(lower, "auth"):
		return ExtractErrorKindProvider, "auth", extractSummaryAuthGeneric
	default:
		return ExtractErrorKindProvider, "upstream", extractSummaryUnknown
	}
}

// SanitizeExtractErrorSummary maps any error strictly to an allowlisted Chinese admin phrase.
func SanitizeExtractErrorSummary(err error) string {
	_, _, summary := ClassifyExtractError(err)
	return summary
}

// ExtractHealthTracker tracks background memory extraction health in system_settings['memory_extract_health']
// with 60s success-write throttling (bypassed on recovery from failures) and strict allowlisted sanitization.
type ExtractHealthTracker struct {
	store         store.Store
	cache         realtime.StateCache
	mu            sync.Mutex
	lastOKWriteAt time.Time
	throttleTTL   time.Duration
	nowFn         func() time.Time
}

func NewExtractHealthTracker(st store.Store, cache realtime.StateCache) *ExtractHealthTracker {
	return &ExtractHealthTracker{
		store:       st,
		cache:       cache,
		throttleTTL: ExtractHealthOKThrottleTTL,
		nowFn:       time.Now,
	}
}

func (t *ExtractHealthTracker) SetNowFunc(fn func() time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if fn == nil {
		t.nowFn = time.Now
		return
	}
	t.nowFn = fn
}

func (t *ExtractHealthTracker) SetThrottleTTL(d time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if d > 0 {
		t.throttleTTL = d
	}
}

func (t *ExtractHealthTracker) nowLocked() time.Time {
	if t.nowFn != nil {
		return t.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (t *ExtractHealthTracker) loadRecordLocked(ctx context.Context) (store.MemoryExtractHealthRecord, error) {
	if t.store == nil {
		return store.MemoryExtractHealthRecord{}, nil
	}
	return LoadExtractHealthRecord(ctx, t.store)
}

func (t *ExtractHealthTracker) saveRecordLocked(ctx context.Context, rec store.MemoryExtractHealthRecord) error {
	if t.store == nil {
		return nil
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = t.store.SetSetting(ctx, SettingKeyMemoryExtractHealth, raw)
	return err
}

// GetRecord loads the persisted MemoryExtractHealthRecord.
func (t *ExtractHealthTracker) GetRecord(ctx context.Context) (store.MemoryExtractHealthRecord, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.loadRecordLocked(ctx)
}

// GetDTO returns the D6-compliant Admin System UI DTO.
func (t *ExtractHealthTracker) GetDTO(ctx context.Context) (protocol.MemoryExtractHealthDTO, error) {
	rec, err := t.GetRecord(ctx)
	if err != nil {
		return protocol.MemoryExtractHealthDTO{}, err
	}
	return rec.ToDTO(), nil
}

// RecordSuccess updates extraction health on a successful run.
// When recovering from failures (consecutive_failures > 0) or on the very first success,
// it bypasses the 60s throttle and immediately writes cleared state to the store.
// Otherwise, it throttles DB writes via fairy:mem_extract_health:ok_throttle (TTL 60s).
func (t *ExtractHealthTracker) RecordSuccess(ctx context.Context) (store.MemoryExtractHealthRecord, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.nowLocked()
	rec, err := t.loadRecordLocked(ctx)
	if err != nil {
		return store.MemoryExtractHealthRecord{}, err
	}

	bypassThrottle := rec.ConsecutiveFailures > 0 || rec.LastSuccessAt == nil || rec.LastSuccessAt.IsZero()
	if !bypassThrottle && t.isOKThrottledLocked(ctx, now) {
		return rec, nil
	}

	ts := now
	rec.ConsecutiveFailures = 0
	rec.LastErrorCategory = ""
	rec.LastErrorSummary = ""
	rec.LastSuccessAt = &ts

	if err := t.saveRecordLocked(ctx, rec); err != nil {
		return store.MemoryExtractHealthRecord{}, err
	}
	t.markOKThrottleLocked(ctx, now)
	return rec, nil
}

// RecordFailure increments consecutive_failures and stores a strictly allowlisted sanitized Chinese summary.
func (t *ExtractHealthTracker) RecordFailure(ctx context.Context, extractErr error) (store.MemoryExtractHealthRecord, error) {
	_, category, summary := ClassifyExtractError(extractErr)

	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.nowLocked()
	rec, err := t.loadRecordLocked(ctx)
	if err != nil {
		return store.MemoryExtractHealthRecord{}, err
	}

	ts := now
	rec.ConsecutiveFailures++
	rec.LastErrorCategory = category
	rec.LastErrorSummary = summary
	rec.LastFailureAt = &ts

	if err := t.saveRecordLocked(ctx, rec); err != nil {
		return store.MemoryExtractHealthRecord{}, err
	}
	t.clearOKThrottleLocked(ctx)
	return rec, nil
}

// Reset immediately clears consecutive failure streaks and error summaries
// (called when an administrator updates extraction model configuration per D6).
func (t *ExtractHealthTracker) Reset(ctx context.Context) (store.MemoryExtractHealthRecord, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	rec, err := t.loadRecordLocked(ctx)
	if err != nil {
		return store.MemoryExtractHealthRecord{}, err
	}

	rec.ConsecutiveFailures = 0
	rec.LastErrorCategory = ""
	rec.LastErrorSummary = ""
	rec.LastFailureAt = nil

	if err := t.saveRecordLocked(ctx, rec); err != nil {
		return store.MemoryExtractHealthRecord{}, err
	}
	t.clearOKThrottleLocked(ctx)
	return rec, nil
}

func (t *ExtractHealthTracker) isOKThrottledLocked(ctx context.Context, now time.Time) bool {
	ttl := t.throttleTTL
	if ttl <= 0 {
		ttl = ExtractHealthOKThrottleTTL
	}
	if t.cache != nil {
		raw, ok, err := t.cache.GetKV(ctx, ExtractHealthOKThrottleKey)
		if err == nil && ok {
			if writtenAt, pErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(raw))); pErr == nil {
				return now.Sub(writtenAt) < ttl
			}
			return true
		}
		return false
	}
	if !t.lastOKWriteAt.IsZero() && now.Sub(t.lastOKWriteAt) < ttl {
		return true
	}
	return false
}

func (t *ExtractHealthTracker) markOKThrottleLocked(ctx context.Context, now time.Time) {
	ttl := t.throttleTTL
	if ttl <= 0 {
		ttl = ExtractHealthOKThrottleTTL
	}
	t.lastOKWriteAt = now
	if t.cache != nil {
		_ = t.cache.SetKV(ctx, ExtractHealthOKThrottleKey, []byte(now.UTC().Format(time.RFC3339Nano)), ttl)
	}
}

func (t *ExtractHealthTracker) clearOKThrottleLocked(ctx context.Context) {
	t.lastOKWriteAt = time.Time{}
	if t.cache != nil {
		_ = t.cache.DeleteKV(ctx, ExtractHealthOKThrottleKey)
	}
}

// LoadExtractHealthRecord loads system_settings['memory_extract_health'] with zero-value fallback.
func LoadExtractHealthRecord(ctx context.Context, st store.Store) (store.MemoryExtractHealthRecord, error) {
	if st == nil {
		return store.MemoryExtractHealthRecord{}, nil
	}
	rec, ok, err := st.GetSetting(ctx, SettingKeyMemoryExtractHealth)
	if err != nil || !ok || len(rec.ValueJSON) == 0 {
		return store.MemoryExtractHealthRecord{}, err
	}
	var parsed store.MemoryExtractHealthRecord
	if err := json.Unmarshal(rec.ValueJSON, &parsed); err != nil {
		return store.MemoryExtractHealthRecord{}, nil
	}
	return parsed, nil
}

// LoadExtractHealthDTO returns the D6 Admin System UI DTO directly from the store.
func LoadExtractHealthDTO(ctx context.Context, st store.Store) (protocol.MemoryExtractHealthDTO, error) {
	rec, err := LoadExtractHealthRecord(ctx, st)
	if err != nil {
		return protocol.MemoryExtractHealthDTO{}, err
	}
	return rec.ToDTO(), nil
}

// ResetMemoryExtractHealth resets persisted extraction failure state directly on store/cache.
func ResetMemoryExtractHealth(ctx context.Context, st store.Store, cache realtime.StateCache) error {
	tracker := NewExtractHealthTracker(st, cache)
	_, err := tracker.Reset(ctx)
	return err
}
