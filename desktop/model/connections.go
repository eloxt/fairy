package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/eloxt/fairy/shared/protocol"
)

// ApprovalConflictError carries the server's latest ToolApprovalDTO on 409 ERR_CONFLICT
// (e.g., already decided on another device, already executing, or expired).
type ApprovalConflictError struct {
	Latest  protocol.ToolApprovalDTO
	Message string
}

func (e *ApprovalConflictError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Message) != "" {
		return e.Message
	}
	return fmt.Sprintf("approval conflict (status=%s)", e.Latest.Status)
}

var (
	prefixIPv4Unspecified  = netip.MustParsePrefix("0.0.0.0/8")
	prefixAlibabaMetadata  = netip.MustParsePrefix("100.100.100.200/32")
	prefixAWSIMDSv2IPv6    = netip.MustParsePrefix("fd00:ec2::254/128")
	prefixIPv4ReservedHigh = netip.MustParsePrefix("240.0.0.0/4")
	prefixIPv4CGNAT        = netip.MustParsePrefix("100.64.0.0/10")
	prefixIPv4Compatible   = netip.MustParsePrefix("::/96")
	addrIPv6Loopback       = netip.MustParseAddr("::1")
	prefixNAT64WellKnown   = netip.MustParsePrefix("64:ff9b::/96")
	prefixNAT64LocalUse    = netip.MustParsePrefix("64:ff9b:1::/48")
	prefix6to4             = netip.MustParsePrefix("2002::/16")
	prefixTeredo           = netip.MustParsePrefix("2001::/32")
	prefixDiscardOnly      = netip.MustParsePrefix("100::/64")

	// 22 high-risk infrastructure ports permanently blocked regardless of allowPrivateIP (aligned with server ssrfguard).
	sensitiveBlockedPorts = map[int]struct{}{
		22: {}, 23: {}, 25: {}, 53: {}, 110: {}, 135: {}, 139: {}, 143: {}, 445: {},
		1433: {}, 1521: {}, 2375: {}, 2376: {}, 2379: {}, 3306: {}, 3389: {}, 5432: {}, 6379: {},
		9200: {}, 9300: {}, 11211: {}, 27017: {},
	}
)

// sanitizeRawURLInput rejects any ASCII control characters (r < 0x20 || r == 0x7f) or non-ASCII
// leading/trailing whitespace BEFORE trimming, then trims surrounding ASCII spaces and rejects
// any embedded whitespace inside the URL.
func sanitizeRawURLInput(rawURL string) (string, error) {
	for _, r := range rawURL {
		if r < 0x20 || r == 0x7f {
			return "", errors.New(T("conn.url_ctrl_char"))
		}
		if unicode.IsSpace(r) && r != ' ' {
			return "", errors.New(T("conn.url_bad_space"))
		}
	}
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", nil
	}
	for _, r := range trimmed {
		if unicode.IsSpace(r) {
			return "", errors.New(T("conn.url_no_space"))
		}
	}
	return trimmed, nil
}

func isNumericIPv4Label(part string) bool {
	if part == "" {
		return false
	}
	if strings.HasPrefix(part, "0x") || strings.HasPrefix(part, "0X") {
		if len(part) <= 2 {
			return false
		}
		for i := 2; i < len(part); i++ {
			c := part[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(part); i++ {
		if part[i] < '0' || part[i] > '9' {
			return false
		}
	}
	return true
}

// isNonCanonicalIPv4Host statically rejects BSD/inet_aton non-canonical IPv4 hostnames
// (decimal integers like 2852039166, hex like 0xa9fea9fe, octal like 0251.0376.0251.0376,
// or compressed dotted forms like 169.254.43518 / 127.1), aligned with server ssrfguard.
func isNonCanonicalIPv4Host(lower string) bool {
	parts := strings.Split(lower, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return false
	}
	for _, p := range parts {
		if !isNumericIPv4Label(p) {
			return false
		}
	}
	if len(parts) != 4 {
		return true
	}
	for _, p := range parts {
		if strings.HasPrefix(p, "0x") || strings.HasPrefix(p, "0X") {
			return true
		}
		if len(p) > 1 && p[0] == '0' {
			return true
		}
	}
	_, err := netip.ParseAddr(lower)
	return err != nil
}

// validateURLPort enforces port rules aligned with server ssrfguard:
//   - Port must be in 1..65535.
//   - All 22 high-risk infrastructure ports are permanently blocked regardless of allowPrivateIP.
//   - Port 443 is always allowed; port 80 is allowed when allowPrivateIP (or allowPort80) is true.
//   - Other privileged ports (<1024) are always blocked.
func validateURLPort(u *url.URL, allowPrivateIP, allowPort80 bool) error {
	rawPort := strings.TrimSpace(u.Port())
	if rawPort == "" {
		return nil
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 {
		return errors.New(T("conn.url_invalid_port"))
	}
	if _, blocked := sensitiveBlockedPorts[port]; blocked {
		return errors.New(T("conn.url_blocked"))
	}
	if port == 443 {
		return nil
	}
	if port == 80 && strings.EqualFold(u.Scheme, "http") && (allowPrivateIP || allowPort80) {
		return nil
	}
	if port < 1024 {
		return errors.New(T("conn.url_blocked"))
	}
	return nil
}

func normalizeURLHost(host string) string {
	h := strings.TrimSpace(host)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	return h
}

func isAlwaysBlockedHostname(host string) bool {
	h := normalizeURLHost(host)
	if h == "" {
		return true
	}
	switch h {
	case "metadata.google.internal",
		"metadata.goog",
		"metadata.aws.internal",
		"instance-data",
		"instance-data.ec2.internal",
		"metadata.azure.internal",
		"metadata.tencentyun.com",
		"metadata.aliyun.com",
		"metadata.oraclecloud.com":
		return true
	}
	if strings.HasSuffix(h, ".metadata.google.internal") || strings.HasSuffix(h, ".metadata.goog") {
		return true
	}
	return isNonCanonicalIPv4Host(h)
}

func isAlwaysBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() {
		return true
	}
	if addr.Is4() {
		return prefixIPv4Unspecified.Contains(addr) ||
			prefixAlibabaMetadata.Contains(addr) ||
			prefixIPv4ReservedHigh.Contains(addr)
	}
	if addr == addrIPv6Loopback {
		return false
	}
	return prefixAWSIMDSv2IPv6.Contains(addr) ||
		prefixIPv4Compatible.Contains(addr) ||
		prefixNAT64WellKnown.Contains(addr) ||
		prefixNAT64LocalUse.Contains(addr) ||
		prefix6to4.Contains(addr) ||
		prefixTeredo.Contains(addr) ||
		prefixDiscardOnly.Contains(addr)
}

func isAllowedPrivateAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	if isAlwaysBlockedAddr(addr) {
		return false
	}
	if addr.IsLoopback() || addr.IsPrivate() {
		return true
	}
	if addr.Is4() && prefixIPv4CGNAT.Contains(addr) {
		return true
	}
	return false
}

func isAllowedPrivateHostname(host string) bool {
	h := normalizeURLHost(host)
	if h == "" || isAlwaysBlockedHostname(h) {
		return false
	}
	if h == "localhost" ||
		strings.HasSuffix(h, ".localhost") ||
		strings.HasSuffix(h, ".local") ||
		strings.HasSuffix(h, ".internal") ||
		h == "host.docker.internal" {
		return true
	}
	return !strings.Contains(h, ".")
}

// ValidateOAuthAuthorizeURL enforces the V2.6 system-browser OAuth launch security boundary.
func ValidateOAuthAuthorizeURL(authURL, serverBaseURL string, allowPrivateIP bool) error {
	_, err := NormalizeAndValidateOAuthAuthorizeURL(authURL, serverBaseURL, allowPrivateIP)
	return err
}

// NormalizeAndValidateOAuthAuthorizeURL validates the OAuth authorize URL against control chars,
// embedded whitespace, non-http(s) schemes, embedded userinfo, non-canonical IPv4, metadata hosts,
// IPv6 transition prefixes, high-risk/privileged ports, and private-IP boundaries, returning the
// trimmed clean URL suitable for OS shell launch.
func NormalizeAndValidateOAuthAuthorizeURL(authURL, serverBaseURL string, allowPrivateIP bool) (string, error) {
	raw, sErr := sanitizeRawURLInput(authURL)
	if sErr != nil {
		return "", sErr
	}
	if raw == "" {
		return "", errors.New(T("conn.auth_url_empty"))
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf(TrLang(ActiveLang(), "conn.auth_url_invalid"), err)
	}
	if u.User != nil {
		return "", errors.New(T("conn.auth_url_userinfo"))
	}
	host := normalizeURLHost(u.Hostname())
	if host == "" {
		return "", errors.New(T("conn.auth_url_no_host"))
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "https" && scheme != "http" {
		return "", errors.New(Tf("conn.auth_url_bad_scheme", scheme))
	}
	localDevLoopback := scheme == "http" && isLocalHTTPServer(serverBaseURL) && isLoopbackHost(host)
	if err := validateURLPort(u, allowPrivateIP, localDevLoopback); err != nil {
		return "", err
	}
	if isAlwaysBlockedHostname(host) {
		return "", errors.New(T("conn.auth_url_blocked"))
	}
	addr, isIP := parseHostAddr(host)
	if isIP {
		if addr.Zone() != "" || isAlwaysBlockedAddr(addr.Unmap()) {
			return "", errors.New(T("conn.auth_url_blocked"))
		}
	}
	if scheme == "https" {
		return raw, nil
	}
	// Plaintext http://
	if allowPrivateIP {
		if isIP {
			if isAllowedPrivateAddr(addr.Unmap()) {
				return raw, nil
			}
			return "", errors.New(T("conn.url_https_public"))
		}
		if isAllowedPrivateHostname(host) {
			return raw, nil
		}
		return "", errors.New(T("conn.url_https_public"))
	}
	if localDevLoopback {
		return raw, nil
	}
	return "", errors.New(T("conn.auth_url_https_only"))
}

func parseHostAddr(host string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr, true
}

func isLoopbackHost(host string) bool {
	h := normalizeURLHost(host)
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.Unmap().IsLoopback()
	}
	return false
}

func isLocalHTTPServer(serverBaseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(serverBaseURL))
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "http") && isLoopbackHost(u.Hostname())
}

