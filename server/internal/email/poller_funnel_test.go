package email

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type fakeFolderPoller struct {
	mu          sync.Mutex
	uidValidity uint32
	uidNext     uint32
	messages    []PolledEmailMessage
	nextErr     error
	pollCalls   int
}

func (f *fakeFolderPoller) PollFolder(
	_ context.Context,
	_ MailCredentials,
	folder string,
	initialized bool,
	prevUIDValidity int64,
	lastSeenUID int64,
	maxBatch int,
) (FolderPollSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pollCalls++
	if f.nextErr != nil {
		return FolderPollSnapshot{}, f.nextErr
	}
	if maxBatch <= 0 {
		maxBatch = 25
	}
	if !initialized || (prevUIDValidity > 0 && int64(f.uidValidity) != prevUIDValidity) {
		baseline := int64(0)
		if f.uidNext > 0 {
			baseline = int64(f.uidNext - 1)
		}
		return FolderPollSnapshot{
			UIDValidity:        f.uidValidity,
			UIDNext:            f.uidNext,
			BaselineReset:      true,
			BaselineUID:        baseline,
			HighestObservedUID: baseline,
		}, nil
	}
	var out []PolledEmailMessage
	var highest = lastSeenUID
	hasMore := false
	for _, m := range f.messages {
		if int64(m.UID) <= lastSeenUID {
			continue
		}
		if len(out) >= maxBatch {
			hasMore = true
			break
		}
		out = append(out, m)
		if int64(m.UID) > highest {
			highest = int64(m.UID)
		}
	}
	return FolderPollSnapshot{
		UIDValidity:        f.uidValidity,
		UIDNext:            f.uidNext,
		BaselineReset:      false,
		HighestObservedUID: highest,
		Messages:           out,
		HasMore:            hasMore,
	}, nil
}

type fakeSemanticGate struct {
	mu     sync.Mutex
	calls  []SemanticGateInput
	result SemanticGateResult
	err    error
}

func (g *fakeSemanticGate) EvaluateEmailGate(_ context.Context, in SemanticGateInput) (SemanticGateResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, in)
	if g.err != nil {
		return SemanticGateResult{}, g.err
	}
	return g.result, nil
}

type fakeTurnExecutor struct {
	mu     sync.Mutex
	calls  []EmailAutomationTurnInput
	result EmailAutomationTurnResult
	err    error
}

func (e *fakeTurnExecutor) ExecuteEmailAutomationTurn(_ context.Context, in EmailAutomationTurnInput) (EmailAutomationTurnResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, in)
	if e.err != nil {
		return EmailAutomationTurnResult{Status: protocol.MessageStatusFailed, ErrorMessage: e.err.Error()}, e.err
	}
	res := e.result
	if res.Status == "" {
		res.Status = protocol.MessageStatusCompleted
	}
	if res.AssistantMessageID == "" && !res.SuppressedNoOutput {
		res.AssistantMessageID = uuid.NewString()
	}
	return res, nil
}

type fakePushNotifier struct {
	mu    sync.Mutex
	calls []struct {
		UserID          string
		BotID           string
		BotName         string
		AutomationRunID string
		MessageID       string
		Preview         string
	}
}

func (n *fakePushNotifier) NotifyEmailAutomationTriggered(userID, botID, botName, automationRunID, messageID, preview string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, struct {
		UserID          string
		BotID           string
		BotName         string
		AutomationRunID string
		MessageID       string
		Preview         string
	}{userID, botID, botName, automationRunID, messageID, preview})
}

type fakeSystemEventPoster struct {
	mu     sync.Mutex
	events []struct {
		UserID string
		BotID  string
		Event  protocol.SystemEventDTO
	}
}

func (p *fakeSystemEventPoster) PostScheduleSystemEvent(_ context.Context, userID, botID string, evt protocol.SystemEventDTO) (protocol.MessageDTO, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, struct {
		UserID string
		BotID  string
		Event  protocol.SystemEventDTO
	}{userID, botID, evt})
	return protocol.MessageDTO{ID: uuid.NewString(), Role: protocol.MessageRoleSystemEvent, SystemEvent: &evt}, nil
}

