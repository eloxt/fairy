package chat

import (
	"context"
	"strings"
	"sync"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// filterSendMessageToolSteps strips V2.11 send_message tool calls and their paired tool results
// before persisting cross-turn trajectories into message_tool_steps. Empty steps are omitted and
// remaining steps are re-indexed sequentially starting at 1.
func filterSendMessageToolSteps(steps []store.MessageToolStep) []store.MessageToolStep {
	if len(steps) == 0 {
		return nil
	}
	out := make([]store.MessageToolStep, 0, len(steps))
	nextIdx := 1
	for _, st := range steps {
		removedIDs := make(map[string]struct{})
		keptCalls := make([]store.PersistedToolCall, 0, len(st.ToolCalls))
		for _, tc := range st.ToolCalls {
			if tc.Name == agent.ToolNameSendMessage {
				if id := strings.TrimSpace(tc.ID); id != "" {
					removedIDs[id] = struct{}{}
				}
				continue
			}
			keptCalls = append(keptCalls, tc)
		}
		keptResults := make([]store.PersistedToolResult, 0, len(st.ToolResults))
		for _, tr := range st.ToolResults {
			if tr.ToolName == agent.ToolNameSendMessage {
				continue
			}
			if id := strings.TrimSpace(tr.ToolCallID); id != "" {
				if _, removed := removedIDs[id]; removed {
					continue
				}
			}
			keptResults = append(keptResults, tr)
		}
		if len(keptCalls) == 0 && len(keptResults) == 0 {
			continue
		}
		cp := st
		cp.StepIndex = nextIdx
		cp.ToolCalls = keptCalls
		cp.ToolResults = keptResults
		out = append(out, cp)
		nextIdx++
	}
	return out
}

// resolveTurnNotificationSummary resolves the <=40-rune plain-text notification summary
// with priority: last send_message.notification_summary > <fairy_notification> > last bubble body.
func resolveTurnNotificationSummary(lastSendSummary, resultNotifSummary, lastBubbleContent string) string {
	if s := agent.SanitizeSendMessageNotificationSummary(lastSendSummary); s != "" {
		return s
	}
	if s := agent.SanitizeSendMessageNotificationSummary(resultNotifSummary); s != "" {
		return s
	}
	return agent.SanitizeSendMessageNotificationSummary(lastBubbleContent)
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

type turnBubbleTracker struct {
	mu                    sync.Mutex
	svc                   *Service
	userID                string
	botID                 string
	runID                 string
	parentUserMsgID       string
	topicSegmentID        *string
	sentTimezone          string
	isScheduled           bool
	sendMessageMode       bool
	priorBubbleCount      int
	priorLastBubbleID     string
	priorLastNotifSummary string
	resumeAnchorMsg       *store.Message
	carrierMsg            *store.Message
	deliveredBubbles      []store.Message
	lastNotifSummary      string
}

type turnBubbleTrackerConfig struct {
	UserID                string
	BotID                 string
	RunID                 string
	ParentUserMessageID   string
	TopicSegmentID        *string
	SentTimezone          string
	IsScheduled           bool
	SendMessageMode       bool
	PriorBubbleCount      int
	PriorLastBubbleID     string
	PriorLastNotifSummary string
	ResumeAnchorMsg       *store.Message
}

func newTurnBubbleTracker(svc *Service, cfg turnBubbleTrackerConfig) *turnBubbleTracker {
	var segCopy *string
	if cfg.TopicSegmentID != nil && strings.TrimSpace(*cfg.TopicSegmentID) != "" {
		v := strings.TrimSpace(*cfg.TopicSegmentID)
		segCopy = &v
	}
	var anchorCopy *store.Message
	if cfg.ResumeAnchorMsg != nil {
		cp := *cfg.ResumeAnchorMsg
		anchorCopy = &cp
	}
	return &turnBubbleTracker{
		svc:                   svc,
		userID:                cfg.UserID,
		botID:                 cfg.BotID,
		runID:                 cfg.RunID,
		parentUserMsgID:       strings.TrimSpace(cfg.ParentUserMessageID),
		topicSegmentID:        segCopy,
		sentTimezone:          strings.TrimSpace(cfg.SentTimezone),
		isScheduled:           cfg.IsScheduled,
		sendMessageMode:       cfg.SendMessageMode,
		priorBubbleCount:      cfg.PriorBubbleCount,
		priorLastBubbleID:     strings.TrimSpace(cfg.PriorLastBubbleID),
		priorLastNotifSummary: strings.TrimSpace(cfg.PriorLastNotifSummary),
		resumeAnchorMsg:       anchorCopy,
		lastNotifSummary:      strings.TrimSpace(cfg.PriorLastNotifSummary),
	}
}

func (t *turnBubbleTracker) setTopicSegmentID(segID string) {
	segID = strings.TrimSpace(segID)
	if segID == "" {
		return
	}
	t.mu.Lock()
	v := segID
	t.topicSegmentID = &v
	t.mu.Unlock()
}

func (t *turnBubbleTracker) getTopicSegmentID() *string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.topicSegmentID == nil {
		return nil
	}
	v := *t.topicSegmentID
	return &v
}

func (t *turnBubbleTracker) totalBubbleCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.priorBubbleCount + len(t.deliveredBubbles)
}

