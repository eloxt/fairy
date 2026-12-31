import FairyCore
import SwiftUI

/// Pure editable draft & request mapper for `EmailAutomationDetailSheet`,
/// unit-testable without presenting UIKit/SwiftUI view hierarchies.
public struct EmailAutomationDetailDraft: Equatable, Sendable {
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

    public var isValid: Bool {
        !title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && !instruction.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    public func toUpdateRequest() -> UpdateEmailAutomationRequest {
        let trimmedFolder = folder.trimmingCharacters(in: .whitespacesAndNewlines)
        return UpdateEmailAutomationRequest(
            title: title.trimmingCharacters(in: .whitespacesAndNewlines),
            folder: trimmedFolder.isEmpty ? "INBOX" : trimmedFolder,
            fromFilters: EmailAutomationFilterParser.parse(fromFiltersText),
            subjectContains: EmailAutomationFilterParser.parse(subjectContainsText),
            conditionPrompt: conditionPrompt.trimmingCharacters(in: .whitespacesAndNewlines),
            instruction: instruction.trimmingCharacters(in: .whitespacesAndNewlines),
            silentIfNoChange: silentIfNoChange
        )
    }
}

/// Native iOS detail/edit sheet for a hosted Email Trigger automation rule (`V4.3 Phase 2`).
/// Displays a soft amber auto-pause banner with one-tap Resume (or Open Connections on account errors)
/// and keeps inline sheet-local error feedback visible without dismissing on failure.
public struct EmailAutomationDetailSheet: View {
    public let automation: EmailAutomationDTO
    public let localeCode: String
    public let onSave: (UpdateEmailAutomationRequest) async -> String?
    public let onResume: () async -> String?
    public let onDelete: () async -> String?
    public let onOpenConnections: (() -> Void)?

    @Environment(\.dismiss) private var dismiss

    private let initialDraft: EmailAutomationDetailDraft
    @State private var draft: EmailAutomationDetailDraft
    @State private var isMutating = false
    @State private var saveErrorMessage: String?
    @State private var showDeleteConfirm = false

    public init(
        automation: EmailAutomationDTO,
        localeCode: String,
        onSave: @escaping (UpdateEmailAutomationRequest) async -> String?,
        onResume: @escaping () async -> String?,
        onDelete: @escaping () async -> String?,
        onOpenConnections: (() -> Void)? = nil
    ) {
        self.automation = automation
        self.localeCode = localeCode
        self.onSave = onSave
        self.onResume = onResume
        self.onDelete = onDelete
        self.onOpenConnections = onOpenConnections
        let initial = EmailAutomationDetailDraft(automation: automation)
        self.initialDraft = initial
        _draft = State(initialValue: initial)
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
        case .userPaused, .none, .unknown:
            return nil
        }
    }

    private var isAccountErrorPause: Bool {
        automation.status == .paused && automation.pauseReason == .accountError
    }

