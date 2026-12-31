import AppKit
import FairyCore
import SwiftUI

/// Pure editable draft & request mapper for `EmailAutomationEditorSheetView`,
/// testable without presenting a window.
public struct EmailAutomationEditorDraft: Equatable, Sendable {
    public var title: String
    public var folder: String
    public var fromFiltersText: String
    public var subjectContainsText: String
    public var conditionPrompt: String
    public var instruction: String
    public var silentIfNoChange: Bool

    public init(automation: EmailAutomationDTO) {
        self.title = automation.title
        self.folder = automation.folder.isEmpty ? "INBOX" : automation.folder
        self.fromFiltersText = automation.fromFilters.joined(separator: ", ")
        self.subjectContainsText = automation.subjectContains.joined(separator: ", ")
        self.conditionPrompt = automation.conditionPrompt
        self.instruction = automation.instruction
        self.silentIfNoChange = automation.silentIfNoChange
    }

    public init(
        title: String,
        folder: String = "INBOX",
        fromFiltersText: String = "",
        subjectContainsText: String = "",
        conditionPrompt: String = "",
        instruction: String,
        silentIfNoChange: Bool = false
    ) {
        self.title = title
        self.folder = folder
        self.fromFiltersText = fromFiltersText
        self.subjectContainsText = subjectContainsText
        self.conditionPrompt = conditionPrompt
        self.instruction = instruction
        self.silentIfNoChange = silentIfNoChange
    }

    public var canSave: Bool {
        !title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && !instruction.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    public static func splitCommaList(_ raw: String) -> [String] {
        raw
            .replacingOccurrences(of: "，", with: ",")
            .split(separator: ",")
            .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
            .filter { !$0.isEmpty }
    }

    public func toUpdateRequest(status: EmailAutomationStatus? = nil) -> UpdateEmailAutomationRequest {
        let trimmedTitle = title.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedFolder = folder.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedCondition = conditionPrompt.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedInstruction = instruction.trimmingCharacters(in: .whitespacesAndNewlines)
        return UpdateEmailAutomationRequest(
            title: trimmedTitle,
            folder: trimmedFolder.isEmpty ? "INBOX" : trimmedFolder,
            fromFilters: Self.splitCommaList(fromFiltersText),
            subjectContains: Self.splitCommaList(subjectContainsText),
            conditionPrompt: trimmedCondition,
            instruction: trimmedInstruction,
            silentIfNoChange: silentIfNoChange,
            status: status
        )
    }
}

/// Native macOS sheet (`440pt` width) for viewing and editing an Email Trigger automation rule.
/// Displays a soft amber Spend Guard / failure / account-error banner with one-click Resume
/// whenever the automation was auto-paused.
public struct EmailAutomationEditorSheetView: View {
    public let automation: EmailAutomationDTO
    public let viewModel: ReminderInspectorViewModel
    public let l10n: LanguageCoordinator
    public let onDismiss: () -> Void

    @State private var draft: EmailAutomationEditorDraft
    @State private var showDeleteConfirm: Bool = false

    public init(
        automation: EmailAutomationDTO,
        viewModel: ReminderInspectorViewModel,
        l10n: LanguageCoordinator,
        onDismiss: @escaping () -> Void
    ) {
        self.automation = automation
        self.viewModel = viewModel
        self.l10n = l10n
        self.onDismiss = onDismiss
        _draft = State(initialValue: EmailAutomationEditorDraft(automation: automation))
    }

    private var autoPauseBannerKey: String? {
        guard automation.status == .paused else { return nil }
        switch automation.pauseReason {
        case .unreadSpendGuard:
            return "email_automations.pause_banner.unread_spend_guard"
        case .consecutiveFailures:
            return "email_automations.pause_banner.consecutive_failures"
        case .accountError:
            return "email_automations.pause_banner.account_error"
        case .manual, .none, .unknown:
            return nil
        }
    }

    private var mailboxDisplayText: String {
        let email = (automation.accountEmail ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        return email.isEmpty ? automation.accountID : email
    }

    public var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 8) {
                Image(systemName: "envelope")
                    .font(.system(size: 14, weight: .medium))
                    .foregroundStyle(FairyTheme.inkSecondary)
                Text(l10n.localized("email_automations.editor.title"))
                    .font(FairyTheme.Typography.heading17)
                    .foregroundStyle(FairyTheme.inkPrimary)
                    .lineLimit(1)
                Spacer(minLength: 0)
            }
            .padding(.horizontal, 20)
            .padding(.top, 18)
            .padding(.bottom, 10)