func setupPhase2Fixture(t *testing.T) (*store.MemoryStore, *realtime.MemoryBus, *Service, *fakeSystemEventPoster, store.User, store.Bot, store.UserEmailAccount) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	secret := "test-phase2-secret-key-0123456789"
	svc := NewService(st, bus, ServiceConfig{SecretKey: secret})
	sysPoster := &fakeSystemEventPoster{}
	svc.SetSystemEventPoster(sysPoster)

	user, err := st.CreateUser(ctx, store.User{
		ID:           uuid.NewString(),
		Email:        "phase2-owner@example.com",
		PasswordHash: "hash",
		Nickname:     "Owner",
		Role:         protocol.RoleOwner,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	bot, err := st.CreateBot(ctx, store.Bot{
		ID:     uuid.NewString(),
		UserID: user.ID,
		Name:   "MailWatcher",
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	passEnc, err := config.EncryptSecret(secret, "app-password-secret")
	if err != nil {
		t.Fatalf("EncryptSecret: %v", err)
	}
	acct, err := st.CreateEmailAccount(ctx, store.UserEmailAccount{
		ID:              uuid.NewString(),
		UserID:          user.ID,
		ProviderPreset:  "gmail",
		DisplayName:     "Work Gmail",
		EmailAddress:    "owner@work.example.com",
		Username:        "owner@work.example.com",
		IMAPHost:        "imap.gmail.com",
		IMAPPort:        993,
		IMAPTLSMode:     protocol.EmailTLSModeTLS,
		PasswordEnc:     passEnc,
		SendEnabled:     true,
		SMTPHost:        "smtp.gmail.com",
		SMTPPort:        465,
		SMTPTLSMode:     protocol.EmailTLSModeTLS,
		Status:          protocol.EmailAccountStatusConnected,
		IsDefault:       true,
	})
	if err != nil {
		t.Fatalf("CreateEmailAccount: %v", err)
	}
	return st, bus, svc, sysPoster, user, bot, acct
}

func TestPhase2_PollerUIDNextBaselineZeroHistoricalReplayAndUIDValidityReset(t *testing.T) {
	ctx := context.Background()
	st, _, svc, _, user, bot, acct := setupPhase2Fixture(t)

	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	svc.SetNowFunc(func() time.Time { return now })

	ruleDTO, err := svc.CreateAutomation(ctx, user.ID, protocol.CreateEmailAutomationRequest{
		BotID:       bot.ID,
		AccountID:   acct.ID,
		Title:       "VIP Watcher",
		Folder:      "INBOX",
		FromFilters: []string{"@vip.io"},
		Instruction: "Summarize VIP email",
	})
	if err != nil {
		t.Fatalf("CreateAutomation: %v", err)
	}

	// Simulate mailbox with 100 existing historical messages (UID 1..100, UIDNEXT=101).
	fp := &fakeFolderPoller{uidValidity: 42, uidNext: 101}
	for uid := uint32(1); uid <= 100; uid++ {
		fp.messages = append(fp.messages, PolledEmailMessage{
			UID:         uid,
			From:        "CEO <ceo@vip.io>",
			FromAddress: "ceo@vip.io",
			Subject:     fmt.Sprintf("Old email #%d", uid),
			BodyText:    "Historical content",
		})
	}
	turnExec := &fakeTurnExecutor{result: EmailAutomationTurnResult{Status: protocol.MessageStatusCompleted, Preview: "VIP summary"}}
	pushNotif := &fakePushNotifier{}
	funnel := NewFunnelEngine(svc, st, nil, turnExec, pushNotif)
	poller := NewPoller(svc, st, funnel,
		WithPollerFolderPoller(fp),
		WithPollerNowFunc(func() time.Time { return now }),
	)

	// Poll #1: initializes baseline to UIDNEXT-1 = 100, MUST trigger 0 times!
	claimed := poller.PollOnce(ctx)
	if claimed != 1 {
		t.Fatalf("expected 1 claimed cursor, got %d", claimed)
	}
	if len(turnExec.calls) != 0 {
		t.Fatalf("expected 0 triggers on initial UIDNEXT-1 sync, got %d", len(turnExec.calls))
	}

	// Advance clock past PollNormalSeconds (60s) and add UID 101.
	now = now.Add(65 * time.Second)
	fp.uidNext = 102
	fp.messages = append(fp.messages, PolledEmailMessage{
		UID:         101,
		MessageID:   "<msg-101@vip.io>",
		From:        "CEO <ceo@vip.io>",
		FromAddress: "ceo@vip.io",
		Subject:     "Urgent Q3 Contract",
		BodyText:    "Please review the Q3 contract today.",
	})

	if c := poller.PollOnce(ctx); c != 1 {
		t.Fatalf("expected 1 claimed cursor on poll #2, got %d", c)
	}
	if len(turnExec.calls) != 1 {
		t.Fatalf("expected 1 trigger for UID 101, got %d", len(turnExec.calls))
	}
	if turnExec.calls[0].Email.UID != 101 || turnExec.calls[0].Automation.ID != ruleDTO.ID {
		t.Fatalf("unexpected trigger call: %+v", turnExec.calls[0])
	}
	if len(pushNotif.calls) != 1 {
		t.Fatalf("expected 1 push notification, got %d", len(pushNotif.calls))
	}

	// Simulate UIDVALIDITY rotation (42 -> 99) with UIDNEXT=50: must reset baseline with ZERO replay!
	now = now.Add(20 * time.Second)
	fp.uidValidity = 99
	fp.uidNext = 50
	fp.messages = []PolledEmailMessage{
		{UID: 48, From: "ceo@vip.io", FromAddress: "ceo@vip.io", Subject: "Re-indexed old email"},
		{UID: 49, From: "ceo@vip.io", FromAddress: "ceo@vip.io", Subject: "Re-indexed old email 2"},
	}
	if c := poller.PollOnce(ctx); c != 1 {
		t.Fatalf("expected 1 claimed cursor on UIDVALIDITY rotation, got %d", c)
	}
	if len(turnExec.calls) != 1 {
		t.Fatalf("expected still 1 trigger after UIDVALIDITY rotation (zero replay), got %d", len(turnExec.calls))
	}
}

func TestPhase2_FourStageFunnel_HardFilter_SemanticGate_SilentAndSpendGuard(t *testing.T) {
	ctx := context.Background()
	st, bus, svc, sysPoster, user, bot, acct := setupPhase2Fixture(t)

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc.SetNowFunc(func() time.Time { return now })

	sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(user.ID))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	ruleDTO, err := svc.CreateAutomation(ctx, user.ID, protocol.CreateEmailAutomationRequest{
		BotID:            bot.ID,
		AccountID:        acct.ID,
		Title:            "Invoice Alert",
		Folder:           "INBOX",
		FromFilters:      []string{"billing.stripe.com"},
		SubjectContains:  []string{"invoice", "receipt"},
		ConditionPrompt:  "Only trigger if the invoice amount exceeds $500",
		Instruction:      "Report high-value invoice",
		SilentIfNoChange: true,
	})
	if err != nil {
		t.Fatalf("CreateAutomation: %v", err)
	}

	gate := &fakeSemanticGate{result: SemanticGateResult{Matched: false, Confidence: 0.2}}
	turnExec := &fakeTurnExecutor{}
	pushNotif := &fakePushNotifier{}
	funnel := NewFunnelEngine(svc, st, gate, turnExec, pushNotif)

	rule, _ := st.GetEmailAutomation(ctx, user.ID, ruleDTO.ID)

	// 1. Self-sent loop guard -> rejected at Step 1 (0 gate calls, 0 turn calls)
	funnel.ProcessEmail(ctx, acct, []store.EmailAutomation{rule}, 10, PolledEmailMessage{
		UID: 1, FromAddress: acct.EmailAddress, Subject: "Invoice #1",
	})
	// 2. Auto-Submitted loop guard -> rejected at Step 1
	funnel.ProcessEmail(ctx, acct, []store.EmailAutomation{rule}, 10, PolledEmailMessage{
		UID: 2, FromAddress: "noreply@billing.stripe.com", Subject: "Invoice #2", AutoSubmitted: "auto-replied",
	})
	// 3. Precedence: bulk loop guard -> rejected at Step 1
	funnel.ProcessEmail(ctx, acct, []store.EmailAutomation{rule}, 10, PolledEmailMessage{
		UID: 3, FromAddress: "noreply@billing.stripe.com", Subject: "Invoice #3", Precedence: "bulk",
	})
	// 4. From filter mismatch -> rejected at Step 1
	funnel.ProcessEmail(ctx, acct, []store.EmailAutomation{rule}, 10, PolledEmailMessage{
		UID: 4, FromAddress: "spam@other.org", Subject: "Invoice #4",
	})
	// 5. Subject filter mismatch -> rejected at Step 1
	funnel.ProcessEmail(ctx, acct, []store.EmailAutomation{rule}, 10, PolledEmailMessage{
		UID: 5, FromAddress: "alerts@billing.stripe.com", Subject: "Weekly newsletter",
	})
	if len(gate.calls) != 0 || len(turnExec.calls) != 0 {
		t.Fatalf("expected 0 gate and 0 turn calls after Step 1 rejections, got gate=%d turn=%d", len(gate.calls), len(turnExec.calls))
	}

	// 6. Step 3 Semantic Gate rejection -> 1 gate call with randomized nonce boundary, 0 turn calls
	funnel.ProcessEmail(ctx, acct, []store.EmailAutomation{rule}, 10, PolledEmailMessage{
		UID: 6, From: "Stripe <alerts@billing.stripe.com>", FromAddress: "alerts@billing.stripe.com",
		Subject: "Your Invoice #6", BodyText: "Amount: $12.00",
	})
	if len(gate.calls) != 1 || len(turnExec.calls) != 0 {
		t.Fatalf("expected 1 gate call and 0 turn calls on gate reject, got gate=%d turn=%d", len(gate.calls), len(turnExec.calls))
	}
	if !strings.Contains(gate.calls[0].WrappedEmail, "<untrusted_email_content boundary=") {
		t.Fatalf("expected randomized boundary wrapper in gate input, got %q", gate.calls[0].WrappedEmail)
	}

	// 7. Step 2 Deduplication: reprocessing UID 6 must NOT even invoke semantic gate again!
	funnel.ProcessEmail(ctx, acct, []store.EmailAutomation{rule}, 10, PolledEmailMessage{
		UID: 6, From: "Stripe <alerts@billing.stripe.com>", FromAddress: "alerts@billing.stripe.com",
		Subject: "Your Invoice #6", BodyText: "Amount: $12.00",
	})
	if len(gate.calls) != 1 {
		t.Fatalf("expected duplicate UID 6 to be deduplicated at Step 2, got gate=%d", len(gate.calls))
	}

	// 8. Step 4 Silent (<fairy_no_output/>) -> must NOT increment unread_streak or send push
	gate.result = SemanticGateResult{Matched: true, Confidence: 0.92}
	turnExec.result = EmailAutomationTurnResult{Status: protocol.MessageStatusCompleted, SuppressedNoOutput: true}
	funnel.ProcessEmail(ctx, acct, []store.EmailAutomation{rule}, 10, PolledEmailMessage{
		UID: 7, FromAddress: "alerts@billing.stripe.com", Subject: "Invoice #7", BodyText: "Amount: $600",
	})
	afterSilent, _ := st.GetEmailAutomation(ctx, user.ID, rule.ID)
	if afterSilent.UnreadStreak != 0 || len(pushNotif.calls) != 0 {
		t.Fatalf("silent run should not increment unread_streak or send push: streak=%d pushes=%d", afterSilent.UnreadStreak, len(pushNotif.calls))
	}

	// 9. Spend Guard: 2 unread triggers -> MarkRead resets to 0 -> 3 consecutive unread triggers auto-pauses!
	turnExec.result = EmailAutomationTurnResult{Status: protocol.MessageStatusCompleted, SuppressedNoOutput: false, Preview: "High-value invoice $900"}
	for _, uid := range []uint32{8, 9} {
		funnel.ProcessEmail(ctx, acct, []store.EmailAutomation{rule}, 10, PolledEmailMessage{
			UID: uid, FromAddress: "alerts@billing.stripe.com", Subject: fmt.Sprintf("Invoice #%d", uid), BodyText: "Amount: $900",
		})
	}
	r2, _ := st.GetEmailAutomation(ctx, user.ID, rule.ID)
	if r2.UnreadStreak != 2 || r2.Status != protocol.EmailAutomationStatusActive {
		t.Fatalf("expected streak=2 & active after 2 unread triggers, got streak=%d status=%s", r2.UnreadStreak, r2.Status)
	}

	// User opens conversation (MarkRead resets streak to 0).
	resetCount, err := st.ResetEmailAutomationUnreadStreakByBot(ctx, user.ID, bot.ID)
	if err != nil || resetCount != 1 {
		t.Fatalf("ResetEmailAutomationUnreadStreakByBot: count=%d err=%v", resetCount, err)
	}
	rReset, _ := st.GetEmailAutomation(ctx, user.ID, rule.ID)
	if rReset.UnreadStreak != 0 {
		t.Fatalf("expected unread_streak=0 after reset, got %d", rReset.UnreadStreak)
	}

	// Now 3 consecutive unread triggers -> auto-paused on the 3rd with unread_spend_guard!
	for _, uid := range []uint32{10, 11, 12} {
		funnel.ProcessEmail(ctx, acct, []store.EmailAutomation{rReset}, 10, PolledEmailMessage{
			UID: uid, FromAddress: "alerts@billing.stripe.com", Subject: fmt.Sprintf("Invoice #%d", uid), BodyText: "Amount: $1200",
		})
	}
	rPaused, _ := st.GetEmailAutomation(ctx, user.ID, rule.ID)
	if rPaused.Status != protocol.EmailAutomationStatusPaused || rPaused.PauseReason != protocol.EmailAutomationPauseUnreadSpendGuard {
		t.Fatalf("expected auto-paused with unread_spend_guard, got status=%s reason=%s streak=%d", rPaused.Status, rPaused.PauseReason, rPaused.UnreadStreak)
	}

	// Verify system_event emitted with action=paused and reason=unread_spend_guard.
	foundPausedEvent := false
	for _, ev := range sysPoster.events {
		if ev.Event.Type == protocol.SystemEventEmailAutomationChanged &&
			ev.Event.Action == protocol.ScheduleEventPaused &&
			ev.Event.Reason == string(protocol.EmailAutomationPauseUnreadSpendGuard) &&
			ev.Event.AutomationID == rule.ID {
			foundPausedEvent = true
		}
	}
	if !foundPausedEvent {
		t.Fatalf("expected paused unread_spend_guard system_event, got %+v", sysPoster.events)
	}

	// Manual resume via UpdateAutomation clears unread_streak, consecutive_failures, pause_reason!
	activeStatus := protocol.EmailAutomationStatusActive
	resumedDTO, err := svc.UpdateAutomation(ctx, user.ID, rule.ID, protocol.UpdateEmailAutomationRequest{
		Status: &activeStatus,
	})
	if err != nil {
		t.Fatalf("UpdateAutomation resume: %v", err)
	}
	if resumedDTO.Status != protocol.EmailAutomationStatusActive || resumedDTO.UnreadStreak != 0 || resumedDTO.PauseReason != "" {
		t.Fatalf("expected clean resumed state, got %+v", resumedDTO)
	}
}

func TestPhase2_FailureCircuitBreaker_AuthNeedsReauth_AndConcurrentDedupe(t *testing.T) {
	ctx := context.Background()
	st, _, svc, sysPoster, user, bot, acct := setupPhase2Fixture(t)

	now := time.Date(2026, 6, 1, 15, 0, 0, 0, time.UTC)
	svc.SetNowFunc(func() time.Time { return now })

	// Configure policy with max_consecutive_failures=3 explicitly (0030 seeds 5).
	polBytes, _ := json.Marshal(EmailPolicy{MaxConsecutiveFailures: 3, SpendGuardUnreadLimit: 3})
	_, _ = st.SetSetting(ctx, store.SettingKeyEmailPolicy, polBytes)

	ruleDTO, err := svc.CreateAutomation(ctx, user.ID, protocol.CreateEmailAutomationRequest{
		BotID:       bot.ID,
		AccountID:   acct.ID,
		Title:       "Breaker Test",
		Instruction: "Process mail",
	})
	if err != nil {
		t.Fatalf("CreateAutomation: %v", err)
	}

	failExec := &fakeTurnExecutor{err: errors.New("upstream timeout")}
	funnel := NewFunnelEngine(svc, st, nil, failExec, nil)
	rule, _ := st.GetEmailAutomation(ctx, user.ID, ruleDTO.ID)

	for _, uid := range []uint32{201, 202, 203} {
		funnel.ProcessEmail(ctx, acct, []store.EmailAutomation{rule}, 7, PolledEmailMessage{
			UID: uid, FromAddress: "alice@partner.com", Subject: "Ping",
		})
	}
	rAfter, _ := st.GetEmailAutomation(ctx, user.ID, rule.ID)
	if rAfter.Status != protocol.EmailAutomationStatusPaused || rAfter.PauseReason != protocol.EmailAutomationPauseConsecutiveFailures {
		t.Fatalf("expected paused with consecutive_failures, got status=%s reason=%s fails=%d", rAfter.Status, rAfter.PauseReason, rAfter.ConsecutiveFailures)
	}
	foundFailEvent := false
	for _, ev := range sysPoster.events {
		if ev.Event.Action == protocol.ScheduleEventPaused && ev.Event.Reason == string(protocol.EmailAutomationPauseConsecutiveFailures) {
			foundFailEvent = true
		}
	}
	if !foundFailEvent {
		t.Fatalf("expected consecutive_failures paused system_event")
	}

	// Test 3 consecutive IMAP auth failures -> account enters needs_reauth.
	activeStatus := protocol.EmailAutomationStatusActive
	_, _ = svc.UpdateAutomation(ctx, user.ID, rule.ID, protocol.UpdateEmailAutomationRequest{Status: &activeStatus})

	now = now.Add(time.Minute)
	fp := &fakeFolderPoller{nextErr: errors.New("AUTHENTICATIONFAILED invalid credentials")}
	poller := NewPoller(svc, st, funnel,
		WithPollerFolderPoller(fp),
		WithPollerNowFunc(func() time.Time { return now }),
	)
	for i := 0; i < 3; i++ {
		if c := poller.PollOnce(ctx); c != 1 {
			t.Fatalf("auth fail attempt %d: expected 1 claimed cursor, got %d", i+1, c)
		}
		now = now.Add(20 * time.Minute) // advance past exponential backoff
	}
	acctAfter, _ := st.GetEmailAccountByID(ctx, user.ID, acct.ID)
	if acctAfter.Status != protocol.EmailAccountStatusNeedsReauth {
		t.Fatalf("expected account status needs_reauth after 3 auth failures, got %s", acctAfter.Status)
	}

	// Concurrent atomic deduplication test under -race: 8 goroutines racing on the same (automation, uid_validity, email_uid).
	var executed atomic.Int32
	raceExec := &countingTurnExecutor{counter: &executed}
	raceFunnel := NewFunnelEngine(svc, st, nil, raceExec, nil)
	freshRule, _ := st.GetEmailAutomation(ctx, user.ID, rule.ID)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			raceFunnel.ProcessEmail(ctx, acct, []store.EmailAutomation{freshRule}, 88, PolledEmailMessage{
				UID: 999, FromAddress: "bob@partner.com", Subject: "Race Email",
			})
		}()
	}
	wg.Wait()
	if executed.Load() != 1 {
		t.Fatalf("expected exactly 1 execution across 8 concurrent replicas, got %d", executed.Load())
	}
}

