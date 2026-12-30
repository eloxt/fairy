package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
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
	sysEvents   []protocol.SystemEventDTO
	sysBotIDs   []string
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

func (r *stubTurnRunner) PostScheduleSystemEvent(_ context.Context, _, botID string, evt protocol.SystemEventDTO) (protocol.MessageDTO, error) {
	r.mu.Lock()
	r.sysEvents = append(r.sysEvents, evt)
	r.sysBotIDs = append(r.sysBotIDs, botID)
	r.mu.Unlock()
	cp := evt
	return protocol.MessageDTO{
		ID:          uuid.NewString(),
		BotID:       botID,
		Role:        protocol.MessageRoleSystemEvent,
		Status:      protocol.MessageStatusCompleted,
		SystemEvent: &cp,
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

func TestP1_1_DisabledUsersExpiredOnceDoNotStarveActiveUsers(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	clk := newManualClock(time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC))
	runner := &stubTurnRunner{}
	svc := NewService(st, bus, runner)
	svc.SetClock(clk)

	// Seed 25 disabled users each with an earlier expired `once` schedule (> dueBatchSize=20).
	disabledUser, disabledBot := seedUserAndBot(t, st)
	if _, err := st.UpdateUserStatus(ctx, disabledUser.ID, protocol.UserStatusDisabled, nil, nil, false); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	for i := 0; i < 25; i++ {
		due := time.Date(2026, 7, 1, 8, i, 0, 0, time.UTC)
		if _, err := st.CreateSchedule(ctx, store.Schedule{
			UserID:      disabledUser.ID,
			BotID:       disabledBot.ID,
			Title:       "停用用户过期提醒",
			Instruction: "不应阻塞全局调度",
			Kind:        protocol.ScheduleKindOnce,
			RunAt:       &due,
			Timezone:    "UTC",
			Status:      protocol.ScheduleStatusActive,
			NextRunAt:   &due,
		}); err != nil {
			t.Fatalf("seed disabled schedule %d: %v", i, err)
		}
	}

	// Seed 1 active user with a LATER due schedule (08:55 UTC).
	activeUser, activeBot := seedUserAndBot(t, st)
	activeDue := time.Date(2026, 7, 1, 8, 55, 0, 0, time.UTC)
	activeSc, err := st.CreateSchedule(ctx, store.Schedule{
		UserID:      activeUser.ID,
		BotID:       activeBot.ID,
		Title:       "活跃用户晨报",
		Instruction: "必须准时送达",
		Kind:        protocol.ScheduleKindOnce,
		RunAt:       &activeDue,
		Timezone:    "UTC",
		Status:      protocol.ScheduleStatusActive,
		NextRunAt:   &activeDue,
	})
	if err != nil {
		t.Fatalf("seed active schedule: %v", err)
	}

	// Single Tick MUST execute the active user's schedule immediately without head-of-line starvation!
	if err := svc.Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if runner.ExecCount() != 1 {
		t.Fatalf("P1-1: expected active user's schedule executed on first tick (count=1), got %d", runner.ExecCount())
	}
	gotActive, _ := st.GetScheduleByID(ctx, activeUser.ID, activeSc.ID)
	if gotActive.Status != protocol.ScheduleStatusCompleted {
		t.Fatalf("expected active once schedule completed, got %s", gotActive.Status)
	}
}

func TestP1_1_DuplicateWindowOnceCompletesWithoutHotLoop(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	user, bot := seedUserAndBot(t, st)
	clk := newManualClock(time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC))
	runner := &stubTurnRunner{}
	svc := NewService(st, bus, runner)
	svc.SetClock(clk)

	// 1. Missed 15m..24h `once` with pre-existing duplicate window_key run -> must complete & clear next_run_at!
	dueLate := clk.Now().Add(-2 * time.Hour)
	scLate, err := st.CreateSchedule(ctx, store.Schedule{
		UserID: user.ID, BotID: bot.ID, Title: "重复迟到窗口", Instruction: "测重复窗口",
		Kind: protocol.ScheduleKindOnce, RunAt: &dueLate, Timezone: "UTC", Status: protocol.ScheduleStatusActive, NextRunAt: &dueLate,
	})
	if err != nil {
		t.Fatalf("create scLate: %v", err)
	}
	_, _, _ = st.TryCreateScheduleRun(ctx, store.ScheduleRun{
		ScheduleID: scLate.ID, UserID: user.ID, BotID: bot.ID,
		WindowKey: WindowKey(protocol.ScheduleKindOnce, dueLate, "UTC"), ScheduledFor: dueLate, Status: protocol.ScheduleRunStatusLateNoticed,
	})

	// 2. Missed >24h `once` with pre-existing duplicate window_key run -> must complete & clear next_run_at!
	dueOld := clk.Now().Add(-30 * time.Hour)
	scOld, err := st.CreateSchedule(ctx, store.Schedule{
		UserID: user.ID, BotID: bot.ID, Title: "重复超24h窗口", Instruction: "测超24h重复窗口",
		Kind: protocol.ScheduleKindOnce, RunAt: &dueOld, Timezone: "UTC", Status: protocol.ScheduleStatusActive, NextRunAt: &dueOld,
	})
	if err != nil {
		t.Fatalf("create scOld: %v", err)
	}
	_, _, _ = st.TryCreateScheduleRun(ctx, store.ScheduleRun{
		ScheduleID: scOld.ID, UserID: user.ID, BotID: bot.ID,
		WindowKey: WindowKey(protocol.ScheduleKindOnce, dueOld, "UTC"), ScheduledFor: dueOld, Status: protocol.ScheduleRunStatusSkipped,
	})

	if _, err := svc.ScanDueSchedules(ctx); err != nil {
		t.Fatalf("ScanDueSchedules: %v", err)
	}
	gotLate, _ := st.GetScheduleByID(ctx, user.ID, scLate.ID)
	if gotLate.Status != protocol.ScheduleStatusCompleted || gotLate.NextRunAt != nil {
		t.Fatalf("P1-1: expected duplicate 15m..24h once completed with nil next_run_at, got status=%s next=%v", gotLate.Status, gotLate.NextRunAt)
	}
	gotOld, _ := st.GetScheduleByID(ctx, user.ID, scOld.ID)
	if gotOld.Status != protocol.ScheduleStatusCompleted || gotOld.NextRunAt != nil {
		t.Fatalf("P1-1: expected duplicate >24h once completed with nil next_run_at, got status=%s next=%v", gotOld.Status, gotOld.NextRunAt)
	}
	// Neither schedule may appear in ListDueSchedules again.
	dueAfter, err := st.ListDueSchedules(ctx, clk.Now(), 20)
	if err != nil || len(dueAfter) != 0 {
		t.Fatalf("P1-1: expected 0 due schedules after duplicate once completion, got %d err=%v", len(dueAfter), err)
	}
}

