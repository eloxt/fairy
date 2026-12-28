package model

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// --- Fairy V2.6 Wire-Compatible Protocol Constants & DTOs ---
// Defined standalone under desktop/model so desktop compiles cleanly against baseline
// shared/protocol while remaining 100% wire-compatible with docs/arch/v2.6-mcp-connectors.md §4.5.

const (
	OAuthStatusNotConnected protocol.OAuthConnectionStatus = "not_connected"
	OAuthStatusError        protocol.OAuthConnectionStatus = "error"

	OAuthConfigModeAuto   = "auto"
	OAuthConfigModeManual = "manual"

	LegacySSEMigrationDefaultNotice = "已移除 SSE 连接方式，请确认服务端支持 Streamable HTTP 后重新测试并启用"
)

// OAuthAppSourceKey returns the canonical bot/approval source key for a dynamic OAuth connector app.
func OAuthAppSourceKey(appID string) string {
	return "oauth:" + strings.TrimSpace(appID)
}

// DefaultOAuthCallbackURL builds the unified fixed OAuth callback URL when server metadata is not yet loaded.
func DefaultOAuthCallbackURL(serverBaseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(serverBaseURL), "/")
	if base == "" {
		return "/v1/oauth/callback"
	}
	return base + "/v1/oauth/callback"
}

