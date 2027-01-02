package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

var (
	ErrNotFound         = errors.New("record not found")
	ErrDuplicateEmail   = errors.New("email already exists")
	ErrInvalidResetCode    = errors.New("invalid or expired password reset code")
	ErrConflict            = errors.New("conflict")
	ErrDefaultBotProtected = errors.New("default bot cannot be deleted")
)

type User struct {
	ID              string
	Email           string
	PasswordHash    string
	Nickname        string
	SignupNote      string
	Role            protocol.UserRole
	Status          protocol.UserStatus
	TokenVersion    int
	Timezone        string
	AvatarUpdatedAt *time.Time
	ReviewedBy      *string
	ReviewedAt      *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (u User) ToDTO() protocol.UserDTO {
	var avatarURL string
	var avatarUpdatedAt *time.Time
	if u.AvatarUpdatedAt != nil && !u.AvatarUpdatedAt.IsZero() {
		t := u.AvatarUpdatedAt.UTC()
		avatarUpdatedAt = &t
		avatarURL = fmt.Sprintf("/v1/users/%s/avatar?v=%d", u.ID, t.UnixNano())
	}
	return protocol.UserDTO{
		ID:              u.ID,
		Email:           u.Email,
		Nickname:        u.Nickname,
		SignupNote:      u.SignupNote,
		Role:            u.Role,
		Status:          u.Status,
		TokenVersion:    u.TokenVersion,
		AvatarURL:       avatarURL,
		AvatarUpdatedAt: avatarUpdatedAt,
		ReviewedBy:      u.ReviewedBy,
		ReviewedAt:      u.ReviewedAt,
		CreatedAt:       u.CreatedAt,
		UpdatedAt:       u.UpdatedAt,
	}
}

type UserAvatar struct {
	UserID      string
	ContentType string
	Data        []byte
	ETag        string
	UpdatedAt   time.Time
}

type UserSession struct {
	ID               string
	UserID           string
	RefreshTokenHash string
	DeviceID         string
	Platform         protocol.DevicePlatform
	ExpiresAt        time.Time
	RevokedAt        *time.Time
	LastSeenAt       time.Time
	CreatedAt        time.Time
}

type PasswordResetCode struct {
	ID               string
	UserID           string
	CodeHash         string
	CreatedByAdminID string
	ExpiresAt        time.Time
	UsedAt           *time.Time
	CreatedAt        time.Time
}

type Model struct {
	ID                    string
	Provider              protocol.ModelProvider
	ProviderModelID       string
	APIFormat             string
	BaseURL               *string
	APIKeyRef             string
	DisplayName           string
	SupportsTools         bool
	SupportsCaching       bool
	SupportsVision        bool
	ContextWindow         int
	MaxOutputTokens       int
	PriceInputMicros      int64
	PriceCacheWriteMicros int64
	PriceCacheReadMicros  int64
	PriceOutputMicros     int64
	IsDefault             bool
	IsEnabled             bool
	SortOrder             int
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

func (m Model) ToDTO() protocol.ModelDTO {
	apiFormat := string(protocol.NormalizeModelAPIFormat(m.APIFormat))
	return protocol.ModelDTO{
		ID:                    m.ID,
		Provider:              m.Provider,
		ProviderModelID:       m.ProviderModelID,
		APIFormat:             apiFormat,
		DisplayName:           m.DisplayName,
		SupportsTools:         m.SupportsTools,
		SupportsCaching:       m.SupportsCaching,
		SupportsVision:        m.SupportsVision,
		ContextWindow:         m.ContextWindow,
		MaxOutputTokens:       m.MaxOutputTokens,
		PriceInputMicros:      m.PriceInputMicros,
		PriceCacheWriteMicros: m.PriceCacheWriteMicros,
		PriceCacheReadMicros:  m.PriceCacheReadMicros,
		PriceOutputMicros:     m.PriceOutputMicros,
		IsDefault:             m.IsDefault,
		IsEnabled:             m.IsEnabled,
		SortOrder:             m.SortOrder,
		CreatedAt:             m.CreatedAt,
		UpdatedAt:             m.UpdatedAt,
	}
}

func (m Model) ToAdminDTO() protocol.AdminModelDTO {
	dto := protocol.AdminModelDTO{
		ModelDTO: m.ToDTO(),
		BaseURL:  m.BaseURL,
	}
	if m.APIKeyRef != "" {
		dto.HasAPIKey = true
		if len(m.APIKeyRef) >= 4 && m.APIKeyRef[:4] == "ENV:" {
			dto.APIKeyRef = m.APIKeyRef
			dto.APIKeyMasked = m.APIKeyRef
		} else {
			dto.APIKeyMasked = "****"
		}
	}
	return dto
}

type SettingRecord struct {
	Key       string
	ValueJSON []byte
	UpdatedAt time.Time
}

type BotSection struct {
	ID        string
	UserID    string
	Name      string
	SortOrder int
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (s BotSection) ToDTO() protocol.BotSectionDTO {
	return protocol.BotSectionDTO{
		ID:        s.ID,
		UserID:    s.UserID,
		Name:      s.Name,
		SortOrder: s.SortOrder,
		CreatedAt: s.CreatedAt,
		UpdatedAt: s.UpdatedAt,
	}
}

type Bot struct {
	ID                 string
	UserID             string
	Name               string
	Avatar             string
	AvatarColor        string
	Bio                string
	SystemPrompt       string
	ModelID            *string
	AutoMemoryEnabled  bool
	SectionID          *string
	SortOrder          int
	PinnedOrder        int
	IsPinned           bool
	IsDefault          bool
	AllowClientTools   bool
	LastMessageSeq     int64
	LastMessageAt      *time.Time
	LastMessagePreview string
	LastReadSeq            int64
	UnreadSystemEventCount int64
	LastExtractedSeq       int64
	ActiveRunID        *string
	DeletedAt          *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

func (b Bot) ToDTO() protocol.BotDTO {
	unread := b.LastMessageSeq - b.LastReadSeq - b.UnreadSystemEventCount
	if unread < 0 {
		unread = 0
	}
	var sectionID *string
	if b.SectionID != nil && *b.SectionID != "" {
		v := *b.SectionID
		sectionID = &v
	}
	return protocol.BotDTO{
		ID:                 b.ID,
		UserID:             b.UserID,
		Name:               b.Name,
		AvatarIcon:         protocol.NormalizeBotAvatarIcon(b.Avatar),
		AvatarColor:        protocol.NormalizeBotAvatarColor(b.AvatarColor),
		SectionID:          sectionID,
		SortOrder:          b.SortOrder,
		PinnedOrder:        b.PinnedOrder,
		IsPinned:           b.IsPinned,
		IsDefault:          b.IsDefault,
		AllowClientTools:   b.AllowClientTools,
		LastMessageSeq:     b.LastMessageSeq,
		LastMessageAt:      b.LastMessageAt,
		LastMessagePreview: b.LastMessagePreview,
		LastReadSeq:        b.LastReadSeq,
		UnreadCount:        unread,
		ActiveRunID:        b.ActiveRunID,
		CreatedAt:          b.CreatedAt,
		UpdatedAt:          b.UpdatedAt,
	}
}

type UsageEntry struct {
	ID               string
	UserID           string
	BotID            *string
	MessageID        *string
	JobID            *string
	CallType         protocol.UsageCallType
	ModelID          *string
	Provider         string
	ModelName        string
	InputTokens      int64
	CacheWriteTokens int64
	CacheReadTokens  int64
	OutputTokens     int64
	CostUSDMicros    int64
	CreatedAt        time.Time
}

type UsageQueryFilter struct {
	UserID    *string
	BotID     *string
	ModelID   *string
	CallTypes []protocol.UsageCallType
	From      *time.Time
	To        *time.Time
}

type SyncEvent struct {
	ChangeSeq  int64
	UserID     string
	EntityType protocol.SyncEntityType
	EntityID   string
	Op         protocol.SyncOp
	Payload    []byte
	CreatedAt  time.Time
}

// DefaultFairyBotPrompt is the initial system prompt for the auto-provisioned default assistant Fairy.
const DefaultFairyBotPrompt = "You are Fairy, a warm, concise, and capable personal AI assistant."

// Store defines the persistence boundary shared across Phase 1 and Phase 2 services.
type Store interface {
	InTx(ctx context.Context, fn func(ctx context.Context, tx Store) error) error

	// Users
	CreateUser(ctx context.Context, u User) (User, error)
	GetUserByID(ctx context.Context, id string) (User, error)
	GetUserByEmail(ctx context.Context, email string) (User, error)
	ListUsers(ctx context.Context, statusFilter string) ([]User, error)
	UpdateUserStatus(ctx context.Context, userID string, status protocol.UserStatus, reviewedBy *string, reviewedAt *time.Time, bumpTokenVersion bool) (User, error)
	UpdateUserPassword(ctx context.Context, userID, passwordHash string) (User, error)
	UpdateUserPasswordAndBumpTokenVersion(ctx context.Context, userID, passwordHash string) (User, error)
	BumpUserTokenVersion(ctx context.Context, userID string) (User, error)
	UpsertUserAvatar(ctx context.Context, avatar UserAvatar) (User, UserAvatar, error)
	GetUserAvatar(ctx context.Context, userID string) (UserAvatar, error)
	DeleteUserAvatar(ctx context.Context, userID string) (User, error)

	// Sessions
	AcquireUserAuthLock(ctx context.Context, userID string) error
	CreateSession(ctx context.Context, s UserSession) (UserSession, error)
	GetSessionByID(ctx context.Context, sessionID string) (UserSession, error)
	GetSessionByRefreshHash(ctx context.Context, refreshTokenHash string) (UserSession, error)
	ConsumeSessionForRefresh(ctx context.Context, refreshTokenHash string, now time.Time) (UserSession, error)
	RevokeSessionByID(ctx context.Context, sessionID string) error
	RevokeSessionByRefreshHash(ctx context.Context, refreshTokenHash string) error
	RevokeOtherUserSessions(ctx context.Context, userID, keepSessionID string) (int, error)
	RevokeAllUserSessions(ctx context.Context, userID string) error

	// Password reset codes
	CreatePasswordResetCode(ctx context.Context, rc PasswordResetCode) (PasswordResetCode, error)
	ConsumePasswordResetCode(ctx context.Context, userID, codeHash string, now time.Time) (PasswordResetCode, error)

	// Models
	CreateModel(ctx context.Context, m Model) (Model, error)
	GetModelByID(ctx context.Context, id string) (Model, error)
	GetDefaultModel(ctx context.Context) (*Model, error)
	ListModels(ctx context.Context, enabledOnly bool) ([]Model, error)
	UpdateModel(ctx context.Context, m Model) (Model, error)
	ActivateModel(ctx context.Context, id string) (Model, error)
	DeleteModel(ctx context.Context, id string) error

	// System settings
	GetSetting(ctx context.Context, key string) (SettingRecord, bool, error)
	SetSetting(ctx context.Context, key string, valueJSON []byte) (SettingRecord, error)
	ListSettings(ctx context.Context) (map[string]SettingRecord, error)

	// Bots
	CreateBot(ctx context.Context, b Bot) (Bot, error)
	EnsureDefaultBot(ctx context.Context, userID string, defaultModelID *string) (Bot, bool, error)
	GetBotByID(ctx context.Context, userID, botID string) (Bot, error)
	GetBotByIDAnyStatus(ctx context.Context, userID, botID string) (Bot, error)
	ListBots(ctx context.Context, userID, searchQuery string) ([]Bot, error)
	UpdateBot(ctx context.Context, b Bot) (Bot, error)
	DeleteBotIsolated(ctx context.Context, userID, botID string) error
	MarkBotRead(ctx context.Context, userID, botID string, lastReadSeq int64) (Bot, error)

	// Bot sections
	CreateBotSection(ctx context.Context, sec BotSection) (BotSection, error)
	GetBotSectionByID(ctx context.Context, userID, sectionID string) (BotSection, error)
	ListBotSections(ctx context.Context, userID string) ([]BotSection, error)
	UpdateBotSection(ctx context.Context, sec BotSection) (BotSection, error)
	DeleteBotSection(ctx context.Context, userID, sectionID string) ([]Bot, error)

	// Usage ledger
	InsertUsageEntry(ctx context.Context, entry UsageEntry) (UsageEntry, error)
	ListUsageEntries(ctx context.Context, filter UsageQueryFilter) ([]UsageEntry, error)

	// Bot runtime metadata updates
	UpdateBotActiveRun(ctx context.Context, userID, botID string, activeRunID *string) error
	GetBotByActiveRunID(ctx context.Context, runID string) (Bot, error)
	UpdateBotLastMessage(ctx context.Context, userID, botID string, seq int64, at *time.Time, preview string) error
	UpdateBotExtractCursor(ctx context.Context, userID, botID string, lastExtractedSeq int64) error

	// Messages
	CreateMessage(ctx context.Context, msg Message) (Message, error)
	GetMessageByClientID(ctx context.Context, userID, botID, clientMsgID string) (Message, error)
	GetMessageByID(ctx context.Context, userID, botID, msgID string) (Message, error)
	GetMessageByIDForUser(ctx context.Context, userID, msgID string) (Message, error)
	UpdateMessage(ctx context.Context, msg Message) (Message, error)
	DeleteMessage(ctx context.Context, userID, botID, msgID string) error
	GetLatestMessage(ctx context.Context, userID, botID string) (Message, error)
	ListMessages(ctx context.Context, filter MessageListFilter) ([]Message, bool, bool, error)
	ListMessagesBySeqRange(ctx context.Context, userID, botID string, startSeq, endSeq int64) ([]Message, error)
	ListRecentMessagesInSegment(ctx context.Context, userID, botID, segmentID string, limit int) ([]Message, error)
	SearchMessages(ctx context.Context, userID string, botID *string, query string, limit int) ([]MessageSearchHit, error)

	// Topic segments
	CreateTopicSegment(ctx context.Context, seg TopicSegment) (TopicSegment, error)
	GetOpenTopicSegment(ctx context.Context, userID, botID string) (*TopicSegment, error)
	GetTopicSegmentByID(ctx context.Context, userID, segmentID string) (TopicSegment, error)
	UpdateTopicSegment(ctx context.Context, seg TopicSegment) (TopicSegment, error)
	ListClosedTopicSegments(ctx context.Context, userID, botID string, limit int) ([]TopicSegment, error)
	SearchTopicSegmentsHybrid(ctx context.Context, userID, botID, query string, queryVec []float32, topK int) ([]ScoredTopicSegment, error)

	// Memories
	AcquireMemoryScopeLock(ctx context.Context, userID string, botID *string) error
	CreateMemory(ctx context.Context, mem Memory) (Memory, error)
	GetMemoryByID(ctx context.Context, userID, memoryID string) (Memory, error)
	ListMemories(ctx context.Context, filter MemoryFilter) ([]Memory, error)
	UpdateMemoryOptimistic(ctx context.Context, mem Memory, expectedVersion int) (Memory, error)
	UpdateMemoryForce(ctx context.Context, mem Memory) (Memory, error)
	SearchColdMemoriesHybrid(ctx context.Context, userID string, botID *string, query string, queryVec []float32, now time.Time, topK int) ([]ScoredMemory, error)
	SweepExpiredMemories(ctx context.Context, now time.Time) (int64, error)

	// Memory revisions
	CreateMemoryRevision(ctx context.Context, rev MemoryRevision) (MemoryRevision, error)
	GetMemoryRevisionByID(ctx context.Context, userID, revisionID string) (MemoryRevision, error)
	ListMemoryRevisions(ctx context.Context, userID string, botID *string, limit int) ([]MemoryRevision, error)
	ListMemoryRevisionsByTriggerMessage(ctx context.Context, userID, triggerMessageID string) ([]MemoryRevision, error)
	MarkRevisionReverted(ctx context.Context, userID, revisionID, revertedByRevisionID string) error

	// Memory blocklist
	CreateBlocklistItem(ctx context.Context, item MemoryBlocklistItem) (MemoryBlocklistItem, error)
	GetBlocklistItemByID(ctx context.Context, userID, itemID string) (MemoryBlocklistItem, error)
	ListBlocklistItems(ctx context.Context, userID string, botID *string, activeOnly bool) ([]MemoryBlocklistItem, error)
	ListBlocklistItemsStrict(ctx context.Context, userID string, botID *string, activeOnly bool) ([]MemoryBlocklistItem, error)
	SetBlocklistItemActive(ctx context.Context, userID, itemID string, active bool) (MemoryBlocklistItem, error)

	// Sync events
	AppendSyncEvent(ctx context.Context, evt SyncEvent) (int64, error)
	GetLatestSyncSeq(ctx context.Context, userID string) (int64, error)
	GetOldestSyncSeq(ctx context.Context, userID string) (int64, error)
	ListSyncEvents(ctx context.Context, userID string, sinceSeq int64, limit int) ([]SyncEvent, bool, error)

	// Background jobs (PG SKIP LOCKED queue)
	EnqueueJob(ctx context.Context, job BGJob) (BGJob, error)
	ClaimNextJob(ctx context.Context, now time.Time) (*BGJob, error)
	CompleteJob(ctx context.Context, jobID string) error
	FailJob(ctx context.Context, jobID string, errMsg string, retryAfter *time.Time) error
	ListJobs(ctx context.Context, statusFilter BGJobStatus) ([]BGJob, error)

	// Attachments & physical blob GC (V2.1)
	CreateAttachment(ctx context.Context, att Attachment) (Attachment, error)
	GetAttachmentByID(ctx context.Context, userID, attachmentID string) (Attachment, error)
	ListAttachmentsByIDs(ctx context.Context, userID string, ids []string) ([]Attachment, error)
	ListAttachmentsByMessageIDs(ctx context.Context, userID string, messageIDs []string) (map[string][]Attachment, error)
	BindAttachmentsToMessage(ctx context.Context, userID, botID, messageID string, attachmentIDs []string) ([]Attachment, error)
	DeletePendingAttachment(ctx context.Context, userID, attachmentID string) (Attachment, error)
	SweepExpiredPendingAttachments(ctx context.Context, now time.Time, limit int) (int, error)
	EnqueueAttachmentBlobGC(ctx context.Context, items []AttachmentBlobGC) error
	ListDueAttachmentBlobGC(ctx context.Context, now time.Time, limit int) ([]AttachmentBlobGC, error)
	DeleteAttachmentBlobGC(ctx context.Context, id string) error
	MarkAttachmentBlobGCAttempt(ctx context.Context, id string, nextDeleteAfter time.Time) error

	// V2.6: Dynamic OAuth connector apps, one-time PKCE/CSRF states, per-user OAuth connections,
	// remote MCP servers, bot overrides, and write-tool approvals
	CreateOAuthConnectorApp(ctx context.Context, app OAuthConnectorApp) (OAuthConnectorApp, error)
	GetOAuthConnectorAppByID(ctx context.Context, appID string) (OAuthConnectorApp, error)
	ListOAuthConnectorApps(ctx context.Context, enabledOnly bool) ([]OAuthConnectorApp, error)
	UpdateOAuthConnectorApp(ctx context.Context, app OAuthConnectorApp) (OAuthConnectorApp, error)
	UpdateOAuthConnectorAppDiscovery(ctx context.Context, appID string, disc OAuthConnectorAppDiscovery) (OAuthConnectorApp, error)
	UpdateOAuthConnectorAppDCR(ctx context.Context, appID string, dcr OAuthConnectorAppDCR) (OAuthConnectorApp, error)
	DeleteOAuthConnectorApp(ctx context.Context, appID string) ([]string, error)
	UpsertOAuthConnectorAppIcon(ctx context.Context, icon OAuthConnectorAppIcon) (OAuthConnectorApp, OAuthConnectorAppIcon, error)
	GetOAuthConnectorAppIcon(ctx context.Context, appID string) (OAuthConnectorAppIcon, error)
	DeleteOAuthConnectorAppIcon(ctx context.Context, appID string) (OAuthConnectorApp, error)
	CountUserOAuthConnectionsByApp(ctx context.Context) (map[string]int, error)
	ListUserIDsByOAuthApp(ctx context.Context, appID string) ([]string, error)

	CreateOAuthState(ctx context.Context, st OAuthState) (OAuthState, error)
	ConsumeOAuthState(ctx context.Context, stateHash string, now time.Time) (OAuthState, error)
	DeleteExpiredOAuthStates(ctx context.Context, now time.Time) (int64, error)

	UpsertUserOAuthConnection(ctx context.Context, conn UserOAuthConnection) (UserOAuthConnection, error)
	GetUserOAuthConnection(ctx context.Context, userID, appID string) (UserOAuthConnection, error)
	ListUserOAuthConnections(ctx context.Context, userID string) ([]UserOAuthConnection, error)
	UpdateUserOAuthConnectionStatus(ctx context.Context, userID, appID string, status protocol.OAuthConnectionStatus, lastError string) (UserOAuthConnection, error)
	UpdateUserOAuthConnectionTools(ctx context.Context, userID, appID string, tools []protocol.MCPToolMeta, truncated bool, syncedAt time.Time, lastError string) (UserOAuthConnection, error)
	DeleteUserOAuthConnection(ctx context.Context, userID, appID string) error

	CreateMCPServer(ctx context.Context, srv MCPServer) (MCPServer, error)
	GetMCPServerByID(ctx context.Context, id string) (MCPServer, error)
	ListMCPServers(ctx context.Context, scope protocol.MCPScope, ownerUserID *string) ([]MCPServer, error)
	ListBotMCPServers(ctx context.Context, userID, botID string) ([]MCPServer, error)
	AcquireUserMCPLock(ctx context.Context, userID string) error
	CountUserMCPServers(ctx context.Context, userID string) (int, error)
	UpdateMCPServer(ctx context.Context, srv MCPServer) (MCPServer, error)
	DeleteMCPServer(ctx context.Context, id string) error

	UpsertUserMCPPreference(ctx context.Context, pref UserMCPPreference) (UserMCPPreference, error)
	ListUserMCPPreferences(ctx context.Context, userID string) ([]UserMCPPreference, error)

	UpsertBotConnectorOverride(ctx context.Context, ov BotConnectorOverride) (BotConnectorOverride, error)
	ListBotConnectorOverrides(ctx context.Context, userID, botID string) ([]BotConnectorOverride, error)

	CreateToolApproval(ctx context.Context, a ToolApproval) (ToolApproval, error)
	GetToolApprovalByID(ctx context.Context, userID, approvalID string) (ToolApproval, error)
	ListToolApprovalsByMessageIDs(ctx context.Context, userID string, messageIDs []string) (map[string][]ToolApproval, error)
	ListToolApprovalsByBot(ctx context.Context, userID, botID string, statusFilter *protocol.ToolApprovalStatus) ([]ToolApproval, error)
	// ClaimToolApprovalForExecution atomically transitions pending -> executing when expires_at > now.
	// If the row is pending but expired, it transitions pending -> expired and returns (row, false, nil).
	// If the row is already non-pending, it returns (row, false, nil).
	ClaimToolApprovalForExecution(ctx context.Context, userID, approvalID string, sessionID *string, now time.Time) (ToolApproval, bool, error)
	// CancelToolApproval atomically transitions pending -> canceled when expires_at > now.
	// If expired, transitions pending -> expired and returns (row, false, nil).
	CancelToolApproval(ctx context.Context, userID, approvalID string, sessionID *string, now time.Time) (ToolApproval, bool, error)
	CompleteToolApproval(ctx context.Context, userID, approvalID string, status protocol.ToolApprovalStatus, resultSummary, errMsg string, now time.Time) (ToolApproval, error)
	ExpirePendingToolApprovals(ctx context.Context, now time.Time, limit int) ([]ToolApproval, error)
	FailStaleExecutingToolApprovals(ctx context.Context, staleBefore time.Time, errMsg string, now time.Time, limit int) ([]ToolApproval, error)
	CancelPendingToolApprovalsByMessage(ctx context.Context, userID, botID, messageID string, now time.Time) ([]ToolApproval, error)
	CancelPendingToolApprovalsBySourceKey(ctx context.Context, userID *string, sourceKey string, now time.Time) ([]ToolApproval, error)

	// V2.3: Proactive schedules & idempotent schedule runs
	AcquireUserScheduleLock(ctx context.Context, userID string) error
	CreateSchedule(ctx context.Context, sc Schedule) (Schedule, error)
	GetScheduleByID(ctx context.Context, userID, scheduleID string) (Schedule, error)
	GetScheduleByIDInternal(ctx context.Context, scheduleID string) (Schedule, error)
	ListSchedules(ctx context.Context, filter ScheduleFilter) ([]Schedule, error)
	CountActiveSchedules(ctx context.Context, userID string) (int, error)
	UpdateSchedule(ctx context.Context, sc Schedule) (Schedule, error)
	DeleteSchedule(ctx context.Context, userID, scheduleID string) (Schedule, error)
	ListDueSchedules(ctx context.Context, now time.Time, limit int) ([]Schedule, error)
	TryCreateScheduleRun(ctx context.Context, run ScheduleRun) (ScheduleRun, bool, error)
	ClaimDueScheduleRun(ctx context.Context, now time.Time) (*ScheduleRun, error)
	RequeueScheduleRun(ctx context.Context, runID string, retryAfter time.Time, backoffAttempts int, errMsg string) (ScheduleRun, error)
	CompleteScheduleRun(ctx context.Context, runID string, status protocol.ScheduleRunStatus, assistantMsgID *string, approvalID *string, errMsg string, finishedAt time.Time) (ScheduleRun, error)
	ListScheduleRuns(ctx context.Context, scheduleID string, limit int) ([]ScheduleRun, error)
	ReclaimStaleRunningScheduleRuns(ctx context.Context, staleBefore time.Time, errMsg string, now time.Time, limit int) ([]ScheduleRun, error)
	ConvergeOrphanOnceSchedules(ctx context.Context, staleBefore time.Time, now time.Time, limit int) ([]Schedule, error)
	CancelPendingToolApprovalsBySchedule(ctx context.Context, userID, scheduleID string, now time.Time) ([]ToolApproval, error)

	// V2.4-A: Tool Engine v2 monotonic loaded_tools, output watermark, tool traces/citations,
	// verbal approval audit, and content-addressed overflow blobs.
	UpdateTopicSegmentToolState(ctx context.Context, userID, segmentID string, loadedTools []string, clearedThrough *int64) (TopicSegment, error)
	AppendMessageToolTraces(ctx context.Context, userID, botID, msgID string, traces []protocol.ToolTraceDTO, citations []protocol.CitationDTO) (Message, error)
	ClaimToolApprovalForExecutionWithAudit(ctx context.Context, userID, approvalID string, audit ToolApprovalDecisionAudit, now time.Time) (ToolApproval, bool, error)
	CancelToolApprovalWithAudit(ctx context.Context, userID, approvalID string, audit ToolApprovalDecisionAudit, now time.Time) (ToolApproval, bool, error)
	UpsertToolOverflow(ctx context.Context, blob ToolOverflowBlob) (ToolOverflowBlob, error)
	GetToolOverflow(ctx context.Context, userID, refID string, now time.Time) (ToolOverflowBlob, error)
	DeleteExpiredToolOverflows(ctx context.Context, now time.Time, limit int) (int64, int64, error)
	GetToolOverflowStats(ctx context.Context) (ToolOverflowStats, error)

	// V2.4-B: Native UI blocks, todo strip, client approval stop/metadata, and tool_questions state machine.
	AppendMessageUIBlocks(ctx context.Context, userID, botID, msgID string, blocks []protocol.UIBlockDTO) (Message, error)
	SetMessageTodoItems(ctx context.Context, userID, botID, msgID string, items []protocol.TodoItemDTO) (Message, error)
	StopExecutingToolApproval(ctx context.Context, userID, approvalID, resultSummary, errMsg string, now time.Time) (ToolApproval, bool, error)
	UpdateToolApprovalExecutionMeta(ctx context.Context, userID, approvalID, diffPreview, revealPath string, uiMeta map[string]any, now time.Time) (ToolApproval, error)
	CreateToolQuestion(ctx context.Context, q ToolQuestion) (ToolQuestion, error)
	GetToolQuestionByID(ctx context.Context, userID, questionID string) (ToolQuestion, error)
	ListToolQuestionsByMessageIDs(ctx context.Context, userID string, messageIDs []string) (map[string][]ToolQuestion, error)
	ListPendingToolQuestionsByBot(ctx context.Context, userID, botID string) ([]ToolQuestion, error)
	AnswerToolQuestion(ctx context.Context, userID, questionID string, answers []protocol.ToolQuestionAnswerDTO, now time.Time) (ToolQuestion, bool, error)
	CancelToolQuestion(ctx context.Context, userID, questionID string, now time.Time) (ToolQuestion, bool, error)
	MarkPendingToolQuestionsAnsweredByMessage(ctx context.Context, userID, botID, userMessageID string, now time.Time) ([]ToolQuestion, error)
	ExpirePendingToolQuestions(ctx context.Context, now time.Time, limit int) ([]ToolQuestion, error)

	// V2.5-A: User timezone, memory sleep consolidation, batch revisions, and per-bot one-shot scheduled sends.
	UpdateUserTimezone(ctx context.Context, userID, tz string) error
	ListMemoryRevisionsByBatch(ctx context.Context, userID, batchID string) ([]MemoryRevision, error)

	TryStartMemorySleepRun(ctx context.Context, run MemorySleepRun) (MemorySleepRun, bool, error)
	UpdateMemorySleepRunHeartbeat(ctx context.Context, runID string, now time.Time) error
	CompleteMemorySleepRun(ctx context.Context, run MemorySleepRun) (MemorySleepRun, error)
	HealInterruptedSleepRuns(ctx context.Context, staleBefore, now time.Time) (int64, error)
	ListMemorySleepRuns(ctx context.Context, userID string, limit int) ([]MemorySleepRun, error)
	GetMemorySleepOverview(ctx context.Context, since time.Time) (MemorySleepOverviewDTO, error)
	ListMemorySleepDueUsers(ctx context.Context, now time.Time, dailyTime string, maxConsecutiveFail int, limit int) ([]User, error)

	GetActiveScheduledSend(ctx context.Context, userID, botID string) (*BotScheduledSend, error)
	ListActiveScheduledSendsByUser(ctx context.Context, userID string) ([]BotScheduledSend, error)
	UpsertScheduledSend(ctx context.Context, send BotScheduledSend) (BotScheduledSend, error)
	CancelScheduledSend(ctx context.Context, userID, botID string, now time.Time) (bool, error)
	ListDueScheduledSends(ctx context.Context, now time.Time, limit int) ([]BotScheduledSend, error)
	HasActiveHoldingScheduledSends(ctx context.Context) (bool, error)
	MarkScheduledSendHolding(ctx context.Context, id string, nextRetryAt time.Time, attempts int, lastErr string, now time.Time) (BotScheduledSend, error)
	ClaimScheduledSendForDispatch(ctx context.Context, id string, now time.Time) (BotScheduledSend, bool, error)
	ReholdDispatchingScheduledSend(ctx context.Context, id string, nextRetryAt time.Time, attempts int, lastErr string, now time.Time) (BotScheduledSend, bool, error)
	MarkScheduledSendSent(ctx context.Context, id, msgID string, now time.Time) (BotScheduledSend, error)
	ReclaimStaleDispatchingScheduledSends(ctx context.Context, staleBefore, now time.Time, maxHoldDuration time.Duration) (int64, error)
	ClaimAndMarkScheduledSendSent(ctx context.Context, id string, now time.Time) (BotScheduledSend, bool, error)
	SetScheduledSendMessageID(ctx context.Context, id, msgID string, now time.Time) error
	MarkScheduledSendFailed(ctx context.Context, id, errMsg string, now time.Time) (BotScheduledSend, error)

	// V2.5-C: Bounded 30-minute startup recovery queries (strictly scoped by updated_at >= since)
	// with distributed advisory lock and conditional SQL mutations.
	TryAcquireStartupRecoveryLock(ctx context.Context) (release func(context.Context), acquired bool, err error)
	FailStaleExecutingToolApprovalsSince(ctx context.Context, since, staleBefore time.Time, errMsg string, now time.Time, limit int) ([]ToolApproval, error)
	ListStaleStreamingMessages(ctx context.Context, since, staleBefore time.Time, limit int) ([]Message, error)
	ListBotsWithActiveRunSince(ctx context.Context, since, staleBefore time.Time, limit int) ([]Bot, error)
	DeleteStreamingMessageIfEmpty(ctx context.Context, userID, botID, msgID string) (bool, error)
	FailStreamingMessageIfStreaming(ctx context.Context, userID, botID, msgID string, updatedAt time.Time) (Message, bool, error)
	ClearBotActiveRunIfMatch(ctx context.Context, userID, botID, expectedRunID string, now time.Time) (bool, error)

	// V2.7: Immutable message_turn_contexts snapshots, checkpoint compaction state/telemetry,
	// multi-mark tool output clearing, and cross-turn tool call trajectory persistence.
	SaveMessageTurnContextOnce(ctx context.Context, tc MessageTurnContext) (MessageTurnContext, bool, error)
	ListMessageTurnContextsByIDs(ctx context.Context, userID string, messageIDs []string) (map[string]MessageTurnContext, error)
	UpdateTopicSegmentCompaction(ctx context.Context, userID, segmentID string, patch TopicSegmentCompactionPatch) (TopicSegment, error)
	UpdateTopicSegmentPromptTelemetry(ctx context.Context, userID, segmentID string, measuredInput, estInput int64, wasCompacted bool, nextState string) error
	AppendTopicSegmentToolClearMark(ctx context.Context, userID, segmentID string, mark ToolClearMark) error
	SaveMessageToolSteps(ctx context.Context, userID, botID, assistantMessageID string, steps []MessageToolStep) error
	ListMessageToolStepsByAssistantIDs(ctx context.Context, userID, botID string, assistantMessageIDs []string) (map[string][]MessageToolStep, error)
	PruneOldCompactedToolSteps(ctx context.Context, olderThan time.Time, limit int) (int64, error)

	// V2.8: Memory v3 hybrid cognitive search, bi-temporal version chains, ACT-R access reinforcement,
	// Epoch-pinned procedural snapshots, D3-safe version deletion, and idempotent search_tsv backfill.
	SearchMemoriesHybridV28(ctx context.Context, opts MemorySearchOptions) ([]ScoredMemory, error)
	ListMemoryVersionChainsByFactGroups(ctx context.Context, userID string, factGroupIDs []string, maxPerGroup int) (map[string][]Memory, error)
	TouchMemoryAccess(ctx context.Context, userID string, memoryIDs []string, accessedAt time.Time) error
	UpdateTopicSegmentProceduralSnapshot(ctx context.Context, userID, segmentID, snapshot string) error
	SupersedeMemoryTx(ctx context.Context, in SupersedeMemoryInput) (SupersedeMemoryResult, error)
	SoftDeleteMemoryVersion(ctx context.Context, userID, memoryID string, now time.Time) (Memory, error)
	BackfillMemorySearchTokensBatch(ctx context.Context, limit int, tokenize func(string) string) (int, error)
	BackfillTopicSegmentSearchTokensBatch(ctx context.Context, limit int, tokenize func(string) string) (int, error)
	BackfillMessageSearchTokensBatch(ctx context.Context, limit int, tokenize func(string) string) (int, error)

	// V2.9: Idle topic routing atomic segment switch, authoritative user interaction clock,
	// and conditional idempotent background preheat writeback.
	SwitchTopicSegmentAtomic(ctx context.Context, in SwitchTopicSegmentInput) (closedOld *TopicSegment, activeNew TopicSegment, switched bool, err error)
	UpdateTopicSegmentLastUserInteraction(ctx context.Context, userID, botID, segmentID string, at time.Time) error
	UpdateTopicSegmentPreheat(ctx context.Context, userID, botID, segmentID, summary string, throughSeq int64, at time.Time) (updated bool, err error)

	// V2.13: Active conversation search tool (cross-bot, date-bounded, multi-tenant isolated)
	SearchConversationMessages(ctx context.Context, filter ConversationMessageSearchFilter) ([]MessageSearchHit, error)
	SearchConversationTopicSegments(ctx context.Context, filter ConversationSegmentSearchFilter) ([]ConversationTopicSegmentHit, error)
	GetActiveMessageForConversationSearch(ctx context.Context, userID, msgID string, excl ConversationMessageExclusion) (Message, string, error)
	GetClosedTopicSegmentForConversationSearch(ctx context.Context, userID, segmentID string) (TopicSegment, string, error)
	ListAdjacentConversationMessages(ctx context.Context, req AdjacentConversationMessagesRequest) (before []Message, after []Message, err error)
	ListConversationSegmentSampleMessages(ctx context.Context, userID, botID string, startSeq, endSeq int64, headLimit, tailLimit int, excl ConversationMessageExclusion) ([]Message, error)

	// V2.11: Admin editable system prompt config, send_message multi-bubble / lazy carrier persistence,
	// turn-group supersede, and Epoch-pinned system prompt snapshot writeback.
	GetAdminSystemPromptConfig(ctx context.Context) (*AdminSystemPromptConfig, error)
	SaveAdminSystemPromptConfig(ctx context.Context, update AdminSystemPromptUpdate) (*AdminSystemPromptConfig, error)
	CreateAssistantBubbleMessage(ctx context.Context, params CreateBubbleParams) (*Message, error)
	SupersedeTurnAssistantMessages(ctx context.Context, userID, botID, parentUserMsgID string) ([]string, error)
	ListTurnAssistantMessages(ctx context.Context, userID, botID, parentUserMsgID string) ([]Message, error)
	UpdateTopicSegmentSystemPrompt(ctx context.Context, userID, segmentID string, version int64, snapshot, hash string) error

	// V2.14: 70% asynchronous pre-compaction, 80% 0ms atomic promotion, transactional pending invalidation,
	// and tenant-scoped pointer ownership verification for rolling summary sanitization.
	UpdateTopicSegmentPendingCompaction(ctx context.Context, userID, botID, segmentID string, expectedCompactedThroughSeq, pendingThroughSeq int64, pendingSummary string, createdAt time.Time) (updated bool, err error)
	PromotePendingCompactionAtomic(ctx context.Context, userID, botID, segmentID string, expectedPendingThroughSeq int64, newState string) (seg TopicSegment, promoted bool, err error)
	ClearPendingCompaction(ctx context.Context, userID, botID, segmentID string, minAffectedSeq int64) error
	FilterOwnedMessageIDs(ctx context.Context, userID, botID string, ids []string) (map[string]struct{}, error)
	FilterOwnedAttachmentIDs(ctx context.Context, userID, botID string, ids []string) (map[string]struct{}, error)

	// V3.0 M1: Mobile push token registry and aggregate unread badge calculation.
	UpsertPushToken(ctx context.Context, tok UserPushToken) (UserPushToken, error)
	RebindPushTokensSession(ctx context.Context, oldSessionID, newSessionID string) error
	ListActivePushTokensByUserID(ctx context.Context, userID string) ([]UserPushToken, error)
	DeletePushTokenForUser(ctx context.Context, userID, platform, pushToken string) (int64, error)
	DeletePushTokenByValue(ctx context.Context, platform, pushToken string) (int64, error)
	DeletePushTokensBySessionID(ctx context.Context, sessionID string) (int64, error)
	DeletePushTokensByUserID(ctx context.Context, userID string) (int64, error)
	DeletePushTokensByUserExceptSession(ctx context.Context, userID, keepSessionID string) (int64, error)
	CountTotalUnreadByUser(ctx context.Context, userID string) (int, error)

	// V4.3 Phase 1: Hosted email accounts and send idempotency receipts.
	CreateEmailAccount(ctx context.Context, acct UserEmailAccount) (UserEmailAccount, error)
	GetEmailAccountByID(ctx context.Context, userID, accountID string) (UserEmailAccount, error)
	GetEmailAccountByIDInternal(ctx context.Context, accountID string) (UserEmailAccount, error)
	ListEmailAccounts(ctx context.Context, userID string) ([]UserEmailAccount, error)
	UpdateEmailAccount(ctx context.Context, acct UserEmailAccount) (UserEmailAccount, error)
	UpdateEmailAccountStatus(ctx context.Context, userID, accountID string, status protocol.EmailAccountStatus, lastError string, consecutiveFailures int, testedAt *time.Time) error
	DeleteEmailAccount(ctx context.Context, userID, accountID string) error
	EnsureDefaultEmailAccount(ctx context.Context, userID, preferredAccountID string) error
	TryBeginEmailSendReceipt(ctx context.Context, receipt EmailSendReceipt) (EmailSendReceipt, bool, error)
	FinishEmailSendReceipt(ctx context.Context, operationID string, status EmailSendReceiptStatus, errorMsg string) error

	// V4.3 Phase 2: IMAP folder polling cursors, email automations, and deduplicated runs.
	EnsureEmailFolderCursor(ctx context.Context, accountID, folder string, nextPollAt time.Time, pollIntervalSec int) (EmailFolderCursor, error)
	ResetEmailFolderCursor(ctx context.Context, accountID, folder string, nextPollAt time.Time, pollIntervalSec int) (EmailFolderCursor, error)
	ClaimDueEmailFolderCursors(ctx context.Context, workerID string, now time.Time, lockDuration time.Duration, limit int) ([]EmailFolderCursor, error)
	RenewEmailFolderCursorLease(ctx context.Context, cursorID, workerID string, lockedUntil time.Time) (bool, error)
	UpdateEmailFolderCursor(ctx context.Context, cursor EmailFolderCursor) error
	CreateEmailAutomation(ctx context.Context, rule EmailAutomation) (EmailAutomation, error)
	GetEmailAutomation(ctx context.Context, userID, automationID string) (EmailAutomation, error)
	ListEmailAutomations(ctx context.Context, filter EmailAutomationFilter) ([]EmailAutomation, error)
	ListActiveEmailAutomationsByAccountFolder(ctx context.Context, accountID, folder string) ([]EmailAutomation, error)
	UpdateEmailAutomation(ctx context.Context, rule EmailAutomation) (EmailAutomation, error)
	DeleteEmailAutomation(ctx context.Context, userID, automationID string) (EmailAutomation, error)
	CountActiveEmailAutomationsByUser(ctx context.Context, userID string) (int, error)
	TryCreateEmailAutomationRun(ctx context.Context, run EmailAutomationRun) (EmailAutomationRun, bool, error)
	FinishEmailAutomationRun(ctx context.Context, run EmailAutomationRun) error
	ResetEmailAutomationUnreadStreakByBot(ctx context.Context, userID, botID string) (int64, error)
	PauseActiveEmailAutomationsByAccount(ctx context.Context, userID, accountID string, reason protocol.EmailAutomationPauseReason) ([]EmailAutomation, error)
	PruneOldEmailAutomationRuns(ctx context.Context, cutoff time.Time) (int64, error)

	// V4.4 Phase 1: Browser human-in-the-loop handoffs.
	CreateBrowserHandoff(ctx context.Context, h BrowserHandoff) (BrowserHandoff, error)
	GetBrowserHandoffByID(ctx context.Context, userID, handoffID string) (BrowserHandoff, error)
	ListBrowserHandoffsByMessageIDs(ctx context.Context, userID string, messageIDs []string) (map[string][]BrowserHandoff, error)
	ListWaitingBrowserHandoffsByBot(ctx context.Context, userID, botID string) ([]BrowserHandoff, error)
	ResumeBrowserHandoff(ctx context.Context, userID, handoffID string, expectedEpoch *int, resumeRunID *string, now time.Time) (BrowserHandoff, bool, error)
	BumpBrowserHandoffEpoch(ctx context.Context, userID, handoffID string, sessionEpoch int, now time.Time) (BrowserHandoff, error)
	BumpWaitingBrowserHandoffsEpoch(ctx context.Context, userID, clientInstanceID string, sessionEpoch int, now time.Time) ([]BrowserHandoff, error)
	CancelBrowserHandoff(ctx context.Context, userID, handoffID string, now time.Time) (BrowserHandoff, bool, error)
	ExpireOverdueBrowserHandoffs(ctx context.Context, now time.Time, limit int) ([]BrowserHandoff, error)

	// V4.5 Phase 1: Cloud-native Global & Per-Bot Skills System (skills + skill_assets).
	CreateSkill(ctx context.Context, sk Skill, assets []SkillAsset) (Skill, []SkillAsset, error)
	GetSkillByID(ctx context.Context, id string) (Skill, []SkillAsset, error)
	GetSkillBySlug(ctx context.Context, scope protocol.SkillScope, ownerUserID, botID, slug string) (Skill, []SkillAsset, error)
	ListGlobalSkills(ctx context.Context, enabledOnly bool) ([]Skill, map[string]int, error)
	ListBotSkills(ctx context.Context, ownerUserID, botID string, enabledOnly bool) ([]Skill, map[string]int, error)
	UpdateSkill(ctx context.Context, sk Skill, expectedVersion *int, replaceAssets bool, newAssets []SkillAsset, deleteAssetPaths []string) (Skill, []SkillAsset, error)
	DeleteSkill(ctx context.Context, id string, expectedVersion *int) (Skill, error)
	GetSkillAssetByPath(ctx context.Context, skillID, assetPath string) (SkillAsset, error)
	ListSkillAssets(ctx context.Context, skillID string, includeData bool) ([]SkillAsset, error)
	FindAttachedByBotSHA256(ctx context.Context, userID, botID, sha256Hex string) (Attachment, error)
}
