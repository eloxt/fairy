package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
	"github.com/google/uuid"
)

// MemoryRecord is a lightweight representation stored in MemoryStore to verify bot-delete isolation in Phase 1 tests.
type MemoryRecord struct {
	ID      string
	UserID  string
	BotID   *string // nil => global personal profile memory
	Content string
}

type MessageRecord struct {
	ID      string
	UserID  string
	BotID   string
	Content string
}

type TopicSegmentRecord struct {
	ID     string
	UserID string
	BotID  string
}

type BlocklistRecord struct {
	ID         string
	UserID     string
	BotID      *string // nil => global blocklist entry
	IntentText string
}

type memState struct {
	users           map[string]User
	userAvatars     map[string]UserAvatar
	sessions        map[string]UserSession
	resetCodes      map[string]PasswordResetCode
	models          map[string]Model
	settings        map[string]SettingRecord
	bots            map[string]Bot
	botSections     map[string]BotSection
	usage           []UsageEntry
	syncEvents      []SyncEvent
	nextSyncSeq     int64
	memories        map[string]Memory
	memoryRevisions map[string]MemoryRevision
	messages        map[string]Message
	botNextSeq      map[string]int64
	topicSegments   map[string]TopicSegment
	blocklist       map[string]MemoryBlocklistItem
	jobs                 map[string]BGJob
	attachments          map[string]Attachment
	blobGC               map[string]AttachmentBlobGC
	oauthApps            map[string]OAuthConnectorApp
	oauthAppIcons        map[string]OAuthConnectorAppIcon
	oauthStates          map[string]OAuthState
	userOAuthConns       map[string]UserOAuthConnection // key: userID + ":" + appID
	mcpServers           map[string]MCPServer
	userMCPPrefs         map[string]UserMCPPreference    // key: userID + ":" + mcpServerID
	botConnectorOverride map[string]BotConnectorOverride // key: botID + ":" + sourceKey
	toolApprovals        map[string]ToolApproval
	schedules            map[string]Schedule
	scheduleRuns         map[string]ScheduleRun
	scheduleRunWindows   map[string]string // key: scheduleID + "|" + windowKey -> runID
	toolOverflowBlobs    map[string]ToolOverflowBlob // key: userID + ":" + refID
	toolQuestions        map[string]ToolQuestion
	memorySleepRuns      map[string]MemorySleepRun
	scheduledSends       map[string]BotScheduledSend
	messageTurnContexts  map[string]MessageTurnContext // key: message_id
	messageToolSteps     map[string]MessageToolStep    // key: step id
	pushTokens           map[string]UserPushToken      // key: id
	emailAccounts        map[string]UserEmailAccount   // key: id
	emailSendReceipts    map[string]EmailSendReceipt   // key: operation_id
	emailFolderCursors   map[string]EmailFolderCursor  // key: id
	emailAutomations     map[string]EmailAutomation    // key: id
	emailAutomationRuns  map[string]EmailAutomationRun // key: id
	emailRunDedupe       map[string]string             // key: automationID|uidValidity|emailUID -> runID
	browserHandoffs      map[string]BrowserHandoff     // key: id
	skills               map[string]Skill              // key: id
	skillAssets          map[string]SkillAsset         // key: id
}

func newMemState() *memState {
	now := time.Now().UTC()
	return &memState{
		users:       make(map[string]User),
		userAvatars: make(map[string]UserAvatar),
		sessions:    make(map[string]UserSession),
		resetCodes: make(map[string]PasswordResetCode),
		models:     make(map[string]Model),
		settings: map[string]SettingRecord{
			"memory_budget": {
				Key:       "memory_budget",
				ValueJSON: []byte(`{"hot_max_tokens":2500,"hot_max_count":100,"soft_buffer_ratio":0.2}`),
				UpdatedAt: now,
			},
			"personal_mcp_policy": {
				Key:       "personal_mcp_policy",
				ValueJSON: []byte(`{"allow_personal_mcp":true,"max_per_user":10}`),
				UpdatedAt: now,
			},
			"schedule_policy": {
				Key:       "schedule_policy",
				ValueJSON: []byte(`{"max_active_per_user":20,"catchup_window_minutes":15,"once_late_notice_max_hours":24,"max_consecutive_failures":3}`),
				UpdatedAt: now,
			},
			"web_search_config": {
				Key:       "web_search_config",
				ValueJSON: []byte(`{"enabled":false,"provider":"exa","base_url":"","api_key_enc":"","search_type":"auto","content_mode":"highlights","num_results":5,"max_characters":2000,"max_age_hours":-1,"timeout_seconds":15}`),
				UpdatedAt: now,
			},
			"memory_sleep_policy": {
				Key:       "memory_sleep_policy",
				ValueJSON: []byte(`{"enabled":true,"daily_time":"03:00","temporary_grace_days":7,"similarity_merge_threshold":0.95,"llm_merge_low":0.75,"llm_batch_size":20,"max_cluster_size":50,"max_llm_calls_per_user_run":10,"max_users_per_tick":20,"consecutive_fail_backoff":3}`),
				UpdatedAt: now,
			},
			"memory_v3_policy": {
				Key:       "memory_v3_policy",
				ValueJSON: []byte(`{"procedural_max_count":15,"procedural_max_tokens":600,"query_rewrite_enabled":true,"query_rewrite_timeout_ms":1500,"query_rewrite_cb_threshold":3,"query_rewrite_cb_cooldown_minutes":30,"query_rewrite_fallback_to_main":false,"backfill_batch_size":200,"recall_light_gate_enabled":true}`),
				UpdatedAt: now,
			},
			SettingKeyIdleTopicRoutingPolicy: {
				Key:       SettingKeyIdleTopicRoutingPolicy,
				ValueJSON: []byte(`{"enabled":true,"idle_minutes":30,"long_idle_hours":24,"min_turns":4,"min_tokens":2000,"timeout_ms":1000,"circuit_failures":3,"circuit_cooldown_minutes":30,"preheat_idle_minutes":10,"carryover_max_tokens":300,"decision_related_threshold":0.7}`),
				UpdatedAt: now,
			},
			SettingKeyEmailPolicy: {
				Key:       SettingKeyEmailPolicy,
				ValueJSON: []byte(`{"max_accounts_per_user":10,"max_active_automations_per_user":20,"spend_guard_unread_limit":3,"max_consecutive_failures":5,"poll_active_seconds":15,"poll_normal_seconds":60,"poll_idle_seconds":300,"poll_max_backoff_seconds":900,"gate_confidence_threshold":0.65,"run_retention_days":30}`),
				UpdatedAt: now,
			},
		},
		bots:                 make(map[string]Bot),
		botSections:          make(map[string]BotSection),
		usage:                make([]UsageEntry, 0),
		syncEvents:           make([]SyncEvent, 0),
		nextSyncSeq:          0,
		memories:             make(map[string]Memory),
		memoryRevisions:      make(map[string]MemoryRevision),
		messages:             make(map[string]Message),
		botNextSeq:           make(map[string]int64),
		topicSegments:        make(map[string]TopicSegment),
		blocklist:            make(map[string]MemoryBlocklistItem),
		jobs:                 make(map[string]BGJob),
		attachments:          make(map[string]Attachment),
		blobGC:               make(map[string]AttachmentBlobGC),
		oauthApps:            make(map[string]OAuthConnectorApp),
		oauthAppIcons:        make(map[string]OAuthConnectorAppIcon),
		oauthStates:          make(map[string]OAuthState),
		userOAuthConns:       make(map[string]UserOAuthConnection),
		mcpServers:           make(map[string]MCPServer),
		userMCPPrefs:         make(map[string]UserMCPPreference),
		botConnectorOverride: make(map[string]BotConnectorOverride),
		toolApprovals:        make(map[string]ToolApproval),
		schedules:            make(map[string]Schedule),
		scheduleRuns:         make(map[string]ScheduleRun),
		scheduleRunWindows:   make(map[string]string),
		toolOverflowBlobs:    make(map[string]ToolOverflowBlob),
		toolQuestions:        make(map[string]ToolQuestion),
		memorySleepRuns:      make(map[string]MemorySleepRun),
		scheduledSends:       make(map[string]BotScheduledSend),
		messageTurnContexts:  make(map[string]MessageTurnContext),
		messageToolSteps:     make(map[string]MessageToolStep),
		pushTokens:           make(map[string]UserPushToken),
		emailAccounts:        make(map[string]UserEmailAccount),
		emailSendReceipts:    make(map[string]EmailSendReceipt),
		emailFolderCursors:   make(map[string]EmailFolderCursor),
		emailAutomations:     make(map[string]EmailAutomation),
		emailAutomationRuns:  make(map[string]EmailAutomationRun),
		emailRunDedupe:       make(map[string]string),
		browserHandoffs:      make(map[string]BrowserHandoff),
		skills:               make(map[string]Skill),
		skillAssets:          make(map[string]SkillAsset),
	}
}

