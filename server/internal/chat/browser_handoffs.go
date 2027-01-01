package chat

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/clienttools"
	"github.com/eloxt/fairy/server/internal/config"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	defaultBrowserHandoffTTL = 15 * time.Minute
	browserQRRequestTimeout  = 5 * time.Second
	maxBrowserQRImageBytes   = 512 * 1024 // 512 KiB strict memory ceiling
	maxBrowserHandoffNote    = 1000
)

type browserHandoffContinuation struct {
	Pending                 agent.PendingBrowserHandoff `json:"pending"`
	RecallMeta              *protocol.RecallMetaDTO     `json:"recall_meta,omitempty"`
	MemoryEvents            []protocol.MemoryEventDTO   `json:"memory_events,omitempty"`
	ToolTraces              []protocol.ToolTraceDTO     `json:"tool_traces,omitempty"`
	UIBlocks                []protocol.UIBlockDTO       `json:"ui_blocks,omitempty"`
	TodoItems               []protocol.TodoItemDTO      `json:"todo_items,omitempty"`
	UserMessageID           string                      `json:"user_message_id,omitempty"`
	TopicSwitched           bool                        `json:"topic_switched,omitempty"`
	ClientInstanceID        string                      `json:"client_instance_id,omitempty"`
	SentBubbleCount         int                         `json:"sent_bubble_count,omitempty"`
	LastBubbleMessageID     string                      `json:"last_bubble_message_id,omitempty"`
	LastNotificationSummary string                      `json:"last_notification_summary,omitempty"`
	SendMessageMode         bool                        `json:"send_message_mode,omitempty"`
	AnchorIsCarrier         bool                        `json:"anchor_is_carrier,omitempty"`
	PersistedToolTraceCount int                         `json:"persisted_tool_trace_count,omitempty"`
	PersistedUIBlockCount   int                         `json:"persisted_ui_block_count,omitempty"`
	PersistedTodoItemCount  int                         `json:"persisted_todo_item_count,omitempty"`
	RequestLocale           string                      `json:"request_locale,omitempty"`
}

func normalizeWebOrigin(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return ""
	}
	return scheme + "://" + strings.ToLower(u.Host)
}

func appendUniqueWebOrigin(origins []string, raw string) []string {
	o := normalizeWebOrigin(raw)
	if o == "" {
		return origins
	}
	for _, existing := range origins {
		if existing == o {
			return origins
		}
	}
	return append(origins, o)
}

func (s *Service) makeBrowserSnapshotPruner() func(messages []llm.ChatMessage) ([]llm.ChatMessage, int) {
	return func(messages []llm.ChatMessage) ([]llm.ChatMessage, int) {
		return chatctx.PruneBrowserSnapshots(messages, chatctx.BrowserSnapshotPruneOptions{})
	}
}

