package connector

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/mcpclient"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	personalMCPPolicyKey       = "personal_mcp_policy"
	oauthStateTTL              = 10 * time.Minute
	tokenRefreshEarlyWindow    = 5 * time.Minute
	oauthRefreshDistLockTTL    = 15 * time.Second
	defaultMaxPersonalMCPCount = 10
	maxPersonalMCPLimit        = 50
	maxStoredErrorRunes        = 512
)

type OAuthCallbackResult struct {
	Success         bool
	Provider        protocol.OAuthProvider
	AccountLabel    string
	ConnectorLabels []string
	Message         string
}

// Service manages OAuth applications, per-user OAuth bindings, remote MCP servers,
// per-bot connector overrides, and execution of curated + remote MCP tools.
type Service struct {
	store                 store.Store
	bus                   realtime.RealtimeBus
	cache                 realtime.StateCache
	secretKey             string
	publicBaseURL         string
	allowPrivateSharedMCP bool
	allowInsecureMCPInDev bool
	endpoints             Endpoints
	oauthHTTP             *http.Client
	mcpSafetyOverride     *MCPSafetyOverride
	nowFn                 func() time.Time
	onApprovalCanceled    func(ctx context.Context, row store.ToolApproval)

	refreshLocks sync.Map // key: userID + ":" + connectorKey -> *sync.Mutex

	callbackMu       sync.Mutex
	callbackInflight map[string]*oauthCallbackFlight
}

type oauthCallbackFlight struct {
	done chan struct{}
	res  OAuthCallbackResult
}

// CloseIdleConnections releases idle HTTP connections held by the OAuth token-exchange client.
func (s *Service) CloseIdleConnections() {
	if s != nil && s.oauthHTTP != nil {
		s.oauthHTTP.CloseIdleConnections()
	}
}

func NewService(st store.Store, bus realtime.RealtimeBus, cache realtime.StateCache, cfg ServiceConfig) *Service {
	oauthClient := cfg.OAuthHTTPClient
	if oauthClient == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = http.ProxyFromEnvironment
		oauthClient = &http.Client{
			Transport: tr,
			Timeout:   20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	nowFn := cfg.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	pubBase := strings.TrimRight(strings.TrimSpace(cfg.PublicBaseURL), "/")
	if pubBase == "" {
		pubBase = "http://127.0.0.1:8080"
	}
	return &Service{
		store:                 st,
		bus:                   bus,
		cache:                 cache,
		secretKey:             cfg.SecretKey,
		publicBaseURL:         pubBase,
		allowPrivateSharedMCP: cfg.AllowPrivateSharedMCP,
		allowInsecureMCPInDev: cfg.AllowInsecureMCPInDev,
		endpoints:             cfg.Endpoints.withDefaults(),
		oauthHTTP:             oauthClient,
		mcpSafetyOverride:     cfg.MCPSafetyOverride,
		nowFn:                 nowFn,
	}
}

func (s *Service) now() time.Time {
	return s.nowFn().UTC()
}

func (s *Service) SetNowFunc(fn func() time.Time) {
	if fn != nil {
		s.nowFn = fn
	}
}

func (s *Service) SetOnApprovalCanceled(fn func(ctx context.Context, row store.ToolApproval)) {
	s.onApprovalCanceled = fn
}

// WarnIfInsecureOAuthCallback emits a clear startup warning if any OAuth app is enabled
// while PublicBaseURL falls back to a non-HTTPS localhost address in non-dev/test environments.
func (s *Service) WarnIfInsecureOAuthCallback(ctx context.Context, logger *slog.Logger, nonDev bool) bool {
	if !nonDev {
		return false
	}
	u, err := url.Parse(s.publicBaseURL)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	isInsecureLocal := scheme != "https" && (host == "localhost" || host == "127.0.0.1" || host == "::1")
	if !isInsecureLocal {
		return false
	}
	apps, err := s.store.ListOAuthApps(ctx)
	if err != nil {
		return false
	}
	var enabled []string
	for _, a := range apps {
		if a.IsEnabled {
			enabled = append(enabled, string(a.Provider))
		}
	}
	if len(enabled) == 0 {
		return false
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn("enabled OAuth applications detected with non-HTTPS localhost FAIRY_PUBLIC_BASE_URL; remote OAuth callbacks will fail",
		"public_base_url", s.publicBaseURL,
		"enabled_providers", strings.Join(enabled, ","),
	)
	return true
}

func (s *Service) enabledOAuthProviders(ctx context.Context) map[protocol.OAuthProvider]bool {
	out := make(map[protocol.OAuthProvider]bool)
	apps, err := s.store.ListOAuthApps(ctx)
	if err != nil {
		return out
	}
	for _, a := range apps {
		if a.IsEnabled && strings.TrimSpace(a.ClientID) != "" && a.ClientSecretEnc != "" {
			out[a.Provider] = true
		}
	}
	return out
}

func sanitizeBoundedError(msg string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = maxStoredErrorRunes
	}
	cleaned := strings.TrimSpace(strings.ToValidUTF8(msg, " "))
	var sb strings.Builder
	sb.Grow(len(cleaned))
	lastSpace := true
	for _, r := range cleaned {
		if r < 0x20 || r == 0x7f {
			if !lastSpace {
				sb.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if r == ' ' {
			if !lastSpace {
				sb.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		sb.WriteRune(r)
		lastSpace = false
	}
	return truncateRunes(strings.TrimSpace(sb.String()), maxRunes)
}

func (s *Service) callbackURL(provider protocol.OAuthProvider) string {
	return fmt.Sprintf("%s/v1/oauth/callback/%s", s.publicBaseURL, provider)
}

// --- Admin OAuth App Management ---

func (s *Service) ListAdminOAuthApps(ctx context.Context) (protocol.AdminOAuthAppsResponse, error) {
	rows, err := s.store.ListOAuthApps(ctx)
	if err != nil {
		return protocol.AdminOAuthAppsResponse{}, err
	}
	byProvider := make(map[protocol.OAuthProvider]store.OAuthApp, len(rows))
	for _, r := range rows {
		byProvider[r.Provider] = r
	}
	out := make([]protocol.AdminOAuthAppDTO, 0, len(adminProviderOrder))
	for _, pm := range adminProviderOrder {
		if app, ok := byProvider[pm.Provider]; ok {
			out = append(out, s.toAdminOAuthAppDTO(pm, app))
		} else {
			out = append(out, protocol.AdminOAuthAppDTO{
				Provider:    pm.Provider,
				DisplayName: pm.DisplayName,
				CallbackURL: s.callbackURL(pm.Provider),
				IsEnabled:   false,
			})
		}
	}
	return protocol.AdminOAuthAppsResponse{Apps: out}, nil
}

func (s *Service) UpsertAdminOAuthApp(ctx context.Context, adminUserID string, provider protocol.OAuthProvider, req protocol.UpsertOAuthAppRequest) (protocol.AdminOAuthAppDTO, error) {
	if !provider.IsValid() {
		return protocol.AdminOAuthAppDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "unsupported oauth provider")
	}
	clientID := strings.TrimSpace(req.ClientID)
	clientSecret := strings.TrimSpace(req.ClientSecret)

	existing, err := s.store.GetOAuthApp(ctx, provider)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return protocol.AdminOAuthAppDTO{}, err
	}
	secretEnc := existing.ClientSecretEnc
	if clientSecret != "" {
		enc, err := config.EncryptSecret(s.secretKey, clientSecret)
		if err != nil {
			return protocol.AdminOAuthAppDTO{}, fmt.Errorf("encrypt oauth client secret: %w", err)
		}
		secretEnc = enc
	}
	if req.IsEnabled && (clientID == "" || secretEnc == "") {
		return protocol.AdminOAuthAppDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "enabling OAuth app requires both client_id and client_secret")
	}

	now := s.now()
	uid := adminUserID
	saved, err := s.store.UpsertOAuthApp(ctx, store.OAuthApp{
		Provider:        provider,
		ClientID:        clientID,
		ClientSecretEnc: secretEnc,
		IsEnabled:       req.IsEnabled,
		UpdatedBy:       &uid,
		CreatedAt:       now,
		UpdatedAt:       now,
	})
	if err != nil {
		return protocol.AdminOAuthAppDTO{}, err
	}
	var pm providerMetadata
	for _, item := range adminProviderOrder {
		if item.Provider == provider {
			pm = item
			break
		}
	}
	return s.toAdminOAuthAppDTO(pm, saved), nil
}

func (s *Service) toAdminOAuthAppDTO(pm providerMetadata, app store.OAuthApp) protocol.AdminOAuthAppDTO {
	dto := protocol.AdminOAuthAppDTO{
		Provider:        pm.Provider,
		DisplayName:     pm.DisplayName,
		ClientID:        app.ClientID,
		HasClientSecret: app.ClientSecretEnc != "",
		CallbackURL:     s.callbackURL(pm.Provider),
		IsEnabled:       app.IsEnabled,
	}
	if !app.UpdatedAt.IsZero() {
		t := app.UpdatedAt.UTC()
		dto.UpdatedAt = &t
	}
	if app.ClientSecretEnc != "" {
		if plain, err := config.DecryptSecret(s.secretKey, app.ClientSecretEnc); err == nil && plain != "" {
			dto.ClientSecretMasked = config.MaskAPIKey(plain)
		} else {
			dto.ClientSecretMasked = "****"
		}
	}
	return dto
}

// --- Personal MCP Policy ---

func (s *Service) GetPersonalMCPPolicy(ctx context.Context) (protocol.PersonalMCPPolicyDTO, error) {
	policy := protocol.PersonalMCPPolicyDTO{
		AllowPersonalMCP: true,
		MaxPerUser:       defaultMaxPersonalMCPCount,
	}
	rec, ok, err := s.store.GetSetting(ctx, personalMCPPolicyKey)
	if err != nil {
		return policy, err
	}
	if ok && len(rec.ValueJSON) > 0 {
		_ = json.Unmarshal(rec.ValueJSON, &policy)
	}
	if policy.MaxPerUser <= 0 {
		policy.MaxPerUser = defaultMaxPersonalMCPCount
	}
	return policy, nil
}

func (s *Service) UpdatePersonalMCPPolicy(ctx context.Context, req protocol.PersonalMCPPolicyDTO) (protocol.PersonalMCPPolicyDTO, error) {
	if req.MaxPerUser < 1 || req.MaxPerUser > maxPersonalMCPLimit {
		return protocol.PersonalMCPPolicyDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("max_per_user must be between 1 and %d", maxPersonalMCPLimit))
	}
	raw, _ := json.Marshal(req)
	if _, err := s.store.SetSetting(ctx, personalMCPPolicyKey, raw); err != nil {
		return protocol.PersonalMCPPolicyDTO{}, err
	}
	return req, nil
}

// --- User Connections Overview ---

func (s *Service) GetUserConnectionsOverview(ctx context.Context, userID string) (protocol.ConnectionsOverviewResponse, error) {
	apps, err := s.store.ListOAuthApps(ctx)
	if err != nil {
		return protocol.ConnectionsOverviewResponse{}, err
	}
	enabledProviders := make(map[protocol.OAuthProvider]bool, len(apps))
	for _, a := range apps {
		if a.IsEnabled && strings.TrimSpace(a.ClientID) != "" && a.ClientSecretEnc != "" {
			enabledProviders[a.Provider] = true
		}
	}

	userConns, err := s.store.ListUserOAuthConnections(ctx, userID)
	if err != nil {
		return protocol.ConnectionsOverviewResponse{}, err
	}
	connByKey := make(map[protocol.OAuthConnectorKey]store.UserOAuthConnection, len(userConns))
	for _, c := range userConns {
		connByKey[c.ConnectorKey] = c
	}

	oauthItems := make([]protocol.UserOAuthConnectorItemDTO, 0, len(userConnectorOrder))
	for _, meta := range userConnectorOrder {
		if !enabledProviders[meta.Provider] {
			continue
		}
		item := protocol.UserOAuthConnectorItemDTO{
			ConnectorKey: meta.Key,
			Provider:     meta.Provider,
			SourceKey:    meta.Key.SourceKey(),
			DisplayName:  meta.DisplayName,
			Description:  meta.Description,
			Status:       protocol.OAuthStatusDisconnected,
		}
		if c, ok := connByKey[meta.Key]; ok {
			item.Status = c.Status
			item.AccountLabel = c.AccountLabel
			item.LastError = c.LastError
			t := c.UpdatedAt.UTC()
			item.UpdatedAt = &t
		}
		oauthItems = append(oauthItems, item)
	}

	globalServers, err := s.store.ListMCPServers(ctx, protocol.MCPScopeGlobal, nil)
	if err != nil {
		return protocol.ConnectionsOverviewResponse{}, err
	}
	prefs, err := s.store.ListUserMCPPreferences(ctx, userID)
	if err != nil {
		return protocol.ConnectionsOverviewResponse{}, err
	}
	prefMap := make(map[string]bool, len(prefs))
	for _, p := range prefs {
		prefMap[p.MCPServerID] = p.IsEnabled
	}

	sharedDTOs := make([]protocol.MCPServerDTO, 0, len(globalServers))
	for _, srv := range globalServers {
		if !srv.IsEnabled {
			continue
		}
		userEnabled := true
		if v, ok := prefMap[srv.ID]; ok {
			userEnabled = v
		}
		dto := s.toMCPServerDTO(srv, false)
		dto.UserEnabled = &userEnabled
		sharedDTOs = append(sharedDTOs, dto)
	}

	uid := userID
	personalServers, err := s.store.ListMCPServers(ctx, protocol.MCPScopeUser, &uid)
	if err != nil {
		return protocol.ConnectionsOverviewResponse{}, err
	}
	personalDTOs := make([]protocol.MCPServerDTO, 0, len(personalServers))
	for _, srv := range personalServers {
		personalDTOs = append(personalDTOs, s.toMCPServerDTO(srv, true))
	}

	policy, err := s.GetPersonalMCPPolicy(ctx)
	if err != nil {
		return protocol.ConnectionsOverviewResponse{}, err
	}

	return protocol.ConnectionsOverviewResponse{
		OAuthConnectors:     oauthItems,
		CanConnectGoogleAll: enabledProviders[protocol.OAuthProviderGoogle],
		SharedMCPServers:    sharedDTOs,
		PersonalMCPServers:  personalDTOs,
		PersonalPolicy:      policy,
	}, nil
}

// --- OAuth Cloud Flow ---

func (s *Service) StartOAuth(ctx context.Context, userID string, connectorKey protocol.OAuthConnectorKey) (protocol.StartOAuthResponse, error) {
	provider := connectorKey.Provider()
	if provider == "" {
		return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "unsupported oauth connector")
	}

	var keys []protocol.OAuthConnectorKey
	if connectorKey == protocol.ConnectorGoogleAll {
		keys = []protocol.OAuthConnectorKey{protocol.ConnectorGoogleCalendar, protocol.ConnectorGoogleGmail}
	} else if connectorKey.IsStoredConnector() {
		keys = []protocol.OAuthConnectorKey{connectorKey}
	} else {
		return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "unsupported oauth connector")
	}

	app, err := s.store.GetOAuthApp(ctx, provider)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "OAuth application is not configured by administrator")
		}
		return protocol.StartOAuthResponse{}, err
	}
	if !app.IsEnabled || strings.TrimSpace(app.ClientID) == "" || app.ClientSecretEnc == "" {
		return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "OAuth application is disabled")
	}

	stateRaw, err := randomBase64URL(32)
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}
	verifier, err := randomBase64URL(32)
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}
	verifierEnc, err := config.EncryptSecret(s.secretKey, verifier)
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}

	now := s.now()
	expiresAt := now.Add(oauthStateTTL)
	keyStrs := make([]string, len(keys))
	for i, k := range keys {
		keyStrs[i] = string(k)
	}
	_, err = s.store.CreateOAuthState(ctx, store.OAuthState{
		StateHash:       sha256Hex(stateRaw),
		UserID:          userID,
		Provider:        string(provider),
		ConnectorKeys:   keyStrs,
		CodeVerifierEnc: verifierEnc,
		ExpiresAt:       expiresAt,
		CreatedAt:       now,
	})
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}

	scopes := scopesForConnectorKeys(keys)
	challenge := pkceS256(verifier)
	redirectURI := s.callbackURL(provider)

	authURL, err := s.buildAuthorizeURL(provider, app.ClientID, redirectURI, scopes, stateRaw, challenge)
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}

	return protocol.StartOAuthResponse{
		AuthorizeURL:  authURL,
		Provider:      provider,
		ConnectorKeys: keys,
		ExpiresAt:     expiresAt,
	}, nil
}