// ValidateExternalCitationURL enforces a strict http/https external URL boundary before
// invoking OS shell open on external Markdown links (rejecting javascript:, file:, data:, userinfo).
func ValidateExternalCitationURL(rawURL string) error {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return errors.New(T("conn.web_url_empty"))
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf(TrLang(ActiveLang(), "conn.web_url_invalid"), err)
	}
	if u.User != nil {
		return errors.New(T("conn.web_url_userinfo"))
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return errors.New(T("conn.web_url_no_host"))
	}
	switch strings.ToLower(strings.TrimSpace(u.Scheme)) {
	case "https", "http":
		return nil
	default:
		return errors.New(T("conn.web_url_http_only"))
	}
}

// --- V2.6 Client Methods: Admin Connections (Dynamic OAuth Connector Apps & Shared MCP) ---

func (c *Client) AdminListOAuthApps(ctx context.Context) (protocol.AdminOAuthAppsResponse, error) {
	var resp protocol.AdminOAuthAppsResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/admin/oauth-apps", nil, true, &resp); err != nil {
		return protocol.AdminOAuthAppsResponse{}, err
	}
	return resp, nil
}

func (c *Client) AdminCreateOAuthApp(ctx context.Context, req protocol.UpsertAdminOAuthConnectorAppRequest) (protocol.AdminOAuthConnectorAppDTO, error) {
	var resp protocol.AdminOAuthConnectorAppDTO
	if err := c.doJSON(ctx, http.MethodPost, "/v1/admin/oauth-apps", req, true, &resp); err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}
	return resp, nil
}

func (c *Client) AdminUpdateOAuthApp(ctx context.Context, appID string, req protocol.UpsertAdminOAuthConnectorAppRequest) (protocol.AdminOAuthConnectorAppDTO, error) {
	var resp protocol.AdminOAuthConnectorAppDTO
	path := "/v1/admin/oauth-apps/" + url.PathEscape(appID)
	if err := c.doJSON(ctx, http.MethodPut, path, req, true, &resp); err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}
	return resp, nil
}

func (c *Client) AdminDeleteOAuthApp(ctx context.Context, appID string) error {
	path := "/v1/admin/oauth-apps/" + url.PathEscape(appID)
	return c.doJSON(ctx, http.MethodDelete, path, nil, true, nil)
}

func (c *Client) AdminTestOAuthAppDraft(ctx context.Context, req protocol.UpsertAdminOAuthConnectorAppRequest) (protocol.TestOAuthConnectorAppResponse, error) {
	var resp protocol.TestOAuthConnectorAppResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/admin/oauth-apps/test", req, true, &resp); err != nil {
		return protocol.TestOAuthConnectorAppResponse{}, err
	}
	return resp, nil
}

func (c *Client) AdminTestOAuthApp(ctx context.Context, appID string) (protocol.TestOAuthConnectorAppResponse, error) {
	var resp protocol.TestOAuthConnectorAppResponse
	path := "/v1/admin/oauth-apps/" + url.PathEscape(appID) + "/test"
	if err := c.doJSON(ctx, http.MethodPost, path, nil, true, &resp); err != nil {
		return protocol.TestOAuthConnectorAppResponse{}, err
	}
	return resp, nil
}

func (c *Client) AdminListMCPServers(ctx context.Context) ([]protocol.MCPServerDTO, error) {
	var resp protocol.ListMCPServersResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/admin/connections/mcp-servers", nil, true, &resp); err != nil {
		return nil, err
	}
	return resp.Servers, nil
}

func (c *Client) AdminCreateMCPServer(ctx context.Context, req protocol.CreateMCPServerRequest) (protocol.MCPServerDTO, error) {
	var resp protocol.MCPServerDTO
	if err := c.doJSON(ctx, http.MethodPost, "/v1/admin/connections/mcp-servers", req, true, &resp); err != nil {
		return protocol.MCPServerDTO{}, err
	}
	return resp, nil
}

func (c *Client) AdminUpdateMCPServer(ctx context.Context, serverID string, req protocol.UpdateMCPServerRequest) (protocol.MCPServerDTO, error) {
	var resp protocol.MCPServerDTO
	path := "/v1/admin/connections/mcp-servers/" + url.PathEscape(serverID)
	if err := c.doJSON(ctx, http.MethodPatch, path, req, true, &resp); err != nil {
		return protocol.MCPServerDTO{}, err
	}
	return resp, nil
}

func (c *Client) AdminDeleteMCPServer(ctx context.Context, serverID string) error {
	path := "/v1/admin/connections/mcp-servers/" + url.PathEscape(serverID)
	return c.doJSON(ctx, http.MethodDelete, path, nil, true, nil)
}

func (c *Client) AdminTestMCPServer(ctx context.Context, serverID string) (protocol.TestMCPServerResponse, error) {
	var resp protocol.TestMCPServerResponse
	path := "/v1/admin/connections/mcp-servers/" + url.PathEscape(serverID) + "/test"
	if err := c.doJSON(ctx, http.MethodPost, path, nil, true, &resp); err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	return resp, nil
}

func (c *Client) AdminTestMCPServerConfig(ctx context.Context, req protocol.TestMCPServerRequest) (protocol.TestMCPServerResponse, error) {
	var resp protocol.TestMCPServerResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/admin/mcp-servers/test", req, true, &resp); err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	return resp, nil
}

func (c *Client) AdminGetPersonalMCPPolicy(ctx context.Context) (protocol.PersonalMCPPolicyDTO, error) {
	var resp protocol.PersonalMCPPolicyDTO
	if err := c.doJSON(ctx, http.MethodGet, "/v1/admin/connections/policy", nil, true, &resp); err != nil {
		return protocol.PersonalMCPPolicyDTO{}, err
	}
	return resp, nil
}

func (c *Client) AdminUpdatePersonalMCPPolicy(ctx context.Context, req protocol.PersonalMCPPolicyDTO) (protocol.PersonalMCPPolicyDTO, error) {
	var resp protocol.PersonalMCPPolicyDTO
	if err := c.doJSON(ctx, http.MethodPut, "/v1/admin/connections/policy", req, true, &resp); err != nil {
		return protocol.PersonalMCPPolicyDTO{}, err
	}
	return resp, nil
}

// --- V2.6 Client Methods: User Connections & Bot Connectors ---

func (c *Client) GetConnectionsOverview(ctx context.Context) (protocol.ConnectionsOverviewResponse, error) {
	var resp protocol.ConnectionsOverviewResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/connectors", nil, true, &resp); err != nil {
		return protocol.ConnectionsOverviewResponse{}, err
	}
	return resp, nil
}

func (c *Client) StartOAuthConnection(ctx context.Context, appID string) (protocol.StartOAuthResponse, error) {
	var resp protocol.StartOAuthResponse
	path := "/v1/connectors/oauth/" + url.PathEscape(appID) + "/start"
	if err := c.doJSON(ctx, http.MethodPost, path, nil, true, &resp); err != nil {
		return protocol.StartOAuthResponse{}, err
	}
	return resp, nil
}

func (c *Client) SyncOAuthConnection(ctx context.Context, appID string) (protocol.SyncOAuthConnectorToolsResponse, error) {
	var resp protocol.SyncOAuthConnectorToolsResponse
	path := "/v1/connectors/oauth/" + url.PathEscape(appID) + "/sync"
	if err := c.doJSON(ctx, http.MethodPost, path, nil, true, &resp); err != nil {
		return protocol.SyncOAuthConnectorToolsResponse{}, err
	}
	return resp, nil
}

func (c *Client) DisconnectOAuthConnection(ctx context.Context, appID string) error {
	path := "/v1/connectors/oauth/" + url.PathEscape(appID)
	return c.doJSON(ctx, http.MethodDelete, path, nil, true, nil)
}

func (c *Client) SetSharedMCPPreference(ctx context.Context, serverID string, isEnabled bool) (protocol.MCPServerDTO, error) {
	var resp protocol.MCPServerDTO
	path := "/v1/connections/shared-mcp/" + url.PathEscape(serverID)
	req := protocol.UpdateSharedMCPPreferenceRequest{IsEnabled: isEnabled}
	if err := c.doJSON(ctx, http.MethodPatch, path, req, true, &resp); err != nil {
		return protocol.MCPServerDTO{}, err
	}
	return resp, nil
}

