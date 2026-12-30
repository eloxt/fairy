package main

import (
	"bytes"
	"context"
	"image"
	_ "image/jpeg"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/screencapture"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/protocol"
)

// QuickChatWindowHandle abstracts the native QuickChat floating panel so window sizing,
// positioning, blur auto-dismiss, and lifecycle can be verified headlessly.
type QuickChatWindowHandle interface {
	Show()
	Hide()
	Focus()
	IsVisible() bool
	IsFocused() bool
	SetPosition(x, y int)
	SetSize(width, height int)
	Close()
	IsDestroyed() bool
}

type mygoQuickChatWindowHandle struct {
	w *mygo.Window
}

func (h *mygoQuickChatWindowHandle) Show()                     { h.w.Show() }
func (h *mygoQuickChatWindowHandle) Hide()                     { h.w.Hide() }
func (h *mygoQuickChatWindowHandle) Focus()                    { h.w.Focus() }
func (h *mygoQuickChatWindowHandle) IsVisible() bool           { return h.w.IsVisible() }
func (h *mygoQuickChatWindowHandle) IsFocused() bool           { return h.w.IsFocused() }
func (h *mygoQuickChatWindowHandle) SetPosition(x, y int)      { h.w.SetPosition(x, y) }
func (h *mygoQuickChatWindowHandle) SetSize(width, height int) { h.w.SetSize(width, height) }
func (h *mygoQuickChatWindowHandle) Close()                    { h.w.Close() }
func (h *mygoQuickChatWindowHandle) IsDestroyed() bool         { return h.w.IsDestroyed() }

// QuickChatScreenCaptureFunc captures the active window (if windowID > 0) or display
// and returns an in-memory JPEG byte slice capped to <=2 MiB.
type QuickChatScreenCaptureFunc func(ctx context.Context, windowID uint64) ([]byte, error)

// QuickChatManager owns the lazy-created QuickChat floating panel, its reactive state,
// top-edge anchored layout controller, foreground prober, and blur-protection guards.
type QuickChatManager struct {
	sh *ShellUI

	mu              sync.Mutex
	win             QuickChatWindowHandle
	windowFactory   func() QuickChatWindowHandle
	layout          *quickchat.LayoutController
	prober          quickchat.Prober
	workAreaFn      func() quickchat.DisplayWorkArea
	screenCaptureFn QuickChatScreenCaptureFunc
	onNeedLogin     func()
	onOpenMainBot   func(botID string)
	rememberedBotID string
	prevHWND        uintptr
	closed          bool

	capturingScreen atomic.Bool
	copyResetGen    atomic.Uint64
	sessionGen      atomic.Uint64
	summonGen       atomic.Uint64
	copyResetDelay  time.Duration

	// Reactive signals consumed strictly by QuickChat UI (never mutated during render).
	BotID                 *ui.Signal[string]
	FrontCtx              *ui.Signal[quickchat.FrontContext]
	AppChipDismissed      *ui.Signal[bool]
	SelectedChipDismissed *ui.Signal[bool]
	ScreenshotJPEG        *ui.Signal[[]byte]
	ScreenshotDismissed   *ui.Signal[bool]
	InputText             *ui.Signal[string]
	Expanded              *ui.Signal[bool]
	BotMenuOpen           *ui.Signal[bool]
	HoverPreviewOpen      *ui.Signal[bool]
	Pinned                *ui.Signal[bool]
	PermissionBanner      *ui.Signal[string]
	ErrorMsg              *ui.Signal[string]
	Sending               *ui.Signal[bool]
	LastQuestionText      *ui.Signal[string]
	LastUserMsgID         *ui.Signal[string]
	LastAssistantMsgID    *ui.Signal[string]
	LastRunID             *ui.Signal[string]
	CopiedFeedback        *ui.Signal[bool]
	WindowFocused         *ui.Signal[bool]
	FocusInputSeq         *ui.Signal[uint64]

	thumbMu  sync.Mutex
	thumbLen int
	thumbBmp *ui.Bitmap
}

// NewQuickChatManager constructs a QuickChat manager bound to ShellUI.
func NewQuickChatManager(sh *ShellUI) *QuickChatManager {
	m := &QuickChatManager{
		sh:                    sh,
		layout:                quickchat.NewLayoutController(),
		prober:                quickchat.NewNativeProber(),
		workAreaFn:            defaultQuickChatWorkArea,
		screenCaptureFn:       defaultQuickChatScreenCapture,
		copyResetDelay:        1200 * time.Millisecond,
		BotID:                 ui.NewSignal(""),
		FrontCtx:              ui.NewSignalFunc(quickchat.FrontContext{}, nil),
		AppChipDismissed:      ui.NewSignal(false),
		SelectedChipDismissed: ui.NewSignal(false),
		ScreenshotJPEG:        ui.NewSignalFunc([]byte(nil), nil),
		ScreenshotDismissed:   ui.NewSignal(false),
		InputText:             ui.NewSignal(""),
		Expanded:              ui.NewSignal(false),
		BotMenuOpen:           ui.NewSignal(false),
		HoverPreviewOpen:      ui.NewSignal(false),
		Pinned:                ui.NewSignal(false),
		PermissionBanner:      ui.NewSignal(""),
		ErrorMsg:              ui.NewSignal(""),
		Sending:               ui.NewSignal(false),
		LastQuestionText:      ui.NewSignal(""),
		LastUserMsgID:         ui.NewSignal(""),
		LastAssistantMsgID:    ui.NewSignal(""),
		LastRunID:             ui.NewSignal(""),
		CopiedFeedback:        ui.NewSignal(false),
		WindowFocused:         ui.NewSignal(false),
		FocusInputSeq:         ui.NewSignal[uint64](0),
	}
	m.windowFactory = m.createNativePanelWindow
	return m
}

func defaultQuickChatWorkArea() quickchat.DisplayWorkArea {
	pt := mygo.Screen.CursorScreenPoint()
	disp := mygo.Screen.DisplayNearestPoint(pt)
	wa := disp.WorkArea
	if wa.Width <= 0 || wa.Height <= 0 {
		wa = disp.Bounds
	}
	return quickchat.DisplayWorkArea{
		X:      wa.X,
		Y:      wa.Y,
		Width:  wa.Width,
		Height: wa.Height,
	}
}

func defaultQuickChatScreenCapture(ctx context.Context, windowID uint64) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var (
		img *image.RGBA
		err error
	)
	if windowID > 0 {
		img, err = screencapture.Capture(ctx, screencapture.WindowSource(windowID), screencapture.Options{})
	}
	if err != nil || img == nil {
		img, err = screencapture.Capture(ctx, screencapture.DisplaySource(0), screencapture.Options{})
	}
	if err != nil {
		return nil, err
	}
	return clienttools.ResizeImageToJPEG(img, clienttools.MaxCapturedImageWidth, clienttools.DefaultJPEGQuality)
}

func platformQuickChatVibrancy(goos string) mygo.Vibrancy {
	switch goos {
	case "darwin":
		return mygo.VibrancyPopover
	case "windows":
		return mygo.VibrancyAcrylic
	default:
		return mygo.VibrancyNone
	}
}

func (m *QuickChatManager) createNativePanelWindow() QuickChatWindowHandle {
	w := mygo.NewWindow(mygo.WindowOptions{
		Title:             "Fairy QuickChat",
		Width:             quickchat.MaxPanelWidth,
		Height:            quickchat.HeightCompactBase,
		Frameless:         true,
		Panel:             true,
		AlwaysOnTop:       true,
		SkipTaskbar:       true,
		DisableResize:     true,
		DisableMinimize:   true,
		DisableMaximize:   true,
		DisableFullScreen: true,
		CornerRadius:      14,
		Vibrancy:          platformQuickChatVibrancy(runtime.GOOS),
		Hidden:            true,
		BackgroundColor:   "light-dark(#ffffff, #1f1f21)",
		Content: ui.View(func() {
			renderQuickChatPanel(m.sh, m)
		}),
	})
	w.OnFocus(func() {
		m.runUI(func() {
			m.WindowFocused.Set(true)
		})
	})
	w.OnBlur(func() {
		m.runUI(func() {
			m.WindowFocused.Set(false)
			m.HandleBlur()
		})
	})
	w.OnClose(func(e *mygo.CloseEvent) {
		if !e.Quitting {
			e.PreventDefault()
			m.runUI(func() {
				m.Dismiss()
			})
		}
	})
	return &mygoQuickChatWindowHandle{w: w}
}

// SetWindowFactory overrides native window creation (used in headless tests).
func (m *QuickChatManager) SetWindowFactory(fn func() QuickChatWindowHandle) {
	m.mu.Lock()
	if fn != nil {
		m.windowFactory = fn
	}
	m.mu.Unlock()
}

// SetProber overrides the foreground window prober (used in headless tests).
func (m *QuickChatManager) SetProber(p quickchat.Prober) {
	m.mu.Lock()
	if p != nil {
		m.prober = p
	}
	m.mu.Unlock()
}

