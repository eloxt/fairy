package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestExtractHealthTracker_ClassifyAndSanitizeNoSecretLeak(t *testing.T) {
	cases := []struct {
		name         string
		err          error
		wantKind     ExtractErrorKind
		wantCategory string
		wantContains string
	}{
		{
			name:         "auth 401 with secret key and URL",
			err:          errors.New("POST https://api.secret-internal.example/v1/chat?key=sk-live-SUPERSECRET123: api error 401 Bearer tok_abc999 invalid_api_key"),
			wantKind:     ExtractErrorKindProvider,
			wantCategory: "auth",
			wantContains: "401",
		},
		{
			name:         "auth 403 forbidden",
			err:          errors.New("api error 403 forbidden for https://proxy.internal/v1 Bearer sk-999"),
			wantKind:     ExtractErrorKindProvider,
			wantCategory: "auth",
			wantContains: "403",
		},
		{
			name:         "quota 402",
			err:          errors.New("api error 402 insufficient balance on account_id=acct_secret"),
			wantKind:     ExtractErrorKindProvider,
			wantCategory: "quota",
			wantContains: "402",
		},
		{
			name:         "rate limit typed error",
			err:          &llm.RateLimitError{Provider: string(protocol.ProviderOpenAICompat), StatusCode: 429, Detail: "too many requests sk-secret"},
			wantKind:     ExtractErrorKindProvider,
			wantCategory: "rate_limit",
			wantContains: "429",
		},
		{
			name:         "timeout error",
			err:          fmt.Errorf("stream failed: %w", context.DeadlineExceeded),
			wantKind:     ExtractErrorKindProvider,
			wantCategory: "timeout",
			wantContains: "超时",
		},
		{
			name:         "upstream 503",
			err:          errors.New("api error 503 service unavailable from https://upstream.local/internal"),
			wantKind:     ExtractErrorKindProvider,
			wantCategory: "upstream",
			wantContains: "异常",
		},
		{
			name:         "missing model config",
			err:          fmt.Errorf("%w: no enabled model", ErrExtractNoModel),
			wantKind:     ExtractErrorKindProvider,
			wantCategory: "config",
			wantContains: "未配置",
		},
		{
			name:         "parse error",
			err:          fmt.Errorf("%w: user said my password is foo", ErrExtractParse),
			wantKind:     ExtractErrorKindParse,
			wantCategory: "parse",
			wantContains: "格式解析",
		},
		{
			name:         "parse poison error",
			err:          ErrExtractParsePoison,
			wantKind:     ExtractErrorKindParse,
			wantCategory: "parse",
			wantContains: "隔离",
		},
	}

	forbiddenSubstrings := []string{
		"http://", "https://", "sk-", "Bearer", "tok_", "acct_", "password", "secret-internal", "upstream.local",
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, cat, summary := ClassifyExtractError(tc.err)
			if kind != tc.wantKind || cat != tc.wantCategory {
				t.Fatalf("ClassifyExtractError: got (%s, %s), want (%s, %s)", kind, cat, tc.wantKind, tc.wantCategory)
			}
			if !strings.Contains(summary, tc.wantContains) {
				t.Fatalf("expected summary %q to contain %q", summary, tc.wantContains)
			}
			for _, bad := range forbiddenSubstrings {
				if strings.Contains(summary, bad) {
					t.Fatalf("sanitized summary leaked forbidden token %q: %q", bad, summary)
				}
			}
		})
	}
}

