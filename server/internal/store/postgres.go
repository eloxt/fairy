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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/eloxt/fairy/shared/protocol"
)

type dbtx interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// PostgresStore implements Store backed by pgx/v5 PostgreSQL pool and transactions.
type PostgresStore struct {
	pool *pgxpool.Pool
	db   dbtx
	inTx bool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{
		pool: pool,
		db:   pool,
	}
}

func (s *PostgresStore) InTx(ctx context.Context, fn func(ctx context.Context, tx Store) error) error {
	if s.inTx {
		return fn(ctx, s)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	txStore := &PostgresStore{
		pool: s.pool,
		db:   tx,
		inTx: true,
	}
	if err := fn(ctx, txStore); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func scanUser(row pgx.Row) (User, error) {
	var u User
	var role, status string
	err := row.Scan(
		&u.ID, &u.Email, &u.PasswordHash, &u.Nickname, &u.SignupNote,
		&role, &status, &u.TokenVersion, &u.Timezone, &u.AvatarUpdatedAt, &u.ReviewedBy, &u.ReviewedAt,
		&u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	u.Role = protocol.UserRole(role)
	u.Status = protocol.UserStatus(status)
	if strings.TrimSpace(u.Timezone) == "" {
		u.Timezone = "Asia/Shanghai"
	}
	return u, nil
}

const userSelectCols = `id::text, email::text, password_hash, nickname, signup_note, role, status, token_version, timezone, avatar_updated_at, reviewed_by::text, reviewed_at, created_at, updated_at`

func (s *PostgresStore) CreateUser(ctx context.Context, u User) (User, error) {
	if u.ID == "" {
		u.ID = uuid.NewString()
	}
	if u.TokenVersion <= 0 {
		u.TokenVersion = 1
	}
	if strings.TrimSpace(u.Timezone) == "" {
		u.Timezone = "Asia/Shanghai"
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO users (id, email, password_hash, nickname, signup_note, role, status, token_version, timezone, reviewed_by, reviewed_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10::uuid, $11)
		RETURNING `+userSelectCols,
		u.ID, strings.TrimSpace(u.Email), u.PasswordHash, u.Nickname, u.SignupNote,
		string(u.Role), string(u.Status), u.TokenVersion, u.Timezone, u.ReviewedBy, u.ReviewedAt,
	)
	created, err := scanUser(row)
	if err != nil {
		if isUniqueViolation(err) {
			return User{}, ErrDuplicateEmail
		}
		return User{}, err
	}
	return created, nil
}

func (s *PostgresStore) GetUserByID(ctx context.Context, id string) (User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userSelectCols+` FROM users WHERE id = $1::uuid`, id))
}

func (s *PostgresStore) GetUserByEmail(ctx context.Context, email string) (User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userSelectCols+` FROM users WHERE email = $1`, strings.TrimSpace(email)))
}

func (s *PostgresStore) ListUsers(ctx context.Context, statusFilter string) ([]User, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if statusFilter != "" {
		rows, err = s.db.Query(ctx, `SELECT `+userSelectCols+` FROM users WHERE status = $1 ORDER BY created_at DESC`, statusFilter)
	} else {
		rows, err = s.db.Query(ctx, `SELECT `+userSelectCols+` FROM users ORDER BY created_at DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

func (s *PostgresStore) UpdateUserStatus(ctx context.Context, userID string, status protocol.UserStatus, reviewedBy *string, reviewedAt *time.Time, bumpTokenVersion bool) (User, error) {
	bump := 0
	if bumpTokenVersion {
		bump = 1
	}
	row := s.db.QueryRow(ctx, `
		UPDATE users
		SET status = $2,
		    reviewed_by = COALESCE($3::uuid, reviewed_by),
		    reviewed_at = COALESCE($4, reviewed_at),
		    token_version = token_version + $5,
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING `+userSelectCols,
		userID, string(status), reviewedBy, reviewedAt, bump,
	)
	return scanUser(row)
}

func (s *PostgresStore) UpdateUserPassword(ctx context.Context, userID, passwordHash string) (User, error) {
	row := s.db.QueryRow(ctx, `
		UPDATE users
		SET password_hash = $2,
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING `+userSelectCols,
		userID, passwordHash,
	)
	return scanUser(row)
}

func (s *PostgresStore) UpdateUserPasswordAndBumpTokenVersion(ctx context.Context, userID, passwordHash string) (User, error) {
	row := s.db.QueryRow(ctx, `
		UPDATE users
		SET password_hash = $2,
		    token_version = token_version + 1,
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING `+userSelectCols,
		userID, passwordHash,
	)
	return scanUser(row)
}

func (s *PostgresStore) BumpUserTokenVersion(ctx context.Context, userID string) (User, error) {
	row := s.db.QueryRow(ctx, `
		UPDATE users
		SET token_version = token_version + 1,
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING `+userSelectCols,
		userID,
	)
	return scanUser(row)
}

func (s *PostgresStore) UpsertUserAvatar(ctx context.Context, avatar UserAvatar) (User, UserAvatar, error) {
	if _, err := uuid.Parse(strings.TrimSpace(avatar.UserID)); err != nil {
		return User{}, UserAvatar{}, ErrNotFound
	}
	now := avatar.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var (
		updatedUser User
		savedAvatar UserAvatar
	)
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		var uErr error
		updatedUser, uErr = scanUser(ptx.db.QueryRow(ctx, `
			UPDATE users
			SET avatar_updated_at = $2,
			    updated_at = now()
			WHERE id = $1::uuid
			RETURNING `+userSelectCols,
			avatar.UserID, now,
		))
		if uErr != nil {
			return uErr
		}
		err := ptx.db.QueryRow(ctx, `
			INSERT INTO user_avatars (user_id, content_type, data, etag, updated_at)
			VALUES ($1::uuid, $2, $3, $4, $5)
			ON CONFLICT (user_id) DO UPDATE
			    SET content_type = EXCLUDED.content_type,
			        data = EXCLUDED.data,
			        etag = EXCLUDED.etag,
			        updated_at = EXCLUDED.updated_at
			RETURNING user_id::text, content_type, data, etag, updated_at`,
			avatar.UserID, avatar.ContentType, avatar.Data, avatar.ETag, now,
		).Scan(&savedAvatar.UserID, &savedAvatar.ContentType, &savedAvatar.Data, &savedAvatar.ETag, &savedAvatar.UpdatedAt)
		return err
	})
	if err != nil {
		return User{}, UserAvatar{}, err
	}
	return updatedUser, savedAvatar, nil
}

func (s *PostgresStore) GetUserAvatar(ctx context.Context, userID string) (UserAvatar, error) {
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return UserAvatar{}, ErrNotFound
	}
	var av UserAvatar
	err := s.db.QueryRow(ctx, `
		SELECT user_id::text, content_type, data, etag, updated_at
		FROM user_avatars
		WHERE user_id = $1::uuid`, userID,
	).Scan(&av.UserID, &av.ContentType, &av.Data, &av.ETag, &av.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserAvatar{}, ErrNotFound
	}
	if err != nil {
		return UserAvatar{}, err
	}
	return av, nil
}

func (s *PostgresStore) DeleteUserAvatar(ctx context.Context, userID string) (User, error) {
	if _, err := uuid.Parse(strings.TrimSpace(userID)); err != nil {
		return User{}, ErrNotFound
	}
	var updatedUser User
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		if _, err := ptx.db.Exec(ctx, `DELETE FROM user_avatars WHERE user_id = $1::uuid`, userID); err != nil {
			return err
		}
		var uErr error
		updatedUser, uErr = scanUser(ptx.db.QueryRow(ctx, `
			UPDATE users
			SET avatar_updated_at = NULL,
			    updated_at = now()
			WHERE id = $1::uuid
			RETURNING `+userSelectCols,
			userID,
		))
		return uErr
	})
	if err != nil {
		return User{}, err
	}
	return updatedUser, nil
}