// SetWorkAreaFunc overrides screen work area lookup (used in headless tests).
func (m *QuickChatManager) SetWorkAreaFunc(fn func() quickchat.DisplayWorkArea) {
	m.mu.Lock()
	if fn != nil {
		m.workAreaFn = fn
	}
	m.mu.Unlock()
}

// SetScreenCaptureFunc overrides screen capture (used in headless tests).
func (m *QuickChatManager) SetScreenCaptureFunc(fn QuickChatScreenCaptureFunc) {
	m.mu.Lock()
	if fn != nil {
		m.screenCaptureFn = fn
	}
	m.mu.Unlock()
}

// SetNavigationHooks wires callbacks to show/focus main window for login or bot continuation.
func (m *QuickChatManager) SetNavigationHooks(onNeedLogin func(), onOpenMainBot func(botID string)) {
	m.mu.Lock()
	m.onNeedLogin = onNeedLogin
	m.onOpenMainBot = onOpenMainBot
	m.mu.Unlock()
}

func (m *QuickChatManager) runUI(fn func()) {
	if fn == nil {
		return
	}
	if m.sh != nil && m.sh.App != nil {
		m.sh.App.RunOnUI(fn)
		return
	}
	fn()
}

func (m *QuickChatManager) ensureWindowLocked() QuickChatWindowHandle {
	if m.win != nil && !m.win.IsDestroyed() {
		return m.win
	}
	if m.windowFactory == nil {
		return nil
	}
	m.win = m.windowFactory()
	return m.win
}

// IsVisible reports whether the QuickChat floating panel is currently shown.
func (m *QuickChatManager) IsVisible() bool {
	m.mu.Lock()
	w := m.win
	m.mu.Unlock()
	return w != nil && !w.IsDestroyed() && w.IsVisible()
}

// Toggle summons QuickChat when hidden, or dismisses it when visible.
// If the user is not signed in, it routes focus to the main window login view.
func (m *QuickChatManager) Toggle() {
	if m == nil {
		return
	}
	if m.IsVisible() {
		m.Dismiss()
		return
	}
	m.Summon()
}

// Summon probes the foreground window (when auto-context is enabled), positions the
// panel horizontally centered in the upper 20% of the cursor's display, and shows it.
func (m *QuickChatManager) Summon() {
	if m == nil || m.sh == nil || m.sh.App == nil {
		return
	}
	if m.sh.App.Gate.Peek() != model.GateReady {
		m.mu.Lock()
		loginFn := m.onNeedLogin
		m.mu.Unlock()
		if loginFn != nil {
			loginFn()
		}
		return
	}

	m.mu.Lock()
	prober := m.prober
	waFn := m.workAreaFn
	remembered := m.rememberedBotID
	m.mu.Unlock()

	autoCtx := m.sh.App.LocalTools.Peek().QuickChatAutoContext
	var fc quickchat.FrontContext
	if autoCtx && prober != nil {
		probeCtx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		fc = prober.ProbeFrontmost(probeCtx)
		cancel()
	} else if prober != nil {
		fc = quickchat.FrontContext{AccessibilityGranted: prober.CheckAccessibility().Granted}
	}

	botID := m.sh.App.ResolveQuickChatBotID(remembered)

	m.mu.Lock()
	m.prevHWND = fc.PrevHWND
	if botID != "" {
		m.rememberedBotID = botID
	}
	m.mu.Unlock()

	m.summonGen.Add(1)
	m.clearThumbCache()
	m.BotID.Set(botID)
	m.FrontCtx.Set(fc)
	m.AppChipDismissed.Set(false)
	m.SelectedChipDismissed.Set(false)
	m.ScreenshotJPEG.Set(nil)
	m.ScreenshotDismissed.Set(false)
	m.InputText.Set("")
	m.Expanded.Set(false)
	m.BotMenuOpen.Set(false)
	m.HoverPreviewOpen.Set(false)
	m.PermissionBanner.Set("")
	m.ErrorMsg.Set("")
	m.Sending.Set(false)
	m.LastQuestionText.Set("")
	m.LastUserMsgID.Set("")
	m.LastAssistantMsgID.Set("")
	m.LastRunID.Set("")
	m.CopiedFeedback.Set(false)

	var wa quickchat.DisplayWorkArea
	if waFn != nil {
		wa = waFn()
	}
	in := m.buildLayoutInput()

	m.mu.Lock()
	rect := m.layout.SummonBounds(wa, in)
	w := m.ensureWindowLocked()
	m.mu.Unlock()

	if w != nil {
		w.SetPosition(rect.X, rect.Y)
		w.SetSize(rect.Width, rect.Height)
		w.Show()
		w.Focus()
	}
	m.WindowFocused.Set(true)
	m.FocusInputSeq.Set(m.FocusInputSeq.Peek() + 1)
}

// Dismiss hides QuickChat without canceling any running cloud generation and restores
// OS focus to the previous foreground window (Windows HWND; macOS Panel restores automatically).
func (m *QuickChatManager) Dismiss() {
	if m == nil {
		return
	}
	m.summonGen.Add(1)
	m.BotMenuOpen.Set(false)
	m.HoverPreviewOpen.Set(false)
	m.WindowFocused.Set(false)

	m.mu.Lock()
	w := m.win
	prevHWND := m.prevHWND
	m.prevHWND = 0
	prober := m.prober
	m.layout.Reset()
	m.mu.Unlock()

	if w != nil && !w.IsDestroyed() && w.IsVisible() {
		w.Hide()
	}
	if prevHWND != 0 && prober != nil {
		prober.RestoreForegroundWindow(prevHWND)
	}
}

// ResetForLogout hides and clears all QuickChat state when the user logs out or is revoked.
func (m *QuickChatManager) ResetForLogout() {
	if m == nil {
		return
	}
	m.sessionGen.Add(1)
	m.summonGen.Add(1)
	m.copyResetGen.Add(1)
	m.Pinned.Set(false)
	m.Dismiss()
	m.clearThumbCache()
	m.mu.Lock()
	m.rememberedBotID = ""
	m.mu.Unlock()
	m.BotID.Set("")
	m.FrontCtx.Set(quickchat.FrontContext{})
	m.ScreenshotJPEG.Set(nil)
	m.InputText.Set("")
	m.Expanded.Set(false)
	m.BotMenuOpen.Set(false)
	m.HoverPreviewOpen.Set(false)
	m.Sending.Set(false)
	m.CopiedFeedback.Set(false)
	m.PermissionBanner.Set("")
	m.ErrorMsg.Set("")
	m.LastQuestionText.Set("")
	m.LastUserMsgID.Set("")
	m.LastAssistantMsgID.Set("")
	m.LastRunID.Set("")
}

// HandleBotDeleted falls back to the default Fairy bot if QuickChat's active bot was deleted.
func (m *QuickChatManager) HandleBotDeleted(botID string) {
	if m == nil || m.sh == nil || m.sh.App == nil {
		return
	}
	m.mu.Lock()
	if m.rememberedBotID == botID {
		m.rememberedBotID = ""
	}
	m.mu.Unlock()

	m.runUI(func() {
		if m.BotID.Peek() == botID {
			fallback := m.sh.App.ResolveQuickChatBotID("")
			m.BotID.Set(fallback)
			if m.Expanded.Peek() {
				m.Expanded.Set(false)
				m.LastAssistantMsgID.Set("")
				m.LastUserMsgID.Set("")
				m.LastRunID.Set("")
				m.SyncWindowSize()
			}
		}
	})
}

// Close destroys the QuickChat panel on explicit application quit.
func (m *QuickChatManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	w := m.win
	m.win = nil
	m.mu.Unlock()
	if w != nil && !w.IsDestroyed() {
		w.Close()
	}
}

// HandleBlur auto-hides QuickChat on focus loss unless protected by Pin, an active
// screenshot/permission handoff, or a pending confirmation/clarification card.
func (m *QuickChatManager) HandleBlur() {
	if m == nil || !m.IsVisible() {
		return
	}
	if m.capturingScreen.Load() {
		return
	}
	if m.Pinned.Peek() {
		return
	}
	if m.hasPendingConfirmation() {
		return
	}
	m.Dismiss()
}

func (m *QuickChatManager) hasPendingConfirmation() bool {
	if m.sh == nil || m.sh.App == nil || !m.Expanded.Peek() {
		return false
	}
	botID := m.BotID.Peek()
	if botID == "" {
		return false
	}
	bs := m.sh.App.BotState(botID)
	if bs == nil {
		return false
	}
	msgs := bs.Messages.Peek()
	userID := m.LastUserMsgID.Peek()
	runID := m.LastRunID.Peek()
	asstID := m.LastAssistantMsgID.Peek()
	if userID == "" && runID == "" && asstID == "" {
		return false
	}
	for _, msg := range model.QuickChatTurnMessages(msgs, userID, runID, asstID) {
		if msg.Status == protocol.MessageStatusAwaitingApproval || msg.Status == protocol.MessageStatusAwaitingQuestion {
			return true
		}
	}
	approvals, questions := model.QuickChatTurnCards(msgs, userID, runID, asstID)
	for _, a := range approvals {
		if a.Status == protocol.ToolApprovalPending {
			return true
		}
	}
	for _, q := range questions {
		if q.Status == protocol.ToolQuestionPending {
			return true
		}
	}
	return false
}

