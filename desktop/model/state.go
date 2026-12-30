package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/google/uuid"

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/protocol"
)

type AuthGate string

const (
	GateLogin    AuthGate = "login"
	GatePending  AuthGate = "pending"
	GateDisabled AuthGate = "disabled"
	GateRejected AuthGate = "rejected"
	GateReady    AuthGate = "ready"

	// DefaultThinkingStatus is the optimistic TTFT status shown in the Bot avatar Shimmer row
	// immediately after sending a message or resuming after approval until SSE status/bubble arrives.
	DefaultThinkingStatus = "思考中…"
)

// StripHiddenProtocolTags defensively removes <fairy_status>...</fairy_status>,
// <fairy_internal>...</fairy_internal>, <fairy_notification>...</fairy_notification>,
// and <fairy_no_output/> protocol blocks (including any unclosed trailing prefix)
// so internal status/notification/no-output protocol tags can never leak into assistant chat bubbles.
func StripHiddenProtocolTags(raw string) string {
	if raw == "" || !strings.Contains(raw, "<fairy_") {
		return raw
	}
	s := raw
	for _, selfClosing := range []string{"<fairy_no_output/>", "<fairy_no_output />"} {
		s = strings.ReplaceAll(s, selfClosing, "")
	}
	for _, tag := range []string{"fairy_status", "fairy_internal", "fairy_notification"} {
		openTag := "<" + tag + ">"
		closeTag := "</" + tag + ">"
		for {
			start := strings.Index(s, openTag)
			if start < 0 {
				break
			}
			end := strings.Index(s[start+len(openTag):], closeTag)
			if end < 0 {
				s = s[:start]
				break
			}
			s = s[:start] + s[start+len(openTag)+end+len(closeTag):]
		}
	}
	// Strip partial opening or closing protocol tag at the tail (e.g. "<fairy_sta", "<fairy_no_o", "<fairy_noti").
	if idx := strings.LastIndex(s, "<"); idx >= 0 {
		tail := s[idx:]
		for _, candidate := range []string{
			"<fairy_status>", "</fairy_status>",
			"<fairy_internal>", "</fairy_internal>",
			"<fairy_notification>", "</fairy_notification>",
			"<fairy_no_output/>", "<fairy_no_output />",
		} {
			if strings.HasPrefix(candidate, tail) {
				s = s[:idx]
				break
			}
		}
	}
	return s
}

// HasVisibleBodyText reports whether raw contains at least one visible non-whitespace character
// after removing any hidden protocol tags.
func HasVisibleBodyText(raw string) bool {
	return strings.TrimSpace(StripHiddenProtocolTags(raw)) != ""
}

// IsScheduleMutationToolName reports whether name is one of the 3 schedule mutation tools
// whose legacy receipt traces are superseded by V2.16 centered timeline system_event rows.
func IsScheduleMutationToolName(name string) bool {
	switch strings.TrimSpace(name) {
	case "schedule_create", "schedule_update", "schedule_delete":
		return true
	default:
		return false
	}
}

func hasReceiptToolTraces(traces []protocol.ToolTraceDTO) bool {
	for _, tr := range traces {
		if IsScheduleMutationToolName(tr.ToolName) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(tr.CapsuleMode), "receipt") {
			return true
		}
	}
	return false
}

// ActiveRunStream holds live reactive signals for one streaming assistant generation.
// Keyed per bot_id so multiple bots stream concurrently while each bot enforces single-flight.
type ActiveRunStream struct {
	mu                 sync.RWMutex
	BotID              string
	RunID              string
	UserMsgID          string
	AssistantMsgID     string
	LastEventID        string
	streamedText       string
	toolStatus         string
	statusText         string
	hasServerStatus    bool
	hasVisibleText     bool
	statusShownAt      time.Time
	pendingStatusText  string
	dwellTimer         *time.Timer
	debounceTimer      *time.Timer
	shimmerGen         uint64
	terminal           bool
	deliveredBubbles   map[string]bool
	activeToolCallIDs  map[string]bool
	anonToolSeq        uint64
	postBubbleDebounce time.Duration
	minStatusDwell     time.Duration
	Text               *ui.Signal[string]
	ToolStatus         *ui.Signal[string]
	StatusText         *ui.Signal[string]
	ActiveToolCalls    *ui.Signal[int]
	HasVisibleText     *ui.Signal[bool]
	Done               *ui.Signal[bool]
	Cancel             context.CancelFunc
	finishedCh         chan struct{}
}

func (r *ActiveRunStream) stopTimersLocked() {
	if r.dwellTimer != nil {
		r.dwellTimer.Stop()
		r.dwellTimer = nil
	}
	if r.debounceTimer != nil {
		r.debounceTimer.Stop()
		r.debounceTimer = nil
	}
}

// StopTimers cancels any pending V2.11 Shimmer dwell or post-bubble debounce timers.
func (r *ActiveRunStream) StopTimers() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.shimmerGen++
	r.stopTimersLocked()
	r.pendingStatusText = ""
	r.mu.Unlock()
}

// RecordDeliveredBubble tracks a delivered V2.11 message_bubble ID and returns the total count.
func (r *ActiveRunStream) RecordDeliveredBubble(msgID string) int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deliveredBubbles == nil {
		r.deliveredBubbles = make(map[string]bool)
	}
	if msgID != "" {
		r.deliveredBubbles[msgID] = true
	}
	return len(r.deliveredBubbles)
}

// DeliveredBubbleCount returns how many message_bubble items have arrived on this run.
func (r *ActiveRunStream) DeliveredBubbleCount() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.deliveredBubbles)
}

// ApplyServerStatus applies an explicit <fairy_status> SSEEventStatus with V2.11 800ms minimum dwell
// across consecutive explicit statuses, while immediately superseding neutral/debounce states.
func (r *ActiveRunStream) ApplyServerStatus(raw string, dispatch func(func())) {
	if r == nil {
		return
	}
	txt := strings.TrimSpace(raw)
	r.mu.Lock()
	if r.terminal {
		r.mu.Unlock()
		return
	}
	if r.debounceTimer != nil {
		r.debounceTimer.Stop()
		r.debounceTimer = nil
	}
	if txt == "" {
		r.shimmerGen++
		r.stopTimersLocked()
		r.pendingStatusText = ""
		r.hasServerStatus = false
		r.statusText = ""
		r.mu.Unlock()
		if dispatch != nil && r.StatusText != nil {
			dispatch(func() { r.StatusText.Set(r.GetStatusText()) })
		}
		return
	}

	minDwell := r.minStatusDwell
	if minDwell <= 0 {
		minDwell = DefaultMinStatusDwell
	}
	// If an explicit <fairy_status> is already displayed and has not completed its 800ms minimum dwell,
	// queue the latest incoming status and swap smoothly once the dwell window finishes.
	if r.hasServerStatus && r.statusText != "" && r.statusText != txt && !r.statusShownAt.IsZero() {
		elapsed := time.Since(r.statusShownAt)
		if elapsed < minDwell {
			r.pendingStatusText = txt
			if r.dwellTimer == nil {
				gen := r.shimmerGen
				wait := minDwell - elapsed
				var self *time.Timer
				self = time.AfterFunc(wait, func() {
					r.mu.Lock()
					if r.dwellTimer == self {
						r.dwellTimer = nil
					}
					if r.terminal || r.shimmerGen != gen || r.pendingStatusText == "" {
						r.mu.Unlock()
						return
					}
					next := r.pendingStatusText
					r.pendingStatusText = ""
					r.hasServerStatus = true
					r.statusText = next
					r.statusShownAt = time.Now()
					r.mu.Unlock()
					if dispatch != nil && r.StatusText != nil {
						dispatch(func() { r.StatusText.Set(r.GetStatusText()) })
					}
				})
				r.dwellTimer = self
			}
			r.mu.Unlock()
			return
		}
	}

	r.shimmerGen++
	r.stopTimersLocked()
	r.pendingStatusText = ""
	r.hasServerStatus = true
	r.statusText = txt
	r.statusShownAt = time.Now()
	r.mu.Unlock()

	if dispatch != nil && r.StatusText != nil {
		dispatch(func() { r.StatusText.Set(r.GetStatusText()) })
	}
}

// HandleBubbleDelivered atomically clears the active Shimmer status and discards any pending
// dwell-queued <fairy_status> when a message_bubble lands. If hasMoreToolWork is true it
// transitions immediately (0ms) to neutral "思考中…"; otherwise it enters the 250ms debounce window.
func (r *ActiveRunStream) HandleBubbleDelivered(hasMoreToolWork bool, dispatch func(func())) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.terminal {
		r.mu.Unlock()
		return
	}
	r.shimmerGen++
	gen := r.shimmerGen
	r.stopTimersLocked()
	r.pendingStatusText = ""
	r.hasServerStatus = false
	r.statusShownAt = time.Time{}

	if hasMoreToolWork {
		r.statusText = DefaultThinkingStatus
		r.mu.Unlock()
		if dispatch != nil && r.StatusText != nil {
			dispatch(func() { r.StatusText.Set(r.GetStatusText()) })
		}
		return
	}

	r.statusText = ""
	debounce := r.postBubbleDebounce
	if debounce <= 0 {
		debounce = DefaultPostBubbleDebounce
	}
	var self *time.Timer
	self = time.AfterFunc(debounce, func() {
		r.mu.Lock()
		if r.debounceTimer == self {
			r.debounceTimer = nil
		}
		if r.terminal || r.shimmerGen != gen {
			r.mu.Unlock()
			return
		}
		r.hasServerStatus = false
		r.statusText = DefaultThinkingStatus
		r.mu.Unlock()
		if dispatch != nil && r.StatusText != nil {
			dispatch(func() { r.StatusText.Set(r.GetStatusText()) })
		}
	})
	r.debounceTimer = self
	r.mu.Unlock()

	if dispatch != nil && r.StatusText != nil {
		dispatch(func() { r.StatusText.Set(r.GetStatusText()) })
	}
}

// ClearShimmerTerminal marks the run terminal, cancels all Shimmer timers, discards queued status,
// and hides Shimmer immediately.
func (r *ActiveRunStream) ClearShimmerTerminal(dispatch func(func())) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.terminal = true
	r.shimmerGen++
	r.stopTimersLocked()
	r.pendingStatusText = ""
	r.hasServerStatus = false
	r.statusShownAt = time.Time{}
	r.statusText = ""
	r.toolStatus = ""
	if len(r.activeToolCallIDs) > 0 {
		clear(r.activeToolCallIDs)
	}
	r.mu.Unlock()
	if dispatch != nil {
		dispatch(func() {
			if r.StatusText != nil {
				r.StatusText.Set(r.GetStatusText())
			}
			if r.ToolStatus != nil {
				r.ToolStatus.Set(r.GetToolStatus())
			}
			if r.ActiveToolCalls != nil && r.ActiveToolCalls.Peek() != 0 {
				r.ActiveToolCalls.Set(0)
			}
		})
	}
}

// SetToolStatus updates the transient read-only tool status string safely.
func (r *ActiveRunStream) SetToolStatus(status string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.toolStatus = status
	r.mu.Unlock()
}

// GetToolStatus safely reads the current transient read-only tool status string.
func (r *ActiveRunStream) GetToolStatus() string {
	if r == nil {
		return ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.toolStatus
}

// SetStatusText updates the V2.4.1 Bot avatar Shimmer status line safely.
func (r *ActiveRunStream) SetStatusText(status string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.statusText = status
	r.mu.Unlock()
}

// GetStatusText safely reads the current V2.4.1 Bot avatar Shimmer status line.
func (r *ActiveRunStream) GetStatusText() string {
	if r == nil {
		return ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.statusText
}

// SetHasServerStatus tracks whether an explicit SSEEventStatus is currently authoritative.
func (r *ActiveRunStream) SetHasServerStatus(v bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.hasServerStatus = v
	r.mu.Unlock()
}

// HasServerStatus reports whether an explicit SSEEventStatus is currently active.
func (r *ActiveRunStream) HasServerStatus() bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.hasServerStatus
}

// SetHasVisibleBody updates whether the stream has emitted any visible body text safely.
func (r *ActiveRunStream) SetHasVisibleBody(v bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.hasVisibleText = v
	r.mu.Unlock()
}

// HasVisibleBody safely reads whether the stream has emitted any visible body text.
func (r *ActiveRunStream) HasVisibleBody() bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.hasVisibleText
}

// AppendText appends a streamed delta safely and returns the full accumulated text.
func (r *ActiveRunStream) AppendText(delta string) string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	r.streamedText += delta
	full := r.streamedText
	r.mu.Unlock()
	return full
}

