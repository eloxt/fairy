package store

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := *t
	return &v
}

func cloneStrPtr(s *string) *string {
	if s == nil {
		return nil
	}
	v := *s
	return &v
}

func cloneOAuthConnectorApp(a OAuthConnectorApp) OAuthConnectorApp {
	if a.ManualScopes != nil {
		a.ManualScopes = append([]string(nil), a.ManualScopes...)
	}
	if a.ResolvedScopes != nil {
		a.ResolvedScopes = append([]string(nil), a.ResolvedScopes...)
	}
	if a.ResolvedAuthMethods != nil {
		a.ResolvedAuthMethods = append([]string(nil), a.ResolvedAuthMethods...)
	}
	a.IconUpdatedAt = cloneTimePtr(a.IconUpdatedAt)
	a.DCRRegisteredAt = cloneTimePtr(a.DCRRegisteredAt)
	a.DCRSecretExpiresAt = cloneTimePtr(a.DCRSecretExpiresAt)
	a.MetadataRefreshedAt = cloneTimePtr(a.MetadataRefreshedAt)
	a.LastTestedAt = cloneTimePtr(a.LastTestedAt)
	a.CreatedBy = cloneStrPtr(a.CreatedBy)
	a.UpdatedBy = cloneStrPtr(a.UpdatedBy)
	return a
}

func cloneOAuthState(s OAuthState) OAuthState {
	if s.Scopes != nil {
		s.Scopes = append([]string(nil), s.Scopes...)
	}
	s.ConsumedAt = cloneTimePtr(s.ConsumedAt)
	return s
}

func cloneUserOAuthConn(c UserOAuthConnection) UserOAuthConnection {
	if c.Scopes != nil {
		c.Scopes = append([]string(nil), c.Scopes...)
	}
	c.TokenExpiresAt = cloneTimePtr(c.TokenExpiresAt)
	c.LastSyncedAt = cloneTimePtr(c.LastSyncedAt)
	if c.DiscoveredTools != nil {
		raw, _ := json.Marshal(c.DiscoveredTools)
		var cp []protocol.MCPToolMeta
		_ = json.Unmarshal(raw, &cp)
		c.DiscoveredTools = cp
	}
	return c
}

func cloneMCPServer(s MCPServer) MCPServer {
	s.OwnerUserID = cloneStrPtr(s.OwnerUserID)
	s.BotID = cloneStrPtr(s.BotID)
	s.LastSyncedAt = cloneTimePtr(s.LastSyncedAt)
	if s.DiscoveredTools != nil {
		raw, _ := json.Marshal(s.DiscoveredTools)
		var cp []protocol.MCPToolMeta
		_ = json.Unmarshal(raw, &cp)
		s.DiscoveredTools = cp
	}
	return s
}

func cloneToolApproval(a ToolApproval) ToolApproval {
	a.RunID = cloneStrPtr(a.RunID)
	a.DecidedBySessionID = cloneStrPtr(a.DecidedBySessionID)
	a.DecidedByMessageID = cloneStrPtr(a.DecidedByMessageID)
	a.DecidedAt = cloneTimePtr(a.DecidedAt)
	if a.HumanFields != nil {
		a.HumanFields = append([]protocol.ToolApprovalFieldDTO(nil), a.HumanFields...)
	}
	if a.UIMeta != nil {
		a.UIMeta = cloneAnyMap(a.UIMeta)
	}
	if a.ExecutionTarget == "" {
		a.ExecutionTarget = "server"
	}
	return a
}

func userOAuthKey(userID, appID string) string {
	return userID + ":" + appID
}

func userMCPPrefKey(userID, mcpServerID string) string {
	return userID + ":" + mcpServerID
}

func botConnectorOverrideKey(botID, sourceKey string) string {
	return botID + ":" + sourceKey
}

