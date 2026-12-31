package push

import (
	"context"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
)

const (
	EventScheduleTriggered        = "schedule_triggered"
	EventEmailAutomationTriggered = "email_automation_triggered"
	EventRunFinished              = "run_finished"
	EventApprovalRequired         = "approval_required"
	EventQuestionRequired         = "question_required"
	EventBrowserHandoffRequired   = "browser_handoff_required"

	CategoryApproval = "FAIRY_APPROVAL"
)

// Notification describes a single push event to fan out across a user's eligible mobile devices.
type Notification struct {
	UserID     string
	EventType  string
	BotID      string
	BotName    string
	MessageID   string
	ApprovalID  string
	QuestionID  string
	HandoffID   string
	HandoffKind string
	Title       string
	Body       string
	Category        string
	CollapseID      string
	Expiration      *time.Time
	renderForLocale func(locale string) (title string, body string)
}

// SendResult captures the outcome of a single push provider delivery attempt.
type SendResult struct {
	StatusCode       int
	Reason           string
	PermanentInvalid bool
	Err              error
}

// PlatformSender delivers a notification to a single device token on a specific mobile platform.
type PlatformSender interface {
	Platform() string
	Send(ctx context.Context, tok store.UserPushToken, msg Notification, badge int) SendResult
}

// MobileForegroundCacheKey returns the StateCache key tracking whether a mobile session
// currently holds an active foreground /v1/sync/events SSE stream.
func MobileForegroundCacheKey(userID, sessionID string) string {
	return "fairy:mobile:fg_sse:" + userID + ":" + sessionID
}

// NoopSender silently drops push requests when credentials are not configured.
type NoopSender struct {
	platform string
}

func NewNoopSender(platform string) *NoopSender {
	return &NoopSender{platform: platform}
}

func (n *NoopSender) Platform() string { return n.platform }

func (n *NoopSender) Send(_ context.Context, _ store.UserPushToken, _ Notification, _ int) SendResult {
	return SendResult{StatusCode: 200}
}

// FCMSender is a reserved no-op placeholder for future Android FCM integration.
type FCMSender struct{}

func NewFCMSender() *FCMSender { return &FCMSender{} }

func (f *FCMSender) Platform() string { return "android" }

func (f *FCMSender) Send(_ context.Context, _ store.UserPushToken, _ Notification, _ int) SendResult {
	return SendResult{StatusCode: 200}
}
