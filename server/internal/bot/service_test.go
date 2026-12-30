package bot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestBotService_AllIconsColorsPinningAndValidation(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	svc := NewService(st, bus)
	ctx := context.Background()
	userID := "user-1"

	// Create and update across all 16 icons and 11 colors.
	for i, icon := range protocol.ValidBotAvatarIcons {
		color := protocol.ValidBotAvatarColors[i%len(protocol.ValidBotAvatarColors)]
		created, err := svc.CreateBot(ctx, userID, protocol.CreateBotRequest{
			Name:        "Bot " + icon,
			AvatarIcon:  icon,
			AvatarColor: color,
		})
		if err != nil {
			t.Fatalf("CreateBot(%s, %s): %v", icon, color, err)
		}
		if created.AvatarIcon != icon || created.AvatarColor != color || created.IsPinned {
			t.Fatalf("unexpected created bot: %+v", created)
		}

		nextIcon := protocol.ValidBotAvatarIcons[(i+1)%len(protocol.ValidBotAvatarIcons)]
		nextColor := protocol.ValidBotAvatarColors[(i+1)%len(protocol.ValidBotAvatarColors)]
		pinned := true
		updated, err := svc.UpdateBot(ctx, userID, created.ID, protocol.UpdateBotRequest{
			AvatarIcon:  &nextIcon,
			AvatarColor: &nextColor,
			IsPinned:    &pinned,
		})
		if err != nil {
			t.Fatalf("UpdateBot(%s): %v", created.ID, err)
		}
		if updated.AvatarIcon != nextIcon || updated.AvatarColor != nextColor || !updated.IsPinned {
			t.Fatalf("unexpected updated bot: %+v", updated)
		}
	}

	// Verify 50-rune Chinese name accepted, 51-rune rejected.
	name50 := strings.Repeat("助", 50)
	if _, err := svc.CreateBot(ctx, userID, protocol.CreateBotRequest{Name: name50}); err != nil {
		t.Fatalf("expected 50-rune name to succeed, got %v", err)
	}
	name51 := strings.Repeat("助", 51)
	_, err := svc.CreateBot(ctx, userID, protocol.CreateBotRequest{Name: name51})
	var appErr *httpx.AppError
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("expected 400 validation error for 51-rune name, got %v", err)
	}
}

func TestBotService_LegacyFallbackAndDefaultProtection(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	svc := NewService(st, bus)
	ctx := context.Background()
	userID := "user-legacy"

	// Default bot Fairy must use spark + emerald and cannot be deleted.
	defBot, created, err := st.EnsureDefaultBot(ctx, userID, nil)
	if err != nil || !created {
		t.Fatalf("EnsureDefaultBot: created=%v err=%v", created, err)
	}
	defDTO, err := svc.GetBot(ctx, userID, defBot.ID)
	if err != nil {
		t.Fatalf("GetBot default: %v", err)
	}
	if defDTO.AvatarIcon != protocol.DefaultBotAvatarIcon || defDTO.AvatarColor != protocol.DefaultBotAvatarColor {
		t.Fatalf("default bot avatar mismatch: %+v", defDTO)
	}
	if defBot.Bio != "" || defBot.SystemPrompt != "" || defBot.ModelID != nil || !defBot.AutoMemoryEnabled {
		t.Fatalf("default bot raw columns not clean: %+v", defBot)
	}
	err = svc.DeleteBot(ctx, userID, defBot.ID)
	var appErr *httpx.AppError
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusForbidden || appErr.Code != protocol.ErrDefaultBotProtected || appErr.Message != "默认 Fairy 助手不可删除" {
		t.Fatalf("expected 403 ERR_DEFAULT_BOT_PROTECTED when deleting default bot, got %v", err)
	}
	errEn := svc.DeleteBot(httpx.WithLocale(ctx, protocol.LocaleEn), userID, defBot.ID)
	var appErrEn *httpx.AppError
	if !errors.As(errEn, &appErrEn) || appErrEn.HTTPStatus != http.StatusForbidden || appErrEn.Code != protocol.ErrDefaultBotProtected || appErrEn.Message != "The default Fairy assistant cannot be deleted" {
		t.Fatalf("expected localized English ERR_DEFAULT_BOT_PROTECTED, got %v", errEn)
	}

	// Legacy bot with emoji avatar, empty avatar_color, old model_id, auto_memory_enabled=false, old system_prompt/bio.
	oldModelID := "old-model-id"
	legacy, err := st.CreateBot(ctx, store.Bot{
		UserID:            userID,
		Name:              "Legacy Bot",
		Avatar:            "🤖",
		AvatarColor:       "",
		Bio:               "Old bio",
		SystemPrompt:      "Old prompt",
		ModelID:           &oldModelID,
		AutoMemoryEnabled: false,
	})
	if err != nil {
		t.Fatalf("seed legacy bot: %v", err)
	}
	dto, err := svc.GetBot(ctx, userID, legacy.ID)
	if err != nil {
		t.Fatalf("GetBot legacy: %v", err)
	}
	if dto.AvatarIcon != protocol.DefaultBotAvatarIcon || dto.AvatarColor != protocol.DefaultBotAvatarColor {
		t.Fatalf("expected legacy bot fallback %s/%s, got %+v", protocol.DefaultBotAvatarIcon, protocol.DefaultBotAvatarColor, dto)
	}

	// Legacy hex color maps to matching preset on read and cleans deprecated fields on update.
	legacyHex, err := st.CreateBot(ctx, store.Bot{
		UserID:      userID,
		Name:        "Legacy Hex Bot",
		Avatar:      "sparkles",
		AvatarColor: "#966748",
	})
	if err != nil {
		t.Fatalf("seed legacy hex bot: %v", err)
	}
	hexDTO, err := svc.GetBot(ctx, userID, legacyHex.ID)
	if err != nil {
		t.Fatalf("GetBot legacy hex: %v", err)
	}
	if hexDTO.AvatarIcon != protocol.DefaultBotAvatarIcon || hexDTO.AvatarColor != "caramel" {
		t.Fatalf("expected legacy hex fallback %s/caramel, got %+v", protocol.DefaultBotAvatarIcon, hexDTO)
	}

	newName := "Migrated Bot"
	if _, err := svc.UpdateBot(ctx, userID, legacy.ID, protocol.UpdateBotRequest{Name: &newName}); err != nil {
		t.Fatalf("UpdateBot legacy: %v", err)
	}
	rawAfter, err := st.GetBotByID(ctx, userID, legacy.ID)
	if err != nil {
		t.Fatalf("GetBotByID after update: %v", err)
	}
	if rawAfter.Avatar != protocol.DefaultBotAvatarIcon || rawAfter.AvatarColor != protocol.DefaultBotAvatarColor || rawAfter.Bio != "" || rawAfter.SystemPrompt != "" || rawAfter.ModelID != nil || !rawAfter.AutoMemoryEnabled {
		t.Fatalf("expected deprecated columns cleaned after UpdateBot, got %+v", rawAfter)
	}
}

