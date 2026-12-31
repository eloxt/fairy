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

const browserHandoffCols = `id::text, user_id::text, bot_id::text, message_id::text, run_id::text, resume_run_id::text, tool_call_id, client_instance_id, device_name, kind, reason, url_at_pause, tab_id, session_epoch, status, continuation_state_enc, expires_at, resumed_at, created_at, updated_at`
const browserHandoffAliasedCols = `h.id::text, h.user_id::text, h.bot_id::text, h.message_id::text, h.run_id::text, h.resume_run_id::text, h.tool_call_id, h.client_instance_id, h.device_name, h.kind, h.reason, h.url_at_pause, h.tab_id, h.session_epoch, h.status, h.continuation_state_enc, h.expires_at, h.resumed_at, h.created_at, h.updated_at`

func scanBrowserHandoff(row pgx.Row) (BrowserHandoff, error) {
	var (
		h      BrowserHandoff
		kind   string
		status string
	)
	err := row.Scan(
		&h.ID, &h.UserID, &h.BotID, &h.MessageID, &h.RunID, &h.ResumeRunID,
		&h.ToolCallID, &h.ClientInstanceID, &h.DeviceName,
		&kind, &h.Reason, &h.URLAtPause, &h.TabID, &h.SessionEpoch,
		&status, &h.ContinuationStateEnc, &h.ExpiresAt, &h.ResumedAt,
		&h.CreatedAt, &h.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return BrowserHandoff{}, ErrNotFound
	}
	if err != nil {
		return BrowserHandoff{}, err
	}
	h.Kind = protocol.BrowserHandoffKind(kind)
	h.Status = protocol.BrowserHandoffStatus(status)
	return h, nil
}

func (s *PostgresStore) CreateBrowserHandoff(ctx context.Context, h BrowserHandoff) (BrowserHandoff, error) {
	if strings.TrimSpace(h.ID) == "" {
		h.ID = uuid.NewString()
	} else if !isValidUUIDString(h.ID) {
		return BrowserHandoff{}, ErrNotFound
	}
	if !isValidUUIDString(h.UserID) || !isValidUUIDString(h.BotID) || !isValidUUIDString(h.MessageID) {
		return BrowserHandoff{}, ErrNotFound
	}
	var runPtr *string
	if h.RunID != nil {
		if trimmed := strings.TrimSpace(*h.RunID); trimmed != "" {
			if !isValidUUIDString(trimmed) {
				return BrowserHandoff{}, ErrNotFound
			}
			runPtr = &trimmed
		}
	}
	var resumeRunPtr *string
	if h.ResumeRunID != nil {
		if trimmed := strings.TrimSpace(*h.ResumeRunID); trimmed != "" {
			if !isValidUUIDString(trimmed) {
				return BrowserHandoff{}, ErrNotFound
			}
			resumeRunPtr = &trimmed
		}
	}
	if h.Status == "" {
		h.Status = protocol.BrowserHandoffWaitingHuman
	}
	if !h.Kind.IsValid() {
		h.Kind = protocol.BrowserHandoffKindOther
	}
	if h.SessionEpoch < 0 {
		h.SessionEpoch = 0
	}
	return scanBrowserHandoff(s.db.QueryRow(ctx, `
		INSERT INTO browser_handoffs (
			id, user_id, bot_id, message_id, run_id, resume_run_id,
			tool_call_id, client_instance_id, device_name,
			kind, reason, url_at_pause, tab_id, session_epoch,
			status, continuation_state_enc, expires_at, resumed_at
		)
		VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::uuid, $6::uuid,
			$7, $8, $9,
			$10, $11, $12, $13, $14,
			$15, $16, $17, $18
		)
		RETURNING `+browserHandoffCols,
		h.ID, h.UserID, h.BotID, h.MessageID, runPtr, resumeRunPtr,
		h.ToolCallID, h.ClientInstanceID, h.DeviceName,
		string(h.Kind), h.Reason, h.URLAtPause, h.TabID, h.SessionEpoch,
		string(h.Status), h.ContinuationStateEnc, h.ExpiresAt.UTC(), h.ResumedAt,
	))
}

func (s *PostgresStore) GetBrowserHandoffByID(ctx context.Context, userID, handoffID string) (BrowserHandoff, error) {
	if !isValidUUIDString(userID) || !isValidUUIDString(handoffID) {
		return BrowserHandoff{}, ErrNotFound
	}
	return scanBrowserHandoff(s.db.QueryRow(ctx, `
		SELECT `+browserHandoffCols+`
		FROM browser_handoffs
		WHERE id = $1::uuid AND user_id = $2::uuid`,
		strings.TrimSpace(handoffID), strings.TrimSpace(userID),
	))
}