// GetText safely reads the accumulated streamed text from any goroutine.
func (r *ActiveRunStream) GetText() string {
	if r == nil {
		return ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.streamedText
}

// UpdateMessageIDs fills in non-empty user/assistant message IDs in-place safely.
func (r *ActiveRunStream) UpdateMessageIDs(userMsgID, assistantMsgID string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	changed := false
	if userMsgID != "" && r.UserMsgID != userMsgID {
		r.UserMsgID = userMsgID
		changed = true
	}
	if assistantMsgID != "" && r.AssistantMsgID != assistantMsgID {
		r.AssistantMsgID = assistantMsgID
		changed = true
	}
	r.mu.Unlock()
	return changed
}

// GetMessageIDs safely reads userMsgID and assistantMsgID.
func (r *ActiveRunStream) GetMessageIDs() (userMsgID, assistantMsgID string) {
	if r == nil {
		return "", ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.UserMsgID, r.AssistantMsgID
}

// MemoryConflictDraft preserves the user's unsaved edit alongside the server's latest snapshot on 409 Conflict.
// SourceWindowID identifies the originating window ("" = main window, "standalone:<botID>" = standalone bot window)
// so only that window renders the 409 conflict modal without duplicating modals across open windows.
type MemoryConflictDraft struct {
	SourceWindowID   string
	MemoryID         string
	Scope            protocol.MemoryScope
	BotID            *string
	DraftContent     string
	DraftPinned      bool
	DraftExpiresAt   *time.Time
	DraftClearExpiry bool
	ServerLatest     protocol.MemoryDTO
}

// MemoryPanelState holds reactive data for either Global or Bot memory views.
type MemoryPanelState struct {
	Memories   *ui.Signal[[]protocol.MemoryDTO]
	MemoryMeta *ui.Signal[map[string]MemoryV25Meta]
	Budget     *ui.Signal[protocol.MemoryBudgetDTO]
	Revisions  *ui.Signal[[]protocol.MemoryRevisionDTO]
	Blocklist  *ui.Signal[[]protocol.MemoryBlocklistDTO]
	Loading    *ui.Signal[bool]
	Error      *ui.Signal[string]
	Warning    *ui.Signal[string]
}

func newMemoryPanelState() *MemoryPanelState {
	return &MemoryPanelState{
		Memories:   ui.NewSignalFunc([]protocol.MemoryDTO(nil), nil),
		MemoryMeta: ui.NewSignalFunc(map[string]MemoryV25Meta{}, nil),
		Budget:     ui.NewSignal(protocol.MemoryBudgetDTO{MaxTokens: 2500, MaxCount: 100, SoftMaxTokens: 3000, SoftMaxCount: 120}),
		Revisions:  ui.NewSignalFunc([]protocol.MemoryRevisionDTO(nil), nil),
		Blocklist:  ui.NewSignalFunc([]protocol.MemoryBlocklistDTO(nil), nil),
		Loading:    ui.NewSignal(false),
		Error:      ui.NewSignal(""),
		Warning:    ui.NewSignal(""),
	}
}

// BotChatState holds reactive conversation & memory state scoped to a single bot_id,
// shared across the main window and any focused standalone window open for that bot.
type BotChatState struct {
	BotID                    string
	Messages                 *ui.Signal[[]protocol.MessageDTO]
	HasMoreBefore            *ui.Signal[bool]
	HasMoreAfter             *ui.Signal[bool]
	HighlightedSeq           *ui.Signal[int64]
	HighlightedApprovalID    *ui.Signal[string]
	QuoteTarget              *ui.Signal[*protocol.MessageDTO]
	ComposerText             *ui.Signal[string]
	DraftAttachments         *ui.Signal[[]DraftAttachment]
	AttachmentNotice         *ui.Signal[string]
	Connectors               *ui.Signal[[]protocol.BotConnectorItemDTO]
	BotMCPServers            *ui.Signal[[]protocol.MCPServerDTO]
	BotMCPLoading            *ui.Signal[bool]
	BotMCPPolicy             *ui.Signal[*protocol.PersonalMCPPolicyDTO]
	BotMCPTotalPersonalCount *ui.Signal[int]
	Memory                   *MemoryPanelState
}

func newBotChatState(botID string) *BotChatState {
	return &BotChatState{
		BotID:                    botID,
		Messages:                 ui.NewSignalFunc([]protocol.MessageDTO(nil), nil),
		HasMoreBefore:            ui.NewSignal(false),
		HasMoreAfter:             ui.NewSignal(false),
		HighlightedSeq:           ui.NewSignal[int64](0),
		HighlightedApprovalID:    ui.NewSignal(""),
		QuoteTarget:              ui.NewSignal[*protocol.MessageDTO](nil),
		ComposerText:             ui.NewSignal(""),
		DraftAttachments:         ui.NewSignalFunc([]DraftAttachment(nil), nil),
		AttachmentNotice:         ui.NewSignal(""),
		Connectors:               ui.NewSignalFunc([]protocol.BotConnectorItemDTO(nil), nil),
		BotMCPServers:            ui.NewSignalFunc([]protocol.MCPServerDTO(nil), nil),
		BotMCPLoading:            ui.NewSignal(false),
		BotMCPPolicy:             ui.NewSignalFunc[*protocol.PersonalMCPPolicyDTO](nil, nil),
		BotMCPTotalPersonalCount: ui.NewSignal(0),
		Memory:                   newMemoryPanelState(),
	}
}

// AppState is the central reactive state & action store for Fairy Desktop.
type AppState struct {
	Store   *LocalStore
	Client  *Client
	Secrets SecretStore

	mu                        sync.RWMutex
	uiMu                      sync.Mutex
	dispatchFn                func(func())
	activeRuns                map[string]*ActiveRunStream // botID -> active run
	botStates                 map[string]*BotChatState    // botID -> shared per-bot timeline & memory signals
	botUpdateSeq              map[string]uint64           // botID -> single authoritative monotonic bot mutation sequence
	botLoadSeq                map[string]uint64           // botID -> monotonic conversation load/send sequence dropping stale ListMessages snapshots
	sseRetryDelays            []time.Duration             // optional override for consumeRunStream backoff delays (tests)
	organizeSeq               uint64                      // monotonic global OrganizeBot sequence
	botMutQueue               *botMutationQueue           // single-user strictly FIFO serialized queue for UpdateBot + OrganizeBot
	deletedBots               map[string]bool             // tombstones preventing stale SSE/in-flight responses/rollbacks from resurrecting deleted bots
	deletedSections           map[string]bool             // tombstones preventing stale SSE/in-flight responses/rollbacks from resurrecting deleted sections or section_id refs
	syncCancel                context.CancelFunc
	syncUserID                string
	syncGen                   uint64
	authGen                   uint64
	sessionCtx                context.Context
	sessionCancel             context.CancelFunc
	stopWaitTimeout           time.Duration
	bgCtx                     context.Context
	bgCancel                  context.CancelFunc
	cachedUserID              string
	cachedGate                AuthGate
	cachedOfflineMode         bool
	cachedBots                []protocol.BotDTO
	botsCacheSynced           bool
	cachedBotSections         []protocol.BotSectionDTO
	cachedSelectedBotID       string
	cachedMessagesBotID       string
	cachedMessages            []protocol.MessageDTO
	cachedBotMessages         map[string][]protocol.MessageDTO
	ledger                    *MessageLedger
	cachedConflict            *MemoryConflictDraft
	avatarSeq                 uint64
	avatarCacheKey            string
	avatarCacheETag           string
	avatarCacheBytes          []byte
	cachedVisionSupported     bool
	attachmentCacheDir        string
	thumbCacheUserID          string
	thumbBytes                map[string][]byte
	thumbETags                map[string]string
	thumbBotIDs               map[string]string
	thumbInFlight             map[string]bool
	attCacheGen               uint64
	draftAttachments          map[string][]DraftAttachment
	draftGen                  map[string]uint64
	cachedConnectionsOverview *protocol.ConnectionsOverviewResponse
	cachedBotConnectors       map[string][]protocol.BotConnectorItemDTO
	cachedBotMCPServers       map[string]protocol.BotMCPServersResponse
	botMCPLoadInFlight        map[string]int
	botMCPLoadSeq             map[string]uint64
	botMCPLoadAppliedSeq      map[string]uint64
	botMCPApplyMu             sync.Mutex
	connIconBytes             map[string][]byte
	connIconURLs              map[string]string
	connIconETags             map[string]string
	connIconInFlight          map[string]uint64
	connIconInFlightSeq       uint64
	connIconCacheGen          uint64
	connIconGen               uint64
	approvalInFlight          map[string]bool
	approvalStopInFlight      map[string]bool
	approvalTerminal          map[string]bool
	approvalProgress          map[string]protocol.ApprovalProgressEventData
	questionInFlight          map[string]bool
	waitingUserBots           map[string]bool
	botFeedbackPulses         map[string]BotFeedbackPulse
	botFeedbackSeq            uint64
	connCacheGen              uint64
	connOverviewReqSeq        uint64
	connOverviewAppliedSeq    uint64
	connOverviewApplyMu       sync.Mutex
	cachedSchedules           protocol.ListSchedulesResponse
	cachedScheduleMeta        map[string]ScheduleV25Meta
	cachedScheduledSends      map[string]ScheduledSendDTO
	cachedRateLimitFails      map[string]RateLimitFailureInfo
	cachedTurnFailures        map[string]TurnFailureInfo
	shimmerDebounceOverride   time.Duration
	shimmerDwellOverride      time.Duration
	scheduledSendInFlight     map[string]bool
	memoryRestoreInFlight     map[string]bool
	memoryRevertInFlight      map[string]bool
	schedCacheGen             uint64
	prefsSaveMu               sync.Mutex
	prefs                     LocalPrefs
	resolvedLang              string
	clientInstanceID          string
	cachedLocalTools          LocalToolsConfig
	wsClient                  *clienttools.WSClient
	wsExec                    *clienttools.Executor
	wsUserID                  string
	wsDeps                    clienttools.Dependencies
	wsHTTPClient              *http.Client
	wsHeartbeatInterval       time.Duration

	// Callbacks wired by the desktop shell (notifications, toasts, tray badge, standalone window manager).
	OnToast                   func(title, description, kind string)
	OnRunFinishedNotify       func(botID, botName, preview string)
	OnScheduleTriggeredNotify func(ev protocol.ScheduleTriggeredEventData)
	OnUnreadChanged           func(totalUnread int64)
	OnBotDeleted              func(botID string)
	OnLocaleChanged           func(resolvedLang string)
	HasOpenWindowForBot       func(botID string) bool
	OnVanishGuarded           func(botID string, preservedIDs []string)

	// --- Reactive Signals ---
	ServerURL           *ui.Signal[string]
	GlobalShortcut      *ui.Signal[string]
	QuickChatShortcut   *ui.Signal[string]
	AutoUpdate          *ui.Signal[bool]
	Appearance          *ui.Signal[string]
	UILanguagePref      *ui.Signal[string]
	ResolvedLang        *ui.Signal[string]
	SidebarWidth        *ui.Signal[float32]
	SidebarCompact      *ui.Signal[bool]
	InspectorWidth      *ui.Signal[float32]
	CollapsedSectionIDs *ui.Signal[map[string]bool]
	QuietHoursEnabled   *ui.Signal[bool]
	QuietHoursStart     *ui.Signal[int]
	QuietHoursEnd       *ui.Signal[int]

	Gate        *ui.Signal[AuthGate]
	CurrentUser *ui.Signal[*protocol.UserDTO]
	UserAvatar  *ui.Signal[UserAvatarSnapshot]
	AuthError   *ui.Signal[string]
	AuthInfo    *ui.Signal[string]
	OfflineMode *ui.Signal[bool]

	Bots                      *ui.Signal[[]protocol.BotDTO]
	BotSections               *ui.Signal[[]protocol.BotSectionDTO]
	Models                    *ui.Signal[[]protocol.ModelDTO]
	ActiveModelSupportsVision *ui.Signal[bool]
	AttachmentThumbVersion    *ui.Signal[uint64]
	ConnectorIconVersion      *ui.Signal[uint64]
	SelectedBotID             *ui.Signal[string]

	// Active timeline for SelectedBotID
	Messages              *ui.Signal[[]protocol.MessageDTO]
	HasMoreBefore         *ui.Signal[bool]
	HasMoreAfter          *ui.Signal[bool]
	HighlightedSeq        *ui.Signal[int64]
	HighlightedApprovalID *ui.Signal[string]
	QuoteTarget           *ui.Signal[*protocol.MessageDTO]
	ComposerText          *ui.Signal[string]
	RetryableMsgIDs       *ui.Signal[map[string]bool]                 // userMsgIDs eligible for Retry (failed or 0-char stopped)
	RateLimitFailures     *ui.Signal[map[string]RateLimitFailureInfo] // userMsgID -> rate-limit metadata for auto-resume pill
	TurnFailures          *ui.Signal[map[string]TurnFailureInfo]      // userMsgID -> V2.11 group-level error/stopped bar metadata (>=1 bubbles preserved)
	StreamingBotIDs       *ui.Signal[map[string]bool]                 // botIDs currently generating (drives sidebar Spinner & composer Stop)
	BotWaitingUserIDs     *ui.Signal[map[string]bool]                 // V2.17: botIDs with pending approval/question cards (drives 3D WaitingUser mood)
	BotFeedback           *ui.Signal[map[string]BotFeedbackPulse]     // V2.17: transient 850ms/1000ms post-turn feedback pulses per botID
	ActiveRunVersion      *ui.Signal[int]                             // bumped when activeRuns map changes so chat re-reads current bot's stream

	GlobalMemory   *MemoryPanelState
	BotMemory      *MemoryPanelState
	MemoryConflict *ui.Signal[*MemoryConflictDraft]

	// Schedules & Scheduled Sends (V2.3 / V2.5-A)
	Schedules            *ui.Signal[protocol.ListSchedulesResponse]
	ScheduleMeta         *ui.Signal[map[string]ScheduleV25Meta]
	BotScheduledSends    *ui.Signal[map[string]ScheduledSendDTO]
	ScheduledSendBusyIDs *ui.Signal[map[string]bool]
	MemoryRestoreBusyIDs *ui.Signal[map[string]bool]
	MemoryRevertBusyIDs  *ui.Signal[map[string]bool]
	SchedulesLoading     *ui.Signal[bool]
	SchedulesError       *ui.Signal[string]

	// Usage, Connections & Admin
	ConnectionsOverview    *ui.Signal[*protocol.ConnectionsOverviewResponse]
	ApprovalBusyIDs        *ui.Signal[map[string]bool]
	ApprovalStopBusyIDs    *ui.Signal[map[string]bool]
	ApprovalProgress       *ui.Signal[map[string]protocol.ApprovalProgressEventData]
	QuestionBusyIDs        *ui.Signal[map[string]bool]
	LocalTools             *ui.Signal[LocalToolsConfig]
	ClientToolsConnected   *ui.Signal[bool]
	MyUsage                *ui.Signal[*protocol.UserUsageResponse]
	AdminUsers             *ui.Signal[[]protocol.UserDTO]
	AdminModels            *ui.Signal[[]protocol.AdminModelDTO]
	AdminEmbeddingConfig   *ui.Signal[*AdminEmbeddingConfigDTO]
	AdminDecisionConfig    *ui.Signal[*protocol.DecisionConfigDTO]
	AdminWebSearchConfig   *ui.Signal[*protocol.WebSearchConfigDTO]
	AdminSettings          *ui.Signal[*protocol.SystemSettingsDTO]
	AdminSystemPrompt      *ui.Signal[*protocol.AdminSystemPromptDTO]
	AdminMemorySleep       *ui.Signal[*SystemSettingsV25Meta]
	AdminUsage             *ui.Signal[*protocol.AdminUsageResponse]
	AdminOAuthApps         *ui.Signal[[]protocol.AdminOAuthConnectorAppDTO]
	AdminOAuthCallbackURL  *ui.Signal[string]
	AdminMCPServers        *ui.Signal[[]protocol.MCPServerDTO]
	AdminPersonalMCPPolicy *ui.Signal[*protocol.PersonalMCPPolicyDTO]
}

func NewAppState(localStore *LocalStore, client *Client, secrets SecretStore) *AppState {
	prefs := LocalPrefs{
		ServerURL:         ResolveServerURL("", os.Getenv(ServerURLEnvVar)),
		GlobalShortcut:    "CommandOrControl+Shift+F",
		QuickChatShortcut: quickchat.DefaultShortcutForPlatform(""),
		AutoUpdate:        true,
		Appearance:        "auto",
		UILanguage:        UILanguageSystem,
		SidebarWidth:      DefaultSidebarWidth,
		SidebarCompact:    false,
		InspectorWidth:    DefaultInspectorWidth,
		QuietHoursEnabled: false,
		QuietHoursStart:   DefaultQuietHoursStart,
		QuietHoursEnd:     DefaultQuietHoursEnd,
	}
	if localStore != nil {
		if loaded, err := localStore.LoadPrefs(); err == nil {
			prefs = loaded
			prefs.ServerURL = ResolveServerURL("", os.Getenv(ServerURLEnvVar))
		}
	}
	prefs.SidebarWidth = ClampSidebarWidth(prefs.SidebarWidth)
	prefs.InspectorWidth = ClampInspectorWidth(prefs.InspectorWidth)
	collapsedMap := make(map[string]bool, len(prefs.CollapsedSectionIDs))
	for _, id := range prefs.CollapsedSectionIDs {
		if strings.TrimSpace(id) != "" {
			collapsedMap[id] = true
		}
	}
	if client == nil {
		client = NewClient(prefs.ServerURL, prefs.DeviceID, secrets, nil)
	} else if base := strings.TrimSpace(client.BaseURL()); base != "" {
		prefs.ServerURL = base
	}
	clientInstanceID := ""
	if localStore != nil {
		if id, err := localStore.GetOrCreateClientInstanceID(); err == nil && strings.TrimSpace(id) != "" {
			clientInstanceID = strings.TrimSpace(id)
		}
	}
	if clientInstanceID == "" {
		clientInstanceID = "inst_" + uuid.NewString()
	}
	client.SetClientInstanceID(clientInstanceID)
	defaultLocalTools := DefaultLocalToolsConfig()

	prefs.UILanguage = NormalizeUILanguagePref(prefs.UILanguage)
	resolvedLang := ResolveUILanguage(prefs.UILanguage, DetectOSLocale())
	SetActiveLang(resolvedLang)

	bgCtx, bgCancel := context.WithCancel(context.Background())
	sessionCtx, sessionCancel := context.WithCancel(bgCtx)
	st := &AppState{
		Store:                     localStore,
		Client:                    client,
		Secrets:                   secrets,
		activeRuns:                make(map[string]*ActiveRunStream),
		botStates:                 make(map[string]*BotChatState),
		botUpdateSeq:              make(map[string]uint64),
		botLoadSeq:                make(map[string]uint64),
		botMutQueue:               &botMutationQueue{},
		deletedBots:               make(map[string]bool),
		deletedSections:           make(map[string]bool),
		cachedBotMessages:         make(map[string][]protocol.MessageDTO),
		ledger:                    NewMessageLedger(),
		thumbBytes:                make(map[string][]byte),
		thumbETags:                make(map[string]string),
		thumbBotIDs:               make(map[string]string),
		thumbInFlight:             make(map[string]bool),
		draftAttachments:          make(map[string][]DraftAttachment),
		draftGen:                  make(map[string]uint64),
		cachedBotConnectors:       make(map[string][]protocol.BotConnectorItemDTO),
		cachedBotMCPServers:       make(map[string]protocol.BotMCPServersResponse),
		botMCPLoadInFlight:        make(map[string]int),
		botMCPLoadSeq:             make(map[string]uint64),
		botMCPLoadAppliedSeq:      make(map[string]uint64),
		connIconBytes:             make(map[string][]byte),
		connIconURLs:              make(map[string]string),
		connIconETags:             make(map[string]string),
		connIconInFlight:          make(map[string]uint64),
		approvalInFlight:          make(map[string]bool),
		approvalStopInFlight:      make(map[string]bool),
		approvalTerminal:          make(map[string]bool),
		approvalProgress:          make(map[string]protocol.ApprovalProgressEventData),
		questionInFlight:          make(map[string]bool),
		waitingUserBots:           make(map[string]bool),
		botFeedbackPulses:         make(map[string]BotFeedbackPulse),
		cachedScheduleMeta:        make(map[string]ScheduleV25Meta),
		cachedScheduledSends:      make(map[string]ScheduledSendDTO),
		cachedRateLimitFails:      make(map[string]RateLimitFailureInfo),
		cachedTurnFailures:        make(map[string]TurnFailureInfo),
		scheduledSendInFlight:     make(map[string]bool),
		memoryRestoreInFlight:     make(map[string]bool),
		memoryRevertInFlight:      make(map[string]bool),
		clientInstanceID:          clientInstanceID,
		cachedLocalTools:          defaultLocalTools.Clone(),
		bgCtx:                     bgCtx,
		bgCancel:                  bgCancel,
		sessionCtx:                sessionCtx,
		sessionCancel:             sessionCancel,
		cachedGate:                GateLogin,
		prefs:                     prefs,
		resolvedLang:              resolvedLang,
		ServerURL:                 ui.NewSignal(prefs.ServerURL),
		GlobalShortcut:            ui.NewSignal(prefs.GlobalShortcut),
		QuickChatShortcut:         ui.NewSignal(prefs.QuickChatShortcut),
		AutoUpdate:                ui.NewSignal(prefs.AutoUpdate),
		Appearance:                ui.NewSignal(normalizeAppearance(prefs.Appearance)),
		UILanguagePref:            ui.NewSignal(prefs.UILanguage),
		ResolvedLang:              ui.NewSignal(resolvedLang),
		SidebarWidth:              ui.NewSignal(prefs.SidebarWidth),
		SidebarCompact:            ui.NewSignal(prefs.SidebarCompact),
		InspectorWidth:            ui.NewSignal(prefs.InspectorWidth),
		CollapsedSectionIDs:       ui.NewSignalFunc(collapsedMap, nil),
		QuietHoursEnabled:         ui.NewSignal(prefs.QuietHoursEnabled),
		QuietHoursStart:           ui.NewSignal(NormalizeQuietHour(prefs.QuietHoursStart, DefaultQuietHoursStart)),
		QuietHoursEnd:             ui.NewSignal(NormalizeQuietHour(prefs.QuietHoursEnd, DefaultQuietHoursEnd)),
		Gate:                      ui.NewSignal(GateLogin),
		CurrentUser:               ui.NewSignal[*protocol.UserDTO](nil),
		UserAvatar:                ui.NewSignalFunc(UserAvatarSnapshot{}, userAvatarSnapshotEqual),
		AuthError:                 ui.NewSignal(""),
		AuthInfo:                  ui.NewSignal(""),
		OfflineMode:               ui.NewSignal(false),
		Bots:                      ui.NewSignalFunc([]protocol.BotDTO(nil), nil),
		BotSections:               ui.NewSignalFunc([]protocol.BotSectionDTO(nil), nil),
		Models:                    ui.NewSignalFunc([]protocol.ModelDTO(nil), nil),
		ActiveModelSupportsVision: ui.NewSignal(false),
		AttachmentThumbVersion:    ui.NewSignal[uint64](0),
		ConnectorIconVersion:      ui.NewSignal[uint64](0),
		SelectedBotID:             ui.NewSignal(""),
		Messages:                  ui.NewSignalFunc([]protocol.MessageDTO(nil), nil),
		HasMoreBefore:             ui.NewSignal(false),
		HasMoreAfter:              ui.NewSignal(false),
		HighlightedSeq:            ui.NewSignal[int64](0),
		HighlightedApprovalID:     ui.NewSignal(""),
		QuoteTarget:               ui.NewSignal[*protocol.MessageDTO](nil),
		ComposerText:              ui.NewSignal(""),
		RetryableMsgIDs:           ui.NewSignalFunc(map[string]bool{}, nil),
		RateLimitFailures:         ui.NewSignalFunc(map[string]RateLimitFailureInfo{}, nil),
		TurnFailures:              ui.NewSignalFunc(map[string]TurnFailureInfo{}, nil),
		StreamingBotIDs:           ui.NewSignalFunc(map[string]bool{}, nil),
		BotWaitingUserIDs:         ui.NewSignalFunc(map[string]bool{}, nil),
		BotFeedback:               ui.NewSignalFunc(map[string]BotFeedbackPulse{}, nil),
		ActiveRunVersion:          ui.NewSignal(0),
		GlobalMemory:              newMemoryPanelState(),
		BotMemory:                 newMemoryPanelState(),
		MemoryConflict:            ui.NewSignal[*MemoryConflictDraft](nil),
		Schedules:                 ui.NewSignalFunc(protocol.ListSchedulesResponse{}, nil),
		ScheduleMeta:              ui.NewSignalFunc(map[string]ScheduleV25Meta{}, nil),
		BotScheduledSends:         ui.NewSignalFunc(map[string]ScheduledSendDTO{}, nil),
		ScheduledSendBusyIDs:      ui.NewSignalFunc(map[string]bool{}, nil),
		MemoryRestoreBusyIDs:      ui.NewSignalFunc(map[string]bool{}, nil),
		MemoryRevertBusyIDs:       ui.NewSignalFunc(map[string]bool{}, nil),
		SchedulesLoading:          ui.NewSignal(false),
		SchedulesError:            ui.NewSignal(""),
		ConnectionsOverview:       ui.NewSignal[*protocol.ConnectionsOverviewResponse](nil),
		ApprovalBusyIDs:           ui.NewSignalFunc(map[string]bool{}, nil),
		ApprovalStopBusyIDs:       ui.NewSignalFunc(map[string]bool{}, nil),
		ApprovalProgress:          ui.NewSignalFunc(map[string]protocol.ApprovalProgressEventData{}, nil),
		QuestionBusyIDs:           ui.NewSignalFunc(map[string]bool{}, nil),
		LocalTools:                ui.NewSignalFunc(defaultLocalTools.Clone(), nil),
		ClientToolsConnected:      ui.NewSignal(false),
		MyUsage:                   ui.NewSignal[*protocol.UserUsageResponse](nil),
		AdminUsers:                ui.NewSignalFunc([]protocol.UserDTO(nil), nil),
		AdminModels:               ui.NewSignalFunc([]protocol.AdminModelDTO(nil), nil),
		AdminEmbeddingConfig:      ui.NewSignal[*AdminEmbeddingConfigDTO](nil),
		AdminDecisionConfig:       ui.NewSignal[*protocol.DecisionConfigDTO](nil),
		AdminWebSearchConfig:      ui.NewSignal[*protocol.WebSearchConfigDTO](nil),
		AdminSettings:             ui.NewSignal[*protocol.SystemSettingsDTO](nil),
		AdminSystemPrompt:         ui.NewSignal[*protocol.AdminSystemPromptDTO](nil),
		AdminMemorySleep:          ui.NewSignal[*SystemSettingsV25Meta](nil),
		AdminUsage:                ui.NewSignal[*protocol.AdminUsageResponse](nil),
		AdminOAuthApps:            ui.NewSignalFunc([]protocol.AdminOAuthConnectorAppDTO(nil), nil),
		AdminOAuthCallbackURL:     ui.NewSignal(""),
		AdminMCPServers:           ui.NewSignalFunc([]protocol.MCPServerDTO(nil), nil),
		AdminPersonalMCPPolicy:    ui.NewSignal[*protocol.PersonalMCPPolicyDTO](nil),
	}

	st.dispatchFn = func(fn func()) {
		fallbackUIMu.Lock()
		defer fallbackUIMu.Unlock()
		fn()
	}
	client.SetOnAuthRevoked(func(code protocol.ErrorCode, message string) {
		st.HandleAccountRevoked(code, message)
	})
	client.SetAcceptLanguageProvider(func() string {
		return AcceptLanguageHeader(ActiveLang())
	})
	client.SetAcceptLanguage(AcceptLanguageHeader(resolvedLang))
	st.ledger.SetOnVanishGuarded(func(botID string, preservedIDs []string) {
		if st.OnVanishGuarded != nil {
			st.OnVanishGuarded(botID, preservedIDs)
		}
	})
	return st
}

// Ledger returns the desktop MessageLedger enforcing monotonic timeline updates and VanishGuard.
func (s *AppState) Ledger() *MessageLedger {
	return s.ledger
}

// fallbackUIMu serializes headless/test Signal mutations across all AppState instances in the
// same process because mygo/internal/reactive maintains process-global reactive state intended
// for the single UI main thread.
var fallbackUIMu sync.Mutex

// SetDispatch configures the UI-thread dispatcher (mygo.RunOnMain in production, mutex-serialized in tests).
func (s *AppState) SetDispatch(fn func(func())) {
	s.mu.Lock()
	if fn != nil {
		s.dispatchFn = fn
	} else {
		s.dispatchFn = func(f func()) {
			fallbackUIMu.Lock()
			defer fallbackUIMu.Unlock()
			f()
		}
	}
	s.mu.Unlock()
}

// RunOnUI executes fn on the configured UI thread/dispatcher.
func (s *AppState) RunOnUI(fn func()) {
	s.dispatch(fn)
}

// Shutdown cancels all active streams, realtime SSE loops, WS channels, and background refreshes.
func (s *AppState) Shutdown() {
	s.StopRealtimeLoop()
	s.stopClientToolsWSSilent()
	s.cancelAllRuns()
	s.mu.Lock()
	if s.sessionCancel != nil {
		s.sessionCancel()
	}
	if s.bgCancel != nil {
		s.bgCancel()
	}
	s.mu.Unlock()
}

func (s *AppState) dispatch(fn func()) {
	s.mu.RLock()
	d := s.dispatchFn
	s.mu.RUnlock()
	d(fn)
}

func (s *AppState) toast(title, desc, kind string) {
	if s.OnToast != nil {
		s.dispatch(func() { s.OnToast(title, desc, kind) })
	}
}

func (s *AppState) setCachedUserID(id string) {
	s.mu.Lock()
	s.cachedUserID = id
	s.mu.Unlock()
}

// SetCurrentUser updates both the thread-safe user ID mirror and CurrentUser signal.
func (s *AppState) SetCurrentUser(u *protocol.UserDTO) {
	uid := ""
	if u != nil {
		uid = u.ID
	}
	s.setCachedUserID(uid)
	var cp *protocol.UserDTO
	if u != nil {
		v := *u
		cp = &v
	}
	s.dispatch(func() { s.CurrentUser.Set(cp) })
}

// SetGate updates both the thread-safe gate mirror and Gate signal.
func (s *AppState) SetGate(g AuthGate) {
	s.setCachedGate(g)
	s.dispatch(func() { s.Gate.Set(g) })
}

// SetOfflineMode updates both the thread-safe offline mirror and OfflineMode signal.
func (s *AppState) SetOfflineMode(v bool) {
	s.setCachedOffline(v)
	s.dispatch(func() { s.OfflineMode.Set(v) })
}

// SetSelectedBotID updates both the thread-safe selected bot mirror and SelectedBotID signal.
func (s *AppState) SetSelectedBotID(id string) {
	s.setCachedSelectedBotID(id)
	s.dispatch(func() { s.SelectedBotID.Set(id) })
}

// SetBots updates both the thread-safe bots mirror and Bots signal.
func (s *AppState) SetBots(list []protocol.BotDTO) {
	norm := make([]protocol.BotDTO, len(list))
	for i, b := range list {
		norm[i] = normalizeBotDTO(b)
	}
	s.setCachedBots(norm)
	s.dispatch(func() { s.Bots.Set(norm) })
}

// SetBotSections updates both the thread-safe sections mirror and BotSections signal.
func (s *AppState) SetBotSections(list []protocol.BotSectionDTO) {
	cp := append([]protocol.BotSectionDTO(nil), list...)
	sortBotSections(cp)
	s.setCachedBotSections(cp)
	s.dispatch(func() { s.BotSections.Set(cp) })
}

// SetMemoryConflict updates both the thread-safe conflict mirror and MemoryConflict signal.
func (s *AppState) SetMemoryConflict(draft *MemoryConflictDraft) {
	s.setCachedConflict(draft)
	var cp *MemoryConflictDraft
	if draft != nil {
		v := *draft
		cp = &v
	}
	s.dispatch(func() { s.MemoryConflict.Set(cp) })
}

// ClearMemoryConflictForWindow clears any pending MemoryConflict belonging to windowID
// without affecting conflicts originated by other windows.
func (s *AppState) ClearMemoryConflictForWindow(windowID string) {
	s.mu.Lock()
	matched := s.cachedConflict != nil && s.cachedConflict.SourceWindowID == windowID
	if matched {
		s.cachedConflict = nil
	}
	s.mu.Unlock()
	s.dispatch(func() {
		if cur := s.MemoryConflict.Peek(); cur != nil && cur.SourceWindowID == windowID {
			s.MemoryConflict.Set(nil)
		}
	})
}

func (s *AppState) currentUserID() string {
	s.mu.RLock()
	id := s.cachedUserID
	s.mu.RUnlock()
	return id
}

func (s *AppState) setCachedGate(g AuthGate) {
	s.mu.Lock()
	s.cachedGate = g
	s.mu.Unlock()
}

func (s *AppState) cachedGateState() AuthGate {
	s.mu.RLock()
	g := s.cachedGate
	s.mu.RUnlock()
	return g
}

func (s *AppState) setCachedOffline(v bool) {
	s.mu.Lock()
	s.cachedOfflineMode = v
	s.mu.Unlock()
}

func (s *AppState) isOffline() bool {
	s.mu.RLock()
	v := s.cachedOfflineMode
	s.mu.RUnlock()
	return v
}

func (s *AppState) selectedBotID() string {
	s.mu.RLock()
	id := s.cachedSelectedBotID
	s.mu.RUnlock()
	return id
}

// CurrentSelectedBotID returns the thread-safe cached selected bot ID (safe to call from any goroutine).
func (s *AppState) CurrentSelectedBotID() string {
	return s.selectedBotID()
}

func (s *AppState) setCachedSelectedBotID(id string) {
	s.mu.Lock()
	s.cachedSelectedBotID = id
	s.mu.Unlock()
}

func (s *AppState) setCachedBots(list []protocol.BotDTO) {
	cp := append([]protocol.BotDTO(nil), list...)
	s.mu.Lock()
	s.cachedBots = cp
	s.botsCacheSynced = true
	s.mu.Unlock()
}

func (s *AppState) setCachedBotSections(list []protocol.BotSectionDTO) {
	cp := append([]protocol.BotSectionDTO(nil), list...)
	sortBotSections(cp)
	s.mu.Lock()
	s.cachedBotSections = cp
	s.mu.Unlock()
}

func (s *AppState) upsertCachedBotSection(sec protocol.BotSectionDTO) {
	s.mu.Lock()
	list := append([]protocol.BotSectionDTO(nil), s.cachedBotSections...)
	found := false
	for i := range list {
		if list[i].ID == sec.ID {
			list[i] = sec
			found = true
			break
		}
	}
	if !found {
		list = append(list, sec)
	}
	sortBotSections(list)
	s.cachedBotSections = list
	s.mu.Unlock()
}

func (s *AppState) removeCachedBotSection(sectionID string) {
	s.mu.Lock()
	nextSecs := make([]protocol.BotSectionDTO, 0, len(s.cachedBotSections))
	for _, sec := range s.cachedBotSections {
		if sec.ID != sectionID {
			nextSecs = append(nextSecs, sec)
		}
	}
	s.cachedBotSections = nextSecs

	if len(s.cachedBots) > 0 {
		nextBots := append([]protocol.BotDTO(nil), s.cachedBots...)
		changed := false
		for i := range nextBots {
			if nextBots[i].SectionID != nil && *nextBots[i].SectionID == sectionID {
				nextBots[i].SectionID = nil
				changed = true
			}
		}
		if changed {
			sortBots(nextBots)
			s.cachedBots = nextBots
		}
	}
	s.mu.Unlock()
}

func (s *AppState) upsertCachedBot(b protocol.BotDTO) {
	b = normalizeBotDTO(b)
	s.mu.Lock()
	list := append([]protocol.BotDTO(nil), s.cachedBots...)
	found := false
	for i := range list {
		if list[i].ID == b.ID {
			list[i] = b
			found = true
			break
		}
	}
	if !found {
		list = append(list, b)
	}
	sortBots(list)
	s.cachedBots = list
	s.botsCacheSynced = true
	s.mu.Unlock()
}

func (s *AppState) deleteCachedBot(botID string) (nextID string, wasSelected bool) {
	s.mu.Lock()
	filtered := make([]protocol.BotDTO, 0, len(s.cachedBots))
	for _, b := range s.cachedBots {
		if b.ID != botID {
			filtered = append(filtered, b)
		}
	}
	s.cachedBots = filtered
	delete(s.cachedBotMessages, botID)
	if s.cachedSelectedBotID == botID {
		wasSelected = true
		if len(filtered) > 0 {
			nextID = filtered[0].ID
			s.cachedSelectedBotID = nextID
		} else {
			s.cachedSelectedBotID = ""
			s.cachedMessagesBotID = ""
			s.cachedMessages = nil
		}
	}
	s.mu.Unlock()
	return nextID, wasSelected
}

func (s *AppState) setCachedMessages(botID string, msgs []protocol.MessageDTO) {
	cp := append([]protocol.MessageDTO(nil), msgs...)
	if s.ledger != nil && botID != "" {
		cp = s.ledger.SetHydratedCache(botID, cp)
	}
	s.mu.Lock()
	s.cachedMessagesBotID = botID
	s.cachedMessages = cp
	if s.cachedBotMessages == nil {
		s.cachedBotMessages = make(map[string][]protocol.MessageDTO)
	}
	s.cachedBotMessages[botID] = append([]protocol.MessageDTO(nil), cp...)
	s.mu.Unlock()
	if botID != "" {
		s.SyncBotWaitingUserFromMessages(botID, cp)
	}
}

func (s *AppState) setCachedBotMessages(botID string, msgs []protocol.MessageDTO) {
	if botID == "" {
		return
	}
	cp := append([]protocol.MessageDTO(nil), msgs...)
	if s.ledger != nil {
		s.ledger.ReplaceSnapshot(botID, cp)
	}
	s.mu.Lock()
	if s.cachedBotMessages == nil {
		s.cachedBotMessages = make(map[string][]protocol.MessageDTO)
	}
	s.cachedBotMessages[botID] = cp
	s.mu.Unlock()
	s.SyncBotWaitingUserFromMessages(botID, cp)
}

func (s *AppState) mergeCachedBotMessages(botID string, incoming []protocol.MessageDTO) {
	if botID == "" {
		return
	}
	var next []protocol.MessageDTO
	if s.ledger != nil {
		next = s.ledger.ApplyLiveWrite(botID, incoming...)
	}
	s.mu.Lock()
	if s.cachedBotMessages == nil {
		s.cachedBotMessages = make(map[string][]protocol.MessageDTO)
	}
	if len(next) > 0 {
		s.cachedBotMessages[botID] = next
	} else {
		s.cachedBotMessages[botID] = mergeMessagesBySeq(s.cachedBotMessages[botID], incoming)
	}
	merged := s.cachedBotMessages[botID]
	s.mu.Unlock()
	s.SyncBotWaitingUserFromMessages(botID, merged)
}

func (s *AppState) setCachedMessagesIfSelected(botID string, msgs []protocol.MessageDTO) {
	cp := append([]protocol.MessageDTO(nil), msgs...)
	s.mu.Lock()
	if s.cachedSelectedBotID == botID {
		s.cachedMessagesBotID = botID
		s.cachedMessages = cp
	}
	s.mu.Unlock()
}

func (s *AppState) mergeCachedMessagesIfSelected(botID string, incoming []protocol.MessageDTO) {
	s.mu.Lock()
	if s.cachedSelectedBotID == botID {
		if s.cachedMessagesBotID != botID {
			s.cachedMessagesBotID = botID
			s.cachedMessages = nil
		}
		s.cachedMessages = mergeMessagesBySeq(s.cachedMessages, incoming)
	}
	s.mu.Unlock()
}

func (s *AppState) removeCachedMessage(botID, msgID string) {
	if msgID == "" {
		return
	}
	if s.ledger != nil {
		s.ledger.MarkTombstone(botID, msgID)
	}
	s.mu.Lock()
	if botID == "" || s.cachedMessagesBotID == botID {
		s.cachedMessages = removeMessageByID(s.cachedMessages, msgID)
	}
	if botID == "" {
		for k, list := range s.cachedBotMessages {
			s.cachedBotMessages[k] = removeMessageByID(list, msgID)
		}
	} else if list, ok := s.cachedBotMessages[botID]; ok {
		s.cachedBotMessages[botID] = removeMessageByID(list, msgID)
	}
	s.mu.Unlock()
}

func (s *AppState) oldestCachedMessageSeq(botID string) (int64, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if list := s.cachedBotMessages[botID]; len(list) > 0 {
		return list[0].Seq, true
	}
	if s.cachedMessagesBotID == botID && len(s.cachedMessages) > 0 {
		return s.cachedMessages[0].Seq, true
	}
	return 0, false
}

func (s *AppState) setCachedConflict(draft *MemoryConflictDraft) {
	s.mu.Lock()
	if draft == nil {
		s.cachedConflict = nil
	} else {
		cp := *draft
		s.cachedConflict = &cp
	}
	s.mu.Unlock()
}

func (s *AppState) getCachedConflict() *MemoryConflictDraft {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cachedConflict == nil {
		return nil
	}
	cp := *s.cachedConflict
	return &cp
}

func (s *AppState) SelectedBot() *protocol.BotDTO {
	id := s.SelectedBotID.Get()
	if id == "" {
		return nil
	}
	for _, b := range s.Bots.Peek() {
		if b.ID == id {
			cp := b
			return &cp
		}
	}
	// If SelectedBotID was set before Bots finished loading, subscribe until Bots populates.
	for _, b := range s.Bots.Get() {
		if b.ID == id {
			cp := b
			return &cp
		}
	}
	return nil
}

// BotByID reads a BotDTO snapshot from the mutex-protected bot cache without subscribing to UI signals.
// Only if the mutex-protected cache has never been populated (e.g. headless unit tests writing
// Bots.Set directly without SetBots/Bootstrap) does it fall back to Bots.Peek().
func (s *AppState) BotByID(id string) *protocol.BotDTO {
	if id == "" {
		return nil
	}
	s.mu.RLock()
	synced := s.botsCacheSynced
	for _, b := range s.cachedBots {
		if b.ID == id {
			cp := b
			s.mu.RUnlock()
			return &cp
		}
	}
	s.mu.RUnlock()
	if synced {
		return nil
	}
	for _, b := range s.Bots.Peek() {
		if b.ID == id {
			cp := b
			return &cp
		}
	}
	return nil
}

func (s *AppState) ActiveRunForBot(botID string) *ActiveRunStream {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.activeRuns[botID]
}

// BotState returns (lazily creating & hydrating from local cache if needed) the shared per-bot state.
func (s *AppState) BotState(botID string) *BotChatState {
	if botID == "" {
		return nil
	}
	s.mu.Lock()
	st, ok := s.botStates[botID]
	if ok {
		s.mu.Unlock()
		return st
	}
	st = newBotChatState(botID)
	s.botStates[botID] = st
	s.mu.Unlock()

	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		msgs, _ := s.Store.ListMessages(uid, botID, 100)
		draft, _ := s.Store.LoadDraft(uid, botID)
		mems, _ := s.Store.ListMemories(uid, protocol.MemoryScopeBot, botID)
		bl, _ := s.Store.ListBlocklist(uid, protocol.MemoryScopeBot, botID)
		var quotePtr *protocol.MessageDTO
		if draft.ReplyToMessageID != "" {
			for i := range msgs {
				if msgs[i].ID == draft.ReplyToMessageID {
					cp := msgs[i]
					quotePtr = &cp
					break
				}
			}
		}
		var restoredDrafts []DraftAttachment
		if len(draft.PendingAttachments) > 0 {
			s.mu.Lock()
			if len(s.draftAttachments[botID]) == 0 {
				s.draftAttachments[botID] = draftAttachmentsFromDTOs(botID, draft.PendingAttachments)
			}
			restoredDrafts = cloneDraftAttachments(s.draftAttachments[botID])
			s.mu.Unlock()
		} else {
			restoredDrafts = s.DraftAttachmentsForBot(botID)
		}
		s.dispatch(func() {
			if len(st.Messages.Peek()) == 0 && len(msgs) > 0 {
				st.Messages.Set(msgs)
			}
			if st.ComposerText.Peek() == "" && draft.Content != "" {
				st.ComposerText.Set(draft.Content)
			}
			if len(st.DraftAttachments.Peek()) == 0 && len(restoredDrafts) > 0 {
				st.DraftAttachments.Set(restoredDrafts)
			}
			if st.QuoteTarget.Peek() == nil && quotePtr != nil {
				st.QuoteTarget.Set(quotePtr)
			}
			if len(st.Memory.Memories.Peek()) == 0 && len(mems) > 0 {
				st.Memory.Memories.Set(mems)
			}
			if len(st.Memory.Blocklist.Peek()) == 0 && len(bl) > 0 {
				st.Memory.Blocklist.Set(bl)
			}
		})
	}
	return st
}

func (s *AppState) peekBotState(botID string) *BotChatState {
	if botID == "" {
		return nil
	}
	s.mu.RLock()
	st := s.botStates[botID]
	s.mu.RUnlock()
	return st
}

func (s *AppState) deleteBotState(botID string) {
	if s.ledger != nil {
		s.ledger.ResetBot(botID)
	}
	s.mu.Lock()
	delete(s.botStates, botID)
	s.mu.Unlock()
	s.ClearBotAvatarState(botID)
}

func (s *AppState) isBotViewed(botID string) bool {
	if botID == "" {
		return false
	}
	if s.selectedBotID() == botID {
		return true
	}
	return s.HasOpenWindowForBot != nil && s.HasOpenWindowForBot(botID)
}

func (s *AppState) notifyBotDeleted(botID string) {
	if botID == "" {
		return
	}
	s.deleteBotState(botID)
	s.mu.RLock()
	cb := s.OnBotDeleted
	s.mu.RUnlock()
	if cb != nil {
		s.dispatch(func() { cb(botID) })
	}
}

// SetServerURL overrides the active runtime server endpoint (CLI flag / env / tests)
// without persisting stale URLs into SQLite.
func (s *AppState) SetServerURL(raw string) {
	norm, ok := NormalizeServerURL(raw)
	if !ok {
		return
	}
	s.mu.Lock()
	s.prefs.ServerURL = norm
	s.mu.Unlock()
	s.Client.SetBaseURL(norm)
	s.dispatch(func() {
		s.ServerURL.Set(norm)
	})
}

// UpdateGeneralPrefs updates non-server general preferences (global shortcut & auto-update).
func (s *AppState) UpdateGeneralPrefs(shortcut string, autoUpdate bool) error {
	return s.UpdatePrefs("", shortcut, autoUpdate)
}

// AutoUpdateEnabled returns the single-source SQLite-backed AutoUpdate preference safely from any goroutine.
func (s *AppState) AutoUpdateEnabled() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	on := s.prefs.AutoUpdate
	s.mu.RUnlock()
	return on
}

// SkippedUpdateVersion returns the persisted non-mandatory update version skipped by the user.
func (s *AppState) SkippedUpdateVersion() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	v := s.prefs.SkippedUpdateVersion
	s.mu.RUnlock()
	return v
}

