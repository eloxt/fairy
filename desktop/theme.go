package main

import (
	"fmt"
	"math"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/command"

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/desktop/rearview"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	RouteChat     = "chat"
	RouteSettings = "settings"
	RouteAdmin    = "admin"
)

const (
	SettingsTabGeneral    = 0
	SettingsTabAccount    = 1
	SettingsTabProfile    = 2
	SettingsTabUsage      = 3
	SettingsTabLocalTools = 4
)

const (
	AdminTabModels      = 0
	AdminTabConnections = 1
	AdminTabUsers       = 2
	AdminTabSystem      = 3
	AdminTabUsage       = 4
)

const (
	InspectorTabMemory    = 0
	InspectorTabSchedules = 1
	InspectorTabConfig    = 2
)

// --- V4.1 Motion Curves & Restrained Durations (120ms - 240ms) ---

var (
	easeGlide = ui.CubicBezier(0.22, 1, 0.36, 1)
	easePop   = ui.CubicBezier(0.34, 1.35, 0.64, 1)

	animSidebar240   = ui.Animation{Duration: 240 * time.Millisecond, Ease: easeGlide}
	animInspector240 = ui.Animation{Duration: 240 * time.Millisecond, Ease: easeGlide}
	animBotSwitch180 = ui.Animation{Duration: 180 * time.Millisecond, Ease: easeGlide}
	animSearch200    = ui.Animation{Duration: 200 * time.Millisecond, Ease: easeGlide}
	animTabPill220   = ui.Animation{Duration: 220 * time.Millisecond, Ease: easeGlide}
	animTabPanel190  = ui.Animation{Duration: 190 * time.Millisecond, Ease: easeGlide}
	animMessageIn200 = ui.Animation{Duration: 200 * time.Millisecond, Ease: easeGlide}
	animScrollBtn180 = ui.Animation{Duration: 180 * time.Millisecond, Ease: easePop}
	animPop200       = ui.Animation{Duration: 200 * time.Millisecond, Ease: easePop}
	animPop220       = ui.Animation{Duration: 220 * time.Millisecond, Ease: easePop}
	animHover150     = ui.Animation{Duration: 150 * time.Millisecond, Ease: easeGlide}
	animHover140     = ui.Animation{Duration: 140 * time.Millisecond, Ease: easeGlide}
	animQuote180     = ui.Animation{Duration: 180 * time.Millisecond, Ease: easeGlide}
	animPress120     = ui.Animation{Duration: 120 * time.Millisecond, Ease: easeGlide}
	animModal200     = ui.Animation{Duration: 200 * time.Millisecond, Ease: easePop}
	animCapBar240    = ui.Animation{Duration: 240 * time.Millisecond, Ease: easeGlide}
	animDropzone160  = ui.Animation{Duration: 160 * time.Millisecond, Ease: easeGlide}
)

// ShellUI holds desktop view-layer navigation and dialog signals (decoupled from model.AppState).
type ShellUI struct {
	App               *model.AppState
	ActiveRoute       *ui.Signal[string]
	SettingsTab       *ui.Signal[int]
	AdminTab          *ui.Signal[int]
	InspectorOpen     *ui.Signal[bool]
	InspectorTab      *ui.Signal[int]
	ChatSearchOpen       *ui.Signal[bool]
	ConnectionsModalOpen *ui.Signal[bool]
	ConnectionsLoadErr   *ui.Signal[string]
	ConnectionsLoading   *ui.Signal[bool]
	connLoadSeq          atomic.Uint64
	SidebarDragging      *ui.Signal[bool]
	PaletteState      *command.State
	GlobalSearchHits  *ui.Signal[[]protocol.SearchMessageHitDTO]
	NewBotDialogOpen  *ui.Signal[bool]

	// V4.5 Section & Sidebar Context Menu Dialogs (never force-switch SelectedBotID).
	SectionDialogOpen        *ui.Signal[bool]
	SectionDialogMode        *ui.Signal[string] // "create" | "rename"
	SectionDialogTargetID    *ui.Signal[string]
	SectionDialogMoveBotID   *ui.Signal[string]
	SectionDialogName        *ui.Signal[string]
	DeleteSectionConfirmOpen *ui.Signal[bool]
	DeleteSectionTarget      *ui.Signal[*protocol.BotSectionDTO]
	DeleteBotConfirmOpen     *ui.Signal[bool]
	DeleteBotTarget          *ui.Signal[*protocol.BotDTO]
	DeleteBotSourceWindow    *ui.Signal[string]

	// V4.5 Focused Single-Bot Standalone Window Manager (shared state keyed by botID).
	StandaloneWindows *StandaloneWindowManager

	// V2.5-B QuickChat Global Instant Floating Panel Manager.
	QuickChat *QuickChatManager

	// V2.5-C Plan A+ Signed Auto-Updater & Privacy-First Local Rearview Ledger.
	Updater  *UpdateManager
	Rearview *rearview.Ledger

	// WindowFocused tracks whether the main desktop window currently has OS focus (P0-2).
	// Defaults to true so headless UI tests run identically to a focused window.
	WindowFocused *ui.Signal[bool]

	// HugeMsgModal hosts the virtualized 4 KiB full-text viewer for >64 KiB messages (P1-3).
	HugeMsgModal *hugeMessageModalState

	// Optional hook registered by active sidebar drag tracker so root Escape handler cancels drag without shadowing.
	CancelSidebarDrag func() bool

	// PlatformOS optionally overrides runtime.GOOS ("darwin" / "windows") in tests.
	PlatformOS string

	// Optional callbacks wired to OS shell (global shortcut, updater & native file pickers/clipboard).
	OnShortcutChanged           func(accelerator string) error
	OnQuickChatShortcutChanged  func(accelerator string) error
	OnCheckUpdates              func()
	OnAutoUpdateSet             func(on bool)
	PickAvatarFile              func() (string, error)
	PickConnectorIconFile       func() (string, error)
	PickAttachmentFiles         func() ([]string, error)
	PickAuthorizedDirs          func() ([]string, error)
	CheckScreenRecording        func() clienttools.ScreenRecordingStatus
	OpenScreenRecordingSettings func() error
	CheckAccessibility          func() quickchat.AccessibilityStatus
	OpenAccessibilitySettings   func() error
	SaveAttachmentFile          func(defaultName string) (string, error)
	SaveCSVFile                 func(defaultName string) (string, error)
	SaveDiagnosticLogFile       func(defaultName string) (string, error)
	WriteClipboard              func(text string)
	OpenLocalFile               func(path string) error
	RevealLocalPath             func(path string) error
	OpenExternalURL             func(rawURL string) error
	ReadClipboardFiles          func() ([]string, error)
	ReadClipboardImage          func() []byte

	// V2.1 Main window Lightbox state (standalone windows own their own window-scoped lightboxState).
	MainLightbox *lightboxState

	// Persistent ask_user_question drafts keyed by question ID (P0-4: survives scroll recycle & stream rebuilds).
	questionDraftsMu sync.Mutex
	questionDrafts   map[string]*questionCardDraft

	// Persistent todo_write collapse state keyed by message ID (P2-3: survives scroll recycle).
	todoCollapsedMu sync.Mutex
	todoCollapsed   map[string]*ui.Signal[bool]

	// Cached decoded user avatar bitmap keyed by UserAvatarSnapshot.Version.
	avatarMu        sync.Mutex
	avatarBitmapVer uint64
	avatarBitmapLen int
	avatarBitmap    *ui.Bitmap

	// Cached decoded OAuth connector icon bitmaps keyed by "appID|iconURL" with userID isolation.
	connIconBmpMu     sync.Mutex
	connIconBmpUserID string
	connIconBitmaps   map[string]*ui.Bitmap

	// Cached decoded attachment thumbnail bitmaps with userID & botID isolation.
	attBmpMu          sync.Mutex
	attBmpUserID      string
	attThumbBitmaps   map[string]*ui.Bitmap
	attThumbBotIDs    map[string]string
	draftThumbBitmaps map[string]*ui.Bitmap
	draftThumbBotIDs  map[string]string

	// Thread-safe mirror of ActiveRoute for background notification focus checks.
	cachedRoute atomic.Value

	// Reference count of view-local blocking modals (e.g. Inspector schedule/memory dialogs)
	// registered via BindBlockingModal so Chat shortcuts (1..9, Escape) never leak through.
	blockingModalCount atomic.Int32

	// Per-window active depth of open V6.1 DialogBase modals/alerts (isolated by *ui.Context)
	// so nested second-layer overlays in the same window step down scrim opacity without
	// affecting top-level modals opened in another window (e.g. main vs standalone).
	modalDepthMu    sync.Mutex
	modalDepthByCtx map[*ui.Context]int32
}

// pushModalLayer increments the active V6.1 modal depth for ctx and returns the depth BEFORE increment.
func (sh *ShellUI) pushModalLayer(ctx *ui.Context) int32 {
	if sh == nil {
		return 0
	}
	sh.modalDepthMu.Lock()
	defer sh.modalDepthMu.Unlock()
	if sh.modalDepthByCtx == nil {
		sh.modalDepthByCtx = make(map[*ui.Context]int32)
	}
	before := sh.modalDepthByCtx[ctx]
	sh.modalDepthByCtx[ctx] = before + 1
	return before
}

// popModalLayer decrements the active V6.1 modal depth for ctx and deletes the entry when <= 0.
func (sh *ShellUI) popModalLayer(ctx *ui.Context) {
	if sh == nil {
		return
	}
	sh.modalDepthMu.Lock()
	defer sh.modalDepthMu.Unlock()
	if sh.modalDepthByCtx == nil {
		return
	}
	cur := sh.modalDepthByCtx[ctx]
	if cur <= 1 {
		delete(sh.modalDepthByCtx, ctx)
		return
	}
	sh.modalDepthByCtx[ctx] = cur - 1
}

// activeModalDepth returns the current number of open V6.1 modal/alert layers in ctx.
func (sh *ShellUI) activeModalDepth(ctx *ui.Context) int32 {
	if sh == nil {
		return 0
	}
	sh.modalDepthMu.Lock()
	defer sh.modalDepthMu.Unlock()
	return sh.modalDepthByCtx[ctx]
}

// PushBlockingModal increments the active view-local blocking modal counter.
func (sh *ShellUI) PushBlockingModal() {
	if sh == nil {
		return
	}
	sh.blockingModalCount.Add(1)
}

// PopBlockingModal decrements the active view-local blocking modal counter (clamped at 0).
func (sh *ShellUI) PopBlockingModal() {
	if sh == nil {
		return
	}
	for {
		cur := sh.blockingModalCount.Load()
		if cur <= 0 {
			return
		}
		if sh.blockingModalCount.CompareAndSwap(cur, cur-1) {
			return
		}
	}
}

// BindBlockingModal ties a view-local dialog's open signal to ShellUI.HasBlockingModalOpen
// with automatic cleanup on unmount. Performs no signal writes.
func (sh *ShellUI) BindBlockingModal(openSig *ui.Signal[bool]) {
	if sh == nil || openSig == nil {
		return
	}
	pushed := false
	ui.Watch(openSig.Get, func(open, _ bool) {
		if open && !pushed {
			sh.PushBlockingModal()
			pushed = true
		} else if !open && pushed {
			sh.PopBlockingModal()
			pushed = false
		}
	})
	ui.OnCleanup(func() {
		if pushed {
			sh.PopBlockingModal()
			pushed = false
		}
	})
}

