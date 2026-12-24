package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
)

func TestMemoryStore_BotSectionsCRUD_DeleteUngroupsWithoutDeletingBots(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	userA := "user-a"
	userB := "user-b"

	secWork, err := st.CreateBotSection(ctx, store.BotSection{
		UserID:    userA,
		Name:      "Work",
		SortOrder: 0,
	})
	if err != nil {
		t.Fatalf("CreateBotSection Work: %v", err)
	}
	secLife, err := st.CreateBotSection(ctx, store.BotSection{
		UserID:    userA,
		Name:      "Life",
		SortOrder: 1,
	})
	if err != nil {
		t.Fatalf("CreateBotSection Life: %v", err)
	}

	// Cross-user isolation on section lookup/update/delete/list.
	if _, err := st.GetBotSectionByID(ctx, userB, secWork.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user GetBotSectionByID, got %v", err)
	}
	if _, err := st.UpdateBotSection(ctx, store.BotSection{ID: secWork.ID, UserID: userB, Name: "Hijack"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user UpdateBotSection, got %v", err)
	}
	if _, err := st.DeleteBotSection(ctx, userB, secWork.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user DeleteBotSection, got %v", err)
	}
	userBSecs, err := st.ListBotSections(ctx, userB)
	if err != nil || len(userBSecs) != 0 {
		t.Fatalf("expected 0 sections for userB, got %d err=%v", len(userBSecs), err)
	}

	// Rename section preserves CreatedAt.
	renamed, err := st.UpdateBotSection(ctx, store.BotSection{
		ID:        secWork.ID,
		UserID:    userA,
		Name:      "Deep Work",
		SortOrder: 0,
	})
	if err != nil {
		t.Fatalf("UpdateBotSection: %v", err)
	}
	if renamed.Name != "Deep Work" || !renamed.CreatedAt.Equal(secWork.CreatedAt) {
		t.Fatalf("unexpected renamed section: %+v", renamed)
	}

	// Seed bots: 1 ungrouped, 2 unpinned in Work, 1 pinned in Work, 1 in Life.
	ungrouped0, _ := st.CreateBot(ctx, store.Bot{
		UserID:    userA,
		Name:      "Ungrouped0",
		SortOrder: 0,
	})
	workID := secWork.ID
	lifeID := secLife.ID
	wBot1, _ := st.CreateBot(ctx, store.Bot{
		UserID:    userA,
		Name:      "WorkBot1",
		SectionID: &workID,
		SortOrder: 0,
	})
	wBot2, _ := st.CreateBot(ctx, store.Bot{
		UserID:    userA,
		Name:      "WorkBot2",
		SectionID: &workID,
		SortOrder: 1,
	})
	wPinned, _ := st.CreateBot(ctx, store.Bot{
		UserID:      userA,
		Name:        "WorkPinned",
		SectionID:   &workID,
		IsPinned:    true,
		PinnedOrder: 0,
		SortOrder:   2,
	})
	lifeBot, _ := st.CreateBot(ctx, store.Bot{
		UserID:    userA,
		Name:      "LifeBot",
		SectionID: &lifeID,
		SortOrder: 0,
	})

	// Transactional rollback of DeleteBotSection must preserve section and assignments.
	rollbackErr := errors.New("intentional rollback")
	err = st.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if _, e := tx.DeleteBotSection(ctx, userA, secWork.ID); e != nil {
			return e
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("expected rollbackErr, got %v", err)
	}
	if _, err := st.GetBotSectionByID(ctx, userA, secWork.ID); err != nil {
		t.Fatalf("section should still exist after rollback: %v", err)
	}

	// Delete Deep Work: NEVER delete bots; move all 3 Work bots to section_id=nil while keeping pinned state.
	affected, err := st.DeleteBotSection(ctx, userA, secWork.ID)
	if err != nil {
		t.Fatalf("DeleteBotSection: %v", err)
	}
	if len(affected) != 3 {
		t.Fatalf("expected 3 affected bots, got %d", len(affected))
	}
	if _, err := st.GetBotSectionByID(ctx, userA, secWork.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected deleted section to return ErrNotFound, got %v", err)
	}

	// All 5 bots must still exist!
	allBots, err := st.ListBots(ctx, userA, "")
	if err != nil || len(allBots) != 5 {
		t.Fatalf("expected all 5 bots preserved after section delete, got %d err=%v", len(allBots), err)
	}

	gotW1, _ := st.GetBotByID(ctx, userA, wBot1.ID)
	gotW2, _ := st.GetBotByID(ctx, userA, wBot2.ID)
	gotWPinned, _ := st.GetBotByID(ctx, userA, wPinned.ID)
	gotLife, _ := st.GetBotByID(ctx, userA, lifeBot.ID)
	gotUngrouped0, _ := st.GetBotByID(ctx, userA, ungrouped0.ID)

	if gotW1.SectionID != nil || gotW2.SectionID != nil || gotWPinned.SectionID != nil {
		t.Fatalf("expected all bots from deleted section to have SectionID=nil: w1=%v w2=%v wp=%v", gotW1.SectionID, gotW2.SectionID, gotWPinned.SectionID)
	}
	if !gotWPinned.IsPinned || gotWPinned.PinnedOrder != 0 {
		t.Fatalf("expected pinned bot to keep pin state after section deletion: %+v", gotWPinned)
	}
	if gotW1.SortOrder <= gotUngrouped0.SortOrder || gotW2.SortOrder <= gotW1.SortOrder {
		t.Fatalf("expected ungrouped bots appended in relative order: u0=%d w1=%d w2=%d", gotUngrouped0.SortOrder, gotW1.SortOrder, gotW2.SortOrder)
	}
	if gotLife.SectionID == nil || *gotLife.SectionID != secLife.ID {
		t.Fatalf("expected Life bot unaffected, got %+v", gotLife)
	}
}

func TestMemoryStore_ListBotsOrderingStabilityAndMarkRead(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	userID := "user-order"
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

	p2, _ := st.CreateBot(ctx, store.Bot{UserID: userID, Name: "Pin2", IsPinned: true, PinnedOrder: 2, CreatedAt: t0})
	p0, _ := st.CreateBot(ctx, store.Bot{UserID: userID, Name: "Pin0", IsPinned: true, PinnedOrder: 0, CreatedAt: t0.Add(time.Minute)})
	p1, _ := st.CreateBot(ctx, store.Bot{UserID: userID, Name: "Pin1", IsPinned: true, PinnedOrder: 1, CreatedAt: t0.Add(2 * time.Minute)})
	u1, _ := st.CreateBot(ctx, store.Bot{UserID: userID, Name: "Unpin1", SortOrder: 1, CreatedAt: t0})
	u0, _ := st.CreateBot(ctx, store.Bot{UserID: userID, Name: "Unpin0", SortOrder: 0, CreatedAt: t0.Add(time.Minute)})

	bots, err := st.ListBots(ctx, userID, "")
	if err != nil {
		t.Fatalf("ListBots: %v", err)
	}
	wantIDs := []string{p0.ID, p1.ID, p2.ID, u0.ID, u1.ID}
	if len(bots) != len(wantIDs) {
		t.Fatalf("len(bots)=%d, want %d", len(bots), len(wantIDs))
	}
	for i, want := range wantIDs {
		if bots[i].ID != want {
			t.Fatalf("bots[%d].ID = %s (%s), want %s", i, bots[i].ID, bots[i].Name, want)
		}
	}

	// MarkBotRead with 0 advances last_read_seq to last_message_seq and is idempotent at 0 unread.
	now := time.Now().UTC()
	if err := st.UpdateBotLastMessage(ctx, userID, u0.ID, 7, &now, "hi"); err != nil {
		t.Fatalf("UpdateBotLastMessage: %v", err)
	}
	readBot, err := st.MarkBotRead(ctx, userID, u0.ID, 0)
	if err != nil {
		t.Fatalf("MarkBotRead(0): %v", err)
	}
	if readBot.LastReadSeq != 7 || readBot.ToDTO().UnreadCount != 0 {
		t.Fatalf("expected LastReadSeq=7 UnreadCount=0, got %+v", readBot.ToDTO())
	}
	// Idempotent second call when already 0 unread.
	readBot2, err := st.MarkBotRead(ctx, userID, u0.ID, 0)
	if err != nil || readBot2.LastReadSeq != 7 || readBot2.ToDTO().UnreadCount != 0 {
		t.Fatalf("expected idempotent MarkBotRead(0), got %+v err=%v", readBot2, err)
	}

	// P2-2: Explicit last_read_seq MUST be clamped to last_message_seq so oversized values never suppress future unreads.
	if err := st.UpdateBotLastMessage(ctx, userID, u1.ID, 5, &now, "msg-5"); err != nil {
		t.Fatalf("UpdateBotLastMessage(u1, 5): %v", err)
	}
	partial, err := st.MarkBotRead(ctx, userID, u1.ID, 3)
	if err != nil || partial.LastReadSeq != 3 || partial.ToDTO().UnreadCount != 2 {
		t.Fatalf("expected partial MarkBotRead(3) => LastReadSeq=3 UnreadCount=2, got %+v err=%v", partial.ToDTO(), err)
	}
	clamped, err := st.MarkBotRead(ctx, userID, u1.ID, 99999)
	if err != nil || clamped.LastReadSeq != 5 || clamped.ToDTO().UnreadCount != 0 {
		t.Fatalf("P2-2: oversized MarkBotRead(99999) must clamp to LastMessageSeq=5, got %+v err=%v", clamped.ToDTO(), err)
	}
	// A subsequent message at seq=6 MUST surface UnreadCount=1 (not suppressed by 99999).
	if err := st.UpdateBotLastMessage(ctx, userID, u1.ID, 6, &now, "msg-6"); err != nil {
		t.Fatalf("UpdateBotLastMessage(u1, 6): %v", err)
	}
	afterNew, err := st.GetBotByID(ctx, userID, u1.ID)
	if err != nil || afterNew.LastReadSeq != 5 || afterNew.ToDTO().UnreadCount != 1 {
		t.Fatalf("P2-2: new message seq=6 after clamped MarkBotRead must have UnreadCount=1, got %+v err=%v", afterNew.ToDTO(), err)
	}
}
