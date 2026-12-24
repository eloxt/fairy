package bot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const maxBotNameRunes = 50

type Service struct {
	store store.Store
	bus   realtime.RealtimeBus
}

func NewService(st store.Store, bus realtime.RealtimeBus) *Service {
	return &Service{store: st, bus: bus}
}

func (s *Service) ListEnabledModels(ctx context.Context) (protocol.ListModelsResponse, error) {
	models, err := s.store.ListModels(ctx, true)
	if err != nil {
		return protocol.ListModelsResponse{}, err
	}
	out := make([]protocol.ModelDTO, 0, len(models))
	for _, m := range models {
		out = append(out, m.ToDTO())
	}
	return protocol.ListModelsResponse{Models: out}, nil
}

func (s *Service) ListBots(ctx context.Context, userID, query string) (protocol.ListBotsResponse, error) {
	bots, err := s.store.ListBots(ctx, userID, query)
	if err != nil {
		return protocol.ListBotsResponse{}, err
	}
	out := make([]protocol.BotDTO, 0, len(bots))
	for _, b := range bots {
		out = append(out, b.ToDTO())
	}
	return protocol.ListBotsResponse{Bots: out}, nil
}

func (s *Service) GetBot(ctx context.Context, userID, botID string) (protocol.BotDTO, error) {
	b, err := s.store.GetBotByID(ctx, userID, botID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.BotDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.BotDTO{}, err
	}
	return b.ToDTO(), nil
}

func (s *Service) CreateBot(ctx context.Context, userID string, req protocol.CreateBotRequest) (protocol.BotDTO, error) {
	name := strings.TrimSpace(req.Name)
	runeLen := utf8.RuneCountInString(name)
	if runeLen == 0 || runeLen > maxBotNameRunes {
		return protocol.BotDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "bot name must be between 1 and 50 characters")
	}

	avatarIcon := protocol.NormalizeBotAvatarIcon(req.AvatarIcon)
	avatarColor := protocol.NormalizeBotAvatarColor(req.AvatarColor)

	var created store.Bot
	var changeSeq int64
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var createErr error
		created, createErr = tx.CreateBot(ctx, store.Bot{
			UserID:            userID,
			Name:              name,
			Avatar:            avatarIcon,
			AvatarColor:       avatarColor,
			Bio:               "",
			SystemPrompt:      "",
			ModelID:           nil,
			AutoMemoryEnabled: true,
			IsPinned:          false,
			IsDefault:         false,
		})
		if createErr != nil {
			return createErr
		}
		dto := created.ToDTO()
		payload, _ := json.Marshal(dto)
		changeSeq, createErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityBot,
			EntityID:   created.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return createErr
	})
	if err != nil {
		return protocol.BotDTO{}, err
	}

	dto := created.ToDTO()
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventBotUpdated,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.BotUpdatedEventData{
			BotID: dto.ID,
			Bot:   &dto,
		},
	})
	return dto, nil
}

func (s *Service) UpdateBot(ctx context.Context, userID, botID string, req protocol.UpdateBotRequest) (protocol.BotDTO, error) {
	existing, err := s.store.GetBotByID(ctx, userID, botID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.BotDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.BotDTO{}, err
	}

	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		runeLen := utf8.RuneCountInString(name)
		if runeLen == 0 || runeLen > maxBotNameRunes {
			return protocol.BotDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "bot name must be between 1 and 50 characters")
		}
		existing.Name = name
	}
	if req.AvatarIcon != nil {
		existing.Avatar = protocol.NormalizeBotAvatarIcon(*req.AvatarIcon)
	} else {
		existing.Avatar = protocol.NormalizeBotAvatarIcon(existing.Avatar)
	}
	if req.AvatarColor != nil {
		existing.AvatarColor = protocol.NormalizeBotAvatarColor(*req.AvatarColor)
	} else {
		existing.AvatarColor = protocol.NormalizeBotAvatarColor(existing.AvatarColor)
	}
	if req.IsPinned != nil {
		existing.IsPinned = *req.IsPinned
	}

	// PRD v1.5 / V4.4: deprecated per-bot columns are always normalized to safe platform defaults on write.
	existing.Bio = ""
	existing.SystemPrompt = ""
	existing.ModelID = nil
	existing.AutoMemoryEnabled = true

	var updated store.Bot
	var changeSeq int64
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var upErr error
		updated, upErr = tx.UpdateBot(ctx, existing)
		if upErr != nil {
			if errors.Is(upErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
			}
			return upErr
		}
		dto := updated.ToDTO()
		payload, _ := json.Marshal(dto)
		changeSeq, upErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityBot,
			EntityID:   updated.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return upErr
	})
	if err != nil {
		return protocol.BotDTO{}, err
	}

	dto := updated.ToDTO()
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventBotUpdated,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.BotUpdatedEventData{
			BotID: dto.ID,
			Bot:   &dto,
		},
	})
	return dto, nil
}

// DeleteBot removes only the specified custom bot and its bot-scoped messages, topic segments,
// bot memories, and bot blocklist entries. Global personal profile memories (bot_id IS NULL) are strictly untouched.
// The default Fairy assistant cannot be deleted.
func (s *Service) DeleteBot(ctx context.Context, userID, botID string) error {
	var changeSeq int64
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		existing, err := tx.GetBotByID(ctx, userID, botID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
			}
			return err
		}
		if existing.IsDefault {
			return httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "default assistant cannot be deleted")
		}
		if err := tx.DeleteBotIsolated(ctx, userID, botID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
			}
			return err
		}
		payload, _ := json.Marshal(map[string]any{"bot_id": botID, "deleted": true})
		var seqErr error
		changeSeq, seqErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityBot,
			EntityID:   botID,
			Op:         protocol.SyncOpDelete,
			Payload:    payload,
		})
		return seqErr
	})
	if err != nil {
		return err
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventBotUpdated,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.BotUpdatedEventData{
			BotID:   botID,
			Deleted: true,
		},
	})
	return nil
}

func (s *Service) MarkRead(ctx context.Context, userID, botID string, lastReadSeq int64) (protocol.BotDTO, error) {
	if lastReadSeq < 0 {
		return protocol.BotDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "last_read_seq must be non-negative")
	}
	b, err := s.store.MarkBotRead(ctx, userID, botID, lastReadSeq)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.BotDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.BotDTO{}, err
	}
	return b.ToDTO(), nil
}