// HasBlockingModalOpen reports whether any top-level modal, dialog, command palette, or
// lightbox overlay is currently open and should block underlying Chat keyboard shortcuts.
func (sh *ShellUI) HasBlockingModalOpen() bool {
	if sh == nil {
		return false
	}
	if sh.blockingModalCount.Load() > 0 {
		return true
	}
	if sh.HugeMsgModal != nil && sh.HugeMsgModal.Open != nil && sh.HugeMsgModal.Open.Peek() {
		return true
	}
	if sh.PaletteState != nil && sh.PaletteState.Open != nil && sh.PaletteState.Open.Peek() {
		return true
	}
	if sh.ConnectionsModalOpen != nil && sh.ConnectionsModalOpen.Peek() {
		return true
	}
	if sh.NewBotDialogOpen != nil && sh.NewBotDialogOpen.Peek() {
		return true
	}
	if sh.SectionDialogOpen != nil && sh.SectionDialogOpen.Peek() {
		return true
	}
	if sh.DeleteSectionConfirmOpen != nil && sh.DeleteSectionConfirmOpen.Peek() {
		return true
	}
	if sh.DeleteBotConfirmOpen != nil && sh.DeleteBotConfirmOpen.Peek() {
		return true
	}
	if sh.MainLightbox != nil && sh.MainLightbox.open != nil && sh.MainLightbox.open.Peek() {
		return true
	}
	return false
}

func NewShellUI(app *model.AppState) *ShellUI {
	pal := command.NewState()
	pal.Label = tUI("palette.label")
	pal.Placeholder = tUI("palette.placeholder")
	pal.EmptyText = tUI("palette.empty")
	pal.Width = 620
	pal.Height = 420

	sh := &ShellUI{
		App:                         app,
		ActiveRoute:                 ui.NewSignal(RouteChat),
		SettingsTab:                 ui.NewSignal(SettingsTabGeneral),
		AdminTab:                    ui.NewSignal(AdminTabModels),
		InspectorOpen:               ui.NewSignal(false),
		InspectorTab:                ui.NewSignal(InspectorTabMemory),
		ChatSearchOpen:              ui.NewSignal(false),
		ConnectionsModalOpen:        ui.NewSignal(false),
		ConnectionsLoadErr:          ui.NewSignal(""),
		ConnectionsLoading:          ui.NewSignal(false),
		SidebarDragging:             ui.NewSignal(false),
		PaletteState:                pal,
		GlobalSearchHits:            ui.NewSignalFunc([]protocol.SearchMessageHitDTO(nil), nil),
		NewBotDialogOpen:            ui.NewSignal(false),
		SectionDialogOpen:           ui.NewSignal(false),
		SectionDialogMode:           ui.NewSignal("create"),
		SectionDialogTargetID:       ui.NewSignal(""),
		SectionDialogMoveBotID:      ui.NewSignal(""),
		SectionDialogName:           ui.NewSignal(""),
		DeleteSectionConfirmOpen:    ui.NewSignal(false),
		DeleteSectionTarget:         ui.NewSignal[*protocol.BotSectionDTO](nil),
		DeleteBotConfirmOpen:        ui.NewSignal(false),
		DeleteBotTarget:             ui.NewSignal[*protocol.BotDTO](nil),
		DeleteBotSourceWindow:       ui.NewSignal(""),
		WindowFocused:               ui.NewSignal(true),
		HugeMsgModal:                newHugeMessageModalState(),
		PickAvatarFile:              defaultPickAvatarFile,
		PickConnectorIconFile:       defaultPickConnectorIconFile,
		PickAttachmentFiles:         defaultPickAttachmentFiles,
		PickAuthorizedDirs:          defaultPickAuthorizedDirs,
		OpenScreenRecordingSettings: clienttools.OpenScreenRecordingSettings,
		SaveAttachmentFile:          defaultSaveAttachmentFile,
		SaveCSVFile:                 defaultSaveCSVFile,
		SaveDiagnosticLogFile:       defaultSaveDiagnosticLogFile,
		WriteClipboard:              mygo.Clipboard.WriteText,
		OpenLocalFile:               defaultOpenLocalFile,
		RevealLocalPath:             defaultRevealLocalPath,
		OpenExternalURL:             defaultOpenExternalURL,
		ReadClipboardFiles:          defaultReadClipboardFiles,
		ReadClipboardImage:          defaultReadClipboardImage,
		MainLightbox:                newLightboxState(),
		questionDrafts:              make(map[string]*questionCardDraft),
		todoCollapsed:               make(map[string]*ui.Signal[bool]),
		attThumbBitmaps:             make(map[string]*ui.Bitmap),
		attThumbBotIDs:              make(map[string]string),
		draftThumbBitmaps:           make(map[string]*ui.Bitmap),
		draftThumbBotIDs:            make(map[string]string),
		connIconBitmaps:             make(map[string]*ui.Bitmap),
		modalDepthByCtx:             make(map[*ui.Context]int32),
	}
	sh.StandaloneWindows = NewStandaloneWindowManager(sh)
	sh.QuickChat = NewQuickChatManager(sh)
	sh.Rearview = rearview.NewLedger("")
	sh.Updater = NewUpdateManager(app, sh.Rearview)
	nativeProber := quickchat.NewNativeProber()
	sh.CheckAccessibility = nativeProber.CheckAccessibility
	sh.OpenAccessibilitySettings = nativeProber.OpenAccessibilitySettings
	sh.cachedRoute.Store(RouteChat)
	if app != nil {
		prevDeleted := app.OnBotDeleted
		app.OnBotDeleted = func(botID string) {
			sh.StandaloneWindows.CloseForBot(botID)
			if sh.QuickChat != nil {
				sh.QuickChat.HandleBotDeleted(botID)
			}
			if sh.MainLightbox != nil {
				app.RunOnUI(func() {
					sh.MainLightbox.CloseIfBot(botID)
				})
			}
			sh.clearBotAttachmentBitmaps(botID)
			if prevDeleted != nil {
				prevDeleted(botID)
			}
		}
		app.HasOpenWindowForBot = func(botID string) bool {
			return sh.StandaloneWindows.HasOpen(botID)
		}
	}
	return sh
}

func (sh *ShellUI) IsMacOS() bool {
	if sh != nil && sh.PlatformOS != "" {
		return sh.PlatformOS == "darwin"
	}
	return runtime.GOOS == "darwin"
}

func (sh *ShellUI) ShortcutLabel(mac, win string) string {
	if sh != nil && sh.IsMacOS() {
		return mac
	}
	return win
}

func (sh *ShellUI) clearQuestionDrafts() {
	if sh == nil {
		return
	}
	sh.questionDraftsMu.Lock()
	sh.questionDrafts = make(map[string]*questionCardDraft)
	sh.questionDraftsMu.Unlock()
}

func (sh *ShellUI) deleteQuestionDraft(questionID string) {
	if sh == nil || questionID == "" {
		return
	}
	sh.questionDraftsMu.Lock()
	delete(sh.questionDrafts, questionID)
	sh.questionDraftsMu.Unlock()
}

func (sh *ShellUI) todoCollapsedSignal(msgID string, defaultCollapsed bool) *ui.Signal[bool] {
	if sh == nil || msgID == "" {
		return ui.NewSignal(defaultCollapsed)
	}
	sh.todoCollapsedMu.Lock()
	defer sh.todoCollapsedMu.Unlock()
	if sh.todoCollapsed == nil {
		sh.todoCollapsed = make(map[string]*ui.Signal[bool])
	}
	sig, ok := sh.todoCollapsed[msgID]
	if !ok {
		sig = ui.NewSignal(defaultCollapsed)
		sh.todoCollapsed[msgID] = sig
	}
	return sig
}

func (sh *ShellUI) clearTodoCollapsed() {
	if sh == nil {
		return
	}
	sh.todoCollapsedMu.Lock()
	sh.todoCollapsed = make(map[string]*ui.Signal[bool])
	sh.todoCollapsedMu.Unlock()
}

func (sh *ShellUI) ControlRadius() float32 {
	if sh != nil && sh.IsMacOS() {
		return 10
	}
	return 8
}

func (sh *ShellUI) PillRadius() float32 {
	return 999
}

func (sh *ShellUI) ToggleSidebar() {
	if sh == nil || sh.App == nil {
		return
	}
	nextCompact := !sh.App.SidebarCompact.Peek()
	if sh.SidebarDragging.Peek() {
		sh.SidebarDragging.Set(false)
		_ = sh.App.SetSidebarState(sh.App.SidebarWidth.Peek(), nextCompact)
		return
	}
	_ = sh.App.SetSidebarCompact(nextCompact)
}

func (sh *ShellUI) ReloadConnectionsOverview() {
	if sh == nil || sh.App == nil {
		return
	}
	gen := sh.connLoadSeq.Add(1)
	if sh.ConnectionsLoadErr != nil {
		sh.ConnectionsLoadErr.Set("")
	}
	if sh.ConnectionsLoading != nil {
		sh.ConnectionsLoading.Set(true)
	}
	sessCtx := sh.App.SessionContext()
	go func() {
		_, err := sh.App.LoadConnectionsOverview(sessCtx)
		sh.App.RunOnUI(func() {
			if sh.connLoadSeq.Load() != gen {
				return
			}
			if sh.ConnectionsLoading != nil {
				sh.ConnectionsLoading.Set(false)
			}
			if sh.ConnectionsLoadErr != nil {
				if err != nil {
					sh.ConnectionsLoadErr.Set(formatAdminAPIError(err))
				} else {
					sh.ConnectionsLoadErr.Set("")
				}
			}
		})
	}()
}

func (sh *ShellUI) OpenConnectionsModal() {
	if sh == nil || sh.App == nil {
		return
	}
	if sh.ConnectionsModalOpen != nil {
		sh.ConnectionsModalOpen.Set(true)
	}
	sh.ReloadConnectionsOverview()
}

func (sh *ShellUI) ResetSidebarWidth() {
	if sh == nil || sh.App == nil {
		return
	}
	_ = sh.App.SetSidebarState(model.DefaultSidebarWidth, false)
}

func (sh *ShellUI) ResetInspectorWidth() {
	if sh == nil || sh.App == nil {
		return
	}
	_ = sh.App.ResetInspectorWidth()
}

func (sh *ShellUI) OpenCreateSectionDialog(moveBotID string) {
	if sh == nil {
		return
	}
	sh.SectionDialogMode.Set("create")
	sh.SectionDialogTargetID.Set("")
	sh.SectionDialogMoveBotID.Set(moveBotID)
	sh.SectionDialogName.Set("")
	sh.SectionDialogOpen.Set(true)
}

func (sh *ShellUI) OpenRenameSectionDialog(sec protocol.BotSectionDTO) {
	if sh == nil {
		return
	}
	sh.SectionDialogMode.Set("rename")
	sh.SectionDialogTargetID.Set(sec.ID)
	sh.SectionDialogMoveBotID.Set("")
	sh.SectionDialogName.Set(sec.Name)
	sh.SectionDialogOpen.Set(true)
}

func (sh *ShellUI) OpenDeleteSectionDialog(sec protocol.BotSectionDTO) {
	if sh == nil {
		return
	}
	cp := sec
	sh.DeleteSectionTarget.Set(&cp)
	sh.DeleteSectionConfirmOpen.Set(true)
}

func (sh *ShellUI) OpenDeleteBotDialog(bot protocol.BotDTO) {
	sh.OpenDeleteBotDialogForWindow(bot, "")
}

func (sh *ShellUI) OpenDeleteBotDialogForWindow(bot protocol.BotDTO, sourceWindowID string) {
	if sh == nil || bot.IsDefault {
		return
	}
	cp := bot
	sh.DeleteBotTarget.Set(&cp)
	if sh.DeleteBotSourceWindow != nil {
		sh.DeleteBotSourceWindow.Set(sourceWindowID)
	}
	sh.DeleteBotConfirmOpen.Set(true)
}

