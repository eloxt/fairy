package scheduler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type manualClock struct {
	mu sync.RWMutex
	t  time.Time
}

func newManualClock(t time.Time) *manualClock {
	return &manualClock{t: t.UTC()}
}

func (c *manualClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.t
}

func (c *manualClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t.UTC()
	c.mu.Unlock()
}

func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type stubTurnRunner struct {
	mu          sync.Mutex
	execFn      func(ctx context.Context, in ScheduledTurnInput) (ScheduledTurnResult, error)
	execCalls   int
	notices     []string
	noticeBotID []string
}

func (r *stubTurnRunner) ExecuteScheduledTurn(ctx context.Context, in ScheduledTurnInput) (ScheduledTurnResult, error) {
	r.mu.Lock()
	r.execCalls++
	fn := r.execFn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, in)
	}
	return ScheduledTurnResult{
		Status:             protocol.MessageStatusCompleted,
		AssistantMessageID: uuid.NewString(),
		Preview:            "ok",
	}, nil
}

func (r *stubTurnRunner) PostSystemAssistantMessage(_ context.Context, _, botID, content string) (protocol.MessageDTO, error) {
	r.mu.Lock()
	r.notices = append(r.notices, content)
	r.noticeBotID = append(r.noticeBotID, botID)
	r.mu.Unlock()
	return protocol.MessageDTO{
		ID:      uuid.NewString(),
		BotID:   botID,
		Role:    protocol.MessageRoleAssistant,
		Content: content,
		Status:  protocol.MessageStatusCompleted,
	}, nil
}

func (r *stubTurnRunner) ExecCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.execCalls
}

func (r *stubTurnRunner) Notices() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.notices...)
}

