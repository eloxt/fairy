package bot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	maxBotNameRunes        = protocol.MaxBotNameRunes
	maxBotSectionNameRunes = protocol.MaxBotSectionNameRunes
)

type Service struct {
	store            store.Store
	bus              realtime.RealtimeBus
	onAfterDeleteBot func(context.Context)
}

func NewService(st store.Store, bus realtime.RealtimeBus) *Service {
	return &Service{store: st, bus: bus}
}

func (s *Service) SetOnAfterDeleteBot(fn func(context.Context)) {
	s.onAfterDeleteBot = fn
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
	if err := s.ensureDefaultBot(ctx, userID); err != nil {
		return protocol.ListBotsResponse{}, err
	}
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

func (s *Service) ensureDefaultBot(ctx context.Context, userID string) error {
	defBot, created, err := s.store.EnsureDefaultBot(ctx, userID, nil)
	if err != nil {
		return err
	}
	if !created {
		return nil
	}
	dto := defBot.ToDTO()
	payload, _ := json.Marshal(dto)
	changeSeq, err := s.store.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     userID,
		EntityType: protocol.SyncEntityBot,
		EntityID:   defBot.ID,
		Op:         protocol.SyncOpUpsert,
		Payload:    payload,
	})
	if err != nil {
		return err
	}
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventBotUpdated,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.BotUpdatedEventData{
			BotID: dto.ID,
			Bot:   &dto,
		},
	})
	return nil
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
		existingBots, listErr := tx.ListBots(ctx, userID, "")
		if listErr != nil {
			return listErr
		}
		nextSort := nextZoneSortOrder(existingBots, nil)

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
			SectionID:         nil,
			SortOrder:         nextSort,
			PinnedOrder:       0,
			IsPinned:          false,
			IsDefault:         false,
			AllowClientTools:  true,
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
	if req.ClearSection != nil && *req.ClearSection && req.SectionID != nil && strings.TrimSpace(*req.SectionID) != "" {
		return protocol.BotDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "section_id and clear_section cannot both be set")
	}
	if req.SortOrder != nil && *req.SortOrder < 0 {
		return protocol.BotDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "sort_order must be non-negative")
	}
	if req.PinnedOrder != nil && *req.PinnedOrder < 0 {
		return protocol.BotDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "pinned_order must be non-negative")
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		runeLen := utf8.RuneCountInString(name)
		if runeLen == 0 || runeLen > maxBotNameRunes {
			return protocol.BotDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "bot name must be between 1 and 50 characters")
		}
	}

	var updated store.Bot
	var changeSeq int64
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		existing, getErr := tx.GetBotByID(ctx, userID, botID)
		if getErr != nil {
			if errors.Is(getErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
			}
			return getErr
		}

		if req.Name != nil {
			existing.Name = strings.TrimSpace(*req.Name)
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

		// Section assignment: strictly preserved unless explicitly changed.
		if req.ClearSection != nil && *req.ClearSection {
			existing.SectionID = nil
		} else if req.SectionID != nil {
			trimmed := strings.TrimSpace(*req.SectionID)
			if trimmed == "" {
				existing.SectionID = nil
			} else {
				if _, secErr := tx.GetBotSectionByID(ctx, userID, trimmed); secErr != nil {
					if errors.Is(secErr, store.ErrNotFound) {
						return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "section not found")
					}
					return secErr
				}
				existing.SectionID = &trimmed
			}
		}

		// Pinning strictly preserves section_id; newly pinned bots default to the end of the pinned grid.
		if req.IsPinned != nil {
			if *req.IsPinned && !existing.IsPinned && req.PinnedOrder == nil {
				allBots, listErr := tx.ListBots(ctx, userID, "")
				if listErr != nil {
					return listErr
				}
				existing.PinnedOrder = nextPinnedOrder(allBots)
			}
			existing.IsPinned = *req.IsPinned
		}
		if req.SortOrder != nil {
			existing.SortOrder = *req.SortOrder
		}
		if req.PinnedOrder != nil {
			existing.PinnedOrder = *req.PinnedOrder
		}
		// V2.16: local client tools are always enabled for all interactive bots; ignore legacy false payloads.
		existing.AllowClientTools = true

		// PRD v1.5 / V4.4: deprecated per-bot columns are always normalized to safe platform defaults on write.
		existing.Bio = ""
		existing.SystemPrompt = ""
		existing.ModelID = nil
		existing.AutoMemoryEnabled = true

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