// ClearDeleteBotDialog unconditionally clears shared Delete Bot confirmation state
// (used on global resets such as logout or account revocation).
func (sh *ShellUI) ClearDeleteBotDialog() {
	if sh == nil {
		return
	}
	if sh.DeleteBotConfirmOpen != nil && sh.DeleteBotConfirmOpen.Peek() {
		sh.DeleteBotConfirmOpen.Set(false)
	}
	if sh.DeleteBotSourceWindow != nil && sh.DeleteBotSourceWindow.Peek() != "" {
		sh.DeleteBotSourceWindow.Set("")
	}
	if sh.DeleteBotTarget != nil && sh.DeleteBotTarget.Peek() != nil {
		sh.DeleteBotTarget.Set(nil)
	}
}

// ClearDeleteBotDialogForWindow clears shared Delete Bot confirmation state only when it is
// strictly owned by windowID (including "" for the main window) so closing or switching away
// from one window never clobbers a Delete Bot confirmation dialog owned by another window.
func (sh *ShellUI) ClearDeleteBotDialogForWindow(windowID string) {
	if sh == nil {
		return
	}
	src := ""
	if sh.DeleteBotSourceWindow != nil {
		src = sh.DeleteBotSourceWindow.Peek()
	}
	if src != windowID {
		return
	}
	sh.ClearDeleteBotDialog()
}

func (sh *ShellUI) OpenStandaloneBotWindow(botID string) {
	if sh == nil || sh.StandaloneWindows == nil || botID == "" {
		return
	}
	sh.StandaloneWindows.OpenOrFocus(botID)
}

func (sh *ShellUI) SetCachedRoute(route string) {
	if sh == nil || route == "" {
		return
	}
	sh.cachedRoute.Store(route)
}

func (sh *ShellUI) CachedRoute() string {
	if sh == nil {
		return RouteChat
	}
	if v, ok := sh.cachedRoute.Load().(string); ok && v != "" {
		return v
	}
	return RouteChat
}

// --- V4.1 Pure Flat Themes (Unified macOS & Windows Light / Dark Surfaces, Zero Glass) ---

func buildV4LightTheme(prefs ui.Preferences, isMac bool) *ui.Theme {
	t := *ui.LightTheme()
	t.Dark = false
	t.Background = s.Hex("#FFFFFF")
	t.Surface = s.Hex("#F3F3F5")
	t.SurfaceHover = s.RGBA(0, 0, 0, 0.055)
	t.SurfacePressed = s.RGBA(0, 0, 0, 0.14)
	t.Border = s.RGBA(0, 0, 0, 0.07)
	t.BorderStrong = s.RGBA(0, 0, 0, 0.11)
	t.Text = s.Hex("#171717")
	t.TextMuted = s.Hex("#6B6B6B")
	t.Accent = s.Hex("#171717")
	t.AccentHover = s.Hex("#2E2E2E")
	t.AccentPressed = s.Hex("#0A0A0A")
	t.AccentText = s.Hex("#FFFFFF")
	t.InactiveAccent = s.Hex("#8E8E8E")
	t.Warning = s.Hex("#D97706")
	t.Danger = s.Hex("#DC2626")
	t.Success = s.Hex("#169A56")
	t.Selection = s.RGBA(0, 0, 0, 0.12)
	t.Focus = s.RGBA(0, 0, 0, 0.22)
	if isMac {
		t.Radius = 9
		t.FontSize = 13
	} else {
		t.Radius = 8
		t.FontSize = 13.5
	}
	// Preserve accessibility preferences (HighContrast, TextScale, etc.) while preventing
	// OS system accent colors from overwriting Fairy's V5.5 pure monochrome Accent & neutral Selection/Focus.
	prefs.Accent = s.Color{}
	return t.WithPreferences(prefs)
}

func buildV4DarkTheme(prefs ui.Preferences, isMac bool) *ui.Theme {
	t := *ui.DarkTheme()
	t.Dark = true
	t.Background = s.Hex("#141414")
	t.Surface = s.Hex("#0F0F10")
	t.SurfaceHover = s.RGBA(255, 255, 255, 0.065)
	t.SurfacePressed = s.RGBA(255, 255, 255, 0.16)
	t.Border = s.RGBA(255, 255, 255, 0.07)
	t.BorderStrong = s.RGBA(255, 255, 255, 0.11)
	t.Text = s.Hex("#F2F2F2")
	t.TextMuted = s.Hex("#9E9E9E")
	t.Accent = s.Hex("#F2F2F2")
	t.AccentHover = s.Hex("#FFFFFF")
	t.AccentPressed = s.Hex("#D9D9D9")
	t.AccentText = s.Hex("#141414")
	t.InactiveAccent = s.Hex("#737373")
	t.Warning = s.Hex("#FBBF24")
	t.Danger = s.Hex("#FF6961")
	t.Success = s.Hex("#34D399")
	t.Selection = s.RGBA(255, 255, 255, 0.18)
	t.Focus = s.RGBA(255, 255, 255, 0.28)
	if isMac {
		t.Radius = 9
		t.FontSize = 13
	} else {
		t.Radius = 8
		t.FontSize = 13.5
	}
	prefs.Accent = s.Color{}
	return t.WithPreferences(prefs)
}

func buildMacLightTheme(prefs ui.Preferences) *ui.Theme { return buildV4LightTheme(prefs, true) }
func buildMacDarkTheme(prefs ui.Preferences) *ui.Theme  { return buildV4DarkTheme(prefs, true) }
func buildWinLightTheme(prefs ui.Preferences) *ui.Theme { return buildV4LightTheme(prefs, false) }
func buildWinDarkTheme(prefs ui.Preferences) *ui.Theme  { return buildV4DarkTheme(prefs, false) }

func applyAppearanceTheme(sh *ShellUI) {
	c := ui.Current()
	if c == nil || sh == nil {
		return
	}
	prefs := c.Preferences()
	light := buildV4LightTheme(prefs, sh.IsMacOS())
	dark := buildV4DarkTheme(prefs, sh.IsMacOS())
	mode := "auto"
	if sh.App != nil && sh.App.Appearance != nil {
		mode = sh.App.Appearance.Get()
	}
	switch mode {
	case "light":
		c.SetTheme(light)
	case "dark":
		c.SetTheme(dark)
	default:
		c.SetTheme(nil)
		c.SetThemes(light, dark)
	}
}

// --- V6.0 Four-Layer Native Desktop Depth, Hairlines, Multi-Layer Shadows & Optical Typography ---

// sidebarVibrancyActive reports whether the window is showing an OS-native vibrancy/Mica backdrop
// AND system ReduceTransparency is off (macOS ShowsMaterial alone does not gate ReduceTransparency).
func sidebarVibrancyActive() bool {
	ctx := ui.Current()
	if ctx == nil {
		return false
	}
	return ctx.Vibrancy().Get() && !ctx.Preferences().ReduceTransparency
}

// sidebarSurfaceAttr returns a reactive background attribute: Transparent when OS sidebar vibrancy
// is active and ReduceTransparency is off, or the calibrated V6.0 Layer 1 opaque fallback (#F3F3F5 / #0F0F10).
func sidebarSurfaceAttr() s.Attr {
	return s.Background(func() s.Color {
		if sidebarVibrancyActive() {
			return s.Transparent
		}
		return sidebarSurfaceColor()
	})
}

// sidebarSurfaceColor returns the calibrated V6.0 Layer 1 opaque fallback surface for the Left Sidebar.
// Dark #0F0F10 is strictly deeper than the #141414 chat canvas (fixes dark depth inversion).
func sidebarSurfaceColor() s.Color {
	return s.LightDark(s.Hex("#F3F3F5"), s.Hex("#0F0F10"))
}

// canvasSurfaceColor returns the V6.0 Layer 2 pure focus Center Chat Canvas surface.
func canvasSurfaceColor() s.Color {
	return s.LightDark(s.Hex("#FFFFFF"), s.Hex("#141414"))
}

// inspectorSurfaceColor returns the V6.0 Layer 3 backdrop for Right Inspector, Settings, and Admin.
func inspectorSurfaceColor() s.Color {
	return s.LightDark(s.Hex("#F5F5F7"), s.Hex("#161617"))
}

// panelCanvasSurfaceColor aliases Layer 3 (#F5F5F7 / #161617) for Settings, Admin, and Auth canvases.
func panelCanvasSurfaceColor() s.Color {
	return inspectorSurfaceColor()
}

// elevatedSurfaceColor returns the V6.0 Layer 4 elevated card / button / modal / capsule surface.
func elevatedSurfaceColor() s.Color {
	return s.LightDark(s.Hex("#FFFFFF"), s.Hex("#1F1F21"))
}

// hairlineSubtleColor returns the V6.0 subtle 0.5dip hairline (dividers, pane borders, inset rows).
func hairlineSubtleColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.07), s.RGBA(255, 255, 255, 0.07))
}

// hairlineDefaultColor returns the V6.0 default 0.5dip hairline (cards, buttons, capsules, modals).
func hairlineDefaultColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.11), s.RGBA(255, 255, 255, 0.11))
}

// hairlineStrongColor returns the V6.0 focus/strong 0.5dip hairline.
func hairlineStrongColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.24), s.RGBA(255, 255, 255, 0.26))
}

func elevatedBorderColor() s.Color {
	return hairlineDefaultColor()
}

func btnBorderColor() s.Color {
	return hairlineDefaultColor()
}

// Translucent ink ramp (works identically over vibrancy, white canvas, #F5F5F7, and dark charcoal).
func hoverSurfaceColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.055), s.RGBA(255, 255, 255, 0.065))
}

func sidebarHoverColor() s.Color {
	return hoverSurfaceColor()
}

func sidebarSelectedBg() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.075), s.RGBA(255, 255, 255, 0.095))
}

func pressedSurfaceColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.14), s.RGBA(255, 255, 255, 0.16))
}

// sidebarSelectedStyle renders the V6.0 borderless soft-mist selected state (zero white sticker box).
func sidebarSelectedStyle() s.Attr {
	return s.Of(
		s.Background(sidebarSelectedBg()),
		s.BorderWidth(0),
	)
}

// inspectorSegmentedTrackBgColor returns the recessed native macOS segmented-control track fill.
func inspectorSegmentedTrackBgColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(255, 255, 255, 0.07))
}

// inspectorSegmentedThumbBgColor returns the elevated active segmented-control thumb fill
// (UI&UX locked Dark #2C2C2F, B-R = 3 within calibrated Apple cool-neutral budget).
func inspectorSegmentedThumbBgColor() s.Color {
	return s.LightDark(s.Hex("#FFFFFF"), s.Hex("#2C2C2F"))
}

// elevation1Shadow: cards, native buttons, segmented control active thumb (outer contact + top 0.5px inner specular).
func elevation1Shadow() s.Attr {
	return s.Shadow(
		s.BoxShadow{
			Y:     1,
			Blur:  2.5,
			Color: s.LightDark(s.RGBA(0, 0, 0, 0.05), s.RGBA(0, 0, 0, 0.34)),
		},
		s.BoxShadow{
			Y:     0.5,
			Blur:  1,
			Color: s.LightDark(s.RGBA(0, 0, 0, 0.04), s.Transparent),
		},
		s.BoxShadow{
			Y:     0.5,
			Blur:  0,
			Color: s.LightDark(s.RGBA(255, 255, 255, 0.80), s.RGBA(255, 255, 255, 0.07)),
			Inset: true,
		},
	)
}