func (c *Client) CreateUserMCPServer(ctx context.Context, req protocol.CreateMCPServerRequest) (protocol.MCPServerDTO, error) {
	var resp protocol.MCPServerDTO
	if err := c.doJSON(ctx, http.MethodPost, "/v1/connections/mcp-servers", req, true, &resp); err != nil {
		return protocol.MCPServerDTO{}, err
	}
	return resp, nil
}

func (c *Client) UpdateUserMCPServer(ctx context.Context, serverID string, req protocol.UpdateMCPServerRequest) (protocol.MCPServerDTO, error) {
	var resp protocol.MCPServerDTO
	path := "/v1/connections/mcp-servers/" + url.PathEscape(serverID)
	if err := c.doJSON(ctx, http.MethodPatch, path, req, true, &resp); err != nil {
		return protocol.MCPServerDTO{}, err
	}
	return resp, nil
}

func (c *Client) DeleteUserMCPServer(ctx context.Context, serverID string) error {
	path := "/v1/connections/mcp-servers/" + url.PathEscape(serverID)
	return c.doJSON(ctx, http.MethodDelete, path, nil, true, nil)
}

func (c *Client) TestUserMCPServer(ctx context.Context, serverID string) (protocol.TestMCPServerResponse, error) {
	var resp protocol.TestMCPServerResponse
	path := "/v1/connections/mcp-servers/" + url.PathEscape(serverID) + "/test"
	if err := c.doJSON(ctx, http.MethodPost, path, nil, true, &resp); err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	return resp, nil
}

func (c *Client) TestUserMCPServerConfig(ctx context.Context, req protocol.TestMCPServerRequest) (protocol.TestMCPServerResponse, error) {
	var resp protocol.TestMCPServerResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/me/mcp-servers/test", req, true, &resp); err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	return resp, nil
}

func (c *Client) ListBotMCPServers(ctx context.Context, botID string) (protocol.BotMCPServersResponse, error) {
	var resp protocol.BotMCPServersResponse
	path := "/v1/bots/" + url.PathEscape(botID) + "/mcp-servers"
	if err := c.doJSON(ctx, http.MethodGet, path, nil, true, &resp); err != nil {
		return protocol.BotMCPServersResponse{}, err
	}
	return resp, nil
}

func (c *Client) CreateBotMCPServer(ctx context.Context, botID string, req protocol.CreateMCPServerRequest) (protocol.MCPServerDTO, error) {
	var resp protocol.MCPServerDTO
	path := "/v1/bots/" + url.PathEscape(botID) + "/mcp-servers"
	if err := c.doJSON(ctx, http.MethodPost, path, req, true, &resp); err != nil {
		return protocol.MCPServerDTO{}, err
	}
	return resp, nil
}

func (c *Client) UpdateBotMCPServer(ctx context.Context, botID, serverID string, req protocol.UpdateMCPServerRequest) (protocol.MCPServerDTO, error) {
	var resp protocol.MCPServerDTO
	path := "/v1/bots/" + url.PathEscape(botID) + "/mcp-servers/" + url.PathEscape(serverID)
	if err := c.doJSON(ctx, http.MethodPatch, path, req, true, &resp); err != nil {
		return protocol.MCPServerDTO{}, err
	}
	return resp, nil
}

func (c *Client) DeleteBotMCPServer(ctx context.Context, botID, serverID string) error {
	path := "/v1/bots/" + url.PathEscape(botID) + "/mcp-servers/" + url.PathEscape(serverID)
	return c.doJSON(ctx, http.MethodDelete, path, nil, true, nil)
}

func (c *Client) TestBotMCPServer(ctx context.Context, botID, serverID string) (protocol.TestMCPServerResponse, error) {
	var resp protocol.TestMCPServerResponse
	path := "/v1/bots/" + url.PathEscape(botID) + "/mcp-servers/" + url.PathEscape(serverID) + "/test"
	if err := c.doJSON(ctx, http.MethodPost, path, nil, true, &resp); err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	return resp, nil
}

func (c *Client) TestBotMCPServerConfig(ctx context.Context, botID string, req protocol.TestMCPServerRequest) (protocol.TestMCPServerResponse, error) {
	var resp protocol.TestMCPServerResponse
	path := "/v1/bots/" + url.PathEscape(botID) + "/mcp-servers/test"
	if err := c.doJSON(ctx, http.MethodPost, path, req, true, &resp); err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	return resp, nil
}

func (c *Client) ListBotConnectors(ctx context.Context, botID string) (protocol.BotConnectorsResponse, error) {
	var resp protocol.BotConnectorsResponse
	path := "/v1/bots/" + url.PathEscape(botID) + "/connectors"
	if err := c.doJSON(ctx, http.MethodGet, path, nil, true, &resp); err != nil {
		return protocol.BotConnectorsResponse{}, err
	}
	return resp, nil
}

func (c *Client) UpdateBotConnector(ctx context.Context, botID, sourceKey string, isEnabled bool) (protocol.BotConnectorsResponse, error) {
	var resp protocol.BotConnectorsResponse
	path := "/v1/bots/" + url.PathEscape(botID) + "/connectors/" + url.PathEscape(sourceKey)
	req := protocol.UpdateBotConnectorRequest{IsEnabled: isEnabled}
	if err := c.doJSON(ctx, http.MethodPut, path, req, true, &resp); err != nil {
		return protocol.BotConnectorsResponse{}, err
	}
	return resp, nil
}

// --- V2.2 Client Methods: Tool Approvals ---

func (c *Client) ListBotApprovals(ctx context.Context, botID string, status *protocol.ToolApprovalStatus) (protocol.ListBotApprovalsResponse, error) {
	var resp protocol.ListBotApprovalsResponse
	path := "/v1/bots/" + url.PathEscape(botID) + "/approvals"
	if status != nil && strings.TrimSpace(string(*status)) != "" {
		path += "?status=" + url.QueryEscape(string(*status))
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, true, &resp); err != nil {
		return protocol.ListBotApprovalsResponse{}, err
	}
	return resp, nil
}

func parseApprovalConflictError(err error) error {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || (apiErr.StatusCode != http.StatusConflict && apiErr.Code != protocol.ErrConflict) {
		return err
	}
	if len(apiErr.RawDetails) > 0 {
		var details struct {
			Approval protocol.ToolApprovalDTO `json:"approval"`
		}
		if json.Unmarshal(apiErr.RawDetails, &details) == nil && details.Approval.ID != "" {
			return &ApprovalConflictError{
				Latest:  details.Approval,
				Message: apiErr.Message,
			}
		}
	}
	return err
}

func (c *Client) ApproveToolApproval(ctx context.Context, approvalID string) (protocol.ApprovalDecisionResponse, error) {
	return c.ApproveToolApprovalWithScope(ctx, approvalID, "")
}

func (c *Client) ApproveToolApprovalWithScope(ctx context.Context, approvalID, rememberScope string) (protocol.ApprovalDecisionResponse, error) {
	var resp protocol.ApprovalDecisionResponse
	path := "/v1/approvals/" + url.PathEscape(approvalID) + "/approve"
	var body any
	if scope := strings.TrimSpace(rememberScope); scope != "" {
		body = protocol.ApproveToolApprovalRequest{RememberForTurnScope: scope}
	}
	if err := c.doJSON(ctx, http.MethodPost, path, body, true, &resp); err != nil {
		return protocol.ApprovalDecisionResponse{}, parseApprovalConflictError(err)
	}
	return resp, nil
}

func (c *Client) CancelToolApproval(ctx context.Context, approvalID string) (protocol.ApprovalDecisionResponse, error) {
	var resp protocol.ApprovalDecisionResponse
	path := "/v1/approvals/" + url.PathEscape(approvalID) + "/cancel"
	if err := c.doJSON(ctx, http.MethodPost, path, nil, true, &resp); err != nil {
		return protocol.ApprovalDecisionResponse{}, parseApprovalConflictError(err)
	}
	return resp, nil
}

// --- AppState V2.6 Connections & Approvals State Management ---

func cloneConnectionsOverview(ov protocol.ConnectionsOverviewResponse) protocol.ConnectionsOverviewResponse {
	cp := ov
	cp.OAuthConnectors = append([]protocol.UserOAuthConnectorItemDTO(nil), ov.OAuthConnectors...)
	cp.SharedMCPServers = append([]protocol.MCPServerDTO(nil), ov.SharedMCPServers...)
	cp.PersonalMCPServers = append([]protocol.MCPServerDTO(nil), ov.PersonalMCPServers...)
	return cp
}

func (s *AppState) clearConnectionsCacheLocked() {
	s.connCacheGen++
	s.connOverviewReqSeq++
	s.connOverviewAppliedSeq = s.connOverviewReqSeq
	s.cachedConnectionsOverview = nil
	s.cachedBotConnectors = make(map[string][]protocol.BotConnectorItemDTO)
	s.cachedBotMCPServers = make(map[string]protocol.BotMCPServersResponse)
	s.botMCPLoadInFlight = make(map[string]int)
	s.botMCPLoadSeq = make(map[string]uint64)
	s.botMCPLoadAppliedSeq = make(map[string]uint64)
	s.approvalInFlight = make(map[string]bool)
	s.approvalStopInFlight = make(map[string]bool)
	s.approvalTerminal = make(map[string]bool)
	s.approvalProgress = make(map[string]protocol.ApprovalProgressEventData)
}

