package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	runLockTTL               = 2 * time.Minute
	runLockRenewInterval     = 30 * time.Second
	memoryExtractDebounce    = 3 * time.Minute
	memoryExtractTurnTrigger = 6
	completedRunRetainTTL    = 10 * time.Minute
)

// bufferedEvent pairs a monotonic numeric sequence with its serialized SSE envelope.
type bufferedEvent struct {
	seq      int64
	envelope protocol.SSEEnvelope
}

type runState struct {
	mu            sync.Mutex
	runID         string
	userID        string
	botID         string
	assistantID   string
	cancel        context.CancelFunc
	events        []bufferedEvent
	nextSeq       int64
	subs          map[int]chan bufferedEvent
	nextSubID     int
	finished      bool
	finalStatus   protocol.MessageStatus
	emptyCanceled bool
	doneCh        chan struct{}
	finishedAt    time.Time
	onBeforeDone  func()
}

func newRunState(runID, userID, botID, assistantID string, cancel context.CancelFunc) *runState {
	return &runState{
		runID:       runID,
		userID:      userID,
		botID:       botID,
		assistantID: assistantID,
		cancel:      cancel,
		subs:        make(map[int]chan bufferedEvent),
		doneCh:      make(chan struct{}),
	}
}

func (r *runState) publish(evtType protocol.SSEEventType, data any) bufferedEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextSeq++
	seq := r.nextSeq
	env := protocol.SSEEnvelope{
		ID:        strconv.FormatInt(seq, 10),
		Event:     evtType,
		RunID:     r.runID,
		Timestamp: time.Now().UTC(),
		Data:      data,
	}
	be := bufferedEvent{seq: seq, envelope: env}
	r.events = append(r.events, be)
	for _, ch := range r.subs {
		select {
		case ch <- be:
		default:
			// Slow consumer dropped; client can reconnect with Last-Event-ID.
		}
	}
	return be
}

func (r *runState) markFinished(status protocol.MessageStatus, emptyCanceled bool) {
	r.mu.Lock()
	before := r.onBeforeDone
	r.onBeforeDone = nil
	r.mu.Unlock()
	if before != nil {
		before()
	}
	r.mu.Lock()
	if !r.finished {
		r.finished = true
		r.finalStatus = status
		r.emptyCanceled = emptyCanceled
		r.finishedAt = time.Now().UTC()
		for id, ch := range r.subs {
			close(ch)
			delete(r.subs, id)
		}
		close(r.doneCh)
	}
	r.mu.Unlock()
}

func (r *runState) snapshotAndSubscribe(afterSeq int64) ([]bufferedEvent, <-chan bufferedEvent, func(), bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var backlog []bufferedEvent
	for _, ev := range r.events {
		if ev.seq > afterSeq {
			backlog = append(backlog, ev)
		}
	}
	if r.finished {
		return backlog, nil, func() {}, true
	}

	subID := r.nextSubID
	r.nextSubID++
	ch := make(chan bufferedEvent, 64)
	r.subs[subID] = ch
	unsub := func() {
		r.mu.Lock()
		if existing, ok := r.subs[subID]; ok {
			delete(r.subs, subID)
			close(existing)
		}
		r.mu.Unlock()
	}
	return backlog, ch, unsub, false
}

// Service orchestrates single-flight chat runs, SSE streaming, stop, regenerate, history pagination, and search.
type Service struct {
	store       store.Store
	bus         realtime.RealtimeBus
	cache       realtime.StateCache
	router      *llm.Router
	memSvc      *memory.Service
	usageSvc    *usage.Service
	assembler   *chatctx.Assembler
	registry    *agent.ToolRegistry
	middlewares []agent.Middleware
	nowFn       func() time.Time

	runsMu          sync.RWMutex
	runs            map[string]*runState
	unextractedTurn map[string]int // key: userID + ":" + botID
}

func NewService(
	st store.Store,
	bus realtime.RealtimeBus,
	cache realtime.StateCache,
	router *llm.Router,
	memSvc *memory.Service,
	usageSvc *usage.Service,
	assembler *chatctx.Assembler,
	middlewares ...agent.Middleware,
) *Service {
	registry := agent.NewToolRegistry(memory.NewInternalToolProvider(memSvc))
	return &Service{
		store:           st,
		bus:             bus,
		cache:           cache,
		router:          router,
		memSvc:          memSvc,
		usageSvc:        usageSvc,
		assembler:       assembler,
		registry:        registry,
		middlewares:     middlewares,
		nowFn:           time.Now,
		runs:            make(map[string]*runState),
		unextractedTurn: make(map[string]int),
	}
}