func TestBotService_SectionsCRUD_Validation_AndCrossUserIsolation(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	svc := NewService(st, bus)
	ctx := context.Background()
	userA := "user-sec-a"
	userB := "user-sec-b"

	// Validation: empty/whitespace and >30 runes rejected; 30 runes accepted.
	for _, bad := range []string{"", "   ", strings.Repeat("组", 31)} {
		_, err := svc.CreateBotSection(ctx, userA, protocol.CreateBotSectionRequest{Name: bad})
		var appErr *httpx.AppError
		if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad section name %q, got %v", bad, err)
		}
	}
	sec30, err := svc.CreateBotSection(ctx, userA, protocol.CreateBotSectionRequest{Name: "  " + strings.Repeat("组", 30) + "  "})
	if err != nil {
		t.Fatalf("expected 30-rune section name to succeed, got %v", err)
	}
	if sec30.SortOrder != 0 {
		t.Fatalf("expected first section sort_order=0, got %d", sec30.SortOrder)
	}
	sec2, err := svc.CreateBotSection(ctx, userA, protocol.CreateBotSectionRequest{Name: "学习"})
	if err != nil || sec2.SortOrder != 1 {
		t.Fatalf("expected second section sort_order=1, got %+v err=%v", sec2, err)
	}

	// Reorder validation: duplicates & cross-user IDs rejected.
	if _, err := svc.ReorderBotSections(ctx, userA, protocol.ReorderBotSectionsRequest{
		SectionIDs: []string{sec30.ID, sec30.ID},
	}); err == nil {
		t.Fatal("expected error for duplicate section_ids")
	}
	if _, err := svc.ReorderBotSections(ctx, userB, protocol.ReorderBotSectionsRequest{
		SectionIDs: []string{sec30.ID},
	}); err == nil {
		t.Fatal("expected 404 for cross-user reorder")
	}

	reordered, err := svc.ReorderBotSections(ctx, userA, protocol.ReorderBotSectionsRequest{
		SectionIDs: []string{sec2.ID, sec30.ID},
	})
	if err != nil {
		t.Fatalf("ReorderBotSections: %v", err)
	}
	if len(reordered.Sections) != 2 || reordered.Sections[0].ID != sec2.ID || reordered.Sections[0].SortOrder != 0 || reordered.Sections[1].ID != sec30.ID || reordered.Sections[1].SortOrder != 1 {
		t.Fatalf("unexpected reordered sections: %+v", reordered.Sections)
	}

	// Cross-user isolation: userB cannot move their bot into userA's section or modify/delete userA's section.
	botB, err := svc.CreateBot(ctx, userB, protocol.CreateBotRequest{Name: "BobBot"})
	if err != nil {
		t.Fatalf("CreateBot userB: %v", err)
	}
	if _, err := svc.UpdateBot(ctx, userB, botB.ID, protocol.UpdateBotRequest{SectionID: &sec2.ID}); err == nil {
		t.Fatal("expected error when moving bot into another user's section via UpdateBot")
	}
	if _, err := svc.OrganizeBot(ctx, userB, botB.ID, protocol.OrganizeBotRequest{SectionID: &sec2.ID}); err == nil {
		t.Fatal("expected error when moving bot into another user's section via OrganizeBot")
	}
	newName := "Stolen"
	if _, err := svc.UpdateBotSection(ctx, userB, sec2.ID, protocol.UpdateBotSectionRequest{Name: &newName}); err == nil {
		t.Fatal("expected error for cross-user UpdateBotSection")
	}
	if _, err := svc.DeleteBotSection(ctx, userB, sec2.ID); err == nil {
		t.Fatal("expected error for cross-user DeleteBotSection")
	}
}

