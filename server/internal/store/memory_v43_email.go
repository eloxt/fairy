package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func cloneEmailAccount(a UserEmailAccount) UserEmailAccount {
	if a.LastTestedAt != nil {
		t := *a.LastTestedAt
		a.LastTestedAt = &t
	}
	return a
}

func cloneEmailSendReceipt(r EmailSendReceipt) EmailSendReceipt {
	if r.AccountID != nil {
		v := *r.AccountID
		r.AccountID = &v
	}
	return r
}

func cloneEmailFolderCursor(c EmailFolderCursor) EmailFolderCursor {
	if c.LockedUntil != nil {
		t := *c.LockedUntil
		c.LockedUntil = &t
	}
	if c.LastPolledAt != nil {
		t := *c.LastPolledAt
		c.LastPolledAt = &t
	}
	if c.LastNewMailAt != nil {
		t := *c.LastNewMailAt
		c.LastNewMailAt = &t
	}
	return c
}

func cloneEmailAutomation(a EmailAutomation) EmailAutomation {
	if a.FromFilters != nil {
		cp := make([]string, len(a.FromFilters))
		copy(cp, a.FromFilters)
		a.FromFilters = cp
	} else {
		a.FromFilters = []string{}
	}
	if a.SubjectContains != nil {
		cp := make([]string, len(a.SubjectContains))
		copy(cp, a.SubjectContains)
		a.SubjectContains = cp
	} else {
		a.SubjectContains = []string{}
	}
	if a.LastTriggeredAt != nil {
		t := *a.LastTriggeredAt
		a.LastTriggeredAt = &t
	}
	if a.LastCheckedAt != nil {
		t := *a.LastCheckedAt
		a.LastCheckedAt = &t
	}
	return a
}

func cloneEmailAutomationRun(r EmailAutomationRun) EmailAutomationRun {
	if r.DecisionConfidence != nil {
		v := *r.DecisionConfidence
		r.DecisionConfidence = &v
	}
	if r.AssistantMessageID != nil {
		v := *r.AssistantMessageID
		r.AssistantMessageID = &v
	}
	if r.FinishedAt != nil {
		t := *r.FinishedAt
		r.FinishedAt = &t
	}
	return r
}

func (m *MemoryStore) countAutomationsForAccountLocked(accountID string) int {
	n := 0
	for _, ea := range m.state.emailAutomations {
		if ea.AccountID == accountID {
			n++
		}
	}
	return n
}

func (m *MemoryStore) enrichEmailAutomationLocked(a EmailAutomation) EmailAutomation {
	out := cloneEmailAutomation(a)
	if b, ok := m.state.bots[out.BotID]; ok {
		out.BotName = b.Name
	}
	if acc, ok := m.state.emailAccounts[out.AccountID]; ok {
		out.AccountEmail = acc.EmailAddress
	}
	return out
}

func (m *MemoryStore) CreateEmailAccount(_ context.Context, acct UserEmailAccount) (UserEmailAccount, error) {
	unlock := m.lock()
	defer unlock()

	now := time.Now().UTC()
	if strings.TrimSpace(acct.ID) == "" {
		acct.ID = uuid.NewString()
	}
	if strings.TrimSpace(acct.ProviderPreset) == "" {
		acct.ProviderPreset = "custom"
	}
	if acct.IMAPTLSMode == "" {
		acct.IMAPTLSMode = protocol.EmailTLSModeTLS
	}
	if acct.SMTPTLSMode == "" {
		acct.SMTPTLSMode = protocol.EmailTLSModeTLS
	}
	if acct.Status == "" {
		acct.Status = protocol.EmailAccountStatusConnected
	}
	addrLower := strings.ToLower(strings.TrimSpace(acct.EmailAddress))
	for _, existing := range m.state.emailAccounts {
		if existing.UserID == acct.UserID && strings.ToLower(strings.TrimSpace(existing.EmailAddress)) == addrLower {
			return UserEmailAccount{}, ErrConflict
		}
	}
	if acct.IsDefault {
		for id, existing := range m.state.emailAccounts {
			if existing.UserID == acct.UserID && existing.IsDefault {
				existing.IsDefault = false
				existing.UpdatedAt = now
				m.state.emailAccounts[id] = existing
			}
		}
	}
	if acct.CreatedAt.IsZero() {
		acct.CreatedAt = now
	}
	if acct.UpdatedAt.IsZero() {
		acct.UpdatedAt = now
	}
	m.state.emailAccounts[acct.ID] = cloneEmailAccount(acct)
	return cloneEmailAccount(acct), nil
}

