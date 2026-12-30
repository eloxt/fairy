package main

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/protocol"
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
	mu sync.Mutex
	// shortcutOpMu serializes OS global hotkey register/unregister and recording-safe
	// app-menu swaps. Callers should invoke SetShortcutsPaused from the UI/main thread
	// (matching mygo.App.SetMenu and OS hotkey APIs); the mutex also guards concurrent
	// registrations and guarantees idempotent, leak-free state transitions.
	shortcutOpMu            sync.Mutex
	win                     MainWindowHandle
	tray                    *mygo.Tray
	trayMenu                *mygo.Menu
	trayShowMainItem        *mygo.MenuItem
	trayUnreadCount         int64
	sh                      *ShellUI
	currentShortcut         string
	quickChatShortcut       string
	shortcutsPaused         bool
	mainHotkeyActive        bool
	quickChatHotkeyActive   bool
	appMenuInstalled        bool
	appMenuSwappedForRecord bool
	explicitQuit            bool
	platformOS              string
	trayAvailable           bool
	onShowApp               func()
	onQuitApp               func()
	notificationsSupported  func() bool
	sendNativeNotification  func(opts mygo.NotificationOptions) error
	appIsActive             func() bool
	nowFn                   func() time.Time
	registerShortcutFn      func(acc string, cb func()) error
	unregisterShortcutFn    func(acc string)
	setAppMenuFn            func(m *mygo.Menu)
	normalAppMenuBuilder    func() *mygo.Menu
	recordingAppMenuBuilder func() *mygo.Menu
}

func NewDesktopShell(sh *ShellUI) *DesktopShell {
	d := &DesktopShell{
		sh:         sh,
		platformOS: runtime.GOOS,
		onShowApp: func() {
			mygo.App.Show()
			mygo.App.Focus()
		},
		onQuitApp: func() {
			mygo.App.Quit()
		},
		notificationsSupported: mygo.NotificationsSupported,
		sendNativeNotification: func(opts mygo.NotificationOptions) error {
			return mygo.NewNotification(opts).Show()
		},
		appIsActive:          mygo.App.IsActive,
		nowFn:                time.Now,
		registerShortcutFn:   mygo.GlobalShortcut.Register,
		unregisterShortcutFn: mygo.GlobalShortcut.Unregister,
		setAppMenuFn:         mygo.App.SetMenu,
	}
	if sh != nil && sh.QuickChat != nil {
		sh.QuickChat.SetNavigationHooks(
			func() { d.ShowAndFocus() },
			func(botID string) { d.OpenBotInMainWindow(botID) },
		)
	}
	if sh != nil {
		SetShortcutPauseHook(sh, d.SetShortcutsPaused)
	}
	return d
}

// SetNowFunc overrides the wall clock used for local quiet-hours evaluation (deterministic tests).
func (d *DesktopShell) SetNowFunc(fn func() time.Time) {
	d.mu.Lock()
	if fn == nil {
		d.nowFn = time.Now
	} else {
		d.nowFn = fn
	}
	d.mu.Unlock()
}

