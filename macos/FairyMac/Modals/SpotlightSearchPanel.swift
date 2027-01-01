import AppKit
import FairyCore
import Observation
import SwiftUI

/// Quick actions surfaced in Spotlight Search empty state and query results.
public enum SpotlightQuickActionKind: String, CaseIterable, Sendable, Equatable, Identifiable {
    case newAssistant
    case openConnections
    case openSettings
    case openAdminConsole

    public var id: String { rawValue }

    public var iconName: String {
        switch self {
        case .newAssistant: return "plus.circle"
        case .openConnections: return "square.grid.2x2"
        case .openSettings: return "gearshape"
        case .openAdminConsole: return "shield"
        }
    }

    public var titleKey: String {
        switch self {
        case .newAssistant: return "spotlight.action.new_assistant"
        case .openConnections: return "spotlight.action.connections"
        case .openSettings: return "spotlight.action.settings"
        case .openAdminConsole: return "spotlight.action.admin_console"
        }
    }

    public var shortcutHint: String? {
        switch self {
        case .newAssistant: return "⌘N"
        case .openSettings: return "⌘,"
        default: return nil
        }
    }
}

/// Flattened selectable Spotlight result item supporting keyboard arrows and `Cmd+1...Cmd+9`.
public enum SpotlightResultItem: Identifiable, Equatable, Sendable {
    case bot(BotDTO)
    case message(MessageSearchHitDTO)
    case quickAction(SpotlightQuickActionKind)

    public var id: String {
        switch self {
        case .bot(let bot): return "bot:\(bot.id)"
        case .message(let hit): return "msg:\(hit.message.id)"
        case .quickAction(let action): return "act:\(action.rawValue)"
        }
    }
}

/// Pure geometry helper for Spotlight panel positioning (`16%` from top, `min(620, winW - 32)` wide).
public enum SpotlightPanelLayout {
    public static let maxWidth: CGFloat = 620
    public static let inputHeight: CGFloat = 52
    public static let resultsHeight: CGFloat = 420
    public static let hintBarHeight: CGFloat = 28
    public static let totalHeight: CGFloat = inputHeight + resultsHeight + hintBarHeight // 500pt
    public static let minPanelHeight: CGFloat = 240
    public static let maxPanelHeight: CGFloat = 480
    public static let cornerRadius: CGFloat = 14
    public static let topOffsetRatio: CGFloat = 0.16

    /// Dynamically adapts Spotlight panel height to the actual result count, clamped to `[240, 480pt]`
    /// so sparse searches never display a large empty void below results.
    public static func adaptiveHeight(
        botCount: Int,
        messageCount: Int,
        actionCount: Int
    ) -> CGFloat {
        let chromeHeight = inputHeight + hintBarHeight + 2
        let totalItems = botCount + messageCount + actionCount
        guard totalItems > 0 else {
            return minPanelHeight
        }
        var sections = 0
        if botCount > 0 { sections += 1 }
        if messageCount > 0 { sections += 1 }
        if actionCount > 0 { sections += 1 }

        let contentHeight: CGFloat = 16
            + CGFloat(sections) * 28
            + CGFloat(botCount) * 52
            + CGFloat(messageCount) * 62
            + CGFloat(actionCount) * 40
        return min(maxPanelHeight, max(minPanelHeight, ceil(chromeHeight + contentHeight)))
    }

    public static func panelFrame(
        relativeTo hostFrame: CGRect,
        screenVisibleFrame: CGRect,
        height: CGFloat = totalHeight
    ) -> CGRect {
        let width = min(maxWidth, max(320, hostFrame.width - 32))
        let x = floor(hostFrame.midX - width * 0.5)
        // AppKit coordinates have origin at bottom-left, so 16% from top means top edge = maxY - height * 0.16.
        let desiredTopY = hostFrame.maxY - floor(hostFrame.height * topOffsetRatio)
        let rawY = desiredTopY - height
        let clampedX = min(max(screenVisibleFrame.minX + 12, x), max(screenVisibleFrame.minX + 12, screenVisibleFrame.maxX - width - 12))
        let clampedY = min(max(screenVisibleFrame.minY + 12, rawY), max(screenVisibleFrame.minY + 12, screenVisibleFrame.maxY - height - 12))
        return CGRect(x: clampedX, y: clampedY, width: width, height: height)
    }
}

