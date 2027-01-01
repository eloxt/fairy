import FairyCore
import SwiftUI

/// Payload submitted by the macOS Hosted Email Account editor sheet.
public struct EmailAccountFormSubmission: Sendable, Equatable {
    public let providerPreset: String
    public let displayName: String
    public let emailAddress: String
    public let username: String
    public let password: String
    public let sendEnabled: Bool
    public let imapHost: String
    public let imapPort: Int
    public let imapTLSMode: EmailTLSMode
    public let smtpHost: String
    public let smtpPort: Int
    public let smtpTLSMode: EmailTLSMode
    public let smtpUsername: String
    public let smtpPassword: String
    public let clearSMTPPassword: Bool
    public let allowPrivateIP: Bool
    public let isDefault: Bool

    public init(
        providerPreset: String,
        displayName: String,
        emailAddress: String,
        username: String,
        password: String,
        sendEnabled: Bool = true,
        imapHost: String,
        imapPort: Int,
        imapTLSMode: EmailTLSMode,
        smtpHost: String,
        smtpPort: Int,
        smtpTLSMode: EmailTLSMode,
        smtpUsername: String = "",
        smtpPassword: String = "",
        clearSMTPPassword: Bool = false,
        allowPrivateIP: Bool,
        isDefault: Bool
    ) {
        self.providerPreset = providerPreset
        self.displayName = displayName
        self.emailAddress = emailAddress
        self.username = username
        self.password = password
        self.sendEnabled = sendEnabled
        self.imapHost = imapHost
        self.imapPort = imapPort
        self.imapTLSMode = imapTLSMode
        self.smtpHost = smtpHost
        self.smtpPort = smtpPort
        self.smtpTLSMode = smtpTLSMode
        self.smtpUsername = smtpUsername
        self.smtpPassword = smtpPassword
        self.clearSMTPPassword = clearSMTPPassword
        self.allowPrivateIP = allowPrivateIP
        self.isDefault = isDefault
    }

    public func toCreateRequest() -> CreateEmailAccountRequest {
        CreateEmailAccountRequest(
            providerPreset: providerPreset,
            displayName: displayName.isEmpty ? nil : displayName,
            emailAddress: emailAddress,
            username: username.isEmpty ? nil : username,
            password: password,
            imapHost: imapHost.isEmpty ? nil : imapHost,
            imapPort: imapPort > 0 ? imapPort : nil,
            imapTLSMode: imapTLSMode,
            sendEnabled: sendEnabled,
            smtpHost: sendEnabled ? (smtpHost.isEmpty ? nil : smtpHost) : "",
            smtpPort: sendEnabled ? (smtpPort > 0 ? smtpPort : nil) : 0,
            smtpTLSMode: smtpTLSMode,
            smtpUsername: sendEnabled && !smtpUsername.isEmpty ? smtpUsername : nil,
            smtpPassword: sendEnabled && !smtpPassword.isEmpty ? smtpPassword : nil,
            allowPrivateIP: allowPrivateIP,
            isDefault: isDefault,
            skipTest: false
        )
    }

    public func toUpdateRequest() -> UpdateEmailAccountRequest {
        UpdateEmailAccountRequest(
            providerPreset: providerPreset,
            displayName: displayName.isEmpty ? emailAddress : displayName,
            emailAddress: emailAddress,
            username: username.isEmpty ? emailAddress : username,
            password: password.isEmpty ? nil : password,
            imapHost: imapHost.isEmpty ? nil : imapHost,
            imapPort: imapPort > 0 ? imapPort : nil,
            imapTLSMode: imapTLSMode,
            sendEnabled: sendEnabled,
            smtpHost: sendEnabled ? (smtpHost.isEmpty ? nil : smtpHost) : "",
            smtpPort: sendEnabled ? (smtpPort > 0 ? smtpPort : nil) : 0,
            smtpTLSMode: smtpTLSMode,
            smtpUsername: sendEnabled ? smtpUsername : "",
            smtpPassword: (sendEnabled && !clearSMTPPassword && !smtpPassword.isEmpty) ? smtpPassword : nil,
            clearSMTPPassword: (sendEnabled && clearSMTPPassword) ? true : nil,
            allowPrivateIP: allowPrivateIP,
            isDefault: isDefault
        )
    }

