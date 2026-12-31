import FairyCore
import SwiftUI
import UIKit

/// Formatting helper for centered chat timeline timestamps (`>= 5 min` gap or cross-day).
/// Caches `DateFormatter` instances per resolved locale (`zh-Hans` / `en`) and invalidates them
/// only when UI language changes so 120Hz scrolling incurs zero per-cell formatter allocation (Alma `PM-465`).
public enum ChatTimelineHelper {
    public static let timestampGapSeconds: TimeInterval = 5 * 60

    private final class FormatterCache: @unchecked Sendable {
        struct Bundle {
            let localeCode: String
            let today: DateFormatter
            let yesterday: DateFormatter
            let sameYear: DateFormatter
            let otherYear: DateFormatter
        }

        private let lock = NSLock()
        private var cached: Bundle?
        private var rebuildCount: Int = 0

        func bundle(for localeCode: String) -> Bundle {
            lock.lock()
            defer { lock.unlock() }
            if let cached, cached.localeCode == localeCode {
                return cached
            }
            let loc = Locale(identifier: localeCode)
            let today = DateFormatter()
            today.locale = loc
            today.dateFormat = "HH:mm"

            let yesterday = DateFormatter()
            yesterday.locale = loc
            let yesterdayWord = FairyL10n.string("chat.timeline.yesterday", locale: localeCode)
            yesterday.dateFormat = "'\(yesterdayWord)' HH:mm"

            let sameYear = DateFormatter()
            sameYear.locale = loc
            sameYear.dateFormat = FairyL10n.string("chat.timeline.format.same_year", locale: localeCode)

            let otherYear = DateFormatter()
            otherYear.locale = loc
            otherYear.dateFormat = FairyL10n.string("chat.timeline.format.other_year", locale: localeCode)

            let built = Bundle(
                localeCode: localeCode,
                today: today,
                yesterday: yesterday,
                sameYear: sameYear,
                otherYear: otherYear
            )
            cached = built
            rebuildCount += 1
            return built
        }

        func invalidate() {
            lock.lock()
            cached = nil
            lock.unlock()
        }

        func currentRebuildCount() -> Int {
            lock.lock()
            defer { lock.unlock() }
            return rebuildCount
        }
    }

    private static let formatterCache = FormatterCache()

    public static func shouldShowTimestamp(previous: MessageDTO?, current: MessageDTO) -> Bool {
        guard let previous else { return true }
        let cal = Calendar.current
        if !cal.isDate(previous.createdAt, inSameDayAs: current.createdAt) {
            return true
        }
        return current.createdAt.timeIntervalSince(previous.createdAt) >= timestampGapSeconds
    }

    public static func formattedTimestamp(
        _ date: Date,
        now: Date = Date(),
        locale: String? = nil
    ) -> String {
        let localeCode = FairyLanguagePreference.normalizeBundleCode(locale)
        let formatters = formatterCache.bundle(for: localeCode)
        let cal = Calendar.current
        if cal.isDate(date, inSameDayAs: now) {
            return formatters.today.string(from: date)
        }
        if let yesterday = cal.date(byAdding: .day, value: -1, to: now),
           cal.isDate(date, inSameDayAs: yesterday) {
            return formatters.yesterday.string(from: date)
        }
        if cal.component(.year, from: date) == cal.component(.year, from: now) {
            return formatters.sameYear.string(from: date)
        }
        return formatters.otherYear.string(from: date)
    }

    /// Invalidates cached `DateFormatter` instances when UI language switches (Alma `PM-465`).
    public static func invalidateCachedFormatters() {
        formatterCache.invalidate()
    }

    /// Exposed for unit tests verifying zero per-row `DateFormatter` rebuilds under steady locale.
    internal static var cachedFormatterRebuildCount: Int {
        formatterCache.currentRebuildCount()
    }

    /// Determines V2.11 multi-bubble grouping position for consecutive assistant bubbles in the same run.
    public enum BubbleGroupPosition: Equatable, Sendable {
        case standalone
        case first
        case middle
        case last
    }

    public static func assistantGroupPosition(
        messages: [KeyedMessage],
        at index: Int
    ) -> BubbleGroupPosition {
        guard index >= 0 && index < messages.count else { return .standalone }
        let current = messages[index].message
        guard current.role == .assistant else { return .standalone }

        func sharesGroup(_ a: MessageDTO, _ b: MessageDTO) -> Bool {
            guard a.role == .assistant && b.role == .assistant else { return false }
            if let rA = a.runID, let rB = b.runID, !rA.isEmpty, rA == rB {
                return true
            }
            if let pA = a.parentUserMessageID, let pB = b.parentUserMessageID, !pA.isEmpty, pA == pB {
                return true
            }
            return false
        }

        let samePrev = index > 0 && sharesGroup(messages[index - 1].message, current)
        let sameNext = (index + 1) < messages.count && sharesGroup(current, messages[index + 1].message)

        switch (samePrev, sameNext) {
        case (false, false): return .standalone
        case (false, true): return .first
        case (true, true): return .middle
        case (true, false): return .last
        }
    }
}

/// Controller allowing `ChatView` to programmatically scroll `BottomAnchoredChatList` to bottom or a target `seq` / `messageID`.
/// Buffers `seq` / `messageID` requests issued before `BottomAnchoredChatList` mounts (e.g., cold-launch APNs push into an
/// initially empty view) and drains them immediately upon `bind(...)` inside `Coordinator.configure` (P1-4).
@MainActor
public final class ChatScrollController: ObservableObject {
    var scrollToBottomAction: ((Bool) -> Void)?
    var scrollToSeqAction: ((Int64) -> Void)?
    var scrollToMessageIDAction: ((String) -> Void)?

