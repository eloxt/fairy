package protocol

import "time"

type EmailTLSMode string

const (
	EmailTLSModeTLS      EmailTLSMode = "tls"
	EmailTLSModeStartTLS EmailTLSMode = "starttls"
)

type EmailAccountStatus string

const (
	EmailAccountStatusConnected   EmailAccountStatus = "connected"
	EmailAccountStatusNeedsReauth EmailAccountStatus = "needs_reauth"
	EmailAccountStatusError       EmailAccountStatus = "error"
	EmailAccountStatusDisabled    EmailAccountStatus = "disabled"
)

// ToolDisallowsRememberForTurn reports whether a write/exec tool must NEVER allow
// "remember for this turn" auto-approval (even when its risk_level is "write").
func ToolDisallowsRememberForTurn(toolName string) bool {
	switch toolName {
	case "shell_exec", "email_send", "browser_upload_file":
		return true
	default:
		return false
	}
}

type EmailProviderPresetDTO struct {
	PresetID       string       `json:"preset_id"`
	NameZH         string       `json:"name_zh"`
	NameEN         string       `json:"name_en"`
	Domains        []string     `json:"domains"`
	IMAPHost       string       `json:"imap_host"`
	IMAPPort       int          `json:"imap_port"`
	IMAPTLSMode    EmailTLSMode `json:"imap_tls_mode"`
	SMTPHost       string       `json:"smtp_host"`
	SMTPPort       int          `json:"smtp_port"`
	SMTPTLSMode    EmailTLSMode `json:"smtp_tls_mode"`
	AuthHintZH     string       `json:"auth_hint_zh"`
	AuthHintEN     string       `json:"auth_hint_en"`
	RequiresIMAPID bool         `json:"requires_imap_id,omitempty"`
}

type ListEmailPresetsResponse struct {
	Presets []EmailProviderPresetDTO `json:"presets"`
}

// EmailAccountDTO represents a user's hosted IMAP/SMTP email account.
// It NEVER carries plaintext or encrypted passwords.
type EmailAccountDTO struct {
	ID                  string             `json:"id"`
	ProviderPreset      string             `json:"provider_preset"`
	DisplayName         string             `json:"display_name"`
	EmailAddress        string             `json:"email_address"`
	Username            string             `json:"username"`
	HasPassword         bool               `json:"has_password"`
	IMAPHost            string             `json:"imap_host"`
	IMAPPort            int                `json:"imap_port"`
	IMAPTLSMode         EmailTLSMode       `json:"imap_tls_mode"`
	SendEnabled         bool               `json:"send_enabled"`
	SMTPHost            string             `json:"smtp_host"`
	SMTPPort            int                `json:"smtp_port"`
	SMTPTLSMode         EmailTLSMode       `json:"smtp_tls_mode"`
	SMTPUsername        string             `json:"smtp_username,omitempty"`
	HasSMTPPassword     bool               `json:"has_smtp_password"`
	AllowPrivateIP      bool               `json:"allow_private_ip"`
	IsDefault           bool               `json:"is_default"`
	Status              EmailAccountStatus `json:"status"`
	LastError           string             `json:"last_error,omitempty"`
	ConsecutiveFailures int                `json:"consecutive_failures"`
	AutomationCount     int                `json:"automation_count"`
	LastTestedAt        *time.Time         `json:"last_tested_at,omitempty"`
	CreatedAt           time.Time          `json:"created_at"`
	UpdatedAt           time.Time          `json:"updated_at"`
}

type ListEmailAccountsResponse struct {
	EmailAccounts []EmailAccountDTO `json:"email_accounts"`
	MaxPerUser    int               `json:"max_per_user"`
}

