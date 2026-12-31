package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/config"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	defaultToolQuestionTTL    = 24 * time.Hour
	maxQuestionOtherTextRunes = 2000
)

type questionContinuation struct {
	Pending                 agent.PendingQuestion     `json:"pending"`
	RecallMeta              *protocol.RecallMetaDTO   `json:"recall_meta,omitempty"`
	MemoryEvents            []protocol.MemoryEventDTO `json:"memory_events,omitempty"`
	ToolTraces              []protocol.ToolTraceDTO   `json:"tool_traces,omitempty"`
	Citations               []protocol.CitationDTO    `json:"citations,omitempty"`
	UIBlocks                []protocol.UIBlockDTO     `json:"ui_blocks,omitempty"`
	TodoItems               []protocol.TodoItemDTO    `json:"todo_items,omitempty"`
	UserMessageID           string                    `json:"user_message_id,omitempty"`
	TopicSwitched           bool                      `json:"topic_switched,omitempty"`
	ClientInstanceID        string                    `json:"client_instance_id,omitempty"`
	SentBubbleCount         int                       `json:"sent_bubble_count,omitempty"`
	LastBubbleMessageID     string                    `json:"last_bubble_message_id,omitempty"`
	LastNotificationSummary string                    `json:"last_notification_summary,omitempty"`
	SendMessageMode         bool                      `json:"send_message_mode,omitempty"`
	AnchorIsCarrier         bool                      `json:"anchor_is_carrier,omitempty"`
	PersistedToolTraceCount int                       `json:"persisted_tool_trace_count,omitempty"`
	PersistedCitationCount  int                       `json:"persisted_citation_count,omitempty"`
	PersistedUIBlockCount   int                       `json:"persisted_ui_block_count,omitempty"`
	PersistedTodoItemCount  int                       `json:"persisted_todo_item_count,omitempty"`
	RequestLocale           string                    `json:"request_locale,omitempty"`
}

