package bot

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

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
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusForbidden || appErr.Code != protocol.ErrForbidden {
		t.Fatalf("expected 403 ERR_FORBIDDEN when deleting default bot, got %v", err)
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
	if dto.AvatarIcon != "spark" || dto.AvatarColor != "emerald" {
		t.Fatalf("expected legacy bot fallback spark/emerald, got %+v", dto)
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
	if hexDTO.AvatarIcon != "spark" || hexDTO.AvatarColor != "caramel" {
		t.Fatalf("expected legacy hex fallback spark/caramel, got %+v", hexDTO)
	}

	newName := "Migrated Bot"
	if _, err := svc.UpdateBot(ctx, userID, legacy.ID, protocol.UpdateBotRequest{Name: &newName}); err != nil {
		t.Fatalf("UpdateBot legacy: %v", err)
	}
	rawAfter, err := st.GetBotByID(ctx, userID, legacy.ID)
	if err != nil {
		t.Fatalf("GetBotByID after update: %v", err)
	}
	if rawAfter.Avatar != "spark" || rawAfter.AvatarColor != "emerald" || rawAfter.Bio != "" || rawAfter.SystemPrompt != "" || rawAfter.ModelID != nil || !rawAfter.AutoMemoryEnabled {
		t.Fatalf("expected deprecated columns cleaned after UpdateBot, got %+v", rawAfter)
	}
}