// OrganizeBot atomically updates a bot's pin status, section assignment, and ordering within its destination zone.
// Pinning/unpinning strictly preserves section_id unless SectionID or ClearSection is explicitly provided.
func (s *Service) OrganizeBot(ctx context.Context, userID, botID string, req protocol.OrganizeBotRequest) (protocol.OrganizeBotResponse, error) {
	if req.ClearSection != nil && *req.ClearSection && req.SectionID != nil && strings.TrimSpace(*req.SectionID) != "" {
		return protocol.OrganizeBotResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "section_id and clear_section cannot both be set")
	}
	seenOrder := make(map[string]struct{}, len(req.OrderedBotIDs))
	for _, id := range req.OrderedBotIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			return protocol.OrganizeBotResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "ordered_bot_ids cannot contain empty IDs")
		}
		if _, dup := seenOrder[trimmed]; dup {
			return protocol.OrganizeBotResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "ordered_bot_ids cannot contain duplicate IDs")
		}
		seenOrder[trimmed] = struct{}{}
	}

	var targetDTO protocol.BotDTO
	var allDTOs []protocol.BotDTO
	var latestChangeSeq int64

	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		allBots, listErr := tx.ListBots(ctx, userID, "")
		if listErr != nil {
			return listErr
		}
		origByID := make(map[string]store.Bot, len(allBots))
		byID := make(map[string]store.Bot, len(allBots))
		for _, b := range allBots {
			origByID[b.ID] = cloneBot(b)
			byID[b.ID] = cloneBot(b)
		}

		target, ok := byID[botID]
		if !ok {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		for _, id := range req.OrderedBotIDs {
			if _, exists := byID[strings.TrimSpace(id)]; !exists {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot in ordered_bot_ids not found")
			}
		}

		oldIsPinned := target.IsPinned
		oldSectionID := cloneStringPtr(target.SectionID)

		newIsPinned := oldIsPinned
		if req.IsPinned != nil {
			newIsPinned = *req.IsPinned
		}

		newSectionID := cloneStringPtr(oldSectionID)
		if req.ClearSection != nil && *req.ClearSection {
			newSectionID = nil
		} else if req.SectionID != nil {
			trimmed := strings.TrimSpace(*req.SectionID)
			if trimmed == "" {
				newSectionID = nil
			} else {
				if _, secErr := tx.GetBotSectionByID(ctx, userID, trimmed); secErr != nil {
					if errors.Is(secErr, store.ErrNotFound) {
						return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "section not found")
					}
					return secErr
				}
				newSectionID = &trimmed
			}
		}

		sectionChanged := !sameStringPtr(oldSectionID, newSectionID)
		target.IsPinned = newIsPinned
		target.SectionID = cloneStringPtr(newSectionID)
		byID[botID] = target

		if newIsPinned {
			// Destination zone is the pinned grid.
			peers := make([]store.Bot, 0)
			for id, b := range byID {
				if id != botID && b.IsPinned {
					peers = append(peers, b)
				}
			}
			sortBotsByPinnedOrder(peers)

			destOrder := buildZoneOrder(botID, target, peers, req.OrderedBotIDs, req.TargetIndex, !oldIsPinned, true, byID)
			for idx, id := range destOrder {
				b := byID[id]
				b.PinnedOrder = idx
				byID[id] = b
			}

			// If section changed while staying pinned (e.g. context menu "Move to Section"),
			// place its background sort_order at the end of the new section for future unpinning.
			if sectionChanged {
				target = byID[botID]
				target.SortOrder = nextZoneSortOrderFromMap(byID, newSectionID, botID)
				byID[botID] = target
			}
		} else {
			// Destination zone is the target section (or ungrouped if newSectionID == nil).
			peers := make([]store.Bot, 0)
			for id, b := range byID {
				if id != botID && !b.IsPinned && sameStringPtr(b.SectionID, newSectionID) {
					peers = append(peers, b)
				}
			}
			sortBotsBySortOrder(peers)

			destOrder := buildZoneOrder(botID, target, peers, req.OrderedBotIDs, req.TargetIndex, sectionChanged, false, byID)
			for idx, id := range destOrder {
				b := byID[id]
				b.SortOrder = idx
				byID[id] = b
			}

			// If unpinned from pinned grid, compact remaining pinned bots cleanly.
			if oldIsPinned {
				remPinned := make([]store.Bot, 0)
				for _, b := range byID {
					if b.IsPinned {
						remPinned = append(remPinned, b)
					}
				}
				sortBotsByPinnedOrder(remPinned)
				for idx, b := range remPinned {
					b.PinnedOrder = idx
					byID[b.ID] = b
				}
			}
		}

		// If moved out of an unpinned section into another section, compact the old section cleanly.
		if !oldIsPinned && sectionChanged {
			remOld := make([]store.Bot, 0)
			for _, b := range byID {
				if !b.IsPinned && sameStringPtr(b.SectionID, oldSectionID) {
					remOld = append(remOld, b)
				}
			}
			sortBotsBySortOrder(remOld)
			for idx, b := range remOld {
				b.SortOrder = idx
				byID[b.ID] = b
			}
		}

		// Persist all changed bots deterministically.
		changedIDs := make([]string, 0)
		for id, cur := range byID {
			orig := origByID[id]
			if cur.IsPinned != orig.IsPinned ||
				!sameStringPtr(cur.SectionID, orig.SectionID) ||
				cur.SortOrder != orig.SortOrder ||
				cur.PinnedOrder != orig.PinnedOrder {
				changedIDs = append(changedIDs, id)
			}
		}
		sort.Strings(changedIDs)

		for _, id := range changedIDs {
			b := byID[id]
			b.Avatar = protocol.NormalizeBotAvatarIcon(b.Avatar)
			b.AvatarColor = protocol.NormalizeBotAvatarColor(b.AvatarColor)
			b.Bio = ""
			b.SystemPrompt = ""
			b.ModelID = nil
			b.AutoMemoryEnabled = true

			updated, upErr := tx.UpdateBot(ctx, b)
			if upErr != nil {
				if errors.Is(upErr, store.ErrNotFound) {
					return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
				}
				return upErr
			}
			byID[id] = updated
			dto := updated.ToDTO()
			payload, _ := json.Marshal(dto)
			seq, syncErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     userID,
				EntityType: protocol.SyncEntityBot,
				EntityID:   updated.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    payload,
			})
			if syncErr != nil {
				return syncErr
			}
			latestChangeSeq = seq
		}

		finalBots, finalErr := tx.ListBots(ctx, userID, "")
		if finalErr != nil {
			return finalErr
		}
		allDTOs = make([]protocol.BotDTO, 0, len(finalBots))
		for _, b := range finalBots {
			dto := b.ToDTO()
			if b.ID == botID {
				targetDTO = dto
			}
			allDTOs = append(allDTOs, dto)
		}
		return nil
	})
	if err != nil {
		return protocol.OrganizeBotResponse{}, err
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventBotUpdated,
		UserID:    userID,
		ChangeSeq: latestChangeSeq,
		Data: protocol.BotUpdatedEventData{
			BotID:     targetDTO.ID,
			Reordered: true,
			Bot:       &targetDTO,
			Bots:      allDTOs,
		},
	})
	return protocol.OrganizeBotResponse{
		Bot:  targetDTO,
		Bots: allDTOs,
	}, nil
}

