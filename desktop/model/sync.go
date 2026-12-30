package model

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
	"github.com/eloxt/fairy/shared/textutil"
)

// BootstrapAndSync runs initial full bootstrap (or incremental catch-up when cursor exists)
// and hydrates local SQLite + reactive UI state.
func (s *AppState) BootstrapAndSync(ctx context.Context) error {
	return s.bootstrapAndSyncForGen(ctx, s.currentAuthGen())
}

func (s *AppState) bootstrapAndSyncForGen(ctx context.Context, expectedGen uint64) error {
	isStale := func() bool {
		return !s.isCurrentAuthGen(expectedGen) || (ctx != nil && ctx.Err() != nil)
	}
	if isStale() {
		return context.Canceled
	}

	boot, scheduledSends, err := s.Client.SyncBootstrapV25(ctx)
	if err != nil {
		return err
	}
	if isStale() {
		return context.Canceled
	}

	sortedBots := make([]protocol.BotDTO, len(boot.Bots))
	for i, b := range boot.Bots {
		sortedBots[i] = normalizeBotDTO(b)
	}
	sortBots(sortedBots)

	sortedSections := make([]protocol.BotSectionDTO, len(boot.BotSections))
	copy(sortedSections, boot.BotSections)
	sortBotSections(sortedSections)

	prevUserID := s.currentUserID()
	if prevUserID != "" && prevUserID != boot.User.ID {
		if isStale() {
			return context.Canceled
		}
		s.StopClientToolsWS()
		s.mu.Lock()
		if s.authGen != expectedGen || (ctx != nil && ctx.Err() != nil) {
			s.mu.Unlock()
			return context.Canceled
		}
		s.clearAttachmentCachesLocked()
		s.clearConnectionsCacheLocked()
		s.clearSchedulesCacheLocked()
		s.cachedRateLimitFails = make(map[string]RateLimitFailureInfo)
		s.scheduledSendInFlight = make(map[string]bool)
		s.memoryRestoreInFlight = make(map[string]bool)
		s.memoryRevertInFlight = make(map[string]bool)
		s.questionInFlight = make(map[string]bool)
		s.waitingUserBots = make(map[string]bool)
		s.botFeedbackPulses = make(map[string]BotFeedbackPulse)
		if s.ledger != nil {
			s.ledger.ResetAll()
		}
		s.mu.Unlock()
		s.removeAttachmentDiskCache(prevUserID, "")
		s.ClearConnectorIconCache()
		s.bumpAttachmentThumbVersion()
		s.dispatch(func() {
			if !s.isCurrentAuthGen(expectedGen) {
				return
			}
			s.ConnectionsOverview.Set(nil)
			s.ApprovalBusyIDs.Set(map[string]bool{})
			s.ApprovalProgress.Set(map[string]protocol.ApprovalProgressEventData{})
			s.QuestionBusyIDs.Set(map[string]bool{})
			if s.BotWaitingUserIDs != nil {
				s.BotWaitingUserIDs.Set(map[string]bool{})
			}
			if s.BotFeedback != nil {
				s.BotFeedback.Set(map[string]BotFeedbackPulse{})
			}
			s.ScheduledSendBusyIDs.Set(map[string]bool{})
			s.MemoryRestoreBusyIDs.Set(map[string]bool{})
			s.MemoryRevertBusyIDs.Set(map[string]bool{})
			s.HighlightedApprovalID.Set("")
			s.Schedules.Set(protocol.ListSchedulesResponse{})
			s.ScheduleMeta.Set(map[string]ScheduleV25Meta{})
			s.BotScheduledSends.Set(map[string]ScheduledSendDTO{})
			s.RateLimitFailures.Set(map[string]RateLimitFailureInfo{})
			s.SchedulesError.Set("")
			s.AdminUsers.Set(nil)
			s.AdminOAuthApps.Set(nil)
			s.AdminOAuthCallbackURL.Set("")
			s.AdminMCPServers.Set(nil)
			s.AdminPersonalMCPPolicy.Set(nil)
			s.AdminMemorySleep.Set(nil)
		})
	}
	if isStale() {
		return context.Canceled
	}
	if s.Store != nil {
		if isStale() {
			return context.Canceled
		}
		_ = s.Store.SaveUser(boot.User)
		if isStale() {
			return context.Canceled
		}
		_ = s.Store.ReplaceModels(boot.Models)
		_ = s.Store.ReplaceBotSections(boot.User.ID, sortedSections)
		_ = s.Store.ReplaceBots(boot.User.ID, sortedBots)
		_ = s.Store.ReplaceMemories(boot.User.ID, protocol.MemoryScopeGlobal, "", boot.GlobalMemories)
		_ = s.Store.ReplaceScheduledSends(boot.User.ID, scheduledSends)
		_ = s.Store.SetSyncCursor(boot.User.ID, boot.ChangeSeq)
	}

	selectedID := s.selectedBotID()
	validSel := false
	presentIDs := make(map[string]bool, len(sortedBots))
	for _, b := range sortedBots {
		presentIDs[b.ID] = true
		if b.ID == selectedID {
			validSel = true
		}
	}
	if !validSel {
		selectedID = pickInitialSelectedBotID(sortedBots)
	}

	var removedBotIDs []string
	s.mu.Lock()
	if s.authGen != expectedGen || (ctx != nil && ctx.Err() != nil) {
		s.mu.Unlock()
		return context.Canceled
	}
	if prevUserID == boot.User.ID {
		for _, prev := range s.cachedBots {
			if !presentIDs[prev.ID] {
				removedBotIDs = append(removedBotIDs, prev.ID)
			}
		}
	}
	s.cachedUserID = boot.User.ID
	s.deletedBots = make(map[string]bool)
	s.deletedSections = make(map[string]bool)
	s.cachedBots = append([]protocol.BotDTO(nil), sortedBots...)
	s.botsCacheSynced = true
	s.cachedBotSections = append([]protocol.BotSectionDTO(nil), sortedSections...)
	s.cachedSelectedBotID = selectedID
	s.cachedOfflineMode = false
	ssMap := make(map[string]ScheduledSendDTO, len(scheduledSends))
	for _, ss := range scheduledSends {
		if ss.IsActive() {
			ssMap[ss.BotID] = CloneScheduledSendDTO(ss)
		}
	}
	s.cachedScheduledSends = CloneScheduledSendMap(ssMap)
	s.mu.Unlock()

	s.LoadLocalToolsForUser(boot.User.ID)
	s.SyncActiveModelVisionFromModels(boot.Models)
	if isStale() {
		return context.Canceled
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(expectedGen) {
			return
		}
		u := boot.User
		s.CurrentUser.Set(&u)
		s.Models.Set(boot.Models)
		s.BotSections.Set(sortedSections)
		s.Bots.Set(sortedBots)
		s.SelectedBotID.Set(selectedID)
		if selectedID == "" {
			s.Messages.Set(nil)
		}
		s.GlobalMemory.Memories.Set(boot.GlobalMemories)
		s.BotScheduledSends.Set(CloneScheduledSendMap(ssMap))
		s.OfflineMode.Set(false)
		s.emitTotalUnread(sortedBots)
	})

	if isStale() {
		return context.Canceled
	}
	for _, removedID := range removedBotIDs {
		s.notifyBotDeleted(removedID)
	}

	s.syncUserAvatarAsync(boot.User)

	if isStale() {
		return context.Canceled
	}
	_ = s.LoadMemoryScope(ctx, protocol.MemoryScopeGlobal, nil)
	if isStale() {
		return context.Canceled
	}
	_, _ = s.LoadConnectionsOverview(ctx)
	if isStale() {
		return context.Canceled
	}
	_, _ = s.LoadSchedules(ctx)
	if isStale() {
		return context.Canceled
	}
	if selectedID != "" {
		_ = s.SelectBot(ctx, selectedID)
	}
	return nil
}

