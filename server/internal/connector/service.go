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
	"hash/fnv"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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
	oauthStateTTL              = 15 * time.Minute
	callbackReplayTTL          = 60 * time.Second
	tokenRefreshEarlyWindow    = 5 * time.Minute
	oauthRefreshDistLockTTL    = 15 * time.Second
	defaultMaxPersonalMCPCount = 10
	maxPersonalMCPLimit        = 50
	maxStoredErrorRunes        = 512

	msgSSERemoved                   = "已不再支持 SSE 连接方式，请使用 Streamable HTTP 地址"
	msgSSERemovedEn                 = "SSE transport is no longer supported; please use a Streamable HTTP URL"
	msgToolsTruncated               = "该服务提供工具较多，已加载前 64 项"
	msgToolsTruncatedEn             = "This service exposes many tools; loaded the first 64"
	msgCallbackSyncRetry            = "授权成功，但同步能力列表超时，可点击「刷新」重试"
	msgCallbackSyncRetryEn          = "Authorized successfully, but syncing capabilities timed out; click Refresh to retry"
	oauthExpectedIssuerOriginPrefix = "origin:"
	DefaultMobileOAuthCallbackURI   = "fairy://oauth/callback"
)

type OAuthCallbackResult struct {
	Success           bool
	AppID             string
	AppName           string
	AccountLabel      string
	ToolCount         int
	Message           string
	MobileRedirectURI string
	ErrorCode         string
}

type recentCallbackEntry struct {
	res       OAuthCallbackResult
	expiresAt time.Time
}

type oauthCallbackFlight struct {
	done chan struct{}
	res  OAuthCallbackResult
}

// Service manages dynamic admin OAuth 2.1 Streamable HTTP MCP apps, per-user OAuth bindings,
// remote MCP servers, per-bot connector overrides, and execution of external MCP tools.
type Service struct {
	store              store.Store
	bus                realtime.RealtimeBus
	cache              realtime.StateCache
	secretKey                   string
	publicBaseURL               string
	mobileUniversalLinkCallback string
	oauthHTTP                   *http.Client
	safeClientPublic   *http.Client
	safeClientPrivate  *http.Client
	mcpSafetyOverride  *MCPSafetyOverride
	nowFn                 func() time.Time
	onApprovalCanceled    func(ctx context.Context, row store.ToolApproval)
	emailAccountsProvider func(ctx context.Context, userID string) ([]protocol.EmailAccountDTO, error)

	refreshLocks  [256]sync.Mutex
	dcrLocks      [64]sync.Mutex
	mcpQuotaLocks [64]sync.Mutex

	callbackMu       sync.Mutex
	callbackInflight map[string]*oauthCallbackFlight
	recentCallbacks  map[string]recentCallbackEntry
}

// SetEmailAccountsProvider injects a read-only provider for the user's connected email accounts.
func (s *Service) SetEmailAccountsProvider(fn func(ctx context.Context, userID string) ([]protocol.EmailAccountDTO, error)) {
	s.emailAccountsProvider = fn
}

// CloseIdleConnections releases idle HTTP connections held by outbound connector HTTP clients.
func (s *Service) CloseIdleConnections() {
	if s == nil {
		return
	}
	if s.oauthHTTP != nil {
		s.oauthHTTP.CloseIdleConnections()
	}
	if s.safeClientPublic != nil {
		s.safeClientPublic.CloseIdleConnections()
	}
	if s.safeClientPrivate != nil {
		s.safeClientPrivate.CloseIdleConnections()
	}
}

func NewService(st store.Store, bus realtime.RealtimeBus, cache realtime.StateCache, cfg ServiceConfig) *Service {
	nowFn := cfg.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	pubBase := strings.TrimRight(strings.TrimSpace(cfg.PublicBaseURL), "/")
	if pubBase == "" {
		pubBase = "http://127.0.0.1:8080"
	}
	svc := &Service{
		store:                       st,
		bus:                         bus,
		cache:                       cache,
		secretKey:                   cfg.SecretKey,
		publicBaseURL:               pubBase,
		mobileUniversalLinkCallback: normalizeAllowedUniversalLink(cfg.MobileUniversalLinkCallback),
		oauthHTTP:                   cfg.OAuthHTTPClient,
		mcpSafetyOverride:           cfg.MCPSafetyOverride,
		nowFn:                       nowFn,
	}
	if cfg.OAuthHTTPClient == nil && cfg.MCPSafetyOverride == nil {
		svc.safeClientPublic = ssrfguard.NewSafeHTTPClient(svc.appSSRFOptions(false))
		svc.safeClientPrivate = ssrfguard.NewSafeHTTPClient(svc.appSSRFOptions(true))
	}
	return svc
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

func (s *Service) unifiedCallbackURL() string {
	return s.publicBaseURL + "/v1/oauth/callback"
}

func (s *Service) MobileUniversalLinkCallback() string {
	return s.mobileUniversalLinkCallback
}

func normalizeAllowedUniversalLink(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || hasForbiddenRedirectChars(s) {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return s
}

func hasForbiddenRedirectChars(raw string) bool {
	if strings.Contains(raw, "..") || strings.ContainsAny(raw, " \t\r\n?#") {
		return true
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return true
		}
	}
	return false
}

// validateMobileReturnURI enforces strict exact-match whitelisting to prevent Open Redirect and CRLF injection.
func validateMobileReturnURI(raw string, allowedUniversalLink string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if hasForbiddenRedirectChars(raw) {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid return_scheme")
	}
	if raw == DefaultMobileOAuthCallbackURI {
		return raw, nil
	}
	if allowedUniversalLink != "" && raw == allowedUniversalLink {
		return raw, nil
	}
	return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "return_scheme is not in allowed callback whitelist")
}

func normalizeOAuthClientPlatform(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "", "desktop", "ios", "android":
		return p, nil
	default:
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid client_platform")
	}
}

// WarnIfInsecureOAuthCallback emits a clear startup warning if any dynamic OAuth app is enabled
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
	apps, err := s.store.ListOAuthConnectorApps(ctx, true)
	if err != nil || len(apps) == 0 {
		return false
	}
	names := make([]string, 0, len(apps))
	for _, a := range apps {
		names = append(names, a.Name)
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn("enabled OAuth connector apps detected with non-HTTPS localhost FAIRY_PUBLIC_BASE_URL; remote OAuth callbacks may fail",
		"public_base_url", s.publicBaseURL,
		"enabled_app_count", len(names),
	)
	return true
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

func formatOutboundError(err error) string {
	return formatOutboundErrorCtx(context.Background(), err)
}

func formatOutboundErrorCtx(ctx context.Context, err error) string {
	if err == nil {
		return ""
	}
	if msg := ssrfguard.UserMessageForLocale(err, httpx.LocaleFromContext(ctx)); msg != "" {
		return msg
	}
	return sanitizeBoundedError(err.Error(), maxStoredErrorRunes)
}

func formatAdminOutboundError(err error) string {
	return formatAdminOutboundErrorCtx(context.Background(), err)
}

func formatAdminOutboundErrorCtx(ctx context.Context, err error) string {
	if err == nil {
		return ""
	}
	if msg := ssrfguard.AdminMessageForLocale(err, httpx.LocaleFromContext(ctx)); msg != "" {
		return msg
	}
	return sanitizeBoundedError(err.Error(), maxStoredErrorRunes)
}

func normalizeMCPTransport(t protocol.MCPTransport) (protocol.MCPTransport, error) {
	return normalizeMCPTransportCtx(context.Background(), t)
}

func normalizeMCPTransportCtx(ctx context.Context, t protocol.MCPTransport) (protocol.MCPTransport, error) {
	trimmed := strings.TrimSpace(string(t))
	if trimmed == "" {
		return protocol.MCPTransportStreamableHTTP, nil
	}
	if strings.EqualFold(trimmed, "sse") {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, msgSSERemoved, msgSSERemovedEn))
	}
	parsed := protocol.MCPTransport(trimmed)
	if !parsed.IsValid() {
		return "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "不支持的 MCP 连接方式，仅支持 Streamable HTTP", "Unsupported MCP transport; only Streamable HTTP is supported"))
	}
	return parsed, nil
}

func validateConnectorIconColor(icon, color string) (string, string, error) {
	return validateConnectorIconColorCtx(context.Background(), icon, color)
}

func validateConnectorIconColorCtx(ctx context.Context, icon, color string) (string, string, error) {
	icon = strings.TrimSpace(icon)
	if icon == "" {
		icon = protocol.DefaultSceneIcon
	} else if !containsStringExact(protocol.ValidSceneIcons, icon) {
		return "", "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "不支持的连接器图标", "Unsupported connector icon"))
	}
	color = strings.TrimSpace(color)
	if color == "" {
		color = protocol.DefaultBotAvatarColor
	} else if !containsStringExact(protocol.ValidBotAvatarColors, color) {
		return "", "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "不支持的连接器配色", "Unsupported connector color"))
	}
	return icon, color, nil
}

func containsStringExact(items []string, target string) bool {
	for _, it := range items {
		if it == target {
			return true
		}
	}
	return false
}

func computeAppAuthMode(app store.OAuthConnectorApp) string {
	if app.ConfigMode == protocol.OAuthConfigModeManual ||
		(strings.TrimSpace(app.ManualAuthEndpoint) != "" && strings.TrimSpace(app.ManualTokenEndpoint) != "" && strings.TrimSpace(app.ManualClientID) != "") {
		return "manual"
	}
	if strings.TrimSpace(app.ManualClientID) != "" {
		return "hybrid"
	}
	return "auto_dcr"
}

// --- Admin Dynamic OAuth Connector App Management ---

func (s *Service) ListAdminOAuthApps(ctx context.Context) (protocol.AdminOAuthAppsResponse, error) {
	apps, err := s.store.ListOAuthConnectorApps(ctx, false)
	if err != nil {
		return protocol.AdminOAuthAppsResponse{}, err
	}
	counts, err := s.store.CountUserOAuthConnectionsByApp(ctx)
	if err != nil {
		counts = map[string]int{}
	}
	out := make([]protocol.AdminOAuthConnectorAppDTO, 0, len(apps))
	for _, a := range apps {
		out = append(out, s.toAdminOAuthAppDTO(a, counts[a.ID]))
	}
	return protocol.AdminOAuthAppsResponse{
		CallbackURL: s.unifiedCallbackURL(),
		Apps:        out,
	}, nil
}

func (s *Service) CreateAdminOAuthApp(ctx context.Context, adminUserID string, req protocol.UpsertAdminOAuthConnectorAppRequest) (protocol.AdminOAuthConnectorAppDTO, error) {
	app, err := s.validateAndBuildOAuthApp(ctx, adminUserID, nil, req)
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}
	saved, err := s.store.CreateOAuthConnectorApp(ctx, app)
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}
	return s.toAdminOAuthAppDTO(saved, 0), nil
}

func (s *Service) UpdateAdminOAuthApp(ctx context.Context, adminUserID, appID string, req protocol.UpsertAdminOAuthConnectorAppRequest) (protocol.AdminOAuthConnectorAppDTO, error) {
	existing, err := s.store.GetOAuthConnectorAppByID(ctx, appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AdminOAuthConnectorAppDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, httpx.LocaleText(ctx, "连接器应用不存在", "Connector app not found"))
		}
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}
	updated, err := s.validateAndBuildOAuthApp(ctx, adminUserID, &existing, req)
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}

	var (
		canceledApprovals []store.ToolApproval
		affectedUsers     []string
		saved             store.OAuthConnectorApp
	)
	disabledTransition := existing.IsEnabled && !updated.IsEnabled
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var txErr error
		saved, txErr = tx.UpdateOAuthConnectorApp(ctx, updated)
		if txErr != nil {
			return txErr
		}
		if disabledTransition {
			sk := protocol.OAuthAppSourceKey(appID)
			rows, cancelErr := tx.CancelPendingToolApprovalsBySourceKey(ctx, nil, sk, s.now())
			if cancelErr != nil {
				return cancelErr
			}
			canceledApprovals = rows
			uids, listErr := tx.ListUserIDsByOAuthApp(ctx, appID)
			if listErr == nil {
				affectedUsers = uids
			}
		}
		return nil
	})
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}

	if disabledTransition {
		s.broadcastCanceledApprovals(ctx, canceledApprovals)
		sk := protocol.OAuthAppSourceKey(appID)
		for _, uid := range affectedUsers {
			s.publishConnectionEvent(ctx, uid, sk, protocol.SyncOpUpsert, "oauth", string(protocol.OAuthStatusNotConnected))
		}
	}

	counts, _ := s.store.CountUserOAuthConnectionsByApp(ctx)
	return s.toAdminOAuthAppDTO(saved, counts[saved.ID]), nil
}