// elevation2Shadow: floating centered Bot capsule, composer dock, popovers.
func elevation2Shadow() s.Attr {
	return s.Shadow(
		s.BoxShadow{
			Y:     10,
			Blur:  24,
			Color: s.LightDark(s.RGBA(0, 0, 0, 0.10), s.RGBA(0, 0, 0, 0.46)),
		},
		s.BoxShadow{
			Y:     2,
			Blur:  6,
			Color: s.LightDark(s.RGBA(0, 0, 0, 0.05), s.RGBA(0, 0, 0, 0.28)),
		},
		s.BoxShadow{
			Y:     0.5,
			Blur:  0,
			Color: s.LightDark(s.RGBA(255, 255, 255, 0.85), s.RGBA(255, 255, 255, 0.07)),
			Inset: true,
		},
	)
}

// elevation3Shadow: modal dialogs, command palette, QuickChat floating panel.
func elevation3Shadow() s.Attr {
	return s.Shadow(
		s.BoxShadow{
			Y:     24,
			Blur:  56,
			Color: s.LightDark(s.RGBA(0, 0, 0, 0.18), s.RGBA(0, 0, 0, 0.60)),
		},
		s.BoxShadow{
			Y:     4,
			Blur:  12,
			Color: s.LightDark(s.RGBA(0, 0, 0, 0.07), s.RGBA(0, 0, 0, 0.35)),
		},
		s.BoxShadow{
			Y:     0.5,
			Blur:  0,
			Color: s.LightDark(s.Transparent, s.RGBA(255, 255, 255, 0.09)),
			Inset: true,
		},
	)
}

// --- V6.3 (V3.1) Zero-Jitter Unified Input Focus Ring Tokens & Helpers ---
// Strictly paint-only (BorderColor + BoxShadow, zero BorderWidth/Padding changes in Focused/FocusWithin)
// so MyGo triggers dirtyPaint only and never dirtyLayout (0px text/caret shift).
// All tiers converge to an exact 1.5dip (3.0px @ 2x Retina) opaque solid stroke + restrained outer halo.

func inputFocusStrokeColor() s.Color {
	return s.LightDark(s.Hex("#171717"), s.Hex("#F2F2F2"))
}

func inputFocusHaloColor() s.Color {
	return s.LightDark(s.RGBA(23, 23, 23, 0.10), s.RGBA(242, 242, 242, 0.14))
}

func inputErrorFocusStrokeColor() s.Color {
	return s.Palette.Danger
}

func inputErrorFocusHaloColor() s.Color {
	return s.LightDark(s.RGBA(220, 38, 38, 0.14), s.RGBA(255, 105, 97, 0.18))
}

func inputFocusTransition() *ui.Transition {
	return &ui.Transition{Colors: true, Shadow: true, Animation: animHover140}
}

// fairyFloatingCapsuleFocusShadows aligns indices [0..2] with elevation2Shadow() so MyGo's shadowsMix()
// interpolates smoothly across 140ms without double-shadow flicker:
//   [0] drop1 (Y:10 Blur:24, !Inset)   — matches elevation2Shadow()[0]
//   [1] drop2 (Y:2  Blur:6,  !Inset)   — matches elevation2Shadow()[1]
//   [2] insetStroke (Spread:1, Inset)  — matches elevation2Shadow()[2] Inset slot (0.5 + 1.0 = 1.5dip)
//   [3] outerHalo (Spread:3, !Inset)   — smoothly fades in from transparent zero shadow
func fairyFloatingCapsuleFocusShadows() []s.BoxShadow {
	return []s.BoxShadow{
		{Y: 10, Blur: 24, Color: s.LightDark(s.RGBA(0, 0, 0, 0.10), s.RGBA(0, 0, 0, 0.46))},
		{Y: 2, Blur: 6, Color: s.LightDark(s.RGBA(0, 0, 0, 0.05), s.RGBA(0, 0, 0, 0.28))},
		{Spread: 1.0, Color: inputFocusStrokeColor(), Inset: true},
		{Spread: 3.0, Color: inputFocusHaloColor()},
	}
}

func fairyHairlineInputFocusShadows() []s.BoxShadow {
	return []s.BoxShadow{
		{Spread: 2.5, Color: inputFocusHaloColor()},
		{Spread: 1.0, Color: inputFocusStrokeColor(), Inset: true},
	}
}

func fairyInputFocusShadows() []s.BoxShadow {
	return []s.BoxShadow{
		{Spread: 2.5, Color: inputFocusHaloColor()},
		{Spread: 0.5, Color: inputFocusStrokeColor(), Inset: true},
	}
}

func fairyInputErrorFocusShadows(isHairline bool) []s.BoxShadow {
	insetSpread := float32(0.5)
	if isHairline {
		insetSpread = 1.0
	}
	return []s.BoxShadow{
		{Spread: 2.5, Color: inputErrorFocusHaloColor()},
		{Spread: insetSpread, Color: inputErrorFocusStrokeColor(), Inset: true},
	}
}

// fairyFloatingCapsuleFocusAttr styles floating 0.5dip capsules with elevation2Shadow (Composer, Cmd+F search).
func fairyFloatingCapsuleFocusAttr() s.Attr {
	return s.Of(
		s.FocusWithin(
			s.BorderColor(inputFocusStrokeColor()),
			s.Shadow(fairyFloatingCapsuleFocusShadows()),
		),
		ui.Animate(inputFocusTransition()),
	)
}

// fairyHairlineInputFocusAttr styles flat 0.5dip hairline inputs (authInputStyle, modalInputStyle, 0.5dip editors).
func fairyHairlineInputFocusAttr() s.Attr {
	return s.Of(
		s.Focused(
			s.BorderColor(inputFocusStrokeColor()),
			s.Shadow(fairyHairlineInputFocusShadows()),
		),
		ui.Animate(inputFocusTransition()),
	)
}

// fairyInputFocusAttr styles standard 1.0dip form TextInput / TextArea controls (1.0 + 0.5 inset = 1.5dip).
func fairyInputFocusAttr() s.Attr {
	return s.Of(
		s.Focused(
			s.BorderColor(inputFocusStrokeColor()),
			s.Shadow(fairyInputFocusShadows()),
		),
		ui.Animate(inputFocusTransition()),
	)
}

// fairyInputErrorFocusAttr styles invalid/error-state inputs (0.5dip hairline or 1.0dip standard) with Danger ring.
func fairyInputErrorFocusAttr(isHairline bool) s.Attr {
	return s.Of(
		s.BorderColor(inputErrorFocusStrokeColor()),
		s.Hover(s.BorderColor(inputErrorFocusStrokeColor())),
		s.Focused(
			s.BorderColor(inputErrorFocusStrokeColor()),
			s.Shadow(fairyInputErrorFocusShadows(isHairline)),
		),
		ui.Animate(inputFocusTransition()),
	)
}

// fairyTextInput returns a standard 1.0dip ui.TextInput pre-wired with V6.3 zero-jitter focus ring styling.
func fairyTextInput(value *ui.Signal[string]) *ui.TextInputElement {
	el := ui.TextInput(value)
	el.Style(fairyInputFocusAttr())
	return el
}

// fairyTextArea returns a standard 1.0dip ui.TextArea pre-wired with V6.3 zero-jitter focus ring styling.
func fairyTextArea(value *ui.Signal[string]) *ui.TextAreaElement {
	el := ui.TextArea(value)
	el.Style(fairyInputFocusAttr())
	return el
}

var (
	pressScaleNormalAttr  = s.Pressed(s.Scale(0.98))
	pressScaleReducedAttr = s.Pressed(s.Scale(1.0))
	heroHoverNormalAttr   = s.Hover(s.Scale(1.05))
	heroHoverReducedAttr  = s.Hover(s.Scale(1.0))
)

// pressScaleAttr applies V6.0 unified Scale(0.98) press feedback and reacts live to ReduceMotion changes.
func pressScaleAttr() s.Attr {
	ctx := ui.Current()
	if ctx == nil {
		ctx = ui.Current()
	}
	return s.Dynamic(func() s.Attr {
		if ctx != nil && ctx.Preferences().ReduceMotion {
			return pressScaleReducedAttr
		}
		return pressScaleNormalAttr
	})
}

// heroHoverScaleAttr applies the 1.05x Inspector Hero hover lift and reacts live to ReduceMotion changes.
func heroHoverScaleAttr() s.Attr {
	ctx := ui.Current()
	if ctx == nil {
		ctx = ui.Current()
	}
	return s.Dynamic(func() s.Attr {
		if ctx != nil && ctx.Preferences().ReduceMotion {
			return heroHoverReducedAttr
		}
		return heroHoverNormalAttr
	})
}

// 7-step V6.0 optical typography primitives.
func typoDisplay() s.Attr {
	return s.Of(s.FontSize(22), s.FontWeight(s.Semibold), s.LetterSpacing(-0.35))
}

func typoTitle() s.Attr {
	return s.Of(s.FontSize(17), s.FontWeight(s.Semibold), s.LetterSpacing(-0.22))
}

func typoHeadline() s.Attr {
	return s.Of(s.FontSize(15), s.FontWeight(s.Semibold), s.LetterSpacing(-0.12))
}

func typoSubheadline() s.Attr {
	return s.Of(s.FontSize(14), s.FontWeight(s.Medium), s.LetterSpacing(-0.05))
}

func typoBody(isMac bool) s.Attr {
	if isMac {
		return s.Of(s.FontSize(13), s.FontWeight(s.Weight(420)), s.LetterSpacing(0))
	}
	return s.Of(s.FontSize(13), s.FontWeight(s.Regular), s.LetterSpacing(0))
}

func typoCaption() s.Attr {
	return s.Of(s.FontSize(12), s.LetterSpacing(0.04))
}

func typoMicro() s.Attr {
	return s.Of(s.FontSize(11), s.FontWeight(s.Medium), s.LetterSpacing(0.12), tnumAttr())
}

func floatingPillShadow() s.Attr {
	return elevation2Shadow()
}

func composerPillShadow() s.Attr {
	return elevation2Shadow()
}

func assistantBubbleColor() s.Color {
	return s.LightDark(s.Hex("#F3F3F5"), s.Hex("#202023"))
}

// assistantBubbleTopHighlightShadow adds a whisper-subtle 0.5px top inner highlight on assistant bubbles.
func assistantBubbleTopHighlightShadow() s.Attr {
	return s.Shadow(s.BoxShadow{
		Y:     0.5,
		Blur:  0,
		Color: s.LightDark(s.RGBA(255, 255, 255, 0.72), s.RGBA(255, 255, 255, 0.06)),
		Inset: true,
	})
}

// userBubbleBgColor returns the default (graphite) V5.5 user message bubble background.
// User message bubbles dynamically consume botBubbleColor(sh, botID) per BotDTO.AvatarColor.
func userBubbleBgColor() s.Color {
	return botBubbleColorForID(protocol.DefaultBotAvatarColor)
}

// userBubbleTextColor returns the default (graphite) V5.5 user message bubble text foreground.
// User message bubbles dynamically consume botBubbleTextColor(sh, botID) per BotDTO.AvatarColor.
func userBubbleTextColor() s.Color {
	return botBubbleTextColorForID(protocol.DefaultBotAvatarColor)
}

func memoryWarnColor() s.Color {
	return s.LightDark(s.Hex("#D97706"), s.Hex("#F59E0B"))
}

func memoryDangerColor() s.Color {
	return s.LightDark(s.Hex("#DC2626"), s.Hex("#F87171"))
}

func inlineCodeBgColor() s.Color {
	return s.LightDark(s.Hex("#E6E6E6"), s.Hex("#2E2E2E"))
}

func codeBlockBgColor() s.Color {
	return s.LightDark(s.Hex("#FAFAFA"), s.Hex("#1B1B1B"))
}

