package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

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
	defaultChatApprovalTTL       = 15 * time.Minute
	defaultScheduledApprovalTTL  = 2 * time.Hour
	staleExecutingApprovalAge    = 5 * time.Minute
	staleExecutingApprovalErrMsg = "执行超时或服务中断，请先核对目标服务状态后再决定是否重试"
	maxApprovalErrorRunes        = 512
)

// ApprovedToolExecutor executes an external write tool after DB CAS approval succeeds.
type ApprovedToolExecutor interface {
	ExecuteApprovedTool(
		ctx context.Context,
		userID string,
		botID string,
		sourceKey string,
		toolName string,
		rawArgs json.RawMessage,
		operationID string,
	) (llmContent string, humanResultSummary string, isError bool, err error)
}

func sanitizeApprovalText(raw string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	prevSpace := false
	for _, r := range trimmed {
		if r == '\r' || r == '\n' || r == '\t' || r == ' ' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	cleaned := strings.TrimSpace(b.String())
	if maxRunes <= 0 {
		return cleaned
	}
	runes := []rune(cleaned)
	if len(runes) <= maxRunes {
		return cleaned
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

type approvalContinuation struct {
	Pending                 agent.PendingApproval     `json:"pending"`
	RecallMeta              *protocol.RecallMetaDTO   `json:"recall_meta,omitempty"`
	MemoryEvents            []protocol.MemoryEventDTO `json:"memory_events,omitempty"`
	ToolTraces              []protocol.ToolTraceDTO   `json:"tool_traces,omitempty"`
	Citations               []protocol.CitationDTO    `json:"citations,omitempty"`
	UIBlocks                []protocol.UIBlockDTO     `json:"ui_blocks,omitempty"`
	TodoItems               []protocol.TodoItemDTO    `json:"todo_items,omitempty"`
	UserMessageID           string                    `json:"user_message_id,omitempty"`
	TopicSwitched           bool                      `json:"topic_switched,omitempty"`
	ClientInstanceID        string                    `json:"client_instance_id,omitempty"`
	RequestLocale           string                    `json:"request_locale,omitempty"`
	SentBubbleCount         int                       `json:"sent_bubble_count,omitempty"`
	LastBubbleMessageID     string                    `json:"last_bubble_message_id,omitempty"`
	LastNotificationSummary string                    `json:"last_notification_summary,omitempty"`
	SendMessageMode         bool                      `json:"send_message_mode,omitempty"`
	AnchorIsCarrier         bool                      `json:"anchor_is_carrier,omitempty"`
	PersistedToolTraceCount int                       `json:"persisted_tool_trace_count,omitempty"`
	PersistedCitationCount  int                       `json:"persisted_citation_count,omitempty"`
	PersistedUIBlockCount   int                       `json:"persisted_ui_block_count,omitempty"`
	PersistedTodoItemCount  int                       `json:"persisted_todo_item_count,omitempty"`
}

// ApproveOptions configures audit metadata, PM-6 same-tool remember-for-turn scope, and resume control.
type ApproveOptions struct {
	RememberForTurnScope string
	DecidedVia           string // "button" | "verbal"
	DecidedByMessageID   string
	SuppressResume       bool
}

// CancelOptions configures audit metadata and cancel_reason when canceling a pending approval card.
type CancelOptions struct {
	DecidedVia         string // "button" | "verbal"
	DecidedByMessageID string
	CancelReason       string // "user_canceled" | "superseded_by_verbal_edit"
	SuppressResume     bool
}

func (s *Service) SetSecretKey(secretKey string) {
	s.secretKey = secretKey
}

func (s *Service) RegisterToolProvider(p agent.ToolProvider) {
	if s.registry != nil && p != nil {
		s.registry.Register(p)
	}
}

func (s *Service) SetApprovedToolExecutor(exec ApprovedToolExecutor) {
	s.approvedToolExec = exec
}

func (s *Service) finalizeAwaitingApproval(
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
	source protocol.ToolApprovalSource,
	ttl time.Duration,
	clientInstanceID string,
	releaseLock func(protocol.MessageStatus, bool),
	publishEvent func(protocol.SSEEventType, any),
) {
	pending := result.PendingApproval
	if pending == nil {
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, errors.New("missing pending approval snapshot"), nil, releaseLock, publishEvent)
		return
	}
	if source == "" {
		source = protocol.ToolApprovalSourceChat
	}
	if ttl <= 0 {
		if source == protocol.ToolApprovalSourceScheduled {
			ttl = defaultScheduledApprovalTTL
		} else {
			ttl = defaultChatApprovalTTL
		}
	}

	argsPlain := string(pending.ToolCall.Arguments)
	if strings.TrimSpace(argsPlain) == "" {
		argsPlain = "{}"
	}
	argsEnc, err := config.EncryptSecret(s.secretKey, argsPlain)
	if err != nil {
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, fmt.Errorf("encrypt approval arguments: %w", err), nil, releaseLock, publishEvent)
		return
	}

	effectiveInstanceID := strings.TrimSpace(pending.ClientInstanceID)
	if effectiveInstanceID == "" {
		effectiveInstanceID = strings.TrimSpace(clientInstanceID)
	}
	execTarget := strings.TrimSpace(pending.ExecutionTarget)
	if execTarget == "" {
		if strings.HasPrefix(pending.SourceKey, "client:") {
			execTarget = "client"
		} else {
			execTarget = "server"
		}
	}

	approvalUIMeta := make(map[string]any, len(pending.UIMeta)+1)
	for k, v := range pending.UIMeta {
		approvalUIMeta[k] = v
	}
	if execTarget == "client" && effectiveInstanceID != "" && s.clientToolsHub != nil {
		if rec, pErr := s.clientToolsHub.GetPresence(ctx, bot.UserID, effectiveInstanceID); pErr == nil && rec != nil {
			if devName := strings.TrimSpace(rec.EffectiveDeviceNameForLocale(httpx.LocaleFromContext(ctx))); devName != "" {
				approvalUIMeta["target_device_name"] = devName
			}
		}
	}
	if len(approvalUIMeta) == 0 {
		approvalUIMeta = nil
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
		RecallMeta:              recallMeta,
		MemoryEvents:            allMemEvents,
		ToolTraces:              result.ToolTraces,
		UIBlocks:                result.UIBlocks,
		TodoItems:               result.TodoItems,
		UserMessageID:           userMsgID,
		TopicSwitched:           topicSwitched,
		ClientInstanceID:        effectiveInstanceID,
		RequestLocale:           httpx.LocaleFromContext(ctx),
		SentBubbleCount:         sentBubbleCount,
		LastBubbleMessageID:     lastBubbleID,
		LastNotificationSummary: lastNotifSummary,
		SendMessageMode:         sendMessageMode,
		AnchorIsCarrier:         assistantMsg.IsCarrier,
		PersistedToolTraceCount: len(result.ToolTraces),
		PersistedUIBlockCount:   len(result.UIBlocks),
		PersistedTodoItemCount:  len(result.TodoItems),
	})
	if err != nil {
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, fmt.Errorf("marshal approval continuation: %w", err), nil, releaseLock, publishEvent)
		return
	}
	contEnc, err := config.EncryptSecret(s.secretKey, string(contBytes))
	if err != nil {
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, fmt.Errorf("encrypt approval continuation: %w", err), nil, releaseLock, publishEvent)
		return
	}

	now := s.now()
	runIDCopy := rs.runID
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
			Source:               source,
			SourceKey:            pending.SourceKey,
			ServiceLabel:         pending.ServiceLabel,
			ExecutionTarget:      execTarget,
			ClientInstanceID:     effectiveInstanceID,
			ToolCallID:           pending.ToolCall.ID,
			ToolName:             pending.ToolCall.Name,
			HumanTitle:           pending.HumanTitle,
			HumanFields:          pending.HumanFields,
			RiskLevel:            risk,
			DiffPreview:          pending.DiffPreview,
			RevealPath:           pending.RevealPath,
			UIMeta:               approvalUIMeta,
			ArgumentsEnc:         argsEnc,
			ContinuationStateEnc: contEnc,
			Status:               protocol.ToolApprovalPending,
			ExpiresAt:            now.Add(ttl),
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
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, err, nil, releaseLock, publishEvent)
		return
	}

	// Release Bot single-flight lock FIRST so the user can immediately send new messages
	// or click approve without colliding with this paused turn!
	releaseLock(protocol.MessageStatusAwaitingApproval, false)

	expAt := approvalDTO.ExpiresAt
	s.pushDispatcher.NotifyApprovalRequired(bot.UserID, bot.ID, bot.Name, approvalDTO)
	publishEvent(protocol.SSEEventApprovalRequired, protocol.SSEApprovalRequiredPayload{
		ApprovalID: approvalDTO.ID,
		CallID:     approvalDTO.ToolCallID,
		ToolName:   approvalDTO.ToolName,
		Action:     approvalDTO.HumanTitle,
		RiskLevel:  string(approvalDTO.RiskLevel),
		ExpiresAt:  &expAt,
		MessageID:  assistantMsg.ID,
		Approval:   &approvalDTO,
	})
	rs.markFinished(protocol.MessageStatusAwaitingApproval, false)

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
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventRunFinished,
		UserID:    bot.UserID,
		ChangeSeq: appSeq,
		Data: protocol.RunFinishedEventData{
			BotID:              bot.ID,
			RunID:              rs.runID,
			AssistantMessageID: assistantMsg.ID,
			Status:             protocol.MessageStatusAwaitingApproval,
			Reason:             protocol.RunFinishedReasonCompleted,
			Preview:            preview,
		},
	})
}