/// `@MainActor @Observable` Spotlight search engine coordinating empty-state recent bots & quick actions,
/// local fuzzy bot matching, `200ms` debounced `/v1/search/messages`, keyboard selection, and `Cmd+1..9`.
@MainActor
@Observable
public final class SpotlightSearchEngine {
    public let session: AppSessionController
    public let workspace: WorkspaceStore
    public let debounceNanoseconds: UInt64

    public var query: String = ""
    public private(set) var botMatches: [BotDTO] = []
    public private(set) var messageHits: [MessageSearchHitDTO] = []
    public private(set) var quickActions: [SpotlightQuickActionKind] = []
    public private(set) var isSearchingMessages: Bool = false
    public var selectedIndex: Int = 0

    private var debounceTask: Task<Void, Never>?
    private var currentSearchSequence: UInt64 = 0

    public init(
        session: AppSessionController,
        workspace: WorkspaceStore,
        debounceNanoseconds: UInt64 = 200_000_000
    ) {
        self.session = session
        self.workspace = workspace
        self.debounceNanoseconds = debounceNanoseconds
        recomputeLocalResults()
    }

    public var flattenedItems: [SpotlightResultItem] {
        var result: [SpotlightResultItem] = []
        result.append(contentsOf: botMatches.map { .bot($0) })
        result.append(contentsOf: messageHits.map { .message($0) })
        result.append(contentsOf: quickActions.map { .quickAction($0) })
        return result
    }

    public var selectedItem: SpotlightResultItem? {
        let items = flattenedItems
        guard selectedIndex >= 0, selectedIndex < items.count else { return nil }
        return items[selectedIndex]
    }

    public func reset() {
        currentSearchSequence &+= 1
        debounceTask?.cancel()
        debounceTask = nil
        query = ""
        messageHits = []
        isSearchingMessages = false
        selectedIndex = 0
        recomputeLocalResults()
    }

    public func updateQuery(_ newQuery: String) {
        currentSearchSequence &+= 1
        let seq = currentSearchSequence
        query = newQuery
        selectedIndex = 0
        recomputeLocalResults()

        debounceTask?.cancel()
        let trimmed = newQuery.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            messageHits = []
            isSearchingMessages = false
            return
        }

