import FairyCore
import SwiftUI

/// Native iOS HIG V2.0 form sheet for adding or editing a hosted IMAP/SMTP email account.
public struct EmailAccountFormSheet: View {
    public let title: String
    public let existing: EmailAccountDTO?
    public let apiClient: FairyAPIClient?
    public let localeCode: String
    public let onSaved: () async -> Void

    @Environment(\.dismiss) private var dismiss

    @State private var presets: [EmailProviderPresetDTO] = EmailProviderPresetDTO.builtInFallbackPresets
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

    @State private var isTesting = false
    @State private var isSaving = false
    @State private var testBanner: String?
    @State private var testSucceeded = false
    @State private var errorMessage: String?

    public init(
        title: String,
        existing: EmailAccountDTO?,
        apiClient: FairyAPIClient?,
        localeCode: String,
        onSaved: @escaping () async -> Void
    ) {
        self.title = title
        self.existing = existing
        self.apiClient = apiClient
        self.localeCode = localeCode
        self.onSaved = onSaved

        let defaultPreset = EmailProviderPresetDTO.builtInFallbackPresets.first(where: { $0.presetID == (existing?.providerPreset ?? "gmail") })
            ?? EmailProviderPresetDTO.builtInFallbackPresets[0]
        _selectedPresetID = State(initialValue: existing?.providerPreset ?? defaultPreset.presetID)
        _emailAddress = State(initialValue: existing?.emailAddress ?? "")
        _displayName = State(initialValue: existing?.displayName ?? "")
        _username = State(initialValue: existing?.username ?? "")
        _imapHost = State(initialValue: existing?.imapHost ?? defaultPreset.imapHost)
        _imapPort = State(initialValue: String(existing?.imapPort ?? defaultPreset.imapPort))
        _imapTLSMode = State(initialValue: existing?.imapTLSMode ?? defaultPreset.imapTLSMode)
        _smtpHost = State(initialValue: existing?.smtpHost ?? defaultPreset.smtpHost)
        _smtpPort = State(initialValue: String(existing?.smtpPort ?? defaultPreset.smtpPort))
        _smtpTLSMode = State(initialValue: existing?.smtpTLSMode ?? defaultPreset.smtpTLSMode)
        _allowPrivateIP = State(initialValue: existing?.allowPrivateIP ?? false)
        _isDefault = State(initialValue: existing?.isDefault ?? false)
        _showAdvanced = State(initialValue: (existing?.providerPreset ?? "") == "custom")
        _hasManualPresetSelection = State(initialValue: existing != nil)
    }

    private var activePreset: EmailProviderPresetDTO? {
        presets.first(where: { $0.presetID == selectedPresetID })
    }

