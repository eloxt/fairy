package email

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	defaultPollerTickInterval      = 5 * time.Second
	defaultPollerClaimLimit        = 10
	defaultPollerLockDuration      = 2 * time.Minute
	defaultPollerMaxBatch          = 25
	defaultAuthFailReauthThreshold = 3
	activeMailWindow               = 10 * time.Minute
	normalMailWindow               = 2 * time.Hour
	pruneRunsInterval              = 6 * time.Hour
)

// FolderPoller abstracts IMAP PollFolder for deterministic unit testing and production MailClient use.
type FolderPoller interface {
	PollFolder(
		ctx context.Context,
		creds MailCredentials,
		folder string,
		initialized bool,
		prevUIDValidity int64,
		lastSeenUID int64,
		maxBatch int,
	) (FolderPollSnapshot, error)
}

// Poller is a multi-replica-safe, adaptive-backoff IMAP folder poller that claims due cursors
// with FOR UPDATE SKIP LOCKED and feeds newly arrived messages into FunnelEngine.
type Poller struct {
	svc          *Service
	store        store.Store
	funnel       *FunnelEngine
	folderPoller FolderPoller
	workerID     string
	tickInterval time.Duration
	claimLimit   int
	lockDuration time.Duration
	maxBatch     int
	nowFn        func() time.Time
	logger       *slog.Logger

	pruneMu     sync.Mutex
	lastPruneAt time.Time
}

type PollerOption func(*Poller)

func WithPollerTickInterval(d time.Duration) PollerOption {
	return func(p *Poller) {
		if d > 0 {
			p.tickInterval = d
		}
	}
}

func WithPollerLockDuration(d time.Duration) PollerOption {
	return func(p *Poller) {
		if d > 0 {
			p.lockDuration = d
		}
	}
}

func WithPollerWorkerID(id string) PollerOption {
	return func(p *Poller) {
		if id != "" {
			p.workerID = id
		}
	}
}

func WithPollerFolderPoller(fp FolderPoller) PollerOption {
	return func(p *Poller) {
		if fp != nil {
			p.folderPoller = fp
		}
	}
}

func WithPollerNowFunc(fn func() time.Time) PollerOption {
	return func(p *Poller) {
		if fn != nil {
			p.nowFn = fn
		}
	}
}

func WithPollerLogger(l *slog.Logger) PollerOption {
	return func(p *Poller) {
		if l != nil {
			p.logger = l
		}
	}
}

