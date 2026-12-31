package store

import (
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

const SettingKeyEmailPolicy = "email_policy"

type UserEmailAccount struct {
	ID                  string
	UserID              string
	ProviderPreset      string
	DisplayName         string
	EmailAddress        string
	Username            string
	PasswordEnc         string
	IMAPHost            string
	IMAPPort            int
	IMAPTLSMode         protocol.EmailTLSMode
	SendEnabled         bool
	SMTPHost            string
	SMTPPort            int
	SMTPTLSMode         protocol.EmailTLSMode
	SMTPUsername        string
	SMTPPasswordEnc     string
	AllowPrivateIP      bool
	IsDefault           bool
	Status              protocol.EmailAccountStatus
	LastError           string
	ConsecutiveFailures int
	AutomationCount     int
	LastTestedAt        *time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

func (a UserEmailAccount) ToDTO() protocol.EmailAccountDTO {
	var testedAt *time.Time
	if a.LastTestedAt != nil {
		t := a.LastTestedAt.UTC()
		testedAt = &t
	}
	return protocol.EmailAccountDTO{
		ID:                  a.ID,
		ProviderPreset:      a.ProviderPreset,
		DisplayName:         a.DisplayName,
		EmailAddress:        a.EmailAddress,
		Username:            a.Username,
		HasPassword:         strings.TrimSpace(a.PasswordEnc) != "",
		IMAPHost:            a.IMAPHost,
		IMAPPort:            a.IMAPPort,
		IMAPTLSMode:         a.IMAPTLSMode,
		SendEnabled:         a.SendEnabled,
		SMTPHost:            a.SMTPHost,
		SMTPPort:            a.SMTPPort,
		SMTPTLSMode:         a.SMTPTLSMode,
		SMTPUsername:        a.SMTPUsername,
		HasSMTPPassword:     strings.TrimSpace(a.SMTPPasswordEnc) != "",
		AllowPrivateIP:      a.AllowPrivateIP,
		IsDefault:           a.IsDefault,
		Status:              a.Status,
		LastError:           a.LastError,
		ConsecutiveFailures: a.ConsecutiveFailures,
		AutomationCount:     a.AutomationCount,
		LastTestedAt:        testedAt,
		CreatedAt:           a.CreatedAt,
		UpdatedAt:           a.UpdatedAt,
	}
}

type EmailSendReceiptStatus string

const (
	EmailSendReceiptSending EmailSendReceiptStatus = "sending"
	EmailSendReceiptSent    EmailSendReceiptStatus = "sent"
	EmailSendReceiptFailed  EmailSendReceiptStatus = "failed"
	EmailSendReceiptUnknown EmailSendReceiptStatus = "unknown"
)

type EmailSendReceipt struct {
	OperationID      string
	UserID           string
	AccountID        *string
	SMTPMessageID    string
	RecipientSummary string
	SubjectPreview   string
	Status           EmailSendReceiptStatus
	ErrorMessage     string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// --- V4.3 Phase 2: Folder Cursors, Email Automations & Run Deduplication ---

type EmailFolderCursor struct {
	ID                  string
	AccountID           string
	Folder              string
	UIDValidity         int64
	LastSeenUID         int64
	Initialized         bool
	PollIntervalSeconds int
	NextPollAt          time.Time
	LockedUntil         *time.Time
	LockedBy            string
	ConsecutiveErrors   int
	LastError           string
	LastPolledAt        *time.Time
	LastNewMailAt       *time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

type EmailAutomation struct {
	ID                  string
	UserID              string
	BotID               string
	BotName             string
	AccountID           string
	AccountEmail        string
	Title               string
	Folder              string
	FromFilters         []string
	SubjectContains     []string
	ConditionPrompt     string
	Instruction         string
	SilentIfNoChange    bool
	Status              protocol.EmailAutomationStatus
	PauseReason         protocol.EmailAutomationPauseReason
	UnreadStreak        int
	ConsecutiveFailures int
	LastCheckStatus     string
	LastTriggeredAt     *time.Time
	LastCheckedAt       *time.Time
	CreatedBy           string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

func (a EmailAutomation) ToDTO() protocol.EmailAutomationDTO {
	fromFilters := make([]string, len(a.FromFilters))
	copy(fromFilters, a.FromFilters)
	subjFilters := make([]string, len(a.SubjectContains))
	copy(subjFilters, a.SubjectContains)
	var lastTrig, lastChk *time.Time
	if a.LastTriggeredAt != nil {
		t := a.LastTriggeredAt.UTC()
		lastTrig = &t
	}
	if a.LastCheckedAt != nil {
		t := a.LastCheckedAt.UTC()
		lastChk = &t
	}
	return protocol.EmailAutomationDTO{
		ID:                  a.ID,
		BotID:               a.BotID,
		BotName:             a.BotName,
		AccountID:           a.AccountID,
		AccountEmail:        a.AccountEmail,
		Title:               a.Title,
		Folder:              a.Folder,
		FromFilters:         fromFilters,
		SubjectContains:     subjFilters,
		ConditionPrompt:     a.ConditionPrompt,
		Instruction:         a.Instruction,
		SilentIfNoChange:    a.SilentIfNoChange,
		Status:              a.Status,
		PauseReason:         a.PauseReason,
		UnreadStreak:        a.UnreadStreak,
		ConsecutiveFailures: a.ConsecutiveFailures,
		LastCheckStatus:     a.LastCheckStatus,
		LastTriggeredAt:     lastTrig,
		LastCheckedAt:       lastChk,
		CreatedBy:           a.CreatedBy,
		CreatedAt:           a.CreatedAt,
		UpdatedAt:           a.UpdatedAt,
	}
}

type EmailAutomationFilter struct {
	UserID        string
	BotID         *string
	AccountID     *string
	IncludePaused bool
}

type EmailAutomationRunStage string

const (
	EmailRunStageClaimed        EmailAutomationRunStage = "claimed"
	EmailRunStageHardFiltered   EmailAutomationRunStage = "hard_filtered"
	EmailRunStageGateRejected   EmailAutomationRunStage = "gate_rejected"
	EmailRunStageAgentRunning   EmailAutomationRunStage = "agent_running"
	EmailRunStageTriggered      EmailAutomationRunStage = "triggered"
	EmailRunStageSilentNoOutput EmailAutomationRunStage = "silent_no_output"
	EmailRunStageFailed         EmailAutomationRunStage = "failed"
)

type EmailAutomationRun struct {
	ID                 string
	AutomationID       string
	UserID             string
	BotID              string
	AccountID          string
	UIDValidity        int64
	EmailUID           int64
	MessageIDHeader    string
	SenderAddress      string
	SubjectPreview     string
	StageReached       EmailAutomationRunStage
	DecisionConfidence *float64
	AssistantMessageID *string
	ErrorMessage       string
	CreatedAt          time.Time
	FinishedAt         *time.Time
}