// ApproveToolApproval atomically claims a pending write-tool approval card via DB CAS,
// executes the external write without blocking on any active chat stream (PM rule a),
// and resumes the assistant reply ONLY when the card belongs to the latest turn and the bot is idle (PM rule b).
func (s *Service) ApproveToolApproval(ctx context.Context, userID, sessionID, approvalID string) (protocol.ApprovalDecisionResponse, error) {
	return s.ApproveToolApprovalWithOptions(ctx, userID, sessionID, approvalID, ApproveOptions{
		DecidedVia: "button",
	})
}

// ApproveToolApprovalWithOptions extends ApproveToolApproval with V2.4-A audit metadata,
// PM-6 same_tool remember-for-turn scope (strictly L2_WRITE only), and verbal-approval resume suppression.
func (s *Service) ApproveToolApprovalWithOptions(ctx context.Context, userID, sessionID, approvalID string, opts ApproveOptions) (protocol.ApprovalDecisionResponse, error) {
	now := s.now()
	var sessPtr *string
	if strings.TrimSpace(sessionID) != "" {
		v := strings.TrimSpace(sessionID)
		sessPtr = &v
	}
	decidedVia := strings.TrimSpace(opts.DecidedVia)
	if decidedVia == "" {
		decidedVia = "button"
	}
	var decidedByMsgPtr *string
	if strings.TrimSpace(opts.DecidedByMessageID) != "" {
		v := strings.TrimSpace(opts.DecidedByMessageID)
		decidedByMsgPtr = &v
	}

	claimedRow, claimed, err := s.store.ClaimToolApprovalForExecutionWithAudit(ctx, userID, approvalID, store.ToolApprovalDecisionAudit{
		SessionID:          sessPtr,
		DecidedVia:         decidedVia,
		DecidedByMessageID: decidedByMsgPtr,
	}, now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ApprovalDecisionResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "approval not found")
		}
		return protocol.ApprovalDecisionResponse{}, err
	}
	if !claimed {
		dto := claimedRow.ToDTO()
		if claimedRow.Status == protocol.ToolApprovalExpired {
			s.broadcastApprovalUpdated(ctx, claimedRow)
			s.finalizeAwaitingMessageIfNoPending(ctx, userID, claimedRow.BotID, claimedRow.MessageID)
			return protocol.ApprovalDecisionResponse{}, httpx.NewErrorWithDetails(
				http.StatusConflict,
				protocol.ErrConflict,
				httpx.LocaleText(ctx, "该确认卡片已过期，未执行任何写入操作", "This approval card has expired; no write action was executed"),
				map[string]any{"approval": dto},
			)
		}
		return protocol.ApprovalDecisionResponse{}, httpx.NewErrorWithDetails(
			http.StatusConflict,
			protocol.ErrConflict,
			fmt.Sprintf(httpx.LocaleText(ctx, "该确认卡片已处于 %s 状态，无法重复执行", "This approval card is already in %s status and cannot be executed again"), claimedRow.Status),
			map[string]any{"approval": dto},
		)
	}

	execLocale := s.resolveApprovalLocale(ctx, claimedRow.ContinuationStateEnc)
	execLocaleCtx := httpx.WithLocale(context.Background(), execLocale)

	// Decrypt raw arguments BEFORE broadcasting executing so we can register the in-flight stop
	// handle first and eliminate the race window where StopToolApproval fires right after
	// executing is broadcast but before activeApprovals[id] is registered.
	rawArgsPlain, decErr := config.DecryptSecret(s.secretKey, claimedRow.ArgumentsEnc)
	var (
		llmOutput     string
		resultSummary string
		execIsErr     bool
		execErr       error
		clientRes     *agent.ToolExecutionResult
		execDurMs     int64
	)
	isClientApproval := claimedRow.ExecutionTarget == "client" || strings.HasPrefix(claimedRow.SourceKey, "client:")

	var (
		clientToolCtx context.Context
		clientCancel  context.CancelFunc
		inflight      *inFlightApproval
	)
	if decErr == nil && isClientApproval && s.clientApprovedExec != nil {
		clientTimeout := computeApprovedClientToolTimeout(claimedRow.ToolName, rawArgsPlain)
		clientToolCtx, clientCancel = context.WithTimeout(httpx.WithLocale(context.Background(), execLocale), clientTimeout)
		callID := strings.TrimSpace(claimedRow.ToolCallID)
		if callID == "" {
			callID = "appr_" + claimedRow.OperationID
		}
		inflight = &inFlightApproval{
			cancel:           clientCancel,
			userID:           userID,
			clientInstanceID: claimedRow.ClientInstanceID,
			callID:           callID,
		}
		s.activeApprovalsMu.Lock()
		s.activeApprovals[claimedRow.ID] = inflight
		s.activeApprovalsMu.Unlock()
		defer func() {
			s.activeApprovalsMu.Lock()
			if s.activeApprovals[claimedRow.ID] == inflight {
				delete(s.activeApprovals, claimedRow.ID)
			}
			s.activeApprovalsMu.Unlock()
			clientCancel()
		}()
	}

	// Detach post-claim execution & persistence from the inbound HTTP request context so a client
	// disconnect cannot interrupt external tool execution or leave the approval stuck in executing.
	broadcastCtx, cancelBroadcast := context.WithTimeout(context.Background(), 10*time.Second)
	s.broadcastApprovalUpdated(broadcastCtx, claimedRow)
	cancelBroadcast()

	// Execute external or client write WITHOUT acquiring or waiting on Bot single-flight lock (PM Rule a).
	execStart := time.Now()
	if decErr != nil {
		execIsErr = true
		execErr = fmt.Errorf("failed to decrypt approval arguments: %w", decErr)
		llmOutput = execErr.Error()
	} else if isClientApproval {
		if s.clientApprovedExec == nil {
			execIsErr = true
			execErr = errors.New("client tools executor is not configured")
			llmOutput = execErr.Error()
		} else if inflight != nil && (inflight.stopped.Load() || clientToolCtx.Err() != nil) {
			// Stopped right after executing was broadcast; skip WS dispatch completely.
			execIsErr = true
			execErr = context.Canceled
			llmOutput = httpx.LocaleText(execLocaleCtx, "已手动停止命令执行。", "Command execution stopped by user.")
			resultSummary = httpx.LocaleText(execLocaleCtx, "已手动停止", "Stopped by user")
		} else {
			onProgress := func(p protocol.WSToolProgressPayload) {
				if inflight.stopped.Load() {
					return
				}
				s.publishApprovalProgress(claimedRow, p)
			}
			res, cErr := s.clientApprovedExec.ExecuteApprovedClientTool(
				clientToolCtx,
				claimedRow,
				json.RawMessage(rawArgsPlain),
				onProgress,
			)

			s.activeApprovalsMu.Lock()
			if s.activeApprovals[claimedRow.ID] == inflight {
				delete(s.activeApprovals, claimedRow.ID)
			}
			s.activeApprovalsMu.Unlock()
			clientCancel()

			clientRes = &res
			llmOutput = res.Content
			resultSummary = res.Summary
			execIsErr = res.IsError
			execErr = cErr
			if res.DurationMs > 0 {
				execDurMs = res.DurationMs
			}
		}
	} else if isBuiltinWebTaintApprovedTool(claimedRow.SourceKey, claimedRow.ToolName) {
		if s.registry == nil {
			execIsErr = true
			execErr = errors.New("tool registry is not configured")
			llmOutput = execErr.Error()
		} else {
			toolCtx, cancel := context.WithTimeout(httpx.WithLocale(context.Background(), execLocale), agent.DefaultToolCallTimeout)
			callID := strings.TrimSpace(claimedRow.ToolCallID)
			if callID == "" {
				callID = "appr_" + claimedRow.OperationID
			}
			execTimezone := s.resolveApprovalTimezone(ctx, userID, claimedRow.ContinuationStateEnc)
			var execMeta map[string]any
			if execTimezone != "" {
				execMeta = map[string]any{"timezone": execTimezone}
			}
			_, execRes, rErr := s.registry.Execute(toolCtx, agent.ExecutionContext{
				UserID:   userID,
				BotID:    claimedRow.BotID,
				Timezone: execTimezone,
				Metadata: execMeta,
			}, llm.ToolCall{
				ID:        callID,
				Name:      claimedRow.ToolName,
				Arguments: json.RawMessage(rawArgsPlain),
			})
			cancel()
			llmOutput = execRes.Content
			resultSummary = execRes.Summary
			execIsErr = execRes.IsError
			execErr = rErr
		}
	} else if s.approvedToolExec == nil {
		execIsErr = true
		execErr = errors.New("external connector executor is not configured")
		llmOutput = execErr.Error()
	} else {
		toolCtx, cancel := context.WithTimeout(httpx.WithLocale(context.Background(), execLocale), agent.DefaultToolCallTimeout)
		llmOutput, resultSummary, execIsErr, execErr = s.approvedToolExec.ExecuteApprovedTool(
			toolCtx,
			userID,
			claimedRow.BotID,
			claimedRow.SourceKey,
			claimedRow.ToolName,
			json.RawMessage(rawArgsPlain),
			claimedRow.OperationID,
		)
		cancel()
	}
	if execDurMs <= 0 {
		execDurMs = time.Since(execStart).Milliseconds()
	}

	finalStatus := protocol.ToolApprovalSucceeded
	errMsg := ""
	if execErr != nil || execIsErr {
		finalStatus = protocol.ToolApprovalFailed
		if execErr != nil {
			errMsg = execErr.Error()
		} else {
			if clienttools.IsBrowserTool(claimedRow.ToolName) || approvalBrowserResultTagRe.MatchString(llmOutput) {
				errMsg = strings.TrimSpace(stripBrowserResultTags(resultSummary))
			}
			if errMsg == "" {
				errMsg = strings.TrimSpace(stripBrowserResultTags(llmOutput))
			}
			if errMsg == "" {
				errMsg = httpx.LocaleText(execLocaleCtx, "外部服务执行失败", "External service execution failed")
			}
		}
		errMsg = sanitizeApprovalText(errMsg, maxApprovalErrorRunes)
		if llmOutput == "" {
			llmOutput = errMsg
		}
	} else {
		resultSummary = sanitizeApprovalText(resultSummary, maxApprovalErrorRunes)
		if resultSummary == "" {
			resultSummary = fmt.Sprintf(httpx.LocaleText(execLocaleCtx, "已完成「%s」", "Completed \"%s\""), claimedRow.HumanTitle)
		}
	}

	postBaseCtx := context.Background()
	if httpx.HasLocaleInContext(ctx) {
		postBaseCtx = httpx.WithLocale(postBaseCtx, httpx.LocaleFromContext(ctx))
	}
	postCtx, cancelPost := context.WithTimeout(postBaseCtx, 15*time.Second)
	defer cancelPost()

	// V2.4-C: 30KB UTF-8 rune-safe 30/70 truncation + PG tool_overflow_blobs persistence
	// for large approved tool outputs (e.g. shell_exec returning >30K runes).
	if llmOutput != "" {
		if _, wouldTrunc, _ := agent.TruncateToolOutput3070(llmOutput, agent.DefaultMaxToolOutputRunes, ""); wouldTrunc {
			refID := ""
			if s.overflowMgr != nil {
				if rid, oErr := s.overflowMgr.StoreOverflow(postCtx, userID, claimedRow.BotID, claimedRow.ToolName, llmOutput); oErr == nil {
					refID = rid
				}
			}
			truncatedContent, _, _ := agent.TruncateToolOutput3070(llmOutput, agent.DefaultMaxToolOutputRunes, refID)
			if clientRes != nil {
				clientRes.OutputTruncated = true
				if strings.TrimSpace(clientRes.OutputPreview) == "" {
					preview, _, _ := agent.TruncateToolOutput3070(llmOutput, 2000, "")
					clientRes.OutputPreview = preview
				}
			}
			llmOutput = truncatedContent
		}
	}

	if clientRes != nil {
		uiMeta := make(map[string]any, len(claimedRow.UIMeta)+8)
		for k, v := range claimedRow.UIMeta {
			uiMeta[k] = v
		}
		if clientRes.LinesAdded > 0 {
			uiMeta["lines_added"] = clientRes.LinesAdded
		}
		if clientRes.LinesRemoved > 0 {
			uiMeta["lines_removed"] = clientRes.LinesRemoved
		}
		if clientRes.OutputPreview != "" {
			uiMeta["output_preview"] = clientRes.OutputPreview
		}
		if clientRes.OutputTruncated {
			uiMeta["output_truncated"] = true
		}
		if clientRes.ExitCode != nil {
			uiMeta["exit_code"] = *clientRes.ExitCode
		}
		if execDurMs > 0 {
			uiMeta["duration_ms"] = execDurMs
		}
		if clientRes.RevealPath != "" {
			uiMeta["reveal_path"] = clientRes.RevealPath
		}
		if clientRes.DiffPreview != "" {
			uiMeta["diff_preview"] = clientRes.DiffPreview
		}
		if updatedMeta, mErr := s.store.UpdateToolApprovalExecutionMeta(postCtx, userID, approvalID, clientRes.DiffPreview, clientRes.RevealPath, uiMeta, s.now()); mErr == nil {
			claimedRow = updatedMeta
		}
	}

	completedRow, err := s.store.CompleteToolApproval(postCtx, userID, approvalID, finalStatus, resultSummary, errMsg, s.now())
	if err != nil {
		// If POST /v1/approvals/{id}/stop already CAS-transitioned executing -> stopped, honor stopped cleanly.
		if errors.Is(err, store.ErrNotFound) {
			if currentRow, gErr := s.store.GetToolApprovalByID(postCtx, userID, approvalID); gErr == nil && currentRow.Status == protocol.ToolApprovalStopped {
				if clientRes != nil && strings.TrimSpace(clientRes.OutputPreview) != "" {
					s.broadcastApprovalUpdated(postCtx, currentRow)
				}
				return protocol.ApprovalDecisionResponse{
					Approval: currentRow.ToDTO(),
				}, nil
			}
		}
		return protocol.ApprovalDecisionResponse{}, err
	}
	s.broadcastApprovalUpdated(postCtx, completedRow)

	// Build single-line transparent receipt trace (capsule_mode="receipt") for completed client write/exec operations
	// and persist it into messages.tool_traces (and forward into continuation so resume preserves it cleanly).
	var receiptTrace *protocol.ToolTraceDTO
	if clientRes != nil {
		callID := strings.TrimSpace(completedRow.ToolCallID)
		if callID == "" {
			callID = "appr_" + completedRow.OperationID
		}
		riskStr := string(agent.RiskL2Write)
		if completedRow.RiskLevel == protocol.ToolApprovalRiskDestructive || completedRow.ToolName == "shell_exec" {
			riskStr = string(agent.RiskL3Exec)
		}
		actionLabel := strings.TrimSpace(clientRes.ActionLabel)
		if actionLabel == "" {
			actionLabel = completedRow.HumanTitle
		}
		revealPath := strings.TrimSpace(clientRes.RevealPath)
		if revealPath == "" {
			revealPath = strings.TrimSpace(completedRow.RevealPath)
		}
		diffPreview := clientRes.DiffPreview
		if diffPreview == "" {
			diffPreview = completedRow.DiffPreview
		}
		tr := protocol.ToolTraceDTO{
			CallID:          callID,
			ToolName:        completedRow.ToolName,
			SourceKey:       completedRow.SourceKey,
			RiskLevel:       riskStr,
			CapsuleMode:     agent.CapsuleModeReceipt,
			ActionLabel:     actionLabel,
			Succeeded:       finalStatus == protocol.ToolApprovalSucceeded,
			ErrorCode:       clientRes.ErrorCode,
			Summary:         resultSummary,
			DurationMs:      execDurMs,
			ExitCode:        clientRes.ExitCode,
			LinesAdded:      clientRes.LinesAdded,
			LinesRemoved:    clientRes.LinesRemoved,
			DiffPreview:     diffPreview,
			OutputPreview:   clientRes.OutputPreview,
			OutputTruncated: clientRes.OutputTruncated,
			RevealPath:      revealPath,
		}
		receiptTrace = &tr
		s.appendMessageReceiptTrace(postCtx, userID, completedRow.BotID, completedRow.MessageID, tr)
	}

	// PM-6: remember_for_turn_scope="same_tool" is strictly limited to interactive L2_WRITE
	// (non-destructive, non-scheduled, non-shell_exec, non-web-tainted) within this single resumed run chain.
	// Red L3_EXEC / destructive, shell_exec, browser_upload_file, web-tainted, and scheduled/unattended cards ALWAYS ignore it.
	allowedTurnToolID := ""
	var rememberedApprovalIDs map[string]string
	taintedByWeb := false
	if completedRow.UIMeta != nil {
		if v, ok := completedRow.UIMeta["tainted_by_web"].(bool); ok && v {
			taintedByWeb = true
		}
	}
	if opts.RememberForTurnScope == protocol.RememberForTurnScopeSameTool &&
		!taintedByWeb &&
		completedRow.RiskLevel != protocol.ToolApprovalRiskDestructive &&
		completedRow.Source != protocol.ToolApprovalSourceScheduled &&
		!protocol.ToolDisallowsRememberForTurn(completedRow.ToolName) &&
		finalStatus == protocol.ToolApprovalSucceeded {
		allowedTurnToolID = completedRow.ToolName
		rememberedApprovalIDs = map[string]string{
			completedRow.ToolName: completedRow.ID,
		}
	}

	extraTaintedByWeb := false
	extraTaintedOrigin := ""
	if clientRes != nil && clientRes.TaintsWeb {
		extraTaintedByWeb = true
		extraTaintedOrigin = strings.TrimSpace(clientRes.TaintedOrigin)
	}
	if clienttools.IsBrowserTool(completedRow.ToolName) {
		extraTaintedByWeb = true
		if extraTaintedOrigin == "" && completedRow.UIMeta != nil {
			if rawOrigin, ok := completedRow.UIMeta["site_origin"].(string); ok {
				extraTaintedOrigin = strings.TrimSpace(rawOrigin)
			}
		}
		if llmOutput != "" && !strings.HasPrefix(strings.TrimSpace(llmOutput), "<browser_result") {
			llmOutput = clienttools.WrapBrowserResult(extraTaintedOrigin, llmOutput)
		}
	}

	var runID string
	if !opts.SuppressResume {
		// PM Rule (b): resume follow-up reply ONLY when this card's assistant message is still the latest turn
		// AND the bot single-flight lock is immediately available.
		runID = s.maybeLaunchApprovalResume(postCtx, completedRow, llmOutput, finalStatus != protocol.ToolApprovalSucceeded, false, allowedTurnToolID, rememberedApprovalIDs, receiptTrace, extraTaintedByWeb, extraTaintedOrigin)
	}

	return protocol.ApprovalDecisionResponse{
		Approval: completedRow.ToDTO(),
		RunID:    runID,
	}, nil
}