func (s *PostgresStore) CreateSession(ctx context.Context, sess UserSession) (UserSession, error) {
	if sess.ID == "" {
		sess.ID = uuid.NewString()
	}
	var platform string
	err := s.db.QueryRow(ctx, `
		INSERT INTO user_sessions (id, user_id, refresh_token_hash, device_id, platform, expires_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6)
		RETURNING id::text, user_id::text, refresh_token_hash, device_id, platform, expires_at, revoked_at, last_seen_at, created_at`,
		sess.ID, sess.UserID, sess.RefreshTokenHash, sess.DeviceID, string(protocol.NormalizePlatform(sess.Platform)), sess.ExpiresAt,
	).Scan(
		&sess.ID, &sess.UserID, &sess.RefreshTokenHash, &sess.DeviceID,
		&platform, &sess.ExpiresAt, &sess.RevokedAt, &sess.LastSeenAt, &sess.CreatedAt,
	)
	if err != nil {
		return UserSession{}, err
	}
	sess.Platform = protocol.DevicePlatform(platform)
	return sess, nil
}

func (s *PostgresStore) GetSessionByID(ctx context.Context, sessionID string) (UserSession, error) {
	if _, err := uuid.Parse(strings.TrimSpace(sessionID)); err != nil {
		return UserSession{}, ErrNotFound
	}
	var sess UserSession
	var platform string
	err := s.db.QueryRow(ctx, `
		SELECT id::text, user_id::text, refresh_token_hash, device_id, platform, expires_at, revoked_at, last_seen_at, created_at
		FROM user_sessions
		WHERE id = $1::uuid`, sessionID,
	).Scan(
		&sess.ID, &sess.UserID, &sess.RefreshTokenHash, &sess.DeviceID,
		&platform, &sess.ExpiresAt, &sess.RevokedAt, &sess.LastSeenAt, &sess.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserSession{}, ErrNotFound
	}
	if err != nil {
		return UserSession{}, err
	}
	sess.Platform = protocol.DevicePlatform(platform)
	return sess, nil
}

func (s *PostgresStore) GetSessionByRefreshHash(ctx context.Context, refreshTokenHash string) (UserSession, error) {
	var sess UserSession
	var platform string
	err := s.db.QueryRow(ctx, `
		SELECT id::text, user_id::text, refresh_token_hash, device_id, platform, expires_at, revoked_at, last_seen_at, created_at
		FROM user_sessions
		WHERE refresh_token_hash = $1`, refreshTokenHash,
	).Scan(
		&sess.ID, &sess.UserID, &sess.RefreshTokenHash, &sess.DeviceID,
		&platform, &sess.ExpiresAt, &sess.RevokedAt, &sess.LastSeenAt, &sess.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserSession{}, ErrNotFound
	}
	if err != nil {
		return UserSession{}, err
	}
	sess.Platform = protocol.DevicePlatform(platform)
	return sess, nil
}

func (s *PostgresStore) AcquireUserAuthLock(ctx context.Context, userID string) error {
	_, err := s.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "user_auth:"+strings.TrimSpace(userID))
	return err
}

func (s *PostgresStore) ConsumeSessionForRefresh(ctx context.Context, refreshTokenHash string, now time.Time) (UserSession, error) {
	var sess UserSession
	var platform string
	err := s.db.QueryRow(ctx, `
		UPDATE user_sessions
		SET revoked_at = $2
		WHERE refresh_token_hash = $1
		  AND revoked_at IS NULL
		  AND expires_at > $2
		RETURNING id::text, user_id::text, refresh_token_hash, device_id, platform, expires_at, revoked_at, last_seen_at, created_at`,
		refreshTokenHash, now.UTC(),
	).Scan(
		&sess.ID, &sess.UserID, &sess.RefreshTokenHash, &sess.DeviceID,
		&platform, &sess.ExpiresAt, &sess.RevokedAt, &sess.LastSeenAt, &sess.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserSession{}, ErrNotFound
	}
	if err != nil {
		return UserSession{}, err
	}
	sess.Platform = protocol.DevicePlatform(platform)
	return sess, nil
}

