import FairyCore
import SwiftUI

/// Native iOS detail/edit sheet for a hosted Email Trigger automation rule (`V4.3 Phase 2`).
/// Displays a soft amber auto-pause banner with one-tap Resume whenever Spend Guard,
/// consecutive failures, or account errors paused the rule.
public struct EmailAutomationDetailSheet: View {
    public let automation: EmailAutomationDTO
    public let localeCode: String
    public let onSave: (UpdateEmailAutomationRequest) async -> Bool
    public let onResume: () async -> Bool
    public let onDelete: () async -> Bool

    @Environment(\.dismiss) private var dismiss

    @State private var title: String
    @State private var folder: String
    @State private var fromFiltersText: String
    @State private var subjectContainsText: String
    @State private var conditionPrompt: String
    @State private var instruction: String
    @State private var silentIfNoChange: Bool
    @State private var isMutating = false
    @State private var showDeleteConfirm = false

    public init(
        automation: EmailAutomationDTO,
        localeCode: String,
        onSave: @escaping (UpdateEmailAutomationRequest) async -> Bool,
        onResume: @escaping () async -> Bool,
        onDelete: @escaping () async -> Bool
    ) {
        self.automation = automation
        self.localeCode = localeCode
        self.onSave = onSave
        self.onResume = onResume
        self.onDelete = onDelete
        _title = State(initialValue: automation.title)
        _folder = State(initialValue: automation.folder.isEmpty ? "INBOX" : automation.folder)
        _fromFiltersText = State(initialValue: automation.fromFilters.joined(separator: ", "))
        _subjectContainsText = State(initialValue: automation.subjectContains.joined(separator: ", "))
        _conditionPrompt = State(initialValue: automation.conditionPrompt)
        _instruction = State(initialValue: automation.instruction)
        _silentIfNoChange = State(initialValue: automation.silentIfNoChange)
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

    private var canSave: Bool {
        !title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && !instruction.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && !isMutating
    }

    private static func splitCommaList(_ raw: String) -> [String] {
        raw
            .replacingOccurrences(of: "，", with: ",")
            .split(separator: ",")
            .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
            .filter { !$0.isEmpty }
    }

    public var body: some View {
        NavigationStack {
            Form {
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
                            Button {
                                Task {
                                    isMutating = true
                                    let ok = await onResume()
                                    isMutating = false
                                    if ok {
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
                        .padding(.vertical, 4)
                    }
                    .listRowBackground(MonochromeTokens.semanticWarningSoft)
                }

                Section {
                    TextField(
                        FairyL10n.string("email_automations.field.title", locale: localeCode),
                        text: $title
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
                    TextField(
                        FairyL10n.string("email_automations.field.folder", locale: localeCode),
                        text: $folder
                    )
                    .autocorrectionDisabled()
                    .textInputAutocapitalization(.never)
                }

                Section {
                    TextField(
                        FairyL10n.string("email_automations.field.from_filters", locale: localeCode),
                        text: $fromFiltersText,
                        prompt: Text(FairyL10n.string("email_automations.field.from_filters_placeholder", locale: localeCode))
                    )
                    .autocorrectionDisabled()
                    .textInputAutocapitalization(.never)

                    TextField(
                        FairyL10n.string("email_automations.field.subject_contains", locale: localeCode),
                        text: $subjectContainsText,
                        prompt: Text(FairyL10n.string("email_automations.field.subject_contains_placeholder", locale: localeCode))
                    )

                    TextField(
                        FairyL10n.string("email_automations.field.condition_prompt", locale: localeCode),
                        text: $conditionPrompt,
                        prompt: Text(FairyL10n.string("email_automations.field.condition_prompt_placeholder", locale: localeCode)),
                        axis: .vertical
                    )
                    .lineLimit(2...4)
                }

                Section(FairyL10n.string("email_automations.field.instruction", locale: localeCode)) {
                    TextEditor(text: $instruction)
                        .font(.system(size: 14.5))
                        .frame(minHeight: 96)

                    Toggle(
                        FairyL10n.string("email_automations.field.silent_if_no_change", locale: localeCode),
                        isOn: $silentIfNoChange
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
                            let trimmedFolder = folder.trimmingCharacters(in: .whitespacesAndNewlines)
                            let req = UpdateEmailAutomationRequest(
                                title: title.trimmingCharacters(in: .whitespacesAndNewlines),
                                folder: trimmedFolder.isEmpty ? "INBOX" : trimmedFolder,
                                fromFilters: Self.splitCommaList(fromFiltersText),
                                subjectContains: Self.splitCommaList(subjectContainsText),
                                conditionPrompt: conditionPrompt.trimmingCharacters(in: .whitespacesAndNewlines),
                                instruction: instruction.trimmingCharacters(in: .whitespacesAndNewlines),
                                silentIfNoChange: silentIfNoChange
                            )
                            let ok = await onSave(req)
                            isMutating = false
                            if ok {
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
                        let ok = await onDelete()
                        isMutating = false
                        if ok {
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