// bumpConnOverviewReqSeq advances the monotonic sequence watermark after a local
// mutation completes on the server so any pre-mutation LoadConnectionsOverview still
// in flight cannot overwrite newer state, while post-mutation refreshes started after
// this barrier remain eligible to apply in monotonic order.
func (s *AppState) bumpConnOverviewReqSeq() uint64 {
	s.mu.Lock()
	s.connOverviewReqSeq++
	s.connOverviewAppliedSeq = s.connOverviewReqSeq
	seq := s.connOverviewReqSeq
	s.mu.Unlock()
	return seq
}

func (s *AppState) isConnOverviewAppliedCurrent(authGen uint64, uid string, gen, seq uint64) bool {
	s.mu.RLock()
	ok := s.authGen == authGen && s.connCacheGen == gen && s.connOverviewAppliedSeq == seq && (uid == "" || s.cachedUserID == uid)
	s.mu.RUnlock()
	return ok
}

func (s *AppState) commitConnectionsOverview(authGen uint64, uid string, gen, reqSeq uint64, cp protocol.ConnectionsOverviewResponse, persistSQLite bool) bool {
	s.connOverviewApplyMu.Lock()
	defer s.connOverviewApplyMu.Unlock()

	s.mu.Lock()
	stillValid := s.authGen == authGen && s.connCacheGen == gen && (uid == "" || s.cachedUserID == uid) && reqSeq > s.connOverviewAppliedSeq
	if stillValid {
		s.connOverviewAppliedSeq = reqSeq
		memCopy := cloneConnectionsOverview(cp)
		s.cachedConnectionsOverview = &memCopy
	}
	s.mu.Unlock()
	if !stillValid {
		return false
	}
	if persistSQLite && uid != "" && s.Store != nil {
		if s.isConnOverviewAppliedCurrent(authGen, uid, gen, reqSeq) {
			_ = s.Store.SaveConnectionsOverview(uid, cp)
		}
	}
	s.dispatch(func() {
		if !s.isConnOverviewAppliedCurrent(authGen, uid, gen, reqSeq) {
			return
		}
		c2 := cloneConnectionsOverview(cp)
		s.ConnectionsOverview.Set(&c2)
	})
	return true
}

func (s *AppState) currentConnGen() (string, uint64) {
	s.mu.RLock()
	uid := s.cachedUserID
	gen := s.connCacheGen
	s.mu.RUnlock()
	return uid, gen
}

func (s *AppState) isConnGenCurrent(uid string, gen uint64) bool {
	s.mu.RLock()
	ok := s.connCacheGen == gen && (uid == "" || s.cachedUserID == uid)
	s.mu.RUnlock()
	return ok
}

// CachedConnectionsOverview returns a thread-safe copy of the current user's cached connections overview.
func (s *AppState) CachedConnectionsOverview() *protocol.ConnectionsOverviewResponse {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cachedConnectionsOverview == nil {
		return nil
	}
	cp := cloneConnectionsOverview(*s.cachedConnectionsOverview)
	return &cp
}

// CachedBotConnectors returns a thread-safe copy of the cached connector list for botID.
func (s *AppState) CachedBotConnectors(botID string) []protocol.BotConnectorItemDTO {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := s.cachedBotConnectors[botID]
	if len(list) == 0 {
		return nil
	}
	return append([]protocol.BotConnectorItemDTO(nil), list...)
}

func (s *AppState) LoadConnectionsOverview(ctx context.Context) (protocol.ConnectionsOverviewResponse, error) {
	s.mu.Lock()
	authGen := s.authGen
	uid := s.cachedUserID
	gen := s.connCacheGen
	s.connOverviewReqSeq++
	reqSeq := s.connOverviewReqSeq
	s.mu.Unlock()

	if s.isOffline() {
		if uid != "" && s.Store != nil {
			if cached, err := s.Store.LoadConnectionsOverview(uid); err == nil && cached != nil {
				cp := cloneConnectionsOverview(*cached)
				s.commitConnectionsOverview(authGen, uid, gen, reqSeq, cp, false)
				return cp, nil
			}
		}
		return protocol.ConnectionsOverviewResponse{}, errors.New(T("err.offline"))
	}

	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.ConnectionsOverviewResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}

	resp, err := s.Client.GetConnectionsOverview(reqCtx)
	if err != nil {
		return protocol.ConnectionsOverviewResponse{}, err
	}
	cp := cloneConnectionsOverview(resp)
	s.commitConnectionsOverview(authGen, uid, gen, reqSeq, cp, true)
	return cp, nil
}

// StartOAuthConnection requests a server-generated OAuth authorization URL and strictly validates
// its scheme/host/private-IP boundary before returning it for external browser launch.
func (s *AppState) StartOAuthConnection(ctx context.Context, appID string) (protocol.StartOAuthResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.StartOAuthResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	resp, err := s.Client.StartOAuthConnection(reqCtx, appID)
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return protocol.StartOAuthResponse{}, context.Canceled
	}
	cleanURL, err := NormalizeAndValidateOAuthAuthorizeURL(resp.AuthorizeURL, s.Client.BaseURL(), resp.AllowPrivateIP)
	if err != nil {
		return protocol.StartOAuthResponse{}, err
	}
	resp.AuthorizeURL = cleanURL
	return resp, nil
}

// SyncOAuthConnection refreshes a connected user OAuth connector's per-user tools/list and reloads overview.
func (s *AppState) SyncOAuthConnection(ctx context.Context, appID string) (protocol.SyncOAuthConnectorToolsResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.SyncOAuthConnectorToolsResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	resp, err := s.Client.SyncOAuthConnection(reqCtx, appID)
	if err != nil {
		return protocol.SyncOAuthConnectorToolsResponse{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return resp, nil
	}
	s.bumpConnOverviewReqSeq()
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return resp, nil
}

func (s *AppState) DisconnectOAuthConnection(ctx context.Context, appID string) error {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	if err := s.Client.DisconnectOAuthConnection(reqCtx, appID); err != nil {
		return err
	}
	if !s.isCurrentAuthGen(authGen) {
		return nil
	}
	s.bumpConnOverviewReqSeq()
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return nil
}

func (s *AppState) SetSharedMCPPreference(ctx context.Context, serverID string, isEnabled bool) (protocol.MCPServerDTO, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.MCPServerDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	srv, err := s.Client.SetSharedMCPPreference(reqCtx, serverID, isEnabled)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return srv, nil
	}
	s.bumpConnOverviewReqSeq()
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return srv, nil
}

func (s *AppState) CreateUserMCPServer(ctx context.Context, req protocol.CreateMCPServerRequest) (protocol.MCPServerDTO, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.MCPServerDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	srv, err := s.Client.CreateUserMCPServer(reqCtx, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return srv, nil
	}
	s.bumpConnOverviewReqSeq()
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	s.refreshOpenBotMCPServersAsync()
	return srv, nil
}

func (s *AppState) UpdateUserMCPServer(ctx context.Context, serverID string, req protocol.UpdateMCPServerRequest) (protocol.MCPServerDTO, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.MCPServerDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	srv, err := s.Client.UpdateUserMCPServer(reqCtx, serverID, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return srv, nil
	}
	s.bumpConnOverviewReqSeq()
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	s.refreshOpenBotMCPServersAsync()
	return srv, nil
}

func (s *AppState) DeleteUserMCPServer(ctx context.Context, serverID string) error {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	if err := s.Client.DeleteUserMCPServer(reqCtx, serverID); err != nil {
		return err
	}
	if !s.isCurrentAuthGen(authGen) {
		return nil
	}
	s.bumpConnOverviewReqSeq()
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	s.refreshOpenBotMCPServersAsync()
	return nil
}

func (s *AppState) TestUserMCPServer(ctx context.Context, serverID string) (protocol.TestMCPServerResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.TestMCPServerResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	resp, err := s.Client.TestUserMCPServer(reqCtx, serverID)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return resp, nil
	}
	s.bumpConnOverviewReqSeq()
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return resp, nil
}

func (s *AppState) TestUserMCPServerConfig(ctx context.Context, req protocol.TestMCPServerRequest) (protocol.TestMCPServerResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.TestMCPServerResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	return s.Client.TestUserMCPServerConfig(reqCtx, req)
}

// --- V2.16 Bot-Exclusive MCP Server AppState Methods ---

func cloneBotMCPServersResp(resp protocol.BotMCPServersResponse) protocol.BotMCPServersResponse {
	cp := resp
	cp.Servers = append([]protocol.MCPServerDTO(nil), resp.Servers...)
	return cp
}

// CachedBotMCPServers returns a thread-safe copy of the cached exclusive MCP list for botID.
func (s *AppState) CachedBotMCPServers(botID string) (protocol.BotMCPServersResponse, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	resp, ok := s.cachedBotMCPServers[botID]
	if !ok {
		return protocol.BotMCPServersResponse{}, false
	}
	return cloneBotMCPServersResp(resp), true
}

func (s *AppState) bumpBotMCPLoadSeq(botID string) uint64 {
	if strings.TrimSpace(botID) == "" {
		return 0
	}
	s.mu.Lock()
	if s.botMCPLoadSeq == nil {
		s.botMCPLoadSeq = make(map[string]uint64)
	}
	if s.botMCPLoadAppliedSeq == nil {
		s.botMCPLoadAppliedSeq = make(map[string]uint64)
	}
	s.botMCPLoadSeq[botID]++
	seq := s.botMCPLoadSeq[botID]
	s.botMCPLoadAppliedSeq[botID] = seq
	s.mu.Unlock()
	return seq
}

