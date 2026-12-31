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
	SMTPHost            string
	SMTPPort            int
	SMTPTLSMode         protocol.EmailTLSMode
	AllowPrivateIP      bool
	IsDefault           bool
	Status              protocol.EmailAccountStatus
	LastError           string
	ConsecutiveFailures int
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
		ID:             a.ID,
		ProviderPreset: a.ProviderPreset,
		DisplayName:    a.DisplayName,
		EmailAddress:   a.EmailAddress,
		Username:       a.Username,
		HasPassword:    strings.TrimSpace(a.PasswordEnc) != "",
		IMAPHost:       a.IMAPHost,
		IMAPPort:       a.IMAPPort,
		IMAPTLSMode:    a.IMAPTLSMode,
		SMTPHost:       a.SMTPHost,
		SMTPPort:       a.SMTPPort,
		SMTPTLSMode:    a.SMTPTLSMode,
		AllowPrivateIP: a.AllowPrivateIP,
		IsDefault:      a.IsDefault,
		Status:         a.Status,
		LastError:      a.LastError,
		LastTestedAt:   testedAt,
		CreatedAt:      a.CreatedAt,
		UpdatedAt:      a.UpdatedAt,
	}
}

type EmailSendReceiptStatus string

const (
	EmailSendReceiptSending EmailSendReceiptStatus = "sending"
	EmailSendReceiptSent    EmailSendReceiptStatus = "sent"
	EmailSendReceiptFailed  EmailSendReceiptStatus = "failed"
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