// DeleteBot removes only the specified custom bot and its bot-scoped messages, topic segments,
// bot memories, and bot blocklist entries. Global personal profile memories (bot_id IS NULL) are strictly untouched.
// The default Fairy assistant cannot be deleted.
func (s *Service) DeleteBot(ctx context.Context, userID, botID string) error {
	type deletedAutoSync struct {
		id  string
		seq int64
	}
	type canceledHandoffSync struct {
		seq       int64
		messageID string
		dto       protocol.BrowserHandoffDTO
	}
	var (
		changeSeq            int64
		hadBotMCP            bool
		connChangeSeq        int64
		deletedEmailAutoSync []deletedAutoSync
		canceledHandoffs     []canceledHandoffSync
	)
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		existing, err := tx.GetBotByID(ctx, userID, botID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
			}
			return err
		}
		if existing.IsDefault {
			return httpx.NewError(http.StatusForbidden, protocol.ErrDefaultBotProtected, httpx.LocaleText(ctx, "默认 Fairy 助手不可删除", "The default Fairy assistant cannot be deleted"))
		}
		botMCPs, mcpErr := tx.ListBotMCPServers(ctx, userID, botID)
		if mcpErr != nil {
			return mcpErr
		}
		hadBotMCP = len(botMCPs) > 0
		botIDCopy := botID
		botEmailAutos, eaErr := tx.ListEmailAutomations(ctx, store.EmailAutomationFilter{
			UserID:        userID,
			BotID:         &botIDCopy,
			IncludePaused: true,
		})
		if eaErr != nil {
			return eaErr
		}
		waitingHandoffs, bhErr := tx.ListWaitingBrowserHandoffsByBot(ctx, userID, botID)
		if bhErr != nil {
			return bhErr
		}
		if err := tx.DeleteBotIsolated(ctx, userID, botID); err != nil {
			if errors.Is(err, store.ErrDefaultBotProtected) {
				return httpx.NewError(http.StatusForbidden, protocol.ErrDefaultBotProtected, httpx.LocaleText(ctx, "默认 Fairy 助手不可删除", "The default Fairy assistant cannot be deleted"))
			}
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
		if seqErr != nil {
			return seqErr
		}
		if hadBotMCP {
			connData := protocol.ConnectionUpdatedEventData{
				Kind:      "mcp_bot",
				SourceKey: "bot:" + botID,
				BotID:     botID,
			}
			connPayload, _ := json.Marshal(connData)
			connChangeSeq, seqErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     userID,
				EntityType: protocol.SyncEntityConnection,
				EntityID:   connData.SourceKey,
				Op:         protocol.SyncOpDelete,
				Payload:    connPayload,
			})
			if seqErr != nil {
				return seqErr
			}
		}
		for _, ea := range botEmailAutos {
			eaData := protocol.EmailAutomationUpdatedEventData{
				AutomationID: ea.ID,
				BotID:        botID,
				Deleted:      true,
			}
			eaPayload, _ := json.Marshal(eaData)
			eaSeq, eaSeqErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     userID,
				EntityType: protocol.SyncEntityEmailAutomation,
				EntityID:   ea.ID,
				Op:         protocol.SyncOpDelete,
				Payload:    eaPayload,
			})
			if eaSeqErr != nil {
				return eaSeqErr
			}
			deletedEmailAutoSync = append(deletedEmailAutoSync, deletedAutoSync{id: ea.ID, seq: eaSeq})
		}
		cancelNow := time.Now().UTC()
		for _, h := range waitingHandoffs {
			dto := h.ToDTO()
			dto.Status = protocol.BrowserHandoffCancelled
			dto.UpdatedAt = cancelNow
			rawH, _ := json.Marshal(dto)
			hSeq, hSeqErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     userID,
				EntityType: protocol.SyncEntityBrowserHandoff,
				EntityID:   h.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    rawH,
			})
			if hSeqErr != nil {
				return hSeqErr
			}
			canceledHandoffs = append(canceledHandoffs, canceledHandoffSync{
				seq:       hSeq,
				messageID: h.MessageID,
				dto:       dto,
			})
		}
		return nil
	})
	if err != nil {
		return err
	}

	if s.onAfterDeleteBot != nil {
		s.onAfterDeleteBot(context.Background())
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
	if hadBotMCP {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventConnectionUpdated,
			UserID:    userID,
			ChangeSeq: connChangeSeq,
			Data: protocol.ConnectionUpdatedEventData{
				Kind:      "mcp_bot",
				SourceKey: "bot:" + botID,
				BotID:     botID,
			},
		})
	}
	for _, deletedAuto := range deletedEmailAutoSync {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventEmailAutomationUpdated,
			UserID:    userID,
			ChangeSeq: deletedAuto.seq,
			Data: protocol.EmailAutomationUpdatedEventData{
				AutomationID: deletedAuto.id,
				BotID:        botID,
				Deleted:      true,
			},
		})
	}
	for _, ch := range canceledHandoffs {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventBrowserHandoffUpdated,
			UserID:    userID,
			ChangeSeq: ch.seq,
			Data: protocol.BrowserHandoffUpdatedEventData{
				BotID:     botID,
				MessageID: ch.messageID,
				Handoff:   ch.dto,
			},
		})
	}
	return nil
}