// SetSkippedUpdateVersion persists the skipped update semver in SQLite AppPreferences.
func (s *AppState) SetSkippedUpdateVersion(ver string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.prefs.SkippedUpdateVersion = strings.TrimPrefix(strings.TrimSpace(ver), "v")
	p := s.prefs
	s.mu.Unlock()
	if s.Store != nil {
		return s.Store.SavePrefs(p)
	}
	return nil
}

// LastUpdateCheckAt returns the timestamp of the last successful update check (zero if never).
func (s *AppState) LastUpdateCheckAt() time.Time {
	if s == nil {
		return time.Time{}
	}
	s.mu.RLock()
	ts := s.prefs.LastUpdateCheckAt
	s.mu.RUnlock()
	if ts <= 0 {
		return time.Time{}
	}
	return time.Unix(ts, 0).UTC()
}

// SetLastUpdateCheckAt records the timestamp of the last successful update check in SQLite.
func (s *AppState) SetLastUpdateCheckAt(at time.Time) error {
	if s == nil {
		return nil
	}
	ts := int64(0)
	if !at.IsZero() {
		ts = at.UTC().Unix()
	}
	s.mu.Lock()
	s.prefs.LastUpdateCheckAt = ts
	p := s.prefs
	s.mu.Unlock()
	if s.Store != nil {
		return s.Store.SavePrefs(p)
	}
	return nil
}

func (s *AppState) UpdatePrefs(serverURL, shortcut string, autoUpdate bool) error {
	s.prefsSaveMu.Lock()
	defer s.prefsSaveMu.Unlock()

	s.mu.RLock()
	next := s.prefs
	s.mu.RUnlock()

	normURL, hasURL := NormalizeServerURL(serverURL)
	if hasURL {
		next.ServerURL = normURL
	}
	trimmedShortcut := strings.TrimSpace(shortcut)
	next.GlobalShortcut = trimmedShortcut
	next.AutoUpdate = autoUpdate

	if s.Store != nil {
		if err := s.Store.SavePrefs(next); err != nil {
			return err
		}
	}

	s.mu.Lock()
	if hasURL {
		s.prefs.ServerURL = normURL
	}
	s.prefs.GlobalShortcut = trimmedShortcut
	s.prefs.AutoUpdate = autoUpdate
	p := s.prefs
	s.mu.Unlock()

	s.Client.SetBaseURL(p.ServerURL)
	s.dispatch(func() {
		s.ServerURL.Set(p.ServerURL)
		s.GlobalShortcut.Set(p.GlobalShortcut)
		s.AutoUpdate.Set(p.AutoUpdate)
	})
	return nil
}

// UpdateGlobalShortcut updates and persists the main Fairy window global shortcut atomically.
// An empty string explicitly clears the shortcut without backfilling the platform default.
// If SQLite persistence fails, neither in-memory prefs nor UI signals are mutated.
func (s *AppState) UpdateGlobalShortcut(shortcut string) error {
	trimmed := strings.TrimSpace(shortcut)
	s.prefsSaveMu.Lock()
	defer s.prefsSaveMu.Unlock()

	s.mu.RLock()
	next := s.prefs
	s.mu.RUnlock()
	next.GlobalShortcut = trimmed

	if s.Store != nil {
		if err := s.Store.SavePrefs(next); err != nil {
			return err
		}
	}

	s.mu.Lock()
	s.prefs.GlobalShortcut = trimmed
	s.mu.Unlock()

	s.dispatch(func() {
		s.GlobalShortcut.Set(trimmed)
	})
	return nil
}

// SetAutoUpdate updates and persists the automatic update preference atomically
// without touching or backfilling any configured or cleared shortcuts.
// If SQLite persistence fails, neither in-memory prefs nor UI signals are mutated.
func (s *AppState) SetAutoUpdate(on bool) error {
	s.prefsSaveMu.Lock()
	defer s.prefsSaveMu.Unlock()

	s.mu.RLock()
	next := s.prefs
	s.mu.RUnlock()
	next.AutoUpdate = on

	if s.Store != nil {
		if err := s.Store.SavePrefs(next); err != nil {
			return err
		}
	}

	s.mu.Lock()
	s.prefs.AutoUpdate = on
	s.mu.Unlock()

	s.dispatch(func() {
		s.AutoUpdate.Set(on)
	})
	return nil
}

// UpdateQuickChatShortcut updates and persists the QuickChat global shortcut atomically
// independently from the main Fairy window global shortcut. An empty string explicitly clears
// the shortcut. If SQLite persistence fails, neither in-memory prefs nor UI signals are mutated.
func (s *AppState) UpdateQuickChatShortcut(shortcut string) error {
	trimmed := strings.TrimSpace(shortcut)
	s.prefsSaveMu.Lock()
	defer s.prefsSaveMu.Unlock()

	s.mu.RLock()
	next := s.prefs
	s.mu.RUnlock()
	next.QuickChatShortcut = trimmed

	if s.Store != nil {
		if err := s.Store.SavePrefs(next); err != nil {
			return err
		}
	}

	s.mu.Lock()
	s.prefs.QuickChatShortcut = trimmed
	s.mu.Unlock()

	s.dispatch(func() {
		s.QuickChatShortcut.Set(trimmed)
	})
	return nil
}

// ResolveQuickChatBotID returns rememberedID if it still exists in the user's Bots list,
// otherwise falls back to the default Fairy bot (IsDefault == true), or the first bot.
func (s *AppState) ResolveQuickChatBotID(rememberedID string) string {
	s.mu.RLock()
	synced := s.botsCacheSynced
	bots := append([]protocol.BotDTO(nil), s.cachedBots...)
	s.mu.RUnlock()
	if !synced && len(bots) == 0 {
		bots = s.Bots.Peek()
	}
	if len(bots) == 0 {
		return ""
	}
	if remembered := strings.TrimSpace(rememberedID); remembered != "" {
		for _, b := range bots {
			if b.ID == remembered {
				return b.ID
			}
		}
	}
	for _, b := range bots {
		if b.IsDefault {
			return b.ID
		}
	}
	return bots[0].ID
}

func normalizeAppearance(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "light":
		return "light"
	case "dark":
		return "dark"
	default:
		return "auto"
	}
}

// SetAppearance persists the user's preferred appearance mode ("auto", "light", or "dark").
func (s *AppState) SetAppearance(mode string) error {
	norm := normalizeAppearance(mode)
	s.mu.Lock()
	s.prefs.Appearance = norm
	p := s.prefs
	s.mu.Unlock()

	s.dispatch(func() {
		s.Appearance.Set(norm)
	})
	if s.Store != nil {
		return s.Store.SavePrefs(p)
	}
	return nil
}

// MyGoLocaleOverride returns "" when pref is "system" so MyGo clears any explicit
// locale override and continues delivering OS locale change callbacks; otherwise it
// returns the normalized resolved locale ("zh-Hans" or "en").
func MyGoLocaleOverride(pref, resolved string) string {
	if NormalizeUILanguagePref(pref) == UILanguageSystem {
		return ""
	}
	return NormalizeResolvedLang(resolved)
}

// MyGoLocaleOverride returns the locale argument to pass to mygo.App.SetLocale:
// "" in "system" mode (clearing any override), or "zh-Hans"/"en" for explicit user selection.
func (s *AppState) MyGoLocaleOverride() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	pref := NormalizeUILanguagePref(s.prefs.UILanguage)
	resolved := s.resolvedLang
	s.mu.RUnlock()
	if resolved == "" {
		resolved = ActiveLang()
	}
	return MyGoLocaleOverride(pref, resolved)
}

// SetUILanguage updates and persists the user's preferred UI language ("system", "zh-CN", or "en"),
// resolves the effective locale ("zh-Hans" or "en"), immediately updates Client Accept-Language and
// reactive signals, and notifies OnLocaleChanged for zero-restart 5-surface refresh.
// Note: OnLocaleChanged is always invoked even when resolved == prev so switching from an explicit
// locale back to "system" still clears the MyGo locale override via SetLocale("").
func (s *AppState) SetUILanguage(pref string) error {
	norm := NormalizeUILanguagePref(pref)
	resolved := ResolveUILanguage(norm, DetectOSLocale())
	s.mu.Lock()
	s.prefs.UILanguage = norm
	s.resolvedLang = resolved
	p := s.prefs
	cb := s.OnLocaleChanged
	s.mu.Unlock()

	SetActiveLang(resolved)
	if s.Client != nil {
		s.Client.SetAcceptLanguage(AcceptLanguageHeader(resolved))
	}
	s.dispatch(func() {
		if s.UILanguagePref != nil {
			s.UILanguagePref.Set(norm)
		}
		if s.ResolvedLang != nil {
			s.ResolvedLang.Set(resolved)
		}
	})
	var saveErr error
	if s.Store != nil {
		saveErr = s.Store.SavePrefs(p)
	}
	if cb != nil {
		cb(resolved)
	}
	return saveErr
}

// SyncSystemLocale re-evaluates ResolvedLang when UILanguagePref is "system"
// (for example when mygo reports an OS locale change).
func (s *AppState) SyncSystemLocale(osLocale string) string {
	if strings.TrimSpace(osLocale) == "" {
		osLocale = DetectOSLocale()
	}
	s.mu.Lock()
	pref := NormalizeUILanguagePref(s.prefs.UILanguage)
	prev := s.resolvedLang
	resolved := ResolveUILanguage(pref, osLocale)
	s.resolvedLang = resolved
	cb := s.OnLocaleChanged
	s.mu.Unlock()

	SetActiveLang(resolved)
	if s.Client != nil {
		s.Client.SetAcceptLanguage(AcceptLanguageHeader(resolved))
	}
	if prev != resolved {
		s.dispatch(func() {
			if s.ResolvedLang != nil {
				s.ResolvedLang.Set(resolved)
			}
		})
		if cb != nil {
			cb(resolved)
		}
	}
	return resolved
}

// QuietHoursPrefs returns the thread-safe local quiet hours configuration.
func (s *AppState) QuietHoursPrefs() (enabled bool, startHour int, endHour int) {
	if s == nil {
		return false, DefaultQuietHoursStart, DefaultQuietHoursEnd
	}
	s.mu.RLock()
	enabled = s.prefs.QuietHoursEnabled
	startHour = NormalizeQuietHour(s.prefs.QuietHoursStart, DefaultQuietHoursStart)
	endHour = NormalizeQuietHour(s.prefs.QuietHoursEnd, DefaultQuietHoursEnd)
	s.mu.RUnlock()
	return enabled, startHour, endHour
}

// IsWithinQuietHours checks whether local time now falls inside the user's local quiet hours window.
func (s *AppState) IsWithinQuietHours(now time.Time) bool {
	enabled, startHour, endHour := s.QuietHoursPrefs()
	return IsWithinQuietHours(now, enabled, startHour, endHour)
}

// SetQuietHours updates and persists the local quiet hours toggle and [startHour:00, endHour:00) range in SQLite.
func (s *AppState) SetQuietHours(enabled bool, startHour, endHour int) error {
	start := NormalizeQuietHour(startHour, DefaultQuietHoursStart)
	end := NormalizeQuietHour(endHour, DefaultQuietHoursEnd)
	s.mu.Lock()
	s.prefs.QuietHoursEnabled = enabled
	s.prefs.QuietHoursStart = start
	s.prefs.QuietHoursEnd = end
	p := s.prefs
	s.mu.Unlock()

	s.dispatch(func() {
		s.QuietHoursEnabled.Set(enabled)
		s.QuietHoursStart.Set(start)
		s.QuietHoursEnd.Set(end)
	})
	if s.Store != nil {
		return s.Store.SavePrefs(p)
	}
	return nil
}

// SetSidebarWidth clamps and persists the left sidebar expanded width in [180, 340].
func (s *AppState) SetSidebarWidth(w float32) error {
	clamped := ClampSidebarWidth(w)
	s.mu.Lock()
	s.prefs.SidebarWidth = clamped
	p := s.prefs
	s.mu.Unlock()

	s.dispatch(func() {
		s.SidebarWidth.Set(clamped)
	})
	if s.Store != nil {
		return s.Store.SavePrefs(p)
	}
	return nil
}

// SetSidebarCompact persists whether the left sidebar is in 88px icon-only rail mode.
func (s *AppState) SetSidebarCompact(compact bool) error {
	s.mu.Lock()
	s.prefs.SidebarCompact = compact
	p := s.prefs
	s.mu.Unlock()

	s.dispatch(func() {
		s.SidebarCompact.Set(compact)
	})
	if s.Store != nil {
		return s.Store.SavePrefs(p)
	}
	return nil
}

// SetSidebarState atomically updates and persists both expanded width and compact rail mode.
func (s *AppState) SetSidebarState(w float32, compact bool) error {
	clamped := ClampSidebarWidth(w)
	s.mu.Lock()
	s.prefs.SidebarWidth = clamped
	s.prefs.SidebarCompact = compact
	p := s.prefs
	s.mu.Unlock()

	s.dispatch(func() {
		s.SidebarWidth.Set(clamped)
		s.SidebarCompact.Set(compact)
	})
	if s.Store != nil {
		return s.Store.SavePrefs(p)
	}
	return nil
}

// ToggleSidebarCompact flips and persists the compact icon-only rail mode of the left sidebar.
func (s *AppState) ToggleSidebarCompact() error {
	s.mu.Lock()
	next := !s.prefs.SidebarCompact
	s.prefs.SidebarCompact = next
	p := s.prefs
	s.mu.Unlock()

	s.dispatch(func() {
		s.SidebarCompact.Set(next)
	})
	if s.Store != nil {
		return s.Store.SavePrefs(p)
	}
	return nil
}

// SetInspectorWidth clamps and persists the right Inspector width in [248, 420].
func (s *AppState) SetInspectorWidth(w float32) error {
	clamped := ClampInspectorWidth(w)
	s.mu.Lock()
	s.prefs.InspectorWidth = clamped
	p := s.prefs
	s.mu.Unlock()

	s.dispatch(func() {
		s.InspectorWidth.Set(clamped)
	})
	if s.Store != nil {
		return s.Store.SavePrefs(p)
	}
	return nil
}

// ResetInspectorWidth restores the right Inspector width to its default 282px.
func (s *AppState) ResetInspectorWidth() error {
	return s.SetInspectorWidth(DefaultInspectorWidth)
}

// IsSectionCollapsed reports whether sectionID is locally collapsed (thread-safe across UI & background goroutines).
func (s *AppState) IsSectionCollapsed(sectionID string) bool {
	if sectionID == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, id := range s.prefs.CollapsedSectionIDs {
		if id == sectionID {
			return true
		}
	}
	return false
}

// SetSectionCollapsed updates and persists local collapse state for sectionID.
func (s *AppState) SetSectionCollapsed(sectionID string, collapsed bool) error {
	sectionID = strings.TrimSpace(sectionID)
	if sectionID == "" {
		return nil
	}
	s.mu.Lock()
	next := make(map[string]bool, len(s.prefs.CollapsedSectionIDs)+1)
	for _, id := range s.prefs.CollapsedSectionIDs {
		if id != "" {
			next[id] = true
		}
	}
	if collapsed {
		next[sectionID] = true
	} else {
		delete(next, sectionID)
	}
	nextIDs := make([]string, 0, len(next))
	for id := range next {
		nextIDs = append(nextIDs, id)
	}
	sort.Strings(nextIDs)
	s.prefs.CollapsedSectionIDs = nextIDs
	p := s.prefs
	s.mu.Unlock()

	s.dispatch(func() {
		s.CollapsedSectionIDs.Set(next)
	})
	if s.Store != nil {
		return s.Store.SavePrefs(p)
	}
	return nil
}

// ToggleSectionCollapsed flips and persists the local collapse state for sectionID.
func (s *AppState) ToggleSectionCollapsed(sectionID string) error {
	return s.SetSectionCollapsed(sectionID, !s.IsSectionCollapsed(sectionID))
}

// ApplyBotLocalPreview optimistically updates a bot in memory ONLY (never writes SQLite)
// so Inspector edits (name, avatar_icon, avatar_color, is_pinned) reflect across all surfaces immediately
// while preserving clean rollback and untouched SQLite persistence on offline or PATCH failure.
func (s *AppState) ApplyBotLocalPreview(botID string, mutate func(*protocol.BotDTO)) {
	if botID == "" || mutate == nil {
		return
	}
	s.mu.Lock()
	if len(s.cachedBots) > 0 {
		list := append([]protocol.BotDTO(nil), s.cachedBots...)
		changed := false
		for i := range list {
			if list[i].ID == botID {
				mutate(&list[i])
				list[i] = normalizeBotDTO(list[i])
				changed = true
				break
			}
		}
		if changed {
			sortBots(list)
			s.cachedBots = list
		}
	}
	s.mu.Unlock()

	s.dispatch(func() {
		list := append([]protocol.BotDTO(nil), s.Bots.Peek()...)
		changed := false
		for i := range list {
			if list[i].ID == botID {
				mutate(&list[i])
				list[i] = normalizeBotDTO(list[i])
				changed = true
				break
			}
		}
		if changed {
			sortBots(list)
			s.Bots.Set(list)
		}
	})
}

// RestoreBotLocalSnapshot rolls back an uncommitted in-memory preview to the last server-confirmed BotDTO
// without touching SQLite storage.
func (s *AppState) RestoreBotLocalSnapshot(snapshot protocol.BotDTO) {
	if snapshot.ID == "" {
		return
	}
	norm := normalizeBotDTO(snapshot)
	s.mu.Lock()
	if len(s.cachedBots) > 0 {
		list := append([]protocol.BotDTO(nil), s.cachedBots...)
		for i := range list {
			if list[i].ID == norm.ID {
				list[i] = norm
				sortBots(list)
				s.cachedBots = list
				break
			}
		}
	}
	s.mu.Unlock()

	s.dispatch(func() {
		list := append([]protocol.BotDTO(nil), s.Bots.Peek()...)
		for i := range list {
			if list[i].ID == norm.ID {
				list[i] = norm
				sortBots(list)
				s.Bots.Set(list)
				break
			}
		}
	})
}

// HydrateFromCache loads cached user/bots/models/memories/messages from local SQLite for instant cold start.
func (s *AppState) HydrateFromCache() bool {
	if s.Store == nil {
		return false
	}
	prefs, err := s.Store.LoadPrefs()
	if err != nil || prefs.LastUserID == "" {
		return false
	}
	user, err := s.Store.LoadUser(prefs.LastUserID)
	if err != nil || user == nil {
		return false
	}
	bots, _ := s.Store.ListBots(user.ID)
	sections, _ := s.Store.ListBotSections(user.ID)
	models, _ := s.Store.ListModels()
	globalMems, globalMeta, _ := s.Store.ListMemoriesWithMeta(user.ID, protocol.MemoryScopeGlobal, "")
	cachedConns, _ := s.Store.LoadConnectionsOverview(user.ID)
	cachedScheds, cachedSchedMeta, _ := s.Store.ListSchedulesWithMeta(user.ID)
	cachedSchedSends, _ := s.Store.ListScheduledSends(user.ID)

	var selectedID string
	var msgs []protocol.MessageDTO
	var botMems []protocol.MemoryDTO
	var botMeta map[string]MemoryV25Meta
	var draft LocalDraft
	var cachedBotConns []protocol.BotConnectorItemDTO
	if len(bots) > 0 {
		selectedID = pickInitialSelectedBotID(bots)
		msgs, _ = s.Store.ListMessages(user.ID, selectedID, 100)
		botMems, botMeta, _ = s.Store.ListMemoriesWithMeta(user.ID, protocol.MemoryScopeBot, selectedID)
		draft, _ = s.Store.LoadDraft(user.ID, selectedID)
		cachedBotConns, _ = s.Store.LoadBotConnectors(user.ID, selectedID)
	}

	gate := GateLogin
	switch user.Status {
	case protocol.UserStatusActive:
		gate = GateReady
	case protocol.UserStatusPending:
		gate = GatePending
	case protocol.UserStatusDisabled:
		gate = GateDisabled
	case protocol.UserStatusRejected:
		gate = GateRejected
	}

	s.mu.Lock()
	s.cachedUserID = user.ID
	s.cachedGate = gate
	s.cachedBots = append([]protocol.BotDTO(nil), bots...)
	s.botsCacheSynced = true
	s.cachedBotSections = append([]protocol.BotSectionDTO(nil), sections...)
	s.cachedSelectedBotID = selectedID
	s.cachedMessagesBotID = selectedID
	s.cachedMessages = append([]protocol.MessageDTO(nil), msgs...)
	if s.cachedBotMessages == nil {
		s.cachedBotMessages = make(map[string][]protocol.MessageDTO)
	}
	if selectedID != "" {
		s.cachedBotMessages[selectedID] = append([]protocol.MessageDTO(nil), msgs...)
		if s.cachedBotConnectors == nil {
			s.cachedBotConnectors = make(map[string][]protocol.BotConnectorItemDTO)
		}
		if len(cachedBotConns) > 0 {
			s.cachedBotConnectors[selectedID] = append([]protocol.BotConnectorItemDTO(nil), cachedBotConns...)
		}
	}
	if cachedConns != nil {
		cp := cloneConnectionsOverview(*cachedConns)
		s.cachedConnectionsOverview = &cp
	}
	s.cachedSchedules = cloneSchedulesResponse(cachedScheds)
	s.cachedScheduleMeta = CloneScheduleMetaMap(cachedSchedMeta)
	s.cachedScheduledSends = CloneScheduledSendMap(cachedSchedSends)
	s.prefs.QuietHoursEnabled = prefs.QuietHoursEnabled
	s.prefs.QuietHoursStart = NormalizeQuietHour(prefs.QuietHoursStart, DefaultQuietHoursStart)
	s.prefs.QuietHoursEnd = NormalizeQuietHour(prefs.QuietHoursEnd, DefaultQuietHoursEnd)
	qhEn, qhStart, qhEnd := s.prefs.QuietHoursEnabled, s.prefs.QuietHoursStart, s.prefs.QuietHoursEnd
	s.mu.Unlock()

	s.dispatch(func() {
		u := *user
		s.CurrentUser.Set(&u)
		s.Models.Set(models)
		s.BotSections.Set(sections)
		s.Bots.Set(bots)
		s.GlobalMemory.Memories.Set(globalMems)
		s.GlobalMemory.MemoryMeta.Set(globalMeta)
		if selectedID != "" {
			s.BotMemory.Memories.Set(botMems)
			s.BotMemory.MemoryMeta.Set(botMeta)
		}
		s.Schedules.Set(cloneSchedulesResponse(cachedScheds))
		s.ScheduleMeta.Set(CloneScheduleMetaMap(cachedSchedMeta))
		s.BotScheduledSends.Set(CloneScheduledSendMap(cachedSchedSends))
		s.QuietHoursEnabled.Set(qhEn)
		s.QuietHoursStart.Set(qhStart)
		s.QuietHoursEnd.Set(qhEnd)
		if cachedConns != nil {
			cp := cloneConnectionsOverview(*cachedConns)
			s.ConnectionsOverview.Set(&cp)
		} else {
			s.ConnectionsOverview.Set(nil)
		}
		s.SelectedBotID.Set(selectedID)
		s.Messages.Set(msgs)
		s.ComposerText.Set(draft.Content)
		s.Gate.Set(gate)
	})
	s.SyncActiveModelVisionFromModels(models)
	if selectedID != "" {
		bs := s.BotState(selectedID)
		restoredDrafts := s.DraftAttachmentsForBot(selectedID)
		if len(restoredDrafts) == 0 && len(draft.PendingAttachments) > 0 {
			s.mu.Lock()
			s.draftAttachments[selectedID] = draftAttachmentsFromDTOs(selectedID, draft.PendingAttachments)
			restoredDrafts = cloneDraftAttachments(s.draftAttachments[selectedID])
			s.mu.Unlock()
		}
		s.dispatch(func() {
			bs.Messages.Set(msgs)
			bs.ComposerText.Set(draft.Content)
			bs.DraftAttachments.Set(restoredDrafts)
			bs.Connectors.Set(append([]protocol.BotConnectorItemDTO(nil), cachedBotConns...))
			bs.Memory.Memories.Set(botMems)
			bs.Memory.MemoryMeta.Set(botMeta)
		})
	}
	s.hydrateUserAvatarFromStore(*user)
	s.LoadLocalToolsForUser(user.ID)
	s.emitTotalUnread(bots)
	return true
}

func (s *AppState) bumpAuthGen() uint64 {
	s.mu.Lock()
	s.authGen++
	gen := s.authGen
	prevCancel := s.sessionCancel
	parent := s.bgCtx
	if parent == nil {
		parent = context.Background()
	}
	s.sessionCtx, s.sessionCancel = context.WithCancel(parent)
	client := s.Client
	s.mu.Unlock()
	if client != nil {
		client.BumpTokenGen()
	}
	if prevCancel != nil {
		prevCancel()
	}
	return gen
}

func (s *AppState) currentAuthGen() uint64 {
	s.mu.RLock()
	gen := s.authGen
	s.mu.RUnlock()
	return gen
}

func (s *AppState) isCurrentAuthGen(expectedGen uint64) bool {
	s.mu.RLock()
	ok := s.authGen == expectedGen
	s.mu.RUnlock()
	return ok
}

// SessionContext returns the current auth-session-scoped context, which is canceled immediately
// on Logout, account switch, or Shutdown.
func (s *AppState) SessionContext() context.Context {
	return s.sessionContext()
}

func (s *AppState) sessionContext() context.Context {
	s.mu.RLock()
	ctx := s.sessionCtx
	bg := s.bgCtx
	s.mu.RUnlock()
	if ctx != nil {
		return ctx
	}
	if bg != nil {
		return bg
	}
	return context.Background()
}

func (s *AppState) sessionContextForGen(expectedGen uint64) (context.Context, bool) {
	s.mu.RLock()
	if s.authGen != expectedGen {
		s.mu.RUnlock()
		return nil, false
	}
	ctx := s.sessionCtx
	bg := s.bgCtx
	s.mu.RUnlock()
	if ctx != nil {
		return ctx, true
	}
	if bg != nil {
		return bg, true
	}
	return context.Background(), true
}

func (s *AppState) deriveSessionRequestContext(callerCtx context.Context, expectedGen uint64) (context.Context, func(), bool) {
	sessCtx, ok := s.sessionContextForGen(expectedGen)
	if !ok || sessCtx.Err() != nil {
		return nil, nil, false
	}
	if callerCtx == nil {
		return sessCtx, nil, true
	}
	if callerCtx.Err() != nil {
		return callerCtx, nil, true
	}
	reqCtx, cancel := context.WithCancel(sessCtx)
	stop := context.AfterFunc(callerCtx, cancel)
	return reqCtx, func() {
		stop()
		cancel()
	}, true
}

// RestoreSession attempts silent session resume via Keychain Refresh Token; falls back to offline cache on network failure.
// When no refresh token exists, it always forces GateLogin so a logged-out user can never remain on GateReady from cache.
func (s *AppState) RestoreSession(ctx context.Context) error {
	gen := s.currentAuthGen()
	if !s.Client.HasRefreshToken() {
		// Guard against racing with an explicit Login/Register started while RestoreSession runs in background
		// (Login/Register bumps authGen; HydrateFromCache does not, so stale cache without refresh token still resets to GateLogin).
		if s.isCurrentAuthGen(gen) {
			s.resetSessionSignals(GateLogin, "")
		}
		return nil
	}
	hydrated := s.HydrateFromCache()

	refreshCtx, cancelRefresh, ok := s.deriveSessionRequestContext(ctx, gen)
	if !ok {
		return nil
	}
	if cancelRefresh != nil {
		defer cancelRefresh()
	}

	tokResp, err := s.Client.Refresh(refreshCtx)
	if err != nil {
		if !s.isCurrentAuthGen(gen) {
			return nil
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			return err
		}
		// Network offline while we have cached active user -> enter offline read-only mode.
		if hydrated && s.cachedGateState() == GateReady {
			sessCtx, ok := s.sessionContextForGen(gen)
			if !ok {
				return nil
			}
			s.setCachedOffline(true)
			s.dispatch(func() {
				if !s.isCurrentAuthGen(gen) {
					return
				}
				s.OfflineMode.Set(true)
			})
			s.StartRealtimeLoop(sessCtx)
			s.StartClientToolsWS(sessCtx)
			return nil
		}
		s.setCachedGate(GateLogin)
		s.dispatch(func() {
			if !s.isCurrentAuthGen(gen) {
				return
			}
			s.Gate.Set(GateLogin)
		})
		return err
	}
	if !s.isCurrentAuthGen(gen) {
		return nil
	}
	return s.applyAuthenticatedUser(ctx, tokResp.User, gen)
}

func (s *AppState) Register(ctx context.Context, req protocol.RegisterRequest) (protocol.UserDTO, error) {
	gen := s.bumpAuthGen()
	s.dispatch(func() {
		s.AuthError.Set("")
		s.AuthInfo.Set("")
	})
	resp, err := s.Client.Register(ctx, req)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return protocol.UserDTO{}, err
		}
		if s.currentAuthGen() != gen {
			return protocol.UserDTO{}, context.Canceled
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == protocol.ErrEmailExists {
			s.dispatch(func() { s.AuthError.Set(T("auth.email_exists_hint")) })
			return protocol.UserDTO{}, err
		}
		s.dispatch(func() { s.AuthError.Set(LocalizeError(ActiveLang(), err)) })
		return protocol.UserDTO{}, err
	}

	// Automatically login with submitted credentials to obtain & persist the pending token,
	// so clicking "刷新审核状态" (GET /v1/auth/me) works without 401.
	tokResp, loginErr := s.Client.Login(ctx, req.Email, req.Password)
	if loginErr != nil {
		if ctx != nil && ctx.Err() != nil {
			return resp.User, loginErr
		}
		if s.currentAuthGen() != gen {
			return resp.User, context.Canceled
		}
		s.setCachedUserID(resp.User.ID)
		if resp.User.Status == protocol.UserStatusPending {
			s.setCachedGate(GatePending)
		}
		s.dispatch(func() {
			u := resp.User
			s.CurrentUser.Set(&u)
			if u.Status == protocol.UserStatusPending {
				s.Gate.Set(GatePending)
				s.AuthInfo.Set(T("auth.register_pending"))
				s.AuthError.Set(Tf("auth.register_autologin_fail", LocalizeError(ActiveLang(), loginErr)))
			} else {
				s.AuthError.Set(LocalizeError(ActiveLang(), loginErr))
			}
		})
		return resp.User, loginErr
	}
	if s.currentAuthGen() != gen {
		return tokResp.User, context.Canceled
	}

	if tokResp.User.Status == protocol.UserStatusPending {
		s.dispatch(func() { s.AuthInfo.Set(T("auth.register_pending")) })
	}
	if err := s.applyAuthenticatedUser(ctx, tokResp.User, gen); err != nil {
		return tokResp.User, err
	}
	return tokResp.User, nil
}

