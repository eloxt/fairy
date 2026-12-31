package push

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	defaultQueueSize   = 512
	defaultWorkerCount = 4
)

// Dispatcher asynchronously delivers push notifications without blocking chat or scheduler paths.
type Dispatcher struct {
	store   store.Store
	cache   realtime.StateCache
	senders map[string]PlatformSender
	active  bool
	nowFn   func() time.Time

	queue    chan Notification
	mu       sync.RWMutex
	closed   bool
	workers  sync.WaitGroup
	inFlight sync.WaitGroup
	baseCtx  context.Context
	cancel   context.CancelFunc
}

type DispatcherOptions struct {
	Store       store.Store
	Cache       realtime.StateCache
	Senders     []PlatformSender
	QueueSize   int
	WorkerCount int
	NowFn       func() time.Time
}

func NewDispatcher(opts DispatcherOptions) *Dispatcher {
	qSize := opts.QueueSize
	if qSize <= 0 {
		qSize = defaultQueueSize
	}
	wCount := opts.WorkerCount
	if wCount <= 0 {
		wCount = defaultWorkerCount
	}

	senders := make(map[string]PlatformSender)
	active := false
	for _, s := range opts.Senders {
		if s == nil {
			continue
		}
		plat := strings.ToLower(strings.TrimSpace(s.Platform()))
		if plat == "" {
			continue
		}
		senders[plat] = s
		switch s.(type) {
		case *NoopSender, *FCMSender:
			// No-op senders do not require background delivery work.
		default:
			active = true
		}
	}

	baseCtx, cancel := context.WithCancel(context.Background())
	d := &Dispatcher{
		store:   opts.Store,
		cache:   opts.Cache,
		senders: senders,
		active:  active,
		nowFn:   opts.NowFn,
		queue:   make(chan Notification, qSize),
		baseCtx: baseCtx,
		cancel:  cancel,
	}

	for i := 0; i < wCount; i++ {
		d.workers.Add(1)
		go d.workerLoop()
	}
	return d
}