// MarkRead advances last_read_seq (idempotent even when already at zero unread), persists a sync event,
// and broadcasts UserEventBotUpdated so main and standalone windows clear unread badges in real time.
func (s *Service) MarkRead(ctx context.Context, userID, botID string, lastReadSeq int64) (protocol.BotDTO, error) {
	if lastReadSeq < 0 {
		return protocol.BotDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "last_read_seq must be non-negative")
	}

	var updated store.Bot
	var changeSeq int64
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var markErr error
		updated, markErr = tx.MarkBotRead(ctx, userID, botID, lastReadSeq)
		if markErr != nil {
			if errors.Is(markErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
			}
			return markErr
		}
		// V4.3 Phase 2 Spend Guard: user reading this bot's conversation resets active email automation unread streaks.
		_, _ = tx.ResetEmailAutomationUnreadStreakByBot(ctx, userID, botID)
		dto := updated.ToDTO()
		payload, _ := json.Marshal(dto)
		changeSeq, markErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityBot,
			EntityID:   updated.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return markErr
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

// --- Bot Sections (PRD v1.6 / V4.5) ---

func (s *Service) ListBotSections(ctx context.Context, userID string) (protocol.ListBotSectionsResponse, error) {
	sections, err := s.store.ListBotSections(ctx, userID)
	if err != nil {
		return protocol.ListBotSectionsResponse{}, err
	}
	out := make([]protocol.BotSectionDTO, 0, len(sections))
	for _, sec := range sections {
		out = append(out, sec.ToDTO())
	}
	return protocol.ListBotSectionsResponse{Sections: out}, nil
}

