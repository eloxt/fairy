package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/clienttools"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/push"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
	"github.com/eloxt/fairy/shared/textutil"
)

const (
	runLockTTL               = 2 * time.Minute
	runLockRenewInterval     = 30 * time.Second
	memoryExtractDebounce    = 3 * time.Minute
	memoryExtractTurnTrigger = 6
	completedRunRetainTTL    = 10 * time.Minute
	trackBNoToolsUserMessage = "当前对话模型不支持查阅此类文档，请切换支持工具调用的模型后再试"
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
	latestStatus  *bufferedEvent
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
	if evtType == protocol.SSEEventStatus {
		// Transient status: keep only the latest active status for in-flight reconnects, never persist in replay history.
		if p, ok := data.(protocol.SSEStatusPayload); ok && strings.TrimSpace(p.Text) == "" {
			r.latestStatus = nil
		} else {
			cp := be
			r.latestStatus = &cp
		}
	} else {
		if evtType == protocol.SSEEventDelta || evtType == protocol.SSEEventMessageBubble || isTerminalSSEEvent(evtType) {
			r.latestStatus = nil
		}
		r.events = append(r.events, be)
	}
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
		r.latestStatus = nil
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
	if !r.finished && r.latestStatus != nil && r.latestStatus.seq > afterSeq {
		backlog = append(backlog, *r.latestStatus)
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

// ClientToolsHub resolves live desktop presence and dispatches cancel/QR/epoch signals over WS/PubSub.
type ClientToolsHub interface {
	GetPresence(ctx context.Context, userID, clientInstanceID string) (*clienttools.PresenceRecord, error)
	ListUserDevices(ctx context.Context, userID string) ([]protocol.ClientDeviceDTO, error)
	CancelTool(ctx context.Context, userID, clientInstanceID, callID, approvalID, reason string) error
	RequestBrowserQR(ctx context.Context, userID, clientInstanceID string, req protocol.WSBrowserQRRequestPayload, timeout time.Duration) (protocol.WSBrowserQRResponsePayload, error)
	GetBrowserSessionEpoch(userID, clientInstanceID string) int
	UpdateBrowserSessionEpoch(userID, clientInstanceID string, epoch int) int
	CancelInFlightBrowserTools(ctx context.Context, userID, clientInstanceID, reason string) int
}

// ClientApprovedToolExecutor executes approved client-targeted write tools via Hub.
type ClientApprovedToolExecutor interface {
	ExecuteApprovedClientTool(
		ctx context.Context,
		approval store.ToolApproval,
		rawArgs json.RawMessage,
		onProgress func(protocol.WSToolProgressPayload),
	) (agent.ToolExecutionResult, error)
}

type inFlightApproval struct {
	cancel           context.CancelFunc
	userID           string
	clientInstanceID string
	callID           string
	stopped          atomic.Bool
}

// Service orchestrates single-flight chat runs, SSE streaming, stop, retry, history pagination, search, and write approvals.
type Service struct {
	store              store.Store
	bus                realtime.RealtimeBus
	cache              realtime.StateCache
	router             *llm.Router
	memSvc             *memory.Service
	usageSvc           *usage.Service
	assembler          *chatctx.Assembler
	registry           *agent.ToolRegistry
	overflowMgr        *agent.OverflowManager
	prefixDiagCache    *agent.PrefixDiagCache
	middlewares        []agent.Middleware
	secretKey          string
	approvedToolExec   ApprovedToolExecutor
	clientToolsHub     ClientToolsHub
	clientApprovedExec ClientApprovedToolExecutor
	pushDispatcher     *push.Dispatcher
	skillsProv         SkillsTurnProvider
	legacyEagerTools   bool
	nowMu              sync.RWMutex
	nowFn              func() time.Time

	activeApprovalsMu sync.Mutex
	activeApprovals   map[string]*inFlightApproval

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
	overflowMgr := agent.NewOverflowManager(st)
	registry := agent.NewToolRegistry(
		agent.NewSendMessageProvider(),
		agent.NewToolSearchProvider(st, router, cache, usageSvc),
		agent.NewOverflowToolProvider(overflowMgr),
		memory.NewInternalToolProvider(memSvc),
		agent.NewConversationSearchProvider(st, router),
	)
	svc := &Service{
		store:           st,
		bus:             bus,
		cache:           cache,
		router:          router,
		memSvc:          memSvc,
		usageSvc:        usageSvc,
		assembler:       assembler,
		registry:        registry,
		overflowMgr:     overflowMgr,
		prefixDiagCache: agent.NewPrefixDiagCache(agent.DefaultPrefixDiagCacheCapacity),
		middlewares:     middlewares,
		nowFn:           time.Now,
		activeApprovals: make(map[string]*inFlightApproval),
		runs:            make(map[string]*runState),
		unextractedTurn: make(map[string]int),
	}
	if assembler != nil && cache != nil {
		assembler.SetStateCache(cache)
	}
	registry.Register(newVerbalApprovalToolProvider(svc))
	return svc
}

// ToolRegistry exposes the service's registered tool registry for read-only catalog inspection.
func (s *Service) ToolRegistry() *agent.ToolRegistry {
	return s.registry
}

// SetClientToolsHub attaches the WebSocket client tools hub for live presence & cancellation.
func (s *Service) SetClientToolsHub(hub ClientToolsHub) {
	s.clientToolsHub = hub
}

// CloseTopicSegment explicitly closes the current open topic segment (manual New Topic / Clear),
// enqueues background topic compaction, and resets the KV prefix diagnostic cache for this bot.
func (s *Service) CloseTopicSegment(ctx context.Context, userID, botID string) (*store.TopicSegment, error) {
	if s.prefixDiagCache != nil {
		s.prefixDiagCache.Delete(userID, botID)
	}
	if s.assembler == nil {
		return nil, nil
	}
	return s.assembler.CloseTopicSegment(ctx, userID, botID, s.now())
}

// SetClientApprovedToolExecutor attaches the executor for approved client-targeted write tools.
func (s *Service) SetClientApprovedToolExecutor(exec ClientApprovedToolExecutor) {
	s.clientApprovedExec = exec
}

// SkillsTurnProvider resolves the L1 <available_skills> block and active skill count for a turn.
type SkillsTurnProvider interface {
	ResolveSkillsBlockForTurn(ctx context.Context, userID, botID, currentUserMessage string) (string, int, error)
}

// SetSkillsProvider attaches the V4.5 Skills service for turn-level L1 injection and skill_read preloading.
func (s *Service) SetSkillsProvider(p SkillsTurnProvider) {
	s.skillsProv = p
}

// SetPushDispatcher attaches the asynchronous mobile push dispatcher.
func (s *Service) SetPushDispatcher(d *push.Dispatcher) {
	s.pushDispatcher = d
}

type resolvedClientRouting struct {
	InstanceID               string
	Online                   bool
	Platform                 string
	DeviceName               string
	Capabilities             *protocol.ClientCapabilitiesDTO
	RoutingNotice            string
	DesktopSelectionRequired bool
	OnlineDesktopCount       int
}

func (s *Service) resolveClientPresence(ctx context.Context, bot store.Bot, clientInstanceID string) (string, bool, string, *protocol.ClientCapabilitiesDTO) {
	instID := strings.TrimSpace(clientInstanceID)
	if instID == "" || s.clientToolsHub == nil {
		return instID, false, "", nil
	}
	rec, err := s.clientToolsHub.GetPresence(ctx, bot.UserID, instID)
	if err != nil || rec == nil {
		return instID, false, "", nil
	}
	caps := rec.Capabilities
	return instID, true, caps.Platform, &caps
}

// resolveClientPresenceForTurn implements the S1-S6 cross-device routing matrix:
//   - S1: desktop caller with header instance ID -> strict local device lookup (zero behavior change)
//   - S2: target == "none" -> cloud-only
//   - S3: explicit target != "" -> strict user-scoped lookup, no silent drift to another device
//   - S4: mobile caller (empty header & empty target) + 1 online desktop -> auto-bridge
//   - S5: mobile caller + >=2 online desktops -> refuse blind guess, mount zero local tools, return selection notice
//   - S6: 0 online desktops -> cloud-only
func (s *Service) resolveClientPresenceForTurn(ctx context.Context, bot store.Bot, callerHeaderInstID, targetInstID string) resolvedClientRouting {
	if s.clientToolsHub == nil {
		return resolvedClientRouting{}
	}
	caller := strings.TrimSpace(callerHeaderInstID)
	target := strings.TrimSpace(targetInstID)

	// S2: explicit cloud-only opt-out.
	if strings.EqualFold(target, "none") {
		return resolvedClientRouting{}
	}

	// S3: explicit target desktop instance ID (strict user-scoped lookup, never drifts).
	if target != "" {
		if !clienttools.ValidateInstanceID(target) {
			return resolvedClientRouting{
				Online:        false,
				RoutingNotice: "用户指定的目标桌面电脑标识无效，本轮仅可使用云端能力。",
			}
		}
		rec, err := s.clientToolsHub.GetPresence(ctx, bot.UserID, target)
		if err != nil || rec == nil {
			return resolvedClientRouting{
				Online:        false,
				RoutingNotice: "用户指定的桌面电脑当前已离线或不可用，本轮未挂载任何电脑本地工具。如用户要求操作该电脑，请直接告知该电脑当前离线。",
			}
		}
		caps := rec.Capabilities
		return resolvedClientRouting{
			InstanceID:   target,
			Online:       true,
			Platform:     caps.Platform,
			DeviceName:   rec.EffectiveDeviceNameForLocale(httpx.LocaleFromContext(ctx)),
			Capabilities: &caps,
		}
	}

	// S1: desktop caller with local X-Fairy-Client-Instance-ID header.
	if caller != "" {
		rec, err := s.clientToolsHub.GetPresence(ctx, bot.UserID, caller)
		if err != nil || rec == nil {
			return resolvedClientRouting{InstanceID: caller, Online: false}
		}
		caps := rec.Capabilities
		return resolvedClientRouting{
			InstanceID:   caller,
			Online:       true,
			Platform:     caps.Platform,
			DeviceName:   rec.EffectiveDeviceNameForLocale(httpx.LocaleFromContext(ctx)),
			Capabilities: &caps,
		}
	}

	// S4 / S5 / S6: mobile or remote caller without explicit target.
	devices, err := s.clientToolsHub.ListUserDevices(ctx, bot.UserID)
	if err != nil || len(devices) == 0 {
		return resolvedClientRouting{}
	}
	if len(devices) == 1 {
		rec, getErr := s.clientToolsHub.GetPresence(ctx, bot.UserID, devices[0].InstanceID)
		if getErr != nil || rec == nil {
			return resolvedClientRouting{}
		}
		caps := rec.Capabilities
		return resolvedClientRouting{
			InstanceID:         devices[0].InstanceID,
			Online:             true,
			Platform:           caps.Platform,
			DeviceName:         rec.EffectiveDeviceNameForLocale(httpx.LocaleFromContext(ctx)),
			Capabilities:       &caps,
			OnlineDesktopCount: 1,
		}
	}

	// S5: >= 2 online desktops without explicit selection -> refuse blind guess.
	names := make([]string, 0, len(devices))
	for _, dev := range devices {
		if n := strings.TrimSpace(dev.DeviceName); n != "" {
			names = append(names, n)
		}
	}
	notice := fmt.Sprintf("用户当前有 %d 台在线电脑（%s），但尚未指定要操作哪一台。出于安全考虑，本轮未挂载任何电脑本地工具。如果用户需要操作电脑上的文件、命令、截屏或剪贴板，请提醒用户在顶栏选择目标电脑后再试。", len(devices), strings.Join(names, "、"))
	return resolvedClientRouting{
		Online:                   false,
		RoutingNotice:            notice,
		DesktopSelectionRequired: true,
		OnlineDesktopCount:       len(devices),
	}
}

// SetLegacyEagerTools enables pre-V2.4 eager tool exposure ONLY for legacy test suites.
func (s *Service) SetLegacyEagerTools(enabled bool) {
	s.legacyEagerTools = enabled
}

// OverflowManager returns the service's overflow blob manager.
func (s *Service) OverflowManager() *agent.OverflowManager {
	return s.overflowMgr
}

func (s *Service) SetNowFunc(fn func() time.Time) {
	s.nowMu.Lock()
	s.nowFn = fn
	s.nowMu.Unlock()
}

func (s *Service) now() time.Time {
	s.nowMu.RLock()
	fn := s.nowFn
	s.nowMu.RUnlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) SendMessage(ctx context.Context, userID, botID string, req protocol.SendMessageRequest) (protocol.SendMessageResponse, error) {
	return s.sendMessageWithOptions(ctx, userID, botID, req, false)
}

// SendScheduledMessage dispatches a due one-shot scheduled send under strict unattended
// security boundaries: write tools enforce depth-approval (never silently executing non-readonly
// MCP tools), verbal approval is structurally disabled, schedule mutation tools are blocked,
// and approval cards receive the 2-hour unattended TTL.
func (s *Service) SendScheduledMessage(ctx context.Context, userID, botID string, req protocol.SendMessageRequest) (protocol.SendMessageResponse, error) {
	return s.sendMessageWithOptions(ctx, userID, botID, req, true)
}

func (s *Service) sendMessageWithOptions(ctx context.Context, userID, botID string, req protocol.SendMessageRequest, unattended bool) (protocol.SendMessageResponse, error) {
	// Unattended / scheduled sends must never accept or forward ephemeral desktop context.
	if unattended {
		req.EphemeralContext = nil
	}
	content := strings.TrimSpace(req.Content)
	attIDs, err := normalizeAttachmentIDs(req.AttachmentIDs)
	if err != nil {
		return protocol.SendMessageResponse{}, err
	}
	ephemeralCtx, err := chatctx.ValidateAndSanitizeEphemeralContext(req.EphemeralContext)
	if err != nil {
		return protocol.SendMessageResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, err.Error())
	}
	if content == "" && len(attIDs) == 0 && !ephemeralCtx.HasScreenshot() {
		return protocol.SendMessageResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "message content or attachments is required")
	}

	bot, err := s.store.GetBotByID(ctx, userID, botID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SendMessageResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.SendMessageResponse{}, err
	}

	// Validate optional client_msg_id is a valid UUID before querying storage.
	clientMsgID := strings.TrimSpace(req.ClientMsgID)
	if clientMsgID != "" {
		if _, err := uuid.Parse(clientMsgID); err != nil {
			return protocol.SendMessageResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "client_msg_id must be a valid UUID")
		}
		if existingUser, err := s.store.GetMessageByClientID(ctx, userID, botID, clientMsgID); err == nil {
			resp := protocol.SendMessageResponse{
				UserMessage: s.enrichMessageDTO(ctx, existingUser),
			}
			// Find paired visible assistant bubble if already delivered.
			if turnMsgs, err := s.store.ListTurnAssistantMessages(ctx, userID, botID, existingUser.ID); err == nil {
				for _, m := range turnMsgs {
					if m.Status != protocol.MessageStatusSuperseded && !m.IsCarrier {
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

	// Validate optional reply_to_message_id belongs to this user & bot and is not a system_event.
	var replyToID *string
	if req.ReplyToMessageID != nil && strings.TrimSpace(*req.ReplyToMessageID) != "" {
		rid := strings.TrimSpace(*req.ReplyToMessageID)
		quoted, err := s.store.GetMessageByID(ctx, userID, botID, rid)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.SendMessageResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "reply_to_message_id not found in this bot")
			}
			return protocol.SendMessageResponse{}, err
		}
		if quoted.Role == protocol.MessageRoleSystemEvent {
			return protocol.SendMessageResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "system_event messages cannot be quoted")
		}
		replyToID = &rid
	}

	model, err := s.resolveBotModel(ctx, bot)
	if err != nil {
		return protocol.SendMessageResponse{}, err
	}

	// Validate pending attachments ownership & model vision capability before acquiring single-flight lock.
	if len(attIDs) > 0 {
		pendingAtts, err := s.store.ListAttachmentsByIDs(ctx, userID, attIDs)
		if err != nil {
			return protocol.SendMessageResponse{}, err
		}
		if len(pendingAtts) != len(attIDs) {
			return protocol.SendMessageResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "attachment not found")
		}
		for _, att := range pendingAtts {
			if att.BotID != bot.ID {
				return protocol.SendMessageResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "attachment does not belong to this bot")
			}
			if att.Status != protocol.AttachmentStatusPending {
				return protocol.SendMessageResponse{}, httpx.NewError(http.StatusConflict, protocol.ErrConflict, "attachment is already attached or unavailable")
			}
		}
		if err := validateModelVisionForAttachments(model, pendingAtts); err != nil {
			return protocol.SendMessageResponse{}, err
		}
	}

	runID := uuid.NewString()
	if err := s.acquireSingleFlight(ctx, bot, runID); err != nil {
		return protocol.SendMessageResponse{}, err
	}

	var clientIDPtr *string
	if clientMsgID != "" {
		c := clientMsgID
		clientIDPtr = &c
	}

	clientInstanceID := strings.TrimSpace(req.ClientInstanceID)
	if clientInstanceID == "" {
		clientInstanceID = ClientInstanceIDFromContext(ctx)
	}

	type convergedQuestionEvent struct {
		seq       int64
		botID     string
		messageID string
		dto       protocol.ToolQuestionDTO
	}
	type closedMsgEvent struct {
		seq int64
		dto protocol.MessageDTO
	}

	now := s.now()
	headerTZ := strings.TrimSpace(ClientTimezoneFromContext(ctx))
	userTZ := ""
	if u, uErr := s.store.GetUserByID(ctx, userID); uErr == nil {
		userTZ = strings.TrimSpace(u.Timezone)
		if headerTZ != "" {
			if _, tzErr := time.LoadLocation(headerTZ); tzErr == nil && headerTZ != userTZ {
				_ = s.store.UpdateUserTimezone(ctx, userID, headerTZ)
				userTZ = headerTZ
			}
		}
	}
	effectiveTZ := chatctx.ResolveTimezone(headerTZ, userTZ)
	frozenClues := chatctx.ExtractTimeClues(content, now, effectiveTZ)

	var (
		userMsg                 store.Message
		userDTO                 protocol.MessageDTO
		seq                     int64
		convergedQuestions      []store.ToolQuestion
		convergedQuestionEvents []convergedQuestionEvent
		closedQuestionMsgEvents []closedMsgEvent
	)
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var txErr error
		userMsg, txErr = tx.CreateMessage(ctx, store.Message{
			ID:               uuid.NewString(),
			BotID:            bot.ID,
			UserID:           userID,
			ClientMsgID:      clientIDPtr,
			Role:             protocol.MessageRoleUser,
			Content:          content,
			Status:           protocol.MessageStatusCompleted,
			ReplyToMessageID: replyToID,
			TokenCount:       store.EstimateTokens(content),
			SentTimezone:     effectiveTZ,
			TimeClues:        frozenClues,
			CreatedAt:        now,
			UpdatedAt:        now,
		})
		if txErr != nil {
			return txErr
		}

		// V2.4-B Path B: converge any pending ask_user_question cards on this bot as answered_by_message.
		convergedQuestions, txErr = tx.MarkPendingToolQuestionsAnsweredByMessage(ctx, userID, bot.ID, userMsg.ID, now)
		if txErr != nil {
			return txErr
		}
		closedMsgIDs := make(map[string]struct{})
		for _, qRow := range convergedQuestions {
			qDTO := qRow.ToDTO()
			rawQ, _ := json.Marshal(qDTO)
			qSeq, qErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     userID,
				EntityType: protocol.SyncEntityQuestion,
				EntityID:   qRow.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    rawQ,
			})
			if qErr != nil {
				return qErr
			}
			convergedQuestionEvents = append(convergedQuestionEvents, convergedQuestionEvent{
				seq:       qSeq,
				botID:     qRow.BotID,
				messageID: qRow.MessageID,
				dto:       qDTO,
			})
			if _, seen := closedMsgIDs[qRow.MessageID]; !seen {
				closedMsgIDs[qRow.MessageID] = struct{}{}
				if prevMsg, mErr := tx.GetMessageByID(ctx, userID, bot.ID, qRow.MessageID); mErr == nil && prevMsg.Status == protocol.MessageStatusAwaitingQuestion {
					prevMsg.Status = protocol.MessageStatusCompleted
					prevMsg.UpdatedAt = now
					if updatedPrev, uErr := tx.UpdateMessage(ctx, prevMsg); uErr == nil {
						prevDTO := s.enrichMessageDTOWithStore(ctx, tx, updatedPrev)
						rawPrev, _ := json.Marshal(prevDTO)
						if pSeq, pErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
							UserID:     userID,
							EntityType: protocol.SyncEntityMessage,
							EntityID:   updatedPrev.ID,
							Op:         protocol.SyncOpUpsert,
							Payload:    rawPrev,
						}); pErr == nil {
							closedQuestionMsgEvents = append(closedQuestionMsgEvents, closedMsgEvent{seq: pSeq, dto: prevDTO})
						}
					}
				}
			}
		}

		var boundAtts []store.Attachment
		if len(attIDs) > 0 {
			boundAtts, txErr = tx.BindAttachmentsToMessage(ctx, userID, bot.ID, userMsg.ID, attIDs)
			if txErr != nil {
				if errors.Is(txErr, store.ErrNotFound) {
					return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "attachment not found")
				}
				if errors.Is(txErr, store.ErrConflict) {
					return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "attachment is already attached or unavailable")
				}
				return txErr
			}
		}

		if txErr = tx.UpdateBotActiveRun(ctx, userID, bot.ID, &runID); txErr != nil {
			return txErr
		}
		userAt := userMsg.CreatedAt
		preview := buildMessagePreview(userMsg.Content, boundAtts)
		if preview == "" && ephemeralCtx.HasScreenshot() {
			preview = "[当前画面]"
		}
		if txErr = tx.UpdateBotLastMessage(ctx, userID, bot.ID, userMsg.Seq, &userAt, preview); txErr != nil {
			return txErr
		}

		userDTO = s.enrichMessageDTOWithStore(ctx, tx, userMsg)
		rawUser, _ := json.Marshal(userDTO)
		seq, txErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityMessage,
			EntityID:   userMsg.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    rawUser,
		})
		return txErr
	})
	if err != nil {
		s.releaseSingleFlight(context.Background(), userID, bot.ID, runID)
		return protocol.SendMessageResponse{}, err
	}
	for _, ev := range convergedQuestionEvents {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventQuestionUpdated,
			UserID:    userID,
			ChangeSeq: ev.seq,
			Data: protocol.QuestionUpdatedEventData{
				BotID:     ev.botID,
				MessageID: ev.messageID,
				Question:  ev.dto,
			},
		})
	}
	for _, ev := range closedQuestionMsgEvents {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventMessageCreated,
			UserID:    userID,
			ChangeSeq: ev.seq,
			Data: protocol.MessageCreatedEventData{
				BotID:   bot.ID,
				Message: ev.dto,
			},
		})
	}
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
			UserMessageID:      userMsg.ID,
			AssistantMessageID: "",
		},
	})

	var routing resolvedClientRouting
	if unattended {
		ephemeralCtx = nil
	} else {
		routing = s.resolveClientPresenceForTurn(ctx, bot, clientInstanceID, req.TargetClientInstanceID)
	}
	s.launchRun(bot, model, userMsg, runID, false, effectiveTZ, ClientTimezoneFromContext(ctx), httpx.LocaleFromContext(ctx), routing, convergedQuestions, ephemeralCtx, unattended)

	return protocol.SendMessageResponse{
		UserMessage:              userDTO,
		RunID:                    runID,
		DesktopSelectionRequired: routing.DesktopSelectionRequired,
		OnlineDesktopCount:       routing.OnlineDesktopCount,
	}, nil
}

