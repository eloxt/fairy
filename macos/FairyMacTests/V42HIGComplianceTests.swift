import AppKit
import FairyCore
import Foundation
import QuartzCore
import SwiftUI
import XCTest
@testable import Fairy

final class V42HIGComplianceTests: XCTestCase {
    /// Headless NSWindow that always reports `isKeyWindow == true` while staying out of foreground
    /// via `orderBack(nil)`, forcing AppKit & SwiftUI controls to draw in active `.key` state
    /// without stealing user focus during test execution.
    @MainActor
    private final class ActiveKeyTestWindow: NSWindow {
        override var isKeyWindow: Bool { true }
        override var canBecomeKey: Bool { true }
    }

    private final class MockConnectionsTransport: HTTPTransport, @unchecked Sendable {
        private let handler: @Sendable (HTTPRequest) throws -> HTTPResponse

        init(handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse) {
            self.handler = handler
        }

        func send(_ request: HTTPRequest) async throws -> HTTPResponse {
            try handler(request)
        }

        func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
            HTTPResponse(statusCode: 200, body: Data())
        }

        func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
            HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
        }
    }

    @MainActor
    private func makeSession(
        language: FairyLanguagePreference = .en,
        transport: (any HTTPTransport)? = nil
    ) -> (AppSessionController, UserDefaults, String) {
        let suite = "com.eloxt.fairy.tests.v42.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(language)
        let resolvedTransport: any HTTPTransport = transport ?? MockConnectionsTransport { _ in
            HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            transport: resolvedTransport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        return (session, defaults, suite)
    }

    @MainActor
    private func pumpRunLoop(_ seconds: TimeInterval = 0.08) {
        RunLoop.main.run(until: Date().addingTimeInterval(seconds))
    }

    @MainActor
    private func settleAsyncUI(_ milliseconds: UInt64 = 140) async {
        try? await Task.sleep(nanoseconds: milliseconds * 1_000_000)
        pumpRunLoop(0.06)
    }

    // MARK: - 1. Zero System Blue Leakage Across Native Controls (Light & Dark) + AccentColor High Contrast

    @MainActor
    func testZeroSystemBlueLeakAcrossNativeControlsInLightAndDark() throws {
        // Verify AccentColor.colorset includes High Contrast Light (#000000) & Dark (#FFFFFF).
        let accentURL = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // FairyMacTests
            .deletingLastPathComponent() // macos
            .appendingPathComponent("FairyMac/Resources/Assets.xcassets/AccentColor.colorset/Contents.json")
        let accentData = try Data(contentsOf: accentURL)
        let accentJSON = try XCTUnwrap(try JSONSerialization.jsonObject(with: accentData) as? [String: Any])
        let colors = try XCTUnwrap(accentJSON["colors"] as? [[String: Any]])
        XCTAssertGreaterThanOrEqual(colors.count, 4, "AccentColor.colorset must define standard + High Contrast Light & Dark")
        let hasHighContrast = colors.contains { entry in
            guard let appearances = entry["appearances"] as? [[String: String]] else { return false }
            return appearances.contains { $0["appearance"] == "contrast" && $0["value"] == "high" }
        }
        XCTAssertTrue(hasHighContrast, "AccentColor.colorset must include Increase Contrast (High Contrast) entries")

        let controlSample = VStack(alignment: .leading, spacing: 12) {
            Toggle("Enable Notifications", isOn: .constant(true))
                .toggleStyle(.switch)
                .controlSize(.small)

            Toggle("Allow similar this turn", isOn: .constant(true))
                .toggleStyle(.checkbox)

            Picker("Inspector Tab", selection: .constant(0)) {
                Text("Memory").tag(0)
                Text("Schedule").tag(1)
                Text("Settings").tag(2)
            }
            .pickerStyle(.segmented)
            .labelsHidden()

            Button(action: {}) {
                Text("Save Changes")
                    .fairyProminentButtonLabel()
                    .frame(maxWidth: .infinity)
            }
            .buttonStyle(.borderedProminent)
            .tint(FairyTheme.accentPrimary)
            .controlSize(.large)

            Button(action: {}) {
                Text("Disabled Action")
                    .fairyProminentButtonLabel()
                    .frame(maxWidth: .infinity)
            }
            .buttonStyle(.borderedProminent)
            .tint(FairyTheme.disabledButtonBackground)
            .controlSize(.large)
            .disabled(true)

            TextField("Search", text: .constant("Fairy monochrome"))
                .textFieldStyle(.roundedBorder)

            Form {
                Section("General") {
                    Toggle("Launch at Login", isOn: .constant(true))
                        .toggleStyle(.switch)
                }
            }
            .formStyle(.grouped)
            .scrollContentBackground(.hidden)
            .frame(height: 82)
        }
        .padding(16)
        .frame(width: 300, height: 360)
        .background(FairyTheme.surfaceCanvas)
        .fairyNativeAccentGuard()

        for dark in [false, true] {
            let appearanceName: NSAppearance.Name = dark ? .darkAqua : .aqua
            let window = ActiveKeyTestWindow(
                contentRect: NSRect(x: -2400, y: 200, width: 300, height: 360),
                styleMask: [.titled],
                backing: .buffered,
                defer: false
            )
            window.isReleasedWhenClosed = false
            window.appearance = NSAppearance(named: appearanceName)
            let host = NSHostingView(rootView: controlSample)
            host.frame = NSRect(x: 0, y: 0, width: 300, height: 360)
            window.contentView = host
            window.orderBack(nil)
            host.layoutSubtreeIfNeeded()
            if let textField = findFirstSubview(ofType: NSTextField.self, in: host, where: { $0.isEditable }) {
                window.makeFirstResponder(textField)
            }
            host.layoutSubtreeIfNeeded()
            window.displayIfNeeded()
            pumpRunLoop(0.08)

            let rep = try makeRetinaBitmapRep(for: host)
            let bgColor = resolveColor(FairyTheme.surfaceCanvasNS, dark: dark)
            let nonBackgroundPixels = countNonBackgroundPixels(in: rep, background: bgColor)
            XCTAssertGreaterThan(
                nonBackgroundPixels,
                500,
                "Expected active controls to render non-background pixels in \(dark ? "Dark" : "Light") mode"
            )
            let bluePixelCount = countSystemBluePixels(in: rep)
            XCTAssertEqual(
                bluePixelCount,
                0,
                "Expected 0 system-blue leak pixels in \(dark ? "Dark" : "Light") mode active native controls, found \(bluePixelCount)"
            )
            window.orderOut(nil)
            window.close()
        }

        // Verify token-level and real rendered bitmap pixel contrast (>= 4.5:1 WCAG AA)
        // for Light & Dark destructive prominent buttons and disabled prominent buttons.
        let darkProminentContrast = wcagContrastRatio(
            foreground: FairyTheme.accentTextNS,
            background: FairyTheme.accentPrimaryNS,
            dark: true
        )
        let lightProminentContrast = wcagContrastRatio(
            foreground: FairyTheme.accentTextNS,
            background: FairyTheme.accentPrimaryNS,
            dark: false
        )
        let lightDestructiveTokenContrast = wcagContrastRatio(
            foreground: .white,
            background: FairyTheme.destructiveButtonFillNS,
            dark: false
        )
        let darkDestructiveTokenContrast = wcagContrastRatio(
            foreground: .white,
            background: FairyTheme.destructiveButtonFillNS,
            dark: true
        )
        XCTAssertGreaterThanOrEqual(darkProminentContrast, 12.0, "Dark .borderedProminent (#141414 on #F2F2F2) must exceed 12:1 contrast")
        XCTAssertGreaterThanOrEqual(lightProminentContrast, 12.0, "Light .borderedProminent (#FFFFFF on #171717) must exceed 12:1 contrast")
        XCTAssertGreaterThanOrEqual(lightDestructiveTokenContrast, 4.5, "Light destructive prominent token must meet WCAG AA >= 4.5:1")
        XCTAssertGreaterThanOrEqual(darkDestructiveTokenContrast, 4.5, "Dark destructive prominent token must meet WCAG AA >= 4.5:1")

        // Real rendered bitmap pixel contrast for destructive & disabled .borderedProminent in active Light & Dark windows.
        for dark in [false, true] {
            let destructiveContrast = try measureRenderedProminentButtonContrast(
                title: "Delete Permanently",
                tint: FairyTheme.destructiveButtonFill,
                isDestructive: true,
                isDisabled: false,
                dark: dark
            )
            XCTAssertGreaterThanOrEqual(
                destructiveContrast,
                4.5,
                "Rendered \(dark ? "Dark" : "Light") destructive .borderedProminent pixel contrast must be >= 4.5:1 (measured \(String(format: "%.2f", destructiveContrast)):1)"
            )

            let disabledContrast = try measureRenderedProminentButtonContrast(
                title: "Sign In",
                tint: FairyTheme.disabledButtonBackground,
                isDestructive: false,
                isDisabled: true,
                dark: dark
            )
            XCTAssertGreaterThanOrEqual(
                disabledContrast,
                4.5,
                "Rendered \(dark ? "Dark" : "Light") disabled .borderedProminent pixel contrast must be >= 4.5:1 (measured \(String(format: "%.2f", disabledContrast)):1)"
            )
        }
    }

    // MARK: - 2. Zero Outer Focus Halo on Composer & Zero Outer Borders on Bubbles / Capsules / Panels

    @MainActor
    func testComposerHasZeroFocusHaloAndBubbleHasZeroOuterBorder() {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        // ComposerContainerView: maxDockWidth == 720, zero CAShapeLayer halo/border sublayers, 0.5pt border unfocused & focused.
        XCTAssertEqual(ComposerContainerView.maxDockWidth, 720)
        let composer = ComposerContainerView(session: session)
        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 760, height: 220),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.contentView = composer
        window.contentView?.layoutSubtreeIfNeeded()

        let shapeSublayersInComposer = (composer.layer?.sublayers ?? []).filter { $0 is CAShapeLayer }
        let shapeSublayersInDock = (composer.dockSurfaceForTesting.layer?.sublayers ?? []).filter { $0 is CAShapeLayer }
        XCTAssertTrue(shapeSublayersInComposer.isEmpty, "ComposerContainerView must have 0 CAShapeLayer focus halo/border layers")
        XCTAssertTrue(shapeSublayersInDock.isEmpty, "Composer dock surface must have 0 CAShapeLayer focus halo/border layers")
        XCTAssertEqual(composer.dockSurfaceForTesting.layer?.borderWidth ?? -1, 0.5, accuracy: 0.01)

        // Focus composer -> still 0.5pt border width (subtle border color lift only, zero outer halo).
        composer.textView.onFocusChanged?(true)
        XCTAssertEqual(composer.dockSurfaceForTesting.layer?.borderWidth ?? -1, 0.5, accuracy: 0.01)
        window.close()

        // AssistantBubbleRowView: borderless outer bubble container (`borderWidth == 0`).
        let bubble = AssistantBubbleRowView(session: session)
        bubble.configure(messageID: "m-borderless", markdown: "Native borderless **assistant** reply.", isStreaming: false, maxWidth: 520, onAsyncRelayout: {})
        XCTAssertEqual(bubble.bubbleContainerForTesting.layer?.borderWidth ?? -1, 0, accuracy: 0.001)

        // FloatingBotCapsuleView: borderless floating capsule (`borderWidth == 0`).
        let workspace = WorkspaceStore(session: session, defaults: defaults)
        let chatPane = ChatSplitPaneController(session: session, workspaceStore: workspace)
        chatPane.loadView()
        XCTAssertEqual(chatPane.botCapsuleSolidSurfaceForTesting.layer?.borderWidth ?? -1, 0, accuracy: 0.001)

        // QuickChatGlassContainerView: borderless glass surface (`borderWidth == 0`).
        let quickChatGlass = QuickChatGlassContainerView(frame: NSRect(x: 0, y: 0, width: 600, height: 116))
        XCTAssertEqual(quickChatGlass.layer?.borderWidth ?? -1, 0, accuracy: 0.001)

        // SpotlightSearchPanel: borderless popover surface (`borderWidth == 0`).
        let spotlight = SpotlightSearchPanel(session: session, workspace: workspace)
        XCTAssertEqual(spotlight.window?.contentView?.layer?.borderWidth ?? -1, 0, accuracy: 0.001)
        spotlight.dismiss()
    }

    // MARK: - 3. Non-Modal NSToolbar(.preference) Settings Window, Top-Left Anchor Resize & Hot-Switch

    @MainActor
    func testSettingsWindowNonModalToolbarAndTopLeftAnchorResize() throws {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let shortcuts = ShortcutCoordinator(defaults: defaults)
        let perms = LocalPermissionsStore(userID: "u-v42-set", defaults: defaults)
        let settingsWC = SettingsWindowController(
            session: session,
            shortcutCoordinator: shortcuts,
            permissionsStore: perms
        )
        settingsWC.screenVisibleFrameOverrideForTesting = CGRect(x: 0, y: 0, width: 1440, height: 900)
        let win = try XCTUnwrap(settingsWC.window)
        win.setFrameTopLeftPoint(NSPoint(x: 160, y: 780))
        win.orderBack(nil)
        pumpRunLoop(0.05)

        XCTAssertEqual(win.toolbarStyle, .preference)
        XCTAssertEqual(win.titleVisibility, .visible)
        XCTAssertFalse(win.titlebarAppearsTransparent)
        XCTAssertNil(win.sheetParent, "Settings window must be non-modal")
        XCTAssertNil(NSApp.modalWindow, "Settings window must not run modal")
        XCTAssertEqual(settingsWC.rootViewMountCountForTesting, 1)

        let toolbar = try XCTUnwrap(win.toolbar)
        XCTAssertEqual(toolbar.items.count, 5)
        XCTAssertEqual(SettingsWindowController.windowWidth, 560)

        // Switch across all 5 tabs: width remains 560pt, height within [320, 680], top-left anchor maxY drift < 0.5pt.
        let initialTopY = win.frame.maxY
        let initialMinX = win.frame.minX
        for tab in SettingsTab.allCases {
            settingsWC.selectTab(tab, animated: false)
            pumpRunLoop(0.04)
            let contentSize = win.contentRect(forFrameRect: win.frame).size
            XCTAssertEqual(contentSize.width, 560, accuracy: 0.5, "Tab \(tab.rawValue) must keep fixed 560pt width")
            XCTAssertGreaterThanOrEqual(contentSize.height, SettingsWindowController.minContentHeight)
            XCTAssertLessThanOrEqual(contentSize.height, SettingsWindowController.maxContentHeight)
            XCTAssertEqual(win.frame.maxY, initialTopY, accuracy: 0.5, "Tab \(tab.rawValue) must preserve top-left maxY anchor")
            XCTAssertEqual(win.frame.minX, initialMinX, accuracy: 0.5, "Tab \(tab.rawValue) must preserve minX anchor")
            XCTAssertEqual(toolbar.selectedItemIdentifier, tab.toolbarItemIdentifier)
            XCTAssertEqual(win.title, session.languageCoordinator.localized(tab.titleKey))
        }

        // [P1-3] Reopening preserves user-moved origin instead of re-centering relative to hostWindow.
        let hostWin = NSWindow(
            contentRect: NSRect(x: 600, y: 200, width: 800, height: 600),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        hostWin.isReleasedWhenClosed = false
        defer { hostWin.close() }
        settingsWC.prepareForPresentation(initialTab: .general, relativeTo: hostWin)
        let userMovedOrigin = NSPoint(x: 210, y: 340)
        win.setFrameOrigin(userMovedOrigin)
        settingsWC.windowDidMove(Notification(name: NSWindow.didMoveNotification, object: win))
        let movedTopY = win.frame.maxY
        settingsWC.closeWindow()
        settingsWC.prepareForPresentation(initialTab: .general, relativeTo: hostWin)
        XCTAssertEqual(win.frame.origin.x, userMovedOrigin.x, accuracy: 1.0, "Reopening Settings must preserve user-moved X")
        XCTAssertEqual(win.frame.maxY, movedTopY, accuracy: 1.0, "Reopening Settings must preserve user-moved top Y")

        // [P1-3] Expanding from General (460pt) to Permissions (640pt) near bottom of visibleFrame clamps minY >= visibleFrame.minY.
        let constrainedScreen = CGRect(x: 0, y: 40, width: 1440, height: 820)
        settingsWC.screenVisibleFrameOverrideForTesting = constrainedScreen
        settingsWC.selectTab(.general, animated: false)
        win.setFrameOrigin(NSPoint(x: 160, y: 60))
        settingsWC.selectTab(.permissions, animated: false)
        XCTAssertGreaterThanOrEqual(
            win.frame.minY,
            constrainedScreen.minY - 0.5,
            "Expanding to Permissions near bottom of screen must clamp inside visibleFrame.minY"
        )
        XCTAssertLessThanOrEqual(
            win.frame.maxY,
            constrainedScreen.maxY + 0.5,
            "Clamped Settings window must stay inside visibleFrame.maxY"
        )

        // [P2-R2-2] Ultra-short screen (visible.height < targetFrameSize.height) clamps height and keeps titlebar inside visible.maxY.
        let ultraShortVisible = CGRect(x: 0, y: 40, width: 1440, height: 400)
        let ultraShortClamped = SettingsWindowController.clampedTopLeftAnchoredFrame(
            oldFrame: NSRect(x: 160, y: 120, width: 560, height: 320),
            targetFrameSize: NSSize(width: 560, height: 620),
            visibleFrame: ultraShortVisible
        )
        XCTAssertLessThanOrEqual(ultraShortClamped.height, ultraShortVisible.height)
        XCTAssertLessThanOrEqual(ultraShortClamped.maxY, ultraShortVisible.maxY)
        XCTAssertGreaterThanOrEqual(ultraShortClamped.minY, ultraShortVisible.minY)

        // [P1-5] Zero-restart bilingual hot-switch updates window.title & all 5 toolbar items WITHOUT remounting rootView.
        settingsWC.selectTab(.account, animated: false)
        XCTAssertEqual(win.title, "Account")
        session.languageCoordinator.setPreference(.zhCN)
        XCTAssertTrue(FairyL10n.containsHan(win.title))
        for item in toolbar.items {
            XCTAssertTrue(FairyL10n.containsHan(item.label))
        }
        XCTAssertEqual(settingsWC.rootViewMountCountForTesting, 1, "Bilingual hot-switch must never recreate hostingController.rootView")
        session.languageCoordinator.setPreference(.en)
        XCTAssertEqual(win.title, "Account")
        XCTAssertEqual(toolbar.items.map(\.label), ["General", "Account", "Memory", "Usage", "Permissions"])
        XCTAssertEqual(settingsWC.rootViewMountCountForTesting, 1)

        // [P1-5] Static guard: zero app-modal NSOpenPanel.runModal() calls anywhere under Settings/.
        let settingsDir = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("FairyMac/Settings")
        let settingsFiles = try FileManager.default.contentsOfDirectory(at: settingsDir, includingPropertiesForKeys: nil)
            .filter { $0.pathExtension == "swift" }
        XCTAssertFalse(settingsFiles.isEmpty)
        for fileURL in settingsFiles {
            let source = try String(contentsOf: fileURL, encoding: .utf8)
            XCTAssertFalse(
                source.contains(".runModal()"),
                "Found forbidden app-modal .runModal() in \(fileURL.lastPathComponent); use beginSheetModal(for:)"
            )
        }

        // Unified Actions warning NSAlert preserves Cancel as default ("\r") focus.
        let alert = UnifiedActionsWarningAlertFactory.makeAlert(l10n: session.languageCoordinator)
        XCTAssertEqual(alert.buttons.first?.keyEquivalent, "\r")
        XCTAssertTrue(alert.buttons.last?.hasDestructiveAction == true)

        win.orderOut(nil)
        win.close()
    }

    // MARK: - 4. Inspector Avatar Picker NSPopover Shared Factory Inherits Anchor Effective Appearance

    @MainActor
    func testInspectorPopoverInheritsAnchorEffectiveAppearance() {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let bot = BotDTO(id: "b-pop", userID: "u-1", name: "Fairy", isDefault: true, createdAt: now, updatedAt: now)

        let lightAnchor = NSView(frame: NSRect(x: 0, y: 0, width: 44, height: 44))
        lightAnchor.appearance = NSAppearance(named: .aqua)
        let lightPopover = InspectorShellViewController.makeAvatarPickerPopover(
            anchorView: lightAnchor,
            bot: bot,
            l10n: session.languageCoordinator,
            animates: false,
            onConfirm: { _, _ in },
            onCancel: {}
        )
        XCTAssertEqual(lightPopover.appearance?.name, .aqua)

        let darkAnchor = NSView(frame: NSRect(x: 0, y: 0, width: 44, height: 44))
        darkAnchor.appearance = NSAppearance(named: .darkAqua)
        let darkPopover = InspectorShellViewController.makeAvatarPickerPopover(
            anchorView: darkAnchor,
            bot: bot,
            l10n: session.languageCoordinator,
            animates: false,
            onConfirm: { _, _ in },
            onCancel: {}
        )
        XCTAssertEqual(darkPopover.appearance?.name, .darkAqua)
    }

    // MARK: - 4b. [P1-R2-1] MemoryInspectorView Search Field in Form(.grouped) Keeps Prompt & Full Width

    @MainActor
    func testMemoryInspectorGroupedFormSearchFieldPreservesWidthPromptAndZeroBlue() throws {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let expectedPlaceholder = session.languageCoordinator.localized("memory.search_placeholder")
        XCTAssertFalse(expectedPlaceholder.isEmpty)

        let view = MemoryInspectorView(session: session, scope: .bot, botID: "b-narrow-search")
            .frame(width: 300, height: 420)
            .background(FairyTheme.surfaceInspector)

        let window = ActiveKeyTestWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 300, height: 420),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: .aqua)
        let host = NSHostingView(rootView: view)
        host.frame = NSRect(x: 0, y: 0, width: 300, height: 420)
        window.contentView = host
        window.orderBack(nil)
        host.layoutSubtreeIfNeeded()
        window.displayIfNeeded()
        pumpRunLoop(0.1)

        let searchField = try XCTUnwrap(
            findFirstSubview(ofType: NSTextField.self, in: host, where: { $0.isEditable }),
            "MemoryInspectorView must render an editable search NSTextField"
        )
        XCTAssertEqual(
            searchField.placeholderString,
            expectedPlaceholder,
            "Search field inside Form(.grouped) must preserve explicit localized prompt"
        )
        XCTAssertGreaterThanOrEqual(
            searchField.frame.width,
            160,
            "Search field inside 300pt narrow Inspector Form(.grouped) must not be squeezed by a left form label column (measured \(searchField.frame.width)pt)"
        )

        // Confirm Form(.grouped) did not synthesize a stray non-editable left label column with the placeholder text.
        let strayLabel = findFirstSubview(ofType: NSTextField.self, in: host) { field in
            !field.isEditable && field.stringValue == expectedPlaceholder
        }
        XCTAssertNil(strayLabel, "labelsHidden() must suppress Form(.grouped) left label column for search field")

        // Focus search field inside ActiveKeyTestWindow and confirm zero system-blue focus ring leakage.
        window.makeFirstResponder(searchField)
        host.layoutSubtreeIfNeeded()
        window.displayIfNeeded()
        pumpRunLoop(0.08)
        let rep = try makeRetinaBitmapRep(for: host)
        XCTAssertEqual(
            countSystemBluePixels(in: rep),
            0,
            "Focused MemoryInspectorView search field must have 0 system-blue leak pixels"
        )

        window.orderOut(nil)
        window.close()
    }

    // MARK: - 5. Capture All 12 @2x HIG Visual Proofs (Env-Gated, Zero Focus Steal, Zero XCTSkip)

    @MainActor
    func testCaptureV42HIGVisualProofs() async throws {
        let capturePath = ProcessInfo.processInfo.environment["TEST_RUNNER_FAIRY_CAPTURE_V42_HIG_DIR"]
            ?? ProcessInfo.processInfo.environment["FAIRY_CAPTURE_V42_HIG_DIR"]
        guard let capturePath, !capturePath.isEmpty else {
            return
        }

        let dirURL = URL(fileURLWithPath: capturePath, isDirectory: true)
        try FileManager.default.createDirectory(at: dirURL, withIntermediateDirectories: true)

        let now = Date()
        let iso = ISO8601DateFormatter().string(from: now)
        let connectionsJSON = """
        {
          "data": {
            "oauth_connectors": [
              {
                "app_id": "app-github",
                "source_key": "oauth:github",
                "name": "GitHub",
                "description": "Issues, pull requests, and repository search",
                "icon": "link",
                "color": "#171717",
                "allow_private_ip": false,
                "force_read_only": true,
                "status": "connected",
                "account_label": "octocat@github.com",
                "tool_count": 12
              },
              {
                "app_id": "app-linear",
                "source_key": "oauth:linear",
                "name": "Linear",
                "description": "Track engineering issues and project milestones",
                "icon": "bolt",
                "color": "#5E6AD2",
                "allow_private_ip": false,
                "force_read_only": false,
                "status": "disconnected",
                "tool_count": 8
              }
            ],
            "shared_mcp_servers": [
              {
                "id": "mcp-shared-1",
                "scope": "global",
                "name": "Docs Knowledge Base",
                "description": "Internal engineering RFCs and API specs",
                "endpoint_url": "https://docs.internal.example/mcp",
                "transport": "streamable_http",
                "allow_private_ip": false,
                "auth_type": "none",
                "has_auth_secret": false,
                "force_read_only": true,
                "is_enabled": true,
                "user_enabled": true,
                "tool_count": 6,
                "created_at": "\(iso)",
                "updated_at": "\(iso)"
              }
            ],
            "personal_mcp_servers": [
              {
                "id": "mcp-personal-1",
                "scope": "user",
                "name": "Local Postgres Explorer",
                "description": "Read-only schema inspection",
                "endpoint_url": "https://db.local.example/mcp",
                "transport": "streamable_http",
                "allow_private_ip": true,
                "auth_type": "bearer",
                "has_auth_secret": true,
                "force_read_only": true,
                "is_enabled": true,
                "tool_count": 4,
                "created_at": "\(iso)",
                "updated_at": "\(iso)"
              }
            ],
            "personal_policy": {
              "allow_personal_mcp": true,
              "max_per_user": 5
            },
            "total_personal_mcp_count": 1
          }
        }
        """

        let botSettingsConnectorsJSON = """
        {
          "data": {
            "bot_id": "bot-fairy",
            "connectors": [
              {
                "source_key": "oauth:github",
                "kind": "oauth",
                "display_name": "GitHub",
                "account_label": "octocat@github.com",
                "is_enabled": true
              },
              {
                "source_key": "shared:docs",
                "kind": "mcp_global",
                "display_name": "Docs Knowledge Base",
                "is_enabled": true
              }
            ]
          }
        }
        """

        let botSettingsMCPJSON = """
        {
          "data": {
            "bot_id": "bot-fairy",
            "personal_policy": {
              "allow_personal_mcp": true,
              "max_per_user": 5
            },
            "total_personal_count": 1,
            "servers": [
              {
                "id": "bot-mcp-1",
                "scope": "bot",
                "name": "Design System Tokens",
                "description": "HIG token validator",
                "endpoint_url": "https://tokens.local.example/mcp",
                "transport": "streamable_http",
                "allow_private_ip": false,
                "auth_type": "none",
                "has_auth_secret": false,
                "force_read_only": true,
                "is_enabled": true,
                "tool_count": 3,
                "created_at": "\(iso)",
                "updated_at": "\(iso)"
              }
            ]
          }
        }
        """

        let user = UserDTO(
            id: "u-v42",
            email: "designer.hig@fairy.test",
            nickname: "Fairy Designer",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-v42",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-v42",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let transport = MockConnectionsTransport { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginData)
            }
            if req.url.path == "/v1/connections" {
                return HTTPResponse(statusCode: 200, body: Data(connectionsJSON.utf8))
            }
            if req.url.path.hasSuffix("/connectors") {
                return HTTPResponse(statusCode: 200, body: Data(botSettingsConnectorsJSON.utf8))
            }
            if req.url.path.hasSuffix("/mcp-servers") {
                return HTTPResponse(statusCode: 200, body: Data(botSettingsMCPJSON.utf8))
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }

        // --- 10 & 11: Login 480x600 Light & Dark ---
        let (authSession, authDefaults, authSuite) = makeSession(language: .en)
        defer { authDefaults.removePersistentDomain(forName: authSuite) }
        let authWC = AuthGateWindowController(session: authSession)
        let authWin = try XCTUnwrap(authWC.window)
        authWin.setFrame(NSRect(x: 120, y: 120, width: 480, height: 600), display: true)
        authWin.appearance = NSAppearance(named: .aqua)
        authWin.orderBack(nil)
        await settleAsyncUI(160)
        try captureWindow(authWin, to: dirURL.appendingPathComponent("10-login-480x600-light.png"))

        authWin.appearance = NSAppearance(named: .darkAqua)
        authWin.contentView?.v42RefreshAppearanceSubtree()
        await settleAsyncUI(160)
        try captureWindow(authWin, to: dirURL.appendingPathComponent("11-login-480x600-dark.png"))
        authWin.orderOut(nil)
        authWin.close()

        // --- Main Authenticated Session ---
        let (session, defaults, suite) = makeSession(language: .en, transport: transport)
        defer { defaults.removePersistentDomain(forName: suite) }
        try await session.login(email: "designer.hig@fairy.test", password: "password123")

        let botFairy = BotDTO(
            id: "bot-fairy",
            userID: "u-v42",
            name: "Fairy",
            avatarIcon: "cat",
            avatarColor: "slate",
            sortOrder: 0,
            pinnedOrder: 0,
            isPinned: true,
            isDefault: true,
            lastMessageAt: now,
            lastMessagePreview: "Native macOS HIG V2.0 layout ready.",
            unreadCount: 0,
            createdAt: now.addingTimeInterval(-3600),
            updatedAt: now
        )
        let botDesign = BotDTO(
            id: "bot-design",
            userID: "u-v42",
            name: "Design Critic",
            avatarIcon: "star",
            avatarColor: "indigo",
            sortOrder: 1,
            pinnedOrder: 1,
            isPinned: true,
            isDefault: false,
            lastMessageAt: now.addingTimeInterval(-300),
            lastMessagePreview: "Checked Dark mode monochrome switches.",
            unreadCount: 2,
            createdAt: now.addingTimeInterval(-7200),
            updatedAt: now.addingTimeInterval(-300)
        )
        let botOps = BotDTO(
            id: "bot-ops",
            userID: "u-v42",
            name: "Release Ops",
            avatarIcon: "bolt",
            avatarColor: "emerald",
            sortOrder: 2,
            pinnedOrder: 0,
            isPinned: false,
            isDefault: false,
            lastMessageAt: now.addingTimeInterval(-900),
            lastMessagePreview: "Universal arm64 + x86_64 archive clean.",
            unreadCount: 0,
            createdAt: now.addingTimeInterval(-9600),
            updatedAt: now.addingTimeInterval(-900)
        )

        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [botFairy, botDesign, botOps], selectedBotID: botFairy.id)

        let sampleApproval = ToolApprovalDTO(
            id: "appr-v42-1",
            botID: botFairy.id,
            messageID: "m-v42-2",
            toolName: "local_file_write",
            humanTitle: "Write HIG compliance checklist",
            humanFields: [
                ToolApprovalFieldDTO(label: "Path", value: "macos/FairyMac/Theme/FairyTheme.swift")
            ],
            riskLevel: .write,
            status: .pending,
            createdAt: now.addingTimeInterval(-180),
            updatedAt: now.addingTimeInterval(-180)
        )

        let richMessages: [MessageDTO] = [
            MessageDTO(
                id: "m-v42-1",
                botID: botFairy.id,
                userID: "u-v42",
                seq: 1,
                role: .user,
                content: "Can you summarize the FairyMac V4.2 native HIG V2.0 improvements?",
                status: .completed,
                createdAt: now.addingTimeInterval(-240),
                updatedAt: now.addingTimeInterval(-240)
            ),
            MessageDTO(
                id: "m-v42-2",
                botID: botFairy.id,
                userID: "u-v42",
                seq: 2,
                role: .assistant,
                content: """
                Here is the V4.2 native AppKit & SwiftUI summary:

                | Surface | Native Control | Visual Result |
                | --- | --- | --- |
                | Inspector | `Picker(.segmented)` | Zero hand-drawn pill chrome |
                | Settings | `NSToolbar(.preference)` | Classic `560pt` top-left resize |
                | Composer | Subtle `0.5pt` lift | Zero outer focus halo |

                ```swift
                Form {
                    Section("General") {
                        Toggle("Launch at Login", isOn: $launchAtLogin)
                    }
                }
                .formStyle(.grouped)
                .fairyNativeAccentGuard()
                ```
                """,
                status: .completed,
                approvals: [sampleApproval],
                createdAt: now.addingTimeInterval(-180),
                updatedAt: now.addingTimeInterval(-180)
            ),
        ]
        let fairyThread = workspace.threadStore.state(for: botFairy.id)
        let ticket = fairyThread.ledger.issueFetchTicket()
        fairyThread.ledger.applySnapshot(richMessages, ticket: ticket, hasMoreBefore: false)
        fairyThread.hasLoadedInitial = true
        fairyThread.draftText = ""
        fairyThread.bumpVersion()

        let mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
        let mainWin = try XCTUnwrap(mainWC.window)
        defer { mainWC.tearDownWorkspace() }

        // --- 01: Main 3-Column Light (264pt sidebar + borderless bubble + V4.1 MarkdownView + inline Inspector Settings Form) ---
        mainWin.setFrame(NSRect(x: 80, y: 100, width: 1280, height: 800), display: true)
        mainWin.appearance = NSAppearance(named: .aqua)
        mainWin.orderBack(nil)
        mainWC.splitViewController.inspectorViewController.selectSegment(.settings)
        mainWC.splitViewController.setInspectorOpen(true)
        await settleAsyncUI(260)
        try captureWindow(mainWin, to: dirURL.appendingPathComponent("01-main-3col-light.png"))

        // --- 02: Main 3-Column Dark (#161618 sidebar, #141414 canvas, #1C1C1E Inspector, native switches) ---
        mainWin.appearance = NSAppearance(named: .darkAqua)
        mainWin.contentView?.v42RefreshAppearanceSubtree()
        await settleAsyncUI(220)
        try captureWindow(mainWin, to: dirURL.appendingPathComponent("02-main-3col-dark.png"))

        // --- 03 & 04: Composer Focused Light & Dark (subtle 0.5pt border lift, 0 outer halo) ---
        mainWC.splitViewController.setInspectorOpen(false)
        fairyThread.draftText = "Reviewing subtle neutral border lift with zero focus halo in Light and Dark mode.\nSecond line confirms crisp vertical breathing room."
        fairyThread.bumpVersion()
        mainWC.splitViewController.chatPaneController.composerView.textView.onFocusChanged?(true)

        mainWin.appearance = NSAppearance(named: .aqua)
        mainWin.contentView?.v42RefreshAppearanceSubtree()
        await settleAsyncUI(180)
        try captureWindow(mainWin, to: dirURL.appendingPathComponent("03-composer-focused-light.png"))

        mainWin.appearance = NSAppearance(named: .darkAqua)
        mainWin.contentView?.v42RefreshAppearanceSubtree()
        mainWC.splitViewController.chatPaneController.composerView.textView.onFocusChanged?(true)
        await settleAsyncUI(180)
        try captureWindow(mainWin, to: dirURL.appendingPathComponent("04-composer-focused-dark.png"))

        // Clear draft for narrow proofs.
        fairyThread.draftText = ""
        fairyThread.bumpVersion()
        mainWC.splitViewController.chatPaneController.composerView.textView.onFocusChanged?(false)

        // --- 05: Narrow 900x720 Light — 92pt Narrow Sidebar Rail + Inline Inspector ---
        mainWin.appearance = NSAppearance(named: .aqua)
        mainWin.contentView?.v42RefreshAppearanceSubtree()
        mainWin.setFrame(NSRect(x: 80, y: 120, width: 900, height: 720), display: true)
        mainWC.splitViewController.toggleSidebar()
        await settleAsyncUI(260)
        mainWC.splitViewController.inspectorViewController.selectSegment(.settings)
        mainWC.splitViewController.setInspectorOpen(true)
        await settleAsyncUI(200)
        try captureWindow(mainWin, to: dirURL.appendingPathComponent("05-narrow-92pt-rail-and-drawer-light.png"))

        // --- 06: Narrow 900x720 Dark — Inline Inspector ---
        mainWin.appearance = NSAppearance(named: .darkAqua)
        mainWin.contentView?.v42RefreshAppearanceSubtree()
        await settleAsyncUI(200)
        try captureWindow(mainWin, to: dirURL.appendingPathComponent("06-narrow-overlay-drawer-dark.png"))

        mainWC.splitViewController.setInspectorOpen(false)
        mainWC.splitViewController.toggleSidebar()
        mainWin.orderOut(nil)

        // --- 07 & 08: Non-Modal NSToolbar Settings Window (General Light & Permissions Dark) ---
        let shortcuts = ShortcutCoordinator(defaults: defaults)
        let perms = LocalPermissionsStore(userID: "u-v42", defaults: defaults)
        let settingsWC = SettingsWindowController(
            session: session,
            shortcutCoordinator: shortcuts,
            permissionsStore: perms
        )
        let settingsWin = try XCTUnwrap(settingsWC.window)
        settingsWin.setFrameTopLeftPoint(NSPoint(x: 160, y: 780))
        settingsWin.appearance = NSAppearance(named: .aqua)
        settingsWC.selectTab(.general, animated: false)
        settingsWin.orderBack(nil)
        await settleAsyncUI(180)
        try captureWindow(settingsWin, to: dirURL.appendingPathComponent("07-settings-general-toolbar-light.png"))

        settingsWin.appearance = NSAppearance(named: .darkAqua)
        settingsWC.selectTab(.permissions, animated: false)
        settingsWin.contentView?.v42RefreshAppearanceSubtree()
        await settleAsyncUI(180)
        try captureWindow(settingsWin, to: dirURL.appendingPathComponent("08-settings-permissions-toolbar-dark.png"))
        settingsWin.orderOut(nil)
        settingsWin.close()

        // --- 09: Dark Inspector Avatar Picker Popover Explicitly Inheriting .darkAqua ---
        let darkInspectorWin = NSWindow(
            contentRect: NSRect(x: 180, y: 200, width: 360, height: 280),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        darkInspectorWin.isReleasedWhenClosed = false
        darkInspectorWin.title = "Inspector Avatar Picker (Dark)"
        darkInspectorWin.appearance = NSAppearance(named: .darkAqua)
        let darkAnchor = NSView(frame: NSRect(x: 0, y: 0, width: 360, height: 280))
        darkAnchor.wantsLayer = true
        darkAnchor.appearance = NSAppearance(named: .darkAqua)
        darkAnchor.effectiveAppearance.performAsCurrentDrawingAppearance {
            darkAnchor.layer?.backgroundColor = FairyTheme.surfaceInspectorNS.cgColor
        }
        let darkPopover = InspectorShellViewController.makeAvatarPickerPopover(
            anchorView: darkAnchor,
            bot: botFairy,
            l10n: session.languageCoordinator,
            animates: false,
            onConfirm: { _, _ in },
            onCancel: {}
        )
        XCTAssertEqual(darkPopover.appearance?.name, .darkAqua)
        if let popoverVC = darkPopover.contentViewController {
            let popContainer = NSView(frame: NSRect(x: 14, y: 24, width: 332, height: 232))
            popContainer.wantsLayer = true
            popContainer.appearance = darkPopover.appearance
            popContainer.layer?.cornerRadius = 12
            popContainer.layer?.cornerCurve = .continuous
            popContainer.layer?.masksToBounds = true
            popContainer.effectiveAppearance.performAsCurrentDrawingAppearance {
                popContainer.layer?.backgroundColor = FairyTheme.surfaceElevatedNS.cgColor
            }
            popoverVC.view.frame = popContainer.bounds
            popoverVC.view.appearance = darkPopover.appearance
            popContainer.addSubview(popoverVC.view)
            darkAnchor.addSubview(popContainer)
        }
        darkInspectorWin.contentView = darkAnchor
        darkInspectorWin.orderBack(nil)
        await settleAsyncUI(160)
        try captureWindow(darkInspectorWin, to: dirURL.appendingPathComponent("09-inspector-popover-dark.png"))
        darkInspectorWin.orderOut(nil)
        darkInspectorWin.close()

        // --- 12: Connections Modal (Native Grouped Form + Switches + Prominent CTA) ---
        let connectionsWC = ConnectionsModalController(session: session)
        let connectionsWin = try XCTUnwrap(connectionsWC.window)
        connectionsWin.setFrame(NSRect(x: 140, y: 120, width: 760, height: 640), display: true)
        connectionsWin.appearance = NSAppearance(named: .aqua)
        await connectionsWC.viewModel.loadOverview()
        connectionsWin.orderBack(nil)
        await settleAsyncUI(200)
        try captureWindow(connectionsWin, to: dirURL.appendingPathComponent("12-connections-and-cards-light.png"))
        connectionsWin.orderOut(nil)
        connectionsWC.closeModal()
    }

    // MARK: - Helpers

    @MainActor
    private func makeRetinaBitmapRep(for view: NSView) throws -> NSBitmapImageRep {
        let bounds = view.bounds
        let scale: CGFloat = 2.0
        let pixelW = max(1, Int((bounds.width * scale).rounded()))
        let pixelH = max(1, Int((bounds.height * scale).rounded()))
        let rep = try XCTUnwrap(
            NSBitmapImageRep(
                bitmapDataPlanes: nil,
                pixelsWide: pixelW,
                pixelsHigh: pixelH,
                bitsPerSample: 8,
                samplesPerPixel: 4,
                hasAlpha: true,
                isPlanar: false,
                colorSpaceName: .deviceRGB,
                bytesPerRow: 0,
                bitsPerPixel: 0
            )
        )
        rep.size = bounds.size
        view.cacheDisplay(in: bounds, to: rep)
        return rep
    }

    private func countSystemBluePixels(in rep: NSBitmapImageRep) -> Int {
        var count = 0
        for y in stride(from: 0, to: rep.pixelsHigh, by: 2) {
            for x in stride(from: 0, to: rep.pixelsWide, by: 2) {
                guard let c = rep.colorAt(x: x, y: y)?.usingColorSpace(.sRGB) else { continue }
                guard c.alphaComponent > 0.2 else { continue }
                let blueExcess = c.blueComponent - max(c.redComponent, c.greenComponent)
                if blueExcess > 0.12 {
                    count += 1
                }
            }
        }
        return count
    }

    private func resolveColor(_ color: NSColor, dark: Bool) -> NSColor {
        let appearance = NSAppearance(named: dark ? .darkAqua : .aqua)!
        var resolved = color
        appearance.performAsCurrentDrawingAppearance {
            resolved = color.usingColorSpace(.sRGB) ?? color
        }
        return resolved
    }

    private func countNonBackgroundPixels(in rep: NSBitmapImageRep, background: NSColor) -> Int {
        guard let bg = background.usingColorSpace(.sRGB) else { return 0 }
        var count = 0
        for y in stride(from: 0, to: rep.pixelsHigh, by: 2) {
            for x in stride(from: 0, to: rep.pixelsWide, by: 2) {
                guard let c = rep.colorAt(x: x, y: y)?.usingColorSpace(.sRGB) else { continue }
                let diff = abs(c.redComponent - bg.redComponent)
                    + abs(c.greenComponent - bg.greenComponent)
                    + abs(c.blueComponent - bg.blueComponent)
                if diff > 0.08 {
                    count += 1
                }
            }
        }
        return count
    }

    @MainActor
    private func findFirstSubview<T: NSView>(
        ofType type: T.Type,
        in root: NSView,
        where predicate: (T) -> Bool = { _ in true }
    ) -> T? {
        if let typed = root as? T, predicate(typed) {
            return typed
        }
        for sub in root.subviews {
            if let found = findFirstSubview(ofType: type, in: sub, where: predicate) {
                return found
            }
        }
        return nil
    }

    /// Renders a real SwiftUI `.borderedProminent` button inside an active headless `ActiveKeyTestWindow`
    /// (`isKeyWindow == true`, `orderBack(nil)`) and samples actual rendered bitmap pixels
    /// (interior bezel background vs foreground text glyph core) to compute true WCAG contrast.
    @MainActor
    private func measureRenderedProminentButtonContrast(
        title: String,
        tint: Color,
        isDestructive: Bool,
        isDisabled: Bool,
        dark: Bool
    ) throws -> Double {
        let content = VStack {
            Button(action: {}) {
                Text(title)
                    .font(FairyTheme.Typography.body14)
                    .fairyProminentButtonLabel(isDestructive: isDestructive)
                    .frame(maxWidth: .infinity)
            }
            .buttonStyle(.borderedProminent)
            .tint(tint)
            .controlSize(.large)
            .disabled(isDisabled)
            .frame(width: 240)
        }
        .frame(width: 280, height: 72)
        .background(FairyTheme.surfaceCanvas)
        .fairyNativeAccentGuard()

        let window = ActiveKeyTestWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 280, height: 72),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        let host = NSHostingView(rootView: content)
        host.frame = NSRect(x: 0, y: 0, width: 280, height: 72)
        window.contentView = host
        window.orderBack(nil)
        host.layoutSubtreeIfNeeded()
        window.displayIfNeeded()
        pumpRunLoop(0.08)

        let rep = try makeRetinaBitmapRep(for: host)
        window.orderOut(nil)
        window.close()

        // Button occupies centered 240pt inside 280pt (@2x => pixels x: 40..520, y: ~48..96).
        // Sample solid bezel interior on the left margin of the button (away from centered text).
        let midY = rep.pixelsHigh / 2
        var bezelLuminances: [Double] = []
        for y in (midY - 6)...(midY + 6) {
            for x in 68...96 {
                if let c = rep.colorAt(x: x, y: y)?.usingColorSpace(.sRGB) {
                    bezelLuminances.append(relativeLuminance(of: c))
                }
            }
        }
        XCTAssertFalse(bezelLuminances.isEmpty)
        bezelLuminances.sort()
        let bezelLum = bezelLuminances[bezelLuminances.count / 2]

        // Sample the centered text band to find glyph core pixels (max contrast against bezel).
        var glyphContrasts: [Double] = []
        for y in (midY - 14)...(midY + 14) {
            for x in (rep.pixelsWide / 2 - 140)...(rep.pixelsWide / 2 + 140) {
                guard let c = rep.colorAt(x: x, y: y)?.usingColorSpace(.sRGB) else { continue }
                let lum = relativeLuminance(of: c)
                let ratio = (max(lum, bezelLum) + 0.05) / (min(lum, bezelLum) + 0.05)
                if ratio > 1.2 {
                    glyphContrasts.append(ratio)
                }
            }
        }
        XCTAssertGreaterThan(glyphContrasts.count, 20, "Expected rendered text glyph pixels inside button")
        glyphContrasts.sort()
        // Use 90th percentile of foreground pixels to measure crisp glyph stroke centers (not anti-aliased fringes).
        let p90Index = min(glyphContrasts.count - 1, Int(Double(glyphContrasts.count) * 0.90))
        return glyphContrasts[p90Index]
    }

    private func wcagContrastRatio(foreground: NSColor, background: NSColor, dark: Bool) -> Double {
        let appearance = NSAppearance(named: dark ? .darkAqua : .aqua)!
        var l1 = 0.0
        var l2 = 0.0
        appearance.performAsCurrentDrawingAppearance {
            l1 = relativeLuminance(of: foreground)
            l2 = relativeLuminance(of: background)
        }
        let lighter = max(l1, l2)
        let darker = min(l1, l2)
        return (lighter + 0.05) / (darker + 0.05)
    }

    private func relativeLuminance(of color: NSColor) -> Double {
        guard let srgb = color.usingColorSpace(.sRGB) else { return 0 }
        func linearize(_ c: CGFloat) -> Double {
            let v = Double(c)
            return v <= 0.03928 ? (v / 12.92) : pow((v + 0.055) / 1.055, 2.4)
        }
        return 0.2126 * linearize(srgb.redComponent)
            + 0.7152 * linearize(srgb.greenComponent)
            + 0.0722 * linearize(srgb.blueComponent)
    }

    @MainActor
    func testR1P2_7_HasRenderableUIBlocksIgnoresUnknownAndPayloadlessBlocks() throws {
        let unknownOnly = try FairyJSON.decoder.decode(
            [UIBlockDTO].self,
            from: Data(#"[{"block_id":"b1","type":"todo","title":"Legacy Todo"}]"#.utf8)
        )
        XCTAssertFalse(MessageRichCardsStackView.hasRenderableUIBlocks(unknownOnly))
        XCTAssertFalse(MessageRichCardsStackView.hasRenderableUIBlocks(nil))
        XCTAssertFalse(MessageRichCardsStackView.hasRenderableUIBlocks([]))

        let chartWithoutPayload = try FairyJSON.decoder.decode(
            [UIBlockDTO].self,
            from: Data(#"[{"block_id":"b2","type":"chart","title":"Empty Chart"}]"#.utf8)
        )
        XCTAssertFalse(MessageRichCardsStackView.hasRenderableUIBlocks(chartWithoutPayload))

        let validChart = try FairyJSON.decoder.decode(
            [UIBlockDTO].self,
            from: Data(#"[{"block_id":"b3","type":"chart","title":"Revenue","chart":{"chart_type":"bar","title":"Revenue","labels":["Q1"],"series":[{"name":"ARR","values":[10]}]}}]"#.utf8)
        )
        XCTAssertTrue(MessageRichCardsStackView.hasRenderableUIBlocks(validChart))
    }

    @MainActor
    private func captureWindow(_ window: NSWindow, to url: URL) throws {
        window.contentView?.layoutSubtreeIfNeeded()
        window.displayIfNeeded()

        guard let captureView = window.contentView?.superview ?? window.contentView else {
            return XCTFail("Window has no renderable view for \(url.lastPathComponent)")
        }
        let rep = try makeRetinaBitmapRep(for: captureView)
        guard let pngData = rep.representation(using: .png, properties: [:]) else {
            return XCTFail("Failed to encode PNG for \(url.lastPathComponent)")
        }
        try pngData.write(to: url, options: .atomic)
        XCTAssertGreaterThan(pngData.count, 4_000, "Captured screenshot \(url.lastPathComponent) is unexpectedly small (\(pngData.count) bytes)")
    }
}

private extension NSView {
    func v42RefreshAppearanceSubtree() {
        viewDidChangeEffectiveAppearance()
        for sub in subviews {
            sub.v42RefreshAppearanceSubtree()
        }
    }
}