func (s *AppState) Login(ctx context.Context, email, password string) error {
	gen := s.bumpAuthGen()
	s.StopRealtimeLoop()
	s.StopClientToolsWS()
	s.dispatch(func() {
		s.AuthError.Set("")
		s.AuthInfo.Set("")
	})
	resp, err := s.Client.Login(ctx, email, password)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return err
		}
		if s.currentAuthGen() != gen {
			return context.Canceled
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			switch apiErr.Code {
			case protocol.ErrAccountDisabled:
				s.setCachedGate(GateDisabled)
				s.dispatch(func() {
					s.Gate.Set(GateDisabled)
					s.AuthError.Set(LocalizeAPIError(ActiveLang(), apiErr.Code, apiErr.StatusCode, apiErr.Message))
				})
				return err
			case protocol.ErrAccountRejected:
				msg := LocalizeAPIError(ActiveLang(), apiErr.Code, apiErr.StatusCode, apiErr.Message)
				if strings.TrimSpace(msg) == "" {
					msg = T("auth.account_rejected")
				}
				s.setCachedGate(GateRejected)
				s.dispatch(func() {
					s.Gate.Set(GateRejected)
					s.AuthError.Set(msg)
				})
				return err
			}
		}
		s.dispatch(func() { s.AuthError.Set(LocalizeError(ActiveLang(), err)) })
		return err
	}
	if s.currentAuthGen() != gen {
		return context.Canceled
	}
	return s.applyAuthenticatedUser(ctx, resp.User, gen)
}

func (s *AppState) applyAuthenticatedUser(_ context.Context, user protocol.UserDTO, expectedGen uint64) error {
	sessCtx, ok := s.sessionContextForGen(expectedGen)
	if !ok || sessCtx.Err() != nil {
		return context.Canceled
	}
	prevUID := s.currentUserID()
	if prevUID != "" && prevUID != user.ID {
		s.StopClientToolsWS()
		s.mu.Lock()
		s.clearAttachmentCachesLocked()
		s.clearConnectionsCacheLocked()
		s.clearSchedulesCacheLocked()
		s.cachedRateLimitFails = make(map[string]RateLimitFailureInfo)
		s.scheduledSendInFlight = make(map[string]bool)
		s.memoryRestoreInFlight = make(map[string]bool)
		s.memoryRevertInFlight = make(map[string]bool)
		s.questionInFlight = make(map[string]bool)
		s.waitingUserBots = make(map[string]bool)
		s.botFeedbackPulses = make(map[string]BotFeedbackPulse)
		if s.ledger != nil {
			s.ledger.ResetAll()
		}
		s.mu.Unlock()
		s.removeAttachmentDiskCache(prevUID, "")
		s.ClearConnectorIconCache()
		s.bumpAttachmentThumbVersion()
		s.dispatch(func() {
			if !s.isCurrentAuthGen(expectedGen) {
				return
			}
			s.ConnectionsOverview.Set(nil)
			s.ApprovalBusyIDs.Set(map[string]bool{})
			s.ApprovalProgress.Set(map[string]protocol.ApprovalProgressEventData{})
			s.QuestionBusyIDs.Set(map[string]bool{})
			s.BotWaitingUserIDs.Set(map[string]bool{})
			s.BotFeedback.Set(map[string]BotFeedbackPulse{})
			s.ScheduledSendBusyIDs.Set(map[string]bool{})
			s.MemoryRestoreBusyIDs.Set(map[string]bool{})
			s.MemoryRevertBusyIDs.Set(map[string]bool{})
			s.Schedules.Set(protocol.ListSchedulesResponse{})
			s.ScheduleMeta.Set(map[string]ScheduleV25Meta{})
			s.BotScheduledSends.Set(map[string]ScheduledSendDTO{})
			s.RateLimitFailures.Set(map[string]RateLimitFailureInfo{})
			s.AdminUsers.Set(nil)
			s.AdminOAuthApps.Set(nil)
			s.AdminOAuthCallbackURL.Set("")
			s.AdminMCPServers.Set(nil)
			s.AdminPersonalMCPPolicy.Set(nil)
			s.AdminWebSearchConfig.Set(nil)
		})
	}
	if !s.isCurrentAuthGen(expectedGen) || sessCtx.Err() != nil {
		return context.Canceled
	}
	s.setCachedUserID(user.ID)
	s.setCachedOffline(false)
	s.LoadLocalToolsForUser(user.ID)

	persistUser := func() {
		if s.Store == nil || !s.isCurrentAuthGen(expectedGen) || sessCtx.Err() != nil {
			return
		}
		_ = s.Store.SaveUser(user)
		s.mu.Lock()
		if s.authGen != expectedGen {
			s.mu.Unlock()
			return
		}
		s.prefs.LastUserID = user.ID
		p := s.prefs
		s.mu.Unlock()
		_ = s.Store.SavePrefs(p)
	}

	s.dispatch(func() {
		if !s.isCurrentAuthGen(expectedGen) {
			return
		}
		u := user
		s.CurrentUser.Set(&u)
		s.OfflineMode.Set(false)
		s.AuthError.Set("")
	})

	switch user.Status {
	case protocol.UserStatusPending:
		persistUser()
		s.syncUserAvatarAsync(user)
		s.setCachedGate(GatePending)
		s.dispatch(func() {
			if !s.isCurrentAuthGen(expectedGen) {
				return
			}
			s.Gate.Set(GatePending)
		})
		return nil
	case protocol.UserStatusDisabled:
		s.HandleAccountRevoked(protocol.ErrAccountDisabled, T("auth.account_disabled"))
		return nil
	case protocol.UserStatusRejected:
		s.HandleAccountRevoked(protocol.ErrAccountRejected, T("auth.account_rejected"))
		return nil
	}

	// Detach post-login bootstrap from any view-scoped request context (e.g. auth_view ui.OnCleanup)
	// using sessionCtx (derived from bgCtx and canceled immediately on Logout/Login/Shutdown).
	// Finish hydrating Bots + SelectedBotID BEFORE persisting LastUserID/SaveUser or switching Gate to GateReady
	// so first login immediately shows the full Bot list and failed first-login bootstrap never leaves
	// an empty active-user SQLite cache that could falsely offline-hydrate into GateReady.
	if err := s.bootstrapAndSyncForGen(sessCtx, expectedGen); err != nil {
		if !s.isCurrentAuthGen(expectedGen) || sessCtx.Err() != nil {
			return context.Canceled
		}
		if s.cachedGateState() == GateReady {
			s.StartRealtimeLoop(sessCtx)
			s.StartClientToolsWS(sessCtx)
			return err
		}
		s.setCachedUserID("")
		s.dispatch(func() {
			if !s.isCurrentAuthGen(expectedGen) {
				return
			}
			s.CurrentUser.Set(nil)
			s.AuthError.Set(Tf("auth.load_bots_failed", LocalizeError(ActiveLang(), err)))
		})
		return err
	}
	if !s.isCurrentAuthGen(expectedGen) || sessCtx.Err() != nil {
		return context.Canceled
	}
	persistUser()
	s.setCachedGate(GateReady)
	s.dispatch(func() {
		if !s.isCurrentAuthGen(expectedGen) {
			return
		}
		s.Gate.Set(GateReady)
	})
	if !s.isCurrentAuthGen(expectedGen) || sessCtx.Err() != nil {
		return context.Canceled
	}
	s.StartRealtimeLoop(sessCtx)
	s.StartClientToolsWS(sessCtx)
	return nil
}

func (s *AppState) RefreshAccountStatus(ctx context.Context) error {
	gen := s.currentAuthGen()
	me, err := s.Client.MeFull(ctx)
	if err != nil {
		if s.currentAuthGen() != gen {
			return nil
		}
		s.dispatch(func() { s.AuthError.Set(err.Error()) })
		return err
	}
	if s.currentAuthGen() != gen {
		return nil
	}
	s.SetActiveModelSupportsVision(me.ActiveModelSupportsVision)
	return s.applyAuthenticatedUser(ctx, me.User, gen)
}

func (s *AppState) ResetPassword(ctx context.Context, req protocol.ResetPasswordRequest) error {
	s.dispatch(func() {
		s.AuthError.Set("")
		s.AuthInfo.Set("")
	})
	if err := s.Client.ResetPassword(ctx, req); err != nil {
		if ctx != nil && ctx.Err() != nil {
			return err
		}
		s.dispatch(func() { s.AuthError.Set(err.Error()) })
		return err
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	s.dispatch(func() {
		s.AuthInfo.Set(T("auth.password_reset_ok"))
	})
	return nil
}

func (s *AppState) Logout(ctx context.Context, allDevices bool) {
	s.bumpAuthGen()
	s.StopRealtimeLoop()
	s.StopClientToolsWS()
	s.cancelAllRuns()
	uid := s.currentUserID()
	_ = s.Client.Logout(ctx, allDevices)
	s.Client.ClearTokens()
	if s.Store != nil {
		if uid != "" {
			_ = s.Store.ClearUserData(uid)
		}
		s.mu.Lock()
		s.prefs.LastUserID = ""
		p := s.prefs
		s.mu.Unlock()
		_ = s.Store.SavePrefs(p)
	}
	if uid != "" {
		s.removeAttachmentDiskCache(uid, "")
	}
	s.ClearConnectorIconCache()
	s.resetSessionSignals(GateLogin, "")
}

// HandleAccountRevoked immediately wipes tokens & active streams and gates the app on disable/revocation.
func (s *AppState) HandleAccountRevoked(code protocol.ErrorCode, message string) {
	s.bumpAuthGen()
	s.StopRealtimeLoop()
	s.StopClientToolsWS()
	s.cancelAllRuns()
	s.Client.ClearTokens()
	uid := s.currentUserID()
	if s.Store != nil && uid != "" {
		_ = s.Store.ClearUserData(uid)
		s.mu.Lock()
		s.prefs.LastUserID = ""
		p := s.prefs
		s.mu.Unlock()
		_ = s.Store.SavePrefs(p)
	}
	if uid != "" {
		s.removeAttachmentDiskCache(uid, "")
	}
	s.ClearConnectorIconCache()
	targetGate := GateLogin
	switch code {
	case protocol.ErrAccountDisabled:
		targetGate = GateDisabled
	case protocol.ErrAccountRejected:
		targetGate = GateRejected
	}
	s.resetSessionSignals(targetGate, message)
}

func (s *AppState) resetSessionSignals(gate AuthGate, errMsg string) {
	s.mu.Lock()
	prevStates := make([]*BotChatState, 0, len(s.botStates))
	for _, bs := range s.botStates {
		prevStates = append(prevStates, bs)
	}
	s.botStates = make(map[string]*BotChatState)
	s.cachedGate = gate
	s.cachedUserID = ""
	s.cachedOfflineMode = false
	s.cachedBots = nil
	s.botsCacheSynced = true
	s.cachedBotSections = nil
	s.cachedSelectedBotID = ""
	s.cachedMessagesBotID = ""
	s.cachedMessages = nil
	s.cachedBotMessages = make(map[string][]protocol.MessageDTO)
	if s.ledger != nil {
		s.ledger.ResetAll()
	}
	s.cachedConflict = nil
	s.botUpdateSeq = make(map[string]uint64)
	s.botLoadSeq = make(map[string]uint64)
	s.organizeSeq = 0
	s.deletedBots = make(map[string]bool)
	s.deletedSections = make(map[string]bool)
	s.cachedVisionSupported = false
	prevAttUser := s.clearAttachmentCachesLocked()
	s.clearConnectionsCacheLocked()
	s.clearSchedulesCacheLocked()
	s.cachedRateLimitFails = make(map[string]RateLimitFailureInfo)
	s.cachedTurnFailures = make(map[string]TurnFailureInfo)
	s.scheduledSendInFlight = make(map[string]bool)
	s.memoryRestoreInFlight = make(map[string]bool)
	s.memoryRevertInFlight = make(map[string]bool)
	s.questionInFlight = make(map[string]bool)
	s.waitingUserBots = make(map[string]bool)
	s.botFeedbackPulses = make(map[string]BotFeedbackPulse)
	s.cachedLocalTools = DefaultLocalToolsConfig()
	avatarResetSeq := s.clearAvatarCacheLocked()
	var droppedTasks []*botMutationTask
	if s.botMutQueue != nil && len(s.botMutQueue.tasks) > 0 {
		droppedTasks = s.botMutQueue.tasks
		s.botMutQueue.tasks = nil
	}
	s.mu.Unlock()
	if prevAttUser != "" {
		s.removeAttachmentDiskCache(prevAttUser, "")
	}
	s.ClearConnectorIconCache()
	for _, t := range droppedTasks {
		if t == nil {
			continue
		}
		if t.onUpdate != nil {
			t.onUpdate(t.botSeq, protocol.BotDTO{}, false, context.Canceled)
		}
		if t.updateCh != nil {
			t.updateCh <- botUpdateResult{err: context.Canceled}
			close(t.updateCh)
		}
		if t.onOrganize != nil {
			t.onOrganize(t.orgSeq, protocol.OrganizeBotResponse{}, false, context.Canceled)
		}
		if t.orgCh != nil {
			t.orgCh <- botOrganizeResult{err: context.Canceled}
			close(t.orgCh)
		}
	}
	s.dispatch(func() {
		s.Gate.Set(gate)
		s.CurrentUser.Set(nil)
		s.UserAvatar.Set(UserAvatarSnapshot{Version: avatarResetSeq})
		s.AuthError.Set(errMsg)
		s.OfflineMode.Set(false)
		s.Bots.Set(nil)
		s.BotSections.Set(nil)
		s.ActiveModelSupportsVision.Set(false)
		s.AttachmentThumbVersion.Set(s.AttachmentThumbVersion.Peek() + 1)
		s.SelectedBotID.Set("")
		s.Messages.Set(nil)
		s.QuoteTarget.Set(nil)
		s.ComposerText.Set("")
		s.StreamingBotIDs.Set(map[string]bool{})
		s.BotWaitingUserIDs.Set(map[string]bool{})
		s.BotFeedback.Set(map[string]BotFeedbackPulse{})
		s.RetryableMsgIDs.Set(map[string]bool{})
		s.RateLimitFailures.Set(map[string]RateLimitFailureInfo{})
		s.TurnFailures.Set(map[string]TurnFailureInfo{})
		s.GlobalMemory.Memories.Set(nil)
		s.GlobalMemory.MemoryMeta.Set(map[string]MemoryV25Meta{})
		s.GlobalMemory.Loading.Set(false)
		s.GlobalMemory.Warning.Set("")
		s.GlobalMemory.Error.Set("")
		s.BotMemory.Memories.Set(nil)
		s.BotMemory.MemoryMeta.Set(map[string]MemoryV25Meta{})
		s.BotMemory.Loading.Set(false)
		s.BotMemory.Warning.Set("")
		s.BotMemory.Error.Set("")
		s.MemoryConflict.Set(nil)
		s.HighlightedApprovalID.Set("")
		s.HighlightedSeq.Set(0)
		for _, bs := range prevStates {
			if bs == nil {
				continue
			}
			if bs.HighlightedApprovalID != nil {
				bs.HighlightedApprovalID.Set("")
			}
			if bs.HighlightedSeq != nil {
				bs.HighlightedSeq.Set(0)
			}
		}
		s.Schedules.Set(protocol.ListSchedulesResponse{})
		s.ScheduleMeta.Set(map[string]ScheduleV25Meta{})
		s.BotScheduledSends.Set(map[string]ScheduledSendDTO{})
		s.ScheduledSendBusyIDs.Set(map[string]bool{})
		s.MemoryRestoreBusyIDs.Set(map[string]bool{})
		s.MemoryRevertBusyIDs.Set(map[string]bool{})
		s.SchedulesLoading.Set(false)
		s.SchedulesError.Set("")
		s.ConnectionsOverview.Set(nil)
		s.ApprovalBusyIDs.Set(map[string]bool{})
		s.ApprovalProgress.Set(map[string]protocol.ApprovalProgressEventData{})
		s.QuestionBusyIDs.Set(map[string]bool{})
		s.LocalTools.Set(DefaultLocalToolsConfig())
		s.ClientToolsConnected.Set(false)
		s.MyUsage.Set(nil)
		s.AdminUsers.Set(nil)
		s.AdminModels.Set(nil)
		s.AdminEmbeddingConfig.Set(nil)
		s.AdminDecisionConfig.Set(nil)
		s.AdminWebSearchConfig.Set(nil)
		s.AdminSettings.Set(nil)
		s.AdminSystemPrompt.Set(nil)
		s.AdminMemorySleep.Set(nil)
		s.AdminUsage.Set(nil)
		s.AdminOAuthApps.Set(nil)
		s.AdminOAuthCallbackURL.Set("")
		s.AdminMCPServers.Set(nil)
		s.AdminPersonalMCPPolicy.Set(nil)
	})
	s.emitTotalUnread(nil)
}

func (s *AppState) cancelAllRuns() {
	s.mu.Lock()
	runs := s.activeRuns
	s.activeRuns = make(map[string]*ActiveRunStream)
	s.mu.Unlock()
	for _, r := range runs {
		if r != nil {
			r.StopTimers()
			if r.Cancel != nil {
				r.Cancel()
			}
		}
	}
}

func (s *AppState) emitTotalUnread(bots []protocol.BotDTO) {
	if s.OnUnreadChanged == nil {
		return
	}
	var total int64
	for _, b := range bots {
		total += b.UnreadCount
	}
	s.OnUnreadChanged(total)
}

// --- Bot Actions ---

func (s *AppState) SelectBot(ctx context.Context, botID string) error {
	uid := s.currentUserID()

	bs := s.BotState(botID)
	var cachedMsgs []protocol.MessageDTO
	var draft LocalDraft
	if uid != "" && s.Store != nil {
		cachedMsgs, _ = s.Store.ListMessages(uid, botID, 100)
		draft, _ = s.Store.LoadDraft(uid, botID)
	}

	var quotePtr *protocol.MessageDTO
	if draft.ReplyToMessageID != "" {
		for i := range cachedMsgs {
			if cachedMsgs[i].ID == draft.ReplyToMessageID {
				cp := cachedMsgs[i]
				quotePtr = &cp
				break
			}
		}
	}

	s.mu.Lock()
	s.cachedSelectedBotID = botID
	s.cachedMessagesBotID = botID
	s.cachedMessages = append([]protocol.MessageDTO(nil), cachedMsgs...)
	if s.cachedBotMessages == nil {
		s.cachedBotMessages = make(map[string][]protocol.MessageDTO)
	}
	s.cachedBotMessages[botID] = append([]protocol.MessageDTO(nil), cachedMsgs...)
	if len(s.draftAttachments[botID]) == 0 && len(draft.PendingAttachments) > 0 {
		s.draftAttachments[botID] = draftAttachmentsFromDTOs(botID, draft.PendingAttachments)
	}
	botDrafts := cloneDraftAttachments(s.draftAttachments[botID])
	s.mu.Unlock()

	s.dispatch(func() {
		prevUI := s.SelectedBotID.Peek()
		if uid != "" && prevUI != "" && prevUI != botID && s.Store != nil {
			var replyID string
			if qt := s.QuoteTarget.Peek(); qt != nil {
				replyID = qt.ID
			}
			_ = s.Store.SaveDraft(uid, prevUI, LocalDraft{
				Content:            s.ComposerText.Peek(),
				ReplyToMessageID:   replyID,
				PendingAttachments: readyDTOsFromDraftAttachments(s.DraftAttachmentsForBot(prevUI)),
			})
		}
		s.SelectedBotID.Set(botID)
		if bs != nil && len(bs.Messages.Peek()) > 0 && len(cachedMsgs) == 0 {
			cachedMsgs = bs.Messages.Peek()
		}
		s.Messages.Set(cachedMsgs)
		s.ComposerText.Set(draft.Content)
		s.QuoteTarget.Set(quotePtr)
		s.HighlightedSeq.Set(0)
		if bs != nil {
			bs.Messages.Set(cachedMsgs)
			bs.ComposerText.Set(draft.Content)
			bs.DraftAttachments.Set(botDrafts)
			bs.QuoteTarget.Set(quotePtr)
			bs.HighlightedSeq.Set(0)
		}
	})

	return s.LoadBotConversation(ctx, botID)
}

func (s *AppState) nextBotLoadSeq(botID string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.botLoadSeq == nil {
		s.botLoadSeq = make(map[string]uint64)
	}
	s.botLoadSeq[botID]++
	return s.botLoadSeq[botID]
}

func (s *AppState) isLatestBotLoadSeq(botID string, seq uint64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.botLoadSeq[botID] == seq
}

func approvalStatusRank(st protocol.ToolApprovalStatus) int {
	switch st {
	case protocol.ToolApprovalPending:
		return 1
	case protocol.ToolApprovalExecuting:
		return 2
	case protocol.ToolApprovalSucceeded,
		protocol.ToolApprovalFailed,
		protocol.ToolApprovalCanceled,
		protocol.ToolApprovalExpired,
		protocol.ToolApprovalStopped:
		return 3
	default:
		return 0
	}
}

func questionStatusRank(st protocol.ToolQuestionStatus) int {
	switch st {
	case protocol.ToolQuestionPending:
		return 1
	case protocol.ToolQuestionAnswered,
		protocol.ToolQuestionAnsweredByMessage,
		protocol.ToolQuestionCanceled,
		protocol.ToolQuestionExpired:
		return 2
	default:
		return 0
	}
}

func mergeApprovalSnapshots(serverItems, localItems []protocol.ToolApprovalDTO) []protocol.ToolApprovalDTO {
	if len(localItems) == 0 {
		return serverItems
	}
	localByID := make(map[string]protocol.ToolApprovalDTO, len(localItems))
	for _, ap := range localItems {
		if ap.ID != "" {
			localByID[ap.ID] = ap
		}
	}
	out := make([]protocol.ToolApprovalDTO, 0, len(serverItems)+len(localItems))
	seen := make(map[string]bool, len(serverItems))
	for _, sap := range serverItems {
		if sap.ID != "" {
			seen[sap.ID] = true
			if lap, ok := localByID[sap.ID]; ok && approvalStatusRank(lap.Status) > approvalStatusRank(sap.Status) {
				out = append(out, lap)
				continue
			}
		}
		out = append(out, sap)
	}
	for _, lap := range localItems {
		if lap.ID != "" && !seen[lap.ID] {
			out = append(out, lap)
		}
	}
	return out
}

func mergeQuestionSnapshots(serverItems, localItems []protocol.ToolQuestionDTO) []protocol.ToolQuestionDTO {
	if len(localItems) == 0 {
		return serverItems
	}
	localByID := make(map[string]protocol.ToolQuestionDTO, len(localItems))
	for _, q := range localItems {
		if q.ID != "" {
			localByID[q.ID] = q
		}
	}
	out := make([]protocol.ToolQuestionDTO, 0, len(serverItems)+len(localItems))
	seen := make(map[string]bool, len(serverItems))
	for _, sq := range serverItems {
		if sq.ID != "" {
			seen[sq.ID] = true
			if lq, ok := localByID[sq.ID]; ok && questionStatusRank(lq.Status) > questionStatusRank(sq.Status) {
				out = append(out, lq)
				continue
			}
		}
		out = append(out, sq)
	}
	for _, lq := range localItems {
		if lq.ID != "" && !seen[lq.ID] {
			out = append(out, lq)
		}
	}
	return out
}

func mergeUIBlockSnapshots(serverBlocks, localBlocks []protocol.UIBlockDTO) []protocol.UIBlockDTO {
	if len(localBlocks) == 0 {
		return serverBlocks
	}
	seen := make(map[string]bool, len(serverBlocks))
	out := make([]protocol.UIBlockDTO, 0, len(serverBlocks)+len(localBlocks))
	for _, blk := range serverBlocks {
		if blk.BlockID != "" {
			seen[blk.BlockID] = true
		}
		out = append(out, blk)
	}
	for _, lblk := range localBlocks {
		if lblk.BlockID != "" && !seen[lblk.BlockID] {
			seen[lblk.BlockID] = true
			out = append(out, lblk)
		}
	}
	return out
}

// reconcileLoadedMessages merges a server ListMessages snapshot with local live-stream state so
// background refreshes never regress terminal approval/question states or discard live SSE
// UIBlocks, TodoItems, streaming text, or freshly sent messages belonging to an active run.
func (s *AppState) reconcileLoadedMessages(botID string, serverMsgs []protocol.MessageDTO) []protocol.MessageDTO {
	return s.reconcileLoadedMessagesAt(botID, serverMsgs, time.Time{})
}

func (s *AppState) reconcileLoadedMessagesAt(botID string, serverMsgs []protocol.MessageDTO, fetchStartedAt time.Time) []protocol.MessageDTO {
	s.mu.RLock()
	localMsgs := append([]protocol.MessageDTO(nil), s.cachedBotMessages[botID]...)
	activeRun := s.activeRuns[botID]
	s.mu.RUnlock()

	var activeUserID, activeAsstID string
	var liveStreamText string
	if activeRun != nil {
		activeUserID, activeAsstID = activeRun.GetMessageIDs()
		liveStreamText = StripHiddenProtocolTags(activeRun.GetText())
	}

	if s.ledger != nil {
		// Seed ledger from cachedBotMessages if populated directly by legacy tests before fetch.
		if len(localMsgs) > 0 && len(s.ledger.Snapshot(botID)) == 0 {
			s.ledger.SetHydratedCache(botID, localMsgs)
		}
		if activeAsstID != "" {
			s.ledger.SetStreamingMessage(botID, activeAsstID)
		}
		merged, _ := s.ledger.ApplyAuthoritativeFetch(botID, serverMsgs, fetchStartedAt, activeUserID, activeAsstID, liveStreamText)
		return merged
	}
	return serverMsgs
}

// LoadBotConversation hydrates a specific bot's timeline, active run stream, read cursor, and memory panel
// into its shared per-bot BotChatState (and mirrors to top-level signals if selected in the main window).
// Safe to call from standalone single-bot windows without changing SelectedBotID.
func (s *AppState) LoadBotConversation(ctx context.Context, botID string) error {
	return s.loadBotConversation(ctx, botID, true)
}

func (s *AppState) loadBotConversation(ctx context.Context, botID string, autoAttachSSE bool) error {
	if botID == "" {
		return nil
	}
	uid := s.currentUserID()
	bs := s.BotState(botID)

	if s.isOffline() {
		if uid != "" && s.Store != nil {
			botMems, botMeta, _ := s.Store.ListMemoriesWithMeta(uid, protocol.MemoryScopeBot, botID)
			cachedBotConns, _ := s.Store.LoadBotConnectors(uid, botID)
			s.dispatch(func() {
				if bs != nil {
					bs.Memory.Memories.Set(botMems)
					bs.Memory.MemoryMeta.Set(botMeta)
					bs.Connectors.Set(cachedBotConns)
				}
				if s.SelectedBotID.Peek() == botID {
					s.BotMemory.Memories.Set(botMems)
					s.BotMemory.MemoryMeta.Set(botMeta)
				}
			})
		}
		return nil
	}

	loadSeq := s.nextBotLoadSeq(botID)
	fetchStartedAt := time.Now()

	// Fetch latest messages from server.
	listResp, err := s.Client.ListMessages(ctx, botID, ListMessagesOptions{Limit: 50})
	if err != nil {
		return err
	}
	if !s.isLatestBotLoadSeq(botID, loadSeq) {
		// Drop stale out-of-order HTTP snapshot superseded by a newer load or SendMessage.
		return nil
	}

	var prevLocal []protocol.MessageDTO
	s.mu.RLock()
	prevLocal = append(prevLocal, s.cachedBotMessages[botID]...)
	s.mu.RUnlock()

	reconciled := s.reconcileLoadedMessagesAt(botID, listResp.Messages, fetchStartedAt)
	if !s.isLatestBotLoadSeq(botID, loadSeq) {
		return nil
	}
	if uid != "" && s.Store != nil {
		reconciledIDs := make(map[string]bool, len(reconciled))
		for _, m := range reconciled {
			reconciledIDs[m.ID] = true
		}
		var minServerSeq int64
		hasServerSeq := false
		for _, sm := range listResp.Messages {
			if sm.Seq > 0 && (!hasServerSeq || sm.Seq < minServerSeq) {
				minServerSeq = sm.Seq
				hasServerSeq = true
			}
		}
		for _, pm := range prevLocal {
			if pm.ID == "" || reconciledIDs[pm.ID] {
				continue
			}
			if !hasServerSeq || pm.Seq >= minServerSeq {
				_ = s.Store.DeleteMessage(uid, pm.ID)
			}
		}
		_ = s.Store.UpsertMessages(uid, reconciled)
	}
	s.setCachedBotMessages(botID, reconciled)
	s.setCachedMessagesIfSelected(botID, reconciled)
	s.dispatch(func() {
		if !s.isLatestBotLoadSeq(botID, loadSeq) {
			return
		}
		var highlightSeq int64
		targetAid := s.HighlightedApprovalID.Peek()
		if bs != nil && bs.HighlightedApprovalID != nil && bs.HighlightedApprovalID.Peek() != "" {
			targetAid = bs.HighlightedApprovalID.Peek()
		}
		if targetAid != "" {
			for _, m := range reconciled {
				for _, ap := range m.Approvals {
					if ap.ID == targetAid {
						highlightSeq = m.Seq
						break
					}
				}
				if highlightSeq > 0 {
					break
				}
			}
		}
		if bs != nil {
			bs.Messages.Set(reconciled)
			bs.HasMoreBefore.Set(listResp.HasMoreBefore)
			bs.HasMoreAfter.Set(listResp.HasMoreAfter)
			if highlightSeq > 0 {
				bs.HighlightedSeq.Set(highlightSeq)
			}
		}
		if s.SelectedBotID.Peek() == botID {
			s.Messages.Set(reconciled)
			s.HasMoreBefore.Set(listResp.HasMoreBefore)
			s.HasMoreAfter.Set(listResp.HasMoreAfter)
			if highlightSeq > 0 {
				s.HighlightedSeq.Set(highlightSeq)
			}
		}
	})

	// Mark bot read if unread > 0.
	if b := s.findBot(botID); b != nil {
		if b.UnreadCount > 0 && b.LastMessageSeq > b.LastReadSeq {
			if updated, err := s.Client.MarkBotRead(ctx, botID, b.LastMessageSeq); err == nil {
				s.upsertBotLocal(updated)
				if fresh := s.findBot(botID); fresh != nil {
					b = fresh
				} else {
					cp := updated
					b = &cp
				}
			}
		}
		// Single-flight attach:
		// 1. Legacy streaming assistant placeholder exists -> attach.
		// 2. V2.11 placeholder-free active run: last message is a User turn awaiting first bubble,
		//    or last assistant message carries the same RunID as b.ActiveRunID -> attach.
		// 3. Otherwise the timeline is already completed and ActiveRunID is stale -> clear it.
		if b.ActiveRunID != nil && *b.ActiveRunID != "" && s.ActiveRunForBot(botID) == nil {
			activeRunID := *b.ActiveRunID
			var asstID, lastUserID string
			for i := len(reconciled) - 1; i >= 0; i-- {
				if asstID == "" && reconciled[i].Role == protocol.MessageRoleAssistant && reconciled[i].Status == protocol.MessageStatusStreaming {
					asstID = reconciled[i].ID
				}
				if lastUserID == "" && reconciled[i].Role == protocol.MessageRoleUser {
					lastUserID = reconciled[i].ID
				}
				if asstID != "" && lastUserID != "" {
					break
				}
			}
			v211Active := false
			for i := len(reconciled) - 1; i >= 0; i-- {
				tail := reconciled[i]
				if tail.Role == protocol.MessageRoleSystemEvent {
					continue
				}
				if tail.Role == protocol.MessageRoleUser {
					v211Active = true
				} else if tail.Role == protocol.MessageRoleAssistant && tail.RunID != nil && *tail.RunID == activeRunID {
					v211Active = true
				}
				break
			}
			if asstID == "" && !v211Active {
				b.ActiveRunID = nil
				s.upsertBotLocal(*b)
			} else if autoAttachSSE {
				s.AttachRunStream(botID, activeRunID, lastUserID, asstID)
			}
		}
	}

	_ = s.LoadMemoryScope(ctx, protocol.MemoryScopeBot, &botID)
	_, _ = s.LoadBotMCPServers(ctx, botID)
	return nil
}

func (s *AppState) findBot(botID string) *protocol.BotDTO {
	if botID == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, b := range s.cachedBots {
		if b.ID == botID {
			cp := b
			return &cp
		}
	}
	return nil
}

func (s *AppState) upsertBotLocal(b protocol.BotDTO) {
	b = normalizeBotDTO(b)
	s.mu.Lock()
	if s.deletedBots[b.ID] {
		s.mu.Unlock()
		return
	}
	if b.SectionID != nil && s.deletedSections[*b.SectionID] {
		b.SectionID = nil
	}
	list := append([]protocol.BotDTO(nil), s.cachedBots...)
	found := false
	for i := range list {
		if list[i].ID == b.ID {
			if !list[i].UpdatedAt.IsZero() && !b.UpdatedAt.IsZero() && b.UpdatedAt.Before(list[i].UpdatedAt) {
				s.mu.Unlock()
				return
			}
			list[i] = b
			found = true
			break
		}
	}
	if !found {
		list = append(list, b)
	}
	sortBots(list)
	s.cachedBots = list
	s.botsCacheSynced = true
	s.mu.Unlock()

	uid := b.UserID
	if uid == "" {
		uid = s.currentUserID()
	}
	if uid != "" && s.Store != nil {
		_ = s.Store.UpsertBot(uid, b)
	}
	s.dispatch(func() {
		list := append([]protocol.BotDTO(nil), s.Bots.Peek()...)
		found := false
		for i := range list {
			if list[i].ID == b.ID {
				if !list[i].UpdatedAt.IsZero() && !b.UpdatedAt.IsZero() && b.UpdatedAt.Before(list[i].UpdatedAt) {
					return
				}
				list[i] = b
				found = true
				break
			}
		}
		if !found {
			list = append(list, b)
		}
		sortBots(list)
		s.Bots.Set(list)
		s.emitTotalUnread(list)
	})
}

func (s *AppState) replaceBotsLocal(bots []protocol.BotDTO) {
	s.mu.Lock()
	sanitized := s.filterDeletedBotsLocked(bots)
	cachedByID := make(map[string]protocol.BotDTO, len(s.cachedBots))
	for _, cur := range s.cachedBots {
		cachedByID[cur.ID] = cur
	}
	norm := make([]protocol.BotDTO, len(sanitized))
	for i, b := range sanitized {
		nb := normalizeBotDTO(b)
		if cur, ok := cachedByID[nb.ID]; ok && !cur.UpdatedAt.IsZero() && !nb.UpdatedAt.IsZero() && nb.UpdatedAt.Before(cur.UpdatedAt) {
			nb = cur
		}
		norm[i] = nb
	}
	sortBots(norm)
	s.cachedBots = append([]protocol.BotDTO(nil), norm...)
	s.botsCacheSynced = true
	s.mu.Unlock()

	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.ReplaceBots(uid, norm)
	}
	s.dispatch(func() {
		curBots := s.Bots.Peek()
		curByID := make(map[string]protocol.BotDTO, len(curBots))
		for _, cur := range curBots {
			curByID[cur.ID] = cur
		}
		merged := make([]protocol.BotDTO, len(norm))
		for i, b := range norm {
			if cur, ok := curByID[b.ID]; ok && !cur.UpdatedAt.IsZero() && !b.UpdatedAt.IsZero() && b.UpdatedAt.Before(cur.UpdatedAt) {
				b = cur
			}
			merged[i] = b
		}
		sortBots(merged)
		s.Bots.Set(merged)
		s.emitTotalUnread(merged)
	})
}