func seedUserAndBot(t *testing.T, st store.Store) (store.User, store.Bot) {
	t.Helper()
	ctx := context.Background()
	u, err := st.CreateUser(ctx, store.User{
		ID:           uuid.NewString(),
		Email:        "sched-user-" + uuid.NewString()[:8] + "@example.com",
		PasswordHash: "hash",
		Nickname:     "SchedUser",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	b, err := st.CreateBot(ctx, store.Bot{
		ID:          uuid.NewString(),
		UserID:      u.ID,
		Name:        "晨报助手",
		Avatar:      "sparkles",
		AvatarColor: "lavender",
	})
	if err != nil {
		t.Fatalf("create bot: %v", err)
	}
	return u, b
}

func TestRecurrenceCalc_AllKindsTimezonesDSTAndLeapYear(t *testing.T) {
	// 1. Invalid IANA timezones -> HTTP 400 ERR_VALIDATION.
	for _, badTZ := range []string{"", "Local", "Mars/Olympus", "UTC+8", "Asia/NotARealCity"} {
		_, _, err := LoadTimezone(badTZ)
		if err == nil {
			t.Fatalf("expected invalid timezone %q to fail", badTZ)
		}
		var appErr *httpx.AppError
		if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest || appErr.Code != protocol.ErrValidation {
			t.Fatalf("expected 400 ERR_VALIDATION for %q, got %v", badTZ, err)
		}
	}

	// 2. Minimum interval guard (< 1h rejected) & Cron/invalid kind rejected.
	if err := ValidateMinimumInterval(59 * time.Minute); err == nil {
		t.Fatalf("expected <1h interval to be rejected")
	}
	if err := ValidateMinimumInterval(time.Hour); err != nil {
		t.Fatalf("expected 1h interval to pass, got %v", err)
	}
	if _, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKind("*/5 * * * *"), TimeOfDay: "08:00", Timezone: "UTC"}, time.Now()); err == nil {
		t.Fatalf("expected cron string kind to be rejected")
	}

	// 3. Once schedule (future allowed, past/now rejected).
	base := time.Date(2026, 5, 10, 10, 0, 0, 0, time.UTC)
	future := base.Add(2 * time.Hour)
	gotOnce, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKindOnce, RunAt: &future, Timezone: "Asia/Shanghai"}, base)
	if err != nil || !gotOnce.Equal(future) {
		t.Fatalf("once future failed: got=%v err=%v", gotOnce, err)
	}
	past := base.Add(-time.Minute)
	if _, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKindOnce, RunAt: &past, Timezone: "Asia/Shanghai"}, base); err == nil {
		t.Fatalf("expected past once schedule to be rejected")
	}

	// 4. Daily in Asia/Shanghai (UTC+8): 2026-05-10 00:30 UTC == 08:30 CST -> 09:00 CST is 01:00 UTC same day; 08:00 CST is next day 00:00 UTC.
	shNow := time.Date(2026, 5, 10, 0, 30, 0, 0, time.UTC)
	gotDailySameDay, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKindDaily, TimeOfDay: "09:00", Timezone: "Asia/Shanghai"}, shNow)
	if err != nil || !gotDailySameDay.Equal(time.Date(2026, 5, 10, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("daily same day mismatch: got=%v err=%v", gotDailySameDay, err)
	}
	gotDailyNextDay, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKindDaily, TimeOfDay: "08:00", Timezone: "Asia/Shanghai"}, shNow)
	if err != nil || !gotDailyNextDay.Equal(time.Date(2026, 5, 11, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("daily next day mismatch: got=%v err=%v", gotDailyNextDay, err)
	}

	// 5. Weekdays: Friday 2026-05-15 10:00 UTC -> next 09:00 UTC weekday must be Monday 2026-05-18 09:00 UTC.
	fri := time.Date(2026, 5, 15, 10, 0, 0, 0, time.UTC)
	gotWD, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKindWeekdays, TimeOfDay: "09:00", Timezone: "UTC"}, fri)
	wantMon := time.Date(2026, 5, 18, 9, 0, 0, 0, time.UTC)
	if err != nil || !gotWD.Equal(wantMon) {
		t.Fatalf("weekdays Fri->Mon mismatch: got=%v want=%v err=%v", gotWD, wantMon, err)
	}

	// 6. Weekly multi-select (Wed=3, Sun=7, unordered + dup): from Mon 2026-05-11 08:00 UTC -> Wed 2026-05-13 18:30 UTC, then Sun 2026-05-17 18:30 UTC.
	mon := time.Date(2026, 5, 11, 8, 0, 0, 0, time.UTC)
	wSpec := RecurrenceSpec{Kind: protocol.ScheduleKindWeekly, TimeOfDay: "18:30", Weekdays: []int{7, 3, 3}, Timezone: "UTC"}
	gotW1, err := ComputeNextRun(wSpec, mon)
	wantWed := time.Date(2026, 5, 13, 18, 30, 0, 0, time.UTC)
	if err != nil || !gotW1.Equal(wantWed) {
		t.Fatalf("weekly first mismatch: got=%v want=%v err=%v", gotW1, wantWed, err)
	}
	gotW2, err := ComputeNextRun(wSpec, gotW1)
	wantSun := time.Date(2026, 5, 17, 18, 30, 0, 0, time.UTC)
	if err != nil || !gotW2.Equal(wantSun) {
		t.Fatalf("weekly second mismatch: got=%v want=%v err=%v", gotW2, wantSun, err)
	}

	// 7. Monthly short-month & leap-year clamping (day 31 + explicit last_day_of_month / -1).
	day31 := 31
	// Leap year 2024: Jan 31 10:00 -> Feb 29 09:00 UTC.
	gotLeapFeb, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKindMonthly, TimeOfDay: "09:00", DayOfMonth: &day31, Timezone: "UTC"},
		time.Date(2024, 1, 31, 10, 0, 0, 0, time.UTC))
	if err != nil || !gotLeapFeb.Equal(time.Date(2024, 2, 29, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("monthly leap Feb mismatch: got=%v err=%v", gotLeapFeb, err)
	}
	// Non-leap year 2025: Jan 31 10:00 -> Feb 28 09:00 UTC; then Mar 31; then Apr 30.
	gotNonLeapFeb, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKindMonthly, TimeOfDay: "09:00", DayOfMonth: &day31, Timezone: "UTC"},
		time.Date(2025, 1, 31, 10, 0, 0, 0, time.UTC))
	if err != nil || !gotNonLeapFeb.Equal(time.Date(2025, 2, 28, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("monthly non-leap Feb mismatch: got=%v err=%v", gotNonLeapFeb, err)
	}
	gotApr30, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKindMonthly, TimeOfDay: "09:00", DayOfMonth: &day31, Timezone: "UTC"},
		time.Date(2025, 3, 31, 10, 0, 0, 0, time.UTC))
	if err != nil || !gotApr30.Equal(time.Date(2025, 4, 30, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("monthly Apr 30 clamp mismatch: got=%v err=%v", gotApr30, err)
	}
	// Explicit last_day_of_month and alias day_of_month=-1.
	negOne := -1
	gotLastDay, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKindMonthly, TimeOfDay: "20:00", DayOfMonth: &negOne, Timezone: "UTC"},
		time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || !gotLastDay.Equal(time.Date(2026, 4, 30, 20, 0, 0, 0, time.UTC)) {
		t.Fatalf("monthly last day alias (-1) mismatch: got=%v err=%v", gotLastDay, err)
	}

	// 8. DST Spring-Forward gap: America/New_York 2026-03-08 02:00 EST -> 03:00 EDT (07:00 UTC).
	// A daily 02:30 NY schedule after 2026-03-08 06:00 UTC (01:00 EST) must land at 03:00 EDT (07:00 UTC).
	dstSpringAfter := time.Date(2026, 3, 8, 6, 0, 0, 0, time.UTC)
	gotSpring, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKindDaily, TimeOfDay: "02:30", Timezone: "America/New_York"}, dstSpringAfter)
	wantSpring := time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)
	if err != nil || !gotSpring.Equal(wantSpring) {
		t.Fatalf("DST spring-forward mismatch: got=%v want=%v err=%v", gotSpring, wantSpring, err)
	}

	// 9. DST Fall-Back repeated hour: America/New_York 2026-11-01 01:30 occurs twice (05:30 UTC EDT & 06:30 UTC EST).
	// Must select the FIRST occurrence (05:30 UTC EDT), and once past 05:31 UTC advance to 2026-11-02 01:30 EST (06:30 UTC) — zero double-firing!
	dstFallAfter := time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC) // 01:00 EDT
	gotFall1, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKindDaily, TimeOfDay: "01:30", Timezone: "America/New_York"}, dstFallAfter)
	wantFall1 := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)
	if err != nil || !gotFall1.Equal(wantFall1) {
		t.Fatalf("DST fall-back first occurrence mismatch: got=%v want=%v err=%v", gotFall1, wantFall1, err)
	}
	gotFall2, err := ComputeNextRun(RecurrenceSpec{Kind: protocol.ScheduleKindDaily, TimeOfDay: "01:30", Timezone: "America/New_York"}, gotFall1.Add(time.Minute))
	wantFall2 := time.Date(2026, 11, 2, 6, 30, 0, 0, time.UTC)
	if err != nil || !gotFall2.Equal(wantFall2) {
		t.Fatalf("DST fall-back next day mismatch: got=%v want=%v err=%v", gotFall2, wantFall2, err)
	}
	// Verify both repeated wall instants map to the identical recurring WindowKey.
	wk1 := WindowKey(protocol.ScheduleKindDaily, wantFall1, "America/New_York")
	wk2 := WindowKey(protocol.ScheduleKindDaily, wantFall1.Add(time.Hour), "America/New_York")
	if wk1 != wk2 || wk1 != "2026-11-01T01:30@America/New_York" {
		t.Fatalf("expected identical fall-back window keys, got wk1=%q wk2=%q", wk1, wk2)
	}
}

