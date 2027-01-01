package sync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type Service struct {
	store store.Store
	bus   realtime.RealtimeBus
	nowFn func() time.Time
}

func NewService(st store.Store, bus realtime.RealtimeBus) *Service {
	return &Service{
		store: st,
		bus:   bus,
		nowFn: time.Now,
	}
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) Bootstrap(ctx context.Context, userID string) (protocol.SyncBootstrapResponse, error) {
	v25, err := s.BootstrapV25(ctx, userID)
	if err != nil {
		return protocol.SyncBootstrapResponse{}, err
	}
	return v25.SyncBootstrapResponse, nil
}

func (s *Service) BootstrapV25(ctx context.Context, userID string) (store.SyncBootstrapResponseV25, error) {
	now := s.now()
	user, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.SyncBootstrapResponseV25{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "user not found")
		}
		return store.SyncBootstrapResponseV25{}, err
	}

	if user.Status == protocol.UserStatusActive {
		if err := s.ensureDefaultBot(ctx, userID); err != nil {
			return store.SyncBootstrapResponseV25{}, err
		}
	}

	bots, err := s.store.ListBots(ctx, userID, "")
	if err != nil {
		return store.SyncBootstrapResponseV25{}, err
	}
	botDTOs := make([]protocol.BotDTO, 0, len(bots))
	for _, b := range bots {
		botDTOs = append(botDTOs, b.ToDTO())
	}

	sections, err := s.store.ListBotSections(ctx, userID)
	if err != nil {
		return store.SyncBootstrapResponseV25{}, err
	}
	sectionDTOs := make([]protocol.BotSectionDTO, 0, len(sections))
	for _, sec := range sections {
		sectionDTOs = append(sectionDTOs, sec.ToDTO())
	}

	models, err := s.store.ListModels(ctx, true)
	if err != nil {
		return store.SyncBootstrapResponseV25{}, err
	}
	modelDTOs := make([]protocol.ModelDTO, 0, len(models))
	for _, m := range models {
		modelDTOs = append(modelDTOs, m.ToDTO())
	}

	hot := protocol.MemoryTierHot
	globalMems, err := s.store.ListMemories(ctx, store.MemoryFilter{
		UserID:   userID,
		Scope:    protocol.MemoryScopeGlobal,
		Tier:     &hot,
		Statuses: []protocol.MemoryStatus{protocol.MemoryStatusActive},
		Now:      now,
	})
	if err != nil {
		return store.SyncBootstrapResponseV25{}, err
	}
	memDTOs := make([]protocol.MemoryDTO, 0, len(globalMems))
	for _, m := range globalMems {
		memDTOs = append(memDTOs, m.ToDTO())
	}

	activeSends, err := s.store.ListActiveScheduledSendsByUser(ctx, userID)
	if err != nil {
		return store.SyncBootstrapResponseV25{}, err
	}
	sendDTOs := make([]store.ScheduledSendDTO, 0, len(activeSends))
	for _, ss := range activeSends {
		sendDTOs = append(sendDTOs, ss.ToDTO())
	}

	latestSeq, err := s.store.GetLatestSyncSeq(ctx, userID)
	if err != nil {
		return store.SyncBootstrapResponseV25{}, err
	}

	return store.SyncBootstrapResponseV25{
		SyncBootstrapResponse: protocol.SyncBootstrapResponse{
			User:           user.ToDTO(),
			Bots:           botDTOs,
			BotSections:    sectionDTOs,
			Models:         modelDTOs,
			GlobalMemories: memDTOs,
			ChangeSeq:      latestSeq,
			ServerTime:     now,
		},
		ScheduledSends: sendDTOs,
	}, nil
}

func (s *Service) ListChanges(ctx context.Context, userID string, sinceSeq int64, limit int) (protocol.SyncChangesResponse, error) {
	if sinceSeq < 0 {
		sinceSeq = 0
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}

	events, hasMore, err := s.store.ListSyncEvents(ctx, userID, sinceSeq, limit)
	if err != nil {
		return protocol.SyncChangesResponse{}, err
	}
	latestSeq, err := s.store.GetLatestSyncSeq(ctx, userID)
	if err != nil {
		return protocol.SyncChangesResponse{}, err
	}
	oldestSeq, err := s.store.GetOldestSyncSeq(ctx, userID)
	if err != nil {
		return protocol.SyncChangesResponse{}, err
	}

	resetNeeded := sinceSeq > 0 && oldestSeq > 0 && sinceSeq < oldestSeq-1

	dtos := make([]protocol.SyncEventDTO, 0, len(events))
	for _, e := range events {
		var payload any
		if len(e.Payload) > 0 {
			_ = json.Unmarshal(e.Payload, &payload)
		}
		if e.EntityType == protocol.SyncEntityMessage && e.Op == protocol.SyncOpUpsert {
			payload = sanitizeSyncMessagePayload(payload)
		}
		dtos = append(dtos, protocol.SyncEventDTO{
			ChangeSeq:  e.ChangeSeq,
			UserID:     e.UserID,
			EntityType: e.EntityType,
			EntityID:   e.EntityID,
			Op:         e.Op,
			Payload:    payload,
			CreatedAt:  e.CreatedAt,
		})
	}

	return protocol.SyncChangesResponse{
		Events:      dtos,
		LatestSeq:   latestSeq,
		HasMore:     hasMore,
		ResetNeeded: resetNeeded,
	}, nil
}

func (s *Service) SubscribeUserEvents(ctx context.Context, userID string) (realtime.Subscription, error) {
	if s.bus == nil {
		return nil, httpx.NewError(http.StatusServiceUnavailable, protocol.ErrInternal, "realtime bus unavailable")
	}
	return s.bus.Subscribe(ctx, realtime.UserEventsChannel(userID))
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

// sanitizeSyncMessagePayload strips deprecated todo_items and legacy type=="todo" ui_blocks
// from historical message upsert sync payloads while keeping non-todo UI blocks intact.
func sanitizeSyncMessagePayload(payload any) any {
	m, ok := payload.(map[string]any)
	if !ok || m == nil {
		return payload
	}
	delete(m, "todo_items")
	if rawBlocks, hasBlocks := m["ui_blocks"]; hasBlocks {
		if blocks, ok := rawBlocks.([]any); ok {
			filtered := make([]any, 0, len(blocks))
			for _, item := range blocks {
				if blk, ok := item.(map[string]any); ok {
					if typ, ok := blk["type"].(string); ok && strings.EqualFold(strings.TrimSpace(typ), "todo") {
						continue
					}
				}
				filtered = append(filtered, item)
			}
			if len(filtered) == 0 {
				delete(m, "ui_blocks")
			} else {
				m["ui_blocks"] = filtered
			}
		}
	}
	return m
}
