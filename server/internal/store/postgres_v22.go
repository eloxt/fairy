package store

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/eloxt/fairy/shared/protocol"
)

const oauthConnectorAppCols = `id::text, name, description, icon, color, icon_updated_at, mcp_endpoint_url, allow_private_ip, config_mode,
	manual_client_id, manual_client_secret_enc, manual_auth_endpoint, manual_token_endpoint, manual_scopes,
	dcr_client_id, dcr_client_secret_enc, dcr_client_auth_method, dcr_redirect_uri, dcr_registered_at, dcr_secret_expires_at,
	resolved_resource_url, resolved_issuer, resolved_auth_endpoint, resolved_token_endpoint, resolved_registration_endpoint, resolved_scopes, resolved_auth_methods, metadata_refreshed_at,
	force_read_only, is_enabled, sort_order, last_test_status, last_test_error, last_tested_at,
	created_by::text, updated_by::text, created_at, updated_at`

func scanOAuthConnectorApp(row pgx.Row) (OAuthConnectorApp, error) {
	var a OAuthConnectorApp
	err := row.Scan(
		&a.ID, &a.Name, &a.Description, &a.Icon, &a.Color, &a.IconUpdatedAt, &a.MCPEndpointURL, &a.AllowPrivateIP, &a.ConfigMode,
		&a.ManualClientID, &a.ManualClientSecretEnc, &a.ManualAuthEndpoint, &a.ManualTokenEndpoint, &a.ManualScopes,
		&a.DCRClientID, &a.DCRClientSecretEnc, &a.DCRClientAuthMethod, &a.DCRRedirectURI, &a.DCRRegisteredAt, &a.DCRSecretExpiresAt,
		&a.ResolvedResourceURL, &a.ResolvedIssuer, &a.ResolvedAuthEndpoint, &a.ResolvedTokenEndpoint, &a.ResolvedRegistrationEndpoint, &a.ResolvedScopes, &a.ResolvedAuthMethods, &a.MetadataRefreshedAt,
		&a.ForceReadOnly, &a.IsEnabled, &a.SortOrder, &a.LastTestStatus, &a.LastTestError, &a.LastTestedAt,
		&a.CreatedBy, &a.UpdatedBy, &a.CreatedAt, &a.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return OAuthConnectorApp{}, ErrNotFound
	}
	if err != nil {
		return OAuthConnectorApp{}, err
	}
	return a, nil
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func (s *PostgresStore) CreateOAuthConnectorApp(ctx context.Context, app OAuthConnectorApp) (OAuthConnectorApp, error) {
	if strings.TrimSpace(app.ID) == "" {
		app.ID = uuid.NewString()
	}
	if strings.TrimSpace(app.Icon) == "" {
		app.Icon = protocol.DefaultSceneIcon
	}
	if strings.TrimSpace(app.Color) == "" {
		app.Color = protocol.DefaultBotAvatarColor
	}
	if strings.TrimSpace(app.ConfigMode) == "" {
		app.ConfigMode = protocol.OAuthConfigModeAuto
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO oauth_connector_apps (
			id, name, description, icon, color, mcp_endpoint_url, allow_private_ip, config_mode,
			manual_client_id, manual_client_secret_enc, manual_auth_endpoint, manual_token_endpoint, manual_scopes,
			dcr_client_id, dcr_client_secret_enc, dcr_client_auth_method, dcr_redirect_uri, dcr_registered_at, dcr_secret_expires_at,
			resolved_resource_url, resolved_issuer, resolved_auth_endpoint, resolved_token_endpoint, resolved_registration_endpoint, resolved_scopes, resolved_auth_methods, metadata_refreshed_at,
			force_read_only, is_enabled, sort_order, last_test_status, last_test_error, last_tested_at,
			created_by, updated_by
		)
		VALUES (
			$1::uuid, $2, $3, $4, $5, $6, $7, $8,
			$9, $10, $11, $12, $13,
			$14, $15, $16, $17, $18, $19,
			$20, $21, $22, $23, $24, $25, $26, $27,
			$28, $29, $30, $31, $32, $33,
			$34::uuid, $35::uuid
		)
		RETURNING `+oauthConnectorAppCols,
		app.ID, app.Name, app.Description, app.Icon, app.Color, app.MCPEndpointURL, app.AllowPrivateIP, app.ConfigMode,
		app.ManualClientID, app.ManualClientSecretEnc, app.ManualAuthEndpoint, app.ManualTokenEndpoint, nonNilStrings(app.ManualScopes),
		app.DCRClientID, app.DCRClientSecretEnc, app.DCRClientAuthMethod, app.DCRRedirectURI, app.DCRRegisteredAt, app.DCRSecretExpiresAt,
		app.ResolvedResourceURL, app.ResolvedIssuer, app.ResolvedAuthEndpoint, app.ResolvedTokenEndpoint, app.ResolvedRegistrationEndpoint, nonNilStrings(app.ResolvedScopes), nonNilStrings(app.ResolvedAuthMethods), app.MetadataRefreshedAt,
		app.ForceReadOnly, app.IsEnabled, app.SortOrder, app.LastTestStatus, app.LastTestError, app.LastTestedAt,
		app.CreatedBy, app.UpdatedBy,
	)
	return scanOAuthConnectorApp(row)
}

func (s *PostgresStore) GetOAuthConnectorAppByID(ctx context.Context, appID string) (OAuthConnectorApp, error) {
	if _, err := uuid.Parse(strings.TrimSpace(appID)); err != nil {
		return OAuthConnectorApp{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `SELECT `+oauthConnectorAppCols+` FROM oauth_connector_apps WHERE id = $1::uuid`, appID)
	return scanOAuthConnectorApp(row)
}

func (s *PostgresStore) ListOAuthConnectorApps(ctx context.Context, enabledOnly bool) ([]OAuthConnectorApp, error) {
	query := `SELECT ` + oauthConnectorAppCols + ` FROM oauth_connector_apps`
	if enabledOnly {
		query += ` WHERE is_enabled = TRUE`
	}
	query += ` ORDER BY sort_order ASC, created_at ASC, id ASC`
	rows, err := s.db.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]OAuthConnectorApp, 0)
	for rows.Next() {
		a, err := scanOAuthConnectorApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateOAuthConnectorApp(ctx context.Context, app OAuthConnectorApp) (OAuthConnectorApp, error) {
	if _, err := uuid.Parse(strings.TrimSpace(app.ID)); err != nil {
		return OAuthConnectorApp{}, ErrNotFound
	}
	if strings.TrimSpace(app.Icon) == "" {
		app.Icon = protocol.DefaultSceneIcon
	}
	if strings.TrimSpace(app.Color) == "" {
		app.Color = protocol.DefaultBotAvatarColor
	}
	if strings.TrimSpace(app.ConfigMode) == "" {
		app.ConfigMode = protocol.OAuthConfigModeAuto
	}
	row := s.db.QueryRow(ctx, `
		UPDATE oauth_connector_apps
		SET name = $2,
		    description = $3,
		    icon = $4,
		    color = $5,
		    mcp_endpoint_url = $6,
		    allow_private_ip = $7,
		    config_mode = $8,
		    manual_client_id = $9,
		    manual_client_secret_enc = $10,
		    manual_auth_endpoint = $11,
		    manual_token_endpoint = $12,
		    manual_scopes = $13,
		    dcr_client_id = $14,
		    dcr_client_secret_enc = $15,
		    dcr_client_auth_method = $16,
		    dcr_redirect_uri = $17,
		    dcr_registered_at = $18,
		    dcr_secret_expires_at = $19,
		    resolved_resource_url = $20,
		    resolved_issuer = $21,
		    resolved_auth_endpoint = $22,
		    resolved_token_endpoint = $23,
		    resolved_registration_endpoint = $24,
		    resolved_scopes = $25,
		    resolved_auth_methods = $26,
		    metadata_refreshed_at = $27,
		    force_read_only = $28,
		    is_enabled = $29,
		    sort_order = $30,
		    last_test_status = $31,
		    last_test_error = $32,
		    last_tested_at = $33,
		    updated_by = $34::uuid,
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING `+oauthConnectorAppCols,
		app.ID, app.Name, app.Description, app.Icon, app.Color, app.MCPEndpointURL, app.AllowPrivateIP, app.ConfigMode,
		app.ManualClientID, app.ManualClientSecretEnc, app.ManualAuthEndpoint, app.ManualTokenEndpoint, nonNilStrings(app.ManualScopes),
		app.DCRClientID, app.DCRClientSecretEnc, app.DCRClientAuthMethod, app.DCRRedirectURI, app.DCRRegisteredAt, app.DCRSecretExpiresAt,
		app.ResolvedResourceURL, app.ResolvedIssuer, app.ResolvedAuthEndpoint, app.ResolvedTokenEndpoint, app.ResolvedRegistrationEndpoint, nonNilStrings(app.ResolvedScopes), nonNilStrings(app.ResolvedAuthMethods), app.MetadataRefreshedAt,
		app.ForceReadOnly, app.IsEnabled, app.SortOrder, app.LastTestStatus, app.LastTestError, app.LastTestedAt,
		app.UpdatedBy,
	)
	return scanOAuthConnectorApp(row)
}

func (s *PostgresStore) UpdateOAuthConnectorAppDiscovery(ctx context.Context, appID string, disc OAuthConnectorAppDiscovery) (OAuthConnectorApp, error) {
	if _, err := uuid.Parse(strings.TrimSpace(appID)); err != nil {
		return OAuthConnectorApp{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		UPDATE oauth_connector_apps
		SET resolved_resource_url = $2,
		    resolved_issuer = $3,
		    resolved_auth_endpoint = $4,
		    resolved_token_endpoint = $5,
		    resolved_registration_endpoint = $6,
		    resolved_scopes = $7,
		    resolved_auth_methods = $8,
		    metadata_refreshed_at = COALESCE($9, metadata_refreshed_at),
		    last_test_status = COALESCE($10, last_test_status),
		    last_test_error = COALESCE($11, last_test_error),
		    last_tested_at = COALESCE($12, last_tested_at),
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING `+oauthConnectorAppCols,
		appID,
		disc.ResolvedResourceURL,
		disc.ResolvedIssuer,
		disc.ResolvedAuthEndpoint,
		disc.ResolvedTokenEndpoint,
		disc.ResolvedRegistrationEndpoint,
		nonNilStrings(disc.ResolvedScopes),
		nonNilStrings(disc.ResolvedAuthMethods),
		disc.MetadataRefreshedAt,
		disc.LastTestStatus,
		disc.LastTestError,
		disc.LastTestedAt,
	)
	return scanOAuthConnectorApp(row)
}

func (s *PostgresStore) UpdateOAuthConnectorAppDCR(ctx context.Context, appID string, dcr OAuthConnectorAppDCR) (OAuthConnectorApp, error) {
	if _, err := uuid.Parse(strings.TrimSpace(appID)); err != nil {
		return OAuthConnectorApp{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		UPDATE oauth_connector_apps
		SET dcr_client_id = $2,
		    dcr_client_secret_enc = $3,
		    dcr_client_auth_method = $4,
		    dcr_redirect_uri = $5,
		    dcr_registered_at = $6,
		    dcr_secret_expires_at = $7,
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING `+oauthConnectorAppCols,
		appID,
		dcr.DCRClientID,
		dcr.DCRClientSecretEnc,
		dcr.DCRClientAuthMethod,
		dcr.DCRRedirectURI,
		dcr.DCRRegisteredAt,
		dcr.DCRSecretExpiresAt,
	)
	return scanOAuthConnectorApp(row)
}

func (s *PostgresStore) DeleteOAuthConnectorApp(ctx context.Context, appID string) ([]string, error) {
	if _, err := uuid.Parse(strings.TrimSpace(appID)); err != nil {
		return nil, ErrNotFound
	}
	affectedMap := make(map[string]struct{})
	connUsers, err := s.ListUserIDsByOAuthApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	for _, uid := range connUsers {
		affectedMap[uid] = struct{}{}
	}
	tag, err := s.db.Exec(ctx, `DELETE FROM oauth_connector_apps WHERE id = $1::uuid`, appID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	rows, err := s.db.Query(ctx, `
		DELETE FROM bot_connector_overrides
		WHERE source_key = $1
		RETURNING user_id::text`,
		protocol.OAuthAppSourceKey(appID),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid string
		if scanErr := rows.Scan(&uid); scanErr != nil {
			return nil, scanErr
		}
		if uid != "" {
			affectedMap[uid] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	affected := make([]string, 0, len(affectedMap))
	for uid := range affectedMap {
		affected = append(affected, uid)
	}
	sort.Strings(affected)
	return affected, nil
}

func (s *PostgresStore) UpsertOAuthConnectorAppIcon(ctx context.Context, icon OAuthConnectorAppIcon) (OAuthConnectorApp, OAuthConnectorAppIcon, error) {
	appID := strings.TrimSpace(icon.AppID)
	if _, err := uuid.Parse(appID); err != nil {
		return OAuthConnectorApp{}, OAuthConnectorAppIcon{}, ErrNotFound
	}
	now := icon.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var (
		updatedApp OAuthConnectorApp
		savedIcon  OAuthConnectorAppIcon
	)
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		var uErr error
		updatedApp, uErr = scanOAuthConnectorApp(ptx.db.QueryRow(ctx, `
			UPDATE oauth_connector_apps
			SET icon_updated_at = $2,
			    updated_at = now()
			WHERE id = $1::uuid
			RETURNING `+oauthConnectorAppCols,
			appID, now,
		))
		if uErr != nil {
			return uErr
		}
		return ptx.db.QueryRow(ctx, `
			INSERT INTO oauth_connector_app_icons (app_id, content_type, data, etag, updated_at)
			VALUES ($1::uuid, $2, $3, $4, $5)
			ON CONFLICT (app_id) DO UPDATE
			    SET content_type = EXCLUDED.content_type,
			        data = EXCLUDED.data,
			        etag = EXCLUDED.etag,
			        updated_at = EXCLUDED.updated_at
			RETURNING app_id::text, content_type, data, etag, updated_at`,
			appID, icon.ContentType, icon.Data, icon.ETag, now,
		).Scan(&savedIcon.AppID, &savedIcon.ContentType, &savedIcon.Data, &savedIcon.ETag, &savedIcon.UpdatedAt)
	})
	if err != nil {
		return OAuthConnectorApp{}, OAuthConnectorAppIcon{}, err
	}
	return updatedApp, savedIcon, nil
}

func (s *PostgresStore) GetOAuthConnectorAppIcon(ctx context.Context, appID string) (OAuthConnectorAppIcon, error) {
	appID = strings.TrimSpace(appID)
	if _, err := uuid.Parse(appID); err != nil {
		return OAuthConnectorAppIcon{}, ErrNotFound
	}
	var icon OAuthConnectorAppIcon
	err := s.db.QueryRow(ctx, `
		SELECT app_id::text, content_type, data, etag, updated_at
		FROM oauth_connector_app_icons
		WHERE app_id = $1::uuid`, appID,
	).Scan(&icon.AppID, &icon.ContentType, &icon.Data, &icon.ETag, &icon.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return OAuthConnectorAppIcon{}, ErrNotFound
	}
	if err != nil {
		return OAuthConnectorAppIcon{}, err
	}
	return icon, nil
}

func (s *PostgresStore) DeleteOAuthConnectorAppIcon(ctx context.Context, appID string) (OAuthConnectorApp, error) {
	appID = strings.TrimSpace(appID)
	if _, err := uuid.Parse(appID); err != nil {
		return OAuthConnectorApp{}, ErrNotFound
	}
	var updatedApp OAuthConnectorApp
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		if _, err := ptx.db.Exec(ctx, `DELETE FROM oauth_connector_app_icons WHERE app_id = $1::uuid`, appID); err != nil {
			return err
		}
		var uErr error
		updatedApp, uErr = scanOAuthConnectorApp(ptx.db.QueryRow(ctx, `
			UPDATE oauth_connector_apps
			SET icon_updated_at = NULL,
			    updated_at = now()
			WHERE id = $1::uuid
			RETURNING `+oauthConnectorAppCols,
			appID,
		))
		return uErr
	})
	if err != nil {
		return OAuthConnectorApp{}, err
	}
	return updatedApp, nil
}

func (s *PostgresStore) CountUserOAuthConnectionsByApp(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.Query(ctx, `
		SELECT app_id::text, COUNT(*)::int
		FROM user_oauth_connections
		WHERE status = 'connected'
		GROUP BY app_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int)
	for rows.Next() {
		var appID string
		var cnt int
		if err := rows.Scan(&appID, &cnt); err != nil {
			return nil, err
		}
		counts[appID] = cnt
	}
	return counts, rows.Err()
}

func (s *PostgresStore) ListUserIDsByOAuthApp(ctx context.Context, appID string) ([]string, error) {
	if _, err := uuid.Parse(strings.TrimSpace(appID)); err != nil {
		return []string{}, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT user_id::text
		FROM user_oauth_connections
		WHERE app_id = $1::uuid
		ORDER BY user_id::text ASC`,
		appID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		out = append(out, uid)
	}
	return out, rows.Err()
}

const oauthStateCols = `state_hash, user_id::text, app_id::text, redirect_uri, resource_url, expected_issuer, token_endpoint, client_id, client_secret_enc, client_auth_method, code_verifier_enc, nonce, scopes, client_platform, mobile_redirect_uri, expires_at, consumed_at, created_at`

func scanOAuthState(row pgx.Row) (OAuthState, error) {
	var st OAuthState
	err := row.Scan(
		&st.StateHash, &st.UserID, &st.AppID, &st.RedirectURI, &st.ResourceURL, &st.ExpectedIssuer,
		&st.TokenEndpoint, &st.ClientID, &st.ClientSecretEnc, &st.ClientAuthMethod,
		&st.CodeVerifierEnc, &st.Nonce, &st.Scopes, &st.ClientPlatform, &st.MobileRedirectURI, &st.ExpiresAt, &st.ConsumedAt, &st.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return OAuthState{}, ErrNotFound
	}
	if err != nil {
		return OAuthState{}, err
	}
	return st, nil
}

func (s *PostgresStore) CreateOAuthState(ctx context.Context, st OAuthState) (OAuthState, error) {
	row := s.db.QueryRow(ctx, `
		INSERT INTO oauth_states (
			state_hash, user_id, app_id, redirect_uri, resource_url, expected_issuer,
			token_endpoint, client_id, client_secret_enc, client_auth_method,
			code_verifier_enc, nonce, scopes, client_platform, mobile_redirect_uri, expires_at
		)
		VALUES (
			$1, $2::uuid, $3::uuid, $4, $5, $6,
			$7, $8, $9, $10,
			$11, $12, $13, $14, $15, $16
		)
		RETURNING `+oauthStateCols,
		st.StateHash, st.UserID, st.AppID, st.RedirectURI, st.ResourceURL, st.ExpectedIssuer,
		st.TokenEndpoint, st.ClientID, st.ClientSecretEnc, st.ClientAuthMethod,
		st.CodeVerifierEnc, st.Nonce, nonNilStrings(st.Scopes), st.ClientPlatform, st.MobileRedirectURI, st.ExpiresAt.UTC(),
	)
	return scanOAuthState(row)
}

func (s *PostgresStore) ConsumeOAuthState(ctx context.Context, stateHash string, now time.Time) (OAuthState, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	row := s.db.QueryRow(ctx, `
		UPDATE oauth_states
		SET consumed_at = $2
		WHERE state_hash = $1 AND consumed_at IS NULL AND expires_at > $2
		RETURNING `+oauthStateCols,
		stateHash, now,
	)
	return scanOAuthState(row)
}

func (s *PostgresStore) DeleteExpiredOAuthStates(ctx context.Context, now time.Time) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	tag, err := s.db.Exec(ctx, `DELETE FROM oauth_states WHERE expires_at <= $1`, now)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

const userOAuthConnCols = `id::text, user_id::text, app_id::text, status, account_label, access_token_enc, refresh_token_enc, token_type, scopes, token_expires_at, discovered_tools_json, tool_count, tools_truncated, last_synced_at, last_error, created_at, updated_at`

func scanUserOAuthConn(row pgx.Row) (UserOAuthConnection, error) {
	var (
		c        UserOAuthConnection
		status   string
		toolsRaw []byte
	)
	err := row.Scan(
		&c.ID, &c.UserID, &c.AppID, &status, &c.AccountLabel,
		&c.AccessTokenEnc, &c.RefreshTokenEnc, &c.TokenType, &c.Scopes, &c.TokenExpiresAt,
		&toolsRaw, &c.ToolCount, &c.ToolsTruncated, &c.LastSyncedAt, &c.LastError,
		&c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserOAuthConnection{}, ErrNotFound
	}
	if err != nil {
		return UserOAuthConnection{}, err
	}
	c.Status = protocol.OAuthConnectionStatus(status)
	if len(toolsRaw) > 0 && string(toolsRaw) != "null" {
		_ = json.Unmarshal(toolsRaw, &c.DiscoveredTools)
	}
	return c, nil
}

func (s *PostgresStore) UpsertUserOAuthConnection(ctx context.Context, conn UserOAuthConnection) (UserOAuthConnection, error) {
	if conn.ID == "" {
		conn.ID = uuid.NewString()
	}
	if conn.Status == "" {
		conn.Status = protocol.OAuthStatusConnected
	}
	if strings.TrimSpace(conn.TokenType) == "" {
		conn.TokenType = "Bearer"
	}
	toolsJSON, _ := json.Marshal(conn.DiscoveredTools)
	if len(conn.DiscoveredTools) == 0 {
		toolsJSON = []byte("[]")
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO user_oauth_connections (
			id, user_id, app_id, status, account_label,
			access_token_enc, refresh_token_enc, token_type, scopes, token_expires_at,
			discovered_tools_json, tool_count, tools_truncated, last_synced_at, last_error, updated_at
		)
		VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4, $5,
			$6, $7, $8, $9, $10,
			$11::jsonb, $12, $13, $14, $15, now()
		)
		ON CONFLICT (user_id, app_id) DO UPDATE
		SET status = EXCLUDED.status,
		    account_label = EXCLUDED.account_label,
		    access_token_enc = EXCLUDED.access_token_enc,
		    refresh_token_enc = EXCLUDED.refresh_token_enc,
		    token_type = EXCLUDED.token_type,
		    scopes = EXCLUDED.scopes,
		    token_expires_at = EXCLUDED.token_expires_at,
		    last_error = EXCLUDED.last_error,
		    updated_at = now()
		RETURNING `+userOAuthConnCols,
		conn.ID, conn.UserID, conn.AppID, string(conn.Status), conn.AccountLabel,
		conn.AccessTokenEnc, conn.RefreshTokenEnc, conn.TokenType, nonNilStrings(conn.Scopes), conn.TokenExpiresAt,
		string(toolsJSON), conn.ToolCount, conn.ToolsTruncated, conn.LastSyncedAt, conn.LastError,
	)
	return scanUserOAuthConn(row)
}

func (s *PostgresStore) GetUserOAuthConnection(ctx context.Context, userID, appID string) (UserOAuthConnection, error) {
	if _, err := uuid.Parse(strings.TrimSpace(appID)); err != nil {
		return UserOAuthConnection{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		SELECT `+userOAuthConnCols+`
		FROM user_oauth_connections
		WHERE user_id = $1::uuid AND app_id = $2::uuid`,
		userID, appID,
	)
	return scanUserOAuthConn(row)
}

func (s *PostgresStore) ListUserOAuthConnections(ctx context.Context, userID string) ([]UserOAuthConnection, error) {
	rows, err := s.db.Query(ctx, `
		SELECT `+userOAuthConnCols+`
		FROM user_oauth_connections
		WHERE user_id = $1::uuid
		ORDER BY updated_at DESC, app_id ASC`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserOAuthConnection, 0)
	for rows.Next() {
		c, err := scanUserOAuthConn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateUserOAuthConnectionStatus(ctx context.Context, userID, appID string, status protocol.OAuthConnectionStatus, lastError string) (UserOAuthConnection, error) {
	if _, err := uuid.Parse(strings.TrimSpace(appID)); err != nil {
		return UserOAuthConnection{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		UPDATE user_oauth_connections
		SET status = $3, last_error = $4, updated_at = now()
		WHERE user_id = $1::uuid AND app_id = $2::uuid
		RETURNING `+userOAuthConnCols,
		userID, appID, string(status), lastError,
	)
	return scanUserOAuthConn(row)
}

func (s *PostgresStore) UpdateUserOAuthConnectionTools(ctx context.Context, userID, appID string, tools []protocol.MCPToolMeta, truncated bool, syncedAt time.Time, lastError string) (UserOAuthConnection, error) {
	if _, err := uuid.Parse(strings.TrimSpace(appID)); err != nil {
		return UserOAuthConnection{}, ErrNotFound
	}
	if syncedAt.IsZero() {
		syncedAt = time.Now().UTC()
	} else {
		syncedAt = syncedAt.UTC()
	}
	toolsJSON, _ := json.Marshal(tools)
	if len(tools) == 0 {
		toolsJSON = []byte("[]")
	}
	row := s.db.QueryRow(ctx, `
		UPDATE user_oauth_connections
		SET discovered_tools_json = $3::jsonb,
		    tool_count = $4,
		    tools_truncated = $5,
		    last_synced_at = $6,
		    last_error = $7,
		    updated_at = now()
		WHERE user_id = $1::uuid AND app_id = $2::uuid
		RETURNING `+userOAuthConnCols,
		userID, appID, string(toolsJSON), len(tools), truncated, syncedAt, lastError,
	)
	return scanUserOAuthConn(row)
}

func (s *PostgresStore) DeleteUserOAuthConnection(ctx context.Context, userID, appID string) error {
	if _, err := uuid.Parse(strings.TrimSpace(appID)); err != nil {
		return ErrNotFound
	}
	tag, err := s.db.Exec(ctx, `
		DELETE FROM user_oauth_connections
		WHERE user_id = $1::uuid AND app_id = $2::uuid`,
		userID, appID,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := s.db.Exec(ctx, `
		DELETE FROM bot_connector_overrides
		WHERE user_id = $1::uuid AND source_key = $2`,
		userID, protocol.OAuthAppSourceKey(appID),
	); err != nil {
		return err
	}
	return nil
}

const mcpServerCols = `id::text, scope, owner_user_id::text, bot_id::text, name, description, endpoint_url, transport, allow_private_ip, auth_type, auth_header_name, auth_secret_enc, force_read_only, is_enabled, discovered_tools_json, tool_count, last_synced_at, last_error, created_at, updated_at`

func scanMCPServer(row pgx.Row) (MCPServer, error) {
	var (
		srv       MCPServer
		scope     string
		transport string
		authType  string
		toolsRaw  []byte
	)
	err := row.Scan(
		&srv.ID, &scope, &srv.OwnerUserID, &srv.BotID, &srv.Name, &srv.Description, &srv.EndpointURL,
		&transport, &srv.AllowPrivateIP, &authType, &srv.AuthHeaderName, &srv.AuthSecretEnc,
		&srv.ForceReadOnly, &srv.IsEnabled, &toolsRaw, &srv.ToolCount,
		&srv.LastSyncedAt, &srv.LastError, &srv.CreatedAt, &srv.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return MCPServer{}, ErrNotFound
	}
	if err != nil {
		return MCPServer{}, err
	}
	srv.Scope = protocol.MCPScope(scope)
	srv.Transport = protocol.MCPTransport(transport)
	srv.AuthType = protocol.MCPAuthType(authType)
	if len(toolsRaw) > 0 && string(toolsRaw) != "null" {
		_ = json.Unmarshal(toolsRaw, &srv.DiscoveredTools)
	}
	return srv, nil
}

func (s *PostgresStore) CreateMCPServer(ctx context.Context, srv MCPServer) (MCPServer, error) {
	if srv.ID == "" {
		srv.ID = uuid.NewString()
	}
	if srv.Scope == protocol.MCPScopeUser || srv.Scope == protocol.MCPScopeBot {
		srv.ForceReadOnly = false
	}
	if srv.Transport == "" {
		srv.Transport = protocol.MCPTransportStreamableHTTP
	}
	if srv.AuthType == "" {
		srv.AuthType = protocol.MCPAuthNone
	}
	toolsJSON, _ := json.Marshal(srv.DiscoveredTools)
	if len(srv.DiscoveredTools) == 0 {
		toolsJSON = []byte("[]")
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO mcp_servers (
			id, scope, owner_user_id, bot_id, name, description, endpoint_url,
			transport, allow_private_ip, auth_type, auth_header_name, auth_secret_enc,
			force_read_only, is_enabled, discovered_tools_json, tool_count,
			last_synced_at, last_error
		)
		VALUES (
			$1::uuid, $2, $3::uuid, $4::uuid, $5, $6, $7,
			$8, $9, $10, $11, $12,
			$13, $14, $15::jsonb, $16,
			$17, $18
		)
		RETURNING `+mcpServerCols,
		srv.ID, string(srv.Scope), srv.OwnerUserID, srv.BotID, srv.Name, srv.Description, srv.EndpointURL,
		string(srv.Transport), srv.AllowPrivateIP, string(srv.AuthType), srv.AuthHeaderName, srv.AuthSecretEnc,
		srv.ForceReadOnly, srv.IsEnabled, string(toolsJSON), srv.ToolCount,
		srv.LastSyncedAt, srv.LastError,
	)
	return scanMCPServer(row)
}

func (s *PostgresStore) GetMCPServerByID(ctx context.Context, id string) (MCPServer, error) {
	if _, err := uuid.Parse(strings.TrimSpace(id)); err != nil {
		return MCPServer{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `SELECT `+mcpServerCols+` FROM mcp_servers WHERE id = $1::uuid`, id)
	return scanMCPServer(row)
}

func (s *PostgresStore) ListMCPServers(ctx context.Context, scope protocol.MCPScope, ownerUserID *string) ([]MCPServer, error) {
	var (
		rows pgx.Rows
		err  error
	)
	switch {
	case scope == protocol.MCPScopeGlobal:
		rows, err = s.db.Query(ctx, `
			SELECT `+mcpServerCols+`
			FROM mcp_servers
			WHERE scope = 'global' AND owner_user_id IS NULL
			ORDER BY created_at ASC, id ASC`)
	case ownerUserID != nil:
		rows, err = s.db.Query(ctx, `
			SELECT `+mcpServerCols+`
			FROM mcp_servers
			WHERE scope = $1 AND owner_user_id = $2::uuid
			ORDER BY created_at ASC, id ASC`,
			string(scope), *ownerUserID,
		)
	default:
		rows, err = s.db.Query(ctx, `
			SELECT `+mcpServerCols+`
			FROM mcp_servers
			WHERE ($1 = '' OR scope = $1)
			ORDER BY created_at ASC, id ASC`,
			string(scope),
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MCPServer, 0)
	for rows.Next() {
		srv, err := scanMCPServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, srv)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListBotMCPServers(ctx context.Context, userID, botID string) ([]MCPServer, error) {
	if _, err := uuid.Parse(strings.TrimSpace(botID)); err != nil {
		return []MCPServer{}, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+mcpServerCols+`
		FROM mcp_servers
		WHERE scope = 'bot' AND owner_user_id = $1::uuid AND bot_id = $2::uuid
		ORDER BY created_at ASC, id ASC`,
		userID, botID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MCPServer, 0)
	for rows.Next() {
		srv, err := scanMCPServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, srv)
	}
	return out, rows.Err()
}

func (s *PostgresStore) AcquireUserMCPLock(ctx context.Context, userID string) error {
	_, err := s.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('mcp_quota:' || $1))`, userID)
	return err
}

func (s *PostgresStore) CountUserMCPServers(ctx context.Context, userID string) (int, error) {
	var count int
	err := s.db.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM mcp_servers
		WHERE scope IN ('user', 'bot') AND owner_user_id = $1::uuid`,
		userID,
	).Scan(&count)
	return count, err
}

func (s *PostgresStore) UpdateMCPServer(ctx context.Context, srv MCPServer) (MCPServer, error) {
	if _, err := uuid.Parse(strings.TrimSpace(srv.ID)); err != nil {
		return MCPServer{}, ErrNotFound
	}
	if srv.Scope == protocol.MCPScopeUser || srv.Scope == protocol.MCPScopeBot {
		srv.ForceReadOnly = false
	}
	toolsJSON, _ := json.Marshal(srv.DiscoveredTools)
	if len(srv.DiscoveredTools) == 0 {
		toolsJSON = []byte("[]")
	}
	row := s.db.QueryRow(ctx, `
		UPDATE mcp_servers
		SET name = $2,
		    description = $3,
		    endpoint_url = $4,
		    transport = $5,
		    allow_private_ip = $6,
		    auth_type = $7,
		    auth_header_name = $8,
		    auth_secret_enc = $9,
		    force_read_only = $10,
		    is_enabled = $11,
		    discovered_tools_json = $12::jsonb,
		    tool_count = $13,
		    last_synced_at = $14,
		    last_error = $15,
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING `+mcpServerCols,
		srv.ID, srv.Name, srv.Description, srv.EndpointURL,
		string(srv.Transport), srv.AllowPrivateIP, string(srv.AuthType), srv.AuthHeaderName, srv.AuthSecretEnc,
		srv.ForceReadOnly, srv.IsEnabled, string(toolsJSON), srv.ToolCount,
		srv.LastSyncedAt, srv.LastError,
	)
	return scanMCPServer(row)
}

func (s *PostgresStore) DeleteMCPServer(ctx context.Context, id string) error {
	if _, err := uuid.Parse(strings.TrimSpace(id)); err != nil {
		return ErrNotFound
	}
	tag, err := s.db.Exec(ctx, `DELETE FROM mcp_servers WHERE id = $1::uuid`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM bot_connector_overrides WHERE source_key = $1`, protocol.MCPSourceKey(id)); err != nil {
		return err
	}
	return nil
}

func (s *PostgresStore) UpsertUserMCPPreference(ctx context.Context, pref UserMCPPreference) (UserMCPPreference, error) {
	row := s.db.QueryRow(ctx, `
		INSERT INTO user_mcp_preferences (user_id, mcp_server_id, is_enabled, updated_at)
		VALUES ($1::uuid, $2::uuid, $3, now())
		ON CONFLICT (user_id, mcp_server_id) DO UPDATE
		SET is_enabled = EXCLUDED.is_enabled, updated_at = now()
		RETURNING user_id::text, mcp_server_id::text, is_enabled, updated_at`,
		pref.UserID, pref.MCPServerID, pref.IsEnabled,
	)
	var out UserMCPPreference
	err := row.Scan(&out.UserID, &out.MCPServerID, &out.IsEnabled, &out.UpdatedAt)
	return out, err
}

func (s *PostgresStore) ListUserMCPPreferences(ctx context.Context, userID string) ([]UserMCPPreference, error) {
	rows, err := s.db.Query(ctx, `
		SELECT user_id::text, mcp_server_id::text, is_enabled, updated_at
		FROM user_mcp_preferences
		WHERE user_id = $1::uuid
		ORDER BY mcp_server_id ASC`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserMCPPreference, 0)
	for rows.Next() {
		var p UserMCPPreference
		if err := rows.Scan(&p.UserID, &p.MCPServerID, &p.IsEnabled, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpsertBotConnectorOverride(ctx context.Context, ov BotConnectorOverride) (BotConnectorOverride, error) {
	row := s.db.QueryRow(ctx, `
		INSERT INTO bot_connector_overrides (bot_id, user_id, source_key, is_enabled, updated_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, now())
		ON CONFLICT (bot_id, source_key) DO UPDATE
		SET is_enabled = EXCLUDED.is_enabled, updated_at = now()
		RETURNING bot_id::text, user_id::text, source_key, is_enabled, updated_at`,
		ov.BotID, ov.UserID, ov.SourceKey, ov.IsEnabled,
	)
	var out BotConnectorOverride
	err := row.Scan(&out.BotID, &out.UserID, &out.SourceKey, &out.IsEnabled, &out.UpdatedAt)
	return out, err
}

func (s *PostgresStore) ListBotConnectorOverrides(ctx context.Context, userID, botID string) ([]BotConnectorOverride, error) {
	rows, err := s.db.Query(ctx, `
		SELECT bot_id::text, user_id::text, source_key, is_enabled, updated_at
		FROM bot_connector_overrides
		WHERE user_id = $1::uuid AND bot_id = $2::uuid
		ORDER BY source_key ASC`,
		userID, botID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BotConnectorOverride, 0)
	for rows.Next() {
		var ov BotConnectorOverride
		if err := rows.Scan(&ov.BotID, &ov.UserID, &ov.SourceKey, &ov.IsEnabled, &ov.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, ov)
	}
	return out, rows.Err()
}

const toolApprovalCols = `id::text, operation_id::text, user_id::text, bot_id::text, message_id::text, run_id::text, source, source_key, service_label, tool_call_id, tool_name, human_title, human_fields, risk_level, arguments_enc, continuation_state_enc, status, result_summary, error_message, decided_by_session_id::text, decided_via, decided_by_message_id::text, cancel_reason, execution_target, client_instance_id, diff_preview, reveal_path, ui_meta, decided_at, expires_at, created_at, updated_at`

func scanToolApproval(row pgx.Row) (ToolApproval, error) {
	var (
		a         ToolApproval
		source    string
		risk      string
		status    string
		fieldsRaw []byte
		uiMetaRaw []byte
	)
	err := row.Scan(
		&a.ID, &a.OperationID, &a.UserID, &a.BotID, &a.MessageID, &a.RunID,
		&source, &a.SourceKey, &a.ServiceLabel, &a.ToolCallID, &a.ToolName,
		&a.HumanTitle, &fieldsRaw, &risk, &a.ArgumentsEnc, &a.ContinuationStateEnc,
		&status, &a.ResultSummary, &a.ErrorMessage, &a.DecidedBySessionID,
		&a.DecidedVia, &a.DecidedByMessageID, &a.CancelReason,
		&a.ExecutionTarget, &a.ClientInstanceID, &a.DiffPreview, &a.RevealPath, &uiMetaRaw,
		&a.DecidedAt, &a.ExpiresAt, &a.CreatedAt, &a.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ToolApproval{}, ErrNotFound
	}
	if err != nil {
		return ToolApproval{}, err
	}
	a.Source = protocol.ToolApprovalSource(source)
	a.RiskLevel = protocol.ToolApprovalRiskLevel(risk)
	a.Status = protocol.ToolApprovalStatus(status)
	if a.ExecutionTarget == "" {
		a.ExecutionTarget = "server"
	}
	if len(fieldsRaw) > 0 && string(fieldsRaw) != "null" {
		_ = json.Unmarshal(fieldsRaw, &a.HumanFields)
	}
	if len(uiMetaRaw) > 0 && string(uiMetaRaw) != "null" && string(uiMetaRaw) != "{}" {
		var meta map[string]any
		if json.Unmarshal(uiMetaRaw, &meta) == nil && len(meta) > 0 {
			a.UIMeta = meta
		}
	}
	return a, nil
}

func (s *PostgresStore) CreateToolApproval(ctx context.Context, a ToolApproval) (ToolApproval, error) {
	if a.ID == "" {
		a.ID = uuid.NewString()
	}
	if a.OperationID == "" {
		a.OperationID = uuid.NewString()
	}
	if a.Source == "" {
		a.Source = protocol.ToolApprovalSourceChat
	}
	if a.RiskLevel == "" {
		a.RiskLevel = protocol.ToolApprovalRiskWrite
	}
	if a.Status == "" {
		a.Status = protocol.ToolApprovalPending
	}
	if a.ExecutionTarget == "" {
		a.ExecutionTarget = "server"
	}
	fieldsJSON, _ := json.Marshal(a.HumanFields)
	if len(a.HumanFields) == 0 {
		fieldsJSON = []byte("[]")
	}
	uiMetaJSON := "{}"
	if len(a.UIMeta) > 0 {
		if raw, err := json.Marshal(a.UIMeta); err == nil {
			uiMetaJSON = string(raw)
		}
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO tool_approvals (
			id, operation_id, user_id, bot_id, message_id, run_id,
			source, source_key, service_label, tool_call_id, tool_name,
			human_title, human_fields, risk_level, arguments_enc, continuation_state_enc,
			status, result_summary, error_message, execution_target, client_instance_id,
			diff_preview, reveal_path, ui_meta, expires_at
		)
		VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::uuid, $6::uuid,
			$7, $8, $9, $10, $11,
			$12, $13::jsonb, $14, $15, $16,
			$17, $18, $19, $20, $21,
			$22, $23, $24::jsonb, $25
		)
		RETURNING `+toolApprovalCols,
		a.ID, a.OperationID, a.UserID, a.BotID, a.MessageID, a.RunID,
		string(a.Source), a.SourceKey, a.ServiceLabel, a.ToolCallID, a.ToolName,
		a.HumanTitle, string(fieldsJSON), string(a.RiskLevel), a.ArgumentsEnc, a.ContinuationStateEnc,
		string(a.Status), a.ResultSummary, a.ErrorMessage, a.ExecutionTarget, a.ClientInstanceID,
		a.DiffPreview, a.RevealPath, uiMetaJSON, a.ExpiresAt.UTC(),
	)
	return scanToolApproval(row)
}

func (s *PostgresStore) GetToolApprovalByID(ctx context.Context, userID, approvalID string) (ToolApproval, error) {
	if _, err := uuid.Parse(strings.TrimSpace(approvalID)); err != nil {
		return ToolApproval{}, ErrNotFound
	}
	row := s.db.QueryRow(ctx, `
		SELECT `+toolApprovalCols+`
		FROM tool_approvals
		WHERE id = $1::uuid AND user_id = $2::uuid`,
		approvalID, userID,
	)
	return scanToolApproval(row)
}

func (s *PostgresStore) ListToolApprovalsByMessageIDs(ctx context.Context, userID string, messageIDs []string) (map[string][]ToolApproval, error) {
	result := make(map[string][]ToolApproval)
	validIDs := make([]string, 0, len(messageIDs))
	seen := make(map[string]struct{}, len(messageIDs))
	for _, rawID := range messageIDs {
		id := strings.TrimSpace(rawID)
		if _, err := uuid.Parse(id); err != nil {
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
		SELECT `+toolApprovalCols+`
		FROM tool_approvals
		WHERE user_id = $1::uuid AND message_id = ANY($2::uuid[])
		ORDER BY created_at ASC, id ASC`,
		userID, validIDs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanToolApproval(rows)
		if err != nil {
			return nil, err
		}
		result[a.MessageID] = append(result[a.MessageID], a)
	}
	return result, rows.Err()
}

func (s *PostgresStore) ListToolApprovalsByBot(ctx context.Context, userID, botID string, statusFilter *protocol.ToolApprovalStatus) ([]ToolApproval, error) {
	if _, err := uuid.Parse(strings.TrimSpace(botID)); err != nil {
		return []ToolApproval{}, nil
	}
	var (
		rows pgx.Rows
		err  error
	)
	if statusFilter != nil {
		rows, err = s.db.Query(ctx, `
			SELECT `+toolApprovalCols+`
			FROM tool_approvals
			WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status = $3
			ORDER BY created_at ASC, id ASC`,
			userID, botID, string(*statusFilter),
		)
	} else {
		rows, err = s.db.Query(ctx, `
			SELECT `+toolApprovalCols+`
			FROM tool_approvals
			WHERE user_id = $1::uuid AND bot_id = $2::uuid
			ORDER BY created_at ASC, id ASC`,
			userID, botID,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ToolApproval, 0)
	for rows.Next() {
		a, err := scanToolApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ClaimToolApprovalForExecution(ctx context.Context, userID, approvalID string, sessionID *string, now time.Time) (ToolApproval, bool, error) {
	return s.ClaimToolApprovalForExecutionWithAudit(ctx, userID, approvalID, ToolApprovalDecisionAudit{
		SessionID:  sessionID,
		DecidedVia: "button",
	}, now)
}

func (s *PostgresStore) CancelToolApproval(ctx context.Context, userID, approvalID string, sessionID *string, now time.Time) (ToolApproval, bool, error) {
	return s.CancelToolApprovalWithAudit(ctx, userID, approvalID, ToolApprovalDecisionAudit{
		SessionID:    sessionID,
		DecidedVia:   "button",
		CancelReason: "user_canceled",
	}, now)
}

func (s *PostgresStore) transitionPendingApproval(ctx context.Context, userID, approvalID string, targetStatus protocol.ToolApprovalStatus, audit ToolApprovalDecisionAudit, now time.Time) (ToolApproval, bool, error) {
	if _, err := uuid.Parse(strings.TrimSpace(approvalID)); err != nil {
		return ToolApproval{}, false, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	var sessPtr *string
	if audit.SessionID != nil && strings.TrimSpace(*audit.SessionID) != "" {
		if _, err := uuid.Parse(strings.TrimSpace(*audit.SessionID)); err == nil {
			v := strings.TrimSpace(*audit.SessionID)
			sessPtr = &v
		}
	}
	var msgPtr *string
	if audit.DecidedByMessageID != nil && strings.TrimSpace(*audit.DecidedByMessageID) != "" {
		if _, err := uuid.Parse(strings.TrimSpace(*audit.DecidedByMessageID)); err == nil {
			v := strings.TrimSpace(*audit.DecidedByMessageID)
			msgPtr = &v
		}
	}
	decidedVia := strings.TrimSpace(audit.DecidedVia)
	cancelReason := strings.TrimSpace(audit.CancelReason)
	if targetStatus != protocol.ToolApprovalCanceled {
		cancelReason = ""
	}

	// Atomic CAS: pending -> targetStatus when expires_at > now.
	row := s.db.QueryRow(ctx, `
		UPDATE tool_approvals
		SET status = $3,
		    decided_by_session_id = $4::uuid,
		    decided_at = $5,
		    updated_at = $5,
		    decided_via = $6,
		    decided_by_message_id = $7::uuid,
		    cancel_reason = $8
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND status = 'pending'
		  AND expires_at > $5
		RETURNING `+toolApprovalCols,
		approvalID, userID, string(targetStatus), sessPtr, now, decidedVia, msgPtr, cancelReason,
	)
	claimed, err := scanToolApproval(row)
	if err == nil {
		return claimed, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return ToolApproval{}, false, err
	}

	// Lazy expiration if pending and expires_at <= now.
	expRow := s.db.QueryRow(ctx, `
		UPDATE tool_approvals
		SET status = 'expired',
		    decided_via = CASE WHEN decided_via = '' THEN 'timeout' ELSE decided_via END,
		    cancel_reason = CASE WHEN cancel_reason = '' THEN 'expired' ELSE cancel_reason END,
		    updated_at = $3
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND status = 'pending'
		  AND expires_at <= $3
		RETURNING `+toolApprovalCols,
		approvalID, userID, now,
	)
	expired, expErr := scanToolApproval(expRow)
	if expErr == nil {
		return expired, false, nil
	}
	if !errors.Is(expErr, ErrNotFound) {
		return ToolApproval{}, false, expErr
	}

	// Fetch latest state (or ErrNotFound if not owned / missing).
	current, curErr := s.GetToolApprovalByID(ctx, userID, approvalID)
	if curErr != nil {
		return ToolApproval{}, false, curErr
	}
	return current, false, nil
}

func (s *PostgresStore) CompleteToolApproval(ctx context.Context, userID, approvalID string, status protocol.ToolApprovalStatus, resultSummary, errMsg string, now time.Time) (ToolApproval, error) {
	if _, err := uuid.Parse(strings.TrimSpace(approvalID)); err != nil {
		return ToolApproval{}, ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	row := s.db.QueryRow(ctx, `
		UPDATE tool_approvals
		SET status = $3,
		    result_summary = $4,
		    error_message = $5,
		    updated_at = $6
		WHERE id = $1::uuid AND user_id = $2::uuid AND status = 'executing'
		RETURNING `+toolApprovalCols,
		approvalID, userID, string(status), resultSummary, errMsg, now,
	)
	return scanToolApproval(row)
}

func (s *PostgresStore) ExpirePendingToolApprovals(ctx context.Context, now time.Time, limit int) ([]ToolApproval, error) {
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
			FROM tool_approvals
			WHERE status = 'pending' AND expires_at <= $1
			ORDER BY id ASC
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		UPDATE tool_approvals t
		SET status = 'expired',
		    decided_via = CASE WHEN t.decided_via = '' THEN 'timeout' ELSE t.decided_via END,
		    cancel_reason = CASE WHEN t.cancel_reason = '' THEN 'expired' ELSE t.cancel_reason END,
		    updated_at = $1
		FROM due
		WHERE t.id = due.id
		RETURNING `+toolApprovalAliasedCols,
		now, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ToolApproval, 0)
	for rows.Next() {
		a, err := scanToolApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

const toolApprovalAliasedCols = `t.id::text, t.operation_id::text, t.user_id::text, t.bot_id::text, t.message_id::text, t.run_id::text, t.source, t.source_key, t.service_label, t.tool_call_id, t.tool_name, t.human_title, t.human_fields, t.risk_level, t.arguments_enc, t.continuation_state_enc, t.status, t.result_summary, t.error_message, t.decided_by_session_id::text, t.decided_via, t.decided_by_message_id::text, t.cancel_reason, t.execution_target, t.client_instance_id, t.diff_preview, t.reveal_path, t.ui_meta, t.decided_at, t.expires_at, t.created_at, t.updated_at`

func (s *PostgresStore) FailStaleExecutingToolApprovals(ctx context.Context, staleBefore time.Time, errMsg string, now time.Time, limit int) ([]ToolApproval, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	staleBefore = staleBefore.UTC()
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.Query(ctx, `
		WITH due AS (
			SELECT id
			FROM tool_approvals
			WHERE status = 'executing' AND updated_at <= $1
			ORDER BY id ASC
			LIMIT $4
			FOR UPDATE SKIP LOCKED
		)
		UPDATE tool_approvals t
		SET status = 'failed',
		    error_message = $2,
		    updated_at = $3
		FROM due
		WHERE t.id = due.id
		RETURNING `+toolApprovalAliasedCols,
		staleBefore, errMsg, now, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ToolApproval, 0)
	for rows.Next() {
		a, err := scanToolApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CancelPendingToolApprovalsByMessage(ctx context.Context, userID, botID, messageID string, now time.Time) ([]ToolApproval, error) {
	if _, err := uuid.Parse(strings.TrimSpace(botID)); err != nil {
		return nil, nil
	}
	if _, err := uuid.Parse(strings.TrimSpace(messageID)); err != nil {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	rows, err := s.db.Query(ctx, `
		WITH due AS (
			SELECT id
			FROM tool_approvals
			WHERE user_id = $1::uuid
			  AND bot_id = $2::uuid
			  AND message_id = $3::uuid
			  AND status = 'pending'
			ORDER BY id ASC
			FOR UPDATE
		)
		UPDATE tool_approvals t
		SET status = 'canceled',
		    decided_at = $4,
		    updated_at = $4
		FROM due
		WHERE t.id = due.id
		RETURNING `+toolApprovalAliasedCols,
		userID, botID, messageID, now,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ToolApproval, 0)
	for rows.Next() {
		a, err := scanToolApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CancelPendingToolApprovalsBySourceKey(ctx context.Context, userID *string, sourceKey string, now time.Time) ([]ToolApproval, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	var (
		rows pgx.Rows
		err  error
	)
	if userID != nil {
		rows, err = s.db.Query(ctx, `
			WITH due AS (
				SELECT id
				FROM tool_approvals
				WHERE user_id = $1::uuid
				  AND source_key = $2
				  AND status = 'pending'
				ORDER BY id ASC
				FOR UPDATE
			)
			UPDATE tool_approvals t
			SET status = 'canceled',
			    decided_at = $3,
			    updated_at = $3
			FROM due
			WHERE t.id = due.id
			RETURNING `+toolApprovalAliasedCols,
			*userID, sourceKey, now,
		)
	} else {
		rows, err = s.db.Query(ctx, `
			WITH due AS (
				SELECT id
				FROM tool_approvals
				WHERE source_key = $1
				  AND status = 'pending'
				ORDER BY id ASC
				FOR UPDATE
			)
			UPDATE tool_approvals t
			SET status = 'canceled',
			    decided_at = $2,
			    updated_at = $2
			FROM due
			WHERE t.id = due.id
			RETURNING `+toolApprovalAliasedCols,
			sourceKey, now,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ToolApproval, 0)
	for rows.Next() {
		a, err := scanToolApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