func codeBlockBorderColor() s.Color {
	return s.LightDark(s.Hex("#E5E5E5"), s.Hex("#2E2E2E"))
}

func quoteBarColor() s.Color {
	return s.LightDark(s.Hex("#D4D4D4"), s.Hex("#3E3E3E"))
}

func tableBorderColor() s.Color {
	return s.LightDark(s.Hex("#E4E4E4"), s.Hex("#2E2E2E"))
}

func tableHeaderBgColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.04), s.RGBA(255, 255, 255, 0.04))
}

func markdownRuleColor() s.Color {
	return s.LightDark(s.Hex("#E5E5E5"), s.Hex("#2E2E2E"))
}

func idleSendBgColor() s.Color {
	return s.LightDark(s.Hex("#E5E5E5"), s.Hex("#2C2C2C"))
}

func idleSendIconColor() s.Color {
	return s.LightDark(s.Hex("#8E8E8E"), s.Hex("#666666"))
}

func subtleFillColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.03), s.RGBA(255, 255, 255, 0.035))
}

func textTertiaryColor() s.Color {
	return s.LightDark(s.Hex("#8E8E8E"), s.Hex("#737373"))
}

// V4.5 Sidebar Section, Drag-and-Drop, and Resizer Tokens
func sectionHeaderTextColor() s.Color {
	return s.LightDark(s.Hex("#666666"), s.Hex("#8F8F8F"))
}

func sectionHeaderHoverColor() s.Color {
	return s.LightDark(s.Hex("#333333"), s.Hex("#D4D4D4"))
}

func compactRailHairlineColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.10), s.RGBA(255, 255, 255, 0.12))
}

func ungroupedHairlineColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(255, 255, 255, 0.06))
}

func dragAccentBlueColor() s.Color {
	return s.LightDark(s.Hex("#171717"), s.Hex("#F2F2F2"))
}

func dragDropTintColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.045), s.RGBA(255, 255, 255, 0.07))
}

func dragSectionTintColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.045), s.RGBA(255, 255, 255, 0.07))
}

func dragDashedBorderColor() s.Color {
	return s.LightDark(s.Hex("#C8C8C8"), s.Hex("#424242"))
}

func resizerHoverColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.20), s.RGBA(255, 255, 255, 0.22))
}

func messageSideIconColor() s.Color {
	return s.LightDark(s.Hex("#8E8E8E"), s.Hex("#808080"))
}

func resizerDragBlueColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.34), s.RGBA(255, 255, 255, 0.38))
}

func dangerSoftColor() s.Color {
	return s.LightDark(s.RGBA(220, 38, 38, 0.09), s.RGBA(255, 105, 97, 0.15))
}

func warnSoftColor() s.Color {
	return s.LightDark(s.RGBA(217, 119, 6, 0.09), s.RGBA(251, 191, 36, 0.14))
}

// --- V6.0 macOS System Settings Inset Grouped Surface Tokens (#FFFFFF / #1F1F21 on #F5F5F7 / #161617) ---

func insetGroupBgColor() s.Color {
	return s.LightDark(s.Hex("#FFFFFF"), s.Hex("#1F1F21"))
}

func insetGroupBorderColor() s.Color {
	return hairlineDefaultColor()
}

func insetRowHoverColor() s.Color {
	return hoverSurfaceColor()
}

func insetDividerColor() s.Color {
	return hairlineSubtleColor()
}

func insetSelectedBgColor() s.Color {
	return sidebarSelectedBg()
}

func insetSelectedStyle() s.Attr {
	return s.Of(
		s.Background(insetSelectedBgColor()),
		s.Radius(8),
	)
}

func successBadgeBgColor() s.Color {
	return s.LightDark(s.RGBA(22, 154, 86, 0.10), s.RGBA(52, 211, 153, 0.14))
}

func successBadgeTextColor() s.Color {
	return s.LightDark(s.Hex("#15803D"), s.Hex("#34D399"))
}

// emeraldBadgeBgColor / emeraldBadgeTextColor are retained strictly as semantic-green aliases
// (V5.5 whitelist only: connection/save success, copy success, approval completed, diff +/new).
func emeraldBadgeBgColor() s.Color {
	return successBadgeBgColor()
}

func emeraldBadgeTextColor() s.Color {
	return successBadgeTextColor()
}

func activeNeutralBadgeBgColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.08), s.RGBA(255, 255, 255, 0.12))
}

func activeNeutralBadgeTextColor() s.Color {
	return s.LightDark(s.Hex("#171717"), s.Hex("#F2F2F2"))
}

func reauthBadgeBgColor() s.Color {
	return s.LightDark(s.RGBA(217, 119, 6, 0.12), s.RGBA(251, 191, 36, 0.16))
}

func reauthBadgeTextColor() s.Color {
	return s.LightDark(s.Hex("#B45309"), s.Hex("#FBBF24"))
}

func memoryHealthOKDotColor() s.Color {
	return s.LightDark(s.Hex("#169A56"), s.Hex("#2AC774"))
}

func mutedBadgeBgColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.055), s.RGBA(255, 255, 255, 0.08))
}

func mutedBadgeTextColor() s.Color {
	return s.LightDark(s.Hex("#555555"), s.Hex("#A8A8A8"))
}

// --- V5.6 Admin System Prompt Editor Incremental Micro-Tokens (Pure Neutral R==G==B + Semantic Danger) ---

func promptEditorBgColor() s.Color {
	return s.LightDark(s.Hex("#FFFFFF"), s.Hex("#1B1B1B"))
}

func promptEditorBorderColor() s.Color {
	return s.LightDark(s.Hex("#E5E5E5"), s.Hex("#2E2E2E"))
}

func promptEditorFocusBorderColor() s.Color {
	return inputFocusStrokeColor()
}

func promptChipBgColor() s.Color {
	return s.LightDark(s.Hex("#FFFFFF"), s.Hex("#2C2C2C"))
}

func promptChipBorderColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.10), s.RGBA(255, 255, 255, 0.12))
}

func promptChipHoverBgColor() s.Color {
	return s.LightDark(s.Hex("#EBEBEB"), s.Hex("#363636"))
}

func promptRangeValidBgColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(255, 255, 255, 0.10))
}

func promptRangeValidTextColor() s.Color {
	return s.LightDark(s.Hex("#171717"), s.Hex("#F2F2F2"))
}

func promptRangeErrorBgColor() s.Color {
	return s.LightDark(s.RGBA(220, 38, 38, 0.12), s.RGBA(255, 105, 97, 0.18))
}

func promptRangeErrorTextColor() s.Color {
	return s.LightDark(s.Hex("#DC2626"), s.Hex("#FF6961"))
}

func tnumAttr() s.Attr {
	return s.FontFeatures("tnum")
}

// --- V5.5 11-Color Dual-Channel Bot Palette (Synced via BotDTO.AvatarColor) ---
// Channel 1 (LightHex / DarkIconHex): Bot avatars, color swatches, dynamic OAuth connector icons.
// Channel 2 (LightBubbleHex / DarkBubbleHex / DarkBubbleFg): User message bubbles ONLY (11/11 >= WCAG AA 4.56:1).
// Global chrome (send/stop buttons, shimmer, sidebar dots, schedule icons, quote bars, retry links) stays pure monochrome.

type botColorPreset struct {
	ID             string
	NameKey        string
	LightHex       string // Light mode bot avatar icon & swatch dot
	DarkIconHex    string // Dark mode bot avatar icon & swatch dot
	LightBubbleHex string // Light mode WCAG AA calibrated user message bubble fill (white #FFFFFF text)
	DarkBubbleHex  string // Dark mode WCAG AA calibrated user message bubble fill
	DarkBubbleFg   string // Dark mode foreground over DarkBubbleHex (#F2F2F2 for graphite, #FFFFFF for others)
}

func (p botColorPreset) DisplayName() string {
	return tUI(p.NameKey)
}

var botColorPresets = []botColorPreset{
	{ID: "graphite", NameKey: "color.graphite", LightHex: "#171717", DarkIconHex: "#E5E5E5", LightBubbleHex: "#171717", DarkBubbleHex: "#303030", DarkBubbleFg: "#F2F2F2"},
	{ID: "caramel", NameKey: "color.caramel", LightHex: "#9A6537", DarkIconHex: "#C88B57", LightBubbleHex: "#9A6537", DarkBubbleHex: "#8F5D32", DarkBubbleFg: "#FFFFFF"},
	{ID: "coral", NameKey: "color.coral", LightHex: "#E53945", DarkIconHex: "#FF5C66", LightBubbleHex: "#D9303C", DarkBubbleHex: "#C62834", DarkBubbleFg: "#FFFFFF"},
	{ID: "orange", NameKey: "color.orange", LightHex: "#E86412", DarkIconHex: "#FF8438", LightBubbleHex: "#C94F08", DarkBubbleHex: "#B84706", DarkBubbleFg: "#FFFFFF"},
	{ID: "amber", NameKey: "color.amber", LightHex: "#D9840B", DarkIconHex: "#F5AD31", LightBubbleHex: "#A96300", DarkBubbleHex: "#9C5B00", DarkBubbleFg: "#FFFFFF"},
	{ID: "emerald", NameKey: "color.emerald", LightHex: "#169A56", DarkIconHex: "#2AC774", LightBubbleHex: "#12854A", DarkBubbleHex: "#0F7641", DarkBubbleFg: "#FFFFFF"},
	{ID: "teal", NameKey: "color.teal", LightHex: "#0F9B8E", DarkIconHex: "#25C4B5", LightBubbleHex: "#0B8277", DarkBubbleHex: "#097268", DarkBubbleFg: "#FFFFFF"},
	{ID: "sky", NameKey: "color.sky", LightHex: "#1D84FF", DarkIconHex: "#4DA3FF", LightBubbleHex: "#1472E6", DarkBubbleHex: "#1266D0", DarkBubbleFg: "#FFFFFF"},
	{ID: "violet", NameKey: "color.violet", LightHex: "#7B5CE8", DarkIconHex: "#9E82FF", LightBubbleHex: "#7B5CE8", DarkBubbleHex: "#6D4ED9", DarkBubbleFg: "#FFFFFF"},
	{ID: "rose", NameKey: "color.rose", LightHex: "#DF2E88", DarkIconHex: "#FF5CA8", LightBubbleHex: "#D4267E", DarkBubbleHex: "#BE1F6E", DarkBubbleFg: "#FFFFFF"},
	{ID: "slate", NameKey: "color.slate", LightHex: "#737373", DarkIconHex: "#A3A3A3", LightBubbleHex: "#737373", DarkBubbleHex: "#525252", DarkBubbleFg: "#FFFFFF"},
}

var botColorPresetMap = func() map[string]botColorPreset {
	m := make(map[string]botColorPreset, len(botColorPresets))
	for _, p := range botColorPresets {
		m[p.ID] = p
	}
	return m
}()

func lookupBotColorPreset(colorID string) botColorPreset {
	norm := protocol.NormalizeBotAvatarColor(colorID)
	if p, ok := botColorPresetMap[norm]; ok {
		return p
	}
	return botColorPresetMap[protocol.DefaultBotAvatarColor]
}

// botIconColorForID returns the Light/Dark dual-mode calibrated icon color for a Bot avatar or OAuth connector color ID.
func botIconColorForID(colorID string) s.Color {
	p := lookupBotColorPreset(colorID)
	return s.LightDark(s.Hex(p.LightHex), s.Hex(p.DarkIconHex))
}

