package main

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"

	"github.com/egoist/mygo"
)

// MainWindowHandle abstracts the native main window operations so close-to-hide,
// Dock reopen, global hotkey toggle, and explicit quit lifecycle can be unit-tested headlessly.
type MainWindowHandle interface {
	Show()
	Hide()
	Focus()
	IsVisible() bool
	IsFocused() bool
}

type mygoMainWindowHandle struct {
	w *mygo.Window
}

func (h *mygoMainWindowHandle) Show()           { h.w.Show() }
func (h *mygoMainWindowHandle) Hide()           { h.w.Hide() }
func (h *mygoMainWindowHandle) Focus()          { h.w.Focus() }
func (h *mygoMainWindowHandle) IsVisible() bool { return h.w.IsVisible() }
func (h *mygoMainWindowHandle) IsFocused() bool { return h.w.IsFocused() }

// DesktopShell bridges MyGo OS-level features (tray, native notifications, global hotkey,
// and main-window close-to-hide residency) with ShellUI.
type DesktopShell struct {
	mu              sync.Mutex
	win             MainWindowHandle
	tray            *mygo.Tray
	sh              *ShellUI
	currentShortcut string
	notifIDToBotID  map[string]string
	explicitQuit    bool
	platformOS      string
	trayAvailable   bool
	onShowApp       func()
	onQuitApp       func()
}

func NewDesktopShell(sh *ShellUI) *DesktopShell {
	return &DesktopShell{
		sh:             sh,
		notifIDToBotID: make(map[string]string),
		platformOS:     runtime.GOOS,
		onShowApp: func() {
			mygo.App.Show()
			mygo.App.Focus()
		},
		onQuitApp: func() {
			mygo.App.Quit()
		},
	}
}

// SetPlatformOS overrides the OS identifier for headless cross-platform lifecycle testing.
func (d *DesktopShell) SetPlatformOS(goos string) {
	d.mu.Lock()
	d.platformOS = goos
	d.mu.Unlock()
}

// SetTrayAvailable records whether a system tray icon is available on the host OS.
func (d *DesktopShell) SetTrayAvailable(available bool) {
	d.mu.Lock()
	d.trayAvailable = available
	d.mu.Unlock()
}

// IsTrayAvailable reports whether a system tray icon is currently active.
func (d *DesktopShell) IsTrayAvailable() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.trayAvailable
}

// ShouldQuitOnWindowAllClosed returns true when closing all windows cannot be recovered via
// macOS Dock or an active system tray (e.g. non-macOS host where tray creation failed).
func (d *DesktopShell) ShouldQuitOnWindowAllClosed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.platformOS != "darwin" && !d.trayAvailable
}

// AttachMainWindowHandle attaches a testable main window handle without OS callbacks.
func (d *DesktopShell) AttachMainWindowHandle(h MainWindowHandle) {
	d.mu.Lock()
	d.win = h
	d.mu.Unlock()
}

// AttachWindow attaches the live MyGo main window and intercepts non-quit close events
// so closing the main window hides it to Dock / system tray instead of exiting the process.
func (d *DesktopShell) AttachWindow(w *mygo.Window) {
	if w == nil {
		return
	}
	d.AttachMainWindowHandle(&mygoMainWindowHandle{w: w})
	w.OnClose(func(e *mygo.CloseEvent) {
		if d.HandleMainWindowClose(e.Quitting) {
			e.PreventDefault()
		}
	})
}

// HandleMainWindowClose implements the PRD v1.8 / V4.7 main-window close policy:
//   - Normal window close (red traffic light / Win close button / Cmd+W): intercepts close,
//     hides the main window, keeps SSE & process alive in background, and returns intercepted=true,
//     EXCEPT on non-macOS hosts where the system tray is unavailable (preventing an unrecoverable zombie process).
//   - Explicit app quit (Cmd+Q / menu Quit / tray "退出 Fairy" / OS session end): returns intercepted=false
//     so the window closes cleanly and triggers graceful shutdown.
func (d *DesktopShell) HandleMainWindowClose(quitting bool) (intercepted bool) {
	d.mu.Lock()
	allowClose := quitting || d.explicitQuit || (d.platformOS != "darwin" && !d.trayAvailable)
	w := d.win
	d.mu.Unlock()
	if allowClose {
		return false
	}
	if w != nil {
		w.Hide()
	}
	return true
}

// MarkExplicitQuit records whether the application is in an explicit quit sequence
// (wired to mygo.App.OnBeforeQuit / OnQuitCanceled).
func (d *DesktopShell) MarkExplicitQuit(quitting bool) {
	d.mu.Lock()
	d.explicitQuit = quitting
	d.mu.Unlock()
}

// IsExplicitQuit reports whether an explicit quit has been requested.
func (d *DesktopShell) IsExplicitQuit() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.explicitQuit
}