// CancelToolApproval atomically transitions a pending approval card to canceled via DB CAS.
func (s *Service) CancelToolApproval(ctx context.Context, userID, sessionID, approvalID string) (protocol.ApprovalDecisionResponse, error) {
	return s.CancelToolApprovalWithOptions(ctx, userID, sessionID, approvalID, CancelOptions{
		DecidedVia:   "button",
		CancelReason: "user_canceled",
	})
}

// CancelToolApprovalWithOptions extends CancelToolApproval with V2.4-A audit metadata and cancel_reason.
func (s *Service) CancelToolApprovalWithOptions(ctx context.Context, userID, sessionID, approvalID string, opts CancelOptions) (protocol.ApprovalDecisionResponse, error) {
	now := s.now()
	var sessPtr *string
	if strings.TrimSpace(sessionID) != "" {
		v := strings.TrimSpace(sessionID)
		sessPtr = &v
	}
	decidedVia := strings.TrimSpace(opts.DecidedVia)
	if decidedVia == "" {
		decidedVia = "button"
	}
	cancelReason := strings.TrimSpace(opts.CancelReason)
	if cancelReason == "" {
		cancelReason = "user_canceled"
	}
	var decidedByMsgPtr *string
	if strings.TrimSpace(opts.DecidedByMessageID) != "" {
		v := strings.TrimSpace(opts.DecidedByMessageID)
		decidedByMsgPtr = &v
	}

	row, canceled, err := s.store.CancelToolApprovalWithAudit(ctx, userID, approvalID, store.ToolApprovalDecisionAudit{
		SessionID:          sessPtr,
		DecidedVia:         decidedVia,
		DecidedByMessageID: decidedByMsgPtr,
		CancelReason:       cancelReason,
	}, now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ApprovalDecisionResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "approval not found")
		}
		return protocol.ApprovalDecisionResponse{}, err
	}
	if !canceled {
		dto := row.ToDTO()
		if row.Status == protocol.ToolApprovalExpired {
			s.broadcastApprovalUpdated(ctx, row)
			s.finalizeAwaitingMessageIfNoPending(ctx, userID, row.BotID, row.MessageID)
			return protocol.ApprovalDecisionResponse{}, httpx.NewErrorWithDetails(
				http.StatusConflict,
				protocol.ErrConflict,
				httpx.LocaleText(ctx, "该确认卡片已过期，未执行任何写入操作", "This approval card has expired; no write action was executed"),
				map[string]any{"approval": dto},
			)
		}
		return protocol.ApprovalDecisionResponse{}, httpx.NewErrorWithDetails(
			http.StatusConflict,
			protocol.ErrConflict,
			fmt.Sprintf(httpx.LocaleText(ctx, "该确认卡片已处于 %s 状态，无法取消", "This approval card is already in %s status and cannot be canceled"), row.Status),
			map[string]any{"approval": dto},
		)
	}

	s.broadcastApprovalUpdated(ctx, row)

	var runID string
	if !opts.SuppressResume {
		cancelToolOutput := "User explicitly canceled this write operation. Do not execute or retry it unless the user asks again; briefly acknowledge the cancellation."
		runID = s.maybeLaunchApprovalResume(ctx, row, cancelToolOutput, true, true, "", nil, nil, false, "")
	}

	return protocol.ApprovalDecisionResponse{
		Approval: row.ToDTO(),
		RunID:    runID,
	}, nil
}