func (m *MemoryStore) CreateOAuthConnectorApp(_ context.Context, app OAuthConnectorApp) (OAuthConnectorApp, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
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
	if app.CreatedAt.IsZero() {
		app.CreatedAt = now
	}
	app.UpdatedAt = now
	saved := cloneOAuthConnectorApp(app)
	m.state.oauthApps[saved.ID] = saved
	return cloneOAuthConnectorApp(saved), nil
}

func (m *MemoryStore) GetOAuthConnectorAppByID(_ context.Context, appID string) (OAuthConnectorApp, error) {
	unlock := m.lock()
	defer unlock()
	app, ok := m.state.oauthApps[strings.TrimSpace(appID)]
	if !ok {
		return OAuthConnectorApp{}, ErrNotFound
	}
	return cloneOAuthConnectorApp(app), nil
}

func (m *MemoryStore) ListOAuthConnectorApps(_ context.Context, enabledOnly bool) ([]OAuthConnectorApp, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]OAuthConnectorApp, 0, len(m.state.oauthApps))
	for _, app := range m.state.oauthApps {
		if enabledOnly && !app.IsEnabled {
			continue
		}
		out = append(out, cloneOAuthConnectorApp(app))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SortOrder != out[j].SortOrder {
			return out[i].SortOrder < out[j].SortOrder
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) UpdateOAuthConnectorApp(_ context.Context, app OAuthConnectorApp) (OAuthConnectorApp, error) {
	unlock := m.lock()
	defer unlock()
	existing, ok := m.state.oauthApps[strings.TrimSpace(app.ID)]
	if !ok {
		return OAuthConnectorApp{}, ErrNotFound
	}
	app.CreatedAt = existing.CreatedAt
	app.IconUpdatedAt = cloneTimePtr(existing.IconUpdatedAt)
	if app.CreatedBy == nil {
		app.CreatedBy = cloneStrPtr(existing.CreatedBy)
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
	app.UpdatedAt = time.Now().UTC()
	saved := cloneOAuthConnectorApp(app)
	m.state.oauthApps[saved.ID] = saved
	return cloneOAuthConnectorApp(saved), nil
}

func (m *MemoryStore) UpdateOAuthConnectorAppDiscovery(_ context.Context, appID string, disc OAuthConnectorAppDiscovery) (OAuthConnectorApp, error) {
	unlock := m.lock()
	defer unlock()
	app, ok := m.state.oauthApps[strings.TrimSpace(appID)]
	if !ok {
		return OAuthConnectorApp{}, ErrNotFound
	}
	app.ResolvedResourceURL = disc.ResolvedResourceURL
	app.ResolvedIssuer = disc.ResolvedIssuer
	app.ResolvedAuthEndpoint = disc.ResolvedAuthEndpoint
	app.ResolvedTokenEndpoint = disc.ResolvedTokenEndpoint
	app.ResolvedRegistrationEndpoint = disc.ResolvedRegistrationEndpoint
	app.ResolvedScopes = append([]string(nil), disc.ResolvedScopes...)
	app.ResolvedAuthMethods = append([]string(nil), disc.ResolvedAuthMethods...)
	if disc.MetadataRefreshedAt != nil {
		app.MetadataRefreshedAt = cloneTimePtr(disc.MetadataRefreshedAt)
	}
	if disc.LastTestStatus != nil {
		app.LastTestStatus = *disc.LastTestStatus
	}
	if disc.LastTestError != nil {
		app.LastTestError = *disc.LastTestError
	}
	if disc.LastTestedAt != nil {
		app.LastTestedAt = cloneTimePtr(disc.LastTestedAt)
	}
	app.UpdatedAt = time.Now().UTC()
	saved := cloneOAuthConnectorApp(app)
	m.state.oauthApps[saved.ID] = saved
	return cloneOAuthConnectorApp(saved), nil
}

func (m *MemoryStore) UpdateOAuthConnectorAppDCR(_ context.Context, appID string, dcr OAuthConnectorAppDCR) (OAuthConnectorApp, error) {
	unlock := m.lock()
	defer unlock()
	app, ok := m.state.oauthApps[strings.TrimSpace(appID)]
	if !ok {
		return OAuthConnectorApp{}, ErrNotFound
	}
	app.DCRClientID = dcr.DCRClientID
	app.DCRClientSecretEnc = dcr.DCRClientSecretEnc
	app.DCRClientAuthMethod = dcr.DCRClientAuthMethod
	app.DCRRedirectURI = dcr.DCRRedirectURI
	app.DCRRegisteredAt = cloneTimePtr(dcr.DCRRegisteredAt)
	app.DCRSecretExpiresAt = cloneTimePtr(dcr.DCRSecretExpiresAt)
	app.UpdatedAt = time.Now().UTC()
	saved := cloneOAuthConnectorApp(app)
	m.state.oauthApps[saved.ID] = saved
	return cloneOAuthConnectorApp(saved), nil
}

func (m *MemoryStore) DeleteOAuthConnectorApp(_ context.Context, appID string) ([]string, error) {
	unlock := m.lock()
	defer unlock()
	appID = strings.TrimSpace(appID)
	if _, ok := m.state.oauthApps[appID]; !ok {
		return nil, ErrNotFound
	}
	affectedMap := make(map[string]struct{})
	for key, conn := range m.state.userOAuthConns {
		if conn.AppID == appID {
			affectedMap[conn.UserID] = struct{}{}
			delete(m.state.userOAuthConns, key)
		}
	}
	for hash, st := range m.state.oauthStates {
		if st.AppID == appID {
			delete(m.state.oauthStates, hash)
		}
	}
	sourceKey := protocol.OAuthAppSourceKey(appID)
	for key, ov := range m.state.botConnectorOverride {
		if ov.SourceKey == sourceKey {
			affectedMap[ov.UserID] = struct{}{}
			delete(m.state.botConnectorOverride, key)
		}
	}
	delete(m.state.oauthAppIcons, appID)
	delete(m.state.oauthApps, appID)

	affected := make([]string, 0, len(affectedMap))
	for uid := range affectedMap {
		affected = append(affected, uid)
	}
	sort.Strings(affected)
	return affected, nil
}

func (m *MemoryStore) UpsertOAuthConnectorAppIcon(_ context.Context, icon OAuthConnectorAppIcon) (OAuthConnectorApp, OAuthConnectorAppIcon, error) {
	unlock := m.lock()
	defer unlock()
	appID := strings.TrimSpace(icon.AppID)
	app, ok := m.state.oauthApps[appID]
	if !ok {
		return OAuthConnectorApp{}, OAuthConnectorAppIcon{}, ErrNotFound
	}
	now := icon.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	saved := OAuthConnectorAppIcon{
		AppID:       appID,
		ContentType: icon.ContentType,
		Data:        append([]byte(nil), icon.Data...),
		ETag:        icon.ETag,
		UpdatedAt:   now,
	}
	m.state.oauthAppIcons[appID] = saved
	app.IconUpdatedAt = &now
	app.UpdatedAt = now
	m.state.oauthApps[appID] = cloneOAuthConnectorApp(app)

	retIcon := saved
	retIcon.Data = append([]byte(nil), saved.Data...)
	return cloneOAuthConnectorApp(app), retIcon, nil
}

func (m *MemoryStore) GetOAuthConnectorAppIcon(_ context.Context, appID string) (OAuthConnectorAppIcon, error) {
	unlock := m.lock()
	defer unlock()
	appID = strings.TrimSpace(appID)
	if _, ok := m.state.oauthApps[appID]; !ok {
		return OAuthConnectorAppIcon{}, ErrNotFound
	}
	icon, ok := m.state.oauthAppIcons[appID]
	if !ok {
		return OAuthConnectorAppIcon{}, ErrNotFound
	}
	icon.Data = append([]byte(nil), icon.Data...)
	return icon, nil
}

func (m *MemoryStore) DeleteOAuthConnectorAppIcon(_ context.Context, appID string) (OAuthConnectorApp, error) {
	unlock := m.lock()
	defer unlock()
	appID = strings.TrimSpace(appID)
	app, ok := m.state.oauthApps[appID]
	if !ok {
		return OAuthConnectorApp{}, ErrNotFound
	}
	delete(m.state.oauthAppIcons, appID)
	app.IconUpdatedAt = nil
	app.UpdatedAt = time.Now().UTC()
	m.state.oauthApps[appID] = cloneOAuthConnectorApp(app)
	return cloneOAuthConnectorApp(app), nil
}

func (m *MemoryStore) CountUserOAuthConnectionsByApp(_ context.Context) (map[string]int, error) {
	unlock := m.lock()
	defer unlock()
	counts := make(map[string]int)
	for _, conn := range m.state.userOAuthConns {
		if conn.Status == protocol.OAuthStatusConnected {
			counts[conn.AppID]++
		}
	}
	return counts, nil
}

func (m *MemoryStore) ListUserIDsByOAuthApp(_ context.Context, appID string) ([]string, error) {
	unlock := m.lock()
	defer unlock()
	appID = strings.TrimSpace(appID)
	seen := make(map[string]struct{})
	for _, conn := range m.state.userOAuthConns {
		if conn.AppID == appID {
			seen[conn.UserID] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for uid := range seen {
		out = append(out, uid)
	}
	sort.Strings(out)
	return out, nil
}

func (m *MemoryStore) CreateOAuthState(_ context.Context, st OAuthState) (OAuthState, error) {
	unlock := m.lock()
	defer unlock()
	if st.CreatedAt.IsZero() {
		st.CreatedAt = time.Now().UTC()
	}
	saved := cloneOAuthState(st)
	m.state.oauthStates[st.StateHash] = saved
	return cloneOAuthState(saved), nil
}

func (m *MemoryStore) ConsumeOAuthState(_ context.Context, stateHash string, now time.Time) (OAuthState, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	st, ok := m.state.oauthStates[stateHash]
	if !ok || st.ConsumedAt != nil || !st.ExpiresAt.After(now) {
		return OAuthState{}, ErrNotFound
	}
	t := now
	st.ConsumedAt = &t
	m.state.oauthStates[stateHash] = st
	return cloneOAuthState(st), nil
}

func (m *MemoryStore) DeleteExpiredOAuthStates(_ context.Context, now time.Time) (int64, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	var n int64
	for hash, st := range m.state.oauthStates {
		if !st.ExpiresAt.After(now) {
			delete(m.state.oauthStates, hash)
			n++
		}
	}
	return n, nil
}

func (m *MemoryStore) UpsertUserOAuthConnection(_ context.Context, conn UserOAuthConnection) (UserOAuthConnection, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	key := userOAuthKey(conn.UserID, conn.AppID)
	if existing, ok := m.state.userOAuthConns[key]; ok {
		conn.ID = existing.ID
		conn.CreatedAt = existing.CreatedAt
		// Match Postgres ON CONFLICT DO UPDATE semantics: UpsertUserOAuthConnection preserves
		// existing tool discovery snapshots (updated exclusively via UpdateUserOAuthConnectionTools).
		conn.DiscoveredTools = existing.DiscoveredTools
		conn.ToolCount = existing.ToolCount
		conn.ToolsTruncated = existing.ToolsTruncated
		conn.LastSyncedAt = cloneTimePtr(existing.LastSyncedAt)
	} else {
		if conn.ID == "" {
			conn.ID = uuid.NewString()
		}
		if conn.CreatedAt.IsZero() {
			conn.CreatedAt = now
		}
	}
	if conn.Status == "" {
		conn.Status = protocol.OAuthStatusConnected
	}
	if strings.TrimSpace(conn.TokenType) == "" {
		conn.TokenType = "Bearer"
	}
	conn.UpdatedAt = now
	saved := cloneUserOAuthConn(conn)
	m.state.userOAuthConns[key] = saved
	return cloneUserOAuthConn(saved), nil
}

func (m *MemoryStore) GetUserOAuthConnection(_ context.Context, userID, appID string) (UserOAuthConnection, error) {
	unlock := m.lock()
	defer unlock()
	conn, ok := m.state.userOAuthConns[userOAuthKey(userID, appID)]
	if !ok {
		return UserOAuthConnection{}, ErrNotFound
	}
	return cloneUserOAuthConn(conn), nil
}

func (m *MemoryStore) ListUserOAuthConnections(_ context.Context, userID string) ([]UserOAuthConnection, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]UserOAuthConnection, 0)
	for _, conn := range m.state.userOAuthConns {
		if conn.UserID == userID {
			out = append(out, cloneUserOAuthConn(conn))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].AppID < out[j].AppID
	})
	return out, nil
}

func (m *MemoryStore) UpdateUserOAuthConnectionStatus(_ context.Context, userID, appID string, status protocol.OAuthConnectionStatus, lastError string) (UserOAuthConnection, error) {
	unlock := m.lock()
	defer unlock()
	key := userOAuthKey(userID, appID)
	conn, ok := m.state.userOAuthConns[key]
	if !ok {
		return UserOAuthConnection{}, ErrNotFound
	}
	conn.Status = status
	conn.LastError = lastError
	conn.UpdatedAt = time.Now().UTC()
	m.state.userOAuthConns[key] = conn
	return cloneUserOAuthConn(conn), nil
}

func (m *MemoryStore) UpdateUserOAuthConnectionTools(_ context.Context, userID, appID string, tools []protocol.MCPToolMeta, truncated bool, syncedAt time.Time, lastError string) (UserOAuthConnection, error) {
	unlock := m.lock()
	defer unlock()
	key := userOAuthKey(userID, appID)
	conn, ok := m.state.userOAuthConns[key]
	if !ok {
		return UserOAuthConnection{}, ErrNotFound
	}
	if syncedAt.IsZero() {
		syncedAt = time.Now().UTC()
	} else {
		syncedAt = syncedAt.UTC()
	}
	conn.DiscoveredTools = tools
	conn.ToolCount = len(tools)
	conn.ToolsTruncated = truncated
	t := syncedAt
	conn.LastSyncedAt = &t
	conn.LastError = lastError
	conn.UpdatedAt = time.Now().UTC()
	saved := cloneUserOAuthConn(conn)
	m.state.userOAuthConns[key] = saved
	return cloneUserOAuthConn(saved), nil
}

func (m *MemoryStore) DeleteUserOAuthConnection(_ context.Context, userID, appID string) error {
	unlock := m.lock()
	defer unlock()
	key := userOAuthKey(userID, appID)
	if _, ok := m.state.userOAuthConns[key]; !ok {
		return ErrNotFound
	}
	delete(m.state.userOAuthConns, key)
	sourceKey := protocol.OAuthAppSourceKey(appID)
	for ovKey, ov := range m.state.botConnectorOverride {
		if ov.UserID == userID && ov.SourceKey == sourceKey {
			delete(m.state.botConnectorOverride, ovKey)
		}
	}
	return nil
}

func (m *MemoryStore) CreateMCPServer(_ context.Context, srv MCPServer) (MCPServer, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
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
	if srv.CreatedAt.IsZero() {
		srv.CreatedAt = now
	}
	srv.UpdatedAt = now
	saved := cloneMCPServer(srv)
	m.state.mcpServers[saved.ID] = saved
	return cloneMCPServer(saved), nil
}

func (m *MemoryStore) GetMCPServerByID(_ context.Context, id string) (MCPServer, error) {
	unlock := m.lock()
	defer unlock()
	srv, ok := m.state.mcpServers[strings.TrimSpace(id)]
	if !ok {
		return MCPServer{}, ErrNotFound
	}
	return cloneMCPServer(srv), nil
}

func (m *MemoryStore) ListMCPServers(_ context.Context, scope protocol.MCPScope, ownerUserID *string) ([]MCPServer, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]MCPServer, 0)
	for _, srv := range m.state.mcpServers {
		if scope != "" && srv.Scope != scope {
			continue
		}
		if ownerUserID != nil {
			if srv.OwnerUserID == nil || *srv.OwnerUserID != *ownerUserID {
				continue
			}
		} else if scope == protocol.MCPScopeGlobal && srv.OwnerUserID != nil {
			continue
		}
		out = append(out, cloneMCPServer(srv))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) ListBotMCPServers(_ context.Context, userID, botID string) ([]MCPServer, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]MCPServer, 0)
	for _, srv := range m.state.mcpServers {
		if srv.Scope != protocol.MCPScopeBot {
			continue
		}
		if srv.OwnerUserID == nil || *srv.OwnerUserID != userID {
			continue
		}
		if srv.BotID == nil || *srv.BotID != botID {
			continue
		}
		out = append(out, cloneMCPServer(srv))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) AcquireUserMCPLock(_ context.Context, _ string) error {
	return nil
}