func TestBotService_OrganizeBot_PinPreservesSection_AndDefaultBotAllowed(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	svc := NewService(st, bus)
	ctx := context.Background()
	userID := "user-org"

	defBot, _, err := st.EnsureDefaultBot(ctx, userID, nil)
	if err != nil {
		t.Fatalf("EnsureDefaultBot: %v", err)
	}
	secWork, err := svc.CreateBotSection(ctx, userID, protocol.CreateBotSectionRequest{Name: "工作"})
	if err != nil {
		t.Fatalf("CreateBotSection Work: %v", err)
	}
	secStudy, err := svc.CreateBotSection(ctx, userID, protocol.CreateBotSectionRequest{Name: "学习"})
	if err != nil {
		t.Fatalf("CreateBotSection Study: %v", err)
	}

	b1, _ := svc.CreateBot(ctx, userID, protocol.CreateBotRequest{Name: "Code"})
	b2, _ := svc.CreateBot(ctx, userID, protocol.CreateBotRequest{Name: "Writer"})

	// Move b1 and b2 into Work.
	if _, err := svc.OrganizeBot(ctx, userID, b1.ID, protocol.OrganizeBotRequest{SectionID: &secWork.ID}); err != nil {
		t.Fatalf("move b1 to Work: %v", err)
	}
	if _, err := svc.OrganizeBot(ctx, userID, b2.ID, protocol.OrganizeBotRequest{SectionID: &secWork.ID}); err != nil {
		t.Fatalf("move b2 to Work: %v", err)
	}

	// Pin b1 -> MUST preserve section_id == secWork.ID!
	pinTrue := true
	pinFalse := false
	resPin, err := svc.OrganizeBot(ctx, userID, b1.ID, protocol.OrganizeBotRequest{IsPinned: &pinTrue})
	if err != nil {
		t.Fatalf("pin b1: %v", err)
	}
	if !resPin.Bot.IsPinned || resPin.Bot.SectionID == nil || *resPin.Bot.SectionID != secWork.ID {
		t.Fatalf("pinning must preserve section_id: %+v", resPin.Bot)
	}

	// Unpin b1 -> MUST automatically return to Work!
	resUnpin, err := svc.OrganizeBot(ctx, userID, b1.ID, protocol.OrganizeBotRequest{IsPinned: &pinFalse})
	if err != nil {
		t.Fatalf("unpin b1: %v", err)
	}
	if resUnpin.Bot.IsPinned || resUnpin.Bot.SectionID == nil || *resUnpin.Bot.SectionID != secWork.ID {
		t.Fatalf("unpinning must return bot to original section: %+v", resUnpin.Bot)
	}

	// Pin b1 again, then move b1 to Study while staying pinned (context menu "Move to Section").
	if _, err := svc.OrganizeBot(ctx, userID, b1.ID, protocol.OrganizeBotRequest{IsPinned: &pinTrue}); err != nil {
		t.Fatalf("re-pin b1: %v", err)
	}
	resMovePinned, err := svc.OrganizeBot(ctx, userID, b1.ID, protocol.OrganizeBotRequest{SectionID: &secStudy.ID})
	if err != nil {
		t.Fatalf("move pinned b1 to Study: %v", err)
	}
	if !resMovePinned.Bot.IsPinned || resMovePinned.Bot.SectionID == nil || *resMovePinned.Bot.SectionID != secStudy.ID {
		t.Fatalf("moving pinned bot to another section must keep it pinned with new section_id: %+v", resMovePinned.Bot)
	}

	// Reorder pinned grid: put b1 ahead of default Fairy (index 0).
	idx0 := 0
	resReorderPin, err := svc.OrganizeBot(ctx, userID, b1.ID, protocol.OrganizeBotRequest{
		IsPinned:    &pinTrue,
		TargetIndex: &idx0,
	})
	if err != nil {
		t.Fatalf("reorder pinned b1 to 0: %v", err)
	}
	if resReorderPin.Bot.PinnedOrder != 0 || resReorderPin.Bots[0].ID != b1.ID || resReorderPin.Bots[1].ID != defBot.ID {
		t.Fatalf("unexpected pinned order after reorder: %+v", resReorderPin.Bots)
	}

	// Default Fairy bot can be moved to Work & unpinned, while remaining undeletable!
	resFairy, err := svc.OrganizeBot(ctx, userID, defBot.ID, protocol.OrganizeBotRequest{
		IsPinned:    &pinFalse,
		SectionID:   &secWork.ID,
		TargetIndex: &idx0,
	})
	if err != nil {
		t.Fatalf("organize default Fairy bot: %v", err)
	}
	if resFairy.Bot.IsPinned || resFairy.Bot.SectionID == nil || *resFairy.Bot.SectionID != secWork.ID || resFairy.Bot.SortOrder != 0 {
		t.Fatalf("unexpected Fairy state after organize: %+v", resFairy.Bot)
	}
	if err := svc.DeleteBot(ctx, userID, defBot.ID); err == nil {
		t.Fatal("default Fairy bot must still be undeletable")
	}

	// Delete Study while b1 is pinned to Study -> b1 survives, stays pinned, section_id becomes nil!
	delResp, err := svc.DeleteBotSection(ctx, userID, secStudy.ID)
	if err != nil || !delResp.Deleted || len(delResp.UngroupedBotIDs) != 1 || delResp.UngroupedBotIDs[0] != b1.ID {
		t.Fatalf("DeleteBotSection Study mismatch: %+v err=%v", delResp, err)
	}
	b1AfterDel, err := svc.GetBot(ctx, userID, b1.ID)
	if err != nil || !b1AfterDel.IsPinned || b1AfterDel.SectionID != nil {
		t.Fatalf("expected pinned b1 to survive Study delete with nil section_id: %+v err=%v", b1AfterDel, err)
	}
	// Unpinning b1 now lands it in ungrouped (section_id == nil).
	b1UnpinnedAfterDel, err := svc.OrganizeBot(ctx, userID, b1.ID, protocol.OrganizeBotRequest{IsPinned: &pinFalse})
	if err != nil || b1UnpinnedAfterDel.Bot.IsPinned || b1UnpinnedAfterDel.Bot.SectionID != nil {
		t.Fatalf("expected unpinned b1 in ungrouped: %+v err=%v", b1UnpinnedAfterDel.Bot, err)
	}
}

