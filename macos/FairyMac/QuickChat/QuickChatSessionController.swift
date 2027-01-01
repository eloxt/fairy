import AppKit
import FairyCore
import Foundation
import Observation

// MARK: - Ephemeral Wire DTOs (aligned 1:1 with shared/protocol/chat.go)

/// Single-turn desktop context transmitted strictly in-memory inside `POST /v1/bots/{id}/messages`.
/// Never persisted to disk caches, messages, attachments, or memories.
public struct QuickChatEphemeralContextDTO: Sendable, Codable, Equatable {
    public let appName: String?
    public let windowTitle: String?
    public let browserURL: String?
    public let selectedText: String?
    public let screenshotBase64: String?
    public let screenshotMimeType: String?

    enum CodingKeys: String, CodingKey {
        case appName = "app_name"
        case windowTitle = "window_title"
        case browserURL = "browser_url"
        case selectedText = "selected_text"
        case screenshotBase64 = "screenshot_base64"
        case screenshotMimeType = "screenshot_mime_type"
    }

    public init(
        appName: String? = nil,
        windowTitle: String? = nil,
        browserURL: String? = nil,
        selectedText: String? = nil,
        screenshotBase64: String? = nil,
        screenshotMimeType: String? = nil
    ) {
        self.appName = appName
        self.windowTitle = windowTitle
        self.browserURL = browserURL
        self.selectedText = selectedText
        self.screenshotBase64 = screenshotBase64
        self.screenshotMimeType = screenshotMimeType
    }

    public var isEmpty: Bool {
        (appName?.isEmpty ?? true)
            && (windowTitle?.isEmpty ?? true)
            && (browserURL?.isEmpty ?? true)
            && (selectedText?.isEmpty ?? true)
            && (screenshotBase64?.isEmpty ?? true)
    }
}

/// Wire payload for `POST /v1/bots/{id}/messages` with optional `ephemeral_context`.
public struct QuickChatSendMessageRequest: Sendable, Codable, Equatable {
    public let clientMsgID: String
    public let content: String
    public let replyToMessageID: String?
    public let attachmentIDs: [String]?
    public let clientInstanceID: String?
    public let ephemeralContext: QuickChatEphemeralContextDTO?

    enum CodingKeys: String, CodingKey {
        case clientMsgID = "client_msg_id"
        case content
        case replyToMessageID = "reply_to_message_id"
        case attachmentIDs = "attachment_ids"
        case clientInstanceID = "client_instance_id"
        case ephemeralContext = "ephemeral_context"
    }

    public init(
        clientMsgID: String,
        content: String,
        replyToMessageID: String? = nil,
        attachmentIDs: [String]? = nil,
        clientInstanceID: String? = nil,
        ephemeralContext: QuickChatEphemeralContextDTO? = nil
    ) {
        self.clientMsgID = clientMsgID
        self.content = content
        self.replyToMessageID = replyToMessageID
        self.attachmentIDs = attachmentIDs
        self.clientInstanceID = clientInstanceID
        self.ephemeralContext = ephemeralContext
    }
}

// MARK: - Memory-Only QuickChat Context Chips & Screenshot

/// Memory-only screenshot attached to the current QuickChat turn (strictly non-`Codable`, zero disk writes).
public struct QuickChatEphemeralScreenshot: Equatable {
    public let data: Data
    public let mediaType: String
    public let width: Int
    public let height: Int
    public let regionActual: ScreenCaptureActualRegion
    public let thumbnailImage: NSImage?

    public init(
        data: Data,
        mediaType: String,
        width: Int,
        height: Int,
        regionActual: ScreenCaptureActualRegion,
        thumbnailImage: NSImage? = nil
    ) {
        self.data = data
        self.mediaType = mediaType
        self.width = width
        self.height = height
        self.regionActual = regionActual
        self.thumbnailImage = thumbnailImage
    }

    public static func == (lhs: QuickChatEphemeralScreenshot, rhs: QuickChatEphemeralScreenshot) -> Bool {
        lhs.data == rhs.data
            && lhs.mediaType == rhs.mediaType
            && lhs.width == rhs.width
            && lhs.height == rhs.height
            && lhs.regionActual == rhs.regionActual
    }
}

public enum QuickChatContextChipKind: String, Sendable, Equatable, Hashable, Identifiable {
    case app
    case windowTitle
    case browserURL
    case selectedText
    case screenshot