// StopToolApproval atomically transitions an executing approval card to stopped via DB CAS,
// cancels the local in-flight execution context if hosted on this replica, dispatches WS tool_cancel
// to the bound desktop client (locally or across replicas), and broadcasts approval_updated.
func (s *Service) StopToolApproval(ctx context.Context, userID, approvalID string) (protocol.ApprovalDecisionResponse, error) {
	now := s.now()
	row, stopped, err := s.store.StopExecutingToolApproval(ctx, userID, approvalID, httpx.LocaleText(ctx, "已手动停止", "Stopped by user"), "", now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ApprovalDecisionResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "approval not found")
		}
		return protocol.ApprovalDecisionResponse{}, err
	}
	if !stopped {
		dto := row.ToDTO()
		return protocol.ApprovalDecisionResponse{}, httpx.NewErrorWithDetails(
			http.StatusConflict,
			protocol.ErrConflict,
			fmt.Sprintf(httpx.LocaleText(ctx, "该操作当前处于 %s 状态，无法停止", "This action is currently in %s status and cannot be stopped"), row.Status),
			map[string]any{"approval": dto},
		)
	}

	// Cancel local in-flight execution context if this replica is running it.
	s.activeApprovalsMu.Lock()
	inflight := s.activeApprovals[approvalID]
	s.activeApprovalsMu.Unlock()
	if inflight != nil {
		inflight.stopped.Store(true)
		if inflight.cancel != nil {
			inflight.cancel()
		}
	}

	// Dispatch WS tool_cancel signal locally or cross-replica.
	if s.clientToolsHub != nil && strings.TrimSpace(row.ClientInstanceID) != "" {
		callID := strings.TrimSpace(row.ToolCallID)
		if callID == "" {
			callID = "appr_" + row.OperationID
		}
		_ = s.clientToolsHub.CancelTool(ctx, userID, row.ClientInstanceID, callID, row.ID, "user_stopped")
	}

	s.broadcastApprovalUpdated(ctx, row)
	s.finalizeAwaitingMessageIfNoPending(ctx, userID, row.BotID, row.MessageID)

	return protocol.ApprovalDecisionResponse{
		Approval: row.ToDTO(),
	}, nil
}

