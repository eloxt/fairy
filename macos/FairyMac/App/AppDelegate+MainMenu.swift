import AppKit
import Foundation

/// Native macOS bilingual main menu bar construction & command dispatch.
/// - Rebuilds synchronously on `.mainMenu` language hot-switch.
/// - Suppresses key-equivalent interception while `ShortcutCoordinator.isRecordingShortcut == true`
///   so the Settings shortcut recorder captures arbitrary key combinations cleanly.
@MainActor
public extension AppDelegate {
    @discardableResult
    func rebuildMainMenu() -> NSMenu {
        let menu = buildMainMenu()
        NSApp?.mainMenu = menu
        if let windowMenu = menu.items.last?.submenu {
            NSApp?.windowsMenu = windowMenu
        }
        return menu
    }

    /// Pure menu builder returning a fully populated bilingual `NSMenu` (callable directly in unit tests).
    func buildMainMenu() -> NSMenu {
        let l10n = session.languageCoordinator
        let isRecording = shortcutCoordinator.isRecordingShortcut

        func key(_ raw: String) -> String {
            isRecording ? "" : raw
        }

        let mainMenu = NSMenu(title: "MainMenu")

        // 1. App Menu
        let appMenuItem = NSMenuItem()
        let appMenu = NSMenu(title: l10n.localized("app.name"))
        appMenu.addItem(
            withTitle: l10n.localized("menu.app.about"),
            action: #selector(NSApplication.orderFrontStandardAboutPanel(_:)),
            keyEquivalent: ""
        )
        let checkUpdatesItem = appMenu.addItem(
            withTitle: l10n.localized("statusbar.check_updates"),
            action: #selector(handleCheckForUpdatesCommand(_:)),
            keyEquivalent: ""
        )
        checkUpdatesItem.target = self
        appMenu.addItem(.separator())

        let settingsItem = appMenu.addItem(
            withTitle: l10n.localized("menu.app.settings"),
            action: #selector(handleOpenSettingsCommand(_:)),
            keyEquivalent: key(",")
        )
        settingsItem.target = self
        appMenu.addItem(.separator())

        appMenu.addItem(
            withTitle: l10n.localized("menu.app.hide"),
            action: #selector(NSApplication.hide(_:)),
            keyEquivalent: key("h")
        )
        let hideOthersItem = appMenu.addItem(
            withTitle: l10n.localized("menu.app.hide_others"),
            action: #selector(NSApplication.hideOtherApplications(_:)),
            keyEquivalent: key("h")
        )
        if !isRecording {
            hideOthersItem.keyEquivalentModifierMask = [.command, .option]
        }
        appMenu.addItem(
            withTitle: l10n.localized("menu.app.show_all"),
            action: #selector(NSApplication.unhideAllApplications(_:)),
            keyEquivalent: ""
        )
        appMenu.addItem(.separator())
        appMenu.addItem(
            withTitle: l10n.localized("menu.app.quit"),
            action: #selector(NSApplication.terminate(_:)),
            keyEquivalent: key("q")
        )
        appMenuItem.submenu = appMenu
        mainMenu.addItem(appMenuItem)

        // 2. File Menu
        let fileMenuItem = NSMenuItem()
        let fileMenu = NSMenu(title: l10n.localized("menu.file.title"))
        let newBotItem = fileMenu.addItem(
            withTitle: l10n.localized("menu.file.new_assistant"),
            action: #selector(handleNewAssistantCommand(_:)),
            keyEquivalent: key("n")
        )
        newBotItem.target = self

        let connectionsItem = fileMenu.addItem(
            withTitle: l10n.localized("menu.file.connections"),
            action: #selector(handleOpenConnectionsCommand(_:)),
            keyEquivalent: ""
        )
        connectionsItem.target = self
        fileMenuItem.submenu = fileMenu
        mainMenu.addItem(fileMenuItem)

        // 3. Edit Menu (Undo/Redo, Cut/Copy/Paste/Select All, Cmd+F / Cmd+K / Cmd+Shift+F)
        let editMenuItem = NSMenuItem()
        let editMenu = NSMenu(title: l10n.localized("menu.edit.title"))
        editMenu.addItem(
            withTitle: l10n.localized("menu.edit.cut"),
            action: #selector(NSText.cut(_:)),
            keyEquivalent: key("x")
        )
        editMenu.addItem(
            withTitle: l10n.localized("menu.edit.copy"),
            action: #selector(NSText.copy(_:)),
            keyEquivalent: key("c")
        )
        editMenu.addItem(
            withTitle: l10n.localized("menu.edit.paste"),
            action: #selector(NSText.paste(_:)),
            keyEquivalent: key("v")
        )
        editMenu.addItem(
            withTitle: l10n.localized("menu.edit.select_all"),
            action: #selector(NSText.selectAll(_:)),
            keyEquivalent: key("a")
        )
        editMenu.addItem(.separator())

        let findItem = editMenu.addItem(
            withTitle: l10n.localized("menu.edit.find"),
            action: #selector(handleFindInChatCommand(_:)),
            keyEquivalent: key("f")
        )
        findItem.target = self

        let searchItem = editMenu.addItem(
            withTitle: l10n.localized("menu.edit.search"),
            action: #selector(handleSpotlightSearchCommand(_:)),
            keyEquivalent: key("k")
        )
        searchItem.target = self

        let shiftFindItem = editMenu.addItem(
            withTitle: l10n.localized("menu.edit.search_all"),
            action: #selector(handleSpotlightSearchCommand(_:)),
            keyEquivalent: key("f")
        )
        if !isRecording {
            shiftFindItem.keyEquivalentModifierMask = [.command, .shift]
        }
        shiftFindItem.target = self

        editMenuItem.submenu = editMenu
        mainMenu.addItem(editMenuItem)

        // 4. View Menu (Toggle Sidebar Cmd+\, Toggle Inspector Cmd+I)
        let viewMenuItem = NSMenuItem()
        let viewMenu = NSMenu(title: l10n.localized("menu.view.title"))
        let toggleSidebarItem = viewMenu.addItem(
            withTitle: l10n.localized("menu.view.toggle_sidebar"),
            action: #selector(handleToggleSidebarCommand(_:)),
            keyEquivalent: key("\\")
        )
        toggleSidebarItem.target = self

        let toggleInspectorItem = viewMenu.addItem(
            withTitle: l10n.localized("menu.view.toggle_inspector"),
            action: #selector(handleToggleInspectorCommand(_:)),
            keyEquivalent: key("i")
        )
        toggleInspectorItem.target = self
        viewMenuItem.submenu = viewMenu
        mainMenu.addItem(viewMenuItem)

        // 5. Window Menu
        let windowMenuItem = NSMenuItem()
        let windowMenu = NSMenu(title: l10n.localized("menu.window.title"))
        let minimizeItem = windowMenu.addItem(
            withTitle: l10n.localized("menu.window.minimize"),
            action: isRecording ? nil : #selector(NSWindow.performMiniaturize(_:)),
            keyEquivalent: key("m")
        )
        if isRecording {
            minimizeItem.keyEquivalent = ""
            minimizeItem.keyEquivalentModifierMask = []
        }
        windowMenu.addItem(
            withTitle: l10n.localized("menu.window.zoom"),
            action: isRecording ? nil : #selector(NSWindow.performZoom(_:)),
            keyEquivalent: ""
        )
        windowMenu.addItem(
            withTitle: l10n.localized("menu.window.close"),
            action: isRecording ? nil : #selector(NSWindow.performClose(_:)),
            keyEquivalent: key("w")
        )
        windowMenuItem.submenu = windowMenu
        mainMenu.addItem(windowMenuItem)

        return mainMenu
    }