type CreateEmailAccountRequest struct {
	ProviderPreset string       `json:"provider_preset,omitempty"`
	DisplayName    string       `json:"display_name,omitempty"`
	EmailAddress   string       `json:"email_address"`
	Username       string       `json:"username,omitempty"`
	Password       string       `json:"password"`
	IMAPHost       string       `json:"imap_host,omitempty"`
	IMAPPort       int          `json:"imap_port,omitempty"`
	IMAPTLSMode    EmailTLSMode `json:"imap_tls_mode,omitempty"`
	SendEnabled    *bool        `json:"send_enabled,omitempty"`
	SMTPHost       string       `json:"smtp_host,omitempty"`
	SMTPPort       int          `json:"smtp_port,omitempty"`
	SMTPTLSMode    EmailTLSMode `json:"smtp_tls_mode,omitempty"`
	SMTPUsername   string       `json:"smtp_username,omitempty"`
	SMTPPassword   string       `json:"smtp_password,omitempty"`
	AllowPrivateIP bool         `json:"allow_private_ip,omitempty"`
	IsDefault      bool         `json:"is_default,omitempty"`
	SkipTest       bool         `json:"skip_test,omitempty"`
}

type UpdateEmailAccountRequest struct {
	ProviderPreset *string             `json:"provider_preset,omitempty"`
	DisplayName    *string             `json:"display_name,omitempty"`
	EmailAddress   *string             `json:"email_address,omitempty"`
	Username       *string             `json:"username,omitempty"`
	Password       *string             `json:"password,omitempty"`
	IMAPHost       *string             `json:"imap_host,omitempty"`
	IMAPPort       *int                `json:"imap_port,omitempty"`
	IMAPTLSMode    *EmailTLSMode       `json:"imap_tls_mode,omitempty"`
	SendEnabled    *bool               `json:"send_enabled,omitempty"`
	SMTPHost       *string             `json:"smtp_host,omitempty"`
	SMTPPort       *int                `json:"smtp_port,omitempty"`
	SMTPTLSMode    *EmailTLSMode       `json:"smtp_tls_mode,omitempty"`
	SMTPUsername      *string             `json:"smtp_username,omitempty"`
	SMTPPassword      *string             `json:"smtp_password,omitempty"`
	ClearSMTPPassword *bool               `json:"clear_smtp_password,omitempty"`
	AllowPrivateIP *bool               `json:"allow_private_ip,omitempty"`
	IsDefault      *bool               `json:"is_default,omitempty"`
	Status         *EmailAccountStatus `json:"status,omitempty"`
}

type TestEmailAccountRequest struct {
	AccountID      string       `json:"account_id,omitempty"`
	ProviderPreset string       `json:"provider_preset,omitempty"`
	EmailAddress   string       `json:"email_address"`
	Username       string       `json:"username,omitempty"`
	Password       string       `json:"password,omitempty"`
	IMAPHost       string       `json:"imap_host,omitempty"`
	IMAPPort       int          `json:"imap_port,omitempty"`
	IMAPTLSMode    EmailTLSMode `json:"imap_tls_mode,omitempty"`
	SendEnabled    *bool        `json:"send_enabled,omitempty"`
	SMTPHost       string       `json:"smtp_host,omitempty"`
	SMTPPort       int          `json:"smtp_port,omitempty"`
	SMTPTLSMode    EmailTLSMode `json:"smtp_tls_mode,omitempty"`
	SMTPUsername   string       `json:"smtp_username,omitempty"`
	SMTPPassword   string       `json:"smtp_password,omitempty"`
	AllowPrivateIP bool         `json:"allow_private_ip,omitempty"`
}