func (s *Service) finalizeAwaitingBrowserHuman(
	ctx context.Context,
	rs *runState,
	bot store.Bot,
	userMsgID string,
	tracker *turnBubbleTracker,
	assistantMsg store.Message,
	result agent.TurnResult,
	recallMeta *protocol.RecallMetaDTO,
	allMemEvents []protocol.MemoryEventDTO,
	topicSwitched bool,
	clientInstanceID string,
	releaseLock func(protocol.MessageStatus, bool),
	publishEvent func(protocol.SSEEventType, any),
) {
	pending := result.PendingBrowserHandoff
	if pending == nil {
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, errors.New("missing pending browser handoff snapshot"), nil, releaseLock, publishEvent)
		return
	}

	effectiveInstanceID := strings.TrimSpace(pending.ClientInstanceID)
	if effectiveInstanceID == "" {
		effectiveInstanceID = strings.TrimSpace(clientInstanceID)
	}

	deviceName := ""
	if effectiveInstanceID != "" && s.clientToolsHub != nil {
		if rec, pErr := s.clientToolsHub.GetPresence(ctx, bot.UserID, effectiveInstanceID); pErr == nil && rec != nil {
			deviceName = strings.TrimSpace(rec.EffectiveDeviceNameForLocale(httpx.LocaleFromContext(ctx)))
		}
	}

	sentBubbleCount := pending.SentBubbleCount
	lastBubbleID := strings.TrimSpace(pending.LastBubbleMessageID)
	lastNotifSummary := strings.TrimSpace(pending.LastNotificationSummary)
	sendMessageMode := false
	if tracker != nil {
		if tc := tracker.totalBubbleCount(); tc > sentBubbleCount {
			sentBubbleCount = tc
		}
		if id := tracker.lastBubbleID(); id != "" {
			lastBubbleID = id
		}
		if ns := tracker.effectiveLastNotifSummary(result); ns != "" {
			lastNotifSummary = ns
		}
		sendMessageMode = tracker.sendMessageMode
	}

	pendingCopy := *pending
	pendingCopy.TaintedByWeb = true
	pendingCopy.TaintedOrigins = appendUniqueWebOrigin(append([]string(nil), pendingCopy.TaintedOrigins...), pendingCopy.URLAtPause)

	contBytes, err := json.Marshal(browserHandoffContinuation{
		Pending:                 pendingCopy,
		RecallMeta:              recallMeta,
		MemoryEvents:            allMemEvents,
		ToolTraces:              result.ToolTraces,
		UIBlocks:                result.UIBlocks,
		TodoItems:               result.TodoItems,
		UserMessageID:           userMsgID,
		TopicSwitched:           topicSwitched,
		ClientInstanceID:        effectiveInstanceID,
		SentBubbleCount:         sentBubbleCount,
		LastBubbleMessageID:     lastBubbleID,
		LastNotificationSummary: lastNotifSummary,
		SendMessageMode:         sendMessageMode,
		AnchorIsCarrier:         assistantMsg.IsCarrier,
		PersistedToolTraceCount: len(result.ToolTraces),
		PersistedUIBlockCount:   len(result.UIBlocks),
		PersistedTodoItemCount:  len(result.TodoItems),
		RequestLocale:           httpx.LocaleFromContext(ctx),
	})
	if err != nil {
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, fmt.Errorf("marshal browser handoff continuation: %w", err), nil, releaseLock, publishEvent)
		return
	}
	contEnc, err := config.EncryptSecret(s.secretKey, string(contBytes))
	if err != nil {
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, fmt.Errorf("encrypt browser handoff continuation: %w", err), nil, releaseLock, publishEvent)
		return
	}

	now := s.now()
	runIDCopy := rs.runID
	expiresAt := now.Add(defaultBrowserHandoffTTL)

	var (
		savedHandoff store.BrowserHandoff
		handoffDTO   protocol.BrowserHandoffDTO
		msgDTO       protocol.MessageDTO
		msgSeq       int64
		hSeq         int64
		preview      string
	)

	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var txErr error
		savedHandoff, txErr = tx.CreateBrowserHandoff(ctx, store.BrowserHandoff{
			ID:                   uuid.NewString(),
			UserID:               bot.UserID,
			BotID:                bot.ID,
			MessageID:            assistantMsg.ID,
			RunID:                &runIDCopy,
			ToolCallID:           pending.ToolCall.ID,
			ClientInstanceID:     effectiveInstanceID,
			DeviceName:           deviceName,
			Kind:                 pending.Kind,
			Reason:               pending.Reason,
			URLAtPause:           pending.URLAtPause,
			TabID:                pending.TabID,
			SessionEpoch:         pending.SessionEpoch,
			Status:               protocol.BrowserHandoffWaitingHuman,
			ContinuationStateEnc: contEnc,
			ExpiresAt:            expiresAt,
			CreatedAt:            now,
			UpdatedAt:            now,
		})
		if txErr != nil {
			return txErr
		}

		if !sendMessageMode {
			assistantMsg.Content = result.Content
			assistantMsg.TokenCount = store.EstimateTokens(result.Content)
		}
		assistantMsg.Status = protocol.MessageStatusAwaitingBrowserHuman
		assistantMsg.RecallMeta = recallMeta
		assistantMsg.MemoryEvents = allMemEvents
		assistantMsg.ToolTraces = mergeToolTraces(assistantMsg.ToolTraces, result.ToolTraces)
		if len(assistantMsg.UIBlocks) == 0 && len(result.UIBlocks) > 0 {
			assistantMsg.UIBlocks = result.UIBlocks
		}
		if len(assistantMsg.TodoItems) == 0 && len(result.TodoItems) > 0 {
			assistantMsg.TodoItems = result.TodoItems
		}
		assistantMsg.UpdatedAt = now
		updatedMsg, txErr := tx.UpdateMessage(ctx, assistantMsg)
		if txErr != nil {
			return txErr
		}
		assistantMsg = updatedMsg

		preview = previewSnippet(assistantMsg.Content)
		if preview == "" {
			preview = previewSnippet(fmt.Sprintf(httpx.LocaleText(ctx, "[需要浏览器协助] %s", "[Browser assistance needed] %s"), pending.Reason))
		}
		at := assistantMsg.UpdatedAt
		if txErr = tx.UpdateBotLastMessage(ctx, bot.UserID, bot.ID, assistantMsg.Seq, &at, preview); txErr != nil {
			return txErr
		}

		handoffDTO = savedHandoff.ToDTO()
		msgDTO = s.enrichMessageDTOWithStore(ctx, tx, assistantMsg)

		rawMsg, _ := json.Marshal(msgDTO)
		msgSeq, txErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     bot.UserID,
			EntityType: protocol.SyncEntityMessage,
			EntityID:   assistantMsg.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    rawMsg,
		})
		if txErr != nil {
			return txErr
		}

		rawH, _ := json.Marshal(handoffDTO)
		hSeq, txErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     bot.UserID,
			EntityType: protocol.SyncEntityBrowserHandoff,
			EntityID:   savedHandoff.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    rawH,
		})
		return txErr
	})
	if err != nil {
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, err, nil, releaseLock, publishEvent)
		return
	}

	// Release Bot single-flight lock FIRST so the user can resume/cancel from any device immediately.
	releaseLock(protocol.MessageStatusAwaitingBrowserHuman, false)

	publishEvent(protocol.SSEEventStatus, protocol.SSEStatusPayload{
		BotID:     bot.ID,
		MessageID: assistantMsg.ID,
		Text:      "",
	})
	s.pushDispatcher.NotifyBrowserHandoffRequired(bot.UserID, bot.ID, bot.Name, handoffDTO)
	expCopy := handoffDTO.ExpiresAt
	publishEvent(protocol.SSEEventBrowserHandoffRequired, protocol.SSEBrowserHandoffRequiredPayload{
		HandoffID:    handoffDTO.ID,
		CallID:       handoffDTO.ToolCallID,
		MessageID:    assistantMsg.ID,
		Kind:         handoffDTO.Kind,
		Reason:       handoffDTO.Reason,
		URLAtPause:   handoffDTO.URLAtPause,
		SessionEpoch: handoffDTO.SessionEpoch,
		ExpiresAt:    &expCopy,
		Handoff:      &handoffDTO,
	})
	rs.markFinished(protocol.MessageStatusAwaitingBrowserHuman, false)

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMessageCreated,
		UserID:    bot.UserID,
		ChangeSeq: msgSeq,
		Data: protocol.MessageCreatedEventData{
			BotID:   bot.ID,
			Message: msgDTO,
		},
	})
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventBrowserHandoffUpdated,
		UserID:    bot.UserID,
		ChangeSeq: hSeq,
		Data: protocol.BrowserHandoffUpdatedEventData{
			BotID:     bot.ID,
			MessageID: assistantMsg.ID,
			Handoff:   handoffDTO,
		},
	})
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventRunFinished,
		UserID:    bot.UserID,
		ChangeSeq: hSeq,
		Data: protocol.RunFinishedEventData{
			BotID:              bot.ID,
			RunID:              rs.runID,
			AssistantMessageID: assistantMsg.ID,
			Status:             protocol.MessageStatusAwaitingBrowserHuman,
			Reason:             protocol.RunFinishedReasonCompleted,
			Preview:            preview,
		},
	})
}

