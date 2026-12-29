package realtime

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// ChannelAdminSystemPromptUpdated is the pub/sub channel broadcast across API/Worker replicas
// whenever the admin global system prompt template is updated or reset.
const ChannelAdminSystemPromptUpdated = "fairy:admin_system_prompt_updated"

// AdminSystemPromptUpdatedEvent carries metadata-only invalidation signals across replicas.
// It NEVER includes system prompt template plaintext (PM-083).
type AdminSystemPromptUpdatedEvent struct {
	Version               int64     `json:"version"`
	ForceEffectiveVersion int64     `json:"force_effective_version"`
	IsDefault             bool      `json:"is_default"`
	SHA256Prefix          string    `json:"sha256_prefix,omitempty"`
	UpdatedAt             time.Time `json:"updated_at,omitempty"`
}

// PublishAdminSystemPromptUpdated broadcasts a system prompt cache-invalidation event.
// When bus is nil (single-node without Redis/bus), it is a no-op returning nil.
func PublishAdminSystemPromptUpdated(ctx context.Context, bus RealtimeBus, evt AdminSystemPromptUpdatedEvent) error {
	if bus == nil {
		return nil
	}
	if evt.UpdatedAt.IsZero() {
		evt.UpdatedAt = time.Now().UTC()
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("marshal admin system prompt updated event: %w", err)
	}
	return bus.Publish(ctx, ChannelAdminSystemPromptUpdated, raw)
}

// SubscribeAdminSystemPromptUpdated subscribes to ChannelAdminSystemPromptUpdated.
// When bus is nil, it returns (nil, nil) so single-node deployments run cleanly without Redis.
// When onEvent is non-nil, a background goroutine dispatches incoming events until ctx is canceled
// or the subscription closes; malformed payloads still trigger onEvent with a zero-value event so
// local caches conservatively invalidate.
func SubscribeAdminSystemPromptUpdated(
	ctx context.Context,
	bus RealtimeBus,
	onEvent func(AdminSystemPromptUpdatedEvent),
) (Subscription, error) {
	if bus == nil {
		return nil, nil
	}
	sub, err := bus.Subscribe(ctx, ChannelAdminSystemPromptUpdated)
	if err != nil {
		return nil, err
	}
	if onEvent != nil {
		go func() {
			for raw := range sub.Messages() {
				var evt AdminSystemPromptUpdatedEvent
				_ = json.Unmarshal(raw, &evt)
				onEvent(evt)
			}
		}()
	}
	return sub, nil
}