    public func toTestRequest(accountID: String?) -> TestEmailAccountRequest {
        TestEmailAccountRequest(
            accountID: accountID,
            providerPreset: providerPreset,
            emailAddress: emailAddress,
            username: username.isEmpty ? nil : username,
            password: password,
            imapHost: imapHost.isEmpty ? nil : imapHost,
            imapPort: imapPort > 0 ? imapPort : nil,
            imapTLSMode: imapTLSMode,
            sendEnabled: sendEnabled,
            smtpHost: sendEnabled ? (smtpHost.isEmpty ? nil : smtpHost) : "",
            smtpPort: sendEnabled ? (smtpPort > 0 ? smtpPort : nil) : 0,
            smtpTLSMode: smtpTLSMode,
            smtpUsername: sendEnabled && !smtpUsername.isEmpty ? smtpUsername : nil,
            smtpPassword: sendEnabled && !smtpPassword.isEmpty ? smtpPassword : nil,
            allowPrivateIP: allowPrivateIP
        )
    }
}

/// Native macOS HIG V2.0 `Form(.grouped)` sheet for adding or editing a hosted IMAP/SMTP email account.
public struct EmailAccountEditorSheetView: View {
    public let existingAccount: EmailAccountDTO?
    public let presets: [EmailProviderPresetDTO]
    public let l10n: LanguageCoordinator
    public let onTest: (EmailAccountFormSubmission) async -> Result<TestEmailAccountResponse, Error>
    public let onSave: (EmailAccountFormSubmission) async -> Error?
    public let onDelete: ((EmailAccountDTO) -> Void)?
    public let onDismiss: () -> Void

    private enum Field: Hashable {
        case password
    }

    @FocusState private var focusedField: Field?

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

    @State private var isSubmitting: Bool = false
    @State private var errorMessage: String?