func (s *Service) finalizeAwaitingQuestion(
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
	pending := result.PendingQuestion
	if pending == nil || len(pending.Questions) == 0 {
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, errors.New("missing pending question snapshot"), nil, releaseLock, publishEvent)
		return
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

	contBytes, err := json.Marshal(questionContinuation{
		Pending:                 *pending,
		RecallMeta:              recallMeta,
		MemoryEvents:            allMemEvents,
		ToolTraces:              result.ToolTraces,
		UIBlocks:                result.UIBlocks,
		TodoItems:               result.TodoItems,
		UserMessageID:           userMsgID,
		TopicSwitched:           topicSwitched,
		ClientInstanceID:        clientInstanceID,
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
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, fmt.Errorf("marshal question continuation: %w", err), nil, releaseLock, publishEvent)
		return
	}
	contEnc, err := config.EncryptSecret(s.secretKey, string(contBytes))
	if err != nil {
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, fmt.Errorf("encrypt question continuation: %w", err), nil, releaseLock, publishEvent)
		return
	}

	now := s.now()
	runIDCopy := rs.runID

	var (
		savedQuestion store.ToolQuestion
		questionDTO   protocol.ToolQuestionDTO
		msgDTO        protocol.MessageDTO
		msgSeq        int64
		qSeq          int64
		preview       string
	)

	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var txErr error
		savedQuestion, txErr = tx.CreateToolQuestion(ctx, store.ToolQuestion{
			ID:                   uuid.NewString(),
			UserID:               bot.UserID,
			BotID:                bot.ID,
			MessageID:            assistantMsg.ID,
			RunID:                &runIDCopy,
			ToolCallID:           pending.ToolCall.ID,
			Questions:            pending.Questions,
			ContinuationStateEnc: contEnc,
			Status:               protocol.ToolQuestionPending,
			ExpiresAt:            now.Add(defaultToolQuestionTTL),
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
		assistantMsg.Status = protocol.MessageStatusAwaitingQuestion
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
			preview = previewSnippet(fmt.Sprintf(httpx.LocaleText(ctx, "[待回答] %s", "[Pending question] %s"), pending.Questions[0].Prompt))
		}
		at := assistantMsg.UpdatedAt
		if txErr = tx.UpdateBotLastMessage(ctx, bot.UserID, bot.ID, assistantMsg.Seq, &at, preview); txErr != nil {
			return txErr
		}

		questionDTO = savedQuestion.ToDTO()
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

		rawQ, _ := json.Marshal(questionDTO)
		qSeq, txErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     bot.UserID,
			EntityType: protocol.SyncEntityQuestion,
			EntityID:   savedQuestion.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    rawQ,
		})
		return txErr
	})
	if err != nil {
		s.finalizeFailed(ctx, rs, bot, tracker, result, recallMeta, allMemEvents, err, nil, releaseLock, publishEvent)
		return
	}

	// Release Bot single-flight lock FIRST so the user can submit answers or type a free-text message immediately.
	releaseLock(protocol.MessageStatusAwaitingQuestion, false)

	// Clear transient Shimmer before emitting terminal question_required event.
	publishEvent(protocol.SSEEventStatus, protocol.SSEStatusPayload{
		BotID:     bot.ID,
		MessageID: assistantMsg.ID,
		Text:      "",
	})
	s.pushDispatcher.NotifyQuestionRequired(bot.UserID, bot.ID, bot.Name, questionDTO)
	publishEvent(protocol.SSEEventQuestionRequired, protocol.SSEQuestionRequiredPayload{
		QuestionID: questionDTO.ID,
		CallID:     questionDTO.ToolCallID,
		MessageID:  assistantMsg.ID,
		Question:   &questionDTO,
	})
	rs.markFinished(protocol.MessageStatusAwaitingQuestion, false)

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
		Event:     protocol.UserEventQuestionUpdated,
		UserID:    bot.UserID,
		ChangeSeq: qSeq,
		Data: protocol.QuestionUpdatedEventData{
			BotID:     bot.ID,
			MessageID: assistantMsg.ID,
			Question:  questionDTO,
		},
	})
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventRunFinished,
		UserID:    bot.UserID,
		ChangeSeq: qSeq,
		Data: protocol.RunFinishedEventData{
			BotID:              bot.ID,
			RunID:              rs.runID,
			AssistantMessageID: assistantMsg.ID,
			Status:             protocol.MessageStatusAwaitingQuestion,
			Reason:             protocol.RunFinishedReasonCompleted,
			Preview:            preview,
		},
	})
}

// AnswerToolQuestion validates structured answers, transitions pending -> answered via atomic DB CAS,
// broadcasts question_updated, and resumes the paused assistant turn when it is still the latest turn and bot is idle.
func (s *Service) AnswerToolQuestion(ctx context.Context, userID, questionID string, req protocol.AnswerToolQuestionRequest) (protocol.QuestionDecisionResponse, error) {
	existing, err := s.store.GetToolQuestionByID(ctx, userID, questionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.QuestionDecisionResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "question not found")
		}
		return protocol.QuestionDecisionResponse{}, err
	}

	normalizedAnswers, err := validateToolQuestionAnswers(existing.Questions, req.Answers)
	if err != nil {
		return protocol.QuestionDecisionResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, err.Error())
	}

	now := s.now()
	answeredRow, answered, err := s.store.AnswerToolQuestion(ctx, userID, questionID, normalizedAnswers, now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.QuestionDecisionResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "question not found")
		}
		return protocol.QuestionDecisionResponse{}, err
	}
	if !answered {
		dto := answeredRow.ToDTO()
		if answeredRow.Status == protocol.ToolQuestionExpired {
			s.broadcastQuestionUpdated(ctx, answeredRow)
			s.finalizeAwaitingQuestionMessageIfNoPending(ctx, userID, answeredRow.BotID, answeredRow.MessageID)
			return protocol.QuestionDecisionResponse{}, httpx.NewErrorWithDetails(
				http.StatusConflict,
				protocol.ErrConflict,
				httpx.LocaleText(ctx, "该提问卡片已过期", "This question card has expired"),
				map[string]any{"question": dto},
			)
		}
		return protocol.QuestionDecisionResponse{}, httpx.NewErrorWithDetails(
			http.StatusConflict,
			protocol.ErrConflict,
			fmt.Sprintf(httpx.LocaleText(ctx, "该提问卡片已处于 %s 状态，无法重复提交", "This question card is already in %s status and cannot be submitted again"), answeredRow.Status),
			map[string]any{"question": dto},
		)
	}

	s.broadcastQuestionUpdated(ctx, answeredRow)

	clientInstanceID := strings.TrimSpace(req.ClientInstanceID)
	if clientInstanceID == "" {
		clientInstanceID = ClientInstanceIDFromContext(ctx)
	}

	runID := s.maybeLaunchQuestionResume(ctx, answeredRow, normalizedAnswers, clientInstanceID)
	return protocol.QuestionDecisionResponse{
		Question: answeredRow.ToDTO(),
		RunID:    runID,
	}, nil
}

