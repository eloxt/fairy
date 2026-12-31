package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/eloxt/fairy/shared/protocol"
)

const userEmailAccountCols = `id::text, user_id::text, provider_preset, display_name, email_address::text, username, password_enc,
	imap_host, imap_port, imap_tls_mode, send_enabled, smtp_host, smtp_port, smtp_tls_mode, smtp_username, smtp_password_enc,
	allow_private_ip, is_default, status, last_error, consecutive_failures,
	COALESCE((SELECT COUNT(*)::int FROM email_automations ea WHERE ea.account_id = user_email_accounts.id), 0) AS automation_count,
	last_tested_at, created_at, updated_at`

func isValidUUIDString(raw string) bool {
	_, err := uuid.Parse(strings.TrimSpace(raw))
	return err == nil
}

func scanUserEmailAccount(row pgx.Row) (UserEmailAccount, error) {
	var a UserEmailAccount
	var imapTLS, smtpTLS, status string
	err := row.Scan(
		&a.ID, &a.UserID, &a.ProviderPreset, &a.DisplayName, &a.EmailAddress, &a.Username, &a.PasswordEnc,
		&a.IMAPHost, &a.IMAPPort, &imapTLS, &a.SendEnabled, &a.SMTPHost, &a.SMTPPort, &smtpTLS, &a.SMTPUsername, &a.SMTPPasswordEnc,
		&a.AllowPrivateIP, &a.IsDefault, &status, &a.LastError, &a.ConsecutiveFailures, &a.AutomationCount, &a.LastTestedAt, &a.CreatedAt, &a.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserEmailAccount{}, ErrNotFound
	}
	if err != nil {
		return UserEmailAccount{}, err
	}
	a.IMAPTLSMode = protocol.EmailTLSMode(imapTLS)
	a.SMTPTLSMode = protocol.EmailTLSMode(smtpTLS)
	a.Status = protocol.EmailAccountStatus(status)
	return a, nil
}

