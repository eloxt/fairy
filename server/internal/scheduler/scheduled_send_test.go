package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type stubScheduledSendSender struct {
	mu    sync.Mutex
	calls []struct {
		userID string
		botID  string
		req    protocol.SendMessageRequest
	}
	err error
}

func (s *stubScheduledSendSender) SendMessage(_ context.Context, userID, botID string, req protocol.SendMessageRequest) (protocol.SendMessageResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, struct {
		userID string
		botID  string
		req    protocol.SendMessageRequest
	}{userID: userID, botID: botID, req: req})
	if s.err != nil {
		return protocol.SendMessageResponse{}, s.err
	}
	return protocol.SendMessageResponse{
		UserMessage: protocol.MessageDTO{ID: uuid.NewString(), Content: req.Content},
	}, nil
}

type stubSilentTurnRunner struct {
	mu     sync.Mutex
	result ScheduledTurnResult
	err    error
}

func (r *stubSilentTurnRunner) ExecuteScheduledTurn(_ context.Context, _ ScheduledTurnInput) (ScheduledTurnResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result, r.err
}

func (r *stubSilentTurnRunner) PostSystemAssistantMessage(_ context.Context, _, _, content string) (protocol.MessageDTO, error) {
	return protocol.MessageDTO{ID: uuid.NewString(), Content: content}, nil
}

func (r *stubSilentTurnRunner) PostScheduleSystemEvent(_ context.Context, _, botID string, evt protocol.SystemEventDTO) (protocol.MessageDTO, error) {
	cp := evt
	return protocol.MessageDTO{ID: uuid.NewString(), BotID: botID, Role: protocol.MessageRoleSystemEvent, SystemEvent: &cp}, nil
}

func TestScheduledSend_UpsertReplaceValidationAndCancel(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	svc := NewService(st, bus, nil)
	svc.SetNowFunc(func() time.Time { return now })

	u1, _ := st.CreateUser(ctx, store.User{ID: "u-ss-1", Email: "ss1@local", Status: protocol.UserStatusActive})
	u2, _ := st.CreateUser(ctx, store.User{ID: "u-ss-2", Email: "ss2@local", Status: protocol.UserStatusActive})
	b1, _ := st.CreateBot(ctx, store.Bot{ID: "b-ss-1", UserID: u1.ID, Name: "Bot1"})

	// Validation: empty content, >4000 runes, >30 days future, invalid source.
	if _, err := svc.UpsertScheduledSend(ctx, u1.ID, b1.ID, UpsertScheduledSendRequest{Content: "   ", SendAt: now.Add(time.Minute)}); err == nil {
		t.Fatalf("expected error for empty content")
	}
	if _, err := svc.UpsertScheduledSend(ctx, u1.ID, b1.ID, UpsertScheduledSendRequest{Content: strings.Repeat("a", 4001), SendAt: now.Add(time.Minute)}); err == nil {
		t.Fatalf("expected error for >4000 rune content")
	}
	if _, err := svc.UpsertScheduledSend(ctx, u1.ID, b1.ID, UpsertScheduledSendRequest{Content: "继续", SendAt: now.Add(31 * 24 * time.Hour)}); err == nil {
		t.Fatalf("expected error for send_at > 30 days ahead")
	}
	// Tenant isolation: u2 cannot access u1's bot.
	if _, err := svc.GetScheduledSend(ctx, u2.ID, b1.ID); err == nil {
		t.Fatalf("expected 404 for cross-tenant GetScheduledSend")
	}

	// Upsert + smooth replacement keeps strictly 1 active per bot.
	first, err := svc.UpsertScheduledSend(ctx, u1.ID, b1.ID, UpsertScheduledSendRequest{
		Content: "第一条",
		SendAt:  now.Add(10 * time.Minute),
		Source:  store.ScheduledSendSourceManual,
	})
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	second, err := svc.UpsertScheduledSend(ctx, u1.ID, b1.ID, UpsertScheduledSendRequest{
		Content: "继续",
		SendAt:  now.Add(5 * time.Minute),
		Source:  store.ScheduledSendSourceRateLimitResume,
	})
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if second.ID == first.ID || second.Content != "继续" || second.Source != store.ScheduledSendSourceRateLimitResume {
		t.Fatalf("unexpected replaced scheduled send: %+v", second)
	}
	got, err := svc.GetScheduledSend(ctx, u1.ID, b1.ID)
	if err != nil || got == nil || got.ID != second.ID {
		t.Fatalf("expected active scheduled send to be second, got %+v err=%v", got, err)
	}

	// Idempotent cancel.
	canceled1, err := svc.CancelScheduledSend(ctx, u1.ID, b1.ID)
	if err != nil || !canceled1 {
		t.Fatalf("expected first cancel=true, got %v err=%v", canceled1, err)
	}
	canceled2, err := svc.CancelScheduledSend(ctx, u1.ID, b1.ID)
	if err != nil || canceled2 {
		t.Fatalf("expected second cancel=false (idempotent 200), got %v err=%v", canceled2, err)
	}
}