        isSearchingMessages = true
        let delay = debounceNanoseconds
        debounceTask = Task { @MainActor [weak self] in
            if delay > 0 {
                try? await Task.sleep(nanoseconds: delay)
            }
            guard !Task.isCancelled, let self, self.currentSearchSequence == seq else { return }
            await self.performRemoteMessageSearch(query: trimmed, sequence: seq)
        }
    }

    public func moveSelection(delta: Int) {
        let count = flattenedItems.count
        guard count > 0 else {
            selectedIndex = 0
            return
        }
        selectedIndex = (selectedIndex + delta + count) % count
    }

    public func itemForQuickSelectDigit(_ digit: Int) -> SpotlightResultItem? {
        guard digit >= 1, digit <= 9 else { return nil }
        let idx = digit - 1
        let items = flattenedItems
        guard idx < items.count else { return nil }
        return items[idx]
    }

    public func recomputeLocalResults() {
        let trimmed = query.trimmingCharacters(in: .whitespacesAndNewlines)
        let l10n = session.languageCoordinator

        let availableActions: [SpotlightQuickActionKind] = workspace.isCurrentUserAdmin
            ? [.newAssistant, .openConnections, .openSettings, .openAdminConsole]
            : [.newAssistant, .openConnections, .openSettings]

        if trimmed.isEmpty {
            // Empty state: recent bots (sorted by lastMessageAt / pinned) + all available quick actions.
            botMatches = Array(
                workspace.bots.sorted { lhs, rhs in
                    if lhs.isPinned != rhs.isPinned { return lhs.isPinned && !rhs.isPinned }
                    let lDate = lhs.lastMessageAt ?? lhs.createdAt
                    let rDate = rhs.lastMessageAt ?? rhs.createdAt
                    return lDate > rDate
                }.prefix(6)
            )
            quickActions = availableActions
            clampSelectedIndex()
            return
        }

        botMatches = workspace.bots.filter { Self.fuzzyMatches(text: $0.name, query: trimmed) }
        quickActions = availableActions.filter { action in
            let title = l10n.localized(action.titleKey)
            return Self.fuzzyMatches(text: title, query: trimmed)
                || Self.fuzzyMatches(text: action.rawValue, query: trimmed)
        }
        clampSelectedIndex()
    }

    public func performRemoteMessageSearch(query trimmed: String, sequence: UInt64? = nil) async {
        let seq: UInt64
        if let sequence {
            seq = sequence
        } else {
            currentSearchSequence &+= 1
            seq = currentSearchSequence
            isSearchingMessages = true
        }

        guard let client = try? session.activeAPIClient() else {
            if self.currentSearchSequence == seq {
                isSearchingMessages = false
            }
            return
        }
        defer {
            if self.currentSearchSequence == seq {
                isSearchingMessages = false
            }
        }
        do {
            let resp = try await client.searchMessages(query: trimmed, limit: 20)
            guard self.currentSearchSequence == seq,
                  self.query.trimmingCharacters(in: .whitespacesAndNewlines) == trimmed else {
                return
            }
            self.messageHits = resp.hits
            clampSelectedIndex()
        } catch {
            if self.currentSearchSequence == seq,
               self.query.trimmingCharacters(in: .whitespacesAndNewlines) == trimmed {
                self.messageHits = []
            }
        }
    }

    private func clampSelectedIndex() {
        let count = flattenedItems.count
        if count == 0 {
            selectedIndex = 0
        } else if selectedIndex >= count {
            selectedIndex = count - 1
        }
    }

    /// Case-insensitive substring or ordered subsequence fuzzy match.
    public static func fuzzyMatches(text: String, query: String) -> Bool {
        let needle = query.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !needle.isEmpty else { return true }
        let haystack = text.lowercased()
        if haystack.contains(needle) {
            return true
        }
        var searchIdx = haystack.startIndex
        for ch in needle {
            guard let found = haystack[searchIdx...].firstIndex(of: ch) else {
                return false
            }
            searchIdx = haystack.index(after: found)
        }
        return true
    }

    /// Formats message search hit sender metadata distinguishing user-authored messages (`{bot} · You`, localized)
    /// from assistant replies (`{bot}`), falling back cleanly to `"You"` / localized equivalent when `botName` is empty.
    public static func senderTitle(for hit: MessageSearchHitDTO, l10n: LanguageCoordinator) -> String {
        let trimmedBot = hit.botName.trimmingCharacters(in: .whitespacesAndNewlines)
        if hit.message.role == .user {
            if trimmedBot.isEmpty {
                return l10n.localized("spotlight.sender.user_only")
            }
            return l10n.localized("spotlight.sender.user_format", args: ["bot": trimmedBot])
        }
        return trimmedBot
    }

    /// Produces a cleaned plain-text snippet (via `PreviewMarkdownStripper`) with bold highlight
    /// spans matching the user's query.
    public static func highlightedSnippet(raw: String, query: String) -> AttributedString {
        let stripped = PreviewMarkdownStripper.strip(raw)
        var attributed = AttributedString(stripped)
        let needle = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !needle.isEmpty else { return attributed }

        var searchRange = attributed.startIndex..<attributed.endIndex
        while let found = attributed[searchRange].range(of: needle, options: [.caseInsensitive, .diacriticInsensitive]) {
            attributed[found].font = FairyTheme.Typography.caption12Medium
            attributed[found].foregroundColor = FairyTheme.inkPrimary
            attributed[found].backgroundColor = FairyTheme.inkFillSelected
            searchRange = found.upperBound..<attributed.endIndex
        }
        return attributed
    }
}

/// Floating Spotlight-style global search panel (`Cmd+K` / `Cmd+Shift+F` / Sidebar search icon).
/// Never expands the `92pt` narrow sidebar rail.
@MainActor
public final class SpotlightSearchPanel: NSWindowController, NSWindowDelegate {
    public let session: AppSessionController
    public let workspace: WorkspaceStore
    public let engine: SpotlightSearchEngine

    public var onSelectBot: ((String) -> Void)?
    public var onSelectMessage: ((String, String, Int64) -> Void)?
    public var onTriggerQuickAction: ((SpotlightQuickActionKind) -> Void)?

    private let effectView = NSVisualEffectView()
    private let solidFallbackView = NSView()
    private var glassEffectView: NSView?
    private let hostingController: NSHostingController<SpotlightPanelRootView>
    private weak var searchTextField: NSTextField?
    private var lastHostFrame: CGRect?
    private var lastScreenVisibleFrame: CGRect?
    private var focusRequestToken: Int = 0
    private nonisolated let languageCoordinator: LanguageCoordinator
    private nonisolated(unsafe) var languageObserverID: UUID?
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

