import AppKit
import FairyCore
import SwiftUI

// MARK: - Floating 28pt Takeover Bar State

public enum BrowserHandoffBarMode: Sendable, Equatable {
    case controlling(siteHost: String?)
    case waitingHuman(handoffID: String, kind: BrowserHandoffKind, siteHost: String?)
}

// MARK: - SwiftUI 28pt Floating Bar View

/// Lightweight 28pt Monochrome pill bar floating over the managed browser session.
/// Zero system blue; adheres strictly to HIG V2.0 Monochrome tokens.
public struct BrowserHandoffBarView: View {
    public let mode: BrowserHandoffBarMode
    public let l10n: LanguageCoordinator
    public let onTakeOver: () -> Void
    public let onResume: () -> Void
    public let onCancel: () -> Void

    @Environment(\.colorScheme) private var colorScheme

    public init(
        mode: BrowserHandoffBarMode,
        l10n: LanguageCoordinator,
        onTakeOver: @escaping () -> Void = {},
        onResume: @escaping () -> Void = {},
        onCancel: @escaping () -> Void = {}
    ) {
        self.mode = mode
        self.l10n = l10n
        self.onTakeOver = onTakeOver
        self.onResume = onResume
        self.onCancel = onCancel
    }

    public var body: some View {
        let isDark = colorScheme == .dark

        HStack(spacing: 10) {
            Circle()
                .fill(statusIndicatorColor(isDark: isDark))
                .frame(width: 7, height: 7)

            Text(statusText)
                .font(.system(size: 11.5, weight: .medium))
                .foregroundStyle(isDark ? Color(white: 0.94) : Color(white: 0.12))
                .lineLimit(1)
                .truncationMode(.tail)

            Spacer(minLength: 8)

            switch mode {
            case .controlling:
                Button(action: onTakeOver) {
                    Text(l10n.localized("browser.bar.take_over"))
                        .font(.system(size: 11, weight: .semibold))
                        .foregroundStyle(isDark ? Color(white: 0.95) : Color(white: 0.10))
                        .padding(.horizontal, 10)
                        .frame(height: 20)
                        .background(
                            Capsule()
                                .fill(isDark ? Color.white.opacity(0.14) : Color.black.opacity(0.08))
                        )
                }
                .buttonStyle(.plain)

            case .waitingHuman:
                Button(action: onCancel) {
                    Text(l10n.localized("browser.bar.cancel"))
                        .font(.system(size: 11, weight: .medium))
                        .foregroundStyle(isDark ? Color(white: 0.72) : Color(white: 0.36))
                        .padding(.horizontal, 8)
                        .frame(height: 20)
                }
                .buttonStyle(.plain)

                Button(action: onResume) {
                    Text(l10n.localized("browser.bar.done_continue"))
                        .font(.system(size: 11, weight: .semibold))
                        .foregroundStyle(isDark ? Color(white: 0.08) : Color.white)
                        .padding(.horizontal, 10)
                        .frame(height: 20)
                        .background(
                            Capsule()
                                .fill(isDark ? Color(white: 0.95) : Color(white: 0.10))
                        )
                }
                .buttonStyle(.plain)
            }
        }
        .padding(.horizontal, 12)
        .frame(height: 28)
        .background(
            Capsule()
                .fill(isDark ? Color(white: 0.14) : Color(white: 0.98))
                .shadow(color: Color.black.opacity(isDark ? 0.45 : 0.12), radius: 8, y: 2)
        )
        .overlay(
            Capsule()
                .strokeBorder(isDark ? Color.white.opacity(0.14) : Color.black.opacity(0.10), lineWidth: 1)
        )
    }

    private func statusIndicatorColor(isDark: Bool) -> Color {
        switch mode {
        case .controlling:
            return FairyTheme.semanticSuccess
        case .waitingHuman:
            return FairyTheme.semanticWarning
        }
    }

    private var statusText: String {
        switch mode {
        case .controlling(let host):
            if let host, !host.isEmpty {
                return "\(l10n.localized("browser.bar.controlling")) · \(host)"
            }
            return l10n.localized("browser.bar.controlling")
        case .waitingHuman(_, let kind, let host):
            let kindTitle = FairyToolLocalizer.browserHandoffKindLabel(for: kind, locale: l10n.resolvedBundleCode)
            let waiting = l10n.localized("browser.handoff.status.waiting")
            if let host, !host.isEmpty {
                return "\(waiting) · \(kindTitle) · \(host)"
            }
            return "\(waiting) · \(kindTitle)"
        }
    }
}

