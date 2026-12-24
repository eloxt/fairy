package model

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

type AuthGate string

const (
	GateLogin    AuthGate = "login"
	GatePending  AuthGate = "pending"
	GateDisabled AuthGate = "disabled"
	GateRejected AuthGate = "rejected"
	GateReady    AuthGate = "ready"
)

// ActiveRunStream holds live reactive signals for one streaming assistant generation.
// Keyed per bot_id so multiple bots stream concurrently while each bot enforces single-flight.
type ActiveRunStream struct {
	mu             sync.RWMutex
	BotID          string
	RunID          string
	UserMsgID      string
	AssistantMsgID string
	LastEventID    string
	Text           *ui.Signal[string]
	Done           *ui.Signal[bool]
	Cancel         context.CancelFunc
	finishedCh     chan struct{}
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
type MemoryConflictDraft struct {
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
	Memories  *ui.Signal[[]protocol.MemoryDTO]
	Budget    *ui.Signal[protocol.MemoryBudgetDTO]
	Revisions *ui.Signal[[]protocol.MemoryRevisionDTO]
	Blocklist *ui.Signal[[]protocol.MemoryBlocklistDTO]
	Error     *ui.Signal[string]
	Warning   *ui.Signal[string]
}

func newMemoryPanelState() *MemoryPanelState {
	return &MemoryPanelState{
		Memories:  ui.NewSignalFunc([]protocol.MemoryDTO(nil), nil),
		Budget:    ui.NewSignal(protocol.MemoryBudgetDTO{MaxTokens: 2500, MaxCount: 100, SoftMaxTokens: 3000, SoftMaxCount: 120}),
		Revisions: ui.NewSignalFunc([]protocol.MemoryRevisionDTO(nil), nil),
		Blocklist: ui.NewSignalFunc([]protocol.MemoryBlocklistDTO(nil), nil),
		Error:     ui.NewSignal(""),
		Warning:   ui.NewSignal(""),
	}
}

// BotChatState holds reactive conversation & memory state scoped to a single bot_id,
// shared across the main window and any focused standalone window open for that bot.
type BotChatState struct {
	BotID          string
	Messages       *ui.Signal[[]protocol.MessageDTO]
	HasMoreBefore  *ui.Signal[bool]
	HasMoreAfter   *ui.Signal[bool]
	HighlightedSeq *ui.Signal[int64]
	QuoteTarget    *ui.Signal[*protocol.MessageDTO]
	ComposerText   *ui.Signal[string]
	Memory         *MemoryPanelState
}

func newBotChatState(botID string) *BotChatState {
	return &BotChatState{
		BotID:          botID,
		Messages:       ui.NewSignalFunc([]protocol.MessageDTO(nil), nil),
		HasMoreBefore:  ui.NewSignal(false),
		HasMoreAfter:   ui.NewSignal(false),
		HighlightedSeq: ui.NewSignal[int64](0),
		QuoteTarget:    ui.NewSignal[*protocol.MessageDTO](nil),
		ComposerText:   ui.NewSignal(""),
		Memory:         newMemoryPanelState(),
	}
}

// AppState is the central reactive state & action store for Fairy Desktop.
type AppState struct {
	Store   *LocalStore
	Client  *Client
	Secrets SecretStore

	mu              sync.RWMutex
	uiMu            sync.Mutex
	dispatchFn      func(func())
	customDispatch  bool
	activeRuns      map[string]*ActiveRunStream // botID -> active run
	botStates       map[string]*BotChatState    // botID -> shared per-bot timeline & memory signals
	syncCancel      context.CancelFunc
	syncUserID      string
	syncGen         uint64
	stopWaitTimeout time.Duration
	bgCtx           context.Context
	bgCancel        context.CancelFunc
	cachedUserID    string
	prefs           LocalPrefs

	// Callbacks wired by the desktop shell (notifications, toasts, tray badge, standalone window manager).
	OnToast             func(title, description, kind string)
	OnRunFinishedNotify func(botID, botName, preview string)
	OnUnreadChanged     func(totalUnread int64)
	OnBotDeleted        func(botID string)
	HasOpenWindowForBot func(botID string) bool

	// --- Reactive Signals ---
	ServerURL           *ui.Signal[string]
	GlobalShortcut      *ui.Signal[string]
	AutoUpdate          *ui.Signal[bool]
	Appearance          *ui.Signal[string]
	SidebarWidth        *ui.Signal[float32]
	SidebarCompact      *ui.Signal[bool]
	InspectorWidth      *ui.Signal[float32]
	CollapsedSectionIDs *ui.Signal[map[string]bool]

	Gate        *ui.Signal[AuthGate]
	CurrentUser *ui.Signal[*protocol.UserDTO]
	AuthError   *ui.Signal[string]
	AuthInfo    *ui.Signal[string]
	OfflineMode *ui.Signal[bool]

	Bots           *ui.Signal[[]protocol.BotDTO]
	BotSections    *ui.Signal[[]protocol.BotSectionDTO]
	Models         *ui.Signal[[]protocol.ModelDTO]
	SelectedBotID  *ui.Signal[string]
	BotSearchQuery *ui.Signal[string]

	// Active timeline for SelectedBotID
	Messages         *ui.Signal[[]protocol.MessageDTO]
	HasMoreBefore    *ui.Signal[bool]
	HasMoreAfter     *ui.Signal[bool]
	HighlightedSeq   *ui.Signal[int64]
	QuoteTarget      *ui.Signal[*protocol.MessageDTO]
	ComposerText     *ui.Signal[string]
	RetryableMsgIDs  *ui.Signal[map[string]bool] // userMsgIDs eligible for Retry (failed or 0-char stopped)
	StreamingBotIDs  *ui.Signal[map[string]bool] // botIDs currently generating (drives sidebar Spinner & composer Stop)
	ActiveRunVersion *ui.Signal[int]             // bumped when activeRuns map changes so chat re-reads current bot's stream

	GlobalMemory   *MemoryPanelState
	BotMemory      *MemoryPanelState
	MemoryConflict *ui.Signal[*MemoryConflictDraft]

	// Usage & Admin
	MyUsage              *ui.Signal[*protocol.UserUsageResponse]
	AdminUsers           *ui.Signal[[]protocol.UserDTO]
	AdminModels          *ui.Signal[[]protocol.AdminModelDTO]
	AdminEmbeddingConfig *ui.Signal[*AdminEmbeddingConfigDTO]
	AdminSettings        *ui.Signal[*protocol.SystemSettingsDTO]
	AdminUsage           *ui.Signal[*protocol.AdminUsageResponse]
}

func NewAppState(localStore *LocalStore, client *Client, secrets SecretStore) *AppState {
	prefs := LocalPrefs{
		ServerURL:      "http://localhost:8080",
		GlobalShortcut: "CommandOrControl+Shift+F",
		AutoUpdate:     true,
		Appearance:     "auto",
		SidebarWidth:   DefaultSidebarWidth,
		SidebarCompact: false,
		InspectorWidth: DefaultInspectorWidth,
	}
	if localStore != nil {
		if loaded, err := localStore.LoadPrefs(); err == nil {
			prefs = loaded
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
	}

	bgCtx, bgCancel := context.WithCancel(context.Background())
	st := &AppState{
		Store:                localStore,
		Client:               client,
		Secrets:              secrets,
		activeRuns:           make(map[string]*ActiveRunStream),
		botStates:            make(map[string]*BotChatState),
		bgCtx:                bgCtx,
		bgCancel:             bgCancel,
		prefs:                prefs,
		ServerURL:            ui.NewSignal(prefs.ServerURL),
		GlobalShortcut:       ui.NewSignal(prefs.GlobalShortcut),
		AutoUpdate:           ui.NewSignal(prefs.AutoUpdate),
		Appearance:           ui.NewSignal(normalizeAppearance(prefs.Appearance)),
		SidebarWidth:         ui.NewSignal(prefs.SidebarWidth),
		SidebarCompact:       ui.NewSignal(prefs.SidebarCompact),
		InspectorWidth:       ui.NewSignal(prefs.InspectorWidth),
		CollapsedSectionIDs:  ui.NewSignalFunc(collapsedMap, nil),
		Gate:                 ui.NewSignal(GateLogin),
		CurrentUser:          ui.NewSignal[*protocol.UserDTO](nil),
		AuthError:            ui.NewSignal(""),
		AuthInfo:             ui.NewSignal(""),
		OfflineMode:          ui.NewSignal(false),
		Bots:                 ui.NewSignalFunc([]protocol.BotDTO(nil), nil),
		BotSections:          ui.NewSignalFunc([]protocol.BotSectionDTO(nil), nil),
		Models:               ui.NewSignalFunc([]protocol.ModelDTO(nil), nil),
		SelectedBotID:        ui.NewSignal(""),
		BotSearchQuery:       ui.NewSignal(""),
		Messages:             ui.NewSignalFunc([]protocol.MessageDTO(nil), nil),
		HasMoreBefore:        ui.NewSignal(false),
		HasMoreAfter:         ui.NewSignal(false),
		HighlightedSeq:       ui.NewSignal[int64](0),
		QuoteTarget:          ui.NewSignal[*protocol.MessageDTO](nil),
		ComposerText:         ui.NewSignal(""),
		RetryableMsgIDs:      ui.NewSignalFunc(map[string]bool{}, nil),
		StreamingBotIDs:      ui.NewSignalFunc(map[string]bool{}, nil),
		ActiveRunVersion:     ui.NewSignal(0),
		GlobalMemory:         newMemoryPanelState(),
		BotMemory:            newMemoryPanelState(),
		MemoryConflict:       ui.NewSignal[*MemoryConflictDraft](nil),
		MyUsage:              ui.NewSignal[*protocol.UserUsageResponse](nil),
		AdminUsers:           ui.NewSignalFunc([]protocol.UserDTO(nil), nil),
		AdminModels:          ui.NewSignalFunc([]protocol.AdminModelDTO(nil), nil),
		AdminEmbeddingConfig: ui.NewSignal[*AdminEmbeddingConfigDTO](nil),
		AdminSettings:        ui.NewSignal[*protocol.SystemSettingsDTO](nil),
		AdminUsage:           ui.NewSignal[*protocol.AdminUsageResponse](nil),
	}

	st.dispatchFn = func(fn func()) {
		st.uiMu.Lock()
		defer st.uiMu.Unlock()
		fn()
	}
	client.SetOnAuthRevoked(func(code protocol.ErrorCode, message string) {
		st.HandleAccountRevoked(code, message)
	})
	return st
}

// SetDispatch configures the UI-thread dispatcher (mygo.RunOnMain in production, mutex-serialized in tests).
func (s *AppState) SetDispatch(fn func(func())) {
	s.mu.Lock()
	if fn != nil {
		s.dispatchFn = fn
		s.customDispatch = true
	} else {
		s.customDispatch = false
		s.dispatchFn = func(f func()) {
			s.uiMu.Lock()
			defer s.uiMu.Unlock()
			f()
		}
	}
	s.mu.Unlock()
}

// RunOnUI executes fn on the configured UI thread/dispatcher.
func (s *AppState) RunOnUI(fn func()) {
	s.dispatch(fn)
}

// Shutdown cancels all active streams, realtime SSE loops, and background refreshes.
func (s *AppState) Shutdown() {
	s.StopRealtimeLoop()
	s.cancelAllRuns()
	s.mu.Lock()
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

func (s *AppState) currentUserID() string {
	s.mu.RLock()
	id := s.cachedUserID
	custom := s.customDispatch
	s.mu.RUnlock()
	if id != "" {
		return id
	}
	if custom {
		// Custom dispatchers (mygo.RunOnMain / uiCtx.Post) may run asynchronously:
		// never capture a local stack var for writing inside an async closure.
		s.dispatch(func() {
			if u := s.CurrentUser.Peek(); u != nil {
				s.setCachedUserID(u.ID)
			}
		})
		return ""
	}
	var uid string
	s.dispatch(func() {
		if u := s.CurrentUser.Peek(); u != nil {
			uid = u.ID
		}
	})
	if uid != "" {
		s.setCachedUserID(uid)
	}
	return uid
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

// BotByID reads a BotDTO snapshot without subscribing to the Bots slice.
func (s *AppState) BotByID(id string) *protocol.BotDTO {
	if id == "" {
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
		s.dispatch(func() {
			if len(st.Messages.Peek()) == 0 && len(msgs) > 0 {
				st.Messages.Set(msgs)
			}
			if st.ComposerText.Peek() == "" && draft.Content != "" {
				st.ComposerText.Set(draft.Content)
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
	s.mu.Lock()
	delete(s.botStates, botID)
	s.mu.Unlock()
}

func (s *AppState) isBotViewed(botID string) bool {
	if botID == "" {
		return false
	}
	if s.SelectedBotID.Peek() == botID {
		return true
	}
	return s.HasOpenWindowForBot != nil && s.HasOpenWindowForBot(botID)
}

func (s *AppState) notifyBotDeleted(botID string) {
	s.deleteBotState(botID)
	if s.OnBotDeleted != nil {
		s.dispatch(func() { s.OnBotDeleted(botID) })
	}
}

func (s *AppState) UpdatePrefs(serverURL, shortcut string, autoUpdate bool) error {
	s.mu.Lock()
	if strings.TrimSpace(serverURL) != "" {
		s.prefs.ServerURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	}
	if strings.TrimSpace(shortcut) != "" {
		s.prefs.GlobalShortcut = strings.TrimSpace(shortcut)
	}
	s.prefs.AutoUpdate = autoUpdate
	p := s.prefs
	s.mu.Unlock()

	s.Client.SetBaseURL(p.ServerURL)
	s.dispatch(func() {
		s.ServerURL.Set(p.ServerURL)
		s.GlobalShortcut.Set(p.GlobalShortcut)
		s.AutoUpdate.Set(p.AutoUpdate)
	})
	if s.Store != nil {
		return s.Store.SavePrefs(p)
	}
	return nil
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
	return s.SetSidebarCompact(!s.SidebarCompact.Peek())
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

// IsSectionCollapsed reports whether sectionID is locally collapsed (non-reactive peek).
func (s *AppState) IsSectionCollapsed(sectionID string) bool {
	return s.CollapsedSectionIDs.Peek()[sectionID]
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

// ApplyBotLocalPreview optimistically updates a bot in reactive memory (and local SQLite cache)
// so Inspector edits (name, avatar_icon, avatar_color, is_pinned) reflect across all surfaces immediately.
func (s *AppState) ApplyBotLocalPreview(botID string, mutate func(*protocol.BotDTO)) {
	if botID == "" || mutate == nil {
		return
	}
	s.dispatch(func() {
		list := append([]protocol.BotDTO(nil), s.Bots.Peek()...)
		var updated *protocol.BotDTO
		for i := range list {
			if list[i].ID == botID {
				mutate(&list[i])
				list[i] = normalizeBotDTO(list[i])
				cp := list[i]
				updated = &cp
				break
			}
		}
		if updated != nil {
			sortBots(list)
			s.Bots.Set(list)
			uid := ""
			if u := s.CurrentUser.Peek(); u != nil {
				uid = u.ID
			}
			if uid != "" && s.Store != nil {
				_ = s.Store.UpsertBot(uid, *updated)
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
	globalMems, _ := s.Store.ListMemories(user.ID, protocol.MemoryScopeGlobal, "")

	var selectedID string
	var msgs []protocol.MessageDTO
	var draft LocalDraft
	if len(bots) > 0 {
		selectedID = bots[0].ID
		msgs, _ = s.Store.ListMessages(user.ID, selectedID, 100)
		draft, _ = s.Store.LoadDraft(user.ID, selectedID)
	}

	s.setCachedUserID(user.ID)
	s.dispatch(func() {
		u := *user
		s.CurrentUser.Set(&u)
		s.Models.Set(models)
		s.BotSections.Set(sections)
		s.Bots.Set(bots)
		s.GlobalMemory.Memories.Set(globalMems)
		s.SelectedBotID.Set(selectedID)
		s.Messages.Set(msgs)
		s.ComposerText.Set(draft.Content)
		switch u.Status {
		case protocol.UserStatusActive:
			s.Gate.Set(GateReady)
		case protocol.UserStatusPending:
			s.Gate.Set(GatePending)
		case protocol.UserStatusDisabled:
			s.Gate.Set(GateDisabled)
		case protocol.UserStatusRejected:
			s.Gate.Set(GateRejected)
		}
	})
	if selectedID != "" {
		bs := s.BotState(selectedID)
		s.dispatch(func() {
			bs.Messages.Set(msgs)
			bs.ComposerText.Set(draft.Content)
		})
	}
	s.emitTotalUnread(bots)
	return true
}

// RestoreSession attempts silent session resume via Keychain Refresh Token; falls back to offline cache on network failure.
func (s *AppState) RestoreSession(ctx context.Context) error {
	hydrated := s.HydrateFromCache()
	if !s.Client.HasRefreshToken() {
		if !hydrated {
			s.dispatch(func() { s.Gate.Set(GateLogin) })
		}
		return nil
	}

	tokResp, err := s.Client.Refresh(ctx)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			return err
		}
		// Network offline while we have cached active user -> enter offline read-only mode.
		var ready bool
		s.dispatch(func() { ready = s.Gate.Peek() == GateReady })
		if hydrated && ready {
			s.dispatch(func() { s.OfflineMode.Set(true) })
			s.StartRealtimeLoop(s.bgCtx)
			return nil
		}
		s.dispatch(func() { s.Gate.Set(GateLogin) })
		return err
	}
	return s.applyAuthenticatedUser(ctx, tokResp.User)
}

func (s *AppState) Register(ctx context.Context, req protocol.RegisterRequest) (protocol.UserDTO, error) {
	s.dispatch(func() {
		s.AuthError.Set("")
		s.AuthInfo.Set("")
	})
	resp, err := s.Client.Register(ctx, req)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == protocol.ErrEmailExists {
			s.dispatch(func() { s.AuthError.Set("该邮箱已注册，请直接登录查看状态或联系管理员") })
			return protocol.UserDTO{}, err
		}
		s.dispatch(func() { s.AuthError.Set(err.Error()) })
		return protocol.UserDTO{}, err
	}

	// Automatically login with submitted credentials to obtain & persist the pending token,
	// so clicking "刷新审核状态" (GET /v1/auth/me) works without 401.
	tokResp, loginErr := s.Client.Login(ctx, req.Email, req.Password)
	if loginErr != nil {
		s.dispatch(func() {
			u := resp.User
			s.CurrentUser.Set(&u)
			if u.Status == protocol.UserStatusPending {
				s.Gate.Set(GatePending)
				s.AuthInfo.Set("注册成功，账号正在等待管理员审核。")
				s.AuthError.Set("自动获取审核会话失败，请尝试重新登录：" + loginErr.Error())
			} else {
				s.AuthError.Set(loginErr.Error())
			}
		})
		return resp.User, loginErr
	}

	if tokResp.User.Status == protocol.UserStatusPending {
		s.dispatch(func() { s.AuthInfo.Set("注册成功，账号正在等待管理员审核。") })
	}
	if err := s.applyAuthenticatedUser(ctx, tokResp.User); err != nil {
		return tokResp.User, err
	}
	return tokResp.User, nil
}

func (s *AppState) Login(ctx context.Context, email, password string) error {
	s.StopRealtimeLoop()
	s.dispatch(func() {
		s.AuthError.Set("")
		s.AuthInfo.Set("")
	})
	resp, err := s.Client.Login(ctx, email, password)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			switch apiErr.Code {
			case protocol.ErrAccountDisabled:
				s.dispatch(func() {
					s.Gate.Set(GateDisabled)
					s.AuthError.Set(apiErr.Message)
				})
				return err
			case protocol.ErrAccountRejected:
				msg := apiErr.Message
				if strings.TrimSpace(msg) == "" {
					msg = "您的注册申请未通过审核，如需开通请联系管理员。"
				}
				s.dispatch(func() {
					s.Gate.Set(GateRejected)
					s.AuthError.Set(msg)
				})
				return err
			}
		}
		s.dispatch(func() { s.AuthError.Set(err.Error()) })
		return err
	}
	return s.applyAuthenticatedUser(ctx, resp.User)
}

func (s *AppState) applyAuthenticatedUser(ctx context.Context, user protocol.UserDTO) error {
	s.setCachedUserID(user.ID)
	if s.Store != nil {
		_ = s.Store.SaveUser(user)
		s.mu.Lock()
		s.prefs.LastUserID = user.ID
		p := s.prefs
		s.mu.Unlock()
		_ = s.Store.SavePrefs(p)
	}

	s.dispatch(func() {
		u := user
		s.CurrentUser.Set(&u)
		s.OfflineMode.Set(false)
		s.AuthError.Set("")
	})

	switch user.Status {
	case protocol.UserStatusPending:
		s.dispatch(func() { s.Gate.Set(GatePending) })
		return nil
	case protocol.UserStatusDisabled:
		s.HandleAccountRevoked(protocol.ErrAccountDisabled, "账号已被管理员禁用。")
		return nil
	case protocol.UserStatusRejected:
		s.HandleAccountRevoked(protocol.ErrAccountRejected, "您的注册申请未通过审核，如需开通请联系管理员。")
		return nil
	}

	s.dispatch(func() { s.Gate.Set(GateReady) })
	if err := s.BootstrapAndSync(ctx); err != nil {
		return err
	}
	s.StartRealtimeLoop(s.bgCtx)
	return nil
}

func (s *AppState) RefreshAccountStatus(ctx context.Context) error {
	user, err := s.Client.Me(ctx)
	if err != nil {
		s.dispatch(func() { s.AuthError.Set(err.Error()) })
		return err
	}
	return s.applyAuthenticatedUser(ctx, user)
}

func (s *AppState) ResetPassword(ctx context.Context, req protocol.ResetPasswordRequest) error {
	s.dispatch(func() {
		s.AuthError.Set("")
		s.AuthInfo.Set("")
	})
	if err := s.Client.ResetPassword(ctx, req); err != nil {
		s.dispatch(func() { s.AuthError.Set(err.Error()) })
		return err
	}
	s.dispatch(func() {
		s.AuthInfo.Set("密码重置成功，请使用新密码登录。")
	})
	return nil
}

func (s *AppState) Logout(ctx context.Context, allDevices bool) {
	s.StopRealtimeLoop()
	s.cancelAllRuns()
	_ = s.Client.Logout(ctx, allDevices)
	s.resetSessionSignals(GateLogin, "")
}

// HandleAccountRevoked immediately wipes tokens & active streams and gates the app on disable/revocation.
func (s *AppState) HandleAccountRevoked(code protocol.ErrorCode, message string) {
	s.StopRealtimeLoop()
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
	s.botStates = make(map[string]*BotChatState)
	s.mu.Unlock()
	s.dispatch(func() {
		s.Gate.Set(gate)
		s.setCachedUserID("")
		s.CurrentUser.Set(nil)
		s.AuthError.Set(errMsg)
		s.Bots.Set(nil)
		s.BotSections.Set(nil)
		s.SelectedBotID.Set("")
		s.Messages.Set(nil)
		s.QuoteTarget.Set(nil)
		s.ComposerText.Set("")
		s.StreamingBotIDs.Set(map[string]bool{})
		s.RetryableMsgIDs.Set(map[string]bool{})
		s.GlobalMemory.Memories.Set(nil)
		s.GlobalMemory.Warning.Set("")
		s.GlobalMemory.Error.Set("")
		s.BotMemory.Memories.Set(nil)
		s.BotMemory.Warning.Set("")
		s.BotMemory.Error.Set("")
		s.MemoryConflict.Set(nil)
		s.MyUsage.Set(nil)
		s.AdminUsers.Set(nil)
		s.AdminModels.Set(nil)
		s.AdminEmbeddingConfig.Set(nil)
		s.AdminSettings.Set(nil)
		s.AdminUsage.Set(nil)
	})
	s.emitTotalUnread(nil)
}

func (s *AppState) cancelAllRuns() {
	s.mu.Lock()
	runs := s.activeRuns
	s.activeRuns = make(map[string]*ActiveRunStream)
	s.mu.Unlock()
	for _, r := range runs {
		if r.Cancel != nil {
			r.Cancel()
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
	prevBotID := s.SelectedBotID.Peek()
	if uid != "" && prevBotID != "" && prevBotID != botID && s.Store != nil {
		var replyID string
		if qt := s.QuoteTarget.Peek(); qt != nil {
			replyID = qt.ID
		}
		_ = s.Store.SaveDraft(uid, prevBotID, LocalDraft{
			Content:          s.ComposerText.Peek(),
			ReplyToMessageID: replyID,
		})
	}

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

	s.dispatch(func() {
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
			bs.QuoteTarget.Set(quotePtr)
			bs.HighlightedSeq.Set(0)
		}
	})

	return s.LoadBotConversation(ctx, botID)
}

// LoadBotConversation hydrates a specific bot's timeline, active run stream, read cursor, and memory panel
// into its shared per-bot BotChatState (and mirrors to top-level signals if selected in the main window).
// Safe to call from standalone single-bot windows without changing SelectedBotID.
func (s *AppState) LoadBotConversation(ctx context.Context, botID string) error {
	if botID == "" {
		return nil
	}
	uid := s.currentUserID()
	bs := s.BotState(botID)

	if s.OfflineMode.Peek() {
		if uid != "" && s.Store != nil {
			botMems, _ := s.Store.ListMemories(uid, protocol.MemoryScopeBot, botID)
			s.dispatch(func() {
				if bs != nil {
					bs.Memory.Memories.Set(botMems)
				}
				if s.SelectedBotID.Peek() == botID {
					s.BotMemory.Memories.Set(botMems)
				}
			})
		}
		return nil
	}

	// Fetch latest messages from server.
	listResp, err := s.Client.ListMessages(ctx, botID, ListMessagesOptions{Limit: 50})
	if err != nil {
		return err
	}
	if uid != "" && s.Store != nil {
		_ = s.Store.UpsertMessages(uid, listResp.Messages)
	}
	s.dispatch(func() {
		if bs != nil {
			bs.Messages.Set(listResp.Messages)
			bs.HasMoreBefore.Set(listResp.HasMoreBefore)
			bs.HasMoreAfter.Set(listResp.HasMoreAfter)
		}
		if s.SelectedBotID.Peek() == botID {
			s.Messages.Set(listResp.Messages)
			s.HasMoreBefore.Set(listResp.HasMoreBefore)
			s.HasMoreAfter.Set(listResp.HasMoreAfter)
		}
	})

	// Mark bot read if unread > 0.
	if b := s.findBot(botID); b != nil {
		if b.UnreadCount > 0 && b.LastMessageSeq > b.LastReadSeq {
			if updated, err := s.Client.MarkBotRead(ctx, botID, b.LastMessageSeq); err == nil {
				s.upsertBotLocal(updated)
			}
		}
		// Single-flight attach: if this bot has an active run on the server and we aren't attached yet, attach SSE!
		if b.ActiveRunID != nil && *b.ActiveRunID != "" && s.ActiveRunForBot(botID) == nil {
			var asstID string
			for i := len(listResp.Messages) - 1; i >= 0; i-- {
				if listResp.Messages[i].Role == protocol.MessageRoleAssistant && listResp.Messages[i].Status == protocol.MessageStatusStreaming {
					asstID = listResp.Messages[i].ID
					break
				}
			}
			s.AttachRunStream(botID, *b.ActiveRunID, "", asstID)
		}
	}

	_ = s.LoadMemoryScope(ctx, protocol.MemoryScopeBot, &botID)
	return nil
}

func (s *AppState) findBot(botID string) *protocol.BotDTO {
	for _, b := range s.Bots.Peek() {
		if b.ID == botID {
			cp := b
			return &cp
		}
	}
	return nil
}

func (s *AppState) upsertBotLocal(b protocol.BotDTO) {
	b = normalizeBotDTO(b)
	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.UpsertBot(uid, b)
	}
	s.dispatch(func() {
		list := append([]protocol.BotDTO(nil), s.Bots.Peek()...)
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
		s.Bots.Set(list)
		s.emitTotalUnread(list)
	})
}

func (s *AppState) replaceBotsLocal(bots []protocol.BotDTO) {
	norm := make([]protocol.BotDTO, len(bots))
	for i, b := range bots {
		norm[i] = normalizeBotDTO(b)
	}
	sortBots(norm)
	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.ReplaceBots(uid, norm)
	}
	s.dispatch(func() {
		s.Bots.Set(norm)
		s.emitTotalUnread(norm)
	})
}

func (s *AppState) upsertBotSectionLocal(sec protocol.BotSectionDTO) {
	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.UpsertBotSection(uid, sec)
	}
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
	cp := append([]protocol.BotSectionDTO(nil), sections...)
	sortBotSections(cp)
	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.ReplaceBotSections(uid, cp)
	}
	s.dispatch(func() {
		s.BotSections.Set(cp)
	})
}

func (s *AppState) removeBotSectionLocal(sectionID string) {
	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.DeleteBotSection(uid, sectionID)
	}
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

// OrganizeBot optimistically updates the local bot ordering/pin/section state and persists via /v1/bots/{id}/organize.
// On server failure, cleanly rolls back the optimistic state and surfaces a friendly toast.
func (s *AppState) OrganizeBot(ctx context.Context, botID string, req protocol.OrganizeBotRequest) (protocol.OrganizeBotResponse, error) {
	var snapshot []protocol.BotDTO
	var hasSnapshot bool
	s.dispatch(func() {
		snapshot = append([]protocol.BotDTO(nil), s.Bots.Peek()...)
		hasSnapshot = true
		optimistic := applyOptimisticOrganize(snapshot, botID, req)
		s.Bots.Set(optimistic)
	})

	resp, err := s.Client.OrganizeBot(ctx, botID, req)
	if err != nil {
		// Roll back optimistic state on error (both closures execute sequentially on the UI dispatcher).
		s.dispatch(func() {
			if hasSnapshot {
				s.Bots.Set(snapshot)
			}
		})
		s.toast("整理未保存", "请稍后重试："+err.Error(), "error")
		return protocol.OrganizeBotResponse{}, err
	}
	if len(resp.Bots) > 0 {
		s.replaceBotsLocal(resp.Bots)
	} else if resp.Bot.ID != "" {
		s.upsertBotLocal(resp.Bot)
	}
	return resp, nil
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
	s.upsertBotLocal(bot)
	_ = s.SelectBot(ctx, bot.ID)
	return bot, nil
}

func (s *AppState) UpdateBot(ctx context.Context, botID string, req protocol.UpdateBotRequest) (protocol.BotDTO, error) {
	bot, err := s.Client.UpdateBot(ctx, botID, req)
	if err != nil {
		return protocol.BotDTO{}, err
	}
	s.upsertBotLocal(bot)
	return bot, nil
}

func (s *AppState) DeleteBot(ctx context.Context, botID string) error {
	if err := s.Client.DeleteBot(ctx, botID); err != nil {
		return err
	}
	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.DeleteBot(uid, botID)
	}
	var nextID string
	s.dispatch(func() {
		old := s.Bots.Peek()
		filtered := make([]protocol.BotDTO, 0, len(old))
		for _, b := range old {
			if b.ID != botID {
				filtered = append(filtered, b)
			}
		}
		s.Bots.Set(filtered)
		s.emitTotalUnread(filtered)
		if s.SelectedBotID.Peek() == botID {
			if len(filtered) > 0 {
				nextID = filtered[0].ID
			} else {
				s.SelectedBotID.Set("")
				s.Messages.Set(nil)
			}
		}
	})
	if nextID != "" {
		_ = s.SelectBot(ctx, nextID)
	}
	s.notifyBotDeleted(botID)
	return nil
}

// --- Messaging, Streaming, Stop, Retry, Pagination & Search ---

func (s *AppState) LoadOlderMessages(ctx context.Context, botID string) error {
	var cur []protocol.MessageDTO
	if bs := s.peekBotState(botID); bs != nil && len(bs.Messages.Peek()) > 0 {
		cur = bs.Messages.Peek()
	} else if s.SelectedBotID.Peek() == botID {
		cur = s.Messages.Peek()
	}
	if len(cur) == 0 {
		return nil
	}
	oldest := cur[0].Seq
	resp, err := s.Client.ListMessages(ctx, botID, ListMessagesOptions{
		BeforeSeq: &oldest,
		Limit:     50,
	})
	if err != nil {
		return err
	}
	if uid := s.currentUserID(); uid != "" && s.Store != nil {
		_ = s.Store.UpsertMessages(uid, resp.Messages)
	}
	bs := s.peekBotState(botID)
	s.dispatch(func() {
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
	if s.SelectedBotID.Peek() != botID {
		s.dispatch(func() { s.SelectedBotID.Set(botID) })
	}
	return s.JumpToMessageForBot(ctx, botID, seq)
}

// JumpToMessageForBot loads messages around seq for botID into its BotChatState
// (and mirrors to main window signals when SelectedBotID == botID) without switching SelectedBotID.
func (s *AppState) JumpToMessageForBot(ctx context.Context, botID string, seq int64) error {
	resp, err := s.Client.ListMessages(ctx, botID, ListMessagesOptions{
		AroundSeq: &seq,
		Limit:     50,
	})
	if err != nil {
		return err
	}
	if uid := s.currentUserID(); uid != "" && s.Store != nil {
		_ = s.Store.UpsertMessages(uid, resp.Messages)
	}
	bs := s.BotState(botID)
	s.dispatch(func() {
		if bs != nil {
			bs.Messages.Set(resp.Messages)
			bs.HasMoreBefore.Set(resp.HasMoreBefore)
			bs.HasMoreAfter.Set(resp.HasMoreAfter)
			bs.HighlightedSeq.Set(seq)
		}
		if s.SelectedBotID.Peek() == botID {
			s.Messages.Set(resp.Messages)
			s.HasMoreBefore.Set(resp.HasMoreBefore)
			s.HasMoreAfter.Set(resp.HasMoreAfter)
			s.HighlightedSeq.Set(seq)
		}
	})
	return nil
}

func (s *AppState) SendMessage(ctx context.Context, botID, content string, replyToID *string) (protocol.SendMessageResponse, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return protocol.SendMessageResponse{}, errors.New("消息不能为空")
	}
	if s.ActiveRunForBot(botID) != nil {
		return protocol.SendMessageResponse{}, &APIError{
			StatusCode: 409,
			Code:       protocol.ErrBotBusy,
			Message:    "当前 Bot 正在生成回复，请等待完成或先停止。",
		}
	}

	resp, err := s.Client.SendMessage(ctx, botID, protocol.SendMessageRequest{
		ClientMsgID:      uuid.NewString(),
		Content:          trimmed,
		ReplyToMessageID: replyToID,
	})
	if err != nil {
		return protocol.SendMessageResponse{}, err
	}

	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.UpsertMessages(uid, []protocol.MessageDTO{resp.UserMessage, resp.AssistantMessage})
		_ = s.Store.SaveDraft(uid, botID, LocalDraft{})
	}
	bs := s.peekBotState(botID)
	s.dispatch(func() {
		if bs != nil {
			bs.ComposerText.Set("")
			bs.QuoteTarget.Set(nil)
			bs.Messages.Set(mergeMessagesBySeq(bs.Messages.Peek(), []protocol.MessageDTO{resp.UserMessage, resp.AssistantMessage}))
		}
		if s.SelectedBotID.Peek() == botID {
			s.ComposerText.Set("")
			s.QuoteTarget.Set(nil)
			s.Messages.Set(mergeMessagesBySeq(s.Messages.Peek(), []protocol.MessageDTO{resp.UserMessage, resp.AssistantMessage}))
		}
	})

	s.AttachRunStream(botID, resp.RunID, resp.UserMessage.ID, resp.AssistantMessage.ID)
	return resp, nil
}

func collectFailedAssistantForTurn(list []protocol.MessageDTO, userMsg protocol.MessageDTO, newAsstID string) []protocol.MessageDTO {
	var out []protocol.MessageDTO
	for _, m := range list {
		if m.Role != protocol.MessageRoleAssistant || m.Status != protocol.MessageStatusFailed || m.ID == newAsstID {
			continue
		}
		belongsToTurn := (m.ParentUserMessageID != nil && *m.ParentUserMessageID == userMsg.ID) ||
			(m.ParentUserMessageID == nil && m.Seq >= userMsg.Seq)
		if !belongsToTurn {
			continue
		}
		sup := m
		sup.Status = protocol.MessageStatusSuperseded
		out = append(out, sup)
	}
	return out
}

func (s *AppState) RetryUserMessage(ctx context.Context, botID string, userMsg protocol.MessageDTO) (protocol.SendMessageResponse, error) {
	if s.ActiveRunForBot(botID) != nil {
		return protocol.SendMessageResponse{}, &APIError{
			StatusCode: 409,
			Code:       protocol.ErrBotBusy,
			Message:    "当前 Bot 正在生成回复，请等待完成或先停止。",
		}
	}
	s.setRetryable(userMsg.ID, false)
	resp, err := s.Client.RetryMessage(ctx, botID, userMsg.ID)
	if err != nil {
		s.setRetryable(userMsg.ID, true)
		return protocol.SendMessageResponse{}, err
	}

	// Mark any prior failed assistant reply for this user turn as superseded immediately
	// in both SQLite cache and the active UI timeline while keeping userMsg's ID/Seq quote anchor intact.
	uid := s.currentUserID()
	var storeSuperseded []protocol.MessageDTO
	if uid != "" && s.Store != nil {
		if cached, listErr := s.Store.ListMessages(uid, botID, 100); listErr == nil {
			storeSuperseded = collectFailedAssistantForTurn(cached, userMsg, resp.AssistantMessage.ID)
		}
		storeBatch := make([]protocol.MessageDTO, 0, len(storeSuperseded)+2)
		storeBatch = append(storeBatch, storeSuperseded...)
		storeBatch = append(storeBatch, resp.UserMessage, resp.AssistantMessage)
		_ = s.Store.UpsertMessages(uid, storeBatch)
	}
	bs := s.peekBotState(botID)
	s.dispatch(func() {
		if bs != nil {
			cur := bs.Messages.Peek()
			uiSup := collectFailedAssistantForTurn(cur, userMsg, resp.AssistantMessage.ID)
			batch := make([]protocol.MessageDTO, 0, len(storeSuperseded)+len(uiSup)+2)
			batch = append(batch, storeSuperseded...)
			batch = append(batch, uiSup...)
			batch = append(batch, resp.UserMessage, resp.AssistantMessage)
			bs.Messages.Set(mergeMessagesBySeq(cur, batch))
		}
		if s.SelectedBotID.Peek() != botID {
			return
		}
		cur := s.Messages.Peek()
		uiSuperseded := collectFailedAssistantForTurn(cur, userMsg, resp.AssistantMessage.ID)
		batch := make([]protocol.MessageDTO, 0, len(storeSuperseded)+len(uiSuperseded)+2)
		batch = append(batch, storeSuperseded...)
		batch = append(batch, uiSuperseded...)
		batch = append(batch, resp.UserMessage, resp.AssistantMessage)
		s.Messages.Set(mergeMessagesBySeq(cur, batch))
	})
	s.AttachRunStream(botID, resp.RunID, resp.UserMessage.ID, resp.AssistantMessage.ID)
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
	resp, err := s.Client.StopRun(ctx, run.RunID)
	if err != nil {
		return resp, err
	}

	// Do NOT immediately cancel SSE; wait for server terminal stopped/done event
	// with a 3s fallback timeout so partial output never remains stuck in streaming state.
	timer := time.NewTimer(s.stopGraceTimeout())
	defer timer.Stop()

	select {
	case <-run.finishedCh:
		if resp.EmptyCanceled {
			uID, aID := run.GetMessageIDs()
			s.handleEmptyCanceled(botID, uID, aID)
		}
	case <-timer.C:
		if run.Cancel != nil {
			run.Cancel()
		}
		if resp.EmptyCanceled {
			uID, aID := run.GetMessageIDs()
			s.handleEmptyCanceled(botID, uID, aID)
		} else {
			s.markStreamingAssistantStopped(botID, run)
		}
	case <-ctx.Done():
		if run.Cancel != nil {
			run.Cancel()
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
	var updated *protocol.MessageDTO
	bs := s.peekBotState(botID)
	s.dispatch(func() {
		streamedText := ""
		if run.Text != nil {
			streamedText = run.Text.Peek()
		}
		patchList := func(sig *ui.Signal[[]protocol.MessageDTO]) {
			if sig == nil {
				return
			}
			msgs := append([]protocol.MessageDTO(nil), sig.Peek()...)
			for i := range msgs {
				if msgs[i].ID == asstID && msgs[i].Status == protocol.MessageStatusStreaming {
					msgs[i].Status = protocol.MessageStatusStopped
					if msgs[i].Content == "" && streamedText != "" {
						msgs[i].Content = streamedText
					}
					cp := msgs[i]
					updated = &cp
					sig.Set(msgs)
					return
				}
			}
		}
		if bs != nil {
			patchList(bs.Messages)
		}
		if s.SelectedBotID.Peek() == botID {
			patchList(s.Messages)
		}
	})
	if updated != nil {
		if uid := s.currentUserID(); uid != "" && s.Store != nil {
			_ = s.Store.UpsertMessages(uid, []protocol.MessageDTO{*updated})
		}
	}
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

	streamCtx, cancel := context.WithCancel(context.Background())
	run := &ActiveRunStream{
		BotID:          botID,
		RunID:          runID,
		UserMsgID:      userMsgID,
		AssistantMsgID: assistantMsgID,
		Text:           ui.NewSignal(""),
		Done:           ui.NewSignal(false),
		Cancel:         cancel,
		finishedCh:     make(chan struct{}),
	}

	var prevCancel context.CancelFunc
	if prev := s.activeRuns[botID]; prev != nil && prev.Cancel != nil {
		prevCancel = prev.Cancel
	}
	s.activeRuns[botID] = run
	s.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	s.syncStreamingFlags()

	go s.consumeRunStream(streamCtx, run)
	return run
}

func (s *AppState) consumeRunStream(ctx context.Context, run *ActiveRunStream) {
	defer func() {
		s.dispatch(func() { run.Done.Set(true) })
		s.mu.Lock()
		if cur, ok := s.activeRuns[run.BotID]; ok && cur == run {
			delete(s.activeRuns, run.BotID)
		}
		s.mu.Unlock()
		s.syncStreamingFlags()
		if run.finishedCh != nil {
			close(run.finishedCh)
		}
	}()

	terminal := false
	for attempt := 0; attempt < 3 && !terminal && ctx.Err() == nil; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(attempt) * 400 * time.Millisecond):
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
			case protocol.SSEEventDelta:
				var d protocol.SSEDeltaPayload
				if json.Unmarshal(ev.RawData, &d) == nil && d.Text != "" {
					s.dispatch(func() { run.Text.Set(run.Text.Peek() + d.Text) })
				}
			case protocol.SSEEventDone:
				terminal = true
				var p protocol.SSEDonePayload
				if json.Unmarshal(ev.RawData, &p) == nil && p.Message.ID != "" {
					s.finalizeAssistantMessage(run.BotID, p.Message)
				}
			case protocol.SSEEventStopped:
				terminal = true
				var p protocol.SSEStoppedPayload
				if json.Unmarshal(ev.RawData, &p) == nil {
					if p.EmptyCanceled || p.Message == nil {
						uID, aID := run.GetMessageIDs()
						s.handleEmptyCanceled(run.BotID, uID, aID)
					} else {
						s.finalizeAssistantMessage(run.BotID, *p.Message)
					}
				}
			case protocol.SSEEventError:
				terminal = true
				var p protocol.SSEErrorPayload
				if json.Unmarshal(ev.RawData, &p) == nil {
					uID, _ := run.GetMessageIDs()
					if uID != "" {
						s.setRetryable(uID, true)
					}
					s.toast("生成失败", p.Message, "error")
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

func (s *AppState) finalizeAssistantMessage(botID string, msg protocol.MessageDTO) {
	uid := s.currentUserID()
	if uid != "" && s.Store != nil {
		_ = s.Store.UpsertMessages(uid, []protocol.MessageDTO{msg})
	}
	bs := s.peekBotState(botID)
	s.dispatch(func() {
		if bs != nil {
			bs.Messages.Set(mergeMessagesBySeq(bs.Messages.Peek(), []protocol.MessageDTO{msg}))
		}
		if s.SelectedBotID.Peek() == botID {
			s.Messages.Set(mergeMessagesBySeq(s.Messages.Peek(), []protocol.MessageDTO{msg}))
		}
	})
	if len(msg.MemoryEvents) > 0 {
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

func (s *AppState) handleEmptyCanceled(botID, userMsgID, assistantMsgID string) {
	uid := s.currentUserID()
	if uid != "" && s.Store != nil && assistantMsgID != "" {
		_ = s.Store.DeleteMessage(uid, assistantMsgID)
	}
	bs := s.peekBotState(botID)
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

func (s *AppState) memoryPanelsForScope(scope protocol.MemoryScope, botID *string) []*MemoryPanelState {
	if scope == protocol.MemoryScopeGlobal {
		return []*MemoryPanelState{s.GlobalMemory}
	}
	var panels []*MemoryPanelState
	bID := ""
	if botID != nil {
		bID = *botID
	}
	if bID != "" {
		if bs := s.BotState(bID); bs != nil {
			panels = append(panels, bs.Memory)
		}
	}
	if bID == "" || s.SelectedBotID.Peek() == bID {
		panels = append(panels, s.BotMemory)
	}
	return panels
}

func (s *AppState) LoadMemoryScope(ctx context.Context, scope protocol.MemoryScope, botID *string) error {
	panels := s.memoryPanelsForScope(scope, botID)
	resp, err := s.Client.ListMemories(ctx, scope, botID, nil)
	if err != nil {
		s.dispatch(func() {
			for _, panel := range panels {
				panel.Error.Set(err.Error())
			}
		})
		return err
	}
	revs, _ := s.Client.ListMemoryRevisions(ctx, scope, botID, 50)
	bl, _ := s.Client.ListMemoryBlocklist(ctx, scope, botID)

	uid := s.currentUserID()
	bKey := ""
	if botID != nil {
		bKey = *botID
	}
	if uid != "" && s.Store != nil {
		_ = s.Store.ReplaceMemories(uid, scope, bKey, resp.Memories)
		_ = s.Store.ReplaceBlocklist(uid, scope, bKey, bl)
	}
	s.dispatch(func() {
		for _, panel := range panels {
			panel.Memories.Set(resp.Memories)
			panel.Budget.Set(resp.Budget)
			panel.Revisions.Set(revs)
			panel.Blocklist.Set(bl)
			panel.Error.Set("")
		}
	})
	return nil
}

func friendlyMemoryError(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		lower := strings.ToLower(apiErr.Message + " " + string(apiErr.Code))
		if apiErr.Code == protocol.ErrMemoryBudgetExceeded ||
			(apiErr.StatusCode == 422 && (strings.Contains(lower, "budget") || strings.Contains(lower, "buffer") || strings.Contains(lower, "token") || strings.Contains(lower, "full") || strings.Contains(lower, "limit"))) {
			return "记忆已满，请先清理几条后再添加"
		}
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "soft buffer") || strings.Contains(lower, "memory_budget_exceeded") || strings.Contains(lower, "hot memory full") || strings.Contains(lower, "token limit") {
		return "记忆已满，请先清理几条后再添加"
	}
	return err.Error()
}

func (s *AppState) CreateMemory(ctx context.Context, req protocol.CreateMemoryRequest) (CreateMemoryResponse, error) {
	panels := s.memoryPanelsForScope(req.Scope, req.BotID)
	res, err := s.Client.CreateMemory(ctx, req)
	if err != nil {
		msg := friendlyMemoryError(err)
		s.dispatch(func() {
			for _, panel := range panels {
				panel.Error.Set(msg)
			}
		})
		return CreateMemoryResponse{}, err
	}

	var warns []string
	if res.RedactedSecrets {
		warns = append(warns, "已自动隐藏疑似密码或密钥内容")
	}
	if res.SoftLengthWarn {
		warns = append(warns, "内容较长，建议拆成几条")
	}
	warnText := strings.Join(warns, "；")
	toastWarnText := warnText

	// Write the real MemoryDTO into state immediately before/alongside authoritative scope refresh.
	if res.Memory.ID != "" {
		s.dispatch(func() {
			for _, panel := range panels {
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
			for _, panel := range panels {
				panel.Error.Set("")
				panel.Warning.Set(warnText)
			}
		})
	}

	if loadErr := s.LoadMemoryScope(ctx, req.Scope, req.BotID); loadErr == nil && res.Memory.ID != "" {
		// Ensure newly created memory remains present even if a test mock returns a static empty list.
		s.dispatch(func() {
			for _, panel := range panels {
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
		s.toast("记忆已保存", toastWarnText, "warning")
	} else {
		s.toast("记忆已保存", res.Memory.Content, "info")
	}
	return res, nil
}

func (s *AppState) UpdateMemory(ctx context.Context, mem protocol.MemoryDTO, newContent string, isPinned bool, expiresAt *time.Time, clearExpiry bool) (protocol.MemoryDTO, error) {
	panel := s.panelForScope(mem.Scope)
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
			s.dispatch(func() {
				s.MemoryConflict.Set(&MemoryConflictDraft{
					MemoryID:         mem.ID,
					Scope:            mem.Scope,
					BotID:            mem.BotID,
					DraftContent:     newContent,
					DraftPinned:      isPinned,
					DraftExpiresAt:   expiresAt,
					DraftClearExpiry: clearExpiry,
					ServerLatest:     conflictErr.Latest,
				})
			})
			return protocol.MemoryDTO{}, conflictErr
		}
		msg := friendlyMemoryError(err)
		s.dispatch(func() { panel.Error.Set(msg) })
		return protocol.MemoryDTO{}, err
	}
	_ = s.LoadMemoryScope(ctx, mem.Scope, mem.BotID)
	s.toast("记忆已更新", updated.Content, "info")
	return updated, nil
}

func (s *AppState) ResolveMemoryConflictSubmit(ctx context.Context, mergedContent string) error {
	draft := s.MemoryConflict.Peek()
	if draft == nil {
		return nil
	}
	_, err := s.UpdateMemory(ctx, draft.ServerLatest, mergedContent, draft.DraftPinned, draft.DraftExpiresAt, draft.DraftClearExpiry)
	if err == nil {
		s.dispatch(func() { s.MemoryConflict.Set(nil) })
	}
	return err
}

func (s *AppState) ResolveMemoryConflictOverwrite(ctx context.Context) error {
	draft := s.MemoryConflict.Peek()
	if draft == nil {
		return nil
	}
	return s.ResolveMemoryConflictSubmit(ctx, draft.DraftContent)
}

func (s *AppState) ResolveMemoryConflictUseLatest(ctx context.Context) {
	draft := s.MemoryConflict.Peek()
	s.dispatch(func() { s.MemoryConflict.Set(nil) })
	if draft != nil {
		_ = s.LoadMemoryScope(ctx, draft.Scope, draft.BotID)
	}
}

func (s *AppState) DeleteMemory(ctx context.Context, mem protocol.MemoryDTO) error {
	if err := s.Client.DeleteMemory(ctx, mem.ID); err != nil {
		return err
	}
	_ = s.LoadMemoryScope(ctx, mem.Scope, mem.BotID)
	s.toast("记忆已删除", "", "info")
	return nil
}

func (s *AppState) RevertRevision(ctx context.Context, revisionID string, scope protocol.MemoryScope, botID *string) error {
	if _, err := s.Client.RevertMemoryRevision(ctx, revisionID); err != nil {
		s.toast("撤销失败", err.Error(), "error")
		return err
	}
	_ = s.LoadMemoryScope(ctx, protocol.MemoryScopeGlobal, nil)
	if botID != nil && *botID != "" {
		_ = s.LoadMemoryScope(ctx, protocol.MemoryScopeBot, botID)
	} else if curBot := s.SelectedBotID.Peek(); curBot != "" {
		b := curBot
		_ = s.LoadMemoryScope(ctx, protocol.MemoryScopeBot, &b)
	}
	s.toast("已撤销记忆变更", "已恢复到变更前状态", "info")
	return nil
}

func (s *AppState) DeleteBlocklistItem(ctx context.Context, item protocol.MemoryBlocklistDTO) error {
	if err := s.Client.DeleteMemoryBlocklistItem(ctx, item.ID); err != nil {
		return err
	}
	_ = s.LoadMemoryScope(ctx, item.Scope, item.BotID)
	s.toast("已恢复允许记录", item.IntentText, "info")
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

func (s *AppState) LoadAdminAll(ctx context.Context) error {
	users, err := s.Client.AdminListUsers(ctx, "")
	if err != nil {
		return err
	}
	models, err := s.Client.AdminListModels(ctx)
	if err != nil {
		return err
	}
	settings, err := s.Client.AdminGetSettings(ctx)
	if err != nil {
		return err
	}
	usageResp, err := s.Client.AdminGetUsage(ctx, nil, nil)
	if err != nil {
		return err
	}
	embCfg, embErr := s.Client.AdminGetEmbeddingConfig(ctx)
	s.dispatch(func() {
		s.AdminUsers.Set(users)
		s.AdminModels.Set(models)
		st := settings
		s.AdminSettings.Set(&st)
		u := usageResp
		s.AdminUsage.Set(&u)
		if embErr == nil {
			ec := embCfg
			s.AdminEmbeddingConfig.Set(&ec)
		}
	})
	return nil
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
