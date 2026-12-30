import FairyCore
import SwiftUI

/// Persistent in-memory draft store keyed by `question.id` so user selections and custom text
/// are NEVER wiped when streaming ticks or cell reconfigurations occur.
@MainActor
public final class QuestionDraftStore: ObservableObject {
    public struct ItemDraft: Equatable, Sendable {
        public var selectedOptionIDs: Set<String> = []
        public var otherText: String = ""

        public init(selectedOptionIDs: Set<String> = [], otherText: String = "") {
            self.selectedOptionIDs = selectedOptionIDs
            self.otherText = otherText
        }
    }

    @Published public private(set) var draftsByCardID: [String: [String: ItemDraft]] = [:]

    public init() {}

    public func draft(cardID: String, itemID: String) -> ItemDraft {
        draftsByCardID[cardID]?[itemID] ?? ItemDraft()
    }

    public func toggleOption(cardID: String, itemID: String, optionID: String, multiSelect: Bool) {
        var cardDraft = draftsByCardID[cardID] ?? [:]
        var item = cardDraft[itemID] ?? ItemDraft()
        if multiSelect {
            if item.selectedOptionIDs.contains(optionID) {
                item.selectedOptionIDs.remove(optionID)
            } else {
                item.selectedOptionIDs.insert(optionID)
            }
        } else {
            item.selectedOptionIDs = [optionID]
        }
        cardDraft[itemID] = item
        draftsByCardID[cardID] = cardDraft
    }

    public func setOtherText(cardID: String, itemID: String, text: String) {
        var cardDraft = draftsByCardID[cardID] ?? [:]
        var item = cardDraft[itemID] ?? ItemDraft()
        item.otherText = text
        cardDraft[itemID] = item
        draftsByCardID[cardID] = cardDraft
    }

    public func buildAnswers(for question: QuestionDTO) -> [ToolQuestionAnswerDTO] {
        let cardDraft = draftsByCardID[question.id] ?? [:]
        return question.questions.map { item in
            let d = cardDraft[item.id] ?? ItemDraft()
            let orderedSelected = item.options.map(\.id).filter { d.selectedOptionIDs.contains($0) }
            let trimmedOther = d.otherText.trimmingCharacters(in: .whitespacesAndNewlines)
            return ToolQuestionAnswerDTO(
                questionID: item.id,
                selectedOptionIDs: orderedSelected.isEmpty ? nil : orderedSelected,
                otherText: trimmedOther.isEmpty ? nil : trimmedOther
            )
        }
    }

    public func canSubmit(question: QuestionDTO) -> Bool {
        let cardDraft = draftsByCardID[question.id] ?? [:]
        for item in question.questions {
            let d = cardDraft[item.id] ?? ItemDraft()
            let hasOther = !d.otherText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            if d.selectedOptionIDs.isEmpty && !hasOther {
                return false
            }
        }
        return !question.questions.isEmpty
    }

    public func clear(cardID: String) {
        draftsByCardID.removeValue(forKey: cardID)
    }
}

/// Interactive clarification question card (`fairy-ios-ui-spec-v1-0.md` §三.2):
/// - Monochrome single-select `Circle` / multi-select `18x18 r5` checkbox
/// - Custom text field
/// - Persisted draft via `QuestionDraftStore`
/// - Compact answered receipt state once terminal.
public struct QuestionCardView: View {
    public let question: QuestionDTO
    @ObservedObject public var draftStore: QuestionDraftStore
    public let onSubmit: ([ToolQuestionAnswerDTO]) async -> String?

    @Environment(\.locale) private var environmentLocale
    @State private var isSubmitting = false
    @State private var errorMessage: String?

    private var localeCode: String {
        let _ = environmentLocale
        return FairyLanguageStore.shared.resolvedBundleCode
    }

    public init(
        question: QuestionDTO,
        draftStore: QuestionDraftStore,
        onSubmit: @escaping ([ToolQuestionAnswerDTO]) async -> String?
    ) {
        self.question = question
        self.draftStore = draftStore
        self.onSubmit = onSubmit
    }