// SelectBot switches QuickChat's active Bot and remembers it for subsequent summons.
func (m *QuickChatManager) SelectBot(botID string) {
	if strings.TrimSpace(botID) == "" {
		return
	}
	m.mu.Lock()
	m.rememberedBotID = botID
	m.mu.Unlock()
	m.BotID.Set(botID)
	m.BotMenuOpen.Set(false)
	m.ErrorMsg.Set("")
	m.SyncWindowSize()
}

// HasActiveAppChip reports whether the foreground app/window chip is visible.
func (m *QuickChatManager) HasActiveAppChip() bool {
	fc := m.FrontCtx.Peek()
	return fc.HasAppChip() && !m.AppChipDismissed.Peek()
}

// HasActiveSelectedChip reports whether the selected-text chip is visible.
func (m *QuickChatManager) HasActiveSelectedChip() bool {
	fc := m.FrontCtx.Peek()
	return fc.HasSelectedTextChip() && !m.SelectedChipDismissed.Peek()
}

// HasActiveScreenshotChip reports whether the attached screenshot chip is visible.
func (m *QuickChatManager) HasActiveScreenshotChip() bool {
	return len(m.ScreenshotJPEG.Peek()) > 0 && !m.ScreenshotDismissed.Peek()
}

// HasAnyActiveChip reports whether any context chip is currently attached.
func (m *QuickChatManager) HasAnyActiveChip() bool {
	return m.HasActiveAppChip() || m.HasActiveSelectedChip() || m.HasActiveScreenshotChip()
}

// DismissAppChip removes the app/window chip from the current turn.
func (m *QuickChatManager) DismissAppChip() {
	m.AppChipDismissed.Set(true)
	if !m.HasAnyActiveChip() {
		m.HoverPreviewOpen.Set(false)
	}
	m.SyncWindowSize()
}

// DismissSelectedChip removes the selected-text chip from the current turn.
func (m *QuickChatManager) DismissSelectedChip() {
	m.SelectedChipDismissed.Set(true)
	if !m.HasAnyActiveChip() {
		m.HoverPreviewOpen.Set(false)
	}
	m.SyncWindowSize()
}

// DismissScreenshotChip removes the attached screenshot chip from the current turn.
func (m *QuickChatManager) DismissScreenshotChip() {
	m.ScreenshotDismissed.Set(true)
	m.ScreenshotJPEG.Set(nil)
	m.clearThumbCache()
	if !m.HasAnyActiveChip() {
		m.HoverPreviewOpen.Set(false)
	}
	m.SyncWindowSize()
}

// PopLastChip removes the rightmost active chip (invoked on Backspace when input is empty).
func (m *QuickChatManager) PopLastChip() bool {
	if m.HasActiveScreenshotChip() {
		m.DismissScreenshotChip()
		return true
	}
	if m.HasActiveSelectedChip() {
		m.DismissSelectedChip()
		return true
	}
	if m.HasActiveAppChip() {
		m.DismissAppChip()
		return true
	}
	return false
}

// AttachCurrentScreen captures the target foreground window (or full display fallback)
// in memory as JPEG and attaches it as the screenshot chip.
func (m *QuickChatManager) AttachCurrentScreen() {
	if m == nil || m.sh == nil {
		return
	}
	if m.capturingScreen.Swap(true) {
		return
	}

	if m.sh.IsMacOS() {
		check := m.sh.CheckScreenRecording
		if check == nil {
			check = func() clienttools.ScreenRecordingStatus {
				return clienttools.CheckScreenRecordingPermission("darwin")
			}
		}
		st := check()
		if st.Supported && !st.Granted {
			m.capturingScreen.Store(false)
			m.PermissionBanner.Set(trPeek(m.sh, "quickchat.err_no_screen_perm"))
			m.SyncWindowSize()
			return
		}
	}

	m.mu.Lock()
	capFn := m.screenCaptureFn
	m.mu.Unlock()
	if capFn == nil {
		m.capturingScreen.Store(false)
		return
	}

	targetWinID := m.FrontCtx.Peek().WindowID
	gen := m.sessionGen.Load()
	sGen := m.summonGen.Load()
	go func() {
		defer m.capturingScreen.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		jpegBytes, err := capFn(ctx, targetWinID)
		m.runUI(func() {
			if m.sessionGen.Load() != gen || m.summonGen.Load() != sGen {
				return
			}
			if err != nil {
				if strings.Contains(strings.ToLower(err.Error()), "denied") ||
					strings.Contains(strings.ToLower(err.Error()), "permission") ||
					strings.Contains(err.Error(), "权限") {
					m.PermissionBanner.Set(trPeek(m.sh, "quickchat.err_no_screen_perm"))
				} else {
					m.ErrorMsg.Set(trPeek(m.sh, "quickchat.err_capture_failed"))
				}
				m.SyncWindowSize()
				return
			}
			m.PermissionBanner.Set("")
			m.ErrorMsg.Set("")
			m.clearThumbCache()
			m.ScreenshotDismissed.Set(false)
			m.ScreenshotJPEG.Set(jpegBytes)
			m.SyncWindowSize()
		})
	}()
}

// OpenAccessibilitySettingsFromPreview opens macOS Accessibility settings without
// triggering an accidental QuickChat blur dismiss during the handoff.
func (m *QuickChatManager) OpenAccessibilitySettingsFromPreview() {
	if m == nil {
		return
	}
	m.capturingScreen.Store(true)
	defer func() {
		time.AfterFunc(400*time.Millisecond, func() {
			m.capturingScreen.Store(false)
		})
	}()
	if m.sh != nil && m.sh.OpenAccessibilitySettings != nil {
		_ = m.sh.OpenAccessibilitySettings()
		return
	}
	m.mu.Lock()
	prober := m.prober
	m.mu.Unlock()
	if prober != nil {
		_ = prober.OpenAccessibilitySettings()
	}
}

// OpenScreenRecordingSettingsFromBanner opens macOS Screen Recording settings safely.
func (m *QuickChatManager) OpenScreenRecordingSettingsFromBanner() {
	if m == nil {
		return
	}
	m.capturingScreen.Store(true)
	defer func() {
		time.AfterFunc(400*time.Millisecond, func() {
			m.capturingScreen.Store(false)
		})
	}()
	if m.sh != nil && m.sh.OpenScreenRecordingSettings != nil {
		_ = m.sh.OpenScreenRecordingSettings()
		return
	}
	_ = clienttools.OpenScreenRecordingSettings()
}

// Send dispatches the current QuickChat message and attached ephemeral context to the
// selected Bot, expanding the panel ONCE to TierReplyExpanded while keeping the top edge fixed.
func (m *QuickChatManager) Send() {
	if m == nil || m.sh == nil || m.sh.App == nil {
		return
	}
	if m.Sending.Peek() {
		return
	}
	botID := m.BotID.Peek()
	if botID == "" {
		botID = m.sh.App.ResolveQuickChatBotID("")
		m.BotID.Set(botID)
	}
	if botID == "" {
		m.ErrorMsg.Set(trPeek(m.sh, "quickchat.err_no_bot"))
		m.SyncWindowSize()
		return
	}

	rawText := strings.TrimSpace(m.InputText.Peek())
	var shot []byte
	if m.HasActiveScreenshotChip() {
		shot = m.ScreenshotJPEG.Peek()
	}
	ephemeral := quickchat.ToEphemeralDTO(
		m.FrontCtx.Peek(),
		m.HasActiveAppChip(),
		m.HasActiveSelectedChip(),
		shot,
	)

	if rawText == "" && (ephemeral == nil || ephemeral.ScreenshotBase64 == "") {
		return
	}

	questionLabel := rawText
	if questionLabel == "" && ephemeral != nil && ephemeral.ScreenshotBase64 != "" {
		questionLabel = trPeek(m.sh, "quickchat.screen_placeholder")
	}

	m.Sending.Set(true)
	m.ErrorMsg.Set("")
	m.PermissionBanner.Set("")
	m.BotMenuOpen.Set(false)
	m.HoverPreviewOpen.Set(false)

	gen := m.sessionGen.Load()
	sGen := m.summonGen.Load()
	go func() {
		resp, err := m.sh.App.SendMessageWithEphemeralContext(context.Background(), botID, rawText, ephemeral)
		m.runUI(func() {
			if m.sessionGen.Load() != gen || m.summonGen.Load() != sGen {
				return
			}
			m.Sending.Set(false)
			if err != nil {
				m.ErrorMsg.Set(err.Error())
				m.SyncWindowSize()
				return
			}
			// Ephemeral context is strictly single-turn: clear chips after dispatch.
			m.InputText.Set("")
			m.AppChipDismissed.Set(true)
			m.SelectedChipDismissed.Set(true)
			m.ScreenshotDismissed.Set(true)
			m.ScreenshotJPEG.Set(nil)
			m.clearThumbCache()

			m.LastQuestionText.Set(questionLabel)
			m.LastUserMsgID.Set(resp.UserMessage.ID)
			m.LastAssistantMsgID.Set(resp.AssistantMessageID())
			m.LastRunID.Set(resp.RunID)
			m.CopiedFeedback.Set(false)
			m.Expanded.Set(true)
			m.SyncWindowSize()
		})
	}()
}

