package store

import (
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// BrowserHandoff persists a human-in-the-loop pause triggered by browser_request_human.
// ContinuationStateEnc is strictly server-internal (encrypted with SecretBox) and never serialized into DTOs.
type BrowserHandoff struct {
	ID                   string
	UserID               string
	BotID                string
	MessageID            string
	RunID                *string
	ResumeRunID          *string
	ToolCallID           string
	ClientInstanceID     string
	DeviceName           string
	Kind                 protocol.BrowserHandoffKind
	Reason               string
	URLAtPause           string
	TabID                string
	SessionEpoch         int
	Status               protocol.BrowserHandoffStatus
	ContinuationStateEnc string
	ExpiresAt            time.Time
	ResumedAt            *time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

func (h BrowserHandoff) ToDTO() protocol.BrowserHandoffDTO {
	var runID *string
	if h.RunID != nil && *h.RunID != "" {
		v := *h.RunID
		runID = &v
	}
	var resumeRunID *string
	if h.ResumeRunID != nil && *h.ResumeRunID != "" {
		v := *h.ResumeRunID
		resumeRunID = &v
	}
	var resumedAt *time.Time
	if h.ResumedAt != nil && !h.ResumedAt.IsZero() {
		t := h.ResumedAt.UTC()
		resumedAt = &t
	}
	return protocol.BrowserHandoffDTO{
		ID:               h.ID,
		BotID:            h.BotID,
		MessageID:        h.MessageID,
		RunID:            runID,
		ResumeRunID:      resumeRunID,
		ToolCallID:       h.ToolCallID,
		ClientInstanceID: h.ClientInstanceID,
		DeviceName:       h.DeviceName,
		Kind:             h.Kind,
		Reason:           h.Reason,
		URLAtPause:       h.URLAtPause,
		TabID:            h.TabID,
		SessionEpoch:     h.SessionEpoch,
		Status:           h.Status,
		ExpiresAt:        h.ExpiresAt.UTC(),
		ResumedAt:        resumedAt,
		CreatedAt:        h.CreatedAt.UTC(),
		UpdatedAt:        h.UpdatedAt.UTC(),
	}
}