func (d *DesktopShell) isWithinQuietHours() bool {
	if d == nil || d.sh == nil || d.sh.App == nil {
		return false
	}
	d.mu.Lock()
	fn := d.nowFn
	d.mu.Unlock()
	now := time.Now()
	if fn != nil {
		now = fn()
	}
	return d.sh.App.IsWithinQuietHours(now)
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

// AttachWindow attaches the live MyGo main window, wires focus/blur signals (P0-2 & P1-8),
// and intercepts non-quit close events so closing the main window hides it to Dock / system tray
// instead of exiting the process.
func (d *DesktopShell) AttachWindow(w *mygo.Window) {
	if w == nil {
		return
	}
	d.AttachMainWindowHandle(&mygoMainWindowHandle{w: w})
	if d.sh != nil && d.sh.WindowFocused != nil {
		d.sh.WindowFocused.Set(w.IsFocused())
		w.OnFocus(func() {
			if d.sh != nil {
				if d.sh.App != nil {
					d.sh.App.RunOnUI(func() {
						if d.sh.WindowFocused != nil {
							d.sh.WindowFocused.Set(true)
						}
					})
					d.sh.App.KickClientToolsWS()
				} else if d.sh.WindowFocused != nil {
					d.sh.WindowFocused.Set(true)
				}
			}
		})
		w.OnBlur(func() {
			if d.sh != nil {
				if d.sh.App != nil {
					d.sh.App.RunOnUI(func() {
						if d.sh.WindowFocused != nil {
							d.sh.WindowFocused.Set(false)
						}
					})
				} else if d.sh.WindowFocused != nil {
					d.sh.WindowFocused.Set(false)
				}
			}
		})
	}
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
	if d.sh != nil && d.sh.WindowFocused != nil {
		if d.sh.App != nil {
			d.sh.App.RunOnUI(func() {
				if d.sh.WindowFocused != nil {
					d.sh.WindowFocused.Set(false)
				}
			})
		} else {
			d.sh.WindowFocused.Set(false)
		}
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

// formatTrayShowMainLabel builds the first tray menu item label so unread counts
// surface cleanly inside the tray menu without crowding the macOS menu bar with text.
func formatTrayShowMainLabel(total int64) string {
	if total > 0 {
		return tUIf("tray.show_main_unread", total)
	}
	return tUI("tray.show_main")
}

func formatTrayQuickChatLabel(sh *ShellUI, platformOS string) string {
	if sh != nil && sh.App != nil && sh.App.QuickChatShortcut != nil {
		if acc := strings.TrimSpace(sh.App.QuickChatShortcut.Peek()); acc != "" {
			if ks, err := parseShortcutForPlatform(acc, platformOS); err == nil && !ks.IsZero() {
				if disp := strings.TrimSpace(formatKeyShortcutForPlatform(ks, platformOS)); disp != "" {
					return tUIf("tray.quickchat_shortcut", disp)
				}
			}
		}
	}
	return tUI("tray.quickchat")
}

func (d *DesktopShell) buildTrayMenuLocked(unread int64, platformOS string) (*mygo.Menu, *mygo.MenuItem) {
	showMainItem := &mygo.MenuItem{
		Label: formatTrayShowMainLabel(unread),
		Click: func(_ *mygo.MenuItem, _ *mygo.Window) { d.ShowAndFocus() },
	}
	menu := mygo.NewMenu([]*mygo.MenuItem{
		showMainItem,
		{Label: formatTrayQuickChatLabel(d.sh, platformOS), Click: func(_ *mygo.MenuItem, _ *mygo.Window) { d.ToggleQuickChat() }},
		updaterMenuItem(d.sh),
		mygo.Separator(),
		{Label: tUI("tray.quit"), Click: func(_ *mygo.MenuItem, _ *mygo.Window) { d.RequestQuit() }},
	})
	return menu, showMainItem
}

// RebuildTrayMenu rebuilds the system tray menu in the active UI language,
// preserving live unread count and QuickChat shortcut hint.
func (d *DesktopShell) RebuildTrayMenu() *mygo.Menu {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	platformOS := d.platformOS
	if platformOS == "" {
		platformOS = runtime.GOOS
	}
	unread := d.trayUnreadCount
	tray := d.tray
	menu, showMainItem := d.buildTrayMenuLocked(unread, platformOS)
	d.trayMenu = menu
	d.trayShowMainItem = showMainItem
	d.mu.Unlock()
	if tray != nil {
		tray.SetTitle("")
		tray.SetMenu(menu)
	}
	return menu
}

// buildTrayOptionsForOS returns the platform-calibrated MyGo tray options:
//   - macOS: 32x32 pure-black + alpha hollow-eye clover template icon (IconIsTemplate: true), Title always "".
//   - Windows / Linux: 32x32 full-color Obsidian Clover icon (IconIsTemplate: false), Title always "".
func buildTrayOptionsForOS(goos string, menu *mygo.Menu) mygo.TrayOptions {
	if goos == "darwin" {
		return mygo.TrayOptions{
			ID:             "fairy-tray",
			Title:          "",
			Icon:           trayTemplatePNG(),
			IconIsTemplate: true,
			ToolTip:        "Fairy",
			Menu:           menu,
		}
	}
	return mygo.TrayOptions{
		ID:             "fairy-tray",
		Title:          "",
		Icon:           trayColorPNG(),
		IconIsTemplate: false,
		ToolTip:        "Fairy",
		Menu:           menu,
	}
}

func (d *DesktopShell) InitTrayAndNotifications() {
	d.mu.Lock()
	platformOS := d.platformOS
	unread := d.trayUnreadCount
	d.mu.Unlock()
	if platformOS == "" {
		platformOS = runtime.GOOS
	}

	menu, showMainItem := d.buildTrayMenuLocked(unread, platformOS)
	tray, err := mygo.NewTray(buildTrayOptionsForOS(platformOS, menu))
	d.mu.Lock()
	d.trayMenu = menu
	d.trayShowMainItem = showMainItem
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
		d.HandleNotificationClick(id)
	})
}

// HandleNotificationClick parses a stateless V2.3 notification ID and routes focus:
//   - If the target bot is already open in a standalone window, focuses that standalone window directly.
//   - Otherwise shows & focuses the main window, switches to RouteChat, and selects the target bot.
//   - If an approvalID is embedded (fairy:approval:<botID>:<approvalID>), highlights that approval card.
func (d *DesktopShell) HandleNotificationClick(id string) {
	model.RouteNotificationClick(id, model.NotificationRouteActions{
		CanRouteBot: func(botID string) bool {
			return d.sh != nil && d.sh.App != nil && d.sh.App.IsReady() && d.sh.App.HasCachedBot(botID)
		},
		HasStandaloneWindow: func(botID string) bool {
			return d.sh != nil && d.sh.StandaloneWindows != nil && d.sh.StandaloneWindows.HasOpen(botID)
		},
		FocusStandaloneWindow: func(botID string) {
			if d.sh == nil || d.sh.StandaloneWindows == nil {
				return
			}
			if d.sh.App != nil {
				d.sh.App.RunOnUI(func() {
					d.sh.StandaloneWindows.OpenOrFocus(botID)
				})
				return
			}
			d.sh.StandaloneWindows.OpenOrFocus(botID)
		},
		FocusMainWindow: func() {
			if d.sh != nil && d.sh.App != nil {
				d.sh.App.RunOnUI(func() {
					d.ShowAndFocus()
				})
				return
			}
			d.ShowAndFocus()
		},
		NavigateChat: func() {
			if d.sh != nil && d.sh.App != nil {
				d.sh.App.RunOnUI(func() {
					d.sh.ActiveRoute.Set(RouteChat)
				})
			}
		},
		SelectBot: func(botID string) {
			if d.sh != nil && d.sh.App != nil {
				go func(bid string) {
					_ = d.sh.App.SelectBot(context.Background(), bid)
				}(botID)
			}
		},
		HighlightApproval: func(botID, approvalID string) {
			if d.sh != nil && d.sh.App != nil {
				d.sh.App.SetHighlightedApproval(botID, approvalID)
			}
		},
	})
}

func (d *DesktopShell) isBotActivelyFocused(botID string) bool {
	d.mu.Lock()
	w := d.win
	activeFn := d.appIsActive
	d.mu.Unlock()
	if w == nil || !w.IsVisible() || !w.IsFocused() {
		return false
	}
	if activeFn != nil && !activeFn() {
		return false
	}
	if d.sh == nil || d.sh.App == nil {
		return true
	}
	return d.sh.CachedRoute() == RouteChat && d.sh.App.CurrentSelectedBotID() == botID
}

func (d *DesktopShell) deliverNotification(opts mygo.NotificationOptions, toastKind string) bool {
	d.mu.Lock()
	supFn := d.notificationsSupported
	sendFn := d.sendNativeNotification
	d.mu.Unlock()

	supported := supFn != nil && supFn()
	return model.DeliverDesktopNotification(
		supported,
		func() error {
			if sendFn == nil {
				return fmt.Errorf("native notifications unavailable")
			}
			return sendFn(opts)
		},
		func() {
			if d.sh != nil && d.sh.App != nil && d.sh.App.OnToast != nil {
				title := opts.Title
				body := opts.Body
				kind := toastKind
				if kind == "" {
					kind = "info"
				}
				d.sh.App.RunOnUI(func() {
					d.sh.App.OnToast(title, body, kind)
				})
			}
		},
	)
}

func (d *DesktopShell) UpdateUnreadBadge(total int64) {
	if total < 0 {
		total = 0
	}
	mygo.App.SetBadgeCount(int(total))
	d.mu.Lock()
	d.trayUnreadCount = total
	tray := d.tray
	showMainItem := d.trayShowMainItem
	menu := d.trayMenu
	d.mu.Unlock()
	if showMainItem != nil {
		showMainItem.SetLabel(formatTrayShowMainLabel(total))
	}
	if tray != nil {
		// V6.0 AC-13: keep macOS menu bar strictly icon-only (zero "Fairy" text width).
		tray.SetTitle("")
		if menu != nil {
			tray.SetMenu(menu)
		}
	}
}

func (d *DesktopShell) NotifyRunFinishedIfUnfocused(botID, botName, preview string) {
	if d.isBotActivelyFocused(botID) {
		return
	}
	if d.isWithinQuietHours() {
		return
	}
	notifID := model.FormatChatNotificationID(botID)
	if notifID == "" {
		return
	}
	title := strings.TrimSpace(botName)
	if title == "" {
		title = "Fairy"
	}
	cleanPreview := model.SanitizeNotificationSummary(preview, "")
	body := truncateText(cleanPreview, 100)
	if body == "" {
		body = trPeek(d.sh, "notif.reply_done")
	}
	d.deliverNotification(mygo.NotificationOptions{
		ID:    notifID,
		Title: title,
		Body:  body,
		Group: "fairy-chat",
	}, "info")
}

// NotifyScheduleTriggered delivers a stateless V2.3 OS notification for a proactive schedule delivery
// (or an unattended external write confirmation card), degrading gracefully to in-app Toast when
// native notifications are unsupported or denied.
// Respects local quiet hours (V2.5-A) without affecting timeline persistence, unread counters, or badges.
func (d *DesktopShell) NotifyScheduleTriggered(ev protocol.ScheduleTriggeredEventData) {
	if strings.TrimSpace(ev.BotID) == "" {
		return
	}
	if d.isBotActivelyFocused(ev.BotID) {
		return
	}
	if d.isWithinQuietHours() {
		return
	}

	title := strings.TrimSpace(ev.BotName)
	if title == "" {
		title = "Fairy"
	}
	cleanPreview := model.SanitizeNotificationSummary(ev.Preview, "")

	var notifID, group, body, toastKind string
	if ev.ApprovalID != nil && strings.TrimSpace(*ev.ApprovalID) != "" {
		notifID = model.FormatApprovalNotificationID(ev.BotID, strings.TrimSpace(*ev.ApprovalID))
		group = "fairy-approval"
		toastKind = "warning"
		if strings.TrimSpace(ev.ScheduleTitle) != "" {
			title = trfPeek(d.sh, "notif.approval_title_sfx", title)
		}
		body = truncateText(cleanPreview, 100)
		if body == "" {
			body = trPeek(d.sh, "notif.approval_body")
		}
	} else {
		notifID = model.FormatScheduleNotificationID(ev.BotID, ev.ScheduleRunID)
		group = "fairy-schedule"
		toastKind = "info"
		body = truncateText(cleanPreview, 100)
		if body == "" {
			if strings.TrimSpace(ev.ScheduleTitle) != "" {
				body = trfPeek(d.sh, "notif.schedule_delivered", strings.TrimSpace(ev.ScheduleTitle))
			} else {
				body = trPeek(d.sh, "notif.schedule_default")
			}
		}
	}

	d.deliverNotification(mygo.NotificationOptions{
		ID:    notifID,
		Title: title,
		Body:  body,
		Group: group,
	}, toastKind)
}

// SetShortcutHooks overrides OS global shortcut register/unregister (for headless tests).
func (d *DesktopShell) SetShortcutHooks(reg func(acc string, cb func()) error, unreg func(acc string)) {
	d.mu.Lock()
	if reg != nil {
		d.registerShortcutFn = reg
	}
	if unreg != nil {
		d.unregisterShortcutFn = unreg
	}
	d.mu.Unlock()
}

// SetAppMenuBuilders configures the normal native application menu builder and the
// accelerator-free recording-safe menu builder used while a shortcut recorder is active.
func (d *DesktopShell) SetAppMenuBuilders(normalBuilder, recordingBuilder func() *mygo.Menu) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.normalAppMenuBuilder = normalBuilder
	d.recordingAppMenuBuilder = recordingBuilder
	d.mu.Unlock()
}

