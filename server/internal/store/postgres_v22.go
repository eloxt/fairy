package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/eloxt/fairy/shared/protocol"
)

func scanOAuthApp(row pgx.Row) (OAuthApp, error) {
	var (
		a        OAuthApp
		provider string
	)
	err := row.Scan(&provider, &a.ClientID, &a.ClientSecretEnc, &a.IsEnabled, &a.UpdatedBy, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return OAuthApp{}, ErrNotFound
	}
	if err != nil {
		return OAuthApp{}, err
	}
	a.Provider = protocol.OAuthProvider(provider)
	return a, nil
}

func (s *PostgresStore) UpsertOAuthApp(ctx context.Context, app OAuthApp) (OAuthApp, error) {
	row := s.db.QueryRow(ctx, `
		INSERT INTO oauth_apps (provider, client_id, client_secret_enc, is_enabled, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5::uuid, now())
		ON CONFLICT (provider) DO UPDATE
		SET client_id = EXCLUDED.client_id,
		    client_secret_enc = EXCLUDED.client_secret_enc,
		    is_enabled = EXCLUDED.is_enabled,
		    updated_by = EXCLUDED.updated_by,
		    updated_at = now()
		RETURNING provider, client_id, client_secret_enc, is_enabled, updated_by::text, created_at, updated_at`,
		string(app.Provider), app.ClientID, app.ClientSecretEnc, app.IsEnabled, app.UpdatedBy,
	)
	return scanOAuthApp(row)
}

func (s *PostgresStore) GetOAuthApp(ctx context.Context, provider protocol.OAuthProvider) (OAuthApp, error) {
	row := s.db.QueryRow(ctx, `
		SELECT provider, client_id, client_secret_enc, is_enabled, updated_by::text, created_at, updated_at
		FROM oauth_apps
		WHERE provider = $1`,
		string(provider),
	)
	return scanOAuthApp(row)
}

func (s *PostgresStore) ListOAuthApps(ctx context.Context) ([]OAuthApp, error) {
	rows, err := s.db.Query(ctx, `
		SELECT provider, client_id, client_secret_enc, is_enabled, updated_by::text, created_at, updated_at
		FROM oauth_apps
		ORDER BY provider ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]OAuthApp, 0)
	for rows.Next() {
		a, err := scanOAuthApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func scanOAuthState(row pgx.Row) (OAuthState, error) {
	var st OAuthState
	err := row.Scan(
		&st.StateHash, &st.UserID, &st.Provider, &st.ConnectorKeys,
		&st.MCPServerID, &st.CodeVerifierEnc, &st.ExpiresAt, &st.ConsumedAt, &st.CreatedAt,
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
	keys := st.ConnectorKeys
	if keys == nil {
		keys = []string{}
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO oauth_states (state_hash, user_id, provider, connector_keys, mcp_server_id, code_verifier_enc, expires_at)
		VALUES ($1, $2::uuid, $3, $4, $5::uuid, $6, $7)
		RETURNING state_hash, user_id::text, provider, connector_keys, mcp_server_id::text, code_verifier_enc, expires_at, consumed_at, created_at`,
		st.StateHash, st.UserID, st.Provider, keys, st.MCPServerID, st.CodeVerifierEnc, st.ExpiresAt.UTC(),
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
		RETURNING state_hash, user_id::text, provider, connector_keys, mcp_server_id::text, code_verifier_enc, expires_at, consumed_at, created_at`,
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

const userOAuthConnCols = `id::text, user_id::text, provider, connector_key, account_label, scopes, access_token_enc, refresh_token_enc, token_expires_at, status, last_error, created_at, updated_at`

func scanUserOAuthConn(row pgx.Row) (UserOAuthConnection, error) {
	var (
		c            UserOAuthConnection
		provider     string
		connectorKey string
		status       string
	)
	err := row.Scan(
		&c.ID, &c.UserID, &provider, &connectorKey, &c.AccountLabel, &c.Scopes,
		&c.AccessTokenEnc, &c.RefreshTokenEnc, &c.TokenExpiresAt, &status, &c.LastError,
		&c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserOAuthConnection{}, ErrNotFound
	}
	if err != nil {
		return UserOAuthConnection{}, err
	}
	c.Provider = protocol.OAuthProvider(provider)
	c.ConnectorKey = protocol.OAuthConnectorKey(connectorKey)
	c.Status = protocol.OAuthConnectionStatus(status)
	return c, nil
}

func (s *PostgresStore) UpsertUserOAuthConnection(ctx context.Context, conn UserOAuthConnection) (UserOAuthConnection, error) {
	if conn.ID == "" {
		conn.ID = uuid.NewString()
	}
	if conn.Status == "" {
		conn.Status = protocol.OAuthStatusConnected
	}
	scopes := conn.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO user_oauth_connections (
			id, user_id, provider, connector_key, account_label, scopes,
			access_token_enc, refresh_token_enc, token_expires_at, status, last_error, updated_at
		)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10, $11, now())
		ON CONFLICT (user_id, connector_key) DO UPDATE
		SET provider = EXCLUDED.provider,
		    account_label = EXCLUDED.account_label,
		    scopes = EXCLUDED.scopes,
		    access_token_enc = EXCLUDED.access_token_enc,
		    refresh_token_enc = EXCLUDED.refresh_token_enc,
		    token_expires_at = EXCLUDED.token_expires_at,
		    status = EXCLUDED.status,
		    last_error = EXCLUDED.last_error,
		    updated_at = now()
		RETURNING `+userOAuthConnCols,
		conn.ID, conn.UserID, string(conn.Provider), string(conn.ConnectorKey), conn.AccountLabel, scopes,
		conn.AccessTokenEnc, conn.RefreshTokenEnc, conn.TokenExpiresAt, string(conn.Status), conn.LastError,
	)
	return scanUserOAuthConn(row)
}

