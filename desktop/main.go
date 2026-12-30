package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
	_ "github.com/egoist/mygo/locales/zh-Hans"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/buildinfo"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/rearview"
	"github.com/eloxt/fairy/shared/protocol"
)

// parseServerFlag extracts --server <url> / --server=<url> (or -server) from CLI args
// without rejecting OS-injected launch arguments such as macOS -psn_*.
func parseServerFlag(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		switch {
		case arg == "--server" || arg == "-server":
			if i+1 < len(args) {
				return strings.TrimSpace(args[i+1])
			}
		case strings.HasPrefix(arg, "--server="):
			return strings.TrimSpace(strings.TrimPrefix(arg, "--server="))
		case strings.HasPrefix(arg, "-server="):
			return strings.TrimSpace(strings.TrimPrefix(arg, "-server="))
		}
	}
	return ""
}

func platformMainWindowVibrancy(goos string) mygo.Vibrancy {
	switch goos {
	case "darwin":
		return mygo.VibrancySidebar
	case "windows":
		return mygo.VibrancyMica
	default:
		return mygo.VibrancyNone
	}
}

func buildPlatformWindowOptions(shellUI *ShellUI, onCtx func()) mygo.WindowOptions {
	opts := mygo.WindowOptions{
		Title:           "Fairy",
		Width:           1280,
		Height:          820,
		MinWidth:        920,
		MinHeight:       620,
		StateKey:        "fairy-main",
		Vibrancy:        platformMainWindowVibrancy(runtime.GOOS),
		BackgroundColor: "light-dark(#ffffff, #141414)",
		Content: ui.View(func() {
			if onCtx != nil {
				onCtx()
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
					Label:       trPeek(shellUI, "menu.settings"),
					Accelerator: "CmdOrCtrl+,",
					Click:       openSettings,
				},
				updaterMenuItem(shellUI),
				mygo.Separator(),
				{Role: mygo.RoleHide},
				{Role: mygo.RoleHideOthers},
				{Role: mygo.RoleUnhide},
				mygo.Separator(),
				{Role: mygo.RoleQuit},
			},
		},
		{
			Label: trPeek(shellUI, "menu.file"),
			Submenu: []*mygo.MenuItem{
				{
					ID:          "menu-new-bot",
					Label:       trPeek(shellUI, "menu.new_bot"),
					Accelerator: "CmdOrCtrl+N",
					Click:       openNewBot,
				},
				mygo.Separator(),
				{Role: mygo.RoleClose},
			},
		},
		{Role: mygo.RoleEditMenu},
		{
			Label: trPeek(shellUI, "menu.view"),
			Submenu: []*mygo.MenuItem{
				{
					ID:          "menu-palette",
					Label:       trPeek(shellUI, "menu.search"),
					Accelerator: "CmdOrCtrl+K",
					Click:       togglePalette,
				},
				{
					ID:          "menu-find",
					Label:       trPeek(shellUI, "menu.find_in_chat"),
					Accelerator: "CmdOrCtrl+F",
					Click:       toggleSearch,
				},
				{
					ID:          "menu-sidebar",
					Label:       trPeek(shellUI, "menu.toggle_sidebar"),
					Accelerator: "CmdOrCtrl+\\",
					Click:       toggleSidebar,
				},
				{
					ID:          "menu-inspector",
					Label:       trPeek(shellUI, "menu.toggle_inspector"),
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

// buildRecordingSafeAppMenu builds a recording-time application menu with all
// accelerators and system menu roles (RoleQuit, RoleClose, RoleHide, RoleHideOthers,
// RoleEditMenu, RoleWindowMenu, RoleToggleFullScreen, etc.) stripped.
// Because mygo@v1.0.0-beta.19 keeps platform.KeyCaptureSurface.CaptureKeys(bool) behind
// unexported ui/windowHost fields, swapping to this menu while recording prevents native
// menu performKeyEquivalent / accelerator dispatch from hijacking Cmd+Q/Cmd+W/Cmd+K/etc.
func buildRecordingSafeAppMenu() *mygo.Menu {
	placeholder := func() []*mygo.MenuItem {
		return []*mygo.MenuItem{
			{Label: tUI("menu.recording_active"), Disabled: true},
		}
	}
	return mygo.NewMenu([]*mygo.MenuItem{
		{Label: "Fairy", Submenu: placeholder()},
		{Label: tUI("menu.file"), Submenu: placeholder()},
		{Label: tUI("menu.edit"), Submenu: placeholder()},
		{Label: tUI("menu.view"), Submenu: placeholder()},
		{Label: tUI("menu.window"), Submenu: placeholder()},
	})
}

func main() {
	mygo.App.SetName("Fairy")
	mygo.App.SetVersion(buildinfo.Version)
	mygo.App.SetLanguages(model.LangZhHans, model.LangEn)
	model.RegisterOSPreferredLanguagesFunc(func() []string {
		if mygo.App.IsReady() {
			return mygo.App.PreferredLanguages()
		}
		return nil
	})
	// Judge the updated start before opening local state so a failed database
	// or settings initialization can still roll back to the previous build.
	mygo.Updater.JudgeStart()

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
	resolvedServerURL := model.ResolveServerURL(parseServerFlag(os.Args[1:]), os.Getenv(model.ServerURLEnvVar))
	appState := model.NewAppState(localStore, nil, secrets)
	appState.SetServerURL(resolvedServerURL)
	appState.SetAttachmentCacheDir(filepath.Join(userDataDir, "attachment_cache"))
	appState.SetDispatch(mygo.RunOnMain)
	// Hydrate cached user/bots/messages immediately for <200ms cold start
	appState.HydrateFromCache()

	shellUI := NewShellUI(appState)
	rvLedger := rearview.NewLedger(filepath.Join(userDataDir, "rearview"))
	shellUI.Rearview = rvLedger
	if shellUI.Updater != nil {
		shellUI.Updater.SetRearview(rvLedger)
	}
	appState.OnVanishGuarded = func(_ string, _ []string) {
		rvLedger.RecordStandalone(rearview.WaypointLedger, rearview.OutcomeError)
	}
	desktopShell := NewDesktopShell(shellUI)
	desktopShell.SetAppMenuBuilders(
		func() *mygo.Menu { return buildNativeAppMenu(shellUI) },
		buildRecordingSafeAppMenu,
	)

	shellUI.OnShortcutChanged = desktopShell.RegisterGlobalShortcut
	shellUI.OnQuickChatShortcutChanged = desktopShell.RegisterQuickChatShortcut
	SetShortcutPauseHook(shellUI, desktopShell.SetShortcutsPaused)
	shellUI.OnCheckUpdates = func() {
		if shellUI.Updater != nil {
			shellUI.Updater.CheckNow(true)
		}
	}
	shellUI.OnAutoUpdateSet = func(_ bool) {
		// SQLite AppPreferences.AutoUpdate is the single source of truth; UpdateManager reads it dynamically.
	}

	appState.OnUnreadChanged = func(total int64) {
		desktopShell.UpdateUnreadBadge(total)
	}
	appState.OnRunFinishedNotify = func(botID, botName, preview string) {
		desktopShell.NotifyRunFinishedIfUnfocused(botID, botName, preview)
	}
	appState.OnScheduleTriggeredNotify = func(ev protocol.ScheduleTriggeredEventData) {
		desktopShell.NotifyScheduleTriggered(ev)
	}
	appState.OnLocaleChanged = func(_ string) {
		mygo.RunOnMain(func() {
			applyMyGoLocale(appState, mygo.App.SetLocale)
			desktopShell.InstallNativeAppMenu()
			desktopShell.RebuildTrayMenu()
		})
	}
	mygo.App.OnLocaleChanged(func(_ string) {
		appState.SyncSystemLocale(model.DetectOSLocale())
	})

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

	// Keep the app alive in Dock / system tray when all windows are closed or hidden;
	// on non-macOS hosts where tray creation failed, quit cleanly to avoid a zombie process.
	mygo.App.OnWindowAllClosed(func() {
		if desktopShell.ShouldQuitOnWindowAllClosed() {
			mygo.App.Quit()
		}
	})

	// macOS Dock icon click restores and focuses the hidden main window.
	mygo.App.OnActivate(func(hasVisibleWindows bool) {
		desktopShell.HandleDockReopen(hasVisibleWindows)
	})

	// Explicit quit (Cmd+Q / menu Quit / tray "退出 Fairy") unlocks main window close & cleans up.
	mygo.App.OnBeforeQuit(func(_ *mygo.QuitEvent) {
		desktopShell.MarkExplicitQuit(true)
	})
	mygo.App.OnQuitCanceled(func() {
		desktopShell.MarkExplicitQuit(false)
	})
	mygo.App.OnWillQuit(func(_ *mygo.QuitEvent) {
		desktopShell.CleanupOnQuit()
		SetShortcutPauseHook(shellUI, nil)
		if shellUI.Updater != nil {
			shellUI.Updater.Stop()
		}
		shellUI.StandaloneWindows.CloseAll()
		if shellUI.QuickChat != nil {
			shellUI.QuickChat.Close()
		}
		mygo.GlobalShortcut.UnregisterAll()
		appState.Shutdown()
	})

	mygo.App.WhenReady(func() {
		// Re-resolve OS preferred language now that MyGo App is ready (first-frame zero flicker).
		_ = appState.SyncSystemLocale(model.DetectOSLocale())
		applyMyGoLocale(appState, mygo.App.SetLocale)
		desktopShell.InstallNativeAppMenu()

		desktopShell.InitTrayAndNotifications()
		_ = desktopShell.RegisterGlobalShortcut(appState.GlobalShortcut.Peek())
		_ = desktopShell.RegisterQuickChatShortcut(appState.QuickChatShortcut.Peek())

		win := mygo.NewWindow(buildPlatformWindowOptions(shellUI, func() {
			c := ui.Current()
			uiCtx = c
		}))
		desktopShell.AttachWindow(win)

		if shellUI.Updater != nil {
			shellUI.Updater.Start(context.Background())
		}

		// Silent session restore + realtime sync loop + client-tools WS in background
		go func() {
			_ = appState.RestoreSession(context.Background())
			appState.StartRealtimeLoopIfReady()
			appState.StartClientToolsWSIfReady()
		}()
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatalf("mygo run: %v", err)
	}
}

// applyMyGoLocale applies the app's effective MyGo locale override.
// When UILanguagePref is "system", it passes "" so MyGo clears any explicit override
// and continues delivering OS locale change events.
func applyMyGoLocale(appState *model.AppState, setLocale func(string)) {
	if appState == nil || setLocale == nil {
		return
	}
	setLocale(appState.MyGoLocaleOverride())
}