// StopActiveRun stops the currently streaming run for QuickChat's active Bot.
func (m *QuickChatManager) StopActiveRun() {
	if m == nil || m.sh == nil || m.sh.App == nil {
		return
	}
	botID := m.BotID.Peek()
	if botID == "" {
		return
	}
	go func() {
		_, _ = m.sh.App.StopRun(context.Background(), botID)
	}()
}

// CopyLastReply copies the latest QuickChat assistant response to clipboard and flashes
// "✓ 已复制" for 1.2s using an atomic generation guard.
func (m *QuickChatManager) CopyLastReply() {
	if m == nil || m.sh == nil {
		return
	}
	body := m.currentAssistantBody()
	if strings.TrimSpace(body) == "" {
		return
	}
	if m.sh.WriteClipboard != nil {
		m.sh.WriteClipboard(body)
	}
	gen := m.copyResetGen.Add(1)
	m.CopiedFeedback.Set(true)
	delay := m.copyResetDelay
	if delay <= 0 {
		delay = 1200 * time.Millisecond
	}
	time.AfterFunc(delay, func() {
		if m.copyResetGen.Load() != gen {
			return
		}
		m.runUI(func() {
			if m.copyResetGen.Load() == gen {
				m.CopiedFeedback.Set(false)
			}
		})
	})
}

// FocusFollowUp prepares the input box for an immediate follow-up turn inside QuickChat.
func (m *QuickChatManager) FocusFollowUp() {
	if m == nil {
		return
	}
	m.ErrorMsg.Set("")
	m.BotMenuOpen.Set(false)
	m.HoverPreviewOpen.Set(false)
	m.FocusInputSeq.Set(m.FocusInputSeq.Peek() + 1)
}

// OpenInMainWindow hands the active QuickChat bot conversation off to the main Fairy window
// and hides the QuickChat panel.
func (m *QuickChatManager) OpenInMainWindow() {
	if m == nil {
		return
	}
	botID := m.BotID.Peek()
	if botID == "" && m.sh != nil && m.sh.App != nil {
		botID = m.sh.App.ResolveQuickChatBotID("")
	}
	m.Pinned.Set(false)
	m.Dismiss()
	m.mu.Lock()
	openFn := m.onOpenMainBot
	m.mu.Unlock()
	if openFn != nil {
		openFn(botID)
	}
}

func (m *QuickChatManager) currentAssistantBody() string {
	if m.sh == nil || m.sh.App == nil {
		return ""
	}
	botID := m.BotID.Peek()
	if botID == "" {
		return ""
	}
	userID := m.LastUserMsgID.Peek()
	runID := m.LastRunID.Peek()
	asstID := m.LastAssistantMsgID.Peek()

	// V2.11: prefer the last visible assistant bubble of the current turn.
	if bs := m.sh.App.BotState(botID); bs != nil {
		bubbles := model.QuickChatTurnBubbles(bs.Messages.Peek(), userID, runID, asstID)
		if latest := model.LatestVisibleBubbleContent(bubbles); latest != "" {
			return latest
		}
	}
	if live := m.sh.App.ActiveRunForBot(botID); live != nil && (runID == "" || live.RunID == runID) {
		if txt := strings.TrimSpace(live.GetText()); txt != "" {
			return txt
		}
	}
	return ""
}

func (m *QuickChatManager) buildLayoutInput() quickchat.LayoutInput {
	hasChips := m.HasAnyActiveChip()
	tier := quickchat.TierCompactInput
	if m.Expanded.Peek() {
		tier = quickchat.TierReplyExpanded
	} else if hasChips {
		tier = quickchat.TierContextChips
	}
	return quickchat.LayoutInput{
		Tier:             tier,
		HasChips:         hasChips,
		InputLines:       quickchat.EstimateInputLines(m.InputText.Peek()),
		PermissionBanner: m.PermissionBanner.Peek() != "",
		HoverPreviewOpen: m.HoverPreviewOpen.Peek() && hasChips,
		BotMenuOpen:      m.BotMenuOpen.Peek(),
		HasErrorBanner:   m.ErrorMsg.Peek() != "",
	}
}

// SyncWindowSize recomputes the explicit top-edge anchored height from discrete UI state
// and calls win.SetSize only when the height tier actually changed.
func (m *QuickChatManager) SyncWindowSize() {
	if m == nil {
		return
	}
	in := m.buildLayoutInput()
	m.mu.Lock()
	w := m.win
	visible := w != nil && !w.IsDestroyed() && w.IsVisible()
	width, height, changed := m.layout.ComputeResize(in)
	m.mu.Unlock()

	if visible && changed {
		w.SetSize(width, height)
	}
}

// LayoutAnchor exposes the current pinned anchor rectangle (used in unit tests).
func (m *QuickChatManager) LayoutAnchor() quickchat.WindowRect {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.layout.Anchor()
}

func (m *QuickChatManager) clearThumbCache() {
	m.thumbMu.Lock()
	m.thumbBmp = nil
	m.thumbLen = 0
	m.thumbMu.Unlock()
}

func (m *QuickChatManager) screenshotThumbnail(raw []byte) *ui.Bitmap {
	if len(raw) == 0 {
		return nil
	}
	m.thumbMu.Lock()
	defer m.thumbMu.Unlock()
	if m.thumbBmp != nil && m.thumbLen == len(raw) {
		return m.thumbBmp
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	bmp := ui.NewBitmap(img)
	m.thumbBmp = bmp
	m.thumbLen = len(raw)
	return bmp
}

func quickChatCardBg() s.Color {
	return s.LightDark(s.Hex("#FFFFFF"), s.Hex("#1F1F21"))
}

func quickChatSurfaceAttr() s.Attr {
	ctx := ui.Current()
	return s.Background(func() s.Color {
		if ctx != nil && ctx.Vibrancy().Get() && !ctx.Preferences().ReduceTransparency {
			return s.LightDark(s.RGBA(255, 255, 255, 0.82), s.RGBA(31, 31, 33, 0.82))
		}
		return quickChatCardBg()
	})
}

func quickChatChipBg() s.Color {
	return s.LightDark(s.Hex("#F4F4F4"), s.Hex("#282828"))
}

func quickChatChipHoverBg() s.Color {
	return s.LightDark(s.Hex("#E8E8E8"), s.Hex("#323232"))
}

func quickChatBorderColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.12), s.RGBA(255, 255, 255, 0.14))
}

func quickChatPreviewBg() s.Color {
	return s.LightDark(s.Hex("#FAFAFA"), s.Hex("#242424"))
}

