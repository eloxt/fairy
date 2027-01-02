package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/config"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/email"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/scheduler"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type clientTimezoneCtxKey struct{}
type clientInstanceIDCtxKey struct{}

// WithClientTimezone attaches the client's reported IANA timezone (from X-Fairy-Timezone) to ctx.
func WithClientTimezone(ctx context.Context, tz string) context.Context {
	trimmed := strings.TrimSpace(tz)
	if trimmed == "" {
		return ctx
	}
	return context.WithValue(ctx, clientTimezoneCtxKey{}, trimmed)
}

// ClientTimezoneFromContext extracts the client's IANA timezone from ctx, or "" if unset.
func ClientTimezoneFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(clientTimezoneCtxKey{}).(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// WithClientInstanceID attaches the caller's X-Fairy-Client-Instance-ID to ctx.
func WithClientInstanceID(ctx context.Context, instanceID string) context.Context {
	trimmed := strings.TrimSpace(instanceID)
	if trimmed == "" {
		return ctx
	}
	return context.WithValue(ctx, clientInstanceIDCtxKey{}, trimmed)
}

// ClientInstanceIDFromContext extracts the caller's X-Fairy-Client-Instance-ID from ctx, or "" if unset.
func ClientInstanceIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(clientInstanceIDCtxKey{}).(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// PostSystemAssistantMessage inserts a native assistant notice directly into a bot's timeline
// without invoking an LLM (used for one-shot late-delivery notices and 3-failure auto-pause notices).
func (s *Service) PostSystemAssistantMessage(ctx context.Context, userID, botID, content string) (protocol.MessageDTO, error) {
	now := s.now()
	var (
		savedMsg store.Message
		dto      protocol.MessageDTO
		seq      int64
	)

	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var txErr error
		savedMsg, txErr = tx.CreateMessage(ctx, store.Message{
			ID:         uuid.NewString(),
			BotID:      botID,
			UserID:     userID,
			Role:       protocol.MessageRoleAssistant,
			Content:    content,
			Status:     protocol.MessageStatusCompleted,
			TokenCount: store.EstimateTokens(content),
			CreatedAt:  now,
			UpdatedAt:  now,
		})
		if txErr != nil {
			return txErr
		}

		at := savedMsg.CreatedAt
		preview := previewSnippet(savedMsg.Content)
		if txErr = tx.UpdateBotLastMessage(ctx, userID, botID, savedMsg.Seq, &at, preview); txErr != nil {
			return txErr
		}

		dto = s.enrichMessageDTOWithStore(ctx, tx, savedMsg)
		raw, _ := json.Marshal(dto)
		seq, txErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityMessage,
			EntityID:   savedMsg.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    raw,
		})
		return txErr
	})
	if err != nil {
		return protocol.MessageDTO{}, err
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMessageCreated,
		UserID:    userID,
		ChangeSeq: seq,
		Data: protocol.MessageCreatedEventData{
			BotID:   botID,
			Message: dto,
		},
	})
	return dto, nil
}

// PostScheduleSystemEvent inserts a centered borderless system_event timeline entry
// (e.g. schedule created/updated/deleted) without updating bots.last_message_* or unread_count,
// and strictly excluded from all LLM context assembly, search, compaction, and memory pipelines.
func (s *Service) PostScheduleSystemEvent(ctx context.Context, userID, botID string, evt protocol.SystemEventDTO) (protocol.MessageDTO, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(botID) == "" {
		return protocol.MessageDTO{}, nil
	}
	now := s.now()
	evtCopy := evt
	var (
		savedMsg store.Message
		dto      protocol.MessageDTO
		seq      int64
	)
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if _, err := tx.GetBotByID(ctx, userID, botID); err != nil {
			return err
		}
		var txErr error
		savedMsg, txErr = tx.CreateMessage(ctx, store.Message{
			ID:                  uuid.NewString(),
			BotID:               botID,
			UserID:              userID,
			Role:                protocol.MessageRoleSystemEvent,
			Content:             "",
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: nil,
			TopicSegmentID:      nil,
			RunID:               nil,
			BubbleIndex:         0,
			IsCarrier:           false,
			SystemEvent:         &evtCopy,
			TokenCount:          0,
			CreatedAt:           now,
			UpdatedAt:           now,
		})
		if txErr != nil {
			return txErr
		}

		// Intentionally do NOT call UpdateBotLastMessage so sidebar preview, sort order,
		// and unread badge count remain completely undisturbed.
		dto = savedMsg.ToDTO()
		raw, _ := json.Marshal(dto)
		seq, txErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityMessage,
			EntityID:   savedMsg.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    raw,
		})
		return txErr
	})
	if err != nil {
		return protocol.MessageDTO{}, err
	}

	if s.bus != nil {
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
	return dto, nil
}