func (s *Service) CreateBotSection(ctx context.Context, userID string, req protocol.CreateBotSectionRequest) (protocol.BotSectionDTO, error) {
	name := strings.TrimSpace(req.Name)
	runeLen := utf8.RuneCountInString(name)
	if runeLen == 0 || runeLen > maxBotSectionNameRunes {
		return protocol.BotSectionDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "section name must be between 1 and 30 characters")
	}

	var created store.BotSection
	var changeSeq int64
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		existing, listErr := tx.ListBotSections(ctx, userID)
		if listErr != nil {
			return listErr
		}
		nextOrder := 0
		if len(existing) > 0 {
			maxOrder := existing[0].SortOrder
			for _, sec := range existing[1:] {
				if sec.SortOrder > maxOrder {
					maxOrder = sec.SortOrder
				}
			}
			nextOrder = maxOrder + 1
		}

		var createErr error
		created, createErr = tx.CreateBotSection(ctx, store.BotSection{
			UserID:    userID,
			Name:      name,
			SortOrder: nextOrder,
		})
		if createErr != nil {
			return createErr
		}
		dto := created.ToDTO()
		payload, _ := json.Marshal(dto)
		changeSeq, createErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityBotSection,
			EntityID:   created.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return createErr
	})
	if err != nil {
		return protocol.BotSectionDTO{}, err
	}

	dto := created.ToDTO()
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventBotSectionUpdated,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.BotSectionUpdatedEventData{
			SectionID: dto.ID,
			Section:   &dto,
		},
	})
	return dto, nil
}

