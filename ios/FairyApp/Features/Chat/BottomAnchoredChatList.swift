import FairyCore
import SwiftUI
import UIKit

/// Formatting helper for centered chat timeline timestamps (`>= 5 min` gap or cross-day).
public enum ChatTimelineHelper {
    public static let timestampGapSeconds: TimeInterval = 5 * 60

    public static func shouldShowTimestamp(previous: MessageDTO?, current: MessageDTO) -> Bool {
        guard let previous else { return true }
        let cal = Calendar.current
        if !cal.isDate(previous.createdAt, inSameDayAs: current.createdAt) {
            return true
        }
        return current.createdAt.timeIntervalSince(previous.createdAt) >= timestampGapSeconds
    }

    public static func formattedTimestamp(_ date: Date, now: Date = Date()) -> String {
        let cal = Calendar.current
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "zh_CN")
        if cal.isDateInToday(date) {
            formatter.dateFormat = "HH:mm"
        } else if cal.isDateInYesterday(date) {
            formatter.dateFormat = "'昨天' HH:mm"
        } else if cal.component(.year, from: date) == cal.component(.year, from: now) {
            formatter.dateFormat = "M月d日 HH:mm"
        } else {
            formatter.dateFormat = "yyyy年M月d日 HH:mm"
        }
        return formatter.string(from: date)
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

/// Controller allowing `ChatView` to programmatically scroll `BottomAnchoredChatList` to bottom or a target `seq`.
@MainActor
public final class ChatScrollController: ObservableObject {
    var scrollToBottomAction: ((Bool) -> Void)?
    var scrollToSeqAction: ((Int64) -> Void)?

    public init() {}

    public func scrollToBottom(animated: Bool = true) {
        scrollToBottomAction?(animated)
    }

    public func scrollToMessage(seq: Int64) {
        scrollToSeqAction?(seq)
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
    public let bottomInset: CGFloat
    public let topInset: CGFloat

    public let onLoadOlder: () async -> Int
    public let onQuoteReply: (MessageDTO) -> Void
    public let onRetryFailed: (MessageDTO) -> Void
    public let onDecideApproval: (_ approvalID: String, _ approve: Bool, _ remember: Bool) -> Void
    public let onSubmitQuestion: (_ questionID: String, _ answers: [ToolQuestionAnswerDTO]) -> Void
    public let onSummaryAction: (UISummaryActionDTO) -> Void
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
        bottomInset: CGFloat,
        topInset: CGFloat,
        onLoadOlder: @escaping () async -> Int,
        onQuoteReply: @escaping (MessageDTO) -> Void,
        onRetryFailed: @escaping (MessageDTO) -> Void,
        onDecideApproval: @escaping (_ approvalID: String, _ approve: Bool, _ remember: Bool) -> Void,
        onSubmitQuestion: @escaping (_ questionID: String, _ answers: [ToolQuestionAnswerDTO]) -> Void,
        onSummaryAction: @escaping (UISummaryActionDTO) -> Void,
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
        self.bottomInset = bottomInset
        self.topInset = topInset
        self.onLoadOlder = onLoadOlder
        self.onQuoteReply = onQuoteReply
        self.onRetryFailed = onRetryFailed
        self.onDecideApproval = onDecideApproval
        self.onSubmitQuestion = onSubmitQuestion
        self.onSummaryAction = onSummaryAction
        self.onAwayFromBottomChanged = onAwayFromBottomChanged
    }

    public func makeCoordinator() -> Coordinator {
        Coordinator(parent: self)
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
        private var lastMessageSignature = ""

        init(parent: BottomAnchoredChatList) {
            self.parent = parent
        }

        func configure(collectionView: UICollectionView) {
            self.collectionView = collectionView
            parent.scrollController.scrollToBottomAction = { [weak self] animated in
                self?.scrollToBottom(animated: animated)
            }
            parent.scrollController.scrollToSeqAction = { [weak self] targetSeq in
                self?.scrollToMessage(seq: targetSeq)
            }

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
                            onQuoteReply: { self.parent.onQuoteReply(keyed.message) },
                            onRetryFailed: { self.parent.onRetryFailed(keyed.message) },
                            onDecideApproval: self.parent.onDecideApproval,
                            onSubmitQuestion: self.parent.onSubmitQuestion,
                            onSummaryAction: self.parent.onSummaryAction
                        )
                    }
                    .margins(.all, 0)