func TestP1_2_UnattendedBlocksWriteScheduleToolsAllowsListAndInteractive(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	user, bot := seedUserAndBot(t, st)
	clk := newManualClock(time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC))
	svc := NewService(st, bus, &stubTurnRunner{})
	svc.SetClock(clk)
	tp := svc.NewToolProvider()

	interactiveCtx := agent.ExecutionContext{UserID: user.ID, BotID: bot.ID, Unattended: false, IsScheduled: false}
	unattendedCtx := agent.ExecutionContext{UserID: user.ID, BotID: bot.ID, Unattended: true, IsScheduled: true}
	schedOnlyCtx := agent.ExecutionContext{UserID: user.ID, BotID: bot.ID, Unattended: false, IsScheduled: true}

	// Definitions() must stay identical across contexts for Prompt Caching stability.
	d1, _ := json.Marshal(tp.Definitions(ctx, interactiveCtx))
	d2, _ := json.Marshal(tp.Definitions(ctx, unattendedCtx))
	if string(d1) != string(d2) {
		t.Fatalf("P1-2: tool Definitions() must remain static across interactive & unattended contexts")
	}

	// Seed one schedule via interactive mode -> must succeed!
	resCreate, err := tp.Execute(ctx, interactiveCtx, llm.ToolCall{
		ID:        "tc-1",
		Name:      "schedule_create",
		Arguments: json.RawMessage(`{"title":"交互提醒","instruction":"喝水","kind":"daily","time_of_day":"10:00","timezone":"UTC"}`),
	})
	if err != nil || resCreate.IsError {
		t.Fatalf("interactive schedule_create failed: err=%v res=%+v", err, resCreate)
	}
	var createdPayload struct {
		Schedule protocol.ScheduleDTO `json:"schedule"`
	}
	_ = json.Unmarshal([]byte(resCreate.Content), &createdPayload)
	existingID := createdPayload.Schedule.ID

	// Unattended & IsScheduled contexts MUST reject schedule_create, schedule_update, schedule_delete with 0 DB side effects!
	for _, uctx := range []agent.ExecutionContext{unattendedCtx, schedOnlyCtx} {
		for _, call := range []llm.ToolCall{
			{ID: "u-c", Name: "schedule_create", Arguments: json.RawMessage(`{"title":"注入提醒","instruction":"自我繁殖","kind":"daily","time_of_day":"11:00","timezone":"UTC"}`)},
			{ID: "u-u", Name: "schedule_update", Arguments: json.RawMessage(`{"schedule_id":"` + existingID + `","title":"被篡改"}`)},
			{ID: "u-d", Name: "schedule_delete", Arguments: json.RawMessage(`{"schedule_id":"` + existingID + `"}`)},
		} {
			res, execErr := tp.Execute(ctx, uctx, call)
			if execErr == nil || !res.IsError || !strings.Contains(res.Content, "Unattended") {
				t.Fatalf("P1-2: expected %s blocked in unattended/scheduled ctx, got err=%v res=%+v", call.Name, execErr, res)
			}
		}
		// Read-only schedule_list MUST still succeed!
		resList, listErr := tp.Execute(ctx, uctx, llm.ToolCall{ID: "u-l", Name: "schedule_list", Arguments: json.RawMessage(`{"scope":"bot"}`)})
		if listErr != nil || resList.IsError || !strings.Contains(resList.Content, existingID) {
			t.Fatalf("P1-2: expected schedule_list allowed in unattended ctx, got err=%v res=%+v", listErr, resList)
		}
	}

	// Verify DB was completely untouched by unattended attempts (still only 1 schedule with original title).
	list, err := svc.ListSchedules(ctx, user.ID, &bot.ID, true)
	if err != nil || len(list.Active) != 1 || list.Active[0].Title != "交互提醒" {
		t.Fatalf("P1-2: unattended calls leaked DB side effects: %+v err=%v", list, err)
	}

	// Interactive schedule_update and schedule_delete must succeed normally!
	if res, err := tp.Execute(ctx, interactiveCtx, llm.ToolCall{
		ID: "i-u", Name: "schedule_update", Arguments: json.RawMessage(`{"schedule_id":"` + existingID + `","title":"交互已改"}`),
	}); err != nil || res.IsError {
		t.Fatalf("interactive schedule_update failed: err=%v res=%+v", err, res)
	}
	if res, err := tp.Execute(ctx, interactiveCtx, llm.ToolCall{
		ID: "i-d", Name: "schedule_delete", Arguments: json.RawMessage(`{"schedule_id":"` + existingID + `"}`),
	}); err != nil || res.IsError {
		t.Fatalf("interactive schedule_delete failed: err=%v res=%+v", err, res)
	}
}