func (s *Service) publishApprovalProgress(approval store.ToolApproval, p protocol.WSToolProgressPayload) {
	status := strings.TrimSpace(p.Status)
	if status == "" {
		status = "running"
	}
	callID := strings.TrimSpace(p.CallID)
	if callID == "" {
		callID = strings.TrimSpace(approval.ToolCallID)
	}
	toolName := strings.TrimSpace(p.ToolName)
	if toolName == "" {
		toolName = approval.ToolName
	}
	// Always publish on the persistent user-level SSE stream (/v1/sync/events) so desktop
	// receives live executing approval progress even after the original RunID stream has ended.
	if s.bus != nil && strings.TrimSpace(approval.UserID) != "" {
		_ = realtime.PublishUserEvent(context.Background(), s.bus, protocol.UserEventEnvelope{
			Event:  protocol.UserEventApprovalProgress,
			UserID: approval.UserID,
			Data: protocol.ApprovalProgressEventData{
				BotID:      approval.BotID,
				MessageID:  approval.MessageID,
				ApprovalID: approval.ID,
				CallID:     callID,
				ToolName:   toolName,
				Status:     status,
				Message:    p.Message,
				OutputTail: p.OutputTail,
				ElapsedMs:  p.ElapsedMs,
				Percent:    p.Percent,
			},
		})
	}

	payload := protocol.SSEToolProgressPayload{
		CallID:     callID,
		ApprovalID: approval.ID,
		ToolName:   toolName,
		Status:     status,
		Message:    p.Message,
		OutputTail: p.OutputTail,
		ElapsedMs:  p.ElapsedMs,
		Percent:    p.Percent,
	}
	if approval.RunID == nil || strings.TrimSpace(*approval.RunID) == "" {
		return
	}
	runID := strings.TrimSpace(*approval.RunID)
	s.runsMu.RLock()
	rs := s.runs[runID]
	s.runsMu.RUnlock()
	if rs != nil {
		s.makeRunPublisher(context.Background(), rs)(protocol.SSEEventToolProgress, payload)
		return
	}
	if s.bus != nil {
		env := protocol.SSEEnvelope{
			Event:     protocol.SSEEventToolProgress,
			RunID:     runID,
			Timestamp: time.Now().UTC(),
			Data:      payload,
		}
		if raw, err := json.Marshal(env); err == nil {
			_ = s.bus.Publish(context.Background(), realtime.RunStreamChannel(runID), raw)
		}
	}
}