func (s *Service) buildAuthorizeURL(provider protocol.OAuthProvider, clientID, redirectURI string, scopes []string, state, challenge string) (string, error) {
	var rawBase string
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("state", state)

	switch provider {
	case protocol.OAuthProviderGoogle:
		rawBase = s.endpoints.GoogleAuthURL
		q.Set("scope", strings.Join(scopes, " "))
		q.Set("access_type", "offline")
		q.Set("prompt", "consent")
		q.Set("code_challenge", challenge)
		q.Set("code_challenge_method", "S256")
	case protocol.OAuthProviderNotion:
		rawBase = s.endpoints.NotionAuthURL
		q.Set("owner", "user")
	case protocol.OAuthProviderGitHub:
		rawBase = s.endpoints.GitHubAuthURL
		q.Set("scope", strings.Join(scopes, " "))
		q.Set("code_challenge", challenge)
		q.Set("code_challenge_method", "S256")
	default:
		return "", fmt.Errorf("unsupported provider %q", provider)
	}

	u, err := url.Parse(rawBase)
	if err != nil {
		return "", err
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (s *Service) HandleOAuthCallback(ctx context.Context, provider protocol.OAuthProvider, code, stateRaw, oauthErr, oauthErrDesc string) OAuthCallbackResult {
	res := OAuthCallbackResult{Provider: provider}
	if !provider.IsValid() {
		res.Message = "不支持的授权服务类型。"
		return res
	}
	if strings.TrimSpace(oauthErr) != "" {
		// Never echo untrusted provider error parameters directly into user-facing text.
		res.Message = "授权未完成或已取消，你可以关闭此页面后在 Fairy 中重试。"
		return res
	}
	code = strings.TrimSpace(code)
	stateRaw = strings.TrimSpace(stateRaw)
	if code == "" || stateRaw == "" {
		res.Message = "缺少授权参数，请返回 Fairy 重新发起连接。"
		return res
	}

	// Single-settlement per stateHash: concurrent duplicate browser retries wait on the
	// first in-flight settlement instead of racing ConsumeOAuthState or double-exchanging codes.
	stateHash := sha256Hex(stateRaw)
	s.callbackMu.Lock()
	if s.callbackInflight == nil {
		s.callbackInflight = make(map[string]*oauthCallbackFlight)
	}
	if existing, ok := s.callbackInflight[stateHash]; ok {
		s.callbackMu.Unlock()
		select {
		case <-existing.done:
			return existing.res
		case <-ctx.Done():
			res.Message = "授权回调超时，请返回 Fairy 查看连接状态。"
			return res
		}
	}
	flight := &oauthCallbackFlight{done: make(chan struct{})}
	s.callbackInflight[stateHash] = flight
	s.callbackMu.Unlock()

	defer func() {
		flight.res = res
		close(flight.done)
		s.callbackMu.Lock()
		delete(s.callbackInflight, stateHash)
		s.callbackMu.Unlock()
		if s.oauthHTTP != nil {
			s.oauthHTTP.CloseIdleConnections()
		}
	}()

	now := s.now()
	st, err := s.store.ConsumeOAuthState(ctx, stateHash, now)
	if err != nil {
		res.Message = "授权链接已失效或已被使用，请返回 Fairy 重新发起连接。"
		return res
	}
	if st.Provider != string(provider) || len(st.ConnectorKeys) == 0 {
		res.Message = "授权状态与服务不匹配，请返回 Fairy 重新发起连接。"
		return res
	}

	user, userErr := s.store.GetUserByID(ctx, st.UserID)
	if userErr != nil || user.Status != protocol.UserStatusActive {
		res.Message = "账号当前不可用，无法完成授权。"
		return res
	}

	app, err := s.store.GetOAuthApp(ctx, provider)
	if err != nil || !app.IsEnabled || app.ClientID == "" || app.ClientSecretEnc == "" {
		res.Message = "该外部服务当前未启用，请联系管理员。"
		return res
	}
	clientSecret, err := config.DecryptSecret(s.secretKey, app.ClientSecretEnc)
	if err != nil {
		res.Message = "服务端密钥配置异常，请联系管理员。"
		return res
	}
	verifier, _ := config.DecryptSecret(s.secretKey, st.CodeVerifierEnc)

	tokenRes, err := s.exchangeOAuthCode(ctx, provider, app.ClientID, clientSecret, s.callbackURL(provider), code, verifier)
	if err != nil {
		res.Message = "无法换取授权凭据，请返回 Fairy 重新连接。"
		return res
	}

	accountLabel := tokenRes.AccountLabel
	if accountLabel == "" {
		accountLabel = s.fetchAccountLabel(ctx, provider, tokenRes.AccessToken)
	}

	accessEnc, err := config.EncryptSecret(s.secretKey, tokenRes.AccessToken)
	if err != nil {
		res.Message = "保存授权凭据失败，请稍后重试。"
		return res
	}
	refreshEnc, err := config.EncryptSecret(s.secretKey, tokenRes.RefreshToken)
	if err != nil {
		res.Message = "保存刷新凭据失败，请稍后重试。"
		return res
	}

	var expiresAt *time.Time
	if tokenRes.ExpiresIn > 0 {
		t := now.Add(time.Duration(tokenRes.ExpiresIn) * time.Second)
		expiresAt = &t
	}

	var (
		labels     []string
		sourceKeys []string
		lastSeq    int64
	)
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		for _, rawKey := range st.ConnectorKeys {
			ck := protocol.OAuthConnectorKey(rawKey)
			if !ck.IsStoredConnector() {
				continue
			}
			meta, _ := connectorMetaByKey(ck)
			scopes := meta.Scopes
			if len(tokenRes.Scopes) > 0 && len(st.ConnectorKeys) == 1 {
				scopes = tokenRes.Scopes
			}
			// Preserve existing refresh_token if upstream omitted it on re-consent.
			effRefreshEnc := refreshEnc
			if effRefreshEnc == "" {
				if prev, getErr := tx.GetUserOAuthConnection(ctx, st.UserID, ck); getErr == nil && prev.RefreshTokenEnc != "" {
					effRefreshEnc = prev.RefreshTokenEnc
				}
			}
			saved, txErr := tx.UpsertUserOAuthConnection(ctx, store.UserOAuthConnection{
				ID:              uuid.NewString(),
				UserID:          st.UserID,
				Provider:        provider,
				ConnectorKey:    ck,
				AccountLabel:    accountLabel,
				Scopes:          scopes,
				AccessTokenEnc:  accessEnc,
				RefreshTokenEnc: effRefreshEnc,
				TokenExpiresAt:  expiresAt,
				Status:          protocol.OAuthStatusConnected,
				LastError:       "",
				CreatedAt:       now,
				UpdatedAt:       now,
			})
			if txErr != nil {
				return txErr
			}
			payload, _ := json.Marshal(protocol.ConnectionUpdatedEventData{
				Kind:         "oauth",
				SourceKey:    saved.ConnectorKey.SourceKey(),
				ConnectorKey: string(saved.ConnectorKey),
				Status:       string(saved.Status),
			})
			seq, txErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     st.UserID,
				EntityType: protocol.SyncEntityConnection,
				EntityID:   saved.ConnectorKey.SourceKey(),
				Op:         protocol.SyncOpUpsert,
				Payload:    payload,
			})
			if txErr != nil {
				return txErr
			}
			lastSeq = seq
			sourceKeys = append(sourceKeys, saved.ConnectorKey.SourceKey())
			if meta.DisplayName != "" {
				labels = append(labels, meta.DisplayName)
			}
		}
		return nil
	})
	if err != nil {
		res.Message = "保存授权状态失败，请稍后重试。"
		return res
	}

	for _, sk := range sourceKeys {
		ck := strings.TrimPrefix(sk, "oauth:")
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventConnectionUpdated,
			UserID:    st.UserID,
			ChangeSeq: lastSeq,
			Data: protocol.ConnectionUpdatedEventData{
				Kind:         "oauth",
				SourceKey:    sk,
				ConnectorKey: ck,
				Status:       string(protocol.OAuthStatusConnected),
			},
		})
	}

	res.Success = true
	res.AccountLabel = accountLabel
	res.ConnectorLabels = labels
	res.Message = "已成功连接，你可以关闭此窗口并返回 Fairy。"
	return res
}