func TestScheduler_ConcurrentIdempotencyWindowKey(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	user, bot := seedUserAndBot(t, st)

	var execCount atomic.Int32
	runner := &stubTurnRunner{
		execFn: func(_ context.Context, _ ScheduledTurnInput) (ScheduledTurnResult, error) {
			execCount.Add(1)
			time.Sleep(15 * time.Millisecond)
			return ScheduledTurnResult{
				Status:             protocol.MessageStatusCompleted,
				AssistantMessageID: uuid.NewString(),
				Preview:            "晨报已生成",
			}, nil
		},
	}

	clk := newManualClock(time.Date(2026, 6, 1, 7, 50, 0, 0, time.UTC))
	svc := NewService(st, bus, runner)
	svc.SetClock(clk)

	created, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
		BotID:       bot.ID,
		Title:       "每日晨报",
		Instruction: "汇总今日待办",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "08:00",
		Timezone:    "UTC",
	}, "ui", "")
	if err != nil {
		t.Fatalf("create schedule: %v", err)
	}

	// Move clock to due time (08:00:05 UTC).
	clk.Set(time.Date(2026, 6, 1, 8, 0, 5, 0, time.UTC))

	// Race 12 concurrent scheduler ticks simultaneously.
	const workers = 12
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			if err := svc.Tick(ctx); err != nil {
				t.Errorf("tick failed: %v", err)
			}
		}()
	}
	wg.Wait()

	if got := execCount.Load(); got != 1 {
		t.Fatalf("expected exactly 1 execution under concurrency, got %d", got)
	}
	runs, err := st.ListScheduleRuns(ctx, created.ID, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected exactly 1 schedule_run row, got len=%d err=%v", len(runs), err)
	}
	if runs[0].Status != protocol.ScheduleRunStatusSucceeded {
		t.Fatalf("expected succeeded run, got %s", runs[0].Status)
	}
}