func (s *PostgresStore) RevokeSessionByID(ctx context.Context, sessionID string) error {
	_, err := s.db.Exec(ctx, `UPDATE user_sessions SET revoked_at = now() WHERE id = $1::uuid AND revoked_at IS NULL`, sessionID)
	return err
}

func (s *PostgresStore) RevokeSessionByRefreshHash(ctx context.Context, refreshTokenHash string) error {
	_, err := s.db.Exec(ctx, `UPDATE user_sessions SET revoked_at = now() WHERE refresh_token_hash = $1 AND revoked_at IS NULL`, refreshTokenHash)
	return err
}

func (s *PostgresStore) RevokeOtherUserSessions(ctx context.Context, userID, keepSessionID string) (int, error) {
	if strings.TrimSpace(keepSessionID) != "" {
		if _, err := uuid.Parse(strings.TrimSpace(keepSessionID)); err == nil {
			tag, err := s.db.Exec(ctx, `
				UPDATE user_sessions
				SET revoked_at = now()
				WHERE user_id = $1::uuid AND id <> $2::uuid AND revoked_at IS NULL`,
				userID, keepSessionID,
			)
			if err != nil {
				return 0, err
			}
			return int(tag.RowsAffected()), nil
		}
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE user_sessions
		SET revoked_at = now()
		WHERE user_id = $1::uuid AND revoked_at IS NULL`,
		userID,
	)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

func (s *PostgresStore) RevokeAllUserSessions(ctx context.Context, userID string) error {
	_, err := s.db.Exec(ctx, `UPDATE user_sessions SET revoked_at = now() WHERE user_id = $1::uuid AND revoked_at IS NULL`, userID)
	return err
}

func (s *PostgresStore) CreatePasswordResetCode(ctx context.Context, rc PasswordResetCode) (PasswordResetCode, error) {
	if rc.ID == "" {
		rc.ID = uuid.NewString()
	}
	err := s.db.QueryRow(ctx, `
		INSERT INTO password_reset_codes (id, user_id, code_hash, created_by_admin_id, expires_at)
		VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5)
		RETURNING id::text, user_id::text, code_hash, created_by_admin_id::text, expires_at, used_at, created_at`,
		rc.ID, rc.UserID, rc.CodeHash, rc.CreatedByAdminID, rc.ExpiresAt,
	).Scan(&rc.ID, &rc.UserID, &rc.CodeHash, &rc.CreatedByAdminID, &rc.ExpiresAt, &rc.UsedAt, &rc.CreatedAt)
	if err != nil {
		return PasswordResetCode{}, err
	}
	return rc, nil
}

func (s *PostgresStore) ConsumePasswordResetCode(ctx context.Context, userID, codeHash string, now time.Time) (PasswordResetCode, error) {
	var rc PasswordResetCode
	err := s.db.QueryRow(ctx, `
		UPDATE password_reset_codes
		SET used_at = $3
		WHERE id = (
			SELECT id FROM password_reset_codes
			WHERE user_id = $1::uuid AND code_hash = $2 AND used_at IS NULL AND expires_at > $3
			ORDER BY created_at DESC
			LIMIT 1
			FOR UPDATE
		)
		RETURNING id::text, user_id::text, code_hash, created_by_admin_id::text, expires_at, used_at, created_at`,
		userID, codeHash, now.UTC(),
	).Scan(&rc.ID, &rc.UserID, &rc.CodeHash, &rc.CreatedByAdminID, &rc.ExpiresAt, &rc.UsedAt, &rc.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return PasswordResetCode{}, ErrInvalidResetCode
	}
	if err != nil {
		return PasswordResetCode{}, err
	}
	return rc, nil
}

const modelSelectCols = `id::text, provider, provider_model_id, api_format, base_url, api_key_ref, display_name, supports_tools, supports_caching, supports_vision, context_window, max_output_tokens, price_input_micros, price_cache_write_micros, price_cache_read_micros, price_output_micros, is_default, is_enabled, sort_order, created_at, updated_at`

func scanModel(row pgx.Row) (Model, error) {
	var m Model
	var provider string
	err := row.Scan(
		&m.ID, &provider, &m.ProviderModelID, &m.APIFormat, &m.BaseURL, &m.APIKeyRef,
		&m.DisplayName, &m.SupportsTools, &m.SupportsCaching, &m.SupportsVision,
		&m.ContextWindow, &m.MaxOutputTokens,
		&m.PriceInputMicros, &m.PriceCacheWriteMicros, &m.PriceCacheReadMicros, &m.PriceOutputMicros,
		&m.IsDefault, &m.IsEnabled, &m.SortOrder, &m.CreatedAt, &m.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Model{}, ErrNotFound
	}
	if err != nil {
		return Model{}, err
	}
	m.Provider = protocol.ModelProvider(provider)
	m.APIFormat = string(protocol.NormalizeModelAPIFormat(m.APIFormat))
	return m, nil
}

func (s *PostgresStore) lockSingleEnabledModel(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('fairy_models_single_enabled'))`)
	return err
}