func (s *Service) isRunInterruptedOrFailed(ctx context.Context, runID string) bool {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return false
	}
	s.runsMu.RLock()
	rs, ok := s.runs[runID]
	s.runsMu.RUnlock()
	if ok {
		rs.mu.Lock()
		st := rs.finalStatus
		rs.mu.Unlock()
		return st == protocol.MessageStatusStopped || st == protocol.MessageStatusFailed
	}
	if s.cache != nil {
		if meta, found, err := s.cache.GetRunMeta(ctx, runID); err == nil && found && meta != nil {
			return meta.FinalStatus == protocol.MessageStatusStopped || meta.FinalStatus == protocol.MessageStatusFailed
		}
	}
	return false
}

func (s *Service) isMessageTurnInterruptedOrFailed(ctx context.Context, msg store.Message) bool {
	switch strings.TrimSpace(msg.TurnOutcome) {
	case string(protocol.MessageStatusStopped), string(protocol.MessageStatusFailed):
		return true
	}
	return s.isRunInterruptedOrFailed(ctx, derefString(msg.RunID))
}

// RetryMessage retries generating an assistant reply for the bot's latest user turn
// (accepting either the user message ID or any assistant bubble/carrier ID belonging to that turn),
// atomically superseding all prior assistant bubbles/carriers of that turn without inserting a duplicate user message.
func (s *Service) RetryMessage(ctx context.Context, userID, botID, targetMsgID string) (protocol.SendMessageResponse, error) {
	bot, err := s.store.GetBotByID(ctx, userID, botID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SendMessageResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.SendMessageResponse{}, err
	}

	targetMsg, err := s.store.GetMessageByID(ctx, userID, botID, targetMsgID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SendMessageResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "message not found")
		}
		return protocol.SendMessageResponse{}, err
	}

	var userMsg store.Message
	switch targetMsg.Role {
	case protocol.MessageRoleUser:
		userMsg = targetMsg
	case protocol.MessageRoleAssistant:
		if targetMsg.ParentUserMessageID == nil || strings.TrimSpace(*targetMsg.ParentUserMessageID) == "" {
			return protocol.SendMessageResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "assistant message has no parent user message to retry")
		}
		parentMsg, pErr := s.store.GetMessageByID(ctx, userID, botID, strings.TrimSpace(*targetMsg.ParentUserMessageID))
		if pErr != nil {
			if errors.Is(pErr, store.ErrNotFound) {
				return protocol.SendMessageResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "parent user message not found")
			}
			return protocol.SendMessageResponse{}, pErr
		}
		if parentMsg.Role != protocol.MessageRoleUser {
			return protocol.SendMessageResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "only user messages can be retried")
		}
		userMsg = parentMsg
	default:
		return protocol.SendMessageResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "only user messages can be retried")
	}

	model, err := s.resolveBotModel(ctx, bot)
	if err != nil {
		return protocol.SendMessageResponse{}, err
	}

	// Re-check model vision capability against any attachments already bound to the retried user message.
	attMap, err := s.store.ListAttachmentsByMessageIDs(ctx, userID, []string{userMsg.ID})
	if err != nil {
		return protocol.SendMessageResponse{}, err
	}
	if err := validateModelVisionForAttachments(model, attMap[userMsg.ID]); err != nil {
		return protocol.SendMessageResponse{}, err
	}

	// P1-4: Acquire bot single-flight lock BEFORE checking subsequent messages & retry eligibility
	// to eliminate TOCTOU races with concurrent SendMessage calls.
	runID := uuid.NewString()
	if err := s.acquireSingleFlight(ctx, bot, runID); err != nil {
		return protocol.SendMessageResponse{}, err
	}
	releaseLockOnErr := true
	defer func() {
		if releaseLockOnErr {
			s.releaseSingleFlight(context.Background(), userID, botID, runID)
		}
	}()

	validateSubsequent := func(subsequent []store.Message) ([]store.Message, error) {
		var prior []store.Message
		for _, m := range subsequent {
			if m.Role == protocol.MessageRoleUser {
				return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "only the latest user message can be retried")
			}
			if m.Role == protocol.MessageRoleAssistant {
				if m.Status == protocol.MessageStatusStreaming {
					return nil, httpx.NewError(http.StatusConflict, protocol.ErrBotBusy, "this bot already has an active run in progress")
				}
				prior = append(prior, m)
			}
		}
		if targetMsg.Role == protocol.MessageRoleUser &&
			len(prior) == 1 &&
			prior[0].Status == protocol.MessageStatusCompleted &&
			!prior[0].IsCarrier &&
			!s.isMessageTurnInterruptedOrFailed(ctx, prior[0]) {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "user message already has a completed assistant reply")
		}
		return prior, nil
	}

	afterSeq := userMsg.Seq
	subsequent, _, _, err := s.store.ListMessages(ctx, store.MessageListFilter{
		UserID:          userID,
		BotID:           botID,
		AfterSeq:        &afterSeq,
		Limit:           50,
		ExcludeStatuses: []protocol.MessageStatus{protocol.MessageStatusSuperseded},
	})
	if err != nil {
		return protocol.SendMessageResponse{}, err
	}
	if _, err := validateSubsequent(subsequent); err != nil {
		return protocol.SendMessageResponse{}, err
	}

	type supersededEvent struct {
		seq int64
		dto protocol.MessageDTO
	}
	type canceledApprovalEvent struct {
		seq       int64
		botID     string
		messageID string
		dto       protocol.ToolApprovalDTO
	}
	type canceledQuestionEvent struct {
		seq       int64
		botID     string
		messageID string
		dto       protocol.ToolQuestionDTO
	}
	type canceledHandoffEvent struct {
		seq       int64
		botID     string
		messageID string
		dto       protocol.BrowserHandoffDTO
	}
	var supersededEvents []supersededEvent
	var canceledApprovalEvents []canceledApprovalEvent
	var canceledQuestionEvents []canceledQuestionEvent
	var canceledHandoffEvents []canceledHandoffEvent
	var supersededIDs []string

	now := s.now()
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		// Re-verify inside the transaction that no newer user or streaming assistant message appeared.
		txSubsequent, _, _, txErr := tx.ListMessages(ctx, store.MessageListFilter{
			UserID:          userID,
			BotID:           botID,
			AfterSeq:        &afterSeq,
			Limit:           50,
			ExcludeStatuses: []protocol.MessageStatus{protocol.MessageStatusSuperseded},
		})
		if txErr != nil {
			return txErr
		}
		priorAssistant, txErr := validateSubsequent(txSubsequent)
		if txErr != nil {
			return txErr
		}

		for _, prev := range priorAssistant {
			canceledApps, txErr := tx.CancelPendingToolApprovalsByMessage(ctx, userID, bot.ID, prev.ID, now)
			if txErr != nil {
				return txErr
			}
			for _, appRow := range canceledApps {
				appDTO := appRow.ToDTO()
				rawApp, _ := json.Marshal(appDTO)
				appSeq, txErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
					UserID:     userID,
					EntityType: protocol.SyncEntityApproval,
					EntityID:   appRow.ID,
					Op:         protocol.SyncOpUpsert,
					Payload:    rawApp,
				})
				if txErr != nil {
					return txErr
				}
				canceledApprovalEvents = append(canceledApprovalEvents, canceledApprovalEvent{
					seq:       appSeq,
					botID:     appRow.BotID,
					messageID: appRow.MessageID,
					dto:       appDTO,
				})
			}

			if qMap, qErr := tx.ListToolQuestionsByMessageIDs(ctx, userID, []string{prev.ID}); qErr == nil {
				for _, qRow := range qMap[prev.ID] {
					if qRow.Status != protocol.ToolQuestionPending {
						continue
					}
					if canceledQ, ok, cErr := tx.CancelToolQuestion(ctx, userID, qRow.ID, now); cErr == nil && ok {
						qDTO := canceledQ.ToDTO()
						rawQ, _ := json.Marshal(qDTO)
						if qSeq, sErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
							UserID:     userID,
							EntityType: protocol.SyncEntityQuestion,
							EntityID:   canceledQ.ID,
							Op:         protocol.SyncOpUpsert,
							Payload:    rawQ,
						}); sErr == nil {
							canceledQuestionEvents = append(canceledQuestionEvents, canceledQuestionEvent{
								seq:       qSeq,
								botID:     canceledQ.BotID,
								messageID: canceledQ.MessageID,
								dto:       qDTO,
							})
						}
					}
				}
			}

			if bhMap, bhErr := tx.ListBrowserHandoffsByMessageIDs(ctx, userID, []string{prev.ID}); bhErr == nil {
				for _, hRow := range bhMap[prev.ID] {
					if hRow.Status != protocol.BrowserHandoffWaitingHuman {
						continue
					}
					if canceledH, ok, cErr := tx.CancelBrowserHandoff(ctx, userID, hRow.ID, now); cErr == nil && ok {
						hDTO := canceledH.ToDTO()
						rawH, _ := json.Marshal(hDTO)
						if hSeq, sErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
							UserID:     userID,
							EntityType: protocol.SyncEntityBrowserHandoff,
							EntityID:   canceledH.ID,
							Op:         protocol.SyncOpUpsert,
							Payload:    rawH,
						}); sErr == nil {
							canceledHandoffEvents = append(canceledHandoffEvents, canceledHandoffEvent{
								seq:       hSeq,
								botID:     canceledH.BotID,
								messageID: canceledH.MessageID,
								dto:       hDTO,
							})
						}
					}
				}
			}
		}

		beforeSupSeq, _ := tx.GetLatestSyncSeq(ctx, userID)
		supersededIDs, txErr = tx.SupersedeTurnAssistantMessages(ctx, userID, bot.ID, userMsg.ID)
		if txErr != nil {
			return txErr
		}
		seqByMsgID := make(map[string]int64, len(supersededIDs))
		if len(supersededIDs) > 0 {
			if evts, _, lErr := tx.ListSyncEvents(ctx, userID, beforeSupSeq, len(supersededIDs)+10); lErr == nil {
				for _, evt := range evts {
					if evt.EntityType == protocol.SyncEntityMessage && evt.Op == protocol.SyncOpUpsert {
						seqByMsgID[evt.EntityID] = evt.ChangeSeq
					}
				}
			}
		}
		supSet := make(map[string]struct{}, len(supersededIDs))
		for _, id := range supersededIDs {
			supSet[id] = struct{}{}
			if supMsg, gErr := tx.GetMessageByID(ctx, userID, bot.ID, id); gErr == nil {
				supersededEvents = append(supersededEvents, supersededEvent{
					seq: seqByMsgID[id],
					dto: s.enrichMessageDTOWithStore(ctx, tx, supMsg),
				})
			}
		}
		// Defensive fallback for any subsequent assistant message whose parent_user_message_id was unset.
		for _, prev := range priorAssistant {
			if _, already := supSet[prev.ID]; already {
				continue
			}
			prev.Status = protocol.MessageStatusSuperseded
			prev.UpdatedAt = now
			updatedPrev, uErr := tx.UpdateMessage(ctx, prev)
			if uErr != nil {
				return uErr
			}
			supDTO := s.enrichMessageDTOWithStore(ctx, tx, updatedPrev)
			rawSup, _ := json.Marshal(supDTO)
			supSeq, sErr := tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     userID,
				EntityType: protocol.SyncEntityMessage,
				EntityID:   updatedPrev.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    rawSup,
			})
			if sErr != nil {
				return sErr
			}
			supersededIDs = append(supersededIDs, updatedPrev.ID)
			supersededEvents = append(supersededEvents, supersededEvent{seq: supSeq, dto: supDTO})
		}

		// V2.14 AC-5: Invalidate any pending pre-compaction snapshot overlapping the retried turn
		// (userMsg.Seq or any superseded assistant reply with seq > userMsg.Seq) atomically inside InTx.
		targetSegID := ""
		if userMsg.TopicSegmentID != nil && strings.TrimSpace(*userMsg.TopicSegmentID) != "" {
			targetSegID = strings.TrimSpace(*userMsg.TopicSegmentID)
		} else if openSeg, segErr := tx.GetOpenTopicSegment(ctx, userID, bot.ID); segErr == nil && openSeg != nil {
			targetSegID = openSeg.ID
		}
		if targetSegID != "" {
			if txErr := tx.ClearPendingCompaction(ctx, userID, bot.ID, targetSegID, userMsg.Seq); txErr != nil {
				return txErr
			}
		}

		return tx.UpdateBotActiveRun(ctx, userID, bot.ID, &runID)
	})
	if err != nil {
		return protocol.SendMessageResponse{}, err
	}

	for _, ev := range canceledApprovalEvents {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventApprovalUpdated,
			UserID:    userID,
			ChangeSeq: ev.seq,
			Data: protocol.ApprovalUpdatedEventData{
				BotID:     ev.botID,
				MessageID: ev.messageID,
				Approval:  ev.dto,
			},
		})
	}
	for _, ev := range canceledQuestionEvents {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventQuestionUpdated,
			UserID:    userID,
			ChangeSeq: ev.seq,
			Data: protocol.QuestionUpdatedEventData{
				BotID:     ev.botID,
				MessageID: ev.messageID,
				Question:  ev.dto,
			},
		})
	}
	for _, ev := range canceledHandoffEvents {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventBrowserHandoffUpdated,
			UserID:    userID,
			ChangeSeq: ev.seq,
			Data: protocol.BrowserHandoffUpdatedEventData{
				BotID:     ev.botID,
				MessageID: ev.messageID,
				Handoff:   ev.dto,
			},
		})
	}
	for _, ev := range supersededEvents {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventMessageCreated,
			UserID:    userID,
			ChangeSeq: ev.seq,
			Data: protocol.MessageCreatedEventData{
				BotID:   bot.ID,
				Message: ev.dto,
			},
		})
	}

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:  protocol.UserEventRunStarted,
		UserID: userID,
		Data: protocol.RunStartedEventData{
			BotID:              bot.ID,
			RunID:              runID,
			UserMessageID:      userMsg.ID,
			AssistantMessageID: "",
		},
	})

	effectiveTZ := strings.TrimSpace(userMsg.SentTimezone)
	if effectiveTZ == "" {
		effectiveTZ = ClientTimezoneFromContext(ctx)
	}
	releaseLockOnErr = false
	retryRouting := s.resolveClientPresenceForTurn(ctx, bot, ClientInstanceIDFromContext(ctx), "")
	s.launchRun(bot, model, userMsg, runID, true, effectiveTZ, ClientTimezoneFromContext(ctx), httpx.LocaleFromContext(ctx), retryRouting, nil, nil, false)

	return protocol.SendMessageResponse{
		UserMessage:              s.enrichMessageDTO(ctx, userMsg),
		RunID:                    runID,
		SupersededMessageIDs:     supersededIDs,
		DesktopSelectionRequired: retryRouting.DesktopSelectionRequired,
		OnlineDesktopCount:       retryRouting.OnlineDesktopCount,
	}, nil
}

