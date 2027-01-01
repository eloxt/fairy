import AppKit
import Foundation
import Observation

/// Pure testable model describing the 4 native `NSStatusItem` menu rows + separator.
public struct StatusBarMenuSnapshot: Sendable, Equatable {
    public let showMainWindowTitle: String
    public let quickChatTitle: String
    public let checkUpdatesTitle: String
    public let quitTitle: String

    @MainActor
    public static func make(
        l10n: LanguageCoordinator,
        unreadCount: Int64,
        quickChatShortcut: ShortcutCombo?,
        hasUpdateAvailable: Bool = false
    ) -> StatusBarMenuSnapshot {
        let baseMain = l10n.localized("statusbar.show_main_window")
        let showMain = unreadCount > 0 ? "\(baseMain) (\(unreadCount))" : baseMain

        let baseQuick = l10n.localized("statusbar.quick_chat")
        let quickTitle: String
        if let combo = quickChatShortcut {
            quickTitle = "\(baseQuick)  \(combo.displayString)"
        } else {
            quickTitle = baseQuick
        }

        let updateKey = hasUpdateAvailable ? "statusbar.update_available" : "statusbar.check_updates"
        return StatusBarMenuSnapshot(
            showMainWindowTitle: showMain,
            quickChatTitle: quickTitle,
            checkUpdatesTitle: l10n.localized(updateKey),
            quitTitle: l10n.localized("statusbar.quit")
        )
    }
}

/// Manages Fairy's macOS menu bar `NSStatusItem` with template monochrome icon ONLY (zero text beside icon)
/// and a native `NSMenu` dynamically synced to unread counts, QuickChat shortcut, and `.statusBar` bilingual hot-switch.
@MainActor
public final class StatusBarController: NSObject {
    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public let shortcutCoordinator: ShortcutCoordinator

    public var onShowMainWindow: (() -> Void)?
    public var onOpenQuickChat: (() -> Void)?
    public var onCheckForUpdates: (() -> Void)?
    public var onQuit: (() -> Void)?

    public private(set) var statusItem: NSStatusItem?
    public private(set) var currentMenu: NSMenu = NSMenu()
    public private(set) var lastSnapshot: StatusBarMenuSnapshot?
    public private(set) var arrivalPulseCountForTesting: Int = 0
    internal var statusItemAnchorRectOverrideForTesting: (() -> CGRect?)?

    private nonisolated let languageCoordinator: LanguageCoordinator
    private nonisolated(unsafe) var languageObserverID: UUID?
    private var isObservingState: Bool = false

    public init(
        session: AppSessionController,
        workspaceStore: WorkspaceStore,
        shortcutCoordinator: ShortcutCoordinator = .shared,
        installSystemStatusItem: Bool = true
    ) {
        self.session = session
        self.workspaceStore = workspaceStore
        self.shortcutCoordinator = shortcutCoordinator
        self.languageCoordinator = session.languageCoordinator
        super.init()

        if installSystemStatusItem {
            installStatusItem()
        }

        rebuildMenu()

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.statusBar) { [weak self] _ in
            self?.rebuildMenu()
        }