func quickChatSortedBots(bots []protocol.BotDTO) []protocol.BotDTO {
	out := make([]protocol.BotDTO, len(bots))
	copy(out, bots)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsDefault != out[j].IsDefault {
			return out[i].IsDefault
		}
		if out[i].IsPinned != out[j].IsPinned {
			return out[i].IsPinned
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func formatQuickChatAppChip(fc quickchat.FrontContext) string {
	app := strings.TrimSpace(fc.AppName)
	title := strings.TrimSpace(fc.WindowTitle)
	if app == "" {
		return ""
	}
	if title == "" {
		return app
	}
	return tUIf("quickchat.app_chip_fmt", app, truncateQuickChatRunes(title, 26))
}

func formatQuickChatSelectedChip(fc quickchat.FrontContext) string {
	n := fc.SelectedTextRunes
	if n <= 0 {
		n = utf8.RuneCountInString(fc.SelectedText)
	}
	if fc.SelectedTruncated {
		return tUICount(n, "quickchat.sel_chip_trunc_one", "quickchat.sel_chip_trunc", n)
	}
	return tUICount(n, "quickchat.sel_chip_one", "quickchat.sel_chip", n)
}

func truncateQuickChatRunes(str string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(str) <= maxRunes {
		return str
	}
	r := []rune(str)
	if maxRunes <= 1 {
		return string(r[:maxRunes])
	}
	return string(r[:maxRunes-1]) + "…"
}

// renderQuickChatPanel renders the complete V2.5-B QuickChat floating panel UI
// strictly adhering to V5.4 Light/Dark tokens and MyGo reactive safety (0 render writes).
func renderQuickChatPanel(sh *ShellUI, m *QuickChatManager) {
	ctx := ui.Current()
	ui.Effect(func() {
		if ctx != nil {
			applyAppearanceTheme(sh)
		}
	})

	// Sync explicit height when composer line count changes (never inside render closures).
	linesMemo := ui.NewMemo(func() int {
		return quickchat.EstimateInputLines(m.InputText.Get())
	})
	linesInit := false
	ui.Watch(linesMemo.Get, func(cur, prev int) {
		if !linesInit {
			linesInit = true
			return
		}
		if cur != prev {
			m.SyncWindowSize()
		}
	})

	// Reactive active Bot snapshot.
	activeBotMemo := ui.NewMemoFunc(func() protocol.BotDTO {
		bots := sh.App.Bots.Get()
		targetID := m.BotID.Get()
		for _, b := range bots {
			if b.ID == targetID {
				return b
			}
		}
		for _, b := range bots {
			if b.IsDefault {
				return b
			}
		}
		if len(bots) > 0 {
			return bots[0]
		}
		return protocol.BotDTO{Name: "Fairy", AvatarIcon: protocol.DefaultBotAvatarIcon, AvatarColor: protocol.DefaultBotAvatarColor}
	}, func(a, b protocol.BotDTO) bool {
		return reflect.DeepEqual(a, b)
	})

	hasAnyChipMemo := ui.NewMemo(func() bool {
		fc := m.FrontCtx.Get()
		appOK := fc.HasAppChip() && !m.AppChipDismissed.Get()
		selOK := fc.HasSelectedTextChip() && !m.SelectedChipDismissed.Get()
		shotOK := len(m.ScreenshotJPEG.Get()) > 0 && !m.ScreenshotDismissed.Get()
		return appOK || selOK || shotOK
	})

	isRunningMemo := ui.NewMemo(func() bool {
		_ = sh.App.ActiveRunVersion.Get()
		botID := m.BotID.Get()
		return botID != "" && sh.App.ActiveRunForBot(botID) != nil
	})

	canSendMemo := ui.NewMemo(func() bool {
		if m.Sending.Get() {
			return false
		}
		if strings.TrimSpace(m.InputText.Get()) != "" {
			return true
		}
		return len(m.ScreenshotJPEG.Get()) > 0 && !m.ScreenshotDismissed.Get()
	})

	ui.Shortcut(0, ui.KeyEscape, func() {
		if m.BotMenuOpen.Peek() {
			m.BotMenuOpen.Set(false)
			m.SyncWindowSize()
			return
		}
		if m.HoverPreviewOpen.Peek() {
			m.HoverPreviewOpen.Set(false)
			m.SyncWindowSize()
			return
		}
		m.Dismiss()
	})

	ui.Box().Label(trFn(sh, "quickchat.panel_a11y")).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		quickChatSurfaceAttr(),
		s.BorderWidth(0.5),
		s.BorderColor(hairlineStrongColor()),
		s.Radius(14),
		elevation3Shadow(),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			// --- Top Bar (42px): Bot Switcher Pill + Pin + Open Main Window + Esc Hint ---
			ui.Row().Style(
				s.Width(s.Fill),
				s.Height(42),
				s.Padding(0, 14),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(8),
			).Children(func() {
				// Left: Bot Switcher Pill
				ui.Dynamic(func() {
					bot := activeBotMemo.Get()
					menuOpen := m.BotMenuOpen.Get()
					bg := quickChatChipBg()
					if menuOpen {
						bg = quickChatChipHoverBg()
					}
					ui.Box().Label(trFn(sh, "quickchat.switch_bot_a11y")).Style(
						s.Height(28),
						s.Padding(0, 10, 0, 5),
						s.Radius(14),
						s.Background(bg),
						s.Hover(s.Background(quickChatChipHoverBg())),
						s.Cursor(s.CursorPointer),
						s.Align(s.Center),
					).OnClick(func() {
						m.BotMenuOpen.Set(!m.BotMenuOpen.Peek())
						m.HoverPreviewOpen.Set(false)
						m.SyncWindowSize()
					}).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
							renderBotAvatarView(BotAvatarProps{
								BotID:    bot.ID,
								IconID:   bot.AvatarIcon,
								ColorID:  bot.AvatarColor,
								BoxSize:  20,
								IconSize: 11,
								Scene:    AvatarSceneQuickChat,
							})
							ui.Text(bot.Name).Style(
								s.FontSize(13),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Text),
								s.MaxLines(1),
							)
							renderIcon(sh, "chevron.down", svgChevronDown, 11, textTertiaryColor())
						})
					})
				})

				// Right: Pin + Open Main Window + Esc hint (NEVER hardcode summon hotkey)
				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Dynamic(func() {
						pinned := m.Pinned.Get()
						col := textTertiaryColor()
						bg := s.Color{}
						if pinned {
							col = s.Palette.Accent
							bg = s.LightDark(s.RGBA(0, 0, 0, 0.065), s.RGBA(255, 255, 255, 0.09))
						}
						ui.Box().Label(trFn(sh, "quickchat.pin_a11y")).Style(
							s.Size(24),
							s.Radius(6),
							s.Background(bg),
							s.Hover(s.Background(quickChatChipBg())),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Cursor(s.CursorPointer),
						).OnClick(func() {
							m.Pinned.Set(!m.Pinned.Peek())
						}).Children(func() {
							renderIcon(sh, "pin", svgPin, 12, col)
						})
					})

					ui.Box().Label(trFn(sh, "quickchat.open_main")).Style(
						s.Size(24),
						s.Radius(6),
						s.Hover(s.Background(quickChatChipBg())),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Cursor(s.CursorPointer),
					).OnClick(func() {
						m.OpenInMainWindow()
					}).Children(func() {
						renderIcon(sh, "arrow.up.right.square", svgExternalLink, 13, textTertiaryColor())
					})

					ui.Box().Style(
						s.Height(22),
						s.Padding(0, 7),
						s.Radius(6),
						s.Background(quickChatChipBg()),
						s.Align(s.Center),
						s.Justify(s.Center),
					).Children(func() {
						ui.Text("Esc").Style(
							s.FontSize(11),
							s.FontWeight(s.Medium),
							s.TextColor(textTertiaryColor()),
						)
					})
				})
			})

			// Optional Bot Switcher Dropdown (pinned & default first)
			ui.Show(m.BotMenuOpen, func() {
				ui.Dynamic(func() {
					_ = activeUILang(sh)
					bots := quickChatSortedBots(sh.App.Bots.Get())
						curID := m.BotID.Get()
						dropCtx := ui.Current()
						ui.Box().Style(
							s.Width(s.Fill),
							s.Padding(0, 14, 8, 14),
							s.Dynamic(func() s.Attr {
								if dropCtx != nil && dropCtx.Preferences().ReduceMotion {
									return s.Of(
										ui.Animate(&ui.Transition{
											Opacity:      true,
											Animation:    ui.Animation{Duration: 140 * time.Millisecond, Ease: easePop},
											ExitDuration: 110 * time.Millisecond,
											ExitEase:     easeGlide,
										}),
										s.Enter(s.Opacity(0)),
										s.Exit(s.Opacity(0)),
									)
								}
								return s.Of(
									ui.Animate(&ui.Transition{
										Opacity:      true,
										Pose:         true,
										Animation:    ui.Animation{Duration: 140 * time.Millisecond, Ease: easePop},
										ExitDuration: 110 * time.Millisecond,
										ExitEase:     easeGlide,
									}),
									s.Enter(s.Opacity(0), s.Y(-4)),
									s.Exit(s.Opacity(0), s.Y(-4)),
								)
							}),
						).Children(func() {
							ui.Box().Style(
								s.Width(s.Fill),
								s.MaxHeight(172),
								s.Radius(12),
								s.Background(quickChatPreviewBg()),
								s.BorderWidth(0.5),
								s.BorderColor(elevatedBorderColor()),
								s.Padding(4),
							).Children(func() {
								ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(162)).Children(func() {
									ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
										for _, b := range bots {
											bot := b
											selected := bot.ID == curID
											rowBg := s.Color{}
											if selected {
												rowBg = quickChatChipBg()
											}
											ui.Box().Label(trf(sh, "quickchat.select_bot_a11y", bot.Name)).Style(
												s.Width(s.Fill),
												s.Height(32),
												s.Padding(0, 8),
												s.Radius(8),
												s.Background(rowBg),
												s.Hover(s.Background(quickChatChipHoverBg())),
												s.Align(s.Center),
												s.Cursor(s.CursorPointer),
											).OnClick(func() {
												m.SelectBot(bot.ID)
											}).Children(func() {
												ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
													ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1), s.MinWidth(0)).Children(func() {
														renderBotAvatarView(BotAvatarProps{
															BotID:    bot.ID,
															IconID:   bot.AvatarIcon,
															ColorID:  bot.AvatarColor,
															BoxSize:  20,
															IconSize: 11,
															Scene:    AvatarSceneQuickChat,
														})
														ui.Text(bot.Name).Style(
															s.FontSize(13),
															s.FontWeight(s.Medium),
															s.TextColor(s.Palette.Text),
															s.MaxLines(1),
														)
														if bot.IsDefault {
															ui.Text(tr(sh, "common.default")).Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
														}
													})
													if selected {
														ui.Icon(svgCheck).Style(s.Size(13), s.TextColor(s.Palette.Accent))
													}
												})
											})
										}
									})
								})
							})
						})
					})
				})

				// --- Context Chips Bar (shown when any chip is attached) ---
				ui.Show(hasAnyChipMemo, func() {
					ui.Dynamic(func() {
						_ = activeUILang(sh)
						fc := m.FrontCtx.Get()
						appOK := fc.HasAppChip() && !m.AppChipDismissed.Get()
						selOK := fc.HasSelectedTextChip() && !m.SelectedChipDismissed.Get()
						shotBytes := m.ScreenshotJPEG.Get()
						shotOK := len(shotBytes) > 0 && !m.ScreenshotDismissed.Get()

						ui.Row().Style(
							s.Width(s.Fill),
							s.MinHeight(30),
							s.Padding(0, 14, 4, 14),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(8),
						).Children(func() {
							ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Wrap(true), s.Align(s.Center), s.Gap(6)).Children(func() {
								if appOK {
									renderQuickChatChip(sh, formatQuickChatAppChip(fc), nil, func() {
										m.HoverPreviewOpen.Set(!m.HoverPreviewOpen.Peek())
										m.BotMenuOpen.Set(false)
										m.SyncWindowSize()
									}, func() {
										m.DismissAppChip()
									})
								}
								if selOK {
									renderQuickChatChip(sh, formatQuickChatSelectedChip(fc), nil, func() {
										m.HoverPreviewOpen.Set(!m.HoverPreviewOpen.Peek())
										m.BotMenuOpen.Set(false)
										m.SyncWindowSize()
									}, func() {
										m.DismissSelectedChip()
									})
								}
								if shotOK {
									thumb := m.screenshotThumbnail(shotBytes)
									renderQuickChatChip(sh, tr(sh, "quickchat.current_screen"), thumb, func() {
										m.HoverPreviewOpen.Set(!m.HoverPreviewOpen.Peek())
										m.BotMenuOpen.Set(false)
										m.SyncWindowSize()
									}, func() {
										m.DismissScreenshotChip()
									})
								}
							})

							if !shotOK {
								renderQuickChatAttachScreenBtn(sh, m)
							}
						})
					})
				})

				// --- Chip Hover / Click Preview Card (with macOS Accessibility light link when ungranted) ---
				ui.Show(func() bool { return m.HoverPreviewOpen.Get() && hasAnyChipMemo.Get() }, func() {
					ui.Dynamic(func() {
						_ = activeUILang(sh)
						fc := m.FrontCtx.Get()
						appOK := fc.HasAppChip() && !m.AppChipDismissed.Get()
						selOK := fc.HasSelectedTextChip() && !m.SelectedChipDismissed.Get()
						shotOK := len(m.ScreenshotJPEG.Get()) > 0 && !m.ScreenshotDismissed.Get()
						previewCtx := ui.Current()

						ui.Box().Style(
							s.Width(s.Fill),
							s.Padding(2, 14, 6, 14),
							s.Dynamic(func() s.Attr {
								if previewCtx != nil && previewCtx.Preferences().ReduceMotion {
									return s.Of(
										ui.Animate(&ui.Transition{
											Opacity:      true,
											Animation:    ui.Animation{Duration: 140 * time.Millisecond, Ease: easePop},
											ExitDuration: 110 * time.Millisecond,
											ExitEase:     easeGlide,
										}),
										s.Enter(s.Opacity(0)),
										s.Exit(s.Opacity(0)),
									)
								}
								return s.Of(
									ui.Animate(&ui.Transition{
										Opacity:      true,
										Pose:         true,
										Animation:    ui.Animation{Duration: 140 * time.Millisecond, Ease: easePop},
										ExitDuration: 110 * time.Millisecond,
										ExitEase:     easeGlide,
									}),
									s.Enter(s.Opacity(0), s.Y(-4)),
									s.Exit(s.Opacity(0), s.Y(-4)),
								)
							}),
						).Children(func() {
							ui.Column().Label(tr(sh, "quickchat.preview_card_a11y")).Style(
								s.Width(s.Fill),
								s.MaxWidth(320),
								s.Padding(10, 12),
								s.Radius(10),
								s.Background(quickChatPreviewBg()),
								s.BorderWidth(0.5),
								s.BorderColor(elevatedBorderColor()),
								s.Gap(4),
							).Children(func() {
								if appOK {
									ui.Text(trf(sh, "quickchat.preview_app", fc.AppName)).Style(
										s.FontSize(12),
										s.FontWeight(s.Medium),
										s.TextColor(s.Palette.Text),
										s.MaxLines(1),
									)
									if fc.WindowTitle != "" {
										ui.Text(trf(sh, "quickchat.preview_title", fc.WindowTitle)).Style(
											s.FontSize(11.5),
											s.TextColor(s.Palette.TextMuted),
											s.MaxLines(2),
										)
									}
									if fc.BrowserURL != "" {
										ui.Text(trf(sh, "quickchat.preview_url", fc.BrowserURL)).Style(
											s.FontSize(11),
											s.TextColor(textTertiaryColor()),
											s.MaxLines(1),
										)
									}
								}
								if selOK {
									ui.Text(trf(sh, "quickchat.preview_sel", truncateQuickChatRunes(fc.SelectedText, 140))).Style(
										s.FontSize(11.5),
										s.TextColor(s.Palette.TextMuted),
										s.LineHeight(1.4),
										s.MaxLines(3),
									)
								}
								if shotOK {
									ui.Text(tr(sh, "quickchat.preview_shot")).Style(
										s.FontSize(11.5),
										s.TextColor(s.Palette.TextMuted),
									)
								}
								if sh.IsMacOS() && appOK && !fc.AccessibilityGranted {
									ui.Box().Label(tr(sh, "quickchat.open_ax_a11y")).Style(
										s.Padding(4, 0, 0, 0),
										s.Cursor(s.CursorPointer),
									).OnClick(func() {
										m.OpenAccessibilitySettingsFromPreview()
									}).Children(func() {
										ui.Text(tr(sh, "quickchat.open_ax_text")).Style(
											s.FontSize(11),
											s.TextColor(s.Palette.Accent),
										)
									})
								}
							})
						})
					})
				})

				// --- Inline Screen Recording Permission Guide (soft orange, never modal crash) ---
				ui.Show(func() bool { return m.PermissionBanner.Get() != "" }, func() {
					ui.Box().Style(s.Width(s.Fill), s.Padding(0, 14, 6, 14)).Children(func() {
						ui.Column().Style(
							s.Width(s.Fill),
							s.Padding(8, 10),
							s.Radius(10),
							s.Background(reauthBadgeBgColor()),
							s.Gap(4),
						).Children(func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
								ui.Text(func() string {
									return localizeQuickChatErrorMessage(activeUILang(sh), m.PermissionBanner.Get())
								}).Style(
									s.FontSize(12),
									s.FontWeight(s.Medium),
									s.TextColor(reauthBadgeTextColor()),
								)
								ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
									textLinkBtn(trFn(sh, "quickchat.open_sys_settings"), s.Palette.Accent, func() {
										m.OpenScreenRecordingSettingsFromBanner()
									})
									renderIconButton(sh, trFn(sh, "quickchat.close_perm_a11y"), trFn(sh, "common.close"), "xmark", svgClose, 10, false, func() {
										m.PermissionBanner.Set("")
										m.SyncWindowSize()
									})
								})
							})
							ui.Text(trFn(sh, "local_tools.screen_restart_hint")).Style(
								s.FontSize(11),
								s.TextColor(textTertiaryColor()),
							)
						})
					})
				})

				// --- Inline Error Banner ---
				ui.Show(func() bool { return m.ErrorMsg.Get() != "" }, func() {
					ui.Box().Style(s.Width(s.Fill), s.Padding(0, 14, 6, 14)).Children(func() {
						flatInlineNotice(s.Palette.Danger, dangerSoftColor(), func() string {
							return localizeQuickChatErrorMessage(activeUILang(sh), m.ErrorMsg.Get())
						})
					})
				})

				// --- Input Row (borderless 1-4 line composer + Attach Screen when no chips + Send/Stop) ---
				ui.Row().Style(
					s.Width(s.Fill),
					s.MinHeight(56),
					s.Padding(6, 14, 10, 14),
					s.Align(s.Center),
					s.Gap(8),
				).Children(func() {
					// Keep TextAreaBase mounted continuously across language & bot switches so input draft/focus survive intact.
					ui.TextAreaBase(m.InputText).
						Lines(1, 4).
						Placeholder(func() string {
							lang := activeUILang(sh)
							bot := activeBotMemo.Get()
							return trfLang(lang, "quickchat.input_placeholder", bot.Name)
						}).
						OnTextKey(func(k ui.TextKey) bool {
							switch k.Key {
							case ui.KeyEnter:
								if (k.Mods & ui.Shift) == 0 {
									m.Send()
									return true
								}
							case ui.KeyBackspace:
								if m.InputText.Peek() == "" && m.HasAnyActiveChip() {
									m.PopLastChip()
									return true
								}
							case ui.KeyEscape:
								m.Dismiss()
								return true
							}
							return false
						}).
						Label(trFn(sh, "quickchat.input_a11y")).
						Style(
							s.Grow(1),
							s.MinWidth(0),
							s.MinHeight(34),
							s.MaxHeight(96),
							s.FontSize(14),
							s.LineHeight(1.45),
							s.TextColor(s.Palette.Text),
							s.Background(s.Color{}),
						)

					// When no chips bar is expanded, show compact "附带当前画面"/"Attach Screen" trigger inline
					ui.Show(func() bool { return !hasAnyChipMemo.Get() }, func() {
						renderQuickChatAttachScreenBtn(sh, m)
					})

					// Circular 30x30 Send / Stop Button (V5.5 unified pure monochrome across all bots)
					ui.Dynamic(func() {
						running := isRunningMemo.Get()
						canSend := canSendMemo.Get()

						if running {
							ui.Box().Label(trFn(sh, "quickchat.stop_a11y")).Style(
								s.Size(30),
								s.Radius(15),
								s.Background(s.Palette.Accent),
								s.Hover(s.Background(s.Palette.AccentHover)),
								s.Pressed(s.Background(s.Palette.AccentPressed)),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.Cursor(s.CursorPointer),
							).OnClick(func() {
								m.StopActiveRun()
							}).Children(func() {
								renderIcon(sh, "stop.fill", svgStopSquare, 10.5, s.Palette.AccentText)
							})
							return
						}

						bg := idleSendBgColor()
						iconCol := idleSendIconColor()
						hoverAttr := s.Of()
						if canSend {
							bg = s.Palette.Accent
							iconCol = s.Palette.AccentText
							hoverAttr = s.Of(
								s.Hover(s.Background(s.Palette.AccentHover)),
								s.Pressed(s.Background(s.Palette.AccentPressed)),
							)
						}
						ui.Box().Label(trFn(sh, "quickchat.send_a11y")).Style(
							s.Size(30),
							s.Radius(15),
							s.Background(bg),
							hoverAttr,
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Cursor(s.CursorPointer),
						).OnClick(func() {
							if canSend {
								m.Send()
							}
						}).Children(func() {
							renderIcon(sh, "arrow.up", svgArrowUp, 13.5, iconCol)
						})
					})
				})

				// --- Tier 3 Reply Area (expanded ONCE on send; internal scroll; 0 SetSize on stream deltas) ---
				ui.Show(m.Expanded, func() {
					renderQuickChatReplySection(sh, m, activeBotMemo)
				})
		})
	})
}