    public init(session: AppSessionController, workspace: WorkspaceStore) {
        self.session = session
        self.workspace = workspace
        self.languageCoordinator = session.languageCoordinator
        self.engine = SpotlightSearchEngine(session: session, workspace: workspace)

        let initialHeight = SpotlightPanelLayout.adaptiveHeight(
            botCount: engine.botMatches.count,
            messageCount: engine.messageHits.count,
            actionCount: engine.quickActions.count
        )
        let panel = SpotlightFloatingPanel(
            contentRect: NSRect(x: 0, y: 0, width: SpotlightPanelLayout.maxWidth, height: initialHeight),
            styleMask: [.borderless, .nonactivatingPanel],
            backing: .buffered,
            defer: false
        )
        panel.isFloatingPanel = true
        panel.level = .floating
        panel.isOpaque = false
        panel.backgroundColor = .clear
        panel.hasShadow = true
        panel.hidesOnDeactivate = true
        panel.collectionBehavior = [.moveToActiveSpace, .fullScreenAuxiliary]

        let rootView = SpotlightPanelRootView(
            session: session,
            engine: engine,
            focusRequestToken: 0,
            onTextFieldReady: { _ in },
            onCommitItem: { _ in },
            onDismiss: {},
            onContentSignatureChanged: {}
        )
        let hosting = NSHostingController(rootView: rootView)
        hosting.sizingOptions = []
        hosting.safeAreaRegions = []
        self.hostingController = hosting

        super.init(window: panel)
        panel.delegate = self
        panel.onEscapeKey = { [weak self] in
            self?.dismiss()
        }
        panel.onCommandDigit = { [weak self] digit in
            guard let self, let item = self.engine.itemForQuickSelectDigit(digit) else {
                return false
            }
            self.handleCommit(item)
            return true
        }

        let container = SpotlightAppearanceContainerView(frame: panel.contentRect(forFrameRect: panel.frame))
        container.wantsLayer = true
        container.layer?.cornerRadius = SpotlightPanelLayout.cornerRadius
        container.layer?.cornerCurve = .continuous
        container.layer?.masksToBounds = true
        container.layer?.borderWidth = 0
        container.layer?.borderColor = nil
        container.onEffectiveAppearanceChanged = { [weak self] in
            self?.applyChrome()
        }
        container.onLayout = { [weak self] in
            self?.syncContainerSubframes()
        }

        solidFallbackView.wantsLayer = true
        solidFallbackView.autoresizingMask = [.width, .height]
        solidFallbackView.frame = container.bounds
        container.addSubview(solidFallbackView)

        effectView.material = .popover
        effectView.blendingMode = .behindWindow
        effectView.state = .active
        effectView.autoresizingMask = [.width, .height]
        effectView.frame = container.bounds
        container.addSubview(effectView)

        if #available(macOS 26.0, *) {
            let glass = NSGlassEffectView(frame: container.bounds)
            glass.cornerRadius = SpotlightPanelLayout.cornerRadius
            glass.style = .regular
            glass.autoresizingMask = [.width, .height]
            container.addSubview(glass)
            self.glassEffectView = glass
        }

        hostingController.view.autoresizingMask = [.width, .height]
        hostingController.view.frame = container.bounds
        container.addSubview(hostingController.view)