    private var mailboxDisplayText: String {
        let email = (automation.accountEmail ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        return email.isEmpty ? automation.accountID : email
    }

    nonisolated public static func formattedLastTriggered(_ date: Date?, localeCode: String) -> String {
        guard let date else {
            return FairyL10n.string("email_automations.last_triggered_never", locale: localeCode)
        }
        return date.formatted(
            Date.FormatStyle(date: .abbreviated, time: .shortened, locale: Locale(identifier: localeCode))
        )
    }

    private var lastTriggeredDisplayText: String {
        Self.formattedLastTriggered(automation.lastTriggeredAt, localeCode: localeCode)
    }

    private var canSave: Bool {
        draft.isValid && draft != initialDraft && !isMutating
    }

    public var body: some View {
        NavigationStack {
            Form {
                if let err = saveErrorMessage, !err.isEmpty {
                    Section {
                        VStack(alignment: .leading, spacing: 8) {
                            Text(err)
                                .font(.system(size: 13))
                                .foregroundStyle(MonochromeTokens.semanticDanger)
                                .fixedSize(horizontal: false, vertical: true)
                            if let onOpenConnections,
                               err.contains("email_account_not_connected") {
                                Button(FairyL10n.string("email_automations.open_connections", locale: localeCode)) {
                                    onOpenConnections()
                                }
                                .font(.system(size: 13, weight: .semibold))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                                .buttonStyle(.bordered)
                                .controlSize(.small)
                            }
                        }
                        .padding(.vertical, 2)
                    }
                }

                if let bannerKey = autoPauseBannerKey {
                    Section {
                        VStack(alignment: .leading, spacing: 10) {
                            HStack(alignment: .top, spacing: 8) {
                                Image(systemName: "exclamationmark.triangle.fill")
                                    .font(.system(size: 14, weight: .medium))
                                    .foregroundStyle(MonochromeTokens.semanticWarning)
                                    .padding(.top, 1)
                                Text(FairyL10n.string(bannerKey, locale: localeCode))
                                    .font(.system(size: 13))
                                    .foregroundStyle(MonochromeTokens.inkPrimary)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                            if isAccountErrorPause, let onOpenConnections {
                                Button {
                                    onOpenConnections()
                                } label: {
                                    Text(FairyL10n.string("email_automations.open_connections", locale: localeCode))
                                        .font(.system(size: 13.5, weight: .semibold))
                                        .frame(maxWidth: .infinity)
                                }
                                .buttonStyle(.borderedProminent)
                                .tint(MonochromeTokens.accentPrimary)
                                .foregroundStyle(MonochromeTokens.accentText)
                            } else {
                                Button {
                                    Task {
                                        isMutating = true
                                        saveErrorMessage = nil
                                        let err = await onResume()
                                        isMutating = false
                                        if let err {
                                            FairyHaptics.error()
                                            saveErrorMessage = err
                                        } else {
                                            FairyHaptics.success()
                                            dismiss()
                                        }
                                    }
                                } label: {
                                    Text(FairyL10n.string("email_automations.resume_now", locale: localeCode))
                                        .font(.system(size: 13.5, weight: .semibold))
                                        .frame(maxWidth: .infinity)
                                }
                                .buttonStyle(.borderedProminent)
                                .tint(MonochromeTokens.accentPrimary)
                                .foregroundStyle(MonochromeTokens.accentText)
                                .disabled(isMutating)
                            }
                        }
                        .padding(.vertical, 4)
                    }
                    .listRowBackground(MonochromeTokens.semanticWarningSoft)
                }

                Section {
                    TextField(
                        FairyL10n.string("email_automations.field.title", locale: localeCode),
                        text: $draft.title
                    )
                    HStack {
                        Text(FairyL10n.string("email_automations.field.account", locale: localeCode))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                        Spacer()
                        Text(mailboxDisplayText)
                            .foregroundStyle(MonochromeTokens.inkMuted)
                            .lineLimit(1)
                            .truncationMode(.middle)
                    }
                    HStack {
                        Text(FairyL10n.string("email_automations.field.last_triggered", locale: localeCode))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                        Spacer()
                        Text(lastTriggeredDisplayText)
                            .foregroundStyle(MonochromeTokens.inkMuted)
                            .monospacedDigit()
                            .lineLimit(1)
                    }
                    TextField(
                        FairyL10n.string("email_automations.field.folder", locale: localeCode),
                        text: $draft.folder
                    )
                    .autocorrectionDisabled()
                    .textInputAutocapitalization(.never)
                }

                Section {
                    TextField(
                        FairyL10n.string("email_automations.field.from_filters", locale: localeCode),
                        text: $draft.fromFiltersText,
                        prompt: Text(FairyL10n.string("email_automations.field.from_filters_placeholder", locale: localeCode))
                    )
                    .autocorrectionDisabled()
                    .textInputAutocapitalization(.never)

                    TextField(
                        FairyL10n.string("email_automations.field.subject_contains", locale: localeCode),
                        text: $draft.subjectContainsText,
                        prompt: Text(FairyL10n.string("email_automations.field.subject_contains_placeholder", locale: localeCode))
                    )

                    TextField(
                        FairyL10n.string("email_automations.field.condition_prompt", locale: localeCode),
                        text: $draft.conditionPrompt,
                        prompt: Text(FairyL10n.string("email_automations.field.condition_prompt_placeholder", locale: localeCode)),
                        axis: .vertical
                    )
                    .lineLimit(2...4)
                }

                Section(FairyL10n.string("email_automations.field.instruction", locale: localeCode)) {
                    TextEditor(text: $draft.instruction)
                        .font(.system(size: 14.5))
                        .frame(minHeight: 96)

                    Toggle(
                        FairyL10n.string("email_automations.field.silent_if_no_change", locale: localeCode),
                        isOn: $draft.silentIfNoChange
                    )
                }

                Section {
                    Button(role: .destructive) {
                        showDeleteConfirm = true
                    } label: {
                        Text(FairyL10n.string("email_automations.delete_action", locale: localeCode))
                            .frame(maxWidth: .infinity, alignment: .center)
                    }
                    .disabled(isMutating)
                }
            }
            .navigationTitle(FairyL10n.string("email_automations.editor.title", locale: localeCode))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    Button(FairyL10n.string("common.cancel", locale: localeCode)) {
                        dismiss()
                    }
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                }
                ToolbarItem(placement: .topBarTrailing) {
                    Button(FairyL10n.string("common.save", locale: localeCode)) {
                        Task {
                            isMutating = true
                            saveErrorMessage = nil
                            let err = await onSave(draft.toUpdateRequest())
                            isMutating = false
                            if let err {
                                FairyHaptics.error()
                                saveErrorMessage = err
                            } else {
                                FairyHaptics.success()
                                dismiss()
                            }
                        }
                    }
                    .fontWeight(.semibold)
                    .foregroundStyle(canSave ? MonochromeTokens.inkPrimary : MonochromeTokens.inkMuted)
                    .disabled(!canSave)
                }
            }
            .confirmationDialog(
                FairyL10n.string("email_automations.delete_title", locale: localeCode, args: ["title": automation.title]),
                isPresented: $showDeleteConfirm,
                titleVisibility: .visible
            ) {
                Button(FairyL10n.string("common.delete", locale: localeCode), role: .destructive) {
                    Task {
                        isMutating = true
                        saveErrorMessage = nil
                        let err = await onDelete()
                        isMutating = false
                        if let err {
                            FairyHaptics.error()
                            saveErrorMessage = err
                        } else {
                            FairyHaptics.warning()
                            dismiss()
                        }
                    }
                }
                Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {}
            } message: {
                Text(FairyL10n.string("email_automations.delete_message", locale: localeCode))
            }
        }
    }
}