type TestEmailAccountResponse struct {
	OK            bool   `json:"ok"`
	IMAPOK        bool   `json:"imap_ok"`
	SMTPOK        bool   `json:"smtp_ok"`
	SMTPSkipped   bool   `json:"smtp_skipped,omitempty"`
	IMAPLatencyMs int64  `json:"imap_latency_ms,omitempty"`
	SMTPLatencyMs int64  `json:"smtp_latency_ms,omitempty"`
	FolderCount   int    `json:"folder_count,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	Message       string `json:"message,omitempty"`
}

// --- V4.3 Phase 2: Email-Arrival Automation DTOs ---

type EmailAutomationStatus string

const (
	EmailAutomationStatusActive EmailAutomationStatus = "active"
	EmailAutomationStatusPaused EmailAutomationStatus = "paused"
)

type EmailAutomationPauseReason string

const (
	EmailAutomationPauseNone                EmailAutomationPauseReason = ""
	EmailAutomationPauseUserPaused          EmailAutomationPauseReason = "user_paused"
	EmailAutomationPauseUnreadSpendGuard    EmailAutomationPauseReason = "unread_spend_guard"
	EmailAutomationPauseConsecutiveFailures EmailAutomationPauseReason = "consecutive_failures"
	EmailAutomationPauseAccountError        EmailAutomationPauseReason = "account_error"
)

type EmailAutomationDTO struct {
	ID                  string                     `json:"id"`
	BotID               string                     `json:"bot_id"`
	BotName             string                     `json:"bot_name,omitempty"`
	AccountID           string                     `json:"account_id"`
	AccountEmail        string                     `json:"account_email,omitempty"`
	Title               string                     `json:"title"`
	Folder              string                     `json:"folder"`
	FromFilters         []string                   `json:"from_filters"`
	SubjectContains     []string                   `json:"subject_contains"`
	ConditionPrompt     string                     `json:"condition_prompt,omitempty"`
	Instruction         string                     `json:"instruction"`
	SilentIfNoChange    bool                       `json:"silent_if_no_change"`
	Status              EmailAutomationStatus      `json:"status"`
	PauseReason         EmailAutomationPauseReason `json:"pause_reason,omitempty"`
	UnreadStreak        int                        `json:"unread_streak"`
	ConsecutiveFailures int                        `json:"consecutive_failures"`
	LastCheckStatus     string                     `json:"last_check_status,omitempty"`
	LastTriggeredAt     *time.Time                 `json:"last_triggered_at,omitempty"`
	LastCheckedAt       *time.Time                 `json:"last_checked_at,omitempty"`
	CreatedBy           string                     `json:"created_by,omitempty"`
	CreatedAt           time.Time                  `json:"created_at"`
	UpdatedAt           time.Time                  `json:"updated_at"`
}

type CreateEmailAutomationRequest struct {
	BotID            string   `json:"bot_id"`
	AccountID        string   `json:"account_id,omitempty"`
	Title            string   `json:"title"`
	Folder           string   `json:"folder,omitempty"`
	FromFilters      []string `json:"from_filters,omitempty"`
	SubjectContains  []string `json:"subject_contains,omitempty"`
	ConditionPrompt  string   `json:"condition_prompt,omitempty"`
	Instruction      string   `json:"instruction"`
	SilentIfNoChange bool     `json:"silent_if_no_change,omitempty"`
	CreatedBy        string   `json:"created_by,omitempty"`
}

type UpdateEmailAutomationRequest struct {
	Title            *string                `json:"title,omitempty"`
	Folder           *string                `json:"folder,omitempty"`
	FromFilters      *[]string              `json:"from_filters,omitempty"`
	SubjectContains  *[]string              `json:"subject_contains,omitempty"`
	ConditionPrompt  *string                `json:"condition_prompt,omitempty"`
	Instruction      *string                `json:"instruction,omitempty"`
	SilentIfNoChange *bool                  `json:"silent_if_no_change,omitempty"`
	Status           *EmailAutomationStatus `json:"status,omitempty"`
}

type ListEmailAutomationsResponse struct {
	Active []EmailAutomationDTO `json:"active"`
	Paused []EmailAutomationDTO `json:"paused"`
}

type EmailAutomationUpdatedEventData struct {
	AutomationID string              `json:"automation_id"`
	BotID        string              `json:"bot_id"`
	Deleted      bool                `json:"deleted,omitempty"`
	Automation   *EmailAutomationDTO `json:"automation,omitempty"`
}
