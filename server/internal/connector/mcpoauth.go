package connector

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/mcpclient"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	oauthDiscoveryProbeTimeout = 8 * time.Second
	oauthDCRDistLockTTL        = 20 * time.Second
	msgMCPNoOAuthRequired        = "该 MCP 地址未要求 OAuth 授权，请改为添加到共享 MCP 或个人 MCP"
	msgMCPNoOAuthRequiredEn      = "This MCP endpoint does not require OAuth; please add it as a shared or personal MCP server instead"
	msgOAuthDiscoverFailed       = "无法自动发现授权配置，请改用「手动配置」"
	msgOAuthDiscoverFailedEn     = "Unable to auto-discover OAuth configuration; please switch to Manual mode"
	msgOAuthManualClientNeeded   = "已自动发现授权服务，但该服务要求填写预先申请的 Client ID"
	msgOAuthManualClientNeededEn = "OAuth endpoints discovered, but this provider requires a pre-registered Client ID"
)

var (
	errMCPNoOAuthRequired = errors.New(msgMCPNoOAuthRequired)
	errOAuthDiscoverFail  = errors.New(msgOAuthDiscoverFailed)
)

type oauthDiscoveryResult struct {
	ResourceURL          string
	AuthorizationServer  string
	AuthEndpoint         string
	TokenEndpoint        string
	RegistrationEndpoint string
	Scopes               []string
	AuthMethods          []string
}

type oauthTokenResponse struct {
	AccessToken  string
	RefreshToken string
	TokenType    string
	ExpiresIn    int64
	Scopes       []string
	IDToken      string
}

type oauthTokenError struct {
	StatusCode int
	OAuthError string
	Permanent  bool
	Detail     string
}

func (e *oauthTokenError) Error() string {
	if e.OAuthError != "" {
		return fmt.Sprintf("oauth token endpoint error (%d): %s", e.StatusCode, e.OAuthError)
	}
	if e.Detail != "" {
		return e.Detail
	}
	return fmt.Sprintf("oauth token endpoint returned status %d", e.StatusCode)
}

func (s *Service) appSSRFOptions(allowPrivateIP bool) ssrfguard.Options {
	opts := ssrfguard.Options{
		AllowPrivate:        allowPrivateIP,
		AllowHTTPForPrivate: allowPrivateIP,
		AllowInsecureHTTP:   false,
		DisableProxy:        allowPrivateIP,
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
			opts.AllowPrivate = true
			opts.AllowHTTPForPrivate = true
			opts.DisableProxy = true
		}
	}
	return opts
}

func (s *Service) newHTTPClientForApp(allowPrivateIP bool) *http.Client {
	if s.oauthHTTP != nil {
		return s.oauthHTTP
	}
	if s.mcpSafetyOverride != nil && s.mcpSafetyOverride.HTTPClient != nil {
		return s.mcpSafetyOverride.HTTPClient
	}
	if s.mcpSafetyOverride == nil {
		if allowPrivateIP && s.safeClientPrivate != nil {
			return s.safeClientPrivate
		}
		if !allowPrivateIP && s.safeClientPublic != nil {
			return s.safeClientPublic
		}
	}
	return ssrfguard.NewSafeHTTPClient(s.appSSRFOptions(allowPrivateIP))
}

func (s *Service) doValidatedAppRequest(req *http.Request, allowPrivateIP bool) (*http.Response, error) {
	opts := s.appSSRFOptions(allowPrivateIP)
	if _, err := ssrfguard.ValidateURL(req.URL.String(), opts); err != nil {
		return nil, err
	}
	// If tests injected a custom http.Client that bypasses ssrfguard's DialContext,
	// still enforce Resolver checks when configured.
	if (s.oauthHTTP != nil || (s.mcpSafetyOverride != nil && s.mcpSafetyOverride.HTTPClient != nil)) && opts.Resolver != nil {
		if _, err := ssrfguard.ResolveAndCheckHostForScheme(req.Context(), req.URL.Hostname(), req.URL.Scheme, opts); err != nil {
			return nil, err
		}
	}
	return s.newHTTPClientForApp(allowPrivateIP).Do(req)
}

func canonicalResourceURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	u.Fragment = ""
	return u.String(), nil
}

func originOfURL(u *url.URL) string {
	return u.Scheme + "://" + u.Host
}

// normalizeOAuthIssuer canonicalizes an OAuth 2.1 / OIDC issuer identifier (RFC 8414 §3.3 / RFC 9207)
// by lowercasing scheme & host and trimming any trailing slash on the path.
func normalizeOAuthIssuer(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(u.Scheme) == "" || strings.TrimSpace(u.Hostname()) == "" {
		return "", false
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := strings.ToLower(strings.TrimSpace(u.Host))
	path := strings.TrimRight(u.Path, "/")
	return scheme + "://" + host + path, true
}

// resourceAllowed validates RFC 9728 Protected Resource Metadata `resource` against the target MCP URL
// to prevent phishing/mix-up redirection of access tokens to an unrelated audience.
func resourceAllowed(prmResource, mcpRawURL string) bool {
	prmResource = strings.TrimSpace(prmResource)
	if prmResource == "" {
		return true
	}
	ru, err1 := url.Parse(prmResource)
	mu, err2 := url.Parse(strings.TrimSpace(mcpRawURL))
	if err1 != nil || err2 != nil {
		return false
	}
	if !sameURLOrigin(prmResource, mcpRawURL) {
		return false
	}
	rPath := strings.TrimRight(ru.Path, "/")
	mPath := strings.TrimRight(mu.Path, "/")
	if rPath == "" {
		return true
	}
	if mPath == rPath {
		return true
	}
	return strings.HasPrefix(mPath, rPath+"/")
}

func (s *Service) discoverOAuthMetadata(ctx context.Context, mcpRawURL string, allowPrivateIP bool) (oauthDiscoveryResult, error) {
	opts := s.appSSRFOptions(allowPrivateIP)
	mcpURL, err := ssrfguard.ValidateURL(mcpRawURL, opts)
	if err != nil {
		return oauthDiscoveryResult{}, err
	}
	canonicalMCP, err := canonicalResourceURL(mcpRawURL)
	if err != nil {
		return oauthDiscoveryResult{}, err
	}

	// Step 1: Probe MCP endpoint with unauthenticated Streamable HTTP initialize POST.
	probeCtx, cancelProbe := context.WithTimeout(ctx, oauthDiscoveryProbeTimeout)
	defer cancelProbe()

	initPayload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": mcpclient.MCPProtocolVersion,
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "fairy-server", "version": "2.6.0"},
		},
	})
	probeReq, err := http.NewRequestWithContext(probeCtx, http.MethodPost, canonicalMCP, bytes.NewReader(initPayload))
	if err != nil {
		return oauthDiscoveryResult{}, err
	}
	probeReq.Header.Set("Content-Type", "application/json")
	probeReq.Header.Set("Accept", "application/json, text/event-stream")
	probeReq.Header.Set("MCP-Protocol-Version", mcpclient.MCPProtocolVersion)

	var (
		wwwPRMURL string
		wwwScope  string
	)
	probeResp, probeErr := s.doValidatedAppRequest(probeReq, allowPrivateIP)
	if probeErr != nil {
		if errors.Is(probeErr, ssrfguard.ErrSSRFBlocked) || errors.Is(probeErr, ssrfguard.ErrRedirectDisallowed) {
			return oauthDiscoveryResult{}, probeErr
		}
		// Transient probe failure shouldn't block well-known discovery attempts unless well-known also fails.
	} else {
		defer probeResp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(probeResp.Body, 4096))
		if probeResp.StatusCode >= 200 && probeResp.StatusCode < 300 {
			return oauthDiscoveryResult{}, errMCPNoOAuthRequired
		}
		if probeResp.StatusCode == http.StatusUnauthorized {
			wwwPRMURL, wwwScope, _, _ = mcpclient.ParseWWWAuthenticate(probeResp.Header.Values("WWW-Authenticate"))
		}
	}

	// Step 2: Fetch RFC 9728 Protected Resource Metadata (PRM).
	var prmCandidates []string
	if wwwPRMURL != "" {
		if _, vErr := ssrfguard.ValidateURL(wwwPRMURL, opts); vErr != nil {
			return oauthDiscoveryResult{}, vErr
		}
		prmCandidates = []string{wwwPRMURL}
	} else {
		origin := originOfURL(mcpURL)
		if mcpURL.Path != "" && mcpURL.Path != "/" {
			p := origin + "/.well-known/oauth-protected-resource" + mcpURL.Path
			if mcpURL.RawQuery != "" {
				p += "?" + mcpURL.RawQuery
			}
			prmCandidates = append(prmCandidates, p)
		}
		prmCandidates = append(prmCandidates, origin+"/.well-known/oauth-protected-resource")
	}

	type prmDocument struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	var (
		prmDoc    *prmDocument
		prmSSRF   error
	)
	for _, cand := range prmCandidates {
		raw, status, fetchErr := s.fetchWellKnownJSON(ctx, cand, allowPrivateIP)
		if fetchErr != nil {
			if errors.Is(fetchErr, ssrfguard.ErrSSRFBlocked) || errors.Is(fetchErr, ssrfguard.ErrRedirectDisallowed) {
				prmSSRF = fetchErr
				break
			}
			continue
		}
		if status < 200 || status >= 300 {
			continue
		}
		var doc prmDocument
		if json.Unmarshal(raw, &doc) == nil {
			if !resourceAllowed(doc.Resource, canonicalMCP) {
				return oauthDiscoveryResult{}, fmt.Errorf("%w: protected resource metadata mismatch", ssrfguard.ErrSSRFBlocked)
			}
			prmDoc = &doc
			break
		}
	}
	if prmSSRF != nil {
		return oauthDiscoveryResult{}, prmSSRF
	}

	// Determine Authorization Server base URL (fallback to MCP origin per MCP OAuth 2.1 spec if PRM 404).
	asBaseURL := originOfURL(mcpURL)
	resourceURL := canonicalMCP
	var prmScopes []string
	if prmDoc != nil {
		if strings.TrimSpace(prmDoc.Resource) != "" {
			resourceURL = strings.TrimSpace(prmDoc.Resource)
		}
		for _, srv := range prmDoc.AuthorizationServers {
			if trimmed := strings.TrimSpace(srv); trimmed != "" {
				asBaseURL = trimmed
				break
			}
		}
		prmScopes = cleanScopes(prmDoc.ScopesSupported)
	}

	asURL, err := ssrfguard.ValidateURL(asBaseURL, opts)
	if err != nil {
		return oauthDiscoveryResult{}, err
	}
	normASBase, okAS := normalizeOAuthIssuer(asBaseURL)
	if !okAS {
		return oauthDiscoveryResult{}, errOAuthDiscoverFail
	}

	// Step 3: Fetch RFC 8414 / OIDC Authorization Server Metadata.
	asOrigin := originOfURL(asURL)
	asPath := strings.TrimRight(asURL.Path, "/")
	var asCandidates []string
	if asPath != "" && asPath != "/" {
		asCandidates = []string{
			asOrigin + "/.well-known/oauth-authorization-server" + asPath,
			asOrigin + "/.well-known/openid-configuration" + asPath,
			asOrigin + asPath + "/.well-known/openid-configuration",
		}
	} else {
		asCandidates = []string{
			asOrigin + "/.well-known/oauth-authorization-server",
			asOrigin + "/.well-known/openid-configuration",
		}
	}

	type asMetadataDoc struct {
		Issuer                        string   `json:"issuer"`
		AuthorizationEndpoint         string   `json:"authorization_endpoint"`
		TokenEndpoint                 string   `json:"token_endpoint"`
		RegistrationEndpoint          string   `json:"registration_endpoint"`
		ScopesSupported               []string `json:"scopes_supported"`
		ResponseTypesSupported        []string `json:"response_types_supported"`
		CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported"`
		TokenEndpointAuthMethods      []string `json:"token_endpoint_auth_methods_supported"`
	}
	var (
		asDoc          *asMetadataDoc
		verifiedIssuer string
		asSSRF         error
	)
	for _, cand := range asCandidates {
		raw, status, fetchErr := s.fetchWellKnownJSON(ctx, cand, allowPrivateIP)
		if fetchErr != nil {
			if errors.Is(fetchErr, ssrfguard.ErrSSRFBlocked) || errors.Is(fetchErr, ssrfguard.ErrRedirectDisallowed) {
				asSSRF = fetchErr
				break
			}
			continue
		}
		if status < 200 || status >= 300 {
			continue
		}
		var doc asMetadataDoc
		if json.Unmarshal(raw, &doc) == nil && strings.TrimSpace(doc.AuthorizationEndpoint) != "" && strings.TrimSpace(doc.TokenEndpoint) != "" {
			// RFC 8414 §3.3: authorization server metadata `issuer` MUST strictly match the expected AS URL.
			normDocIssuer, okDoc := normalizeOAuthIssuer(doc.Issuer)
			if !okDoc || normDocIssuer != normASBase {
				return oauthDiscoveryResult{}, fmt.Errorf("%w: authorization server issuer mismatch", ssrfguard.ErrSSRFBlocked)
			}
			verifiedIssuer = normDocIssuer
			asDoc = &doc
			break
		}
	}
	if asSSRF != nil {
		return oauthDiscoveryResult{}, asSSRF
	}
	if asDoc == nil {
		return oauthDiscoveryResult{}, errOAuthDiscoverFail
	}

	// Protocol compliance checks (OAuth 2.1: authorization_code + PKCE S256).
	if len(asDoc.ResponseTypesSupported) > 0 && !containsStringIgnoreCase(asDoc.ResponseTypesSupported, "code") {
		return oauthDiscoveryResult{}, errOAuthDiscoverFail
	}
	if len(asDoc.CodeChallengeMethodsSupported) > 0 && !containsStringIgnoreCase(asDoc.CodeChallengeMethodsSupported, "S256") {
		return oauthDiscoveryResult{}, errOAuthDiscoverFail
	}

	// Validate all discovered endpoints against ssrfguard before accepting or persisting.
	authEP := strings.TrimSpace(asDoc.AuthorizationEndpoint)
	tokenEP := strings.TrimSpace(asDoc.TokenEndpoint)
	regEP := strings.TrimSpace(asDoc.RegistrationEndpoint)
	if _, err := ssrfguard.ValidateURL(authEP, opts); err != nil {
		return oauthDiscoveryResult{}, err
	}
	if _, err := ssrfguard.ValidateURL(tokenEP, opts); err != nil {
		return oauthDiscoveryResult{}, err
	}
	if regEP != "" {
		if _, err := ssrfguard.ValidateURL(regEP, opts); err != nil {
			return oauthDiscoveryResult{}, err
		}
	}

	// Scopes priority: WWW-Authenticate scope > PRM scopes_supported > AS scopes_supported (capped, never blindly adding offline_access).
	scopes := splitScopesString(wwwScope)
	if len(scopes) == 0 && len(prmScopes) > 0 {
		scopes = prmScopes
	}
	if len(scopes) == 0 && len(asDoc.ScopesSupported) > 0 {
		scopes = cleanScopes(asDoc.ScopesSupported)
	}
	if len(scopes) > 16 {
		scopes = scopes[:16]
	}

	return oauthDiscoveryResult{
		ResourceURL:          resourceURL,
		AuthorizationServer:  verifiedIssuer,
		AuthEndpoint:         authEP,
		TokenEndpoint:        tokenEP,
		RegistrationEndpoint: regEP,
		Scopes:               scopes,
		AuthMethods:          cleanScopes(asDoc.TokenEndpointAuthMethods),
	}, nil
}