func (m *MemoryStore) CountUserMCPServers(_ context.Context, userID string) (int, error) {
	unlock := m.lock()
	defer unlock()
	count := 0
	for _, srv := range m.state.mcpServers {
		if (srv.Scope == protocol.MCPScopeUser || srv.Scope == protocol.MCPScopeBot) && srv.OwnerUserID != nil && *srv.OwnerUserID == userID {
			count++
		}
	}
	return count, nil
}

func (m *MemoryStore) UpdateMCPServer(_ context.Context, srv MCPServer) (MCPServer, error) {
	unlock := m.lock()
	defer unlock()
	existing, ok := m.state.mcpServers[srv.ID]
	if !ok {
		return MCPServer{}, ErrNotFound
	}
	// Preserve immutable ownership/scope fields, matching PostgresStore.UpdateMCPServer.
	srv.Scope = existing.Scope
	if existing.OwnerUserID != nil {
		u := *existing.OwnerUserID
		srv.OwnerUserID = &u
	} else {
		srv.OwnerUserID = nil
	}
	if existing.BotID != nil {
		b := *existing.BotID
		srv.BotID = &b
	} else {
		srv.BotID = nil
	}
	if srv.Scope == protocol.MCPScopeUser || srv.Scope == protocol.MCPScopeBot {
		srv.ForceReadOnly = false
	}
	srv.CreatedAt = existing.CreatedAt
	srv.UpdatedAt = time.Now().UTC()
	saved := cloneMCPServer(srv)
	m.state.mcpServers[srv.ID] = saved
	return cloneMCPServer(saved), nil
}