func (s *Service) DeleteAdminOAuthApp(ctx context.Context, appID string) error {
	if _, err := s.store.GetOAuthConnectorAppByID(ctx, appID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, httpx.LocaleText(ctx, "连接器应用不存在", "Connector app not found"))
		}
		return err
	}
	sk := protocol.OAuthAppSourceKey(appID)
	var (
		canceledApprovals []store.ToolApproval
		affectedUsers     []string
	)
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		rows, cancelErr := tx.CancelPendingToolApprovalsBySourceKey(ctx, nil, sk, s.now())
		if cancelErr != nil {
			return cancelErr
		}
		canceledApprovals = rows
		uids, delErr := tx.DeleteOAuthConnectorApp(ctx, appID)
		if delErr != nil {
			return delErr
		}
		affectedUsers = uids
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, httpx.LocaleText(ctx, "连接器应用不存在", "Connector app not found"))
		}
		return err
	}
	s.broadcastCanceledApprovals(ctx, canceledApprovals)
	for _, uid := range affectedUsers {
		s.publishConnectionEvent(ctx, uid, sk, protocol.SyncOpDelete, "oauth", string(protocol.OAuthStatusNotConnected))
	}
	return nil
}

func (s *Service) validateAndBuildOAuthApp(ctx context.Context, adminUserID string, existing *store.OAuthConnectorApp, req protocol.UpsertAdminOAuthConnectorAppRequest) (store.OAuthConnectorApp, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > 40 {
		return store.OAuthConnectorApp{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "应用名称长度需在 1–40 字之间", "App name must be between 1 and 40 characters"))
	}
	desc := strings.TrimSpace(req.Description)
	if utf8.RuneCountInString(desc) > 80 {
		return store.OAuthConnectorApp{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "应用描述不能超过 80 字", "App description cannot exceed 80 characters"))
	}
	reqIcon := strings.TrimSpace(req.Icon)
	reqColor := strings.TrimSpace(req.Color)
	if existing != nil {
		if reqIcon == "" {
			reqIcon = protocol.NormalizeSceneIcon(existing.Icon)
		}
		if reqColor == "" {
			reqColor = protocol.NormalizeBotAvatarColor(existing.Color)
		}
	}
	icon, color, err := validateConnectorIconColorCtx(ctx, reqIcon, reqColor)
	if err != nil {
		return store.OAuthConnectorApp{}, err
	}
	configMode := strings.ToLower(strings.TrimSpace(req.ConfigMode))
	if configMode == "" {
		configMode = protocol.OAuthConfigModeAuto
	}
	if configMode != protocol.OAuthConfigModeAuto && configMode != protocol.OAuthConfigModeManual {
		return store.OAuthConnectorApp{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "无效的配置模式，仅支持 auto 或 manual", "Invalid configuration mode; only auto or manual is supported"))
	}

	opts := s.appSSRFOptions(req.AllowPrivateIP)
	mcpURL := strings.TrimSpace(req.MCPEndpointURL)
	if _, err := ssrfguard.ValidateURL(mcpURL, opts); err != nil {
		return store.OAuthConnectorApp{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, formatOutboundErrorCtx(ctx, err))
	}

	manualClientID := strings.TrimSpace(req.ManualClientID)
	manualAuthEP := strings.TrimSpace(req.ManualAuthEndpoint)
	manualTokenEP := strings.TrimSpace(req.ManualTokenEndpoint)
	manualScopes := cleanScopes(req.ManualScopes)

	if manualAuthEP != "" {
		if _, err := ssrfguard.ValidateURL(manualAuthEP, opts); err != nil {
			return store.OAuthConnectorApp{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, formatOutboundErrorCtx(ctx, err))
		}
	}
	if manualTokenEP != "" {
		if _, err := ssrfguard.ValidateURL(manualTokenEP, opts); err != nil {
			return store.OAuthConnectorApp{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, formatOutboundErrorCtx(ctx, err))
		}
	}
	if configMode == protocol.OAuthConfigModeManual {
		if manualAuthEP == "" || manualTokenEP == "" || manualClientID == "" {
			return store.OAuthConnectorApp{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "手动配置模式需要填写 Client ID、授权地址和 Token 地址", "Manual mode requires Client ID, Authorization Endpoint, and Token Endpoint"))
		}
	}

	var secretEnc string
	if existing != nil {
		secretEnc = existing.ManualClientSecretEnc
	}
	if req.ClearManualSecret {
		secretEnc = ""
	} else if plain := strings.TrimSpace(req.ManualClientSecret); plain != "" {
		enc, encErr := config.EncryptSecret(s.secretKey, plain)
		if encErr != nil {
			return store.OAuthConnectorApp{}, fmt.Errorf("encrypt oauth manual client secret: %w", encErr)
		}
		secretEnc = enc
	} else if existing != nil && existing.ManualClientSecretEnc != "" {
		// Prevent reusing a stored client secret across a changed token or MCP endpoint origin.
		// Compare semantically equivalent targets so cross-origin AS Hybrid apps (RFC 9728) can
		// still be edited or disabled without re-submitting ManualClientSecret.
		var crossOrigin bool
		if manualTokenEP != "" {
			prevTokenTarget := strings.TrimSpace(existing.ManualTokenEndpoint)
			if prevTokenTarget == "" {
				prevTokenTarget = strings.TrimSpace(existing.ResolvedTokenEndpoint)
			}
			if prevTokenTarget == "" {
				prevTokenTarget = strings.TrimSpace(existing.MCPEndpointURL)
			}
			crossOrigin = prevTokenTarget != "" && !sameURLOrigin(prevTokenTarget, manualTokenEP)
		} else {
			crossOrigin = !sameURLOrigin(existing.MCPEndpointURL, mcpURL)
			if !crossOrigin && strings.TrimSpace(existing.ManualTokenEndpoint) != "" {
				fallbackTarget := strings.TrimSpace(existing.ResolvedTokenEndpoint)
				if fallbackTarget == "" {
					fallbackTarget = mcpURL
				}
				crossOrigin = !sameURLOrigin(existing.ManualTokenEndpoint, fallbackTarget)
			}
		}
		if crossOrigin {
			return store.OAuthConnectorApp{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "修改服务或令牌地址后请重新输入 Client Secret，禁止将已保存凭据发送至跨源地址", "Please re-enter Client Secret after changing the service or token URL; saved credentials cannot be sent to a different origin"))
		}
	}

	now := s.now()
	uid := adminUserID
	var out store.OAuthConnectorApp
	if existing != nil {
		out = *existing
	} else {
		out = store.OAuthConnectorApp{
			ID:        uuid.NewString(),
			IsEnabled: true,
			CreatedBy: &uid,
			CreatedAt: now,
		}
	}
	out.Name = name
	out.Description = desc
	out.Icon = icon
	out.Color = color
	endpointChanged := existing != nil && existing.MCPEndpointURL != mcpURL
	manualChanged := existing != nil && (existing.ManualAuthEndpoint != manualAuthEP || existing.ManualTokenEndpoint != manualTokenEP || existing.ManualClientID != manualClientID)
	out.MCPEndpointURL = mcpURL
	out.AllowPrivateIP = req.AllowPrivateIP
	out.ConfigMode = configMode
	out.ManualClientID = manualClientID
	out.ManualClientSecretEnc = secretEnc
	out.ManualAuthEndpoint = manualAuthEP
	out.ManualTokenEndpoint = manualTokenEP
	out.ManualScopes = manualScopes
	out.ForceReadOnly = req.ForceReadOnly
	if req.IsEnabled != nil {
		out.IsEnabled = *req.IsEnabled
	}
	if req.SortOrder != nil {
		out.SortOrder = *req.SortOrder
	}
	if endpointChanged {
		// Clear stale discovery & DCR caches when MCP endpoint changes.
		out.ResolvedResourceURL = ""
		out.ResolvedIssuer = ""
		out.ResolvedAuthEndpoint = ""
		out.ResolvedTokenEndpoint = ""
		out.ResolvedRegistrationEndpoint = ""
		out.ResolvedScopes = nil
		out.ResolvedAuthMethods = nil
		out.MetadataRefreshedAt = nil
		out.DCRClientID = ""
		out.DCRClientSecretEnc = ""
		out.DCRClientAuthMethod = ""
		out.DCRRedirectURI = ""
		out.DCRRegisteredAt = nil
		out.DCRSecretExpiresAt = nil
	} else if manualChanged {
		out.LastTestStatus = ""
		out.LastTestError = ""
	}
	out.UpdatedBy = &uid
	out.UpdatedAt = now
	return out, nil
}

func (s *Service) TestAdminOAuthAppConfig(ctx context.Context, req protocol.UpsertAdminOAuthConnectorAppRequest) (protocol.TestOAuthConnectorAppResponse, error) {
	resp, _ := s.evaluateOAuthAppConfig(ctx, req)
	return resp, nil
}

func (s *Service) TestAdminOAuthApp(ctx context.Context, appID string) (protocol.TestOAuthConnectorAppResponse, error) {
	app, err := s.store.GetOAuthConnectorAppByID(ctx, appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.TestOAuthConnectorAppResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, httpx.LocaleText(ctx, "连接器应用不存在", "Connector app not found"))
		}
		return protocol.TestOAuthConnectorAppResponse{}, err
	}
	req := protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                app.Name,
		Description:         app.Description,
		Icon:                app.Icon,
		Color:               app.Color,
		MCPEndpointURL:      app.MCPEndpointURL,
		AllowPrivateIP:      app.AllowPrivateIP,
		ConfigMode:          app.ConfigMode,
		ManualClientID:      app.ManualClientID,
		ManualAuthEndpoint:  app.ManualAuthEndpoint,
		ManualTokenEndpoint: app.ManualTokenEndpoint,
		ManualScopes:        app.ManualScopes,
		ForceReadOnly:       app.ForceReadOnly,
	}
	resp, disc := s.evaluateOAuthAppConfig(ctx, req)
	now := s.now()
	statusStr := "failed"
	errStr := resp.Error
	if resp.OK {
		statusStr = "ok"
		errStr = ""
	}
	upd := store.OAuthConnectorAppDiscovery{
		ResolvedResourceURL:          app.ResolvedResourceURL,
		ResolvedIssuer:               app.ResolvedIssuer,
		ResolvedAuthEndpoint:         app.ResolvedAuthEndpoint,
		ResolvedTokenEndpoint:        app.ResolvedTokenEndpoint,
		ResolvedRegistrationEndpoint: app.ResolvedRegistrationEndpoint,
		ResolvedScopes:               app.ResolvedScopes,
		ResolvedAuthMethods:          app.ResolvedAuthMethods,
		MetadataRefreshedAt:          app.MetadataRefreshedAt,
		LastTestStatus:               &statusStr,
		LastTestError:                &errStr,
		LastTestedAt:                 &now,
	}
	if disc != nil {
		upd.ResolvedResourceURL = disc.ResourceURL
		upd.ResolvedIssuer = disc.AuthorizationServer
		upd.ResolvedAuthEndpoint = disc.AuthEndpoint
		upd.ResolvedTokenEndpoint = disc.TokenEndpoint
		upd.ResolvedRegistrationEndpoint = disc.RegistrationEndpoint
		upd.ResolvedScopes = disc.Scopes
		upd.ResolvedAuthMethods = disc.AuthMethods
		upd.MetadataRefreshedAt = &now
	}
	_, _ = s.store.UpdateOAuthConnectorAppDiscovery(ctx, appID, upd)
	return resp, nil
}