    internal private(set) var bufferedSeq: Int64?
    internal private(set) var bufferedMessageID: String?

    public init() {}

    public func scrollToBottom(animated: Bool = true) {
        bufferedSeq = nil
        bufferedMessageID = nil
        scrollToBottomAction?(animated)
    }

    public func scrollToMessage(seq: Int64) {
        if let action = scrollToSeqAction {
            bufferedSeq = nil
            bufferedMessageID = nil
            action(seq)
        } else {
            bufferedSeq = seq
            bufferedMessageID = nil
        }
    }

    public func scrollToMessage(id: String) {
        if let action = scrollToMessageIDAction {
            bufferedSeq = nil
            bufferedMessageID = nil
            action(id)
        } else {
            bufferedMessageID = id
            bufferedSeq = nil
        }
    }

    internal func bind(
        scrollToBottom: @escaping (Bool) -> Void,
        scrollToSeq: @escaping (Int64) -> Void,
        scrollToMessageID: @escaping (String) -> Void
    ) {
        self.scrollToBottomAction = scrollToBottom
        self.scrollToSeqAction = scrollToSeq
        self.scrollToMessageIDAction = scrollToMessageID

        if let seq = bufferedSeq {
            bufferedSeq = nil
            scrollToSeq(seq)
        } else if let id = bufferedMessageID {
            bufferedMessageID = nil
            scrollToMessageID(id)
        }
    }
}

/// UIKit `UICollectionView` + `UIHostingConfiguration` bottom-anchored chat timeline.
/// - Anchors directly to the latest message without reverse-scroll flicker.
/// - Performs silent `before_seq` pagination inside `CATransaction.setDisableActions(true)` with pixel `contentOffset.y` preservation.
/// - Auto-unfollows when the user scrolls up and reports distance/new-count for the `36pt` back-to-bottom button.
public struct BottomAnchoredChatList: UIViewRepresentable {
    public let bot: BotDTO
    public let messages: [KeyedMessage]
    public let activeStatusText: String?
    public let isRunning: Bool
    public let moodSignals: BotAvatarMoodSignals
    public let hasMoreBefore: Bool
    public let draftStore: QuestionDraftStore
    public let scrollController: ChatScrollController
    public let apiClient: FairyAPIClient?
    public let bottomInset: CGFloat
    public let topInset: CGFloat

    public let onLoadOlder: () async -> Int
    public let onQuoteReply: (MessageDTO) -> Void
    public let onRetryFailed: (MessageDTO) -> Void
    public let onDecideApproval: (_ approvalID: String, _ approve: Bool, _ remember: Bool) async -> String?
    public let onDecideBrowserHandoff: (_ handoffID: String, _ resume: Bool) async -> String?
    public let onOpenBrowserHandoffQR: ((BrowserHandoffDTO) -> Void)?
    public let onSubmitQuestion: (_ questionID: String, _ answers: [ToolQuestionAnswerDTO]) async -> String?
    public let onSummaryAction: (UISummaryActionDTO) -> Void
    public let onOpenImageLightbox: ([AttachmentDTO], Int) -> Void
    public let onAwayFromBottomChanged: (_ isAway: Bool, _ unseenCount: Int) -> Void

    public init(
        bot: BotDTO,
        messages: [KeyedMessage],
        activeStatusText: String?,
        isRunning: Bool,
        moodSignals: BotAvatarMoodSignals,
        hasMoreBefore: Bool,
        draftStore: QuestionDraftStore,
        scrollController: ChatScrollController,
        apiClient: FairyAPIClient? = nil,
        bottomInset: CGFloat,
        topInset: CGFloat,
        onLoadOlder: @escaping () async -> Int,
        onQuoteReply: @escaping (MessageDTO) -> Void,
        onRetryFailed: @escaping (MessageDTO) -> Void,
        onDecideApproval: @escaping (_ approvalID: String, _ approve: Bool, _ remember: Bool) async -> String?,
        onDecideBrowserHandoff: @escaping (_ handoffID: String, _ resume: Bool) async -> String? = { _, _ in nil },
        onOpenBrowserHandoffQR: ((BrowserHandoffDTO) -> Void)? = nil,
        onSubmitQuestion: @escaping (_ questionID: String, _ answers: [ToolQuestionAnswerDTO]) async -> String?,
        onSummaryAction: @escaping (UISummaryActionDTO) -> Void,
        onOpenImageLightbox: @escaping ([AttachmentDTO], Int) -> Void = { _, _ in },
        onAwayFromBottomChanged: @escaping (_ isAway: Bool, _ unseenCount: Int) -> Void
    ) {
        self.bot = bot
        self.messages = messages
        self.activeStatusText = activeStatusText
        self.isRunning = isRunning
        self.moodSignals = moodSignals
        self.hasMoreBefore = hasMoreBefore
        self.draftStore = draftStore
        self.scrollController = scrollController
        self.apiClient = apiClient
        self.bottomInset = bottomInset
        self.topInset = topInset
        self.onLoadOlder = onLoadOlder
        self.onQuoteReply = onQuoteReply
        self.onRetryFailed = onRetryFailed
        self.onDecideApproval = onDecideApproval
        self.onDecideBrowserHandoff = onDecideBrowserHandoff
        self.onOpenBrowserHandoffQR = onOpenBrowserHandoffQR
        self.onSubmitQuestion = onSubmitQuestion
        self.onSummaryAction = onSummaryAction
        self.onOpenImageLightbox = onOpenImageLightbox
        self.onAwayFromBottomChanged = onAwayFromBottomChanged
    }