    public var body: some View {
        Group {
            if question.status.isTerminal {
                answeredCompactCard
            } else {
                pendingCard
            }
        }
        .animation(.easeInOut(duration: 0.24), value: question.status)
        .onChange(of: question.status) { _, _ in
            isSubmitting = false
            errorMessage = nil
        }
    }

    private var pendingCard: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack(spacing: 6) {
                Image(systemName: "questionmark.circle")
                    .font(.system(size: 14, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                Text(FairyL10n.string("chat.question.title", locale: localeCode))
                    .font(.system(size: 14, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
            }

            ForEach(question.questions) { item in
                questionItemSection(item)
            }

            let ready = draftStore.canSubmit(question: question) && !isSubmitting
            Button {
                guard ready else { return }
                isSubmitting = true
                errorMessage = nil
                FairyHaptics.medium()
                let answers = draftStore.buildAnswers(for: question)
                Task { @MainActor in
                    let err = await onSubmit(answers)
                    isSubmitting = false
                    errorMessage = err
                }
            } label: {
                Text(
                    FairyL10n.string(
                        isSubmitting ? "chat.question.submitting" : "chat.question.submit",
                        locale: localeCode
                    )
                )
                    .font(.system(size: 14, weight: .semibold))
                    .foregroundStyle(ready ? MonochromeTokens.accentText : MonochromeTokens.inkMuted)
                    .frame(maxWidth: .infinity)
                    .frame(height: 40)
                    .background(
                        ready ? MonochromeTokens.accentPrimary : MonochromeTokens.surfaceSecondary,
                        in: RoundedRectangle(cornerRadius: 10, style: .continuous)
                    )
            }
            .buttonStyle(FairyPressableButtonStyle())
            .disabled(!ready)

            if let errorMessage {
                Text(errorMessage)
                    .font(.system(size: 12, weight: .medium))
                    .foregroundStyle(MonochromeTokens.semanticDanger)
            }
        }
        .padding(14)
        .fairyCardSurface(cornerRadius: 16)
    }

    private func questionItemSection(_ item: ToolQuestionItemDTO) -> some View {
        let multi = item.multiSelect == true
        let draft = draftStore.draft(cardID: question.id, itemID: item.id)

        return VStack(alignment: .leading, spacing: 8) {
            Text(item.prompt)
                .font(.system(size: 14.5, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkPrimary)

            VStack(spacing: 6) {
                ForEach(item.options) { opt in
                    let isSelected = draft.selectedOptionIDs.contains(opt.id)
                    Button {
                        FairyHaptics.selection()
                        draftStore.toggleOption(
                            cardID: question.id,
                            itemID: item.id,
                            optionID: opt.id,
                            multiSelect: multi
                        )
                    } label: {
                        HStack(alignment: .top, spacing: 10) {
                            optionIndicator(multi: multi, selected: isSelected)
                                .padding(.top, 2)

                            VStack(alignment: .leading, spacing: 2) {
                                HStack(spacing: 6) {
                                    Text(opt.label)
                                        .font(.system(size: 14, weight: isSelected ? .semibold : .regular))
                                        .foregroundStyle(MonochromeTokens.inkPrimary)
                                    if opt.recommended == true {
                                        Text(FairyL10n.string("common.recommended", locale: localeCode))
                                            .font(.system(size: 11, weight: .medium))
                                            .foregroundStyle(MonochromeTokens.inkSecondary)
                                            .lineLimit(1)
                                            .padding(.horizontal, 6)
                                            .padding(.vertical, 2)
                                            .background(MonochromeTokens.surfaceSecondary, in: Capsule())
                                            .fixedSize()
                                            .layoutPriority(1)
                                    }
                                }
                                if let desc = opt.description, !desc.isEmpty {
                                    Text(desc)
                                        .font(.system(size: 12.5))
                                        .foregroundStyle(MonochromeTokens.inkMuted)
                                }
                            }
                            Spacer(minLength: 0)
                        }
                        .padding(.horizontal, 10)
                        .padding(.vertical, 9)
                        .background(
                            RoundedRectangle(cornerRadius: 10, style: .continuous)
                                .fill(isSelected ? MonochromeTokens.surfaceSecondary : MonochromeTokens.surfaceCanvas)
                        )
                        .overlay(
                            RoundedRectangle(cornerRadius: 10, style: .continuous)
                                .strokeBorder(
                                    isSelected ? MonochromeTokens.accentPrimary : MonochromeTokens.hairlineSubtle,
                                    lineWidth: isSelected ? 1.0 : MonochromeTokens.hairlineWidth
                                )
                        )
                    }
                    .buttonStyle(.plain)
                }
            }

            TextField(
                FairyL10n.string("common.custom_answer_placeholder", locale: localeCode),
                text: Binding(
                    get: { draftStore.draft(cardID: question.id, itemID: item.id).otherText },
                    set: { draftStore.setOtherText(cardID: question.id, itemID: item.id, text: $0) }
                )
            )
            .font(.system(size: 14))
            .padding(.horizontal, 10)
            .padding(.vertical, 9)
            .background(MonochromeTokens.surfaceCanvas, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .strokeBorder(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
            )
        }
    }

    @ViewBuilder
    private func optionIndicator(multi: Bool, selected: Bool) -> some View {
        if multi {
            ZStack {
                RoundedRectangle(cornerRadius: 5, style: .continuous)
                    .fill(selected ? MonochromeTokens.accentPrimary : Color.clear)
                    .frame(width: 18, height: 18)
                RoundedRectangle(cornerRadius: 5, style: .continuous)
                    .strokeBorder(selected ? MonochromeTokens.accentPrimary : MonochromeTokens.hairlineDefault, lineWidth: 1.2)
                    .frame(width: 18, height: 18)
                if selected {
                    Image(systemName: "checkmark")
                        .font(.system(size: 10, weight: .bold))
                        .foregroundStyle(MonochromeTokens.accentText)
                }
            }
        } else {
            ZStack {
                Circle()
                    .strokeBorder(selected ? MonochromeTokens.accentPrimary : MonochromeTokens.hairlineDefault, lineWidth: 1.5)
                    .frame(width: 18, height: 18)
                if selected {
                    Circle()
                        .fill(MonochromeTokens.accentPrimary)
                        .frame(width: 9, height: 9)
                }
            }
        }
    }

    private var answeredCompactCard: some View {
        HStack(spacing: 8) {
            Image(systemName: question.status == .answered || question.status == .answeredByMessage ? "checkmark.circle.fill" : "slash.circle")
                .font(.system(size: 13, weight: .semibold))
                .foregroundStyle(
                    question.status == .answered || question.status == .answeredByMessage
                        ? MonochromeTokens.semanticSuccess
                        : MonochromeTokens.inkMuted
                )

            Text(answeredSummaryText)
                .font(.system(size: 13, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkSecondary)
                .lineLimit(2)

            Spacer(minLength: 0)
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 9)
        .background(MonochromeTokens.surfaceElevated, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(MonochromeTokens.hairlineSubtle, lineWidth: MonochromeTokens.hairlineWidth)
        )
    }

    private var answeredSummaryText: String {
        switch question.status {
        case .answered, .answeredByMessage:
            let separator = localeCode == "zh-Hans" ? "、" : ", "
            let parts = (question.answers ?? []).compactMap { ans -> String? in
                let item = question.questions.first { $0.id == ans.questionID }
                let optionLabels = (ans.selectedOptionIDs ?? []).compactMap { oid in
                    item?.options.first(where: { $0.id == oid })?.label ?? oid
                }
                let all = optionLabels + (ans.otherText.map { [$0] } ?? [])
                return all.isEmpty ? nil : all.joined(separator: separator)
            }
            return parts.isEmpty
                ? FairyL10n.string("chat.question.answered_empty", locale: localeCode)
                : FairyL10n.string("chat.question.answered_detail", locale: localeCode, args: ["summary": parts.joined(separator: " · ")])
        case .canceled:
            return FairyL10n.string("chat.question.canceled", locale: localeCode)
        case .expired:
            return FairyL10n.string("chat.question.expired", locale: localeCode)
        default:
            return question.status.rawValue
        }
    }
}