func TestExtractHealthTracker_OKThrottleAndRecoveryBypassAndReset(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()
	tracker := NewExtractHealthTracker(st, cache)

	curNow := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	tracker.SetNowFunc(func() time.Time { return curNow })

	// 1. Initial state is "empty".
	dto, err := tracker.GetDTO(ctx)
	if err != nil {
		t.Fatalf("GetDTO initial: %v", err)
	}
	if dto.Status != protocol.MemoryExtractHealthEmpty || dto.ConsecutiveFailures != 0 || dto.LastErrorSummary != "" {
		t.Fatalf("unexpected initial DTO: %+v", dto)
	}

	// 2. First success writes immediately and sets fairy:mem_extract_health:ok_throttle.
	rec1, err := tracker.RecordSuccess(ctx)
	if err != nil {
		t.Fatalf("RecordSuccess #1: %v", err)
	}
	if rec1.LastSuccessAt == nil || !rec1.LastSuccessAt.Equal(curNow) {
		t.Fatalf("expected LastSuccessAt=%v, got %+v", curNow, rec1.LastSuccessAt)
	}
	if _, ok, _ := cache.GetKV(ctx, ExtractHealthOKThrottleKey); !ok {
		t.Fatalf("expected OK throttle key %s to be set in StateCache", ExtractHealthOKThrottleKey)
	}

	// 3. Second success within 60s is throttled (persisted timestamp stays at T0).
	curNow = curNow.Add(15 * time.Second)
	if _, err := tracker.RecordSuccess(ctx); err != nil {
		t.Fatalf("RecordSuccess #2: %v", err)
	}
	loaded, _ := LoadExtractHealthRecord(ctx, st)
	if loaded.LastSuccessAt == nil || !loaded.LastSuccessAt.Equal(time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("expected second success within 60s to be throttled, got LastSuccessAt=%v", loaded.LastSuccessAt)
	}

	// 4. Third success after 61s persists updated timestamp.
	curNow = time.Date(2026, 12, 28, 10, 1, 1, 0, time.UTC)
	if _, err := tracker.RecordSuccess(ctx); err != nil {
		t.Fatalf("RecordSuccess #3: %v", err)
	}
	loaded, _ = LoadExtractHealthRecord(ctx, st)
	if loaded.LastSuccessAt == nil || !loaded.LastSuccessAt.Equal(curNow) {
		t.Fatalf("expected success after 60s to write DB, got %v want %v", loaded.LastSuccessAt, curNow)
	}

	// 5. 1-2 transient failures keep status="ok" (since last_success_at != nil) and suppress summary;
	// 3rd failure enters "degraded" with sanitized summary.
	for i := 1; i <= 2; i++ {
		curNow = curNow.Add(5 * time.Second)
		if _, err := tracker.RecordFailure(ctx, errors.New("api error 403 secret-key")); err != nil {
			t.Fatalf("RecordFailure #%d: %v", i, err)
		}
		dto, _ = tracker.GetDTO(ctx)
		if dto.Status != protocol.MemoryExtractHealthOK || dto.ConsecutiveFailures != i || dto.LastErrorSummary != "" {
			t.Fatalf("after %d failures expected ok with empty summary, got %+v", i, dto)
		}
	}
	curNow = curNow.Add(5 * time.Second)
	if _, err := tracker.RecordFailure(ctx, errors.New("api error 403 https://secret.example/v1 Bearer sk-1234")); err != nil {
		t.Fatalf("RecordFailure #3: %v", err)
	}
	dto, _ = tracker.GetDTO(ctx)
	if dto.Status != protocol.MemoryExtractHealthDegraded || dto.ConsecutiveFailures != 3 || !strings.Contains(dto.LastErrorSummary, "403") {
		t.Fatalf("after 3 failures expected degraded DTO with 403 summary, got %+v", dto)
	}

	// 6. Recovery from degraded state bypasses throttle even if throttle key was somehow present!
	_ = cache.SetKV(ctx, ExtractHealthOKThrottleKey, []byte(curNow.Format(time.RFC3339Nano)), time.Minute)
	curNow = curNow.Add(2 * time.Second)
	if _, err := tracker.RecordSuccess(ctx); err != nil {
		t.Fatalf("RecordSuccess recovery: %v", err)
	}
	dto, _ = tracker.GetDTO(ctx)
	if dto.Status != protocol.MemoryExtractHealthOK || dto.ConsecutiveFailures != 0 || dto.LastErrorSummary != "" {
		t.Fatalf("expected immediate recovery to ok bypassing throttle, got %+v", dto)
	}

	// 7. Reset clears failures immediately.
	for i := 0; i < 3; i++ {
		_, _ = tracker.RecordFailure(ctx, errors.New("api error 429 rate limited"))
	}
	if _, err := tracker.Reset(ctx); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	dto, _ = tracker.GetDTO(ctx)
	if dto.ConsecutiveFailures != 0 || dto.LastErrorSummary != "" || dto.LastFailureAt != nil {
		t.Fatalf("expected Reset to clear failure state, got %+v", dto)
	}
}