func (t *turnBubbleTracker) newBubbleCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.deliveredBubbles)
}

func (t *turnBubbleTracker) lastBubbleID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.deliveredBubbles); n > 0 {
		return t.deliveredBubbles[n-1].ID
	}
	return t.priorLastBubbleID
}

func (t *turnBubbleTracker) lastDeliveredBubble() *store.Message {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.deliveredBubbles); n > 0 {
		cp := t.deliveredBubbles[n-1]
		return &cp
	}
	return nil
}

func (t *turnBubbleTracker) currentAnchorID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.deliveredBubbles); n > 0 {
		return t.deliveredBubbles[n-1].ID
	}
	if t.carrierMsg != nil {
		return t.carrierMsg.ID
	}
	if t.priorLastBubbleID != "" {
		return t.priorLastBubbleID
	}
	if t.resumeAnchorMsg != nil {
		return t.resumeAnchorMsg.ID
	}
	return ""
}

func (t *turnBubbleTracker) effectiveLastNotifSummary(result agent.TurnResult) string {
	t.mu.Lock()
	tracked := t.lastNotifSummary
	t.mu.Unlock()
	if s := strings.TrimSpace(result.LastNotificationSummary); s != "" {
		return s
	}
	return tracked
}

// makeOnSendMessage builds the TurnExecutor OnSendMessage callback that atomically persists
// each completed assistant bubble via store.CreateAssistantBubbleMessage, emits SSEEventMessageBubble,
// and broadcasts UserEventMessageCreated.
func (t *turnBubbleTracker) makeOnSendMessage(
	bgCtx context.Context,
	publishEvent func(protocol.SSEEventType, any),
) func(context.Context, agent.SendMessageBubbleInput) (agent.SendMessageBubbleOutput, error) {
	return func(_ context.Context, in agent.SendMessageBubbleInput) (agent.SendMessageBubbleOutput, error) {
		segID := t.getTopicSegmentID()
		now := t.svc.now()
		saved, err := t.svc.store.CreateAssistantBubbleMessage(bgCtx, store.CreateBubbleParams{
			UserID:              t.userID,
			BotID:               t.botID,
			RunID:               t.runID,
			ParentUserMessageID: t.parentUserMsgID,
			TopicSegmentID:      segID,
			BubbleIndex:         in.BubbleIndex,
			IsCarrier:           false,
			Content:             in.Content,
			Status:              protocol.MessageStatusCompleted,
			SentTimezone:        t.sentTimezone,
			TokenCount:          store.EstimateTokens(in.Content),
			Preview:             previewSnippet(in.Content),
			CreatedAt:           now,
		})
		if err != nil {
			return agent.SendMessageBubbleOutput{}, err
		}

		t.mu.Lock()
		t.deliveredBubbles = append(t.deliveredBubbles, *saved)
		if ns := strings.TrimSpace(in.NotificationSummary); ns != "" {
			t.lastNotifSummary = ns
		}
		t.mu.Unlock()

		dto := t.svc.enrichMessageDTO(bgCtx, *saved)
		if publishEvent != nil {
			publishEvent(protocol.SSEEventMessageBubble, protocol.SSEMessageBubblePayload{
				Message:             dto,
				RunID:               t.runID,
				ParentUserMessageID: t.parentUserMsgID,
				BubbleIndex:         saved.BubbleIndex,
				HasMoreToolWork:     in.HasMoreToolWork,
			})
		}
		_ = realtime.PublishUserEvent(bgCtx, t.svc.bus, protocol.UserEventEnvelope{
			Event:  protocol.UserEventMessageCreated,
			UserID: t.userID,
			Data: protocol.MessageCreatedEventData{
				BotID:   t.botID,
				Message: dto,
			},
		})

		return agent.SendMessageBubbleOutput{
			MessageID:   saved.ID,
			BubbleIndex: saved.BubbleIndex,
		}, nil
	}
}

