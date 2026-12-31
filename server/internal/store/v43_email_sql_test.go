package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

// TestV43EmailSQLContracts_R2Guards statically guards critical PostgreSQL query invariants
// that cannot be violated without silently breaking snapshot visibility or multi-replica safety.
func TestV43EmailSQLContracts_R2Guards(t *testing.T) {
	raw, err := os.ReadFile("postgres_v43_email.go")
	if err != nil {
		t.Fatalf("read postgres_v43_email.go: %v", err)
	}
	src := string(raw)

	// [R1-P0-1]: PauseActiveEmailAutomationsByAccount must use RETURNING * in the CTE
	// and select from `updated ea` (never re-reading `FROM email_automations ea`, which sees pre-UPDATE snapshot rows).
	idx := strings.Index(src, "func (s *PostgresStore) PauseActiveEmailAutomationsByAccount(")
	if idx < 0 {
		t.Fatalf("PauseActiveEmailAutomationsByAccount not found")
	}
	fnBody := src[idx:]
	if endIdx := strings.Index(fnBody, "\nfunc "); endIdx > 0 {
		fnBody = fnBody[:endIdx]
	}
	if !strings.Contains(fnBody, "RETURNING *") {
		t.Fatalf("PauseActiveEmailAutomationsByAccount must use RETURNING * in CTE")
	}
	if !strings.Contains(fnBody, "FROM updated ea") {
		t.Fatalf("PauseActiveEmailAutomationsByAccount must SELECT FROM updated ea")
	}
	if strings.Contains(fnBody, "FROM email_automations ea") {
		t.Fatalf("PauseActiveEmailAutomationsByAccount must NOT re-read FROM email_automations ea (PostgreSQL MVCC same-snapshot bug)")
	}

	// [R1-P1-2]: UpdateEmailFolderCursor must enforce locked_by fencing and monotonic GREATEST(last_seen_uid, $3).
	uIdx := strings.Index(src, "func (s *PostgresStore) UpdateEmailFolderCursor(")
	if uIdx < 0 {
		t.Fatalf("UpdateEmailFolderCursor not found")
	}
	uBody := src[uIdx:]
	if endIdx := strings.Index(uBody, "\nfunc "); endIdx > 0 {
		uBody = uBody[:endIdx]
	}
	if !strings.Contains(uBody, "AND locked_by = $11") {
		t.Fatalf("UpdateEmailFolderCursor must fence updates with AND locked_by = $11")
	}
	if !strings.Contains(uBody, "GREATEST(last_seen_uid, $3)") {
		t.Fatalf("UpdateEmailFolderCursor must prevent last_seen_uid regression via GREATEST(last_seen_uid, $3)")
	}

	// [R1-P0-2]: DeleteBotIsolated in postgres.go must cascade delete email_automation_runs and email_automations.
	pgRaw, err := os.ReadFile("postgres.go")
	if err != nil {
		t.Fatalf("read postgres.go: %v", err)
	}
	pgSrc := string(pgRaw)
	dIdx := strings.Index(pgSrc, "func (s *PostgresStore) DeleteBotIsolated(")
	if dIdx < 0 {
		t.Fatalf("DeleteBotIsolated not found in postgres.go")
	}
	dBody := pgSrc[dIdx:]
	if endIdx := strings.Index(dBody, "\nfunc "); endIdx > 0 {
		dBody = dBody[:endIdx]
	}
	if !strings.Contains(dBody, "DELETE FROM email_automation_runs") || !strings.Contains(dBody, "DELETE FROM email_automations") {
		t.Fatalf("PostgresStore.DeleteBotIsolated must delete email_automation_runs and email_automations")
	}
}

