import FairyCore
import SwiftUI

/// Payload submitted by the shared MCP server editor form (used in both Bot Settings Inspector and Connections Modal).
public struct MCPServerFormSubmission: Sendable, Equatable {
    public let name: String
    public let description: String
    public let endpointURL: String
    public let authType: MCPAuthType
    public let authHeaderName: String
    public let authSecret: String
    public let allowPrivateIP: Bool
    public let forceReadOnly: Bool

    public func toCreateRequest() -> CreateMCPServerRequest {
        CreateMCPServerRequest(
            name: name,
            description: description.isEmpty ? nil : description,
            endpointURL: endpointURL,
            transport: .streamableHTTP,
            allowPrivateIP: allowPrivateIP,
            authType: authType,
            authHeaderName: authType == .apiKey ? (authHeaderName.isEmpty ? "X-API-Key" : authHeaderName) : nil,
            authSecret: authSecret.isEmpty ? nil : authSecret,
            forceReadOnly: forceReadOnly,
            isEnabled: true
        )
    }

    public func toUpdateRequest() -> UpdateMCPServerRequest {
        UpdateMCPServerRequest(
            name: name,
            description: description,
            endpointURL: endpointURL,
            transport: .streamableHTTP,
            allowPrivateIP: allowPrivateIP,
            authType: authType,
            authHeaderName: authType == .apiKey ? (authHeaderName.isEmpty ? "X-API-Key" : authHeaderName) : nil,
            authSecret: authSecret.isEmpty ? nil : authSecret,
            forceReadOnly: forceReadOnly
        )
    }

    public func toTestRequest(serverID: String?) -> TestMCPServerRequest {
        TestMCPServerRequest(
            serverID: serverID,
            name: name,
            endpointURL: endpointURL,
            transport: .streamableHTTP,
            allowPrivateIP: allowPrivateIP,
            authType: authType,
            authHeaderName: authType == .apiKey ? (authHeaderName.isEmpty ? "X-API-Key" : authHeaderName) : nil,
            authSecret: authSecret.isEmpty ? nil : authSecret,
            forceReadOnly: forceReadOnly
        )
    }
}

/// Shared native form view for adding or editing a Personal or Bot-scoped MCP server.
public struct MCPServerEditorSheetView: View {
    public let existingServer: UserMCPServerDTO?
    public let l10n: LanguageCoordinator
    public let onTest: (MCPServerFormSubmission) async -> Result<String, Error>
    public let onSave: (MCPServerFormSubmission) async -> Error?
    public let onDismiss: () -> Void

    @State private var name: String
    @State private var descriptionText: String
    @State private var endpointURL: String
    @State private var authType: MCPAuthType
    @State private var authHeaderName: String
    @State private var authSecret: String = ""
    @State private var allowPrivateIP: Bool
    @State private var forceReadOnly: Bool

    @State private var isTesting: Bool = false
    @State private var isSaving: Bool = false
    @State private var testStatusMessage: String?
    @State private var testSucceeded: Bool = false
    @State private var errorMessage: String?

    @FocusState private var focusedField: Field?

    private enum Field: Hashable {
        case name, description, endpoint, headerName, secret
    }