// ensureAnchor returns the latest delivered bubble if one exists in this run, otherwise an existing
// carrier/resume anchor, or lazily creates a single IsCarrier=true assistant row in storage.
func (t *turnBubbleTracker) ensureAnchor(ctx context.Context, carrierStatus protocol.MessageStatus) (store.Message, error) {
	t.mu.Lock()
	if n := len(t.deliveredBubbles); n > 0 {
		id := t.deliveredBubbles[n-1].ID
		fallback := t.deliveredBubbles[n-1]
		t.mu.Unlock()
		if latest, err := t.svc.store.GetMessageByID(ctx, t.userID, t.botID, id); err == nil {
			return latest, nil
		}
		return fallback, nil
	}
	if t.carrierMsg != nil {
		id := t.carrierMsg.ID
		fallback := *t.carrierMsg
		t.mu.Unlock()
		if latest, err := t.svc.store.GetMessageByID(ctx, t.userID, t.botID, id); err == nil {
			return latest, nil
		}
		return fallback, nil
	}
	// In V2.11 SendMessageMode, never mutate a pre-pause bubble or carrier as a scratch anchor
	// for post-resume artifacts; allocate a fresh carrier row that finalizeDanglingCarrier will
	// migrate onto the next delivered bubble (or retain if the resumed segment ends with 0 bubbles).
	if !t.sendMessageMode && t.resumeAnchorMsg != nil {
		id := t.resumeAnchorMsg.ID
		fallback := *t.resumeAnchorMsg
		t.mu.Unlock()
		if latest, err := t.svc.store.GetMessageByID(ctx, t.userID, t.botID, id); err == nil {
			return latest, nil
		}
		return fallback, nil
	}
	segID := t.topicSegmentID
	t.mu.Unlock()

	if carrierStatus == "" {
		carrierStatus = protocol.MessageStatusStreaming
	}
	created, err := t.svc.store.CreateAssistantBubbleMessage(ctx, store.CreateBubbleParams{
		UserID:              t.userID,
		BotID:               t.botID,
		RunID:               t.runID,
		ParentUserMessageID: t.parentUserMsgID,
		TopicSegmentID:      segID,
		BubbleIndex:         0,
		IsCarrier:           true,
		Content:             "",
		Status:              carrierStatus,
		SentTimezone:        t.sentTimezone,
		CreatedAt:           t.svc.now(),
	})
	if err != nil {
		return store.Message{}, err
	}
	t.mu.Lock()
	cp := *created
	t.carrierMsg = &cp
	t.mu.Unlock()
	return *created, nil
}