// ResumeBrowserHandoff atomically transitions waiting_human -> resumed via DB CAS with optimistic session_epoch locking,
// broadcasts browser_handoff_updated across all user devices, and launches the resumed agent turn.
func (s *Service) ResumeBrowserHandoff(ctx context.Context, userID, handoffID string, req protocol.BrowserHandoffResumeRequest) (protocol.BrowserHandoffDecisionResponse, error) {
	note := strings.TrimSpace(req.Note)
	if utf8.RuneCountInString(note) > maxBrowserHandoffNote {
		return protocol.BrowserHandoffDecisionResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("note exceeds %d chars", maxBrowserHandoffNote))
	}
	var expectedEpoch *int
	if req.SessionEpoch != nil {
		ep := *req.SessionEpoch
		if ep < 0 {
			ep = 0
		}
		expectedEpoch = &ep
	}

	now := s.now()
	resumeRunID := uuid.NewString()
	resumedRow, resumed, err := s.store.ResumeBrowserHandoff(ctx, userID, handoffID, expectedEpoch, &resumeRunID, now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.BrowserHandoffDecisionResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "browser handoff not found")
		}
		if errors.Is(err, store.ErrConflict) {
			return protocol.BrowserHandoffDecisionResponse{}, httpx.NewErrorWithDetails(
				http.StatusConflict,
				protocol.ErrConflict,
				httpx.LocaleText(ctx, "浏览器会话状态已更新，请刷新后重试恢复", "Browser session epoch has changed; refresh and retry resume"),
				map[string]any{"handoff": resumedRow.ToDTO()},
			)
		}
		return protocol.BrowserHandoffDecisionResponse{}, err
	}
	if !resumed {
		dto := resumedRow.ToDTO()
		if resumedRow.Status == protocol.BrowserHandoffExpired {
			s.broadcastBrowserHandoffUpdated(ctx, resumedRow)
			s.finalizeAwaitingBrowserHumanMessageIfNoPending(ctx, userID, resumedRow.BotID, resumedRow.MessageID)
			return protocol.BrowserHandoffDecisionResponse{}, httpx.NewErrorWithDetails(
				http.StatusConflict,
				protocol.ErrConflict,
				httpx.LocaleText(ctx, "该浏览器协作请求已过期", "This browser handoff request has expired"),
				map[string]any{"handoff": dto},
			)
		}
		return protocol.BrowserHandoffDecisionResponse{}, httpx.NewErrorWithDetails(
			http.StatusConflict,
			protocol.ErrConflict,
			fmt.Sprintf(httpx.LocaleText(ctx, "该浏览器协作请求已处于 %s 状态，无法重复恢复", "This browser handoff is already in %s status and cannot be resumed again"), resumedRow.Status),
			map[string]any{"handoff": dto},
		)
	}

	if s.clientToolsHub != nil && strings.TrimSpace(resumedRow.ClientInstanceID) != "" {
		s.clientToolsHub.UpdateBrowserSessionEpoch(userID, resumedRow.ClientInstanceID, resumedRow.SessionEpoch)
	}
	s.broadcastBrowserHandoffUpdated(ctx, resumedRow)

	// Device affinity: always bind resumed execution to the handoff's owning desktop instance first.
	clientInstanceID := strings.TrimSpace(resumedRow.ClientInstanceID)
	if clientInstanceID == "" {
		clientInstanceID = strings.TrimSpace(req.ClientInstanceID)
	}
	if clientInstanceID == "" {
		clientInstanceID = ClientInstanceIDFromContext(ctx)
	}

	runID := s.maybeLaunchBrowserHandoffResume(ctx, resumedRow, strings.TrimSpace(req.CurrentURL), note, clientInstanceID, resumeRunID)
	return protocol.BrowserHandoffDecisionResponse{
		Handoff: resumedRow.ToDTO(),
		RunID:   runID,
	}, nil
}

// CancelBrowserHandoff atomically transitions waiting_human -> cancelled via DB CAS,
// broadcasts browser_handoff_updated, and converges the awaiting_browser_human message.
func (s *Service) CancelBrowserHandoff(ctx context.Context, userID, handoffID string) (protocol.BrowserHandoffDecisionResponse, error) {
	now := s.now()
	row, cancelled, err := s.store.CancelBrowserHandoff(ctx, userID, handoffID, now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.BrowserHandoffDecisionResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "browser handoff not found")
		}
		return protocol.BrowserHandoffDecisionResponse{}, err
	}
	if !cancelled {
		dto := row.ToDTO()
		if row.Status == protocol.BrowserHandoffExpired {
			s.broadcastBrowserHandoffUpdated(ctx, row)
			s.finalizeAwaitingBrowserHumanMessageIfNoPending(ctx, userID, row.BotID, row.MessageID)
			return protocol.BrowserHandoffDecisionResponse{}, httpx.NewErrorWithDetails(
				http.StatusConflict,
				protocol.ErrConflict,
				httpx.LocaleText(ctx, "该浏览器协作请求已过期", "This browser handoff request has expired"),
				map[string]any{"handoff": dto},
			)
		}
		return protocol.BrowserHandoffDecisionResponse{}, httpx.NewErrorWithDetails(
			http.StatusConflict,
			protocol.ErrConflict,
			fmt.Sprintf(httpx.LocaleText(ctx, "该浏览器协作请求已处于 %s 状态，无法取消", "This browser handoff is already in %s status and cannot be cancelled"), row.Status),
			map[string]any{"handoff": dto},
		)
	}

	s.broadcastBrowserHandoffUpdated(ctx, row)
	s.finalizeAwaitingBrowserHumanMessageIfNoPending(ctx, userID, row.BotID, row.MessageID)
	return protocol.BrowserHandoffDecisionResponse{
		Handoff: row.ToDTO(),
	}, nil
}