func NewPoller(svc *Service, st store.Store, funnel *FunnelEngine, opts ...PollerOption) *Poller {
	host, _ := os.Hostname()
	workerID := fmt.Sprintf("poller-%s-%s", host, uuid.NewString()[:8])
	var fp FolderPoller
	if svc != nil && svc.client != nil {
		fp = svc.client
	}
	p := &Poller{
		svc:          svc,
		store:        st,
		funnel:       funnel,
		folderPoller: fp,
		workerID:     workerID,
		tickInterval: defaultPollerTickInterval,
		claimLimit:   defaultPollerClaimLimit,
		lockDuration: defaultPollerLockDuration,
		maxBatch:     defaultPollerMaxBatch,
		nowFn:        func() time.Time { return time.Now().UTC() },
		logger:       slog.Default(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

func (p *Poller) now() time.Time {
	if p.nowFn != nil {
		return p.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Run executes the adaptive polling loop until ctx is canceled.
func (p *Poller) Run(ctx context.Context) {
	if p == nil {
		return
	}
	ticker := time.NewTicker(p.tickInterval)
	defer ticker.Stop()

	p.PollOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.PollOnce(ctx)
			p.maybePruneRuns(ctx)
		}
	}
}

func (p *Poller) maybePruneRuns(ctx context.Context) {
	now := p.now()
	p.pruneMu.Lock()
	if !p.lastPruneAt.IsZero() && now.Sub(p.lastPruneAt) < pruneRunsInterval {
		p.pruneMu.Unlock()
		return
	}
	p.lastPruneAt = now
	p.pruneMu.Unlock()

	pol := defaultEmailPolicy()
	if p.svc != nil {
		pol = p.svc.getPolicy(ctx)
	}
	cutoff := now.Add(-time.Duration(pol.RunRetentionDays) * 24 * time.Hour)
	if _, err := p.store.PruneOldEmailAutomationRuns(ctx, cutoff); err != nil && p.logger != nil {
		p.logger.Warn("email_poller_prune_runs_failed", "error", err)
	}
}

// PollOnce claims up to claimLimit due cursors and processes each folder once.
// Returns the number of claimed cursors processed.
func (p *Poller) PollOnce(ctx context.Context) int {
	if p == nil || p.store == nil || p.folderPoller == nil {
		return 0
	}
	now := p.now()
	cursors, err := p.store.ClaimDueEmailFolderCursors(ctx, p.workerID, now, p.lockDuration, p.claimLimit)
	if err != nil {
		if ctx.Err() == nil && p.logger != nil {
			p.logger.Warn("email_poller_claim_cursors_failed", "error", err)
		}
		return 0
	}
	for _, cursor := range cursors {
		if ctx.Err() != nil {
			break
		}
		p.pollCursor(ctx, cursor)
	}
	return len(cursors)
}

func (p *Poller) pollCursor(ctx context.Context, cursor store.EmailFolderCursor) {
	cursor.LockedBy = p.workerID
	renewCtx, stopRenew := context.WithCancel(ctx)
	var renewWG sync.WaitGroup
	renewInterval := p.lockDuration / 3
	if renewInterval < 10*time.Millisecond {
		renewInterval = 10 * time.Millisecond
	}
	renewWG.Add(1)
	go func() {
		defer renewWG.Done()
		ticker := time.NewTicker(renewInterval)
		defer ticker.Stop()
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-ticker.C:
				renewed, rErr := p.store.RenewEmailFolderCursorLease(renewCtx, cursor.ID, p.workerID, p.now().Add(p.lockDuration))
				if rErr != nil {
					if renewCtx.Err() == nil && p.logger != nil {
						p.logger.Warn("email_poller_lease_renew_failed", "cursor_id", cursor.ID, "worker_id", p.workerID, "error", rErr)
					}
					return
				}
				if !renewed {
					if p.logger != nil {
						p.logger.Warn("email_poller_lease_lost", "cursor_id", cursor.ID, "worker_id", p.workerID)
					}
					return
				}
			}
		}
	}()
	var stopOnce sync.Once
	stopLeaseRenewal := func() {
		stopOnce.Do(func() {
			stopRenew()
			renewWG.Wait()
		})
	}
	defer stopLeaseRenewal()

	now := p.now()
	pol := defaultEmailPolicy()
	if p.svc != nil {
		pol = p.svc.getPolicy(ctx)
	}

	acct, err := p.store.GetEmailAccountByIDInternal(ctx, cursor.AccountID)
	if err != nil {
		return
	}
	if acct.Status != protocol.EmailAccountStatusConnected && acct.Status != protocol.EmailAccountStatusError {
		// Release lock without polling disabled or needs_reauth accounts.
		stopLeaseRenewal()
		cursor.NextPollAt = now.Add(time.Duration(pol.PollIdleSeconds) * time.Second)
		cursor.PollIntervalSeconds = pol.PollIdleSeconds
		_ = p.store.UpdateEmailFolderCursor(ctx, cursor)
		return
	}

	rules, err := p.store.ListActiveEmailAutomationsByAccountFolder(ctx, cursor.AccountID, cursor.Folder)
	if err != nil || len(rules) == 0 {
		stopLeaseRenewal()
		cursor.NextPollAt = now.Add(time.Duration(pol.PollIdleSeconds) * time.Second)
		cursor.PollIntervalSeconds = pol.PollIdleSeconds
		_ = p.store.UpdateEmailFolderCursor(ctx, cursor)
		return
	}

	creds, err := p.svc.accountCredentials(acct)
	if err != nil {
		stopLeaseRenewal()
		p.handlePollError(ctx, acct, cursor, pol, now, err)
		return
	}

	pollCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	snap, pollErr := p.folderPoller.PollFolder(
		pollCtx,
		creds,
		cursor.Folder,
		cursor.Initialized,
		cursor.UIDValidity,
		cursor.LastSeenUID,
		p.maxBatch,
	)
	cancel()
	if pollErr != nil {
		stopLeaseRenewal()
		p.handlePollError(ctx, acct, cursor, pol, now, pollErr)
		return
	}

	// Successful IMAP sync: recover transient account error state if needed.
	if acct.Status == protocol.EmailAccountStatusError || acct.ConsecutiveFailures > 0 {
		_ = p.store.UpdateEmailAccountStatus(ctx, acct.UserID, acct.ID, protocol.EmailAccountStatusConnected, "", 0, nil)
		if p.svc != nil && acct.Status != protocol.EmailAccountStatusConnected {
			p.svc.broadcastEmailConnectionUpdated(ctx, acct.UserID, acct.ID, protocol.SyncOpUpsert, string(protocol.EmailAccountStatusConnected))
		}
	}

	polledAt := now
	cursor.LastPolledAt = &polledAt
	cursor.ConsecutiveErrors = 0
	cursor.LastError = ""
	cursor.UIDValidity = int64(snap.UIDValidity)

	if snap.BaselineReset {
		// Strict UIDNEXT-1 anchor (initial sync or UIDVALIDITY rotation): zero historical replay.
		stopLeaseRenewal()
		cursor.Initialized = true
		cursor.LastSeenUID = snap.BaselineUID
		cursor.PollIntervalSeconds = pol.PollNormalSeconds
		cursor.NextPollAt = now.Add(time.Duration(pol.PollNormalSeconds) * time.Second)
		_ = p.store.UpdateEmailFolderCursor(ctx, cursor)
		return
	}

	if len(snap.Messages) > 0 {
		newMailAt := now
		cursor.LastNewMailAt = &newMailAt
		if p.funnel != nil {
			for _, msg := range snap.Messages {
				if ctx.Err() != nil {
					break
				}
				p.funnel.ProcessEmail(ctx, acct, rules, snap.UIDValidity, msg)
			}
		}
	}

	if snap.HighestObservedUID > cursor.LastSeenUID {
		cursor.LastSeenUID = snap.HighestObservedUID
	}
	cursor.Initialized = true

	nextInterval := computeAdaptivePollInterval(pol, now, cursor.LastNewMailAt, len(snap.Messages) > 0, snap.HasMore)
	cursor.PollIntervalSeconds = nextInterval
	cursor.NextPollAt = now.Add(time.Duration(nextInterval) * time.Second)
	stopLeaseRenewal()
	_ = p.store.UpdateEmailFolderCursor(ctx, cursor)
}

func (p *Poller) handlePollError(
	ctx context.Context,
	acct store.UserEmailAccount,
	cursor store.EmailFolderCursor,
	pol EmailPolicy,
	now time.Time,
	pollErr error,
) {
	code, safeMsg := sanitizeMailError(ctx, pollErr)
	cursor.ConsecutiveErrors++
	cursor.LastError = truncateRunes(safeMsg, 240)
	polledAt := now
	cursor.LastPolledAt = &polledAt

	backoffSec := computeErrorBackoffSeconds(pol, cursor.ConsecutiveErrors)
	cursor.PollIntervalSeconds = backoffSec
	cursor.NextPollAt = now.Add(time.Duration(backoffSec) * time.Second)
	_ = p.store.UpdateEmailFolderCursor(ctx, cursor)

	if code == "auth_failed" {
		nextFailures := acct.ConsecutiveFailures + 1
		if nextFailures >= defaultAuthFailReauthThreshold {
			if p.svc != nil {
				p.svc.markAccountNeedsReauthAndPauseAutomations(ctx, acct.UserID, acct.ID, safeMsg, nextFailures, nil)
			} else {
				_ = p.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
					if uErr := tx.UpdateEmailAccountStatus(txCtx, acct.UserID, acct.ID, protocol.EmailAccountStatusNeedsReauth, safeMsg, nextFailures, nil); uErr != nil {
						return uErr
					}
					_, pErr := tx.PauseActiveEmailAutomationsByAccount(txCtx, acct.UserID, acct.ID, protocol.EmailAutomationPauseAccountError)
					return pErr
				})
			}
		} else {
			_ = p.store.UpdateEmailAccountStatus(ctx, acct.UserID, acct.ID, acct.Status, safeMsg, nextFailures, nil)
		}
		return
	}

	if p.logger != nil {
		p.logger.Warn("email_poller_folder_sync_failed",
			"account_id", acct.ID,
			"folder", cursor.Folder,
			"error_code", code,
			"consecutive_errors", cursor.ConsecutiveErrors,
			"backoff_seconds", backoffSec,
		)
	}
}

