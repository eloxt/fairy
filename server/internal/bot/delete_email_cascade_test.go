package bot

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestDeleteBot_CascadesEmailAutomationsAndBroadcasts(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	svc := NewService(st, bus)

	user, err := st.CreateUser(ctx, store.User{
		ID:     uuid.NewString(),
		Email:  "bot-cascade@example.com",
		Role:   protocol.RoleUser,
		Status: protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	customBot, err := st.CreateBot(ctx, store.Bot{
		ID:     uuid.NewString(),
		UserID: user.ID,
		Name:   "Inbox Watcher",
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	acct, err := st.CreateEmailAccount(ctx, store.UserEmailAccount{
		ID:           uuid.NewString(),
		UserID:       user.ID,
		DisplayName:  "Work",
		EmailAddress: "work@example.com",
		Username:     "work@example.com",
		PasswordEnc:  "enc",
		IMAPHost:     "imap.example.com",
		IMAPPort:     993,
		Status:       protocol.EmailAccountStatusConnected,
		IsDefault:    true,
	})
	if err != nil {
		t.Fatalf("CreateEmailAccount: %v", err)
	}
	ea, err := st.CreateEmailAutomation(ctx, store.EmailAutomation{
		ID:          uuid.NewString(),
		UserID:      user.ID,
		BotID:       customBot.ID,
		AccountID:   acct.ID,
		Title:       "VIP Watcher",
		Folder:      "INBOX",
		Instruction: "Notify",
		Status:      protocol.EmailAutomationStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateEmailAutomation: %v", err)
	}

	sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(user.ID))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	if err := svc.DeleteBot(ctx, user.ID, customBot.ID); err != nil {
		t.Fatalf("DeleteBot: %v", err)
	}

	// Automation must be deleted and quota/AutomationCount freed.
	if _, err := st.GetEmailAutomation(ctx, user.ID, ea.ID); err != store.ErrNotFound {
		t.Fatalf("expected automation deleted, got err=%v", err)
	}
	if active, err := st.CountActiveEmailAutomationsByUser(ctx, user.ID); err != nil || active != 0 {
		t.Fatalf("expected 0 active automations after bot delete, got %d (err=%v)", active, err)
	}
	acctAfter, err := st.GetEmailAccountByID(ctx, user.ID, acct.ID)
	if err != nil || acctAfter.AutomationCount != 0 {
		t.Fatalf("expected AutomationCount=0 after bot delete, got %d (err=%v)", acctAfter.AutomationCount, err)
	}

	// Verify email_automation_updated(deleted=true) SSE event was published.
	foundDeletedAutoEvent := false
	for i := 0; i < 4; i++ {
		select {
		case raw := <-sub.Messages():
			var env struct {
				Event protocol.UserEventType `json:"event"`
				Data  json.RawMessage        `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err == nil && env.Event == protocol.UserEventEmailAutomationUpdated {
				var data protocol.EmailAutomationUpdatedEventData
				if err := json.Unmarshal(env.Data, &data); err == nil && data.Deleted && data.AutomationID == ea.ID && data.BotID == customBot.ID {
					foundDeletedAutoEvent = true
				}
			}
		default:
		}
	}
	if !foundDeletedAutoEvent {
		t.Fatalf("expected email_automation_updated(deleted=true) SSE event on DeleteBot")
	}
}
