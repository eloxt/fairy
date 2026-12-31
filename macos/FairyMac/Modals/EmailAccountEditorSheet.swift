import FairyCore
import SwiftUI

/// Payload submitted by the macOS Hosted Email Account editor sheet.
public struct EmailAccountFormSubmission: Sendable, Equatable {
    public let providerPreset: String
    public let displayName: String
    public let emailAddress: String
    public let username: String
    public let password: String
    public let imapHost: String
    public let imapPort: Int
    public let imapTLSMode: EmailTLSMode
    public let smtpHost: String
    public let smtpPort: Int
    public let smtpTLSMode: EmailTLSMode
    public let allowPrivateIP: Bool
    public let isDefault: Bool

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
            smtpHost: smtpHost.isEmpty ? nil : smtpHost,
            smtpPort: smtpPort > 0 ? smtpPort : nil,
            smtpTLSMode: smtpTLSMode,
            allowPrivateIP: allowPrivateIP,
            isDefault: isDefault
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
            smtpHost: smtpHost.isEmpty ? nil : smtpHost,
            smtpPort: smtpPort > 0 ? smtpPort : nil,
            smtpTLSMode: smtpTLSMode,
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
            smtpHost: smtpHost.isEmpty ? nil : smtpHost,
            smtpPort: smtpPort > 0 ? smtpPort : nil,
            smtpTLSMode: smtpTLSMode,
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
    public let onDismiss: () -> Void

    @State private var selectedPresetID: String
    @State private var emailAddress: String
    @State private var displayName: String
    @State private var username: String
    @State private var password: String = ""
    @State private var imapHost: String
    @State private var imapPort: String
    @State private var imapTLSMode: EmailTLSMode
    @State private var smtpHost: String
    @State private var smtpPort: String
    @State private var smtpTLSMode: EmailTLSMode
    @State private var allowPrivateIP: Bool
    @State private var isDefault: Bool
    @State private var showAdvanced: Bool
    @State private var hasManualPresetSelection: Bool

    @State private var isTesting: Bool = false
    @State private var isSaving: Bool = false
    @State private var testStatusMessage: String?
    @State private var testSucceeded: Bool = false
    @State private var errorMessage: String?

    public init(
        existingAccount: EmailAccountDTO?,
        presets: [EmailProviderPresetDTO] = EmailProviderPresetDTO.builtInFallbackPresets,
        l10n: LanguageCoordinator,
        onTest: @escaping (EmailAccountFormSubmission) async -> Result<TestEmailAccountResponse, Error>,
        onSave: @escaping (EmailAccountFormSubmission) async -> Error?,
        onDismiss: @escaping () -> Void
    ) {
        let effectivePresets = presets.isEmpty ? EmailProviderPresetDTO.builtInFallbackPresets : presets
        self.existingAccount = existingAccount
        self.presets = effectivePresets
        self.l10n = l10n
        self.onTest = onTest
        self.onSave = onSave
        self.onDismiss = onDismiss

        let initialPreset = effectivePresets.first(where: { $0.presetID == (existingAccount?.providerPreset ?? "gmail") })
            ?? effectivePresets[0]
        _selectedPresetID = State(initialValue: existingAccount?.providerPreset ?? initialPreset.presetID)
        _emailAddress = State(initialValue: existingAccount?.emailAddress ?? "")
        _displayName = State(initialValue: existingAccount?.displayName ?? "")
        _username = State(initialValue: existingAccount?.username ?? "")
        _imapHost = State(initialValue: existingAccount?.imapHost ?? initialPreset.imapHost)
        _imapPort = State(initialValue: String(existingAccount?.imapPort ?? initialPreset.imapPort))
        _imapTLSMode = State(initialValue: existingAccount?.imapTLSMode ?? initialPreset.imapTLSMode)
        _smtpHost = State(initialValue: existingAccount?.smtpHost ?? initialPreset.smtpHost)
        _smtpPort = State(initialValue: String(existingAccount?.smtpPort ?? initialPreset.smtpPort))
        _smtpTLSMode = State(initialValue: existingAccount?.smtpTLSMode ?? initialPreset.smtpTLSMode)
        _allowPrivateIP = State(initialValue: existingAccount?.allowPrivateIP ?? false)
        _isDefault = State(initialValue: existingAccount?.isDefault ?? false)
        _showAdvanced = State(initialValue: (existingAccount?.providerPreset ?? "") == "custom")
        _hasManualPresetSelection = State(initialValue: existingAccount != nil)
    }