    public var id: String { rawValue }
}

public struct QuickChatContextChip: Identifiable, Equatable {
    public let kind: QuickChatContextChipKind
    public let iconName: String
    public let label: String
    public let tooltip: String
    public let thumbnail: NSImage?

    public var id: QuickChatContextChipKind { kind }

    public static func == (lhs: QuickChatContextChip, rhs: QuickChatContextChip) -> Bool {
        lhs.kind == rhs.kind
            && lhs.iconName == rhs.iconName
            && lhs.label == rhs.label
            && lhs.tooltip == rhs.tooltip
            && (lhs.thumbnail != nil) == (rhs.thumbnail != nil)
    }
}

public struct QuickChatInlineNotice: Equatable, Sendable {
    public let messageKey: String
    public let showScreenRecordingSettingsAction: Bool

    public init(messageKey: String, showScreenRecordingSettingsAction: Bool) {
        self.messageKey = messageKey
        self.showScreenRecordingSettingsAction = showScreenRecordingSettingsAction
    }
}

// MARK: - QuickChatSessionController

/// `@MainActor @Observable` state controller for QuickChat:
/// - Tracks selected Bot (synced with `WorkspaceStore`), draft text, memory-only context chips,
///   in-flight screen capture (`holdOpen`), single-expansion latch, turn bubbles, and `1.2s` copy feedback.
/// - Enforces strict zero-disk-persistence & immediate memory wipe of `ephemeralSnapshot` and
///   `attachedScreenshot` after every send and on panel dismissal.
@MainActor
@Observable
public final class QuickChatSessionController {
    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public let permissionsStore: LocalPermissionsStore
    public let screenCaptureService: ScreenCaptureService

    public var selectedBotID: String?
    public var draftText: String = ""
    public private(set) var ephemeralSnapshot: EphemeralContextSnapshot = .empty
    public private(set) var attachedScreenshot: QuickChatEphemeralScreenshot?
    public private(set) var dismissedChipKinds: Set<QuickChatContextChipKind> = []

    public private(set) var isCapturingScreen: Bool = false
    public private(set) var inlineCaptureNotice: QuickChatInlineNotice?
    public var holdOpen: Bool = false

    public private(set) var isSending: Bool = false
    public private(set) var sendError: String?
    public private(set) var hasExpandedForCurrentSession: Bool = false
    public private(set) var copyFeedbackActive: Bool = false
    public private(set) var focusComposerNonce: UInt64 = 0
    public private(set) var languageRefreshNonce: UInt64 = 0

    /// Tracks whether the embedded `NSTextView` currently holds active CJK IME marked text.
    public var isComposerComposingMarkedText: Bool = false

    internal func registerSessionRunForTesting(_ runID: String) {
        sessionRunIDs.insert(runID)
    }

    private let defaults: UserDefaults
    private let copyFeedbackDurationNanoseconds: UInt64
    @ObservationIgnored private var sessionGeneration: UInt64 = 0
    private var baselineMessageKeys: Set<String> = []
    private var sessionClientMsgIDs: Set<String> = []
    private var sessionServerUserMsgIDs: Set<String> = []
    private var sessionRunIDs: Set<String> = []
    private var copyResetTask: Task<Void, Never>?

    public init(
        session: AppSessionController,
        workspaceStore: WorkspaceStore,
        permissionsStore: LocalPermissionsStore,
        screenCaptureService: ScreenCaptureService = .shared,
        defaults: UserDefaults = .standard,
        copyFeedbackDurationNanoseconds: UInt64 = 1_200_000_000
    ) {
        self.session = session
        self.workspaceStore = workspaceStore
        self.permissionsStore = permissionsStore
        self.screenCaptureService = screenCaptureService
        self.defaults = defaults
        self.copyFeedbackDurationNanoseconds = copyFeedbackDurationNanoseconds
        self.selectedBotID = workspaceStore.selectedBot?.id ?? workspaceStore.bots.first?.id
    }

    // MARK: - Bot Selection & Active Thread

    public var resolvedBot: BotDTO? {
        if let selectedBotID, let match = workspaceStore.bots.first(where: { $0.id == selectedBotID }) {
            return match
        }
        return workspaceStore.selectedBot ?? workspaceStore.bots.first
    }