func (s *Service) StopRun(ctx context.Context, userID, runID string) (protocol.StopRunResponse, error) {
	s.runsMu.RLock()
	rs, ok := s.runs[runID]
	s.runsMu.RUnlock()

	if ok {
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

	// Cross-instance fallback: verify ownership via shared StateCache or DB active_run_id, then signal cancel over RealtimeBus.
	meta, err := s.getRemoteRunMeta(ctx, userID, runID)
	if err != nil {
		return protocol.StopRunResponse{}, err
	}
	finalMeta := meta
	if !meta.Finished && s.bus != nil {
		_ = s.bus.Publish(ctx, realtime.RunCancelChannel(runID), []byte("stop"))
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
	waitLoop:
		for {
			select {
			case <-ctx.Done():
				break waitLoop
			case <-deadline.C:
				break waitLoop
			case <-ticker.C:
				if s.cache != nil {
					if latest, found, _ := s.cache.GetRunMeta(ctx, runID); found && latest != nil && latest.Finished {
						finalMeta = latest
						break waitLoop
					}
				}
			}
		}
	}

	// If the run was only discovered via a stale DB active_run_id (not in live memory/cache and never finished),
	// defensively clear the stale lock and emit a reset-only UserEventRunFinished so clients do not trigger completion side-effects.
	if !finalMeta.Finished && s.cache != nil {
		if _, found, _ := s.cache.GetRunMeta(ctx, runID); !found && finalMeta.BotID != "" {
			_ = s.store.UpdateBotActiveRun(ctx, userID, finalMeta.BotID, nil)
			_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
				Event:  protocol.UserEventRunFinished,
				UserID: userID,
				Data: protocol.RunFinishedEventData{
					BotID:  finalMeta.BotID,
					RunID:  runID,
					Status: protocol.MessageStatusStopped,
					Reason: protocol.RunFinishedReasonReset,
				},
			})
		}
	}

	status := finalMeta.FinalStatus
	if status == "" {
		status = protocol.MessageStatusStopped
	}
	return protocol.StopRunResponse{
		RunID:         runID,
		Status:        status,
		EmptyCanceled: finalMeta.EmptyCanceled,
	}, nil
}

// CancelUserRuns immediately cancels all locally executing chat runs belonging to userID (e.g., when admin disables user).
func (s *Service) CancelUserRuns(ctx context.Context, userID string) {
	s.runsMu.RLock()
	var targets []*runState
	for _, rs := range s.runs {
		if rs.userID == userID {
			targets = append(targets, rs)
		}
	}
	s.runsMu.RUnlock()
	for _, rs := range targets {
		if s.bus != nil {
			_ = s.bus.Publish(ctx, realtime.RunCancelChannel(rs.runID), []byte("user_disabled"))
		}
		rs.cancel()
	}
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

	dtos := s.enrichMessageDTOs(ctx, s.store, userID, msgs)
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
	hitMsgs := make([]store.Message, len(hits))
	for i, h := range hits {
		hitMsgs[i] = h.Message
	}
	enriched := s.enrichMessageDTOs(ctx, s.store, userID, hitMsgs)
	out := make([]protocol.SearchMessageHitDTO, 0, len(hits))
	for i, h := range hits {
		out = append(out, protocol.SearchMessageHitDTO{
			Message: enriched[i],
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
	rs, ok, err := s.getLocalRunForUser(userID, runID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "run not found or expired")
	}
	return rs, nil
}

func (s *Service) getLocalRunForUser(userID, runID string) (*runState, bool, error) {
	s.runsMu.RLock()
	rs, ok := s.runs[runID]
	s.runsMu.RUnlock()
	if !ok {
		return nil, false, nil
	}
	if rs.userID != userID {
		return nil, true, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "run does not belong to current user")
	}
	return rs, true, nil
}

func (s *Service) getRemoteRunMeta(ctx context.Context, userID, runID string) (*realtime.RunMeta, error) {
	if s.cache != nil {
		if meta, ok, err := s.cache.GetRunMeta(ctx, runID); err == nil && ok && meta != nil {
			if meta.UserID != userID {
				return nil, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "run does not belong to current user")
			}
			return meta, nil
		}
	}
	bot, err := s.store.GetBotByActiveRunID(ctx, runID)
	if err == nil {
		if bot.UserID != userID {
			return nil, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "run does not belong to current user")
		}
		return &realtime.RunMeta{
			RunID:    runID,
			UserID:   bot.UserID,
			BotID:    bot.ID,
			Finished: false,
		}, nil
	}
	return nil, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "run not found or expired")
}