    private var activePreset: EmailProviderPresetDTO? {
        presets.first(where: { $0.presetID == selectedPresetID })
    }

    private var canSubmit: Bool {
        let cleanEmail = emailAddress.trimmingCharacters(in: .whitespacesAndNewlines)
        guard cleanEmail.contains("@") else { return false }
        if existingAccount == nil && password.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            return false
        }
        if selectedPresetID == "custom" {
            return !imapHost.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                && !smtpHost.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }
        return true
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(l10n.localized(existingAccount == nil ? "connections.email.add_title" : "connections.email.edit_title"))
                .font(FairyTheme.Typography.heading17)
                .foregroundStyle(FairyTheme.inkPrimary)
                .padding(.horizontal, 20)
                .padding(.top, 18)

            Form {
                Section {
                    Picker(l10n.localized("connections.email.provider"), selection: $selectedPresetID) {
                        ForEach(presets) { preset in
                            Text(preset.displayName).tag(preset.presetID)
                        }
                    }
                    .onChange(of: selectedPresetID) { _, newValue in
                        applyPreset(id: newValue)
                    }

                    TextField(l10n.localized("connections.email.address"), text: $emailAddress)
                        .textFieldStyle(.roundedBorder)
                        .onChange(of: emailAddress) { _, newValue in
                            if !hasManualPresetSelection,
                               let inferred = EmailProviderPresetDTO.inferPreset(forEmail: newValue, from: presets),
                               inferred.presetID != selectedPresetID {
                                selectedPresetID = inferred.presetID
                                applyPreset(id: inferred.presetID)
                            }
                        }

                    TextField(l10n.localized("connections.email.display_name"), text: $displayName)
                        .textFieldStyle(.roundedBorder)

                    SecureField(
                        l10n.localized(existingAccount == nil ? "connections.email.password" : "connections.email.password_keep_hint"),
                        text: $password
                    )
                    .textFieldStyle(.roundedBorder)

                    if let hint = activePreset?.authHint(locale: l10n.resolvedBundleCode), !hint.isEmpty {
                        Text(hint)
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.inkMuted)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }

                Section {
                    Toggle(l10n.localized("connections.email.set_default"), isOn: $isDefault)

                    DisclosureGroup(l10n.localized("connections.email.advanced"), isExpanded: $showAdvanced) {
                        TextField(l10n.localized("connections.email.username"), text: $username)
                            .textFieldStyle(.roundedBorder)

                        HStack(spacing: 8) {
                            TextField(l10n.localized("connections.email.imap_host"), text: $imapHost)
                                .textFieldStyle(.roundedBorder)
                            TextField(l10n.localized("connections.email.imap_port"), text: $imapPort)
                                .textFieldStyle(.roundedBorder)
                                .frame(width: 72)
                        }

                        Picker(l10n.localized("connections.email.tls_mode") + " (IMAP)", selection: $imapTLSMode) {
                            Text("TLS").tag(EmailTLSMode.tls)
                            Text("STARTTLS").tag(EmailTLSMode.starttls)
                        }
                        .pickerStyle(.segmented)

                        HStack(spacing: 8) {
                            TextField(l10n.localized("connections.email.smtp_host"), text: $smtpHost)
                                .textFieldStyle(.roundedBorder)
                            TextField(l10n.localized("connections.email.smtp_port"), text: $smtpPort)
                                .textFieldStyle(.roundedBorder)
                                .frame(width: 72)
                        }

                        Picker(l10n.localized("connections.email.tls_mode") + " (SMTP)", selection: $smtpTLSMode) {
                            Text("TLS").tag(EmailTLSMode.tls)
                            Text("STARTTLS").tag(EmailTLSMode.starttls)
                        }
                        .pickerStyle(.segmented)

                        Toggle(l10n.localized("connections.email.allow_private_ip"), isOn: $allowPrivateIP)
                    }
                }
            }
            .formStyle(.grouped)
            .scrollContentBackground(.hidden)