        panel.contentView = container
        updateRootViewCallbacks()
        applyChrome()

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.mainWindow) { [weak self] _ in
            self?.engine.recomputeLocalResults()
        }
        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.applyChrome()
            }
        }
    }

    deinit {
        if let observerID = languageObserverID {
            let coordinator = languageCoordinator
            Task { @MainActor in
                coordinator.removeSurfaceObserver(id: observerID)
            }
        }
        if let accessibilityObserver {
            NSWorkspace.shared.notificationCenter.removeObserver(accessibilityObserver)
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public func present(relativeTo hostWindow: NSWindow?) {
        guard let panel = window else { return }
        engine.reset()
        focusRequestToken &+= 1
        updateRootViewCallbacks()

        let screen = hostWindow?.screen ?? NSScreen.main
        let visibleFrame = screen?.visibleFrame ?? CGRect(x: 0, y: 0, width: 1440, height: 900)
        let hostFrame = hostWindow?.frame ?? visibleFrame
        lastHostFrame = hostFrame
        lastScreenVisibleFrame = visibleFrame
        updateAdaptivePanelFrame()
        applyChrome()
        panel.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
        focusSearchField()
    }

    public func updateAdaptivePanelFrame() {
        guard let panel = window else { return }
        let targetHeight = SpotlightPanelLayout.adaptiveHeight(
            botCount: engine.botMatches.count,
            messageCount: engine.messageHits.count,
            actionCount: engine.quickActions.count
        )
        if let hostFrame = lastHostFrame, let visibleFrame = lastScreenVisibleFrame {
            let targetFrame = SpotlightPanelLayout.panelFrame(
                relativeTo: hostFrame,
                screenVisibleFrame: visibleFrame,
                height: targetHeight
            )
            if abs(panel.frame.height - targetFrame.height) > 0.5 || abs(panel.frame.width - targetFrame.width) > 0.5 || !panel.isVisible {
                panel.setFrame(targetFrame, display: true)
                syncContainerSubframes()
            }
        } else {
            let current = panel.frame
            if abs(current.height - targetHeight) > 0.5 {
                let topY = current.maxY
                panel.setFrame(
                    CGRect(x: current.minX, y: topY - targetHeight, width: current.width, height: targetHeight),
                    display: true
                )
                syncContainerSubframes()
            }
        }
    }

    public func focusSearchField() {
        guard let panel = window, let field = searchTextField else { return }
        panel.makeFirstResponder(field)
        field.selectText(nil)
    }

    public func dismiss() {
        window?.orderOut(nil)
    }

    public func windowDidResignKey(_ notification: Notification) {
        dismiss()
    }

    private func updateRootViewCallbacks() {
        hostingController.rootView = SpotlightPanelRootView(
            session: session,
            engine: engine,
            focusRequestToken: focusRequestToken,
            onTextFieldReady: { [weak self] field in
                self?.searchTextField = field
            },
            onCommitItem: { [weak self] item in
                self?.handleCommit(item)
            },
            onDismiss: { [weak self] in
                self?.dismiss()
            },
            onContentSignatureChanged: { [weak self] in
                self?.updateAdaptivePanelFrame()
            }
        )
    }

    private func handleCommit(_ item: SpotlightResultItem) {
        dismiss()
        switch item {
        case .bot(let bot):
            onSelectBot?(bot.id)
        case .message(let hit):
            onSelectMessage?(hit.message.botID, hit.message.id, hit.message.seq)
        case .quickAction(let action):
            onTriggerQuickAction?(action)
        }
    }

    private func applyChrome() {
        guard let contentView = window?.contentView else { return }
        contentView.effectiveAppearance.performAsCurrentDrawingAppearance {
            let reduceTrans = FairyAccessibility.shouldReduceTransparency

            if #available(macOS 26.0, *), !reduceTrans, let glass = glassEffectView as? NSGlassEffectView {
                effectView.isHidden = true
                effectView.state = .inactive
                solidFallbackView.layer?.backgroundColor = NSColor.clear.cgColor
                glass.isHidden = false
                glass.cornerRadius = SpotlightPanelLayout.cornerRadius
                glass.tintColor = nil
                if glass.contentView !== hostingController.view {
                    hostingController.view.removeFromSuperview()
                    hostingController.view.frame = glass.bounds
                    glass.contentView = hostingController.view
                }
                contentView.layer?.borderWidth = 0
                contentView.layer?.borderColor = nil
            } else {
                if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView {
                    if glass.contentView === hostingController.view {
                        glass.contentView = nil
                    }
                    glass.isHidden = true
                }
                if hostingController.view.superview !== contentView {
                    hostingController.view.frame = contentView.bounds
                    contentView.addSubview(hostingController.view)
                }
                effectView.isHidden = reduceTrans
                effectView.state = reduceTrans ? .inactive : .active
                solidFallbackView.layer?.backgroundColor = reduceTrans
                    ? FairyTheme.surfaceElevatedNS.cgColor
                    : NSColor.clear.cgColor
                contentView.layer?.borderWidth = FairyTheme.hairlineWidth
                contentView.layer?.borderColor = FairyTheme.hairlineDefaultNS.cgColor
            }
            syncContainerSubframes()
        }
    }

    private func syncContainerSubframes() {
        guard let contentView = window?.contentView else { return }
        let bounds = contentView.bounds
        solidFallbackView.frame = bounds
        effectView.frame = bounds
        glassEffectView?.frame = bounds
        if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView, !glass.isHidden {
            hostingController.view.frame = glass.bounds
        } else {
            hostingController.view.frame = bounds
        }
    }
}