// resolveBotModel unconditionally resolves the platform default chat model configured by the admin,
// ignoring any deprecated per-bot model_id (PRD v1.5 / V4.4).
func (s *Service) resolveBotModel(ctx context.Context, _ store.Bot) (store.Model, error) {
	def, err := s.store.GetDefaultModel(ctx)
	if err != nil {
		return store.Model{}, err
	}
	if def == nil || !def.IsEnabled || !def.Provider.IsChatProvider() {
		return store.Model{}, httpx.NewError(http.StatusBadRequest, protocol.ErrModelDisabled, "no enabled default chat model configured")
	}
	return *def, nil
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

func (s *Service) launchRun(bot store.Bot, model store.Model, userMsg store.Message, runID string, isRetry bool, effectiveTZ string, clientTZ string, reqLocale string, routing resolvedClientRouting, convergedQuestions []store.ToolQuestion, ephemeralCtx *chatctx.EphemeralContext, unattended bool) {
	runCtx, cancel := context.WithCancel(httpx.WithLocale(context.Background(), reqLocale))
	rs := newRunState(runID, bot.UserID, bot.ID, "", cancel)

	s.runsMu.Lock()
	s.pruneExpiredRunsLocked()
	s.runs[runID] = rs
	s.runsMu.Unlock()

	if s.cache != nil {
		_ = s.cache.SetRunMeta(context.Background(), realtime.RunMeta{
			RunID:              runID,
			UserID:             bot.UserID,
			BotID:              bot.ID,
			UserMessageID:      userMsg.ID,
			AssistantMessageID: "",
			Finished:           false,
		}, completedRunRetainTTL)
	}

	go s.executeRun(runCtx, rs, bot, model, userMsg, isRetry, effectiveTZ, clientTZ, routing, convergedQuestions, ephemeralCtx, unattended)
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

func (s *Service) executeRun(runCtx context.Context, rs *runState, bot store.Bot, model store.Model, userMsg store.Message, isRetry bool, effectiveTZ string, clientTZ string, routing resolvedClientRouting, convergedQuestions []store.ToolQuestion, ephemeralCtx *chatctx.EphemeralContext, unattended bool) {
	bgCtx := httpx.WithLocale(context.Background(), httpx.LocaleFromContext(runCtx))
	tracker := newTurnBubbleTracker(s, turnBubbleTrackerConfig{
		UserID:              bot.UserID,
		BotID:               bot.ID,
		RunID:               rs.runID,
		ParentUserMessageID: userMsg.ID,
		TopicSegmentID:      userMsg.TopicSegmentID,
		SentTimezone:        effectiveTZ,
		IsScheduled:         false,
		SendMessageMode:     model.SupportsTools,
	})
	var releaseOnce sync.Once
	releaseLock := func(finalStatus protocol.MessageStatus, emptyCanceled bool) {
		releaseOnce.Do(func() {
			if s.cache != nil {
				_ = s.cache.SetRunMeta(bgCtx, realtime.RunMeta{
					RunID:              rs.runID,
					UserID:             bot.UserID,
					BotID:              bot.ID,
					UserMessageID:      userMsg.ID,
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

	// Listen for cross-instance run cancel and user-disable cancel signals on RealtimeBus.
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

	publishEvent := s.makeRunPublisher(bgCtx, rs)

	// Step 1: Context Assembly (4-segment Prompt-Cache-friendly window).
	resolvedInstanceID := routing.InstanceID
	clientOnline := routing.Online
	clientPlatform := routing.Platform
	clientCaps := routing.Capabilities

	capabilityOverview := ""
	var deferredToolNames []string
	if !s.legacyEagerTools && model.SupportsTools && s.registry != nil {
		preCatalog := s.registry.BuildCatalog(runCtx, agent.ExecutionContext{
			UserID:             bot.UserID,
			BotID:              bot.ID,
			Model:              model,
			Unattended:         unattended,
			AllowClientTools:   !unattended,
			ClientInstanceID:   resolvedInstanceID,
			ClientOnline:       clientOnline,
			ClientPlatform:     clientPlatform,
			ClientCapabilities: clientCaps,
		})
		capabilityOverview = preCatalog.RenderCapabilityOverview()
		deferredToolNames = append([]string(nil), preCatalog.DeferredIDs...)
	}

	var skillsBlock string
	var activeSkillCount int
	if s.skillsProv != nil {
		if sb, cnt, sErr := s.skillsProv.ResolveSkillsBlockForTurn(runCtx, bot.UserID, bot.ID, userMsg.Content); sErr != nil {
			slog.Warn("resolve_skills_block_failed", "user_id", bot.UserID, "bot_id", bot.ID, "err", sErr)
		} else {
			skillsBlock = sb
			activeSkillCount = cnt
		}
	}

	asmOut, err := s.assembler.Assemble(runCtx, chatctx.AssembleInput{
		UserID:             bot.UserID,
		Bot:                bot,
		Model:              model,
		UserMessage:        userMsg,
		Timezone:           clientTZ,
		CapabilityOverview: capabilityOverview,
		DeferredToolNames:  deferredToolNames,
		SkillsBlock:        skillsBlock,
		ConvergedQuestions: convergedQuestions,
		EphemeralContext:   ephemeralCtx,
		OnStatus: func(text string) {
			publishEvent(protocol.SSEEventStatus, protocol.SSEStatusPayload{
				BotID:     bot.ID,
				MessageID: "",
				Text:      text,
			})
		},
		Now:        s.now(),
		IsRetry:    isRetry,
		Unattended: unattended,
	})
	if err != nil {
		if runCtx.Err() != nil {
			s.finalizeEmptyCanceled(bgCtx, rs, bot, tracker, releaseLock, publishEvent)
			return
		}
		s.finalizeFailed(bgCtx, rs, bot, tracker, agent.TurnResult{}, nil, nil, err, nil, releaseLock, publishEvent)
		return
	}

	// Persist segment association onto user message and bubble tracker.
	// When TopicSwitched is true, SwitchTopicSegmentAtomic already persisted userMsg.TopicSegmentID.
	if asmOut.SegmentID != "" {
		segID := asmOut.SegmentID
		if !asmOut.TopicSwitched && (userMsg.TopicSegmentID == nil || *userMsg.TopicSegmentID == "") {
			userMsg.TopicSegmentID = &segID
			_, _ = s.store.UpdateMessage(bgCtx, userMsg)
		} else {
			userMsg.TopicSegmentID = &segID
		}
		tracker.setTopicSegmentID(segID)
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

	// PM D1: When the active model does not support tool calling and the current user message
	// carries a Track B document attachment (cannot use Track A native PDF), return a friendly
	// Chinese prompt without making a doomed LLM call or leaking tool names.
	approvalTTL := defaultChatApprovalTTL
	approvalSource := protocol.ToolApprovalSourceChat
	if unattended {
		approvalTTL = defaultScheduledApprovalTTL
		approvalSource = protocol.ToolApprovalSourceScheduled
	}
	if !model.SupportsTools && asmOut.CurrentTurnHasTrackBDoc {
		publishEvent(protocol.SSEEventDelta, protocol.SSEDeltaPayload{
			Text: trackBNoToolsUserMessage,
			Seq:  1,
		})
		s.finishTurnResult(bgCtx, rs, bot, userMsg.ID, tracker, agent.TurnResult{
			Status:  protocol.MessageStatusCompleted,
			Content: trackBNoToolsUserMessage,
		}, nil, asmOut.RecallMeta, preMemoryEvents, asmOut.TopicSwitched, approvalSource, resolvedInstanceID, nil, releaseLock, publishEvent)
		return
	}

	// PM D3: Monotonic dynamic activation of attachment_read / attachment_search strictly when
	// Track B documents or status="offloaded" PDFs exist in the active segment.
	initialLoadedTools := append([]string(nil), asmOut.LoadedTools...)
	var loadedToolsAdded bool
	if asmOut.NeedsAttachmentTools && model.SupportsTools {
		var added bool
		initialLoadedTools, added = agent.AppendMonotonicLoadedTools(initialLoadedTools, agent.BuiltinAttachmentToolIDs()...)
		loadedToolsAdded = loadedToolsAdded || added
	}
	// V4.5 Skills: Monotonically preload skill_read whenever at least 1 active skill is mounted
	// for this Bot or the current user turn carries a skill package attachment (.md/.markdown/.zip/.skill).
	if (activeSkillCount > 0 || asmOut.CurrentTurnHasSkillPackage) && model.SupportsTools {
		var added bool
		initialLoadedTools, added = agent.AppendMonotonicLoadedTools(initialLoadedTools, agent.BuiltinSkillReadToolIDs()...)
		loadedToolsAdded = loadedToolsAdded || added
	}
	if loadedToolsAdded && asmOut.SegmentID != "" {
		tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if _, uErr := s.store.UpdateTopicSegmentToolState(tCtx, bot.UserID, asmOut.SegmentID, initialLoadedTools, nil); uErr != nil {
			slog.Warn("persist_topic_segment_loaded_tools_failed",
				"user_id", bot.UserID,
				"bot_id", bot.ID,
				"segment_id", asmOut.SegmentID,
				"err", uErr,
			)
		}
		cancel()
	}

	// Step 3: Run stateless Agent TurnExecutor (V2.4-A DefaultMaxSteps=18, V2.11 SendMessageMode).
	usageHook := s.makeUsageHook()

	meta := make(map[string]any)
	if strings.TrimSpace(clientTZ) != "" {
		meta["timezone"] = strings.TrimSpace(clientTZ)
	}
	if unattended {
		meta["unattended"] = true
	} else if asmOut.HasPendingApprovals {
		meta["has_pending_approvals"] = true
	}
	resolvedTZ := resolveResumeTimezone(bgCtx, s.store, bot.UserID, asmOut.ActiveTimezone, clientTZ, userMsg.SentTimezone)
	turnExecCtx := agent.ExecutionContext{
		UserID:             bot.UserID,
		BotID:              bot.ID,
		RunID:              rs.runID,
		SegmentID:          asmOut.SegmentID,
		UserMessageID:      userMsg.ID,
		CurrentUserMessage: userMsg.Content,
		AssistantMessageID: "",
		Timezone:           resolvedTZ,
		Model:              model,
		Unattended:         unattended,
		ApprovalTTL:        approvalTTL,
		AllowClientTools:   !unattended,
		ClientInstanceID:   resolvedInstanceID,
		ClientOnline:       clientOnline,
		ClientPlatform:     clientPlatform,
		ClientCapabilities: clientCaps,
		LoadedTools:        initialLoadedTools,
		LegacyEagerTools:   s.legacyEagerTools,
		Metadata:           meta,
	}
	execRunCtx := attachment.WithAttachmentToolContext(runCtx, attachment.AttachmentToolContext{
		UserID:         bot.UserID,
		BotID:          bot.ID,
		SupportsVision: model.SupportsVision,
	})
	var deferredErrPayload any
	var onSendMessage func(context.Context, agent.SendMessageBubbleInput) (agent.SendMessageBubbleOutput, error)
	if model.SupportsTools {
		onSendMessage = tracker.makeOnSendMessage(bgCtx, publishEvent)
	}
	systemDynamic := asmOut.SystemDynamic
	if strings.TrimSpace(routing.RoutingNotice) != "" {
		noticeBlock := "<desktop_routing_notice>\n" + strings.TrimSpace(routing.RoutingNotice) + "\n</desktop_routing_notice>"
		if strings.TrimSpace(systemDynamic) != "" {
			systemDynamic = systemDynamic + "\n\n" + noticeBlock
		} else {
			systemDynamic = noticeBlock
		}
	}

	executor := agent.NewTurnExecutor(s.router, s.registry, usageHook, s.middlewares...)
	result, runErr := executor.Execute(execRunCtx, agent.TurnRequest{
		ExecCtx:                    turnExecCtx,
		SystemPrefix:               asmOut.SystemPrefix,
		SystemDynamic:              systemDynamic,
		Messages:                   asmOut.Messages,
		MaxSteps:                   agent.DefaultMaxSteps,
		RecallMeta:                 asmOut.RecallMeta,
		InitialLoadedTools:         initialLoadedTools,
		FreezeToolExpansion:        asmOut.FreezeToolExpansion,
		OverflowManager:            s.overflowMgr,
		ContextHardBudgetTokens:    asmOut.HardBudgetTokens,
		InitialToolWatermark:       asmOut.ToolOutputsClearedThrough,
		InitialToolClearMarks:      asmOut.ToolClearMarks,
		MessageSeqs:                asmOut.MessageSeqs,
		NextToolSeq:                asmOut.NextToolSeq,
		PrefixDiagCache:            s.prefixDiagCache,
		ReanchorReason:             asmOut.ReanchorReason,
		CompactionState:            asmOut.CompactionState,
		FoldToolOutputsV27:         s.makeToolOutputFolderV27(bgCtx, bot.UserID, bot.ID),
		PruneBrowserSnapshots:      s.makeBrowserSnapshotPruner(),
		OnActivateAttachmentTools:  s.makeActivateAttachmentToolsHook(turnExecCtx),
		OnMarkNativePDFUnsupported: s.makeMarkNativePDFUnsupportedHook(),
		SendMessageMode:            model.SupportsTools,
		OnSendMessage:              onSendMessage,
		OnToolOutputsCleared: func(_ context.Context, clearedThrough int64) {
			if asmOut.SegmentID != "" && clearedThrough > 0 {
				tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				wt := clearedThrough
				if _, err := s.store.UpdateTopicSegmentToolState(tCtx, bot.UserID, asmOut.SegmentID, nil, &wt); err != nil {
					slog.Warn("persist_topic_segment_watermark_failed",
						"user_id", bot.UserID,
						"bot_id", bot.ID,
						"segment_id", asmOut.SegmentID,
						"err", err,
					)
				}
			}
		},
		OnToolClearMark: s.makeToolClearMarkRecorder(bot.UserID, asmOut.SegmentID),
		OnLoadedToolsChanged: func(_ context.Context, loaded []string) {
			if asmOut.SegmentID != "" && len(loaded) > 0 {
				tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if _, err := s.store.UpdateTopicSegmentToolState(tCtx, bot.UserID, asmOut.SegmentID, loaded, nil); err != nil {
					slog.Warn("persist_topic_segment_loaded_tools_failed",
						"user_id", bot.UserID,
						"bot_id", bot.ID,
						"segment_id", asmOut.SegmentID,
						"err", err,
					)
				}
			}
		},
		OnUIBlocksChanged: func(_ context.Context, blocks []protocol.UIBlockDTO) {
			if anchor, aErr := tracker.ensureAnchor(bgCtx, protocol.MessageStatusStreaming); aErr == nil {
				_, _ = s.store.AppendMessageUIBlocks(bgCtx, bot.UserID, bot.ID, anchor.ID, blocks)
			}
		},
		OnEvent: func(evt agent.AgentEvent) {
			evt = tracker.patchAgentEvent(evt)
			// Defer terminal error SSE event until finalizeFailed releases single-flight lock first.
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

	s.recordTurnPromptTelemetry(bot.UserID, asmOut.SegmentID, asmOut.CompactionState, asmOut.TriggerTokens, asmOut.CompactionTriggered, result)
	allMemEvents := append(preMemoryEvents, result.MemoryEvents...)
	s.finishTurnResult(bgCtx, rs, bot, userMsg.ID, tracker, result, runErr, asmOut.RecallMeta, allMemEvents, asmOut.TopicSwitched, approvalSource, resolvedInstanceID, deferredErrPayload, releaseLock, publishEvent)
}

func (s *Service) makeActivateAttachmentToolsHook(execCtx agent.ExecutionContext) func(context.Context) []llm.ToolDefinition {
	return func(ctx context.Context) []llm.ToolDefinition {
		if s.registry == nil || !execCtx.Model.SupportsTools {
			return nil
		}
		cat := s.registry.BuildCatalog(ctx, execCtx)
		if cat == nil {
			return nil
		}
		ids := agent.BuiltinAttachmentToolIDs()
		defs := make([]llm.ToolDefinition, 0, len(ids))
		for _, id := range ids {
			if desc, ok := cat.ByID[id]; ok {
				defs = append(defs, desc.Definition)
			}
		}
		return defs
	}
}

func (s *Service) makeMarkNativePDFUnsupportedHook() func(context.Context, string) {
	return func(ctx context.Context, modelKey string) {
		if s.router != nil {
			s.router.MarkNativePDFUnsupported(ctx, modelKey)
		}
	}
}

func (s *Service) makeToolClearMarkRecorder(userID, segmentID string) func(context.Context, store.ToolClearMark) {
	return func(_ context.Context, mark store.ToolClearMark) {
		if segmentID == "" || strings.TrimSpace(mark.ToolCallID) == "" {
			return
		}
		tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.store.AppendTopicSegmentToolClearMark(tCtx, userID, segmentID, mark); err != nil {
			slog.Warn("persist_topic_segment_tool_clear_mark_failed",
				"user_id", userID,
				"segment_id", segmentID,
				"tool_call_id", mark.ToolCallID,
				"err", err,
			)
		}
	}
}

func (s *Service) recordTurnPromptTelemetry(userID, segmentID, prevCompactionState string, triggerTokens int, wasCompacted bool, result agent.TurnResult) {
	if segmentID == "" {
		return
	}
	if result.LastPromptInputTokens <= 0 && result.LastPromptEstTokens <= 0 && !wasCompacted {
		return
	}
	tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	nextState := chatctx.NextCompactionState(prevCompactionState, result.LastPromptInputTokens, int64(triggerTokens), wasCompacted)
	if err := s.store.UpdateTopicSegmentPromptTelemetry(tCtx, userID, segmentID, result.LastPromptInputTokens, result.LastPromptEstTokens, wasCompacted, nextState); err != nil {
		slog.Warn("persist_topic_segment_prompt_telemetry_failed",
			"user_id", userID,
			"segment_id", segmentID,
			"next_state", nextState,
			"err", err,
		)
	}
}

func (s *Service) persistMessageToolSteps(userID, botID, assistantMsgID string, steps []store.MessageToolStep) {
	filtered := filterSendMessageToolSteps(steps)
	if len(filtered) == 0 || assistantMsgID == "" {
		return
	}
	tCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.store.SaveMessageToolSteps(tCtx, userID, botID, assistantMsgID, filtered); err != nil {
		slog.Warn("persist_message_tool_steps_failed",
			"user_id", userID,
			"bot_id", botID,
			"assistant_message_id", assistantMsgID,
			"step_count", len(filtered),
			"err", err,
		)
	}
}

// appendResumedToolResultsToSteps appends resolved RoleTool messages (from approval execution,
// cancellation, or question answers) into the latest MessageToolStep so persisted cross-turn
// tool trajectories remain 100% paired and byte-identical with the live resumed prompt.
func appendResumedToolResultsToSteps(
	steps []store.MessageToolStep,
	resumedMsgs []llm.ChatMessage,
	startIdx int,
	resumedSeqs []int64,
) []store.MessageToolStep {
	if len(steps) == 0 || startIdx < 0 || startIdx >= len(resumedMsgs) {
		return steps
	}
	out := make([]store.MessageToolStep, len(steps))
	for i, st := range steps {
		cp := st
		cp.ToolCalls = append([]store.PersistedToolCall(nil), st.ToolCalls...)
		cp.ToolResults = append([]store.PersistedToolResult(nil), st.ToolResults...)
		out[i] = cp
	}
	last := &out[len(out)-1]
	seen := make(map[string]struct{}, len(last.ToolResults))
	for _, tr := range last.ToolResults {
		if tr.ToolCallID != "" {
			seen[tr.ToolCallID] = struct{}{}
		}
	}
	for i := startIdx; i < len(resumedMsgs); i++ {
		m := resumedMsgs[i]
		if m.Role != llm.RoleTool || m.ToolResult == nil {
			continue
		}
		tr := m.ToolResult
		if tr.CallID != "" {
			if _, ok := seen[tr.CallID]; ok {
				continue
			}
			seen[tr.CallID] = struct{}{}
		}
		persistedContent := tr.Content
		if len(tr.Images) > 0 {
			imgNote := fmt.Sprintf("[工具返回图片共 %d 张，已省略原始图像数据以节省存储]", len(tr.Images))
			if strings.TrimSpace(persistedContent) == "" {
				persistedContent = imgNote
			} else {
				persistedContent = persistedContent + "\n" + imgNote
			}
		}
		var toolSeq int64
		if i < len(resumedSeqs) {
			toolSeq = resumedSeqs[i]
		}
		last.ToolResults = append(last.ToolResults, store.PersistedToolResult{
			ToolCallID: tr.CallID,
			ToolName:   tr.Name,
			Content:    persistedContent,
			IsError:    tr.IsError,
			ToolSeq:    toolSeq,
		})
	}
	return out
}

func (s *Service) makeToolOutputFolderV27(ctx context.Context, userID, botID string) func([]llm.ChatMessage, int, int64, []int64, []store.ToolClearMark) ([]llm.ChatMessage, int, int64, *store.ToolClearMark) {
	return func(messages []llm.ChatMessage, hardBudgetTokens int, currentWatermark int64, messageSeqs []int64, clearMarks []store.ToolClearMark) ([]llm.ChatMessage, int, int64, *store.ToolClearMark) {
		var spillFn func(toolName, content string) string
		if s.overflowMgr != nil && userID != "" {
			spillFn = func(toolName, content string) string {
				rid, err := s.overflowMgr.StoreOverflow(ctx, userID, botID, toolName, content)
				if err != nil {
					slog.Warn("watermark overflow spill failed; skipping non-force fold",
						"user_id", userID,
						"bot_id", botID,
						"tool", toolName,
						"err", err,
					)
					return ""
				}
				return rid
			}
		}
		res := chatctx.FoldOldToolOutputsWithOptions(messages, hardBudgetTokens, currentWatermark, messageSeqs, chatctx.WatermarkFoldOptions{
			SpillOverflow: spillFn,
			ClearMarks:    clearMarks,
		})
		return res.Messages, res.FoldedCount, res.NewWatermarkID, res.NewClearMark
	}
}

func (s *Service) makeToolOutputFolder(ctx context.Context, userID, botID string) func([]llm.ChatMessage, int, int64, []int64) ([]llm.ChatMessage, int, int64) {
	return func(messages []llm.ChatMessage, hardBudgetTokens int, currentWatermark int64, messageSeqs []int64) ([]llm.ChatMessage, int, int64) {
		var spillFn func(toolName, content string) string
		if s.overflowMgr != nil && userID != "" {
			spillFn = func(toolName, content string) string {
				rid, err := s.overflowMgr.StoreOverflow(ctx, userID, botID, toolName, content)
				if err != nil {
					slog.Warn("watermark overflow spill failed; skipping non-force fold",
						"user_id", userID,
						"bot_id", botID,
						"tool", toolName,
						"err", err,
					)
					return ""
				}
				return rid
			}
		}
		res := chatctx.FoldOldToolOutputsWithOptions(messages, hardBudgetTokens, currentWatermark, messageSeqs, chatctx.WatermarkFoldOptions{
			SpillOverflow: spillFn,
		})
		return res.Messages, res.FoldedCount, res.NewWatermarkID
	}
}

func (s *Service) makeRunPublisher(bgCtx context.Context, rs *runState) func(protocol.SSEEventType, any) {
	return func(evtType protocol.SSEEventType, data any) {
		be := rs.publish(evtType, data)
		raw, err := json.Marshal(be.envelope)
		if err != nil {
			return
		}
		if s.cache != nil && evtType != protocol.SSEEventStatus {
			var envMap map[string]any
			if json.Unmarshal(raw, &envMap) == nil {
				_ = s.cache.AppendRunEvent(bgCtx, rs.runID, realtime.BufferedRunEvent{
					ID:    be.seq,
					Event: string(be.envelope.Event),
					Data:  envMap,
				}, completedRunRetainTTL)
			}
		}
		if s.bus != nil {
			_ = s.bus.Publish(bgCtx, realtime.RunStreamChannel(rs.runID), raw)
		}
	}
}

func (s *Service) makeUsageHook() agent.UsageHook {
	return func(uCtx context.Context, execCtx agent.ExecutionContext, u llm.TokenUsage) (int64, error) {
		if s.usageSvc == nil {
			return 0, nil
		}
		bID := execCtx.BotID
		var msgIDPtr *string
		if trimmed := strings.TrimSpace(execCtx.AssistantMessageID); trimmed != "" {
			msgIDPtr = &trimmed
		}
		modID := execCtx.Model.ID
		callType := execCtx.UsageCallType
		if callType == "" {
			callType = protocol.CallTypeChatMain
			if execCtx.IsScheduled {
				callType = protocol.CallTypeScheduledRun
			}
		}
		entry, err := s.usageSvc.RecordUsage(uCtx, usage.RecordInput{
			UserID:           execCtx.UserID,
			BotID:            &bID,
			MessageID:        msgIDPtr,
			CallType:         callType,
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
}

func (s *Service) finishTurnResult(
	bgCtx context.Context,
	rs *runState,
	bot store.Bot,
	userMsgID string,
	tracker *turnBubbleTracker,
	result agent.TurnResult,
	runErr error,
	recallMeta *protocol.RecallMetaDTO,
	allMemEvents []protocol.MemoryEventDTO,
	topicSwitched bool,
	source protocol.ToolApprovalSource,
	clientInstanceID string,
	deferredErrPayload any,
	releaseLock func(protocol.MessageStatus, bool),
	publishEvent func(protocol.SSEEventType, any),
) {
	// Step 4: Finalize message(s), release single-flight lock FIRST, then broadcast terminal SSE events.
	switch result.Status {
	case protocol.MessageStatusAwaitingApproval:
		anchorMsg, err := tracker.ensureAnchor(bgCtx, protocol.MessageStatusAwaitingApproval)
		if err != nil {
			s.finalizeFailed(bgCtx, rs, bot, tracker, result, recallMeta, allMemEvents, err, deferredErrPayload, releaseLock, publishEvent)
			return
		}
		if tracker.sendMessageMode && !anchorMsg.IsCarrier {
			tracker.finalizeDanglingCarrier(bgCtx, &anchorMsg)
		}
		s.persistMessageToolSteps(bot.UserID, bot.ID, anchorMsg.ID, result.ToolSteps)
		ttl := defaultChatApprovalTTL
		if source == protocol.ToolApprovalSourceScheduled {
			ttl = defaultScheduledApprovalTTL
		}
		s.finalizeAwaitingApproval(bgCtx, rs, bot, userMsgID, tracker, anchorMsg, result, recallMeta, allMemEvents, topicSwitched, source, ttl, clientInstanceID, releaseLock, publishEvent)

	case protocol.MessageStatusAwaitingQuestion:
		anchorMsg, err := tracker.ensureAnchor(bgCtx, protocol.MessageStatusAwaitingQuestion)
		if err != nil {
			s.finalizeFailed(bgCtx, rs, bot, tracker, result, recallMeta, allMemEvents, err, deferredErrPayload, releaseLock, publishEvent)
			return
		}
		if tracker.sendMessageMode && !anchorMsg.IsCarrier {
			tracker.finalizeDanglingCarrier(bgCtx, &anchorMsg)
		}
		s.persistMessageToolSteps(bot.UserID, bot.ID, anchorMsg.ID, result.ToolSteps)
		s.finalizeAwaitingQuestion(bgCtx, rs, bot, userMsgID, tracker, anchorMsg, result, recallMeta, allMemEvents, topicSwitched, clientInstanceID, releaseLock, publishEvent)

	case protocol.MessageStatusAwaitingBrowserHuman:
		anchorMsg, err := tracker.ensureAnchor(bgCtx, protocol.MessageStatusAwaitingBrowserHuman)
		if err != nil {
			s.finalizeFailed(bgCtx, rs, bot, tracker, result, recallMeta, allMemEvents, err, deferredErrPayload, releaseLock, publishEvent)
			return
		}
		if tracker.sendMessageMode && !anchorMsg.IsCarrier {
			tracker.finalizeDanglingCarrier(bgCtx, &anchorMsg)
		}
		s.persistMessageToolSteps(bot.UserID, bot.ID, anchorMsg.ID, result.ToolSteps)
		s.finalizeAwaitingBrowserHuman(bgCtx, rs, bot, userMsgID, tracker, anchorMsg, result, recallMeta, allMemEvents, topicSwitched, clientInstanceID, releaseLock, publishEvent)

	case protocol.MessageStatusStopped:
		if tracker.sendMessageMode {
			totalBubbles := tracker.totalBubbleCount()
			if totalBubbles == 0 {
				// Stopped before any send_message bubble was emitted.
				hasRetained := hasReceiptToolTraces(result.ToolTraces) || len(result.UIBlocks) > 0
				if !hasRetained {
					if anchorID := tracker.currentAnchorID(); anchorID != "" {
						appMap, appErr := s.store.ListToolApprovalsByMessageIDs(bgCtx, bot.UserID, []string{anchorID})
						qMap, qErr := s.store.ListToolQuestionsByMessageIDs(bgCtx, bot.UserID, []string{anchorID})
						bhMap, bhErr := s.store.ListBrowserHandoffsByMessageIDs(bgCtx, bot.UserID, []string{anchorID})
						if (appErr == nil && len(appMap[anchorID]) > 0) || (qErr == nil && len(qMap[anchorID]) > 0) || (bhErr == nil && len(bhMap[anchorID]) > 0) {
							hasRetained = true
						}
					}
				}
				if !hasRetained {
					s.finalizeEmptyCanceled(bgCtx, rs, bot, tracker, releaseLock, publishEvent)
					return
				}
				anchorMsg, err := tracker.ensureAnchor(bgCtx, protocol.MessageStatusStopped)
				if err != nil {
					s.finalizeEmptyCanceled(bgCtx, rs, bot, tracker, releaseLock, publishEvent)
					return
				}
				if anchorMsg.Status == protocol.MessageStatusStreaming || anchorMsg.Status == "" {
					anchorMsg.Status = protocol.MessageStatusStopped
				}
				anchorMsg.RecallMeta = recallMeta
				anchorMsg.MemoryEvents = allMemEvents
				anchorMsg.ToolTraces = mergeToolTraces(anchorMsg.ToolTraces, result.ToolTraces)
				if len(anchorMsg.UIBlocks) == 0 && len(result.UIBlocks) > 0 {
					anchorMsg.UIBlocks = result.UIBlocks
				}
				finNow := s.now()
				anchorMsg.UpdatedAt = finNow
				if updated, uErr := s.store.UpdateMessage(bgCtx, anchorMsg); uErr == nil {
					anchorMsg = updated
				}
				s.persistMessageToolSteps(bot.UserID, bot.ID, anchorMsg.ID, result.ToolSteps)
				dto := s.enrichMessageDTO(bgCtx, anchorMsg)
				seq := s.appendSyncEvent(bgCtx, bot.UserID, protocol.SyncEntityMessage, anchorMsg.ID, protocol.SyncOpUpsert, dto)
				releaseLock(protocol.MessageStatusStopped, false)
				publishEvent(protocol.SSEEventStopped, protocol.SSEStoppedPayload{
					Message:       &dto,
					EmptyCanceled: false,
					BubbleCount:   0,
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
						AssistantMessageID: anchorMsg.ID,
						Status:             protocol.MessageStatusStopped,
						Reason:             protocol.RunFinishedReasonStopped,
						BubbleCount:        0,
					},
				})
				return
			}

			// >= 1 bubbles were already delivered via send_message: keep all bubbles completed & intact!
			lastBubble, _ := tracker.resolveLastBubbleForFinalize(bgCtx)
			tracker.finalizeDanglingCarrier(bgCtx, lastBubble)
			var lastDTO *protocol.MessageDTO
			var lastID, preview string
			var seq int64
			finNow := s.now()
			if lastBubble != nil {
				lastBubble.RecallMeta = recallMeta
				lastBubble.MemoryEvents = allMemEvents
				lastBubble.ToolTraces = mergeToolTraces(lastBubble.ToolTraces, result.ToolTraces)
				if tracker.carrierMsg == nil {
					if len(lastBubble.UIBlocks) == 0 && len(result.UIBlocks) > 0 {
						lastBubble.UIBlocks = result.UIBlocks
					}
				}
				lastBubble.Status = protocol.MessageStatusCompleted
				lastBubble.TurnOutcome = string(protocol.MessageStatusStopped)
				lastBubble.UpdatedAt = finNow
				if updated, uErr := s.store.UpdateMessage(bgCtx, *lastBubble); uErr == nil {
					*lastBubble = updated
				}
				s.persistMessageToolSteps(bot.UserID, bot.ID, lastBubble.ID, result.ToolSteps)
				preview = previewSnippet(lastBubble.Content)
				at := lastBubble.UpdatedAt
				_ = s.store.UpdateBotLastMessage(bgCtx, bot.UserID, bot.ID, lastBubble.Seq, &at, preview)
				if source != protocol.ToolApprovalSourceScheduled && lastBubble.TopicSegmentID != nil && strings.TrimSpace(*lastBubble.TopicSegmentID) != "" {
					_ = s.store.UpdateTopicSegmentLastUserInteraction(bgCtx, bot.UserID, bot.ID, strings.TrimSpace(*lastBubble.TopicSegmentID), finNow)
				}
				dto := s.enrichMessageDTO(bgCtx, *lastBubble)
				lastDTO = &dto
				lastID = lastBubble.ID
				seq = s.appendSyncEvent(bgCtx, bot.UserID, protocol.SyncEntityMessage, lastBubble.ID, protocol.SyncOpUpsert, dto)
			}

			releaseLock(protocol.MessageStatusStopped, false)
			publishEvent(protocol.SSEEventStopped, protocol.SSEStoppedPayload{
				Message:       lastDTO,
				EmptyCanceled: false,
				BubbleCount:   totalBubbles,
			})
			rs.markFinished(protocol.MessageStatusStopped, false)

			if lastDTO != nil {
				_ = realtime.PublishUserEvent(bgCtx, s.bus, protocol.UserEventEnvelope{
					Event:     protocol.UserEventMessageCreated,
					UserID:    bot.UserID,
					ChangeSeq: seq,
					Data: protocol.MessageCreatedEventData{
						BotID:   bot.ID,
						Message: *lastDTO,
					},
				})
			}
			_ = realtime.PublishUserEvent(bgCtx, s.bus, protocol.UserEventEnvelope{
				Event:     protocol.UserEventRunFinished,
				UserID:    bot.UserID,
				ChangeSeq: seq,
				Data: protocol.RunFinishedEventData{
					BotID:              bot.ID,
					RunID:              rs.runID,
					AssistantMessageID: lastID,
					Status:             protocol.MessageStatusStopped,
					Reason:             protocol.RunFinishedReasonStopped,
					Preview:            preview,
					BubbleCount:        totalBubbles,
				},
			})
			return
		}

		// Non-FC downgrade (!SendMessageMode) stop handling without pre-created placeholders.
		if result.EmptyCanceled && !hasReceiptToolTraces(result.ToolTraces) && len(result.ToolSteps) == 0 && len(result.UIBlocks) == 0 {
			hasCards := false
			if anchorID := tracker.currentAnchorID(); anchorID != "" {
				appMap, appErr := s.store.ListToolApprovalsByMessageIDs(bgCtx, bot.UserID, []string{anchorID})
				qMap, qErr := s.store.ListToolQuestionsByMessageIDs(bgCtx, bot.UserID, []string{anchorID})
				bhMap, bhErr := s.store.ListBrowserHandoffsByMessageIDs(bgCtx, bot.UserID, []string{anchorID})
				if (appErr == nil && len(appMap[anchorID]) > 0) || (qErr == nil && len(qMap[anchorID]) > 0) || (bhErr == nil && len(bhMap[anchorID]) > 0) {
					hasCards = true
				}
			}
			if !hasCards {
				s.finalizeEmptyCanceled(bgCtx, rs, bot, tracker, releaseLock, publishEvent)
				return
			}
		}
		assistantMsg, err := tracker.createSingleMessage(bgCtx, result.Content, protocol.MessageStatusStopped)
		if err != nil {
			s.finalizeEmptyCanceled(bgCtx, rs, bot, tracker, releaseLock, publishEvent)
			return
		}
		assistantMsg.Content = result.Content
		assistantMsg.Status = protocol.MessageStatusStopped
		assistantMsg.RecallMeta = recallMeta
		assistantMsg.MemoryEvents = allMemEvents
		assistantMsg.ToolTraces = result.ToolTraces
		assistantMsg.UIBlocks = result.UIBlocks
		finNow := s.now()
		assistantMsg.TokenCount = store.EstimateTokens(result.Content)
		assistantMsg.UpdatedAt = finNow
		if updated, uErr := s.store.UpdateMessage(bgCtx, assistantMsg); uErr == nil {
			assistantMsg = updated
		}
		s.persistMessageToolSteps(bot.UserID, bot.ID, assistantMsg.ID, result.ToolSteps)
		at := assistantMsg.UpdatedAt
		preview := previewSnippet(assistantMsg.Content)
		_ = s.store.UpdateBotLastMessage(bgCtx, bot.UserID, bot.ID, assistantMsg.Seq, &at, preview)
		if source != protocol.ToolApprovalSourceScheduled && assistantMsg.TopicSegmentID != nil && strings.TrimSpace(*assistantMsg.TopicSegmentID) != "" {
			_ = s.store.UpdateTopicSegmentLastUserInteraction(bgCtx, bot.UserID, bot.ID, strings.TrimSpace(*assistantMsg.TopicSegmentID), finNow)
		}

		dto := s.enrichMessageDTO(bgCtx, assistantMsg)
		seq := s.appendSyncEvent(bgCtx, bot.UserID, protocol.SyncEntityMessage, assistantMsg.ID, protocol.SyncOpUpsert, dto)
		releaseLock(protocol.MessageStatusStopped, false)
		publishEvent(protocol.SSEEventStopped, protocol.SSEStoppedPayload{
			Message:       &dto,
			EmptyCanceled: false,
			BubbleCount:   1,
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
				Reason:             protocol.RunFinishedReasonStopped,
				Preview:            preview,
				BubbleCount:        1,
			},
		})

	case protocol.MessageStatusCompleted:
		if result.SuppressedNoOutput && tracker.totalBubbleCount() == 0 && (tracker.sendMessageMode || strings.TrimSpace(result.Content) == "") {
			if deletedID, deleted := tracker.cleanupEmptyCarrier(bgCtx); deleted {
				_ = s.appendSyncEvent(bgCtx, bot.UserID, protocol.SyncEntityMessage, deletedID, protocol.SyncOpDelete, map[string]string{"id": deletedID, "bot_id": bot.ID})
			}
			releaseLock(protocol.MessageStatusCompleted, false)
			publishEvent(protocol.SSEEventDone, protocol.SSEDonePayload{
				BubbleCount:        0,
				SuppressedNoOutput: true,
			})
			rs.markFinished(protocol.MessageStatusCompleted, false)
			_ = realtime.PublishUserEvent(bgCtx, s.bus, protocol.UserEventEnvelope{
				Event:  protocol.UserEventRunFinished,
				UserID: bot.UserID,
				Data: protocol.RunFinishedEventData{
					BotID:              bot.ID,
					RunID:              rs.runID,
					Status:             protocol.MessageStatusCompleted,
					Reason:             protocol.RunFinishedReasonCompleted,
					BubbleCount:        0,
					SuppressedNoOutput: true,
				},
			})
			return
		}

		finNow := s.now()
		if tracker.sendMessageMode {
			lastBubble, err := tracker.resolveLastBubbleForFinalize(bgCtx)
			if err != nil || lastBubble == nil {
				tracker.finalizeDanglingCarrier(bgCtx, nil)
				fallbackErr := runErr
				if fallbackErr == nil {
					fallbackErr = agent.ErrNoVisibleReplyDelivered
				}
				s.finalizeFailed(bgCtx, rs, bot, tracker, result, recallMeta, allMemEvents, fallbackErr, deferredErrPayload, releaseLock, publishEvent)
				return
			}
			tracker.finalizeDanglingCarrier(bgCtx, lastBubble)

			lastBubble.Status = protocol.MessageStatusCompleted
			lastBubble.TurnOutcome = string(protocol.MessageStatusCompleted)
			lastBubble.RecallMeta = recallMeta
			lastBubble.MemoryEvents = allMemEvents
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
			s.persistMessageToolSteps(bot.UserID, bot.ID, lastBubble.ID, result.ToolSteps)

			at := lastBubble.UpdatedAt
			preview := previewSnippet(lastBubble.Content)
			_ = s.store.UpdateBotLastMessage(bgCtx, bot.UserID, bot.ID, lastBubble.Seq, &at, preview)

			if source != protocol.ToolApprovalSourceScheduled && lastBubble.TopicSegmentID != nil && strings.TrimSpace(*lastBubble.TopicSegmentID) != "" {
				segID := strings.TrimSpace(*lastBubble.TopicSegmentID)
				_ = s.store.UpdateTopicSegmentLastUserInteraction(bgCtx, bot.UserID, bot.ID, segID, finNow)
				s.scheduleTopicPreheat(bgCtx, bot.UserID, bot.ID, segID)
				s.scheduleContextPrecompact(bgCtx, bot, segID)
			}
			s.scheduleMemoryExtract(bgCtx, bot.UserID, bot.ID, topicSwitched)

			dto := s.enrichMessageDTO(bgCtx, *lastBubble)
			allDTOs := tracker.collectTurnBubbleDTOs(bgCtx)
			totalBubbles := tracker.totalBubbleCount()
			if len(allDTOs) > totalBubbles {
				totalBubbles = len(allDTOs)
			}
			if totalBubbles <= 0 {
				totalBubbles = 1
			}
			notifSummary := resolveTurnNotificationSummary(tracker.effectiveLastNotifSummary(result), result.NotificationSummary, lastBubble.Content)

			seq := s.appendSyncEvent(bgCtx, bot.UserID, protocol.SyncEntityMessage, lastBubble.ID, protocol.SyncOpUpsert, dto)
			releaseLock(protocol.MessageStatusCompleted, false)
			if source != protocol.ToolApprovalSourceScheduled {
				s.pushDispatcher.NotifyRunFinished(bot.UserID, bot.ID, bot.Name, rs.runID, lastBubble.ID, notifSummary)
			}
			publishEvent(protocol.SSEEventDone, protocol.SSEDonePayload{
				Message:            dto,
				Messages:           allDTOs,
				BubbleCount:        totalBubbles,
				SuppressedNoOutput: false,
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
					BotID:               bot.ID,
					RunID:               rs.runID,
					AssistantMessageID:  lastBubble.ID,
					Status:              protocol.MessageStatusCompleted,
					Reason:              protocol.RunFinishedReasonCompleted,
					Preview:             preview,
					BubbleCount:         totalBubbles,
					NotificationSummary: notifSummary,
					SuppressedNoOutput:  false,
				},
			})
			return
		}

		// Non-FC downgrade (!SendMessageMode): lazily persist single completed assistant reply.
		assistantMsg, err := tracker.createSingleMessage(bgCtx, result.Content, protocol.MessageStatusCompleted)
		if err != nil {
			s.finalizeFailed(bgCtx, rs, bot, tracker, result, recallMeta, allMemEvents, err, deferredErrPayload, releaseLock, publishEvent)
			return
		}
		assistantMsg.Content = result.Content
		assistantMsg.Status = protocol.MessageStatusCompleted
		assistantMsg.RecallMeta = recallMeta
		assistantMsg.MemoryEvents = allMemEvents
		assistantMsg.ToolTraces = result.ToolTraces
		assistantMsg.UIBlocks = result.UIBlocks
		assistantMsg.TokenCount = store.EstimateTokens(result.Content)
		assistantMsg.UpdatedAt = finNow
		if updated, uErr := s.store.UpdateMessage(bgCtx, assistantMsg); uErr == nil {
			assistantMsg = updated
		}
		s.persistMessageToolSteps(bot.UserID, bot.ID, assistantMsg.ID, result.ToolSteps)
		at := assistantMsg.UpdatedAt
		preview := previewSnippet(assistantMsg.Content)
		_ = s.store.UpdateBotLastMessage(bgCtx, bot.UserID, bot.ID, assistantMsg.Seq, &at, preview)

		// V2.9: advance authoritative interactive clock and enqueue debounced background topic_preheat
		// (strictly skipped for unattended/scheduled runs).
		// V2.14: evaluate 70% waterline post-turn and enqueue asynchronous context_precompact.
		if source != protocol.ToolApprovalSourceScheduled && assistantMsg.TopicSegmentID != nil && strings.TrimSpace(*assistantMsg.TopicSegmentID) != "" {
			segID := strings.TrimSpace(*assistantMsg.TopicSegmentID)
			_ = s.store.UpdateTopicSegmentLastUserInteraction(bgCtx, bot.UserID, bot.ID, segID, finNow)
			s.scheduleTopicPreheat(bgCtx, bot.UserID, bot.ID, segID)
			s.scheduleContextPrecompact(bgCtx, bot, segID)
		}
		s.scheduleMemoryExtract(bgCtx, bot.UserID, bot.ID, topicSwitched)

		dto := s.enrichMessageDTO(bgCtx, assistantMsg)
		notifSummary := resolveTurnNotificationSummary("", result.NotificationSummary, assistantMsg.Content)
		seq := s.appendSyncEvent(bgCtx, bot.UserID, protocol.SyncEntityMessage, assistantMsg.ID, protocol.SyncOpUpsert, dto)
		releaseLock(protocol.MessageStatusCompleted, false)
		if source != protocol.ToolApprovalSourceScheduled {
			s.pushDispatcher.NotifyRunFinished(bot.UserID, bot.ID, bot.Name, rs.runID, assistantMsg.ID, notifSummary)
		}
		publishEvent(protocol.SSEEventDone, protocol.SSEDonePayload{
			Message:            dto,
			Messages:           []protocol.MessageDTO{dto},
			BubbleCount:        1,
			SuppressedNoOutput: false,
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
				BotID:               bot.ID,
				RunID:               rs.runID,
				AssistantMessageID:  assistantMsg.ID,
				Status:              protocol.MessageStatusCompleted,
				Reason:              protocol.RunFinishedReasonCompleted,
				Preview:             preview,
				BubbleCount:         1,
				NotificationSummary: notifSummary,
				SuppressedNoOutput:  false,
			},
		})

	default:
		if runErr == nil {
			runErr = errors.New("chat execution failed")
		}
		s.finalizeFailed(bgCtx, rs, bot, tracker, result, recallMeta, allMemEvents, runErr, deferredErrPayload, releaseLock, publishEvent)
	}
}

func hasReceiptToolTraces(traces []protocol.ToolTraceDTO) bool {
	for _, tr := range traces {
		if tr.CapsuleMode == agent.CapsuleModeReceipt {
			return true
		}
	}
	return false
}

func (s *Service) finalizeEmptyCanceled(
	ctx context.Context,
	rs *runState,
	bot store.Bot,
	tracker *turnBubbleTracker,
	releaseLock func(protocol.MessageStatus, bool),
	publishEvent func(protocol.SSEEventType, any),
) {
	var seq int64
	if tracker != nil {
		if deletedID, deleted := tracker.cleanupEmptyCarrier(ctx); deleted {
			seq = s.appendSyncEvent(ctx, bot.UserID, protocol.SyncEntityMessage, deletedID, protocol.SyncOpDelete, map[string]string{"id": deletedID, "bot_id": bot.ID})
		}
	}

	// Release single-flight lock & persist FinalStatus/EmptyCanceled BEFORE publishing terminal SSE stopped!
	if releaseLock != nil {
		releaseLock(protocol.MessageStatusStopped, true)
	}
	publishEvent(protocol.SSEEventStopped, protocol.SSEStoppedPayload{
		Message:       nil,
		EmptyCanceled: true,
		BubbleCount:   0,
	})
	rs.markFinished(protocol.MessageStatusStopped, true)

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventRunFinished,
		UserID:    bot.UserID,
		ChangeSeq: seq,
		Data: protocol.RunFinishedEventData{
			BotID:       bot.ID,
			RunID:       rs.runID,
			Status:      protocol.MessageStatusStopped,
			Reason:      protocol.RunFinishedReasonStopped,
			BubbleCount: 0,
		},
	})
}

func (s *Service) finalizeFailed(
	ctx context.Context,
	rs *runState,
	bot store.Bot,
	tracker *turnBubbleTracker,
	result agent.TurnResult,
	recallMeta *protocol.RecallMetaDTO,
	memEvents []protocol.MemoryEventDTO,
	runErr error,
	deferredErr any,
	releaseLock func(protocol.MessageStatus, bool),
	publishEvent func(protocol.SSEEventType, any),
) {
	if runErr == nil {
		runErr = errors.New("chat execution failed")
	}

	buildErrPayload := func(preserved int) any {
		if deferredErr != nil {
			return enrichErrorPayloadWithPreservedCount(deferredErr, preserved)
		}
		errMsg := runErr.Error()
		if errors.Is(runErr, agent.ErrNoVisibleReplyDelivered) {
			errMsg = "助手未能发出回复，请点击重试"
		}
		return protocol.SSEErrorPayload{
			Code:                 protocol.ErrInternal,
			Message:              errMsg,
			Retryable:            true,
			PreservedBubbleCount: preserved,
		}
	}

	emitErrorOnce := func(preserved int) {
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
			publishEvent(protocol.SSEEventError, buildErrPayload(preserved))
		}
	}

	if tracker != nil && tracker.sendMessageMode {
		totalBubbles := tracker.totalBubbleCount()
		if totalBubbles > 0 {
			// Preserve all already-delivered bubbles in DB as completed!
			lastBubble, _ := tracker.resolveLastBubbleForFinalize(ctx)
			tracker.finalizeDanglingCarrier(ctx, lastBubble)
			var lastID string
			var seq int64
			if lastBubble != nil {
				lastBubble.RecallMeta = recallMeta
				lastBubble.MemoryEvents = memEvents
				lastBubble.ToolTraces = mergeToolTraces(lastBubble.ToolTraces, result.ToolTraces)
				lastBubble.Status = protocol.MessageStatusCompleted
				lastBubble.TurnOutcome = string(protocol.MessageStatusFailed)
				lastBubble.UpdatedAt = s.now()
				if updated, uErr := s.store.UpdateMessage(ctx, *lastBubble); uErr == nil {
					*lastBubble = updated
				}
				s.persistMessageToolSteps(bot.UserID, bot.ID, lastBubble.ID, result.ToolSteps)
				dto := s.enrichMessageDTO(ctx, *lastBubble)
				seq = s.appendSyncEvent(ctx, bot.UserID, protocol.SyncEntityMessage, lastBubble.ID, protocol.SyncOpUpsert, dto)
				lastID = lastBubble.ID
			}
			if releaseLock != nil {
				releaseLock(protocol.MessageStatusFailed, false)
			}
			emitErrorOnce(totalBubbles)
			rs.markFinished(protocol.MessageStatusFailed, false)

			_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
				Event:     protocol.UserEventRunFinished,
				UserID:    bot.UserID,
				ChangeSeq: seq,
				Data: protocol.RunFinishedEventData{
					BotID:              bot.ID,
					RunID:              rs.runID,
					AssistantMessageID: lastID,
					Status:             protocol.MessageStatusFailed,
					Reason:             protocol.RunFinishedReasonFailed,
					BubbleCount:        totalBubbles,
				},
			})
			return
		}

		// 0 bubbles delivered: retain carrier only if it holds UIBlocks/approvals/questions/receipts.
		hasRetained := hasReceiptToolTraces(result.ToolTraces) || len(result.UIBlocks) > 0
		if !hasRetained {
			if anchorID := tracker.currentAnchorID(); anchorID != "" {
				appMap, appErr := s.store.ListToolApprovalsByMessageIDs(ctx, bot.UserID, []string{anchorID})
				qMap, qErr := s.store.ListToolQuestionsByMessageIDs(ctx, bot.UserID, []string{anchorID})
				bhMap, bhErr := s.store.ListBrowserHandoffsByMessageIDs(ctx, bot.UserID, []string{anchorID})
				if (appErr == nil && len(appMap[anchorID]) > 0) || (qErr == nil && len(qMap[anchorID]) > 0) || (bhErr == nil && len(bhMap[anchorID]) > 0) {
					hasRetained = true
				}
			}
		}
		if !hasRetained {
			var seq int64
			if deletedID, deleted := tracker.cleanupEmptyCarrier(ctx); deleted {
				seq = s.appendSyncEvent(ctx, bot.UserID, protocol.SyncEntityMessage, deletedID, protocol.SyncOpDelete, map[string]string{"id": deletedID, "bot_id": bot.ID})
			}
			if releaseLock != nil {
				releaseLock(protocol.MessageStatusFailed, true)
			}
			emitErrorOnce(0)
			rs.markFinished(protocol.MessageStatusFailed, true)

			_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
				Event:     protocol.UserEventRunFinished,
				UserID:    bot.UserID,
				ChangeSeq: seq,
				Data: protocol.RunFinishedEventData{
					BotID:       bot.ID,
					RunID:       rs.runID,
					Status:      protocol.MessageStatusFailed,
					Reason:      protocol.RunFinishedReasonFailed,
					BubbleCount: 0,
				},
			})
			return
		}

		anchorMsg, aErr := tracker.ensureAnchor(ctx, protocol.MessageStatusFailed)
		var seq int64
		var anchorID string
		if aErr == nil {
			if anchorMsg.Status == protocol.MessageStatusStreaming || anchorMsg.Status == "" {
				anchorMsg.Status = protocol.MessageStatusFailed
			}
			anchorMsg.RecallMeta = recallMeta
			anchorMsg.MemoryEvents = memEvents
			anchorMsg.ToolTraces = mergeToolTraces(anchorMsg.ToolTraces, result.ToolTraces)
			if len(anchorMsg.UIBlocks) == 0 && len(result.UIBlocks) > 0 {
				anchorMsg.UIBlocks = result.UIBlocks
			}
			anchorMsg.UpdatedAt = s.now()
			if updated, uErr := s.store.UpdateMessage(ctx, anchorMsg); uErr == nil {
				anchorMsg = updated
			}
			dto := s.enrichMessageDTO(ctx, anchorMsg)
			seq = s.appendSyncEvent(ctx, bot.UserID, protocol.SyncEntityMessage, anchorMsg.ID, protocol.SyncOpUpsert, dto)
			anchorID = anchorMsg.ID
		}
		if releaseLock != nil {
			releaseLock(protocol.MessageStatusFailed, false)
		}
		emitErrorOnce(0)
		rs.markFinished(protocol.MessageStatusFailed, false)
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventRunFinished,
			UserID:    bot.UserID,
			ChangeSeq: seq,
			Data: protocol.RunFinishedEventData{
				BotID:              bot.ID,
				RunID:              rs.runID,
				AssistantMessageID: anchorID,
				Status:             protocol.MessageStatusFailed,
				Reason:             protocol.RunFinishedReasonFailed,
				BubbleCount:        0,
			},
		})
		return
	}

	// Non-FC downgrade (!SendMessageMode): lazily persist only when partial content or artifacts exist.
	partialContent := result.Content
	isZeroBody := strings.TrimSpace(partialContent) == "" &&
		!hasReceiptToolTraces(result.ToolTraces) &&
		len(result.UIBlocks) == 0
	if isZeroBody {
		hasCards := false
		if tracker != nil {
			if anchorID := tracker.currentAnchorID(); anchorID != "" {
				appMap, appErr := s.store.ListToolApprovalsByMessageIDs(ctx, bot.UserID, []string{anchorID})
				qMap, qErr := s.store.ListToolQuestionsByMessageIDs(ctx, bot.UserID, []string{anchorID})
				bhMap, bhErr := s.store.ListBrowserHandoffsByMessageIDs(ctx, bot.UserID, []string{anchorID})
				if (appErr == nil && len(appMap[anchorID]) > 0) || (qErr == nil && len(qMap[anchorID]) > 0) || (bhErr == nil && len(bhMap[anchorID]) > 0) {
					hasCards = true
				}
			}
		}
		if !hasCards {
			var seq int64
			if tracker != nil {
				if deletedID, deleted := tracker.cleanupEmptyCarrier(ctx); deleted {
					seq = s.appendSyncEvent(ctx, bot.UserID, protocol.SyncEntityMessage, deletedID, protocol.SyncOpDelete, map[string]string{"id": deletedID, "bot_id": bot.ID})
				}
			}
			if releaseLock != nil {
				releaseLock(protocol.MessageStatusFailed, true)
			}
			emitErrorOnce(0)
			rs.markFinished(protocol.MessageStatusFailed, true)

			_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
				Event:     protocol.UserEventRunFinished,
				UserID:    bot.UserID,
				ChangeSeq: seq,
				Data: protocol.RunFinishedEventData{
					BotID:       bot.ID,
					RunID:       rs.runID,
					Status:      protocol.MessageStatusFailed,
					Reason:      protocol.RunFinishedReasonFailed,
					BubbleCount: 0,
				},
			})
			return
		}
	}

	var assistantMsg store.Message
	var cErr error
	if tracker != nil {
		assistantMsg, cErr = tracker.createSingleMessage(ctx, partialContent, protocol.MessageStatusFailed)
	}
	var seq int64
	var msgID string
	if cErr == nil && assistantMsg.ID != "" {
		assistantMsg.Content = partialContent
		assistantMsg.Status = protocol.MessageStatusFailed
		assistantMsg.RecallMeta = recallMeta
		assistantMsg.MemoryEvents = memEvents
		assistantMsg.ToolTraces = result.ToolTraces
		if len(assistantMsg.UIBlocks) == 0 && len(result.UIBlocks) > 0 {
			assistantMsg.UIBlocks = result.UIBlocks
		}
		assistantMsg.UpdatedAt = s.now()
		if updated, err := s.store.UpdateMessage(ctx, assistantMsg); err == nil {
			assistantMsg = updated
		}
		dto := s.enrichMessageDTO(ctx, assistantMsg)
		seq = s.appendSyncEvent(ctx, bot.UserID, protocol.SyncEntityMessage, assistantMsg.ID, protocol.SyncOpUpsert, dto)
		msgID = assistantMsg.ID
	}

	if releaseLock != nil {
		releaseLock(protocol.MessageStatusFailed, false)
	}
	emitErrorOnce(0)
	rs.markFinished(protocol.MessageStatusFailed, false)

	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventRunFinished,
		UserID:    bot.UserID,
		ChangeSeq: seq,
		Data: protocol.RunFinishedEventData{
			BotID:              bot.ID,
			RunID:              rs.runID,
			AssistantMessageID: msgID,
			Status:             protocol.MessageStatusFailed,
			Reason:             protocol.RunFinishedReasonFailed,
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
		Kind:        store.JobKindMemoryExtract,
		DedupeKey:   fmt.Sprintf("memory_extract:%s:%s", userID, botID),
		Payload:     payload,
		RunAfter:    runAfter,
		MaxAttempts: 5,
	})
}