func (s *Service) SetNowFunc(fn func() time.Time) {
	s.nowFn = fn
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) SendMessage(ctx context.Context, userID, botID string, req protocol.SendMessageRequest) (protocol.SendMessageResponse, error) {
	content := strings.TrimSpace(req.Content)
	if content == "" {
		return protocol.SendMessageResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "message content is required")
	}

	bot, err := s.store.GetBotByID(ctx, userID, botID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SendMessageResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.SendMessageResponse{}, err
	}

	// Idempotent client_msg_id retry handling.
	clientMsgID := strings.TrimSpace(req.ClientMsgID)
	if clientMsgID != "" {
		if existingUser, err := s.store.GetMessageByClientID(ctx, userID, botID, clientMsgID); err == nil {
			resp := protocol.SendMessageResponse{
				UserMessage: s.enrichMessageDTO(ctx, existingUser),
			}
			// Find paired assistant message if present.
			if around, err := s.store.ListMessagesBySeqRange(ctx, userID, botID, existingUser.Seq, existingUser.Seq+5); err == nil {
				for _, m := range around {
					if m.ParentUserMessageID != nil && *m.ParentUserMessageID == existingUser.ID && m.Status != protocol.MessageStatusSuperseded {
						resp.AssistantMessage = s.enrichMessageDTO(ctx, m)
						break
					}
				}
			}
			if bot.ActiveRunID != nil {
				resp.RunID = *bot.ActiveRunID
			}
			return resp, nil
		}
	}

	// Validate optional reply_to_message_id belongs to this user & bot.
	var replyToID *string
	if req.ReplyToMessageID != nil && strings.TrimSpace(*req.ReplyToMessageID) != "" {
		rid := strings.TrimSpace(*req.ReplyToMessageID)
		if _, err := s.store.GetMessageByID(ctx, userID, botID, rid); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.SendMessageResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "reply_to_message_id not found in this bot")
			}
			return protocol.SendMessageResponse{}, err
		}
		replyToID = &rid
	}

	model, err := s.resolveBotModel(ctx, bot)
	if err != nil {
		return protocol.SendMessageResponse{}, err
	}

	runID := "run_" + uuid.NewString()
	if err := s.acquireSingleFlight(ctx, bot, runID); err != nil {
		return protocol.SendMessageResponse{}, err
	}

	var clientIDPtr *string
	if clientMsgID != "" {
		c := clientMsgID
		clientIDPtr = &c
	}

	now := s.now()
	userMsg, err := s.store.CreateMessage(ctx, store.Message{
		ID:               uuid.NewString(),
		BotID:            bot.ID,
		UserID:           userID,
		ClientMsgID:      clientIDPtr,
		Role:             protocol.MessageRoleUser,
		Content:          content,
		Status:           protocol.MessageStatusCompleted,
		ReplyToMessageID: replyToID,
		TokenCount:       store.EstimateTokens(content),
		CreatedAt:        now,
		UpdatedAt:        now,
	})
	if err != nil {
		s.releaseSingleFlight(context.Background(), userID, bot.ID, runID)
		return protocol.SendMessageResponse{}, err
	}

	parentID := userMsg.ID
	assistantPlaceholder, err := s.store.CreateMessage(ctx, store.Message{
		ID:                  uuid.NewString(),
		BotID:               bot.ID,
		UserID:              userID,
		Role:                protocol.MessageRoleAssistant,
		Content:             "",
		Status:              protocol.MessageStatusStreaming,
		ParentUserMessageID: &parentID,
		CreatedAt:           now,
		UpdatedAt:           now,
	})
	if err != nil {
		s.releaseSingleFlight(context.Background(), userID, bot.ID, runID)
		return protocol.SendMessageResponse{}, err
	}

	if err := s.store.UpdateBotActiveRun(ctx, userID, bot.ID, &runID); err != nil {
		s.releaseSingleFlight(context.Background(), userID, bot.ID, runID)
		return protocol.SendMessageResponse{}, err
	}
	userAt := userMsg.CreatedAt
	_ = s.store.UpdateBotLastMessage(ctx, userID, bot.ID, userMsg.Seq, &userAt, previewSnippet(userMsg.Content))

	userDTO := s.enrichMessageDTO(ctx, userMsg)
	asstDTO := s.enrichMessageDTO(ctx, assistantPlaceholder)

	seq := s.appendSyncEvent(ctx, userID, protocol.SyncEntityMessage, userMsg.ID, protocol.SyncOpUpsert, userDTO)
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventMessageCreated,
		UserID:    userID,
		ChangeSeq: seq,
		Data: protocol.MessageCreatedEventData{
			BotID:   bot.ID,
			Message: userDTO,
		},
	})
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:  protocol.UserEventRunStarted,
		UserID: userID,
		Data: protocol.RunStartedEventData{
			BotID:              bot.ID,
			RunID:              runID,
			AssistantMessageID: assistantPlaceholder.ID,
		},
	})

	s.launchRun(bot, model, userMsg, assistantPlaceholder, runID, false)

	return protocol.SendMessageResponse{
		UserMessage:      userDTO,
		AssistantMessage: asstDTO,
		RunID:            runID,
	}, nil
}

