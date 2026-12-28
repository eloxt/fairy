package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	DefaultScheduledSendInterval  = 5 * time.Second
	HoldingScheduledSendInterval  = 3 * time.Second
	MaxScheduledSendContentRunes  = 4000
	MaxScheduledSendAhead         = 30 * 24 * time.Hour
	MaxScheduledSendHoldDuration  = 2 * time.Hour
	StaleDispatchingSendTimeout   = 2 * time.Minute
	scheduledSendBatchSize        = 20
)

// ScheduledSendSender dispatches a due one-shot scheduled message through the chat send pipeline.
type ScheduledSendSender interface {
	SendMessage(ctx context.Context, userID, botID string, req protocol.SendMessageRequest) (protocol.SendMessageResponse, error)
}

// UnattendedScheduledSendSender is implemented by chat.Service to enforce unattended security
// boundaries (write-tool depth approval, no verbal approval, no schedule mutation, 2h approval TTL).
type UnattendedScheduledSendSender interface {
	SendScheduledMessage(ctx context.Context, userID, botID string, req protocol.SendMessageRequest) (protocol.SendMessageResponse, error)
}

// UpsertScheduledSendRequest is the wire request body for PUT /v1/bots/{id}/scheduled-send.
type UpsertScheduledSendRequest struct {
	Content string                    `json:"content"`
	SendAt  time.Time                 `json:"send_at"`
	Source  store.ScheduledSendSource `json:"source,omitempty"`
}

// GetScheduledSendResponse is the wire response for GET /v1/bots/{id}/scheduled-send.
type GetScheduledSendResponse struct {
	ScheduledSend *store.ScheduledSendDTO `json:"scheduled_send"`
}

func (s *Service) SetScheduledSendSender(sender ScheduledSendSender) {
	s.cfgMu.Lock()
	s.scheduledSendSender = sender
	s.cfgMu.Unlock()
}

func (s *Service) getScheduledSendSender() ScheduledSendSender {
	s.cfgMu.RLock()
	sender := s.scheduledSendSender
	s.cfgMu.RUnlock()
	return sender
}

func (s *Service) GetScheduledSend(ctx context.Context, userID, botID string) (*store.ScheduledSendDTO, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "bot_id is required")
	}
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return nil, err
	}
	active, err := s.store.GetActiveScheduledSend(ctx, userID, botID)
	if err != nil {
		return nil, err
	}
	if active == nil {
		return nil, nil
	}
	dto := active.ToDTO()
	return &dto, nil
}

func (s *Service) UpsertScheduledSend(ctx context.Context, userID, botID string, req UpsertScheduledSendRequest) (store.ScheduledSendDTO, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return store.ScheduledSendDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "bot_id is required")
	}
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.ScheduledSendDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return store.ScheduledSendDTO{}, err
	}

	content := strings.TrimSpace(req.Content)
	if content == "" {
		return store.ScheduledSendDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "content is required")
	}
	if utf8.RuneCountInString(content) > MaxScheduledSendContentRunes {
		return store.ScheduledSendDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "content exceeds 4000 characters")
	}
	if req.SendAt.IsZero() {
		return store.ScheduledSendDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "send_at is required")
	}
	now := s.now()
	sendAt := req.SendAt.UTC()
	if sendAt.After(now.Add(MaxScheduledSendAhead)) {
		return store.ScheduledSendDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "send_at cannot be more than 30 days in the future")
	}

	source := req.Source
	if source == "" {
		source = store.ScheduledSendSourceManual
	}
	if source != store.ScheduledSendSourceManual && source != store.ScheduledSendSourceRateLimitResume {
		return store.ScheduledSendDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid scheduled_send source")
	}

	var (
		dto       store.ScheduledSendDTO
		changeSeq int64
	)
	err := s.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		saved, txErr := tx.UpsertScheduledSend(txCtx, store.BotScheduledSend{
			ID:        uuid.NewString(),
			UserID:    userID,
			BotID:     botID,
			Content:   content,
			SendAt:    sendAt,
			Status:    store.ScheduledSendStatusPending,
			Source:    source,
			CreatedAt: now,
			UpdatedAt: now,
		})
		if txErr != nil {
			return txErr
		}
		dto = saved.ToDTO()
		raw, _ := json.Marshal(dto)
		changeSeq, txErr = tx.AppendSyncEvent(txCtx, store.SyncEvent{
			UserID:     userID,
			EntityType: store.SyncEntityScheduledSend,
			EntityID:   saved.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    raw,
		})
		return txErr
	})
	if err != nil {
		return store.ScheduledSendDTO{}, err
	}

	s.publishScheduledSendUpdated(ctx, userID, botID, &dto, changeSeq)
	return dto, nil
}