func (s *PostgresStore) ListBrowserHandoffsByMessageIDs(ctx context.Context, userID string, messageIDs []string) (map[string][]BrowserHandoff, error) {
	result := make(map[string][]BrowserHandoff)
	if !isValidUUIDString(userID) {
		return result, nil
	}
	validIDs := make([]string, 0, len(messageIDs))
	seen := make(map[string]struct{}, len(messageIDs))
	for _, rawID := range messageIDs {
		id := strings.TrimSpace(rawID)
		if !isValidUUIDString(id) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		validIDs = append(validIDs, id)
	}
	if len(validIDs) == 0 {
		return result, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+browserHandoffCols+`
		FROM browser_handoffs
		WHERE user_id = $1::uuid AND message_id = ANY($2::uuid[])
		ORDER BY created_at ASC, id ASC`,
		strings.TrimSpace(userID), validIDs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		h, err := scanBrowserHandoff(rows)
		if err != nil {
			return nil, err
		}
		result[h.MessageID] = append(result[h.MessageID], h)
	}
	return result, rows.Err()
}

func (s *PostgresStore) ListWaitingBrowserHandoffsByBot(ctx context.Context, userID, botID string) ([]BrowserHandoff, error) {
	if !isValidUUIDString(userID) || !isValidUUIDString(botID) {
		return []BrowserHandoff{}, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+browserHandoffCols+`
		FROM browser_handoffs
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status = 'waiting_human'
		ORDER BY created_at DESC, id DESC`,
		strings.TrimSpace(userID), strings.TrimSpace(botID),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BrowserHandoff, 0)
	for rows.Next() {
		h, err := scanBrowserHandoff(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// ResumeBrowserHandoff atomically transitions status 'waiting_human' -> 'resumed' when expires_at > now (CAS).
// When expectedEpoch != nil, enforces optimistic locking (AND session_epoch = $3) and returns ErrConflict
// with the latest row if session_epoch drifted; on success atomically increments session_epoch = session_epoch + 1.
func (s *PostgresStore) ResumeBrowserHandoff(ctx context.Context, userID, handoffID string, expectedEpoch *int, resumeRunID *string, now time.Time) (BrowserHandoff, bool, error) {
	if !isValidUUIDString(userID) || !isValidUUIDString(handoffID) {
		return BrowserHandoff{}, false, ErrNotFound
	}
	userID = strings.TrimSpace(userID)
	handoffID = strings.TrimSpace(handoffID)
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	var runPtr *string
	if resumeRunID != nil {
		trimmed := strings.TrimSpace(*resumeRunID)
		if trimmed != "" && isValidUUIDString(trimmed) {
			runPtr = &trimmed
		}
	}

	var row pgx.Row
	if expectedEpoch != nil {
		row = s.db.QueryRow(ctx, `
			UPDATE browser_handoffs
			SET status = 'resumed',
			    session_epoch = session_epoch + 1,
			    resume_run_id = COALESCE($4::uuid, resume_run_id),
			    resumed_at = $5,
			    updated_at = $5
			WHERE id = $1::uuid
			  AND user_id = $2::uuid
			  AND status = 'waiting_human'
			  AND expires_at > $5
			  AND session_epoch = $3
			RETURNING `+browserHandoffCols,
			handoffID, userID, *expectedEpoch, runPtr, now,
		)
	} else {
		row = s.db.QueryRow(ctx, `
			UPDATE browser_handoffs
			SET status = 'resumed',
			    session_epoch = session_epoch + 1,
			    resume_run_id = COALESCE($3::uuid, resume_run_id),
			    resumed_at = $4,
			    updated_at = $4
			WHERE id = $1::uuid
			  AND user_id = $2::uuid
			  AND status = 'waiting_human'
			  AND expires_at > $4
			  AND session_epoch = 0
			RETURNING `+browserHandoffCols,
			handoffID, userID, runPtr, now,
		)
	}
	resumed, err := scanBrowserHandoff(row)
	if err == nil {
		return resumed, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return BrowserHandoff{}, false, err
	}

	// Lazy expiration if still waiting_human and overdue.
	expRow := s.db.QueryRow(ctx, `
		UPDATE browser_handoffs
		SET status = 'expired',
		    updated_at = $3
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND status = 'waiting_human'
		  AND expires_at <= $3
		RETURNING `+browserHandoffCols,
		handoffID, userID, now,
	)
	expired, expErr := scanBrowserHandoff(expRow)
	if expErr == nil {
		return expired, false, nil
	}
	if !errors.Is(expErr, ErrNotFound) {
		return BrowserHandoff{}, false, expErr
	}

	current, curErr := s.GetBrowserHandoffByID(ctx, userID, handoffID)
	if curErr != nil {
		return BrowserHandoff{}, false, curErr
	}
	if current.Status == protocol.BrowserHandoffWaitingHuman &&
		((expectedEpoch == nil && current.SessionEpoch > 0) || (expectedEpoch != nil && current.SessionEpoch != *expectedEpoch)) {
		return current, false, ErrConflict
	}
	return current, false, nil
}

// BumpBrowserHandoffEpoch monotonically advances session_epoch for a handoff strictly while status = 'waiting_human'.
func (s *PostgresStore) BumpBrowserHandoffEpoch(ctx context.Context, userID, handoffID string, sessionEpoch int, now time.Time) (BrowserHandoff, error) {
	if !isValidUUIDString(userID) || !isValidUUIDString(handoffID) {
		return BrowserHandoff{}, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if sessionEpoch < 0 {
		sessionEpoch = 0
	}
	return scanBrowserHandoff(s.db.QueryRow(ctx, `
		UPDATE browser_handoffs
		SET session_epoch = GREATEST(session_epoch, $3),
		    updated_at = $4
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND status = 'waiting_human'
		RETURNING `+browserHandoffCols,
		strings.TrimSpace(handoffID), strings.TrimSpace(userID), sessionEpoch, now,
	))
}

// BumpWaitingBrowserHandoffsEpoch monotonically advances session_epoch for all waiting_human handoffs
// owned by (userID, clientInstanceID). Used when a desktop takeover bar bumps epoch without a handoff_id.
func (s *PostgresStore) BumpWaitingBrowserHandoffsEpoch(ctx context.Context, userID, clientInstanceID string, sessionEpoch int, now time.Time) ([]BrowserHandoff, error) {
	if !isValidUUIDString(userID) || strings.TrimSpace(clientInstanceID) == "" {
		return []BrowserHandoff{}, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if sessionEpoch < 0 {
		sessionEpoch = 0
	}
	rows, err := s.db.Query(ctx, `
		UPDATE browser_handoffs
		SET session_epoch = GREATEST(session_epoch, $3),
		    updated_at = $4
		WHERE user_id = $1::uuid
		  AND client_instance_id = $2
		  AND status = 'waiting_human'
		RETURNING `+browserHandoffCols,
		strings.TrimSpace(userID), strings.TrimSpace(clientInstanceID), sessionEpoch, now,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BrowserHandoff, 0)
	for rows.Next() {
		h, err := scanBrowserHandoff(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// CancelBrowserHandoff atomically transitions status 'waiting_human' -> 'cancelled' when expires_at > now (CAS).
func (s *PostgresStore) CancelBrowserHandoff(ctx context.Context, userID, handoffID string, now time.Time) (BrowserHandoff, bool, error) {
	if !isValidUUIDString(userID) || !isValidUUIDString(handoffID) {
		return BrowserHandoff{}, false, ErrNotFound
	}
	userID = strings.TrimSpace(userID)
	handoffID = strings.TrimSpace(handoffID)
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	row := s.db.QueryRow(ctx, `
		UPDATE browser_handoffs
		SET status = 'cancelled',
		    updated_at = $3
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND status = 'waiting_human'
		  AND expires_at > $3
		RETURNING `+browserHandoffCols,
		handoffID, userID, now,
	)
	cancelled, err := scanBrowserHandoff(row)
	if err == nil {
		return cancelled, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return BrowserHandoff{}, false, err
	}

	expRow := s.db.QueryRow(ctx, `
		UPDATE browser_handoffs
		SET status = 'expired',
		    updated_at = $3
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND status = 'waiting_human'
		  AND expires_at <= $3
		RETURNING `+browserHandoffCols,
		handoffID, userID, now,
	)
	expired, expErr := scanBrowserHandoff(expRow)
	if expErr == nil {
		return expired, false, nil
	}
	if !errors.Is(expErr, ErrNotFound) {
		return BrowserHandoff{}, false, expErr
	}

	current, curErr := s.GetBrowserHandoffByID(ctx, userID, handoffID)
	if curErr != nil {
		return BrowserHandoff{}, false, curErr
	}
	return current, false, nil
}

// ExpireOverdueBrowserHandoffs atomically transitions overdue waiting_human handoffs to expired.
func (s *PostgresStore) ExpireOverdueBrowserHandoffs(ctx context.Context, now time.Time, limit int) ([]BrowserHandoff, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.Query(ctx, `
		WITH due AS (
			SELECT id
			FROM browser_handoffs
			WHERE status = 'waiting_human' AND expires_at <= $1
			ORDER BY id ASC
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		UPDATE browser_handoffs h
		SET status = 'expired',
		    updated_at = $1
		FROM due
		WHERE h.id = due.id
		RETURNING `+browserHandoffAliasedCols,
		now, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BrowserHandoff, 0)
	for rows.Next() {
		h, err := scanBrowserHandoff(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