    public init(
        existingAccount: EmailAccountDTO?,
        presets: [EmailProviderPresetDTO] = EmailProviderPresetDTO.builtInFallbackPresets,
        l10n: LanguageCoordinator,
        onTest: @escaping (EmailAccountFormSubmission) async -> Result<TestEmailAccountResponse, Error>,
        onSave: @escaping (EmailAccountFormSubmission) async -> Error?,
        onDelete: ((EmailAccountDTO) -> Void)? = nil,
        onDismiss: @escaping () -> Void
    ) {
        let effectivePresets = presets.isEmpty ? EmailProviderPresetDTO.builtInFallbackPresets : presets
        self.existingAccount = existingAccount
        self.presets = effectivePresets
        self.l10n = l10n
        self.onTest = onTest
        self.onSave = onSave
        self.onDelete = onDelete
        self.onDismiss = onDismiss

        let initialPreset = effectivePresets.first(where: { $0.presetID == (existingAccount?.providerPreset ?? "gmail") })
            ?? effectivePresets[0]
        let initialPresetID = existingAccount?.providerPreset ?? initialPreset.presetID
        let initialIMAPHost = existingAccount?.imapHost ?? initialPreset.imapHost
        let initialIMAPPort = String(existingAccount?.imapPort ?? initialPreset.imapPort)
        let initialIMAPTLS = existingAccount?.imapTLSMode ?? initialPreset.imapTLSMode
        let initialSMTPHost = existingAccount?.smtpHost ?? initialPreset.smtpHost
        let initialSMTPPortNum = existingAccount?.smtpPort ?? initialPreset.smtpPort
        let initialSMTPPort = initialSMTPPortNum > 0 ? String(initialSMTPPortNum) : String(initialPreset.smtpPort)
        let initialSMTPTLS = existingAccount?.smtpTLSMode ?? initialPreset.smtpTLSMode

        _selectedPresetID = State(initialValue: initialPresetID)
        _emailAddress = State(initialValue: existingAccount?.emailAddress ?? "")
        _displayName = State(initialValue: existingAccount?.displayName ?? "")
        _username = State(initialValue: existingAccount?.username ?? "")
        _sendEnabled = State(initialValue: existingAccount?.sendEnabled ?? true)
        _imapHost = State(initialValue: initialIMAPHost)
        _imapPort = State(initialValue: initialIMAPPort)
        _imapTLSMode = State(initialValue: initialIMAPTLS)
        _smtpHost = State(initialValue: initialSMTPHost)
        _smtpPort = State(initialValue: initialSMTPPort)
        _smtpTLSMode = State(initialValue: initialSMTPTLS)
        _smtpUsername = State(initialValue: existingAccount?.smtpUsername ?? "")
        _allowPrivateIP = State(initialValue: existingAccount?.allowPrivateIP ?? false)
        _isDefault = State(initialValue: existingAccount?.isDefault ?? false)
        let hasCustomSMTPAuth = (existingAccount?.smtpUsername?.isEmpty == false) || (existingAccount?.hasSMTPPassword == true)
        _showAdvanced = State(initialValue: (existingAccount?.providerPreset ?? "") == "custom" || hasCustomSMTPAuth)
        _presetGuard = State(
            initialValue: EmailFormPresetGuard(
                isEditingExisting: existingAccount != nil,
                initialPresetID: initialPresetID,
                initialSnapshot: EmailFormPresetGuard.ServerSnapshot(
                    username: existingAccount?.username ?? "",
                    imapHost: initialIMAPHost,
                    imapPort: initialIMAPPort,
                    imapTLSMode: initialIMAPTLS,
                    smtpHost: initialSMTPHost,
                    smtpPort: initialSMTPPort,
                    smtpTLSMode: initialSMTPTLS,
                    smtpUsername: existingAccount?.smtpUsername ?? ""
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
        guard let existingAccount else { return false }
        return existingAccount.status == .needsReauth || existingAccount.status == .error
    }

    private var passwordPrompt: String {
        l10n.localized(
            existingAccount == nil
                ? "connections.email.password_prompt"
                : "connections.email.password_keep_hint"
        )
    }

    private var canSubmit: Bool {
        let cleanEmail = emailAddress.trimmingCharacters(in: .whitespacesAndNewlines)
        guard cleanEmail.contains("@") else { return false }
        if existingAccount == nil && password.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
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
        VStack(alignment: .leading, spacing: 10) {
            Text(l10n.localized(existingAccount == nil ? "connections.email.add_title" : "connections.email.edit_title"))
                .font(FairyTheme.Typography.heading17)
                .foregroundStyle(FairyTheme.inkPrimary)
                .padding(.horizontal, 20)
                .padding(.top, 18)

            if let existingAccount, needsAttentionBanner {
                let isReauth = existingAccount.status == .needsReauth
                HStack(alignment: .top, spacing: 8) {
                    Image(systemName: isReauth ? "exclamationmark.triangle.fill" : "xmark.octagon.fill")
                        .font(.system(size: 13, weight: .semibold))
                        .foregroundStyle(isReauth ? FairyTheme.semanticWarning : FairyTheme.semanticDanger)
                        .padding(.top, 1)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(
                            l10n.localized(
                                isReauth ? "connections.email.reauth_banner_title" : "connections.email.error_banner_title"
                            )
                        )
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(isReauth ? FairyTheme.semanticWarning : FairyTheme.semanticDanger)

                        if let detail = existingAccount.lastError?.trimmingCharacters(in: .whitespacesAndNewlines), !detail.isEmpty {
                            Text(detail)
                                .font(FairyTheme.Typography.micro11)
                                .foregroundStyle(FairyTheme.inkSecondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                    Spacer(minLength: 0)
                }
                .padding(10)
                .background(
                    isReauth ? FairyTheme.semanticWarningSoft : FairyTheme.semanticDangerSoft,
                    in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                )
                .padding(.horizontal, 20)
            }

            Form {
                Section {
                    Picker(l10n.localized("connections.email.provider"), selection: $selectedPresetID) {
                        ForEach(presets) { preset in
                            Text(preset.localizedName(locale: l10n.resolvedBundleCode)).tag(preset.presetID)
                        }
                    }
                    .onChange(of: selectedPresetID) { _, newValue in
                        if presetGuard.handlePresetSelectionChange(newPresetID: newValue) {
                            applyPreset(id: newValue)
                        }
                    }

                    TextField(l10n.localized("connections.email.address"), text: $emailAddress)
                        .textFieldStyle(.roundedBorder)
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

                    TextField(l10n.localized("connections.email.display_name"), text: $displayName)
                        .textFieldStyle(.roundedBorder)

                    LabeledContent(l10n.localized("connections.email.password")) {
                        HStack(spacing: 6) {
                            Group {
                                if isPasswordVisible {
                                    TextField("", text: $password, prompt: Text(passwordPrompt))
                                        .labelsHidden()
                                        .textFieldStyle(.roundedBorder)
                                } else {
                                    SecureField("", text: $password, prompt: Text(passwordPrompt))
                                        .labelsHidden()
                                        .textFieldStyle(.roundedBorder)
                                }
                            }
                            .focused($focusedField, equals: .password)

                            Button {
                                isPasswordVisible.toggle()
                            } label: {
                                Image(systemName: isPasswordVisible ? "eye.slash" : "eye")
                                    .font(.system(size: 12, weight: .medium))
                                    .foregroundStyle(FairyTheme.inkSecondary)
                                    .frame(width: 24, height: 22)
                            }
                            .buttonStyle(.borderless)
                            .help(l10n.localized(isPasswordVisible ? "auth.password.hide" : "auth.password.show"))
                            .accessibilityLabel(l10n.localized(isPasswordVisible ? "auth.password.hide" : "auth.password.show"))
                        }
                    }

                    if let hint = activePreset?.authHint(locale: l10n.resolvedBundleCode), !hint.isEmpty {
                        Text(hint)
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.inkMuted)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }

                Section {
                    Toggle(l10n.localized("connections.email.send_enabled"), isOn: $sendEnabled)
                        .onChange(of: sendEnabled) { _, newValue in
                            if !newValue {
                                clearSMTPPassword = false
                            }
                        }
                    Toggle(l10n.localized("connections.email.set_default"), isOn: $isDefault)

                    DisclosureGroup(l10n.localized("connections.email.advanced"), isExpanded: $showAdvanced) {
                        TextField(l10n.localized("connections.email.username"), text: $username)
                            .textFieldStyle(.roundedBorder)
                            .onChange(of: username) { _, _ in
                                presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                            }

                        HStack(spacing: 8) {
                            TextField(l10n.localized("connections.email.imap_host"), text: $imapHost)
                                .textFieldStyle(.roundedBorder)
                                .onChange(of: imapHost) { _, _ in
                                    presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                                }
                            TextField(l10n.localized("connections.email.imap_port"), text: $imapPort)
                                .textFieldStyle(.roundedBorder)
                                .monospacedDigit()
                                .frame(width: 72)
                                .onChange(of: imapPort) { _, _ in
                                    presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                                }
                        }

                        LabeledContent(l10n.localized("connections.email.imap_tls")) {
                            FairyAdaptiveGlassSegmentedControl(
                                segments: [
                                    .init(value: EmailTLSMode.tls, title: "TLS"),
                                    .init(value: EmailTLSMode.starttls, title: "STARTTLS"),
                                ],
                                selection: $imapTLSMode,
                                equalWidth: false,
                                controlHeight: 26,
                                surface: .card
                            )
                        }
                        .onChange(of: imapTLSMode) { _, _ in
                            presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                        }

                        if sendEnabled {
                            HStack(spacing: 8) {
                                TextField(l10n.localized("connections.email.smtp_host"), text: $smtpHost)
                                    .textFieldStyle(.roundedBorder)
                                    .onChange(of: smtpHost) { _, _ in
                                        presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                                    }
                                TextField(l10n.localized("connections.email.smtp_port"), text: $smtpPort)
                                    .textFieldStyle(.roundedBorder)
                                    .monospacedDigit()
                                    .frame(width: 72)
                                    .onChange(of: smtpPort) { _, _ in
                                        presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                                    }
                            }

                            LabeledContent(l10n.localized("connections.email.smtp_tls")) {
                                FairyAdaptiveGlassSegmentedControl(
                                    segments: [
                                        .init(value: EmailTLSMode.tls, title: "TLS"),
                                        .init(value: EmailTLSMode.starttls, title: "STARTTLS"),
                                    ],
                                    selection: $smtpTLSMode,
                                    equalWidth: false,
                                    controlHeight: 26,
                                    surface: .card
                                )
                            }
                            .onChange(of: smtpTLSMode) { _, _ in
                                presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                            }

                            TextField(l10n.localized("connections.email.smtp_username"), text: $smtpUsername)
                                .textFieldStyle(.roundedBorder)
                                .onChange(of: smtpUsername) { _, _ in
                                    presetGuard.handleServerFieldChange(current: currentServerSnapshot)
                                }

                            LabeledContent(l10n.localized("connections.email.smtp_password")) {
                                HStack(spacing: 6) {
                                    Group {
                                        if isSMTPPasswordVisible {
                                            TextField("", text: $smtpPassword, prompt: Text(l10n.localized("connections.email.smtp_credential_hint")))
                                                .labelsHidden()
                                                .textFieldStyle(.roundedBorder)
                                        } else {
                                            SecureField("", text: $smtpPassword, prompt: Text(l10n.localized("connections.email.smtp_credential_hint")))
                                                .labelsHidden()
                                                .textFieldStyle(.roundedBorder)
                                        }
                                    }
                                    .onChange(of: smtpPassword) { _, newValue in
                                        if !newValue.isEmpty {
                                            clearSMTPPassword = false
                                        }
                                    }

                                    Button {
                                        isSMTPPasswordVisible.toggle()
                                    } label: {
                                        Image(systemName: isSMTPPasswordVisible ? "eye.slash" : "eye")
                                            .font(.system(size: 12, weight: .medium))
                                            .foregroundStyle(FairyTheme.inkSecondary)
                                            .frame(width: 24, height: 22)
                                    }
                                    .buttonStyle(.borderless)
                                }
                            }

                            if existingAccount?.hasSMTPPassword == true {
                                Toggle(l10n.localized("connections.email.clear_smtp_password"), isOn: $clearSMTPPassword)
                                    .onChange(of: clearSMTPPassword) { _, newValue in
                                        if newValue {
                                            smtpPassword = ""
                                        }
                                    }
                            }
                        }

                        VStack(alignment: .leading, spacing: 4) {
                            Toggle(l10n.localized("connections.email.allow_private_ip"), isOn: $allowPrivateIP)
                            Text(l10n.localized("connections.email.allow_private_ip_note"))
                                .font(FairyTheme.Typography.micro11)
                                .foregroundStyle(FairyTheme.inkMuted)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                }
            }
            .formStyle(.grouped)
            .fairyInspectorGroupedSurface()
            .scrollDisabled(!showAdvanced)
            .fixedSize(horizontal: false, vertical: !showAdvanced)
            .frame(maxHeight: showAdvanced ? 440 : nil)
            .disabled(isSubmitting)

            if let err = errorMessage, !err.isEmpty {
                Text(err)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticDanger)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.horizontal, 20)
            }

            HStack(spacing: 8) {
                if let existingAccount, let onDelete {
                    Button(role: .destructive) {
                        onDelete(existingAccount)
                    } label: {
                        Text(l10n.localized("connections.email.delete_action"))
                            .font(FairyTheme.Typography.body13Medium)
                            .foregroundStyle(FairyTheme.semanticDanger)
                    }
                    .buttonStyle(.borderless)
                    .controlSize(.regular)
                    .disabled(isSubmitting)
                }

                Spacer(minLength: 0)

                Button(l10n.localized("common.cancel")) {
                    onDismiss()
                }
                .buttonStyle(.bordered)
                .keyboardShortcut(.cancelAction)
                .disabled(isSubmitting)

                Button {
                    Task { await testAndSave() }
                } label: {
                    HStack(spacing: 6) {
                        if isSubmitting {
                            FairyProminentProgressView()
                            Text(l10n.localized("connections.email.testing"))
                                .fairyProminentButtonLabel()
                        } else {
                            Text(
                                l10n.localized(
                                    existingAccount == nil
                                        ? "connections.email.test_and_connect"
                                        : "connections.email.test_and_save"
                                )
                            )
                            .fairyProminentButtonLabel()
                        }
                    }
                }
                .buttonStyle(.borderedProminent)
                .tint(canSubmit && !isSubmitting ? FairyTheme.accentPrimary : FairyTheme.disabledButtonBackground)
                .keyboardShortcut(.defaultAction)
                .disabled(!canSubmit || isSubmitting)
            }
            .padding(.horizontal, 20)
            .padding(.bottom, 18)
        }
        .frame(width: 440)
        .fixedSize(horizontal: false, vertical: true)
        .background(FairyTheme.surfaceInspector)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
        .onAppear {
            if needsAttentionBanner {
                focusedField = .password
            }
        }
    }

    private func buildSubmission() -> EmailAccountFormSubmission {
        EmailAccountFormSubmission(
            providerPreset: selectedPresetID,
            displayName: displayName.trimmingCharacters(in: .whitespacesAndNewlines),
            emailAddress: emailAddress.trimmingCharacters(in: .whitespacesAndNewlines),
            username: username.trimmingCharacters(in: .whitespacesAndNewlines),
            password: password,
            sendEnabled: sendEnabled,
            imapHost: imapHost.trimmingCharacters(in: .whitespacesAndNewlines),
            imapPort: Int(imapPort) ?? 993,
            imapTLSMode: imapTLSMode,
            smtpHost: sendEnabled ? smtpHost.trimmingCharacters(in: .whitespacesAndNewlines) : "",
            smtpPort: sendEnabled ? (Int(smtpPort) ?? 465) : 0,
            smtpTLSMode: smtpTLSMode,
            smtpUsername: sendEnabled ? smtpUsername.trimmingCharacters(in: .whitespacesAndNewlines) : "",
            smtpPassword: (sendEnabled && !clearSMTPPassword) ? smtpPassword : "",
            clearSMTPPassword: sendEnabled && clearSMTPPassword,
            allowPrivateIP: allowPrivateIP,
            isDefault: isDefault
        )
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

    /// Pure submit coordinator: creating a new account relies on `createEmailAccount(skipTest: false)`
    /// for a single IMAP+SMTP handshake (matching iOS) instead of double-testing via `/test` + `/create`.
    nonisolated public static func shouldPreTestBeforeSave(existingAccount: EmailAccountDTO?, submission: EmailAccountFormSubmission) -> Bool {
        existingAccount != nil && !(submission.sendEnabled && submission.clearSMTPPassword)
    }

    private func testAndSave() async {
        isSubmitting = true
        errorMessage = nil
        defer { isSubmitting = false }

        let submission = buildSubmission()
        if Self.shouldPreTestBeforeSave(existingAccount: existingAccount, submission: submission) {
            let testResult = await onTest(submission)
            switch testResult {
            case .success(let resp):
                guard resp.ok else {
                    errorMessage = resp.message ?? l10n.localized("connections.email.test_failed")
                    return
                }
            case .failure(let err):
                errorMessage = FairyErrorLocalizer.localize(err, locale: l10n.resolvedBundleCode)
                return
            }
        }

        if let err = await onSave(submission) {
            errorMessage = FairyErrorLocalizer.localize(err, locale: l10n.resolvedBundleCode)
        } else {
            onDismiss()
        }
    }
}