// botBubbleColorForID returns the dual-mode WCAG AA calibrated user message bubble background for colorID.
// STRICTLY for user message bubbles; NEVER use for send/stop buttons, shimmer, sidebar dots, schedule icons, quote bars, or retry links.
func botBubbleColorForID(colorID string) s.Color {
	p := lookupBotColorPreset(colorID)
	return s.LightDark(s.Hex(p.LightBubbleHex), s.Hex(p.DarkBubbleHex))
}

// botBubbleTextColorForID returns the dual-mode user message bubble text foreground for colorID.
// STRICTLY for user message bubbles.
func botBubbleTextColorForID(colorID string) s.Color {
	p := lookupBotColorPreset(colorID)
	return s.LightDark(s.Hex("#FFFFFF"), s.Hex(p.DarkBubbleFg))
}

// botBubbleColor reactively resolves the current Bot's calibrated user message bubble fill (subscribing to App.Bots).
// STRICTLY for user message bubbles; NEVER flow into composer/sidebar/shimmer/quickchat chrome controls.
func botBubbleColor(sh *ShellUI, botID string) s.Color {
	return botBubbleColorForID(botSyncedColorID(sh, botID))
}

// botBubbleTextColor reactively resolves the current Bot's user message bubble foreground (subscribing to App.Bots).
// STRICTLY for user message bubbles.
func botBubbleTextColor(sh *ShellUI, botID string) s.Color {
	return botBubbleTextColorForID(botSyncedColorID(sh, botID))
}

// botUserBubbleSearchHighlightForID returns the (2px border, outer halo) colors for a search-highlighted user bubble:
// Light: graphite uses #8E8E8E + RGBA(0,0,0,0.28) to avoid clashing with #171717; other 10 colors use #171717 + RGBA(0,0,0,0.22).
// Dark: all 11 colors use #FFFFFF + RGBA(255,255,255,0.28).
func botUserBubbleSearchHighlightForID(colorID string) (border, halo s.Color) {
	p := lookupBotColorPreset(colorID)
	if p.ID == "graphite" {
		return s.LightDark(s.Hex("#8E8E8E"), s.Hex("#FFFFFF")),
			s.LightDark(s.RGBA(0, 0, 0, 0.28), s.RGBA(255, 255, 255, 0.28))
	}
	return s.LightDark(s.Hex("#171717"), s.Hex("#FFFFFF")),
		s.LightDark(s.RGBA(0, 0, 0, 0.22), s.RGBA(255, 255, 255, 0.28))
}

// botUserBubbleSearchHighlight reactively resolves the search-highlight (border, halo) for botID's user bubble.
func botUserBubbleSearchHighlight(sh *ShellUI, botID string) (border, halo s.Color) {
	return botUserBubbleSearchHighlightForID(botSyncedColorID(sh, botID))
}

// botSyncedColorID reads the server-synced AvatarColor for botID (subscribing to App.Bots).
func botSyncedColorID(sh *ShellUI, botID string) string {
	if sh != nil && sh.App != nil && sh.App.Bots != nil {
		for _, b := range sh.App.Bots.Get() {
			if b.ID == botID {
				return protocol.NormalizeBotAvatarColor(b.AvatarColor)
			}
		}
	}
	return protocol.DefaultBotAvatarColor
}

// botSyncedName reads the reactive current Name for botID (subscribing to App.Bots).
func botSyncedName(sh *ShellUI, botID, fallback string) string {
	if sh != nil && sh.App != nil && sh.App.Bots != nil {
		for _, b := range sh.App.Bots.Get() {
			if b.ID == botID {
				if strings.TrimSpace(b.Name) != "" {
					return b.Name
				}
				break
			}
		}
	}
	return fallback
}

// --- Shared Native UI Primitives (V4.1 Pure Flat Hairline Design) ---

func statusDot(col s.Color) ui.Element {
	return ui.Box().Style(
		s.Size(6.5),
		s.Radius(999),
		s.Background(col),
		s.NoShrink(true),
	)
}

// hairlineDivider renders a physical 1px (2x Retina) / 1px floor (1x) horizontal divider
// using BorderWidth(0.5) on a zero-height box so subpixel Height(0.5) never snaps to 0px on 1x screens.
func hairlineDivider() ui.Element {
	return ui.Box().Style(
		s.Width(s.Fill),
		s.Height(0),
		s.BorderWidth(0.5, 0, 0, 0),
		s.BorderColor(hairlineSubtleColor()),
		s.NoShrink(true),
	)
}

func flatSectionHead(title string, trailing func()) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.MarginBottom(10),
	).Children(func() {
		ui.Text(title).Style(s.FontSize(12.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted))
		if trailing != nil {
			trailing()
		}
	})
}

// --- V4.6 Reusable macOS Inset Grouped Primitives ---

func sectionHeader[V ui.StringValue](title V, trailing func()) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Padding(0, 6),
		s.MarginBottom(8),
	).Children(func() {
		ui.Text(title).Style(s.FontSize(12.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted))
		if trailing != nil {
			trailing()
		}
	})
}

func insetGroup(children func()) ui.Element {
	return ui.Column().Style(
		s.Width(s.Fill),
		s.Background(insetGroupBgColor()),
		s.BorderWidth(0.5),
		s.BorderColor(insetGroupBorderColor()),
		s.Radius(10),
		elevation1Shadow(),
		s.Overflow(s.Clip),
	).Children(children)
}

func insetSubbox(children func()) ui.Element {
	return ui.Column().Style(
		s.Width(s.Fill),
		s.Background(insetGroupBgColor()),
		s.BorderWidth(0.5),
		s.BorderColor(insetGroupBorderColor()),
		s.Radius(10),
		elevation1Shadow(),
		s.Padding(14),
		s.Gap(11),
	).Children(children)
}

// insetGroupDivider draws an ultra-subtle 16px-indented 0.5dip hairline inside multi-row Inset Groups.
// Uses Height(0) + BorderWidth(0.5,0,0,0) so 1x displays never snap it away.
func insetGroupDivider() ui.Element {
	return ui.Box().Style(
		s.Width(s.Fill),
		s.Padding(0, 16),
		s.NoShrink(true),
	).Children(func() {
		ui.Box().Style(
			s.Width(s.Fill),
			s.Height(0),
			s.BorderWidth(0.5, 0, 0, 0),
			s.BorderColor(insetDividerColor()),
		)
	})
}

func insetRow[V1, V2 ui.StringValue](label V1, sub V2, hoverable bool, control func()) ui.Element {
	row := ui.Row().Style(
		s.Width(s.Fill),
		s.MinHeight(48),
		s.Padding(11, 16),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(14),
	)
	if hoverable {
		row.Style(
			s.Hover(s.Background(insetRowHoverColor())),
			ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
		)
	}
	return row.Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(label).Style(s.FontSize(13.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
			showSub := true
			if sVal, ok := any(sub).(string); ok && strings.TrimSpace(sVal) == "" {
				showSub = false
			}
			if showSub {
				ui.Text(sub).Style(typoCaption(), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.4))
			}
		})
		if control != nil {
			ui.Row().Style(s.Align(s.Center), s.Justify(s.End), s.Gap(8), s.NoShrink(true)).Children(control)
		}
	})
}

func statusPill[V ui.StringValue](label V, fg, bg s.Color) ui.Element {
	return ui.Box().Style(
		s.Padding(2, 8),
		s.Radius(999),
		s.Background(bg),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	).Children(func() {
		ui.Text(label).Style(typoMicro(), s.FontWeight(s.Semibold), s.TextColor(fg))
	})
}

func kvRow(label string, control func()) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(16),
		s.Padding(12, 0),
		s.BorderWidth(0, 0, 0.5, 0),
		s.BorderColor(hairlineSubtleColor()),
	).Children(func() {
		ui.Text(label).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text), s.NoShrink(true))
		ui.Row().Style(s.Align(s.Center), s.Justify(s.End), s.Gap(8), s.MaxWidth(320), s.Grow(1)).Children(control)
	})
}

func flatInlineNotice[V ui.StringValue](col, bg s.Color, text V) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Background(bg),
		s.Radius(8),
		s.Padding(8, 12),
	).Children(func() {
		ui.Text(text).Style(s.FontSize(12), s.TextColor(col), s.LineHeight(1.45))
	})
}

func flatInlineNoticeSig(col, bg s.Color, textSig *ui.Signal[string]) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Background(bg),
		s.Radius(8),
		s.Padding(8, 12),
	).Children(func() {
		ui.Text(textSig).Style(s.FontSize(12), s.TextColor(col), s.LineHeight(1.45))
	})
}

func textLinkBtn[V ui.StringValue](label V, col s.Color, onClick func()) ui.Element {
	return ui.ButtonBase().
		Label(label).
		Style(
			s.Padding(3, 6),
			s.Radius(6),
			s.Hover(s.Background(hoverSurfaceColor())),
			pressScaleAttr(),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(col))
		})
}

func ghostActionBtn[V ui.StringValue](_ *ShellUI, label V, onClick func()) ui.Element {
	return ui.ButtonBase().
		Label(label).
		Style(
			s.MinHeight(28),
			s.Padding(5, 12),
			s.Radius(7),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(0.5),
			s.BorderColor(btnBorderColor()),
			elevation1Shadow(),
			s.Hover(s.Background(hoverSurfaceColor())),
			pressScaleAttr(),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
		})
}

func ghostActionBtnDisabled[V ui.StringValue](_ *ShellUI, label V, labelFn func() string, disabled any, onClick func()) ui.Element {
	btn := ui.ButtonBase().
		Style(
			s.MinHeight(28),
			s.Padding(5, 12),
			s.Radius(7),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(0.5),
			s.BorderColor(btnBorderColor()),
			elevation1Shadow(),
			s.Hover(s.Background(hoverSurfaceColor())),
			pressScaleAttr(),
			s.Disabled(s.Opacity(0.5)),
			ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			if labelFn != nil {
				ui.Text(labelFn).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
			} else {
				ui.Text(label).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
			}
		})
	if labelFn != nil {
		btn.Label(labelFn)
	} else {
		btn.Label(label)
	}
	switch d := disabled.(type) {
	case *ui.Signal[bool]:
		if d != nil {
			btn.Disabled(d)
		}
	case *ui.Memo[bool]:
		if d != nil {
			btn.Disabled(d)
		}
	case func() bool:
		if d != nil {
			btn.Disabled(d)
		}
	case bool:
		btn.Disabled(d)
	}
	return btn
}

func primaryActionBtn[V ui.StringValue](_ *ShellUI, label V, disabled any, onClick func()) ui.Element {
	btn := ui.ButtonBase().
		Label(label).
		Style(
			s.MinHeight(28),
			s.Padding(5, 13),
			s.Radius(7),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(s.Palette.Accent),
			elevation1Shadow(),
			s.Hover(s.Background(s.Palette.AccentHover)),
			s.Pressed(s.Background(s.Palette.AccentPressed)),
			pressScaleAttr(),
			s.Disabled(s.Opacity(0.38)),
			ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(
				s.FontSize(13),
				s.FontWeight(s.Medium),
				s.TextColor(s.Palette.AccentText),
			)
		})
	switch d := disabled.(type) {
	case *ui.Signal[bool]:
		if d != nil {
			btn.Disabled(d)
		}
	case *ui.Memo[bool]:
		if d != nil {
			btn.Disabled(d)
		}
	case func() bool:
		if d != nil {
			btn.Disabled(d)
		}
	case bool:
		btn.Disabled(d)
	}
	return btn
}