func (s *Service) UpdateBotSection(ctx context.Context, userID, sectionID string, req protocol.UpdateBotSectionRequest) (protocol.BotSectionDTO, error) {
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		runeLen := utf8.RuneCountInString(name)
		if runeLen == 0 || runeLen > maxBotSectionNameRunes {
			return protocol.BotSectionDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "section name must be between 1 and 30 characters")
		}
	}
	if req.SortOrder != nil && *req.SortOrder < 0 {
		return protocol.BotSectionDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "sort_order must be non-negative")
	}

	var updated store.BotSection
	var changeSeq int64
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		existing, getErr := tx.GetBotSectionByID(ctx, userID, sectionID)
		if getErr != nil {
			if errors.Is(getErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "section not found")
			}
			return getErr
		}
		if req.Name != nil {
			existing.Name = strings.TrimSpace(*req.Name)
		}
		if req.SortOrder != nil {
			existing.SortOrder = *req.SortOrder
		}
		var upErr error
		updated, upErr = tx.UpdateBotSection(ctx, existing)
		if upErr != nil {
			if errors.Is(upErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "section not found")
			}
			return upErr
		}
		dto := updated.ToDTO()
		payload, _ := json.Marshal(dto)
		changeSeq, upErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityBotSection,
			EntityID:   updated.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return upErr
	})
	if err != nil {
		return protocol.BotSectionDTO{}, err
	}

	dto := updated.ToDTO()
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventBotSectionUpdated,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.BotSectionUpdatedEventData{
			SectionID: dto.ID,
			Section:   &dto,
		},
	})
	return dto, nil
}

// DeleteBotSection removes the section while strictly preserving every bot inside it (moving them to ungrouped).
func (s *Service) DeleteBotSection(ctx context.Context, userID, sectionID string) (protocol.DeleteBotSectionResponse, error) {
	var ungrouped []protocol.BotDTO
	var ungroupedSeqs []int64
	var deleteChangeSeq int64

	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		affected, delErr := tx.DeleteBotSection(ctx, userID, sectionID)
		if delErr != nil {
			if errors.Is(delErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "section not found")
			}
			return delErr
		}
		payload, _ := json.Marshal(map[string]any{"section_id": sectionID, "deleted": true})
		var syncErr error
		deleteChangeSeq, syncErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityBotSection,
			EntityID:   sectionID,
			Op:         protocol.SyncOpDelete,
			Payload:    payload,
		})
		if syncErr != nil {
			return syncErr
		}
		ungrouped = make([]protocol.BotDTO, 0, len(affected))
		ungroupedSeqs = make([]int64, 0, len(affected))
		for _, b := range affected {
			dto := b.ToDTO()
			bPayload, _ := json.Marshal(dto)
			bSeq, bErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     userID,
				EntityType: protocol.SyncEntityBot,
				EntityID:   b.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    bPayload,
			})
			if bErr != nil {
				return bErr
			}
			ungrouped = append(ungrouped, dto)
			ungroupedSeqs = append(ungroupedSeqs, bSeq)
		}
		return nil
	})
	if err != nil {
		return protocol.DeleteBotSectionResponse{}, err
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventBotSectionUpdated,
		UserID:    userID,
		ChangeSeq: deleteChangeSeq,
		Data: protocol.BotSectionUpdatedEventData{
			SectionID: sectionID,
			Deleted:   true,
		},
	})
	ungroupedIDs := make([]string, 0, len(ungrouped))
	for i := range ungrouped {
		dto := ungrouped[i]
		ungroupedIDs = append(ungroupedIDs, dto.ID)
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventBotUpdated,
			UserID:    userID,
			ChangeSeq: ungroupedSeqs[i],
			Data: protocol.BotUpdatedEventData{
				BotID: dto.ID,
				Bot:   &dto,
			},
		})
	}
	return protocol.DeleteBotSectionResponse{
		Deleted:         true,
		SectionID:       sectionID,
		UngroupedBotIDs: ungroupedIDs,
	}, nil
}