func TestExtractHealthTracker_ConcurrentRaceSafety(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()
	tracker := NewExtractHealthTracker(st, cache)

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				switch (id + i) % 4 {
				case 0:
					_, _ = tracker.RecordSuccess(ctx)
				case 1:
					_, _ = tracker.RecordFailure(ctx, errors.New("api error 503"))
				case 2:
					_, _ = tracker.GetDTO(ctx)
				case 3:
					_, _ = tracker.Reset(ctx)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestService_CompleteOrCancelMemory_UserIsolationPinnedExemptAndRevision(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	svc := NewService(st, bus, nil)

	exp := time.Now().UTC().Add(48 * time.Hour)
	tmpComplete, _ := st.CreateMemory(ctx, store.Memory{
		ID: "mem-tmp-1", UserID: "user-1", Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "2026-12-30 预订东京机票", MemoryKind: store.MemoryKindEpisodic, ExpiresAt: &exp, Version: 1,
	})
	tmpCancel, _ := st.CreateMemory(ctx, store.Memory{
		ID: "mem-tmp-2", UserID: "user-1", Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "周五和客户吃晚饭", MemoryKind: store.MemoryKindEpisodic, Version: 1,
	})
	tmpPinned, _ := st.CreateMemory(ctx, store.Memory{
		ID: "mem-tmp-pinned", UserID: "user-1", Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "重要固定提醒", MemoryKind: store.MemoryKindEpisodic, IsPinned: true, ExpiresAt: &exp, Version: 1,
	})

	// 1. Cross-user isolation: user-2 cannot complete user-1's memory.
	if _, err := svc.CompleteOrCancelMemory(ctx, CompleteOrCancelInput{
		UserID: "user-2", TargetMemoryID: tmpComplete.ID, Action: store.MemoryActionComplete,
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on cross-user complete, got %v", err)
	}

	// 2. Pinned memory is exempt.
	pinOut, err := svc.CompleteOrCancelMemory(ctx, CompleteOrCancelInput{
		UserID: "user-1", TargetMemoryID: tmpPinned.ID, Action: store.MemoryActionComplete,
	})
	if err != nil || !pinOut.Skipped || pinOut.Reason != "pinned_exempt" {
		t.Fatalf("expected pinned_exempt skip, got out=%+v err=%v", pinOut, err)
	}
	stillPinned, _ := st.GetMemoryByID(ctx, "user-1", tmpPinned.ID)
	if stillPinned.Tier != protocol.MemoryTierHot || stillPinned.Status != protocol.MemoryStatusActive {
		t.Fatalf("pinned memory must remain active+hot, got %+v", stillPinned)
	}

	// 3. Complete cools down to cold+expired with valid_until and revision.
	trig := "msg-trigger-1"
	compOut, err := svc.CompleteOrCancelMemory(ctx, CompleteOrCancelInput{
		UserID: "user-1", TargetMemoryID: tmpComplete.ID, Action: store.MemoryActionComplete, TriggerMessageID: &trig,
	})
	if err != nil || compOut.Skipped {
		t.Fatalf("CompleteOrCancelMemory(complete): out=%+v err=%v", compOut, err)
	}
	gotComp, _ := st.GetMemoryByID(ctx, "user-1", tmpComplete.ID)
	if gotComp.Tier != protocol.MemoryTierCold || gotComp.Status != protocol.MemoryStatusExpired ||
		gotComp.ValidUntil == nil || gotComp.ArchivedReason != store.MemoryArchivedReasonCompleted {
		t.Fatalf("unexpected completed memory state: %+v", gotComp)
	}
	if compOut.Revision.Action != store.MemoryActionComplete || len(compOut.Revision.BeforeSnapshot) == 0 || len(compOut.Revision.AfterSnapshot) == 0 {
		t.Fatalf("expected complete revision with before/after snapshots, got %+v", compOut.Revision)
	}

	// 4. Cancel cools down with archived_reason="canceled".
	cancOut, err := svc.CompleteOrCancelMemory(ctx, CompleteOrCancelInput{
		UserID: "user-1", TargetMemoryID: tmpCancel.ID, Action: store.MemoryActionCancel, TriggerMessageID: &trig,
	})
	if err != nil || cancOut.Skipped {
		t.Fatalf("CompleteOrCancelMemory(cancel): out=%+v err=%v", cancOut, err)
	}
	gotCanc, _ := st.GetMemoryByID(ctx, "user-1", tmpCancel.ID)
	if gotCanc.Tier != protocol.MemoryTierCold || gotCanc.Status != protocol.MemoryStatusExpired ||
		gotCanc.ValidUntil == nil || gotCanc.ArchivedReason != store.MemoryArchivedReasonCanceled {
		t.Fatalf("unexpected canceled memory state: %+v", gotCanc)
	}
}