// createSingleMessage lazily creates (or reuses an existing resume/carrier row for) the single
// assistant message in non-FC downgrade mode (!SendMessageMode).
func (t *turnBubbleTracker) createSingleMessage(ctx context.Context, content string, status protocol.MessageStatus) (store.Message, error) {
	t.mu.Lock()
	if t.resumeAnchorMsg != nil {
		id := t.resumeAnchorMsg.ID
		fallback := *t.resumeAnchorMsg
		t.mu.Unlock()
		if latest, err := t.svc.store.GetMessageByID(ctx, t.userID, t.botID, id); err == nil {
			return latest, nil
		}
		return fallback, nil
	}
	if t.carrierMsg != nil {
		id := t.carrierMsg.ID
		fallback := *t.carrierMsg
		t.mu.Unlock()
		msg := fallback
		if latest, err := t.svc.store.GetMessageByID(ctx, t.userID, t.botID, id); err == nil {
			msg = latest
		}
		msg.IsCarrier = false
		return msg, nil
	}
	segID := t.topicSegmentID
	t.mu.Unlock()

	created, err := t.svc.store.CreateAssistantBubbleMessage(ctx, store.CreateBubbleParams{
		UserID:              t.userID,
		BotID:               t.botID,
		RunID:               t.runID,
		ParentUserMessageID: t.parentUserMsgID,
		TopicSegmentID:      segID,
		BubbleIndex:         0,
		IsCarrier:           false,
		Content:             content,
		Status:              status,
		SentTimezone:        t.sentTimezone,
		TokenCount:          store.EstimateTokens(content),
		Preview:             previewSnippet(content),
		CreatedAt:           t.svc.now(),
	})
	if err != nil {
		return store.Message{}, err
	}
	t.mu.Lock()
	t.deliveredBubbles = append(t.deliveredBubbles, *created)
	t.mu.Unlock()
	return *created, nil
}

// resolveLastBubbleForFinalize returns the freshest store.Message for the last delivered bubble
// of this turn (including bubbles delivered prior to an approval/question pause).
func (t *turnBubbleTracker) resolveLastBubbleForFinalize(ctx context.Context) (*store.Message, error) {
	id := t.lastBubbleID()
	if id == "" {
		return nil, nil
	}
	msg, err := t.svc.store.GetMessageByID(ctx, t.userID, t.botID, id)
	if err != nil {
		if last := t.lastDeliveredBubble(); last != nil {
			return last, nil
		}
		return nil, err
	}
	return &msg, nil
}

// collectTurnBubbleDTOs returns all non-superseded visible assistant bubbles for this turn in seq ASC order.
func (t *turnBubbleTracker) collectTurnBubbleDTOs(ctx context.Context) []protocol.MessageDTO {
	if t.parentUserMsgID != "" {
		rows, err := t.svc.store.ListTurnAssistantMessages(ctx, t.userID, t.botID, t.parentUserMsgID)
		if err == nil {
			visible := make([]store.Message, 0, len(rows))
			for _, m := range rows {
				if m.Status == protocol.MessageStatusSuperseded || m.IsCarrier {
					continue
				}
				visible = append(visible, m)
			}
			if len(visible) > 0 {
				return t.svc.enrichMessageDTOs(ctx, t.svc.store, t.userID, visible)
			}
		}
	}
	t.mu.Lock()
	ids := make([]string, 0, len(t.deliveredBubbles))
	fallbacks := make([]store.Message, 0, len(t.deliveredBubbles))
	for _, m := range t.deliveredBubbles {
		ids = append(ids, m.ID)
		fallbacks = append(fallbacks, m)
	}
	t.mu.Unlock()
	if len(ids) == 0 {
		return nil
	}
	fresh := make([]store.Message, 0, len(ids))
	for i, id := range ids {
		if m, err := t.svc.store.GetMessageByID(ctx, t.userID, t.botID, id); err == nil {
			fresh = append(fresh, m)
		} else {
			fresh = append(fresh, fallbacks[i])
		}
	}
	return t.svc.enrichMessageDTOs(ctx, t.svc.store, t.userID, fresh)
}

