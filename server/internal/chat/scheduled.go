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

	now := s.now()
	var assistantMsg store.Message
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var txErr error
		assistantMsg, txErr = tx.CreateMessage(ctx, store.Message{
			ID:        uuid.NewString(),
			BotID:     in.Bot.ID,
			UserID:    in.UserID,
			Role:      protocol.MessageRoleAssistant,
			Content:   "",
			Status:    protocol.MessageStatusStreaming,
			CreatedAt: now,
			UpdatedAt: now,
		})
		if txErr != nil {
			return txErr
		}
		return tx.UpdateBotActiveRun(ctx, in.UserID, in.Bot.ID, &runID)
	})
	if err != nil {
		return scheduler.ScheduledTurnResult{
			Status:       protocol.MessageStatusFailed,
			ErrorMessage: err.Error(),
		}, err
	}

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

	asmOut, err := s.assembler.AssembleScheduled(ctx, chatctx.AssembleScheduledInput{
		UserID:             in.UserID,
		Bot:                in.Bot,
		Model:              model,
		Title:              in.Schedule.Title,
		Instruction:        in.Schedule.Instruction,
		Timezone:           in.Schedule.Timezone,
		ScheduledFor:       in.ScheduledFor,
		CapabilityOverview: capabilityOverview,
		SilentIfNoChange:   in.Schedule.SilentIfNoChange,
		Now:                s.now(),
	})
	if err != nil {
		_ = s.store.DeleteMessage(bgCtx, in.UserID, in.Bot.ID, assistantMsg.ID)
		return scheduler.ScheduledTurnResult{
			Status:       protocol.MessageStatusFailed,
			ErrorMessage: err.Error(),
		}, err
	}
	if asmOut.SegmentID != "" {
		segID := asmOut.SegmentID
		assistantMsg.TopicSegmentID = &segID
	}

	turnExecCtx := agent.ExecutionContext{
		UserID:             in.UserID,
		BotID:              in.Bot.ID,
		RunID:              runID,
		SegmentID:          asmOut.SegmentID,
		AssistantMessageID: assistantMsg.ID,
		Timezone:           resolveResumeTimezone(bgCtx, s.store, in.UserID, asmOut.ActiveTimezone, in.Schedule.Timezone),
		Model:              model,
		IsScheduled:        true,
		Unattended:         true,
		SilentIfNoChange:   in.Schedule.SilentIfNoChange,
		ApprovalTTL:        defaultScheduledApprovalTTL,
		LoadedTools:        asmOut.LoadedTools,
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
	usageHook := s.makeUsageHook()
	executor := agent.NewTurnExecutor(s.router, s.registry, usageHook, s.middlewares...)
	result, runErr := executor.Execute(execRunCtx, agent.TurnRequest{
		ExecCtx:                    turnExecCtx,
		SystemPrefix:               asmOut.SystemPrefix,
		SystemDynamic:              asmOut.SystemDynamic,
		Messages:                   asmOut.Messages,
		MaxSteps:                   agent.DefaultMaxSteps,
		InitialLoadedTools:         asmOut.LoadedTools,
		OverflowManager:            s.overflowMgr,
		ContextHardBudgetTokens:    asmOut.HardBudgetTokens,
		InitialToolWatermark:       asmOut.ToolOutputsClearedThrough,
		InitialToolClearMarks:      asmOut.ToolClearMarks,
		PrefixDiagCache:            s.prefixDiagCache,
		FoldToolOutputsV27:         s.makeToolOutputFolderV27(bgCtx, in.UserID, in.Bot.ID),
		OnActivateAttachmentTools:  s.makeActivateAttachmentToolsHook(turnExecCtx),
		OnMarkNativePDFUnsupported: s.makeMarkNativePDFUnsupportedHook(),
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
		s.persistMessageToolSteps(in.UserID, in.Bot.ID, assistantMsg.ID, result.ToolSteps)
		return s.finalizeScheduledAwaitingApproval(bgCtx, runID, in.Bot, assistantMsg, result, releaseLock)

	case protocol.MessageStatusCompleted:
		if result.SuppressedNoOutput {
			// Silent monitoring check found nothing to report: delete placeholder message,
			// do NOT advance bot last_message_seq / preview / unread, and emit NO message event.
			_ = s.store.DeleteMessage(bgCtx, in.UserID, in.Bot.ID, assistantMsg.ID)
			releaseLock()
			return scheduler.ScheduledTurnResult{
				Status:             protocol.MessageStatusCompleted,
				SuppressedNoOutput: true,
			}, nil
		}

		finNow := s.now()
		assistantMsg.Content = result.Content
		assistantMsg.Status = protocol.MessageStatusCompleted
		assistantMsg.MemoryEvents = result.MemoryEvents
		assistantMsg.ToolTraces = result.ToolTraces
		assistantMsg.Citations = result.Citations
		assistantMsg.UIBlocks = result.UIBlocks
		assistantMsg.TodoItems = result.TodoItems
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
			_ = s.store.DeleteMessage(bgCtx, in.UserID, in.Bot.ID, assistantMsg.ID)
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
		notifyPreview := strings.TrimSpace(result.NotificationSummary)
		if notifyPreview == "" {
			notifyPreview = preview
		}
		return scheduler.ScheduledTurnResult{
			Status:             protocol.MessageStatusCompleted,
			AssistantMessageID: assistantMsg.ID,
			Preview:            notifyPreview,
		}, nil

	default:
		// Remove empty failed placeholder so retries don't clutter the user's timeline.
		_ = s.store.DeleteMessage(bgCtx, in.UserID, in.Bot.ID, assistantMsg.ID)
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
	assistantMsg store.Message,
	result agent.TurnResult,
	releaseLock func(),
) (scheduler.ScheduledTurnResult, error) {
	pending := result.PendingApproval
	if pending == nil {
		_ = s.store.DeleteMessage(ctx, bot.UserID, bot.ID, assistantMsg.ID)
		err := errors.New("missing pending approval snapshot")
		return scheduler.ScheduledTurnResult{Status: protocol.MessageStatusFailed, ErrorMessage: err.Error()}, err
	}

	argsPlain := string(pending.ToolCall.Arguments)
	if strings.TrimSpace(argsPlain) == "" {
		argsPlain = "{}"
	}
	argsEnc, err := config.EncryptSecret(s.secretKey, argsPlain)
	if err != nil {
		_ = s.store.DeleteMessage(ctx, bot.UserID, bot.ID, assistantMsg.ID)
		return scheduler.ScheduledTurnResult{Status: protocol.MessageStatusFailed, ErrorMessage: err.Error()}, err
	}

	contBytes, err := json.Marshal(approvalContinuation{
		Pending:      *pending,
		MemoryEvents: result.MemoryEvents,
		ToolTraces:   result.ToolTraces,
		Citations:    result.Citations,
	})
	if err != nil {
		_ = s.store.DeleteMessage(ctx, bot.UserID, bot.ID, assistantMsg.ID)
		return scheduler.ScheduledTurnResult{Status: protocol.MessageStatusFailed, ErrorMessage: err.Error()}, err
	}
	contEnc, err := config.EncryptSecret(s.secretKey, string(contBytes))
	if err != nil {
		_ = s.store.DeleteMessage(ctx, bot.UserID, bot.ID, assistantMsg.ID)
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

		assistantMsg.Content = result.Content
		assistantMsg.Status = protocol.MessageStatusAwaitingApproval
		assistantMsg.MemoryEvents = result.MemoryEvents
		assistantMsg.ToolTraces = result.ToolTraces
		assistantMsg.Citations = result.Citations
		assistantMsg.UIBlocks = result.UIBlocks
		assistantMsg.TodoItems = result.TodoItems
		assistantMsg.TokenCount = store.EstimateTokens(result.Content)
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
		_ = s.store.DeleteMessage(ctx, bot.UserID, bot.ID, assistantMsg.ID)
		return scheduler.ScheduledTurnResult{Status: protocol.MessageStatusFailed, ErrorMessage: err.Error()}, err
	}

	releaseLock()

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