// ExecuteScheduledTurn runs a proactive unattended scheduled routine for a bot.
// It acquires the bot's single-flight lock (returning ErrBotBusy immediately if busy),
// bills all LLM calls under call_type="scheduled_run", allows read-only external tools,
// and strictly enforces the unattended safety red line: any external write tool produces
// a persistent tool_approvals confirmation card with a 2-hour TTL (never executes silently).
func (s *Service) ExecuteScheduledTurn(ctx context.Context, in scheduler.ScheduledTurnInput) (scheduler.ScheduledTurnResult, error) {
	model, err := s.resolveBotModel(ctx, in.Bot)
	if err != nil {
		return scheduler.ScheduledTurnResult{
			Status:       protocol.MessageStatusFailed,
			ErrorMessage: err.Error(),
		}, err
	}

	runID := uuid.NewString()
	if err := s.acquireSingleFlight(ctx, in.Bot, runID); err != nil {
		return scheduler.ScheduledTurnResult{
			Status:       protocol.MessageStatusFailed,
			ErrorMessage: err.Error(),
		}, err
	}

	bgCtx := context.Background()
	var releaseOnce sync.Once
	releaseLock := func() {
		releaseOnce.Do(func() {
			s.releaseSingleFlight(bgCtx, in.UserID, in.Bot.ID, runID)
		})
	}
	defer releaseLock()

	if err := s.store.UpdateBotActiveRun(ctx, in.UserID, in.Bot.ID, &runID); err != nil {
		return scheduler.ScheduledTurnResult{
			Status:       protocol.MessageStatusFailed,
			ErrorMessage: err.Error(),
		}, err
	}

	tracker := newTurnBubbleTracker(s, turnBubbleTrackerConfig{
		UserID:          in.UserID,
		BotID:           in.Bot.ID,
		RunID:           runID,
		SentTimezone:    in.Schedule.Timezone,
		IsScheduled:     true,
		SendMessageMode: model.SupportsTools,
	})

	// Keep the single-flight lock renewed while the scheduled turn is running.
	renewCtx, cancelRenew := context.WithCancel(ctx)
	defer cancelRenew()
	if s.cache != nil {
		go func() {
			ticker := time.NewTicker(runLockRenewInterval)
			defer ticker.Stop()
			for {
				select {
				case <-renewCtx.Done():
					return
				case <-ticker.C:
					_, _ = s.cache.RenewBotRunLock(bgCtx, in.Bot.ID, runID, runLockTTL)
				}
			}
		}()
	}

	capabilityOverview := ""
	if !s.legacyEagerTools && model.SupportsTools && s.registry != nil {
		preCatalog := s.registry.BuildCatalog(ctx, agent.ExecutionContext{
			UserID:      in.UserID,
			BotID:       in.Bot.ID,
			Model:       model,
			IsScheduled: true,
			Unattended:  true,
		})
		capabilityOverview = preCatalog.RenderCapabilityOverview()
	}

	var schedSkillsBlock string
	var schedActiveSkillCount int
	if s.skillsProv != nil {
		if sb, cnt, sErr := s.skillsProv.ResolveSkillsBlockForTurn(ctx, in.UserID, in.Bot.ID, in.Schedule.Instruction); sErr != nil {
			slog.Warn("resolve_skills_block_failed", "user_id", in.UserID, "bot_id", in.Bot.ID, "err", sErr)
		} else {
			schedSkillsBlock = sb
			schedActiveSkillCount = cnt
		}
	}

	asmOut, err := s.assembler.AssembleScheduled(ctx, chatctx.AssembleScheduledInput{
		UserID:             in.UserID,
		Bot:                in.Bot,
		Model:              model,
		Title:              in.Schedule.Title,
		Instruction:        in.Schedule.Instruction,
		Timezone:           in.Schedule.Timezone,
		ScheduledFor:       in.ScheduledFor,
		CapabilityOverview: capabilityOverview,
		SkillsBlock:        schedSkillsBlock,
		SilentIfNoChange:   in.Schedule.SilentIfNoChange,
		Now:                s.now(),
	})
	if err != nil {
		return scheduler.ScheduledTurnResult{
			Status:       protocol.MessageStatusFailed,
			ErrorMessage: err.Error(),
		}, err
	}
	if asmOut.SegmentID != "" {
		tracker.setTopicSegmentID(asmOut.SegmentID)
	}

	initialLoadedTools := append([]string(nil), asmOut.LoadedTools...)
	if schedActiveSkillCount > 0 && model.SupportsTools {
		var added bool
		initialLoadedTools, added = agent.AppendMonotonicLoadedTools(initialLoadedTools, agent.BuiltinSkillReadToolIDs()...)
		if added && asmOut.SegmentID != "" {
			tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if _, uErr := s.store.UpdateTopicSegmentToolState(tCtx, in.UserID, asmOut.SegmentID, initialLoadedTools, nil); uErr != nil {
				slog.Warn("persist_topic_segment_loaded_tools_failed",
					"user_id", in.UserID,
					"bot_id", in.Bot.ID,
					"segment_id", asmOut.SegmentID,
					"err", uErr.Error(),
				)
			}
			cancel()
		}
	}

	turnExecCtx := agent.ExecutionContext{
		UserID:             in.UserID,
		BotID:              in.Bot.ID,
		RunID:              runID,
		SegmentID:          asmOut.SegmentID,
		CurrentUserMessage: in.Schedule.Instruction,
		AssistantMessageID: "",
		Timezone:           resolveResumeTimezone(bgCtx, s.store, in.UserID, asmOut.ActiveTimezone, in.Schedule.Timezone),
		Model:              model,
		IsScheduled:        true,
		Unattended:         true,
		SilentIfNoChange:   in.Schedule.SilentIfNoChange,
		ApprovalTTL:        defaultScheduledApprovalTTL,
		LoadedTools:        initialLoadedTools,
		LegacyEagerTools:   s.legacyEagerTools,
		Metadata: map[string]any{
			"timezone":        in.Schedule.Timezone,
			"unattended":      true,
			"schedule_id":     in.Schedule.ID,
			"schedule_run_id": in.ScheduleRunID,
		},
	}
	execRunCtx := attachment.WithAttachmentToolContext(ctx, attachment.AttachmentToolContext{
		UserID:         in.UserID,
		BotID:          in.Bot.ID,
		SupportsVision: model.SupportsVision,
	})
	var onSendMessage func(context.Context, agent.SendMessageBubbleInput) (agent.SendMessageBubbleOutput, error)
	if model.SupportsTools {
		onSendMessage = tracker.makeOnSendMessage(bgCtx, nil)
	}
	usageHook := s.makeUsageHook()
	executor := agent.NewTurnExecutor(s.router, s.registry, usageHook, s.middlewares...)
	result, runErr := executor.Execute(execRunCtx, agent.TurnRequest{
		ExecCtx:                    turnExecCtx,
		SystemPrefix:               asmOut.SystemPrefix,
		ReanchorReason:             asmOut.ReanchorReason,
		SystemDynamic:              asmOut.SystemDynamic,
		Messages:                   asmOut.Messages,
		MaxSteps:                   agent.DefaultMaxSteps,
		InitialLoadedTools:         initialLoadedTools,
		OverflowManager:            s.overflowMgr,
		ContextHardBudgetTokens:    asmOut.HardBudgetTokens,
		InitialToolWatermark:       asmOut.ToolOutputsClearedThrough,
		InitialToolClearMarks:      asmOut.ToolClearMarks,
		PrefixDiagCache:            s.prefixDiagCache,
		FoldToolOutputsV27:         s.makeToolOutputFolderV27(bgCtx, in.UserID, in.Bot.ID),
		PruneBrowserSnapshots:      s.makeBrowserSnapshotPruner(),
		OnActivateAttachmentTools:  s.makeActivateAttachmentToolsHook(turnExecCtx),
		OnMarkNativePDFUnsupported: s.makeMarkNativePDFUnsupportedHook(),
		SendMessageMode:            model.SupportsTools,
		OnSendMessage:              onSendMessage,
		OnUIBlocksChanged: func(_ context.Context, blocks []protocol.UIBlockDTO) {
			if anchor, aErr := tracker.ensureAnchor(bgCtx, protocol.MessageStatusStreaming); aErr == nil {
				_, _ = s.store.AppendMessageUIBlocks(bgCtx, in.UserID, in.Bot.ID, anchor.ID, blocks)
			}
		},
		OnLoadedToolsChanged: func(_ context.Context, loaded []string) {
			if asmOut.SegmentID != "" {
				tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if _, uErr := s.store.UpdateTopicSegmentToolState(tCtx, in.UserID, asmOut.SegmentID, loaded, nil); uErr != nil {
					slog.Warn("persist_topic_segment_loaded_tools_failed",
						"user_id", in.UserID,
						"bot_id", in.Bot.ID,
						"segment_id", asmOut.SegmentID,
						"err", uErr.Error(),
					)
				}
			}
		},
		OnToolOutputsCleared: func(_ context.Context, clearedThrough int64) {
			if asmOut.SegmentID != "" && clearedThrough > 0 {
				tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				wt := clearedThrough
				if _, uErr := s.store.UpdateTopicSegmentToolState(tCtx, in.UserID, asmOut.SegmentID, nil, &wt); uErr != nil {
					slog.Warn("persist_topic_segment_watermark_failed",
						"user_id", in.UserID,
						"bot_id", in.Bot.ID,
						"segment_id", asmOut.SegmentID,
						"cleared_through", clearedThrough,
						"err", uErr.Error(),
					)
				}
			}
		},
		OnToolClearMark: s.makeToolClearMarkRecorder(in.UserID, asmOut.SegmentID),
	})

	switch result.Status {
	case protocol.MessageStatusAwaitingApproval:
		anchorMsg, aErr := tracker.ensureAnchor(bgCtx, protocol.MessageStatusAwaitingApproval)
		if aErr != nil {
			return scheduler.ScheduledTurnResult{
				Status:       protocol.MessageStatusFailed,
				ErrorMessage: aErr.Error(),
			}, aErr
		}
		s.persistMessageToolSteps(in.UserID, in.Bot.ID, anchorMsg.ID, result.ToolSteps)
		return s.finalizeScheduledAwaitingApproval(bgCtx, runID, in.Bot, tracker, anchorMsg, result, releaseLock)

	case protocol.MessageStatusCompleted:
		if result.SuppressedNoOutput && tracker.totalBubbleCount() == 0 {
			// Silent monitoring check found nothing to report: zero messages persisted,
			// do NOT advance bot last_message_seq / preview / unread, and emit NO message event.
			_, _ = tracker.cleanupEmptyCarrier(bgCtx)
			releaseLock()
			return scheduler.ScheduledTurnResult{
				Status:             protocol.MessageStatusCompleted,
				SuppressedNoOutput: true,
			}, nil
		}

		finNow := s.now()
		if tracker.sendMessageMode {
			lastBubble, lErr := tracker.resolveLastBubbleForFinalize(bgCtx)
			if lErr != nil || lastBubble == nil {
				tracker.finalizeDanglingCarrier(bgCtx, nil)
				errOut := runErr
				if errOut == nil {
					errOut = agent.ErrNoVisibleReplyDelivered
				}
				return scheduler.ScheduledTurnResult{
					Status:       protocol.MessageStatusFailed,
					ErrorMessage: errOut.Error(),
				}, errOut
			}
			tracker.finalizeDanglingCarrier(bgCtx, lastBubble)
			lastBubble.Status = protocol.MessageStatusCompleted
			lastBubble.MemoryEvents = result.MemoryEvents
			lastBubble.ToolTraces = mergeToolTraces(lastBubble.ToolTraces, result.ToolTraces)
			if tracker.carrierMsg == nil {
				if len(lastBubble.UIBlocks) == 0 && len(result.UIBlocks) > 0 {
					lastBubble.UIBlocks = result.UIBlocks
				}
			}
			lastBubble.UpdatedAt = finNow
			if updated, uErr := s.store.UpdateMessage(bgCtx, *lastBubble); uErr == nil {
				*lastBubble = updated
			}
			s.persistMessageToolSteps(in.UserID, in.Bot.ID, lastBubble.ID, result.ToolSteps)
			preview := previewSnippet(lastBubble.Content)
			at := lastBubble.UpdatedAt
			_ = s.store.UpdateBotLastMessage(bgCtx, in.UserID, in.Bot.ID, lastBubble.Seq, &at, preview)

			notifyPreview := resolveTurnNotificationSummary(tracker.effectiveLastNotifSummary(result), result.NotificationSummary, lastBubble.Content)
			if notifyPreview == "" {
				notifyPreview = preview
			}
			releaseLock()
			return scheduler.ScheduledTurnResult{
				Status:             protocol.MessageStatusCompleted,
				AssistantMessageID: lastBubble.ID,
				Preview:            notifyPreview,
				SuppressedNoOutput: false,
			}, nil
		}

		// Non-FC downgrade (!SendMessageMode): lazily create single completed assistant message.
		assistantMsg, cErr := tracker.createSingleMessage(bgCtx, result.Content, protocol.MessageStatusCompleted)
		if cErr != nil {
			return scheduler.ScheduledTurnResult{
				Status:       protocol.MessageStatusFailed,
				ErrorMessage: cErr.Error(),
			}, cErr
		}
		assistantMsg.Content = result.Content
		assistantMsg.Status = protocol.MessageStatusCompleted
		assistantMsg.MemoryEvents = result.MemoryEvents
		assistantMsg.ToolTraces = result.ToolTraces
		assistantMsg.UIBlocks = result.UIBlocks
		assistantMsg.TokenCount = store.EstimateTokens(result.Content)
		assistantMsg.UpdatedAt = finNow

		var (
			dto     protocol.MessageDTO
			seq     int64
			preview string
		)
		err = s.store.InTx(bgCtx, func(ctx context.Context, tx store.Store) error {
			updated, txErr := tx.UpdateMessage(ctx, assistantMsg)
			if txErr != nil {
				return txErr
			}
			assistantMsg = updated
			preview = previewSnippet(assistantMsg.Content)
			at := assistantMsg.UpdatedAt
			if txErr = tx.UpdateBotLastMessage(ctx, in.UserID, in.Bot.ID, assistantMsg.Seq, &at, preview); txErr != nil {
				return txErr
			}
			dto = s.enrichMessageDTOWithStore(ctx, tx, assistantMsg)
			raw, _ := json.Marshal(dto)
			seq, txErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     in.UserID,
				EntityType: protocol.SyncEntityMessage,
				EntityID:   assistantMsg.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    raw,
			})
			return txErr
		})
		if err != nil {
			return scheduler.ScheduledTurnResult{
				Status:       protocol.MessageStatusFailed,
				ErrorMessage: err.Error(),
			}, err
		}
		s.persistMessageToolSteps(in.UserID, in.Bot.ID, assistantMsg.ID, result.ToolSteps)

		releaseLock()
		_ = realtime.PublishUserEvent(bgCtx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventMessageCreated,
			UserID:    in.UserID,
			ChangeSeq: seq,
			Data: protocol.MessageCreatedEventData{
				BotID:   in.Bot.ID,
				Message: dto,
			},
		})
		notifyPreview := resolveTurnNotificationSummary("", result.NotificationSummary, assistantMsg.Content)
		if notifyPreview == "" {
			notifyPreview = preview
		}
		return scheduler.ScheduledTurnResult{
			Status:             protocol.MessageStatusCompleted,
			AssistantMessageID: assistantMsg.ID,
			Preview:            notifyPreview,
		}, nil

	default:
		// Remove unused empty carrier so retries don't clutter the user's timeline; preserve any delivered bubbles.
		_, _ = tracker.cleanupEmptyCarrier(bgCtx)
		if runErr == nil {
			runErr = errors.New("scheduled turn execution failed")
		}
		return scheduler.ScheduledTurnResult{
			Status:       protocol.MessageStatusFailed,
			ErrorMessage: runErr.Error(),
		}, runErr
	}
}

