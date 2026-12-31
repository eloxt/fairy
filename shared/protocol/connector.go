package protocol

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	MaxConnectorIconBytes     = MaxUserAvatarBytes
	MaxConnectorIconDimension = MaxUserAvatarDimension
	MaxConnectorIconPixels    = MaxUserAvatarPixels
)

// OAuthAppSourceKey returns the canonical bot/approval source key for a dynamic OAuth connector app.
func OAuthAppSourceKey(appID string) string {
	return "oauth:" + appID
}

// OAuthAppIconURL returns the versioned relative URL for an OAuth connector app's uploaded icon,
// or "" when no custom icon has been uploaded.
func OAuthAppIconURL(appID string, iconUpdatedAt *time.Time) string {
	appID = strings.TrimSpace(appID)
	if appID == "" || iconUpdatedAt == nil || iconUpdatedAt.IsZero() {
		return ""
	}
	return fmt.Sprintf("/v1/connectors/oauth-apps/%s/icon?v=%d", url.PathEscape(appID), iconUpdatedAt.UTC().UnixMilli())
}

// OAuthConnectionStatus enumerates per-user OAuth connector lifecycle states.
type OAuthConnectionStatus string

const (
	OAuthStatusNotConnected OAuthConnectionStatus = "not_connected"
	OAuthStatusConnected    OAuthConnectionStatus = "connected"
	OAuthStatusNeedsReauth  OAuthConnectionStatus = "needs_reauth"
	OAuthStatusError        OAuthConnectionStatus = "error"
)

// OAuthConfigMode enumerates admin configuration modes for a dynamic OAuth connector app.
const (
	OAuthConfigModeAuto   = "auto"
	OAuthConfigModeManual = "manual"
)

type MCPScope string

const (
	MCPScopeGlobal MCPScope = "global"
	MCPScopeUser   MCPScope = "user"
	MCPScopeBot    MCPScope = "bot"
)

type MCPTransport string

const (
	MCPTransportStreamableHTTP MCPTransport = "streamable_http"
)

func (t MCPTransport) IsValid() bool {
	return t == MCPTransportStreamableHTTP
}

type MCPAuthType string

const (
	MCPAuthNone          MCPAuthType = "none"
	MCPAuthBearer        MCPAuthType = "bearer"
	MCPAuthAPIKey        MCPAuthType = "api_key"
	MCPAuthCustomHeaders MCPAuthType = "custom_headers"
	MCPAuthOAuth         MCPAuthType = "oauth"
)

func (a MCPAuthType) IsValid() bool {
	switch a {
	case MCPAuthNone, MCPAuthBearer, MCPAuthAPIKey, MCPAuthCustomHeaders, MCPAuthOAuth:
		return true
	default:
		return false
	}
}

func MCPSourceKey(serverID string) string {
	return "mcp:" + serverID
}

type MCPToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

type MCPToolMeta struct {
	Name        string              `json:"name"`
	Title       string              `json:"title,omitempty"`
	Description string              `json:"description,omitempty"`
	InputSchema map[string]any      `json:"inputSchema,omitempty"`
	Annotations *MCPToolAnnotations `json:"annotations,omitempty"`
}