func TestScheduledSend_BusyBackoff3sAnd2hTimeoutAndDispatch(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	curTime := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)

	sender := &stubScheduledSendSender{}
	svc := NewService(st, bus, nil)
	svc.SetNowFunc(func() time.Time { return curTime })
	svc.SetScheduledSendSender(sender)

	u1, _ := st.CreateUser(ctx, store.User{ID: "u-busy", Email: "busy@local", Status: protocol.UserStatusActive})
	b1, _ := st.CreateBot(ctx, store.Bot{ID: "b-busy", UserID: u1.ID, Name: "Fairy"})

	// Schedule send at 15:01.
	sendAt := curTime.Add(time.Minute)
	_, err := svc.UpsertScheduledSend(ctx, u1.ID, b1.ID, UpsertScheduledSendRequest{
		Content: "继续",
		SendAt:  sendAt,
		Source:  store.ScheduledSendSourceRateLimitResume,
	})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// Simulate bot busy with an active run at 15:01 -> must hold with +3s backoff and NOT call sender!
	activeRun1 := "run-active-1"
	_ = st.UpdateBotActiveRun(ctx, u1.ID, b1.ID, &activeRun1)
	curTime = sendAt
	processed, hasHolding, err := svc.ProcessDueScheduledSends(ctx)
	if err != nil || processed != 0 || !hasHolding {
		t.Fatalf("expected busy hold (processed=0, hasHolding=true), got processed=%d hasHolding=%v err=%v", processed, hasHolding, err)
	}
	if len(sender.calls) != 0 {
		t.Fatalf("expected zero SendMessage calls while bot is busy")
	}
	held, _ := svc.GetScheduledSend(ctx, u1.ID, b1.ID)
	if held == nil || held.Status != store.ScheduledSendStatusHolding || held.Attempts != 1 || held.NextRetryAt == nil || !held.NextRetryAt.Equal(curTime.Add(3*time.Second)) {
		t.Fatalf("expected holding with +3s next_retry_at, got %+v", held)
	}

	// Release active run and advance 3s -> dispatches cleanly!
	_ = st.UpdateBotActiveRun(ctx, u1.ID, b1.ID, nil)
	curTime = curTime.Add(3 * time.Second)
	processed, hasHolding, err = svc.ProcessDueScheduledSends(ctx)
	if err != nil || processed != 1 || hasHolding {
		t.Fatalf("expected dispatched (processed=1, hasHolding=false), got processed=%d hasHolding=%v err=%v", processed, hasHolding, err)
	}
	if len(sender.calls) != 1 || sender.calls[0].req.Content != "继续" {
		t.Fatalf("expected 1 SendMessage call with '继续', got %+v", sender.calls)
	}
	after, _ := svc.GetScheduledSend(ctx, u1.ID, b1.ID)
	if after != nil {
		t.Fatalf("expected no active scheduled send after dispatch, got %+v", after)
	}

	// Test 2-hour busy timeout -> marks failed cleanly.
	sendAt2 := curTime
	_, _ = svc.UpsertScheduledSend(ctx, u1.ID, b1.ID, UpsertScheduledSendRequest{Content: "超时测试", SendAt: sendAt2})
	stuckRun2 := "run-stuck-2"
	_ = st.UpdateBotActiveRun(ctx, u1.ID, b1.ID, &stuckRun2)
	curTime = sendAt2.Add(2*time.Hour + time.Second)
	processed, hasHolding, err = svc.ProcessDueScheduledSends(ctx)
	if err != nil || processed != 0 || hasHolding {
		t.Fatalf("expected 2h timeout fail (processed=0, hasHolding=false), got %d %v %v", processed, hasHolding, err)
	}
	afterFail, _ := svc.GetScheduledSend(ctx, u1.ID, b1.ID)
	if afterFail != nil {
		t.Fatalf("expected failed scheduled send cleared from active slot, got %+v", afterFail)
	}
}