    // MARK: - Native Menu Commands

    @objc func handleOpenSettingsCommand(_ sender: Any?) {
        guard !shortcutCoordinator.isRecordingShortcut else { return }
        windowRegistry?.openSettings(initialTab: .general)
    }

    @objc func handleOpenConnectionsCommand(_ sender: Any?) {
        guard !shortcutCoordinator.isRecordingShortcut else { return }
        windowRegistry?.openConnections()
    }

    @objc func handleCheckForUpdatesCommand(_ sender: Any?) {
        windowRegistry?.presentCheckForUpdatesAlert()
    }

    @objc func handleNewAssistantCommand(_ sender: Any?) {
        guard !shortcutCoordinator.isRecordingShortcut else { return }
        if let registry = windowRegistry {
            registry.openNewAssistantSheet()
        } else {
            workspaceWindowController?.openNewAssistantSheet()
        }
    }

    @objc func handleFindInChatCommand(_ sender: Any?) {
        guard !shortcutCoordinator.isRecordingShortcut else { return }
        if let registry = windowRegistry {
            registry.openInChatFind()
        } else {
            workspaceWindowController?.openInChatFind()
        }
    }

    @objc func handleSpotlightSearchCommand(_ sender: Any?) {
        guard !shortcutCoordinator.isRecordingShortcut else { return }
        if let registry = windowRegistry {
            registry.openSpotlightSearch()
        } else {
            workspaceWindowController?.openSpotlightSearch()
        }
    }

    @objc func handleToggleSidebarCommand(_ sender: Any?) {
        guard !shortcutCoordinator.isRecordingShortcut else { return }
        if let registry = windowRegistry {
            registry.toggleSidebar()
        } else {
            workspaceWindowController?.toggleSidebar()
        }
    }

    @objc func handleToggleInspectorCommand(_ sender: Any?) {
        guard !shortcutCoordinator.isRecordingShortcut else { return }
        if let registry = windowRegistry {
            registry.toggleInspector()
        } else {
            workspaceWindowController?.toggleInspector()
        }
    }
}