func renderQuickChatChip(sh *ShellUI, label string, thumb *ui.Bitmap, onPreview func(), onDismiss func()) {
	ui.Row().Style(
		s.Height(24),
		s.Padding(0, 6, 0, 8),
		s.Radius(12),
		s.Background(quickChatChipBg()),
		s.Hover(s.Background(quickChatChipHoverBg())),
		s.Align(s.Center),
		s.Gap(5),
	).Children(func() {
		ui.Box().Label(trf(sh, "quickchat.view_ctx_a11y", label)).Style(
			s.Align(s.Center),
			s.Cursor(s.CursorPointer),
		).OnClick(func() {
			if onPreview != nil {
				onPreview()
			}
		}).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(5)).Children(func() {
				if thumb != nil {
					ui.Image(thumb).Fit(ui.Cover).Style(s.Size(18), s.Radius(4))
				}
				ui.Text(label).Style(
					s.FontSize(12),
					s.TextColor(s.Palette.Text),
					s.MaxLines(1),
				)
			})
		})

		ui.Box().Label(trf(sh, "quickchat.remove_ctx_a11y", label)).Style(
			s.Size(16),
			s.Radius(8),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Cursor(s.CursorPointer),
		).OnClick(func() {
			if onDismiss != nil {
				onDismiss()
			}
		}).Children(func() {
			renderIcon(sh, "xmark", svgClose, 9.5, textTertiaryColor())
		})
	})
}