// RequestQuit initiates an explicit quit (used by tray "退出 Fairy").
func (d *DesktopShell) RequestQuit() {
	d.mu.Lock()
	d.explicitQuit = true
	quitFn := d.onQuitApp
	d.mu.Unlock()
	if quitFn != nil {
		quitFn()
	}
}

// IsMainWindowVisible reports whether the main window is currently visible.
func (d *DesktopShell) IsMainWindowVisible() bool {
	d.mu.Lock()
	w := d.win
	d.mu.Unlock()
	return w != nil && w.IsVisible()
}

// HandleDockReopen restores and focuses the main window when the user clicks the macOS Dock
// icon (App.OnActivate) while no visible windows exist or the main window is hidden.
func (d *DesktopShell) HandleDockReopen(hasVisibleWindows bool) {
	if !hasVisibleWindows || !d.IsMainWindowVisible() {
		d.ShowAndFocus()
	}
}

func (d *DesktopShell) ShowAndFocus() {
	d.mu.Lock()
	w := d.win
	showApp := d.onShowApp
	d.mu.Unlock()
	if w != nil {
		w.Show()
		w.Focus()
	}
	if showApp != nil {
		showApp()
	}
}

func (d *DesktopShell) ToggleWindow() {
	d.mu.Lock()
	w := d.win
	d.mu.Unlock()
	if w == nil {
		return
	}
	if w.IsVisible() && w.IsFocused() {
		w.Hide()
		return
	}
	d.ShowAndFocus()
}

func (d *DesktopShell) InitTrayAndNotifications() {
	menu := mygo.NewMenu([]*mygo.MenuItem{
		{Label: "显示 Fairy 主窗口", Click: func(_ *mygo.MenuItem, _ *mygo.Window) { d.ShowAndFocus() }},
		updaterMenuItem(),
		mygo.Separator(),
		{Label: "退出 Fairy", Click: func(_ *mygo.MenuItem, _ *mygo.Window) { d.RequestQuit() }},
	})
	tray, err := mygo.NewTray(mygo.TrayOptions{
		ID:      "fairy-tray",
		Title:   "Fairy",
		Icon:    trayIconPNG(),
		ToolTip: "Fairy — 云端多 Bot 个人 AI 助手",
		Menu:    menu,
	})
	d.mu.Lock()
	if err == nil {
		d.tray = tray
		d.trayAvailable = true
	} else {
		d.tray = nil
		d.trayAvailable = false
	}
	d.mu.Unlock()
	if err == nil {
		tray.OnClick(func() {
			d.ShowAndFocus()
		})
	}

	mygo.App.OnNotificationClick(func(id string) {
		d.ShowAndFocus()
		d.mu.Lock()
		botID := d.notifIDToBotID[id]
		d.mu.Unlock()
		if botID == "" && strings.HasPrefix(id, "fairy-bot-") {
			botID = strings.TrimPrefix(id, "fairy-bot-")
		}
		if botID != "" && d.sh != nil {
			d.sh.ActiveRoute.Set(RouteChat)
			go func() { _ = d.sh.App.SelectBot(context.Background(), botID) }()
		}
	})
}

func (d *DesktopShell) UpdateUnreadBadge(total int64) {
	mygo.App.SetBadgeCount(int(total))
	d.mu.Lock()
	tray := d.tray
	d.mu.Unlock()
	if tray != nil {
		if total > 0 {
			tray.SetTitle(fmt.Sprintf("Fairy (%d)", total))
		} else {
			tray.SetTitle("Fairy")
		}
	}
}

func (d *DesktopShell) NotifyRunFinishedIfUnfocused(botID, botName, preview string) {
	d.mu.Lock()
	w := d.win
	d.mu.Unlock()
	if w != nil && w.IsFocused() && mygo.App.IsActive() {
		return
	}
	notifID := "fairy-bot-" + botID
	d.mu.Lock()
	d.notifIDToBotID[notifID] = botID
	d.mu.Unlock()

	body := truncateText(preview, 100)
	if body == "" {
		body = "回复已完成，点击查看"
	}
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:    notifID,
		Title: botName,
		Body:  body,
		Group: "fairy-chat",
	})
	n.Show()
}

func (d *DesktopShell) RegisterGlobalShortcut(acc string) error {
	acc = strings.TrimSpace(acc)
	if acc == "" {
		acc = "CommandOrControl+Shift+F"
	}
	d.mu.Lock()
	prev := d.currentShortcut
	d.mu.Unlock()
	if prev != "" && prev != acc {
		mygo.GlobalShortcut.Unregister(prev)
	}
	if err := mygo.GlobalShortcut.Register(acc, func() {
		d.ToggleWindow()
	}); err != nil {
		return err
	}
	d.mu.Lock()
	d.currentShortcut = acc
	d.mu.Unlock()
	return nil
}