func (s *Service) evaluateOAuthAppConfig(ctx context.Context, req protocol.UpsertAdminOAuthConnectorAppRequest) (protocol.TestOAuthConnectorAppResponse, *oauthDiscoveryResult) {
	opts := s.appSSRFOptions(req.AllowPrivateIP)
	mcpURL := strings.TrimSpace(req.MCPEndpointURL)
	mcpU, err := ssrfguard.ValidateURL(mcpURL, opts)
	if err != nil {
		return protocol.TestOAuthConnectorAppResponse{OK: false, Error: formatOutboundErrorCtx(ctx, err)}, nil
	}

	configMode := strings.ToLower(strings.TrimSpace(req.ConfigMode))
	if configMode == "" {
		configMode = protocol.OAuthConfigModeAuto
	}
	manualAuthEP := strings.TrimSpace(req.ManualAuthEndpoint)
	manualTokenEP := strings.TrimSpace(req.ManualTokenEndpoint)
	manualClientID := strings.TrimSpace(req.ManualClientID)

	if configMode == protocol.OAuthConfigModeManual || (manualAuthEP != "" && manualTokenEP != "" && manualClientID != "") {
		if manualAuthEP == "" || manualTokenEP == "" || manualClientID == "" {
			return protocol.TestOAuthConnectorAppResponse{
				OK:                   false,
				AuthMode:             "manual",
				RequiresManualClient: manualClientID == "",
				Error:                httpx.LocaleText(ctx, "手动配置模式需要填写 Client ID、授权地址和 Token 地址", "Manual mode requires Client ID, Authorization Endpoint, and Token Endpoint"),
			}, nil
		}
		authU, err := ssrfguard.ValidateURL(manualAuthEP, opts)
		if err != nil {
			return protocol.TestOAuthConnectorAppResponse{OK: false, AuthMode: "manual", Error: formatOutboundErrorCtx(ctx, err)}, nil
		}
		tokU, err := ssrfguard.ValidateURL(manualTokenEP, opts)
		if err != nil {
			return protocol.TestOAuthConnectorAppResponse{OK: false, AuthMode: "manual", Error: formatOutboundErrorCtx(ctx, err)}, nil
		}
		if s.oauthHTTP == nil && (s.mcpSafetyOverride == nil || s.mcpSafetyOverride.HTTPClient == nil) {
			if _, err := ssrfguard.ResolveAndCheckHostForScheme(ctx, mcpU.Hostname(), mcpU.Scheme, opts); err != nil {
				return protocol.TestOAuthConnectorAppResponse{OK: false, AuthMode: "manual", Error: formatAdminOutboundErrorCtx(ctx, err)}, nil
			}
			if _, err := ssrfguard.ResolveAndCheckHostForScheme(ctx, authU.Hostname(), authU.Scheme, opts); err != nil {
				return protocol.TestOAuthConnectorAppResponse{OK: false, AuthMode: "manual", Error: formatAdminOutboundErrorCtx(ctx, err)}, nil
			}
			if _, err := ssrfguard.ResolveAndCheckHostForScheme(ctx, tokU.Hostname(), tokU.Scheme, opts); err != nil {
				return protocol.TestOAuthConnectorAppResponse{OK: false, AuthMode: "manual", Error: formatAdminOutboundErrorCtx(ctx, err)}, nil
			}
		}
		return protocol.TestOAuthConnectorAppResponse{
			OK:                    true,
			AuthMode:              "manual",
			AuthorizationEndpoint: manualAuthEP,
			TokenEndpoint:         manualTokenEP,
			DiscoveredScopes:      cleanScopes(req.ManualScopes),
			Message:               httpx.LocaleText(ctx, "配置检测通过，授权地址校验成功", "Configuration check passed; authorization endpoints verified"),
		}, nil
	}

	disc, err := s.discoverOAuthMetadata(ctx, mcpURL, req.AllowPrivateIP)
	if err != nil {
		if errors.Is(err, errMCPNoOAuthRequired) {
			return protocol.TestOAuthConnectorAppResponse{OK: false, Error: httpx.LocaleText(ctx, msgMCPNoOAuthRequired, msgMCPNoOAuthRequiredEn)}, nil
		}
		if msg := ssrfguard.AdminMessageForLocale(err, httpx.LocaleFromContext(ctx)); msg != "" {
			return protocol.TestOAuthConnectorAppResponse{OK: false, Error: msg}, nil
		}
		return protocol.TestOAuthConnectorAppResponse{OK: false, Error: httpx.LocaleText(ctx, msgOAuthDiscoverFailed, msgOAuthDiscoverFailedEn)}, nil
	}

	authEP := disc.AuthEndpoint
	if manualAuthEP != "" {
		if _, vErr := ssrfguard.ValidateURL(manualAuthEP, opts); vErr != nil {
			return protocol.TestOAuthConnectorAppResponse{OK: false, Error: formatOutboundErrorCtx(ctx, vErr)}, &disc
		}
		authEP = manualAuthEP
	}
	tokenEP := disc.TokenEndpoint
	if manualTokenEP != "" {
		if _, vErr := ssrfguard.ValidateURL(manualTokenEP, opts); vErr != nil {
			return protocol.TestOAuthConnectorAppResponse{OK: false, Error: formatOutboundErrorCtx(ctx, vErr)}, &disc
		}
		tokenEP = manualTokenEP
	}
	supportsDCR := strings.TrimSpace(disc.RegistrationEndpoint) != ""
	if manualClientID == "" && !supportsDCR {
		return protocol.TestOAuthConnectorAppResponse{
			OK:                    false,
			AuthMode:              "hybrid",
			AuthorizationEndpoint: authEP,
			TokenEndpoint:         tokenEP,
			SupportsDCR:           false,
			RequiresManualClient:  true,
			DiscoveredScopes:      disc.Scopes,
			Error:                 httpx.LocaleText(ctx, msgOAuthManualClientNeeded, msgOAuthManualClientNeededEn),
		}, &disc
	}
	authMode := "auto_dcr"
	msg := httpx.LocaleText(ctx, "配置检测通过，已自动发现授权地址且支持自动注册", "Configuration check passed; OAuth endpoints discovered with dynamic registration support")
	if manualClientID != "" {
		authMode = "hybrid"
		msg = httpx.LocaleText(ctx, "配置检测通过，已自动发现授权地址", "Configuration check passed; OAuth endpoints discovered")
	}
	return protocol.TestOAuthConnectorAppResponse{
		OK:                    true,
		AuthMode:              authMode,
		AuthorizationEndpoint: authEP,
		TokenEndpoint:         tokenEP,
		SupportsDCR:           supportsDCR,
		DiscoveredScopes:      disc.Scopes,
		Message:               msg,
	}, &disc
}

func (s *Service) toAdminOAuthAppDTO(app store.OAuthConnectorApp, connectedCount int) protocol.AdminOAuthConnectorAppDTO {
	iconUpdatedAt := cloneUTCTimePtr(app.IconUpdatedAt)
	return protocol.AdminOAuthConnectorAppDTO{
		ID:                    app.ID,
		Name:                  app.Name,
		Description:           app.Description,
		Icon:                  protocol.NormalizeSceneIcon(app.Icon),
		Color:                 protocol.NormalizeBotAvatarColor(app.Color),
		IconURL:               protocol.OAuthAppIconURL(app.ID, iconUpdatedAt),
		IconUpdatedAt:         iconUpdatedAt,
		MCPEndpointURL:        app.MCPEndpointURL,
		AllowPrivateIP:        app.AllowPrivateIP,
		ConfigMode:            app.ConfigMode,
		CallbackURL:           s.unifiedCallbackURL(),
		ManualClientID:        app.ManualClientID,
		HasManualClientSecret: app.ManualClientSecretEnc != "",
		ManualAuthEndpoint:    app.ManualAuthEndpoint,
		ManualTokenEndpoint:   app.ManualTokenEndpoint,
		ManualScopes:          app.ManualScopes,
		AuthMode:              computeAppAuthMode(app),
		HasDCRClient:          strings.TrimSpace(app.DCRClientID) != "",
		ResolvedAuthEndpoint:  app.ResolvedAuthEndpoint,
		ResolvedTokenEndpoint: app.ResolvedTokenEndpoint,
		ResolvedSupportsDCR:   strings.TrimSpace(app.ResolvedRegistrationEndpoint) != "",
		ForceReadOnly:         app.ForceReadOnly,
		IsEnabled:             app.IsEnabled,
		SortOrder:             app.SortOrder,
		ConnectedUserCount:    connectedCount,
		LastTestStatus:        app.LastTestStatus,
		LastTestError:         app.LastTestError,
		LastTestedAt:          app.LastTestedAt,
		CreatedAt:             app.CreatedAt,
		UpdatedAt:             app.UpdatedAt,
	}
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
	apps, err := s.store.ListOAuthConnectorApps(ctx, true)
	if err != nil {
		return protocol.ConnectionsOverviewResponse{}, err
	}
	userConns, err := s.store.ListUserOAuthConnections(ctx, userID)
	if err != nil {
		return protocol.ConnectionsOverviewResponse{}, err
	}
	connByApp := make(map[string]store.UserOAuthConnection, len(userConns))
	for _, c := range userConns {
		connByApp[c.AppID] = c
	}

	oauthItems := make([]protocol.UserOAuthConnectorItemDTO, 0, len(apps))
	for _, app := range apps {
		var connPtr *store.UserOAuthConnection
		if c, ok := connByApp[app.ID]; ok {
			cp := c
			connPtr = &cp
		}
		oauthItems = append(oauthItems, toUserOAuthConnectorItemDTO(app, connPtr))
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
	totalPersonalCount, err := s.store.CountUserMCPServers(ctx, userID)
	if err != nil {
		return protocol.ConnectionsOverviewResponse{}, err
	}

	var emailAccounts []protocol.EmailAccountDTO
	if s.emailAccountsProvider != nil {
		if items, eErr := s.emailAccountsProvider(ctx, userID); eErr == nil {
			emailAccounts = items
		}
	}
	if emailAccounts == nil {
		emailAccounts = []protocol.EmailAccountDTO{}
	}

	return protocol.ConnectionsOverviewResponse{
		OAuthConnectors:       oauthItems,
		SharedMCPServers:      sharedDTOs,
		PersonalMCPServers:    personalDTOs,
		PersonalPolicy:        policy,
		TotalPersonalMCPCount: totalPersonalCount,
		EmailAccounts:         emailAccounts,
	}, nil
}

func toUserOAuthConnectorItemDTO(app store.OAuthConnectorApp, conn *store.UserOAuthConnection) protocol.UserOAuthConnectorItemDTO {
	iconUpdatedAt := cloneUTCTimePtr(app.IconUpdatedAt)
	item := protocol.UserOAuthConnectorItemDTO{
		AppID:          app.ID,
		SourceKey:      protocol.OAuthAppSourceKey(app.ID),
		Name:           app.Name,
		Description:    app.Description,
		Icon:           protocol.NormalizeSceneIcon(app.Icon),
		Color:          protocol.NormalizeBotAvatarColor(app.Color),
		IconURL:        protocol.OAuthAppIconURL(app.ID, iconUpdatedAt),
		IconUpdatedAt:  iconUpdatedAt,
		AllowPrivateIP: app.AllowPrivateIP,
		ForceReadOnly:  app.ForceReadOnly,
		Status:         protocol.OAuthStatusNotConnected,
	}
	if conn != nil {
		item.Status = conn.Status
		item.AccountLabel = conn.AccountLabel
		item.ToolCount = conn.ToolCount
		item.ToolsTruncated = conn.ToolsTruncated
		item.LastSyncedAt = conn.LastSyncedAt
		item.LastError = conn.LastError
		t := conn.UpdatedAt.UTC()
		item.UpdatedAt = &t
	}
	return item
}

// --- Dynamic MCP OAuth 2.1 User Flow ---

func (s *Service) StartOAuth(ctx context.Context, userID, appID string) (protocol.StartOAuthResponse, error) {
	return s.StartOAuthWithOptions(ctx, userID, appID, protocol.StartOAuthRequest{})
}

func (s *Service) StartOAuthWithOptions(ctx context.Context, userID, appID string, req protocol.StartOAuthRequest) (protocol.StartOAuthResponse, error) {
	clientPlatform, err := normalizeOAuthClientPlatform(req.ClientPlatform)
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}
	mobileRedirectURI, err := validateMobileReturnURI(req.ReturnScheme, s.mobileUniversalLinkCallback)
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}

	app, err := s.store.GetOAuthConnectorAppByID(ctx, strings.TrimSpace(appID))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, httpx.LocaleText(ctx, "连接器应用不存在", "Connector app not found"))
		}
		return protocol.StartOAuthResponse{}, err
	}
	if !app.IsEnabled {
		return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "该连接器应用当前未启用", "This connector app is currently disabled"))
	}

	opts := s.appSSRFOptions(app.AllowPrivateIP)
	now := s.now()
	redirectURI := s.unifiedCallbackURL()

	// Step 1: Resolve OAuth endpoints (manual full config short-circuits auto-discovery).
	authEndpoint := strings.TrimSpace(app.ManualAuthEndpoint)
	tokenEndpoint := strings.TrimSpace(app.ManualTokenEndpoint)
	resourceURL := strings.TrimSpace(app.ResolvedResourceURL)

	manualComplete := authEndpoint != "" && tokenEndpoint != "" && strings.TrimSpace(app.ManualClientID) != ""
	if !manualComplete {
		needDiscover := (authEndpoint == "" && strings.TrimSpace(app.ResolvedAuthEndpoint) == "") ||
			(tokenEndpoint == "" && strings.TrimSpace(app.ResolvedTokenEndpoint) == "") ||
			(strings.TrimSpace(app.ManualClientID) == "" && !s.isDCRCacheValid(app, redirectURI, now) && strings.TrimSpace(app.ResolvedRegistrationEndpoint) == "" && app.MetadataRefreshedAt == nil)
		if needDiscover {
			disc, discErr := s.discoverOAuthMetadata(ctx, app.MCPEndpointURL, app.AllowPrivateIP)
			if discErr != nil {
				if errors.Is(discErr, errMCPNoOAuthRequired) {
					return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, msgMCPNoOAuthRequired, msgMCPNoOAuthRequiredEn))
				}
				if msg := ssrfguard.UserMessageForLocale(discErr, httpx.LocaleFromContext(ctx)); msg != "" {
					return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, msg)
				}
				return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrOAuthConfigRequired, httpx.LocaleText(ctx, msgOAuthDiscoverFailed, msgOAuthDiscoverFailedEn))
			}
			updated, updErr := s.store.UpdateOAuthConnectorAppDiscovery(ctx, app.ID, store.OAuthConnectorAppDiscovery{
				ResolvedResourceURL:          disc.ResourceURL,
				ResolvedIssuer:               disc.AuthorizationServer,
				ResolvedAuthEndpoint:         disc.AuthEndpoint,
				ResolvedTokenEndpoint:        disc.TokenEndpoint,
				ResolvedRegistrationEndpoint: disc.RegistrationEndpoint,
				ResolvedScopes:               disc.Scopes,
				ResolvedAuthMethods:          disc.AuthMethods,
				MetadataRefreshedAt:          &now,
			})
			if updErr == nil {
				app = updated
			} else {
				app.ResolvedResourceURL = disc.ResourceURL
				app.ResolvedIssuer = disc.AuthorizationServer
				app.ResolvedAuthEndpoint = disc.AuthEndpoint
				app.ResolvedTokenEndpoint = disc.TokenEndpoint
				app.ResolvedRegistrationEndpoint = disc.RegistrationEndpoint
				app.ResolvedScopes = disc.Scopes
				app.ResolvedAuthMethods = disc.AuthMethods
			}
		}
		if authEndpoint == "" {
			authEndpoint = strings.TrimSpace(app.ResolvedAuthEndpoint)
		}
		if tokenEndpoint == "" {
			tokenEndpoint = strings.TrimSpace(app.ResolvedTokenEndpoint)
		}
		resourceURL = strings.TrimSpace(app.ResolvedResourceURL)
	} else {
		// In pure manual mode, only pass resource if PRM previously discovered one.
		resourceURL = ""
	}

	if authEndpoint == "" || tokenEndpoint == "" {
		return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrOAuthConfigRequired, httpx.LocaleText(ctx, msgOAuthDiscoverFailed, msgOAuthDiscoverFailedEn))
	}
	if _, err := ssrfguard.ValidateURL(authEndpoint, opts); err != nil {
		return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, formatOutboundErrorCtx(ctx, err))
	}
	if _, err := ssrfguard.ValidateURL(tokenEndpoint, opts); err != nil {
		return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, formatOutboundErrorCtx(ctx, err))
	}

	// Step 2: Resolve OAuth client credentials (manual > valid cached DCR > RFC 7591 DCR).
	var (
		clientID        string
		clientSecretEnc string
		authMethod      string
	)
	if strings.TrimSpace(app.ManualClientID) != "" {
		clientID = strings.TrimSpace(app.ManualClientID)
		clientSecretEnc = app.ManualClientSecretEnc
		authMethod = selectClientAuthMethod(app.ResolvedAuthMethods, "", clientSecretEnc != "")
	} else if s.isDCRCacheValid(app, redirectURI, now) {
		clientID = strings.TrimSpace(app.DCRClientID)
		clientSecretEnc = app.DCRClientSecretEnc
		authMethod = selectClientAuthMethod(app.ResolvedAuthMethods, app.DCRClientAuthMethod, clientSecretEnc != "")
	} else {
		regApp, dcrErr := s.registerDCRClient(ctx, app, app.ResolvedRegistrationEndpoint, app.ResolvedAuthMethods, redirectURI)
		if dcrErr != nil {
			return protocol.StartOAuthResponse{}, dcrErr
		}
		app = regApp
		clientID = strings.TrimSpace(app.DCRClientID)
		clientSecretEnc = app.DCRClientSecretEnc
		authMethod = selectClientAuthMethod(app.ResolvedAuthMethods, app.DCRClientAuthMethod, clientSecretEnc != "")
	}

	scopes := cleanScopes(app.ManualScopes)
	if len(scopes) == 0 {
		scopes = cleanScopes(app.ResolvedScopes)
	}

	// Step 3: Generate CSRF state (256-bit), PKCE S256 verifier, and nonce; snapshot state in DB.
	stateRaw, err := randomBase64URL(32)
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}
	verifier, err := randomBase64URL(32)
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}
	nonce, err := randomBase64URL(16)
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}
	verifierEnc, err := config.EncryptSecret(s.secretKey, verifier)
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}

	u, err := url.Parse(authEndpoint)
	if err != nil {
		return protocol.StartOAuthResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "无效的授权地址", "Invalid authorization endpoint URL"))
	}
	var expectedIssuer string
	if !manualComplete && strings.TrimSpace(app.ResolvedIssuer) != "" {
		if norm, ok := normalizeOAuthIssuer(app.ResolvedIssuer); ok {
			expectedIssuer = norm
		}
	}
	if expectedIssuer == "" {
		if norm, ok := normalizeOAuthIssuer(originOfURL(u)); ok {
			expectedIssuer = oauthExpectedIssuerOriginPrefix + norm
		}
	}

	expiresAt := now.Add(oauthStateTTL)
	_, err = s.store.CreateOAuthState(ctx, store.OAuthState{
		StateHash:         sha256Hex(stateRaw),
		UserID:            userID,
		AppID:             app.ID,
		RedirectURI:       redirectURI,
		ResourceURL:       resourceURL,
		ExpectedIssuer:    expectedIssuer,
		TokenEndpoint:     tokenEndpoint,
		ClientID:          clientID,
		ClientSecretEnc:   clientSecretEnc,
		ClientAuthMethod:  authMethod,
		CodeVerifierEnc:   verifierEnc,
		Nonce:             nonce,
		Scopes:            scopes,
		ClientPlatform:    clientPlatform,
		MobileRedirectURI: mobileRedirectURI,
		ExpiresAt:         expiresAt,
		CreatedAt:         now,
	})
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", stateRaw)
	q.Set("code_challenge", pkceS256(verifier))
	q.Set("code_challenge_method", "S256")
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	if resourceURL != "" {
		q.Set("resource", resourceURL)
	}
	u.RawQuery = q.Encode()

	return protocol.StartOAuthResponse{
		AppID:          app.ID,
		AuthorizeURL:   u.String(),
		ExpiresAt:      expiresAt,
		AllowPrivateIP: app.AllowPrivateIP,
	}, nil
}