func (m *MemoryStore) DeleteMCPServer(_ context.Context, id string) error {
	unlock := m.lock()
	defer unlock()
	id = strings.TrimSpace(id)
	if _, ok := m.state.mcpServers[id]; !ok {
		return ErrNotFound
	}
	delete(m.state.mcpServers, id)
	for key, pref := range m.state.userMCPPrefs {
		if pref.MCPServerID == id {
			delete(m.state.userMCPPrefs, key)
		}
	}
	sourceKey := protocol.MCPSourceKey(id)
	for key, ov := range m.state.botConnectorOverride {
		if ov.SourceKey == sourceKey {
			delete(m.state.botConnectorOverride, key)
		}
	}
	return nil
}

func (m *MemoryStore) UpsertUserMCPPreference(_ context.Context, pref UserMCPPreference) (UserMCPPreference, error) {
	unlock := m.lock()
	defer unlock()
	pref.UpdatedAt = time.Now().UTC()
	m.state.userMCPPrefs[userMCPPrefKey(pref.UserID, pref.MCPServerID)] = pref
	return pref, nil
}

func (m *MemoryStore) ListUserMCPPreferences(_ context.Context, userID string) ([]UserMCPPreference, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]UserMCPPreference, 0)
	for _, pref := range m.state.userMCPPrefs {
		if pref.UserID == userID {
			out = append(out, pref)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].MCPServerID < out[j].MCPServerID
	})
	return out, nil
}