// GetBrowserHandoffQR requests an on-demand memory-only login QR preview from the owning desktop client.
// Strictly zero persistence: image bytes are NEVER written to disk, PG, StateCache/Redis, sync_events, or logs.
func (s *Service) GetBrowserHandoffQR(ctx context.Context, userID, handoffID string) ([]byte, string, error) {
	handoff, err := s.store.GetBrowserHandoffByID(ctx, userID, handoffID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, "", httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "browser handoff not found")
		}
		return nil, "", err
	}

	if handoff.Kind != protocol.BrowserHandoffKindLogin {
		return nil, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "QR preview is only available for login handoffs")
	}
	if handoff.Status != protocol.BrowserHandoffWaitingHuman {
		return nil, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("QR preview unavailable when handoff status is %s", handoff.Status))
	}
	if !handoff.ExpiresAt.After(s.now()) {
		return nil, "", httpx.NewError(http.StatusConflict, protocol.ErrConflict, "browser handoff has expired")
	}

	targetInstanceID := strings.TrimSpace(handoff.ClientInstanceID)
	if s.clientToolsHub == nil || targetInstanceID == "" {
		return nil, "", httpx.NewError(http.StatusServiceUnavailable, protocol.ErrInternal, "desktop browser client is unavailable")
	}

	resp, err := s.clientToolsHub.RequestBrowserQR(ctx, userID, targetInstanceID, protocol.WSBrowserQRRequestPayload{
		RequestID: uuid.NewString(),
		HandoffID: handoff.ID,
		TabID:     handoff.TabID,
		TimeoutMs: int(browserQRRequestTimeout.Milliseconds()),
	}, browserQRRequestTimeout)
	if err != nil {
		return nil, "", httpx.NewError(http.StatusServiceUnavailable, protocol.ErrInternal, "failed to capture QR from desktop browser: "+err.Error())
	}
	if !resp.OK {
		msg := strings.TrimSpace(resp.ErrorMessage)
		if msg == "" {
			msg = "desktop browser did not return a QR image"
		}
		if strings.EqualFold(strings.TrimSpace(resp.ErrorCode), clienttools.BrowserExtensionNotConnectedErrorCode) {
			return nil, "", httpx.NewError(
				http.StatusServiceUnavailable,
				protocol.ErrorCode(clienttools.BrowserExtensionNotConnectedErrorCode),
				msg,
			)
		}
		return nil, "", httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, msg)
	}

	mediaType := strings.ToLower(strings.TrimSpace(resp.MediaType))
	if mediaType == "" {
		mediaType = "image/jpeg"
	}
	switch mediaType {
	case "image/jpeg", "image/png", "image/webp":
	default:
		return nil, "", httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, "unsupported QR image media type")
	}

	b64 := strings.TrimSpace(resp.ImageBase64)
	if b64 == "" {
		return nil, "", httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, "empty QR image payload")
	}
	// Reject oversized base64 before full decode to bound memory strictly.
	if base64.StdEncoding.DecodedLen(len(b64)) > maxBrowserQRImageBytes+4 {
		return nil, "", httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, "QR image exceeds 512 KiB limit")
	}
	imgBytes, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, "", httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, "invalid QR image encoding")
	}
	if len(imgBytes) == 0 || len(imgBytes) > maxBrowserQRImageBytes {
		return nil, "", httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, "QR image size out of bounds")
	}
	// Magic-byte sniffing: strictly verify actual raster image bytes (reject SVG/HTML/text masquerading as PNG/JPEG).
	detectedType := http.DetectContentType(imgBytes)
	switch detectedType {
	case "image/jpeg", "image/png", "image/webp":
	default:
		return nil, "", httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, "unsupported or invalid QR image content")
	}
	return imgBytes, detectedType, nil
}

// HandleDesktopBrowserSessionEvent processes client-initiated 28pt takeover bar events pushed over WS.
func (s *Service) HandleDesktopBrowserSessionEvent(ctx context.Context, userID, instanceID string, evt protocol.WSBrowserSessionEventPayload) {
	handoffID := strings.TrimSpace(evt.HandoffID)
	action := strings.ToLower(strings.TrimSpace(evt.Action))
	instanceID = strings.TrimSpace(instanceID)

	if evt.SessionEpoch > 0 && s.clientToolsHub != nil && instanceID != "" {
		s.clientToolsHub.UpdateBrowserSessionEpoch(userID, instanceID, evt.SessionEpoch)
	}

	if handoffID == "" {
		if action == protocol.BrowserSessionActionEpochBumped {
			if s.clientToolsHub != nil && instanceID != "" {
				s.clientToolsHub.CancelInFlightBrowserTools(ctx, userID, instanceID, "human_takeover")
			}
			if evt.SessionEpoch > 0 && instanceID != "" {
				if updatedRows, err := s.store.BumpWaitingBrowserHandoffsEpoch(ctx, userID, instanceID, evt.SessionEpoch, s.now()); err == nil {
					for _, row := range updatedRows {
						s.broadcastBrowserHandoffUpdated(ctx, row)
					}
				}
			}
		}
		return
	}

	existing, err := s.store.GetBrowserHandoffByID(ctx, userID, handoffID)
	if err != nil {
		return
	}
	ownerInstance := strings.TrimSpace(existing.ClientInstanceID)
	if ownerInstance != "" && instanceID != ownerInstance {
		slog.Warn("desktop_browser_session_event_instance_mismatch",
			"user_id", userID,
			"handoff_id", handoffID,
			"event_instance_id", instanceID,
			"owner_instance_id", ownerInstance,
			"action", action,
		)
		return
	}

	switch action {
	case protocol.BrowserSessionActionEpochBumped:
		if s.clientToolsHub != nil && instanceID != "" {
			s.clientToolsHub.CancelInFlightBrowserTools(ctx, userID, instanceID, "human_takeover")
		}
		if evt.SessionEpoch <= 0 {
			return
		}
		if updated, err := s.store.BumpBrowserHandoffEpoch(ctx, userID, handoffID, evt.SessionEpoch, s.now()); err == nil {
			s.broadcastBrowserHandoffUpdated(ctx, updated)
		}
	case protocol.BrowserSessionActionHumanResumed:
		ep := evt.SessionEpoch
		var epPtr *int
		if ep > 0 {
			epPtr = &ep
		}
		_, err := s.ResumeBrowserHandoff(ctx, userID, handoffID, protocol.BrowserHandoffResumeRequest{
			SessionEpoch:     epPtr,
			CurrentURL:       evt.CurrentURL,
			ClientInstanceID: instanceID,
		})
		if err != nil {
			slog.Debug("desktop_browser_session_event_resume_ignored",
				"user_id", userID,
				"handoff_id", handoffID,
				"err", err,
			)
		}
	case protocol.BrowserSessionActionHumanCancelled:
		_, err := s.CancelBrowserHandoff(ctx, userID, handoffID)
		if err != nil {
			slog.Debug("desktop_browser_session_event_cancel_ignored",
				"user_id", userID,
				"handoff_id", handoffID,
				"err", err,
			)
		}
	}
}