func TestMemoryStore_DeleteBotIsolated_CascadesEmailAutomationsAndRuns(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	user, err := st.CreateUser(ctx, User{
		ID:     uuid.NewString(),
		Email:  "cascade@example.com",
		Role:   protocol.RoleUser,
		Status: protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	botA, err := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: user.ID, Name: "DeletableBot"})
	if err != nil {
		t.Fatalf("CreateBot A: %v", err)
	}
	botB, err := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: user.ID, Name: "SurvivorBot"})
	if err != nil {
		t.Fatalf("CreateBot B: %v", err)
	}
	acct, err := st.CreateEmailAccount(ctx, UserEmailAccount{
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

	autoA, err := st.CreateEmailAutomation(ctx, EmailAutomation{
		ID:          uuid.NewString(),
		UserID:      user.ID,
		BotID:       botA.ID,
		AccountID:   acct.ID,
		Title:       "Bot A Rule",
		Folder:      "INBOX",
		Instruction: "Do A",
		Status:      protocol.EmailAutomationStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateEmailAutomation A: %v", err)
	}
	autoB, err := st.CreateEmailAutomation(ctx, EmailAutomation{
		ID:          uuid.NewString(),
		UserID:      user.ID,
		BotID:       botB.ID,
		AccountID:   acct.ID,
		Title:       "Bot B Rule",
		Folder:      "INBOX",
		Instruction: "Do B",
		Status:      protocol.EmailAutomationStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateEmailAutomation B: %v", err)
	}

	_, inserted, err := st.TryCreateEmailAutomationRun(ctx, EmailAutomationRun{
		AutomationID: autoA.ID,
		UserID:       user.ID,
		BotID:        botA.ID,
		AccountID:    acct.ID,
		UIDValidity:  10,
		EmailUID:     55,
		StageReached: EmailRunStageTriggered,
	})
	if err != nil || !inserted {
		t.Fatalf("TryCreateEmailAutomationRun A: inserted=%v err=%v", inserted, err)
	}

	if err := st.DeleteBotIsolated(ctx, user.ID, botA.ID); err != nil {
		t.Fatalf("DeleteBotIsolated: %v", err)
	}

	if _, err := st.GetEmailAutomation(ctx, user.ID, autoA.ID); err != ErrNotFound {
		t.Fatalf("expected bot A automation deleted, got err=%v", err)
	}
	if _, err := st.GetEmailAutomation(ctx, user.ID, autoB.ID); err != nil {
		t.Fatalf("expected bot B automation preserved, got err=%v", err)
	}
	activeCount, err := st.CountActiveEmailAutomationsByUser(ctx, user.ID)
	if err != nil || activeCount != 1 {
		t.Fatalf("expected activeCount=1 after deleting bot A, got %d (err=%v)", activeCount, err)
	}
	acctAfter, err := st.GetEmailAccountByID(ctx, user.ID, acct.ID)
	if err != nil || acctAfter.AutomationCount != 1 {
		t.Fatalf("expected account AutomationCount=1 after deleting bot A, got %d (err=%v)", acctAfter.AutomationCount, err)
	}
	// UpdateEmailAccount must also populate AutomationCount accurately ([R1-P2-5]).
	updatedAcct, err := st.UpdateEmailAccount(ctx, acctAfter)
	if err != nil || updatedAcct.AutomationCount != 1 {
		t.Fatalf("expected UpdateEmailAccount AutomationCount=1, got %d (err=%v)", updatedAcct.AutomationCount, err)
	}
	// Verify emailRunDedupe for bot A was also cleaned up (re-inserting same key succeeds if needed).
	_, reInserted, err := st.TryCreateEmailAutomationRun(ctx, EmailAutomationRun{
		AutomationID: autoA.ID,
		UserID:       user.ID,
		BotID:        botA.ID,
		AccountID:    acct.ID,
		UIDValidity:  10,
		EmailUID:     55,
		StageReached: EmailRunStageTriggered,
		CreatedAt:    time.Now().UTC(),
	})
	if err != nil || !reInserted {
		t.Fatalf("expected dedupe entry cleaned on DeleteBotIsolated, got reInserted=%v err=%v", reInserted, err)
	}
}