func TestP1_3_ConcurrentDeleteEditAndOnceRescheduleDuringExecution(t *testing.T) {
	ctx := context.Background()

	t.Run("concurrent_delete_never_resurrects_or_broadcasts_stale_upsert", func(t *testing.T) {
		st := store.NewMemoryStore()
		bus := realtime.NewMemoryBus()
		user, bot := seedUserAndBot(t, st)
		clk := newManualClock(time.Date(2026, 7, 1, 7, 50, 0, 0, time.UTC))

		started := make(chan struct{})
		release := make(chan struct{})
		runner := &stubTurnRunner{
			execFn: func(_ context.Context, _ ScheduledTurnInput) (ScheduledTurnResult, error) {
				close(started)
				<-release
				return ScheduledTurnResult{Status: protocol.MessageStatusCompleted, AssistantMessageID: uuid.NewString(), Preview: "done"}, nil
			},
		}
		svc := NewService(st, bus, runner)
		svc.SetClock(clk)

		sc, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
			BotID: bot.ID, Title: "删除竞态测试", Instruction: "执行中被删", Kind: protocol.ScheduleKindDaily, TimeOfDay: "08:00", Timezone: "UTC",
		}, "ui", "")
		if err != nil {
			t.Fatalf("create: %v", err)
		}

		clk.Set(time.Date(2026, 7, 1, 8, 0, 5, 0, time.UTC))
		if _, err := svc.ScanDueSchedules(ctx); err != nil {
			t.Fatalf("scan: %v", err)
		}

		sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(user.ID))
		if err != nil {
			t.Fatalf("subscribe: %v", err)
		}
		defer sub.Close()

		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = svc.ProcessQueuedRuns(ctx)
		}()

		<-started
		// User deletes schedule while run is actively executing!
		if err := svc.DeleteSchedule(ctx, user.ID, sc.ID); err != nil {
			t.Fatalf("DeleteSchedule: %v", err)
		}
		close(release)
		<-done

		// Row MUST remain deleted (never resurrected)!
		rawSc, err := st.GetScheduleByIDInternal(ctx, sc.ID)
		if err != nil || rawSc.Status != protocol.ScheduleStatusDeleted {
			t.Fatalf("P1-3: deleted schedule was resurrected! status=%s err=%v", rawSc.Status, err)
		}
		// Must NOT receive any non-deleted schedule_updated upsert event after the delete event!
		sawDelete := false
		deadline := time.After(150 * time.Millisecond)
	drainLoop:
		for {
			select {
			case raw := <-sub.Messages():
				var env protocol.UserEventEnvelope
				if json.Unmarshal(raw, &env) == nil && env.Event == protocol.UserEventScheduleUpdated {
					b, _ := json.Marshal(env.Data)
					var d protocol.ScheduleUpdatedEventData
					_ = json.Unmarshal(b, &d)
					if d.ScheduleID == sc.ID {
						if d.Deleted {
							sawDelete = true
						} else if sawDelete {
							t.Fatalf("P1-3: received stale non-deleted schedule_updated upsert after DeleteSchedule: %+v", d)
						}
					}
				}
			case <-deadline:
				break drainLoop
			}
		}
		if !sawDelete {
			t.Fatalf("expected delete schedule_updated event")
		}
	})

	t.Run("concurrent_edit_preserved_and_rescheduled_once_stays_active", func(t *testing.T) {
		st := store.NewMemoryStore()
		bus := realtime.NewMemoryBus()
		user, bot := seedUserAndBot(t, st)
		clk := newManualClock(time.Date(2026, 7, 1, 7, 50, 0, 0, time.UTC))

		started := make(chan struct{})
		release := make(chan struct{})
		runner := &stubTurnRunner{
			execFn: func(_ context.Context, _ ScheduledTurnInput) (ScheduledTurnResult, error) {
				close(started)
				<-release
				return ScheduledTurnResult{Status: protocol.MessageStatusCompleted, AssistantMessageID: uuid.NewString(), Preview: "ok"}, nil
			},
		}
		svc := NewService(st, bus, runner)
		svc.SetClock(clk)

		runAt1 := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
		sc, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
			BotID: bot.ID, Title: "旧标题", Instruction: "旧指令", Kind: protocol.ScheduleKindOnce, RunAt: &runAt1, Timezone: "UTC",
		}, "ui", "")
		if err != nil {
			t.Fatalf("create: %v", err)
		}

		clk.Set(runAt1.Add(5 * time.Second))
		if _, err := svc.ScanDueSchedules(ctx); err != nil {
			t.Fatalf("scan: %v", err)
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = svc.ProcessQueuedRuns(ctx)
		}()

		<-started
		// User edits title, instruction, AND reschedules this `once` reminder to tomorrow!
		newTitle := "用户新标题"
		newInstr := "用户新指令"
		futureRunAt := time.Date(2026, 7, 2, 10, 0, 0, 0, time.UTC)
		if _, err := svc.UpdateSchedule(ctx, user.ID, sc.ID, protocol.UpdateScheduleRequest{
			Title:       &newTitle,
			Instruction: &newInstr,
			RunAt:       &futureRunAt,
		}); err != nil {
			t.Fatalf("UpdateSchedule during run: %v", err)
		}
		close(release)
		<-done

		got, err := st.GetScheduleByID(ctx, user.ID, sc.ID)
		if err != nil {
			t.Fatalf("GetScheduleByID: %v", err)
		}
		if got.Title != newTitle || got.Instruction != newInstr {
			t.Fatalf("P1-3: concurrent user edit was clobbered: title=%q instr=%q", got.Title, got.Instruction)
		}
		if got.Status != protocol.ScheduleStatusActive || got.NextRunAt == nil || !got.NextRunAt.Equal(futureRunAt) {
			t.Fatalf("P1-3: rescheduled once reminder was prematurely completed or lost next_run_at: status=%s next=%v", got.Status, got.NextRunAt)
		}
	})
}

