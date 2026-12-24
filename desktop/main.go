package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func buildPlatformWindowOptions(shellUI *ShellUI, onCtx func(*ui.Context)) mygo.WindowOptions {
	opts := mygo.WindowOptions{
		Title:           "Fairy",
		Width:           1280,
		Height:          820,
		MinWidth:        920,
		MinHeight:       620,
		StateKey:        "fairy-main",
		Vibrancy:        mygo.VibrancyNone,
		BackgroundColor: "light-dark(#ffffff, #131316)",
		Content: ui.View(func() {
			if onCtx != nil {
				onCtx(ui.Current())
			}
			renderRootView(shellUI)
		}),
	}
	if runtime.GOOS == "darwin" {
		opts.TitleBarStyle = mygo.TitleBarHiddenInset
		opts.TitleBarHeight = 52
	} else {
		opts.TitleBarStyle = mygo.TitleBarHidden
		opts.TitleBarHeight = 36
		opts.AutoHideMenuBar = true
	}
	return opts
}

func buildNativeAppMenu(shellUI *ShellUI) *mygo.Menu {
	openSettings := func(_ *mygo.MenuItem, _ *mygo.Window) {
		if shellUI.App.Gate.Peek() != model.GateReady {
			return
		}
		shellUI.ActiveRoute.Set(RouteSettings)
		go func() {
			_ = shellUI.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil)
			_ = shellUI.App.LoadMyUsage(context.Background())
		}()
	}
	openNewBot := func(_ *mygo.MenuItem, _ *mygo.Window) {
		if shellUI.App.Gate.Peek() != model.GateReady {
			return
		}
		shellUI.NewBotDialogOpen.Set(true)
	}
	toggleSidebar := func(_ *mygo.MenuItem, _ *mygo.Window) {
		if shellUI.App.Gate.Peek() != model.GateReady || shellUI.ActiveRoute.Peek() != RouteChat {
			return
		}
		shellUI.ToggleSidebar()
	}
	toggleInspector := func(_ *mygo.MenuItem, _ *mygo.Window) {
		if shellUI.App.Gate.Peek() != model.GateReady || shellUI.ActiveRoute.Peek() != RouteChat {
			return
		}
		shellUI.InspectorOpen.Set(!shellUI.InspectorOpen.Peek())
	}
	toggleSearch := func(_ *mygo.MenuItem, _ *mygo.Window) {
		if shellUI.App.Gate.Peek() != model.GateReady || shellUI.ActiveRoute.Peek() != RouteChat {
			return
		}
		shellUI.ChatSearchOpen.Set(!shellUI.ChatSearchOpen.Peek())
	}
	togglePalette := func(_ *mygo.MenuItem, _ *mygo.Window) {
		if shellUI.App.Gate.Peek() != model.GateReady {
			return
		}
		shellUI.PaletteState.Open.Set(!shellUI.PaletteState.Open.Peek())
	}

	return mygo.NewMenu([]*mygo.MenuItem{
		{
			Label: "Fairy",
			Submenu: []*mygo.MenuItem{
				{Role: mygo.RoleAbout},
				mygo.Separator(),
				{
					ID:          "menu-settings",
					Label:       "设置…",
					Accelerator: "CmdOrCtrl+,",
					Click:       openSettings,
				},
				updaterMenuItem(),
				mygo.Separator(),
				{Role: mygo.RoleHide},
				{Role: mygo.RoleHideOthers},
				{Role: mygo.RoleUnhide},
				mygo.Separator(),
				{Role: mygo.RoleQuit},
			},
		},
		{
			Label: "文件",
			Submenu: []*mygo.MenuItem{
				{
					ID:          "menu-new-bot",
					Label:       "新建助手",
					Accelerator: "CmdOrCtrl+N",
					Click:       openNewBot,
				},
				mygo.Separator(),
				{Role: mygo.RoleClose},
			},
		},
		{Role: mygo.RoleEditMenu},
		{
			Label: "视图",
			Submenu: []*mygo.MenuItem{
				{
					ID:          "menu-palette",
					Label:       "命令面板",
					Accelerator: "CmdOrCtrl+K",
					Click:       togglePalette,
				},
				{
					ID:          "menu-find",
					Label:       "在当前对话中查找",
					Accelerator: "CmdOrCtrl+F",
					Click:       toggleSearch,
				},
				{
					ID:          "menu-sidebar",
					Label:       "切换左栏图标模式",
					Accelerator: "CmdOrCtrl+\\",
					Click:       toggleSidebar,
				},
				{
					ID:          "menu-inspector",
					Label:       "切换右侧栏",
					Accelerator: "CmdOrCtrl+Shift+\\",
					Click:       toggleInspector,
				},
				mygo.Separator(),
				{Role: mygo.RoleToggleFullScreen},
			},
		},
		{Role: mygo.RoleWindowMenu},
	})
}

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
		shellUI.StandaloneWindows.CloseAll()
		mygo.GlobalShortcut.UnregisterAll()
		appState.Shutdown()
	})

	mygo.App.WhenReady(func() {
		mygo.App.SetMenu(buildNativeAppMenu(shellUI))

		desktopShell.InitTrayAndNotifications()
		_ = desktopShell.RegisterGlobalShortcut(appState.GlobalShortcut.Peek())

		win := mygo.NewWindow(buildPlatformWindowOptions(shellUI, func(c *ui.Context) {
			uiCtx = c
		}))
		desktopShell.AttachWindow(win)

		// Silent session restore + realtime sync loop in background
		go func() {
			_ = appState.RestoreSession(context.Background())
			appState.StartRealtimeLoopIfReady()
		}()
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatalf("mygo run: %v", err)
	}
}