// ExpirePendingBrowserHandoffs marks overdue waiting_human handoffs as expired,
// converges awaiting_browser_human message status, and broadcasts browser_handoff_updated.
func (s *Service) ExpirePendingBrowserHandoffs(ctx context.Context, now time.Time) (int, error) {
	if now.IsZero() {
		now = s.now()
	}
	expired, err := s.store.ExpireOverdueBrowserHandoffs(ctx, now, 200)
	if err != nil {
		return 0, err
	}
	for _, row := range expired {
		s.broadcastBrowserHandoffUpdated(ctx, row)
		s.finalizeAwaitingBrowserHumanMessageIfNoPending(ctx, row.UserID, row.BotID, row.MessageID)
	}
	return len(expired), nil
}

func formatBrowserHandoffResumeForLLM(handoff store.BrowserHandoff, currentURL, note string) string {
	urlStr := strings.TrimSpace(currentURL)
	if urlStr == "" {
		urlStr = strings.TrimSpace(handoff.URLAtPause)
	}
	payload := map[string]any{
		"ok":            true,
		"status":        "resumed",
		"handoff_id":    handoff.ID,
		"kind":          string(handoff.Kind),
		"session_epoch": handoff.SessionEpoch,
	}
	if urlStr != "" {
		payload["current_url"] = urlStr
	}
	if strings.TrimSpace(handoff.TabID) != "" {
		payload["tab_id"] = handoff.TabID
	}
	if strings.TrimSpace(note) != "" {
		payload["user_note"] = strings.TrimSpace(note)
	}
	payload["instruction"] = "The user has completed the requested browser action and handed control back. Call browser_snapshot first to inspect the updated page state before taking further actions."
	raw, _ := json.Marshal(payload)
	origin := normalizeWebOrigin(urlStr)
	return clienttools.WrapBrowserResult(origin, "[Browser Resume]\n"+string(raw))
}

func (s *Service) maybeLaunchBrowserHandoffResume(
	ctx context.Context,
	handoff store.BrowserHandoff,
	currentURL string,
	note string,
	overrideClientInstanceID string,
	preGeneratedRunID string,
) string {
	bot, err := s.store.GetBotByID(ctx, handoff.UserID, handoff.BotID)
	if err != nil {
		return ""
	}
	assistantMsg, err := s.store.GetMessageByID(ctx, handoff.UserID, handoff.BotID, handoff.MessageID)
	if err != nil {
		return ""
	}

	if bot.LastMessageSeq != assistantMsg.Seq {
		s.finalizeAwaitingBrowserHumanMessageIfNoPending(ctx, handoff.UserID, handoff.BotID, handoff.MessageID)
		return ""
	}
	if strings.TrimSpace(handoff.ContinuationStateEnc) == "" {
		s.finalizeAwaitingBrowserHumanMessageIfNoPending(ctx, handoff.UserID, handoff.BotID, handoff.MessageID)
		return ""
	}

	contPlain, err := config.DecryptSecret(s.secretKey, handoff.ContinuationStateEnc)
	if err != nil {
		s.finalizeAwaitingBrowserHumanMessageIfNoPending(ctx, handoff.UserID, handoff.BotID, handoff.MessageID)
		return ""
	}
	var cont browserHandoffContinuation
	if err := json.Unmarshal([]byte(contPlain), &cont); err != nil {
		s.finalizeAwaitingBrowserHumanMessageIfNoPending(ctx, handoff.UserID, handoff.BotID, handoff.MessageID)
		return ""
	}
	// Always preserve/enforce web taint across browser handoff resume and merge current_url / url_at_pause origins.
	cont.Pending.TaintedByWeb = true
	cont.Pending.TaintedOrigins = appendUniqueWebOrigin(cont.Pending.TaintedOrigins, handoff.URLAtPause)
	cont.Pending.TaintedOrigins = appendUniqueWebOrigin(cont.Pending.TaintedOrigins, currentURL)

	model, err := s.resolveBotModel(ctx, bot)
	if err != nil {
		s.finalizeAwaitingBrowserHumanMessageIfNoPending(ctx, handoff.UserID, handoff.BotID, handoff.MessageID)
		return ""
	}

	resumeRunID := strings.TrimSpace(preGeneratedRunID)
	if resumeRunID == "" {
		resumeRunID = uuid.NewString()
	}
	if err := s.acquireSingleFlight(ctx, bot, resumeRunID); err != nil {
		s.finalizeAwaitingBrowserHumanMessageIfNoPending(ctx, handoff.UserID, handoff.BotID, handoff.MessageID)
		return ""
	}

	if latestBot, bErr := s.store.GetBotByID(ctx, handoff.UserID, handoff.BotID); bErr != nil || latestBot.LastMessageSeq != assistantMsg.Seq {
		s.releaseSingleFlight(context.Background(), handoff.UserID, handoff.BotID, resumeRunID)
		s.finalizeAwaitingBrowserHumanMessageIfNoPending(ctx, handoff.UserID, handoff.BotID, handoff.MessageID)
		return ""
	} else {
		bot = latestBot
	}

	useSendMessageMode := model.SupportsTools
	if useSendMessageMode {
		assistantMsg.Status = protocol.MessageStatusCompleted
		assistantMsg.UpdatedAt = s.now()
		if updated, uErr := s.store.UpdateMessage(ctx, assistantMsg); uErr == nil {
			assistantMsg = updated
		}
		restoredDTO := s.enrichMessageDTO(ctx, assistantMsg)
		restoredSeq := s.appendSyncEvent(ctx, bot.UserID, protocol.SyncEntityMessage, assistantMsg.ID, protocol.SyncOpUpsert, restoredDTO)
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventMessageCreated,
			UserID:    bot.UserID,
			ChangeSeq: restoredSeq,
			Data: protocol.MessageCreatedEventData{
				BotID:   bot.ID,
				Message: restoredDTO,
			},
		})
	} else {
		assistantMsg.Status = protocol.MessageStatusStreaming
		assistantMsg.UpdatedAt = s.now()
		if updated, uErr := s.store.UpdateMessage(ctx, assistantMsg); uErr == nil {
			assistantMsg = updated
		}
	}
	if err := s.store.UpdateBotActiveRun(ctx, bot.UserID, bot.ID, &resumeRunID); err != nil {
		s.releaseSingleFlight(context.Background(), handoff.UserID, handoff.BotID, resumeRunID)
		s.finalizeAwaitingBrowserHumanMessageIfNoPending(ctx, handoff.UserID, handoff.BotID, handoff.MessageID)
		return ""
	}

	runStartedAsstID := ""
	if !useSendMessageMode {
		runStartedAsstID = assistantMsg.ID
	}
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:  protocol.UserEventRunStarted,
		UserID: bot.UserID,
		Data: protocol.RunStartedEventData{
			BotID:              bot.ID,
			RunID:              resumeRunID,
			UserMessageID:      cont.UserMessageID,
			AssistantMessageID: runStartedAsstID,
		},
	})

	resumedMsgs := append([]llm.ChatMessage(nil), cont.Pending.Messages...)
	resumedMsgs = append(resumedMsgs, llm.ChatMessage{
		Role: llm.RoleTool,
		ToolResult: &llm.ToolResult{
			CallID:  cont.Pending.ToolCall.ID,
			Name:    cont.Pending.ToolCall.Name,
			Content: formatBrowserHandoffResumeForLLM(handoff, currentURL, note),
			IsError: false,
		},
	})

	clientInstanceID := strings.TrimSpace(overrideClientInstanceID)
	if clientInstanceID == "" {
		clientInstanceID = strings.TrimSpace(cont.ClientInstanceID)
	}

	resumeLocale := protocol.DefaultLocale
	if httpx.HasLocaleInContext(ctx) {
		resumeLocale = httpx.LocaleFromContext(ctx)
	} else if strings.TrimSpace(cont.RequestLocale) != "" {
		resumeLocale = protocol.ResolveLocale(cont.RequestLocale)
	}
	runCtx, cancel := context.WithCancel(httpx.WithLocale(context.Background(), resumeLocale))
	rs := newRunState(resumeRunID, bot.UserID, bot.ID, runStartedAsstID, cancel)
	s.runsMu.Lock()
	s.pruneExpiredRunsLocked()
	s.runs[resumeRunID] = rs
	s.runsMu.Unlock()

	if s.cache != nil {
		_ = s.cache.SetRunMeta(context.Background(), realtime.RunMeta{
			RunID:              resumeRunID,
			UserID:             bot.UserID,
			BotID:              bot.ID,
			UserMessageID:      cont.UserMessageID,
			AssistantMessageID: runStartedAsstID,
			Finished:           false,
		}, completedRunRetainTTL)
	}

	go s.executeBrowserHandoffResumeRun(runCtx, rs, bot, model, assistantMsg, cont, resumedMsgs, clientInstanceID)
	return resumeRunID
}