    public init(
        existingServer: UserMCPServerDTO?,
        l10n: LanguageCoordinator,
        onTest: @escaping (MCPServerFormSubmission) async -> Result<String, Error>,
        onSave: @escaping (MCPServerFormSubmission) async -> Error?,
        onDismiss: @escaping () -> Void
    ) {
        self.existingServer = existingServer
        self.l10n = l10n
        self.onTest = onTest
        self.onSave = onSave
        self.onDismiss = onDismiss

        _name = State(initialValue: existingServer?.name ?? "")
        _descriptionText = State(initialValue: existingServer?.description ?? "")
        _endpointURL = State(initialValue: existingServer?.endpointURL ?? "")
        _authType = State(initialValue: existingServer?.authType ?? .none)
        _authHeaderName = State(initialValue: existingServer?.authHeaderName ?? "X-API-Key")
        _allowPrivateIP = State(initialValue: existingServer?.allowPrivateIP ?? false)
        _forceReadOnly = State(initialValue: existingServer?.forceReadOnly ?? false)
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(l10n.localized(existingServer == nil ? "mcp.editor.add_title" : "mcp.editor.edit_title"))
                .font(FairyTheme.Typography.heading17)
                .foregroundStyle(FairyTheme.inkPrimary)
                .padding(.horizontal, 20)
                .padding(.top, 18)

            Form {
                Section {
                    formField(
                        label: l10n.localized("mcp.editor.name_label"),
                        placeholder: l10n.localized("mcp.editor.name_placeholder"),
                        text: $name,
                        field: .name
                    )

                    formField(
                        label: l10n.localized("mcp.editor.endpoint_label"),
                        placeholder: "https://mcp.example.com/mcp",
                        text: $endpointURL,
                        field: .endpoint
                    )

                    formField(
                        label: l10n.localized("mcp.editor.description_label"),
                        placeholder: l10n.localized("mcp.editor.description_placeholder"),
                        text: $descriptionText,
                        field: .description
                    )
                }

                Section {
                    LabeledContent(l10n.localized("mcp.editor.auth_type_label")) {
                        FairyAdaptiveGlassSegmentedControl(
                            segments: [
                                .init(value: MCPAuthType.none, title: l10n.localized("mcp.auth.none")),
                                .init(value: MCPAuthType.bearer, title: l10n.localized("mcp.auth.bearer")),
                                .init(value: MCPAuthType.apiKey, title: l10n.localized("mcp.auth.api_key")),
                            ],
                            selection: $authType,
                            equalWidth: false,
                            controlHeight: 26,
                            surface: .card
                        )
                    }

                    if authType == .apiKey {
                        formField(
                            label: l10n.localized("mcp.editor.header_name_label"),
                            placeholder: "X-API-Key",
                            text: $authHeaderName,
                            field: .headerName
                        )
                    }

                    if authType == .bearer || authType == .apiKey {
                        SecureField(
                            l10n.localized("mcp.editor.secret_label"),
                            text: $authSecret,
                            prompt: Text(
                                existingServer?.hasAuthSecret == true
                                    ? l10n.localized("mcp.editor.secret_keep_placeholder")
                                    : l10n.localized("mcp.editor.secret_placeholder")
                            )
                        )
                        .textFieldStyle(.roundedBorder)
                        .focused($focusedField, equals: .secret)
                    }
                }

                Section {
                    Toggle(l10n.localized("mcp.editor.force_read_only"), isOn: $forceReadOnly)
                        .toggleStyle(.switch)

                    Toggle(l10n.localized("mcp.editor.allow_private_ip"), isOn: $allowPrivateIP)
                        .toggleStyle(.switch)
                }
            }
            .formStyle(.grouped)
            .fairyInspectorGroupedSurface()

            if let testStatusMessage {
                Text(testStatusMessage)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(testSucceeded ? FairyTheme.semanticSuccess : FairyTheme.semanticDanger)
                    .padding(8)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(
                        testSucceeded ? FairyTheme.semanticSuccessSoft : FairyTheme.semanticDangerSoft,
                        in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                    )
                    .padding(.horizontal, 20)
            }

            if let errorMessage {
                Text(errorMessage)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticDanger)
                    .padding(.horizontal, 20)
            }

            HStack(spacing: 8) {
                Button {
                    runTest()
                } label: {
                    HStack(spacing: 6) {
                        if isTesting {
                            ProgressView().controlSize(.mini)
                        }
                        Text(l10n.localized("mcp.editor.test_action"))
                    }
                }
                .buttonStyle(.bordered)
                .disabled(!canSubmit || isTesting)

                Spacer(minLength: 0)

                Button(l10n.localized("common.cancel"), action: onDismiss)
                    .buttonStyle(.bordered)
                    .keyboardShortcut(.cancelAction)

                Button {
                    runSave()
                } label: {
                    Text(l10n.localized("common.save"))
                        .fairyProminentButtonLabel()
                }
                .buttonStyle(.borderedProminent)
                .tint(
                    (canSubmit && !isSaving)
                        ? FairyTheme.accentPrimary
                        : FairyTheme.disabledButtonBackground
                )
                .disabled(!canSubmit || isSaving)
            }
            .padding(.horizontal, 20)
            .padding(.bottom, 16)
        }
        .frame(width: 460)
        .fixedSize(horizontal: false, vertical: true)
        .background(FairyTheme.surfaceInspector)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
        .onAppear {
            focusedField = .name
        }
    }

    private func formField(
        label: String,
        placeholder: String,
        text: Binding<String>,
        field: Field
    ) -> some View {
        TextField(label, text: text, prompt: Text(placeholder))
            .textFieldStyle(.roundedBorder)
            .focused($focusedField, equals: field)
    }

    private var canSubmit: Bool {
        !name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && !endpointURL.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    private func makeSubmission() -> MCPServerFormSubmission {
        MCPServerFormSubmission(
            name: name.trimmingCharacters(in: .whitespacesAndNewlines),
            description: descriptionText.trimmingCharacters(in: .whitespacesAndNewlines),
            endpointURL: endpointURL.trimmingCharacters(in: .whitespacesAndNewlines),
            authType: authType,
            authHeaderName: authHeaderName.trimmingCharacters(in: .whitespacesAndNewlines),
            authSecret: authSecret,
            allowPrivateIP: allowPrivateIP,
            forceReadOnly: forceReadOnly
        )
    }

    private func runTest() {
        guard canSubmit, !isTesting else { return }
        isTesting = true
        testStatusMessage = nil
        let sub = makeSubmission()
        Task { @MainActor in
            defer { isTesting = false }
            let result = await onTest(sub)
            switch result {
            case .success(let msg):
                testSucceeded = true
                testStatusMessage = msg
            case .failure(let err):
                testSucceeded = false
                testStatusMessage = FairyErrorLocalizer.localize(err, locale: l10n.resolvedBundleCode)
            }
        }
    }

    private func runSave() {
        guard canSubmit, !isSaving else { return }
        isSaving = true
        errorMessage = nil
        let sub = makeSubmission()
        Task { @MainActor in
            defer { isSaving = false }
            if let err = await onSave(sub) {
                errorMessage = FairyErrorLocalizer.localize(err, locale: l10n.resolvedBundleCode)
            } else {
                onDismiss()
            }
        }
    }
}