func TestBotService_MarkRead_IdempotentAndBroadcastsEvent(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	svc := NewService(st, bus)
	ctx := context.Background()
	userID := "user-read"

	created, err := svc.CreateBot(ctx, userID, protocol.CreateBotRequest{Name: "Reader"})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	now := time.Now().UTC()
	if err := st.UpdateBotLastMessage(ctx, userID, created.ID, 4, &now, "hello"); err != nil {
		t.Fatalf("UpdateBotLastMessage: %v", err)
	}

	sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(userID))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	// Mark read with 0 -> marks all 4 read and publishes UserEventBotUpdated.
	dto, err := svc.MarkRead(ctx, userID, created.ID, 0)
	if err != nil || dto.LastReadSeq != 4 || dto.UnreadCount != 0 {
		t.Fatalf("MarkRead(0) mismatch: %+v err=%v", dto, err)
	}
	select {
	case raw := <-sub.Messages():
		var env protocol.UserEventEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal event: %v", err)
		}
		if env.Event != protocol.UserEventBotUpdated || env.ChangeSeq == 0 {
			t.Fatalf("unexpected event envelope: %+v", env)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for MarkRead UserEventBotUpdated broadcast")
	}

	// Second call when unread == 0 must be idempotent and still broadcast.
	dto2, err := svc.MarkRead(ctx, userID, created.ID, 0)
	if err != nil || dto2.LastReadSeq != 4 || dto2.UnreadCount != 0 {
		t.Fatalf("idempotent MarkRead(0) mismatch: %+v err=%v", dto2, err)
	}
	select {
	case <-sub.Messages():
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for second MarkRead broadcast")
	}
}