func (s *Service) executeBrowserHandoffResumeRun(
	runCtx context.Context,
	rs *runState,
	bot store.Bot,
	model store.Model,
	assistantMsg store.Message,
	cont browserHandoffContinuation,
	resumedMsgs []llm.ChatMessage,
	clientInstanceID string,
) {
	bgCtx := httpx.WithLocale(context.Background(), httpx.LocaleFromContext(runCtx))
	priorBubbleCount := cont.SentBubbleCount
	if priorBubbleCount == 0 && cont.Pending.SentBubbleCount > 0 {
		priorBubbleCount = cont.Pending.SentBubbleCount
	}
	priorLastBubbleID := strings.TrimSpace(cont.LastBubbleMessageID)
	if priorLastBubbleID == "" {
		priorLastBubbleID = strings.TrimSpace(cont.Pending.LastBubbleMessageID)
	}
	priorLastNotif := strings.TrimSpace(cont.LastNotificationSummary)
	if priorLastNotif == "" {
		priorLastNotif = strings.TrimSpace(cont.Pending.LastNotificationSummary)
	}
	tracker := newTurnBubbleTracker(s, turnBubbleTrackerConfig{
		UserID:                bot.UserID,
		BotID:                 bot.ID,
		RunID:                 rs.runID,
		ParentUserMessageID:   cont.UserMessageID,
		TopicSegmentID:        assistantMsg.TopicSegmentID,
		SentTimezone:          assistantMsg.SentTimezone,
		IsScheduled:           false,
		SendMessageMode:       model.SupportsTools,
		PriorBubbleCount:      priorBubbleCount,
		PriorLastBubbleID:     priorLastBubbleID,
		PriorLastNotifSummary: priorLastNotif,
		ResumeAnchorMsg:       &assistantMsg,
	})
	var releaseOnce sync.Once
	releaseLock := func(finalStatus protocol.MessageStatus, emptyCanceled bool) {
		releaseOnce.Do(func() {
			if s.cache != nil {
				_ = s.cache.SetRunMeta(bgCtx, realtime.RunMeta{
					RunID:              rs.runID,
					UserID:             bot.UserID,
					BotID:              bot.ID,
					UserMessageID:      cont.UserMessageID,
					AssistantMessageID: tracker.currentAnchorID(),
					Finished:           true,
					FinalStatus:        finalStatus,
					EmptyCanceled:      emptyCanceled,
				}, completedRunRetainTTL)
			}
			s.releaseSingleFlight(bgCtx, bot.UserID, bot.ID, rs.runID)
		})
	}
	rs.mu.Lock()
	rs.onBeforeDone = func() { releaseLock(protocol.MessageStatusFailed, false) }
	rs.mu.Unlock()
	defer func() {
		rs.cancel()
		releaseLock(protocol.MessageStatusFailed, false)
	}()

	if s.bus != nil {
		if sub, err := s.bus.Subscribe(bgCtx, realtime.RunCancelChannel(rs.runID)); err == nil {
			go func() {
				defer sub.Close()
				select {
				case <-sub.Messages():
					rs.cancel()
				case <-runCtx.Done():
				}
			}()
		}
		if userSub, err := s.bus.Subscribe(bgCtx, realtime.UserCancelRunsChannel(bot.UserID)); err == nil {
			go func() {
				defer userSub.Close()
				select {
				case <-userSub.Messages():
					rs.cancel()
				case <-runCtx.Done():
				}
			}()
		}
	}

	if s.cache != nil {
		go func() {
			ticker := time.NewTicker(runLockRenewInterval)
			defer ticker.Stop()
			for {
				select {
				case <-runCtx.Done():
					return
				case <-ticker.C:
					_, _ = s.cache.RenewBotRunLock(bgCtx, bot.ID, rs.runID, runLockTTL)
				}
			}
		}()
	}

	publishEvent := s.makeRunPublisher(bgCtx, rs)
	usageHook := s.makeUsageHook()

	maxSteps := cont.Pending.MaxSteps
	if maxSteps <= 0 {
		maxSteps = agent.DefaultMaxSteps
	}
	startStep := cont.Pending.StepsUsed + 1
	if startStep > maxSteps {
		startStep = maxSteps
	}

	segID := cont.Pending.SegmentID
	if segID == "" && assistantMsg.TopicSegmentID != nil {
		segID = *assistantMsg.TopicSegmentID
	}

	bhRouting := s.resolveClientPresenceForTurn(runCtx, bot, clientInstanceID, "")
	resolvedInstanceID := bhRouting.InstanceID
	clientOnline := bhRouting.Online
	clientPlatform := bhRouting.Platform
	clientCaps := bhRouting.Capabilities

	var (
		resumedSeqs []int64
		nextToolSeq int64
	)
	if len(cont.Pending.MessageSeqs) == len(cont.Pending.Messages) {
		resumedSeqs = append([]int64(nil), cont.Pending.MessageSeqs...)
		nextToolSeq = cont.Pending.NextToolSeq
		for _, seqVal := range resumedSeqs {
			if seqVal > nextToolSeq {
				nextToolSeq = seqVal
			}
		}
		if nextToolSeq < cont.Pending.ToolOutputsClearedThrough {
			nextToolSeq = cont.Pending.ToolOutputsClearedThrough
		}
		for i := len(cont.Pending.Messages); i < len(resumedMsgs); i++ {
			if resumedMsgs[i].Role == llm.RoleTool && resumedMsgs[i].ToolResult != nil {
				nextToolSeq++
				resumedSeqs = append(resumedSeqs, nextToolSeq)
			} else {
				resumedSeqs = append(resumedSeqs, 0)
			}
		}
	}

	compactionCeiling := chatctx.ResolveCompactionCeiling(bgCtx, s.store)
	compactionBudgets := chatctx.ComputeCompactionBudgets(model.ContextWindow, model.MaxOutputTokens, compactionCeiling)

	execAsstID := ""
	if !tracker.sendMessageMode {
		execAsstID = assistantMsg.ID
	}
	turnExecCtx := agent.ExecutionContext{
		UserID:              bot.UserID,
		BotID:               bot.ID,
		RunID:               rs.runID,
		SegmentID:           segID,
		UserMessageID:       cont.UserMessageID,
		AssistantMessageID:  execAsstID,
		Timezone:            resolveResumeTimezone(bgCtx, s.store, bot.UserID, cont.Pending.Timezone),
		Model:               model,
		AllowClientTools:    true,
		ClientInstanceID:    resolvedInstanceID,
		ClientOnline:        clientOnline,
		ClientPlatform:      clientPlatform,
		ClientCapabilities:  clientCaps,
		LoadedTools:         cont.Pending.LoadedTools,
		FreezeToolExpansion: cont.Pending.FreezeToolExpansion,
		LegacyEagerTools:    s.legacyEagerTools,
		TaintedByWeb:        cont.Pending.TaintedByWeb,
		TaintedOrigins:      append([]string(nil), cont.Pending.TaintedOrigins...),
	}
	execRunCtx := attachment.WithAttachmentToolContext(runCtx, attachment.AttachmentToolContext{
		UserID:         bot.UserID,
		BotID:          bot.ID,
		SupportsVision: model.SupportsVision,
	})
	var deferredErrPayload any
	var onSendMessage func(context.Context, agent.SendMessageBubbleInput) (agent.SendMessageBubbleOutput, error)
	if tracker.sendMessageMode {
		onSendMessage = tracker.makeOnSendMessage(bgCtx, publishEvent)
	}
	persistedUIBlockWatermark := cont.PersistedUIBlockCount
	if !tracker.sendMessageMode {
		persistedUIBlockWatermark = 0
	}
	todoChangedAfterResume := false
	executor := agent.NewTurnExecutor(s.router, s.registry, usageHook, s.middlewares...)
	result, runErr := executor.Execute(execRunCtx, agent.TurnRequest{
		ExecCtx:                    turnExecCtx,
		SystemPrefix:               cont.Pending.SystemPrefix,
		SystemDynamic:              cont.Pending.SystemDynamic,
		Messages:                   resumedMsgs,
		MaxSteps:                   maxSteps,
		StartStep:                  startStep,
		InitialContent:             cont.Pending.PrefixContent,
		PendingToolCalls:           cont.Pending.RemainingToolCalls,
		PreExecutedResults:         cont.Pending.PreExecutedResults,
		InitialLoadedTools:         cont.Pending.LoadedTools,
		FreezeToolExpansion:        cont.Pending.FreezeToolExpansion,
		CompactionState:            cont.Pending.CompactionState,
		InitialUIBlocks:            cont.UIBlocks,
		InitialTodoItems:           cont.TodoItems,
		OverflowManager:            s.overflowMgr,
		ContextHardBudgetTokens:    compactionBudgets.EffectiveWindow,
		InitialToolWatermark:       cont.Pending.ToolOutputsClearedThrough,
		InitialToolClearMarks:      cont.Pending.ToolClearMarks,
		InitialToolSteps:           appendResumedToolResultsToSteps(cont.Pending.ToolSteps, resumedMsgs, len(cont.Pending.Messages), resumedSeqs),
		MessageSeqs:                resumedSeqs,
		NextToolSeq:                nextToolSeq,
		PrefixDiagCache:            s.prefixDiagCache,
		FoldToolOutputsV27:         s.makeToolOutputFolderV27(bgCtx, bot.UserID, bot.ID),
		PruneBrowserSnapshots:      s.makeBrowserSnapshotPruner(),
		OnActivateAttachmentTools:  s.makeActivateAttachmentToolsHook(turnExecCtx),
		OnMarkNativePDFUnsupported: s.makeMarkNativePDFUnsupportedHook(),
		SendMessageMode:            tracker.sendMessageMode,
		InitialSentBubbleCount:     priorBubbleCount,
		InitialTaintedByWeb:        cont.Pending.TaintedByWeb,
		InitialTaintedOrigins:      append([]string(nil), cont.Pending.TaintedOrigins...),
		OnSendMessage:              onSendMessage,
		OnLoadedToolsChanged: func(_ context.Context, loaded []string) {
			if segID != "" {
				tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if _, err := s.store.UpdateTopicSegmentToolState(tCtx, bot.UserID, segID, loaded, nil); err != nil {
					slog.Warn("persist_topic_segment_loaded_tools_failed",
						"user_id", bot.UserID,
						"bot_id", bot.ID,
						"segment_id", segID,
						"err", err,
					)
				}
			}
		},
		OnToolOutputsCleared: func(_ context.Context, clearedThrough int64) {
			if segID != "" && clearedThrough > 0 {
				tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				wt := clearedThrough
				if _, err := s.store.UpdateTopicSegmentToolState(tCtx, bot.UserID, segID, nil, &wt); err != nil {
					slog.Warn("persist_topic_segment_watermark_failed",
						"user_id", bot.UserID,
						"bot_id", bot.ID,
						"segment_id", segID,
						"err", err,
					)
				}
			}
		},
		OnToolClearMark: s.makeToolClearMarkRecorder(bot.UserID, segID),
		OnUIBlocksChanged: func(_ context.Context, blocks []protocol.UIBlockDTO) {
			toPersist := blocks
			if tracker.sendMessageMode && persistedUIBlockWatermark > 0 {
				if persistedUIBlockWatermark >= len(blocks) {
					return
				}
				toPersist = blocks[persistedUIBlockWatermark:]
			}
			if anchor, aErr := tracker.ensureAnchor(bgCtx, protocol.MessageStatusStreaming); aErr == nil {
				_, _ = s.store.AppendMessageUIBlocks(bgCtx, bot.UserID, bot.ID, anchor.ID, toPersist)
			}
		},
		OnTodoItemsChanged: func(_ context.Context, items []protocol.TodoItemDTO) {
			todoChangedAfterResume = true
			if anchor, aErr := tracker.ensureAnchor(bgCtx, protocol.MessageStatusStreaming); aErr == nil {
				_, _ = s.store.SetMessageTodoItems(bgCtx, bot.UserID, bot.ID, anchor.ID, items)
			}
		},
		OnEvent: func(evt agent.AgentEvent) {
			evt = tracker.patchAgentEvent(evt)
			if evt.Type == protocol.SSEEventError {
				switch p := evt.Data.(type) {
				case protocol.SSEErrorPayload:
					cp := p
					deferredErrPayload = cp
				case store.SSEErrorPayloadV25:
					cp := p
					deferredErrPayload = cp
				case *store.SSEErrorPayloadV25:
					if p != nil {
						deferredErrPayload = *p
					}
				}
				return
			}
			publishEvent(evt.Type, evt.Data)
		},
	})

	if segID != "" {
		prevState := strings.TrimSpace(cont.Pending.CompactionState)
		if seg, sErr := s.store.GetTopicSegmentByID(bgCtx, bot.UserID, segID); sErr == nil && strings.TrimSpace(seg.CompactionState) != "" {
			prevState = seg.CompactionState
		}
		if prevState == "" {
			prevState = store.CompactionStateNormal
		}
		s.recordTurnPromptTelemetry(bot.UserID, segID, prevState, compactionBudgets.TriggerTokens, false, result)
	}
	if tracker.sendMessageMode {
		if persistedUIBlockWatermark > 0 {
			if persistedUIBlockWatermark >= len(result.UIBlocks) {
				result.UIBlocks = nil
			} else {
				result.UIBlocks = append([]protocol.UIBlockDTO(nil), result.UIBlocks[persistedUIBlockWatermark:]...)
			}
		}
		if !todoChangedAfterResume && cont.PersistedTodoItemCount > 0 {
			result.TodoItems = nil
		}
	} else {
		if len(cont.ToolTraces) > 0 {
			result.ToolTraces = append(append([]protocol.ToolTraceDTO(nil), cont.ToolTraces...), result.ToolTraces...)
		}
	}
	allMemEvents := append(append([]protocol.MemoryEventDTO(nil), cont.MemoryEvents...), result.MemoryEvents...)
	s.finishTurnResult(bgCtx, rs, bot, cont.UserMessageID, tracker, result, runErr, cont.RecallMeta, allMemEvents, cont.TopicSwitched, protocol.ToolApprovalSourceChat, resolvedInstanceID, deferredErrPayload, releaseLock, publishEvent)
}