    public var resolvedBotID: String? {
        resolvedBot?.id ?? selectedBotID
    }

    public var activeThread: BotThreadState? {
        guard let botID = resolvedBotID else { return nil }
        return workspaceStore.threadStore.state(for: botID)
    }

    public func selectBot(id: String) {
        guard selectedBotID != id else { return }
        selectedBotID = id
        if !hasExpandedForCurrentSession {
            captureBaselineForSelectedBot()
        }
    }

    // MARK: - Height Tier & Chips

    public var currentHeightTier: QuickChatHeightTier {
        if hasExpandedForCurrentSession {
            return .expanded
        }
        return activeChips.isEmpty ? .compact : .withChips
    }

    public var activeChips: [QuickChatContextChip] {
        var chips: [QuickChatContextChip] = []
        let l10n = session.languageCoordinator

        if !ephemeralSnapshot.skipSensitive {
            if !ephemeralSnapshot.appName.isEmpty, !dismissedChipKinds.contains(.app) {
                chips.append(
                    QuickChatContextChip(
                        kind: .app,
                        iconName: "app.badge",
                        label: ephemeralSnapshot.appName,
                        tooltip: ephemeralSnapshot.appName,
                        thumbnail: nil
                    )
                )
            }
            if !ephemeralSnapshot.windowTitle.isEmpty, !dismissedChipKinds.contains(.windowTitle) {
                let short = Self.truncateLabel(ephemeralSnapshot.windowTitle, maxChars: 24)
                chips.append(
                    QuickChatContextChip(
                        kind: .windowTitle,
                        iconName: "macwindow",
                        label: short,
                        tooltip: ephemeralSnapshot.windowTitle,
                        thumbnail: nil
                    )
                )
            }
            if !ephemeralSnapshot.browserURL.isEmpty, !dismissedChipKinds.contains(.browserURL) {
                let hostLabel = Self.displayHostOrShortURL(ephemeralSnapshot.browserURL)
                chips.append(
                    QuickChatContextChip(
                        kind: .browserURL,
                        iconName: "globe",
                        label: hostLabel,
                        tooltip: ephemeralSnapshot.browserURL,
                        thumbnail: nil
                    )
                )
            }
            if !ephemeralSnapshot.selectedText.isEmpty, !dismissedChipKinds.contains(.selectedText) {
                let preview = Self.truncateLabel(
                    ephemeralSnapshot.selectedText.replacingOccurrences(of: "\n", with: " "),
                    maxChars: 22
                )
                chips.append(
                    QuickChatContextChip(
                        kind: .selectedText,
                        iconName: "text.quote",
                        label: preview,
                        tooltip: Self.truncateLabel(ephemeralSnapshot.selectedText, maxChars: 240),
                        thumbnail: nil
                    )
                )
            }
        }

        if let screenshot = attachedScreenshot, !dismissedChipKinds.contains(.screenshot) {
            let label = l10n.localized("quickchat.chip.screenshot")
            let detail = "\(screenshot.width)×\(screenshot.height)"
            chips.append(
                QuickChatContextChip(
                    kind: .screenshot,
                    iconName: "photo",
                    label: label,
                    tooltip: "\(label) (\(detail))",
                    thumbnail: screenshot.thumbnailImage
                )
            )
        }

        return chips
    }