func (s *Service) HandleOAuthCallback(ctx context.Context, code, stateRaw, oauthErr, oauthErrDesc string, iss ...string) OAuthCallbackResult {
	var callbackIssuer string
	if len(iss) > 0 {
		callbackIssuer = strings.TrimSpace(iss[0])
	}
	var res OAuthCallbackResult
	stateRaw = strings.TrimSpace(stateRaw)
	if strings.TrimSpace(oauthErr) != "" {
		// Never echo untrusted provider error parameters directly into user-facing text or redirect URLs.
		res.ErrorCode = "oauth_denied"
		res.Message = httpx.LocaleText(ctx, "授权未完成或已取消，你可以关闭此页面后在 Fairy 中重试。", "Authorization was canceled or not completed. You can close this page and try again in Fairy.")
		if stateRaw != "" {
			if st, err := s.store.ConsumeOAuthState(ctx, sha256Hex(stateRaw), s.now()); err == nil {
				res.AppID = st.AppID
				res.MobileRedirectURI = st.MobileRedirectURI
				if app, appErr := s.store.GetOAuthConnectorAppByID(ctx, st.AppID); appErr == nil {
					res.AppName = app.Name
				}
			}
		}
		return res
	}
	code = strings.TrimSpace(code)
	if code == "" || stateRaw == "" {
		res.ErrorCode = "state_invalid"
		res.Message = httpx.LocaleText(ctx, "缺少授权参数，请返回 Fairy 重新发起连接。", "Missing authorization parameters. Please return to Fairy and reconnect.")
		if stateRaw != "" {
			if st, err := s.store.ConsumeOAuthState(ctx, sha256Hex(stateRaw), s.now()); err == nil {
				res.AppID = st.AppID
				res.MobileRedirectURI = st.MobileRedirectURI
				if app, appErr := s.store.GetOAuthConnectorAppByID(ctx, st.AppID); appErr == nil {
					res.AppName = app.Name
				}
			}
		}
		return res
	}

	stateHash := sha256Hex(stateRaw)
	now := s.now()

	s.callbackMu.Lock()
	if s.callbackInflight == nil {
		s.callbackInflight = make(map[string]*oauthCallbackFlight)
	}
	if s.recentCallbacks == nil {
		s.recentCallbacks = make(map[string]recentCallbackEntry)
	}
	// Prune expired recent callback entries.
	for k, v := range s.recentCallbacks {
		if now.After(v.expiresAt) {
			delete(s.recentCallbacks, k)
		}
	}
	if recent, ok := s.recentCallbacks[stateHash]; ok {
		s.callbackMu.Unlock()
		replayed := recent.res
		if replayed.Success {
			replayed.Message = httpx.LocaleText(ctx, "已成功连接，你可以关闭此窗口并返回 Fairy。", "Connected successfully. You can close this window and return to Fairy.")
		}
		return replayed
	}
	if existing, ok := s.callbackInflight[stateHash]; ok {
		s.callbackMu.Unlock()
		select {
		case <-existing.done:
			replayed := existing.res
			if replayed.Success {
				replayed.Message = httpx.LocaleText(ctx, "已成功连接，你可以关闭此窗口并返回 Fairy。", "Connected successfully. You can close this window and return to Fairy.")
			}
			return replayed
		case <-ctx.Done():
			res.Message = httpx.LocaleText(ctx, "授权回调超时，请返回 Fairy 查看连接状态。", "Authorization callback timed out. Please return to Fairy to check connection status.")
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
		if res.Success {
			s.recentCallbacks[stateHash] = recentCallbackEntry{
				res:       res,
				expiresAt: s.now().Add(callbackReplayTTL),
			}
		}
		s.callbackMu.Unlock()
	}()

	st, err := s.store.ConsumeOAuthState(ctx, stateHash, now)
	if err != nil {
		res.ErrorCode = "state_invalid"
		res.Message = httpx.LocaleText(ctx, "授权链接已过期或已使用，请返回 Fairy 重新点击连接。", "Authorization link has expired or has already been used. Please return to Fairy and reconnect.")
		return res
	}
	res.AppID = st.AppID
	res.MobileRedirectURI = st.MobileRedirectURI

	// RFC 9207: if callback carries `iss`, verify it against the expected issuer snapshotted at StartOAuth.
	// Auto-discovered RFC 8414 issuers require strict exact matching; manual mode synthesizes an origin-only
	// expectation so path-based IdP issuers (Keycloak /realms/..., Okta /oauth2/default, Entra ID /<tenant>/v2.0)
	// are permitted while cross-origin mix-up attacks remain blocked.
	if callbackIssuer != "" {
		normIss, okIss := normalizeOAuthIssuer(callbackIssuer)
		if !okIss {
			res.ErrorCode = "state_invalid"
			res.Message = httpx.LocaleText(ctx, "授权来源校验失败，请返回 Fairy 重新发起连接。", "Authorization issuer verification failed. Please return to Fairy and reconnect.")
			return res
		}
		if strings.HasPrefix(st.ExpectedIssuer, oauthExpectedIssuerOriginPrefix) {
			expectedOrigin := strings.TrimPrefix(st.ExpectedIssuer, oauthExpectedIssuerOriginPrefix)
			normExp, okExp := normalizeOAuthIssuer(expectedOrigin)
			if !okExp || !sameURLOrigin(normIss, normExp) {
				res.ErrorCode = "state_invalid"
				res.Message = httpx.LocaleText(ctx, "授权来源校验失败，请返回 Fairy 重新发起连接。", "Authorization issuer verification failed. Please return to Fairy and reconnect.")
				return res
			}
		} else {
			normExp, okExp := normalizeOAuthIssuer(st.ExpectedIssuer)
			if !okExp || normIss != normExp {
				res.ErrorCode = "state_invalid"
				res.Message = httpx.LocaleText(ctx, "授权来源校验失败，请返回 Fairy 重新发起连接。", "Authorization issuer verification failed. Please return to Fairy and reconnect.")
				return res
			}
		}
	}

	user, userErr := s.store.GetUserByID(ctx, st.UserID)
	if userErr != nil || user.Status != protocol.UserStatusActive {
		res.ErrorCode = "account_inactive"
		res.Message = httpx.LocaleText(ctx, "账号当前不可用，无法完成授权。", "Account is currently unavailable and cannot complete authorization.")
		return res
	}

	app, err := s.store.GetOAuthConnectorAppByID(ctx, st.AppID)
	if err != nil || !app.IsEnabled {
		res.ErrorCode = "app_disabled"
		res.Message = httpx.LocaleText(ctx, "该连接器应用当前未启用，请联系管理员。", "This connector app is currently disabled. Please contact your administrator.")
		return res
	}
	res.AppID = app.ID
	res.AppName = app.Name

	var clientSecret string
	if st.ClientSecretEnc != "" {
		plain, decErr := config.DecryptSecret(s.secretKey, st.ClientSecretEnc)
		if decErr != nil {
			res.ErrorCode = "internal_error"
			res.Message = httpx.LocaleText(ctx, "服务端密钥配置异常，请联系管理员。", "Server key configuration error. Please contact your administrator.")
			return res
		}
		clientSecret = plain
	}
	verifier, err := config.DecryptSecret(s.secretKey, st.CodeVerifierEnc)
	if err != nil {
		res.ErrorCode = "internal_error"
		res.Message = httpx.LocaleText(ctx, "服务端密钥配置异常，请联系管理员。", "Server key configuration error. Please contact your administrator.")
		return res
	}

	tokenRes, err := s.exchangeOAuth21Code(
		ctx,
		app.AllowPrivateIP,
		st.TokenEndpoint,
		st.ClientID,
		clientSecret,
		st.ClientAuthMethod,
		st.RedirectURI,
		code,
		verifier,
		st.ResourceURL,
	)
	if err != nil {
		var tokErr *oauthTokenError
		if errors.As(err, &tokErr) && (tokErr.OAuthError == "invalid_client" || tokErr.OAuthError == "unauthorized_client") && strings.TrimSpace(app.ManualClientID) == "" && strings.TrimSpace(app.DCRClientID) != "" {
			_, _ = s.store.UpdateOAuthConnectorAppDCR(ctx, app.ID, store.OAuthConnectorAppDCR{})
		}
		res.ErrorCode = "token_exchange_failed"
		res.Message = httpx.LocaleText(ctx, "无法换取授权凭据，请返回 Fairy 重新连接。", "Failed to exchange authorization token. Please return to Fairy and reconnect.")
		return res
	}

	accountLabel := extractAccountLabelFromToken(tokenRes.IDToken, tokenRes.AccessToken)
	accessEnc, err := config.EncryptSecret(s.secretKey, tokenRes.AccessToken)
	if err != nil {
		res.ErrorCode = "internal_error"
		res.Message = httpx.LocaleText(ctx, "保存授权凭据失败，请稍后重试。", "Failed to save authorization credentials. Please try again later.")
		return res
	}
	var refreshEnc string
	if tokenRes.RefreshToken != "" {
		enc, encErr := config.EncryptSecret(s.secretKey, tokenRes.RefreshToken)
		if encErr != nil {
			res.ErrorCode = "internal_error"
			res.Message = httpx.LocaleText(ctx, "保存刷新凭据失败，请稍后重试。", "Failed to save refresh credentials. Please try again later.")
			return res
		}
		refreshEnc = enc
	}

	var expiresAt *time.Time
	if tokenRes.ExpiresIn > 0 {
		t := now.Add(time.Duration(tokenRes.ExpiresIn) * time.Second)
		expiresAt = &t
	}
	scopes := tokenRes.Scopes
	if len(scopes) == 0 {
		scopes = st.Scopes
	}

	// Preserve existing refresh_token & discovered_tools while persisting the new connection.
	var existingTools []protocol.MCPToolMeta
	var existingTruncated bool
	var existingSyncedAt *time.Time
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		effRefreshEnc := refreshEnc
		if prev, getErr := tx.GetUserOAuthConnection(ctx, st.UserID, app.ID); getErr == nil {
			if effRefreshEnc == "" && prev.RefreshTokenEnc != "" {
				effRefreshEnc = prev.RefreshTokenEnc
			}
			existingTools = prev.DiscoveredTools
			existingTruncated = prev.ToolsTruncated
			existingSyncedAt = prev.LastSyncedAt
		}
		_, txErr := tx.UpsertUserOAuthConnection(ctx, store.UserOAuthConnection{
			ID:              uuid.NewString(),
			UserID:          st.UserID,
			AppID:           app.ID,
			Status:          protocol.OAuthStatusConnected,
			AccountLabel:    accountLabel,
			AccessTokenEnc:  accessEnc,
			RefreshTokenEnc: effRefreshEnc,
			TokenType:       tokenRes.TokenType,
			Scopes:          scopes,
			TokenExpiresAt:  expiresAt,
			DiscoveredTools: existingTools,
			ToolCount:       len(existingTools),
			ToolsTruncated:  existingTruncated,
			LastSyncedAt:    existingSyncedAt,
			LastError:       "",
			CreatedAt:       now,
			UpdatedAt:       now,
		})
		return txErr
	})
	if err != nil {
		res.ErrorCode = "internal_error"
		res.Message = httpx.LocaleText(ctx, "保存授权状态失败，请稍后重试。", "Failed to save authorization state. Please try again later.")
		return res
	}

	// Immediately discover per-user MCP tools over Streamable HTTP with the fresh Bearer token.
	toolCount := len(existingTools)
	if mcpClient, cErr := s.newMCPClientForOAuthApp(app, tokenRes.AccessToken); cErr == nil {
		tools, truncated, discErr := mcpClient.DiscoverToolsWithMeta(ctx)
		if discErr == nil {
			syncedAt := s.now()
			_, _ = s.store.UpdateUserOAuthConnectionTools(ctx, st.UserID, app.ID, tools, truncated, syncedAt, "")
			toolCount = len(tools)
		} else {
			// Keep status=connected so user doesn't lose their fresh token on transient tools/list timeout.
			_, _ = s.store.UpdateUserOAuthConnectionStatus(ctx, st.UserID, app.ID, protocol.OAuthStatusConnected, httpx.LocaleText(ctx, msgCallbackSyncRetry, msgCallbackSyncRetryEn))
		}
	} else {
		_, _ = s.store.UpdateUserOAuthConnectionStatus(ctx, st.UserID, app.ID, protocol.OAuthStatusConnected, formatOutboundErrorCtx(ctx, cErr))
	}

	s.publishConnectionEvent(ctx, st.UserID, protocol.OAuthAppSourceKey(app.ID), protocol.SyncOpUpsert, "oauth", string(protocol.OAuthStatusConnected))

	res.Success = true
	res.AccountLabel = accountLabel
	res.ToolCount = toolCount
	res.Message = httpx.LocaleText(ctx, "已成功连接，你可以关闭此窗口并返回 Fairy。", "Connected successfully. You can close this window and return to Fairy.")
	return res
}