// SetAppMenuHook overrides mygo.App.SetMenu for headless recording-interception tests.
func (d *DesktopShell) SetAppMenuHook(fn func(m *mygo.Menu)) {
	if d == nil {
		return
	}
	d.mu.Lock()
	if fn == nil {
		d.setAppMenuFn = mygo.App.SetMenu
	} else {
		d.setAppMenuFn = fn
	}
	d.mu.Unlock()
}

// InstallNativeAppMenu installs the native application menu and marks menu swapping
// eligible when shortcut recording enters/exits pause mode. If shortcut recording is
// currently active (appMenuSwappedForRecord == true), it rebuilds and installs the
// recording-safe menu instead so locale refreshes never break recording protection.
// Must be called on the main thread.
func (d *DesktopShell) InstallNativeAppMenu() {
	if d == nil {
		return
	}
	d.shortcutOpMu.Lock()
	defer d.shortcutOpMu.Unlock()

	d.mu.Lock()
	swapped := d.appMenuSwappedForRecord
	builder := d.normalAppMenuBuilder
	if swapped && d.recordingAppMenuBuilder != nil {
		builder = d.recordingAppMenuBuilder
	}
	setMenuFn := d.setAppMenuFn
	d.appMenuInstalled = true
	d.mu.Unlock()

	if builder != nil && setMenuFn != nil {
		setMenuFn(builder())
	}
}