type oauthTokenResponse struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int64
	Scopes       []string
	AccountLabel string
}

func (s *Service) exchangeOAuthCode(ctx context.Context, provider protocol.OAuthProvider, clientID, clientSecret, redirectURI, code, verifier string) (oauthTokenResponse, error) {
	var req *http.Request
	var err error

	switch provider {
	case protocol.OAuthProviderGoogle:
		form := url.Values{}
		form.Set("code", code)
		form.Set("client_id", clientID)
		form.Set("client_secret", clientSecret)
		form.Set("redirect_uri", redirectURI)
		form.Set("grant_type", "authorization_code")
		if verifier != "" {
			form.Set("code_verifier", verifier)
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, s.endpoints.GoogleTokenURL, strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Accept", "application/json")
		}

	case protocol.OAuthProviderNotion:
		body, _ := json.Marshal(map[string]string{
			"grant_type":   "authorization_code",
			"code":         code,
			"redirect_uri": redirectURI,
		})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, s.endpoints.NotionTokenURL, strings.NewReader(string(body)))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json")
			req.SetBasicAuth(clientID, clientSecret)
		}

	case protocol.OAuthProviderGitHub:
		form := url.Values{}
		form.Set("client_id", clientID)
		form.Set("client_secret", clientSecret)
		form.Set("code", code)
		form.Set("redirect_uri", redirectURI)
		if verifier != "" {
			form.Set("code_verifier", verifier)
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, s.endpoints.GitHubTokenURL, strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Accept", "application/json")
		}
	default:
		return oauthTokenResponse{}, fmt.Errorf("unsupported provider %q", provider)
	}
	if err != nil {
		return oauthTokenResponse{}, err
	}

	resp, err := s.oauthHTTP.Do(req)
	if err != nil {
		return oauthTokenResponse{}, err
	}
	defer resp.Body.Close()

	raw, err := ssrfguard.ReadLimitedBody(resp.Body, ssrfguard.DefaultMaxResponseBytes)
	if err != nil {
		return oauthTokenResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return oauthTokenResponse{}, fmt.Errorf("oauth token exchange failed with status %d", resp.StatusCode)
	}

	var parsed struct {
		AccessToken   string `json:"access_token"`
		RefreshToken  string `json:"refresh_token"`
		ExpiresIn     int64  `json:"expires_in"`
		Scope         string `json:"scope"`
		Error         string `json:"error"`
		WorkspaceName string `json:"workspace_name"`
		Owner         *struct {
			User *struct {
				Name   string `json:"name"`
				Person *struct {
					Email string `json:"email"`
				} `json:"person"`
			} `json:"user"`
		} `json:"owner"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return oauthTokenResponse{}, fmt.Errorf("decode oauth token response: %w", err)
	}
	if parsed.Error != "" || strings.TrimSpace(parsed.AccessToken) == "" {
		return oauthTokenResponse{}, fmt.Errorf("oauth provider returned error %q", parsed.Error)
	}

	var scopes []string
	if strings.TrimSpace(parsed.Scope) != "" {
		scopes = strings.FieldsFunc(parsed.Scope, func(r rune) bool { return r == ' ' || r == ',' })
	}
	accountLabel := strings.TrimSpace(parsed.WorkspaceName)
	if accountLabel == "" && parsed.Owner != nil && parsed.Owner.User != nil {
		if parsed.Owner.User.Person != nil && strings.TrimSpace(parsed.Owner.User.Person.Email) != "" {
			accountLabel = strings.TrimSpace(parsed.Owner.User.Person.Email)
		} else {
			accountLabel = strings.TrimSpace(parsed.Owner.User.Name)
		}
	}

	return oauthTokenResponse{
		AccessToken:  strings.TrimSpace(parsed.AccessToken),
		RefreshToken: strings.TrimSpace(parsed.RefreshToken),
		ExpiresIn:    parsed.ExpiresIn,
		Scopes:       scopes,
		AccountLabel: accountLabel,
	}, nil
}

func (s *Service) fetchAccountLabel(ctx context.Context, provider protocol.OAuthProvider, accessToken string) string {
	switch provider {
	case protocol.OAuthProviderGoogle:
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.endpoints.GoogleUserInfoURL, nil)
		if err != nil {
			return "Google 账号"
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		resp, err := s.oauthHTTP.Do(req)
		if err != nil {
			return "Google 账号"
		}
		defer resp.Body.Close()
		raw, err := ssrfguard.ReadLimitedBody(resp.Body, 1<<20)
		if err != nil || resp.StatusCode >= 300 {
			return "Google 账号"
		}
		var info struct {
			Email string `json:"email"`
			Name  string `json:"name"`
		}
		if json.Unmarshal(raw, &info) == nil {
			if strings.TrimSpace(info.Email) != "" {
				return strings.TrimSpace(info.Email)
			}
			if strings.TrimSpace(info.Name) != "" {
				return strings.TrimSpace(info.Name)
			}
		}
		return "Google 账号"

	case protocol.OAuthProviderGitHub:
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.endpoints.GitHubAPIBaseURL, "/")+"/user", nil)
		if err != nil {
			return "GitHub 账号"
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "Fairy-Cloud/2.2")
		resp, err := s.oauthHTTP.Do(req)
		if err != nil {
			return "GitHub 账号"
		}
		defer resp.Body.Close()
		raw, err := ssrfguard.ReadLimitedBody(resp.Body, 1<<20)
		if err != nil || resp.StatusCode >= 300 {
			return "GitHub 账号"
		}
		var info struct {
			Login string `json:"login"`
		}
		if json.Unmarshal(raw, &info) == nil && strings.TrimSpace(info.Login) != "" {
			return "@" + strings.TrimSpace(info.Login)
		}
		return "GitHub 账号"

	case protocol.OAuthProviderNotion:
		return "Notion Workspace"
	default:
		return ""
	}
}

func (s *Service) DisconnectOAuth(ctx context.Context, userID string, connectorKey protocol.OAuthConnectorKey) error {
	if !connectorKey.IsStoredConnector() {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "unsupported oauth connector")
	}
	sk := connectorKey.SourceKey()
	var canceledApprovals []store.ToolApproval
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if delErr := tx.DeleteUserOAuthConnection(ctx, userID, connectorKey); delErr != nil {
			return delErr
		}
		uid := userID
		rows, cancelErr := tx.CancelPendingToolApprovalsBySourceKey(ctx, &uid, sk, s.now())
		if cancelErr != nil {
			return cancelErr
		}
		canceledApprovals = rows
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "oauth connection not found")
		}
		return err
	}
	s.broadcastCanceledApprovals(ctx, canceledApprovals)
	s.publishConnectionEvent(ctx, userID, sk, protocol.SyncOpDelete, "disconnected", string(protocol.OAuthStatusDisconnected))
	return nil
}

func (s *Service) broadcastCanceledApprovals(ctx context.Context, rows []store.ToolApproval) {
	for _, row := range rows {
		dto := row.ToDTO()
		raw, _ := json.Marshal(dto)
		seq, _ := s.store.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     row.UserID,
			EntityType: protocol.SyncEntityApproval,
			EntityID:   row.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    raw,
		})
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventApprovalUpdated,
			UserID:    row.UserID,
			ChangeSeq: seq,
			Data: protocol.ApprovalUpdatedEventData{
				BotID:     row.BotID,
				MessageID: row.MessageID,
				Approval:  dto,
			},
		})
		if s.onApprovalCanceled != nil {
			s.onApprovalCanceled(ctx, row)
		}
	}
}

func (s *Service) acquireOAuthRefreshDistLock(ctx context.Context, userID string, provider protocol.OAuthProvider) (func(), error) {
	if s.cache == nil {
		return func() {}, nil
	}
	lockKey := fmt.Sprintf("oauth_refresh:%s:%s", userID, provider)
	token := uuid.NewString()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ok, err := s.cache.AcquireLock(ctx, lockKey, token, oauthRefreshDistLockTTL)
		if err != nil {
			// Fall back to process mutex if cache is transiently unavailable.
			return func() {}, nil
		}
		if ok {
			return func() {
				_ = s.cache.ReleaseLock(context.Background(), lockKey, token)
			}, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("获取刷新锁超时，请稍后重试")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}
}

// getValidAccessToken returns a valid decrypted OAuth access token for (userID, connectorKey),
// serializing concurrent refreshes per user+provider across processes via Redis lock + local mutex.
func (s *Service) getValidAccessToken(ctx context.Context, userID string, connectorKey protocol.OAuthConnectorKey, forceRefresh bool) (string, error) {
	conn, err := s.store.GetUserOAuthConnection(ctx, userID, connectorKey)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", fmt.Errorf("未连接 %s，请先在「设置 → 连接」中授权", connectorKey)
		}
		return "", err
	}
	if conn.Status != protocol.OAuthStatusConnected {
		return "", fmt.Errorf("%s 授权已失效，请前往「设置 → 连接」重新连接", connectorKey)
	}
	app, appErr := s.store.GetOAuthApp(ctx, conn.Provider)
	if appErr != nil || !app.IsEnabled || strings.TrimSpace(app.ClientID) == "" || app.ClientSecretEnc == "" {
		return "", fmt.Errorf("%s OAuth 应用当前未启用", conn.Provider)
	}

	now := s.now()
	needsRefresh := forceRefresh || (conn.TokenExpiresAt != nil && !conn.TokenExpiresAt.After(now.Add(tokenRefreshEarlyWindow)))
	if !needsRefresh {
		return config.DecryptSecret(s.secretKey, conn.AccessTokenEnc)
	}

	mu := s.userConnectorMutex(userID, connectorKey)
	mu.Lock()
	defer mu.Unlock()

	releaseDist, lockErr := s.acquireOAuthRefreshDistLock(ctx, userID, conn.Provider)
	if lockErr != nil {
		return "", lockErr
	}
	defer releaseDist()

	// Double-check after acquiring local + distributed lock in case a sibling instance just refreshed it.
	conn, err = s.store.GetUserOAuthConnection(ctx, userID, connectorKey)
	if err != nil {
		return "", err
	}
	if conn.Status != protocol.OAuthStatusConnected {
		return "", fmt.Errorf("%s 授权已失效，请前往「设置 → 连接」重新连接", connectorKey)
	}
	app, err = s.store.GetOAuthApp(ctx, conn.Provider)
	if err != nil || !app.IsEnabled || strings.TrimSpace(app.ClientID) == "" || app.ClientSecretEnc == "" {
		return "", fmt.Errorf("%s OAuth 应用当前未启用", conn.Provider)
	}
	now = s.now()
	if !forceRefresh && (conn.TokenExpiresAt == nil || conn.TokenExpiresAt.After(now.Add(tokenRefreshEarlyWindow))) {
		return config.DecryptSecret(s.secretKey, conn.AccessTokenEnc)
	}

	if conn.RefreshTokenEnc == "" {
		s.markConnectionNeedsReauth(ctx, userID, connectorKey, "授权已失效，请重新连接")
		return "", fmt.Errorf("%s 授权已过期，请前往「设置 → 连接」重新连接", connectorKey)
	}
	refreshToken, err := config.DecryptSecret(s.secretKey, conn.RefreshTokenEnc)
	if err != nil || strings.TrimSpace(refreshToken) == "" {
		s.markConnectionNeedsReauth(ctx, userID, connectorKey, "授权已失效，请重新连接")
		return "", fmt.Errorf("%s 授权已失效，请前往「设置 → 连接」重新连接", connectorKey)
	}

	clientSecret, err := config.DecryptSecret(s.secretKey, app.ClientSecretEnc)
	if err != nil {
		return "", err
	}

	refreshed, refreshErr := s.refreshOAuthToken(ctx, conn.Provider, app.ClientID, clientSecret, refreshToken)
	if refreshErr != nil {
		s.markConnectionNeedsReauth(ctx, userID, connectorKey, "授权已失效，请重新连接")
		return "", fmt.Errorf("%s 授权已失效，请前往「设置 → 连接」重新连接", connectorKey)
	}

	newAccessEnc, err := config.EncryptSecret(s.secretKey, refreshed.AccessToken)
	if err != nil {
		return "", err
	}
	newRefreshEnc := conn.RefreshTokenEnc
	if refreshed.RefreshToken != "" {
		if enc, encErr := config.EncryptSecret(s.secretKey, refreshed.RefreshToken); encErr == nil {
			newRefreshEnc = enc
		}
	}
	var newExpiresAt *time.Time
	if refreshed.ExpiresIn > 0 {
		t := now.Add(time.Duration(refreshed.ExpiresIn) * time.Second)
		newExpiresAt = &t
	}

	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if lockErr := tx.AcquireUserAuthLock(ctx, userID); lockErr != nil {
			return lockErr
		}
		cur, getErr := tx.GetUserOAuthConnection(ctx, userID, connectorKey)
		if getErr != nil {
			return getErr
		}
		cur.AccessTokenEnc = newAccessEnc
		if refreshed.RefreshToken != "" {
			cur.RefreshTokenEnc = newRefreshEnc
		}
		cur.TokenExpiresAt = newExpiresAt
		cur.Status = protocol.OAuthStatusConnected
		cur.LastError = ""
		cur.UpdatedAt = now
		_, txErr := tx.UpsertUserOAuthConnection(ctx, cur)
		return txErr
	})
	if err != nil {
		return "", err
	}
	return refreshed.AccessToken, nil
}

func (s *Service) refreshOAuthToken(ctx context.Context, provider protocol.OAuthProvider, clientID, clientSecret, refreshToken string) (oauthTokenResponse, error) {
	var (
		req *http.Request
		err error
	)
	switch provider {
	case protocol.OAuthProviderGoogle:
		form := url.Values{}
		form.Set("grant_type", "refresh_token")
		form.Set("refresh_token", refreshToken)
		form.Set("client_id", clientID)
		form.Set("client_secret", clientSecret)
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, s.endpoints.GoogleTokenURL, strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Accept", "application/json")
		}
	case protocol.OAuthProviderGitHub:
		form := url.Values{}
		form.Set("grant_type", "refresh_token")
		form.Set("refresh_token", refreshToken)
		form.Set("client_id", clientID)
		form.Set("client_secret", clientSecret)
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, s.endpoints.GitHubTokenURL, strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Accept", "application/json")
		}
	case protocol.OAuthProviderNotion:
		body, _ := json.Marshal(map[string]string{
			"grant_type":    "refresh_token",
			"refresh_token": refreshToken,
		})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, s.endpoints.NotionTokenURL, strings.NewReader(string(body)))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json")
			req.SetBasicAuth(clientID, clientSecret)
		}
	default:
		return oauthTokenResponse{}, fmt.Errorf("unsupported provider %q", provider)
	}
	if err != nil {
		return oauthTokenResponse{}, err
	}

	resp, err := s.oauthHTTP.Do(req)
	if err != nil {
		return oauthTokenResponse{}, err
	}
	defer resp.Body.Close()

	raw, err := ssrfguard.ReadLimitedBody(resp.Body, ssrfguard.DefaultMaxResponseBytes)
	if err != nil {
		return oauthTokenResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return oauthTokenResponse{}, fmt.Errorf("refresh failed with status %d", resp.StatusCode)
	}
	var parsed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return oauthTokenResponse{}, err
	}
	if parsed.Error != "" || strings.TrimSpace(parsed.AccessToken) == "" {
		return oauthTokenResponse{}, fmt.Errorf("refresh returned error %q", parsed.Error)
	}
	return oauthTokenResponse{
		AccessToken:  strings.TrimSpace(parsed.AccessToken),
		RefreshToken: strings.TrimSpace(parsed.RefreshToken),
		ExpiresIn:    parsed.ExpiresIn,
	}, nil
}

func (s *Service) markConnectionNeedsReauth(ctx context.Context, userID string, connectorKey protocol.OAuthConnectorKey, reason string) {
	_, _ = s.store.UpdateUserOAuthConnectionStatus(ctx, userID, connectorKey, protocol.OAuthStatusNeedsReauth, reason)
	s.publishConnectionEvent(ctx, userID, connectorKey.SourceKey(), protocol.SyncOpUpsert, "needs_reauth", string(protocol.OAuthStatusNeedsReauth))
}

func (s *Service) userConnectorMutex(userID string, connectorKey protocol.OAuthConnectorKey) *sync.Mutex {
	k := userID + ":" + string(connectorKey)
	if existing, ok := s.refreshLocks.Load(k); ok {
		return existing.(*sync.Mutex)
	}
	created := &sync.Mutex{}
	actual, _ := s.refreshLocks.LoadOrStore(k, created)
	return actual.(*sync.Mutex)
}

// --- Remote MCP Management (Admin Global & User Personal) ---

func (s *Service) mcpSSRFOptions(scope protocol.MCPScope) ssrfguard.Options {
	opts := ssrfguard.Options{
		AllowPrivate:      false,
		AllowInsecureHTTP: s.allowInsecureMCPInDev,
		DisableProxy:      scope == protocol.MCPScopeUser,
		Timeout:           mcpclient.DefaultCallTimeout,
	}
	if scope == protocol.MCPScopeGlobal && s.allowPrivateSharedMCP {
		opts.AllowPrivate = true
	}
	if s.mcpSafetyOverride != nil {
		if s.mcpSafetyOverride.AllowInsecureHTTP {
			opts.AllowInsecureHTTP = true
		}
		if s.mcpSafetyOverride.AllowPrivateForTests {
			if scope == protocol.MCPScopeGlobal || !s.mcpSafetyOverride.ForceBlockPrivatePersonal {
				opts.AllowPrivate = true
			}
		}
	}
	// Hard invariant: personal MCP NEVER inherits FAIRY_ALLOW_PRIVATE_SHARED_MCP and NEVER routes through HTTP_PROXY.
	if scope == protocol.MCPScopeUser {
		opts.DisableProxy = true
		if s.mcpSafetyOverride == nil || !s.mcpSafetyOverride.AllowPrivateForTests || s.mcpSafetyOverride.ForceBlockPrivatePersonal {
			opts.AllowPrivate = false
		}
	}
	return opts
}

func (s *Service) newMCPClientForServer(srv store.MCPServer) (*mcpclient.Client, error) {
	authCfg, err := s.decryptMCPAuth(srv)
	if err != nil {
		return nil, err
	}
	opts := s.mcpSSRFOptions(srv.Scope)
	var overrideHTTP *http.Client
	if s.mcpSafetyOverride != nil && s.mcpSafetyOverride.HTTPClient != nil {
		if srv.Scope == protocol.MCPScopeGlobal || !s.mcpSafetyOverride.ForceBlockPrivatePersonal {
			overrideHTTP = s.mcpSafetyOverride.HTTPClient
		}
	}
	return mcpclient.New(mcpclient.Config{
		EndpointURL: srv.EndpointURL,
		Transport:   srv.Transport,
		Auth:        authCfg,
		SSRFOptions: opts,
		HTTPClient:  overrideHTTP,
	})
}

func (s *Service) ListAdminMCPServers(ctx context.Context) (protocol.ListMCPServersResponse, error) {
	rows, err := s.store.ListMCPServers(ctx, protocol.MCPScopeGlobal, nil)
	if err != nil {
		return protocol.ListMCPServersResponse{}, err
	}
	out := make([]protocol.MCPServerDTO, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.toMCPServerDTO(r, true))
	}
	return protocol.ListMCPServersResponse{Servers: out}, nil
}

func (s *Service) CreateAdminMCPServer(ctx context.Context, req protocol.CreateMCPServerRequest) (protocol.MCPServerDTO, error) {
	srv, err := s.buildNewMCPServer(protocol.MCPScopeGlobal, nil, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	saved, err := s.store.CreateMCPServer(ctx, srv)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	return s.toMCPServerDTO(saved, true), nil
}

func (s *Service) UpdateAdminMCPServer(ctx context.Context, id string, req protocol.UpdateMCPServerRequest) (protocol.MCPServerDTO, error) {
	existing, err := s.store.GetMCPServerByID(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MCPServerDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
		}
		return protocol.MCPServerDTO{}, err
	}
	if existing.Scope != protocol.MCPScopeGlobal {
		return protocol.MCPServerDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "shared mcp server not found")
	}
	updated, err := s.applyMCPServerUpdate(existing, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	saved, err := s.store.UpdateMCPServer(ctx, updated)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	return s.toMCPServerDTO(saved, true), nil
}

func (s *Service) DeleteAdminMCPServer(ctx context.Context, id string) error {
	existing, err := s.store.GetMCPServerByID(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
		}
		return err
	}
	if existing.Scope != protocol.MCPScopeGlobal {
		return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "shared mcp server not found")
	}
	sk := protocol.MCPSourceKey(id)
	var canceledApprovals []store.ToolApproval
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if delErr := tx.DeleteMCPServer(ctx, id); delErr != nil {
			return delErr
		}
		rows, cancelErr := tx.CancelPendingToolApprovalsBySourceKey(ctx, nil, sk, s.now())
		if cancelErr != nil {
			return cancelErr
		}
		canceledApprovals = rows
		return nil
	})
	if err != nil {
		return err
	}
	s.broadcastCanceledApprovals(ctx, canceledApprovals)
	return nil
}

func (s *Service) TestAdminMCPServer(ctx context.Context, id string) (protocol.TestMCPServerResponse, error) {
	existing, err := s.store.GetMCPServerByID(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
		}
		return protocol.TestMCPServerResponse{}, err
	}
	if existing.Scope != protocol.MCPScopeGlobal {
		return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "shared mcp server not found")
	}
	return s.runMCPTestAndPersist(ctx, existing, true)
}

func (s *Service) TestAdminMCPServerConfig(ctx context.Context, req protocol.TestMCPServerRequest) (protocol.TestMCPServerResponse, error) {
	srv, err := s.buildEphemeralTestMCPServer(ctx, protocol.MCPScopeGlobal, "", req)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	return s.runMCPStatelessTest(ctx, srv)
}

func (s *Service) SetUserSharedMCPPreference(ctx context.Context, userID, serverID string, isEnabled bool) (protocol.MCPServerDTO, error) {
	srv, err := s.store.GetMCPServerByID(ctx, serverID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MCPServerDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "shared mcp server not found")
		}
		return protocol.MCPServerDTO{}, err
	}
	if srv.Scope != protocol.MCPScopeGlobal || !srv.IsEnabled {
		return protocol.MCPServerDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "shared mcp server not found")
	}
	_, err = s.store.UpsertUserMCPPreference(ctx, store.UserMCPPreference{
		UserID:      userID,
		MCPServerID: serverID,
		IsEnabled:   isEnabled,
		UpdatedAt:   s.now(),
	})
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	s.publishConnectionEvent(ctx, userID, protocol.MCPSourceKey(serverID), protocol.SyncOpUpsert, "updated", "")
	dto := s.toMCPServerDTO(srv, false)
	dto.UserEnabled = &isEnabled
	return dto, nil
}

func (s *Service) CreateUserMCPServer(ctx context.Context, userID string, req protocol.CreateMCPServerRequest) (protocol.MCPServerDTO, error) {
	policy, err := s.GetPersonalMCPPolicy(ctx)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if !policy.AllowPersonalMCP {
		return protocol.MCPServerDTO{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "管理员已关闭个人远端 MCP 连接功能")
	}
	count, err := s.store.CountUserMCPServers(ctx, userID)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if count >= policy.MaxPerUser {
		return protocol.MCPServerDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("个人远端 MCP 数量已达上限（最多 %d 个）", policy.MaxPerUser))
	}
	req.ForceReadOnly = false // personal MCP can never bypass write confirmation via force_read_only
	uid := userID
	srv, err := s.buildNewMCPServer(protocol.MCPScopeUser, &uid, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	saved, err := s.store.CreateMCPServer(ctx, srv)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	s.publishConnectionEvent(ctx, userID, protocol.MCPSourceKey(saved.ID), protocol.SyncOpUpsert, "created", "")
	return s.toMCPServerDTO(saved, true), nil
}

func (s *Service) UpdateUserMCPServer(ctx context.Context, userID, id string, req protocol.UpdateMCPServerRequest) (protocol.MCPServerDTO, error) {
	policy, err := s.GetPersonalMCPPolicy(ctx)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if !policy.AllowPersonalMCP {
		return protocol.MCPServerDTO{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "管理员已关闭个人远端 MCP 连接功能")
	}
	existing, err := s.getOwnedUserMCPServer(ctx, userID, id)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	req.ForceReadOnly = nil // personal MCP can never set force_read_only
	updated, err := s.applyMCPServerUpdate(existing, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	saved, err := s.store.UpdateMCPServer(ctx, updated)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	s.publishConnectionEvent(ctx, userID, protocol.MCPSourceKey(saved.ID), protocol.SyncOpUpsert, "updated", "")
	return s.toMCPServerDTO(saved, true), nil
}

func (s *Service) DeleteUserMCPServer(ctx context.Context, userID, id string) error {
	if _, err := s.getOwnedUserMCPServer(ctx, userID, id); err != nil {
		return err
	}
	sk := protocol.MCPSourceKey(id)
	var canceledApprovals []store.ToolApproval
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if delErr := tx.DeleteMCPServer(ctx, id); delErr != nil {
			return delErr
		}
		uid := userID
		rows, cancelErr := tx.CancelPendingToolApprovalsBySourceKey(ctx, &uid, sk, s.now())
		if cancelErr != nil {
			return cancelErr
		}
		canceledApprovals = rows
		return nil
	})
	if err != nil {
		return err
	}
	s.broadcastCanceledApprovals(ctx, canceledApprovals)
	s.publishConnectionEvent(ctx, userID, sk, protocol.SyncOpDelete, "deleted", "")
	return nil
}

func (s *Service) TestUserMCPServer(ctx context.Context, userID, id string) (protocol.TestMCPServerResponse, error) {
	policy, err := s.GetPersonalMCPPolicy(ctx)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	if !policy.AllowPersonalMCP {
		return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "管理员已关闭个人远端 MCP 连接功能")
	}
	existing, err := s.getOwnedUserMCPServer(ctx, userID, id)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	resp, err := s.runMCPTestAndPersist(ctx, existing, true)
	if err == nil {
		s.publishConnectionEvent(ctx, userID, protocol.MCPSourceKey(id), protocol.SyncOpUpsert, "tested", "")
	}
	return resp, err
}

func (s *Service) TestUserMCPServerConfig(ctx context.Context, userID string, req protocol.TestMCPServerRequest) (protocol.TestMCPServerResponse, error) {
	policy, err := s.GetPersonalMCPPolicy(ctx)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	if !policy.AllowPersonalMCP {
		return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "管理员已关闭个人远端 MCP 连接功能")
	}
	req.ForceReadOnly = false
	srv, err := s.buildEphemeralTestMCPServer(ctx, protocol.MCPScopeUser, userID, req)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	return s.runMCPStatelessTest(ctx, srv)
}

func sameURLOrigin(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil {
		return false
	}
	if !strings.EqualFold(ua.Scheme, ub.Scheme) || !strings.EqualFold(ua.Hostname(), ub.Hostname()) {
		return false
	}
	portOf := func(u *url.URL) string {
		if p := strings.TrimSpace(u.Port()); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		if strings.EqualFold(u.Scheme, "http") {
			return "80"
		}
		return ""
	}
	return portOf(ua) == portOf(ub)
}

func (s *Service) buildEphemeralTestMCPServer(ctx context.Context, scope protocol.MCPScope, userID string, req protocol.TestMCPServerRequest) (store.MCPServer, error) {
	endpointURL := strings.TrimSpace(req.EndpointURL)
	if _, err := ssrfguard.ValidateURL(endpointURL, s.mcpSSRFOptions(scope)); err != nil {
		return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid or forbidden endpoint_url: "+err.Error())
	}
	transport := req.Transport
	if transport == "" {
		transport = protocol.MCPTransportStreamableHTTP
	}
	if !transport.IsValid() {
		return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "unsupported mcp transport")
	}
	authType := req.AuthType
	if authType == "" {
		authType = protocol.MCPAuthNone
	}
	if !authType.IsValid() {
		return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "unsupported mcp auth_type")
	}
	authHeaderName := ""
	if authType == protocol.MCPAuthAPIKey {
		authHeaderName = strings.TrimSpace(req.AuthHeaderName)
		if authHeaderName != "" {
			if err := mcpclient.ValidateCustomHeaders(map[string]string{authHeaderName: "placeholder"}); err != nil {
				return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid auth_header_name: "+err.Error())
			}
		}
	}

	var secretEnc string
	if authType != protocol.MCPAuthNone {
		enc, err := s.encryptMCPAuthSecret(authType, req.AuthSecret, req.CustomHeaders)
		if err != nil {
			return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, err.Error())
		}
		secretEnc = enc
		// In edit-mode stateless testing without a new secret, reuse the existing encrypted secret
		// ONLY when the server is owned/scoped properly, AuthType matches, and EndpointURL is strictly same-origin.
		if secretEnc == "" && strings.TrimSpace(req.ServerID) != "" {
			var existing store.MCPServer
			var loadErr error
			if scope == protocol.MCPScopeUser {
				existing, loadErr = s.getOwnedUserMCPServer(ctx, userID, req.ServerID)
			} else {
				existing, loadErr = s.store.GetMCPServerByID(ctx, req.ServerID)
				if loadErr == nil && existing.Scope != protocol.MCPScopeGlobal {
					loadErr = store.ErrNotFound
				}
			}
			if loadErr != nil {
				if errors.Is(loadErr, store.ErrNotFound) {
					return store.MCPServer{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
				}
				return store.MCPServer{}, loadErr
			}
			if existing.AuthSecretEnc != "" && existing.AuthType == authType {
				if !sameURLOrigin(existing.EndpointURL, endpointURL) {
					return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "修改服务地址后请重新输入认证凭据，禁止将已保存凭据发送至跨源地址")
				}
				secretEnc = existing.AuthSecretEnc
				if authType == protocol.MCPAuthAPIKey && authHeaderName == "" {
					authHeaderName = existing.AuthHeaderName
				}
			}
		}
	}

	forceRO := false
	if scope == protocol.MCPScopeGlobal {
		forceRO = req.ForceReadOnly
	}
	var ownerPtr *string
	if scope == protocol.MCPScopeUser && userID != "" {
		u := userID
		ownerPtr = &u
	}
	return store.MCPServer{
		ID:             strings.TrimSpace(req.ServerID),
		Scope:          scope,
		OwnerUserID:    ownerPtr,
		Name:           strings.TrimSpace(req.Name),
		EndpointURL:    endpointURL,
		Transport:      transport,
		AuthType:       authType,
		AuthHeaderName: authHeaderName,
		AuthSecretEnc:  secretEnc,
		ForceReadOnly:  forceRO,
		IsEnabled:      true,
	}, nil
}

func (s *Service) getOwnedUserMCPServer(ctx context.Context, userID, id string) (store.MCPServer, error) {
	srv, err := s.store.GetMCPServerByID(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.MCPServer{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
		}
		return store.MCPServer{}, err
	}
	if srv.Scope != protocol.MCPScopeUser || srv.OwnerUserID == nil || *srv.OwnerUserID != userID {
		return store.MCPServer{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
	}
	return srv, nil
}

func (s *Service) buildNewMCPServer(scope protocol.MCPScope, ownerUserID *string, req protocol.CreateMCPServerRequest) (store.MCPServer, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "name is required")
	}
	endpointURL := strings.TrimSpace(req.EndpointURL)
	if _, err := ssrfguard.ValidateURL(endpointURL, s.mcpSSRFOptions(scope)); err != nil {
		return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid or forbidden endpoint_url: "+err.Error())
	}
	transport := req.Transport
	if transport == "" {
		transport = protocol.MCPTransportStreamableHTTP
	}
	if !transport.IsValid() {
		return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "unsupported mcp transport")
	}
	authType := req.AuthType
	if authType == "" {
		authType = protocol.MCPAuthNone
	}
	if !authType.IsValid() {
		return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "unsupported mcp auth_type")
	}
	authHeaderName := ""
	if authType == protocol.MCPAuthAPIKey {
		authHeaderName = strings.TrimSpace(req.AuthHeaderName)
		if authHeaderName != "" {
			if err := mcpclient.ValidateCustomHeaders(map[string]string{authHeaderName: "placeholder"}); err != nil {
				return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid auth_header_name: "+err.Error())
			}
		}
	}
	secretEnc, err := s.encryptMCPAuthSecret(authType, req.AuthSecret, req.CustomHeaders)
	if err != nil {
		return s.MCPServerDTOErr(err)
	}
	isEnabled := true
	if req.IsEnabled != nil {
		isEnabled = *req.IsEnabled
	}
	forceRO := false
	if scope == protocol.MCPScopeGlobal {
		forceRO = req.ForceReadOnly
	}
	now := s.now()
	return store.MCPServer{
		ID:              uuid.NewString(),
		Scope:           scope,
		OwnerUserID:     ownerUserID,
		Name:            name,
		Description:     strings.TrimSpace(req.Description),
		EndpointURL:     endpointURL,
		Transport:       transport,
		AuthType:        authType,
		AuthHeaderName:  authHeaderName,
		AuthSecretEnc:   secretEnc,
		ForceReadOnly:   forceRO,
		IsEnabled:       isEnabled,
		DiscoveredTools: []protocol.MCPToolMeta{},
		CreatedAt:       now,
		UpdatedAt:       now,
	}, nil
}

func (s *Service) applyMCPServerUpdate(existing store.MCPServer, req protocol.UpdateMCPServerRequest) (store.MCPServer, error) {
	out := existing
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "name cannot be empty")
		}
		out.Name = name
	}
	if req.Description != nil {
		out.Description = strings.TrimSpace(*req.Description)
	}
	if req.EndpointURL != nil {
		ep := strings.TrimSpace(*req.EndpointURL)
		if _, err := ssrfguard.ValidateURL(ep, s.mcpSSRFOptions(existing.Scope)); err != nil {
			return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid or forbidden endpoint_url: "+err.Error())
		}
		out.EndpointURL = ep
	}
	if req.Transport != nil {
		if !req.Transport.IsValid() {
			return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "unsupported mcp transport")
		}
		out.Transport = *req.Transport
	}
	if req.AuthType != nil {
		if !req.AuthType.IsValid() {
			return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "unsupported mcp auth_type")
		}
		out.AuthType = *req.AuthType
	}
	if req.AuthHeaderName != nil {
		hdrName := strings.TrimSpace(*req.AuthHeaderName)
		if hdrName != "" {
			if err := mcpclient.ValidateCustomHeaders(map[string]string{hdrName: "placeholder"}); err != nil {
				return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid auth_header_name: "+err.Error())
			}
		}
		out.AuthHeaderName = hdrName
	}
	if out.AuthType != protocol.MCPAuthAPIKey {
		out.AuthHeaderName = ""
	}
	if out.AuthType == protocol.MCPAuthNone {
		out.AuthSecretEnc = ""
	} else {
		authTypeChanged := req.AuthType != nil && *req.AuthType != existing.AuthType
		if req.AuthSecret != nil || req.CustomHeaders != nil {
			var secretVal string
			if req.AuthSecret != nil {
				secretVal = *req.AuthSecret
			}
			enc, err := s.encryptMCPAuthSecret(out.AuthType, secretVal, req.CustomHeaders)
			if err != nil {
				return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, err.Error())
			}
			if enc != "" {
				out.AuthSecretEnc = enc
			} else if authTypeChanged {
				out.AuthSecretEnc = ""
			}
		} else if authTypeChanged {
			out.AuthSecretEnc = ""
		}
	}
	if req.ForceReadOnly != nil && existing.Scope == protocol.MCPScopeGlobal {
		out.ForceReadOnly = *req.ForceReadOnly
	}
	if req.IsEnabled != nil {
		out.IsEnabled = *req.IsEnabled
	}
	out.UpdatedAt = s.now()
	return out, nil
}

func (s *Service) encryptMCPAuthSecret(authType protocol.MCPAuthType, rawSecret string, customHeaders map[string]string) (string, error) {
	switch authType {
	case protocol.MCPAuthNone:
		return "", nil
	case protocol.MCPAuthCustomHeaders:
		if len(customHeaders) == 0 {
			if strings.TrimSpace(rawSecret) == "" {
				return "", nil
			}
			var parsed map[string]string
			if err := json.Unmarshal([]byte(rawSecret), &parsed); err != nil {
				return "", errors.New("custom_headers must be a valid JSON string map")
			}
			customHeaders = parsed
		}
		if err := mcpclient.ValidateCustomHeaders(customHeaders); err != nil {
			return "", err
		}
		b, err := json.Marshal(customHeaders)
		if err != nil {
			return "", err
		}
		return config.EncryptSecret(s.secretKey, string(b))
	default:
		trimmed := strings.TrimSpace(rawSecret)
		if trimmed == "" {
			return "", nil
		}
		return config.EncryptSecret(s.secretKey, trimmed)
	}
}

func (s *Service) decryptMCPAuth(srv store.MCPServer) (mcpclient.AuthConfig, error) {
	cfg := mcpclient.AuthConfig{
		Type:       srv.AuthType,
		HeaderName: srv.AuthHeaderName,
	}
	if srv.AuthType == protocol.MCPAuthNone || srv.AuthSecretEnc == "" {
		return cfg, nil
	}
	plain, err := config.DecryptSecret(s.secretKey, srv.AuthSecretEnc)
	if err != nil {
		return cfg, fmt.Errorf("decrypt mcp auth secret: %w", err)
	}
	if srv.AuthType == protocol.MCPAuthCustomHeaders {
		var hdrs map[string]string
		if err := json.Unmarshal([]byte(plain), &hdrs); err != nil {
			return cfg, fmt.Errorf("decode mcp custom headers: %w", err)
		}
		cfg.CustomHeaders = hdrs
	} else {
		cfg.Secret = plain
	}
	return cfg, nil
}

func countMCPToolClassification(srv store.MCPServer, tools []protocol.MCPToolMeta) (readOnlyCount, writeCount int) {
	for _, t := range tools {
		reqApproval, _ := mcpclient.ClassifyMCPToolWrite(srv, t)
		if reqApproval {
			writeCount++
		} else {
			readOnlyCount++
		}
	}
	return readOnlyCount, writeCount
}

func (s *Service) runMCPStatelessTest(ctx context.Context, srv store.MCPServer) (protocol.TestMCPServerResponse, error) {
	client, err := s.newMCPClientForServer(srv)
	if err != nil {
		return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, sanitizeBoundedError(err.Error(), maxStoredErrorRunes))
	}
	tools, discErr := client.DiscoverTools(ctx)
	if discErr != nil {
		msg := sanitizeBoundedError(discErr.Error(), maxStoredErrorRunes)
		return protocol.TestMCPServerResponse{
			OK:      false,
			Message: msg,
		}, nil
	}
	roCount, writeCount := countMCPToolClassification(srv, tools)
	return protocol.TestMCPServerResponse{
		OK:            true,
		ToolCount:     len(tools),
		ReadOnlyCount: roCount,
		WriteCount:    writeCount,
		Message:       fmt.Sprintf("已发现 %d 项工具：%d 项只读 · %d 项写操作", len(tools), roCount, writeCount),
	}, nil
}

func (s *Service) runMCPTestAndPersist(ctx context.Context, srv store.MCPServer, includeSecretMask bool) (protocol.TestMCPServerResponse, error) {
	client, err := s.newMCPClientForServer(srv)
	if err != nil {
		return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, sanitizeBoundedError(err.Error(), maxStoredErrorRunes))
	}
	tools, discErr := client.DiscoverTools(ctx)
	now := s.now()
	if discErr != nil {
		boundedErr := sanitizeBoundedError(discErr.Error(), maxStoredErrorRunes)
		srv.LastError = boundedErr
		srv.UpdatedAt = now
		saved, _ := s.store.UpdateMCPServer(ctx, srv)
		return protocol.TestMCPServerResponse{
			OK:        false,
			ToolCount: saved.ToolCount,
			Message:   boundedErr,
			Server:    s.toMCPServerDTO(saved, includeSecretMask),
		}, nil
	}
	srv.DiscoveredTools = tools
	srv.ToolCount = len(tools)
	srv.LastSyncedAt = &now
	srv.LastError = ""
	srv.UpdatedAt = now
	saved, err := s.store.UpdateMCPServer(ctx, srv)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	roCount, writeCount := countMCPToolClassification(saved, tools)
	return protocol.TestMCPServerResponse{
		OK:            true,
		ToolCount:     saved.ToolCount,
		ReadOnlyCount: roCount,
		WriteCount:    writeCount,
		Message:       fmt.Sprintf("已发现 %d 项工具：%d 项只读 · %d 项写操作", saved.ToolCount, roCount, writeCount),
		Server:        s.toMCPServerDTO(saved, includeSecretMask),
	}, nil
}

func (s *Service) toMCPServerDTO(srv store.MCPServer, includeSecretMask bool) protocol.MCPServerDTO {
	dto := protocol.MCPServerDTO{
		ID:             srv.ID,
		Scope:          srv.Scope,
		Name:           srv.Name,
		Description:    srv.Description,
		EndpointURL:    srv.EndpointURL,
		Transport:      srv.Transport,
		AuthType:       srv.AuthType,
		AuthHeaderName: srv.AuthHeaderName,
		HasAuthSecret:  srv.AuthSecretEnc != "",
		ForceReadOnly:  srv.ForceReadOnly,
		IsEnabled:      srv.IsEnabled,
		ToolCount:      srv.ToolCount,
		LastSyncedAt:   srv.LastSyncedAt,
		LastError:      srv.LastError,
		CreatedAt:      srv.CreatedAt,
		UpdatedAt:      srv.UpdatedAt,
	}
	if includeSecretMask && srv.AuthSecretEnc != "" {
		if srv.AuthType == protocol.MCPAuthCustomHeaders {
			dto.AuthSecretMasked = "****"
		} else if plain, err := config.DecryptSecret(s.secretKey, srv.AuthSecretEnc); err == nil && plain != "" {
			dto.AuthSecretMasked = config.MaskAPIKey(plain)
		} else {
			dto.AuthSecretMasked = "****"
		}
	}
	return dto
}

// --- Per-Bot Connector Overrides ---

func (s *Service) ListBotConnectors(ctx context.Context, userID, botID string) (protocol.BotConnectorsResponse, error) {
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.BotConnectorsResponse{}, err
	}

	overrides, err := s.store.ListBotConnectorOverrides(ctx, userID, botID)
	if err != nil {
		return protocol.BotConnectorsResponse{}, err
	}
	overrideMap := make(map[string]bool, len(overrides))
	for _, ov := range overrides {
		overrideMap[ov.SourceKey] = ov.IsEnabled
	}
	isEnabledForBot := func(sourceKey string) bool {
		if v, ok := overrideMap[sourceKey]; ok {
			return v
		}
		return true // sparse override: connected sources are enabled on all bots by default
	}

	items := make([]protocol.BotConnectorItemDTO, 0)

	// 1. Connected curated OAuth connectors (only when admin OAuth app is enabled; google_calendar & google_gmail strictly separate).
	enabledProviders := s.enabledOAuthProviders(ctx)
	conns, err := s.store.ListUserOAuthConnections(ctx, userID)
	if err != nil {
		return protocol.BotConnectorsResponse{}, err
	}
	connByKey := make(map[protocol.OAuthConnectorKey]store.UserOAuthConnection, len(conns))
	for _, c := range conns {
		if c.Status == protocol.OAuthStatusConnected && enabledProviders[c.Provider] {
			connByKey[c.ConnectorKey] = c
		}
	}
	for _, meta := range userConnectorOrder {
		if c, ok := connByKey[meta.Key]; ok {
			sk := meta.Key.SourceKey()
			items = append(items, protocol.BotConnectorItemDTO{
				SourceKey:    sk,
				Kind:         protocol.BotConnectorKindOAuth,
				DisplayName:  meta.DisplayName,
				Description:  meta.Description,
				AccountLabel: c.AccountLabel,
				IsEnabled:    isEnabledForBot(sk),
			})
		}
	}

	// 2. Active global shared MCP servers (respecting user_mcp_preferences).
	globalServers, err := s.store.ListMCPServers(ctx, protocol.MCPScopeGlobal, nil)
	if err != nil {
		return protocol.BotConnectorsResponse{}, err
	}
	prefs, err := s.store.ListUserMCPPreferences(ctx, userID)
	if err != nil {
		return protocol.BotConnectorsResponse{}, err
	}
	prefMap := make(map[string]bool, len(prefs))
	for _, p := range prefs {
		prefMap[p.MCPServerID] = p.IsEnabled
	}
	sort.Slice(globalServers, func(i, j int) bool {
		if globalServers[i].Name != globalServers[j].Name {
			return globalServers[i].Name < globalServers[j].Name
		}
		return globalServers[i].ID < globalServers[j].ID
	})
	for _, srv := range globalServers {
		if !srv.IsEnabled {
			continue
		}
		if pref, ok := prefMap[srv.ID]; ok && !pref {
			continue
		}
		sk := protocol.MCPSourceKey(srv.ID)
		items = append(items, protocol.BotConnectorItemDTO{
			SourceKey:   sk,
			Kind:        protocol.BotConnectorKindMCPGlobal,
			DisplayName: srv.Name,
			Description: srv.Description,
			IsEnabled:   isEnabledForBot(sk),
		})
	}

	// 3. Enabled personal MCP servers (only when admin personal MCP policy is enabled).
	if policy, pErr := s.GetPersonalMCPPolicy(ctx); pErr == nil && policy.AllowPersonalMCP {
		uid := userID
		personalServers, err := s.store.ListMCPServers(ctx, protocol.MCPScopeUser, &uid)
		if err != nil {
			return protocol.BotConnectorsResponse{}, err
		}
		sort.Slice(personalServers, func(i, j int) bool {
			if personalServers[i].Name != personalServers[j].Name {
				return personalServers[i].Name < personalServers[j].Name
			}
			return personalServers[i].ID < personalServers[j].ID
		})
		for _, srv := range personalServers {
			if !srv.IsEnabled {
				continue
			}
			sk := protocol.MCPSourceKey(srv.ID)
			items = append(items, protocol.BotConnectorItemDTO{
				SourceKey:   sk,
				Kind:        protocol.BotConnectorKindMCPUser,
				DisplayName: srv.Name,
				Description: srv.Description,
				IsEnabled:   isEnabledForBot(sk),
			})
		}
	}

	return protocol.BotConnectorsResponse{
		BotID:      botID,
		Connectors: items,
	}, nil
}

func (s *Service) SetBotConnectorEnabled(ctx context.Context, userID, botID, sourceKey string, isEnabled bool) (protocol.BotConnectorsResponse, error) {
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.BotConnectorsResponse{}, err
	}
	sourceKey = strings.TrimSpace(sourceKey)
	if !strings.HasPrefix(sourceKey, "oauth:") && !strings.HasPrefix(sourceKey, "mcp:") {
		return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid connector source_key")
	}
	if strings.HasPrefix(sourceKey, "oauth:") {
		ck := protocol.OAuthConnectorKey(strings.TrimPrefix(sourceKey, "oauth:"))
		if !ck.IsStoredConnector() {
			return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "unsupported oauth source_key")
		}
	} else if strings.HasPrefix(sourceKey, "mcp:") {
		serverID := strings.TrimSpace(strings.TrimPrefix(sourceKey, "mcp:"))
		if serverID == "" {
			return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid mcp source_key")
		}
		srv, sErr := s.store.GetMCPServerByID(ctx, serverID)
		if sErr != nil {
			if errors.Is(sErr, store.ErrNotFound) {
				return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
			}
			return protocol.BotConnectorsResponse{}, sErr
		}
		switch srv.Scope {
		case protocol.MCPScopeGlobal:
			if !srv.IsEnabled {
				return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
			}
		case protocol.MCPScopeUser:
			if !srv.IsEnabled || srv.OwnerUserID == nil || *srv.OwnerUserID != userID {
				return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
			}
			policy, pErr := s.GetPersonalMCPPolicy(ctx)
			if pErr != nil {
				return protocol.BotConnectorsResponse{}, pErr
			}
			if !policy.AllowPersonalMCP {
				return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "管理员已关闭个人远端 MCP 连接功能")
			}
		default:
			return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
		}
	}

	_, err := s.store.UpsertBotConnectorOverride(ctx, store.BotConnectorOverride{
		BotID:     botID,
		UserID:    userID,
		SourceKey: sourceKey,
		IsEnabled: isEnabled,
		UpdatedAt: s.now(),
	})
	if err != nil {
		return protocol.BotConnectorsResponse{}, err
	}
	s.publishConnectionEvent(ctx, userID, sourceKey, protocol.SyncOpUpsert, "bot_override_updated", "")
	return s.ListBotConnectors(ctx, userID, botID)
}

func (s *Service) publishConnectionEvent(ctx context.Context, userID, sourceKey string, op protocol.SyncOp, kind, status string) {
	data := protocol.ConnectionUpdatedEventData{
		Kind:      kind,
		SourceKey: sourceKey,
		Status:    status,
	}
	if strings.HasPrefix(sourceKey, "oauth:") {
		data.ConnectorKey = strings.TrimPrefix(sourceKey, "oauth:")
		if data.Kind == "" || data.Kind == "disconnected" || data.Kind == "needs_reauth" {
			data.Kind = "oauth"
		}
	} else if strings.HasPrefix(sourceKey, "mcp:") {
		data.MCPServerID = strings.TrimPrefix(sourceKey, "mcp:")
		if data.Kind == "" || data.Kind == "created" || data.Kind == "updated" || data.Kind == "deleted" || data.Kind == "tested" {
			data.Kind = "mcp_user"
		}
	}
	raw, _ := json.Marshal(data)
	seq, _ := s.store.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     userID,
		EntityType: protocol.SyncEntityConnection,
		EntityID:   sourceKey,
		Op:         op,
		Payload:    raw,
	})
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventConnectionUpdated,
		UserID:    userID,
		ChangeSeq: seq,
		Data:      data,
	})
}

func (s *Service) MCPServerDTOErr(err error) (store.MCPServer, error) {
	return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, err.Error())
}

func randomBase64URL(n int) (string, error) {
	b := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func pkceS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