func (m *MemoryStore) GetEmailAccountByID(_ context.Context, userID, accountID string) (UserEmailAccount, error) {
	unlock := m.lock()
	defer unlock()

	a, ok := m.state.emailAccounts[accountID]
	if !ok || a.UserID != userID {
		return UserEmailAccount{}, ErrNotFound
	}
	out := cloneEmailAccount(a)
	out.AutomationCount = m.countAutomationsForAccountLocked(out.ID)
	return out, nil
}

func (m *MemoryStore) GetEmailAccountByIDInternal(_ context.Context, accountID string) (UserEmailAccount, error) {
	unlock := m.lock()
	defer unlock()

	a, ok := m.state.emailAccounts[accountID]
	if !ok {
		return UserEmailAccount{}, ErrNotFound
	}
	out := cloneEmailAccount(a)
	out.AutomationCount = m.countAutomationsForAccountLocked(out.ID)
	return out, nil
}

func (m *MemoryStore) ListEmailAccounts(_ context.Context, userID string) ([]UserEmailAccount, error) {
	unlock := m.lock()
	defer unlock()

	out := make([]UserEmailAccount, 0)
	for _, a := range m.state.emailAccounts {
		if a.UserID == userID {
			cp := cloneEmailAccount(a)
			cp.AutomationCount = m.countAutomationsForAccountLocked(cp.ID)
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDefault != out[j].IsDefault {
			return out[i].IsDefault
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) UpdateEmailAccount(_ context.Context, acct UserEmailAccount) (UserEmailAccount, error) {
	unlock := m.lock()
	defer unlock()

	cur, ok := m.state.emailAccounts[acct.ID]
	if !ok || cur.UserID != acct.UserID {
		return UserEmailAccount{}, ErrNotFound
	}
	addrLower := strings.ToLower(strings.TrimSpace(acct.EmailAddress))
	for id, existing := range m.state.emailAccounts {
		if id != acct.ID && existing.UserID == acct.UserID && strings.ToLower(strings.TrimSpace(existing.EmailAddress)) == addrLower {
			return UserEmailAccount{}, ErrConflict
		}
	}
	now := time.Now().UTC()
	if acct.IsDefault {
		for id, existing := range m.state.emailAccounts {
			if id != acct.ID && existing.UserID == acct.UserID && existing.IsDefault {
				existing.IsDefault = false
				existing.UpdatedAt = now
				m.state.emailAccounts[id] = existing
			}
		}
	}
	acct.CreatedAt = cur.CreatedAt
	acct.UpdatedAt = now
	m.state.emailAccounts[acct.ID] = cloneEmailAccount(acct)
	out := cloneEmailAccount(acct)
	out.AutomationCount = m.countAutomationsForAccountLocked(out.ID)
	return out, nil
}

func (m *MemoryStore) UpdateEmailAccountStatus(_ context.Context, userID, accountID string, status protocol.EmailAccountStatus, lastError string, consecutiveFailures int, testedAt *time.Time) error {
	unlock := m.lock()
	defer unlock()

	cur, ok := m.state.emailAccounts[accountID]
	if !ok || cur.UserID != userID {
		return ErrNotFound
	}
	cur.Status = status
	cur.LastError = lastError
	cur.ConsecutiveFailures = consecutiveFailures
	if testedAt != nil {
		t := testedAt.UTC()
		cur.LastTestedAt = &t
	}
	cur.UpdatedAt = time.Now().UTC()
	m.state.emailAccounts[accountID] = cur
	return nil
}

func (m *MemoryStore) DeleteEmailAccount(_ context.Context, userID, accountID string) error {
	unlock := m.lock()
	defer unlock()

	cur, ok := m.state.emailAccounts[accountID]
	if !ok || cur.UserID != userID {
		return ErrNotFound
	}
	delete(m.state.emailAccounts, accountID)
	for cid, curCursor := range m.state.emailFolderCursors {
		if curCursor.AccountID == accountID {
			delete(m.state.emailFolderCursors, cid)
		}
	}
	for aid, ea := range m.state.emailAutomations {
		if ea.AccountID == accountID {
			delete(m.state.emailAutomations, aid)
		}
	}
	for rid, run := range m.state.emailAutomationRuns {
		if run.AccountID == accountID {
			delete(m.state.emailAutomationRuns, rid)
			dedupeKey := fmt.Sprintf("%s|%d|%d", run.AutomationID, run.UIDValidity, run.EmailUID)
			delete(m.state.emailRunDedupe, dedupeKey)
		}
	}
	for opID, rec := range m.state.emailSendReceipts {
		if rec.AccountID != nil && *rec.AccountID == accountID {
			rec.AccountID = nil
			m.state.emailSendReceipts[opID] = rec
		}
	}
	return nil
}

func (m *MemoryStore) EnsureDefaultEmailAccount(_ context.Context, userID, preferredAccountID string) error {
	unlock := m.lock()
	defer unlock()

	now := time.Now().UTC()
	if strings.TrimSpace(preferredAccountID) != "" {
		for id, a := range m.state.emailAccounts {
			if a.UserID != userID {
				continue
			}
			a.IsDefault = (id == preferredAccountID)
			a.UpdatedAt = now
			m.state.emailAccounts[id] = a
		}
		return nil
	}
	var candidates []UserEmailAccount
	for _, a := range m.state.emailAccounts {
		if a.UserID != userID {
			continue
		}
		if a.IsDefault {
			return nil
		}
		candidates = append(candidates, a)
	}
	if len(candidates) == 0 {
		return nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].CreatedAt.Equal(candidates[j].CreatedAt) {
			return candidates[i].CreatedAt.Before(candidates[j].CreatedAt)
		}
		return candidates[i].ID < candidates[j].ID
	})
	first := candidates[0]
	first.IsDefault = true
	first.UpdatedAt = now
	m.state.emailAccounts[first.ID] = first
	return nil
}

func (m *MemoryStore) TryBeginEmailSendReceipt(_ context.Context, receipt EmailSendReceipt) (EmailSendReceipt, bool, error) {
	unlock := m.lock()
	defer unlock()

	if strings.TrimSpace(receipt.OperationID) == "" {
		return EmailSendReceipt{}, false, errors.New("operation_id is required")
	}
	if existing, ok := m.state.emailSendReceipts[receipt.OperationID]; ok {
		return cloneEmailSendReceipt(existing), false, nil
	}
	now := time.Now().UTC()
	if receipt.Status == "" {
		receipt.Status = EmailSendReceiptSending
	}
	receipt.CreatedAt = now
	receipt.UpdatedAt = now
	m.state.emailSendReceipts[receipt.OperationID] = cloneEmailSendReceipt(receipt)
	return cloneEmailSendReceipt(receipt), true, nil
}

func (m *MemoryStore) FinishEmailSendReceipt(_ context.Context, operationID string, status EmailSendReceiptStatus, errorMsg string) error {
	unlock := m.lock()
	defer unlock()

	cur, ok := m.state.emailSendReceipts[operationID]
	if !ok {
		return ErrNotFound
	}
	cur.Status = status
	cur.ErrorMessage = errorMsg
	cur.UpdatedAt = time.Now().UTC()
	m.state.emailSendReceipts[operationID] = cur
	return nil
}

// --- V4.3 Phase 2: Folder Cursors, Email Automations & Run Deduplication ---

func (m *MemoryStore) EnsureEmailFolderCursor(_ context.Context, accountID, folder string, nextPollAt time.Time, pollIntervalSec int) (EmailFolderCursor, error) {
	unlock := m.lock()
	defer unlock()

	if _, ok := m.state.emailAccounts[accountID]; !ok {
		return EmailFolderCursor{}, ErrNotFound
	}
	cleanFolder := strings.TrimSpace(folder)
	if cleanFolder == "" {
		cleanFolder = "INBOX"
	}
	for _, existing := range m.state.emailFolderCursors {
		if existing.AccountID == accountID && existing.Folder == cleanFolder {
			return cloneEmailFolderCursor(existing), nil
		}
	}
	now := time.Now().UTC()
	if nextPollAt.IsZero() {
		nextPollAt = now
	}
	c := EmailFolderCursor{
		ID:                  uuid.NewString(),
		AccountID:           accountID,
		Folder:              cleanFolder,
		PollIntervalSeconds: clampPollIntervalSec(pollIntervalSec),
		NextPollAt:          nextPollAt.UTC(),
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	m.state.emailFolderCursors[c.ID] = cloneEmailFolderCursor(c)
	return cloneEmailFolderCursor(c), nil
}

func (m *MemoryStore) ResetEmailFolderCursor(_ context.Context, accountID, folder string, nextPollAt time.Time, pollIntervalSec int) (EmailFolderCursor, error) {
	unlock := m.lock()
	defer unlock()

	if _, ok := m.state.emailAccounts[accountID]; !ok {
		return EmailFolderCursor{}, ErrNotFound
	}
	cleanFolder := strings.TrimSpace(folder)
	if cleanFolder == "" {
		cleanFolder = "INBOX"
	}
	now := time.Now().UTC()
	if nextPollAt.IsZero() {
		nextPollAt = now
	}
	interval := clampPollIntervalSec(pollIntervalSec)
	for id, existing := range m.state.emailFolderCursors {
		if existing.AccountID == accountID && existing.Folder == cleanFolder {
			existing.Initialized = false
			existing.PollIntervalSeconds = interval
			existing.NextPollAt = nextPollAt.UTC()
			existing.LockedUntil = nil
			existing.LockedBy = ""
			existing.ConsecutiveErrors = 0
			existing.LastError = ""
			existing.UpdatedAt = now
			m.state.emailFolderCursors[id] = cloneEmailFolderCursor(existing)
			return cloneEmailFolderCursor(existing), nil
		}
	}
	c := EmailFolderCursor{
		ID:                  uuid.NewString(),
		AccountID:           accountID,
		Folder:              cleanFolder,
		PollIntervalSeconds: interval,
		NextPollAt:          nextPollAt.UTC(),
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	m.state.emailFolderCursors[c.ID] = cloneEmailFolderCursor(c)
	return cloneEmailFolderCursor(c), nil
}

func (m *MemoryStore) ClaimDueEmailFolderCursors(_ context.Context, workerID string, now time.Time, lockDuration time.Duration, limit int) ([]EmailFolderCursor, error) {
	unlock := m.lock()
	defer unlock()

	if limit <= 0 {
		limit = 10
	}
	if lockDuration <= 0 {
		lockDuration = 2 * time.Minute
	}
	nowUTC := now.UTC()
	var due []EmailFolderCursor
	for _, c := range m.state.emailFolderCursors {
		if c.NextPollAt.After(nowUTC) {
			continue
		}
		if c.LockedUntil != nil && c.LockedUntil.After(nowUTC) {
			continue
		}
		acc, ok := m.state.emailAccounts[c.AccountID]
		if !ok || (acc.Status != protocol.EmailAccountStatusConnected && acc.Status != protocol.EmailAccountStatusError) {
			continue
		}
		hasActiveRule := false
		for _, ea := range m.state.emailAutomations {
			if ea.AccountID == c.AccountID && ea.Folder == c.Folder && ea.Status == protocol.EmailAutomationStatusActive {
				hasActiveRule = true
				break
			}
		}
		if !hasActiveRule {
			continue
		}
		due = append(due, c)
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].NextPollAt.Equal(due[j].NextPollAt) {
			return due[i].NextPollAt.Before(due[j].NextPollAt)
		}
		return due[i].ID < due[j].ID
	})
	if len(due) > limit {
		due = due[:limit]
	}
	lockedUntil := nowUTC.Add(lockDuration)
	out := make([]EmailFolderCursor, 0, len(due))
	for _, c := range due {
		lu := lockedUntil
		c.LockedUntil = &lu
		c.LockedBy = strings.TrimSpace(workerID)
		c.UpdatedAt = nowUTC
		m.state.emailFolderCursors[c.ID] = cloneEmailFolderCursor(c)
		out = append(out, cloneEmailFolderCursor(c))
	}
	return out, nil
}

func (m *MemoryStore) RenewEmailFolderCursorLease(_ context.Context, cursorID, workerID string, lockedUntil time.Time) (bool, error) {
	unlock := m.lock()
	defer unlock()

	owner := strings.TrimSpace(workerID)
	if owner == "" {
		return false, nil
	}
	cur, ok := m.state.emailFolderCursors[cursorID]
	if !ok || cur.LockedBy != owner {
		return false, nil
	}
	lu := lockedUntil.UTC()
	cur.LockedUntil = &lu
	cur.UpdatedAt = time.Now().UTC()
	m.state.emailFolderCursors[cur.ID] = cloneEmailFolderCursor(cur)
	return true, nil
}

func (m *MemoryStore) UpdateEmailFolderCursor(_ context.Context, cursor EmailFolderCursor) error {
	unlock := m.lock()
	defer unlock()

	cur, ok := m.state.emailFolderCursors[cursor.ID]
	if !ok {
		return ErrNotFound
	}
	owner := strings.TrimSpace(cursor.LockedBy)
	if owner != "" && cur.LockedBy != owner {
		return ErrConflict
	}
	if cur.UIDValidity == cursor.UIDValidity {
		if cursor.LastSeenUID > cur.LastSeenUID {
			cur.LastSeenUID = cursor.LastSeenUID
		}
	} else {
		cur.LastSeenUID = cursor.LastSeenUID
	}
	cur.UIDValidity = cursor.UIDValidity
	cur.Initialized = cursor.Initialized
	cur.PollIntervalSeconds = clampPollIntervalSec(cursor.PollIntervalSeconds)
	cur.NextPollAt = cursor.NextPollAt.UTC()
	cur.LockedUntil = nil
	cur.LockedBy = ""
	cur.ConsecutiveErrors = cursor.ConsecutiveErrors
	cur.LastError = cursor.LastError
	cur.LastPolledAt = cursor.LastPolledAt
	cur.LastNewMailAt = cursor.LastNewMailAt
	cur.UpdatedAt = time.Now().UTC()
	m.state.emailFolderCursors[cur.ID] = cloneEmailFolderCursor(cur)
	return nil
}

func (m *MemoryStore) CreateEmailAutomation(_ context.Context, rule EmailAutomation) (EmailAutomation, error) {
	unlock := m.lock()
	defer unlock()

	if _, ok := m.state.bots[rule.BotID]; !ok {
		return EmailAutomation{}, ErrNotFound
	}
	acc, ok := m.state.emailAccounts[rule.AccountID]
	if !ok || acc.UserID != rule.UserID {
		return EmailAutomation{}, ErrNotFound
	}
	now := time.Now().UTC()
	if strings.TrimSpace(rule.ID) == "" {
		rule.ID = uuid.NewString()
	}
	if strings.TrimSpace(rule.Folder) == "" {
		rule.Folder = "INBOX"
	}
	if rule.Status == "" {
		rule.Status = protocol.EmailAutomationStatusActive
	}
	if rule.CreatedBy != "ui" {
		rule.CreatedBy = "chat"
	}
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = now
	}
	if rule.UpdatedAt.IsZero() {
		rule.UpdatedAt = now
	}
	m.state.emailAutomations[rule.ID] = cloneEmailAutomation(rule)
	return m.enrichEmailAutomationLocked(rule), nil
}