func (s *Service) RegenerateMessage(ctx context.Context, userID, botID, msgID string) (protocol.RegenerateResponse, error) {
	bot, err := s.store.GetBotByID(ctx, userID, botID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.RegenerateResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.RegenerateResponse{}, err
	}

	target, err := s.store.GetMessageByID(ctx, userID, botID, msgID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.RegenerateResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "message not found")
		}
		return protocol.RegenerateResponse{}, err
	}
	if target.Role != protocol.MessageRoleAssistant {
		return protocol.RegenerateResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrRegenerateNotLatest, "only assistant messages can be regenerated")
	}

	latest, err := s.store.GetLatestAssistantMessage(ctx, userID, botID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.RegenerateResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrRegenerateNotLatest, "no active assistant message to regenerate")
		}
		return protocol.RegenerateResponse{}, err
	}
	if latest.ID != target.ID {
		return protocol.RegenerateResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrRegenerateNotLatest, "only the latest assistant message can be regenerated")
	}

	if target.ParentUserMessageID == nil || *target.ParentUserMessageID == "" {
		return protocol.RegenerateResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "target assistant message has no parent user message")
	}
	parentUserMsg, err := s.store.GetMessageByID(ctx, userID, botID, *target.ParentUserMessageID)
	if err != nil {
		return protocol.RegenerateResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "parent user message not found")
	}

	model, err := s.resolveBotModel(ctx, bot)
	if err != nil {
		return protocol.RegenerateResponse{}, err
	}

	runID := "run_" + uuid.NewString()
	if err := s.acquireSingleFlight(ctx, bot, runID); err != nil {
		return protocol.RegenerateResponse{}, err
	}

	// Mark previous assistant response as superseded.
	target.Status = protocol.MessageStatusSuperseded
	target.UpdatedAt = s.now()
	if updatedTarget, err := s.store.UpdateMessage(ctx, target); err == nil {
		s.appendSyncEvent(ctx, userID, protocol.SyncEntityMessage, updatedTarget.ID, protocol.SyncOpUpsert, s.enrichMessageDTO(ctx, updatedTarget))
	}

	now := s.now()
	parentID := parentUserMsg.ID
	assistantPlaceholder, err := s.store.CreateMessage(ctx, store.Message{
		ID:                  uuid.NewString(),
		BotID:               bot.ID,
		UserID:              userID,
		Role:                protocol.MessageRoleAssistant,
		Content:             "",
		Status:              protocol.MessageStatusStreaming,
		ParentUserMessageID: &parentID,
		TopicSegmentID:      parentUserMsg.TopicSegmentID,
		CreatedAt:           now,
		UpdatedAt:           now,
	})
	if err != nil {
		s.releaseSingleFlight(context.Background(), userID, bot.ID, runID)
		return protocol.RegenerateResponse{}, err
	}

	if err := s.store.UpdateBotActiveRun(ctx, userID, bot.ID, &runID); err != nil {
		s.releaseSingleFlight(context.Background(), userID, bot.ID, runID)
		return protocol.RegenerateResponse{}, err
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:  protocol.UserEventRunStarted,
		UserID: userID,
		Data: protocol.RunStartedEventData{
			BotID:              bot.ID,
			RunID:              runID,
			AssistantMessageID: assistantPlaceholder.ID,
		},
	})

	s.launchRun(bot, model, parentUserMsg, assistantPlaceholder, runID, true)

	return protocol.RegenerateResponse{
		AssistantMessage: s.enrichMessageDTO(ctx, assistantPlaceholder),
		RunID:            runID,
	}, nil
}

