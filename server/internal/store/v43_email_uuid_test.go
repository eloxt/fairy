package store

import (
	"context"
	"errors"
	"testing"
)

func TestPostgresEmailMethodsRejectInvalidUUIDBeforeQuery(t *testing.T) {
	// Zero-value PostgresStore has nil db; if UUID validation did not short-circuit,
	// these calls would panic instead of cleanly returning ErrNotFound / empty list.
	ps := &PostgresStore{}
	ctx := context.Background()
	validUUID := "11111111-1111-1111-1111-111111111111"

	if _, err := ps.GetEmailAccountByID(ctx, validUUID, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetEmailAccountByID invalid accountID: got %v, want ErrNotFound", err)
	}
	if _, err := ps.GetEmailAccountByID(ctx, "not-a-uuid", validUUID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetEmailAccountByID invalid userID: got %v, want ErrNotFound", err)
	}
	if list, err := ps.ListEmailAccounts(ctx, "not-a-uuid"); err != nil || len(list) != 0 {
		t.Fatalf("ListEmailAccounts invalid userID: got list=%v err=%v", list, err)
	}
	if _, err := ps.UpdateEmailAccount(ctx, UserEmailAccount{ID: "bad", UserID: validUUID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateEmailAccount invalid accountID: got %v, want ErrNotFound", err)
	}
	if err := ps.UpdateEmailAccountStatus(ctx, validUUID, "bad", "", "", 0, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateEmailAccountStatus invalid accountID: got %v, want ErrNotFound", err)
	}
	if err := ps.DeleteEmailAccount(ctx, validUUID, "bad"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteEmailAccount invalid accountID: got %v, want ErrNotFound", err)
	}
	if err := ps.EnsureDefaultEmailAccount(ctx, validUUID, "bad"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("EnsureDefaultEmailAccount invalid preferredID: got %v, want ErrNotFound", err)
	}
	if _, _, err := ps.TryBeginEmailSendReceipt(ctx, EmailSendReceipt{OperationID: "bad", UserID: validUUID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("TryBeginEmailSendReceipt invalid opID: got %v, want ErrNotFound", err)
	}
	if err := ps.FinishEmailSendReceipt(ctx, "bad", EmailSendReceiptSent, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FinishEmailSendReceipt invalid opID: got %v, want ErrNotFound", err)
	}
}