func (s *Service) fetchWellKnownJSON(ctx context.Context, rawURL string, allowPrivateIP bool) ([]byte, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, oauthDiscoveryProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("MCP-Protocol-Version", mcpclient.MCPProtocolVersion)

	resp, err := s.doValidatedAppRequest(req, allowPrivateIP)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, resp.StatusCode, fmt.Errorf("%w: status %d", ssrfguard.ErrRedirectDisallowed, resp.StatusCode)
	}
	body, err := ssrfguard.ReadLimitedBody(resp.Body, ssrfguard.DefaultMaxResponseBytes)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

func selectClientAuthMethod(supported []string, preferred string, hasSecret bool) string {
	if !hasSecret {
		return "none"
	}
	if p := strings.ToLower(strings.TrimSpace(preferred)); p == "client_secret_basic" || p == "client_secret_post" || p == "none" {
		if p == "none" {
			return "client_secret_post"
		}
		return p
	}
	if len(supported) > 0 {
		if containsStringIgnoreCase(supported, "client_secret_basic") {
			return "client_secret_basic"
		}
		if containsStringIgnoreCase(supported, "client_secret_post") {
			return "client_secret_post"
		}
	}
	return "client_secret_post"
}

func selectDCRRequestedAuthMethod(supported []string) string {
	if len(supported) == 0 {
		return "client_secret_post"
	}
	if containsStringIgnoreCase(supported, "client_secret_post") {
		return "client_secret_post"
	}
	if containsStringIgnoreCase(supported, "client_secret_basic") {
		return "client_secret_basic"
	}
	if containsStringIgnoreCase(supported, "none") {
		return "none"
	}
	return "client_secret_post"
}