func (s *Service) StopRun(ctx context.Context, userID, runID string) (protocol.StopRunResponse, error) {
	s.runsMu.RLock()
	rs, ok := s.runs[runID]
	s.runsMu.RUnlock()

	if !ok {
		return protocol.StopRunResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "run not found")
	}
	if rs.userID != userID {
		return protocol.StopRunResponse{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "run does not belong to current user")
	}

	if s.bus != nil {
		_ = s.bus.Publish(ctx, realtime.RunCancelChannel(runID), []byte("stop"))
	}
	rs.cancel()

	// Wait briefly for graceful finalization so empty_canceled / status is accurate.
	select {
	case <-rs.doneCh:
	case <-time.After(3 * time.Second):
	case <-ctx.Done():
	}

	rs.mu.Lock()
	status := rs.finalStatus
	emptyCanceled := rs.emptyCanceled
	if status == "" {
		status = protocol.MessageStatusStopped
	}
	rs.mu.Unlock()

	return protocol.StopRunResponse{
		RunID:         runID,
		Status:        status,
		EmptyCanceled: emptyCanceled,
	}, nil
}

func (s *Service) ListMessages(ctx context.Context, userID, botID string, beforeSeq, afterSeq, aroundSeq *int64, limit int) (protocol.ListMessagesResponse, error) {
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ListMessagesResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.ListMessagesResponse{}, err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	msgs, hasBefore, hasAfter, err := s.store.ListMessages(ctx, store.MessageListFilter{
		UserID:          userID,
		BotID:           botID,
		BeforeSeq:       beforeSeq,
		AfterSeq:        afterSeq,
		AroundSeq:       aroundSeq,
		Limit:           limit,
		ExcludeStatuses: []protocol.MessageStatus{protocol.MessageStatusSuperseded},
	})
	if err != nil {
		return protocol.ListMessagesResponse{}, err
	}

	dtos := make([]protocol.MessageDTO, 0, len(msgs))
	for _, m := range msgs {
		dtos = append(dtos, s.enrichMessageDTO(ctx, m))
	}
	return protocol.ListMessagesResponse{
		Messages:      dtos,
		HasMoreBefore: hasBefore,
		HasMoreAfter:  hasAfter,
	}, nil
}

func (s *Service) SearchMessages(ctx context.Context, userID string, botID *string, query string, limit int) (protocol.SearchMessagesResponse, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return protocol.SearchMessagesResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "search query q is required")
	}
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	hits, err := s.store.SearchMessages(ctx, userID, botID, q, limit)
	if err != nil {
		return protocol.SearchMessagesResponse{}, err
	}
	out := make([]protocol.SearchMessageHitDTO, 0, len(hits))
	for _, h := range hits {
		out = append(out, protocol.SearchMessageHitDTO{
			Message: s.enrichMessageDTO(ctx, h.Message),
			BotName: h.BotName,
			Snippet: previewSnippet(h.Message.Content),
		})
	}
	return protocol.SearchMessagesResponse{
		Query: q,
		Hits:  out,
	}, nil
}

func (s *Service) getRunForUser(userID, runID string) (*runState, error) {
	s.runsMu.RLock()
	rs, ok := s.runs[runID]
	s.runsMu.RUnlock()
	if !ok {
		return nil, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "run not found or expired")
	}
	if rs.userID != userID {
		return nil, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "run does not belong to current user")
	}
	return rs, nil
}

func (s *Service) resolveBotModel(ctx context.Context, bot store.Bot) (store.Model, error) {
	var mod store.Model
	var err error
	if bot.ModelID != nil && strings.TrimSpace(*bot.ModelID) != "" {
		mod, err = s.store.GetModelByID(ctx, strings.TrimSpace(*bot.ModelID))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return store.Model{}, httpx.NewError(http.StatusBadRequest, protocol.ErrModelDisabled, "configured bot model not found")
			}
			return store.Model{}, err
		}
	} else {
		def, err := s.store.GetDefaultModel(ctx)
		if err != nil {
			return store.Model{}, err
		}
		if def == nil {
			return store.Model{}, httpx.NewError(http.StatusBadRequest, protocol.ErrModelDisabled, "no enabled default model configured")
		}
		mod = *def
	}
	if !mod.IsEnabled {
		return store.Model{}, httpx.NewError(http.StatusBadRequest, protocol.ErrModelDisabled, "selected model is disabled")
	}
	return mod, nil
}