func (s *PostgresStore) CreateModel(ctx context.Context, m Model) (Model, error) {
	if !s.inTx && m.Provider != protocol.ProviderEmbedding && m.IsEnabled {
		var out Model
		err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
			var txErr error
			out, txErr = tx.CreateModel(ctx, m)
			return txErr
		})
		return out, err
	}
	if m.ID == "" {
		m.ID = uuid.NewString()
	}
	if m.Provider != protocol.ProviderEmbedding {
		if m.IsEnabled {
			if err := s.lockSingleEnabledModel(ctx); err != nil {
				return Model{}, err
			}
			m.IsDefault = true
			if _, err := s.db.Exec(ctx, `UPDATE models SET is_enabled = false, is_default = false, updated_at = now() WHERE provider <> 'embedding' AND (is_enabled = true OR is_default = true)`); err != nil {
				return Model{}, err
			}
		} else {
			m.IsDefault = false
		}
	} else {
		m.IsDefault = false
	}
	m.APIFormat = string(protocol.NormalizeModelAPIFormat(m.APIFormat))
	row := s.db.QueryRow(ctx, `
		INSERT INTO models (
			id, provider, provider_model_id, api_format, base_url, api_key_ref, display_name,
			supports_tools, supports_caching, supports_vision, context_window, max_output_tokens,
			price_input_micros, price_cache_write_micros, price_cache_read_micros, price_output_micros,
			is_default, is_enabled, sort_order
		)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
		RETURNING `+modelSelectCols,
		m.ID, string(m.Provider), m.ProviderModelID, m.APIFormat, m.BaseURL, m.APIKeyRef, m.DisplayName,
		m.SupportsTools, m.SupportsCaching, m.SupportsVision, m.ContextWindow, m.MaxOutputTokens,
		m.PriceInputMicros, m.PriceCacheWriteMicros, m.PriceCacheReadMicros, m.PriceOutputMicros,
		m.IsDefault, m.IsEnabled, m.SortOrder,
	)
	created, err := scanModel(row)
	if err != nil {
		return Model{}, err
	}
	if created.Provider != protocol.ProviderEmbedding && created.IsEnabled {
		rawID, _ := json.Marshal(created.ID)
		if _, err := s.SetSetting(ctx, "default_chat_model_id", rawID); err != nil {
			return Model{}, err
		}
	}
	return created, nil
}

func (s *PostgresStore) GetModelByID(ctx context.Context, id string) (Model, error) {
	return scanModel(s.db.QueryRow(ctx, `SELECT `+modelSelectCols+` FROM models WHERE id = $1::uuid`, id))
}

func (s *PostgresStore) GetDefaultModel(ctx context.Context) (*Model, error) {
	m, err := scanModel(s.db.QueryRow(ctx, `SELECT `+modelSelectCols+` FROM models WHERE is_enabled = true AND provider <> 'embedding' ORDER BY is_default DESC, created_at ASC LIMIT 1`))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *PostgresStore) ListModels(ctx context.Context, enabledOnly bool) ([]Model, error) {
	q := `SELECT ` + modelSelectCols + ` FROM models`
	if enabledOnly {
		q += ` WHERE is_enabled = true AND provider <> 'embedding'`
	}
	q += ` ORDER BY sort_order ASC, created_at ASC`
	rows, err := s.db.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Model
	for rows.Next() {
		m, err := scanModel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateModel(ctx context.Context, m Model) (Model, error) {
	if !s.inTx && m.Provider != protocol.ProviderEmbedding && m.IsEnabled {
		var out Model
		err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
			var txErr error
			out, txErr = tx.UpdateModel(ctx, m)
			return txErr
		})
		return out, err
	}
	if m.Provider != protocol.ProviderEmbedding {
		if m.IsEnabled {
			if err := s.lockSingleEnabledModel(ctx); err != nil {
				return Model{}, err
			}
			m.IsDefault = true
			if _, err := s.db.Exec(ctx, `UPDATE models SET is_enabled = false, is_default = false, updated_at = now() WHERE provider <> 'embedding' AND id <> $1::uuid AND (is_enabled = true OR is_default = true)`, m.ID); err != nil {
				return Model{}, err
			}
		} else {
			m.IsDefault = false
		}
	} else {
		m.IsDefault = false
	}
	m.APIFormat = string(protocol.NormalizeModelAPIFormat(m.APIFormat))
	row := s.db.QueryRow(ctx, `
		UPDATE models
		SET provider = $2,
		    provider_model_id = $3,
		    api_format = $4,
		    base_url = $5,
		    api_key_ref = $6,
		    display_name = $7,
		    supports_tools = $8,
		    supports_caching = $9,
		    supports_vision = $10,
		    context_window = $11,
		    max_output_tokens = $12,
		    price_input_micros = $13,
		    price_cache_write_micros = $14,
		    price_cache_read_micros = $15,
		    price_output_micros = $16,
		    is_default = $17,
		    is_enabled = $18,
		    sort_order = $19,
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING `+modelSelectCols,
		m.ID, string(m.Provider), m.ProviderModelID, m.APIFormat, m.BaseURL, m.APIKeyRef, m.DisplayName,
		m.SupportsTools, m.SupportsCaching, m.SupportsVision, m.ContextWindow, m.MaxOutputTokens,
		m.PriceInputMicros, m.PriceCacheWriteMicros, m.PriceCacheReadMicros, m.PriceOutputMicros,
		m.IsDefault, m.IsEnabled, m.SortOrder,
	)
	updated, err := scanModel(row)
	if err != nil {
		return Model{}, err
	}
	if updated.Provider != protocol.ProviderEmbedding && updated.IsEnabled {
		rawID, _ := json.Marshal(updated.ID)
		if _, err := s.SetSetting(ctx, "default_chat_model_id", rawID); err != nil {
			return Model{}, err
		}
	}
	return updated, nil
}