    public func removeChip(_ kind: QuickChatContextChipKind) {
        dismissedChipKinds.insert(kind)
        switch kind {
        case .app:
            ephemeralSnapshot = EphemeralContextSnapshot(
                appName: "",
                windowTitle: ephemeralSnapshot.windowTitle,
                browserURL: ephemeralSnapshot.browserURL,
                selectedText: ephemeralSnapshot.selectedText,
                selectedTextScalars: ephemeralSnapshot.selectedTextScalars,
                selectedTextTruncated: ephemeralSnapshot.selectedTextTruncated,
                skipSensitive: ephemeralSnapshot.skipSensitive,
                axDegraded: ephemeralSnapshot.axDegraded,
                privateBrowsingRedacted: ephemeralSnapshot.privateBrowsingRedacted,
                bundleID: ephemeralSnapshot.bundleID,
                pid: ephemeralSnapshot.pid,
                windowID: ephemeralSnapshot.windowID
            )
        case .windowTitle:
            ephemeralSnapshot = EphemeralContextSnapshot(
                appName: ephemeralSnapshot.appName,
                windowTitle: "",
                browserURL: ephemeralSnapshot.browserURL,
                selectedText: ephemeralSnapshot.selectedText,
                selectedTextScalars: ephemeralSnapshot.selectedTextScalars,
                selectedTextTruncated: ephemeralSnapshot.selectedTextTruncated,
                skipSensitive: ephemeralSnapshot.skipSensitive,
                axDegraded: ephemeralSnapshot.axDegraded,
                privateBrowsingRedacted: ephemeralSnapshot.privateBrowsingRedacted,
                bundleID: ephemeralSnapshot.bundleID,
                pid: ephemeralSnapshot.pid,
                windowID: ephemeralSnapshot.windowID
            )
        case .browserURL:
            ephemeralSnapshot = EphemeralContextSnapshot(
                appName: ephemeralSnapshot.appName,
                windowTitle: ephemeralSnapshot.windowTitle,
                browserURL: "",
                selectedText: ephemeralSnapshot.selectedText,
                selectedTextScalars: ephemeralSnapshot.selectedTextScalars,
                selectedTextTruncated: ephemeralSnapshot.selectedTextTruncated,
                skipSensitive: ephemeralSnapshot.skipSensitive,
                axDegraded: ephemeralSnapshot.axDegraded,
                privateBrowsingRedacted: ephemeralSnapshot.privateBrowsingRedacted,
                bundleID: ephemeralSnapshot.bundleID,
                pid: ephemeralSnapshot.pid,
                windowID: ephemeralSnapshot.windowID
            )
        case .selectedText:
            ephemeralSnapshot = EphemeralContextSnapshot(
                appName: ephemeralSnapshot.appName,
                windowTitle: ephemeralSnapshot.windowTitle,
                browserURL: ephemeralSnapshot.browserURL,
                selectedText: "",
                selectedTextScalars: 0,
                selectedTextTruncated: false,
                skipSensitive: ephemeralSnapshot.skipSensitive,
                axDegraded: ephemeralSnapshot.axDegraded,
                privateBrowsingRedacted: ephemeralSnapshot.privateBrowsingRedacted,
                bundleID: ephemeralSnapshot.bundleID,
                pid: ephemeralSnapshot.pid,
                windowID: ephemeralSnapshot.windowID
            )
        case .screenshot:
            attachedScreenshot = nil
        }
    }

    // MARK: - Lifecycle Helpers

    public func prepareForPresentation(snapshot: EphemeralContextSnapshot) {
        sessionGeneration &+= 1
        if selectedBotID == nil || workspaceStore.bots.first(where: { $0.id == selectedBotID }) == nil {
            selectedBotID = workspaceStore.selectedBot?.id ?? workspaceStore.bots.first?.id
        }
        dismissedChipKinds.removeAll()
        ephemeralSnapshot = snapshot
        attachedScreenshot = nil
        inlineCaptureNotice = nil
        sendError = nil
        hasExpandedForCurrentSession = false
        copyFeedbackActive = false
        sessionClientMsgIDs.removeAll()
        sessionServerUserMsgIDs.removeAll()
        sessionRunIDs.removeAll()
        captureBaselineForSelectedBot()
        requestComposerFocus()
    }

    public func clearEphemeralContext() {
        ephemeralSnapshot = ephemeralSnapshot.cleared()
        attachedScreenshot = nil
        dismissedChipKinds.removeAll()
        inlineCaptureNotice = nil
    }

    public func resetForDismiss() {
        sessionGeneration &+= 1
        copyResetTask?.cancel()
        copyResetTask = nil
        clearEphemeralContext()
        draftText = ""
        holdOpen = false
        isCapturingScreen = false
        isSending = false
        sendError = nil
        hasExpandedForCurrentSession = false
        copyFeedbackActive = false
        isComposerComposingMarkedText = false
        baselineMessageKeys.removeAll()
        sessionClientMsgIDs.removeAll()
        sessionServerUserMsgIDs.removeAll()
        sessionRunIDs.removeAll()
    }

    public func notifyLanguageChanged() {
        // Strictly in-place refresh: preserves 100% of draftText, ephemeralSnapshot, attachedScreenshot, and chips.
        languageRefreshNonce &+= 1
    }

    public func requestComposerFocus() {
        focusComposerNonce &+= 1
    }