    public func makeCoordinator() -> Coordinator {
        Coordinator(parent: self)
    }

    public static func computeMessageHash(
        keyed: KeyedMessage,
        showTimestamp: Bool,
        groupPosition: ChatTimelineHelper.BubbleGroupPosition,
        botColorRaw: String,
        localeCode: String
    ) -> Int {
        var hasher = Hasher()
        let msg = keyed.message
        hasher.combine(localeCode)
        hasher.combine(keyed.id)
        hasher.combine(msg.status.rawValue)
        hasher.combine(keyed.displayContent)
        hasher.combine(showTimestamp)
        hasher.combine(String(describing: groupPosition))
        hasher.combine(botColorRaw)
        hasher.combine(msg.replyToPreview?.messageID)
        hasher.combine(msg.replyToPreview?.snippet)
        hasher.combine(msg.systemEvent?.type.rawValue)
        hasher.combine(msg.systemEvent?.action?.rawValue)
        hasher.combine(msg.systemEvent?.title)
        hasher.combine(msg.systemEvent?.automationID)
        hasher.combine(msg.systemEvent?.reason)
        if let approvals = msg.approvals {
            hasher.combine(approvals.count)
            for a in approvals {
                hasher.combine(a.id)
                hasher.combine(a.status.rawValue)
                hasher.combine(a.resultSummary)
                hasher.combine(a.errorMessage)
                hasher.combine(a.diffPreview)
                hasher.combine(a.isTaintedByWeb)
                hasher.combine(a.taintedOrigins)
            }
        }
        if let handoffs = msg.browserHandoffs {
            hasher.combine(handoffs.count)
            for h in handoffs {
                hasher.combine(h.id)
                hasher.combine(h.status.rawValue)
                hasher.combine(h.kind.rawValue)
                hasher.combine(h.sessionEpoch)
                hasher.combine(h.reason)
                hasher.combine(h.urlAtPause)
                hasher.combine(h.deviceName)
                hasher.combine(h.updatedAt)
            }
        }
        if let questions = msg.questions {
            hasher.combine(questions.count)
            for q in questions {
                hasher.combine(q.id)
                hasher.combine(q.status.rawValue)
                hasher.combine(q.answers?.count ?? 0)
                for ans in q.answers ?? [] {
                    hasher.combine(ans.questionID)
                    hasher.combine(ans.selectedOptionIDs)
                    hasher.combine(ans.otherText)
                }
            }
        }
        if let todos = msg.todoItems {
            hasher.combine(todos.count)
            for t in todos {
                hasher.combine(t.id)
                hasher.combine(t.status.rawValue)
                hasher.combine(t.title)
                hasher.combine(t.activeForm)
            }
        }
        if let blocks = msg.uiBlocks {
            hasher.combine(blocks.count)
            for b in blocks {
                hasher.combine(b.blockID)
                hasher.combine(b.type.rawValue)
                hasher.combine(b.chart?.title)
                hasher.combine(b.chart?.series.count)
                hasher.combine(b.widget?.title)
                hasher.combine(b.widget?.widgetType.rawValue)
            }
        }
        if let attachments = msg.attachments {
            hasher.combine(attachments.count)
            for att in attachments {
                hasher.combine(att.id)
                hasher.combine(att.filename)
                hasher.combine(att.status.rawValue)
                hasher.combine(att.thumbnailURL)
            }
        }
        return hasher.finalize()
    }

    public func makeUIView(context: Context) -> UICollectionView {
        var listConfig = UICollectionLayoutListConfiguration(appearance: .plain)
        listConfig.showsSeparators = false
        listConfig.backgroundColor = .clear
        let layout = UICollectionViewCompositionalLayout.list(using: listConfig)

        let cv = UICollectionView(frame: .zero, collectionViewLayout: layout)
        cv.backgroundColor = .clear
        cv.alwaysBounceVertical = true
        cv.keyboardDismissMode = .interactive
        cv.contentInsetAdjustmentBehavior = .never
        cv.delegate = context.coordinator

        context.coordinator.configure(collectionView: cv)
        return cv
    }

    public func updateUIView(_ uiView: UICollectionView, context: Context) {
        context.coordinator.parent = self
        context.coordinator.syncInsets(top: topInset, bottom: bottomInset)
        context.coordinator.applyLatestData()
    }

    // MARK: - Coordinator

    @MainActor
    public final class Coordinator: NSObject, UICollectionViewDelegate {
        enum Section: Hashable {
            case main
        }

        enum RowItem: Hashable {
            case message(String)
            case shimmerTail
        }

        var parent: BottomAnchoredChatList
        private weak var collectionView: UICollectionView?
        private var dataSource: UICollectionViewDiffableDataSource<Section, RowItem>?
        private var didInitialAnchor = false
        private var isFollowingBottom = true
        private var isLoadingOlder = false
        private var unseenCountWhileAway = 0
        private var lastMessageCount = 0
        private var itemHashes: [RowItem: Int] = [:]
        private var lastOrderedItems: [RowItem] = []
        private var pendingPrependAnchor: (previousHeight: CGFloat, previousOffsetY: CGFloat)?
        private nonisolated(unsafe) var languageObserver: NSObjectProtocol?
        internal private(set) var pendingScrollToSeq: Int64?
        internal private(set) var pendingScrollToMessageID: String?