// MARK: - Non-Activating 28pt Floating NSPanel Controller

/// Manages the lightweight 28pt floating takeover bar (`NSPanel`) positioned at the top center
/// of the active screen without stealing focus from the browser window.
@MainActor
public final class BrowserHandoffBarController {
    private let l10n: LanguageCoordinator
    private var panel: NSPanel?
    private var hostingView: NSHostingView<BrowserHandoffBarView>?
    private var currentMode: BrowserHandoffBarMode?
    private nonisolated(unsafe) var screenParametersObserver: NSObjectProtocol?

    public var onTakeOver: (() -> Void)?
    public var onResume: ((String) -> Void)?
    public var onCancel: ((String) -> Void)?

    public init(l10n: LanguageCoordinator = LanguageCoordinator()) {
        self.l10n = l10n
    }

    deinit {
        if let observer = screenParametersObserver {
            NotificationCenter.default.removeObserver(observer)
        }
    }

    public var isVisible: Bool {
        panel?.isVisible ?? false
    }

    public func show(mode: BrowserHandoffBarMode) {
        currentMode = mode
        let view = makeView(for: mode)
        installScreenParametersObserverIfNeeded()

        if let existingPanel = panel, let existingHost = hostingView {
            existingHost.rootView = view
            repositionPanel(existingPanel)
            existingPanel.orderFront(nil)
            return
        }

        let barSize = NSSize(width: 500, height: 28)
        let newPanel = NSPanel(
            contentRect: NSRect(origin: .zero, size: barSize),
            styleMask: [.nonactivatingPanel, .borderless],
            backing: .buffered,
            defer: false
        )
        newPanel.isFloatingPanel = true
        newPanel.level = .floating
        newPanel.backgroundColor = .clear
        newPanel.isOpaque = false
        newPanel.hasShadow = false
        newPanel.hidesOnDeactivate = false
        newPanel.becomesKeyOnlyIfNeeded = true
        newPanel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary]

        let host = NSHostingView(rootView: view)
        host.frame = NSRect(origin: .zero, size: barSize)
        newPanel.contentView = host

        repositionPanel(newPanel)

        self.panel = newPanel
        self.hostingView = host
        newPanel.orderFront(nil)
    }

    public func hide() {
        currentMode = nil
        if let observer = screenParametersObserver {
            NotificationCenter.default.removeObserver(observer)
            screenParametersObserver = nil
        }
        panel?.orderOut(nil)
        panel = nil
        hostingView = nil
    }

    private func installScreenParametersObserverIfNeeded() {
        guard screenParametersObserver == nil else { return }
        screenParametersObserver = NotificationCenter.default.addObserver(
            forName: NSApplication.didChangeScreenParametersNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                guard let self, let panel = self.panel else { return }
                self.repositionPanel(panel)
            }
        }
    }

    private func repositionPanel(_ targetPanel: NSPanel) {
        guard let screen = NSApp.keyWindow?.screen ?? NSScreen.main ?? NSScreen.screens.first else {
            return
        }
        let visible = screen.visibleFrame
        let barSize = targetPanel.frame.size
        let x = visible.midX - (barSize.width / 2.0)
        let y = visible.maxY - barSize.height - 10.0
        targetPanel.setFrameOrigin(NSPoint(x: x, y: y))
    }

    private func makeView(for mode: BrowserHandoffBarMode) -> BrowserHandoffBarView {
        BrowserHandoffBarView(
            mode: mode,
            l10n: l10n,
            onTakeOver: { [weak self] in
                self?.onTakeOver?()
            },
            onResume: { [weak self] in
                if case .waitingHuman(let handoffID, _, _) = mode {
                    self?.onResume?(handoffID)
                }
            },
            onCancel: { [weak self] in
                if case .waitingHuman(let handoffID, _, _) = mode {
                    self?.onCancel?(handoffID)
                }
            }
        )
    }
}