func (s *AppState) isBotMCPLoadAppliedCurrent(authGen uint64, uid string, gen uint64, botID string, seq uint64) bool {
	s.mu.RLock()
	ok := s.authGen == authGen && s.connCacheGen == gen && !s.deletedBots[botID] && s.botMCPLoadAppliedSeq[botID] == seq && (uid == "" || s.cachedUserID == uid)
	s.mu.RUnlock()
	return ok
}

func (s *AppState) commitBotMCPServers(authGen uint64, uid string, gen uint64, botID string, loadSeq uint64, bs *BotChatState, resp protocol.BotMCPServersResponse) bool {
	s.botMCPApplyMu.Lock()
	defer s.botMCPApplyMu.Unlock()

	cp := cloneBotMCPServersResp(resp)
	s.mu.Lock()
	stillValid := s.authGen == authGen && s.connCacheGen == gen && (uid == "" || s.cachedUserID == uid) && !s.deletedBots[botID] && loadSeq > s.botMCPLoadAppliedSeq[botID]
	if stillValid {
		if s.botMCPLoadAppliedSeq == nil {
			s.botMCPLoadAppliedSeq = make(map[string]uint64)
		}
		s.botMCPLoadAppliedSeq[botID] = loadSeq
		if s.cachedBotMCPServers == nil {
			s.cachedBotMCPServers = make(map[string]protocol.BotMCPServersResponse)
		}
		s.cachedBotMCPServers[botID] = cp
	}
	s.mu.Unlock()
	if !stillValid {
		return false
	}

	s.dispatch(func() {
		if !s.isBotMCPLoadAppliedCurrent(authGen, uid, gen, botID, loadSeq) || bs == nil {
			return
		}
		if bs.BotMCPServers != nil {
			bs.BotMCPServers.Set(append([]protocol.MCPServerDTO(nil), cp.Servers...))
		}
		if bs.BotMCPPolicy != nil {
			pol := cp.PersonalPolicy
			bs.BotMCPPolicy.Set(&pol)
		}
		if bs.BotMCPTotalPersonalCount != nil {
			bs.BotMCPTotalPersonalCount.Set(cp.TotalPersonalCount)
		}
	})
	return true
}

func (s *AppState) LoadBotMCPServers(ctx context.Context, botID string) (protocol.BotMCPServersResponse, error) {
	if strings.TrimSpace(botID) == "" {
		return protocol.BotMCPServersResponse{}, nil
	}
	authGen := s.currentAuthGen()
	uid, gen := s.currentConnGen()
	if uid == "" || s.Client == nil {
		return protocol.BotMCPServersResponse{}, nil
	}
	bs := s.BotState(botID)

	if s.isOffline() {
		s.mu.Lock()
		if s.cachedUserID != uid || s.connCacheGen != gen || s.authGen != authGen {
			s.mu.Unlock()
			return protocol.BotMCPServersResponse{}, nil
		}
		if s.botMCPLoadSeq == nil {
			s.botMCPLoadSeq = make(map[string]uint64)
		}
		s.botMCPLoadSeq[botID]++
		offlineSeq := s.botMCPLoadSeq[botID]
		s.mu.Unlock()
		if cached, ok := s.CachedBotMCPServers(botID); ok {
			s.commitBotMCPServers(authGen, uid, gen, botID, offlineSeq, bs, cached)
			return cached, nil
		}
		return protocol.BotMCPServersResponse{}, nil
	}

	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.BotMCPServersResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}

	s.mu.Lock()
	if s.cachedUserID != uid || s.connCacheGen != gen || s.authGen != authGen {
		s.mu.Unlock()
		return protocol.BotMCPServersResponse{}, nil
	}
	if s.botMCPLoadInFlight == nil {
		s.botMCPLoadInFlight = make(map[string]int)
	}
	if s.botMCPLoadSeq == nil {
		s.botMCPLoadSeq = make(map[string]uint64)
	}
	s.botMCPLoadInFlight[botID]++
	loadSeq := s.botMCPLoadSeq[botID] + 1
	s.botMCPLoadSeq[botID] = loadSeq
	wasIdle := s.botMCPLoadInFlight[botID] == 1
	s.mu.Unlock()

	if wasIdle && bs != nil && bs.BotMCPLoading != nil {
		s.dispatch(func() {
			if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, gen) {
				return
			}
			bs.BotMCPLoading.Set(true)
		})
	}
	defer func() {
		s.mu.Lock()
		if s.botMCPLoadInFlight[botID] > 0 {
			s.botMCPLoadInFlight[botID]--
		}
		stillLoading := s.botMCPLoadInFlight[botID] > 0
		s.mu.Unlock()
		if !stillLoading && bs != nil && bs.BotMCPLoading != nil {
			s.dispatch(func() {
				if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, gen) {
					return
				}
				bs.BotMCPLoading.Set(false)
			})
		}
	}()

	resp, err := s.Client.ListBotMCPServers(reqCtx, botID)
	if err != nil {
		return protocol.BotMCPServersResponse{}, err
	}
	s.commitBotMCPServers(authGen, uid, gen, botID, loadSeq, bs, resp)
	return resp, nil
}

func (s *AppState) CreateBotMCPServer(ctx context.Context, botID string, req protocol.CreateMCPServerRequest) (protocol.MCPServerDTO, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.MCPServerDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	srv, err := s.Client.CreateBotMCPServer(reqCtx, botID, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return srv, nil
	}
	s.bumpConnOverviewReqSeq()
	s.bumpBotMCPLoadSeq(botID)
	_, _ = s.LoadBotMCPServers(reqCtx, botID)
	_, _ = s.LoadConnectionsOverview(reqCtx)
	return srv, nil
}

func (s *AppState) UpdateBotMCPServer(ctx context.Context, botID, serverID string, req protocol.UpdateMCPServerRequest) (protocol.MCPServerDTO, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.MCPServerDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	srv, err := s.Client.UpdateBotMCPServer(reqCtx, botID, serverID, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return srv, nil
	}
	s.bumpConnOverviewReqSeq()
	s.bumpBotMCPLoadSeq(botID)
	_, _ = s.LoadBotMCPServers(reqCtx, botID)
	_, _ = s.LoadConnectionsOverview(reqCtx)
	return srv, nil
}

func (s *AppState) DeleteBotMCPServer(ctx context.Context, botID, serverID string) error {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	if err := s.Client.DeleteBotMCPServer(reqCtx, botID, serverID); err != nil {
		return err
	}
	if !s.isCurrentAuthGen(authGen) {
		return nil
	}
	s.bumpConnOverviewReqSeq()
	s.bumpBotMCPLoadSeq(botID)
	_, _ = s.LoadBotMCPServers(reqCtx, botID)
	_, _ = s.LoadConnectionsOverview(reqCtx)
	return nil
}

func (s *AppState) TestBotMCPServer(ctx context.Context, botID, serverID string) (protocol.TestMCPServerResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.TestMCPServerResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	resp, err := s.Client.TestBotMCPServer(reqCtx, botID, serverID)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return resp, nil
	}
	s.bumpBotMCPLoadSeq(botID)
	_, _ = s.LoadBotMCPServers(reqCtx, botID)
	return resp, nil
}

func (s *AppState) TestBotMCPServerConfig(ctx context.Context, botID string, req protocol.TestMCPServerRequest) (protocol.TestMCPServerResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.TestMCPServerResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	return s.Client.TestBotMCPServerConfig(reqCtx, botID, req)
}

func (s *AppState) refreshOpenBotMCPServersAsync() {
	s.mu.RLock()
	sessCtx := s.sessionCtx
	if sessCtx == nil {
		sessCtx = s.bgCtx
	}
	authGen := s.authGen
	selectedID := s.cachedSelectedBotID
	ids := make([]string, 0, len(s.botStates)+1)
	seen := make(map[string]bool)
	if selectedID != "" {
		ids = append(ids, selectedID)
		seen[selectedID] = true
	}
	for id := range s.botStates {
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	s.mu.RUnlock()
	if len(ids) == 0 || sessCtx == nil {
		return
	}
	go func() {
		for _, id := range ids {
			if sessCtx.Err() != nil || !s.isCurrentAuthGen(authGen) {
				return
			}
			_, _ = s.LoadBotMCPServers(sessCtx, id)
		}
	}()
}

func (s *AppState) LoadBotConnectors(ctx context.Context, botID string) ([]protocol.BotConnectorItemDTO, error) {
	if strings.TrimSpace(botID) == "" {
		return nil, nil
	}
	authGen := s.currentAuthGen()
	uid, gen := s.currentConnGen()
	bs := s.BotState(botID)

	if s.isOffline() {
		if uid != "" && s.Store != nil {
			if cached, err := s.Store.LoadBotConnectors(uid, botID); err == nil {
				s.applyBotConnectors(uid, gen, botID, bs, cached)
				return cached, nil
			}
		}
		return nil, nil
	}

	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return nil, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}

	resp, err := s.Client.ListBotConnectors(reqCtx, botID)
	if err != nil {
		return nil, err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, gen) {
		return resp.Connectors, nil
	}
	if uid != "" && s.Store != nil {
		_ = s.Store.SaveBotConnectors(uid, botID, resp.Connectors)
	}
	s.applyBotConnectors(uid, gen, botID, bs, resp.Connectors)
	return resp.Connectors, nil
}