func (s *Service) acquireSingleFlight(ctx context.Context, bot store.Bot, runID string) error {
	if s.cache != nil {
		ok, err := s.cache.AcquireBotRunLock(ctx, bot.ID, runID, runLockTTL)
		if err != nil {
			return err
		}
		if !ok {
			return httpx.NewError(http.StatusConflict, protocol.ErrBotBusy, "this bot already has an active run in progress")
		}
	} else if bot.ActiveRunID != nil && *bot.ActiveRunID != "" {
		return httpx.NewError(http.StatusConflict, protocol.ErrBotBusy, "this bot already has an active run in progress")
	}
	return nil
}

func (s *Service) releaseSingleFlight(ctx context.Context, userID, botID, runID string) {
	_ = s.store.UpdateBotActiveRun(ctx, userID, botID, nil)
	if s.cache != nil {
		_ = s.cache.ReleaseBotRunLock(ctx, botID, runID)
	}
}

func (s *Service) launchRun(bot store.Bot, model store.Model, userMsg store.Message, assistantMsg store.Message, runID string, isRegenerate bool) {
	runCtx, cancel := context.WithCancel(context.Background())
	rs := newRunState(runID, bot.UserID, bot.ID, assistantMsg.ID, cancel)

	s.runsMu.Lock()
	s.pruneExpiredRunsLocked()
	s.runs[runID] = rs
	s.runsMu.Unlock()

	go s.executeRun(runCtx, rs, bot, model, userMsg, assistantMsg, isRegenerate)
}

func (s *Service) pruneExpiredRunsLocked() {
	cutoff := time.Now().UTC().Add(-completedRunRetainTTL)
	for id, rs := range s.runs {
		rs.mu.Lock()
		expired := rs.finished && !rs.finishedAt.IsZero() && rs.finishedAt.Before(cutoff)
		rs.mu.Unlock()
		if expired {
			delete(s.runs, id)
		}
	}
}