func (s *Service) SyncUserOAuthTools(ctx context.Context, userID, appID string) (protocol.SyncOAuthConnectorToolsResponse, error) {
	app, err := s.store.GetOAuthConnectorAppByID(ctx, strings.TrimSpace(appID))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SyncOAuthConnectorToolsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, httpx.LocaleText(ctx, "连接器应用不存在", "Connector app not found"))
		}
		return protocol.SyncOAuthConnectorToolsResponse{}, err
	}
	if !app.IsEnabled {
		return protocol.SyncOAuthConnectorToolsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "该连接器应用当前未启用", "This connector app is currently disabled"))
	}
	conn, err := s.store.GetUserOAuthConnection(ctx, userID, app.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SyncOAuthConnectorToolsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, httpx.LocaleText(ctx, "尚未连接该应用", "This app is not connected yet"))
		}
		return protocol.SyncOAuthConnectorToolsResponse{}, err
	}
	if conn.Status != protocol.OAuthStatusConnected {
		return protocol.SyncOAuthConnectorToolsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "授权已失效，请重新连接", "Authorization has expired; please reconnect"))
	}

	tools, truncated, syncErr := s.discoverUserOAuthToolsWithRetry(ctx, userID, app)
	if syncErr != nil {
		msg := formatOutboundErrorCtx(ctx, syncErr)
		latest, _ := s.store.GetUserOAuthConnection(ctx, userID, app.ID)
		if latest.ID == "" {
			latest = conn
		}
		return protocol.SyncOAuthConnectorToolsResponse{
			OK:        false,
			ToolCount: latest.ToolCount,
			Message:   msg,
			Connector: toUserOAuthConnectorItemDTO(app, &latest),
		}, nil
	}

	now := s.now()
	updated, err := s.store.UpdateUserOAuthConnectionTools(ctx, userID, app.ID, tools, truncated, now, "")
	if err != nil {
		return protocol.SyncOAuthConnectorToolsResponse{}, err
	}
	s.publishConnectionEvent(ctx, userID, protocol.OAuthAppSourceKey(app.ID), protocol.SyncOpUpsert, "oauth", string(updated.Status))

	msg := fmt.Sprintf(httpx.LocaleText(ctx, "已同步 %d 项工具", "Synced %d tools"), len(tools))
	if truncated {
		msg = httpx.LocaleText(ctx, msgToolsTruncated, msgToolsTruncatedEn)
	}
	return protocol.SyncOAuthConnectorToolsResponse{
		OK:             true,
		ToolCount:      len(tools),
		ToolsTruncated: truncated,
		Message:        msg,
		Connector:      toUserOAuthConnectorItemDTO(app, &updated),
	}, nil
}

func (s *Service) discoverUserOAuthToolsWithRetry(ctx context.Context, userID string, app store.OAuthConnectorApp) ([]protocol.MCPToolMeta, bool, error) {
	accessToken, err := s.getValidAccessToken(ctx, userID, app.ID, "")
	if err != nil {
		return nil, false, err
	}
	client, err := s.newMCPClientForOAuthApp(app, accessToken)
	if err != nil {
		return nil, false, err
	}
	tools, truncated, discErr := client.DiscoverToolsWithMeta(ctx)
	if discErr == nil {
		return tools, truncated, nil
	}
	var authErr *mcpclient.AuthRequiredError
	if !errors.As(discErr, &authErr) {
		return nil, false, discErr
	}
	// Single refresh + single retry on 401 (passing failedAccessToken so concurrent 401s reuse the refreshed token).
	refreshedToken, rErr := s.getValidAccessToken(ctx, userID, app.ID, accessToken)
	if rErr != nil {
		return nil, false, rErr
	}
	retryClient, err := s.newMCPClientForOAuthApp(app, refreshedToken)
	if err != nil {
		return nil, false, err
	}
	tools, truncated, retryErr := retryClient.DiscoverToolsWithMeta(ctx)
	if retryErr != nil {
		var retryAuthErr *mcpclient.AuthRequiredError
		if errors.As(retryErr, &retryAuthErr) {
			s.markConnectionNeedsReauth(ctx, userID, app.ID, httpx.LocaleText(ctx, "登录已过期，请重新授权", "Session expired; please reauthorize"))
		}
		return nil, false, retryErr
	}
	return tools, truncated, nil
}

func (s *Service) DisconnectOAuth(ctx context.Context, userID, appID string) error {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "无效的应用 ID", "Invalid app ID"))
	}
	sk := protocol.OAuthAppSourceKey(appID)
	var canceledApprovals []store.ToolApproval
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if delErr := tx.DeleteUserOAuthConnection(ctx, userID, appID); delErr != nil {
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
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, httpx.LocaleText(ctx, "未找到该连接器授权记录", "Connector authorization record not found"))
		}
		return err
	}
	s.broadcastCanceledApprovals(ctx, canceledApprovals)
	s.publishConnectionEvent(ctx, userID, sk, protocol.SyncOpDelete, "oauth", string(protocol.OAuthStatusNotConnected))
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