@MainActor
private final class SpotlightAppearanceContainerView: NSView {
    var onEffectiveAppearanceChanged: (() -> Void)?
    var onLayout: (() -> Void)?

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        onEffectiveAppearanceChanged?()
    }

    override func layout() {
        super.layout()
        onLayout?()
    }
}

@MainActor
private final class SpotlightFloatingPanel: NSPanel {
    var onEscapeKey: (() -> Void)?
    var onCommandDigit: ((Int) -> Bool)?

    override var canBecomeKey: Bool { true }
    override var canBecomeMain: Bool { false }

    override func cancelOperation(_ sender: Any?) {
        if let tv = firstResponder as? NSTextView, tv.hasMarkedText() {
            super.cancelOperation(sender)
            return
        }
        onEscapeKey?()
    }

    override func performKeyEquivalent(with event: NSEvent) -> Bool {
        if let tv = firstResponder as? NSTextView, tv.hasMarkedText() {
            return super.performKeyEquivalent(with: event)
        }
        let flags = event.modifierFlags.intersection([.command, .option, .control, .shift])
        if flags == .command,
           let chars = event.charactersIgnoringModifiers,
           chars.count == 1,
           let digit = Int(chars),
           (1...9).contains(digit),
           onCommandDigit?(digit) == true {
            return true
        }
        return super.performKeyEquivalent(with: event)
    }
}

private struct SpotlightPanelRootView: View {
    let session: AppSessionController
    let engine: SpotlightSearchEngine
    let focusRequestToken: Int
    let onTextFieldReady: (NSTextField) -> Void
    let onCommitItem: (SpotlightResultItem) -> Void
    let onDismiss: () -> Void
    let onContentSignatureChanged: () -> Void

    @State private var hoveredItemID: String?

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    private var contentCountSignature: String {
        "\(engine.botMatches.count)-\(engine.messageHits.count)-\(engine.quickActions.count)"
    }