func (s *PostgresStore) ActivateModel(ctx context.Context, id string) (Model, error) {
	if !s.inTx {
		var out Model
		err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
			var txErr error
			out, txErr = tx.ActivateModel(ctx, id)
			return txErr
		})
		return out, err
	}
	if err := s.lockSingleEnabledModel(ctx); err != nil {
		return Model{}, err
	}
	target, err := s.GetModelByID(ctx, id)
	if err != nil {
		return Model{}, err
	}
	if !target.Provider.IsChatProvider() {
		return Model{}, ErrConflict
	}
	if _, err := s.db.Exec(ctx, `UPDATE models SET is_enabled = false, is_default = false, updated_at = now() WHERE provider <> 'embedding' AND id <> $1::uuid AND (is_enabled = true OR is_default = true)`, id); err != nil {
		return Model{}, err
	}
	updated, err := scanModel(s.db.QueryRow(ctx, `
		UPDATE models
		SET is_enabled = true,
		    is_default = true,
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING `+modelSelectCols, id))
	if err != nil {
		return Model{}, err
	}
	rawID, _ := json.Marshal(updated.ID)
	if _, err := s.SetSetting(ctx, "default_chat_model_id", rawID); err != nil {
		return Model{}, err
	}
	return updated, nil
}

func (s *PostgresStore) DeleteModel(ctx context.Context, id string) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM models WHERE id = $1::uuid`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) GetSetting(ctx context.Context, key string) (SettingRecord, bool, error) {
	var rec SettingRecord
	err := s.db.QueryRow(ctx, `SELECT key, value_json, updated_at FROM system_settings WHERE key = $1`, key).
		Scan(&rec.Key, &rec.ValueJSON, &rec.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SettingRecord{}, false, nil
	}
	if err != nil {
		return SettingRecord{}, false, err
	}
	return rec, true, nil
}

func (s *PostgresStore) SetSetting(ctx context.Context, key string, valueJSON []byte) (SettingRecord, error) {
	var rec SettingRecord
	err := s.db.QueryRow(ctx, `
		INSERT INTO system_settings (key, value_json, updated_at)
		VALUES ($1, $2::jsonb, now())
		ON CONFLICT (key) DO UPDATE SET value_json = EXCLUDED.value_json, updated_at = now()
		RETURNING key, value_json, updated_at`,
		key, string(valueJSON),
	).Scan(&rec.Key, &rec.ValueJSON, &rec.UpdatedAt)
	if err != nil {
		return SettingRecord{}, err
	}
	return rec, nil
}

func (s *PostgresStore) ListSettings(ctx context.Context) (map[string]SettingRecord, error) {
	rows, err := s.db.Query(ctx, `SELECT key, value_json, updated_at FROM system_settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]SettingRecord)
	for rows.Next() {
		var rec SettingRecord
		if err := rows.Scan(&rec.Key, &rec.ValueJSON, &rec.UpdatedAt); err != nil {
			return nil, err
		}
		out[rec.Key] = rec
	}
	return out, rows.Err()
}

const botSelectCols = `id::text, user_id::text, name, avatar, avatar_color, bio, system_prompt, model_id::text, auto_memory_enabled, allow_client_tools, section_id::text, sort_order, pinned_order, is_pinned, is_default, last_message_seq, last_message_at, last_message_preview, last_read_seq, CASE WHEN bots.last_message_seq > bots.last_read_seq THEN (SELECT COUNT(*) FROM messages m WHERE m.user_id = bots.user_id AND m.bot_id = bots.id AND m.role = 'system_event' AND m.seq > bots.last_read_seq AND m.seq <= bots.last_message_seq) ELSE 0 END, last_extracted_seq, active_run_id::text, deleted_at, created_at, updated_at`

func scanBot(row pgx.Row) (Bot, error) {
	var b Bot
	err := row.Scan(
		&b.ID, &b.UserID, &b.Name, &b.Avatar, &b.AvatarColor, &b.Bio, &b.SystemPrompt, &b.ModelID,
		&b.AutoMemoryEnabled, &b.AllowClientTools, &b.SectionID, &b.SortOrder, &b.PinnedOrder, &b.IsPinned, &b.IsDefault,
		&b.LastMessageSeq, &b.LastMessageAt, &b.LastMessagePreview, &b.LastReadSeq, &b.UnreadSystemEventCount,
		&b.LastExtractedSeq, &b.ActiveRunID, &b.DeletedAt, &b.CreatedAt, &b.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Bot{}, ErrNotFound
	}
	if err != nil {
		return Bot{}, err
	}
	return b, nil
}