// CancelToolQuestion atomically transitions a pending question card to canceled via DB CAS.
func (s *Service) CancelToolQuestion(ctx context.Context, userID, questionID string) (protocol.QuestionDecisionResponse, error) {
	now := s.now()
	row, canceled, err := s.store.CancelToolQuestion(ctx, userID, questionID, now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.QuestionDecisionResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "question not found")
		}
		return protocol.QuestionDecisionResponse{}, err
	}
	if !canceled {
		dto := row.ToDTO()
		if row.Status == protocol.ToolQuestionExpired {
			s.broadcastQuestionUpdated(ctx, row)
			s.finalizeAwaitingQuestionMessageIfNoPending(ctx, userID, row.BotID, row.MessageID)
			return protocol.QuestionDecisionResponse{}, httpx.NewErrorWithDetails(
				http.StatusConflict,
				protocol.ErrConflict,
				httpx.LocaleText(ctx, "该提问卡片已过期", "This question card has expired"),
				map[string]any{"question": dto},
			)
		}
		return protocol.QuestionDecisionResponse{}, httpx.NewErrorWithDetails(
			http.StatusConflict,
			protocol.ErrConflict,
			fmt.Sprintf(httpx.LocaleText(ctx, "该提问卡片已处于 %s 状态，无法取消", "This question card is already in %s status and cannot be canceled"), row.Status),
			map[string]any{"question": dto},
		)
	}

	s.broadcastQuestionUpdated(ctx, row)
	s.finalizeAwaitingQuestionMessageIfNoPending(ctx, userID, row.BotID, row.MessageID)
	return protocol.QuestionDecisionResponse{
		Question: row.ToDTO(),
	}, nil
}

// ExpirePendingQuestions marks overdue pending question cards as expired, closes any awaiting_question
// messages with no remaining pending questions, and broadcasts SSE updates.
func (s *Service) ExpirePendingQuestions(ctx context.Context, now time.Time) (int, error) {
	if now.IsZero() {
		now = s.now()
	}
	expired, err := s.store.ExpirePendingToolQuestions(ctx, now, 200)
	if err != nil {
		return 0, err
	}
	for _, row := range expired {
		s.broadcastQuestionUpdated(ctx, row)
		s.finalizeAwaitingQuestionMessageIfNoPending(ctx, row.UserID, row.BotID, row.MessageID)
	}
	return len(expired), nil
}