func TestScheduler_SilentMonitoringNoOutputAndCheckStatus(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)

	runner := &stubSilentTurnRunner{}
	svc := NewService(st, bus, runner)
	svc.SetNowFunc(func() time.Time { return now })

	u, _ := st.CreateUser(ctx, store.User{ID: "u-sil", Email: "sil@local", Status: protocol.UserStatusActive, Timezone: "Asia/Shanghai"})
	b, _ := st.CreateBot(ctx, store.Bot{ID: "b-sil", UserID: u.ID, Name: "OpsBot"})

	sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(u.ID))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Close()

	silentTrue := true
	runAt1 := now.Add(time.Minute)
	scDTO, err := svc.CreateScheduleV25(ctx, u.ID, CreateScheduleRequestV25{
		CreateScheduleRequest: protocol.CreateScheduleRequest{
			BotID:       b.ID,
			Title:       "服务巡检",
			Instruction: "检查集群健康，正常就别打扰",
			Kind:        protocol.ScheduleKindDaily,
			TimeOfDay:   "17:01", // 09:01 UTC == 17:01 Asia/Shanghai
			Timezone:    "Asia/Shanghai",
		},
		SilentIfNoChange: &silentTrue,
	}, "ui", "Asia/Shanghai")
	if err != nil || !scDTO.SilentIfNoChange {
		t.Fatalf("CreateScheduleV25 failed: dto=%+v err=%v", scDTO, err)
	}

	// Drain create event.
	drainEvents := func() []protocol.UserEventEnvelope {
		var out []protocol.UserEventEnvelope
		for {
			select {
			case raw := <-sub.Messages():
				var env protocol.UserEventEnvelope
				if json.Unmarshal(raw, &env) == nil {
					out = append(out, env)
				}
			default:
				return out
			}
		}
	}
	drainEvents()

	// 1. Silent run -> silent_no_output, last_check_status='normal', NO schedule_triggered event!
	runner.result = ScheduledTurnResult{
		Status:             protocol.MessageStatusCompleted,
		SuppressedNoOutput: true,
	}
	now = runAt1.Add(5 * time.Second)
	if err := svc.Tick(ctx); err != nil {
		t.Fatalf("Tick(silent): %v", err)
	}

	evts := drainEvents()
	var sawUpdated, sawTriggered bool
	for _, ev := range evts {
		if ev.Event == protocol.UserEventScheduleUpdated {
			sawUpdated = true
		}
		if ev.Event == protocol.UserEventScheduleTriggered {
			sawTriggered = true
		}
	}
	if !sawUpdated {
		t.Fatalf("expected schedule_updated event on silent check")
	}
	if sawTriggered {
		t.Fatalf("MUST NOT emit schedule_triggered when silent_no_output suppressed")
	}

	list, _ := svc.ListSchedulesV25(ctx, u.ID, &b.ID, true)
	if len(list.Active) != 1 || list.Active[0].LastCheckStatus != store.ScheduleLastCheckNormal || list.Active[0].LastCheckedAt == nil {
		t.Fatalf("expected last_check_status='normal' and last_checked_at set, got %+v", list.Active)
	}

	// 2. Alerting run next day -> last_check_status='alerted' AND emits schedule_triggered!
	runner.result = ScheduledTurnResult{
		Status:             protocol.MessageStatusCompleted,
		AssistantMessageID: uuid.NewString(),
		Preview:            "主节点 CPU 达到 95%",
		SuppressedNoOutput: false,
	}
	now = now.Add(24 * time.Hour)
	if err := svc.Tick(ctx); err != nil {
		t.Fatalf("Tick(alerted): %v", err)
	}
	evts2 := drainEvents()
	sawTriggered = false
	for _, ev := range evts2 {
		if ev.Event == protocol.UserEventScheduleTriggered {
			sawTriggered = true
		}
	}
	if !sawTriggered {
		t.Fatalf("expected schedule_triggered on alerting check")
	}
	list2, _ := svc.ListSchedulesV25(ctx, u.ID, &b.ID, true)
	if len(list2.Active) != 1 || list2.Active[0].LastCheckStatus != store.ScheduleLastCheckAlerted {
		t.Fatalf("expected last_check_status='alerted', got %+v", list2.Active)
	}

	// 3. Failing run next day -> last_check_status='failed'.
	runner.result = ScheduledTurnResult{}
	runner.err = errors.New("upstream timeout")
	now = now.Add(24 * time.Hour)
	if err := svc.Tick(ctx); err != nil {
		t.Fatalf("Tick(failed): %v", err)
	}
	list3, _ := svc.ListSchedulesV25(ctx, u.ID, &b.ID, true)
	if len(list3.Active) != 1 || list3.Active[0].LastCheckStatus != store.ScheduleLastCheckFailed {
		t.Fatalf("expected last_check_status='failed', got %+v", list3.Active)
	}
}

