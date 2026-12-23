package realtime

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// AuthState is the hot-cached user authentication state used to enforce instant revocation and status gates.
type AuthState struct {
	UserID       string              `json:"user_id"`
	Role         protocol.UserRole   `json:"role"`
	Status       protocol.UserStatus `json:"status"`
	TokenVersion int                 `json:"token_version"`
}

// Subscription represents an active subscription to a RealtimeBus channel.
type Subscription interface {
	Messages() <-chan []byte
	Close() error
}

// RealtimeBus provides pub/sub fan-out for user-level events, run SSE streams, and cancel signals.
type RealtimeBus interface {
	Publish(ctx context.Context, channel string, payload []byte) error
	Subscribe(ctx context.Context, channel string) (Subscription, error)
	Close() error
}

// StateCache provides hot caching for auth token versions, single-flight bot locks, and rate limiting.
type StateCache interface {
	GetAuthState(ctx context.Context, userID string) (*AuthState, bool, error)
	SetAuthState(ctx context.Context, state AuthState, ttl time.Duration) error
	DeleteAuthState(ctx context.Context, userID string) error

	// TokenVersion returns the cached token_version for uid if present.
	TokenVersion(ctx context.Context, userID string) (int, bool, error)

	// AcquireBotRunLock attempts to acquire a single-flight lease for a bot run.
	AcquireBotRunLock(ctx context.Context, botID, runID string, ttl time.Duration) (bool, error)
	RenewBotRunLock(ctx context.Context, botID, runID string, ttl time.Duration) (bool, error)
	ReleaseBotRunLock(ctx context.Context, botID, runID string) error

	// AllowRateLimit increments a fixed-window counter and returns whether the request is within limit.
	AllowRateLimit(ctx context.Context, key string, limit int, window time.Duration) (bool, int, error)

	Close() error
}

func UserEventsChannel(userID string) string {
	return fmt.Sprintf("fairy:user:%s:events", userID)
}

func RunStreamChannel(runID string) string {
	return fmt.Sprintf("fairy:run:%s:stream", runID)
}

func RunCancelChannel(runID string) string {
	return fmt.Sprintf("fairy:run:%s:cancel", runID)
}

func PublishUserEvent(ctx context.Context, bus RealtimeBus, evt protocol.UserEventEnvelope) error {
	if bus == nil {
		return nil
	}
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now().UTC()
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("marshal user event: %w", err)
	}
	return bus.Publish(ctx, UserEventsChannel(evt.UserID), raw)
}