                case .shimmerTail:
                    let status = self.parent.activeStatusText ?? "思考中..."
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
            guard let ds = dataSource, let cv = collectionView else { return }

            let showShimmer = parent.isRunning || (parent.activeStatusText != nil && !(parent.activeStatusText ?? "").isEmpty)
            let signature = buildSignature(showShimmer: showShimmer)
            guard signature != lastMessageSignature else { return }
            lastMessageSignature = signature

            var snapshot = NSDiffableDataSourceSnapshot<Section, RowItem>()
            snapshot.appendSections([.main])
            let rowItems = parent.messages.map { RowItem.message($0.id) }
            snapshot.appendItems(rowItems, toSection: .main)
            if showShimmer {
                snapshot.appendItems([.shimmerTail], toSection: .main)
            }

            let oldCount = lastMessageCount
            let newCount = parent.messages.count
            lastMessageCount = newCount

            // Reconfigure visible/changed items cleanly without animated row flicker during streaming.
            if !rowItems.isEmpty {
                let existing = Set(ds.snapshot().itemIdentifiers)
                let toReconfigure = rowItems.filter { existing.contains($0) }
                if !toReconfigure.isEmpty {
                    snapshot.reconfigureItems(toReconfigure)
                }
            }
            if showShimmer, ds.snapshot().itemIdentifiers.contains(.shimmerTail) {
                snapshot.reconfigureItems([.shimmerTail])
            }

            CATransaction.begin()
            CATransaction.setDisableActions(true)
            ds.apply(snapshot, animatingDifferences: false) { [weak self] in
                guard let self else { return }
                if !self.didInitialAnchor && !rowItems.isEmpty {
                    self.didInitialAnchor = true
                    self.isFollowingBottom = true
                    self.scrollToBottom(animated: false)
                } else if self.isFollowingBottom {
                    self.scrollToBottom(animated: false)
                } else if newCount > oldCount {
                    self.unseenCountWhileAway += (newCount - oldCount)
                    self.parent.onAwayFromBottomChanged(true, self.unseenCountWhileAway)
                }
            }
            CATransaction.commit()
            _ = cv
        }

        private func buildSignature(showShimmer: Bool) -> String {
            var parts: [String] = []
            parts.reserveCapacity(parent.messages.count + 2)
            for item in parent.messages {
                let approvalsSig = (item.message.approvals ?? []).map { "\($0.id):\($0.status.rawValue)" }.joined(separator: ",")
                let questionsSig = (item.message.questions ?? []).map { "\($0.id):\($0.status.rawValue)" }.joined(separator: ",")
                let blocksCount = item.message.uiBlocks?.count ?? 0
                let todosCount = item.message.todoItems?.count ?? 0
                parts.append("\(item.id)|\(item.message.status.rawValue)|\(item.displayContent.count)|\(approvalsSig)|\(questionsSig)|\(blocksCount)|\(todosCount)")
            }
            parts.append("shimmer:\(showShimmer):\(parent.activeStatusText ?? "")")
            return parts.joined(separator: ";")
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
            guard let cv = collectionView,
                  let ds = dataSource,
                  let match = parent.messages.first(where: { $0.message.seq == seq }),
                  let indexPath = ds.indexPath(for: .message(match.id)) else {
                return
            }
            isFollowingBottom = false
            cv.scrollToItem(at: indexPath, at: .centeredVertically, animated: true)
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
            let previousHeight = scrollView.contentSize.height
            let previousOffsetY = scrollView.contentOffset.y

            Task { @MainActor [weak self] in
                guard let self else { return }
                let addedCount = await self.parent.onLoadOlder()
                if addedCount > 0, let cv = self.collectionView {
                    CATransaction.begin()
                    CATransaction.setDisableActions(true)
                    self.applyLatestData()
                    cv.layoutIfNeeded()
                    let deltaH = cv.contentSize.height - previousHeight
                    if deltaH > 0 {
                        cv.setContentOffset(CGPoint(x: 0, y: previousOffsetY + deltaH), animated: false)
                    }
                    CATransaction.commit()
                }
                self.isLoadingOlder = false
            }
        }
    }
}