// AdminOAuthConnectorAppDTO represents an admin-managed dynamic OAuth 2.1 Streamable HTTP MCP connector app.
type AdminOAuthConnectorAppDTO struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	Icon           string     `json:"icon"`  // 16 scene symbols (default "spark"); non-optional for iOS compatibility
	Color          string     `json:"color"` // 11 preset colors (default "graphite"); non-optional for iOS compatibility
	IconURL        string     `json:"icon_url,omitempty"`
	IconUpdatedAt  *time.Time `json:"icon_updated_at,omitempty"`
	MCPEndpointURL string `json:"mcp_endpoint_url"`
	AllowPrivateIP bool   `json:"allow_private_ip"`
	ConfigMode     string `json:"config_mode"`  // "auto" | "manual"
	CallbackURL    string `json:"callback_url"` // fixed unified callback {PUBLIC_BASE_URL}/v1/oauth/callback

	// Manual / pre-registered client credentials (secrets are never returned in plaintext)
	ManualClientID        string   `json:"manual_client_id,omitempty"`
	HasManualClientSecret bool     `json:"has_manual_client_secret"`
	ManualAuthEndpoint    string   `json:"manual_auth_endpoint,omitempty"`
	ManualTokenEndpoint   string   `json:"manual_token_endpoint,omitempty"`
	ManualScopes          []string `json:"manual_scopes,omitempty"`

	// Discovery & DCR summary (read-only for admin UI)
	AuthMode              string `json:"auth_mode"` // "auto_dcr" | "manual" | "hybrid"
	HasDCRClient          bool   `json:"has_dcr_client"`
	ResolvedAuthEndpoint  string `json:"resolved_auth_endpoint,omitempty"`
	ResolvedTokenEndpoint string `json:"resolved_token_endpoint,omitempty"`
	ResolvedSupportsDCR   bool   `json:"resolved_supports_dcr"`

	ForceReadOnly      bool       `json:"force_read_only"`
	IsEnabled          bool       `json:"is_enabled"`
	SortOrder          int        `json:"sort_order"`
	ConnectedUserCount int        `json:"connected_user_count"`
	LastTestStatus     string     `json:"last_test_status,omitempty"` // "" | "ok" | "failed"
	LastTestError      string     `json:"last_test_error,omitempty"`
	LastTestedAt       *time.Time `json:"last_tested_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// AdminOAuthAppDTO is an alias aligned with UI/UX V5.3 DTO naming.
type AdminOAuthAppDTO = AdminOAuthConnectorAppDTO

type AdminOAuthAppsResponse struct {
	CallbackURL string                      `json:"callback_url"`
	Apps        []AdminOAuthConnectorAppDTO `json:"apps"`
}

type UpsertAdminOAuthConnectorAppRequest struct {
	Name                string   `json:"name"`                          // required, 1-40 runes
	Description         string   `json:"description,omitempty"`         // optional, <= 80 runes
	Icon                string   `json:"icon,omitempty"`                // ValidSceneIcons, default "spark"
	Color               string   `json:"color,omitempty"`               // ValidBotAvatarColors, default "graphite"
	MCPEndpointURL      string   `json:"mcp_endpoint_url"`              // required Streamable HTTP MCP URL
	AllowPrivateIP      bool     `json:"allow_private_ip"`              // default false
	ConfigMode          string   `json:"config_mode,omitempty"`         // "auto" (default) | "manual"
	ManualClientID      string   `json:"manual_client_id,omitempty"`    // optional in auto, required in manual
	ManualClientSecret  string   `json:"manual_client_secret,omitempty"` // empty on edit preserves stored secret
	ClearManualSecret   bool     `json:"clear_manual_secret,omitempty"`  // explicitly clears stored secret
	ManualAuthEndpoint  string   `json:"manual_auth_endpoint,omitempty"`
	ManualTokenEndpoint string   `json:"manual_token_endpoint,omitempty"`
	ManualScopes        []string `json:"manual_scopes,omitempty"`
	ForceReadOnly       bool     `json:"force_read_only"`
	IsEnabled           *bool    `json:"is_enabled,omitempty"`
	SortOrder           *int     `json:"sort_order,omitempty"`
}

// UpsertOAuthAppRequest is a compatibility alias for UpsertAdminOAuthConnectorAppRequest.
type UpsertOAuthAppRequest = UpsertAdminOAuthConnectorAppRequest

type TestOAuthConnectorAppResponse struct {
	OK                    bool     `json:"ok"`
	AuthMode              string   `json:"auth_mode,omitempty"` // "auto_dcr" | "manual" | "hybrid"
	AuthorizationEndpoint string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint         string   `json:"token_endpoint,omitempty"`
	SupportsDCR           bool     `json:"supports_dcr"`
	RequiresManualClient  bool     `json:"requires_manual_client,omitempty"`
	DiscoveredScopes      []string `json:"discovered_scopes,omitempty"`
	Message               string   `json:"message,omitempty"`
	Error                 string   `json:"error,omitempty"`
}

type PersonalMCPPolicyDTO struct {
	AllowPersonalMCP bool `json:"allow_personal_mcp"`
	MaxPerUser       int  `json:"max_per_user"`
}

type MCPServerDTO struct {
	ID               string       `json:"id"`
	Scope            MCPScope     `json:"scope"`
	BotID            *string      `json:"bot_id,omitempty"`
	Name             string       `json:"name"`
	Description      string       `json:"description"`
	EndpointURL      string       `json:"endpoint_url"`
	Transport        MCPTransport `json:"transport"`
	AllowPrivateIP   bool         `json:"allow_private_ip"`
	AuthType         MCPAuthType  `json:"auth_type"`
	AuthHeaderName   string       `json:"auth_header_name,omitempty"`
	HasAuthSecret    bool         `json:"has_auth_secret"`
	AuthSecretMasked string       `json:"auth_secret_masked,omitempty"`
	ForceReadOnly    bool         `json:"force_read_only"`
	IsEnabled        bool         `json:"is_enabled"`
	UserEnabled      *bool        `json:"user_enabled,omitempty"`
	ToolCount        int          `json:"tool_count"`
	LastSyncedAt     *time.Time   `json:"last_synced_at,omitempty"`
	LastError        string       `json:"last_error,omitempty"`
	CreatedAt        time.Time    `json:"created_at"`
	UpdatedAt        time.Time    `json:"updated_at"`
}

type ListMCPServersResponse struct {
	Servers []MCPServerDTO `json:"servers"`
}

type BotMCPServersResponse struct {
	BotID              string               `json:"bot_id"`
	PersonalPolicy     PersonalMCPPolicyDTO `json:"personal_policy"`
	TotalPersonalCount int                  `json:"total_personal_count"`
	Servers            []MCPServerDTO       `json:"servers"`
}

type CreateMCPServerRequest struct {
	Name           string            `json:"name"`
	Description    string            `json:"description,omitempty"`
	EndpointURL    string            `json:"endpoint_url"`
	Transport      MCPTransport      `json:"transport,omitempty"`
	AllowPrivateIP bool              `json:"allow_private_ip,omitempty"`
	AuthType       MCPAuthType       `json:"auth_type,omitempty"`
	AuthHeaderName string            `json:"auth_header_name,omitempty"`
	AuthSecret     string            `json:"auth_secret,omitempty"`
	CustomHeaders  map[string]string `json:"custom_headers,omitempty"`
	ForceReadOnly  bool              `json:"force_read_only,omitempty"`
	IsEnabled      *bool             `json:"is_enabled,omitempty"`
}

type UpdateMCPServerRequest struct {
	Name           *string           `json:"name,omitempty"`
	Description    *string           `json:"description,omitempty"`
	EndpointURL    *string           `json:"endpoint_url,omitempty"`
	Transport      *MCPTransport     `json:"transport,omitempty"`
	AllowPrivateIP *bool             `json:"allow_private_ip,omitempty"`
	AuthType       *MCPAuthType      `json:"auth_type,omitempty"`
	AuthHeaderName *string           `json:"auth_header_name,omitempty"`
	AuthSecret     *string           `json:"auth_secret,omitempty"`
	CustomHeaders  map[string]string `json:"custom_headers,omitempty"`
	ForceReadOnly  *bool             `json:"force_read_only,omitempty"`
	IsEnabled      *bool             `json:"is_enabled,omitempty"`
}

type TestMCPServerRequest struct {
	ServerID       string            `json:"server_id,omitempty"`
	Name           string            `json:"name,omitempty"`
	EndpointURL    string            `json:"endpoint_url"`
	Transport      MCPTransport      `json:"transport,omitempty"`
	AllowPrivateIP bool              `json:"allow_private_ip,omitempty"`
	AuthType       MCPAuthType       `json:"auth_type,omitempty"`
	AuthHeaderName string            `json:"auth_header_name,omitempty"`
	AuthSecret     string            `json:"auth_secret,omitempty"`
	CustomHeaders  map[string]string `json:"custom_headers,omitempty"`
	ForceReadOnly  bool              `json:"force_read_only,omitempty"`
}

type TestMCPServerResponse struct {
	OK            bool         `json:"ok"`
	ToolCount     int          `json:"tool_count"`
	ReadOnlyCount int          `json:"read_only_count"`
	WriteCount    int          `json:"write_count"`
	Message       string       `json:"message,omitempty"`
	Server        MCPServerDTO `json:"server"`
}

type UpdateSharedMCPPreferenceRequest struct {
	IsEnabled bool `json:"is_enabled"`
}

type UserOAuthConnectorItemDTO struct {
	AppID          string                `json:"app_id"`
	SourceKey      string                `json:"source_key"` // "oauth:<app_id>"
	Name           string                `json:"name"`
	Description    string                `json:"description"`
	Icon           string                `json:"icon"`
	Color          string                `json:"color"`
	IconURL        string                `json:"icon_url,omitempty"`
	IconUpdatedAt  *time.Time            `json:"icon_updated_at,omitempty"`
	AllowPrivateIP bool                  `json:"allow_private_ip"`
	ForceReadOnly  bool                  `json:"force_read_only"`
	Status         OAuthConnectionStatus `json:"status"` // "not_connected" | "connected" | "needs_reauth" | "error"
	AccountLabel   string                `json:"account_label,omitempty"`
	ToolCount      int                   `json:"tool_count"`
	ToolsTruncated bool                  `json:"tools_truncated,omitempty"`
	LastSyncedAt   *time.Time            `json:"last_synced_at,omitempty"`
	LastError      string                `json:"last_error,omitempty"`
	UpdatedAt      *time.Time            `json:"updated_at,omitempty"`
}

type SyncOAuthConnectorToolsResponse struct {
	OK             bool                      `json:"ok"`
	ToolCount      int                       `json:"tool_count"`
	ToolsTruncated bool                      `json:"tools_truncated,omitempty"`
	Message        string                    `json:"message,omitempty"`
	Connector      UserOAuthConnectorItemDTO `json:"connector"`
}

type ConnectionsOverviewResponse struct {
	OAuthConnectors       []UserOAuthConnectorItemDTO `json:"oauth_connectors"`
	SharedMCPServers      []MCPServerDTO              `json:"shared_mcp_servers"`
	PersonalMCPServers    []MCPServerDTO              `json:"personal_mcp_servers"`
	PersonalPolicy        PersonalMCPPolicyDTO        `json:"personal_policy"`
	TotalPersonalMCPCount int                         `json:"total_personal_mcp_count,omitempty"`
	EmailAccounts         []EmailAccountDTO           `json:"email_accounts,omitempty"`
}

type StartOAuthRequest struct {
	ClientPlatform string `json:"client_platform,omitempty"` // "" | "desktop" | "ios" | "android"
	ReturnScheme   string `json:"return_scheme,omitempty"`   // strict whitelist: "fairy://oauth/callback" or configured Universal Link
}

type StartOAuthResponse struct {
	AppID          string    `json:"app_id"`
	AuthorizeURL   string    `json:"authorize_url"`
	ExpiresAt      time.Time `json:"expires_at"`
	AllowPrivateIP bool      `json:"allow_private_ip"`
}

type BotConnectorKind string

const (
	BotConnectorKindOAuth     BotConnectorKind = "oauth"
	BotConnectorKindMCPGlobal BotConnectorKind = "mcp_global"
	BotConnectorKindMCPUser   BotConnectorKind = "mcp_user"
)

type BotConnectorItemDTO struct {
	SourceKey      string           `json:"source_key"`
	Kind           BotConnectorKind `json:"kind"`
	DisplayName    string           `json:"display_name"`
	Description    string           `json:"description,omitempty"`
	Icon           string           `json:"icon,omitempty"`
	Color          string           `json:"color,omitempty"`
	IconURL        string           `json:"icon_url,omitempty"`
	IconUpdatedAt  *time.Time       `json:"icon_updated_at,omitempty"`
	AccountLabel   string           `json:"account_label,omitempty"`
	AllowPrivateIP bool             `json:"allow_private_ip,omitempty"`
	IsEnabled      bool             `json:"is_enabled"`
}

type BotConnectorsResponse struct {
	BotID      string                `json:"bot_id"`
	Connectors []BotConnectorItemDTO `json:"connectors"`
}

type UpdateBotConnectorRequest struct {
	IsEnabled bool `json:"is_enabled"`
}

// ToolApprovalStatus enumerates the 7-state write-tool confirmation lifecycle.
type ToolApprovalStatus string

const (
	ToolApprovalPending   ToolApprovalStatus = "pending"
	ToolApprovalExecuting ToolApprovalStatus = "executing"
	ToolApprovalSucceeded ToolApprovalStatus = "succeeded"
	ToolApprovalFailed    ToolApprovalStatus = "failed"
	ToolApprovalCanceled  ToolApprovalStatus = "canceled"
	ToolApprovalExpired   ToolApprovalStatus = "expired"
	ToolApprovalStopped   ToolApprovalStatus = "stopped"
)

type ToolApprovalRiskLevel string

const (
	ToolApprovalRiskWrite       ToolApprovalRiskLevel = "write"
	ToolApprovalRiskDestructive ToolApprovalRiskLevel = "destructive"
)

type ToolApprovalSource string

const (
	ToolApprovalSourceChat      ToolApprovalSource = "chat"
	ToolApprovalSourceScheduled ToolApprovalSource = "scheduled"
)

type ToolApprovalFieldDTO struct {
	Label      string `json:"label"`
	Value      string `json:"value"`
	Expandable bool   `json:"expandable,omitempty"`
}

const (
	RememberForTurnScopeNone     = "none"
	RememberForTurnScopeSameTool = "same_tool"
)

type ToolApprovalDTO struct {
	ID                   string                 `json:"id"`
	OperationID          string                 `json:"operation_id"`
	BotID                string                 `json:"bot_id"`
	MessageID            string                 `json:"message_id"`
	RunID                *string                `json:"run_id,omitempty"`
	Source               ToolApprovalSource     `json:"source"`
	SourceKey            string                 `json:"source_key"`
	ServiceLabel         string                 `json:"service_label"`
	Icon                 string                 `json:"icon,omitempty"`
	Color                string                 `json:"color,omitempty"`
	ConnectorIconURL     string                 `json:"connector_icon_url,omitempty"`
	ToolCallID           string                 `json:"tool_call_id"`
	ToolName             string                 `json:"tool_name"`
	HumanTitle           string                 `json:"human_title"`
	HumanFields          []ToolApprovalFieldDTO `json:"human_fields"`
	RiskLevel            ToolApprovalRiskLevel  `json:"risk_level"`
	AllowRememberForTurn bool                   `json:"allow_remember_for_turn"`
	Status               ToolApprovalStatus     `json:"status"`
	ResultSummary        string                 `json:"result_summary,omitempty"`
	ErrorMessage         string                 `json:"error_message,omitempty"`
	DecidedVia           string                 `json:"decided_via,omitempty"`
	DecidedByMessageID   *string                `json:"decided_by_message_id,omitempty"`
	CancelReason         string                 `json:"cancel_reason,omitempty"`
	ExecutionTarget      string                 `json:"execution_target,omitempty"`
	ClientInstanceID     string                 `json:"client_instance_id,omitempty"`
	TargetDeviceName     string                 `json:"target_device_name,omitempty"`
	DiffPreview          string                 `json:"diff_preview,omitempty"`
	RevealPath           string                 `json:"reveal_path,omitempty"`
	UIMeta               map[string]any         `json:"ui_meta,omitempty"`
	DecidedAt            *time.Time             `json:"decided_at,omitempty"`
	ExpiresAt            time.Time              `json:"expires_at"`
	CreatedAt            time.Time              `json:"created_at"`
	UpdatedAt            time.Time              `json:"updated_at"`
}

type ApproveToolApprovalRequest struct {
	RememberForTurnScope string `json:"remember_for_turn_scope,omitempty"`
	RememberForTurn      bool   `json:"remember_for_turn,omitempty"`
}

type ApprovalDecisionResponse struct {
	Approval ToolApprovalDTO `json:"approval"`
	RunID    string          `json:"run_id,omitempty"`
}

type ListBotApprovalsResponse struct {
	Approvals []ToolApprovalDTO `json:"approvals"`
}