func (s *memState) clone() *memState {
	cp := &memState{
		users:           make(map[string]User, len(s.users)),
		userAvatars:     make(map[string]UserAvatar, len(s.userAvatars)),
		sessions:        make(map[string]UserSession, len(s.sessions)),
		resetCodes:      make(map[string]PasswordResetCode, len(s.resetCodes)),
		models:          make(map[string]Model, len(s.models)),
		settings:        make(map[string]SettingRecord, len(s.settings)),
		bots:            make(map[string]Bot, len(s.bots)),
		botSections:     make(map[string]BotSection, len(s.botSections)),
		usage:           append([]UsageEntry(nil), s.usage...),
		syncEvents:      append([]SyncEvent(nil), s.syncEvents...),
		nextSyncSeq:     s.nextSyncSeq,
		memories:        make(map[string]Memory, len(s.memories)),
		memoryRevisions: make(map[string]MemoryRevision, len(s.memoryRevisions)),
		messages:        make(map[string]Message, len(s.messages)),
		botNextSeq:      make(map[string]int64, len(s.botNextSeq)),
		topicSegments:   make(map[string]TopicSegment, len(s.topicSegments)),
		blocklist:       make(map[string]MemoryBlocklistItem, len(s.blocklist)),
		jobs:                 make(map[string]BGJob, len(s.jobs)),
		attachments:          make(map[string]Attachment, len(s.attachments)),
		blobGC:               make(map[string]AttachmentBlobGC, len(s.blobGC)),
		oauthApps:            make(map[string]OAuthConnectorApp, len(s.oauthApps)),
		oauthAppIcons:        make(map[string]OAuthConnectorAppIcon, len(s.oauthAppIcons)),
		oauthStates:          make(map[string]OAuthState, len(s.oauthStates)),
		userOAuthConns:       make(map[string]UserOAuthConnection, len(s.userOAuthConns)),
		mcpServers:           make(map[string]MCPServer, len(s.mcpServers)),
		userMCPPrefs:         make(map[string]UserMCPPreference, len(s.userMCPPrefs)),
		botConnectorOverride: make(map[string]BotConnectorOverride, len(s.botConnectorOverride)),
		toolApprovals:        make(map[string]ToolApproval, len(s.toolApprovals)),
		schedules:            make(map[string]Schedule, len(s.schedules)),
		scheduleRuns:         make(map[string]ScheduleRun, len(s.scheduleRuns)),
		scheduleRunWindows:   make(map[string]string, len(s.scheduleRunWindows)),
		toolOverflowBlobs:    make(map[string]ToolOverflowBlob, len(s.toolOverflowBlobs)),
		toolQuestions:        make(map[string]ToolQuestion, len(s.toolQuestions)),
		memorySleepRuns:      make(map[string]MemorySleepRun, len(s.memorySleepRuns)),
		scheduledSends:       make(map[string]BotScheduledSend, len(s.scheduledSends)),
		messageTurnContexts:  make(map[string]MessageTurnContext, len(s.messageTurnContexts)),
		messageToolSteps:     make(map[string]MessageToolStep, len(s.messageToolSteps)),
		pushTokens:           make(map[string]UserPushToken, len(s.pushTokens)),
		emailAccounts:        make(map[string]UserEmailAccount, len(s.emailAccounts)),
		emailSendReceipts:    make(map[string]EmailSendReceipt, len(s.emailSendReceipts)),
		emailFolderCursors:   make(map[string]EmailFolderCursor, len(s.emailFolderCursors)),
		emailAutomations:     make(map[string]EmailAutomation, len(s.emailAutomations)),
		emailAutomationRuns:  make(map[string]EmailAutomationRun, len(s.emailAutomationRuns)),
		emailRunDedupe:       make(map[string]string, len(s.emailRunDedupe)),
		browserHandoffs:      make(map[string]BrowserHandoff, len(s.browserHandoffs)),
		skills:               make(map[string]Skill, len(s.skills)),
		skillAssets:          make(map[string]SkillAsset, len(s.skillAssets)),
	}
	for k, v := range s.users {
		if v.AvatarUpdatedAt != nil {
			t := *v.AvatarUpdatedAt
			v.AvatarUpdatedAt = &t
		}
		cp.users[k] = v
	}
	for k, v := range s.userAvatars {
		v.Data = append([]byte(nil), v.Data...)
		cp.userAvatars[k] = v
	}
	for k, v := range s.sessions {
		cp.sessions[k] = v
	}
	for k, v := range s.resetCodes {
		cp.resetCodes[k] = v
	}
	for k, v := range s.models {
		cp.models[k] = v
	}
	for k, v := range s.settings {
		v.ValueJSON = append([]byte(nil), v.ValueJSON...)
		cp.settings[k] = v
	}
	for k, v := range s.bots {
		if v.SectionID != nil {
			secID := *v.SectionID
			v.SectionID = &secID
		}
		if v.ActiveRunID != nil {
			runID := *v.ActiveRunID
			v.ActiveRunID = &runID
		}
		cp.bots[k] = v
	}
	for k, v := range s.botSections {
		cp.botSections[k] = v
	}
	for k, v := range s.memories {
		cp.memories[k] = cloneMemory(v)
	}
	for k, v := range s.memoryRevisions {
		v.BlocklistIDs = append([]string(nil), v.BlocklistIDs...)
		cp.memoryRevisions[k] = v
	}
	for k, v := range s.messages {
		if v.RunID != nil {
			r := *v.RunID
			v.RunID = &r
		}
		if len(v.ToolTraces) > 0 {
			v.ToolTraces = append([]protocol.ToolTraceDTO(nil), v.ToolTraces...)
		}
		if len(v.Citations) > 0 {
			v.Citations = append([]protocol.CitationDTO(nil), v.Citations...)
		}
		if len(v.UIBlocks) > 0 {
			v.UIBlocks = cloneUIBlocks(v.UIBlocks)
		}
		if len(v.TodoItems) > 0 {
			v.TodoItems = append([]protocol.TodoItemDTO(nil), v.TodoItems...)
		}
		if len(v.TimeClues) > 0 {
			v.TimeClues = append([]TimeClueDTO(nil), v.TimeClues...)
		}
		cp.messages[k] = v
	}
	for k, v := range s.botNextSeq {
		cp.botNextSeq[k] = v
	}
	for k, v := range s.topicSegments {
		cp.topicSegments[k] = cloneTopicSegment(v)
	}
	for k, v := range s.blocklist {
		v.NormalizedKeywords = append([]string(nil), v.NormalizedKeywords...)
		v.Embedding = append([]float32(nil), v.Embedding...)
		cp.blocklist[k] = v
	}
	for k, v := range s.jobs {
		cp.jobs[k] = v
	}
	for k, v := range s.attachments {
		cp.attachments[k] = cloneAttachment(v)
	}
	for k, v := range s.blobGC {
		cp.blobGC[k] = v
	}
	for k, v := range s.oauthApps {
		cp.oauthApps[k] = cloneOAuthConnectorApp(v)
	}
	for k, v := range s.oauthAppIcons {
		v.Data = append([]byte(nil), v.Data...)
		cp.oauthAppIcons[k] = v
	}
	for k, v := range s.oauthStates {
		cp.oauthStates[k] = cloneOAuthState(v)
	}
	for k, v := range s.userOAuthConns {
		cp.userOAuthConns[k] = cloneUserOAuthConn(v)
	}
	for k, v := range s.mcpServers {
		cp.mcpServers[k] = cloneMCPServer(v)
	}
	for k, v := range s.userMCPPrefs {
		cp.userMCPPrefs[k] = v
	}
	for k, v := range s.botConnectorOverride {
		cp.botConnectorOverride[k] = v
	}
	for k, v := range s.toolApprovals {
		cp.toolApprovals[k] = cloneToolApproval(v)
	}
	for k, v := range s.schedules {
		cp.schedules[k] = cloneSchedule(v)
	}
	for k, v := range s.scheduleRuns {
		cp.scheduleRuns[k] = cloneScheduleRun(v)
	}
	for k, v := range s.scheduleRunWindows {
		cp.scheduleRunWindows[k] = v
	}
	for k, v := range s.toolOverflowBlobs {
		cp.toolOverflowBlobs[k] = v
	}
	for k, v := range s.toolQuestions {
		cp.toolQuestions[k] = cloneToolQuestion(v)
	}
	for k, v := range s.browserHandoffs {
		cp.browserHandoffs[k] = cloneBrowserHandoff(v)
	}
	for k, v := range s.skills {
		cp.skills[k] = cloneSkill(v)
	}
	for k, v := range s.skillAssets {
		cp.skillAssets[k] = cloneSkillAsset(v, true)
	}
	for k, v := range s.memorySleepRuns {
		cp.memorySleepRuns[k] = cloneMemorySleepRun(v)
	}
	for k, v := range s.scheduledSends {
		cp.scheduledSends[k] = cloneBotScheduledSend(v)
	}
	for k, v := range s.messageTurnContexts {
		cp.messageTurnContexts[k] = cloneMessageTurnContext(v)
	}
	for k, v := range s.messageToolSteps {
		cp.messageToolSteps[k] = cloneMessageToolStep(v)
	}
	for k, v := range s.pushTokens {
		cp.pushTokens[k] = v
	}
	for k, v := range s.emailAccounts {
		cp.emailAccounts[k] = cloneEmailAccount(v)
	}
	for k, v := range s.emailSendReceipts {
		cp.emailSendReceipts[k] = cloneEmailSendReceipt(v)
	}
	for k, v := range s.emailFolderCursors {
		cp.emailFolderCursors[k] = cloneEmailFolderCursor(v)
	}
	for k, v := range s.emailAutomations {
		cp.emailAutomations[k] = cloneEmailAutomation(v)
	}
	for k, v := range s.emailAutomationRuns {
		cp.emailAutomationRuns[k] = cloneEmailAutomationRun(v)
	}
	for k, v := range s.emailRunDedupe {
		cp.emailRunDedupe[k] = v
	}
	return cp
}

