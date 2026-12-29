package store

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func cloneMessageV211(msg Message) Message {
	cp := msg
	if msg.ClientMsgID != nil {
		v := *msg.ClientMsgID
		cp.ClientMsgID = &v
	}
	if msg.ReplyToMessageID != nil {
		v := *msg.ReplyToMessageID
		cp.ReplyToMessageID = &v
	}
	if msg.ParentUserMessageID != nil {
		v := *msg.ParentUserMessageID
		cp.ParentUserMessageID = &v
	}
	if msg.TopicSegmentID != nil {
		v := *msg.TopicSegmentID
		cp.TopicSegmentID = &v
	}
	if msg.RunID != nil {
		v := *msg.RunID
		cp.RunID = &v
	}
	if len(msg.ToolTraces) > 0 {
		cp.ToolTraces = append([]protocol.ToolTraceDTO(nil), msg.ToolTraces...)
	}
	if len(msg.Citations) > 0 {
		cp.Citations = append([]protocol.CitationDTO(nil), msg.Citations...)
	}
	if len(msg.UIBlocks) > 0 {
		cp.UIBlocks = cloneUIBlocks(msg.UIBlocks)
	}
	if len(msg.TodoItems) > 0 {
		cp.TodoItems = append([]protocol.TodoItemDTO(nil), msg.TodoItems...)
	}
	if len(msg.TimeClues) > 0 {
		cp.TimeClues = append([]TimeClueDTO(nil), msg.TimeClues...)
	}
	return cp
}

func (m *MemoryStore) GetAdminSystemPromptConfig(_ context.Context) (*AdminSystemPromptConfig, error) {
	unlock := m.lock()
	defer unlock()
	rec, ok := m.state.settings[AdminSystemPromptSettingKey]
	if !ok || len(rec.ValueJSON) == 0 || string(rec.ValueJSON) == "null" {
		return nil, nil
	}
	var cfg AdminSystemPromptConfig
	if err := json.Unmarshal(rec.ValueJSON, &cfg); err != nil {
		return nil, err
	}
	return cloneAdminSystemPromptConfig(&cfg), nil
}