// SyncChanges pulls incremental deltas from /v1/sync/changes since the locally stored cursor.
// Automatically falls back to full BootstrapAndSync if the server signals reset_needed.
func (s *AppState) SyncChanges(ctx context.Context) (int, error) {
	uid := s.currentUserID()
	if uid == "" {
		return 0, nil
	}
	var cursor int64
	if s.Store != nil {
		cursor, _ = s.Store.GetSyncCursor(uid)
	}

	totalApplied := 0
	for {
		resp, err := s.Client.SyncChanges(ctx, cursor, 200)
		if err != nil {
			return totalApplied, err
		}
		if resp.ResetNeeded {
			if err := s.BootstrapAndSync(ctx); err != nil {
				return totalApplied, err
			}
			return totalApplied, nil
		}
		for _, evt := range resp.Events {
			s.applySyncEvent(ctx, evt)
			if evt.ChangeSeq > cursor {
				cursor = evt.ChangeSeq
			}
			totalApplied++
		}
		if resp.LatestSeq > cursor {
			cursor = resp.LatestSeq
		}
		if s.Store != nil {
			_ = s.Store.SetSyncCursor(uid, cursor)
		}
		if !resp.HasMore {
			break
		}
	}
	return totalApplied, nil
}

func (s *AppState) applySyncEvent(ctx context.Context, evt protocol.SyncEventDTO) {
	uid := s.currentUserID()
	if uid == "" {
		return
	}
	raw, _ := json.Marshal(evt.Payload)

	switch evt.EntityType {
	case protocol.SyncEntityBotSection:
		if evt.Op == protocol.SyncOpDelete {
			s.removeBotSectionLocal(evt.EntityID)
			return
		}
		var sec protocol.BotSectionDTO
		if json.Unmarshal(raw, &sec) == nil && sec.ID != "" {
			s.upsertBotSectionLocal(sec)
		}

	case protocol.SyncEntityBot:
		if evt.Op == protocol.SyncOpDelete {
			s.removeBotLocal(ctx, evt.EntityID)
			return
		}
		var bot protocol.BotDTO
		if json.Unmarshal(raw, &bot) == nil && bot.ID != "" {
			s.upsertBotLocal(bot)
		}

	case protocol.SyncEntityMessage:
		if evt.Op == protocol.SyncOpDelete {
			if s.Store != nil {
				_ = s.Store.DeleteMessage(uid, evt.EntityID)
			}
			s.removeCachedMessage("", evt.EntityID)
			s.dispatch(func() {
				s.Messages.Set(removeMessageByID(s.Messages.Peek(), evt.EntityID))
				s.mu.RLock()
				states := make([]*BotChatState, 0, len(s.botStates))
				for _, bs := range s.botStates {
					states = append(states, bs)
				}
				s.mu.RUnlock()
				for _, bs := range states {
					bs.Messages.Set(removeMessageByID(bs.Messages.Peek(), evt.EntityID))
				}
			})
			return
		}
		var msg protocol.MessageDTO
		if json.Unmarshal(raw, &msg) == nil && msg.ID != "" {
			if isGhostEmptyFailedAssistant(msg) {
				parentID := ""
				if msg.ParentUserMessageID != nil {
					parentID = *msg.ParentUserMessageID
				}
				s.handleEmptyCanceled(msg.BotID, parentID, msg.ID)
				return
			}
			if s.Store != nil {
				_ = s.Store.UpsertMessages(uid, []protocol.MessageDTO{msg})
			}
			bs := s.peekBotState(msg.BotID)
			s.mergeCachedBotMessages(msg.BotID, []protocol.MessageDTO{msg})
			s.mergeCachedMessagesIfSelected(msg.BotID, []protocol.MessageDTO{msg})
			s.dispatch(func() {
				if bs != nil {
					bs.Messages.Set(mergeMessagesBySeq(bs.Messages.Peek(), []protocol.MessageDTO{msg}))
				}
				if s.SelectedBotID.Peek() == msg.BotID {
					s.Messages.Set(mergeMessagesBySeq(s.Messages.Peek(), []protocol.MessageDTO{msg}))
				}
			})
		}

	case protocol.SyncEntityMemory, protocol.SyncEntityBlocklist:
		// Refresh affected scope memories from server to keep budget & revisions authoritative.
		go func() {
			_ = s.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil)
			if curBot := s.selectedBotID(); curBot != "" {
				b := curBot
				_ = s.LoadMemoryScope(context.Background(), protocol.MemoryScopeBot, &b)
			}
		}()

	case protocol.SyncEntityUserState:
		var u protocol.UserDTO
		if json.Unmarshal(raw, &u) == nil && u.ID != "" && (uid == "" || u.ID == uid) {
			if s.Store != nil {
				_ = s.Store.SaveUser(u)
			}
			s.dispatch(func() {
				cp := u
				s.CurrentUser.Set(&cp)
			})
			s.syncUserAvatarAsync(u)
		}

	case protocol.SyncEntityConnection:
		sessCtx := s.sessionContext()
		go func() {
			_, _ = s.LoadConnectionsOverview(sessCtx)
			s.refreshOpenBotMCPServersAsync()
		}()

	case protocol.SyncEntityApproval:
		var ap protocol.ToolApprovalDTO
		if json.Unmarshal(raw, &ap) == nil && ap.ID != "" {
			s.UpsertApprovalLocal(ap.BotID, ap.MessageID, ap)
		}

	case protocol.SyncEntityQuestion:
		var q protocol.ToolQuestionDTO
		if json.Unmarshal(raw, &q) == nil && q.ID != "" {
			s.UpsertQuestionLocal(q.BotID, q.MessageID, q)
		}

	case protocol.SyncEntitySchedule:
		if evt.Op == protocol.SyncOpDelete {
			s.RemoveScheduleLocal(evt.EntityID)
			return
		}
		var sc protocol.ScheduleDTO
		if json.Unmarshal(raw, &sc) == nil && sc.ID != "" {
			var meta ScheduleV25Meta
			_ = json.Unmarshal(raw, &meta)
			s.UpsertScheduleLocalWithMeta(sc, &meta)
		}

	case SyncEntityScheduledSend:
		if evt.Op == protocol.SyncOpDelete {
			var payload struct {
				BotID string `json:"bot_id"`
			}
			_ = json.Unmarshal(raw, &payload)
			targetBot := payload.BotID
			if targetBot == "" {
				targetBot = evt.EntityID
			}
			s.SetScheduledSendLocal(targetBot, nil)
			return
		}
		var ss ScheduledSendDTO
		if json.Unmarshal(raw, &ss) == nil && ss.BotID != "" {
			s.SetScheduledSendLocal(ss.BotID, &ss)
		}
	}
}