func (s *Service) acquireOAuthRefreshDistLock(ctx context.Context, userID, appID string) (func(), error) {
	if s.cache == nil {
		return func() {}, nil
	}
	lockKey := fmt.Sprintf("oauth_refresh:%s:%s", userID, appID)
	token := uuid.NewString()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ok, err := s.cache.AcquireLock(ctx, lockKey, token, oauthRefreshDistLockTTL)
		if err != nil {
			return func() {}, nil
		}
		if ok {
			return func() {
				_ = s.cache.ReleaseLock(context.Background(), lockKey, token)
			}, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New(httpx.LocaleText(ctx, "获取刷新锁超时，请稍后重试", "Timed out acquiring refresh lock; please try again later"))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func shardIndex(key string, shards uint32) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return h.Sum32() % shards
}

func (s *Service) userAppMutex(userID, appID string) *sync.Mutex {
	return &s.refreshLocks[shardIndex(userID+":"+appID, uint32(len(s.refreshLocks)))]
}

func (s *Service) markConnectionNeedsReauth(ctx context.Context, userID, appID, reason string) {
	_, _ = s.store.UpdateUserOAuthConnectionStatus(ctx, userID, appID, protocol.OAuthStatusNeedsReauth, reason)
	s.publishConnectionEvent(ctx, userID, protocol.OAuthAppSourceKey(appID), protocol.SyncOpUpsert, "oauth", string(protocol.OAuthStatusNeedsReauth))
}

// getValidAccessToken returns a valid decrypted OAuth access token for (userID, appID),
// serializing concurrent refreshes per user+app via fixed-shard mutex + distributed lock + DB double-check.
// When failedAccessToken is non-empty (on 401), a refresh is only executed if the persisted token
// still matches failedAccessToken (preventing duplicate refresh_token submissions under concurrency).
func (s *Service) getValidAccessToken(ctx context.Context, userID, appID, failedAccessToken string) (string, error) {
	conn, err := s.store.GetUserOAuthConnection(ctx, userID, appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", errors.New(httpx.LocaleText(ctx, "未连接该外部应用，请先在「设置 → 连接」中授权", "External app is not connected. Please authorize it in Settings -> Connections first."))
		}
		return "", err
	}
	if conn.Status != protocol.OAuthStatusConnected {
		return "", errors.New(httpx.LocaleText(ctx, "授权已失效，请前往「设置 → 连接」重新连接", "Authorization has expired. Please reconnect in Settings -> Connections."))
	}
	app, appErr := s.store.GetOAuthConnectorAppByID(ctx, appID)
	if appErr != nil || !app.IsEnabled {
		return "", errors.New(httpx.LocaleText(ctx, "该外部连接器应用当前未启用", "This external connector app is currently disabled"))
	}

	now := s.now()
	curAccess, curDecErr := config.DecryptSecret(s.secretKey, conn.AccessTokenEnc)
	notExpired := conn.TokenExpiresAt == nil || conn.TokenExpiresAt.After(now.Add(tokenRefreshEarlyWindow))
	if curDecErr == nil && curAccess != "" && notExpired && (failedAccessToken == "" || curAccess != failedAccessToken) {
		return curAccess, nil
	}

	mu := s.userAppMutex(userID, appID)
	mu.Lock()
	defer mu.Unlock()

	releaseDist, lockErr := s.acquireOAuthRefreshDistLock(ctx, userID, appID)
	if lockErr != nil {
		return "", lockErr
	}
	defer releaseDist()

	// Double-check after acquiring local + distributed lock in case a sibling goroutine/instance already refreshed it.
	conn, err = s.store.GetUserOAuthConnection(ctx, userID, appID)
	if err != nil {
		return "", err
	}
	if conn.Status != protocol.OAuthStatusConnected {
		return "", errors.New(httpx.LocaleText(ctx, "授权已失效，请前往「设置 → 连接」重新连接", "Authorization has expired. Please reconnect in Settings -> Connections."))
	}
	app, err = s.store.GetOAuthConnectorAppByID(ctx, appID)
	if err != nil || !app.IsEnabled {
		return "", errors.New(httpx.LocaleText(ctx, "该外部连接器应用当前未启用", "This external connector app is currently disabled"))
	}
	now = s.now()
	freshAccess, freshDecErr := config.DecryptSecret(s.secretKey, conn.AccessTokenEnc)
	freshNotExpired := conn.TokenExpiresAt == nil || conn.TokenExpiresAt.After(now.Add(tokenRefreshEarlyWindow))
	if freshDecErr == nil && freshAccess != "" && freshNotExpired && (failedAccessToken == "" || freshAccess != failedAccessToken) {
		return freshAccess, nil
	}

	if conn.RefreshTokenEnc == "" {
		s.markConnectionNeedsReauth(ctx, userID, appID, httpx.LocaleText(ctx, "登录已过期，请重新授权", "Session expired; please reauthorize"))
		return "", errors.New(httpx.LocaleText(ctx, "授权已过期，请前往「设置 → 连接」重新连接", "Authorization has expired. Please reconnect in Settings -> Connections."))
	}
	refreshToken, err := config.DecryptSecret(s.secretKey, conn.RefreshTokenEnc)
	if err != nil || strings.TrimSpace(refreshToken) == "" {
		s.markConnectionNeedsReauth(ctx, userID, appID, httpx.LocaleText(ctx, "登录已过期，请重新授权", "Session expired; please reauthorize"))
		return "", errors.New(httpx.LocaleText(ctx, "授权已失效，请前往「设置 → 连接」重新连接", "Authorization has expired. Please reconnect in Settings -> Connections."))
	}

	tokenEndpoint := strings.TrimSpace(app.ManualTokenEndpoint)
	if tokenEndpoint == "" {
		tokenEndpoint = strings.TrimSpace(app.ResolvedTokenEndpoint)
	}
	if tokenEndpoint == "" {
		s.markConnectionNeedsReauth(ctx, userID, appID, httpx.LocaleText(ctx, "授权配置已变更，请重新连接", "Authorization configuration changed; please reconnect"))
		return "", errors.New(httpx.LocaleText(ctx, "授权配置已变更，请前往「设置 → 连接」重新连接", "Authorization configuration changed. Please reconnect in Settings -> Connections."))
	}

	var (
		clientID        string
		clientSecretEnc string
		authMethod      string
		usingDCR        bool
	)
	if strings.TrimSpace(app.ManualClientID) != "" {
		clientID = strings.TrimSpace(app.ManualClientID)
		clientSecretEnc = app.ManualClientSecretEnc
		authMethod = selectClientAuthMethod(app.ResolvedAuthMethods, "", clientSecretEnc != "")
	} else {
		clientID = strings.TrimSpace(app.DCRClientID)
		clientSecretEnc = app.DCRClientSecretEnc
		authMethod = selectClientAuthMethod(app.ResolvedAuthMethods, app.DCRClientAuthMethod, clientSecretEnc != "")
		usingDCR = true
	}
	if clientID == "" {
		s.markConnectionNeedsReauth(ctx, userID, appID, httpx.LocaleText(ctx, "授权配置已变更，请重新连接", "Authorization configuration changed; please reconnect"))
		return "", errors.New(httpx.LocaleText(ctx, "授权配置已变更，请前往「设置 → 连接」重新连接", "Authorization configuration changed. Please reconnect in Settings -> Connections."))
	}
	var clientSecret string
	if clientSecretEnc != "" {
		plain, decErr := config.DecryptSecret(s.secretKey, clientSecretEnc)
		if decErr != nil {
			return "", decErr
		}
		clientSecret = plain
	}

	resourceURL := strings.TrimSpace(app.ResolvedResourceURL)
	if app.ConfigMode == protocol.OAuthConfigModeManual && strings.TrimSpace(app.ManualAuthEndpoint) != "" && strings.TrimSpace(app.ManualTokenEndpoint) != "" {
		resourceURL = ""
	}

	refreshed, refreshErr := s.refreshOAuth21Token(ctx, app.AllowPrivateIP, tokenEndpoint, clientID, clientSecret, authMethod, refreshToken, resourceURL)
	if refreshErr != nil {
		var tokErr *oauthTokenError
		if errors.As(refreshErr, &tokErr) && tokErr.Permanent {
			if usingDCR && (tokErr.OAuthError == "invalid_client" || tokErr.OAuthError == "unauthorized_client") {
				_, _ = s.store.UpdateOAuthConnectorAppDCR(ctx, app.ID, store.OAuthConnectorAppDCR{})
			}
			s.markConnectionNeedsReauth(ctx, userID, appID, httpx.LocaleText(ctx, "登录已过期，请重新授权", "Session expired; please reauthorize"))
			return "", errors.New(httpx.LocaleText(ctx, "授权已失效，请前往「设置 → 连接」重新连接", "Authorization has expired. Please reconnect in Settings -> Connections."))
		}
		// Transient failure (5xx / 429 / network timeout): do NOT downgrade status to needs_reauth.
		return "", fmt.Errorf(httpx.LocaleText(ctx, "刷新授权暂不可用，请稍后重试: %s", "Token refresh is temporarily unavailable; please try again later: %s"), formatOutboundErrorCtx(ctx, refreshErr))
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
		cur, getErr := tx.GetUserOAuthConnection(ctx, userID, appID)
		if getErr != nil {
			return getErr
		}
		cur.AccessTokenEnc = newAccessEnc
		if refreshed.RefreshToken != "" {
			cur.RefreshTokenEnc = newRefreshEnc
		}
		if refreshed.TokenType != "" {
			cur.TokenType = refreshed.TokenType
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

func (s *Service) newMCPClientForOAuthApp(app store.OAuthConnectorApp, accessToken string) (*mcpclient.Client, error) {
	opts := s.appSSRFOptions(app.AllowPrivateIP)
	var httpClient *http.Client
	if s.mcpSafetyOverride != nil && s.mcpSafetyOverride.HTTPClient != nil {
		httpClient = s.mcpSafetyOverride.HTTPClient
	} else if s.oauthHTTP != nil {
		httpClient = s.oauthHTTP
	} else if s.mcpSafetyOverride == nil {
		if app.AllowPrivateIP {
			httpClient = s.safeClientPrivate
		} else {
			httpClient = s.safeClientPublic
		}
	}
	return mcpclient.New(mcpclient.Config{
		EndpointURL: app.MCPEndpointURL,
		Transport:   protocol.MCPTransportStreamableHTTP,
		Auth: mcpclient.AuthConfig{
			Type:   protocol.MCPAuthOAuth,
			Secret: accessToken,
		},
		SSRFOptions: opts,
		HTTPClient:  httpClient,
	})
}

func (s *Service) callUserOAuthMCPTool(ctx context.Context, userID string, app store.OAuthConnectorApp, rawToolName string, rawArgs json.RawMessage) (string, string, bool, error) {
	accessToken, err := s.getValidAccessToken(ctx, userID, app.ID, "")
	if err != nil {
		return err.Error(), "", true, err
	}
	client, err := s.newMCPClientForOAuthApp(app, accessToken)
	if err != nil {
		msg := formatOutboundErrorCtx(ctx, err)
		return msg, "", true, errors.New(msg)
	}
	text, isErr, callErr := client.CallTool(ctx, rawToolName, rawArgs)
	if callErr != nil {
		var authErr *mcpclient.AuthRequiredError
		if errors.As(callErr, &authErr) {
			refreshed, rErr := s.getValidAccessToken(ctx, userID, app.ID, accessToken)
			if rErr != nil {
				return rErr.Error(), "", true, rErr
			}
			retryClient, cErr := s.newMCPClientForOAuthApp(app, refreshed)
			if cErr != nil {
				msg := formatOutboundErrorCtx(ctx, cErr)
				return msg, "", true, errors.New(msg)
			}
			text, isErr, callErr = retryClient.CallTool(ctx, rawToolName, rawArgs)
			if callErr != nil {
				var retryAuthErr *mcpclient.AuthRequiredError
				if errors.As(callErr, &retryAuthErr) {
					s.markConnectionNeedsReauth(ctx, userID, app.ID, httpx.LocaleText(ctx, "登录已过期，请重新授权", "Session expired; please reauthorize"))
					errMsg := httpx.LocaleText(ctx, "授权已失效，请前往「设置 → 连接」重新连接", "Authorization has expired. Please reconnect in Settings -> Connections.")
					return errMsg, "", true, errors.New(errMsg)
				}
			}
		}
	}
	if callErr != nil {
		msg := formatOutboundErrorCtx(ctx, callErr)
		return msg, "", true, errors.New(msg)
	}
	summary := truncateRunes(strings.TrimSpace(text), 140)
	if summary == "" {
		if isErr {
			summary = fmt.Sprintf(httpx.LocaleText(ctx, "%s 返回错误", "%s returned an error"), app.Name)
		} else {
			summary = fmt.Sprintf(httpx.LocaleText(ctx, "已在 %s 完成操作", "Completed action in %s"), app.Name)
		}
	}
	return text, summary, isErr, nil
}

// --- Remote MCP Management (Admin Global, User Personal & Bot-Exclusive) ---

func isUserOwnedMCPScope(scope protocol.MCPScope) bool {
	return scope == protocol.MCPScopeUser || scope == protocol.MCPScopeBot
}

func (s *Service) mcpSSRFOptions(scope protocol.MCPScope, allowPrivateIP bool) ssrfguard.Options {
	opts := ssrfguard.Options{
		AllowPrivate:        allowPrivateIP,
		AllowHTTPForPrivate: allowPrivateIP,
		AllowInsecureHTTP:   false,
		DisableProxy:        isUserOwnedMCPScope(scope) || allowPrivateIP,
		Timeout:             mcpclient.DefaultCallTimeout,
	}
	if s.mcpSafetyOverride != nil {
		if s.mcpSafetyOverride.Resolver != nil {
			opts.Resolver = s.mcpSafetyOverride.Resolver
		}
		if s.mcpSafetyOverride.AllowInsecureHTTP {
			opts.AllowInsecureHTTP = true
		}
		if s.mcpSafetyOverride.AllowPrivateForTests {
			if scope == protocol.MCPScopeGlobal || !s.mcpSafetyOverride.ForceBlockPrivatePersonal {
				opts.AllowPrivate = true
				opts.AllowHTTPForPrivate = true
				opts.DisableProxy = true
			}
		}
	}
	// Personal & bot-exclusive MCP never route through HTTP_PROXY.
	if isUserOwnedMCPScope(scope) {
		opts.DisableProxy = true
	}
	return opts
}

func (s *Service) newMCPClientForServer(srv store.MCPServer) (*mcpclient.Client, error) {
	authCfg, err := s.decryptMCPAuth(srv)
	if err != nil {
		return nil, err
	}
	opts := s.mcpSSRFOptions(srv.Scope, srv.AllowPrivateIP)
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
	srv, err := s.buildNewMCPServer(ctx, protocol.MCPScopeGlobal, nil, nil, req)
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
	updated, err := s.applyMCPServerUpdate(ctx, existing, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	var saved store.MCPServer
	var canceledApprovals []store.ToolApproval
	if existing.IsEnabled && !updated.IsEnabled {
		sk := protocol.MCPSourceKey(id)
		err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
			var uErr error
			saved, uErr = tx.UpdateMCPServer(ctx, updated)
			if uErr != nil {
				return uErr
			}
			rows, cancelErr := tx.CancelPendingToolApprovalsBySourceKey(ctx, nil, sk, s.now())
			if cancelErr != nil {
				return cancelErr
			}
			canceledApprovals = rows
			return nil
		})
	} else {
		saved, err = s.store.UpdateMCPServer(ctx, updated)
	}
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if len(canceledApprovals) > 0 {
		s.broadcastCanceledApprovals(ctx, canceledApprovals)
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
	srv, err := s.buildEphemeralTestMCPServer(ctx, protocol.MCPScopeGlobal, "", "", req)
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

func (s *Service) mcpQuotaLockFor(userID string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(userID))
	return &s.mcpQuotaLocks[h.Sum32()%uint32(len(s.mcpQuotaLocks))]
}

func (s *Service) CreateUserMCPServer(ctx context.Context, userID string, req protocol.CreateMCPServerRequest) (protocol.MCPServerDTO, error) {
	policy, err := s.GetPersonalMCPPolicy(ctx)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if !policy.AllowPersonalMCP {
		return protocol.MCPServerDTO{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, httpx.LocaleText(ctx, "管理员已关闭个人远端 MCP 连接功能", "Personal remote MCP connections are disabled by the administrator"))
	}
	req.ForceReadOnly = false // personal MCP can never bypass write confirmation via force_read_only
	uid := userID
	srv, err := s.buildNewMCPServer(ctx, protocol.MCPScopeUser, &uid, nil, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	mu := s.mcpQuotaLockFor(userID)
	mu.Lock()
	var saved store.MCPServer
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if lockErr := tx.AcquireUserMCPLock(ctx, userID); lockErr != nil {
			return lockErr
		}
		count, countErr := tx.CountUserMCPServers(ctx, userID)
		if countErr != nil {
			return countErr
		}
		if count >= policy.MaxPerUser {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf(httpx.LocaleText(ctx, "个人远端 MCP 数量已达上限（最多 %d 个）", "Personal remote MCP server limit reached (maximum %d)"), policy.MaxPerUser))
		}
		var createErr error
		saved, createErr = tx.CreateMCPServer(ctx, srv)
		return createErr
	})
	mu.Unlock()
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
		return protocol.MCPServerDTO{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, httpx.LocaleText(ctx, "管理员已关闭个人远端 MCP 连接功能", "Personal remote MCP connections are disabled by the administrator"))
	}
	existing, err := s.getOwnedUserMCPServer(ctx, userID, id)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	req.ForceReadOnly = nil // personal MCP can never set force_read_only
	updated, err := s.applyMCPServerUpdate(ctx, existing, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	var saved store.MCPServer
	var canceledApprovals []store.ToolApproval
	if existing.IsEnabled && !updated.IsEnabled {
		sk := protocol.MCPSourceKey(id)
		err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
			var uErr error
			saved, uErr = tx.UpdateMCPServer(ctx, updated)
			if uErr != nil {
				return uErr
			}
			uid := userID
			rows, cancelErr := tx.CancelPendingToolApprovalsBySourceKey(ctx, &uid, sk, s.now())
			if cancelErr != nil {
				return cancelErr
			}
			canceledApprovals = rows
			return nil
		})
	} else {
		saved, err = s.store.UpdateMCPServer(ctx, updated)
	}
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if len(canceledApprovals) > 0 {
		s.broadcastCanceledApprovals(ctx, canceledApprovals)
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
		return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, httpx.LocaleText(ctx, "管理员已关闭个人远端 MCP 连接功能", "Personal remote MCP connections are disabled by the administrator"))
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
		return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, httpx.LocaleText(ctx, "管理员已关闭个人远端 MCP 连接功能", "Personal remote MCP connections are disabled by the administrator"))
	}
	req.ForceReadOnly = false
	srv, err := s.buildEphemeralTestMCPServer(ctx, protocol.MCPScopeUser, userID, "", req)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	return s.runMCPStatelessTest(ctx, srv)
}

