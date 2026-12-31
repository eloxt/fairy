package store

import (
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// OAuthConnectorApp represents an admin-configured dynamic Streamable HTTP MCP OAuth 2.1 connector app.
type OAuthConnectorApp struct {
	ID             string
	Name           string
	Description    string
	Icon           string
	Color          string
	IconUpdatedAt  *time.Time
	MCPEndpointURL string
	AllowPrivateIP bool
	ConfigMode     string // "auto" | "manual"

	// Manual / pre-registered client settings
	ManualClientID        string
	ManualClientSecretEnc string
	ManualAuthEndpoint    string
	ManualTokenEndpoint   string
	ManualScopes          []string

	// Dynamic Client Registration (RFC 7591) cached credentials
	DCRClientID         string
	DCRClientSecretEnc  string
	DCRClientAuthMethod string
	DCRRedirectURI      string
	DCRRegisteredAt     *time.Time
	DCRSecretExpiresAt  *time.Time

	// Auto-discovered OAuth 2.1 metadata (RFC 9728 PRM + RFC 8414 / OIDC AS)
	ResolvedResourceURL          string
	ResolvedIssuer               string
	ResolvedAuthEndpoint         string
	ResolvedTokenEndpoint        string
	ResolvedRegistrationEndpoint string
	ResolvedScopes               []string
	ResolvedAuthMethods          []string
	MetadataRefreshedAt          *time.Time

	// Governance & diagnostics
	ForceReadOnly  bool
	IsEnabled      bool
	SortOrder      int
	LastTestStatus string // "" | "ok" | "failed"
	LastTestError  string
	LastTestedAt   *time.Time

	CreatedBy *string
	UpdatedBy *string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// OAuthConnectorAppIcon stores the uploaded raster icon payload for an OAuth connector app.
type OAuthConnectorAppIcon struct {
	AppID       string
	ContentType string
	Data        []byte
	ETag        string
	UpdatedAt   time.Time
}

// OAuthConnectorAppDiscovery carries refreshed auto-discovery metadata and optional test status updates.
type OAuthConnectorAppDiscovery struct {
	ResolvedResourceURL          string
	ResolvedIssuer               string
	ResolvedAuthEndpoint         string
	ResolvedTokenEndpoint        string
	ResolvedRegistrationEndpoint string
	ResolvedScopes               []string
	ResolvedAuthMethods          []string
	MetadataRefreshedAt          *time.Time
	LastTestStatus               *string
	LastTestError                *string
	LastTestedAt                 *time.Time
}

// OAuthConnectorAppDCR carries RFC 7591 DCR cached credentials (empty ClientID clears cache).
type OAuthConnectorAppDCR struct {
	DCRClientID         string
	DCRClientSecretEnc  string
	DCRClientAuthMethod string
	DCRRedirectURI      string
	DCRRegisteredAt     *time.Time
	DCRSecretExpiresAt  *time.Time
}

type OAuthState struct {
	StateHash         string
	UserID            string
	AppID             string
	RedirectURI       string
	ResourceURL       string
	ExpectedIssuer    string
	TokenEndpoint     string
	ClientID          string
	ClientSecretEnc   string
	ClientAuthMethod  string
	CodeVerifierEnc   string
	Nonce             string
	Scopes            []string
	ClientPlatform    string
	MobileRedirectURI string
	ExpiresAt         time.Time
	ConsumedAt        *time.Time
	CreatedAt         time.Time
}

type UserOAuthConnection struct {
	ID              string
	UserID          string
	AppID           string
	Status          protocol.OAuthConnectionStatus
	AccountLabel    string
	AccessTokenEnc  string
	RefreshTokenEnc string
	TokenType       string
	Scopes          []string
	TokenExpiresAt  *time.Time
	DiscoveredTools []protocol.MCPToolMeta
	ToolCount       int
	ToolsTruncated  bool
	LastSyncedAt    *time.Time
	LastError       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

type MCPServer struct {
	ID              string
	Scope           protocol.MCPScope
	OwnerUserID     *string
	BotID           *string
	Name            string
	Description     string
	EndpointURL     string
	Transport       protocol.MCPTransport
	AllowPrivateIP  bool
	AuthType        protocol.MCPAuthType
	AuthHeaderName  string
	AuthSecretEnc   string
	ForceReadOnly   bool
	IsEnabled       bool
	DiscoveredTools []protocol.MCPToolMeta
	ToolCount       int
	LastSyncedAt    *time.Time
	LastError       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

type UserMCPPreference struct {
	UserID      string
	MCPServerID string
	IsEnabled   bool
	UpdatedAt   time.Time
}

type BotConnectorOverride struct {
	BotID     string
	UserID    string
	SourceKey string
	IsEnabled bool
	UpdatedAt time.Time
}

type ToolApproval struct {
	ID                   string
	OperationID          string
	UserID               string
	BotID                string
	MessageID            string
	RunID                *string
	Source               protocol.ToolApprovalSource
	SourceKey            string
	ServiceLabel         string
	ToolCallID           string
	ToolName             string
	HumanTitle           string
	HumanFields          []protocol.ToolApprovalFieldDTO
	RiskLevel            protocol.ToolApprovalRiskLevel
	ArgumentsEnc         string
	ContinuationStateEnc string
	Status               protocol.ToolApprovalStatus
	ResultSummary        string
	ErrorMessage         string
	DecidedBySessionID   *string
	DecidedVia           string
	DecidedByMessageID   *string
	CancelReason         string
	ExecutionTarget      string
	ClientInstanceID     string
	DiffPreview          string
	RevealPath           string
	UIMeta               map[string]any
	DecidedAt            *time.Time
	ExpiresAt            time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

func (a ToolApproval) ToDTO() protocol.ToolApprovalDTO {
	fields := make([]protocol.ToolApprovalFieldDTO, len(a.HumanFields))
	copy(fields, a.HumanFields)
	var runID *string
	if a.RunID != nil && *a.RunID != "" {
		v := *a.RunID
		runID = &v
	}
	var decidedByMsgID *string
	if a.DecidedByMessageID != nil && *a.DecidedByMessageID != "" {
		v := *a.DecidedByMessageID
		decidedByMsgID = &v
	}
	var decidedAt *time.Time
	if a.DecidedAt != nil {
		t := a.DecidedAt.UTC()
		decidedAt = &t
	}
	var icon, color, connectorIconURL, targetDeviceName string
	if a.UIMeta != nil {
		if v, ok := a.UIMeta["connector_icon"].(string); ok {
			icon = v
		}
		if v, ok := a.UIMeta["connector_color"].(string); ok {
			color = v
		}
		if v, ok := a.UIMeta["connector_icon_url"].(string); ok {
			connectorIconURL = v
		}
		if v, ok := a.UIMeta["target_device_name"].(string); ok {
			targetDeviceName = v
		}
	}
	taintedByWeb := false
	if a.UIMeta != nil {
		if v, ok := a.UIMeta["tainted_by_web"].(bool); ok && v {
			taintedByWeb = true
		}
	}
	return protocol.ToolApprovalDTO{
		ID:               a.ID,
		OperationID:      a.OperationID,
		BotID:            a.BotID,
		MessageID:        a.MessageID,
		RunID:            runID,
		Source:           a.Source,
		SourceKey:        a.SourceKey,
		ServiceLabel:     a.ServiceLabel,
		Icon:             icon,
		Color:            color,
		ConnectorIconURL: connectorIconURL,
		ToolCallID:   a.ToolCallID,
		ToolName:     a.ToolName,
		HumanTitle:   a.HumanTitle,
		HumanFields:  fields,
		RiskLevel:    a.RiskLevel,
		AllowRememberForTurn: a.RiskLevel == protocol.ToolApprovalRiskWrite &&
			a.Source != protocol.ToolApprovalSourceScheduled &&
			!protocol.ToolDisallowsRememberForTurn(a.ToolName) &&
			!taintedByWeb,
		Status:             a.Status,
		ResultSummary:      a.ResultSummary,
		ErrorMessage:       a.ErrorMessage,
		DecidedVia:         a.DecidedVia,
		DecidedByMessageID: decidedByMsgID,
		CancelReason:       a.CancelReason,
		ExecutionTarget:    a.ExecutionTarget,
		ClientInstanceID:   a.ClientInstanceID,
		TargetDeviceName:   targetDeviceName,
		DiffPreview:        a.DiffPreview,
		RevealPath:         a.RevealPath,
		UIMeta:             cloneAnyMap(a.UIMeta),
		DecidedAt:          decidedAt,
		ExpiresAt:          a.ExpiresAt,
		CreatedAt:          a.CreatedAt,
		UpdatedAt:          a.UpdatedAt,
	}
}