// IsAppMenuSwappedForRecording reports whether the recording-safe menu is currently installed.
func (d *DesktopShell) IsAppMenuSwappedForRecording() bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.appMenuSwappedForRecord
}

// CleanupOnQuit restores the normal application menu if the app quits mid-recording and clears
// pause state without transiently re-registering OS global hotkeys right before shutdown.
func (d *DesktopShell) CleanupOnQuit() {
	if d == nil {
		return
	}
	d.shortcutOpMu.Lock()
	defer d.shortcutOpMu.Unlock()

	d.mu.Lock()
	swapped := d.appMenuSwappedForRecord
	setMenuFn := d.setAppMenuFn
	normalBuilder := d.normalAppMenuBuilder
	d.shortcutsPaused = false
	d.mainHotkeyActive = false
	d.quickChatHotkeyActive = false
	d.appMenuSwappedForRecord = false
	d.mu.Unlock()

	if swapped && setMenuFn != nil && normalBuilder != nil {
		setMenuFn(normalBuilder())
	}
}

// ToggleQuickChat summons or hides the QuickChat floating panel on the UI thread.
func (d *DesktopShell) ToggleQuickChat() {
	if d == nil || d.sh == nil || d.sh.QuickChat == nil {
		return
	}
	if d.sh.App != nil {
		d.sh.App.RunOnUI(func() {
			d.sh.QuickChat.Toggle()
		})
		return
	}
	d.sh.QuickChat.Toggle()
}