        init(parent: BottomAnchoredChatList) {
            self.parent = parent
            super.init()
            self.languageObserver = NotificationCenter.default.addObserver(
                forName: .fairyUILanguageDidChange,
                object: nil,
                queue: .main
            ) { [weak self] _ in
                Task { @MainActor [weak self] in
                    self?.handleUILanguageChange()
                }
            }
        }

        deinit {
            if let observer = languageObserver {
                NotificationCenter.default.removeObserver(observer)
            }
        }

        private func handleUILanguageChange() {
            ChatTimelineHelper.invalidateCachedFormatters()
            itemHashes.removeAll()
            applyLatestData()
            collectionView?.reloadData()
        }

        func configure(collectionView: UICollectionView) {
            self.collectionView = collectionView
            parent.scrollController.bind(
                scrollToBottom: { [weak self] animated in
                    self?.scrollToBottom(animated: animated)
                },
                scrollToSeq: { [weak self] targetSeq in
                    self?.scrollToMessage(seq: targetSeq)
                },
                scrollToMessageID: { [weak self] targetID in
                    self?.scrollToMessage(id: targetID)
                }
            )

            let registration = UICollectionView.CellRegistration<UICollectionViewCell, RowItem> { [weak self] cell, _, item in
                guard let self else { return }
                cell.backgroundConfiguration = UIBackgroundConfiguration.clear()
                let width = max(240, (self.collectionView?.bounds.width ?? 390) - 28)

                switch item {
                case .message(let key):
                    guard let index = self.parent.messages.firstIndex(where: { $0.id == key }) else { return }
                    let keyed = self.parent.messages[index]
                    let prevMsg = index > 0 ? self.parent.messages[index - 1].message : nil
                    let showTime = ChatTimelineHelper.shouldShowTimestamp(previous: prevMsg, current: keyed.message)
                    let groupPos = ChatTimelineHelper.assistantGroupPosition(messages: self.parent.messages, at: index)

                    cell.contentConfiguration = UIHostingConfiguration {
                        ChatMessageRowView(
                            bot: self.parent.bot,
                            keyed: keyed,
                            showTimestamp: showTime,
                            groupPosition: groupPos,
                            availableWidth: width,
                            draftStore: self.parent.draftStore,
                            apiClient: self.parent.apiClient,
                            onQuoteReply: { self.parent.onQuoteReply(keyed.message) },
                            onRetryFailed: { self.parent.onRetryFailed(keyed.message) },
                            onDecideApproval: self.parent.onDecideApproval,
                            onDecideBrowserHandoff: self.parent.onDecideBrowserHandoff,
                            onOpenBrowserHandoffQR: self.parent.onOpenBrowserHandoffQR,
                            onSubmitQuestion: self.parent.onSubmitQuestion,
                            onSummaryAction: self.parent.onSummaryAction,
                            onOpenImageLightbox: self.parent.onOpenImageLightbox
                        )
                    }
                    .margins(.all, 0)

                case .shimmerTail:
                    let trimmedStatus = self.parent.activeStatusText?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                    let status = trimmedStatus.isEmpty
                        ? FairyL10n.string("chat.thinking")
                        : trimmedStatus
                    cell.contentConfiguration = UIHostingConfiguration {
                        ShimmerStatusRow(
                            bot: self.parent.bot,
                            statusText: status,
                            signals: self.parent.moodSignals
                        )
                        .padding(.horizontal, 14)
                        .padding(.vertical, 6)
                    }
                    .margins(.all, 0)
                }
            }

            let ds = UICollectionViewDiffableDataSource<Section, RowItem>(collectionView: collectionView) { cv, indexPath, item in
                cv.dequeueConfiguredReusableCell(using: registration, for: indexPath, item: item)
            }
            self.dataSource = ds
            syncInsets(top: parent.topInset, bottom: parent.bottomInset)
            applyLatestData()
        }

        func syncInsets(top: CGFloat, bottom: CGFloat) {
            guard let cv = collectionView else { return }
            let target = UIEdgeInsets(top: top, left: 0, bottom: bottom, right: 0)
            if cv.contentInset != target {
                let wasFollowing = isFollowingBottom
                cv.contentInset = target
                cv.verticalScrollIndicatorInsets = target
                if wasFollowing && didInitialAnchor {
                    scrollToBottom(animated: false)
                }
            }
        }