func (s *Service) ReorderBotSections(ctx context.Context, userID string, req protocol.ReorderBotSectionsRequest) (protocol.ListBotSectionsResponse, error) {
	seen := make(map[string]struct{}, len(req.SectionIDs))
	cleanedIDs := make([]string, 0, len(req.SectionIDs))
	for _, raw := range req.SectionIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			return protocol.ListBotSectionsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "section_ids cannot contain empty IDs")
		}
		if _, dup := seen[id]; dup {
			return protocol.ListBotSectionsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "section_ids cannot contain duplicate IDs")
		}
		seen[id] = struct{}{}
		cleanedIDs = append(cleanedIDs, id)
	}

	var finalDTOs []protocol.BotSectionDTO
	var latestChangeSeq int64
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		existing, listErr := tx.ListBotSections(ctx, userID)
		if listErr != nil {
			return listErr
		}
		byID := make(map[string]store.BotSection, len(existing))
		for _, sec := range existing {
			byID[sec.ID] = sec
		}
		for _, id := range cleanedIDs {
			if _, ok := byID[id]; !ok {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "section not found")
			}
		}

		ordered := make([]store.BotSection, 0, len(existing))
		for _, id := range cleanedIDs {
			ordered = append(ordered, byID[id])
		}
		for _, sec := range existing {
			if _, included := seen[sec.ID]; !included {
				ordered = append(ordered, sec)
			}
		}

		finalDTOs = make([]protocol.BotSectionDTO, 0, len(ordered))
		for idx, sec := range ordered {
			if sec.SortOrder != idx {
				sec.SortOrder = idx
				updated, upErr := tx.UpdateBotSection(ctx, sec)
				if upErr != nil {
					return upErr
				}
				sec = updated
				dto := sec.ToDTO()
				payload, _ := json.Marshal(dto)
				seq, syncErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
					UserID:     userID,
					EntityType: protocol.SyncEntityBotSection,
					EntityID:   sec.ID,
					Op:         protocol.SyncOpUpsert,
					Payload:    payload,
				})
				if syncErr != nil {
					return syncErr
				}
				latestChangeSeq = seq
			}
			finalDTOs = append(finalDTOs, sec.ToDTO())
		}
		return nil
	})
	if err != nil {
		return protocol.ListBotSectionsResponse{}, err
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventBotSectionUpdated,
		UserID:    userID,
		ChangeSeq: latestChangeSeq,
		Data: protocol.BotSectionUpdatedEventData{
			Reordered: true,
			Sections:  finalDTOs,
		},
	})
	return protocol.ListBotSectionsResponse{Sections: finalDTOs}, nil
}

// --- Helpers ---

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneBot(b store.Bot) store.Bot {
	b.SectionID = cloneStringPtr(b.SectionID)
	b.ActiveRunID = cloneStringPtr(b.ActiveRunID)
	b.ModelID = cloneStringPtr(b.ModelID)
	return b
}

