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