// --- Bot-Exclusive Remote MCP Management (V2.16) ---

func (s *Service) getOwnedBotMCPServer(ctx context.Context, userID, botID, serverID string) (store.MCPServer, error) {
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.MCPServer{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return store.MCPServer{}, err
	}
	srv, err := s.store.GetMCPServerByID(ctx, serverID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.MCPServer{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
		}
		return store.MCPServer{}, err
	}
	if srv.Scope != protocol.MCPScopeBot || srv.OwnerUserID == nil || *srv.OwnerUserID != userID || srv.BotID == nil || *srv.BotID != botID {
		return store.MCPServer{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
	}
	return srv, nil
}

func (s *Service) ListBotMCPServers(ctx context.Context, userID, botID string) (protocol.BotMCPServersResponse, error) {
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.BotMCPServersResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.BotMCPServersResponse{}, err
	}
	rows, err := s.store.ListBotMCPServers(ctx, userID, botID)
	if err != nil {
		return protocol.BotMCPServersResponse{}, err
	}
	policy, err := s.GetPersonalMCPPolicy(ctx)
	if err != nil {
		return protocol.BotMCPServersResponse{}, err
	}
	totalCount, err := s.store.CountUserMCPServers(ctx, userID)
	if err != nil {
		return protocol.BotMCPServersResponse{}, err
	}
	out := make([]protocol.MCPServerDTO, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.toMCPServerDTO(r, true))
	}
	return protocol.BotMCPServersResponse{
		BotID:              botID,
		Servers:            out,
		PersonalPolicy:     policy,
		TotalPersonalCount: totalCount,
	}, nil
}

func (s *Service) CreateBotMCPServer(ctx context.Context, userID, botID string, req protocol.CreateMCPServerRequest) (protocol.MCPServerDTO, error) {
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MCPServerDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.MCPServerDTO{}, err
	}
	policy, err := s.GetPersonalMCPPolicy(ctx)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if !policy.AllowPersonalMCP {
		return protocol.MCPServerDTO{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, httpx.LocaleText(ctx, "管理员已关闭个人远端 MCP 连接功能", "Personal remote MCP connections are disabled by the administrator"))
	}
	req.ForceReadOnly = false // bot-exclusive MCP can never bypass write confirmation via force_read_only
	uid := userID
	bid := botID
	srv, err := s.buildNewMCPServer(ctx, protocol.MCPScopeBot, &uid, &bid, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	mu := s.mcpQuotaLockFor(userID)
	mu.Lock()
	var saved store.MCPServer
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if lockErr := tx.AcquireUserMCPLock(ctx, userID); lockErr != nil {
			return lockErr
		}
		if _, botErr := tx.GetBotByID(ctx, userID, botID); botErr != nil {
			if errors.Is(botErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
			}
			return botErr
		}
		count, countErr := tx.CountUserMCPServers(ctx, userID)
		if countErr != nil {
			return countErr
		}
		if count >= policy.MaxPerUser {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf(httpx.LocaleText(ctx, "外部连接数量已达上限（最多 %d 个）", "External connection limit reached (maximum %d)"), policy.MaxPerUser))
		}
		var createErr error
		saved, createErr = tx.CreateMCPServer(ctx, srv)
		return createErr
	})
	mu.Unlock()
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	s.publishConnectionEvent(ctx, userID, protocol.MCPSourceKey(saved.ID), protocol.SyncOpUpsert, "mcp_bot", "", botID)
	return s.toMCPServerDTO(saved, true), nil
}

func (s *Service) UpdateBotMCPServer(ctx context.Context, userID, botID, serverID string, req protocol.UpdateMCPServerRequest) (protocol.MCPServerDTO, error) {
	policy, err := s.GetPersonalMCPPolicy(ctx)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if !policy.AllowPersonalMCP {
		return protocol.MCPServerDTO{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, httpx.LocaleText(ctx, "管理员已关闭个人远端 MCP 连接功能", "Personal remote MCP connections are disabled by the administrator"))
	}
	existing, err := s.getOwnedBotMCPServer(ctx, userID, botID, serverID)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	req.ForceReadOnly = nil // bot-exclusive MCP can never set force_read_only
	updated, err := s.applyMCPServerUpdate(ctx, existing, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	var saved store.MCPServer
	var canceledApprovals []store.ToolApproval
	if existing.IsEnabled && !updated.IsEnabled {
		sk := protocol.MCPSourceKey(serverID)
		err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
			var uErr error
			saved, uErr = tx.UpdateMCPServer(ctx, updated)
			if uErr != nil {
				return uErr
			}
			uid := userID
			rows, cancelErr := tx.CancelPendingToolApprovalsBySourceKey(ctx, &uid, sk, s.now())
			if cancelErr != nil {
				return cancelErr
			}
			canceledApprovals = rows
			return nil
		})
	} else {
		saved, err = s.store.UpdateMCPServer(ctx, updated)
	}
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if len(canceledApprovals) > 0 {
		s.broadcastCanceledApprovals(ctx, canceledApprovals)
	}
	s.publishConnectionEvent(ctx, userID, protocol.MCPSourceKey(saved.ID), protocol.SyncOpUpsert, "mcp_bot", "", botID)
	return s.toMCPServerDTO(saved, true), nil
}

func (s *Service) DeleteBotMCPServer(ctx context.Context, userID, botID, serverID string) error {
	if _, err := s.getOwnedBotMCPServer(ctx, userID, botID, serverID); err != nil {
		return err
	}
	sk := protocol.MCPSourceKey(serverID)
	var canceledApprovals []store.ToolApproval
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if delErr := tx.DeleteMCPServer(ctx, serverID); delErr != nil {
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
	s.publishConnectionEvent(ctx, userID, sk, protocol.SyncOpDelete, "mcp_bot", "", botID)
	return nil
}

func (s *Service) TestBotMCPServer(ctx context.Context, userID, botID, serverID string) (protocol.TestMCPServerResponse, error) {
	policy, err := s.GetPersonalMCPPolicy(ctx)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	if !policy.AllowPersonalMCP {
		return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, httpx.LocaleText(ctx, "管理员已关闭个人远端 MCP 连接功能", "Personal remote MCP connections are disabled by the administrator"))
	}
	existing, err := s.getOwnedBotMCPServer(ctx, userID, botID, serverID)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	resp, err := s.runMCPTestAndPersist(ctx, existing, true)
	if err == nil {
		s.publishConnectionEvent(ctx, userID, protocol.MCPSourceKey(serverID), protocol.SyncOpUpsert, "mcp_bot", "", botID)
	}
	return resp, err
}

func (s *Service) TestBotMCPServerConfig(ctx context.Context, userID, botID string, req protocol.TestMCPServerRequest) (protocol.TestMCPServerResponse, error) {
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.TestMCPServerResponse{}, err
	}
	policy, err := s.GetPersonalMCPPolicy(ctx)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	if !policy.AllowPersonalMCP {
		return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, httpx.LocaleText(ctx, "管理员已关闭个人远端 MCP 连接功能", "Personal remote MCP connections are disabled by the administrator"))
	}
	req.ForceReadOnly = false
	srv, err := s.buildEphemeralTestMCPServer(ctx, protocol.MCPScopeBot, userID, botID, req)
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

