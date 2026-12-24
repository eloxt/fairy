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

func cloneOAuthApp(a OAuthApp) OAuthApp {
	if a.UpdatedBy != nil {
		v := *a.UpdatedBy
		a.UpdatedBy = &v
	}
	return a
}

func cloneOAuthState(s OAuthState) OAuthState {
	if s.ConnectorKeys != nil {
		s.ConnectorKeys = append([]string(nil), s.ConnectorKeys...)
	}
	if s.MCPServerID != nil {
		v := *s.MCPServerID
		s.MCPServerID = &v
	}
	if s.ConsumedAt != nil {
		t := *s.ConsumedAt
		s.ConsumedAt = &t
	}
	return s
}

func cloneUserOAuthConn(c UserOAuthConnection) UserOAuthConnection {
	if c.Scopes != nil {
		c.Scopes = append([]string(nil), c.Scopes...)
	}
	if c.TokenExpiresAt != nil {
		t := *c.TokenExpiresAt
		c.TokenExpiresAt = &t
	}
	return c
}

func cloneMCPServer(s MCPServer) MCPServer {
	if s.OwnerUserID != nil {
		v := *s.OwnerUserID
		s.OwnerUserID = &v
	}
	if s.LastSyncedAt != nil {
		t := *s.LastSyncedAt
		s.LastSyncedAt = &t
	}
	if s.DiscoveredTools != nil {
		raw, _ := json.Marshal(s.DiscoveredTools)
		var cp []protocol.MCPToolMeta
		_ = json.Unmarshal(raw, &cp)
		s.DiscoveredTools = cp
	}
	return s
}

func cloneToolApproval(a ToolApproval) ToolApproval {
	if a.RunID != nil {
		v := *a.RunID
		a.RunID = &v
	}
	if a.DecidedBySessionID != nil {
		v := *a.DecidedBySessionID
		a.DecidedBySessionID = &v
	}
	if a.DecidedAt != nil {
		t := *a.DecidedAt
		a.DecidedAt = &t
	}
	if a.HumanFields != nil {
		a.HumanFields = append([]protocol.ToolApprovalFieldDTO(nil), a.HumanFields...)
	}
	return a
}

func userOAuthKey(userID string, connectorKey protocol.OAuthConnectorKey) string {
	return userID + ":" + string(connectorKey)
}

func userMCPPrefKey(userID, mcpServerID string) string {
	return userID + ":" + mcpServerID
}

func botConnectorOverrideKey(botID, sourceKey string) string {
	return botID + ":" + sourceKey
}

func (m *MemoryStore) UpsertOAuthApp(_ context.Context, app OAuthApp) (OAuthApp, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	existing, ok := m.state.oauthApps[app.Provider]
	if ok {
		app.CreatedAt = existing.CreatedAt
	} else if app.CreatedAt.IsZero() {
		app.CreatedAt = now
	}
	app.UpdatedAt = now
	saved := cloneOAuthApp(app)
	m.state.oauthApps[app.Provider] = saved
	return cloneOAuthApp(saved), nil
}

func (m *MemoryStore) GetOAuthApp(_ context.Context, provider protocol.OAuthProvider) (OAuthApp, error) {
	unlock := m.lock()
	defer unlock()
	app, ok := m.state.oauthApps[provider]
	if !ok {
		return OAuthApp{}, ErrNotFound
	}
	return cloneOAuthApp(app), nil
}

func (m *MemoryStore) ListOAuthApps(_ context.Context) ([]OAuthApp, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]OAuthApp, 0, len(m.state.oauthApps))
	for _, app := range m.state.oauthApps {
		out = append(out, cloneOAuthApp(app))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Provider < out[j].Provider
	})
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
	key := userOAuthKey(conn.UserID, conn.ConnectorKey)
	if existing, ok := m.state.userOAuthConns[key]; ok {
		conn.ID = existing.ID
		conn.CreatedAt = existing.CreatedAt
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
	conn.UpdatedAt = now
	saved := cloneUserOAuthConn(conn)
	m.state.userOAuthConns[key] = saved
	return cloneUserOAuthConn(saved), nil
}