func TestP1_4_GracefulCancelRequeuesWithoutFailureAndStaleOrphanReclaim(t *testing.T) {
	ctx := context.Background()

	t.Run("ctx_cancel_mid_run_requeues_with_zero_failure_count", func(t *testing.T) {
		st := store.NewMemoryStore()
		bus := realtime.NewMemoryBus()
		user, bot := seedUserAndBot(t, st)
		clk := newManualClock(time.Date(2026, 7, 1, 7, 50, 0, 0, time.UTC))

		started := make(chan struct{})
		runner := &stubTurnRunner{
			execFn: func(turnCtx context.Context, _ ScheduledTurnInput) (ScheduledTurnResult, error) {
				close(started)
				<-turnCtx.Done()
				return ScheduledTurnResult{Status: protocol.MessageStatusFailed}, turnCtx.Err()
			},
		}
		svc := NewService(st, bus, runner)
		svc.SetClock(clk)

		sc, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
			BotID: bot.ID, Title: "停机中断测试", Instruction: "优雅停机重排", Kind: protocol.ScheduleKindDaily, TimeOfDay: "08:00", Timezone: "UTC",
		}, "ui", "")
		if err != nil {
			t.Fatalf("create: %v", err)
		}

		clk.Set(time.Date(2026, 7, 1, 8, 0, 5, 0, time.UTC))
		if _, err := svc.ScanDueSchedules(ctx); err != nil {
			t.Fatalf("scan: %v", err)
		}

		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = svc.ProcessQueuedRuns(runCtx)
		}()
		<-started
		cancel()
		<-done

		// Run MUST be requeued back to queued (not stuck in running or failed), and consecutive_failures MUST remain 0!
		runs, _ := st.ListScheduleRuns(ctx, sc.ID, 5)
		if len(runs) != 1 || runs[0].Status != protocol.ScheduleRunStatusQueued {
			t.Fatalf("P1-4: expected run requeued to queued on shutdown cancel, got %+v", runs)
		}
		gotSc, _ := st.GetScheduleByID(ctx, user.ID, sc.ID)
		if gotSc.ConsecutiveFailures != 0 || gotSc.Status != protocol.ScheduleStatusActive {
			t.Fatalf("P1-4: shutdown cancel must not increment consecutive_failures or pause schedule: status=%s failures=%d", gotSc.Status, gotSc.ConsecutiveFailures)
		}
	})

	t.Run("reclaim_stale_running_and_orphan_once_frees_active_quota", func(t *testing.T) {
		st := store.NewMemoryStore()
		bus := realtime.NewMemoryBus()
		user, bot := seedUserAndBot(t, st)
		now := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
		clk := newManualClock(now)
		svc := NewService(st, bus, &stubTurnRunner{})
		svc.SetClock(clk)

		// Set cap = 2 and fill BOTH slots with crashed/orphan `once` schedules (status=active, next_run_at=nil).
		_, _ = st.SetSetting(ctx, "schedule_policy", []byte(`{"max_active_per_user":2,"catchup_window_minutes":15,"once_late_notice_max_hours":24,"max_consecutive_failures":3}`))

		staleAt := now.Add(-15 * time.Minute)
		// Slot 1: orphan `once` whose run crashed in `running` 15m ago.
		scStaleRun, _ := st.CreateSchedule(ctx, store.Schedule{
			UserID: user.ID, BotID: bot.ID, Title: "崩溃遗留运行", Instruction: "stale running",
			Kind: protocol.ScheduleKindOnce, RunAt: &staleAt, Timezone: "UTC", Status: protocol.ScheduleStatusActive, NextRunAt: nil,
			CreatedAt: staleAt, UpdatedAt: staleAt,
		})
		_, _, _ = st.TryCreateScheduleRun(ctx, store.ScheduleRun{
			ScheduleID: scStaleRun.ID, UserID: user.ID, BotID: bot.ID, WindowKey: "once@stale1",
			ScheduledFor: staleAt, Status: protocol.ScheduleRunStatusRunning, CreatedAt: staleAt, UpdatedAt: staleAt,
		})

		// Slot 2: orphan `once` whose run already failed 15m ago before schedule status was updated.
		scOrphanOnly, _ := st.CreateSchedule(ctx, store.Schedule{
			UserID: user.ID, BotID: bot.ID, Title: "孤儿单次提醒", Instruction: "orphan once",
			Kind: protocol.ScheduleKindOnce, RunAt: &staleAt, Timezone: "UTC", Status: protocol.ScheduleStatusActive, NextRunAt: nil,
			CreatedAt: staleAt, UpdatedAt: staleAt,
		})
		_, _, _ = st.TryCreateScheduleRun(ctx, store.ScheduleRun{
			ScheduleID: scOrphanOnly.ID, UserID: user.ID, BotID: bot.ID, WindowKey: "once@stale2",
			ScheduledFor: staleAt, Status: protocol.ScheduleRunStatusFailed, CreatedAt: staleAt, UpdatedAt: staleAt,
		})

		// Before reclamation, user is at cap=2 -> creating a new schedule fails!
		if _, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
			BotID: bot.ID, Title: "新提醒", Instruction: "应先被上限拦截", Kind: protocol.ScheduleKindDaily, TimeOfDay: "12:00", Timezone: "UTC",
		}, "ui", ""); err == nil {
			t.Fatalf("expected active quota full before reclamation")
		}

		// Reclaim stale running runs & orphan `once` schedules!
		reclaimedRuns, convergedOrphans, err := svc.ReclaimStaleRunsAndOrphans(ctx, now)
		if err != nil || reclaimedRuns != 1 || convergedOrphans != 2 {
			t.Fatalf("P1-4: expected reclaimedRuns=1 convergedOrphans=2, got runs=%d orphans=%d err=%v", reclaimedRuns, convergedOrphans, err)
		}

		runs1, _ := st.ListScheduleRuns(ctx, scStaleRun.ID, 5)
		if len(runs1) != 1 || runs1[0].Status != protocol.ScheduleRunStatusFailed {
			t.Fatalf("P1-4: expected stale running row failed, got %+v", runs1)
		}
		got1, _ := st.GetScheduleByID(ctx, user.ID, scStaleRun.ID)
		got2, _ := st.GetScheduleByID(ctx, user.ID, scOrphanOnly.ID)
		if got1.Status != protocol.ScheduleStatusCompleted || got2.Status != protocol.ScheduleStatusCompleted {
			t.Fatalf("P1-4: expected both orphan once schedules converged to completed, got s1=%s s2=%s", got1.Status, got2.Status)
		}

		// Quota is now freed -> creating a new active schedule succeeds!
		if _, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
			BotID: bot.ID, Title: "恢复后新提醒", Instruction: "配额已释放", Kind: protocol.ScheduleKindDaily, TimeOfDay: "12:00", Timezone: "UTC",
		}, "ui", ""); err != nil {
			t.Fatalf("P1-4: expected active quota freed after reclamation, got err=%v", err)
		}
	})
}