func (m *MemoryStore) GetEmailAutomation(_ context.Context, userID, automationID string) (EmailAutomation, error) {
	unlock := m.lock()
	defer unlock()

	ea, ok := m.state.emailAutomations[automationID]
	if !ok || ea.UserID != userID {
		return EmailAutomation{}, ErrNotFound
	}
	return m.enrichEmailAutomationLocked(ea), nil
}

func (m *MemoryStore) ListEmailAutomations(_ context.Context, filter EmailAutomationFilter) ([]EmailAutomation, error) {
	unlock := m.lock()
	defer unlock()

	out := make([]EmailAutomation, 0)
	for _, ea := range m.state.emailAutomations {
		if ea.UserID != filter.UserID {
			continue
		}
		if filter.BotID != nil && strings.TrimSpace(*filter.BotID) != "" && ea.BotID != strings.TrimSpace(*filter.BotID) {
			continue
		}
		if filter.AccountID != nil && strings.TrimSpace(*filter.AccountID) != "" && ea.AccountID != strings.TrimSpace(*filter.AccountID) {
			continue
		}
		if !filter.IncludePaused && ea.Status != protocol.EmailAutomationStatusActive {
			continue
		}
		out = append(out, m.enrichEmailAutomationLocked(ea))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) ListActiveEmailAutomationsByAccountFolder(_ context.Context, accountID, folder string) ([]EmailAutomation, error) {
	unlock := m.lock()
	defer unlock()

	cleanFolder := strings.TrimSpace(folder)
	if cleanFolder == "" {
		cleanFolder = "INBOX"
	}
	out := make([]EmailAutomation, 0)
	for _, ea := range m.state.emailAutomations {
		if ea.AccountID == accountID && ea.Folder == cleanFolder && ea.Status == protocol.EmailAutomationStatusActive {
			out = append(out, m.enrichEmailAutomationLocked(ea))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) UpdateEmailAutomation(_ context.Context, rule EmailAutomation) (EmailAutomation, error) {
	unlock := m.lock()
	defer unlock()

	cur, ok := m.state.emailAutomations[rule.ID]
	if !ok || cur.UserID != rule.UserID {
		return EmailAutomation{}, ErrNotFound
	}
	if strings.TrimSpace(rule.Folder) == "" {
		rule.Folder = "INBOX"
	}
	rule.CreatedAt = cur.CreatedAt
	rule.CreatedBy = cur.CreatedBy
	rule.BotID = cur.BotID
	rule.AccountID = cur.AccountID
	rule.UpdatedAt = time.Now().UTC()
	m.state.emailAutomations[rule.ID] = cloneEmailAutomation(rule)
	return m.enrichEmailAutomationLocked(rule), nil
}

func (m *MemoryStore) DeleteEmailAutomation(_ context.Context, userID, automationID string) (EmailAutomation, error) {
	unlock := m.lock()
	defer unlock()

	cur, ok := m.state.emailAutomations[automationID]
	if !ok || cur.UserID != userID {
		return EmailAutomation{}, ErrNotFound
	}
	enriched := m.enrichEmailAutomationLocked(cur)
	delete(m.state.emailAutomations, automationID)
	for rid, run := range m.state.emailAutomationRuns {
		if run.AutomationID == automationID {
			delete(m.state.emailAutomationRuns, rid)
			dedupeKey := fmt.Sprintf("%s|%d|%d", run.AutomationID, run.UIDValidity, run.EmailUID)
			delete(m.state.emailRunDedupe, dedupeKey)
		}
	}
	return enriched, nil
}

func (m *MemoryStore) CountActiveEmailAutomationsByUser(_ context.Context, userID string) (int, error) {
	unlock := m.lock()
	defer unlock()

	n := 0
	for _, ea := range m.state.emailAutomations {
		if ea.UserID == userID && ea.Status == protocol.EmailAutomationStatusActive {
			n++
		}
	}
	return n, nil
}

func (m *MemoryStore) TryCreateEmailAutomationRun(_ context.Context, run EmailAutomationRun) (EmailAutomationRun, bool, error) {
	unlock := m.lock()
	defer unlock()

	dedupeKey := fmt.Sprintf("%s|%d|%d", run.AutomationID, run.UIDValidity, run.EmailUID)
	if existingID, ok := m.state.emailRunDedupe[dedupeKey]; ok {
		if existing, exists := m.state.emailAutomationRuns[existingID]; exists {
			return cloneEmailAutomationRun(existing), false, nil
		}
	}
	now := time.Now().UTC()
	if strings.TrimSpace(run.ID) == "" {
		run.ID = uuid.NewString()
	}
	if run.StageReached == "" {
		run.StageReached = EmailRunStageClaimed
	}
	if run.CreatedAt.IsZero() {
		run.CreatedAt = now
	}
	m.state.emailAutomationRuns[run.ID] = cloneEmailAutomationRun(run)
	m.state.emailRunDedupe[dedupeKey] = run.ID
	return cloneEmailAutomationRun(run), true, nil
}

func (m *MemoryStore) FinishEmailAutomationRun(_ context.Context, run EmailAutomationRun) error {
	unlock := m.lock()
	defer unlock()

	cur, ok := m.state.emailAutomationRuns[run.ID]
	if !ok {
		return ErrNotFound
	}
	cur.StageReached = run.StageReached
	cur.DecisionConfidence = run.DecisionConfidence
	cur.AssistantMessageID = run.AssistantMessageID
	cur.ErrorMessage = run.ErrorMessage
	if run.FinishedAt != nil {
		t := run.FinishedAt.UTC()
		cur.FinishedAt = &t
	} else {
		now := time.Now().UTC()
		cur.FinishedAt = &now
	}
	m.state.emailAutomationRuns[cur.ID] = cloneEmailAutomationRun(cur)
	return nil
}

func (m *MemoryStore) ResetEmailAutomationUnreadStreakByBot(_ context.Context, userID, botID string) (int64, error) {
	unlock := m.lock()
	defer unlock()

	var n int64
	now := time.Now().UTC()
	for id, ea := range m.state.emailAutomations {
		if ea.UserID == userID && ea.BotID == botID && ea.UnreadStreak > 0 {
			ea.UnreadStreak = 0
			ea.UpdatedAt = now
			m.state.emailAutomations[id] = ea
			n++
		}
	}
	return n, nil
}

func (m *MemoryStore) PauseActiveEmailAutomationsByAccount(_ context.Context, userID, accountID string, reason protocol.EmailAutomationPauseReason) ([]EmailAutomation, error) {
	unlock := m.lock()
	defer unlock()

	now := time.Now().UTC()
	out := make([]EmailAutomation, 0)
	for id, ea := range m.state.emailAutomations {
		if ea.UserID == userID && ea.AccountID == accountID && ea.Status == protocol.EmailAutomationStatusActive {
			ea.Status = protocol.EmailAutomationStatusPaused
			ea.PauseReason = reason
			ea.UpdatedAt = now
			m.state.emailAutomations[id] = ea
			out = append(out, m.enrichEmailAutomationLocked(ea))
		}
	}
	return out, nil
}

func (m *MemoryStore) PruneOldEmailAutomationRuns(_ context.Context, cutoff time.Time) (int64, error) {
	unlock := m.lock()
	defer unlock()

	var n int64
	for id, run := range m.state.emailAutomationRuns {
		if run.CreatedAt.Before(cutoff.UTC()) {
			delete(m.state.emailAutomationRuns, id)
			dedupeKey := fmt.Sprintf("%s|%d|%d", run.AutomationID, run.UIDValidity, run.EmailUID)
			delete(m.state.emailRunDedupe, dedupeKey)
			n++
		}
	}
	return n, nil
}