type countingTurnExecutor struct {
	counter *atomic.Int32
}

func (c *countingTurnExecutor) ExecuteEmailAutomationTurn(_ context.Context, _ EmailAutomationTurnInput) (EmailAutomationTurnResult, error) {
	c.counter.Add(1)
	return EmailAutomationTurnResult{Status: protocol.MessageStatusCompleted, AssistantMessageID: uuid.NewString()}, nil
}

func TestPhase2_UnattendedToolsRefusal_AndCatalogContract(t *testing.T) {
	ctx := context.Background()
	st, _, svc, _, user, bot, acct := setupPhase2Fixture(t)
	_ = st
	_ = acct

	prov := svc.NewToolProvider()
	interactiveCtx := agent.ExecutionContext{UserID: user.ID, BotID: bot.ID}
	unattendedCtx := agent.ExecutionContext{UserID: user.ID, BotID: bot.ID, Unattended: true, IsScheduled: true}

	// KV Cache invariant: Definitions() must be identical between interactive and unattended turns.
	intDefs := prov.Definitions(ctx, interactiveCtx)
	unattDefs := prov.Definitions(ctx, unattendedCtx)
	if len(intDefs) != 9 || len(unattDefs) != 9 {
		t.Fatalf("expected 9 email tools (5 phase1 + 4 phase2), got interactive=%d unattended=%d", len(intDefs), len(unattDefs))
	}

	// All 4 new tools must be AlwaysLoaded: false and DomainGroup: "Email".
	descs := prov.Descriptors(ctx, interactiveCtx)
	found := map[string]bool{}
	for _, d := range descs {
		if d.AlwaysLoaded {
			t.Fatalf("email tool %s must not be AlwaysLoaded", d.ID)
		}
		if d.DomainGroup != "Email" {
			t.Fatalf("email tool %s has wrong DomainGroup %q", d.ID, d.DomainGroup)
		}
		found[d.ID] = true
	}
	for _, name := range []string{ToolNameEmailAutomationCreate, ToolNameEmailAutomationList, ToolNameEmailAutomationUpdate, ToolNameEmailAutomationDelete} {
		if !found[name] {
			t.Fatalf("missing descriptor for %s", name)
		}
	}

	// Interactive create succeeds.
	createArgs, _ := json.Marshal(map[string]any{
		"title":       "Chat Created Rule",
		"instruction": "Notify me immediately",
	})
	res, err := prov.Execute(ctx, interactiveCtx, llm.ToolCall{ID: "c1", Name: ToolNameEmailAutomationCreate, Arguments: createArgs})
	if err != nil || res.IsError {
		t.Fatalf("interactive email_automation_create failed: err=%v res=%+v", err, res)
	}
	var created protocol.EmailAutomationDTO
	if err := json.Unmarshal([]byte(res.Content), &created); err != nil || created.ID == "" {
		t.Fatalf("unmarshal created automation: %v (%s)", err, res.Content)
	}

	// Unattended create / update / delete MUST be refused at runtime!
	for _, call := range []llm.ToolCall{
		{ID: "u1", Name: ToolNameEmailAutomationCreate, Arguments: createArgs},
		{ID: "u2", Name: ToolNameEmailAutomationUpdate, Arguments: json.RawMessage(fmt.Sprintf(`{"automation_id":%q,"title":"Hack"}`, created.ID))},
		{ID: "u3", Name: ToolNameEmailAutomationDelete, Arguments: json.RawMessage(fmt.Sprintf(`{"automation_id":%q}`, created.ID))},
	} {
		uRes, uErr := prov.Execute(ctx, unattendedCtx, call)
		if uErr == nil || !uRes.IsError {
			t.Fatalf("expected unattended %s to be refused, got err=%v res=%+v", call.Name, uErr, uRes)
		}
	}

	// Unattended list (read-only) MUST still succeed.
	listRes, listErr := prov.Execute(ctx, unattendedCtx, llm.ToolCall{ID: "u4", Name: ToolNameEmailAutomationList, Arguments: json.RawMessage(`{"scope":"bot"}`)})
	if listErr != nil || listRes.IsError {
		t.Fatalf("expected unattended email_automation_list to succeed, got err=%v res=%+v", listErr, listRes)
	}
}