func (d *Dispatcher) now() time.Time {
	if d.nowFn != nil {
		return d.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Enabled reports whether at least one real push sender (e.g. APNs) is active.
func (d *Dispatcher) Enabled() bool {
	return d != nil && d.active
}

// Enqueue adds a notification to the bounded async queue. Never blocks callers.
func (d *Dispatcher) Enqueue(n Notification) {
	if d == nil || !d.active || d.store == nil {
		return
	}
	if strings.TrimSpace(n.UserID) == "" {
		return
	}
	d.mu.RLock()
	if d.closed {
		d.mu.RUnlock()
		return
	}
	d.inFlight.Add(1)
	select {
	case d.queue <- n:
	default:
		d.inFlight.Done()
		slog.Warn("push dispatcher queue full, dropping notification",
			"event_type", n.EventType,
			"bot_id", n.BotID,
		)
	}
	d.mu.RUnlock()
}

// WaitIdle blocks until all currently queued notifications have finished processing or ctx expires.
func (d *Dispatcher) WaitIdle(ctx context.Context) error {
	if d == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		d.inFlight.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close gracefully drains queued notifications and stops worker goroutines.
func (d *Dispatcher) Close() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	close(d.queue)
	d.mu.Unlock()

	d.workers.Wait()
	d.cancel()
	return nil
}

func (d *Dispatcher) workerLoop() {
	defer d.workers.Done()
	for n := range d.queue {
		d.deliver(d.baseCtx, n)
		d.inFlight.Done()
	}
}

func (d *Dispatcher) deliver(ctx context.Context, n Notification) {
	tokens, err := d.store.ListActivePushTokensByUserID(ctx, n.UserID)
	if err != nil {
		slog.Warn("push: list active tokens failed", "error", err)
		return
	}
	if len(tokens) == 0 {
		return
	}

	badge, err := d.store.CountTotalUnreadByUser(ctx, n.UserID)
	if err != nil {
		slog.Warn("push: count total unread failed", "error", err)
		badge = 0
	}
	if badge < 0 {
		badge = 0
	}

	now := d.now()
	for _, tok := range tokens {
		sender := d.senders[strings.ToLower(strings.TrimSpace(tok.Platform))]
		if sender == nil {
			continue
		}
		if _, isNoop := sender.(*NoopSender); isNoop {
			continue
		}
		if _, isFCM := sender.(*FCMSender); isFCM {
			continue
		}

		// 1. Suppress popup for mobile devices currently holding an active foreground SSE stream.
		if d.cache != nil && strings.TrimSpace(tok.SessionID) != "" {
			if _, fgActive, fgErr := d.cache.GetKV(ctx, MobileForegroundCacheKey(n.UserID, tok.SessionID)); fgErr == nil && fgActive {
				continue
			}
		}

		// 2. Respect per-device quiet hours in the user's configured IANA timezone.
		if IsQuietHour(tok, now) {
			continue
		}

		perDevice := n
		if n.renderForLocale != nil {
			loc := protocol.ResolveLocale(tok.Locale)
			perDevice.Title, perDevice.Body = n.renderForLocale(loc)
		}

		res := sender.Send(ctx, tok, perDevice, badge)
		if res.PermanentInvalid {
			if _, delErr := d.store.DeletePushTokenByValue(ctx, tok.Platform, tok.PushToken); delErr != nil {
				slog.Warn("push: delete permanently invalid token failed", "token_id", tok.ID, "error", delErr)
			} else {
				slog.Info("push: cleaned up invalid push token", "token_id", tok.ID, "platform", tok.Platform, "reason", res.Reason)
			}
			continue
		}
		if res.Err != nil {
			slog.Warn("push: delivery failed",
				"token_id", tok.ID,
				"platform", tok.Platform,
				"event_type", n.EventType,
				"status", res.StatusCode,
				"reason", res.Reason,
				"error", res.Err,
			)
		}
	}
}

func resolvePushTitleForLocale(botName, locale string) string {
	title := strings.TrimSpace(botName)
	if title == "" {
		return "Fairy"
	}
	return SanitizePushBodyForLocale(title, 40, locale)
}

func (d *Dispatcher) NotifyScheduleTriggered(userID, botID, botName, scheduleRunID, messageID, preview string) {
	if d == nil || !d.active {
		return
	}
	collapseID := ""
	if strings.TrimSpace(scheduleRunID) != "" {
		collapseID = "sched:" + strings.TrimSpace(scheduleRunID)
	}
	d.Enqueue(Notification{
		UserID:     userID,
		EventType:  EventScheduleTriggered,
		BotID:      botID,
		BotName:    botName,
		MessageID:  messageID,
		Title:      resolvePushTitleForLocale(botName, protocol.DefaultLocale),
		Body:       formatSchedulePushBody(preview, protocol.DefaultLocale),
		CollapseID: collapseID,
		renderForLocale: func(locale string) (string, string) {
			return resolvePushTitleForLocale(botName, locale), formatSchedulePushBody(preview, locale)
		},
	})
}

func (d *Dispatcher) NotifyEmailAutomationTriggered(userID, botID, botName, automationRunID, messageID, preview string) {
	if d == nil || !d.active {
		return
	}
	collapseID := ""
	if strings.TrimSpace(automationRunID) != "" {
		collapseID = "email_auto:" + strings.TrimSpace(automationRunID)
	}
	d.Enqueue(Notification{
		UserID:     userID,
		EventType:  EventEmailAutomationTriggered,
		BotID:      botID,
		BotName:    botName,
		MessageID:  messageID,
		Title:      resolvePushTitleForLocale(botName, protocol.DefaultLocale),
		Body:       formatEmailAutomationPushBody(preview, protocol.DefaultLocale),
		CollapseID: collapseID,
		renderForLocale: func(locale string) (string, string) {
			return resolvePushTitleForLocale(botName, locale), formatEmailAutomationPushBody(preview, locale)
		},
	})
}

func (d *Dispatcher) NotifyRunFinished(userID, botID, botName, runID, messageID, summary string) {
	if d == nil || !d.active {
		return
	}
	collapseID := ""
	if strings.TrimSpace(runID) != "" {
		collapseID = "run:" + strings.TrimSpace(runID)
	}
	d.Enqueue(Notification{
		UserID:     userID,
		EventType:  EventRunFinished,
		BotID:      botID,
		BotName:    botName,
		MessageID:  messageID,
		Title:      resolvePushTitleForLocale(botName, protocol.DefaultLocale),
		Body:       formatRunFinishedPushBody(summary, protocol.DefaultLocale),
		CollapseID: collapseID,
		renderForLocale: func(locale string) (string, string) {
			return resolvePushTitleForLocale(botName, locale), formatRunFinishedPushBody(summary, locale)
		},
	})
}

func (d *Dispatcher) NotifyApprovalRequired(userID, botID, botName string, approval protocol.ToolApprovalDTO) {
	if d == nil || !d.active {
		return
	}
	var exp *time.Time
	if !approval.ExpiresAt.IsZero() {
		t := approval.ExpiresAt.UTC()
		exp = &t
	}
	d.Enqueue(Notification{
		UserID:     userID,
		EventType:  EventApprovalRequired,
		BotID:      botID,
		BotName:    botName,
		MessageID:  approval.MessageID,
		ApprovalID: approval.ID,
		Title:      FormatApprovalPushTitleForLocale(botName, approval, protocol.DefaultLocale),
		Body:       FormatApprovalPushBodyForLocale(approval, protocol.DefaultLocale),
		Category:   CategoryApproval,
		CollapseID: "approval:" + approval.ID,
		Expiration: exp,
		renderForLocale: func(locale string) (string, string) {
			return FormatApprovalPushTitleForLocale(botName, approval, locale), FormatApprovalPushBodyForLocale(approval, locale)
		},
	})
}

func (d *Dispatcher) NotifyQuestionRequired(userID, botID, botName string, question protocol.ToolQuestionDTO) {
	if d == nil || !d.active {
		return
	}
	firstPrompt := ""
	if len(question.Questions) > 0 {
		firstPrompt = question.Questions[0].Prompt
	}
	var exp *time.Time
	if !question.ExpiresAt.IsZero() {
		t := question.ExpiresAt.UTC()
		exp = &t
	}
	d.Enqueue(Notification{
		UserID:     userID,
		EventType:  EventQuestionRequired,
		BotID:      botID,
		BotName:    botName,
		MessageID:  question.MessageID,
		QuestionID: question.ID,
		Title:      resolvePushTitleForLocale(botName, protocol.DefaultLocale),
		Body:       FormatQuestionPushBodyForLocale(firstPrompt, protocol.DefaultLocale),
		CollapseID: "question:" + question.ID,
		Expiration: exp,
		renderForLocale: func(locale string) (string, string) {
			return resolvePushTitleForLocale(botName, locale), FormatQuestionPushBodyForLocale(firstPrompt, locale)
		},
	})
}

func (d *Dispatcher) NotifyBrowserHandoffRequired(userID, botID, botName string, handoff protocol.BrowserHandoffDTO) {
	if d == nil || !d.active {
		return
	}
	var exp *time.Time
	if !handoff.ExpiresAt.IsZero() {
		t := handoff.ExpiresAt.UTC()
		exp = &t
	}
	d.Enqueue(Notification{
		UserID:      userID,
		EventType:   EventBrowserHandoffRequired,
		BotID:       botID,
		BotName:     botName,
		MessageID:   handoff.MessageID,
		HandoffID:   handoff.ID,
		HandoffKind: string(handoff.Kind),
		Title:       resolvePushTitleForLocale(botName, protocol.DefaultLocale),
		Body:        FormatBrowserHandoffPushBodyForLocale(handoff, protocol.DefaultLocale),
		CollapseID:  "browser_handoff:" + handoff.ID,
		Expiration:  exp,
		renderForLocale: func(locale string) (string, string) {
			return resolvePushTitleForLocale(botName, locale), FormatBrowserHandoffPushBodyForLocale(handoff, locale)
		},
	})
}
