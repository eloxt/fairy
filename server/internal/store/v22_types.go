package store

import (
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

type OAuthApp struct {
	Provider        protocol.OAuthProvider
	ClientID        string
	ClientSecretEnc string
	IsEnabled       bool
	UpdatedBy       *string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

type OAuthState struct {
	StateHash       string
	UserID          string
	Provider        string
	ConnectorKeys   []string
	MCPServerID     *string
	CodeVerifierEnc string
	ExpiresAt       time.Time
	ConsumedAt      *time.Time
	CreatedAt       time.Time
}

type UserOAuthConnection struct {
	ID              string
	UserID          string
	Provider        protocol.OAuthProvider
	ConnectorKey    protocol.OAuthConnectorKey
	AccountLabel    string
	Scopes          []string
	AccessTokenEnc  string
	RefreshTokenEnc string
	TokenExpiresAt  *time.Time
	Status          protocol.OAuthConnectionStatus
	LastError       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

type MCPServer struct {
	ID              string
	Scope           protocol.MCPScope
	OwnerUserID     *string
	Name            string
	Description     string
	EndpointURL     string
	Transport       protocol.MCPTransport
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
	return protocol.ToolApprovalDTO{
		ID:                   a.ID,
		OperationID:          a.OperationID,
		BotID:                a.BotID,
		MessageID:            a.MessageID,
		RunID:                runID,
		Source:               a.Source,
		SourceKey:            a.SourceKey,
		ServiceLabel:         a.ServiceLabel,
		ToolCallID:           a.ToolCallID,
		ToolName:             a.ToolName,
		HumanTitle:           a.HumanTitle,
		HumanFields:          fields,
		RiskLevel: a.RiskLevel,
		AllowRememberForTurn: a.RiskLevel == protocol.ToolApprovalRiskWrite &&
			a.Source != protocol.ToolApprovalSourceScheduled &&
			a.ToolName != "shell_exec",
		Status: a.Status,
		ResultSummary:        a.ResultSummary,
		ErrorMessage:         a.ErrorMessage,
		DecidedVia:           a.DecidedVia,
		DecidedByMessageID:   decidedByMsgID,
		CancelReason:         a.CancelReason,
		ExecutionTarget:      a.ExecutionTarget,
		ClientInstanceID:     a.ClientInstanceID,
		DiffPreview:          a.DiffPreview,
		RevealPath:           a.RevealPath,
		UIMeta:               cloneAnyMap(a.UIMeta),
		DecidedAt:            decidedAt,
		ExpiresAt:            a.ExpiresAt,
		CreatedAt:            a.CreatedAt,
		UpdatedAt:            a.UpdatedAt,
	}
}