func TestScheduler_CatchupPolicyMatrix(t *testing.T) {
	ctx := context.Background()

	t.Run("recurring_within_15m_catches_up_once", func(t *testing.T) {
		st := store.NewMemoryStore()
		bus := realtime.NewMemoryBus()
		user, bot := seedUserAndBot(t, st)
		runner := &stubTurnRunner{}
		clk := newManualClock(time.Date(2026, 6, 1, 7, 0, 0, 0, time.UTC))
		svc := NewService(st, bus, runner)
		svc.SetClock(clk)

		sc, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
			BotID: bot.ID, Title: "早安", Instruction: "发送早安", Kind: protocol.ScheduleKindDaily, TimeOfDay: "08:00", Timezone: "UTC",
		}, "ui", "")
		if err != nil {
			t.Fatalf("create: %v", err)
		}

		// Server wakes up 10m late (<= 15m).
		clk.Set(time.Date(2026, 6, 1, 8, 10, 0, 0, time.UTC))
		if err := svc.Tick(ctx); err != nil {
			t.Fatalf("tick: %v", err)
		}
		if runner.ExecCount() != 1 {
			t.Fatalf("expected 1 catchup execution, got %d", runner.ExecCount())
		}
		updated, _ := st.GetScheduleByID(ctx, user.ID, sc.ID)
		wantNext := time.Date(2026, 6, 2, 8, 0, 0, 0, time.UTC)
		if updated.NextRunAt == nil || !updated.NextRunAt.Equal(wantNext) {
			t.Fatalf("expected next_run_at=%v, got %v", wantNext, updated.NextRunAt)
		}
	})

	t.Run("recurring_over_15m_skips_without_storm", func(t *testing.T) {
		st := store.NewMemoryStore()
		bus := realtime.NewMemoryBus()
		user, bot := seedUserAndBot(t, st)
		runner := &stubTurnRunner{}
		clk := newManualClock(time.Date(2026, 6, 1, 7, 0, 0, 0, time.UTC))
		svc := NewService(st, bus, runner)
		svc.SetClock(clk)

		sc, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
			BotID: bot.ID, Title: "早安", Instruction: "发送早安", Kind: protocol.ScheduleKindDaily, TimeOfDay: "08:00", Timezone: "UTC",
		}, "ui", "")
		if err != nil {
			t.Fatalf("create: %v", err)
		}

		// Server was down 3 days + 3 hours -> must skip and jump cleanly to future slot (June 5 08:00), 0 LLM calls.
		clk.Set(time.Date(2026, 6, 4, 11, 0, 0, 0, time.UTC))
		if err := svc.Tick(ctx); err != nil {
			t.Fatalf("tick: %v", err)
		}
		if runner.ExecCount() != 0 {
			t.Fatalf("expected 0 executions for >15m missed recurring, got %d", runner.ExecCount())
		}
		updated, _ := st.GetScheduleByID(ctx, user.ID, sc.ID)
		wantNext := time.Date(2026, 6, 5, 8, 0, 0, 0, time.UTC)
		if updated.NextRunAt == nil || !updated.NextRunAt.Equal(wantNext) {
			t.Fatalf("expected next_run_at=%v, got %v", wantNext, updated.NextRunAt)
		}
		runs, _ := st.ListScheduleRuns(ctx, sc.ID, 5)
		if len(runs) != 1 || runs[0].Status != protocol.ScheduleRunStatusSkipped {
			t.Fatalf("expected 1 skipped run, got %+v", runs)
		}
	})

	t.Run("once_within_15m_runs_and_completes", func(t *testing.T) {
		st := store.NewMemoryStore()
		bus := realtime.NewMemoryBus()
		user, bot := seedUserAndBot(t, st)
		runner := &stubTurnRunner{}
		clk := newManualClock(time.Date(2026, 6, 1, 7, 0, 0, 0, time.UTC))
		svc := NewService(st, bus, runner)
		svc.SetClock(clk)

		runAt := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
		sc, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
			BotID: bot.ID, Title: "交房租", Instruction: "提醒我交房租", Kind: protocol.ScheduleKindOnce, RunAt: &runAt, Timezone: "Asia/Shanghai",
		}, "ui", "")
		if err != nil {
			t.Fatalf("create: %v", err)
		}

		clk.Set(runAt.Add(12 * time.Minute))
		if err := svc.Tick(ctx); err != nil {
			t.Fatalf("tick: %v", err)
		}
		if runner.ExecCount() != 1 {
			t.Fatalf("expected 1 execution, got %d", runner.ExecCount())
		}
		updated, _ := st.GetScheduleByID(ctx, user.ID, sc.ID)
		if updated.Status != protocol.ScheduleStatusCompleted || updated.NextRunAt != nil {
			t.Fatalf("expected completed once schedule, got status=%s next=%v", updated.Status, updated.NextRunAt)
		}
	})

	t.Run("once_15m_to_24h_posts_gentle_late_notice_zero_llm", func(t *testing.T) {
		st := store.NewMemoryStore()
		bus := realtime.NewMemoryBus()
		user, bot := seedUserAndBot(t, st)
		runner := &stubTurnRunner{}
		clk := newManualClock(time.Date(2026, 6, 1, 7, 0, 0, 0, time.UTC))
		svc := NewService(st, bus, runner)
		svc.SetClock(clk)

		// Subscribe to user SSE bus to verify schedule_triggered late_noticed event.
		sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(user.ID))
		if err != nil {
			t.Fatalf("subscribe user events: %v", err)
		}
		defer sub.Close()
		evCh := sub.Messages()

		// 01:00 UTC == 09:00 Asia/Shanghai.
		runAt := time.Date(2026, 6, 2, 1, 0, 0, 0, time.UTC)
		sc, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
			BotID: bot.ID, Title: "给妈妈打电话", Instruction: "记得给妈妈打个电话", Kind: protocol.ScheduleKindOnce, RunAt: &runAt, Timezone: "Asia/Shanghai",
		}, "ui", "")
		if err != nil {
			t.Fatalf("create: %v", err)
		}

		// Wake up 2 hours late (15m < 2h <= 24h).
		clk.Set(runAt.Add(2 * time.Hour))
		if err := svc.Tick(ctx); err != nil {
			t.Fatalf("tick: %v", err)
		}

		if runner.ExecCount() != 0 {
			t.Fatalf("PM rule violated: LLM/TurnRunner MUST NOT be invoked for 15m..24h missed once schedule, got %d", runner.ExecCount())
		}
		notices := runner.Notices()
		if len(notices) != 1 || !strings.Contains(notices[0], "原定 09:00 的提醒因服务维护未能准点送达：记得给妈妈打个电话") {
			t.Fatalf("unexpected late notice: %+v", notices)
		}
		updated, _ := st.GetScheduleByID(ctx, user.ID, sc.ID)
		if updated.Status != protocol.ScheduleStatusCompleted {
			t.Fatalf("expected completed status, got %s", updated.Status)
		}
		runs, _ := st.ListScheduleRuns(ctx, sc.ID, 5)
		if len(runs) != 1 || runs[0].Status != protocol.ScheduleRunStatusLateNoticed {
			t.Fatalf("expected late_noticed run, got %+v", runs)
		}

		// Verify schedule_triggered event arrived with late_noticed=true.
		foundTriggered := false
		deadline := time.After(500 * time.Millisecond)
		for !foundTriggered {
			select {
			case raw := <-evCh:
				if strings.Contains(string(raw), `"schedule_triggered"`) && strings.Contains(string(raw), `"late_noticed":true`) {
					foundTriggered = true
				}
			case <-deadline:
				t.Fatalf("timed out waiting for schedule_triggered late_noticed SSE event")
			}
		}
	})

	t.Run("once_over_24h_silently_completes_zero_messages", func(t *testing.T) {
		st := store.NewMemoryStore()
		bus := realtime.NewMemoryBus()
		user, bot := seedUserAndBot(t, st)
		runner := &stubTurnRunner{}
		clk := newManualClock(time.Date(2026, 6, 1, 7, 0, 0, 0, time.UTC))
		svc := NewService(st, bus, runner)
		svc.SetClock(clk)

		runAt := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
		sc, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
			BotID: bot.ID, Title: "过期提醒", Instruction: "很早就过期了", Kind: protocol.ScheduleKindOnce, RunAt: &runAt, Timezone: "UTC",
		}, "ui", "")
		if err != nil {
			t.Fatalf("create: %v", err)
		}

		// Wake up 25 hours late (> 24h).
		clk.Set(runAt.Add(25 * time.Hour))
		if err := svc.Tick(ctx); err != nil {
			t.Fatalf("tick: %v", err)
		}
		if runner.ExecCount() != 0 {
			t.Fatalf("expected 0 LLM calls, got %d", runner.ExecCount())
		}
		if len(runner.Notices()) != 0 {
			t.Fatalf("expected 0 timeline notices for >24h missed once schedule, got %+v", runner.Notices())
		}
		updated, _ := st.GetScheduleByID(ctx, user.ID, sc.ID)
		if updated.Status != protocol.ScheduleStatusCompleted {
			t.Fatalf("expected completed status, got %s", updated.Status)
		}
		runs, _ := st.ListScheduleRuns(ctx, sc.ID, 5)
		if len(runs) != 1 || runs[0].Status != protocol.ScheduleRunStatusSkipped {
			t.Fatalf("expected skipped run, got %+v", runs)
		}
	})
}