type stubUnattendedScheduledSender struct {
	mu          sync.Mutex
	unattended  int
	normal      int
	onSend      func() error
}

func (s *stubUnattendedScheduledSender) SendMessage(_ context.Context, _, _ string, req protocol.SendMessageRequest) (protocol.SendMessageResponse, error) {
	s.mu.Lock()
	s.normal++
	s.mu.Unlock()
	return protocol.SendMessageResponse{UserMessage: protocol.MessageDTO{ID: uuid.NewString(), Content: req.Content}}, nil
}

func (s *stubUnattendedScheduledSender) SendScheduledMessage(_ context.Context, _, _ string, req protocol.SendMessageRequest) (protocol.SendMessageResponse, error) {
	s.mu.Lock()
	s.unattended++
	fn := s.onSend
	s.mu.Unlock()
	if fn != nil {
		if err := fn(); err != nil {
			return protocol.SendMessageResponse{}, err
		}
	}
	return protocol.SendMessageResponse{UserMessage: protocol.MessageDTO{ID: uuid.NewString(), Content: req.Content}}, nil
}

func TestScheduledSend_UnattendedDispatchConcurrentReplaceAndStaleReclaim(t *testing.T) {
	// B-P1-8 & B-P2-6:
	// 1. Dispatches through SendScheduledMessage (unattended) when sender implements UnattendedScheduledSendSender.
	// 2. Concurrent user Upsert while row is 'dispatching' and hits bot_busy does NOT overwrite new send and leaves zero ghost 'sent' row.
	// 3. Stale 'dispatching' row (>2m) is reclaimed and dispatched.
	// 4. Future holding row (next_retry_at not yet due) still keeps hasHolding=true (B-P2-6).
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	curTime := time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC)

	svc := NewService(st, bus, nil)
	svc.SetNowFunc(func() time.Time { return curTime })

	u1, _ := st.CreateUser(ctx, store.User{ID: "u-ss-p18", Email: "p18@local", Status: protocol.UserStatusActive})
	b1, _ := st.CreateBot(ctx, store.Bot{ID: "b-ss-p18", UserID: u1.ID, Name: "Fairy"})

	// Case 1 + 2: During SendScheduledMessage, user concurrently replaces scheduled send AND sender returns bot_busy.
	var newReplacementID string
	sender := &stubUnattendedScheduledSender{}
	sender.onSend = func() error {
		rep, err := svc.UpsertScheduledSend(ctx, u1.ID, b1.ID, UpsertScheduledSendRequest{
			Content: "新计划内容",
			SendAt:  curTime.Add(5 * time.Minute),
			Source:  store.ScheduledSendSourceManual,
		})
		if err != nil {
			return err
		}
		newReplacementID = rep.ID
		return errors.New("bot_busy")
	}
	svc.SetScheduledSendSender(sender)

	_, err := svc.UpsertScheduledSend(ctx, u1.ID, b1.ID, UpsertScheduledSendRequest{
		Content: "旧计划内容",
		SendAt:  curTime,
		Source:  store.ScheduledSendSourceRateLimitResume,
	})
	if err != nil {
		t.Fatalf("upsert old: %v", err)
	}
	processed, _, err := svc.ProcessDueScheduledSends(ctx)
	if err != nil || processed != 0 {
		t.Fatalf("expected 0 processed on bot_busy, got processed=%d err=%v", processed, err)
	}
	if sender.unattended != 1 || sender.normal != 0 {
		t.Fatalf("expected SendScheduledMessage called once (normal=0), got unattended=%d normal=%d", sender.unattended, sender.normal)
	}
	active, err := svc.GetScheduledSend(ctx, u1.ID, b1.ID)
	if err != nil || active == nil || active.ID != newReplacementID || active.Content != "新计划内容" {
		t.Fatalf("expected concurrent replacement preserved intact, got %+v err=%v", active, err)
	}

	// Case 3: Stale 'dispatching' row (>2m) is reclaimed and dispatched on next tick.
	sender.onSend = nil
	_, _ = svc.CancelScheduledSend(ctx, u1.ID, b1.ID)
	ss3, err := svc.UpsertScheduledSend(ctx, u1.ID, b1.ID, UpsertScheduledSendRequest{
		Content: "崩溃恢复测试",
		SendAt:  curTime,
		Source:  store.ScheduledSendSourceManual,
	})
	if err != nil {
		t.Fatalf("upsert ss3: %v", err)
	}
	if _, ok, err := st.ClaimScheduledSendForDispatch(ctx, ss3.ID, curTime); err != nil || !ok {
		t.Fatalf("claim dispatching: ok=%v err=%v", ok, err)
	}
	curTime = curTime.Add(3 * time.Minute)
	processed, _, err = svc.ProcessDueScheduledSends(ctx)
	if err != nil || processed != 1 {
		t.Fatalf("expected stale dispatching row reclaimed and dispatched (processed=1), got processed=%d err=%v", processed, err)
	}

	// Case 4 (B-P2-6): Active holding row with next_retry_at in the future still returns hasHolding=true!
	ss4, err := svc.UpsertScheduledSend(ctx, u1.ID, b1.ID, UpsertScheduledSendRequest{
		Content: "退避中",
		SendAt:  curTime,
		Source:  store.ScheduledSendSourceManual,
	})
	if err != nil {
		t.Fatalf("upsert ss4: %v", err)
	}
	if _, err := st.MarkScheduledSendHolding(ctx, ss4.ID, curTime.Add(3*time.Second), 1, "bot_busy", curTime); err != nil {
		t.Fatalf("MarkScheduledSendHolding: %v", err)
	}
	// Advance only 1s (not due yet, still 2s until next_retry_at)
	curTime = curTime.Add(1 * time.Second)
	processed, hasHolding, err := svc.ProcessDueScheduledSends(ctx)
	if err != nil || processed != 0 || !hasHolding {
		t.Fatalf("B-P2-6: expected hasHolding=true while holding row waits for next_retry_at, got processed=%d hasHolding=%v err=%v", processed, hasHolding, err)
	}
}