    public func dismissInlineNotice() {
        inlineCaptureNotice = nil
    }

    // MARK: - Screen Capture Attachment

    public func attachCurrentScreen() async {
        guard !isCapturingScreen else { return }
        let gen = sessionGeneration
        holdOpen = true
        isCapturingScreen = true
        inlineCaptureNotice = nil
        defer {
            if sessionGeneration == gen {
                isCapturingScreen = false
                holdOpen = false
            }
        }

        let region: ScreenCaptureRegion = ephemeralSnapshot.windowID != 0
            ? .window(targetWindowID: ephemeralSnapshot.windowID)
            : .full(displayID: nil)

        do {
            let result = try await screenCaptureService.capture(region: region)
            guard !Task.isCancelled, sessionGeneration == gen else { return }
            let thumb = NSImage(data: result.data)
            dismissedChipKinds.remove(.screenshot)
            attachedScreenshot = QuickChatEphemeralScreenshot(
                data: result.data,
                mediaType: result.mediaType,
                width: result.width,
                height: result.height,
                regionActual: result.regionActual,
                thumbnailImage: thumb
            )
        } catch let captureError as ScreenCaptureError {
            guard !Task.isCancelled, sessionGeneration == gen else { return }
            switch captureError {
            case .permissionRequired:
                inlineCaptureNotice = QuickChatInlineNotice(
                    messageKey: "quickchat.capture.permission_required",
                    showScreenRecordingSettingsAction: true
                )
            case .captureBusy:
                inlineCaptureNotice = QuickChatInlineNotice(
                    messageKey: "quickchat.capture.busy",
                    showScreenRecordingSettingsAction: false
                )
            case .noShareableDisplay, .captureFailed, .compressionFailed:
                inlineCaptureNotice = QuickChatInlineNotice(
                    messageKey: "quickchat.capture.failed",
                    showScreenRecordingSettingsAction: false
                )
            }
        } catch {
            guard !Task.isCancelled, sessionGeneration == gen else { return }
            inlineCaptureNotice = QuickChatInlineNotice(
                messageKey: "quickchat.capture.failed",
                showScreenRecordingSettingsAction: false
            )
        }
    }

    // MARK: - Sending & Streaming Messages

    public func buildOutboundEphemeralContext() -> QuickChatEphemeralContextDTO? {
        let appName = (!ephemeralSnapshot.skipSensitive && !dismissedChipKinds.contains(.app) && !ephemeralSnapshot.appName.isEmpty)
            ? ephemeralSnapshot.appName : nil
        let windowTitle = (!ephemeralSnapshot.skipSensitive && !dismissedChipKinds.contains(.windowTitle) && !ephemeralSnapshot.windowTitle.isEmpty)
            ? ephemeralSnapshot.windowTitle : nil
        let browserURL = (!ephemeralSnapshot.skipSensitive && !dismissedChipKinds.contains(.browserURL) && !ephemeralSnapshot.browserURL.isEmpty)
            ? ephemeralSnapshot.browserURL : nil
        let selectedText = (!ephemeralSnapshot.skipSensitive && !dismissedChipKinds.contains(.selectedText) && !ephemeralSnapshot.selectedText.isEmpty)
            ? ephemeralSnapshot.selectedText : nil

        let screenshotB64: String?
        let screenshotMime: String?
        if let shot = attachedScreenshot, !dismissedChipKinds.contains(.screenshot), !shot.data.isEmpty {
            screenshotB64 = shot.data.base64EncodedString()
            screenshotMime = shot.mediaType
        } else {
            screenshotB64 = nil
            screenshotMime = nil
        }

        let dto = QuickChatEphemeralContextDTO(
            appName: appName,
            windowTitle: windowTitle,
            browserURL: browserURL,
            selectedText: selectedText,
            screenshotBase64: screenshotB64,
            screenshotMimeType: screenshotMime
        )
        return dto.isEmpty ? nil : dto
    }