// fairySwitchColors returns the V5.5 calibrated pure monochrome (track, knob) colors
// so Dark ON switches invert the knob to #141414 on the bright #F2F2F2 track (>10:1 contrast),
// avoiding mygo's built-in ui.Switch hardcoded white knob pitfall.
func fairySwitchColors(dark, on bool) (track, knob s.Color) {
	if dark {
		if on {
			return s.Hex("#F2F2F2"), s.Hex("#141414")
		}
		return s.Hex("#3A3A3A"), s.Hex("#D4D4D4")
	}
	if on {
		return s.Hex("#171717"), s.Hex("#FFFFFF")
	}
	return s.Hex("#D4D4D4"), s.Hex("#FFFFFF")
}

type fairySwitchTween struct {
	from, to, shown float32
	start           time.Time
	turned          bool
}

func newFairySwitchTween(v float32) *fairySwitchTween {
	return &fairySwitchTween{from: v, to: v, shown: v}
}

func (k *fairySwitchTween) set(to float32) {
	if to == k.to {
		return
	}
	k.from = k.shown
	k.to = to
	k.turned = true
}

func (k *fairySwitchTween) at(p *ui.Painter, d time.Duration) float32 {
	if k.turned {
		k.start = p.Now()
		k.turned = false
	}
	if k.shown == k.to {
		return k.to
	}
	if p.ReduceMotion() || d <= 0 {
		k.shown = k.to
		return k.to
	}
	t := float32(p.Now().Sub(k.start)) / float32(d)
	if t >= 1 {
		k.shown = k.to
		return k.to
	}
	if t < 0 {
		t = 0
	}
	// Smooth ease-out cubic
	u := 1 - t
	e := 1 - u*u*u
	k.shown = k.from + (k.to-k.from)*e
	p.AnimationFrame()
	return k.shown
}

// fairySwitch renders a V5.5 pure monochrome switch backed by ui.SwitchBase.
// Light: OFF #D4D4D4/#FFFFFF, ON #171717/#FFFFFF.
// Dark:  OFF #3A3A3A/#D4D4D4, ON #F2F2F2/#141414 (smoothly interpolated over 140ms).
func fairySwitch(on *ui.Signal[bool], label string) ui.Element {
	st := s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8), s.NoShrink(true))
	if label == "" {
		st = s.Of(st, s.Width(36), s.Height(20))
	}
	el := ui.SwitchBase(on).Style(st).Label(label).FocusRing(false)
	el.Children(func() {
		track := ui.Box().Style(s.Width(36), s.Height(20), s.NoShrink(true))
		initial := float32(0)
		if on.Peek() {
			initial = 1
		}
		tw := newFairySwitchTween(initial)
		track.Draw(func(p *ui.Painter, r ui.Rect) {
			dark := p.Theme().Dark
			pos := tw.at(p, 140*time.Millisecond)
			offTrack, offKnob := fairySwitchColors(dark, false)
			onTrack, onKnob := fairySwitchColors(dark, true)
			p.Fill(r, offTrack.Mix(onTrack, pos), r.H/2)

			const in = 2
			d := r.H - 2*in
			knob := ui.Rect{X: r.X + in + pos*(r.W-r.H), Y: r.Y + in, W: d, H: d}
			p.Shadow(knob, d/2, 0, 1, 2.5, 0, s.RGBA(0, 0, 0, 0.25))
			p.Fill(knob, offKnob.Mix(onKnob, pos), d/2)
			if el.FocusVisible() {
				p.FocusRing(r, r.H/2)
			}
		})
		ui.Effect(func() {
			if on.Get() {
				tw.set(1)
			} else {
				tw.set(0)
			}
			el.FocusVisible()
			track.Repaint()
		})
		if label != "" {
			ui.Text(label)
		}
	})
	return el
}

func dangerSoftBtn[V ui.StringValue](_ *ShellUI, label V, onClick func()) ui.Element {
	return ui.ButtonBase().
		Label(label).
		Style(
			s.MinHeight(28),
			s.Padding(5, 12),
			s.Radius(7),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(dangerSoftColor()),
			s.TextColor(s.Palette.Danger),
			s.Hover(s.Background(s.Palette.Danger), s.TextColor(s.Hex("#FFFFFF"))),
			pressScaleAttr(),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(s.FontSize(13), s.FontWeight(s.Medium))
		})
}

func dangerSolidBtn[V ui.StringValue](_ *ShellUI, label V, disabled any, onClick func()) ui.Element {
	btn := ui.ButtonBase().
		Label(label).
		Style(
			s.MinHeight(28),
			s.Padding(5, 13),
			s.Radius(7),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(s.LightDark(s.Hex("#E53945"), s.Hex("#DC2626"))),
			elevation1Shadow(),
			s.Hover(s.Opacity(0.88)),
			pressScaleAttr(),
			s.Disabled(s.Opacity(0.38)),
			ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(
				s.FontSize(13),
				s.FontWeight(s.Medium),
				s.TextColor(s.Hex("#FFFFFF")),
			)
		})
	switch d := disabled.(type) {
	case *ui.Signal[bool]:
		if d != nil {
			btn.Disabled(d)
		}
	case *ui.Memo[bool]:
		if d != nil {
			btn.Disabled(d)
		}
	case func() bool:
		if d != nil {
			btn.Disabled(d)
		}
	case bool:
		btn.Disabled(d)
	}
	return btn
}

// renderMainSurface wraps the V6.0 Layer 3 (#F5F5F7 / #161617) content backdrop for Settings & Admin
// so elevated #FFFFFF / #1F1F21 insetGroup cards sit with authentic macOS System Settings depth.
func renderMainSurface(_ *ShellUI, children func()) {
	ui.Row().Style(
		s.Grow(1),
		s.MinWidth(0),
		s.Height(s.Fill),
		s.Background(panelCanvasSurfaceColor()),
		s.BorderWidth(0, 0, 0, 0.5),
		s.BorderColor(hairlineSubtleColor()),
		s.Overflow(s.Clip),
	).Children(children)
}

// renderNavSidebarItem renders a V6.0 Settings / Admin left nav item over the vibrant/fallback rail
// with a borderless soft-mist selected fill (no white sticker border).
func renderNavSidebarItem(sh *ShellUI, label string, active bool, trailingCount int, onClick func()) {
	fg := s.Palette.TextMuted
	weight := s.Medium
	if active {
		fg = s.Palette.Text
		weight = s.Semibold
	}
	btn := ui.ButtonBase().
		Label(label).
		Style(
			s.Width(s.Fill),
			s.Padding(7, 10),
			s.Radius(7),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
			s.Hover(s.Background(sidebarHoverColor())),
			pressScaleAttr(),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick)
	if active {
		btn.Style(sidebarSelectedStyle(), s.Hover(s.Background(sidebarSelectedBg())))
	}
	btn.Children(func() {
		ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(8)).Children(func() {
			if sh != nil && !sh.IsMacOS() {
				barCol := s.Transparent
				if active {
					barCol = s.Palette.Accent
				}
				ui.Box().Style(s.Width(3), s.Height(16), s.Radius(99), s.Background(barCol), s.NoShrink(true))
			}
			ui.Text(label).Style(s.FontSize(13), s.FontWeight(weight), s.TextColor(fg), s.SingleLine(true))
		})
		if trailingCount > 0 {
			ui.Textf("%d", trailingCount).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()), tnumAttr(), s.NoShrink(true))
		}
	})
}

// --- V2.17 3D Volumetric Bot Avatar & Flat Scene-Symbol Picker Helpers (Bot rendering decoupled in bot_avatar.go) ---

// renderBotColorSwatches renders the 11-color dual-mode preset swatch row(s) with crisp selected ring feedback.
func renderBotColorSwatches(
	selectedColorID *ui.Signal[string],
	swatchSize, gap float32,
	rows [][]botColorPreset,
	innerRingBg s.Color,
	onSelect func(colorID string),
) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(gap)).Children(func() {
		for _, rowItems := range rows {
			items := rowItems
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(gap)).Children(func() {
				for _, item := range items {
					sw := item
					swName := botColorDisplayName(sw.ID)
					ui.ButtonBase().
						Label(tUIf("a11y.color_prefix", swName)).
						Tooltip(swName).
						Style(
							s.Size(swatchSize),
							s.Radius(999),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
							s.Hover(s.Scale(1.12)),
							s.Pressed(s.Scale(0.92)),
							ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: animPress120}),
							s.Dynamic(func() s.Attr {
								active := protocol.NormalizeBotAvatarColor(selectedColorID.Get()) == sw.ID
								if active {
									return s.Of(
										s.Scale(1.06),
										s.Background(innerRingBg),
										s.BorderWidth(1.5),
										s.BorderColor(s.Palette.TextMuted),
										s.Padding(2),
									)
								}
								return s.Of(
									s.Scale(1),
									s.Background(s.Transparent),
									s.BorderWidth(0),
									s.Padding(0),
								)
							}),
						).
						OnClick(func() {
							selectedColorID.Set(sw.ID)
							if onSelect != nil {
								onSelect(sw.ID)
							}
						}).
						Children(func() {
							ui.Box().Style(
								s.Width(s.Fill),
								s.Height(s.Fill),
								s.Radius(999),
								s.Background(botIconColorForID(sw.ID)),
								s.BorderWidth(1),
								s.BorderColor(s.LightDark(s.RGBA(0, 0, 0, 0.12), s.RGBA(255, 255, 255, 0.16))),
							)
						})
				}
			})
		}
	})
}

// renderSceneSymbolGrid renders the 16-icon flat scene-symbol picker grid strictly for non-Bot entities
// (such as Admin OAuth connector apps). Decoupled from the 14 V2.17 3D Bot avatar shapes.
func renderSceneSymbolGrid(
	selectedIconID *ui.Signal[string],
	selectedColorID *ui.Signal[string],
	cols int,
	cellW, cellH, iconSize, gap float32,
	onSelect func(iconID string),
) {
	if cols <= 0 {
		cols = 4
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(gap)).Children(func() {
		for start := 0; start < len(sceneSymbolPresets); start += cols {
			end := start + cols
			if end > len(sceneSymbolPresets) {
				end = len(sceneSymbolPresets)
			}
			rowItems := sceneSymbolPresets[start:end]
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(gap)).Children(func() {
				for _, item := range rowItems {
					ic := item
					icName := sceneSymbolDisplayName(ic.ID)
					btn := ui.ButtonBase().
						Label(tUIf("a11y.icon_prefix", icName)).
						Tooltip(icName).
						Style(
							s.Height(cellH),
							s.Radius(10),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Hover(s.Background(elevatedSurfaceColor()), s.Y(-1)),
							s.Pressed(s.Scale(0.94)),
							ui.Animate(&ui.Transition{Colors: true, Pose: true, Shadow: true, Animation: animPress120}),
							s.Dynamic(func() s.Attr {
								selected := protocol.NormalizeSceneIcon(selectedIconID.Get()) == ic.ID
								tint := botIconColorForID(selectedColorID.Get())
								if selected {
									return s.Of(
										s.Background(elevatedSurfaceColor()),
										s.BorderWidth(1.5),
										s.BorderColor(tint),
										s.Shadow(s.BoxShadow{
											Y:     1,
											Blur:  3,
											Color: s.LightDark(s.RGBA(0, 0, 0, 0.07), s.RGBA(0, 0, 0, 0.28)),
										}),
									)
								}
								return s.Of(
									s.Background(sidebarHoverColor()),
									s.BorderWidth(1.5),
									s.BorderColor(s.Transparent),
									s.Shadow(s.BoxShadow{}),
								)
							}),
						).
						OnClick(func() {
							selectedIconID.Set(ic.ID)
							if onSelect != nil {
								onSelect(ic.ID)
							}
						})
					if cellW > 0 {
						btn.Style(s.Width(cellW), s.NoShrink(true))
					} else {
						btn.Style(s.Grow(1), s.MinWidth(0))
					}
					btn.Children(func() {
						ui.Icon(ic.SVG).Style(
							s.Size(iconSize),
							s.NoShrink(true),
							s.Dynamic(func() s.Attr {
								return s.TextColor(botIconColorForID(selectedColorID.Get()))
							}),
						)
					})
				}
			})
		}
	})
}