func (s *PostgresStore) CreateEmailAccount(ctx context.Context, acct UserEmailAccount) (UserEmailAccount, error) {
	if !isValidUUIDString(acct.UserID) {
		return UserEmailAccount{}, ErrNotFound
	}
	if strings.TrimSpace(acct.ID) == "" {
		acct.ID = uuid.NewString()
	} else if !isValidUUIDString(acct.ID) {
		return UserEmailAccount{}, ErrNotFound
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
	if acct.IsDefault {
		if _, err := s.db.Exec(ctx, `UPDATE user_email_accounts SET is_default = FALSE, updated_at = now() WHERE user_id = $1::uuid AND is_default = TRUE`, acct.UserID); err != nil {
			return UserEmailAccount{}, err
		}
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO user_email_accounts (
			id, user_id, provider_preset, display_name, email_address, username, password_enc,
			imap_host, imap_port, imap_tls_mode, send_enabled, smtp_host, smtp_port, smtp_tls_mode, smtp_username, smtp_password_enc,
			allow_private_ip, is_default, status, last_error, consecutive_failures, last_tested_at
		)
		VALUES (
			$1::uuid, $2::uuid, $3, $4, $5, $6, $7,
			$8, $9, $10, $11, $12, $13, $14, $15, $16,
			$17, $18, $19, $20, $21, $22
		)
		RETURNING `+userEmailAccountCols,
		acct.ID, acct.UserID, acct.ProviderPreset, acct.DisplayName, acct.EmailAddress, acct.Username, acct.PasswordEnc,
		acct.IMAPHost, acct.IMAPPort, string(acct.IMAPTLSMode), acct.SendEnabled, acct.SMTPHost, acct.SMTPPort, string(acct.SMTPTLSMode), acct.SMTPUsername, acct.SMTPPasswordEnc,
		acct.AllowPrivateIP, acct.IsDefault, string(acct.Status), acct.LastError, acct.ConsecutiveFailures, acct.LastTestedAt,
	)
	out, err := scanUserEmailAccount(row)
	if err != nil {
		if isUniqueViolation(err) {
			return UserEmailAccount{}, ErrConflict
		}
		return UserEmailAccount{}, err
	}
	return out, nil
}

func (s *PostgresStore) GetEmailAccountByID(ctx context.Context, userID, accountID string) (UserEmailAccount, error) {
	if !isValidUUIDString(userID) || !isValidUUIDString(accountID) {
		return UserEmailAccount{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		SELECT `+userEmailAccountCols+`
		FROM user_email_accounts
		WHERE user_id = $1::uuid AND id = $2::uuid`,
		userID, accountID,
	)
	return scanUserEmailAccount(row)
}

func (s *PostgresStore) GetEmailAccountByIDInternal(ctx context.Context, accountID string) (UserEmailAccount, error) {
	if !isValidUUIDString(accountID) {
		return UserEmailAccount{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		SELECT `+userEmailAccountCols+`
		FROM user_email_accounts
		WHERE id = $1::uuid`,
		accountID,
	)
	return scanUserEmailAccount(row)
}

func (s *PostgresStore) ListEmailAccounts(ctx context.Context, userID string) ([]UserEmailAccount, error) {
	if !isValidUUIDString(userID) {
		return make([]UserEmailAccount, 0), nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+userEmailAccountCols+`
		FROM user_email_accounts
		WHERE user_id = $1::uuid
		ORDER BY is_default DESC, created_at ASC, id ASC`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]UserEmailAccount, 0)
	for rows.Next() {
		item, err := scanUserEmailAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateEmailAccount(ctx context.Context, acct UserEmailAccount) (UserEmailAccount, error) {
	if !isValidUUIDString(acct.UserID) || !isValidUUIDString(acct.ID) {
		return UserEmailAccount{}, ErrNotFound
	}
	if acct.IsDefault {
		if _, err := s.db.Exec(ctx, `UPDATE user_email_accounts SET is_default = FALSE, updated_at = now() WHERE user_id = $1::uuid AND id <> $2::uuid AND is_default = TRUE`, acct.UserID, acct.ID); err != nil {
			return UserEmailAccount{}, err
		}
	}
	row := s.db.QueryRow(ctx, `
		UPDATE user_email_accounts
		SET provider_preset = $3,
		    display_name = $4,
		    email_address = $5,
		    username = $6,
		    password_enc = $7,
		    imap_host = $8,
		    imap_port = $9,
		    imap_tls_mode = $10,
		    send_enabled = $11,
		    smtp_host = $12,
		    smtp_port = $13,
		    smtp_tls_mode = $14,
		    smtp_username = $15,
		    smtp_password_enc = $16,
		    allow_private_ip = $17,
		    is_default = $18,
		    status = $19,
		    last_error = $20,
		    consecutive_failures = $21,
		    last_tested_at = $22,
		    updated_at = now()
		WHERE user_id = $1::uuid AND id = $2::uuid
		RETURNING `+userEmailAccountCols,
		acct.UserID, acct.ID, acct.ProviderPreset, acct.DisplayName, acct.EmailAddress, acct.Username, acct.PasswordEnc,
		acct.IMAPHost, acct.IMAPPort, string(acct.IMAPTLSMode), acct.SendEnabled, acct.SMTPHost, acct.SMTPPort, string(acct.SMTPTLSMode), acct.SMTPUsername, acct.SMTPPasswordEnc,
		acct.AllowPrivateIP, acct.IsDefault, string(acct.Status), acct.LastError, acct.ConsecutiveFailures, acct.LastTestedAt,
	)
	out, err := scanUserEmailAccount(row)
	if err != nil {
		if isUniqueViolation(err) {
			return UserEmailAccount{}, ErrConflict
		}
		return UserEmailAccount{}, err
	}
	return out, nil
}

func (s *PostgresStore) UpdateEmailAccountStatus(ctx context.Context, userID, accountID string, status protocol.EmailAccountStatus, lastError string, consecutiveFailures int, testedAt *time.Time) error {
	if !isValidUUIDString(userID) || !isValidUUIDString(accountID) {
		return ErrNotFound
	}
	ct, err := s.db.Exec(ctx, `
		UPDATE user_email_accounts
		SET status = $3,
		    last_error = $4,
		    consecutive_failures = $5,
		    last_tested_at = COALESCE($6, last_tested_at),
		    updated_at = now()
		WHERE user_id = $1::uuid AND id = $2::uuid`,
		userID, accountID, string(status), lastError, consecutiveFailures, testedAt,
	)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) DeleteEmailAccount(ctx context.Context, userID, accountID string) error {
	if !isValidUUIDString(userID) || !isValidUUIDString(accountID) {
		return ErrNotFound
	}
	ct, err := s.db.Exec(ctx, `
		DELETE FROM user_email_accounts
		WHERE user_id = $1::uuid AND id = $2::uuid`,
		userID, accountID,
	)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) EnsureDefaultEmailAccount(ctx context.Context, userID, preferredAccountID string) error {
	if !isValidUUIDString(userID) {
		return ErrNotFound
	}
	if strings.TrimSpace(preferredAccountID) != "" {
		if !isValidUUIDString(preferredAccountID) {
			return ErrNotFound
		}
		if _, err := s.db.Exec(ctx, `UPDATE user_email_accounts SET is_default = FALSE, updated_at = now() WHERE user_id = $1::uuid AND id <> $2::uuid AND is_default = TRUE`, userID, preferredAccountID); err != nil {
			return err
		}
		_, err := s.db.Exec(ctx, `UPDATE user_email_accounts SET is_default = TRUE, updated_at = now() WHERE user_id = $1::uuid AND id = $2::uuid`, userID, preferredAccountID)
		return err
	}
	var hasDefault bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_email_accounts WHERE user_id = $1::uuid AND is_default = TRUE)`, userID).Scan(&hasDefault); err != nil {
		return err
	}
	if hasDefault {
		return nil
	}
	_, err := s.db.Exec(ctx, `
		UPDATE user_email_accounts
		SET is_default = TRUE, updated_at = now()
		WHERE id = (
			SELECT id FROM user_email_accounts
			WHERE user_id = $1::uuid
			ORDER BY created_at ASC, id ASC
			LIMIT 1
		)`, userID)
	return err
}

const emailSendReceiptCols = `operation_id::text, user_id::text, account_id::text, smtp_message_id, recipient_summary, subject_preview, status, error_message, created_at, updated_at`

func scanEmailSendReceipt(row pgx.Row) (EmailSendReceipt, error) {
	var r EmailSendReceipt
	var status string
	err := row.Scan(
		&r.OperationID, &r.UserID, &r.AccountID, &r.SMTPMessageID, &r.RecipientSummary, &r.SubjectPreview, &status, &r.ErrorMessage, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return EmailSendReceipt{}, ErrNotFound
	}
	if err != nil {
		return EmailSendReceipt{}, err
	}
	r.Status = EmailSendReceiptStatus(status)
	return r, nil
}

func (s *PostgresStore) TryBeginEmailSendReceipt(ctx context.Context, receipt EmailSendReceipt) (EmailSendReceipt, bool, error) {
	if !isValidUUIDString(receipt.OperationID) || !isValidUUIDString(receipt.UserID) {
		return EmailSendReceipt{}, false, ErrNotFound
	}
	if receipt.AccountID != nil {
		trimmed := strings.TrimSpace(*receipt.AccountID)
		if trimmed == "" {
			receipt.AccountID = nil
		} else if !isValidUUIDString(trimmed) {
			return EmailSendReceipt{}, false, ErrNotFound
		} else {
			receipt.AccountID = &trimmed
		}
	}
	if receipt.Status == "" {
		receipt.Status = EmailSendReceiptSending
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO email_send_receipts (
			operation_id, user_id, account_id, smtp_message_id, recipient_summary, subject_preview, status, error_message
		)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8)
		ON CONFLICT (operation_id) DO NOTHING
		RETURNING `+emailSendReceiptCols,
		receipt.OperationID, receipt.UserID, receipt.AccountID, receipt.SMTPMessageID, receipt.RecipientSummary, receipt.SubjectPreview, string(receipt.Status), receipt.ErrorMessage,
	)
	inserted, err := scanEmailSendReceipt(row)
	if err == nil {
		return inserted, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return EmailSendReceipt{}, false, err
	}
	// Already exists -> fetch authoritative record for idempotency check.
	existingRow := s.db.QueryRow(ctx, `
		SELECT `+emailSendReceiptCols+`
		FROM email_send_receipts
		WHERE operation_id = $1::uuid`,
		receipt.OperationID,
	)
	existing, err := scanEmailSendReceipt(existingRow)
	if err != nil {
		return EmailSendReceipt{}, false, err
	}
	return existing, false, nil
}

func (s *PostgresStore) FinishEmailSendReceipt(ctx context.Context, operationID string, status EmailSendReceiptStatus, errorMsg string) error {
	if !isValidUUIDString(operationID) {
		return ErrNotFound
	}
	ct, err := s.db.Exec(ctx, `
		UPDATE email_send_receipts
		SET status = $2,
		    error_message = $3,
		    updated_at = now()
		WHERE operation_id = $1::uuid`,
		operationID, string(status), errorMsg,
	)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// --- V4.3 Phase 2: Folder Cursors, Email Automations & Run Deduplication ---

const emailFolderCursorCols = `id::text, account_id::text, folder, uid_validity, last_seen_uid, initialized,
	poll_interval_seconds, next_poll_at, locked_until, locked_by, consecutive_errors, last_error,
	last_polled_at, last_new_mail_at, created_at, updated_at`

func scanEmailFolderCursor(row pgx.Row) (EmailFolderCursor, error) {
	var c EmailFolderCursor
	err := row.Scan(
		&c.ID, &c.AccountID, &c.Folder, &c.UIDValidity, &c.LastSeenUID, &c.Initialized,
		&c.PollIntervalSeconds, &c.NextPollAt, &c.LockedUntil, &c.LockedBy, &c.ConsecutiveErrors, &c.LastError,
		&c.LastPolledAt, &c.LastNewMailAt, &c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return EmailFolderCursor{}, ErrNotFound
	}
	if err != nil {
		return EmailFolderCursor{}, err
	}
	return c, nil
}

func clampPollIntervalSec(sec int) int {
	if sec < 15 {
		return 15
	}
	if sec > 900 {
		return 900
	}
	return sec
}

func (s *PostgresStore) EnsureEmailFolderCursor(ctx context.Context, accountID, folder string, nextPollAt time.Time, pollIntervalSec int) (EmailFolderCursor, error) {
	if !isValidUUIDString(accountID) {
		return EmailFolderCursor{}, ErrNotFound
	}
	cleanFolder := strings.TrimSpace(folder)
	if cleanFolder == "" {
		cleanFolder = "INBOX"
	}
	interval := clampPollIntervalSec(pollIntervalSec)
	if nextPollAt.IsZero() {
		nextPollAt = time.Now().UTC()
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO email_folder_cursors (
			id, account_id, folder, poll_interval_seconds, next_poll_at
		)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5)
		ON CONFLICT (account_id, folder) DO UPDATE
		SET updated_at = email_folder_cursors.updated_at
		RETURNING `+emailFolderCursorCols,
		uuid.NewString(), accountID, cleanFolder, interval, nextPollAt.UTC(),
	)
	return scanEmailFolderCursor(row)
}

func (s *PostgresStore) ResetEmailFolderCursor(ctx context.Context, accountID, folder string, nextPollAt time.Time, pollIntervalSec int) (EmailFolderCursor, error) {
	if !isValidUUIDString(accountID) {
		return EmailFolderCursor{}, ErrNotFound
	}
	cleanFolder := strings.TrimSpace(folder)
	if cleanFolder == "" {
		cleanFolder = "INBOX"
	}
	interval := clampPollIntervalSec(pollIntervalSec)
	if nextPollAt.IsZero() {
		nextPollAt = time.Now().UTC()
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO email_folder_cursors (
			id, account_id, folder, poll_interval_seconds, next_poll_at
		)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5)
		ON CONFLICT (account_id, folder) DO UPDATE
		SET initialized = FALSE,
		    poll_interval_seconds = EXCLUDED.poll_interval_seconds,
		    next_poll_at = EXCLUDED.next_poll_at,
		    locked_until = NULL,
		    locked_by = '',
		    consecutive_errors = 0,
		    last_error = '',
		    updated_at = now()
		RETURNING `+emailFolderCursorCols,
		uuid.NewString(), accountID, cleanFolder, interval, nextPollAt.UTC(),
	)
	return scanEmailFolderCursor(row)
}

func (s *PostgresStore) ClaimDueEmailFolderCursors(ctx context.Context, workerID string, now time.Time, lockDuration time.Duration, limit int) ([]EmailFolderCursor, error) {
	if limit <= 0 {
		limit = 10
	}
	if lockDuration <= 0 {
		lockDuration = 2 * time.Minute
	}
	nowUTC := now.UTC()
	lockedUntil := nowUTC.Add(lockDuration)
	rows, err := s.db.Query(ctx, `
		WITH due AS (
			SELECT c.id
			FROM email_folder_cursors c
			WHERE c.next_poll_at <= $1
			  AND (c.locked_until IS NULL OR c.locked_until <= $1)
			  AND EXISTS (
				SELECT 1 FROM user_email_accounts a
				WHERE a.id = c.account_id
				  AND a.status IN ('connected', 'error')
			  )
			  AND EXISTS (
				SELECT 1 FROM email_automations ea
				WHERE ea.account_id = c.account_id
				  AND ea.folder = c.folder
				  AND ea.status = 'active'
			  )
			ORDER BY c.next_poll_at ASC, c.id ASC
			LIMIT $4
			FOR UPDATE OF c SKIP LOCKED
		)
		UPDATE email_folder_cursors c
		SET locked_until = $2,
		    locked_by = $3,
		    updated_at = $1
		FROM due
		WHERE c.id = due.id
		RETURNING c.id::text, c.account_id::text, c.folder, c.uid_validity, c.last_seen_uid, c.initialized,
		          c.poll_interval_seconds, c.next_poll_at, c.locked_until, c.locked_by, c.consecutive_errors, c.last_error,
		          c.last_polled_at, c.last_new_mail_at, c.created_at, c.updated_at`,
		nowUTC, lockedUntil, strings.TrimSpace(workerID), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EmailFolderCursor, 0)
	for rows.Next() {
		item, err := scanEmailFolderCursor(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *PostgresStore) RenewEmailFolderCursorLease(ctx context.Context, cursorID, workerID string, lockedUntil time.Time) (bool, error) {
	if !isValidUUIDString(cursorID) || strings.TrimSpace(workerID) == "" {
		return false, nil
	}
	ct, err := s.db.Exec(ctx, `
		UPDATE email_folder_cursors
		SET locked_until = $3,
		    updated_at = now()
		WHERE id = $1::uuid AND locked_by = $2`,
		cursorID, strings.TrimSpace(workerID), lockedUntil.UTC(),
	)
	if err != nil {
		return false, err
	}
	return ct.RowsAffected() > 0, nil
}

func (s *PostgresStore) UpdateEmailFolderCursor(ctx context.Context, cursor EmailFolderCursor) error {
	if !isValidUUIDString(cursor.ID) {
		return ErrNotFound
	}
	interval := clampPollIntervalSec(cursor.PollIntervalSeconds)
	owner := strings.TrimSpace(cursor.LockedBy)
	var (
		ct  pgconn.CommandTag
		err error
	)
	if owner != "" {
		ct, err = s.db.Exec(ctx, `
			UPDATE email_folder_cursors
			SET uid_validity = $2,
			    last_seen_uid = CASE WHEN uid_validity = $2 THEN GREATEST(last_seen_uid, $3) ELSE $3 END,
			    initialized = $4,
			    poll_interval_seconds = $5,
			    next_poll_at = $6,
			    locked_until = NULL,
			    locked_by = '',
			    consecutive_errors = $7,
			    last_error = $8,
			    last_polled_at = $9,
			    last_new_mail_at = $10,
			    updated_at = now()
			WHERE id = $1::uuid AND locked_by = $11`,
			cursor.ID,
			cursor.UIDValidity,
			cursor.LastSeenUID,
			cursor.Initialized,
			interval,
			cursor.NextPollAt.UTC(),
			cursor.ConsecutiveErrors,
			cursor.LastError,
			cursor.LastPolledAt,
			cursor.LastNewMailAt,
			owner,
		)
	} else {
		ct, err = s.db.Exec(ctx, `
			UPDATE email_folder_cursors
			SET uid_validity = $2,
			    last_seen_uid = CASE WHEN uid_validity = $2 THEN GREATEST(last_seen_uid, $3) ELSE $3 END,
			    initialized = $4,
			    poll_interval_seconds = $5,
			    next_poll_at = $6,
			    locked_until = NULL,
			    locked_by = '',
			    consecutive_errors = $7,
			    last_error = $8,
			    last_polled_at = $9,
			    last_new_mail_at = $10,
			    updated_at = now()
			WHERE id = $1::uuid`,
			cursor.ID,
			cursor.UIDValidity,
			cursor.LastSeenUID,
			cursor.Initialized,
			interval,
			cursor.NextPollAt.UTC(),
			cursor.ConsecutiveErrors,
			cursor.LastError,
			cursor.LastPolledAt,
			cursor.LastNewMailAt,
		)
	}
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		if owner != "" {
			return ErrConflict
		}
		return ErrNotFound
	}
	return nil
}

const emailAutomationSelectCols = `
	ea.id::text, ea.user_id::text, ea.bot_id::text, COALESCE(b.name, ''),
	ea.account_id::text, COALESCE(a.email_address::text, ''),
	ea.title, ea.folder, ea.from_filters, ea.subject_contains,
	ea.condition_prompt, ea.instruction, ea.silent_if_no_change,
	ea.status, ea.pause_reason, ea.unread_streak, ea.consecutive_failures,
	ea.last_check_status, ea.last_triggered_at, ea.last_checked_at,
	ea.created_by, ea.created_at, ea.updated_at`

func scanEmailAutomation(row pgx.Row) (EmailAutomation, error) {
	var r EmailAutomation
	var fromRaw, subjRaw []byte
	var status, pauseReason string
	err := row.Scan(
		&r.ID, &r.UserID, &r.BotID, &r.BotName,
		&r.AccountID, &r.AccountEmail,
		&r.Title, &r.Folder, &fromRaw, &subjRaw,
		&r.ConditionPrompt, &r.Instruction, &r.SilentIfNoChange,
		&status, &pauseReason, &r.UnreadStreak, &r.ConsecutiveFailures,
		&r.LastCheckStatus, &r.LastTriggeredAt, &r.LastCheckedAt,
		&r.CreatedBy, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return EmailAutomation{}, ErrNotFound
	}
	if err != nil {
		return EmailAutomation{}, err
	}
	if len(fromRaw) > 0 {
		_ = json.Unmarshal(fromRaw, &r.FromFilters)
	}
	if r.FromFilters == nil {
		r.FromFilters = []string{}
	}
	if len(subjRaw) > 0 {
		_ = json.Unmarshal(subjRaw, &r.SubjectContains)
	}
	if r.SubjectContains == nil {
		r.SubjectContains = []string{}
	}
	r.Status = protocol.EmailAutomationStatus(status)
	r.PauseReason = protocol.EmailAutomationPauseReason(pauseReason)
	return r, nil
}

func marshalStringSliceJSON(items []string) []byte {
	if len(items) == 0 {
		return []byte("[]")
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return []byte("[]")
	}
	return raw
}

func (s *PostgresStore) CreateEmailAutomation(ctx context.Context, rule EmailAutomation) (EmailAutomation, error) {
	if !isValidUUIDString(rule.UserID) || !isValidUUIDString(rule.BotID) || !isValidUUIDString(rule.AccountID) {
		return EmailAutomation{}, ErrNotFound
	}
	if strings.TrimSpace(rule.ID) == "" {
		rule.ID = uuid.NewString()
	} else if !isValidUUIDString(rule.ID) {
		return EmailAutomation{}, ErrNotFound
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
	_, err := s.db.Exec(ctx, `
		INSERT INTO email_automations (
			id, user_id, bot_id, account_id, title, folder, from_filters, subject_contains,
			condition_prompt, instruction, silent_if_no_change, status, pause_reason,
			unread_streak, consecutive_failures, last_check_status, last_triggered_at, last_checked_at, created_by
		)
		VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4::uuid, $5, $6, $7::jsonb, $8::jsonb,
			$9, $10, $11, $12, $13,
			$14, $15, $16, $17, $18, $19
		)`,
		rule.ID, rule.UserID, rule.BotID, rule.AccountID, rule.Title, rule.Folder,
		marshalStringSliceJSON(rule.FromFilters), marshalStringSliceJSON(rule.SubjectContains),
		rule.ConditionPrompt, rule.Instruction, rule.SilentIfNoChange, string(rule.Status), string(rule.PauseReason),
		rule.UnreadStreak, rule.ConsecutiveFailures, rule.LastCheckStatus, rule.LastTriggeredAt, rule.LastCheckedAt, rule.CreatedBy,
	)
	if err != nil {
		return EmailAutomation{}, err
	}
	return s.GetEmailAutomation(ctx, rule.UserID, rule.ID)
}

func (s *PostgresStore) GetEmailAutomation(ctx context.Context, userID, automationID string) (EmailAutomation, error) {
	if !isValidUUIDString(userID) || !isValidUUIDString(automationID) {
		return EmailAutomation{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		SELECT `+emailAutomationSelectCols+`
		FROM email_automations ea
		LEFT JOIN bots b ON b.id = ea.bot_id
		LEFT JOIN user_email_accounts a ON a.id = ea.account_id
		WHERE ea.user_id = $1::uuid AND ea.id = $2::uuid`,
		userID, automationID,
	)
	return scanEmailAutomation(row)
}

