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

// RunMeta stores lightweight run ownership and lifecycle metadata across API instances.
type RunMeta struct {
	RunID              string                 `json:"run_id"`
	UserID             string                 `json:"user_id"`
	BotID              string                 `json:"bot_id"`
	UserMessageID      string                 `json:"user_message_id"`
	AssistantMessageID string                 `json:"assistant_message_id"`
	Finished           bool                   `json:"finished"`
	FinalStatus        protocol.MessageStatus `json:"final_status,omitempty"`
	EmptyCanceled      bool                   `json:"empty_canceled,omitempty"`
}

// BufferedRunEvent stores a published SSE run event for cross-instance replay and Last-Event-ID recovery.
type BufferedRunEvent struct {
	ID    int64          `json:"id"`
	Event string         `json:"event"`
	Data  map[string]any `json:"data"`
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

// StateCache provides hot caching for auth token versions, single-flight bot locks, run replay buffers, and rate limiting.
type StateCache interface {
	GetAuthState(ctx context.Context, userID string) (*AuthState, bool, error)
	SetAuthState(ctx context.Context, state AuthState, ttl time.Duration) error
	DeleteAuthState(ctx context.Context, userID string) error

	// TokenVersion returns the cached token_version for uid if present.
	TokenVersion(ctx context.Context, userID string) (int, bool, error)

	// AcquireBotRunLock attempts to acquire a single-flight lease for a bot run.
	AcquireBotRunLock(ctx context.Context, botID, runID string, ttl time.Duration) (bool, error)
	GetBotRunLock(ctx context.Context, botID string) (string, bool, error)
	RenewBotRunLock(ctx context.Context, botID, runID string, ttl time.Duration) (bool, error)
	ReleaseBotRunLock(ctx context.Context, botID, runID string) error

	// Generic distributed lease lock (e.g. OAuth token refresh serialization).
	AcquireLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	ReleaseLock(ctx context.Context, key, token string) error

	// Cross-instance run state and event replay cache.
	SetRunMeta(ctx context.Context, meta RunMeta, ttl time.Duration) error
	GetRunMeta(ctx context.Context, runID string) (*RunMeta, bool, error)
	AppendRunEvent(ctx context.Context, runID string, evt BufferedRunEvent, ttl time.Duration) error
	ListRunEvents(ctx context.Context, runID string, afterID int64) ([]BufferedRunEvent, error)

	// AllowRateLimit increments a fixed-window counter and returns whether the request is within limit.
	AllowRateLimit(ctx context.Context, key string, limit int, window time.Duration) (bool, int, error)

	// Generic finite-TTL key/value cache (Valkey noeviction safe: SetKV MUST reject ttl <= 0).
	GetKV(ctx context.Context, key string) ([]byte, bool, error)
	SetKV(ctx context.Context, key string, value []byte, ttl time.Duration) error
	DeleteKV(ctx context.Context, key string) error
	CompareAndDeleteKV(ctx context.Context, key string, expectedValue []byte) (bool, error)

	// Generic finite-TTL set cache (Valkey noeviction safe: AddSetMemberWithTTL MUST reject ttl <= 0).
	AddSetMemberWithTTL(ctx context.Context, key, member string, ttl time.Duration) error
	RemoveSetMember(ctx context.Context, key, member string) error
	ListSetMembers(ctx context.Context, key string) ([]string, error)

	Close() error
}

func UserEventsChannel(userID string) string {
	return fmt.Sprintf("fairy:user:%s:events", userID)
}

func UserCancelRunsChannel(userID string) string {
	return fmt.Sprintf("fairy:user:%s:cancel_runs", userID)
}

func RunStreamChannel(runID string) string {
	return fmt.Sprintf("fairy:run:%s:stream", runID)
}

func RunCancelChannel(runID string) string {
	return fmt.Sprintf("fairy:run:%s:cancel", runID)
}

const AttachmentStorageUpdatedChannel = "fairy:system:attachment_storage_updated"

// AttachmentStorageUpdatedEvent is broadcast across API/Worker replicas when attachment storage
// settings change. It carries only version/driver metadata and NEVER includes secrets.
type AttachmentStorageUpdatedEvent struct {
	ConfigVersion int64  `json:"config_version"`
	Driver        string `json:"driver"`
}

func OutboundSSRFUpdatedChannel() string {
	return "fairy:system:outbound_ssrf_updated"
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