func (s *Service) executeRun(runCtx context.Context, rs *runState, bot store.Bot, model store.Model, userMsg store.Message, assistantMsg store.Message, isRegenerate bool) {
	bgCtx := context.Background()
	var releaseOnce sync.Once
	releaseLock := func() {
		releaseOnce.Do(func() {
			s.releaseSingleFlight(bgCtx, bot.UserID, bot.ID, rs.runID)
		})
	}
	rs.mu.Lock()
	rs.onBeforeDone = releaseLock
	rs.mu.Unlock()
	defer func() {
		rs.cancel()
		releaseLock()
	}()

	// Listen for cross-instance cancel signals on RealtimeBus.
	var cancelSub realtime.Subscription
	if s.bus != nil {
		if sub, err := s.bus.Subscribe(bgCtx, realtime.RunCancelChannel(rs.runID)); err == nil {
			cancelSub = sub
			go func() {
				defer sub.Close()
				select {
				case <-sub.Messages():
					rs.cancel()
				case <-runCtx.Done():
				}
			}()
		}
	}
	_ = cancelSub

	// Renew single-flight lock while the turn is running.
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

	publishEvent := func(evtType protocol.SSEEventType, data any) {
		be := rs.publish(evtType, data)
		if s.bus != nil {
			if raw, err := json.Marshal(be.envelope); err == nil {
				_ = s.bus.Publish(bgCtx, realtime.RunStreamChannel(rs.runID), raw)
			}
		}
	}

	// Step 1: Context Assembly (4-segment Prompt-Cache-friendly window).
	asmOut, err := s.assembler.Assemble(runCtx, chatctx.AssembleInput{
		UserID:       bot.UserID,
		Bot:          bot,
		Model:        model,
		UserMessage:  userMsg,
		Now:          s.now(),
		IsRegenerate: isRegenerate,
	})
	if err != nil {
		if runCtx.Err() != nil {
			s.finalizeEmptyCanceled(bgCtx, rs, bot, assistantMsg, publishEvent)
			return
		}
		s.finalizeFailed(bgCtx, rs, bot, assistantMsg, "", nil, nil, err, publishEvent)
		return
	}

	// Persist segment association onto user & assistant messages.
	if asmOut.SegmentID != "" {
		segID := asmOut.SegmentID
		if userMsg.TopicSegmentID == nil || *userMsg.TopicSegmentID == "" {
			userMsg.TopicSegmentID = &segID
			_, _ = s.store.UpdateMessage(bgCtx, userMsg)
		}
		assistantMsg.TopicSegmentID = &segID
	}

	// Step 2: Explicit memory command fallback for models with supports_tools=false.
	var preMemoryEvents []protocol.MemoryEventDTO
	if !model.SupportsTools && s.memSvc != nil {
		if evts, err := s.memSvc.ApplyExplicitFallback(runCtx, bot.UserID, bot.ID, userMsg.ID, userMsg.Content); err == nil {
			for _, ev := range evts {
				preMemoryEvents = append(preMemoryEvents, ev)
				publishEvent(protocol.SSEEventMemoryEvent, ev)
			}
		}
	}

	// Step 3: Run stateless Agent TurnExecutor (MaxSteps=2).
	usageHook := func(uCtx context.Context, execCtx agent.ExecutionContext, u llm.TokenUsage) (int64, error) {
		if s.usageSvc == nil {
			return 0, nil
		}
		bID := execCtx.BotID
		mID := execCtx.AssistantMessageID
		modID := execCtx.Model.ID
		entry, err := s.usageSvc.RecordUsage(uCtx, usage.RecordInput{
			UserID:           execCtx.UserID,
			BotID:            &bID,
			MessageID:        &mID,
			CallType:         protocol.CallTypeChatMain,
			ModelID:          &modID,
			Provider:         string(execCtx.Model.Provider),
			ModelName:        execCtx.Model.DisplayName,
			InputTokens:      u.InputTokens,
			CacheWriteTokens: u.CacheWriteTokens,
			CacheReadTokens:  u.CacheReadTokens,
			OutputTokens:     u.OutputTokens,
			PriceSnapshot: &usage.PriceSnapshot{
				InputMicros:      execCtx.Model.PriceInputMicros,
				CacheWriteMicros: execCtx.Model.PriceCacheWriteMicros,
				CacheReadMicros:  execCtx.Model.PriceCacheReadMicros,
				OutputMicros:     execCtx.Model.PriceOutputMicros,
			},
		})
		if err != nil {
			return 0, err
		}
		return entry.CostUSDMicros, nil
	}

	executor := agent.NewTurnExecutor(s.router, s.registry, usageHook, s.middlewares...)
	result, runErr := executor.Execute(runCtx, agent.TurnRequest{
		ExecCtx: agent.ExecutionContext{
			UserID:             bot.UserID,
			BotID:              bot.ID,
			RunID:              rs.runID,
			UserMessageID:      userMsg.ID,
			AssistantMessageID: assistantMsg.ID,
			Model:              model,
		},
		SystemPrefix: asmOut.SystemPrefix,
		Messages:     asmOut.Messages,
		MaxSteps:     2,
		RecallMeta:   asmOut.RecallMeta,
		OnEvent: func(evt agent.AgentEvent) {
			publishEvent(evt.Type, evt.Data)
		},
	})

	allMemEvents := append(preMemoryEvents, result.MemoryEvents...)

	// Step 4: Finalize message & broadcast terminal events.
	switch result.Status {
	case protocol.MessageStatusStopped:
		if result.EmptyCanceled {
			s.finalizeEmptyCanceled(bgCtx, rs, bot, assistantMsg, publishEvent)
			return
		}
		assistantMsg.Content = result.Content
		assistantMsg.Status = protocol.MessageStatusStopped
		assistantMsg.RecallMeta = asmOut.RecallMeta
		assistantMsg.MemoryEvents = allMemEvents
		assistantMsg.TokenCount = store.EstimateTokens(result.Content)
		assistantMsg.UpdatedAt = s.now()
		updated, err := s.store.UpdateMessage(bgCtx, assistantMsg)
		if err == nil {
			assistantMsg = updated
		}
		at := assistantMsg.UpdatedAt
		preview := previewSnippet(assistantMsg.Content)
		_ = s.store.UpdateBotLastMessage(bgCtx, bot.UserID, bot.ID, assistantMsg.Seq, &at, preview)

		dto := s.enrichMessageDTO(bgCtx, assistantMsg)
		seq := s.appendSyncEvent(bgCtx, bot.UserID, protocol.SyncEntityMessage, assistantMsg.ID, protocol.SyncOpUpsert, dto)
		publishEvent(protocol.SSEEventStopped, protocol.SSEStoppedPayload{
			Message:       &dto,
			EmptyCanceled: false,
		})
		rs.markFinished(protocol.MessageStatusStopped, false)

		_ = realtime.PublishUserEvent(bgCtx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventMessageCreated,
			UserID:    bot.UserID,
			ChangeSeq: seq,
			Data: protocol.MessageCreatedEventData{
				BotID:   bot.ID,
				Message: dto,
			},
		})
		_ = realtime.PublishUserEvent(bgCtx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventRunFinished,
			UserID:    bot.UserID,
			ChangeSeq: seq,
			Data: protocol.RunFinishedEventData{
				BotID:              bot.ID,
				RunID:              rs.runID,
				AssistantMessageID: assistantMsg.ID,
				Status:             protocol.MessageStatusStopped,
				Preview:            preview,
			},
		})

	case protocol.MessageStatusCompleted:
		assistantMsg.Content = result.Content
		assistantMsg.Status = protocol.MessageStatusCompleted
		assistantMsg.RecallMeta = asmOut.RecallMeta
		assistantMsg.MemoryEvents = allMemEvents
		assistantMsg.TokenCount = store.EstimateTokens(result.Content)
		assistantMsg.UpdatedAt = s.now()
		updated, err := s.store.UpdateMessage(bgCtx, assistantMsg)
		if err == nil {
			assistantMsg = updated
		}
		at := assistantMsg.UpdatedAt
		preview := previewSnippet(assistantMsg.Content)
		_ = s.store.UpdateBotLastMessage(bgCtx, bot.UserID, bot.ID, assistantMsg.Seq, &at, preview)

		dto := s.enrichMessageDTO(bgCtx, assistantMsg)
		seq := s.appendSyncEvent(bgCtx, bot.UserID, protocol.SyncEntityMessage, assistantMsg.ID, protocol.SyncOpUpsert, dto)
		publishEvent(protocol.SSEEventDone, protocol.SSEDonePayload{
			Message: dto,
		})
		rs.markFinished(protocol.MessageStatusCompleted, false)

		_ = realtime.PublishUserEvent(bgCtx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventMessageCreated,
			UserID:    bot.UserID,
			ChangeSeq: seq,
			Data: protocol.MessageCreatedEventData{
				BotID:   bot.ID,
				Message: dto,
			},
		})
		_ = realtime.PublishUserEvent(bgCtx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventRunFinished,
			UserID:    bot.UserID,
			ChangeSeq: seq,
			Data: protocol.RunFinishedEventData{
				BotID:              bot.ID,
				RunID:              rs.runID,
				AssistantMessageID: assistantMsg.ID,
				Status:             protocol.MessageStatusCompleted,
				Preview:            preview,
			},
		})

		// Schedule asynchronous memory_extract job (3m debounce or immediate on >= 6 turns / topic switch).
		if bot.AutoMemoryEnabled {
			s.scheduleMemoryExtract(bgCtx, bot.UserID, bot.ID, asmOut.TopicSwitched)
		}

	default:
		if runErr == nil {
			runErr = errors.New("chat execution failed")
		}
		s.finalizeFailed(bgCtx, rs, bot, assistantMsg, result.Content, asmOut.RecallMeta, allMemEvents, runErr, publishEvent)
	}
}

