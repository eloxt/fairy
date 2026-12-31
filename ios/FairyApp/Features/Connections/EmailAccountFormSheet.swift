import FairyCore
import SwiftUI

/// Native iOS HIG V2.0 form sheet for adding or editing a hosted IMAP/SMTP email account.
public struct EmailAccountFormSheet: View {
    public let title: String
    public let existing: EmailAccountDTO?
    public let apiClient: FairyAPIClient?
    public let localeCode: String
    public let onSaved: () async -> Void
    public let onDelete: ((EmailAccountDTO) async -> Void)?

    private enum Field: Hashable {
        case password
    }

    @Environment(\.dismiss) private var dismiss
    @FocusState private var focusedField: Field?

    @State private var presets: [EmailProviderPresetDTO] = EmailProviderPresetDTO.builtInFallbackPresets
    @State private var selectedPresetID: String
    @State private var emailAddress: String
    @State private var displayName: String
    @State private var username: String
    @State private var password: String = ""
    @State private var isPasswordVisible: Bool = false
    @State private var sendEnabled: Bool
    @State private var imapHost: String
    @State private var imapPort: String
    @State private var imapTLSMode: EmailTLSMode
    @State private var smtpHost: String
    @State private var smtpPort: String
    @State private var smtpTLSMode: EmailTLSMode
    @State private var smtpUsername: String
    @State private var smtpPassword: String = ""
    @State private var clearSMTPPassword: Bool = false
    @State private var isSMTPPasswordVisible: Bool = false
    @State private var allowPrivateIP: Bool
    @State private var isDefault: Bool
    @State private var showAdvanced: Bool
    @State private var presetGuard: EmailFormPresetGuard

    @State private var isSubmitting = false
    @State private var showDeleteConfirm = false
    @State private var errorMessage: String?

    public init(
        title: String,
        existing: EmailAccountDTO?,
        apiClient: FairyAPIClient?,
        localeCode: String,
        onSaved: @escaping () async -> Void,
        onDelete: ((EmailAccountDTO) async -> Void)? = nil
    ) {
        self.title = title
        self.existing = existing
        self.apiClient = apiClient
        self.localeCode = localeCode
        self.onSaved = onSaved
        self.onDelete = onDelete

        let defaultPreset = EmailProviderPresetDTO.builtInFallbackPresets.first(where: { $0.presetID == (existing?.providerPreset ?? "gmail") })
            ?? EmailProviderPresetDTO.builtInFallbackPresets[0]
        let initialPresetID = existing?.providerPreset ?? defaultPreset.presetID
        let initialIMAPHost = existing?.imapHost ?? defaultPreset.imapHost
        let initialIMAPPort = String(existing?.imapPort ?? defaultPreset.imapPort)
        let initialIMAPTLS = existing?.imapTLSMode ?? defaultPreset.imapTLSMode
        let initialSMTPHost = existing?.smtpHost ?? defaultPreset.smtpHost
        let initialSMTPPortNum = existing?.smtpPort ?? defaultPreset.smtpPort
        let initialSMTPPort = initialSMTPPortNum > 0 ? String(initialSMTPPortNum) : String(defaultPreset.smtpPort)
        let initialSMTPTLS = existing?.smtpTLSMode ?? defaultPreset.smtpTLSMode

        _selectedPresetID = State(initialValue: initialPresetID)
        _emailAddress = State(initialValue: existing?.emailAddress ?? "")
        _displayName = State(initialValue: existing?.displayName ?? "")
        _username = State(initialValue: existing?.username ?? "")
        _sendEnabled = State(initialValue: existing?.sendEnabled ?? true)
        _imapHost = State(initialValue: initialIMAPHost)
        _imapPort = State(initialValue: initialIMAPPort)
        _imapTLSMode = State(initialValue: initialIMAPTLS)
        _smtpHost = State(initialValue: initialSMTPHost)
        _smtpPort = State(initialValue: initialSMTPPort)
        _smtpTLSMode = State(initialValue: initialSMTPTLS)
        _smtpUsername = State(initialValue: existing?.smtpUsername ?? "")
        _allowPrivateIP = State(initialValue: existing?.allowPrivateIP ?? false)
        _isDefault = State(initialValue: existing?.isDefault ?? false)
        let hasCustomSMTPAuth = (existing?.smtpUsername?.isEmpty == false) || (existing?.hasSMTPPassword == true)
        _showAdvanced = State(initialValue: (existing?.providerPreset ?? "") == "custom" || hasCustomSMTPAuth)
        _presetGuard = State(
            initialValue: EmailFormPresetGuard(
                isEditingExisting: existing != nil,
                initialPresetID: initialPresetID,
                initialSnapshot: EmailFormPresetGuard.ServerSnapshot(
                    username: existing?.username ?? "",
                    imapHost: initialIMAPHost,
                    imapPort: initialIMAPPort,
                    imapTLSMode: initialIMAPTLS,
                    smtpHost: initialSMTPHost,
                    smtpPort: initialSMTPPort,
                    smtpTLSMode: initialSMTPTLS,
                    smtpUsername: existing?.smtpUsername ?? ""
                )
            )
        )
    }