func (s *Service) ListBotApprovals(ctx context.Context, userID, botID string, statusFilter *protocol.ToolApprovalStatus) (protocol.ListBotApprovalsResponse, error) {
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ListBotApprovalsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.ListBotApprovalsResponse{}, err
	}
	// Lazily expire overdue pending approvals so reads never expose stale pending cards.
	_, _ = s.ExpirePendingApprovals(ctx, s.now())

	rows, err := s.store.ListToolApprovalsByBot(ctx, userID, botID, statusFilter)
	if err != nil {
		return protocol.ListBotApprovalsResponse{}, err
	}
	dtos := make([]protocol.ToolApprovalDTO, 0, len(rows))
	for _, r := range rows {
		dtos = append(dtos, r.ToDTO())
	}
	return protocol.ListBotApprovalsResponse{Approvals: dtos}, nil
}

// ExpirePendingApprovals marks overdue pending approval cards as expired, reclaims stale
// executing approvals whose worker/process crashed or timed out, closes any awaiting_approval
// assistant messages that no longer have pending cards, and broadcasts SSE updates.
func (s *Service) ExpirePendingApprovals(ctx context.Context, now time.Time) (int, error) {
	if now.IsZero() {
		now = s.now()
	}
	expired, err := s.store.ExpirePendingToolApprovals(ctx, now, 200)
	if err != nil {
		return 0, err
	}
	for _, row := range expired {
		s.broadcastApprovalUpdated(ctx, row)
		s.finalizeAwaitingMessageIfNoPending(ctx, row.UserID, row.BotID, row.MessageID)
	}
	staleFailed, err := s.store.FailStaleExecutingToolApprovals(ctx, now.Add(-staleExecutingApprovalAge), staleExecutingApprovalErrMsg, now, 200)
	if err != nil {
		return len(expired), err
	}
	for _, row := range staleFailed {
		s.broadcastApprovalUpdated(ctx, row)
		s.finalizeAwaitingMessageIfNoPending(ctx, row.UserID, row.BotID, row.MessageID)
	}
	return len(expired) + len(staleFailed), nil
}

// FinalizeAwaitingMessageIfNoPending closes an awaiting_approval message once no pending
// tool approvals remain attached to it (used when disconnecting OAuth or deleting MCP servers).
func (s *Service) FinalizeAwaitingMessageIfNoPending(ctx context.Context, userID, botID, messageID string) {
	s.finalizeAwaitingMessageIfNoPending(ctx, userID, botID, messageID)
}

// maybeLaunchApprovalResume enforces PM Rule (b):
// only resumes the assistant turn if:
//  1. bot.LastMessageSeq == assistantMsg.Seq (this card's message is still the latest turn in the timeline), AND
//  2. non-blocking single-flight lock acquisition succeeds immediately (bot is idle).
//
// Otherwise it silently closes the original awaiting_approval message to completed without inserting any stale reply.
func isBuiltinWebTaintApprovedTool(sourceKey, toolName string) bool {
	if strings.HasPrefix(strings.TrimSpace(sourceKey), "internal:") {
		return true
	}
	switch strings.TrimSpace(toolName) {
	case "schedule_create", "schedule_update", "schedule_delete",
		"email_automation_create", "email_automation_update", "email_automation_delete":
		return true
	default:
		return false
	}
}