// MARK: - Individual Chat Row View

private struct ChatMessageRowView: View {
    let bot: BotDTO
    let keyed: KeyedMessage
    let showTimestamp: Bool
    let groupPosition: ChatTimelineHelper.BubbleGroupPosition
    let availableWidth: CGFloat
    @ObservedObject var draftStore: QuestionDraftStore

    let onQuoteReply: () -> Void
    let onRetryFailed: () -> Void
    let onDecideApproval: (_ approvalID: String, _ approve: Bool, _ remember: Bool) -> Void
    let onSubmitQuestion: (_ questionID: String, _ answers: [ToolQuestionAnswerDTO]) -> Void
    let onSummaryAction: (UISummaryActionDTO) -> Void

    private var message: MessageDTO { keyed.message }

    private var topPadding: CGFloat {
        switch groupPosition {
        case .middle, .last: return 3
        case .standalone, .first: return 6
        }
    }

    private var bottomPadding: CGFloat {
        switch groupPosition {
        case .first, .middle: return 3
        case .standalone, .last: return 6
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
            Image(systemName: "clock")
                .font(.system(size: 12, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkMuted)
            Text(SystemEventFormatter.displayText(for: message))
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
                    Text(keyed.displayContent)
                        .font(.system(size: 15.5))
                        .foregroundStyle(fgColor)
                        .fixedSize(horizontal: false, vertical: true)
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
                        Label("复制", systemImage: "doc.on.doc")
                    }
                    Button {
                        onQuoteReply()
                    } label: {
                        Label("引用回复", systemImage: "arrowshape.turn.up.left")
                    }
                    if message.status == .failed {
                        Button {
                            onRetryFailed()
                        } label: {
                            Label("重新发送", systemImage: "arrow.clockwise")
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
                            Text("发送失败 · 点按重发")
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
        let bubbleMaxWidth = min(availableWidth * 0.90, 560)
        let cardWidth = min(availableWidth * 0.94, 560)
        let topLeading: CGFloat = (groupPosition == .middle || groupPosition == .last) ? 6 : 18
        let bottomLeading: CGFloat = (groupPosition == .first || groupPosition == .middle) ? 6 : 18

        return VStack(alignment: .leading, spacing: 8) {
            if !keyed.displayContent.isEmpty || message.replyToPreview != nil {
                HStack {
                    VStack(alignment: .leading, spacing: 6) {
                        if let quote = message.replyToPreview {
                            quoteInsideBubble(
                                quote,
                                foreground: MonochromeTokens.inkSecondary,
                                barColor: MonochromeTokens.hairlineDefault
                            )
                        }
                        if !keyed.displayContent.isEmpty {
                            MarkdownMessageView(
                                markdown: keyed.displayContent,
                                isStreaming: message.status == .streaming,
                                maxWidth: max(140, bubbleMaxWidth - 26),
                                textColor: MonochromeTokens.inkPrimaryUI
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
                    .contextMenu {
                        Button {
                            UIPasteboard.general.string = keyed.displayContent
                            FairyHaptics.selection()
                        } label: {
                            Label("复制", systemImage: "doc.on.doc")
                        }
                        Button {
                            onQuoteReply()
                        } label: {
                            Label("引用回复", systemImage: "arrowshape.turn.up.left")
                        }
                    }
                    Spacer(minLength: 16)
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
                    ApprovalCardView(approval: approval) { approve, remember in
                        onDecideApproval(approval.id, approve, remember)
                    }
                    .frame(maxWidth: cardWidth, alignment: .leading)
                }
            }

            if let questions = message.questions, !questions.isEmpty {
                ForEach(questions) { question in
                    QuestionCardView(question: question, draftStore: draftStore) { answers in
                        onSubmitQuestion(question.id, answers)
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