func (s *PostgresStore) CreateBot(ctx context.Context, b Bot) (Bot, error) {
	if b.ID == "" {
		b.ID = uuid.NewString()
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO bots (
			id, user_id, name, avatar, avatar_color, bio, system_prompt, model_id,
			auto_memory_enabled, allow_client_tools, section_id, sort_order, pinned_order, is_pinned, is_default
		)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8::uuid, $9, $10, $11::uuid, $12, $13, $14, $15)
		RETURNING `+botSelectCols,
		b.ID, b.UserID, b.Name, b.Avatar, b.AvatarColor, b.Bio, b.SystemPrompt, b.ModelID,
		b.AutoMemoryEnabled, b.AllowClientTools, b.SectionID, b.SortOrder, b.PinnedOrder, b.IsPinned, b.IsDefault,
	)
	return scanBot(row)
}

func (s *PostgresStore) EnsureDefaultBot(ctx context.Context, userID string, _ *string) (Bot, bool, error) {
	var (
		result  Bot
		created bool
	)
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		// Serialize concurrent default-bot provisioning per user_id inside the transaction
		// so outer transactions never trip unique index violations (SQLSTATE 25P02).
		if _, err := ptx.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('fairy_default_bot'), hashtext($1))`, userID); err != nil {
			return err
		}

		existing, err := scanBot(ptx.db.QueryRow(ctx, `
			SELECT `+botSelectCols+` FROM bots
			WHERE user_id = $1::uuid AND is_default = true AND deleted_at IS NULL
			LIMIT 1`, userID))
		if err == nil {
			result = existing
			created = false
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}

		// If the user already has a non-deleted bot named "Fairy" without is_default=true,
		// promote the earliest one in place to preserve customizations and prevent duplicate Fairy bots.
		promoted, promoErr := scanBot(ptx.db.QueryRow(ctx, `
			UPDATE bots
			SET is_default = true, updated_at = now()
			WHERE id = (
				SELECT id FROM bots
				WHERE user_id = $1::uuid AND deleted_at IS NULL AND is_default = false AND LOWER(BTRIM(name)) = 'fairy'
				ORDER BY created_at ASC, id ASC
				LIMIT 1
			)
			  AND user_id = $1::uuid
			  AND deleted_at IS NULL
			  AND is_default = false
			  AND NOT EXISTS (
				  SELECT 1 FROM bots d
				  WHERE d.user_id = $1::uuid AND d.is_default = true AND d.deleted_at IS NULL
			  )
			RETURNING `+botSelectCols, userID))
		if promoErr == nil {
			result = promoted
			created = true
			return nil
		}
		if !errors.Is(promoErr, ErrNotFound) {
			return promoErr
		}

		newID := uuid.NewString()
		b, err := scanBot(ptx.db.QueryRow(ctx, `
			INSERT INTO bots (
				id, user_id, name, avatar, avatar_color, bio, system_prompt, model_id,
				auto_memory_enabled, allow_client_tools, section_id, sort_order, pinned_order, is_pinned, is_default
			)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8::uuid, $9, $10, $11::uuid, $12, $13, $14, $15)
			ON CONFLICT DO NOTHING
			RETURNING `+botSelectCols,
			newID, userID, "Fairy", protocol.DefaultBotAvatarIcon, protocol.DefaultBotAvatarColor,
			"", "", nil, true, true, nil, 0, 0, true, true,
		))
		if errors.Is(err, ErrNotFound) {
			existing, getErr := scanBot(ptx.db.QueryRow(ctx, `
				SELECT `+botSelectCols+` FROM bots
				WHERE user_id = $1::uuid AND is_default = true AND deleted_at IS NULL
				LIMIT 1`, userID))
			if getErr != nil {
				return getErr
			}
			result = existing
			created = false
			return nil
		}
		if err != nil {
			return err
		}
		result = b
		created = true
		return nil
	})
	if err != nil {
		return Bot{}, false, err
	}
	return result, created, nil
}

func (s *PostgresStore) GetBotByID(ctx context.Context, userID, botID string) (Bot, error) {
	if _, err := uuid.Parse(strings.TrimSpace(botID)); err != nil {
		return Bot{}, ErrNotFound
	}
	return scanBot(s.db.QueryRow(ctx, `
		SELECT `+botSelectCols+` FROM bots
		WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL`, botID, userID))
}

func (s *PostgresStore) GetBotByIDAnyStatus(ctx context.Context, userID, botID string) (Bot, error) {
	if _, err := uuid.Parse(strings.TrimSpace(botID)); err != nil {
		return Bot{}, ErrNotFound
	}
	return scanBot(s.db.QueryRow(ctx, `
		SELECT `+botSelectCols+` FROM bots
		WHERE id = $1::uuid AND user_id = $2::uuid`, botID, userID))
}