func sameStringPtr(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func nextPinnedOrder(bots []store.Bot) int {
	maxOrder := -1
	for _, b := range bots {
		if b.IsPinned && b.PinnedOrder > maxOrder {
			maxOrder = b.PinnedOrder
		}
	}
	return maxOrder + 1
}

func nextZoneSortOrder(bots []store.Bot, sectionID *string) int {
	maxOrder := -1
	for _, b := range bots {
		if !b.IsPinned && sameStringPtr(b.SectionID, sectionID) && b.SortOrder > maxOrder {
			maxOrder = b.SortOrder
		}
	}
	return maxOrder + 1
}

func nextZoneSortOrderFromMap(byID map[string]store.Bot, sectionID *string, excludeID string) int {
	maxOrder := -1
	for id, b := range byID {
		if id != excludeID && !b.IsPinned && sameStringPtr(b.SectionID, sectionID) && b.SortOrder > maxOrder {
			maxOrder = b.SortOrder
		}
	}
	return maxOrder + 1
}

func sortBotsByPinnedOrder(bots []store.Bot) {
	sort.Slice(bots, func(i, j int) bool {
		if bots[i].PinnedOrder != bots[j].PinnedOrder {
			return bots[i].PinnedOrder < bots[j].PinnedOrder
		}
		if !bots[i].CreatedAt.Equal(bots[j].CreatedAt) {
			return bots[i].CreatedAt.Before(bots[j].CreatedAt)
		}
		return bots[i].ID < bots[j].ID
	})
}

func sortBotsBySortOrder(bots []store.Bot) {
	sort.Slice(bots, func(i, j int) bool {
		if bots[i].SortOrder != bots[j].SortOrder {
			return bots[i].SortOrder < bots[j].SortOrder
		}
		if !bots[i].CreatedAt.Equal(bots[j].CreatedAt) {
			return bots[i].CreatedAt.Before(bots[j].CreatedAt)
		}
		return bots[i].ID < bots[j].ID
	})
}

func buildZoneOrder(
	targetID string,
	target store.Bot,
	peers []store.Bot,
	explicitOrder []string,
	targetIndex *int,
	appendIfNoIndex bool,
	isPinnedZone bool,
	byID map[string]store.Bot,
) []string {
	zoneSet := make(map[string]struct{}, len(peers)+1)
	zoneSet[targetID] = struct{}{}
	for _, p := range peers {
		zoneSet[p.ID] = struct{}{}
	}

	if len(explicitOrder) > 0 {
		out := make([]string, 0, len(zoneSet))
		added := make(map[string]struct{}, len(zoneSet))
		for _, raw := range explicitOrder {
			id := strings.TrimSpace(raw)
			if _, inZone := zoneSet[id]; inZone {
				out = append(out, id)
				added[id] = struct{}{}
			}
		}
		// Append any omitted zone members in their deterministic relative order.
		remaining := make([]store.Bot, 0)
		for id := range zoneSet {
			if _, ok := added[id]; !ok {
				remaining = append(remaining, byID[id])
			}
		}
		if isPinnedZone {
			sortBotsByPinnedOrder(remaining)
		} else {
			sortBotsBySortOrder(remaining)
		}
		for _, b := range remaining {
			out = append(out, b.ID)
		}
		return out
	}

	if targetIndex != nil {
		idx := *targetIndex
		if idx < 0 {
			idx = 0
		}
		if idx > len(peers) {
			idx = len(peers)
		}
		out := make([]string, 0, len(peers)+1)
		for i := 0; i < idx; i++ {
			out = append(out, peers[i].ID)
		}
		out = append(out, targetID)
		for i := idx; i < len(peers); i++ {
			out = append(out, peers[i].ID)
		}
		return out
	}

	if appendIfNoIndex {
		out := make([]string, 0, len(peers)+1)
		for _, p := range peers {
			out = append(out, p.ID)
		}
		out = append(out, targetID)
		return out
	}

	// Preserve existing order by sorting target together with peers using its existing order key.
	combined := make([]store.Bot, 0, len(peers)+1)
	combined = append(combined, peers...)
	combined = append(combined, target)
	if isPinnedZone {
		sortBotsByPinnedOrder(combined)
	} else {
		sortBotsBySortOrder(combined)
	}
	out := make([]string, 0, len(combined))
	for _, b := range combined {
		out = append(out, b.ID)
	}
	return out
}