    private var currentServerSnapshot: EmailFormPresetGuard.ServerSnapshot {
        EmailFormPresetGuard.ServerSnapshot(
            username: username,
            imapHost: imapHost,
            imapPort: imapPort,
            imapTLSMode: imapTLSMode,
            smtpHost: smtpHost,
            smtpPort: smtpPort,
            smtpTLSMode: smtpTLSMode,
            smtpUsername: smtpUsername
        )
    }

    private var activePreset: EmailProviderPresetDTO? {
        presets.first(where: { $0.presetID == selectedPresetID })
    }

    private var needsAttentionBanner: Bool {
        guard let existing else { return false }
        return existing.status == .needsReauth || existing.status == .error
    }

    private var canSubmit: Bool {
        let trimmedEmail = emailAddress.trimmingCharacters(in: .whitespacesAndNewlines)
        guard trimmedEmail.contains("@") else { return false }
        if existing == nil && password.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            return false
        }
        if selectedPresetID == "custom" {
            if imapHost.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                return false
            }
            if sendEnabled && smtpHost.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                return false
            }
        }
        return true
    }

    public var body: some View {
        NavigationStack {
            Form {
                if let existing, needsAttentionBanner {
                    let isReauth = existing.status == .needsReauth
                    Section {
                        HStack(alignment: .top, spacing: 10) {
                            Image(systemName: isReauth ? "exclamationmark.triangle.fill" : "xmark.octagon.fill")
                                .font(.system(size: 15, weight: .semibold))
                                .foregroundStyle(isReauth ? MonochromeTokens.semanticWarning : MonochromeTokens.semanticDanger)
                                .padding(.top, 1)
                            VStack(alignment: .leading, spacing: 3) {
                                Text(
                                    FairyL10n.string(
                                        isReauth ? "connections.email.reauth_banner_title" : "connections.email.error_banner_title",
                                        locale: localeCode
                                    )
                                )
                                .font(.system(size: 13.5, weight: .semibold))
                                .foregroundStyle(isReauth ? MonochromeTokens.semanticWarning : MonochromeTokens.semanticDanger)

                                if let lastError = existing.lastError?.trimmingCharacters(in: .whitespacesAndNewlines), !lastError.isEmpty {
                                    Text(lastError)
                                        .font(.system(size: 12.5))
                                        .foregroundStyle(MonochromeTokens.inkSecondary)
                                        .fixedSize(horizontal: false, vertical: true)
                                }
                            }
                        }
                        .padding(.vertical, 2)
                    }
                }

                if let errorMessage, !errorMessage.isEmpty {
                    Section {
                        Text(errorMessage)
                            .font(.system(size: 13))
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }

                Section {
                    Picker(FairyL10n.string("connections.email.provider", locale: localeCode), selection: $selectedPresetID) {
                        ForEach(presets) { preset in
                            Text(preset.localizedName(locale: localeCode)).tag(preset.presetID)
                        }
                    }
                    .onChange(of: selectedPresetID) { _, newValue in
                        if presetGuard.handlePresetSelectionChange(newPresetID: newValue) {
                            applyPreset(id: newValue)
                        }
                    }

                    TextField(FairyL10n.string("connections.email.address", locale: localeCode), text: $emailAddress)
                        .keyboardType(.emailAddress)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .onChange(of: emailAddress) { _, newValue in
                            if let inferred = presetGuard.inferredPresetOnEmailChange(
                                email: newValue,
                                currentPresetID: selectedPresetID,
                                from: presets
                            ) {
                                selectedPresetID = inferred.presetID
                                applyPreset(id: inferred.presetID)
                            }
                        }

                    TextField(FairyL10n.string("connections.email.display_name", locale: localeCode), text: $displayName)

                    HStack(spacing: 8) {
                        Text(FairyL10n.string("connections.email.password", locale: localeCode))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                            .layoutPriority(1)
                        Group {
                            if isPasswordVisible {
                                TextField(
                                    "",
                                    text: $password,
                                    prompt: Text(
                                        FairyL10n.string(
                                            existing == nil ? "connections.email.password_prompt" : "connections.email.password_keep_hint",
                                            locale: localeCode
                                        )
                                    )
                                )
                            } else {
                                SecureField(
                                    "",
                                    text: $password,
                                    prompt: Text(
                                        FairyL10n.string(
                                            existing == nil ? "connections.email.password_prompt" : "connections.email.password_keep_hint",
                                            locale: localeCode
                                        )
                                    )
                                )
                            }
                        }
                        .multilineTextAlignment(.trailing)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .focused($focusedField, equals: .password)

                        Button {
                            isPasswordVisible.toggle()
                        } label: {
                            Image(systemName: isPasswordVisible ? "eye.slash" : "eye")
                                .font(.system(size: 14, weight: .medium))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                                .frame(width: 24, height: 24)
                        }
                        .buttonStyle(.plain)
                        .accessibilityLabel(
                            FairyL10n.string(
                                isPasswordVisible ? "auth.password.hide" : "auth.password.show",
                                locale: localeCode
                            )
                        )
                    }
                } footer: {
                    if let hint = activePreset?.authHint(locale: localeCode), !hint.isEmpty {
                        Text(hint)
                            .font(.system(size: 12))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                    }
                }

                Section {
                    Toggle(FairyL10n.string("connections.email.send_enabled", locale: localeCode), isOn: $sendEnabled)
                        .onChange(of: sendEnabled) { _, newValue in
                            if !newValue {
                                clearSMTPPassword = false
                            }
                        }
                    Toggle(FairyL10n.string("connections.email.set_default", locale: localeCode), isOn: $isDefault)

                    DisclosureGroup(
                        FairyL10n.string("connections.email.advanced", locale: localeCode),
                        isExpanded: $showAdvanced
                    ) {
                        TextField(FairyL10n.string("connections.email.username", locale: localeCode), text: $username)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                            .onChange(of: username) { _, _ in
                                presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                            }

                        TextField(FairyL10n.string("connections.email.imap_host", locale: localeCode), text: $imapHost)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                            .onChange(of: imapHost) { _, _ in
                                presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                            }

                        TextField(FairyL10n.string("connections.email.imap_port", locale: localeCode), text: $imapPort)
                            .keyboardType(.numberPad)
                            .monospacedDigit()
                            .onChange(of: imapPort) { _, _ in
                                presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                            }

                        Picker(FairyL10n.string("connections.email.imap_tls", locale: localeCode), selection: $imapTLSMode) {
                            Text("TLS").tag(EmailTLSMode.tls)
                            Text("STARTTLS").tag(EmailTLSMode.starttls)
                        }
                        .onChange(of: imapTLSMode) { _, _ in
                            presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                        }

                        if sendEnabled {
                            TextField(FairyL10n.string("connections.email.smtp_host", locale: localeCode), text: $smtpHost)
                                .textInputAutocapitalization(.never)
                                .autocorrectionDisabled()
                                .onChange(of: smtpHost) { _, _ in
                                    presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                                }

                            TextField(FairyL10n.string("connections.email.smtp_port", locale: localeCode), text: $smtpPort)
                                .keyboardType(.numberPad)
                                .monospacedDigit()
                                .onChange(of: smtpPort) { _, _ in
                                    presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                                }

                            Picker(FairyL10n.string("connections.email.smtp_tls", locale: localeCode), selection: $smtpTLSMode) {
                                Text("TLS").tag(EmailTLSMode.tls)
                                Text("STARTTLS").tag(EmailTLSMode.starttls)
                            }
                            .onChange(of: smtpTLSMode) { _, _ in
                                presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                            }

                            TextField(FairyL10n.string("connections.email.smtp_username", locale: localeCode), text: $smtpUsername)
                                .textInputAutocapitalization(.never)
                                .autocorrectionDisabled()
                                .onChange(of: smtpUsername) { _, _ in
                                    presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                                }

                            HStack(spacing: 8) {
                                Group {
                                    if isSMTPPasswordVisible {
                                        TextField(
                                            FairyL10n.string("connections.email.smtp_password", locale: localeCode),
                                            text: $smtpPassword
                                        )
                                    } else {
                                        SecureField(
                                            FairyL10n.string("connections.email.smtp_password", locale: localeCode),
                                            text: $smtpPassword
                                        )
                                    }
                                }
                                .textInputAutocapitalization(.never)
                                .autocorrectionDisabled()
                                .onChange(of: smtpPassword) { _, newValue in
                                    if !newValue.isEmpty {
                                        clearSMTPPassword = false
                                    }
                                }

                                Button {
                                    isSMTPPasswordVisible.toggle()
                                } label: {
                                    Image(systemName: isSMTPPasswordVisible ? "eye.slash" : "eye")
                                        .font(.system(size: 13.5, weight: .medium))
                                        .foregroundStyle(MonochromeTokens.inkMuted)
                                        .frame(width: 24, height: 24)
                                }
                                .buttonStyle(.plain)
                            }

                            if existing?.hasSMTPPassword == true {
                                Toggle(
                                    FairyL10n.string("connections.email.clear_smtp_password", locale: localeCode),
                                    isOn: $clearSMTPPassword
                                )
                                .onChange(of: clearSMTPPassword) { _, newValue in
                                    if newValue {
                                        smtpPassword = ""
                                    }
                                }
                            }

                            Text(FairyL10n.string("connections.email.smtp_credential_hint", locale: localeCode))
                                .font(.system(size: 11.5))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                        }

                        VStack(alignment: .leading, spacing: 4) {
                            Toggle(FairyL10n.string("connections.email.allow_private_ip", locale: localeCode), isOn: $allowPrivateIP)
                            Text(FairyL10n.string("connections.email.allow_private_ip_note", locale: localeCode))
                                .font(.system(size: 11.5))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                }

                if let existing, onDelete != nil {
                    Section {
                        Button(role: .destructive) {
                            showDeleteConfirm = true
                        } label: {
                            HStack {
                                Spacer()
                                Text(FairyL10n.string("connections.email.delete_action", locale: localeCode))
                                Spacer()
                            }
                        }
                        .disabled(isSubmitting)
                        .confirmationDialog(
                            FairyL10n.string(
                                "connections.email.delete_title",
                                locale: localeCode,
                                args: ["email": existing.emailAddress]
                            ),
                            isPresented: $showDeleteConfirm,
                            titleVisibility: .visible
                        ) {
                            Button(FairyL10n.string("common.delete", locale: localeCode), role: .destructive) {
                                Task {
                                    isSubmitting = true
                                    await onDelete?(existing)
                                    isSubmitting = false
                                    dismiss()
                                }
                            }
                            Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {}
                        } message: {
                            Text(Self.deleteConfirmationMessage(for: existing, locale: localeCode))
                        }
                    }
                }
            }
            .disabled(isSubmitting)
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(FairyL10n.string("common.cancel", locale: localeCode)) {
                        dismiss()
                    }
                    .disabled(isSubmitting)
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button {
                        Task { await testAndSaveAccount() }
                    } label: {
                        if isSubmitting {
                            HStack(spacing: 6) {
                                ProgressView()
                                    .controlSize(.small)
                                Text(FairyL10n.string("connections.email.testing", locale: localeCode))
                            }
                        } else {
                            Text(
                                FairyL10n.string(
                                    existing == nil ? "connections.email.test_and_connect" : "connections.email.test_and_save",
                                    locale: localeCode
                                )
                            )
                            .fontWeight(.semibold)
                        }
                    }
                    .disabled(!canSubmit || isSubmitting)
                }
            }
            .task {
                await loadRemotePresets()
            }
            .onAppear {
                if needsAttentionBanner {
                    focusedField = .password
                }
            }
        }
    }

    public static func deleteConfirmationMessage(for account: EmailAccountDTO, locale: String) -> String {
        if account.automationCount > 0 {
            return FairyL10n.string(
                "connections.email.delete_message_with_automations",
                locale: locale,
                args: ["count": "\(account.automationCount)"]
            )
        }
        return FairyL10n.string("connections.email.delete_message", locale: locale)
    }

    private func loadRemotePresets() async {
        guard let client = apiClient else { return }
        if let resp = try? await client.listEmailPresets(), !resp.presets.isEmpty {
            presets = resp.presets
        }
    }

    private func applyPreset(id: String) {
        guard let preset = presets.first(where: { $0.presetID == id }) else { return }
        if id == "custom" {
            showAdvanced = true
        }
        if !preset.imapHost.isEmpty {
            imapHost = preset.imapHost
        }
        imapPort = String(preset.imapPort)
        imapTLSMode = preset.imapTLSMode
        if !preset.smtpHost.isEmpty {
            smtpHost = preset.smtpHost
        }
        smtpPort = String(preset.smtpPort)
        smtpTLSMode = preset.smtpTLSMode
        presetGuard.recordProgrammaticPresetApply(presetID: id, snapshot: currentServerSnapshot)
    }

    private func testAndSaveAccount() async {
        guard let client = apiClient else {
            errorMessage = FairyL10n.string("session.error.not_connected", locale: localeCode)
            return
        }
        isSubmitting = true
        errorMessage = nil
        defer { isSubmitting = false }

        let cleanEmail = emailAddress.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleanDisplay = displayName.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleanUser = username.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleanIMAPHost = imapHost.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleanSMTPHost = sendEnabled ? smtpHost.trimmingCharacters(in: .whitespacesAndNewlines) : ""
        let cleanSMTPUser = sendEnabled ? smtpUsername.trimmingCharacters(in: .whitespacesAndNewlines) : ""
        let effectiveClearSMTP = sendEnabled && clearSMTPPassword
        let cleanSMTPPass = (sendEnabled && !effectiveClearSMTP) ? smtpPassword : ""

        do {
            if let existing {
                if !effectiveClearSMTP {
                    let testRes = try await client.testEmailAccountConfig(
                        TestEmailAccountRequest(
                            accountID: existing.id,
                            providerPreset: selectedPresetID,
                            emailAddress: cleanEmail,
                            username: cleanUser.isEmpty ? nil : cleanUser,
                            password: password,
                            imapHost: cleanIMAPHost.isEmpty ? nil : cleanIMAPHost,
                            imapPort: Int(imapPort),
                            imapTLSMode: imapTLSMode,
                            sendEnabled: sendEnabled,
                            smtpHost: cleanSMTPHost.isEmpty ? nil : cleanSMTPHost,
                            smtpPort: sendEnabled ? Int(smtpPort) : 0,
                            smtpTLSMode: smtpTLSMode,
                            smtpUsername: cleanSMTPUser.isEmpty ? nil : cleanSMTPUser,
                            smtpPassword: cleanSMTPPass.isEmpty ? nil : cleanSMTPPass,
                            allowPrivateIP: allowPrivateIP
                        )
                    )
                    guard testRes.ok else {
                        FairyHaptics.error()
                        errorMessage = testRes.message ?? FairyL10n.string("connections.email.test_failed", locale: localeCode)
                        return
                    }
                }
                _ = try await client.updateEmailAccount(
                    id: existing.id,
                    UpdateEmailAccountRequest(
                        providerPreset: selectedPresetID,
                        displayName: cleanDisplay.isEmpty ? cleanEmail : cleanDisplay,
                        emailAddress: cleanEmail,
                        username: cleanUser.isEmpty ? cleanEmail : cleanUser,
                        password: password.isEmpty ? nil : password,
                        imapHost: cleanIMAPHost.isEmpty ? nil : cleanIMAPHost,
                        imapPort: Int(imapPort),
                        imapTLSMode: imapTLSMode,
                        sendEnabled: sendEnabled,
                        smtpHost: sendEnabled ? (cleanSMTPHost.isEmpty ? nil : cleanSMTPHost) : "",
                        smtpPort: sendEnabled ? Int(smtpPort) : 0,
                        smtpTLSMode: smtpTLSMode,
                        smtpUsername: sendEnabled ? cleanSMTPUser : "",
                        smtpPassword: cleanSMTPPass.isEmpty ? nil : cleanSMTPPass,
                        clearSMTPPassword: effectiveClearSMTP ? true : nil,
                        allowPrivateIP: allowPrivateIP,
                        isDefault: isDefault
                    )
                )
            } else {
                _ = try await client.createEmailAccount(
                    CreateEmailAccountRequest(
                        providerPreset: selectedPresetID,
                        displayName: cleanDisplay.isEmpty ? nil : cleanDisplay,
                        emailAddress: cleanEmail,
                        username: cleanUser.isEmpty ? nil : cleanUser,
                        password: password,
                        imapHost: cleanIMAPHost.isEmpty ? nil : cleanIMAPHost,
                        imapPort: Int(imapPort),
                        imapTLSMode: imapTLSMode,
                        sendEnabled: sendEnabled,
                        smtpHost: cleanSMTPHost.isEmpty ? nil : cleanSMTPHost,
                        smtpPort: sendEnabled ? Int(smtpPort) : 0,
                        smtpTLSMode: smtpTLSMode,
                        smtpUsername: cleanSMTPUser.isEmpty ? nil : cleanSMTPUser,
                        smtpPassword: cleanSMTPPass.isEmpty ? nil : cleanSMTPPass,
                        allowPrivateIP: allowPrivateIP,
                        isDefault: isDefault,
                        skipTest: false
                    )
                )
            }
            FairyHaptics.success()
            await onSaved()
            dismiss()
        } catch {
            FairyHaptics.error()
            errorMessage = FairyErrorLocalizer.localize(error, locale: localeCode)
        }
    }
}