func (s *AppState) upsertBotSectionLocal(sec protocol.BotSectionDTO) {
	s.mu.RLock()
	if s.deletedSections[sec.ID] {
		s.mu.RUnlock()
		return
	}
	s.mu.RUnlock()
	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.UpsertBotSection(uid, sec)
	}
	s.upsertCachedBotSection(sec)
	s.dispatch(func() {
		list := append([]protocol.BotSectionDTO(nil), s.BotSections.Peek()...)
		found := false
		for i := range list {
			if list[i].ID == sec.ID {
				list[i] = sec
				found = true
				break
			}
		}
		if !found {
			list = append(list, sec)
		}
		sortBotSections(list)
		s.BotSections.Set(list)
	})
}

func (s *AppState) replaceBotSectionsLocal(sections []protocol.BotSectionDTO) {
	s.mu.RLock()
	cp := make([]protocol.BotSectionDTO, 0, len(sections))
	for _, sec := range sections {
		if !s.deletedSections[sec.ID] {
			cp = append(cp, sec)
		}
	}
	s.mu.RUnlock()
	sortBotSections(cp)
	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.ReplaceBotSections(uid, cp)
	}
	s.setCachedBotSections(cp)
	s.dispatch(func() {
		s.BotSections.Set(cp)
	})
}

func (s *AppState) removeBotSectionLocal(sectionID string) {
	if sectionID == "" {
		return
	}
	s.mu.Lock()
	if s.deletedSections == nil {
		s.deletedSections = make(map[string]bool)
	}
	s.deletedSections[sectionID] = true
	if s.botMutQueue != nil {
		for _, pending := range s.botMutQueue.tasks {
			if pending != nil && pending.kind == botMutOrganize && pending.hasSnap {
				pending.snapshot = s.filterDeletedBotsLocked(pending.snapshot)
			}
		}
	}
	s.mu.Unlock()
	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.DeleteBotSection(uid, sectionID)
	}
	s.removeCachedBotSection(sectionID)
	s.dispatch(func() {
		oldSecs := s.BotSections.Peek()
		nextSecs := make([]protocol.BotSectionDTO, 0, len(oldSecs))
		for _, sec := range oldSecs {
			if sec.ID != sectionID {
				nextSecs = append(nextSecs, sec)
			}
		}
		s.BotSections.Set(nextSecs)

		// Immediately clear section_id on all bots that belonged to sectionID without deleting any bot!
		oldBots := s.Bots.Peek()
		nextBots := make([]protocol.BotDTO, len(oldBots))
		changed := false
		for i, b := range oldBots {
			if b.SectionID != nil && *b.SectionID == sectionID {
				b.SectionID = nil
				changed = true
			}
			nextBots[i] = b
		}
		if changed {
			sortBots(nextBots)
			s.Bots.Set(nextBots)
		}
	})
	_ = s.SetSectionCollapsed(sectionID, false)
}

// --- Bot Section & Sidebar Organization Actions (PRD v1.6 / V4.5) ---

func (s *AppState) ListBotSections(ctx context.Context) ([]protocol.BotSectionDTO, error) {
	sections, err := s.Client.ListBotSections(ctx)
	if err != nil {
		return nil, err
	}
	s.replaceBotSectionsLocal(sections)
	return sections, nil
}

func (s *AppState) CreateBotSection(ctx context.Context, name string) (protocol.BotSectionDTO, error) {
	sec, err := s.Client.CreateBotSection(ctx, protocol.CreateBotSectionRequest{Name: strings.TrimSpace(name)})
	if err != nil {
		return protocol.BotSectionDTO{}, err
	}
	s.mu.Lock()
	delete(s.deletedSections, sec.ID)
	s.mu.Unlock()
	s.upsertBotSectionLocal(sec)
	return sec, nil
}

// CreateBotSectionAndMoveBot creates a new section and immediately moves botID into it.
func (s *AppState) CreateBotSectionAndMoveBot(ctx context.Context, name, botID string) (protocol.BotSectionDTO, error) {
	sec, err := s.CreateBotSection(ctx, name)
	if err != nil {
		return protocol.BotSectionDTO{}, err
	}
	if strings.TrimSpace(botID) != "" {
		secID := sec.ID
		if _, moveErr := s.OrganizeBot(ctx, botID, protocol.OrganizeBotRequest{SectionID: &secID}); moveErr != nil {
			return sec, moveErr
		}
	}
	return sec, nil
}

func (s *AppState) UpdateBotSection(ctx context.Context, sectionID string, req protocol.UpdateBotSectionRequest) (protocol.BotSectionDTO, error) {
	sec, err := s.Client.UpdateBotSection(ctx, sectionID, req)
	if err != nil {
		return protocol.BotSectionDTO{}, err
	}
	s.upsertBotSectionLocal(sec)
	return sec, nil
}

func (s *AppState) DeleteBotSection(ctx context.Context, sectionID string) (protocol.DeleteBotSectionResponse, error) {
	resp, err := s.Client.DeleteBotSection(ctx, sectionID)
	if err != nil {
		return protocol.DeleteBotSectionResponse{}, err
	}
	s.removeBotSectionLocal(sectionID)
	return resp, nil
}

func (s *AppState) ReorderBotSections(ctx context.Context, sectionIDs []string) ([]protocol.BotSectionDTO, error) {
	sections, err := s.Client.ReorderBotSections(ctx, sectionIDs)
	if err != nil {
		return nil, err
	}
	s.replaceBotSectionsLocal(sections)
	return sections, nil
}

// MarkBotRead idempotently clears unread state for botID without changing SelectedBotID.
func (s *AppState) MarkBotRead(ctx context.Context, botID string) (protocol.BotDTO, error) {
	var seq int64
	if b := s.findBot(botID); b != nil {
		seq = b.LastMessageSeq
	}
	updated, err := s.Client.MarkBotRead(ctx, botID, seq)
	if err != nil {
		return protocol.BotDTO{}, err
	}
	s.upsertBotLocal(updated)
	return updated, nil
}

// IsLatestOrganize reports whether seq is still the latest authoritative OrganizeBot sequence.
func (s *AppState) IsLatestOrganize(seq uint64) bool {
	s.mu.RLock()
	latest := s.organizeSeq == seq
	s.mu.RUnlock()
	return latest
}

// EnqueueOrganizeBot synchronously applies an in-memory-only optimistic organize preview
// (never writing SQLite prior to server confirmation) and appends POST /v1/bots/{id}/organize
// onto the single-user strictly FIFO botMutationQueue (shared with EnqueueUpdateBot so rapid
// drag-reorder, sidebar context-menu pin/move, and Inspector PATCHes never overlap or reorder).
// Fails fast in offline mode without mutating state or SQLite.
func (s *AppState) EnqueueOrganizeBot(
	ctx context.Context,
	botID string,
	req protocol.OrganizeBotRequest,
	onDone func(seq uint64, resp protocol.OrganizeBotResponse, latest bool, err error),
) (uint64, error) {
	seq, _, err := s.enqueueBotOrganize(ctx, botID, req, false, onDone)
	return seq, err
}

// OrganizeBot enqueues POST /v1/bots/{id}/organize onto the single-user strict FIFO queue
// and waits for completion (or ctx cancellation). On HTTP failure, cleanly rolls back the
// optimistic in-memory state without polluting SQLite and remains retryable.
func (s *AppState) OrganizeBot(ctx context.Context, botID string, req protocol.OrganizeBotRequest) (protocol.OrganizeBotResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	_, doneCh, err := s.enqueueBotOrganize(ctx, botID, req, true, nil)
	if err != nil {
		return protocol.OrganizeBotResponse{}, err
	}
	select {
	case res := <-doneCh:
		return res.resp, res.err
	case <-ctx.Done():
		return protocol.OrganizeBotResponse{}, ctx.Err()
	}
}

func applyOptimisticOrganize(bots []protocol.BotDTO, botID string, req protocol.OrganizeBotRequest) []protocol.BotDTO {
	out := make([]protocol.BotDTO, len(bots))
	copy(out, bots)
	targetIdx := -1
	for i := range out {
		if out[i].ID == botID {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		return out
	}

	b := out[targetIdx]
	if req.IsPinned != nil {
		b.IsPinned = *req.IsPinned
	}
	if req.ClearSection != nil && *req.ClearSection {
		b.SectionID = nil
	} else if req.SectionID != nil {
		id := strings.TrimSpace(*req.SectionID)
		if id == "" {
			b.SectionID = nil
		} else {
			b.SectionID = &id
		}
	}
	out[targetIdx] = b

	sameZone := func(a, c protocol.BotDTO) bool {
		if a.IsPinned != c.IsPinned {
			return false
		}
		if a.IsPinned {
			return true
		}
		sa, sc := "", ""
		if a.SectionID != nil {
			sa = *a.SectionID
		}
		if c.SectionID != nil {
			sc = *c.SectionID
		}
		return sa == sc
	}

	// Build ordered IDs for target zone.
	var zoneIDs []string
	if len(req.OrderedBotIDs) > 0 {
		seen := make(map[string]bool, len(req.OrderedBotIDs))
		for _, id := range req.OrderedBotIDs {
			if !seen[id] {
				seen[id] = true
				zoneIDs = append(zoneIDs, id)
			}
		}
		for _, item := range out {
			if sameZone(item, b) && !seen[item.ID] {
				zoneIDs = append(zoneIDs, item.ID)
			}
		}
	} else {
		for _, item := range out {
			if item.ID != botID && sameZone(item, b) {
				zoneIDs = append(zoneIDs, item.ID)
			}
		}
		pos := len(zoneIDs)
		if req.TargetIndex != nil {
			pos = *req.TargetIndex
			if pos < 0 {
				pos = 0
			}
			if pos > len(zoneIDs) {
				pos = len(zoneIDs)
			}
		}
		zoneIDs = append(zoneIDs, "")
		copy(zoneIDs[pos+1:], zoneIDs[pos:])
		zoneIDs[pos] = botID
	}

	rank := make(map[string]int, len(zoneIDs))
	for i, id := range zoneIDs {
		rank[id] = i
	}
	for i := range out {
		if r, ok := rank[out[i].ID]; ok {
			if b.IsPinned {
				out[i].PinnedOrder = r
			} else {
				out[i].SortOrder = r
			}
		}
	}
	sortBots(out)
	return out
}

func (s *AppState) CreateBot(ctx context.Context, req protocol.CreateBotRequest) (protocol.BotDTO, error) {
	bot, err := s.Client.CreateBot(ctx, req)
	if err != nil {
		return protocol.BotDTO{}, err
	}
	s.mu.Lock()
	delete(s.deletedBots, bot.ID)
	s.mu.Unlock()
	s.upsertBotLocal(bot)
	_ = s.SelectBot(ctx, bot.ID)
	return bot, nil
}

type botMutationKind uint8

const (
	botMutUpdate botMutationKind = iota
	botMutOrganize
)

type botUpdateResult struct {
	bot    protocol.BotDTO
	latest bool
	err    error
}

type botOrganizeResult struct {
	resp   protocol.OrganizeBotResponse
	latest bool
	err    error
}

type botMutationTask struct {
	kind       botMutationKind
	ctx        context.Context
	botID      string
	botSeq     uint64
	orgSeq     uint64
	updateReq  protocol.UpdateBotRequest
	orgReq     protocol.OrganizeBotRequest
	snapshot   []protocol.BotDTO
	hasSnap    bool
	updateCh   chan botUpdateResult
	orgCh      chan botOrganizeResult
	onUpdate   func(seq uint64, saved protocol.BotDTO, latest bool, err error)
	onOrganize func(seq uint64, resp protocol.OrganizeBotResponse, latest bool, err error)
}

type botMutationQueue struct {
	tasks   []*botMutationTask
	running bool
}

// IsLatestBotUpdate reports whether seq is still the latest authoritative bot mutation sequence for botID.
func (s *AppState) IsLatestBotUpdate(botID string, seq uint64) bool {
	s.mu.RLock()
	latest := s.botUpdateSeq[botID] == seq
	s.mu.RUnlock()
	return latest
}

// EnqueueUpdateBot synchronously appends a bot PATCH to the single-user strictly FIFO serialized
// botMutationQueue (shared with EnqueueOrganizeBot) under a single authoritative monotonic sequence
// number and executes queued mutations strictly one-by-one.
func (s *AppState) EnqueueUpdateBot(
	ctx context.Context,
	botID string,
	req protocol.UpdateBotRequest,
	onDone func(seq uint64, saved protocol.BotDTO, latest bool, err error),
) uint64 {
	seq, _ := s.enqueueBotUpdate(ctx, botID, req, false, onDone)
	return seq
}

func (s *AppState) enqueueBotUpdate(
	ctx context.Context,
	botID string,
	req protocol.UpdateBotRequest,
	wantChan bool,
	onDone func(seq uint64, saved protocol.BotDTO, latest bool, err error),
) (uint64, <-chan botUpdateResult) {
	var doneCh chan botUpdateResult
	if wantChan {
		doneCh = make(chan botUpdateResult, 1)
	}
	s.mu.Lock()
	if s.botUpdateSeq == nil {
		s.botUpdateSeq = make(map[string]uint64)
		s.botLoadSeq = make(map[string]uint64)
	}
	if s.botMutQueue == nil {
		s.botMutQueue = &botMutationQueue{}
	}
	s.botUpdateSeq[botID]++
	seq := s.botUpdateSeq[botID]
	task := &botMutationTask{
		kind:      botMutUpdate,
		ctx:       ctx,
		botID:     botID,
		botSeq:    seq,
		updateReq: req,
		updateCh:  doneCh,
		onUpdate:  onDone,
	}
	q := s.botMutQueue
	q.tasks = append(q.tasks, task)
	startWorker := !q.running
	if startWorker {
		q.running = true
	}
	s.mu.Unlock()

	if startWorker {
		go s.drainBotMutationQueue(q)
	}
	return seq, doneCh
}

func (s *AppState) enqueueBotOrganize(
	ctx context.Context,
	botID string,
	req protocol.OrganizeBotRequest,
	wantChan bool,
	onDone func(seq uint64, resp protocol.OrganizeBotResponse, latest bool, err error),
) (uint64, <-chan botOrganizeResult, error) {
	if s.isOffline() {
		err := errors.New(T("err.offline_readonly"))
		s.toast(T("chat.organize_unsaved_title"), err.Error(), "error")
		if onDone != nil {
			onDone(0, protocol.OrganizeBotResponse{}, true, err)
		}
		return 0, nil, err
	}

	var doneCh chan botOrganizeResult
	if wantChan {
		doneCh = make(chan botOrganizeResult, 1)
	}

	s.mu.Lock()
	if s.botUpdateSeq == nil {
		s.botUpdateSeq = make(map[string]uint64)
		s.botLoadSeq = make(map[string]uint64)
	}
	if s.botMutQueue == nil {
		s.botMutQueue = &botMutationQueue{}
	}
	s.organizeSeq++
	orgSeq := s.organizeSeq
	s.botUpdateSeq[botID]++
	botSeq := s.botUpdateSeq[botID]

	snapshot := append([]protocol.BotDTO(nil), s.cachedBots...)
	hasSnap := len(snapshot) > 0
	var optimistic []protocol.BotDTO
	if hasSnap {
		optimistic = applyOptimisticOrganize(snapshot, botID, req)
		s.cachedBots = append([]protocol.BotDTO(nil), optimistic...)
	}

	task := &botMutationTask{
		kind:       botMutOrganize,
		ctx:        ctx,
		botID:      botID,
		botSeq:     botSeq,
		orgSeq:     orgSeq,
		orgReq:     req,
		snapshot:   snapshot,
		hasSnap:    hasSnap,
		orgCh:      doneCh,
		onOrganize: onDone,
	}
	q := s.botMutQueue
	q.tasks = append(q.tasks, task)
	startWorker := !q.running
	if startWorker {
		q.running = true
	}
	s.mu.Unlock()

	if hasSnap {
		uiOpt := append([]protocol.BotDTO(nil), optimistic...)
		s.dispatch(func() {
			s.Bots.Set(uiOpt)
		})
	}

	if startWorker {
		go s.drainBotMutationQueue(q)
	}
	return orgSeq, doneCh, nil
}

func (s *AppState) drainBotMutationQueue(q *botMutationQueue) {
	for {
		s.mu.Lock()
		if len(q.tasks) == 0 {
			q.running = false
			s.mu.Unlock()
			return
		}
		task := q.tasks[0]
		q.tasks[0] = nil
		q.tasks = q.tasks[1:]
		bgCtx := s.bgCtx
		s.mu.Unlock()

		reqCtx := task.ctx
		var (
			cancel context.CancelFunc
			stop   func() bool
		)
		if reqCtx == nil {
			reqCtx = bgCtx
		}
		if reqCtx == nil {
			reqCtx = context.Background()
		}
		if bgCtx != nil && reqCtx != bgCtx {
			if bgCtx.Err() != nil {
				reqCtx = bgCtx
			} else {
				reqCtx, cancel = context.WithCancel(reqCtx)
				stop = context.AfterFunc(bgCtx, cancel)
			}
		}

		switch task.kind {
		case botMutUpdate:
			s.executeBotUpdateTask(reqCtx, q, task)
		case botMutOrganize:
			s.executeBotOrganizeTask(reqCtx, q, task)
		}

		if stop != nil {
			stop()
		}
		if cancel != nil {
			cancel()
		}
	}
}

func (s *AppState) executeBotUpdateTask(reqCtx context.Context, q *botMutationQueue, task *botMutationTask) {
	var (
		bot protocol.BotDTO
		err error
	)
	if reqCtx.Err() != nil {
		err = reqCtx.Err()
	} else {
		bot, err = s.Client.UpdateBot(reqCtx, task.botID, task.updateReq)
	}

	s.mu.RLock()
	latest := task.botSeq == s.botUpdateSeq[task.botID]
	deleted := s.deletedBots[task.botID]
	s.mu.RUnlock()

	if err == nil && !deleted {
		bot = normalizeBotDTO(bot)
		if latest {
			s.upsertCachedBot(bot)
			s.dispatch(func() {
				list := append([]protocol.BotDTO(nil), s.Bots.Peek()...)
				found := false
				for i := range list {
					if list[i].ID == bot.ID {
						list[i] = bot
						found = true
						break
					}
				}
				if !found {
					list = append(list, bot)
				}
				sortBots(list)
				s.Bots.Set(list)
				s.emitTotalUnread(list)
			})
		} else {
			// A newer OrganizeBot is queued behind us; patch its fallback snapshot so a rollback
			// on that later OrganizeBot never loses our server-confirmed bot fields.
			s.mu.Lock()
			for _, pending := range q.tasks {
				if pending.kind == botMutOrganize && pending.hasSnap {
					updatedSnap := append([]protocol.BotDTO(nil), pending.snapshot...)
					for i := range updatedSnap {
						if updatedSnap[i].ID == bot.ID {
							updatedSnap[i] = bot
							sortBots(updatedSnap)
							pending.snapshot = updatedSnap
							break
						}
					}
					break
				}
			}
			s.mu.Unlock()
		}
	}
	if task.onUpdate != nil {
		task.onUpdate(task.botSeq, bot, latest, err)
	}
	if err == nil && !deleted {
		// Persist to SQLite after queueing UI callbacks so observers waiting on SQLite
		// persistence are guaranteed that UI updates & onDone callbacks are already queued.
		uid := bot.UserID
		if uid == "" {
			uid = s.currentUserID()
		}
		if uid != "" && s.Store != nil {
			_ = s.Store.UpsertBot(uid, bot)
		}
	}
	if task.updateCh != nil {
		task.updateCh <- botUpdateResult{bot: bot, latest: latest, err: err}
		close(task.updateCh)
	}
}

func (s *AppState) filterDeletedBotsLocked(bots []protocol.BotDTO) []protocol.BotDTO {
	if (len(s.deletedBots) == 0 && len(s.deletedSections) == 0) || len(bots) == 0 {
		return append([]protocol.BotDTO(nil), bots...)
	}
	out := make([]protocol.BotDTO, 0, len(bots))
	for _, b := range bots {
		if s.deletedBots[b.ID] {
			continue
		}
		if b.SectionID != nil && s.deletedSections[*b.SectionID] {
			b.SectionID = nil
		}
		out = append(out, b)
	}
	return out
}

func (s *AppState) executeBotOrganizeTask(reqCtx context.Context, q *botMutationQueue, task *botMutationTask) {
	var (
		resp protocol.OrganizeBotResponse
		err  error
	)
	if reqCtx.Err() != nil {
		err = reqCtx.Err()
	} else {
		resp, err = s.Client.OrganizeBot(reqCtx, task.botID, task.orgReq)
	}

	if err != nil {
		var rollbackSnap []protocol.BotDTO
		shouldRollback := false
		s.mu.Lock()
		latestOrg := task.orgSeq == s.organizeSeq
		latestBot := task.botSeq == s.botUpdateSeq[task.botID]
		latest := latestOrg && latestBot
		if task.hasSnap {
			cleanSnap := s.filterDeletedBotsLocked(task.snapshot)
			if latestOrg {
				// Roll back whenever no newer OrganizeBot superseded this optimistic layout
				// (even if a botMutUpdate is queued behind us, since UpdateBot carries no organize snapshot).
				s.cachedBots = append([]protocol.BotDTO(nil), cleanSnap...)
				rollbackSnap = cleanSnap
				shouldRollback = true
			} else {
				// Propagate our pre-op confirmed snapshot to the next pending OrganizeBot task
				// so chained failures roll back cleanly to the last server-confirmed state.
				for _, pending := range q.tasks {
					if pending.kind == botMutOrganize {
						pending.snapshot = append([]protocol.BotDTO(nil), cleanSnap...)
						pending.hasSnap = true
						break
					}
				}
			}
		}
		s.mu.Unlock()

		if shouldRollback {
			uiSnap := append([]protocol.BotDTO(nil), rollbackSnap...)
			s.dispatch(func() {
				s.Bots.Set(uiSnap)
			})
		}
		s.toast(T("chat.organize_unsaved_title"), Tf("chat.organize_retry_later", LocalizeError(ActiveLang(), err)), "error")
		if task.onOrganize != nil {
			task.onOrganize(task.orgSeq, protocol.OrganizeBotResponse{}, latest, err)
		}
		if task.orgCh != nil {
			task.orgCh <- botOrganizeResult{latest: latest, err: err}
			close(task.orgCh)
		}
		return
	}

	var normBots []protocol.BotDTO
	if len(resp.Bots) > 0 {
		normBots = make([]protocol.BotDTO, len(resp.Bots))
		for i, b := range resp.Bots {
			normBots[i] = normalizeBotDTO(b)
		}
		sortBots(normBots)
		resp.Bots = normBots
	}
	if resp.Bot.ID != "" {
		resp.Bot = normalizeBotDTO(resp.Bot)
	}

	s.mu.Lock()
	latestOrg := task.orgSeq == s.organizeSeq
	latestBot := task.botSeq == s.botUpdateSeq[task.botID]
	latest := latestOrg && latestBot
	cleanNormBots := s.filterDeletedBotsLocked(normBots)
	botDeleted := resp.Bot.ID != "" && s.deletedBots[resp.Bot.ID]
	if !latestOrg {
		// Propagate server-confirmed state to the next queued OrganizeBot's rollback snapshot.
		var confirmed []protocol.BotDTO
		if len(cleanNormBots) > 0 {
			confirmed = cleanNormBots
		} else if resp.Bot.ID != "" && !botDeleted && task.hasSnap {
			confirmed = s.filterDeletedBotsLocked(task.snapshot)
			found := false
			for i := range confirmed {
				if confirmed[i].ID == resp.Bot.ID {
					confirmed[i] = resp.Bot
					found = true
					break
				}
			}
			if !found {
				confirmed = append(confirmed, resp.Bot)
			}
			sortBots(confirmed)
		}
		if len(confirmed) > 0 {
			for _, pending := range q.tasks {
				if pending.kind == botMutOrganize {
					pending.snapshot = append([]protocol.BotDTO(nil), confirmed...)
					pending.hasSnap = true
					break
				}
			}
		}
	}
	s.mu.Unlock()

	if latestOrg {
		if len(cleanNormBots) > 0 {
			s.setCachedBots(cleanNormBots)
			uiBots := append([]protocol.BotDTO(nil), cleanNormBots...)
			preservePreview := !latestBot
			targetID := task.botID
			s.dispatch(func() {
				if preservePreview {
					// A newer UpdateBot for targetID is queued behind us; preserve its local preview
					// name/icon/color while applying server-confirmed organization fields to avoid flicker.
					cur := s.Bots.Peek()
					for _, prev := range cur {
						if prev.ID == targetID {
							for i := range uiBots {
								if uiBots[i].ID == targetID {
									uiBots[i].Name = prev.Name
									uiBots[i].AvatarIcon = prev.AvatarIcon
									uiBots[i].AvatarColor = prev.AvatarColor
									break
								}
							}
							break
						}
					}
				}
				s.Bots.Set(uiBots)
				s.emitTotalUnread(uiBots)
			})
		} else if resp.Bot.ID != "" && !botDeleted {
			bot := resp.Bot
			s.upsertCachedBot(bot)
			preservePreview := !latestBot
			s.dispatch(func() {
				list := append([]protocol.BotDTO(nil), s.Bots.Peek()...)
				found := false
				for i := range list {
					if list[i].ID == bot.ID {
						merged := bot
						if preservePreview {
							merged.Name = list[i].Name
							merged.AvatarIcon = list[i].AvatarIcon
							merged.AvatarColor = list[i].AvatarColor
						}
						list[i] = merged
						found = true
						break
					}
				}
				if !found {
					list = append(list, bot)
				}
				sortBots(list)
				s.Bots.Set(list)
				s.emitTotalUnread(list)
			})
		}
	}

	if task.onOrganize != nil {
		task.onOrganize(task.orgSeq, resp, latest, nil)
	}

	// Persist to SQLite AFTER queueing UI updates & callbacks (same guarantee as UpdateBot).
	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		if len(cleanNormBots) > 0 {
			_ = s.Store.ReplaceBots(uid, cleanNormBots)
		} else if resp.Bot.ID != "" && !botDeleted {
			_ = s.Store.UpsertBot(uid, resp.Bot)
		}
	}

	if task.orgCh != nil {
		task.orgCh <- botOrganizeResult{resp: resp, latest: latest, err: nil}
		close(task.orgCh)
	}
}