func (m *MemoryStore) SaveAdminSystemPromptConfig(_ context.Context, update AdminSystemPromptUpdate) (*AdminSystemPromptConfig, error) {
	unlock := m.lock()
	defer unlock()

	now := update.Now.UTC()
	if update.Now.IsZero() {
		now = time.Now().UTC()
	}

	var curVersion, curForce int64
	if rec, ok := m.state.settings[AdminSystemPromptSettingKey]; ok && len(rec.ValueJSON) > 0 && string(rec.ValueJSON) != "null" {
		var cur AdminSystemPromptConfig
		if err := json.Unmarshal(rec.ValueJSON, &cur); err != nil {
			return nil, err
		}
		curVersion = cur.Version
		curForce = cur.ForceEffectiveVersion
	}

	if update.ExpectedVersion != nil && *update.ExpectedVersion != curVersion {
		return nil, ErrConflict
	}

	nextVersion := curVersion + 1
	nextForce := curForce
	if update.ApplyImmediately {
		nextForce = nextVersion
	}

	cfg := AdminSystemPromptConfig{
		Template:              update.Template,
		IsDefault:             update.IsDefault,
		Version:               nextVersion,
		ForceEffectiveVersion: nextForce,
		UpdatedBy:             strings.TrimSpace(update.UpdatedBy),
		UpdatedByName:         strings.TrimSpace(update.UpdatedByName),
		UpdatedAt:             &now,
		SHA256Prefix:          strings.TrimSpace(update.SHA256Prefix),
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	m.state.settings[AdminSystemPromptSettingKey] = SettingRecord{
		Key:       AdminSystemPromptSettingKey,
		ValueJSON: raw,
		UpdatedAt: now,
	}
	return cloneAdminSystemPromptConfig(&cfg), nil
}

func (m *MemoryStore) CreateAssistantBubbleMessage(_ context.Context, params CreateBubbleParams) (*Message, error) {
	unlock := m.lock()
	defer unlock()

	userID := strings.TrimSpace(params.UserID)
	botID := strings.TrimSpace(params.BotID)
	if userID == "" || botID == "" {
		return nil, ErrNotFound
	}
	bot, ok := m.state.bots[botID]
	if !ok || bot.UserID != userID || bot.DeletedAt != nil {
		return nil, ErrNotFound
	}

	msgID := strings.TrimSpace(params.ID)
	if msgID == "" {
		msgID = uuid.NewString()
	}
	status := params.Status
	if status == "" {
		status = protocol.MessageStatusCompleted
	}
	bubbleIndex := params.BubbleIndex
	if bubbleIndex < 0 {
		bubbleIndex = 0
	}
	now := params.CreatedAt.UTC()
	if params.CreatedAt.IsZero() {
		now = time.Now().UTC()
	}

	var runIDPtr *string
	if r := strings.TrimSpace(params.RunID); r != "" {
		runIDPtr = &r
	}
	var parentUserIDPtr *string
	if p := strings.TrimSpace(params.ParentUserMessageID); p != "" {
		parentUserIDPtr = &p
	}
	var topicSegIDPtr *string
	if params.TopicSegmentID != nil {
		if seg := strings.TrimSpace(*params.TopicSegmentID); seg != "" {
			topicSegIDPtr = &seg
		}
	}

	m.state.botNextSeq[botID]++
	nextSeq := m.state.botNextSeq[botID]

	msg := Message{
		ID:                  msgID,
		BotID:               botID,
		UserID:              userID,
		Seq:                 nextSeq,
		Role:                protocol.MessageRoleAssistant,
		Content:             params.Content,
		Status:              status,
		ParentUserMessageID: parentUserIDPtr,
		TopicSegmentID:      topicSegIDPtr,
		RunID:               runIDPtr,
		BubbleIndex:         bubbleIndex,
		IsCarrier:           params.IsCarrier,
		SentTimezone:        params.SentTimezone,
		SearchTokens:        messageSearchTokensForMemoryStore(params.Content, status),
		TokenCount:          params.TokenCount,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	m.state.messages[msg.ID] = cloneMessageV211(msg)

	updatePreview := !params.IsCarrier || strings.TrimSpace(params.Preview) != ""
	preview := strings.TrimSpace(params.Preview)
	if updatePreview && preview == "" && !params.IsCarrier {
		preview = truncateBubblePreview(params.Content, 120)
	}
	if msg.Seq >= bot.LastMessageSeq {
		bot.LastMessageSeq = msg.Seq
		at := now
		bot.LastMessageAt = &at
		if updatePreview {
			bot.LastMessagePreview = preview
		}
	}
	bot.UpdatedAt = now
	m.state.bots[botID] = bot

	payload, err := json.Marshal(msg.ToDTO())
	if err != nil {
		return nil, err
	}
	m.state.nextSyncSeq++
	m.state.syncEvents = append(m.state.syncEvents, SyncEvent{
		ChangeSeq:  m.state.nextSyncSeq,
		UserID:     userID,
		EntityType: protocol.SyncEntityMessage,
		EntityID:   msg.ID,
		Op:         protocol.SyncOpUpsert,
		Payload:    payload,
		CreatedAt:  now,
	})

	cp := cloneMessageV211(msg)
	return &cp, nil
}

func (m *MemoryStore) SupersedeTurnAssistantMessages(_ context.Context, userID, botID, parentUserMsgID string) ([]string, error) {
	unlock := m.lock()
	defer unlock()

	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	parentUserMsgID = strings.TrimSpace(parentUserMsgID)
	if userID == "" || botID == "" || parentUserMsgID == "" {
		return nil, nil
	}

	now := time.Now().UTC()
	var updated []Message
	for id, msg := range m.state.messages {
		if msg.UserID != userID || msg.BotID != botID || msg.Role != protocol.MessageRoleAssistant {
			continue
		}
		if msg.ParentUserMessageID == nil || *msg.ParentUserMessageID != parentUserMsgID {
			continue
		}
		if msg.Status == protocol.MessageStatusSuperseded {
			continue
		}
		msg.Status = protocol.MessageStatusSuperseded
		msg.SearchTokens = ""
		msg.UpdatedAt = now
		m.state.messages[id] = cloneMessageV211(msg)
		updated = append(updated, cloneMessageV211(msg))
	}

	sort.Slice(updated, func(i, j int) bool { return updated[i].Seq < updated[j].Seq })
	ids := make([]string, 0, len(updated))
	for _, msg := range updated {
		payload, err := json.Marshal(msg.ToDTO())
		if err != nil {
			return nil, err
		}
		m.state.nextSyncSeq++
		m.state.syncEvents = append(m.state.syncEvents, SyncEvent{
			ChangeSeq:  m.state.nextSyncSeq,
			UserID:     userID,
			EntityType: protocol.SyncEntityMessage,
			EntityID:   msg.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
			CreatedAt:  now,
		})
		ids = append(ids, msg.ID)
	}
	return ids, nil
}

func (m *MemoryStore) ListTurnAssistantMessages(_ context.Context, userID, botID, parentUserMsgID string) ([]Message, error) {
	unlock := m.lock()
	defer unlock()

	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	parentUserMsgID = strings.TrimSpace(parentUserMsgID)
	if userID == "" || botID == "" || parentUserMsgID == "" {
		return nil, nil
	}

	var out []Message
	for _, msg := range m.state.messages {
		if msg.UserID != userID || msg.BotID != botID || msg.Role != protocol.MessageRoleAssistant {
			continue
		}
		if msg.ParentUserMessageID == nil || *msg.ParentUserMessageID != parentUserMsgID {
			continue
		}
		out = append(out, cloneMessageV211(msg))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, nil
}

func (m *MemoryStore) UpdateTopicSegmentSystemPrompt(_ context.Context, userID, segmentID string, version int64, snapshot, hash string) error {
	unlock := m.lock()
	defer unlock()

	userID = strings.TrimSpace(userID)
	segmentID = strings.TrimSpace(segmentID)
	seg, ok := m.state.topicSegments[segmentID]
	if !ok || seg.UserID != userID {
		return ErrNotFound
	}
	if version < 0 {
		version = 0
	}
	seg.SystemPromptVersion = version
	seg.SystemPromptSnapshot = snapshot
	seg.SystemPromptHash = strings.TrimSpace(hash)
	seg.UpdatedAt = time.Now().UTC()
	m.state.topicSegments[segmentID] = cloneTopicSegment(seg)
	return nil
}