func (s *Service) finalizeEmptyCanceled(
	ctx context.Context,
	rs *runState,
	bot store.Bot,
	assistantMsg store.Message,
	publishEvent func(protocol.SSEEventType, any),
) {
	// 0-char cancel: delete streaming placeholder so no empty AI bubble remains; user message stays intact.
	_ = s.store.DeleteMessage(ctx, bot.UserID, bot.ID, assistantMsg.ID)
	seq := s.appendSyncEvent(ctx, bot.UserID, protocol.SyncEntityMessage, assistantMsg.ID, protocol.SyncOpDelete, map[string]string{"id": assistantMsg.ID, "bot_id": bot.ID})

	publishEvent(protocol.SSEEventStopped, protocol.SSEStoppedPayload{
		Message:       nil,
		EmptyCanceled: true,
	})
	rs.markFinished(protocol.MessageStatusStopped, true)

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventRunFinished,
		UserID:    bot.UserID,
		ChangeSeq: seq,
		Data: protocol.RunFinishedEventData{
			BotID:  bot.ID,
			RunID:  rs.runID,
			Status: protocol.MessageStatusStopped,
		},
	})
}

func (s *Service) finalizeFailed(
	ctx context.Context,
	rs *runState,
	bot store.Bot,
	assistantMsg store.Message,
	partialContent string,
	recallMeta *protocol.RecallMetaDTO,
	memEvents []protocol.MemoryEventDTO,
	runErr error,
	publishEvent func(protocol.SSEEventType, any),
) {
	assistantMsg.Content = partialContent
	assistantMsg.Status = protocol.MessageStatusFailed
	assistantMsg.RecallMeta = recallMeta
	assistantMsg.MemoryEvents = memEvents
	assistantMsg.UpdatedAt = s.now()
	if updated, err := s.store.UpdateMessage(ctx, assistantMsg); err == nil {
		assistantMsg = updated
	}
	dto := s.enrichMessageDTO(ctx, assistantMsg)
	seq := s.appendSyncEvent(ctx, bot.UserID, protocol.SyncEntityMessage, assistantMsg.ID, protocol.SyncOpUpsert, dto)

	// Ensure at least one terminal error event was published on the SSE stream.
	rs.mu.Lock()
	hasErrorEvt := false
	for _, ev := range rs.events {
		if ev.envelope.Event == protocol.SSEEventError {
			hasErrorEvt = true
			break
		}
	}
	rs.mu.Unlock()
	if !hasErrorEvt {
		publishEvent(protocol.SSEEventError, protocol.SSEErrorPayload{
			Code:      protocol.ErrInternal,
			Message:   runErr.Error(),
			Retryable: true,
		})
	}
	rs.markFinished(protocol.MessageStatusFailed, false)

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventRunFinished,
		UserID:    bot.UserID,
		ChangeSeq: seq,
		Data: protocol.RunFinishedEventData{
			BotID:              bot.ID,
			RunID:              rs.runID,
			AssistantMessageID: assistantMsg.ID,
			Status:             protocol.MessageStatusFailed,
		},
	})
}