func (s *Service) CancelScheduledSend(ctx context.Context, userID, botID string) (bool, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return false, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "bot_id is required")
	}
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return false, err
	}

	now := s.now()
	var (
		canceled  bool
		changeSeq int64
	)
	err := s.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		active, gErr := tx.GetActiveScheduledSend(txCtx, userID, botID)
		if gErr != nil {
			return gErr
		}
		ok, txErr := tx.CancelScheduledSend(txCtx, userID, botID, now)
		if txErr != nil {
			return txErr
		}
		canceled = ok
		if ok && active != nil {
			raw, _ := json.Marshal(store.ScheduledSendUpdatedEventData{
				BotID:         botID,
				ScheduledSend: nil,
			})
			changeSeq, txErr = tx.AppendSyncEvent(txCtx, store.SyncEvent{
				UserID:     userID,
				EntityType: store.SyncEntityScheduledSend,
				EntityID:   active.ID,
				Op:         protocol.SyncOpDelete,
				Payload:    raw,
			})
			return txErr
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if canceled {
		s.publishScheduledSendUpdated(ctx, userID, botID, nil, changeSeq)
	}
	return canceled, nil
}

// ProcessDueScheduledSends dispatches due one-shot bot_scheduled_sends, holding with 3s backoff
// whenever the target bot is currently busy or waiting on an approval/question card.
func (s *Service) ProcessDueScheduledSends(ctx context.Context) (processed int, hasHolding bool, err error) {
	sender := s.getScheduledSendSender()
	if sender == nil {
		return 0, false, nil
	}
	now := s.now()
	// Reclaim any rows left in 'dispatching' across process restarts before scanning due rows.
	if _, rErr := s.store.ReclaimStaleDispatchingScheduledSends(ctx, now.Add(-StaleDispatchingSendTimeout), now, MaxScheduledSendHoldDuration); rErr != nil {
		slog.Warn("reclaim stale dispatching scheduled sends failed", "error", rErr)
	}
	due, err := s.store.ListDueScheduledSends(ctx, now, scheduledSendBatchSize)
	if err != nil {
		return 0, false, err
	}

	for _, ss := range due {
		if ctx.Err() != nil {
			return processed, hasHolding, ctx.Err()
		}

		user, uErr := s.store.GetUserByID(ctx, ss.UserID)
		if uErr != nil || user.Status != protocol.UserStatusActive {
			s.failScheduledSend(ctx, ss, "user not active", now)
			continue
		}
		bot, bErr := s.store.GetBotByID(ctx, ss.UserID, ss.BotID)
		if bErr != nil || bot.DeletedAt != nil {
			s.failScheduledSend(ctx, ss, "bot deleted", now)
			continue
		}

		if s.isBotBusyForScheduledSend(ctx, bot, now) {
			if s.holdOrFailBusyScheduledSend(ctx, ss, now) {
				hasHolding = true
			}
			continue
		}

		claimedRow, claimed, cErr := s.store.ClaimScheduledSendForDispatch(ctx, ss.ID, now)
		if cErr != nil {
			slog.Warn("scheduled_send claim failed", "id", ss.ID, "error", cErr)
			continue
		}
		if !claimed {
			continue
		}

		sendReq := protocol.SendMessageRequest{
			ClientMsgID: ss.ID,
			Content:     ss.Content,
		}
		var (
			resp    protocol.SendMessageResponse
			sendErr error
		)
		if unattendedSender, ok := sender.(UnattendedScheduledSendSender); ok {
			resp, sendErr = unattendedSender.SendScheduledMessage(ctx, ss.UserID, ss.BotID, sendReq)
		} else {
			resp, sendErr = sender.SendMessage(ctx, ss.UserID, ss.BotID, sendReq)
		}
		if sendErr != nil {
			if isBotBusyError(sendErr) && now.Sub(ss.SendAt) < MaxScheduledSendHoldDuration {
				// Atomically return this exact dispatching row to 'holding' unless the user
				// concurrently created a newer scheduled send (in which case this stale row
				// is cleanly canceled without touching the newer one or leaving a ghost row).
				held, reheld, rErr := s.store.ReholdDispatchingScheduledSend(ctx, claimedRow.ID, now.Add(HoldingScheduledSendInterval), ss.Attempts+1, "bot_busy", s.now())
				if rErr == nil {
					if reheld {
						dto := held.ToDTO()
						s.publishScheduledSendUpdated(ctx, ss.UserID, ss.BotID, &dto, 0)
						hasHolding = true
					}
					continue
				}
			}
			s.failScheduledSend(ctx, claimedRow, sendErr.Error(), s.now())
			continue
		}

		processed++
		if _, mErr := s.store.MarkScheduledSendSent(ctx, claimedRow.ID, resp.UserMessage.ID, s.now()); mErr != nil {
			slog.Warn("scheduled_send mark sent failed", "id", claimedRow.ID, "error", mErr)
		}
		raw, _ := json.Marshal(store.ScheduledSendUpdatedEventData{
			BotID:         ss.BotID,
			ScheduledSend: nil,
		})
		seq, _ := s.store.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     ss.UserID,
			EntityType: store.SyncEntityScheduledSend,
			EntityID:   ss.ID,
			Op:         protocol.SyncOpDelete,
			Payload:    raw,
		})
		s.publishScheduledSendUpdated(ctx, ss.UserID, ss.BotID, nil, seq)
	}
	if !hasHolding {
		if activeHolding, hErr := s.store.HasActiveHoldingScheduledSends(ctx); hErr == nil && activeHolding {
			hasHolding = true
		}
	}
	return processed, hasHolding, nil
}