        func applyLatestData() {
            guard let ds = dataSource, collectionView != nil else { return }

            let showShimmer = parent.isRunning || (parent.activeStatusText != nil && !(parent.activeStatusText ?? "").isEmpty)
            var orderedItems = parent.messages.map { RowItem.message($0.id) }
            if showShimmer {
                orderedItems.append(.shimmerTail)
            }

            // Compute per-item content hashes so ONLY mutated rows are reconfigured (P1-5).
            var nextHashes: [RowItem: Int] = [:]
            nextHashes.reserveCapacity(orderedItems.count)
            for (index, keyed) in parent.messages.enumerated() {
                let prevMsg = index > 0 ? parent.messages[index - 1].message : nil
                let showTime = ChatTimelineHelper.shouldShowTimestamp(previous: prevMsg, current: keyed.message)
                let groupPos = ChatTimelineHelper.assistantGroupPosition(messages: parent.messages, at: index)
                nextHashes[.message(keyed.id)] = hashForMessage(
                    keyed: keyed,
                    showTimestamp: showTime,
                    groupPosition: groupPos
                )
            }
            if showShimmer {
                nextHashes[.shimmerTail] = hashForShimmer()
            }

            let existingSet = Set(ds.snapshot().itemIdentifiers)
            let changedExisting = orderedItems.filter { item in
                existingSet.contains(item) && itemHashes[item] != nextHashes[item]
            }

            let previousFirstMessage = lastOrderedItems.first {
                if case .message = $0 { return true }
                return false
            }
            let currentFirstMessage = orderedItems.first {
                if case .message = $0 { return true }
                return false
            }
            let structureChanged = (orderedItems != lastOrderedItems)
            guard structureChanged || !changedExisting.isEmpty else { return }

            itemHashes = nextHashes
            lastOrderedItems = orderedItems

            var snapshot = NSDiffableDataSourceSnapshot<Section, RowItem>()
            snapshot.appendSections([.main])
            snapshot.appendItems(orderedItems, toSection: .main)
            if !changedExisting.isEmpty {
                snapshot.reconfigureItems(changedExisting)
            }

            let oldCount = lastMessageCount
            let newCount = parent.messages.count
            lastMessageCount = newCount

            // Consume `pendingPrependAnchor` ONLY on verified head prepend (first message changed & count grew)
            // so concurrent bottom SSE messages during older-page loading never consume the anchor (R2-P2-1).
            let didPrependAtHead = (newCount > oldCount)
                && (previousFirstMessage != nil)
                && (currentFirstMessage != previousFirstMessage)
            let prependAnchor = didPrependAtHead ? pendingPrependAnchor : nil
            if prependAnchor != nil {
                pendingPrependAnchor = nil
            }

            CATransaction.begin()
            CATransaction.setDisableActions(true)
            ds.apply(snapshot, animatingDifferences: false) { [weak self] in
                guard let self, let cv = self.collectionView else { return }

                if let anchor = prependAnchor {
                    cv.layoutIfNeeded()
                    let deltaH = cv.contentSize.height - anchor.previousHeight
                    if deltaH > 0 {
                        let targetY = max(-cv.contentInset.top, anchor.previousOffsetY + deltaH)
                        cv.setContentOffset(CGPoint(x: 0, y: targetY), animated: false)
                    }
                    return
                }

                if let targetSeq = self.pendingScrollToSeq,
                   let match = self.parent.messages.first(where: { $0.message.seq == targetSeq }),
                   let indexPath = ds.indexPath(for: .message(match.id)) {
                    self.pendingScrollToSeq = nil
                    self.didInitialAnchor = true
                    self.isFollowingBottom = false
                    cv.scrollToItem(at: indexPath, at: .centeredVertically, animated: false)
                    return
                }

                if let targetMessageID = self.pendingScrollToMessageID,
                   let match = self.parent.messages.first(where: { $0.message.id == targetMessageID }),
                   let indexPath = ds.indexPath(for: .message(match.id)) {
                    self.pendingScrollToMessageID = nil
                    self.didInitialAnchor = true
                    self.isFollowingBottom = false
                    cv.scrollToItem(at: indexPath, at: .centeredVertically, animated: false)
                    return
                }

                if !self.didInitialAnchor && !self.parent.messages.isEmpty {
                    self.didInitialAnchor = true
                    self.isFollowingBottom = true
                    self.scrollToBottom(animated: false)
                } else if self.isFollowingBottom {
                    self.scrollToBottom(animated: false)
                } else if newCount > oldCount {
                    self.unseenCountWhileAway += (newCount - oldCount)
                    self.parent.onAwayFromBottomChanged(true, self.unseenCountWhileAway)
                }

                // If a bottom SSE update arrived while older-page load is still in flight, refresh the
                // anchor height so the eventual head-prepend compensation only adds the prepended height.
                if self.pendingPrependAnchor != nil {
                    cv.layoutIfNeeded()
                    self.pendingPrependAnchor = (
                        previousHeight: cv.contentSize.height,
                        previousOffsetY: cv.contentOffset.y
                    )
                }
            }
            CATransaction.commit()
        }

        private func hashForMessage(
            keyed: KeyedMessage,
            showTimestamp: Bool,
            groupPosition: ChatTimelineHelper.BubbleGroupPosition
        ) -> Int {
            BottomAnchoredChatList.computeMessageHash(
                keyed: keyed,
                showTimestamp: showTimestamp,
                groupPosition: groupPosition,
                botColorRaw: parent.bot.normalizedColor.rawValue,
                localeCode: FairyLanguageStore.shared.resolvedBundleCode
            )
        }

        private func hashForShimmer() -> Int {
            var hasher = Hasher()
            hasher.combine(FairyLanguageStore.shared.resolvedBundleCode)
            hasher.combine(parent.activeStatusText)
            hasher.combine(parent.moodSignals.hasPendingApprovalOrQuestion)
            hasher.combine(parent.moodSignals.hasActiveTool)
            hasher.combine(parent.moodSignals.isStreamingOrThinking)
            hasher.combine(parent.bot.normalizedShape.rawValue)
            hasher.combine(parent.bot.normalizedColor.rawValue)
            return hasher.finalize()
        }

        func scrollToBottom(animated: Bool) {
            guard let cv = collectionView else { return }
            cv.layoutIfNeeded()
            let maxOffsetY = max(
                -cv.contentInset.top,
                cv.contentSize.height - cv.bounds.height + cv.contentInset.bottom
            )
            cv.setContentOffset(CGPoint(x: 0, y: maxOffsetY), animated: animated)
            isFollowingBottom = true
            if unseenCountWhileAway != 0 {
                unseenCountWhileAway = 0
                parent.onAwayFromBottomChanged(false, 0)
            } else {
                parent.onAwayFromBottomChanged(false, 0)
            }
        }