func TestScheduler_SingleFlightBusyBackoffAndRecovery(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	user, bot := seedUserAndBot(t, st)

	var attempts atomic.Int32
	runner := &stubTurnRunner{
		execFn: func(_ context.Context, _ ScheduledTurnInput) (ScheduledTurnResult, error) {
			n := attempts.Add(1)
			if n <= 3 {
				return ScheduledTurnResult{Status: protocol.MessageStatusFailed},
					httpx.NewError(http.StatusConflict, protocol.ErrBotBusy, "bot is busy")
			}
			return ScheduledTurnResult{
				Status:             protocol.MessageStatusCompleted,
				AssistantMessageID: uuid.NewString(),
				Preview:            "恢复后执行成功",
			}, nil
		},
	}

	clk := newManualClock(time.Date(2026, 6, 1, 7, 50, 0, 0, time.UTC))
	svc := NewService(st, bus, runner)
	svc.SetClock(clk)

	sc, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
		BotID: bot.ID, Title: "繁忙退避测试", Instruction: "测试单飞退避", Kind: protocol.ScheduleKindDaily, TimeOfDay: "08:00", Timezone: "UTC",
	}, "ui", "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// Attempt 1 at 08:00:00 -> busy -> backoff 15s (retry_after = 08:00:15).
	clk.Set(time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC))
	if err := svc.Tick(ctx); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	runs, _ := st.ListScheduleRuns(ctx, sc.ID, 5)
	if len(runs) != 1 || runs[0].Status != protocol.ScheduleRunStatusQueued || runs[0].BackoffAttempts != 1 {
		t.Fatalf("expected queued backoff_attempts=1, got %+v", runs)
	}
	if runs[0].RetryAfter == nil || !runs[0].RetryAfter.Equal(clk.Now().Add(15*time.Second)) {
		t.Fatalf("expected 15s backoff, got %v", runs[0].RetryAfter)
	}

	// 10s later (before retry_after): must NOT retry yet.
	clk.Advance(10 * time.Second)
	if err := svc.Tick(ctx); err != nil {
		t.Fatalf("tick premature: %v", err)
	}
	if attempts.Load() != 1 {
		t.Fatalf("should not retry before retry_after, attempts=%d", attempts.Load())
	}

	// +5s (08:00:15) -> Attempt 2 busy -> backoff 30s (08:00:45).
	clk.Advance(5 * time.Second)
	_ = svc.Tick(ctx)
	runs, _ = st.ListScheduleRuns(ctx, sc.ID, 5)
	if runs[0].BackoffAttempts != 2 || !runs[0].RetryAfter.Equal(clk.Now().Add(30*time.Second)) {
		t.Fatalf("expected 30s backoff on attempt 2, got %+v", runs[0])
	}

	// +30s (08:00:45) -> Attempt 3 busy -> backoff 60s (08:01:45).
	clk.Advance(30 * time.Second)
	_ = svc.Tick(ctx)
	runs, _ = st.ListScheduleRuns(ctx, sc.ID, 5)
	if runs[0].BackoffAttempts != 3 || !runs[0].RetryAfter.Equal(clk.Now().Add(60*time.Second)) {
		t.Fatalf("expected 60s backoff on attempt 3, got %+v", runs[0])
	}

	// Verify consecutive_failures was NEVER incremented during busy backoffs.
	curSc, _ := st.GetScheduleByID(ctx, user.ID, sc.ID)
	if curSc.ConsecutiveFailures != 0 || curSc.Status != protocol.ScheduleStatusActive {
		t.Fatalf("busy conflict must not count as failure: failures=%d status=%s", curSc.ConsecutiveFailures, curSc.Status)
	}

	// +60s (08:01:45) -> Attempt 4 succeeds!
	clk.Advance(60 * time.Second)
	_ = svc.Tick(ctx)
	runs, _ = st.ListScheduleRuns(ctx, sc.ID, 5)
	if runs[0].Status != protocol.ScheduleRunStatusSucceeded {
		t.Fatalf("expected succeeded after recovery, got %s", runs[0].Status)
	}
}