func (s *Service) isBotBusyForScheduledSend(ctx context.Context, bot store.Bot, now time.Time) bool {
	if bot.ActiveRunID != nil && strings.TrimSpace(*bot.ActiveRunID) != "" {
		return true
	}
	pendingStatus := protocol.ToolApprovalPending
	if apps, err := s.store.ListToolApprovalsByBot(ctx, bot.UserID, bot.ID, &pendingStatus); err == nil {
		for _, a := range apps {
			if a.ExpiresAt.After(now) {
				return true
			}
		}
	}
	if qs, err := s.store.ListPendingToolQuestionsByBot(ctx, bot.UserID, bot.ID); err == nil && len(qs) > 0 {
		return true
	}
	return false
}

func (s *Service) holdOrFailBusyScheduledSend(ctx context.Context, ss store.BotScheduledSend, now time.Time) bool {
	if now.Sub(ss.SendAt) >= MaxScheduledSendHoldDuration {
		s.failScheduledSend(ctx, ss, "助手持续繁忙，定时发送等待超过 2 小时已取消", now)
		return false
	}
	held, err := s.store.MarkScheduledSendHolding(ctx, ss.ID, now.Add(HoldingScheduledSendInterval), ss.Attempts+1, "bot_busy", now)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			slog.Warn("scheduled_send mark holding failed", "id", ss.ID, "error", err)
		}
		return false
	}
	dto := held.ToDTO()
	s.publishScheduledSendUpdated(ctx, ss.UserID, ss.BotID, &dto, 0)
	return true
}

func (s *Service) failScheduledSend(ctx context.Context, ss store.BotScheduledSend, errMsg string, now time.Time) {
	if _, err := s.store.MarkScheduledSendFailed(ctx, ss.ID, errMsg, now); err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			slog.Warn("scheduled_send mark failed error", "id", ss.ID, "error", err)
		}
		return
	}
	raw, _ := json.Marshal(store.ScheduledSendUpdatedEventData{
		BotID:         ss.BotID,
		ScheduledSend: nil,
	})
	seq, _ := s.store.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     ss.UserID,
		EntityType: store.SyncEntityScheduledSend,
		EntityID:   ss.ID,
		Op:         protocol.SyncOpDelete,
		Payload:    raw,
	})
	s.publishScheduledSendUpdated(ctx, ss.UserID, ss.BotID, nil, seq)
}

func (s *Service) publishScheduledSendUpdated(ctx context.Context, userID, botID string, dto *store.ScheduledSendDTO, changeSeq int64) {
	if s.bus == nil {
		return
	}
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     store.UserEventScheduledSendUpdated,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: store.ScheduledSendUpdatedEventData{
			BotID:         botID,
			ScheduledSend: dto,
		},
	})
}
