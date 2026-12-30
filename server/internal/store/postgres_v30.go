package store

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/eloxt/fairy/shared/protocol"
)

const userPushTokenCols = `id::text, user_id::text, session_id::text, device_id, platform, environment, push_token, bundle_id, quiet_hours_enabled, quiet_start_hour, quiet_end_hour, timezone, locale, created_at, updated_at`

func scanUserPushToken(row pgx.Row) (UserPushToken, error) {
	var t UserPushToken
	err := row.Scan(
		&t.ID, &t.UserID, &t.SessionID, &t.DeviceID, &t.Platform, &t.Environment,
		&t.PushToken, &t.BundleID, &t.QuietHoursEnabled, &t.QuietStartHour,
		&t.QuietEndHour, &t.Timezone, &t.Locale, &t.CreatedAt, &t.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserPushToken{}, ErrNotFound
	}
	if err != nil {
		return UserPushToken{}, err
	}
	return t, nil
}

// UpsertPushToken atomically serializes per-session token rotation via FOR UPDATE on user_sessions,
// cleans any stale token bound to the same session, and upserts (platform, push_token),
// reassigning ownership cleanly if the physical device switched accounts.
func (s *PostgresStore) UpsertPushToken(ctx context.Context, tok UserPushToken) (UserPushToken, error) {
	if strings.TrimSpace(tok.ID) == "" {
		tok.ID = uuid.NewString()
	}
	if strings.TrimSpace(tok.Environment) == "" {
		tok.Environment = "production"
	}
	if strings.TrimSpace(tok.Timezone) == "" {
		tok.Timezone = "UTC"
	}
	tok.Locale = protocol.NormalizeLocale(tok.Locale)
	var saved UserPushToken
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		pgTx := tx.(*PostgresStore)
		var locked int
		if lockErr := pgTx.db.QueryRow(ctx, `SELECT 1 FROM user_sessions WHERE id = $1::uuid FOR UPDATE`, tok.SessionID).Scan(&locked); lockErr != nil {
			if errors.Is(lockErr, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return lockErr
		}
		if _, delErr := pgTx.db.Exec(ctx, `
			DELETE FROM user_push_tokens
			WHERE session_id = $1::uuid
			  AND NOT (platform = $2 AND push_token = $3)`,
			tok.SessionID, tok.Platform, tok.PushToken,
		); delErr != nil {
			return delErr
		}
		row := pgTx.db.QueryRow(ctx, `
			INSERT INTO user_push_tokens (
				id, user_id, session_id, device_id, platform, environment,
				push_token, bundle_id, quiet_hours_enabled, quiet_start_hour,
				quiet_end_hour, timezone, locale
			)
			VALUES (
				$1::uuid, $2::uuid, $3::uuid, $4, $5, $6,
				$7, $8, $9, $10, $11, $12, $13
			)
			ON CONFLICT (platform, push_token) DO UPDATE SET
				user_id = EXCLUDED.user_id,
				session_id = EXCLUDED.session_id,
				device_id = EXCLUDED.device_id,
				environment = EXCLUDED.environment,
				bundle_id = EXCLUDED.bundle_id,
				quiet_hours_enabled = EXCLUDED.quiet_hours_enabled,
				quiet_start_hour = EXCLUDED.quiet_start_hour,
				quiet_end_hour = EXCLUDED.quiet_end_hour,
				timezone = EXCLUDED.timezone,
				locale = CASE
					WHEN EXCLUDED.locale <> '' THEN EXCLUDED.locale
					WHEN user_push_tokens.user_id = EXCLUDED.user_id THEN user_push_tokens.locale
					ELSE ''
				END,
				updated_at = now()
			RETURNING `+userPushTokenCols,
			tok.ID, tok.UserID, tok.SessionID, tok.DeviceID, tok.Platform, tok.Environment,
			tok.PushToken, tok.BundleID, tok.QuietHoursEnabled, tok.QuietStartHour,
			tok.QuietEndHour, tok.Timezone, tok.Locale,
		)
		var scanErr error
		saved, scanErr = scanUserPushToken(row)
		return scanErr
	})
	if err != nil {
		return UserPushToken{}, err
	}
	return saved, nil
}