func validateToolQuestionAnswers(questions []protocol.ToolQuestionItemDTO, answers []protocol.ToolQuestionAnswerDTO) ([]protocol.ToolQuestionAnswerDTO, error) {
	if len(answers) == 0 {
		return nil, errors.New("answers is required")
	}
	qByID := make(map[string]protocol.ToolQuestionItemDTO, len(questions))
	for _, q := range questions {
		qByID[q.ID] = q
	}
	seen := make(map[string]struct{}, len(answers))
	normalized := make([]protocol.ToolQuestionAnswerDTO, 0, len(answers))

	for _, ans := range answers {
		qID := strings.TrimSpace(ans.QuestionID)
		q, ok := qByID[qID]
		if !ok {
			return nil, fmt.Errorf("unknown question_id %q", qID)
		}
		if _, dup := seen[qID]; dup {
			return nil, fmt.Errorf("duplicate answer for question_id %q", qID)
		}
		seen[qID] = struct{}{}

		validOpts := make(map[string]struct{}, len(q.Options))
		for _, opt := range q.Options {
			validOpts[opt.ID] = struct{}{}
		}

		optSeen := make(map[string]struct{}, len(ans.SelectedOptionIDs))
		var cleanOpts []string
		for _, optID := range ans.SelectedOptionIDs {
			oid := strings.TrimSpace(optID)
			if oid == "" {
				continue
			}
			if _, ok := validOpts[oid]; !ok {
				return nil, fmt.Errorf("invalid option_id %q for question %q", oid, qID)
			}
			if _, dup := optSeen[oid]; dup {
				continue
			}
			optSeen[oid] = struct{}{}
			cleanOpts = append(cleanOpts, oid)
		}

		otherText := strings.TrimSpace(ans.OtherText)
		if utf8.RuneCountInString(otherText) > maxQuestionOtherTextRunes {
			return nil, fmt.Errorf("other_text for question %q exceeds %d chars", qID, maxQuestionOtherTextRunes)
		}
		if len(cleanOpts) == 0 && otherText == "" {
			return nil, fmt.Errorf("question %q requires at least one selected option or other_text", qID)
		}
		if !q.MultiSelect && len(cleanOpts) > 1 {
			return nil, fmt.Errorf("question %q only allows a single selected option", qID)
		}

		normalized = append(normalized, protocol.ToolQuestionAnswerDTO{
			QuestionID:        qID,
			SelectedOptionIDs: cleanOpts,
			OtherText:         otherText,
		})
	}

	if len(normalized) != len(questions) {
		return nil, fmt.Errorf("expected answers for all %d questions, got %d", len(questions), len(normalized))
	}
	return normalized, nil
}