// OpenBotInMainWindow focuses the main Fairy window, switches to Chat, and selects botID.
func (d *DesktopShell) OpenBotInMainWindow(botID string) {
	if d == nil {
		return
	}
	if d.sh != nil && d.sh.App != nil {
		d.sh.App.RunOnUI(func() {
			d.sh.ActiveRoute.Set(RouteChat)
			d.ShowAndFocus()
		})
		if strings.TrimSpace(botID) != "" {
			go func(bid string) {
				_ = d.sh.App.SelectBot(context.Background(), bid)
			}(strings.TrimSpace(botID))
		}
		return
	}
	d.ShowAndFocus()
}

// SetShortcutsPaused temporarily suspends or resumes registered OS global hotkeys and
// swaps the native application menu to an accelerator-free recording-safe menu while recording.
//
// Threading & lifecycle contract:
//   - Intended to be invoked on the UI/main thread (consistent with mygo.App.SetMenu and OS
//     hotkey APIs), while shortcutOpMu also keeps concurrent shortcut calls race-free.
//   - Strictly idempotent: repeated true or repeated false calls are no-ops with zero leak;
//     switching directly between two shortcut recorder rows keeps paused=true uninterrupted.
//   - Pausing unregisters active hotkeys and installs the recording-safe menu so Cmd+Q/Cmd+W/
//     Cmd+K/Cmd+N/Cmd+, and existing OS hotkeys cannot hijack recording.
//   - Resuming restores the normal application menu and re-registers only currently configured
//     non-empty shortcuts (never reviving shortcuts cleared while paused).
func (d *DesktopShell) SetShortcutsPaused(paused bool) {
	if d == nil {
		return
	}
	d.shortcutOpMu.Lock()
	defer d.shortcutOpMu.Unlock()

	d.mu.Lock()
	if d.shortcutsPaused == paused {
		d.mu.Unlock()
		return
	}
	d.shortcutsPaused = paused
	mainAcc := d.currentShortcut
	mainActive := d.mainHotkeyActive
	qcAcc := d.quickChatShortcut
	qcActive := d.quickChatHotkeyActive
	regFn := d.registerShortcutFn
	unregFn := d.unregisterShortcutFn
	menuInstalled := d.appMenuInstalled
	menuSwapped := d.appMenuSwappedForRecord
	setMenuFn := d.setAppMenuFn
	normalBuilder := d.normalAppMenuBuilder
	recordingBuilder := d.recordingAppMenuBuilder
	d.mu.Unlock()

	if paused {
		if mainActive && mainAcc != "" && unregFn != nil {
			unregFn(mainAcc)
		}
		if qcActive && qcAcc != "" && unregFn != nil {
			unregFn(qcAcc)
		}
		swappedNow := menuSwapped
		if menuInstalled && !menuSwapped && setMenuFn != nil && recordingBuilder != nil {
			setMenuFn(recordingBuilder())
			swappedNow = true
		}
		d.mu.Lock()
		d.mainHotkeyActive = false
		d.quickChatHotkeyActive = false
		d.appMenuSwappedForRecord = swappedNow
		d.mu.Unlock()
		return
	}

	if menuSwapped && setMenuFn != nil && normalBuilder != nil {
		setMenuFn(normalBuilder())
	}
	var newMainActive, newQCActive bool
	if mainAcc != "" {
		if regFn == nil {
			newMainActive = true
		} else if err := regFn(mainAcc, func() { d.ToggleWindow() }); err == nil {
			newMainActive = true
		}
	}
	if qcAcc != "" {
		if regFn == nil {
			newQCActive = true
		} else if err := regFn(qcAcc, func() { d.ToggleQuickChat() }); err == nil {
			newQCActive = true
		}
	}
	d.mu.Lock()
	d.mainHotkeyActive = newMainActive
	d.quickChatHotkeyActive = newQCActive
	d.appMenuSwappedForRecord = false
	d.mu.Unlock()
}