func (m *MemoryStore) UpsertBotConnectorOverride(_ context.Context, ov BotConnectorOverride) (BotConnectorOverride, error) {
	unlock := m.lock()
	defer unlock()
	ov.UpdatedAt = time.Now().UTC()
	m.state.botConnectorOverride[botConnectorOverrideKey(ov.BotID, ov.SourceKey)] = ov
	return ov, nil
}

func (m *MemoryStore) ListBotConnectorOverrides(_ context.Context, userID, botID string) ([]BotConnectorOverride, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]BotConnectorOverride, 0)
	for _, ov := range m.state.botConnectorOverride {
		if ov.UserID == userID && ov.BotID == botID {
			out = append(out, ov)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].SourceKey < out[j].SourceKey
	})
	return out, nil
}

func (m *MemoryStore) CreateToolApproval(_ context.Context, a ToolApproval) (ToolApproval, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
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
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	if a.UpdatedAt.IsZero() {
		a.UpdatedAt = now
	}
	saved := cloneToolApproval(a)
	m.state.toolApprovals[saved.ID] = saved
	return cloneToolApproval(saved), nil
}

func (m *MemoryStore) GetToolApprovalByID(_ context.Context, userID, approvalID string) (ToolApproval, error) {
	unlock := m.lock()
	defer unlock()
	a, ok := m.state.toolApprovals[strings.TrimSpace(approvalID)]
	if !ok || a.UserID != userID {
		return ToolApproval{}, ErrNotFound
	}
	return cloneToolApproval(a), nil
}