// StartRealtimeLoop opens the persistent user-level SSE stream (/v1/sync/events) with automatic reconnect & catch-up.
// Idempotent single-instance per active user; stops any prior loop when switching users.
func (s *AppState) StartRealtimeLoop(parent context.Context) {
	if parent == nil {
		parent = s.bgCtx
	}
	uid := s.currentUserID()

	s.mu.Lock()
	if s.syncCancel != nil && uid != "" && s.syncUserID == uid {
		s.mu.Unlock()
		return
	}
	prevCancel := s.syncCancel
	ctx, cancel := context.WithCancel(parent)
	s.syncGen++
	gen := s.syncGen
	s.syncCancel = cancel
	s.syncUserID = uid
	s.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}

	go func() {
		defer func() {
			s.mu.Lock()
			if s.syncGen == gen {
				s.syncCancel = nil
				s.syncUserID = ""
			}
			s.mu.Unlock()
		}()

		backoff := 500 * time.Millisecond
		for ctx.Err() == nil {
			err := s.Client.StreamUserEvents(ctx, func(env protocol.UserEventEnvelope, rawData json.RawMessage) {
				backoff = 500 * time.Millisecond
				s.handleRealtimeUserEvent(ctx, env, rawData)
			})
			if ctx.Err() != nil {
				return
			}
			var apiErr *APIError
			if errors.As(err, &apiErr) && (apiErr.Code == protocol.ErrAccountDisabled || apiErr.Code == protocol.ErrAccountRejected || apiErr.StatusCode == 401) {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 10*time.Second {
				backoff *= 2
			}
			// Catch up any missed events after reconnect.
			_, _ = s.SyncChanges(ctx)
		}
	}()
}