        startObservingDynamicState()
    }

    deinit {
        if let observerID = languageObserverID {
            let coordinator = languageCoordinator
            Task { @MainActor in
                coordinator.removeSurfaceObserver(id: observerID)
            }
        }
    }

    private func installStatusItem() {
        let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
        if let button = item.button {
            // Strictly monochrome template icon ONLY — ZERO text beside icon!
            button.title = ""
            button.imagePosition = .imageOnly
            if let img = NSImage(named: "MenubarTemplateIcon") {
                img.isTemplate = true
                img.size = NSSize(width: 18, height: 18)
                button.image = img
            } else if let fallback = NSImage(systemSymbolName: "sparkles", accessibilityDescription: "Fairy") {
                fallback.isTemplate = true
                button.image = fallback
            }
        }
        statusItem = item
    }

    public func uninstall() {
        if let item = statusItem {
            NSStatusBar.system.removeStatusItem(item)
            statusItem = nil
        }
    }

    // MARK: - QuickChat Stage 4 Anchor & Arrival Pulse

    /// Returns the exact global AppKit screen rectangle of Fairy's menu bar `NSStatusItem` button,
    /// or `nil` if the menu bar is auto-hidden in fullscreen, obscured behind a MacBook notch,
    /// hidden by a menu bar manager, or uninstalled.
    public func statusItemScreenAnchorRect() -> CGRect? {
        if let override = statusItemAnchorRectOverrideForTesting {
            return override()
        }
        guard let button = statusItem?.button,
              let statusWindow = button.window,
              statusWindow.isVisible,
              statusWindow.alphaValue > 0.01 else {
            return nil
        }
        let rectInWindow = button.convert(button.bounds, to: nil)
        let screenRect = statusWindow.convertToScreen(rectInWindow)
        return Self.validatedStatusAnchorRect(
            screenRect,
            screenFrames: NSScreen.screens.map(\.frame)
        )
    }

    /// Pure validator verifying a candidate status item screen rect has usable dimensions (`>= 4×4pt`),
    /// lies visibly inside an active display's menu-bar band (not hidden off-screen or behind a notch).
    public static func validatedStatusAnchorRect(
        _ screenRect: CGRect,
        screenFrames: [CGRect]
    ) -> CGRect? {
        guard screenRect.width >= 4, screenRect.height >= 4 else { return nil }
        guard !screenFrames.isEmpty else { return nil }
        let onAnyScreen = screenFrames.contains { frame in
            frame.intersects(screenRect)
                && screenRect.minX >= frame.minX - 2
                && screenRect.maxX <= frame.maxX + 2
                && screenRect.maxY <= frame.maxY + 2
                && screenRect.minY >= frame.maxY - 64
        }
        return onAnyScreen ? screenRect : nil
    }

    /// Resolves the target menu-bar flight endpoint for Stage 4: uses the center of `anchorRect`
    /// when available, or falls back cleanly to `(visibleFrame.maxX - 36, frame.maxY - 12)` on the display
    /// containing `startPoint` (for fullscreen / auto-hidden menu bar / notch-obscured cases).
    public static func resolvedFlyBackTargetPoint(
        anchorRect: CGRect?,
        from startPoint: CGPoint,
        screenFrames: [CGRect],
        visibleFrames: [CGRect]? = nil
    ) -> CGPoint {
        if let rect = anchorRect, let validated = validatedStatusAnchorRect(rect, screenFrames: screenFrames) {
            return CGPoint(x: validated.midX, y: validated.midY)
        }
        let matchIndex = screenFrames.firstIndex(where: { $0.contains(startPoint) }) ?? 0
        let targetScreen = screenFrames.indices.contains(matchIndex)
            ? screenFrames[matchIndex]
            : CGRect(x: 0, y: 0, width: 1440, height: 900)
        let targetVisibleMaxX: CGFloat
        if let visibleFrames, visibleFrames.indices.contains(matchIndex) {
            targetVisibleMaxX = visibleFrames[matchIndex].maxX
        } else {
            targetVisibleMaxX = targetScreen.maxX
        }
        return CGPoint(x: targetVisibleMaxX - 36, y: targetScreen.maxY - 12)
    }

    /// Triggers a `0.18s` centered spring scale pulse (`1.0 → 1.18 → 1.0`) on the menu bar icon layer
    /// upon Stage 4 arrival without changing `NSStatusItem` width or shifting adjacent icons.
    /// Under `ReduceMotion`, falls back to a subtle `0.15s` alpha blink with zero scaling.
    public func triggerArrivalPulse(reduceMotionOverride: Bool? = nil) {
        arrivalPulseCountForTesting += 1
        guard let button = statusItem?.button else { return }
        button.wantsLayer = true
        guard let layer = button.layer else { return }

        let reduceMotion = reduceMotionOverride ?? FairyAccessibility.shouldReduceMotion
        if reduceMotion {
            let blink = CAKeyframeAnimation(keyPath: "opacity")
            blink.values = [1.0, 0.52, 1.0]
            blink.keyTimes = [0.0, 0.45, 1.0]
            blink.duration = 0.15
            blink.timingFunction = CAMediaTimingFunction(name: .easeInEaseOut)
            layer.add(blink, forKey: "fairyStatusArrivalBlink")
            return
        }

        let center = CGPoint(x: button.bounds.midX, y: button.bounds.midY)
        let makeCenteredScale: (CGFloat) -> CATransform3D = { s in
            var t = CATransform3DIdentity
            t = CATransform3DTranslate(t, center.x, center.y, 0)
            t = CATransform3DScale(t, s, s, 1.0)
            t = CATransform3DTranslate(t, -center.x, -center.y, 0)
            return t
        }

        let pulse = CAKeyframeAnimation(keyPath: "transform")
        pulse.values = [
            NSValue(caTransform3D: CATransform3DIdentity),
            NSValue(caTransform3D: makeCenteredScale(1.18)),
            NSValue(caTransform3D: CATransform3DIdentity),
        ]
        pulse.keyTimes = [0.0, 0.42, 1.0]
        pulse.duration = 0.18
        pulse.timingFunction = CAMediaTimingFunction(controlPoints: 0.22, 1.0, 0.36, 1.0)
        layer.add(pulse, forKey: "fairyStatusArrivalPulse")
    }

    /// Rebuilds the native `NSMenu` synchronously on the main actor, preserving unread badge count
    /// and reflecting current language and QuickChat shortcut state.
    @discardableResult
    public func rebuildMenu() -> NSMenu {
        let snapshot = StatusBarMenuSnapshot.make(
            l10n: session.languageCoordinator,
            unreadCount: workspaceStore.totalUnreadCount,
            quickChatShortcut: shortcutCoordinator.quickChatShortcut,
            hasUpdateAvailable: workspaceStore.hasAppUpdateAvailable
        )
        lastSnapshot = snapshot

        let menu = NSMenu()
        menu.autoenablesItems = false

        let showItem = NSMenuItem(
            title: snapshot.showMainWindowTitle,
            action: #selector(handleShowMainWindow(_:)),
            keyEquivalent: ""
        )
        showItem.target = self
        menu.addItem(showItem)

        let quickItem = NSMenuItem(
            title: snapshot.quickChatTitle,
            action: #selector(handleOpenQuickChat(_:)),
            keyEquivalent: ""
        )
        quickItem.target = self
        menu.addItem(quickItem)

        menu.addItem(.separator())

        let updateItem = NSMenuItem(
            title: snapshot.checkUpdatesTitle,
            action: #selector(handleCheckForUpdates(_:)),
            keyEquivalent: ""
        )
        updateItem.target = self
        menu.addItem(updateItem)

        let quitItem = NSMenuItem(
            title: snapshot.quitTitle,
            action: #selector(handleQuit(_:)),
            keyEquivalent: "q"
        )
        quitItem.target = self
        menu.addItem(quitItem)

        currentMenu = menu
        statusItem?.menu = menu
        return menu
    }

    private func startObservingDynamicState() {
        guard !isObservingState else { return }
        isObservingState = true
        observeLoop()
    }

    private func observeLoop() {
        withObservationTracking {
            _ = workspaceStore.totalUnreadCount
            _ = workspaceStore.hasAppUpdateAvailable
            _ = shortcutCoordinator.quickChatShortcut
        } onChange: { [weak self] in
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.rebuildMenu()
                self.observeLoop()
            }
        }
    }

    @objc private func handleShowMainWindow(_ sender: Any?) {
        onShowMainWindow?()
    }

    @objc private func handleOpenQuickChat(_ sender: Any?) {
        onOpenQuickChat?()
    }

    @objc private func handleCheckForUpdates(_ sender: Any?) {
        onCheckForUpdates?()
    }

    @objc private func handleQuit(_ sender: Any?) {
        if let onQuit {
            onQuit()
        } else {
            NSApp.terminate(nil)
        }
    }
}