func (s *Service) broadcastBrowserHandoffUpdated(ctx context.Context, row store.BrowserHandoff) {
	dto := row.ToDTO()
	seq := s.appendSyncEvent(ctx, row.UserID, protocol.SyncEntityBrowserHandoff, row.ID, protocol.SyncOpUpsert, dto)
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventBrowserHandoffUpdated,
		UserID:    row.UserID,
		ChangeSeq: seq,
		Data: protocol.BrowserHandoffUpdatedEventData{
			BotID:     row.BotID,
			MessageID: row.MessageID,
			Handoff:   dto,
		},
	})
}

func (s *Service) finalizeAwaitingBrowserHumanMessageIfNoPending(ctx context.Context, userID, botID, messageID string) {
	msg, err := s.store.GetMessageByID(ctx, userID, botID, messageID)
	if err != nil || msg.Status != protocol.MessageStatusAwaitingBrowserHuman {
		return
	}
	bhMap, err := s.store.ListBrowserHandoffsByMessageIDs(ctx, userID, []string{messageID})
	if err == nil {
		for _, h := range bhMap[messageID] {
			if h.Status == protocol.BrowserHandoffWaitingHuman {
				return
			}
		}
	}
	msg.Status = protocol.MessageStatusCompleted
	msg.UpdatedAt = s.now()
	updated, err := s.store.UpdateMessage(ctx, msg)
	if err != nil {
		return
	}
	dto := s.enrichMessageDTO(ctx, updated)
	seq := s.appendSyncEvent(ctx, userID, protocol.SyncEntityMessage, updated.ID, protocol.SyncOpUpsert, dto)
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMessageCreated,
		UserID:    userID,
		ChangeSeq: seq,
		Data: protocol.MessageCreatedEventData{
			BotID:   botID,
			Message: dto,
		},
	})
}