func (s *AppState) UpdateBotConnector(ctx context.Context, botID, sourceKey string, isEnabled bool) ([]protocol.BotConnectorItemDTO, error) {
	if strings.TrimSpace(botID) == "" || strings.TrimSpace(sourceKey) == "" {
		return nil, errors.New(T("conn.missing_bot_or_source"))
	}
	authGen := s.currentAuthGen()
	uid, gen := s.currentConnGen()
	bs := s.BotState(botID)
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return nil, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	resp, err := s.Client.UpdateBotConnector(reqCtx, botID, sourceKey, isEnabled)
	if err != nil {
		return nil, err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, gen) {
		return resp.Connectors, nil
	}
	if uid != "" && s.Store != nil {
		_ = s.Store.SaveBotConnectors(uid, botID, resp.Connectors)
	}
	s.applyBotConnectors(uid, gen, botID, bs, resp.Connectors)
	return resp.Connectors, nil
}

func (s *AppState) applyBotConnectors(uid string, gen uint64, botID string, bs *BotChatState, items []protocol.BotConnectorItemDTO) {
	cp := append([]protocol.BotConnectorItemDTO(nil), items...)
	s.mu.Lock()
	if s.connCacheGen != gen || (uid != "" && s.cachedUserID != uid) || s.deletedBots[botID] {
		s.mu.Unlock()
		return
	}
	if s.cachedBotConnectors == nil {
		s.cachedBotConnectors = make(map[string][]protocol.BotConnectorItemDTO)
	}
	s.cachedBotConnectors[botID] = cp
	s.mu.Unlock()

	s.dispatch(func() {
		if !s.isConnGenCurrent(uid, gen) {
			return
		}
		if bs != nil {
			bs.Connectors.Set(append([]protocol.BotConnectorItemDTO(nil), cp...))
		}
	})
}

func (s *AppState) refreshOpenBotConnectorsAsync() {
	s.mu.RLock()
	sessCtx := s.sessionCtx
	if sessCtx == nil {
		sessCtx = s.bgCtx
	}
	authGen := s.authGen
	selectedID := s.cachedSelectedBotID
	ids := make([]string, 0, len(s.botStates)+1)
	seen := make(map[string]bool)
	if selectedID != "" {
		ids = append(ids, selectedID)
		seen[selectedID] = true
	}
	for id := range s.botStates {
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	s.mu.RUnlock()
	if len(ids) == 0 || sessCtx == nil {
		return
	}
	go func() {
		for _, id := range ids {
			if sessCtx.Err() != nil || !s.isCurrentAuthGen(authGen) {
				return
			}
			_, _ = s.LoadBotConnectors(sessCtx, id)
		}
	}()
}

// --- Admin Connections AppState Methods ---

func (s *AppState) LoadAdminConnections(ctx context.Context) error {
	authGen := s.currentAuthGen()
	uid, gen := s.currentConnGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	oauthResp, err := s.Client.AdminListOAuthApps(reqCtx)
	if err != nil {
		return err
	}
	servers, err := s.Client.AdminListMCPServers(reqCtx)
	if err != nil {
		return err
	}
	policy, err := s.Client.AdminGetPersonalMCPPolicy(reqCtx)
	if err != nil {
		return err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, gen) {
		return nil
	}
	cbURL := strings.TrimSpace(oauthResp.CallbackURL)
	if cbURL == "" && s.Client != nil {
		cbURL = DefaultOAuthCallbackURL(s.Client.BaseURL())
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, gen) {
			return
		}
		s.AdminOAuthCallbackURL.Set(cbURL)
		s.AdminOAuthApps.Set(append([]protocol.AdminOAuthConnectorAppDTO(nil), oauthResp.Apps...))
		s.AdminMCPServers.Set(append([]protocol.MCPServerDTO(nil), servers...))
		p := policy
		s.AdminPersonalMCPPolicy.Set(&p)
	})
	return nil
}

func (s *AppState) AdminCreateOAuthApp(ctx context.Context, req protocol.UpsertAdminOAuthConnectorAppRequest) (protocol.AdminOAuthConnectorAppDTO, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.AdminOAuthConnectorAppDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	dto, err := s.Client.AdminCreateOAuthApp(reqCtx, req)
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return dto, nil
	}
	s.bumpConnOverviewReqSeq()
	_ = s.LoadAdminConnections(reqCtx)
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return dto, nil
}

func (s *AppState) AdminUpdateOAuthApp(ctx context.Context, appID string, req protocol.UpsertAdminOAuthConnectorAppRequest) (protocol.AdminOAuthConnectorAppDTO, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.AdminOAuthConnectorAppDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	dto, err := s.Client.AdminUpdateOAuthApp(reqCtx, appID, req)
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return dto, nil
	}
	s.bumpConnOverviewReqSeq()
	_ = s.LoadAdminConnections(reqCtx)
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return dto, nil
}

func (s *AppState) AdminDeleteOAuthApp(ctx context.Context, appID string) error {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	if err := s.Client.AdminDeleteOAuthApp(reqCtx, appID); err != nil {
		return err
	}
	if !s.isCurrentAuthGen(authGen) {
		return nil
	}
	s.bumpConnOverviewReqSeq()
	s.removeCachedConnectorIcon(appID)
	_ = s.LoadAdminConnections(reqCtx)
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return nil
}

func (s *AppState) AdminTestOAuthAppDraft(ctx context.Context, req protocol.UpsertAdminOAuthConnectorAppRequest) (protocol.TestOAuthConnectorAppResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.TestOAuthConnectorAppResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	return s.Client.AdminTestOAuthAppDraft(reqCtx, req)
}

func (s *AppState) AdminTestOAuthApp(ctx context.Context, appID string) (protocol.TestOAuthConnectorAppResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.TestOAuthConnectorAppResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	resp, err := s.Client.AdminTestOAuthApp(reqCtx, appID)
	if err != nil {
		return protocol.TestOAuthConnectorAppResponse{}, err
	}
	if s.isCurrentAuthGen(authGen) {
		_ = s.LoadAdminConnections(reqCtx)
	}
	return resp, nil
}

func (s *AppState) AdminCreateMCPServer(ctx context.Context, req protocol.CreateMCPServerRequest) (protocol.MCPServerDTO, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.MCPServerDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	srv, err := s.Client.AdminCreateMCPServer(reqCtx, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return srv, nil
	}
	s.bumpConnOverviewReqSeq()
	_ = s.LoadAdminConnections(reqCtx)
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return srv, nil
}

func (s *AppState) AdminUpdateMCPServer(ctx context.Context, serverID string, req protocol.UpdateMCPServerRequest) (protocol.MCPServerDTO, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.MCPServerDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	srv, err := s.Client.AdminUpdateMCPServer(reqCtx, serverID, req)
	if err != nil {
		return protocol.MCPServerDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return srv, nil
	}
	s.bumpConnOverviewReqSeq()
	_ = s.LoadAdminConnections(reqCtx)
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return srv, nil
}

func (s *AppState) AdminDeleteMCPServer(ctx context.Context, serverID string) error {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	if err := s.Client.AdminDeleteMCPServer(reqCtx, serverID); err != nil {
		return err
	}
	if !s.isCurrentAuthGen(authGen) {
		return nil
	}
	s.bumpConnOverviewReqSeq()
	_ = s.LoadAdminConnections(reqCtx)
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return nil
}

func (s *AppState) AdminTestMCPServer(ctx context.Context, serverID string) (protocol.TestMCPServerResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.TestMCPServerResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	resp, err := s.Client.AdminTestMCPServer(reqCtx, serverID)
	if err != nil {
		return protocol.TestMCPServerResponse{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return resp, nil
	}
	s.bumpConnOverviewReqSeq()
	_ = s.LoadAdminConnections(reqCtx)
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return resp, nil
}

func (s *AppState) AdminTestMCPServerConfig(ctx context.Context, req protocol.TestMCPServerRequest) (protocol.TestMCPServerResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.TestMCPServerResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	return s.Client.AdminTestMCPServerConfig(reqCtx, req)
}

func (s *AppState) AdminUpdatePersonalMCPPolicy(ctx context.Context, req protocol.PersonalMCPPolicyDTO) (protocol.PersonalMCPPolicyDTO, error) {
	authGen := s.currentAuthGen()
	uid, gen := s.currentConnGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.PersonalMCPPolicyDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	policy, err := s.Client.AdminUpdatePersonalMCPPolicy(reqCtx, req)
	if err != nil {
		return protocol.PersonalMCPPolicyDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, gen) {
		return policy, nil
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, gen) {
			return
		}
		p := policy
		s.AdminPersonalMCPPolicy.Set(&p)
	})
	s.bumpConnOverviewReqSeq()
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotMCPServersAsync()
	return policy, nil
}

// --- Tool Approval 6-State Lifecycle & Concurrency Dedupe ---

func (s *AppState) claimApprovalInFlight(approvalID string) (string, uint64, bool) {
	if strings.TrimSpace(approvalID) == "" {
		return "", 0, false
	}
	s.mu.Lock()
	uid := s.cachedUserID
	gen := s.connCacheGen
	if s.approvalInFlight == nil {
		s.approvalInFlight = make(map[string]bool)
	}
	if s.approvalInFlight[approvalID] {
		s.mu.Unlock()
		return "", 0, false
	}
	s.approvalInFlight[approvalID] = true
	busyCopy := copyBoolMap(s.approvalInFlight)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isConnGenCurrent(uid, gen) {
			return
		}
		s.ApprovalBusyIDs.Set(busyCopy)
	})
	return uid, gen, true
}