            if let bannerKey = autoPauseBannerKey {
                HStack(alignment: .center, spacing: 10) {
                    Image(systemName: "exclamationmark.triangle.fill")
                        .font(.system(size: 13, weight: .medium))
                        .foregroundStyle(FairyTheme.semanticWarning)

                    Text(l10n.localized(bannerKey))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)

                    Button {
                        Task {
                            let ok = await viewModel.setEmailAutomationActive(automation, isActive: true)
                            if ok { onDismiss() }
                        }
                    } label: {
                        Text(l10n.localized("email_automations.resume_now"))
                            .font(FairyTheme.Typography.caption12Medium)
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                    .disabled(viewModel.isMutating)
                }
                .padding(.horizontal, 12)
                .padding(.vertical, 10)
                .background(
                    FairyTheme.semanticWarningSoft,
                    in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                )
                .overlay(
                    RoundedRectangle(cornerRadius: 8, style: .continuous)
                        .strokeBorder(FairyTheme.semanticWarning.opacity(0.35), lineWidth: FairyTheme.hairlineWidth)
                )
                .padding(.horizontal, 20)
                .padding(.bottom, 8)
            }

            if let err = viewModel.errorMessage, !err.isEmpty {
                Text(err)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticDanger)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, 20)
                    .padding(.bottom, 6)
            }

            Form {
                Section {
                    TextField(
                        l10n.localized("email_automations.field.title"),
                        text: $draft.title
                    )
                    LabeledContent(l10n.localized("email_automations.field.account")) {
                        Text(mailboxDisplayText)
                            .font(FairyTheme.Typography.body13)
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .lineLimit(1)
                            .truncationMode(.middle)
                    }
                    TextField(
                        l10n.localized("email_automations.field.folder"),
                        text: $draft.folder
                    )
                }

                Section {
                    TextField(
                        l10n.localized("email_automations.field.from_filters"),
                        text: $draft.fromFiltersText,
                        prompt: Text(l10n.localized("email_automations.field.from_filters_placeholder"))
                    )
                    TextField(
                        l10n.localized("email_automations.field.subject_contains"),
                        text: $draft.subjectContainsText,
                        prompt: Text(l10n.localized("email_automations.field.subject_contains_placeholder"))
                    )
                    TextField(
                        l10n.localized("email_automations.field.condition_prompt"),
                        text: $draft.conditionPrompt,
                        prompt: Text(l10n.localized("email_automations.field.condition_prompt_placeholder"))
                    )
                }

                Section {
                    VStack(alignment: .leading, spacing: 6) {
                        Text(l10n.localized("email_automations.field.instruction"))
                            .font(FairyTheme.Typography.caption12Medium)
                            .foregroundStyle(FairyTheme.inkSecondary)

                        TextEditor(text: $draft.instruction)
                            .font(FairyTheme.Typography.body13)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .scrollContentBackground(.hidden)
                            .padding(8)
                            .frame(minHeight: 86, maxHeight: 120)
                            .background(
                                FairyTheme.modalWell,
                                in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                            )
                    }

                    Toggle(
                        l10n.localized("email_automations.field.silent_if_no_change"),
                        isOn: $draft.silentIfNoChange
                    )
                    .toggleStyle(.switch)
                }
            }
            .formStyle(.grouped)
            .scrollContentBackground(.hidden)

            Divider()

            HStack(spacing: 8) {
                Button(role: .destructive) {
                    showDeleteConfirm = true
                } label: {
                    Text(l10n.localized("email_automations.delete_action"))
                        .font(FairyTheme.Typography.body13)
                        .foregroundStyle(FairyTheme.semanticDanger)
                }
                .buttonStyle(.borderless)
                .disabled(viewModel.isMutating)

                Spacer(minLength: 0)

                Button(l10n.localized("common.cancel"), action: onDismiss)
                    .buttonStyle(.bordered)
                    .keyboardShortcut(.cancelAction)

                Button {
                    Task {
                        let ok = await viewModel.updateEmailAutomation(
                            automation,
                            request: draft.toUpdateRequest()
                        )
                        if ok { onDismiss() }
                    }
                } label: {
                    Text(l10n.localized("common.save"))
                        .fairyProminentButtonLabel()
                }
                .buttonStyle(.borderedProminent)
                .tint(canSave ? FairyTheme.accentPrimary : FairyTheme.disabledButtonBackground)
                .disabled(!canSave)
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
        }
        .frame(width: 440, height: autoPauseBannerKey != nil ? 612 : 544)
        .background(FairyTheme.surfaceInspector)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
        .alert(
            l10n.localized("email_automations.delete_title", args: ["title": automation.title]),
            isPresented: $showDeleteConfirm
        ) {
            Button(l10n.localized("common.cancel"), role: .cancel) {}
            Button(l10n.localized("common.delete"), role: .destructive) {
                Task {
                    let ok = await viewModel.deleteEmailAutomation(automation)
                    if ok { onDismiss() }
                }
            }
        } message: {
            Text(l10n.localized("email_automations.delete_message"))
        }
    }

    private var canSave: Bool {
        draft.canSave && !viewModel.isMutating
    }
}