// AdminOAuthConnectorAppDTO matches docs/arch/v2.6-mcp-connectors.md §4.5.1.
type AdminOAuthConnectorAppDTO struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	Icon           string `json:"icon"`
	Color          string `json:"color"`
	MCPEndpointURL string `json:"mcp_endpoint_url"`
	AllowPrivateIP bool   `json:"allow_private_ip"`
	ConfigMode     string `json:"config_mode"`
	CallbackURL    string `json:"callback_url"`

	ManualClientID        string   `json:"manual_client_id,omitempty"`
	HasManualClientSecret bool     `json:"has_manual_client_secret"`
	ManualAuthEndpoint    string   `json:"manual_auth_endpoint,omitempty"`
	ManualTokenEndpoint   string   `json:"manual_token_endpoint,omitempty"`
	ManualScopes          []string `json:"manual_scopes,omitempty"`

	AuthMode              string `json:"auth_mode"`
	HasDCRClient          bool   `json:"has_dcr_client"`
	ResolvedAuthEndpoint  string `json:"resolved_auth_endpoint,omitempty"`
	ResolvedTokenEndpoint string `json:"resolved_token_endpoint,omitempty"`
	ResolvedSupportsDCR   bool   `json:"resolved_supports_dcr"`

	ForceReadOnly      bool       `json:"force_read_only"`
	IsEnabled          bool       `json:"is_enabled"`
	SortOrder          int        `json:"sort_order"`
	ConnectedUserCount int        `json:"connected_user_count"`
	LastTestStatus     string     `json:"last_test_status,omitempty"`
	LastTestError      string     `json:"last_test_error,omitempty"`
	LastTestedAt       *time.Time `json:"last_tested_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// AdminOAuthConnectorAppsResponse matches GET /v1/admin/oauth-apps.
type AdminOAuthConnectorAppsResponse struct {
	CallbackURL string                      `json:"callback_url"`
	Apps        []AdminOAuthConnectorAppDTO `json:"apps"`
}

// UpsertAdminOAuthConnectorAppRequest matches POST/PUT /v1/admin/oauth-apps and POST /v1/admin/oauth-apps/test.
type UpsertAdminOAuthConnectorAppRequest struct {
	Name                string   `json:"name"`
	Description         string   `json:"description,omitempty"`
	Icon                string   `json:"icon,omitempty"`
	Color               string   `json:"color,omitempty"`
	MCPEndpointURL      string   `json:"mcp_endpoint_url"`
	AllowPrivateIP      bool     `json:"allow_private_ip"`
	ConfigMode          string   `json:"config_mode,omitempty"`
	ManualClientID      string   `json:"manual_client_id,omitempty"`
	ManualClientSecret  string   `json:"manual_client_secret,omitempty"`
	ClearManualSecret   bool     `json:"clear_manual_secret,omitempty"`
	ManualAuthEndpoint  string   `json:"manual_auth_endpoint,omitempty"`
	ManualTokenEndpoint string   `json:"manual_token_endpoint,omitempty"`
	ManualScopes        []string `json:"manual_scopes,omitempty"`
	ForceReadOnly       bool     `json:"force_read_only"`
	IsEnabled           *bool    `json:"is_enabled,omitempty"`
	SortOrder           *int     `json:"sort_order,omitempty"`
}

// TestOAuthConnectorAppResponse matches POST /v1/admin/oauth-apps/test and POST /v1/admin/oauth-apps/{id}/test.
type TestOAuthConnectorAppResponse struct {
	OK                    bool     `json:"ok"`
	AuthMode              string   `json:"auth_mode,omitempty"`
	AuthorizationEndpoint string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint         string   `json:"token_endpoint,omitempty"`
	SupportsDCR           bool     `json:"supports_dcr"`
	RequiresManualClient  bool     `json:"requires_manual_client,omitempty"`
	DiscoveredScopes      []string `json:"discovered_scopes,omitempty"`
	Message               string   `json:"message,omitempty"`
	Error                 string   `json:"error,omitempty"`
}

// UserOAuthConnectorItemDTO matches GET /v1/connectors oauth_connectors items.
type UserOAuthConnectorItemDTO struct {
	AppID          string                         `json:"app_id"`
	SourceKey      string                         `json:"source_key"`
	Name           string                         `json:"name"`
	Description    string                         `json:"description"`
	Icon           string                         `json:"icon"`
	Color          string                         `json:"color"`
	AllowPrivateIP bool                           `json:"allow_private_ip"`
	ForceReadOnly  bool                           `json:"force_read_only"`
	Status         protocol.OAuthConnectionStatus `json:"status"`
	AccountLabel   string                         `json:"account_label,omitempty"`
	ToolCount      int                            `json:"tool_count"`
	ToolsTruncated bool                           `json:"tools_truncated,omitempty"`
	LastSyncedAt   *time.Time                     `json:"last_synced_at,omitempty"`
	LastError      string                         `json:"last_error,omitempty"`
	UpdatedAt      *time.Time                     `json:"updated_at,omitempty"`
}

// StartOAuthResponse matches POST /v1/connectors/oauth/{app_id}/start.
type StartOAuthResponse struct {
	AppID          string    `json:"app_id"`
	AuthorizeURL   string    `json:"authorize_url"`
	ExpiresAt      time.Time `json:"expires_at"`
	AllowPrivateIP bool      `json:"allow_private_ip"`
}

// MCPServerDTO mirrors protocol.MCPServerDTO with V2.6 allow_private_ip (Streamable HTTP only).
type MCPServerDTO struct {
	ID               string                `json:"id"`
	Scope            protocol.MCPScope     `json:"scope"`
	Name             string                `json:"name"`
	Description      string                `json:"description"`
	EndpointURL      string                `json:"endpoint_url"`
	Transport        protocol.MCPTransport `json:"transport"`
	AllowPrivateIP   bool                  `json:"allow_private_ip"`
	AuthType         protocol.MCPAuthType  `json:"auth_type"`
	AuthHeaderName   string                `json:"auth_header_name,omitempty"`
	HasAuthSecret    bool                  `json:"has_auth_secret"`
	AuthSecretMasked string                `json:"auth_secret_masked,omitempty"`
	ForceReadOnly    bool                  `json:"force_read_only"`
	IsEnabled        bool                  `json:"is_enabled"`
	UserEnabled      *bool                 `json:"user_enabled,omitempty"`
	ToolCount        int                   `json:"tool_count"`
	LastSyncedAt     *time.Time            `json:"last_synced_at,omitempty"`
	LastError        string                `json:"last_error,omitempty"`
	CreatedAt        time.Time             `json:"created_at"`
	UpdatedAt        time.Time             `json:"updated_at"`
}

type ListMCPServersResponse struct {
	Servers []MCPServerDTO `json:"servers"`
}

type CreateMCPServerRequest struct {
	Name           string                `json:"name"`
	Description    string                `json:"description,omitempty"`
	EndpointURL    string                `json:"endpoint_url"`
	Transport      protocol.MCPTransport `json:"transport,omitempty"`
	AllowPrivateIP bool                  `json:"allow_private_ip"`
	AuthType       protocol.MCPAuthType  `json:"auth_type,omitempty"`
	AuthHeaderName string                `json:"auth_header_name,omitempty"`
	AuthSecret     string                `json:"auth_secret,omitempty"`
	CustomHeaders  map[string]string     `json:"custom_headers,omitempty"`
	ForceReadOnly  bool                  `json:"force_read_only,omitempty"`
	IsEnabled      *bool                 `json:"is_enabled,omitempty"`
}

type UpdateMCPServerRequest struct {
	Name           *string                `json:"name,omitempty"`
	Description    *string                `json:"description,omitempty"`
	EndpointURL    *string                `json:"endpoint_url,omitempty"`
	Transport      *protocol.MCPTransport `json:"transport,omitempty"`
	AllowPrivateIP *bool                  `json:"allow_private_ip,omitempty"`
	AuthType       *protocol.MCPAuthType  `json:"auth_type,omitempty"`
	AuthHeaderName *string                `json:"auth_header_name,omitempty"`
	AuthSecret     *string                `json:"auth_secret,omitempty"`
	CustomHeaders  map[string]string      `json:"custom_headers,omitempty"`
	ForceReadOnly  *bool                  `json:"force_read_only,omitempty"`
	IsEnabled      *bool                  `json:"is_enabled,omitempty"`
}

type TestMCPServerRequest struct {
	ServerID       string                `json:"server_id,omitempty"`
	Name           string                `json:"name,omitempty"`
	EndpointURL    string                `json:"endpoint_url"`
	Transport      protocol.MCPTransport `json:"transport,omitempty"`
	AllowPrivateIP bool                  `json:"allow_private_ip"`
	AuthType       protocol.MCPAuthType  `json:"auth_type,omitempty"`
	AuthHeaderName string                `json:"auth_header_name,omitempty"`
	AuthSecret     string                `json:"auth_secret,omitempty"`
	CustomHeaders  map[string]string     `json:"custom_headers,omitempty"`
	ForceReadOnly  bool                  `json:"force_read_only,omitempty"`
}

type TestMCPServerResponse struct {
	OK            bool         `json:"ok"`
	ToolCount     int          `json:"tool_count"`
	ReadOnlyCount int          `json:"read_only_count"`
	WriteCount    int          `json:"write_count"`
	Message       string       `json:"message,omitempty"`
	Server        MCPServerDTO `json:"server"`
}

// ConnectionsOverviewResponse matches GET /v1/connectors (CanConnectGoogleAll removed in V2.6).
type ConnectionsOverviewResponse struct {
	OAuthConnectors    []UserOAuthConnectorItemDTO   `json:"oauth_connectors"`
	SharedMCPServers   []MCPServerDTO                `json:"shared_mcp_servers"`
	PersonalMCPServers []MCPServerDTO                `json:"personal_mcp_servers"`
	PersonalPolicy     protocol.PersonalMCPPolicyDTO `json:"personal_policy"`
}

// BotConnectorItemDTO matches GET/PUT /v1/bots/{id}/connectors with dynamic icon & color.
type BotConnectorItemDTO struct {
	SourceKey    string                    `json:"source_key"`
	Kind         protocol.BotConnectorKind `json:"kind"`
	DisplayName  string                    `json:"display_name"`
	Description  string                    `json:"description,omitempty"`
	AccountLabel string                    `json:"account_label,omitempty"`
	Icon         string                    `json:"icon,omitempty"`
	Color        string                    `json:"color,omitempty"`
	IsEnabled    bool                      `json:"is_enabled"`
}

type BotConnectorsResponse struct {
	BotID      string                `json:"bot_id"`
	Connectors []BotConnectorItemDTO `json:"connectors"`
}

// ConnectionUpdatedV26EventData mirrors SSE connection_updated payload in V2.6.
type ConnectionUpdatedV26EventData struct {
	Kind        string `json:"kind,omitempty"`
	AppID       string `json:"app_id,omitempty"`
	SourceKey   string `json:"source_key,omitempty"`
	MCPServerID string `json:"mcp_server_id,omitempty"`
	BotID       string `json:"bot_id,omitempty"`
	Status      string `json:"status,omitempty"`
}

// IsLegacySSEMigrationNotice reports whether a disabled MCP server's LastError indicates
// automatic deactivation during V2.6 legacy SSE removal migration.
func IsLegacySSEMigrationNotice(lastError string) bool {
	trimmed := strings.TrimSpace(lastError)
	if trimmed == "" {
		return false
	}
	low := strings.ToLower(trimmed)
	return strings.Contains(low, "sse") || strings.Contains(low, "streamable http")
}

// FormatUserOAuthStatusMeta formats the inline status label next to a user OAuth connector's name
// per the final locked V5.3 user copy rules (consistently using "能力" instead of "工具"):
//   - Connected + account_label + truncated  -> "<account_label> · 已加载前 64 项能力"
//   - Connected + account_label              -> "<account_label>"
//   - Connected + no label + truncated       -> "已连接 · 已加载前 64 项能力"
//   - Connected + no label                   -> "已连接 · N 项能力"
//   - NeedsReauth / Error + account_label    -> "<account_label>"
//   - Not connected                          -> ""
func FormatUserOAuthStatusMeta(conn UserOAuthConnectorItemDTO) string {
	label := strings.TrimSpace(conn.AccountLabel)
	switch conn.Status {
	case protocol.OAuthStatusConnected:
		if label != "" {
			if conn.ToolsTruncated {
				return label + " · 已加载前 64 项能力"
			}
			return label
		}
		if conn.ToolsTruncated {
			return "已连接 · 已加载前 64 项能力"
		}
		count := conn.ToolCount
		if count < 0 {
			count = 0
		}
		return fmt.Sprintf("已连接 · %d 项能力", count)
	case protocol.OAuthStatusNeedsReauth, OAuthStatusError:
		return label
	default:
		return ""
	}
}

// ParseScopesInput splits space-, comma-, or newline-separated OAuth scopes into a deduplicated slice.
func ParseScopesInput(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ','
	})
	if len(fields) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(fields))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		s := strings.TrimSpace(f)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// FormatScopesInput joins OAuth scopes with single spaces for form editing.
func FormatScopesInput(scopes []string) string {
	if len(scopes) == 0 {
		return ""
	}
	return strings.Join(scopes, " ")
}

// ValidateMCPEndpointInput performs polite, consumer-friendly pre-validation of an MCP or OAuth URL
// aligned with V5.3 §4.3 (never leaking SSRF/RFC1918/169.254 jargon).
func ValidateMCPEndpointInput(rawURL string, allowPrivateIP bool) string {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		if allowPrivateIP {
			return "请输入服务地址"
		}
		return "请输入服务地址（HTTPS）"
	}
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(u.Hostname()) == "" {
		if allowPrivateIP {
			return "请填写有效的地址（以 https:// 或内网 http:// 开头）"
		}
		return "请填写有效的 HTTPS 服务地址"
	}
	if u.User != nil {
		return "出于安全限制，不允许访问该地址或端口"
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := normalizeURLHost(u.Hostname())
	if scheme != "https" && scheme != "http" {
		if allowPrivateIP {
			return "请填写有效的地址（以 https:// 或内网 http:// 开头）"
		}
		return "请填写有效的 HTTPS 服务地址"
	}
	if isAlwaysBlockedHostname(host) {
		return "出于安全限制，不允许访问该地址或端口"
	}
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		if addr.Zone() != "" || isAlwaysBlockedAddr(addr.Unmap()) {
			return "出于安全限制，不允许访问该地址或端口"
		}
		unmapped := addr.Unmap()
		if !allowPrivateIP && isAllowedPrivateAddr(unmapped) {
			return "未勾选「允许访问本地或内网地址」时，仅支持公网 https:// 地址"
		}
		if scheme == "http" {
			if !allowPrivateIP {
				return "未勾选「允许访问本地或内网地址」时，仅支持公网 https:// 地址"
			}
			if !isAllowedPrivateAddr(unmapped) {
				return "公网地址请使用 https://"
			}
		}
		return ""
	}

	// Hostname (non-IP literal)
	if !allowPrivateIP {
		if scheme == "http" || isAllowedPrivateHostname(host) {
			return "未勾选「允许访问本地或内网地址」时，仅支持公网 https:// 地址"
		}
		return ""
	}
	if scheme == "http" && !isAllowedPrivateHostname(host) {
		return "公网地址请使用 https://"
	}
	return ""
}