func (m *MemoryStore) GetUserOAuthConnection(_ context.Context, userID string, connectorKey protocol.OAuthConnectorKey) (UserOAuthConnection, error) {
	unlock := m.lock()
	defer unlock()
	conn, ok := m.state.userOAuthConns[userOAuthKey(userID, connectorKey)]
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
		return out[i].ConnectorKey < out[j].ConnectorKey
	})
	return out, nil
}

func (m *MemoryStore) UpdateUserOAuthConnectionStatus(_ context.Context, userID string, connectorKey protocol.OAuthConnectorKey, status protocol.OAuthConnectionStatus, lastError string) (UserOAuthConnection, error) {
	unlock := m.lock()
	defer unlock()
	key := userOAuthKey(userID, connectorKey)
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

func (m *MemoryStore) DeleteUserOAuthConnection(_ context.Context, userID string, connectorKey protocol.OAuthConnectorKey) error {
	unlock := m.lock()
	defer unlock()
	key := userOAuthKey(userID, connectorKey)
	if _, ok := m.state.userOAuthConns[key]; !ok {
		return ErrNotFound
	}
	delete(m.state.userOAuthConns, key)
	sourceKey := connectorKey.SourceKey()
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
	if srv.Scope == protocol.MCPScopeUser {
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

func (m *MemoryStore) CountUserMCPServers(_ context.Context, userID string) (int, error) {
	unlock := m.lock()
	defer unlock()
	count := 0
	for _, srv := range m.state.mcpServers {
		if srv.Scope == protocol.MCPScopeUser && srv.OwnerUserID != nil && *srv.OwnerUserID == userID {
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
	if srv.Scope == protocol.MCPScopeUser {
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

func (m *MemoryStore) ClaimToolApprovalForExecution(_ context.Context, userID, approvalID string, sessionID *string, now time.Time) (ToolApproval, bool, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	a, ok := m.state.toolApprovals[strings.TrimSpace(approvalID)]
	if !ok || a.UserID != userID {
		return ToolApproval{}, false, ErrNotFound
	}
	if a.Status != protocol.ToolApprovalPending {
		return cloneToolApproval(a), false, nil
	}
	if !a.ExpiresAt.After(now) {
		a.Status = protocol.ToolApprovalExpired
		a.UpdatedAt = now
		m.state.toolApprovals[a.ID] = a
		return cloneToolApproval(a), false, nil
	}
	a.Status = protocol.ToolApprovalExecuting
	if sessionID != nil && *sessionID != "" {
		v := *sessionID
		a.DecidedBySessionID = &v
	}
	t := now
	a.DecidedAt = &t
	a.UpdatedAt = now
	m.state.toolApprovals[a.ID] = a
	return cloneToolApproval(a), true, nil
}

func (m *MemoryStore) CancelToolApproval(_ context.Context, userID, approvalID string, sessionID *string, now time.Time) (ToolApproval, bool, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	a, ok := m.state.toolApprovals[strings.TrimSpace(approvalID)]
	if !ok || a.UserID != userID {
		return ToolApproval{}, false, ErrNotFound
	}
	if a.Status != protocol.ToolApprovalPending {
		return cloneToolApproval(a), false, nil
	}
	if !a.ExpiresAt.After(now) {
		a.Status = protocol.ToolApprovalExpired
		a.UpdatedAt = now
		m.state.toolApprovals[a.ID] = a
		return cloneToolApproval(a), false, nil
	}
	a.Status = protocol.ToolApprovalCanceled
	if sessionID != nil && *sessionID != "" {
		v := *sessionID
		a.DecidedBySessionID = &v
	}
	t := now
	a.DecidedAt = &t
	a.UpdatedAt = now
	m.state.toolApprovals[a.ID] = a
	return cloneToolApproval(a), true, nil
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