func (s *Service) scheduleTopicPreheat(ctx context.Context, userID, botID, segmentID string) {
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	segmentID = strings.TrimSpace(segmentID)
	if userID == "" || botID == "" || segmentID == "" {
		return
	}
	policy := store.DefaultIdleTopicRoutingPolicy()
	if rec, ok, err := s.store.GetSetting(ctx, store.SettingKeyIdleTopicRoutingPolicy); err == nil && ok && len(rec.ValueJSON) > 0 {
		policy = store.ParseIdleTopicRoutingPolicy(rec.ValueJSON)
	}
	if !policy.Enabled {
		return
	}
	now := s.now()
	runAfter := now.Add(time.Duration(policy.PreheatIdleMinutes) * time.Minute)
	payload, _ := json.Marshal(map[string]string{
		"user_id":    userID,
		"bot_id":     botID,
		"segment_id": segmentID,
	})
	_, _ = s.store.EnqueueJob(ctx, store.BGJob{
		Kind:        store.JobKindTopicPreheat,
		DedupeKey:   "topic_preheat:" + segmentID,
		Payload:     payload,
		RunAfter:    runAfter,
		MaxAttempts: 2,
	})
}

func (s *Service) scheduleContextPrecompact(ctx context.Context, bot store.Bot, segmentID string) {
	userID := strings.TrimSpace(bot.UserID)
	botID := strings.TrimSpace(bot.ID)
	segmentID = strings.TrimSpace(segmentID)
	if userID == "" || botID == "" || segmentID == "" {
		return
	}

	seg, err := s.store.GetTopicSegmentByID(ctx, userID, segmentID)
	if err != nil {
		return
	}
	state := strings.TrimSpace(seg.CompactionState)
	if state == "" {
		state = store.CompactionStateNormal
	}
	if seg.Status != store.TopicSegmentOpen || state != store.CompactionStateNormal || seg.LastPromptWasCompacted {
		return
	}

	// V2.12 cost red line short-circuit: never enqueue background pre-compaction when no auxiliary model exists.
	if _, ok := store.ResolveBackgroundSummaryModel(ctx, s.store); !ok {
		return
	}

	model, err := s.resolveBotModel(ctx, bot)
	if err != nil {
		return
	}
	ceiling := chatctx.ResolveCompactionCeiling(ctx, s.store)
	budgets := chatctx.ComputeCompactionBudgets(model.ContextWindow, model.MaxOutputTokens, ceiling)

	wireRatio := chatctx.ComputeWireToEstimateRatio(seg.LastPromptInputTokens, seg.LastPromptEstTokens)
	calibratedEst := int(float64(seg.LastPromptEstTokens) * wireRatio)
	if seg.LastPromptInputTokens < int64(budgets.PrecompactTriggerTokens) && calibratedEst < budgets.PrecompactTriggerTokens {
		return
	}

	// Anti-token-burn debounce (P1-3): if a valid pending snapshot already exists, enforce the
	// 60s refresh cooldown and deduct the kept hot-tail baseline (MinKeepCompactionTurns /
	// budgets.KeptBudgetTokens) so short turns immediately following a 70% snapshot do not
	// re-enqueue redundant context_precompact jobs.
	if seg.PendingCompactedThroughSeq > seg.CompactedThroughSeq && strings.TrimSpace(seg.PendingCompactionSummary) != "" {
		if seg.PendingCompactionCreatedAt != nil && s.now().Sub(*seg.PendingCompactionCreatedAt) < chatctx.PrecompactRefreshCooldown {
			return
		}
		newerMsgs, mErr := s.store.ListMessagesBySeqRange(ctx, userID, botID, seg.PendingCompactedThroughSeq+1, 0)
		if mErr != nil {
			return
		}
		deltaTurns := 0
		deltaTokens := 0
		for _, m := range newerMsgs {
			if m.Status == protocol.MessageStatusSuperseded || m.Status == protocol.MessageStatusFailed || m.Status == protocol.MessageStatusStreaming {
				continue
			}
			if m.TopicSegmentID != nil && strings.TrimSpace(*m.TopicSegmentID) != "" && *m.TopicSegmentID != seg.ID {
				continue
			}
			// Exclude unattended / scheduled assistant broadcasts and hollow carrier shells.
			if m.Role == protocol.MessageRoleAssistant && (m.ParentUserMessageID == nil || strings.TrimSpace(*m.ParentUserMessageID) == "") {
				continue
			}
			if chatctx.IsEmptyCarrierMessage(m) {
				continue
			}
			if m.Role == protocol.MessageRoleUser {
				deltaTurns++
			}
			tok := m.TokenCount
			if tok <= 0 {
				tok = store.EstimateTokens(m.Content)
			}
			deltaTokens += tok
		}
		minTurnsWithHotTail := chatctx.MinKeepCompactionTurns + chatctx.PrecompactRefreshMinDeltaTurns
		minTokensWithHotTail := budgets.KeptBudgetTokens + chatctx.PrecompactRefreshMinDeltaTokens
		if deltaTurns < minTurnsWithHotTail && deltaTokens < minTokensWithHotTail {
			return
		}
	}

	payload, _ := json.Marshal(map[string]any{
		"user_id":           userID,
		"bot_id":            botID,
		"segment_id":        segmentID,
		"context_window":    model.ContextWindow,
		"max_output_tokens": model.MaxOutputTokens,
	})
	_, _ = s.store.EnqueueJob(ctx, store.BGJob{
		Kind:        store.JobKindContextPrecompact,
		DedupeKey:   "context_precompact:" + segmentID,
		Payload:     payload,
		RunAfter:    s.now(),
		MaxAttempts: 2,
	})
}