func (s *Service) finalizeScheduledAwaitingApproval(
	ctx context.Context,
	runID string,
	bot store.Bot,
	tracker *turnBubbleTracker,
	assistantMsg store.Message,
	result agent.TurnResult,
	releaseLock func(),
) (scheduler.ScheduledTurnResult, error) {
	cleanupOnErr := func() {
		if assistantMsg.IsCarrier && strings.TrimSpace(assistantMsg.Content) == "" {
			_ = s.store.DeleteMessage(ctx, bot.UserID, bot.ID, assistantMsg.ID)
		}
	}
	pending := result.PendingApproval
	if pending == nil {
		cleanupOnErr()
		err := errors.New("missing pending approval snapshot")
		return scheduler.ScheduledTurnResult{Status: protocol.MessageStatusFailed, ErrorMessage: err.Error()}, err
	}

	argsPlain := string(pending.ToolCall.Arguments)
	if strings.TrimSpace(argsPlain) == "" {
		argsPlain = "{}"
	}
	argsEnc, err := config.EncryptSecret(s.secretKey, argsPlain)
	if err != nil {
		cleanupOnErr()
		return scheduler.ScheduledTurnResult{Status: protocol.MessageStatusFailed, ErrorMessage: err.Error()}, err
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

	contBytes, err := json.Marshal(approvalContinuation{
		Pending:                 *pending,
		MemoryEvents:            result.MemoryEvents,
		ToolTraces:              result.ToolTraces,
		UIBlocks:                result.UIBlocks,
		SentBubbleCount:         sentBubbleCount,
		LastBubbleMessageID:     lastBubbleID,
		LastNotificationSummary: lastNotifSummary,
		SendMessageMode:         sendMessageMode,
		AnchorIsCarrier:         assistantMsg.IsCarrier,
		PersistedToolTraceCount: len(result.ToolTraces),
		PersistedUIBlockCount:   len(result.UIBlocks),
	})
	if err != nil {
		cleanupOnErr()
		return scheduler.ScheduledTurnResult{Status: protocol.MessageStatusFailed, ErrorMessage: err.Error()}, err
	}
	contEnc, err := config.EncryptSecret(s.secretKey, string(contBytes))
	if err != nil {
		cleanupOnErr()
		return scheduler.ScheduledTurnResult{Status: protocol.MessageStatusFailed, ErrorMessage: err.Error()}, err
	}

	now := s.now()
	runIDCopy := runID
	risk := pending.RiskLevel
	if risk == "" {
		risk = protocol.ToolApprovalRiskWrite
	}

	var (
		savedApproval store.ToolApproval
		approvalDTO   protocol.ToolApprovalDTO
		msgDTO        protocol.MessageDTO
		msgSeq        int64
		appSeq        int64
		preview       string
	)
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var txErr error
		savedApproval, txErr = tx.CreateToolApproval(ctx, store.ToolApproval{
			ID:                   uuid.NewString(),
			OperationID:          uuid.NewString(),
			UserID:               bot.UserID,
			BotID:                bot.ID,
			MessageID:            assistantMsg.ID,
			RunID:                &runIDCopy,
			Source:               protocol.ToolApprovalSourceScheduled,
			SourceKey:            pending.SourceKey,
			ServiceLabel:         pending.ServiceLabel,
			ToolCallID:           pending.ToolCall.ID,
			ToolName:             pending.ToolCall.Name,
			HumanTitle:           pending.HumanTitle,
			HumanFields:          pending.HumanFields,
			RiskLevel:            risk,
			ArgumentsEnc:         argsEnc,
			ContinuationStateEnc: contEnc,
			Status:               protocol.ToolApprovalPending,
			ExpiresAt:            now.Add(defaultScheduledApprovalTTL),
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
		assistantMsg.Status = protocol.MessageStatusAwaitingApproval
		assistantMsg.MemoryEvents = result.MemoryEvents
		assistantMsg.ToolTraces = mergeToolTraces(assistantMsg.ToolTraces, result.ToolTraces)
		if len(assistantMsg.UIBlocks) == 0 && len(result.UIBlocks) > 0 {
			assistantMsg.UIBlocks = result.UIBlocks
		}
		assistantMsg.UpdatedAt = now
		updatedMsg, txErr := tx.UpdateMessage(ctx, assistantMsg)
		if txErr != nil {
			return txErr
		}
		assistantMsg = updatedMsg

		preview = previewSnippet(assistantMsg.Content)
		if preview == "" {
			preview = fmt.Sprintf("[待确认] %s", pending.HumanTitle)
		}
		at := assistantMsg.UpdatedAt
		if txErr = tx.UpdateBotLastMessage(ctx, bot.UserID, bot.ID, assistantMsg.Seq, &at, preview); txErr != nil {
			return txErr
		}

		approvalDTO = savedApproval.ToDTO()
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

		rawApp, _ := json.Marshal(approvalDTO)
		appSeq, txErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     bot.UserID,
			EntityType: protocol.SyncEntityApproval,
			EntityID:   savedApproval.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    rawApp,
		})
		return txErr
	})
	if err != nil {
		cleanupOnErr()
		return scheduler.ScheduledTurnResult{Status: protocol.MessageStatusFailed, ErrorMessage: err.Error()}, err
	}

	releaseLock()

	if s.pushDispatcher != nil {
		s.pushDispatcher.NotifyApprovalRequired(bot.UserID, bot.ID, bot.Name, approvalDTO)
	}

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
		Event:     protocol.UserEventApprovalUpdated,
		UserID:    bot.UserID,
		ChangeSeq: appSeq,
		Data: protocol.ApprovalUpdatedEventData{
			BotID:     bot.ID,
			MessageID: assistantMsg.ID,
			Approval:  approvalDTO,
		},
	})

	approvalID := savedApproval.ID
	return scheduler.ScheduledTurnResult{
		Status:             protocol.MessageStatusAwaitingApproval,
		AssistantMessageID: assistantMsg.ID,
		ApprovalID:         &approvalID,
		Preview:            preview,
	}, nil
}