// MemoryStore implements Store in memory with full transactional rollback semantics for fast tests.
type MemoryStore struct {
	mu           *sync.Mutex
	state        *memState
	recoveryLock *atomic.Bool
	inTx         bool
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		mu:           &sync.Mutex{},
		state:        newMemState(),
		recoveryLock: &atomic.Bool{},
	}
}

func (m *MemoryStore) lock() func() {
	if m.inTx {
		return func() {}
	}
	m.mu.Lock()
	return m.mu.Unlock
}

func (m *MemoryStore) InTx(ctx context.Context, fn func(ctx context.Context, tx Store) error) error {
	if m.inTx {
		return fn(ctx, m)
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	txStore := &MemoryStore{
		mu:           m.mu,
		state:        m.state.clone(),
		recoveryLock: m.recoveryLock,
		inTx:         true,
	}
	if err := fn(ctx, txStore); err != nil {
		return err
	}
	m.state = txStore.state
	return nil
}

// Test helpers for seeding and asserting bot-delete isolation in Phase 1 tests.

func (m *MemoryStore) SeedMemory(rec MemoryRecord) MemoryRecord {
	unlock := m.lock()
	defer unlock()
	if rec.ID == "" {
		rec.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	m.state.memories[rec.ID] = Memory{
		ID:            rec.ID,
		UserID:        rec.UserID,
		BotID:         rec.BotID,
		Tier:          protocol.MemoryTierHot,
		Status:        protocol.MemoryStatusActive,
		Content:       rec.Content,
		Source:        protocol.MemorySourceManual,
		Version:       1,
		TokenEstimate: EstimateTokens(rec.Content),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	return rec
}

func (m *MemoryStore) SeedMessage(rec MessageRecord) MessageRecord {
	unlock := m.lock()
	defer unlock()
	if rec.ID == "" {
		rec.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	m.state.botNextSeq[rec.BotID]++
	m.state.messages[rec.ID] = Message{
		ID:        rec.ID,
		UserID:    rec.UserID,
		BotID:     rec.BotID,
		Seq:       m.state.botNextSeq[rec.BotID],
		Role:      protocol.MessageRoleUser,
		Content:   rec.Content,
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: now,
		UpdatedAt: now,
	}
	return rec
}

func (m *MemoryStore) SeedTopicSegment(rec TopicSegmentRecord) TopicSegmentRecord {
	unlock := m.lock()
	defer unlock()
	if rec.ID == "" {
		rec.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	m.state.topicSegments[rec.ID] = TopicSegment{
		ID:        rec.ID,
		UserID:    rec.UserID,
		BotID:     rec.BotID,
		Status:    TopicSegmentOpen,
		CreatedAt: now,
		UpdatedAt: now,
	}
	return rec
}

func (m *MemoryStore) SeedBlocklist(rec BlocklistRecord) BlocklistRecord {
	unlock := m.lock()
	defer unlock()
	if rec.ID == "" {
		rec.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	m.state.blocklist[rec.ID] = MemoryBlocklistItem{
		ID:         rec.ID,
		UserID:     rec.UserID,
		BotID:      rec.BotID,
		IntentText: rec.IntentText,
		IsActive:   true,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	return rec
}

func (m *MemoryStore) SnapshotIsolationCounts(userID string) (globalMemories, botMemories, messages, segments, globalBlocklist, botBlocklist int) {
	unlock := m.lock()
	defer unlock()
	for _, r := range m.state.memories {
		if r.UserID != userID {
			continue
		}
		if r.BotID == nil {
			globalMemories++
		} else {
			botMemories++
		}
	}
	for _, r := range m.state.messages {
		if r.UserID == userID {
			messages++
		}
	}
	for _, r := range m.state.topicSegments {
		if r.UserID == userID {
			segments++
		}
	}
	for _, r := range m.state.blocklist {
		if r.UserID != userID {
			continue
		}
		if r.BotID == nil {
			globalBlocklist++
		} else {
			botBlocklist++
		}
	}
	return
}

func (m *MemoryStore) CreateUser(_ context.Context, u User) (User, error) {
	unlock := m.lock()
	defer unlock()
	emailKey := strings.ToLower(strings.TrimSpace(u.Email))
	for _, existing := range m.state.users {
		if strings.ToLower(strings.TrimSpace(existing.Email)) == emailKey {
			return User{}, ErrDuplicateEmail
		}
	}
	now := time.Now().UTC()
	if u.ID == "" {
		u.ID = uuid.NewString()
	}
	if u.TokenVersion <= 0 {
		u.TokenVersion = 1
	}
	if strings.TrimSpace(u.Timezone) == "" {
		u.Timezone = "Asia/Shanghai"
	}
	if u.CreatedAt.IsZero() {
		u.CreatedAt = now
	}
	if u.UpdatedAt.IsZero() {
		u.UpdatedAt = now
	}
	u.Email = strings.TrimSpace(u.Email)
	m.state.users[u.ID] = u
	return u, nil
}

func (m *MemoryStore) GetUserByID(_ context.Context, id string) (User, error) {
	unlock := m.lock()
	defer unlock()
	u, ok := m.state.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return u, nil
}

func (m *MemoryStore) GetUserByEmail(_ context.Context, email string) (User, error) {
	unlock := m.lock()
	defer unlock()
	target := strings.ToLower(strings.TrimSpace(email))
	for _, u := range m.state.users {
		if strings.ToLower(strings.TrimSpace(u.Email)) == target {
			return u, nil
		}
	}
	return User{}, ErrNotFound
}

func (m *MemoryStore) ListUsers(_ context.Context, statusFilter string) ([]User, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]User, 0, len(m.state.users))
	for _, u := range m.state.users {
		if statusFilter != "" && string(u.Status) != statusFilter {
			continue
		}
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) UpdateUserStatus(_ context.Context, userID string, status protocol.UserStatus, reviewedBy *string, reviewedAt *time.Time, bumpTokenVersion bool) (User, error) {
	unlock := m.lock()
	defer unlock()
	u, ok := m.state.users[userID]
	if !ok {
		return User{}, ErrNotFound
	}
	u.Status = status
	if reviewedBy != nil {
		u.ReviewedBy = reviewedBy
	}
	if reviewedAt != nil {
		u.ReviewedAt = reviewedAt
	}
	if bumpTokenVersion {
		u.TokenVersion++
	}
	u.UpdatedAt = time.Now().UTC()
	m.state.users[userID] = u
	return u, nil
}

func (m *MemoryStore) UpdateUserPassword(_ context.Context, userID, passwordHash string) (User, error) {
	unlock := m.lock()
	defer unlock()
	u, ok := m.state.users[userID]
	if !ok {
		return User{}, ErrNotFound
	}
	u.PasswordHash = passwordHash
	u.UpdatedAt = time.Now().UTC()
	m.state.users[userID] = u
	return u, nil
}

func (m *MemoryStore) UpdateUserPasswordAndBumpTokenVersion(_ context.Context, userID, passwordHash string) (User, error) {
	unlock := m.lock()
	defer unlock()
	u, ok := m.state.users[userID]
	if !ok {
		return User{}, ErrNotFound
	}
	u.PasswordHash = passwordHash
	u.TokenVersion++
	u.UpdatedAt = time.Now().UTC()
	m.state.users[userID] = u
	return u, nil
}

func (m *MemoryStore) BumpUserTokenVersion(_ context.Context, userID string) (User, error) {
	unlock := m.lock()
	defer unlock()
	u, ok := m.state.users[userID]
	if !ok {
		return User{}, ErrNotFound
	}
	u.TokenVersion++
	u.UpdatedAt = time.Now().UTC()
	m.state.users[userID] = u
	return u, nil
}

func (m *MemoryStore) UpsertUserAvatar(_ context.Context, avatar UserAvatar) (User, UserAvatar, error) {
	unlock := m.lock()
	defer unlock()
	u, ok := m.state.users[avatar.UserID]
	if !ok {
		return User{}, UserAvatar{}, ErrNotFound
	}
	now := avatar.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	saved := UserAvatar{
		UserID:      avatar.UserID,
		ContentType: avatar.ContentType,
		Data:        append([]byte(nil), avatar.Data...),
		ETag:        avatar.ETag,
		UpdatedAt:   now,
	}
	m.state.userAvatars[avatar.UserID] = saved
	u.AvatarUpdatedAt = &now
	u.UpdatedAt = now
	m.state.users[avatar.UserID] = u

	retAvatar := saved
	retAvatar.Data = append([]byte(nil), saved.Data...)
	return u, retAvatar, nil
}

func (m *MemoryStore) GetUserAvatar(_ context.Context, userID string) (UserAvatar, error) {
	unlock := m.lock()
	defer unlock()
	av, ok := m.state.userAvatars[userID]
	if !ok {
		return UserAvatar{}, ErrNotFound
	}
	av.Data = append([]byte(nil), av.Data...)
	return av, nil
}

func (m *MemoryStore) DeleteUserAvatar(_ context.Context, userID string) (User, error) {
	unlock := m.lock()
	defer unlock()
	u, ok := m.state.users[userID]
	if !ok {
		return User{}, ErrNotFound
	}
	delete(m.state.userAvatars, userID)
	u.AvatarUpdatedAt = nil
	u.UpdatedAt = time.Now().UTC()
	m.state.users[userID] = u
	return u, nil
}

func (m *MemoryStore) CreateSession(_ context.Context, s UserSession) (UserSession, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	if s.ID == "" {
		s.ID = uuid.NewString()
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	if s.LastSeenAt.IsZero() {
		s.LastSeenAt = now
	}
	m.state.sessions[s.ID] = s
	return s, nil
}

func (m *MemoryStore) GetSessionByID(_ context.Context, sessionID string) (UserSession, error) {
	unlock := m.lock()
	defer unlock()
	s, ok := m.state.sessions[sessionID]
	if !ok {
		return UserSession{}, ErrNotFound
	}
	return s, nil
}

func (m *MemoryStore) GetSessionByRefreshHash(_ context.Context, refreshTokenHash string) (UserSession, error) {
	unlock := m.lock()
	defer unlock()
	for _, s := range m.state.sessions {
		if s.RefreshTokenHash == refreshTokenHash {
			return s, nil
		}
	}
	return UserSession{}, ErrNotFound
}

func (m *MemoryStore) AcquireUserAuthLock(_ context.Context, _ string) error {
	return nil
}

func (m *MemoryStore) ConsumeSessionForRefresh(_ context.Context, refreshTokenHash string, now time.Time) (UserSession, error) {
	unlock := m.lock()
	defer unlock()
	nowUTC := now.UTC()
	for id, s := range m.state.sessions {
		if s.RefreshTokenHash == refreshTokenHash {
			if s.RevokedAt != nil || !nowUTC.Before(s.ExpiresAt) {
				return UserSession{}, ErrNotFound
			}
			revokedAt := nowUTC
			s.RevokedAt = &revokedAt
			m.state.sessions[id] = s
			return s, nil
		}
	}
	return UserSession{}, ErrNotFound
}

func (m *MemoryStore) RevokeSessionByID(_ context.Context, sessionID string) error {
	unlock := m.lock()
	defer unlock()
	s, ok := m.state.sessions[sessionID]
	if !ok {
		return nil
	}
	now := time.Now().UTC()
	s.RevokedAt = &now
	m.state.sessions[sessionID] = s
	return nil
}

func (m *MemoryStore) RevokeSessionByRefreshHash(_ context.Context, refreshTokenHash string) error {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	for id, s := range m.state.sessions {
		if s.RefreshTokenHash == refreshTokenHash && s.RevokedAt == nil {
			s.RevokedAt = &now
			m.state.sessions[id] = s
		}
	}
	return nil
}

func (m *MemoryStore) RevokeOtherUserSessions(_ context.Context, userID, keepSessionID string) (int, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	revoked := 0
	for id, s := range m.state.sessions {
		if s.UserID == userID && id != keepSessionID && s.RevokedAt == nil {
			s.RevokedAt = &now
			m.state.sessions[id] = s
			revoked++
		}
	}
	return revoked, nil
}

func (m *MemoryStore) RevokeAllUserSessions(_ context.Context, userID string) error {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	for id, s := range m.state.sessions {
		if s.UserID == userID && s.RevokedAt == nil {
			s.RevokedAt = &now
			m.state.sessions[id] = s
		}
	}
	return nil
}

func (m *MemoryStore) CreatePasswordResetCode(_ context.Context, rc PasswordResetCode) (PasswordResetCode, error) {
	unlock := m.lock()
	defer unlock()
	if rc.ID == "" {
		rc.ID = uuid.NewString()
	}
	if rc.CreatedAt.IsZero() {
		rc.CreatedAt = time.Now().UTC()
	}
	m.state.resetCodes[rc.ID] = rc
	return rc, nil
}

func (m *MemoryStore) ConsumePasswordResetCode(_ context.Context, userID, codeHash string, now time.Time) (PasswordResetCode, error) {
	unlock := m.lock()
	defer unlock()
	for id, rc := range m.state.resetCodes {
		if rc.UserID == userID && rc.CodeHash == codeHash && rc.UsedAt == nil && now.Before(rc.ExpiresAt) {
			t := now.UTC()
			rc.UsedAt = &t
			m.state.resetCodes[id] = rc
			return rc, nil
		}
	}
	return PasswordResetCode{}, ErrInvalidResetCode
}

func (m *MemoryStore) CreateModel(_ context.Context, mod Model) (Model, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	if mod.ID == "" {
		mod.ID = uuid.NewString()
	}
	mod.APIFormat = string(protocol.NormalizeModelAPIFormat(mod.APIFormat))
	if mod.CreatedAt.IsZero() {
		mod.CreatedAt = now
	}
	mod.UpdatedAt = now
	if mod.Provider != protocol.ProviderEmbedding {
		if mod.IsEnabled {
			mod.IsDefault = true
			for id, existing := range m.state.models {
				if existing.Provider != protocol.ProviderEmbedding && (existing.IsEnabled || existing.IsDefault) {
					existing.IsEnabled = false
					existing.IsDefault = false
					existing.UpdatedAt = now
					m.state.models[id] = existing
				}
			}
			rawID, _ := json.Marshal(mod.ID)
			m.state.settings["default_chat_model_id"] = SettingRecord{
				Key:       "default_chat_model_id",
				ValueJSON: rawID,
				UpdatedAt: now,
			}
		} else {
			mod.IsDefault = false
		}
	} else {
		mod.IsDefault = false
	}
	m.state.models[mod.ID] = mod
	return mod, nil
}

func (m *MemoryStore) GetModelByID(_ context.Context, id string) (Model, error) {
	unlock := m.lock()
	defer unlock()
	mod, ok := m.state.models[id]
	if !ok {
		return Model{}, ErrNotFound
	}
	return mod, nil
}

func (m *MemoryStore) GetDefaultModel(_ context.Context) (*Model, error) {
	unlock := m.lock()
	defer unlock()
	var fallback *Model
	for _, mod := range m.state.models {
		if mod.IsEnabled && mod.Provider != protocol.ProviderEmbedding {
			if mod.IsDefault {
				cp := mod
				return &cp, nil
			}
			if fallback == nil || mod.CreatedAt.Before(fallback.CreatedAt) {
				cp := mod
				fallback = &cp
			}
		}
	}
	return fallback, nil
}

func (m *MemoryStore) ListModels(_ context.Context, enabledOnly bool) ([]Model, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]Model, 0, len(m.state.models))
	for _, mod := range m.state.models {
		if enabledOnly && (!mod.IsEnabled || mod.Provider == protocol.ProviderEmbedding) {
			continue
		}
		out = append(out, mod)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SortOrder != out[j].SortOrder {
			return out[i].SortOrder < out[j].SortOrder
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) UpdateModel(_ context.Context, mod Model) (Model, error) {
	unlock := m.lock()
	defer unlock()
	if _, ok := m.state.models[mod.ID]; !ok {
		return Model{}, ErrNotFound
	}
	mod.APIFormat = string(protocol.NormalizeModelAPIFormat(mod.APIFormat))
	now := time.Now().UTC()
	if mod.Provider != protocol.ProviderEmbedding {
		if mod.IsEnabled {
			mod.IsDefault = true
			for id, existing := range m.state.models {
				if id != mod.ID && existing.Provider != protocol.ProviderEmbedding && (existing.IsEnabled || existing.IsDefault) {
					existing.IsEnabled = false
					existing.IsDefault = false
					existing.UpdatedAt = now
					m.state.models[id] = existing
				}
			}
			rawID, _ := json.Marshal(mod.ID)
			m.state.settings["default_chat_model_id"] = SettingRecord{
				Key:       "default_chat_model_id",
				ValueJSON: rawID,
				UpdatedAt: now,
			}
		} else {
			mod.IsDefault = false
		}
	} else {
		mod.IsDefault = false
	}
	mod.UpdatedAt = now
	m.state.models[mod.ID] = mod
	return mod, nil
}

func (m *MemoryStore) ActivateModel(_ context.Context, id string) (Model, error) {
	unlock := m.lock()
	defer unlock()
	target, ok := m.state.models[id]
	if !ok {
		return Model{}, ErrNotFound
	}
	if !target.Provider.IsChatProvider() {
		return Model{}, ErrConflict
	}
	now := time.Now().UTC()
	for otherID, existing := range m.state.models {
		if otherID != id && existing.Provider != protocol.ProviderEmbedding && (existing.IsEnabled || existing.IsDefault) {
			existing.IsEnabled = false
			existing.IsDefault = false
			existing.UpdatedAt = now
			m.state.models[otherID] = existing
		}
	}
	target.IsEnabled = true
	target.IsDefault = true
	target.UpdatedAt = now
	m.state.models[id] = target

	rawID, _ := json.Marshal(id)
	m.state.settings["default_chat_model_id"] = SettingRecord{
		Key:       "default_chat_model_id",
		ValueJSON: rawID,
		UpdatedAt: now,
	}
	return target, nil
}

func (m *MemoryStore) DeleteModel(_ context.Context, id string) error {
	unlock := m.lock()
	defer unlock()
	if _, ok := m.state.models[id]; !ok {
		return ErrNotFound
	}
	delete(m.state.models, id)
	for botID, b := range m.state.bots {
		if b.ModelID != nil && *b.ModelID == id {
			b.ModelID = nil
			m.state.bots[botID] = b
		}
	}
	return nil
}

func (m *MemoryStore) GetSetting(_ context.Context, key string) (SettingRecord, bool, error) {
	unlock := m.lock()
	defer unlock()
	rec, ok := m.state.settings[key]
	if !ok {
		return SettingRecord{}, false, nil
	}
	rec.ValueJSON = append([]byte(nil), rec.ValueJSON...)
	return rec, true, nil
}

func (m *MemoryStore) SetSetting(_ context.Context, key string, valueJSON []byte) (SettingRecord, error) {
	unlock := m.lock()
	defer unlock()
	if !json.Valid(valueJSON) {
		return SettingRecord{}, ErrConflict
	}
	rec := SettingRecord{
		Key:       key,
		ValueJSON: append([]byte(nil), valueJSON...),
		UpdatedAt: time.Now().UTC(),
	}
	m.state.settings[key] = rec
	return rec, nil
}

func (m *MemoryStore) ListSettings(_ context.Context) (map[string]SettingRecord, error) {
	unlock := m.lock()
	defer unlock()
	out := make(map[string]SettingRecord, len(m.state.settings))
	for k, v := range m.state.settings {
		v.ValueJSON = append([]byte(nil), v.ValueJSON...)
		out[k] = v
	}
	return out, nil
}

func (m *MemoryStore) CreateBot(_ context.Context, b Bot) (Bot, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	if b.ID == "" {
		b.ID = uuid.NewString()
	}
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = now
	}
	m.state.bots[b.ID] = b
	return b, nil
}

func (m *MemoryStore) EnsureDefaultBot(_ context.Context, userID string, _ *string) (Bot, bool, error) {
	unlock := m.lock()
	defer unlock()
	for _, existing := range m.state.bots {
		if existing.UserID == userID && existing.IsDefault && existing.DeletedAt == nil {
			return existing, false, nil
		}
	}
	// If the user already has a non-deleted bot named "Fairy" without is_default=true,
	// promote the earliest one in place to preserve customizations and avoid duplicates.
	var promote *Bot
	for _, existing := range m.state.bots {
		if existing.UserID != userID || existing.DeletedAt != nil {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(existing.Name), "fairy") {
			continue
		}
		if promote == nil ||
			existing.CreatedAt.Before(promote.CreatedAt) ||
			(existing.CreatedAt.Equal(promote.CreatedAt) && existing.ID < promote.ID) {
			cp := existing
			promote = &cp
		}
	}
	now := time.Now().UTC()
	if promote != nil {
		promote.IsDefault = true
		promote.UpdatedAt = now
		m.state.bots[promote.ID] = *promote
		return *promote, true, nil
	}
	b := Bot{
		ID:                uuid.NewString(),
		UserID:            userID,
		Name:              "Fairy",
		Avatar:            protocol.DefaultBotAvatarIcon,
		AvatarColor:       protocol.DefaultBotAvatarColor,
		Bio:               "",
		SystemPrompt:      "",
		ModelID:           nil,
		AutoMemoryEnabled: true,
		AllowClientTools:  true,
		IsPinned:          true,
		IsDefault:         true,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	m.state.bots[b.ID] = b
	return b, true, nil
}

func (m *MemoryStore) withBotUnreadLocked(b Bot) Bot {
	if b.LastMessageSeq <= b.LastReadSeq {
		b.UnreadSystemEventCount = 0
		return b
	}
	var count int64
	for _, msg := range m.state.messages {
		if msg.UserID == b.UserID && msg.BotID == b.ID &&
			msg.Role == protocol.MessageRoleSystemEvent &&
			msg.Seq > b.LastReadSeq && msg.Seq <= b.LastMessageSeq {
			count++
		}
	}
	b.UnreadSystemEventCount = count
	return b
}

func (m *MemoryStore) GetBotByID(_ context.Context, userID, botID string) (Bot, error) {
	unlock := m.lock()
	defer unlock()
	b, ok := m.state.bots[botID]
	if !ok || b.UserID != userID || b.DeletedAt != nil {
		return Bot{}, ErrNotFound
	}
	return m.withBotUnreadLocked(b), nil
}

func (m *MemoryStore) GetBotByIDAnyStatus(_ context.Context, userID, botID string) (Bot, error) {
	unlock := m.lock()
	defer unlock()
	b, ok := m.state.bots[botID]
	if !ok || b.UserID != userID {
		return Bot{}, ErrNotFound
	}
	return m.withBotUnreadLocked(b), nil
}

func (m *MemoryStore) ListBots(_ context.Context, userID, searchQuery string) ([]Bot, error) {
	unlock := m.lock()
	defer unlock()
	q := strings.ToLower(strings.TrimSpace(searchQuery))
	out := make([]Bot, 0)
	for _, b := range m.state.bots {
		if b.UserID != userID || b.DeletedAt != nil {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(b.Name), q) {
			continue
		}
		out = append(out, m.withBotUnreadLocked(b))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsPinned != out[j].IsPinned {
			return out[i].IsPinned
		}
		orderI, orderJ := out[i].SortOrder, out[j].SortOrder
		if out[i].IsPinned {
			orderI, orderJ = out[i].PinnedOrder, out[j].PinnedOrder
		}
		if orderI != orderJ {
			return orderI < orderJ
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) UpdateBot(_ context.Context, b Bot) (Bot, error) {
	unlock := m.lock()
	defer unlock()
	existing, ok := m.state.bots[b.ID]
	if !ok || existing.UserID != b.UserID || existing.DeletedAt != nil {
		return Bot{}, ErrNotFound
	}
	// Preserve protected default flag immutably, matching PostgresStore.UpdateBot.
	b.IsDefault = existing.IsDefault
	b.UpdatedAt = time.Now().UTC()
	m.state.bots[b.ID] = b
	return m.withBotUnreadLocked(b), nil
}

func (m *MemoryStore) DeleteBotIsolated(_ context.Context, userID, botID string) error {
	unlock := m.lock()
	defer unlock()
	b, ok := m.state.bots[botID]
	if !ok || b.UserID != userID || b.DeletedAt != nil {
		return ErrNotFound
	}
	if b.IsDefault {
		return ErrDefaultBotProtected
	}
	// Clean ONLY bot-scoped records; strictly preserve bot_id == nil global personal profile & global blocklist.
	for id, msg := range m.state.messages {
		if msg.UserID == userID && msg.BotID == botID {
			delete(m.state.messages, id)
			delete(m.state.messageTurnContexts, id)
		}
	}
	for id, tc := range m.state.messageTurnContexts {
		if tc.UserID == userID && tc.BotID == botID {
			delete(m.state.messageTurnContexts, id)
		}
	}
	for id, st := range m.state.messageToolSteps {
		if st.UserID == userID && st.BotID == botID {
			delete(m.state.messageToolSteps, id)
		}
	}
	for id, q := range m.state.toolQuestions {
		if q.UserID == userID && q.BotID == botID {
			delete(m.state.toolQuestions, id)
		}
	}
	for id, h := range m.state.browserHandoffs {
		if h.UserID == userID && h.BotID == botID {
			delete(m.state.browserHandoffs, id)
		}
	}
	for id, seg := range m.state.topicSegments {
		if seg.UserID == userID && seg.BotID == botID {
			delete(m.state.topicSegments, id)
		}
	}
	for id, mem := range m.state.memories {
		if mem.UserID == userID && mem.BotID != nil && *mem.BotID == botID {
			delete(m.state.memories, id)
		}
	}
	for id, rev := range m.state.memoryRevisions {
		if rev.UserID == userID && rev.BotID != nil && *rev.BotID == botID {
			delete(m.state.memoryRevisions, id)
		}
	}
	for id, bl := range m.state.blocklist {
		if bl.UserID == userID && bl.BotID != nil && *bl.BotID == botID {
			delete(m.state.blocklist, id)
		}
	}
	now := time.Now().UTC()
	for id, att := range m.state.attachments {
		if att.UserID == userID && att.BotID == botID {
			for _, key := range att.AllStorageKeys() {
				gcID := uuid.NewString()
				m.state.blobGC[gcID] = AttachmentBlobGC{
					ID:            gcID,
					StorageDriver: att.StorageDriver,
					StorageBucket: att.StorageBucket,
					StorageKey:    key,
					DeleteAfter:   now,
					Attempts:      0,
					CreatedAt:     now,
				}
			}
			delete(m.state.attachments, id)
		}
	}
	for key, ov := range m.state.botConnectorOverride {
		if ov.UserID == userID && ov.BotID == botID {
			delete(m.state.botConnectorOverride, key)
		}
	}
	for id, srv := range m.state.mcpServers {
		if srv.Scope == protocol.MCPScopeBot && srv.OwnerUserID != nil && *srv.OwnerUserID == userID && srv.BotID != nil && *srv.BotID == botID {
			delete(m.state.mcpServers, id)
		}
	}
	for id, sk := range m.state.skills {
		if sk.Scope == protocol.SkillScopeBot && sk.OwnerUserID != nil && *sk.OwnerUserID == userID && sk.BotID != nil && *sk.BotID == botID {
			delete(m.state.skills, id)
			for aid, a := range m.state.skillAssets {
				if a.SkillID == id {
					delete(m.state.skillAssets, aid)
				}
			}
		}
	}
	for id, ap := range m.state.toolApprovals {
		if ap.UserID == userID && ap.BotID == botID {
			delete(m.state.toolApprovals, id)
		}
	}
	for id, r := range m.state.scheduleRuns {
		if r.UserID == userID && r.BotID == botID {
			delete(m.state.scheduleRunWindows, scheduleRunWindowKey(r.ScheduleID, r.WindowKey))
			delete(m.state.scheduleRuns, id)
		}
	}
	for id, sc := range m.state.schedules {
		if sc.UserID == userID && sc.BotID == botID {
			delete(m.state.schedules, id)
		}
	}
	for id, run := range m.state.emailAutomationRuns {
		if run.UserID == userID && run.BotID == botID {
			dedupeKey := fmt.Sprintf("%s|%d|%d", run.AutomationID, run.UIDValidity, run.EmailUID)
			delete(m.state.emailRunDedupe, dedupeKey)
			delete(m.state.emailAutomationRuns, id)
		}
	}
	for id, ea := range m.state.emailAutomations {
		if ea.UserID == userID && ea.BotID == botID {
			delete(m.state.emailAutomations, id)
		}
	}
	b.DeletedAt = &now
	b.UpdatedAt = now
	m.state.bots[botID] = b
	return nil
}

func (m *MemoryStore) MarkBotRead(_ context.Context, userID, botID string, lastReadSeq int64) (Bot, error) {
	unlock := m.lock()
	defer unlock()
	b, ok := m.state.bots[botID]
	if !ok || b.UserID != userID || b.DeletedAt != nil {
		return Bot{}, ErrNotFound
	}
	target := lastReadSeq
	if target == 0 || target > b.LastMessageSeq {
		target = b.LastMessageSeq
	}
	if target > b.LastReadSeq {
		b.LastReadSeq = target
	}
	b.UpdatedAt = time.Now().UTC()
	m.state.bots[botID] = b
	return m.withBotUnreadLocked(b), nil
}

func (m *MemoryStore) CreateBotSection(_ context.Context, sec BotSection) (BotSection, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	if sec.ID == "" {
		sec.ID = uuid.NewString()
	}
	if sec.CreatedAt.IsZero() {
		sec.CreatedAt = now
	}
	sec.UpdatedAt = now
	m.state.botSections[sec.ID] = sec
	return sec, nil
}

func (m *MemoryStore) GetBotSectionByID(_ context.Context, userID, sectionID string) (BotSection, error) {
	unlock := m.lock()
	defer unlock()
	sec, ok := m.state.botSections[sectionID]
	if !ok || sec.UserID != userID {
		return BotSection{}, ErrNotFound
	}
	return sec, nil
}

func (m *MemoryStore) ListBotSections(_ context.Context, userID string) ([]BotSection, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]BotSection, 0)
	for _, sec := range m.state.botSections {
		if sec.UserID == userID {
			out = append(out, sec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SortOrder != out[j].SortOrder {
			return out[i].SortOrder < out[j].SortOrder
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) UpdateBotSection(_ context.Context, sec BotSection) (BotSection, error) {
	unlock := m.lock()
	defer unlock()
	existing, ok := m.state.botSections[sec.ID]
	if !ok || existing.UserID != sec.UserID {
		return BotSection{}, ErrNotFound
	}
	sec.CreatedAt = existing.CreatedAt
	sec.UpdatedAt = time.Now().UTC()
	m.state.botSections[sec.ID] = sec
	return sec, nil
}

func (m *MemoryStore) DeleteBotSection(_ context.Context, userID, sectionID string) ([]Bot, error) {
	unlock := m.lock()
	defer unlock()
	sec, ok := m.state.botSections[sectionID]
	if !ok || sec.UserID != userID {
		return nil, ErrNotFound
	}

	// Find max sort_order among existing ungrouped unpinned bots so moved bots append cleanly.
	maxUngrouped := -1
	affected := make([]Bot, 0)
	for _, b := range m.state.bots {
		if b.UserID != userID || b.DeletedAt != nil {
			continue
		}
		if b.SectionID == nil && !b.IsPinned && b.SortOrder > maxUngrouped {
			maxUngrouped = b.SortOrder
		}
		if b.SectionID != nil && *b.SectionID == sectionID {
			affected = append(affected, b)
		}
	}
	sort.Slice(affected, func(i, j int) bool {
		if affected[i].SortOrder != affected[j].SortOrder {
			return affected[i].SortOrder < affected[j].SortOrder
		}
		if !affected[i].CreatedAt.Equal(affected[j].CreatedAt) {
			return affected[i].CreatedAt.Before(affected[j].CreatedAt)
		}
		return affected[i].ID < affected[j].ID
	})

	now := time.Now().UTC()
	updatedBots := make([]Bot, 0, len(affected))
	for _, b := range affected {
		b.SectionID = nil
		if !b.IsPinned {
			maxUngrouped++
			b.SortOrder = maxUngrouped
		}
		b.UpdatedAt = now
		m.state.bots[b.ID] = b
		updatedBots = append(updatedBots, m.withBotUnreadLocked(b))
	}
	// Mirror DB ON DELETE SET NULL on soft-deleted bots as well.
	for id, b := range m.state.bots {
		if b.UserID == userID && b.DeletedAt != nil && b.SectionID != nil && *b.SectionID == sectionID {
			b.SectionID = nil
			m.state.bots[id] = b
		}
	}
	delete(m.state.botSections, sectionID)
	return updatedBots, nil
}

func (m *MemoryStore) InsertUsageEntry(_ context.Context, entry UsageEntry) (UsageEntry, error) {
	unlock := m.lock()
	defer unlock()
	if entry.ID == "" {
		entry.ID = uuid.NewString()
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}
	m.state.usage = append(m.state.usage, entry)
	return entry, nil
}

func (m *MemoryStore) ListUsageEntries(_ context.Context, filter UsageQueryFilter) ([]UsageEntry, error) {
	unlock := m.lock()
	defer unlock()
	callTypeSet := make(map[protocol.UsageCallType]struct{}, len(filter.CallTypes))
	for _, ct := range filter.CallTypes {
		callTypeSet[ct] = struct{}{}
	}
	out := make([]UsageEntry, 0)
	for _, e := range m.state.usage {
		if filter.UserID != nil && e.UserID != *filter.UserID {
			continue
		}
		if filter.BotID != nil && (e.BotID == nil || *e.BotID != *filter.BotID) {
			continue
		}
		if filter.ModelID != nil && (e.ModelID == nil || *e.ModelID != *filter.ModelID) {
			continue
		}
		if len(callTypeSet) > 0 {
			if _, ok := callTypeSet[e.CallType]; !ok {
				continue
			}
		}
		if filter.From != nil && e.CreatedAt.Before(*filter.From) {
			continue
		}
		if filter.To != nil && !e.CreatedAt.Before(*filter.To) {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

func (m *MemoryStore) AppendSyncEvent(_ context.Context, evt SyncEvent) (int64, error) {
	unlock := m.lock()
	defer unlock()
	m.state.nextSyncSeq++
	evt.ChangeSeq = m.state.nextSyncSeq
	if evt.CreatedAt.IsZero() {
		evt.CreatedAt = time.Now().UTC()
	}
	m.state.syncEvents = append(m.state.syncEvents, evt)
	return evt.ChangeSeq, nil
}