func (s *AppState) UpdateBot(ctx context.Context, botID string, req protocol.UpdateBotRequest) (protocol.BotDTO, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	_, doneCh := s.enqueueBotUpdate(ctx, botID, req, true, nil)
	select {
	case res := <-doneCh:
		return res.bot, res.err
	case <-ctx.Done():
		return protocol.BotDTO{}, ctx.Err()
	}
}

func (s *AppState) removeBotLocal(ctx context.Context, botID string) {
	if botID == "" {
		return
	}
	s.mu.Lock()
	if s.deletedBots == nil {
		s.deletedBots = make(map[string]bool)
	}
	s.deletedBots[botID] = true
	if s.botMutQueue != nil {
		for _, pending := range s.botMutQueue.tasks {
			if pending != nil && pending.kind == botMutOrganize && pending.hasSnap {
				pending.snapshot = s.filterDeletedBotsLocked(pending.snapshot)
			}
		}
	}
	var activeCancel context.CancelFunc
	if r := s.activeRuns[botID]; r != nil {
		activeCancel = r.Cancel
	}
	s.clearBotAttachmentCacheLocked(botID)
	delete(s.cachedBotConnectors, botID)
	delete(s.cachedBotMCPServers, botID)
	delete(s.botMCPLoadInFlight, botID)
	delete(s.botMCPLoadSeq, botID)
	delete(s.botMCPLoadAppliedSeq, botID)
	delete(s.waitingUserBots, botID)
	delete(s.botFeedbackPulses, botID)
	nextWaiting := copyBoolMap(s.waitingUserBots)
	nextFeedback := cloneBotFeedbackMap(s.botFeedbackPulses)
	nextScheds := s.removeBotSchedulesLocked(botID)
	nextSchedMeta := CloneScheduleMetaMap(s.cachedScheduleMeta)
	nextSchedSends := CloneScheduledSendMap(s.cachedScheduledSends)
	s.mu.Unlock()
	if activeCancel != nil {
		activeCancel()
	}

	uid := s.currentUserID()
	if uid != "" {
		s.removeAttachmentDiskCache(uid, botID)
	}
	s.bumpAttachmentThumbVersion()
	if uid != "" && s.Store != nil {
		_ = s.Store.DeleteBot(uid, botID)
	}
	nextID, wasSelected := s.deleteCachedBot(botID)
	s.dispatch(func() {
		old := s.Bots.Peek()
		filtered := make([]protocol.BotDTO, 0, len(old))
		for _, b := range old {
			if b.ID != botID {
				filtered = append(filtered, b)
			}
		}
		s.Bots.Set(filtered)
		if s.BotWaitingUserIDs != nil {
			s.BotWaitingUserIDs.Set(nextWaiting)
		}
		if s.BotFeedback != nil {
			s.BotFeedback.Set(nextFeedback)
		}
		s.Schedules.Set(nextScheds)
		s.ScheduleMeta.Set(nextSchedMeta)
		s.BotScheduledSends.Set(nextSchedSends)
		s.emitTotalUnread(filtered)
		if s.SelectedBotID.Peek() == botID && nextID == "" {
			s.SelectedBotID.Set("")
			s.Messages.Set(nil)
		}
	})
	if wasSelected && nextID != "" {
		_ = s.SelectBot(ctx, nextID)
	}
	s.notifyBotDeleted(botID)
}

func (s *AppState) DeleteBot(ctx context.Context, botID string) error {
	if b := s.BotByID(botID); b != nil && b.IsDefault {
		return &APIError{
			StatusCode: 403,
			Code:       protocol.ErrDefaultBotProtected,
			Message:    T("chat.default_bot_protected"),
		}
	}
	authGen := s.currentAuthGen()
	uid := s.currentUserID()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	if err := s.Client.DeleteBot(reqCtx, botID); err != nil {
		return err
	}
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return context.Canceled
	}
	s.removeBotLocal(reqCtx, botID)
	return nil
}

// --- Messaging, Streaming, Stop, Retry, Pagination & Search ---

func (s *AppState) LoadOlderMessages(ctx context.Context, botID string) error {
	authGen := s.currentAuthGen()
	uid := s.currentUserID()
	oldest, ok := s.oldestCachedMessageSeq(botID)
	if !ok {
		if uid != "" && s.Store != nil {
			if cached, err := s.Store.ListMessages(uid, botID, 100); err == nil && len(cached) > 0 {
				oldest = cached[0].Seq
				ok = true
			}
		}
	}
	if !ok {
		return nil
	}
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	resp, err := s.Client.ListMessages(reqCtx, botID, ListMessagesOptions{
		BeforeSeq: &oldest,
		Limit:     50,
	})
	if err != nil {
		return err
	}
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return context.Canceled
	}
	if uid != "" && s.Store != nil {
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return context.Canceled
		}
		_ = s.Store.UpsertMessages(uid, resp.Messages)
	}
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return context.Canceled
	}
	bs := s.peekBotState(botID)
	if s.ledger != nil {
		olderMerged := s.ledger.ApplyOlderPage(botID, resp.Messages)
		s.setCachedBotMessages(botID, olderMerged)
		s.setCachedMessagesIfSelected(botID, olderMerged)
	} else {
		s.mergeCachedBotMessages(botID, resp.Messages)
		s.mergeCachedMessagesIfSelected(botID, resp.Messages)
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return
		}
		if bs != nil {
			bs.Messages.Set(mergeMessagesBySeq(resp.Messages, bs.Messages.Peek()))
			bs.HasMoreBefore.Set(resp.HasMoreBefore)
		}
		if s.SelectedBotID.Peek() == botID {
			merged := mergeMessagesBySeq(resp.Messages, s.Messages.Peek())
			s.Messages.Set(merged)
			s.HasMoreBefore.Set(resp.HasMoreBefore)
		}
	})
	return nil
}

func (s *AppState) JumpToMessage(ctx context.Context, botID string, seq int64) error {
	if s.selectedBotID() != botID {
		s.setCachedSelectedBotID(botID)
		s.dispatch(func() { s.SelectedBotID.Set(botID) })
	}
	return s.JumpToMessageForBot(ctx, botID, seq)
}

// JumpToMessageForBot loads messages around seq for botID into its BotChatState
// (and mirrors to main window signals when SelectedBotID == botID) without switching SelectedBotID.
func (s *AppState) JumpToMessageForBot(ctx context.Context, botID string, seq int64) error {
	authGen := s.currentAuthGen()
	uid := s.currentUserID()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}

	fetchStartedAt := time.Now()
	resp, err := s.Client.ListMessages(reqCtx, botID, ListMessagesOptions{
		AroundSeq: &seq,
		Limit:     50,
	})
	if err != nil {
		return err
	}
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return context.Canceled
	}

	reconciled := s.reconcileLoadedMessagesAt(botID, resp.Messages, fetchStartedAt)
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return context.Canceled
	}
	if uid != "" && s.Store != nil {
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return context.Canceled
		}
		_ = s.Store.UpsertMessages(uid, reconciled)
	}
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return context.Canceled
	}
	bs := s.BotState(botID)
	s.setCachedBotMessages(botID, reconciled)
	s.setCachedMessagesIfSelected(botID, reconciled)
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return
		}
		if bs != nil {
			bs.Messages.Set(reconciled)
			bs.HasMoreBefore.Set(resp.HasMoreBefore)
			bs.HasMoreAfter.Set(resp.HasMoreAfter)
			bs.HighlightedSeq.Set(seq)
		}
		if s.SelectedBotID.Peek() == botID {
			s.Messages.Set(reconciled)
			s.HasMoreBefore.Set(resp.HasMoreBefore)
			s.HasMoreAfter.Set(resp.HasMoreAfter)
			s.HighlightedSeq.Set(seq)
		}
	})
	return nil
}

func (s *AppState) SendMessage(ctx context.Context, botID, content string, replyToID *string) (protocol.SendMessageResponse, error) {
	return s.SendMessageWithAttachments(ctx, botID, content, replyToID, nil)
}

// SendMessageWithAttachments sends a chat message with optional V2.1 attachment_ids (up to 5).
// Allows empty content when at least one attachment_id is provided.
func (s *AppState) SendMessageWithAttachments(ctx context.Context, botID, content string, replyToID *string, attachmentIDs []string) (protocol.SendMessageResponse, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" && len(attachmentIDs) == 0 {
		return protocol.SendMessageResponse{}, errors.New(T("chat.message_empty"))
	}
	if len(attachmentIDs) > protocol.MaxAttachmentsPerMessage {
		return protocol.SendMessageResponse{}, errors.New(MaxAttachmentsExceededText())
	}
	if s.ActiveRunForBot(botID) != nil {
		return protocol.SendMessageResponse{}, &APIError{
			StatusCode: 409,
			Code:       protocol.ErrBotBusy,
			Message:    T("chat.bot_busy_detail"),
		}
	}

	authGen := s.currentAuthGen()
	uid := s.currentUserID()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.SendMessageResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}

	resp, err := s.Client.SendMessage(reqCtx, botID, protocol.SendMessageRequest{
		ClientMsgID:      uuid.NewString(),
		Content:          trimmed,
		ReplyToMessageID: replyToID,
		AttachmentIDs:    attachmentIDs,
		ClientInstanceID: s.ClientInstanceID(),
	})
	if err != nil {
		return protocol.SendMessageResponse{}, err
	}
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return protocol.SendMessageResponse{}, context.Canceled
	}

	// Invalidate any earlier in-flight LoadBotConversation snapshot for this bot so it cannot overwrite the newly sent turn.
	s.nextBotLoadSeq(botID)
	s.clearTurnFailure(resp.UserMessage.ID)
	s.setRetryable(resp.UserMessage.ID, false)

	// V2.11 placeholder-free mode: only append AssistantMessage when the server actually returned one.
	newBatch := []protocol.MessageDTO{resp.UserMessage}
	if resp.HasAssistantMessage() {
		newBatch = append(newBatch, resp.AssistantMessage)
	}

	if uid != "" && s.Store != nil {
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return protocol.SendMessageResponse{}, context.Canceled
		}
		_ = s.Store.UpsertMessages(uid, newBatch)
		_ = s.Store.SaveDraft(uid, botID, LocalDraft{})
	}
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return protocol.SendMessageResponse{}, context.Canceled
	}
	bs := s.peekBotState(botID)
	s.mergeCachedBotMessages(botID, newBatch)
	s.mergeCachedMessagesIfSelected(botID, newBatch)
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return
		}
		if bs != nil {
			bs.ComposerText.Set("")
			bs.QuoteTarget.Set(nil)
			bs.Messages.Set(mergeMessagesBySeq(bs.Messages.Peek(), newBatch))
		}
		if s.SelectedBotID.Peek() == botID {
			s.ComposerText.Set("")
			s.QuoteTarget.Set(nil)
			s.Messages.Set(mergeMessagesBySeq(s.Messages.Peek(), newBatch))
		}
	})

	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return protocol.SendMessageResponse{}, context.Canceled
	}
	s.AttachRunStream(botID, resp.RunID, resp.UserMessage.ID, resp.AssistantMessageID())
	return resp, nil
}

// SendMessageWithEphemeralContext sends a QuickChat turn carrying optional memory-only
// desktop context (app/title/URL/selected text/screenshot). Unlike SendMessageWithAttachments,
// it preserves any unsent draft in the main window composer while seamlessly appending the turn
// into the bot's continuous timeline and attaching the shared SSE stream.
func (s *AppState) SendMessageWithEphemeralContext(ctx context.Context, botID, content string, ephemeral *protocol.EphemeralContextDTO) (protocol.SendMessageResponse, error) {
	trimmed := strings.TrimSpace(content)
	hasScreenshot := ephemeral != nil && strings.TrimSpace(ephemeral.ScreenshotBase64) != ""
	if trimmed == "" && !hasScreenshot {
		return protocol.SendMessageResponse{}, errors.New(T("chat.message_empty"))
	}
	if s.ActiveRunForBot(botID) != nil {
		return protocol.SendMessageResponse{}, &APIError{
			StatusCode: 409,
			Code:       protocol.ErrBotBusy,
			Message:    T("chat.bot_busy_detail"),
		}
	}

	authGen := s.currentAuthGen()
	uid := s.currentUserID()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.SendMessageResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}

	resp, err := s.Client.SendMessage(reqCtx, botID, protocol.SendMessageRequest{
		ClientMsgID:      uuid.NewString(),
		Content:          trimmed,
		ClientInstanceID: s.ClientInstanceID(),
		EphemeralContext: ephemeral,
	})
	if err != nil {
		return protocol.SendMessageResponse{}, err
	}
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return protocol.SendMessageResponse{}, context.Canceled
	}

	s.nextBotLoadSeq(botID)
	s.clearTurnFailure(resp.UserMessage.ID)
	s.setRetryable(resp.UserMessage.ID, false)

	newBatch := []protocol.MessageDTO{resp.UserMessage}
	if resp.HasAssistantMessage() {
		newBatch = append(newBatch, resp.AssistantMessage)
	}

	if uid != "" && s.Store != nil {
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return protocol.SendMessageResponse{}, context.Canceled
		}
		_ = s.Store.UpsertMessages(uid, newBatch)
	}
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return protocol.SendMessageResponse{}, context.Canceled
	}
	bs := s.peekBotState(botID)
	s.mergeCachedBotMessages(botID, newBatch)
	s.mergeCachedMessagesIfSelected(botID, newBatch)
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return
		}
		if bs != nil {
			bs.Messages.Set(mergeMessagesBySeq(bs.Messages.Peek(), newBatch))
		}
		if s.SelectedBotID.Peek() == botID {
			s.Messages.Set(mergeMessagesBySeq(s.Messages.Peek(), newBatch))
		}
	})

	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return protocol.SendMessageResponse{}, context.Canceled
	}
	s.AttachRunStream(botID, resp.RunID, resp.UserMessage.ID, resp.AssistantMessageID())
	return resp, nil
}

func collectFailedAssistantForTurn(list []protocol.MessageDTO, userMsg protocol.MessageDTO, newAsstID string) []protocol.MessageDTO {
	var out []protocol.MessageDTO
	for _, m := range list {
		if m.Role != protocol.MessageRoleAssistant || m.ID == newAsstID {
			continue
		}
		// V2.11: supersede ALL assistant bubbles/carriers anchored to this userMsg (including completed partial bubbles).
		// Legacy fallback (ParentUserMessageID == nil): only supersede failed assistant rows after userMsg.Seq.
		belongsToTurn := false
		if m.ParentUserMessageID != nil && *m.ParentUserMessageID != "" {
			belongsToTurn = *m.ParentUserMessageID == userMsg.ID
		} else if m.Status == protocol.MessageStatusFailed && m.Seq >= userMsg.Seq {
			belongsToTurn = true
		}
		if !belongsToTurn {
			continue
		}
		sup := m
		sup.Status = protocol.MessageStatusSuperseded
		out = append(out, sup)
	}
	return out
}

func buildSupersededStubs(botID string, ids []string, excludeID string) []protocol.MessageDTO {
	if len(ids) == 0 {
		return nil
	}
	out := make([]protocol.MessageDTO, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || id == excludeID {
			continue
		}
		out = append(out, protocol.MessageDTO{
			ID:     id,
			BotID:  botID,
			Role:   protocol.MessageRoleAssistant,
			Status: protocol.MessageStatusSuperseded,
		})
	}
	return out
}

func (s *AppState) RetryUserMessage(ctx context.Context, botID string, userMsg protocol.MessageDTO) (protocol.SendMessageResponse, error) {
	if s.ActiveRunForBot(botID) != nil {
		return protocol.SendMessageResponse{}, &APIError{
			StatusCode: 409,
			Code:       protocol.ErrBotBusy,
			Message:    T("chat.bot_busy_detail"),
		}
	}
	authGen := s.currentAuthGen()
	uid := s.currentUserID()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.SendMessageResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}

	prevRL, hadRL := s.RateLimitFailureFor(userMsg.ID)
	prevTF, hadTF := s.TurnFailureFor(userMsg.ID)
	prevRetryable := s.RetryableMsgIDs.Peek()[userMsg.ID]
	s.setRetryable(userMsg.ID, false)
	s.clearRateLimitFailure(userMsg.ID)
	s.clearTurnFailure(userMsg.ID)
	resp, err := s.Client.RetryMessage(reqCtx, botID, userMsg.ID)
	if err != nil {
		if s.isCurrentAuthGen(authGen) && s.currentUserID() == uid {
			if prevRetryable || !hadTF {
				s.setRetryable(userMsg.ID, true)
			}
			if hadRL {
				s.setRateLimitFailure(prevRL)
			}
			if hadTF {
				s.setTurnFailure(prevTF)
			}
		}
		return protocol.SendMessageResponse{}, err
	}
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return protocol.SendMessageResponse{}, context.Canceled
	}

	// Invalidate any earlier in-flight LoadBotConversation snapshot for this bot.
	s.nextBotLoadSeq(botID)

	newAsstID := resp.AssistantMessageID()
	serverSuperseded := buildSupersededStubs(botID, resp.SupersededMessageIDs, newAsstID)
	freshMsgs := []protocol.MessageDTO{resp.UserMessage}
	if resp.HasAssistantMessage() {
		freshMsgs = append(freshMsgs, resp.AssistantMessage)
	}

	collectUniqueIDs := func(lists ...[]protocol.MessageDTO) []string {
		seen := make(map[string]struct{})
		var out []string
		for _, list := range lists {
			for _, m := range list {
				if m.ID == "" || m.ID == newAsstID {
					continue
				}
				if _, dup := seen[m.ID]; dup {
					continue
				}
				seen[m.ID] = struct{}{}
				out = append(out, m.ID)
			}
		}
		return out
	}

	// Mark all prior assistant bubbles & carriers for this user turn as superseded immediately
	// in SQLite, MessageLedger, and active UI timelines while keeping userMsg's ID/Seq intact.
	var storeSuperseded []protocol.MessageDTO
	if uid != "" && s.Store != nil {
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return protocol.SendMessageResponse{}, context.Canceled
		}
		if cached, listErr := s.Store.ListMessages(uid, botID, 200); listErr == nil {
			storeSuperseded = collectFailedAssistantForTurn(cached, userMsg, newAsstID)
		}
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return protocol.SendMessageResponse{}, context.Canceled
		}
		supIDs := collectUniqueIDs(serverSuperseded, storeSuperseded)
		if len(supIDs) > 0 {
			_ = s.Store.DeleteMessages(uid, supIDs)
		}
		_ = s.Store.UpsertMessages(uid, freshMsgs)
	}
	bs := s.peekBotState(botID)
	s.mu.Lock()
	if s.authGen != authGen || s.cachedUserID != uid {
		s.mu.Unlock()
		return protocol.SendMessageResponse{}, context.Canceled
	}
	if s.cachedBotMessages == nil {
		s.cachedBotMessages = make(map[string][]protocol.MessageDTO)
	}
	botSuperseded := collectFailedAssistantForTurn(s.cachedBotMessages[botID], userMsg, newAsstID)
	allSupIDs := collectUniqueIDs(serverSuperseded, storeSuperseded, botSuperseded)
	if s.ledger != nil {
		// Write fresh messages first, then record tombstones so ApplyLiveWrite never clears tombstones.
		s.ledger.ApplyLiveWrite(botID, freshMsgs...)
		for _, supID := range allSupIDs {
			if newAsstID != "" {
				s.ledger.MarkPendingReplacement(botID, supID, newAsstID)
			}
			s.ledger.MarkTombstone(botID, supID)
		}
	}
	botBatch := make([]protocol.MessageDTO, 0, len(serverSuperseded)+len(storeSuperseded)+len(botSuperseded)+len(freshMsgs))
	botBatch = append(botBatch, serverSuperseded...)
	botBatch = append(botBatch, storeSuperseded...)
	botBatch = append(botBatch, botSuperseded...)
	botBatch = append(botBatch, freshMsgs...)
	s.cachedBotMessages[botID] = mergeMessagesBySeq(s.cachedBotMessages[botID], botBatch)
	if s.cachedSelectedBotID == botID {
		if s.cachedMessagesBotID != botID {
			s.cachedMessagesBotID = botID
			s.cachedMessages = nil
		}
		cachedSuperseded := collectFailedAssistantForTurn(s.cachedMessages, userMsg, newAsstID)
		cachedBatch := make([]protocol.MessageDTO, 0, len(serverSuperseded)+len(storeSuperseded)+len(cachedSuperseded)+len(freshMsgs))
		cachedBatch = append(cachedBatch, serverSuperseded...)
		cachedBatch = append(cachedBatch, storeSuperseded...)
		cachedBatch = append(cachedBatch, cachedSuperseded...)
		cachedBatch = append(cachedBatch, freshMsgs...)
		s.cachedMessages = mergeMessagesBySeq(s.cachedMessages, cachedBatch)
	}
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return
		}
		if bs != nil {
			cur := bs.Messages.Peek()
			uiSup := collectFailedAssistantForTurn(cur, userMsg, newAsstID)
			batch := make([]protocol.MessageDTO, 0, len(serverSuperseded)+len(storeSuperseded)+len(uiSup)+len(freshMsgs))
			batch = append(batch, serverSuperseded...)
			batch = append(batch, storeSuperseded...)
			batch = append(batch, uiSup...)
			batch = append(batch, freshMsgs...)
			bs.Messages.Set(mergeMessagesBySeq(cur, batch))
		}
		if s.SelectedBotID.Peek() != botID {
			return
		}
		cur := s.Messages.Peek()
		uiSuperseded := collectFailedAssistantForTurn(cur, userMsg, newAsstID)
		batch := make([]protocol.MessageDTO, 0, len(serverSuperseded)+len(storeSuperseded)+len(uiSuperseded)+len(freshMsgs))
		batch = append(batch, serverSuperseded...)
		batch = append(batch, storeSuperseded...)
		batch = append(batch, uiSuperseded...)
		batch = append(batch, freshMsgs...)
		s.Messages.Set(mergeMessagesBySeq(cur, batch))
	})
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return protocol.SendMessageResponse{}, context.Canceled
	}
	s.AttachRunStream(botID, resp.RunID, resp.UserMessage.ID, newAsstID)
	return resp, nil
}

func (s *AppState) stopGraceTimeout() time.Duration {
	s.mu.RLock()
	d := s.stopWaitTimeout
	s.mu.RUnlock()
	if d > 0 {
		return d
	}
	return 3 * time.Second
}

func (s *AppState) StopRun(ctx context.Context, botID string) (protocol.StopRunResponse, error) {
	run := s.ActiveRunForBot(botID)
	if run == nil {
		return protocol.StopRunResponse{}, nil
	}
	authGen := s.currentAuthGen()
	uid := s.currentUserID()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.StopRunResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	resp, err := s.Client.StopRun(reqCtx, run.RunID)
	if err != nil {
		return resp, err
	}
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return resp, context.Canceled
	}

	// Do NOT immediately cancel SSE; wait for server terminal stopped/done event
	// with a 3s fallback timeout so partial output never remains stuck in streaming state.
	timer := time.NewTimer(s.stopGraceTimeout())
	defer timer.Stop()

	select {
	case <-run.finishedCh:
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return resp, context.Canceled
		}
		if resp.EmptyCanceled {
			uID, aID := run.GetMessageIDs()
			s.handleEmptyCanceled(botID, uID, aID)
		}
	case <-timer.C:
		if run.Cancel != nil {
			run.Cancel()
		}
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return resp, context.Canceled
		}
		if resp.EmptyCanceled {
			uID, aID := run.GetMessageIDs()
			s.handleEmptyCanceled(botID, uID, aID)
		} else {
			s.markStreamingAssistantStopped(botID, run)
		}
	case <-reqCtx.Done():
		if run.Cancel != nil {
			run.Cancel()
		}
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return resp, context.Canceled
		}
		if resp.EmptyCanceled {
			uID, aID := run.GetMessageIDs()
			s.handleEmptyCanceled(botID, uID, aID)
		} else {
			s.markStreamingAssistantStopped(botID, run)
		}
	}
	return resp, nil
}

func (s *AppState) markStreamingAssistantStopped(botID string, run *ActiveRunStream) {
	_, asstID := run.GetMessageIDs()
	if run == nil || asstID == "" {
		return
	}
	streamedText := run.GetText()

	var updated *protocol.MessageDTO
	bs := s.peekBotState(botID)
	s.mu.Lock()
	if list, ok := s.cachedBotMessages[botID]; ok {
		msgs := append([]protocol.MessageDTO(nil), list...)
		for i := range msgs {
			if msgs[i].ID == asstID && msgs[i].Status == protocol.MessageStatusStreaming {
				msgs[i].Status = protocol.MessageStatusStopped
				if msgs[i].Content == "" && streamedText != "" {
					msgs[i].Content = streamedText
				}
				cp := msgs[i]
				updated = &cp
				s.cachedBotMessages[botID] = msgs
				break
			}
		}
	}
	if s.cachedMessagesBotID == botID {
		msgs := append([]protocol.MessageDTO(nil), s.cachedMessages...)
		for i := range msgs {
			if msgs[i].ID == asstID && msgs[i].Status == protocol.MessageStatusStreaming {
				msgs[i].Status = protocol.MessageStatusStopped
				if msgs[i].Content == "" && streamedText != "" {
					msgs[i].Content = streamedText
				}
				cp := msgs[i]
				updated = &cp
				s.cachedMessages = msgs
				break
			}
		}
	}
	s.mu.Unlock()

	if updated != nil {
		if uid := s.currentUserID(); uid != "" && s.Store != nil {
			_ = s.Store.UpsertMessages(uid, []protocol.MessageDTO{*updated})
		}
	}

	s.dispatch(func() {
		uiStreamText := streamedText
		if uiStreamText == "" && run.Text != nil {
			uiStreamText = run.Text.Peek()
		}
		patchSignal := func(sig *ui.Signal[[]protocol.MessageDTO]) {
			if sig == nil {
				return
			}
			msgs := append([]protocol.MessageDTO(nil), sig.Peek()...)
			changed := false
			for i := range msgs {
				if msgs[i].ID == asstID && msgs[i].Status == protocol.MessageStatusStreaming {
					msgs[i].Status = protocol.MessageStatusStopped
					if msgs[i].Content == "" && uiStreamText != "" {
						msgs[i].Content = uiStreamText
					}
					changed = true
					break
				}
			}
			if changed {
				sig.Set(msgs)
			}
		}
		if bs != nil {
			patchSignal(bs.Messages)
		}
		if s.SelectedBotID.Peek() == botID {
			patchSignal(s.Messages)
		}
	})
}

