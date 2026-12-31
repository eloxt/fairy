package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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