func (m *MemoryStore) ListToolApprovalsByMessageIDs(_ context.Context, userID string, messageIDs []string) (map[string][]ToolApproval, error) {
	unlock := m.lock()
	defer unlock()
	res := make(map[string][]ToolApproval)
	if len(messageIDs) == 0 {
		return res, nil
	}
	targets := make(map[string]struct{}, len(messageIDs))
	for _, id := range messageIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			targets[trimmed] = struct{}{}
		}
	}
	for _, a := range m.state.toolApprovals {
		if a.UserID != userID {
			continue
		}
		if _, ok := targets[a.MessageID]; !ok {
			continue
		}
		res[a.MessageID] = append(res[a.MessageID], cloneToolApproval(a))
	}
	for msgID := range res {
		list := res[msgID]
		sort.Slice(list, func(i, j int) bool {
			if !list[i].CreatedAt.Equal(list[j].CreatedAt) {
				return list[i].CreatedAt.Before(list[j].CreatedAt)
			}
			return list[i].ID < list[j].ID
		})
		res[msgID] = list
	}
	return res, nil
}

func (m *MemoryStore) ListToolApprovalsByBot(_ context.Context, userID, botID string, statusFilter *protocol.ToolApprovalStatus) ([]ToolApproval, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]ToolApproval, 0)
	for _, a := range m.state.toolApprovals {
		if a.UserID != userID || a.BotID != botID {
			continue
		}
		if statusFilter != nil && a.Status != *statusFilter {
			continue
		}
		out = append(out, cloneToolApproval(a))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) ClaimToolApprovalForExecution(ctx context.Context, userID, approvalID string, sessionID *string, now time.Time) (ToolApproval, bool, error) {
	return m.ClaimToolApprovalForExecutionWithAudit(ctx, userID, approvalID, ToolApprovalDecisionAudit{
		SessionID:  sessionID,
		DecidedVia: "button",
	}, now)
}