func (s *Service) maybeLaunchApprovalResume(
	ctx context.Context,
	approval store.ToolApproval,
	toolResultContent string,
	toolIsError bool,
	dropRemainingCalls bool,
	allowedTurnToolID string,
	rememberedApprovalIDs map[string]string,
	receiptTrace *protocol.ToolTraceDTO,
	extraTaintedByWeb bool,
	extraTaintedOrigin string,
) string {
	bot, err := s.store.GetBotByID(ctx, approval.UserID, approval.BotID)
	if err != nil {
		return ""
	}
	assistantMsg, err := s.store.GetMessageByID(ctx, approval.UserID, approval.BotID, approval.MessageID)
	if err != nil {
		return ""
	}

	// Rule (b) check #1: must still be the latest message in the bot timeline.
	if bot.LastMessageSeq != assistantMsg.Seq {
		s.finalizeAwaitingMessageIfNoPending(ctx, approval.UserID, approval.BotID, approval.MessageID)
		return ""
	}
	if strings.TrimSpace(approval.ContinuationStateEnc) == "" {
		s.finalizeAwaitingMessageIfNoPending(ctx, approval.UserID, approval.BotID, approval.MessageID)
		return ""
	}

	contPlain, err := config.DecryptSecret(s.secretKey, approval.ContinuationStateEnc)
	if err != nil {
		s.finalizeAwaitingMessageIfNoPending(ctx, approval.UserID, approval.BotID, approval.MessageID)
		return ""
	}
	var cont approvalContinuation
	if err := json.Unmarshal([]byte(contPlain), &cont); err != nil {
		s.finalizeAwaitingMessageIfNoPending(ctx, approval.UserID, approval.BotID, approval.MessageID)
		return ""
	}
	if receiptTrace != nil {
		cont.ToolTraces = mergeReceiptTrace(cont.ToolTraces, *receiptTrace)
	}
	if extraTaintedByWeb {
		cont.Pending.TaintedByWeb = true
		cont.Pending.TaintedOrigins = appendUniqueWebOrigin(cont.Pending.TaintedOrigins, extraTaintedOrigin)
	}

	model, err := s.resolveBotModel(ctx, bot)
	if err != nil {
		s.finalizeAwaitingMessageIfNoPending(ctx, approval.UserID, approval.BotID, approval.MessageID)
		return ""
	}

	// Rule (b) check #2: non-blocking try-acquire single-flight lock; if busy, do NOT interrupt!
	resumeRunID := uuid.NewString()
	if err := s.acquireSingleFlight(ctx, bot, resumeRunID); err != nil {
		s.finalizeAwaitingMessageIfNoPending(ctx, approval.UserID, approval.BotID, approval.MessageID)
		return ""
	}

	// Re-check latest seq after acquiring single-flight lock to prevent TOCTOU race with SendMessage.
	if latestBot, bErr := s.store.GetBotByID(ctx, approval.UserID, approval.BotID); bErr != nil || latestBot.LastMessageSeq != assistantMsg.Seq {
		s.releaseSingleFlight(context.Background(), approval.UserID, approval.BotID, resumeRunID)
		s.finalizeAwaitingMessageIfNoPending(ctx, approval.UserID, approval.BotID, approval.MessageID)
		return ""
	} else {
		bot = latestBot
	}

	useSendMessageMode := model.SupportsTools
	if useSendMessageMode {
		// V2.11: restore the pre-approval bubble or carrier back to completed immediately;
		// resumed send_message calls will create brand-new bubbles without mutating pre-approval bubbles.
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
		s.releaseSingleFlight(context.Background(), approval.UserID, approval.BotID, resumeRunID)
		s.finalizeAwaitingMessageIfNoPending(ctx, approval.UserID, approval.BotID, approval.MessageID)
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

	// Append the decided tool call result onto the saved LLM message chain.
	resumedMsgs := append([]llm.ChatMessage(nil), cont.Pending.Messages...)
	resumedMsgs = append(resumedMsgs, llm.ChatMessage{
		Role: llm.RoleTool,
		ToolResult: &llm.ToolResult{
			CallID:  cont.Pending.ToolCall.ID,
			Name:    cont.Pending.ToolCall.Name,
			Content: toolResultContent,
			IsError: toolIsError,
		},
	})
	var remaining []llm.ToolCall
	if !dropRemainingCalls {
		remaining = cont.Pending.RemainingToolCalls
	} else {
		// If user canceled and there were additional tool calls in the same assistant step,
		// append canceled tool_result entries so strict provider schemas (Anthropic/OpenAI) stay valid.
		for _, rem := range cont.Pending.RemainingToolCalls {
			if pre, ok := cont.Pending.PreExecutedResults[rem.ID]; ok {
				preCopy := pre
				if strings.TrimSpace(preCopy.CallID) == "" {
					preCopy.CallID = rem.ID
				}
				if strings.TrimSpace(preCopy.Name) == "" {
					preCopy.Name = rem.Name
				}
				resumedMsgs = append(resumedMsgs, llm.ChatMessage{
					Role:       llm.RoleTool,
					ToolResult: &preCopy,
				})
				continue
			}
			resumedMsgs = append(resumedMsgs, llm.ChatMessage{
				Role: llm.RoleTool,
				ToolResult: &llm.ToolResult{
					CallID:  rem.ID,
					Name:    rem.Name,
					Content: "Skipped because user canceled the preceding write action.",
					IsError: true,
				},
			})
		}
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

	go s.executeApprovalResumeRun(runCtx, rs, bot, model, assistantMsg, cont, resumedMsgs, remaining, approval.Source, allowedTurnToolID, rememberedApprovalIDs)
	return resumeRunID
}

var approvalBrowserResultTagRe = regexp.MustCompile(`(?i)<\s*/?\s*browser_result\b[^>]*>`)

func stripBrowserResultTags(s string) string {
	return strings.TrimSpace(approvalBrowserResultTagRe.ReplaceAllString(s, ""))
}

func (s *Service) resolveApprovalTimezone(ctx context.Context, userID, continuationStateEnc string) string {
	var snapshotTZ string
	if strings.TrimSpace(continuationStateEnc) != "" {
		if plain, err := config.DecryptSecret(s.secretKey, continuationStateEnc); err == nil {
			var cont approvalContinuation
			if json.Unmarshal([]byte(plain), &cont) == nil {
				snapshotTZ = strings.TrimSpace(cont.Pending.Timezone)
			}
		}
	}
	return resolveResumeTimezone(ctx, s.store, userID, snapshotTZ)
}

func (s *Service) resolveApprovalLocale(ctx context.Context, continuationStateEnc string) string {
	if httpx.HasLocaleInContext(ctx) {
		return httpx.LocaleFromContext(ctx)
	}
	if strings.TrimSpace(continuationStateEnc) != "" {
		if plain, err := config.DecryptSecret(s.secretKey, continuationStateEnc); err == nil {
			var cont approvalContinuation
			if json.Unmarshal([]byte(plain), &cont) == nil && strings.TrimSpace(cont.RequestLocale) != "" {
				return protocol.ResolveLocale(cont.RequestLocale)
			}
		}
	}
	return protocol.DefaultLocale
}

func (s *Service) executeApprovalResumeRun(
	runCtx context.Context,
	rs *runState,
	bot store.Bot,
	model store.Model,
	assistantMsg store.Message,
	cont approvalContinuation,
	resumedMsgs []llm.ChatMessage,
	remainingCalls []llm.ToolCall,
	source protocol.ToolApprovalSource,
	allowedTurnToolID string,
	rememberedApprovalIDs map[string]string,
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
		IsScheduled:           source == protocol.ToolApprovalSourceScheduled,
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

	// Listen for cancel signals.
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

	if source == protocol.ToolApprovalSourceScheduled || allowedTurnToolID == "shell_exec" {
		allowedTurnToolID = ""
		rememberedApprovalIDs = nil
	}
	segID := cont.Pending.SegmentID
	if segID == "" && assistantMsg.TopicSegmentID != nil {
		segID = *assistantMsg.TopicSegmentID
	}

	var resolvedInstanceID string
	var clientOnline bool
	var clientPlatform string
	var clientCaps *protocol.ClientCapabilitiesDTO
	if source != protocol.ToolApprovalSourceScheduled {
		resolvedInstanceID, clientOnline, clientPlatform, clientCaps = s.resolveClientPresence(runCtx, bot, cont.ClientInstanceID)
	}

	var (
		resumedSeqs []int64
		nextToolSeq int64
	)
	if len(cont.Pending.MessageSeqs) == len(cont.Pending.Messages) {
		resumedSeqs = append([]int64(nil), cont.Pending.MessageSeqs...)
		nextToolSeq = cont.Pending.NextToolSeq
		for _, s := range resumedSeqs {
			if s > nextToolSeq {
				nextToolSeq = s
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
		UserID:                bot.UserID,
		BotID:                 bot.ID,
		RunID:                 rs.runID,
		SegmentID:             segID,
		UserMessageID:         cont.UserMessageID,
		AssistantMessageID:    execAsstID,
		Timezone:              resolveResumeTimezone(bgCtx, s.store, bot.UserID, cont.Pending.Timezone),
		Model:                 model,
		IsScheduled:           source == protocol.ToolApprovalSourceScheduled,
		Unattended:            source == protocol.ToolApprovalSourceScheduled,
		AllowClientTools:      source != protocol.ToolApprovalSourceScheduled,
		ClientInstanceID:      resolvedInstanceID,
		ClientOnline:          clientOnline,
		ClientPlatform:        clientPlatform,
		ClientCapabilities:    clientCaps,
		LoadedTools:           cont.Pending.LoadedTools,
		FreezeToolExpansion:   cont.Pending.FreezeToolExpansion,
		LegacyEagerTools:      s.legacyEagerTools,
		AllowedTurnToolID:     allowedTurnToolID,
		RememberedApprovalIDs: rememberedApprovalIDs,
		TaintedByWeb:          cont.Pending.TaintedByWeb,
		TaintedOrigins:        append([]string(nil), cont.Pending.TaintedOrigins...),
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
		PendingToolCalls:           remainingCalls,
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
		// V2.11 P2-5: Pre-pause ToolTraces/UIBlocks/TodoItems are already persisted on the
		// pre-pause anchor/bubble; keep only incremental post-resume artifacts (including any
		// post-approval receipt trace appended after PersistedToolTraceCount) so Bubble #2 does not duplicate them.
		if cont.PersistedToolTraceCount < len(cont.ToolTraces) {
			postPauseTraces := cont.ToolTraces[cont.PersistedToolTraceCount:]
			result.ToolTraces = mergeToolTraces(postPauseTraces, result.ToolTraces)
		}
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
			result.ToolTraces = mergeToolTraces(cont.ToolTraces, result.ToolTraces)
		}
	}
	allMemEvents := append(append([]protocol.MemoryEventDTO(nil), cont.MemoryEvents...), result.MemoryEvents...)
	s.finishTurnResult(bgCtx, rs, bot, cont.UserMessageID, tracker, result, runErr, cont.RecallMeta, allMemEvents, cont.TopicSwitched, source, resolvedInstanceID, deferredErrPayload, releaseLock, publishEvent)
}

func (s *Service) broadcastApprovalUpdated(ctx context.Context, row store.ToolApproval) {
	dto := row.ToDTO()
	seq := s.appendSyncEvent(ctx, row.UserID, protocol.SyncEntityApproval, row.ID, protocol.SyncOpUpsert, dto)
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventApprovalUpdated,
		UserID:    row.UserID,
		ChangeSeq: seq,
		Data: protocol.ApprovalUpdatedEventData{
			BotID:     row.BotID,
			MessageID: row.MessageID,
			Approval:  dto,
		},
	})
}

func (s *Service) finalizeAwaitingMessageIfNoPending(ctx context.Context, userID, botID, messageID string) {
	msg, err := s.store.GetMessageByID(ctx, userID, botID, messageID)
	if err != nil || msg.Status != protocol.MessageStatusAwaitingApproval {
		return
	}
	appMap, err := s.store.ListToolApprovalsByMessageIDs(ctx, userID, []string{messageID})
	if err == nil {
		for _, a := range appMap[messageID] {
			if a.Status == protocol.ToolApprovalPending || a.Status == protocol.ToolApprovalExecuting {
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

func computeApprovedClientToolTimeout(toolName, rawArgsPlain string) time.Duration {
	if toolName == "shell_exec" {
		sec := 60
		if rawArgsPlain != "" {
			var args struct {
				TimeoutSeconds int `json:"timeout_seconds"`
			}
			if json.Unmarshal([]byte(rawArgsPlain), &args) == nil && args.TimeoutSeconds > 0 {
				sec = args.TimeoutSeconds
			}
		}
		if sec > 300 {
			sec = 300
		}
		return time.Duration(sec)*time.Second + 10*time.Second
	}
	return 65 * time.Second
}

func (s *Service) appendMessageReceiptTrace(ctx context.Context, userID, botID, messageID string, tr protocol.ToolTraceDTO) {
	msg, err := s.store.GetMessageByID(ctx, userID, botID, messageID)
	if err != nil {
		return
	}
	msg.ToolTraces = mergeReceiptTrace(msg.ToolTraces, tr)
	msg.UpdatedAt = s.now()
	_, _ = s.store.UpdateMessage(ctx, msg)
}

func mergeReceiptTrace(existing []protocol.ToolTraceDTO, tr protocol.ToolTraceDTO) []protocol.ToolTraceDTO {
	out := make([]protocol.ToolTraceDTO, 0, len(existing)+1)
	replaced := false
	for _, cur := range existing {
		if tr.CallID != "" && cur.CallID == tr.CallID {
			out = append(out, tr)
			replaced = true
			continue
		}
		out = append(out, cur)
	}
	if !replaced {
		out = append(out, tr)
	}
	return out
}

func mergeToolTraces(prev, next []protocol.ToolTraceDTO) []protocol.ToolTraceDTO {
	out := append([]protocol.ToolTraceDTO(nil), prev...)
	for _, tr := range next {
		out = mergeReceiptTrace(out, tr)
	}
	return out
}