// finalizeDanglingCarrier ensures any carrier row lazily created before the first bubble is never
// left stuck in streaming: if it holds only transient UIBlocks/TodoItems/ToolTraces (no approval
// or question cards) and a real bubble was delivered, those artifacts are migrated onto lastBubble
// and the redundant carrier row is deleted; otherwise if it holds cards it becomes completed, and
// if completely empty it is deleted.
func (t *turnBubbleTracker) finalizeDanglingCarrier(ctx context.Context, lastBubble *store.Message) {
	t.mu.Lock()
	carrier := t.carrierMsg
	t.mu.Unlock()
	if carrier == nil {
		return
	}
	latest, err := t.svc.store.GetMessageByID(ctx, t.userID, t.botID, carrier.ID)
	if err != nil {
		return
	}
	appMap, _ := t.svc.store.ListToolApprovalsByMessageIDs(ctx, t.userID, []string{latest.ID})
	qMap, _ := t.svc.store.ListToolQuestionsByMessageIDs(ctx, t.userID, []string{latest.ID})
	bhMap, _ := t.svc.store.ListBrowserHandoffsByMessageIDs(ctx, t.userID, []string{latest.ID})
	hasCards := len(appMap[latest.ID]) > 0 || len(qMap[latest.ID]) > 0 || len(bhMap[latest.ID]) > 0
	if !hasCards && lastBubble != nil && lastBubble.ID != latest.ID && strings.TrimSpace(latest.Content) == "" {
		if len(lastBubble.UIBlocks) == 0 && len(latest.UIBlocks) > 0 {
			lastBubble.UIBlocks = latest.UIBlocks
		}
		if len(lastBubble.TodoItems) == 0 && len(latest.TodoItems) > 0 {
			lastBubble.TodoItems = latest.TodoItems
		}
		if len(latest.ToolTraces) > 0 {
			lastBubble.ToolTraces = mergeToolTraces(latest.ToolTraces, lastBubble.ToolTraces)
		}
		_ = t.svc.store.DeleteMessage(ctx, t.userID, t.botID, latest.ID)
		_ = t.svc.appendSyncEvent(ctx, t.userID, protocol.SyncEntityMessage, latest.ID, protocol.SyncOpDelete, map[string]string{"id": latest.ID, "bot_id": t.botID})
		t.mu.Lock()
		t.carrierMsg = nil
		t.mu.Unlock()
		return
	}
	hasArtifacts := hasCards ||
		len(latest.UIBlocks) > 0 ||
		len(latest.TodoItems) > 0 ||
		hasReceiptToolTraces(latest.ToolTraces)
	if !hasArtifacts && strings.TrimSpace(latest.Content) == "" {
		_ = t.svc.store.DeleteMessage(ctx, t.userID, t.botID, latest.ID)
		_ = t.svc.appendSyncEvent(ctx, t.userID, protocol.SyncEntityMessage, latest.ID, protocol.SyncOpDelete, map[string]string{"id": latest.ID, "bot_id": t.botID})
		t.mu.Lock()
		t.carrierMsg = nil
		t.mu.Unlock()
		return
	}
	if latest.Status == protocol.MessageStatusStreaming {
		latest.Status = protocol.MessageStatusCompleted
		latest.UpdatedAt = t.svc.now()
		if updated, uErr := t.svc.store.UpdateMessage(ctx, latest); uErr == nil {
			dto := t.svc.enrichMessageDTO(ctx, updated)
			seq := t.svc.appendSyncEvent(ctx, t.userID, protocol.SyncEntityMessage, updated.ID, protocol.SyncOpUpsert, dto)
			_ = realtime.PublishUserEvent(ctx, t.svc.bus, protocol.UserEventEnvelope{
				Event:     protocol.UserEventMessageCreated,
				UserID:    t.userID,
				ChangeSeq: seq,
				Data: protocol.MessageCreatedEventData{
					BotID:   t.botID,
					Message: dto,
				},
			})
		}
	}
}