func TestP2_1_DeleteScheduleCascadeCancelsPendingApprovalsAndBroadcasts(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	user, bot := seedUserAndBot(t, st)
	now := time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)
	svc := NewService(st, bus, &stubTurnRunner{})
	svc.SetClock(newManualClock(now))

	var callbackApprovals []string
	svc.SetOnApprovalCanceled(func(_ context.Context, row store.ToolApproval) {
		callbackApprovals = append(callbackApprovals, row.ID)
	})

	sc, err := svc.CreateSchedule(ctx, user.ID, protocol.CreateScheduleRequest{
		BotID: bot.ID, Title: "带写审批的提醒", Instruction: "发邮件", Kind: protocol.ScheduleKindDaily, TimeOfDay: "10:00", Timezone: "UTC",
	}, "ui", "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	msg, _ := st.CreateMessage(ctx, store.Message{
		BotID: bot.ID, UserID: user.ID, Role: protocol.MessageRoleAssistant, Content: "请确认发送", Status: protocol.MessageStatusAwaitingApproval,
	})
	ap, _ := st.CreateToolApproval(ctx, store.ToolApproval{
		UserID: user.ID, BotID: bot.ID, MessageID: msg.ID, Source: protocol.ToolApprovalSourceScheduled,
		SourceKey: protocol.OAuthAppSourceKey("app-mail-test"), ToolCallID: "tc-p21", ToolName: "oauth_appmailt_mail_send",
		HumanTitle: "发送邮件", Status: protocol.ToolApprovalPending, ExpiresAt: now.Add(2 * time.Hour),
	})
	apID := ap.ID
	msgID := msg.ID
	_, _, _ = st.TryCreateScheduleRun(ctx, store.ScheduleRun{
		ScheduleID: sc.ID, UserID: user.ID, BotID: bot.ID, WindowKey: "2026-07-01T10:00@UTC",
		ScheduledFor: now, Status: protocol.ScheduleRunStatusAwaitingApproval,
		AssistantMessageID: &msgID, ApprovalID: &apID,
	})

	sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(user.ID))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Close()

	if err := svc.DeleteSchedule(ctx, user.ID, sc.ID); err != nil {
		t.Fatalf("DeleteSchedule: %v", err)
	}

	gotAp, err := st.GetToolApprovalByID(ctx, user.ID, ap.ID)
	if err != nil || gotAp.Status != protocol.ToolApprovalCanceled {
		t.Fatalf("P2-1: expected pending approval canceled on DeleteSchedule, got status=%s err=%v", gotAp.Status, err)
	}
	if len(callbackApprovals) != 1 || callbackApprovals[0] != ap.ID {
		t.Fatalf("P2-1: expected onApprovalCanceled callback for %s, got %+v", ap.ID, callbackApprovals)
	}

	sawApprovalUpdated := false
	deadline := time.After(300 * time.Millisecond)