func renderQuickChatAttachScreenBtn(sh *ShellUI, m *QuickChatManager) {
	ui.Box().Label(trFn(sh, "quickchat.attach_screen")).Style(
		s.Height(24),
		s.Padding(0, 8),
		s.Radius(12),
		s.Background(quickChatChipBg()),
		s.Hover(s.Background(quickChatChipHoverBg())),
		s.Align(s.Center),
		s.Cursor(s.CursorPointer),
	).OnClick(func() {
		m.AttachCurrentScreen()
	}).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
			renderIcon(sh, "photo", svgImageFile, 11.5, s.Palette.TextMuted)
			ui.Text(trFn(sh, "quickchat.attach_screen")).Style(
				s.FontSize(11.5),
				s.TextColor(s.Palette.TextMuted),
			)
		})
	})
}

func renderQuickChatReplySection(sh *ShellUI, m *QuickChatManager, activeBotMemo *ui.Memo[protocol.BotDTO]) {
	turnMessagesMemo := ui.NewMemoFunc(func() []protocol.MessageDTO {
		botID := m.BotID.Get()
		if botID == "" {
			return nil
		}
		userID := m.LastUserMsgID.Get()
		runID := m.LastRunID.Get()
		asstID := m.LastAssistantMsgID.Get()
		if userID == "" && runID == "" && asstID == "" {
			return nil
		}
		bs := sh.App.BotState(botID)
		if bs == nil {
			return nil
		}
		return model.QuickChatTurnMessages(bs.Messages.Get(), userID, runID, asstID)
	}, func(a, b []protocol.MessageDTO) bool {
		return reflect.DeepEqual(a, b)
	})

	turnBubblesMemo := ui.NewMemoFunc(func() []protocol.MessageDTO {
		all := turnMessagesMemo.Get()
		if len(all) == 0 {
			return nil
		}
		out := make([]protocol.MessageDTO, 0, len(all))
		for _, msg := range all {
			if model.IsEmptyLazyCarrier(msg) {
				continue
			}
			if !model.HasVisibleBodyText(msg.Content) {
				continue
			}
			out = append(out, msg)
		}
		return out
	}, func(a, b []protocol.MessageDTO) bool {
		return reflect.DeepEqual(a, b)
	})

	approvalsMemo := ui.NewMemoFunc(func() []protocol.ToolApprovalDTO {
		all := turnMessagesMemo.Get()
		if len(all) == 0 {
			return nil
		}
		var out []protocol.ToolApprovalDTO
		seen := make(map[string]bool)
		for _, msg := range all {
			for _, a := range msg.Approvals {
				if a.ID != "" && !seen[a.ID] {
					seen[a.ID] = true
					out = append(out, a)
				}
			}
		}
		return out
	}, func(a, b []protocol.ToolApprovalDTO) bool {
		return reflect.DeepEqual(a, b)
	})

	questionsMemo := ui.NewMemoFunc(func() []protocol.ToolQuestionDTO {
		all := turnMessagesMemo.Get()
		if len(all) == 0 {
			return nil
		}
		var out []protocol.ToolQuestionDTO
		seen := make(map[string]bool)
		for _, msg := range all {
			for _, q := range msg.Questions {
				if q.ID != "" && !seen[q.ID] {
					seen[q.ID] = true
					out = append(out, q)
				}
			}
		}
		return out
	}, func(a, b []protocol.ToolQuestionDTO) bool {
		return reflect.DeepEqual(a, b)
	})

	highlightedApprovalSig := ui.NewSignal("")

	var mdOpts *markdown.Options
	mdOpts = &markdown.Options{
		Theme:              assistantMarkdownTheme,
		PreserveLineBreaks: true,
		Block: func(d *parser.Document, i int) bool {
			return renderMarkdownTableOverlayBlock(sh, d, i, mdOpts)
		},
		OnLink: func(dest string) bool {
			if err := model.ValidateExternalCitationURL(dest); err != nil {
				return true
			}
			opener := defaultOpenExternalURL
			if sh != nil && sh.OpenExternalURL != nil {
				opener = sh.OpenExternalURL
			}
			_ = opener(dest)
			return true
		},
	}

	ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
		// Hairline divider separating composer and reply area
		ui.Box().Style(
			s.Width(s.Fill),
			s.Height(0),
			s.BorderWidth(0.5, 0, 0, 0),
			s.BorderColor(elevatedBorderColor()),
		)

		// Middle scrollable reply content (0 SetSize calls during multi-bubble arrival)
		ui.ScrollView().Label(trFn(sh, "quickchat.reply_area_a11y")).Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
		).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(12, 16), s.Gap(8)).Children(func() {
				// Compact user question summary
				ui.Show(func() bool { return m.LastQuestionText.Get() != "" }, func() {
					ui.Text(m.LastQuestionText).Style(
						s.FontSize(12.5),
						s.TextColor(s.Palette.TextMuted),
						s.LineHeight(1.4),
						s.MaxLines(2),
					)
				})

				// V2.11 Multi-Bubble Compact Light-Bubble Column (Radius 14, Padding 10/14, Gap 8, zero side avatar/hover icons)
				ui.Dynamic(func() {
					_ = activeUILang(sh)
					_ = sh.App.ActiveRunVersion.Get()
					bot := activeBotMemo.Get()
					bubbles := turnBubblesMemo.Get()
					allTurnMsgs := turnMessagesMemo.Get()
					userID := m.LastUserMsgID.Get()
					runID := m.LastRunID.Get()

					var liveRun *model.ActiveRunStream
					if r := sh.App.ActiveRunForBot(bot.ID); r != nil && (runID == "" || r.RunID == runID) {
						liveRun = r
					}

					// 1. Render all visible assistant bubbles in order with unified compact light-bubble styling.
					if len(bubbles) > 0 {
						ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
							for _, bMsg := range bubbles {
								msg := bMsg
								ui.Column().
									Label(tr(sh, "quickchat.asst_bubble_a11y")).
									Style(
										s.Width(s.Fill),
										s.Background(assistantBubbleColor()),
										s.Radius(14),
										s.Padding(10, 14),
										s.Gap(4),
									).
									Children(func() {
										markdown.View(msg.Content, mdOpts)
										if msg.Status == protocol.MessageStatusStopped {
											ui.Text(tr(sh, "chat.stopped")).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()))
										} else if msg.Status == protocol.MessageStatusFailed {
											ui.Text(tr(sh, "chat.gen_failed")).Style(s.FontSize(11.5), s.TextColor(s.Palette.Danger))
										}
									})
							}
						})
					} else if liveRun != nil && (liveRun.HasVisibleBody() || strings.TrimSpace(liveRun.GetText()) != "") {
						// Legacy single-message delta fallback wrapped in identical compact light bubble.
						ui.Column().
							Label(tr(sh, "quickchat.asst_bubble_a11y")).
							Style(
								s.Width(s.Fill),
								s.Background(assistantBubbleColor()),
								s.Radius(14),
								s.Padding(10, 14),
								s.Gap(4),
							).
							Children(func() {
								markdown.Stream(liveRun.Text, liveRun.Done, mdOpts)
							})
					}

					// 2. Trailing Run-level Shimmer (8px below last bubble or alone before first bubble).
					// Strictly reads liveRun.StatusText (localized default thinking or <fairy_status>); NEVER falls back to ToolStatus.
					if liveRun != nil {
						statusFn := func() string {
							if liveRun.StatusText != nil {
								raw := strings.TrimSpace(liveRun.StatusText.Get())
								if raw == "" {
									return ""
								}
								return localizeThinkingStatus(sh, raw)
							}
							return ""
						}
						ui.Show(func() bool { return statusFn() != "" }, func() {
							renderBotShimmerStatusRowDynamic(sh, bot, statusFn, m.WindowFocused)
						})
					} else if len(bubbles) == 0 {
						// Check terminal error/stopped states or optimistic pre-stream wait
						hasFailed := false
						hasStopped := false
						for _, tm := range allTurnMsgs {
							if tm.Status == protocol.MessageStatusFailed {
								hasFailed = true
							} else if tm.Status == protocol.MessageStatusStopped {
								hasStopped = true
							}
						}
						if hasFailed {
							ui.Text(tr(sh, "quickchat.gen_failed_retry")).Style(
								s.FontSize(13),
								s.TextColor(s.Palette.Danger),
							)
						} else if hasStopped {
							ui.Text(tr(sh, "chat.stopped")).Style(
								s.FontSize(12.5),
								s.TextColor(textTertiaryColor()),
							)
						} else if len(approvalsMemo.Get()) == 0 && len(questionsMemo.Get()) == 0 {
							renderBotShimmerStatusRow(sh, bot, tr(sh, "chat.thinking"), m.WindowFocused)
						}
					}

					// 3. Single group-level TurnFailure notice if a multi-bubble turn stopped/failed mid-way
					if userID != "" && sh.App.TurnFailures != nil {
						if tf, hasTF := sh.App.TurnFailures.Get()[userID]; hasTF {
							msgTxt := localizeQuickChatErrorMessage(activeUILang(sh), tf.Message)
							if msgTxt == "" {
								if tf.Kind == model.TurnFailureStopped {
									msgTxt = tr(sh, "quickchat.turn_stopped")
								} else {
									msgTxt = tr(sh, "quickchat.turn_interrupted")
								}
							}
							if tf.Kind == model.TurnFailureStopped {
								flatInlineNotice(s.Palette.TextMuted, insetGroupBgColor(), msgTxt)
							} else {
								flatInlineNotice(s.Palette.Danger, dangerSoftColor(), msgTxt)
							}
						}
					}
				})

				// Inline approval & clarification cards + "转主窗口处理" escape hatch
				ui.Dynamic(func() {
					_ = activeUILang(sh)
					bot := activeBotMemo.Get()
					hasA := len(approvalsMemo.Get()) > 0
					hasQ := len(questionsMemo.Get()) > 0
					if !hasA && !hasQ {
						return
					}
					ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
						if hasQ {
							renderToolQuestionsList(sh, bot, questionsMemo)
						}
						if hasA {
							renderToolApprovalsList(sh, approvalsMemo, highlightedApprovalSig)
						}
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
							ui.ButtonBase().
								Label(tr(sh, "quickchat.handle_in_main")).
								Style(
									s.Height(26),
									s.Padding(0, 8),
									s.Radius(6),
									s.Align(s.Center),
									s.Gap(4),
									s.Hover(s.Background(hoverSurfaceColor())),
									pressScaleAttr(),
									ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
								).
								OnClick(func() {
									m.OpenInMainWindow()
								}).
								Children(func() {
									ui.Text(tr(sh, "quickchat.handle_in_main")).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
									renderIcon(sh, "arrow.up.right.square", svgExternalLink, 12, s.Palette.Accent)
								})
						})
					})
				})
			})
		})

		// Fixed 38px Native Bottom Action Bar (复制回答 / 继续追问 / 在主窗口打开)
		hairlineDivider()
		ui.Row().Style(
			s.Width(s.Fill),
			s.Height(38),
			s.Padding(0, 12),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
				ui.Dynamic(func() {
					_ = activeUILang(sh)
					copied := m.CopiedFeedback.Get()
					label := tr(sh, "quickchat.copy_reply")
					col := s.Palette.TextMuted
					icon := svgCopy
					if copied {
						label = tr(sh, "common.copied")
						col = emeraldBadgeTextColor()
						icon = svgCheck
					}
					ui.ButtonBase().
						Label(label).
						Style(
							s.Height(26),
							s.Padding(0, 8),
							s.Radius(6),
							s.Align(s.Center),
							s.Gap(5),
							s.Hover(s.Background(hoverSurfaceColor())),
							pressScaleAttr(),
							ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
						).
						OnClick(func() {
							m.CopyLastReply()
						}).
						Children(func() {
							renderIcon(sh, "doc.on.doc", icon, 12.5, col)
							ui.Text(label).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(col))
						})
				})
				ui.ButtonBase().
					Label(trFn(sh, "quickchat.follow_up")).
					Style(
						s.Height(26),
						s.Padding(0, 8),
						s.Radius(6),
						s.Align(s.Center),
						s.Gap(5),
						s.Hover(s.Background(hoverSurfaceColor())),
						pressScaleAttr(),
						ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
					).
					OnClick(func() {
						m.FocusFollowUp()
					}).
					Children(func() {
						renderIcon(sh, "arrowshape.turn.up.left", svgReply, 12.5, s.Palette.TextMuted)
						ui.Text(trFn(sh, "quickchat.follow_up")).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
					})
			})
			ui.ButtonBase().
				Label(trFn(sh, "quickchat.open_main")).
				Style(
					s.Height(26),
					s.Padding(0, 8),
					s.Radius(6),
					s.Align(s.Center),
					s.Gap(5),
					s.Hover(s.Background(hoverSurfaceColor())),
					pressScaleAttr(),
					ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
				).
				OnClick(func() {
					m.OpenInMainWindow()
				}).
				Children(func() {
					ui.Text(trFn(sh, "quickchat.open_main")).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
					renderIcon(sh, "arrow.up.right.square", svgExternalLink, 12.5, s.Palette.TextMuted)
				})
		})
	})
}