            if let msg = testStatusMessage, !msg.isEmpty {
                HStack(spacing: 6) {
                    Image(systemName: testSucceeded ? "checkmark.circle.fill" : "xmark.circle.fill")
                        .font(.system(size: 12))
                        .foregroundStyle(testSucceeded ? FairyTheme.semanticSuccess : FairyTheme.semanticDanger)
                    Text(msg)
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(testSucceeded ? FairyTheme.semanticSuccess : FairyTheme.semanticDanger)
                        .lineLimit(2)
                }
                .padding(.horizontal, 20)
            }

            if let err = errorMessage, !err.isEmpty {
                Text(err)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticDanger)
                    .padding(.horizontal, 20)
            }

            HStack(spacing: 8) {
                Button {
                    Task { await runTest() }
                } label: {
                    if isTesting {
                        HStack(spacing: 5) {
                            ProgressView().controlSize(.mini)
                            Text(l10n.localized("connections.email.testing"))
                        }
                    } else {
                        Text(l10n.localized("connections.email.test"))
                    }
                }
                .buttonStyle(.bordered)
                .controlSize(.regular)
                .disabled(!canSubmit || isTesting || isSaving)

                Spacer(minLength: 0)

                Button(l10n.localized("common.cancel")) {
                    onDismiss()
                }
                .buttonStyle(.bordered)
                .keyboardShortcut(.cancelAction)

                Button {
                    Task { await submitSave() }
                } label: {
                    Text(l10n.localized("common.save"))
                        .fairyProminentButtonLabel()
                }
                .buttonStyle(.borderedProminent)
                .tint(canSubmit && !isSaving ? FairyTheme.accentPrimary : FairyTheme.disabledButtonBackground)
                .keyboardShortcut(.defaultAction)
                .disabled(!canSubmit || isSaving || isTesting)
            }
            .padding(.horizontal, 20)
            .padding(.bottom, 18)
        }
        .frame(width: 480, height: 540)
        .background(FairyTheme.surfaceElevated)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
    }

    private func buildSubmission() -> EmailAccountFormSubmission {
        EmailAccountFormSubmission(
            providerPreset: selectedPresetID,
            displayName: displayName.trimmingCharacters(in: .whitespacesAndNewlines),
            emailAddress: emailAddress.trimmingCharacters(in: .whitespacesAndNewlines),
            username: username.trimmingCharacters(in: .whitespacesAndNewlines),
            password: password,
            imapHost: imapHost.trimmingCharacters(in: .whitespacesAndNewlines),
            imapPort: Int(imapPort) ?? 993,
            imapTLSMode: imapTLSMode,
            smtpHost: smtpHost.trimmingCharacters(in: .whitespacesAndNewlines),
            smtpPort: Int(smtpPort) ?? 465,
            smtpTLSMode: smtpTLSMode,
            allowPrivateIP: allowPrivateIP,
            isDefault: isDefault
        )
    }

    private func applyPreset(id: String) {
        guard let preset = presets.first(where: { $0.presetID == id }) else { return }
        if id == "custom" {
            hasManualPresetSelection = true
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
    }

    private func runTest() async {
        isTesting = true
        errorMessage = nil
        testStatusMessage = nil
        defer { isTesting = false }

        let result = await onTest(buildSubmission())
        switch result {
        case .success(let resp):
            if resp.ok {
                testSucceeded = true
                testStatusMessage = l10n.localized(
                    "connections.email.test_success",
                    args: [
                        "imap_ms": "\(resp.imapLatencyMs ?? 0)",
                        "smtp_ms": "\(resp.smtpLatencyMs ?? 0)",
                    ]
                )
            } else {
                testSucceeded = false
                testStatusMessage = resp.message ?? l10n.localized("connections.email.test_failed")
            }
        case .failure(let err):
            testSucceeded = false
            testStatusMessage = FairyErrorLocalizer.localize(err, locale: l10n.resolvedBundleCode)
        }
    }

    private func submitSave() async {
        isSaving = true
        errorMessage = nil
        defer { isSaving = false }

        if let err = await onSave(buildSubmission()) {
            errorMessage = FairyErrorLocalizer.localize(err, locale: l10n.resolvedBundleCode)
        } else {
            onDismiss()
        }
    }
}