func (s *PostgresStore) ListEmailAutomations(ctx context.Context, filter EmailAutomationFilter) ([]EmailAutomation, error) {
	if !isValidUUIDString(filter.UserID) {
		return make([]EmailAutomation, 0), nil
	}
	conds := []string{"ea.user_id = $1::uuid"}
	args := []any{filter.UserID}
	argIdx := 2

	if filter.BotID != nil && strings.TrimSpace(*filter.BotID) != "" {
		if !isValidUUIDString(*filter.BotID) {
			return make([]EmailAutomation, 0), nil
		}
		conds = append(conds, fmt.Sprintf("ea.bot_id = $%d::uuid", argIdx))
		args = append(args, strings.TrimSpace(*filter.BotID))
		argIdx++
	}
	if filter.AccountID != nil && strings.TrimSpace(*filter.AccountID) != "" {
		if !isValidUUIDString(*filter.AccountID) {
			return make([]EmailAutomation, 0), nil
		}
		conds = append(conds, fmt.Sprintf("ea.account_id = $%d::uuid", argIdx))
		args = append(args, strings.TrimSpace(*filter.AccountID))
		argIdx++
	}
	if !filter.IncludePaused {
		conds = append(conds, "ea.status = 'active'")
	}

	query := `
		SELECT ` + emailAutomationSelectCols + `
		FROM email_automations ea
		LEFT JOIN bots b ON b.id = ea.bot_id
		LEFT JOIN user_email_accounts a ON a.id = ea.account_id
		WHERE ` + strings.Join(conds, " AND ") + `
		ORDER BY ea.created_at DESC, ea.id ASC`

	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EmailAutomation, 0)
	for rows.Next() {
		item, err := scanEmailAutomation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListActiveEmailAutomationsByAccountFolder(ctx context.Context, accountID, folder string) ([]EmailAutomation, error) {
	if !isValidUUIDString(accountID) {
		return make([]EmailAutomation, 0), nil
	}
	cleanFolder := strings.TrimSpace(folder)
	if cleanFolder == "" {
		cleanFolder = "INBOX"
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+emailAutomationSelectCols+`
		FROM email_automations ea
		LEFT JOIN bots b ON b.id = ea.bot_id
		LEFT JOIN user_email_accounts a ON a.id = ea.account_id
		WHERE ea.account_id = $1::uuid AND ea.folder = $2 AND ea.status = 'active'
		ORDER BY ea.created_at ASC, ea.id ASC`,
		accountID, cleanFolder,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EmailAutomation, 0)
	for rows.Next() {
		item, err := scanEmailAutomation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateEmailAutomation(ctx context.Context, rule EmailAutomation) (EmailAutomation, error) {
	if !isValidUUIDString(rule.UserID) || !isValidUUIDString(rule.ID) {
		return EmailAutomation{}, ErrNotFound
	}
	if strings.TrimSpace(rule.Folder) == "" {
		rule.Folder = "INBOX"
	}
	ct, err := s.db.Exec(ctx, `
		UPDATE email_automations
		SET title = $3,
		    folder = $4,
		    from_filters = $5::jsonb,
		    subject_contains = $6::jsonb,
		    condition_prompt = $7,
		    instruction = $8,
		    silent_if_no_change = $9,
		    status = $10,
		    pause_reason = $11,
		    unread_streak = $12,
		    consecutive_failures = $13,
		    last_check_status = $14,
		    last_triggered_at = $15,
		    last_checked_at = $16,
		    updated_at = now()
		WHERE user_id = $1::uuid AND id = $2::uuid`,
		rule.UserID, rule.ID,
		rule.Title, rule.Folder,
		marshalStringSliceJSON(rule.FromFilters), marshalStringSliceJSON(rule.SubjectContains),
		rule.ConditionPrompt, rule.Instruction, rule.SilentIfNoChange,
		string(rule.Status), string(rule.PauseReason),
		rule.UnreadStreak, rule.ConsecutiveFailures,
		rule.LastCheckStatus, rule.LastTriggeredAt, rule.LastCheckedAt,
	)
	if err != nil {
		return EmailAutomation{}, err
	}
	if ct.RowsAffected() == 0 {
		return EmailAutomation{}, ErrNotFound
	}
	return s.GetEmailAutomation(ctx, rule.UserID, rule.ID)
}

func (s *PostgresStore) DeleteEmailAutomation(ctx context.Context, userID, automationID string) (EmailAutomation, error) {
	if !isValidUUIDString(userID) || !isValidUUIDString(automationID) {
		return EmailAutomation{}, ErrNotFound
	}
	existing, err := s.GetEmailAutomation(ctx, userID, automationID)
	if err != nil {
		return EmailAutomation{}, err
	}
	ct, err := s.db.Exec(ctx, `
		DELETE FROM email_automations
		WHERE user_id = $1::uuid AND id = $2::uuid`,
		userID, automationID,
	)
	if err != nil {
		return EmailAutomation{}, err
	}
	if ct.RowsAffected() == 0 {
		return EmailAutomation{}, ErrNotFound
	}
	return existing, nil
}

func (s *PostgresStore) CountActiveEmailAutomationsByUser(ctx context.Context, userID string) (int, error) {
	if !isValidUUIDString(userID) {
		return 0, nil
	}
	var count int
	err := s.db.QueryRow(ctx, `
		SELECT COUNT(*)::int
		FROM email_automations
		WHERE user_id = $1::uuid AND status = 'active'`,
		userID,
	).Scan(&count)
	return count, err
}

const emailAutomationRunCols = `id::text, automation_id::text, user_id::text, bot_id::text, account_id::text,
	uid_validity, email_uid, message_id_header, sender_address, subject_preview,
	stage_reached, decision_confidence, assistant_message_id::text, error_message, created_at, finished_at`

func scanEmailAutomationRun(row pgx.Row) (EmailAutomationRun, error) {
	var r EmailAutomationRun
	var stage string
	err := row.Scan(
		&r.ID, &r.AutomationID, &r.UserID, &r.BotID, &r.AccountID,
		&r.UIDValidity, &r.EmailUID, &r.MessageIDHeader, &r.SenderAddress, &r.SubjectPreview,
		&stage, &r.DecisionConfidence, &r.AssistantMessageID, &r.ErrorMessage, &r.CreatedAt, &r.FinishedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return EmailAutomationRun{}, ErrNotFound
	}
	if err != nil {
		return EmailAutomationRun{}, err
	}
	r.StageReached = EmailAutomationRunStage(stage)
	return r, nil
}

func (s *PostgresStore) TryCreateEmailAutomationRun(ctx context.Context, run EmailAutomationRun) (EmailAutomationRun, bool, error) {
	if !isValidUUIDString(run.AutomationID) || !isValidUUIDString(run.UserID) || !isValidUUIDString(run.BotID) || !isValidUUIDString(run.AccountID) {
		return EmailAutomationRun{}, false, ErrNotFound
	}
	if strings.TrimSpace(run.ID) == "" {
		run.ID = uuid.NewString()
	} else if !isValidUUIDString(run.ID) {
		return EmailAutomationRun{}, false, ErrNotFound
	}
	if run.StageReached == "" {
		run.StageReached = EmailRunStageClaimed
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO email_automation_runs (
			id, automation_id, user_id, bot_id, account_id,
			uid_validity, email_uid, message_id_header, sender_address, subject_preview,
			stage_reached, decision_confidence, assistant_message_id, error_message, finished_at
		)
		VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::uuid,
			$6, $7, $8, $9, $10,
			$11, $12, $13::uuid, $14, $15
		)
		ON CONFLICT (automation_id, uid_validity, email_uid) DO NOTHING
		RETURNING `+emailAutomationRunCols,
		run.ID, run.AutomationID, run.UserID, run.BotID, run.AccountID,
		run.UIDValidity, run.EmailUID, run.MessageIDHeader, run.SenderAddress, run.SubjectPreview,
		string(run.StageReached), run.DecisionConfidence, run.AssistantMessageID, run.ErrorMessage, run.FinishedAt,
	)
	created, err := scanEmailAutomationRun(row)
	if err == nil {
		return created, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return EmailAutomationRun{}, false, err
	}
	existingRow := s.db.QueryRow(ctx, `
		SELECT `+emailAutomationRunCols+`
		FROM email_automation_runs
		WHERE automation_id = $1::uuid AND uid_validity = $2 AND email_uid = $3`,
		run.AutomationID, run.UIDValidity, run.EmailUID,
	)
	existing, err := scanEmailAutomationRun(existingRow)
	if err != nil {
		return EmailAutomationRun{}, false, err
	}
	return existing, false, nil
}

func (s *PostgresStore) FinishEmailAutomationRun(ctx context.Context, run EmailAutomationRun) error {
	if !isValidUUIDString(run.ID) {
		return ErrNotFound
	}
	var msgID *string
	if run.AssistantMessageID != nil {
		trimmed := strings.TrimSpace(*run.AssistantMessageID)
		if trimmed != "" && isValidUUIDString(trimmed) {
			msgID = &trimmed
		}
	}
	finAt := run.FinishedAt
	if finAt == nil {
		now := time.Now().UTC()
		finAt = &now
	}
	ct, err := s.db.Exec(ctx, `
		UPDATE email_automation_runs
		SET stage_reached = $2,
		    decision_confidence = $3,
		    assistant_message_id = $4::uuid,
		    error_message = $5,
		    finished_at = $6
		WHERE id = $1::uuid`,
		run.ID, string(run.StageReached), run.DecisionConfidence, msgID, run.ErrorMessage, finAt,
	)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) ResetEmailAutomationUnreadStreakByBot(ctx context.Context, userID, botID string) (int64, error) {
	if !isValidUUIDString(userID) || !isValidUUIDString(botID) {
		return 0, nil
	}
	ct, err := s.db.Exec(ctx, `
		UPDATE email_automations
		SET unread_streak = 0,
		    updated_at = now()
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND unread_streak > 0`,
		userID, botID,
	)
	if err != nil {
		return 0, err
	}
	return ct.RowsAffected(), nil
}

func (s *PostgresStore) PauseActiveEmailAutomationsByAccount(ctx context.Context, userID, accountID string, reason protocol.EmailAutomationPauseReason) ([]EmailAutomation, error) {
	if !isValidUUIDString(userID) || !isValidUUIDString(accountID) {
		return make([]EmailAutomation, 0), nil
	}
	rows, err := s.db.Query(ctx, `
		WITH updated AS (
			UPDATE email_automations
			SET status = 'paused',
			    pause_reason = $3,
			    updated_at = now()
			WHERE user_id = $1::uuid AND account_id = $2::uuid AND status = 'active'
			RETURNING *
		)
		SELECT `+emailAutomationSelectCols+`
		FROM updated ea
		LEFT JOIN bots b ON b.id = ea.bot_id
		LEFT JOIN user_email_accounts a ON a.id = ea.account_id
		ORDER BY ea.created_at DESC, ea.id ASC`,
		userID, accountID, string(reason),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EmailAutomation, 0)
	for rows.Next() {
		item, err := scanEmailAutomation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *PostgresStore) PruneOldEmailAutomationRuns(ctx context.Context, cutoff time.Time) (int64, error) {
	ct, err := s.db.Exec(ctx, `DELETE FROM email_automation_runs WHERE created_at < $1`, cutoff.UTC())
	if err != nil {
		return 0, err
	}
	return ct.RowsAffected(), nil
}