func (s *AppState) releaseApprovalInFlight(uid string, gen uint64, approvalID string) {
	s.mu.Lock()
	if s.connCacheGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return
	}
	delete(s.approvalInFlight, approvalID)
	busyCopy := copyBoolMap(s.approvalInFlight)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isConnGenCurrent(uid, gen) {
			return
		}
		s.ApprovalBusyIDs.Set(busyCopy)
	})
}

func copyBoolMap(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		if v {
			out[k] = true
		}
	}
	return out
}

// ApproveToolApproval approves a pending write-tool card without turn-scoped auto-remember.
func (s *AppState) ApproveToolApproval(ctx context.Context, approval protocol.ToolApprovalDTO) (protocol.ApprovalDecisionResponse, error) {
	return s.ApproveToolApprovalWithRemember(ctx, approval, false)
}

// ApproveToolApprovalWithRemember approves a pending write-tool card with strict client-side concurrency
// deduplication, optimistic executing state, optional L2-only remember_for_turn submission, 409 state sync,
// and non-blocking resume handling (never interrupting any active stream on a newer message).
func (s *AppState) ApproveToolApprovalWithRemember(ctx context.Context, approval protocol.ToolApprovalDTO, rememberForTurn bool) (protocol.ApprovalDecisionResponse, error) {
	if approval.ID == "" {
		return protocol.ApprovalDecisionResponse{}, errors.New(T("conn.missing_approval_id"))
	}
	if approval.Status != protocol.ToolApprovalPending {
		return protocol.ApprovalDecisionResponse{Approval: approval}, nil
	}
	uid, gen, claimed := s.claimApprovalInFlight(approval.ID)
	if !claimed {
		return protocol.ApprovalDecisionResponse{Approval: approval}, nil
	}
	defer s.releaseApprovalInFlight(uid, gen, approval.ID)

	// Optimistic transition to executing so button immediately disables and shows "正在执行…".
	optimistic := approval
	optimistic.Status = protocol.ToolApprovalExecuting
	s.UpsertApprovalLocal(approval.BotID, approval.MessageID, optimistic)

	scope := protocol.RememberForTurnScopeNone
	if rememberForTurn && approval.AllowRememberForTurn &&
		approval.RiskLevel != protocol.ToolApprovalRiskDestructive &&
		approval.Source != protocol.ToolApprovalSourceScheduled &&
		approval.ToolName != "shell_exec" {
		scope = protocol.RememberForTurnScopeSameTool
	}
	resp, err := s.Client.ApproveToolApprovalWithScope(ctx, approval.ID, scope)
	if !s.isConnGenCurrent(uid, gen) {
		return resp, err
	}
	if err != nil {
		var conflictErr *ApprovalConflictError
		if errors.As(err, &conflictErr) && conflictErr.Latest.ID != "" {
			s.UpsertApprovalLocal(conflictErr.Latest.BotID, conflictErr.Latest.MessageID, conflictErr.Latest)
			return protocol.ApprovalDecisionResponse{Approval: conflictErr.Latest}, err
		}
		// Roll back optimistic executing state to original pending snapshot on transient error,
		// unless this card was already manually stopped while executing.
		if !s.isApprovalStoppedLocally(approval.BotID, approval.MessageID, approval.ID) {
			s.UpsertApprovalLocal(approval.BotID, approval.MessageID, approval)
		}
		return protocol.ApprovalDecisionResponse{}, err
	}

	s.UpsertApprovalLocal(resp.Approval.BotID, resp.Approval.MessageID, resp.Approval)

	// PM Rule (a)/(b): attach resumed run ONLY if server launched one AND this bot is currently idle.
	if resp.RunID != "" && s.ActiveRunForBot(resp.Approval.BotID) == nil {
		s.AttachRunStream(resp.Approval.BotID, resp.RunID, "", resp.Approval.MessageID)
	}
	return resp, nil
}

// CancelToolApproval cancels a pending write-tool card without interrupting any active stream.
func (s *AppState) CancelToolApproval(ctx context.Context, approval protocol.ToolApprovalDTO) (protocol.ApprovalDecisionResponse, error) {
	if approval.ID == "" {
		return protocol.ApprovalDecisionResponse{}, errors.New(T("conn.missing_approval_id"))
	}
	if approval.Status != protocol.ToolApprovalPending {
		return protocol.ApprovalDecisionResponse{Approval: approval}, nil
	}
	uid, gen, claimed := s.claimApprovalInFlight(approval.ID)
	if !claimed {
		return protocol.ApprovalDecisionResponse{Approval: approval}, nil
	}
	defer s.releaseApprovalInFlight(uid, gen, approval.ID)

	resp, err := s.Client.CancelToolApproval(ctx, approval.ID)
	if !s.isConnGenCurrent(uid, gen) {
		return resp, err
	}
	if err != nil {
		var conflictErr *ApprovalConflictError
		if errors.As(err, &conflictErr) && conflictErr.Latest.ID != "" {
			s.UpsertApprovalLocal(conflictErr.Latest.BotID, conflictErr.Latest.MessageID, conflictErr.Latest)
			return protocol.ApprovalDecisionResponse{Approval: conflictErr.Latest}, err
		}
		return protocol.ApprovalDecisionResponse{}, err
	}

	s.UpsertApprovalLocal(resp.Approval.BotID, resp.Approval.MessageID, resp.Approval)

	if resp.RunID != "" && s.ActiveRunForBot(resp.Approval.BotID) == nil {
		s.AttachRunStream(resp.Approval.BotID, resp.RunID, "", resp.Approval.MessageID)
	}
	return resp, nil
}

func isTerminalApprovalStatus(st protocol.ToolApprovalStatus) bool {
	switch st {
	case protocol.ToolApprovalSucceeded,
		protocol.ToolApprovalFailed,
		protocol.ToolApprovalCanceled,
		protocol.ToolApprovalStopped,
		protocol.ToolApprovalExpired:
		return true
	default:
		return false
	}
}

func (s *AppState) isApprovalTerminalLocked(botID, messageID, approvalID string) bool {
	if s.approvalTerminal[approvalID] {
		return true
	}
	checkList := func(msgs []protocol.MessageDTO) bool {
		for _, msg := range msgs {
			if messageID != "" && msg.ID != messageID {
				continue
			}
			for _, a := range msg.Approvals {
				if a.ID == approvalID {
					return isTerminalApprovalStatus(a.Status)
				}
			}
		}
		return false
	}
	if botID != "" {
		return checkList(s.cachedBotMessages[botID])
	}
	for _, msgs := range s.cachedBotMessages {
		if checkList(msgs) {
			return true
		}
	}
	return false
}

func (s *AppState) claimApprovalStopInFlight(approvalID string) (string, uint64, bool) {
	if strings.TrimSpace(approvalID) == "" {
		return "", 0, false
	}
	s.mu.Lock()
	uid := s.cachedUserID
	gen := s.connCacheGen
	if s.approvalStopInFlight == nil {
		s.approvalStopInFlight = make(map[string]bool)
	}
	if s.approvalStopInFlight[approvalID] {
		s.mu.Unlock()
		return "", 0, false
	}
	s.approvalStopInFlight[approvalID] = true
	busyCopy := copyBoolMap(s.approvalStopInFlight)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isConnGenCurrent(uid, gen) {
			return
		}
		if s.ApprovalStopBusyIDs != nil {
			s.ApprovalStopBusyIDs.Set(busyCopy)
		}
	})
	return uid, gen, true
}

func (s *AppState) releaseApprovalStopInFlight(uid string, gen uint64, approvalID string) {
	s.mu.Lock()
	if s.connCacheGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return
	}
	delete(s.approvalStopInFlight, approvalID)
	busyCopy := copyBoolMap(s.approvalStopInFlight)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isConnGenCurrent(uid, gen) {
			return
		}
		if s.ApprovalStopBusyIDs != nil {
			s.ApprovalStopBusyIDs.Set(busyCopy)
		}
	})
}

func (s *AppState) isApprovalStoppedLocally(botID, messageID, approvalID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, msg := range s.cachedBotMessages[botID] {
		if msg.ID != messageID {
			continue
		}
		for _, a := range msg.Approvals {
			if a.ID == approvalID {
				return a.Status == protocol.ToolApprovalStopped
			}
		}
	}
	return false
}

// StopToolApproval requests immediate termination of an executing tool approval (e.g. shell_exec).
// It notifies the server first so the DB atomically transitions executing -> stopped and dispatches
// WS tool_cancel, then ensures any local shell process tree is killed and progress cleared.
func (s *AppState) StopToolApproval(ctx context.Context, approval protocol.ToolApprovalDTO) (protocol.ApprovalDecisionResponse, error) {
	if approval.ID == "" {
		return protocol.ApprovalDecisionResponse{}, errors.New(T("conn.missing_approval_id"))
	}
	if approval.Status == protocol.ToolApprovalStopped {
		return protocol.ApprovalDecisionResponse{Approval: approval}, nil
	}
	uid, gen, claimed := s.claimApprovalStopInFlight(approval.ID)
	if !claimed {
		return protocol.ApprovalDecisionResponse{Approval: approval}, nil
	}
	defer s.releaseApprovalStopInFlight(uid, gen, approval.ID)

	resp, err := s.Client.StopToolApproval(ctx, approval.ID)
	// Belt-and-suspenders local process tree termination after server records stopped state.
	s.KillLocalApprovalExec(approval.ID)

	if !s.isConnGenCurrent(uid, gen) {
		s.ClearApprovalProgressLocal(approval.ID)
		return resp, err
	}
	if err != nil {
		s.ClearApprovalProgressLocal(approval.ID)
		var conflictErr *ApprovalConflictError
		if errors.As(err, &conflictErr) && conflictErr.Latest.ID != "" {
			s.UpsertApprovalLocal(conflictErr.Latest.BotID, conflictErr.Latest.MessageID, conflictErr.Latest)
			return protocol.ApprovalDecisionResponse{Approval: conflictErr.Latest}, err
		}
		return protocol.ApprovalDecisionResponse{}, err
	}

	s.UpsertApprovalLocal(resp.Approval.BotID, resp.Approval.MessageID, resp.Approval)
	s.ClearApprovalProgressLocal(approval.ID)
	return resp, nil
}

