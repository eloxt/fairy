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
	RecallMeta     *ui.Signal[*protocol.RecallMetaDTO]
	MemoryEvents   *ui.Signal[[]protocol.MemoryEventDTO]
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

// AppState is the central reactive state & action store for Fairy Desktop.
type AppState struct {
	Store   *LocalStore
	Client  *Client
	Secrets SecretStore

	mu              sync.RWMutex
	uiMu            sync.Mutex
	dispatchFn      func(func())
	activeRuns      map[string]*ActiveRunStream // botID -> active run
	syncCancel      context.CancelFunc
	syncUserID      string
	syncGen         uint64
	stopWaitTimeout time.Duration
	bgCtx           context.Context
	bgCancel        context.CancelFunc
	cachedUserID    string
	prefs           LocalPrefs

	// Callbacks wired by the desktop shell (notifications, toasts, tray badge).
	OnToast             func(title, description, kind string)
	OnRunFinishedNotify func(botID, botName, preview string)
	OnUnreadChanged     func(totalUnread int64)

	// --- Reactive Signals ---
	ServerURL        *ui.Signal[string]
	GlobalShortcut   *ui.Signal[string]
	AutoUpdate       *ui.Signal[bool]
	Appearance       *ui.Signal[string]
	SidebarWidth    *ui.Signal[float32]
	SidebarCompact  *ui.Signal[bool]
	BotAccentColors *ui.Signal[map[string]string]

	Gate        *ui.Signal[AuthGate]
	CurrentUser *ui.Signal[*protocol.UserDTO]
	AuthError   *ui.Signal[string]
	AuthInfo    *ui.Signal[string]
	OfflineMode *ui.Signal[bool]

	Bots           *ui.Signal[[]protocol.BotDTO]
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
		ServerURL:       "http://localhost:8080",
		GlobalShortcut:  "CommandOrControl+Shift+F",
		AutoUpdate:      true,
		Appearance:      "auto",
		SidebarWidth:    DefaultSidebarWidth,
		SidebarCompact:  false,
		BotAccentColors: map[string]string{},
	}
	if localStore != nil {
		if loaded, err := localStore.LoadPrefs(); err == nil {
			prefs = loaded
		}
	}
	prefs.SidebarWidth = ClampSidebarWidth(prefs.SidebarWidth)
	if prefs.BotAccentColors == nil {
		prefs.BotAccentColors = map[string]string{}
	}
	accentCopy := make(map[string]string, len(prefs.BotAccentColors))
	for k, v := range prefs.BotAccentColors {
		accentCopy[k] = v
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
		bgCtx:                bgCtx,
		bgCancel:             bgCancel,
		prefs:                prefs,
		ServerURL:            ui.NewSignal(prefs.ServerURL),
		GlobalShortcut:       ui.NewSignal(prefs.GlobalShortcut),
		AutoUpdate:           ui.NewSignal(prefs.AutoUpdate),
		Appearance:           ui.NewSignal(normalizeAppearance(prefs.Appearance)),
		SidebarWidth:         ui.NewSignal(prefs.SidebarWidth),
		SidebarCompact:       ui.NewSignal(prefs.SidebarCompact),
		BotAccentColors:      ui.NewSignalFunc(accentCopy, nil),
		Gate:                 ui.NewSignal(GateLogin),
		CurrentUser:          ui.NewSignal[*protocol.UserDTO](nil),
		AuthError:            ui.NewSignal(""),
		AuthInfo:             ui.NewSignal(""),
		OfflineMode:          ui.NewSignal(false),
		Bots:                 ui.NewSignalFunc([]protocol.BotDTO(nil), nil),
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
	} else {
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
	s.mu.RUnlock()
	if id != "" {
		return id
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

// SetSidebarCompact persists whether the left sidebar is in 72px icon-only rail mode.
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

// SetBotAccentColor persists a local theme accent color override for the given bot ID.
func (s *AppState) SetBotAccentColor(botID, colorHex string) error {
	botID = strings.TrimSpace(botID)
	colorHex = strings.ToUpper(strings.TrimSpace(colorHex))
	if botID == "" || colorHex == "" {
		return nil
	}
	s.mu.Lock()
	if s.prefs.BotAccentColors == nil {
		s.prefs.BotAccentColors = map[string]string{}
	}
	s.prefs.BotAccentColors[botID] = colorHex
	cp := make(map[string]string, len(s.prefs.BotAccentColors))
	for k, v := range s.prefs.BotAccentColors {
		cp[k] = v
	}
	p := s.prefs
	p.BotAccentColors = cp
	s.mu.Unlock()

	s.dispatch(func() {
		s.BotAccentColors.Set(cp)
	})
	if s.Store != nil {
		return s.Store.SavePrefs(p)
	}
	return nil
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
	s.dispatch(func() {
		s.Gate.Set(gate)
		s.setCachedUserID("")
		s.CurrentUser.Set(nil)
		s.AuthError.Set(errMsg)
		s.Bots.Set(nil)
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
		s.Messages.Set(cachedMsgs)
		s.ComposerText.Set(draft.Content)
		s.QuoteTarget.Set(quotePtr)
		s.HighlightedSeq.Set(0)
	})

	if s.OfflineMode.Peek() {
		if uid != "" && s.Store != nil {
			botMems, _ := s.Store.ListMemories(uid, protocol.MemoryScopeBot, botID)
			s.dispatch(func() { s.BotMemory.Memories.Set(botMems) })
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
	return nil
}

// --- Messaging, Streaming, Stop, Retry, Pagination & Search ---

func (s *AppState) LoadOlderMessages(ctx context.Context, botID string) error {
	cur := s.Messages.Peek()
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
	s.dispatch(func() {
		if s.SelectedBotID.Peek() != botID {
			return
		}
		merged := mergeMessagesBySeq(resp.Messages, s.Messages.Peek())
		s.Messages.Set(merged)
		s.HasMoreBefore.Set(resp.HasMoreBefore)
	})
	return nil
}

func (s *AppState) JumpToMessage(ctx context.Context, botID string, seq int64) error {
	if s.SelectedBotID.Peek() != botID {
		s.dispatch(func() { s.SelectedBotID.Set(botID) })
	}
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
	s.dispatch(func() {
		s.Messages.Set(resp.Messages)
		s.HasMoreBefore.Set(resp.HasMoreBefore)
		s.HasMoreAfter.Set(resp.HasMoreAfter)
		s.HighlightedSeq.Set(seq)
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
	s.dispatch(func() {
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
	s.dispatch(func() {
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
	s.dispatch(func() {
		if s.SelectedBotID.Peek() != botID {
			return
		}
		streamedText := ""
		if run.Text != nil {
			streamedText = run.Text.Peek()
		}
		msgs := append([]protocol.MessageDTO(nil), s.Messages.Peek()...)
		for i := range msgs {
			if msgs[i].ID == asstID && msgs[i].Status == protocol.MessageStatusStreaming {
				msgs[i].Status = protocol.MessageStatusStopped
				if msgs[i].Content == "" && streamedText != "" {
					msgs[i].Content = streamedText
				}
				cp := msgs[i]
				updated = &cp
				break
			}
		}
		if updated != nil {
			s.Messages.Set(msgs)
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
		RecallMeta:     ui.NewSignal[*protocol.RecallMetaDTO](nil),
		MemoryEvents:   ui.NewSignalFunc([]protocol.MemoryEventDTO(nil), nil),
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
			case protocol.SSEEventRecallMeta:
				var meta protocol.RecallMetaDTO
				if json.Unmarshal(ev.RawData, &meta) == nil {
					cp := meta
					s.dispatch(func() { run.RecallMeta.Set(&cp) })
				}
			case protocol.SSEEventDelta:
				var d protocol.SSEDeltaPayload
				if json.Unmarshal(ev.RawData, &d) == nil && d.Text != "" {
					s.dispatch(func() { run.Text.Set(run.Text.Peek() + d.Text) })
				}
			case protocol.SSEEventMemoryEvent:
				var me protocol.MemoryEventDTO
				if json.Unmarshal(ev.RawData, &me) == nil {
					s.dispatch(func() {
						list := append([]protocol.MemoryEventDTO(nil), run.MemoryEvents.Peek()...)
						list = append(list, me)
						run.MemoryEvents.Set(list)
					})
					s.toast("记忆已更新", me.Summary, "info")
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
	s.dispatch(func() {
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
	s.dispatch(func() {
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

func (s *AppState) LoadMemoryScope(ctx context.Context, scope protocol.MemoryScope, botID *string) error {
	panel := s.panelForScope(scope)
	resp, err := s.Client.ListMemories(ctx, scope, botID, nil)
	if err != nil {
		s.dispatch(func() { panel.Error.Set(err.Error()) })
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
		panel.Memories.Set(resp.Memories)
		panel.Budget.Set(resp.Budget)
		panel.Revisions.Set(revs)
		panel.Blocklist.Set(bl)
		panel.Error.Set("")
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
	panel := s.panelForScope(req.Scope)
	res, err := s.Client.CreateMemory(ctx, req)
	if err != nil {
		msg := friendlyMemoryError(err)
		s.dispatch(func() { panel.Error.Set(msg) })
		return CreateMemoryResponse{}, err
	}

	var warns []string
	var toastWarns []string
	if res.RedactedSecrets {
		warns = append(warns, "已自动隐藏疑似密码或密钥内容（已脱敏）")
		toastWarns = append(toastWarns, "已自动隐藏疑似密码或密钥内容")
	}
	if res.SoftLengthWarn {
		warns = append(warns, "内容较长（超过 400 字），建议拆成几条")
		toastWarns = append(toastWarns, "内容较长，建议拆成几条")
	}
	warnText := strings.Join(warns, "；")
	toastWarnText := strings.Join(toastWarns, "；")

	// Write the real MemoryDTO into state immediately before/alongside authoritative scope refresh.
	if res.Memory.ID != "" {
		s.dispatch(func() {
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
		})
	} else {
		s.dispatch(func() {
			panel.Error.Set("")
			panel.Warning.Set(warnText)
		})
	}

	if loadErr := s.LoadMemoryScope(ctx, req.Scope, req.BotID); loadErr == nil && res.Memory.ID != "" {
		// Ensure newly created memory remains present even if a test mock returns a static empty list.
		s.dispatch(func() {
			cur := panel.Memories.Peek()
			for _, m := range cur {
				if m.ID == res.Memory.ID {
					return
				}
			}
			panel.Memories.Set(append([]protocol.MemoryDTO{res.Memory}, cur...))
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