    private var canSubmit: Bool {
        let trimmedEmail = emailAddress.trimmingCharacters(in: .whitespacesAndNewlines)
        guard trimmedEmail.contains("@") else { return false }
        if existing == nil && password.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            return false
        }
        if selectedPresetID == "custom" {
            return !imapHost.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                && !smtpHost.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }
        return true
    }

    public var body: some View {
        NavigationStack {
            Form {
                if let errorMessage, !errorMessage.isEmpty {
                    Section {
                        Text(errorMessage)
                            .font(.system(size: 13))
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                    }
                }

                if let testBanner, !testBanner.isEmpty {
                    Section {
                        HStack(spacing: 8) {
                            Image(systemName: testSucceeded ? "checkmark.circle.fill" : "xmark.circle.fill")
                                .foregroundStyle(testSucceeded ? MonochromeTokens.semanticSuccess : MonochromeTokens.semanticDanger)
                            Text(testBanner)
                                .font(.system(size: 13))
                                .foregroundStyle(testSucceeded ? MonochromeTokens.semanticSuccess : MonochromeTokens.semanticDanger)
                        }
                    }
                }

                Section {
                    Picker(FairyL10n.string("connections.email.provider", locale: localeCode), selection: $selectedPresetID) {
                        ForEach(presets) { preset in
                            Text(preset.displayName).tag(preset.presetID)
                        }
                    }
                    .onChange(of: selectedPresetID) { _, newValue in
                        applyPreset(id: newValue)
                    }

                    TextField(FairyL10n.string("connections.email.address", locale: localeCode), text: $emailAddress)
                        .keyboardType(.emailAddress)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .onChange(of: emailAddress) { _, newValue in
                            if !hasManualPresetSelection,
                               let inferred = EmailProviderPresetDTO.inferPreset(forEmail: newValue, from: presets),
                               inferred.presetID != selectedPresetID {
                                selectedPresetID = inferred.presetID
                                applyPreset(id: inferred.presetID)
                            }
                        }

                    TextField(FairyL10n.string("connections.email.display_name", locale: localeCode), text: $displayName)

                    SecureField(
                        existing == nil
                            ? FairyL10n.string("connections.email.password", locale: localeCode)
                            : FairyL10n.string("connections.email.password_keep_hint", locale: localeCode),
                        text: $password
                    )
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                } footer: {
                    if let hint = activePreset?.authHint(locale: localeCode), !hint.isEmpty {
                        Text(hint)
                            .font(.system(size: 12))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                    }
                }

                Section {
                    Toggle(FairyL10n.string("connections.email.set_default", locale: localeCode), isOn: $isDefault)

                    DisclosureGroup(
                        FairyL10n.string("connections.email.advanced", locale: localeCode),
                        isExpanded: $showAdvanced
                    ) {
                        TextField(FairyL10n.string("connections.email.username", locale: localeCode), text: $username)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()

                        TextField(FairyL10n.string("connections.email.imap_host", locale: localeCode), text: $imapHost)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()

                        TextField(FairyL10n.string("connections.email.imap_port", locale: localeCode), text: $imapPort)
                            .keyboardType(.numberPad)

                        Picker(FairyL10n.string("connections.email.tls_mode", locale: localeCode), selection: $imapTLSMode) {
                            Text("TLS").tag(EmailTLSMode.tls)
                            Text("STARTTLS").tag(EmailTLSMode.starttls)
                        }

                        TextField(FairyL10n.string("connections.email.smtp_host", locale: localeCode), text: $smtpHost)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()

                        TextField(FairyL10n.string("connections.email.smtp_port", locale: localeCode), text: $smtpPort)
                            .keyboardType(.numberPad)

                        Picker(FairyL10n.string("connections.email.tls_mode", locale: localeCode), selection: $smtpTLSMode) {
                            Text("TLS").tag(EmailTLSMode.tls)
                            Text("STARTTLS").tag(EmailTLSMode.starttls)
                        }

                        Toggle(FairyL10n.string("connections.email.allow_private_ip", locale: localeCode), isOn: $allowPrivateIP)
                    }
                }

                Section {
                    Button {
                        Task { await runTest() }
                    } label: {
                        HStack {
                            Spacer()
                            if isTesting {
                                ProgressView()
                                    .controlSize(.small)
                                    .padding(.trailing, 6)
                                Text(FairyL10n.string("connections.email.testing", locale: localeCode))
                            } else {
                                Text(FairyL10n.string("connections.email.test", locale: localeCode))
                            }
                            Spacer()
                        }
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                    }
                    .disabled(!canSubmit || isTesting || isSaving)
                }
            }
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(FairyL10n.string("common.cancel", locale: localeCode)) {
                        dismiss()
                    }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button(FairyL10n.string("common.save", locale: localeCode)) {
                        Task { await saveAccount() }
                    }
                    .fontWeight(.semibold)
                    .disabled(!canSubmit || isSaving || isTesting)
                }
            }
            .task {
                await loadRemotePresets()
            }
        }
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
        guard let client = apiClient else {
            errorMessage = FairyL10n.string("session.error.not_connected", locale: localeCode)
            return
        }
        isTesting = true
        errorMessage = nil
        testBanner = nil
        defer { isTesting = false }

        let req = TestEmailAccountRequest(
            accountID: existing?.id,
            providerPreset: selectedPresetID,
            emailAddress: emailAddress.trimmingCharacters(in: .whitespacesAndNewlines),
            username: username.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : username.trimmingCharacters(in: .whitespacesAndNewlines),
            password: password,
            imapHost: imapHost.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : imapHost.trimmingCharacters(in: .whitespacesAndNewlines),
            imapPort: Int(imapPort),
            imapTLSMode: imapTLSMode,
            smtpHost: smtpHost.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : smtpHost.trimmingCharacters(in: .whitespacesAndNewlines),
            smtpPort: Int(smtpPort),
            smtpTLSMode: smtpTLSMode,
            allowPrivateIP: allowPrivateIP
        )
        do {
            let res = try await client.testEmailAccountConfig(req)
            if res.ok {
                FairyHaptics.success()
                testSucceeded = true
                testBanner = FairyL10n.string(
                    "connections.email.test_success",
                    locale: localeCode,
                    args: [
                        "imap_ms": "\(res.imapLatencyMs ?? 0)",
                        "smtp_ms": "\(res.smtpLatencyMs ?? 0)",
                    ]
                )
            } else {
                FairyHaptics.error()
                testSucceeded = false
                testBanner = res.message ?? FairyL10n.string("connections.email.test_failed", locale: localeCode)
            }
        } catch {
            FairyHaptics.error()
            testSucceeded = false
            testBanner = FairyErrorLocalizer.localize(error, locale: localeCode)
        }
    }

    private func saveAccount() async {
        guard let client = apiClient else {
            errorMessage = FairyL10n.string("session.error.not_connected", locale: localeCode)
            return
        }
        isSaving = true
        errorMessage = nil
        defer { isSaving = false }

        let cleanEmail = emailAddress.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleanDisplay = displayName.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleanUser = username.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleanIMAPHost = imapHost.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleanSMTPHost = smtpHost.trimmingCharacters(in: .whitespacesAndNewlines)

        do {
            if let existing {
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
                        smtpHost: cleanSMTPHost.isEmpty ? nil : cleanSMTPHost,
                        smtpPort: Int(smtpPort),
                        smtpTLSMode: smtpTLSMode,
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
                        smtpHost: cleanSMTPHost.isEmpty ? nil : cleanSMTPHost,
                        smtpPort: Int(smtpPort),
                        smtpTLSMode: smtpTLSMode,
                        allowPrivateIP: allowPrivateIP,
                        isDefault: isDefault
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