// RebindPushTokensSession atomically transfers push token session ownership during refresh token rotation.
func (s *PostgresStore) RebindPushTokensSession(ctx context.Context, oldSessionID, newSessionID string) error {
	if _, err := uuid.Parse(strings.TrimSpace(oldSessionID)); err != nil {
		return nil
	}
	if _, err := uuid.Parse(strings.TrimSpace(newSessionID)); err != nil {
		return nil
	}
	_, err := s.db.Exec(ctx, `
		UPDATE user_push_tokens
		SET session_id = $2::uuid,
		    updated_at = now()
		WHERE session_id = $1::uuid`,
		oldSessionID, newSessionID,
	)
	return err
}

// ListActivePushTokensByUserID enforces defense-in-depth at the SQL layer by joining user_sessions
// and users so revoked, expired, or disabled accounts never receive push notifications.
func (s *PostgresStore) ListActivePushTokensByUserID(ctx context.Context, userID string) ([]UserPushToken, error) {
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return []UserPushToken{}, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT t.id::text, t.user_id::text, t.session_id::text, t.device_id, t.platform,
		       t.environment, t.push_token, t.bundle_id, t.quiet_hours_enabled,
		       t.quiet_start_hour, t.quiet_end_hour, t.timezone, t.locale, t.created_at, t.updated_at
		FROM user_push_tokens t
		INNER JOIN user_sessions s ON s.id = t.session_id
		INNER JOIN users u ON u.id = t.user_id
		WHERE t.user_id = $1::uuid
		  AND s.revoked_at IS NULL
		  AND s.expires_at > now()
		  AND u.status = 'active'
		ORDER BY t.updated_at DESC, t.id ASC`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserPushToken, 0)
	for rows.Next() {
		tok, scanErr := scanUserPushToken(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, tok)
	}
	return out, rows.Err()
}

func (s *PostgresStore) DeletePushTokenForUser(ctx context.Context, userID, platform, pushToken string) (int64, error) {
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return 0, nil
	}
	tag, err := s.db.Exec(ctx, `
		DELETE FROM user_push_tokens
		WHERE user_id = $1::uuid AND platform = $2 AND push_token = $3`,
		userID, platform, pushToken,
	)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *PostgresStore) DeletePushTokenByValue(ctx context.Context, platform, pushToken string) (int64, error) {
	tag, err := s.db.Exec(ctx, `
		DELETE FROM user_push_tokens
		WHERE platform = $1 AND push_token = $2`,
		platform, pushToken,
	)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *PostgresStore) DeletePushTokensBySessionID(ctx context.Context, sessionID string) (int64, error) {
	if _, err := uuid.Parse(strings.TrimSpace(sessionID)); err != nil {
		return 0, nil
	}
	tag, err := s.db.Exec(ctx, `
		DELETE FROM user_push_tokens
		WHERE session_id = $1::uuid`,
		sessionID,
	)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *PostgresStore) DeletePushTokensByUserID(ctx context.Context, userID string) (int64, error) {
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return 0, nil
	}
	tag, err := s.db.Exec(ctx, `
		DELETE FROM user_push_tokens
		WHERE user_id = $1::uuid`,
		userID,
	)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *PostgresStore) DeletePushTokensByUserExceptSession(ctx context.Context, userID, keepSessionID string) (int64, error) {
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return 0, nil
	}
	if strings.TrimSpace(keepSessionID) != "" {
		if _, err := uuid.Parse(strings.TrimSpace(keepSessionID)); err == nil {
			tag, execErr := s.db.Exec(ctx, `
				DELETE FROM user_push_tokens
				WHERE user_id = $1::uuid AND session_id <> $2::uuid`,
				userID, keepSessionID,
			)
			if execErr != nil {
				return 0, execErr
			}
			return tag.RowsAffected(), nil
		}
	}
	return s.DeletePushTokensByUserID(ctx, userID)
}

func (s *PostgresStore) CountTotalUnreadByUser(ctx context.Context, userID string) (int, error) {
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return 0, nil
	}
	var total int
	err := s.db.QueryRow(ctx, `
		SELECT COALESCE(SUM(GREATEST(0, last_message_seq - last_read_seq - unread_system_event_count)), 0)::int
		FROM bots
		WHERE user_id = $1::uuid`,
		userID,
	).Scan(&total)
	if err != nil {
		return 0, err
	}
	return total, nil
}