func (s *PostgresStore) GetUserOAuthConnection(ctx context.Context, userID string, connectorKey protocol.OAuthConnectorKey) (UserOAuthConnection, error) {
	row := s.db.QueryRow(ctx, `
		SELECT `+userOAuthConnCols+`
		FROM user_oauth_connections
		WHERE user_id = $1::uuid AND connector_key = $2`,
		userID, string(connectorKey),
	)
	return scanUserOAuthConn(row)
}

func (s *PostgresStore) ListUserOAuthConnections(ctx context.Context, userID string) ([]UserOAuthConnection, error) {
	rows, err := s.db.Query(ctx, `
		SELECT `+userOAuthConnCols+`
		FROM user_oauth_connections
		WHERE user_id = $1::uuid
		ORDER BY connector_key ASC`,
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

func (s *PostgresStore) UpdateUserOAuthConnectionStatus(ctx context.Context, userID string, connectorKey protocol.OAuthConnectorKey, status protocol.OAuthConnectionStatus, lastError string) (UserOAuthConnection, error) {
	row := s.db.QueryRow(ctx, `
		UPDATE user_oauth_connections
		SET status = $3, last_error = $4, updated_at = now()
		WHERE user_id = $1::uuid AND connector_key = $2
		RETURNING `+userOAuthConnCols,
		userID, string(connectorKey), string(status), lastError,
	)
	return scanUserOAuthConn(row)
}

func (s *PostgresStore) DeleteUserOAuthConnection(ctx context.Context, userID string, connectorKey protocol.OAuthConnectorKey) error {
	tag, err := s.db.Exec(ctx, `
		DELETE FROM user_oauth_connections
		WHERE user_id = $1::uuid AND connector_key = $2`,
		userID, string(connectorKey),
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	_, _ = s.db.Exec(ctx, `
		DELETE FROM bot_connector_overrides
		WHERE user_id = $1::uuid AND source_key = $2`,
		userID, connectorKey.SourceKey(),
	)
	return nil
}

const mcpServerCols = `id::text, scope, owner_user_id::text, name, description, endpoint_url, transport, auth_type, auth_header_name, auth_secret_enc, force_read_only, is_enabled, discovered_tools_json, tool_count, last_synced_at, last_error, created_at, updated_at`

func scanMCPServer(row pgx.Row) (MCPServer, error) {
	var (
		srv       MCPServer
		scope     string
		transport string
		authType  string
		toolsRaw  []byte
	)
	err := row.Scan(
		&srv.ID, &scope, &srv.OwnerUserID, &srv.Name, &srv.Description, &srv.EndpointURL,
		&transport, &authType, &srv.AuthHeaderName, &srv.AuthSecretEnc,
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
	if srv.Scope == protocol.MCPScopeUser {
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
			id, scope, owner_user_id, name, description, endpoint_url,
			transport, auth_type, auth_header_name, auth_secret_enc,
			force_read_only, is_enabled, discovered_tools_json, tool_count,
			last_synced_at, last_error
		)
		VALUES (
			$1::uuid, $2, $3::uuid, $4, $5, $6,
			$7, $8, $9, $10,
			$11, $12, $13::jsonb, $14,
			$15, $16
		)
		RETURNING `+mcpServerCols,
		srv.ID, string(srv.Scope), srv.OwnerUserID, srv.Name, srv.Description, srv.EndpointURL,
		string(srv.Transport), string(srv.AuthType), srv.AuthHeaderName, srv.AuthSecretEnc,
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

func (s *PostgresStore) CountUserMCPServers(ctx context.Context, userID string) (int, error) {
	var count int
	err := s.db.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM mcp_servers
		WHERE scope = 'user' AND owner_user_id = $1::uuid`,
		userID,
	).Scan(&count)
	return count, err
}

func (s *PostgresStore) UpdateMCPServer(ctx context.Context, srv MCPServer) (MCPServer, error) {
	if _, err := uuid.Parse(strings.TrimSpace(srv.ID)); err != nil {
		return MCPServer{}, ErrNotFound
	}
	if srv.Scope == protocol.MCPScopeUser {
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
		    auth_type = $6,
		    auth_header_name = $7,
		    auth_secret_enc = $8,
		    force_read_only = $9,
		    is_enabled = $10,
		    discovered_tools_json = $11::jsonb,
		    tool_count = $12,
		    last_synced_at = $13,
		    last_error = $14,
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING `+mcpServerCols,
		srv.ID, srv.Name, srv.Description, srv.EndpointURL,
		string(srv.Transport), string(srv.AuthType), srv.AuthHeaderName, srv.AuthSecretEnc,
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
	_, _ = s.db.Exec(ctx, `DELETE FROM bot_connector_overrides WHERE source_key = $1`, protocol.MCPSourceKey(id))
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