func TestScheduler_ConsecutiveFailuresAutoPauseAndReenableReset(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	user, bot := seedUserAndBot(t, st)

	runner := &stubTurnRunner{
		execFn: func(_ context.Context, _ ScheduledTurnInput) (ScheduledTurnResult, error) {
			return ScheduledTurnResult{
				Status:       protocol.MessageStatusFailed,
				ErrorMessage: "upstream LLM 503 unavailable",
			}, errors.New("upstream LLM 503 unavailable")
		},
	}

	clk := newManualClock(time.Date(2026, 6, 1, 7, 0, 0, 0, time.UTC))
	svc := NewService(st, bus, runner)
	svc.SetClock(clk)

	sc, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
		BotID: bot.ID, Title: "周报汇总", Instruction: "整理周报", Kind: protocol.ScheduleKindDaily, TimeOfDay: "08:00", Timezone: "UTC",
	}, "ui", "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// Failure 1 (June 1 08:00)
	clk.Set(time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC))
	_ = svc.Tick(ctx)
	cur, _ := st.GetScheduleByID(ctx, user.ID, sc.ID)
	if cur.ConsecutiveFailures != 1 || cur.Status != protocol.ScheduleStatusActive {
		t.Fatalf("after failure 1 expected active/1, got %s/%d", cur.Status, cur.ConsecutiveFailures)
	}

	// Failure 2 (June 2 08:00)
	clk.Set(time.Date(2026, 6, 2, 8, 0, 0, 0, time.UTC))
	_ = svc.Tick(ctx)
	cur, _ = st.GetScheduleByID(ctx, user.ID, sc.ID)
	if cur.ConsecutiveFailures != 2 || cur.Status != protocol.ScheduleStatusActive {
		t.Fatalf("after failure 2 expected active/2, got %s/%d", cur.Status, cur.ConsecutiveFailures)
	}

	// Failure 3 (June 3 08:00) -> auto-pause + timeline notice.
	clk.Set(time.Date(2026, 6, 3, 8, 0, 0, 0, time.UTC))
	_ = svc.Tick(ctx)
	cur, _ = st.GetScheduleByID(ctx, user.ID, sc.ID)
	if cur.ConsecutiveFailures != 3 || cur.Status != protocol.ScheduleStatusPaused || cur.NextRunAt != nil {
		t.Fatalf("after failure 3 expected paused/3/nil next_run, got status=%s failures=%d next=%v", cur.Status, cur.ConsecutiveFailures, cur.NextRunAt)
	}
	if !strings.Contains(cur.PauseReason, "连续失败 3 次已自动暂停") {
		t.Fatalf("unexpected pause_reason: %q", cur.PauseReason)
	}
	notices := runner.Notices()
	if len(notices) != 1 || !strings.Contains(notices[0], "周报汇总") || !strings.Contains(notices[0], "已自动暂停") {
		t.Fatalf("expected auto-pause timeline notice, got %+v", notices)
	}

	// Re-enable -> consecutive_failures resets to 0, pause_reason cleared, next_run_at recalculated.
	active := protocol.ScheduleStatusActive
	reenabled, err := svc.UpdateSchedule(ctx, user.ID, sc.ID, protocol.UpdateScheduleRequest{Status: &active})
	if err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	if reenabled.Status != protocol.ScheduleStatusActive || reenabled.ConsecutiveFailures != 0 || reenabled.PauseReason != "" {
		t.Fatalf("expected clean reset on re-enable, got %+v", reenabled)
	}
	wantNext := time.Date(2026, 6, 4, 8, 0, 0, 0, time.UTC)
	if reenabled.NextRunAt == nil || !reenabled.NextRunAt.Equal(wantNext) {
		t.Fatalf("expected next_run_at=%v after re-enable, got %v", wantNext, reenabled.NextRunAt)
	}
}