func (s *Service) scheduleMemoryExtract(ctx context.Context, userID, botID string, immediate bool) {
	key := userID + ":" + botID
	s.runsMu.Lock()
	s.unextractedTurn[key]++
	count := s.unextractedTurn[key]
	if count >= memoryExtractTurnTrigger || immediate {
		immediate = true
		s.unextractedTurn[key] = 0
	}
	s.runsMu.Unlock()

	now := s.now()
	runAfter := now.Add(memoryExtractDebounce)
	if immediate {
		runAfter = now
	}
	payload, _ := json.Marshal(map[string]string{
		"user_id": userID,
		"bot_id":  botID,
	})
	_, _ = s.store.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: fmt.Sprintf("memory_extract:%s:%s", userID, botID),
		Payload:   payload,
		RunAfter:  runAfter,
	})
}

func (s *Service) enrichMessageDTO(ctx context.Context, m store.Message) protocol.MessageDTO {
	dto := m.ToDTO()
	if m.ReplyToMessageID != nil && *m.ReplyToMessageID != "" {
		if quoted, err := s.store.GetMessageByID(ctx, m.UserID, m.BotID, *m.ReplyToMessageID); err == nil {
			dto.ReplyToPreview = &protocol.QuoteReplyPreviewDTO{
				MessageID: quoted.ID,
				Seq:       quoted.Seq,
				Role:      quoted.Role,
				Snippet:   previewSnippet(quoted.Content),
				CreatedAt: quoted.CreatedAt,
			}
		}
	}
	return dto
}

func (s *Service) appendSyncEvent(ctx context.Context, userID string, entityType protocol.SyncEntityType, entityID string, op protocol.SyncOp, payload any) int64 {
	raw, _ := json.Marshal(payload)
	seq, _ := s.store.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     userID,
		EntityType: entityType,
		EntityID:   entityID,
		Op:         op,
		Payload:    raw,
	})
	return seq
}

func previewSnippet(content string) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(content)), " ")
	if utf8.RuneCountInString(s) <= 120 {
		return s
	}
	runes := []rune(s)
	return string(runes[:120]) + "..."
}