// AttachRunStream attaches a background goroutine to stream a bot run with Last-Event-ID auto-resume.
func (s *AppState) AttachRunStream(botID, runID, userMsgID, assistantMsgID string) *ActiveRunStream {
	s.mu.Lock()
	if prev := s.activeRuns[botID]; prev != nil && prev.RunID == runID {
		changed := prev.UpdateMessageIDs(userMsgID, assistantMsgID)
		s.mu.Unlock()
		if changed {
			s.syncStreamingFlags()
		}
		return prev
	}

	// Seed prefix text when resuming an existing assistant message (e.g., after write-tool approval).
	initialText := ""
	if assistantMsgID != "" {
		for _, m := range s.cachedBotMessages[botID] {
			if m.ID == assistantMsgID && m.Content != "" {
				initialText = m.Content
				break
			}
		}
	}

	streamCtx, cancel := context.WithCancel(context.Background())
	cleanInitial := StripHiddenProtocolTags(initialText)
	hasVis := HasVisibleBodyText(cleanInitial)
	initialStatus := DefaultThinkingStatus
	debounce := s.shimmerDebounceOverride
	if debounce <= 0 {
		debounce = DefaultPostBubbleDebounce
	}
	minDwell := s.shimmerDwellOverride
	if minDwell <= 0 {
		minDwell = DefaultMinStatusDwell
	}
	run := &ActiveRunStream{
		BotID:              botID,
		RunID:              runID,
		UserMsgID:          userMsgID,
		AssistantMsgID:     assistantMsgID,
		streamedText:       cleanInitial,
		statusText:         initialStatus,
		hasVisibleText:     hasVis,
		deliveredBubbles:   make(map[string]bool),
		activeToolCallIDs:  make(map[string]bool),
		postBubbleDebounce: debounce,
		minStatusDwell:     minDwell,
		Text:               ui.NewSignal(cleanInitial),
		ToolStatus:         ui.NewSignal(""),
		StatusText:         ui.NewSignal(initialStatus),
		ActiveToolCalls:    ui.NewSignal(0),
		HasVisibleText:     ui.NewSignal(hasVis),
		Done:               ui.NewSignal(false),
		Cancel:             cancel,
		finishedCh:         make(chan struct{}),
	}

	var prevRun *ActiveRunStream
	if prev := s.activeRuns[botID]; prev != nil {
		prevRun = prev
	}
	s.activeRuns[botID] = run
	s.mu.Unlock()
	s.ClearBotFeedback(botID)

	if prevRun != nil {
		prevRun.StopTimers()
		if prevRun.Cancel != nil {
			prevRun.Cancel()
		}
	}
	s.syncStreamingFlags()
	if s.ledger != nil && assistantMsgID != "" {
		s.ledger.SetStreamingMessage(botID, assistantMsgID)
	}

	go s.consumeRunStream(streamCtx, run)
	return run
}

var defaultSSERetryDelays = []time.Duration{
	0,
	400 * time.Millisecond,
	1000 * time.Millisecond,
	2000 * time.Millisecond,
	4000 * time.Millisecond,
}

func (s *AppState) runStreamRetryDelays() []time.Duration {
	s.mu.RLock()
	custom := s.sseRetryDelays
	s.mu.RUnlock()
	if len(custom) > 0 {
		return custom
	}
	return defaultSSERetryDelays
}

// SetRunStreamRetryDelaysForTest overrides consumeRunStream retry delays for deterministic fast tests.
func (s *AppState) SetRunStreamRetryDelaysForTest(delays []time.Duration) {
	s.mu.Lock()
	s.sseRetryDelays = append([]time.Duration(nil), delays...)
	s.mu.Unlock()
}

// SetShimmerTimingsForTest overrides V2.11 post-bubble debounce and consecutive status minimum dwell for tests.
func (s *AppState) SetShimmerTimingsForTest(debounce, minDwell time.Duration) {
	s.mu.Lock()
	s.shimmerDebounceOverride = debounce
	s.shimmerDwellOverride = minDwell
	s.mu.Unlock()
}

func (s *AppState) ensureCarrierMessageIfMissing(botID, msgID string, run *ActiveRunStream, status protocol.MessageStatus) {
	if botID == "" || msgID == "" {
		return
	}
	s.mu.RLock()
	exists := false
	var maxSeq int64
	for _, m := range s.cachedBotMessages[botID] {
		if m.ID == msgID {
			exists = true
		}
		if m.Seq > maxSeq {
			maxSeq = m.Seq
		}
	}
	s.mu.RUnlock()
	if exists {
		return
	}
	if status == "" {
		status = protocol.MessageStatusCompleted
	}
	uID := ""
	runID := ""
	if run != nil {
		uID, _ = run.GetMessageIDs()
		runID = run.RunID
	}
	carrier := protocol.MessageDTO{
		ID:        msgID,
		BotID:     botID,
		Seq:       maxSeq + 1,
		Role:      protocol.MessageRoleAssistant,
		Content:   "",
		Status:    status,
		IsCarrier: true,
		CreatedAt: time.Now().UTC(),
	}
	if uID != "" {
		u := uID
		carrier.ParentUserMessageID = &u
	}
	if runID != "" {
		r := runID
		carrier.RunID = &r
	}
	s.upsertAssistantMessages(botID, []protocol.MessageDTO{carrier})
}

func (s *AppState) consumeRunStream(ctx context.Context, run *ActiveRunStream) {
	terminal := false
	defer func() {
		run.ClearShimmerTerminal(s.dispatch)
		s.dispatch(func() {
			run.Done.Set(true)
		})
		s.mu.Lock()
		if cur, ok := s.activeRuns[run.BotID]; ok && cur == run {
			delete(s.activeRuns, run.BotID)
		}
		bg := s.bgCtx
		s.mu.Unlock()
		if s.ledger != nil {
			_, asstID := run.GetMessageIDs()
			s.ledger.ClearStreamingMessage(run.BotID, asstID)
		}
		s.syncStreamingFlags()
		if run.finishedCh != nil {
			close(run.finishedCh)
		}
		// If SSE exited non-terminally (e.g., all reconnect attempts failed after network hiccup),
		// trigger a background conversation reload with autoAttachSSE=false so the UI converges to
		// the authoritative server state without entering a reconnect storm.
		if !terminal && ctx.Err() == nil && (bg == nil || bg.Err() == nil) {
			go func(botID string, parent context.Context) {
				if parent == nil {
					parent = context.Background()
				}
				reloadCtx, cancel := context.WithTimeout(parent, 10*time.Second)
				defer cancel()
				_ = s.loadBotConversation(reloadCtx, botID, false)
			}(run.BotID, bg)
		}
	}()

	delays := s.runStreamRetryDelays()
	for attempt := 0; attempt < len(delays) && !terminal && ctx.Err() == nil; attempt++ {
		if d := delays[attempt]; d > 0 {
			timer := time.NewTimer(d)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}

		err := s.Client.StreamRun(ctx, run.RunID, run.LastEventID, func(ev RunSSEEvent) {
			if ev.ID != "" {
				run.LastEventID = ev.ID
			}
			switch ev.Event {
			case protocol.SSEEventRecallMeta, protocol.SSEEventMemoryEvent:
				// V4.3: chat timeline and live memory mutations remain completely silent;
				// authoritative memory scope refresh runs silently on SSEEventDone.
			case protocol.SSEEventStatus:
				var p protocol.SSEStatusPayload
				if json.Unmarshal(ev.RawData, &p) == nil {
					run.ApplyServerStatus(p.Text, s.dispatch)
				}
			case protocol.SSEEventToolStart:
				// V2.11 AC #13 + P2-9: SSEEventToolStart NEVER writes to run.StatusText or run.ToolStatus.
				// V2.17: Track active tool call IDs strictly in run.ActiveToolCalls for 3D Bot Working mood.
				var p struct {
					CallID string `json:"call_id"`
				}
				_ = json.Unmarshal(ev.RawData, &p)
				run.RecordToolStart(p.CallID, s.dispatch)
			case protocol.SSEEventToolProgress:
				var p protocol.SSEToolProgressPayload
				if json.Unmarshal(ev.RawData, &p) == nil && strings.TrimSpace(p.ApprovalID) != "" {
					s.SetApprovalProgressLocal(protocol.ApprovalProgressEventData{
						BotID:      run.BotID,
						ApprovalID: p.ApprovalID,
						CallID:     p.CallID,
						ToolName:   p.ToolName,
						Status:     p.Status,
						Message:    p.Message,
						OutputTail: p.OutputTail,
						ElapsedMs:  p.ElapsedMs,
						Percent:    p.Percent,
					})
				}
			case protocol.SSEEventToolEnd:
				// V2.11 AC #13 + P2-9: SSEEventToolEnd NEVER writes to run.StatusText or run.ToolStatus.
				// V2.17: Decrement active tool calls strictly in run.ActiveToolCalls for 3D Bot Working mood.
				var p struct {
					CallID string `json:"call_id"`
				}
				_ = json.Unmarshal(ev.RawData, &p)
				run.RecordToolEnd(p.CallID, s.dispatch)
			case protocol.SSEEventMessageBubble:
				var p protocol.SSEMessageBubblePayload
				if json.Unmarshal(ev.RawData, &p) == nil && p.Message.ID != "" {
					msg := p.Message
					if msg.BotID == "" {
						msg.BotID = run.BotID
					}
					msg.Content = StripHiddenProtocolTags(msg.Content)
					if msg.RunID == nil {
						rid := p.RunID
						if rid == "" {
							rid = run.RunID
						}
						if rid != "" {
							msg.RunID = &rid
						}
					}
					uID, _ := run.GetMessageIDs()
					parentID := p.ParentUserMessageID
					if parentID == "" && msg.ParentUserMessageID != nil {
						parentID = *msg.ParentUserMessageID
					}
					if parentID == "" {
						parentID = uID
					}
					if parentID != "" && msg.ParentUserMessageID == nil {
						pid := parentID
						msg.ParentUserMessageID = &pid
					}
					if msg.BubbleIndex == 0 && p.BubbleIndex > 0 {
						msg.BubbleIndex = p.BubbleIndex
					}
					if msg.Status == "" {
						msg.Status = protocol.MessageStatusCompleted
					}
					run.UpdateMessageIDs(parentID, msg.ID)
					run.RecordDeliveredBubble(msg.ID)
					s.upsertAssistantMessages(run.BotID, []protocol.MessageDTO{msg})
					run.HandleBubbleDelivered(p.HasMoreToolWork, s.dispatch)
				}
			case protocol.SSEEventDelta:
				var d protocol.SSEDeltaPayload
				if json.Unmarshal(ev.RawData, &d) == nil && d.Text != "" {
					full := run.AppendText(d.Text)
					cleanFull := StripHiddenProtocolTags(full)
					if s.ledger != nil {
						_, asstID := run.GetMessageIDs()
						if asstID != "" {
							s.ledger.ApplyStreamDelta(run.BotID, asstID, cleanFull)
						}
					}
					deltaVisible := HasVisibleBodyText(d.Text)
					prevVisible := run.HasVisibleBody()
					nowVisible := prevVisible || HasVisibleBodyText(cleanFull)
					if nowVisible && !prevVisible {
						run.SetHasVisibleBody(true)
					}
					clearStatus := deltaVisible || (!prevVisible && nowVisible)
					hadToolStatus := false
					hadStatus := false
					if clearStatus {
						run.StopTimers()
						run.SetHasServerStatus(false)
						hadToolStatus = run.GetToolStatus() != ""
						hadStatus = run.GetStatusText() != ""
						if hadToolStatus {
							run.SetToolStatus("")
						}
						if hadStatus {
							run.SetStatusText("")
						}
					}
					s.dispatch(func() {
						if nowVisible && run.HasVisibleText != nil && !run.HasVisibleText.Peek() {
							run.HasVisibleText.Set(true)
						}
						if hadToolStatus && run.ToolStatus != nil {
							run.ToolStatus.Set(run.GetToolStatus())
						}
						if hadStatus && run.StatusText != nil {
							run.StatusText.Set(run.GetStatusText())
						}
						run.Text.Set(cleanFull)
					})
				}
			case protocol.SSEEventUIBlockAdded:
				var p protocol.SSEUIBlockAddedPayload
				if json.Unmarshal(ev.RawData, &p) == nil && p.Block.BlockID != "" {
					msgID := p.MessageID
					if msgID == "" {
						_, msgID = run.GetMessageIDs()
					}
					s.ensureCarrierMessageIfMissing(run.BotID, msgID, run, protocol.MessageStatusCompleted)
					s.UpsertUIBlockLocal(run.BotID, msgID, p.Block)
				}
			case protocol.SSEEventTodoUpdated:
				var p protocol.SSETodoUpdatedPayload
				if json.Unmarshal(ev.RawData, &p) == nil {
					msgID := p.MessageID
					if msgID == "" {
						_, msgID = run.GetMessageIDs()
					}
					s.ensureCarrierMessageIfMissing(run.BotID, msgID, run, protocol.MessageStatusCompleted)
					s.UpdateTodoItemsLocal(run.BotID, msgID, p.Items)
				}
			case protocol.SSEEventQuestionRequired:
				// Terminal run event: releases Bot single-flight lock, immediately hides Shimmer,
				// and lands the pending ask_user_question card (on existing bubble or lazy carrier).
				terminal = true
				run.ClearShimmerTerminal(s.dispatch)
				var p protocol.SSEQuestionRequiredPayload
				if json.Unmarshal(ev.RawData, &p) == nil && p.Question != nil && p.Question.ID != "" {
					msgID := p.MessageID
					if msgID == "" {
						msgID = p.Question.MessageID
					}
					if msgID == "" {
						_, msgID = run.GetMessageIDs()
					}
					s.ensureCarrierMessageIfMissing(run.BotID, msgID, run, protocol.MessageStatusAwaitingQuestion)
					s.UpsertQuestionLocal(run.BotID, msgID, *p.Question)
				}
			case protocol.SSEEventApprovalRequired:
				// Terminal run event: releases Bot single-flight lock, immediately hides Shimmer,
				// and lands the pending approval card (on existing bubble or lazy carrier).
				terminal = true
				run.ClearShimmerTerminal(s.dispatch)
				var p protocol.SSEApprovalRequiredPayload
				if json.Unmarshal(ev.RawData, &p) == nil && p.Approval != nil && p.Approval.ID != "" {
					msgID := p.MessageID
					if msgID == "" {
						msgID = p.Approval.MessageID
					}
					if msgID == "" {
						_, msgID = run.GetMessageIDs()
					}
					s.ensureCarrierMessageIfMissing(run.BotID, msgID, run, protocol.MessageStatusAwaitingApproval)
					s.UpsertApprovalLocal(run.BotID, msgID, *p.Approval)
				}
			case protocol.SSEEventDone:
				terminal = true
				run.ClearShimmerTerminal(s.dispatch)
				var p protocol.SSEDonePayload
				if json.Unmarshal(ev.RawData, &p) == nil {
					uID, _ := run.GetMessageIDs()
					if uID != "" {
						s.setRetryable(uID, false)
						s.clearTurnFailure(uID)
						s.clearRateLimitFailure(uID)
					}
					var finalMsgs []protocol.MessageDTO
					if len(p.Messages) > 0 {
						finalMsgs = make([]protocol.MessageDTO, 0, len(p.Messages))
						for _, m := range p.Messages {
							if m.ID == "" {
								continue
							}
							m.Content = StripHiddenProtocolTags(m.Content)
							finalMsgs = append(finalMsgs, m)
						}
					} else if p.Message.ID != "" {
						p.Message.Content = StripHiddenProtocolTags(p.Message.Content)
						finalMsgs = []protocol.MessageDTO{p.Message}
					}
					if len(finalMsgs) > 0 {
						s.finalizeAssistantMessages(run.BotID, finalMsgs)
					}
					s.TriggerBotFeedback(run.BotID, BotFeedbackCompleted)
				}
			case protocol.SSEEventStopped:
				terminal = true
				run.ClearShimmerTerminal(s.dispatch)
				s.ClearBotFeedback(run.BotID)
				var p protocol.SSEStoppedPayload
				if json.Unmarshal(ev.RawData, &p) == nil {
					uID, aID := run.GetMessageIDs()
					delivered := p.BubbleCount
					if delivered <= 0 {
						delivered = run.DeliveredBubbleCount()
					}
					hasMsgArtifacts := p.Message != nil && (HasVisibleBodyText(p.Message.Content) || len(p.Message.Approvals) > 0 || len(p.Message.Questions) > 0 || len(p.Message.UIBlocks) > 0 || len(p.Message.TodoItems) > 0 || hasReceiptToolTraces(p.Message.ToolTraces))
					if p.EmptyCanceled || (delivered == 0 && !hasMsgArtifacts) {
						s.clearTurnFailure(uID)
						s.handleEmptyCanceled(run.BotID, uID, aID)
					} else {
						if p.Message != nil && p.Message.ID != "" {
							p.Message.Content = StripHiddenProtocolTags(p.Message.Content)
							s.finalizeAssistantMessage(run.BotID, *p.Message)
						}
						// V2.11 PM rule: stopped after >=1 bubbles preserves all bubbles and displays
						// a single group-level stopped/retry bar 8px below the last bubble.
						if delivered > 0 && uID != "" {
							s.setRetryable(uID, false)
							s.setTurnFailure(TurnFailureInfo{
								BotID:                run.BotID,
								UserMsgID:            uID,
								RunID:                run.RunID,
								Kind:                 TurnFailureStopped,
								Message:              T("chat.stopped_can_regenerate"),
								PreservedBubbleCount: delivered,
								Retryable:            true,
								RecordedAt:           time.Now().UTC(),
							})
						}
					}
				}
			case protocol.SSEEventError:
				terminal = true
				run.ClearShimmerTerminal(s.dispatch)
				var p protocol.SSEErrorPayload
				var rl SSEErrorRateLimitMeta
				_ = json.Unmarshal(ev.RawData, &rl)
				if json.Unmarshal(ev.RawData, &p) == nil {
					uID, aID := run.GetMessageIDs()
					preserved := p.PreservedBubbleCount
					if preserved <= 0 {
						preserved = run.DeliveredBubbleCount()
					}
					if preserved > 0 {
						// V2.11: preserve all already-delivered bubbles and show ONE group-level error/retry bar.
						if uID != "" {
							s.setRetryable(uID, false)
							errMsg := strings.TrimSpace(p.Message)
							if errMsg == "" {
								errMsg = T("chat.followup_interrupted")
							} else if p.Code != "" {
								errMsg = LocalizeAPIError(ActiveLang(), p.Code, 0, errMsg)
							}
							s.setTurnFailure(TurnFailureInfo{
								BotID:                run.BotID,
								UserMsgID:            uID,
								RunID:                run.RunID,
								Kind:                 TurnFailureError,
								Message:              errMsg,
								PreservedBubbleCount: preserved,
								Retryable:            true,
								RecordedAt:           time.Now().UTC(),
							})
						}
					} else if !run.HasVisibleBody() && !s.messageHasPreservedArtifacts(run.BotID, aID) {
						s.clearTurnFailure(uID)
						s.handleEmptyCanceled(run.BotID, uID, aID)
					} else {
						if aID != "" {
							s.markStreamingAssistantFailed(run.BotID, run)
						}
						if uID != "" {
							s.setRetryable(uID, true)
						}
					}
					isRateLimited := rl.RateLimited ||
						strings.EqualFold(strings.TrimSpace(string(p.Code)), "ERR_RATE_LIMITED") ||
						strings.Contains(strings.ToLower(p.Message), "rate limit") ||
						strings.Contains(p.Message, "限流") ||
						strings.Contains(p.Message, "频率")
					if isRateLimited && uID != "" {
						s.setRateLimitFailure(RateLimitFailureInfo{
							BotID:        run.BotID,
							UserMsgID:    uID,
							RetryAfterAt: rl.RetryAfterAt,
							Message:      p.Message,
							RecordedAt:   time.Now().UTC(),
						})
					}
					toastMsg := p.Message
					if p.Code != "" {
						toastMsg = LocalizeAPIError(ActiveLang(), p.Code, 0, p.Message)
					}
					s.toast(T("chat.generate_failed_title"), toastMsg, "error")
					s.TriggerBotFeedback(run.BotID, BotFeedbackError)
				}
			}
		})
		if err == nil && terminal {
			return
		}
		if ctx.Err() != nil {
			return
		}
	}
}

func (s *AppState) messageHasPreservedArtifacts(botID, msgID string) bool {
	if botID == "" || msgID == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.cachedBotMessages[botID] {
		if m.ID == msgID {
			return HasVisibleBodyText(m.Content) || len(m.Approvals) > 0 || len(m.Questions) > 0 || len(m.UIBlocks) > 0 || len(m.TodoItems) > 0 || hasReceiptToolTraces(m.ToolTraces)
		}
	}
	return false
}

// isGhostEmptyFailedAssistant reports whether msg is a zero-body failed assistant placeholder
// without approvals, questions, UI blocks, todo items, or receipt tool traces
// that must never be persisted or resurrected.
func isGhostEmptyFailedAssistant(msg protocol.MessageDTO) bool {
	if msg.Role != protocol.MessageRoleAssistant || msg.Status != protocol.MessageStatusFailed {
		return false
	}
	if HasVisibleBodyText(msg.Content) {
		return false
	}
	if len(msg.Approvals) > 0 || len(msg.Questions) > 0 || len(msg.UIBlocks) > 0 || len(msg.TodoItems) > 0 || hasReceiptToolTraces(msg.ToolTraces) {
		return false
	}
	return true
}

func (s *AppState) markStreamingAssistantFailed(botID string, run *ActiveRunStream) {
	_, asstID := run.GetMessageIDs()
	if run == nil || asstID == "" {
		return
	}
	streamedText := StripHiddenProtocolTags(run.GetText())

	var updated *protocol.MessageDTO
	bs := s.peekBotState(botID)
	s.mu.Lock()
	if list, ok := s.cachedBotMessages[botID]; ok {
		msgs := append([]protocol.MessageDTO(nil), list...)
		for i := range msgs {
			if msgs[i].ID == asstID && msgs[i].Status == protocol.MessageStatusStreaming {
				msgs[i].Status = protocol.MessageStatusFailed
				if msgs[i].Content == "" && streamedText != "" {
					msgs[i].Content = streamedText
				}
				cp := msgs[i]
				updated = &cp
				s.cachedBotMessages[botID] = msgs
				break
			}
		}
	}
	if s.cachedMessagesBotID == botID {
		msgs := append([]protocol.MessageDTO(nil), s.cachedMessages...)
		for i := range msgs {
			if msgs[i].ID == asstID && msgs[i].Status == protocol.MessageStatusStreaming {
				msgs[i].Status = protocol.MessageStatusFailed
				if msgs[i].Content == "" && streamedText != "" {
					msgs[i].Content = streamedText
				}
				cp := msgs[i]
				updated = &cp
				s.cachedMessages = msgs
				break
			}
		}
	}
	s.mu.Unlock()

	if updated != nil {
		if uid := s.currentUserID(); uid != "" && s.Store != nil {
			_ = s.Store.UpsertMessages(uid, []protocol.MessageDTO{*updated})
		}
	}

	s.dispatch(func() {
		uiStreamText := streamedText
		if uiStreamText == "" && run.Text != nil {
			uiStreamText = run.Text.Peek()
		}
		patchSignal := func(sig *ui.Signal[[]protocol.MessageDTO]) {
			if sig == nil {
				return
			}
			msgs := append([]protocol.MessageDTO(nil), sig.Peek()...)
			changed := false
			for i := range msgs {
				if msgs[i].ID == asstID && msgs[i].Status == protocol.MessageStatusStreaming {
					msgs[i].Status = protocol.MessageStatusFailed
					if msgs[i].Content == "" && uiStreamText != "" {
						msgs[i].Content = uiStreamText
					}
					changed = true
					break
				}
			}
			if changed {
				sig.Set(msgs)
			}
		}
		if bs != nil {
			patchSignal(bs.Messages)
		}
		if s.SelectedBotID.Peek() == botID {
			patchSignal(s.Messages)
		}
	})
}

func (s *AppState) upsertAssistantMessages(botID string, msgs []protocol.MessageDTO) {
	if len(msgs) == 0 {
		return
	}
	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.UpsertMessages(uid, msgs)
	}
	bs := s.peekBotState(botID)
	s.mergeCachedBotMessages(botID, msgs)
	s.mergeCachedMessagesIfSelected(botID, msgs)
	s.dispatch(func() {
		if bs != nil {
			bs.Messages.Set(mergeMessagesBySeq(bs.Messages.Peek(), msgs))
		}
		if s.SelectedBotID.Peek() == botID {
			s.Messages.Set(mergeMessagesBySeq(s.Messages.Peek(), msgs))
		}
	})
}

func (s *AppState) finalizeAssistantMessages(botID string, msgs []protocol.MessageDTO) {
	if len(msgs) == 0 {
		return
	}
	s.upsertAssistantMessages(botID, msgs)
	hasMemEvents := false
	for _, m := range msgs {
		if len(m.MemoryEvents) > 0 {
			hasMemEvents = true
			break
		}
	}
	if hasMemEvents {
		s.mu.RLock()
		bgCtx := s.bgCtx
		s.mu.RUnlock()
		go func() {
			bID := botID
			_ = s.LoadMemoryScope(bgCtx, protocol.MemoryScopeGlobal, nil)
			_ = s.LoadMemoryScope(bgCtx, protocol.MemoryScopeBot, &bID)
		}()
	}
}

func (s *AppState) finalizeAssistantMessage(botID string, msg protocol.MessageDTO) {
	s.finalizeAssistantMessages(botID, []protocol.MessageDTO{msg})
}

func (s *AppState) handleEmptyCanceled(botID, userMsgID, assistantMsgID string) {
	uid := s.currentUserID()
	if uid != "" && s.Store != nil && assistantMsgID != "" {
		_ = s.Store.DeleteMessage(uid, assistantMsgID)
	}
	bs := s.peekBotState(botID)
	if assistantMsgID != "" {
		s.removeCachedMessage(botID, assistantMsgID)
	}
	s.dispatch(func() {
		if bs != nil && assistantMsgID != "" {
			bs.Messages.Set(removeMessageByID(bs.Messages.Peek(), assistantMsgID))
		}
		if s.SelectedBotID.Peek() == botID && assistantMsgID != "" {
			s.Messages.Set(removeMessageByID(s.Messages.Peek(), assistantMsgID))
		}
	})
	if userMsgID != "" {
		s.setRetryable(userMsgID, true)
	}
}

func (s *AppState) setRetryable(userMsgID string, retryable bool) {
	s.dispatch(func() {
		prev := s.RetryableMsgIDs.Peek()
		next := make(map[string]bool, len(prev)+1)
		for k, v := range prev {
			next[k] = v
		}
		if retryable {
			next[userMsgID] = true
		} else {
			delete(next, userMsgID)
		}
		s.RetryableMsgIDs.Set(next)
	})
}

func (s *AppState) setRateLimitFailure(info RateLimitFailureInfo) {
	if strings.TrimSpace(info.UserMsgID) == "" {
		return
	}
	s.mu.Lock()
	if s.cachedRateLimitFails == nil {
		s.cachedRateLimitFails = make(map[string]RateLimitFailureInfo)
	}
	cp := info
	if info.RetryAfterAt != nil {
		t := *info.RetryAfterAt
		cp.RetryAfterAt = &t
	}
	s.cachedRateLimitFails[info.UserMsgID] = cp
	snap := CloneRateLimitFailureMap(s.cachedRateLimitFails)
	s.mu.Unlock()
	s.dispatch(func() {
		s.RateLimitFailures.Set(snap)
	})
}

// RateLimitFailureFor returns the thread-safe cached rate-limit metadata for a user message, if any.
func (s *AppState) RateLimitFailureFor(userMsgID string) (RateLimitFailureInfo, bool) {
	s.mu.RLock()
	info, ok := s.cachedRateLimitFails[userMsgID]
	s.mu.RUnlock()
	if !ok {
		return RateLimitFailureInfo{}, false
	}
	if info.RetryAfterAt != nil {
		t := *info.RetryAfterAt
		info.RetryAfterAt = &t
	}
	return info, true
}

// SetRateLimitFailureForTest records a rate-limit failure for a user message (useful for UI/integration tests).
func (s *AppState) SetRateLimitFailureForTest(info RateLimitFailureInfo) {
	s.setRetryable(info.UserMsgID, true)
	s.setRateLimitFailure(info)
}

func (s *AppState) clearRateLimitFailure(userMsgID string) {
	if strings.TrimSpace(userMsgID) == "" {
		return
	}
	s.mu.Lock()
	if _, ok := s.cachedRateLimitFails[userMsgID]; !ok {
		s.mu.Unlock()
		return
	}
	delete(s.cachedRateLimitFails, userMsgID)
	snap := CloneRateLimitFailureMap(s.cachedRateLimitFails)
	s.mu.Unlock()
	s.dispatch(func() {
		s.RateLimitFailures.Set(snap)
	})
}

func (s *AppState) setTurnFailure(info TurnFailureInfo) {
	if strings.TrimSpace(info.UserMsgID) == "" {
		return
	}
	s.mu.Lock()
	if s.cachedTurnFailures == nil {
		s.cachedTurnFailures = make(map[string]TurnFailureInfo)
	}
	s.cachedTurnFailures[info.UserMsgID] = info
	snap := CloneTurnFailureMap(s.cachedTurnFailures)
	s.mu.Unlock()
	s.dispatch(func() {
		if s.TurnFailures != nil {
			s.TurnFailures.Set(snap)
		}
	})
}

// TurnFailureFor returns the thread-safe cached turn failure/stopped metadata for a user message, if any.
func (s *AppState) TurnFailureFor(userMsgID string) (TurnFailureInfo, bool) {
	s.mu.RLock()
	info, ok := s.cachedTurnFailures[userMsgID]
	s.mu.RUnlock()
	return info, ok
}

// SetTurnFailureForTest records a V2.11 group-level turn failure/stopped bar for UI/integration tests.
func (s *AppState) SetTurnFailureForTest(info TurnFailureInfo) {
	s.setTurnFailure(info)
}