// --- Natural Chinese Formatters (No raw technical enum leakage) ---

func providerLabel(p protocol.ModelProvider) string {
	switch p {
	case protocol.ProviderAnthropic:
		return "Anthropic"
	case protocol.ProviderOpenAICompat:
		return tUI("provider.openai_compat")
	case protocol.ProviderGemini:
		return "Gemini"
	case protocol.ProviderEmbedding:
		return tUI("provider.embedding")
	case protocol.ModelProvider(protocol.DecisionProtocolOpenAI):
		return tUI("provider.openai_decision")
	case protocol.ModelProvider(protocol.DecisionProtocolSystemOne):
		return "System One"
	case protocol.ModelProvider(protocol.DecisionProtocolGemini):
		return tUI("provider.gemini_decision")
	default:
		if strings.TrimSpace(string(p)) == "" {
			return tUI("provider.unconfigured")
		}
		return string(p)
	}
}

func roleLabel(r protocol.UserRole) string {
	switch r {
	case protocol.RoleOwner:
		return tUI("role.owner")
	case protocol.RoleAdmin:
		return tUI("role.admin")
	default:
		return tUI("role.user")
	}
}

func userStatusLabel(st protocol.UserStatus) string {
	switch st {
	case protocol.UserStatusPending:
		return tUI("user_status.pending")
	case protocol.UserStatusActive:
		return tUI("user_status.active")
	case protocol.UserStatusDisabled:
		return tUI("user_status.disabled")
	case protocol.UserStatusRejected:
		return tUI("user_status.rejected")
	default:
		return string(st)
	}
}

func memoryActionLabel(a protocol.MemoryRevisionAction) string {
	switch a {
	case protocol.MemoryActionCreate, protocol.MemoryActionRestore:
		return tUI("mem_action.create")
	case protocol.MemoryActionUpdate, protocol.MemoryActionArchive:
		return tUI("mem_action.update")
	case model.MemoryActionSleepArchive:
		return tUI("mem_action.sleep_archive")
	case model.MemoryActionSleepMerge:
		return tUI("mem_action.sleep_merge")
	case protocol.MemoryActionDelete, protocol.MemoryActionForget:
		return tUI("mem_action.delete")
	case protocol.MemoryActionRevert:
		return tUI("mem_action.revert")
	default:
		return tUI("mem_action.update")
	}
}

func formatRelativeTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	now := time.Now()
	d := now.Sub(t)
	if d < time.Minute {
		return tUI("time.just_now")
	}
	if d < time.Hour {
		return tUIf("time.minutes_ago", int(d.Minutes()))
	}
	local := t.Local()
	if sameLocalDate(local, now) {
		return tUIf("time.hours_ago", int(d.Hours()))
	}
	yesterday := now.AddDate(0, 0, -1)
	if sameLocalDate(local, yesterday) {
		return tUI("time.yesterday")
	}
	if d < 7*24*time.Hour {
		return tUIf("time.days_ago", int(d.Hours()/24))
	}
	if local.Year() == now.Year() {
		return local.Format("01-02")
	}
	return local.Format("2006-01-02")
}

func formatExpiryCleanLabel(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	hours := time.Until(*t).Hours()
	if hours <= 0 {
		return tUI("expiry.soon")
	}
	days := int(math.Ceil(hours / 24.0))
	if days <= 90 {
		return tUIf("expiry.in_days", days)
	}
	return tUIf("expiry.on_date", t.Local().Format("01/02"))
}

func callGroupLabel(g protocol.UsageCallGroup) string {
	switch g {
	case protocol.CallGroupChat:
		return tUI("usage.group.chat")
	case protocol.CallGroupBackgroundMemory:
		return tUI("usage.group.bg_memory")
	case protocol.CallGroupEmbedding:
		return tUI("usage.group.embedding")
	case protocol.CallGroupScheduled:
		return tUI("usage.group.scheduled")
	default:
		return string(g)
	}
}

func callTypeLabel(c protocol.UsageCallType) string {
	switch c {
	case protocol.CallTypeChatMain:
		return tUI("usage.type.chat_main")
	case protocol.CallTypeTopicRouting:
		return tUI("usage.type.routing")
	case protocol.CallTypeMemoryRewrite:
		return tUI("usage.type.rewrite")
	case protocol.CallTypeMemoryExtract:
		return tUI("usage.type.extract")
	case protocol.CallTypeMemorySleep:
		return tUI("usage.type.sleep")
	case protocol.CallTypeContextCompact:
		return tUI("usage.type.compact")
	case protocol.CallTypeMemoryEmbedding:
		return tUI("usage.type.embedding")
	case protocol.CallTypeScheduledRun:
		return tUI("usage.type.scheduled")
	case protocol.CallTypeToolSearch:
		return tUI("usage.type.tool_search")
	default:
		return string(c)
	}
}

func providerDefaultBaseURL(p protocol.ModelProvider) string {
	switch p {
	case protocol.ProviderAnthropic:
		return "https://api.anthropic.com"
	case protocol.ProviderGemini:
		return "https://generativelanguage.googleapis.com"
	default:
		return "https://api.openai.com/v1"
	}
}

func formatContextTokens(n int) string {
	if n <= 0 {
		return "—"
	}
	if n >= 1_000_000 {
		m := float64(n) / 1_000_000.0
		if math.Abs(m-math.Round(m)) < 0.05 {
			return fmt.Sprintf("%.0fM", m)
		}
		return fmt.Sprintf("%.1fM", m)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%dK", int(math.Round(float64(n)/1000.0)))
	}
	return strconv.Itoa(n)
}

func formatUSDPerMillionInput(micros int64) string {
	if micros <= 0 {
		return "0.00"
	}
	dollars := float64(micros) / 1_000_000.0
	if micros%10_000 == 0 {
		return fmt.Sprintf("%.2f", dollars)
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.4f", dollars), "0"), ".")
}

func parseUSDPerMillionToMicros(raw string) (int64, error) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "$"))
	if trimmed == "" {
		return 0, nil
	}
	v, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, fmt.Errorf("invalid usd price")
	}
	return int64(math.Round(v * 1_000_000.0)), nil
}

func formatAdminAPIError(err error) string {
	if err == nil {
		return ""
	}
	return model.LocalizeError(model.ActiveLang(), err)
}

// friendlyAuthError translates backend/network auth errors into clean localized copy
// without leaking raw HTTP status codes, protocol error codes, or technical stack traces.
func friendlyAuthError(raw string) string {
	return friendlyAuthErrorLang(raw, model.ActiveLang())
}

// friendlyAuthErrorLang translates backend/network auth errors for an explicit resolved language.
func friendlyAuthErrorLang(raw, lang string) string {
	lang = model.NormalizeResolvedLang(lang)
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	// Strip leading protocol error codes such as "ERR_UNAUTHORIZED: " or "http 401: ".
	var errCode protocol.ErrorCode
	if idx := strings.Index(trimmed, ": "); idx > 0 {
		prefix := trimmed[:idx]
		if strings.HasPrefix(prefix, "ERR_") {
			errCode = protocol.ErrorCode(prefix)
			trimmed = strings.TrimSpace(trimmed[idx+2:])
		} else if strings.HasPrefix(strings.ToLower(prefix), "http ") {
			trimmed = strings.TrimSpace(trimmed[idx+2:])
		}
	}
	low := strings.ToLower(trimmed)
	switch {
	case strings.Contains(low, "invalid email or password"),
		strings.Contains(low, "invalid credentials"),
		strings.Contains(low, "unauthorized") && !strings.Contains(low, "password"):
		return trLang(lang, "auth.err_bad_credentials")
	case strings.Contains(low, "current password") && strings.Contains(low, "incorrect"):
		return trLang(lang, "auth.err_bad_current_password")
	case strings.Contains(low, "connection refused"),
		strings.Contains(low, "no such host"),
		strings.Contains(low, "context deadline exceeded"),
		strings.Contains(low, "eof"):
		return trLang(lang, "auth.err_network")
	default:
		if errCode != "" {
			return model.LocalizeAPIError(lang, errCode, 0, trimmed)
		}
		if lang == model.LangEn && hasHanRunes(trimmed) {
			return model.TrLang(model.LangEn, "err.request_failed")
		}
		return trimmed
	}
}

func hasHanRunes(s string) bool {
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			return true
		}
	}
	return false
}

func scopeLabel(sc protocol.MemoryScope) string {
	if sc == protocol.MemoryScopeGlobal {
		return tUI("scope.global")
	}
	return tUI("scope.bot")
}

func formatUSDMicros(micros int64) string {
	dollars := float64(micros) / 1_000_000.0
	if dollars == 0 {
		return "$0.00"
	}
	if dollars < 0.01 {
		return fmt.Sprintf("$%.4f", dollars)
	}
	return fmt.Sprintf("$%.2f", dollars)
}

func formatTokenCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000.0)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000.0)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func formatPercent(ratio float64) string {
	return fmt.Sprintf("%.1f%%", ratio*100)
}

func formatShortTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	local := t.Local()
	now := time.Now()
	if local.Year() == now.Year() && local.YearDay() == now.YearDay() {
		return local.Format("15:04")
	}
	yesterday := now.AddDate(0, 0, -1)
	if local.Year() == yesterday.Year() && local.YearDay() == yesterday.YearDay() {
		return tUI("time.yesterday")
	}
	if local.Year() == now.Year() {
		return local.Format("01-02")
	}
	return local.Format("2006-01-02")
}

func formatDateSeparator(t time.Time) string {
	return formatTimeSeparator(t)
}

// formatTimeSeparator renders a local-timezone natural Chinese timestamp for centered chat dividers:
// Today: "今天 11:41", Yesterday: "昨天 18:52", Same year: "12月23日 18:52", Cross year: "2025年12月23日 18:52".
func formatTimeSeparator(t time.Time) string {
	return formatTimeSeparatorAt(t, time.Now())
}

func formatTimeSeparatorAt(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	local := t.Local()
	nowLocal := now.Local()
	hm := local.Format("15:04")
	if local.Year() == nowLocal.Year() && local.YearDay() == nowLocal.YearDay() {
		return tUIf("time.today_hm", hm)
	}
	yesterday := nowLocal.AddDate(0, 0, -1)
	if local.Year() == yesterday.Year() && local.YearDay() == yesterday.YearDay() {
		return tUIf("time.yesterday_hm", hm)
	}
	if local.Year() == nowLocal.Year() {
		if isEnglishActive() {
			return fmt.Sprintf("%s %d, %s", local.Format("Jan"), local.Day(), hm)
		}
		return tUIf("time.md_hm", int(local.Month()), local.Day(), hm)
	}
	if isEnglishActive() {
		return fmt.Sprintf("%s %d, %d %s", local.Format("Jan"), local.Day(), local.Year(), hm)
	}
	return tUIf("time.ymd_hm", local.Year(), int(local.Month()), local.Day(), hm)
}

func sameLocalDate(a, b time.Time) bool {
	la, lb := a.Local(), b.Local()
	return la.Year() == lb.Year() && la.YearDay() == lb.YearDay()
}

func truncateText(text string, maxRunes int) string {
	clean := strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
	r := []rune(clean)
	if len(r) <= maxRunes {
		return clean
	}
	return string(r[:maxRunes]) + "…"
}

func pendingUserCount(users []protocol.UserDTO) int {
	n := 0
	for _, u := range users {
		if u.Status == protocol.UserStatusPending {
			n++
		}
	}
	return n
}