func copyApprovalProgressMap(m map[string]protocol.ApprovalProgressEventData) map[string]protocol.ApprovalProgressEventData {
	out := make(map[string]protocol.ApprovalProgressEventData, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// ApprovalProgressFor safely returns the latest streaming progress snapshot for approvalID from any goroutine.
func (s *AppState) ApprovalProgressFor(approvalID string) (protocol.ApprovalProgressEventData, bool) {
	id := strings.TrimSpace(approvalID)
	if id == "" {
		return protocol.ApprovalProgressEventData{}, false
	}
	s.mu.RLock()
	snap, ok := s.approvalProgress[id]
	s.mu.RUnlock()
	return snap, ok
}

// SetApprovalProgressLocal updates the live progress snapshot for an executing approval card.
// Late-arriving progress events for an approval already in a terminal status (e.g. stopped) are ignored.
func (s *AppState) SetApprovalProgressLocal(data protocol.ApprovalProgressEventData) {
	id := strings.TrimSpace(data.ApprovalID)
	if id == "" {
		return
	}
	data.ApprovalID = id
	uid, gen := s.currentConnGen()
	s.mu.Lock()
	if s.connCacheGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return
	}
	if s.isApprovalTerminalLocked(data.BotID, data.MessageID, id) {
		if s.approvalTerminal == nil {
			s.approvalTerminal = make(map[string]bool)
		}
		s.approvalTerminal[id] = true
		s.mu.Unlock()
		return
	}
	if s.approvalProgress == nil {
		s.approvalProgress = make(map[string]protocol.ApprovalProgressEventData)
	}
	s.approvalProgress[id] = data
	snap := copyApprovalProgressMap(s.approvalProgress)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isConnGenCurrent(uid, gen) {
			return
		}
		if s.ApprovalProgress != nil {
			s.ApprovalProgress.Set(snap)
		}
	})
}

// ClearApprovalProgressLocal removes any cached progress state for an approval card once it leaves executing.
func (s *AppState) ClearApprovalProgressLocal(approvalID string) {
	id := strings.TrimSpace(approvalID)
	if id == "" {
		return
	}
	uid, gen := s.currentConnGen()
	s.mu.Lock()
	if s.connCacheGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return
	}
	if _, ok := s.approvalProgress[id]; !ok {
		s.mu.Unlock()
		return
	}
	delete(s.approvalProgress, id)
	snap := copyApprovalProgressMap(s.approvalProgress)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isConnGenCurrent(uid, gen) {
			return
		}
		if s.ApprovalProgress != nil {
			s.ApprovalProgress.Set(snap)
		}
	})
}

// ClearAllApprovalProgress clears all transient live approval progress entries (logout/disconnect).
func (s *AppState) ClearAllApprovalProgress() {
	s.mu.Lock()
	if len(s.approvalProgress) == 0 {
		s.mu.Unlock()
		return
	}
	s.approvalProgress = make(map[string]protocol.ApprovalProgressEventData)
	s.mu.Unlock()
	s.dispatch(func() {
		if s.ApprovalProgress != nil {
			s.ApprovalProgress.Set(map[string]protocol.ApprovalProgressEventData{})
		}
	})
}

// UpsertApprovalLocal merges a ToolApprovalDTO into the target message across SQLite,
// in-memory caches, BotChatState, and the main window Messages signal without disturbing active runs.
func (s *AppState) UpsertApprovalLocal(botID, messageID string, approval protocol.ToolApprovalDTO) {
	if approval.ID == "" {
		return
	}
	if isTerminalApprovalStatus(approval.Status) {
		s.mu.Lock()
		if s.approvalTerminal == nil {
			s.approvalTerminal = make(map[string]bool)
		}
		s.approvalTerminal[approval.ID] = true
		s.mu.Unlock()
	}
	if approval.Status != protocol.ToolApprovalExecuting {
		s.ClearApprovalProgressLocal(approval.ID)
	}
	if botID == "" {
		botID = approval.BotID
	}
	if messageID == "" {
		messageID = approval.MessageID
	}
	if botID == "" || messageID == "" {
		return
	}

	uid, gen := s.currentConnGen()
	bs := s.peekBotState(botID)

	var updatedForStore *protocol.MessageDTO
	s.mu.Lock()
	if s.connCacheGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return
	}
	if s.ledger != nil {
		_, _ = s.ledger.PatchMessage(botID, messageID, func(m *protocol.MessageDTO) bool {
			m.Approvals = mergeApprovalSnapshots(m.Approvals, []protocol.ToolApprovalDTO{approval})
			return true
		})
	}
	patchedCached := false
	if list, ok := s.cachedBotMessages[botID]; ok {
		if next, patched := patchMessageApproval(list, messageID, approval); patched != nil {
			s.cachedBotMessages[botID] = next
			cp := *patched
			updatedForStore = &cp
			patchedCached = true
		}
	}
	if s.cachedMessagesBotID == botID {
		if next, patched := patchMessageApproval(s.cachedMessages, messageID, approval); patched != nil {
			s.cachedMessages = next
			if updatedForStore == nil {
				cp := *patched
				updatedForStore = &cp
			}
		}
	}
	var botMsgsSnap []protocol.MessageDTO
	if list, ok := s.cachedBotMessages[botID]; ok {
		botMsgsSnap = list
	}
	s.mu.Unlock()

	var storeMsgsSnap []protocol.MessageDTO
	if uid != "" && s.Store != nil {
		if updatedForStore != nil {
			_ = s.Store.UpsertMessages(uid, []protocol.MessageDTO{*updatedForStore})
		} else if cached, err := s.Store.ListMessages(uid, botID, 100); err == nil {
			if next, patched := patchMessageApproval(cached, messageID, approval); patched != nil {
				_ = s.Store.UpsertMessages(uid, []protocol.MessageDTO{*patched})
				storeMsgsSnap = next
			} else {
				storeMsgsSnap = cached
			}
		}
	}

	// Preserve Pending waiting-user even when the target message hasn't landed in cachedBotMessages yet.
	if approval.Status == protocol.ToolApprovalPending {
		s.SetBotWaitingUser(botID, true)
	} else if patchedCached || len(botMsgsSnap) > 0 {
		s.SyncBotWaitingUserFromMessages(botID, botMsgsSnap)
	} else if len(storeMsgsSnap) > 0 {
		s.SyncBotWaitingUserFromMessages(botID, storeMsgsSnap)
	} else {
		s.SetBotWaitingUser(botID, false)
	}

	s.dispatch(func() {
		if !s.isConnGenCurrent(uid, gen) {
			return
		}
		if bs != nil {
			if next, patched := patchMessageApproval(bs.Messages.Peek(), messageID, approval); patched != nil {
				bs.Messages.Set(next)
			}
		}
		if s.SelectedBotID.Peek() == botID {
			if next, patched := patchMessageApproval(s.Messages.Peek(), messageID, approval); patched != nil {
				s.Messages.Set(next)
			}
		}
	})
}

func patchMessageApproval(list []protocol.MessageDTO, messageID string, approval protocol.ToolApprovalDTO) ([]protocol.MessageDTO, *protocol.MessageDTO) {
	if len(list) == 0 {
		return nil, nil
	}
	idx := -1
	for i := range list {
		if list[i].ID == messageID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, nil
	}
	out := make([]protocol.MessageDTO, len(list))
	copy(out, list)
	msg := out[idx]
	approvals := make([]protocol.ToolApprovalDTO, len(msg.Approvals))
	copy(approvals, msg.Approvals)

	found := false
	for i := range approvals {
		if approvals[i].ID == approval.ID {
			approvals[i] = approval
			found = true
			break
		}
	}
	if !found {
		approvals = append(approvals, approval)
	}
	msg.Approvals = approvals
	if approval.Status == protocol.ToolApprovalPending && msg.Status == protocol.MessageStatusStreaming {
		msg.Status = protocol.MessageStatusAwaitingApproval
	} else if approval.Status != protocol.ToolApprovalPending && approval.Status != protocol.ToolApprovalExecuting && msg.Status == protocol.MessageStatusAwaitingApproval {
		hasOpen := false
		for _, a := range msg.Approvals {
			if a.Status == protocol.ToolApprovalPending || a.Status == protocol.ToolApprovalExecuting {
				hasOpen = true
				break
			}
		}
		if !hasOpen {
			msg.Status = protocol.MessageStatusCompleted
		}
	}
	out[idx] = msg
	cp := msg
	return out, &cp
}