    public func sendCurrentDraft() async {
        guard !isSending else { return }
        guard let botID = resolvedBotID else { return }

        let trimmed = draftText.trimmingCharacters(in: .whitespacesAndNewlines)
        let outboundContext = buildOutboundEphemeralContext()
        guard !trimmed.isEmpty || outboundContext?.screenshotBase64 != nil else { return }

        let gen = sessionGeneration
        let savedDraft = draftText
        draftText = ""
        sendError = nil
        isSending = true
        defer {
            if sessionGeneration == gen {
                isSending = false
            }
        }

        let clientInstanceID = ClientToolsCoordinator.existingValidClientInstanceID(defaults: defaults)
        let result = await workspaceStore.threadStore.sendQuickChatMessage(
            botID: botID,
            content: trimmed,
            ephemeralContext: outboundContext,
            clientInstanceID: clientInstanceID
        )

        guard !Task.isCancelled, sessionGeneration == gen else { return }

        // Zero-persistence memory wipe immediately after send completes.
        clearEphemeralContext()
        isSending = false

        if let result {
            sessionClientMsgIDs.insert(result.clientMsgID)
            if let serverUserID = result.serverUserMessageID, !serverUserID.isEmpty {
                sessionServerUserMsgIDs.insert(serverUserID)
            }
            if let runID = result.runID, !runID.isEmpty {
                sessionRunIDs.insert(runID)
            }
            evaluateExpansionLatch()
        } else {
            if draftText.isEmpty {
                draftText = savedDraft
            }
            sendError = activeThread?.lastError
        }
    }

    /// Messages belonging strictly to the active QuickChat session (user turns + multi-bubble assistant replies).
    public var sessionMessages: [KeyedMessage] {
        guard let thread = activeThread else { return [] }
        // Touch revision to maintain Observation dependency across live streaming deltas.
        _ = thread.revision
        return thread.keyedMessages.filter { item in
            if baselineMessageKeys.contains(item.id) {
                return false
            }
            if let clientID = item.message.clientMsgID, sessionClientMsgIDs.contains(clientID) {
                return true
            }
            if sessionServerUserMsgIDs.contains(item.message.id) {
                return true
            }
            if let runID = item.message.runID, sessionRunIDs.contains(runID) {
                return true
            }
            if let parentID = item.message.parentUserMessageID, sessionServerUserMsgIDs.contains(parentID) {
                return true
            }
            return false
        }
    }

    /// Formal assistant replies in the active QuickChat session (excluding blank streaming placeholders).
    public var lastAssistantAnswerText: String? {
        for item in sessionMessages.reversed() {
            guard item.message.role == .assistant else { continue }
            let cleaned = item.displayContent
                .trimmingCharacters(in: .whitespacesAndNewlines)
            if !cleaned.isEmpty {
                return cleaned
            }
        }
        return nil
    }

    /// Latches `hasExpandedForCurrentSession` to `true` ONCE when the first assistant reply or
    /// streaming status arrives. Never resets or resizes again during streaming multi-bubbles.
    public func evaluateExpansionLatch() {
        guard !hasExpandedForCurrentSession else { return }
        let hasAssistantBubble = sessionMessages.contains { $0.message.role == .assistant }
        let hasActiveStatus = (activeThread?.activeStatusText?.isEmpty == false)
        if hasAssistantBubble || hasActiveStatus {
            hasExpandedForCurrentSession = true
        }
    }

    // MARK: - Bottom Action Bar Commands

    @discardableResult
    public func copyLastAssistantAnswer(pasteboard: NSPasteboard = .general) -> Bool {
        guard let answer = lastAssistantAnswerText, !answer.isEmpty else {
            return false
        }
        pasteboard.clearContents()
        pasteboard.setString(answer, forType: .string)

        copyFeedbackActive = true
        copyResetTask?.cancel()
        let duration = copyFeedbackDurationNanoseconds
        copyResetTask = Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: duration)
            guard !Task.isCancelled else { return }
            self?.copyFeedbackActive = false
        }
        return true
    }

    public func triggerFollowUp() {
        requestComposerFocus()
    }

    // MARK: - Internal Helpers

    private func captureBaselineForSelectedBot() {
        if let thread = activeThread {
            baselineMessageKeys = Set(thread.keyedMessages.map(\.id))
        } else {
            baselineMessageKeys = []
        }
    }

    private static func truncateLabel(_ raw: String, maxChars: Int) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard trimmed.count > maxChars else { return trimmed }
        return String(trimmed.prefix(maxChars)) + "…"
    }

    private static func displayHostOrShortURL(_ rawURL: String) -> String {
        if let url = URL(string: rawURL), let host = url.host, !host.isEmpty {
            return host
        }
        return truncateLabel(rawURL, maxChars: 24)
    }
}