func (m *MemoryStore) CancelToolApproval(ctx context.Context, userID, approvalID string, sessionID *string, now time.Time) (ToolApproval, bool, error) {
	return m.CancelToolApprovalWithAudit(ctx, userID, approvalID, ToolApprovalDecisionAudit{
		SessionID:    sessionID,
		DecidedVia:   "button",
		CancelReason: "user_canceled",
	}, now)
}

func (m *MemoryStore) CompleteToolApproval(_ context.Context, userID, approvalID string, status protocol.ToolApprovalStatus, resultSummary, errMsg string, now time.Time) (ToolApproval, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	a, ok := m.state.toolApprovals[strings.TrimSpace(approvalID)]
	if !ok || a.UserID != userID || a.Status != protocol.ToolApprovalExecuting {
		return ToolApproval{}, ErrNotFound
	}
	a.Status = status
	a.ResultSummary = resultSummary
	a.ErrorMessage = errMsg
	a.UpdatedAt = now
	m.state.toolApprovals[a.ID] = a
	return cloneToolApproval(a), nil
}

func (m *MemoryStore) ExpirePendingToolApprovals(_ context.Context, now time.Time, limit int) ([]ToolApproval, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 {
		limit = 100
	}
	due := make([]ToolApproval, 0)
	for _, a := range m.state.toolApprovals {
		if a.Status == protocol.ToolApprovalPending && !a.ExpiresAt.After(now) {
			due = append(due, a)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		return due[i].ID < due[j].ID
	})
	if len(due) > limit {
		due = due[:limit]
	}
	out := make([]ToolApproval, 0, len(due))
	for _, a := range due {
		a.Status = protocol.ToolApprovalExpired
		a.UpdatedAt = now
		m.state.toolApprovals[a.ID] = a
		out = append(out, cloneToolApproval(a))
	}
	return out, nil
}