        func scrollToMessage(seq: Int64) {
            if let cv = collectionView,
               let ds = dataSource,
               let match = parent.messages.first(where: { $0.message.seq == seq }),
               let indexPath = ds.indexPath(for: .message(match.id)) {
                pendingScrollToSeq = nil
                didInitialAnchor = true
                isFollowingBottom = false
                cv.scrollToItem(at: indexPath, at: .centeredVertically, animated: true)
            } else {
                // Defer until the target message enters the diffable snapshot (P2-4).
                pendingScrollToSeq = seq
            }
        }

        func scrollToMessage(id: String) {
            if let cv = collectionView,
               let ds = dataSource,
               let match = parent.messages.first(where: { $0.message.id == id }),
               let indexPath = ds.indexPath(for: .message(match.id)) {
                pendingScrollToMessageID = nil
                didInitialAnchor = true
                isFollowingBottom = false
                cv.scrollToItem(at: indexPath, at: .centeredVertically, animated: true)
            } else {
                pendingScrollToMessageID = id
            }
        }

        // MARK: - UIScrollViewDelegate

        public func scrollViewDidScroll(_ scrollView: UIScrollView) {
            guard didInitialAnchor else { return }
            let bottomOffset = scrollView.contentSize.height - scrollView.bounds.height + scrollView.contentInset.bottom
            let distanceFromBottom = bottomOffset - scrollView.contentOffset.y

            if scrollView.isTracking || scrollView.isDragging || scrollView.isDecelerating {
                let away = distanceFromBottom > 64
                if away != !isFollowingBottom {
                    isFollowingBottom = !away
                    if !away {
                        unseenCountWhileAway = 0
                    }
                    parent.onAwayFromBottomChanged(away, unseenCountWhileAway)
                }
            }

            // Silent top pagination (`before_seq`) with exact pixel offset preservation.
            if parent.hasMoreBefore,
               !isLoadingOlder,
               scrollView.contentOffset.y < (-scrollView.contentInset.top + 140),
               scrollView.contentSize.height > scrollView.bounds.height * 0.5 {
                triggerLoadOlder(in: scrollView)
            }
        }

        private func triggerLoadOlder(in scrollView: UIScrollView) {
            isLoadingOlder = true
            pendingPrependAnchor = (
                previousHeight: scrollView.contentSize.height,
                previousOffsetY: scrollView.contentOffset.y
            )

            Task { @MainActor [weak self] in
                guard let self else { return }
                let addedCount = await self.parent.onLoadOlder()
                if addedCount > 0 {
                    // Applies immediately if SwiftUI updateUIView hasn't already consumed `pendingPrependAnchor`.
                    self.applyLatestData()
                } else {
                    self.pendingPrependAnchor = nil
                }
                self.isLoadingOlder = false
            }
        }
    }
}

// MARK: - Assistant Bubble Layout Policy (Standalone Pure-Table Card vs Standard Bubble)

internal struct AssistantBubbleLayoutSpec: Equatable, Sendable {
    let isPureTableCard: Bool
    let markdownMaxWidth: CGFloat
    let usesBubbleChrome: Bool
    let usesTrailingSpacer: Bool
}

internal enum AssistantBubbleLayoutPolicy {
    static func resolve(
        message: MessageDTO,
        displayContent: String,
        availableWidth: CGFloat
    ) -> AssistantBubbleLayoutSpec {
        let hasAttachments = !(message.attachments ?? []).isEmpty
        let isPureTableCard = message.replyToPreview == nil
            && !hasAttachments
            && !displayContent.isEmpty
            && MarkdownBlockParser.isPureSingleMarkdownTable(displayContent)

        if isPureTableCard {
            return AssistantBubbleLayoutSpec(
                isPureTableCard: true,
                markdownMaxWidth: min(availableWidth, 560),
                usesBubbleChrome: false,
                usesTrailingSpacer: false
            )
        }

        let bubbleMaxWidth = min(availableWidth * 0.90, 560)
        return AssistantBubbleLayoutSpec(
            isPureTableCard: false,
            markdownMaxWidth: max(140, bubbleMaxWidth - 26),
            usesBubbleChrome: true,
            usesTrailingSpacer: true
        )
    }
}

// MARK: - Individual Chat Row View

internal struct ChatMessageRowView: View {
    let bot: BotDTO
    let keyed: KeyedMessage
    let showTimestamp: Bool
    let groupPosition: ChatTimelineHelper.BubbleGroupPosition
    let availableWidth: CGFloat
    @ObservedObject var draftStore: QuestionDraftStore
    let apiClient: FairyAPIClient?

    let onQuoteReply: () -> Void
    let onRetryFailed: () -> Void
    let onDecideApproval: (_ approvalID: String, _ approve: Bool, _ remember: Bool) async -> String?
    var onDecideBrowserHandoff: (_ handoffID: String, _ resume: Bool) async -> String? = { _, _ in nil }
    var onOpenBrowserHandoffQR: ((BrowserHandoffDTO) -> Void)? = nil
    let onSubmitQuestion: (_ questionID: String, _ answers: [ToolQuestionAnswerDTO]) async -> String?
    let onSummaryAction: (UISummaryActionDTO) -> Void
    let onOpenImageLightbox: ([AttachmentDTO], Int) -> Void

    private var message: MessageDTO { keyed.message }

    // V2.11 intra-group spacing = 6pt (3 + 3); cross-turn spacing = 15pt (7.5 + 7.5) per spec 14–16pt (P2-5).
    private var topPadding: CGFloat {
        switch groupPosition {
        case .middle, .last: return 3
        case .standalone, .first: return 7.5
        }
    }

    private var bottomPadding: CGFloat {
        switch groupPosition {
        case .first, .middle: return 3
        case .standalone, .last: return 7.5
        }
    }