func (s *AppState) clearTurnFailure(userMsgID string) {
	if strings.TrimSpace(userMsgID) == "" {
		return
	}
	s.mu.Lock()
	if _, ok := s.cachedTurnFailures[userMsgID]; !ok {
		s.mu.Unlock()
		return
	}
	delete(s.cachedTurnFailures, userMsgID)
	snap := CloneTurnFailureMap(s.cachedTurnFailures)
	s.mu.Unlock()
	s.dispatch(func() {
		if s.TurnFailures != nil {
			s.TurnFailures.Set(snap)
		}
	})
}

func (s *AppState) syncStreamingFlags() {
	s.mu.RLock()
	flags := make(map[string]bool, len(s.activeRuns))
	for botID := range s.activeRuns {
		flags[botID] = true
	}
	s.mu.RUnlock()
	s.dispatch(func() {
		s.StreamingBotIDs.Set(flags)
		s.ActiveRunVersion.Set(s.ActiveRunVersion.Peek() + 1)
	})
}

// --- Memory Actions (with 409 Draft Preservation & One-Click Revert) ---

func (s *AppState) panelForScope(scope protocol.MemoryScope) *MemoryPanelState {
	if scope == protocol.MemoryScopeGlobal {
		return s.GlobalMemory
	}
	return s.BotMemory
}

func (s *AppState) botStateForMemoryScope(scope protocol.MemoryScope, botID *string) (string, *BotChatState) {
	if scope == protocol.MemoryScopeGlobal {
		return "", nil
	}
	bID := ""
	if botID != nil {
		bID = *botID
	}
	if bID != "" {
		return bID, s.BotState(bID)
	}
	return "", nil
}

// resolveMemoryPanelsOnUI MUST be called inside s.dispatch (UI thread).
// Checking s.SelectedBotID.Peek() at apply-time prevents stale cross-bot memory overwrites
// when the user switches bots while an HTTP request is in flight.
func (s *AppState) resolveMemoryPanelsOnUI(scope protocol.MemoryScope, bID string, bs *BotChatState) []*MemoryPanelState {
	if scope == protocol.MemoryScopeGlobal {
		return []*MemoryPanelState{s.GlobalMemory}
	}
	var panels []*MemoryPanelState
	if bs != nil {
		panels = append(panels, bs.Memory)
	}
	if bID == "" || s.SelectedBotID.Peek() == bID {
		panels = append(panels, s.BotMemory)
	}
	return panels
}

func (s *AppState) LoadMemoryScope(ctx context.Context, scope protocol.MemoryScope, botID *string) error {
	bID, bs := s.botStateForMemoryScope(scope, botID)
	s.dispatch(func() {
		for _, panel := range s.resolveMemoryPanelsOnUI(scope, bID, bs) {
			panel.Loading.Set(true)
		}
	})
	resp, meta, err := s.Client.ListMemoriesV25(ctx, scope, botID, nil)
	if err != nil {
		msg := friendlyMemoryError(err)
		if s.isOffline() {
			msg = T("mem.offline_cached_notice")
		}
		s.dispatch(func() {
			for _, panel := range s.resolveMemoryPanelsOnUI(scope, bID, bs) {
				panel.Loading.Set(false)
				panel.Error.Set(msg)
			}
		})
		return err
	}
	revs, _ := s.Client.ListMemoryRevisions(ctx, scope, botID, 50)
	bl, _ := s.Client.ListMemoryBlocklist(ctx, scope, botID)

	uid := s.currentUserID()
	metaCopy := make(map[string]MemoryV25Meta, len(meta))
	for k, v := range meta {
		metaCopy[k] = CloneMemoryV25Meta(v)
	}
	if uid != "" && s.Store != nil {
		_ = s.Store.ReplaceMemoriesWithMeta(uid, scope, bID, resp.Memories, metaCopy)
		_ = s.Store.ReplaceBlocklist(uid, scope, bID, bl)
	}
	s.dispatch(func() {
		for _, panel := range s.resolveMemoryPanelsOnUI(scope, bID, bs) {
			panel.Memories.Set(resp.Memories)
			panel.MemoryMeta.Set(metaCopy)
			panel.Budget.Set(resp.Budget)
			panel.Revisions.Set(revs)
			panel.Blocklist.Set(bl)
			panel.Loading.Set(false)
			panel.Error.Set("")
		}
	})
	return nil
}

func friendlyMemoryError(err error) string {
	return FormatMemoryActionError(err)
}

func (s *AppState) CreateMemory(ctx context.Context, req protocol.CreateMemoryRequest) (CreateMemoryResponse, error) {
	bID, bs := s.botStateForMemoryScope(req.Scope, req.BotID)
	res, err := s.Client.CreateMemory(ctx, req)
	if err != nil {
		msg := friendlyMemoryError(err)
		s.dispatch(func() {
			for _, panel := range s.resolveMemoryPanelsOnUI(req.Scope, bID, bs) {
				panel.Error.Set(msg)
			}
		})
		return CreateMemoryResponse{}, err
	}

	var warns []string
	if res.RedactedSecrets {
		warns = append(warns, T("mem.warn_redacted_secrets"))
	}
	if res.SoftLengthWarn {
		warns = append(warns, T("mem.warn_too_long"))
	}
	sep := "；"
	if IsEnglish() {
		sep = "; "
	}
	warnText := strings.Join(warns, sep)
	toastWarnText := warnText

	// Write the real MemoryDTO into state immediately before/alongside authoritative scope refresh.
	if res.Memory.ID != "" {
		s.dispatch(func() {
			for _, panel := range s.resolveMemoryPanelsOnUI(req.Scope, bID, bs) {
				list := append([]protocol.MemoryDTO(nil), panel.Memories.Peek()...)
				found := false
				for i := range list {
					if list[i].ID == res.Memory.ID {
						list[i] = res.Memory
						found = true
						break
					}
				}
				if !found {
					list = append([]protocol.MemoryDTO{res.Memory}, list...)
				}
				panel.Memories.Set(list)
				panel.Error.Set("")
				panel.Warning.Set(warnText)
			}
		})
	} else {
		s.dispatch(func() {
			for _, panel := range s.resolveMemoryPanelsOnUI(req.Scope, bID, bs) {
				panel.Error.Set("")
				panel.Warning.Set(warnText)
			}
		})
	}

	if loadErr := s.LoadMemoryScope(ctx, req.Scope, req.BotID); loadErr == nil && res.Memory.ID != "" {
		// Ensure newly created memory remains present even if a test mock returns a static empty list.
		s.dispatch(func() {
			for _, panel := range s.resolveMemoryPanelsOnUI(req.Scope, bID, bs) {
				cur := panel.Memories.Peek()
				found := false
				for _, m := range cur {
					if m.ID == res.Memory.ID {
						found = true
						break
					}
				}
				if !found {
					panel.Memories.Set(append([]protocol.MemoryDTO{res.Memory}, cur...))
				}
			}
		})
	}

	if toastWarnText != "" {
		s.toast(T("mem.saved_title"), toastWarnText, "warning")
	} else {
		s.toast(T("mem.saved_title"), res.Memory.Content, "info")
	}
	return res, nil
}

func (s *AppState) UpdateMemory(ctx context.Context, mem protocol.MemoryDTO, newContent string, isPinned bool, expiresAt *time.Time, clearExpiry bool) (protocol.MemoryDTO, error) {
	return s.UpdateMemoryFromWindow(ctx, "", mem, newContent, isPinned, expiresAt, clearExpiry)
}

func (s *AppState) UpdateMemoryFromWindow(ctx context.Context, sourceWindowID string, mem protocol.MemoryDTO, newContent string, isPinned bool, expiresAt *time.Time, clearExpiry bool) (protocol.MemoryDTO, error) {
	bID, bs := s.botStateForMemoryScope(mem.Scope, mem.BotID)
	var tier *protocol.MemoryTier
	if isPinned && mem.Tier == protocol.MemoryTierCold {
		hot := protocol.MemoryTierHot
		tier = &hot
	}
	updated, err := s.Client.UpdateMemory(ctx, mem.ID, protocol.UpdateMemoryRequest{
		Content:     &newContent,
		IsPinned:    &isPinned,
		ExpiresAt:   expiresAt,
		ClearExpiry: clearExpiry,
		Tier:        tier,
		Version:     mem.Version,
	})
	if err != nil {
		var conflictErr *MemoryConflictError
		if errors.As(err, &conflictErr) {
			// Preserve the user's draft completely and surface the latest server snapshot for comparison!
			draft := &MemoryConflictDraft{
				SourceWindowID:   sourceWindowID,
				MemoryID:         mem.ID,
				Scope:            mem.Scope,
				BotID:            mem.BotID,
				DraftContent:     newContent,
				DraftPinned:      isPinned,
				DraftExpiresAt:   expiresAt,
				DraftClearExpiry: clearExpiry,
				ServerLatest:     conflictErr.Latest,
			}
			s.setCachedConflict(draft)
			s.dispatch(func() {
				cp := *draft
				s.MemoryConflict.Set(&cp)
			})
			return protocol.MemoryDTO{}, conflictErr
		}
		msg := friendlyMemoryError(err)
		s.dispatch(func() {
			for _, panel := range s.resolveMemoryPanelsOnUI(mem.Scope, bID, bs) {
				panel.Error.Set(msg)
			}
		})
		return protocol.MemoryDTO{}, err
	}
	_ = s.LoadMemoryScope(ctx, mem.Scope, mem.BotID)
	s.toast(T("mem.updated_title"), updated.Content, "info")
	return updated, nil
}

func (s *AppState) ResolveMemoryConflictSubmit(ctx context.Context, mergedContent string) error {
	draft := s.getCachedConflict()
	if draft == nil {
		return nil
	}
	_, err := s.UpdateMemoryFromWindow(ctx, draft.SourceWindowID, draft.ServerLatest, mergedContent, draft.DraftPinned, draft.DraftExpiresAt, draft.DraftClearExpiry)
	if err == nil {
		s.setCachedConflict(nil)
		s.dispatch(func() { s.MemoryConflict.Set(nil) })
	}
	return err
}

func (s *AppState) ResolveMemoryConflictOverwrite(ctx context.Context) error {
	draft := s.getCachedConflict()
	if draft == nil {
		return nil
	}
	return s.ResolveMemoryConflictSubmit(ctx, draft.DraftContent)
}

func (s *AppState) ResolveMemoryConflictUseLatest(ctx context.Context) {
	draft := s.getCachedConflict()
	s.setCachedConflict(nil)
	s.dispatch(func() { s.MemoryConflict.Set(nil) })
	if draft != nil {
		_ = s.LoadMemoryScope(ctx, draft.Scope, draft.BotID)
	}
}

func (s *AppState) DeleteMemory(ctx context.Context, mem protocol.MemoryDTO) error {
	if s.isOffline() {
		return errors.New(T("mem.offline_cannot_delete"))
	}
	if err := s.Client.DeleteMemory(ctx, mem.ID); err != nil {
		return err
	}
	_ = s.LoadMemoryScope(ctx, mem.Scope, mem.BotID)
	s.toast(T("mem.deleted_title"), "", "info")
	return nil
}

func (s *AppState) claimMemoryRestoreInFlight(memID string) (string, uint64, bool) {
	id := strings.TrimSpace(memID)
	if id == "" {
		return "", 0, false
	}
	s.mu.Lock()
	uid := s.cachedUserID
	gen := s.authGen
	if s.memoryRestoreInFlight == nil {
		s.memoryRestoreInFlight = make(map[string]bool)
	}
	if s.memoryRestoreInFlight[id] {
		s.mu.Unlock()
		return "", 0, false
	}
	s.memoryRestoreInFlight[id] = true
	busyCopy := copyBoolMap(s.memoryRestoreInFlight)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isCurrentAuthGen(gen) || (uid != "" && s.currentUserID() != uid) {
			return
		}
		if s.MemoryRestoreBusyIDs != nil {
			s.MemoryRestoreBusyIDs.Set(busyCopy)
		}
	})
	return uid, gen, true
}

func (s *AppState) releaseMemoryRestoreInFlight(uid string, gen uint64, memID string) {
	id := strings.TrimSpace(memID)
	s.mu.Lock()
	if s.authGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return
	}
	delete(s.memoryRestoreInFlight, id)
	busyCopy := copyBoolMap(s.memoryRestoreInFlight)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isCurrentAuthGen(gen) || (uid != "" && s.currentUserID() != uid) {
			return
		}
		if s.MemoryRestoreBusyIDs != nil {
			s.MemoryRestoreBusyIDs.Set(busyCopy)
		}
	})
}

func (s *AppState) claimMemoryRevertInFlight(revisionID string) (string, uint64, bool) {
	id := strings.TrimSpace(revisionID)
	if id == "" {
		return "", 0, false
	}
	s.mu.Lock()
	uid := s.cachedUserID
	gen := s.authGen
	if s.memoryRevertInFlight == nil {
		s.memoryRevertInFlight = make(map[string]bool)
	}
	if s.memoryRevertInFlight[id] {
		s.mu.Unlock()
		return "", 0, false
	}
	s.memoryRevertInFlight[id] = true
	busyCopy := copyBoolMap(s.memoryRevertInFlight)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isCurrentAuthGen(gen) || (uid != "" && s.currentUserID() != uid) {
			return
		}
		if s.MemoryRevertBusyIDs != nil {
			s.MemoryRevertBusyIDs.Set(busyCopy)
		}
	})
	return uid, gen, true
}

func (s *AppState) releaseMemoryRevertInFlight(uid string, gen uint64, revisionID string) {
	id := strings.TrimSpace(revisionID)
	s.mu.Lock()
	if s.authGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return
	}
	delete(s.memoryRevertInFlight, id)
	busyCopy := copyBoolMap(s.memoryRevertInFlight)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isCurrentAuthGen(gen) || (uid != "" && s.currentUserID() != uid) {
			return
		}
		if s.MemoryRevertBusyIDs != nil {
			s.MemoryRevertBusyIDs.Set(busyCopy)
		}
	})
}

// RestoreMemory promotes an archived cold memory back to active hot memory.
func (s *AppState) RestoreMemory(ctx context.Context, mem protocol.MemoryDTO) (protocol.MemoryDTO, error) {
	if s.isOffline() {
		err := errors.New(T("mem.offline_cannot_restore"))
		s.toast(T("mem.cannot_restore_title"), err.Error(), "warning")
		return protocol.MemoryDTO{}, err
	}
	uid, authGen, ok := s.claimMemoryRestoreInFlight(mem.ID)
	if !ok {
		return protocol.MemoryDTO{}, nil
	}
	defer s.releaseMemoryRestoreInFlight(uid, authGen, mem.ID)

	bID, bs := s.botStateForMemoryScope(mem.Scope, mem.BotID)
	hot := protocol.MemoryTierHot
	updated, err := s.Client.UpdateMemory(ctx, mem.ID, protocol.UpdateMemoryRequest{
		Tier:    &hot,
		Version: mem.Version,
	})
	if !s.isCurrentAuthGen(authGen) || (uid != "" && s.currentUserID() != uid) {
		return protocol.MemoryDTO{}, nil
	}
	if err != nil {
		msg := friendlyMemoryError(err)
		s.dispatch(func() {
			if !s.isCurrentAuthGen(authGen) || (uid != "" && s.currentUserID() != uid) {
				return
			}
			for _, panel := range s.resolveMemoryPanelsOnUI(mem.Scope, bID, bs) {
				panel.Error.Set(msg)
			}
		})
		s.toast(T("mem.restore_failed_title"), msg, "error")
		return protocol.MemoryDTO{}, err
	}
	_ = s.LoadMemoryScope(ctx, mem.Scope, mem.BotID)
	if s.isCurrentAuthGen(authGen) && (uid == "" || s.currentUserID() == uid) {
		s.toast(T("mem.restored_title"), updated.Content, "info")
	}
	return updated, nil
}

func (s *AppState) RevertRevision(ctx context.Context, revisionID string, scope protocol.MemoryScope, botID *string) error {
	if s.isOffline() {
		err := errors.New(T("mem.offline_cannot_revert"))
		s.toast(T("mem.revert_failed_title"), err.Error(), "warning")
		return err
	}
	uid, authGen, ok := s.claimMemoryRevertInFlight(revisionID)
	if !ok {
		return nil
	}
	defer s.releaseMemoryRevertInFlight(uid, authGen, revisionID)

	if _, err := s.Client.RevertMemoryRevision(ctx, revisionID); err != nil {
		if !s.isCurrentAuthGen(authGen) || (uid != "" && s.currentUserID() != uid) {
			return nil
		}
		s.toast(T("mem.revert_failed_title"), FormatMemoryActionError(err), "error")
		return err
	}
	if !s.isCurrentAuthGen(authGen) || (uid != "" && s.currentUserID() != uid) {
		return nil
	}
	_ = s.LoadMemoryScope(ctx, protocol.MemoryScopeGlobal, nil)
	if botID != nil && *botID != "" {
		_ = s.LoadMemoryScope(ctx, protocol.MemoryScopeBot, botID)
	} else if curBot := s.selectedBotID(); curBot != "" {
		b := curBot
		_ = s.LoadMemoryScope(ctx, protocol.MemoryScopeBot, &b)
	}
	if s.isCurrentAuthGen(authGen) && (uid == "" || s.currentUserID() == uid) {
		s.toast(T("mem.reverted_title"), T("mem.reverted_desc"), "info")
	}
	return nil
}

func (s *AppState) DeleteBlocklistItem(ctx context.Context, item protocol.MemoryBlocklistDTO) error {
	if err := s.Client.DeleteMemoryBlocklistItem(ctx, item.ID); err != nil {
		return err
	}
	_ = s.LoadMemoryScope(ctx, item.Scope, item.BotID)
	s.toast(T("mem.allow_restored_title"), item.IntentText, "info")
	return nil
}

// --- Usage & Admin ---

func (s *AppState) LoadMyUsage(ctx context.Context) error {
	resp, err := s.Client.GetMyUsage(ctx)
	if err != nil {
		return err
	}
	cp := resp
	s.dispatch(func() { s.MyUsage.Set(&cp) })
	return nil
}

func (s *AppState) LoadAdminUsage(ctx context.Context, from, to *time.Time) error {
	usageResp, err := s.Client.AdminGetUsage(ctx, from, to)
	if err != nil {
		return err
	}
	u := usageResp
	s.dispatch(func() { s.AdminUsage.Set(&u) })
	return nil
}

func (s *AppState) LoadAdminEmbeddingConfig(ctx context.Context) error {
	cfg, err := s.Client.AdminGetEmbeddingConfig(ctx)
	if err != nil {
		return err
	}
	cp := cfg
	s.dispatch(func() { s.AdminEmbeddingConfig.Set(&cp) })
	return nil
}

func (s *AppState) SaveAdminEmbeddingConfig(ctx context.Context, req UpdateAdminEmbeddingConfigRequest) (AdminEmbeddingConfigDTO, error) {
	cfg, err := s.Client.AdminUpdateEmbeddingConfig(ctx, req)
	if err != nil {
		return AdminEmbeddingConfigDTO{}, err
	}
	cp := cfg
	s.dispatch(func() { s.AdminEmbeddingConfig.Set(&cp) })
	return cfg, nil
}

func (s *AppState) LoadAdminWebSearchConfig(ctx context.Context) (protocol.WebSearchConfigDTO, error) {
	uid, gen := s.currentConnGen()
	cfg, err := s.Client.AdminGetWebSearchConfig(ctx)
	if err != nil {
		return protocol.WebSearchConfigDTO{}, err
	}
	if !s.isConnGenCurrent(uid, gen) {
		return cfg, nil
	}
	cp := cfg
	s.dispatch(func() {
		if !s.isConnGenCurrent(uid, gen) {
			return
		}
		s.AdminWebSearchConfig.Set(&cp)
		if cur := s.AdminSettings.Peek(); cur != nil {
			next := *cur
			wsCopy := cp
			next.WebSearch = &wsCopy
			s.AdminSettings.Set(&next)
		}
	})
	return cfg, nil
}

func (s *AppState) UpdateAdminWebSearchConfig(ctx context.Context, req protocol.UpdateWebSearchConfigRequest) (protocol.WebSearchConfigDTO, error) {
	uid, gen := s.currentConnGen()
	cfg, err := s.Client.AdminUpdateWebSearchConfig(ctx, req)
	if err != nil {
		return protocol.WebSearchConfigDTO{}, err
	}
	if !s.isConnGenCurrent(uid, gen) {
		return cfg, nil
	}
	cp := cfg
	s.dispatch(func() {
		if !s.isConnGenCurrent(uid, gen) {
			return
		}
		s.AdminWebSearchConfig.Set(&cp)
		if cur := s.AdminSettings.Peek(); cur != nil {
			next := *cur
			wsCopy := cp
			next.WebSearch = &wsCopy
			s.AdminSettings.Set(&next)
		}
	})
	return cfg, nil
}

func (s *AppState) TestAdminWebSearch(ctx context.Context, req protocol.TestWebSearchRequest) (protocol.TestWebSearchResponse, error) {
	return s.Client.AdminTestWebSearch(ctx, req)
}

// DiscoverAdminModels proxies provider model discovery through the server.
func (s *AppState) DiscoverAdminModels(ctx context.Context, req protocol.DiscoverModelsRequest) (protocol.DiscoverModelsResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.DiscoverModelsResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	return s.Client.DiscoverAdminModels(reqCtx, req)
}

// LookupAdminModelCatalog queries the server's cached models.dev metadata catalog.
func (s *AppState) LookupAdminModelCatalog(ctx context.Context, req protocol.LookupModelMetadataRequest) (protocol.LookupModelMetadataResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.LookupModelMetadataResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	return s.Client.LookupAdminModelCatalog(reqCtx, req)
}

// ActivateAdminModel atomically switches the sole active main chat model and syncs desktop signals.
func (s *AppState) ActivateAdminModel(ctx context.Context, modelID string) (protocol.ActivateModelResponse, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.ActivateModelResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	resp, err := s.Client.ActivateAdminModel(reqCtx, modelID)
	if err != nil {
		return protocol.ActivateModelResponse{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return resp, nil
	}
	settings, settingsErr := s.Client.AdminGetSettings(reqCtx)
	if !s.isCurrentAuthGen(authGen) {
		return resp, nil
	}
	adminModels := append([]protocol.AdminModelDTO(nil), resp.Models...)
	enabledModels := make([]protocol.ModelDTO, 0, 1)
	for _, m := range adminModels {
		if m.IsEnabled && m.Provider != protocol.ProviderEmbedding {
			enabledModels = append(enabledModels, m.ModelDTO)
		}
	}
	if len(enabledModels) == 0 && resp.Model.ID != "" {
		enabledModels = append(enabledModels, resp.Model.ModelDTO)
	}
	s.SyncActiveModelVisionFromModels(enabledModels)
	activeID := resp.Model.ID
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) {
			return
		}
		if len(adminModels) > 0 {
			s.AdminModels.Set(adminModels)
		}
		s.Models.Set(enabledModels)
		if settingsErr == nil {
			st := CloneSystemSettingsDTO(settings)
			s.AdminSettings.Set(&st)
		} else if cur := s.AdminSettings.Peek(); cur != nil && activeID != "" {
			cp := CloneSystemSettingsDTO(*cur)
			id := activeID
			cp.DefaultChatModelID = &id
			s.AdminSettings.Set(&cp)
		}
	})
	return resp, nil
}

func (s *AppState) LoadAdminAll(ctx context.Context) error {
	authGen := s.currentAuthGen()
	uid, connGen := s.currentConnGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	users, err := s.Client.AdminListUsers(reqCtx, "")
	if err != nil {
		return err
	}
	models, err := s.Client.AdminListModels(reqCtx)
	if err != nil {
		return err
	}
	settings, sleepMeta, err := s.Client.AdminGetSettingsV25(reqCtx)
	if err != nil {
		return err
	}
	usageResp, err := s.Client.AdminGetUsage(reqCtx, nil, nil)
	if err != nil {
		return err
	}
	embCfg, embErr := s.Client.AdminGetEmbeddingConfig(reqCtx)
	decCfg, decErr := s.Client.AdminGetDecisionConfig(reqCtx)
	wsCfg, wsErr := s.Client.AdminGetWebSearchConfig(reqCtx)
	oauthApps, oauthErr := s.Client.AdminListOAuthApps(reqCtx)
	mcpServers, mcpErr := s.Client.AdminListMCPServers(reqCtx)
	mcpPolicy, policyErr := s.Client.AdminGetPersonalMCPPolicy(reqCtx)
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
		return nil
	}
	var publicModels []protocol.ModelDTO
	for _, m := range models {
		if m.Provider != protocol.ProviderEmbedding && m.IsEnabled {
			publicModels = append(publicModels, m.ModelDTO)
		}
	}
	if len(publicModels) > 0 {
		s.SyncActiveModelVisionFromModels(publicModels)
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
			return
		}
		s.AdminUsers.Set(users)
		s.AdminModels.Set(models)
		st := CloneSystemSettingsDTO(settings)
		s.AdminSettings.Set(&st)
		sm := CloneSystemSettingsV25Meta(sleepMeta)
		s.AdminMemorySleep.Set(&sm)
		u := usageResp
		s.AdminUsage.Set(&u)
		if embErr == nil {
			ec := embCfg
			s.AdminEmbeddingConfig.Set(&ec)
		}
		if decErr == nil {
			s.AdminDecisionConfig.Set(CloneDecisionConfigDTO(&decCfg))
		}
		if wsErr == nil {
			wc := wsCfg
			s.AdminWebSearchConfig.Set(&wc)
		} else if settings.WebSearch != nil {
			wc := *settings.WebSearch
			s.AdminWebSearchConfig.Set(&wc)
		}
		if oauthErr == nil {
			cbURL := strings.TrimSpace(oauthApps.CallbackURL)
			if cbURL == "" && s.Client != nil {
				cbURL = DefaultOAuthCallbackURL(s.Client.BaseURL())
			}
			s.AdminOAuthCallbackURL.Set(cbURL)
			s.AdminOAuthApps.Set(append([]protocol.AdminOAuthConnectorAppDTO(nil), oauthApps.Apps...))
		}
		if mcpErr == nil {
			s.AdminMCPServers.Set(append([]protocol.MCPServerDTO(nil), mcpServers...))
		}
		if policyErr == nil {
			p := mcpPolicy
			s.AdminPersonalMCPPolicy.Set(&p)
		}
	})
	return nil
}

// UpdateAdminMemorySleep updates the server's V2.5-A nightly memory sleep consolidation switch/policy.
func (s *AppState) UpdateAdminMemorySleep(ctx context.Context, cfg MemorySleepPolicyConfig) (SystemSettingsV25Meta, error) {
	settings, meta, err := s.Client.AdminUpdateSettingsV25(ctx, protocol.UpdateSystemSettingsRequest{}, &cfg)
	if err != nil {
		return SystemSettingsV25Meta{}, err
	}
	if meta.MemorySleep == nil {
		cp := cfg
		meta.MemorySleep = &cp
	}
	s.dispatch(func() {
		st := CloneSystemSettingsDTO(settings)
		s.AdminSettings.Set(&st)
		sm := CloneSystemSettingsV25Meta(meta)
		s.AdminMemorySleep.Set(&sm)
	})
	return meta, nil
}

// UpdateAdminOutboundSSRF updates the server's V2.6.1 outbound SSRF policy tier and Fake-IP CIDRs,
// applying changes immediately on the server and refreshing AdminSettings on the UI thread.
func (s *AppState) UpdateAdminOutboundSSRF(ctx context.Context, mode protocol.OutboundSSRFMode, fakeIPCIDRs *string) (protocol.SystemSettingsDTO, error) {
	if s.Client == nil {
		return protocol.SystemSettingsDTO{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	uid := s.currentUserID()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.SystemSettingsDTO{}, context.Canceled
	}
	defer cancelReq()

	m := mode
	req := protocol.UpdateSystemSettingsRequest{
		OutboundSSRFMode: &m,
	}
	if fakeIPCIDRs != nil {
		v := strings.TrimSpace(*fakeIPCIDRs)
		req.OutboundSSRFFakeIPCIDRs = &v
	}
	updated, err := s.Client.AdminUpdateSettings(reqCtx, req)
	if err != nil {
		return protocol.SystemSettingsDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
		return protocol.SystemSettingsDTO{}, context.Canceled
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || s.currentUserID() != uid {
			return
		}
		st := CloneSystemSettingsDTO(updated)
		s.AdminSettings.Set(&st)
	})
	return updated, nil
}

func mergeMessagesBySeq(base, incoming []protocol.MessageDTO) []protocol.MessageDTO {
	byID := make(map[string]protocol.MessageDTO, len(base)+len(incoming))
	for _, m := range base {
		if m.Status != protocol.MessageStatusSuperseded {
			byID[m.ID] = m
		}
	}
	for _, m := range incoming {
		if m.Status == protocol.MessageStatusSuperseded {
			delete(byID, m.ID)
			continue
		}
		if prev, exists := byID[m.ID]; exists {
			// Preserve cards already attached to a lazy carrier if a concurrent UserEventMessageCreated arrives without them.
			if len(m.Approvals) == 0 && len(prev.Approvals) > 0 {
				m.Approvals = prev.Approvals
			}
			if len(m.Questions) == 0 && len(prev.Questions) > 0 {
				m.Questions = prev.Questions
			}
			if len(m.UIBlocks) == 0 && len(prev.UIBlocks) > 0 {
				m.UIBlocks = prev.UIBlocks
			}
			if len(m.TodoItems) == 0 && len(prev.TodoItems) > 0 {
				m.TodoItems = prev.TodoItems
			}
		}
		byID[m.ID] = m
	}
	out := make([]protocol.MessageDTO, 0, len(byID))
	for _, m := range byID {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		if out[i].BubbleIndex != out[j].BubbleIndex {
			return out[i].BubbleIndex < out[j].BubbleIndex
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

func removeMessageByID(list []protocol.MessageDTO, id string) []protocol.MessageDTO {
	out := make([]protocol.MessageDTO, 0, len(list))
	for _, m := range list {
		if m.ID != id {
			out = append(out, m)
		}
	}
	return out
}