func (d *DesktopShell) RegisterGlobalShortcut(acc string) error {
	if d == nil {
		return nil
	}
	d.shortcutOpMu.Lock()
	defer d.shortcutOpMu.Unlock()

	acc = strings.TrimSpace(acc)
	d.mu.Lock()
	prev := d.currentShortcut
	prevActive := d.mainHotkeyActive
	other := d.quickChatShortcut
	paused := d.shortcutsPaused
	plat := d.platformOS
	regFn := d.registerShortcutFn
	unregFn := d.unregisterShortcutFn
	d.mu.Unlock()

	if acc == "" {
		if prev != "" && prevActive && unregFn != nil {
			unregFn(prev)
		}
		d.mu.Lock()
		d.currentShortcut = ""
		d.mainHotkeyActive = false
		d.mu.Unlock()
		return nil
	}

	if quickchat.ShortcutsConflict(acc, other, plat) {
		return fmt.Errorf("shortcut conflicts with quickchat shortcut")
	}
	if paused {
		if regFn != nil {
			if err := regFn(acc, func() { d.ToggleWindow() }); err != nil {
				return err
			}
			if unregFn != nil {
				unregFn(acc)
			}
		}
		d.mu.Lock()
		d.currentShortcut = acc
		d.mainHotkeyActive = false
		d.mu.Unlock()
		return nil
	}
	if prev != "" && prevActive && !quickchat.ShortcutsConflict(prev, acc, plat) && unregFn != nil {
		unregFn(prev)
	}
	if regFn != nil {
		if err := regFn(acc, func() {
			d.ToggleWindow()
		}); err != nil {
			if prev != "" && prevActive && !quickchat.ShortcutsConflict(prev, acc, plat) {
				_ = regFn(prev, func() { d.ToggleWindow() })
			}
			return err
		}
	}
	d.mu.Lock()
	d.currentShortcut = acc
	d.mainHotkeyActive = true
	d.mu.Unlock()
	return nil
}