    var body: some View {
        VStack(alignment: .center, spacing: 8) {
            if showTimestamp {
                Text(ChatTimelineHelper.formattedTimestamp(message.createdAt))
                    .font(.system(size: 11.5, weight: .medium))
                    .monospacedDigit()
                    .foregroundStyle(MonochromeTokens.inkMuted)
                    .padding(.top, 8)
                    .padding(.bottom, 2)
            }

            if message.role == .systemEvent {
                systemEventRow
            } else if message.role == .user {
                SwipeReplyRowWrapper(onTriggerReply: onQuoteReply) {
                    userBubbleRow
                }
            } else {
                SwipeReplyRowWrapper(onTriggerReply: onQuoteReply) {
                    assistantBubbleRow
                }
            }
        }
        .padding(.horizontal, 14)
        .padding(.top, topPadding)
        .padding(.bottom, bottomPadding)
    }

    // MARK: - V2.16 Frameless Centered System Event Row

    private var systemEventRow: some View {
        HStack(spacing: 5) {
            Image(systemName: SystemEventFormatter.systemImageName(for: message))
                .font(.system(size: 12, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkMuted)
            Text(SystemEventFormatter.displayText(for: message, locale: FairyLanguageStore.shared.resolvedBundleCode))
                .font(.system(size: 12.5, weight: .regular))
                .foregroundStyle(MonochromeTokens.inkMuted)
                .multilineTextAlignment(.center)
        }
        .padding(.vertical, 4)
        .frame(maxWidth: .infinity, alignment: .center)
    }

    // MARK: - User Bubble (Isolated V5.5 WCAG AA Channel)

    private var userBubbleRow: some View {
        let maxBubbleWidth = min(availableWidth * 0.80, 320)
        let bgColor = MonochromeTokens.userBubbleBackground(for: bot.normalizedColor)
        let fgColor = MonochromeTokens.userBubbleForeground(for: bot.normalizedColor)

        return HStack(alignment: .bottom, spacing: 6) {
            Spacer(minLength: 40)

            VStack(alignment: .trailing, spacing: 4) {
                VStack(alignment: .leading, spacing: 6) {
                    if let quote = message.replyToPreview {
                        quoteInsideBubble(quote, foreground: fgColor.opacity(0.85), barColor: fgColor.opacity(0.45))
                    }
                    if let attachments = message.attachments, !attachments.isEmpty {
                        MessageAttachmentsView(
                            attachments: attachments,
                            isUserBubble: true,
                            foregroundColor: fgColor,
                            apiClient: apiClient,
                            onOpenImageLightbox: onOpenImageLightbox
                        )
                    }
                    if !keyed.displayContent.isEmpty {
                        Text(keyed.displayContent)
                            .font(.system(size: 15.5))
                            .foregroundStyle(fgColor)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .padding(.horizontal, 13)
                .padding(.vertical, 10)
                .frame(maxWidth: maxBubbleWidth, alignment: .leading)
                .background(
                    UnevenRoundedRectangle(
                        topLeadingRadius: 18,
                        bottomLeadingRadius: 18,
                        bottomTrailingRadius: 6,
                        topTrailingRadius: 18,
                        style: .continuous
                    )
                    .fill(bgColor)
                )
                .contextMenu {
                    Button {
                        UIPasteboard.general.string = keyed.displayContent
                        FairyHaptics.selection()
                    } label: {
                        Label(FairyL10n.string("common.copy", locale: FairyLanguageStore.shared.resolvedBundleCode), systemImage: "doc.on.doc")
                    }
                    Button {
                        onQuoteReply()
                    } label: {
                        Label(FairyL10n.string("chat.action.quote", locale: FairyLanguageStore.shared.resolvedBundleCode), systemImage: "arrowshape.turn.up.left")
                    }
                    if message.status == .failed {
                        Button {
                            onRetryFailed()
                        } label: {
                            Label(FairyL10n.string("chat.message.resend", locale: FairyLanguageStore.shared.resolvedBundleCode), systemImage: "arrow.clockwise")
                        }
                    }
                }

                if message.status == .failed {
                    Button {
                        FairyHaptics.medium()
                        onRetryFailed()
                    } label: {
                        HStack(spacing: 4) {
                            Image(systemName: "exclamationmark.circle.fill")
                                .font(.system(size: 12))
                            Text(FairyL10n.string("chat.message.send_failed_tap_retry", locale: FairyLanguageStore.shared.resolvedBundleCode))
                                .font(.system(size: 12, weight: .medium))
                        }
                        .foregroundStyle(MonochromeTokens.semanticDanger)
                        .padding(.vertical, 2)
                    }
                    .buttonStyle(.plain)
                }
            }
        }
    }

    // MARK: - Assistant Bubble + Rich Cards (V2.11 Grouped Corners)

    private var assistantBubbleRow: some View {
        let cardWidth = min(availableWidth * 0.94, 560)
        let topLeading: CGFloat = (groupPosition == .middle || groupPosition == .last) ? 6 : 18
        let bottomLeading: CGFloat = (groupPosition == .first || groupPosition == .middle) ? 6 : 18
        let layout = AssistantBubbleLayoutPolicy.resolve(
            message: message,
            displayContent: keyed.displayContent,
            availableWidth: availableWidth
        )

        return VStack(alignment: .leading, spacing: 8) {
            let hasAttachments = !(message.attachments ?? []).isEmpty
            if !keyed.displayContent.isEmpty || message.replyToPreview != nil || hasAttachments {
                if layout.isPureTableCard {
                    MarkdownMessageView(
                        messageID: keyed.id,
                        markdown: keyed.displayContent,
                        isStreaming: message.status == .streaming,
                        maxWidth: layout.markdownMaxWidth,
                        textColor: MonochromeTokens.inkPrimaryUI,
                        onQuoteReply: onQuoteReply
                    )
                    .frame(maxWidth: layout.markdownMaxWidth, alignment: .leading)
                } else {
                    HStack {
                        VStack(alignment: .leading, spacing: 6) {
                            if let quote = message.replyToPreview {
                                quoteInsideBubble(
                                    quote,
                                    foreground: MonochromeTokens.inkSecondary,
                                    barColor: MonochromeTokens.hairlineDefault
                                )
                            }
                            if let attachments = message.attachments, !attachments.isEmpty {
                                MessageAttachmentsView(
                                    attachments: attachments,
                                    isUserBubble: false,
                                    foregroundColor: MonochromeTokens.inkPrimary,
                                    apiClient: apiClient,
                                    onOpenImageLightbox: onOpenImageLightbox
                                )
                            }
                            if !keyed.displayContent.isEmpty {
                                MarkdownMessageView(
                                    messageID: keyed.id,
                                    markdown: keyed.displayContent,
                                    isStreaming: message.status == .streaming,
                                    maxWidth: layout.markdownMaxWidth,
                                    textColor: MonochromeTokens.inkPrimaryUI,
                                    onQuoteReply: onQuoteReply
                                )
                            }
                        }
                        .padding(.horizontal, 13)
                        .padding(.vertical, 10)
                        .background(
                            UnevenRoundedRectangle(
                                topLeadingRadius: topLeading,
                                bottomLeadingRadius: bottomLeading,
                                bottomTrailingRadius: 18,
                                topTrailingRadius: 18,
                                style: .continuous
                            )
                            .fill(MonochromeTokens.assistantBubble)
                        )
                        .overlay(
                            UnevenRoundedRectangle(
                                topLeadingRadius: topLeading,
                                bottomLeadingRadius: bottomLeading,
                                bottomTrailingRadius: 18,
                                topTrailingRadius: 18,
                                style: .continuous
                            )
                            .strokeBorder(MonochromeTokens.hairlineSubtle, lineWidth: MonochromeTokens.hairlineWidth)
                        )
                        .modifier(
                            AssistantNonTextContextMenuModifier(
                                isEnabled: keyed.displayContent.isEmpty,
                                onQuoteReply: onQuoteReply
                            )
                        )
                        Spacer(minLength: 16)
                    }
                }
            }

            if let todos = message.todoItems, !todos.isEmpty {
                TodoBarView(items: todos)
                    .frame(maxWidth: cardWidth, alignment: .leading)
            }

            if let uiBlocks = message.uiBlocks, !uiBlocks.isEmpty {
                ForEach(uiBlocks) { block in
                    if block.type == .chart, let chart = block.chart {
                        ChartCardView(spec: chart, availableWidth: cardWidth)
                            .frame(maxWidth: cardWidth, alignment: .leading)
                    } else if block.type == .widget, let widget = block.widget {
                        WidgetCardView(spec: widget, onSummaryAction: onSummaryAction)
                            .frame(maxWidth: cardWidth, alignment: .leading)
                    }
                }
            }

            if let approvals = message.approvals, !approvals.isEmpty {
                ForEach(approvals) { approval in
                    ApprovalCardView(approval: approval, apiClient: apiClient) { approve, remember in
                        await onDecideApproval(approval.id, approve, remember)
                    }
                    .frame(maxWidth: cardWidth, alignment: .leading)
                }
            }

            if let handoffs = message.browserHandoffs, !handoffs.isEmpty {
                ForEach(handoffs) { handoff in
                    BrowserHandoffCardView(
                        handoff: handoff,
                        apiClient: apiClient,
                        onOpenQRSheet: onOpenBrowserHandoffQR
                    ) { resume in
                        await onDecideBrowserHandoff(handoff.id, resume)
                    }
                    .frame(maxWidth: cardWidth, alignment: .leading)
                }
            }

            if let questions = message.questions, !questions.isEmpty {
                ForEach(questions) { question in
                    QuestionCardView(question: question, draftStore: draftStore) { answers in
                        await onSubmitQuestion(question.id, answers)
                    }
                    .frame(maxWidth: cardWidth, alignment: .leading)
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func quoteInsideBubble(_ quote: QuoteReplyPreviewDTO, foreground: Color, barColor: Color) -> some View {
        HStack(spacing: 7) {
            RoundedRectangle(cornerRadius: 1)
                .fill(barColor)
                .frame(width: 2)
            Text(quote.snippet)
                .font(.system(size: 12.5))
                .foregroundStyle(foreground)
                .lineLimit(2)
        }
        .padding(.vertical, 2)
    }
}

/// Attaches a SwiftUI context menu only to non-Markdown assistant bubbles (e.g. attachment-only
/// bubbles) so `UIContextMenuInteraction` never hijacks `Litext` text selection on `MarkdownMessageView`.
private struct AssistantNonTextContextMenuModifier: ViewModifier {
    let isEnabled: Bool
    let onQuoteReply: () -> Void

    @ViewBuilder
    func body(content: Content) -> some View {
        if isEnabled {
            content.contextMenu {
                Button {
                    onQuoteReply()
                } label: {
                    Label(
                        FairyL10n.string("chat.action.quote", locale: FairyLanguageStore.shared.resolvedBundleCode),
                        systemImage: "arrowshape.turn.up.left"
                    )
                }
            }
        } else {
            content
        }
    }
}