// cleanupEmptyCarrier deletes a lazily created carrier row when a turn ends with zero visible output
// and the carrier holds no retained cards/artifacts. Returns the deleted ID if one was deleted.
func (t *turnBubbleTracker) cleanupEmptyCarrier(ctx context.Context) (string, bool) {
	t.mu.Lock()
	carrier := t.carrierMsg
	t.mu.Unlock()
	if carrier == nil {
		return "", false
	}
	latest, err := t.svc.store.GetMessageByID(ctx, t.userID, t.botID, carrier.ID)
	if err != nil {
		return "", false
	}
	appMap, appErr := t.svc.store.ListToolApprovalsByMessageIDs(ctx, t.userID, []string{latest.ID})
	qMap, qErr := t.svc.store.ListToolQuestionsByMessageIDs(ctx, t.userID, []string{latest.ID})
	bhMap, bhErr := t.svc.store.ListBrowserHandoffsByMessageIDs(ctx, t.userID, []string{latest.ID})
	if appErr != nil || qErr != nil || bhErr != nil ||
		len(appMap[latest.ID]) > 0 ||
		len(qMap[latest.ID]) > 0 ||
		len(bhMap[latest.ID]) > 0 ||
		len(latest.UIBlocks) > 0 ||
		len(latest.TodoItems) > 0 ||
		hasReceiptToolTraces(latest.ToolTraces) ||
		strings.TrimSpace(latest.Content) != "" {
		return "", false
	}
	_ = t.svc.store.DeleteMessage(ctx, t.userID, t.botID, latest.ID)
	return latest.ID, true
}

// patchAgentEvent ensures artifact SSE events carry the resolved anchor message ID when
// TurnExecutor started without a pre-created assistant placeholder.
func (t *turnBubbleTracker) patchAgentEvent(evt agent.AgentEvent) agent.AgentEvent {
	switch evt.Type {
	case protocol.SSEEventUIBlockAdded:
		if p, ok := evt.Data.(protocol.SSEUIBlockAddedPayload); ok && strings.TrimSpace(p.MessageID) == "" {
			if id := t.currentAnchorID(); id != "" {
				p.MessageID = id
				evt.Data = p
			}
		}
	case protocol.SSEEventTodoUpdated:
		if p, ok := evt.Data.(protocol.SSETodoUpdatedPayload); ok && strings.TrimSpace(p.MessageID) == "" {
			if id := t.currentAnchorID(); id != "" {
				p.MessageID = id
				evt.Data = p
			}
		}
	}
	return evt
}

func enrichErrorPayloadWithPreservedCount(payload any, preserved int) any {
	if preserved <= 0 {
		return payload
	}
	switch p := payload.(type) {
	case protocol.SSEErrorPayload:
		if p.PreservedBubbleCount == 0 {
			p.PreservedBubbleCount = preserved
		}
		return p
	case *protocol.SSEErrorPayload:
		if p != nil {
			cp := *p
			if cp.PreservedBubbleCount == 0 {
				cp.PreservedBubbleCount = preserved
			}
			return cp
		}
	case store.SSEErrorPayloadV25:
		if p.PreservedBubbleCount == 0 {
			p.PreservedBubbleCount = preserved
		}
		return p
	case *store.SSEErrorPayloadV25:
		if p != nil {
			cp := *p
			if cp.PreservedBubbleCount == 0 {
				cp.PreservedBubbleCount = preserved
			}
			return cp
		}
	}
	return payload
}