func (s *Service) enrichMessageDTO(ctx context.Context, m store.Message) protocol.MessageDTO {
	return s.enrichMessageDTOWithStore(ctx, s.store, m)
}

func (s *Service) enrichMessageDTOWithStore(ctx context.Context, st store.Store, m store.Message) protocol.MessageDTO {
	list := s.enrichMessageDTOs(ctx, st, m.UserID, []store.Message{m})
	if len(list) == 0 {
		return m.ToDTO()
	}
	return list[0]
}

func (s *Service) enrichMessageDTOs(ctx context.Context, st store.Store, userID string, msgs []store.Message) []protocol.MessageDTO {
	if len(msgs) == 0 {
		return []protocol.MessageDTO{}
	}
	msgIDs := make([]string, 0, len(msgs))
	for _, m := range msgs {
		msgIDs = append(msgIDs, m.ID)
		if m.ReplyToMessageID != nil && *m.ReplyToMessageID != "" {
			msgIDs = append(msgIDs, *m.ReplyToMessageID)
		}
	}
	attMap, _ := st.ListAttachmentsByMessageIDs(ctx, userID, msgIDs)
	approvalMap, _ := st.ListToolApprovalsByMessageIDs(ctx, userID, msgIDs)
	questionMap, _ := st.ListToolQuestionsByMessageIDs(ctx, userID, msgIDs)
	handoffMap, _ := st.ListBrowserHandoffsByMessageIDs(ctx, userID, msgIDs)

	dtos := make([]protocol.MessageDTO, 0, len(msgs))
	for _, m := range msgs {
		dto := m.ToDTO()
		if atts := attMap[m.ID]; len(atts) > 0 {
			attDTOs := make([]protocol.AttachmentDTO, 0, len(atts))
			for _, a := range atts {
				attDTOs = append(attDTOs, a.ToDTO())
			}
			dto.Attachments = attDTOs
		}
		if apps := approvalMap[m.ID]; len(apps) > 0 {
			appDTOs := make([]protocol.ToolApprovalDTO, 0, len(apps))
			for _, a := range apps {
				appDTOs = append(appDTOs, a.ToDTO())
			}
			dto.Approvals = appDTOs
		}
		if qs := questionMap[m.ID]; len(qs) > 0 {
			qDTOs := make([]protocol.ToolQuestionDTO, 0, len(qs))
			for _, q := range qs {
				qDTOs = append(qDTOs, q.ToDTO())
			}
			dto.Questions = qDTOs
		}
		if hs := handoffMap[m.ID]; len(hs) > 0 {
			hDTOs := make([]protocol.BrowserHandoffDTO, 0, len(hs))
			for _, h := range hs {
				hDTOs = append(hDTOs, h.ToDTO())
			}
			dto.BrowserHandoffs = hDTOs
		}
		if m.ReplyToMessageID != nil && *m.ReplyToMessageID != "" {
			if quoted, err := st.GetMessageByID(ctx, m.UserID, m.BotID, *m.ReplyToMessageID); err == nil {
				dto.ReplyToPreview = &protocol.QuoteReplyPreviewDTO{
					MessageID: quoted.ID,
					Seq:       quoted.Seq,
					Role:      quoted.Role,
					Snippet:   buildMessagePreview(quoted.Content, attMap[quoted.ID]),
					CreatedAt: quoted.CreatedAt,
				}
			}
		}
		dtos = append(dtos, dto)
	}
	return dtos
}