func (s *Service) buildEphemeralTestMCPServer(ctx context.Context, scope protocol.MCPScope, userID, botID string, req protocol.TestMCPServerRequest) (store.MCPServer, error) {
	transport, err := normalizeMCPTransportCtx(ctx, req.Transport)
	if err != nil {
		return store.MCPServer{}, err
	}
	endpointURL := strings.TrimSpace(req.EndpointURL)
	if _, err := ssrfguard.ValidateURL(endpointURL, s.mcpSSRFOptions(scope, req.AllowPrivateIP)); err != nil {
		return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, formatOutboundErrorCtx(ctx, err))
	}
	authType := req.AuthType
	if authType == "" {
		authType = protocol.MCPAuthNone
	}
	if !authType.IsValid() || authType == protocol.MCPAuthOAuth {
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
		if secretEnc == "" && strings.TrimSpace(req.ServerID) != "" {
			var existing store.MCPServer
			var loadErr error
			switch scope {
			case protocol.MCPScopeUser:
				existing, loadErr = s.getOwnedUserMCPServer(ctx, userID, req.ServerID)
			case protocol.MCPScopeBot:
				existing, loadErr = s.getOwnedBotMCPServer(ctx, userID, botID, req.ServerID)
			default:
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
					return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "修改服务地址后请重新输入认证凭据，禁止将已保存凭据发送至跨源地址", "Please re-enter credentials after changing the server URL; saved credentials cannot be sent to a different origin"))
				}
				if !existing.AllowPrivateIP && req.AllowPrivateIP {
					return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "开启允许内网访问后请重新输入认证凭据，禁止将已保存凭据直接复用至内网地址", "Please re-enter credentials after enabling private network access; saved credentials cannot be reused for private endpoints"))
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
	if isUserOwnedMCPScope(scope) && userID != "" {
		u := userID
		ownerPtr = &u
	}
	var botPtr *string
	if scope == protocol.MCPScopeBot && botID != "" {
		b := botID
		botPtr = &b
	}
	return store.MCPServer{
		ID:             strings.TrimSpace(req.ServerID),
		Scope:          scope,
		OwnerUserID:    ownerPtr,
		BotID:          botPtr,
		Name:           strings.TrimSpace(req.Name),
		EndpointURL:    endpointURL,
		Transport:      transport,
		AllowPrivateIP: req.AllowPrivateIP,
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

func (s *Service) buildNewMCPServer(ctx context.Context, scope protocol.MCPScope, ownerUserID *string, botID *string, req protocol.CreateMCPServerRequest) (store.MCPServer, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "name is required")
	}
	transport, err := normalizeMCPTransportCtx(ctx, req.Transport)
	if err != nil {
		return store.MCPServer{}, err
	}
	endpointURL := strings.TrimSpace(req.EndpointURL)
	if _, err := ssrfguard.ValidateURL(endpointURL, s.mcpSSRFOptions(scope, req.AllowPrivateIP)); err != nil {
		return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, formatOutboundErrorCtx(ctx, err))
	}
	authType := req.AuthType
	if authType == "" {
		authType = protocol.MCPAuthNone
	}
	if !authType.IsValid() || authType == protocol.MCPAuthOAuth {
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
		BotID:           botID,
		Name:            name,
		Description:     strings.TrimSpace(req.Description),
		EndpointURL:     endpointURL,
		Transport:       transport,
		AllowPrivateIP:  req.AllowPrivateIP,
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

func (s *Service) applyMCPServerUpdate(ctx context.Context, existing store.MCPServer, req protocol.UpdateMCPServerRequest) (store.MCPServer, error) {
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
	if req.AllowPrivateIP != nil {
		out.AllowPrivateIP = *req.AllowPrivateIP
	}
	if req.EndpointURL != nil {
		out.EndpointURL = strings.TrimSpace(*req.EndpointURL)
	}
	if req.EndpointURL != nil || req.AllowPrivateIP != nil {
		if _, err := ssrfguard.ValidateURL(out.EndpointURL, s.mcpSSRFOptions(existing.Scope, out.AllowPrivateIP)); err != nil {
			return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, formatOutboundErrorCtx(ctx, err))
		}
	}
	if req.Transport != nil {
		tr, err := normalizeMCPTransportCtx(ctx, *req.Transport)
		if err != nil {
			return store.MCPServer{}, err
		}
		out.Transport = tr
	}
	if req.AuthType != nil {
		if !req.AuthType.IsValid() || *req.AuthType == protocol.MCPAuthOAuth {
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
		endpointOriginChanged := req.EndpointURL != nil && existing.EndpointURL != "" && !sameURLOrigin(existing.EndpointURL, out.EndpointURL)
		allowPrivateIPEscalated := !existing.AllowPrivateIP && out.AllowPrivateIP
		newSecretSupplied := false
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
				newSecretSupplied = true
			} else if authTypeChanged {
				out.AuthSecretEnc = ""
			}
		} else if authTypeChanged {
			out.AuthSecretEnc = ""
		}
		if endpointOriginChanged && !newSecretSupplied && existing.AuthSecretEnc != "" && out.AuthSecretEnc == existing.AuthSecretEnc {
			return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "修改服务地址后请重新输入认证凭据，禁止将已保存凭据发送至跨源地址", "Please re-enter credentials after changing the server URL; saved credentials cannot be sent to a different origin"))
		}
		if allowPrivateIPEscalated && !newSecretSupplied && existing.AuthSecretEnc != "" && out.AuthSecretEnc == existing.AuthSecretEnc {
			return store.MCPServer{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, httpx.LocaleText(ctx, "开启允许内网访问后请重新输入认证凭据，禁止将已保存凭据直接复用至内网地址", "Please re-enter credentials after enabling private network access; saved credentials cannot be reused for private endpoints"))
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
	errFmt := func(e error) string { return formatOutboundErrorCtx(ctx, e) }
	if srv.Scope == protocol.MCPScopeGlobal {
		errFmt = func(e error) string { return formatAdminOutboundErrorCtx(ctx, e) }
	}
	client, err := s.newMCPClientForServer(srv)
	if err != nil {
		return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, errFmt(err))
	}
	tools, discErr := client.DiscoverTools(ctx)
	if discErr != nil {
		return protocol.TestMCPServerResponse{
			OK:      false,
			Message: errFmt(discErr),
		}, nil
	}
	roCount, writeCount := countMCPToolClassification(srv, tools)
	return protocol.TestMCPServerResponse{
		OK:            true,
		ToolCount:     len(tools),
		ReadOnlyCount: roCount,
		WriteCount:    writeCount,
		Message:       fmt.Sprintf(httpx.LocaleText(ctx, "已发现 %d 项工具：%d 项只读 · %d 项写操作", "Discovered %d tools: %d read-only · %d write"), len(tools), roCount, writeCount),
	}, nil
}

func (s *Service) runMCPTestAndPersist(ctx context.Context, srv store.MCPServer, includeSecretMask bool) (protocol.TestMCPServerResponse, error) {
	errFmt := func(e error) string { return formatOutboundErrorCtx(ctx, e) }
	if srv.Scope == protocol.MCPScopeGlobal {
		errFmt = func(e error) string { return formatAdminOutboundErrorCtx(ctx, e) }
	}
	client, err := s.newMCPClientForServer(srv)
	if err != nil {
		return protocol.TestMCPServerResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, errFmt(err))
	}
	tools, discErr := client.DiscoverTools(ctx)
	now := s.now()
	if discErr != nil {
		boundedErr := errFmt(discErr)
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
		Message:       fmt.Sprintf(httpx.LocaleText(ctx, "已发现 %d 项工具：%d 项只读 · %d 项写操作", "Discovered %d tools: %d read-only · %d write"), saved.ToolCount, roCount, writeCount),
		Server:        s.toMCPServerDTO(saved, includeSecretMask),
	}, nil
}

func (s *Service) toMCPServerDTO(srv store.MCPServer, includeSecretMask bool) protocol.MCPServerDTO {
	lastErr := srv.LastError
	if !includeSecretMask && srv.Scope == protocol.MCPScopeGlobal && strings.TrimSpace(lastErr) != "" {
		lastErr = "服务暂不可用，请联系管理员"
	}
	dto := protocol.MCPServerDTO{
		ID:             srv.ID,
		Scope:          srv.Scope,
		BotID:          srv.BotID,
		Name:           srv.Name,
		Description:    srv.Description,
		EndpointURL:    srv.EndpointURL,
		Transport:      srv.Transport,
		AllowPrivateIP: srv.AllowPrivateIP,
		AuthType:       srv.AuthType,
		AuthHeaderName: srv.AuthHeaderName,
		HasAuthSecret:  srv.AuthSecretEnc != "",
		ForceReadOnly:  srv.ForceReadOnly,
		IsEnabled:      srv.IsEnabled,
		ToolCount:      srv.ToolCount,
		LastSyncedAt:   srv.LastSyncedAt,
		LastError:      lastErr,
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

// --- Per-Bot Connector Overrides (V2.16: global connectors always enabled on all bots) ---

func (s *Service) ListBotConnectors(ctx context.Context, userID, botID string) (protocol.BotConnectorsResponse, error) {
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.BotConnectorsResponse{}, err
	}

	items := make([]protocol.BotConnectorItemDTO, 0)

	// 1. Connected dynamic OAuth connector apps (only enabled apps).
	apps, err := s.store.ListOAuthConnectorApps(ctx, true)
	if err != nil {
		return protocol.BotConnectorsResponse{}, err
	}
	conns, err := s.store.ListUserOAuthConnections(ctx, userID)
	if err != nil {
		return protocol.BotConnectorsResponse{}, err
	}
	connByApp := make(map[string]store.UserOAuthConnection, len(conns))
	for _, c := range conns {
		if c.Status == protocol.OAuthStatusConnected {
			connByApp[c.AppID] = c
		}
	}
	for _, app := range apps {
		if c, ok := connByApp[app.ID]; ok {
			sk := protocol.OAuthAppSourceKey(app.ID)
			iconUpdatedAt := cloneUTCTimePtr(app.IconUpdatedAt)
			items = append(items, protocol.BotConnectorItemDTO{
				SourceKey:      sk,
				Kind:           protocol.BotConnectorKindOAuth,
				DisplayName:    app.Name,
				Description:    app.Description,
				Icon:           protocol.NormalizeSceneIcon(app.Icon),
				Color:          protocol.NormalizeBotAvatarColor(app.Color),
				IconURL:        protocol.OAuthAppIconURL(app.ID, iconUpdatedAt),
				IconUpdatedAt:  iconUpdatedAt,
				AccountLabel:   c.AccountLabel,
				AllowPrivateIP: app.AllowPrivateIP,
				IsEnabled:      true,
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
			SourceKey:      sk,
			Kind:           protocol.BotConnectorKindMCPGlobal,
			DisplayName:    srv.Name,
			Description:    srv.Description,
			AllowPrivateIP: srv.AllowPrivateIP,
			IsEnabled:      true,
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
				SourceKey:      sk,
				Kind:           protocol.BotConnectorKindMCPUser,
				DisplayName:    srv.Name,
				Description:    srv.Description,
				AllowPrivateIP: srv.AllowPrivateIP,
				IsEnabled:      true,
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
		appID := strings.TrimSpace(strings.TrimPrefix(sourceKey, "oauth:"))
		if appID == "" {
			return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid oauth source_key")
		}
		app, aErr := s.store.GetOAuthConnectorAppByID(ctx, appID)
		if aErr != nil {
			if errors.Is(aErr, store.ErrNotFound) {
				return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, httpx.LocaleText(ctx, "连接器应用不存在", "Connector app not found"))
			}
			return protocol.BotConnectorsResponse{}, aErr
		}
		if !app.IsEnabled {
			return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, httpx.LocaleText(ctx, "连接器应用未启用", "Connector app is disabled"))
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
				return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, httpx.LocaleText(ctx, "管理员已关闭个人远端 MCP 连接功能", "Personal remote MCP connections are disabled by the administrator"))
			}
		default:
			return protocol.BotConnectorsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "mcp server not found")
		}
	}

	// V2.16: Global connectors are always enabled on all bots; keep endpoint no-op for rolling-upgrade compatibility.
	_ = isEnabled
	return s.ListBotConnectors(ctx, userID, botID)
}

func (s *Service) publishConnectionEvent(ctx context.Context, userID, sourceKey string, op protocol.SyncOp, kind, status string, botID ...string) {
	data := protocol.ConnectionUpdatedEventData{
		Kind:      kind,
		SourceKey: sourceKey,
		Status:    status,
	}
	if len(botID) > 0 && strings.TrimSpace(botID[0]) != "" {
		data.BotID = strings.TrimSpace(botID[0])
	}
	if strings.HasPrefix(sourceKey, "oauth:") {
		data.AppID = strings.TrimPrefix(sourceKey, "oauth:")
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