func formatQuestionAnswersForLLM(questions []protocol.ToolQuestionItemDTO, answers []protocol.ToolQuestionAnswerDTO) string {
	ansByID := make(map[string]protocol.ToolQuestionAnswerDTO, len(answers))
	for _, a := range answers {
		ansByID[a.QuestionID] = a
	}
	type formattedItem struct {
		QuestionID     string   `json:"question_id"`
		Prompt         string   `json:"prompt"`
		SelectedIDs    []string `json:"selected_option_ids,omitempty"`
		SelectedLabels []string `json:"selected_labels,omitempty"`
		OtherText      string   `json:"other_text,omitempty"`
	}
	items := make([]formattedItem, 0, len(questions))
	for _, q := range questions {
		ans := ansByID[q.ID]
		optLabels := make(map[string]string, len(q.Options))
		for _, opt := range q.Options {
			optLabels[opt.ID] = opt.Label
		}
		labels := make([]string, 0, len(ans.SelectedOptionIDs))
		for _, oid := range ans.SelectedOptionIDs {
			if lbl, ok := optLabels[oid]; ok {
				labels = append(labels, lbl)
			}
		}
		items = append(items, formattedItem{
			QuestionID:     q.ID,
			Prompt:         q.Prompt,
			SelectedIDs:    ans.SelectedOptionIDs,
			SelectedLabels: labels,
			OtherText:      ans.OtherText,
		})
	}
	payload := map[string]any{
		"status":  "answered",
		"answers": items,
	}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

func (s *Service) maybeLaunchQuestionResume(
	ctx context.Context,
	question store.ToolQuestion,
	answers []protocol.ToolQuestionAnswerDTO,
	overrideClientInstanceID string,
) string {
	bot, err := s.store.GetBotByID(ctx, question.UserID, question.BotID)
	if err != nil {
		return ""
	}
	assistantMsg, err := s.store.GetMessageByID(ctx, question.UserID, question.BotID, question.MessageID)
	if err != nil {
		return ""
	}

	if bot.LastMessageSeq != assistantMsg.Seq {
		s.finalizeAwaitingQuestionMessageIfNoPending(ctx, question.UserID, question.BotID, question.MessageID)
		return ""
	}
	if strings.TrimSpace(question.ContinuationStateEnc) == "" {
		s.finalizeAwaitingQuestionMessageIfNoPending(ctx, question.UserID, question.BotID, question.MessageID)
		return ""
	}

	contPlain, err := config.DecryptSecret(s.secretKey, question.ContinuationStateEnc)
	if err != nil {
		s.finalizeAwaitingQuestionMessageIfNoPending(ctx, question.UserID, question.BotID, question.MessageID)
		return ""
	}
	var cont questionContinuation
	if err := json.Unmarshal([]byte(contPlain), &cont); err != nil {
		s.finalizeAwaitingQuestionMessageIfNoPending(ctx, question.UserID, question.BotID, question.MessageID)
		return ""
	}

	model, err := s.resolveBotModel(ctx, bot)
	if err != nil {
		s.finalizeAwaitingQuestionMessageIfNoPending(ctx, question.UserID, question.BotID, question.MessageID)
		return ""
	}

	resumeRunID := uuid.NewString()
	if err := s.acquireSingleFlight(ctx, bot, resumeRunID); err != nil {
		s.finalizeAwaitingQuestionMessageIfNoPending(ctx, question.UserID, question.BotID, question.MessageID)
		return ""
	}

	if latestBot, bErr := s.store.GetBotByID(ctx, question.UserID, question.BotID); bErr != nil || latestBot.LastMessageSeq != assistantMsg.Seq {
		s.releaseSingleFlight(context.Background(), question.UserID, question.BotID, resumeRunID)
		s.finalizeAwaitingQuestionMessageIfNoPending(ctx, question.UserID, question.BotID, question.MessageID)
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
		s.releaseSingleFlight(context.Background(), question.UserID, question.BotID, resumeRunID)
		s.finalizeAwaitingQuestionMessageIfNoPending(ctx, question.UserID, question.BotID, question.MessageID)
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
			Content: formatQuestionAnswersForLLM(question.Questions, answers),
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

	go s.executeQuestionResumeRun(runCtx, rs, bot, model, assistantMsg, cont, resumedMsgs, clientInstanceID)
	return resumeRunID
}

func (s *Service) executeQuestionResumeRun(
	runCtx context.Context,
	rs *runState,
	bot store.Bot,
	model store.Model,
	assistantMsg store.Message,
	cont questionContinuation,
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

	qRouting := s.resolveClientPresenceForTurn(runCtx, bot, clientInstanceID, "")
	resolvedInstanceID := qRouting.InstanceID
	clientOnline := qRouting.Online
	clientPlatform := qRouting.Platform
	clientCaps := qRouting.Capabilities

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
		// V2.11 P2-5: Pre-pause ToolTraces/UIBlocks/TodoItems are already persisted on the
		// pre-pause anchor/bubble; keep only incremental post-resume artifacts so Bubble #2 does not duplicate them.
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

func (s *Service) broadcastQuestionUpdated(ctx context.Context, row store.ToolQuestion) {
	dto := row.ToDTO()
	seq := s.appendSyncEvent(ctx, row.UserID, protocol.SyncEntityQuestion, row.ID, protocol.SyncOpUpsert, dto)
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventQuestionUpdated,
		UserID:    row.UserID,
		ChangeSeq: seq,
		Data: protocol.QuestionUpdatedEventData{
			BotID:     row.BotID,
			MessageID: row.MessageID,
			Question:  dto,
		},
	})
}

func (s *Service) finalizeAwaitingQuestionMessageIfNoPending(ctx context.Context, userID, botID, messageID string) {
	msg, err := s.store.GetMessageByID(ctx, userID, botID, messageID)
	if err != nil || msg.Status != protocol.MessageStatusAwaitingQuestion {
		return
	}
	qMap, err := s.store.ListToolQuestionsByMessageIDs(ctx, userID, []string{messageID})
	if err == nil {
		for _, q := range qMap[messageID] {
			if q.Status == protocol.ToolQuestionPending {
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