func (s *Service) appDCRMutex(appID string) *sync.Mutex {
	return &s.dcrLocks[shardIndex(appID, uint32(len(s.dcrLocks)))]
}

func (s *Service) acquireAppDCRDistLock(ctx context.Context, appID string) (func(), error) {
	if s.cache == nil {
		return func() {}, nil
	}
	lockKey := "fairy:oauth:dcr:" + appID
	token := uuid.NewString()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ok, err := s.cache.AcquireLock(ctx, lockKey, token, oauthDCRDistLockTTL)
		if err != nil {
			return func() {}, nil
		}
		if ok {
			return func() {
				_ = s.cache.ReleaseLock(context.Background(), lockKey, token)
			}, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("获取客户端注册锁超时，请稍后重试")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}
}

// registerDCRClient executes RFC 7591 Dynamic Client Registration for an app under single-flight locks.
func (s *Service) registerDCRClient(ctx context.Context, app store.OAuthConnectorApp, regEndpoint string, authMethods []string, redirectURI string) (store.OAuthConnectorApp, error) {
	manualClientMsg := httpx.LocaleText(ctx, msgOAuthManualClientNeeded, msgOAuthManualClientNeededEn)
	if strings.TrimSpace(regEndpoint) == "" {
		return app, httpx.NewError(http.StatusBadRequest, protocol.ErrOAuthConfigRequired, manualClientMsg)
	}
	mu := s.appDCRMutex(app.ID)
	mu.Lock()
	defer mu.Unlock()

	releaseDist, lockErr := s.acquireAppDCRDistLock(ctx, app.ID)
	if lockErr != nil {
		return app, lockErr
	}
	defer releaseDist()

	// Double-check after acquiring lock in case another goroutine/replica already registered.
	fresh, err := s.store.GetOAuthConnectorAppByID(ctx, app.ID)
	if err == nil && s.isDCRCacheValid(fresh, redirectURI, s.now()) {
		return fresh, nil
	}

	opts := s.appSSRFOptions(app.AllowPrivateIP)
	if _, err := ssrfguard.ValidateURL(regEndpoint, opts); err != nil {
		return app, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, formatOutboundErrorCtx(ctx, err))
	}

	reqBody, _ := json.Marshal(map[string]any{
		"client_name":                "Fairy",
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": selectDCRRequestedAuthMethod(authMethods),
	})
	reqCtx, cancel := context.WithTimeout(ctx, oauthDiscoveryProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, regEndpoint, bytes.NewReader(reqBody))
	if err != nil {
		return app, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := s.doValidatedAppRequest(req, app.AllowPrivateIP)
	if err != nil {
		if msg := ssrfguard.UserMessageForLocale(err, httpx.LocaleFromContext(ctx)); msg != "" {
			return app, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, msg)
		}
		return app, httpx.NewError(http.StatusBadRequest, protocol.ErrOAuthConfigRequired, manualClientMsg)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return app, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, ssrfguard.UserMessageForLocale(ssrfguard.ErrRedirectDisallowed, httpx.LocaleFromContext(ctx)))
	}
	raw, err := ssrfguard.ReadLimitedBody(resp.Body, ssrfguard.DefaultMaxResponseBytes)
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return app, httpx.NewError(http.StatusBadRequest, protocol.ErrOAuthConfigRequired, manualClientMsg)
	}

	var parsed struct {
		ClientID                string `json:"client_id"`
		ClientSecret            string `json:"client_secret"`
		ClientSecretExpiresAt   int64  `json:"client_secret_expires_at"`
		TokenEndpointAuthMethod string `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || strings.TrimSpace(parsed.ClientID) == "" {
		return app, httpx.NewError(http.StatusBadRequest, protocol.ErrOAuthConfigRequired, manualClientMsg)
	}

	secretPlain := strings.TrimSpace(parsed.ClientSecret)
	var secretEnc string
	if secretPlain != "" {
		enc, encErr := config.EncryptSecret(s.secretKey, secretPlain)
		if encErr != nil {
			return app, encErr
		}
		secretEnc = enc
	}
	now := s.now()
	var secretExp *time.Time
	if parsed.ClientSecretExpiresAt > 0 {
		t := time.Unix(parsed.ClientSecretExpiresAt, 0).UTC()
		secretExp = &t
	}
	authMethod := selectClientAuthMethod(authMethods, parsed.TokenEndpointAuthMethod, secretPlain != "")

	updated, err := s.store.UpdateOAuthConnectorAppDCR(ctx, app.ID, store.OAuthConnectorAppDCR{
		DCRClientID:         strings.TrimSpace(parsed.ClientID),
		DCRClientSecretEnc:  secretEnc,
		DCRClientAuthMethod: authMethod,
		DCRRedirectURI:      redirectURI,
		DCRRegisteredAt:     &now,
		DCRSecretExpiresAt:  secretExp,
	})
	if err != nil {
		return app, err
	}
	return updated, nil
}

func (s *Service) isDCRCacheValid(app store.OAuthConnectorApp, redirectURI string, now time.Time) bool {
	if strings.TrimSpace(app.DCRClientID) == "" {
		return false
	}
	if strings.TrimSpace(app.DCRRedirectURI) != "" && app.DCRRedirectURI != redirectURI {
		return false
	}
	if app.DCRSecretExpiresAt != nil && !app.DCRSecretExpiresAt.After(now.Add(tokenRefreshEarlyWindow)) {
		return false
	}
	return true
}

func (s *Service) exchangeOAuth21Code(
	ctx context.Context,
	allowPrivateIP bool,
	tokenEndpoint string,
	clientID string,
	clientSecret string,
	authMethod string,
	redirectURI string,
	code string,
	verifier string,
	resourceURL string,
) (oauthTokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	if verifier != "" {
		form.Set("code_verifier", verifier)
	}
	if strings.TrimSpace(resourceURL) != "" {
		form.Set("resource", strings.TrimSpace(resourceURL))
	}
	return s.postOAuth21TokenEndpoint(ctx, allowPrivateIP, tokenEndpoint, clientID, clientSecret, authMethod, form)
}

func (s *Service) refreshOAuth21Token(
	ctx context.Context,
	allowPrivateIP bool,
	tokenEndpoint string,
	clientID string,
	clientSecret string,
	authMethod string,
	refreshToken string,
	resourceURL string,
) (oauthTokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	if strings.TrimSpace(resourceURL) != "" {
		form.Set("resource", strings.TrimSpace(resourceURL))
	}
	return s.postOAuth21TokenEndpoint(ctx, allowPrivateIP, tokenEndpoint, clientID, clientSecret, authMethod, form)
}

func (s *Service) postOAuth21TokenEndpoint(
	ctx context.Context,
	allowPrivateIP bool,
	tokenEndpoint string,
	clientID string,
	clientSecret string,
	authMethod string,
	form url.Values,
) (oauthTokenResponse, error) {
	opts := s.appSSRFOptions(allowPrivateIP)
	if _, err := ssrfguard.ValidateURL(tokenEndpoint, opts); err != nil {
		return oauthTokenResponse{}, err
	}

	effMethod := selectClientAuthMethod(nil, authMethod, strings.TrimSpace(clientSecret) != "")
	switch effMethod {
	case "client_secret_basic":
		// Credentials sent via HTTP Basic header below.
	case "client_secret_post":
		form.Set("client_id", clientID)
		form.Set("client_secret", clientSecret)
	default: // "none"
		form.Set("client_id", clientID)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return oauthTokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if effMethod == "client_secret_basic" {
		req.SetBasicAuth(clientID, clientSecret)
	}

	resp, err := s.doValidatedAppRequest(req, allowPrivateIP)
	if err != nil {
		return oauthTokenResponse{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return oauthTokenResponse{}, fmt.Errorf("%w: status %d", ssrfguard.ErrRedirectDisallowed, resp.StatusCode)
	}
	raw, err := ssrfguard.ReadLimitedBody(resp.Body, ssrfguard.DefaultMaxResponseBytes)
	if err != nil {
		return oauthTokenResponse{}, err
	}

	var parsed struct {
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		TokenType        string `json:"token_type"`
		ExpiresIn        int64  `json:"expires_in"`
		Scope            string `json:"scope"`
		IDToken          string `json:"id_token"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &parsed)
	oauthErrCode := strings.ToLower(strings.TrimSpace(parsed.Error))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 || oauthErrCode != "" || strings.TrimSpace(parsed.AccessToken) == "" {
		permanent := false
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
			switch oauthErrCode {
			case "invalid_grant", "invalid_client", "unauthorized_client":
				permanent = true
			case "":
				if resp.StatusCode == http.StatusUnauthorized {
					permanent = true
				}
			}
		}
		return oauthTokenResponse{}, &oauthTokenError{
			StatusCode: resp.StatusCode,
			OAuthError: oauthErrCode,
			Permanent:  permanent,
			Detail:     fmt.Sprintf("oauth token exchange failed with status %d", resp.StatusCode),
		}
	}

	tokenType := strings.TrimSpace(parsed.TokenType)
	if tokenType == "" {
		tokenType = "Bearer"
	}
	return oauthTokenResponse{
		AccessToken:  strings.TrimSpace(parsed.AccessToken),
		RefreshToken: strings.TrimSpace(parsed.RefreshToken),
		TokenType:    tokenType,
		ExpiresIn:    parsed.ExpiresIn,
		Scopes:       splitScopesString(parsed.Scope),
		IDToken:      strings.TrimSpace(parsed.IDToken),
	}, nil
}

// extractAccountLabelFromToken performs a non-verifying, display-only JWT payload read from
// id_token (preferred) or access_token to extract email > preferred_username > name.
// Returns "" for opaque tokens so the UI falls back to "已连接".
func extractAccountLabelFromToken(idToken, accessToken string) string {
	for _, tok := range []string{idToken, accessToken} {
		if label := extractLabelFromJWT(tok); label != "" {
			return label
		}
	}
	return ""
}

func extractLabelFromJWT(tok string) string {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return ""
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 || parts[1] == "" {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Email             string `json:"email"`
		PreferredUsername string `json:"preferred_username"`
		Name              string `json:"name"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	for _, cand := range []string{claims.Email, claims.PreferredUsername, claims.Name} {
		if clean := sanitizeBoundedError(cand, 80); clean != "" {
			return clean
		}
	}
	return ""
}

func containsStringIgnoreCase(items []string, target string) bool {
	for _, it := range items {
		if strings.EqualFold(strings.TrimSpace(it), target) {
			return true
		}
	}
	return false
}

func cleanScopes(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func splitScopesString(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return cleanScopes(strings.FieldsFunc(raw, func(r rune) bool {
		return r == ' ' || r == ',' || r == '\t' || r == '\n'
	}))
}