func TestPhase2_RESTHandlers_Quota_AndAccountDisableDeleteCascade(t *testing.T) {
	ctx := context.Background()
	st, bus, svc, sysPoster, user, bot, acct := setupPhase2Fixture(t)

	// Cap active automations to 2 for quota test.
	polBytes, _ := json.Marshal(EmailPolicy{MaxActiveAutomationsPerUser: 2, SpendGuardUnreadLimit: 3})
	_, _ = st.SetSetting(ctx, store.SettingKeyEmailPolicy, polBytes)

	authSvc := auth.NewService(st, realtime.NewMemoryStateCache(), bus, auth.ServiceConfig{
		JWTSecret:       "test-phase2-secret-key-0123456789",
		AccessTokenTTL:  time.Hour,
		RefreshTokenTTL: 24 * time.Hour,
	})
	tok, _, err := authSvc.Signer().SignAccessToken(user.ID, user.Role, user.TokenVersion, time.Hour)
	if err != nil {
		t.Fatalf("SignAccessToken: %v", err)
	}
	authedReq := func(method, target, body string) *http.Request {
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, target, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		} else {
			r = httptest.NewRequest(method, target, nil)
		}
		r.Header.Set("Authorization", "Bearer "+tok)
		return r
	}

	mux := http.NewServeMux()
	h := NewHandler(svc, authSvc)
	h.RegisterRoutes(mux)

	// POST #1 & #2 succeed; #3 hits quota (400).
	var firstID string
	for i := 1; i <= 3; i++ {
		body := fmt.Sprintf(`{"bot_id":%q,"account_id":%q,"title":"Rule %d","instruction":"Notify %d"}`, bot.ID, acct.ID, i, i)
		req := authedReq(http.MethodPost, "/v1/email-automations", body)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if i <= 2 {
			if rec.Code != http.StatusCreated {
				t.Fatalf("POST #%d expected 201, got %d: %s", i, rec.Code, rec.Body.String())
			}
			var env struct {
				Data protocol.EmailAutomationDTO `json:"data"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &env)
			if i == 1 {
				firstID = env.Data.ID
			}
		} else if rec.Code != http.StatusConflict {
			t.Fatalf("POST #3 expected 409 quota error, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// Non-UUID PATCH / DELETE returns clean 404 (not 500).
	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
		req := authedReq(method, "/v1/email-automations/not-a-valid-uuid", `{"title":"x"}`)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s non-UUID expected 404, got %d: %s", method, rec.Code, rec.Body.String())
		}
	}

	// GET list returns 2 automations and account AutomationCount == 2.
	getReq := authedReq(http.MethodGet, "/v1/email-automations?bot_id="+bot.ID, "")
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET list expected 200, got %d", getRec.Code)
	}
	var listEnv struct {
		Data protocol.ListEmailAutomationsResponse `json:"data"`
	}
	_ = json.Unmarshal(getRec.Body.Bytes(), &listEnv)
	if len(listEnv.Data.Active) != 2 {
		t.Fatalf("expected 2 active automations, got %d", len(listEnv.Data.Active))
	}

	// Subscribe to SSE before disabling account -> must pause active rules with pause_reason=account_error.
	sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(user.ID))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	disabledStatus := protocol.EmailAccountStatusDisabled
	if _, err := svc.UpdateAccount(ctx, user.ID, acct.ID, protocol.UpdateEmailAccountRequest{Status: &disabledStatus}); err != nil {
		t.Fatalf("UpdateAccount disable: %v", err)
	}
	a1, _ := st.GetEmailAutomation(ctx, user.ID, firstID)
	if a1.Status != protocol.EmailAutomationStatusPaused || a1.PauseReason != protocol.EmailAutomationPauseAccountError {
		t.Fatalf("expected rule paused with account_error on account disable, got status=%s reason=%s", a1.Status, a1.PauseReason)
	}
	if len(sysPoster.events) == 0 {
		t.Fatalf("expected system_event on account disable pause")
	}

	// Deleting account cascades automations and broadcasts deleted=true SSE events.
	if err := svc.DeleteAccount(ctx, user.ID, acct.ID); err != nil {
		t.Fatalf("DeleteAccount: %v", err)
	}
	remaining, _ := st.ListEmailAutomations(ctx, store.EmailAutomationFilter{UserID: user.ID, IncludePaused: true})
	if len(remaining) != 0 {
		t.Fatalf("expected 0 automations after account delete cascade, got %d", len(remaining))
	}
}

func TestPhase2_AdaptiveIntervals_ErrorBackoff_AndRunPruning(t *testing.T) {
	pol := defaultEmailPolicy()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	tRecent := now.Add(-5 * time.Minute)
	tNormal := now.Add(-45 * time.Minute)
	tIdle := now.Add(-4 * time.Hour)

	if got := computeAdaptivePollInterval(pol, now, &tRecent, false, false); got != 15 {
		t.Fatalf("recent mail expected 15s, got %d", got)
	}
	if got := computeAdaptivePollInterval(pol, now, &tNormal, false, false); got != 60 {
		t.Fatalf("normal mail expected 60s, got %d", got)
	}
	if got := computeAdaptivePollInterval(pol, now, &tIdle, false, false); got != 300 {
		t.Fatalf("idle mail expected 300s, got %d", got)
	}
	if got := computeAdaptivePollInterval(pol, now, &tIdle, true, false); got != 15 {
		t.Fatalf("new mail arrived expected 15s, got %d", got)
	}

	if got := computeErrorBackoffSeconds(pol, 1); got != 60 {
		t.Fatalf("backoff(1) expected 60, got %d", got)
	}
	if got := computeErrorBackoffSeconds(pol, 2); got != 120 {
		t.Fatalf("backoff(2) expected 120, got %d", got)
	}
	if got := computeErrorBackoffSeconds(pol, 10); got != 900 {
		t.Fatalf("backoff(10) expected cap 900, got %d", got)
	}

	// Verify PruneOldEmailAutomationRuns removes expired runs only.
	ctx := context.Background()
	st := store.NewMemoryStore()
	_, _, _ = st.TryCreateEmailAutomationRun(ctx, store.EmailAutomationRun{
		ID: "old-run", AutomationID: "a1", UserID: "u1", BotID: "b1", AccountID: "acc1",
		UIDValidity: 1, EmailUID: 1, StageReached: store.EmailRunStageTriggered,
		CreatedAt: now.Add(-40 * 24 * time.Hour),
	})
	_, _, _ = st.TryCreateEmailAutomationRun(ctx, store.EmailAutomationRun{
		ID: "fresh-run", AutomationID: "a1", UserID: "u1", BotID: "b1", AccountID: "acc1",
		UIDValidity: 1, EmailUID: 2, StageReached: store.EmailRunStageTriggered,
		CreatedAt: now.Add(-2 * 24 * time.Hour),
	})
	pruned, err := st.PruneOldEmailAutomationRuns(ctx, now.Add(-30*24*time.Hour))
	if err != nil || pruned != 1 {
		t.Fatalf("expected 1 pruned run, got pruned=%d err=%v", pruned, err)
	}
}

func TestPhase2_LegacySystemEventCompatUnmarshal(t *testing.T) {
	raw := `{"type":"email_automation_created","title":"VIP Mail","automation_id":"auto-123"}`
	var dto protocol.SystemEventDTO
	if err := json.Unmarshal([]byte(raw), &dto); err != nil {
		t.Fatalf("Unmarshal legacy system event: %v", err)
	}
	if dto.Type != protocol.SystemEventEmailAutomationChanged || dto.Action != protocol.ScheduleEventCreated || dto.AutomationID != "auto-123" {
		t.Fatalf("unexpected normalized SystemEventDTO: %+v", dto)
	}
}