func TestScheduler_ActiveCapAndGracefulShutdown(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	user, bot := seedUserAndBot(t, st)
	clk := newManualClock(time.Date(2026, 6, 1, 7, 0, 0, 0, time.UTC))
	svc := NewService(st, bus, &stubTurnRunner{})
	svc.SetClock(clk)
	svc.SetIntervals(20*time.Millisecond, 20*time.Millisecond)

	// Create 20 active schedules (default policy limit).
	var firstID string
	for i := 0; i < 20; i++ {
		dto, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
			BotID:       bot.ID,
			Title:       "提醒",
			Instruction: "测试上限",
			Kind:        protocol.ScheduleKindDaily,
			TimeOfDay:   "09:00",
			Timezone:    "UTC",
		}, "ui", "")
		if err != nil {
			t.Fatalf("create #%d failed: %v", i+1, err)
		}
		if i == 0 {
			firstID = dto.ID
		}
	}

	// 21st must fail with 400 ERR_VALIDATION.
	_, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
		BotID:       bot.ID,
		Title:       "超出上限",
		Instruction: "应被拦截",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "10:00",
		Timezone:    "UTC",
	}, "ui", "")
	if err == nil {
		t.Fatalf("expected 21st active schedule to be rejected")
	}

	// Pause one -> creating a new active schedule succeeds.
	paused := protocol.ScheduleStatusPaused
	if _, err := svc.UpdateSchedule(ctx, user.ID, firstID, protocol.UpdateScheduleRequest{Status: &paused}); err != nil {
		t.Fatalf("pause first: %v", err)
	}
	if _, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
		BotID:       bot.ID,
		Title:       "补位提醒",
		Instruction: "允许创建",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "10:00",
		Timezone:    "UTC",
	}, "ui", ""); err != nil {
		t.Fatalf("expected creation after pausing one to succeed, got %v", err)
	}

	// Verify Run(ctx) exits cleanly on ctx.Done() with zero goroutine leaks.
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		svc.Run(runCtx)
		close(done)
	}()
	time.Sleep(60 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("scheduler.Run did not exit promptly after context cancel")
	}
}

