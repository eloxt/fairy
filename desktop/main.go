package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
)

func main() {
	mygo.App.SetName("Fairy")
	mygo.App.SetVersion("1.0.0")
	initUpdaterPlugin()

	if !mygo.App.RequestSingleInstanceLock() {
		return
	}

	userDataDir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil || userDataDir == "" {
		home, _ := os.UserHomeDir()
		userDataDir = filepath.Join(home, ".fairy-desktop")
	}
	_ = os.MkdirAll(userDataDir, 0o700)
	dbPath := filepath.Join(userDataDir, "fairy_cache.db")

	localStore, err := model.OpenLocalStore(dbPath)
	if err != nil {
		log.Fatalf("open local sqlite cache: %v", err)
	}
	defer localStore.Close()

	secrets := model.NewKeychainSecretStore("fairy")
	appState := model.NewAppState(localStore, nil, secrets)
	appState.SetDispatch(mygo.RunOnMain)
	// Hydrate cached user/bots/messages immediately for <200ms cold start
	appState.HydrateFromCache()

	shellUI := NewShellUI(appState)
	desktopShell := NewDesktopShell(shellUI)

	shellUI.OnShortcutChanged = desktopShell.RegisterGlobalShortcut
	shellUI.OnCheckUpdates = triggerCheckForUpdates
	shellUI.OnAutoUpdateSet = setAutomaticUpdates

	appState.OnUnreadChanged = func(total int64) {
		desktopShell.UpdateUnreadBadge(total)
	}
	appState.OnRunFinishedNotify = func(botID, botName, preview string) {
		desktopShell.NotifyRunFinishedIfUnfocused(botID, botName, preview)
	}

	var uiCtx *ui.Context
	appState.OnToast = func(title, desc, kind string) {
		if uiCtx != nil {
			uiCtx.AddToast(ui.Toast{
				Title:       title,
				Description: desc,
				Type:        kind,
				Timeout:     4 * time.Second,
			})
		}
	}

	mygo.App.OnSecondInstance(func(_ []string, _ string) {
		desktopShell.ShowAndFocus()
	})

	mygo.App.OnWillQuit(func(_ *mygo.QuitEvent) {
		mygo.GlobalShortcut.UnregisterAll()
		appState.Shutdown()
	})

	mygo.App.WhenReady(func() {
		mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
			{
				Label: "Fairy",
				Submenu: []*mygo.MenuItem{
					{Role: mygo.RoleAbout},
					updaterMenuItem(),
					mygo.Separator(),
					{Role: mygo.RoleQuit},
				},
			},
			{Role: mygo.RoleEditMenu},
		}))

		desktopShell.InitTrayAndNotifications()
		_ = desktopShell.RegisterGlobalShortcut(appState.GlobalShortcut.Peek())

		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     "Fairy",
			Width:     1280,
			Height:    820,
			MinWidth:  920,
			MinHeight: 620,
			StateKey:  "fairy-main",
			Content: ui.View(func() {
				uiCtx = ui.Current()
				renderRootView(shellUI)
			}),
		})
		desktopShell.AttachWindow(win)

		// Silent session restore + realtime sync loop in background
		go func() {
			_ = appState.RestoreSession(context.Background())
			if appState.Gate.Peek() == model.GateReady {
				appState.StartRealtimeLoop(context.Background())
			}
		}()
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatalf("mygo run: %v", err)
	}
}
