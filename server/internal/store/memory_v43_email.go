package store

import (
	"context"
	"errors"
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
	return cloneEmailAccount(a), nil
}

func (m *MemoryStore) ListEmailAccounts(_ context.Context, userID string) ([]UserEmailAccount, error) {
	unlock := m.lock()
	defer unlock()

	out := make([]UserEmailAccount, 0)
	for _, a := range m.state.emailAccounts {
		if a.UserID == userID {
			out = append(out, cloneEmailAccount(a))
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
	return cloneEmailAccount(acct), nil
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