// StartRealtimeLoopIfReady safely checks GateReady and starts the single-instance realtime loop.
func (s *AppState) StartRealtimeLoopIfReady() {
	if s.cachedGateState() == GateReady {
		s.StartRealtimeLoop(s.sessionContext())
	}
}

// RealtimeLoopRunning reports whether a realtime SSE loop is currently active.
func (s *AppState) RealtimeLoopRunning() bool {
	s.mu.RLock()
	running := s.syncCancel != nil
	s.mu.RUnlock()
	return running
}

func (s *AppState) StopRealtimeLoop() {
	s.mu.Lock()
	cancel := s.syncCancel
	s.syncCancel = nil
	s.syncUserID = ""
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *AppState) handleRealtimeUserEvent(ctx context.Context, env protocol.UserEventEnvelope, rawData json.RawMessage) {
	uid := s.currentUserID()
	if uid != "" && env.ChangeSeq > 0 && s.Store != nil {
		cur, _ := s.Store.GetSyncCursor(uid)
		if env.ChangeSeq == cur+1 {
			_ = s.Store.SetSyncCursor(uid, env.ChangeSeq)
		} else if env.ChangeSeq > cur+1 && env.Event != protocol.UserEventAccountRevoked {
			// Gap detected: pull missing changes before advancing cursor.
			if _, err := s.SyncChanges(ctx); err == nil {
				if afterCur, cErr := s.Store.GetSyncCursor(uid); cErr == nil && env.ChangeSeq == afterCur+1 {
					_ = s.Store.SetSyncCursor(uid, env.ChangeSeq)
				}
			}
		}
	}

	switch env.Event {
	case protocol.UserEventAccountRevoked:
		var data protocol.AccountRevokedEventData
		_ = json.Unmarshal(rawData, &data)
		code := protocol.ErrUnauthorized
		if data.Status == protocol.UserStatusDisabled {
			code = protocol.ErrAccountDisabled
		} else if data.Status == protocol.UserStatusRejected {
			code = protocol.ErrAccountRejected
		}
		msg := data.Reason
		if msg == "" {
			msg = T("auth.session_revoked")
		}
		s.HandleAccountRevoked(code, msg)

	case protocol.UserEventBotSectionUpdated:
		var data protocol.BotSectionUpdatedEventData
		if json.Unmarshal(rawData, &data) == nil {
			if data.Deleted {
				s.removeBotSectionLocal(data.SectionID)
			} else if len(data.Sections) > 0 {
				s.replaceBotSectionsLocal(data.Sections)
			} else if data.Section != nil {
				s.upsertBotSectionLocal(*data.Section)
			}
		}

	case protocol.UserEventBotUpdated:
		var data protocol.BotUpdatedEventData
		if json.Unmarshal(rawData, &data) == nil {
			if data.Deleted {
				s.removeBotLocal(ctx, data.BotID)
			} else if len(data.Bots) > 0 {
				s.replaceBotsLocal(data.Bots)
			} else if data.Bot != nil {
				s.upsertBotLocal(*data.Bot)
			}
		}

	case protocol.UserEventRunStarted:
		var data protocol.RunStartedEventData
		if json.Unmarshal(rawData, &data) == nil && data.BotID != "" {
			s.ClearBotFeedback(data.BotID)
			if b := s.findBot(data.BotID); b != nil {
				rid := data.RunID
				b.ActiveRunID = &rid
				s.upsertBotLocal(*b)
			}
			// If user is currently viewing this bot (in main or standalone window) and another device started a run, attach live SSE!
			if s.isBotViewed(data.BotID) && s.ActiveRunForBot(data.BotID) == nil {
				s.AttachRunStream(data.BotID, data.RunID, data.UserMessageID, data.AssistantMessageID)
			}
		}

	case protocol.UserEventMessageCreated:
		var data protocol.MessageCreatedEventData
		if json.Unmarshal(rawData, &data) == nil && data.Message.ID != "" {
			if isGhostEmptyFailedAssistant(data.Message) {
				parentID := ""
				if data.Message.ParentUserMessageID != nil {
					parentID = *data.Message.ParentUserMessageID
				}
				s.handleEmptyCanceled(data.BotID, parentID, data.Message.ID)
				return
			}
			if data.Message.Role == protocol.MessageRoleAssistant {
				data.Message.Content = StripHiddenProtocolTags(data.Message.Content)
			}
			if uid != "" && s.Store != nil {
				_ = s.Store.UpsertMessages(uid, []protocol.MessageDTO{data.Message})
			}
			bs := s.peekBotState(data.BotID)
			s.mergeCachedBotMessages(data.BotID, []protocol.MessageDTO{data.Message})
			s.mergeCachedMessagesIfSelected(data.BotID, []protocol.MessageDTO{data.Message})
			s.dispatch(func() {
				if bs != nil {
					bs.Messages.Set(mergeMessagesBySeq(bs.Messages.Peek(), []protocol.MessageDTO{data.Message}))
				}
				if s.SelectedBotID.Peek() == data.BotID {
					s.Messages.Set(mergeMessagesBySeq(s.Messages.Peek(), []protocol.MessageDTO{data.Message}))
				}
			})
			if data.Message.Role != protocol.MessageRoleSystemEvent && data.Message.Status != protocol.MessageStatusSuperseded && !IsEmptyLazyCarrier(data.Message) {
				if b := s.findBot(data.BotID); b != nil {
					if data.Message.Seq > b.LastMessageSeq {
						b.LastMessageSeq = data.Message.Seq
					}
					at := data.Message.CreatedAt
					b.LastMessageAt = &at
					b.LastMessagePreview = BuildAttachmentPreview(data.Message.Content, data.Message.Attachments)
					if !s.isBotViewed(data.BotID) && data.Message.Role == protocol.MessageRoleAssistant && HasVisibleBodyText(data.Message.Content) {
						b.UnreadCount++
					}
					s.upsertBotLocal(*b)
				}
			}
		}

	case protocol.UserEventRunFinished:
		var data protocol.RunFinishedEventData
		var v25 RunFinishedV25Meta
		_ = json.Unmarshal(rawData, &v25)
		if json.Unmarshal(rawData, &data) == nil && data.BotID != "" {
			isTurnTransition := data.Reason != protocol.RunFinishedReasonReset
			var botName string
			if b := s.findBot(data.BotID); b != nil {
				botName = b.Name
				// Always clear ActiveRunID even on defensive reset so bot lock unblocks cleanly.
				b.ActiveRunID = nil
				if isTurnTransition && !data.SuppressedNoOutput && data.Preview != "" {
					b.LastMessagePreview = textutil.StripMarkdownForPreview(data.Preview)
				}
				s.upsertBotLocal(*b)
			}
			// Defensive reset (reason == "reset") MUST NOT trigger completion side-effects
			// such as empty-failed cleanup or desktop notifications (docs/arch/v2.5.md §5.2.3).
			if isTurnTransition {
				if data.Status == protocol.MessageStatusFailed {
					if data.AssistantMessageID != "" {
						if !s.messageHasPreservedArtifacts(data.BotID, data.AssistantMessageID) {
							s.handleEmptyCanceled(data.BotID, "", data.AssistantMessageID)
						}
					}
					s.TriggerBotFeedback(data.BotID, BotFeedbackError)
				}
				// V2.11: OS notification fires strictly once per turn on UserEventRunFinished
				// (suppressed when SuppressedNoOutput is true), preferring NotificationSummary.
				if data.Status == protocol.MessageStatusCompleted && !data.SuppressedNoOutput {
					s.TriggerBotFeedback(data.BotID, BotFeedbackCompleted)
					if s.OnRunFinishedNotify != nil {
						rawSummary := strings.TrimSpace(data.NotificationSummary)
						if rawSummary == "" {
							rawSummary = strings.TrimSpace(v25.NotificationSummary)
						}
						summary := SanitizeNotificationSummary(rawSummary, data.Preview)
						s.OnRunFinishedNotify(data.BotID, botName, summary)
					}
				}
			}
		}

	case protocol.UserEventMemoryChanged:
		var data protocol.MemoryChangedEventData
		if json.Unmarshal(rawData, &data) == nil {
			go func() {
				if data.Scope == protocol.MemoryScopeGlobal {
					_ = s.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil)
				} else if data.BotID != nil && *data.BotID != "" && (s.isBotViewed(*data.BotID) || s.peekBotState(*data.BotID) != nil) {
					_ = s.LoadMemoryScope(context.Background(), protocol.MemoryScopeBot, data.BotID)
				}
			}()
		}

	case protocol.UserEventUserUpdated:
		var data protocol.UserUpdatedEventData
		if json.Unmarshal(rawData, &data) == nil && data.User.ID != "" && (uid == "" || data.User.ID == uid) {
			u := data.User
			if s.Store != nil {
				_ = s.Store.SaveUser(u)
			}
			s.dispatch(func() {
				cp := u
				s.CurrentUser.Set(&cp)
			})
			s.syncUserAvatarAsync(u)
		}

	case protocol.UserEventConnectionUpdated:
		var data protocol.ConnectionUpdatedEventData
		_ = json.Unmarshal(rawData, &data)
		sessCtx := s.sessionContext()
		go func() {
			_, _ = s.LoadConnectionsOverview(sessCtx)
			if data.BotID != "" && s.findBot(data.BotID) != nil {
				_, _ = s.LoadBotMCPServers(sessCtx, data.BotID)
			}
			s.refreshOpenBotMCPServersAsync()
		}()

	case protocol.UserEventApprovalUpdated:
		var data protocol.ApprovalUpdatedEventData
		if json.Unmarshal(rawData, &data) == nil && data.Approval.ID != "" {
			s.UpsertApprovalLocal(data.BotID, data.MessageID, data.Approval)
		}

	case protocol.UserEventApprovalProgress:
		var data protocol.ApprovalProgressEventData
		if json.Unmarshal(rawData, &data) == nil && data.ApprovalID != "" {
			s.SetApprovalProgressLocal(data)
		}

	case protocol.UserEventQuestionUpdated:
		var data protocol.QuestionUpdatedEventData
		if json.Unmarshal(rawData, &data) == nil && data.Question.ID != "" {
			s.UpsertQuestionLocal(data.BotID, data.MessageID, data.Question)
		}

	case protocol.UserEventScheduleUpdated:
		var data protocol.ScheduleUpdatedEventData
		var rawWrap struct {
			Schedule json.RawMessage `json:"schedule"`
		}
		_ = json.Unmarshal(rawData, &rawWrap)
		if json.Unmarshal(rawData, &data) == nil {
			if data.Deleted || (data.Schedule != nil && data.Schedule.Status == protocol.ScheduleStatusDeleted) {
				s.RemoveScheduleLocal(data.ScheduleID)
			} else if data.Schedule != nil && data.Schedule.ID != "" {
				var meta ScheduleV25Meta
				if len(rawWrap.Schedule) > 0 {
					_ = json.Unmarshal(rawWrap.Schedule, &meta)
				}
				s.UpsertScheduleLocalWithMeta(*data.Schedule, &meta)
			} else {
				s.mu.RLock()
				bgCtx := s.bgCtx
				s.mu.RUnlock()
				go func() {
					_, _ = s.LoadSchedules(bgCtx)
				}()
			}
		}

	case UserEventScheduledSendUpdated:
		var data ScheduledSendUpdatedEventData
		if json.Unmarshal(rawData, &data) == nil {
			botID := data.BotID
			if botID == "" && data.ScheduledSend != nil {
				botID = data.ScheduledSend.BotID
			}
			if botID != "" {
				s.SetScheduledSendLocal(botID, data.ScheduledSend)
			}
		}

	case protocol.UserEventScheduleTriggered:
		var data protocol.ScheduleTriggeredEventData
		if json.Unmarshal(rawData, &data) == nil && data.BotID != "" {
			if data.BotName == "" {
				if b := s.findBot(data.BotID); b != nil {
					data.BotName = b.Name
				}
			}
			if s.OnScheduleTriggeredNotify != nil {
				s.OnScheduleTriggeredNotify(data)
			} else if s.OnRunFinishedNotify != nil {
				s.OnRunFinishedNotify(data.BotID, data.BotName, data.Preview)
			}
		}
	}
}