drain:
	for !sawApprovalUpdated {
		select {
		case raw := <-sub.Messages():
			var env protocol.UserEventEnvelope
			if json.Unmarshal(raw, &env) == nil && env.Event == protocol.UserEventApprovalUpdated {
				b, _ := json.Marshal(env.Data)
				var d protocol.ApprovalUpdatedEventData
				if json.Unmarshal(b, &d) == nil && d.Approval.ID == ap.ID && d.Approval.Status == protocol.ToolApprovalCanceled {
					sawApprovalUpdated = true
				}
			}
		case <-deadline:
			break drain
		}
	}
	if !sawApprovalUpdated {
		t.Fatalf("P2-1: expected UserEventApprovalUpdated(canceled) broadcast on DeleteSchedule")
	}
}

func TestP2_2_InvalidKindErrorHasNoCron(t *testing.T) {
	_, _, err := NormalizeAndValidateSpec(RecurrenceSpec{
		Kind:      protocol.ScheduleKind("*/5 * * * *"),
		TimeOfDay: "08:00",
		Timezone:  "UTC",
	})
	if err == nil {
		t.Fatal("expected error for invalid schedule kind")
	}
	if strings.Contains(strings.ToLower(err.Error()), "cron") {
		t.Fatalf("P2-2: user-facing validation error must not mention Cron: %q", err.Error())
	}
}