    var body: some View {
        let items = engine.flattenedItems

        VStack(spacing: 0) {
            // 52pt frameless IME-safe search bar.
            HStack(spacing: 10) {
                Image(systemName: "magnifyingglass")
                    .font(.system(size: 16, weight: .medium))
                    .foregroundStyle(FairyTheme.inkSecondary)

                IMESafeSpotlightSearchField(
                    text: Binding(
                        get: { engine.query },
                        set: { engine.updateQuery($0) }
                    ),
                    placeholder: l10n.localized("spotlight.search_placeholder"),
                    focusToken: focusRequestToken,
                    onTextFieldReady: onTextFieldReady,
                    onMoveUp: {
                        hoveredItemID = nil
                        engine.moveSelection(delta: -1)
                    },
                    onMoveDown: {
                        hoveredItemID = nil
                        engine.moveSelection(delta: 1)
                    },
                    onSubmit: {
                        if let item = engine.selectedItem {
                            onCommitItem(item)
                        }
                    },
                    onEscape: onDismiss
                )
                .frame(height: 26)

                if engine.isSearchingMessages {
                    ProgressView().controlSize(.small)
                } else if !engine.query.isEmpty {
                    Button {
                        engine.updateQuery("")
                    } label: {
                        Image(systemName: "xmark.circle.fill")
                            .font(.system(size: 13))
                            .foregroundStyle(FairyTheme.inkMuted)
                    }
                    .buttonStyle(.borderless)
                }
            }
            .padding(.horizontal, 16)
            .frame(height: SpotlightPanelLayout.inputHeight)

            Rectangle()
                .fill(FairyTheme.hairlineSubtle)
                .frame(height: FairyTheme.hairlineWidth)

            // Dynamically sized scrollable results body.
            ScrollViewReader { proxy in
                ScrollView(.vertical, showsIndicators: true) {
                    if items.isEmpty {
                        VStack(spacing: 6) {
                            Text(l10n.localized("spotlight.empty_title"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(l10n.localized("spotlight.empty_body"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                        .frame(maxWidth: .infinity, minHeight: 140)
                    } else {
                        LazyVStack(alignment: .leading, spacing: 2) {
                            resultSections(items: items)
                        }
                        .padding(.vertical, 8)
                        .padding(.horizontal, 8)
                    }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .onChange(of: engine.selectedIndex) { _, newIndex in
                    if newIndex >= 0, newIndex < items.count {
                        proxy.scrollTo(items[newIndex].id, anchor: .center)
                    }
                }
            }
            .onChange(of: contentCountSignature) { _, _ in
                onContentSignatureChanged()
            }

            Rectangle()
                .fill(FairyTheme.hairlineSubtle)
                .frame(height: FairyTheme.hairlineWidth)

            // 28pt keyboard hint bar.
            HStack(spacing: 14) {
                Text(l10n.localized("spotlight.hint_bar"))
                    .font(FairyTheme.Typography.micro11)
                    .foregroundStyle(FairyTheme.inkMuted)
                Spacer(minLength: 0)
            }
            .padding(.horizontal, 14)
            .frame(height: SpotlightPanelLayout.hintBarHeight)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
        .onChange(of: focusRequestToken) { _, _ in
            hoveredItemID = nil
        }
    }

    @ViewBuilder
    private func resultSections(items: [SpotlightResultItem]) -> some View {
        let indexByID: [String: Int] = Dictionary(uniqueKeysWithValues: items.enumerated().map { ($1.id, $0) })

        if !engine.botMatches.isEmpty {
            sectionHeader(
                engine.query.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                    ? l10n.localized("spotlight.section.recent_bots")
                    : l10n.localized("spotlight.section.bots")
            )
            ForEach(engine.botMatches) { bot in
                let item = SpotlightResultItem.bot(bot)
                let idx = indexByID[item.id] ?? 0
                resultRow(item: item, globalIndex: idx)
            }
        }

        if !engine.messageHits.isEmpty {
            sectionHeader(l10n.localized("spotlight.section.messages"))
            ForEach(engine.messageHits, id: \.message.id) { hit in
                let item = SpotlightResultItem.message(hit)
                let idx = indexByID[item.id] ?? 0
                resultRow(item: item, globalIndex: idx)
            }
        }

        if !engine.quickActions.isEmpty {
            sectionHeader(l10n.localized("spotlight.section.quick_actions"))
            ForEach(engine.quickActions) { action in
                let item = SpotlightResultItem.quickAction(action)
                let idx = indexByID[item.id] ?? 0
                resultRow(item: item, globalIndex: idx)
            }
        }
    }

    private func sectionHeader(_ title: String) -> some View {
        Text(title)
            .font(FairyTheme.Typography.micro11)
            .foregroundStyle(FairyTheme.inkMuted)
            .padding(.horizontal, 10)
            .padding(.top, 8)
            .padding(.bottom, 3)
    }

    private func resultRow(item: SpotlightResultItem, globalIndex: Int) -> some View {
        let isSelected = engine.selectedIndex == globalIndex
        let cmdDigit = globalIndex < 9 ? "⌘\(globalIndex + 1)" : nil

        return Button {
            onCommitItem(item)
        } label: {
            HStack(spacing: 10) {
                switch item {
                case .bot(let bot):
                    BotAvatarMacView(
                        shape: bot.normalizedShape,
                        color: bot.normalizedColor,
                        slot: .topCapsule
                    )
                    VStack(alignment: .leading, spacing: 2) {
                        Text(bot.name)
                            .font(FairyTheme.Typography.body13Medium)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .lineLimit(1)
                        let preview = PreviewMarkdownStripper.strip(bot.lastMessagePreview)
                        if !preview.isEmpty {
                            Text(preview)
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                                .lineLimit(1)
                        }
                    }

                case .message(let hit):
                    Image(systemName: "bubble.left.and.text.bubble.right")
                        .font(.system(size: 13.5, weight: .medium))
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .frame(width: 22)

                    VStack(alignment: .leading, spacing: 2) {
                        HStack(spacing: 6) {
                            Text(SpotlightSearchEngine.senderTitle(for: hit, l10n: l10n))
                                .font(FairyTheme.Typography.caption12Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(hit.message.createdAt.formatted(date: .abbreviated, time: .shortened))
                                .font(FairyTheme.Typography.micro11)
                                .foregroundStyle(FairyTheme.inkMuted)
                                .fairyMonospacedDigits()
                        }
                        Text(SpotlightSearchEngine.highlightedSnippet(raw: hit.snippet.isEmpty ? hit.message.content : hit.snippet, query: engine.query))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .lineLimit(2)
                    }

                case .quickAction(let action):
                    Image(systemName: action.iconName)
                        .font(.system(size: 13.5, weight: .medium))
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .frame(width: 22)

                    Text(l10n.localized(action.titleKey))
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                }

                Spacer(minLength: 0)

                HStack(spacing: 6) {
                    if case .quickAction(let action) = item, let hint = action.shortcutHint {
                        Text(hint)
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .padding(.horizontal, 5)
                            .padding(.vertical, 1.5)
                            .background(FairyTheme.inkFillHover, in: RoundedRectangle(cornerRadius: 4, style: .continuous))
                    }

                    if let cmdDigit {
                        Text(cmdDigit)
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.inkMuted)
                            .fairyMonospacedDigits()
                    }
                }
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 8)
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(RoundedRectangle(cornerRadius: 8, style: .continuous))
        }
        .buttonStyle(
            SpotlightResultRowButtonStyle(
                isSelected: isSelected,
                isHovered: hoveredItemID == item.id
            )
        )
        .onHover { hovering in
            hoveredItemID = hovering ? item.id : (hoveredItemID == item.id ? nil : hoveredItemID)
        }
        .id(item.id)
    }
}

private struct SpotlightResultRowButtonStyle: ButtonStyle {
    let isSelected: Bool
    let isHovered: Bool

    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    func makeBody(configuration: Configuration) -> some View {
        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
        let bg: Color = {
            if configuration.isPressed { return FairyTheme.inkFillPressed }
            if isSelected { return FairyTheme.inkFillSelected }
            if isHovered { return FairyTheme.inkFillHover }
            return .clear
        }()
        return configuration.label
            .background(bg, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            .scaleEffect(configuration.isPressed && !shouldReduceMotion ? 0.99 : 1.0)
            .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.10), value: isHovered)
    }
}

/// Pure AppKit IME-safe frameless search field guarding `Up/Down/Enter/Escape` behind `!hasMarkedText()`
/// while panel-level `SpotlightFloatingPanel` handles `Cmd+1..Cmd+9` and `Esc` regardless of focus.
private struct IMESafeSpotlightSearchField: NSViewRepresentable {
    @Binding var text: String
    let placeholder: String
    let focusToken: Int
    let onTextFieldReady: (NSTextField) -> Void
    let onMoveUp: () -> Void
    let onMoveDown: () -> Void
    let onSubmit: () -> Void
    let onEscape: () -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(self)
    }

    func makeNSView(context: Context) -> NSTextField {
        let field = NSTextField()
        field.isBordered = false
        field.isBezeled = false
        field.drawsBackground = false
        field.focusRingType = .none
        field.font = NSFont.systemFont(ofSize: 16, weight: .regular)
        field.textColor = FairyTheme.inkPrimaryNS
        field.placeholderString = placeholder
        field.delegate = context.coordinator
        context.coordinator.lastFocusToken = focusToken
        onTextFieldReady(field)
        DispatchQueue.main.async {
            field.window?.makeFirstResponder(field)
        }
        return field
    }

    func updateNSView(_ nsView: NSTextField, context: Context) {
        context.coordinator.parent = self
        onTextFieldReady(nsView)
        nsView.placeholderString = placeholder
        if nsView.stringValue != text,
           (nsView.currentEditor() as? NSTextView)?.hasMarkedText() != true {
            nsView.stringValue = text
        }
        if context.coordinator.lastFocusToken != focusToken {
            context.coordinator.lastFocusToken = focusToken
            DispatchQueue.main.async {
                nsView.window?.makeFirstResponder(nsView)
            }
        }
    }

    @MainActor
    final class Coordinator: NSObject, NSTextFieldDelegate {
        var parent: IMESafeSpotlightSearchField
        var lastFocusToken: Int = -1

        init(_ parent: IMESafeSpotlightSearchField) {
            self.parent = parent
        }

        func controlTextDidChange(_ obj: Notification) {
            guard let field = obj.object as? NSTextField else { return }
            if (field.currentEditor() as? NSTextView)?.hasMarkedText() == true {
                return
            }
            parent.text = field.stringValue
        }

        func control(_ control: NSControl, textView: NSTextView, doCommandBy commandSelector: Selector) -> Bool {
            // Strictly respect active IME composition!
            if textView.hasMarkedText() {
                return false
            }
            switch commandSelector {
            case #selector(NSResponder.moveUp(_:)):
                parent.onMoveUp()
                return true
            case #selector(NSResponder.moveDown(_:)):
                parent.onMoveDown()
                return true
            case #selector(NSResponder.insertNewline(_:)):
                parent.onSubmit()
                return true
            case #selector(NSResponder.cancelOperation(_:)):
                parent.onEscape()
                return true
            default:
                return false
            }
        }
    }
}