// RegisterQuickChatShortcut registers the global QuickChat summon hotkey independently
// from the main Fairy window hotkey, validating conflicts and rolling back on failure.
// Passing an empty string cleanly unregisters any previous hotkey without backfilling defaults.
func (d *DesktopShell) RegisterQuickChatShortcut(acc string) error {
	if d == nil {
		return nil
	}
	d.shortcutOpMu.Lock()
	defer d.shortcutOpMu.Unlock()

	acc = strings.TrimSpace(acc)
	d.mu.Lock()
	prev := d.quickChatShortcut
	prevActive := d.quickChatHotkeyActive
	other := d.currentShortcut
	paused := d.shortcutsPaused
	plat := d.platformOS
	regFn := d.registerShortcutFn
	unregFn := d.unregisterShortcutFn
	d.mu.Unlock()

	if acc == "" {
		if prev != "" && prevActive && unregFn != nil {
			unregFn(prev)
		}
		d.mu.Lock()
		d.quickChatShortcut = ""
		d.quickChatHotkeyActive = false
		d.mu.Unlock()
		return nil
	}

	if quickchat.ShortcutsConflict(acc, other, plat) {
		return fmt.Errorf("shortcut conflicts with main window shortcut")
	}
	if paused {
		if regFn != nil {
			if err := regFn(acc, func() { d.ToggleQuickChat() }); err != nil {
				return err
			}
			if unregFn != nil {
				unregFn(acc)
			}
		}
		d.mu.Lock()
		d.quickChatShortcut = acc
		d.quickChatHotkeyActive = false
		d.mu.Unlock()
		return nil
	}
	if prev != "" && prevActive && !quickchat.ShortcutsConflict(prev, acc, plat) && unregFn != nil {
		unregFn(prev)
	}
	if regFn != nil {
		if err := regFn(acc, func() {
			d.ToggleQuickChat()
		}); err != nil {
			if prev != "" && prevActive && !quickchat.ShortcutsConflict(prev, acc, plat) {
				_ = regFn(prev, func() { d.ToggleQuickChat() })
			}
			return err
		}
	}
	d.mu.Lock()
	d.quickChatShortcut = acc
	d.quickChatHotkeyActive = true
	d.mu.Unlock()
	return nil
}