// computeAdaptivePollInterval chooses 15s (active) -> 60s (normal) -> 300s (idle).
func computeAdaptivePollInterval(pol EmailPolicy, now time.Time, lastNewMailAt *time.Time, gotNewMail, hasMore bool) int {
	if hasMore || gotNewMail {
		return pol.PollActiveSeconds
	}
	if lastNewMailAt == nil {
		return pol.PollNormalSeconds
	}
	elapsed := now.Sub(*lastNewMailAt)
	switch {
	case elapsed <= activeMailWindow:
		return pol.PollActiveSeconds
	case elapsed <= normalMailWindow:
		return pol.PollNormalSeconds
	default:
		return pol.PollIdleSeconds
	}
}

// computeErrorBackoffSeconds applies exponential backoff capped at PollMaxBackoffSeconds (15m = 900s).
func computeErrorBackoffSeconds(pol EmailPolicy, consecutiveErrors int) int {
	if consecutiveErrors <= 0 {
		return pol.PollNormalSeconds
	}
	sec := pol.PollNormalSeconds
	for i := 1; i < consecutiveErrors; i++ {
		sec *= 2
		if sec >= pol.PollMaxBackoffSeconds {
			return pol.PollMaxBackoffSeconds
		}
	}
	if sec > pol.PollMaxBackoffSeconds {
		return pol.PollMaxBackoffSeconds
	}
	return sec
}