// ExecuteEmailAutomationTurn runs an unattended email-arrival trigger turn for a bot.
// It shares the bot's single-flight lock, bills all LLM calls under call_type="email_trigger",
// wraps external email data in a randomized <untrusted_email_content nonce="..."> boundary,
// blocks unattended automation mutations, and turns any write tool (e.g. email_send) into a
// persistent confirmation card.
func (s *Service) ExecuteEmailAutomationTurn(ctx context.Context, in email.EmailAutomationTurnInput) (email.EmailAutomationTurnResult, error) {
	model, err := s.resolveBotModel(ctx, in.Bot)
	if err != nil {
		return email.EmailAutomationTurnResult{
			Status:       protocol.MessageStatusFailed,
			ErrorMessage: err.Error(),
		}, err
	}

	runID := uuid.NewString()
	if err := s.acquireSingleFlight(ctx, in.Bot, runID); err != nil {
		return email.EmailAutomationTurnResult{
			Status:       protocol.MessageStatusFailed,
			ErrorMessage: err.Error(),
		}, err
	}

	bgCtx := context.Background()
	var releaseOnce sync.Once
	releaseLock := func() {
		releaseOnce.Do(func() {
			s.releaseSingleFlight(bgCtx, in.UserID, in.Bot.ID, runID)
		})
	}
	defer releaseLock()

	if err := s.store.UpdateBotActiveRun(ctx, in.UserID, in.Bot.ID, &runID); err != nil {
		return email.EmailAutomationTurnResult{
			Status:       protocol.MessageStatusFailed,
			ErrorMessage: err.Error(),
		}, err
	}

	userTZ := resolveResumeTimezone(bgCtx, s.store, in.UserID, "", "")
	tracker := newTurnBubbleTracker(s, turnBubbleTrackerConfig{
		UserID:          in.UserID,
		BotID:           in.Bot.ID,
		RunID:           runID,
		SentTimezone:    userTZ,
		IsScheduled:     true,
		SendMessageMode: model.SupportsTools,
	})

	renewCtx, cancelRenew := context.WithCancel(ctx)
	defer cancelRenew()
	if s.cache != nil {
		go func() {
			ticker := time.NewTicker(runLockRenewInterval)
			defer ticker.Stop()
			for {
				select {
				case <-renewCtx.Done():
					return
				case <-ticker.C:
					_, _ = s.cache.RenewBotRunLock(bgCtx, in.Bot.ID, runID, runLockTTL)
				}
			}
		}()
	}

	capabilityOverview := ""
	if !s.legacyEagerTools && model.SupportsTools && s.registry != nil {
		preCatalog := s.registry.BuildCatalog(ctx, agent.ExecutionContext{
			UserID:        in.UserID,
			BotID:         in.Bot.ID,
			Model:         model,
			IsScheduled:   true,
			Unattended:    true,
			UsageCallType: protocol.CallTypeEmailTrigger,
		})
		capabilityOverview = preCatalog.RenderCapabilityOverview()
	}

	var emailContentBuilder strings.Builder
	fmt.Fprintf(&emailContentBuilder, "From: %s\n", email.NeutralizeUntrustedEmailTags(in.Email.From))
	if len(in.Email.To) > 0 {
		fmt.Fprintf(&emailContentBuilder, "To: %s\n", email.NeutralizeUntrustedEmailTags(strings.Join(in.Email.To, ", ")))
	}
	fmt.Fprintf(&emailContentBuilder, "Subject: %s\n", email.NeutralizeUntrustedEmailTags(in.Email.Subject))
	if in.Email.Date != nil && !in.Email.Date.IsZero() {
		fmt.Fprintf(&emailContentBuilder, "Date: %s\n", in.Email.Date.UTC().Format(time.RFC3339))
	}
	if strings.TrimSpace(in.Email.MessageID) != "" {
		fmt.Fprintf(&emailContentBuilder, "Message-ID: %s\n", email.NeutralizeUntrustedEmailTags(in.Email.MessageID))
	}
	bodyText := strings.TrimSpace(in.Email.FreshBody)
	if bodyText == "" {
		bodyText = strings.TrimSpace(in.Email.BodyText)
	}
	emailContentBuilder.WriteString("\n")
	emailContentBuilder.WriteString(bodyText)
	wrappedEmail := email.WrapUntrustedEmailContent(emailContentBuilder.String())

	var emailSkillsBlock string
	var emailActiveSkillCount int
	if s.skillsProv != nil {
		if sb, cnt, sErr := s.skillsProv.ResolveSkillsBlockForTurn(ctx, in.UserID, in.Bot.ID, in.Automation.Instruction); sErr != nil {
			slog.Warn("resolve_skills_block_failed", "user_id", in.UserID, "bot_id", in.Bot.ID, "err", sErr)
		} else {
			emailSkillsBlock = sb
			emailActiveSkillCount = cnt
		}
	}

	asmOut, err := s.assembler.AssembleEmailTrigger(ctx, chatctx.AssembleEmailTriggerInput{
		UserID:             in.UserID,
		Bot:                in.Bot,
		Model:              model,
		Title:              in.Automation.Title,
		Instruction:        in.Automation.Instruction,
		AccountEmail:       in.AccountEmail,
		Folder:             in.Automation.Folder,
		UID:                in.Email.UID,
		MessageID:          in.Email.MessageID,
		WrappedEmail:       wrappedEmail,
		CapabilityOverview: capabilityOverview,
		SkillsBlock:        emailSkillsBlock,
		SilentIfNoChange:   in.Automation.SilentIfNoChange,
		Now:                s.now(),
	})
	if err != nil {
		return email.EmailAutomationTurnResult{
			Status:       protocol.MessageStatusFailed,
			ErrorMessage: err.Error(),
		}, err
	}
	if asmOut.SegmentID != "" {
		tracker.setTopicSegmentID(asmOut.SegmentID)
	}

	initialLoadedTools := append([]string(nil), asmOut.LoadedTools...)
	if emailActiveSkillCount > 0 && model.SupportsTools {
		var added bool
		initialLoadedTools, added = agent.AppendMonotonicLoadedTools(initialLoadedTools, agent.BuiltinSkillReadToolIDs()...)
		if added && asmOut.SegmentID != "" {
			tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = s.store.UpdateTopicSegmentToolState(tCtx, in.UserID, asmOut.SegmentID, initialLoadedTools, nil)
			cancel()
		}
	}

	turnExecCtx := agent.ExecutionContext{
		UserID:             in.UserID,
		BotID:              in.Bot.ID,
		RunID:              runID,
		SegmentID:          asmOut.SegmentID,
		CurrentUserMessage: in.Automation.Instruction,
		AssistantMessageID: "",
		Timezone:           resolveResumeTimezone(bgCtx, s.store, in.UserID, asmOut.ActiveTimezone, userTZ),
		Model:              model,
		IsScheduled:        true,
		Unattended:         true,
		UsageCallType:      protocol.CallTypeEmailTrigger,
		SilentIfNoChange:   in.Automation.SilentIfNoChange,
		ApprovalTTL:        defaultScheduledApprovalTTL,
		LoadedTools:        initialLoadedTools,
		LegacyEagerTools:   s.legacyEagerTools,
		Metadata: map[string]any{
			"unattended":          true,
			"email_automation_id": in.Automation.ID,
			"automation_run_id":   in.AutomationRunID,
			"email_account_id":    in.Automation.AccountID,
			"email_uid":           in.Email.UID,
		},
	}
	execRunCtx := attachment.WithAttachmentToolContext(ctx, attachment.AttachmentToolContext{
		UserID:         in.UserID,
		BotID:          in.Bot.ID,
		SupportsVision: model.SupportsVision,
	})
	var onSendMessage func(context.Context, agent.SendMessageBubbleInput) (agent.SendMessageBubbleOutput, error)
	if model.SupportsTools {
		onSendMessage = tracker.makeOnSendMessage(bgCtx, nil)
	}
	usageHook := s.makeUsageHook()
	executor := agent.NewTurnExecutor(s.router, s.registry, usageHook, s.middlewares...)
	result, runErr := executor.Execute(execRunCtx, agent.TurnRequest{
		ExecCtx:                    turnExecCtx,
		SystemPrefix:               asmOut.SystemPrefix,
		ReanchorReason:             asmOut.ReanchorReason,
		SystemDynamic:              asmOut.SystemDynamic,
		Messages:                   asmOut.Messages,
		MaxSteps:                   agent.DefaultMaxSteps,
		InitialLoadedTools:         initialLoadedTools,
		OverflowManager:            s.overflowMgr,
		ContextHardBudgetTokens:    asmOut.HardBudgetTokens,
		InitialToolWatermark:       asmOut.ToolOutputsClearedThrough,
		InitialToolClearMarks:      asmOut.ToolClearMarks,
		PrefixDiagCache:            s.prefixDiagCache,
		FoldToolOutputsV27:         s.makeToolOutputFolderV27(bgCtx, in.UserID, in.Bot.ID),
		PruneBrowserSnapshots:      s.makeBrowserSnapshotPruner(),
		OnActivateAttachmentTools:  s.makeActivateAttachmentToolsHook(turnExecCtx),
		OnMarkNativePDFUnsupported: s.makeMarkNativePDFUnsupportedHook(),
		SendMessageMode:            model.SupportsTools,
		OnSendMessage:              onSendMessage,
		OnUIBlocksChanged: func(_ context.Context, blocks []protocol.UIBlockDTO) {
			if anchor, aErr := tracker.ensureAnchor(bgCtx, protocol.MessageStatusStreaming); aErr == nil {
				_, _ = s.store.AppendMessageUIBlocks(bgCtx, in.UserID, in.Bot.ID, anchor.ID, blocks)
			}
		},
		OnLoadedToolsChanged: func(_ context.Context, loaded []string) {
			if asmOut.SegmentID != "" {
				tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_, _ = s.store.UpdateTopicSegmentToolState(tCtx, in.UserID, asmOut.SegmentID, loaded, nil)
			}
		},
		OnToolOutputsCleared: func(_ context.Context, clearedThrough int64) {
			if asmOut.SegmentID != "" && clearedThrough > 0 {
				tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				wt := clearedThrough
				_, _ = s.store.UpdateTopicSegmentToolState(tCtx, in.UserID, asmOut.SegmentID, nil, &wt)
			}
		},
		OnToolClearMark: s.makeToolClearMarkRecorder(in.UserID, asmOut.SegmentID),
	})

	switch result.Status {
	case protocol.MessageStatusAwaitingApproval:
		anchorMsg, aErr := tracker.ensureAnchor(bgCtx, protocol.MessageStatusAwaitingApproval)
		if aErr != nil {
			return email.EmailAutomationTurnResult{
				Status:       protocol.MessageStatusFailed,
				ErrorMessage: aErr.Error(),
			}, aErr
		}
		s.persistMessageToolSteps(in.UserID, in.Bot.ID, anchorMsg.ID, result.ToolSteps)
		schedRes, sErr := s.finalizeScheduledAwaitingApproval(bgCtx, runID, in.Bot, tracker, anchorMsg, result, releaseLock)
		return email.EmailAutomationTurnResult{
			Status:             schedRes.Status,
			AssistantMessageID: schedRes.AssistantMessageID,
			ApprovalID:         schedRes.ApprovalID,
			Preview:            schedRes.Preview,
			ErrorMessage:       schedRes.ErrorMessage,
		}, sErr

	case protocol.MessageStatusCompleted:
		if result.SuppressedNoOutput && tracker.totalBubbleCount() == 0 {
			_, _ = tracker.cleanupEmptyCarrier(bgCtx)
			releaseLock()
			return email.EmailAutomationTurnResult{
				Status:             protocol.MessageStatusCompleted,
				SuppressedNoOutput: true,
			}, nil
		}

		finNow := s.now()
		if tracker.sendMessageMode {
			lastBubble, lErr := tracker.resolveLastBubbleForFinalize(bgCtx)
			if lErr != nil || lastBubble == nil {
				tracker.finalizeDanglingCarrier(bgCtx, nil)
				errOut := runErr
				if errOut == nil {
					errOut = agent.ErrNoVisibleReplyDelivered
				}
				return email.EmailAutomationTurnResult{
					Status:       protocol.MessageStatusFailed,
					ErrorMessage: errOut.Error(),
				}, errOut
			}
			tracker.finalizeDanglingCarrier(bgCtx, lastBubble)
			lastBubble.Status = protocol.MessageStatusCompleted
			lastBubble.MemoryEvents = result.MemoryEvents
			lastBubble.ToolTraces = mergeToolTraces(lastBubble.ToolTraces, result.ToolTraces)
			if tracker.carrierMsg == nil {
				if len(lastBubble.UIBlocks) == 0 && len(result.UIBlocks) > 0 {
					lastBubble.UIBlocks = result.UIBlocks
				}
			}
			lastBubble.UpdatedAt = finNow
			if updated, uErr := s.store.UpdateMessage(bgCtx, *lastBubble); uErr == nil {
				*lastBubble = updated
			}
			s.persistMessageToolSteps(in.UserID, in.Bot.ID, lastBubble.ID, result.ToolSteps)
			preview := previewSnippet(lastBubble.Content)
			at := lastBubble.UpdatedAt
			_ = s.store.UpdateBotLastMessage(bgCtx, in.UserID, in.Bot.ID, lastBubble.Seq, &at, preview)

			notifyPreview := resolveTurnNotificationSummary(tracker.effectiveLastNotifSummary(result), result.NotificationSummary, lastBubble.Content)
			if notifyPreview == "" {
				notifyPreview = preview
			}
			releaseLock()
			return email.EmailAutomationTurnResult{
				Status:             protocol.MessageStatusCompleted,
				AssistantMessageID: lastBubble.ID,
				Preview:            notifyPreview,
				SuppressedNoOutput: false,
			}, nil
		}

		assistantMsg, cErr := tracker.createSingleMessage(bgCtx, result.Content, protocol.MessageStatusCompleted)
		if cErr != nil {
			return email.EmailAutomationTurnResult{
				Status:       protocol.MessageStatusFailed,
				ErrorMessage: cErr.Error(),
			}, cErr
		}
		assistantMsg.Content = result.Content
		assistantMsg.Status = protocol.MessageStatusCompleted
		assistantMsg.MemoryEvents = result.MemoryEvents
		assistantMsg.ToolTraces = result.ToolTraces
		assistantMsg.UIBlocks = result.UIBlocks
		assistantMsg.TokenCount = store.EstimateTokens(result.Content)
		assistantMsg.UpdatedAt = finNow

		var (
			dto     protocol.MessageDTO
			seq     int64
			preview string
		)
		err = s.store.InTx(bgCtx, func(ctx context.Context, tx store.Store) error {
			updated, txErr := tx.UpdateMessage(ctx, assistantMsg)
			if txErr != nil {
				return txErr
			}
			assistantMsg = updated
			preview = previewSnippet(assistantMsg.Content)
			at := assistantMsg.UpdatedAt
			if txErr = tx.UpdateBotLastMessage(ctx, in.UserID, in.Bot.ID, assistantMsg.Seq, &at, preview); txErr != nil {
				return txErr
			}
			dto = s.enrichMessageDTOWithStore(ctx, tx, assistantMsg)
			raw, _ := json.Marshal(dto)
			seq, txErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     in.UserID,
				EntityType: protocol.SyncEntityMessage,
				EntityID:   assistantMsg.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    raw,
			})
			return txErr
		})
		if err != nil {
			return email.EmailAutomationTurnResult{
				Status:       protocol.MessageStatusFailed,
				ErrorMessage: err.Error(),
			}, err
		}
		s.persistMessageToolSteps(in.UserID, in.Bot.ID, assistantMsg.ID, result.ToolSteps)

		releaseLock()
		_ = realtime.PublishUserEvent(bgCtx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventMessageCreated,
			UserID:    in.UserID,
			ChangeSeq: seq,
			Data: protocol.MessageCreatedEventData{
				BotID:   in.Bot.ID,
				Message: dto,
			},
		})
		notifyPreview := resolveTurnNotificationSummary("", result.NotificationSummary, assistantMsg.Content)
		if notifyPreview == "" {
			notifyPreview = preview
		}
		return email.EmailAutomationTurnResult{
			Status:             protocol.MessageStatusCompleted,
			AssistantMessageID: assistantMsg.ID,
			Preview:            notifyPreview,
		}, nil

	default:
		_, _ = tracker.cleanupEmptyCarrier(bgCtx)
		if runErr == nil {
			runErr = errors.New("email automation turn execution failed")
		}
		return email.EmailAutomationTurnResult{
			Status:       protocol.MessageStatusFailed,
			ErrorMessage: runErr.Error(),
		}, runErr
	}
}
