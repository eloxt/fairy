package main

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/egoist/mygo"
)

// DesktopShell bridges MyGo OS-level features (tray, native notifications, global hotkey) with ShellUI.
type DesktopShell struct {
	mu              sync.Mutex
	win             *mygo.Window
	tray            *mygo.Tray
	sh              *ShellUI
	currentShortcut string
	notifIDToBotID  map[string]string
}

func NewDesktopShell(sh *ShellUI) *DesktopShell {
	return &DesktopShell{
		sh:             sh,
		notifIDToBotID: make(map[string]string),
	}
}

func (d *DesktopShell) AttachWindow(w *mygo.Window) {
	d.mu.Lock()
	d.win = w
	d.mu.Unlock()
}

func (d *DesktopShell) ShowAndFocus() {
	d.mu.Lock()
	w := d.win
	d.mu.Unlock()
	if w != nil {
		w.Show()
		w.Focus()
	}
	mygo.App.Show()
	mygo.App.Focus()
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
		{Label: "退出 Fairy", Click: func(_ *mygo.MenuItem, _ *mygo.Window) { mygo.App.Quit() }},
	})
	tray, err := mygo.NewTray(mygo.TrayOptions{
		ID:      "fairy-tray",
		Title:   "Fairy",
		ToolTip: "Fairy — 云端多 Bot 个人 AI 助手",
		Menu:    menu,
	})
	if err == nil {
		d.tray = tray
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
	if d.tray != nil {
		if total > 0 {
			d.tray.SetTitle(fmt.Sprintf("Fairy (%d)", total))
		} else {
			d.tray.SetTitle("Fairy")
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