func (m *MemoryStore) FailStaleExecutingToolApprovals(_ context.Context, staleBefore time.Time, errMsg string, now time.Time, limit int) ([]ToolApproval, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	staleBefore = staleBefore.UTC()
	if limit <= 0 {
		limit = 100
	}
	due := make([]ToolApproval, 0)
	for _, a := range m.state.toolApprovals {
		if a.Status == protocol.ToolApprovalExecuting && !a.UpdatedAt.After(staleBefore) {
			due = append(due, a)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		return due[i].ID < due[j].ID
	})
	if len(due) > limit {
		due = due[:limit]
	}
	out := make([]ToolApproval, 0, len(due))
	for _, a := range due {
		a.Status = protocol.ToolApprovalFailed
		a.ErrorMessage = errMsg
		a.UpdatedAt = now
		m.state.toolApprovals[a.ID] = a
		out = append(out, cloneToolApproval(a))
	}
	return out, nil
}

func (m *MemoryStore) CancelPendingToolApprovalsByMessage(_ context.Context, userID, botID, messageID string, now time.Time) ([]ToolApproval, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	due := make([]ToolApproval, 0)
	for _, a := range m.state.toolApprovals {
		if a.UserID == userID && a.BotID == botID && a.MessageID == messageID && a.Status == protocol.ToolApprovalPending {
			due = append(due, a)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		return due[i].ID < due[j].ID
	})
	out := make([]ToolApproval, 0, len(due))
	for _, a := range due {
		a.Status = protocol.ToolApprovalCanceled
		t := now
		a.DecidedAt = &t
		a.UpdatedAt = now
		m.state.toolApprovals[a.ID] = a
		out = append(out, cloneToolApproval(a))
	}
	return out, nil
}

func (m *MemoryStore) CancelPendingToolApprovalsBySourceKey(_ context.Context, userID *string, sourceKey string, now time.Time) ([]ToolApproval, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	due := make([]ToolApproval, 0)
	for _, a := range m.state.toolApprovals {
		if a.SourceKey != sourceKey || a.Status != protocol.ToolApprovalPending {
			continue
		}
		if userID != nil && a.UserID != *userID {
			continue
		}
		due = append(due, a)
	}
	sort.Slice(due, func(i, j int) bool {
		return due[i].ID < due[j].ID
	})
	out := make([]ToolApproval, 0, len(due))
	for _, a := range due {
		a.Status = protocol.ToolApprovalCanceled
		t := now
		a.DecidedAt = &t
		a.UpdatedAt = now
		m.state.toolApprovals[a.ID] = a
		out = append(out, cloneToolApproval(a))
	}
	return out, nil
}