func TestScheduler_ConcurrentCreateActiveCapNoTOCTOU(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	user, bot := seedUserAndBot(t, st)
	clk := newManualClock(time.Date(2026, 6, 1, 7, 0, 0, 0, time.UTC))
	svc := NewService(st, bus, &stubTurnRunner{})
	svc.SetClock(clk)

	// Configure policy cap = 5.
	if _, err := st.SetSetting(ctx, "schedule_policy", []byte(`{"max_active_per_user":5,"catchup_window_minutes":15,"once_late_notice_max_hours":24,"max_consecutive_failures":3}`)); err != nil {
		t.Fatalf("set policy: %v", err)
	}

	const totalAttempts = 16
	var (
		succeeded atomic.Int32
		rejected  atomic.Int32
		wg        sync.WaitGroup
	)
	wg.Add(totalAttempts)
	for i := 0; i < totalAttempts; i++ {
		go func() {
			defer wg.Done()
			_, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
				BotID:       bot.ID,
				Title:       "并发上限测试",
				Instruction: "验证原子锁防 TOCTOU",
				Kind:        protocol.ScheduleKindDaily,
				TimeOfDay:   "09:00",
				Timezone:    "UTC",
			}, "ui", "")
			if err == nil {
				succeeded.Add(1)
			} else {
				rejected.Add(1)
			}
		}()
	}
	wg.Wait()

	if succeeded.Load() != 5 || rejected.Load() != totalAttempts-5 {
		t.Fatalf("expected exactly 5 succeeded and %d rejected under concurrency, got ok=%d rej=%d",
			totalAttempts-5, succeeded.Load(), rejected.Load())
	}
	activeCount, err := st.CountActiveSchedules(ctx, user.ID)
	if err != nil || activeCount != 5 {
		t.Fatalf("expected activeCount=5, got %d err=%v", activeCount, err)
	}
}

func TestScheduler_DuplicateWindowConflictSkipsCleanlyWithoutHotLoop(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	user, bot := seedUserAndBot(t, st)
	runner := &stubTurnRunner{}
	clk := newManualClock(time.Date(2026, 6, 1, 7, 50, 0, 0, time.UTC))
	svc := NewService(st, bus, runner)
	svc.SetClock(clk)

	sc, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
		BotID:       bot.ID,
		Title:       "冲突窗口测试",
		Instruction: "不重复触发",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "08:00",
		Timezone:    "UTC",
	}, "ui", "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// Pre-seed the exact (schedule_id, window_key) as already completed.
	dueAt := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	wk := WindowKey(protocol.ScheduleKindDaily, dueAt, "UTC")
	if _, created, err := st.TryCreateScheduleRun(ctx, store.ScheduleRun{
		ID:           uuid.NewString(),
		ScheduleID:   sc.ID,
		UserID:       user.ID,
		BotID:        bot.ID,
		WindowKey:    wk,
		ScheduledFor: dueAt,
		Status:       protocol.ScheduleRunStatusSucceeded,
		CreatedAt:    dueAt,
		UpdatedAt:    dueAt,
	}); err != nil || !created {
		t.Fatalf("seed existing window run failed: created=%v err=%v", created, err)
	}

	// Clock arrives at 08:01 UTC -> conflict must skip execution AND advance next_run_at to June 2 08:00.
	clk.Set(time.Date(2026, 6, 1, 8, 1, 0, 0, time.UTC))
	if err := svc.Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if runner.ExecCount() != 0 {
		t.Fatalf("expected 0 executions on duplicate window conflict, got %d", runner.ExecCount())
	}
	updated, err := st.GetScheduleByID(ctx, user.ID, sc.ID)
	if err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	wantNext := time.Date(2026, 6, 2, 8, 0, 0, 0, time.UTC)
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(wantNext) {
		t.Fatalf("expected next_run_at advanced to %v on conflict to avoid hot loop, got %v", wantNext, updated.NextRunAt)
	}
}