func normalizeAttachmentIDs(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > protocol.MaxAttachmentsPerMessage {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("单条消息最多附带 %d 个附件", protocol.MaxAttachmentsPerMessage))
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, id := range raw {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "attachment_ids cannot contain empty values")
		}
		if _, err := uuid.Parse(trimmed); err != nil {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "attachment_ids must be valid UUIDs")
		}
		if _, dup := seen[trimmed]; dup {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "attachment_ids cannot contain duplicates")
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out, nil
}

func validateModelVisionForAttachments(model store.Model, atts []store.Attachment) error {
	if model.SupportsVision || len(atts) == 0 {
		return nil
	}
	for _, att := range atts {
		if att.Kind == protocol.AttachmentKindImage {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrVisionNotSupported, protocol.VisionUnsupportedMessage)
		}
	}
	return nil
}

func buildMessagePreview(content string, atts []store.Attachment) string {
	if s := previewSnippet(content); s != "" {
		return s
	}
	if len(atts) == 0 {
		return ""
	}
	allImages := true
	for _, a := range atts {
		if a.Kind != protocol.AttachmentKindImage {
			allImages = false
			break
		}
	}
	if allImages {
		if len(atts) == 1 {
			return "[图片]"
		}
		return fmt.Sprintf("[图片 ×%d]", len(atts))
	}
	if len(atts) == 1 {
		return previewSnippet("[文档] " + atts[0].Filename)
	}
	return fmt.Sprintf("[附件 ×%d]", len(atts))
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
	s := textutil.StripMarkdownForPreview(content)
	if utf8.RuneCountInString(s) <= 120 {
		return s
	}
	runes := []rune(s)
	truncated := strings.TrimSpace(string(runes[:120]))
	return truncated + "..."
}

func resolveResumeTimezone(ctx context.Context, st store.Store, userID string, candidates ...string) string {
	for _, c := range candidates {
		tz := strings.TrimSpace(c)
		if tz == "" {
			continue
		}
		if _, err := time.LoadLocation(tz); err == nil {
			return tz
		}
	}
	if st != nil && strings.TrimSpace(userID) != "" {
		if u, err := st.GetUserByID(ctx, userID); err == nil {
			if tz := strings.TrimSpace(u.Timezone); tz != "" {
				if _, lErr := time.LoadLocation(tz); lErr == nil {
					return tz
				}
			}
		}
	}
	return chatctx.DefaultTimeClueTimezone
}
