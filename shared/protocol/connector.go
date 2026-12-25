package protocol

import "time"

// OAuthProvider enumerates admin-configured OAuth applications.
type OAuthProvider string

const (
	OAuthProviderGoogle OAuthProvider = "google"
	OAuthProviderNotion OAuthProvider = "notion"
	OAuthProviderGitHub OAuthProvider = "github"
)

func (p OAuthProvider) IsValid() bool {
	return p == OAuthProviderGoogle || p == OAuthProviderNotion || p == OAuthProviderGitHub
}

// OAuthConnectorKey enumerates user-level curated OAuth connector rows.
type OAuthConnectorKey string

const (
	ConnectorGoogleCalendar OAuthConnectorKey = "google_calendar"
	ConnectorGoogleGmail    OAuthConnectorKey = "google_gmail"
	ConnectorGoogleAll      OAuthConnectorKey = "google_all" // start-only shortcut authorizing both calendar & gmail
	ConnectorNotion         OAuthConnectorKey = "notion"
	ConnectorGitHub         OAuthConnectorKey = "github"
)

func (k OAuthConnectorKey) IsStoredConnector() bool {
	switch k {
	case ConnectorGoogleCalendar, ConnectorGoogleGmail, ConnectorNotion, ConnectorGitHub:
		return true
	default:
		return false
	}
}

func (k OAuthConnectorKey) Provider() OAuthProvider {
	switch k {
	case ConnectorGoogleCalendar, ConnectorGoogleGmail, ConnectorGoogleAll:
		return OAuthProviderGoogle
	case ConnectorNotion:
		return OAuthProviderNotion
	case ConnectorGitHub:
		return OAuthProviderGitHub
	default:
		return ""
	}
}

func (k OAuthConnectorKey) SourceKey() string {
	return "oauth:" + string(k)
}

type OAuthConnectionStatus string

const (
	OAuthStatusConnected    OAuthConnectionStatus = "connected"
	OAuthStatusNeedsReauth  OAuthConnectionStatus = "needs_reauth"
	OAuthStatusDisconnected OAuthConnectionStatus = "disconnected"
)

type MCPScope string

const (
	MCPScopeGlobal MCPScope = "global"
	MCPScopeUser   MCPScope = "user"
)

type MCPTransport string

const (
	MCPTransportStreamableHTTP MCPTransport = "streamable_http"
	MCPTransportSSE            MCPTransport = "sse"
)

func (t MCPTransport) IsValid() bool {
	return t == MCPTransportStreamableHTTP || t == MCPTransportSSE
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

type AdminOAuthAppDTO struct {
	Provider           OAuthProvider `json:"provider"`
	DisplayName        string        `json:"display_name"`
	ClientID           string        `json:"client_id"`
	HasClientSecret    bool          `json:"has_client_secret"`
	ClientSecretMasked string        `json:"client_secret_masked,omitempty"`
	CallbackURL        string        `json:"callback_url"`
	IsEnabled          bool          `json:"is_enabled"`
	UpdatedAt          *time.Time    `json:"updated_at,omitempty"`
}

type AdminOAuthAppsResponse struct {
	Apps []AdminOAuthAppDTO `json:"apps"`
}

type UpsertOAuthAppRequest struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
	IsEnabled    bool   `json:"is_enabled"`
}

type PersonalMCPPolicyDTO struct {
	AllowPersonalMCP bool `json:"allow_personal_mcp"`
	MaxPerUser       int  `json:"max_per_user"`
}

type MCPServerDTO struct {
	ID               string       `json:"id"`
	Scope            MCPScope     `json:"scope"`
	Name             string       `json:"name"`
	Description      string       `json:"description"`
	EndpointURL      string       `json:"endpoint_url"`
	Transport        MCPTransport `json:"transport"`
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

type CreateMCPServerRequest struct {
	Name           string            `json:"name"`
	Description    string            `json:"description,omitempty"`
	EndpointURL    string            `json:"endpoint_url"`
	Transport      MCPTransport      `json:"transport,omitempty"`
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
	ConnectorKey OAuthConnectorKey     `json:"connector_key"`
	Provider     OAuthProvider         `json:"provider"`
	SourceKey    string                `json:"source_key"`
	DisplayName  string                `json:"display_name"`
	Description  string                `json:"description"`
	Status       OAuthConnectionStatus `json:"status"`
	AccountLabel string                `json:"account_label,omitempty"`
	LastError    string                `json:"last_error,omitempty"`
	UpdatedAt    *time.Time            `json:"updated_at,omitempty"`
}

type ConnectionsOverviewResponse struct {
	OAuthConnectors     []UserOAuthConnectorItemDTO `json:"oauth_connectors"`
	CanConnectGoogleAll bool                        `json:"can_connect_google_all"`
	SharedMCPServers    []MCPServerDTO              `json:"shared_mcp_servers"`
	PersonalMCPServers  []MCPServerDTO              `json:"personal_mcp_servers"`
	PersonalPolicy      PersonalMCPPolicyDTO        `json:"personal_policy"`
}

type StartOAuthResponse struct {
	AuthorizeURL  string              `json:"authorize_url"`
	Provider      OAuthProvider       `json:"provider"`
	ConnectorKeys []OAuthConnectorKey `json:"connector_keys"`
	ExpiresAt     time.Time           `json:"expires_at"`
}

type BotConnectorKind string

const (
	BotConnectorKindOAuth     BotConnectorKind = "oauth"
	BotConnectorKindMCPGlobal BotConnectorKind = "mcp_global"
	BotConnectorKindMCPUser   BotConnectorKind = "mcp_user"
)

type BotConnectorItemDTO struct {
	SourceKey    string           `json:"source_key"`
	Kind         BotConnectorKind `json:"kind"`
	DisplayName  string           `json:"display_name"`
	Description  string           `json:"description,omitempty"`
	AccountLabel string           `json:"account_label,omitempty"`
	IsEnabled    bool             `json:"is_enabled"`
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
	ToolCallID           string                 `json:"tool_call_id"`
	ToolName             string                 `json:"tool_name"`
	HumanTitle           string                 `json:"human_title"`
	HumanFields          []ToolApprovalFieldDTO `json:"human_fields"`
	RiskLevel            ToolApprovalRiskLevel  `json:"risk_level"`
	AllowRememberForTurn bool                   `json:"allow_remember_for_turn,omitempty"`
	Status               ToolApprovalStatus     `json:"status"`
	ResultSummary        string                 `json:"result_summary,omitempty"`
	ErrorMessage         string                 `json:"error_message,omitempty"`
	DecidedVia           string                 `json:"decided_via,omitempty"`
	DecidedByMessageID   *string                `json:"decided_by_message_id,omitempty"`
	CancelReason         string                 `json:"cancel_reason,omitempty"`
	ExecutionTarget      string                 `json:"execution_target,omitempty"`
	ClientInstanceID     string                 `json:"client_instance_id,omitempty"`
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