func (s *PostgresStore) ListBots(ctx context.Context, userID, searchQuery string) ([]Bot, error) {
	q := strings.TrimSpace(searchQuery)
	var (
		rows pgx.Rows
		err  error
	)
	if q != "" {
		rows, err = s.db.Query(ctx, `
			SELECT `+botSelectCols+` FROM bots
			WHERE user_id = $1::uuid AND deleted_at IS NULL AND name ILIKE '%' || $2 || '%'
			ORDER BY is_pinned DESC,
			         CASE WHEN is_pinned THEN pinned_order ELSE sort_order END ASC,
			         created_at ASC,
			         id ASC`, userID, q)
	} else {
		rows, err = s.db.Query(ctx, `
			SELECT `+botSelectCols+` FROM bots
			WHERE user_id = $1::uuid AND deleted_at IS NULL
			ORDER BY is_pinned DESC,
			         CASE WHEN is_pinned THEN pinned_order ELSE sort_order END ASC,
			         created_at ASC,
			         id ASC`, userID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Bot
	for rows.Next() {
		b, err := scanBot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateBot(ctx context.Context, b Bot) (Bot, error) {
	if _, err := uuid.Parse(strings.TrimSpace(b.ID)); err != nil {
		return Bot{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		UPDATE bots
		SET name = $3,
		    avatar = $4,
		    avatar_color = $5,
		    bio = $6,
		    system_prompt = $7,
		    model_id = $8::uuid,
		    auto_memory_enabled = $9,
		    allow_client_tools = $10,
		    section_id = $11::uuid,
		    sort_order = $12,
		    pinned_order = $13,
		    is_pinned = $14,
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL
		RETURNING `+botSelectCols,
		b.ID, b.UserID, b.Name, b.Avatar, b.AvatarColor, b.Bio, b.SystemPrompt, b.ModelID,
		b.AutoMemoryEnabled, b.AllowClientTools, b.SectionID, b.SortOrder, b.PinnedOrder, b.IsPinned,
	)
	return scanBot(row)
}

// DeleteBotIsolated removes ONLY records scoped to (user_id, bot_id) while strictly preserving
// bot_id IS NULL global personal profile memories and global blocklist entries.
// Protected default bots (is_default = true) are strictly rejected at the store layer.
func (s *PostgresStore) DeleteBotIsolated(ctx context.Context, userID, botID string) error {
	return s.InTx(ctx, func(ctx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		var isDefault bool
		if err := ptx.db.QueryRow(ctx, `SELECT is_default FROM bots WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL FOR UPDATE`, botID, userID).Scan(&isDefault); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if isDefault {
			return ErrDefaultBotProtected
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM messages WHERE user_id = $1::uuid AND bot_id = $2::uuid`, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM topic_segments WHERE user_id = $1::uuid AND bot_id = $2::uuid`, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM memories WHERE user_id = $1::uuid AND bot_id IS NOT NULL AND bot_id = $2::uuid`, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM memory_revisions WHERE user_id = $1::uuid AND bot_id IS NOT NULL AND bot_id = $2::uuid`, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM memory_blocklist WHERE user_id = $1::uuid AND bot_id IS NOT NULL AND bot_id = $2::uuid`, userID, botID); err != nil {
			return err
		}
		// Collect all bot-scoped attachment storage keys for physical blob GC before deleting DB rows.
		if err := ptx.enqueueAndDeleteBotAttachments(ctx, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM tool_approvals WHERE user_id = $1::uuid AND bot_id = $2::uuid`, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM browser_handoffs WHERE user_id = $1::uuid AND bot_id = $2::uuid`, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM bot_connector_overrides WHERE user_id = $1::uuid AND bot_id = $2::uuid`, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM mcp_servers WHERE owner_user_id = $1::uuid AND bot_id = $2::uuid AND scope = 'bot'`, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM skills WHERE owner_user_id = $1::uuid AND bot_id = $2::uuid AND scope = 'bot'`, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM schedule_runs WHERE user_id = $1::uuid AND bot_id = $2::uuid`, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM schedules WHERE user_id = $1::uuid AND bot_id = $2::uuid`, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM email_automation_runs WHERE user_id = $1::uuid AND bot_id = $2::uuid`, userID, botID); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM email_automations WHERE user_id = $1::uuid AND bot_id = $2::uuid`, userID, botID); err != nil {
			return err
		}
		tag, err := ptx.db.Exec(ctx, `UPDATE bots SET deleted_at = now(), updated_at = now() WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL AND is_default = false`, botID, userID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *PostgresStore) MarkBotRead(ctx context.Context, userID, botID string, lastReadSeq int64) (Bot, error) {
	if _, err := uuid.Parse(strings.TrimSpace(botID)); err != nil {
		return Bot{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		UPDATE bots
		SET last_read_seq = GREATEST(last_read_seq, CASE WHEN $3 = 0 THEN last_message_seq ELSE LEAST(last_message_seq, $3) END),
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL
		RETURNING `+botSelectCols,
		botID, userID, lastReadSeq,
	)
	return scanBot(row)
}

const botSectionSelectCols = `id::text, user_id::text, name, sort_order, created_at, updated_at`

func scanBotSection(row pgx.Row) (BotSection, error) {
	var sec BotSection
	err := row.Scan(&sec.ID, &sec.UserID, &sec.Name, &sec.SortOrder, &sec.CreatedAt, &sec.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return BotSection{}, ErrNotFound
	}
	if err != nil {
		return BotSection{}, err
	}
	return sec, nil
}

func (s *PostgresStore) CreateBotSection(ctx context.Context, sec BotSection) (BotSection, error) {
	if sec.ID == "" {
		sec.ID = uuid.NewString()
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO bot_sections (id, user_id, name, sort_order)
		VALUES ($1::uuid, $2::uuid, $3, $4)
		RETURNING `+botSectionSelectCols,
		sec.ID, sec.UserID, sec.Name, sec.SortOrder,
	)
	return scanBotSection(row)
}

func (s *PostgresStore) GetBotSectionByID(ctx context.Context, userID, sectionID string) (BotSection, error) {
	if _, err := uuid.Parse(strings.TrimSpace(sectionID)); err != nil {
		return BotSection{}, ErrNotFound
	}
	return scanBotSection(s.db.QueryRow(ctx, `
		SELECT `+botSectionSelectCols+` FROM bot_sections
		WHERE id = $1::uuid AND user_id = $2::uuid`, sectionID, userID))
}

func (s *PostgresStore) ListBotSections(ctx context.Context, userID string) ([]BotSection, error) {
	rows, err := s.db.Query(ctx, `
		SELECT `+botSectionSelectCols+` FROM bot_sections
		WHERE user_id = $1::uuid
		ORDER BY sort_order ASC, created_at ASC, id ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BotSection
	for rows.Next() {
		sec, err := scanBotSection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sec)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateBotSection(ctx context.Context, sec BotSection) (BotSection, error) {
	if _, err := uuid.Parse(strings.TrimSpace(sec.ID)); err != nil {
		return BotSection{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		UPDATE bot_sections
		SET name = $3,
		    sort_order = $4,
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid
		RETURNING `+botSectionSelectCols,
		sec.ID, sec.UserID, sec.Name, sec.SortOrder,
	)
	return scanBotSection(row)
}

// DeleteBotSection atomically ungroups all bots belonging to the section and deletes the section row.
// Hard invariant: bots are NEVER deleted when a section is deleted (backed by DB ON DELETE SET NULL as well).
func (s *PostgresStore) DeleteBotSection(ctx context.Context, userID, sectionID string) ([]Bot, error) {
	if _, err := uuid.Parse(strings.TrimSpace(sectionID)); err != nil {
		return nil, ErrNotFound
	}
	var updatedBots []Bot
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		var exists bool
		if err := ptx.db.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM bot_sections WHERE id = $1::uuid AND user_id = $2::uuid)`,
			sectionID, userID,
		).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}

		var maxUngrouped int
		if err := ptx.db.QueryRow(ctx, `
			SELECT COALESCE(MAX(sort_order), -1) FROM bots
			WHERE user_id = $1::uuid AND section_id IS NULL AND is_pinned = false AND deleted_at IS NULL`,
			userID,
		).Scan(&maxUngrouped); err != nil {
			return err
		}

		rows, err := ptx.db.Query(ctx, `
			SELECT `+botSelectCols+` FROM bots
			WHERE user_id = $1::uuid AND section_id = $2::uuid AND deleted_at IS NULL
			ORDER BY sort_order ASC, created_at ASC, id ASC
			FOR UPDATE`, userID, sectionID)
		if err != nil {
			return err
		}
		var affected []Bot
		for rows.Next() {
			b, scanErr := scanBot(rows)
			if scanErr != nil {
				rows.Close()
				return scanErr
			}
			affected = append(affected, b)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		updatedBots = make([]Bot, 0, len(affected))
		for _, b := range affected {
			nextSort := b.SortOrder
			if !b.IsPinned {
				maxUngrouped++
				nextSort = maxUngrouped
			}
			upd, upErr := scanBot(ptx.db.QueryRow(ctx, `
				UPDATE bots
				SET section_id = NULL,
				    sort_order = $3,
				    updated_at = now()
				WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL
				RETURNING `+botSelectCols,
				b.ID, userID, nextSort,
			))
			if upErr != nil {
				return upErr
			}
			updatedBots = append(updatedBots, upd)
		}

		tag, err := ptx.db.Exec(ctx, `DELETE FROM bot_sections WHERE id = $1::uuid AND user_id = $2::uuid`, sectionID, userID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updatedBots, nil
}

func (s *PostgresStore) InsertUsageEntry(ctx context.Context, e UsageEntry) (UsageEntry, error) {
	if e.ID == "" {
		e.ID = uuid.NewString()
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	var callType string
	err := s.db.QueryRow(ctx, `
		INSERT INTO usage_ledger (
			id, user_id, bot_id, message_id, job_id, call_type,
			model_id, provider, model_name,
			input_tokens, cache_write_tokens, cache_read_tokens, output_tokens,
			cost_usd_micros, created_at
		)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::uuid, $6, $7::uuid, $8, $9, $10, $11, $12, $13, $14, $15)
		RETURNING id::text, user_id::text, bot_id::text, message_id::text, job_id::text, call_type,
		          model_id::text, provider, model_name,
		          input_tokens, cache_write_tokens, cache_read_tokens, output_tokens,
		          cost_usd_micros, created_at`,
		e.ID, e.UserID, e.BotID, e.MessageID, e.JobID, string(e.CallType),
		e.ModelID, e.Provider, e.ModelName,
		e.InputTokens, e.CacheWriteTokens, e.CacheReadTokens, e.OutputTokens,
		e.CostUSDMicros, e.CreatedAt,
	).Scan(
		&e.ID, &e.UserID, &e.BotID, &e.MessageID, &e.JobID, &callType,
		&e.ModelID, &e.Provider, &e.ModelName,
		&e.InputTokens, &e.CacheWriteTokens, &e.CacheReadTokens, &e.OutputTokens,
		&e.CostUSDMicros, &e.CreatedAt,
	)
	if err != nil {
		return UsageEntry{}, err
	}
	e.CallType = protocol.UsageCallType(callType)
	return e, nil
}

func (s *PostgresStore) ListUsageEntries(ctx context.Context, filter UsageQueryFilter) ([]UsageEntry, error) {
	var (
		clauses []string
		args    []any
		idx     = 1
	)
	if filter.UserID != nil {
		clauses = append(clauses, fmt.Sprintf("user_id = $%d::uuid", idx))
		args = append(args, *filter.UserID)
		idx++
	}
	if filter.BotID != nil {
		clauses = append(clauses, fmt.Sprintf("bot_id = $%d::uuid", idx))
		args = append(args, *filter.BotID)
		idx++
	}
	if filter.ModelID != nil {
		clauses = append(clauses, fmt.Sprintf("model_id = $%d::uuid", idx))
		args = append(args, *filter.ModelID)
		idx++
	}
	if len(filter.CallTypes) > 0 {
		types := make([]string, len(filter.CallTypes))
		for i, ct := range filter.CallTypes {
			types[i] = string(ct)
		}
		clauses = append(clauses, fmt.Sprintf("call_type = ANY($%d::text[])", idx))
		args = append(args, types)
		idx++
	}
	if filter.From != nil {
		clauses = append(clauses, fmt.Sprintf("created_at >= $%d", idx))
		args = append(args, filter.From.UTC())
		idx++
	}
	if filter.To != nil {
		clauses = append(clauses, fmt.Sprintf("created_at < $%d", idx))
		args = append(args, filter.To.UTC())
		idx++
	}

	q := `SELECT id::text, user_id::text, bot_id::text, message_id::text, job_id::text, call_type,
	             model_id::text, provider, model_name,
	             input_tokens, cache_write_tokens, cache_read_tokens, output_tokens,
	             cost_usd_micros, created_at
	      FROM usage_ledger`
	if len(clauses) > 0 {
		q += " WHERE " + strings.Join(clauses, " AND ")
	}
	q += " ORDER BY created_at DESC"

	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []UsageEntry
	for rows.Next() {
		var e UsageEntry
		var callType string
		if err := rows.Scan(
			&e.ID, &e.UserID, &e.BotID, &e.MessageID, &e.JobID, &callType,
			&e.ModelID, &e.Provider, &e.ModelName,
			&e.InputTokens, &e.CacheWriteTokens, &e.CacheReadTokens, &e.OutputTokens,
			&e.CostUSDMicros, &e.CreatedAt,
		); err != nil {
			return nil, err
		}
		e.CallType = protocol.UsageCallType(callType)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *PostgresStore) AppendSyncEvent(ctx context.Context, evt SyncEvent) (int64, error) {
	payload := evt.Payload
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	var seq int64
	err := s.db.QueryRow(ctx, `
		INSERT INTO sync_events (user_id, entity_type, entity_id, op, payload)
		VALUES ($1::uuid, $2, $3::uuid, $4, $5::jsonb)
		RETURNING change_seq`,
		evt.UserID, string(evt.EntityType), evt.EntityID, string(evt.Op), string(payload),
	).Scan(&seq)
	return seq, err
}
